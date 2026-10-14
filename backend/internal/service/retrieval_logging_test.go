package service

import (
	"bytes"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"ai-localbase/internal/model"
)

func TestRetrievalLogsDoNotContainQueryOrFilenameText(t *testing.T) {
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	query := "private question about report-secret.pdf containing customer@example.test"
	logRetrievalStageMetrics(model.ChatCompletionRequest{}, query, "query_embedding", time.Now(), map[string]any{
		"error": fmt.Errorf("upstream echoed request: %s", query),
	})
	logRetrievalMetrics(model.ChatCompletionRequest{}, query, retrievalParams{}, nil, nil)
	logFilenameDetection(1, true)

	logs := output.String()
	for _, sensitiveValue := range []string{query, "customer@example.test", "private question", "report-secret.pdf"} {
		if strings.Contains(logs, sensitiveValue) {
			t.Fatalf("retrieval logs must not contain sensitive value %q: %s", sensitiveValue, logs)
		}
	}
	expectedLength := fmt.Sprintf("query_chars=%d", len([]rune(query)))
	if !strings.Contains(logs, expectedLength) || !strings.Contains(logs, "candidates=1 matched=true") {
		t.Fatalf("expected non-sensitive query length and filename detection metrics, got %s", logs)
	}
	if !strings.Contains(logs, "error=details_redacted") {
		t.Fatalf("expected error detail to be omitted, got %s", logs)
	}
}
