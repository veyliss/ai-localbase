package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ai-localbase/eval/offline"
	"ai-localbase/eval/report"
	"ai-localbase/internal/model"
	"ai-localbase/internal/service"
)

func TestResolveEvalFixtureManifestPathAutoDiscoversFixtures(t *testing.T) {
	root := t.TempDir()
	datasetPath := filepath.Join(root, "eval", "data", "ground_truth_v1.small.json")
	manifestPath := filepath.Join(root, "eval", "fixtures", "public-v1", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(datasetPath), 0o700); err != nil {
		t.Fatalf("create dataset directory: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o700); err != nil {
		t.Fatalf("create fixture directory: %v", err)
	}
	if err := os.WriteFile(manifestPath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	resolved, err := resolveEvalFixtureManifestPath("auto", datasetPath)
	if err != nil {
		t.Fatalf("resolve manifest: %v", err)
	}
	if resolved != manifestPath {
		t.Fatalf("expected %s, got %s", manifestPath, resolved)
	}
	resolved, err = resolveEvalFixtureManifestPath("none", datasetPath)
	if err != nil || resolved != "" {
		t.Fatalf("expected fixture discovery to be disabled, got path=%q err=%v", resolved, err)
	}

	hardDatasetPath := filepath.Join(root, "eval", "data", "ground_truth_hard_v1.json")
	hardManifestPath := filepath.Join(root, "eval", "fixtures", "hard-v1", "manifest.json")
	if resolved, err := resolveEvalFixtureManifestPath("auto", hardDatasetPath); err == nil || resolved != "" {
		t.Fatalf("expected missing hard fixture to fail discovery, got path=%q err=%v", resolved, err)
	}
	if err := os.MkdirAll(filepath.Dir(hardManifestPath), 0o700); err != nil {
		t.Fatalf("create hard fixture directory: %v", err)
	}
	if err := os.WriteFile(hardManifestPath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write hard manifest: %v", err)
	}
	resolved, err = resolveEvalFixtureManifestPath("auto", hardDatasetPath)
	if err != nil || resolved != hardManifestPath {
		t.Fatalf("expected hard fixture discovery, got path=%q err=%v", resolved, err)
	}
}

func TestReuploadedFixtureUsesStableScoringIdentity(t *testing.T) {
	_, path, manifest, ds, checksum := writeEvalFixture(t)
	manifest.Documents[0].SHA256 = checksum
	ds.Cases = append(ds.Cases, offline.GroundTruthCase{
		ID: "ordinary", SourceDocuments: []offline.SourceDocument{{DocumentID: "ordinary-doc"}},
	})
	preflight := func(upload string) string {
		t.Helper()
		docID := "doc-" + upload
		kbID := "kb-" + upload
		ds.Cases[0].SourceDocuments = []offline.SourceDocument{{KnowledgeBaseID: kbID, DocumentID: docID, ChunkID: "chunk-" + upload}}
		ds.Cases[0].EvidenceSpans = []offline.EvidenceSpan{{DocumentID: docID, CharStart: 16, CharEnd: 29}}
		server := newFixtureScrollServer(t, fmt.Sprintf(
			`{"result":{"points":[{"id":"point","payload":{"document_id":%q,"chunk_id":%q,"text":"示例机构成立于1898年。","chunk_index":0,"char_start":0,"char_end":29}}]}}`,
			docID, "chunk-"+upload))
		serviceConfig := model.ServerConfig{QdrantURL: server.URL, QdrantCollectionPrefix: "kb_", QdrantVectorSize: 4}
		kbs := map[string]model.KnowledgeBase{kbID: {ID: kbID, Documents: []model.Document{{
			ID: docID, Name: "facts.md", Checksum: checksum, Status: "indexed", IndexVersion: 1, ChunkCount: 1,
		}}}}
		check := inspectEvalFixtureIndex(t.Context(), path, manifest, ds, kbs, kbID, service.NewQdrantService(serviceConfig))
		if len(check.Issues) != 0 {
			t.Fatalf("unexpected fixture mismatch: %v", check.Issues)
		}
		stable := check.FingerprintDataset.Cases[0]
		if stable.SourceDocuments[0].DocumentID != "facts" || stable.EvidenceSpans[0].DocumentID != "facts" ||
			ds.Cases[0].SourceDocuments[0].DocumentID != docID || ds.Cases[0].EvidenceSpans[0].DocumentID != docID {
			t.Fatal("expected separate upload-specific and stable gold documents")
		}
		return report.EvaluationInputFingerprint(check.FingerprintDataset, manifest, 0.5)
	}
	first := preflight("first")
	if second := preflight("second"); first == "" || second != first {
		t.Fatal("the same fixture and annotations must compare across uploads")
	}
	ds.Cases[1].SourceDocuments[0].DocumentID = "changed-ordinary-doc"
	if changed := preflight("second"); changed == first {
		t.Fatal("non-fixture source IDs must retain their scoring identity")
	}
}

func TestInspectEvalFixtureIndexAcceptsMatchingIndexedDocument(t *testing.T) {
	_, manifestPath, manifest, dataset, expectedChecksum := writeEvalFixture(t)
	manifest.Cases = append(manifest.Cases, offline.FixtureCase{
		ID: "case-disabled", DocumentKey: "facts", Section: "no-source",
	})
	dataset.Cases = append(dataset.Cases, offline.GroundTruthCase{
		ID: "case-disabled", AnswerType: "no_answer", Disabled: true,
	})
	if err := manifest.ValidateDataset(manifestPath, dataset); err != nil {
		t.Fatalf("full fixture should validate: %v", err)
	}
	dataset = dataset.EnabledCases()

	qdrantServer := newFixtureScrollServer(t, `{"result":{"points":[{"id":"point-1","payload":{"document_id":"doc-1","chunk_id":"doc-1-chunk-0","text":"示例机构成立于1898年。","chunk_index":0,"char_start":0,"char_end":29}}],"next_page_offset":null}}`)
	qdrant := service.NewQdrantService(model.ServerConfig{
		QdrantURL:              qdrantServer.URL,
		QdrantCollectionPrefix: "kb_",
		QdrantVectorSize:       4,
	})

	check := inspectEvalFixtureIndex(
		t.Context(),
		manifestPath,
		manifest,
		dataset,
		map[string]model.KnowledgeBase{
			"kb-1": {
				ID: "kb-1",
				Documents: []model.Document{{
					ID:           "doc-1",
					Name:         "facts.md",
					Checksum:     expectedChecksum,
					Status:       "indexed",
					ChunkCount:   1,
					IndexVersion: 2,
				}},
			},
		},
		"",
		qdrant,
	)
	if len(check.Issues) != 0 {
		t.Fatalf("expected matching fixture index to pass, got %#v", check.Issues)
	}
	if check.KnowledgeBaseID != "kb-1" {
		t.Fatalf("expected fixture to resolve kb-1, got %q", check.KnowledgeBaseID)
	}
	mapped := check.SourceMappings["case-1"]
	if len(mapped) != 1 || mapped[0].KnowledgeBaseID != "kb-1" || mapped[0].DocumentID != "doc-1" || mapped[0].ChunkID != "doc-1-chunk-0" {
		t.Fatalf("expected fixture source ID mapping, got %#v", mapped)
	}
	spans := check.SpanMappings["case-1"]
	if len(spans) != 1 || spans[0].DocumentID != "doc-1" || spans[0].CharStart != 16 || spans[0].CharEnd != 29 {
		t.Fatalf("expected fixture evidence span mapping, got %#v", spans)
	}
}

func TestInspectEvalFixtureIndexRequiresCompleteEvidenceCoordinates(t *testing.T) {
	_, manifestPath, manifest, dataset, expectedChecksum := writeEvalFixture(t)
	knowledgeBases := map[string]model.KnowledgeBase{
		"kb-1": {
			ID: "kb-1",
			Documents: []model.Document{{
				ID:           "doc-1",
				Name:         "facts.md",
				Checksum:     expectedChecksum,
				Status:       "indexed",
				ChunkCount:   2,
				IndexVersion: 2,
			}},
		},
	}
	for _, testCase := range []struct {
		name        string
		secondStart string
		wantIssue   bool
	}{
		{name: "union covers evidence", secondStart: "24"},
		{name: "gap inside evidence", secondStart: "25", wantIssue: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			qdrantServer := newFixtureScrollServer(t, `{"result":{"points":[
				{"id":"point-2","payload":{"document_id":"doc-1","text":"示例机构成立于1898年。","char_start":`+testCase.secondStart+`,"char_end":29}},
				{"id":"point-1","payload":{"document_id":"doc-1","text":"### 事实 {#fact}","char_start":0,"char_end":24}}
			],"next_page_offset":null}}`)
			qdrant := service.NewQdrantService(model.ServerConfig{
				QdrantURL:              qdrantServer.URL,
				QdrantCollectionPrefix: "kb_",
			})
			check := inspectEvalFixtureIndex(t.Context(), manifestPath, manifest, dataset, knowledgeBases, "kb-1", qdrant)
			if !testCase.wantIssue {
				if len(check.Issues) != 0 {
					t.Fatalf("expected index to cover the evidence range, got %#v", check.Issues)
				}
				return
			}
			if len(check.Issues) != 1 || check.Issues[0].CaseID != "case-1" || !strings.Contains(check.Issues[0].Reason, "未完整覆盖证据区间") {
				t.Fatalf("expected an issue for the uncovered evidence range, got %#v", check.Issues)
			}
		})
	}
}

func TestInspectEvalFixtureIndexChecksReferencedDocuments(t *testing.T) {
	_, manifestPath, manifest, dataset, primaryChecksum := writeEvalFixture(t)
	const heading = "### 登记 {#place}\n\n"
	const place = "鹿纹石仓"
	const placeText = "示例机构的保管库为" + place + "。"
	manifest.Cases[0].Evidence = []offline.FixtureEvidence{
		{Quote: "示例机构成立于1898年。"},
		{DocumentKey: "storage", Section: "place", Quote: placeText},
	}
	dataset.Cases[0].Answer = "示例机构成立于1898年，保管库为鹿纹石仓。"
	dataset.Cases[0].AnswerSnippets = []string{"1898年", place}
	dataset.Cases[0].SourceDocuments = nil

	kb := model.KnowledgeBase{ID: "kb-1", Documents: []model.Document{
		{ID: "doc-1", Name: "facts.md", Checksum: primaryChecksum, Status: "indexed", ChunkCount: 1, IndexVersion: 2},
	}}
	for _, fixture := range []struct {
		key, content string
		chunkCount   int
	}{
		{key: "storage", content: heading + placeText, chunkCount: 2},
		{key: "unrelated", content: heading + "另一家机构的保管库也为" + place + "。", chunkCount: 1},
	} {
		fileName := fixture.key + ".md"
		path := filepath.Join(filepath.Dir(manifestPath), fileName)
		if err := os.WriteFile(path, []byte(fixture.content), 0o600); err != nil {
			t.Fatal(err)
		}
		checksum, err := offline.FileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		manifest.Documents = append(manifest.Documents, offline.FixtureDocument{DocumentKey: fixture.key, Path: fileName})
		kb.Documents = append(kb.Documents, model.Document{
			ID: fixture.key, Name: fileName, Checksum: checksum, Status: "indexed", ChunkCount: fixture.chunkCount, IndexVersion: 2,
		})
	}

	for _, testCase := range []struct {
		name, secondaryText string
		wantIssue           bool
	}{
		{name: "both referenced documents supply their evidence", secondaryText: placeText},
		{name: "unreferenced points cannot replace evidence", secondaryText: "示例机构的保管库未在此处登记。", wantIssue: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			point := func(id, text string, start, end int) map[string]any {
				return map[string]any{"id": id, "payload": map[string]any{"text": text, "char_start": start, "char_end": end}}
			}
			placeStart := len([]rune(heading))
			pointsByDocument := map[string][]map[string]any{
				"doc-1":     {point("p1", "示例机构成立于1898年。", 0, 29)},
				"storage":   {point("p2", testCase.secondaryText, placeStart, placeStart+len([]rune(placeText))), point("p3", place, 0, placeStart)},
				"unrelated": {point("p4", place, 0, 42)},
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Filter struct {
						Must []struct {
							Match struct {
								Value string
							}
						}
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Filter.Must) != 1 {
					t.Errorf("unexpected scroll request: %+v, %v", req, err)
					http.Error(w, "invalid filter", http.StatusBadRequest)
					return
				}
				points := pointsByDocument[req.Filter.Must[0].Match.Value]
				result := map[string]any{"points": points, "next_page_offset": nil}
				if err := json.NewEncoder(w).Encode(map[string]any{"result": result}); err != nil {
					t.Errorf("write scroll response: %v", err)
				}
			}))
			defer server.Close()

			qdrant := service.NewQdrantService(model.ServerConfig{QdrantURL: server.URL, QdrantCollectionPrefix: "kb_"})
			check := inspectEvalFixtureIndex(t.Context(), manifestPath, manifest, dataset, map[string]model.KnowledgeBase{kb.ID: kb}, kb.ID, qdrant)
			if testCase.wantIssue {
				if len(check.Issues) != 1 || check.Issues[0].CaseID != "case-1" || !strings.Contains(check.Issues[0].Reason, "全部答案片段") {
					t.Fatalf("expected an issue for the missing indexed answer snippet, got %#v", check.Issues)
				}
				return
			}
			if len(check.Issues) != 0 {
				t.Fatalf("expected cross-document index to pass, got %#v", check.Issues)
			}
			spans := check.SpanMappings["case-1"]
			if len(spans) != 2 || spans[0].DocumentID != "doc-1" || spans[1].DocumentID != "storage" {
				t.Fatalf("expected spans mapped to both indexed documents, got %#v", spans)
			}
		})
	}
}

