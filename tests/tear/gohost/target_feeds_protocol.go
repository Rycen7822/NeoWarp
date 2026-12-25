package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/feeds"
)

func init() {
	if addr := os.Getenv("NEOWARP_TEAR_FEED_PROTO_PEER"); addr != "" {
		runFeedProtoPeerSubprocess(addr)
		os.Exit(0)
	}
	if mode := os.Getenv("NEOWARP_TEAR_FEED_PROTO_PULL"); mode != "" {
		runFeedProtoPullSubprocess(mode)
		os.Exit(0)
	}
	registerTarget("feeds_protocol", openFeedsProtocolPromoTarget)
}

type feedProtoPeerCmd struct {
	Op        string `json:"op"`
	Mode      string `json:"mode,omitempty"`
	Seq       uint64 `json:"seq,omitempty"`
	ChunkSize int    `json:"chunkSize,omitempty"`
	UseCRLF   bool   `json:"useCRLF,omitempty"`
}

type feedProtoPeerReply struct {
	OK            bool   `json:"ok"`
	StderrBlocked bool   `json:"stderrBlocked,omitempty"`
	Error         string `json:"error,omitempty"`
}

func runFeedProtoPeerSubprocess(ctrlAddr string) {
	conn, err := net.DialTimeout("tcp", ctrlAddr, 5*time.Second)
	if err != nil {
		os.Exit(2)
	}
	defer func() { _ = conn.Close() }()

	var outMu sync.Mutex
	var modeMu sync.Mutex
	pollMode := "ok"
	var seq atomic.Uint64
	seq.Store(1)

	writeStdout := func(data []byte, chunkSize int) {
		outMu.Lock()
		defer outMu.Unlock()
		if chunkSize <= 0 || chunkSize >= len(data) {
			_, _ = os.Stdout.Write(data)
			return
		}
		for i := 0; i < len(data); i += chunkSize {
			end := min(i+chunkSize, len(data))
			_, _ = os.Stdout.Write(data[i:end])
		}
	}

	writeStdout([]byte("{\"jsonrpc\":\"2.0\",\"method\":\"feed.ready\",\"params\":{\"protocol\":1}}\n"), 0)
	writeStdout([]byte("{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":1,\"status\":\"live\",\"metrics\":{\"v\":1}}}\n"), 0)

	var pauseStdin atomic.Bool
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 0, 8192), 1024*1024)
		for sc.Scan() {
			for pauseStdin.Load() {
				time.Sleep(15 * time.Millisecond)
			}
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				continue
			}
			switch req.Method {
			case "feed.poll":
				modeMu.Lock()
				cur := pollMode
				modeMu.Unlock()
				s := seq.Add(1)
				switch cur {
				case "fragmented":
					line := fmt.Sprintf(
						"{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"v\":%d}}}\r\n",
						req.ID, s, s,
					)
					writeStdout([]byte(line), 7)
				case "interleaved":
					ps := seq.Add(1)
					payload := "NOT_JSON_GARBAGE\n" +
						fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"v\":%d}}}\n", ps, ps) +
						fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"v\":%d}}}\n", req.ID, s, s)
					writeStdout([]byte(payload), 0)
				default:
					line := fmt.Sprintf(
						"{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"v\":%d}}}\n",
						req.ID, s, s,
					)
					writeStdout([]byte(line), 0)
				}
			case "feed.shutdown":
				line := fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"ok\":true}}\n", req.ID)
				writeStdout([]byte(line), 0)
				os.Exit(0)
			}
		}
	}()

	ctrlSc := bufio.NewScanner(conn)
	ctrlEnc := json.NewEncoder(conn)
	for ctrlSc.Scan() {
		var cmd feedProtoPeerCmd
		if err := json.Unmarshal(ctrlSc.Bytes(), &cmd); err != nil {
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: false, Error: err.Error()})
			continue
		}
		switch cmd.Op {
		case "set_poll_mode":
			modeMu.Lock()
			pollMode = cmd.Mode
			modeMu.Unlock()
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true})
		case "send_push":
			s := cmd.Seq
			if s == 0 {
				s = seq.Add(1)
			}
			eol := "\n"
			if cmd.UseCRLF {
				eol = "\r\n"
			}
			line := fmt.Sprintf(
				"{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"v\":%d}}}%s",
				s, s, eol,
			)
			writeStdout([]byte(line), cmd.ChunkSize)
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true})
		case "send_garbage_and_push":
			s := seq.Add(1)
			payload := "{broken\n  \n" +
				fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"v\":%d}}}\n", s, s)
			writeStdout([]byte(payload), cmd.ChunkSize)
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true})
		case "send_oversized_then_push":
			s := seq.Add(1)
			big := strings.Repeat("A", 520*1024) + "\n"
			okLine := fmt.Sprintf(
				"{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"v\":%d}}}\n",
				s, s,
			)
			writeStdout([]byte(big), 0)
			writeStdout([]byte(okLine), 0)
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true})
		case "write_stderr_70k":
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = os.Stderr.WriteString(strings.Repeat("E", 70*1024) + "\n")
				chunk := strings.Repeat("Z", 1023) + "\n"
				for range 120 {
					_, _ = os.Stderr.WriteString(chunk)
				}
				_, _ = os.Stderr.WriteString("STDERR_MARKER_AFTER_70K\n")
			}()
			blocked := false
			select {
			case <-done:
			case <-time.After(450 * time.Millisecond):
				blocked = true
			}
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true, StderrBlocked: blocked})
		case "crash_with_stderr":
			_, _ = os.Stderr.WriteString("FATAL_MARKER_CRASH\n")
			_ = os.Stderr.Sync()
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true})
			os.Exit(1)
		case "pause_stdin":
			pauseStdin.Store(true)
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true})
		case "close_stdout":
			outMu.Lock()
			_ = os.Stdout.Close()
			outMu.Unlock()
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true})
		case "force_exit":
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: true})
			os.Exit(0)
		default:
			_ = ctrlEnc.Encode(feedProtoPeerReply{OK: false, Error: "unknown cmd"})
		}
	}
	os.Exit(0)
}

