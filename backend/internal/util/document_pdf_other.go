//go:build !linux

package util

import "context"

func runPoppler(ctx context.Context, command, path string) ([]byte, error) {
	return runPDFTextParser(ctx, command, popplerArgs(path), maxDocumentTextBytes)
}

// Other platforms use the Go memory target and the parent process deadline.
func limitPDFWorkerMemory() error { return nil }
