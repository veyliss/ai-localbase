package service

import (
	"encoding/json"
	"strings"
	"testing"

	"ai-localbase/internal/model"
)

func TestGetPublicConfigRedactsSecrets(t *testing.T) {
	service := NewAppService(nil, NewAppStateStore(""), nil, model.ServerConfig{
		EnableMCP:            true,
		EnableMCPLegacyToken: true,
	})

	cfg := service.GetConfig()
	cfg.Chat.APIKey = "chat-secret"
	cfg.Embedding.APIKey = "embedding-secret"
	if _, err := service.UpdateConfig(model.ConfigUpdateRequest(cfg)); err != nil {
		t.Fatalf("update config with secrets: %v", err)
	}

	public := service.GetPublicConfig()
	if public.Chat.APIKey != "" || public.Embedding.APIKey != "" || public.MCP.Token != "" {
		t.Fatalf("expected public config secrets to be redacted, got %+v", public)
	}
	if !public.Chat.APIKeyConfigured || !public.Embedding.APIKeyConfigured || !public.MCP.TokenConfigured {
		t.Fatalf("expected configured secret flags, got %+v", public)
	}
	if !public.MCP.LegacyTokenEnabled {
		t.Fatalf("expected public config to expose legacy token enabled status")
	}
}

func TestAuthDeploymentWarningsOnlyIncludeSetupWarningBeforeRootExists(t *testing.T) {
	service := NewAppService(nil, NewAppStateStore(""), nil, model.ServerConfig{
		EnableAuth: true,
	})

	if warnings := service.AuthDeploymentWarnings(); len(warnings) != 1 {
		t.Fatalf("expected setup warning before root exists, got %v", warnings)
	}

	service.state.Mu.Lock()
	service.state.Auth.Users["usr_root"] = model.AuthUser{
		ID:       "usr_root",
		Username: "root",
		Role:     "root",
	}
	service.state.Mu.Unlock()

	if warnings := service.AuthDeploymentWarnings(); len(warnings) != 0 {
		t.Fatalf("expected no setup warning after root exists, got %v", warnings)
	}
}

func TestUpdateConfigPreservesConfiguredSecretsWhenPublicConfigIsSaved(t *testing.T) {
	service := NewAppService(nil, NewAppStateStore(""), nil, model.ServerConfig{
		EnableMCP:            true,
		EnableMCPLegacyToken: true,
	})

	cfg := service.GetConfig()
	cfg.Chat.APIKey = "chat-secret"
	cfg.Embedding.APIKey = "embedding-secret"
	if _, err := service.UpdateConfig(model.ConfigUpdateRequest(cfg)); err != nil {
		t.Fatalf("update config with secrets: %v", err)
	}

	public := service.GetPublicConfig()
	public.Chat.Model = "updated-chat-model"
	public.Embedding.Model = "updated-embedding-model"
	if _, err := service.UpdateConfig(model.ConfigUpdateRequest(public)); err != nil {
		t.Fatalf("update config from public config: %v", err)
	}

	internal := service.GetConfig()
	if internal.Chat.APIKey != "chat-secret" {
		t.Fatalf("expected chat secret to be preserved, got %q", internal.Chat.APIKey)
	}
	if internal.Embedding.APIKey != "embedding-secret" {
		t.Fatalf("expected embedding secret to be preserved, got %q", internal.Embedding.APIKey)
	}
	if internal.MCP.Token == "" {
		t.Fatalf("expected mcp token to be preserved")
	}
	if internal.Chat.Model != "updated-chat-model" || internal.Embedding.Model != "updated-embedding-model" {
		t.Fatalf("expected non-secret config fields to update, got %+v", internal)
	}
}

