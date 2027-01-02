package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/domain"
	"github.com/Rycen7822/NeoWarp/core/workspace"
)

const (
	// MaxHeaderBytes is the strict upper bound on bytes read per candidate file
	// during bounded provider discovery (128 KiB).
	MaxHeaderBytes = 128 << 10
	// MaxHeaderLines is the strict upper bound on JSONL lines inspected per
	// candidate file during bounded provider discovery (64 lines).
	MaxHeaderLines = 64
	// MaxDiscoveryEntries caps total directory entries visited per discovery query.
	MaxDiscoveryEntries = 4096
	// ClockSkewTolerance is the 2-second grace window on mtime/creation timestamps.
	ClockSkewTolerance = 2 * time.Second
)

var (
	ErrDiscoveryLimitExceeded = errors.New("sessions: CLI session directory exceeds bounded identity lookup")
	ErrInvalidStoreRoot       = errors.New("sessions: CLI data directory is not an absolute path")
	ErrHeaderUnresolved       = errors.New("sessions: partial or corrupt provider metadata header")
	ErrUnsupportedProvider    = errors.New("sessions: provider does not support transcript lookup")
)

// Query describes a bounded provider identity discovery request.
type Query struct {
	Host        domain.Host
	Directory   string
	Home        string
	Provider    domain.Provider
	Environment map[string]string
	StartedAt   time.Time
	Resuming    bool

	// PathMapper optionally maps host-domain paths to local OS paths for reading.
	// When nil, local hosts use native paths and WSL hosts map to \\wsl.localhost\<distro>\...
	PathMapper workspace.PathMapper
	// Now optionally overrides wall clock for Codex YYYY/MM/DD folder scoping.
	Now func() time.Time
	// WindowsLocal optionally overrides runtime.GOOS=="windows" && Host.IsLocal() in tests.
	WindowsLocal *bool
}

func (q Query) SameStore(other Query) bool {
	return q.Host == other.Host &&
		q.Provider == other.Provider &&
		q.Host.SamePath(q.StoreRoot(), other.StoreRoot())
}

