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
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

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
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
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
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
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
		res, err := (*active).Act(ctx, req.Action)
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
				results[i], errs[i] = (*active).Act(ctx, raw)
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
					results[idx], errs[idx] = (*active).Act(ctx, payload)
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
		snap, err := (*active).Observe(ctx)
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
