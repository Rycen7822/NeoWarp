package openui

import (
	"context"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	headlessQueryTimeout       = 5 * time.Second
	headlessForcedQueryTimeout = 8 * time.Second
	headlessMaxBackoffSeconds  = 30
	headlessMaxToolCallRecords = 256
)

type headlessQuerySlot struct {
	result      any
	loaded      bool
	failed      bool
	loading     bool
	hasError    bool
	errDiag     Diagnostic
	lastArg     string
	defSig      string
	epoch       uint64
	cancel      context.CancelFunc
	status      string
	updatedAt   string
	updatedTime time.Time
	errCount    int
	idleSince   time.Time
}

// HeadlessRuntime executes OpenUI state, queries, mutations, and actions without UI dependencies.
type HeadlessRuntime struct {
	mu             sync.RWMutex
	doc            *Document
	state          map[string]any
	defaults       map[string]any
	userTouched    map[string]bool
	formFields     map[string]map[string]FormFieldValue
	pageFields     map[string]FormFieldValue
	formBindings   map[string]map[string]string
	pageBindings   map[string]string
	queries        map[string]*headlessQuerySlot
	nextQueryEpoch uint64
	globalEpoch    uint64
	mutResults     map[string]MutationResult
	sourceText     string
	tools          ToolHandlerCtx
	policy         LivePolicy
	toolCalls      []ToolCallRecord
	livePaused     bool
	rev            atomic.Uint64
	docRev         atomic.Uint64
	queryRev       atomic.Uint64
}

func NewHeadlessRuntime(tools ToolHandler) *HeadlessRuntime {
	return NewHeadlessRuntimeCtx(WrapToolHandler(tools))
}

func NewHeadlessRuntimeCtx(tools ToolHandlerCtx) *HeadlessRuntime {
	rt := &HeadlessRuntime{
		state:        make(map[string]any),
		defaults:     make(map[string]any),
		userTouched:  make(map[string]bool),
		formFields:   make(map[string]map[string]FormFieldValue),
		pageFields:   make(map[string]FormFieldValue),
		formBindings: make(map[string]map[string]string),
		pageBindings: make(map[string]string),
		queries:      make(map[string]*headlessQuerySlot),
		mutResults:   make(map[string]MutationResult),
		tools:        tools,
		policy:       DefaultLivePolicy(),
	}
	rt.rev.Store(1)
	rt.docRev.Store(1)
	rt.queryRev.Store(1)
	return rt
}

func (rt *HeadlessRuntime) ReadState(name string) (any, bool) {
	if rt == nil {
		return nil, false
	}
	rt.mu.RLock()
	val, ok := rt.state[name]
	rt.mu.RUnlock()
	return val, ok
}

func (rt *HeadlessRuntime) ReadQuery(name string) (any, bool) {
	if rt == nil {
		return nil, false
	}
	rt.mu.RLock()
	slot := rt.queries[name]
	if slot != nil && slot.loaded {
		res := slot.result
		rt.mu.RUnlock()
		return res, true
	}
	rt.mu.RUnlock()
	return nil, false
}

func (rt *HeadlessRuntime) ReadMutation(name string) (string, any, any, bool) {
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

func (rt *HeadlessRuntime) SetToolHandler(fn ToolHandler) {
	rt.SetToolHandlerCtx(WrapToolHandler(fn))
}

func (rt *HeadlessRuntime) SetToolHandlerCtx(fn ToolHandlerCtx) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.tools = fn
	rt.mu.Unlock()
}

func (rt *HeadlessRuntime) SetPolicy(p LivePolicy) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.policy = p.Normalize()
	rt.mu.Unlock()
}

func (rt *HeadlessRuntime) Policy() LivePolicy {
	if rt == nil {
		return DefaultLivePolicy()
	}
	rt.mu.RLock()
	p := rt.policy
	rt.mu.RUnlock()
	return p.Normalize()
}

func (rt *HeadlessRuntime) SetLivePaused(paused bool) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	changed := rt.livePaused != paused
	rt.livePaused = paused
	rt.mu.Unlock()
	if changed {
		rt.rev.Add(1)
	}
}