// StoreRoot resolves the provider session store root in the host's path domain
// (Codex/Claude/Pi/Hermes env overrides or defaults; empty for Custom).
func (q Query) StoreRoot() string {
	var envVar, defRel string
	switch q.Provider {
	case domain.ProviderCodex:
		envVar, defRel = "CODEX_HOME", ".codex"
	case domain.ProviderClaude:
		envVar, defRel = "CLAUDE_CONFIG_DIR", ".claude"
	case domain.ProviderPi:
		envVar, defRel = "PI_CODING_AGENT_DIR", ".pi/agent"
	case domain.ProviderHermes:
		envVar, defRel = "HERMES_HOME", ".hermes"
	default:
		return ""
	}

	base, hasEnv := q.Environment[envVar]
	if !hasEnv || strings.TrimSpace(base) == "" {
		base = q.defaultBase(defRel)
	}

	if strings.HasPrefix(base, "~") {
		rest := strings.TrimLeft(strings.TrimPrefix(base, "~"), `/\`)
		if rest == "" {
			base = q.Home
		} else {
			base = joinSlash(q.Home, rest)
		}
	} else if !isAbsoluteHostPath(base) {
		base = joinSlash(q.Directory, base)
	}

	switch q.Provider {
	case domain.ProviderClaude:
		return joinSlash(base, "projects")
	case domain.ProviderPi:
		trimmed := strings.TrimRight(base, `/\`)
		slash := strings.ReplaceAll(trimmed, `\`, "/")
		if path.Base(slash) == "sessions" {
			return base
		}
		return joinSlash(base, "sessions")
	case domain.ProviderHermes:
		return joinSlash(base, "terminal-sessions")
	default:
		return joinSlash(base, "sessions")
	}
}

func (q Query) defaultBase(defRel string) string {
	if q.isWindowsLocal() && q.Provider == domain.ProviderHermes {
		if appData := strings.TrimSpace(q.Environment["LOCALAPPDATA"]); appData != "" {
			cand := joinSlash(appData, "hermes")
			if native, err := q.nativePath(cand); err == nil && isExistingDir(native) {
				return cand
			}
		}
		local := joinSlash(q.Home, "AppData/Local/hermes")
		if native, err := q.nativePath(local); err == nil && isExistingDir(native) {
			return local
		}
	}
	return joinSlash(q.Home, defRel)
}

func (q Query) isWindowsLocal() bool {
	if q.WindowsLocal != nil {
		return *q.WindowsLocal
	}
	return runtime.GOOS == "windows" && q.Host.IsLocal()
}

func (q Query) nativePath(hostPath string) (string, error) {
	if q.PathMapper != nil {
		return q.PathMapper.ToNative(hostPath)
	}
	return defaultNativePath(q.Host, hostPath)
}

// DiscoverCandidates scans the provider store root within MaxHeaderBytes (128 KiB),
// MaxHeaderLines (64), and MaxDiscoveryEntries (4096).
func DiscoverCandidates(q Query) ([]domain.Identity, error) {
	if q.Provider == domain.ProviderCustom || !q.Provider.Valid() {
		return nil, nil
	}
	root := q.StoreRoot()
	nativeRoot, err := q.nativePath(root)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidStoreRoot, err)
	}

	scopes := discoveryScopes(q, nativeRoot)
	var result []domain.Identity
	visited := 0
	startedCutoff := time.Time{}
	if !q.StartedAt.IsZero() {
		startedCutoff = q.StartedAt.Add(-ClockSkewTolerance)
	}

	for _, scope := range scopes {
		if _, err := os.Stat(scope); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		maxDepth := 1
		switch {
		case q.Provider == domain.ProviderCodex && q.Resuming:
			maxDepth = 4
		case q.Provider == domain.ProviderPi:
			maxDepth = 2
		}

		walkErr := filepath.WalkDir(scope, func(entryPath string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			visited++
			if visited > MaxDiscoveryEntries {
				return ErrDiscoveryLimitExceeded
			}
			rel, err := filepath.Rel(scope, entryPath)
			if err != nil {
				return err
			}
			depth := 0
			if rel != "." {
				depth = strings.Count(filepath.ToSlash(rel), "/") + 1
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if depth >= maxDepth {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if q.Provider != domain.ProviderHermes &&
				!strings.EqualFold(filepath.Ext(entryPath), ".jsonl") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !startedCutoff.IsZero() && info.ModTime().Before(startedCutoff) {
				return nil
			}

			hdr, found, err := readBoundedHeader(entryPath, q.Provider)
			if err != nil {
				return err
			}
			if !found {
				return nil
			}
			if (!q.Resuming || q.Provider == domain.ProviderHermes) &&
				!startedCutoff.IsZero() && hdr.created.Before(startedCutoff) {
				return nil
			}
			if !q.Host.SamePath(hdr.cwd, q.Directory) {
				return nil
			}

			var transcript string
			if q.Provider != domain.ProviderHermes {
				relRoot, err := filepath.Rel(nativeRoot, entryPath)
				if err != nil {
					return err
				}
				transcript = joinSlash(root, filepath.ToSlash(relRoot))
			}
			result = append(result, domain.Identity{
				ID:         hdr.id,
				Transcript: transcript,
			})
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	}

	return result, nil
}

// ResolveDiscoveredIdentity runs bounded discovery and resolves want via
// domain.ResolveIdentity, failing with ErrIdentityMissing/ErrAmbiguousIdentity (never latest).
func ResolveDiscoveredIdentity(want domain.Identity, q Query) (domain.Identity, error) {
	candidates, err := DiscoverCandidates(q)
	if err != nil {
		return domain.Identity{}, err
	}
	return domain.ResolveIdentity(want, candidates, q.Provider, q.Host)
}

// DiscoverSingleUnbound finds the unique unbound candidate excluding bound sessions;
// zero returns ErrIdentityMissing and >1 returns ErrAmbiguousIdentity (never latest).
func DiscoverSingleUnbound(q Query, bound []domain.Identity) (domain.Identity, error) {
	candidates, err := DiscoverCandidates(q)
	if err != nil {
		return domain.Identity{}, err
	}
	var unique []domain.Identity
	for _, cand := range candidates {
		isBound := false
		for _, b := range bound {
			if b.SameSession(cand, q.Provider, q.Host) {
				isBound = true
				break
			}
		}
		if isBound || slices.Contains(unique, cand) {
			continue
		}
		unique = append(unique, cand)
	}
	switch len(unique) {
	case 0:
		return domain.Identity{}, domain.ErrIdentityMissing
	case 1:
		return unique[0], nil
	default:
		return domain.Identity{}, fmt.Errorf(
			"%w: %d unbound candidates found",
			domain.ErrAmbiguousIdentity, len(unique),
		)
	}
}

// LocateTranscript resolves the host-domain transcript path for Codex/Claude/Pi,
// normalizing existing paths or discovering uniquely (legacy short Pi ID prefix allowed).
func LocateTranscript(q Query, identity domain.Identity) (string, error) {
	if q.Provider != domain.ProviderCodex &&
		q.Provider != domain.ProviderClaude &&
		q.Provider != domain.ProviderPi {
		return "", fmt.Errorf("%w: %s", ErrUnsupportedProvider, q.Provider)
	}
	if strings.TrimSpace(identity.Transcript) != "" {
		return resolveSessionPath(q, identity.Transcript), nil
	}
	if strings.TrimSpace(identity.ID) == "" {
		return "", domain.ErrIdentityMissing
	}

	lookup := q
	lookup.Resuming = true
	lookup.StartedAt = time.Time{}

	candidates, err := DiscoverCandidates(lookup)
	if err != nil {
		return "", err
	}

	resolved, err := domain.ResolveIdentity(identity, candidates, lookup.Provider, lookup.Host)
	if err == nil {
		if resolved.Transcript == "" {
			return "", domain.ErrIdentityMissing
		}
		return resolved.Transcript, nil
	}
	if errors.Is(err, domain.ErrAmbiguousIdentity) {
		return "", err
	}

	if lookup.Provider == domain.ProviderPi {
		var matched *domain.Identity
		for i := range candidates {
			c := candidates[i]
			if !strings.HasPrefix(c.ID, identity.ID) {
				continue
			}
			if matched != nil {
				if *matched == c {
					continue
				}
				return "", fmt.Errorf(
					"%w: ambiguous Pi short session ID %q",
					domain.ErrAmbiguousIdentity, identity.ID,
				)
			}
			cp := c
			matched = &cp
		}
		if matched != nil && matched.Transcript != "" {
			return matched.Transcript, nil
		}
	}

	return "", domain.ErrIdentityMissing
}

type parsedHeader struct {
	id      string
	cwd     string
	created time.Time
}

type rawJSONLHeader struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	CWD       string          `json:"cwd"`
	Timestamp string          `json:"timestamp"`
	ClaudeID  string          `json:"sessionId"`
	Payload   *rawCodexHeader `json:"payload"`
}

type rawCodexHeader struct {
	ID        string `json:"id"`
	CWD       string `json:"cwd"`
	Timestamp string `json:"timestamp"`
}

type rawHermesHeader struct {
	SessionID string   `json:"session_id"`
	CWD       string   `json:"cwd"`
	TS        *float64 `json:"ts"`
}

func readBoundedHeader(filePath string, prov domain.Provider) (parsedHeader, bool, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return parsedHeader{}, false, err
	}
	defer f.Close()

	lr := &io.LimitedReader{R: f, N: MaxHeaderBytes}

	if prov == domain.ProviderHermes {
		raw, err := io.ReadAll(lr)
		if err != nil {
			return parsedHeader{}, false, err
		}
		var h rawHermesHeader
		if err := json.Unmarshal(raw, &h); err != nil {
			return parsedHeader{}, false, fmt.Errorf("%w: %v", ErrHeaderUnresolved, err)
		}
		if h.SessionID == "" || h.CWD == "" || h.TS == nil {
			return parsedHeader{}, false, fmt.Errorf("%w: incomplete hermes header", ErrHeaderUnresolved)
		}
		return parsedHeader{
			id:      h.SessionID,
			cwd:     h.CWD,
			created: time.UnixMilli(int64(*h.TS * 1000.0)).UTC(),
		}, true, nil
	}

	reader := bufio.NewReaderSize(lr, 32<<10)
	for lineIdx := 0; lineIdx < MaxHeaderLines; lineIdx++ {
		line, readErr := reader.ReadBytes('\n')
		if len(line) == 0 && errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return parsedHeader{}, false, readErr
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			if errors.Is(readErr, io.EOF) {
				break
			}
			continue
		}
		var hdr rawJSONLHeader
		if err := json.Unmarshal(trimmed, &hdr); err != nil {
			return parsedHeader{}, false, fmt.Errorf("%w: %v", ErrHeaderUnresolved, err)
		}
		if id, cwd, rawTS, ok := extractJSONLHeader(prov, hdr); ok {
			ts, err := time.Parse(time.RFC3339Nano, rawTS)
			if err != nil {
				return parsedHeader{}, false, fmt.Errorf("%w: %v", ErrHeaderUnresolved, err)
			}
			return parsedHeader{id: id, cwd: cwd, created: ts.UTC()}, true, nil
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	return parsedHeader{}, false, nil
}

func extractJSONLHeader(prov domain.Provider, hdr rawJSONLHeader) (id, cwd, rawTS string, ok bool) {
	switch prov {
	case domain.ProviderCodex:
		if hdr.Type == "session_meta" && hdr.Payload != nil {
			id, cwd, rawTS = hdr.Payload.ID, hdr.Payload.CWD, hdr.Payload.Timestamp
		}
	case domain.ProviderClaude:
		id, cwd, rawTS = hdr.ClaudeID, hdr.CWD, hdr.Timestamp
	case domain.ProviderPi:
		if hdr.Type == "session" {
			id, cwd, rawTS = hdr.ID, hdr.CWD, hdr.Timestamp
		}
	}
	return id, cwd, rawTS, id != "" && cwd != "" && rawTS != ""
}

func discoveryScopes(q Query, nativeRoot string) []string {
	switch q.Provider {
	case domain.ProviderCodex:
		if !q.Resuming {
			nowFn := q.Now
			if nowFn == nil {
				nowFn = func() time.Time { return time.Now().UTC() }
			}
			today := nowFn().UTC()
			days := []time.Time{
				today.AddDate(0, 0, -1),
				today,
				today.AddDate(0, 0, 1),
			}
			out := make([]string, 0, 3)
			for _, d := range days {
				out = append(out, filepath.Join(nativeRoot, d.Format("2006"), d.Format("01"), d.Format("02")))
			}
			return out
		}
		return []string{nativeRoot}
	case domain.ProviderClaude:
		dir := strings.TrimRight(strings.ReplaceAll(q.Directory, `\`, "/"), "/")
		var b strings.Builder
		b.Grow(len(dir))
		for _, r := range dir {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
			} else {
				b.WriteByte('-')
			}
		}
		return []string{filepath.Join(nativeRoot, b.String())}
	case domain.ProviderPi:
		trimmed := strings.TrimRight(q.Directory, `/\`)
		trimmed = strings.TrimLeft(trimmed, `/\`)
		replacer := strings.NewReplacer("/", "-", `\`, "-", ":", "-")
		piProj := filepath.Join(nativeRoot, "--"+replacer.Replace(trimmed)+"--")
		if isExistingDir(piProj) {
			return []string{piProj}
		}
		return []string{nativeRoot}
	case domain.ProviderHermes:
		return []string{nativeRoot}
	default:
		return nil
	}
}

func resolveSessionPath(q Query, p string) string {
	if isAbsoluteHostPath(p) {
		return p
	}
	if tail, ok := strings.CutPrefix(p, "~/"); ok {
		return joinSlash(q.Home, tail)
	}
	return joinSlash(q.Directory, p)
}

func defaultNativePath(host domain.Host, hostPath string) (string, error) {
	if !isAbsoluteHostPath(hostPath) {
		return "", fmt.Errorf("path %q is not absolute", hostPath)
	}
	if host.IsLocal() {
		return filepath.FromSlash(hostPath), nil
	}
	if !strings.HasPrefix(hostPath, "/") {
		return "", fmt.Errorf("WSL path %q must be a Linux absolute path", hostPath)
	}
	trimmed := strings.TrimPrefix(hostPath, "/")
	if trimmed == "" {
		return `\\wsl.localhost\` + host.Distro, nil
	}
	return `\\wsl.localhost\` + host.Distro + `\` + strings.ReplaceAll(trimmed, "/", `\`), nil
}

func joinSlash(base, child string) string {
	trimmed := strings.TrimRight(base, `/\`)
	child = strings.TrimLeft(child, `/\`)
	if trimmed == "" {
		return "/" + child
	}
	return trimmed + "/" + child
}

func isAbsoluteHostPath(p string) bool {
	if p == "" {
		return false
	}
	switch workspace.ClassifyPath(p) {
	case workspace.PathLinux, workspace.PathWindowsNative,
		workspace.PathWindowsUNC, workspace.PathWindowsExtendedUNC:
		return true
	default:
		return false
	}
}

func isExistingDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

type SessionMeta struct {
	ID         string
	Transcript string
	NativePath string
	CWD        string
	Title      string
	Preview    string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func DiscoverSessionMetas(q Query, limit int) ([]SessionMeta, error) {
	if q.Provider != domain.ProviderCodex &&
		q.Provider != domain.ProviderClaude &&
		q.Provider != domain.ProviderPi {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q.Resuming = true
	q.StartedAt = time.Time{}

	root := q.StoreRoot()
	nativeRoot, err := q.nativePath(root)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidStoreRoot, err)
	}

	type rawCandidate struct {
		nativePath string
		modTime    time.Time
	}
	var files []rawCandidate
	visited := 0
	for _, scope := range discoveryScopes(q, nativeRoot) {
		if _, err := os.Stat(scope); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			continue
		}
		maxDepth := 1
		switch q.Provider {
		case domain.ProviderCodex:
			maxDepth = 4
		case domain.ProviderPi:
			maxDepth = 2
		}
		_ = filepath.WalkDir(scope, func(entryPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			visited++
			if visited > MaxDiscoveryEntries {
				return ErrDiscoveryLimitExceeded
			}
			rel, relErr := filepath.Rel(scope, entryPath)
			if relErr != nil {
				return nil
			}
			depth := 0
			if rel != "." {
				depth = strings.Count(filepath.ToSlash(rel), "/") + 1
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if depth >= maxDepth {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || !strings.EqualFold(filepath.Ext(entryPath), ".jsonl") {
				return nil
			}
			info, infoErr := d.Info()
			if infoErr != nil {
				return nil
			}
			files = append(files, rawCandidate{nativePath: entryPath, modTime: info.ModTime().UTC()})
			return nil
		})
	}

	slices.SortFunc(files, func(a, b rawCandidate) int {
		if !a.modTime.Equal(b.modTime) {
			if a.modTime.After(b.modTime) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.nativePath, b.nativePath)
	})

	out := make([]SessionMeta, 0, min(len(files), limit))
	seen := make(map[string]struct{}, min(len(files), limit))
	for _, cand := range files {
		if len(out) >= limit {
			break
		}
		hdr, found, hdrErr := readBoundedHeader(cand.nativePath, q.Provider)
		if hdrErr != nil || !found || !q.Host.SamePath(hdr.cwd, q.Directory) {
			continue
		}
		relRoot, relErr := filepath.Rel(nativeRoot, cand.nativePath)
		if relErr != nil {
			continue
		}
		transcript := joinSlash(root, filepath.ToSlash(relRoot))
		dedupKey := hdr.id
		if q.Provider == domain.ProviderPi {
			dedupKey = strings.ToLower(transcript)
		}
		if _, dup := seen[dedupKey]; dup {
			continue
		}
		seen[dedupKey] = struct{}{}

		title, preview := readSessionSnippet(cand.nativePath, q.Provider)
		updated := cand.modTime
		if updated.IsZero() {
			updated = hdr.created
		}
		out = append(out, SessionMeta{
			ID:         hdr.id,
			Transcript: transcript,
			NativePath: cand.nativePath,
			CWD:        hdr.cwd,
			Title:      title,
			Preview:    preview,
			CreatedAt:  hdr.created,
			UpdatedAt:  updated,
		})
	}
	return out, nil
}

func readSessionSnippet(filePath string, prov domain.Provider) (title, preview string) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", ""
	}
	defer func() { _ = f.Close() }()

	var decode LineDecoder
	switch prov {
	case domain.ProviderCodex:
		decode = DecodeCodexLine
	case domain.ProviderClaude:
		decode = DecodeClaudeLine
	case domain.ProviderPi:
		decode = DecodePiLine
	}

	const headLimit = 256 << 10
	const maxScanLines = 160
	reader := bufio.NewReaderSize(&io.LimitedReader{R: f, N: headLimit}, 32<<10)
	var firstUser, customTitle, summaryTitle string

	for i := 0; i < maxScanLines; i++ {
		line, rerr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			cTitle, sTitle := extractInlineSessionTitle(trimmed, prov)
			if cTitle != "" {
				customTitle = cTitle
			}
			if sTitle != "" {
				summaryTitle = sTitle
			}
			if firstUser == "" && decode != nil {
				if msg := decode(string(trimmed), "scan"); msg != nil && msg.Role == ChatRoleUser {
					if txt := firstTextBlock(msg.Blocks); txt != "" && !isBoilerplatePrompt(txt) {
						firstUser = txt
					}
				}
			}
		}
		if errors.Is(rerr, io.EOF) || (firstUser != "" && prov == domain.ProviderCodex) {
			break
		}
		if rerr != nil {
			break
		}
	}

	if prov == domain.ProviderClaude || prov == domain.ProviderPi {
		if tailCustom, tailSummary := readTailSessionTitle(f, prov); tailCustom != "" {
			customTitle = tailCustom
		} else if tailSummary != "" && summaryTitle == "" {
			summaryTitle = tailSummary
		}
	}

	preview = cleanSnippetText(firstUser, 180)
	switch {
	case customTitle != "":
		title = cleanSnippetText(customTitle, 100)
	case summaryTitle != "":
		title = cleanSnippetText(summaryTitle, 100)
	case preview != "":
		title = cleanSnippetText(preview, 80)
	}
	if title == preview {
		preview = ""
	}
	return title, preview
}

func extractInlineSessionTitle(trimmed []byte, prov domain.Provider) (custom, summary string) {
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", ""
	}
	switch prov {
	case domain.ProviderClaude:
		var rec struct {
			Type        string `json:"type"`
			CustomTitle string `json:"customTitle"`
			CustomSnake string `json:"custom_title"`
			Summary     string `json:"summary"`
			Title       string `json:"title"`
		}
		if json.Unmarshal(trimmed, &rec) != nil {
			return "", ""
		}
		switch rec.Type {
		case "custom-title":
			for _, v := range []string{rec.CustomTitle, rec.CustomSnake, rec.Title} {
				if s := strings.TrimSpace(v); s != "" {
					return s, ""
				}
			}
		case "summary":
			for _, v := range []string{rec.Summary, rec.Title} {
				if s := strings.TrimSpace(v); s != "" {
					return "", s
				}
			}
		}
	case domain.ProviderPi:
		var rec struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		if json.Unmarshal(trimmed, &rec) == nil && rec.Type == "session_info" {
			return strings.TrimSpace(rec.Name), ""
		}
	}
	return "", ""
}

func readTailSessionTitle(f *os.File, prov domain.Provider) (custom, summary string) {
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return "", ""
	}
	const tailWindow = 64 << 10
	start := st.Size() - tailWindow
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", ""
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16<<10), 256<<10)
	if start > 0 {
		scanner.Scan()
	}
	for scanner.Scan() {
		c, s := extractInlineSessionTitle(bytes.TrimSpace(scanner.Bytes()), prov)
		if c != "" {
			custom = c
		}
		if s != "" {
			summary = s
		}
	}
	return custom, summary
}

func firstTextBlock(blocks []ChatBlock) string {
	for _, b := range blocks {
		if b.Type == ChatBlockText && b.Presentation == "" {
			if txt := strings.TrimSpace(b.Text); txt != "" {
				return txt
			}
		}
	}
	return ""
}

func isBoilerplatePrompt(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	for _, prefix := range []string{
		"<environment_context",
		"<user_instructions",
		"<permissions instructions",
		"<turn_aborted",
		"# agents.md instructions",
	} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func cleanSnippetText(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if maxRunes > 0 && len(runes) > maxRunes {
		return strings.TrimSpace(string(runes[:maxRunes-1])) + "\u2026"
	}
	return s
}
