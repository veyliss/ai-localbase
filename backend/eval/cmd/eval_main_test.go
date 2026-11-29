package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-localbase/eval/offline"
	"ai-localbase/eval/report"
	"ai-localbase/internal/model"
	"ai-localbase/internal/service"
)

func TestBuildEvalOverrides(t *testing.T) {
	overrides, err := buildEvalOverrides(evalOverridesInput{
		knowledgeBaseID:                " kb-eval ",
		retrievalTopKDocument:          7,
		retrievalCandidateTopKDocument: 14,
		retrievalTopKKnowledgeBase:     11,
		retrievalCandidateTopKAllDocs:  40,
		retrievalMaxChunksPerDocument:  3,
		retrievalMaxContextChars:       3200,
		retrievalAutoExpand:            "true",
		retrievalSearchMode:            "hybrid",
		retrievalRerankStrategy:        "semantic",
		retrievalQueryRewrite:          "false",
		retrievalQueryRewriteVariants:  4,
		evalEmbeddingBaseURL:           " http://localhost:11434 ",
		evalChatBaseURL:                " http://localhost:11435 ",
		evalPathMap:                    "/app=.",
		evalAllowMissingSources:        true,
	})
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if overrides.knowledgeBaseID != "kb-eval" {
		t.Fatalf("expected trimmed knowledge base id, got %q", overrides.knowledgeBaseID)
	}
	if overrides.retrievalTopKDocument != 7 {
		t.Fatalf("expected retrievalTopKDocument 7, got %d", overrides.retrievalTopKDocument)
	}
	if overrides.retrievalCandidateTopKDocument != 14 {
		t.Fatalf("expected retrievalCandidateTopKDocument 14, got %d", overrides.retrievalCandidateTopKDocument)
	}
	if overrides.retrievalTopKKnowledgeBase != 11 {
		t.Fatalf("expected retrievalTopKKnowledgeBase 11, got %d", overrides.retrievalTopKKnowledgeBase)
	}
	if overrides.retrievalCandidateTopKAllDocs != 40 {
		t.Fatalf("expected retrievalCandidateTopKAllDocs 40, got %d", overrides.retrievalCandidateTopKAllDocs)
	}
	if overrides.retrievalMaxChunksPerDocument != 3 {
		t.Fatalf("expected retrievalMaxChunksPerDocument 3, got %d", overrides.retrievalMaxChunksPerDocument)
	}
	if overrides.retrievalMaxContextChars != 3200 {
		t.Fatalf("expected retrievalMaxContextChars 3200, got %d", overrides.retrievalMaxContextChars)
	}
	if overrides.retrievalAutoExpand == nil || !*overrides.retrievalAutoExpand {
		t.Fatal("expected retrievalAutoExpand to be true")
	}
	if overrides.retrievalSearchMode != "hybrid" {
		t.Fatalf("expected retrievalSearchMode hybrid, got %q", overrides.retrievalSearchMode)
	}
	if overrides.retrievalRerankStrategy != "semantic" {
		t.Fatalf("expected retrievalRerankStrategy semantic, got %q", overrides.retrievalRerankStrategy)
	}
	if overrides.retrievalQueryRewrite == nil || *overrides.retrievalQueryRewrite {
		t.Fatal("expected retrievalQueryRewrite to be false")
	}
	if overrides.retrievalQueryRewriteVariants != 4 {
		t.Fatalf("expected retrievalQueryRewriteVariants 4, got %d", overrides.retrievalQueryRewriteVariants)
	}
	if overrides.evalEmbeddingBaseURL != "http://localhost:11434" {
		t.Fatalf("expected trimmed evalEmbeddingBaseURL, got %q", overrides.evalEmbeddingBaseURL)
	}
	if overrides.evalChatBaseURL != "http://localhost:11435" {
		t.Fatalf("expected trimmed evalChatBaseURL, got %q", overrides.evalChatBaseURL)
	}
	if len(overrides.evalPathMaps) != 1 || overrides.evalPathMaps[0].from != "/app" || overrides.evalPathMaps[0].to == "." {
		t.Fatalf("expected absolute /app path map, got %#v", overrides.evalPathMaps)
	}
	if !overrides.evalAllowMissingSources {
		t.Fatal("expected evalAllowMissingSources to be true")
	}
}

