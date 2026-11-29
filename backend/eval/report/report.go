package report

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ai-localbase/eval/offline"
)

type GenerationMode string

const (
	GenerationModeMock             GenerationMode = "mock"
	GenerationModeRetrievalSummary GenerationMode = "retrieval_summary"
	GenerationModeLLM              GenerationMode = "llm"
	// CurrentMetricsVersion distinguishes annotation-aware denominators from
	// legacy reports, whose rates used all answerable cases as the denominator.
	CurrentMetricsVersion = 2
)

// Report 完整评估报告
type Report struct {
	RunID                      string         `json:"run_id"`
	RunAt                      time.Time      `json:"run_at"`
	DatasetPath                string         `json:"dataset_path"`
	GenerationMode             GenerationMode `json:"generation_mode"`
	MetricsVersion             int            `json:"metrics_version"`
	EvaluationInputFingerprint string         `json:"evaluation_input_fingerprint,omitempty"`
	// PreflightWarnings records failed checks bypassed to produce a diagnostic report.
	PreflightWarnings []string     `json:"preflight_warnings,omitempty"`
	Metrics           Metrics      `json:"metrics"`
	Cases             []CaseReport `json:"cases"`
}

// Metrics 报告中的聚合指标
type Metrics struct {
	TotalCases                   int     `json:"total_cases"`
	AnswerableCases              int     `json:"answerable_cases"`
	NoAnswerCases                int     `json:"no_answer_cases"`
	NoAnswerCorrectCases         int     `json:"no_answer_correct_cases"`
	NoAnswerAccuracy             float64 `json:"no_answer_accuracy"`
	HitRate                      float64 `json:"hit_rate"`
	DocumentHitRate              float64 `json:"document_hit_rate"`
	ChunkHitRate                 float64 `json:"chunk_hit_rate"`
	AnswerSnippetHitRate         float64 `json:"answer_snippet_hit_rate"`
	DirectEvidenceHitRate        float64 `json:"direct_evidence_hit_rate"`
	DocumentAnnotatedCases       int     `json:"document_annotated_cases"`
	ChunkAnnotatedCases          int     `json:"chunk_annotated_cases"`
	SnippetAnnotatedCases        int     `json:"snippet_annotated_cases"`
	DirectEvidenceAnnotatedCases int     `json:"direct_evidence_annotated_cases"`
	SpanAnnotatedCases           int     `json:"span_annotated_cases"`
	SpanHitRate                  float64 `json:"span_hit_rate"`
	SpanMRR                      float64 `json:"span_mrr"`
	EvidenceRecall               float64 `json:"evidence_recall"`
	CompleteEvidenceRate         float64 `json:"complete_evidence_rate"`
	SpanUnlocatedChunks          int     `json:"span_unlocated_chunks"`
	FaithfulnessScore            float64 `json:"faithfulness_score"`
	HallucinationRate            float64 `json:"hallucination_rate"`
	UnsupportedClaimRate         float64 `json:"unsupported_claim_rate"`
	FaithfulnessEvaluatedCases   int     `json:"faithfulness_evaluated_cases"`
	UnsupportedAnswerCases       int     `json:"unsupported_answer_cases"`
	MRR                          float64 `json:"mrr"`
	RetrievalLatencyP50Ms        float64 `json:"retrieval_latency_p50_ms"`
	RetrievalLatencyP95Ms        float64 `json:"retrieval_latency_p95_ms"`
	GenerationLatencyP50Ms       float64 `json:"generation_latency_p50_ms"`
	GenerationLatencyP95Ms       float64 `json:"generation_latency_p95_ms"`
}

// CaseReport 单个用例在报告中的摘要
type CaseReport struct {
	CaseID                string  `json:"case_id"`
	Question              string  `json:"question"`
	Hit                   bool    `json:"hit"`
	NoAnswer              bool    `json:"no_answer"`
	NoAnswerCorrect       bool    `json:"no_answer_correct"`
	HitRank               int     `json:"hit_rank"`
	DocumentHit           bool    `json:"document_hit"`
	ChunkHit              bool    `json:"chunk_hit"`
	AnswerSnippetHit      bool    `json:"answer_snippet_hit"`
	DirectEvidenceHit     bool    `json:"direct_evidence_hit"`
	SpanEvaluated         bool    `json:"span_evaluated"`
	SpanHit               bool    `json:"span_hit"`
	SpanRank              int     `json:"span_rank"`
	EvidenceRecall        float64 `json:"evidence_recall"`
	CompleteEvidence      bool    `json:"complete_evidence"`
	FaithfulnessScore     float64 `json:"faithfulness_score"`
	AnswerClaimCount      int     `json:"answer_claim_count"`
	SupportedClaimCount   int     `json:"supported_claim_count"`
	UnsupportedClaimCount int     `json:"unsupported_claim_count"`
	FaithfulnessEvaluated bool    `json:"faithfulness_evaluated"`
	UnsupportedAnswer     bool    `json:"unsupported_answer"`
	FailureCategory       string  `json:"failure_category,omitempty"`
	FailureReason         string  `json:"failure_reason,omitempty"`
	LLMAnswer             string  `json:"llm_answer,omitempty"`
	Error                 string  `json:"error,omitempty"`
}

