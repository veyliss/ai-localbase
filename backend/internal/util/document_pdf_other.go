//go:build !linux

package util

// Other platforms use the Go memory target and the parent process deadline.
func limitPDFWorkerMemory() error { return nil }
