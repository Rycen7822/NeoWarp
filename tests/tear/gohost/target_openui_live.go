package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("openui_live", openOpenUILiveTarget)
}

type openuiLiveAction struct {
	Op              string `json:"op"`
	DocKind         string `json:"docKind,omitempty"`
	Mount           bool   `json:"mount,omitempty"`
	QueryID         string `json:"queryId,omitempty"`
	ViaButton       bool   `json:"viaButton,omitempty"`
	Paused          bool   `json:"paused,omitempty"`
	MinRefresh      int    `json:"minRefresh,omitempty"`
	IdleSlowdown    int    `json:"idleSlowdown,omitempty"`
	AutoPause       *bool  `json:"autoPause,omitempty"`
	MaxPolling      int    `json:"maxPolling,omitempty"`
	VarName         string `json:"varName,omitempty"`
	Value           string `json:"value,omitempty"`
	Seconds         int    `json:"seconds,omitempty"`
	Ignore          bool   `json:"ignore,omitempty"`
	Which           string `json:"which,omitempty"`
	CallID          int    `json:"callId,omitempty"`
	Outcome         string `json:"outcome,omitempty"`
	Val             int    `json:"val,omitempty"`
	Target          string `json:"target,omitempty"`
	UpdatedAt       string `json:"updatedAt,omitempty"`
	Order           string `json:"order,omitempty"`
	MountAfter      bool   `json:"mountAfter,omitempty"`
	WithWidgetClick bool   `json:"withWidgetClick,omitempty"`
}

type openuiLiveCallRecord struct {
	ID           int            `json:"id"`
	Tool         string         `json:"tool"`
	FeedID       string         `json:"feedId"`
	Filter       string         `json:"filter,omitempty"`
	Target       string         `json:"target,omitempty"`
	Forced       bool           `json:"forced"`
	IgnoreCancel bool           `json:"ignoreCancel"`
	Cancelled    bool           `json:"cancelled"`
	Resolved     bool           `json:"resolved"`
	Outcome      string         `json:"outcome,omitempty"`
	Origin       string         `json:"origin,omitempty"`
	Args         map[string]any `json:"args,omitempty"`
}

type openuiLiveOutcome struct {
	val     any
	err     error
	outcome string
}

type openuiLivePending struct {
	rec          openuiLiveCallRecord
	ctx          context.Context
	replyCh      chan openuiLiveOutcome
	doneCh       chan struct{}
	cancelled    atomic.Bool
	resolved     atomic.Bool
	ignoreCancel bool
}

type openuiLiveSummaryDTO struct {
	Status      string `json:"status"`
	IntervalSec int    `json:"intervalSec"`
	LastUpdated string `json:"lastUpdated"`
	ErrorCount  int    `json:"errorCount"`
	ActiveCount int    `json:"activeCount"`
	Paused      bool   `json:"paused"`
}

type openuiLiveSnap struct {
	Mounted          bool                 `json:"mounted"`
	DocKind          string               `json:"docKind"`
	UserPaused       bool                 `json:"userPaused"`
	HostPaused       bool                 `json:"hostPaused"`
	Policy           openui.LivePolicy    `json:"policy"`
	Summary          openuiLiveSummaryDTO `json:"summary"`
	EffectiveSecs    map[string]int       `json:"effectiveSecs"`
	EffectiveOK      map[string]bool      `json:"effectiveOk"`
	QueryLoading     []string             `json:"queryLoading"`
	QueryErrorCodes  map[string]string    `json:"queryErrorCodes"`
	PendingIDs       []int                `json:"pendingIds"`
	PendingFeedIDs   map[int]string       `json:"pendingFeedIds"`
	PendingCancelled map[int]bool         `json:"pendingCancelled"`
	TotalCalls       int                  `json:"totalCalls"`
	TimerCount       int                  `json:"timerCount"`
	NextTimerSec     int                  `json:"nextTimerSec"`
	StatusStripText  string               `json:"statusStripText"`
	PauseButtonText  string               `json:"pauseButtonText"`
	RootText         string               `json:"rootText"`
	ReactiveErrors   int                  `json:"reactiveErrors"`
	FilterState      string               `json:"filterState"`
	QueryRev         uint64               `json:"queryRev"`
}

