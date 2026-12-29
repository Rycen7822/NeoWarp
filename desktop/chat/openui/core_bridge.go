package openui

import (
	"context"
	"time"

	coreopenui "github.com/Rycen7822/NeoWarp/core/openui"
	"github.com/Rycen7822/NeoWarp/core/openuilang"
)

type (
	PropSpec              = coreopenui.PropSpec
	ComponentSpec         = coreopenui.ComponentSpec
	FunctionSpec          = coreopenui.FunctionSpec
	ActionSpec            = coreopenui.ActionSpec
	LibrarySpec           = coreopenui.LibrarySpec
	ComponentNode         = coreopenui.ComponentNode
	BindingRef            = coreopenui.BindingRef
	ActionStep            = coreopenui.ActionStep
	ActionPlan            = coreopenui.ActionPlan
	Diagnostic            = coreopenui.Diagnostic
	QueryDef              = coreopenui.QueryDef
	MutationDef           = coreopenui.MutationDef
	Document              = coreopenui.Document
	FormFieldValue        = coreopenui.FormFieldValue
	ActionEvent           = coreopenui.ActionEvent
	ToolCallRecord        = coreopenui.ToolCallRecord
	ToolHandler           = coreopenui.ToolHandler
	ToolHandlerCtx        = coreopenui.ToolHandlerCtx
	LivePolicy            = coreopenui.LivePolicy
	LiveQuerySummary      = coreopenui.LiveQuerySummary
	StatementProvenance   = coreopenui.StatementProvenance
	StreamParser          = coreopenui.StreamParser
	HeadlessRuntime       = coreopenui.HeadlessRuntime
	SurfaceBlockKind      = coreopenui.SurfaceBlockKind
	SurfaceModel          = coreopenui.SurfaceModel
	SurfaceBlock          = coreopenui.SurfaceBlock
	SurfaceMetric         = coreopenui.SurfaceMetric
	SurfaceProgress       = coreopenui.SurfaceProgress
	SurfaceCollapsible    = coreopenui.SurfaceCollapsible
	SurfaceTableColumn    = coreopenui.SurfaceTableColumn
	SurfaceTable          = coreopenui.SurfaceTable
	SurfaceChartPoint     = coreopenui.SurfaceChartPoint
	SurfaceChartSeries    = coreopenui.SurfaceChartSeries
	SurfaceChart          = coreopenui.SurfaceChart
	SurfaceVisualFallback = coreopenui.SurfaceVisualFallback
	SurfaceFormOption     = coreopenui.SurfaceFormOption
	SurfaceFormField      = coreopenui.SurfaceFormField
	SurfaceForm           = coreopenui.SurfaceForm
	SurfaceAction         = coreopenui.SurfaceAction

	StmtKind       = openuilang.StmtKind
	Expr           = openuilang.Expr
	LiteralExpr    = openuilang.LiteralExpr
	RefExpr        = openuilang.RefExpr
	ArrayExpr      = openuilang.ArrayExpr
	ObjectEntry    = openuilang.ObjectEntry
	ObjectExpr     = openuilang.ObjectExpr
	CallExpr       = openuilang.CallExpr
	UnaryExpr      = openuilang.UnaryExpr
	BinaryExpr     = openuilang.BinaryExpr
	TernaryExpr    = openuilang.TernaryExpr
	MemberExpr     = openuilang.MemberExpr
	IndexExpr      = openuilang.IndexExpr
	BindAssignExpr = openuilang.BindAssignExpr
	Statement      = openuilang.Statement

	omittedValue   = coreopenui.OmittedValue
	mutationResult = coreopenui.MutationResult
	parsedDate     = coreopenui.ParsedDate
)

const (
	StmtValue     = openuilang.StmtValue
	StmtState     = openuilang.StmtState
	StmtQuery     = openuilang.StmtQuery
	StmtMutation  = openuilang.StmtMutation
	maxParseDepth = coreopenui.MaxParseDepth
)

var (
	omitted = coreopenui.Omitted
	nowFunc = time.Now
)

func init() {
	coreopenui.NowFunc = func() time.Time {
		return nowFunc()
	}
}