func (rt *HeadlessRuntime) IsLivePaused() bool {
	if rt == nil {
		return false
	}
	rt.mu.RLock()
	p := rt.livePaused
	rt.mu.RUnlock()
	return p
}

func (rt *HeadlessRuntime) SetSourceText(src string) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.sourceText = src
	rt.mu.Unlock()
}

func (rt *HeadlessRuntime) SourceText() string {
	if rt == nil {
		return ""
	}
	rt.mu.RLock()
	s := rt.sourceText
	rt.mu.RUnlock()
	return s
}

func (rt *HeadlessRuntime) Revision() uint64 {
	if rt == nil {
		return 0
	}
	return rt.rev.Load()
}

func (rt *HeadlessRuntime) DocRevision() uint64 {
	if rt == nil {
		return 0
	}
	return rt.docRev.Load()
}

func (rt *HeadlessRuntime) QueryRevision() uint64 {
	if rt == nil {
		return 0
	}
	return rt.queryRev.Load()
}

func (rt *HeadlessRuntime) CurrentDocument() *Document {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.doc
}

func (rt *HeadlessRuntime) CancelInFlight() {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.globalEpoch++
	var cancels []context.CancelFunc
	for _, slot := range rt.queries {
		if slot == nil {
			continue
		}
		rt.nextQueryEpoch++
		slot.epoch = rt.nextQueryEpoch
		slot.loading = false
		if slot.cancel != nil {
			cancels = append(cancels, slot.cancel)
			slot.cancel = nil
		}
	}
	rt.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (rt *HeadlessRuntime) GetState(stateVar string) any {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	val := rt.state[stateVar]
	rt.mu.RUnlock()
	return val
}

func (rt *HeadlessRuntime) SetState(stateVar string, val any) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.state[stateVar] = val
	rt.userTouched[stateVar] = true
	rt.mu.Unlock()
	rt.rev.Add(1)
	rt.runQueriesIfNeeded()
}

func (rt *HeadlessRuntime) SyncState(values map[string]any) bool {
	if rt == nil || len(values) == 0 {
		return false
	}
	changed := false
	rt.mu.Lock()
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if !strings.HasPrefix(k, "$") || len(k) < 2 {
			continue
		}
		val := CloneSnapshotValue(values[k])
		cur, exists := rt.state[k]
		if !exists || !reflect.DeepEqual(cur, val) {
			rt.state[k] = val
			changed = true
		}
	}
	hasQueries := rt.doc != nil && !rt.doc.Streaming && len(rt.doc.Queries) > 0
	rt.mu.Unlock()
	if !changed {
		return false
	}
	rt.rev.Add(1)
	if hasQueries {
		rt.runQueriesIfNeeded()
	}
	return true
}

func (rt *HeadlessRuntime) ResetState(vars ...string) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	for _, name := range vars {
		def := rt.defaults[name]
		rt.state[name] = def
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
	}
	rt.mu.Unlock()
	rt.rev.Add(1)
	rt.runQueriesIfNeeded()
}

