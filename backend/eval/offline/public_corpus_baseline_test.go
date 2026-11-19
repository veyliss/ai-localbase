package offline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"
)

// Deterministic lexical baseline over the checked-in public fixture corpus.
// It measures ranking and evidence coverage only; it is not production dense
// retrieval and never reaches the network.

// Floors sit just below the recorded public-corpus run (hit rate 1.0000, MRR
// 0.9024, direct evidence 1.0000 over 37 snippet-verifiable cases), so any
// drop means the public corpus stopped resolving its own annotated evidence
// and needs an explicit review instead of a silent pass.
const (
	publicBaselineMinHitRate        = 0.95
	publicBaselineMinMRR            = 0.85
	publicBaselineMinDirectEvidence = 0.95
	publicBaselineCorpusCases       = 37
	publicBaselineTopK              = 5
	publicBaselineEvidenceRuneLimit = 220
)

type publicBaselineChunk struct {
	ChunkID    string
	DocumentID string
	Text       string
}

func TestPublicCorpusDeterministicRetrievalBaseline(t *testing.T) {
	dataset, err := LoadDataset(filepath.Join("..", "data", "ground_truth_v1.small.json"))
	if err != nil {
		t.Fatalf("load public dataset: %v", err)
	}
	manifestPath := filepath.Join("..", "fixtures", "public-v1", "manifest.json")
	manifest, err := LoadFixtureManifest(manifestPath)
	if err != nil {
		t.Fatalf("load public fixture manifest: %v", err)
	}
	chunks, err := publicCorpusChunks(manifestPath, manifest)
	if err != nil {
		t.Fatalf("build public corpus chunks: %v", err)
	}
	if len(chunks) < 30 {
		t.Fatalf("expected the public corpus to expose many anchored sections, got %d", len(chunks))
	}

	// Cases annotated with runtime document and chunk IDs cannot be resolved
	// offline, so this baseline covers the snippet-verifiable public cases.
	scoped := &Dataset{Cases: make([]GroundTruthCase, 0, publicBaselineCorpusCases)}
	noAnswerCases := 0
	for _, item := range dataset.Cases {
		if len(item.SourceDocuments) == 0 {
			scoped.Cases = append(scoped.Cases, item)
			if IsNoAnswerCase(item) {
				noAnswerCases++
			}
		}
	}
	if len(scoped.Cases) != publicBaselineCorpusCases || noAnswerCases < 2 {
		t.Fatalf("public baseline scope changed: cases=%d no_answer=%d", len(scoped.Cases), noAnswerCases)
	}

	evaluator := NewEvaluator(
		newPublicCorpusRetriever(chunks),
		publicEvidenceSummary,
		EvaluatorConfig{HitThreshold: 0.5, MaxConcurrency: 1},
	)
	first, err := evaluator.Run(context.Background(), scoped)
	if err != nil {
		t.Fatalf("run deterministic baseline: %v", err)
	}
	second, err := evaluator.Run(context.Background(), scoped)
	if err != nil {
		t.Fatalf("repeat deterministic baseline: %v", err)
	}

	metrics := Aggregate(first, scoped.Cases, 0.5)
	t.Logf("public corpus deterministic baseline: cases=%d hit_rate=%.4f mrr=%.4f direct_evidence=%.4f faithfulness=%.4f evaluated=%d",
		metrics.TotalCases, metrics.HitRate, metrics.MRR, metrics.DirectEvidenceHitRate,
		metrics.FaithfulnessScore, metrics.FaithfulnessEvaluatedCases)

	if metrics.TotalCases != publicBaselineCorpusCases {
		t.Fatalf("baseline must score every in-scope case, got %d", metrics.TotalCases)
	}
	if metrics.HitRate < publicBaselineMinHitRate {
		t.Fatalf("hit rate %.4f below recorded floor %.4f", metrics.HitRate, publicBaselineMinHitRate)
	}
	if metrics.MRR < publicBaselineMinMRR {
		t.Fatalf("MRR %.4f below recorded floor %.4f", metrics.MRR, publicBaselineMinMRR)
	}
	if metrics.DirectEvidenceHitRate < publicBaselineMinDirectEvidence {
		t.Fatalf("direct evidence rate %.4f below recorded floor %.4f",
			metrics.DirectEvidenceHitRate, publicBaselineMinDirectEvidence)
	}

	misses := make([]string, 0)
	for _, result := range first {
		if result.FailureCategory == FailureCategoryRuntimeError {
			t.Fatalf("case %s reported a runtime error: %s", result.CaseID, result.Error)
		}
		if IsNoAnswerCase(result.GroundTruth) {
			if result.FailureCategory != FailureCategoryNoAnswerConfirmed {
				t.Fatalf("no-answer case %s must confirm abstention, got %q", result.CaseID, result.FailureCategory)
			}
			continue
		}
		if result.HitRank == -1 {
			misses = append(misses, result.CaseID)
			continue
		}
		if result.UnsupportedClaimCount > 0 {
			t.Fatalf("hit case %s produced %d unsupported claims", result.CaseID, result.UnsupportedClaimCount)
		}
		if len(result.RetrievedChunks) > publicBaselineTopK {
			t.Fatalf("case %s returned more than %d chunks", result.CaseID, publicBaselineTopK)
		}
	}
	if len(misses) > 0 {
		t.Logf("deterministic baseline misses: %s", strings.Join(misses, ", "))
	}

	if len(first) != len(second) {
		t.Fatalf("baseline is not reproducible across runs")
	}
	for index := range first {
		if first[index].CaseID != second[index].CaseID ||
			first[index].HitRank != second[index].HitRank ||
			first[index].LLMAnswer != second[index].LLMAnswer {
			t.Fatalf("case %s changed between identical runs", first[index].CaseID)
		}
		for chunk := range first[index].RetrievedChunks {
			if first[index].RetrievedChunks[chunk].ChunkID != second[index].RetrievedChunks[chunk].ChunkID {
				t.Fatalf("case %s retrieval order changed between identical runs", first[index].CaseID)
			}
		}
	}
}

