package offline

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEvaluatorUsesConfiguredConcurrencyAndPreservesOrder(t *testing.T) {
	cases := make([]GroundTruthCase, 8)
	for i := range cases {
		cases[i] = GroundTruthCase{
			ID:             fmt.Sprintf("case-%d", i),
			Question:       fmt.Sprintf("问题-%d", i),
			Answer:         fmt.Sprintf("证据-%d", i),
			AnswerSnippets: []string{fmt.Sprintf("证据-%d", i)},
			AnswerType:     "extractive",
			Difficulty:     "easy",
		}
	}

	var active int32
	var maxActive int32
	arrived := make(chan struct{}, len(cases))
	release := make(chan struct{})
	go func() {
		<-arrived
		<-arrived
		close(release)
	}()
	retrieval := func(ctx context.Context, query Query) ([]RetrievedChunkInfo, time.Duration, error) {
		current := atomic.AddInt32(&active, 1)
		for {
			previous := atomic.LoadInt32(&maxActive)
			if current <= previous || atomic.CompareAndSwapInt32(&maxActive, previous, current) {
				break
			}
		}
		defer atomic.AddInt32(&active, -1)
		startedAt := time.Now()
		arrived <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-release:
		case <-time.After(5 * time.Second):
			return nil, 0, fmt.Errorf("concurrency barrier timed out: retrievals never overlapped")
		}
		return []RetrievedChunkInfo{{Text: "证据-" + query.Question[len("问题-"):]}}, time.Since(startedAt), nil
	}
	generation := func(ctx context.Context, _ Query, chunks []RetrievedChunkInfo) (string, time.Duration, error) {
		return chunks[0].Text, time.Millisecond, nil
	}

	evaluator := NewEvaluator(retrieval, generation, EvaluatorConfig{HitThreshold: 0.5, MaxConcurrency: 3})
	results, err := evaluator.Run(context.Background(), &Dataset{Cases: cases})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if maxActive < 2 || maxActive > 3 {
		t.Fatalf("expected 2-3 concurrent retrievals, got %d", maxActive)
	}
	if len(results) != len(cases) {
		t.Fatalf("expected %d results, got %d", len(cases), len(results))
	}
	for i, result := range results {
		if result.CaseID != cases[i].ID {
			t.Fatalf("results lost input order at %d: got %q", i, result.CaseID)
		}
		if result.Error != "" {
			t.Fatalf("case %s failed: %s", result.CaseID, result.Error)
		}
	}
}

func TestEvaluatorTreatsExpectedNoAnswerAsCorrect(t *testing.T) {
	answer := "无法确认，现有资料没有提供该信息。"
	retrieval := func(ctx context.Context, _ Query) ([]RetrievedChunkInfo, time.Duration, error) {
		return nil, time.Millisecond, nil
	}
	generation := func(ctx context.Context, _ Query, chunks []RetrievedChunkInfo) (string, time.Duration, error) {
		return answer, time.Millisecond, nil
	}

	evaluator := NewEvaluator(retrieval, generation, EvaluatorConfig{})
	results, err := evaluator.Run(context.Background(), &Dataset{Cases: []GroundTruthCase{{
		ID:         "unanswerable",
		Question:   "资料是否提供了该指标？",
		Answer:     answer,
		AnswerType: "no_answer",
		Difficulty: "medium",
	}}})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected one result, got %d", len(results))
	}
	if results[0].Error != "" {
		t.Fatalf("expected no runtime or miss error for a correct no-answer case, got %q", results[0].Error)
	}
	if results[0].FailureCategory != FailureCategoryNoAnswerConfirmed {
		t.Fatalf("expected confirmed no-answer category, got %q", results[0].FailureCategory)
	}
}

