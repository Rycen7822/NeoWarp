package sqliteinspect

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	_ "modernc.org/sqlite"
)

const (
	DefaultInspectRowLimit = 200
	MaxInspectRowLimit     = 2000

	DefaultQueryMaxRows   = 50
	MaxQueryRows          = 200
	DefaultQueryTimeoutMS = 1500
	MaxQueryTimeoutMS     = 3000
	MaxQueryBytes         = 4096
)

var (
	ErrInvalidPath          = errors.New("sqliteinspect: invalid sqlite database path")
	ErrTableNotFound        = errors.New("sqliteinspect: sqlite table not found")
	ErrReadOnlySQLViolation = errors.New("sqliteinspect: query_ro only permits single read-only queries")
	ErrWSLUNCRejected       = errors.New("sqliteinspect: WSL UNC paths are not allowed")
)

type Column struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	NotNull    bool   `json:"not_null"`
	PrimaryKey bool   `json:"primary_key"`
}

type TableData struct {
	Headers   []string   `json:"headers"`
	Rows      [][]string `json:"rows"`
	TotalRows int        `json:"total_rows"`
	Truncated bool       `json:"truncated"`
}

type Snapshot struct {
	Path        string     `json:"path"`
	Tables      []string   `json:"tables"`
	ActiveTable string     `json:"active_table"`
	Schema      []Column   `json:"schema,omitempty"`
	Data        *TableData `json:"data,omitempty"`
}

type QueryResult struct {
	Path      string           `json:"path"`
	Columns   []string         `json:"columns"`
	Rows      []map[string]any `json:"rows"`
	RowCount  int              `json:"row_count"`
	Truncated bool             `json:"truncated"`
	Latest    map[string]any   `json:"latest"`
}

// Inspect opens dbPath strictly read-only and returns tables, schema, and bounded rows.
func Inspect(ctx context.Context, dbPath, table string, limit int) (*Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		return nil, ErrInvalidPath
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrInvalidPath, absPath)
	}
	if limit <= 0 {
		limit = DefaultInspectRowLimit
	}
	if limit > MaxInspectRowLimit {
		limit = MaxInspectRowLimit
	}

	dsn := buildReadOnlyURI(absPath, 3000)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqliteinspect: open sqlite: %w", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	if _, err := db.ExecContext(ctx, "PRAGMA query_only = ON;"); err != nil {
		return nil, fmt.Errorf("sqliteinspect: enforce query_only: %w", err)
	}

	tables, err := listTables(ctx, db)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{
		Path:   absPath,
		Tables: tables,
	}
	if len(tables) == 0 {
		return snap, nil
	}

	active := strings.TrimSpace(table)
	if active == "" {
		active = tables[0]
	} else {
		found := false
		for _, cand := range tables {
			if cand == active {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: %q", ErrTableNotFound, active)
		}
	}
	snap.ActiveTable = active

	schema, err := querySchema(ctx, db, active)
	if err != nil {
		return nil, err
	}
	snap.Schema = schema

	data, err := queryTableRows(ctx, db, active, limit)
	if err != nil {
		return nil, err
	}
	snap.Data = data
	return snap, nil
}

// ValidateReadOnlySQL enforces a single read-only SELECT/WITH/PRAGMA query.
func ValidateReadOnlySQL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > MaxQueryBytes {
		return "", ErrReadOnlySQLViolation
	}
	trimmed = strings.TrimRight(trimmed, "; \t\r\n")
	if strings.Contains(trimmed, ";") || strings.Contains(trimmed, "--") || strings.Contains(trimmed, "/*") {
		return "", ErrReadOnlySQLViolation
	}
	upper := strings.ToUpper(trimmed)
	allowedPrefix := strings.HasPrefix(upper, "SELECT ") ||
		strings.HasPrefix(upper, "WITH ") ||
		strings.HasPrefix(upper, "PRAGMA TABLE_INFO") ||
		strings.HasPrefix(upper, "PRAGMA TABLE_LIST")
	if !allowedPrefix {
		return "", ErrReadOnlySQLViolation
	}
	for _, tok := range strings.Fields(upper) {
		clean := strings.Trim(tok, "(),")
		switch clean {
		case "INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "CREATE",
			"REPLACE", "ATTACH", "DETACH", "VACUUM", "REINDEX", "BEGIN", "COMMIT", "ROLLBACK":
			return "", ErrReadOnlySQLViolation
		}
	}
	return trimmed, nil
}

