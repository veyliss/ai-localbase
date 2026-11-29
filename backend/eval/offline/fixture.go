package offline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// FixtureManifest describes the stable document and section names used by a
// local evaluation fixture. Document IDs are intentionally absent because an
// upload creates new IDs in every knowledge base.
type FixtureManifest struct {
	Version     string            `json:"version"`
	GeneratedAt string            `json:"generated_at,omitempty"`
	Documents   []FixtureDocument `json:"documents"`
	Cases       []FixtureCase     `json:"cases"`
}

type FixtureDocument struct {
	DocumentKey string   `json:"document_key"`
	Path        string   `json:"path"`
	Format      string   `json:"format,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
	SourceURLs  []string `json:"source_urls,omitempty"`
}

type FixtureCase struct {
	ID          string            `json:"id"`
	DocumentKey string            `json:"document_key"`
	Section     string            `json:"section"`
	Evidence    []FixtureEvidence `json:"evidence,omitempty"`
}

// FixtureEvidence identifies a verbatim quote inside a fixture section. Empty
// DocumentKey and Section inherit the containing case's values.
type FixtureEvidence struct {
	DocumentKey string `json:"document_key,omitempty"`
	Section     string `json:"section,omitempty"`
	Quote       string `json:"quote"`
}

// LoadFixtureManifest loads and validates a manifest without modifying it.
func LoadFixtureManifest(path string) (*FixtureManifest, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("fixture manifest path is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read fixture manifest %s: %w", path, err)
	}

	var manifest FixtureManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("decode fixture manifest %s: %w", path, err)
	}
	if err := manifest.Validate(); err != nil {
		return nil, fmt.Errorf("validate fixture manifest %s: %w", path, err)
	}
	return &manifest, nil
}

func (m *FixtureManifest) Validate() error {
	if m == nil {
		return fmt.Errorf("fixture manifest is nil")
	}
	if strings.TrimSpace(m.Version) == "" {
		return fmt.Errorf("version is required")
	}
	if len(m.Documents) == 0 {
		return fmt.Errorf("at least one document is required")
	}

	documents := make(map[string]struct{}, len(m.Documents))
	for index, document := range m.Documents {
		key := strings.TrimSpace(document.DocumentKey)
		if key == "" {
			return fmt.Errorf("documents[%d].document_key is required", index)
		}
		if _, exists := documents[key]; exists {
			return fmt.Errorf("duplicate document_key %q", key)
		}
		documents[key] = struct{}{}

		path := strings.TrimSpace(document.Path)
		if path == "" || filepath.IsAbs(path) || filepath.Clean(path) == "." || strings.HasPrefix(filepath.ToSlash(filepath.Clean(path)), "../") || filepath.ToSlash(filepath.Clean(path)) == ".." {
			return fmt.Errorf("documents[%d].path must be a safe relative path", index)
		}
		if checksum := strings.TrimSpace(document.SHA256); checksum != "" {
			if len(checksum) != sha256.Size*2 {
				return fmt.Errorf("documents[%d].sha256 must be a SHA-256 hex digest", index)
			}
			if _, err := hex.DecodeString(checksum); err != nil {
				return fmt.Errorf("documents[%d].sha256 must be a SHA-256 hex digest: %w", index, err)
			}
		}
		for sourceIndex, sourceURL := range document.SourceURLs {
			if !strings.HasPrefix(strings.TrimSpace(sourceURL), "https://") {
				return fmt.Errorf("documents[%d].source_urls[%d] must use HTTPS", index, sourceIndex)
			}
		}
	}

	cases := make(map[string]struct{}, len(m.Cases))
	for index, fixtureCase := range m.Cases {
		id := strings.TrimSpace(fixtureCase.ID)
		if id == "" {
			return fmt.Errorf("cases[%d].id is required", index)
		}
		if _, exists := cases[id]; exists {
			return fmt.Errorf("duplicate case id %q", id)
		}
		cases[id] = struct{}{}
		if _, exists := documents[strings.TrimSpace(fixtureCase.DocumentKey)]; !exists {
			return fmt.Errorf("cases[%d] references unknown document_key %q", index, fixtureCase.DocumentKey)
		}
		if strings.TrimSpace(fixtureCase.Section) == "" {
			return fmt.Errorf("cases[%d].section is required", index)
		}
		for evidenceIndex, evidence := range fixtureCase.Evidence {
			if strings.TrimSpace(evidence.Quote) == "" {
				return fmt.Errorf("cases[%d].evidence[%d].quote is required", index, evidenceIndex)
			}
			documentKey := strings.TrimSpace(evidence.DocumentKey)
			if documentKey == "" {
				documentKey = strings.TrimSpace(fixtureCase.DocumentKey)
			}
			if _, exists := documents[documentKey]; !exists {
				return fmt.Errorf("cases[%d].evidence[%d] references unknown document_key %q", index, evidenceIndex, documentKey)
			}
			section := strings.TrimSpace(evidence.Section)
			if section == "" {
				section = strings.TrimSpace(fixtureCase.Section)
			}
			if section == "no-source" {
				return fmt.Errorf("cases[%d].evidence[%d] must not reference no-source", index, evidenceIndex)
			}
		}
	}
	return nil
}

// ResolveDocumentPath returns a manifest document path relative to the
// manifest itself. It rejects path traversal so a manifest cannot make an
// evaluation read an unrelated local file.
func (m *FixtureManifest) ResolveDocumentPath(manifestPath, documentKey string) (string, error) {
	if m == nil {
		return "", fmt.Errorf("fixture manifest is nil")
	}
	for _, document := range m.Documents {
		if strings.TrimSpace(document.DocumentKey) != strings.TrimSpace(documentKey) {
			continue
		}
		path := strings.TrimSpace(document.Path)
		clean := filepath.Clean(filepath.FromSlash(path))
		if path == "" || filepath.IsAbs(path) || clean == ".." || strings.HasPrefix(filepath.ToSlash(clean), "../") {
			return "", fmt.Errorf("fixture document %q has an unsafe path", documentKey)
		}
		base := "."
		if strings.TrimSpace(manifestPath) != "" {
			base = filepath.Dir(manifestPath)
		}
		return filepath.Join(base, clean), nil
	}
	return "", fmt.Errorf("fixture document %q not found", documentKey)
}

// ValidateDataset checks that every case described by the fixture manifest is
// present in the dataset and that its answer still belongs to the fixture
// section. The dataset may contain additional non-fixture cases.
func (m *FixtureManifest) ValidateDataset(manifestPath string, dataset *Dataset) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if dataset == nil {
		return fmt.Errorf("dataset is nil")
	}

	casesByID := make(map[string]GroundTruthCase, len(dataset.Cases))
	for _, item := range dataset.Cases {
		casesByID[item.ID] = item
	}
	contents := make(map[string]string, len(m.Documents))
	for _, fixtureCase := range m.Cases {
		item, ok := casesByID[fixtureCase.ID]
		if !ok {
			return fmt.Errorf("fixture case %s is missing from dataset", fixtureCase.ID)
		}
		isNoAnswer := isNoAnswerCase(item)
		if fixtureCase.Section == "no-source" {
			if !isNoAnswer {
				return fmt.Errorf("fixture case %s uses no-source but is not no_answer", fixtureCase.ID)
			}
			if len(fixtureCase.Evidence) > 0 {
				return fmt.Errorf("fixture case %s uses no-source and must not declare evidence", fixtureCase.ID)
			}
			continue
		}
		if isNoAnswer {
			return fmt.Errorf("no_answer fixture case %s must not reference a source section", fixtureCase.ID)
		}

		readContent := func(documentKey string) (string, error) {
			if content, ok := contents[documentKey]; ok {
				return content, nil
			}
			fixturePath, err := m.ResolveDocumentPath(manifestPath, documentKey)
			if err != nil {
				return "", err
			}
			data, err := os.ReadFile(fixturePath)
			if err != nil {
				return "", fmt.Errorf("read fixture document %q: %w", documentKey, err)
			}
			content := string(data)
			contents[documentKey] = content
			return content, nil
		}

		documentKey := strings.TrimSpace(fixtureCase.DocumentKey)
		content, err := readContent(documentKey)
		if err != nil {
			return err
		}
		if !strings.Contains(content, "{#"+strings.TrimSpace(fixtureCase.Section)+"}") {
			return fmt.Errorf("fixture case %s references missing section %q", fixtureCase.ID, fixtureCase.Section)
		}
		if len(fixtureCase.Evidence) > 0 {
			var quotes strings.Builder
			for evidenceIndex, evidence := range fixtureEvidence(fixtureCase) {
				evidenceContent, err := readContent(evidence.DocumentKey)
				if err != nil {
					return err
				}
				start, end, err := fixtureSectionRange(evidenceContent, evidence.Section)
				if err != nil {
					return fmt.Errorf("fixture case %s evidence[%d]: %w", fixtureCase.ID, evidenceIndex, err)
				}
				if !strings.Contains(evidenceContent[start:end], evidence.Quote) {
					return fmt.Errorf("fixture case %s evidence[%d] quote is not present in section %q", fixtureCase.ID, evidenceIndex, evidence.Section)
				}
				quotes.WriteString(evidence.Quote)
				quotes.WriteByte('\n')
			}
			for _, snippet := range item.AnswerSnippets {
				if !strings.Contains(quotes.String(), snippet) {
					return fmt.Errorf("fixture case %s answer snippet %q is not covered by declared evidence", fixtureCase.ID, snippet)
				}
			}
			continue
		}
		if !strings.Contains(content, item.Answer) {
			return fmt.Errorf("fixture case %s answer is not present in fixture document", fixtureCase.ID)
		}
		for _, snippet := range item.AnswerSnippets {
			if !strings.Contains(content, snippet) {
				return fmt.Errorf("fixture case %s answer snippet %q is not present in fixture document", fixtureCase.ID, snippet)
			}
		}
	}
	return nil
}

// FixtureSpan is a gold evidence range in a fixture document's extracted text.
// DocumentKey is stable across uploads; callers map it to the runtime document ID.
type FixtureSpan struct {
	DocumentKey string
	CharStart   int
	CharEnd     int
}

func fixtureEvidence(fixtureCase FixtureCase) []FixtureEvidence {
	evidence := make([]FixtureEvidence, len(fixtureCase.Evidence))
	for index, item := range fixtureCase.Evidence {
		evidence[index] = item
		if strings.TrimSpace(evidence[index].DocumentKey) == "" {
			evidence[index].DocumentKey = fixtureCase.DocumentKey
		}
		if strings.TrimSpace(evidence[index].Section) == "" {
			evidence[index].Section = fixtureCase.Section
		}
	}
	return evidence
}

// fixtureSectionRange returns byte offsets so callers can slice raw text. The
// span resolver converts them to rune offsets for the indexing coordinate system.
func fixtureSectionRange(content, section string) (int, int, error) {
	anchor := "{#" + strings.TrimSpace(section) + "}"
	start, offset := -1, 0
	for _, line := range strings.SplitAfter(content, "\n") {
		if start < 0 && strings.Contains(line, anchor) {
			start = offset
		} else if start >= 0 && strings.HasPrefix(line, "#") {
			return start, offset, nil
		}
		offset += len(line)
	}
	if start < 0 {
		return 0, 0, fmt.Errorf("missing section %q", section)
	}
	return start, offset, nil
}

func locateFixtureQuote(content, quote string) (int, int, bool) {
	if start := strings.Index(content, quote); start >= 0 {
		return start, start + len(quote), true
	}
	fields := strings.Fields(quote)
	if len(fields) < 2 {
		return 0, 0, false
	}
	pattern := regexp.MustCompile(strings.Join([]string{regexp.QuoteMeta(fields[0]), regexp.QuoteMeta(fields[1])}, `\s+`))
	for index := 2; index < len(fields); index++ {
		pattern = regexp.MustCompile(pattern.String() + `\s+` + regexp.QuoteMeta(fields[index]))
	}
	match := pattern.FindStringIndex(content)
	if match == nil {
		return 0, 0, false
	}
	return match[0], match[1], true
}

func fixtureDocumentIsMarkdown(document FixtureDocument) bool {
	format := strings.ToLower(strings.TrimSpace(document.Format))
	if format != "" {
		return format == "markdown" || format == "md"
	}
	extension := strings.ToLower(filepath.Ext(document.Path))
	return extension == ".md" || extension == ".markdown"
}

// ResolveEvidenceSpans resolves manifest quotes against extracted document text.
// Explicit quotes are used when present; otherwise the answer, or its snippets,
// supplies the gold range inside the case section. Non-markdown documents are
// skipped because their structured rows use a different evidence model.
func (m *FixtureManifest) ResolveEvidenceSpans(manifestPath string, dataset *Dataset, extract func(path string) (string, error)) (map[string][]FixtureSpan, error) {
	if m == nil {
		return nil, fmt.Errorf("fixture manifest is nil")
	}
	if dataset == nil {
		return nil, fmt.Errorf("dataset is nil")
	}
	if extract == nil {
		return nil, fmt.Errorf("text extractor is required")
	}
	if err := m.ValidateDataset(manifestPath, dataset); err != nil {
		return nil, err
	}

	documents := make(map[string]FixtureDocument, len(m.Documents))
	for _, document := range m.Documents {
		documents[document.DocumentKey] = document
	}
	casesByID := make(map[string]GroundTruthCase, len(dataset.Cases))
	for _, item := range dataset.Cases {
		casesByID[item.ID] = item
	}
	extracted := make(map[string]string)
	loadText := func(documentKey string) (string, error) {
		if text, ok := extracted[documentKey]; ok {
			return text, nil
		}
		_, ok := documents[documentKey]
		if !ok {
			return "", fmt.Errorf("unknown document_key %q", documentKey)
		}
		path, err := m.ResolveDocumentPath(manifestPath, documentKey)
		if err != nil {
			return "", err
		}
		text, err := extract(path)
		if err != nil {
			return "", fmt.Errorf("extract fixture document %q: %w", documentKey, err)
		}
		extracted[documentKey] = text
		return text, nil
	}

	resolved := make(map[string][]FixtureSpan)
	for _, fixtureCase := range m.Cases {
		gtCase, ok := casesByID[fixtureCase.ID]
		if !ok || fixtureCase.Section == "no-source" || isNoAnswerCase(gtCase) {
			continue
		}
		evidence := fixtureCase.Evidence
		if len(evidence) == 0 {
			document := documents[fixtureCase.DocumentKey]
			if !fixtureDocumentIsMarkdown(document) {
				continue
			}
			text, err := loadText(fixtureCase.DocumentKey)
			if err != nil {
				return nil, fmt.Errorf("fixture case %s: %w", fixtureCase.ID, err)
			}
			start, end, err := fixtureSectionRange(text, fixtureCase.Section)
			if err != nil {
				return nil, fmt.Errorf("fixture case %s: %w", fixtureCase.ID, err)
			}
			section := text[start:end]
			if _, _, found := locateFixtureQuote(section, gtCase.Answer); found {
				evidence = []FixtureEvidence{{DocumentKey: fixtureCase.DocumentKey, Section: fixtureCase.Section, Quote: gtCase.Answer}}
			} else {
				for _, snippet := range gtCase.AnswerSnippets {
					if _, _, found := locateFixtureQuote(section, snippet); found {
						evidence = append(evidence, FixtureEvidence{DocumentKey: fixtureCase.DocumentKey, Section: fixtureCase.Section, Quote: snippet})
					}
				}
				if len(evidence) == 0 {
					return nil, fmt.Errorf("fixture case %s answer and snippets are not located in section %q", fixtureCase.ID, fixtureCase.Section)
				}
			}
		}

		for _, item := range fixtureEvidence(FixtureCase{DocumentKey: fixtureCase.DocumentKey, Section: fixtureCase.Section, Evidence: evidence}) {
			document, ok := documents[item.DocumentKey]
			if !ok {
				return nil, fmt.Errorf("fixture case %s references unknown document_key %q", fixtureCase.ID, item.DocumentKey)
			}
			if !fixtureDocumentIsMarkdown(document) {
				continue
			}
			text, err := loadText(item.DocumentKey)
			if err != nil {
				return nil, fmt.Errorf("fixture case %s: %w", fixtureCase.ID, err)
			}
			start, end, err := fixtureSectionRange(text, item.Section)
			if err != nil {
				return nil, fmt.Errorf("fixture case %s: %w", fixtureCase.ID, err)
			}
			quoteStart, quoteEnd, found := locateFixtureQuote(text[start:end], item.Quote)
			if !found {
				return nil, fmt.Errorf("fixture case %s quote is not located in section %q", fixtureCase.ID, item.Section)
			}
			absoluteStart, absoluteEnd := start+quoteStart, start+quoteEnd
			resolved[fixtureCase.ID] = append(resolved[fixtureCase.ID], FixtureSpan{
				DocumentKey: item.DocumentKey,
				CharStart:   utf8.RuneCountInString(text[:absoluteStart]),
				CharEnd:     utf8.RuneCountInString(text[:absoluteEnd]),
			})
		}
	}
	return resolved, nil
}

// FileSHA256 returns the SHA-256 digest of a local fixture or document.
func FileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