func publicCorpusChunks(manifestPath string, manifest *FixtureManifest) ([]publicBaselineChunk, error) {
	chunks := make([]publicBaselineChunk, 0, 64)
	for _, document := range manifest.Documents {
		if !strings.EqualFold(strings.TrimSpace(document.Format), "markdown") {
			continue
		}
		path, err := manifest.ResolveDocumentPath(manifestPath, document.DocumentKey)
		if err != nil {
			return nil, err
		}
		sections, err := markdownAnchorSections(path)
		if err != nil {
			return nil, err
		}
		for anchor, body := range sections {
			chunks = append(chunks, publicBaselineChunk{
				ChunkID:    manifest.Version + "/" + document.DocumentKey + "/" + anchor,
				DocumentID: document.DocumentKey,
				Text:       body,
			})
		}
	}
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].ChunkID < chunks[j].ChunkID })
	if len(chunks) == 0 {
		return nil, fmt.Errorf("public fixture corpus exposes no anchored sections")
	}
	return chunks, nil
}

func markdownAnchorSections(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sections := make(map[string]string)
	currentAnchor := ""
	current := make([]string, 0, 8)
	flush := func() {
		if currentAnchor == "" {
			return
		}
		if body := strings.TrimSpace(strings.Join(current, "\n")); body != "" {
			sections[currentAnchor] = body
		}
	}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if anchor, heading := markdownAnchor(trimmed); heading {
			flush()
			currentAnchor = anchor
			current = current[:0]
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			flush()
			currentAnchor = ""
			current = current[:0]
			continue
		}
		if currentAnchor != "" && !strings.HasPrefix(trimmed, ">") {
			current = append(current, line)
		}
	}
	flush()
	return sections, nil
}

func markdownAnchor(line string) (string, bool) {
	if !strings.HasPrefix(line, "#") || !strings.HasSuffix(line, "}") {
		return "", false
	}
	start := strings.Index(line, "{#")
	if start < 0 {
		return "", false
	}
	return strings.TrimSuffix(line[start+2:], "}"), true
}