type openuiLiveReply struct {
	OK                bool                   `json:"ok"`
	Panicked          bool                   `json:"panicked,omitempty"`
	Panic             string                 `json:"panic,omitempty"`
	Error             string                 `json:"error,omitempty"`
	StartedCalls      []openuiLiveCallRecord `json:"startedCalls,omitempty"`
	ResolvedCall      *openuiLiveCallRecord  `json:"resolvedCall,omitempty"`
	QueryRevBefore    uint64                 `json:"queryRevBefore,omitempty"`
	QueryRevAfter     uint64                 `json:"queryRevAfter,omitempty"`
	CallsBefore       int                    `json:"callsBefore,omitempty"`
	CallsAfter        int                    `json:"callsAfter,omitempty"`
	CallsDuringSync   int                    `json:"callsDuringSync,omitempty"`
	CallsDuringImport int                    `json:"callsDuringImport,omitempty"`
	PrevDocKind       string                 `json:"prevDocKind,omitempty"`
	SnapshotPreserved bool                   `json:"snapshotPreserved,omitempty"`
	SnapshotDiff      string                 `json:"snapshotDiff,omitempty"`
	Deadlocked        bool                   `json:"deadlocked,omitempty"`
	Snap              openuiLiveSnap         `json:"snap"`
}

type openuiLiveTarget struct {
	mu           sync.Mutex
	lib          *openui.LibrarySpec
	toks         kit.Tokens
	rt           *openui.Runtime
	doc          *openui.Document
	docKind      string
	tt           *ui.Tester
	hostPaused   *ui.Signal[bool]
	policySig    *ui.Signal[openui.LivePolicy]
	curPolicy    openui.LivePolicy
	toolMu       sync.Mutex
	autoMode     bool
	autoOutcome  openuiLiveOutcome
	ignoreCancel bool
	curOrigin    string
	nextCallID   int
	calls        []openuiLiveCallRecord
	pending      map[int]*openuiLivePending
	callAddedCh  chan struct{}
	closingCh    chan struct{}
	closedOnce   sync.Once
}

func openOpenUILiveTarget(_ context.Context, _ openRequest) (targetInstance, error) {
	lib := openui.DefaultNeoWarpLibrary()
	toks := kit.ResolveTokensOrDefault(kit.Tokens{Locale: i18n.LocaleEN})
	pol := openui.DefaultLivePolicy()
	t := &openuiLiveTarget{
		lib:         lib,
		toks:        toks,
		curPolicy:   pol,
		hostPaused:  ui.NewSignal(false),
		policySig:   ui.NewSignal(pol),
		autoOutcome: openuiLiveMakeOutcome("stopped", 1, "t1", "10:00:01"),
		pending:     make(map[int]*openuiLivePending),
		callAddedCh: make(chan struct{}, 64),
		closingCh:   make(chan struct{}),
	}
	t.rt = openui.NewRuntimeCtx(t.toolHandler)
	t.rt.SetPolicy(pol)
	t.docKind = "single"
	t.doc = t.parseDoc("single")
	t.toolMu.Lock()
	t.autoMode = true
	t.toolMu.Unlock()
	t.rt.SyncDocument(t.doc)
	t.toolMu.Lock()
	t.autoMode = false
	t.toolMu.Unlock()
	return t, nil
}

