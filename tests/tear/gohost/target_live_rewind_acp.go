package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func init() {
	registerTarget("live_stream_rewind_acp", openLiveStreamRewindACPTarget)
}

type lrGitTplEntry struct {
	relPath string
	isDir   bool
	perm    fs.FileMode
	data    []byte
}

var (
	lrRandIDRe    = regexp.MustCompile(`\b(asst|prm|think|tool|turn|err|ntc|prule|srule|msg)-[0-9a-f]{16}\b`)
	lrGitTplOnce  sync.Once
	lrGitTplFiles []lrGitTplEntry
	lrGitTplErr   error
)

func lrRunGitQuiet(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	procutil.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %v: %w (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func lrLoadGitTemplate() ([]lrGitTplEntry, error) {
	lrGitTplOnce.Do(func() {
		tmp, err := os.MkdirTemp("", "neowarp-tear-lrgittpl-*")
		if err != nil {
			lrGitTplErr = err
			return
		}
		defer func() { _ = os.RemoveAll(tmp) }()
		note := filepath.Join(tmp, "note.txt")
		if err := lrRunGitQuiet(tmp, "init"); err != nil {
			lrGitTplErr = err
			return
		}
		_ = lrRunGitQuiet(tmp, "config", "user.email", "tear@neowarp.local")
		_ = lrRunGitQuiet(tmp, "config", "user.name", "NeoWarp Tear")
		if err := os.WriteFile(note, []byte("v1\n"), 0o600); err != nil {
			lrGitTplErr = err
			return
		}
		if err := lrRunGitQuiet(tmp, "add", "note.txt"); err != nil {
			lrGitTplErr = err
			return
		}
		if err := lrRunGitQuiet(tmp, "commit", "-m", "init"); err != nil {
			lrGitTplErr = err
			return
		}
		var entries []lrGitTplEntry
		lrGitTplErr = filepath.WalkDir(tmp, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			rel, err := filepath.Rel(tmp, path)
			if err != nil || rel == "." {
				return err
			}
			if d.IsDir() {
				entries = append(entries, lrGitTplEntry{relPath: rel, isDir: true, perm: 0o755})
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entries = append(entries, lrGitTplEntry{relPath: rel, perm: 0o600, data: data})
			return nil
		})
		if lrGitTplErr == nil {
			lrGitTplFiles = entries
		}
	})
	return lrGitTplFiles, lrGitTplErr
}

func lrMaterializeGitRepo(dst string) error {
	entries, err := lrLoadGitTemplate()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		target := filepath.Join(dst, e.relPath)
		if e.isDir {
			if err := os.MkdirAll(target, e.perm); err != nil {
				return err
			}
			continue
		}
		if err := os.WriteFile(target, e.data, e.perm); err != nil {
			return err
		}
	}
	return nil
}

func lrSanitize(s string) string {
	return lrRandIDRe.ReplaceAllString(s, "$1-<RAND>")
}

func lrErrString(err error) string {
	if err == nil {
		return ""
	}
	return lrSanitize(err.Error())
}

type lrInboundTracker struct {
	alias     string
	sessionID string
	doneCh    chan struct{}
	cancelCtx context.CancelFunc
	dec       adapters.InboundDecision
	errStr    string
	done      bool
}

type lrAdapter struct {
	mu      sync.Mutex
	cfgs    map[string]adapters.SessionConfig
	live    map[string]*lrLiveSession
	readyCh map[string]chan struct{}
	opens   int
}

func newLRAdapter() *lrAdapter {
	return &lrAdapter{
		cfgs: make(map[string]adapters.SessionConfig),
		live: make(map[string]*lrLiveSession),
		readyCh: map[string]chan struct{}{
			"s1": make(chan struct{}),
			"s2": make(chan struct{}),
		},
	}
}

func (a *lrAdapter) prepareReady(sid string) chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.cfgs[sid]; ok {
		return a.readyCh[sid]
	}
	ch := make(chan struct{})
	a.readyCh[sid] = ch
	return ch
}

func (a *lrAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "tear-live", Provider: "codex"}
}

func (a *lrAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{DefaultModel: "m1"}, nil
}