func TestBuildEvalOverridesRejectsInvalidBool(t *testing.T) {
	_, err := buildEvalOverrides(evalOverridesInput{retrievalAutoExpand: "maybe"})
	if err == nil {
		t.Fatal("expected invalid boolean value error")
	}
}

func TestBuildEvalOverridesRejectsInvalidStrategy(t *testing.T) {
	if _, err := buildEvalOverrides(evalOverridesInput{retrievalSearchMode: "bm25"}); err == nil {
		t.Fatal("expected invalid search mode error")
	}
	if _, err := buildEvalOverrides(evalOverridesInput{retrievalRerankStrategy: "random"}); err == nil {
		t.Fatal("expected invalid rerank strategy error")
	}
	if _, err := buildEvalOverrides(evalOverridesInput{retrievalQueryRewrite: "maybe"}); err == nil {
		t.Fatal("expected invalid query rewrite error")
	}
	if _, err := buildEvalOverrides(evalOverridesInput{evalPathMap: "/app"}); err == nil {
		t.Fatal("expected invalid eval path map error")
	}
}

func TestRewriteEvalPath(t *testing.T) {
	rules := []evalPathMapRule{{from: "/app", to: "/workspace/backend"}}
	if actual := rewriteEvalPath("/app/data/uploads/demo.csv", rules); actual != "/workspace/backend/data/uploads/demo.csv" {
		t.Fatalf("unexpected mapped path: %s", actual)
	}
	if actual := rewriteEvalPath("/other/data/uploads/demo.csv", rules); actual != "/other/data/uploads/demo.csv" {
		t.Fatalf("unexpected unchanged path: %s", actual)
	}
}

func TestValidateEvalDatasetSources(t *testing.T) {
	knowledgeBases := map[string]model.KnowledgeBase{
		"kb-1": {
			ID:   "kb-1",
			Name: "主知识库",
			Documents: []model.Document{{
				ID: "doc-active",
			}},
		},
	}
	ds := &offline.Dataset{Cases: []offline.GroundTruthCase{
		{
			ID:       "case-ok",
			Question: "有效问题",
			SourceDocuments: []offline.SourceDocument{{
				KnowledgeBaseID: "kb-1",
				DocumentID:      "doc-active",
			}},
		},
		{
			ID:       "case-missing-doc",
			Question: "失效文档问题",
			SourceDocuments: []offline.SourceDocument{{
				KnowledgeBaseID: "kb-1",
				DocumentID:      "doc-stale",
			}},
		},
		{
			ID:       "case-missing-kb",
			Question: "失效知识库问题",
			SourceDocuments: []offline.SourceDocument{{
				KnowledgeBaseID: "kb-missing",
				DocumentID:      "doc-active",
			}},
		},
	}}

	issues := validateEvalDatasetSources(ds, knowledgeBases, "")
	if len(issues) != 2 {
		t.Fatalf("expected 2 source issues, got %#v", issues)
	}
	if issues[0].CaseID != "case-missing-doc" || issues[0].Reason != "文档不存在于当前知识库" {
		t.Fatalf("unexpected missing doc issue: %#v", issues[0])
	}
	if issues[1].CaseID != "case-missing-kb" || issues[1].Reason != "知识库不存在" {
		t.Fatalf("unexpected missing kb issue: %#v", issues[1])
	}
	formatted := formatEvalDatasetSourceIssues(issues, 1)
	if formatted == "" || !strings.Contains(formatted, "case-missing-doc") || !strings.Contains(formatted, "还有 1 处问题") {
		t.Fatalf("unexpected formatted issues: %q", formatted)
	}
}

func TestValidateEvalDatasetSourcesUsesOverrideKnowledgeBase(t *testing.T) {
	knowledgeBases := map[string]model.KnowledgeBase{
		"kb-override": {
			ID: "kb-override",
			Documents: []model.Document{{
				ID: "doc-active",
			}},
		},
	}
	ds := &offline.Dataset{Cases: []offline.GroundTruthCase{{
		ID: "case-override",
		SourceDocuments: []offline.SourceDocument{{
			KnowledgeBaseID: "kb-old",
			DocumentID:      "doc-active",
		}},
	}}}

	if issues := validateEvalDatasetSources(ds, knowledgeBases, "kb-override"); len(issues) != 0 {
		t.Fatalf("expected override knowledge base to validate source document, got %#v", issues)
	}
}