func (rt *HeadlessRuntime) StateSnapshot() map[string]any {
	if rt == nil {
		return map[string]any{}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make(map[string]any, len(rt.state))
	for k, v := range rt.state {
		out[k] = CloneSnapshotValue(v)
	}
	return out
}

func (rt *HeadlessRuntime) ExistingFormFieldValue(formName, fieldName string) (any, bool) {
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

func (rt *HeadlessRuntime) SeedFormField(formName, fieldName string, val any, componentType, boundVar string) {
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

func (rt *HeadlessRuntime) SetFormField(formName, fieldName string, val any, componentType string) {
	if rt == nil {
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
	rt.rev.Add(1)
}

func (rt *HeadlessRuntime) FormStateSnapshot(formName string) map[string]any {
	if rt == nil {
		return map[string]any{}
	}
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
			if v, ok := rt.state[boundVar]; ok && v != nil {
				fields[fieldName] = map[string]any{"value": v, "componentType": "input"}
			}
		}
		out[formName] = fields
		return out
	}
	for k, v := range rt.state {
		out[k] = v
	}
	if len(rt.formFields) > 0 {
		for _, fn := range slices.Sorted(maps.Keys(rt.formFields)) {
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

func (rt *HeadlessRuntime) ToolCalls() []ToolCallRecord {
	if rt == nil {
		return []ToolCallRecord{}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if len(rt.toolCalls) == 0 {
		return []ToolCallRecord{}
	}
	return slices.Clone(rt.toolCalls)
}

func (rt *HeadlessRuntime) recordToolCallLocked(tool string, args map[string]any) {
	rec := ToolCallRecord{Tool: tool, Args: args}
	if n := len(rt.toolCalls); n > 0 {
		last := rt.toolCalls[n-1]
		if last.Tool == rec.Tool && fmt.Sprintf("%v", last.Args) == fmt.Sprintf("%v", rec.Args) {
			return
		}
	}
	if len(rt.toolCalls) >= headlessMaxToolCallRecords {
		copy(rt.toolCalls, rt.toolCalls[1:])
		rt.toolCalls[len(rt.toolCalls)-1] = rec
		return
	}
	rt.toolCalls = append(rt.toolCalls, rec)
}

func (rt *HeadlessRuntime) querySlotLocked(id string) *headlessQuerySlot {
	if rt.queries == nil {
		rt.queries = make(map[string]*headlessQuerySlot)
	}
	slot := rt.queries[id]
	if slot == nil {
		slot = &headlessQuerySlot{}
		rt.queries[id] = slot
	}
	return slot
}

// SyncDocument binds doc defaults without overwriting user-edited $state and runs queries when complete.
func (rt *HeadlessRuntime) SyncDocument(doc *Document) {
	if rt == nil || doc == nil {
		return
	}
	var staleCancels []context.CancelFunc
	rt.mu.Lock()
	rt.doc = doc
	if !doc.Streaming {
		for id, slot := range rt.queries {
			qd := doc.Queries[id]
			if qd == nil || (slot.defSig != "" && slot.defSig != QueryDefSignature(qd)) {
				if slot.cancel != nil {
					staleCancels = append(staleCancels, slot.cancel)
					slot.cancel = nil
				}
				delete(rt.queries, id)
			}
		}
	}
	var ctxState map[string]any
	if strings.TrimSpace(doc.ContextJSON) != "" {
		ctxState = ExtractContextStateMap(doc.ContextJSON)
	}
	for k, def := range doc.StateDefaults {
		rt.defaults[k] = def
		if _, overridden := ctxState[k]; overridden {
			continue
		}
		if _, exists := rt.state[k]; !exists || !rt.userTouched[k] {
			rt.state[k] = def
		}
	}
	for k, val := range ctxState {
		if rt.userTouched[k] {
			continue
		}
		rt.state[k] = val
	}
	rt.mu.Unlock()
	for _, fn := range staleCancels {
		fn()
	}
	rt.docRev.Add(1)
	rt.rev.Add(1)
	if !doc.Streaming {
		rt.runQueriesIfNeeded()
	}
}

// EvaluateCurrent re-evaluates the synced document against live state, queries, and mutations.
func (rt *HeadlessRuntime) EvaluateCurrent() *Document {
	if rt == nil {
		return nil
	}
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

func (rt *HeadlessRuntime) ApplyOpenUIContext(rawOrJSON string) bool {
	if rt == nil {
		return false
	}
	stateMap := ExtractContextStateMap(rawOrJSON)
	if len(stateMap) == 0 {
		return false
	}
	rt.mu.Lock()
	for _, k := range slices.Sorted(maps.Keys(stateMap)) {
		rt.state[k] = stateMap[k]
		rt.userTouched[k] = true
	}
	rt.mu.Unlock()
	rt.rev.Add(1)
	rt.runQueriesIfNeeded()
	return true
}

func (rt *HeadlessRuntime) applyQueryOutcomeLocked(name, toolName, sig string, res any, err error) bool {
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
	status, updatedAt := InspectLiveResult(res)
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

func (rt *HeadlessRuntime) execQuery(doc *Document, tools ToolHandlerCtx, name string, qd *QueryDef, force, userForced bool) (bool, bool) {
	toolName, argsMap := EvalToolTarget(doc, rt, name, qd.ToolExpr, qd.ArgsExpr)
	sig := toolName + ":" + fmt.Sprintf("%v", argsMap)
	defSig := QueryDefSignature(qd)
	rt.mu.Lock()
	slot := rt.querySlotLocked(name)
	if !force && (slot.loaded || slot.failed) && slot.lastArg == sig {
		rt.mu.Unlock()
		return false, false
	}
	prevCancel := slot.cancel
	rt.nextQueryEpoch++
	slot.epoch = rt.nextQueryEpoch
	epoch := slot.epoch
	gEpoch := rt.globalEpoch
	slot.defSig = defSig
	slot.loading = true
	execTimeout := headlessQueryTimeout
	if userForced {
		execTimeout = headlessForcedQueryTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	if userForced {
		ctx = WithForcedRefresh(ctx)
	}
	slot.cancel = cancel
	rt.recordToolCallLocked(toolName, argsMap)
	rt.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	res, err := tools(ctx, toolName, CloneToolArgs(argsMap))
	cancel()

	rt.mu.Lock()
	cur := rt.queries[name]
	if rt.globalEpoch != gEpoch || cur == nil || cur.epoch != epoch {
		rt.mu.Unlock()
		return false, false
	}
	cur.loading = false
	cur.cancel = nil
	succeeded := rt.applyQueryOutcomeLocked(name, toolName, sig, res, err)
	rt.mu.Unlock()
	return true, succeeded
}

func (rt *HeadlessRuntime) evalQueryRefreshSeconds(doc *Document, id string, qd *QueryDef) float64 {
	if qd == nil {
		return 0
	}
	if qd.RefreshExpr != nil && doc != nil && rt != nil {
		ev := newDocEvalContext(doc, rt, false, nil)
		return toNumber(ev.evalExpr(qd.RefreshExpr, id, false))
	}
	return qd.RefreshSeconds
}

func (rt *HeadlessRuntime) isPollingQuery(doc *Document, id string, qd *QueryDef) bool {
	return IsPositiveRefresh(rt.evalQueryRefreshSeconds(doc, id, qd))
}

func (rt *HeadlessRuntime) orderedPollingQueryIDs(doc *Document) ([]string, map[string]float64) {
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
		if !IsPositiveRefresh(sec) {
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
			if !seen[id] {
				add(id)
			}
		}
	}
	return out, raw
}

func (rt *HeadlessRuntime) effectiveRefreshSecondsLocked(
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
	if !IsPositiveRefresh(rawRefresh) {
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
		capSec := max(headlessMaxBackoffSeconds, base)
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
		if !idleSince.IsZero() && nowFunc().Sub(idleSince) >= time.Duration(p.IdleSlowdownSeconds)*time.Second {
			slow = max(15, base*4)
		}
		if slow > sec {
			sec = slow
		}
	}
	return sec, true
}

func (rt *HeadlessRuntime) EffectiveRefreshSeconds(id string, policy LivePolicy) (int, bool) {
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

func (rt *HeadlessRuntime) LiveSummary(policy LivePolicy) LiveQuerySummary {
	if rt == nil {
		return LiveQuerySummary{Status: "idle"}
	}
	p := policy.Normalize()
	paused := rt.IsLivePaused()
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
		if updatedAt != "" && (lastUpdated == "" || !updatedTime.Before(lastTime)) {
			lastUpdated = updatedAt
			lastTime = updatedTime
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

func (rt *HeadlessRuntime) QueryLoading() []string {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	var out []string
	for id, slot := range rt.queries {
		if slot != nil && slot.loading {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (rt *HeadlessRuntime) QueryErrors() map[string]Diagnostic {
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

func (rt *HeadlessRuntime) QueryErrorList() []Diagnostic {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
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

func (rt *HeadlessRuntime) RefreshScheduleSeconds() map[string]float64 {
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
		if IsPositiveRefresh(sec) {
			out[id] = sec
		}
	}
	return out
}

func (rt *HeadlessRuntime) queryBlockedByDep(queryID string, deps []string, blocked map[string]bool) bool {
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

func (rt *HeadlessRuntime) RefreshQuery(id string) bool {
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
	if !ok || qd == nil || rt.queryBlockedByDep(id, CollectQueryDeps(doc, qd), nil) {
		return false
	}
	ran, succeeded := rt.execQuery(doc, tools, id, qd, true, true)
	if ran {
		rt.queryRev.Add(1)
		rt.rev.Add(1)
	}
	return succeeded
}

func (rt *HeadlessRuntime) RefreshDueQueries(ids ...string) bool {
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
	order, depsByQuery := TopoOrderQueries(doc)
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
		rt.queryRev.Add(1)
		rt.rev.Add(1)
	}
	return anyRan
}

func (rt *HeadlessRuntime) runQueriesIfNeeded() {
	paused := rt.IsLivePaused()
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil || len(doc.Queries) == 0 {
		return
	}
	order, depsByQuery := TopoOrderQueries(doc)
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
		rt.queryRev.Add(1)
		rt.rev.Add(1)
	}
}

func (rt *HeadlessRuntime) evalStepExpr(expr Expr, locals map[string]any) (any, bool) {
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return nil, false
	}
	return newDocEvalContext(doc, rt, false, locals).evalValue(expr, ""), true
}

func (rt *HeadlessRuntime) evalActionStepArgs(step ActionStep) []any {
	if len(step.RawExprs) == 0 {
		return step.Args
	}
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return step.Args
	}
	ev := newDocEvalContext(doc, rt, false, step.locals)
	out := make([]any, len(step.RawExprs))
	for i, ex := range step.RawExprs {
		out[i] = ev.evalValue(ex, "")
	}
	return out
}

func (rt *HeadlessRuntime) runStatementTarget(target string) bool {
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
		rt.queryRev.Add(1)
		rt.rev.Add(1)
		return true
	}
	md, isM := doc.Mutations[target]
	if !isM {
		return true
	}
	if tools == nil {
		rt.mu.Lock()
		rt.mutResults[target] = MutationResult{Status: "error", ErrMsg: "tool not found"}
		rt.mu.Unlock()
		rt.queryRev.Add(1)
		rt.rev.Add(1)
		return false
	}
	toolName, argsMap := EvalToolTarget(doc, rt, target, md.ToolExpr, md.ArgsExpr)
	rt.mu.Lock()
	rt.recordToolCallLocked(toolName, argsMap)
	rt.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), headlessQueryTimeout)
	res, err := tools(ctx, toolName, CloneToolArgs(argsMap))
	cancel()
	rt.mu.Lock()
	if err != nil {
		rt.mutResults[target] = MutationResult{Status: "error", ErrMsg: err.Error()}
		rt.mu.Unlock()
		rt.queryRev.Add(1)
		rt.rev.Add(1)
		return false
	}
	rt.mutResults[target] = MutationResult{Status: "success", Data: res}
	rt.mu.Unlock()
	rt.queryRev.Add(1)
	rt.rev.Add(1)
	return true
}

// DispatchAction executes plan steps sequentially and forwards host actions to onEvent.
func (rt *HeadlessRuntime) DispatchAction(plan *ActionPlan, formName string, onEvent func(ActionEvent)) {
	if rt == nil || plan == nil {
		return
	}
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
	for _, step := range plan.Actions {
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
			if safeURL, allowed := SafeOpenURL(u); allowed {
				emit("open_url", "", map[string]any{"url": safeURL})
			}
		case "CopyToClipboard":
			rt.mu.RLock()
			doc := rt.doc
			rt.mu.RUnlock()
			if doc != nil && doc.Library != nil {
				if spec, ok := doc.Library.LookupAction(step.Action); ok {
					if params, valid := BuildCustomActionParams(spec, rt.evalActionStepArgs(step)); valid {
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
			if params, valid := BuildCustomActionParams(spec, rt.evalActionStepArgs(step)); valid {
				emit(spec.Name, "", params)
			}
		}
	}
}
