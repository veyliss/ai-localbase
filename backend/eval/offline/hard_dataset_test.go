package offline

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ai-localbase/internal/model"
	"ai-localbase/internal/service"
	"ai-localbase/internal/util"
)

func TestHardGroundTruthDatasetIsCuratedAndEvidenceBacked(t *testing.T) {
	datasetPath := filepath.Join("..", "data", "ground_truth_hard_v1.json")
	dataset, err := LoadDataset(datasetPath)
	if err != nil {
		t.Fatalf("load hard ground truth dataset: %v", err)
	}
	if err := dataset.Validate(); err != nil {
		t.Fatalf("validate hard ground truth dataset: %v", err)
	}
	if len(dataset.Cases) < 46 {
		t.Fatalf("expected at least 46 hard cases, got %d", len(dataset.Cases))
	}

	categories := make(map[string]int)
	historyCases, noAnswerCases := 0, 0
	for _, item := range dataset.Cases {
		if item.ReviewStatus != "approved" {
			t.Errorf("case %s must be approved, got %q", item.ID, item.ReviewStatus)
		}
		if len(item.SourceDocuments) != 0 {
			t.Errorf("hard fixture case %s must not depend on historical source IDs", item.ID)
		}
		if len(item.History) > 0 {
			historyCases++
		}
		if IsNoAnswerCase(item) {
			noAnswerCases++
			categories["no_answer"]++
			continue
		}
		if len(item.AnswerSnippets) == 0 {
			t.Errorf("answerable case %s has no answer snippets", item.ID)
		}
		category := strings.SplitN(item.Notes, "；", 2)[0]
		categories[category]++
	}
	for category, want := range map[string]int{
		"long_cross_section":    8,
		"paraphrase":            8,
		"year_pair":             8,
		"multi_turn":            6,
		"distractor":            4,
		"no_answer":             4,
		"cross_chunk_same_doc":  4,
		"cross_chunk_cross_doc": 4,
	} {
		if categories[category] != want {
			t.Errorf("expected %d %s cases, got %d", want, category, categories[category])
		}
	}
	if historyCases != 6 || noAnswerCases != 4 {
		t.Fatalf("unexpected hard case coverage: history=%d no_answer=%d", historyCases, noAnswerCases)
	}

	manifestPath := filepath.Join("..", "fixtures", "hard-v1", "manifest.json")
	manifest, err := LoadFixtureManifest(manifestPath)
	if err != nil {
		t.Fatalf("load hard fixture manifest: %v", err)
	}
	if manifest.Version != "hard-v1" || len(manifest.Documents) < 3 || len(manifest.Cases) != len(dataset.Cases) {
		t.Fatalf("unexpected hard fixture manifest: version=%q documents=%d cases=%d", manifest.Version, len(manifest.Documents), len(manifest.Cases))
	}
	if err := manifest.ValidateDataset(manifestPath, dataset); err != nil {
		t.Fatalf("validate hard fixture against dataset: %v", err)
	}
	for _, document := range manifest.Documents {
		path, err := manifest.ResolveDocumentPath(manifestPath, document.DocumentKey)
		if err != nil {
			t.Fatalf("resolve hard fixture document %q: %v", document.DocumentKey, err)
		}
		checksum, err := FileSHA256(path)
		if err != nil || checksum != document.SHA256 {
			t.Fatalf("hard fixture checksum mismatch for %q: got %q want %q err=%v", document.DocumentKey, checksum, document.SHA256, err)
		}
	}

	spans, err := manifest.ResolveEvidenceSpans(manifestPath, dataset, func(path string) (string, error) {
		return util.ExtractDocumentTextWithContext(context.Background(), path)
	})
	if err != nil {
		t.Fatalf("resolve hard fixture evidence spans: %v", err)
	}
	texts := make(map[string]string)
	for _, document := range manifest.Documents {
		path, err := manifest.ResolveDocumentPath(manifestPath, document.DocumentKey)
		if err != nil {
			t.Fatalf("resolve document text path: %v", err)
		}
		text, err := util.ExtractDocumentTextWithContext(context.Background(), path)
		if err != nil {
			t.Fatalf("extract document text: %v", err)
		}
		texts[document.DocumentKey] = text
	}
	for _, item := range dataset.Cases {
		caseSpans := spans[item.ID]
		if IsNoAnswerCase(item) {
			if len(caseSpans) != 0 {
				t.Errorf("no-answer case %s must not have evidence spans", item.ID)
			}
			continue
		}
		if len(caseSpans) == 0 {
			t.Errorf("answerable case %s has no resolved evidence spans", item.ID)
			continue
		}
		var evidence strings.Builder
		for _, span := range caseSpans {
			runes := []rune(texts[span.DocumentKey])
			if span.CharStart < 0 || span.CharEnd <= span.CharStart || span.CharEnd > len(runes) {
				t.Errorf("case %s has an invalid span: %#v", item.ID, span)
				continue
			}
			evidence.WriteString(string(runes[span.CharStart:span.CharEnd]))
			evidence.WriteByte('\n')
		}
		for _, snippet := range item.AnswerSnippets {
			if !strings.Contains(evidence.String(), snippet) {
				t.Errorf("case %s snippet %q is not covered by resolved evidence", item.ID, snippet)
			}
		}
	}
	testHardCrossChunkEvidence(t, dataset.Cases, spans, texts)
}

