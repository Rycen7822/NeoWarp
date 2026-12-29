package openui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/core/openuilang"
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

func WrapToolHandler(fn ToolHandler) ToolHandlerCtx {
	if fn == nil {
		return nil
	}
	return func(_ context.Context, tool string, args map[string]any) (any, error) {
		return fn(tool, args)
	}
}

func IsPositiveRefresh(sec float64) bool {
	return sec > 0 && !math.IsNaN(sec) && !math.IsInf(sec, 0)
}

func cloneValue(v any, depth int) any {
	if depth > 32 || v == nil {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneValue(val, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneValue(item, depth+1)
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

func CloneSnapshotValue(v any) any {
	return cloneValue(v, 0)
}

func CloneToolArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	out, _ := cloneValue(args, 0).(map[string]any)
	return out
}

func InspectLiveResult(res any) (status, updatedAt string) {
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

func EvalToolTarget(doc *Document, state EvalStateProvider, id string, toolExpr, argsExpr Expr) (string, map[string]any) {
	ev := newDocEvalContext(doc, state, false, nil)
	return toStringJS(ev.evalExpr(toolExpr, id, false)), toMapAny(ev.evalExpr(argsExpr, id, false))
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

func QueryDefSignature(qd *QueryDef) string {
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

func CollectQueryDeps(doc *Document, qd *QueryDef) []string {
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

func TopoOrderQueries(doc *Document) ([]string, map[string][]string) {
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
		deps := CollectQueryDeps(doc, doc.Queries[name])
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

func BuildCustomActionParams(spec *ActionSpec, args []any) (map[string]any, bool) {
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

type ActionStepHost interface {
	EvalStateProvider
	CurrentDocument() *Document
	SetState(stateVar string, val any)
	ResetState(vars ...string)
	FormStateSnapshot(formName string) map[string]any
}

func EvalActionStepArgs(doc *Document, state EvalStateProvider, step ActionStep) []any {
	if len(step.RawExprs) == 0 || doc == nil {
		return step.Args
	}
	ev := newDocEvalContext(doc, state, false, step.locals)
	out := make([]any, len(step.RawExprs))
	for i, ex := range step.RawExprs {
		out[i] = ev.evalValue(ex, "")
	}
	return out
}

func DispatchActionStep(host ActionStepHost, step ActionStep, formName string, onEvent func(ActionEvent)) {
	emit := func(typ, msg string, params map[string]any) {
		if onEvent != nil {
			onEvent(ActionEvent{
				Type:                 typ,
				HumanFriendlyMessage: msg,
				Params:               params,
				FormName:             formName,
				FormState:            host.FormStateSnapshot(formName),
			})
		}
	}
	dispatchCustom := func(doc *Document) bool {
		if doc == nil || doc.Library == nil {
			return false
		}
		spec, ok := doc.Library.LookupAction(step.Action)
		if !ok {
			return false
		}
		if params, valid := BuildCustomActionParams(spec, EvalActionStepArgs(doc, host, step)); valid {
			emit(spec.Name, "", params)
		}
		return true
	}
	switch step.Action {
	case "Set":
		if len(step.Args) >= 2 {
			if varName, ok := step.Args[0].(string); ok && strings.HasPrefix(varName, "$") {
				val := step.Args[1]
				if len(step.RawExprs) >= 2 {
					if doc := host.CurrentDocument(); doc != nil {
						val = newDocEvalContext(doc, host, false, step.locals).evalValue(step.RawExprs[1], "")
					}
				}
				if val == omitted {
					val = nil
				}
				host.SetState(varName, val)
			}
		}
	case "Reset":
		var names []string
		for _, a := range step.Args {
			if s, ok := a.(string); ok && strings.HasPrefix(s, "$") {
				names = append(names, s)
			}
		}
		host.ResetState(names...)
	case "ToAssistant":
		args := EvalActionStepArgs(host.CurrentDocument(), host, step)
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
		args := EvalActionStepArgs(host.CurrentDocument(), host, step)
		u := ""
		if len(args) >= 1 {
			u = toStringJS(args[0])
		}
		if safeURL, allowed := SafeOpenURL(u); allowed {
			emit("open_url", "", map[string]any{"url": safeURL})
		}
	case "CopyToClipboard":
		doc := host.CurrentDocument()
		if dispatchCustom(doc) {
			return
		}
		args := EvalActionStepArgs(doc, host, step)
		text := ""
		if len(args) >= 1 && args[0] != nil {
			text = toStringJS(args[0])
		}
		emit("copy_to_clipboard", "", map[string]any{"text": text})
	default:
		dispatchCustom(host.CurrentDocument())
	}
}

func SafeOpenURL(raw string) (string, bool) {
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

func ExtractContextStateMap(rawOrJSON string) map[string]any {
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
		lines := make([]string, 0, len(flat))
		for _, k := range slices.Sorted(maps.Keys(flat)) {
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
