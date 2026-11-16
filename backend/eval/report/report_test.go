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

func TestLegacyReportDoesNotImplyRealLLMGeneration(t *testing.T) {
	var rpt Report
	if err := json.Unmarshal([]byte(`{"run_id":"legacy","metrics":{},"cases":[]}`), &rpt); err != nil {
		t.Fatalf("decode legacy report: %v", err)
	}
	if rpt.GenerationMode != "" {
		t.Fatalf("legacy report must not infer generation mode: %q", rpt.GenerationMode)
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
	retrieval := func(context.Context, string) ([]offline.RetrievedChunkInfo, time.Duration, error) {
		return []offline.RetrievedChunkInfo{{KnowledgeBaseID: "synthetic-kb", DocumentID: "synthetic-doc", ChunkID: "synthetic-chunk", Text: "合成证据"}}, time.Millisecond, nil
	}
	generation := func(context.Context, string, []offline.RetrievedChunkInfo) (string, time.Duration, error) {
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
