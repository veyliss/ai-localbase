package util

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

type StructuredTable struct {
	FileName string
	Sheet    string
	Headers  []string
	Rows     []StructuredTableRow
}

type StructuredTableRow struct {
	Number int
	Values []string
}

func ExtractStructuredTables(path string) ([]StructuredTable, error) {
	return ExtractStructuredTablesWithContext(context.Background(), path)
}

func ExtractStructuredTablesWithContext(ctx context.Context, path string) ([]StructuredTable, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	release, err := acquireDocumentExtraction(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".csv":
		return extractStructuredCSVWithContext(ctx, path)
	case ".xlsx":
		return extractStructuredXLSXWithContext(ctx, path)
	default:
		return nil, fmt.Errorf("unsupported structured table type: %s", ext)
	}
}

func extractStructuredCSVWithContext(ctx context.Context, path string) ([]StructuredTable, error) {
	records, err := readCSVRowsWithContext(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("read csv: %w", err)
	}

	table, err := buildStructuredTableWithContext(ctx, filepath.Base(path), "", records)
	if err != nil {
		return nil, err
	}
	if len(table.Headers) == 0 {
		return nil, nil
	}
	return []StructuredTable{table}, nil
}

func extractStructuredXLSXWithContext(ctx context.Context, path string) ([]StructuredTable, error) {
	tables := make([]StructuredTable, 0)
	err := walkXLSXRowsWithContext(ctx, path, func(sheet string, rows [][]string) error {
		table, err := buildStructuredTableWithContext(ctx, filepath.Base(path), sheet, rows)
		if err != nil {
			return err
		}
		if len(table.Headers) == 0 {
			return nil
		}
		tables = append(tables, table)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tables, nil
}

func buildStructuredTableWithContext(ctx context.Context, fileName, sheet string, rows [][]string) (StructuredTable, error) {
	nonEmptyRows := make([][]string, 0, len(rows))
	for index, row := range rows {
		if index%512 == 0 {
			if err := ctx.Err(); err != nil {
				return StructuredTable{}, err
			}
		}
		if !rowHasContent(row) {
			continue
		}
		nonEmptyRows = append(nonEmptyRows, trimTrailingEmptyCells(row))
	}
	if len(nonEmptyRows) == 0 {
		return StructuredTable{}, nil
	}

	headers := normalizeTableHeaders(nonEmptyRows[0])
	tableRows := make([]StructuredTableRow, 0, len(nonEmptyRows)-1)
	for index, row := range nonEmptyRows[1:] {
		if index%512 == 0 {
			if err := ctx.Err(); err != nil {
				return StructuredTable{}, err
			}
		}
		values := make([]string, len(headers))
		for cellIndex := range headers {
			if cellIndex < len(row) {
				values[cellIndex] = strings.TrimSpace(row[cellIndex])
			}
		}
		tableRows = append(tableRows, StructuredTableRow{
			Number: index + 2,
			Values: values,
		})
	}

	return StructuredTable{
		FileName: fileName,
		Sheet:    sheet,
		Headers:  headers,
		Rows:     tableRows,
	}, nil
}