// BuildReport 从 CaseResult 列表和 Dataset 构建报告
func BuildReport(runID string, datasetPath string, results []offline.CaseResult, dataset *offline.Dataset, hitThreshold float64) *Report {
	aggMetrics := offline.Aggregate(results, dataset.Cases, hitThreshold)

	caseReports := make([]CaseReport, len(results))
	groundTruthByID := make(map[string]offline.GroundTruthCase, len(dataset.Cases))
	for _, item := range dataset.Cases {
		if item.ID != "" {
			groundTruthByID[item.ID] = item
		}
	}
	for i, res := range results {
		hit := res.HitRank != -1
		groundTruth := res.GroundTruth
		if item, ok := groundTruthByID[res.CaseID]; ok {
			groundTruth = item
		} else if groundTruth.ID == "" && i < len(dataset.Cases) {
			groundTruth = dataset.Cases[i]
		}
		noAnswer := offline.IsNoAnswerCase(groundTruth)
		faithfulness := offline.AnalyzeCaseFaithfulness(res)
		caseReports[i] = CaseReport{
			CaseID:                res.CaseID,
			Question:              res.Question,
			Hit:                   hit,
			NoAnswer:              noAnswer,
			NoAnswerCorrect:       offline.IsNoAnswerCorrect(res, groundTruth, hitThreshold),
			HitRank:               res.HitRank,
			DocumentHit:           res.DocumentHit,
			ChunkHit:              res.ChunkHit,
			AnswerSnippetHit:      res.AnswerSnippetHit,
			DirectEvidenceHit:     res.DirectEvidenceHit,
			SpanEvaluated:         res.SpanEvaluated,
			SpanHit:               res.SpanHit,
			SpanRank:              res.SpanHitRank,
			EvidenceRecall:        res.EvidenceRecall,
			CompleteEvidence:      res.CompleteEvidence,
			FaithfulnessScore:     faithfulness.Score,
			AnswerClaimCount:      faithfulness.ClaimCount,
			SupportedClaimCount:   faithfulness.SupportedClaimCount,
			UnsupportedClaimCount: faithfulness.UnsupportedClaimCount,
			FaithfulnessEvaluated: faithfulness.Evaluated,
			UnsupportedAnswer:     faithfulness.UnsupportedClaimCount > 0,
			FailureCategory:       res.FailureCategory,
			FailureReason:         res.FailureReason,
			LLMAnswer:             res.LLMAnswer,
			Error:                 res.Error,
		}
	}

	return &Report{
		RunID:                      runID,
		RunAt:                      time.Now(),
		DatasetPath:                datasetReportName(datasetPath),
		MetricsVersion:             CurrentMetricsVersion,
		EvaluationInputFingerprint: EvaluationInputFingerprint(dataset, nil, hitThreshold),
		Metrics: Metrics{
			TotalCases:                   aggMetrics.TotalCases,
			AnswerableCases:              aggMetrics.AnswerableCases,
			NoAnswerCases:                aggMetrics.NoAnswerCases,
			NoAnswerCorrectCases:         aggMetrics.NoAnswerCorrectCases,
			NoAnswerAccuracy:             aggMetrics.NoAnswerAccuracy,
			HitRate:                      aggMetrics.HitRate,
			DocumentHitRate:              aggMetrics.DocumentHitRate,
			ChunkHitRate:                 aggMetrics.ChunkHitRate,
			AnswerSnippetHitRate:         aggMetrics.AnswerSnippetHitRate,
			DirectEvidenceHitRate:        aggMetrics.DirectEvidenceHitRate,
			DocumentAnnotatedCases:       aggMetrics.DocumentAnnotatedCases,
			ChunkAnnotatedCases:          aggMetrics.ChunkAnnotatedCases,
			SnippetAnnotatedCases:        aggMetrics.SnippetAnnotatedCases,
			DirectEvidenceAnnotatedCases: aggMetrics.DirectEvidenceAnnotatedCases,
			SpanAnnotatedCases:           aggMetrics.SpanAnnotatedCases,
			SpanHitRate:                  aggMetrics.SpanHitRate,
			SpanMRR:                      aggMetrics.SpanMRR,
			EvidenceRecall:               aggMetrics.EvidenceRecall,
			CompleteEvidenceRate:         aggMetrics.CompleteEvidenceRate,
			SpanUnlocatedChunks:          aggMetrics.SpanUnlocatedChunks,
			FaithfulnessScore:            aggMetrics.FaithfulnessScore,
			HallucinationRate:            aggMetrics.HallucinationRate,
			UnsupportedClaimRate:         aggMetrics.UnsupportedClaimRate,
			FaithfulnessEvaluatedCases:   aggMetrics.FaithfulnessEvaluatedCases,
			UnsupportedAnswerCases:       aggMetrics.UnsupportedAnswerCases,
			MRR:                          aggMetrics.MRR,
			RetrievalLatencyP50Ms:        float64(aggMetrics.LatencyRetrievalP50.Milliseconds()),
			RetrievalLatencyP95Ms:        float64(aggMetrics.LatencyRetrievalP95.Milliseconds()),
			GenerationLatencyP50Ms:       float64(aggMetrics.LatencyGenerationP50.Milliseconds()),
			GenerationLatencyP95Ms:       float64(aggMetrics.LatencyGenerationP95.Milliseconds()),
		},
		Cases: caseReports,
	}
}

