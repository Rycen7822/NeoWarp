package openui

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/egoist/mygo/ui"
)

// ComponentNode is an evaluated, schema-validated OpenUI component instance.
type ComponentNode struct {
	Type        string
	StatementID string
	Props       map[string]any
	rawExpr     *CallExpr
	locals      map[string]any
}

// BindingRef represents a two-way $state binding on a bindable component prop.
type BindingRef struct {
	Var string
}

// ActionStep is one atomic action step inside an ActionPlan.
type ActionStep struct {
	Action   string
	Args     []any
	RawExprs []Expr
	locals   map[string]any
}

// ActionPlan is an ordered sequence of actions triggered by an interactive control.
type ActionPlan struct {
	Actions []ActionStep
}

// Diagnostic reports a non-crashing parser, validation, or runtime error.
type Diagnostic struct {
	Source      string `json:"source"`
	Code        string `json:"code"`
	StatementID string `json:"statementId,omitempty"`
	Component   string `json:"component,omitempty"`
	Path        string `json:"path,omitempty"`
	ToolName    string `json:"toolName,omitempty"`
	Severity    string `json:"severity,omitempty"`
	Message     string `json:"message"`
	Hint        string `json:"hint,omitempty"`
}

type QueryDef struct {
	ID             string
	ToolExpr       Expr
	ArgsExpr       Expr
	DefaultExpr    Expr
	RefreshSeconds float64
}

type MutationDef struct {
	ID       string
	ToolExpr Expr
	ArgsExpr Expr
}

// Document is the immutable result of parsing and evaluating an OpenUI program.
type Document struct {
	Library       *LibrarySpec
	Root          *ComponentNode
	EntryName     string
	Statements    map[string]*Statement
	Order         []string
	Queries       map[string]*QueryDef
	Mutations     map[string]*MutationDef
	StateDefaults map[string]any
	ContextJSON   string
	Errors        []Diagnostic
	Unresolved    []string
	Orphans       []string
	Incomplete    bool
	Streaming     bool
}

// FormFieldValue stores one form input's value and component type.
type FormFieldValue struct {
	Value         any    `json:"value"`
	ComponentType string `json:"componentType"`
}

// ActionEvent is the typed, host-handled event emitted by OpenUI actions.
// Renderers NEVER execute shell/network/URL side effects directly.
type ActionEvent struct {
	Type                 string         `json:"type"`
	HumanFriendlyMessage string         `json:"humanFriendlyMessage"`
	Params               map[string]any `json:"params,omitempty"`
	FormName             string         `json:"formName,omitempty"`
	FormState            map[string]any `json:"formState,omitempty"`
}

// ToolCallRecord logs a host tool invocation performed by a Query or Mutation.
type ToolCallRecord struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args"`
}

// ToolHandler executes a host-provided tool for Query or Mutation statements.
type ToolHandler func(tool string, args map[string]any) (any, error)

type mutationResult struct {
	status string
	data   any
	errMsg any
}

// Runtime holds live reactive $state signals, form scopes, and query/mutation
// results for an active OpenUI Document.
type Runtime struct {
	mu             sync.RWMutex
	doc            *Document
	signals        map[string]*ui.Signal[any]
	defaults       map[string]any
	userTouched    map[string]bool
	formFields     map[string]map[string]FormFieldValue
	pageFields     map[string]FormFieldValue
	formBindings   map[string]map[string]string
	pageBindings   map[string]string
	formValidators map[string]map[string]func() bool
	queryResults   map[string]any
	queryLoaded    map[string]bool
	queryFailed    map[string]bool
	queryLoading   map[string]bool
	queryErrors    map[string]Diagnostic
	queryLastArg   map[string]string
	mutResults     map[string]mutationResult
	tools          ToolHandler
	toolCalls      []ToolCallRecord
	rev            *ui.Signal[uint64]
	docRev         *ui.Signal[uint64]
	queryRev       *ui.Signal[uint64]
}

func NewRuntime(tools ToolHandler) *Runtime {
	return &Runtime{
		signals:        make(map[string]*ui.Signal[any]),
		defaults:       make(map[string]any),
		userTouched:    make(map[string]bool),
		formFields:     make(map[string]map[string]FormFieldValue),
		pageFields:     make(map[string]FormFieldValue),
		formBindings:   make(map[string]map[string]string),
		pageBindings:   make(map[string]string),
		formValidators: make(map[string]map[string]func() bool),
		queryResults:   make(map[string]any),
		queryLoaded:    make(map[string]bool),
		queryFailed:    make(map[string]bool),
		queryLoading:   make(map[string]bool),
		queryErrors:    make(map[string]Diagnostic),
		queryLastArg:   make(map[string]string),
		mutResults:     make(map[string]mutationResult),
		tools:          tools,
		rev:            ui.NewSignal[uint64](1),
		docRev:         ui.NewSignal[uint64](1),
		queryRev:       ui.NewSignal[uint64](1),
	}
}

func (rt *Runtime) SetToolHandler(fn ToolHandler) {
	rt.mu.Lock()
	rt.tools = fn
	rt.mu.Unlock()
}

// Revision returns a reactive signal bumped whenever state or query data changes.
func (rt *Runtime) Revision() ui.Reader[uint64] {
	return rt.rev
}

// DocRevision returns a reactive signal bumped only when SyncDocument binds a new document.
func (rt *Runtime) DocRevision() ui.Reader[uint64] {
	return rt.docRev
}

// QueryRevision returns a reactive signal bumped when query or mutation results update.
func (rt *Runtime) QueryRevision() ui.Reader[uint64] {
	return rt.queryRev
}

func (rt *Runtime) CurrentDocument() *Document {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.doc
}

// Signal returns the reactive *ui.Signal[any] backing stateVar (creating it on
// demand so bindings subscribe directly to individual $state keys).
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

// GetState reads stateVar without subscribing.
func (rt *Runtime) GetState(stateVar string) any {
	rt.mu.RLock()
	sig := rt.signals[stateVar]
	rt.mu.RUnlock()
	if sig == nil {
		return nil
	}
	return sig.Peek()
}

// SetState updates stateVar as a user/action write and re-runs dependent queries.
func (rt *Runtime) SetState(stateVar string, val any) {
	sig := rt.Signal(stateVar)
	rt.mu.Lock()
	rt.userTouched[stateVar] = true
	rt.mu.Unlock()
	sig.Set(val)
	rt.bumpRevision()
	rt.runQueriesIfNeeded()
}

// ResetState restores each named $state variable to its declared default and
// synchronizes or clears matching entries in formFields/pageFields so
// post-reset submits never resend stale pre-reset values.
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
		rt.Signal(name).Set(def)
	}
	rt.bumpRevision()
	rt.runQueriesIfNeeded()
}

// StateSnapshot returns a shallow copy of all live $state values.
func (rt *Runtime) StateSnapshot() map[string]any {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make(map[string]any, len(rt.signals))
	for k, sig := range rt.signals {
		out[k] = sig.Peek()
	}
	return out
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
	rt.mu.Lock()
	if rt.formValidators[formName] == nil {
		rt.formValidators[formName] = make(map[string]func() bool)
	}
	rt.formValidators[formName][fieldName] = fn
	rt.mu.Unlock()
	return func() {
		rt.mu.Lock()
		if m := rt.formValidators[formName]; m != nil {
			delete(m, fieldName)
		}
		rt.mu.Unlock()
	}
}