func TestValidateEvalDatasetSourcesExcludesFixtureCases(t *testing.T) {
	knowledgeBases := map[string]model.KnowledgeBase{
		"kb-current": {
			ID:        "kb-current",
			Documents: []model.Document{{ID: "doc-current"}},
		},
	}
	ds := &offline.Dataset{Cases: []offline.GroundTruthCase{
		{
			ID: "fixture-case",
			SourceDocuments: []offline.SourceDocument{{
				KnowledgeBaseID: "kb-old",
				DocumentID:      "doc-upload-from-another-run",
			}},
		},
		{
			ID: "regular-case",
			SourceDocuments: []offline.SourceDocument{{
				KnowledgeBaseID: "kb-current",
				DocumentID:      "doc-stale",
			}},
		},
	}}

	issues := validateEvalDatasetSourcesExcluding(ds, knowledgeBases, "kb-current", map[string]struct{}{"fixture-case": {}})
	if len(issues) != 1 || issues[0].CaseID != "regular-case" {
		t.Fatalf("expected only non-fixture source issue, got %#v", issues)
	}
}

func TestApplyEvalOverrides(t *testing.T) {
	serverConfig := applyEvalOverrides(model.ServerConfig{
		EvalKnowledgeBaseID:            "kb-default",
		RetrievalTopKDocument:          6,
		RetrievalCandidateTopKDocument: 12,
		RetrievalTopKKnowledgeBase:     10,
		RetrievalCandidateTopKAllDocs:  32,
		RetrievalMaxChunksPerDocument:  2,
		RetrievalMaxContextChars:       2400,
		RetrievalEnableAutoExpand:      false,
	}, evalOverrides{
		knowledgeBaseID:                "kb-override",
		retrievalTopKDocument:          8,
		retrievalCandidateTopKDocument: 16,
		retrievalTopKKnowledgeBase:     12,
		retrievalCandidateTopKAllDocs:  48,
		retrievalMaxChunksPerDocument:  4,
		retrievalMaxContextChars:       3600,
		retrievalAutoExpand:            boolPtr(true),
	})

	if serverConfig.EvalKnowledgeBaseID != "kb-override" {
		t.Fatalf("expected EvalKnowledgeBaseID kb-override, got %q", serverConfig.EvalKnowledgeBaseID)
	}
	if serverConfig.RetrievalTopKDocument != 8 {
		t.Fatalf("expected RetrievalTopKDocument 8, got %d", serverConfig.RetrievalTopKDocument)
	}
	if serverConfig.RetrievalCandidateTopKDocument != 16 {
		t.Fatalf("expected RetrievalCandidateTopKDocument 16, got %d", serverConfig.RetrievalCandidateTopKDocument)
	}
	if serverConfig.RetrievalTopKKnowledgeBase != 12 {
		t.Fatalf("expected RetrievalTopKKnowledgeBase 12, got %d", serverConfig.RetrievalTopKKnowledgeBase)
	}
	if serverConfig.RetrievalCandidateTopKAllDocs != 48 {
		t.Fatalf("expected RetrievalCandidateTopKAllDocs 48, got %d", serverConfig.RetrievalCandidateTopKAllDocs)
	}
	if serverConfig.RetrievalMaxChunksPerDocument != 4 {
		t.Fatalf("expected RetrievalMaxChunksPerDocument 4, got %d", serverConfig.RetrievalMaxChunksPerDocument)
	}
	if serverConfig.RetrievalMaxContextChars != 3600 {
		t.Fatalf("expected RetrievalMaxContextChars 3600, got %d", serverConfig.RetrievalMaxContextChars)
	}
	if !serverConfig.RetrievalEnableAutoExpand {
		t.Fatal("expected RetrievalEnableAutoExpand true")
	}
}

func TestBuildRunID(t *testing.T) {
	runID := buildRunID("baseline", "", "Hybrid Search V1", time.Date(2026, 5, 7, 10, 11, 12, 0, time.UTC))
	if runID != "baseline_20260507-101112_hybrid-search-v1" {
		t.Fatalf("unexpected runID: %s", runID)
	}
}

