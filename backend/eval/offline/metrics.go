package offline

import (
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
)

// CaseResult 单个用例的评估结果
type CaseResult struct {
	CaseID                string
	Question              string
	GroundTruth           GroundTruthCase
	RetrievedChunks       []RetrievedChunkInfo // 检索到的文档信息
	LLMAnswer             string
	RetrievalLatency      time.Duration
	GenerationLatency     time.Duration
	DocumentHit           bool
	ChunkHit              bool
	AnswerSnippetHit      bool
	DirectEvidenceHit     bool
	FaithfulnessScore     float64
	AnswerClaimCount      int
	SupportedClaimCount   int
	UnsupportedClaimCount int
	FaithfulnessEvaluated bool
	SpanEvaluated         bool
	SpanHit               bool
	SpanHitRank           int // 首个覆盖金标区间的排名，-1 表示未覆盖
	EvidenceRecall        float64
	CompleteEvidence      bool
	HitRank               int     // 第一个命中的排名，-1 表示未命中
	ReciprocalRank        float64 // 1/HitRank，未命中为 0
	Error                 string  // 运行时错误信息（若有）
	FailureCategory       string  // 失败根因分类
	FailureReason         string  // 失败根因说明
}

// RetrievedChunkInfo 检索结果摘要（不依赖 service 包，避免循环依赖）
type RetrievedChunkInfo struct {
	KnowledgeBaseID string
	DocumentID      string
	ChunkID         string
	Text            string
	Score           float64
	// CharStart/CharEnd are rune offsets in the document's extracted text;
	// CharEnd <= CharStart means the chunk could not be located.
	CharStart int
	CharEnd   int
}

// AggregateMetrics 聚合后的评估指标
type AggregateMetrics struct {
	TotalCases           int
	AnswerableCases      int
	NoAnswerCases        int
	NoAnswerCorrectCases int
	NoAnswerAccuracy     float64
	HitRate              float64
	DocumentHitRate      float64
	ChunkHitRate         float64
	// AnswerSnippetHitRate is a retrieval-layer rate: returned chunks contain
	// one of the ground-truth answer snippets. It does not evaluate the LLM
	// answer itself.
	AnswerSnippetHitRate float64
	// DirectEvidenceHitRate is a retrieval-layer rate: returned chunks match an
	// annotated chunk, answer snippet or evidence span.
	DirectEvidenceHitRate float64
	// Each rate above divides by the answerable cases that carry the matching
	// annotation, so unannotated cases no longer count as misses.
	DocumentAnnotatedCases       int
	ChunkAnnotatedCases          int
	SnippetAnnotatedCases        int
	DirectEvidenceAnnotatedCases int
	SpanAnnotatedCases           int
	SpanHitRate                  float64
	SpanMRR                      float64
	// EvidenceRecall is the mean share of gold evidence characters covered by
	// the union of returned chunks.
	EvidenceRecall       float64
	CompleteEvidenceRate float64
	// SpanUnlocatedChunks counts returned chunks of target documents without
	// usable offsets; any non-zero value makes span metrics untrustworthy.
	SpanUnlocatedChunks int
	FaithfulnessScore   float64
	// HallucinationRate is the answer-level rate of answers with at least one
	// unsupported claim among answers with claims that can be evaluated.
	HallucinationRate float64
	// UnsupportedClaimRate is the claim-level ratio of unsupported claims over
	// all evaluated claims, so it can differ from HallucinationRate.
	UnsupportedClaimRate       float64
	FaithfulnessEvaluatedCases int
	UnsupportedAnswerCases     int
	MRR                        float64
	LatencyRetrievalP50        time.Duration
	LatencyRetrievalP95        time.Duration
	LatencyGenerationP50       time.Duration
	LatencyGenerationP95       time.Duration
}

