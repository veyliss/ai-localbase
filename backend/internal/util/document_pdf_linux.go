package util

import "syscall"

// Linux charges anonymous writable mappings against RLIMIT_DATA, so the
// worker's heap is bounded without applying a cap to its reserved addresses.
func limitPDFWorkerMemory() error {
	const maxPDFWorkerDataBytes = 512 << 20
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_DATA, &limit); err != nil {
		return err
	}
	limit.Cur = min(limit.Cur, maxPDFWorkerDataBytes)
	limit.Max = min(limit.Max, maxPDFWorkerDataBytes)
	return syscall.Setrlimit(syscall.RLIMIT_DATA, &limit)
}
