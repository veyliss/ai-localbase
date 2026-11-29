package report

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ai-localbase/eval/offline"
)

func TestBuildReportIncludesFaithfulnessMetricsWithoutExternalData(t *testing.T) {
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{
		{
			ID:       "case-supported",
			Question: "负责人是谁",
			Answer:   "成员甲",
		},
		{
			ID:       "case-unsupported",
			Question: "成立年份是什么",
			Answer:   "1900年",
		},
	}}
	results := []offline.CaseResult{
		{
			CaseID:          "case-supported",
			LLMAnswer:       "成员甲是负责人。",
			RetrievedChunks: []offline.RetrievedChunkInfo{{Text: "成员甲是负责人。"}},
		},
		{
			CaseID:          "case-unsupported",
			LLMAnswer:       "机构成立于1900年。",
			RetrievedChunks: []offline.RetrievedChunkInfo{{Text: "机构成立于1898年。"}},
		},
	}

	rpt := BuildReport("synthetic", "<memory>", results, dataset, 0.5)
	if rpt.Metrics.FaithfulnessScore != 0.5 {
		t.Fatalf("expected 50%% faithfulness, got %#v", rpt.Metrics)
	}
	if rpt.Metrics.HallucinationRate != 0.5 || rpt.Metrics.UnsupportedClaimRate != 0.5 {
		t.Fatalf("expected unsupported rates to be 50%%, got %#v", rpt.Metrics)
	}
	if rpt.Metrics.FaithfulnessEvaluatedCases != 2 || rpt.Metrics.UnsupportedAnswerCases != 1 {
		t.Fatalf("unexpected evaluated case counts: %#v", rpt.Metrics)
	}
	if !rpt.Cases[1].UnsupportedAnswer || rpt.Cases[1].UnsupportedClaimCount != 1 {
		t.Fatalf("expected case-level unsupported answer details, got %#v", rpt.Cases[1])
	}

	markdownPath := t.TempDir() + "/synthetic.md"
	if err := rpt.WriteMarkdown(markdownPath); err != nil {
		t.Fatalf("write markdown report: %v", err)
	}
	contentBytes, err := os.ReadFile(markdownPath)
	if err != nil {
		t.Fatalf("read synthetic markdown report: %v", err)
	}
	content := string(contentBytes)
	if !strings.Contains(content, "Faithfulness 证据忠实度") || !strings.Contains(content, "未支撑答案率") {
		t.Fatalf("markdown report is missing faithfulness metrics: %s", content)
	}
}

func TestBuildReportSeparatesExpectedNoAnswerCases(t *testing.T) {
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{
		{
			ID:             "answerable",
			Question:       "目标答案是什么",
			Answer:         "目标答案",
			AnswerSnippets: []string{"目标答案"},
			AnswerType:     "extractive",
			Difficulty:     "easy",
		},
		{
			ID:         "unanswerable",
			Question:   "资料是否提供了该指标",
			Answer:     "无法确认",
			AnswerType: "no_answer",
			Difficulty: "medium",
		},
	}}
	results := []offline.CaseResult{
		{
			CaseID:          "answerable",
			HitRank:         1,
			RetrievedChunks: []offline.RetrievedChunkInfo{{Text: "目标答案"}},
		},
		{
			CaseID:    "unanswerable",
			LLMAnswer: "无法确认，现有资料没有提供该信息。",
			Error:     "",
		},
	}

	rpt := BuildReport("no-answer", "<memory>", results, dataset, 0.5)
	if rpt.Metrics.AnswerableCases != 1 || rpt.Metrics.NoAnswerCases != 1 || rpt.Metrics.NoAnswerCorrectCases != 1 {
		t.Fatalf("unexpected no-answer metrics: %#v", rpt.Metrics)
	}
	if rpt.Metrics.NoAnswerAccuracy != 1 || rpt.Metrics.HitRate != 1 {
		t.Fatalf("expected correct no-answer handling without lowering hit rate: %#v", rpt.Metrics)
	}
	if !rpt.Cases[1].NoAnswer || !rpt.Cases[1].NoAnswerCorrect {
		t.Fatalf("expected case-level no-answer fields, got %#v", rpt.Cases[1])
	}

	markdownPath := t.TempDir() + "/no-answer.md"
	if err := rpt.WriteMarkdown(markdownPath); err != nil {
		t.Fatalf("write markdown report: %v", err)
	}
	contentBytes, err := os.ReadFile(markdownPath)
	if err != nil {
		t.Fatalf("read markdown report: %v", err)
	}
	content := string(contentBytes)
	if !strings.Contains(content, "无答案正确率") || !strings.Contains(content, "正确拒答") {
		t.Fatalf("markdown report is missing no-answer details: %s", content)
	}
	if strings.Contains(content, "## 失败用例") {
		t.Fatalf("a correctly handled no-answer case must not appear as a failed case: %s", content)
	}
}