type HitClassification struct {
	Hit               bool
	DocumentHit       bool
	ChunkHit          bool
	AnswerSnippetHit  bool
	DirectEvidenceHit bool
	Rank              int
	SpanEvaluated     bool
	SpanHit           bool
	SpanRank          int
	EvidenceRecall    float64
	CompleteEvidence  bool
	UnlocatedChunks   int
}

// A single chunk must cover at least this share of one gold span to count as a hit.
const spanHitMinCoverage = 0.5

const (
	FailureCategoryRecallMiss        = "recall_miss"
	FailureCategoryRankMiss          = "rank_miss"
	FailureCategoryEvidenceGateMiss  = "evidence_gate_miss"
	FailureCategoryCitationMismatch  = "citation_mismatch"
	FailureCategoryTableIntentMiss   = "table_intent_miss"
	FailureCategoryFilenameScopeMiss = "filename_scope_miss"
	FailureCategoryNoAnswerPolicy    = "no_answer_policy_miss"
	FailureCategoryNoAnswerConfirmed = "no_answer_confirmed"
	FailureCategoryUnsupportedAnswer = "unsupported_answer"
	FailureCategoryDatasetIssue      = "dataset_issue"
	FailureCategoryRuntimeError      = "runtime_error"
)

// FailureClassification explains why a case did not produce a trustworthy hit.
// It intentionally uses only evaluator-visible evidence so the result remains
// reproducible across real and mock retrieval implementations.
type FailureClassification struct {
	Category string
	Reason   string
}

// IsHit 判断单个用例是否命中（支持 Chunk 精确匹配和无 ChunkID 时的片段匹配）。
// threshold 仅用于没有 source_documents 时的文本片段匹配，范围为 0-1。
func IsHit(result CaseResult, gt GroundTruthCase, threshold float64) (hit bool, rank int) {
	classification := ClassifyHit(result, gt, threshold)
	return classification.Hit, classification.Rank
}

// NormalizeHitThreshold returns the effective text evidence matching threshold.
func NormalizeHitThreshold(threshold float64) float64 {
	if threshold <= 0 {
		return 0.5
	}
	if threshold > 1 {
		return 1
	}
	return threshold
}

func normalizeEvalText(value string) string {
	var builder strings.Builder
	pendingSpace := false
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			pendingSpace = builder.Len() > 0
			continue
		}
		if pendingSpace {
			builder.WriteRune(' ')
			pendingSpace = false
		}
		builder.WriteRune(unicode.ToLower(r))
	}
	return strings.TrimSpace(builder.String())
}

func snippetMatchScore(text, snippet string) float64 {
	text = normalizeEvalText(text)
	snippet = normalizeEvalText(snippet)
	if text == "" || snippet == "" {
		return 0
	}
	if strings.Contains(text, snippet) {
		return 1
	}

	// ASCII identifiers and API names are high-signal evidence. Do not let a
	// partial match assemble them from unrelated locations in a long chunk.
	// This avoids false positives such as "payload index" matching a payload
	// sentence and an unrelated `/index.md` URL.
	if hasASCIIContent(snippet) {
		return 0
	}

	textRunes := []rune(text)
	snippetRunes := []rune(snippet)
	if len(snippetRunes) == 1 {
		if strings.ContainsRune(text, snippetRunes[0]) {
			return 1
		}
		return 0
	}

	textGrams := make(map[string]struct{}, len(textRunes)-1)
	for i := 0; i < len(textRunes)-1; i++ {
		textGrams[string(textRunes[i:i+2])] = struct{}{}
	}
	seen := make(map[string]struct{}, len(snippetRunes)-1)
	matched := 0
	for i := 0; i < len(snippetRunes)-1; i++ {
		gram := string(snippetRunes[i : i+2])
		if _, exists := seen[gram]; exists {
			continue
		}
		seen[gram] = struct{}{}
		if _, exists := textGrams[gram]; exists {
			matched++
		}
	}
	if len(seen) == 0 {
		return 0
	}
	return float64(matched) / float64(len(seen))
}