// Ordinary retrieval misses are quality results, not runtime failures.
func reportValidityReasons(label string, value *Report) []string {
	if value == nil {
		return []string{fmt.Sprintf("缺少 %s 报告，无法判断策略是否回归", label)}
	}

	var reasons []string
	switch value.GenerationMode {
	case GenerationModeMock, GenerationModeRetrievalSummary, GenerationModeLLM:
	case "":
		reasons = append(reasons, fmt.Sprintf("%s 报告缺少生成模式（generation_mode），不能用于质量审批或比较", label))
	default:
		reasons = append(reasons, fmt.Sprintf("%s 报告包含未知生成模式 %q，不能用于质量审批或比较", label, value.GenerationMode))
	}
	if strings.TrimSpace(value.EvaluationInputFingerprint) == "" {
		reasons = append(reasons, fmt.Sprintf("%s 报告缺少评测输入指纹，请重新运行评测", label))
	}

	runtimeErrors := 0
	for _, item := range value.Cases {
		if item.FailureCategory == offline.FailureCategoryRuntimeError {
			runtimeErrors++
		}
	}
	if runtimeErrors > 0 {
		reasons = append(reasons, fmt.Sprintf("%s 报告存在 %d 个检索或生成运行错误（runtime_error），不能用于质量审批或比较", label, runtimeErrors))
	}
	if value.Metrics.SpanUnlocatedChunks > 0 {
		reasons = append(reasons, fmt.Sprintf("%s 报告有 %d 个目标文档片段无法定位字符偏移，证据区间指标不可信", label, value.Metrics.SpanUnlocatedChunks))
	}
	for _, warning := range value.PreflightWarnings {
		reasons = append(reasons, fmt.Sprintf("%s 报告在预检失败后继续运行，仅供诊断（%s）", label, warning))
	}
	return reasons
}

func comparisonValidityReasons(baseline, candidate *Report) []string {
	reasons := reportValidityReasons("baseline", baseline)
	reasons = append(reasons, reportValidityReasons("候选", candidate)...)
	if len(reasons) > 0 {
		return reasons
	}
	if baseline.MetricsVersion != candidate.MetricsVersion {
		reasons = append(reasons, fmt.Sprintf("指标版本不一致：baseline=%d，候选=%d，不能比较不同分母口径的指标", baseline.MetricsVersion, candidate.MetricsVersion))
	}
	if annotationCounts(baseline) != annotationCounts(candidate) {
		reasons = append(reasons, "证据标注口径不一致：文档、Chunk、答案片段或证据区间的标注数量不同，不能比较对应命中率")
	}
	if baseline.EvaluationInputFingerprint != candidate.EvaluationInputFingerprint {
		reasons = append(reasons, "评测输入不一致，无法比较不同题目、证据标注或命中阈值")
	}
	if baseline.GenerationMode != candidate.GenerationMode {
		reasons = append(reasons, fmt.Sprintf("生成模式不一致：baseline=%s，候选=%s，不能比较生成质量或 P95 延迟", baseline.GenerationMode, candidate.GenerationMode))
	}
	return reasons
}