func TestUpdateConfigClearsConfiguredSecretsWhenExplicitlyRequested(t *testing.T) {
	service := NewAppService(nil, NewAppStateStore(""), nil, model.ServerConfig{
		EnableMCP:            true,
		EnableMCPLegacyToken: true,
	})

	cfg := service.GetConfig()
	cfg.Chat.APIKey = "chat-secret"
	cfg.Embedding.APIKey = "embedding-secret"
	if _, err := service.UpdateConfig(model.ConfigUpdateRequest(cfg)); err != nil {
		t.Fatalf("update config with secrets: %v", err)
	}

	public := service.GetPublicConfig()
	public.Chat.ClearAPIKey = true
	public.Embedding.ClearAPIKey = true
	if _, err := service.UpdateConfig(model.ConfigUpdateRequest(public)); err != nil {
		t.Fatalf("clear configured secrets: %v", err)
	}

	internal := service.GetConfig()
	if internal.Chat.APIKey != "" || internal.Chat.APIKeyConfigured {
		t.Fatalf("expected chat secret to be cleared, got %+v", internal.Chat)
	}
	if internal.Embedding.APIKey != "" || internal.Embedding.APIKeyConfigured {
		t.Fatalf("expected embedding secret to be cleared, got %+v", internal.Embedding)
	}
}

func TestModelConfigSnapshotIsInternal(t *testing.T) {
	request := model.ChatCompletionRequest{
		ModelConfigSnapshot: &model.ModelConfigSnapshot{
			Chat:      model.ChatModelConfig{APIKey: "synthetic-captured-chat-secret"},
			Embedding: model.EmbeddingModelConfig{APIKey: "synthetic-captured-embedding-secret"},
		},
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "synthetic-captured") || strings.Contains(string(data), "ModelConfigSnapshot") {
		t.Fatalf("internal model snapshot was serialized: %s", data)
	}
	var incoming model.ChatCompletionRequest
	if err := json.Unmarshal([]byte(`{"ModelConfigSnapshot":{"Chat":{"apiKey":"synthetic-injected"}},"modelConfigSnapshot":{"Embedding":{"apiKey":"synthetic-injected"}}}`), &incoming); err != nil {
		t.Fatal(err)
	}
	if incoming.ModelConfigSnapshot != nil {
		t.Fatal("external input populated the internal model snapshot")
	}
}

func TestRequestConfigUsesStoredSecretOnlyForConfiguredEndpoint(t *testing.T) {
	service := NewAppService(nil, NewAppStateStore(""), nil, model.ServerConfig{})
	cfg := service.GetConfig()
	cfg.Chat.APIKey = "chat-secret"
	cfg.Embedding.APIKey = "embedding-secret"
	if _, err := service.UpdateConfig(model.ConfigUpdateRequest(cfg)); err != nil {
		t.Fatalf("update config with secrets: %v", err)
	}

	request := model.ChatCompletionRequest{
		Config: model.ChatModelConfig{
			Provider: cfg.Chat.Provider,
			BaseURL:  cfg.Chat.BaseURL,
			Model:    "another-chat-model",
		},
		Embedding: model.EmbeddingModelConfig{
			Provider: cfg.Embedding.Provider,
			BaseURL:  cfg.Embedding.BaseURL,
			Model:    "another-embedding-model",
		},
	}
	if got := service.resolveChatConfig(request).APIKey; got != "chat-secret" {
		t.Fatalf("expected stored chat secret for configured endpoint, got %q", got)
	}
	if got := service.resolveEmbeddingConfig(request).APIKey; got != "embedding-secret" {
		t.Fatalf("expected stored embedding secret for configured endpoint, got %q", got)
	}

	request.Config.BaseURL = "https://untrusted.example/v1"
	request.Embedding.BaseURL = "https://untrusted.example/v1"
	if got := service.resolveChatConfig(request).APIKey; got != "" {
		t.Fatalf("expected no chat secret for an alternate endpoint, got %q", got)
	}
	if got := service.resolveEmbeddingConfig(request).APIKey; got != "" {
		t.Fatalf("expected no embedding secret for an alternate endpoint, got %q", got)
	}
}
