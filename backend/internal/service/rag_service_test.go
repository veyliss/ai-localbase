package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-localbase/internal/model"
	"ai-localbase/internal/util"
)

func TestRagServiceChunkText(t *testing.T) {
	rag := NewRagService()
	input := strings.Repeat("知识库检索能力验证。", 120)

	chunks := rag.ChunkText(input)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}

	for index, chunk := range chunks {
		if strings.TrimSpace(chunk) == "" {
			t.Fatalf("chunk %d should not be empty", index)
		}
	}
}

func TestRagServiceBuildDocumentChunks(t *testing.T) {
	rag := NewRagService()
	document := model.Document{
		ID:              "doc-1",
		KnowledgeBaseID: "kb-1",
		Name:            "demo.md",
	}

	chunks := rag.BuildDocumentChunks(document, strings.Repeat("RAG 文档切分测试。", 100))
	if len(chunks) == 0 {
		t.Fatal("expected non-empty document chunks")
	}

	first := chunks[0]
	if first.DocumentID != document.ID {
		t.Fatalf("expected document id %s, got %s", document.ID, first.DocumentID)
	}
	if first.KnowledgeBaseID != document.KnowledgeBaseID {
		t.Fatalf("expected knowledge base id %s, got %s", document.KnowledgeBaseID, first.KnowledgeBaseID)
	}
}

func TestRagServiceBuildDocumentChunksStructuredSummaryFirst(t *testing.T) {
	rag := NewRagService()
	document := model.Document{
		ID:              "doc-structured",
		KnowledgeBaseID: "kb-1",
		Name:            "sample.csv",
	}
	text := strings.Join([]string{
		"文件：sample.csv。字段：类别、数量、状态。数据行数：4。",
		"统计摘要：文件《sample.csv》共有4条数据记录。",
		"统计摘要：字段“类别”为类别列，共4个非空值，主要分布为：甲类(2)、乙类(1)、丙类(1)。",
		"第2行：类别：甲类。数量：120。状态：启用。",
	}, "\n")

	chunks := rag.BuildDocumentChunks(document, text)
	if len(chunks) == 0 {
		t.Fatal("expected structured chunks")
	}
	if chunks[0].Kind != "structured_summary" {
		t.Fatalf("expected first chunk kind structured_summary, got %s", chunks[0].Kind)
	}
	if !strings.Contains(chunks[0].Text, "统计摘要：") {
		t.Fatalf("expected structured summary chunk first, got %q", chunks[0].Text)
	}
}

func TestRagServiceEmbedTextsReturnsUpstreamError(t *testing.T) {
	rag := NewRagService()
	cfg := model.EmbeddingModelConfig{
		Provider: "ollama",
		BaseURL:  "http://127.0.0.1:0",
		Model:    "demo-embedding-model",
	}

	embeddings, err := rag.EmbedTexts(t.Context(), cfg, []string{"示例缓存", "示例检索"}, 8)
	if err == nil || !strings.Contains(err.Error(), "embedding request failed") {
		t.Fatalf("expected upstream embedding error, got %v", err)
	}
	if embeddings != nil {
		t.Fatalf("expected no fabricated embeddings, got %#v", embeddings)
	}
}

func TestRagServiceEmbedTextsRejectsDimensionMismatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"embeddings": [][]float64{{0.1, 0.2, 0.3}},
		})
	}))
	t.Cleanup(server.Close)

	rag := NewRagService()
	embeddings, err := rag.EmbedTexts(t.Context(), model.EmbeddingModelConfig{
		Provider: "ollama",
		BaseURL:  server.URL,
		Model:    "test-embedding",
	}, []string{"示例"}, 4)
	if err == nil || !strings.Contains(err.Error(), "embedding dimension mismatch") {
		t.Fatalf("expected dimension mismatch error, got %v", err)
	}
	dimensionErr, ok := err.(*EmbeddingDimensionMismatchError)
	if !ok || dimensionErr.Expected != 4 || dimensionErr.Actual != 3 || dimensionErr.BatchItem != 0 {
		t.Fatalf("expected structured dimension mismatch, got %#v", err)
	}
	if !strings.Contains(err.Error(), "QDRANT_COLLECTION_PREFIX") || !strings.Contains(err.Error(), "rebuild the index") {
		t.Fatalf("expected actionable migration guidance, got %q", err.Error())
	}
	if embeddings != nil {
		t.Fatalf("expected no resized embeddings, got %#v", embeddings)
	}
}