func TestReportRecordsGenerationModeInJSONAndMarkdown(t *testing.T) {
	for _, tc := range []struct {
		mode GenerationMode
		text string
		note string
	}{
		{mode: GenerationModeMock, text: "生成模式: 模拟 (mock)", note: "不代表真实 LLM 答案质量"},
		{mode: GenerationModeRetrievalSummary, text: "生成模式: 检索摘要 (retrieval_summary)", note: "生成侧指标仅评价摘要输出，不代表模型答案正确率"},
		{mode: GenerationModeLLM, text: "生成模式: 真实LLM (llm)", note: "调用失败作为错误记录，不使用摘要替代"},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{{ID: "synthetic", AnswerSnippets: []string{"合成证据"}}}}
			rpt := BuildReport("synthetic", "<memory>", []offline.CaseResult{{CaseID: "synthetic", HitRank: 1, RetrievedChunks: []offline.RetrievedChunkInfo{{Text: "合成证据"}}}}, dataset, 0.5)
			rpt.GenerationMode = tc.mode
			root := t.TempDir()
			jsonPath := filepath.Join(root, "report.json")
			if err := rpt.WriteJSON(jsonPath); err != nil {
				t.Fatalf("write JSON report: %v", err)
			}
			data, err := os.ReadFile(jsonPath)
			if err != nil {
				t.Fatalf("read JSON report: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatalf("decode JSON fields: %v", err)
			}
			if string(fields["generation_mode"]) != `"`+string(tc.mode)+`"` {
				t.Fatalf("missing or incorrect generation_mode: %s", data)
			}
			loaded, err := LoadJSON(jsonPath)
			if err != nil || loaded.GenerationMode != tc.mode {
				t.Fatalf("generation mode did not survive JSON round trip: report=%#v err=%v", loaded, err)
			}
			markdownPath := filepath.Join(root, "report.md")
			if err := loaded.WriteMarkdown(markdownPath); err != nil {
				t.Fatalf("write Markdown report: %v", err)
			}
			contentBytes, err := os.ReadFile(markdownPath)
			if err != nil {
				t.Fatalf("read Markdown report: %v", err)
			}
			content := string(contentBytes)
			if !strings.Contains(content, tc.text) || !strings.Contains(content, tc.note) || !strings.Contains(content, "召回层指标仅衡量检索") {
				t.Fatalf("report does not distinguish generation semantics: %s", content)
			}
			if tc.mode != GenerationModeLLM && strings.Contains(content, "生成模式: 真实LLM") {
				t.Fatalf("non-LLM report was labeled as real LLM: %s", content)
			}
		})
	}
}

func TestReportWritesDatasetFilenameOnly(t *testing.T) {
	root := t.TempDir()
	const datasetName = "cases.json"
	for _, inputPath := range []string{
		filepath.Join(root, "private-dataset", datasetName),
		"C:\\private-dataset\\" + datasetName,
	} {
		rpt := BuildReport("sample", inputPath, nil, &offline.Dataset{}, 0.5)
		if rpt.DatasetPath != datasetName {
			t.Fatal("a new report must keep only the dataset filename")
		}

		// Simulate a legacy report loaded from JSON with its original path.
		legacyJSON, err := json.Marshal(Report{DatasetPath: inputPath})
		if err != nil {
			t.Fatal(err)
		}
		legacyPath := filepath.Join(root, "legacy.json")
		if err := os.WriteFile(legacyPath, legacyJSON, 0o600); err != nil {
			t.Fatal(err)
		}
		legacy, err := LoadJSON(legacyPath)
		if err != nil || legacy.DatasetPath != inputPath {
			t.Fatal("legacy dataset paths must remain readable")
		}

		jsonPath := filepath.Join(root, "report.json")
		markdownPath := filepath.Join(root, "report.md")
		if err := legacy.WriteJSON(jsonPath); err != nil {
			t.Fatal(err)
		}
		if err := legacy.WriteMarkdown(markdownPath); err != nil {
			t.Fatal(err)
		}
		if legacy.DatasetPath != inputPath {
			t.Fatal("writing a report must not modify the loaded values")
		}
		for _, path := range []string{jsonPath, markdownPath} {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), datasetName) || strings.Contains(string(data), "private-dataset") {
				t.Fatal("a saved report must keep only the dataset filename")
			}
		}
	}
}

