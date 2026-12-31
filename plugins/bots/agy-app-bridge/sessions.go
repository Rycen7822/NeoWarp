package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	defaultSessionLimit   = 20
	maxSessionLimit       = 100
	defaultTailLimit      = 10
	maxTailLimit          = 50
	defaultTailItemChars  = 4000
	formalOutputMaxChars  = 32768
	maxTailItemChars      = 32768
	sidecarQueryWaitLimit = 2500 * time.Millisecond
)

type sessionSummary struct {
	ConversationID   string   `json:"conversation_id"`
	Title            string   `json:"title"`
	Status           string   `json:"status"`
	NotFullyIdle     bool     `json:"not_fully_idle"`
	Killed           bool     `json:"killed,omitempty"`
	StepCount        int      `json:"step_count"`
	LastModifiedTime string   `json:"last_modified_time"`
	IdleSeconds      int64    `json:"idle_seconds"`
	WorkspaceURIs    []string `json:"workspace_uris,omitempty"`
	Source           string   `json:"source,omitempty"`
	Preview          string   `json:"preview,omitempty"`
}

type sessionQuery struct {
	ActiveOnly        bool
	RunningOnly       bool
	WorkspaceContains string
	Limit             int
}

type sessionsResult struct {
	TargetID  string           `json:"target_id"`
	ServerNow string           `json:"server_now"`
	Sessions  []sessionSummary `json:"sessions"`
}

type transcriptItem struct {
	StepIndex  int      `json:"step_index,omitempty"`
	Source     string   `json:"source,omitempty"`
	Type       string   `json:"type,omitempty"`
	Status     string   `json:"status,omitempty"`
	CreatedAt  string   `json:"created_at,omitempty"`
	Model      string   `json:"model,omitempty"`
	Content    string   `json:"content,omitempty"`
	Truncated  bool     `json:"truncated,omitempty"`
	TotalChars int      `json:"total_chars,omitempty"`
	ToolCalls  []string `json:"tool_calls,omitempty"`
}

func querySessions(ctx context.Context, dataDir string, t targetEnv, q sessionQuery) (sessionsResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultSessionLimit
	}
	if limit > maxSessionLimit {
		limit = maxSessionLimit
	}
	now := time.Now().UTC()

	var raw []sessionSummary
	var err error
	if t.Kind == targetKindWSL {
		if resp, ok := querySessionsViaSidecar(ctx, dataDir, t.Key, maxSessionLimit); ok {
			raw = resp
		} else {
			raw, err = querySessionsFromSnapshotCopy(ctx, dataDir, t.AntigravityDataDir, maxSessionLimit)
		}
	} else {
		raw, err = querySessionsSQLite(ctx, filepath.Join(t.AntigravityDataDir, "conversation_summaries.db"), maxSessionLimit)
	}
	if err != nil {
		return sessionsResult{}, err
	}

	wsFilter := strings.ToLower(strings.TrimSpace(q.WorkspaceContains))
	filtered := make([]sessionSummary, 0, min(limit, len(raw)))
	for _, s := range raw {
		if ts, ok := parseFlexibleTime(s.LastModifiedTime); ok {
			idle := int64(now.Sub(ts).Seconds())
			if idle < 0 {
				idle = 0
			}
			s.IdleSeconds = idle
		}
		isRunning := s.NotFullyIdle || strings.Contains(strings.ToUpper(s.Status), "RUNNING")
		if q.RunningOnly && !isRunning {
			continue
		}
		if q.ActiveOnly && s.Killed {
			continue
		}
		if wsFilter != "" && !matchesWorkspaceFilter(s.WorkspaceURIs, wsFilter) {
			continue
		}
		filtered = append(filtered, s)
		if len(filtered) >= limit {
			break
		}
	}
	return sessionsResult{
		TargetID:  t.ID,
		ServerNow: now.Format(time.RFC3339),
		Sessions:  filtered,
	}, nil
}