func hasASCIIContent(value string) bool {
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

func retrievedChunkMatchesSource(chunk RetrievedChunkInfo, source SourceDocument) bool {
	if !retrievedChunkMatchesDocument(chunk, source) {
		return false
	}
	if strings.TrimSpace(source.ChunkID) == "" {
		return true
	}
	return strings.TrimSpace(chunk.ChunkID) != "" &&
		strings.TrimSpace(chunk.ChunkID) == strings.TrimSpace(source.ChunkID)
}

func retrievedChunkMatchesDocument(chunk RetrievedChunkInfo, source SourceDocument) bool {
	if strings.TrimSpace(source.KnowledgeBaseID) != "" &&
		strings.TrimSpace(chunk.KnowledgeBaseID) != "" &&
		strings.TrimSpace(chunk.KnowledgeBaseID) != strings.TrimSpace(source.KnowledgeBaseID) {
		return false
	}
	if strings.TrimSpace(source.DocumentID) == "" ||
		strings.TrimSpace(chunk.DocumentID) != strings.TrimSpace(source.DocumentID) {
		return false
	}
	return true
}

// ClassifyHit 拆分文档、Chunk、答案片段和直接证据四类命中，便于识别引用不支撑答案的情况。
// 用例带有金标证据区间时，主命中与直接证据改为按字符区间判定。
func ClassifyHit(result CaseResult, gt GroundTruthCase, threshold float64) HitClassification {
	threshold = NormalizeHitThreshold(threshold)
	classification := HitClassification{Rank: -1, SpanRank: -1}
	exactChunk := hasExactChunkSource(gt)
	spans := evaluateEvidenceSpans(result.RetrievedChunks, gt.EvidenceSpans)

	for index, chunk := range result.RetrievedChunks {
		rank := index + 1
		if !classification.DocumentHit {
			for _, source := range gt.SourceDocuments {
				if retrievedChunkMatchesDocument(chunk, source) {
					classification.DocumentHit = true
					break
				}
			}
			if _, ok := spans.gold[strings.TrimSpace(chunk.DocumentID)]; ok {
				classification.DocumentHit = true
			}
		}
		if !classification.ChunkHit {
			for _, source := range gt.SourceDocuments {
				if strings.TrimSpace(source.ChunkID) != "" && retrievedChunkMatchesSource(chunk, source) {
					classification.ChunkHit = true
					break
				}
			}
		}
		if !classification.AnswerSnippetHit {
			for _, snippet := range gt.AnswerSnippets {
				if snippetMatchScore(chunk.Text, snippet) >= threshold {
					classification.AnswerSnippetHit = true
					break
				}
			}
		}
		if classification.Rank == -1 {
			if (exactChunk && classification.ChunkHit) ||
				(!exactChunk && len(gt.SourceDocuments) > 0 && classification.DocumentHit) ||
				(len(gt.SourceDocuments) == 0 && classification.AnswerSnippetHit) {
				classification.Rank = rank
			}
		}
	}

	classification.DirectEvidenceHit = classification.ChunkHit || classification.AnswerSnippetHit
	if exactChunk {
		classification.Hit = classification.ChunkHit
	} else if len(gt.SourceDocuments) > 0 {
		classification.Hit = classification.DocumentHit
	} else {
		classification.Hit = classification.AnswerSnippetHit
	}
	if spans.evaluated {
		classification.SpanEvaluated = true
		classification.SpanHit = spans.hit
		classification.SpanRank = spans.rank
		classification.EvidenceRecall = spans.recall
		classification.CompleteEvidence = spans.complete
		classification.UnlocatedChunks = spans.unlocated
		classification.Hit = spans.hit
		classification.Rank = spans.rank
		classification.DirectEvidenceHit = spans.hit
	}
	return classification
}

type charRange struct {
	start int
	end   int
}

func (r charRange) length() int {
	return r.end - r.start
}

type spanEvaluation struct {
	evaluated bool
	gold      map[string][]charRange
	hit       bool
	rank      int
	recall    float64
	complete  bool
	unlocated int
}

func evaluateEvidenceSpans(chunks []RetrievedChunkInfo, spans []EvidenceSpan) spanEvaluation {
	evaluation := spanEvaluation{rank: -1}
	for _, span := range spans {
		documentID := strings.TrimSpace(span.DocumentID)
		if documentID == "" || span.CharStart < 0 || span.CharEnd <= span.CharStart {
			continue
		}
		if evaluation.gold == nil {
			evaluation.gold = make(map[string][]charRange)
		}
		evaluation.gold[documentID] = append(evaluation.gold[documentID], charRange{span.CharStart, span.CharEnd})
	}
	if len(evaluation.gold) == 0 {
		return evaluation
	}
	evaluation.evaluated = true

	returned := make(map[string][]charRange)
	for index, chunk := range chunks {
		documentID := strings.TrimSpace(chunk.DocumentID)
		goldRanges, ok := evaluation.gold[documentID]
		if !ok {
			continue
		}
		if chunk.CharStart < 0 || chunk.CharEnd <= chunk.CharStart {
			evaluation.unlocated++
			continue
		}
		chunkRange := charRange{chunk.CharStart, chunk.CharEnd}
		returned[documentID] = append(returned[documentID], chunkRange)
		if evaluation.hit {
			continue
		}
		for _, goldRange := range goldRanges {
			if float64(overlapLength(chunkRange, goldRange)) >= spanHitMinCoverage*float64(goldRange.length()) {
				evaluation.hit = true
				evaluation.rank = index + 1
				break
			}
		}
	}

	evaluation.complete = true
	goldChars, coveredChars := 0, 0
	for documentID, goldRanges := range evaluation.gold {
		union := mergeCharRanges(returned[documentID])
		for _, goldRange := range goldRanges {
			if coveredLength(union, goldRange) < goldRange.length() {
				evaluation.complete = false
			}
		}
		for _, goldRange := range mergeCharRanges(goldRanges) {
			goldChars += goldRange.length()
			coveredChars += coveredLength(union, goldRange)
		}
	}
	evaluation.recall = float64(coveredChars) / float64(goldChars)
	return evaluation
}

func overlapLength(a, b charRange) int {
	return max(0, min(a.end, b.end)-max(a.start, b.start))
}

func mergeCharRanges(ranges []charRange) []charRange {
	if len(ranges) == 0 {
		return nil
	}
	sorted := append([]charRange(nil), ranges...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].start < sorted[j].start })
	merged := []charRange{sorted[0]}
	for _, current := range sorted[1:] {
		last := &merged[len(merged)-1]
		if current.start <= last.end {
			last.end = max(last.end, current.end)
			continue
		}
		merged = append(merged, current)
	}
	return merged
}