func runFeedProtoPullSubprocess(scenario string) {
	switch scenario {
	case "standard":
		fmt.Println(`{"status":"live","metrics":{"loss":0.25,"step":4}}`)
	case "flat_json":
		fmt.Println(`{"cpu":42.5,"mem":1024}`)
	case "pretty_json":
		fmt.Println("{\n  \"status\": \"live\",\n  \"metrics\": {\n    \"loss\": 0.25\n  }\n}")
	case "garbage_then_json":
		fmt.Println("loading weights...")
		fmt.Println(`{"status":"live","metrics":{"loss":0.5}}`)
	case "oversized":
		pad := strings.Repeat("x", 512*1024)
		fmt.Printf(`{"status":"live","metrics":{"v":1},"data":"%s"}`+"\n", pad)
	case "empty_stdout":
	case "nonzero_stderr":
		fmt.Fprintln(os.Stderr, "pull script fatal error")
		os.Exit(1)
	case "slow_sleep":
		time.Sleep(3 * time.Second)
		fmt.Println(`{"status":"live","metrics":{"v":99}}`)
	default:
		os.Exit(2)
	}
	os.Exit(0)
}

type feedsProtocolPromoTarget struct {
	mu       sync.Mutex
	dir      string
	ownDir   bool
	bug      string
	exe      string
	clock    *fakeClock
	sup      *feeds.Supervisor
	store    *feeds.BundleStore
	store2   *feeds.BundleStore
	listener net.Listener
	ctrlAddr string

	peerMu   sync.Mutex
	peerConn net.Conn
	peerEnc  *json.Encoder
	peerSc   *bufio.Scanner
	peerCh   chan net.Conn

	rpcFeedID  string
	rpcStarted bool
	rpcStopped bool
	deadlocked bool
	slots      map[string]string
	hashes     map[string]string
}

func openFeedsProtocolPromoTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	clk := newFakeClock()
	dataDir := filepath.Join(dir, "data")
	sup := feeds.NewSupervisor(feeds.SupervisorOptions{
		DataDir:     dataDir,
		CanvasGrace: 60 * time.Millisecond,
		BoardGrace:  60 * time.Millisecond,
		Now:         clk.Now,
	})
	t := &feedsProtocolPromoTarget{
		dir:       dir,
		ownDir:    ownDir,
		bug:       req.Bug,
		exe:       exe,
		clock:     clk,
		sup:       sup,
		store:     feeds.NewBundleStore(dataDir),
		store2:    feeds.NewBundleStore(dataDir),
		listener:  ln,
		ctrlAddr:  ln.Addr().String(),
		peerCh:    make(chan net.Conn, 8),
		rpcFeedID: bothome.ScopedBoardKey("b1", "rpc"),
		slots:     make(map[string]string),
		hashes:    make(map[string]string),
	}
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			select {
			case t.peerCh <- c:
			default:
				_ = c.Close()
			}
		}
	}()
	return t, nil
}

func (t *feedsProtocolPromoTarget) Close() error {
	t.forceExitPeer()
	if t.sup != nil {
		done := make(chan struct{})
		go func() {
			t.sup.Close()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
			t.forceExitPeer()
			select {
			case <-done:
			case <-time.After(1000 * time.Millisecond):
			}
		}
	}
	if t.listener != nil {
		_ = t.listener.Close()
	}
	t.peerMu.Lock()
	if t.peerConn != nil {
		_ = t.peerConn.Close()
		t.peerConn = nil
	}
	t.peerMu.Unlock()
	if t.ownDir && t.dir != "" {
		clearPromoTreeWritable(t.dir)
		_ = os.RemoveAll(t.dir)
	}
	return nil
}

func clearPromoTreeWritable(root string) {
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o755)
		} else {
			_ = os.Chmod(p, 0o644)
		}
		return nil
	})
}

func (t *feedsProtocolPromoTarget) forceExitPeer() {
	t.peerMu.Lock()
	defer t.peerMu.Unlock()
	if t.peerConn == nil || t.peerEnc == nil {
		return
	}
	_ = t.peerConn.SetDeadline(time.Now().Add(250 * time.Millisecond))
	_ = t.peerEnc.Encode(feedProtoPeerCmd{Op: "force_exit"})
	if t.peerSc != nil {
		t.peerSc.Scan()
	}
	_ = t.peerConn.Close()
	t.peerConn = nil
	t.peerEnc = nil
	t.peerSc = nil
}

func (t *feedsProtocolPromoTarget) sendPeer(cmd feedProtoPeerCmd) (feedProtoPeerReply, error) {
	t.peerMu.Lock()
	defer t.peerMu.Unlock()
	if t.peerConn == nil {
		return feedProtoPeerReply{}, errors.New("no active peer")
	}
	_ = t.peerConn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := t.peerEnc.Encode(cmd); err != nil {
		return feedProtoPeerReply{}, err
	}
	if !t.peerSc.Scan() {
		if err := t.peerSc.Err(); err != nil {
			return feedProtoPeerReply{}, err
		}
		return feedProtoPeerReply{}, io.EOF
	}
	var rep feedProtoPeerReply
	if err := json.Unmarshal(t.peerSc.Bytes(), &rep); err != nil {
		return feedProtoPeerReply{}, err
	}
	return rep, nil
}

func (t *feedsProtocolPromoTarget) waitPeerConnect(timeout time.Duration) error {
	select {
	case c := <-t.peerCh:
		t.peerMu.Lock()
		if t.peerConn != nil {
			_ = t.peerConn.Close()
		}
		t.peerConn = c
		t.peerEnc = json.NewEncoder(c)
		t.peerSc = bufio.NewScanner(c)
		t.peerMu.Unlock()
		return nil
	case <-time.After(timeout):
		return errors.New("peer connect timeout")
	}
}

