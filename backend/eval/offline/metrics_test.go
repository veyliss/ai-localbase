package offline

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestIsHit(t *testing.T) {
	// Case 1: Doc-ID hit
	gt1 := GroundTruthCase{
		SourceDocuments: []SourceDocument{
			{DocumentID: "doc-1"},
		},
	}
	result1 := CaseResult{
		RetrievedChunks: []RetrievedChunkInfo{
			{DocumentID: "doc-2"},
			{DocumentID: "doc-1"},
		},
	}
	hit, rank := IsHit(result1, gt1, 0.5)
	assert.True(t, hit)
	assert.Equal(t, 2, rank)

	// Case 2: Text snippet hit
	gt2 := GroundTruthCase{
		AnswerSnippets: []string{"apple", "banana"},
	}
	result2 := CaseResult{
		RetrievedChunks: []RetrievedChunkInfo{
			{Text: "orange juice"},
			{Text: "I like banana and grape"},
		},
	}
	hit, rank = IsHit(result2, gt2, 0.5)
	assert.True(t, hit)
	assert.Equal(t, 2, rank)

	// Case 3: No hit
	gt3 := GroundTruthCase{
		SourceDocuments: []SourceDocument{
			{DocumentID: "doc-3"},
		},
		AnswerSnippets: []string{"cherry"},
	}
	result3 := CaseResult{
		RetrievedChunks: []RetrievedChunkInfo{
			{DocumentID: "doc-4"},
			{Text: "pineapple"},
		},
	}
	hit, rank = IsHit(result3, gt3, 0.5)
	assert.False(t, hit)
	assert.Equal(t, -1, rank)
}

func TestIsHitRequiresExactChunkWhenGroundTruthProvidesChunkID(t *testing.T) {
	gt := GroundTruthCase{
		SourceDocuments: []SourceDocument{{
			KnowledgeBaseID: "kb-1",
			DocumentID:      "doc-1",
			ChunkID:         "chunk-target",
		}},
	}

	wrongOnly, rank := IsHit(CaseResult{RetrievedChunks: []RetrievedChunkInfo{
		{KnowledgeBaseID: "kb-1", DocumentID: "doc-1", ChunkID: "chunk-other"},
	}}, gt, 0.5)
	assert.False(t, wrongOnly)
	assert.Equal(t, -1, rank)

	matched, rank := IsHit(CaseResult{RetrievedChunks: []RetrievedChunkInfo{
		{KnowledgeBaseID: "kb-1", DocumentID: "doc-1", ChunkID: "chunk-other"},
		{KnowledgeBaseID: "kb-1", DocumentID: "doc-1", ChunkID: "chunk-target"},
	}}, gt, 0.5)
	assert.True(t, matched)
	assert.Equal(t, 2, rank)

	wrongKnowledgeBase, rank := IsHit(CaseResult{RetrievedChunks: []RetrievedChunkInfo{
		{KnowledgeBaseID: "kb-2", DocumentID: "doc-1", ChunkID: "chunk-target"},
	}}, gt, 0.5)
	assert.False(t, wrongKnowledgeBase)
	assert.Equal(t, -1, rank)
}

func TestClassifyHitSeparatesDocumentHitFromDirectEvidence(t *testing.T) {
	gt := GroundTruthCase{SourceDocuments: []SourceDocument{{
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		ChunkID:         "chunk-target",
	}}}
	classification := ClassifyHit(CaseResult{RetrievedChunks: []RetrievedChunkInfo{{
		KnowledgeBaseID: "kb-1",
		DocumentID:      "doc-1",
		ChunkID:         "chunk-other",
	}}}, gt, 0.5)

	if !classification.DocumentHit {
		t.Fatal("expected document hit")
	}
	if classification.ChunkHit || classification.DirectEvidenceHit || classification.Hit {
		t.Fatalf("expected document-only hit without direct evidence, got %#v", classification)
	}
}

func TestIsHitUsesThresholdForPartialAnswerSnippet(t *testing.T) {
	gt := GroundTruthCase{AnswerSnippets: []string{"示例机构成立于1900年"}}
	result := CaseResult{RetrievedChunks: []RetrievedChunkInfo{{Text: "示例机构成立于1898年，位于示例城市。"}}}

	hit, _ := IsHit(result, gt, 0.4)
	if !hit {
		t.Fatal("expected partial snippet to pass the lower threshold")
	}
	hit, _ = IsHit(result, gt, 1)
	if hit {
		t.Fatal("expected partial snippet to fail the exact threshold")
	}
}