func newPublicCorpusRetriever(chunks []publicBaselineChunk) RetrievalFunc {
	return func(ctx context.Context, question string) ([]RetrievedChunkInfo, time.Duration, error) {
		startedAt := time.Now()
		type scoredChunk struct {
			chunk publicBaselineChunk
			score float64
		}
		scored := make([]scoredChunk, 0, len(chunks))
		for _, chunk := range chunks {
			score := publicCorpusQuestionScore(question, chunk.Text)
			if score <= 0 {
				continue
			}
			scored = append(scored, scoredChunk{chunk: chunk, score: score})
		}
		sort.SliceStable(scored, func(i, j int) bool {
			if scored[i].score != scored[j].score {
				return scored[i].score > scored[j].score
			}
			return scored[i].chunk.ChunkID < scored[j].chunk.ChunkID
		})
		selected := scored
		if len(selected) > publicBaselineTopK {
			selected = selected[:publicBaselineTopK]
		}
		items := make([]RetrievedChunkInfo, 0, len(selected))
		for _, item := range selected {
			items = append(items, RetrievedChunkInfo{
				KnowledgeBaseID: "public-corpus",
				DocumentID:      item.chunk.DocumentID,
				ChunkID:         item.chunk.ChunkID,
				Text:            item.chunk.Text,
				Score:           item.score,
			})
		}
		return items, time.Since(startedAt), nil
	}
}

func publicEvidenceSummary(ctx context.Context, question string, chunks []RetrievedChunkInfo) (string, time.Duration, error) {
	startedAt := time.Now()
	if len(chunks) == 0 || chunks[0].Score <= 0 {
		return "现有公开资料无法确认。", time.Since(startedAt), nil
	}
	answer := publicCorpusEvidenceText(chunks[0].Text)
	return answer, time.Since(startedAt), nil
}

func publicCorpusEvidenceText(text string) string {
	lines := make([]string, 0, 2)
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "|") {
			continue
		}
		lines = append(lines, trimmed)
		if len(lines) == 2 {
			break
		}
	}
	joined := strings.Join(lines, " ")
	runes := []rune(joined)
	if len(runes) > publicBaselineEvidenceRuneLimit {
		joined = string(runes[:publicBaselineEvidenceRuneLimit])
	}
	return joined
}

func publicCorpusQuestionScore(question, text string) float64 {
	questionTokens := publicCorpusTokens(question)
	if len(questionTokens) == 0 {
		return 0
	}
	textTokens := make(map[string]struct{})
	for _, token := range publicCorpusTokens(text) {
		textTokens[token] = struct{}{}
	}
	matched := 0
	for _, token := range questionTokens {
		if _, ok := textTokens[token]; ok {
			matched++
		}
	}
	return float64(matched) / float64(len(questionTokens))
}

func publicCorpusTokens(value string) []string {
	tokens := make([]string, 0, 16)
	runes := []rune(strings.ToLower(value))
	for index := 0; index < len(runes); {
		if unicode.IsLetter(runes[index]) || unicode.IsDigit(runes[index]) {
			end := index
			for end < len(runes) && (unicode.IsLetter(runes[end]) || unicode.IsDigit(runes[end])) {
				end++
			}
			if isASCIIWord(runes[index:end]) {
				tokens = append(tokens, string(runes[index:end]))
			} else {
				tokens = append(tokens, cjkBigrams(runes[index:end])...)
			}
			index = end
			continue
		}
		index++
	}
	return tokens
}

func isASCIIWord(runes []rune) bool {
	for _, r := range runes {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

func cjkBigrams(runes []rune) []string {
	if len(runes) == 1 {
		return []string{string(runes)}
	}
	out := make([]string, 0, len(runes))
	for index := 0; index+1 < len(runes); index++ {
		out = append(out, string(runes[index:index+2]))
	}
	return out
}
