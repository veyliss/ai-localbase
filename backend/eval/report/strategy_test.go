package report

import (
	"strings"
	"testing"

	"ai-localbase/eval/offline"
)

func TestRecommendStrategyRejectsQualityRegression(t *testing.T) {
	baseline := &Report{
		RunID:          "baseline",
		GenerationMode: GenerationModeLLM, EvaluationInputFingerprint: "eval-input-v1:synthetic",
		Metrics: Metrics{
			TotalCases: 10, HitRate: 0.8, MRR: 0.7, FaithfulnessScore: 0.9,
			DirectEvidenceHitRate: 0.8, RetrievalLatencyP95Ms: 100,
		},
	}
	decision := RecommendStrategy(baseline, []StrategyCandidate{
		{Name: "hybrid", Report: &Report{RunID: "hybrid", GenerationMode: GenerationModeLLM, EvaluationInputFingerprint: "eval-input-v1:synthetic", Metrics: Metrics{
			TotalCases: 10, HitRate: 0.8, MRR: 0.72, FaithfulnessScore: 0.92,
			DirectEvidenceHitRate: 0.82, RetrievalLatencyP95Ms: 110,
		}}},
		{Name: "semantic", Report: &Report{RunID: "semantic", GenerationMode: GenerationModeLLM, EvaluationInputFingerprint: "eval-input-v1:synthetic", Metrics: Metrics{
			TotalCases: 10, HitRate: 0.7, MRR: 0.8, FaithfulnessScore: 0.95,
			DirectEvidenceHitRate: 0.8, RetrievalLatencyP95Ms: 110,
		}}},
	}, DefaultStrategyPolicy())

	if !decision.Approved || decision.RecommendedStrategy != "hybrid" {
		t.Fatalf("expected hybrid recommendation, got %#v", decision)
	}
	if len(decision.Evaluations) != 2 || decision.Evaluations[1].Approved {
		t.Fatalf("expected semantic quality regression, got %#v", decision.Evaluations)
	}
}

func TestRecommendStrategyFallsBackToBaselineWhenP95Regresses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		retrieval  float64
		generation float64
		approved   bool
	}{
		{"at 1.30 boundary", 130, 130, true},
		{"retrieval regression", 131, 100, false},
		{"generation regression", 100, 131, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseline := syntheticQualityReport("baseline", GenerationModeLLM)
			candidate := syntheticQualityReport("candidate", GenerationModeLLM)
			candidate.Metrics.RetrievalLatencyP95Ms = tc.retrieval
			candidate.Metrics.GenerationLatencyP95Ms = tc.generation
			decision := RecommendStrategy(baseline, []StrategyCandidate{{Name: "candidate", Report: candidate}}, DefaultStrategyPolicy())
			if decision.Approved != tc.approved {
				t.Fatalf("unexpected P95 decision: %#v", decision)
			}
			if !tc.approved && (decision.RecommendedStrategy != "baseline" || !strings.Contains(strings.Join(decision.Evaluations[0].Reasons, "；"), "P95")) {
				t.Fatalf("expected baseline fallback with P95 rejection, got %#v", decision)
			}
		})
	}
}

func TestRecommendStrategyRequiresSameKnownGenerationMode(t *testing.T) {
	modes := []GenerationMode{GenerationModeMock, GenerationModeRetrievalSummary, GenerationModeLLM}
	for _, baselineMode := range modes {
		for _, candidateMode := range modes {
			t.Run(string(baselineMode)+"/"+string(candidateMode), func(t *testing.T) {
				baseline := syntheticQualityReport("baseline", baselineMode)
				candidate := syntheticQualityReport("candidate", candidateMode)
				decision := RecommendStrategy(baseline, []StrategyCandidate{{Name: "candidate", Report: candidate}}, DefaultStrategyPolicy())
				if len(decision.Evaluations) != 1 || decision.Approved != (baselineMode == candidateMode) {
					t.Fatalf("unexpected generation-mode decision: %#v", decision)
				}
				if baselineMode != candidateMode {
					evaluation := decision.Evaluations[0]
					if evaluation.Approved || evaluation.Score != 0 || !strings.Contains(strings.Join(evaluation.Reasons, "；"), "生成模式不一致") {
						t.Fatalf("expected explicit mode rejection without a quality score: %#v", evaluation)
					}
				}
			})
		}
	}
}