func annotationCounts(value *Report) [5]int {
	return [5]int{
		value.Metrics.DocumentAnnotatedCases,
		value.Metrics.ChunkAnnotatedCases,
		value.Metrics.SnippetAnnotatedCases,
		value.Metrics.DirectEvidenceAnnotatedCases,
		value.Metrics.SpanAnnotatedCases,
	}
}

// LoadJSON loads a previously generated report for local comparison.
func LoadJSON(path string) (*Report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read report %s: %w", path, err)
	}

	var result Report
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("failed to decode report %s: %w", path, err)
	}
	return &result, nil
}

// datasetReportName keeps reports portable while accepting legacy paths from any OS.
func datasetReportName(value string) string {
	if value == "" {
		return ""
	}
	return filepath.Base(strings.ReplaceAll(value, "\\", "/"))
}

// WriteJSON 将报告写入 JSON 文件
func (r *Report) WriteJSON(path string) error {
	value := *r
	value.DatasetPath = datasetReportName(value.DatasetPath)
	data, err := json.MarshalIndent(&value, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal report to JSON: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory %s: %w", dir, err)
	}

	return os.WriteFile(path, data, 0644)
}

// WriteMarkdown 将报告写入 Markdown 文件
func (r *Report) WriteMarkdown(path string) error {
	var md strings.Builder
	md.WriteString("# RAG 评估报告\n")
	md.WriteString(fmt.Sprintf("运行时间: %s\n", r.RunAt.Format("2006-01-02 15:04:05")))
	md.WriteString(fmt.Sprintf("数据集: %s\n", datasetReportName(r.DatasetPath)))
	switch r.GenerationMode {
	case GenerationModeMock:
		md.WriteString("生成模式: 模拟 (mock)\n\n")
		md.WriteString("模拟输出仅用于验证评测流程，不代表真实 LLM 答案质量。\n\n")
	case GenerationModeRetrievalSummary:
		md.WriteString("生成模式: 检索摘要 (retrieval_summary)\n\n")
		md.WriteString("答案来自检索证据的确定性摘要，未调用真实 LLM；生成侧指标仅评价摘要输出，不代表模型答案正确率。\n\n")
	case GenerationModeLLM:
		md.WriteString("生成模式: 真实LLM (llm)\n\n")
		md.WriteString("生成侧指标基于真实 LLM 输出；调用失败作为错误记录，不使用摘要替代。\n\n")
	default:
		md.WriteString("生成模式: 未记录或未知，无法判定\n\n")
	}
	md.WriteString("命中率等召回层指标仅衡量检索；Faithfulness 等生成侧指标是启发式证据检查，不等同于模型答案正确率。\n\n")

	if len(r.PreflightWarnings) > 0 {
		md.WriteString("## 预检失败\n\n本报告仅供诊断。\n\n")
		for _, warning := range r.PreflightWarnings {
			fmt.Fprintf(&md, "- %s\n", warning)
		}
		md.WriteByte('\n')
	}

	md.WriteString("## 聚合指标\n")
	md.WriteString("| 指标 | 值 |\n")
	md.WriteString("|------|----| \n")
	md.WriteString(fmt.Sprintf("| 总用例数 | %d |\n", r.Metrics.TotalCases))
	md.WriteString(fmt.Sprintf("| 指标版本 | %d |\n", r.MetricsVersion))
	md.WriteString(fmt.Sprintf("| 可回答用例数 | %d |\n", r.Metrics.AnswerableCases))
	md.WriteString(fmt.Sprintf("| 无答案用例数 | %d |\n", r.Metrics.NoAnswerCases))
	md.WriteString(fmt.Sprintf("| 无答案正确率 | %.2f%% |\n", r.Metrics.NoAnswerAccuracy*100))
	md.WriteString(fmt.Sprintf("| 命中率 (Hit Rate) | %.2f%% |\n", r.Metrics.HitRate*100))
	md.WriteString(fmt.Sprintf("| 文档命中率（标注 %d 用例） | %.2f%% |\n", r.Metrics.DocumentAnnotatedCases, r.Metrics.DocumentHitRate*100))
	md.WriteString(fmt.Sprintf("| Chunk 命中率（标注 %d 用例） | %.2f%% |\n", r.Metrics.ChunkAnnotatedCases, r.Metrics.ChunkHitRate*100))
	md.WriteString(fmt.Sprintf("| 答案片段命中率（标注 %d 用例，召回层） | %.2f%% |\n", r.Metrics.SnippetAnnotatedCases, r.Metrics.AnswerSnippetHitRate*100))
	md.WriteString(fmt.Sprintf("| 直接证据命中率（标注 %d 用例，召回层） | %.2f%% |\n", r.Metrics.DirectEvidenceAnnotatedCases, r.Metrics.DirectEvidenceHitRate*100))
	md.WriteString(fmt.Sprintf("| 证据区间命中率（Span Hit Rate，标注 %d 用例） | %.2f%% |\n", r.Metrics.SpanAnnotatedCases, r.Metrics.SpanHitRate*100))
	md.WriteString(fmt.Sprintf("| 证据区间 MRR（标注 %d 用例） | %.4f |\n", r.Metrics.SpanAnnotatedCases, r.Metrics.SpanMRR))
	md.WriteString(fmt.Sprintf("| 证据覆盖率（标注 %d 用例） | %.2f%% |\n", r.Metrics.SpanAnnotatedCases, r.Metrics.EvidenceRecall*100))
	md.WriteString(fmt.Sprintf("| 完整证据率（标注 %d 用例） | %.2f%% |\n", r.Metrics.SpanAnnotatedCases, r.Metrics.CompleteEvidenceRate*100))
	md.WriteString(fmt.Sprintf("| 无法定位的目标文档片段数 | %d |\n", r.Metrics.SpanUnlocatedChunks))
	md.WriteString(fmt.Sprintf("| Faithfulness 证据忠实度（陈述级） | %.2f%% |\n", r.Metrics.FaithfulnessScore*100))
	md.WriteString(fmt.Sprintf("| 未支撑答案率（答案级，启发式） | %.2f%% |\n", r.Metrics.HallucinationRate*100))
	md.WriteString(fmt.Sprintf("| 未支撑陈述率（陈述级，启发式） | %.2f%% |\n", r.Metrics.UnsupportedClaimRate*100))
	md.WriteString(fmt.Sprintf("| 可评估答案数 | %d |\n", r.Metrics.FaithfulnessEvaluatedCases))
	md.WriteString(fmt.Sprintf("| MRR | %.4f |\n", r.Metrics.MRR))
	md.WriteString(fmt.Sprintf("| 检索时延 P50 | %.0fms |\n", r.Metrics.RetrievalLatencyP50Ms))
	md.WriteString(fmt.Sprintf("| 检索时延 P95 | %.0fms |\n", r.Metrics.RetrievalLatencyP95Ms))
	md.WriteString(fmt.Sprintf("| 生成时延 P50 | %.0fms |\n", r.Metrics.GenerationLatencyP50Ms))
	md.WriteString(fmt.Sprintf("| 生成时延 P95 | %.0fms |\n\n", r.Metrics.GenerationLatencyP95Ms))

	failedCases := make([]CaseReport, 0)
	for _, c := range r.Cases {
		if !c.NoAnswerCorrect && (!c.Hit || c.Error != "" || c.UnsupportedAnswer || (c.FailureCategory != "" && c.FailureCategory != offline.FailureCategoryNoAnswerConfirmed)) {
			failedCases = append(failedCases, c)
		}
	}

	if len(failedCases) > 0 {
		md.WriteString("## 失败用例\n")
		md.WriteString("| ID | 问题 | 分类 | 原因 | 未支撑陈述 | 错误 |\n")
		md.WriteString("|----|----|------|------|------------|-----|\n")
		for _, c := range failedCases {
			errorMsg := c.Error
			if !c.Hit && c.Error == "" {
				errorMsg = "未命中"
			}
			md.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %d | %s |\n", c.CaseID, c.Question, c.FailureCategory, c.FailureReason, c.UnsupportedClaimCount, errorMsg))
		}
	}

	noAnswerCases := make([]CaseReport, 0)
	for _, c := range r.Cases {
		if c.NoAnswer {
			noAnswerCases = append(noAnswerCases, c)
		}
	}
	if len(noAnswerCases) > 0 {
		md.WriteString("## 无答案评估\n")
		md.WriteString("| ID | 问题 | 结果 | 说明 |\n")
		md.WriteString("|----|----|------|------|\n")
		for _, c := range noAnswerCases {
			status := "策略误命中"
			reason := c.FailureReason
			if c.NoAnswerCorrect {
				status = "正确拒答"
			}
			md.WriteString(fmt.Sprintf("| %s | %s | %s | %s |\n", c.CaseID, c.Question, status, reason))
		}
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory %s: %w", dir, err)
	}

	return os.WriteFile(path, []byte(md.String()), 0644)
}
