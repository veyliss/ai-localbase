package util

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExtractDocumentTextWithContextStopsPDFProcessWithoutFallback(t *testing.T) {
	binDir := t.TempDir()
	pdfPath := filepath.Join(t.TempDir(), "cancelled.pdf")
	if err := os.WriteFile(pdfPath, []byte("not a valid PDF"), 0o600); err != nil {
		t.Fatalf("write test PDF: %v", err)
	}
	commandPath := filepath.Join(binDir, "pdftotext")
	if err := os.WriteFile(commandPath, []byte("#!/bin/sh\nexec /bin/sleep 10\n"), 0o700); err != nil {
		t.Fatalf("write pdftotext test command: %v", err)
	}
	t.Setenv("PATH", binDir)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	startedAt := time.Now()
	_, err := ExtractDocumentTextWithContext(ctx, pdfPath)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected PDF process cancellation instead of fallback parsing, got %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > 3*time.Second {
		t.Fatalf("expected cancelled PDF process to stop promptly, took %s", elapsed)
	}
}

func TestReadDocumentTextWithLimitEnforcesOutputCap(t *testing.T) {
	if _, err := readDocumentTextWithLimit(context.Background(), strings.NewReader("12345"), 4); !errors.Is(err, ErrDocumentTextTooLarge) {
		t.Fatalf("expected output limit error, got %v", err)
	}
}

func TestCappedOutputBufferStoresOnlyLimitAndSignalsCancellation(t *testing.T) {
	cancelled := false
	buffer := &cappedOutputBuffer{
		limit:   4,
		onLimit: func() { cancelled = true },
	}
	if written, err := buffer.Write([]byte("123456")); err != nil || written != 6 {
		t.Fatalf("unexpected capped write result: written=%d err=%v", written, err)
	}
	if string(buffer.data) != "1234" || !buffer.limitReached || !cancelled {
		t.Fatalf("expected output cap and cancellation, got data=%q reached=%t cancelled=%t", buffer.data, buffer.limitReached, cancelled)
	}
}

func TestAcquireDocumentExtractionCanCancelWhileAtCapacity(t *testing.T) {
	for range cap(documentExtractionSlots) {
		documentExtractionSlots <- struct{}{}
	}
	defer func() {
		for range cap(documentExtractionSlots) {
			<-documentExtractionSlots
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := acquireDocumentExtraction(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected queued extraction to respect cancellation, got %v", err)
	}
}