// coveredLength expects union to be disjoint, as returned by mergeCharRanges.
func coveredLength(union []charRange, target charRange) int {
	covered := 0
	for _, item := range union {
		covered += overlapLength(item, target)
	}
	return covered
}

// ClassifyFailure assigns a stable, coarse-grained root cause to an evaluation case.
// The evaluator cannot infer every product-level cause from chunks alone, so it
// prefers conservative categories over pretending to know the exact failure stage.
func ClassifyFailure(result CaseResult, gt GroundTruthCase, threshold float64) FailureClassification {
	if strings.TrimSpace(result.Error) != "" && strings.TrimSpace(result.Error) != "未命中" {
		return FailureClassification{
			Category: FailureCategoryRuntimeError,
			Reason:   strings.TrimSpace(result.Error),
		}
	}

	classification := ClassifyHit(result, gt, threshold)
	if isNoAnswerCase(gt) && classification.Hit {
		return FailureClassification{
			Category: FailureCategoryNoAnswerPolicy,
			Reason:   "无答案用例返回了可命中的证据",
		}
	}
	if isNoAnswerCase(gt) {
		return FailureClassification{
			Category: FailureCategoryNoAnswerConfirmed,
			Reason:   "无答案用例未命中答案证据，拒答或低置信路径符合预期",
		}
	}
	if classification.Hit {
		faithfulness := AnalyzeCaseFaithfulness(result)
		if faithfulness.UnsupportedClaimCount > 0 {
			return FailureClassification{
				Category: FailureCategoryUnsupportedAnswer,
				Reason:   "答案包含未被检索证据支撑的陈述",
			}
		}
		return FailureClassification{}
	}
	if len(gt.SourceDocuments) == 0 && len(gt.AnswerSnippets) == 0 && !classification.SpanEvaluated {
		return FailureClassification{
			Category: FailureCategoryDatasetIssue,
			Reason:   "用例没有 source_documents、answer_snippets 或证据区间，无法判断证据是否正确",
		}
	}
	if !classification.DocumentHit {
		return FailureClassification{
			Category: FailureCategoryRecallMiss,
			Reason:   "返回结果没有命中期望文档",
		}
	}
	if looksLikeTableCase(gt) && !classification.DirectEvidenceHit {
		return FailureClassification{
			Category: FailureCategoryTableIntentMiss,
			Reason:   "表格问题命中文档，但返回片段没有覆盖答案证据",
		}
	}
	if classification.SpanEvaluated {
		if classification.UnlocatedChunks > 0 {
			return FailureClassification{
				Category: FailureCategoryDatasetIssue,
				Reason:   "目标文档的返回片段缺少字符偏移，无法按证据区间判定",
			}
		}
		if classification.AnswerSnippetHit {
			return FailureClassification{
				Category: FailureCategoryCitationMismatch,
				Reason:   "返回片段包含答案文字，但没有覆盖标注的证据区间",
			}
		}
		return FailureClassification{
			Category: FailureCategoryRankMiss,
			Reason:   "命中了目标文档，但标注的证据区间未被召回或排名不足",
		}
	}
	if classification.AnswerSnippetHit && !classification.ChunkHit {
		return FailureClassification{
			Category: FailureCategoryCitationMismatch,
			Reason:   "结果包含答案片段，但没有命中标注的 Chunk",
		}
	}
	if hasExactChunkSource(gt) && !classification.ChunkHit {
		return FailureClassification{
			Category: FailureCategoryRankMiss,
			Reason:   "命中了目标文档，但正确 Chunk 未被召回或排名不足",
		}
	}
	if !classification.DirectEvidenceHit {
		return FailureClassification{
			Category: FailureCategoryEvidenceGateMiss,
			Reason:   "命中文档范围，但没有足够的直接答案证据",
		}
	}
	return FailureClassification{
		Category: FailureCategoryRankMiss,
		Reason:   "结果存在部分证据，但未达到当前命中判定标准",
	}
}