func openuiLiveDocSource(kind string) (string, bool) {
	switch kind {
	case "single":
		return strings.Join([]string{
			`$filter = "A"`,
			`m = Query("feed.read", {id: "feed-1", filter: $filter}, {status: "stopped", data: {v: 0}}, 3)`,
			`btn = Button("ManualRun", Action([@Run(m)]))`,
			`root = Stack([btn, Text("S:" + @Default(m.status, "none") + " V:" + @Default(m.data.v, 0) + " F:" + $filter)])`,
		}, "\n"), false
	case "single_alt":
		return strings.Join([]string{
			`$filter = "A"`,
			`m = Query("feed.read", {id: "feed-2", filter: $filter}, {status: "stopped", data: {v: 0}}, 3)`,
			`btn = Button("ManualRun", Action([@Run(m)]))`,
			`root = Stack([btn, Text("S:" + @Default(m.status, "none") + " V:" + @Default(m.data.v, 0) + " F:" + $filter)])`,
		}, "\n"), false
	case "multi":
		return strings.Join([]string{
			`$filter = "A"`,
			`m1 = Query("feed.read", {id: "feed-1", filter: $filter}, {status: "stopped", data: {v: 0}}, 3)`,
			`m2 = Query("feed.read", {id: "feed-2"}, {status: "stopped", data: {v: 0}}, 5)`,
			`b1 = Button("RunM1", Action([@Run(m1)]))`,
			`b2 = Button("RunM2", Action([@Run(m2)]))`,
			`t = Text("M1:" + @Default(m1.status, "none") + "/" + @Default(m1.data.v, 0) + " M2:" + @Default(m2.status, "none"))`,
			`root = Stack([b1, b2, t])`,
		}, "\n"), false
	case "dep_chain":
		return strings.Join([]string{
			`m1 = Query("feed.read", {id: "feed-parent"}, {status: "stopped", target: "t0", data: {v: 0}}, 3)`,
			`m2 = Query("feed.read", {id: "feed-child", target: m1.target}, {status: "stopped", data: {v: 0}}, 3)`,
			`b1 = Button("RunM1", Action([@Run(m1)]))`,
			`b2 = Button("RunM2", Action([@Run(m2)]))`,
			`root = Stack([b1, b2, Text("P:" + @Default(m1.target, "") + " C:" + @Default(m2.data.v, 0))])`,
		}, "\n"), false
	case "no_query":
		return strings.Join([]string{
			`$filter = "A"`,
			`root = Text("NoQuery F:" + $filter)`,
		}, "\n"), false
	case "with_widget":
		return strings.Join([]string{
			`$filter = "A"`,
			`m = Query("feed.read", {id: "feed-1", filter: $filter}, {status: "stopped", data: {v: 0}}, 3)`,
			`d = Details("Panel", [Text("Inner " + $filter)])`,
			`tm = Timer(60, false, "Countdown")`,
			`root = Stack([d, tm, Text("S:" + @Default(m.status, "none") + " F:" + $filter)])`,
		}, "\n"), false
	default:
		return openuiLiveDocSource("single")
	}
}

func openuiLiveMakeOutcome(kind string, val int, target, updatedAt string) openuiLiveOutcome {
	if updatedAt == "" {
		updatedAt = fmt.Sprintf("10:00:%02d", (val%59)+1)
	}
	if kind == "rpc_error" {
		return openuiLiveOutcome{
			err:     fmt.Errorf("rpc failed v=%d", val),
			outcome: "rpc_error",
		}
	}
	m := map[string]any{
		"status":     kind,
		"updated_at": updatedAt,
		"data":       map[string]any{"v": float64(val)},
	}
	if target != "" {
		m["target"] = target
	}
	if kind == "error" {
		m["error"] = fmt.Sprintf("feed error v=%d", val)
	} else if kind == "wsl_stopped" {
		m["error"] = "wsl distro is not running"
	}
	return openuiLiveOutcome{val: m, outcome: kind}
}

func (t *openuiLiveTarget) parseDoc(kind string) *openui.Document {
	src, streaming := openuiLiveDocSource(kind)
	doc := openui.ParseBatch(t.lib, src)
	doc.Streaming = streaming
	return doc
}

