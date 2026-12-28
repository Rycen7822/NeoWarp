package ptyhost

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

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

var ErrHostBinaryNotFound = errors.New("ptyhost: neowarp-pty binary not found")

type ManagerConfig struct {
	DataDir    string
	BinaryPath string
	ConPTYDLL  string
	// Dialer optionally overrides IPC dialing (useful for in-process test hosts).
	Dialer func(ctx context.Context, ep ipc.Endpoint) (*Client, error)
	// DefaultEndpoint optionally bypasses spawning and connects directly to a pre-started host.
	DefaultEndpoint *ipc.Endpoint
}

type Manager struct {
	cfg        ManagerConfig
	mu         sync.Mutex
	spawnMu    sync.Mutex
	clients    map[string]*Client
	binaryPath string
	binaryHash string
	binaryMod  time.Time
	binarySize int64
}

func NewManager(cfg ManagerConfig) *Manager {
	return &Manager{
		cfg:     cfg,
		clients: make(map[string]*Client),
	}
}

func (m *Manager) DataDir() string {
	if m == nil {
		return ""
	}
	return m.cfg.DataDir
}

func ResolveBinaryPath(explicit string) (string, error) {
	if clean := strings.TrimSpace(explicit); clean != "" {
		if info, err := os.Stat(clean); err == nil && !info.IsDir() {
			return clean, nil
		}
		return "", fmt.Errorf("%w: %s", ErrHostBinaryNotFound, clean)
	}
	name := "neowarp-pty"
	if runtime.GOOS == "windows" {
		name = "neowarp-pty.exe"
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
	return "", ErrHostBinaryNotFound
}

func fileSHA256Hex(path string) (string, error) {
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

func (m *Manager) Available() bool {
	if m == nil {
		return false
	}
	if m.cfg.DefaultEndpoint != nil {
		return true
	}
	_, err := m.resolveBinaryAndHash()
	return err == nil
}

func (m *Manager) resolveBinaryAndHash() (string, error) {
	bin, err := ResolveBinaryPath(m.cfg.BinaryPath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(bin)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	if m.binaryPath == bin && m.binaryHash != "" &&
		m.binarySize == info.Size() && m.binaryMod.Equal(info.ModTime()) {
		h := m.binaryHash
		m.mu.Unlock()
		return h, nil
	}
	m.mu.Unlock()

	hash, err := fileSHA256Hex(bin)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	m.binaryPath = bin
	m.binaryHash = hash
	m.binaryMod = info.ModTime()
	m.binarySize = info.Size()
	m.mu.Unlock()
	return hash, nil
}

func (m *Manager) DefaultEndpoint() (ipc.Endpoint, error) {
	if m.cfg.DefaultEndpoint != nil {
		return *m.cfg.DefaultEndpoint, nil
	}
	hash, err := m.resolveBinaryAndHash()
	if err != nil {
		return ipc.Endpoint{}, err
	}
	short := hash
	if len(short) > 12 {
		short = short[:12]
	}
	return ipc.NamedEndpoint(m.cfg.DataDir, "pty-"+short)
}

func (m *Manager) dialEndpoint(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
	m.mu.Lock()
	if cur := m.clients[ep.Address]; cur != nil && !cur.Closed() {
		m.mu.Unlock()
		return cur, nil
	}
	m.mu.Unlock()

	dialFn := m.cfg.Dialer
	if dialFn == nil {
		dialFn = Dial
	}
	cli, err := dialFn(ctx, ep)
	if err != nil {
		return nil, err
	}
	cli.redialFn = m.dialEndpoint
	m.mu.Lock()
	if cur := m.clients[ep.Address]; cur != nil && !cur.Closed() {
		m.mu.Unlock()
		_ = cli.Close()
		return cur, nil
	}
	m.clients[ep.Address] = cli
	m.mu.Unlock()
	return cli, nil
}

func (m *Manager) EnsureDefaultClient(ctx context.Context) (*Client, error) {
	ep, err := m.DefaultEndpoint()
	if err != nil {
		return nil, err
	}
	if cli, dialErr := m.dialEndpoint(ctx, ep); dialErr == nil {
		return cli, nil
	}
	if m.cfg.DefaultEndpoint != nil {
		return nil, fmt.Errorf("ptyhost: connect default endpoint %s failed", ep.Address)
	}

	m.spawnMu.Lock()
	defer m.spawnMu.Unlock()
	if cli, dialErr := m.dialEndpoint(ctx, ep); dialErr == nil {
		return cli, nil
	}
	hash, err := m.resolveBinaryAndHash()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	bin := m.binaryPath
	m.mu.Unlock()

	args := make([]string, 0, 10)
	if strings.TrimSpace(m.cfg.DataDir) != "" {
		args = append(args, "-data-dir", m.cfg.DataDir)
	}
	if ep.Kind == ipc.TransportNamedPipe {
		args = append(args, "-pipe", ep.Address)
	} else if ep.Kind == ipc.TransportUnixSocket {
		args = append(args, "-socket", ep.Address)
	}
	if hash != "" {
		args = append(args, "-binary-hash", hash)
	}
	if strings.TrimSpace(m.cfg.ConPTYDLL) != "" {
		args = append(args, "-conpty-dll", m.cfg.ConPTYDLL)
	}
	cmd := exec.Command(bin, args...)
	procutil.PrepareDetached(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("ptyhost: spawn %s: %w", bin, err)
	}
	go func() { _ = cmd.Wait() }()

	deadline := time.Now().Add(5 * time.Second)
	backoff := 5 * time.Millisecond
	const maxBackoff = 40 * time.Millisecond
	var lastErr error
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		cli, derr := m.dialEndpoint(ctx, ep)
		if derr == nil {
			return cli, nil
		}
		lastErr = derr
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff = min(backoff*2, maxBackoff)
		}
	}
	return nil, fmt.Errorf("ptyhost: dial spawned host %s: %w", ep.Address, lastErr)
}

func (m *Manager) AttachExisting(
	ctx context.Context,
	ref HostRef,
	cols, rows int,
	hooks terminal.ShellIntegrationHooks,
) (*MirrorConn, AttachResult, error) {
	return m.AttachExistingPixels(ctx, ref, cols, rows, 0, 0, hooks)
}

func (m *Manager) AttachExistingPixels(
	ctx context.Context,
	ref HostRef,
	cols, rows, cellWidth, cellHeight int,
	hooks terminal.ShellIntegrationHooks,
) (*MirrorConn, AttachResult, error) {
	if ref.SessionID == "" || ref.Endpoint.Address == "" || ref.ProtocolVersion != ProtocolVersion {
		return nil, AttachResult{}, errors.New("ptyhost: incompatible or empty host ref")
	}
	cli, err := m.dialEndpoint(ctx, ref.Endpoint)
	if err != nil {
		return nil, AttachResult{}, err
	}
	return cli.Attach(ctx, AttachParams{
		SessionID:  ref.SessionID,
		Cols:       cols,
		Rows:       rows,
		CellWidth:  cellWidth,
		CellHeight: cellHeight,
	}, hooks)
}

func (m *Manager) CreateAndAttach(
	ctx context.Context,
	p CreateParams,
	hooks terminal.ShellIntegrationHooks,
) (*MirrorConn, AttachResult, error) {
	cli, err := m.EnsureDefaultClient(ctx)
	if err != nil {
		return nil, AttachResult{}, err
	}
	created, err := cli.Create(ctx, p)
	if err != nil {
		return nil, AttachResult{}, err
	}
	mc, res, err := cli.Attach(ctx, AttachParams{
		SessionID:  created.SessionID,
		Cols:       p.Cols,
		Rows:       p.Rows,
		CellWidth:  p.CellWidth,
		CellHeight: p.CellHeight,
	}, hooks)
	if err != nil {
		_ = cli.cli.Call(context.Background(), MethodClose, CloseParams{SessionID: created.SessionID}, nil)
		return nil, AttachResult{}, err
	}
	return mc, res, nil
}

// ListOrphanSessions scans live PTY host leases and returns detached sessions (Mirrors == 0).
func (m *Manager) ListOrphanSessions(ctx context.Context) ([]OrphanSession, error) {
	if m == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	seenEP := make(map[string]struct{})
	var endpoints []ipc.Endpoint
	addEP := func(ep ipc.Endpoint) {
		addr := strings.TrimSpace(ep.Address)
		if addr == "" {
			return
		}
		if _, dup := seenEP[addr]; dup {
			return
		}
		seenEP[addr] = struct{}{}
		ep.Address = addr
		endpoints = append(endpoints, ep)
	}
	if strings.TrimSpace(m.cfg.DataDir) != "" {
		for _, lease := range ipc.ListLiveHostLeases(m.cfg.DataDir, "pty") {
			if lease.ProtocolVersion != 0 && lease.ProtocolVersion != ProtocolVersion {
				continue
			}
			addEP(ipc.Endpoint{
				Kind:    ipc.TransportKind(lease.EndpointKind),
				Address: lease.EndpointAddress,
			})
		}
	}
	if m.cfg.DefaultEndpoint != nil {
		addEP(*m.cfg.DefaultEndpoint)
	}
	var out []OrphanSession
	for _, ep := range endpoints {
		dialCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		cli, err := m.dialEndpoint(dialCtx, ep)
		cancel()
		if err != nil {
			continue
		}
		listCtx, lCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		list, err := cli.List(listCtx)
		lCancel()
		if err != nil || list.ProtocolVersion != ProtocolVersion {
			continue
		}
		for _, sess := range list.Sessions {
			if sess.Mirrors > 0 {
				continue
			}
			out = append(out, OrphanSession{
				Ref: HostRef{
					Endpoint:        ep,
					SessionID:       sess.SessionID,
					ProtocolVersion: list.ProtocolVersion,
					BinaryHash:      list.BinaryHash,
				},
				Summary: sess,
			})
		}
	}
	return out, nil
}

func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	all := make([]*Client, 0, len(m.clients))
	for _, c := range m.clients {
		all = append(all, c)
	}
	clear(m.clients)
	m.mu.Unlock()
	for _, c := range all {
		_ = c.Close()
	}
}