func TestBuildRunIDUsesCustomPrefix(t *testing.T) {
	runID := buildRunID("baseline", "eval.custom", "", time.Date(2026, 5, 7, 10, 11, 12, 0, time.UTC))
	if runID != "eval-custom_20260507-101112" {
		t.Fatalf("unexpected runID: %s", runID)
	}
}

func TestBuildSummaryAnswerUsesEvidenceOnly(t *testing.T) {
	chunks := []offline.RetrievedChunkInfo{
		{DocumentID: "private-doc", ChunkID: "private-chunk", Score: 0.93, Text: "Qdrant 的 payload 可以存储能够表示为 JSON 的任意信息。"},
	}

	answer := buildSummaryAnswer("无关问题", chunks)
	if !strings.Contains(answer, "payload") {
		t.Fatalf("expected evidence text in fallback answer, got %q", answer)
	}
	for _, marker := range []string{"private-doc", "private-chunk", "0.9300", "..."} {
		if strings.Contains(answer, marker) {
			t.Fatalf("fallback answer should not contain evaluator metadata %q: %q", marker, answer)
		}
	}

	faithfulness := offline.EvaluateFaithfulness(answer, chunks)
	if !faithfulness.Evaluated || faithfulness.UnsupportedClaimCount != 0 {
		t.Fatalf("expected evidence-only fallback to be fully supported, got %#v", faithfulness)
	}
}

func TestBuildSummaryAnswerMarksMissingEvidenceAsAbstention(t *testing.T) {
	answer := buildSummaryAnswer("无关问题", nil)
	faithfulness := offline.EvaluateFaithfulness(answer, nil)
	if faithfulness.Evaluated || faithfulness.ClaimCount != 0 || faithfulness.UnsupportedClaimCount != 0 {
		t.Fatalf("expected missing-evidence fallback to be excluded from factual claims, got %#v", faithfulness)
	}
}

func TestEvalFailureReason(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hitRate  float64
		category string
		want     string
	}{
		{"successful run", 1, "", ""},
		{"hit rate boundary", 0.5, "", ""},
		{"low hit rate", 0.49, "", "低于 50%"},
		{"generation failure with complete retrieval hits", 1, offline.FailureCategoryRuntimeError, "运行错误"},
		{"retrieval failure", 0, offline.FailureCategoryRuntimeError, "运行错误"},
		{"ordinary retrieval miss", 0.8, offline.FailureCategoryRecallMiss, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpt := &report.Report{Metrics: report.Metrics{HitRate: tc.hitRate}, Cases: []report.CaseReport{{FailureCategory: tc.category}}}
			got := evalFailureReason(rpt)
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("exit reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveGenerationMode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mockMode bool
		realLLM  bool
		want     report.GenerationMode
	}{
		{name: "mock", mockMode: true, want: report.GenerationModeMock},
		{name: "mock overrides real llm", mockMode: true, realLLM: true, want: report.GenerationModeMock},
		{name: "retrieval summary", want: report.GenerationModeRetrievalSummary},
		{name: "real llm", realLLM: true, want: report.GenerationModeLLM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveGenerationMode(tc.mockMode, tc.realLLM); got != tc.want {
				t.Fatalf("expected generation mode %q, got %q", tc.want, got)
			}
		})
	}
}

