package livestream

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	_ "modernc.org/sqlite"
)

const (
	defaultSQLiteMaxRows   = 50
	hardCapSQLiteMaxRows   = 200
	defaultSQLiteTimeoutMS = 1500
	maxSQLiteTimeoutMS     = 3000
	maxSQLiteQueryBytes    = 4096
)

var (
	ErrReadOnlySQLViolation = errors.New("livestream: sqlite.query_ro only permits single read-only queries")
)

func (r *Registry) executeSQLiteQueryRO(ctx context.Context, args map[string]any) (any, error) {
	rawPath, err := argString(args, "path", true)
	if err != nil {
		return nil, err
	}
	if err := validateFileTarget(rawPath, ""); err != nil {
		return nil, err
	}
	absPath, err := filepath.Abs(strings.TrimSpace(rawPath))
	if err != nil {
		return nil, fmt.Errorf("livestream: resolve sqlite path: %w", err)
	}
	if wspath.IsWSLUNC(absPath) {
		return nil, ErrWSLUNCRejected
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("livestream: stat sqlite db: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("livestream: %q is a directory", absPath)
	}

	query, err := argString(args, "query", true)
	if err != nil {
		return nil, err
	}
	cleanQuery, err := validateReadOnlySQL(query)
	if err != nil {
		return nil, err
	}

	maxRows := defaultSQLiteMaxRows
	if n, ok, err := argInt(args, "max_rows"); err != nil {
		return nil, err
	} else if ok && n > 0 {
		maxRows = min(n, hardCapSQLiteMaxRows)
	}
	timeoutMS := defaultSQLiteTimeoutMS
	if ms, ok, err := argInt(args, "timeout_ms"); err != nil {
		return nil, err
	} else if ok && ms > 0 {
		timeoutMS = min(ms, maxSQLiteTimeoutMS)
	}

	qCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()

	dsn := sqliteReadOnlyDSN(absPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("livestream: open sqlite ro: %w", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	rows, err := db.QueryContext(qCtx, cleanQuery)
	if err != nil {
		return nil, fmt.Errorf("livestream: sqlite.query_ro: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("livestream: read sqlite columns: %w", err)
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
			return nil, fmt.Errorf("livestream: scan sqlite row: %w", err)
		}
		rowObj := make(map[string]any, len(cols))
		for i, col := range cols {
			rowObj[col] = normalizeSQLiteValue(rawVals[i])
		}
		outRows = append(outRows, rowObj)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("livestream: iterate sqlite rows: %w", err)
	}

	now := r.now()
	latest := map[string]any{}
	if len(outRows) > 0 {
		latest = outRows[len(outRows)-1]
	}
	return map[string]any{
		"status":     "live",
		"path":       absPath,
		"columns":    cols,
		"rows":       outRows,
		"row_count":  float64(len(outRows)),
		"truncated":  truncated,
		"latest":     latest,
		"updated_at": now.Format("15:04:05"),
	}, nil
}

func sqliteReadOnlyDSN(absPath string) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	u := &url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: "mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(500)",
	}
	return u.String()
}

func validateReadOnlySQL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxSQLiteQueryBytes {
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
	fields := strings.Fields(upper)
	for _, tok := range fields {
		clean := strings.Trim(tok, "(),")
		switch clean {
		case "INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "CREATE",
			"REPLACE", "ATTACH", "DETACH", "VACUUM", "REINDEX", "BEGIN", "COMMIT", "ROLLBACK":
			return "", ErrReadOnlySQLViolation
		}
	}
	return trimmed, nil
}

func normalizeSQLiteValue(v any) any {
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