func TestRagServiceBuildContext(t *testing.T) {
	rag := NewRagService()
	contextText, sources := rag.BuildContext([]RetrievedChunk{
		{
			DocumentChunk: DocumentChunk{
				ID:              "chunk-1",
				KnowledgeBaseID: "kb-1",
				DocumentID:      "doc-1",
				DocumentName:    "demo.md",
				Text:            "这是一个用于回答问题的片段。",
				Index:           0,
			},
			Score: 0.92,
		},
	})

	if !strings.Contains(contextText, "demo.md") {
		t.Fatalf("expected context to contain document name, got %s", contextText)
	}
	if len(sources) != 1 {
		t.Fatalf("expected 1 source, got %d", len(sources))
	}
	if sources[0]["chunkId"] != "chunk-1" {
		t.Fatalf("expected chunkId chunk-1, got %s", sources[0]["chunkId"])
	}
	if sources[0]["evidenceId"] == "" {
		t.Fatal("expected stable evidence id")
	}
}

func TestBuildDocumentChunksIncludesEvidenceLocation(t *testing.T) {
	rag := NewRagService()
	document := model.Document{ID: "doc-1", KnowledgeBaseID: "kb-1", Name: "demo.md"}
	chunks := rag.BuildDocumentChunks(document, "第一段。\n第二段内容。\n")
	if len(chunks) == 0 {
		t.Fatal("expected document chunks")
	}
	if chunks[0].EvidenceID != "" {
		t.Fatal("evidence id should be derived at the API boundary")
	}
	if chunks[0].CharEnd <= chunks[0].CharStart || chunks[0].LineStart <= 0 {
		t.Fatalf("expected chunk location, got %#v", chunks[0])
	}
	firstID := evidenceIDForChunk(chunks[0])
	if firstID == "" || firstID != evidenceIDForChunk(chunks[0]) {
		t.Fatalf("expected deterministic evidence id, got %q", firstID)
	}
}

func TestLocateEvidenceRangeIgnoresWhitespaceDifferences(t *testing.T) {
	documentText := "标题\n\n第一段  内容。\r\n\t第二行证据。"
	fragment := "第一段 内容。 第二行证据。"

	charStart, charEnd, lineStart, lineEnd, nextByte := locateEvidenceRange(documentText, fragment, 0)
	if charStart != len([]rune("标题\n\n")) {
		t.Fatalf("expected normalized match to start after heading, got %d", charStart)
	}
	if charEnd != len([]rune(documentText)) {
		t.Fatalf("expected normalized match to end at the last source character, got %d", charEnd)
	}
	if lineStart != 3 || lineEnd != 4 {
		t.Fatalf("expected source lines 3-4, got %d-%d", lineStart, lineEnd)
	}
	if nextByte != len(documentText) {
		t.Fatalf("expected next search byte %d, got %d", len(documentText), nextByte)
	}
}

func TestLocateEvidenceRangeKeepsOverlappingChunksAligned(t *testing.T) {
	documentText := "甲句。乙句。丙句。"
	firstStart, firstEnd, _, _, nextByte := locateEvidenceRange(documentText, "甲句。乙句。", 0)
	if firstStart != 0 || firstEnd != len([]rune("甲句。乙句。")) {
		t.Fatalf("expected first exact range, got %d-%d", firstStart, firstEnd)
	}

	secondStart, secondEnd, lineStart, lineEnd, _ := locateEvidenceRange(documentText, "乙句。 丙句。", nextByte)
	if secondStart != len([]rune("甲句。")) {
		t.Fatalf("expected overlapping normalized chunk to start at 乙句, got %d", secondStart)
	}
	if secondEnd != len([]rune(documentText)) {
		t.Fatalf("expected overlapping normalized chunk to reach the document end, got %d", secondEnd)
	}
	if lineStart != 1 || lineEnd != 1 {
		t.Fatalf("expected single source line, got %d-%d", lineStart, lineEnd)
	}
}

