package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/domain"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/core/workspace/sessions"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	defaultHarnessSessionsLimit = 50
	maxHarnessSessionsLimit     = 200
)

var defaultDiscoveryHarnesses = []string{"antigravity", "codex", "claude", "pi"}

func (s *Service) ListHarnessSessions(
	ctx context.Context,
	req rpcv1.HarnessSessionsListParams,
) (rpcv1.HarnessSessionsListResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wsID := strings.TrimSpace(req.WorkspaceID)
	wsDir := strings.TrimSpace(req.WorkspaceDir)
	envID := strings.TrimSpace(req.EnvID)
	wslDistro := strings.TrimSpace(req.WSLDistro)
	if wsID != "" && (wsDir == "" || (envID == "" && wslDistro == "")) {
		dbEnv, dbDir := s.lookupWorkspaceMeta(ctx, wsID)
		if envID == "" {
			envID = dbEnv
		}
		if wsDir == "" {
			wsDir = dbDir
		}
	}
	if wsDir == "" {
		return rpcv1.HarnessSessionsListResult{}, fmt.Errorf("%w: workspace_dir or workspace_id is required", ErrInvalidArgument)
	}
	wslDistro = resolveWSLDistro(envID, wslDistro)
	limit := req.Limit
	if limit <= 0 {
		limit = defaultHarnessSessionsLimit
	} else if limit > maxHarnessSessionsLimit {
		limit = maxHarnessSessionsLimit
	}

	targets := resolveDiscoveryHarnesses(req.Agent)
	if len(targets) == 0 {
		return rpcv1.HarnessSessionsListResult{Sessions: []rpcv1.HarnessSessionSummary{}}, nil
	}

	var (
		host   domain.Host
		mapper workspace.PathMapper
		home   string
		envMap map[string]string
	)
	if wslDistro != "" {
		if s.opts.WSLRunningChecker == nil {
			return rpcv1.HarnessSessionsListResult{Sessions: []rpcv1.HarnessSessionSummary{}}, nil
		}
		running, err := s.opts.WSLRunningChecker.IsDistroRunning(ctx, wslDistro)
		if err != nil || !running {
			return rpcv1.HarnessSessionsListResult{Sessions: []rpcv1.HarnessSessionSummary{}}, nil
		}
		host = domain.Host{Distro: wslDistro}
		mapper = wspath.DefaultPathMapper(workspace.Host{
			Kind:   workspace.HostWSL,
			ID:     workspace.HostID(wslDistro),
			Distro: wslDistro,
		})
		if u, ok := wspath.ParseWSLUNC(wsDir); ok && strings.EqualFold(u.Distro, wslDistro) {
			wsDir = u.LinuxPath
		}
		home = resolveExternalWSLHome(wslDistro, wsDir, mapper)
	} else {
		home, _ = os.UserHomeDir()
		envMap = localHarnessDiscoveryEnv()
	}

	existing := s.loadOpenProviderSessionMap(ctx)
	var collected []rpcv1.HarnessSessionSummary
	for _, agent := range targets {
		if ctx.Err() != nil {
			break
		}
		switch agent {
		case "antigravity":
			items := discoverAntigravityWorkspaceSessions(ctx, wsDir, wslDistro, envMap, mapper, host, limit)
			collected = append(collected, items...)
		case "codex", "claude", "pi":
			items := discoverJSONLWorkspaceSessions(agent, wsDir, home, envMap, host, mapper, limit)
			collected = append(collected, items...)
		}
	}

	for i := range collected {
		collected[i].ExistingSessionID = matchOpenProviderSession(
			existing, collected[i].Agent, collected[i].ProviderSessionID, host,
		)
	}

	slices.SortStableFunc(collected, func(a, b rpcv1.HarnessSessionSummary) int {
		ta, tb := parseHarnessTimestamp(a.UpdatedAt), parseHarnessTimestamp(b.UpdatedAt)
		if !ta.Equal(tb) {
			if ta.After(tb) {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.Agent, b.Agent); c != 0 {
			return c
		}
		return strings.Compare(a.ProviderSessionID, b.ProviderSessionID)
	})
	if len(collected) > limit {
		collected = collected[:limit]
	}
	if collected == nil {
		collected = []rpcv1.HarnessSessionSummary{}
	}
	return rpcv1.HarnessSessionsListResult{Sessions: collected}, nil
}

func resolveDiscoveryHarnesses(rawAgent string) []string {
	trimmed := strings.TrimSpace(rawAgent)
	if trimmed == "" {
		return defaultDiscoveryHarnesses
	}
	canon := CanonicalProvider(trimmed)
	switch canon {
	case "antigravity", "codex", "claude", "pi":
		return []string{canon}
	default:
		return nil
	}
}

func localHarnessDiscoveryEnv() map[string]string {
	keys := []string{
		"CODEX_HOME",
		"CLAUDE_CONFIG_DIR",
		"PI_CODING_AGENT_DIR",
		"GEMINI_DIR",
		"USERPROFILE",
		"HOME",
		"LOCALAPPDATA",
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			out[k] = v
		}
	}
	return out
}

