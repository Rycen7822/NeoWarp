package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/feeds"
)

func init() {
	registerTarget("feeds_supervisor", openFeedsSupervisorTarget)
}

func runFeedWorkerMode(mode, tag string) {
	switch mode {
	case "pull_ok":
		fmt.Printf(`{"seq":1,"status":"live","metrics":{"loss":0.25,"step":1,"tag":%q}}`+"\n", tag)
		os.Exit(0)
	case "pull_slow":
		time.Sleep(80 * time.Millisecond)
		fmt.Printf(`{"seq":1,"status":"live","metrics":{"loss":0.20,"step":2,"tag":%q}}`+"\n", tag)
		os.Exit(0)
	case "pull_fail":
		fmt.Fprintln(os.Stderr, "pull worker failure")
		os.Exit(1)
	case "pull_flaky":
		marker := os.Getenv("NEOWARP_TEAR_FLAKY_MARKER")
		if marker != "" {
			if _, err := os.Stat(marker); os.IsNotExist(err) {
				_ = os.WriteFile(marker, []byte("1"), 0o644)
				fmt.Fprintln(os.Stderr, "transient pull failure")
				os.Exit(1)
			}
		}
		fmt.Printf(`{"seq":2,"status":"live","metrics":{"loss":0.15,"step":2,"tag":%q}}`+"\n", tag)
		os.Exit(0)
	}

	w := bufio.NewWriter(os.Stdout)
	var pushMu sync.Mutex
	safeWrite := func(s string) {
		pushMu.Lock()
		_, _ = w.WriteString(s + "\n")
		_ = w.Flush()
		pushMu.Unlock()
	}

	if mode == "rpc_slow_start" {
		time.Sleep(60 * time.Millisecond)
	}
	safeWrite(`{"jsonrpc":"2.0","method":"feed.ready","params":{"protocol":1}}`)

	if mode == "rpc_oversized" {
		big := strings.Repeat("x", 600*1024)
		safeWrite(`{"jsonrpc":"2.0","method":"feed.push","params":{"seq":1,"status":"live","data":"` + big + `"}}`)
		safeWrite(fmt.Sprintf(
			`{"jsonrpc":"2.0","method":"feed.push","params":{"seq":2,"status":"live","metrics":{"loss":0.42,"tag":%q}}}`,
			tag,
		))
	} else if mode != "rpc_poll_fail" && mode != "rpc_crash_mid_poll" {
		safeWrite(fmt.Sprintf(
			`{"jsonrpc":"2.0","method":"feed.push","params":{"seq":1,"status":"live","metrics":{"loss":0.5,"tag":%q}}}`,
			tag,
		))
	}

	seq := 1
	pollCount := 0
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 8192), 1024*1024)
	for sc.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "feed.poll":
			pollCount++
			if mode == "rpc_poll_fail" || mode == "rpc_fail_poll_with_push" {
				safeWrite(fmt.Sprintf(
					`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"poll failed"}}`,
					req.ID,
				))
				if mode == "rpc_fail_poll_with_push" && pollCount >= 3 {
					go func(pc int) {
						time.Sleep(10 * time.Millisecond)
						safeWrite(fmt.Sprintf(
							`{"jsonrpc":"2.0","method":"feed.push","params":{"seq":%d,"status":"live","metrics":{"loss":0.9,"tag":%q}}}`,
							100+pc, tag,
						))
					}(pollCount)
				}
				continue
			}
			if mode == "rpc_crash_mid_poll" {
				fmt.Fprintln(os.Stderr, "worker crashed mid-poll")
				os.Exit(2)
			}
			if mode == "rpc_slow_poll" {
				time.Sleep(80 * time.Millisecond)
			}
			seq++
			safeWrite(fmt.Sprintf(
				`{"jsonrpc":"2.0","id":%d,"result":{"seq":%d,"status":"live","metrics":{"loss":0.25,"poll":%d,"tag":%q}}}`,
				req.ID, seq, seq, tag,
			))
		case "feed.shutdown":
			if mode == "rpc_fail_poll_with_push" {
				safeWrite(fmt.Sprintf(
					`{"jsonrpc":"2.0","method":"feed.push","params":{"seq":999,"status":"live","metrics":{"loss":0.99,"tag":%q}}}`,
					tag,
				))
			}
			safeWrite(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"ok":true}}`, req.ID))
			os.Exit(0)
		}
	}
	os.Exit(0)
}

type feedsSupervisorTarget struct {
	exe              string
	trialDir         string
	ownDir           bool
	maxActiveWorkers int
	clock            *fakeClock
	sup              *feeds.Supervisor
	unsub            func()

	mu                   sync.Mutex
	closed               bool
	stoppedEventCount    map[string]int
	errorEventCount      map[string]int
	callbackLockDeadlock bool
	wslAlive             atomic.Bool
}

type feedsSupAction struct {
	Op                 string   `json:"op"`
	FeedID             string   `json:"feedId,omitempty"`
	Slug               string   `json:"slug,omitempty"`
	Scope              string   `json:"scope,omitempty"`
	SurfaceID          string   `json:"surfaceId,omitempty"`
	OwnerSessionID     string   `json:"ownerSessionId,omitempty"`
	CallerSessionID    string   `json:"callerSessionId,omitempty"`
	BoardID            string   `json:"boardId,omitempty"`
	ClientID           string   `json:"clientId,omitempty"`
	LeaseKind          string   `json:"leaseKind,omitempty"`
	OwnerID            string   `json:"ownerId,omitempty"`
	Mode               string   `json:"mode,omitempty"`
	WorkerMode         string   `json:"workerMode,omitempty"`
	Tag                string   `json:"tag,omitempty"`
	EnvID              string   `json:"envId,omitempty"`
	IntervalMS         int      `json:"intervalMs,omitempty"`
	Immediate          bool     `json:"immediate,omitempty"`
	ImmediateEphemeral bool     `json:"immediateEphemeral,omitempty"`
	MetricsFilter      []string `json:"metricsFilter,omitempty"`
	WaitMS             int      `json:"waitMs,omitempty"`
	BundleContent      string   `json:"bundleContent,omitempty"`
	KeepBundle         bool     `json:"keepBundle,omitempty"`
}

type feedsSupFeedSnap struct {
	ID             string `json:"id"`
	Scope          string `json:"scope"`
	OwnerSessionID string `json:"ownerSessionId,omitempty"`
	Mode           string `json:"mode"`
	State          string `json:"state"`
	HasPid         bool   `json:"hasPid"`
	LeaseCount     int    `json:"leaseCount"`
	SpecHash       string `json:"specHash"`
	LastSeq        uint64 `json:"lastSeq"`
	LastError      string `json:"lastError,omitempty"`
}

type feedsSupWorkerSnap struct {
	SpecHash   string   `json:"specHash"`
	State      string   `json:"state"`
	HasPid     bool     `json:"hasPid"`
	LeaseCount int      `json:"leaseCount"`
	FeedIDs    []string `json:"feedIds"`
}

func openFeedsSupervisorTarget(_ context.Context, req openRequest) (targetInstance, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	clk := newFakeClock()
	tr := &feedsSupervisorTarget{
		exe:               exe,
		trialDir:          dir,
		ownDir:            ownDir,
		maxActiveWorkers:  2,
		clock:             clk,
		stoppedEventCount: make(map[string]int),
		errorEventCount:   make(map[string]int),
	}
	sup := feeds.NewSupervisor(feeds.SupervisorOptions{
		DataDir:          dir,
		MaxActiveWorkers: tr.maxActiveWorkers,
		CanvasGrace:      50 * time.Millisecond,
		BoardGrace:       80 * time.Millisecond,
		Now:              clk.Now,
		IsWSLDistroAlive: func(_ context.Context, _ string) bool {
			return tr.wslAlive.Load()
		},
	})
	tr.sup = sup
	tr.unsub = sup.Subscribe(func(ev feeds.Event) {
		lockDone := make(chan struct{})
		go func() {
			_ = sup.ActiveWorkerCount()
			close(lockDone)
		}()
		select {
		case <-lockDone:
		case <-time.After(300 * time.Millisecond):
			tr.mu.Lock()
			tr.callbackLockDeadlock = true
			tr.mu.Unlock()
		}
		tr.mu.Lock()
		if ev.Type == "state" && ev.State == feeds.StateStopped {
			tr.stoppedEventCount[ev.FeedID]++
		}
		if ev.Type == "state" && ev.State == feeds.StateError {
			tr.errorEventCount[ev.FeedID]++
		}
		tr.mu.Unlock()
	})
	return tr, nil
}

func (tr *feedsSupervisorTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a feedsSupAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("decode feeds_supervisor action: %w", err)
	}
	tr.clock.Advance(1 * time.Second)

	switch a.Op {
	case "register":
		scope := a.Scope
		if scope == "" {
			scope = feeds.ScopeCanvas
		}
		mode := a.Mode
		if mode == "" {
			mode = bothome.FeedModeRPC
		}
		wMode := a.WorkerMode
		if wMode == "" {
			if mode == bothome.FeedModePull {
				wMode = "pull_ok"
			} else {
				wMode = "rpc_ok"
			}
		}
		tag := a.Tag
		if tag == "" {
			tag = "t1"
		}
		interval := a.IntervalMS
		if interval <= 0 {
			interval = 500
		}
		var envVars map[string]string
		if wMode == "pull_flaky" {
			envVars = map[string]string{
				"NEOWARP_TEAR_FLAKY_MARKER": filepath.Join(tr.trialDir, "flaky-"+tag+".flag"),
			}
		}
		spec := bothome.FeedSpec{
			ID:             a.FeedID,
			Slug:           a.Slug,
			OwnerSessionID: a.OwnerSessionID,
			Mode:           mode,
			EnvID:          a.EnvID,
			Command:        []string{tr.exe, "--feed-worker", wMode, tag},
			IntervalMS:     interval,
			EnvVars:        envVars,
		}
		norm, err := tr.sup.Register("bot-1", scope, a.SurfaceID, spec)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return map[string]any{"ok": true, "feedId": norm.ID, "specHash": feeds.ComputeSpecHash(norm)}, nil

	case "unregister":
		err := tr.sup.Unregister(a.FeedID, a.CallerSessionID)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return map[string]any{"ok": true}, nil

	case "acquire_lease":
		st, err := tr.sup.AcquireLease(ctx, a.ClientID, a.LeaseKind, a.OwnerID, a.FeedID)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return map[string]any{
			"ok":         true,
			"feedId":     st.ID,
			"state":      st.State,
			"leaseCount": st.LeaseCount,
			"specHash":   st.SpecHash,
		}, nil

	case "release_lease":
		tr.sup.ReleaseLease(a.ClientID, a.LeaseKind, a.OwnerID, a.FeedID, a.Immediate)
		return map[string]any{"ok": true}, nil

	case "release_client":
		tr.sup.ReleaseClient(a.ClientID, a.ImmediateEphemeral)
		return map[string]any{"ok": true}, nil

	case "release_session":
		tr.sup.ReleaseSession(a.OwnerSessionID)
		return map[string]any{"ok": true}, nil

	case "remove_board":
		tr.sup.RemoveBoard(a.BoardID)
		return map[string]any{"ok": true}, nil

	case "stop_feed":
		err := tr.sup.StopFeed(a.FeedID, a.CallerSessionID)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return map[string]any{"ok": true}, nil

	case "read", "refresh":
		rctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		defer cancel()
		var snap feeds.Snapshot
		var err error
		if a.Op == "refresh" {
			snap, err = tr.sup.Refresh(rctx, a.FeedID, a.MetricsFilter)
		} else {
			snap, err = tr.sup.Read(rctx, a.FeedID, a.MetricsFilter)
		}
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error(), "status": snap.Status}, nil
		}
		return map[string]any{
			"ok":     true,
			"feedId": snap.FeedID,
			"status": snap.Status,
			"seq":    snap.Seq,
			"error":  snap.Error,
		}, nil

	case "bundle_roundtrip":
		srcDir := filepath.Join(tr.trialDir, "src-"+a.Tag)
		_ = os.MkdirAll(srcDir, 0o755)
		filePath := filepath.Join(srcDir, "worker.py")
		if err := os.WriteFile(filePath, []byte(a.BundleContent), 0o644); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		h, bdir, _, err := tr.sup.Bundles().SnapshotPath(srcDir)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		rewritten := feeds.RewriteCommandForBundle([]string{"python3", filePath}, srcDir, bdir, false)
		refs := map[string]struct{}{}
		if a.KeepBundle {
			refs[h] = struct{}{}
		}
		_, gcErr := tr.sup.Bundles().GC(refs)
		return map[string]any{
			"ok":             gcErr == nil,
			"rewrittenInDir": strings.HasPrefix(rewritten[1], bdir),
		}, nil

	case "wait_ms":
		ms := a.WaitMS
		if ms <= 0 {
			ms = 40
		}
		if ms > 700 {
			ms = 700
		}
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return map[string]any{"ok": true}, nil

	case "close_supervisor":
		tr.sup.Close()
		tr.mu.Lock()
		tr.closed = true
		tr.mu.Unlock()
		return map[string]any{"ok": true}, nil

	default:
		return nil, fmt.Errorf("unknown feeds_supervisor op %q", a.Op)
	}
}

func (tr *feedsSupervisorTarget) Observe(_ context.Context) (any, error) {
	list := tr.sup.List("", "", true)
	activeWorkers := tr.sup.ActiveWorkerCount()
	statsWorkers, statsLeases := tr.sup.Stats()

	feedSnaps := make([]feedsSupFeedSnap, 0, len(list))
	byHash := make(map[string]*feedsSupWorkerSnap)
	for _, st := range list {
		feedSnaps = append(feedSnaps, feedsSupFeedSnap{
			ID:             st.ID,
			Scope:          st.Scope,
			OwnerSessionID: st.OwnerSessionID,
			Mode:           st.Mode,
			State:          st.State,
			HasPid:         st.PID > 0,
			LeaseCount:     st.LeaseCount,
			SpecHash:       st.SpecHash,
			LastSeq:        st.LastSeq,
			LastError:      st.LastError,
		})
		ws, ok := byHash[st.SpecHash]
		if !ok {
			ws = &feedsSupWorkerSnap{
				SpecHash:   st.SpecHash,
				State:      st.State,
				HasPid:     st.PID > 0,
				LeaseCount: st.LeaseCount,
			}
			byHash[st.SpecHash] = ws
		}
		ws.FeedIDs = append(ws.FeedIDs, st.ID)
	}
	workers := make([]feedsSupWorkerSnap, 0, len(byHash))
	for _, ws := range byHash {
		sort.Strings(ws.FeedIDs)
		workers = append(workers, *ws)
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i].SpecHash < workers[j].SpecHash })

	tr.mu.Lock()
	closed := tr.closed
	cbLockDeadlock := tr.callbackLockDeadlock
	stoppedByFeed := make(map[string]int, len(tr.stoppedEventCount))
	for k, v := range tr.stoppedEventCount {
		stoppedByFeed[k] = v
	}
	errorByFeed := make(map[string]int, len(tr.errorEventCount))
	for k, v := range tr.errorEventCount {
		errorByFeed[k] = v
	}
	tr.mu.Unlock()

	return map[string]any{
		"closed":               closed,
		"maxActiveWorkers":     tr.maxActiveWorkers,
		"activeWorkerCount":    activeWorkers,
		"statsActiveWorkers":   statsWorkers,
		"statsActiveLeases":    statsLeases,
		"feeds":                feedSnaps,
		"workers":              workers,
		"stoppedEventsByFeed":  stoppedByFeed,
		"errorEventsByFeed":    errorByFeed,
		"callbackLockDeadlock": cbLockDeadlock,
	}, nil
}

func (tr *feedsSupervisorTarget) Close() error {
	if tr.unsub != nil {
		tr.unsub()
	}
	tr.sup.Close()
	if tr.ownDir && tr.trialDir != "" {
		_ = os.RemoveAll(tr.trialDir)
	}
	return nil
}
