package offline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFixtureManifestValidateDataset(t *testing.T) {
	root := t.TempDir()
	fixturePath := filepath.Join(root, "facts.md")
	fixtureText := "### 事实 {#fact}\n\n示例机构成立于1898年。\n"
	if err := os.WriteFile(fixturePath, []byte(fixtureText), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	manifestPath := filepath.Join(root, "manifest.json")
	manifest := FixtureManifest{
		Version:   "test-v1",
		Documents: []FixtureDocument{{DocumentKey: "facts", Path: "facts.md"}},
		Cases:     []FixtureCase{{ID: "case-1", DocumentKey: "facts", Section: "fact"}},
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	if err := os.WriteFile(manifestPath, encoded, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	loaded, err := LoadFixtureManifest(manifestPath)
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	dataset := &Dataset{Cases: []GroundTruthCase{{
		ID:             "case-1",
		Question:       "机构何时成立？",
		Answer:         "示例机构成立于1898年。",
		AnswerSnippets: []string{"1898年"},
		AnswerType:     "extractive",
		Difficulty:     "easy",
	}}}
	if err := loaded.ValidateDataset(manifestPath, dataset); err != nil {
		t.Fatalf("expected fixture dataset to validate: %v", err)
	}

	checksum, err := FileSHA256(fixturePath)
	if err != nil || len(checksum) != 64 {
		t.Fatalf("expected SHA-256 checksum, got %q err=%v", checksum, err)
	}
}

func TestFixtureManifestRejectsUnsafePath(t *testing.T) {
	manifest := &FixtureManifest{
		Version:   "test-v1",
		Documents: []FixtureDocument{{DocumentKey: "facts", Path: "../facts.md"}},
		Cases:     []FixtureCase{{ID: "case-1", DocumentKey: "facts", Section: "fact"}},
	}
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "safe relative path") {
		t.Fatalf("expected unsafe path validation error, got %v", err)
	}
}

func TestFixtureManifestRejectsMissingDatasetCase(t *testing.T) {
	manifest := &FixtureManifest{
		Version:   "test-v1",
		Documents: []FixtureDocument{{DocumentKey: "facts", Path: "facts.md"}},
		Cases:     []FixtureCase{{ID: "case-missing", DocumentKey: "facts", Section: "fact"}},
	}
	if err := manifest.ValidateDataset("manifest.json", &Dataset{Cases: []GroundTruthCase{}}); err == nil || !strings.Contains(err.Error(), "missing from dataset") {
		t.Fatalf("expected missing case validation error, got %v", err)
	}
}

func TestFixtureEvidenceValidatesQuotesAndNoSource(t *testing.T) {
	root := t.TempDir()
	fixtureText := "### 事实 {#fact}\n\n示例机构成立于1898年。\n\n### 其他 {#other}\n\n示例机构成立于1900年。\n"
	if err := os.WriteFile(filepath.Join(root, "facts.md"), []byte(fixtureText), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	manifest := &FixtureManifest{
		Version:   "test-v1",
		Documents: []FixtureDocument{{DocumentKey: "facts", Path: "facts.md", Format: "markdown"}},
		Cases: []FixtureCase{{
			ID: "case-1", DocumentKey: "facts", Section: "fact",
			Evidence: []FixtureEvidence{{Quote: "示例机构成立于1898年。"}},
		}},
	}
	dataset := &Dataset{Cases: []GroundTruthCase{{
		ID: "case-1", Question: "机构何时成立？", Answer: "示例机构成立于1898年。", AnswerSnippets: []string{"1898年"}, AnswerType: "extractive", Difficulty: "easy",
	}}}
	if err := manifest.ValidateDataset(filepath.Join(root, "manifest.json"), dataset); err != nil {
		t.Fatalf("expected declared evidence to validate: %v", err)
	}

	manifest.Cases[0].Evidence[0].Quote = "示例机构成立于1900年。"
	if err := manifest.ValidateDataset(filepath.Join(root, "manifest.json"), dataset); err == nil || !strings.Contains(err.Error(), "quote is not present in section") {
		t.Fatalf("expected a quote outside the declared section to fail, got %v", err)
	}

	manifest.Cases[0].Section = "no-source"
	manifest.Cases[0].Evidence[0].Quote = "示例机构成立于1898年。"
	if err := manifest.ValidateDataset(filepath.Join(root, "manifest.json"), dataset); err == nil || !strings.Contains(err.Error(), "no-source") {
		t.Fatalf("expected no-source evidence to fail, got %v", err)
	}
}

func TestResolveEvidenceSpansUsesExtractedTextRuneOffsets(t *testing.T) {
	root := t.TempDir()
	fixtureText := "### 事实 {#fact}\n\n前缀🙂示例机构成立于1898年。\n"
	if err := os.WriteFile(filepath.Join(root, "facts.md"), []byte(fixtureText), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	manifest := &FixtureManifest{
		Version:   "test-v1",
		Documents: []FixtureDocument{{DocumentKey: "facts", Path: "facts.md", Format: "markdown"}},
		Cases:     []FixtureCase{{ID: "case-1", DocumentKey: "facts", Section: "fact"}},
	}
	dataset := &Dataset{Cases: []GroundTruthCase{{
		ID: "case-1", Question: "机构何时成立？", Answer: "示例机构成立于1898年。", AnswerSnippets: []string{"1898年"}, AnswerType: "extractive", Difficulty: "easy",
	}}}
	spans, err := manifest.ResolveEvidenceSpans(filepath.Join(root, "manifest.json"), dataset, func(path string) (string, error) {
		data, err := os.ReadFile(path)
		return string(data), err
	})
	if err != nil {
		t.Fatalf("resolve evidence spans: %v", err)
	}
	got := spans["case-1"]
	if len(got) != 1 || got[0].DocumentKey != "facts" {
		t.Fatalf("unexpected resolved spans: %#v", got)
	}
	start := strings.Index(fixtureText, "示例机构成立于1898年。")
	wantStart := utf8.RuneCountInString(fixtureText[:start])
	wantEnd := wantStart + utf8.RuneCountInString("示例机构成立于1898年。")
	if got[0].CharStart != wantStart || got[0].CharEnd != wantEnd {
		t.Fatalf("expected rune span [%d,%d), got %#v", wantStart, wantEnd, got[0])
	}
	if string([]rune(fixtureText)[wantStart:wantEnd]) != "示例机构成立于1898年。" {
		t.Fatal("resolved span does not address the quoted text")
	}
}
