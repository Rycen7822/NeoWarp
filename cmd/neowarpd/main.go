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
	// Logs ALWAYS go to stderr so stdio stdout stays strictly protocol-only.
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	d, err := newDaemon(cfg, logger, cancel)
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

	if cfg.Stdio {
		serveErr := ipc.ServeStdio(ctx, d.server, stdin, stdout)
		cancel()
		<-engDone
		return serveErr
	}

	// Single-instance lock prevents split-brain writers on the same data-dir.
	lock, err := ipc.AcquireInstanceLock(d.cfg.DataDir)
	if err != nil {
		cancel()
		<-engDone
		return err
	}
	defer func() { _ = lock.Release() }()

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

	logger.Info("neowarpd listening", "transport", ep.Kind, "address", ep.Address, "data_dir", d.cfg.DataDir)
	serveErr := d.server.Serve(ctx, ln)
	cancel()
	<-engDone
	return serveErr
}