func (t *openuiLiveTarget) toolHandler(ctx context.Context, tool string, args map[string]any) (any, error) {
	t.toolMu.Lock()
	t.nextCallID++
	id := t.nextCallID
	feedID, _ := args["id"].(string)
	filter, _ := args["filter"].(string)
	target, _ := args["target"].(string)
	forced := openui.IsForcedRefresh(ctx)
	auto := t.autoMode
	autoOut := t.autoOutcome
	ign := t.ignoreCancel
	origin := t.curOrigin
	rec := openuiLiveCallRecord{
		ID:           id,
		Tool:         tool,
		FeedID:       feedID,
		Filter:       filter,
		Target:       target,
		Forced:       forced,
		IgnoreCancel: ign,
		Origin:       origin,
		Args:         args,
	}
	if auto {
		rec.Resolved = true
		rec.Outcome = autoOut.outcome
		t.calls = append(t.calls, rec)
		t.toolMu.Unlock()
		return autoOut.val, autoOut.err
	}
	pc := &openuiLivePending{
		rec:          rec,
		ctx:          ctx,
		replyCh:      make(chan openuiLiveOutcome, 1),
		doneCh:       make(chan struct{}),
		ignoreCancel: ign,
	}
	t.calls = append(t.calls, rec)
	t.pending[id] = pc
	select {
	case t.callAddedCh <- struct{}{}:
	default:
	}
	t.toolMu.Unlock()

	defer close(pc.doneCh)

	if !ign {
		select {
		case out := <-pc.replyCh:
			pc.resolved.Store(true)
			t.finishPendingCall(id, out.outcome, ctx.Err() != nil)
			return out.val, out.err
		case <-ctx.Done():
			pc.cancelled.Store(true)
			t.finishPendingCall(id, "cancelled", true)
			return nil, ctx.Err()
		case <-t.closingCh:
			pc.cancelled.Store(true)
			t.finishPendingCall(id, "closed", true)
			return nil, context.Canceled
		}
	}

	ctxDoneCh := ctx.Done()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case out := <-pc.replyCh:
			pc.resolved.Store(true)
			t.finishPendingCall(id, out.outcome, pc.cancelled.Load() || ctx.Err() != nil)
			return out.val, out.err
		case <-ctxDoneCh:
			pc.cancelled.Store(true)
			ctxDoneCh = nil
		case <-t.closingCh:
			pc.cancelled.Store(true)
			t.finishPendingCall(id, "closed", true)
			return nil, context.Canceled
		case <-timer.C:
			t.finishPendingCall(id, "timeout", true)
			return nil, context.DeadlineExceeded
		}
	}
}

func (t *openuiLiveTarget) finishPendingCall(id int, outcome string, cancelled bool) {
	t.toolMu.Lock()
	delete(t.pending, id)
	for i := range t.calls {
		if t.calls[i].ID == id {
			t.calls[i].Resolved = true
			t.calls[i].Cancelled = cancelled
			t.calls[i].Outcome = outcome
			break
		}
	}
	t.toolMu.Unlock()
}

func (t *openuiLiveTarget) setOrigin(origin string) {
	t.toolMu.Lock()
	t.curOrigin = origin
	t.toolMu.Unlock()
}

func (t *openuiLiveTarget) callsLen() int {
	t.toolMu.Lock()
	n := len(t.calls)
	t.toolMu.Unlock()
	return n
}

func (t *openuiLiveTarget) callsSince(prev int) []openuiLiveCallRecord {
	t.toolMu.Lock()
	defer t.toolMu.Unlock()
	if prev >= len(t.calls) {
		return nil
	}
	out := make([]openuiLiveCallRecord, len(t.calls)-prev)
	copy(out, t.calls[prev:])
	return out
}

func (t *openuiLiveTarget) syncPendingToLoadingLocked(maxWait time.Duration) {
	if t.rt == nil {
		return
	}
	want := len(t.rt.QueryLoading())
	if want == 0 {
		return
	}
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		t.toolMu.Lock()
		have := 0
		for _, pc := range t.pending {
			if !pc.cancelled.Load() && pc.ctx.Err() == nil {
				have++
			}
		}
		t.toolMu.Unlock()
		if have >= want {
			return
		}
		select {
		case <-t.callAddedCh:
		case <-time.After(1 * time.Millisecond):
		}
	}
}

func (t *openuiLiveTarget) frameLocked() {
	if t.tt != nil {
		t.tt.Frame()
	}
}

func (t *openuiLiveTarget) settleFrameLocked(prevRev uint64, maxWait time.Duration) {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		t.frameLocked()
		if t.rt != nil && t.rt.QueryRevision().Peek() > prevRev {
			t.frameLocked()
			return
		}
		time.Sleep(1 * time.Millisecond)
	}
	t.frameLocked()
}

func (t *openuiLiveTarget) unmountLocked() {
	if t.tt != nil {
		t.tt.Close()
		t.tt = nil
	}
}

func (t *openuiLiveTarget) mountLocked() {
	if t.tt != nil {
		return
	}
	rt := t.rt
	doc := t.doc
	toks := t.toks
	hp := t.hostPaused
	ps := t.policySig
	t.tt = ui.NewTester(func() {
		openui.RenderDocument(openui.RenderProps{
			Tokens:     toks,
			Doc:        doc,
			Runtime:    rt,
			HostPaused: hp,
			Policy:     ps,
		})
	}, 900, 600)
	t.tt.Frame()
}

