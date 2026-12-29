package openui

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxEvalDepth           = 128
	maxEvalSteps           = 10000
	maxEachIterations      = 1000
	maxEachTotalIterations = 5000
	maxStringBytes         = 256 * 1024
	maxTotalStringBytes    = 2 * 1024 * 1024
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
	state            EvalStateProvider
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

// Evaluator evaluates OpenUI expressions against a Document and optional EvalStateProvider.
type Evaluator struct {
	ctx *evalContext
}

func NewDocEvaluator(doc *Document, state EvalStateProvider, streaming bool, locals map[string]any) *Evaluator {
	return &Evaluator{ctx: newDocEvalContext(doc, state, streaming, locals)}
}

func (ev *Evaluator) EvalExpr(expr Expr, stmtID string, valuePos bool) any {
	if ev == nil || ev.ctx == nil {
		return nil
	}
	return ev.ctx.evalExpr(expr, stmtID, valuePos)
}

func (ev *Evaluator) EvalValue(expr Expr, stmtID string) any {
	if ev == nil || ev.ctx == nil {
		return nil
	}
	return ev.ctx.evalValue(expr, stmtID)
}

func (ev *Evaluator) EvalComponentCall(call *CallExpr, stmtID string, valuePos bool) any {
	if ev == nil || ev.ctx == nil {
		return nil
	}
	return ev.ctx.evalComponentCall(call, stmtID, valuePos)
}

func (ev *Evaluator) Ready() bool {
	return ev != nil && ev.ctx != nil && ev.ctx.stmts != nil
}

func (ev *Evaluator) ResetMemo() {
	if ev == nil || ev.ctx == nil {
		return
	}
	clear(ev.ctx.memo)
	clear(ev.ctx.visiting)
	clear(ev.ctx.unresolved)
	ev.ctx.errors = ev.ctx.errors[:0]
}

func (ev *Evaluator) ResetBudget() {
	if ev == nil || ev.ctx == nil {
		return
	}
	ev.ctx.depth = 0
	ev.ctx.steps = 0
	ev.ctx.eachIters = 0
	ev.ctx.stringBytes = 0
	ev.ctx.budgetExceeded = false
}

func EvaluateStatements(
	lib *LibrarySpec,
	stmts map[string]*Statement,
	order []string,
	incomplete bool,
	streaming bool,
	state EvalStateProvider,
) *Document {
	return evaluateParsedStatements(lib, stmts, order, incomplete, streaming, state)
}