func resolveExternalWSLHome(distro, cwd string, mapper workspace.PathMapper) string {
	if h := inferExternalWSLHome(cwd, "", nil); h != "" {
		return h
	}
	if mapper == nil || distro == "" {
		return ""
	}
	homeNative, err := mapper.ToNative("/home")
	if err != nil {
		return ""
	}
	entries, err := os.ReadDir(homeNative)
	if err != nil {
		return ""
	}
	var users []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			users = append(users, e.Name())
		}
	}
	if len(users) == 1 {
		return "/home/" + users[0]
	}
	return ""
}

func discoverJSONLWorkspaceSessions(
	agent, wsDir, home string,
	envMap map[string]string,
	host domain.Host,
	mapper workspace.PathMapper,
	limit int,
) []rpcv1.HarnessSessionSummary {
	var prov domain.Provider
	switch agent {
	case "codex":
		prov = domain.ProviderCodex
	case "claude":
		prov = domain.ProviderClaude
	case "pi":
		prov = domain.ProviderPi
	default:
		return nil
	}
	metas, err := sessions.DiscoverSessionMetas(sessions.Query{
		Host:        host,
		Directory:   wsDir,
		Home:        home,
		Provider:    prov,
		Environment: envMap,
		Resuming:    true,
		PathMapper:  mapper,
	}, limit)
	if err != nil || len(metas) == 0 {
		return nil
	}
	out := make([]rpcv1.HarnessSessionSummary, 0, len(metas))
	for _, m := range metas {
		pid := strings.TrimSpace(m.ID)
		if agent == "pi" && strings.TrimSpace(m.Transcript) != "" {
			pid = strings.TrimSpace(m.Transcript)
		}
		if pid == "" {
			continue
		}
		item := rpcv1.HarnessSessionSummary{
			Agent:             agent,
			ProviderSessionID: pid,
			Title:             strings.TrimSpace(m.Title),
			Preview:           strings.TrimSpace(m.Preview),
			WorkspaceDir:      wsDir,
		}
		if !m.CreatedAt.IsZero() {
			item.CreatedAt = m.CreatedAt.UTC().Format(time.RFC3339Nano)
		}
		if !m.UpdatedAt.IsZero() {
			item.UpdatedAt = m.UpdatedAt.UTC().Format(time.RFC3339Nano)
		}
		out = append(out, item)
	}
	return out
}

