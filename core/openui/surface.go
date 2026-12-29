package openui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

type SurfaceBlockKind string

const (
	BlockMetricRow      SurfaceBlockKind = "metric_row"
	BlockProgress       SurfaceBlockKind = "progress"
	BlockMarkdown       SurfaceBlockKind = "markdown"
	BlockCollapsible    SurfaceBlockKind = "collapsible"
	BlockTable          SurfaceBlockKind = "table"
	BlockChart          SurfaceBlockKind = "chart"
	BlockVisualFallback SurfaceBlockKind = "visual_fallback"
	BlockForm           SurfaceBlockKind = "form"
	BlockActions        SurfaceBlockKind = "actions"
)

// SurfaceModel is the platform-agnostic structured IR extracted from an evaluated OpenUI document.
type SurfaceModel struct {
	SurfaceID   string         `json:"surface_id"`
	Title       string         `json:"title,omitempty"`
	Subtitle    string         `json:"subtitle,omitempty"`
	Status      string         `json:"status"`
	Revision    int64          `json:"revision"`
	UpdatedAt   string         `json:"updated_at"`
	ContentHash string         `json:"content_hash"`
	Blocks      []SurfaceBlock `json:"blocks,omitempty"`
}

type SurfaceBlock struct {
	NodeID      string                 `json:"node_id"`
	Kind        SurfaceBlockKind       `json:"kind"`
	Metrics     []SurfaceMetric        `json:"metrics,omitempty"`
	Progress    *SurfaceProgress       `json:"progress,omitempty"`
	Markdown    string                 `json:"markdown,omitempty"`
	Collapsible *SurfaceCollapsible    `json:"collapsible,omitempty"`
	Table       *SurfaceTable          `json:"table,omitempty"`
	Chart       *SurfaceChart          `json:"chart,omitempty"`
	Visual      *SurfaceVisualFallback `json:"visual,omitempty"`
	Form        *SurfaceForm           `json:"form,omitempty"`
	Actions     []SurfaceAction        `json:"actions,omitempty"`
}

type SurfaceMetric struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Delta string `json:"delta,omitempty"`
	Unit  string `json:"unit,omitempty"`
	Tone  string `json:"tone,omitempty"`
}

type SurfaceProgress struct {
	Label   string  `json:"label,omitempty"`
	Value   float64 `json:"value"`
	Max     float64 `json:"max"`
	Percent float64 `json:"percent"`
	Unit    string  `json:"unit,omitempty"`
	Tone    string  `json:"tone,omitempty"`
	Detail  string  `json:"detail,omitempty"`
}

type SurfaceCollapsible struct {
	Title    string         `json:"title"`
	Expanded bool           `json:"expanded,omitempty"`
	Children []SurfaceBlock `json:"children,omitempty"`
}

type SurfaceTableColumn struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Kind  string `json:"kind,omitempty"`
	Unit  string `json:"unit,omitempty"`
}

type SurfaceTable struct {
	Title     string               `json:"title,omitempty"`
	Columns   []SurfaceTableColumn `json:"columns,omitempty"`
	Rows      []map[string]any     `json:"rows,omitempty"`
	TotalRows int                  `json:"total_rows"`
}

type SurfaceChartPoint struct {
	X     float64  `json:"x"`
	Y     *float64 `json:"y,omitempty"`
	Low   *float64 `json:"low,omitempty"`
	High  *float64 `json:"high,omitempty"`
	Label string   `json:"label,omitempty"`
}

type SurfaceChartSeries struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	ColorToken string              `json:"color_token,omitempty"`
	Points     []SurfaceChartPoint `json:"points,omitempty"`
}

type SurfaceChart struct {
	Title      string               `json:"title,omitempty"`
	ChartType  string               `json:"chart_type"`
	XLabel     string               `json:"x_label,omitempty"`
	YLabel     string               `json:"y_label,omitempty"`
	Categories []string             `json:"categories,omitempty"`
	Stacked    string               `json:"stacked,omitempty"`
	Series     []SurfaceChartSeries `json:"series,omitempty"`
}

type SurfaceVisualFallback struct {
	Kind        string `json:"kind"`
	Title       string `json:"title,omitempty"`
	Source      string `json:"source,omitempty"`
	SourceHash  string `json:"source_hash"`
	TextSummary string `json:"text_summary,omitempty"`
}

type SurfaceFormOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type SurfaceFormField struct {
	Name        string              `json:"name"`
	Label       string              `json:"label,omitempty"`
	FieldType   string              `json:"field_type"`
	Value       any                 `json:"value,omitempty"`
	Placeholder string              `json:"placeholder,omitempty"`
	Options     []SurfaceFormOption `json:"options,omitempty"`
	Min         *float64            `json:"min,omitempty"`
	Max         *float64            `json:"max,omitempty"`
	Step        *float64            `json:"step,omitempty"`
	Required    bool                `json:"required,omitempty"`
}

type SurfaceForm struct {
	Name         string             `json:"name"`
	Title        string             `json:"title,omitempty"`
	Fields       []SurfaceFormField `json:"fields,omitempty"`
	SubmitAction string             `json:"submit_action,omitempty"`
	SubmitLabel  string             `json:"submit_label,omitempty"`
	Actions      []SurfaceAction    `json:"actions,omitempty"`
}

type SurfaceAction struct {
	ActionID        string         `json:"action_id"`
	Label           string         `json:"label"`
	Style           string         `json:"style,omitempty"`
	ActionType      string         `json:"action_type,omitempty"`
	RequiresConfirm bool           `json:"requires_confirm,omitempty"`
	Params          map[string]any `json:"params,omitempty"`
}

const maxSurfaceWalkDepth = 64

type surfaceExtractor struct {
	doc      *Document
	lib      *LibrarySpec
	rt       *HeadlessRuntime
	title    string
	subtitle string
	idSeq    map[string]int
	actSeq   int
}

// ExtractSurface converts an evaluated OpenUI Document and HeadlessRuntime into a platform-agnostic SurfaceModel.
func ExtractSurface(doc *Document, rt *HeadlessRuntime, surfaceID, title, subtitle string) SurfaceModel {
	if doc == nil && rt != nil {
		doc = rt.EvaluateCurrent()
	}
	var lib *LibrarySpec
	if doc != nil {
		lib = doc.Library
	}
	if lib == nil {
		lib = DefaultNeoWarpLibrary()
	}
	ex := &surfaceExtractor{
		doc:      doc,
		lib:      lib,
		rt:       rt,
		title:    strings.TrimSpace(title),
		subtitle: strings.TrimSpace(subtitle),
		idSeq:    make(map[string]int),
	}
	var blocks []SurfaceBlock
	if doc != nil && doc.Root != nil {
		blocks = ex.extractNode(doc.Root, 0, "")
	}
	status := deriveSurfaceStatus(doc, rt)
	rev := int64(1)
	if rt != nil {
		if r := rt.Revision(); r > 0 {
			rev = int64(r)
		}
	}
	model := SurfaceModel{
		SurfaceID: surfaceID,
		Title:     ex.title,
		Subtitle:  ex.subtitle,
		Status:    status,
		Revision:  rev,
		UpdatedAt: nowFunc().UTC().Format(time.RFC3339),
		Blocks:    blocks,
	}
	model.ContentHash = computeSurfaceHash(model)
	return model
}

