// Command gohost serves real NeoWarp Go subsystems over NDJSON stdio for Tear
// model tests, supporting isolated per-trial instances and concurrent rounds.
package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

type targetFactory func(ctx context.Context, req openRequest) (targetInstance, error)

type targetInstance interface {
	Act(ctx context.Context, action json.RawMessage) (any, error)
	Observe(ctx context.Context) (any, error)
	Close() error
}

type openRequest struct {
	Target  string `json:"target"`
	Seed    string `json:"seed"`
	Bug     string `json:"bug"`
	DataDir string `json:"dataDir"`
}

type wireRequest struct {
	ID      int64             `json:"id"`
	Op      string            `json:"op"`
	Target  string            `json:"target,omitempty"`
	Seed    string            `json:"seed,omitempty"`
	Bug     string            `json:"bug,omitempty"`
	DataDir string            `json:"dataDir,omitempty"`
	Action  json.RawMessage   `json:"action,omitempty"`
	Actions []json.RawMessage `json:"actions,omitempty"`
}

type wireResponse struct {
	ID      int64  `json:"id"`
	OK      bool   `json:"ok"`
	Result  any    `json:"result,omitempty"`
	Results []any  `json:"results,omitempty"`
	Error   string `json:"error,omitempty"`
}

type fakeClock struct {
	mu   sync.Mutex
	now  time.Time
	mono time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{
		now:  time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC),
		mono: 10 * time.Minute,
	}
}

func newFakeClockAt(t time.Time) *fakeClock {
	return &fakeClock{
		now:  t.UTC(),
		mono: 10 * time.Minute,
	}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Mono() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.mono += d
	return c.now
}

func (c *fakeClock) AdvanceSkewed(monoDelta, wallExtra time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mono += monoDelta
	c.now = c.now.Add(monoDelta + wallExtra)
}

var (
	uiThreadMu     sync.Mutex
	randTmpPattern = regexp.MustCompile(`\.tmp-[0-9a-zA-Z]+`)
	tiTmpPattern   = regexp.MustCompile(`\.textindex-[0-9a-zA-Z]+\.tmp`)
	tiCachePattern = regexp.MustCompile(`textindex-[0-9a-f]{16}\.nwtidx`)
)

func sanitizeTrialError(dir, msg string) string {
	if msg == "" {
		return ""
	}
	out := msg
	if dir != "" {
		out = strings.ReplaceAll(out, dir, "<TRIAL_DIR>")
		out = strings.ReplaceAll(out, filepath.ToSlash(dir), "<TRIAL_DIR>")
	}
	out = randTmpPattern.ReplaceAllString(out, ".tmp-<RAND>")
	out = tiTmpPattern.ReplaceAllString(out, ".textindex-<RAND>.tmp")
	out = tiCachePattern.ReplaceAllString(out, "textindex-<HASH>.nwtidx")
	return out
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func safeAct(ctx context.Context, inst targetInstance, raw json.RawMessage) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			res = map[string]any{
				"ok":       false,
				"panicked": true,
				"panic":    fmt.Sprintf("%v", r),
				"stack":    firstStackLines(string(debug.Stack()), 8),
			}
			err = nil
		}
	}()
	return inst.Act(ctx, raw)
}

func safeObserve(ctx context.Context, inst targetInstance) (snap any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("observe panic: %v", r)
		}
	}()
	return inst.Observe(ctx)
}

func firstStackLines(stack string, limit int) string {
	lines := strings.Split(stack, "\n")
	if len(lines) > limit {
		lines = lines[:limit]
	}
	return strings.Join(lines, "\n")
}

