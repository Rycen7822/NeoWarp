package scheduler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/runner/gpu"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/broker"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/gc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/worktree"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/datasets"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
)

const (
	// DefaultDBFilename is the canonical SQLite WAL filename inside data-dir.
	DefaultDBFilename = "automation.db"
	// DefaultJournalRelPath is the runner journal relative path inside data-dir.
	DefaultJournalRelPath = "journal/runner.jsonl"
	// DefaultDatasetsRelPath is the dataset index relative path inside data-dir.
	DefaultDatasetsRelPath = "datasets/index.json"
	// DefaultGCAuditRelPath is the checkpoint GC audit log relative path inside data-dir.
	DefaultGCAuditRelPath = "gc/audit.jsonl"
)

// RuntimeConfig configures the wired headless ADE daemon runtime.
type RuntimeConfig struct {
	// DataDir is the persistent daemon data directory. Required unless DBPath is set.
	DataDir string
	// DBPath overrides the default <DataDir>/automation.db path when non-empty.
	DBPath string
	// StoreOptions customizes store.Open (Path is set from DBPath/DataDir).
	StoreOptions store.OpenOptions

	// RepoRoot optionally initializes worktree.Manager for a Git repository.
	RepoRoot string
	// WorktreeConfig optionally overrides worktree.DefaultConfig(RepoRoot).
	WorktreeConfig *worktree.Config

	// RedactConfig configures the mandatory pre-persistence redaction pipeline.
	RedactConfig redact.Config
	// PolicyConfig overrides policy.DefaultEngineConfig when non-nil.
	PolicyConfig *policy.EngineConfig
	// BrokerOptions configures the GPU & 4-tier budget broker.
	BrokerOptions []broker.Option
	// GPUDiscovererOptions customizes the cross-host NVIDIA GPU discoverer.
	GPUDiscovererOptions []gpu.Option
	// DatasetOptions customizes datasets.OpenRegistry.
	DatasetOptions []datasets.RegistryOption
	// GCOptions appends extra gc.CollectorOption values (FileAuditLog is attached automatically).
	GCOptions []gc.CollectorOption

	// EngineConfig configures the durable scheduler.Engine. OnReleaseWriterLock
	// is automatically chained with SQLiteSchedulerStore.ReleaseWriterLock().
	EngineConfig EngineConfig
}

// Runtime owns all wired headless ADE daemon subsystems and provides
// deterministic Close() teardown with zero leaked handles.
type Runtime struct {
	DataDir       string
	DBPath        string
	DB            *store.Store
	Store         *SQLiteSchedulerStore
	Engine        *Engine
	Redactor      *redact.Pipeline
	RedactAudit   *redact.AuditAggregator
	Policy        *policy.Engine
	Broker        *broker.Broker
	GPUDiscoverer *gpu.Discoverer
	Worktrees     *worktree.Manager
	Datasets      *datasets.Registry
	GCAudit       *gc.FileAuditLog
	GC            *gc.Collector
	Journal       *journal.FileJournal

	closeOnce sync.Once
	closeErr  error
}