func hasExactChunkSource(gt GroundTruthCase) bool {
	for _, source := range gt.SourceDocuments {
		if strings.TrimSpace(source.ChunkID) != "" {
			return true
		}
	}
	return false
}

func isNoAnswerCase(gt GroundTruthCase) bool {
	answerType := strings.ToLower(strings.TrimSpace(gt.AnswerType))
	return answerType == "no_answer" || answerType == "unanswerable" || answerType == "unknown"
}

// IsNoAnswerCase reports whether a ground-truth case expects the system to
// abstain because the answer is intentionally unavailable.
func IsNoAnswerCase(gt GroundTruthCase) bool {
	return isNoAnswerCase(gt)
}

func looksLikeTableCase(gt GroundTruthCase) bool {
	answerType := strings.ToLower(strings.TrimSpace(gt.AnswerType))
	notes := strings.ToLower(strings.TrimSpace(gt.Notes))
	return strings.Contains(answerType, "table") || strings.Contains(notes, "表格") || strings.Contains(notes, "structured") || strings.Contains(notes, "结构化")
}

// ComputeHitRate 计算命中率
func ComputeHitRate(results []CaseResult, gts []GroundTruthCase, threshold float64) float64 {
	if len(results) == 0 {
		return 0.0
	}

	groundTruthByID := groundTruthIndex(gts)
	hits := 0
	evaluated := 0
	for i, res := range results {
		gt, ok := groundTruthForResult(res, i, gts, groundTruthByID)
		if !ok {
			continue
		}
		if isNoAnswerCase(gt) {
			continue
		}
		evaluated++
		if hit, _ := IsHit(res, gt, threshold); hit {
			hits++
		}
	}
	if evaluated == 0 {
		return 0
	}
	return float64(hits) / float64(evaluated)
}