func TestApplyEvalFixtureSourceMappingsReplacesOnlyFixtureSources(t *testing.T) {
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{
		{
			ID: "fixture-case",
			SourceDocuments: []offline.SourceDocument{{
				KnowledgeBaseID: "kb-old",
				DocumentID:      "doc-old",
				ChunkID:         "chunk-old",
			}},
		},
		{
			ID: "snippet-case",
		},
	}}
	mapped := applyEvalFixtureSourceMappings(dataset, map[string][]offline.SourceDocument{
		"fixture-case": {{
			KnowledgeBaseID: "kb-current",
			DocumentID:      "doc-current",
			ChunkID:         "chunk-current",
		}},
		"snippet-case": {{
			KnowledgeBaseID: "kb-current",
			DocumentID:      "doc-current",
		}},
	})
	if mapped != 1 {
		t.Fatalf("expected one source mapping, got %d", mapped)
	}
	if got := dataset.Cases[0].SourceDocuments[0]; got.DocumentID != "doc-current" || got.ChunkID != "chunk-current" {
		t.Fatalf("expected fixture source to be replaced, got %#v", got)
	}
	if len(dataset.Cases[1].SourceDocuments) != 0 {
		t.Fatalf("expected snippet-only case to remain unchanged, got %#v", dataset.Cases[1].SourceDocuments)
	}
}

