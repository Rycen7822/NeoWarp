package openui

import (
	"maps"
	"slices"
	"strings"
)

// StatementProvenance records the statically traced upstream data lineage for
// one OpenUI statement or component: upstream Query statement IDs, referenced
// $state variables, intermediate formula statement IDs, and child components.
type StatementProvenance struct {
	StatementID string            `json:"statementId"`
	Component   string            `json:"component,omitempty"`
	Queries     []string          `json:"queries,omitempty"`
	StateVars   []string          `json:"stateVars,omitempty"`
	Formulas    []string          `json:"formulas,omitempty"`
	FormulaText map[string]string `json:"formulaText,omitempty"`
	Children    []string          `json:"children,omitempty"`
}

// TraceDataSources statically walks doc.Statements to map each statement and
// component to its upstream Query IDs, $state variables, and intermediate
// formula statement IDs. Mutations and Action expressions are excluded as data
// sources. Cycles and deep ASTs terminate deterministically.
func TraceDataSources(doc *Document) map[string]StatementProvenance {
	out := make(map[string]StatementProvenance)
	if doc == nil || len(doc.Statements) == 0 {
		return out
	}
	tr := &provenanceTracer{
		doc:       doc,
		lib:       doc.Library,
		cache:     make(map[string]provSet, len(doc.Statements)),
		visiting:  make(map[string]bool, len(doc.Statements)),
		compCache: make(map[string]string, len(doc.Statements)),
	}
	names := doc.Order
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(doc.Statements))
	}
	for _, name := range names {
		st := doc.Statements[name]
		if st == nil || st.Kind == StmtMutation || st.Kind == StmtState {
			continue
		}
		found := tr.traceStatement(name)
		prov := StatementProvenance{
			StatementID: name,
			Component:   tr.componentName(name),
			Queries:     sortedSetKeys(found.queries),
			StateVars:   sortedSetKeys(found.stateVars),
			Formulas:    sortedSetKeys(found.formulas),
			Children:    sortedSetKeys(found.children),
		}
		if len(prov.Formulas) > 0 {
			prov.FormulaText = make(map[string]string, len(prov.Formulas))
			for _, fid := range prov.Formulas {
				if fst := doc.Statements[fid]; fst != nil {
					prov.FormulaText[fid] = extractFormulaRHS(fst.Raw)
				}
			}
		}
		out[name] = prov
	}
	return out
}

type provSet struct {
	queries   map[string]bool
	stateVars map[string]bool
	formulas  map[string]bool
	children  map[string]bool
}

func newProvSet() provSet {
	return provSet{
		queries:   make(map[string]bool),
		stateVars: make(map[string]bool),
		formulas:  make(map[string]bool),
		children:  make(map[string]bool),
	}
}

func (p *provSet) merge(other provSet, includeChildren bool) {
	for k := range other.queries {
		p.queries[k] = true
	}
	for k := range other.stateVars {
		p.stateVars[k] = true
	}
	for k := range other.formulas {
		p.formulas[k] = true
	}
	if includeChildren {
		for k := range other.children {
			p.children[k] = true
		}
	}
}

type loopBinding struct {
	list  Expr
	outer map[string]loopBinding
}

type provenanceTracer struct {
	doc       *Document
	lib       *LibrarySpec
	cache     map[string]provSet
	visiting  map[string]bool
	compCache map[string]string
}

func (tr *provenanceTracer) isActionCall(call *CallExpr) bool {
	if call == nil {
		return false
	}
	if call.Name == "Action" {
		return true
	}
	if !call.IsFunc {
		return false
	}
	if isBuiltinAction(call.Name) || call.Name == "CopyToClipboard" {
		return true
	}
	if tr.lib != nil {
		if _, ok := tr.lib.LookupAction(call.Name); ok {
			return true
		}
	}
	return false
}

func (tr *provenanceTracer) isComponentCall(call *CallExpr) bool {
	if call == nil || call.IsFunc {
		return false
	}
	switch call.Name {
	case "Query", "Mutation", "Action":
		return false
	}
	return true
}

func (tr *provenanceTracer) componentName(stmtID string) string {
	if cached, ok := tr.compCache[stmtID]; ok {
		return cached
	}
	seen := map[string]bool{stmtID: true}
	cur := tr.doc.Statements[stmtID]
	name := ""
	for cur != nil && cur.Kind == StmtValue {
		if call, ok := cur.Expr.(*CallExpr); ok && tr.isComponentCall(call) {
			name = call.Name
			break
		}
		ref, ok := cur.Expr.(*RefExpr)
		if !ok || seen[ref.Name] {
			break
		}
		seen[ref.Name] = true
		cur = tr.doc.Statements[ref.Name]
	}
	tr.compCache[stmtID] = name
	return name
}