func TestEvaluatorPreservesRetrievalMetricsOnGenerationFailure(t *testing.T) {
	gt := GroundTruthCase{
		ID:             "synthetic-hit",
		Question:       "本地合成问题",
		Answer:         "目标证据",
		AnswerSnippets: []string{"目标证据"},
		SourceDocuments: []SourceDocument{{
			KnowledgeBaseID: "synthetic-kb",
			DocumentID:      "synthetic-doc",
			ChunkID:         "synthetic-chunk",
		}},
	}
	chunks := []RetrievedChunkInfo{
		{KnowledgeBaseID: "other-kb", DocumentID: "other-doc", ChunkID: "other-chunk", Text: "无关内容"},
		{KnowledgeBaseID: "synthetic-kb", DocumentID: "synthetic-doc", ChunkID: "synthetic-chunk", Text: "目标证据"},
	}
	retrieval := func(context.Context, Query) ([]RetrievedChunkInfo, time.Duration, error) {
		return chunks, 7 * time.Millisecond, nil
	}
	generationError := fmt.Errorf("模型调用失败")
	generation := func(context.Context, Query, []RetrievedChunkInfo) (string, time.Duration, error) {
		return "不应被评估的降级摘要", 11 * time.Millisecond, generationError
	}
	evaluator := NewEvaluator(retrieval, generation, EvaluatorConfig{})
	result, err := evaluator.EvaluateCase(context.Background(), gt)
	if err == nil || !strings.Contains(err.Error(), "generation failed") {
		t.Fatalf("expected a generation error, got %v", err)
	}
	if result.HitRank != 2 || result.ReciprocalRank != 0.5 || !result.DocumentHit || !result.ChunkHit || !result.AnswerSnippetHit || !result.DirectEvidenceHit {
		t.Fatalf("generation failure erased retrieval hit information: %#v", result)
	}
	if len(result.RetrievedChunks) != 2 || result.RetrievalLatency != 7*time.Millisecond || result.GenerationLatency != 11*time.Millisecond {
		t.Fatalf("generation failure erased chunks or latencies: %#v", result)
	}
	if result.LLMAnswer != "" || result.FaithfulnessEvaluated || result.AnswerClaimCount != 0 {
		t.Fatalf("failed generation must not be evaluated as an answer: %#v", result)
	}

	dataset := &Dataset{Cases: []GroundTruthCase{gt}}
	failedResults, err := evaluator.Run(context.Background(), dataset)
	if err != nil {
		t.Fatalf("case generation failures must be reported, not abort the run: %v", err)
	}
	if len(failedResults) != 1 || failedResults[0].Error == "" || failedResults[0].FailureCategory != FailureCategoryRuntimeError {
		t.Fatalf("expected a recorded runtime failure, got %#v", failedResults)
	}
	failedMetrics := Aggregate(failedResults, dataset.Cases, 0.5)

	generation = func(context.Context, Query, []RetrievedChunkInfo) (string, time.Duration, error) {
		return "目标证据", 11 * time.Millisecond, nil
	}
	successfulResults, err := NewEvaluator(retrieval, generation, EvaluatorConfig{}).Run(context.Background(), dataset)
	if err != nil {
		t.Fatalf("run successful generation: %v", err)
	}
	successfulMetrics := Aggregate(successfulResults, dataset.Cases, 0.5)
	if failedMetrics.HitRate != 1 || failedMetrics.DocumentHitRate != 1 || failedMetrics.ChunkHitRate != 1 || failedMetrics.AnswerSnippetHitRate != 1 || failedMetrics.DirectEvidenceHitRate != 1 || failedMetrics.MRR != 0.5 {
		t.Fatalf("generation failure polluted retrieval metrics: %#v", failedMetrics)
	}
	if failedMetrics.HitRate != successfulMetrics.HitRate || failedMetrics.DocumentHitRate != successfulMetrics.DocumentHitRate || failedMetrics.ChunkHitRate != successfulMetrics.ChunkHitRate || failedMetrics.AnswerSnippetHitRate != successfulMetrics.AnswerSnippetHitRate || failedMetrics.DirectEvidenceHitRate != successfulMetrics.DirectEvidenceHitRate || failedMetrics.MRR != successfulMetrics.MRR {
		t.Fatalf("retrieval metrics changed with generation status: failed=%#v successful=%#v", failedMetrics, successfulMetrics)
	}
	if failedMetrics.FaithfulnessEvaluatedCases != 0 || successfulMetrics.FaithfulnessEvaluatedCases != 1 {
		t.Fatalf("failed generation was counted as an evaluated answer: failed=%#v successful=%#v", failedMetrics, successfulMetrics)
	}
}

func TestEvaluatorDoesNotTreatGenerationFailureAsCorrectNoAnswer(t *testing.T) {
	gt := GroundTruthCase{ID: "synthetic-no-answer", Question: "资料没有答案", AnswerType: "no_answer"}
	retrieval := func(context.Context, Query) ([]RetrievedChunkInfo, time.Duration, error) {
		return nil, time.Millisecond, nil
	}
	generation := func(context.Context, Query, []RetrievedChunkInfo) (string, time.Duration, error) {
		return "无法确认", time.Millisecond, fmt.Errorf("模型调用失败")
	}
	results, err := NewEvaluator(retrieval, generation, EvaluatorConfig{}).Run(context.Background(), &Dataset{Cases: []GroundTruthCase{gt}})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if results[0].FailureCategory != FailureCategoryRuntimeError || IsNoAnswerCorrect(results[0], gt, 0.5) {
		t.Fatalf("generation failure was mistaken for a correct abstention: %#v", results[0])
	}
	metrics := Aggregate(results, []GroundTruthCase{gt}, 0.5)
	if metrics.NoAnswerCorrectCases != 0 || metrics.NoAnswerAccuracy != 0 || metrics.FaithfulnessEvaluatedCases != 0 {
		t.Fatalf("generation failure polluted answer metrics: %#v", metrics)
	}
}

func TestEvaluatorPassesHistoryToRetrievalAndGeneration(t *testing.T) {
	history := []ConversationTurn{
		{Role: "user", Content: "介绍一下合成机构。"},
		{Role: "assistant", Content: "合成机构成立于2012年。"},
	}
	gt := GroundTruthCase{
		ID: "follow-up", Question: "它的负责人是谁？", Answer: "合成负责人", AnswerSnippets: []string{"合成负责人"},
		AnswerType: "extractive", Difficulty: "hard", History: history,
	}
	var retrievalQuery, generationQuery Query
	retrieval := func(_ context.Context, query Query) ([]RetrievedChunkInfo, time.Duration, error) {
		retrievalQuery = query
		return []RetrievedChunkInfo{{Text: "合成负责人"}}, time.Millisecond, nil
	}
	generation := func(_ context.Context, query Query, _ []RetrievedChunkInfo) (string, time.Duration, error) {
		generationQuery = query
		return "合成负责人", time.Millisecond, nil
	}
	result, err := NewEvaluator(retrieval, generation, EvaluatorConfig{}).EvaluateCase(context.Background(), gt)
	if err != nil {
		t.Fatalf("evaluate follow-up case: %v", err)
	}
	for name, query := range map[string]Query{"retrieval": retrievalQuery, "generation": generationQuery} {
		if query.CaseID != gt.ID || query.Question != gt.Question || len(query.History) != len(history) {
			t.Fatalf("%s lost query identity or history: %#v", name, query)
		}
		for index := range history {
			if query.History[index] != history[index] {
				t.Fatalf("%s changed history turn %d: %#v", name, index, query.History[index])
			}
		}
	}
	if result.HitRank <= 0 || result.LLMAnswer != "合成负责人" {
		t.Fatalf("follow-up evaluation did not complete: %#v", result)
	}
}