func TestRealEvalRetrievalKeepsUpstreamDetailsOutOfReports(t *testing.T) {
	const upstreamDetail = "synthetic confidential upstream detail"
	var embedRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/api/embed" {
			embedRequests.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":%q}`, upstreamDetail)
			return
		}
		_, _ = fmt.Fprint(w, `{"result":{}}`)
	}))
	defer server.Close()

	cfg := model.ServerConfig{
		IndexedContentDir: t.TempDir(),
		StagingDir:        t.TempDir(),
		QdrantURL:         server.URL,
		QdrantVectorSize:  3,
		OllamaBaseURL:     server.URL,
	}
	statePath := filepath.Join(t.TempDir(), "app-state.json")
	state := fmt.Sprintf(`{"config":{"embedding":{"provider":"ollama","baseUrl":%q,"model":"synthetic-embedding"}},"knowledgeBases":{"kb-test":{"id":"kb-test","documents":[{"id":"doc-test","status":"indexed"}]}}}`, server.URL)
	if err := os.WriteFile(statePath, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	app := service.NewAppService(service.NewQdrantService(cfg), service.NewAppStateStore(statePath), nil, cfg)
	kbID, err := app.ResolveKnowledgeBaseID("")
	if err != nil {
		t.Fatal(err)
	}
	item := offline.GroundTruthCase{ID: "synthetic", Question: "合成机构成立于哪年？"}
	runtime := &realEvalRuntime{
		appService: app,
		casesByID:  map[string]offline.GroundTruthCase{item.ID: item},
	}
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{item}}
	evaluator := offline.NewEvaluator(runtime.retrieval, runtime.generation, offline.EvaluatorConfig{})
	results, err := evaluator.Run(t.Context(), dataset)
	if err != nil || embedRequests.Load() == 0 {
		t.Fatal("evaluation must reach the upstream stub and classify its failure")
	}

	rpt := report.BuildReport("synthetic", "samples.json", results, dataset, 0.5)
	record := rpt.Cases[0]
	if record.FailureCategory != offline.FailureCategoryRuntimeError || !strings.Contains(record.Error, "检索服务调用失败") {
		t.Fatal("the report must identify the retrieval failure")
	}
	for _, detail := range []string{upstreamDetail, kbID, server.URL} {
		if strings.Contains(record.Error, detail) || strings.Contains(record.FailureReason, detail) {
			t.Fatal("upstream details must not appear in a case report")
		}
	}
}

func TestEvalEmbeddingConnectionOverrideKeepsOriginalIndexEndpoint(t *testing.T) {
	const source = "http://host.docker.internal:11434"
	const connection = "http://localhost:11434"
	cfg := model.ServerConfig{OllamaBaseURL: source, IndexedContentDir: t.TempDir(), StagingDir: t.TempDir()}
	runtime := &realEvalRuntime{appService: service.NewAppService(nil, nil, nil, cfg)}
	configured, indexed := runtime.evalEmbeddingConfig()
	if configured.BaseURL != source || indexed != "" {
		t.Fatalf("unexpected default embedding endpoints: %q, %q", configured.BaseURL, indexed)
	}
	runtime.overrides.evalEmbeddingBaseURL = connection
	transport, indexed := runtime.evalEmbeddingConfig()
	configured.BaseURL = connection
	if transport != configured || indexed != source {
		t.Fatal("connection override must preserve the configured model and index endpoint")
	}
}

func TestBuildRealLLMPromptUsesOnlyEvidenceNumbersAndText(t *testing.T) {
	chunks := []offline.RetrievedChunkInfo{
		{Text: "第一条证据。", DocumentID: "internal-doc-A", ChunkID: "internal-chunk-A", Score: 0.8941},
		{Text: "第二条证据。", DocumentID: "internal-doc-B", ChunkID: "internal-chunk-B", Score: 0.6741},
	}
	prompt := buildRealLLMPrompt("测试问题", chunks)
	if !strings.Contains(prompt, "[1]\n第一条证据。\n\n[2]\n第二条证据。") {
		t.Fatal("the prompt must preserve ordered evidence with reference numbers")
	}
	for _, chunk := range chunks {
		if strings.Contains(prompt, chunk.DocumentID) || strings.Contains(prompt, chunk.ChunkID) || strings.Contains(prompt, fmt.Sprintf("%.4f", chunk.Score)) {
			t.Fatal("index metadata must not appear in the model prompt")
		}
	}
}

func TestRealEvalGenerationPreservesRetrievalSummary(t *testing.T) {
	// Deliberately omit services: summary mode must never access model config or call a model.
	runtime := &realEvalRuntime{}
	for _, chunks := range [][]offline.RetrievedChunkInfo{
		{{Text: "本地合成证据。"}},
		nil,
	} {
		answer, latency, err := runtime.generation(context.Background(), offline.Query{Question: "测试问题"}, chunks)
		if err != nil || answer != buildSummaryAnswer("测试问题", chunks) {
			t.Fatalf("summary mode changed: answer=%q err=%v", answer, err)
		}
		if latency < 0 {
			t.Fatalf("unexpected latency: %v", latency)
		}
	}
}