func TestSnippetMatchDoesNotJoinSeparatedASCIITerms(t *testing.T) {
	text := "Qdrant 的 payload 可以存储 JSON。来源：https://qdrant.tech/documentation/manage-data/indexing/index.md"
	if score := snippetMatchScore(text, "payload index"); score >= 0.5 {
		t.Fatalf("expected separated payload and index terms not to match, got %.3f", score)
	}
	if score := snippetMatchScore("Qdrant 的 payload index 用于加快点查询。", "payload index"); score != 1 {
		t.Fatalf("expected contiguous API phrase to match exactly, got %.3f", score)
	}
}

func TestComputeMetricsMatchGroundTruthByCaseID(t *testing.T) {
	groundTruth := []GroundTruthCase{
		{ID: "case-a", SourceDocuments: []SourceDocument{{DocumentID: "doc-a"}}},
		{ID: "case-b", SourceDocuments: []SourceDocument{{DocumentID: "doc-b"}}},
	}
	results := []CaseResult{
		{CaseID: "case-b", RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-b"}}},
		{CaseID: "case-a", RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-a"}}},
	}

	if got := ComputeHitRate(results, groundTruth, 0.5); got != 1 {
		t.Fatalf("expected ID-aligned hit rate 1, got %v", got)
	}
	if got := ComputeMRR(results, groundTruth, 0.5); got != 1 {
		t.Fatalf("expected ID-aligned MRR 1, got %v", got)
	}
}

func TestComputeHitRate(t *testing.T) {
	gts := []GroundTruthCase{
		{SourceDocuments: []SourceDocument{{DocumentID: "doc-a"}}},
		{AnswerSnippets: []string{"text-b"}},
		{SourceDocuments: []SourceDocument{{DocumentID: "doc-c"}}},
	}
	results := []CaseResult{
		{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-a"}}},
		{RetrievedChunks: []RetrievedChunkInfo{{Text: "some text-b content"}}},
		{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-x"}}},
	}

	hitRate := ComputeHitRate(results, gts, 0.5)
	assert.InDelta(t, 2.0/3.0, hitRate, 0.001)

	// Empty results
	hitRate = ComputeHitRate([]CaseResult{}, []GroundTruthCase{}, 0.5)
	assert.Equal(t, 0.0, hitRate)
}

func TestComputeMRR(t *testing.T) {
	gts := []GroundTruthCase{
		{SourceDocuments: []SourceDocument{{DocumentID: "doc-a"}}},
		{AnswerSnippets: []string{"text-b"}},
		{SourceDocuments: []SourceDocument{{DocumentID: "doc-c"}}},
		{SourceDocuments: []SourceDocument{{DocumentID: "doc-d"}}},
	}
	results := []CaseResult{
		{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-x"}, {DocumentID: "doc-a"}}},
		{RetrievedChunks: []RetrievedChunkInfo{{Text: "some text-b content"}}},
		{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-c"}}},
		{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-y"}}},
	}

	mrr := ComputeMRR(results, gts, 0.5)
	// Case 1: rank 2 -> 1/2
	// Case 2: rank 1 -> 1/1
	// Case 3: rank 1 -> 1/1
	// Case 4: no hit -> 0
	expectedMRR := (0.5 + 1.0 + 1.0 + 0.0) / 4.0
	assert.InDelta(t, expectedMRR, mrr, 0.001)

	// Empty results
	mrr = ComputeMRR([]CaseResult{}, []GroundTruthCase{}, 0.5)
	assert.Equal(t, 0.0, mrr)
}

func TestComputeLatencyPercentiles(t *testing.T) {
	durations := []time.Duration{
		10 * time.Millisecond,
		50 * time.Millisecond,
		20 * time.Millisecond,
		100 * time.Millisecond,
		5 * time.Millisecond,
		70 * time.Millisecond,
		30 * time.Millisecond,
		80 * time.Millisecond,
		60 * time.Millisecond,
		40 * time.Millisecond,
	}

	p50, p95 := ComputeLatencyPercentiles(durations)
	assert.Equal(t, 50*time.Millisecond, p50)
	assert.Equal(t, 80*time.Millisecond, p95)

	// Odd number of elements
	durationsOdd := []time.Duration{
		10 * time.Millisecond,
		50 * time.Millisecond,
		20 * time.Millisecond,
		100 * time.Millisecond,
		5 * time.Millisecond,
		70 * time.Millisecond,
		30 * time.Millisecond,
		80 * time.Millisecond,
		60 * time.Millisecond,
	}
	p50Odd, p95Odd := ComputeLatencyPercentiles(durationsOdd)
	assert.Equal(t, 50*time.Millisecond, p50Odd)
	assert.Equal(t, 80*time.Millisecond, p95Odd)

	// Single element
	durationsSingle := []time.Duration{100 * time.Millisecond}
	p50Single, p95Single := ComputeLatencyPercentiles(durationsSingle)
	assert.Equal(t, 100*time.Millisecond, p50Single)
	assert.Equal(t, 100*time.Millisecond, p95Single)

	// Empty durations
	p50Empty, p95Empty := ComputeLatencyPercentiles([]time.Duration{})
	assert.Equal(t, 0*time.Millisecond, p50Empty)
	assert.Equal(t, 0*time.Millisecond, p95Empty)
}

func TestClassifyFailureDistinguishesRecallRankAndCitation(t *testing.T) {
	gt := GroundTruthCase{
		SourceDocuments: []SourceDocument{{DocumentID: "doc-1", ChunkID: "chunk-1"}},
		AnswerSnippets:  []string{"目标答案"},
	}

	recall := ClassifyFailure(CaseResult{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-2"}}}, gt, 0.5)
	assert.Equal(t, FailureCategoryRecallMiss, recall.Category)

	rank := ClassifyFailure(CaseResult{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-1", ChunkID: "chunk-2"}}}, gt, 0.5)
	assert.Equal(t, FailureCategoryRankMiss, rank.Category)

	citation := ClassifyFailure(CaseResult{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-1", ChunkID: "chunk-2", Text: "目标答案"}}}, gt, 0.5)
	assert.Equal(t, FailureCategoryCitationMismatch, citation.Category)
}

func TestClassifyFailureRecognizesStructuredTableCases(t *testing.T) {
	gt := GroundTruthCase{
		Notes:           "公开合成结构化数据样本；用于验证最高值和文件范围意图",
		SourceDocuments: []SourceDocument{{DocumentID: "doc-1", ChunkID: "row-1"}},
		AnswerSnippets:  []string{"300 元"},
	}
	result := CaseResult{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-1", ChunkID: "row-2", Text: "成员甲 薪资 200"}}}

	assert.Equal(t, FailureCategoryTableIntentMiss, ClassifyFailure(result, gt, 0.5).Category)

	gt.Notes = "公开合成表格样本"
	assert.Equal(t, FailureCategoryTableIntentMiss, ClassifyFailure(result, gt, 0.5).Category)

	gt.Notes = "structured rows"
	assert.Equal(t, FailureCategoryTableIntentMiss, ClassifyFailure(result, gt, 0.5).Category)

	gt.Notes = "公开合成补充样本，无固定来源"
	assert.Equal(t, FailureCategoryRankMiss, ClassifyFailure(result, gt, 0.5).Category)
}

func TestNoAnswerCasesAreSeparatedFromRetrievalMetrics(t *testing.T) {
	groundTruth := []GroundTruthCase{
		{
			ID:             "answerable",
			AnswerSnippets: []string{"目标答案"},
			AnswerType:     "extractive",
		},
		{
			ID:         "unanswerable",
			Answer:     "无法确认",
			AnswerType: "no_answer",
		},
	}
	results := []CaseResult{
		{CaseID: "answerable", RetrievedChunks: []RetrievedChunkInfo{{Text: "包含目标答案的片段"}}},
		{CaseID: "unanswerable"},
	}

	metrics := Aggregate(results, groundTruth, 0.5)
	if metrics.TotalCases != 2 || metrics.AnswerableCases != 1 || metrics.NoAnswerCases != 1 {
		t.Fatalf("unexpected case counts: %#v", metrics)
	}
	if metrics.NoAnswerCorrectCases != 1 || metrics.NoAnswerAccuracy != 1 {
		t.Fatalf("expected one correctly handled no-answer case: %#v", metrics)
	}
	if metrics.HitRate != 1 || metrics.MRR != 1 || metrics.DirectEvidenceHitRate != 1 {
		t.Fatalf("no-answer case should not lower answerable retrieval metrics: %#v", metrics)
	}

	classification := ClassifyFailure(results[1], groundTruth[1], 0.5)
	if classification.Category != FailureCategoryNoAnswerConfirmed {
		t.Fatalf("expected confirmed no-answer category, got %#v", classification)
	}
}

func TestNoAnswerPolicyMissRemainsFailure(t *testing.T) {
	groundTruth := GroundTruthCase{
		ID:         "unanswerable",
		Answer:     "无法确认",
		AnswerType: "no_answer",
		SourceDocuments: []SourceDocument{{
			DocumentID: "doc-1",
		}},
	}
	result := CaseResult{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-1"}}}

	classification := ClassifyFailure(result, groundTruth, 0.5)
	if classification.Category != FailureCategoryNoAnswerPolicy {
		t.Fatalf("expected no-answer policy failure, got %#v", classification)
	}
	if IsNoAnswerCorrect(result, groundTruth, 0.5) {
		t.Fatal("a positive hit must not count as a correct no-answer result")
	}
}

func TestEnabledCasesKeepsLegacyAndApprovedCases(t *testing.T) {
	dataset := (&Dataset{Cases: []GroundTruthCase{
		{ID: "legacy"},
		{ID: "approved", ReviewStatus: "approved"},
		{ID: "disabled", Disabled: true},
		{ID: "rejected", ReviewStatus: "rejected"},
	}}).EnabledCases()

	assert.Equal(t, []string{"legacy", "approved"}, []string{dataset.Cases[0].ID, dataset.Cases[1].ID})
}

func TestEvidenceSpansDecideHitInsteadOfLenientSnippets(t *testing.T) {
	// The sibling chunk differs only by year, so the bigram snippet score passes
	// a lenient threshold even though it is the wrong evidence.
	gt := GroundTruthCase{
		AnswerSnippets: []string{"示例机构成立于1900年"},
		EvidenceSpans:  []EvidenceSpan{{DocumentID: "doc-a", CharStart: 100, CharEnd: 110}},
	}
	result := CaseResult{RetrievedChunks: []RetrievedChunkInfo{
		{DocumentID: "doc-a", CharStart: 0, CharEnd: 40, Text: "示例机构成立于1898年。"},
		{DocumentID: "doc-a", CharStart: 96, CharEnd: 103, Text: "前文"},
		{DocumentID: "doc-a", CharStart: 103, CharEnd: 140, Text: "示例机构成立于1900年。"},
	}}

	classification := ClassifyHit(result, gt, 0.4)
	if !classification.AnswerSnippetHit {
		t.Fatal("fixture must reproduce the lenient snippet hit on the wrong year")
	}
	if !classification.SpanEvaluated || !classification.Hit || classification.Rank != 3 || classification.SpanRank != 3 {
		t.Fatalf("expected the span hit at rank 3 to decide the primary hit, got %#v", classification)
	}
	if !classification.DirectEvidenceHit || !classification.DocumentHit || !classification.CompleteEvidence || classification.EvidenceRecall != 1 {
		t.Fatalf("expected complete span coverage from the chunk union, got %#v", classification)
	}

	result.RetrievedChunks = result.RetrievedChunks[:2]
	classification = ClassifyHit(result, gt, 0.4)
	if classification.Hit || classification.Rank != -1 || classification.DirectEvidenceHit || classification.CompleteEvidence {
		t.Fatalf("a 30%% overlap and a wrong-year snippet must not count as a hit, got %#v", classification)
	}
	assert.InDelta(t, 0.3, classification.EvidenceRecall, 0.0001)
	assert.Equal(t, FailureCategoryCitationMismatch, ClassifyFailure(result, gt, 0.4).Category)
}

func TestEvidenceSpansMeasureRecallAcrossDocumentsAndFlagUnlocatedChunks(t *testing.T) {
	gt := GroundTruthCase{EvidenceSpans: []EvidenceSpan{
		{DocumentID: "doc-a", CharStart: 0, CharEnd: 10},
		{DocumentID: "doc-b", CharStart: 50, CharEnd: 70},
	}}
	result := CaseResult{RetrievedChunks: []RetrievedChunkInfo{
		{DocumentID: "doc-other", CharStart: 0, CharEnd: 100},
		{DocumentID: "doc-a", CharStart: 0, CharEnd: 30},
		{DocumentID: "doc-b"},
	}}

	classification := ClassifyHit(result, gt, 0.5)
	if !classification.Hit || classification.Rank != 2 || classification.CompleteEvidence {
		t.Fatalf("expected a partial multi-span hit at rank 2, got %#v", classification)
	}
	assert.InDelta(t, 10.0/30.0, classification.EvidenceRecall, 0.0001)
	if classification.UnlocatedChunks != 1 {
		t.Fatalf("expected the offset-less chunk of a target document to be flagged, got %#v", classification)
	}

	missed := CaseResult{RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-b"}}}
	failure := ClassifyFailure(missed, gt, 0.5)
	if failure.Category != FailureCategoryDatasetIssue || !strings.Contains(failure.Reason, "字符偏移") {
		t.Fatalf("an unlocatable miss must not be reported as a retrieval miss, got %#v", failure)
	}
}

func TestAggregateDividesEvidenceRatesByAnnotatedCases(t *testing.T) {
	gts := []GroundTruthCase{
		{ID: "document-only", SourceDocuments: []SourceDocument{{DocumentID: "doc-1"}}},
		{ID: "snippet-only", AnswerSnippets: []string{"合成证据"}},
		{ID: "chunk-and-snippet", SourceDocuments: []SourceDocument{{DocumentID: "doc-3", ChunkID: "chunk-3"}}, AnswerSnippets: []string{"目标片段"}},
		{ID: "span", EvidenceSpans: []EvidenceSpan{{DocumentID: "doc-4", CharStart: 10, CharEnd: 20}}},
		{ID: "no-answer", AnswerType: "no_answer"},
	}
	results := []CaseResult{
		{CaseID: "document-only", RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-1"}}},
		{CaseID: "snippet-only", RetrievedChunks: []RetrievedChunkInfo{{Text: "包含合成证据"}}},
		{CaseID: "chunk-and-snippet", RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-3", ChunkID: "chunk-other", Text: "无关"}}},
		{CaseID: "span", RetrievedChunks: []RetrievedChunkInfo{{DocumentID: "doc-x"}, {DocumentID: "doc-4", CharStart: 12, CharEnd: 40}}},
		{CaseID: "no-answer"},
	}

	metrics := Aggregate(results, gts, 0.5)
	assert.Equal(t, 4, metrics.AnswerableCases)
	assert.InDelta(t, 3.0/4.0, metrics.HitRate, 0.0001)
	assert.InDelta(t, (1+1+0+0.5)/4.0, metrics.MRR, 0.0001)
	assert.Equal(t, 3, metrics.DocumentAnnotatedCases)
	assert.InDelta(t, 1, metrics.DocumentHitRate, 0.0001)
	assert.Equal(t, 1, metrics.ChunkAnnotatedCases)
	assert.InDelta(t, 0, metrics.ChunkHitRate, 0.0001)
	assert.Equal(t, 2, metrics.SnippetAnnotatedCases)
	assert.InDelta(t, 0.5, metrics.AnswerSnippetHitRate, 0.0001)
	assert.Equal(t, 3, metrics.DirectEvidenceAnnotatedCases)
	assert.InDelta(t, 2.0/3.0, metrics.DirectEvidenceHitRate, 0.0001)
	assert.Equal(t, 1, metrics.SpanAnnotatedCases)
	assert.InDelta(t, 1, metrics.SpanHitRate, 0.0001)
	assert.InDelta(t, 0.5, metrics.SpanMRR, 0.0001)
	assert.InDelta(t, 0.8, metrics.EvidenceRecall, 0.0001)
	assert.InDelta(t, 0, metrics.CompleteEvidenceRate, 0.0001)
	assert.Equal(t, 0, metrics.SpanUnlocatedChunks)
}