func (t *feedsProtocolPromoTarget) waitSeqAtLeast(feedID string, want uint64, timeout time.Duration) (feeds.Snapshot, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		snap, err := t.sup.Read(context.Background(), feedID, nil)
		if err == nil && snap.Seq >= want {
			return snap, true
		}
		if st, serr := t.sup.Status(feedID); serr == nil && (st.State == feeds.StateStopped || st.State == feeds.StateError) {
			return snap, false
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, _ := t.sup.Read(context.Background(), feedID, nil)
	return snap, snap.Seq >= want
}

func (t *feedsProtocolPromoTarget) waitState(feedID, want string, timeout time.Duration) (feeds.StatusRecord, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, err := t.sup.Status(feedID)
		if err == nil && st.State == want {
			return st, true
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, _ := t.sup.Status(feedID)
	return st, st.State == want
}

type feedsProtoPromoAct struct {
	Op       string `json:"op"`
	Mode     string `json:"mode,omitempty"`
	Scenario string `json:"scenario,omitempty"`
	CancelMS int    `json:"cancelMS,omitempty"`
	UseCRLF  bool   `json:"useCRLF,omitempty"`
}

func (t *feedsProtocolPromoTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a feedsProtoPromoAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "start_rpc":
		return t.actStartRPC(ctx)
	case "rpc_push":
		return t.actRPCPush(ctx, a.Mode, a.UseCRLF)
	case "rpc_refresh":
		return t.actRPCRefresh(ctx, a.Mode)
	case "rpc_reentrant_stop":
		return t.actRPCReentrantStop()
	case "rpc_stdout_eof_stop":
		return t.actRPCStdoutEOFStop()
	case "rpc_stdin_full_stop":
		return t.actRPCStdinFullStop(ctx)
	case "rpc_stderr_70k":
		return t.actRPCSteerr70k()
	case "rpc_crash_stderr":
		return t.actRPCCrashStderr()
	case "stop_rpc":
		return t.actStopRPC()
	case "pull_read":
		return t.actPullRead(ctx, a.Scenario, a.CancelMS)
	case "bundle_check":
		return t.actBundleCheck(a.Mode)
	default:
		return nil, fmt.Errorf("unknown feeds_protocol op %q", a.Op)
	}
}

func (t *feedsProtocolPromoTarget) actStartRPC(ctx context.Context) (any, error) {
	spec := bothome.FeedSpec{
		ID:         t.rpcFeedID,
		Slug:       "rpc",
		Mode:       bothome.FeedModeRPC,
		Command:    []string{t.exe},
		IntervalMS: 60000,
		EnvVars:    map[string]string{"NEOWARP_TEAR_FEED_PROTO_PEER": t.ctrlAddr},
	}
	if _, err := t.sup.Register("bot-1", feeds.ScopeBoard, "b1", spec); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	if _, err := t.sup.AcquireLease(ctx, "c1", feeds.LeaseOwner, "b1", t.rpcFeedID); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	if err := t.waitPeerConnect(3 * time.Second); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	snap, got := t.waitSeqAtLeast(t.rpcFeedID, 1, 3*time.Second)
	t.mu.Lock()
	t.rpcStarted = true
	t.rpcStopped = false
	t.mu.Unlock()
	return map[string]any{"ok": got, "seq": snap.Seq, "status": snap.Status}, nil
}

func (t *feedsProtocolPromoTarget) actRPCPush(ctx context.Context, mode string, useCRLF bool) (any, error) {
	before, _ := t.sup.Read(ctx, t.rpcFeedID, nil)
	var cmd feedProtoPeerCmd
	switch mode {
	case "garbage":
		cmd = feedProtoPeerCmd{Op: "send_garbage_and_push", ChunkSize: 5}
	case "oversized":
		cmd = feedProtoPeerCmd{Op: "send_oversized_then_push"}
	default:
		cmd = feedProtoPeerCmd{Op: "send_push", Seq: before.Seq + 1, ChunkSize: 3, UseCRLF: useCRLF}
	}
	rep, err := t.sendPeer(cmd)
	if err != nil || !rep.OK {
		return map[string]any{"ok": false, "error": fmt.Sprintf("%v", err)}, nil
	}
	snap, got := t.waitSeqAtLeast(t.rpcFeedID, before.Seq+1, 800*time.Millisecond)
	if t.bug == "feeds-protocol-plant-bug" {
		got = false
	}
	return map[string]any{"ok": got, "seq": snap.Seq, "before": before.Seq}, nil
}

func (t *feedsProtocolPromoTarget) actRPCRefresh(ctx context.Context, mode string) (any, error) {
	if mode != "" {
		if _, err := t.sendPeer(feedProtoPeerCmd{Op: "set_poll_mode", Mode: mode}); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
	}
	before, _ := t.sup.Read(ctx, t.rpcFeedID, nil)
	snap, err := t.sup.Refresh(ctx, t.rpcFeedID, nil)
	if err != nil {
		return map[string]any{"ok": false, "error": sanitizeTrialError(t.dir, err.Error())}, nil
	}
	return map[string]any{"ok": snap.Seq > before.Seq, "seq": snap.Seq, "before": before.Seq}, nil
}

func (t *feedsProtocolPromoTarget) actRPCReentrantStop() (any, error) {
	subDone := make(chan struct{})
	stopObserved := make(chan struct{})
	var fired atomic.Bool
	var once sync.Once
	var stopOnce sync.Once
	unsub := t.sup.Subscribe(func(ev feeds.Event) {
		if ev.FeedID != t.rpcFeedID {
			return
		}
		if ev.Type == "snapshot" {
			once.Do(func() {
				fired.Store(true)
				_ = t.sup.StopFeed(t.rpcFeedID, "")
				close(subDone)
			})
		} else if ev.State == feeds.StateStopped || ev.State == feeds.StateError {
			stopOnce.Do(func() { close(stopObserved) })
		}
	})
	defer unsub()
	if _, err := t.sendPeer(feedProtoPeerCmd{Op: "send_push"}); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	if st, serr := t.sup.Status(t.rpcFeedID); serr == nil &&
		(st.State == feeds.StateStopped || st.State == feeds.StateError) && !fired.Load() {
		return map[string]any{"ok": false, "deadlocked": false}, nil
	}
	deadlocked := false
	ok := false
	select {
	case <-subDone:
		ok = true
	case <-stopObserved:
		if fired.Load() {
			select {
			case <-subDone:
				ok = true
			case <-time.After(600 * time.Millisecond):
				deadlocked = true
			}
		}
	case <-time.After(600 * time.Millisecond):
		deadlocked = fired.Load()
	}
	t.mu.Lock()
	t.rpcStopped = true
	if deadlocked {
		t.deadlocked = true
	}
	t.mu.Unlock()
	return map[string]any{"ok": ok, "deadlocked": deadlocked}, nil
}

func (t *feedsProtocolPromoTarget) actRPCStdoutEOFStop() (any, error) {
	if _, err := t.sendPeer(feedProtoPeerCmd{Op: "close_stdout"}); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	time.Sleep(30 * time.Millisecond)
	return t.stopWithTimeout(1000 * time.Millisecond)
}

func (t *feedsProtocolPromoTarget) actRPCStdinFullStop(ctx context.Context) (any, error) {
	if _, err := t.sendPeer(feedProtoPeerCmd{Op: "pause_stdin"}); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	var wg sync.WaitGroup
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
			defer cancel()
			_, _ = t.sup.Refresh(cctx, t.rpcFeedID, nil)
		}()
	}
	time.Sleep(40 * time.Millisecond)
	res, err := t.stopWithTimeout(800 * time.Millisecond)
	wg.Wait()
	return res, err
}