func deriveSurfaceStatus(doc *Document, rt *HeadlessRuntime) string {
	if rt != nil {
		summary := rt.LiveSummary(rt.Policy())
		if summary.Paused || summary.Status == "paused" {
			return "paused"
		}
		if summary.Status == "error" || summary.ErrorCount > 0 || len(rt.QueryErrorList()) > 0 {
			return "error"
		}
		if summary.Status == "live" || summary.ActiveCount > 0 {
			return "running"
		}
	}
	if doc != nil {
		if doc.Root == nil && len(doc.Errors) > 0 {
			return "error"
		}
		for _, diag := range doc.Errors {
			if diag.Severity != "warning" {
				return "warn"
			}
		}
	}
	return "ok"
}

func computeSurfaceHash(m SurfaceModel) string {
	payload := struct {
		SurfaceID string         `json:"surface_id"`
		Title     string         `json:"title,omitempty"`
		Subtitle  string         `json:"subtitle,omitempty"`
		Status    string         `json:"status"`
		Blocks    []SurfaceBlock `json:"blocks,omitempty"`
	}{
		SurfaceID: m.SurfaceID,
		Title:     m.Title,
		Subtitle:  m.Subtitle,
		Status:    m.Status,
		Blocks:    m.Blocks,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (ex *surfaceExtractor) nextNodeID(node *ComponentNode, fallback string) string {
	base := fallback
	if node != nil && strings.TrimSpace(node.StatementID) != "" {
		base = node.StatementID
	}
	if base == "" {
		base = "node"
	}
	n := ex.idSeq[base]
	ex.idSeq[base] = n + 1
	if n == 0 {
		return base
	}
	return fmt.Sprintf("%s_%d", base, n)
}

func (ex *surfaceExtractor) resolveValue(v any) any {
	if br, ok := v.(BindingRef); ok {
		if ex.rt != nil {
			if cur, exists := ex.rt.ReadState(br.Var); exists {
				return cur
			}
		}
		if ex.doc != nil {
			return ex.doc.StateDefaults[br.Var]
		}
		return nil
	}
	return v
}

func (ex *surfaceExtractor) strProp(node *ComponentNode, key string) string {
	if node == nil || node.Props == nil {
		return ""
	}
	v := ex.resolveValue(node.Props[key])
	if v == nil {
		return ""
	}
	return strings.TrimSpace(toStringJS(v))
}

func (ex *surfaceExtractor) rawStrProp(node *ComponentNode, key string) string {
	if node == nil || node.Props == nil {
		return ""
	}
	v := ex.resolveValue(node.Props[key])
	if v == nil {
		return ""
	}
	return toStringJS(v)
}

func surfaceNodeSlice(v any) []*ComponentNode {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]*ComponentNode, 0, len(arr))
	for _, el := range arr {
		if cn, ok := el.(*ComponentNode); ok && cn != nil {
			out = append(out, cn)
		}
	}
	return out
}

func (ex *surfaceExtractor) extractChildren(children []*ComponentNode, depth int, formName string) []SurfaceBlock {
	var out []SurfaceBlock
	var pendingMetrics []SurfaceMetric
	var metricAnchor *ComponentNode
	var pendingActions []SurfaceAction
	var actionAnchor *ComponentNode

	flushMetrics := func() {
		if len(pendingMetrics) == 0 {
			return
		}
		out = append(out, SurfaceBlock{
			NodeID:  ex.nextNodeID(metricAnchor, "metrics"),
			Kind:    BlockMetricRow,
			Metrics: pendingMetrics,
		})
		pendingMetrics = nil
		metricAnchor = nil
	}
	flushActions := func() {
		if len(pendingActions) == 0 {
			return
		}
		out = append(out, SurfaceBlock{
			NodeID:  ex.nextNodeID(actionAnchor, "actions"),
			Kind:    BlockActions,
			Actions: pendingActions,
		})
		pendingActions = nil
		actionAnchor = nil
	}

	for _, child := range children {
		if child == nil {
			continue
		}
		switch child.Type {
		case "Stat", "KPI", "Metric":
			flushActions()
			if metricAnchor == nil {
				metricAnchor = child
			}
			pendingMetrics = append(pendingMetrics, ex.extractMetric(child))
			continue
		case "Button", "IconButton":
			flushMetrics()
			if actionAnchor == nil {
				actionAnchor = child
			}
			pendingActions = append(pendingActions, ex.extractActionButton(child, formName))
			continue
		}
		flushMetrics()
		flushActions()
		sub := ex.extractNode(child, depth+1, formName)
		for _, blk := range sub {
			if blk.Kind == BlockMetricRow && len(out) > 0 && out[len(out)-1].Kind == BlockMetricRow {
				out[len(out)-1].Metrics = append(out[len(out)-1].Metrics, blk.Metrics...)
				continue
			}
			if blk.Kind == BlockActions && len(out) > 0 && out[len(out)-1].Kind == BlockActions {
				out[len(out)-1].Actions = append(out[len(out)-1].Actions, blk.Actions...)
				continue
			}
			out = append(out, blk)
		}
	}
	flushMetrics()
	flushActions()
	return out
}

