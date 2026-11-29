package router

import (
	"net/http"
	"testing"

	"ai-localbase/internal/model"
)

func TestIndexReplacementReturnsRetryableHTTPError(t *testing.T) {
	// Publish a replacement generation while the query is waiting for its
	// embedding. The nested reindex request also embeds text, but only the
	// original query consumes the pending action.
	duringEmbedding := make(chan func(), 1)
	engine, _, cleanup := newTestRouterWithModelHandler(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/embed" {
			select {
			case changeIndex := <-duringEmbedding:
				changeIndex()
			default:
			}
		}
		handleModelAPI(w, r)
	})
	defer cleanup()

	list := performRequest(t, engine, http.MethodGet, "/api/knowledge-bases", nil, "")
	var bases struct {
		Items []model.KnowledgeBase `json:"items"`
	}
	decodeJSONResponse(t, list.Body.Bytes(), &bases)
	if len(bases.Items) == 0 {
		t.Fatal("expected a default knowledge base")
	}
	kbID := bases.Items[0].ID
	documentsURL := "/api/knowledge-bases/" + kbID + "/documents"
	uploaded := performMultipartUpload(t, engine, http.MethodPost, documentsURL, "example.md", "Redis supports hashes and sets. Redis is an in-memory database.")
	if uploaded.Code != http.StatusOK {
		t.Fatalf("upload returned %d: %s", uploaded.Code, uploaded.Body.String())
	}
	var result model.UploadResponse
	decodeJSONResponse(t, uploaded.Body.Bytes(), &result)
	reindexURL := documentsURL + "/" + result.Uploaded.ID + "/reindex"

	for _, tc := range []struct {
		name, path string
	}{
		{"chat", "/v1/chat/completions"},
		{"stream", "/v1/chat/completions/stream"},
		{"debug", "/api/knowledge-bases/" + kbID + "/retrieval/debug"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			question := "请说明 Redis 的核心特点 " + tc.name
			payload := map[string]any{
				"conversationId": "retry-" + tc.name, "knowledgeBaseId": kbID,
				"messages": []model.ChatMessage{{Role: "user", Content: question}},
			}
			if tc.name == "debug" {
				payload = map[string]any{"query": question, "verbose": true}
			}
			indexStatus := make(chan int, 1)
			duringEmbedding <- func() {
				resp := performRequest(t, engine, http.MethodPost, reindexURL, nil, "")
				indexStatus <- resp.Code
			}
			resp := performJSONRequest(t, engine, http.MethodPost, tc.path, payload)
			select {
			case status := <-indexStatus:
				if status != http.StatusOK {
					t.Fatalf("concurrent reindex returned HTTP %d", status)
				}
			default:
				select {
				case <-duringEmbedding:
				default:
				}
				t.Fatalf("request did not reach query embedding: %d, %s", resp.Code, resp.Body.String())
			}
			var failure model.APIError
			decodeJSONResponse(t, resp.Body.Bytes(), &failure)
			if resp.Code != http.StatusServiceUnavailable || failure.Error.Code != "retrieval_index_changed" || failure.Error.RequestID == "" {
				t.Fatalf("unexpected retry response: %d %+v", resp.Code, failure)
			}
			retry := performJSONRequest(t, engine, http.MethodPost, tc.path, payload)
			if retry.Code != http.StatusOK {
				t.Fatalf("retry after publish returned %d: %s", retry.Code, retry.Body.String())
			}
		})
	}
}
