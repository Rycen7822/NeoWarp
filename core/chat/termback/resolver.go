package termback

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/domain"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/core/workspace/sessions"
)

var DiscoveryBackoffDelays = [3]time.Duration{
	500 * time.Millisecond,
	5 * time.Second,
	30 * time.Second,
}

type DiscoveryBackoff struct {
	step int
}

// Next returns the current backoff duration and advances toward the 30s ceiling.
func (b *DiscoveryBackoff) Next() time.Duration {
	idx := b.step
	if idx >= len(DiscoveryBackoffDelays) {
		idx = len(DiscoveryBackoffDelays) - 1
	} else {
		b.step++
	}
	return DiscoveryBackoffDelays[idx]
}

func (b *DiscoveryBackoff) Reset() { b.step = 0 }

type ResolveOptions struct {
	Agent              string
	SessionID          string
	CWD                string
	Home               string
	Environment        map[string]string
	HookTranscriptPath string
	WSLDistro          string
	HostOnly           bool
	WSLChecker         WSLRunningChecker
	PathMapper         workspace.PathMapper
	AntigravityRootDir string
	StartedAt          time.Time
	RunningWSLDistros  func(ctx context.Context) ([]string, error)
}

// ResolveTranscriptPath resolves a live CLI transcript (Hook -> local core/workspace/sessions
// -> running WSL stores), never crossing the WSL/host boundary or statting stopped distros.
func ResolveTranscriptPath(ctx context.Context, opts ResolveOptions) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	family := NormalizeAgent(opts.Agent)
	if family == "" {
		return "", nil
	}

	hookPath := strings.TrimSpace(opts.HookTranscriptPath)
	wslDistro := strings.TrimSpace(opts.WSLDistro)
	if hookPath != "" {
		resolved, handled, err := resolveHookPath(ctx, hookPath, wslDistro, opts.WSLChecker, opts.PathMapper)
		if err != nil {
			return "", err
		}
		if handled {
			return resolved, nil
		}
	}

	if wslDistro != "" {
		return resolveInWSLDistro(ctx, family, wslDistro, opts)
	}

	if found, err := resolveLocalProviderPath(family, opts); err != nil {
		return "", err
	} else if found != "" {
		return found, nil
	}

	if hookPath != "" || opts.HostOnly || opts.RunningWSLDistros == nil {
		return "", nil
	}
	distros, err := opts.RunningWSLDistros(ctx)
	if err != nil || len(distros) == 0 {
		return "", nil
	}
	for _, distro := range distros {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		found, err := resolveInWSLDistro(ctx, family, distro, opts)
		if err != nil {
			if errors.Is(err, ErrWSLDistroStopped) {
				continue
			}
			return "", err
		}
		if found != "" {
			return found, nil
		}
	}
	return "", nil
}

