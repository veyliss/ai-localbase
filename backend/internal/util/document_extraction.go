package util

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/xuri/excelize/v2"
)

const (
	maxDocumentInputBytes = 128 << 20
	maxDocumentTextBytes  = 32 << 20
	maxNormalizedLines    = 200_000
	maxStructuredRows     = 100_000
	maxStructuredCells    = 500_000
	maxStructuredBytes    = 32 << 20
	maxParserErrorBytes   = 8 << 10
)

var (
	ErrDocumentTextTooLarge  = errors.New("document extraction output exceeds the configured size limit")
	ErrDocumentInputTooLarge = errors.New("document exceeds the configured parser input limit")
	ErrDocumentParseLimit    = errors.New("document parsing exceeds configured resource limits")
	documentExtractionSlots  = make(chan struct{}, 2)
)

type parseBudget struct {
	rows  int
	cells int
	bytes int
}

func acquireDocumentExtraction(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case documentExtractionSlots <- struct{}{}:
		return func() { <-documentExtractionSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func validateDocumentInput(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() > maxDocumentInputBytes {
		return ErrDocumentInputTooLarge
	}
	return nil
}

func (budget *parseBudget) addRow(ctx context.Context, row []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	budget.rows++
	budget.cells += len(row)
	for _, cell := range row {
		budget.bytes += len(cell)
	}
	if budget.rows > maxStructuredRows || budget.cells > maxStructuredCells || budget.bytes > maxStructuredBytes {
		return ErrDocumentParseLimit
	}
	return nil
}

func readCSVRowsWithContext(ctx context.Context, path string) ([][]string, error) {
	if err := validateDocumentInput(ctx, path); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	limited := &io.LimitedReader{R: file, N: maxStructuredBytes + 1}
	reader := csv.NewReader(limited)
	rows := make([][]string, 0)
	budget := parseBudget{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, readErr := reader.Read()
		if limited.N == 0 {
			return nil, ErrDocumentParseLimit
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read csv: %w", readErr)
		}
		if err := budget.addRow(ctx, row); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func walkXLSXRowsWithContext(ctx context.Context, path string, visit func(string, [][]string) error) error {
	if err := validateDocumentInput(ctx, path); err != nil {
		return err
	}
	workbook, err := excelize.OpenFile(path, excelize.Options{
		UnzipSizeLimit:    maxDocumentInputBytes,
		UnzipXMLSizeLimit: maxDocumentTextBytes,
	})
	if err != nil {
		return fmt.Errorf("open xlsx: %w", err)
	}
	defer func() { _ = workbook.Close() }()

	budget := parseBudget{}
	for _, sheet := range workbook.GetSheetList() {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := workbook.Rows(sheet)
		if err != nil {
			return fmt.Errorf("read xlsx sheet %s: %w", sheet, err)
		}
		sheetRows := make([][]string, 0)
		for rows.Next() {
			if err := ctx.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			row, err := rows.Columns()
			if err != nil {
				_ = rows.Close()
				return fmt.Errorf("read xlsx sheet %s: %w", sheet, err)
			}
			if err := budget.addRow(ctx, row); err != nil {
				_ = rows.Close()
				return err
			}
			sheetRows = append(sheetRows, row)
		}
		if err := rows.Error(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read xlsx sheet %s: %w", sheet, err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close xlsx sheet %s: %w", sheet, err)
		}
		if err := visit(sheet, sheetRows); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func readDocumentTextWithLimit(ctx context.Context, reader io.Reader, limit int) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	buffer := make([]byte, 32*1024)
	capacity := limit
	if capacity > 32*1024 {
		capacity = 32 * 1024
	}
	output := make([]byte, 0, capacity)
	emptyReads := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		read, err := reader.Read(buffer)
		if read > 0 {
			emptyReads = 0
			if len(output)+read > limit {
				return nil, ErrDocumentTextTooLarge
			}
			output = append(output, buffer[:read]...)
		} else if err == nil {
			emptyReads++
			if emptyReads >= 100 {
				return nil, io.ErrNoProgress
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return output, nil
			}
			return nil, err
		}
	}
}

type cappedOutputBuffer struct {
	data         []byte
	limit        int
	limitReached bool
	onLimit      func()
}

func (buffer *cappedOutputBuffer) Write(value []byte) (int, error) {
	remaining := buffer.limit - len(buffer.data)
	if remaining > 0 {
		if remaining >= len(value) {
			buffer.data = append(buffer.data, value...)
			return len(value), nil
		}
		buffer.data = append(buffer.data, value[:remaining]...)
	}
	buffer.limitReached = true
	if buffer.onLimit != nil {
		buffer.onLimit()
	}
	return len(value), nil
}

type truncatedOutputBuffer struct {
	data  []byte
	limit int
}

func (buffer *truncatedOutputBuffer) Write(value []byte) (int, error) {
	remaining := buffer.limit - len(buffer.data)
	if remaining > 0 {
		if remaining > len(value) {
			remaining = len(value)
		}
		buffer.data = append(buffer.data, value[:remaining]...)
	}
	return len(value), nil
}

func boundedParserError(value []byte) string {
	return strings.TrimSpace(string(value))
}