func TestLocateEvidenceRangePrefersOverlapBeforeLaterRepeatedMatch(t *testing.T) {
	documentText := "相同。相同。相同。相同。"
	_, _, _, _, nextByte := locateEvidenceRange(documentText, "相同。相同。", 0)

	charStart, charEnd, _, _, _ := locateEvidenceRange(documentText, "相同。相同。", nextByte)
	if charStart != len([]rune("相同。")) {
		t.Fatalf("expected the overlapping repeated chunk, got start %d", charStart)
	}
	if charEnd != len([]rune("相同。相同。相同。")) {
		t.Fatalf("expected the overlapping repeated chunk to end after the third phrase, got %d", charEnd)
	}
}

func TestBuildDocumentChunksLocatesCollapsedMarkdownChunks(t *testing.T) {
	rag := NewRagService()
	document := model.Document{ID: "doc-markdown", KnowledgeBaseID: "kb-1", Name: "long.md"}
	lines := make([]string, 0, 120)
	for index := 1; index <= 120; index++ {
		lines = append(lines, strings.Repeat("  ", index%3)+"第"+strconv.Itoa(index)+"条记录说明了可追溯证据定位。")
	}
	documentText := strings.Join(lines, "\r\n")

	chunks := rag.BuildDocumentChunks(document, documentText)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple markdown chunks, got %d", len(chunks))
	}
	for index, chunk := range chunks {
		if chunk.CharEnd <= chunk.CharStart || chunk.LineStart <= 0 || chunk.LineEnd < chunk.LineStart {
			t.Fatalf("chunk %d is missing a source location: %+v", index, chunk)
		}
		if chunk.LineEnd > len(lines) {
			t.Fatalf("chunk %d points past the source lines: %+v", index, chunk)
		}
	}
}

func TestExtractDocumentTextFromMarkdown(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.md")
	content := "# 标题\n\n第一段内容。\n第二段内容。\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write markdown file: %v", err)
	}

	text, err := util.ExtractDocumentText(path)
	if err != nil {
		t.Fatalf("extract markdown text: %v", err)
	}

	if !strings.Contains(text, "第一段内容。") {
		t.Fatalf("expected extracted text to contain markdown content, got %q", text)
	}
}

func TestExtractContentPreviewFromMarkdown(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "preview.md")
	content := strings.Repeat("用于摘要生成的内容。", 20)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write markdown file: %v", err)
	}

	preview := util.ExtractContentPreview(path)
	if !strings.Contains(preview, "用于摘要生成的内容") {
		t.Fatalf("expected preview to contain file content, got %q", preview)
	}
	if len([]rune(preview)) > 123 {
		t.Fatalf("expected preview to be truncated to a reasonable length, got %d runes", len([]rune(preview)))
	}
}

func TestAppServiceIndexDocumentWithExtractedText(t *testing.T) {
	embeddingServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			http.NotFound(w, r)
			return
		}
		var request ollamaEmbedRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		vectors := make([][]float64, len(request.Input))
		for index := range vectors {
			vectors[index] = make([]float64, 768)
			vectors[index][index%768] = 1
		}
		_ = json.NewEncoder(w).Encode(ollamaEmbedResponse{Embeddings: vectors})
	}))
	t.Cleanup(embeddingServer.Close)

	dir := t.TempDir()
	path := filepath.Join(dir, "indexed.md")
	content := strings.Repeat("示例文本抽取后进入索引链路。", 80)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write indexed markdown file: %v", err)
	}

	service := NewAppService(nil, NewAppStateStore(""), nil, model.ServerConfig{
		IndexedContentDir: t.TempDir(),
	})
	service.state.Config.Embedding = model.EmbeddingConfig{
		Provider: "ollama",
		BaseURL:  embeddingServer.URL,
		Model:    "test-embedding",
	}
	knowledgeBases := service.ListKnowledgeBases()
	if len(knowledgeBases) == 0 {
		t.Fatal("expected default knowledge base")
	}

	document := model.Document{
		ID:              "doc-indexed",
		KnowledgeBaseID: knowledgeBases[0].ID,
		Name:            "indexed.md",
		Path:            path,
		Status:          "processing",
	}

	indexed, err := service.IndexDocument(document)
	if err != nil {
		t.Fatalf("index document: %v", err)
	}

	if indexed.Status != "indexed" {
		t.Fatalf("expected indexed status, got %s", indexed.Status)
	}
	if !strings.Contains(indexed.ContentPreview, "示例文本抽取后进入索引链路") {
		t.Fatalf("expected content preview to come from extracted text, got %q", indexed.ContentPreview)
	}
	if !indexed.IndexedContentAvailable || indexed.IndexedContentChars == 0 {
		t.Fatalf("expected indexed content snapshot metadata, got %+v", indexed)
	}
}