func mapWSLPosixToNative(posixPath, distro string, mapper workspace.PathMapper) (string, error) {
	if mapper != nil {
		return mapper.ToNative(posixPath)
	}
	return `\\wsl.localhost\` + distro + strings.ReplaceAll(posixPath, "/", `\`), nil
}

func resolveHookPath(
	ctx context.Context,
	hookPath, wslDistro string,
	checker WSLRunningChecker,
	mapper workspace.PathMapper,
) (string, bool, error) {
	candidate := hookPath
	if wslDistro != "" {
		if u, ok := wspath.ParseWSLUNC(hookPath); ok {
			if !strings.EqualFold(u.Distro, wslDistro) {
				return "", true, ErrCrossBoundaryFallback
			}
			candidate = hookPath
		} else if strings.HasPrefix(hookPath, "/") {
			mapped, err := mapWSLPosixToNative(hookPath, wslDistro, mapper)
			if err != nil {
				return "", true, err
			}
			candidate = mapped
		} else {
			return "", true, ErrCrossBoundaryFallback
		}
	}
	if wspath.IsWSLUNC(candidate) {
		if err := GuardWSLPath(ctx, candidate, checker); err != nil {
			return "", true, err
		}
	}
	if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
		return candidate, true, nil
	}
	if wslDistro == "" && NeedsWSLHostResolution(hookPath) {
		return "", true, nil
	}
	return "", false, nil
}

func resolveInWSLDistro(ctx context.Context, family, distro string, opts ResolveOptions) (string, error) {
	if opts.WSLChecker == nil {
		return "", ErrWSLDistroStopped
	}
	running, err := opts.WSLChecker.IsDistroRunning(ctx, distro)
	if err != nil || !running {
		return "", ErrWSLDistroStopped
	}
	if family == "antigravity" {
		root := opts.AntigravityRootDir
		if root == "" {
			return "", nil
		}
		if wspath.IsWSLUNC(root) {
			if err := GuardWSLPath(ctx, root, opts.WSLChecker); err != nil {
				return "", err
			}
		} else if strings.HasPrefix(root, "/") && opts.PathMapper != nil {
			mapped, err := opts.PathMapper.ToNative(root)
			if err != nil {
				return "", err
			}
			root = mapped
		}
		if p, ok := sessions.DiscoverAntigravityTranscript(root, opts.SessionID); ok {
			return p, nil
		}
		return "", nil
	}
	return resolveProviderTranscript(family, distro, opts)
}

func resolveLocalProviderPath(family string, opts ResolveOptions) (string, error) {
	if family == "antigravity" {
		if root := strings.TrimSpace(opts.AntigravityRootDir); root != "" {
			if p, ok := sessions.DiscoverAntigravityTranscript(root, opts.SessionID); ok {
				return p, nil
			}
			return "", nil
		}
		if opts.Home != "" {
			for _, sub := range []string{"antigravity-cli", "antigravity"} {
				root := filepath.Join(opts.Home, ".gemini", sub)
				if p, ok := sessions.DiscoverAntigravityTranscript(root, opts.SessionID); ok {
					return p, nil
				}
			}
		}
		return "", nil
	}
	return resolveProviderTranscript(family, "", opts)
}

func resolveProviderTranscript(family, distro string, opts ResolveOptions) (string, error) {
	if family == "omp" {
		return resolveOMPTranscript(distro, opts)
	}
	if family == "copilot" || family == "grok" || family == "opencode" {
		return resolveExtraCLITranscript(family, distro, opts)
	}
	prov, ok := domainProviderForFamily(family)
	if !ok {
		return "", nil
	}
	q := sessions.Query{
		Host:        domain.Host{Distro: distro},
		Directory:   opts.CWD,
		Home:        opts.Home,
		Provider:    prov,
		Environment: opts.Environment,
		StartedAt:   opts.StartedAt,
		Resuming:    true,
		PathMapper:  opts.PathMapper,
	}
	return locateSessionTranscriptNative(q, opts.SessionID)
}

func resolveOMPTranscript(distro string, opts ResolveOptions) (string, error) {
	var envCandidates []map[string]string
	if envDir := lookupEnvFoldResolver(opts.Environment, "PI_CODING_AGENT_DIR"); envDir != "" {
		envCandidates = append(envCandidates, opts.Environment)
	}
	ompEnv := make(map[string]string, len(opts.Environment)+1)
	for k, v := range opts.Environment {
		ompEnv[k] = v
	}
	if opts.Home != "" {
		if distro != "" {
			ompEnv["PI_CODING_AGENT_DIR"] = strings.TrimRight(opts.Home, "/") + "/.omp/agent"
		} else {
			ompEnv["PI_CODING_AGENT_DIR"] = filepath.Join(opts.Home, ".omp", "agent")
		}
		envCandidates = append(envCandidates, ompEnv)
	}
	for _, envMap := range envCandidates {
		q := sessions.Query{
			Host:        domain.Host{Distro: distro},
			Directory:   opts.CWD,
			Home:        opts.Home,
			Provider:    domain.ProviderPi,
			Environment: envMap,
			StartedAt:   opts.StartedAt,
			Resuming:    true,
			PathMapper:  opts.PathMapper,
		}
		if found, err := locateSessionTranscriptNative(q, opts.SessionID); err == nil && found != "" {
			return found, nil
		}
	}
	return "", nil
}

func resolveExtraCLITranscript(family, distro string, opts ResolveOptions) (string, error) {
	sid := strings.TrimSpace(opts.SessionID)
	if sid == "" {
		return "", nil
	}
	joinHost := func(base, rel string) string {
		if distro != "" {
			return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(rel, "/")
		}
		return filepath.Join(base, filepath.FromSlash(rel))
	}
	var roots []string
	addRoot := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		if distro == "" || wspath.IsWSLUNC(trimmed) {
			roots = append(roots, filepath.Clean(trimmed))
			return
		}
		if strings.HasPrefix(trimmed, "/") {
			if mapped, err := mapWSLPosixToNative(trimmed, distro, opts.PathMapper); err == nil && mapped != "" {
				roots = append(roots, mapped)
			}
		}
	}
	var discover func(rootDir, sessionID string) (string, bool)
	switch family {
	case "copilot":
		if d := lookupEnvFoldResolver(opts.Environment, "COPILOT_HOME"); d != "" {
			addRoot(d)
		}
		if opts.Home != "" {
			addRoot(joinHost(opts.Home, ".copilot"))
		}
		discover = sessions.DiscoverCopilotTranscript
	case "grok":
		if d := lookupEnvFoldResolver(opts.Environment, "GROK_HOME"); d != "" {
			addRoot(d)
		}
		if opts.Home != "" {
			addRoot(joinHost(opts.Home, ".grok"))
		}
		discover = sessions.DiscoverGrokTranscript
	case "opencode":
		if d := lookupEnvFoldResolver(opts.Environment, "XDG_DATA_HOME"); d != "" {
			addRoot(joinHost(d, "opencode"))
			addRoot(d)
		}
		if opts.Home != "" {
			addRoot(joinHost(opts.Home, ".local/share/opencode"))
			if distro == "" {
				addRoot(joinHost(opts.Home, "AppData/Local/opencode"))
			}
		}
		if distro == "" {
			if la := lookupEnvFoldResolver(opts.Environment, "LOCALAPPDATA"); la != "" {
				addRoot(filepath.Join(la, "opencode"))
			}
		}
		discover = sessions.DiscoverOpenCodeTranscript
	}
	if discover != nil {
		for _, r := range roots {
			if p, ok := discover(r, sid); ok {
				return p, nil
			}
		}
	}
	return "", nil
}

func lookupEnvFoldResolver(env map[string]string, key string) string {
	if v, ok := env[key]; ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	for k, v := range env {
		if strings.EqualFold(k, key) && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func locateSessionTranscriptNative(q sessions.Query, sessionID string) (string, error) {
	cleanID := strings.TrimSpace(sessionID)
	if cleanID == "" {
		return "", nil
	}
	ident := domain.Identity{ID: cleanID}
	if q.Provider == domain.ProviderPi && isLikelySessionFilePath(cleanID) {
		ident = domain.Identity{Transcript: cleanID}
	}
	hostPath, err := sessions.LocateTranscript(q, ident)
	if err != nil {
		if errors.Is(err, domain.ErrIdentityMissing) || errors.Is(err, sessions.ErrUnsupportedProvider) {
			return "", nil
		}
		return "", err
	}
	if hostPath == "" {
		return "", nil
	}
	if q.PathMapper != nil || !q.Host.IsLocal() {
		return mapWSLPosixToNative(hostPath, q.Host.Distro, q.PathMapper)
	}
	return filepath.FromSlash(hostPath), nil
}

func isLikelySessionFilePath(raw string) bool {
	return strings.ContainsAny(raw, `/\`) || strings.HasSuffix(strings.ToLower(raw), ".jsonl")
}

func domainProviderForFamily(family string) (domain.Provider, bool) {
	switch family {
	case "codex":
		return domain.ProviderCodex, true
	case "claude":
		return domain.ProviderClaude, true
	case "pi":
		return domain.ProviderPi, true
	default:
		return "", false
	}
}