func (ex *surfaceExtractor) extractNode(node *ComponentNode, depth int, formName string) []SurfaceBlock {
	if node == nil || depth > maxSurfaceWalkDepth {
		return nil
	}
	switch node.Type {
	case "Stack", "Row", "Column", "Grid", "Box", "Wireframe", "Screen", "Phone", "Carousel", "FilterBar":
		ch := surfaceNodeSlice(node.Props["children"])
		if len(ch) == 0 {
			ch = surfaceNodeSlice(node.Props["items"])
		}
		if len(ch) == 0 {
			ch = surfaceNodeSlice(node.Props["filters"])
		}
		return ex.extractChildren(ch, depth, formName)

	case "Spacer", "Skeleton", "Spinner":
		if node.Type == "Spinner" {
			if lbl := ex.strProp(node, "label"); lbl != "" {
				return []SurfaceBlock{ex.markdownBlock(node, "*"+lbl+"*")}
			}
		}
		return nil

	case "Header":
		t := ex.strProp(node, "title")
		sub := ex.strProp(node, "subtitle")
		if ex.title == "" && t != "" {
			ex.title = t
			if ex.subtitle == "" && sub != "" {
				ex.subtitle = sub
			}
			return nil
		}
		return ex.headerMarkdown(node, t, sub)

	case "Card":
		t := ex.strProp(node, "title")
		sub := ex.strProp(node, "subtitle")
		var blocks []SurfaceBlock
		if depth == 0 && ex.title == "" && t != "" {
			ex.title = t
			if ex.subtitle == "" && sub != "" {
				ex.subtitle = sub
			}
		} else if t != "" {
			blocks = append(blocks, ex.headerMarkdown(node, t, sub)...)
		}
		blocks = append(blocks, ex.extractChildren(surfaceNodeSlice(node.Props["children"]), depth, formName)...)
		if plan, ok := node.Props["action"].(*ActionPlan); ok && len(plan.Actions) > 0 {
			lbl := t
			if lbl == "" {
				lbl = "Action"
			}
			blocks = append(blocks, SurfaceBlock{
				NodeID:  ex.nextNodeID(node, "card_action"),
				Kind:    BlockActions,
				Actions: []SurfaceAction{ex.actionFromPlan(node, lbl, "secondary", plan, formName)},
			})
		}
		return blocks

	case "Tabs":
		return ex.extractTabs(node, depth, formName)

	case "TabItem":
		lbl := ex.strProp(node, "label")
		var blocks []SurfaceBlock
		if lbl != "" {
			blocks = append(blocks, ex.markdownBlock(node, "### "+lbl))
		}
		blocks = append(blocks, ex.extractChildren(surfaceNodeSlice(node.Props["children"]), depth, formName)...)
		return blocks

	case "Collapsible", "Details", "AccordionItem":
		title := ex.strProp(node, "title")
		if title == "" {
			title = ex.strProp(node, "summary")
		}
		expanded := toBool(ex.resolveValue(node.Props["open"]))
		children := ex.extractChildren(surfaceNodeSlice(node.Props["children"]), depth+1, formName)
		return []SurfaceBlock{{
			NodeID: ex.nextNodeID(node, "collapsible"),
			Kind:   BlockCollapsible,
			Collapsible: &SurfaceCollapsible{
				Title:    title,
				Expanded: expanded,
				Children: children,
			},
		}}

	case "Accordion":
		items := surfaceNodeSlice(node.Props["items"])
		var blocks []SurfaceBlock
		for _, item := range items {
			blocks = append(blocks, ex.extractNode(item, depth+1, formName)...)
		}
		return blocks

	case "Modal", "Popover":
		if !toBool(ex.resolveValue(node.Props["open"])) {
			return nil
		}
		var blocks []SurfaceBlock
		if t := ex.strProp(node, "title"); t != "" {
			blocks = append(blocks, ex.markdownBlock(node, "### "+t))
		}
		blocks = append(blocks, ex.extractChildren(surfaceNodeSlice(node.Props["children"]), depth+1, formName)...)
		return blocks

	case "Pressable":
		blocks := ex.extractChildren(surfaceNodeSlice(node.Props["children"]), depth+1, formName)
		if plan, ok := node.Props["action"].(*ActionPlan); ok && len(plan.Actions) > 0 {
			lbl := ex.strProp(node, "label")
			if lbl == "" {
				lbl = "Select"
			}
			blocks = append(blocks, SurfaceBlock{
				NodeID:  ex.nextNodeID(node, "pressable"),
				Kind:    BlockActions,
				Actions: []SurfaceAction{ex.actionFromPlan(node, lbl, "secondary", plan, formName)},
			})
		}
		return blocks

	case "Stat", "KPI", "Metric":
		return []SurfaceBlock{{
			NodeID:  ex.nextNodeID(node, "metric"),
			Kind:    BlockMetricRow,
			Metrics: []SurfaceMetric{ex.extractMetric(node)},
		}}

	case "Progress", "Goal":
		return []SurfaceBlock{ex.extractProgress(node)}

	case "Table":
		if tbl := ex.extractTable(node); tbl != nil {
			return []SurfaceBlock{{
				NodeID: ex.nextNodeID(node, "table"),
				Kind:   BlockTable,
				Table:  tbl,
			}}
		}
		return nil

	case "EditableTable":
		if tbl := ex.extractEditableTable(node); tbl != nil {
			return []SurfaceBlock{{
				NodeID: ex.nextNodeID(node, "editable_table"),
				Kind:   BlockTable,
				Table:  tbl,
			}}
		}
		return nil

	case "Leaderboard":
		if tbl := ex.extractLeaderboardTable(node); tbl != nil {
			return []SurfaceBlock{{
				NodeID: ex.nextNodeID(node, "leaderboard"),
				Kind:   BlockTable,
				Table:  tbl,
			}}
		}
		return nil

	case "Chart", "LineChart", "AreaChart", "BarChart", "HorizontalBarChart",
		"PieChart", "RadarChart", "Gauge", "FunnelChart", "Sparkline",
		"RadialChart", "SingleStackedBarChart", "WaterfallChart", "Heatmap",
		"Gantt", "DistributionChart", "DumbbellChart", "IntervalsChart",
		"StatusTimeline", "ChecksRing":
		return []SurfaceBlock{ex.extractChartOrFallback(node)}

	case "Svg":
		return []SurfaceBlock{ex.extractSVGFallback(node)}

	case "Diagram", "FlowGraph":
		return []SurfaceBlock{ex.extractDiagramFallback(node)}

	case "Math":
		tex := ex.rawStrProp(node, "tex")
		return []SurfaceBlock{{
			NodeID: ex.nextNodeID(node, "math"),
			Kind:   BlockVisualFallback,
			Visual: &SurfaceVisualFallback{
				Kind:        "math",
				Source:      tex,
				SourceHash:  sha256Hex("math:" + tex),
				TextSummary: tex,
			},
		}}

	case "Form":
		return ex.extractForm(node, depth)

	case "FormControl":
		return ex.extractStandaloneFormField(node, formName)

	case "Input", "TextArea", "NumberInput", "Stepper", "Select", "Combobox",
		"Checkbox", "Toggle", "Slider", "RangeSlider", "DatePicker", "DateRangePicker",
		"RadioGroup", "Choice", "Chips", "OptionCards", "SegmentedControl",
		"CheckBoxGroup", "SwitchGroup", "Rating", "ColorPicker":
		return ex.extractStandaloneFormField(node, formName)

	case "Buttons":
		ch := surfaceNodeSlice(node.Props["children"])
		var acts []SurfaceAction
		for _, btn := range ch {
			if btn != nil && (btn.Type == "Button" || btn.Type == "IconButton") {
				acts = append(acts, ex.extractActionButton(btn, formName))
			}
		}
		if len(acts) == 0 {
			return nil
		}
		return []SurfaceBlock{{
			NodeID:  ex.nextNodeID(node, "buttons"),
			Kind:    BlockActions,
			Actions: acts,
		}}

	case "Button", "IconButton":
		return []SurfaceBlock{{
			NodeID:  ex.nextNodeID(node, "button"),
			Kind:    BlockActions,
			Actions: []SurfaceAction{ex.extractActionButton(node, formName)},
		}}

	case "FollowUpBlock":
		return ex.extractFollowUpActions(node)

	default:
		if md := ex.extractMarkdownContent(node); md != "" {
			return []SurfaceBlock{ex.markdownBlock(node, md)}
		}
		return nil
	}
}

func (ex *surfaceExtractor) markdownBlock(node *ComponentNode, content string) SurfaceBlock {
	return SurfaceBlock{
		NodeID:   ex.nextNodeID(node, "md"),
		Kind:     BlockMarkdown,
		Markdown: content,
	}
}

func (ex *surfaceExtractor) headerMarkdown(node *ComponentNode, title, subtitle string) []SurfaceBlock {
	if title == "" && subtitle == "" {
		return nil
	}
	var b strings.Builder
	if title != "" {
		b.WriteString("### ")
		b.WriteString(title)
	}
	if subtitle != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(subtitle)
	}
	return []SurfaceBlock{ex.markdownBlock(node, b.String())}
}

func (ex *surfaceExtractor) extractTabs(node *ComponentNode, depth int, formName string) []SurfaceBlock {
	items := surfaceNodeSlice(node.Props["items"])
	if len(items) == 0 {
		return nil
	}
	activeVal := ex.strProp(node, "value")
	if activeVal != "" {
		for _, item := range items {
			if item.Type == "TabItem" && ex.strProp(item, "value") == activeVal {
				return ex.extractChildren(surfaceNodeSlice(item.Props["children"]), depth+1, formName)
			}
		}
	}
	var blocks []SurfaceBlock
	for _, item := range items {
		blocks = append(blocks, ex.extractNode(item, depth+1, formName)...)
	}
	return blocks
}

