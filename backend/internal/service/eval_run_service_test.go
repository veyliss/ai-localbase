package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ai-localbase/internal/model"
)

func TestEvalRunKeepsValidCasesWhenAnotherScopeDisappears(t *testing.T) {
	var searchStatus atomic.Int32
	s, dataset := newScopedEvalTestService(t, &searchStatus)
	baseline, err := s.RunEvalDataset(dataset.ID, model.RunEvalDatasetRequest{})
	if err != nil || baseline.Metrics.HitCount != 1 {
		t.Fatalf("valid case failed its baseline: %#v, %v", baseline.Cases, err)
	}
	dataset.KnowledgeBaseID = ""
	dataset.Items = append(dataset.Items, model.EvalGroundTruthCase{
		ID: "removed-case", Question: "synthetic removed source",
		SourceDocuments: []model.EvalSourceDocument{{KnowledgeBaseID: "removed-kb", DocumentID: "removed-doc"}},
	})
	s.state.EvalDatasets[dataset.ID] = dataset
	run, err := s.RunEvalDataset(dataset.ID, model.RunEvalDatasetRequest{})
	if err != nil || len(run.Cases) != 2 || !run.Cases[0].Hit || !strings.Contains(run.Cases[1].Error, "knowledge base not found") {
		t.Fatalf("one invalid scope must leave other cases usable: %#v, %v", run.Cases, err)
	}
	if run.ComparisonFingerprint != "" || !strings.Contains(run.ComparisonUnavailableReason, "范围") {
		t.Fatalf("invalid scope must disable comparison: %+v", run)
	}
}

