package openui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	coreopenui "github.com/Rycen7822/NeoWarp/core/openui"
	"github.com/egoist/mygo/ui"
)

const (
	queryExecTimeout       = 5 * time.Second
	forcedQueryExecTimeout = 8 * time.Second
)

type formValidatorEntry struct {
	fn func() bool
}

type signalUpdate struct {
	sig *ui.Signal[any]
	val any
}

type querySlot struct {
	coreopenui.QuerySlot
	inFlight         bool
	inFlightSig      string
	inFlightUser     bool
	needsRefetch     bool
	needsRefetchUser bool
	done             []func(bool)
	refetchDone      []func(bool)
}

func querySlotPtr(s *querySlot) *coreopenui.QuerySlot { return &s.QuerySlot }

type Runtime struct {
	mu             sync.RWMutex
	headlessPostMu sync.Mutex
	doc            *Document
	signals        map[string]*ui.Signal[any]
	defaults       map[string]any
	userTouched    map[string]bool
	forms          coreopenui.FormStore
	formValidators map[string]map[string]*formValidatorEntry
	queries        map[string]*querySlot
	nextQueryEpoch uint64
	globalEpoch    uint64
	activeMount    uint64
	mounted        bool
	mountPostUI    func(fn, onDrop func())
	mutCancel      map[uint64]context.CancelFunc
	nextMutSeq     uint64
	mutResults     map[string]mutationResult
	widgetStates   map[string]any
	sourceText     string
	tools          ToolHandlerCtx
	policy         LivePolicy
	toolCalls      []ToolCallRecord
	rev            *ui.Signal[uint64]
	docRev         *ui.Signal[uint64]
	queryRev       *ui.Signal[uint64]
	livePaused     *ui.Signal[bool]
	evalSeq        atomic.Uint64
}

func NewRuntime(tools ToolHandler) *Runtime {
	return NewRuntimeCtx(coreopenui.WrapToolHandler(tools))
}

func NewRuntimeCtx(tools ToolHandlerCtx) *Runtime {
	return &Runtime{
		signals:        make(map[string]*ui.Signal[any]),
		defaults:       make(map[string]any),
		userTouched:    make(map[string]bool),
		forms:          coreopenui.NewFormStore(),
		formValidators: make(map[string]map[string]*formValidatorEntry),
		queries:        make(map[string]*querySlot),
		mutCancel:      make(map[uint64]context.CancelFunc),
		mutResults:     make(map[string]mutationResult),
		widgetStates:   make(map[string]any),
		tools:          tools,
		policy:         DefaultLivePolicy(),
		rev:            ui.NewSignal[uint64](1),
		docRev:         ui.NewSignal[uint64](1),
		queryRev:       ui.NewSignal[uint64](1),
		livePaused:     ui.NewSignal(false),
	}
}

func (rt *Runtime) isLivePaused() bool {
	return rt != nil && rt.livePaused != nil && rt.livePaused.Peek()
}

func (rt *Runtime) querySlotLocked(id string) *querySlot {
	if rt.queries == nil {
		rt.queries = make(map[string]*querySlot)
	}
	slot := rt.queries[id]
	if slot == nil {
		slot = &querySlot{}
		rt.queries[id] = slot
	}
	return slot
}

func (rt *Runtime) bumpQueryEpochLocked(slot *querySlot) uint64 {
	rt.nextQueryEpoch++
	slot.Epoch = rt.nextQueryEpoch
	return slot.Epoch
}

func (rt *Runtime) clearInFlightLocked(slot *querySlot) (context.CancelFunc, []func(bool)) {
	if slot == nil {
		return nil, nil
	}
	rt.bumpQueryEpochLocked(slot)
	cancel := slot.Cancel
	var cbs []func(bool)
	if len(slot.done) > 0 || len(slot.refetchDone) > 0 {
		cbs = make([]func(bool), 0, len(slot.done)+len(slot.refetchDone))
		cbs = append(cbs, slot.done...)
		cbs = append(cbs, slot.refetchDone...)
	}
	slot.Cancel = nil
	slot.inFlight = false
	slot.inFlightSig = ""
	slot.inFlightUser = false
	slot.needsRefetch = false
	slot.needsRefetchUser = false
	slot.done = nil
	slot.refetchDone = nil
	slot.Loading = false
	return cancel, cbs
}

func (rt *Runtime) SetToolHandler(fn ToolHandler) {
	rt.SetToolHandlerCtx(coreopenui.WrapToolHandler(fn))
}

func (rt *Runtime) ReadState(name string) (any, bool) {
	if rt == nil {
		return nil, false
	}
	rt.mu.RLock()
	sig, ok := rt.signals[name]
	rt.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return sig.Peek(), true
}

func (rt *Runtime) ReadQuery(name string) (any, bool) {
	if rt == nil {
		return nil, false
	}
	rt.mu.RLock()
	slot := rt.queries[name]
	if slot != nil && slot.Loaded {
		res := slot.Result
		rt.mu.RUnlock()
		return res, true
	}
	rt.mu.RUnlock()
	return nil, false
}

func (rt *Runtime) ReadMutation(name string) (string, any, any, bool) {
	if rt == nil {
		return "", nil, nil, false
	}
	rt.mu.RLock()
	res, ok := rt.mutResults[name]
	rt.mu.RUnlock()
	if !ok {
		return "", nil, nil, false
	}
	return res.Status, res.Data, res.ErrMsg, true
}

func (rt *Runtime) SetToolHandlerCtx(fn ToolHandlerCtx) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.tools = fn
	rt.mu.Unlock()
}

func (rt *Runtime) SetPolicy(p LivePolicy) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.policy = p.Normalize()
	rt.mu.Unlock()
}

func (rt *Runtime) Policy() LivePolicy {
	if rt == nil {
		return DefaultLivePolicy()
	}
	rt.mu.RLock()
	p := rt.policy
	rt.mu.RUnlock()
	return p.Normalize()
}

func (rt *Runtime) LivePaused() *ui.Signal[bool] {
	return rt.livePaused
}

func (rt *Runtime) SetLivePaused(paused bool) {
	if rt == nil || rt.livePaused == nil {
		return
	}
	rt.livePaused.Set(paused)
}

func (rt *Runtime) CancelInFlight() {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.globalEpoch++
	cancels := make([]context.CancelFunc, 0, len(rt.queries)+len(rt.mutCancel))
	var cancelledDone []func(bool)
	for _, slot := range rt.queries {
		cancel, cbs := rt.clearInFlightLocked(slot)
		if cancel != nil {
			cancels = append(cancels, cancel)
		}
		if len(cbs) > 0 {
			cancelledDone = append(cancelledDone, cbs...)
		}
	}
	for _, fn := range rt.mutCancel {
		if fn != nil {
			cancels = append(cancels, fn)
		}
	}
	clear(rt.mutCancel)
	rt.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	fireDoneCallbacks(cancelledDone, false)
}

func fireDoneCallbacks(cbs []func(bool), ok bool) {
	for _, cb := range cbs {
		if cb != nil {
			cb(ok)
		}
	}
}

func widgetKeyStatementID(key string) string {
	if idx := strings.LastIndexByte(key, '\x1f'); idx >= 0 {
		key = key[idx+1:]
	}
	if idx := strings.IndexByte(key, ':'); idx >= 0 {
		return key[:idx]
	}
	return ""
}

func (rt *Runtime) attachMount(postUI func(fn, onDrop func())) uint64 {
	if rt == nil {
		return 0
	}
	rt.mu.Lock()
	rt.activeMount++
	rt.mounted = true
	rt.mountPostUI = postUI
	id := rt.activeMount
	rt.mu.Unlock()
	return id
}

