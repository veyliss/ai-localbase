package service

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ai-localbase/internal/model"
)

func TestReindexPDFDoesNotPublishPartialParse(t *testing.T) {
	binDir := t.TempDir()
	parser := filepath.Join(binDir, "pdftotext")
	if err := os.WriteFile(parser, []byte("#!/bin/sh\nprintf '%s' 'This is incomplete output that must never be indexed.'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	embeddingServer := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("partial parser output reached the embedding service")
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))

	root := t.TempDir()
	path := filepath.Join(root, "document.pdf")
	if err := os.WriteFile(path, []byte("invalid PDF fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := model.Document{
		ID:              "doc-pdf",
		KnowledgeBaseID: "kb-pdf",
		Name:            "document.pdf",
		Path:            path,
		Version:         1,
		Status:          "indexed",
		IndexFence:      "generation-old",
		ChunkCount:      2,
	}
	store := NewAppStateStore(filepath.Join(root, "state.json"))
	service := &AppService{
		store: store,
		rag:   NewRagService(),
		state: &model.AppState{
			Config: model.AppConfig{Embedding: model.EmbeddingConfig{
				Provider: "ollama", BaseURL: embeddingServer.URL, Model: "test-embedding",
			}},
			KnowledgeBases: map[string]model.KnowledgeBase{
				previous.KnowledgeBaseID: {ID: previous.KnowledgeBaseID, Documents: []model.Document{previous}},
			},
		},
	}
	if _, err := service.ReindexDocumentWithContext(t.Context(), previous.KnowledgeBaseID, previous.ID); err == nil || !strings.Contains(err.Error(), "extract uploaded document text") {
		t.Fatalf("reindex error = %v, want extraction failure", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("reload state: %v", err)
	}
	kb := loaded.KnowledgeBases[previous.KnowledgeBaseID]
	if len(kb.Documents) != 1 || len(kb.IndexHistory) != 1 {
		t.Fatalf("documents = %d, index runs = %d", len(kb.Documents), len(kb.IndexHistory))
	}
	current := kb.Documents[0]
	if current.Status != "failed" || current.IndexFence != previous.IndexFence || current.ChunkCount != previous.ChunkCount || kb.IndexHistory[0].Status != "failed" {
		t.Fatalf("parser failure changed the published generation: document=%+v, run=%+v", current, kb.IndexHistory[0])
	}
}
