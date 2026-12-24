package livestream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
)

const (
	defaultGlobMaxFiles = 20
	hardCapGlobMaxFiles = 100
	maxGlobFileBytes    = 512 * 1024
)

func (r *Registry) executeGlobMetrics(args map[string]any) (any, error) {
	rawDir, err := argString(args, "dir", true)
	if err != nil {
		return nil, err
	}
	if err := validateFileTarget(rawDir, ""); err != nil {
		return nil, err
	}
	absDir, err := filepath.Abs(strings.TrimSpace(rawDir))
	if err != nil {
		return nil, fmt.Errorf("livestream: resolve dir: %w", err)
	}
	if wspath.IsWSLUNC(absDir) {
		return nil, ErrWSLUNCRejected
	}
	pattern, err := argString(args, "pattern", false)
	if err != nil {
		return nil, err
	}
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		pattern = "*.json"
	}
	if strings.Contains(pattern, "..") || filepath.IsAbs(pattern) {
		return nil, fmt.Errorf("livestream: invalid glob pattern %q", pattern)
	}
	maxFiles := defaultGlobMaxFiles
	if n, ok, err := argInt(args, "max_files"); err != nil {
		return nil, err
	} else if ok && n > 0 {
		maxFiles = min(n, hardCapGlobMaxFiles)
	}
	fieldsFilter, err := argStringSlice(args, "fields")
	if err != nil {
		return nil, err
	}

	matches, err := filepath.Glob(filepath.Join(absDir, pattern))
	if err != nil {
		return nil, fmt.Errorf("livestream: glob %q: %w", pattern, err)
	}

	type fileMeta struct {
		path    string
		modTime int64
	}
	candidates := make([]fileMeta, 0, len(matches))
	for _, m := range matches {
		fi, serr := os.Stat(m)
		if serr != nil || fi.IsDir() || !fi.Mode().IsRegular() {
			continue
		}
		candidates = append(candidates, fileMeta{path: m, modTime: fi.ModTime().UnixNano()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].modTime != candidates[j].modTime {
			return candidates[i].modTime > candidates[j].modTime
		}
		return candidates[i].path < candidates[j].path
	})
	if len(candidates) > maxFiles {
		candidates = candidates[:maxFiles]
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].modTime != candidates[j].modTime {
			return candidates[i].modTime < candidates[j].modTime
		}
		return candidates[i].path < candidates[j].path
	})

	items := make([]map[string]any, 0, len(candidates))
	labels := make([]any, 0, len(candidates))
	columns := make(map[string][]any)
	for _, c := range candidates {
		obj, ok := readJSONOrLastJSONL(c.path)
		if !ok {
			continue
		}
		if len(fieldsFilter) > 0 {
			obj = filterJSONMetrics(obj, fieldsFilter)
		}
		name := filepath.Base(c.path)
		entry := make(map[string]any, len(obj)+1)
		for k, v := range obj {
			entry[k] = v
		}
		entry["_file"] = name
		items = append(items, entry)
		labels = append(labels, name)
		for k, v := range obj {
			if _, okNum := toFloat64(v); okNum {
				columns[k] = append(columns[k], v)
			}
		}
	}

	latest := map[string]any{}
	if len(items) > 0 {
		latest = items[len(items)-1]
	}
	colsOut := make(map[string]any, len(columns))
	for k, vals := range columns {
		colsOut[k] = vals
	}
	return map[string]any{
		"status":     "live",
		"dir":        absDir,
		"pattern":    pattern,
		"file_count": float64(len(items)),
		"items":      items,
		"labels":     labels,
		"columns":    colsOut,
		"latest":     latest,
		"updated_at": r.now().Format("15:04:05"),
	}, nil
}

func readJSONOrLastJSONL(filePath string) (map[string]any, bool) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxGlobFileBytes))
	if err != nil {
		return nil, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err == nil && obj != nil {
		return obj, true
	}
	lines := bytes.Split(trimmed, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal(line, &row); err == nil && row != nil {
			return row, true
		}
	}
	return nil, false
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
