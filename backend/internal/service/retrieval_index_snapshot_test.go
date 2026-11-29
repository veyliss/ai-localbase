package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ai-localbase/internal/model"
)

type retrievalSnapshotRewriter struct {
	wait func(context.Context)
}

func (r retrievalSnapshotRewriter) Rewrite(ctx context.Context, query string, _ []string, _ model.ChatModelConfig, _ int) (QueryRewriteResult, error) {
	r.wait(ctx)
	return QueryRewriteResult{OriginalQuery: query, RewrittenQueries: []string{"synthetic evidence variant"}}, ctx.Err()
}

func TestRetrievalIndexSnapshotRejectsReplacementDuringRequest(t *testing.T) {
	for _, tc := range []struct {
		name, pauseStage string
		rewrite, hybrid  bool
		verbose, cache   bool
		cacheEmpty       bool
	}{
		{name: "dense search", pauseStage: "search"},
		{name: "hybrid search", pauseStage: "search", hybrid: true},
		{name: "rewritten query", pauseStage: "rewrite", rewrite: true},
		{name: "verbose debug", pauseStage: "rewrite", rewrite: true, verbose: true},
		{name: "cache hit with no results", pauseStage: "embedding", cache: true, cacheEmpty: true},
		{name: "cache fill", pauseStage: "search", cache: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			const oldFence = "index:old"
			const newFence = "index:new"
			started := make(chan struct{})
			resume := make(chan struct{})
			var waitOnce sync.Once
			pause := func(requestCtx context.Context) {
				waitOnce.Do(func() {
					close(started)
					select {
					case <-resume:
					case <-requestCtx.Done():
					}
				})
			}
			var replaced atomic.Bool
			var requestsMu sync.Mutex
			var searchFilters []string
			readSearchFilters := func() []string {
				requestsMu.Lock()
				defer requestsMu.Unlock()
				return append([]string(nil), searchFilters...)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.URL.Path == "/api/embed":
					if tc.pauseStage == "embedding" {
						pause(req.Context())
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": [][]float64{{0.1}}})
				case req.Method == http.MethodGet:
					_, _ = w.Write([]byte(`{"result":{"config":{"params":{"vectors":{"size":1,"distance":"Cosine"}}}}}`))
				case strings.HasSuffix(req.URL.Path, "/points/query"), strings.HasSuffix(req.URL.Path, "/points/search"):
					var body json.RawMessage
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					requestsMu.Lock()
					searchFilters = append(searchFilters, string(body))
					requestsMu.Unlock()
					if tc.pauseStage == "search" {
						pause(req.Context())
					}
					fence := oldFence
					if replaced.Load() {
						fence = newFence
					}
					points := []any{map[string]any{"id": "chunk-1", "score": 0.99, "payload": map[string]any{
						"chunk_id": "chunk-1", "document_id": "doc-1", "document_name": "some.md",
						"knowledge_base_id": "kb-1", "index_fence": fence, "text": "synthetic evidence",
					}}}
					if strings.HasSuffix(req.URL.Path, "/points/query") {
						_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": points}})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]any{"result": points})
					}
				default:
					t.Errorf("unexpected HTTP request: %s %s", req.Method, req.URL.Path)
					http.NotFound(w, req)
				}
			}))
			defer server.Close()
			// Release a blocked handler before closing the server, even on a timeout.
			var resumeOnce sync.Once
			release := func() { resumeOnce.Do(func() { close(resume) }) }
			defer release()

			embedding := model.EmbeddingModelConfig{Provider: "ollama", BaseURL: server.URL, Model: "synthetic-old-embedding"}
			svc := &AppService{
				state: &model.AppState{
					Config: model.AppConfig{Embedding: model.EmbeddingConfig{Provider: embedding.Provider, BaseURL: embedding.BaseURL, Model: embedding.Model}},
					KnowledgeBases: map[string]model.KnowledgeBase{"kb-1": {ID: "kb-1", Documents: []model.Document{
						{ID: "doc-1", Status: "indexed", ChunkCount: 1, IndexFence: oldFence,
							EmbeddingFingerprint: embeddingConfigFingerprint(embedding, 1)},
						{ID: "failed-doc", Status: "failed", ChunkCount: 1, EmbeddingFingerprint: "stale-fingerprint"},
					}}},
				},
				rag:    NewRagService(),
				qdrant: NewQdrantService(model.ServerConfig{QdrantURL: server.URL, QdrantVectorSize: 1, QdrantCollectionPrefix: "synthetic"}),
			}
			svc.rag.SetQdrantService(svc.qdrant)
			if tc.rewrite {
				svc.queryRewriter = retrievalSnapshotRewriter{wait: pause}
			}
			req := model.ChatCompletionRequest{
				KnowledgeBaseID: "kb-1", Messages: []model.ChatMessage{{Role: "user", Content: "synthetic evidence"}},
				RetrievalMode: "dense", EnableQueryRewrite: &tc.rewrite,
			}
			if tc.hybrid {
				req.RetrievalMode = "hybrid"
			}
			if tc.cache {
				svc.semanticCache = NewSemanticCache(0, 0, 0)
			}
			if tc.cacheEmpty {
				key := svc.retrievalCacheScope(req, []string{"kb-1"})
				svc.semanticCache.Set(key, []float32{0.1}, "synthetic evidence", nil)
			}
			run := func() (int, error) {
				if tc.verbose {
					reply, err := svc.DebugRetrieveWithContext(ctx, model.RetrievalDebugRequest{
						Query: "synthetic evidence", KnowledgeBaseID: "kb-1", Verbose: true, EnableQueryRewrite: &tc.rewrite,
					})
					return len(reply.Items), err
				}
				chunks, err := svc.retrievalBoundary().Evaluate(ctx, req)
				return len(chunks), err
			}
			type result struct {
				count int
				err   error
			}
			resultCh := make(chan result, 1)
			go func() {
				count, err := run()
				resultCh <- result{count, err}
			}()
			select {
			case <-started:
			case first := <-resultCh:
				t.Fatalf("retrieval finished before the intended pause: %+v", first)
			case <-ctx.Done():
				t.Fatal("timed out waiting for retrieval to pause")
			}

			embedding.Model = "synthetic-new-embedding"
			svc.state.Mu.Lock()
			document := &svc.state.KnowledgeBases["kb-1"].Documents[0]
			document.IndexFence = newFence
			document.EmbeddingFingerprint = embeddingConfigFingerprint(embedding, 1)
			svc.state.Config.Embedding.Model = embedding.Model
			svc.state.Mu.Unlock()
			replaced.Store(true)
			release()
			select {
			case first := <-resultCh:
				if first.count != 0 || !errors.Is(first.err, errRetrievalIndexChanged) {
					t.Fatalf("expected a retryable index error and no stale results, got %+v", first)
				}
			case <-ctx.Done():
				t.Fatal("timed out waiting for interrupted retrieval")
			}
			for _, filter := range readSearchFilters() {
				if !strings.Contains(filter, oldFence) || strings.Contains(filter, newFence) || strings.Contains(filter, "failed-doc") {
					t.Fatalf("old request did not restrict search to its compatible generation: %s", filter)
				}
			}
			if tc.cache && !tc.cacheEmpty && svc.semanticCache.Stats()["entries"] != 0 {
				t.Fatal("index-changed result was added to the cache")
			}
			if count, err := run(); err != nil || count != 1 {
				t.Fatalf("new request did not retrieve from the replacement generation: count=%d err=%v", count, err)
			}
			if tc.cache {
				searchCount := len(readSearchFilters())
				if count, err := run(); err != nil || count != 1 || len(readSearchFilters()) != searchCount {
					t.Fatalf("new generation was not reused from cache: count=%d err=%v", count, err)
				}
			}
		})
	}
}