func testHardCrossChunkEvidence(t *testing.T, cases []GroundTruthCase, spansByCase map[string][]FixtureSpan, texts map[string]string) {
	t.Helper()
	rag := service.NewRagService()
	var chunks []RetrievedChunkInfo
	for documentKey, text := range texts {
		document := model.Document{ID: documentKey, Name: documentKey + ".md"}
		for _, chunk := range rag.BuildDocumentChunks(document, text) {
			chunks = append(chunks, RetrievedChunkInfo{
				ChunkID:    chunk.ID,
				DocumentID: chunk.DocumentID,
				Text:       chunk.Text,
				CharStart:  chunk.CharStart,
				CharEnd:    chunk.CharEnd,
			})
		}
	}

	for _, item := range cases {
		category, _, _ := strings.Cut(item.Notes, "；")
		if category != "cross_chunk_same_doc" && category != "cross_chunk_cross_doc" {
			continue
		}
		t.Run(item.ID, func(t *testing.T) {
			spans := spansByCase[item.ID]
			if len(spans) < 2 || len(item.AnswerSnippets) < 2 {
				t.Fatalf("expected multiple evidence ranges and answer snippets, got %d and %d", len(spans), len(item.AnswerSnippets))
			}
			evidence := make([]EvidenceSpan, 0, len(spans))
			documents := make(map[string]struct{})
			for _, span := range spans {
				documents[span.DocumentKey] = struct{}{}
				gold := EvidenceSpan{DocumentID: span.DocumentKey, CharStart: span.CharStart, CharEnd: span.CharEnd}
				evidence = append(evidence, gold)
				if !slices.ContainsFunc(chunks, func(chunk RetrievedChunkInfo) bool {
					return chunk.DocumentID == gold.DocumentID && chunk.CharStart <= gold.CharStart && chunk.CharEnd >= gold.CharEnd
				}) {
					t.Errorf("no production chunk fully covers evidence %s [%d, %d)", span.DocumentKey, span.CharStart, span.CharEnd)
				}
			}
			if isCrossDocument := len(documents) > 1; isCrossDocument != (category == "cross_chunk_cross_doc") {
				t.Errorf("%s case uses %d evidence documents", category, len(documents))
			}
			if !evaluateEvidenceSpans(chunks, evidence).complete {
				t.Error("production chunks together do not cover all evidence")
			}
			for _, chunk := range chunks {
				if evaluateEvidenceSpans([]RetrievedChunkInfo{chunk}, evidence).complete {
					t.Errorf("chunk %s alone covers every evidence range", chunk.ChunkID)
				}
				chunkText := strings.Join(strings.Fields(chunk.Text), " ")
				if !slices.ContainsFunc(item.AnswerSnippets, func(snippet string) bool {
					return !strings.Contains(chunkText, strings.Join(strings.Fields(snippet), " "))
				}) {
					t.Errorf("chunk %s alone contains every required answer snippet", chunk.ChunkID)
				}
			}
		})
	}
}

func TestHardFixtureFilesContainNoLocalPathsOrCredentials(t *testing.T) {
	manifestPath := filepath.Join("..", "fixtures", "hard-v1", "manifest.json")
	manifest, err := LoadFixtureManifest(manifestPath)
	if err != nil {
		t.Fatalf("read hard fixture manifest: %v", err)
	}
	paths := []string{
		manifestPath,
		filepath.Join(filepath.Dir(manifestPath), "README.md"),
		filepath.Join("..", "data", "ground_truth_hard_v1.json"),
	}
	for _, document := range manifest.Documents {
		path, err := manifest.ResolveDocumentPath(manifestPath, document.DocumentKey)
		if err != nil {
			t.Fatalf("resolve hard fixture document: %v", err)
		}
		paths = append(paths, path)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read hard fixture file %s: %v", filepath.Base(path), err)
		}
		content := strings.ToLower(string(data))
		for _, forbidden := range []string{"/users/", "/home/", `c:\users\`, "file://", "http://", "https://", "api_key", "apikey", "bearer "} {
			if strings.Contains(content, forbidden) {
				t.Errorf("hard fixture file %s contains forbidden marker %q", filepath.Base(path), forbidden)
			}
		}
	}
}
