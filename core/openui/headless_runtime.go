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
	maxQueryBackoffSeconds     = 30
	MaxToolCallRecords         = 256
)

type QuerySlot struct {
	Result      any
	Loaded      bool
	Failed      bool
	Loading     bool
	HasError    bool
	ErrDiag     Diagnostic
	LastArg     string
	DefSig      string
	Epoch       uint64
	Cancel      context.CancelFunc
	Status      string
	UpdatedAt   string
	UpdatedTime time.Time
	ErrCount    int
	IdleSince   time.Time
}

func (slot *QuerySlot) ApplyOutcome(name, toolName, sig string, res any, err error) bool {
	slot.LastArg = sig
	if err != nil {
		slot.Failed = true
		slot.ErrCount++
		slot.Status = "error"
		slot.IdleSince = time.Time{}
		slot.HasError = true
		slot.ErrDiag = Diagnostic{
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
	slot.Result = res
	slot.Loaded = true
	slot.Failed = false
	status, updatedAt := InspectLiveResult(res)
	slot.Status = status
	if status == "error" {
		slot.ErrCount++
		errMsg := "query reported error status"
		if m, ok := res.(map[string]any); ok {
			if rawErr, ok := m["error"].(string); ok && strings.TrimSpace(rawErr) != "" {
				errMsg = strings.TrimSpace(rawErr)
			}
		}
		slot.HasError = true
		slot.ErrDiag = Diagnostic{
			Source:      "query",
			Code:        "tool-error",
			StatementID: name,
			Component:   "Query",
			ToolName:    toolName,
			Message:     errMsg,
		}
	} else {
		slot.ErrCount = 0
		slot.HasError = false
		slot.ErrDiag = Diagnostic{}
	}
	if updatedAt == "" {
		updatedAt = now.Format("15:04:05")
	}
	slot.UpdatedAt = updatedAt
	slot.UpdatedTime = now
	if status == "idle" {
		if slot.IdleSince.IsZero() {
			slot.IdleSince = now
		}
	} else {
		slot.IdleSince = time.Time{}
	}
	return true
}

func EvalQueryRefreshSeconds(doc *Document, state EvalStateProvider, id string, qd *QueryDef) float64 {
	if qd == nil {
		return 0
	}
	if qd.RefreshExpr != nil && doc != nil && state != nil {
		ev := newDocEvalContext(doc, state, false, nil)
		return toNumber(ev.evalExpr(qd.RefreshExpr, id, false))
	}
	return qd.RefreshSeconds
}

func OrderedPollingQueryIDs(doc *Document, state EvalStateProvider) ([]string, map[string]float64) {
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
		sec := EvalQueryRefreshSeconds(doc, state, id, qd)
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

func EffectiveQueryRefreshSeconds(
	id string,
	rawRefresh float64,
	pollingIDs []string,
	p LivePolicy,
	slot *QuerySlot,
	ensureSlot func() *QuerySlot,
) (int, bool) {
	if !IsPositiveRefresh(rawRefresh) {
		if ensureSlot != nil && slot != nil && slot.HasError && slot.ErrDiag.Code == "polling-limit-exceeded" {
			slot.HasError = false
			slot.ErrDiag = Diagnostic{}
		}
		return 0, false
	}
	rank := slices.Index(pollingIDs, id)
	if rank < 0 {
		return 0, false
	}
	if rank >= p.MaxPollingQueries {
		if ensureSlot != nil {
			s := ensureSlot()
			s.HasError = true
			s.ErrDiag = Diagnostic{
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
	if ensureSlot != nil && slot != nil && slot.HasError && slot.ErrDiag.Code == "polling-limit-exceeded" {
		slot.HasError = false
		slot.ErrDiag = Diagnostic{}
	}
	status := ""
	errCount := 0
	var idleSince time.Time
	if slot != nil {
		status = slot.Status
		errCount = slot.ErrCount
		idleSince = slot.IdleSince
	}
	if p.AutoPauseInactive && status == "finished" {
		return 0, false
	}
	rawSec := min(rawRefresh, 86400)
	base := max(int(math.Ceil(rawSec)), p.MinRefreshSeconds)
	sec := base
	if errCount > 0 {
		capSec := max(maxQueryBackoffSeconds, base)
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

func AggregateLiveSummary[S any](
	pollingIDs []string,
	rawSecs map[string]float64,
	p LivePolicy,
	paused bool,
	queries map[string]*S,
	slotOf func(*S) *QuerySlot,
) LiveQuerySummary {
	if len(pollingIDs) == 0 {
		return LiveQuerySummary{Status: "idle", Paused: paused}
	}
	limit := min(len(pollingIDs), p.MaxPollingQueries)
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
		var slot *QuerySlot
		if raw := queries[id]; raw != nil {
			slot = slotOf(raw)
		}
		if secs, ok := EffectiveQueryRefreshSeconds(id, rawSecs[id], pollingIDs, p, slot, nil); ok {
			activeCount++
			if intervalSec == 0 || secs < intervalSec {
				intervalSec = secs
			}
		}
		status := ""
		failed := false
		errCnt := 0
		updatedAt := ""
		var updatedTime time.Time
		if slot != nil {
			status = slot.Status
			failed = slot.Failed
			errCnt = slot.ErrCount
			updatedAt = slot.UpdatedAt
			updatedTime = slot.UpdatedTime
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

func RecordToolCall(calls []ToolCallRecord, tool string, args map[string]any) []ToolCallRecord {
	rec := ToolCallRecord{Tool: tool, Args: args}
	if n := len(calls); n > 0 {
		last := calls[n-1]
		if last.Tool == rec.Tool && fmt.Sprintf("%v", last.Args) == fmt.Sprintf("%v", rec.Args) {
			return calls
		}
	}
	if len(calls) >= MaxToolCallRecords {
		copy(calls, calls[1:])
		calls[len(calls)-1] = rec
		return calls
	}
	return append(calls, rec)
}

func CollectLoadingQueries[S any](queries map[string]*S, slotOf func(*S) *QuerySlot) []string {
	var out []string
	for id, raw := range queries {
		if raw == nil {
			continue
		}
		if slot := slotOf(raw); slot != nil && slot.Loading {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func CollectQueryDiagnostics[S any](queries map[string]*S, slotOf func(*S) *QuerySlot) (map[string]Diagnostic, []Diagnostic) {
	byID := make(map[string]Diagnostic)
	var ids []string
	for id, raw := range queries {
		if raw == nil {
			continue
		}
		if slot := slotOf(raw); slot != nil && slot.HasError {
			byID[id] = slot.ErrDiag
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return byID, nil
	}
	slices.Sort(ids)
	list := make([]Diagnostic, 0, len(ids))
	for _, id := range ids {
		list = append(list, byID[id])
	}
	return byID, list
}

func querySlotIdentity(s *QuerySlot) *QuerySlot { return s }

// FormStore holds form/page field values and state bindings; callers synchronize with their own mutex.
type FormStore struct {
	formFields   map[string]map[string]FormFieldValue
	pageFields   map[string]FormFieldValue
	formBindings map[string]map[string]string
	pageBindings map[string]string
}

func NewFormStore() FormStore {
	return FormStore{
		formFields:   make(map[string]map[string]FormFieldValue),
		pageFields:   make(map[string]FormFieldValue),
		formBindings: make(map[string]map[string]string),
		pageBindings: make(map[string]string),
	}
}

func (fs *FormStore) ExistingValue(formName, fieldName string) (any, bool) {
	if strings.TrimSpace(fieldName) == "" {
		return nil, false
	}
	if formName == "" {
		if fv, ok := fs.pageFields[fieldName]; ok {
			return fv.Value, true
		}
		return nil, false
	}
	if fields := fs.formFields[formName]; fields != nil {
		if fv, ok := fields[fieldName]; ok {
			return fv.Value, true
		}
	}
	return nil, false
}

func (fs *FormStore) Seed(formName, fieldName string, val any, componentType, boundVar string) {
	if strings.TrimSpace(fieldName) == "" {
		return
	}
	if componentType == "" {
		componentType = "input"
	}
	if formName == "" {
		if fs.pageFields == nil {
			fs.pageFields = make(map[string]FormFieldValue)
		}
		if boundVar != "" {
			if fs.pageBindings == nil {
				fs.pageBindings = make(map[string]string)
			}
			fs.pageBindings[fieldName] = boundVar
		}
		if _, exists := fs.pageFields[fieldName]; !exists || boundVar != "" {
			fs.pageFields[fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
		}
		return
	}
	if fs.formFields == nil {
		fs.formFields = make(map[string]map[string]FormFieldValue)
	}
	if fs.formFields[formName] == nil {
		fs.formFields[formName] = make(map[string]FormFieldValue)
	}
	if boundVar != "" {
		if fs.formBindings == nil {
			fs.formBindings = make(map[string]map[string]string)
		}
		if fs.formBindings[formName] == nil {
			fs.formBindings[formName] = make(map[string]string)
		}
		fs.formBindings[formName][fieldName] = boundVar
	}
	if _, exists := fs.formFields[formName][fieldName]; !exists || boundVar != "" {
		fs.formFields[formName][fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
	}
}

func (fs *FormStore) Set(formName, fieldName string, val any, componentType string) {
	if componentType == "" {
		componentType = "input"
	}
	if formName == "" {
		if fs.pageFields == nil {
			fs.pageFields = make(map[string]FormFieldValue)
		}
		fs.pageFields[fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
		return
	}
	if fs.formFields == nil {
		fs.formFields = make(map[string]map[string]FormFieldValue)
	}
	if fs.formFields[formName] == nil {
		fs.formFields[formName] = make(map[string]FormFieldValue)
	}
	fs.formFields[formName][fieldName] = FormFieldValue{Value: val, ComponentType: componentType}
}

func (fs *FormStore) ResetBoundVar(stateVar string, def any) {
	plainName := strings.TrimPrefix(stateVar, "$")
	for formName, fields := range fs.formFields {
		bindings := fs.formBindings[formName]
		for fieldName, fv := range fields {
			if (bindings != nil && bindings[fieldName] == stateVar) || fieldName == plainName {
				if def == nil {
					delete(fields, fieldName)
				} else {
					fv.Value = def
					fields[fieldName] = fv
				}
			}
		}
	}
	for fieldName, fv := range fs.pageFields {
		if fs.pageBindings[fieldName] == stateVar || fieldName == plainName {
			if def == nil {
				delete(fs.pageFields, fieldName)
			} else {
				fv.Value = def
				fs.pageFields[fieldName] = fv
			}
		}
	}
}

func (fs *FormStore) Snapshot(
	formName string,
	readState func(string) (any, bool),
	visitState func(func(string, any)),
) map[string]any {
	out := make(map[string]any)
	if formName != "" {
		fields := make(map[string]any)
		for k, fv := range fs.formFields[formName] {
			fields[k] = map[string]any{"value": fv.Value, "componentType": fv.ComponentType}
		}
		for fieldName, boundVar := range fs.formBindings[formName] {
			if _, exists := fields[fieldName]; exists {
				continue
			}
			if readState != nil {
				if v, ok := readState(boundVar); ok && v != nil {
					fields[fieldName] = map[string]any{"value": v, "componentType": "input"}
				}
			}
		}
		out[formName] = fields
		return out
	}
	if visitState != nil {
		visitState(func(k string, v any) {
			out[k] = v
		})
	}
	for _, fn := range slices.Sorted(maps.Keys(fs.formFields)) {
		for k, fv := range fs.formFields[fn] {
			if _, exists := fs.pageFields[k]; exists {
				continue
			}
			out[k] = map[string]any{"value": fv.Value, "componentType": fv.ComponentType}
		}
	}
	for k, fv := range fs.pageFields {
		out[k] = map[string]any{"value": fv.Value, "componentType": fv.ComponentType}
	}
	return out
}

func (fs *FormStore) ExportNamedForms() map[string]map[string]FormFieldValue {
	if len(fs.formFields) == 0 {
		return nil
	}
	namedForms := make(map[string]map[string]FormFieldValue, len(fs.formFields))
	for fn, fields := range fs.formFields {
		if len(fields) == 0 {
			continue
		}
		cp := make(map[string]FormFieldValue, len(fields))
		for k, fv := range fields {
			cp[k] = FormFieldValue{
				Value:         CloneSnapshotValue(fv.Value),
				ComponentType: fv.ComponentType,
			}
		}
		namedForms[fn] = cp
	}
	if len(namedForms) == 0 {
		return nil
	}
	return namedForms
}

func (fs *FormStore) ImportSnapshot(namedForms map[string]map[string]FormFieldValue, formState map[string]any) {
	namedFieldKeys := make(map[string]bool)
	for fn, fields := range namedForms {
		if fn == "" || len(fields) == 0 {
			continue
		}
		if fs.formFields == nil {
			fs.formFields = make(map[string]map[string]FormFieldValue)
		}
		if fs.formFields[fn] == nil {
			fs.formFields[fn] = make(map[string]FormFieldValue, len(fields))
		}
		for k, fv := range fields {
			if strings.TrimSpace(k) == "" {
				continue
			}
			ct := fv.ComponentType
			if ct == "" {
				ct = "input"
			}
			fs.formFields[fn][k] = FormFieldValue{
				Value:         CloneSnapshotValue(fv.Value),
				ComponentType: ct,
			}
			namedFieldKeys[k] = true
		}
	}
	for k, raw := range formState {
		if strings.TrimSpace(k) == "" || strings.HasPrefix(k, "$") || namedFieldKeys[k] {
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
		if fs.pageFields == nil {
			fs.pageFields = make(map[string]FormFieldValue)
		}
		fs.pageFields[k] = FormFieldValue{
			Value:         CloneSnapshotValue(val),
			ComponentType: ct,
		}
	}
}

// HeadlessRuntime executes OpenUI state, queries, mutations, and actions without UI dependencies.
type HeadlessRuntime struct {
	mu             sync.RWMutex
	doc            *Document
	state          map[string]any
	defaults       map[string]any
	userTouched    map[string]bool
	forms          FormStore
	queries        map[string]*QuerySlot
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
		state:       make(map[string]any),
		defaults:    make(map[string]any),
		userTouched: make(map[string]bool),
		forms:       NewFormStore(),
		queries:     make(map[string]*QuerySlot),
		mutResults:  make(map[string]MutationResult),
		tools:       tools,
		policy:      DefaultLivePolicy(),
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
	if slot != nil && slot.Loaded {
		res := slot.Result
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
		slot.Epoch = rt.nextQueryEpoch
		slot.Loading = false
		if slot.Cancel != nil {
			cancels = append(cancels, slot.Cancel)
			slot.Cancel = nil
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
		rt.forms.ResetBoundVar(name, def)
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
	if rt == nil {
		return nil, false
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.forms.ExistingValue(formName, fieldName)
}

func (rt *HeadlessRuntime) SeedFormField(formName, fieldName string, val any, componentType, boundVar string) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.forms.Seed(formName, fieldName, val, componentType, boundVar)
	rt.mu.Unlock()
}

func (rt *HeadlessRuntime) SetFormField(formName, fieldName string, val any, componentType string) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	rt.forms.Set(formName, fieldName, val, componentType)
	rt.mu.Unlock()
	rt.rev.Add(1)
}

func (rt *HeadlessRuntime) FormStateSnapshot(formName string) map[string]any {
	if rt == nil {
		return map[string]any{}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.forms.Snapshot(
		formName,
		func(k string) (any, bool) {
			v, ok := rt.state[k]
			return v, ok
		},
		func(fn func(string, any)) {
			for k, v := range rt.state {
				fn(k, v)
			}
		},
	)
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

func (rt *HeadlessRuntime) querySlotLocked(id string) *QuerySlot {
	if rt.queries == nil {
		rt.queries = make(map[string]*QuerySlot)
	}
	slot := rt.queries[id]
	if slot == nil {
		slot = &QuerySlot{}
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
			if qd == nil || (slot.DefSig != "" && slot.DefSig != QueryDefSignature(qd)) {
				if slot.Cancel != nil {
					staleCancels = append(staleCancels, slot.Cancel)
					slot.Cancel = nil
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

func (rt *HeadlessRuntime) execQuery(doc *Document, tools ToolHandlerCtx, name string, qd *QueryDef, force, userForced bool) (bool, bool) {
	toolName, argsMap := EvalToolTarget(doc, rt, name, qd.ToolExpr, qd.ArgsExpr)
	sig := toolName + ":" + fmt.Sprintf("%v", argsMap)
	defSig := QueryDefSignature(qd)
	rt.mu.Lock()
	slot := rt.querySlotLocked(name)
	if !force && (slot.Loaded || slot.Failed) && slot.LastArg == sig {
		rt.mu.Unlock()
		return false, false
	}
	prevCancel := slot.Cancel
	rt.nextQueryEpoch++
	slot.Epoch = rt.nextQueryEpoch
	epoch := slot.Epoch
	gEpoch := rt.globalEpoch
	slot.DefSig = defSig
	slot.Loading = true
	execTimeout := headlessQueryTimeout
	if userForced {
		execTimeout = headlessForcedQueryTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	if userForced {
		ctx = WithForcedRefresh(ctx)
	}
	slot.Cancel = cancel
	rt.toolCalls = RecordToolCall(rt.toolCalls, toolName, argsMap)
	rt.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	res, err := tools(ctx, toolName, CloneToolArgs(argsMap))
	cancel()

	rt.mu.Lock()
	cur := rt.queries[name]
	if rt.globalEpoch != gEpoch || cur == nil || cur.Epoch != epoch {
		rt.mu.Unlock()
		return false, false
	}
	cur.Loading = false
	cur.Cancel = nil
	succeeded := cur.ApplyOutcome(name, toolName, sig, res, err)
	rt.mu.Unlock()
	return true, succeeded
}

func (rt *HeadlessRuntime) isPollingQuery(doc *Document, id string, qd *QueryDef) bool {
	return IsPositiveRefresh(EvalQueryRefreshSeconds(doc, rt, id, qd))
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
	pollingIDs, rawSecs := OrderedPollingQueryIDs(doc, rt)
	rawRefresh := rawSecs[id]
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.doc != doc || len(doc.Queries) == 0 {
		return 0, false
	}
	return EffectiveQueryRefreshSeconds(id, rawRefresh, pollingIDs, p, rt.queries[id], func() *QuerySlot {
		return rt.querySlotLocked(id)
	})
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
	pollingIDs, rawSecs := OrderedPollingQueryIDs(doc, rt)
	if len(pollingIDs) == 0 {
		return LiveQuerySummary{Status: "idle", Paused: paused}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if rt.doc != doc {
		return LiveQuerySummary{Status: "idle", Paused: paused}
	}
	return AggregateLiveSummary(pollingIDs, rawSecs, p, paused, rt.queries, querySlotIdentity)
}

func (rt *HeadlessRuntime) QueryLoading() []string {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return CollectLoadingQueries(rt.queries, querySlotIdentity)
}

func (rt *HeadlessRuntime) QueryErrors() map[string]Diagnostic {
	if rt == nil {
		return map[string]Diagnostic{}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	byID, _ := CollectQueryDiagnostics(rt.queries, querySlotIdentity)
	return byID
}

func (rt *HeadlessRuntime) QueryErrorList() []Diagnostic {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	_, list := CollectQueryDiagnostics(rt.queries, querySlotIdentity)
	return list
}

func (rt *HeadlessRuntime) RefreshScheduleSeconds() map[string]float64 {
	if rt == nil {
		return map[string]float64{}
	}
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	_, raw := OrderedPollingQueryIDs(doc, rt)
	if raw == nil {
		return map[string]float64{}
	}
	return raw
}

func (rt *HeadlessRuntime) queryBlockedByDep(queryID string, deps []string, blocked map[string]bool) bool {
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
		ready := slot != nil && slot.Loaded && !slot.Failed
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
	rt.toolCalls = RecordToolCall(rt.toolCalls, toolName, argsMap)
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
	for _, step := range plan.Actions {
		if step.Action == "Run" {
			if len(step.Args) == 0 {
				continue
			}
			target, _ := step.Args[0].(string)
			if !rt.runStatementTarget(target) {
				return
			}
			continue
		}
		DispatchActionStep(rt, step, formName, onEvent)
	}
}