func TestLegacyReportDoesNotImplyRealLLMGeneration(t *testing.T) {
	var rpt Report
	if err := json.Unmarshal([]byte(`{"run_id":"legacy","metrics":{},"cases":[]}`), &rpt); err != nil {
		t.Fatalf("decode legacy report: %v", err)
	}
	if rpt.GenerationMode != "" {
		t.Fatalf("legacy report must not infer generation mode: %q", rpt.GenerationMode)
	}
	known := syntheticQualityReport("known", GenerationModeLLM)
	for _, pair := range [][2]*Report{{&rpt, known}, {known, &rpt}, {&rpt, &rpt}} {
		comparison := Compare(pair[0], pair[1])
		if comparison.Comparable || len(comparison.Metrics) != 0 || !strings.Contains(strings.Join(comparison.Reasons, "；"), "缺少生成模式") {
			t.Fatalf("legacy report must not support a comparison: %#v", comparison)
		}
		decision := RecommendStrategy(pair[0], []StrategyCandidate{{Name: "candidate", Report: pair[1]}}, DefaultStrategyPolicy())
		if decision.Approved {
			t.Fatalf("legacy report must not support strategy approval: %#v", decision)
		}
	}
	path := filepath.Join(t.TempDir(), "legacy.md")
	if err := rpt.WriteMarkdown(path); err != nil {
		t.Fatalf("write legacy Markdown report: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read legacy Markdown report: %v", err)
	}
	if !strings.Contains(string(data), "生成模式: 未记录或未知，无法判定") || strings.Contains(string(data), "生成模式: 真实LLM") {
		t.Fatalf("legacy report inferred real LLM generation: %s", data)
	}
}

func TestReportPreservesRetrievalHitWhenGenerationFails(t *testing.T) {
	gt := offline.GroundTruthCase{
		ID:             "synthetic-generation-error",
		Question:       "合成问题",
		AnswerSnippets: []string{"合成证据"},
		SourceDocuments: []offline.SourceDocument{{
			KnowledgeBaseID: "synthetic-kb",
			DocumentID:      "synthetic-doc",
			ChunkID:         "synthetic-chunk",
		}},
	}
	retrieval := func(context.Context, offline.Query) ([]offline.RetrievedChunkInfo, time.Duration, error) {
		return []offline.RetrievedChunkInfo{{KnowledgeBaseID: "synthetic-kb", DocumentID: "synthetic-doc", ChunkID: "synthetic-chunk", Text: "合成证据"}}, time.Millisecond, nil
	}
	generation := func(context.Context, offline.Query, []offline.RetrievedChunkInfo) (string, time.Duration, error) {
		return "", time.Millisecond, fmt.Errorf("真实 LLM 生成失败：模型调用失败")
	}
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{gt}}
	results, err := offline.NewEvaluator(retrieval, generation, offline.EvaluatorConfig{}).Run(context.Background(), dataset)
	if err != nil {
		t.Fatalf("run synthetic evaluation: %v", err)
	}
	rpt := BuildReport("synthetic", "<memory>", results, dataset, 0.5)
	rpt.GenerationMode = GenerationModeLLM
	c := rpt.Cases[0]
	if !c.Hit || !c.DocumentHit || !c.ChunkHit || !c.AnswerSnippetHit || !c.DirectEvidenceHit || c.HitRank != 1 {
		t.Fatalf("report lost retrieval hits on a generation failure: %#v", c)
	}
	if c.Error == "" || c.FailureCategory != offline.FailureCategoryRuntimeError || c.LLMAnswer != "" || c.FaithfulnessEvaluated {
		t.Fatalf("report did not record a generation-only failure: %#v", c)
	}
	if rpt.Metrics.HitRate != 1 || rpt.Metrics.MRR != 1 || rpt.Metrics.FaithfulnessEvaluatedCases != 0 {
		t.Fatalf("generation failure polluted report retrieval or answer metrics: %#v", rpt.Metrics)
	}
	path := filepath.Join(t.TempDir(), "failed-generation.md")
	if err := rpt.WriteMarkdown(path); err != nil {
		t.Fatalf("write Markdown report: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read Markdown report: %v", err)
	}
	if !strings.Contains(string(data), "## 失败用例") || !strings.Contains(string(data), "generation failed") {
		t.Fatalf("generation failure was omitted from Markdown: %s", data)
	}
}

