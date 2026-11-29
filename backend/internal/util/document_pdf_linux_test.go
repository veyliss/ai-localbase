package util

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestPopplerInheritsLinuxMemoryLimit(t *testing.T) {
	var parent syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_DATA, &parent); err != nil {
		t.Fatal(err)
	}
	// Read the process limits in the external parser, after exec.
	probe := filepath.Join(t.TempDir(), "pdftotext")
	const script = `#!/bin/sh
while read -r name resource label soft hard units; do
  if [ "$name $resource $label" = "Max data size" ]; then printf '%s %s' "$soft" "$hard"; exit 0; fi
done < /proc/self/limits
exit 1
`
	if err := os.WriteFile(probe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := runPoppler(t.Context(), probe, "sample.pdf")
	want := fmt.Sprintf("%d %d", min(parent.Cur, maxPDFWorkerDataBytes), min(parent.Max, maxPDFWorkerDataBytes))
	if err != nil || string(got) != want {
		t.Fatalf("external parser limit = %q, err = %v, want %s", got, err, want)
	}
}

func TestPopplerReadsMultiplePagesWhenInstalled(t *testing.T) {
	command, err := exec.LookPath("pdftotext")
	if err != nil {
		t.Skip("Poppler unavailable")
	}
	path := writeTextPDF(t, "first page", "second page", "third page")
	got, err := runPoppler(t.Context(), command, path)
	if err != nil || strings.Join(strings.Fields(string(got)), " ") != "first page second page third page" {
		t.Fatalf("Poppler returned %q, err = %v", got, err)
	}
}