func (a *lrAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	a.mu.Lock()
	a.opens++
	id := fmt.Sprintf("live-prov-%d", a.opens)
	a.mu.Unlock()
	return &lrLiveSession{id: id, cfg: cfg, adp: a}, nil
}

func (a *lrAdapter) waitReady(ctx context.Context, sid string, ch chan struct{}) (adapters.SessionConfig, bool) {
	a.mu.Lock()
	if cfg, ok := a.cfgs[sid]; ok {
		a.mu.Unlock()
		return cfg, true
	}
	if ch == nil {
		ch = a.readyCh[sid]
	}
	a.mu.Unlock()
	if ch == nil {
		return adapters.SessionConfig{}, false
	}
	select {
	case <-ch:
		a.mu.Lock()
		cfg, ok := a.cfgs[sid]
		a.mu.Unlock()
		return cfg, ok
	case <-ctx.Done():
		return adapters.SessionConfig{}, false
	case <-time.After(1 * time.Second):
		return adapters.SessionConfig{}, false
	}
}

type lrLiveSession struct {
	id     string
	sid    string
	cfg    adapters.SessionConfig
	adp    *lrAdapter
	closed bool
}

func (s *lrLiveSession) SessionID() string { return s.id }
func (s *lrLiveSession) Send(_ context.Context, req adapters.PromptRequest) error {
	if strings.HasPrefix(req.Text, "boot:") {
		sid := strings.TrimPrefix(req.Text, "boot:")
		s.adp.mu.Lock()
		if !s.closed {
			s.sid = sid
			s.adp.cfgs[sid] = s.cfg
			s.adp.live[sid] = s
		}
		if ch := s.adp.readyCh[sid]; ch != nil {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
		s.adp.mu.Unlock()
	}
	return nil
}
func (s *lrLiveSession) Interrupt(context.Context) error                { return nil }
func (s *lrLiveSession) SetModel(context.Context, string, string) error { return nil }
func (s *lrLiveSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *lrLiveSession) Close(context.Context) error {
	s.adp.mu.Lock()
	s.closed = true
	if s.sid != "" && s.adp.live[s.sid] == s {
		delete(s.adp.live, s.sid)
		delete(s.adp.cfgs, s.sid)
	}
	if s.sid != "" {
		if ch := s.adp.readyCh[s.sid]; ch != nil {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	}
	s.adp.mu.Unlock()
	return nil
}

type liveStreamRewindACPTarget struct {
	dir     string
	ownDir  bool
	repoDir map[string]string
	note    map[string]string
	rewindM map[string]*sync.Mutex
	db      *sql.DB
	svc     *chat.Service
	cpSvc   *checkpoints.Service
	adp     *lrAdapter
	bug     string

	mu                sync.Mutex
	turnTagMu         sync.RWMutex
	repoReady         map[string]bool
	decoders          map[string]*chatjournal.TextAppendDecoder
	decodeErrs        []string
	lastToolOutput    map[string]string
	outputRegressions []string
	promptWireSeq     map[string][]string
	promptOrderErrs   []string
	usageWireCount    int
	noticeWireCount   int
	closedCallbacks   []string
	sessionBooted     map[string]bool
	sessionClosed     map[string]bool
	sessionTurn       map[string]string
	inboundReqs       map[string]*lrInboundTracker
	nextReqSeq        int
	wg                sync.WaitGroup
}

func openLiveStreamRewindACPTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	repoDirs := make(map[string]string, 2)
	notePaths := make(map[string]string, 2)
	rewindMus := make(map[string]*sync.Mutex, 2)
	for _, sid := range []string{"s1", "s2"} {
		rdir := filepath.Join(dir, "repo-"+sid)
		if err := os.MkdirAll(rdir, 0o755); err != nil {
			if ownDir {
				_ = os.RemoveAll(dir)
			}
			return nil, err
		}
		repoDirs[sid] = rdir
		notePaths[sid] = filepath.Join(rdir, "note.txt")
		rewindMus[sid] = &sync.Mutex{}
	}

	db, err := openMigratedSQLite(dir)
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	cpSvc, err := checkpoints.NewService(checkpoints.ServiceOptions{DB: db})
	if err != nil {
		_ = db.Close()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	adp := newLRAdapter()
	t := &liveStreamRewindACPTarget{
		dir:            dir,
		ownDir:         ownDir,
		repoDir:        repoDirs,
		note:           notePaths,
		rewindM:        rewindMus,
		db:             db,
		cpSvc:          cpSvc,
		adp:            adp,
		bug:            req.Bug,
		repoReady:      make(map[string]bool),
		decoders:       make(map[string]*chatjournal.TextAppendDecoder),
		lastToolOutput: make(map[string]string),
		promptWireSeq:  make(map[string][]string),
		sessionBooted:  make(map[string]bool),
		sessionClosed:  make(map[string]bool),
		sessionTurn:    make(map[string]string),
		inboundReqs:    make(map[string]*lrInboundTracker),
	}

	svc, err := chat.NewService(chat.ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(dir, "att"),
		RepoRoot:       repoDirs["s1"],
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
		OnSessionClosed: func(sessionID string) {
			t.mu.Lock()
			t.closedCallbacks = append(t.closedCallbacks, sessionID)
			t.mu.Unlock()
		},
		EmitWireEvent: func(sessionID string, ev chatjournal.WireEvent) {
			t.recordWireEvent(sessionID, ev)
		},
	})
	if err != nil {
		_ = db.Close()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	t.svc = svc

	for _, sid := range []string{"s1", "s2"} {
		if _, err := svc.CreateSession(ctx, chat.CreateSessionRequest{
			ID:           sid,
			WorkspaceDir: repoDirs[sid],
			ProviderKind: "codex",
		}); err != nil {
			svc.Close()
			_ = db.Close()
			if ownDir {
				_ = os.RemoveAll(dir)
			}
			return nil, err
		}
	}
	return t, nil
}

func (t *liveStreamRewindACPTarget) ensureSessionRepo(sid string) error {
	t.mu.Lock()
	ready := t.repoReady[sid]
	t.mu.Unlock()
	if ready {
		return nil
	}
	if err := lrMaterializeGitRepo(t.repoDir[sid]); err != nil {
		return err
	}
	t.mu.Lock()
	t.repoReady[sid] = true
	t.mu.Unlock()
	return nil
}

func (t *liveStreamRewindACPTarget) recordWireEvent(sessionID string, ev chatjournal.WireEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	dec := t.decoders[sessionID]
	if dec == nil {
		dec = chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{
			TextAppend:       true,
			ToolOutputAppend: true,
		})
		t.decoders[sessionID] = dec
	}
	decoded, err := dec.Decode(ev)
	if err != nil {
		t.decodeErrs = append(t.decodeErrs, fmt.Sprintf("%s: %s", sessionID, lrSanitize(err.Error())))
		return
	}
	if decoded.ContextUsageJSON != "" {
		t.usageWireCount++
	}
	for _, it := range decoded.Items {
		if it.Kind == chatjournal.ItemKindTurn {
			prefix := sessionID + "|"
			if it.LifecycleState == "completed" || it.LifecycleState == "cancelled" || it.LifecycleState == "failed" {
				for k := range t.lastToolOutput {
					if strings.HasPrefix(k, prefix) {
						delete(t.lastToolOutput, k)
					}
				}
			} else if it.LifecycleState == "running" {
				keepPrefix := prefix + it.ItemID + "|"
				for k := range t.lastToolOutput {
					if strings.HasPrefix(k, prefix) && !strings.HasPrefix(k, keepPrefix) {
						delete(t.lastToolOutput, k)
					}
				}
			}
		}
		if it.Kind == chatjournal.ItemKindMessage && it.Role == "assistant" &&
			(it.LifecycleState == "completed" || (it.LifecycleState == "running" && it.Text == "")) {
			prefix := sessionID + "|"
			for k := range t.lastToolOutput {
				if strings.HasPrefix(k, prefix) {
					delete(t.lastToolOutput, k)
				}
			}
		}
		if it.Kind == chatjournal.ItemKindStatus && strings.Contains(it.Text, "Compacted") {
			t.noticeWireCount++
		}
		if it.Kind == chatjournal.ItemKindApproval || it.Kind == chatjournal.ItemKindQuestion {
			prev := t.promptWireSeq[it.ItemID]
			if it.LifecycleState == "pending" {
				for _, st := range prev {
					if st != "pending" {
						t.promptOrderErrs = append(t.promptOrderErrs,
							fmt.Sprintf("%s: pending after %s", it.ItemID, st))
					}
				}
			}
			t.promptWireSeq[it.ItemID] = append(prev, it.LifecycleState)
		}
		if it.Kind == chatjournal.ItemKindToolCall && it.OutputHead != "" {
			turnKey := sessionID + "|" + it.TurnItemID + "|" + it.ItemID
			prev := t.lastToolOutput[turnKey]
			if prev != "" && !strings.HasPrefix(it.OutputHead, prev) {
				t.outputRegressions = append(t.outputRegressions,
					lrSanitize(fmt.Sprintf("%s regressed: prev=%q cur=%q", turnKey, prev, it.OutputHead)))
			}
			t.lastToolOutput[turnKey] = it.OutputHead
			if strings.Contains(it.OutputHead, "[T1:") && strings.Contains(it.OutputHead, "[T2:") {
				t.outputRegressions = append(t.outputRegressions,
					lrSanitize(fmt.Sprintf("%s leaked prior turn output: cur=%q", turnKey, it.OutputHead)))
			}
		}
	}
}

func (t *liveStreamRewindACPTarget) Close() error {
	t.mu.Lock()
	for _, tr := range t.inboundReqs {
		if tr.cancelCtx != nil {
			tr.cancelCtx()
		}
	}
	t.mu.Unlock()
	if t.svc != nil {
		t.svc.Close()
	}
	t.wg.Wait()
	if t.db != nil {
		_ = t.db.Close()
	}
	if t.ownDir {
		return os.RemoveAll(t.dir)
	}
	return nil
}

func (t *liveStreamRewindACPTarget) getAdapterCfg(sessionID string) (adapters.SessionConfig, bool) {
	t.adp.mu.Lock()
	defer t.adp.mu.Unlock()
	cfg, ok := t.adp.cfgs[sessionID]
	return cfg, ok
}

func (t *liveStreamRewindACPTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var act struct {
		Op        string `json:"op"`
		SessionID string `json:"sessionId"`
		TurnID    string `json:"turnId"`
		ToolID    string `json:"toolId"`
		EventKind string `json:"eventKind"`
		Delta     string `json:"delta"`
		IsError   bool   `json:"isError"`
		CancelCtx bool   `json:"cancelCtx"`
		Decision  string `json:"decision"`
		Feedback  string `json:"feedback"`
		Mode      string `json:"mode"`
	}
	if err := json.Unmarshal(raw, &act); err != nil {
		return nil, err
	}

	switch act.Op {
	case "boot_session":
		t.mu.Lock()
		closed := t.sessionClosed[act.SessionID]
		t.mu.Unlock()
		if closed {
			return map[string]any{"ok": true, "skipped": "closed"}, nil
		}
		readyCh := t.adp.prepareReady(act.SessionID)
		_, err := t.svc.Send(ctx, chat.SendRequest{
			SessionID: act.SessionID,
			Text:      "boot:" + act.SessionID,
		})
		if err != nil {
			return map[string]any{"ok": true, "booted": false, "error": err.Error()}, nil
		}
		_, ready := t.adp.waitReady(ctx, act.SessionID, readyCh)
		t.mu.Lock()
		t.sessionBooted[act.SessionID] = ready
		t.mu.Unlock()
		return map[string]any{"ok": true, "booted": ready}, nil

	case "turn_start":
		cfg, ok := t.getAdapterCfg(act.SessionID)
		if !ok {
			return map[string]any{"ok": true, "skipped": "not_booted"}, nil
		}
		t.turnTagMu.Lock()
		cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: act.TurnID})
		t.mu.Lock()
		t.sessionTurn[act.SessionID] = act.TurnID
		t.mu.Unlock()
		t.turnTagMu.Unlock()
		return map[string]any{"ok": true, "turnId": act.TurnID}, nil

	case "tool_event":
		cfg, ok := t.getAdapterCfg(act.SessionID)
		if !ok {
			return map[string]any{"ok": true, "skipped": "not_booted"}, nil
		}
		t.turnTagMu.RLock()
		defer t.turnTagMu.RUnlock()
		t.mu.Lock()
		curTurn := t.sessionTurn[act.SessionID]
		t.mu.Unlock()
		tag := "[T0:"
		if strings.Contains(curTurn, "turn-1") {
			tag = "[T1:"
		} else if strings.Contains(curTurn, "turn-2") {
			tag = "[T2:"
		}
		delta := ""
		if act.Delta != "" {
			delta = tag + act.Delta + "]\n"
		}
		ev := adapters.SessionEvent{
			ItemID:   act.ToolID,
			ToolName: "bash",
			IsError:  act.IsError,
		}
		switch act.EventKind {
		case "start":
			ev.Kind = adapters.EventToolStart
			ev.RawInput = json.RawMessage(`{"command":"echo hi"}`)
			ev.Delta = delta
		case "update_delta":
			ev.Kind = adapters.EventToolUpdate
			ev.Delta = delta
		case "update_raw":
			ev.Kind = adapters.EventToolUpdate
			ev.RawOutput = json.RawMessage(`{"partial":true}`)
		case "update_mixed":
			ev.Kind = adapters.EventToolUpdate
			ev.Delta = delta
			ev.RawOutput = json.RawMessage(`{"partial":true,"mixed":1}`)
		case "end":
			ev.Kind = adapters.EventToolEnd
			ev.Delta = delta
			ev.RawOutput = json.RawMessage(`{"exitCode":0}`)
		default:
			return nil, fmt.Errorf("unknown tool event kind %q", act.EventKind)
		}
		cfg.OnEvent(ev)
		return map[string]any{"ok": true, "emitted": act.EventKind}, nil

	case "usage_notice":
		rm := t.rewindM[act.SessionID]
		if rm != nil {
			rm.Lock()
			defer rm.Unlock()
		}
		cfg, ok := t.getAdapterCfg(act.SessionID)
		if !ok {
			return map[string]any{"ok": true, "skipped": "not_booted"}, nil
		}
		cfg.OnEvent(adapters.SessionEvent{
			Kind:   adapters.EventNotice,
			Detail: "Compacted context",
		})
		cfg.OnEvent(adapters.SessionEvent{
			Kind: adapters.EventUsage,
			Usage: &adapters.TokenUsage{
				InputTokens:   500,
				OutputTokens:  120,
				TotalTokens:   620,
				ContextWindow: 200000,
			},
		})
		st, err := t.svc.GetState(ctx, act.SessionID)
		usageSaved := err == nil && strings.Contains(st.ContextUsageJSON, `"input_tokens":500`)
		return map[string]any{"ok": true, "usageSaved": usageSaved}, nil

	case "turn_complete":
		cfg, ok := t.getAdapterCfg(act.SessionID)
		if !ok {
			return map[string]any{"ok": true, "skipped": "not_booted"}, nil
		}
		cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: "ok."})
		cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted})
		return map[string]any{"ok": true, "completed": true}, nil

	case "inbound_req":
		cfg, ok := t.getAdapterCfg(act.SessionID)
		if !ok {
			return map[string]any{"ok": true, "skipped": "not_booted"}, nil
		}
		t.mu.Lock()
		t.nextReqSeq++
		alias := fmt.Sprintf("req-%d", t.nextReqSeq)
		reqCtx, reqCancel := context.WithCancel(context.Background())
		tr := &lrInboundTracker{
			alias: alias, sessionID: act.SessionID, doneCh: make(chan struct{}), cancelCtx: reqCancel,
		}
		t.inboundReqs[alias] = tr
		t.mu.Unlock()

		t.wg.Add(1)
		go func() {
			defer t.wg.Done()
			defer close(tr.doneCh)
			dec, err := cfg.OnInboundRequest(reqCtx, adapters.InboundRequest{
				RequestID: alias,
				Kind:      "can_use_tool",
				Method:    "can_use_tool",
				ToolName:  "Bash",
				ToolUseID: "tu-" + alias,
				Payload:   json.RawMessage(`{"tool_name":"Bash","input":{"command":"ls"}}`),
			})
			t.mu.Lock()
			tr.dec = dec
			tr.errStr = lrErrString(err)
			tr.done = true
			t.mu.Unlock()
		}()

		if act.CancelCtx {
			time.Sleep(1 * time.Millisecond)
			reqCancel()
			select {
			case <-tr.doneCh:
			case <-time.After(2500 * time.Millisecond):
			}
			t.mu.Lock()
			done, dec := tr.done, tr.dec
			t.mu.Unlock()
			return map[string]any{
				"ok":        true,
				"alias":     alias,
				"cancelled": true,
				"done":      done,
				"decCancel": dec.Cancel,
			}, nil
		}
		time.Sleep(2 * time.Millisecond)
		return map[string]any{"ok": true, "alias": alias}, nil

	case "resolve_live":
		pending, err := t.svc.ListPrompts(ctx, act.SessionID)
		if err != nil || len(pending) == 0 {
			return map[string]any{"ok": true, "resolved": false}, nil
		}
		target := pending[0]
		res, err := t.svc.ResolvePrompt(ctx, chat.PromptResolveRequest{
			SessionID: act.SessionID,
			PromptID:  target.PromptID,
			Decision:  act.Decision,
			Scope:     chat.PromptScopeOnce,
			Feedback:  act.Feedback,
		})
		if err != nil {
			return map[string]any{"ok": true, "resolved": false, "error": err.Error()}, nil
		}
		return map[string]any{
			"ok":          true,
			"resolved":    true,
			"decision":    res.Decision,
			"cascadedLen": len(res.CascadedPromptIDs),
		}, nil

	case "stop_session":
		t.mu.Lock()
		closed := t.sessionClosed[act.SessionID]
		t.mu.Unlock()
		if closed {
			return map[string]any{"ok": true, "skipped": "closed"}, nil
		}
		err := t.svc.StopSession(ctx, act.SessionID)
		remaining, _ := t.svc.ListPrompts(ctx, act.SessionID)
		return map[string]any{
			"ok":               true,
			"stopped":          err == nil,
			"remainingPending": len(remaining),
			"error":            lrErrString(err),
		}, nil

	case "close_session":
		t.mu.Lock()
		alreadyClosed := t.sessionClosed[act.SessionID]
		t.mu.Unlock()
		if alreadyClosed {
			return map[string]any{"ok": true, "skipped": "already_closed"}, nil
		}
		err := t.svc.CloseSession(ctx, act.SessionID)
		t.mu.Lock()
		t.sessionClosed[act.SessionID] = true
		var trackers []*lrInboundTracker
		for _, tr := range t.inboundReqs {
			if tr.sessionID == act.SessionID {
				trackers = append(trackers, tr)
			}
		}
		t.mu.Unlock()

		hungCount := 0
		deadline := time.Now().Add(500 * time.Millisecond)
		for _, tr := range trackers {
			rem := time.Until(deadline)
			if rem <= 0 {
				select {
				case <-tr.doneCh:
				default:
					hungCount++
					tr.cancelCtx()
				}
				continue
			}
			select {
			case <-tr.doneCh:
			case <-time.After(rem):
				hungCount++
				tr.cancelCtx()
			}
		}
		remaining, _ := t.svc.ListPrompts(ctx, act.SessionID)
		t.mu.Lock()
		cbFired := slices.Contains(t.closedCallbacks, act.SessionID)
		t.mu.Unlock()
		return map[string]any{
			"ok":               err == nil,
			"closed":           true,
			"onClosedFired":    cbFired,
			"hungInbounds":     hungCount,
			"remainingPending": len(remaining),
		}, nil

	case "rewind_file_contract":
		rm := t.rewindM[act.SessionID]
		if rm != nil {
			rm.Lock()
			defer rm.Unlock()
		}
		t.mu.Lock()
		closed := t.sessionClosed[act.SessionID]
		t.mu.Unlock()
		if closed {
			return map[string]any{"ok": true, "skipped": "closed"}, nil
		}
		if err := t.ensureSessionRepo(act.SessionID); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		rdir := t.repoDir[act.SessionID]
		notePath := t.note[act.SessionID]
		st, err := t.svc.GetState(ctx, act.SessionID)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		m1 := "m1-" + st.Epoch
		m2 := "m2-" + st.Epoch
		if err := os.WriteFile(notePath, []byte("v1\n"), 0o600); err != nil {
			return nil, err
		}
		t.svc.PersistItem(ctx, act.SessionID, st.Epoch, m1, "turn-cp-1", chatjournal.ItemKindMessage, "user", "completed", "first")
		t.svc.PersistItem(ctx, act.SessionID, st.Epoch, m2, "turn-cp-2", chatjournal.ItemKindMessage, "user", "completed", "second")
		if _, err := t.cpSvc.CaptureTurnBaseline(ctx, checkpoints.CaptureRequest{
			SessionID: act.SessionID, ItemID: m2, CWD: rdir,
		}); err != nil {
			return map[string]any{"ok": false, "error": "capture m2: " + err.Error()}, nil
		}
		if err := os.WriteFile(notePath, []byte("v2-dirty\n"), 0o600); err != nil {
			return nil, err
		}

		req := chat.RewindRequest{
			SessionID:     act.SessionID,
			ItemID:        m2,
			ExpectedEpoch: st.Epoch,
		}
		filesFalse := false
		filesTrue := true
		switch act.Mode {
		case "files_false_overrides_restore_true":
			req.RestoreFiles = true
			req.Files = &filesFalse
			if t.bug == "planted_rewind_mutates_file" {
				req.Files = nil
			}
		case "default_false":
			req.RestoreFiles = false
			req.Files = nil
		case "files_true":
			req.RestoreFiles = false
			req.Files = &filesTrue
		}

		res, rerr := t.svc.RewindSession(ctx, req)
		if rerr != nil {
			return map[string]any{"ok": true, "rewound": false, "mode": act.Mode, "error": rerr.Error()}, nil
		}
		afterBytes, _ := os.ReadFile(notePath)
		pendingAfter, _ := t.svc.ListPrompts(ctx, act.SessionID)
		staleEpochPrompts := 0
		for _, p := range pendingAfter {
			if p.Epoch != res.Epoch {
				staleEpochPrompts++
			}
		}
		return map[string]any{
			"ok":                true,
			"rewound":           true,
			"mode":              act.Mode,
			"phase":             string(res.Phase),
			"filesRestored":     res.FilesRestored,
			"fileContent":       string(afterBytes),
			"staleEpochPrompts": staleEpochPrompts,
		}, nil

	case "check_acp":
		regErr := acp.ValidateRegistry()
		disabled := []string{}
		missing := []string{}
		for _, agent := range []string{"opencode", "opencode2", "kilo", "mimo-code", "mimo"} {
			spec, ok := acp.LookupSpec(agent)
			if !ok {
				missing = append(missing, agent)
				continue
			}
			for k, v := range spec.Env {
				if strings.HasSuffix(k, "_ENABLE_QUESTION_TOOL") && strings.EqualFold(v, "false") {
					disabled = append(disabled, agent+":"+k+"="+v)
				}
			}
		}
		return map[string]any{
			"ok":           true,
			"registryErr":  lrErrString(regErr),
			"missingSpecs": missing,
			"disabledTool": disabled,
		}, nil

	default:
		return nil, fmt.Errorf("live_stream_rewind_acp: unknown op %q", act.Op)
	}
}

