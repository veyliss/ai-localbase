package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-localbase/internal/model"
)

func TestEmbeddingRerankerUsesRequestModelConfig(t *testing.T) {
	type observedRequest struct {
		request openAIEmbeddingRequest
		auth    string
	}
	requests := make(chan observedRequest, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/embeddings") {
			http.NotFound(w, r)
			return
		}
		var request openAIEmbeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- observedRequest{request: request, auth: r.Header.Get("Authorization")}
		response := openAIEmbeddingResponse{}
		for index, text := range request.Input {
			vector := []float64{1, 0}
			if text == "other" {
				vector = []float64{0, 1}
			}
			response.Data = append(response.Data, struct {
				Embedding []float64 `json:"embedding"`
				Index     int       `json:"index"`
			}{Embedding: vector, Index: index})
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(server.Close)
	rag := NewRagService()
	rag.client = server.Client()
	reranker := NewEmbeddingReranker(rag)
	reranker.SetVectorSizeProvider(func() int { return 2 })
	candidates := []RetrievedChunk{
		{DocumentChunk: DocumentChunk{ID: "match", Text: "match"}, Score: 0.1},
		{DocumentChunk: DocumentChunk{ID: "other", Text: "other"}, Score: 0.9},
	}
	for _, config := range []model.EmbeddingModelConfig{
		{Provider: "openai", BaseURL: server.URL, Model: "embedding-snapshot-one", APIKey: "synthetic-one"},
		{Provider: "openai", BaseURL: server.URL, Model: "embedding-snapshot-two", APIKey: "synthetic-two"},
	} {
		t.Run(config.Model, func(t *testing.T) {
			ranked, err := reranker.Rerank(t.Context(), "query", candidates, model.ChatModelConfig{Model: "unused-chat"}, config)
			if err != nil {
				t.Fatalf("rerank: %v", err)
			}
			if len(ranked) != 2 || ranked[0].ID != "match" || ranked[0].Score != 1 || ranked[1].Score != 0 {
				t.Fatalf("expected embedding-ranked chunks, got %+v", ranked)
			}
			for index := 0; index < 2; index++ {
				select {
				case observed := <-requests:
					if observed.request.Model != config.Model || observed.auth != "Bearer "+config.APIKey {
						t.Fatalf("embedding call %d did not use the caller's snapshot: %+v", index, observed)
					}
					if index == 0 && (len(observed.request.Input) != 1 || observed.request.Input[0] != "query") {
						t.Fatalf("expected query embedding first, got %v", observed.request.Input)
					}
					if index == 1 && (len(observed.request.Input) != 2 || observed.request.Input[0] != "match" || observed.request.Input[1] != "other") {
						t.Fatalf("expected both chunk embeddings, got %v", observed.request.Input)
					}
				default:
					t.Fatalf("embedding call %d did not reach the local HTTP server", index)
				}
			}
		})
	}
	if candidates[0].Score != 0.1 || candidates[1].Score != 0.9 {
		t.Fatal("embedding reranker modified its input chunks")
	}
}

func TestLLMRerankerUsesRequestModelConfig(t *testing.T) {
	type observedRequest struct {
		request openAIChatRequest
		auth    string
	}
	requests := make(chan observedRequest, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var request openAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 1 {
			http.Error(w, "invalid rerank request", http.StatusBadRequest)
			return
		}
		requests <- observedRequest{request: request, auth: r.Header.Get("Authorization")}
		score := "1"
		if strings.Contains(request.Messages[0].Content, "文档：match\n") {
			score = "9"
		}
		_ = json.NewEncoder(w).Encode(openAIChatResponse{
			Model: request.Model,
			Choices: []model.ChatCompletionChoice{{
				Message: model.ChatMessage{Role: "assistant", Content: score},
			}},
		})
	}))
	t.Cleanup(server.Close)
	reranker := &LLMReranker{llmSvc: &LLMService{client: server.Client()}}
	candidates := []RetrievedChunk{
		{DocumentChunk: DocumentChunk{ID: "other", Text: "other"}, Score: 0.9},
		{DocumentChunk: DocumentChunk{ID: "match", Text: "match"}, Score: 0.1},
	}
	for _, config := range []model.ChatModelConfig{
		{Provider: "openai", BaseURL: server.URL, Model: "chat-snapshot-one", APIKey: "synthetic-one", Temperature: 0.1},
		{Provider: "openai", BaseURL: server.URL, Model: "chat-snapshot-two", APIKey: "synthetic-two", Temperature: 0.9},
	} {
		t.Run(config.Model, func(t *testing.T) {
			ranked, err := reranker.Rerank(t.Context(), "query", candidates, config, model.EmbeddingModelConfig{Model: "unused-embedding"})
			if err != nil {
				t.Fatalf("rerank: %v", err)
			}
			if len(ranked) != 2 || ranked[0].ID != "match" || ranked[0].Score != 9 || ranked[1].Score != 1 {
				t.Fatalf("expected LLM-ranked chunks, got %+v", ranked)
			}
			for index := 0; index < 2; index++ {
				select {
				case observed := <-requests:
					if observed.request.Model != config.Model || observed.request.Temperature != config.Temperature || observed.auth != "Bearer "+config.APIKey {
						t.Fatalf("LLM candidate scoring did not use the caller's snapshot: %+v", observed)
					}
					if !strings.Contains(observed.request.Messages[0].Content, "问题：query\n") {
						t.Fatalf("LLM candidate scoring lost the query: %v", observed.request.Messages)
					}
				default:
					t.Fatal("LLM candidate scoring did not reach the local HTTP server")
				}
			}
		})
	}
	if candidates[0].Score != 0.9 || candidates[1].Score != 0.1 {
		t.Fatal("LLM reranker modified its input chunks")
	}
}

func TestLLMRerankerCancelsUpstreamRequest(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request openAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	reranker := &LLMReranker{llmSvc: &LLMService{client: server.Client()}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := reranker.Rerank(ctx, "query", []RetrievedChunk{{DocumentChunk: DocumentChunk{Text: "chunk"}}}, model.ChatModelConfig{
			Provider: "openai", BaseURL: server.URL, Model: "synthetic-model",
		}, model.EmbeddingModelConfig{})
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("rerank request did not reach the HTTP server")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected rerank context cancellation, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rerank did not stop after context cancellation")
	}
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("rerank cancellation did not reach the upstream HTTP request")
	}
}