func (rt *Runtime) detachMount(mountID uint64) {
	if rt == nil || mountID == 0 {
		return
	}
	rt.mu.Lock()
	owned := rt.activeMount == mountID
	if owned {
		rt.mounted = false
		rt.mountPostUI = nil
	}
	rt.mu.Unlock()
	if owned {
		rt.CancelInFlight()
	}
}

func (rt *Runtime) mountAsyncState() (bool, func(func())) {
	if rt == nil {
		return false, nil
	}
	rt.mu.RLock()
	m := rt.mounted
	hasPost := rt.mountPostUI != nil
	rt.mu.RUnlock()
	if !m {
		return false, nil
	}
	if !hasPost {
		return true, nil
	}
	return true, func(fn func()) {
		rt.dispatchUI(nil, fn, nil)
	}
}

func (rt *Runtime) dispatchUI(fallbackPost func(func()), fn func(), onDrop func()) {
	if fn == nil {
		return
	}
	if rt == nil {
		if fallbackPost != nil {
			fallbackPost(fn)
		} else {
			fn()
		}
		return
	}
	rt.mu.RLock()
	mounted := rt.mounted
	livePost := rt.mountPostUI
	wasMounted := rt.activeMount > 0
	rt.mu.RUnlock()
	if mounted && livePost != nil {
		livePost(fn, onDrop)
		return
	}
	if !mounted && wasMounted {
		if onDrop != nil {
			onDrop()
		}
		return
	}
	if fallbackPost != nil {
		fallbackPost(fn)
		return
	}
	rt.headlessPostMu.Lock()
	fn()
	rt.headlessPostMu.Unlock()
}

func (rt *Runtime) dispatchAfterDispose(mountID uint64, fn func(), onDrop func()) {
	if rt == nil || fn == nil {
		return
	}
	rt.mu.RLock()
	mounted := rt.mounted
	liveMount := rt.activeMount
	livePost := rt.mountPostUI
	rt.mu.RUnlock()
	if mounted && liveMount != mountID && livePost != nil {
		livePost(fn, onDrop)
		return
	}
	if onDrop != nil {
		onDrop()
	}
}

func (rt *Runtime) SetSourceText(src string) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.sourceText = src
	rt.mu.Unlock()
}

func (rt *Runtime) SourceText() string {
	if rt == nil {
		return ""
	}
	rt.mu.RLock()
	s := rt.sourceText
	rt.mu.RUnlock()
	return s
}

func getOrCreateWidgetState[T any](rt *Runtime, key string, init func() T) T {
	if rt == nil || key == "" {
		return init()
	}
	rt.mu.Lock()
	if rt.widgetStates == nil {
		rt.widgetStates = make(map[string]any)
	}
	if existing, ok := rt.widgetStates[key]; ok {
		if typed, ok := existing.(T); ok {
			rt.mu.Unlock()
			return typed
		}
	}
	rt.mu.Unlock()
	val := init()
	rt.mu.Lock()
	if rt.widgetStates == nil {
		rt.widgetStates = make(map[string]any)
	}
	if existing, ok := rt.widgetStates[key]; ok {
		if typed, ok := existing.(T); ok {
			rt.mu.Unlock()
			return typed
		}
	}
	rt.widgetStates[key] = val
	rt.mu.Unlock()
	return val
}

func (rt *Runtime) hasMountedView() bool {
	if rt == nil {
		return false
	}
	rt.mu.RLock()
	m := rt.mounted
	rt.mu.RUnlock()
	return m
}

func (rt *Runtime) Revision() ui.Reader[uint64] {
	return rt.rev
}

func (rt *Runtime) DocRevision() ui.Reader[uint64] {
	return rt.docRev
}

func (rt *Runtime) QueryRevision() ui.Reader[uint64] {
	return rt.queryRev
}

func (rt *Runtime) CurrentDocument() *Document {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.doc
}

// Signal returns the per-key reactive *ui.Signal[any] for stateVar, creating it on demand.
func (rt *Runtime) Signal(stateVar string) *ui.Signal[any] {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	sig, ok := rt.signals[stateVar]
	if !ok {
		sig = ui.NewSignalFunc[any](nil, nil)
		rt.signals[stateVar] = sig
	}
	return sig
}

// GetState reads stateVar without creating a reactive subscription.
func (rt *Runtime) GetState(stateVar string) any {
	rt.mu.RLock()
	sig := rt.signals[stateVar]
	rt.mu.RUnlock()
	if sig == nil {
		return nil
	}
	return sig.Peek()
}

// SetState records a user/action write to stateVar and re-runs dependent queries.
func (rt *Runtime) SetState(stateVar string, val any) {
	sig := rt.Signal(stateVar)
	rt.mu.Lock()
	rt.userTouched[stateVar] = true
	rt.mu.Unlock()
	rt.evalSeq.Add(1)
	sig.Set(val)
	rt.bumpRevision()
	rt.runQueriesForInteraction()
}

// SyncState applies external $state updates on the UI thread, invalidating eval memo and re-running queries if changed.
func (rt *Runtime) SyncState(values map[string]any) bool {
	if rt == nil || len(values) == 0 {
		return false
	}
	var updates []signalUpdate
	changed := false

	rt.mu.Lock()
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if !strings.HasPrefix(k, "$") || len(k) < 2 {
			continue
		}
		val := coreopenui.CloneSnapshotValue(values[k])
		sig, exists := rt.signals[k]
		if !exists {
			rt.signals[k] = ui.NewSignalFunc[any](val, nil)
			changed = true
			continue
		}
		if !reflect.DeepEqual(sig.Peek(), val) {
			updates = append(updates, signalUpdate{sig: sig, val: val})
			changed = true
		}
	}
	mounted := rt.mounted
	wasMounted := rt.activeMount > 0
	hasQueries := rt.doc != nil && !rt.doc.Streaming && len(rt.doc.Queries) > 0
	rt.mu.Unlock()

	if !changed {
		return false
	}
	rt.evalSeq.Add(1)
	for _, u := range updates {
		rt.evalSeq.Add(1)
		u.sig.OwnedWrite().Set(u.val)
	}
	rt.rev.OwnedWrite().Set(rt.rev.Peek() + 1)
	if hasQueries {
		if mounted {
			_, postUI := rt.mountAsyncState()
			rt.runQueriesIfNeededAsync(postUI)
		} else if !wasMounted {
			rt.runQueriesIfNeeded()
		}
	}
	return true
}

func (rt *Runtime) runQueriesForInteraction() {
	if mounted, postUI := rt.mountAsyncState(); mounted {
		rt.runQueriesIfNeededAsync(postUI)
		return
	}
	rt.runQueriesIfNeeded()
}

// ResetState restores vars to their declared defaults and syncs or clears bound form/page fields.
func (rt *Runtime) ResetState(vars ...string) {
	for _, name := range vars {
		rt.mu.Lock()
		def := rt.defaults[name]
		rt.userTouched[name] = true
		rt.forms.ResetBoundVar(name, def)
		rt.mu.Unlock()
		rt.evalSeq.Add(1)
		rt.Signal(name).Set(def)
	}
	rt.bumpRevision()
	rt.runQueriesForInteraction()
}

func (rt *Runtime) StateSnapshot() map[string]any {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make(map[string]any, len(rt.signals))
	for k, sig := range rt.signals {
		out[k] = sig.Peek()
	}
	return out
}