func TestEvalRunStructuredFallback(t *testing.T) {
	var searchStatus atomic.Int32
	s, dataset := newScopedEvalTestService(t, &searchStatus)
	path := filepath.Join(t.TempDir(), "example.csv")
	if err := os.WriteFile(path, []byte("name,value\nsynthetic,evidence\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	kb := s.state.KnowledgeBases[dataset.KnowledgeBaseID]
	kb.Documents[0].Name, kb.Documents[0].Path = "example.csv", path
	kb.Documents[0].KnowledgeBaseID = kb.ID
	s.state.KnowledgeBases[kb.ID] = kb
	dataset.Items[0].Question = "synthetic evidence 表格共有多少数据行？"
	s.state.EvalDatasets[dataset.ID] = dataset
	run := func() model.RunEvalDatasetResponse {
		t.Helper()
		result, err := s.RunEvalDataset(dataset.ID, model.RunEvalDatasetRequest{})
		if err != nil || len(result.Cases) != 1 {
			t.Fatalf("run returned %d cases, error %v", len(result.Cases), err)
		}
		return result
	}
	valid := run()
	if !valid.Cases[0].Hit || valid.ComparisonFingerprint == "" {
		t.Fatalf("expected valid structured result, got %+v", valid.Cases[0])
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fallback := run()
	items := fallback.Cases[0].Retrieved
	if !fallback.Cases[0].Hit || fallback.ComparisonFingerprint != valid.ComparisonFingerprint || len(items) != 1 || items[0].ID != "chunk-1" {
		t.Fatalf("expected comparable vector fallback, got %+v", fallback.Cases[0])
	}
	searchStatus.Store(http.StatusNoContent)
	empty := run()
	if !strings.Contains(empty.Cases[0].Error, "源文件缺失") || strings.Contains(empty.Cases[0].Error, path) || empty.ComparisonFingerprint != "" {
		t.Fatalf("missing file and empty fallback should be a diagnostic failure: %+v", empty.Cases[0])
	}
	searchStatus.Store(http.StatusServiceUnavailable)
	outage := run()
	saved, err := s.store.Load()
	if err != nil || saved == nil {
		t.Fatalf("reload evaluation history: %v", err)
	}
	if !strings.Contains(outage.Cases[0].Error, "向量回退失败") || saved.EvalRuns[outage.RunID].ComparisonUnavailableReason != evalRunRuntimeErrorReason {
		t.Fatalf("fallback outage must be excluded from trends: %+v", outage.Cases[0])
	}
}

func TestEvalRunExcludesOutagesButKeepsOrdinaryMissesComparable(t *testing.T) {
	var searchStatus atomic.Int32
	s, dataset := newScopedEvalTestService(t, &searchStatus)
	run := func() model.RunEvalDatasetResponse {
		t.Helper()
		result, err := s.RunEvalDataset(dataset.ID, model.RunEvalDatasetRequest{})
		if err != nil || len(result.Cases) != 1 {
			t.Fatalf("cannot load evaluation case: %#v, %v", result.Cases, err)
		}
		return result
	}
	baseline := run()
	if baseline.ComparisonFingerprint == "" || !baseline.Cases[0].Hit {
		t.Fatalf("valid run must be comparable: %+v", baseline)
	}
	searchStatus.Store(http.StatusNoContent)
	miss := run()
	if miss.Cases[0].Error != evalRunMissMessage || miss.ComparisonFingerprint != baseline.ComparisonFingerprint {
		t.Fatalf("ordinary miss must remain comparable: %+v", miss)
	}
	searchStatus.Store(http.StatusServiceUnavailable)
	failed := run()
	if failed.Cases[0].Error == "" || failed.Cases[0].Error == evalRunMissMessage || failed.ComparisonFingerprint != "" || failed.ComparisonUnavailableReason != evalRunRuntimeErrorReason {
		t.Fatalf("Qdrant failure must survive for diagnosis and disable comparison: %+v", failed)
	}
	persisted, err := s.store.Load()
	if err != nil || persisted.EvalRuns[failed.RunID].ComparisonUnavailableReason != evalRunRuntimeErrorReason {
		t.Fatal("the persisted diagnostic run lost its comparison status")
	}
	failed.ComparisonFingerprint = baseline.ComparisonFingerprint
	failed.ComparisonUnavailableReason = ""
	legacy := evalRunSummary(failed)
	if legacy.ComparisonFingerprint != "" || legacy.ComparisonUnavailableReason != evalRunRuntimeErrorReason {
		t.Fatalf("legacy failure must be excluded from comparisons: %+v", legacy)
	}
}

func newScopedEvalTestService(t *testing.T, searchStatus *atomic.Int32) (*AppService, model.EvalDataset) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.URL.Path == "/api/embed":
			_, _ = w.Write([]byte(`{"embeddings":[[0.1]]}`))
		case req.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"result":{"config":{"params":{"vectors":{"size":1,"distance":"Cosine"}}}}}`))
		case strings.HasSuffix(req.URL.Path, "/points/query"), strings.HasSuffix(req.URL.Path, "/points/search"):
			if searchStatus.Load() == http.StatusServiceUnavailable {
				http.Error(w, "synthetic Qdrant outage", http.StatusServiceUnavailable)
				return
			}
			points := []any{}
			if searchStatus.Load() != http.StatusNoContent {
				points = append(points, map[string]any{"id": "chunk-1", "score": 0.99, "payload": map[string]any{
					"chunk_id": "chunk-1", "document_id": "doc-1", "document_name": "example.md", "knowledge_base_id": "kb-1",
					"index_fence": "fence-1", "text": "synthetic evidence",
				}})
			}
			var result any = points
			if strings.HasSuffix(req.URL.Path, "/points/query") {
				result = map[string]any{"points": points}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
		default:
			t.Errorf("unexpected stub request: %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	embedding := model.EmbeddingModelConfig{Provider: "ollama", BaseURL: server.URL, Model: "synthetic-embedding"}
	dataset := model.EvalDataset{ID: "eval-scoped", KnowledgeBaseID: "kb-1", Items: []model.EvalGroundTruthCase{{
		ID: "case-1", Question: "synthetic evidence", Answer: "synthetic evidence",
		SourceDocuments: []model.EvalSourceDocument{{KnowledgeBaseID: "kb-1", DocumentID: "doc-1"}},
	}}}
	s := &AppService{
		state: &model.AppState{
			Config: model.AppConfig{Embedding: model.EmbeddingConfig{Provider: embedding.Provider, BaseURL: embedding.BaseURL, Model: embedding.Model}},
			KnowledgeBases: map[string]model.KnowledgeBase{"kb-1": {ID: "kb-1", Documents: []model.Document{{
				ID: "doc-1", Name: "example.md", Status: "indexed", ChunkCount: 1, IndexFence: "fence-1",
				EmbeddingFingerprint: embeddingConfigFingerprint(embedding, 1),
			}}}},
			EvalDatasets: map[string]model.EvalDataset{dataset.ID: dataset},
		},
		store:  NewAppStateStore(filepath.Join(t.TempDir(), "state.json")),
		rag:    NewRagService(),
		qdrant: NewQdrantService(model.ServerConfig{QdrantURL: server.URL, QdrantVectorSize: 1, QdrantCollectionPrefix: "synthetic"}),
	}
	s.rag.SetQdrantService(s.qdrant)
	return s, dataset
}
