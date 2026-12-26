package openui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Rycen7822/NeoWarp/core/openuilang"
	"github.com/egoist/mygo/ui"
)

const (
	queryExecTimeout       = 5 * time.Second
	forcedQueryExecTimeout = 8 * time.Second
	maxBackoffSeconds      = 30
)

type forcedRefreshCtxKey struct{}

// WithForcedRefresh marks a query context as a user-initiated manual refresh.
func WithForcedRefresh(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, forcedRefreshCtxKey{}, true)
}

// IsForcedRefresh reports whether ctx originated from a manual user refresh action.
func IsForcedRefresh(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(forcedRefreshCtxKey{}).(bool)
	return v
}

type formValidatorEntry struct {
	fn func() bool
}

type querySlot struct {
	result           any
	loaded           bool
	failed           bool
	loading          bool
	hasError         bool
	errDiag          Diagnostic
	lastArg          string
	defSig           string
	inFlight         bool
	inFlightSig      string
	inFlightUser     bool
	needsRefetch     bool
	needsRefetchUser bool
	done             []func(bool)
	refetchDone      []func(bool)
	epoch            uint64
	cancel           context.CancelFunc
	status           string
	updatedAt        string
	updatedTime      time.Time
	errCount         int
	idleSince        time.Time
}

type Runtime struct {
	mu             sync.RWMutex
	headlessPostMu sync.Mutex
	doc            *Document
	signals        map[string]*ui.Signal[any]
	defaults       map[string]any
	userTouched    map[string]bool
	formFields     map[string]map[string]FormFieldValue
	pageFields     map[string]FormFieldValue
	formBindings   map[string]map[string]string
	pageBindings   map[string]string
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

func wrapToolHandler(fn ToolHandler) ToolHandlerCtx {
	if fn == nil {
		return nil
	}
	return func(_ context.Context, tool string, args map[string]any) (any, error) {
		return fn(tool, args)
	}
}

func NewRuntime(tools ToolHandler) *Runtime {
	return NewRuntimeCtx(wrapToolHandler(tools))
}

func NewRuntimeCtx(tools ToolHandlerCtx) *Runtime {
	return &Runtime{
		signals:        make(map[string]*ui.Signal[any]),
		defaults:       make(map[string]any),
		userTouched:    make(map[string]bool),
		formFields:     make(map[string]map[string]FormFieldValue),
		pageFields:     make(map[string]FormFieldValue),
		formBindings:   make(map[string]map[string]string),
		pageBindings:   make(map[string]string),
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
	slot.epoch = rt.nextQueryEpoch
	return slot.epoch
}

func (rt *Runtime) clearInFlightLocked(slot *querySlot) (context.CancelFunc, []func(bool)) {
	if slot == nil {
		return nil, nil
	}
	rt.bumpQueryEpochLocked(slot)
	cancel := slot.cancel
	var cbs []func(bool)
	if len(slot.done) > 0 || len(slot.refetchDone) > 0 {
		cbs = make([]func(bool), 0, len(slot.done)+len(slot.refetchDone))
		cbs = append(cbs, slot.done...)
		cbs = append(cbs, slot.refetchDone...)
	}
	slot.cancel = nil
	slot.inFlight = false
	slot.inFlightSig = ""
	slot.inFlightUser = false
	slot.needsRefetch = false
	slot.needsRefetchUser = false
	slot.done = nil
	slot.refetchDone = nil
	slot.loading = false
	return cancel, cbs
}

func (rt *Runtime) SetToolHandler(fn ToolHandler) {
	rt.SetToolHandlerCtx(wrapToolHandler(fn))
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
	type sigUpdate struct {
		sig *ui.Signal[any]
		val any
	}
	var updates []sigUpdate
	changed := false

	rt.mu.Lock()
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if !strings.HasPrefix(k, "$") || len(k) < 2 {
			continue
		}
		val := cloneSnapshotValue(values[k])
		sig, exists := rt.signals[k]
		if !exists {
			rt.signals[k] = ui.NewSignalFunc[any](val, nil)
			changed = true
			continue
		}
		if !reflect.DeepEqual(sig.Peek(), val) {
			updates = append(updates, sigUpdate{sig: sig, val: val})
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
		plainName := strings.TrimPrefix(name, "$")
		for formName, fields := range rt.formFields {
			bindings := rt.formBindings[formName]
			for fieldName, fv := range fields {
				if (bindings != nil && bindings[fieldName] == name) || fieldName == plainName {
					if def == nil {
						delete(fields, fieldName)
					} else {
						fv.Value = def
						fields[fieldName] = fv
					}
				}
			}
		}
		for fieldName, fv := range rt.pageFields {
			if rt.pageBindings[fieldName] == name || fieldName == plainName {
				if def == nil {
					delete(rt.pageFields, fieldName)
				} else {
					fv.Value = def
					rt.pageFields[fieldName] = fv
				}
			}
		}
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
	if rt == nil || strings.TrimSpace(fieldName) == "" {
		return nil, false
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if formName == "" {
		if fv, ok := rt.pageFields[fieldName]; ok {
			return fv.Value, true
		}
		return nil, false
	}
	if fields := rt.formFields[formName]; fields != nil {
		if fv, ok := fields[fieldName]; ok {
			return fv.Value, true
		}
	}
	return nil, false
}

func (rt *Runtime) SeedFormField(formName, fieldName string, val any, componentType, boundVar string) {
	if rt == nil || strings.TrimSpace(fieldName) == "" {
		return
	}
	if componentType == "" {
		componentType = "input"
	}
	rt.mu.Lock()
	if formName == "" {
		if boundVar != "" {
			rt.pageBindings[fieldName] = boundVar
		}
		if _, exists := rt.pageFields[fieldName]; !exists || boundVar != "" {
			rt.pageFields[fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
		}
	} else {
		if rt.formFields[formName] == nil {
			rt.formFields[formName] = make(map[string]FormFieldValue)
		}
		if boundVar != "" {
			if rt.formBindings[formName] == nil {
				rt.formBindings[formName] = make(map[string]string)
			}
			rt.formBindings[formName][fieldName] = boundVar
		}
		if _, exists := rt.formFields[formName][fieldName]; !exists || boundVar != "" {
			rt.formFields[formName][fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
		}
	}
	rt.mu.Unlock()
}

func (rt *Runtime) syncFormFieldQuiet(formName, fieldName string, val any, componentType string) {
	if rt == nil || strings.TrimSpace(fieldName) == "" {
		return
	}
	if componentType == "" {
		componentType = "input"
	}
	rt.mu.Lock()
	if formName == "" {
		rt.pageFields[fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
	} else {
		if rt.formFields[formName] == nil {
			rt.formFields[formName] = make(map[string]FormFieldValue)
		}
		rt.formFields[formName][fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
	}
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
	if componentType == "" {
		componentType = "input"
	}
	rt.mu.Lock()
	if formName == "" {
		rt.pageFields[fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
	} else {
		if rt.formFields[formName] == nil {
			rt.formFields[formName] = make(map[string]FormFieldValue)
		}
		rt.formFields[formName][fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
	}
	rt.mu.Unlock()
	rt.bumpRevision()
}

func (rt *Runtime) FormStateSnapshot(formName string) map[string]any {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make(map[string]any)
	if formName != "" {
		fields := make(map[string]any)
		for k, fv := range rt.formFields[formName] {
			fields[k] = map[string]any{"value": fv.Value, "componentType": fv.ComponentType}
		}
		for fieldName, boundVar := range rt.formBindings[formName] {
			if _, exists := fields[fieldName]; exists {
				continue
			}
			if sig := rt.signals[boundVar]; sig != nil {
				if v := sig.Peek(); v != nil {
					fields[fieldName] = map[string]any{"value": v, "componentType": "input"}
				}
			}
		}
		out[formName] = fields
		return out
	}
	for k, sig := range rt.signals {
		out[k] = sig.Peek()
	}
	if len(rt.formFields) > 0 {
		formNames := make([]string, 0, len(rt.formFields))
		for fn := range rt.formFields {
			formNames = append(formNames, fn)
		}
		slices.Sort(formNames)
		for _, fn := range formNames {
			for k, fv := range rt.formFields[fn] {
				if _, exists := rt.pageFields[k]; exists {
					continue
				}
				out[k] = map[string]any{"value": fv.Value, "componentType": fv.ComponentType}
			}
		}
	}
	for k, fv := range rt.pageFields {
		out[k] = map[string]any{"value": fv.Value, "componentType": fv.ComponentType}
	}
	return out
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
			state[k] = cloneSnapshotValue(sig.Peek())
		}
	}
	var namedForms map[string]map[string]FormFieldValue
	if len(rt.formFields) > 0 {
		namedForms = make(map[string]map[string]FormFieldValue, len(rt.formFields))
		for fn, fields := range rt.formFields {
			if len(fields) == 0 {
				continue
			}
			cp := make(map[string]FormFieldValue, len(fields))
			for k, fv := range fields {
				cp[k] = FormFieldValue{
					Value:         cloneSnapshotValue(fv.Value),
					ComponentType: fv.ComponentType,
				}
			}
			namedForms[fn] = cp
		}
	}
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
			cleanFormState[k] = cloneSnapshotValue(v)
		}
	}
	if len(state) == 0 {
		state = nil
	}
	if len(namedForms) == 0 {
		namedForms = nil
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
	type sigUpdate struct {
		sig *ui.Signal[any]
		val any
	}
	var updates []sigUpdate
	stateChanged := false

	rt.mu.Lock()
	for k, v := range snap.State {
		cloned := cloneSnapshotValue(v)
		rt.userTouched[k] = true
		sig, exists := rt.signals[k]
		if !exists {
			rt.signals[k] = ui.NewSignalFunc[any](cloned, nil)
			stateChanged = true
			continue
		}
		if !reflect.DeepEqual(sig.Peek(), cloned) {
			updates = append(updates, sigUpdate{sig: sig, val: cloned})
			stateChanged = true
		}
	}

	namedFieldKeys := make(map[string]bool)
	for fn, fields := range snap.NamedForms {
		if fn == "" || len(fields) == 0 {
			continue
		}
		if rt.formFields[fn] == nil {
			rt.formFields[fn] = make(map[string]FormFieldValue, len(fields))
		}
		for k, fv := range fields {
			if strings.TrimSpace(k) == "" {
				continue
			}
			ct := fv.ComponentType
			if ct == "" {
				ct = "input"
			}
			rt.formFields[fn][k] = FormFieldValue{
				Value:         cloneSnapshotValue(fv.Value),
				ComponentType: ct,
			}
			namedFieldKeys[k] = true
		}
	}

	for k, raw := range snap.FormState {
		if strings.TrimSpace(k) == "" || strings.HasPrefix(k, "$") {
			continue
		}
		if namedFieldKeys[k] {
			continue
		}
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		val, hasVal := m["value"]
		if !hasVal {
			continue
		}
		ct, _ := m["componentType"].(string)
		if ct == "" {
			ct = "input"
		}
		rt.pageFields[k] = FormFieldValue{
			Value:         cloneSnapshotValue(val),
			ComponentType: ct,
		}
	}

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
		if mounted {
			u.sig.Set(u.val)
		} else {
			u.sig.OwnedWrite().Set(u.val)
		}
	}
	for _, fn := range widgetUpdates {
		fn()
	}
	if rt.livePaused != nil && rt.livePaused.Peek() != snap.LivePaused {
		if mounted {
			rt.livePaused.Set(snap.LivePaused)
		} else {
			rt.livePaused.OwnedWrite().Set(snap.LivePaused)
		}
	}
	if mounted {
		rt.bumpRevision()
	} else {
		rt.evalSeq.Add(1)
		rt.rev.OwnedWrite().Set(rt.rev.Peek() + 1)
	}
	if stateChanged && hasQueries {
		rt.runQueriesForInteraction()
	}
}

func cloneSnapshotValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneSnapshotValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneSnapshotValue(item)
		}
		return out
	case []string:
		return slices.Clone(x)
	case map[string]string:
		return maps.Clone(x)
	case map[string]float64:
		return maps.Clone(x)
	default:
		return v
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
		sortSt := tableSortState{}
		if w.sortSig != nil {
			sortSt = w.sortSig.Peek()
		}
		return map[string]any{
			"kind":       "table",
			"search":     peekStringSig(w.searchSig),
			"sort_col":   sortSt.col,
			"sort_dir":   sortSt.dir,
			"page":       peekIntSig(w.pageSig),
			"chart_mode": peekBoolSig(w.chartModeSig),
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
			"sec":     peekIntSig(w.secSig),
			"running": peekBoolSig(w.runningSig),
		}, true
	case *flashcardWidgetState:
		if w == nil {
			return nil, false
		}
		return map[string]any{
			"kind":      "flashcard",
			"flipped":   peekBoolSig(w.flipped),
			"show_hint": peekBoolSig(w.showHint),
		}, true
	case map[string]float64:
		cp := make(map[string]any, len(w))
		for k, v := range w {
			cp[k] = v
		}
		return map[string]any{"kind": "float_map", "value": cp}, true
	case string, bool, int, int64, float64, map[string]any, []any:
		return cloneSnapshotValue(w), true
	default:
		return nil, false
	}
}

func setSigDeferred[T any](sig *ui.Signal[T], val T, mounted bool) func() {
	return func() {
		if mounted {
			sig.Set(val)
		} else {
			sig.OwnedWrite().Set(val)
		}
	}
}

func applyWidgetStateSnapshotLocked(rt *Runtime, key string, raw any, mounted bool) []func() {
	m, ok := raw.(map[string]any)
	if !ok {
		rt.widgetStates[key] = cloneSnapshotValue(raw)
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
		rt.widgetStates[key] = cloneSnapshotValue(raw)
	}
	return deferred
}

func peekStringSig(sig *ui.Signal[string]) string {
	if sig == nil {
		return ""
	}
	return sig.Peek()
}

func peekIntSig(sig *ui.Signal[int]) int {
	if sig == nil {
		return 0
	}
	return sig.Peek()
}

func peekBoolSig(sig *ui.Signal[bool]) bool {
	if sig == nil {
		return false
	}
	return sig.Peek()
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

type pendingDefault struct {
	sig *ui.Signal[any]
	val any
}

func writeExprSignature(b *strings.Builder, ex Expr) {
	if ex == nil {
		b.WriteString("nil")
		return
	}
	switch x := ex.(type) {
	case *openuilang.LiteralExpr:
		fmt.Fprintf(b, "L(%T:%v)", x.Value, x.Value)
	case *openuilang.RefExpr:
		b.WriteString("R(")
		b.WriteString(x.Name)
		b.WriteByte(')')
	case *openuilang.ArrayExpr:
		b.WriteByte('[')
		for i, el := range x.Elements {
			if i > 0 {
				b.WriteByte(',')
			}
			writeExprSignature(b, el)
		}
		b.WriteByte(']')
	case *openuilang.ObjectExpr:
		b.WriteByte('{')
		for i, ent := range x.Entries {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(ent.Key)
			b.WriteByte(':')
			writeExprSignature(b, ent.Value)
		}
		b.WriteByte('}')
	case *openuilang.CallExpr:
		if x.IsFunc {
			b.WriteByte('@')
		}
		b.WriteString(x.Name)
		b.WriteByte('(')
		for i, arg := range x.Args {
			if i > 0 {
				b.WriteByte(',')
			}
			writeExprSignature(b, arg)
		}
		b.WriteByte(')')
	case *openuilang.UnaryExpr:
		b.WriteString("U(")
		b.WriteString(x.Op)
		b.WriteByte(',')
		writeExprSignature(b, x.Operand)
		b.WriteByte(')')
	case *openuilang.BinaryExpr:
		b.WriteString("B(")
		b.WriteString(x.Op)
		b.WriteByte(',')
		writeExprSignature(b, x.Left)
		b.WriteByte(',')
		writeExprSignature(b, x.Right)
		b.WriteByte(')')
	case *openuilang.TernaryExpr:
		b.WriteString("T(")
		writeExprSignature(b, x.Cond)
		b.WriteByte(',')
		writeExprSignature(b, x.Then)
		b.WriteByte(',')
		writeExprSignature(b, x.Else)
		b.WriteByte(')')
	case *openuilang.MemberExpr:
		writeExprSignature(b, x.Target)
		b.WriteByte('.')
		b.WriteString(x.Field)
	case *openuilang.IndexExpr:
		writeExprSignature(b, x.Target)
		b.WriteByte('[')
		writeExprSignature(b, x.Index)
		b.WriteByte(']')
	case *openuilang.BindAssignExpr:
		b.WriteString("BA(")
		b.WriteString(x.Name)
		b.WriteByte(',')
		writeExprSignature(b, x.Value)
		b.WriteByte(')')
	default:
		fmt.Fprintf(b, "%T", ex)
	}
}

func queryDefSignature(qd *QueryDef) string {
	if qd == nil {
		return ""
	}
	var b strings.Builder
	writeExprSignature(&b, qd.ToolExpr)
	b.WriteByte('|')
	writeExprSignature(&b, qd.ArgsExpr)
	b.WriteByte('|')
	if qd.RefreshExpr != nil {
		writeExprSignature(&b, qd.RefreshExpr)
	} else {
		fmt.Fprintf(&b, "%g", qd.RefreshSeconds)
	}
	return b.String()
}

func (rt *Runtime) applyDocumentDefaults(doc *Document, skipIfSame bool) ([]pendingDefault, bool) {
	var updates []pendingDefault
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
			if qd == nil || (slot.defSig != "" && slot.defSig != queryDefSignature(qd)) {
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
		ctxState = extractContextStateMap(doc.ContextJSON)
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
			updates = append(updates, pendingDefault{sig: sig, val: def})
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
			updates = append(updates, pendingDefault{sig: sig, val: val})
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
		if slot.loaded {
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
	res := evaluateParsedStatements(
		doc.Library,
		doc.Statements,
		doc.Order,
		doc.Incomplete,
		doc.Streaming,
		rt,
	)
	res.ContextJSON = doc.ContextJSON
	return res
}

func (rt *Runtime) EvaluateCurrent() *Document {
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return nil
	}
	res := evaluateParsedStatements(
		doc.Library,
		doc.Statements,
		doc.Order,
		doc.Incomplete,
		doc.Streaming,
		rt,
	)
	res.ContextJSON = doc.ContextJSON
	return res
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

const maxToolCallRecords = 256

func (rt *Runtime) recordToolCallLocked(tool string, args map[string]any) {
	rec := ToolCallRecord{Tool: tool, Args: args}
	if n := len(rt.toolCalls); n > 0 {
		last := rt.toolCalls[n-1]
		if last.Tool == rec.Tool && fmt.Sprintf("%v", last.Args) == fmt.Sprintf("%v", rec.Args) {
			return
		}
	}
	if len(rt.toolCalls) >= maxToolCallRecords {
		copy(rt.toolCalls, rt.toolCalls[1:])
		rt.toolCalls[len(rt.toolCalls)-1] = rec
		return
	}
	rt.toolCalls = append(rt.toolCalls, rec)
}

func (rt *Runtime) recordToolCall(tool string, args map[string]any) {
	rt.mu.Lock()
	rt.recordToolCallLocked(tool, args)
	rt.mu.Unlock()
}

func cloneToolValue(v any, depth int) any {
	if depth > 32 || v == nil {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneToolValue(val, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneToolValue(val, depth+1)
		}
		return out
	default:
		return v
	}
}

func cloneToolArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	out, _ := cloneToolValue(args, 0).(map[string]any)
	return out
}

func inspectLiveResult(res any) (status, updatedAt string) {
	status = "live"
	m, ok := res.(map[string]any)
	if !ok {
		return status, ""
	}
	if raw, ok := m["status"].(string); ok {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "finished", "exited":
			status = "finished"
		case "idle":
			status = "idle"
		case "stopped", "idle_grace", "paused", "stale":
			status = "stopped"
		case "error", "wsl_stopped":
			status = "error"
		case "live", "running", "starting":
			status = "live"
		}
	}
	if ts, ok := m["updated_at"].(string); ok {
		updatedAt = strings.TrimSpace(ts)
	}
	return status, updatedAt
}

func (rt *Runtime) applyQueryOutcomeLocked(name, toolName, sig string, res any, err error) bool {
	slot := rt.querySlotLocked(name)
	slot.lastArg = sig
	if err != nil {
		slot.failed = true
		slot.errCount++
		slot.status = "error"
		slot.idleSince = time.Time{}
		slot.hasError = true
		slot.errDiag = Diagnostic{
			Source:      "query",
			Code:        "tool-error",
			StatementID: name,
			Component:   "Query",
			ToolName:    toolName,
			Message:     err.Error(),
		}
		return false
	}
	now := nowFunc()
	slot.result = res
	slot.loaded = true
	slot.failed = false
	status, updatedAt := inspectLiveResult(res)
	slot.status = status
	if status == "error" {
		slot.errCount++
		errMsg := "query reported error status"
		if m, ok := res.(map[string]any); ok {
			if rawErr, ok := m["error"].(string); ok && strings.TrimSpace(rawErr) != "" {
				errMsg = strings.TrimSpace(rawErr)
			}
		}
		slot.hasError = true
		slot.errDiag = Diagnostic{
			Source:      "query",
			Code:        "tool-error",
			StatementID: name,
			Component:   "Query",
			ToolName:    toolName,
			Message:     errMsg,
		}
	} else {
		slot.errCount = 0
		slot.hasError = false
		slot.errDiag = Diagnostic{}
	}
	if updatedAt == "" {
		updatedAt = now.Format("15:04:05")
	}
	slot.updatedAt = updatedAt
	slot.updatedTime = now
	if status == "idle" {
		if slot.idleSince.IsZero() {
			slot.idleSince = now
		}
	} else {
		slot.idleSince = time.Time{}
	}
	return true
}

func evalToolTarget(doc *Document, rt *Runtime, id string, toolExpr, argsExpr Expr) (string, map[string]any) {
	ev := newDocEvalContext(doc, rt, false, nil)
	return toStringJS(ev.evalExpr(toolExpr, id, false)), toMapAny(ev.evalExpr(argsExpr, id, false))
}

func (rt *Runtime) execQuery(doc *Document, tools ToolHandlerCtx, name string, qd *QueryDef, force, userForced bool) (executed, succeeded bool) {
	toolName, argsMap := evalToolTarget(doc, rt, name, qd.ToolExpr, qd.ArgsExpr)
	sig := toolName + ":" + fmt.Sprintf("%v", argsMap)
	defSig := queryDefSignature(qd)
	rt.mu.Lock()
	slot := rt.querySlotLocked(name)
	if !force {
		if (slot.loaded || slot.failed) && slot.lastArg == sig {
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
	epoch := slot.epoch
	gEpoch := rt.globalEpoch
	slot.defSig = defSig
	slot.loading = true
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
	res, err := tools(ctx, toolName, cloneToolArgs(argsMap))
	cancel()
	rt.mu.Lock()
	cur := rt.queries[name]
	if rt.globalEpoch != gEpoch || cur == nil || cur.epoch != epoch {
		rt.mu.Unlock()
		return false, false
	}
	cur.loading = false
	succeeded = rt.applyQueryOutcomeLocked(name, toolName, sig, res, err)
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
		ep = slot.epoch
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
	return rt.queryBlockedByDep(id, collectQueryDeps(doc, qd), nil)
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

func isPositiveRefresh(sec float64) bool {
	return sec > 0 && !math.IsNaN(sec) && !math.IsInf(sec, 0)
}

func (rt *Runtime) evalQueryRefreshSeconds(doc *Document, id string, qd *QueryDef) float64 {
	if qd == nil {
		return 0
	}
	if qd.RefreshExpr != nil && doc != nil && rt != nil {
		ev := newDocEvalContext(doc, rt, false, nil)
		return toNumber(ev.evalExpr(qd.RefreshExpr, id, false))
	}
	return qd.RefreshSeconds
}

func (rt *Runtime) isPollingQuery(doc *Document, id string, qd *QueryDef) bool {
	return isPositiveRefresh(rt.evalQueryRefreshSeconds(doc, id, qd))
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

func (rt *Runtime) orderedPollingQueryIDs(doc *Document) ([]string, map[string]float64) {
	if doc == nil || len(doc.Queries) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(doc.Queries))
	out := make([]string, 0, len(doc.Queries))
	raw := make(map[string]float64, len(doc.Queries))
	add := func(id string) {
		qd := doc.Queries[id]
		if qd == nil {
			return
		}
		sec := rt.evalQueryRefreshSeconds(doc, id, qd)
		if !isPositiveRefresh(sec) {
			return
		}
		out = append(out, id)
		raw[id] = sec
	}
	for _, id := range doc.Order {
		if doc.Queries[id] == nil {
			continue
		}
		seen[id] = true
		add(id)
	}
	if len(seen) < len(doc.Queries) {
		for _, id := range slices.Sorted(maps.Keys(doc.Queries)) {
			if seen[id] {
				continue
			}
			add(id)
		}
	}
	return out, raw
}

func (rt *Runtime) effectiveRefreshSecondsLocked(
	id string,
	rawRefresh float64,
	pollingIDs []string,
	p LivePolicy,
	recordCapDiag bool,
) (int, bool) {
	doc := rt.doc
	if doc == nil || len(doc.Queries) == 0 {
		return 0, false
	}
	if !isPositiveRefresh(rawRefresh) {
		if recordCapDiag {
			if slot := rt.queries[id]; slot != nil && slot.hasError && slot.errDiag.Code == "polling-limit-exceeded" {
				slot.hasError = false
				slot.errDiag = Diagnostic{}
			}
		}
		return 0, false
	}
	rank := slices.Index(pollingIDs, id)
	if rank < 0 {
		return 0, false
	}
	if rank >= p.MaxPollingQueries {
		if recordCapDiag {
			slot := rt.querySlotLocked(id)
			slot.hasError = true
			slot.errDiag = Diagnostic{
				Source:      "query",
				Code:        "polling-limit-exceeded",
				StatementID: id,
				Component:   "Query",
				Severity:    "warning",
				Message:     fmt.Sprintf("Polling query limit (%d) exceeded", p.MaxPollingQueries),
			}
		}
		return 0, false
	}
	slot := rt.queries[id]
	if recordCapDiag && slot != nil && slot.hasError && slot.errDiag.Code == "polling-limit-exceeded" {
		slot.hasError = false
		slot.errDiag = Diagnostic{}
	}
	status := ""
	errCount := 0
	var idleSince time.Time
	if slot != nil {
		status = slot.status
		errCount = slot.errCount
		idleSince = slot.idleSince
	}
	if p.AutoPauseInactive && status == "finished" {
		return 0, false
	}
	rawSec := min(rawRefresh, 86400)
	base := max(int(math.Ceil(rawSec)), p.MinRefreshSeconds)
	sec := base
	if errCount > 0 {
		capSec := max(maxBackoffSeconds, base)
		backed := base * (1 << min(errCount, 6))
		if backed > capSec {
			backed = capSec
		}
		sec = backed
	} else if status == "stopped" && p.IdleSlowdownSeconds > 0 {
		if slow := max(15, base*4); slow > sec {
			sec = slow
		}
	} else if status == "idle" && p.IdleSlowdownSeconds > 0 {
		slow := max(5, base*2)
		if !idleSince.IsZero() {
			if nowFunc().Sub(idleSince) >= time.Duration(p.IdleSlowdownSeconds)*time.Second {
				slow = max(15, base*4)
			}
		}
		if slow > sec {
			sec = slow
		}
	}
	return sec, true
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
	pollingIDs, rawSecs := rt.orderedPollingQueryIDs(doc)
	rawRefresh := rawSecs[id]
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.doc != doc {
		return 0, false
	}
	return rt.effectiveRefreshSecondsLocked(id, rawRefresh, pollingIDs, p, true)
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
	pollingIDs, rawSecs := rt.orderedPollingQueryIDs(doc)
	if len(pollingIDs) == 0 {
		return LiveQuerySummary{Status: "idle", Paused: paused}
	}
	limit := min(len(pollingIDs), p.MaxPollingQueries)
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if rt.doc != doc {
		return LiveQuerySummary{Status: "idle", Paused: paused}
	}

	var (
		intervalSec int
		activeCount int
		errorCount  int
		lastUpdated string
		lastTime    time.Time
		hasLive     bool
		hasIdle     bool
		hasStopped  bool
		hasError    bool
		allFinished = limit > 0
	)
	for _, id := range pollingIDs[:limit] {
		if secs, ok := rt.effectiveRefreshSecondsLocked(id, rawSecs[id], pollingIDs, p, false); ok {
			activeCount++
			if intervalSec == 0 || secs < intervalSec {
				intervalSec = secs
			}
		}
		slot := rt.queries[id]
		status := ""
		failed := false
		errCnt := 0
		updatedAt := ""
		var updatedTime time.Time
		if slot != nil {
			status = slot.status
			failed = slot.failed
			errCnt = slot.errCount
			updatedAt = slot.updatedAt
			updatedTime = slot.updatedTime
		}
		if failed || errCnt > 0 || status == "error" {
			hasError = true
			allFinished = false
			errorCount += max(errCnt, 1)
		} else {
			switch status {
			case "finished":
			case "idle":
				hasIdle = true
				allFinished = false
			case "stopped":
				hasStopped = true
				allFinished = false
			case "":
				allFinished = false
			default:
				hasLive = true
				allFinished = false
			}
		}
		if updatedAt != "" {
			if lastUpdated == "" || !updatedTime.Before(lastTime) {
				lastUpdated = updatedAt
				lastTime = updatedTime
			}
		}
	}
	summary := LiveQuerySummary{
		IntervalSec: intervalSec,
		LastUpdated: lastUpdated,
		ErrorCount:  errorCount,
		ActiveCount: activeCount,
		Paused:      paused,
	}
	switch {
	case paused:
		summary.Status = "paused"
		summary.ActiveCount = 0
	case hasError:
		summary.Status = "error"
	case allFinished:
		summary.Status = "finished"
	case hasLive:
		summary.Status = "live"
	case hasIdle:
		summary.Status = "idle"
	case hasStopped:
		summary.Status = "stopped"
	default:
		summary.Status = "idle"
	}
	return summary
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
	toolName, argsMap := evalToolTarget(doc, rt, id, qd.ToolExpr, qd.ArgsExpr)
	sig := toolName + ":" + fmt.Sprintf("%v", argsMap)
	defSig := queryDefSignature(qd)
	clonedArgs := cloneToolArgs(argsMap)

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
		if (slot.loaded || slot.failed) && slot.lastArg == sig {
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
	slot.defSig = defSig
	slot.inFlight = true
	slot.inFlightSig = sig
	slot.inFlightUser = userForced
	slot.loading = true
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
	slot.cancel = cancel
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
			if rt.globalEpoch != gEpoch || cur == nil || cur.epoch != epoch {
				rt.mu.Unlock()
				return nil, false
			}
			cur.inFlight = false
			cur.inFlightSig = ""
			cur.inFlightUser = false
			cur.loading = false
			cur.cancel = nil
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
			succeeded := rt.applyQueryOutcomeLocked(id, toolName, sig, res, err)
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
			if rt.globalEpoch != gEpoch || cur == nil || cur.epoch != epoch {
				rt.mu.Unlock()
				return
			}
			cur.inFlight = false
			cur.inFlightSig = ""
			cur.inFlightUser = false
			cur.loading = false
			cur.cancel = nil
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
	order, depsByQuery := topoOrderQueries(doc)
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
	if rt.queryBlockedByDep(id, collectQueryDeps(doc, qd), nil) {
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
	pollingIDs, _ := rt.orderedPollingQueryIDs(doc)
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
		if !includeFinished && p.AutoPauseInactive && slot != nil && slot.status == "finished" {
			continue
		}
		targetSet[id] = true
		if includeFinished && slot != nil {
			slot.errCount = 0
		}
	}
	rt.mu.Unlock()
	if len(targetSet) == 0 {
		return
	}

	order, depsByQuery := topoOrderQueries(doc)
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
	order, depsByQuery := topoOrderQueries(doc)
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
	if len(rt.queries) == 0 {
		return nil
	}
	var out []string
	for id, slot := range rt.queries {
		if slot != nil && slot.loading {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (rt *Runtime) QueryErrors() map[string]Diagnostic {
	if rt == nil {
		return map[string]Diagnostic{}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make(map[string]Diagnostic)
	for id, slot := range rt.queries {
		if slot != nil && slot.hasError {
			out[id] = slot.errDiag
		}
	}
	return out
}

func (rt *Runtime) QueryErrorList() []Diagnostic {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if len(rt.queries) == 0 {
		return nil
	}
	var ids []string
	for id, slot := range rt.queries {
		if slot != nil && slot.hasError {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	out := make([]Diagnostic, 0, len(ids))
	for _, id := range ids {
		out = append(out, rt.queries[id].errDiag)
	}
	return out
}

// RefreshScheduleSeconds returns positive per-query RefreshSeconds intervals for UI-timer scheduling.
func (rt *Runtime) RefreshScheduleSeconds() map[string]float64 {
	if rt == nil {
		return map[string]float64{}
	}
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	out := make(map[string]float64)
	if doc == nil || len(doc.Queries) == 0 {
		return out
	}
	for id, qd := range doc.Queries {
		sec := rt.evalQueryRefreshSeconds(doc, id, qd)
		if !isPositiveRefresh(sec) {
			continue
		}
		out[id] = sec
	}
	return out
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
	if !ok || qd == nil || rt.queryBlockedByDep(id, collectQueryDeps(doc, qd), nil) {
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
	order, depsByQuery := topoOrderQueries(doc)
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
	order, depsByQuery := topoOrderQueries(doc)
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
		ready := slot != nil && slot.loaded && !slot.failed
		rt.mu.RUnlock()
		if !ready {
			blocked[name] = true
		}
	}
	if anyChanged {
		rt.bumpQueryRevision()
	}
}

func collectQueryDeps(doc *Document, qd *QueryDef) []string {
	refs := append(openuilang.CollectExprRefs(qd.ToolExpr), openuilang.CollectExprRefs(qd.ArgsExpr)...)
	visited := make(map[string]bool)
	depSet := make(map[string]bool)
	var deps []string
	var walk func(name string)
	walk = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		if _, isQ := doc.Queries[name]; isQ {
			if !depSet[name] {
				depSet[name] = true
				deps = append(deps, name)
			}
			return
		}
		if st, ok := doc.Statements[name]; ok && st != nil {
			for _, sub := range openuilang.CollectExprRefs(st.Expr) {
				walk(sub)
			}
		}
	}
	for _, r := range refs {
		walk(r)
	}
	return deps
}

func topoOrderQueries(doc *Document) ([]string, map[string][]string) {
	if doc == nil || len(doc.Queries) == 0 {
		return nil, nil
	}
	orderIdx := make(map[string]int, len(doc.Queries))
	queryNames := make([]string, 0, len(doc.Queries))
	for _, name := range doc.Order {
		if _, ok := doc.Queries[name]; ok {
			orderIdx[name] = len(queryNames)
			queryNames = append(queryNames, name)
		}
	}
	depsByQuery := make(map[string][]string, len(queryNames))
	inDegree := make(map[string]int, len(queryNames))
	dependents := make(map[string][]string, len(queryNames))
	for _, name := range queryNames {
		deps := collectQueryDeps(doc, doc.Queries[name])
		depsByQuery[name] = deps
		inDegree[name] = len(deps)
		for _, dep := range deps {
			dependents[dep] = append(dependents[dep], name)
		}
	}
	ready := make([]string, 0, len(queryNames))
	for _, name := range queryNames {
		if inDegree[name] == 0 {
			ready = append(ready, name)
		}
	}
	ordered := make([]string, 0, len(queryNames))
	for len(ready) > 0 {
		bestPos := 0
		for i := 1; i < len(ready); i++ {
			if orderIdx[ready[i]] < orderIdx[ready[bestPos]] {
				bestPos = i
			}
		}
		cur := ready[bestPos]
		ready = append(ready[:bestPos], ready[bestPos+1:]...)
		ordered = append(ordered, cur)
		for _, dep := range dependents[cur] {
			inDegree[dep]--
			if inDegree[dep] == 0 {
				ready = append(ready, dep)
			}
		}
	}
	return ordered, depsByQuery
}

func (rt *Runtime) queryBlockedByDep(queryID string, deps []string, blocked map[string]bool) bool {
	for _, dep := range deps {
		if dep == queryID || blocked[dep] {
			return true
		}
		rt.mu.RLock()
		slot := rt.queries[dep]
		ok := slot != nil && slot.loaded && !slot.failed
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
	emit := func(typ, msg string, params map[string]any) {
		if onEvent != nil {
			onEvent(ActionEvent{
				Type:                 typ,
				HumanFriendlyMessage: msg,
				Params:               params,
				FormName:             formName,
				FormState:            rt.FormStateSnapshot(formName),
			})
		}
	}
	for idx, step := range steps {
		switch step.Action {
		case "Set":
			if len(step.Args) >= 2 {
				if varName, ok := step.Args[0].(string); ok && strings.HasPrefix(varName, "$") {
					val := step.Args[1]
					if len(step.RawExprs) >= 2 {
						if live, ok := rt.evalStepExpr(step.RawExprs[1], step.locals); ok {
							val = live
						}
					}
					if val == omitted {
						val = nil
					}
					rt.SetState(varName, val)
				}
			}

		case "Reset":
			var names []string
			for _, a := range step.Args {
				if s, ok := a.(string); ok && strings.HasPrefix(s, "$") {
					names = append(names, s)
				}
			}
			rt.ResetState(names...)

		case "Run":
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

		case "ToAssistant":
			args := rt.evalActionStepArgs(step)
			msg := ""
			if len(args) >= 1 {
				msg = toStringJS(args[0])
			}
			var params map[string]any
			if len(args) >= 2 {
				params = map[string]any{"context": args[1]}
			}
			emit("continue_conversation", msg, params)

		case "OpenUrl":
			args := rt.evalActionStepArgs(step)
			u := ""
			if len(args) >= 1 {
				u = toStringJS(args[0])
			}
			if safeURL, allowed := validateOpenURL(u); allowed {
				emit("open_url", "", map[string]any{"url": safeURL})
			}

		case "CopyToClipboard":
			rt.mu.RLock()
			doc := rt.doc
			rt.mu.RUnlock()
			if doc != nil && doc.Library != nil {
				if spec, ok := doc.Library.LookupAction(step.Action); ok {
					if params, valid := buildCustomActionParams(spec, rt.evalActionStepArgs(step)); valid {
						emit(spec.Name, "", params)
					}
					continue
				}
			}
			args := rt.evalActionStepArgs(step)
			text := ""
			if len(args) >= 1 && args[0] != nil {
				text = toStringJS(args[0])
			}
			emit("copy_to_clipboard", "", map[string]any{"text": text})

		default:
			rt.mu.RLock()
			doc := rt.doc
			rt.mu.RUnlock()
			if doc == nil || doc.Library == nil {
				continue
			}
			spec, ok := doc.Library.LookupAction(step.Action)
			if !ok {
				continue
			}
			if params, valid := buildCustomActionParams(spec, rt.evalActionStepArgs(step)); valid {
				emit(spec.Name, "", params)
			}
		}
	}
}

func (rt *Runtime) newStepEvalContext(locals map[string]any) *evalContext {
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return nil
	}
	return newDocEvalContext(doc, rt, false, locals)
}

func (rt *Runtime) evalStepExpr(expr Expr, locals map[string]any) (any, bool) {
	ev := rt.newStepEvalContext(locals)
	if ev == nil {
		return nil, false
	}
	return ev.evalValue(expr, ""), true
}

func (rt *Runtime) evalActionStepArgs(step ActionStep) []any {
	if len(step.RawExprs) == 0 {
		return step.Args
	}
	ev := rt.newStepEvalContext(step.locals)
	if ev == nil {
		return step.Args
	}
	out := make([]any, len(step.RawExprs))
	for i, ex := range step.RawExprs {
		out[i] = ev.evalValue(ex, "")
	}
	return out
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
		rt.mutResults[target] = mutationResult{status: "error", errMsg: "tool not found"}
		rt.mu.Unlock()
		rt.bumpQueryRevision()
		if done != nil {
			done(false)
		}
		return
	}
	toolName, argsMap := evalToolTarget(doc, rt, target, md.ToolExpr, md.ArgsExpr)
	clonedArgs := cloneToolArgs(argsMap)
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
				rt.mutResults[target] = mutationResult{status: "error", errMsg: err.Error()}
				rt.mu.Unlock()
				rt.bumpQueryRevision()
				if done != nil {
					done(false)
				}
				return
			}
			rt.mutResults[target] = mutationResult{status: "success", data: res}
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
		rt.mutResults[target] = mutationResult{status: "error", errMsg: "tool not found"}
		rt.mu.Unlock()
		rt.bumpQueryRevision()
		return false
	}
	toolName, argsMap := evalToolTarget(doc, rt, target, md.ToolExpr, md.ArgsExpr)
	rt.recordToolCall(toolName, argsMap)
	ctx, cancel := context.WithTimeout(context.Background(), queryExecTimeout)
	res, err := tools(ctx, toolName, cloneToolArgs(argsMap))
	cancel()
	rt.mu.Lock()
	if err != nil {
		rt.mutResults[target] = mutationResult{status: "error", errMsg: err.Error()}
		rt.mu.Unlock()
		rt.bumpQueryRevision()
		return false
	}
	rt.mutResults[target] = mutationResult{status: "success", data: res}
	rt.mu.Unlock()
	rt.bumpQueryRevision()
	return true
}

func buildCustomActionParams(spec *ActionSpec, args []any) (map[string]any, bool) {
	params := make(map[string]any, len(spec.Params))
	for i, ps := range spec.Params {
		var val any
		hasArg := i < len(args)
		if hasArg {
			val = args[i]
		}
		if !hasArg || val == nil {
			if applyPropFallback(params, ps, nil) {
				return nil, false
			}
			continue
		}
		if !valueMatchesType(val, ps, false) {
			return nil, false
		}
		params[ps.Name] = val
	}
	return params, true
}

func validateOpenURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", false
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(parsed.Hostname()) == "" {
		return "", false
	}
	return trimmed, true
}

func SafeOpenURL(raw string) (string, bool) {
	return validateOpenURL(raw)
}

// ExtractOpenUIContext returns the last ]]>openui:context section following the last content marker.
func ExtractOpenUIContext(raw string) (string, bool) {
	if !strings.Contains(raw, "]]>openui:") {
		return "", false
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	type sec struct {
		kind  string
		lines []string
	}
	sections := []sec{{kind: ""}}
	for _, ln := range lines {
		if strings.HasPrefix(ln, "]]>openui:") {
			tag := strings.TrimPrefix(ln, "]]>openui:")
			kind, _, _ := strings.Cut(tag, "?")
			kind = strings.TrimSpace(kind)
			if kind == "end" {
				sections = append(sections, sec{kind: "end"})
				continue
			}
			sections = append(sections, sec{kind: kind})
			continue
		}
		sections[len(sections)-1].lines = append(sections[len(sections)-1].lines, ln)
	}
	winContent := 0
	for i, s := range sections {
		if s.kind == "content" {
			winContent = i
		}
	}
	winContext := -1
	for i, s := range sections {
		if s.kind == "context" {
			winContext = i
		}
	}
	if winContext < 0 || (winContent > 0 && winContext < winContent) {
		return "", false
	}
	return strings.TrimSpace(strings.Join(sections[winContext].lines, "\n")), true
}

// ParseOpenUIContext extracts and decodes ]]>openui:context, returning (decodedOrNil, raw, found).
func ParseOpenUIContext(raw string) (any, string, bool) {
	rawCtx, found := ExtractOpenUIContext(raw)
	if !found {
		return nil, "", false
	}
	if rawCtx == "" {
		return nil, "", true
	}
	var parsed any
	if err := json.Unmarshal([]byte(rawCtx), &parsed); err != nil {
		return nil, rawCtx, true
	}
	return parsed, rawCtx, true
}

func FormatOpenUIContext(content string, ctx any, includeEnd bool) (string, error) {
	var b strings.Builder
	b.WriteString("]]>openui:content\n")
	b.WriteString(content)
	if ctx != nil {
		var payload string
		if s, ok := ctx.(string); ok {
			payload = strings.TrimSpace(s)
		} else {
			raw, err := json.Marshal(ctx)
			if err != nil {
				return "", err
			}
			payload = string(raw)
		}
		if payload != "" {
			b.WriteString("\n]]>openui:context\n")
			b.WriteString(payload)
		}
	}
	if includeEnd {
		b.WriteString("\n]]>openui:end")
	}
	return b.String(), nil
}

func ParseBatchWithContext(lib *LibrarySpec, source string) *Document {
	doc := ParseBatch(lib, source)
	if doc != nil {
		if ctxJSON, ok := ExtractOpenUIContext(source); ok {
			doc.ContextJSON = ctxJSON
		}
	}
	return doc
}

func extractContextStateMap(rawOrJSON string) map[string]any {
	payload := strings.TrimSpace(rawOrJSON)
	if extracted, ok := ExtractOpenUIContext(payload); ok {
		payload = extracted
	}
	if payload == "" {
		return nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		return nil
	}
	out := make(map[string]any)
	collectStateObj := func(m map[string]any) {
		for k, v := range m {
			if !strings.HasPrefix(k, "$") || len(k) < 2 {
				continue
			}
			if wrapped, ok := v.(map[string]any); ok {
				if inner, has := wrapped["value"]; has {
					v = inner
				}
			}
			out[k] = v
		}
	}
	switch x := decoded.(type) {
	case map[string]any:
		collectStateObj(x)
	case []any:
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				collectStateObj(m)
			}
		}
	}
	return out
}

// ApplyOpenUIContext hydrates $state signals from a context envelope/JSON and runs affected queries.
func (rt *Runtime) ApplyOpenUIContext(rawOrJSON string) bool {
	if rt == nil {
		return false
	}
	stateMap := extractContextStateMap(rawOrJSON)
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

// FormatActionMessage formats ev and its captured form fields into a deterministic reply message.
func FormatActionMessage(ev ActionEvent) string {
	var b strings.Builder
	msg := strings.TrimSpace(ev.HumanFriendlyMessage)
	if msg != "" {
		b.WriteString(msg)
	}
	if len(ev.FormState) > 0 {
		fields := ev.FormState
		if name := strings.TrimSpace(ev.FormName); name != "" {
			if nested, ok := ev.FormState[name].(map[string]any); ok {
				fields = nested
			} else {
				fields = nil
			}
		}
		plainKeys := make(map[string]bool, len(fields))
		for k := range fields {
			if !strings.HasPrefix(k, "$") {
				if clean := strings.TrimSpace(k); clean != "" {
					plainKeys[clean] = true
				}
			}
		}
		flat := make(map[string]string, len(fields))
		for k, rawVal := range fields {
			isDollar := strings.HasPrefix(k, "$")
			cleanKey := strings.TrimSpace(strings.TrimPrefix(k, "$"))
			if cleanKey == "" || (isDollar && plainKeys[cleanKey]) {
				continue
			}
			val := rawVal
			if m, ok := rawVal.(map[string]any); ok {
				if inner, has := m["value"]; has {
					val = inner
				}
			}
			if val == nil {
				continue
			}
			txt := strings.TrimSpace(toStringJS(val))
			if txt == "" {
				continue
			}
			if _, exists := flat[cleanKey]; !exists || !isDollar {
				flat[cleanKey] = txt
			}
		}
		keys := make([]string, 0, len(flat))
		for k := range flat {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var lines []string
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("- %s: %s", k, flat[k]))
		}
		if len(lines) > 0 {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			if name := strings.TrimSpace(ev.FormName); name != "" {
				b.WriteString("Form (")
				b.WriteString(name)
				b.WriteString("):\n")
			}
			b.WriteString(strings.Join(lines, "\n"))
		}
	}
	if ev.Params != nil {
		if ctxVal, ok := ev.Params["context"]; ok && ctxVal != nil {
			if raw, err := json.Marshal(ctxVal); err == nil {
				ctxStr := strings.TrimSpace(string(raw))
				if ctxStr != "" && ctxStr != `""` && ctxStr != "null" && ctxStr != "{}" && ctxStr != "[]" {
					if b.Len() > 0 {
						b.WriteString("\n\n")
					}
					b.WriteString("Context: ")
					b.WriteString(ctxStr)
				}
			}
		}
	}
	return strings.TrimSpace(b.String())
}
