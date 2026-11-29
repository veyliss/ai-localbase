package offline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ai-localbase/internal/util"
)

func TestPublicGroundTruthDatasetIsCuratedAndRunnable(t *testing.T) {
	path := filepath.Join("..", "data", "ground_truth_v1.small.json")
	dataset, err := LoadDataset(path)
	if err != nil {
		t.Fatalf("load public ground truth dataset: %v", err)
	}
	if err := dataset.Validate(); err != nil {
		t.Fatalf("validate public ground truth dataset: %v", err)
	}
	if len(dataset.Cases) < 50 {
		t.Fatalf("expected the public regression corpus to cover at least 50 cases, got %d", len(dataset.Cases))
	}

	answerTypes := make(map[string]bool)
	noAnswerCount := 0
	for _, item := range dataset.Cases {
		isNoAnswer := strings.EqualFold(strings.TrimSpace(item.AnswerType), "no_answer")
		answerTypes[strings.ToLower(strings.TrimSpace(item.AnswerType))] = true
		if isNoAnswer {
			noAnswerCount++
		}
		if item.ReviewStatus != "approved" {
			t.Errorf("case %s must be explicitly approved, got %q", item.ID, item.ReviewStatus)
		}
		if !isNoAnswer && len(item.SourceDocuments) == 0 && len(item.AnswerSnippets) == 0 {
			t.Errorf("case %s has neither source_documents nor answer_snippets", item.ID)
		}
		for _, snippet := range item.AnswerSnippets {
			if !strings.Contains(normalizeEvalText(item.Answer), normalizeEvalText(snippet)) {
				t.Errorf("case %s answer does not contain answer snippet %q", item.ID, snippet)
			}
		}
	}
	for _, answerType := range []string{"extractive", "abstractive", "yesno", "numeric", "no_answer"} {
		if !answerTypes[answerType] {
			t.Errorf("public regression corpus must cover answer type %q", answerType)
		}
	}
	if noAnswerCount < 2 {
		t.Errorf("public regression corpus must include at least 2 no_answer cases, got %d", noAnswerCount)
	}
}

func TestPublicFixtureManifestMatchesGroundTruth(t *testing.T) {
	dataset, err := LoadDataset(filepath.Join("..", "data", "ground_truth_v1.small.json"))
	if err != nil {
		t.Fatalf("load public ground truth dataset: %v", err)
	}

	manifestPath := filepath.Join("..", "fixtures", "public-v1", "manifest.json")
	manifest, err := LoadFixtureManifest(manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			t.Skipf("public fixture is not checked in; skipping local fixture validation: %s", manifestPath)
		}
		t.Fatalf("read public fixture manifest: %v", err)
	}
	if manifest.Version != "public-v1" {
		t.Fatalf("expected public-v1 fixture manifest, got %q", manifest.Version)
	}
	if len(manifest.Documents) < 2 {
		t.Fatalf("expected public fixture manifest to cover multiple documents, got %d", len(manifest.Documents))
	}

	for _, document := range manifest.Documents {
		fixturePath, resolveErr := manifest.ResolveDocumentPath(manifestPath, document.DocumentKey)
		if resolveErr != nil {
			t.Fatalf("resolve public fixture document %q: %v", document.DocumentKey, resolveErr)
		}
		if _, readErr := os.ReadFile(fixturePath); readErr != nil {
			t.Fatalf("read public fixture document %q: %v", document.DocumentKey, readErr)
		}
		if strings.TrimSpace(document.SHA256) != "" {
			actual, checksumErr := FileSHA256(fixturePath)
			if checksumErr != nil {
				t.Fatalf("checksum public fixture document %q: %v", document.DocumentKey, checksumErr)
			}
			if !strings.EqualFold(strings.TrimSpace(document.SHA256), actual) {
				t.Fatalf("public fixture document %q checksum mismatch: manifest=%s actual=%s", document.DocumentKey, document.SHA256, actual)
			}
		}
	}
	if len(manifest.Cases) != len(dataset.Cases) {
		t.Fatalf("public fixture manifest must cover all dataset cases: manifest=%d dataset=%d", len(manifest.Cases), len(dataset.Cases))
	}
	if err := manifest.ValidateDataset(manifestPath, dataset); err != nil {
		t.Fatalf("validate public fixture manifest against dataset: %v", err)
	}

	manifestCaseIDs := make(map[string]struct{}, len(manifest.Cases))
	for _, fixtureCase := range manifest.Cases {
		manifestCaseIDs[fixtureCase.ID] = struct{}{}
	}
	for _, item := range dataset.Cases {
		if _, ok := manifestCaseIDs[item.ID]; !ok {
			t.Errorf("public fixture manifest is missing dataset case %s", item.ID)
		}
	}
}

