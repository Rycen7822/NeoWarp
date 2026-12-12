package chaos_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler"
	"github.com/Rycen7822/NeoWarp/internal/store"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// manualClock provides a thread-safe deterministic wall + monotonic clock for
// zero-sleep scheduling, lease expiry, and clock-jump fault injection.
type manualClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newManualClock(start time.Time) *manualClock {
	return &manualClock{
		wall: start.UTC(),
		mono: time.Second,
	}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *manualClock) WallNow() time.Time {
	return c.Now()
}

func (c *manualClock) MonotonicNow() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(d)
	c.mono += d
	c.mu.Unlock()
}

func (c *manualClock) JumpWall(d time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(d)
	c.mu.Unlock()
}

func (c *manualClock) JumpMonotonic(d time.Duration) {
	c.mu.Lock()
	c.mono += d
	c.mu.Unlock()
}

// waitUntil polls cond on a short bounded ticker until it returns true or
// timeout expires. Used only for cross-goroutine IPC/server state edges.
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatalf("timed out after %v waiting for %s", timeout, desc)
		case <-tick.C:
			if cond() {
				return
			}
		}
	}
}

func newSQLiteSchedulerStore(s *store.Store) *scheduler.SQLiteSchedulerStore {
	st, err := scheduler.NewSQLiteSchedulerStore(s, scheduler.SQLiteStoreOptions{})
	if err != nil {
		panic(err)
	}
	return st
}

// newDaemonIPCServer wires the exact neowarpd JSON-RPC control-plane methods
// onto ipc.Server backed by eng.
func newDaemonIPCServer(eng *scheduler.Engine, dataDir string) *ipc.Server {
	srv := ipc.NewServer(ipc.ServerConfig{
		ServerName:         "neowarpd",
		MaxMessageBytes:    rpcv1.MaxControlMessageBytes,
		MaxConcurrentCalls: rpcv1.DefaultConcurrentRequests,
		DefaultCallTimeout: 10 * time.Second,
		Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnClientChange: func(n int) {
			eng.SetAttachedClients(n)
		},
	})
	srv.Register(rpcv1.MethodDaemonStatus, func(ctx context.Context, _ json.RawMessage) (any, error) {
		st, err := eng.Status(ctx)
		if err != nil {
			return nil, err
		}
		return rpcv1.DaemonStatusResult{
			PID:           os.Getpid(),
			SchemaVersion: migrations.LatestVersion,
			Draining:      st.Draining,
			ActiveTasks:   st.ActiveTasks,
			ActiveLeases:  st.ActiveLeases,
			DataDir:       dataDir,
		}, nil
	})
	srv.Register(rpcv1.MethodGoalCreate, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var g domain.Goal
		if err := json.Unmarshal(raw, &g); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
		return eng.CreateGoal(ctx, g)
	})
	srv.Register(rpcv1.MethodTaskCreate, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var task domain.Task
		if err := json.Unmarshal(raw, &task); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
		return eng.CreateTask(ctx, task, nil)
	})
	srv.Register(rpcv1.MethodTaskGet, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(raw, &params); err != nil || params.TaskID == "" {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "task_id required"}
		}
		return eng.GetTask(ctx, params.TaskID)
	})
	srv.Register(rpcv1.MethodTaskCancel, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(raw, &params); err != nil || params.TaskID == "" {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "task_id required"}
		}
		return eng.CancelTask(ctx, params.TaskID)
	})
	return srv
}

// initTempGitRepo initializes a real local git repository with an initial commit
// on branch "main" inside a temporary directory.
func initTempGitRepo(t *testing.T) string {
	t.Helper()
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGitCmd(t, repoDir, "init", "-b", "main")
	runGitCmd(t, repoDir, "config", "user.name", "NeoWarp Chaos")
	runGitCmd(t, repoDir, "config", "user.email", "chaos@neowarp.local")
	runGitCmd(t, repoDir, "config", "commit.gpgsign", "false")

	readme := filepath.Join(repoDir, "README.md")
	if err := os.WriteFile(readme, []byte("# NeoWarp Chaos Repo\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGitCmd(t, repoDir, "add", "README.md")
	runGitCmd(t, repoDir, "commit", "-m", "initial commit")
	return repoDir
}

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return strings.TrimSpace(string(out))
}
