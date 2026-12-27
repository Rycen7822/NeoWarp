package agenthost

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

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

type ManagerConfig struct {
	DataDir         string
	BinaryPath      string
	IdleTimeout     time.Duration
	GraceTimeout    time.Duration
	Dialer          func(ctx context.Context, ep ipc.Endpoint) (*Client, error)
	DefaultEndpoint *ipc.Endpoint
}

type spawnFlight struct {
	done chan struct{}
	cli  *Client
	err  error
}

// OpenOrReattachParams configures Manager.OpenOrReattach for new or resumed sessions.
type OpenOrReattachParams struct {
	SessionKey string
	Provider   string
	Config     adapters.SessionConfig
	Ref        *HostRef
	AfterSeq   uint64
	ForceNew   bool
	Hooks      SessionHooks
}

// Manager lazily spawns hash-scoped neowarp-agent hosts and coordinates multi-host
// session discovery, reattach across hot-swaps, and live config reloads.
type Manager struct {
	cfg        ManagerConfig
	mu         sync.Mutex
	closed     bool
	clients    map[string]*Client
	flight     *spawnFlight
	binaryPath string
	binaryHash string
	binaryMod  time.Time
	binarySize int64
}

// NewManager creates an idle Manager without starting any neowarp-agent process.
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

// ResolveBinaryPath locates neowarp-agent[.exe] via explicit path, sibling binary, or PATH.
func ResolveBinaryPath(explicit string) (string, error) {
	if clean := strings.TrimSpace(explicit); clean != "" {
		if info, err := os.Stat(clean); err == nil && !info.IsDir() {
			return clean, nil
		}
		return "", fmt.Errorf("%w: %s", ErrHostBinaryNotFound, clean)
	}
	name := "neowarp-agent"
	if runtime.GOOS == "windows" {
		name = "neowarp-agent.exe"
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

// Available reports whether a pre-configured endpoint or sibling neowarp-agent binary exists.
func (m *Manager) Available() bool {
	if m == nil {
		return false
	}
	if m.cfg.DefaultEndpoint != nil {
		return true
	}
	_, _, err := m.resolveBinaryAndHash()
	return err == nil
}

// BinaryHash returns the cached SHA-256 hex digest of the sibling neowarp-agent binary.
func (m *Manager) BinaryHash() (string, error) {
	if m == nil {
		return "", ErrManagerClosed
	}
	_, hash, err := m.resolveBinaryAndHash()
	return hash, err
}

func (m *Manager) resolveBinaryAndHash() (string, string, error) {
	bin, err := ResolveBinaryPath(m.cfg.BinaryPath)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(bin)
	if err != nil {
		return "", "", err
	}
	m.mu.Lock()
	if m.binaryPath == bin && m.binaryHash != "" &&
		m.binarySize == info.Size() && m.binaryMod.Equal(info.ModTime()) {
		h := m.binaryHash
		m.mu.Unlock()
		return bin, h, nil
	}
	m.mu.Unlock()

	hash, err := fileSHA256Hex(bin)
	if err != nil {
		return "", "", err
	}
	m.mu.Lock()
	m.binaryPath = bin
	m.binaryHash = hash
	m.binaryMod = info.ModTime()
	m.binarySize = info.Size()
	m.mu.Unlock()
	return bin, hash, nil
}

// DefaultEndpoint returns the hash-scoped IPC endpoint for the current neowarp-agent binary.
func (m *Manager) DefaultEndpoint() (ipc.Endpoint, error) {
	if m == nil {
		return ipc.Endpoint{}, ErrManagerClosed
	}
	if m.cfg.DefaultEndpoint != nil {
		return *m.cfg.DefaultEndpoint, nil
	}
	_, hash, err := m.resolveBinaryAndHash()
	if err != nil {
		return ipc.Endpoint{}, err
	}
	short := hash
	if len(short) > 12 {
		short = short[:12]
	}
	return ipc.NamedEndpoint(m.cfg.DataDir, "agent-"+short)
}

func (m *Manager) dialEndpoint(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrManagerClosed
	}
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

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = cli.Close()
		return nil, ErrManagerClosed
	}
	if cur := m.clients[ep.Address]; cur != nil && !cur.Closed() {
		m.mu.Unlock()
		_ = cli.Close()
		return cur, nil
	}
	m.clients[ep.Address] = cli
	m.mu.Unlock()
	return cli, nil
}