func TestInspectEvalFixtureIndexRejectsStaleDocument(t *testing.T) {
	_, manifestPath, manifest, dataset, _ := writeEvalFixture(t)
	qdrant := service.NewQdrantService(model.ServerConfig{QdrantURL: "http://127.0.0.1:1", QdrantCollectionPrefix: "kb_"})
	check := inspectEvalFixtureIndex(
		t.Context(),
		manifestPath,
		manifest,
		dataset,
		map[string]model.KnowledgeBase{
			"kb-1": {
				ID: "kb-1",
				Documents: []model.Document{{
					ID:       "doc-1",
					Name:     "facts.md",
					Checksum: strings.Repeat("0", 64),
					Status:   "indexed",
				}},
			},
		},
		"kb-1",
		qdrant,
	)
	if len(check.Issues) != 1 || !strings.Contains(check.Issues[0].Reason, "版本") {
		t.Fatalf("expected stale fixture issue, got %#v", check.Issues)
	}
}

func TestInspectEvalFixtureIndexRejectsMissingQdrantPoints(t *testing.T) {
	_, manifestPath, manifest, dataset, expectedChecksum := writeEvalFixture(t)
	qdrantServer := newFixtureScrollServer(t, `{"result":{"points":[],"next_page_offset":null}}`)
	qdrant := service.NewQdrantService(model.ServerConfig{
		QdrantURL:              qdrantServer.URL,
		QdrantCollectionPrefix: "kb_",
		QdrantVectorSize:       4,
	})
	check := inspectEvalFixtureIndex(
		t.Context(),
		manifestPath,
		manifest,
		dataset,
		map[string]model.KnowledgeBase{
			"kb-1": {
				ID: "kb-1",
				Documents: []model.Document{{
					ID:           "doc-1",
					Name:         "facts.md",
					Checksum:     expectedChecksum,
					Status:       "indexed",
					ChunkCount:   1,
					IndexVersion: 2,
				}},
			},
		},
		"kb-1",
		qdrant,
	)
	if len(check.Issues) != 1 || !strings.Contains(check.Issues[0].Reason, "没有对应索引点") {
		t.Fatalf("expected missing point issue, got %#v", check.Issues)
	}
}

