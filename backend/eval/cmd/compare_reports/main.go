package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"ai-localbase/eval/report"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("compare_reports", flag.ContinueOnError)
	flags.SetOutput(stderr)
	baselinePath := flags.String("baseline", "", "基线报告 JSON 路径")
	candidatePath := flags.String("candidate", "", "候选报告 JSON 路径")
	outputPath := flags.String("output", "", "可选的 Markdown 对比报告输出路径")
	failOnRegression := flags.Bool("fail-on-regression", false, "存在指标退步、用例退步或报告不可比时返回非零退出码")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	if strings.TrimSpace(*baselinePath) == "" || strings.TrimSpace(*candidatePath) == "" {
		fmt.Fprintln(stderr, "用法: go run ./eval/cmd/compare_reports -baseline <baseline.json> -candidate <candidate.json>")
		return 2
	}

	baseline, err := report.LoadJSON(*baselinePath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	candidate, err := report.LoadJSON(*candidatePath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	comparison := report.Compare(baseline, candidate)
	markdown := renderMarkdown(comparison, *baselinePath, *candidatePath)
	if strings.TrimSpace(*outputPath) != "" {
		if err := os.WriteFile(*outputPath, []byte(markdown), 0o644); err != nil {
			fmt.Fprintf(stderr, "写入对比报告失败: %v\n", err)
			return 1
		}
	}
	fmt.Fprint(stdout, markdown)

	if *failOnRegression && hasRegression(comparison) {
		return 1
	}
	return 0
}

func renderMarkdown(comparison report.ReportComparison, baselinePath, candidatePath string) string {
	var builder strings.Builder
	builder.WriteString("# RAG Baseline 对比\n\n")
	builder.WriteString(fmt.Sprintf("- 基线：`%s`（%s）\n", filepath.Base(baselinePath), comparison.BaselineRunID))
	builder.WriteString(fmt.Sprintf("- 候选：`%s`（%s）\n\n", filepath.Base(candidatePath), comparison.CandidateRunID))
	if !comparison.Comparable || len(comparison.Metrics) == 0 || len(comparison.Reasons) > 0 {
		builder.WriteString("## 无法比较\n\n")
		for _, reason := range comparison.Reasons {
			builder.WriteString(fmt.Sprintf("- %s\n", reason))
		}
		if len(comparison.Reasons) == 0 {
			builder.WriteString("- 缺少有效的可比指标，不能判定是否回归。\n")
		}
		builder.WriteString("\n未输出指标涨跌或用例变化结论，不能据此通过质量审批。\n")
		return builder.String()
	}
	builder.WriteString("## 指标差异\n\n")
	builder.WriteString("| 指标 | 基线 | 候选 | 差值 | 方向 |\n|---|---:|---:|---:|---|\n")
	for _, item := range comparison.Metrics {
		direction := "越低越好"
		if item.HigherWins {
			direction = "越高越好"
		}
		builder.WriteString(fmt.Sprintf("| %s | %.4f | %.4f | %+.4f | %s |\n", item.Name, item.Baseline, item.Candidate, item.Delta, direction))
	}

	builder.WriteString("\n## 用例变化\n\n")
	builder.WriteString(fmt.Sprintf("- 新命中：%d 条\n", len(comparison.NewHits)))
	builder.WriteString(fmt.Sprintf("- 退步：%d 条\n\n", len(comparison.Regressions)))
	if len(comparison.Regressions) > 0 {
		builder.WriteString("| 用例 ID | 分类 | 原因 |\n|---|---|---|\n")
		for _, item := range comparison.Regressions {
			builder.WriteString(fmt.Sprintf("| %s | %s | %s |\n", item.CaseID, item.Category, item.Reason))
		}
	}
	return builder.String()
}

func hasRegression(comparison report.ReportComparison) bool {
	if !comparison.Comparable || len(comparison.Metrics) == 0 || len(comparison.Reasons) > 0 {
		return true
	}
	if len(comparison.Regressions) > 0 {
		return true
	}
	for _, item := range comparison.Metrics {
		if item.HigherWins && item.Delta < 0 {
			return true
		}
		if !item.HigherWins && item.Delta > 0 {
			return true
		}
	}
	return false
}