func TestSyntheticRuntimeFailureCannotHideBehindOrdinaryMisses(t *testing.T) {
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{
		{ID: "case-1", Question: "case-1", AnswerSnippets: []string{"合成证据"}},
		{ID: "case-2", Question: "case-2", AnswerSnippets: []string{"合成证据"}},
		{ID: "case-3", Question: "case-3", AnswerSnippets: []string{"合成证据"}},
	}}
	build := func(runID string, ordinaryMisses, generationFailure bool) *Report {
		t.Helper()
		retrieval := func(_ context.Context, query offline.Query) ([]offline.RetrievedChunkInfo, time.Duration, error) {
			if ordinaryMisses && query.Question != "case-1" {
				return nil, time.Millisecond, nil
			}
			return []offline.RetrievedChunkInfo{{Text: "合成证据"}}, time.Millisecond, nil
		}
		generation := func(_ context.Context, query offline.Query, chunks []offline.RetrievedChunkInfo) (string, time.Duration, error) {
			if generationFailure && query.Question == "case-3" {
				return "", time.Millisecond, fmt.Errorf("synthetic generation failure")
			}
			if len(chunks) == 0 {
				return "", time.Millisecond, nil
			}
			return "合成证据", time.Millisecond, nil
		}
		results, err := offline.NewEvaluator(retrieval, generation, offline.EvaluatorConfig{}).Run(context.Background(), dataset)
		if err != nil {
			t.Fatalf("run synthetic evaluator: %v", err)
		}
		rpt := BuildReport(runID, "<memory>", results, dataset, 0.5)
		rpt.GenerationMode = GenerationModeLLM
		return rpt
	}
	baseline := build("ordinary-misses", true, false)
	failed := build("failed-generation", false, true)
	healthy := build("healthy", false, false)
	for _, c := range baseline.Cases[1:] {
		if c.Error != "未命中" || c.FailureCategory != offline.FailureCategoryRecallMiss {
			t.Fatalf("expected ordinary retrieval misses, got %#v", c)
		}
	}
	if failed.Cases[2].Error == "" || failed.Cases[2].FailureCategory != offline.FailureCategoryRuntimeError || !failed.Cases[2].Hit {
		t.Fatalf("expected a generation runtime error with retained hit, got %#v", failed.Cases[2])
	}
	if failed.Metrics.HitRate != 1 || failed.Metrics.MRR != 1 || failed.Metrics.FaithfulnessScore != 1 || failed.Metrics.FaithfulnessEvaluatedCases != 2 {
		t.Fatalf("fixture must reproduce apparently perfect partial metrics: %#v", failed.Metrics)
	}
	decision := RecommendStrategy(baseline, []StrategyCandidate{{Name: "failed", Report: failed}, {Name: "healthy", Report: healthy}}, DefaultStrategyPolicy())
	if !decision.Approved || decision.RecommendedStrategy != "healthy" || decision.Evaluations[0].Approved || !strings.Contains(strings.Join(decision.Evaluations[0].Reasons, "；"), "runtime_error") {
		t.Fatalf("a runtime failure was hidden behind ordinary miss counts: %#v", decision)
	}
	failedBaselineDecision := RecommendStrategy(failed, []StrategyCandidate{{Name: "healthy", Report: healthy}}, DefaultStrategyPolicy())
	if failedBaselineDecision.Approved || failedBaselineDecision.RecommendedStrategy != "" || !strings.Contains(strings.Join(failedBaselineDecision.Reasons, "；"), "baseline 报告存在") {
		t.Fatalf("failed baseline must not support approval: %#v", failedBaselineDecision)
	}
	for _, pair := range [][2]*Report{{baseline, failed}, {failed, healthy}} {
		comparison := Compare(pair[0], pair[1])
		if comparison.Comparable || len(comparison.Metrics) != 0 || !strings.Contains(strings.Join(comparison.Reasons, "；"), "runtime_error") {
			t.Fatalf("runtime failure must invalidate comparisons: %#v", comparison)
		}
	}
	if comparison := Compare(baseline, healthy); !comparison.Comparable || len(comparison.Metrics) != 8 {
		t.Fatalf("ordinary miss baseline must remain comparable: %#v", comparison)
	}
}