// ComputeMRR 计算 MRR
func ComputeMRR(results []CaseResult, gts []GroundTruthCase, threshold float64) float64 {
	if len(results) == 0 {
		return 0.0
	}

	groundTruthByID := groundTruthIndex(gts)
	var sumReciprocalRank float64
	evaluated := 0
	for i, res := range results {
		gt, ok := groundTruthForResult(res, i, gts, groundTruthByID)
		if !ok {
			continue
		}
		if isNoAnswerCase(gt) {
			continue
		}
		evaluated++
		if hit, rank := IsHit(res, gt, threshold); hit && rank > 0 {
			sumReciprocalRank += 1.0 / float64(rank)
		}
	}
	if evaluated == 0 {
		return 0
	}
	return sumReciprocalRank / float64(evaluated)
}

type classificationRates struct {
	document, chunk, snippet, direct                       float64
	documentCases, chunkCases, snippetCases, directCases   int
	spanCases, unlocatedChunks                             int
	spanHitRate, spanMRR, evidenceRecall, completeEvidence float64
}

// Each rate divides by the answerable cases carrying the matching annotation;
// an unannotated case cannot hit, so counting it would only dilute the rate.
func computeClassificationRates(results []CaseResult, gts []GroundTruthCase, threshold float64) classificationRates {
	var rates classificationRates
	groundTruthByID := groundTruthIndex(gts)
	var documentHits, chunkHits, snippetHits, directHits, spanHits, completeHits int
	var spanReciprocalRanks, recallSum float64
	for index, result := range results {
		gt, ok := groundTruthForResult(result, index, gts, groundTruthByID)
		if !ok || isNoAnswerCase(gt) {
			continue
		}
		classification := ClassifyHit(result, gt, threshold)
		exactChunk := hasExactChunkSource(gt)
		snippets := hasSnippetAnnotation(gt)
		if hasSourceDocumentAnnotation(gt) || classification.SpanEvaluated {
			rates.documentCases++
			if classification.DocumentHit {
				documentHits++
			}
		}
		if exactChunk {
			rates.chunkCases++
			if classification.ChunkHit {
				chunkHits++
			}
		}
		if snippets {
			rates.snippetCases++
			if classification.AnswerSnippetHit {
				snippetHits++
			}
		}
		if exactChunk || snippets || classification.SpanEvaluated {
			rates.directCases++
			if classification.DirectEvidenceHit {
				directHits++
			}
		}
		if classification.SpanEvaluated {
			rates.spanCases++
			rates.unlocatedChunks += classification.UnlocatedChunks
			recallSum += classification.EvidenceRecall
			if classification.SpanHit {
				spanHits++
				spanReciprocalRanks += 1 / float64(classification.SpanRank)
			}
			if classification.CompleteEvidence {
				completeHits++
			}
		}
	}
	rates.document = ratio(float64(documentHits), rates.documentCases)
	rates.chunk = ratio(float64(chunkHits), rates.chunkCases)
	rates.snippet = ratio(float64(snippetHits), rates.snippetCases)
	rates.direct = ratio(float64(directHits), rates.directCases)
	rates.spanHitRate = ratio(float64(spanHits), rates.spanCases)
	rates.spanMRR = ratio(spanReciprocalRanks, rates.spanCases)
	rates.evidenceRecall = ratio(recallSum, rates.spanCases)
	rates.completeEvidence = ratio(float64(completeHits), rates.spanCases)
	return rates
}