func (ex *surfaceExtractor) extractMetric(node *ComponentNode) SurfaceMetric {
	label := ex.strProp(node, "label")
	rawVal := ex.resolveValue(node.Props["value"])
	fmtKind := ex.strProp(node, "format")
	unit := ex.strProp(node, "unit")
	valText := toStringJS(rawVal)
	if rawVal == nil {
		valText = "—"
	} else if num, ok := stdNum(rawVal); ok && fmtKind != "" {
		if formatted, err := fnFormat(nil, "", []any{num, fmtKind}); err == nil {
			valText = toStringJS(formatted)
		}
	}
	if unit != "" && !strings.HasSuffix(valText, unit) {
		valText += unit
	}
	delta := ex.strProp(node, "delta")
	var deltaNum float64
	hasDeltaNum := false
	if delta == "" {
		if cur, okC := stdNum(rawVal); okC {
			if prev, okP := stdNum(node.Props["previous"]); okP && prev != 0 {
				pct := ((cur - prev) / math.Abs(prev)) * 100
				deltaNum = pct
				hasDeltaNum = true
				sign := "+"
				if pct < 0 {
					sign = ""
				}
				delta = fmt.Sprintf("%s%.1f%%", sign, pct)
			}
		}
	} else if n, ok := stdNum(strings.TrimSuffix(delta, "%")); ok {
		deltaNum = n
		hasDeltaNum = true
	}
	tone := ""
	if hasDeltaNum && deltaNum != 0 {
		goodWhen := strings.ToLower(ex.strProp(node, "goodWhen"))
		if goodWhen == "" {
			goodWhen = "up"
		}
		if goodWhen == "up" {
			if deltaNum > 0 {
				tone = "success"
			} else {
				tone = "error"
			}
		} else if goodWhen == "down" {
			if deltaNum < 0 {
				tone = "success"
			} else {
				tone = "error"
			}
		}
	}
	return SurfaceMetric{
		Label: label,
		Value: valText,
		Delta: delta,
		Unit:  unit,
		Tone:  tone,
	}
}

func (ex *surfaceExtractor) extractProgress(node *ComponentNode) SurfaceBlock {
	label := ex.strProp(node, "label")
	val := toNumber(ex.resolveValue(node.Props["value"]))
	maxVal := 100.0
	if node.Type == "Goal" {
		if t, ok := stdNum(ex.resolveValue(node.Props["target"])); ok && t > 0 {
			maxVal = t
		}
	} else if m, ok := stdNum(ex.resolveValue(node.Props["max"])); ok && m > 0 {
		maxVal = m
	}
	pct := 0.0
	if maxVal > 0 {
		pct = min(100.0, max(0.0, (val/maxVal)*100.0))
	}
	unit := ex.strProp(node, "unit")
	tone := ex.strProp(node, "tone")
	detail := fmt.Sprintf("%s / %s", formatNumberJS(val), formatNumberJS(maxVal))
	if unit != "" {
		detail += " " + unit
	}
	return SurfaceBlock{
		NodeID: ex.nextNodeID(node, "progress"),
		Kind:   BlockProgress,
		Progress: &SurfaceProgress{
			Label:   label,
			Value:   val,
			Max:     maxVal,
			Percent: math.Round(pct*10) / 10,
			Unit:    unit,
			Tone:    tone,
			Detail:  detail,
		},
	}
}

func (ex *surfaceExtractor) extractTable(node *ComponentNode) *SurfaceTable {
	cols := surfaceNodeSlice(node.Props["columns"])
	if len(cols) == 0 {
		return nil
	}
	outCols := make([]SurfaceTableColumn, len(cols))
	colData := make([][]any, len(cols))
	rowCount := 0
	for i, c := range cols {
		lbl := ex.strProp(c, "label")
		key := lbl
		if key == "" {
			key = fmt.Sprintf("col_%d", i+1)
		}
		outCols[i] = SurfaceTableColumn{
			Key:   key,
			Label: lbl,
			Kind:  ex.strProp(c, "kind"),
			Unit:  ex.strProp(c, "unit"),
		}
		if arr, ok := c.Props["data"].([]any); ok {
			colData[i] = arr
			if len(arr) > rowCount {
				rowCount = len(arr)
			}
		}
	}
	rows := make([]map[string]any, rowCount)
	for ri := range rowCount {
		row := make(map[string]any, len(cols))
		for ci := range cols {
			if ri < len(colData[ci]) {
				row[outCols[ci].Key] = normalizeSurfaceCell(colData[ci][ri])
			} else {
				row[outCols[ci].Key] = nil
			}
		}
		rows[ri] = row
	}
	return &SurfaceTable{
		Title:     ex.strProp(node, "title"),
		Columns:   outCols,
		Rows:      rows,
		TotalRows: rowCount,
	}
}

func (ex *surfaceExtractor) extractEditableTable(node *ComponentNode) *SurfaceTable {
	rawCols, _ := node.Props["columns"].([]any)
	rawRows, _ := node.Props["rows"].([]any)
	if len(rawCols) == 0 {
		return nil
	}
	cols := make([]SurfaceTableColumn, 0, len(rawCols))
	for i, rc := range rawCols {
		var key, lbl string
		switch x := rc.(type) {
		case string:
			key, lbl = x, x
		case map[string]any:
			key = strings.TrimSpace(toStringJS(x["key"]))
			lbl = strings.TrimSpace(toStringJS(x["label"]))
			if key == "" {
				key = lbl
			}
			if lbl == "" {
				lbl = key
			}
		case *ComponentNode:
			lbl = ex.strProp(x, "label")
			key = lbl
		}
		if key == "" {
			key = fmt.Sprintf("col_%d", i+1)
			lbl = key
		}
		cols = append(cols, SurfaceTableColumn{Key: key, Label: lbl})
	}
	rows := make([]map[string]any, 0, len(rawRows))
	for _, rr := range rawRows {
		row := make(map[string]any, len(cols))
		switch x := rr.(type) {
		case map[string]any:
			for _, c := range cols {
				row[c.Key] = normalizeSurfaceCell(x[c.Key])
			}
		case []any:
			for i, c := range cols {
				if i < len(x) {
					row[c.Key] = normalizeSurfaceCell(x[i])
				}
			}
		}
		rows = append(rows, row)
	}
	return &SurfaceTable{
		Title:     ex.strProp(node, "name"),
		Columns:   cols,
		Rows:      rows,
		TotalRows: len(rows),
	}
}

func (ex *surfaceExtractor) extractLeaderboardTable(node *ComponentNode) *SurfaceTable {
	items, _ := node.Props["items"].([]any)
	if len(items) == 0 {
		return nil
	}
	unit := ex.strProp(node, "unit")
	cols := []SurfaceTableColumn{
		{Key: "rank", Label: "#", Kind: "number"},
		{Key: "label", Label: "Item", Kind: "text"},
		{Key: "value", Label: "Value", Kind: "number", Unit: unit},
	}
	rows := make([]map[string]any, 0, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		lbl := concatStringJS(m["label"])
		if lbl == "" {
			lbl = concatStringJS(m["name"])
		}
		rows = append(rows, map[string]any{
			"rank":  i + 1,
			"label": lbl,
			"value": normalizeSurfaceCell(m["value"]),
		})
	}
	return &SurfaceTable{
		Title:     ex.strProp(node, "title"),
		Columns:   cols,
		Rows:      rows,
		TotalRows: len(rows),
	}
}

