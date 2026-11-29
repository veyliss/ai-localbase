package util

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	pdf "github.com/ledongthuc/pdf"
)

const (
	maxPDFExtractionTime   = time.Minute
	pdfWorkerMemoryTarget  = 384 << 20
	pdfTextWorkerFlag      = "--internal-pdf-text-worker"
	pdfWorkerOutputLimit   = 3
	pdfWorkerResourceLimit = 4
)

// The worker can be started by the server or any CLI that imports util. It
// executes the parser directly and exits before starting the normal entrypoint.
func init() {
	if len(os.Args) != 4 || os.Args[1] != pdfTextWorkerFlag {
		return
	}
	limit, err := strconv.Atoi(os.Args[2])
	if err != nil || limit <= 0 || limit > maxDocumentTextBytes {
		os.Exit(pdfWorkerResourceLimit)
	}
	debug.SetMemoryLimit(pdfWorkerMemoryTarget)
	if err := limitPDFWorkerMemory(); err != nil {
		os.Exit(pdfWorkerResourceLimit)
	}
	output := os.Stdout
	// The PDF library can print parser diagnostics. Keep them off the text pipe.
	os.Stdout = os.Stderr
	if err := writeGoPDFText(os.Args[3], limit, output); err != nil {
		if errors.Is(err, ErrDocumentTextTooLarge) {
			os.Exit(pdfWorkerOutputLimit)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func extractPDFTextWithContext(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, maxPDFExtractionTime, ErrDocumentParseLimit)
	defer cancel()
	// pdftotext retains its precedence when installed, particularly for CJK PDFs.
	if command, err := exec.LookPath("pdftotext"); err == nil {
		content, err := runPoppler(ctx, command, path)
		if cause := pdfExtractionContextError(ctx); cause != nil {
			return "", cause
		}
		if errors.Is(err, ErrDocumentTextTooLarge) {
			return "", err
		}
		if err == nil && strings.TrimSpace(string(content)) != "" {
			text, err := normalizeExtractedTextWithContext(ctx, string(content))
			if cause := pdfExtractionContextError(ctx); cause != nil {
				return "", cause
			}
			if err != nil || text != "" {
				return text, err
			}
		}
	}

	return extractPDFTextWithGoLib(ctx, path, maxDocumentTextBytes)
}

func popplerArgs(path string) []string {
	return []string{"-enc", "UTF-8", "-layout", path, "-"}
}

func extractPDFTextWithGoLib(ctx context.Context, path string, limit int) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find PDF worker executable: %w", err)
	}
	content, err := runPDFTextParser(ctx, executable, []string{pdfTextWorkerFlag, strconv.Itoa(limit), path}, limit)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			switch exit.ExitCode() {
			case pdfWorkerOutputLimit:
				return "", ErrDocumentTextTooLarge
			case pdfWorkerResourceLimit:
				return "", ErrDocumentParseLimit
			}
		}
		return "", err
	}
	text, err := normalizeExtractedTextWithContext(ctx, string(content))
	if cause := pdfExtractionContextError(ctx); cause != nil {
		return "", cause
	}
	return text, err
}

func runPDFTextParser(ctx context.Context, executable string, args []string, limit int) ([]byte, error) {
	commandCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdout := &cappedOutputBuffer{limit: limit, onLimit: cancel}
	stderr := &truncatedOutputBuffer{limit: maxParserErrorBytes}
	cmd := exec.CommandContext(commandCtx, executable, args...)
	// No model credentials or input handles are needed by either parser.
	cmd.Env = []string{}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if stdout.limitReached {
		return nil, ErrDocumentTextTooLarge
	}
	if cause := pdfExtractionContextError(ctx); cause != nil {
		return nil, cause
	}
	if err != nil {
		if detail := boundedParserError(stderr.data); detail != "" {
			return nil, fmt.Errorf("extract PDF text: %w: %s", err, detail)
		}
		return nil, fmt.Errorf("extract PDF text: %w", err)
	}
	return stdout.data, nil
}

func pdfExtractionContextError(ctx context.Context) error {
	if context.Cause(ctx) == ErrDocumentParseLimit {
		return ErrDocumentParseLimit
	}
	return ctx.Err()
}

func writeGoPDFText(path string, limit int, output io.Writer) error {
	file, reader, err := pdf.Open(path)
	if err != nil {
		return fmt.Errorf("open PDF: %w", err)
	}
	defer file.Close()
	fonts := make(map[string]*pdf.Font)
	return writePDFPages(reader.NumPage(), limit, output, func(number int) (string, error) {
		page := reader.Page(number)
		for _, name := range page.Fonts() {
			if _, cached := fonts[name]; !cached {
				font := page.Font(name)
				fonts[name] = &font
			}
		}
		return page.GetPlainText(fonts)
	})
}

func writePDFPages(count, limit int, output io.Writer, readPage func(int) (string, error)) error {
	for number := 1; number <= count; number++ {
		text, err := readPage(number)
		if err != nil {
			return fmt.Errorf("extract PDF page %d: %w", number, err)
		}
		if len(text) > limit {
			return ErrDocumentTextTooLarge
		}
		written, err := io.WriteString(output, text)
		if err != nil {
			return err
		}
		if written != len(text) {
			return io.ErrShortWrite
		}
		limit -= len(text)
	}
	return nil
}
