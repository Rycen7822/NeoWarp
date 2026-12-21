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
	optNum := func(name string) PropSpec { return PropSpec{Name: name, Type: "number"} }
	optGap := func(name string) PropSpec { return PropSpec{Name: name, Type: "gap"} }
	enumProp := func(name string, vals ...string) PropSpec { return PropSpec{Name: name, Type: "string", Enum: vals} }
	reqArr := func(name string, items *PropSpec) PropSpec {
		return PropSpec{Name: name, Type: "array", Required: true, Items: items}
	}
	optArr := func(name string, items *PropSpec) PropSpec { return PropSpec{Name: name, Type: "array", Items: items} }
	bindStr := func(name string) PropSpec { return PropSpec{Name: name, Type: "string", Bindable: true} }
	bindBool := func(name string) PropSpec { return PropSpec{Name: name, Type: "boolean", Bindable: true} }
	actionSlot := func(name string) PropSpec { return PropSpec{Name: name, Type: "any", IsActionSlot: true} }
	compArr := func(name string, allowed ...string) PropSpec {
		return reqArr(name, &PropSpec{Type: "any", ComponentSlot: true, AllowedComponents: allowed})
	}
	statProps := []PropSpec{reqStr("label"), {Name: "value", Type: "any", Required: true}, optStr("delta")}
	inputProps := []PropSpec{reqStr("name"), optStr("placeholder"), bindStr("value"), {Name: "rules", Type: "object"}}
	boolCtrlProps := []PropSpec{reqStr("name"), optStr("label"), bindBool("checked")}

	add("Stack", reqArr("children", anyChild), enumProp("direction", "row", "column"), optGap("gap"))
	add("Row", reqArr("children", anyChild), optGap("gap"))
	add("Column", reqArr("children", anyChild), optGap("gap"))
	add("Grid", reqArr("children", anyChild), optNum("columns"), optGap("gap"))
	add("Card", reqStr("title"), optArr("children", anyChild), optStr("subtitle"))
	add("Header", reqStr("title"), optStr("subtitle"))
	add("Tabs", reqArr("items", anyChild), bindStr("value"))
	add("TabItem", reqStr("value"), reqStr("label"), optArr("children", anyChild))
	add("Divider", optStr("label"))
	add("Collapsible", reqStr("title"), optArr("children", anyChild), bindBool("open"))
	add("Text", reqStr("text"), enumProp("variant", "body", "heading", "muted", "code"))
	add("TextContent", reqStr("text"))
	add("Heading", reqStr("text"), optNum("level"))
	add("Markdown", reqStr("content"))
	add("Badge", reqStr("text"), enumProp("tone", "neutral", "muted", "accent", "info", "success", "warning", "error", "gray", "green", "red"))
	add("Tag", reqStr("text"), enumProp("color", "gray", "green", "red", "accent", "warning"))
	add("Alert", reqStr("title"), optStr("message"), enumProp("tone", "info", "success", "warning", "error"))
	add("Stat", statProps...)
	add("KPI", statProps...)
	add("Metric", reqStr("label"), PropSpec{Name: "value", Type: "number", Required: true})
	add("Table", compArr("columns", "Col"))
	add("Col", reqStr("label"), optArr("data", nil))
	add("List", reqArr("items", nil))
	add("Code", reqStr("code"), optStr("language"))
	add("Diff", reqStr("path"), reqStr("patch"))
	add("Chart", reqStr("title"), enumProp("type", "bar", "line", "scatter"), optArr("labels", nil), optArr("series", nil))
	add("BarChart", reqArr("labels", nil), reqArr("series", nil), optStr("title"))
	add("LineChart", reqArr("labels", nil), reqArr("series", nil), optStr("title"))
	add("Series", reqStr("name"), reqArr("values", nil))
	add("Button", reqStr("label"), actionSlot("action"), enumProp("variant", "primary", "secondary", "danger"), actionSlot("share"))
	add("Buttons", reqArr("children", anyChild))
	add("Form", reqStr("name"), reqArr("children", anyChild))
	add("FormControl", reqStr("label"), PropSpec{Name: "child", Type: "any", Required: true, ComponentSlot: true})
	add("Input", inputProps...)
	add("TextArea", inputProps...)
	add("Select", reqStr("name"), compArr("items", "SelectItem"), bindStr("value"))
	add("SelectItem", reqStr("value"), reqStr("label"))
	add("Checkbox", boolCtrlProps...)
	add("Toggle", boolCtrlProps...)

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