func ApplyPropFallback(dst map[string]any, ps PropSpec, onMissingRequired func()) bool {
	return applyPropFallback(dst, ps, onMissingRequired)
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

func newDocEvalContext(doc *Document, state EvalStateProvider, streaming bool, locals map[string]any) *evalContext {
	lib := doc.Library
	if lib == nil {
		lib = DefaultNeoWarpLibrary()
	}
	return &evalContext{
		lib:              lib,
		stmts:            doc.Statements,
		order:            doc.Order,
		streaming:        streaming,
		state:            state,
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
	state EvalStateProvider,
) *evalContext {
	if lib == nil {
		lib = DefaultNeoWarpLibrary()
	}
	ev := &evalContext{
		lib:           lib,
		stmts:         stmts,
		order:         order,
		streaming:     streaming,
		state:         state,
		stateDefaults: make(map[string]any),
		queries:       make(map[string]*QueryDef),
		mutations:     make(map[string]*MutationDef),
	}
	hasState := false
	hasQueryRefresh := false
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
					qd.RefreshExpr = call.Args[3]
					hasQueryRefresh = true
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
	if hasQueryRefresh {
		for _, name := range order {
			if qd := ev.queries[name]; qd != nil && qd.RefreshExpr != nil {
				qd.RefreshSeconds = toNumber(ev.evalExpr(qd.RefreshExpr, name, false))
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
	state EvalStateProvider,
) *Document {
	ev := newEvalContext(lib, stmts, order, streaming, state)

	for _, qd := range ev.queries {
		ev.markExprReachable(qd.ToolExpr)
		ev.markExprReachable(qd.ArgsExpr)
		ev.markExprReachable(qd.RefreshExpr)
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
		if e.state != nil {
			if res, loaded := e.state.ReadQuery(name); loaded {
				return res
			}
		}
		if qd := e.queries[name]; qd != nil && qd.DefaultExpr != nil {
			return e.evalExpr(qd.DefaultExpr, name, false)
		}
		return nil
	}
	if st.Kind == StmtMutation {
		if e.state != nil {
			if status, data, errMsg, ok := e.state.ReadMutation(name); ok {
				return map[string]any{"status": status, "data": data, "error": errMsg}
			}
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
	if e.state != nil {
		if !e.readOnlyDefaults {
			if _, exists := e.stateDefaults[name]; !exists {
				e.stateDefaults[name] = nil
			}
		}
		if val, ok := e.state.ReadState(name); ok {
			return val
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

func normalizePropKey(key string) string {
	if !strings.Contains(key, "-") && !strings.Contains(key, "_") {
		return key
	}
	var b strings.Builder
	b.Grow(len(key))
	upperNext := false
	for i := 0; i < len(key); i++ {
		ch := key[i]
		if ch == '-' || ch == '_' {
			upperNext = true
			continue
		}
		if upperNext && ch >= 'a' && ch <= 'z' {
			ch -= 'a' - 'A'
		}
		upperNext = false
		b.WriteByte(ch)
	}
	return b.String()
}

func matchObjectProps(obj *ObjectExpr, props []PropSpec) ([]Expr, bool) {
	if obj == nil || len(obj.Entries) == 0 || len(props) == 0 {
		return nil, false
	}
	idxByName := make(map[string]int, len(props))
	idxByLower := make(map[string]int, len(props))
	for i, ps := range props {
		idxByName[ps.Name] = i
		idxByLower[strings.ToLower(ps.Name)] = i
	}
	out := make([]Expr, len(props))
	matched := 0
	for _, ent := range obj.Entries {
		idx, ok := idxByName[ent.Key]
		if !ok {
			norm := normalizePropKey(ent.Key)
			idx, ok = idxByName[norm]
			if !ok {
				idx, ok = idxByLower[strings.ToLower(norm)]
			}
		}
		if ok {
			out[idx] = ent.Value
			matched++
		}
	}
	if matched == 0 {
		return nil, false
	}
	return out, true
}

func ResolveComponentArgExprs(call *CallExpr, spec *ComponentSpec) ([]Expr, bool) {
	return resolveComponentArgExprs(call, spec)
}

func resolveComponentArgExprs(call *CallExpr, spec *ComponentSpec) ([]Expr, bool) {
	if call == nil || spec == nil || len(spec.Props) == 0 {
		return nil, false
	}
	if len(call.Args) == 1 {
		if obj, isObj := call.Args[0].(*ObjectExpr); isObj && spec.Props[0].Type != "object" {
			if mapped, ok := matchObjectProps(obj, spec.Props); ok {
				return mapped, true
			}
		}
	}
	if len(call.Args) == 2 && len(spec.Props) >= 2 && spec.Props[1].Type != "object" {
		if obj, isObj := call.Args[1].(*ObjectExpr); isObj {
			if tail, ok := matchObjectProps(obj, spec.Props[1:]); ok {
				out := make([]Expr, len(spec.Props))
				out[0] = call.Args[0]
				copy(out[1:], tail)
				return out, true
			}
		}
	}
	return call.Args, false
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

	argExprs, namedObj := resolveComponentArgExprs(call, spec)
	if !namedObj && len(call.Args) > len(spec.Props) {
		e.addDiag("parser", "excess-args", stmtID, spec.Name, "", fmt.Sprintf("Too many arguments for %s", spec.Name))
	}

	props := make(map[string]any, len(spec.Props))
	for i, ps := range spec.Props {
		if i >= len(argExprs) || argExprs[i] == nil {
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

		argExpr := argExprs[i]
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

func ValueMatchesType(val any, ps PropSpec, streaming bool) bool {
	return valueMatchesType(val, ps, streaming)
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

func IsBuiltinFunc(name string) bool {
	return isBuiltinFunc(name)
}

func isBuiltinFunc(name string) bool {
	switch name {
	case "Count", "First", "Last", "Sum", "Avg", "Min", "Max",
		"Filter", "Sort", "Round", "Abs", "Floor", "Ceil", "Each":
		return true
	}
	return false
}

func IsBuiltinAction(name string) bool {
	return isBuiltinAction(name)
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

func LocaleCompare(a, b string) int {
	return localeCompare(a, b)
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

func SanitizeFiniteFloat(f float64) float64 { return sanitizeFiniteFloat(f) }
func ToNumber(v any) float64                { return toNumber(v) }
func ToBool(v any) bool                     { return toBool(v) }
func ToStringJS(v any) string               { return toStringJS(v) }
func ConcatStringJS(v any) string           { return concatStringJS(v) }
func FormatNumberJS(n float64) string       { return formatNumberJS(n) }
func ToMapAny(v any) map[string]any         { return toMapAny(v) }

func toMapAny(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}
