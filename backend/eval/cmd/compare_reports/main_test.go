package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ai-localbase/eval/offline"
	"ai-localbase/eval/report"
)

func TestRunFailOnRegressionRejectsIncomparableReports(t *testing.T) {
	for _, tc := range []struct {
		name      string
		baseline  string
		candidate string
		reason    string
	}{
		{"llm vs summary", `"generation_mode":"llm",`, `"generation_mode":"retrieval_summary",`, "生成模式不一致"},
		{"summary vs mock", `"generation_mode":"retrieval_summary",`, `"generation_mode":"mock",`, "生成模式不一致"},
		{"mock vs llm", `"generation_mode":"mock",`, `"generation_mode":"llm",`, "生成模式不一致"},
		{"legacy baseline", "", `"generation_mode":"llm",`, "baseline 报告缺少生成模式"},
		{"legacy candidate", `"generation_mode":"llm",`, "", "候选 报告缺少生成模式"},
		{"both legacy", "", "", "缺少生成模式"},
		{"unknown baseline", `"generation_mode":"future",`, `"generation_mode":"llm",`, "baseline 报告包含未知生成模式"},
		{"unknown candidate", `"generation_mode":"llm",`, `"generation_mode":"future",`, "候选 报告包含未知生成模式"},
		{"same unknown mode", `"generation_mode":"future",`, `"generation_mode":"future",`, "未知生成模式"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			baselinePath := filepath.Join(root, "baseline.json")
			candidatePath := filepath.Join(root, "candidate.json")
			outputPath := filepath.Join(root, "comparison.md")
			for path, mode := range map[string]string{baselinePath: tc.baseline, candidatePath: tc.candidate} {
				data := `{"run_id":"synthetic","evaluation_input_fingerprint":"eval-input-v1:synthetic",` + mode + `"metrics":{"total_cases":1,"hit_rate":1,"faithfulness_score":1},"cases":[]}`
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"-baseline", baselinePath, "-candidate", candidatePath, "-output", outputPath}
			for _, failOnRegression := range []bool{false, true} {
				var stdout, stderr bytes.Buffer
				runArgs := append([]string(nil), args...)
				if failOnRegression {
					runArgs = append(runArgs, "-fail-on-regression")
				}
				code := run(runArgs, &stdout, &stderr)
				wantCode := 0
				if failOnRegression {
					wantCode = 1
				}
				if code != wantCode || stderr.Len() != 0 {
					t.Fatalf("unexpected exit result: code=%d stderr=%s", code, &stderr)
				}
				markdown := stdout.String()
				if !strings.Contains(markdown, "## 无法比较") || !strings.Contains(markdown, tc.reason) || strings.Contains(markdown, "## 指标差异") || strings.Contains(markdown, "- 退步：0 条") || strings.Contains(markdown, "- 新命中：") {
					t.Fatalf("incomparable reports emitted a normal result: %s", markdown)
				}
				if !strings.Contains(markdown, "基线：`baseline.json`") || !strings.Contains(markdown, "候选：`candidate.json`") || strings.Contains(markdown, root) {
					t.Fatal("comparison must identify its inputs by filename only")
				}
				written, err := os.ReadFile(outputPath)
				if err != nil || string(written) != markdown {
					t.Fatalf("Markdown output mismatch: err=%v data=%s", err, written)
				}
			}
		})
	}
}

