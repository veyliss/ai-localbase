package util

import (
	"context"
	"os"
	"syscall"
)

const (
	maxPDFWorkerDataBytes = 512 << 20
	popplerWorkerFlag     = "--internal-pdftotext-worker"
)

// Replace the limited child in place so cancellation still kills the parser PID.
func init() {
	if len(os.Args) != 4 || os.Args[1] != popplerWorkerFlag {
		return
	}
	if err := limitPDFWorkerMemory(); err != nil {
		os.Exit(pdfWorkerResourceLimit)
	}
	command := os.Args[2]
	args := append([]string{command}, popplerArgs(os.Args[3])...)
	if err := syscall.Exec(command, args, []string{}); err != nil {
		os.Exit(1)
	}
}

func runPoppler(ctx context.Context, command, path string) ([]byte, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return runPDFTextParser(ctx, executable, []string{popplerWorkerFlag, command, path}, maxDocumentTextBytes)
}

// Linux charges anonymous writable mappings against RLIMIT_DATA, so the
// worker's heap is bounded without applying a cap to its reserved addresses.
func limitPDFWorkerMemory() error {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_DATA, &limit); err != nil {
		return err
	}
	limit.Cur = min(limit.Cur, maxPDFWorkerDataBytes)
	limit.Max = min(limit.Max, maxPDFWorkerDataBytes)
	return syscall.Setrlimit(syscall.RLIMIT_DATA, &limit)
}
