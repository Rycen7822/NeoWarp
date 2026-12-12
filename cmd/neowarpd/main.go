package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
)

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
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
	fs.BoolVar(&cfg.Check, "check", false, "run headless self-check and exit")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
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
	return runDaemonWithOptions(parentCtx, cfg, stdin, stdout, stderr, daemonOptions{})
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

	// Acquire single-instance lock BEFORE opening automation.db so a second
	// concurrent neowarpd fails fast without contending on SQLite locks.
	if !cfg.Stdio {
		lock, err := ipc.AcquireInstanceLock(cfg.DataDir)
		if err != nil {
			return err
		}
		defer func() { _ = lock.Release() }()
	}

	// Logs ALWAYS go to stderr through redact.Pipeline so stdout stays strictly
	// protocol-only and zero plaintext secrets can ever enter daemon logs.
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

	if opts.OnReady != nil {
		opts.OnReady(d)
	}

	if cfg.Stdio {
		serveErr := ipc.ServeStdio(ctx, d.server, stdin, stdout)
		cancel()
		<-engDone
		return serveErr
	}

	ep, err := resolveEndpoint(d.cfg, d.cfg.DataDir)
	if err != nil {
		cancel()
		<-engDone
		return err
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		cancel()
		<-engDone
		return err
	}
	defer func() { _ = ln.Close() }()

	logger.Info(
		"neowarpd listening",
		"transport", ep.Kind,
		"address", ep.Address,
		"data_dir", d.cfg.DataDir,
		"db_path", d.runtime.DBPath,
	)
	serveErr := d.server.Serve(ctx, ln)
	cancel()
	<-engDone
	return serveErr
}
