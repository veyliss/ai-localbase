package util

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPDFWorkerExtractsTextInPageOrder(t *testing.T) {
	path := writeTextPDF(t, "first page", "second page", "third page")
	t.Setenv("PATH", t.TempDir()) // Use the default Docker Go fallback.
	if got, err := ExtractDocumentTextWithContext(t.Context(), path); err != nil || got != "first page\nsecond page\nthird page" {
		t.Fatalf("worker text = %q, error = %v", got, err)
	}
	if got, err := extractPDFTextWithGoLib(t.Context(), path, 16); !errors.Is(err, ErrDocumentTextTooLarge) || got != "" {
		t.Fatalf("worker returned partial text %q with error %v", got, err)
	}
}

func TestPDFWorkerStopsBeforeFollowingPageOnOutputLimit(t *testing.T) {
	var pages []int
	var output strings.Builder
	err := writePDFPages(3, 4, &output, func(page int) (string, error) {
		pages = append(pages, page)
		return "text", nil
	})
	if !errors.Is(err, ErrDocumentTextTooLarge) || output.String() != "text" || !slices.Equal(pages, []int{1, 2}) {
		t.Fatalf("pages read = %v, output = %q, error = %v", pages, output.String(), err)
	}
}

func TestPDFParserStopsProcessOnOutputLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	output, err := runPDFTextParser(ctx, "/bin/sh", []string{"-c", "printf 'overflow'; exec /bin/sleep 10"}, 4)
	if len(output) != 0 || !errors.Is(err, ErrDocumentTextTooLarge) || ctx.Err() != nil {
		t.Fatalf("parser output = %q, error = %v, context error = %v", output, err, ctx.Err())
	}
}

func TestPDFParserDiscardsOutputOnCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	marker := filepath.Join(t.TempDir(), "started")
	result := make(chan error, 1)
	go func() {
		output, err := runPDFTextParser(ctx, "/bin/sh", []string{"-c", "printf 'partial'; : > \"$1\"; exec /bin/sleep 10", "pdf-parser", marker}, 100)
		if len(output) != 0 {
			err = fmt.Errorf("parser returned partial output %q", output)
		}
		result <- err
	}()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	started := false
	for !started {
		select {
		case err := <-result:
			t.Fatalf("parser exited before cancellation: %v", err)
		case <-ctx.Done():
			t.Fatal("parser did not start before deadline")
		case <-ticker.C:
			_, err := os.Stat(marker)
			started = err == nil
		}
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("parser error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("parser process did not exit after cancellation")
	}
}

func TestPDFParserDoesNotInheritEnvironmentOrStdin(t *testing.T) {
	t.Setenv("PDF_TEST_CREDENTIAL", "synthetic")
	output, err := runPDFTextParser(t.Context(), "/bin/sh", []string{"-c", `
		if [ -n "$PDF_TEST_CREDENTIAL" ] || read -r input; then exit 1; fi
		printf clean
	`}, 100)
	if err != nil || string(output) != "clean" {
		t.Fatalf("parser output = %q, error = %v", output, err)
	}
}

func writeTextPDF(t *testing.T, pages ...string) string {
	t.Helper()
	var kids strings.Builder
	for i := range pages {
		fmt.Fprintf(&kids, "%d 0 R ", 4+2*i)
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), len(pages)),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	for i, text := range pages {
		stream := fmt.Sprintf("BT /F1 12 Tf 10 10 Td (%s) Tj ET\n", text)
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+2*i),
			fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream),
		)
	}
	var content strings.Builder
	content.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, object := range objects {
		offsets[i] = content.Len()
		fmt.Fprintf(&content, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := content.Len()
	fmt.Fprintf(&content, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&content, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&content, "trailer\n<< /Root 1 0 R /Size %d >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	path := filepath.Join(t.TempDir(), "text.pdf")
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
