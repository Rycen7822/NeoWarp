package ipc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

var (
	exeHashOnce sync.Once
	exeHashVal  string
)

// EffectiveVersion resolves active runtime version from env, SxS executable dir, or fallback.
func EffectiveVersion(fallback string) string {
	if v := strings.TrimSpace(os.Getenv("NEOWARP_ADE_ACTIVE_VERSION")); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil {
		if v := ResolveExecutableVersion(exe); v != "" {
			return v
		}
	}
	return fallback
}

// ExecutableSHA256 returns the cached lowercase hex SHA-256 of the running executable.
func ExecutableSHA256() string {
	exeHashOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil || strings.TrimSpace(exe) == "" {
			return
		}
		if sum, err := FileSHA256Hex(exe); err == nil {
			exeHashVal = sum
		}
	})
	return exeHashVal
}

// ResolveBinaryHash validates explicit 64-hex hash or falls back to ExecutableSHA256.
func ResolveBinaryHash(explicit string) string {
	trimmed := strings.TrimSpace(explicit)
	if len(trimmed) == 64 {
		if _, err := hex.DecodeString(trimmed); err == nil {
			return strings.ToLower(trimmed)
		}
	}
	return ExecutableSHA256()
}

// ResolveHostDataDir returns the absolute NeoWarp ADE data directory from explicit, env, or default config dir.
func ResolveHostDataDir(explicit string) (string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return filepath.Abs(trimmed)
	}
	if envDir := strings.TrimSpace(os.Getenv("NEOWARP_ADE_DATA_DIR")); envDir != "" {
		return filepath.Abs(envDir)
	}
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return filepath.Abs(filepath.Join(base, "neowarp-ade"))
}

// FileSHA256Hex computes the lowercase hex SHA-256 digest of path.
func FileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ResolveSiblingBinary locates baseName[.exe] via explicit path, sibling of current exe, or PATH.
func ResolveSiblingBinary(explicit, baseName string, errNotFound error) (string, error) {
	if errNotFound == nil {
		errNotFound = os.ErrNotExist
	}
	if clean := strings.TrimSpace(explicit); clean != "" {
		if info, err := os.Stat(clean); err == nil && !info.IsDir() {
			return clean, nil
		}
		return "", fmt.Errorf("%w: %s", errNotFound, clean)
	}
	name := baseName
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), name)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", errNotFound
}

// BinaryCache caches a resolved sidecar binary path and its mtime/size-validated SHA-256 digest.
type BinaryCache struct {
	mu   sync.Mutex
	path string
	hash string
	mod  time.Time
	size int64
}

// Resolve returns the sidecar binary path and SHA-256 digest, recomputing only when stat metadata changes.
func (c *BinaryCache) Resolve(explicit, baseName string, errNotFound error) (string, string, error) {
	bin, err := ResolveSiblingBinary(explicit, baseName, errNotFound)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(bin)
	if err != nil {
		return "", "", err
	}
	c.mu.Lock()
	if c.path == bin && c.hash != "" && c.mod.Equal(info.ModTime()) && c.size == info.Size() {
		hash := c.hash
		c.mu.Unlock()
		return bin, hash, nil
	}
	c.mu.Unlock()

	hash, err := FileSHA256Hex(bin)
	if err != nil {
		return "", "", err
	}
	c.mu.Lock()
	c.path = bin
	c.hash = hash
	c.mod = info.ModTime()
	c.size = info.Size()
	c.mu.Unlock()
	return bin, hash, nil
}

// SpawnAndDial starts a detached sidecar binary and polls dialFn with bounded exponential backoff.
func SpawnAndDial[C any](
	ctx context.Context,
	label, bin string,
	args []string,
	ep Endpoint,
	timeout time.Duration,
	dialFn func(context.Context, Endpoint) (C, error),
) (C, error) {
	var zero C
	cmd := exec.Command(bin, args...)
	procutil.PrepareDetached(cmd)
	if err := cmd.Start(); err != nil {
		return zero, fmt.Errorf("%s: spawn %s: %w", label, bin, err)
	}
	go func() { _ = cmd.Wait() }()

	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)
	backoff := 5 * time.Millisecond
	const maxBackoff = 40 * time.Millisecond
	var lastErr error
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		cli, derr := dialFn(ctx, ep)
		if derr == nil {
			return cli, nil
		}
		lastErr = derr
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return zero, ctx.Err()
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff = min(backoff*2, maxBackoff)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("dial timeout")
	}
	return zero, fmt.Errorf("%s: dial spawned host %s: %w", label, ep.Address, lastErr)
}

// DiscoverLiveEndpoints collects deduplicated endpoints from live host leases plus optional fallback.
func DiscoverLiveEndpoints(dataDir, role string, protoVersion int, fallback *Endpoint) []Endpoint {
	seen := make(map[string]struct{})
	out := make([]Endpoint, 0, 4)
	add := func(ep Endpoint) {
		addr := strings.TrimSpace(ep.Address)
		if addr == "" {
			return
		}
		key := string(ep.Kind) + "|" + addr
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		ep.Address = addr
		out = append(out, ep)
	}
	for _, lease := range ListLiveHostLeases(dataDir, role) {
		if lease.ProtocolVersion != 0 && protoVersion != 0 && lease.ProtocolVersion != protoVersion {
			continue
		}
		addr := strings.TrimSpace(lease.EndpointAddress)
		if addr == "" {
			continue
		}
		kind := TransportKind(strings.TrimSpace(lease.EndpointKind))
		add(Endpoint{Kind: kind, Address: addr})
	}
	if fallback != nil {
		add(*fallback)
	}
	return out
}