func TestRealEvalGenerationRejectsMissingChatModel(t *testing.T) {
	runtime := &realEvalRuntime{
		realLLM: true,
		llmService: evalLLMClientFunc(func(context.Context, model.ChatCompletionRequest) (model.ChatCompletionResponse, error) {
			t.Fatal("a missing model must fail before making a model request")
			return model.ChatCompletionResponse{}, nil
		}),
	}
	answer, _, err := runtime.generation(context.Background(), offline.Query{Question: "测试问题"}, []offline.RetrievedChunkInfo{{Text: "摘要不应替代模型答案。"}})
	if err == nil || !strings.Contains(err.Error(), "未配置 Chat 模型") || answer != "" {
		t.Fatalf("expected missing model error without a summary answer, got answer=%q err=%v", answer, err)
	}
}

func TestRealEvalGenerationRejectsInvalidModelResults(t *testing.T) {
	const privateURL = "https://private-model.invalid/v1"
	const privateKey = "sk-synthetic-secret"
	upstreamError := "raw upstream error: " + privateURL + " key=" + privateKey
	choices := []model.ChatCompletionChoice{{Message: model.ChatMessage{Content: "不应计为真实 LLM 成功的摘要。"}}}
	for _, tc := range []struct {
		name   string
		resp   model.ChatCompletionResponse
		err    error
		reason string
	}{
		{name: "upstream error", err: fmt.Errorf("%s", upstreamError), reason: "模型调用失败"},
		{name: "empty choices", reason: "空 choices"},
		{name: "empty content", resp: model.ChatCompletionResponse{Choices: []model.ChatCompletionChoice{{}}}, reason: "空 content"},
		{name: "whitespace content", resp: model.ChatCompletionResponse{Choices: []model.ChatCompletionChoice{{Message: model.ChatMessage{Content: " \n\t "}}}}, reason: "空 content"},
		{name: "degraded with upstream error", resp: model.ChatCompletionResponse{Choices: choices, Metadata: map[string]any{"degraded": true, "upstreamError": upstreamError}}, reason: "降级响应"},
		{name: "degraded without upstream error", resp: model.ChatCompletionResponse{Choices: choices, Metadata: map[string]any{"degraded": true}}, reason: "降级响应"},
		{name: "degraded empty choices", resp: model.ChatCompletionResponse{Metadata: map[string]any{"degraded": true, "upstreamError": upstreamError}}, reason: "降级响应"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runtime := newGenerationTestRuntime(t, evalLLMClientFunc(func(gotCtx context.Context, req model.ChatCompletionRequest) (model.ChatCompletionResponse, error) {
				if gotCtx != ctx {
					t.Error("generation must forward its context to the model client")
				}
				return tc.resp, tc.err
			}))
			answer, latency, err := runtime.generation(ctx, offline.Query{Question: "测试问题"}, []offline.RetrievedChunkInfo{{Text: "本地合成证据。"}})
			if err == nil || !strings.Contains(err.Error(), tc.reason) || answer != "" {
				t.Fatalf("expected explicit %s error without an answer, got answer=%q err=%v", tc.reason, answer, err)
			}
			for _, sensitive := range []string{privateURL, privateKey, upstreamError} {
				if strings.Contains(err.Error(), sensitive) {
					t.Fatalf("generation error leaked sensitive upstream details: %v", err)
				}
			}
			if latency < 0 {
				t.Fatalf("unexpected latency: %v", latency)
			}
		})
	}
}