func (rt *Runtime) ExistingFormFieldValue(formName, fieldName string) (any, bool) {
	if rt == nil {
		return nil, false
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.forms.ExistingValue(formName, fieldName)
}

func (rt *Runtime) SeedFormField(formName, fieldName string, val any, componentType, boundVar string) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.forms.Seed(formName, fieldName, val, componentType, boundVar)
	rt.mu.Unlock()
}

func (rt *Runtime) syncFormFieldQuiet(formName, fieldName string, val any, componentType string) {
	if rt == nil || strings.TrimSpace(fieldName) == "" {
		return
	}
	rt.mu.Lock()
	rt.forms.Set(formName, fieldName, val, componentType)
	rt.mu.Unlock()
}

func (rt *Runtime) registerFormValidator(formName, fieldName string, fn func() bool) func() {
	if rt == nil || strings.TrimSpace(fieldName) == "" || fn == nil {
		return func() {}
	}
	entry := &formValidatorEntry{fn: fn}
	rt.mu.Lock()
	if rt.formValidators[formName] == nil {
		rt.formValidators[formName] = make(map[string]*formValidatorEntry)
	}
	rt.formValidators[formName][fieldName] = entry
	rt.mu.Unlock()
	return func() {
		rt.mu.Lock()
		if m := rt.formValidators[formName]; m != nil && m[fieldName] == entry {
			delete(m, fieldName)
			if len(m) == 0 {
				delete(rt.formValidators, formName)
			}
		}
		rt.mu.Unlock()
	}
}

func (rt *Runtime) ValidateForm(formName string) bool {
	if rt == nil {
		return true
	}
	rt.mu.RLock()
	m := rt.formValidators[formName]
	fns := make([]func() bool, 0, len(m))
	for _, entry := range m {
		if entry != nil && entry.fn != nil {
			fns = append(fns, entry.fn)
		}
	}
	rt.mu.RUnlock()
	ok := true
	for _, fn := range fns {
		if !fn() {
			ok = false
		}
	}
	return ok
}

func (rt *Runtime) SetFormField(formName, fieldName string, val any, componentType string) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.forms.Set(formName, fieldName, val, componentType)
	rt.mu.Unlock()
	rt.bumpRevision()
}

func (rt *Runtime) FormStateSnapshot(formName string) map[string]any {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.forms.Snapshot(
		formName,
		func(k string) (any, bool) {
			if sig := rt.signals[k]; sig != nil {
				return sig.Peek(), true
			}
			return nil, false
		},
		func(fn func(string, any)) {
			for k, sig := range rt.signals {
				fn(k, sig.Peek())
			}
		},
	)
}

// RuntimeSnapshot captures JSON-serializable interactive state for an OpenUI Runtime.
type RuntimeSnapshot struct {
	State        map[string]any                       `json:"state,omitempty"`
	FormState    map[string]any                       `json:"form_state,omitempty"`
	NamedForms   map[string]map[string]FormFieldValue `json:"named_forms,omitempty"`
	WidgetStates map[string]any                       `json:"widget_states,omitempty"`
	LivePaused   bool                                 `json:"live_paused,omitempty"`
}

// ExportRuntimeSnapshot exports $state signals, form fields, widget states, and pause status.
func (rt *Runtime) ExportRuntimeSnapshot() RuntimeSnapshot {
	if rt == nil {
		return RuntimeSnapshot{}
	}
	formSnap := rt.FormStateSnapshot("")
	rt.mu.RLock()
	state := make(map[string]any, len(rt.signals))
	for k, sig := range rt.signals {
		if sig != nil {
			state[k] = coreopenui.CloneSnapshotValue(sig.Peek())
		}
	}
	namedForms := rt.forms.ExportNamedForms()
	var widgets map[string]any
	if len(rt.widgetStates) > 0 {
		widgets = make(map[string]any, len(rt.widgetStates))
		for k, raw := range rt.widgetStates {
			if encoded, ok := encodeWidgetState(raw); ok {
				widgets[k] = encoded
			}
		}
	}
	paused := rt.livePaused != nil && rt.livePaused.Peek()
	rt.mu.RUnlock()

	var cleanFormState map[string]any
	if len(formSnap) > 0 {
		cleanFormState = make(map[string]any, len(formSnap))
		for k, v := range formSnap {
			cleanFormState[k] = coreopenui.CloneSnapshotValue(v)
		}
	}
	if len(state) == 0 {
		state = nil
	}
	if len(widgets) == 0 {
		widgets = nil
	}
	return RuntimeSnapshot{
		State:        state,
		FormState:    cleanFormState,
		NamedForms:   namedForms,
		WidgetStates: widgets,
		LivePaused:   paused,
	}
}

// ImportRuntimeSnapshot restores $state signals (marking them user-touched), form fields, widget states, and pause status.
func (rt *Runtime) ImportRuntimeSnapshot(snap RuntimeSnapshot) {
	if rt == nil {
		return
	}
	var updates []signalUpdate
	stateChanged := false

	rt.mu.Lock()
	for k, v := range snap.State {
		cloned := coreopenui.CloneSnapshotValue(v)
		rt.userTouched[k] = true
		sig, exists := rt.signals[k]
		if !exists {
			rt.signals[k] = ui.NewSignalFunc[any](cloned, nil)
			stateChanged = true
			continue
		}
		if !reflect.DeepEqual(sig.Peek(), cloned) {
			updates = append(updates, signalUpdate{sig: sig, val: cloned})
			stateChanged = true
		}
	}

	rt.forms.ImportSnapshot(snap.NamedForms, snap.FormState)

	var widgetUpdates []func()
	mounted := rt.mounted
	if len(snap.WidgetStates) > 0 {
		if rt.widgetStates == nil {
			rt.widgetStates = make(map[string]any, len(snap.WidgetStates))
		}
		for k, raw := range snap.WidgetStates {
			widgetUpdates = append(widgetUpdates, applyWidgetStateSnapshotLocked(rt, k, raw, mounted)...)
		}
	}

	hasQueries := rt.doc != nil && !rt.doc.Streaming && len(rt.doc.Queries) > 0
	rt.mu.Unlock()

	for _, u := range updates {
		rt.evalSeq.Add(1)
		writeSignal(u.sig, u.val, mounted)
	}
	for _, fn := range widgetUpdates {
		fn()
	}
	if rt.livePaused != nil && rt.livePaused.Peek() != snap.LivePaused {
		writeSignal(rt.livePaused, snap.LivePaused, mounted)
	}
	rt.evalSeq.Add(1)
	writeSignal(rt.rev, rt.rev.Peek()+1, mounted)
	if stateChanged && hasQueries {
		rt.runQueriesForInteraction()
	}
}