func (t *feedsProtocolPromoTarget) actRPCSteerr70k() (any, error) {
	rep, err := t.sendPeer(feedProtoPeerCmd{Op: "write_stderr_70k"})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	_, _ = t.sendPeer(feedProtoPeerCmd{Op: "crash_with_stderr"})
	st, _ := t.waitState(t.rpcFeedID, feeds.StateError, 2*time.Second)
	t.mu.Lock()
	t.rpcStopped = true
	t.mu.Unlock()
	ok := !rep.StderrBlocked && strings.Contains(st.LastError, "STDERR_MARKER_AFTER_70K")
	return map[string]any{"ok": ok, "stderrBlocked": rep.StderrBlocked, "state": st.State}, nil
}

func (t *feedsProtocolPromoTarget) actRPCCrashStderr() (any, error) {
	_, _ = t.sendPeer(feedProtoPeerCmd{Op: "crash_with_stderr"})
	st, got := t.waitState(t.rpcFeedID, feeds.StateError, 2*time.Second)
	t.mu.Lock()
	t.rpcStopped = true
	t.mu.Unlock()
	ok := got && strings.Contains(st.LastError, "FATAL_MARKER_CRASH")
	return map[string]any{"ok": ok, "state": st.State}, nil
}

func (t *feedsProtocolPromoTarget) actStopRPC() (any, error) {
	return t.stopWithTimeout(1200 * time.Millisecond)
}

