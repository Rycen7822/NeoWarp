package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/redact"
)

func resolveVersionFromExe(exePath string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(exePath), "\\", "/")
	if clean == "" {
		return ""
	}
	parts := strings.Split(clean, "/")
	for i := len(parts) - 2; i >= 1; i-- {
		if strings.EqualFold(parts[i-1], "versions") {
			if ver := strings.TrimSpace(parts[i]); ver != "" && ver != "." && ver != ".." {
				return ver
			}
		}
	}
	return ""
}

func main() {
	applyDefaultDaemonGCConfig()
	os.Exit(runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func applyDefaultDaemonGCConfig() {
	if _, set := os.LookupEnv("GOGC"); !set {
		debug.SetGCPercent(50)
	}
	if _, set := os.LookupEnv("GOMEMLIMIT"); !set {
		debug.SetMemoryLimit(192 << 20)
	}
}

func parseFlags(args []string, stderr io.Writer) (Config, error) {
	fs := flag.NewFlagSet("neowarpd", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var cfg Config
	fs.BoolVar(&cfg.ShowVersion, "version", false, "print neowarpd version and exit")
	fs.BoolVar(&cfg.Stdio, "stdio", false, "serve JSON-RPC 2.0 on stdin/stdout (logs to stderr)")
	fs.StringVar(&cfg.Pipe, "pipe", "", "Windows named pipe path override")
	fs.StringVar(&cfg.Socket, "socket", "", "Unix domain socket path override")
	fs.StringVar(&cfg.DataDir, "data-dir", "", "persistent daemon data directory")
	fs.StringVar(&cfg.Role, "role", RoleAll, "daemon service role: all, tools, or runtime")
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", 30*time.Second, "auto-exit timeout when idle (0 disables)")
	fs.BoolVar(&cfg.KeepAlive, "keep-alive", false, "suppress idle auto-exit until disabled via RPC")
	fs.BoolVar(&cfg.Check, "check", false, "run headless self-check and exit")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	normRole, err := normalizeRole(cfg.Role)
	if err != nil {
		return Config{}, err
	}
	cfg.Role = normRole
	return cfg, nil
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if isControlPlaneSubcommand(args) {
		return runControlPlaneCLI(args, stdout, stderr)
	}
	cfg, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if cfg.ShowVersion {
		_, _ = fmt.Fprintf(stdout, "neowarpd %s\n", effectiveDaemonVersion())
		return 0
	}
	if cfg.Check {
		if err := runCheck(cfg, stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "neowarpd check failed: %v\n", err)
			return 1
		}
		return 0
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	if err := runDaemon(ctx, cfg, stdin, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarpd error: %v\n", err)
		return 1
	}
	return 0
}

func runDaemon(parentCtx context.Context, cfg Config, stdin io.Reader, stdout, stderr io.Writer) error {
	return runDaemonWithOptions(parentCtx, cfg, stdin, stdout, stderr, daemonOptions{
		EnableLiveAdapters: os.Getenv("NEOWARP_DISABLE_LIVE_ADAPTERS") != "1",
	})
}

func runDaemonWithOptions(
	parentCtx context.Context,
	cfg Config,
	stdin io.Reader,
	stdout, stderr io.Writer,
	opts daemonOptions,
) error {
	dataDir, err := resolveDataDir(cfg.DataDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data-dir %s: %w", dataDir, err)
	}
	cfg.DataDir = dataDir

	role, err := normalizeRole(cfg.Role)
	if err != nil {
		return err
	}
	cfg.Role = role

	var lock ipc.InstanceLock
	var lockOnce sync.Once
	releaseLock := func() {
		lockOnce.Do(func() {
			if lock != nil {
				_ = lock.Release()
				lock = nil
			}
		})
	}
	if !cfg.Stdio {
		lock, err = acquireRoleInstanceLockWithRetry(parentCtx, cfg.DataDir, cfg.Role)
		if err != nil {
			return err
		}
		defer releaseLock()
	}

	pipeline, err := redact.NewPipeline(opts.RedactConfig)
	if err != nil {
		return fmt.Errorf("init log redactor: %w", err)
	}
	logger, logWriter, err := newRedactedLogger(
		pipeline, nil, stderr, &slog.HandlerOptions{Level: slog.LevelInfo},
	)
	if err != nil {
		return fmt.Errorf("init redacted logger: %w", err)
	}
	defer func() { _ = logWriter.Close() }()

	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	d, err := newDaemonWithOptions(ctx, cfg, logger, cancel, opts)
	if err != nil {
		return err
	}
	defer d.Close()

	if opts.OnReady != nil {
		opts.OnReady(d)
	}

	if cfg.Stdio {
		return ipc.ServeStdio(ctx, d.server, stdin, stdout)
	}

	ep, err := resolveEndpoint(d.cfg, d.cfg.DataDir)
	if err != nil {
		return err
	}
	ln, err := listenPrimaryWithRetry(ctx, ep)
	if err != nil {
		return err
	}
	primaryTracker := newPrimaryConnTracker(ln)
	var lnOnce sync.Once
	closePrimaryLn := func() {
		lnOnce.Do(func() { _ = primaryTracker.Close() })
	}
	defer closePrimaryLn()

	leaseRole := leaseRoleForDaemonRole(d.cfg.Role)
	var leaseMu sync.Mutex
	leasePath, _ := ipc.WriteHostLease(d.cfg.DataDir, ipc.HostLease{
		Role:            leaseRole,
		Version:         effectiveDaemonVersion(),
		BinaryHash:      d.binaryHash,
		EndpointKind:    string(ep.Kind),
		EndpointAddress: ep.Address,
	})
	defer func() {
		leaseMu.Lock()
		lp := leasePath
		leaseMu.Unlock()
		if strings.TrimSpace(lp) != "" {
			ipc.RemoveHostLease(lp)
		}
	}()
	d.setRuntimeHooks(
		releaseLock,
		closePrimaryLn,
		func(drainAddr string) {
			primaryTracker.waitAndReleasePrimary(ctx, drainAddr, closePrimaryLn, releaseLock)
		},
		func(drainEP ipc.Endpoint) {
			if lp, lerr := ipc.WriteHostLease(d.cfg.DataDir, ipc.HostLease{
				Role:            leaseRole,
				Version:         effectiveDaemonVersion(),
				BinaryHash:      d.binaryHash,
				EndpointKind:    string(drainEP.Kind),
				EndpointAddress: drainEP.Address,
				Draining:        true,
			}); lerr == nil {
				leaseMu.Lock()
				leasePath = lp
				leaseMu.Unlock()
			}
		},
	)
	if d.cfg.Role != RoleTools {
		_ = ipc.SignalUIWake(d.cfg.DataDir)
	}

	logger.Info(
		"neowarpd listening",
		"role", d.cfg.Role,
		"transport", ep.Kind,
		"address", ep.Address,
		"data_dir", d.cfg.DataDir,
		"db_path", d.dbPath,
	)
	serveErr := d.server.Serve(ctx, primaryTracker)
	d.waitHandoffDrain()
	return serveErr
}

type primaryConnTracker struct {
	ipc.Listener

	mu           sync.Mutex
	conns        map[*trackedPrimaryConn]struct{}
	handoffToken []byte
	caller       *trackedPrimaryConn
	flushed      bool
	flushedCh    chan struct{}
	allClosedCh  chan struct{}
}

type trackedPrimaryConn struct {
	net.Conn
	tracker   *primaryConnTracker
	closeOnce sync.Once
}

func newPrimaryConnTracker(ln ipc.Listener) *primaryConnTracker {
	return &primaryConnTracker{
		Listener:  ln,
		conns:     make(map[*trackedPrimaryConn]struct{}),
		flushedCh: make(chan struct{}),
	}
}

func (t *primaryConnTracker) Accept() (net.Conn, error) {
	c, err := t.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &trackedPrimaryConn{Conn: c, tracker: t}
	t.mu.Lock()
	t.conns[tc] = struct{}{}
	t.mu.Unlock()
	return tc, nil
}

func (c *trackedPrimaryConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil && n > 0 {
		c.tracker.onWrite(c, p[:n])
	}
	return n, err
}

func (c *trackedPrimaryConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		err = c.Conn.Close()
		c.tracker.onClose(c)
	})
	return err
}

func (t *primaryConnTracker) onWrite(tc *trackedPrimaryConn, data []byte) {
	t.mu.Lock()
	tok := t.handoffToken
	if len(tok) == 0 || t.flushed {
		t.mu.Unlock()
		return
	}
	if bytes.Contains(data, []byte(`"handoff_accepted":true`)) && bytes.Contains(data, tok) {
		t.caller = tc
		t.flushed = true
		close(t.flushedCh)
	}
	t.mu.Unlock()
}

func (t *primaryConnTracker) onClose(tc *trackedPrimaryConn) {
	t.mu.Lock()
	delete(t.conns, tc)
	if len(t.conns) == 0 && t.allClosedCh != nil {
		select {
		case <-t.allClosedCh:
		default:
			close(t.allClosedCh)
		}
	}
	t.mu.Unlock()
}

func (t *primaryConnTracker) beginHandoff(drainAddr string) <-chan struct{} {
	tok, _ := json.Marshal(drainAddr)
	t.mu.Lock()
	t.handoffToken = tok
	if t.allClosedCh == nil {
		t.allClosedCh = make(chan struct{})
		if len(t.conns) == 0 {
			close(t.allClosedCh)
		}
	}
	ch := t.flushedCh
	t.mu.Unlock()
	return ch
}

func (t *primaryConnTracker) closeNonCallerConns() {
	t.mu.Lock()
	toClose := make([]*trackedPrimaryConn, 0, len(t.conns))
	for c := range t.conns {
		if c != t.caller {
			toClose = append(toClose, c)
		}
	}
	t.mu.Unlock()
	for _, c := range toClose {
		_ = c.Close()
	}
}

func (t *primaryConnTracker) closeAllConns() {
	t.mu.Lock()
	toClose := make([]*trackedPrimaryConn, 0, len(t.conns))
	for c := range t.conns {
		toClose = append(toClose, c)
	}
	t.mu.Unlock()
	for _, c := range toClose {
		_ = c.Close()
	}
}

func (t *primaryConnTracker) waitAndReleasePrimary(
	ctx context.Context,
	drainAddr string,
	closePrimaryLn, releaseLock func(),
) {
	flushedCh := t.beginHandoff(drainAddr)
	if closePrimaryLn != nil {
		closePrimaryLn()
	}
	go func() {
		flushTimer := time.NewTimer(150 * time.Millisecond)
		select {
		case <-flushedCh:
			flushTimer.Stop()
		case <-flushTimer.C:
		case <-ctx.Done():
			flushTimer.Stop()
		}
		t.closeNonCallerConns()

		t.mu.Lock()
		allClosedCh := t.allClosedCh
		remaining := len(t.conns)
		t.mu.Unlock()
		if remaining > 0 && allClosedCh != nil {
			grace := time.NewTimer(250 * time.Millisecond)
			select {
			case <-allClosedCh:
				grace.Stop()
			case <-grace.C:
			case <-ctx.Done():
				grace.Stop()
			}
		}
		t.closeAllConns()
		if releaseLock != nil {
			releaseLock()
		}
	}()
}

func acquireRoleInstanceLockWithRetry(ctx context.Context, dataDir, role string) (ipc.InstanceLock, error) {
	lock, err := acquireRoleInstanceLock(dataDir, role)
	if err == nil || !errors.Is(err, ipc.ErrInstanceAlreadyRunning) {
		return lock, err
	}
	leaseRole := leaseRoleForDaemonRole(role)
	leases := ipc.ListLiveHostLeases(dataDir, leaseRole)
	if len(leases) == 0 {
		return acquireRoleInstanceLock(dataDir, role)
	}
	if !onlyDrainingHostLeases(leases) {
		return nil, err
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		t := time.NewTimer(15 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
		lock, err = acquireRoleInstanceLock(dataDir, role)
		if err == nil || !errors.Is(err, ipc.ErrInstanceAlreadyRunning) {
			return lock, err
		}
		leases = ipc.ListLiveHostLeases(dataDir, leaseRole)
		if len(leases) > 0 && !onlyDrainingHostLeases(leases) {
			return nil, err
		}
	}
	return nil, err
}

func onlyDrainingHostLeases(leases []ipc.HostLease) bool {
	if len(leases) == 0 {
		return false
	}
	for _, l := range leases {
		if !l.Draining {
			return false
		}
	}
	return true
}

func listenPrimaryWithRetry(ctx context.Context, ep ipc.Endpoint) (ipc.Listener, error) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		ln, err := ipc.Listen(ep)
		if err == nil || !errors.Is(err, ipc.ErrInstanceAlreadyRunning) {
			return ln, err
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, err
		}
		t := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}