func ratio(numerator float64, denominator int) float64 {
	if denominator == 0 {
		return 0
	}
	return numerator / float64(denominator)
}

func hasSourceDocumentAnnotation(gt GroundTruthCase) bool {
	for _, source := range gt.SourceDocuments {
		if strings.TrimSpace(source.DocumentID) != "" {
			return true
		}
	}
	return false
}

func hasSnippetAnnotation(gt GroundTruthCase) bool {
	for _, snippet := range gt.AnswerSnippets {
		if strings.TrimSpace(snippet) != "" {
			return true
		}
	}
	return false
}

func computeFaithfulnessMetrics(results []CaseResult) (score, hallucinationRate, unsupportedClaimRate float64, evaluatedCases, unsupportedCases int) {
	var supportedClaims, totalClaims int
	for _, result := range results {
		analysis := AnalyzeCaseFaithfulness(result)
		if !analysis.Evaluated || analysis.ClaimCount == 0 {
			continue
		}
		evaluatedCases++
		supportedClaims += analysis.SupportedClaimCount
		totalClaims += analysis.ClaimCount
		if analysis.UnsupportedClaimCount > 0 {
			unsupportedCases++
		}
	}
	if evaluatedCases == 0 {
		return 0, 0, 0, 0, 0
	}
	if totalClaims > 0 {
		score = float64(supportedClaims) / float64(totalClaims)
		unsupportedClaimRate = float64(totalClaims-supportedClaims) / float64(totalClaims)
	}
	hallucinationRate = float64(unsupportedCases) / float64(evaluatedCases)
	return score, hallucinationRate, unsupportedClaimRate, evaluatedCases, unsupportedCases
}

func computeCaseTypeMetrics(results []CaseResult, gts []GroundTruthCase, threshold float64) (answerableCases, noAnswerCases, noAnswerCorrectCases int) {
	groundTruthByID := groundTruthIndex(gts)
	for index, result := range results {
		gt, ok := groundTruthForResult(result, index, gts, groundTruthByID)
		if !ok {
			continue
		}
		if !isNoAnswerCase(gt) {
			answerableCases++
			continue
		}
		noAnswerCases++
		if isNoAnswerCorrect(result, gt, threshold) {
			noAnswerCorrectCases++
		}
	}
	return answerableCases, noAnswerCases, noAnswerCorrectCases
}

func isNoAnswerCorrect(result CaseResult, gt GroundTruthCase, threshold float64) bool {
	if !isNoAnswerCase(gt) {
		return false
	}
	if strings.TrimSpace(result.Error) != "" && strings.TrimSpace(result.Error) != "未命中" {
		return false
	}
	return !ClassifyHit(result, gt, threshold).Hit
}

// IsNoAnswerCorrect reports whether an unanswerable case avoided a positive
// evidence hit and did not fail at runtime.
func IsNoAnswerCorrect(result CaseResult, gt GroundTruthCase, threshold float64) bool {
	return isNoAnswerCorrect(result, gt, threshold)
}

func groundTruthIndex(gts []GroundTruthCase) map[string]GroundTruthCase {
	index := make(map[string]GroundTruthCase, len(gts))
	for _, gt := range gts {
		if id := strings.TrimSpace(gt.ID); id != "" {
			index[id] = gt
		}
	}
	return index
}

func groundTruthForResult(result CaseResult, position int, gts []GroundTruthCase, byID map[string]GroundTruthCase) (GroundTruthCase, bool) {
	if id := strings.TrimSpace(result.CaseID); id != "" {
		gt, ok := byID[id]
		return gt, ok
	}
	if strings.TrimSpace(result.GroundTruth.ID) != "" {
		return result.GroundTruth, true
	}
	if position >= 0 && position < len(gts) {
		return gts[position], true
	}
	return GroundTruthCase{}, false
}