func TestReportRecordsAnnotationDenominatorsAndSpanMetrics(t *testing.T) {
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{{
		ID: "span-case", Question: "合成证据在哪里", Answer: "合成证据", AnswerSnippets: []string{"合成证据"},
		EvidenceSpans: []offline.EvidenceSpan{{DocumentID: "synthetic-doc", CharStart: 10, CharEnd: 20}},
	}}}
	results := []offline.CaseResult{{
		CaseID: "span-case", Question: "合成证据在哪里", HitRank: 1, DocumentHit: true, DirectEvidenceHit: true,
		SpanEvaluated: true, SpanHit: true, SpanHitRank: 1, EvidenceRecall: 0.5,
		RetrievedChunks: []offline.RetrievedChunkInfo{{DocumentID: "synthetic-doc", CharStart: 15, CharEnd: 40}},
	}}
	rpt := BuildReport("span", "<memory>", results, dataset, 0.5)
	if rpt.MetricsVersion != CurrentMetricsVersion || rpt.Metrics.DocumentAnnotatedCases != 1 || rpt.Metrics.SnippetAnnotatedCases != 1 || rpt.Metrics.SpanAnnotatedCases != 1 {
		t.Fatalf("report lost annotation counts or metric version: %#v", rpt)
	}
	if rpt.Metrics.SpanHitRate != 1 || rpt.Metrics.EvidenceRecall != 0.5 || rpt.Metrics.CompleteEvidenceRate != 0 {
		t.Fatalf("report lost span metrics: %#v", rpt.Metrics)
	}
	path := filepath.Join(t.TempDir(), "span.md")
	if err := rpt.WriteMarkdown(path); err != nil {
		t.Fatalf("write span report: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read span report: %v", err)
	}
	for _, want := range []string{"证据区间命中率", "证据覆盖率", "标注 1 用例", "指标版本 | 2"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("span report is missing %q: %s", want, data)
		}
	}
}

func TestCompareRejectsMetricVersionAndAnnotationMismatch(t *testing.T) {
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{{
		ID: "span-case", Question: "合成问题", Answer: "合成答案", AnswerType: "extractive",
		EvidenceSpans: []offline.EvidenceSpan{{DocumentID: "synthetic-doc", CharStart: 0, CharEnd: 4}},
	}}}
	results := []offline.CaseResult{{
		CaseID: "span-case", Question: "合成问题", HitRank: 1, DocumentHit: true, DirectEvidenceHit: true,
		SpanEvaluated: true, SpanHit: true, SpanHitRank: 1, EvidenceRecall: 1, CompleteEvidence: true,
		RetrievedChunks: []offline.RetrievedChunkInfo{{DocumentID: "synthetic-doc", CharStart: 0, CharEnd: 4}},
	}}
	baseline := BuildReport("baseline", "<memory>", results, dataset, 0.5)
	candidate := BuildReport("candidate", "<memory>", results, dataset, 0.5)
	baseline.GenerationMode = GenerationModeMock
	candidate.GenerationMode = GenerationModeMock
	comparison := Compare(baseline, candidate)
	if !comparison.Comparable || len(comparison.Metrics) != 12 {
		t.Fatalf("expected comparable span reports with four extra metrics, got %#v", comparison)
	}

	candidate.MetricsVersion = 1
	comparison = Compare(baseline, candidate)
	if comparison.Comparable || len(comparison.Metrics) != 0 || !strings.Contains(strings.Join(comparison.Reasons, "；"), "指标版本不一致") {
		t.Fatalf("different metric versions must not be compared: %#v", comparison)
	}
	candidate.MetricsVersion = CurrentMetricsVersion
	candidate.Metrics.DocumentAnnotatedCases++
	comparison = Compare(baseline, candidate)
	if comparison.Comparable || !strings.Contains(strings.Join(comparison.Reasons, "；"), "证据标注口径不一致") {
		t.Fatalf("different annotation denominators must not be compared: %#v", comparison)
	}
}