func normalizeSurfaceCell(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case *ComponentNode:
		if txt := toStringJS(x.Props["text"]); txt != "" && x.Props["text"] != nil {
			return txt
		}
		if lbl := toStringJS(x.Props["label"]); lbl != "" && x.Props["label"] != nil {
			return lbl
		}
		return "[" + x.Type + "]"
	case float64:
		return sanitizeFiniteFloat(x)
	default:
		return v
	}
}

func normalizeSurfaceChartType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "bar":
		return "bar", true
	case "line":
		return "line", true
	case "area":
		return "area", true
	case "horizontal_bar", "horizontal-bar", "hbar":
		return "hbar", true
	case "pie":
		return "pie", true
	case "donut", "doughnut":
		return "donut", true
	case "scatter":
		return "scatter", true
	case "radar":
		return "radar", true
	case "gauge":
		return "gauge", true
	case "funnel":
		return "funnel", true
	default:
		return strings.ToLower(strings.TrimSpace(raw)), false
	}
}

func (ex *surfaceExtractor) extractChartOrFallback(node *ComponentNode) SurfaceBlock {
	title := ex.strProp(node, "title")
	switch node.Type {
	case "Heatmap", "Gantt", "WaterfallChart", "DistributionChart", "DumbbellChart",
		"IntervalsChart", "StatusTimeline", "SingleStackedBarChart", "ChecksRing", "RadialChart":
		return ex.visualFallbackForNode(node, "openui", title, fmt.Sprintf("%s: %s", node.Type, title))

	case "Gauge":
		lbl := ex.strProp(node, "label")
		if lbl == "" {
			lbl = "Gauge"
		}
		val := toNumber(ex.resolveValue(node.Props["value"]))
		maxVal := 100.0
		if mv, ok := stdNum(ex.resolveValue(node.Props["max"])); ok && mv > 0 {
			maxVal = mv
		}
		y := val
		hi := maxVal
		return SurfaceBlock{
			NodeID: ex.nextNodeID(node, "gauge"),
			Kind:   BlockChart,
			Chart: &SurfaceChart{
				Title:      lbl,
				ChartType:  "gauge",
				Categories: []string{lbl},
				Series: []SurfaceChartSeries{{
					ID:         "g1",
					Name:       lbl,
					ColorToken: ex.strProp(node, "tone"),
					Points:     []SurfaceChartPoint{{X: 0, Y: &y, High: &hi, Label: lbl}},
				}},
			},
		}

	case "Sparkline":
		rawVals, _ := node.Props["values"].([]any)
		pts := make([]SurfaceChartPoint, 0, len(rawVals))
		for i, v := range rawVals {
			if n, ok := stdNum(v); ok {
				y := n
				pts = append(pts, SurfaceChartPoint{X: float64(i), Y: &y})
			}
		}
		return SurfaceBlock{
			NodeID: ex.nextNodeID(node, "sparkline"),
			Kind:   BlockChart,
			Chart: &SurfaceChart{
				Title:     title,
				ChartType: "line",
				Series: []SurfaceChartSeries{{
					ID:         "s1",
					Name:       "Sparkline",
					ColorToken: ex.strProp(node, "tone"),
					Points:     pts,
				}},
			},
		}

	case "PieChart":
		ct := "pie"
		if strings.EqualFold(ex.strProp(node, "variant"), "donut") {
			ct = "donut"
		}
		labels, _ := node.Props["labels"].([]any)
		values, _ := node.Props["values"].([]any)
		return ex.buildSliceOrSeriesChart(node, title, ct, labels, values)

	case "FunnelChart":
		labels, _ := node.Props["labels"].([]any)
		values, _ := node.Props["values"].([]any)
		return ex.buildSliceOrSeriesChart(node, title, "funnel", labels, values)
	}

	chartType := "bar"
	switch node.Type {
	case "LineChart":
		chartType = "line"
	case "AreaChart":
		chartType = "area"
	case "HorizontalBarChart":
		chartType = "hbar"
	case "RadarChart":
		chartType = "radar"
	case "BarChart":
		chartType = "bar"
	case "Chart":
		rawType := ex.strProp(node, "type")
		norm, supported := normalizeSurfaceChartType(rawType)
		if !supported {
			return ex.visualFallbackForNode(node, "openui", title, fmt.Sprintf("Chart (%s): %s", rawType, title))
		}
		chartType = norm
	}

	labels, _ := node.Props["labels"].([]any)
	rawSeries, _ := node.Props["series"].([]any)
	if (chartType == "pie" || chartType == "donut" || chartType == "funnel") && isSurfaceScalarOrSlice(rawSeries) {
		return ex.buildSliceOrSeriesChart(node, title, chartType, labels, rawSeries)
	}
	series := extractSurfaceSeries(rawSeries, labels)
	cats := extractSurfaceStrings(labels)
	return SurfaceBlock{
		NodeID: ex.nextNodeID(node, "chart"),
		Kind:   BlockChart,
		Chart: &SurfaceChart{
			Title:      title,
			ChartType:  chartType,
			Categories: cats,
			Stacked:    ex.strProp(node, "stacked"),
			Series:     series,
		},
	}
}

func (ex *surfaceExtractor) buildSliceOrSeriesChart(node *ComponentNode, title, chartType string, labels, values []any) SurfaceBlock {
	if len(values) > 0 {
		if first, ok := values[0].(*ComponentNode); ok && first.Type == "Series" {
			return SurfaceBlock{
				NodeID: ex.nextNodeID(node, "chart"),
				Kind:   BlockChart,
				Chart: &SurfaceChart{
					Title:      title,
					ChartType:  chartType,
					Categories: extractSurfaceStrings(labels),
					Series:     extractSurfaceSeries(values, labels),
				},
			}
		}
	}
	pts, cats := extractSurfaceSlices(labels, values)
	seriesName := title
	if seriesName == "" {
		seriesName = chartType
	}
	return SurfaceBlock{
		NodeID: ex.nextNodeID(node, "chart"),
		Kind:   BlockChart,
		Chart: &SurfaceChart{
			Title:      title,
			ChartType:  chartType,
			Categories: cats,
			Series: []SurfaceChartSeries{{
				ID:     "s1",
				Name:   seriesName,
				Points: pts,
			}},
		},
	}
}

func isSurfaceScalarOrSlice(items []any) bool {
	if len(items) == 0 {
		return false
	}
	switch x := items[0].(type) {
	case float64, int, int64:
		return true
	case *ComponentNode:
		return x.Type == "Slice"
	case map[string]any:
		_, hasVals := x["values"]
		_, hasVal := x["value"]
		return hasVal && !hasVals
	}
	return false
}

func extractSurfaceStrings(raw []any) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, len(raw))
	for i, el := range raw {
		out[i] = toStringJS(el)
	}
	return out
}

