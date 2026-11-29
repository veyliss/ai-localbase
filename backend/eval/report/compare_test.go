package report

import (
	"strings"
	"testing"

	"ai-localbase/eval/offline"
)

func TestCompareReportsFindsMetricAndCaseRegression(t *testing.T) {
	baseline := &Report{
		RunID:          "baseline",
		GenerationMode: GenerationModeLLM, EvaluationInputFingerprint: "eval-input-v1:synthetic",
		Metrics: Metrics{HitRate: 0.8, MRR: 0.7, DirectEvidenceHitRate: 0.75, RetrievalLatencyP95Ms: 100},
		Cases:   []CaseReport{{CaseID: "case-1", Hit: true, DirectEvidenceHit: true}},
	}
	candidate := &Report{
		RunID:          "candidate",
		GenerationMode: GenerationModeLLM, EvaluationInputFingerprint: "eval-input-v1:synthetic",
		Metrics: Metrics{HitRate: 0.7, MRR: 0.6, DirectEvidenceHitRate: 0.7, RetrievalLatencyP95Ms: 120},
		Cases:   []CaseReport{{CaseID: "case-1", Hit: false, DirectEvidenceHit: false, UnsupportedAnswer: true, Error: "未命中", FailureCategory: offline.FailureCategoryRecallMiss}},
	}

	comparison := Compare(baseline, candidate)
	if !comparison.Comparable || len(comparison.Reasons) != 0 || len(comparison.Metrics) != 8 {
		t.Fatalf("expected eight comparable metrics, got %#v", comparison)
	}
	if len(comparison.Regressions) != 1 || comparison.Regressions[0].CaseID != "case-1" {
		t.Fatalf("expected case regression, got %#v", comparison.Regressions)
	}
	if !comparison.Regressions[0].CandidateUnsupported {
		t.Fatalf("expected unsupported answer state in regression, got %#v", comparison.Regressions[0])
	}
	if comparison.Metrics[0].Delta >= 0 {
		t.Fatalf("expected hit rate regression, got %#v", comparison.Metrics[0])
	}
}

func TestCompareReportsRequiresSameKnownGenerationMode(t *testing.T) {
	modes := []GenerationMode{GenerationModeMock, GenerationModeRetrievalSummary, GenerationModeLLM, "", "future"}
	for _, baselineMode := range modes {
		for _, candidateMode := range modes {
			t.Run(string(baselineMode)+"/"+string(candidateMode), func(t *testing.T) {
				baseline := syntheticQualityReport("baseline", baselineMode)
				candidate := syntheticQualityReport("candidate", candidateMode)
				candidate.Cases[0].Hit = false
				candidate.Cases[1].DirectEvidenceHit = false
				baseline.Cases[2].Hit = false
				comparison := Compare(baseline, candidate)
				known := baselineMode == GenerationModeMock || baselineMode == GenerationModeRetrievalSummary || baselineMode == GenerationModeLLM
				if known && baselineMode == candidateMode {
					if !comparison.Comparable || len(comparison.Reasons) != 0 || len(comparison.Metrics) != 8 || len(comparison.Regressions) != 2 || len(comparison.NewHits) != 1 {
						t.Fatalf("same-mode comparison must preserve normal metrics and case changes: %#v", comparison)
					}
					return
				}
				if comparison.Comparable || len(comparison.Reasons) == 0 || len(comparison.Metrics) != 0 || len(comparison.Regressions) != 0 || len(comparison.NewHits) != 0 {
					t.Fatalf("invalid mode comparison must not emit normal conclusions: %#v", comparison)
				}
				if comparison.BaselineRunID != "baseline" || comparison.CandidateRunID != "candidate" {
					t.Fatalf("invalid comparison must retain run identifiers: %#v", comparison)
				}
				text := strings.Join(comparison.Reasons, "；")
				if !strings.Contains(text, "生成模式") {
					t.Fatalf("missing mode rejection reason: %q", text)
				}
			})
		}
	}
}

func TestCompareReportsRejectsRuntimeFailuresAndMissingReports(t *testing.T) {
	for _, role := range []string{"baseline", "候选"} {
		for _, missing := range []bool{false, true} {
			name := role + "/runtime_error"
			if missing {
				name = role + "/missing"
			}
			t.Run(name, func(t *testing.T) {
				baseline := syntheticQualityReport("baseline", GenerationModeLLM)
				candidate := syntheticQualityReport("candidate", GenerationModeLLM)
				invalid := candidate
				if role == "baseline" {
					invalid = baseline
				}
				invalid.Cases[0].FailureCategory = offline.FailureCategoryRuntimeError
				if missing {
					if role == "baseline" {
						baseline = nil
					} else {
						candidate = nil
					}
				}
				comparison := Compare(baseline, candidate)
				if comparison.Comparable || len(comparison.Metrics) != 0 || len(comparison.Regressions) != 0 || len(comparison.NewHits) != 0 {
					t.Fatalf("invalid report supported a normal comparison: %#v", comparison)
				}
				text := strings.Join(comparison.Reasons, "；")
				expected := "runtime_error"
				if missing {
					expected = "缺少"
				}
				if !strings.Contains(text, role) || !strings.Contains(text, expected) {
					t.Fatalf("missing invalid-report explanation: %q", text)
				}
			})
		}
	}
}