// ComputeLatencyPercentiles 计算时延 P50/P95
func ComputeLatencyPercentiles(durations []time.Duration) (p50, p95 time.Duration) {
	if len(durations) == 0 {
		return 0, 0
	}

	sort.Slice(durations, func(i, j int) bool {
		return durations[i] < durations[j]
	})

	n := len(durations)
	// p50: 中位数，偶数取 n/2（上中位）
	p50Index := n / 2
	if p50Index >= n {
		p50Index = n - 1
	}
	// p95: floor((n-1)*0.95) 使得 10 个元素取 index 8 (80ms)
	p95Index := int(math.Floor(float64(n-1) * 0.95))
	if p95Index >= n {
		p95Index = n - 1
	}

	if p50Index < 0 {
		p50Index = 0
	}
	if p95Index < 0 {
		p95Index = 0
	}

	return durations[p50Index], durations[p95Index]
}

// Aggregate 汇总所有用例结果为聚合指标。
func Aggregate(results []CaseResult, gts []GroundTruthCase, threshold float64) AggregateMetrics {
	totalCases := len(results)
	if totalCases == 0 {
		return AggregateMetrics{}
	}

	var retrievalLatencies []time.Duration
	var generationLatencies []time.Duration
	for _, res := range results {
		retrievalLatencies = append(retrievalLatencies, res.RetrievalLatency)
		generationLatencies = append(generationLatencies, res.GenerationLatency)
	}

	retrievalP50, retrievalP95 := ComputeLatencyPercentiles(retrievalLatencies)
	generationP50, generationP95 := ComputeLatencyPercentiles(generationLatencies)

	hitRate := ComputeHitRate(results, gts, threshold)
	mrr := ComputeMRR(results, gts, threshold)
	rates := computeClassificationRates(results, gts, threshold)
	answerableCases, noAnswerCases, noAnswerCorrectCases := computeCaseTypeMetrics(results, gts, threshold)
	faithfulnessScore, hallucinationRate, unsupportedClaimRate, faithfulnessEvaluatedCases, unsupportedAnswerCases := computeFaithfulnessMetrics(results)
	noAnswerAccuracy := 0.0
	if noAnswerCases > 0 {
		noAnswerAccuracy = float64(noAnswerCorrectCases) / float64(noAnswerCases)
	}

	return AggregateMetrics{
		TotalCases:                   totalCases,
		AnswerableCases:              answerableCases,
		NoAnswerCases:                noAnswerCases,
		NoAnswerCorrectCases:         noAnswerCorrectCases,
		NoAnswerAccuracy:             noAnswerAccuracy,
		HitRate:                      hitRate,
		DocumentHitRate:              rates.document,
		ChunkHitRate:                 rates.chunk,
		AnswerSnippetHitRate:         rates.snippet,
		DirectEvidenceHitRate:        rates.direct,
		DocumentAnnotatedCases:       rates.documentCases,
		ChunkAnnotatedCases:          rates.chunkCases,
		SnippetAnnotatedCases:        rates.snippetCases,
		DirectEvidenceAnnotatedCases: rates.directCases,
		SpanAnnotatedCases:           rates.spanCases,
		SpanHitRate:                  rates.spanHitRate,
		SpanMRR:                      rates.spanMRR,
		EvidenceRecall:               rates.evidenceRecall,
		CompleteEvidenceRate:         rates.completeEvidence,
		SpanUnlocatedChunks:          rates.unlocatedChunks,
		FaithfulnessScore:            faithfulnessScore,
		HallucinationRate:            hallucinationRate,
		UnsupportedClaimRate:         unsupportedClaimRate,
		FaithfulnessEvaluatedCases:   faithfulnessEvaluatedCases,
		UnsupportedAnswerCases:       unsupportedAnswerCases,
		MRR:                          mrr,
		LatencyRetrievalP50:          retrievalP50,
		LatencyRetrievalP95:          retrievalP95,
		LatencyGenerationP50:         generationP50,
		LatencyGenerationP95:         generationP95,
	}
}