func encodeWidgetState(raw any) (any, bool) {
	switch w := raw.(type) {
	case *ui.Signal[string]:
		if w == nil {
			return nil, false
		}
		return map[string]any{"kind": "string", "value": w.Peek()}, true
	case *ui.Signal[bool]:
		if w == nil {
			return nil, false
		}
		return map[string]any{"kind": "bool", "value": w.Peek()}, true
	case *ui.Signal[int]:
		if w == nil {
			return nil, false
		}
		return map[string]any{"kind": "int", "value": w.Peek()}, true
	case *tableWidgetState:
		if w == nil {
			return nil, false
		}
		sortSt := peekSig(w.sortSig)
		return map[string]any{
			"kind":       "table",
			"search":     peekSig(w.searchSig),
			"sort_col":   sortSt.col,
			"sort_dir":   sortSt.dir,
			"page":       peekSig(w.pageSig),
			"chart_mode": peekSig(w.chartModeSig),
		}, true
	case *editableTableWidgetState:
		if w == nil {
			return nil, false
		}
		draft := make([]any, 0, len(w.draft))
		for _, row := range w.draft {
			cp := make(map[string]any, len(row))
			for k, v := range row {
				cp[k] = v
			}
			draft = append(draft, cp)
		}
		return map[string]any{
			"kind":          "editable_table",
			"dirty":         w.dirty,
			"draft":         draft,
			"last_seed_sig": w.lastSeedSig,
		}, true
	case *timerWidgetState:
		if w == nil {
			return nil, false
		}
		return map[string]any{
			"kind":    "timer",
			"sec":     peekSig(w.secSig),
			"running": peekSig(w.runningSig),
		}, true
	case *flashcardWidgetState:
		if w == nil {
			return nil, false
		}
		return map[string]any{
			"kind":      "flashcard",
			"flipped":   peekSig(w.flipped),
			"show_hint": peekSig(w.showHint),
		}, true
	case map[string]float64:
		cp := make(map[string]any, len(w))
		for k, v := range w {
			cp[k] = v
		}
		return map[string]any{"kind": "float_map", "value": cp}, true
	case string, bool, int, int64, float64, map[string]any, []any:
		return coreopenui.CloneSnapshotValue(w), true
	default:
		return nil, false
	}
}

func peekSig[T any](sig *ui.Signal[T]) T {
	if sig == nil {
		var zero T
		return zero
	}
	return sig.Peek()
}

func writeSignal[T any](sig *ui.Signal[T], val T, mounted bool) {
	if mounted {
		sig.Set(val)
	} else {
		sig.OwnedWrite().Set(val)
	}
}

func setSigDeferred[T any](sig *ui.Signal[T], val T, mounted bool) func() {
	return func() { writeSignal(sig, val, mounted) }
}

func applyWidgetStateSnapshotLocked(rt *Runtime, key string, raw any, mounted bool) []func() {
	m, ok := raw.(map[string]any)
	if !ok {
		rt.widgetStates[key] = coreopenui.CloneSnapshotValue(raw)
		return nil
	}
	var deferred []func()
	kind, _ := m["kind"].(string)
	switch kind {
	case "string":
		val, _ := m["value"].(string)
		if existing, ok := rt.widgetStates[key].(*ui.Signal[string]); ok && existing != nil {
			deferred = append(deferred, setSigDeferred(existing, val, mounted))
		} else {
			rt.widgetStates[key] = ui.NewSignal(val)
		}
	case "bool":
		val, _ := m["value"].(bool)
		if existing, ok := rt.widgetStates[key].(*ui.Signal[bool]); ok && existing != nil {
			deferred = append(deferred, setSigDeferred(existing, val, mounted))
		} else {
			rt.widgetStates[key] = ui.NewSignal(val)
		}
	case "int":
		val := snapshotInt(m["value"])
		if existing, ok := rt.widgetStates[key].(*ui.Signal[int]); ok && existing != nil {
			deferred = append(deferred, setSigDeferred(existing, val, mounted))
		} else {
			rt.widgetStates[key] = ui.NewSignal(val)
		}
	case "table":
		search, _ := m["search"].(string)
		sortSt := tableSortState{
			col: snapshotInt(m["sort_col"]),
			dir: snapshotInt(m["sort_dir"]),
		}
		page := snapshotInt(m["page"])
		chartMode, _ := m["chart_mode"].(bool)
		if existing, ok := rt.widgetStates[key].(*tableWidgetState); ok && existing != nil {
			if existing.searchSig != nil {
				deferred = append(deferred, setSigDeferred(existing.searchSig, search, mounted))
			}
			if existing.sortSig != nil {
				deferred = append(deferred, setSigDeferred(existing.sortSig, sortSt, mounted))
			}
			if existing.pageSig != nil {
				deferred = append(deferred, setSigDeferred(existing.pageSig, page, mounted))
			}
			if existing.chartModeSig != nil {
				deferred = append(deferred, setSigDeferred(existing.chartModeSig, chartMode, mounted))
			}
		} else {
			rt.widgetStates[key] = &tableWidgetState{
				searchSig:    ui.NewSignal(search),
				sortSig:      ui.NewSignal(sortSt),
				pageSig:      ui.NewSignal(page),
				chartModeSig: ui.NewSignal(chartMode),
			}
		}
	case "editable_table":
		dirty, _ := m["dirty"].(bool)
		lastSeed, _ := m["last_seed_sig"].(string)
		var draft []map[string]string
		if rawRows, ok := m["draft"].([]any); ok {
			draft = make([]map[string]string, 0, len(rawRows))
			for _, item := range rawRows {
				if rowMap, ok := item.(map[string]any); ok {
					row := make(map[string]string, len(rowMap))
					for rk, rv := range rowMap {
						if s, ok := rv.(string); ok {
							row[rk] = s
						}
					}
					draft = append(draft, row)
				}
			}
		}
		if existing, ok := rt.widgetStates[key].(*editableTableWidgetState); ok && existing != nil {
			existing.dirty = dirty
			existing.draft = draft
			existing.lastSeedSig = lastSeed
		} else {
			rt.widgetStates[key] = &editableTableWidgetState{
				dirty:       dirty,
				draft:       draft,
				lastSeedSig: lastSeed,
				resetRev:    ui.NewSignal[uint64](0),
			}
		}
	case "timer":
		sec := snapshotInt(m["sec"])
		running, _ := m["running"].(bool)
		if existing, ok := rt.widgetStates[key].(*timerWidgetState); ok && existing != nil {
			if existing.secSig != nil {
				deferred = append(deferred, setSigDeferred(existing.secSig, sec, mounted))
			}
			if existing.runningSig != nil {
				deferred = append(deferred, setSigDeferred(existing.runningSig, running, mounted))
			}
		} else {
			rt.widgetStates[key] = &timerWidgetState{
				secSig:     ui.NewSignal(sec),
				runningSig: ui.NewSignal(running),
			}
		}
	case "flashcard":
		flipped, _ := m["flipped"].(bool)
		showHint, _ := m["show_hint"].(bool)
		if existing, ok := rt.widgetStates[key].(*flashcardWidgetState); ok && existing != nil {
			if existing.flipped != nil {
				deferred = append(deferred, setSigDeferred(existing.flipped, flipped, mounted))
			}
			if existing.showHint != nil {
				deferred = append(deferred, setSigDeferred(existing.showHint, showHint, mounted))
			}
		} else {
			rt.widgetStates[key] = &flashcardWidgetState{
				flipped:  ui.NewSignal(flipped),
				showHint: ui.NewSignal(showHint),
			}
		}
	case "float_map":
		out := make(map[string]float64)
		if fm, ok := m["value"].(map[string]any); ok {
			for fk, fv := range fm {
				switch n := fv.(type) {
				case float64:
					out[fk] = n
				case int:
					out[fk] = float64(n)
				}
			}
		}
		rt.widgetStates[key] = out
	default:
		rt.widgetStates[key] = coreopenui.CloneSnapshotValue(raw)
	}
	return deferred
}

func snapshotInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}

// ToolCalls returns recorded host tool calls, deduplicating consecutive identical calls per OpenUI 1.0.
func (rt *Runtime) ToolCalls() []ToolCallRecord {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if len(rt.toolCalls) == 0 {
		return []ToolCallRecord{}
	}
	return slices.Clone(rt.toolCalls)
}