// QueryRO executes one bounded read-only SQLite query against dbPath.
func QueryRO(ctx context.Context, dbPath, query string, maxRows, timeoutMS int) (*QueryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		return nil, ErrInvalidPath
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	if wspath.IsWSLUNC(absPath) {
		return nil, ErrWSLUNCRejected
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrInvalidPath, absPath)
	}

	cleanQuery, err := ValidateReadOnlySQL(query)
	if err != nil {
		return nil, err
	}
	if maxRows <= 0 {
		maxRows = DefaultQueryMaxRows
	}
	if maxRows > MaxQueryRows {
		maxRows = MaxQueryRows
	}
	if timeoutMS <= 0 {
		timeoutMS = DefaultQueryTimeoutMS
	}
	if timeoutMS > MaxQueryTimeoutMS {
		timeoutMS = MaxQueryTimeoutMS
	}

	qCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()

	db, err := sql.Open("sqlite", buildReadOnlyURI(absPath, 500))
	if err != nil {
		return nil, fmt.Errorf("sqliteinspect: open sqlite ro: %w", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	rows, err := db.QueryContext(qCtx, cleanQuery)
	if err != nil {
		return nil, fmt.Errorf("sqliteinspect: query_ro: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("sqliteinspect: read columns: %w", err)
	}

	outRows := make([]map[string]any, 0, min(maxRows, 32))
	truncated := false
	for rows.Next() {
		if len(outRows) >= maxRows {
			truncated = true
			break
		}
		rawVals := make([]any, len(cols))
		scanPtrs := make([]any, len(cols))
		for i := range rawVals {
			scanPtrs[i] = &rawVals[i]
		}
		if err := rows.Scan(scanPtrs...); err != nil {
			return nil, fmt.Errorf("sqliteinspect: scan row: %w", err)
		}
		rowObj := make(map[string]any, len(cols))
		for i, col := range cols {
			rowObj[col] = normalizeQueryValue(rawVals[i])
		}
		outRows = append(outRows, rowObj)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqliteinspect: iterate rows: %w", err)
	}

	latest := map[string]any{}
	if len(outRows) > 0 {
		latest = outRows[len(outRows)-1]
	}
	return &QueryResult{
		Path:      absPath,
		Columns:   cols,
		Rows:      outRows,
		RowCount:  len(outRows),
		Truncated: truncated,
		Latest:    latest,
	}, nil
}

func buildReadOnlyURI(absPath string, busyTimeoutMs int) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(ON)")
	q.Add("_pragma", "cache_size(-512)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs))
	u := url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: q.Encode(),
	}
	return u.String()
}

func quoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func listTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(
		ctx,
		"SELECT name FROM sqlite_master WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%' ORDER BY name ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("sqliteinspect: list tables: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	return tables, rows.Err()
}

func querySchema(ctx context.Context, db *sql.DB, table string) ([]Column, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+quoteIdent(table)+")")
	if err != nil {
		return nil, fmt.Errorf("sqliteinspect: query schema: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var cols []Column
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, Column{
			Name:       name,
			Type:       colType,
			NotNull:    notNull != 0,
			PrimaryKey: pk != 0,
		})
	}
	return cols, rows.Err()
}

func queryTableRows(ctx context.Context, db *sql.DB, table string, limit int) (*TableData, error) {
	quoted := quoteIdent(table)
	var totalRows int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoted).Scan(&totalRows); err != nil {
		return nil, fmt.Errorf("sqliteinspect: count rows: %w", err)
	}

	rows, err := db.QueryContext(ctx, "SELECT * FROM "+quoted+" LIMIT ?", limit)
	if err != nil {
		return nil, fmt.Errorf("sqliteinspect: select rows: %w", err)
	}
	defer func() { _ = rows.Close() }()

	headers, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	outRows := make([][]string, 0, min(totalRows, limit))
	rawVals := make([]any, len(headers))
	scanPtrs := make([]any, len(headers))
	for i := range rawVals {
		scanPtrs[i] = &rawVals[i]
	}

	for rows.Next() {
		if err := rows.Scan(scanPtrs...); err != nil {
			return nil, err
		}
		row := make([]string, len(headers))
		for i, v := range rawVals {
			row[i] = formatCell(v)
		}
		outRows = append(outRows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &TableData{
		Headers:   headers,
		Rows:      outRows,
		TotalRows: totalRows,
		Truncated: totalRows > len(outRows),
	}, nil
}

func formatCell(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		if utf8.Valid(x) {
			return string(x)
		}
		return fmt.Sprintf("<blob %dB>", len(x))
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case time.Time:
		return x.Format(time.RFC3339)
	default:
		return fmt.Sprint(x)
	}
}

func normalizeQueryValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case []byte:
		return string(x)
	case int64:
		return float64(x)
	case float64:
		return x
	case string:
		return x
	case bool:
		return x
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	default:
		return fmt.Sprint(x)
	}
}