func extractSurfaceSlices(labels, values []any) ([]SurfaceChartPoint, []string) {
	source := values
	if len(source) == 0 && len(labels) > 0 && isSurfaceScalarOrSlice(labels) {
		source = labels
		labels = nil
	}
	pts := make([]SurfaceChartPoint, 0, len(source))
	cats := make([]string, 0, len(source))
	for i, item := range source {
		var lbl string
		var val float64
		switch x := item.(type) {
		case *ComponentNode:
			if x.Type == "Slice" {
				lbl = strings.TrimSpace(toStringJS(x.Props["label"]))
				val = toNumber(x.Props["value"])
			} else if x.Type == "Series" {
				if sub, ok := x.Props["values"].([]any); ok && len(sub) > 0 {
					return extractSurfaceSlices(labels, sub)
				}
				continue
			}
		case map[string]any:
			if l, ok := x["label"].(string); ok {
				lbl = l
			} else if k, ok := x["key"]; ok {
				lbl = toStringJS(k)
			}
			val = toNumber(x["value"])
		default:
			val = toNumber(item)
		}
		if lbl == "" && i < len(labels) {
			lbl = toStringJS(labels[i])
		}
		if lbl == "" {
			lbl = fmt.Sprintf("#%d", i+1)
		}
		y := val
		pts = append(pts, SurfaceChartPoint{X: float64(i), Y: &y, Label: lbl})
		cats = append(cats, lbl)
	}
	return pts, cats
}

func extractSurfaceSeries(rawSeries, labels []any) []SurfaceChartSeries {
	var out []SurfaceChartSeries
	for si, rs := range rawSeries {
		sName := fmt.Sprintf("Series %d", si+1)
		var vals, lows, highs []any
		colorToken := ""
		switch x := rs.(type) {
		case *ComponentNode:
			if n := strings.TrimSpace(concatStringJS(x.Props["name"])); n != "" {
				sName = n
			}
			vals, _ = x.Props["values"].([]any)
			lows, _ = x.Props["lows"].([]any)
			highs, _ = x.Props["highs"].([]any)
			colorToken = strings.TrimSpace(concatStringJS(x.Props["colorToken"]))
		case map[string]any:
			if n, ok := x["name"].(string); ok && n != "" {
				sName = n
			}
			vals, _ = x["values"].([]any)
			lows, _ = x["lows"].([]any)
			highs, _ = x["highs"].([]any)
			colorToken, _ = x["colorToken"].(string)
		}
		pts := make([]SurfaceChartPoint, 0, len(vals))
		for vi, v := range vals {
			lbl := ""
			if vi < len(labels) {
				lbl = toStringJS(labels[vi])
			}
			pt := SurfaceChartPoint{X: float64(vi), Label: lbl}
			if v != nil {
				if n, ok := stdNum(v); ok {
					y := n
					pt.Y = &y
				}
			}
			if vi < len(lows) && lows[vi] != nil {
				if lo, ok := stdNum(lows[vi]); ok {
					pt.Low = &lo
				}
			}
			if vi < len(highs) && highs[vi] != nil {
				if hi, ok := stdNum(highs[vi]); ok {
					pt.High = &hi
				}
			}
			pts = append(pts, pt)
		}
		if len(pts) > 0 {
			out = append(out, SurfaceChartSeries{
				ID:         fmt.Sprintf("s%d", si+1),
				Name:       sName,
				ColorToken: colorToken,
				Points:     pts,
			})
		}
	}
	return out
}

func (ex *surfaceExtractor) visualFallbackForNode(node *ComponentNode, kind, title, summary string) SurfaceBlock {
	src := SerializeTree(node, ex.lib, nil)
	return SurfaceBlock{
		NodeID: ex.nextNodeID(node, kind),
		Kind:   BlockVisualFallback,
		Visual: &SurfaceVisualFallback{
			Kind:        kind,
			Title:       title,
			Source:      src,
			SourceHash:  sha256Hex(kind + ":" + src),
			TextSummary: strings.TrimSpace(summary),
		},
	}
}

func (ex *surfaceExtractor) extractSVGFallback(node *ComponentNode) SurfaceBlock {
	title := ex.strProp(node, "title")
	var texts []string
	var walk func(n *ComponentNode, d int)
	walk = func(n *ComponentNode, d int) {
		if n == nil || d > 16 || len(texts) >= 12 {
			return
		}
		if n.Type == "SvgText" {
			if t := ex.strProp(n, "text"); t != "" {
				texts = append(texts, t)
			}
		}
		for _, ch := range surfaceNodeSlice(n.Props["children"]) {
			walk(ch, d+1)
		}
	}
	walk(node, 0)
	summary := title
	if len(texts) > 0 {
		joined := strings.Join(texts, ", ")
		if summary != "" {
			summary += ": " + joined
		} else {
			summary = joined
		}
	}
	if summary == "" {
		summary = "SVG graphic"
	}
	return ex.visualFallbackForNode(node, "svg", title, summary)
}

func (ex *surfaceExtractor) extractDiagramFallback(node *ComponentNode) SurfaceBlock {
	title := ex.strProp(node, "title")
	var nodeLabels []string
	if rawNodes, ok := node.Props["nodes"].([]any); ok {
		for _, rn := range rawNodes {
			switch x := rn.(type) {
			case *ComponentNode:
				if lbl := ex.strProp(x, "label"); lbl != "" {
					nodeLabels = append(nodeLabels, lbl)
				}
			case map[string]any:
				if lbl := strings.TrimSpace(concatStringJS(x["label"])); lbl != "" {
					nodeLabels = append(nodeLabels, lbl)
				}
			}
		}
	}
	summary := title
	if len(nodeLabels) > 0 {
		joined := strings.Join(nodeLabels, " -> ")
		if summary != "" {
			summary += ": " + joined
		} else {
			summary = joined
		}
	}
	if summary == "" {
		summary = "Diagram"
	}
	return ex.visualFallbackForNode(node, "diagram", title, summary)
}

func (ex *surfaceExtractor) extractForm(node *ComponentNode, depth int) []SurfaceBlock {
	name := ex.strProp(node, "name")
	form := &SurfaceForm{Name: name}
	var extraBlocks []SurfaceBlock
	var collect func(children []*ComponentNode, labelOverride string, d int)
	collect = func(children []*ComponentNode, labelOverride string, d int) {
		if d > maxSurfaceWalkDepth {
			return
		}
		for _, ch := range children {
			if ch == nil {
				continue
			}
			switch ch.Type {
			case "FormControl":
				lbl := ex.strProp(ch, "label")
				if inner, ok := ch.Props["child"].(*ComponentNode); ok && inner != nil {
					collect([]*ComponentNode{inner}, lbl, d+1)
				}
			case "Stack", "Row", "Column", "Grid", "Box":
				collect(surfaceNodeSlice(ch.Props["children"]), "", d+1)
			case "Button", "IconButton":
				act := ex.extractActionButton(ch, name)
				form.Actions = append(form.Actions, act)
				if form.SubmitAction == "" || act.Style == "primary" {
					form.SubmitAction = act.ActionID
					form.SubmitLabel = act.Label
				}
			case "Buttons":
				for _, b := range surfaceNodeSlice(ch.Props["children"]) {
					if b != nil && (b.Type == "Button" || b.Type == "IconButton") {
						act := ex.extractActionButton(b, name)
						form.Actions = append(form.Actions, act)
						if form.SubmitAction == "" || act.Style == "primary" {
							form.SubmitAction = act.ActionID
							form.SubmitLabel = act.Label
						}
					}
				}
			default:
				if field, ok := ex.extractFormField(ch, name, labelOverride); ok {
					form.Fields = append(form.Fields, field)
				} else {
					extraBlocks = append(extraBlocks, ex.extractNode(ch, d+1, name)...)
				}
			}
		}
	}
	collect(surfaceNodeSlice(node.Props["children"]), "", depth+1)
	var out []SurfaceBlock
	if len(form.Fields) > 0 || len(form.Actions) > 0 {
		out = append(out, SurfaceBlock{
			NodeID: ex.nextNodeID(node, "form"),
			Kind:   BlockForm,
			Form:   form,
		})
	}
	out = append(out, extraBlocks...)
	return out
}

