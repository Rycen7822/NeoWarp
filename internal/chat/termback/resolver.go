package termback

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
)

// DiscoveryBackoffDelays defines the exact transcript discovery polling progression: 500ms -> 5s -> 30s.
var DiscoveryBackoffDelays = [3]time.Duration{
	500 * time.Millisecond,
	5 * time.Second,
	30 * time.Second,
}

// DiscoveryBackoff tracks the bounded 500ms -> 5s -> 30s discovery retry schedule.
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

// Reset restores the backoff schedule to 500ms.
func (b *DiscoveryBackoff) Reset() { b.step = 0 }

// ResolveOptions configures Path B transcript discovery while enforcing WSL/host isolation.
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

// ResolveTranscriptPath resolves the readable transcript path for a live terminal CLI session.
// Priority: Hook path -> provider local store (via internal/workspace/sessions) -> running WSL stores.
// It NEVER crosses the WSL/host boundary on fallback and NEVER stats stopped WSL distros.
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
		if wslDistro == "" && NeedsWSLHostResolution(hookPath) {
			return "", nil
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
			if mapper != nil {
				mapped, err := mapper.ToNative(hookPath)
				if err != nil {
					return "", true, err
				}
				candidate = mapped
			} else {
				candidate = `\\wsl.localhost\` + wslDistro + strings.ReplaceAll(hookPath, "/", `\`)
			}
		} else {
			return "", true, ErrCrossBoundaryFallback
		}
	}
	if IsWSLPath(candidate) {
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
		if IsWSLPath(root) {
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

func resolveLocalProviderPath(family string, opts ResolveOptions) (string, error) {
	if family == "antigravity" {
		root := strings.TrimSpace(opts.AntigravityRootDir)
		if root == "" && opts.Home != "" {
			root = filepath.Join(opts.Home, ".gemini", "antigravity")
		}
		if p, ok := sessions.DiscoverAntigravityTranscript(root, opts.SessionID); ok {
			return p, nil
		}
		return "", nil
	}
	prov, ok := domainProviderForFamily(family)
	if !ok {
		return "", nil
	}
	q := sessions.Query{
		Host:        domain.Host{},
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

func locateSessionTranscriptNative(q sessions.Query, sessionID string) (string, error) {
	if strings.TrimSpace(sessionID) == "" {
		return "", nil
	}
	hostPath, err := sessions.LocateTranscript(q, domain.Identity{ID: sessionID})
	if err != nil {
		if errors.Is(err, domain.ErrIdentityMissing) || errors.Is(err, sessions.ErrUnsupportedProvider) {
			return "", nil
		}
		return "", err
	}
	if hostPath == "" {
		return "", nil
	}
	if q.PathMapper != nil {
		return q.PathMapper.ToNative(hostPath)
	}
	if q.Host.IsLocal() {
		return filepath.FromSlash(hostPath), nil
	}
	return `\\wsl.localhost\` + q.Host.Distro + strings.ReplaceAll(hostPath, "/", `\`), nil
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