func TestBuildSparseVector(t *testing.T) {
	vector := BuildSparseVector("混合 hybrid search 支持 sample device max")
	if len(vector.Indices) == 0 {
		t.Fatal("expected sparse vector indices")
	}
	if len(vector.Indices) != len(vector.Values) {
		t.Fatalf("expected indices and values length match, got %d and %d", len(vector.Indices), len(vector.Values))
	}
	if len(vector.Indices) < 5 {
		t.Fatalf("expected more tokens, got %d", len(vector.Indices))
	}
}

func TestSplitSparseTokensAddsChineseNgramsWithoutCrossingBoundaries(t *testing.T) {
	tokens := splitSparseTokens("示例机构的成立时间，位于示例城市")
	set := make(map[string]struct{}, len(tokens))
	for _, token := range tokens {
		set[token] = struct{}{}
	}

	for _, token := range []string{
		"示", "例", "机", "构", "成", "立", "时", "间",
		"示例", "机构", "成立", "时间", "城市",
		"示例机", "例机构", "成立时", "立时间",
	} {
		if _, ok := set[token]; !ok {
			t.Errorf("expected sparse token %q, got %v", token, tokens)
		}
	}

	for _, token := range []string{"构，", "，位", "机构位", "时间位"} {
		if _, ok := set[token]; ok {
			t.Errorf("did not expect sparse token crossing punctuation boundary %q", token)
		}
	}
}

func TestRRFFusion(t *testing.T) {
	dense := []SearchResult{
		{ID: "a", Score: 0.9},
		{ID: "b", Score: 0.8},
		{ID: "c", Score: 0.7},
	}
	sparse := []SearchResult{
		{ID: "b", Score: 0.95},
		{ID: "d", Score: 0.6},
		{ID: "a", Score: 0.55},
	}

	merged := rrfFusion(dense, sparse, 4)
	if len(merged) < 3 {
		t.Fatalf("expected merged results, got %d", len(merged))
	}
	if merged[0].ID != "a" && merged[0].ID != "b" {
		t.Fatalf("expected top1 to be a or b, got %s", merged[0].ID)
	}
	if merged[0].ID == "b" && merged[1].ID != "a" {
		t.Fatalf("expected a to rank near top, got %s", merged[1].ID)
	}
	byID := make(map[string]SearchResult)
	for _, item := range merged {
		byID[item.ID] = item
	}
	channels, ok := byID["a"].Payload[qdrantPayloadRetrievalChannels].([]string)
	if !ok || len(channels) != 2 || channels[0] != "dense" || channels[1] != "sparse" {
		t.Fatalf("expected a to carry dense and sparse channels, got %#v", byID["a"].Payload[qdrantPayloadRetrievalChannels])
	}
	if byID["a"].Payload[qdrantPayloadDenseRank] != 1 || byID["a"].Payload[qdrantPayloadSparseRank] != 3 {
		t.Fatalf("expected a rank metadata, got %#v", byID["a"].Payload)
	}
	sparseOnlyChannels, ok := byID["d"].Payload[qdrantPayloadRetrievalChannels].([]string)
	if !ok || len(sparseOnlyChannels) != 1 || sparseOnlyChannels[0] != "sparse" {
		t.Fatalf("expected d to carry sparse-only channel, got %#v", byID["d"].Payload[qdrantPayloadRetrievalChannels])
	}
}