func (tr *provenanceTracer) traceStatement(name string) provSet {
	if cached, ok := tr.cache[name]; ok {
		return cached
	}
	if tr.visiting[name] {
		return newProvSet()
	}
	st, ok := tr.doc.Statements[name]
	if !ok || st == nil {
		return newProvSet()
	}
	tr.visiting[name] = true
	defer delete(tr.visiting, name)

	out := newProvSet()
	switch st.Kind {
	case StmtQuery:
		out.queries[name] = true
		if call, ok := st.Expr.(*CallExpr); ok {
			limit := min(2, len(call.Args))
			for i := 0; i < limit; i++ {
				tr.walk(call.Args[i], nil, &out, 0)
			}
		}
	case StmtMutation:
	case StmtState:
		out.stateVars[name] = true
		tr.walk(st.Expr, nil, &out, 0)
	case StmtValue:
		tr.walk(st.Expr, nil, &out, 0)
	}
	tr.cache[name] = out
	return out
}

func (tr *provenanceTracer) walk(expr Expr, binds map[string]loopBinding, out *provSet, depth int) {
	if expr == nil || depth >= maxParseDepth {
		return
	}
	depth++
	switch x := expr.(type) {
	case *RefExpr:
		if strings.HasPrefix(x.Name, "$") {
			out.stateVars[x.Name] = true
			return
		}
		if b, bound := binds[x.Name]; bound {
			tr.walk(b.list, b.outer, out, depth)
			return
		}
		target, exists := tr.doc.Statements[x.Name]
		if !exists || target == nil || target.Kind == StmtMutation {
			return
		}
		if target.Kind == StmtQuery {
			sub := tr.traceStatement(x.Name)
			out.merge(sub, false)
			return
		}
		if target.Kind == StmtState {
			out.stateVars[x.Name] = true
			return
		}
		sub := tr.traceStatement(x.Name)
		if tr.componentName(x.Name) != "" {
			out.children[x.Name] = true
			out.merge(sub, false)
			return
		}
		out.formulas[x.Name] = true
		out.merge(sub, false)

	case *BindAssignExpr:
		if strings.HasPrefix(x.Name, "$") {
			out.stateVars[x.Name] = true
		}
		tr.walk(x.Value, binds, out, depth)

	case *ArrayExpr:
		for _, el := range x.Elements {
			tr.walk(el, binds, out, depth)
		}

	case *ObjectExpr:
		for _, ent := range x.Entries {
			tr.walk(ent.Value, binds, out, depth)
		}

	case *UnaryExpr:
		tr.walk(x.Operand, binds, out, depth)

	case *BinaryExpr:
		tr.walk(x.Left, binds, out, depth)
		tr.walk(x.Right, binds, out, depth)

	case *TernaryExpr:
		tr.walk(x.Cond, binds, out, depth)
		tr.walk(x.Then, binds, out, depth)
		tr.walk(x.Else, binds, out, depth)

	case *MemberExpr:
		tr.walk(x.Target, binds, out, depth)

	case *IndexExpr:
		tr.walk(x.Target, binds, out, depth)
		tr.walk(x.Index, binds, out, depth)

	case *CallExpr:
		if tr.isActionCall(x) {
			return
		}
		if x.IsFunc && x.Name == "Each" && len(x.Args) >= 3 {
			tr.walk(x.Args[0], binds, out, depth)
			inner := maps.Clone(binds)
			if inner == nil {
				inner = make(map[string]loopBinding, 1)
			}
			if varName := extractEachVarName(x.Args[1]); varName != "" {
				inner[varName] = loopBinding{list: x.Args[0], outer: binds}
			}
			for i := 2; i < len(x.Args); i++ {
				tr.walk(x.Args[i], inner, out, depth)
			}
			return
		}
		for _, arg := range x.Args {
			tr.walk(arg, binds, out, depth)
		}
	}
}

func extractEachVarName(expr Expr) string {
	switch x := expr.(type) {
	case *LiteralExpr:
		if s, ok := x.Value.(string); ok {
			return s
		}
	case *RefExpr:
		return x.Name
	}
	return ""
}

func extractFormulaRHS(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if _, rhs, ok := strings.Cut(trimmed, "="); ok {
		return strings.TrimSpace(rhs)
	}
	return trimmed
}

func sortedSetKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(m))
}