func TestRunFailOnRegressionPreservesSameModeComparisons(t *testing.T) {
	for _, mode := range []report.GenerationMode{report.GenerationModeMock, report.GenerationModeRetrievalSummary, report.GenerationModeLLM} {
		for _, change := range []string{"none", "ordinary miss", "faithfulness", "generation P95", "candidate runtime", "baseline runtime", "different inputs", "different fingerprint versions", "missing fingerprint"} {
			t.Run(string(mode)+"/"+change, func(t *testing.T) {
				baseline := &report.Report{
					RunID: "baseline", GenerationMode: mode, EvaluationInputFingerprint: "eval-input-v1:synthetic",
					Metrics: report.Metrics{TotalCases: 1, HitRate: 1, MRR: 1, DirectEvidenceHitRate: 1, FaithfulnessScore: 1, RetrievalLatencyP95Ms: 100, GenerationLatencyP95Ms: 100},
					Cases:   []report.CaseReport{{CaseID: "synthetic", Hit: true, DirectEvidenceHit: true}},
				}
				candidate := *baseline
				candidate.RunID = "candidate"
				candidate.Cases = append([]report.CaseReport(nil), baseline.Cases...)
				switch change {
				case "different fingerprint versions":
					candidate.EvaluationInputFingerprint = "eval-input-v2:synthetic"
				case "different inputs":
					candidate.EvaluationInputFingerprint = "eval-input-v1:other"
				case "missing fingerprint":
					candidate.EvaluationInputFingerprint = ""
				case "ordinary miss":
					candidate.Metrics.HitRate = 0
					candidate.Cases[0].Hit = false
					candidate.Cases[0].Error = "未命中"
					candidate.Cases[0].FailureCategory = offline.FailureCategoryRecallMiss
				case "faithfulness":
					candidate.Metrics.FaithfulnessScore = 0.9
				case "generation P95":
					candidate.Metrics.GenerationLatencyP95Ms = 101
				case "candidate runtime":
					candidate.Cases[0].Error = "generation failed: synthetic failure"
					candidate.Cases[0].FailureCategory = offline.FailureCategoryRuntimeError
				case "baseline runtime":
					baseline.Cases[0].FailureCategory = offline.FailureCategoryRuntimeError
				}
				root := t.TempDir()
				baselinePath := filepath.Join(root, "baseline.json")
				candidatePath := filepath.Join(root, "candidate.json")
				if err := baseline.WriteJSON(baselinePath); err != nil {
					t.Fatal(err)
				}
				if err := candidate.WriteJSON(candidatePath); err != nil {
					t.Fatal(err)
				}
				var stdout, stderr bytes.Buffer
				code := run([]string{"-baseline", baselinePath, "-candidate", candidatePath, "-fail-on-regression"}, &stdout, &stderr)
				wantCode := 1
				if change == "none" {
					wantCode = 0
				}
				if code != wantCode || stderr.Len() != 0 {
					t.Fatalf("unexpected comparison exit result: code=%d stderr=%s", code, &stderr)
				}
				markdown := stdout.String()
				if strings.Contains(change, "runtime") {
					if !strings.Contains(markdown, "## 无法比较") || !strings.Contains(markdown, "runtime_error") || strings.Contains(markdown, "## 指标差异") {
						t.Fatalf("runtime failure comparison emitted normal deltas: %s", markdown)
					}
					return
				}
				if change == "different inputs" || change == "different fingerprint versions" || change == "missing fingerprint" {
					if !strings.Contains(markdown, "## 无法比较") || strings.Contains(markdown, "## 指标差异") {
						t.Fatalf("different or unverified inputs emitted normal deltas: %s", markdown)
					}
					return
				}
				comparison := report.Compare(baseline, &candidate)
				if !comparison.Comparable || len(comparison.Metrics) != 8 {
					t.Fatalf("expected eight valid same-mode metrics: %#v", comparison)
				}
				for _, metric := range comparison.Metrics {
					if !strings.Contains(markdown, "| "+metric.Name+" |") {
						t.Fatalf("missing normal comparison metric %q: %s", metric.Name, markdown)
					}
				}
			})
		}
	}
}

func TestEmptyComparisonCannotPassRegressionGate(t *testing.T) {
	for _, comparison := range []report.ReportComparison{{}, {Comparable: true}} {
		if !hasRegression(comparison) || !strings.Contains(renderMarkdown(comparison, "baseline", "candidate"), "缺少有效的可比指标") {
			t.Fatalf("empty metrics must not imply a passed comparison: %#v", comparison)
		}
	}
}

func TestQualityGatesIgnoreCaseOrderAndRejectRealEvidenceLoss(t *testing.T) {
	var dataset offline.Dataset
	var results []offline.CaseResult
	for index, id := range []string{"a", "b", "c"} {
		dataset.Cases = append(dataset.Cases, offline.GroundTruthCase{
			ID: id, AnswerType: "extractive", Answer: "synthetic answer",
			EvidenceSpans: []offline.EvidenceSpan{
				{DocumentID: id, CharEnd: 1}, {DocumentID: id, CharStart: 1, CharEnd: 10},
			},
		})
		results = append(results, offline.CaseResult{
			CaseID: id, HitRank: 1, DirectEvidenceHit: true,
			RetrievedChunks: []offline.RetrievedChunkInfo{{DocumentID: id, CharEnd: index + 1}},
		})
	}
	makeReport := func() *report.Report {
		rpt := report.BuildReport("synthetic", "synthetic.json", results, &dataset, 0.5)
		rpt.GenerationMode = report.GenerationModeRetrievalSummary
		return rpt
	}
	baseline := makeReport()
	root := t.TempDir()
	baselinePath, candidatePath := filepath.Join(root, "baseline.json"), filepath.Join(root, "candidate.json")
	if err := baseline.WriteJSON(baselinePath); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(results)
	slices.Reverse(dataset.Cases)
	for _, loseEvidence := range []bool{false, true} {
		if loseEvidence {
			results[0].RetrievedChunks[0].CharEnd--
		}
		candidate := makeReport()
		if candidate.Cases[0].CaseID != "c" || candidate.EvaluationInputFingerprint != baseline.EvaluationInputFingerprint {
			t.Fatal("reports must retain presentation order and compare the same gold")
		}
		if (candidate.Metrics.EvidenceRecall == baseline.Metrics.EvidenceRecall) == loseEvidence {
			t.Fatalf("baseline recall %.18g, candidate %.18g, evidence lost=%v", baseline.Metrics.EvidenceRecall, candidate.Metrics.EvidenceRecall, loseEvidence)
		}
		if err := candidate.WriteJSON(candidatePath); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := run([]string{"-baseline", baselinePath, "-candidate", candidatePath, "-fail-on-regression"}, &stdout, &stderr)
		if (code == 0) == loseEvidence || stderr.Len() != 0 {
			t.Fatalf("comparison exit code=%d, evidence lost=%v, error=%s", code, loseEvidence, &stderr)
		}
		decision := report.RecommendStrategy(baseline, []report.StrategyCandidate{{Name: "candidate", Report: candidate}}, report.DefaultStrategyPolicy())
		if decision.Approved == loseEvidence {
			t.Fatalf("strategy approval=%v, evidence lost=%v: %v", decision.Approved, loseEvidence, decision)
		}
	}
}