// EnsureConnected returns a live Client to the current-hash neowarp-agent host,
// singleflight-spawning the sibling binary on demand.
func (m *Manager) EnsureConnected(ctx context.Context) (*Client, error) {
	if m == nil {
		return nil, ErrManagerClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ep, err := m.DefaultEndpoint()
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrManagerClosed
	}
	if cur := m.clients[ep.Address]; cur != nil && !cur.Closed() {
		m.mu.Unlock()
		return cur, nil
	}
	if fl := m.flight; fl != nil {
		m.mu.Unlock()
		select {
		case <-fl.done:
			if fl.err != nil {
				return nil, fl.err
			}
			if fl.cli != nil && !fl.cli.Closed() {
				return fl.cli, nil
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, ErrManagerClosed
		}
		if cur := m.clients[ep.Address]; cur != nil && !cur.Closed() {
			m.mu.Unlock()
			return cur, nil
		}
	}
	fl := &spawnFlight{done: make(chan struct{})}
	m.flight = fl
	m.mu.Unlock()

	cli, err := m.connectOrSpawn(ctx, ep)

	m.mu.Lock()
	fl.cli = cli
	fl.err = err
	if m.flight == fl {
		m.flight = nil
	}
	close(fl.done)
	m.mu.Unlock()
	return cli, err
}

func (m *Manager) connectOrSpawn(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
	if cli, dialErr := m.dialEndpoint(ctx, ep); dialErr == nil {
		return cli, nil
	}
	if m.cfg.DefaultEndpoint != nil {
		return nil, fmt.Errorf("agenthost: connect default endpoint %s failed", ep.Address)
	}
	bin, _, err := m.resolveBinaryAndHash()
	if err != nil {
		return nil, err
	}

	args := make([]string, 0, 10)
	if strings.TrimSpace(m.cfg.DataDir) != "" {
		args = append(args, "-data-dir", m.cfg.DataDir)
	}
	if ep.Kind == ipc.TransportNamedPipe {
		args = append(args, "-pipe", ep.Address)
	} else if ep.Kind == ipc.TransportUnixSocket {
		args = append(args, "-socket", ep.Address)
	}
	if m.cfg.IdleTimeout > 0 {
		args = append(args, "-idle-timeout", m.cfg.IdleTimeout.String())
	}
	if m.cfg.GraceTimeout > 0 {
		args = append(args, "-grace-timeout", m.cfg.GraceTimeout.String())
	}

	cmd := exec.Command(bin, args...)
	procutil.PrepareDetached(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("agenthost: spawn %s: %w", bin, err)
	}
	go func() { _ = cmd.Wait() }()

	deadline := time.Now().Add(5 * time.Second)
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
		timer := time.NewTimer(40 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, fmt.Errorf("agenthost: dial spawned host %s: %w", ep.Address, lastErr)
}

// AttachExisting reattaches directly to a known HostRef starting after afterSeq.
func (m *Manager) AttachExisting(
	ctx context.Context,
	ref HostRef,
	afterSeq uint64,
	hooks SessionHooks,
) (*RemoteSession, AttachResult, error) {
	if ref.HostedID == "" || ref.Endpoint.Address == "" ||
		(ref.ProtocolVersion != 0 && ref.ProtocolVersion != ProtocolVersion) {
		return nil, AttachResult{}, errors.New("agenthost: incompatible or empty host ref")
	}
	cli, err := m.dialEndpoint(ctx, ref.Endpoint)
	if err != nil {
		return nil, AttachResult{}, err
	}
	return cli.Attach(ctx, AttachParams{HostedID: ref.HostedID, AfterSeq: afterSeq}, hooks)
}

// OpenOrReattach reattaches to an existing live hosted session (across current or
// draining old-hash hosts) or lazily opens a new session on the current host.
func (m *Manager) OpenOrReattach(
	ctx context.Context,
	p OpenOrReattachParams,
) (*RemoteSession, AttachResult, bool, error) {
	hooks := p.Hooks
	if hooks.OnEvent == nil && p.Config.OnEvent != nil {
		hooks.OnEvent = p.Config.OnEvent
	}
	if hooks.OnInboundRequest == nil && p.Config.OnInboundRequest != nil {
		hooks.OnInboundRequest = p.Config.OnInboundRequest
	}

	if !p.ForceNew && p.Ref != nil && p.Ref.HostedID != "" && p.Ref.Endpoint.Address != "" {
		if rs, res, err := m.AttachExisting(ctx, *p.Ref, p.AfterSeq, hooks); err == nil {
			return rs, res, true, nil
		}
	}

	key := strings.TrimSpace(p.SessionKey)
	wantProvider := ""
	if strings.TrimSpace(p.Provider) != "" {
		wantProvider = canonicalProvider(p.Provider)
	}
	if !p.ForceNew && key != "" {
		if live, err := m.ListAllLiveSessions(ctx); err == nil {
			for _, item := range live {
				if item.Summary.SessionKey != key {
					continue
				}
				if wantProvider != "" && canonicalProvider(item.Summary.Provider) != wantProvider {
					continue
				}
				afterSeq := p.AfterSeq
				if afterSeq == 0 && !item.Summary.Busy && item.Summary.LastSeq > 0 {
					afterSeq = item.Summary.LastSeq
				}
				if rs, res, aerr := m.AttachExisting(ctx, item.Ref, afterSeq, hooks); aerr == nil {
					return rs, res, true, nil
				}
			}
		}
	}

	cli, err := m.EnsureConnected(ctx)
	if err != nil {
		return nil, AttachResult{}, false, err
	}
	opened, err := cli.Open(ctx, OpenParams{
		SessionKey: key,
		Provider:   p.Provider,
		Config:     EncodeSessionConfig(p.Config),
		ForceNew:   p.ForceNew,
	})
	if err != nil {
		return nil, AttachResult{}, false, err
	}
	afterSeq := uint64(0)
	if opened.Reused {
		afterSeq = p.AfterSeq
		if afterSeq == 0 && !opened.Busy && opened.LastSeq > 0 {
			afterSeq = opened.LastSeq
		}
	}
	rs, res, err := cli.Attach(ctx, AttachParams{
		HostedID: opened.HostedID,
		AfterSeq: afterSeq,
	}, hooks)
	if err != nil {
		if !opened.Reused {
			_ = cli.CloseSession(context.Background(), opened.HostedID)
		}
		return nil, AttachResult{}, false, err
	}
	return rs, res, opened.Reused, nil
}

func (m *Manager) discoverLiveEndpoints() []ipc.Endpoint {
	seen := make(map[string]struct{})
	var endpoints []ipc.Endpoint
	addEP := func(ep ipc.Endpoint) {
		addr := strings.TrimSpace(ep.Address)
		if addr == "" {
			return
		}
		if _, dup := seen[addr]; dup {
			return
		}
		seen[addr] = struct{}{}
		ep.Address = addr
		endpoints = append(endpoints, ep)
	}

	if strings.TrimSpace(m.cfg.DataDir) != "" {
		for _, lease := range ipc.ListLiveHostLeases(m.cfg.DataDir, "agent") {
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
	m.mu.Lock()
	for _, cli := range m.clients {
		if cli != nil && !cli.Closed() {
			addEP(cli.Endpoint())
		}
	}
	m.mu.Unlock()
	return endpoints
}

// ListAllLiveSessions scans live agent HostLeases (current-hash and draining old-hash)
// and returns every hosted session across all reachable neowarp-agent processes.
func (m *Manager) ListAllLiveSessions(ctx context.Context) ([]LiveSessionEntry, error) {
	if m == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var out []LiveSessionEntry
	for _, ep := range m.discoverLiveEndpoints() {
		dialCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		cli, err := m.dialEndpoint(dialCtx, ep)
		cancel()
		if err != nil {
			continue
		}
		listCtx, lCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		list, err := cli.List(listCtx)
		lCancel()
		if err != nil || (list.ProtocolVersion != 0 && list.ProtocolVersion != ProtocolVersion) {
			continue
		}
		for _, sess := range list.Sessions {
			if sess.Endpoint.Address == "" {
				sess.Endpoint = ep
			}
			out = append(out, LiveSessionEntry{
				Ref: HostRef{
					Endpoint:        ep,
					HostedID:        sess.HostedID,
					SessionKey:      sess.SessionKey,
					Provider:        sess.Provider,
					ProtocolVersion: list.ProtocolVersion,
					BinaryHash:      list.BinaryHash,
				},
				Summary: sess,
			})
		}
	}
	return out, nil
}

// ReloadConfig triggers agent.reload_config on all live agent hosts without spawning new ones.
func (m *Manager) ReloadConfig(ctx context.Context) ([]ReloadConfigResult, error) {
	if m == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var results []ReloadConfigResult
	var errs []error
	for _, ep := range m.discoverLiveEndpoints() {
		dialCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		cli, err := m.dialEndpoint(dialCtx, ep)
		cancel()
		if err != nil {
			continue
		}
		callCtx, rCancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := cli.ReloadConfig(callCtx)
		rCancel()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		results = append(results, res)
	}
	return results, errors.Join(errs...)
}

// Close detaches local IPC clients without killing remote hosted sessions (hot-swap safe).
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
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

// ShutdownAll requests shutdown on every reachable live neowarp-agent host and closes clients.
func (m *Manager) ShutdownAll(ctx context.Context, force bool) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var errs []error
	for _, ep := range m.discoverLiveEndpoints() {
		dialCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		cli, err := m.dialEndpoint(dialCtx, ep)
		cancel()
		if err != nil {
			continue
		}
		callCtx, sCancel := context.WithTimeout(ctx, 3*time.Second)
		if _, err := cli.Shutdown(callCtx, force); err != nil && !errors.Is(err, ipc.ErrClientClosed) {
			errs = append(errs, err)
		}
		sCancel()
	}
	m.Close()
	return errors.Join(errs...)
}