func TestPublicFixtureEvidenceSpansResolveFromExtractedText(t *testing.T) {
	dataset, err := LoadDataset(filepath.Join("..", "data", "ground_truth_v1.small.json"))
	if err != nil {
		t.Fatalf("load public ground truth dataset: %v", err)
	}
	manifestPath := filepath.Join("..", "fixtures", "public-v1", "manifest.json")
	manifest, err := LoadFixtureManifest(manifestPath)
	if err != nil {
		t.Fatalf("load public fixture manifest: %v", err)
	}
	spans, err := manifest.ResolveEvidenceSpans(manifestPath, dataset, func(path string) (string, error) {
		return util.ExtractDocumentTextWithContext(context.Background(), path)
	})
	if err != nil {
		t.Fatalf("resolve public fixture evidence spans: %v", err)
	}
	markdownDocuments := make(map[string]bool)
	for _, document := range manifest.Documents {
		if fixtureDocumentIsMarkdown(document) {
			markdownDocuments[document.DocumentKey] = true
		}
	}
	for _, fixtureCase := range manifest.Cases {
		if fixtureCase.Section == "no-source" || !markdownDocuments[fixtureCase.DocumentKey] {
			continue
		}
		if len(spans[fixtureCase.ID]) == 0 {
			t.Errorf("markdown fixture case %s did not resolve an evidence span", fixtureCase.ID)
		}
	}
}

func TestDatasetValidateRejectsDuplicateAndMalformedCases(t *testing.T) {
	dataset := &Dataset{Cases: []GroundTruthCase{
		{ID: "same", Question: "问题一", Answer: "答案", AnswerType: "extractive", Difficulty: "easy"},
		{ID: "same", Question: "问题二", Answer: "答案", AnswerType: "extractive", Difficulty: "easy"},
	}}
	if err := dataset.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate ID") {
		t.Fatalf("expected duplicate ID validation error, got %v", err)
	}

	dataset = &Dataset{Cases: []GroundTruthCase{{
		ID:             "malformed",
		Question:       "问题",
		Answer:         "答案",
		AnswerType:     "extractive",
		Difficulty:     "easy",
		AnswerSnippets: []string{""},
	}}}
	if err := dataset.Validate(); err == nil || !strings.Contains(err.Error(), "answer_snippets[0]") {
		t.Fatalf("expected empty snippet validation error, got %v", err)
	}
}

func TestDatasetValidateKeysFollowUpQuestionsByHistory(t *testing.T) {
	followUp := func(id, subject string) GroundTruthCase {
		return GroundTruthCase{
			ID: id, Question: "它是哪一年成立的？", Answer: "合成答案", AnswerType: "extractive", Difficulty: "hard",
			History: []ConversationTurn{{Role: "user", Content: subject + "是什么？"}, {Role: "assistant", Content: subject + "是合成机构。"}},
		}
	}
	dataset := &Dataset{Cases: []GroundTruthCase{followUp("follow-a", "合成机构甲"), followUp("follow-b", "合成机构乙")}}
	if err := dataset.Validate(); err != nil {
		t.Fatalf("the same follow-up question under different histories must be allowed: %v", err)
	}
	dataset.Cases[1] = followUp("follow-b", "合成机构甲")
	if err := dataset.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate question") {
		t.Fatalf("expected duplicate question under the same history, got %v", err)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*GroundTruthCase)
		want   string
	}{
		{"unknown role", func(c *GroundTruthCase) { c.History[0].Role = "system" }, "history[0].role"},
		{"empty turn", func(c *GroundTruthCase) { c.History[1].Content = " " }, "history[1].content"},
		{"span without document", func(c *GroundTruthCase) { c.EvidenceSpans = []EvidenceSpan{{CharStart: 0, CharEnd: 4}} }, "evidence_spans[0].document_id"},
		{"empty span", func(c *GroundTruthCase) {
			c.EvidenceSpans = []EvidenceSpan{{DocumentID: "synthetic-doc", CharStart: 4, CharEnd: 4}}
		}, "evidence_spans[0] must satisfy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := followUp("malformed", "合成机构丙")
			tc.mutate(&item)
			if err := (&Dataset{Cases: []GroundTruthCase{item}}).Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q validation error, got %v", tc.want, err)
			}
		})
	}
}
