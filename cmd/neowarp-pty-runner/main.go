package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/Rycen7822/NeoWarp/internal/buildinfo"
	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	runnerpty "github.com/Rycen7822/NeoWarp/internal/runner/pty"
	"github.com/egoist/mygo/plugins/terminal/core"
)

var version = buildinfo.Version

type healthReport struct {
	Version     string           `json:"version"`
	VTSupported bool             `json:"vt_supported"`
	VTLoaded    bool             `json:"vt_loaded"`
	VTLibrary   string           `json:"vt_library,omitempty"`
	ConPTYDLL   string           `json:"conpty_dll,omitempty"`
	LiveHandles core.LiveHandles `json:"live_handles"`
}

type stdioRW struct {
	io.Reader
	io.Writer
}

func main() {
	showVersion := flag.Bool("version", false, "print neowarp-pty-runner version and exit")
	healthCheck := flag.Bool("health", false, "verify headless terminal/core readiness and exit")
	serveMode := flag.Bool("serve", false, "serve runnerv1 binary frame protocol over stdio")
	vtLib := flag.String("vt-lib", "", "explicit path to libghostty-vt shared library")
	conptyDLL := flag.String("conpty-dll", "", "explicit path to Windows conpty.dll")
	journalPath := flag.String("journal", "", "path to durable runner-local JSONL job journal")
	maxQueueFrames := flag.Int(
		"max-queue-frames", runnerpty.DefaultMaxQueueFrames,
		"per-client Mirror queue frame cap before slow-consumer Reset",
	)
	maxQueueBytes := flag.Int(
		"max-queue-bytes", runnerpty.DefaultMaxQueueBytes,
		"per-client Mirror queue byte cap before slow-consumer Reset",
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("neowarp-pty-runner %s\n", version)
		return
	}
	if *conptyDLL != "" {
		core.SetDefaultConPTYDLL(*conptyDLL)
	}
	if *healthCheck {
		if err := runHealth(*vtLib); err != nil {
			fmt.Fprintf(os.Stderr, "neowarp-pty-runner health check failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if *serveMode {
		if err := runServe(*vtLib, *conptyDLL, *journalPath, *maxQueueFrames, *maxQueueBytes); err != nil {
			fmt.Fprintf(os.Stderr, "neowarp-pty-runner serve failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	fmt.Printf(
		"neowarp-pty-runner %s (headless terminal core ready; vt_supported=%v)\n",
		version, core.Supported(),
	)
}

func runHealth(vtLib string) error {
	opts := core.LoadOptions{ExplicitPath: vtLib}
	if err := core.Load(opts); err != nil {
		return err
	}
	sess, err := core.NewSession(core.SessionOptions{
		ID:            "health-smoke",
		Offline:       true,
		Cols:          80,
		Rows:          24,
		NoExitMessage: true,
	})
	if err != nil {
		return err
	}
	sess.Feed([]byte("neowarp-pty-runner-ok"))
	if err := sess.Close(); err != nil {
		return err
	}
	rep := healthReport{
		Version:     version,
		VTSupported: core.Supported(),
		VTLoaded:    core.Loaded(),
		VTLibrary:   core.LoadedPath(),
		ConPTYDLL:   core.DefaultConPTYDLL(),
		LiveHandles: core.LiveStats(),
	}
	enc := json.NewEncoder(os.Stdout)
	return enc.Encode(rep)
}

func runServe(vtLib, conptyDLL, journalPath string, maxQueueFrames, maxQueueBytes int) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var jobJournal runner.Journal
	if journalPath != "" {
		fj, err := journal.Open(journalPath)
		if err != nil {
			return fmt.Errorf("open journal: %w", err)
		}
		defer func() { _ = fj.Close() }()
		if _, err := fj.Reconcile(ctx, journal.OSProcessInspector()); err != nil {
			return fmt.Errorf("reconcile journal: %w", err)
		}
		jobJournal = fj
	} else {
		jobJournal = journal.NewMemoryJournal()
	}

	qOpts := runnerpty.AttachmentOptions{
		MaxQueueFrames: maxQueueFrames,
		MaxQueueBytes:  maxQueueBytes,
	}
	mgr := runnerpty.NewManager(runnerpty.ManagerOptions{
		Journal:          jobJournal,
		LoadOptions:      core.LoadOptions{ExplicitPath: vtLib},
		ConPTYDLL:        conptyDLL,
		DefaultQueueOpts: qOpts,
	})
	defer func() { _ = mgr.Close() }()

	err := runnerpty.ServeConn(ctx, stdioRW{Reader: os.Stdin, Writer: os.Stdout}, mgr, runnerpty.ServerOptions{
		RunnerName: "neowarp-pty-runner " + version,
		QueueOpts:  qOpts,
	})
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return err
}