func ParseLibrarySpecJSON(data []byte) (*LibrarySpec, error) {
	return coreopenui.ParseLibrarySpecJSON(data)
}
func DefaultNeoWarpLibrary() *LibrarySpec { return coreopenui.DefaultNeoWarpLibrary() }
func ValidateField(rules map[string]any, value any) (bool, string) {
	return coreopenui.ValidateField(rules, value)
}
func DefaultLivePolicy() LivePolicy   { return coreopenui.DefaultLivePolicy() }
func PrepareSource(raw string) string { return coreopenui.PrepareSource(raw) }
func SplitStatements(prepared string, eof bool) ([]string, string) {
	return coreopenui.SplitStatements(prepared, eof)
}
func ImplicitClose(src string) (string, bool)      { return coreopenui.ImplicitClose(src) }
func ParseStatement(raw string) (*Statement, bool) { return coreopenui.ParseStatement(raw) }
func MergePatch(baseSource, patchSource string) (string, []string) {
	return coreopenui.MergePatch(baseSource, patchSource)
}
func SerializeTree(root *ComponentNode, lib *LibrarySpec, stateDefaults map[string]any) string {
	return coreopenui.SerializeTree(root, lib, stateDefaults)
}
func HasStdlibFunction(name string) bool                   { return coreopenui.HasStdlibFunction(name) }
func StdlibFunctionNames() []string                        { return coreopenui.StdlibFunctionNames() }
func ParseBatch(lib *LibrarySpec, source string) *Document { return coreopenui.ParseBatch(lib, source) }
func NewStreamParser(lib *LibrarySpec) *StreamParser       { return coreopenui.NewStreamParser(lib) }
func RepairOpenUISource(src string) (string, []string)     { return coreopenui.RepairOpenUISource(src) }
func SettleStreamingValue(v any, streaming bool) any {
	return coreopenui.SettleStreamingValue(v, streaming)
}
func SettleStreamingRows(rows []any, streaming bool) []any {
	return coreopenui.SettleStreamingRows(rows, streaming)
}
func TraceDataSources(doc *Document) map[string]StatementProvenance {
	return coreopenui.TraceDataSources(doc)
}
func WithForcedRefresh(ctx context.Context) context.Context { return coreopenui.WithForcedRefresh(ctx) }
func IsForcedRefresh(ctx context.Context) bool              { return coreopenui.IsForcedRefresh(ctx) }
func SafeOpenURL(raw string) (string, bool)                 { return coreopenui.SafeOpenURL(raw) }
func validateOpenURL(raw string) (string, bool)             { return coreopenui.SafeOpenURL(raw) }
func ExtractOpenUIContext(raw string) (string, bool)        { return coreopenui.ExtractOpenUIContext(raw) }
func ParseOpenUIContext(raw string) (any, string, bool)     { return coreopenui.ParseOpenUIContext(raw) }
func FormatOpenUIContext(content string, ctx any, includeEnd bool) (string, error) {
	return coreopenui.FormatOpenUIContext(content, ctx, includeEnd)
}
func ParseBatchWithContext(lib *LibrarySpec, source string) *Document {
	return coreopenui.ParseBatchWithContext(lib, source)
}
func FormatActionMessage(ev ActionEvent) string { return coreopenui.FormatActionMessage(ev) }
func NewHeadlessRuntime(tools ToolHandler) *HeadlessRuntime {
	return coreopenui.NewHeadlessRuntime(tools)
}
func NewHeadlessRuntimeCtx(tools ToolHandlerCtx) *HeadlessRuntime {
	return coreopenui.NewHeadlessRuntimeCtx(tools)
}
func ExtractSurface(doc *Document, rt *HeadlessRuntime, surfaceID, title, subtitle string) SurfaceModel {
	return coreopenui.ExtractSurface(doc, rt, surfaceID, title, subtitle)
}

func walkExpr(e Expr, depth int, pre func(Expr, int) bool) { openuilang.WalkExpr(e, depth, pre) }
func serializeValue(v any, lib *LibrarySpec) string        { return coreopenui.SerializeValue(v, lib) }
func summarizeValue(v any) any                             { return coreopenui.SummarizeValue(v) }
func toStringJS(v any) string                              { return coreopenui.ToStringJS(v) }
func concatStringJS(v any) string                          { return coreopenui.ConcatStringJS(v) }
func formatNumberJS(n float64) string                      { return coreopenui.FormatNumberJS(n) }
func toNumber(v any) float64                               { return coreopenui.ToNumber(v) }
func toBool(v any) bool                                    { return coreopenui.ToBool(v) }
func toMapAny(v any) map[string]any                        { return coreopenui.ToMapAny(v) }
func localeCompare(a, b string) int                        { return coreopenui.LocaleCompare(a, b) }
func stdNum(v any) (float64, bool)                         { return coreopenui.ParseNumber(v) }
func parseColorChannels(raw string) ([3]int, bool)         { return coreopenui.ParseColorChannels(raw) }
func looksLikeISODate(v any) bool                          { return coreopenui.LooksLikeISODate(v) }
func parseDateInput(v any) (parsedDate, error)             { return coreopenui.ParseDateInput(v) }
func formatGroupedNumber(n float64, minFrac, maxFrac int) string {
	return coreopenui.FormatGroupedNumber(n, minFrac, maxFrac)
}
func fnFormat(_ any, _ string, args []any) (any, error) {
	if len(args) < 2 {
		return nil, nil
	}
	kind, _ := args[1].(string)
	return coreopenui.FormatValue(args[0], kind)
}
func fnAllocate(_ any, _ string, args []any) (any, error) {
	if len(args) < 3 {
		return nil, nil
	}
	total := coreopenui.ToNumber(args[0])
	weights, _ := args[1].([]any)
	dec := coreopenui.ToNumber(args[2])
	return coreopenui.AllocateShares(total, weights, dec)
}
func isBuiltinAction(name string) bool { return coreopenui.IsBuiltinAction(name) }
func resolveComponentArgExprs(call *CallExpr, spec *ComponentSpec) ([]Expr, bool) {
	return coreopenui.ResolveComponentArgExprs(call, spec)
}
func valueMatchesType(val any, ps PropSpec, streaming bool) bool {
	return coreopenui.ValueMatchesType(val, ps, streaming)
}
func applyPropFallback(dst map[string]any, ps PropSpec, onMissingRequired func()) bool {
	return coreopenui.ApplyPropFallback(dst, ps, onMissingRequired)
}
func evaluateParsedStatements(
	lib *LibrarySpec,
	stmts map[string]*Statement,
	order []string,
	incomplete bool,
	streaming bool,
	rt *Runtime,
) *Document {
	var state coreopenui.EvalStateProvider
	if rt != nil {
		state = rt
	}
	return coreopenui.EvaluateStatements(lib, stmts, order, incomplete, streaming, state)
}
func newDocEvalContext(doc *Document, rt *Runtime, streaming bool, locals map[string]any) *coreopenui.Evaluator {
	var state coreopenui.EvalStateProvider
	if rt != nil {
		state = rt
	}
	return coreopenui.NewDocEvaluator(doc, state, streaming, locals)
}
