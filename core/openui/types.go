package openui

import (
	"context"
	"maps"
	"slices"
)

type ComponentNode struct {
	Type        string
	StatementID string
	Props       map[string]any
	rawExpr     *CallExpr
	locals      map[string]any
}

func (n *ComponentNode) RawExpr() *CallExpr {
	if n == nil {
		return nil
	}
	return n.rawExpr
}

func (n *ComponentNode) Locals() map[string]any {
	if n == nil {
		return nil
	}
	return n.locals
}

type BindingRef struct {
	Var string
}

type ActionStep struct {
	Action   string
	Args     []any
	RawExprs []Expr
	locals   map[string]any
}

func (s ActionStep) Locals() map[string]any {
	return s.locals
}

// EvalStateProvider exposes live $state, Query, and Mutation values during evaluation.
type EvalStateProvider interface {
	ReadState(name string) (val any, ok bool)
	ReadQuery(name string) (val any, loaded bool)
	ReadMutation(name string) (status string, data any, errMsg any, ok bool)
}

type ActionPlan struct {
	Actions []ActionStep
}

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
	RefreshExpr    Expr
	RefreshSeconds float64
}

type MutationDef struct {
	ID       string
	ToolExpr Expr
	ArgsExpr Expr
}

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

type FormFieldValue struct {
	Value         any    `json:"value"`
	ComponentType string `json:"componentType"`
}

// ActionEvent is a typed host-handled event; renderers never perform shell/network/URL side effects directly.
type ActionEvent struct {
	Type                 string         `json:"type"`
	HumanFriendlyMessage string         `json:"humanFriendlyMessage"`
	Params               map[string]any `json:"params,omitempty"`
	FormName             string         `json:"formName,omitempty"`
	FormState            map[string]any `json:"formState,omitempty"`
}

type ToolCallRecord struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args"`
}

type ToolHandler func(tool string, args map[string]any) (any, error)

type ToolHandlerCtx func(ctx context.Context, tool string, args map[string]any) (any, error)

type LivePolicy struct {
	MinRefreshSeconds   int
	IdleSlowdownSeconds int
	AutoPauseInactive   bool
	MaxPollingQueries   int
}

func DefaultLivePolicy() LivePolicy {
	return LivePolicy{
		MinRefreshSeconds:   1,
		IdleSlowdownSeconds: 30,
		AutoPauseInactive:   true,
		MaxPollingQueries:   8,
	}
}

func (p LivePolicy) Normalize() LivePolicy {
	if p.MinRefreshSeconds < 1 {
		p.MinRefreshSeconds = 1
	} else if p.MinRefreshSeconds > 3600 {
		p.MinRefreshSeconds = 3600
	}
	if p.IdleSlowdownSeconds < 0 {
		p.IdleSlowdownSeconds = 0
	}
	if p.MaxPollingQueries <= 0 {
		p.MaxPollingQueries = 8
	} else if p.MaxPollingQueries > 16 {
		p.MaxPollingQueries = 16
	}
	return p
}

type LiveQuerySummary struct {
	Status      string
	IntervalSec int
	LastUpdated string
	ErrorCount  int
	ActiveCount int
	Paused      bool
}

type MutationResult struct {
	Status string
	Data   any
	ErrMsg any
}

type OmittedValue struct{}

var Omitted = OmittedValue{}

func IsOmitted(v any) bool {
	_, ok := v.(OmittedValue)
	return ok
}

var omitted = Omitted

const (
	maxSummarizeNodes = 5000
	maxSummarizeBytes = 256 * 1024
)

// Summarize produces the canonical OpenUI 1.0 Appendix B conformance summary.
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

func SummarizeValue(v any) any {
	return summarizeValue(v)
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
