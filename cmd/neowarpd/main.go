package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/redact"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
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
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", 30*time.Second, "auto-exit timeout when idle (0 disables)")
	fs.BoolVar(&cfg.KeepAlive, "keep-alive", false, "suppress idle auto-exit until disabled via RPC")
	fs.BoolVar(&cfg.Check, "check", false, "run headless self-check and exit")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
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
		_, _ = fmt.Fprintf(stdout, "neowarpd %s\n", version)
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

	if !cfg.Stdio {
		lock, err := ipc.AcquireInstanceLock(cfg.DataDir)
		if err != nil {
			return err
		}
		defer func() { _ = lock.Release() }()
	}

	pipeline, err := redact.NewPipeline(opts.RedactConfig)
	if err != nil {
		return fmt.Errorf("init log redactor: %w", err)
	}
	logger, logWriter, err := scheduler.NewRedactedLogger(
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

	if _, err := d.engine.ReconcileOutbox(ctx); err != nil {
		return fmt.Errorf("startup outbox reconcile: %w", err)
	}

	engDone := make(chan error, 1)
	go func() {
		engDone <- d.engine.Run(ctx)
	}()
	defer func() {
		cancel()
		<-engDone
	}()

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
	ln, err := ipc.Listen(ep)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	_ = ipc.SignalUIWake(d.cfg.DataDir)

	logger.Info(
		"neowarpd listening",
		"transport", ep.Kind,
		"address", ep.Address,
		"data_dir", d.cfg.DataDir,
		"db_path", d.runtime.DBPath,
	)
	return d.server.Serve(ctx, ln)
}
