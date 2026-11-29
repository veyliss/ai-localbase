package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ai-localbase/eval/offline"
	"ai-localbase/eval/report"
)

func TestRecommendStrategyCLIExplainsGatesWithoutApplyingStrategy(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		baselineMode  report.GenerationMode
		candidateMode report.GenerationMode
		runtimeRole   string
		approved      bool
		reason        string
	}{
		{"same mock", report.GenerationModeMock, report.GenerationModeMock, "", true, "通过质量"},
		{"same summary", report.GenerationModeRetrievalSummary, report.GenerationModeRetrievalSummary, "", true, "通过质量"},
		{"same llm", report.GenerationModeLLM, report.GenerationModeLLM, "", true, "通过质量"},
		{"llm vs summary", report.GenerationModeLLM, report.GenerationModeRetrievalSummary, "", false, "生成模式不一致"},
		{"summary vs mock", report.GenerationModeRetrievalSummary, report.GenerationModeMock, "", false, "生成模式不一致"},
		{"mock vs llm", report.GenerationModeMock, report.GenerationModeLLM, "", false, "生成模式不一致"},
		{"legacy baseline", "", report.GenerationModeLLM, "", false, "baseline 报告缺少生成模式"},
		{"legacy candidate", report.GenerationModeLLM, "", "", false, "候选 报告缺少生成模式"},
		{"same unknown", "future", "future", "", false, "未知生成模式"},
		{"unknown candidate", report.GenerationModeLLM, "future", "", false, "候选 报告包含未知生成模式"},
		{"failed baseline", report.GenerationModeLLM, report.GenerationModeLLM, "baseline", false, "baseline 报告存在"},
		{"failed candidate", report.GenerationModeLLM, report.GenerationModeLLM, "candidate", false, "候选 报告存在"},
		{"same count different inputs", report.GenerationModeLLM, report.GenerationModeLLM, "", false, "评测输入不一致"},
		{"different fingerprint versions", report.GenerationModeLLM, report.GenerationModeLLM, "", false, "评测输入不一致"},
		{"legacy inputs", report.GenerationModeLLM, report.GenerationModeLLM, "", false, "缺少评测输入指纹"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			baselinePath := filepath.Join(root, "baseline.json")
			candidatePath := filepath.Join(root, "candidate.json")
			outputPath := filepath.Join(root, "decision.md")
			before := make(map[string][]byte)
			for _, input := range []struct {
				path string
				name string
				mode report.GenerationMode
			}{{baselinePath, "baseline", tc.baselineMode}, {candidatePath, "candidate", tc.candidateMode}} {
				rpt := &report.Report{
					RunID: input.name, GenerationMode: input.mode, EvaluationInputFingerprint: "eval-input-v1:synthetic",
					Metrics: report.Metrics{TotalCases: 1, HitRate: 1, MRR: 1, DirectEvidenceHitRate: 1, FaithfulnessScore: 1, RetrievalLatencyP95Ms: 100, GenerationLatencyP95Ms: 100},
					Cases:   []report.CaseReport{{CaseID: "synthetic", Hit: true}},
				}
				if input.name == "candidate" && tc.name == "same count different inputs" {
					rpt.EvaluationInputFingerprint = "eval-input-v1:other"
				}
				if input.name == "candidate" && tc.name == "different fingerprint versions" {
					rpt.EvaluationInputFingerprint = "eval-input-v2:synthetic"
				}
				if input.name == "candidate" && tc.name == "legacy inputs" {
					rpt.EvaluationInputFingerprint = ""
				}
				if input.name == tc.runtimeRole {
					rpt.Cases[0].Error = "generation failed: synthetic failure"
					rpt.Cases[0].FailureCategory = offline.FailureCategoryRuntimeError
				}
				data, err := json.Marshal(rpt)
				if err != nil {
					t.Fatal(err)
				}
				if input.mode == "" {
					var legacy map[string]json.RawMessage
					if err := json.Unmarshal(data, &legacy); err != nil {
						t.Fatal(err)
					}
					delete(legacy, "generation_mode")
					data, err = json.Marshal(legacy)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(input.path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				before[input.path] = data
			}
			cmd := exec.Command(executable, "-test.run=^TestRecommendStrategyCLIProcess$", "--", "-baseline", baselinePath, "-candidate", "synthetic="+candidatePath, "-output", outputPath)
			cmd.Env = append(os.Environ(), "AI_LOCALBASE_RECOMMEND_CLI_TEST=1")
			cmd.Dir = root
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("recommendation CLI failed: %v\n%s", err, output)
			}
			markdown := string(output)
			approval := "- 是否通过：**false**"
			if tc.approved {
				approval = "- 是否通过：**true**"
			}
			if !strings.Contains(markdown, approval) || !strings.Contains(markdown, tc.reason) {
				t.Fatalf("CLI must explain approval or rejection: %s", markdown)
			}
			if !strings.Contains(markdown, "Baseline：`baseline.json`") || strings.Contains(markdown, root) {
				t.Fatal("decision must identify its baseline by filename only")
			}
			written, err := os.ReadFile(outputPath)
			if err != nil || !bytes.Equal(written, output) {
				t.Fatalf("decision output mismatch: err=%v data=%s", err, written)
			}
			for path, original := range before {
				current, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(current, original) {
					t.Fatalf("recommendation changed its input report: path=%s err=%v", path, err)
				}
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 3 {
				t.Fatalf("CLI must only produce the requested explanation file: entries=%v err=%v", entries, err)
			}
		})
	}
}

func TestRecommendStrategyCLIProcess(t *testing.T) {
	if os.Getenv("AI_LOCALBASE_RECOMMEND_CLI_TEST") != "1" {
		return
	}
	for index, arg := range os.Args {
		if arg == "--" {
			os.Args = append(os.Args[:1], os.Args[index+1:]...)
			flag.CommandLine = flag.NewFlagSet("recommend_strategy", flag.ExitOnError)
			main()
			os.Exit(0)
		}
	}
	t.Fatal("missing synthetic CLI arguments")
}