func discoverAntigravityWorkspaceSessions(
	ctx context.Context,
	wsDir, wslDistro string,
	envMap map[string]string,
	mapper workspace.PathMapper,
	host domain.Host,
	limit int,
) []rpcv1.HarnessSessionSummary {
	var roots []string
	if wslDistro != "" {
		if runtime.GOOS == "windows" {
			roots = candidateWSLAntigravityRoots(wslDistro, wsDir, "", envMap, mapper)
			roots = append(roots, candidateLocalAntigravityRoots("", localHarnessDiscoveryEnv())...)
		}
	} else {
		roots = candidateLocalAntigravityRoots("", envMap)
	}
	if len(roots) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, limit)
	var out []rpcv1.HarnessSessionSummary
	for _, root := range roots {
		if ctx.Err() != nil || len(out) >= limit {
			break
		}
		dbPath := filepath.Join(root, "conversation_summaries.db")
		info, err := os.Stat(dbPath)
		if err != nil || info.IsDir() {
			continue
		}
		rows, err := queryAntigravitySummaryDB(ctx, dbPath, wspath.IsWSLUNC(dbPath))
		if err != nil {
			continue
		}
		for _, r := range rows {
			if len(out) >= limit {
				break
			}
			cid := strings.TrimSpace(r.id)
			if cid == "" {
				continue
			}
			if _, dup := seen[cid]; dup {
				continue
			}
			if !antigravityWorkspaceURIsMatch(r.workspaceURIs, wsDir, host, wslDistro) {
				continue
			}
			seen[cid] = struct{}{}
			title := cleanHarnessText(r.title, 100)
			preview := cleanHarnessText(r.preview, 180)
			if title == "" && preview != "" {
				title = cleanHarnessText(preview, 80)
			}
			if title == preview {
				preview = ""
			}
			updated := ""
			if !r.updatedAt.IsZero() {
				updated = r.updatedAt.UTC().Format(time.RFC3339Nano)
			}
			out = append(out, rpcv1.HarnessSessionSummary{
				Agent:             "antigravity",
				ProviderSessionID: cid,
				Title:             title,
				Preview:           preview,
				UpdatedAt:         updated,
				MessageCount:      r.stepCount,
				WorkspaceDir:      wsDir,
			})
		}
	}
	return out
}

type agySummaryRow struct {
	id            string
	title         string
	preview       string
	stepCount     int
	updatedAt     time.Time
	workspaceURIs string
}

func queryAntigravitySummaryDB(ctx context.Context, dbPath string, isUNC bool) ([]agySummaryRow, error) {
	rows, err := queryAntigravitySummaryDBWithMode(ctx, dbPath, false)
	if err != nil && isUNC {
		return queryAntigravitySummaryDBWithMode(ctx, dbPath, true)
	}
	return rows, err
}

func queryAntigravitySummaryDBWithMode(ctx context.Context, dbPath string, immutable bool) ([]agySummaryRow, error) {
	db, err := sql.Open("sqlite", buildReadOnlySQLiteURI(dbPath, immutable))
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	sqlRows, err := db.QueryContext(qctx, `
		SELECT conversation_id, title, preview, step_count, last_modified_time, workspace_uris
		FROM conversation_summaries
		WHERE non_top_level = 0
		  AND COALESCE(parent_conversation_id, '') = ''
		  AND killed = 0
		ORDER BY last_modified_time DESC, conversation_id ASC
		LIMIT 500`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sqlRows.Close() }()

	var out []agySummaryRow
	for sqlRows.Next() {
		var r agySummaryRow
		var rawTime any
		if err := sqlRows.Scan(&r.id, &r.title, &r.preview, &r.stepCount, &rawTime, &r.workspaceURIs); err != nil {
			continue
		}
		r.updatedAt = parseAnyTimestamp(rawTime)
		out = append(out, r)
	}
	return out, sqlRows.Err()
}

func buildReadOnlySQLiteURI(absPath string, immutable bool) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(ON)")
	q.Add("_pragma", "busy_timeout(1500)")
	q.Add("_pragma", "temp_store(MEMORY)")
	if immutable {
		q.Set("immutable", "1")
	}
	return (&url.URL{Scheme: "file", Path: slashPath, RawQuery: q.Encode()}).String()
}