func TestRealEvalGenerationWithLocalHTTPModel(t *testing.T) {
	const modelAnswer = "由本地 HTTP 模型 stub 生成的答案。"
	const evidence = "本地合成检索证据，不是模型答案。"
	const privateKey = "sk-http-stub-secret"
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr bool
	}{
		{name: "success", status: http.StatusOK, body: `{"message":{"role":"assistant","content":"  ` + modelAnswer + `  "},"done":true}`},
		{name: "upstream error", status: http.StatusBadRequest, body: `{"error":"raw upstream https://private-model.invalid key=` + privateKey + `"}`, wantErr: true},
		{name: "empty content", status: http.StatusOK, body: `{"message":{"role":"assistant","content":""}}`, wantErr: true},
		{name: "malformed response", status: http.StatusOK, body: `not json`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				requests.Add(1)
				if req.Method != http.MethodPost || req.URL.Path != "/api/chat" {
					t.Errorf("unexpected model request: %s %s", req.Method, req.URL.Path)
				}
				var payload struct {
					Messages []model.ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					t.Errorf("decode model request: %v", err)
				} else if len(payload.Messages) != 1 || !strings.Contains(payload.Messages[0].Content, "测试问题") || !strings.Contains(payload.Messages[0].Content, evidence) {
					t.Errorf("model request lost question or evidence: %#v", payload)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			runtime := newGenerationTestRuntime(t, service.NewLLMService())
			runtime.overrides.evalChatBaseURL = server.URL
			answer, _, err := runtime.generation(context.Background(), offline.Query{Question: "测试问题"}, []offline.RetrievedChunkInfo{{Text: evidence}})
			if requests.Load() == 0 {
				t.Fatal("real LLM mode did not call the local model stub")
			}
			if tc.wantErr {
				if err == nil || answer != "" {
					t.Fatalf("expected model failure without summary fallback, got answer=%q err=%v", answer, err)
				}
				for _, sensitive := range []string{server.URL, privateKey, "https://private-model.invalid", "raw upstream"} {
					if strings.Contains(err.Error(), sensitive) {
						t.Fatalf("generation error leaked upstream details: %v", err)
					}
				}
			} else if err != nil || answer != modelAnswer {
				t.Fatalf("expected model content, got answer=%q err=%v", answer, err)
			}
		})
	}
}

func TestRealEvalGenerationForwardsConversationHistory(t *testing.T) {
	history := []offline.ConversationTurn{
		{Role: "user", Content: "介绍一下合成机构。"},
		{Role: "assistant", Content: "合成机构成立于2012年。"},
	}
	runtime := newGenerationTestRuntime(t, evalLLMClientFunc(func(_ context.Context, req model.ChatCompletionRequest) (model.ChatCompletionResponse, error) {
		if len(req.Messages) != 3 {
			t.Fatalf("expected two history turns plus the current prompt, got %#v", req.Messages)
		}
		if req.Messages[0].Role != "user" || req.Messages[0].Content != history[0].Content || req.Messages[1].Role != "assistant" || req.Messages[1].Content != history[1].Content {
			t.Fatalf("history order or content changed: %#v", req.Messages)
		}
		if req.Messages[2].Role != "user" || !strings.Contains(req.Messages[2].Content, "合成证据") || !strings.Contains(req.Messages[2].Content, "它的负责人是谁？") {
			t.Fatalf("current prompt lost question or evidence: %#v", req.Messages[2])
		}
		return model.ChatCompletionResponse{Choices: []model.ChatCompletionChoice{{Message: model.ChatMessage{Content: "合成答案"}}}}, nil
	}))
	answer, _, err := runtime.generation(context.Background(), offline.Query{Question: "它的负责人是谁？", History: history}, []offline.RetrievedChunkInfo{{Text: "合成证据"}})
	if err != nil || answer != "合成答案" {
		t.Fatalf("history-aware generation failed: answer=%q err=%v", answer, err)
	}
}

type evalLLMClientFunc func(context.Context, model.ChatCompletionRequest) (model.ChatCompletionResponse, error)

func (f evalLLMClientFunc) ChatWithContext(ctx context.Context, req model.ChatCompletionRequest) (model.ChatCompletionResponse, error) {
	return f(ctx, req)
}

func newGenerationTestRuntime(t *testing.T, client evalLLMClient) *realEvalRuntime {
	t.Helper()
	// No state store or Qdrant; all service paths are isolated temporary directories.
	appService := service.NewAppService(nil, nil, nil, model.ServerConfig{
		StagingDir:        t.TempDir(),
		IndexedContentDir: t.TempDir(),
		OllamaBaseURL:     "http://127.0.0.1:1",
	})
	return &realEvalRuntime{appService: appService, llmService: client, realLLM: true}
}

func TestParseOptionalBool(t *testing.T) {
	cases := map[string]bool{
		"true":  true,
		"1":     true,
		"yes":   true,
		"false": false,
		"0":     false,
		"off":   false,
	}

	for input, expected := range cases {
		got, err := parseOptionalBool(input)
		if err != nil {
			t.Fatalf("expected success for %q, got %v", input, err)
		}
		if got != expected {
			t.Fatalf("expected %v for %q, got %v", expected, input, got)
		}
	}
}

func boolPtr(v bool) *bool {
	return &v
}