func (rt *Runtime) applyDocumentDefaults(doc *Document, skipIfSame bool) ([]signalUpdate, bool) {
	var updates []signalUpdate
	var staleCancels []context.CancelFunc
	var staleDone []func(bool)
	rt.mu.Lock()
	if skipIfSame && rt.doc == doc {
		rt.mu.Unlock()
		return nil, false
	}
	rt.doc = doc
	if !doc.Streaming {
		for id, slot := range rt.queries {
			qd := doc.Queries[id]
			if qd == nil || (slot.DefSig != "" && slot.DefSig != coreopenui.QueryDefSignature(qd)) {
				cancel, cbs := rt.clearInFlightLocked(slot)
				if cancel != nil {
					staleCancels = append(staleCancels, cancel)
				}
				if len(cbs) > 0 {
					staleDone = append(staleDone, cbs...)
				}
				delete(rt.queries, id)
			}
		}
		for k := range rt.widgetStates {
			if stmtID := widgetKeyStatementID(k); stmtID != "" && doc.Statements[stmtID] == nil {
				delete(rt.widgetStates, k)
			}
		}
	}
	var ctxState map[string]any
	if strings.TrimSpace(doc.ContextJSON) != "" {
		ctxState = coreopenui.ExtractContextStateMap(doc.ContextJSON)
	}
	for k, def := range doc.StateDefaults {
		rt.defaults[k] = def
		if _, overridden := ctxState[k]; overridden {
			continue
		}
		sig, exists := rt.signals[k]
		if !exists {
			rt.signals[k] = ui.NewSignalFunc[any](def, nil)
			continue
		}
		if !rt.userTouched[k] && !reflect.DeepEqual(sig.Peek(), def) {
			updates = append(updates, signalUpdate{sig: sig, val: def})
		}
	}
	for k, val := range ctxState {
		if rt.userTouched[k] {
			continue
		}
		sig, exists := rt.signals[k]
		if !exists {
			rt.signals[k] = ui.NewSignalFunc[any](val, nil)
			continue
		}
		if !reflect.DeepEqual(sig.Peek(), val) {
			updates = append(updates, signalUpdate{sig: sig, val: val})
		}
	}
	rt.mu.Unlock()
	for _, fn := range staleCancels {
		fn()
	}
	fireDoneCallbacks(staleDone, false)
	return updates, true
}

func (rt *Runtime) bindDocumentQuiet(doc *Document) {
	if rt == nil || doc == nil {
		return
	}
	updates, ok := rt.applyDocumentDefaults(doc, true)
	if !ok {
		return
	}
	rt.evalSeq.Add(1)
	for _, u := range updates {
		u.sig.OwnedWrite().Set(u.val)
	}
}

// SyncDocument binds doc without overwriting user-edited $state and runs queries once streaming ends.
func (rt *Runtime) SyncDocument(doc *Document) {
	if rt == nil || doc == nil {
		return
	}
	updates, _ := rt.applyDocumentDefaults(doc, false)
	rt.evalSeq.Add(1)
	for _, u := range updates {
		u.sig.Set(u.val)
	}
	rt.evalSeq.Add(1)
	rt.docRev.Set(rt.docRev.Peek() + 1)
	rt.bumpRevision()
	if !doc.Streaming && !rt.hasMountedView() {
		rt.runQueriesIfNeeded()
	}
}

func (rt *Runtime) docMatchesLiveState(doc *Document) bool {
	if rt == nil || doc == nil || doc.Root == nil {
		return false
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if len(rt.userTouched) > 0 || len(rt.mutResults) > 0 {
		return false
	}
	for _, slot := range rt.queries {
		if slot.Loaded {
			return false
		}
	}
	if len(rt.signals) > len(doc.StateDefaults) {
		return false
	}
	for k, sig := range rt.signals {
		def, ok := doc.StateDefaults[k]
		if !ok {
			if sig.Peek() != nil {
				return false
			}
			continue
		}
		if !reflect.DeepEqual(sig.Peek(), def) {
			return false
		}
	}
	return true
}

func (rt *Runtime) evaluateDoc(doc *Document) *Document {
	res := coreopenui.EvaluateStatements(
		doc.Library,
		doc.Statements,
		doc.Order,
		doc.Incomplete,
		doc.Streaming,
		rt.evalState(),
	)
	res.ContextJSON = doc.ContextJSON
	return res
}

func (rt *Runtime) evaluateForRender() *Document {
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return nil
	}
	if rt.docMatchesLiveState(doc) {
		return doc
	}
	return rt.evaluateDoc(doc)
}

func (rt *Runtime) EvaluateCurrent() *Document {
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return nil
	}
	return rt.evaluateDoc(doc)
}

func (rt *Runtime) bumpRevision() {
	rt.evalSeq.Add(1)
	rt.rev.Set(rt.rev.Peek() + 1)
}

func (rt *Runtime) bumpQueryRevision() {
	rt.evalSeq.Add(1)
	rt.queryRev.Set(rt.queryRev.Peek() + 1)
	rt.bumpRevision()
}

func (rt *Runtime) recordToolCallLocked(tool string, args map[string]any) {
	rt.toolCalls = coreopenui.RecordToolCall(rt.toolCalls, tool, args)
}

func (rt *Runtime) recordToolCall(tool string, args map[string]any) {
	rt.mu.Lock()
	rt.recordToolCallLocked(tool, args)
	rt.mu.Unlock()
}

func (rt *Runtime) execQuery(doc *Document, tools ToolHandlerCtx, name string, qd *QueryDef, force, userForced bool) (executed, succeeded bool) {
	toolName, argsMap := coreopenui.EvalToolTarget(doc, rt.evalState(), name, qd.ToolExpr, qd.ArgsExpr)
	sig := toolName + ":" + fmt.Sprintf("%v", argsMap)
	defSig := coreopenui.QueryDefSignature(qd)
	rt.mu.Lock()
	slot := rt.querySlotLocked(name)
	if !force {
		if (slot.Loaded || slot.Failed) && slot.LastArg == sig {
			if !slot.inFlight || slot.inFlightSig == sig {
				rt.mu.Unlock()
				return false, false
			}
			staleCancel, staleDone := rt.clearInFlightLocked(slot)
			rt.mu.Unlock()
			if staleCancel != nil {
				staleCancel()
			}
			fireDoneCallbacks(staleDone, false)
			return false, false
		}
	}
	prevCancel, staleDone := rt.clearInFlightLocked(slot)
	epoch := slot.Epoch
	gEpoch := rt.globalEpoch
	slot.DefSig = defSig
	slot.Loading = true
	rt.recordToolCallLocked(toolName, argsMap)
	rt.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	fireDoneCallbacks(staleDone, false)
	execTimeout := queryExecTimeout
	if userForced {
		execTimeout = forcedQueryExecTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	if userForced {
		ctx = WithForcedRefresh(ctx)
	}
	res, err := tools(ctx, toolName, coreopenui.CloneToolArgs(argsMap))
	cancel()
	rt.mu.Lock()
	cur := rt.queries[name]
	if rt.globalEpoch != gEpoch || cur == nil || cur.Epoch != epoch {
		rt.mu.Unlock()
		return false, false
	}
	cur.Loading = false
	succeeded = cur.ApplyOutcome(name, toolName, sig, res, err)
	rt.mu.Unlock()
	return true, succeeded
}

func (rt *Runtime) isQueryInFlight(id string) bool {
	if rt == nil || id == "" {
		return false
	}
	rt.mu.RLock()
	slot := rt.queries[id]
	active := slot != nil && slot.inFlight
	rt.mu.RUnlock()
	return active
}

func (rt *Runtime) queryEpochOf(id string) uint64 {
	if rt == nil || id == "" {
		return 0
	}
	rt.mu.RLock()
	var ep uint64
	if slot := rt.queries[id]; slot != nil {
		ep = slot.Epoch
	}
	rt.mu.RUnlock()
	return ep
}

func (rt *Runtime) isQueryBlocked(id string) bool {
	if rt == nil || id == "" {
		return false
	}
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return false
	}
	qd := doc.Queries[id]
	if qd == nil {
		return false
	}
	return rt.queryBlockedByDep(id, coreopenui.CollectQueryDeps(doc, qd), nil)
}

