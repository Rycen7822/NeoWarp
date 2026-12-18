package openui

import (
	"fmt"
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

// QueryDef records a parsed Query(...) statement.
type QueryDef struct {
	ID             string
	ToolExpr       Expr
	ArgsExpr       Expr
	DefaultExpr    Expr
	RefreshSeconds float64
}

// MutationDef records a parsed Mutation(...) statement.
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
	mu           sync.RWMutex
	doc          *Document
	signals      map[string]*ui.Signal[any]
	defaults     map[string]any
	userTouched  map[string]bool
	formFields   map[string]map[string]FormFieldValue
	pageFields   map[string]FormFieldValue
	queryResults map[string]any
	queryLoaded  map[string]bool
	queryFailed  map[string]bool
	queryLastArg map[string]string
	mutResults   map[string]mutationResult
	tools        ToolHandler
	toolCalls    []ToolCallRecord
	rev          *ui.Signal[uint64]
	docRev       *ui.Signal[uint64]
	queryRev     *ui.Signal[uint64]
}

// NewRuntime creates a reactive OpenUI runtime backed by MyGo ui.Signals.
func NewRuntime(tools ToolHandler) *Runtime {
	return &Runtime{
		signals:      make(map[string]*ui.Signal[any]),
		defaults:     make(map[string]any),
		userTouched:  make(map[string]bool),
		formFields:   make(map[string]map[string]FormFieldValue),
		pageFields:   make(map[string]FormFieldValue),
		queryResults: make(map[string]any),
		queryLoaded:  make(map[string]bool),
		queryFailed:  make(map[string]bool),
		queryLastArg: make(map[string]string),
		mutResults:   make(map[string]mutationResult),
		tools:        tools,
		rev:          ui.NewSignal[uint64](1),
		docRev:       ui.NewSignal[uint64](1),
		queryRev:     ui.NewSignal[uint64](1),
	}
}

// SetToolHandler replaces the tool resolver used by Query and Mutation runs.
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

// CurrentDocument returns the currently bound Document.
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

