package edge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var (
	ErrBinaryNotFound = errors.New("edge: neowarp-edge binary not found")
	ErrManagerClosed  = errors.New("edge: manager closed")
)

type ManagerConfig struct {
	DataDir         string
	BinaryPath      string
	IdleTimeout     time.Duration
	PrimaryEndpoint *ipc.Endpoint
	Dialer          func(ctx context.Context, ep ipc.Endpoint) (*Client, error)
	DefaultEndpoint *ipc.Endpoint
}

type spawnFlight struct {
	done chan struct{}
	cli  *Client
	err  error
}

// Manager lazily spawns and tracks a single neowarp-edge micro-host per data directory,
// mirroring ptyhost.Manager with zero processes started during cold startup.
type Manager struct {
	cfg      ManagerConfig
	mu       sync.Mutex
	closed   bool
	client   *Client
	flight   *spawnFlight
	binCache ipc.BinaryCache
}

// NewManager creates an idle Manager without starting neowarp-edge.
func NewManager(cfg ManagerConfig) *Manager {
	return &Manager{cfg: cfg}
}

func (m *Manager) DataDir() string {
	if m == nil {
		return ""
	}
	return m.cfg.DataDir
}

// ResolveBinaryPath locates neowarp-edge[.exe] via explicit path, sibling of the
// running executable, or PATH; returns ErrBinaryNotFound when missing.
func ResolveBinaryPath(explicit string) (string, error) {
	return ipc.ResolveSiblingBinary(explicit, "neowarp-edge", ErrBinaryNotFound)
}

// Available reports whether a pre-configured endpoint or neowarp-edge binary is present.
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

// BinaryHash returns the cached SHA-256 hex digest of the sibling neowarp-edge binary.
func (m *Manager) BinaryHash() (string, error) {
	if m == nil {
		return "", ErrManagerClosed
	}
	_, hash, err := m.resolveBinaryAndHash()
	return hash, err
}

func (m *Manager) resolveBinaryAndHash() (string, string, error) {
	return m.binCache.Resolve(m.cfg.BinaryPath, "neowarp-edge", ErrBinaryNotFound)
}

func (m *Manager) DefaultEndpoint() (ipc.Endpoint, error) {
	if m == nil {
		return ipc.Endpoint{}, ErrManagerClosed
	}
	if m.cfg.DefaultEndpoint != nil {
		return *m.cfg.DefaultEndpoint, nil
	}
	return ipc.NamedEndpoint(m.cfg.DataDir, "edge")
}

func (m *Manager) Connected() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	cli := m.client
	m.mu.Unlock()
	return cli != nil && !cli.Closed()
}

func (m *Manager) dialEndpoint(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
	dialFn := m.cfg.Dialer
	if dialFn == nil {
		dialFn = Dial
	}
	return dialFn(ctx, ep)
}

// EnsureConnected returns a live Client, dialing an already-running neowarp-edge or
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

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrManagerClosed
	}
	if m.client != nil && !m.client.Closed() {
		cli := m.client
		m.mu.Unlock()
		return cli, nil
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
		if m.client != nil && !m.client.Closed() {
			cli := m.client
			m.mu.Unlock()
			return cli, nil
		}
	}
	fl := &spawnFlight{done: make(chan struct{})}
	m.flight = fl
	m.mu.Unlock()

	cli, err := m.connectOrSpawn(ctx)

	m.mu.Lock()
	if err == nil && cli != nil {
		if m.closed {
			m.flight = nil
			fl.err = ErrManagerClosed
			close(fl.done)
			m.mu.Unlock()
			_ = cli.Close()
			return nil, ErrManagerClosed
		}
		m.client = cli
	}
	fl.cli = cli
	fl.err = err
	if m.flight == fl {
		m.flight = nil
	}
	close(fl.done)
	m.mu.Unlock()
	return cli, err
}

func (m *Manager) connectOrSpawn(ctx context.Context) (*Client, error) {
	ep, err := m.DefaultEndpoint()
	if err != nil {
		return nil, err
	}
	if cli, dialErr := m.dialEndpoint(ctx, ep); dialErr == nil {
		return cli, nil
	}
	if m.cfg.DefaultEndpoint != nil {
		return nil, fmt.Errorf("edge: connect endpoint %s failed", ep.Address)
	}

	bin, hash, err := m.resolveBinaryAndHash()
	if err != nil {
		return nil, err
	}

	args := make([]string, 0, 12)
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
	if m.cfg.IdleTimeout > 0 {
		args = append(args, "-idle-timeout", m.cfg.IdleTimeout.String())
	}
	if m.cfg.PrimaryEndpoint != nil && strings.TrimSpace(m.cfg.PrimaryEndpoint.Address) != "" {
		args = append(args, "-primary-endpoint", m.cfg.PrimaryEndpoint.Address)
	}

	return ipc.SpawnAndDial(ctx, "edge", bin, args, ep, 5*time.Second, m.dialEndpoint)
}

// Call lazily connects to neowarp-edge and executes one JSON-RPC request.
func (m *Manager) Call(ctx context.Context, method string, params any, out any) error {
	cli, err := m.EnsureConnected(ctx)
	if err != nil {
		return err
	}
	err = cli.Call(ctx, method, params, out)
	if errors.Is(err, ipc.ErrClientClosed) {
		m.dropClient(cli)
		cli, err = m.EnsureConnected(ctx)
		if err != nil {
			return err
		}
		return cli.Call(ctx, method, params, out)
	}
	return err
}

// Subscribe lazily connects to neowarp-edge and subscribes to sequenced events on topic.
func (m *Manager) Subscribe(
	ctx context.Context,
	topic string,
	fn func(ipc.EventEnvelope),
) (func(), error) {
	cli, err := m.EnsureConnected(ctx)
	if err != nil {
		return nil, err
	}
	return cli.Subscribe(ctx, topic, fn)
}

func (m *Manager) Status(ctx context.Context) (rpcv1.EdgeStatusResult, error) {
	var res rpcv1.EdgeStatusResult
	err := m.Call(ctx, rpcv1.MethodEdgeStatus, nil, &res)
	return res, err
}

func (m *Manager) Shutdown(ctx context.Context, force bool) (rpcv1.EdgeShutdownResult, error) {
	var res rpcv1.EdgeShutdownResult
	err := m.Call(ctx, rpcv1.MethodEdgeShutdown, rpcv1.EdgeShutdownParams{Force: force}, &res)
	return res, err
}

func (m *Manager) dropClient(cli *Client) {
	m.mu.Lock()
	if m.client == cli {
		m.client = nil
	}
	m.mu.Unlock()
}

// Close closes any cached IPC connection without terminating a running neowarp-edge daemon.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	cli := m.client
	m.client = nil
	m.mu.Unlock()
	if cli != nil {
		_ = cli.Close()
	}
}