func (rt *Runtime) hasToolHandler() bool {
	if rt == nil {
		return false
	}
	rt.mu.RLock()
	ok := rt.tools != nil
	rt.mu.RUnlock()
	return ok
}

func (rt *Runtime) isPollingQuery(doc *Document, id string, qd *QueryDef) bool {
	return coreopenui.IsPositiveRefresh(coreopenui.EvalQueryRefreshSeconds(doc, rt.evalState(), id, qd))
}

func (rt *Runtime) hasDynamicRefreshExpr() bool {
	if rt == nil {
		return false
	}
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return false
	}
	for _, qd := range doc.Queries {
		if qd != nil && qd.RefreshExpr != nil {
			if _, isLit := qd.RefreshExpr.(*LiteralExpr); !isLit {
				return true
			}
		}
	}
	return false
}

// EffectiveRefreshSeconds computes the policy-enforced refresh cadence for query id.
func (rt *Runtime) EffectiveRefreshSeconds(id string, policy LivePolicy) (int, bool) {
	if rt == nil || id == "" {
		return 0, false
	}
	p := policy.Normalize()
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return 0, false
	}
	pollingIDs, rawSecs := coreopenui.OrderedPollingQueryIDs(doc, rt.evalState())
	rawRefresh := rawSecs[id]
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.doc != doc || len(doc.Queries) == 0 {
		return 0, false
	}
	var slot *coreopenui.QuerySlot
	if existing := rt.queries[id]; existing != nil {
		slot = &existing.QuerySlot
	}
	return coreopenui.EffectiveQueryRefreshSeconds(id, rawRefresh, pollingIDs, p, slot, func() *coreopenui.QuerySlot {
		return &rt.querySlotLocked(id).QuerySlot
	})
}