// ValidateForm runs all registered field validators for formName and returns
// true only when every field passes validation.
func (rt *Runtime) ValidateForm(formName string) bool {
	if rt == nil {
		return true
	}
	rt.mu.RLock()
	m := rt.formValidators[formName]
	fns := make([]func() bool, 0, len(m))
	for _, fn := range m {
		if fn != nil {
			fns = append(fns, fn)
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

// FormStateSnapshot builds the formState map attached to emitted ActionEvents.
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

// ToolCalls returns recorded host tool calls in invocation order (deduplicating
// consecutive identical calls per OpenUI 1.0 conformance rules).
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

func (rt *Runtime) applyDocumentDefaults(doc *Document, skipIfSame bool) ([]pendingDefault, bool) {
	var updates []pendingDefault
	rt.mu.Lock()
	if skipIfSame && rt.doc == doc {
		rt.mu.Unlock()
		return nil, false
	}
	rt.doc = doc
	for k, def := range doc.StateDefaults {
		rt.defaults[k] = def
		sig, exists := rt.signals[k]
		if !exists {
			rt.signals[k] = ui.NewSignalFunc[any](def, nil)
			continue
		}
		if !rt.userTouched[k] && !reflect.DeepEqual(sig.Peek(), def) {
			updates = append(updates, pendingDefault{sig: sig, val: def})
		}
	}
	if strings.TrimSpace(doc.ContextJSON) != "" {
		for k, val := range extractContextStateMap(doc.ContextJSON) {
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
	}
	rt.mu.Unlock()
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
	for _, u := range updates {
		u.sig.OwnedWrite().Set(u.val)
	}
}

// SyncDocument binds doc to the runtime, initializing unseen $state defaults
// without overwriting user-edited state, and runs queries once stream ends.
func (rt *Runtime) SyncDocument(doc *Document) {
	if rt == nil || doc == nil {
		return
	}
	updates, _ := rt.applyDocumentDefaults(doc, false)
	for _, u := range updates {
		u.sig.Set(u.val)
	}
	rt.docRev.Set(rt.docRev.Peek() + 1)
	rt.bumpRevision()
	if !doc.Streaming {
		rt.runQueriesIfNeeded()
	}
}

func (rt *Runtime) docMatchesLiveState(doc *Document) bool {
	if rt == nil || doc == nil || doc.Root == nil {
		return false
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if len(rt.userTouched) > 0 || len(rt.queryLoaded) > 0 || len(rt.mutResults) > 0 {
		return false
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
	rt.rev.Set(rt.rev.Peek() + 1)
}

func (rt *Runtime) bumpQueryRevision() {
	rt.queryRev.Set(rt.queryRev.Peek() + 1)
	rt.bumpRevision()
}

func (rt *Runtime) recordToolCall(tool string, args map[string]any) {
	rec := ToolCallRecord{Tool: tool, Args: args}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if n := len(rt.toolCalls); n > 0 {
		last := rt.toolCalls[n-1]
		if last.Tool == rec.Tool && fmt.Sprintf("%v", last.Args) == fmt.Sprintf("%v", rec.Args) {
			return
		}
	}
	rt.toolCalls = append(rt.toolCalls, rec)
}

func evalToolTarget(doc *Document, rt *Runtime, id string, toolExpr, argsExpr Expr) (string, map[string]any) {
	ev := newDocEvalContext(doc, rt, false, nil)
	return toStringJS(ev.evalExpr(toolExpr, id, false)), toMapAny(ev.evalExpr(argsExpr, id, false))
}

func (rt *Runtime) execQuery(doc *Document, tools ToolHandler, name string, qd *QueryDef, force bool) (executed, succeeded bool) {
	toolName, argsMap := evalToolTarget(doc, rt, name, qd.ToolExpr, qd.ArgsExpr)
	sig := toolName + ":" + fmt.Sprintf("%v", argsMap)
	if !force {
		rt.mu.RLock()
		prevSig := rt.queryLastArg[name]
		loaded := rt.queryLoaded[name]
		failed := rt.queryFailed[name]
		rt.mu.RUnlock()
		if (loaded || failed) && prevSig == sig {
			return false, false
		}
	}
	rt.mu.Lock()
	rt.queryLoading[name] = true
	rt.mu.Unlock()
	rt.recordToolCall(toolName, argsMap)
	res, err := tools(toolName, argsMap)
	rt.mu.Lock()
	delete(rt.queryLoading, name)
	rt.queryLastArg[name] = sig
	if err != nil {
		rt.queryFailed[name] = true
		rt.queryErrors[name] = Diagnostic{
			Source:      "query",
			Code:        "tool-error",
			StatementID: name,
			Component:   "Query",
			ToolName:    toolName,
			Message:     err.Error(),
		}
	} else {
		rt.queryResults[name] = res
		rt.queryLoaded[name] = true
		rt.queryFailed[name] = false
		delete(rt.queryErrors, name)
		succeeded = true
	}
	rt.mu.Unlock()
	return true, succeeded
}

// QueryLoading returns a sorted snapshot of query statement IDs currently in
// flight. Safe to call concurrently or from reactive views subscribed to
// QueryRevision.
func (rt *Runtime) QueryLoading() []string {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if len(rt.queryLoading) == 0 {
		return nil
	}
	out := make([]string, 0, len(rt.queryLoading))
	for id, active := range rt.queryLoading {
		if active {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// QueryErrors returns a shallow copy of per-query error diagnostics for queries
// whose most recent execution failed.
func (rt *Runtime) QueryErrors() map[string]Diagnostic {
	if rt == nil {
		return map[string]Diagnostic{}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make(map[string]Diagnostic, len(rt.queryErrors))
	for id, diag := range rt.queryErrors {
		out[id] = diag
	}
	return out
}

// QueryErrorList returns all current query error diagnostics ordered by
// StatementID.
func (rt *Runtime) QueryErrorList() []Diagnostic {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if len(rt.queryErrors) == 0 {
		return nil
	}
	ids := slices.Sorted(maps.Keys(rt.queryErrors))
	out := make([]Diagnostic, 0, len(ids))
	for _, id := range ids {
		out = append(out, rt.queryErrors[id])
	}
	return out
}

// RefreshScheduleSeconds returns positive RefreshSeconds intervals declared on
// the active Document's queries so renderers can schedule periodic refreshes via
// MyGo ui.Context.After timers without background goroutine leaks.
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
		if qd == nil || math.IsNaN(qd.RefreshSeconds) || math.IsInf(qd.RefreshSeconds, 0) || qd.RefreshSeconds <= 0 {
			continue
		}
		out[id] = qd.RefreshSeconds
	}
	return out
}

// RefreshQuery forces an immediate re-execution of query statement id and bumps
// QueryRevision when it runs. Returns true if the query executed and succeeded.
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
	if !ok || qd == nil {
		return false
	}
	ran, succeeded := rt.execQuery(doc, tools, id, qd, true)
	if ran {
		rt.bumpQueryRevision()
	}
	return succeeded
}

// RefreshDueQueries refreshes the specified query IDs (or every query with a
// positive RefreshSeconds interval when ids is empty) in topological order and
// bumps QueryRevision once if any query ran.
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
			if qd != nil && qd.RefreshSeconds > 0 && !math.IsNaN(qd.RefreshSeconds) && !math.IsInf(qd.RefreshSeconds, 0) {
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
	order, _ := topoOrderQueries(doc)
	anyRan := false
	for _, id := range order {
		if !target[id] {
			continue
		}
		if qd := doc.Queries[id]; qd != nil {
			ran, _ := rt.execQuery(doc, tools, id, qd, true)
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
		if qd == nil || rt.queryBlockedByDep(name, depsByQuery[name], blocked) {
			blocked[name] = true
			continue
		}
		ran, _ := rt.execQuery(doc, tools, name, qd, false)
		if ran {
			anyChanged = true
		}
		rt.mu.RLock()
		ready := rt.queryLoaded[name] && !rt.queryFailed[name]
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
	refs := append(collectExprRefs(qd.ToolExpr), collectExprRefs(qd.ArgsExpr)...)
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
			for _, sub := range collectExprRefs(st.Expr) {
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
		ok := rt.queryLoaded[dep] && !rt.queryFailed[dep]
		rt.mu.RUnlock()
		if !ok {
			return true
		}
	}
	return false
}

// DispatchAction executes an ActionPlan sequentially, updating reactive $state,
// awaiting @Run mutations (halting subsequent steps on failure), and emitting
// typed ActionEvents to onEvent without executing direct OS/network side effects.
func (rt *Runtime) DispatchAction(plan *ActionPlan, formName string, onEvent func(ActionEvent)) {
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
		rt.execQuery(doc, tools, target, qd, true)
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
	res, err := tools(toolName, argsMap)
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

func applyPropFallback(dst map[string]any, ps PropSpec, onMissingRequired func()) bool {
	if ps.HasDefault {
		dst[ps.Name] = ps.Default
		return false
	}
	if ps.Required {
		if onMissingRequired != nil {
			onMissingRequired()
		}
		return true
	}
	return false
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

const (
	maxEvalDepth           = 128
	maxEvalSteps           = 10000
	maxEachIterations      = 1000
	maxEachTotalIterations = 5000
	maxStringBytes         = 256 * 1024
	maxTotalStringBytes    = 2 * 1024 * 1024
	maxSummarizeNodes      = 5000
	maxSummarizeBytes      = 256 * 1024
)

type stmtMemoKey struct {
	name     string
	valuePos bool
}

type evalContext struct {
	lib              *LibrarySpec
	stmts            map[string]*Statement
	order            []string
	streaming        bool
	rt               *Runtime
	stateDefaults    map[string]any
	readOnlyDefaults bool
	queries          map[string]*QueryDef
	mutations        map[string]*MutationDef
	errors           []Diagnostic
	unresolved       map[string]bool
	reached          map[string]bool
	visiting         map[string]bool
	memo             map[stmtMemoKey]any
	locals           map[string]any
	depth            int
	steps            int
	eachIters        int
	stringBytes      int
	budgetExceeded   bool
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

// SafeOpenURL validates an http/https URL before a desktop host opens it externally.
func SafeOpenURL(raw string) (string, bool) {
	return validateOpenURL(raw)
}

// ExtractOpenUIContext returns the raw payload of the winning ]]>openui:context
// section from raw (the last context block following the last content marker),
// preserving host/form state instead of discarding it.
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

// ParseOpenUIContext extracts and decodes the ]]>openui:context JSON payload
// from raw. When a context section is present, it returns the decoded JSON
// value (or nil if not valid JSON), the raw section text, and ok=true.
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

// FormatOpenUIContext wraps OpenUI source content with an optional
// ]]>openui:context JSON payload and optional ]]>openui:end terminator.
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

// ParseBatchWithContext parses OpenUI source via ParseBatch and preserves any
// embedded ]]>openui:context JSON payload on Document.ContextJSON.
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

// ApplyOpenUIContext hydrates $state signals in rt from a ]]>openui:context
// envelope or raw JSON context payload and runs any newly affected queries.
func (rt *Runtime) ApplyOpenUIContext(rawOrJSON string) bool {
	if rt == nil {
		return false
	}
	stateMap := extractContextStateMap(rawOrJSON)
	if len(stateMap) == 0 {
		return false
	}
	for _, k := range slices.Sorted(maps.Keys(stateMap)) {
		rt.Signal(k).Set(stateMap[k])
		rt.mu.Lock()
		rt.userTouched[k] = true
		rt.mu.Unlock()
	}
	rt.bumpRevision()
	rt.runQueriesIfNeeded()
	return true
}

// FormatActionMessage formats a continue_conversation ActionEvent together with
// any captured form fields and action context into a deterministic message for
// the active Bot or WorkItem reply channel.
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

func newDocEvalContext(doc *Document, rt *Runtime, streaming bool, locals map[string]any) *evalContext {
	lib := doc.Library
	if lib == nil {
		lib = DefaultNeoWarpLibrary()
	}
	return &evalContext{
		lib:              lib,
		stmts:            doc.Statements,
		order:            doc.Order,
		streaming:        streaming,
		rt:               rt,
		stateDefaults:    doc.StateDefaults,
		readOnlyDefaults: true,
		queries:          doc.Queries,
		mutations:        doc.Mutations,
		locals:           locals,
	}
}

func newEvalContext(
	lib *LibrarySpec,
	stmts map[string]*Statement,
	order []string,
	streaming bool,
	rt *Runtime,
) *evalContext {
	if lib == nil {
		lib = DefaultNeoWarpLibrary()
	}
	ev := &evalContext{
		lib:           lib,
		stmts:         stmts,
		order:         order,
		streaming:     streaming,
		rt:            rt,
		stateDefaults: make(map[string]any),
		queries:       make(map[string]*QueryDef),
		mutations:     make(map[string]*MutationDef),
	}
	hasState := false
	for _, name := range order {
		st := stmts[name]
		if st == nil {
			continue
		}
		switch st.Kind {
		case StmtState:
			hasState = true
		case StmtQuery:
			if call, ok := st.Expr.(*CallExpr); ok {
				qd := &QueryDef{ID: name}
				if len(call.Args) >= 1 {
					qd.ToolExpr = call.Args[0]
				}
				if len(call.Args) >= 2 {
					qd.ArgsExpr = call.Args[1]
				}
				if len(call.Args) >= 3 {
					qd.DefaultExpr = call.Args[2]
				}
				if len(call.Args) >= 4 {
					qd.RefreshSeconds = toNumber(ev.evalExpr(call.Args[3], name, false))
				}
				ev.queries[name] = qd
			}
		case StmtMutation:
			if call, ok := st.Expr.(*CallExpr); ok {
				md := &MutationDef{ID: name}
				if len(call.Args) >= 1 {
					md.ToolExpr = call.Args[0]
				}
				if len(call.Args) >= 2 {
					md.ArgsExpr = call.Args[1]
				}
				ev.mutations[name] = md
			}
		}
	}
	if hasState {
		for _, name := range order {
			st := stmts[name]
			if st != nil && st.Kind == StmtState {
				val := ev.evalStateDefault(st.Expr, name)
				ev.stateDefaults[name] = val
			}
		}
	}
	return ev
}

func (e *evalContext) addDiag(source, code, stmtID, component, path, message string) {
	e.errors = append(e.errors, Diagnostic{
		Source:      source,
		Code:        code,
		StatementID: stmtID,
		Component:   component,
		Path:        path,
		Message:     message,
	})
}

func (e *evalContext) evalValue(expr Expr, stmtID string) any {
	val := e.evalExpr(expr, stmtID, false)
	if val == omitted {
		return nil
	}
	return val
}

func (e *evalContext) evalStateDefault(expr Expr, stmtID string) any {
	if call, ok := expr.(*CallExpr); ok && call.IsFunc {
		if !isBuiltinFunc(call.Name) {
			if _, custom := e.lib.LookupFunction(call.Name); custom || !isStdlibFunc(call.Name) {
				return nil
			}
		}
	}
	return e.evalExpr(expr, stmtID, false)
}

func evaluateParsedStatements(
	lib *LibrarySpec,
	stmts map[string]*Statement,
	order []string,
	incomplete bool,
	streaming bool,
	rt *Runtime,
) *Document {
	ev := newEvalContext(lib, stmts, order, streaming, rt)

	for _, qd := range ev.queries {
		ev.markExprReachable(qd.ToolExpr)
		ev.markExprReachable(qd.ArgsExpr)
	}
	for _, md := range ev.mutations {
		ev.markExprReachable(md.ToolExpr)
		ev.markExprReachable(md.ArgsExpr)
	}

	entryName, fallback := ev.resolveEntry()
	var rootNode *ComponentNode
	if entryName != "" {
		ev.markReachable(entryName)
		val := ev.evalStatement(entryName, true)
		if cn, ok := val.(*ComponentNode); ok {
			rootNode = cn
		}
		if fallback && !streaming {
			ev.errors = append(ev.errors, Diagnostic{
				Source:   "parser",
				Code:     "no-root",
				Severity: "warning",
				Message:  fmt.Sprintf("No root statement; using %s as entry", entryName),
			})
		} else if rootNode == nil && !streaming {
			ev.addDiag("parser", "no-root", entryName, "", "", "Entry statement did not evaluate to a component")
		}
	} else if !streaming && len(stmts) > 0 {
		ev.addDiag("parser", "no-root", "", "", "", "No root entry found")
	}

	var orphans []string
	if entryName != "" {
		for _, name := range order {
			st := stmts[name]
			if st == nil || st.Kind != StmtValue {
				continue
			}
			if !ev.reached[name] {
				orphans = append(orphans, name)
			}
		}
	}

	var unresolved []string
	if len(ev.unresolved) > 0 {
		unresolved = slices.Sorted(maps.Keys(ev.unresolved))
	}
	if len(orphans) > 1 {
		slices.Sort(orphans)
	}

	return &Document{
		Library:       ev.lib,
		Root:          rootNode,
		EntryName:     entryName,
		Statements:    stmts,
		Order:         order,
		Queries:       ev.queries,
		Mutations:     ev.mutations,
		StateDefaults: ev.stateDefaults,
		Errors:        ev.errors,
		Unresolved:    unresolved,
		Orphans:       orphans,
		Incomplete:    incomplete,
		Streaming:     streaming,
	}
}

func (e *evalContext) resolveEntry() (name string, fallback bool) {
	if _, ok := e.stmts["root"]; ok {
		return "root", false
	}
	if e.lib == nil || e.lib.Root == "" {
		return "", false
	}
	for _, id := range e.order {
		st := e.stmts[id]
		if st == nil || st.Kind != StmtValue {
			continue
		}
		if call, ok := st.Expr.(*CallExpr); ok && !call.IsFunc && call.Name == e.lib.Root {
			return id, true
		}
	}
	return "", false
}

func (e *evalContext) markExprReachable(expr Expr) {
	walkExpr(expr, 0, func(node Expr, _ int) bool {
		switch x := node.(type) {
		case *RefExpr:
			e.markReachable(x.Name)
		case *BindAssignExpr:
			e.markReachable(x.Name)
		}
		return true
	})
}

func (e *evalContext) markReachable(name string) {
	if e.reached[name] {
		return
	}
	st, ok := e.stmts[name]
	if !ok {
		return
	}
	if e.reached == nil {
		e.reached = make(map[string]bool, len(e.stmts))
	}
	e.reached[name] = true
	e.markExprReachable(st.Expr)
}

type omittedValue struct{}

var omitted = omittedValue{}

func (e *evalContext) markUnresolved(name string) {
	if e.unresolved == nil {
		e.unresolved = make(map[string]bool)
	}
	e.unresolved[name] = true
}

func (e *evalContext) evalStatement(name string, valuePos bool) any {
	st, ok := e.stmts[name]
	if !ok {
		e.markUnresolved(name)
		if valuePos {
			return omitted
		}
		return nil
	}
	if st.Kind == StmtQuery {
		if e.rt != nil {
			e.rt.mu.RLock()
			if e.rt.queryLoaded[name] {
				res := e.rt.queryResults[name]
				e.rt.mu.RUnlock()
				return res
			}
			e.rt.mu.RUnlock()
		}
		if qd := e.queries[name]; qd != nil && qd.DefaultExpr != nil {
			return e.evalExpr(qd.DefaultExpr, name, false)
		}
		return nil
	}
	if st.Kind == StmtMutation {
		if e.rt != nil {
			e.rt.mu.RLock()
			if res, ok := e.rt.mutResults[name]; ok {
				e.rt.mu.RUnlock()
				return map[string]any{"status": res.status, "data": res.data, "error": res.errMsg}
			}
			e.rt.mu.RUnlock()
		}
		return map[string]any{"status": "idle", "data": nil, "error": nil}
	}
	if e.visiting[name] {
		e.markUnresolved(name)
		if valuePos {
			return omitted
		}
		return nil
	}
	if e.budgetExceeded {
		return nil
	}
	mkey := stmtMemoKey{name: name, valuePos: valuePos}
	if len(e.locals) == 0 && e.memo != nil {
		if cached, hit := e.memo[mkey]; hit {
			return cached
		}
	}
	if e.visiting == nil {
		e.visiting = make(map[string]bool, 8)
	}
	e.visiting[name] = true
	defer delete(e.visiting, name)
	val := e.evalExpr(st.Expr, name, valuePos)
	if cn, ok := val.(*ComponentNode); ok && cn.StatementID == "" {
		cn.StatementID = name
	}
	if len(e.locals) == 0 && !e.budgetExceeded {
		if e.memo == nil {
			e.memo = make(map[stmtMemoKey]any, len(e.stmts))
		}
		e.memo[mkey] = val
	}
	return val
}

func (e *evalContext) step(stmtID string) bool {
	if e.budgetExceeded {
		return false
	}
	e.steps++
	if e.steps > maxEvalSteps {
		e.budgetExceeded = true
		e.addDiag("eval", "eval-budget-exceeded", stmtID, "", "", "Evaluation step budget exceeded")
		return false
	}
	return true
}

func (e *evalContext) chargeString(n int, stmtID string) bool {
	if e.budgetExceeded {
		return false
	}
	if n > maxStringBytes || e.stringBytes+n > maxTotalStringBytes {
		e.budgetExceeded = true
		e.addDiag("eval", "string-budget-exceeded", stmtID, "", "", "String byte budget exceeded")
		return false
	}
	e.stringBytes += n
	return true
}

func (e *evalContext) evalExpr(expr Expr, stmtID string, valuePos bool) any {
	if expr == nil || e.budgetExceeded {
		return nil
	}
	if e.depth >= maxEvalDepth {
		e.budgetExceeded = true
		e.addDiag("eval", "eval-depth-exceeded", stmtID, "", "", "Evaluation depth limit exceeded")
		return nil
	}
	if !e.step(stmtID) {
		return nil
	}
	e.depth++
	defer func() { e.depth-- }()
	switch x := expr.(type) {
	case *LiteralExpr:
		return x.Value

	case *RefExpr:
		if v, isLocal := e.locals[x.Name]; isLocal {
			return v
		}
		if strings.HasPrefix(x.Name, "$") {
			return e.readState(x.Name)
		}
		return e.evalStatement(x.Name, valuePos)

	case *BindAssignExpr:
		return e.evalExpr(x.Value, stmtID, false)

	case *ArrayExpr:
		out := make([]any, 0, len(x.Elements))
		for _, el := range x.Elements {
			if e.budgetExceeded {
				break
			}
			val := e.evalExpr(el, stmtID, true)
			if e.budgetExceeded {
				break
			}
			if val == omitted {
				continue
			}
			out = append(out, val)
		}
		return out

	case *ObjectExpr:
		out := make(map[string]any, len(x.Entries))
		for _, ent := range x.Entries {
			if e.budgetExceeded {
				break
			}
			out[ent.Key] = e.evalValue(ent.Value, stmtID)
		}
		return out

	case *UnaryExpr:
		val := e.evalValue(x.Operand, stmtID)
		switch x.Op {
		case "!":
			return !toBool(val)
		case "-":
			n := sanitizeFiniteFloat(-toNumber(val))
			if n == 0 {
				return float64(0)
			}
			return n
		}
		return nil

	case *BinaryExpr:
		return e.evalBinary(x, stmtID)

	case *TernaryExpr:
		cond := e.evalExpr(x.Cond, stmtID, false)
		if toBool(cond) {
			return e.evalExpr(x.Then, stmtID, valuePos)
		}
		return e.evalExpr(x.Else, stmtID, valuePos)

	case *MemberExpr:
		target := e.evalExpr(x.Target, stmtID, false)
		return e.evalMemberAccess(target, x.Field, stmtID)

	case *IndexExpr:
		target := e.evalExpr(x.Target, stmtID, false)
		idx := e.evalExpr(x.Index, stmtID, false)
		return evalIndexAccess(target, idx)

	case *CallExpr:
		return e.evalCall(x, stmtID, valuePos)
	}
	return nil
}

func (e *evalContext) readState(name string) any {
	if e.rt != nil {
		if !e.readOnlyDefaults {
			if _, exists := e.stateDefaults[name]; !exists {
				e.stateDefaults[name] = nil
			}
		}
		e.rt.mu.RLock()
		sig, ok := e.rt.signals[name]
		e.rt.mu.RUnlock()
		if ok {
			return sig.Peek()
		}
	}
	val, exists := e.stateDefaults[name]
	if !exists {
		if !e.readOnlyDefaults {
			e.stateDefaults[name] = nil
		}
		return nil
	}
	return val
}

func (e *evalContext) evalBinary(x *BinaryExpr, stmtID string) any {
	switch x.Op {
	case "&&":
		l := e.evalExpr(x.Left, stmtID, false)
		if !toBool(l) {
			return l
		}
		return e.evalExpr(x.Right, stmtID, false)
	case "||":
		l := e.evalExpr(x.Left, stmtID, false)
		if toBool(l) {
			return l
		}
		return e.evalExpr(x.Right, stmtID, false)
	}
	l := e.evalValue(x.Left, stmtID)
	if e.budgetExceeded {
		return nil
	}
	r := e.evalValue(x.Right, stmtID)
	if e.budgetExceeded {
		return nil
	}
	switch x.Op {
	case "+":
		_, ls := l.(string)
		_, rs := r.(string)
		if ls || rs {
			leftStr := concatStringJS(l)
			rightStr := concatStringJS(r)
			if !e.chargeString(len(leftStr)+len(rightStr), stmtID) {
				return ""
			}
			return leftStr + rightStr
		}
		return sanitizeFiniteFloat(toNumber(l) + toNumber(r))
	case "-":
		return sanitizeFiniteFloat(toNumber(l) - toNumber(r))
	case "*":
		return sanitizeFiniteFloat(toNumber(l) * toNumber(r))
	case "/":
		d := toNumber(r)
		if d == 0 {
			return float64(0)
		}
		return sanitizeFiniteFloat(toNumber(l) / d)
	case "%":
		d := toNumber(r)
		if d == 0 {
			return float64(0)
		}
		return sanitizeFiniteFloat(math.Mod(toNumber(l), d))
	default:
		if res, ok := evalComparison(x.Op, l, r); ok {
			return res
		}
	}
	return nil
}

func evalComparison(op string, l, r any) (bool, bool) {
	switch op {
	case "==":
		return looseEqual(l, r), true
	case "!=":
		return !looseEqual(l, r), true
	case ">":
		return toNumber(l) > toNumber(r), true
	case "<":
		return toNumber(l) < toNumber(r), true
	case ">=":
		return toNumber(l) >= toNumber(r), true
	case "<=":
		return toNumber(l) <= toNumber(r), true
	default:
		return false, false
	}
}

func (e *evalContext) evalCall(call *CallExpr, stmtID string, valuePos bool) any {
	if !call.IsFunc {
		switch call.Name {
		case "Query", "Mutation":
			if valuePos {
				e.addDiag("parser", "inline-reserved", stmtID, call.Name, "", call.Name+" is only valid as a top-level statement")
				return omitted
			}
			return nil
		case "Action":
			return e.evalActionWrapper(call, stmtID)
		default:
			return e.evalComponentCall(call, stmtID, valuePos)
		}
	}

	if call.Name == "Action" {
		return e.evalActionWrapper(call, stmtID)
	}
	if isBuiltinFunc(call.Name) {
		return e.evalBuiltin(call, stmtID)
	}
	if isBuiltinAction(call.Name) {
		return e.evalBuiltinAction(call, stmtID)
	}
	if fnSpec, ok := e.lib.LookupFunction(call.Name); ok {
		return e.evalCustomFunction(fnSpec, call, stmtID)
	}
	if actSpec, ok := e.lib.LookupAction(call.Name); ok {
		return e.evalCustomAction(actSpec, call, stmtID)
	}
	if isStdlibFunc(call.Name) {
		return e.evalStdlibFunc(call, stmtID)
	}
	if call.Name == "CopyToClipboard" {
		return e.evalBuiltinAction(call, stmtID)
	}
	e.addDiag("parser", "unknown-function", stmtID, "", "", "Unknown function @"+call.Name)
	return nil
}

func (e *evalContext) evalActionWrapper(call *CallExpr, stmtID string) *ActionPlan {
	plan := &ActionPlan{}
	if len(call.Args) == 0 {
		return plan
	}
	arr, ok := call.Args[0].(*ArrayExpr)
	if !ok {
		if single, ok := e.evalExpr(call.Args[0], stmtID, false).(*ActionPlan); ok {
			plan.Actions = append(plan.Actions, single.Actions...)
		}
		return plan
	}
	for _, el := range arr.Elements {
		v := e.evalExpr(el, stmtID, false)
		if sub, ok := v.(*ActionPlan); ok {
			plan.Actions = append(plan.Actions, sub.Actions...)
		}
	}
	return plan
}

func (e *evalContext) evalBuiltinAction(call *CallExpr, stmtID string) *ActionPlan {
	step := ActionStep{Action: call.Name, RawExprs: call.Args, locals: shareLocals(e.locals)}
	switch call.Name {
	case "Set":
		if len(call.Args) >= 1 {
			if ref, ok := call.Args[0].(*RefExpr); ok {
				step.Args = append(step.Args, ref.Name)
			} else {
				step.Args = append(step.Args, e.evalExpr(call.Args[0], stmtID, false))
			}
		}
		if len(call.Args) >= 2 {
			step.Args = append(step.Args, e.evalValue(call.Args[1], stmtID))
		}
	case "Reset", "Run":
		for _, arg := range call.Args {
			if ref, ok := arg.(*RefExpr); ok {
				step.Args = append(step.Args, ref.Name)
			} else {
				step.Args = append(step.Args, e.evalExpr(arg, stmtID, false))
			}
		}
	default:
		for _, arg := range call.Args {
			step.Args = append(step.Args, e.evalValue(arg, stmtID))
		}
	}
	return &ActionPlan{Actions: []ActionStep{step}}
}

func (e *evalContext) evalCustomAction(spec *ActionSpec, call *CallExpr, stmtID string) *ActionPlan {
	if len(call.Args) > len(spec.Params) {
		e.addDiag("parser", "excess-args", stmtID, "", "", fmt.Sprintf("Excess arguments to @%s", spec.Name))
	}
	step := ActionStep{Action: spec.Name, RawExprs: call.Args, locals: shareLocals(e.locals)}
	for i, ps := range spec.Params {
		if i >= len(call.Args) {
			if ps.Required && !ps.HasDefault && !e.streaming {
				e.addDiag("parser", "missing-required", stmtID, "", "/"+ps.Name,
					fmt.Sprintf("Missing required arg %q for @%s", ps.Name, spec.Name))
			}
			continue
		}
		val := e.evalValue(call.Args[i], stmtID)
		if _, isLit := call.Args[i].(*LiteralExpr); isLit && val != nil && !valueMatchesType(val, ps, e.streaming) {
			e.addDiag("parser", "type-mismatch", stmtID, "", "/"+ps.Name,
				fmt.Sprintf("Invalid arg %q for @%s", ps.Name, spec.Name))
		}
		step.Args = append(step.Args, val)
	}
	return &ActionPlan{Actions: []ActionStep{step}}
}

func (e *evalContext) evalCustomFunction(spec *FunctionSpec, call *CallExpr, stmtID string) any {
	if len(call.Args) > len(spec.Params) && !e.streaming {
		e.addDiag("parser", "excess-args", stmtID, "", "", fmt.Sprintf("Excess arguments to @%s", spec.Name))
	}
	argMap := make(map[string]any, len(spec.Params))
	for i, ps := range spec.Params {
		if i >= len(call.Args) {
			if applyPropFallback(argMap, ps, func() {
				if !e.streaming {
					e.addDiag("parser", "missing-required", stmtID, "", "/"+ps.Name,
						fmt.Sprintf("Missing required arg %q for @%s", ps.Name, spec.Name))
				}
			}) {
				return nil
			}
			continue
		}
		argExpr := call.Args[i]
		val := e.evalValue(argExpr, stmtID)
		_, isLit := argExpr.(*LiteralExpr)
		if val == nil {
			if applyPropFallback(argMap, ps, func() {
				if isLit && !e.streaming {
					e.addDiag("parser", "null-required", stmtID, "", "/"+ps.Name,
						fmt.Sprintf("Null required arg %q for @%s", ps.Name, spec.Name))
				}
			}) {
				return nil
			}
			continue
		}
		if !valueMatchesType(val, ps, e.streaming) {
			if !e.streaming {
				code, source := "runtime-error", "runtime"
				if isLit {
					code, source = "type-mismatch", "parser"
				}
				e.addDiag(source, code, stmtID, "", "/"+ps.Name,
					fmt.Sprintf("Type mismatch on arg %q for @%s", ps.Name, spec.Name))
			}
			if applyPropFallback(argMap, ps, nil) {
				return nil
			}
			continue
		}
		argMap[ps.Name] = val
	}
	if spec.Fn == nil {
		return nil
	}
	res, err := spec.Fn(argMap)
	if err != nil {
		if !e.streaming {
			e.addDiag("runtime", "runtime-error", stmtID, "", "", err.Error())
		}
		return nil
	}
	return res
}

func (e *evalContext) evalComponentCall(call *CallExpr, stmtID string, valuePos bool) any {
	spec, ok := e.lib.LookupComponent(call.Name)
	if !ok {
		e.errors = append(e.errors, Diagnostic{
			Source:      "parser",
			Code:        "unknown-component",
			StatementID: stmtID,
			Component:   call.Name,
			Message:     "Unknown component " + call.Name,
			Hint:        "Available components: " + strings.Join(e.lib.AvailableComponentNames(), ", "),
		})
		if valuePos {
			return omitted
		}
		return &ComponentNode{Type: call.Name, StatementID: stmtID, Props: map[string]any{}}
	}

	if len(call.Args) > len(spec.Props) {
		e.addDiag("parser", "excess-args", stmtID, spec.Name, "", fmt.Sprintf("Too many arguments for %s", spec.Name))
	}

	props := make(map[string]any, len(spec.Props))
	for i, ps := range spec.Props {
		if i >= len(call.Args) {
			if applyPropFallback(props, ps, func() {
				if !e.streaming {
					e.addDiag("parser", "missing-required", stmtID, spec.Name, "/"+ps.Name,
						fmt.Sprintf("missing required field \"/%s\"", ps.Name))
				}
			}) {
				return omitted
			}
			continue
		}

		argExpr := call.Args[i]
		if ps.Bindable {
			if ref, isRef := argExpr.(*RefExpr); isRef && strings.HasPrefix(ref.Name, "$") {
				_ = e.readState(ref.Name)
				props[ps.Name] = BindingRef{Var: ref.Name}
				continue
			}
			if ba, isBA := argExpr.(*BindAssignExpr); isBA && strings.HasPrefix(ba.Name, "$") {
				defVal := e.evalExpr(ba.Value, stmtID, true)
				if defVal == omitted {
					defVal = nil
				}
				if !e.readOnlyDefaults {
					if e.stateDefaults == nil {
						e.stateDefaults = make(map[string]any)
					}
					if _, exists := e.stateDefaults[ba.Name]; !exists {
						e.stateDefaults[ba.Name] = defVal
					}
				}
				_ = e.readState(ba.Name)
				props[ps.Name] = BindingRef{Var: ba.Name}
				continue
			}
		}

		val := e.evalExpr(argExpr, stmtID, true)
		if val == omitted {
			if applyPropFallback(props, ps, nil) {
				return omitted
			}
			continue
		}
		if val == nil {
			if applyPropFallback(props, ps, func() {
				_, isLit := argExpr.(*LiteralExpr)
				if !e.streaming && isLit {
					e.addDiag("parser", "null-required", stmtID, spec.Name, "/"+ps.Name,
						fmt.Sprintf("null required field \"/%s\"", ps.Name))
				}
			}) {
				return omitted
			}
			continue
		}

		validated, valid := e.validatePropValue(val, ps, stmtID, spec.Name)
		if !valid {
			if applyPropFallback(props, ps, nil) {
				return omitted
			}
			continue
		}
		props[ps.Name] = validated
	}

	return &ComponentNode{
		Type:        spec.Name,
		StatementID: stmtID,
		Props:       props,
		rawExpr:     call,
		locals:      shareLocals(e.locals),
	}
}

func shareLocals(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	return src
}

func (e *evalContext) validatePropValue(
	val any,
	ps PropSpec,
	stmtID string,
	compName string,
) (any, bool) {
	if ps.IsActionSlot {
		return val, true
	}
	if ps.Type == "array" {
		arr, ok := val.([]any)
		if !ok {
			e.addDiag("parser", "type-mismatch", stmtID, compName, "/"+ps.Name,
				fmt.Sprintf("Expected array for %s.%s", compName, ps.Name))
			return nil, false
		}
		if ps.Items != nil && ps.Items.ComponentSlot {
			allValid := true
			for _, el := range arr {
				if el == nil {
					continue
				}
				cn, ok := el.(*ComponentNode)
				if !ok || (len(ps.Items.AllowedComponents) > 0 && !slices.Contains(ps.Items.AllowedComponents, cn.Type)) {
					allValid = false
					break
				}
			}
			if allValid {
				return arr, true
			}
			filtered := make([]any, 0, len(arr))
			for _, el := range arr {
				if el == nil {
					filtered = append(filtered, nil)
					continue
				}
				cn, ok := el.(*ComponentNode)
				if !ok {
					e.addDiag("parser", "type-mismatch", stmtID, compName, "/"+ps.Name,
						fmt.Sprintf("Expected component in %s.%s", compName, ps.Name))
					continue
				}
				if len(ps.Items.AllowedComponents) > 0 && !slices.Contains(ps.Items.AllowedComponents, cn.Type) {
					e.addDiag("parser", "type-mismatch", stmtID, compName, "/"+ps.Name,
						fmt.Sprintf("Component %s not allowed in %s.%s", cn.Type, compName, ps.Name))
					continue
				}
				filtered = append(filtered, cn)
			}
			return filtered, true
		}
		return arr, true
	}

	if !valueMatchesType(val, ps, e.streaming) {
		e.addDiag("parser", "type-mismatch", stmtID, compName, "/"+ps.Name,
			fmt.Sprintf("Type mismatch for %s.%s", compName, ps.Name))
		return nil, false
	}
	return val, true
}

func valueMatchesType(val any, ps PropSpec, streaming bool) bool {
	if ps.ComponentSlot {
		cn, ok := val.(*ComponentNode)
		if !ok {
			return false
		}
		return len(ps.AllowedComponents) == 0 || slices.Contains(ps.AllowedComponents, cn.Type)
	}
	switch ps.Type {
	case "", "any":
		return true
	case "string":
		s, ok := val.(string)
		if !ok {
			return false
		}
		if len(ps.Enum) > 0 && !streaming {
			return slices.Contains(ps.Enum, s)
		}
		return true
	case "number":
		_, ok := val.(float64)
		return ok
	case "gap":
		if _, ok := val.(float64); ok {
			return true
		}
		if gs, ok := val.(string); ok {
			switch strings.ToLower(strings.TrimSpace(gs)) {
			case "xs", "sm", "md", "lg", "xl":
				return true
			}
		}
		return false
	case "boolean":
		_, ok := val.(bool)
		return ok
	case "array":
		_, ok := val.([]any)
		return ok
	case "object":
		_, ok := val.(map[string]any)
		return ok
	default:
		return true
	}
}

func isBuiltinFunc(name string) bool {
	switch name {
	case "Count", "First", "Last", "Sum", "Avg", "Min", "Max",
		"Filter", "Sort", "Round", "Abs", "Floor", "Ceil", "Each":
		return true
	}
	return false
}

func isBuiltinAction(name string) bool {
	switch name {
	case "Set", "Reset", "Run", "ToAssistant", "OpenUrl":
		return true
	}
	return false
}

func (e *evalContext) evalBuiltin(call *CallExpr, stmtID string) any {
	if call.Name == "Each" {
		return e.evalEach(call, stmtID)
	}
	args := make([]any, len(call.Args))
	for i, a := range call.Args {
		args[i] = e.evalValue(a, stmtID)
	}
	argAt := func(i int) any {
		if i < len(args) {
			return args[i]
		}
		return nil
	}

	switch call.Name {
	case "Count":
		if arr, ok := argAt(0).([]any); ok {
			return float64(len(arr))
		}
		return float64(0)
	case "First":
		if arr, ok := argAt(0).([]any); ok && len(arr) > 0 {
			return arr[0]
		}
		return nil
	case "Last":
		if arr, ok := argAt(0).([]any); ok && len(arr) > 0 {
			return arr[len(arr)-1]
		}
		return nil
	case "Sum", "Avg":
		arr, ok := argAt(0).([]any)
		if !ok || len(arr) == 0 {
			return float64(0)
		}
		var sum float64
		for _, el := range arr {
			if !e.step(stmtID) {
				return float64(0)
			}
			sum += toNumber(el)
		}
		if call.Name == "Avg" {
			return sanitizeFiniteFloat(sum / float64(len(arr)))
		}
		return sanitizeFiniteFloat(sum)
	case "Min", "Max":
		arr, ok := argAt(0).([]any)
		if !ok || len(arr) == 0 {
			return float64(0)
		}
		wantMax := call.Name == "Max"
		best := toNumber(arr[0])
		for _, el := range arr[1:] {
			if !e.step(stmtID) {
				return float64(0)
			}
			if n := toNumber(el); (wantMax && n > best) || (!wantMax && n < best) {
				best = n
			}
		}
		return best
	case "Filter":
		return e.evalFilter(argAt(0), argAt(1), argAt(2), argAt(3), stmtID)
	case "Sort":
		return e.evalSort(argAt(0), argAt(1), argAt(2), stmtID)
	case "Round":
		dec := 0
		if len(args) >= 2 && args[1] != nil {
			d := math.Trunc(toNumber(args[1]))
			if d > 15 {
				d = 15
			} else if d < -15 {
				d = -15
			}
			dec = int(d)
		}
		pow := math.Pow10(dec)
		return e.applyMathTree(argAt(0), stmtID, func(n float64) float64 {
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return 0
			}
			if dec == 0 {
				return sanitizeFiniteFloat(math.Floor(n + 0.5))
			}
			scaled := n * pow
			if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
				return n
			}
			return sanitizeFiniteFloat(math.Floor(scaled+0.5) / pow)
		})
	case "Abs":
		return e.applyMathTree(argAt(0), stmtID, math.Abs)
	case "Floor":
		return e.applyMathTree(argAt(0), stmtID, math.Floor)
	case "Ceil":
		return e.applyMathTree(argAt(0), stmtID, math.Ceil)
	}
	return nil
}

func (e *evalContext) evalEach(call *CallExpr, stmtID string) any {
	if len(call.Args) < 3 || e.budgetExceeded {
		return []any{}
	}
	listVal := e.evalExpr(call.Args[0], stmtID, false)
	arr, ok := listVal.([]any)
	if !ok {
		return []any{}
	}
	if len(arr) > maxEachIterations {
		e.budgetExceeded = true
		e.addDiag("eval", "each-budget-exceeded", stmtID, "", "", "Each iteration budget exceeded")
		return []any{}
	}
	varName := toStringJS(e.evalExpr(call.Args[1], stmtID, false))
	tmpl := call.Args[2]
	out := make([]any, 0, len(arr))
	prevLocals := e.locals
	for _, el := range arr {
		if e.budgetExceeded {
			break
		}
		e.eachIters++
		if e.eachIters > maxEachTotalIterations {
			e.budgetExceeded = true
			e.addDiag("eval", "each-budget-exceeded", stmtID, "", "", "Each cumulative iteration budget exceeded")
			break
		}
		iterLocals := make(map[string]any, len(prevLocals)+1)
		for k, v := range prevLocals {
			iterLocals[k] = v
		}
		iterLocals[varName] = el
		e.locals = iterLocals
		val := e.evalExpr(tmpl, stmtID, true)
		if val != omitted {
			out = append(out, val)
		}
	}
	e.locals = prevLocals
	return out
}

func (e *evalContext) applyMathTree(v any, stmtID string, fn func(float64) float64) any {
	if !e.step(stmtID) {
		return nil
	}
	if e.depth >= maxEvalDepth {
		e.budgetExceeded = true
		e.addDiag("eval", "eval-depth-exceeded", stmtID, "", "", "Evaluation depth limit exceeded")
		return nil
	}
	if arr, ok := v.([]any); ok {
		e.depth++
		defer func() { e.depth-- }()
		out := make([]any, 0, min(len(arr), maxEvalSteps))
		for _, el := range arr {
			if e.budgetExceeded {
				break
			}
			res := e.applyMathTree(el, stmtID, fn)
			if e.budgetExceeded {
				break
			}
			out = append(out, res)
		}
		return out
	}
	res := sanitizeFiniteFloat(fn(toNumber(v)))
	if res == 0 {
		return float64(0)
	}
	return res
}

func (e *evalContext) getDotField(v any, field, stmtID string) any {
	if field == "" {
		return v
	}
	if strings.IndexByte(field, '.') < 0 {
		return e.evalMemberAccess(v, field, stmtID)
	}
	cur := v
	for pos := 0; ; {
		if e.budgetExceeded {
			return nil
		}
		dot := strings.IndexByte(field[pos:], '.')
		if dot < 0 {
			return e.evalMemberAccess(cur, field[pos:], stmtID)
		}
		cur = e.evalMemberAccess(cur, field[pos:pos+dot], stmtID)
		pos += dot + 1
	}
}

func (e *evalContext) evalFilter(listVal, fieldVal, opVal, target any, stmtID string) []any {
	arr, ok := listVal.([]any)
	if !ok {
		return []any{}
	}
	field := ""
	if fieldVal != nil {
		field = toStringJS(fieldVal)
	}
	op := "=="
	if opVal != nil {
		if s := toStringJS(opVal); s != "" {
			op = s
		}
	}
	out := make([]any, 0, min(len(arr), maxEvalSteps))
	for _, el := range arr {
		if !e.step(stmtID) {
			break
		}
		fv := e.getDotField(el, field, stmtID)
		if e.budgetExceeded {
			break
		}
		match := false
		if op == "contains" {
			match = strings.Contains(concatStringJS(fv), concatStringJS(target))
		} else {
			match, _ = evalComparison(op, fv, target)
		}
		if match {
			out = append(out, el)
		}
	}
	return out
}

func (e *evalContext) evalSort(listVal, fieldVal, dirVal any, stmtID string) any {
	arr, ok := listVal.([]any)
	if !ok {
		return listVal
	}
	if len(arr) > maxEvalSteps {
		e.budgetExceeded = true
		e.addDiag("eval", "eval-budget-exceeded", stmtID, "", "", "Evaluation step budget exceeded")
		return []any{}
	}
	field := ""
	if fieldVal != nil {
		field = toStringJS(fieldVal)
	}
	desc := false
	if dirVal != nil && toStringJS(dirVal) == "desc" {
		desc = true
	}
	out := slices.Clone(arr)
	slices.SortStableFunc(out, func(a, b any) int {
		if !e.step(stmtID) {
			return 0
		}
		va := e.getDotField(a, field, stmtID)
		vb := e.getDotField(b, field, stmtID)
		if e.budgetExceeded {
			return 0
		}
		cmp := compareSortValues(va, vb)
		if desc {
			return -cmp
		}
		return cmp
	})
	return out
}

func compareSortValues(a, b any) int {
	na, aNum := strictParseNumber(a)
	nb, bNum := strictParseNumber(b)
	if aNum && bNum {
		return cmp.Compare(na, nb)
	}
	return localeCompare(concatStringJS(a), concatStringJS(b))
}

func strictParseNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x)
	case string:
		t := strings.TrimSpace(x)
		if t == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(t, 64)
		return f, err == nil && !math.IsNaN(f)
	}
	return 0, false
}

func localeCompare(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	n := min(len(ra), len(rb))
	for i := 0; i < n; i++ {
		if c := cmp.Compare(baseFoldRune(ra[i]), baseFoldRune(rb[i])); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(len(ra), len(rb)); c != 0 {
		return c
	}
	for i := 0; i < n; i++ {
		if ra[i] == rb[i] {
			continue
		}
		la, lb := unicode.IsLower(ra[i]), unicode.IsLower(rb[i])
		if la != lb {
			if la {
				return -1
			}
			return 1
		}
		return cmp.Compare(ra[i], rb[i])
	}
	return 0
}

func baseFoldRune(r rune) rune {
	low := unicode.ToLower(r)
	switch low {
	case 'à', 'á', 'â', 'ã', 'ä', 'å':
		return 'a'
	case 'ç':
		return 'c'
	case 'è', 'é', 'ê', 'ë':
		return 'e'
	case 'ì', 'í', 'î', 'ï':
		return 'i'
	case 'ñ':
		return 'n'
	case 'ò', 'ó', 'ô', 'õ', 'ö':
		return 'o'
	case 'ù', 'ú', 'û', 'ü':
		return 'u'
	case 'ý', 'ÿ':
		return 'y'
	default:
		return low
	}
}

func (e *evalContext) evalMemberAccess(target any, field, stmtID string) any {
	if target == nil {
		return nil
	}
	switch x := target.(type) {
	case map[string]any:
		return x[field]
	case []any:
		if field == "length" {
			return float64(len(x))
		}
		out := make([]any, 0, min(len(x), maxEvalSteps))
		for _, el := range x {
			if !e.step(stmtID) {
				break
			}
			var val any
			switch item := el.(type) {
			case map[string]any:
				val = item[field]
			case []any:
				if field == "length" {
					val = float64(len(item))
				} else if idx, err := strconv.Atoi(field); err == nil && idx >= 0 && idx < len(item) {
					val = item[idx]
				}
			}
			out = append(out, val)
		}
		return out
	case *ComponentNode:
		return nil
	default:
		return nil
	}
}

func evalIndexAccess(target any, idx any) any {
	if target == nil || idx == nil {
		return nil
	}
	switch x := target.(type) {
	case []any:
		i := int(toNumber(idx))
		if i < 0 || i >= len(x) {
			return nil
		}
		return x[i]
	case map[string]any:
		return x[toStringJS(idx)]
	default:
		return nil
	}
}

func sanitizeFiniteFloat(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func toNumber(v any) float64 {
	if v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return sanitizeFiniteFloat(x)
	case int:
		return float64(x)
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		t := strings.TrimSpace(x)
		if t == "" {
			return 0
		}
		f, err := strconv.ParseFloat(t, 64)
		if err != nil {
			return 0
		}
		return sanitizeFiniteFloat(f)
	default:
		return 0
	}
}

func toBool(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	default:
		return true
	}
}

func toStringJS(v any) string {
	if v == nil {
		return "null"
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return formatNumberJS(x)
	case []any:
		return "[Array]"
	case map[string]any:
		return "[Object]"
	case *ComponentNode:
		return "[" + x.Type + "]"
	default:
		return fmt.Sprintf("%v", v)
	}
}

func concatStringJS(v any) string {
	if v == nil {
		return ""
	}
	return toStringJS(v)
}

func formatNumberJS(n float64) string {
	if math.IsNaN(n) {
		return "NaN"
	}
	if math.IsInf(n, 1) {
		return "Infinity"
	}
	if math.IsInf(n, -1) {
		return "-Infinity"
	}
	if n == 0 {
		return "0"
	}
	return strconv.FormatFloat(n, 'g', -1, 64)
}

func looseEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	switch xa := a.(type) {
	case bool:
		if xb, ok := b.(bool); ok {
			return xa == xb
		}
		return looseEqual(toNumber(xa), b)
	case float64:
		switch xb := b.(type) {
		case float64:
			return xa == xb
		case bool:
			return xa == toNumber(xb)
		case string:
			nb, ok := strictParseNumber(xb)
			if !ok && strings.TrimSpace(xb) != "" {
				return false
			}
			return xa == nb
		}
	case string:
		switch xb := b.(type) {
		case string:
			return xa == xb
		case float64, bool:
			return looseEqual(b, a)
		}
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

func toMapAny(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// Summarize produces the canonical OpenUI 1.0 JSON summary matching Appendix B
// conformance expectations.
func (d *Document) Summarize() map[string]any {
	if d == nil {
		return map[string]any{
			"root":       nil,
			"errors":     []any{},
			"unresolved": []string{},
			"orphans":    []string{},
			"incomplete": false,
		}
	}
	errs := make([]map[string]any, 0, len(d.Errors))
	for _, err := range d.Errors {
		entry := map[string]any{"code": err.Code}
		if err.StatementID != "" {
			entry["statementId"] = err.StatementID
		}
		errs = append(errs, entry)
	}
	budget := &summarizeBudget{}
	var rootSummary any
	if d.Root != nil {
		rootSummary = summarizeValueBudget(d.Root, 0, budget)
	}
	stateSummary := d.StateDefaults
	if len(d.StateDefaults) > 0 {
		if m, ok := summarizeValueBudget(d.StateDefaults, 0, budget).(map[string]any); ok {
			stateSummary = m
		}
	}
	unresolved := d.Unresolved
	if unresolved == nil {
		unresolved = []string{}
	}
	orphans := d.Orphans
	if orphans == nil {
		orphans = []string{}
	}
	return map[string]any{
		"root":       rootSummary,
		"errors":     errs,
		"unresolved": unresolved,
		"orphans":    orphans,
		"incomplete": d.Incomplete,
		"state":      stateSummary,
	}
}

type summarizeBudget struct {
	nodes    int
	bytes    int
	exceeded bool
}

func (b *summarizeBudget) charge(n int) bool {
	b.bytes += n
	if b.bytes > maxSummarizeBytes {
		b.exceeded = true
		return false
	}
	return true
}

func summarizeValue(v any) any {
	return summarizeValueBudget(v, 0, &summarizeBudget{})
}

func summarizeValueBudget(v any, depth int, b *summarizeBudget) any {
	if depth >= maxEvalDepth || b.exceeded {
		return nil
	}
	b.nodes++
	if b.nodes > maxSummarizeNodes {
		b.exceeded = true
		return nil
	}
	depth++
	switch x := v.(type) {
	case *ComponentNode:
		if !b.charge(len(x.Type) + 32) {
			return nil
		}
		keys := make([]string, 0, len(x.Props))
		for k, pv := range x.Props {
			if pv != nil {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		props := make(map[string]any, len(keys))
		for _, k := range keys {
			if b.exceeded || !b.charge(len(k)+4) {
				break
			}
			sv := summarizeValueBudget(x.Props[k], depth, b)
			if b.exceeded {
				break
			}
			props[k] = sv
		}
		return map[string]any{"type": x.Type, "props": props}
	case BindingRef:
		if !b.charge(len(x.Var) + 18) {
			return nil
		}
		return map[string]any{"$binding": x.Var}
	case *ActionPlan:
		steps := make([]map[string]any, 0, min(len(x.Actions), maxSummarizeNodes))
		for _, st := range x.Actions {
			if b.exceeded || !b.charge(len(st.Action)+24) {
				break
			}
			args := make([]any, 0, min(len(st.Args), maxSummarizeNodes))
			for _, a := range st.Args {
				if b.exceeded {
					break
				}
				sv := summarizeValueBudget(a, depth, b)
				if b.exceeded {
					break
				}
				args = append(args, sv)
			}
			steps = append(steps, map[string]any{"action": st.Action, "args": args})
		}
		return map[string]any{"actions": steps}
	case []any:
		out := make([]any, 0, min(len(x), maxSummarizeNodes))
		for _, el := range x {
			if b.exceeded {
				break
			}
			sv := summarizeValueBudget(el, depth, b)
			if b.exceeded {
				break
			}
			out = append(out, sv)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if b.exceeded || !b.charge(len(k)+4) {
				break
			}
			sv := summarizeValueBudget(x[k], depth, b)
			if b.exceeded {
				break
			}
			out[k] = sv
		}
		return out
	case string:
		if !b.charge(len(x) + 4) {
			return nil
		}
		return x
	case float64:
		b.bytes += 16
		return sanitizeFiniteFloat(x)
	default:
		b.bytes += 8
		return v
	}
}
