package openui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// PropSpec describes a single positional property or parameter in a LibrarySpec.
type PropSpec struct {
	Name              string
	Type              string
	Enum              []string
	Required          bool
	Default           any
	HasDefault        bool
	Bindable          bool
	ComponentSlot     bool
	AllowedComponents []string
	IsActionSlot      bool
	Items             *PropSpec
}

// ComponentSpec defines one allowlisted component and its positional prop order.
type ComponentSpec struct {
	Name        string
	Description string
	Props       []PropSpec
}

// FunctionSpec defines a synchronous custom @Function in a LibrarySpec.
type FunctionSpec struct {
	Name        string
	Description string
	Params      []PropSpec
	ReturnType  string
	Fn          func(args map[string]any) (any, error)
}

// ActionSpec defines a custom @Action in a LibrarySpec.
type ActionSpec struct {
	Name        string
	Description string
	Params      []PropSpec
}

// LibrarySpec describes the components, custom functions, and custom actions
// accepted by the parser, evaluator, and renderer.
type LibrarySpec struct {
	ID         string
	Version    string
	Root       string
	Components map[string]*ComponentSpec
	Functions  map[string]*FunctionSpec
	Actions    map[string]*ActionSpec
}

func (l *LibrarySpec) LookupComponent(name string) (*ComponentSpec, bool) {
	if l == nil || l.Components == nil {
		return nil, false
	}
	spec, ok := l.Components[name]
	return spec, ok
}

func (l *LibrarySpec) LookupFunction(name string) (*FunctionSpec, bool) {
	if l == nil || l.Functions == nil {
		return nil, false
	}
	spec, ok := l.Functions[name]
	return spec, ok
}

func (l *LibrarySpec) LookupAction(name string) (*ActionSpec, bool) {
	if l == nil || l.Actions == nil {
		return nil, false
	}
	spec, ok := l.Actions[name]
	return spec, ok
}

// RegisterFunction attaches a pure synchronous implementation to a library.
func (l *LibrarySpec) RegisterFunction(spec *FunctionSpec) {
	if l == nil || spec == nil || spec.Name == "" {
		return
	}
	if l.Functions == nil {
		l.Functions = make(map[string]*FunctionSpec)
	}
	if existing, ok := l.Functions[spec.Name]; ok && len(spec.Params) == 0 {
		existing.Fn = spec.Fn
		return
	}
	l.Functions[spec.Name] = spec
}

