package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"ai-localbase/internal/model"
)

func TestRetrievalSnapshotKeepsModelPairAcrossConfigChanges(t *testing.T) {
	s := &AppService{state: &model.AppState{}}
	storePair := func(label string) {
		s.state.Mu.Lock()
		s.state.Config.Chat.Model = label
		s.state.Config.Embedding.Model = label
		s.state.Mu.Unlock()
	}
	storePair("first")
	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Add(1)
	go func() {
		defer writer.Done()
		for {
			select {
			case <-stop:
				return
			default:
				storePair("second")
				storePair("first")
			}
		}
	}()
	defer func() { close(stop); writer.Wait() }()

	for range 10000 {
		pair := s.withRetrievalConfigSnapshot(model.ChatCompletionRequest{}).ModelConfigSnapshot
		if pair.Chat.Model != pair.Embedding.Model {
			t.Fatalf("captured models from two config updates: %q, %q", pair.Chat.Model, pair.Embedding.Model)
		}
	}
}

func TestRetrievalTopKChangeDuringEmbeddingUsesSeparateCacheEntry(t *testing.T) {
	const hits = `{"result":[{"id":"a","score":0.99,"payload":{"chunk_id":"a","knowledge_base_id":"kb","document_id":"doc","text":"synthetic evidence one"}},{"id":"b","score":0.98,"payload":{"chunk_id":"b","knowledge_base_id":"kb","document_id":"doc","text":"synthetic evidence two"}}]}`
	var updateOnce sync.Once
	var searches atomic.Int32
	s := &AppService{
		state: &model.AppState{
			Config:         model.AppConfig{Retrieval: model.RetrievalConfig{TopKKnowledgeBase: 1, MaxChunksPerDocument: 2}},
			KnowledgeBases: map[string]model.KnowledgeBase{"kb": {ID: "kb", Documents: []model.Document{{ID: "doc", Status: "indexed"}}}},
		},
		semanticCache: NewSemanticCache(0, 0, 0),
		rag:           NewRagService(),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/embed":
			updateOnce.Do(func() {
				s.state.Mu.Lock()
				s.state.Config.Retrieval.TopKKnowledgeBase = 2
				s.state.Mu.Unlock()
				s.semanticCache.Clear()
			})
			_, _ = w.Write([]byte(`{"embeddings":[[0.1]]}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"result":{"config":{"params":{"vectors":{"size":1,"distance":"Cosine"}}}}}`))
		case strings.HasSuffix(r.URL.Path, "/points/search"):
			searches.Add(1)
			_, _ = w.Write([]byte(hits))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	s.state.Config.Embedding = model.EmbeddingConfig{Provider: "ollama", BaseURL: server.URL, Model: "embed"}
	s.qdrant = NewQdrantService(model.ServerConfig{QdrantURL: server.URL, QdrantVectorSize: 1, QdrantCollectionPrefix: "synthetic"})
	s.rag.SetQdrantService(s.qdrant)
	req := model.ChatCompletionRequest{KnowledgeBaseID: "kb", RetrievalMode: "dense", Messages: []model.ChatMessage{{Role: "user", Content: "synthetic evidence"}}}
	for i, want := range []int{1, 2, 2} {
		chunks, err := s.retrieveRelevantChunksWithContext(t.Context(), req, nil)
		if err != nil || len(chunks) != want {
			t.Fatalf("request %d returned %d chunks, want %d, error=%v", i+1, len(chunks), want, err)
		}
	}
	if got := searches.Load(); got != 2 {
		t.Fatalf("Qdrant searches = %d, want one for each TopK setting", got)
	}
}