func runChildWorkerMode(role string) {
	switch role {
	case "grandchild":
		fmt.Println("ready")
		time.Sleep(30 * time.Second)
	case "parent":
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "exe err: %v\n", err)
			os.Exit(2)
		}
		cmd := exec.Command(exe, "--child-worker", "grandchild")
		procutil.HideWindow(cmd)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			fmt.Fprintf(os.Stderr, "pipe err: %v\n", err)
			os.Exit(2)
		}
		if err := cmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "start err: %v\n", err)
			os.Exit(2)
		}
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			fmt.Printf("%d %d\n", os.Getpid(), cmd.Process.Pid)
		} else {
			fmt.Printf("%d 0\n", os.Getpid())
		}
		time.Sleep(30 * time.Second)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func openMigratedSQLite(dir string) (*sql.DB, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dir, "tear.db")
	dsn := "file:" + filepath.ToSlash(dbPath) + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := migrations.Apply(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func prepareTrialDir(requested string) (string, bool, error) {
	base := strings.TrimSpace(requested)
	if base != "" {
		if err := os.MkdirAll(base, 0o755); err != nil {
			return "", false, err
		}
	}
	dir, err := os.MkdirTemp(base, "neowarp-tear-*")
	if err != nil {
		return "", false, err
	}
	return dir, true, nil
}

var targetRegistry = map[string]targetFactory{}

func registerTarget(name string, fn targetFactory) {
	targetRegistry[name] = fn
}

func main() {
	if len(os.Args) >= 3 && os.Args[1] == "-probe" {
		runProbeAndExit(os.Args[2])
		return
	}
	if len(os.Args) >= 3 && os.Args[1] == "--child-worker" {
		runChildWorkerMode(os.Args[2])
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 32*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)

	var active targetInstance
	defer func() {
		if active != nil {
			_ = active.Close()
		}
	}()

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req wireRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(wireResponse{OK: false, Error: "decode request: " + err.Error()})
			continue
		}
		resp := handleWireRequest(&active, req)
		if err := enc.Encode(resp); err != nil {
			fmt.Fprintf(os.Stderr, "gohost encode error: %v\n", err)
			os.Exit(1)
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "gohost scanner error: %v\n", err)
		os.Exit(1)
	}
}

func handleWireRequest(active *targetInstance, req wireRequest) wireResponse {
	ctx := context.Background()
	switch req.Op {
	case "open":
		if *active != nil {
			_ = (*active).Close()
			*active = nil
		}
		fn, ok := targetRegistry[req.Target]
		if !ok {
			return wireResponse{ID: req.ID, OK: false, Error: fmt.Sprintf("unknown target %q", req.Target)}
		}
		inst, err := fn(ctx, openRequest{
			Target:  req.Target,
			Seed:    req.Seed,
			Bug:     req.Bug,
			DataDir: req.DataDir,
		})
		if err != nil {
			return wireResponse{ID: req.ID, OK: false, Error: err.Error()}
		}
		*active = inst
		return wireResponse{ID: req.ID, OK: true}

	case "act":
		if *active == nil {
			return wireResponse{ID: req.ID, OK: false, Error: "no active trial"}
		}
		res, err := safeAct(ctx, *active, req.Action)
		if err != nil {
			return wireResponse{ID: req.ID, OK: false, Error: err.Error()}
		}
		return wireResponse{ID: req.ID, OK: true, Result: res}

	case "round":
		if *active == nil {
			return wireResponse{ID: req.ID, OK: false, Error: "no active trial"}
		}
		n := len(req.Actions)
		results := make([]any, n)
		errs := make([]error, n)
		if n <= 1 {
			for i, raw := range req.Actions {
				results[i], errs[i] = safeAct(ctx, *active, raw)
			}
		} else {
			startCh := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(n)
			for i, raw := range req.Actions {
				idx, payload := i, raw
				go func() {
					defer wg.Done()
					<-startCh
					results[idx], errs[idx] = safeAct(ctx, *active, payload)
				}()
			}
			close(startCh)
			wg.Wait()
		}
		var joined error
		for i, err := range errs {
			if err != nil {
				joined = errors.Join(joined, fmt.Errorf("action[%d]: %w", i, err))
			}
		}
		if joined != nil {
			return wireResponse{ID: req.ID, OK: false, Error: joined.Error()}
		}
		return wireResponse{ID: req.ID, OK: true, Results: results}

	case "observe":
		if *active == nil {
			return wireResponse{ID: req.ID, OK: false, Error: "no active trial"}
		}
		snap, err := safeObserve(ctx, *active)
		if err != nil {
			return wireResponse{ID: req.ID, OK: false, Error: err.Error()}
		}
		return wireResponse{ID: req.ID, OK: true, Result: snap}

	case "close":
		if *active != nil {
			err := (*active).Close()
			*active = nil
			if err != nil {
				return wireResponse{ID: req.ID, OK: false, Error: err.Error()}
			}
		}
		return wireResponse{ID: req.ID, OK: true}

	default:
		return wireResponse{ID: req.ID, OK: false, Error: fmt.Sprintf("unknown op %q", req.Op)}
	}
}