func TestDiagnosticReportsCannotSupportStrategyComparison(t *testing.T) {
	for _, tc := range []struct {
		name   string
		update func(*Report)
		reason string
	}{
		{"unlocated chunks", func(r *Report) { r.Metrics.SpanUnlocatedChunks = 2 }, "无法定位字符偏移"},
		{"bypassed preflight", func(r *Report) { r.PreflightWarnings = []string{"fixture 校验未通过"} }, "fixture 校验未通过"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			healthy := syntheticQualityReport("healthy", GenerationModeLLM)
			diagnostic := syntheticQualityReport("diagnostic", GenerationModeLLM)
			tc.update(diagnostic)
			root := t.TempDir()
			path := filepath.Join(root, "diagnostic.json")
			if err := diagnostic.WriteJSON(path); err != nil {
				t.Fatalf("write diagnostic report: %v", err)
			}
			loaded, err := LoadJSON(path)
			if err != nil {
				t.Fatalf("load diagnostic report: %v", err)
			}
			if len(diagnostic.PreflightWarnings) > 0 {
				markdownPath := filepath.Join(root, "diagnostic.md")
				if err := loaded.WriteMarkdown(markdownPath); err != nil {
					t.Fatalf("write diagnostic Markdown: %v", err)
				}
				markdown, err := os.ReadFile(markdownPath)
				if err != nil || !strings.Contains(string(markdown), "## 预检失败") || !strings.Contains(string(markdown), tc.reason) {
					t.Fatalf("Markdown lost the preflight warning: %s, err=%v", markdown, err)
				}
			}
			for _, pair := range [][2]*Report{{healthy, loaded}, {loaded, healthy}} {
				comparison := Compare(pair[0], pair[1])
				if comparison.Comparable || len(comparison.Metrics) > 0 || !strings.Contains(strings.Join(comparison.Reasons, " "), tc.reason) {
					t.Fatalf("diagnostic report supported a comparison: %#v", comparison)
				}
				decision := RecommendStrategy(pair[0], []StrategyCandidate{{Name: "candidate", Report: pair[1]}}, DefaultStrategyPolicy())
				if decision.Approved {
					t.Fatalf("diagnostic report supported strategy approval: %#v", decision)
				}
			}
		})
	}
}

func syntheticQualityReport(runID string, mode GenerationMode) *Report {
	return &Report{
		RunID:          runID,
		GenerationMode: mode, EvaluationInputFingerprint: "eval-input-v1:synthetic",
		Metrics: Metrics{
			TotalCases: 3, AnswerableCases: 3, HitRate: 1, MRR: 1,
			FaithfulnessScore: 1, FaithfulnessEvaluatedCases: 3, DirectEvidenceHitRate: 1,
			RetrievalLatencyP95Ms: 100, GenerationLatencyP95Ms: 100,
		},
		Cases: []CaseReport{
			{CaseID: "case-1", Hit: true, HitRank: 1, DirectEvidenceHit: true, FaithfulnessScore: 1, FaithfulnessEvaluated: true},
			{CaseID: "case-2", Hit: true, HitRank: 1, DirectEvidenceHit: true, FaithfulnessScore: 1, FaithfulnessEvaluated: true},
			{CaseID: "case-3", Hit: true, HitRank: 1, DirectEvidenceHit: true, FaithfulnessScore: 1, FaithfulnessEvaluated: true},
		},
	}
}
