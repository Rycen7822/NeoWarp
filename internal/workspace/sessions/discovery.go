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
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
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
	// ClockSkewTolerance matches 0.2.0's 2-second grace window on mtime/creation timestamps.
	ClockSkewTolerance = 2 * time.Second
)

// Discovery errors.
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

// SameStore reports whether q and other inspect the same provider store root.
func (q Query) SameStore(other Query) bool {
	return q.Host == other.Host &&
		q.Provider == other.Provider &&
		q.Host.SamePath(q.StoreRoot(), other.StoreRoot())
}

// StoreRoot resolves the exact provider session store root in the host's path domain:
//   - Codex:  ${CODEX_HOME:-~/.codex}/sessions
//   - Claude: ${CLAUDE_CONFIG_DIR:-~/.claude}/projects
//   - Pi:     ${PI_CODING_AGENT_DIR:-~/.pi/agent}/sessions (or base itself if ending in "sessions")
//   - Hermes: ${HERMES_HOME:-<AppData/Local/hermes or ~/.hermes>}/terminal-sessions
//   - Custom: ""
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

// DiscoverCandidates performs a strictly bounded scan of the provider's store root,
// reading at most MaxHeaderBytes (128 KiB) and MaxHeaderLines (64 lines) per file
// and visiting at most MaxDiscoveryEntries (4096) entries.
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
			// Never follow symlinks.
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

// ResolveDiscoveredIdentity runs bounded discovery and resolves want through
// domain.ResolveIdentity. Missing or ambiguous identities ALWAYS return an
// explicit error (domain.ErrIdentityMissing or domain.ErrAmbiguousIdentity) and
// NEVER fall back to the latest session.
func ResolveDiscoveredIdentity(want domain.Identity, q Query) (domain.Identity, error) {
	candidates, err := DiscoverCandidates(q)
	if err != nil {
		return domain.Identity{}, err
	}
	return domain.ResolveIdentity(want, candidates, q.Provider, q.Host)
}

// DiscoverSingleUnbound discovers candidates for a freshly launched or resumed
// session whose ID is not yet known, excluding identities already bound to other
// live sessions. Exactly one distinct unbound candidate wins; zero returns
// domain.ErrIdentityMissing and multiple distinct candidates return
// domain.ErrAmbiguousIdentity (NEVER selecting the latest).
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
		if isBound {
			continue
		}
		dup := false
		for _, u := range unique {
			if u == cand {
				dup = true
				break
			}
		}
		if !dup {
			unique = append(unique, cand)
		}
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

// LocateTranscript resolves the host-domain transcript path for an already-bound
// session identity (Codex, Claude, Pi). If identity.Transcript is already set, it
// is normalized and returned directly. Otherwise it performs a bounded discovery
// lookup using domain.ResolveIdentity first; for legacy Pi records with a short
// session ID (turns.rs:75-80), an unambiguous prefix match is accepted while any
// ambiguity returns domain.ErrAmbiguousIdentity and no match returns
// domain.ErrIdentityMissing (never latest).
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

	// Legacy already-bound Pi short-ID transcript lookup (turns.rs:75-80).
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
		switch prov {
		case domain.ProviderCodex:
			if hdr.Type == "session_meta" && hdr.Payload != nil &&
				hdr.Payload.ID != "" && hdr.Payload.CWD != "" && hdr.Payload.Timestamp != "" {
				ts, err := time.Parse(time.RFC3339Nano, hdr.Payload.Timestamp)
				if err != nil {
					return parsedHeader{}, false, fmt.Errorf("%w: %v", ErrHeaderUnresolved, err)
				}
				return parsedHeader{id: hdr.Payload.ID, cwd: hdr.Payload.CWD, created: ts.UTC()}, true, nil
			}
		case domain.ProviderClaude:
			if hdr.ClaudeID != "" && hdr.CWD != "" && hdr.Timestamp != "" {
				ts, err := time.Parse(time.RFC3339Nano, hdr.Timestamp)
				if err != nil {
					return parsedHeader{}, false, fmt.Errorf("%w: %v", ErrHeaderUnresolved, err)
				}
				return parsedHeader{id: hdr.ClaudeID, cwd: hdr.CWD, created: ts.UTC()}, true, nil
			}
		case domain.ProviderPi:
			if hdr.Type == "session" && hdr.ID != "" && hdr.CWD != "" && hdr.Timestamp != "" {
				ts, err := time.Parse(time.RFC3339Nano, hdr.Timestamp)
				if err != nil {
					return parsedHeader{}, false, fmt.Errorf("%w: %v", ErrHeaderUnresolved, err)
				}
				return parsedHeader{id: hdr.ID, cwd: hdr.CWD, created: ts.UTC()}, true, nil
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	return parsedHeader{}, false, nil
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