func TestSearchHybridFallsBackToDenseResults(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/points/search") {
			http.NotFound(w, r)
			return
		}
		call := atomic.AddInt32(&calls, 1)
		var req qdrantSearchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode search request: %v", err)
		}
		if call == 2 {
			http.Error(w, "sparse fallback unavailable", http.StatusInternalServerError)
			return
		}
		resp := qdrantSearchResponse{
			Result: []qdrantScoredPoint{
				{
					ID:    "chunk-dense-1",
					Score: 0.91,
					Payload: map[string]any{
						"chunk_id":          "chunk-dense-1",
						"text":              "dense result one",
						"document_id":       "doc-1",
						"document_name":     "Doc 1",
						"knowledge_base_id": "kb-1",
						"chunk_index":       0,
					},
				},
				{
					ID:    "chunk-dense-2",
					Score: 0.87,
					Payload: map[string]any{
						"chunk_id":          "chunk-dense-2",
						"text":              "dense result two",
						"document_id":       "doc-2",
						"document_name":     "Doc 2",
						"knowledge_base_id": "kb-1",
						"chunk_index":       1,
					},
				},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Fatalf("encode qdrant response: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	rag := NewRagService()
	qdrant := NewQdrantService(model.ServerConfig{
		QdrantURL:        server.URL,
		QdrantVectorSize: 4,
		QdrantDistance:   "cosine",
	})
	rag.SetQdrantService(qdrant)

	results, err := rag.SearchHybrid(t.Context(), qdrant, "kb-1", []float64{0.2, 0.4, 0.1, 0.3}, BuildSparseVector("示例机构 人员"), 2, nil)
	if err != nil {
		t.Fatalf("search hybrid: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected dense fallback results size 2, got %d", len(results))
	}
	if results[0].ID != "chunk-dense-1" {
		t.Fatalf("expected first dense result, got %s", results[0].ID)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("expected one legacy dense search attempt, got %d", calls)
	}
}

func TestSearchHybridUsesSparseQuery(t *testing.T) {
	var denseQueries int32
	var sparseQueries int32
	var legacySearches int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/points/search") {
			atomic.AddInt32(&legacySearches, 1)
			http.Error(w, "legacy search should not be used", http.StatusBadRequest)
			return
		}
		if !strings.Contains(r.URL.Path, "/points/query") {
			http.NotFound(w, r)
			return
		}
		var req qdrantQueryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode query request: %v", err)
		}
		resultID := "chunk-dense"
		if req.Using == qdrantSparseVectorName {
			atomic.AddInt32(&sparseQueries, 1)
			resultID = "chunk-sparse"
		} else if req.Using == qdrantDenseVectorName {
			atomic.AddInt32(&denseQueries, 1)
		}

		resp := map[string]any{
			"result": map[string]any{
				"points": []qdrantScoredPoint{
					{
						ID:    resultID,
						Score: 0.91,
						Payload: map[string]any{
							"chunk_id":          resultID,
							"text":              resultID + " result",
							"document_id":       "doc-1",
							"document_name":     "Doc 1",
							"knowledge_base_id": "kb-1",
							"chunk_index":       0,
						},
					},
				},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Fatalf("encode qdrant response: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	rag := NewRagService()
	qdrant := NewQdrantService(model.ServerConfig{
		QdrantURL:        server.URL,
		QdrantVectorSize: 4,
		QdrantDistance:   "cosine",
	})

	results, err := rag.SearchHybrid(t.Context(), qdrant, "kb-1", []float64{0.2, 0.4, 0.1, 0.3}, BuildSparseVector("示例机构 人员"), 2, nil)
	if err != nil {
		t.Fatalf("search hybrid: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected dense and sparse results, got %d", len(results))
	}
	if atomic.LoadInt32(&denseQueries) == 0 || atomic.LoadInt32(&sparseQueries) == 0 {
		t.Fatalf("expected dense and sparse query attempts, got dense=%d sparse=%d", denseQueries, sparseQueries)
	}
	if atomic.LoadInt32(&legacySearches) != 0 {
		t.Fatalf("expected no legacy search fallback, got %d", legacySearches)
	}
}

func TestSearchDenseParsesNamedVectorQueryResponse(t *testing.T) {
	var denseQueries int32
	var legacySearches int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/points/search") {
			atomic.AddInt32(&legacySearches, 1)
			http.Error(w, `{"status":{"error":"Wrong input: Collection requires specified vector name in the request, available names: dense, sparse"}}`, http.StatusBadRequest)
			return
		}
		if !strings.Contains(r.URL.Path, "/points/query") {
			http.NotFound(w, r)
			return
		}
		atomic.AddInt32(&denseQueries, 1)
		var req qdrantQueryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode query request: %v", err)
		}
		if req.Using != qdrantDenseVectorName {
			t.Fatalf("expected dense vector name, got %q", req.Using)
		}

		resp := map[string]any{
			"result": map[string]any{
				"points": []qdrantScoredPoint{
					{
						ID:    "chunk-dense",
						Score: 0.93,
						Payload: map[string]any{
							"chunk_id":          "chunk-dense",
							"text":              "dense result",
							"document_id":       "doc-1",
							"document_name":     "Doc 1",
							"knowledge_base_id": "kb-1",
							"chunk_index":       0,
						},
					},
				},
			},
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Fatalf("encode qdrant response: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	qdrant := NewQdrantService(model.ServerConfig{
		QdrantURL:        server.URL,
		QdrantVectorSize: 4,
		QdrantDistance:   "cosine",
	})

	results, err := qdrant.Search(t.Context(), "kb-30", []float64{0.2, 0.4, 0.1, 0.3}, 2, nil)
	if err != nil {
		t.Fatalf("search dense: %v", err)
	}
	if len(results) != 1 || results[0].ID != "chunk-dense" {
		t.Fatalf("unexpected dense results: %#v", results)
	}
	if atomic.LoadInt32(&denseQueries) != 1 {
		t.Fatalf("expected one dense query, got %d", denseQueries)
	}
	if atomic.LoadInt32(&legacySearches) != 0 {
		t.Fatalf("expected no legacy search fallback, got %d", legacySearches)
	}
}

func TestMultiQueryDeduplication(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/embeddings" {
			var request openAIEmbeddingRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			data := make([]map[string]any, len(request.Input))
			for index := range request.Input {
				data[index] = map[string]any{
					"embedding": []float64{1, 0, 0, 0},
					"index":     index,
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			return
		}
		if strings.Contains(r.URL.Path, "/points/search") {
			call := atomic.AddInt32(&calls, 1)
			var resp qdrantSearchResponse
			if call == 1 {
				resp.Result = []qdrantScoredPoint{
					{
						ID:    "chunk-1",
						Score: 0.9,
						Payload: map[string]any{
							"chunk_id":          "chunk-1",
							"text":              "片段一",
							"document_id":       "doc-1",
							"document_name":     "Doc 1",
							"knowledge_base_id": "kb-1",
							"chunk_index":       0,
						},
					},
					{
						ID:    "chunk-2",
						Score: 0.8,
						Payload: map[string]any{
							"chunk_id":          "chunk-2",
							"text":              "片段二",
							"document_id":       "doc-2",
							"document_name":     "Doc 2",
							"knowledge_base_id": "kb-1",
							"chunk_index":       1,
						},
					},
				}
			} else {
				resp.Result = []qdrantScoredPoint{
					{
						ID:    "chunk-1",
						Score: 0.95,
						Payload: map[string]any{
							"chunk_id":          "chunk-1",
							"text":              "片段一",
							"document_id":       "doc-1",
							"document_name":     "Doc 1",
							"knowledge_base_id": "kb-1",
							"chunk_index":       0,
						},
					},
					{
						ID:    "chunk-3",
						Score: 0.7,
						Payload: map[string]any{
							"chunk_id":          "chunk-3",
							"text":              "片段三",
							"document_id":       "doc-3",
							"document_name":     "Doc 3",
							"knowledge_base_id": "kb-1",
							"chunk_index":       2,
						},
					},
				}
			}
			if err := json.NewEncoder(w).Encode(resp); err != nil {
				t.Fatalf("encode qdrant response: %v", err)
			}
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	rag := NewRagService()
	qdrant := NewQdrantService(model.ServerConfig{
		QdrantURL:        server.URL,
		QdrantVectorSize: 4,
		QdrantDistance:   "cosine",
	})
	rag.SetQdrantService(qdrant)

	results, err := rag.MultiQuerySearch(
		t.Context(),
		[]string{"  Foo", "foo", "Bar"},
		"kb-1",
		3,
		0,
		model.EmbeddingModelConfig{Provider: "openai", BaseURL: server.URL, Model: "test-embedding"},
	)
	if err != nil {
		t.Fatalf("multi query search: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 unique chunks, got %d", len(results))
	}
	if results[0].ID != "chunk-1" {
		t.Fatalf("expected top chunk-1, got %s", results[0].ID)
	}
	if results[0].Score != 0.95 {
		t.Fatalf("expected chunk-1 score 0.95, got %v", results[0].Score)
	}
}

func TestLLMQueryRewriterParsing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			resp := openAIChatResponse{
				ID:      "chatcmpl-test",
				Object:  "chat.completion",
				Created: 123,
				Model:   "test-model",
				Choices: []model.ChatCompletionChoice{
					{
						Index: 0,
						Message: model.ChatMessage{
							Role:    "assistant",
							Content: "- 查询一\n• 查询二\n\n* 查询三\n- 查询一",
						},
					},
				},
			}
			if err := json.NewEncoder(w).Encode(resp); err != nil {
				t.Fatalf("encode chat response: %v", err)
			}
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	llm := &LLMService{client: server.Client()}
	rewriter := NewLLMQueryRewriter(llm)
	chatConfig := model.ChatModelConfig{
		Provider: "openai",
		BaseURL:  server.URL,
		Model:    "test-model",
	}

	result, err := rewriter.Rewrite(t.Context(), "示例问题", []string{"示例上下文1", "示例上下文2"}, chatConfig, 3)
	if err != nil {
		t.Fatalf("rewrite query: %v", err)
	}
	if len(result.RewrittenQueries) != 3 {
		t.Fatalf("expected at most 3 rewritten queries, got %d", len(result.RewrittenQueries))
	}
	assertContains := func(target string) {
		for _, item := range result.RewrittenQueries {
			if item == target {
				return
			}
		}
		t.Fatalf("expected queries to contain %s", target)
	}
	assertContains("查询一")
	assertContains("查询二")
	assertContains("查询三")
	for _, item := range result.RewrittenQueries {
		if item == "示例问题" {
			t.Fatal("expected original query to be merged by the retrieval caller, not the rewriter")
		}
	}
}

func TestLLMQueryRewriterConcurrentRequestParameters(t *testing.T) {
	type observedRequest struct {
		request openAIChatRequest
		auth    string
	}
	requests := make(chan observedRequest, 2)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request openAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- observedRequest{request: request, auth: r.Header.Get("Authorization")}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		variants := make([]string, 0, 6)
		for i := 1; i <= 6; i++ {
			variants = append(variants, request.Model+"-variant-"+strconv.Itoa(i))
		}
		_ = json.NewEncoder(w).Encode(openAIChatResponse{
			Model: request.Model,
			Choices: []model.ChatCompletionChoice{{
				Message: model.ChatMessage{Role: "assistant", Content: strings.Join(variants, "\n")},
			}},
		})
	}))
	t.Cleanup(server.Close)

	rewriter := NewLLMQueryRewriter(&LLMService{client: server.Client()})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	inputs := []struct {
		query       string
		history     string
		config      model.ChatModelConfig
		maxVariants int
	}{
		{"query-one", "history-one", model.ChatModelConfig{Provider: "openai", BaseURL: server.URL, Model: "model-one", APIKey: "synthetic-one", Temperature: 0.1}, 1},
		{"query-five", "history-five", model.ChatModelConfig{Provider: "openai", BaseURL: server.URL, Model: "model-five", APIKey: "synthetic-five", Temperature: 0.9}, 5},
	}
	type rewriteOutcome struct {
		index  int
		result QueryRewriteResult
		err    error
	}
	outcomes := make(chan rewriteOutcome, len(inputs))
	for index, input := range inputs {
		go func() {
			result, err := rewriter.Rewrite(ctx, input.query, []string{input.history}, input.config, input.maxVariants)
			outcomes <- rewriteOutcome{index: index, result: result, err: err}
		}()
	}

	observed := make([]observedRequest, 0, len(inputs))
	for range inputs {
		select {
		case request := <-requests:
			observed = append(observed, request)
		case <-ctx.Done():
			t.Fatal("concurrent rewrite requests did not both reach the HTTP server")
		}
	}
	// Neither request can finish before both have reached the shared rewriter's upstream.
	close(release)
	seen := make(map[string]bool, len(inputs))
	for _, item := range observed {
		if len(item.request.Messages) != 1 {
			t.Fatalf("expected one rewrite prompt, got %v", item.request.Messages)
		}
		prompt := item.request.Messages[0].Content
		matched := false
		for _, input := range inputs {
			if !strings.Contains(prompt, "原始问题："+input.query+"\n") {
				continue
			}
			matched = true
			if seen[input.query] {
				t.Fatalf("duplicate rewrite request for %s", input.query)
			}
			seen[input.query] = true
			if item.request.Model != input.config.Model || item.request.Temperature != input.config.Temperature || item.auth != "Bearer "+input.config.APIKey {
				t.Fatalf("rewrite request for %s used another caller's config: %+v", input.query, item)
			}
			if !strings.Contains(prompt, "改写为"+strconv.Itoa(input.maxVariants)+"个") || !strings.Contains(prompt, "对话历史："+input.history+"\n") {
				t.Fatalf("rewrite prompt for %s lost request-local parameters: %s", input.query, prompt)
			}
		}
		if !matched {
			t.Fatalf("unexpected rewrite prompt: %s", prompt)
		}
	}
	for range inputs {
		select {
		case outcome := <-outcomes:
			input := inputs[outcome.index]
			if outcome.err != nil {
				t.Fatalf("rewrite %s: %v", input.query, outcome.err)
			}
			if outcome.result.OriginalQuery != input.query || len(outcome.result.RewrittenQueries) != input.maxVariants {
				t.Fatalf("rewrite %s returned incorrect query or limit: %+v", input.query, outcome.result)
			}
			for _, query := range outcome.result.RewrittenQueries {
				if !strings.HasPrefix(query, input.config.Model+"-variant-") {
					t.Fatalf("rewrite %s received another model's output: %s", input.query, query)
				}
			}
		case <-ctx.Done():
			t.Fatal("concurrent rewrites did not finish")
		}
	}
}