func TestRecommendStrategyRejectsInvalidBaselineAndCandidate(t *testing.T) {
	for _, role := range []string{"baseline", "候选"} {
		for _, tc := range []struct {
			name   string
			change func(*Report) *Report
			reason string
		}{
			{"missing report", func(*Report) *Report { return nil }, "缺少"},
			{"missing mode", func(r *Report) *Report { r.GenerationMode = ""; return r }, "缺少生成模式"},
			{"unknown mode", func(r *Report) *Report { r.GenerationMode = "future"; return r }, "未知生成模式"},
			{"runtime error", func(r *Report) *Report {
				r.Cases[0].FailureCategory = offline.FailureCategoryRuntimeError
				r.Cases[0].Error = "generation failed: synthetic failure"
				return r
			}, "runtime_error"},
			{"runtime category without error text", func(r *Report) *Report {
				r.Cases[0].FailureCategory = offline.FailureCategoryRuntimeError
				return r
			}, "runtime_error"},
		} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				baseline := syntheticQualityReport("baseline", GenerationModeLLM)
				candidate := syntheticQualityReport("candidate", GenerationModeLLM)
				if role == "baseline" {
					baseline = tc.change(baseline)
				} else {
					candidate = tc.change(candidate)
				}
				decision := RecommendStrategy(baseline, []StrategyCandidate{{Name: "candidate", Report: candidate}}, DefaultStrategyPolicy())
				if decision.Approved {
					t.Fatalf("invalid %s supported approval: %#v", role, decision)
				}
				reasons := decision.Reasons
				if role == "baseline" {
					if decision.RecommendedStrategy != "" {
						t.Fatalf("invalid baseline must not be a safe fallback: %#v", decision)
					}
				} else {
					if len(decision.Evaluations) != 1 || decision.Evaluations[0].Approved || decision.Evaluations[0].Score != 0 {
						t.Fatalf("expected invalid candidate rejection: %#v", decision)
					}
					reasons = decision.Evaluations[0].Reasons
				}
				text := strings.Join(reasons, "；")
				if !strings.Contains(text, role) || !strings.Contains(text, tc.reason) {
					t.Fatalf("missing actionable rejection reason: %q", text)
				}
			})
		}
	}
}

func TestRecommendStrategyAllowsOrdinaryMissErrorCountIncrease(t *testing.T) {
	for _, category := range []string{"", offline.FailureCategoryRecallMiss} {
		t.Run("category="+category, func(t *testing.T) {
			baseline := syntheticQualityReport("baseline", GenerationModeLLM)
			candidate := syntheticQualityReport("candidate", GenerationModeLLM)
			for _, rpt := range []*Report{baseline, candidate} {
				rpt.Cases[2] = CaseReport{CaseID: "case-3", HitRank: -1, FailureCategory: category}
				rpt.Metrics.HitRate = 2.0 / 3
				rpt.Metrics.MRR = 2.0 / 3
				rpt.Metrics.DirectEvidenceHitRate = 2.0 / 3
				rpt.Metrics.FaithfulnessEvaluatedCases = 2
			}
			candidate.Cases[2].Error = "未命中"
			decision := RecommendStrategy(baseline, []StrategyCandidate{{Name: "candidate", Report: candidate}}, DefaultStrategyPolicy())
			if !decision.Approved || decision.RecommendedStrategy != "candidate" {
				t.Fatalf("ordinary miss error text must not act as a runtime gate: %#v", decision)
			}
		})
	}
}

func TestRecommendStrategyRejectsIncompleteEvidence(t *testing.T) {
	baseline := syntheticQualityReport("baseline", GenerationModeRetrievalSummary)
	baseline.Metrics.SpanAnnotatedCases = 3
	baseline.Metrics.SpanHitRate = 1
	baseline.Metrics.EvidenceRecall = 1
	baseline.Metrics.CompleteEvidenceRate = 1
	candidate := *baseline
	candidate.RunID = "candidate"
	check := func() StrategyDecision {
		return RecommendStrategy(baseline, []StrategyCandidate{{Name: "candidate", Report: &candidate}}, DefaultStrategyPolicy())
	}
	if decision := check(); !decision.Approved {
		t.Fatalf("unchanged evidence should pass: %#v", decision)
	}
	candidate.Metrics.EvidenceRecall = 0.5
	candidate.Metrics.CompleteEvidenceRate = 0
	decision := check()
	reasons := strings.Join(decision.Evaluations[0].Reasons, " ")
	if decision.Approved || !strings.Contains(reasons, "证据覆盖率") || !strings.Contains(reasons, "完整证据率") {
		t.Fatalf("partial evidence must reject an otherwise equal candidate: %#v", decision)
	}
}
