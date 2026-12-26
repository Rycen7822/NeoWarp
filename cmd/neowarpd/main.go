package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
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
		lock, err = acquireRoleInstanceLock(cfg.DataDir, cfg.Role)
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
	var lnOnce sync.Once
	closePrimaryLn := func() {
		lnOnce.Do(func() { _ = ln.Close() })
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
	d.setRuntimeHooks(releaseLock, closePrimaryLn, func(drainEP ipc.Endpoint) {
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
	})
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
	serveErr := d.server.Serve(ctx, ln)
	d.waitHandoffDrain()
	return serveErr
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
