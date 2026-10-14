package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ai-localbase/internal/model"
)

func TestEmbeddingConfigFingerprintNormalizesEndpointAndIgnoresAPIKey(t *testing.T) {
	first := model.EmbeddingModelConfig{
		Provider: " OpenAI ",
		BaseURL:  "HTTPS://Example.COM/v1/",
		Model:    "embedding-model",
		APIKey:   "first-secret",
	}
	second := model.EmbeddingModelConfig{
		Provider: "openai",
		BaseURL:  "https://example.com/v1",
		Model:    "embedding-model",
		APIKey:   "second-secret",
	}
	firstFingerprint := embeddingConfigFingerprint(first, 768)
	if firstFingerprint == "" || firstFingerprint != embeddingConfigFingerprint(second, 768) {
		t.Fatal("expected normalized endpoint and API key rotation to preserve the fingerprint")
	}
	if firstFingerprint == embeddingConfigFingerprint(second, 1024) {
		t.Fatal("expected vector dimension changes to alter the fingerprint")
	}
	second.Model = "another-model"
	if firstFingerprint == embeddingConfigFingerprint(second, 768) {
		t.Fatal("expected model changes to alter the fingerprint")
	}
}

func TestEmbeddingFingerprintPersistsButIsNotExposedByDocumentAPI(t *testing.T) {
	document := model.Document{
		ID:                   "doc-1",
		EmbeddingFingerprint: "private-index-fingerprint",
	}
	persisted, err := json.Marshal(persistentAppState{
		KnowledgeBases: map[string]model.KnowledgeBase{
			"kb-1": {ID: "kb-1", Documents: []model.Document{document}},
		},
	})
	if err != nil {
		t.Fatalf("marshal persisted state: %v", err)
	}
	var restored persistentAppState
	if err := json.Unmarshal(persisted, &restored); err != nil {
		t.Fatalf("unmarshal persisted state: %v", err)
	}
	restoredDocument := restored.KnowledgeBases["kb-1"].Documents[0]
	if restoredDocument.EmbeddingFingerprint != document.EmbeddingFingerprint {
		t.Fatalf("expected fingerprint to survive persistence, got %q", restoredDocument.EmbeddingFingerprint)
	}
	apiDocument, err := json.Marshal(restoredDocument)
	if err != nil {
		t.Fatalf("marshal document API response: %v", err)
	}
	if strings.Contains(string(apiDocument), document.EmbeddingFingerprint) {
		t.Fatalf("fingerprint must not be exposed through the document API: %s", apiDocument)
	}
}

func TestValidateEmbeddingCompatibilityRejectsUnknownOrChangedIndex(t *testing.T) {
	config := model.EmbeddingModelConfig{
		Provider: "openai",
		BaseURL:  "https://embedding.example/v1",
		Model:    "embed-v1",
	}
	fingerprint := embeddingConfigFingerprint(config, 768)
	service := &AppService{
		serverConfig: model.ServerConfig{QdrantVectorSize: 768},
		state: &model.AppState{
			Config: model.AppConfig{Embedding: model.EmbeddingConfig{
				Provider: config.Provider,
				BaseURL:  config.BaseURL,
				Model:    config.Model,
			}},
			KnowledgeBases: map[string]model.KnowledgeBase{
				"kb-1": {
					ID: "kb-1",
					Documents: []model.Document{
						{ID: "doc-compatible", Name: "good.pdf", Status: "indexed", ChunkCount: 3, EmbeddingFingerprint: fingerprint},
						{ID: "doc-legacy", Name: "legacy.pdf", Status: "indexed", ChunkCount: 2},
						{ID: "doc-changed", Name: "changed.pdf", Status: "indexed", ChunkCount: 1, EmbeddingFingerprint: "old-fingerprint"},
					},
				},
			},
		},
	}

	selectedDocumentRequest := model.ChatCompletionRequest{
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-compatible",
		Embedding:       config,
	}
	if err := service.validateEmbeddingCompatibility(selectedDocumentRequest, []string{"kb-1"}); err != nil {
		t.Fatalf("expected matching document scope to be compatible, got %v", err)
	}

	selectedDocumentRequest.DocumentID = "doc-legacy"
	if err := service.validateEmbeddingCompatibility(selectedDocumentRequest, []string{"kb-1"}); err == nil || !strings.Contains(err.Error(), "无法验证") {
		t.Fatalf("expected legacy index to be rejected as unverified, got %v", err)
	}

	selectedDocumentRequest.DocumentID = "doc-changed"
	if err := service.validateEmbeddingCompatibility(selectedDocumentRequest, []string{"kb-1"}); err == nil || !strings.Contains(err.Error(), "不兼容") {
		t.Fatalf("expected changed model index to be rejected, got %v", err)
	}
}

func TestRetrievalRejectsLegacyIndexBeforeEmbedding(t *testing.T) {
	service := &AppService{
		serverConfig: model.ServerConfig{QdrantURL: "http://qdrant.invalid", QdrantVectorSize: 768},
		state: &model.AppState{
			Config: model.AppConfig{Embedding: model.EmbeddingConfig{
				Provider: "openai",
				BaseURL:  "https://embedding.example/v1",
				Model:    "embed-v1",
			}},
			KnowledgeBases: map[string]model.KnowledgeBase{
				"kb-1": {
					ID: "kb-1",
					Documents: []model.Document{{
						ID:         "doc-legacy",
						Name:       "legacy.pdf",
						Status:     "indexed",
						ChunkCount: 4,
					}},
				},
			},
		},
	}
	service.qdrant = NewQdrantService(service.serverConfig)
	req := model.ChatCompletionRequest{
		KnowledgeBaseID: "kb-1",
		KnowledgeScope:  KnowledgeScopeSelected,
		Messages:        []model.ChatMessage{{Role: "user", Content: "query"}},
	}
	_, err := service.retrievalBoundary().evaluateRaw(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "无法验证") {
		t.Fatalf("expected retrieval to stop at the compatibility guard before embedding, got %v", err)
	}
}

func TestKnowledgeBaseDocumentHealthReportsEmbeddingMismatch(t *testing.T) {
	config := model.EmbeddingModelConfig{
		Provider: "openai",
		BaseURL:  "https://embedding.example/v1",
		Model:    "embed-v2",
	}
	service := &AppService{
		serverConfig: model.ServerConfig{QdrantVectorSize: 768},
		state: &model.AppState{Config: model.AppConfig{Embedding: model.EmbeddingConfig{
			Provider: config.Provider,
			BaseURL:  config.BaseURL,
			Model:    config.Model,
		}}},
	}
	document := model.Document{
		ID:                   "doc-1",
		Name:                 "source.pdf",
		Status:               "indexed",
		ChunkCount:           4,
		EmbeddingFingerprint: "old-fingerprint",
	}
	health := service.buildKnowledgeBaseDocumentHealth(document, documentVectorHealth{})
	if health.EmbeddingIndexStatus != embeddingIndexStatusMismatch || !health.NeedsReindex {
		t.Fatalf("expected mismatch to require reindex, got %#v", health)
	}
	if !strings.Contains(health.Recommendation, "Embedding 配置与当前索引不一致") {
		t.Fatalf("expected actionable embedding recommendation, got %q", health.Recommendation)
	}
}