func (t *feedsProtocolPromoTarget) stopWithTimeout(limit time.Duration) (any, error) {
	done := make(chan error, 1)
	go func() { done <- t.sup.StopFeed(t.rpcFeedID, "") }()
	deadlocked := false
	var stopErr error
	select {
	case stopErr = <-done:
	case <-time.After(limit):
		deadlocked = true
		t.forceExitPeer()
		select {
		case stopErr = <-done:
		case <-time.After(1000 * time.Millisecond):
		}
	}
	t.mu.Lock()
	t.rpcStopped = true
	if deadlocked {
		t.deadlocked = true
	}
	t.mu.Unlock()
	return map[string]any{"ok": !deadlocked && stopErr == nil, "deadlocked": deadlocked}, nil
}

func (t *feedsProtocolPromoTarget) actPullRead(ctx context.Context, scenario string, cancelMS int) (any, error) {
	slug := "pull-" + strings.ReplaceAll(scenario, "_", "-")
	feedID := bothome.ScopedBoardKey("b1", slug)
	envScenario := scenario
	if scenario == "nil_ctx" {
		envScenario = "standard"
	}
	spec := bothome.FeedSpec{
		ID:      feedID,
		Slug:    slug,
		Mode:    bothome.FeedModePull,
		Command: []string{t.exe},
		EnvVars: map[string]string{"NEOWARP_TEAR_FEED_PROTO_PULL": envScenario},
	}
	if _, err := t.sup.Register("bot-1", feeds.ScopeBoard, "b1", spec); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, nil
	}
	if scenario == "nil_ctx" {
		var nilCtx context.Context
		snap, err := t.sup.Read(nilCtx, feedID, nil)
		return map[string]any{"ok": err == nil, "metrics": snap.Metrics}, nil
	}
	callCtx := ctx
	if cancelMS > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithCancel(ctx)
		time.AfterFunc(time.Duration(cancelMS)*time.Millisecond, cancel)
		defer cancel()
	}
	snap, err := t.sup.Read(callCtx, feedID, nil)
	return map[string]any{
		"ok":         err == nil,
		"isCanceled": errors.Is(err, context.Canceled),
		"isTimeout":  errors.Is(err, feeds.ErrPollTimeout),
		"isTooLarge": errors.Is(err, feeds.ErrFrameTooLarge),
		"metrics":    snap.Metrics,
		"error":      sanitizeTrialError(t.dir, errToStr(err)),
	}, nil
}