func (t *openuiLiveTarget) observeLocked() openuiLiveSnap {
	pol := t.curPolicy.Normalize()
	sum := t.rt.LiveSummary(pol)
	effSecs := make(map[string]int)
	effOK := make(map[string]bool)
	for _, qid := range []string{"m", "m1", "m2"} {
		if t.doc != nil && t.doc.Queries[qid] != nil {
			sec, ok := t.rt.EffectiveRefreshSeconds(qid, pol)
			effSecs[qid] = sec
			effOK[qid] = ok
		}
	}
	errCodes := make(map[string]string)
	for id, diag := range t.rt.QueryErrors() {
		errCodes[id] = diag.Code
	}

	t.toolMu.Lock()
	pendingIDs := make([]int, 0, len(t.pending))
	pendingFeeds := make(map[int]string, len(t.pending))
	pendingCanc := make(map[int]bool, len(t.pending))
	for id, pc := range t.pending {
		pendingIDs = append(pendingIDs, id)
		pendingFeeds[id] = pc.rec.FeedID
		pendingCanc[id] = pc.cancelled.Load() || pc.ctx.Err() != nil
	}
	slices.Sort(pendingIDs)
	totalCalls := len(t.calls)
	t.toolMu.Unlock()

	loading := nonNilSlice(t.rt.QueryLoading())
	stripText := ""
	pauseBtnText := ""
	rootText := ""
	timerCount := 0
	nextTimerSec := -1
	reErrs := 0

	if t.tt != nil {
		t.tt.Frame()
		timerCount = t.tt.Timers()
		if d, ok := t.tt.NextTimer(); ok {
			nextTimerSec = int((d + 500*time.Millisecond) / time.Second)
		}
		reErrs = len(t.tt.Untracked()) + len(t.tt.OwnedWrites()) + len(t.tt.StoreWrites()) + len(t.tt.StaticEffects())
		for _, txt := range t.tt.Texts() {
			if strings.HasPrefix(txt, "Live") || strings.HasPrefix(txt, "Paused") ||
				strings.HasPrefix(txt, "Idle") || strings.HasPrefix(txt, "Refresh error") ||
				strings.HasPrefix(txt, "Finished") {
				if stripText == "" {
					stripText = txt
				}
			}
			if txt == "Pause" || txt == "Resume" {
				pauseBtnText = txt
			}
			if strings.HasPrefix(txt, "S:") || strings.HasPrefix(txt, "M1:") ||
				strings.HasPrefix(txt, "P:") || strings.HasPrefix(txt, "NoQuery") {
				rootText = txt
			}
		}
	} else if curDoc := t.rt.EvaluateCurrent(); curDoc != nil && curDoc.Root != nil {
		rootText = openuiLiveFirstText(curDoc.Root)
	}
	filterVal, _ := t.rt.GetState("$filter").(string)

	return openuiLiveSnap{
		Mounted:    t.tt != nil,
		DocKind:    t.docKind,
		UserPaused: t.rt.LivePaused().Peek(),
		HostPaused: t.hostPaused.Peek(),
		Policy:     pol,
		Summary: openuiLiveSummaryDTO{
			Status:      sum.Status,
			IntervalSec: sum.IntervalSec,
			LastUpdated: sum.LastUpdated,
			ErrorCount:  sum.ErrorCount,
			ActiveCount: sum.ActiveCount,
			Paused:      sum.Paused,
		},
		EffectiveSecs:    effSecs,
		EffectiveOK:      effOK,
		QueryLoading:     loading,
		QueryErrorCodes:  errCodes,
		PendingIDs:       pendingIDs,
		PendingFeedIDs:   pendingFeeds,
		PendingCancelled: pendingCanc,
		TotalCalls:       totalCalls,
		TimerCount:       timerCount,
		NextTimerSec:     nextTimerSec,
		StatusStripText:  stripText,
		PauseButtonText:  pauseBtnText,
		RootText:         rootText,
		ReactiveErrors:   reErrs,
		FilterState:      filterVal,
		QueryRev:         t.rt.QueryRevision().Peek(),
	}
}