// LiveSummary aggregates status, active cadence, error count, and last update for polling queries.
func (rt *Runtime) LiveSummary(policy LivePolicy) LiveQuerySummary {
	if rt == nil {
		return LiveQuerySummary{Status: "idle"}
	}
	p := policy.Normalize()
	paused := rt.isLivePaused()
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	pollingIDs, rawSecs := coreopenui.OrderedPollingQueryIDs(doc, rt.evalState())
	if len(pollingIDs) == 0 {
		return LiveQuerySummary{Status: "idle", Paused: paused}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if rt.doc != doc {
		return LiveQuerySummary{Status: "idle", Paused: paused}
	}
	return coreopenui.AggregateLiveSummary(pollingIDs, rawSecs, p, paused, rt.queries, querySlotPtr)
}

func (rt *Runtime) launchQueryAsync(
	doc *Document,
	tools ToolHandlerCtx,
	id string,
	qd *QueryDef,
	force bool,
	postUI func(func()),
) bool {
	return rt.launchQueryAsyncWithDone(doc, tools, id, qd, force, false, postUI)
}

func (rt *Runtime) launchQueryAsyncWithDone(
	doc *Document,
	tools ToolHandlerCtx,
	id string,
	qd *QueryDef,
	force bool,
	userForced bool,
	postUI func(func()),
	onDone ...func(bool),
) bool {
	toolName, argsMap := coreopenui.EvalToolTarget(doc, rt.evalState(), id, qd.ToolExpr, qd.ArgsExpr)
	sig := toolName + ":" + fmt.Sprintf("%v", argsMap)
	defSig := coreopenui.QueryDefSignature(qd)
	clonedArgs := coreopenui.CloneToolArgs(argsMap)

	var nonNilDone []func(bool)
	for _, cb := range onDone {
		if cb != nil {
			nonNilDone = append(nonNilDone, cb)
		}
	}

	var supersededCancel context.CancelFunc
	var supersededDone []func(bool)

	rt.mu.Lock()
	slot := rt.querySlotLocked(id)
	if !force {
		if (slot.Loaded || slot.Failed) && slot.LastArg == sig {
			cancelledStale := false
			if slot.inFlight && slot.inFlightSig != sig {
				cancelledStale = true
				supersededCancel, supersededDone = rt.clearInFlightLocked(slot)
			}
			rt.mu.Unlock()
			if supersededCancel != nil {
				supersededCancel()
			}
			fireDoneCallbacks(supersededDone, false)
			if cancelledStale {
				rt.bumpQueryRevision()
			}
			return false
		}
	}
	if slot.inFlight {
		if slot.inFlightSig != sig || (userForced && !slot.inFlightUser) {
			supersededCancel, supersededDone = rt.clearInFlightLocked(slot)
		} else {
			if force && (!slot.inFlightUser || userForced) {
				slot.needsRefetch = true
				if userForced {
					slot.needsRefetchUser = true
				}
				if len(nonNilDone) > 0 {
					slot.refetchDone = append(slot.refetchDone, nonNilDone...)
				}
			} else if len(nonNilDone) > 0 {
				slot.done = append(slot.done, nonNilDone...)
			}
			rt.mu.Unlock()
			return true
		}
	}
	slot.DefSig = defSig
	slot.inFlight = true
	slot.inFlightSig = sig
	slot.inFlightUser = userForced
	slot.Loading = true
	slot.needsRefetch = false
	slot.needsRefetchUser = false
	if len(nonNilDone) > 0 {
		slot.done = append(slot.done, nonNilDone...)
	}
	epoch := rt.bumpQueryEpochLocked(slot)
	gEpoch := rt.globalEpoch
	execTimeout := queryExecTimeout
	if userForced {
		execTimeout = forcedQueryExecTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	if userForced {
		ctx = WithForcedRefresh(ctx)
	}
	slot.Cancel = cancel
	rt.recordToolCallLocked(toolName, argsMap)
	rt.mu.Unlock()

	if supersededCancel != nil {
		supersededCancel()
	}
	fireDoneCallbacks(supersededDone, false)

	go func() {
		defer cancel()
		res, err := tools(ctx, toolName, clonedArgs)

		uiCommit := func() ([]func(bool), bool) {
			rt.mu.Lock()
			cur := rt.queries[id]
			if rt.globalEpoch != gEpoch || cur == nil || cur.Epoch != epoch {
				rt.mu.Unlock()
				return nil, false
			}
			cur.inFlight = false
			cur.inFlightSig = ""
			cur.inFlightUser = false
			cur.Loading = false
			cur.Cancel = nil
			doneCallbacks := cur.done
			cur.done = nil
			refetch := cur.needsRefetch
			cur.needsRefetch = false
			refetchUser := cur.needsRefetchUser
			cur.needsRefetchUser = false
			refetchDone := cur.refetchDone
			cur.refetchDone = nil
			if rt.doc == nil || rt.doc.Streaming || rt.doc.Queries[id] == nil {
				rt.mu.Unlock()
				return append(doneCallbacks, refetchDone...), false
			}
			succeeded := cur.ApplyOutcome(id, toolName, sig, res, err)
			rt.mu.Unlock()

			if succeeded {
				rt.triggerDependentsAsync(id, userForced, postUI)
			}
			if refetch {
				if !rt.refreshQueryAsyncWithDone(id, refetchUser, postUI, refetchDone...) {
					fireDoneCallbacks(refetchDone, false)
				}
			}
			rt.bumpQueryRevision()
			return doneCallbacks, true
		}
		dropCommit := func() {
			rt.mu.Lock()
			cur := rt.queries[id]
			if rt.globalEpoch != gEpoch || cur == nil || cur.Epoch != epoch {
				rt.mu.Unlock()
				return
			}
			cur.inFlight = false
			cur.inFlightSig = ""
			cur.inFlightUser = false
			cur.Loading = false
			cur.Cancel = nil
			doneCallbacks := append(cur.done, cur.refetchDone...)
			cur.done = nil
			cur.refetchDone = nil
			cur.needsRefetch = false
			cur.needsRefetchUser = false
			rt.mu.Unlock()
			fireDoneCallbacks(doneCallbacks, false)
		}
		rt.dispatchUI(postUI, func() {
			cbs, ok := uiCommit()
			fireDoneCallbacks(cbs, ok)
		}, dropCommit)
	}()
	return true
}

func (rt *Runtime) triggerDependentsAsync(parentID string, userForced bool, postUI func(func())) {
	if rt == nil || parentID == "" {
		return
	}
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil || len(doc.Queries) == 0 {
		return
	}
	order, depsByQuery := coreopenui.TopoOrderQueries(doc)
	for _, childID := range order {
		deps := depsByQuery[childID]
		if !slices.Contains(deps, parentID) {
			continue
		}
		if rt.queryBlockedByDep(childID, deps, nil) {
			continue
		}
		if qd := doc.Queries[childID]; qd != nil {
			rt.launchQueryAsyncWithDone(doc, tools, childID, qd, true, userForced, postUI)
		}
	}
}

// RefreshQueryAsync executes query id off the UI thread with singleflight and epoch protection.
func (rt *Runtime) RefreshQueryAsync(id string, postUI func(func())) {
	rt.refreshQueryAsyncWithDone(id, false, postUI)
}

func (rt *Runtime) refreshQueryAsyncWithDone(id string, userForced bool, postUI func(func()), onDone ...func(bool)) bool {
	if rt == nil || id == "" {
		return false
	}
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil {
		return false
	}
	qd, ok := doc.Queries[id]
	if !ok || qd == nil {
		return false
	}
	if rt.queryBlockedByDep(id, coreopenui.CollectQueryDeps(doc, qd), nil) {
		return false
	}
	return rt.launchQueryAsyncWithDone(doc, tools, id, qd, true, userForced, postUI, onDone...)
}

// RefreshAllNowAsync resets error backoff and refreshes polling queries off the UI thread.
func (rt *Runtime) RefreshAllNowAsync(postUI func(func())) {
	rt.refreshPollingNowAsync(postUI, true)
}

// RefreshActivePollingAsync refreshes active non-finished polling queries without setting the user-forced flag.
func (rt *Runtime) RefreshActivePollingAsync(postUI func(func())) {
	rt.refreshPollingNowAsync(postUI, false)
}

func (rt *Runtime) refreshPollingNowAsync(postUI func(func()), includeFinished bool) {
	if rt == nil {
		return
	}
	if !includeFinished && rt.isLivePaused() {
		return
	}
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	p := rt.policy.Normalize()
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil || len(doc.Queries) == 0 {
		return
	}
	pollingIDs, _ := coreopenui.OrderedPollingQueryIDs(doc, rt.evalState())
	if len(pollingIDs) == 0 {
		return
	}
	if len(pollingIDs) > p.MaxPollingQueries {
		pollingIDs = pollingIDs[:p.MaxPollingQueries]
	}
	targetSet := make(map[string]bool, len(pollingIDs))
	rt.mu.Lock()
	for _, id := range pollingIDs {
		slot := rt.queries[id]
		if !includeFinished && p.AutoPauseInactive && slot != nil && slot.Status == "finished" {
			continue
		}
		targetSet[id] = true
		if includeFinished && slot != nil {
			slot.ErrCount = 0
		}
	}
	rt.mu.Unlock()
	if len(targetSet) == 0 {
		return
	}

	order, depsByQuery := coreopenui.TopoOrderQueries(doc)
	for _, id := range order {
		if !targetSet[id] {
			continue
		}
		waitsForTarget := false
		for _, dep := range depsByQuery[id] {
			if targetSet[dep] {
				waitsForTarget = true
				break
			}
		}
		if waitsForTarget || rt.queryBlockedByDep(id, depsByQuery[id], nil) {
			continue
		}
		if qd := doc.Queries[id]; qd != nil {
			rt.launchQueryAsyncWithDone(doc, tools, id, qd, true, includeFinished, postUI)
		}
	}
}

func (rt *Runtime) runQueriesIfNeededAsync(postUI func(func())) {
	if rt == nil {
		return
	}
	paused := rt.isLivePaused()
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil || len(doc.Queries) == 0 {
		return
	}
	order, depsByQuery := coreopenui.TopoOrderQueries(doc)
	for _, id := range order {
		qd := doc.Queries[id]
		if qd == nil || (paused && rt.isPollingQuery(doc, id, qd)) || rt.queryBlockedByDep(id, depsByQuery[id], nil) {
			continue
		}
		rt.launchQueryAsync(doc, tools, id, qd, false, postUI)
	}
}

// QueryLoading returns a sorted snapshot of in-flight query IDs (safe concurrently).
func (rt *Runtime) QueryLoading() []string {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return coreopenui.CollectLoadingQueries(rt.queries, querySlotPtr)
}

func (rt *Runtime) QueryErrors() map[string]Diagnostic {
	if rt == nil {
		return map[string]Diagnostic{}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	byID, _ := coreopenui.CollectQueryDiagnostics(rt.queries, querySlotPtr)
	return byID
}

func (rt *Runtime) QueryErrorList() []Diagnostic {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	_, list := coreopenui.CollectQueryDiagnostics(rt.queries, querySlotPtr)
	return list
}

// RefreshScheduleSeconds returns positive per-query RefreshSeconds intervals for UI-timer scheduling.
func (rt *Runtime) RefreshScheduleSeconds() map[string]float64 {
	if rt == nil {
		return map[string]float64{}
	}
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	_, raw := coreopenui.OrderedPollingQueryIDs(doc, rt.evalState())
	if raw == nil {
		return map[string]float64{}
	}
	return raw
}

// RefreshQuery forces immediate re-execution of query id, returning true if it ran and succeeded.
func (rt *Runtime) RefreshQuery(id string) bool {
	if rt == nil || id == "" {
		return false
	}
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil {
		return false
	}
	qd, ok := doc.Queries[id]
	if !ok || qd == nil || rt.queryBlockedByDep(id, coreopenui.CollectQueryDeps(doc, qd), nil) {
		return false
	}
	ran, succeeded := rt.execQuery(doc, tools, id, qd, true, true)
	if ran {
		rt.bumpQueryRevision()
	}
	return succeeded
}

// RefreshDueQueries refreshes ids (or all queries with positive RefreshSeconds if empty) in topological order.
func (rt *Runtime) RefreshDueQueries(ids ...string) bool {
	if rt == nil {
		return false
	}
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil || len(doc.Queries) == 0 {
		return false
	}
	target := make(map[string]bool)
	if len(ids) == 0 {
		for id, qd := range doc.Queries {
			if rt.isPollingQuery(doc, id, qd) {
				target[id] = true
			}
		}
	} else {
		for _, id := range ids {
			if _, ok := doc.Queries[id]; ok {
				target[id] = true
			}
		}
	}
	if len(target) == 0 {
		return false
	}
	order, depsByQuery := coreopenui.TopoOrderQueries(doc)
	anyRan := false
	for _, id := range order {
		if !target[id] || rt.queryBlockedByDep(id, depsByQuery[id], nil) {
			continue
		}
		if qd := doc.Queries[id]; qd != nil {
			ran, _ := rt.execQuery(doc, tools, id, qd, true, false)
			if ran {
				anyRan = true
			}
		}
	}
	if anyRan {
		rt.bumpQueryRevision()
	}
	return anyRan
}

func (rt *Runtime) runQueriesIfNeeded() {
	paused := rt.isLivePaused()
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil || len(doc.Queries) == 0 {
		return
	}
	order, depsByQuery := coreopenui.TopoOrderQueries(doc)
	blocked := make(map[string]bool, len(doc.Queries))
	anyChanged := false
	for _, name := range order {
		qd := doc.Queries[name]
		if qd == nil || (paused && rt.isPollingQuery(doc, name, qd)) || rt.queryBlockedByDep(name, depsByQuery[name], blocked) {
			blocked[name] = true
			continue
		}
		ran, _ := rt.execQuery(doc, tools, name, qd, false, false)
		if ran {
			anyChanged = true
		}
		rt.mu.RLock()
		slot := rt.queries[name]
		ready := slot != nil && slot.Loaded && !slot.Failed
		rt.mu.RUnlock()
		if !ready {
			blocked[name] = true
		}
	}
	if anyChanged {
		rt.bumpQueryRevision()
	}
}

func (rt *Runtime) queryBlockedByDep(queryID string, deps []string, blocked map[string]bool) bool {
	for _, dep := range deps {
		if dep == queryID || blocked[dep] {
			return true
		}
		rt.mu.RLock()
		slot := rt.queries[dep]
		ok := slot != nil && slot.Loaded && !slot.Failed
		rt.mu.RUnlock()
		if !ok {
			return true
		}
	}
	return false
}

// DispatchAction runs plan sequentially (halting after failed @Run mutations) and emits ActionEvents.
func (rt *Runtime) DispatchAction(plan *ActionPlan, formName string, onEvent func(ActionEvent)) {
	if rt == nil || plan == nil {
		return
	}
	rt.dispatchActionSteps(plan.Actions, formName, onEvent)
}

func (rt *Runtime) dispatchActionSteps(steps []ActionStep, formName string, onEvent func(ActionEvent)) {
	for idx, step := range steps {
		if step.Action == "Run" {
			if len(step.Args) == 0 {
				continue
			}
			target, _ := step.Args[0].(string)
			if mounted, postUI := rt.mountAsyncState(); mounted {
				rest := steps[idx+1:]
				rt.runStatementTargetAsync(target, postUI, func(ok bool) {
					if ok && len(rest) > 0 {
						rt.dispatchActionSteps(rest, formName, onEvent)
					}
				})
				return
			}
			if !rt.runStatementTarget(target) {
				return
			}
			continue
		}
		coreopenui.DispatchActionStep(rt, step, formName, onEvent)
	}
}

func (rt *Runtime) runStatementTargetAsync(target string, postUI func(func()), done func(bool)) {
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	gEpoch := rt.globalEpoch
	rt.mu.RUnlock()
	if doc == nil || target == "" {
		if done != nil {
			done(true)
		}
		return
	}
	if qd, isQ := doc.Queries[target]; isQ {
		if tools == nil {
			if done != nil {
				done(true)
			}
			return
		}
		if !rt.launchQueryAsyncWithDone(doc, tools, target, qd, true, true, postUI, done) && done != nil {
			done(false)
		}
		return
	}
	md, isM := doc.Mutations[target]
	if !isM {
		if done != nil {
			done(true)
		}
		return
	}
	if tools == nil {
		rt.mu.Lock()
		rt.mutResults[target] = mutationResult{Status: "error", ErrMsg: "tool not found"}
		rt.mu.Unlock()
		rt.bumpQueryRevision()
		if done != nil {
			done(false)
		}
		return
	}
	toolName, argsMap := coreopenui.EvalToolTarget(doc, rt.evalState(), target, md.ToolExpr, md.ArgsExpr)
	clonedArgs := coreopenui.CloneToolArgs(argsMap)
	ctx, cancel := context.WithTimeout(context.Background(), queryExecTimeout)
	rt.mu.Lock()
	rt.nextMutSeq++
	seq := rt.nextMutSeq
	if rt.mutCancel == nil {
		rt.mutCancel = make(map[uint64]context.CancelFunc)
	}
	rt.mutCancel[seq] = cancel
	rt.recordToolCallLocked(toolName, argsMap)
	rt.mu.Unlock()

	go func() {
		defer cancel()
		res, err := tools(ctx, toolName, clonedArgs)
		uiCommit := func() {
			rt.mu.Lock()
			delete(rt.mutCancel, seq)
			if rt.globalEpoch != gEpoch {
				rt.mu.Unlock()
				return
			}
			if err != nil {
				rt.mutResults[target] = mutationResult{Status: "error", ErrMsg: err.Error()}
				rt.mu.Unlock()
				rt.bumpQueryRevision()
				if done != nil {
					done(false)
				}
				return
			}
			rt.mutResults[target] = mutationResult{Status: "success", Data: res}
			rt.mu.Unlock()
			rt.bumpQueryRevision()
			if done != nil {
				done(true)
			}
		}
		dropCommit := func() {
			rt.mu.Lock()
			delete(rt.mutCancel, seq)
			stale := rt.globalEpoch != gEpoch
			rt.mu.Unlock()
			if !stale && done != nil {
				done(false)
			}
		}
		rt.dispatchUI(postUI, uiCommit, dropCommit)
	}()
}

func (rt *Runtime) runStatementTarget(target string) bool {
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || target == "" {
		return true
	}
	if qd, isQ := doc.Queries[target]; isQ {
		if tools == nil {
			return true
		}
		rt.execQuery(doc, tools, target, qd, true, true)
		rt.bumpQueryRevision()
		return true
	}
	md, isM := doc.Mutations[target]
	if !isM {
		return true
	}
	if tools == nil {
		rt.mu.Lock()
		rt.mutResults[target] = mutationResult{Status: "error", ErrMsg: "tool not found"}
		rt.mu.Unlock()
		rt.bumpQueryRevision()
		return false
	}
	toolName, argsMap := coreopenui.EvalToolTarget(doc, rt.evalState(), target, md.ToolExpr, md.ArgsExpr)
	rt.recordToolCall(toolName, argsMap)
	ctx, cancel := context.WithTimeout(context.Background(), queryExecTimeout)
	res, err := tools(ctx, toolName, coreopenui.CloneToolArgs(argsMap))
	cancel()
	rt.mu.Lock()
	if err != nil {
		rt.mutResults[target] = mutationResult{Status: "error", ErrMsg: err.Error()}
		rt.mu.Unlock()
		rt.bumpQueryRevision()
		return false
	}
	rt.mutResults[target] = mutationResult{Status: "success", Data: res}
	rt.mu.Unlock()
	rt.bumpQueryRevision()
	return true
}

// ApplyOpenUIContext hydrates $state signals from a context envelope/JSON and runs affected queries.
func (rt *Runtime) ApplyOpenUIContext(rawOrJSON string) bool {
	if rt == nil {
		return false
	}
	stateMap := coreopenui.ExtractContextStateMap(rawOrJSON)
	if len(stateMap) == 0 {
		return false
	}
	for _, k := range slices.Sorted(maps.Keys(stateMap)) {
		rt.evalSeq.Add(1)
		rt.Signal(k).Set(stateMap[k])
		rt.mu.Lock()
		rt.userTouched[k] = true
		rt.mu.Unlock()
	}
	rt.bumpRevision()
	rt.runQueriesForInteraction()
	return true
}