func (t *liveStreamRewindACPTarget) Observe(ctx context.Context) (any, error) {
	t.mu.Lock()
	decodeErrs := nonNilSlice(slices.Clone(t.decodeErrs))
	outputRegs := nonNilSlice(slices.Clone(t.outputRegressions))
	promptOrderErrs := nonNilSlice(slices.Clone(t.promptOrderErrs))
	usageWireCount := t.usageWireCount
	noticeWireCount := t.noticeWireCount
	closedList := nonNilSlice(slices.Clone(t.closedCallbacks))
	closedSessions := make([]string, 0, len(t.sessionClosed))
	for sid, isClosed := range t.sessionClosed {
		if isClosed {
			closedSessions = append(closedSessions, sid)
		}
	}
	t.mu.Unlock()

	closedWithPending := []string{}
	for _, sid := range closedSessions {
		rem, _ := t.svc.ListPrompts(ctx, sid)
		if len(rem) > 0 {
			closedWithPending = append(closedWithPending, sid)
		}
	}
	slices.Sort(closedList)
	slices.Sort(closedWithPending)

	return map[string]any{
		"decodeErrs":        decodeErrs,
		"outputRegressions": outputRegs,
		"promptOrderErrs":   promptOrderErrs,
		"usageWireCount":    usageWireCount,
		"noticeWireCount":   noticeWireCount,
		"closedCallbacks":   closedList,
		"closedWithPending": closedWithPending,
	}, nil
}