func openuiLiveFirstText(node *openui.ComponentNode) string {
	if node == nil {
		return ""
	}
	if node.Type == "Text" {
		if s, ok := node.Props["text"].(string); ok {
			return s
		}
	}
	if kids, ok := node.Props["children"].([]any); ok {
		for _, k := range kids {
			if cn, ok := k.(*openui.ComponentNode); ok {
				if s := openuiLiveFirstText(cn); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func openuiLiveCompareSnaps(a, b openui.RuntimeSnapshot) (bool, string) {
	if a.LivePaused != b.LivePaused {
		return false, fmt.Sprintf("LivePaused %v != %v", a.LivePaused, b.LivePaused)
	}
	ba, _ := json.Marshal(a.State)
	bb, _ := json.Marshal(b.State)
	if string(ba) != string(bb) {
		return false, fmt.Sprintf("State %s != %s", string(ba), string(bb))
	}
	wa, _ := json.Marshal(a.WidgetStates)
	wb, _ := json.Marshal(b.WidgetStates)
	if string(wa) != string(wb) {
		return false, fmt.Sprintf("WidgetStates %s != %s", string(wa), string(wb))
	}
	return true, ""
}

func (t *openuiLiveTarget) pickPending(which string, callID int) *openuiLivePending {
	t.toolMu.Lock()
	defer t.toolMu.Unlock()
	if len(t.pending) == 0 {
		return nil
	}
	if callID > 0 {
		if pc, ok := t.pending[callID]; ok {
			return pc
		}
	}
	ids := make([]int, 0, len(t.pending))
	for id := range t.pending {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if which == "newest" {
		return t.pending[ids[len(ids)-1]]
	}
	return t.pending[ids[0]]
}

func (t *openuiLiveTarget) drainPendingLocked() {
	t.toolMu.Lock()
	pcs := make([]*openuiLivePending, 0, len(t.pending))
	for _, pc := range t.pending {
		pcs = append(pcs, pc)
	}
	t.toolMu.Unlock()
	for _, pc := range pcs {
		select {
		case pc.replyCh <- openuiLiveOutcome{err: context.Canceled, outcome: "drained"}:
		default:
		}
	}
}

func (t *openuiLiveTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a openuiLiveAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()

	callsBefore := t.callsLen()
	revBefore := t.rt.QueryRevision().Peek()
	rep := openuiLiveReply{
		OK:             true,
		CallsBefore:    callsBefore,
		QueryRevBefore: revBefore,
		PrevDocKind:    t.docKind,
	}

	switch a.Op {
	case "init_doc":
		t.unmountLocked()
		t.rt.CancelInFlight()
		t.drainPendingLocked()
		t.rt = openui.NewRuntimeCtx(t.toolHandler)
		t.rt.SetPolicy(t.curPolicy)
		t.hostPaused.Set(false)
		t.policySig.Set(t.curPolicy)
		t.setOrigin("init_doc")
		t.docKind = a.DocKind
		if t.docKind == "" {
			t.docKind = "single"
		}
		t.doc = t.parseDoc(t.docKind)
		if a.Mount {
			t.mountLocked()
			t.syncPendingToLoadingLocked(50 * time.Millisecond)
		} else {
			t.toolMu.Lock()
			t.autoMode = true
			t.toolMu.Unlock()
			t.rt.SyncDocument(t.doc)
			t.toolMu.Lock()
			t.autoMode = false
			t.toolMu.Unlock()
		}

	case "mount":
		t.setOrigin("mount")
		t.mountLocked()
		t.syncPendingToLoadingLocked(50 * time.Millisecond)

	case "unmount":
		t.unmountLocked()
		time.Sleep(2 * time.Millisecond)

	case "sync_doc":
		t.setOrigin("sync_doc")
		kind := a.DocKind
		if kind == "" {
			kind = "single_alt"
		}
		t.docKind = kind
		t.doc = t.parseDoc(kind)
		if t.tt == nil {
			t.toolMu.Lock()
			t.autoMode = true
			t.toolMu.Unlock()
			t.rt.SyncDocument(t.doc)
			t.toolMu.Lock()
			t.autoMode = false
			t.toolMu.Unlock()
		} else {
			t.rt.SyncDocument(t.doc)
			t.tt.Frame()
			t.syncPendingToLoadingLocked(50 * time.Millisecond)
		}

	case "refresh_all_now":
		t.setOrigin("refresh_all_now")
		if a.ViaButton && t.tt != nil {
			if err := t.tt.Click("Refresh"); err != nil {
				rep.OK = false
				rep.Error = err.Error()
			} else {
				t.tt.Frame()
			}
		} else {
			t.rt.RefreshAllNowAsync(nil)
		}
		t.syncPendingToLoadingLocked(50 * time.Millisecond)

	case "refresh_active_polling":
		t.setOrigin("refresh_active_polling")
		t.rt.RefreshActivePollingAsync(nil)
		t.syncPendingToLoadingLocked(50 * time.Millisecond)

	case "refresh_query_async":
		t.setOrigin("refresh_query_async")
		qid := a.QueryID
		if qid == "" {
			qid = "m"
		}
		t.rt.RefreshQueryAsync(qid, nil)
		t.syncPendingToLoadingLocked(50 * time.Millisecond)

	case "dispatch_run":
		t.setOrigin("dispatch_run")
		qid := a.QueryID
		if qid == "" {
			qid = "m"
		}
		if a.ViaButton && t.tt != nil {
			label := "ManualRun"
			if qid == "m1" {
				label = "RunM1"
			} else if qid == "m2" {
				label = "RunM2"
			}
			if err := t.tt.Click(label); err != nil {
				rep.OK = false
				rep.Error = err.Error()
			} else {
				t.tt.Frame()
				t.syncPendingToLoadingLocked(50 * time.Millisecond)
			}
		} else {
			plan := &openui.ActionPlan{
				Actions: []openui.ActionStep{{Action: "Run", Args: []any{qid}}},
			}
			if t.tt == nil {
				t.toolMu.Lock()
				t.autoMode = true
				t.toolMu.Unlock()
				t.rt.DispatchAction(plan, "", nil)
				t.toolMu.Lock()
				t.autoMode = false
				t.toolMu.Unlock()
			} else {
				t.rt.DispatchAction(plan, "", nil)
				t.syncPendingToLoadingLocked(50 * time.Millisecond)
			}
		}

	case "set_paused":
		t.setOrigin("set_paused")
		t.rt.SetLivePaused(a.Paused)
		t.frameLocked()
		if !a.Paused {
			t.syncPendingToLoadingLocked(50 * time.Millisecond)
		} else {
			time.Sleep(2 * time.Millisecond)
		}

	case "set_host_paused":
		t.setOrigin("set_host_paused")
		t.hostPaused.Set(a.Paused)
		t.frameLocked()
		if !a.Paused {
			t.syncPendingToLoadingLocked(50 * time.Millisecond)
		} else {
			time.Sleep(2 * time.Millisecond)
		}

	case "set_policy":
		p := t.curPolicy
		if a.MinRefresh > 0 {
			p.MinRefreshSeconds = a.MinRefresh
		}
		if a.IdleSlowdown >= 0 {
			p.IdleSlowdownSeconds = a.IdleSlowdown
		}
		if a.AutoPause != nil {
			p.AutoPauseInactive = *a.AutoPause
		}
		if a.MaxPolling > 0 {
			p.MaxPollingQueries = a.MaxPolling
		}
		p = p.Normalize()
		t.curPolicy = p
		t.rt.SetPolicy(p)
		t.policySig.Set(p)
		t.frameLocked()

	case "set_state":
		t.setOrigin("set_state")
		vn := a.VarName
		if vn == "" {
			vn = "$filter"
		}
		if t.tt == nil {
			t.toolMu.Lock()
			t.autoMode = true
			t.toolMu.Unlock()
			t.rt.SetState(vn, a.Value)
			t.toolMu.Lock()
			t.autoMode = false
			t.toolMu.Unlock()
		} else {
			t.rt.SetState(vn, a.Value)
			t.frameLocked()
			t.syncPendingToLoadingLocked(50 * time.Millisecond)
		}

	case "advance_timers":
		t.setOrigin("timer_tick")
		secs := a.Seconds
		if secs <= 0 {
			secs = 3
		}
		if t.tt != nil {
			t.tt.Advance(time.Duration(secs) * time.Second)
			t.tt.Frame()
			t.syncPendingToLoadingLocked(50 * time.Millisecond)
		}

	case "cancel_in_flight":
		t.rt.CancelInFlight()
		time.Sleep(2 * time.Millisecond)
		t.frameLocked()

	case "set_ignore_cancel":
		t.toolMu.Lock()
		t.ignoreCancel = a.Ignore
		t.toolMu.Unlock()

	case "resolve_call":
		t.setOrigin("resolve_followup")
		pc := t.pickPending(a.Which, a.CallID)
		if pc != nil {
			wasCancelled := pc.cancelled.Load() || pc.ctx.Err() != nil
			out := openuiLiveMakeOutcome(a.Outcome, a.Val, a.Target, a.UpdatedAt)
			select {
			case pc.replyCh <- out:
			default:
			}
			select {
			case <-pc.doneCh:
			case <-time.After(200 * time.Millisecond):
			}
			waitDur := 25 * time.Millisecond
			if wasCancelled {
				waitDur = 6 * time.Millisecond
			}
			t.settleFrameLocked(revBefore, waitDur)
			t.syncPendingToLoadingLocked(50 * time.Millisecond)
			t.frameLocked()

			rec := pc.rec
			rec.Cancelled = wasCancelled || pc.cancelled.Load()
			rec.Resolved = true
			rec.Outcome = a.Outcome
			rep.ResolvedCall = &rec
		}

	case "hot_swap_snapshot":
		t.setOrigin("hot_swap_snapshot")
		if a.WithWidgetClick && t.tt != nil {
			_ = t.tt.Click("Panel")
			t.tt.Frame()
		}
		exported := t.rt.ExportRuntimeSnapshot()
		rawJSON, err := json.Marshal(exported)
		if err != nil {
			rep.OK = false
			rep.Error = err.Error()
			break
		}
		var decoded openui.RuntimeSnapshot
		if err := json.Unmarshal(rawJSON, &decoded); err != nil {
			rep.OK = false
			rep.Error = err.Error()
			break
		}
		order := a.Order
		if order == "" {
			order = "sync_before_import"
		}
		if order == "import_into_mounted" && t.tt != nil {
			doneCh := make(chan struct{})
			go func() {
				defer close(doneCh)
				t.rt.ImportRuntimeSnapshot(decoded)
			}()
			select {
			case <-doneCh:
				t.frameLocked()
			case <-time.After(400 * time.Millisecond):
				rep.Deadlocked = true
				rep.Error = "ImportRuntimeSnapshot deadlocked"
			}
			reExported := t.rt.ExportRuntimeSnapshot()
			rep.SnapshotPreserved, rep.SnapshotDiff = openuiLiveCompareSnaps(exported, reExported)
			break
		}

		t.unmountLocked()
		t.rt.CancelInFlight()
		t.drainPendingLocked()

		newRT := openui.NewRuntimeCtx(t.toolHandler)
		newRT.SetPolicy(t.curPolicy)
		newDoc := t.parseDoc(t.docKind)

		t.toolMu.Lock()
		t.autoMode = true
		t.toolMu.Unlock()
		if order == "import_before_sync" {
			b1 := t.callsLen()
			newRT.ImportRuntimeSnapshot(decoded)
			b2 := t.callsLen()
			newRT.SyncDocument(newDoc)
			b3 := t.callsLen()
			rep.CallsDuringImport = b2 - b1
			rep.CallsDuringSync = b3 - b2
		} else {
			b1 := t.callsLen()
			newRT.SyncDocument(newDoc)
			b2 := t.callsLen()
			newRT.ImportRuntimeSnapshot(decoded)
			b3 := t.callsLen()
			rep.CallsDuringSync = b2 - b1
			rep.CallsDuringImport = b3 - b2
		}
		t.toolMu.Lock()
		t.autoMode = false
		t.toolMu.Unlock()

		t.rt = newRT
		t.doc = newDoc
		if a.MountAfter {
			t.mountLocked()
			t.syncPendingToLoadingLocked(50 * time.Millisecond)
		}
		reExported := t.rt.ExportRuntimeSnapshot()
		rep.SnapshotPreserved, rep.SnapshotDiff = openuiLiveCompareSnaps(exported, reExported)

	default:
		return nil, fmt.Errorf("unknown openui_live op %q", a.Op)
	}

	rep.CallsAfter = t.callsLen()
	rep.StartedCalls = t.callsSince(callsBefore)
	rep.QueryRevAfter = t.rt.QueryRevision().Peek()
	rep.Snap = t.observeLocked()
	return rep, nil
}

func (t *openuiLiveTarget) Observe(_ context.Context) (any, error) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.observeLocked(), nil
}

func (t *openuiLiveTarget) Close() error {
	t.closedOnce.Do(func() {
		close(t.closingCh)
	})
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.unmountLocked()
	if t.rt != nil {
		t.rt.CancelInFlight()
	}
	return nil
}