// ResetState restores each named $state variable to its declared default.
func (rt *Runtime) ResetState(vars ...string) {
	for _, name := range vars {
		rt.mu.Lock()
		def := rt.defaults[name]
		rt.userTouched[name] = true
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

// SetFormField updates a form or page-level field value.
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
		out[formName] = fields
		return out
	}
	for k, sig := range rt.signals {
		out[k] = sig.Peek()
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

func (rt *Runtime) bindDocumentQuiet(doc *Document) {
	if rt == nil || doc == nil {
		return
	}
	var updates []pendingDefault
	rt.mu.Lock()
	if rt.doc == doc {
		rt.mu.Unlock()
		return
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
	rt.mu.Unlock()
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
	var updates []pendingDefault
	rt.mu.Lock()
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
	rt.mu.Unlock()
	for _, u := range updates {
		u.sig.Set(u.val)
	}
	rt.docRev.Set(rt.docRev.Peek() + 1)
	rt.bumpRevision()
	if !doc.Streaming {
		rt.runQueriesIfNeeded()
	}
}

// EvaluateCurrent re-evaluates the bound document against live $state and
// query/mutation values.
func (rt *Runtime) EvaluateCurrent() *Document {
	rt.mu.RLock()
	doc := rt.doc
	rt.mu.RUnlock()
	if doc == nil {
		return nil
	}
	return evaluateParsedStatements(
		doc.Library,
		doc.Statements,
		doc.Order,
		doc.Incomplete,
		doc.Streaming,
		rt,
	)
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

func (rt *Runtime) execQuery(doc *Document, tools ToolHandler, name string, qd *QueryDef, force bool) (executed, succeeded bool) {
	ev := newEvalContext(doc.Library, doc.Statements, doc.Order, false, rt)
	toolName := toStringJS(ev.evalExpr(qd.ToolExpr, name, false))
	argsMap := toMapAny(ev.evalExpr(qd.ArgsExpr, name, false))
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
	rt.recordToolCall(toolName, argsMap)
	res, err := tools(toolName, argsMap)
	rt.mu.Lock()
	rt.queryLastArg[name] = sig
	if err != nil {
		rt.queryFailed[name] = true
	} else {
		rt.queryResults[name] = res
		rt.queryLoaded[name] = true
		rt.queryFailed[name] = false
		succeeded = true
	}
	rt.mu.Unlock()
	return true, succeeded
}

func (rt *Runtime) runQueriesIfNeeded() {
	rt.mu.RLock()
	doc := rt.doc
	tools := rt.tools
	rt.mu.RUnlock()
	if doc == nil || doc.Streaming || tools == nil || len(doc.Queries) == 0 {
		return
	}
	order := topoOrderQueries(doc)
	blocked := make(map[string]bool, len(doc.Queries))
	anyChanged := false
	for _, name := range order {
		qd := doc.Queries[name]
		if qd == nil || rt.queryBlockedByDep(doc, qd, blocked) {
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

func topoOrderQueries(doc *Document) []string {
	if doc == nil || len(doc.Queries) == 0 {
		return nil
	}
	orderIdx := make(map[string]int, len(doc.Queries))
	queryNames := make([]string, 0, len(doc.Queries))
	for _, name := range doc.Order {
		if _, ok := doc.Queries[name]; ok {
			orderIdx[name] = len(queryNames)
			queryNames = append(queryNames, name)
		}
	}
	inDegree := make(map[string]int, len(queryNames))
	dependents := make(map[string][]string, len(queryNames))
	for _, name := range queryNames {
		deps := collectQueryDeps(doc, doc.Queries[name])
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
	return ordered
}

func (rt *Runtime) queryBlockedByDep(doc *Document, qd *QueryDef, blocked map[string]bool) bool {
	for _, dep := range collectQueryDeps(doc, qd) {
		if dep == qd.ID || blocked[dep] {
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
			if onEvent != nil {
				onEvent(ActionEvent{
					Type:                 "continue_conversation",
					HumanFriendlyMessage: msg,
					Params:               params,
					FormName:             formName,
					FormState:            rt.FormStateSnapshot(formName),
				})
			}

		case "OpenUrl":
			args := rt.evalActionStepArgs(step)
			u := ""
			if len(args) >= 1 {
				u = toStringJS(args[0])
			}
			safeURL, allowed := validateOpenURL(u)
			if !allowed {
				continue
			}
			if onEvent != nil {
				onEvent(ActionEvent{
					Type:                 "open_url",
					HumanFriendlyMessage: "",
					Params:               map[string]any{"url": safeURL},
					FormName:             formName,
					FormState:            rt.FormStateSnapshot(formName),
				})
			}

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
			args := rt.evalActionStepArgs(step)
			params, valid := buildCustomActionParams(spec, args)
			if !valid {
				continue
			}
			if onEvent != nil {
				onEvent(ActionEvent{
					Type:                 spec.Name,
					HumanFriendlyMessage: "",
					Params:               params,
					FormName:             formName,
					FormState:            rt.FormStateSnapshot(formName),
				})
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
	ev := newEvalContext(doc.Library, doc.Statements, doc.Order, false, rt)
	if len(locals) > 0 {
		ev.locals = cloneLocals(locals)
	}
	return ev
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
	ev := newEvalContext(doc.Library, doc.Statements, doc.Order, false, rt)
	toolName := toStringJS(ev.evalExpr(md.ToolExpr, target, false))
	argsMap := toMapAny(ev.evalExpr(md.ArgsExpr, target, false))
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
	lib            *LibrarySpec
	stmts          map[string]*Statement
	order          []string
	streaming      bool
	rt             *Runtime
	stateDefaults  map[string]any
	queries        map[string]*QueryDef
	mutations      map[string]*MutationDef
	errors         []Diagnostic
	unresolved     map[string]bool
	reached        map[string]bool
	visiting       map[string]bool
	memo           map[stmtMemoKey]any
	locals         map[string]any
	depth          int
	steps          int
	eachIters      int
	stringBytes    int
	budgetExceeded bool
}

func validateOpenURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return "", false
	}
	return trimmed, true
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
		unresolved:    make(map[string]bool),
		reached:       make(map[string]bool),
		visiting:      make(map[string]bool),
		memo:          make(map[stmtMemoKey]any),
		locals:        make(map[string]any),
	}
	for _, name := range order {
		st := stmts[name]
		if st == nil {
			continue
		}
		switch st.Kind {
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
	for _, name := range order {
		st := stmts[name]
		if st != nil && st.Kind == StmtState {
			val := ev.evalStateDefault(st.Expr, name)
			ev.stateDefaults[name] = val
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
			return nil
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
		for _, ref := range collectExprRefs(qd.ToolExpr) {
			ev.markReachable(ref)
		}
		for _, ref := range collectExprRefs(qd.ArgsExpr) {
			ev.markReachable(ref)
		}
	}
	for _, md := range ev.mutations {
		for _, ref := range collectExprRefs(md.ToolExpr) {
			ev.markReachable(ref)
		}
		for _, ref := range collectExprRefs(md.ArgsExpr) {
			ev.markReachable(ref)
		}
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

	unresolved := make([]string, 0, len(ev.unresolved))
	for name := range ev.unresolved {
		unresolved = append(unresolved, name)
	}
	slices.Sort(unresolved)
	slices.Sort(orphans)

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

func (e *evalContext) markReachable(name string) {
	if e.reached[name] {
		return
	}
	st, ok := e.stmts[name]
	if !ok {
		return
	}
	e.reached[name] = true
	for _, ref := range collectExprRefs(st.Expr) {
		e.markReachable(ref)
	}
}

type omittedValue struct{}

var omitted = omittedValue{}

func (e *evalContext) evalStatement(name string, valuePos bool) any {
	st, ok := e.stmts[name]
	if !ok {
		e.unresolved[name] = true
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
		e.unresolved[name] = true
		if valuePos {
			return omitted
		}
		return nil
	}
	if e.budgetExceeded {
		return nil
	}
	mkey := stmtMemoKey{name: name, valuePos: valuePos}
	if len(e.locals) == 0 {
		if cached, hit := e.memo[mkey]; hit {
			return cached
		}
	}
	e.visiting[name] = true
	defer delete(e.visiting, name)
	val := e.evalExpr(st.Expr, name, valuePos)
	if cn, ok := val.(*ComponentNode); ok && cn.StatementID == "" {
		cn.StatementID = name
	}
	if len(e.locals) == 0 && !e.budgetExceeded {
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
		if _, exists := e.stateDefaults[name]; !exists {
			e.stateDefaults[name] = nil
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
		e.stateDefaults[name] = nil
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
	step := ActionStep{Action: call.Name, RawExprs: call.Args, locals: cloneLocals(e.locals)}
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
	step := ActionStep{Action: spec.Name, RawExprs: call.Args, locals: cloneLocals(e.locals)}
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
		locals:      cloneLocals(e.locals),
	}
}

func cloneLocals(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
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
	case "Sum":
		arr, ok := argAt(0).([]any)
		if !ok {
			return float64(0)
		}
		var sum float64
		for _, el := range arr {
			if !e.step(stmtID) {
				return float64(0)
			}
			sum += toNumber(el)
		}
		return sanitizeFiniteFloat(sum)
	case "Avg":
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
		return sanitizeFiniteFloat(sum / float64(len(arr)))
	case "Min":
		arr, ok := argAt(0).([]any)
		if !ok || len(arr) == 0 {
			return float64(0)
		}
		m := toNumber(arr[0])
		for _, el := range arr[1:] {
			if !e.step(stmtID) {
				return float64(0)
			}
			if n := toNumber(el); n < m {
				m = n
			}
		}
		return m
	case "Max":
		arr, ok := argAt(0).([]any)
		if !ok || len(arr) == 0 {
			return float64(0)
		}
		m := toNumber(arr[0])
		for _, el := range arr[1:] {
			if !e.step(stmtID) {
				return float64(0)
			}
			if n := toNumber(el); n > m {
				m = n
			}
		}
		return m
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
	prev, hadPrev := e.locals[varName]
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
		e.locals[varName] = el
		val := e.evalExpr(tmpl, stmtID, true)
		if val != omitted {
			out = append(out, val)
		}
	}
	if hadPrev {
		e.locals[varName] = prev
	} else {
		delete(e.locals, varName)
	}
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
	cur := v
	for _, part := range strings.Split(field, ".") {
		if e.budgetExceeded {
			return nil
		}
		cur = e.evalMemberAccess(cur, part, stmtID)
	}
	return cur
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
		if na < nb {
			return -1
		}
		if na > nb {
			return 1
		}
		return 0
	}
	sa := concatStringJS(a)
	sb := concatStringJS(b)
	return localeCompare(sa, sb)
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
		ba, bb := baseFoldRune(ra[i]), baseFoldRune(rb[i])
		if ba != bb {
			if ba < bb {
				return -1
			}
			return 1
		}
	}
	if len(ra) != len(rb) {
		if len(ra) < len(rb) {
			return -1
		}
		return 1
	}
	for i := 0; i < n; i++ {
		if ra[i] != rb[i] {
			la, lb := unicode.IsLower(ra[i]), unicode.IsLower(rb[i])
			if la != lb {
				if la {
					return -1
				}
				return 1
			}
			if ra[i] < rb[i] {
				return -1
			}
			return 1
		}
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
		b.bytes += len(x.Type) + 32
		if b.bytes > maxSummarizeBytes {
			b.exceeded = true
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
			if b.exceeded {
				break
			}
			b.bytes += len(k) + 4
			if b.bytes > maxSummarizeBytes {
				b.exceeded = true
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
		b.bytes += len(x.Var) + 18
		if b.bytes > maxSummarizeBytes {
			b.exceeded = true
			return nil
		}
		return map[string]any{"$binding": x.Var}
	case *ActionPlan:
		steps := make([]map[string]any, 0, min(len(x.Actions), maxSummarizeNodes))
		for _, st := range x.Actions {
			if b.exceeded {
				break
			}
			b.bytes += len(st.Action) + 24
			if b.bytes > maxSummarizeBytes {
				b.exceeded = true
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
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out := make(map[string]any, len(keys))
		for _, k := range keys {
			if b.exceeded {
				break
			}
			b.bytes += len(k) + 4
			if b.bytes > maxSummarizeBytes {
				b.exceeded = true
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
		b.bytes += len(x) + 4
		if b.bytes > maxSummarizeBytes {
			b.exceeded = true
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