func TestLLMQueryRewriterVariantLimits(t *testing.T) {
	prompts := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request openAIChatRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 1 {
			http.Error(w, "invalid rewrite request", http.StatusBadRequest)
			return
		}
		prompts <- request.Messages[0].Content
		_ = json.NewEncoder(w).Encode(openAIChatResponse{
			Choices: []model.ChatCompletionChoice{{
				Message: model.ChatMessage{Role: "assistant", Content: "one\ntwo\nthree\nfour\nfive\nsix"},
			}},
		})
	}))
	t.Cleanup(server.Close)
	rewriter := NewLLMQueryRewriter(&LLMService{client: server.Client()})
	config := model.ChatModelConfig{Provider: "openai", BaseURL: server.URL, Model: "synthetic-model"}
	for _, test := range []struct {
		limit int
		want  int
	}{{-1, 3}, {0, 3}, {1, 1}, {3, 3}, {5, 5}, {9, 5}} {
		t.Run(strconv.Itoa(test.limit), func(t *testing.T) {
			result, err := rewriter.Rewrite(t.Context(), "query", nil, config, test.limit)
			if err != nil {
				t.Fatalf("rewrite query: %v", err)
			}
			if len(result.RewrittenQueries) != test.want {
				t.Fatalf("expected %d variants for limit %d, got %v", test.want, test.limit, result.RewrittenQueries)
			}
			if prompt := <-prompts; !strings.Contains(prompt, "改写为"+strconv.Itoa(test.want)+"个") {
				t.Fatalf("expected normalized variant limit in prompt, got %s", prompt)
			}
		})
	}
}