func querySessionsSQLite(ctx context.Context, dbPath string, limit int) ([]sessionSummary, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("conversation_summaries.db unavailable: %w", err)
	}
	if limit <= 0 || limit > maxSessionLimit*2 {
		limit = maxSessionLimit
	}
	db, err := sql.Open("sqlite", sqliteReadOnlyDSN(dbPath))
	if err != nil {
		return nil, err
	}
	defer func() {
		shrinkCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, _ = db.ExecContext(shrinkCtx, "PRAGMA shrink_memory;")
		cancel()
		_ = db.Close()
	}()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)

	rows, err := db.QueryContext(ctx, `
		SELECT conversation_id, title, status, not_fully_idle, killed,
		       step_count, last_modified_time, workspace_uris, source, preview
		FROM conversation_summaries
		ORDER BY last_modified_time DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []sessionSummary
	for rows.Next() {
		var (
			id, title, status, modTime, urisJSON, src, preview string
			notIdle, killed                                    any
			steps                                              int
		)
		if err := rows.Scan(&id, &title, &status, &notIdle, &killed, &steps, &modTime, &urisJSON, &src, &preview); err != nil {
			return nil, err
		}
		var uris []string
		if strings.TrimSpace(urisJSON) != "" {
			_ = json.Unmarshal([]byte(urisJSON), &uris)
		}
		out = append(out, sessionSummary{
			ConversationID:   strings.TrimSpace(id),
			Title:            title,
			Status:           status,
			NotFullyIdle:     parseSQLiteBool(notIdle),
			Killed:           parseSQLiteBool(killed),
			StepCount:        steps,
			LastModifiedTime: modTime,
			WorkspaceURIs:    uris,
			Source:           src,
			Preview:          truncateRunes(preview, 300),
		})
	}
	return out, rows.Err()
}

func sqliteReadOnlyDSN(dbPath string) string {
	slashed := filepath.ToSlash(filepath.Clean(dbPath))
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := url.URL{Scheme: "file", Path: slashed}
	return u.String() + "?mode=ro&_pragma=busy_timeout(2000)&_pragma=cache_size(-2048)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(0)"
}

func querySessionsViaSidecar(ctx context.Context, dataDir, targetKey string, limit int) ([]sessionSummary, bool) {
	hb, err := readHeartbeat(dataDir, targetKey)
	if err != nil || hb.UpdatedAtTime == nil || time.Since(*hb.UpdatedAtTime) > heartbeatFreshness {
		return nil, false
	}
	qp := dataDirQueuePaths(dataDir, targetKey)
	_ = os.Remove(qp.sessionsResp)
	reqDoc := map[string]any{"limit": limit, "requested_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if err := writeJSONAtomic(qp.sessionsReq, reqDoc, 0o600); err != nil {
		return nil, false
	}
	var sessions []sessionSummary
	ok, err := pollUntil(ctx, sidecarQueryWaitLimit, 60*time.Millisecond, func() (bool, error) {
		raw, rerr := os.ReadFile(qp.sessionsResp)
		if rerr != nil {
			return false, nil
		}
		var doc struct {
			Sessions []sessionSummary `json:"sessions"`
			Error    string           `json:"error"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.Error != "" {
			return false, errors.New("sidecar sessions query failed")
		}
		sessions = doc.Sessions
		return true, nil
	})
	if err != nil || !ok {
		return nil, false
	}
	return sessions, true
}

func querySessionsFromSnapshotCopy(ctx context.Context, dataDir, agyDataDir string, limit int) ([]sessionSummary, error) {
	srcDB := filepath.Join(agyDataDir, "conversation_summaries.db")
	if _, err := os.Stat(srcDB); err != nil {
		return nil, fmt.Errorf("WSL conversation_summaries.db unavailable: %w", err)
	}
	tmpRoot := filepath.Join(queueRoot(dataDir), "tmp")
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return nil, err
	}
	snapDir, err := os.MkdirTemp(tmpRoot, "snap-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(snapDir) }()

	dstDB := filepath.Join(snapDir, "conversation_summaries.db")
	if err := copyFilePlain(srcDB, dstDB); err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, serr := os.Stat(srcDB + suffix); serr == nil {
			_ = copyFilePlain(srcDB+suffix, dstDB+suffix)
		}
	}
	return querySessionsSQLite(ctx, dstDB, limit)
}

func copyFilePlain(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	closeErr := out.Close()
	if cpErr != nil {
		return cpErr
	}
	return closeErr
}

type rawTranscriptRecord struct {
	raw       map[string]any
	stepIndex int
	hasStep   bool
}