func (ex *surfaceExtractor) extractStandaloneFormField(node *ComponentNode, formName string) []SurfaceBlock {
	labelOverride := ""
	target := node
	if node.Type == "FormControl" {
		labelOverride = ex.strProp(node, "label")
		inner, ok := node.Props["child"].(*ComponentNode)
		if !ok || inner == nil {
			return nil
		}
		target = inner
	}
	field, ok := ex.extractFormField(target, formName, labelOverride)
	if !ok {
		return nil
	}
	return []SurfaceBlock{{
		NodeID: ex.nextNodeID(node, "form"),
		Kind:   BlockForm,
		Form: &SurfaceForm{
			Name:   formName,
			Fields: []SurfaceFormField{field},
		},
	}}
}

func (ex *surfaceExtractor) extractFormField(node *ComponentNode, formName, labelOverride string) (SurfaceFormField, bool) {
	if node == nil {
		return SurfaceFormField{}, false
	}
	var fieldType string
	valKey := "value"
	switch node.Type {
	case "Input":
		fieldType = "input"
	case "TextArea":
		fieldType = "textarea"
	case "NumberInput", "Stepper", "Rating":
		fieldType = "number"
	case "Slider", "RangeSlider":
		fieldType = "slider"
	case "Select", "Combobox", "SegmentedControl":
		fieldType = "select"
	case "RadioGroup", "Choice", "Chips", "OptionCards":
		fieldType = "radio"
	case "DatePicker", "DateRangePicker":
		fieldType = "date"
	case "Checkbox", "CheckBoxGroup":
		fieldType = "checkbox"
		valKey = "checked"
	case "Toggle", "SwitchGroup":
		fieldType = "toggle"
		valKey = "checked"
	case "ColorPicker":
		fieldType = "input"
	default:
		return SurfaceFormField{}, false
	}
	name := ex.strProp(node, "name")
	if name == "" {
		name = node.StatementID
	}
	label := labelOverride
	if label == "" {
		label = ex.strProp(node, "label")
	}
	val := ex.resolveValue(node.Props[valKey])
	if val == nil && valKey == "checked" {
		val = ex.resolveValue(node.Props["value"])
	}
	if ex.rt != nil && name != "" {
		if existing, ok := ex.rt.ExistingFormFieldValue(formName, name); ok {
			val = existing
		}
	}
	field := SurfaceFormField{
		Name:        name,
		Label:       label,
		FieldType:   fieldType,
		Value:       val,
		Placeholder: ex.strProp(node, "placeholder"),
	}
	if mn, ok := stdNum(ex.resolveValue(node.Props["min"])); ok {
		field.Min = &mn
	}
	if mx, ok := stdNum(ex.resolveValue(node.Props["max"])); ok {
		field.Max = &mx
	}
	if st, ok := stdNum(ex.resolveValue(node.Props["step"])); ok {
		field.Step = &st
	}
	if rules, ok := node.Props["rules"].(map[string]any); ok {
		field.Required = ruleBool(rules, "required")
	}
	if items, ok := node.Props["items"].([]any); ok {
		for _, item := range items {
			switch x := item.(type) {
			case *ComponentNode:
				v := ex.strProp(x, "value")
				l := ex.strProp(x, "label")
				if l == "" {
					l = v
				}
				field.Options = append(field.Options, SurfaceFormOption{Value: v, Label: l})
			case map[string]any:
				v := strings.TrimSpace(concatStringJS(x["value"]))
				l := strings.TrimSpace(concatStringJS(x["label"]))
				if l == "" {
					l = v
				}
				field.Options = append(field.Options, SurfaceFormOption{Value: v, Label: l})
			case string:
				field.Options = append(field.Options, SurfaceFormOption{Value: x, Label: x})
			}
		}
	}
	return field, true
}

func (ex *surfaceExtractor) extractActionButton(node *ComponentNode, formName string) SurfaceAction {
	lbl := ex.strProp(node, "label")
	if lbl == "" {
		lbl = ex.strProp(node, "icon")
	}
	if lbl == "" {
		lbl = "Action"
	}
	style := ex.strProp(node, "variant")
	if style == "" {
		style = "secondary"
	}
	plan, _ := node.Props["action"].(*ActionPlan)
	return ex.actionFromPlan(node, lbl, style, plan, formName)
}

func (ex *surfaceExtractor) actionFromPlan(
	node *ComponentNode,
	label string,
	style string,
	plan *ActionPlan,
	formName string,
) SurfaceAction {
	ex.actSeq++
	actionID := fmt.Sprintf("act_%d", ex.actSeq)
	if node != nil && strings.TrimSpace(node.StatementID) != "" {
		actionID = fmt.Sprintf("%s_%d", node.StatementID, ex.actSeq)
	}
	act := SurfaceAction{
		ActionID:        actionID,
		Label:           label,
		Style:           style,
		RequiresConfirm: strings.EqualFold(style, "danger"),
	}
	params := make(map[string]any)
	if formName != "" {
		params["form_name"] = formName
	}
	if plan != nil && len(plan.Actions) > 0 {
		first := plan.Actions[0]
		act.ActionType = first.Action
		steps := make([]map[string]any, 0, len(plan.Actions))
		for _, st := range plan.Actions {
			if st.Action == "Run" && len(st.Args) > 0 {
				if target, ok := st.Args[0].(string); ok && ex.doc != nil && ex.doc.Mutations[target] != nil {
					act.RequiresConfirm = true
				}
			}
			steps = append(steps, map[string]any{
				"action": st.Action,
				"args":   st.Args,
			})
		}
		params["steps"] = steps
	}
	if len(params) > 0 {
		act.Params = params
	}
	return act
}

func (ex *surfaceExtractor) extractFollowUpActions(node *ComponentNode) []SurfaceBlock {
	items, _ := node.Props["items"].([]any)
	if len(items) == 0 {
		return nil
	}
	acts := make([]SurfaceAction, 0, len(items))
	for _, item := range items {
		var lbl, prompt string
		switch x := item.(type) {
		case string:
			lbl, prompt = strings.TrimSpace(x), strings.TrimSpace(x)
		case map[string]any:
			lbl = strings.TrimSpace(concatStringJS(x["label"]))
			prompt = strings.TrimSpace(concatStringJS(x["prompt"]))
			if lbl == "" {
				lbl = prompt
			}
			if prompt == "" {
				prompt = lbl
			}
		}
		if lbl == "" {
			continue
		}
		ex.actSeq++
		acts = append(acts, SurfaceAction{
			ActionID:   fmt.Sprintf("followup_%d", ex.actSeq),
			Label:      lbl,
			Style:      "secondary",
			ActionType: "ToAssistant",
			Params:     map[string]any{"prompt": prompt},
		})
	}
	if len(acts) == 0 {
		return nil
	}
	return []SurfaceBlock{{
		NodeID:  ex.nextNodeID(node, "followup"),
		Kind:    BlockActions,
		Actions: acts,
	}}
}

