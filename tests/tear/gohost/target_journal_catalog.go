package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

func init() {
	registerTarget("journal_textappend", openTATarget)
	registerTarget("journal_coalescer", openCoalTarget)
	registerTarget("catalog_service", openCatTarget)
}

type taTarget struct {
	bug            string
	caps           journal.TextAppendCaps
	enc            *journal.TextAppendEncoder
	dec            *journal.TextAppendDecoder
	epoch          string
	itemText       map[string]string
	itemKind       map[string]journal.ItemKind
	itemRole       map[string]string
	itemTurn       map[string]string
	roundTripFails int
	lastError      string
}

type taAction struct {
	Op          string `json:"op"`
	Epoch       string `json:"epoch,omitempty"`
	ItemID      string `json:"itemId,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Delta       string `json:"delta,omitempty"`
	TurnID      string `json:"turnId,omitempty"`
	TurnRunning bool   `json:"turnRunning,omitempty"`
	Finish      bool   `json:"finish,omitempty"`
	Shortened   bool   `json:"shortened,omitempty"`
}

type taReply struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
	RoundTripOK bool   `json:"roundTripOk"`
}

type taSnap struct {
	Epoch          string `json:"epoch"`
	RoundTripFails int    `json:"roundTripFails"`
	LastError      string `json:"lastError,omitempty"`
}

func openTATarget(_ context.Context, req openRequest) (targetInstance, error) {
	caps := journal.TextAppendCaps{TextAppend: true, ToolOutputAppend: true}
	return &taTarget{
		bug:      req.Bug,
		caps:     caps,
		enc:      journal.NewTextAppendEncoder(caps),
		dec:      journal.NewTextAppendDecoder(caps),
		epoch:    "e1",
		itemText: make(map[string]string),
		itemKind: make(map[string]journal.ItemKind),
		itemRole: make(map[string]string),
		itemTurn: make(map[string]string),
	}, nil
}

func (t *taTarget) buildItem(id, kindStr, delta, turnID string, finish, shortened bool) journal.WireItem {
	kind := journal.ItemKindMessage
	role := "assistant"
	switch kindStr {
	case "reasoning":
		role = "reasoning"
	case "tool":
		kind = journal.ItemKindToolCall
		role = "tool"
	}
	if existing, ok := t.itemKind[id]; ok {
		kind = existing
		role = t.itemRole[id]
	} else {
		t.itemKind[id] = kind
		t.itemRole[id] = role
	}
	if turnID != "" {
		t.itemTurn[id] = turnID
	}
	if t.itemTurn[id] == "" {
		t.itemTurn[id] = "t1"
	}
	full := t.itemText[id] + delta
	t.itemText[id] = full
	lifecycle := "running"
	if finish {
		lifecycle = "completed"
	}
	item := journal.WireItem{
		ItemID:         id,
		Kind:           kind,
		Role:           role,
		TurnItemID:     t.itemTurn[id],
		LifecycleState: lifecycle,
		Shortened:      shortened,
	}
	if kind == journal.ItemKindToolCall {
		item.OutputHead = full
	} else {
		item.Text = full
	}
	return item
}

func (t *taTarget) encodeDecodeCheck(ev journal.WireEvent) taReply {
	encoded := t.enc.Encode(ev)
	if t.bug == "corrupt-from" && len(encoded.Items) > 0 && encoded.Items[0].TextAppend != nil {
		encoded.Items[0].TextAppend.From++
	}
	decoded, err := t.dec.Decode(encoded)
	if err != nil {
		t.roundTripFails++
		t.lastError = err.Error()
		return taReply{OK: false, Error: err.Error(), RoundTripOK: false}
	}
	if !reflect.DeepEqual(decoded, ev) {
		t.roundTripFails++
		t.lastError = fmt.Sprintf("mismatch: got=%+v want=%+v", decoded, ev)
		return taReply{OK: false, Error: t.lastError, RoundTripOK: false}
	}
	return taReply{OK: true, RoundTripOK: true}
}

func (t *taTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a taAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "snapshot", "reset":
		if a.Epoch != "" {
			t.epoch = a.Epoch
		}
		t.itemText = make(map[string]string)
		t.itemKind = make(map[string]journal.ItemKind)
		t.itemRole = make(map[string]string)
		t.itemTurn = make(map[string]string)
		it := t.buildItem(a.ItemID, a.Kind, a.Delta, a.TurnID, false, false)
		evType := journal.WireEventSnapshot
		if a.Op == "reset" {
			evType = journal.WireEventReset
		}
		return t.encodeDecodeCheck(journal.WireEvent{
			Type:        evType,
			Epoch:       t.epoch,
			Items:       []journal.WireItem{it},
			TurnRunning: a.TurnRunning,
		}), nil

	case "grow":
		if a.Epoch != "" {
			t.epoch = a.Epoch
		}
		it := t.buildItem(a.ItemID, a.Kind, a.Delta, a.TurnID, a.Finish, a.Shortened)
		return t.encodeDecodeCheck(journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       t.epoch,
			Items:       []journal.WireItem{it},
			TurnRunning: !a.Finish,
		}), nil

	case "end_turn":
		return t.encodeDecodeCheck(journal.WireEvent{
			Type:        journal.WireEventBatch,
			Epoch:       t.epoch,
			Items:       []journal.WireItem{{ItemID: a.TurnID, Kind: journal.ItemKindTurn, LifecycleState: "completed"}},
			TurnRunning: false,
		}), nil

	case "remove_and_grow":
		delete(t.itemText, a.ItemID)
		delete(t.itemKind, a.ItemID)
		it := t.buildItem(a.ItemID, a.Kind, a.Delta, a.TurnID, false, false)
		return t.encodeDecodeCheck(journal.WireEvent{
			Type:           journal.WireEventBatch,
			Epoch:          t.epoch,
			RemovedItemIDs: []string{a.ItemID},
			Items:          []journal.WireItem{it},
			TurnRunning:    true,
		}), nil

	default:
		return nil, fmt.Errorf("unknown journal_textappend op %q", a.Op)
	}
}

func (t *taTarget) Observe(_ context.Context) (any, error) {
	return taSnap{
		Epoch:          t.epoch,
		RoundTripFails: t.roundTripFails,
		LastError:      t.lastError,
	}, nil
}

func (t *taTarget) Close() error { return nil }

const (
	coalMaxRetained = 48
	coalMaxTotal    = 80
	coalMaxStreams  = 2
)

type coalEmitRecord struct {
	Key       string `json:"key"`
	Len       int    `json:"len"`
	UTF8Valid bool   `json:"utf8Valid"`
}

type coalTarget struct {
	bug         string
	c           *journal.DeltaCoalescer
	mu          sync.Mutex
	raceMu      sync.Mutex
	closed      atomic.Bool
	emitFail    atomic.Bool
	evictFail   atomic.Bool
	emitYield   atomic.Bool
	gateEmit    atomic.Bool
	emitEntered chan struct{}
	emitRelease chan struct{}
	timerSeq    int64
	activeTimer int64
	timerFn     func()
	emits       []coalEmitRecord
	lastEmitObs map[string]int
	emitAfterCl int
	obsRegress  int
}

type coalAction struct {
	Op    string `json:"op"`
	Key   string `json:"key,omitempty"`
	Delta string `json:"delta,omitempty"`
	Flag  bool   `json:"flag,omitempty"`
}

type coalReply struct {
	OK bool `json:"ok"`
}

type coalStreamSnap struct {
	Key           string `json:"key"`
	Len           int    `json:"len"`
	ObservedBytes int    `json:"observedBytes"`
	EmittedBytes  int    `json:"emittedBytes"`
	UTF8Valid     bool   `json:"utf8Valid"`
}

type coalSnap struct {
	Closed            bool             `json:"closed"`
	HasTimer          bool             `json:"hasTimer"`
	EmitFail          bool             `json:"emitFail"`
	EvictFail         bool             `json:"evictFail"`
	EmitYield         bool             `json:"emitYield"`
	Streams           []coalStreamSnap `json:"streams"`
	TotalRetained     int              `json:"totalRetained"`
	LastEmits         []coalEmitRecord `json:"lastEmits"`
	EmittedAfterClose int              `json:"emittedAfterClose"`
	ObsRegressions    int              `json:"obsRegressions"`
	MaxRetainedCap    int              `json:"maxRetainedCap"`
	MaxTotalCap       int              `json:"maxTotalCap"`
	MaxStreamsCap     int              `json:"maxStreamsCap"`
}

func openCoalTarget(_ context.Context, req openRequest) (targetInstance, error) {
	t := &coalTarget{
		bug:         req.Bug,
		lastEmitObs: make(map[string]int),
	}
	t.c = journal.NewDeltaCoalescer(journal.DeltaCoalescerOptions{
		Window:             60 * time.Millisecond,
		MaxRetainedBytes:   coalMaxRetained,
		MaxTotalBytes:      coalMaxTotal,
		MaxStreams:         coalMaxStreams,
		ProtectedPredicate: func(key string) bool { return key == "p0" },
		Schedule: func(_ time.Duration, fn func()) func() {
			t.mu.Lock()
			t.timerSeq++
			id := t.timerSeq
			t.activeTimer = id
			t.timerFn = fn
			t.mu.Unlock()
			return func() {
				t.mu.Lock()
				if t.activeTimer == id {
					t.activeTimer = 0
					t.timerFn = nil
				}
				t.mu.Unlock()
			}
		},
		Emit:    func(key string, snap journal.DeltaSnapshot) bool { return t.recordEmit("emit", key, snap) },
		OnEvict: func(key string, snap journal.DeltaSnapshot) bool { return t.recordEmit("evict", key, snap) },
	})
	return t, nil
}

func (t *coalTarget) recordEmit(source, key string, snap journal.DeltaSnapshot) bool {
	if t.gateEmit.CompareAndSwap(true, false) {
		close(t.emitEntered)
		<-t.emitRelease
	} else if t.emitYield.Load() {
		runtime.Gosched()
	}
	if source == "emit" && t.emitFail.Load() {
		return false
	}
	if source == "evict" && t.evictFail.Load() {
		return false
	}
	afterClose := t.closed.Load()
	rec := coalEmitRecord{Key: key, Len: len(snap.Text), UTF8Valid: utf8.ValidString(snap.Text)}
	t.mu.Lock()
	if afterClose {
		t.emitAfterCl++
	}
	if prev, ok := t.lastEmitObs[key]; ok && snap.ObservedBytes < prev {
		t.obsRegress++
	}
	t.lastEmitObs[key] = snap.ObservedBytes
	t.emits = append(t.emits, rec)
	if source == "evict" {
		delete(t.lastEmitObs, key)
	}
	t.mu.Unlock()
	return true
}

func (t *coalTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a coalAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "append":
		if _, existed := t.c.Snapshot(a.Key); !existed {
			t.mu.Lock()
			delete(t.lastEmitObs, a.Key)
			t.mu.Unlock()
		}
		return coalReply{OK: t.c.Append(a.Key, a.Delta)}, nil

	case "flush":
		if t.bug == "skip-flush" {
			return coalReply{OK: true}, nil
		}
		return coalReply{OK: t.c.Flush(a.Key)}, nil

	case "flush_all":
		if t.bug == "skip-flush" {
			return coalReply{OK: true}, nil
		}
		return coalReply{OK: t.c.FlushAll()}, nil

	case "fire_timer":
		t.mu.Lock()
		fn := t.timerFn
		t.activeTimer = 0
		t.timerFn = nil
		t.mu.Unlock()
		if fn != nil {
			fn()
		}
		return coalReply{OK: true}, nil

	case "forget":
		t.c.Forget(a.Key)
		t.mu.Lock()
		delete(t.lastEmitObs, a.Key)
		t.mu.Unlock()
		return coalReply{OK: true}, nil

	case "close":
		t.c.Close()
		t.closed.Store(true)
		return coalReply{OK: true}, nil

	case "set_emit_fail":
		t.emitFail.Store(a.Flag)
		return coalReply{OK: true}, nil

	case "set_evict_fail":
		t.evictFail.Store(a.Flag)
		return coalReply{OK: true}, nil

	case "set_emit_yield":
		t.emitYield.Store(a.Flag)
		return coalReply{OK: true}, nil

	case "race_flush_close":
		t.raceMu.Lock()
		defer t.raceMu.Unlock()
		t.emitEntered = make(chan struct{})
		t.emitRelease = make(chan struct{})
		t.gateEmit.Store(true)
		flushDone := make(chan bool, 1)
		go func() { flushDone <- t.c.Flush(a.Key) }()
		select {
		case <-t.emitEntered:
			closeDone := make(chan struct{})
			go func() {
				t.c.Close()
				t.closed.Store(true)
				close(closeDone)
			}()
			select {
			case <-closeDone:
				close(t.emitRelease)
			case <-time.After(120 * time.Millisecond):
				close(t.emitRelease)
				<-closeDone
			}
		case <-time.After(120 * time.Millisecond):
			t.gateEmit.Store(false)
			close(t.emitRelease)
		}
		return coalReply{OK: <-flushDone}, nil

	case "race_double_evict_same_key":
		t.raceMu.Lock()
		defer t.raceMu.Unlock()
		if _, existed := t.c.Snapshot(a.Key); !existed {
			t.mu.Lock()
			delete(t.lastEmitObs, a.Key)
			t.mu.Unlock()
		}
		t.emitEntered = make(chan struct{})
		t.emitRelease = make(chan struct{})
		t.gateEmit.Store(true)
		done1 := make(chan bool, 1)
		go func() { done1 <- t.c.Append(a.Key, a.Delta) }()
		select {
		case <-t.emitEntered:
			done2 := make(chan bool, 1)
			go func() { done2 <- t.c.Append(a.Key, a.Delta) }()
			time.Sleep(15 * time.Millisecond)
			close(t.emitRelease)
			ok1 := <-done1
			ok2 := <-done2
			return coalReply{OK: ok1 && ok2}, nil
		case <-time.After(120 * time.Millisecond):
			t.gateEmit.Store(false)
			close(t.emitRelease)
			return coalReply{OK: <-done1}, nil
		}

	default:
		return nil, fmt.Errorf("unknown journal_coalescer op %q", a.Op)
	}
}

func (t *coalTarget) Observe(_ context.Context) (any, error) {
	keys := []string{"k1", "k2", "k3", "p0"}
	sort.Strings(keys)
	t.mu.Lock()
	hasTimer := t.activeTimer != 0
	lastStart := max(len(t.emits)-12, 0)
	lastEmits := append([]coalEmitRecord{}, t.emits[lastStart:]...)
	lastObs := make(map[string]int, len(t.lastEmitObs))
	for k, v := range t.lastEmitObs {
		lastObs[k] = v
	}
	afterClose := t.emitAfterCl
	regress := t.obsRegress
	t.mu.Unlock()

	streams := make([]coalStreamSnap, 0, len(keys))
	totalRet := 0
	for _, k := range keys {
		snap, ok := t.c.Snapshot(k)
		if !ok {
			continue
		}
		totalRet += len(snap.Text)
		streams = append(streams, coalStreamSnap{
			Key:           k,
			Len:           len(snap.Text),
			ObservedBytes: snap.ObservedBytes,
			EmittedBytes:  lastObs[k],
			UTF8Valid:     utf8.ValidString(snap.Text),
		})
	}
	return coalSnap{
		Closed:            t.closed.Load(),
		HasTimer:          hasTimer,
		EmitFail:          t.emitFail.Load(),
		EvictFail:         t.evictFail.Load(),
		EmitYield:         t.emitYield.Load(),
		Streams:           streams,
		TotalRetained:     totalRet,
		LastEmits:         lastEmits,
		EmittedAfterClose: afterClose,
		ObsRegressions:    regress,
		MaxRetainedCap:    coalMaxRetained,
		MaxTotalCap:       coalMaxTotal,
		MaxStreamsCap:     coalMaxStreams,
	}, nil
}

func (t *coalTarget) Close() error {
	if t.c != nil {
		t.c.Close()
		t.closed.Store(true)
	}
	return nil
}

const catMaxPersisted = 3

type catTarget struct {
	bug    string
	dir    string
	ownDir bool
	db     *sql.DB
	clock  *fakeClock
	mu     sync.Mutex
	svc    *catalog.Service
}

type catAction struct {
	Op         string `json:"op"`
	ScopeKey   string `json:"scopeKey,omitempty"`
	AgentKind  string `json:"agentKind,omitempty"`
	Stamp      string `json:"stamp,omitempty"`
	Outcome    string `json:"outcome,omitempty"`
	AdvanceSec int    `json:"advanceSec,omitempty"`
	EmptyLive  bool   `json:"emptyLive,omitempty"`
}

type catReply struct {
	OK                bool     `json:"ok"`
	Error             string   `json:"error,omitempty"`
	Status            string   `json:"status,omitempty"`
	InputStamp        string   `json:"inputStamp,omitempty"`
	ModelIDs          []string `json:"modelIds,omitempty"`
	OfflineFallback   bool     `json:"offlineFallback,omitempty"`
	UnavailableReason string   `json:"unavailableReason,omitempty"`
	Probed            bool     `json:"probed,omitempty"`
	FollowerErr       string   `json:"followerErr,omitempty"`
}

type catRowSnap struct {
	ScopeKey        string   `json:"scopeKey"`
	InputStamp      string   `json:"inputStamp"`
	Status          string   `json:"status"`
	ModelIDs        []string `json:"modelIds"`
	OfflineFallback bool     `json:"offlineFallback"`
}

type catSnap struct {
	SQLiteCount  int          `json:"sqliteCount"`
	MaxPersisted int          `json:"maxPersisted"`
	Rows         []catRowSnap `json:"rows"`
}

func openCatTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	db, err := openMigratedSQLite(dir)
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	clk := newFakeClock()
	svc, err := newCatalogSvc(db, clk)
	if err != nil {
		_ = db.Close()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	return &catTarget{bug: req.Bug, dir: dir, ownDir: ownDir, db: db, clock: clk, svc: svc}, nil
}

func newCatalogSvc(db *sql.DB, clk *fakeClock) (*catalog.Service, error) {
	return catalog.NewService(catalog.ServiceOptions{
		DB:             db,
		Now:            clk.Now,
		PersistenceTTL: catalog.DefaultPersistenceTTL,
		MaxPersisted:   catMaxPersisted,
		Admission: catalog.NewAdmission(catalog.AdmissionOptions{
			AccountSlots: 2,
			GlobalSlots:  2,
			YieldAfter:   50 * time.Millisecond,
		}),
	})
}

func (t *catTarget) getSvc() *catalog.Service {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.svc
}

func catModelIDs(models []catalog.ModelInfo) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.ID)
	}
	return out
}

func (t *catTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a catAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	svc := t.getSvc()
	scope := catalog.Scope{
		ScopeKey:   a.ScopeKey,
		AccountKey: "acc-" + a.ScopeKey,
		AgentKind:  a.AgentKind,
		InputStamp: a.Stamp,
	}

	switch a.Op {
	case "get_or_probe":
		probed := false
		probe := catalog.ProbeFunc(func(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
			probed = true
			switch a.Outcome {
			case "ok_rich":
				return catalog.ProbeResult{
					DefaultModel: "m1",
					Models: []catalog.ModelInfo{
						{ID: "m1", Efforts: []string{"low", "high"}, SupportsFast: true},
						{ID: "m2", Efforts: []string{"medium"}},
						{ID: "m3"},
					},
				}, nil
			case "ok_short":
				return catalog.ProbeResult{Models: []catalog.ModelInfo{{ID: "m1"}}}, nil
			case "ok_new":
				return catalog.ProbeResult{DefaultModel: "new-m1", Models: []catalog.ModelInfo{{ID: "new-m1"}}}, nil
			case "offline_fallback":
				return catalog.ProbeResult{Models: []catalog.ModelInfo{{ID: "fallback-only"}}, OfflineFallback: true}, nil
			case "err_transient":
				return catalog.ProbeResult{}, errors.New("network timeout")
			case "err_unavail":
				return catalog.ProbeResult{UnavailableReason: "signedOut"}, catalog.ErrProbeUnavailable
			case "unavail_nil_err":
				return catalog.ProbeResult{UnavailableReason: "signedOut"}, nil
			default:
				return catalog.ProbeResult{Models: []catalog.ModelInfo{{ID: "m1"}}}, nil
			}
		})
		if t.bug == "force-empty-stamp" {
			scope.InputStamp = ""
		}
		entry, err := svc.GetOrProbe(ctx, scope, probe)
		if err != nil {
			return catReply{OK: false, Error: err.Error(), Probed: probed}, nil
		}
		return catReply{
			OK:                true,
			Status:            string(entry.Status),
			InputStamp:        entry.InputStamp,
			ModelIDs:          catModelIDs(entry.Models),
			OfflineFallback:   entry.OfflineFallback,
			UnavailableReason: entry.UnavailableReason,
			Probed:            probed,
		}, nil

	case "merge_live":
		var live []catalog.ModelInfo
		if !a.EmptyLive {
			live = []catalog.ModelInfo{{ID: "live-m"}}
		}
		entry, err := svc.MergeLiveModels(ctx, scope, live)
		if err != nil {
			return catReply{OK: false, Error: err.Error()}, nil
		}
		return catReply{
			OK:                true,
			Status:            string(entry.Status),
			InputStamp:        entry.InputStamp,
			ModelIDs:          catModelIDs(entry.Models),
			OfflineFallback:   entry.OfflineFallback,
			UnavailableReason: entry.UnavailableReason,
		}, nil

	case "advance_clock":
		t.clock.Advance(time.Duration(a.AdvanceSec) * time.Second)
		return catReply{OK: true}, nil

	case "reopen_service":
		nextSvc, err := newCatalogSvc(t.db, t.clock)
		if err != nil {
			return catReply{OK: false, Error: err.Error()}, nil
		}
		t.mu.Lock()
		t.svc = nextSvc
		t.mu.Unlock()
		return catReply{OK: true}, nil

	case "race_leader_cancel_before_persist":
		leaderCtx, leaderCancel := context.WithCancel(ctx)
		entered := make(chan struct{})
		release := make(chan struct{})
		leaderProbe := catalog.ProbeFunc(func(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
			close(entered)
			<-release
			leaderCancel()
			return catalog.ProbeResult{Models: []catalog.ModelInfo{{ID: "m1"}}}, nil
		})
		followerProbe := catalog.ProbeFunc(func(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
			return catalog.ProbeResult{Models: []catalog.ModelInfo{{ID: "m1"}}}, nil
		})
		leaderDone := make(chan error, 1)
		go func() {
			_, err := svc.GetOrProbe(leaderCtx, scope, leaderProbe)
			leaderDone <- err
		}()
		select {
		case <-entered:
			followerErrCh := make(chan error, 1)
			go func() {
				_, err := svc.GetOrProbe(ctx, scope, followerProbe)
				followerErrCh <- err
			}()
			time.Sleep(15 * time.Millisecond)
			close(release)
			<-leaderDone
			if ferr := <-followerErrCh; ferr != nil {
				return catReply{OK: false, FollowerErr: ferr.Error()}, nil
			}
			return catReply{OK: true}, nil
		case <-time.After(150 * time.Millisecond):
			leaderCancel()
			close(release)
			<-leaderDone
			return catReply{OK: true}, nil
		}

	case "race_merge_live_vs_unavail":
		entered := make(chan struct{})
		release := make(chan struct{})
		probe := catalog.ProbeFunc(func(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
			close(entered)
			<-release
			return catalog.ProbeResult{UnavailableReason: "signedOut"}, nil
		})
		type resT struct {
			e   catalog.Entry
			err error
		}
		resCh := make(chan resT, 1)
		go func() {
			e, err := svc.GetOrProbe(ctx, scope, probe)
			resCh <- resT{e, err}
		}()
		select {
		case <-entered:
			_, _ = svc.MergeLiveModels(ctx, scope, []catalog.ModelInfo{{ID: "live-race"}})
			close(release)
			r := <-resCh
			if r.err != nil {
				return catReply{OK: false, Error: r.err.Error(), Probed: true}, nil
			}
			return catReply{OK: true, Status: string(r.e.Status), ModelIDs: catModelIDs(r.e.Models), Probed: true}, nil
		case r := <-resCh:
			close(release)
			if r.err != nil {
				return catReply{OK: false, Error: r.err.Error(), Probed: false}, nil
			}
			return catReply{OK: true, Status: string(r.e.Status), Probed: false}, nil
		case <-time.After(150 * time.Millisecond):
			close(release)
			r := <-resCh
			if r.err != nil {
				return catReply{OK: false, Error: r.err.Error(), Probed: false}, nil
			}
			return catReply{OK: true, Status: string(r.e.Status), Probed: false}, nil
		}

	case "race_superseded_returns_stale":
		t.clock.Advance(35 * time.Second)
		f1Entered := make(chan struct{})
		f1Release := make(chan struct{})
		f2Entered := make(chan struct{})
		f2Release := make(chan struct{})
		sc1, sc2 := scope, scope
		sc1.InputStamp = "stA"
		sc2.InputStamp = "stB"
		p1 := catalog.ProbeFunc(func(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
			close(f1Entered)
			<-f1Release
			return catalog.ProbeResult{Models: []catalog.ModelInfo{{ID: "m-stA"}}}, nil
		})
		p2 := catalog.ProbeFunc(func(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
			close(f2Entered)
			<-f2Release
			return catalog.ProbeResult{Models: []catalog.ModelInfo{{ID: "m-stB"}}}, nil
		})
		type resT struct {
			e   catalog.Entry
			err error
		}
		r1Ch := make(chan resT, 1)
		go func() {
			e, err := svc.GetOrProbe(ctx, sc1, p1)
			r1Ch <- resT{e, err}
		}()
		select {
		case <-f1Entered:
			r2Ch := make(chan error, 1)
			go func() {
				_, err := svc.GetOrProbe(ctx, sc2, p2)
				r2Ch <- err
			}()
			select {
			case <-f2Entered:
				close(f1Release)
				r1 := <-r1Ch
				close(f2Release)
				<-r2Ch
				if r1.err != nil {
					return catReply{OK: false, Error: r1.err.Error()}, nil
				}
				return catReply{OK: true, Status: string(r1.e.Status)}, nil
			case <-time.After(150 * time.Millisecond):
				close(f1Release)
				close(f2Release)
				<-r1Ch
				<-r2Ch
				return catReply{OK: true, Status: "cached"}, nil
			}
		case <-time.After(150 * time.Millisecond):
			close(f1Release)
			close(f2Release)
			<-r1Ch
			return catReply{OK: true, Status: "cached"}, nil
		}

	case "check_input_stamp":
		tmp, err := os.CreateTemp(t.dir, "cfg-*.json")
		if err != nil {
			return catReply{OK: false, Error: err.Error()}, nil
		}
		cfgFile := tmp.Name()
		_ = tmp.Close()
		defer func() { _ = os.Remove(cfgFile) }()
		_ = os.WriteFile(cfgFile, []byte(`{"v":1}`), 0o600)
		s1, err1 := catalog.ComputeInputStamp(catalog.InputStampSpec{
			ConfigPaths: []string{cfgFile},
			Env:         []string{"OPENAI_API_KEY=k1", "UNRELATED=a"},
		})
		s2, err2 := catalog.ComputeInputStamp(catalog.InputStampSpec{
			ConfigPaths: []string{cfgFile},
			Env:         []string{"openai_api_key=k1", "UNRELATED=b"},
		})
		if err1 != nil || err2 != nil || s1 != s2 {
			return catReply{OK: false, Error: fmt.Sprintf("stamp drift: %s vs %s", s1, s2)}, nil
		}
		_ = os.WriteFile(cfgFile, []byte(`{"v":2,"changed":true}`), 0o600)
		s3, err3 := catalog.ComputeInputStamp(catalog.InputStampSpec{
			ConfigPaths: []string{cfgFile},
			Env:         []string{"OPENAI_API_KEY=k1"},
		})
		if err3 != nil || s3 == s1 {
			return catReply{OK: false, Error: "stamp did not change after config edit"}, nil
		}
		return catReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown catalog_service op %q", a.Op)
	}
}

func (t *catTarget) Observe(ctx context.Context) (any, error) {
	rows, err := t.db.QueryContext(ctx, `
		SELECT scope_key, input_stamp, models_json, status
		FROM chat_model_catalog ORDER BY scope_key ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]catRowSnap, 0, catMaxPersisted)
	for rows.Next() {
		var sk, stp, raw, status string
		if err := rows.Scan(&sk, &stp, &raw, &status); err != nil {
			return nil, err
		}
		var doc struct {
			Models          []catalog.ModelInfo `json:"models"`
			OfflineFallback bool                `json:"offline_fallback"`
		}
		_ = json.Unmarshal([]byte(raw), &doc)
		out = append(out, catRowSnap{
			ScopeKey:        sk,
			InputStamp:      stp,
			Status:          status,
			ModelIDs:        catModelIDs(doc.Models),
			OfflineFallback: doc.OfflineFallback,
		})
	}
	return catSnap{
		SQLiteCount:  len(out),
		MaxPersisted: catMaxPersisted,
		Rows:         out,
	}, nil
}

func (t *catTarget) Close() error {
	if t.db != nil {
		_ = t.db.Close()
		t.db = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
