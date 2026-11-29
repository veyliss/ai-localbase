package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRunEvalCleansMappedState(t *testing.T) {
	const syntheticSecret = "synthetic-cleanup-test-secret"
	for _, tc := range []struct {
		name        string
		scenario    string
		code        int
		wantReports bool
	}{
		{"success", "success", 0, true},
		{"retrieval failure", "retrieval", 1, true},
		{"generation failure", "generation", 1, true},
		{"low hit rate", "miss", 1, true},
		{"write failure after startup", "write", 1, false},
		{"initialization failure", "startup", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			scratch := t.TempDir()
			output := filepath.Join(root, "reports")
			var replacedReportDir atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.URL.Path == "/api/embed":
					if tc.scenario == "retrieval" {
						http.Error(w, syntheticSecret, http.StatusBadRequest)
						return
					}
					if tc.scenario == "write" && replacedReportDir.CompareAndSwap(false, true) {
						// A partially written sibling belongs to this run as well.
						work, err := os.ReadDir(scratch)
						if err != nil || len(work) != 1 || !work[0].IsDir() {
							t.Error("expected a private mapped state directory")
						} else if err := os.WriteFile(filepath.Join(scratch, work[0].Name(), "state.json.tmp"), []byte(syntheticSecret), 0o600); err != nil {
							t.Error(err)
						}
						if err := os.Remove(output); err != nil {
							t.Error(err)
						} else if err := os.WriteFile(output, []byte("synthetic write failure"), 0o600); err != nil {
							t.Error(err)
						}
					}
					_, _ = io.WriteString(w, `{"embeddings":[[0.2]]}`)
				case req.URL.Path == "/api/chat":
					http.Error(w, syntheticSecret, http.StatusBadRequest)
				case strings.HasSuffix(req.URL.Path, "/points/search"), strings.HasSuffix(req.URL.Path, "/points/query"):
					points := `[{"id":"synthetic-chunk","score":0.99,"payload":{"chunk_id":"synthetic-chunk","document_id":"doc-1","knowledge_base_id":"kb-1","index_fence":"fence-1","text":"synthetic evidence"}}]`
					if tc.scenario == "miss" {
						points = `[]`
					}
					if strings.HasSuffix(req.URL.Path, "/points/query") {
						points = `{"points":` + points + `}`
					}
					_, _ = io.WriteString(w, `{"result":`+points+`}`)
				default:
					_, _ = io.WriteString(w, `{"result":{"config":{"params":{"vectors":{"size":1,"distance":"Cosine"}}}}}`)
				}
			}))
			defer server.Close()

			statePath := filepath.Join(root, "original.json")
			modelIdentity := fmt.Sprintf(`{"provider":"ollama","baseUrl":%q,"model":"synthetic-embedding","vectorSize":1}`, server.URL)
			kb := fmt.Sprintf(`{"kb-1":{"id":"kb-1","documents":[{"id":"doc-1","name":"fixture.md","path":"/synthetic/fixture.md","status":"indexed","chunkCount":1,"indexFence":"fence-1","embeddingFingerprint":"%x"}]}}`, sha256.Sum256([]byte(modelIdentity)))
			if tc.scenario == "startup" {
				kb = `{}`
			}
			state := []byte(fmt.Sprintf(`{"config":{"embedding":{"provider":"ollama","baseUrl":%q,"model":"synthetic-embedding"},"chat":{"provider":"ollama","baseUrl":%q,"model":"synthetic-chat","apiKey":%q}},"knowledgeBases":%s}`, server.URL, server.URL, syntheticSecret, kb))
			if err := os.WriteFile(statePath, state, 0o600); err != nil {
				t.Fatal(err)
			}
			datasetPath := filepath.Join(root, "sample.json")
			caseData := `[{"id":"synthetic","question":"synthetic evidence","answer":"synthetic evidence","answer_snippets":["synthetic evidence"],"answer_type":"extractive","difficulty":"hard"}]`
			if err := os.WriteFile(datasetPath, []byte(caseData), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("STATE_FILE", statePath)
			t.Setenv("UPLOAD_DIR", filepath.Join(root, "uploads"))
			t.Setenv("INDEXED_CONTENT_DIR", filepath.Join(root, "indexed"))
			t.Setenv("STAGING_DIR", filepath.Join(root, "staging"))
			t.Setenv("QDRANT_URL", server.URL)
			t.Setenv("QDRANT_VECTOR_SIZE", "1")
			t.Setenv("TMPDIR", scratch)
			t.Setenv("TMP", scratch)
			t.Setenv("TEMP", scratch)

			var diagnostics bytes.Buffer
			previousLog := log.Writer()
			log.SetOutput(&diagnostics)
			defer log.SetOutput(previousLog)
			code := runEval(t.Context(), []string{
				"-dataset", datasetPath, "-output", output, "-mock=false", "-eval-kb-id", "kb-1",
				"-eval-path-map", "/synthetic=" + root, "-real-llm=" + strconv.FormatBool(tc.scenario == "generation"),
			})
			if code != tc.code {
				t.Fatalf("exit code = %d, want %d", code, tc.code)
			}
			if tc.scenario == "write" && !replacedReportDir.Load() {
				t.Fatal("write failure was never triggered")
			}
			if strings.Contains(diagnostics.String(), syntheticSecret) {
				t.Fatal("log disclosed the synthetic credential")
			}
			copies, err := os.ReadDir(scratch)
			if err != nil || len(copies) != 0 {
				t.Fatal("the evaluator left a temporary copy of app-state")
			}
			original, err := os.ReadFile(statePath)
			if err != nil || !bytes.Equal(original, state) {
				t.Fatal("path mapping modified the original app-state")
			}
			reports, err := filepath.Glob(filepath.Join(output, "*.json"))
			if err != nil || (len(reports) > 0) != tc.wantReports {
				t.Fatal("unexpected diagnostic report output")
			}
			for _, path := range reports {
				data, err := os.ReadFile(path)
				if err != nil || bytes.Contains(data, []byte(syntheticSecret)) {
					t.Fatal("report disclosed the synthetic secret or could not be read")
				}
			}
		})
	}
}