func readTranscriptTail(t targetEnv, convID string, limit, maxChars int) ([]transcriptItem, error) {
	cleanID, err := validateConversationID(convID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = defaultTailLimit
	}
	if limit > maxTailLimit {
		limit = maxTailLimit
	}
	explicitMaxChars := maxChars > 0
	if maxChars <= 0 {
		maxChars = defaultTailItemChars
	}
	if maxChars > maxTailItemChars {
		maxChars = maxTailItemChars
	}
	if strings.TrimSpace(t.AntigravityDataDir) == "" {
		return nil, errors.New("target antigravity data directory unavailable")
	}

	logsDir := filepath.Join(t.AntigravityDataDir, "brain", cleanID, ".system_generated", "logs")
	compactPath := resolveTranscriptFile(logsDir, "transcript.jsonl", "transcript")
	fullPath := resolveTranscriptFile(logsDir, "transcript_full.jsonl", "transcript_full")

	primaryPath := compactPath
	usedFullPrimary := false
	if primaryPath == "" {
		primaryPath = fullPath
		usedFullPrimary = true
	}
	if primaryPath == "" {
		return nil, fmt.Errorf("open transcript: %w", os.ErrNotExist)
	}

	records, err := readTailJSONLRecords(primaryPath, limit)
	if err != nil {
		return nil, fmt.Errorf("open transcript: %w", err)
	}

	if !usedFullPrimary && fullPath != "" {
		needSteps := make(map[int]struct{})
		for _, rec := range records {
			if rec.hasStep && entryNeedsFullContent(rec.raw) {
				needSteps[rec.stepIndex] = struct{}{}
			}
		}
		if len(needSteps) > 0 {
			fullByStep := loadFullContentByStep(fullPath, needSteps)
			for i := range records {
				if !records[i].hasStep {
					continue
				}
				if fullContent, ok := fullByStep[records[i].stepIndex]; ok {
					records[i].raw["content"] = fullContent
					delete(records[i].raw, "truncated_fields")
				}
			}
		}
	}

	items := make([]transcriptItem, 0, len(records))
	for _, rec := range records {
		capChars := maxChars
		if !explicitMaxChars && isFormalOutputEntry(rec.raw) {
			capChars = formalOutputMaxChars
		}
		items = append(items, parseTranscriptEntry(rec.raw, capChars))
	}
	return items, nil
}

func resolveTranscriptFile(logsDir, filename, chunkKind string) string {
	direct := filepath.Join(logsDir, filename)
	if info, err := os.Stat(direct); err == nil && !info.IsDir() {
		return direct
	}
	chunksDir := filepath.Join(logsDir, "chunks", chunkKind)
	entries, err := os.ReadDir(chunksDir)
	if err != nil {
		return ""
	}
	var latest string
	var latestMod time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".jsonl") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		if latest == "" || info.ModTime().After(latestMod) || (info.ModTime().Equal(latestMod) && e.Name() > filepath.Base(latest)) {
			latest = filepath.Join(chunksDir, e.Name())
			latestMod = info.ModTime()
		}
	}
	return latest
}

func scanFileTailWindows(
	filePath string,
	windows []int64,
	onWindowStart func(),
	onLine func([]byte),
	done func() bool,
) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	for _, win := range windows {
		offset := int64(0)
		if win > 0 && win < size {
			offset = size - win
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		reader := bufio.NewReaderSize(f, 64*1024)
		if offset > 0 {
			if _, err := reader.ReadBytes('\n'); err != nil && !errors.Is(err, io.EOF) {
				return err
			}
		}
		if onWindowStart != nil {
			onWindowStart()
		}
		for {
			lineBytes, rerr := reader.ReadBytes('\n')
			if len(lineBytes) > 0 {
				onLine(lineBytes)
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				return rerr
			}
		}
		if done() || offset == 0 {
			return nil
		}
	}
	return nil
}