func antigravityWorkspaceURIsMatch(rawJSON, targetDir string, host domain.Host, wslDistro string) bool {
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" || trimmed == "[]" {
		return false
	}
	var uris []string
	if err := json.Unmarshal([]byte(trimmed), &uris); err != nil {
		return false
	}
	for _, rawURI := range uris {
		candPath, candDistro, ok := parseFileURIWorkspace(rawURI)
		if !ok {
			continue
		}
		if wslDistro != "" {
			if candDistro != "" && !strings.EqualFold(candDistro, wslDistro) {
				continue
			}
			if host.SamePath(candPath, targetDir) {
				return true
			}
			continue
		}
		if candDistro != "" {
			continue
		}
		if host.SamePath(candPath, targetDir) {
			return true
		}
	}
	return false
}

func parseFileURIWorkspace(rawURI string) (wsPath, wslDistro string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", "", false
	}
	unescaped, err := url.PathUnescape(u.EscapedPath())
	if err != nil {
		unescaped = u.Path
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		unc := `\\` + u.Host + strings.ReplaceAll(unescaped, "/", `\`)
		if parsed, isWSL := wspath.ParseWSLUNC(unc); isWSL {
			return parsed.LinuxPath, parsed.Distro, true
		}
		return unc, "", true
	}
	if len(unescaped) >= 3 && unescaped[0] == '/' && isASCIIAlpha(unescaped[1]) && unescaped[2] == ':' {
		return filepath.Clean(filepath.FromSlash(unescaped[1:])), "", true
	}
	if strings.HasPrefix(unescaped, "//wsl.localhost/") || strings.HasPrefix(unescaped, "//wsl$/") {
		unc := strings.ReplaceAll(unescaped, "/", `\`)
		if parsed, isWSL := wspath.ParseWSLUNC(unc); isWSL {
			return parsed.LinuxPath, parsed.Distro, true
		}
	}
	if unescaped == "" {
		return "", "", false
	}
	return path.Clean(unescaped), "", true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

type openProviderSession struct {
	sessionID string
	provider  string
	pid       string
}

func (s *Service) loadOpenProviderSessionMap(ctx context.Context) []openProviderSession {
	rdb := s.readDB()
	if rdb == nil {
		return nil
	}
	rows, err := rdb.QueryContext(ctx, `
		SELECT id, provider_kind, provider_session_id
		FROM chat_sessions
		WHERE closed_at IS NULL AND COALESCE(provider_session_id, '') <> ''
		ORDER BY updated_at DESC, id ASC`,
	)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []openProviderSession
	for rows.Next() {
		var rec openProviderSession
		if err := rows.Scan(&rec.sessionID, &rec.provider, &rec.pid); err != nil {
			continue
		}
		rec.provider = CanonicalProvider(rec.provider)
		rec.pid = strings.TrimSpace(rec.pid)
		if rec.sessionID != "" && rec.pid != "" {
			out = append(out, rec)
		}
	}
	return out
}

func matchOpenProviderSession(list []openProviderSession, agent, pid string, host domain.Host) string {
	wantProv := CanonicalProvider(agent)
	wantPID := strings.TrimSpace(pid)
	if wantPID == "" {
		return ""
	}
	for _, rec := range list {
		if rec.provider != wantProv {
			continue
		}
		if rec.pid == wantPID {
			return rec.sessionID
		}
		if wantProv == "pi" && host.SamePath(rec.pid, wantPID) {
			return rec.sessionID
		}
	}
	return ""
}

func parseAnyTimestamp(raw any) time.Time {
	switch v := raw.(type) {
	case time.Time:
		return v.UTC()
	case string:
		return parseHarnessTimestamp(v)
	case []byte:
		return parseHarnessTimestamp(string(v))
	default:
		return time.Time{}
	}
}

func parseHarnessTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
	} {
		if ts, err := time.Parse(layout, s); err == nil {
			if ts.Year() <= 1 {
				return time.Time{}
			}
			return ts.UTC()
		}
	}
	return time.Time{}
}

func cleanHarnessText(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if extracted, ok := sessions.ExtractAntigravityUserRequest(s); ok {
		s = extracted
	}
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if maxRunes > 0 && len(runes) > maxRunes {
		return strings.TrimSpace(string(runes[:maxRunes-1])) + "\u2026"
	}
	return s
}