// NewRuntime initializes and wires the durable SQLite WAL store, redaction
// pipeline, L0-L3 policy engine, GPU/budget broker, optional worktree manager,
// read-only dataset registry, bounded checkpoint GC collector, runner journal,
// and event-driven scheduler engine.
func NewRuntime(ctx context.Context, cfg RuntimeConfig) (*Runtime, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	dataDir, dbPath, err := resolveRuntimePaths(cfg.DataDir, cfg.DBPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("scheduler runtime: create data-dir %s: %w", dataDir, err)
	}

	redactor, err := redact.NewPipeline(cfg.RedactConfig)
	if err != nil {
		return nil, fmt.Errorf("scheduler runtime: init redactor: %w", err)
	}
	audit := redact.NewAuditAggregator()

	sOpts := cfg.StoreOptions
	sOpts.Path = dbPath
	db, err := store.Open(ctx, sOpts)
	if err != nil {
		return nil, fmt.Errorf("scheduler runtime: open sqlite store %s: %w", dbPath, err)
	}

	var cleanupFns []func()
	rollback := func() {
		for i := len(cleanupFns) - 1; i >= 0; i-- {
			cleanupFns[i]()
		}
	}
	cleanupFns = append(cleanupFns, func() { _ = db.Close() })

	sqlStore, err := NewSQLiteSchedulerStore(db, SQLiteStoreOptions{
		Redactor: redactor,
		Audit:    audit,
		OwnsDB:   true,
	})
	if err != nil {
		rollback()
		return nil, fmt.Errorf("scheduler runtime: wrap sqlite store: %w", err)
	}

	pCfg := policy.DefaultEngineConfig()
	if cfg.PolicyConfig != nil {
		pCfg = *cfg.PolicyConfig
	}
	pol, err := policy.NewEngine(pCfg)
	if err != nil {
		rollback()
		return nil, fmt.Errorf("scheduler runtime: init policy engine: %w", err)
	}

	brk, err := broker.NewBroker(cfg.BrokerOptions...)
	if err != nil {
		rollback()
		return nil, fmt.Errorf("scheduler runtime: init broker: %w", err)
	}

	gpuDisc := gpu.NewDiscoverer(cfg.GPUDiscovererOptions...)

	var wtMgr *worktree.Manager
	if cfg.WorktreeConfig != nil {
		wtMgr, err = worktree.NewManager(*cfg.WorktreeConfig)
		if err != nil {
			rollback()
			return nil, fmt.Errorf("scheduler runtime: init worktree manager: %w", err)
		}
	} else if strings.TrimSpace(cfg.RepoRoot) != "" {
		wtMgr, err = worktree.NewManager(worktree.DefaultConfig(cfg.RepoRoot))
		if err != nil {
			rollback()
			return nil, fmt.Errorf("scheduler runtime: init worktree manager: %w", err)
		}
	}

	dsPath := filepath.Join(dataDir, filepath.FromSlash(DefaultDatasetsRelPath))
	dsReg, err := datasets.OpenRegistry(dsPath, cfg.DatasetOptions...)
	if err != nil {
		rollback()
		return nil, fmt.Errorf("scheduler runtime: open dataset registry: %w", err)
	}

	gcAuditPath := filepath.Join(dataDir, filepath.FromSlash(DefaultGCAuditRelPath))
	gcAudit, err := gc.OpenFileAuditLog(gcAuditPath)
	if err != nil {
		rollback()
		return nil, fmt.Errorf("scheduler runtime: open gc audit log: %w", err)
	}
	gcOpts := make([]gc.CollectorOption, 0, 1+len(cfg.GCOptions))
	gcOpts = append(gcOpts, gc.WithAuditSink(gcAudit))
	gcOpts = append(gcOpts, cfg.GCOptions...)
	gcCol := gc.NewCollector(gcOpts...)

	var fj *journal.FileJournal
	engCfg := cfg.EngineConfig
	if engCfg.Journal == nil {
		jPath := filepath.Join(dataDir, filepath.FromSlash(DefaultJournalRelPath))
		if _, statErr := os.Stat(jPath); statErr == nil {
			opened, jerr := journal.Open(jPath)
			if jerr != nil {
				rollback()
				return nil, fmt.Errorf("scheduler runtime: open runner journal %s: %w", jPath, jerr)
			}
			fj = opened
			cleanupFns = append(cleanupFns, func() { _ = fj.Close() })
			engCfg.Journal = fj
		} else if !errors.Is(statErr, os.ErrNotExist) {
			rollback()
			return nil, fmt.Errorf("scheduler runtime: stat runner journal %s: %w", jPath, statErr)
		}
	}

	origRelease := engCfg.OnReleaseWriterLock
	engCfg.OnReleaseWriterLock = func() error {
		var errs []error
		if err := sqlStore.ReleaseWriterLock(); err != nil {
			errs = append(errs, err)
		}
		if origRelease != nil {
			if err := origRelease(); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}

	eng := NewEngine(sqlStore, engCfg)
	return &Runtime{
		DataDir:       dataDir,
		DBPath:        dbPath,
		DB:            db,
		Store:         sqlStore,
		Engine:        eng,
		Redactor:      redactor,
		RedactAudit:   audit,
		Policy:        pol,
		Broker:        brk,
		GPUDiscoverer: gpuDisc,
		Worktrees:     wtMgr,
		Datasets:      dsReg,
		GCAudit:       gcAudit,
		GC:            gcCol,
		Journal:       fj,
	}, nil
}

// DiscoverHostGPUs probes the local host (Windows and optional WSL2 distros)
// via the runtime's gpu.Discoverer, unifying physical GPUs onto canonical
// broker resource IDs with degraded single-slot fallback when NVML is absent.
func (r *Runtime) DiscoverHostGPUs(ctx context.Context, opts gpu.DiscoverOptions) gpu.DiscoveryResult {
	if r == nil || r.GPUDiscoverer == nil {
		return DiscoverHostGPUs(ctx, opts)
	}
	return r.GPUDiscoverer.Discover(ctx, opts)
}

// DiscoverHostGPUs is a standalone helper that probes host GPUs using
// gpu.NewDiscoverer and maps observations to canonical broker resource IDs.
func DiscoverHostGPUs(
	ctx context.Context, opts gpu.DiscoverOptions, discovererOpts ...gpu.Option,
) gpu.DiscoveryResult {
	return gpu.NewDiscoverer(discovererOpts...).Discover(ctx, opts)
}

// NewRedactedLogger creates a slog.Logger whose output is scrubbed line-by-line
// through the runtime's redact.Pipeline before any bytes reach dst. Callers
// should close the returned *redact.StreamWriter on shutdown to flush tail bytes.
func (r *Runtime) NewRedactedLogger(
	dst io.Writer, opts *slog.HandlerOptions,
) (*slog.Logger, *redact.StreamWriter, error) {
	if r == nil || r.Redactor == nil {
		return nil, nil, errors.New("scheduler runtime: redactor is nil")
	}
	return NewRedactedLogger(r.Redactor, r.RedactAudit, dst, opts)
}

// NewRedactedLogger wraps dst in a streaming redact.StreamWriter (SourceStderr)
// so daemon logs never emit plaintext secrets.
func NewRedactedLogger(
	pipeline *redact.Pipeline,
	audit *redact.AuditAggregator,
	dst io.Writer,
	opts *slog.HandlerOptions,
) (*slog.Logger, *redact.StreamWriter, error) {
	if dst == nil {
		dst = io.Discard
	}
	sw, err := pipeline.NewStderrWriter(dst, audit)
	if err != nil {
		return nil, nil, err
	}
	return slog.New(slog.NewTextHandler(sw, opts)), sw, nil
}

// Close deterministically and idempotently releases all runtime resources
// (runner journal and SQLite writer/reader pools).
func (r *Runtime) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		var errs []error
		if r.Journal != nil {
			if err := r.Journal.Close(); err != nil && !errors.Is(err, journal.ErrJournalClosed) {
				errs = append(errs, fmt.Errorf("close journal: %w", err))
			}
		}
		if r.Store != nil {
			if err := r.Store.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close sqlite scheduler store: %w", err))
			}
		}
		r.closeErr = errors.Join(errs...)
	})
	return r.closeErr
}

func resolveRuntimePaths(dataDir, dbPath string) (string, string, error) {
	trimmedDir := strings.TrimSpace(dataDir)
	trimmedDB := strings.TrimSpace(dbPath)
	if trimmedDir == "" && trimmedDB == "" {
		return "", "", errors.New("scheduler runtime: data_dir or db_path is required")
	}
	if trimmedDB == "" {
		absDir, err := filepath.Abs(trimmedDir)
		if err != nil {
			return "", "", fmt.Errorf("scheduler runtime: abs data_dir: %w", err)
		}
		return absDir, filepath.Join(absDir, DefaultDBFilename), nil
	}
	absDB, err := filepath.Abs(trimmedDB)
	if err != nil {
		return "", "", fmt.Errorf("scheduler runtime: abs db_path: %w", err)
	}
	if trimmedDir == "" {
		return filepath.Dir(absDB), absDB, nil
	}
	absDir, err := filepath.Abs(trimmedDir)
	if err != nil {
		return "", "", fmt.Errorf("scheduler runtime: abs data_dir: %w", err)
	}
	return absDir, absDB, nil
}