func writeEvalFixture(t *testing.T) (string, string, *offline.FixtureManifest, *offline.Dataset, string) {
	t.Helper()
	root := t.TempDir()
	fixturePath := filepath.Join(root, "facts.md")
	if err := os.WriteFile(fixturePath, []byte("### 事实 {#fact}\n\n示例机构成立于1898年。\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	manifestPath := filepath.Join(root, "manifest.json")
	manifest := &offline.FixtureManifest{
		Version:   "test-v1",
		Documents: []offline.FixtureDocument{{DocumentKey: "facts", Path: "facts.md"}},
		Cases:     []offline.FixtureCase{{ID: "case-1", DocumentKey: "facts", Section: "fact"}},
	}
	dataset := &offline.Dataset{Cases: []offline.GroundTruthCase{{
		ID:             "case-1",
		Question:       "机构何时成立？",
		Answer:         "示例机构成立于1898年。",
		AnswerSnippets: []string{"1898年"},
		SourceDocuments: []offline.SourceDocument{{
			KnowledgeBaseID: "kb-old",
			DocumentID:      "doc-old",
			ChunkID:         "chunk-old",
		}},
		AnswerType: "extractive",
		Difficulty: "easy",
	}}}
	if err := os.WriteFile(manifestPath, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write manifest placeholder: %v", err)
	}
	checksum, err := offline.FileSHA256(fixturePath)
	if err != nil {
		t.Fatalf("checksum fixture: %v", err)
	}
	return fixturePath, manifestPath, manifest, dataset, checksum
}

func newFixtureScrollServer(t *testing.T, response string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/points/scroll") {
			t.Fatalf("unexpected qdrant request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(server.Close)
	return server
}