func (ex *surfaceExtractor) extractMarkdownContent(node *ComponentNode) string {
	switch node.Type {
	case "Heading":
		lvl := int(toNumber(node.Props["level"]))
		if lvl < 1 || lvl > 6 {
			lvl = 2
		}
		return strings.Repeat("#", lvl) + " " + ex.strProp(node, "text")
	case "Text", "TextContent":
		txt := ex.rawStrProp(node, "text")
		if strings.TrimSpace(txt) == "" {
			return ""
		}
		switch ex.strProp(node, "variant") {
		case "heading":
			return "### " + strings.TrimSpace(txt)
		case "code":
			return "`" + txt + "`"
		default:
			return txt
		}
	case "Markdown":
		return ex.rawStrProp(node, "content")
	case "Badge", "Tag":
		if txt := ex.strProp(node, "text"); txt != "" {
			return "`" + txt + "`"
		}
		return ""
	case "Alert", "Callout":
		if node.Type == "Callout" {
			if vis, ok := node.Props["visible"]; ok && vis != nil && !toBool(ex.resolveValue(vis)) {
				return ""
			}
		}
		tone := strings.ToUpper(ex.strProp(node, "tone"))
		t := ex.strProp(node, "title")
		msg := ex.rawStrProp(node, "message")
		var b strings.Builder
		if tone != "" {
			b.WriteString("**[")
			b.WriteString(tone)
			b.WriteString("] ")
			b.WriteString(t)
			b.WriteString("**")
		} else if t != "" {
			b.WriteString("**")
			b.WriteString(t)
			b.WriteString("**")
		}
		if strings.TrimSpace(msg) != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(msg)
		}
		return b.String()
	case "Quote":
		txt := ex.rawStrProp(node, "text")
		cite := ex.strProp(node, "cite")
		if txt == "" {
			return ""
		}
		var b strings.Builder
		for i, ln := range strings.Split(txt, "\n") {
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString("> ")
			b.WriteString(ln)
		}
		if cite != "" {
			b.WriteString("\n> — ")
			b.WriteString(cite)
		}
		return b.String()
	case "Code":
		lang := ex.strProp(node, "language")
		code := ex.rawStrProp(node, "code")
		return "```" + lang + "\n" + code + "\n```"
	case "Diff":
		path := ex.strProp(node, "path")
		patch := ex.rawStrProp(node, "patch")
		if path != "" {
			return "**" + path + "**\n```diff\n" + patch + "\n```"
		}
		return "```diff\n" + patch + "\n```"
	case "Divider":
		if lbl := ex.strProp(node, "label"); lbl != "" {
			return "--- " + lbl + " ---"
		}
		return "---"
	case "KeyValue":
		items, _ := node.Props["items"].([]any)
		var lines []string
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				k := strings.TrimSpace(concatStringJS(m["key"]))
				if k == "" {
					k = strings.TrimSpace(concatStringJS(m["label"]))
				}
				v := concatStringJS(m["value"])
				if k != "" || v != "" {
					lines = append(lines, fmt.Sprintf("- **%s**: %s", k, v))
				}
			}
		}
		return strings.Join(lines, "\n")
	case "List":
		items, _ := node.Props["items"].([]any)
		var lines []string
		for _, item := range items {
			lines = append(lines, "- "+toStringJS(item))
		}
		return strings.Join(lines, "\n")
	case "Steps":
		items := surfaceNodeSlice(node.Props["items"])
		var lines []string
		for i, st := range items {
			status := ex.strProp(st, "status")
			dur := ex.strProp(st, "duration")
			detail := ex.strProp(st, "detail")
			line := fmt.Sprintf("%d. **%s**", i+1, ex.strProp(st, "title"))
			if status != "" {
				line += " `[" + status + "]`"
			}
			if dur != "" {
				line += " (" + dur + ")"
			}
			if detail != "" {
				line += " — " + detail
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	case "Timeline":
		items := surfaceNodeSlice(node.Props["items"])
		var lines []string
		for _, item := range items {
			ts := ex.strProp(item, "timestamp")
			t := ex.strProp(item, "title")
			detail := ex.strProp(item, "detail")
			line := "- "
			if ts != "" {
				line += "`" + ts + "` "
			}
			line += "**" + t + "**"
			if detail != "" {
				line += ": " + detail
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	case "Breakdown":
		items, _ := node.Props["items"].([]any)
		unit := ex.strProp(node, "unit")
		var lines []string
		if t := ex.strProp(node, "title"); t != "" {
			lines = append(lines, "**"+t+"**")
		}
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				lbl := strings.TrimSpace(concatStringJS(m["label"]))
				val := concatStringJS(m["value"])
				if unit != "" {
					val += unit
				}
				lines = append(lines, fmt.Sprintf("- %s: %s", lbl, val))
			}
		}
		return strings.Join(lines, "\n")
	case "SourceNote":
		var parts []string
		if s := ex.strProp(node, "source"); s != "" {
			parts = append(parts, "Source: "+s)
		}
		if s := ex.strProp(node, "dateRange"); s != "" {
			parts = append(parts, s)
		}
		if s := ex.strProp(node, "asOf"); s != "" {
			parts = append(parts, "as of "+s)
		}
		if len(parts) == 0 {
			return ""
		}
		return "*" + strings.Join(parts, " · ") + "*"
	case "Image":
		src := ex.strProp(node, "src")
		alt := ex.strProp(node, "alt")
		if src == "" {
			return ""
		}
		return fmt.Sprintf("![%s](%s)", alt, src)
	case "EmptyState":
		t := ex.strProp(node, "title")
		msg := ex.strProp(node, "message")
		if msg != "" {
			return fmt.Sprintf("**%s**\n%s", t, msg)
		}
		return t
	case "RelativeTime":
		return ex.strProp(node, "timestamp")
	case "Flashcard":
		return fmt.Sprintf("**%s**\n%s", ex.strProp(node, "front"), ex.strProp(node, "back"))
	case "Timer":
		sec := int(math.Round(toNumber(ex.resolveValue(node.Props["seconds"]))))
		lbl := ex.strProp(node, "label")
		if lbl != "" {
			return fmt.Sprintf("**%s**: %ds", lbl, sec)
		}
		return fmt.Sprintf("%ds", sec)
	case "Avatar":
		return ex.strProp(node, "name")
	case "Tree":
		nodes, _ := node.Props["nodes"].([]any)
		var lines []string
		var walkTree func(list []any, indent int)
		walkTree = func(list []any, indent int) {
			if indent > 8 {
				return
			}
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					lbl := strings.TrimSpace(concatStringJS(m["label"]))
					if lbl == "" {
						lbl = strings.TrimSpace(concatStringJS(m["id"]))
					}
					lines = append(lines, strings.Repeat("  ", indent)+"- "+lbl)
					if ch, ok := m["children"].([]any); ok {
						walkTree(ch, indent+1)
					}
				}
			}
		}
		walkTree(nodes, 0)
		return strings.Join(lines, "\n")
	}
	return ""
}
