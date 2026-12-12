package scheduler

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner/gpu"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/broker"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/gc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/worktree"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/datasets"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

type fakeGPUCmdRunner struct {
	stdout []byte
}

func (f fakeGPUCmdRunner) Run(_ context.Context, _ string, _ ...string) ([]byte, error) {
	return f.stdout, nil
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@neowarp.local")
	runGit("config", "user.name", "NeoWarp Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")
	return repo
}

func TestRuntimeWiringAllSubsystemsAndDeterministicClose(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "ade-data")
	repoRoot := initTempGitRepo(t)

	const gpuUUID = "GPU-11111111-2222-3333-4444-555555555555"
	envSecret := "nv_runtime_env_secret_12345678"

	rt, err := NewRuntime(ctx, RuntimeConfig{
		DataDir:  dataDir,
		RepoRoot: repoRoot,
		StoreOptions: store.OpenOptions{
			DisableDiskGuard: true,
		},
		RedactConfig: redact.Config{
			InjectedEnv: map[string]string{
				"NEOWARP_TOKEN": envSecret,
			},
		},
		GPUDiscovererOptions: []gpu.Option{
			gpu.WithCommandRunner(fakeGPUCmdRunner{
				stdout: []byte(gpuUUID + ", NVIDIA RTX 4090, 24576\n"),
			}),
		},
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })

	// 1. Verify SQLite WAL store is open at <data-dir>/automation.db.
	wantDB := filepath.Join(dataDir, DefaultDBFilename)
	if rt.DBPath != wantDB {
		t.Fatalf("DBPath = %q, want %q", rt.DBPath, wantDB)
	}
	pragmas, err := rt.DB.Pragmas(ctx)
	if err != nil || !strings.EqualFold(pragmas.JournalMode, "wal") {
		t.Fatalf("expected WAL mode, got %+v err=%v", pragmas, err)
	}

	// 2. Verify Policy Engine evaluates L0 allow and L3 mandatory approval.
	dec0, err := rt.Policy.Evaluate(ctx, policy.ActionRequest{
		RequestID:    "req-l0",
		RunID:        "run-1",
		Action:       policy.ActionReadFile,
		WorktreeRoot: repoRoot,
		TargetPaths:  []string{filepath.Join(repoRoot, "README.md")},
	}, nil)
	if err != nil || dec0.Outcome != policy.DecisionAllow {
		t.Fatalf("expected L0 allow, got %+v err=%v", dec0, err)
	}
	dec3, err := rt.Policy.Evaluate(ctx, policy.ActionRequest{
		RequestID:    "req-l3",
		RunID:        "run-1",
		Action:       policy.ActionMergePR,
		WorktreeRoot: repoRoot,
	}, nil)
	if err != nil || dec3.Outcome != policy.DecisionRequireApproval {
		t.Fatalf("expected L3 require_approval, got %+v err=%v", dec3, err)
	}

	// 3. Verify GPU discovery helper + Broker lease acquire/release.
	disc := rt.DiscoverHostGPUs(ctx, gpu.DiscoverOptions{HostID: "workstation-1"})
	if disc.DegradedMode || len(disc.GPUs) != 1 {
		t.Fatalf("unexpected GPU discovery result: %+v", disc)
	}
	lease, err := rt.Broker.Acquire(ctx, broker.LeaseAcquireRequest{
		ResourceID:       disc.GPUs[0].Mapping.ResourceID,
		RunID:            "run-1",
		JobID:            "job-1",
		HolderDomain:     broker.HostDomainWindows,
		HolderPID:        os.Getpid(),
		ProcessStartTime: 1001,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("Broker.Acquire: %v", err)
	}
	if err := rt.Broker.Release(ctx, broker.LeaseReleaseRequest{
		LeaseID:    lease.LeaseID,
		FenceToken: lease.FenceToken,
	}); err != nil {
		t.Fatalf("Broker.Release: %v", err)
	}

	// 4. Verify Worktree Manager creates & removes controlled branch worktree.
	if rt.Worktrees == nil {
		t.Fatal("expected Worktrees manager to be initialized for RepoRoot")
	}
	wt, err := rt.Worktrees.Create(ctx, worktree.CreateRequest{
		GoalID: "g1",
		TaskID: "t1",
	})
	if err != nil {
		t.Fatalf("Worktrees.Create: %v", err)
	}
	if err := rt.Worktrees.Remove(ctx, wt.ID, true); err != nil {
		t.Fatalf("Worktrees.Remove: %v", err)
	}

	// 5. Verify Datasets Registry registers & verifies read-only external dataset.
	dsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dsDir, "sample.txt"), []byte("dataset-bytes"), 0o644); err != nil {
		t.Fatalf("write dataset file: %v", err)
	}
	if _, err := rt.Datasets.Register(ctx, datasets.RegisterRequest{
		DatasetID: "ds-1",
		Name:      "Sample",
		RootPath:  dsDir,
	}); err != nil {
		t.Fatalf("Datasets.Register: %v", err)
	}
	ver, err := rt.Datasets.VerifyManifest(ctx, "ds-1")
	if err != nil || !ver.Valid {
		t.Fatalf("Datasets.VerifyManifest: ver=%+v err=%v", ver, err)
	}

	// 6. Verify GC Collector sweeps & records verifiable immutable audit chain.
	artRoot := t.TempDir()
	ckptPath := filepath.Join(artRoot, "ckpt-1.bin")
	if err := os.WriteFile(ckptPath, []byte("weights"), 0o644); err != nil {
		t.Fatalf("write ckpt: %v", err)
	}
	loss := 0.25
	gcRes, err := rt.GC.Sweep(ctx, gc.SweepRequest{
		RunID:        "run-1",
		ArtifactRoot: artRoot,
		Policy:       researchv1.DefaultCheckpointGCPolicy("val_loss", false),
		Checkpoints: []researchv1.CheckpointRecord{{
			CheckpointID: "ckpt-1",
			RunID:        "run-1",
			Step:         1,
			Path:         "ckpt-1.bin",
			SHA256:       strings.Repeat("a", 64),
			SizeBytes:    7,
			MetricValue:  &loss,
			CreatedAt:    time.Now().UTC(),
		}},
		DryRun: true,
	})
	if err != nil || len(gcRes.KeptIDs) != 1 {
		t.Fatalf("GC.Sweep: res=%+v err=%v", gcRes, err)
	}
	if err := rt.GCAudit.VerifyIntegrity(); err != nil {
		t.Fatalf("GCAudit.VerifyIntegrity: %v", err)
	}

	// 7. Verify Redacted Logger scrubs secrets before bytes reach output.
	var logBuf bytes.Buffer
	logger, lw, err := rt.NewRedactedLogger(&logBuf, nil)
	if err != nil {
		t.Fatalf("NewRedactedLogger: %v", err)
	}
	logger.Info("testing log", "secret", envSecret, "auth", "Authorization: Bearer sk_live_log_secret_123456")
	if err := lw.Close(); err != nil {
		t.Fatalf("logWriter.Close: %v", err)
	}
	if strings.Contains(logBuf.String(), envSecret) ||
		strings.Contains(logBuf.String(), "sk_live_log_secret_123456") {
		t.Fatalf("plaintext secret leaked to redacted logger: %s", logBuf.String())
	}

	// 8. Verify deterministic, idempotent Close() releases all file handles cleanly.
	if err := rt.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := os.RemoveAll(dataDir); err != nil {
		t.Fatalf("os.RemoveAll(%s) after Close failed (leaked handles?): %v", dataDir, err)
	}
}