func readTailJSONLRecords(filePath string, limit int) ([]rawTranscriptRecord, error) {
	windows := []int64{512 * 1024, 2 * 1024 * 1024, 8 * 1024 * 1024, 0}
	var ring []rawTranscriptRecord
	err := scanFileTailWindows(
		filePath,
		windows,
		func() { ring = make([]rawTranscriptRecord, 0, limit) },
		func(lineBytes []byte) {
			line := strings.TrimSpace(string(lineBytes))
			if line == "" {
				return
			}
			var raw map[string]any
			if json.Unmarshal([]byte(line), &raw) != nil {
				return
			}
			rec := rawTranscriptRecord{raw: raw}
			if idx, ok := raw["step_index"].(float64); ok {
				rec.stepIndex = int(idx)
				rec.hasStep = true
			}
			if len(ring) < limit {
				ring = append(ring, rec)
			} else {
				copy(ring, ring[1:])
				ring[len(ring)-1] = rec
			}
		},
		func() bool { return len(ring) >= limit },
	)
	if err != nil {
		return nil, err
	}
	return ring, nil
}

func entryNeedsFullContent(raw map[string]any) bool {
	if tf, ok := raw["truncated_fields"].([]any); ok && len(tf) > 0 {
		for _, field := range tf {
			if strings.EqualFold(strings.TrimSpace(strVal(field)), "content") {
				return true
			}
		}
	}
	content := strVal(raw["content"])
	return strings.Contains(content, "<truncated ")
}

func isFormalOutputEntry(raw map[string]any) bool {
	typ := strings.ToUpper(strings.TrimSpace(strVal(raw["type"])))
	switch typ {
	case "PLANNER_RESPONSE", "NOTIFY_USER", "USER_INPUT":
		return true
	}
	src := strings.ToUpper(strings.TrimSpace(strVal(raw["source"])))
	return src == "USER"
}

func loadFullContentByStep(fullPath string, want map[int]struct{}) map[int]string {
	windows := []int64{2 * 1024 * 1024, 8 * 1024 * 1024, 32 * 1024 * 1024, 0}
	found := make(map[int]string, len(want))
	_ = scanFileTailWindows(
		fullPath,
		windows,
		nil,
		func(lineBytes []byte) {
			if step, content, ok := extractStepContent(lineBytes, want); ok {
				found[step] = content
			}
		},
		func() bool { return len(found) >= len(want) },
	)
	return found
}

func extractStepContent(lineBytes []byte, want map[int]struct{}) (int, string, bool) {
	var probe struct {
		StepIndex *int   `json:"step_index"`
		Content   string `json:"content"`
	}
	if json.Unmarshal(lineBytes, &probe) != nil || probe.StepIndex == nil {
		return 0, "", false
	}
	if _, needed := want[*probe.StepIndex]; !needed {
		return 0, "", false
	}
	return *probe.StepIndex, probe.Content, true
}

func parseTranscriptEntry(raw map[string]any, maxChars int) transcriptItem {
	rawContent := strVal(raw["content"])
	content, truncated, totalChars := foldContentRunes(rawContent, maxChars)
	item := transcriptItem{
		Source:    strVal(raw["source"]),
		Type:      strVal(raw["type"]),
		Status:    strVal(raw["status"]),
		CreatedAt: strVal(raw["created_at"]),
		Model:     strVal(raw["model"]),
		Content:   content,
		Truncated: truncated,
	}
	if truncated {
		item.TotalChars = totalChars
	}
	if idx, ok := raw["step_index"].(float64); ok {
		item.StepIndex = int(idx)
	}
	if calls, ok := raw["tool_calls"].([]any); ok {
		for _, c := range calls {
			if m, ok := c.(map[string]any); ok {
				if name := strVal(m["name"]); name != "" {
					item.ToolCalls = append(item.ToolCalls, name)
				}
			}
		}
	}
	return item
}

func foldContentRunes(s string, maxRunes int) (string, bool, int) {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s, false, 0
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s, false, 0
	}
	return fmt.Sprintf("%s\n... [folded: showing %d of %d chars]", string(r[:maxRunes]), maxRunes, len(r)), true, len(r)
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func parseSQLiteBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case float64:
		return x != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "1" || s == "true"
	default:
		return false
	}
}

func matchesWorkspaceFilter(uris []string, needle string) bool {
	for _, u := range uris {
		decoded, _ := url.PathUnescape(u)
		if strings.Contains(strings.ToLower(u), needle) || strings.Contains(strings.ToLower(decoded), needle) {
			return true
		}
	}
	return false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}