func TestLLMQueryRewriterCancelsUpstreamRequest(t *testing.T) {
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
	rewriter := NewLLMQueryRewriter(&LLMService{client: server.Client()})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := rewriter.Rewrite(ctx, "query", nil, model.ChatModelConfig{Provider: "openai", BaseURL: server.URL, Model: "synthetic-model"}, 3)
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("rewrite request did not reach the HTTP server")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected rewrite context cancellation, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rewrite did not stop after context cancellation")
	}
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("rewrite cancellation did not reach the upstream HTTP request")
	}
}

func TestLLMQueryRewriterRejectsDegradedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(openAIChatResponse{
			Error: &openAICompatibleErrorPayload{Message: "rewrite unavailable"},
		})
	}))
	t.Cleanup(server.Close)

	llm := &LLMService{client: server.Client()}
	rewriter := NewLLMQueryRewriter(llm)
	chatConfig := model.ChatModelConfig{
		Provider: "openai",
		BaseURL:  server.URL,
		Model:    "test-model",
	}

	result, err := rewriter.Rewrite(t.Context(), "示例问题", nil, chatConfig, 3)
	if err == nil {
		t.Fatal("expected degraded model response to fail query rewrite")
	}
	if len(result.RewrittenQueries) != 0 {
		t.Fatalf("expected no rewritten queries, got %v", result.RewrittenQueries)
	}
}