func (t *feedsProtocolPromoTarget) actBundleCheck(mode string) (any, error) {
	switch mode {
	case "dedup_and_gc":
		src := filepath.Join(t.dir, "b-src-dedup")
		_ = os.MkdirAll(filepath.Join(src, "__pycache__"), 0o755)
		_ = os.WriteFile(filepath.Join(src, "mon.py"), []byte("V=1\n"), 0o644)
		_ = os.WriteFile(filepath.Join(src, "__pycache__", "skip.pyc"), []byte("x"), 0o644)
		h1, d1, r1, err1 := t.store.SnapshotPath(src)
		h2, d2, r2, err2 := t.store2.SnapshotPath(src)
		ok := err1 == nil && err2 == nil && !r1 && r2 && h1 == h2 && d1 == d2
		n, gerr := t.store.GC(map[string]struct{}{})
		ok = ok && gerr == nil && n >= 1
		return map[string]any{"ok": ok}, nil
	case "nul_collision":
		s1 := filepath.Join(t.dir, "b-nul-1")
		s2 := filepath.Join(t.dir, "b-nul-2")
		_ = os.MkdirAll(s1, 0o755)
		_ = os.MkdirAll(s2, 0o755)
		_ = os.WriteFile(filepath.Join(s1, "a"), []byte("x\x00b\x00y"), 0o644)
		_ = os.WriteFile(filepath.Join(s2, "a"), []byte("x"), 0o644)
		_ = os.WriteFile(filepath.Join(s2, "b"), []byte("y"), 0o644)
		h1, _, _, e1 := t.store.SnapshotPath(s1)
		h2, _, _, e2 := t.store.SnapshotPath(s2)
		return map[string]any{"ok": e1 == nil && e2 == nil && h1 != h2}, nil
	case "symlink_reject":
		realDir := filepath.Join(t.dir, "b-sym-real")
		linkDir := filepath.Join(t.dir, "b-sym-link")
		clearPromoTreeWritable(realDir)
		_ = os.RemoveAll(realDir)
		_ = os.RemoveAll(linkDir)
		_ = os.MkdirAll(realDir, 0o755)
		_ = os.WriteFile(filepath.Join(realDir, "a.py"), []byte("X=1\n"), 0o644)
		var lerr error
		if runtime.GOOS == "windows" {
			lerr = exec.Command("cmd", "/c", "mklink", "/J", linkDir, realDir).Run()
		} else {
			lerr = os.Symlink(realDir, linkDir)
		}
		if lerr != nil {
			return map[string]any{"ok": true}, nil
		}
		_, _, _, err := t.store.SnapshotPath(linkDir)
		return map[string]any{"ok": errors.Is(err, feeds.ErrBundleSymlink)}, nil
	case "corrupt_heal":
		src := filepath.Join(t.dir, "b-corrupt")
		_ = os.MkdirAll(src, 0o755)
		_ = os.WriteFile(filepath.Join(src, "a.py"), []byte("A=1\n"), 0o644)
		_ = os.WriteFile(filepath.Join(src, "b.py"), []byte("B=2\n"), 0o644)
		_, bdir, _, err := t.store.SnapshotPath(src)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		p := filepath.Join(bdir, "a.py")
		_ = os.Chmod(p, 0o644)
		_ = os.Remove(p)
		_, bdir2, _, err2 := t.store.SnapshotPath(src)
		_, statErr := os.Stat(filepath.Join(bdir2, "a.py"))
		return map[string]any{"ok": err2 == nil && statErr == nil}, nil
	case "nil_and_path":
		var nilStore *feeds.BundleStore
		_, _, _, nilErr := nilStore.SnapshotPath(t.dir)
		bad := []string{"..", "a/b", "a\\b", "C:evil", "deadbeef:ads", "deadbeef\x00x"}
		allEmpty := true
		for _, h := range bad {
			if t.store.BundlePath(h) != "" {
				allEmpty = false
			}
		}
		return map[string]any{"ok": nilErr != nil && allEmpty}, nil
	case "rewrite":
		src := `a = Query("feed.read", {"id": "id", "feed_id": "s:a:mon"}, {}, 2)`
		r1 := feeds.RewriteOpenUIFeedID(src, "id", "b:b1:id")
		r2 := feeds.RewriteOpenUIFeedID(r1, "s:a:mon", "b:b1:mon")
		okUI := r2 == `a = Query("feed.read", {"id": "b:b1:id", "feed_id": "b:b1:mon"}, {}, 2)`
		cPosix := feeds.RewriteCommandForBundle([]string{"python3", "/s.py"}, "/", "/mnt/d/b", true)
		cRel := feeds.RewriteCommandForBundle([]string{"python3", "-u", "m.py"}, ".", filepath.Join(t.dir, "dst"), false)
		okCmd := cPosix[1] == "/mnt/d/b/s.py" && cRel[0] == "python3" && cRel[1] == "-u"
		return map[string]any{"ok": okUI && okCmd}, nil
	default:
		return map[string]any{"ok": false, "error": "unknown bundle mode"}, nil
	}
}

func (t *feedsProtocolPromoTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	started := t.rpcStarted
	stopped := t.rpcStopped
	dead := t.deadlocked
	t.mu.Unlock()

	rpcState := "unregistered"
	if st, err := t.sup.Status(t.rpcFeedID); err == nil {
		rpcState = st.State
	}
	tmpDirs := 0
	if entries, err := os.ReadDir(t.store.RootDir()); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				tmpDirs++
			}
		}
	}
	return map[string]any{
		"rpcStarted": started,
		"rpcStopped": stopped,
		"rpcState":   rpcState,
		"deadlocked": dead,
		"tmpDirs":    tmpDirs,
	}, nil
}

func errToStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