// AvailableComponentNames returns sorted allowlisted component names for hints.
func (l *LibrarySpec) AvailableComponentNames() []string {
	if l == nil {
		return nil
	}
	out := make([]string, 0, len(l.Components))
	for name := range l.Components {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

type orderedKV struct {
	Key string
	Raw json.RawMessage
}

func parseOrderedObject(raw json.RawMessage) ([]orderedKV, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("expected JSON object")
	}
	var out []orderedKV
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := kTok.(string)
		if !ok {
			return nil, fmt.Errorf("expected string key")
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		out = append(out, orderedKV{Key: key, Raw: val})
	}
	return out, nil
}

// ParseLibrarySpecJSON loads an OpenUI 1.0 library.json specification while
// preserving the exact JSON property key order for positional arguments.
func ParseLibrarySpecJSON(data []byte) (*LibrarySpec, error) {
	var raw struct {
		ID         string `json:"id"`
		Version    string `json:"version"`
		Root       string `json:"root"`
		Components map[string]struct {
			Signature   string `json:"signature"`
			Description string `json:"description"`
		} `json:"components"`
		Schema struct {
			Properties json.RawMessage `json:"properties"`
			Defs       json.RawMessage `json:"$defs"`
			Functions  json.RawMessage `json:"functions"`
			Actions    json.RawMessage `json:"actions"`
		} `json:"schema"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}

	lib := &LibrarySpec{
		ID:         raw.ID,
		Version:    raw.Version,
		Root:       raw.Root,
		Components: make(map[string]*ComponentSpec),
		Functions:  make(map[string]*FunctionSpec),
		Actions:    make(map[string]*ActionSpec),
	}

	compNames := make(map[string]bool)
	if len(raw.Schema.Properties) > 0 {
		props, err := parseOrderedObject(raw.Schema.Properties)
		if err != nil {
			return nil, err
		}
		for _, kv := range props {
			compNames[kv.Key] = true
		}
	}

	if len(raw.Schema.Defs) > 0 {
		defs, err := parseOrderedObject(raw.Schema.Defs)
		if err != nil {
			return nil, err
		}
		for _, kv := range defs {
			if !compNames[kv.Key] {
				continue
			}
			cs, err := parseComponentDef(kv.Key, kv.Raw, raw.Components[kv.Key].Signature, compNames)
			if err != nil {
				return nil, err
			}
			lib.Components[kv.Key] = cs
		}
	}

	if len(raw.Schema.Functions) > 0 {
		fns, err := parseOrderedObject(raw.Schema.Functions)
		if err != nil {
			return nil, err
		}
		for _, kv := range fns {
			fs, err := parseFunctionDef(kv.Key, kv.Raw, compNames)
			if err != nil {
				return nil, err
			}
			lib.Functions[kv.Key] = fs
		}
	}

	if len(raw.Schema.Actions) > 0 {
		acts, err := parseOrderedObject(raw.Schema.Actions)
		if err != nil {
			return nil, err
		}
		for _, kv := range acts {
			as, err := parseActionDef(kv.Key, kv.Raw, compNames)
			if err != nil {
				return nil, err
			}
			lib.Actions[kv.Key] = as
		}
	}

	return lib, nil
}

func parseOrderedProps(
	rawProps json.RawMessage,
	required []string,
	bindable map[string]bool,
	compNames map[string]bool,
) ([]PropSpec, error) {
	if len(rawProps) == 0 {
		return nil, nil
	}
	reqSet := make(map[string]bool, len(required))
	for _, r := range required {
		reqSet[r] = true
	}
	props, err := parseOrderedObject(rawProps)
	if err != nil {
		return nil, err
	}
	var out []PropSpec
	for _, pkv := range props {
		ps := parsePropSchema(pkv.Key, pkv.Raw, reqSet[pkv.Key], compNames)
		if bindable[pkv.Key] {
			ps.Bindable = true
		}
		out = append(out, ps)
	}
	return out, nil
}

func parseComponentDef(
	name string,
	raw json.RawMessage,
	signature string,
	compNames map[string]bool,
) (*ComponentSpec, error) {
	var obj struct {
		Description string          `json:"description"`
		Properties  json.RawMessage `json:"properties"`
		Required    []string        `json:"required"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	props, err := parseOrderedProps(obj.Properties, obj.Required, parseBindableProps(signature), compNames)
	if err != nil {
		return nil, err
	}
	return &ComponentSpec{
		Name:        name,
		Description: obj.Description,
		Props:       props,
	}, nil
}

func parseBindableProps(sig string) map[string]bool {
	out := make(map[string]bool)
	open := strings.IndexByte(sig, '(')
	closeIdx := strings.LastIndexByte(sig, ')')
	if open < 0 || closeIdx <= open {
		return out
	}
	for _, part := range strings.Split(sig[open+1:closeIdx], ",") {
		if !strings.Contains(part, "$binding<") {
			continue
		}
		namePart, _, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		name := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(namePart), "?"))
		if name != "" {
			out[name] = true
		}
	}
	return out
}

