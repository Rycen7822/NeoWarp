package livestream

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
)

const (
	defaultSQLiteMaxRows   = 50
	hardCapSQLiteMaxRows   = 200
	defaultSQLiteTimeoutMS = 1500
	maxSQLiteTimeoutMS     = 3000
	maxSQLiteQueryBytes    = 4096
)

var (
	ErrReadOnlySQLViolation   = errors.New("livestream: sqlite.query_ro only permits single read-only queries")
	ErrSQLiteQueryUnavailable = errors.New("livestream: sqlite.query_ro handler unavailable")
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

	if r.sqliteQueryRO == nil {
		return nil, ErrSQLiteQueryUnavailable
	}
	qCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()

	res, err := r.sqliteQueryRO(qCtx, absPath, cleanQuery, maxRows, timeoutMS)
	if err != nil {
		return nil, fmt.Errorf("livestream: sqlite.query_ro: %w", err)
	}
	if res.Path == "" {
		res.Path = absPath
	}
	if res.Latest == nil {
		res.Latest = map[string]any{}
		if len(res.Rows) > 0 {
			res.Latest = res.Rows[len(res.Rows)-1]
		}
	}
	rowCount := res.RowCount
	if rowCount == 0 && len(res.Rows) > 0 {
		rowCount = len(res.Rows)
	}
	now := r.now()
	return map[string]any{
		"status":     "live",
		"path":       res.Path,
		"columns":    res.Columns,
		"rows":       res.Rows,
		"row_count":  float64(rowCount),
		"truncated":  res.Truncated,
		"latest":     res.Latest,
		"updated_at": now.Format("15:04:05"),
	}, nil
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