func parseFunctionDef(name string, raw json.RawMessage, compNames map[string]bool) (*FunctionSpec, error) {
	var obj struct {
		Description string `json:"description"`
		Params      struct {
			Properties json.RawMessage `json:"properties"`
			Required   []string        `json:"required"`
		} `json:"params"`
		Returns struct {
			Type string `json:"type"`
		} `json:"returns"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	params, err := parseOrderedProps(obj.Params.Properties, obj.Params.Required, nil, compNames)
	if err != nil {
		return nil, err
	}
	return &FunctionSpec{
		Name:        name,
		Description: obj.Description,
		Params:      params,
		ReturnType:  obj.Returns.Type,
	}, nil
}

func parseActionDef(name string, raw json.RawMessage, compNames map[string]bool) (*ActionSpec, error) {
	var obj struct {
		Description string `json:"description"`
		Params      struct {
			Properties json.RawMessage `json:"properties"`
			Required   []string        `json:"required"`
		} `json:"params"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	params, err := parseOrderedProps(obj.Params.Properties, obj.Params.Required, nil, compNames)
	if err != nil {
		return nil, err
	}
	return &ActionSpec{
		Name:        name,
		Description: obj.Description,
		Params:      params,
	}, nil
}

func parsePropSchema(name string, raw json.RawMessage, required bool, compNames map[string]bool) PropSpec {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	ps := PropSpec{Name: name, Required: required, Type: "any"}
	if m == nil {
		return ps
	}
	if t, ok := m["type"].(string); ok && t != "" {
		ps.Type = t
	}
	if def, ok := m["default"]; ok {
		ps.Default = def
		ps.HasDefault = true
	}
	if enumList, ok := m["enum"].([]any); ok {
		for _, item := range enumList {
			if s, ok := item.(string); ok {
				ps.Enum = append(ps.Enum, s)
			}
		}
	}
	if ref, ok := m["$ref"].(string); ok {
		target := strings.TrimPrefix(ref, "#/$defs/")
		if target == "ActionExpression" || !compNames[target] {
			ps.IsActionSlot = true
		} else {
			ps.ComponentSlot = true
			ps.AllowedComponents = []string{target}
		}
	}
	if anyOf, ok := m["anyOf"].([]any); ok && len(anyOf) > 0 {
		allComp := true
		allAction := true
		var allowed []string
		for _, opt := range anyOf {
			om, ok := opt.(map[string]any)
			if !ok {
				allComp, allAction = false, false
				break
			}
			ref, ok := om["$ref"].(string)
			if !ok {
				allComp, allAction = false, false
				break
			}
			target := strings.TrimPrefix(ref, "#/$defs/")
			if compNames[target] {
				allowed = append(allowed, target)
				allAction = false
			} else {
				allComp = false
			}
		}
		if allComp && len(allowed) > 0 {
			ps.ComponentSlot = true
			ps.AllowedComponents = allowed
		} else if allAction {
			ps.IsActionSlot = true
		}
	}
	if itemsRaw, ok := m["items"]; ok {
		if b, err := json.Marshal(itemsRaw); err == nil {
			sub := parsePropSchema(name+"[]", b, false, compNames)
			ps.Items = &sub
		}
	}
	return ps
}

// DefaultNeoWarpLibrary returns NeoWarp's allowlisted native component catalog
// mapped to kit, declarative, markdown, diff, chart, and MyGo widgets.
func DefaultNeoWarpLibrary() *LibrarySpec {
	anyChild := &PropSpec{Type: "any", ComponentSlot: true}
	lib := &LibrarySpec{
		ID:         "neowarp-openui",
		Version:    "1.0.0",
		Root:       "Stack",
		Components: make(map[string]*ComponentSpec),
		Functions:  make(map[string]*FunctionSpec),
		Actions:    make(map[string]*ActionSpec),
	}
	add := func(name string, props ...PropSpec) {
		lib.Components[name] = &ComponentSpec{Name: name, Props: props}
	}
	reqStr := func(name string) PropSpec { return PropSpec{Name: name, Type: "string", Required: true} }
	optStr := func(name string) PropSpec { return PropSpec{Name: name, Type: "string"} }
	reqNum := func(name string) PropSpec { return PropSpec{Name: name, Type: "number", Required: true} }
	optNum := func(name string) PropSpec { return PropSpec{Name: name, Type: "number"} }
	optBool := func(name string) PropSpec { return PropSpec{Name: name, Type: "boolean"} }
	reqAny := func(name string) PropSpec { return PropSpec{Name: name, Type: "any", Required: true} }
	optGap := func(name string) PropSpec { return PropSpec{Name: name, Type: "gap"} }
	enumProp := func(name string, vals ...string) PropSpec { return PropSpec{Name: name, Type: "string", Enum: vals} }
	reqArr := func(name string, items *PropSpec) PropSpec {
		return PropSpec{Name: name, Type: "array", Required: true, Items: items}
	}
	optArr := func(name string, items *PropSpec) PropSpec { return PropSpec{Name: name, Type: "array", Items: items} }
	bindStr := func(name string) PropSpec { return PropSpec{Name: name, Type: "string", Bindable: true} }
	bindBool := func(name string) PropSpec { return PropSpec{Name: name, Type: "boolean", Bindable: true} }
	bindNum := func(name string) PropSpec { return PropSpec{Name: name, Type: "number", Bindable: true} }
	bindAny := func(name string) PropSpec { return PropSpec{Name: name, Type: "any", Bindable: true} }
	actionSlot := func(name string) PropSpec { return PropSpec{Name: name, Type: "any", IsActionSlot: true} }
	compArr := func(name string, allowed ...string) PropSpec {
		return reqArr(name, &PropSpec{Type: "any", ComponentSlot: true, AllowedComponents: allowed})
	}
	statProps := []PropSpec{
		reqStr("label"), reqAny("value"), optStr("delta"),
		optNum("previous"), enumProp("goodWhen", "up", "down", "neutral"),
		enumProp("format", "number", "currency", "percent", "compact"),
		optArr("history", nil), optStr("unit"),
	}
	inputProps := []PropSpec{reqStr("name"), optStr("placeholder"), bindStr("value"), {Name: "rules", Type: "object"}}
	boolCtrlProps := []PropSpec{reqStr("name"), optStr("label"), bindBool("checked")}

	add("Stack", reqArr("children", anyChild), enumProp("direction", "row", "column"), optGap("gap"))
	add("Row", reqArr("children", anyChild), optGap("gap"))
	add("Column", reqArr("children", anyChild), optGap("gap"))
	add("Grid", reqArr("children", anyChild), optNum("columns"), optGap("gap"))
	add("Box", optArr("children", anyChild), optNum("padding"), optStr("bg"), optBool("border"), optNum("radius"),
		enumProp("direction", "row", "column"), optGap("gap"))
	add("Spacer", optNum("size"))
	add("Card", reqStr("title"), optArr("children", anyChild), optStr("subtitle"))
	add("Header", reqStr("title"), optStr("subtitle"))
	add("Tabs", reqArr("items", anyChild), bindStr("value"))
	add("TabItem", reqStr("value"), reqStr("label"), optArr("children", anyChild))
	add("Divider", optStr("label"))
	add("Collapsible", reqStr("title"), optArr("children", anyChild), bindBool("open"))
	add("Details", reqStr("summary"), optArr("children", anyChild), bindBool("open"))
	add("Accordion", compArr("items", "AccordionItem", "Collapsible"))
	add("AccordionItem", reqStr("title"), optArr("children", anyChild), bindBool("open"))
	add("Modal", reqStr("title"), optArr("children", anyChild), bindBool("open"), optStr("size"))
	add("Popover", reqAny("trigger"), optArr("children", anyChild), bindBool("open"))
	add("Carousel", reqArr("items", anyChild), optNum("itemWidth"))
	add("Text", reqStr("text"), enumProp("variant", "body", "heading", "muted", "code"))
	add("TextContent", reqStr("text"))
	add("Heading", reqStr("text"), optNum("level"))
	add("Markdown", reqStr("content"))
	add("Math", reqStr("tex"), optBool("inline"))
	add("Badge", reqStr("text"), enumProp("tone", "neutral", "muted", "accent", "info", "success", "warning", "error", "gray", "green", "red"))
	add("Tag", reqStr("text"), enumProp("color", "gray", "green", "red", "accent", "warning"))
	add("Alert", reqStr("title"), optStr("message"), enumProp("tone", "info", "success", "warning", "error"))
	add("Callout", reqStr("title"), optStr("message"), enumProp("tone", "neutral", "info", "success", "warning", "error"), bindBool("visible"))
	add("Stat", statProps...)
	add("KPI", statProps...)
	add("Goal", reqStr("label"), reqNum("value"), reqNum("target"), optStr("unit"), optStr("tone"), optArr("history", nil))
	add("Metric", reqStr("label"), PropSpec{Name: "value", Type: "number", Required: true})
	add("Breakdown", reqArr("items", nil), optStr("unit"), optNum("max"), optStr("title"))
	add("FilterBar", reqArr("filters", anyChild))
	add("SourceNote", reqStr("source"), optStr("dateRange"), optStr("asOf"), optStr("basis"), optStr("url"), optArr("filters", nil))
	add("Steps", compArr("items", "StepItem"), optStr("direction"))
	add("StepItem", reqStr("title"), optStr("status"), optStr("duration"), optStr("detail"))
	add("Timeline", compArr("items", "TimelineItem"))
	add("TimelineItem", reqStr("title"), optStr("timestamp"), optStr("detail"), optStr("tone"))
	add("KeyValue", reqArr("items", nil))
	add("Progress", reqNum("value"), optNum("max"), optStr("label"), optStr("tone"))
	add("Quote", reqStr("text"), optStr("cite"))
	add("Tree", reqArr("nodes", nil), bindStr("selected"))
	add("Avatar", reqStr("name"), optStr("src"), optNum("size"))
	add("RelativeTime", reqAny("timestamp"))
	add("EmptyState", reqStr("title"), optStr("message"), PropSpec{Name: "action", Type: "any", ComponentSlot: true})
	add("Skeleton", optStr("variant"), optNum("lines"))
	add("Spinner", optStr("label"))
	add("Image", reqStr("src"), optStr("alt"), optStr("aspectRatio"), optStr("fit"))
	add("FollowUpBlock", reqArr("items", nil))
	add("Timer", bindNum("seconds"), optStr("label"), optBool("autoStart"))
	add("Flashcard", reqStr("front"), reqStr("back"), optStr("hint"))
	add("Wireframe", reqStr("title"), optArr("children", anyChild), optStr("variant"))
	add("Screen", reqStr("title"), optArr("children", anyChild), optStr("url"))
	add("Phone", reqStr("title"), optArr("children", anyChild))

	add("Table", compArr("columns", "Col"), optBool("searchable"), optNum("pageSize"),
		optStr("groupBy"), optBool("showTotals"), optBool("freezeFirst"), optStr("title"))
	add("Col", reqStr("label"), optArr("data", nil),
		enumProp("kind", "text", "number", "bar", "delta", "sparkline", "progress", "badge", "link"),
		optBool("sortable"), enumProp("total", "sum", "avg"), optStr("format"), optStr("unit"))
	add("EditableTable", reqStr("name"), reqArr("columns", nil), reqArr("rows", nil))
	add("List", reqArr("items", nil))
	add("Code", reqStr("code"), optStr("language"))
	add("Diff", reqStr("path"), reqStr("patch"))

	add("Chart", reqStr("title"),
		enumProp("type", "bar", "line", "area", "pie", "donut", "horizontal_bar", "scatter",
			"radar", "radial", "funnel", "waterfall", "heatmap", "gantt"),
		optArr("labels", nil), optArr("series", nil))
	add("BarChart", reqArr("labels", nil), reqArr("series", nil), optStr("title"))
	add("LineChart", reqArr("labels", nil), reqArr("series", nil), optStr("title"))
	add("AreaChart", reqArr("labels", nil), reqArr("series", nil), optStr("title"), optStr("stacked"), optNum("forecastFrom"))
	add("HorizontalBarChart", reqArr("labels", nil), reqArr("series", nil), optStr("title"))
	add("RadarChart", reqArr("labels", nil), reqArr("series", nil), optStr("title"))
	add("PieChart", reqArr("labels", nil), optArr("values", nil), optStr("title"), enumProp("variant", "pie", "donut"))
	add("RadialChart", reqArr("labels", nil), optArr("values", nil), optStr("title"))
	add("Gauge", reqStr("label"), reqNum("value"), optNum("max"), optStr("unit"), optStr("tone"), optNum("min"))
	add("Sparkline", reqArr("values", nil), optStr("tone"), optNum("height"), optNum("width"))
	add("SingleStackedBarChart", reqArr("items", nil), optStr("title"), optArr("values", nil))
	add("WaterfallChart", reqArr("labels", nil), reqArr("values", nil), optStr("title"), optArr("totals", nil))
	add("FunnelChart", reqArr("labels", nil), reqArr("values", nil), optStr("title"))
	add("Heatmap", reqArr("rowLabels", nil), reqArr("colLabels", nil), reqArr("cells", nil), optStr("title"))
	add("Gantt", reqArr("items", nil), optStr("title"))
	add("DistributionChart", reqArr("items", nil), optStr("title"))
	add("DumbbellChart", reqArr("items", nil), optStr("title"))
	add("IntervalsChart", reqArr("items", nil), optStr("title"))
	add("StatusTimeline", reqArr("rows", nil), optStr("title"))
	add("Leaderboard", reqArr("items", nil), optStr("title"), optStr("unit"))
	add("ChecksRing", reqArr("items", nil), optNum("size"), optStr("label"))
	add("Series", reqStr("name"), reqArr("values", nil), optArr("lows", nil), optArr("highs", nil), optStr("colorToken"))
	add("Slice", reqStr("label"), reqNum("value"), optStr("colorToken"))

	svgPrims := &PropSpec{
		Type: "any", ComponentSlot: true,
		AllowedComponents: []string{"G", "Rect", "Circle", "Ellipse", "Line", "Path", "Polyline", "Polygon", "SvgText"},
	}
	add("Svg", reqArr("children", svgPrims), optStr("viewBox"), optStr("title"), optNum("height"))
	add("G", reqArr("children", svgPrims), optStr("transform"), optStr("fill"), optStr("stroke"), optNum("opacity"))
	add("Rect", reqNum("x"), reqNum("y"), reqNum("width"), reqNum("height"),
		optNum("rx"), optStr("fill"), optStr("stroke"), optNum("strokeWidth"), optNum("opacity"))
	add("Circle", reqNum("cx"), reqNum("cy"), reqNum("r"),
		optStr("fill"), optStr("stroke"), optNum("strokeWidth"), optNum("opacity"))
	add("Ellipse", reqNum("cx"), reqNum("cy"), reqNum("rx"), reqNum("ry"),
		optStr("fill"), optStr("stroke"), optNum("strokeWidth"), optNum("opacity"))
	add("Line", reqNum("x1"), reqNum("y1"), reqNum("x2"), reqNum("y2"),
		optStr("stroke"), optNum("strokeWidth"), optStr("strokeDasharray"), optStr("markerEnd"), optNum("opacity"))
	add("Path", reqStr("d"), optStr("fill"), optStr("stroke"), optNum("strokeWidth"),
		optStr("strokeDasharray"), optStr("markerEnd"), optNum("opacity"))
	add("Polyline", reqStr("points"), optStr("fill"), optStr("stroke"), optNum("strokeWidth"), optStr("markerEnd"), optNum("opacity"))
	add("Polygon", reqStr("points"), optStr("fill"), optStr("stroke"), optNum("strokeWidth"), optNum("opacity"))
	add("SvgText", reqNum("x"), reqNum("y"), reqStr("text"), optNum("fontSize"), optStr("fill"), optStr("textAnchor"), optStr("fontWeight"))

	diagramProps := []PropSpec{
		reqStr("title"), reqArr("nodes", nil), optArr("edges", nil),
		enumProp("direction", "TB", "LR"), optArr("groups", nil),
	}
	add("Diagram", diagramProps...)
	add("FlowGraph", diagramProps...)
	add("DiagramNode", reqStr("id"), reqStr("label"), optStr("subtitle"), optStr("group"),
		optStr("tone"), optStr("shape"), actionSlot("action"))
	add("DiagramEdge", reqStr("from"), reqStr("to"), optStr("label"), optStr("style"))
	add("DiagramGroup", reqStr("id"), reqStr("label"), optStr("tone"))

	add("Button", reqStr("label"), actionSlot("action"), enumProp("variant", "primary", "secondary", "danger"), actionSlot("share"))
	add("Buttons", reqArr("children", anyChild))
	add("Form", reqStr("name"), reqArr("children", anyChild))
	add("FormControl", reqStr("label"), PropSpec{Name: "child", Type: "any", Required: true, ComponentSlot: true})
	add("Input", inputProps...)
	add("TextArea", inputProps...)
	add("Select", reqStr("name"), compArr("items", "SelectItem"), bindStr("value"))
	add("SelectItem", reqStr("value"), reqStr("label"), optStr("description"))
	add("Checkbox", boolCtrlProps...)
	add("Toggle", boolCtrlProps...)
	add("Slider", reqStr("name"), reqNum("min"), reqNum("max"), optNum("step"), bindNum("value"), optStr("unit"), optStr("label"))
	add("RangeSlider", reqStr("name"), reqNum("min"), reqNum("max"), optNum("step"), bindNum("low"), bindNum("high"), optStr("unit"), optStr("label"))
	add("NumberInput", reqStr("name"), optNum("min"), optNum("max"), optNum("step"), bindNum("value"), optStr("placeholder"), optStr("label"))
	add("Stepper", reqStr("name"), optNum("min"), optNum("max"), optNum("step"), bindNum("value"), optStr("label"))
	add("DatePicker", reqStr("name"), bindStr("value"), optStr("min"), optStr("max"), optStr("label"))
	add("DateRangePicker", reqStr("name"), bindStr("start"), bindStr("end"), optStr("label"))
	add("Rating", reqStr("name"), optNum("max"), bindNum("value"), optStr("label"))
	add("ColorPicker", reqStr("name"), bindStr("value"), optStr("label"))
	add("Combobox", reqStr("name"), reqArr("items", nil), bindStr("value"), optStr("placeholder"), optStr("label"))
	add("SegmentedControl", reqArr("items", nil), bindStr("value"), optStr("name"))
	add("RadioGroup", reqStr("name"), reqArr("items", nil), bindStr("value"), optBool("allowDeselect"), optStr("label"))
	add("Choice", reqStr("name"), reqArr("items", nil), bindStr("value"), optBool("allowDeselect"), optBool("note"), optStr("label"))
	add("Chips", reqStr("name"), reqArr("items", nil), bindAny("value"), optBool("multi"), optStr("label"))
	add("OptionCards", reqStr("name"), reqArr("items", nil), bindAny("value"), optBool("multi"), optStr("label"))
	add("CheckBoxGroup", reqStr("name"), reqArr("items", nil), bindAny("value"), optStr("label"))
	add("SwitchGroup", reqStr("name"), reqArr("items", nil), bindAny("value"), optStr("label"))
	add("Pressable", reqArr("children", anyChild), actionSlot("action"), optBool("selected"), optStr("label"))
	add("Icon", reqStr("name"), optNum("size"), optStr("tone"))
	add("IconButton", reqStr("icon"), reqStr("label"), actionSlot("action"), optStr("variant"))

	addAction := func(name, desc string, params ...PropSpec) {
		lib.Actions[name] = &ActionSpec{Name: name, Description: desc, Params: params}
	}
	addAction("OpenFile", "Open a workspace or bot file in NeoWarp preview", reqStr("path"), optNum("line"))
	addAction("OpenDiff", "Open NeoWarp Git Review diff panel", optStr("path"))
	addAction("ReplyItem", "Reply to a NeoWarp Bot work item", reqStr("itemId"), reqStr("answer"))
	return lib
}

var (
	emailRuleRegex = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	parseFloatRe   = regexp.MustCompile(`^[+-]?(?:(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?)`)
)

func ruleBool(rules map[string]any, key string) bool {
	b, _ := rules[key].(bool)
	return b
}

// ValidateField validates value against OpenUI Lang 1.0 form validation rules
// (required, email, url, numeric, minLength, maxLength, min, max, pattern).
func ValidateField(rules map[string]any, value any) (bool, string) {
	if len(rules) == 0 {
		return true, ""
	}
	empty := isEmptyValidationValue(value)
	if ruleBool(rules, "required") && empty {
		return false, "This field is required"
	}
	if empty {
		return true, ""
	}
	strVal := toStringJS(value)
	if ruleBool(rules, "email") && !emailRuleRegex.MatchString(strVal) {
		return false, "Enter a valid email address"
	}
	if ruleBool(rules, "url") {
		u, err := url.Parse(strVal)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return false, "Enter a valid URL"
		}
	}
	if ruleBool(rules, "numeric") {
		if _, ok := jsParseFloat(value); !ok {
			return false, "Enter a numeric value"
		}
	}
	runeLen := float64(utf8.RuneCountInString(strVal))
	if minLen, ok := ruleNumber(rules["minLength"]); ok && runeLen < minLen {
		return false, fmt.Sprintf("Must be at least %.0f characters", minLen)
	}
	if maxLen, ok := ruleNumber(rules["maxLength"]); ok && runeLen > maxLen {
		return false, fmt.Sprintf("Must be at most %.0f characters", maxLen)
	}
	if minVal, ok := ruleNumber(rules["min"]); ok {
		if n, ok := jsParseFloat(value); !ok || n < minVal {
			return false, fmt.Sprintf("Must be at least %v", minVal)
		}
	}
	if maxVal, ok := ruleNumber(rules["max"]); ok {
		if n, ok := jsParseFloat(value); !ok || n > maxVal {
			return false, fmt.Sprintf("Must be at most %v", maxVal)
		}
	}
	if pat, ok := rules["pattern"].(string); ok && pat != "" {
		if re, err := regexp.Compile(pat); err == nil && !re.MatchString(strVal) {
			return false, "Value does not match required pattern"
		}
	}
	return true, ""
}

func isEmptyValidationValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

func ruleNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func jsParseFloat(v any) (float64, bool) {
	if n, ok := ruleNumber(v); ok {
		return n, true
	}
	str, ok := v.(string)
	if !ok {
		return 0, false
	}
	trimmed := strings.TrimSpace(str)
	if trimmed == "" {
		return 0, false
	}
	m := parseFloatRe.FindString(trimmed)
	if m == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(m, 64)
	return f, err == nil && !math.IsNaN(f)
}
