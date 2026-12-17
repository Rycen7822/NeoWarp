package openui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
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

// LookupComponent returns the ComponentSpec for name if allowlisted.
func (l *LibrarySpec) LookupComponent(name string) (*ComponentSpec, bool) {
	if l == nil || l.Components == nil {
		return nil, false
	}
	spec, ok := l.Components[name]
	return spec, ok
}

// LookupFunction returns the FunctionSpec for name if registered.
func (l *LibrarySpec) LookupFunction(name string) (*FunctionSpec, bool) {
	if l == nil || l.Functions == nil {
		return nil, false
	}
	spec, ok := l.Functions[name]
	return spec, ok
}

// LookupAction returns the ActionSpec for name if registered.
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
	sortStringsASCII(out)
	return out
}

func sortStringsASCII(ss []string) {
	for i := 1; i < len(ss); i++ {
		for j := i; j > 0 && ss[j] < ss[j-1]; j-- {
			ss[j], ss[j-1] = ss[j-1], ss[j]
		}
	}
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
	reqSet := make(map[string]bool, len(obj.Required))
	for _, r := range obj.Required {
		reqSet[r] = true
	}
	bindableProps := parseBindableProps(signature)
	cs := &ComponentSpec{
		Name:        name,
		Description: obj.Description,
	}
	if len(obj.Properties) > 0 {
		props, err := parseOrderedObject(obj.Properties)
		if err != nil {
			return nil, err
		}
		for _, pkv := range props {
			ps := parsePropSchema(pkv.Key, pkv.Raw, reqSet[pkv.Key], compNames)
			if bindableProps[pkv.Key] {
				ps.Bindable = true
			}
			cs.Props = append(cs.Props, ps)
		}
	}
	return cs, nil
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
	reqSet := make(map[string]bool, len(obj.Params.Required))
	for _, r := range obj.Params.Required {
		reqSet[r] = true
	}
	fs := &FunctionSpec{
		Name:        name,
		Description: obj.Description,
		ReturnType:  obj.Returns.Type,
	}
	if len(obj.Params.Properties) > 0 {
		props, err := parseOrderedObject(obj.Params.Properties)
		if err != nil {
			return nil, err
		}
		for _, pkv := range props {
			fs.Params = append(fs.Params, parsePropSchema(pkv.Key, pkv.Raw, reqSet[pkv.Key], compNames))
		}
	}
	return fs, nil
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
	reqSet := make(map[string]bool, len(obj.Params.Required))
	for _, r := range obj.Params.Required {
		reqSet[r] = true
	}
	as := &ActionSpec{
		Name:        name,
		Description: obj.Description,
	}
	if len(obj.Params.Properties) > 0 {
		props, err := parseOrderedObject(obj.Params.Properties)
		if err != nil {
			return nil, err
		}
		for _, pkv := range props {
			as.Params = append(as.Params, parsePropSchema(pkv.Key, pkv.Raw, reqSet[pkv.Key], compNames))
		}
	}
	return as, nil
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

	add("Stack",
		PropSpec{Name: "children", Type: "array", Required: true, Items: anyChild},
		PropSpec{Name: "direction", Type: "string", Enum: []string{"row", "column"}},
		PropSpec{Name: "gap", Type: "number"},
	)
	add("Row",
		PropSpec{Name: "children", Type: "array", Required: true, Items: anyChild},
		PropSpec{Name: "gap", Type: "number"},
	)
	add("Column",
		PropSpec{Name: "children", Type: "array", Required: true, Items: anyChild},
		PropSpec{Name: "gap", Type: "number"},
	)
	add("Grid",
		PropSpec{Name: "children", Type: "array", Required: true, Items: anyChild},
		PropSpec{Name: "columns", Type: "number"},
		PropSpec{Name: "gap", Type: "number"},
	)
	add("Card",
		PropSpec{Name: "title", Type: "string", Required: true},
		PropSpec{Name: "children", Type: "array", Items: anyChild},
		PropSpec{Name: "subtitle", Type: "string"},
	)
	add("Header",
		PropSpec{Name: "title", Type: "string", Required: true},
		PropSpec{Name: "subtitle", Type: "string"},
	)
	add("Tabs",
		PropSpec{Name: "items", Type: "array", Required: true, Items: anyChild},
		PropSpec{Name: "value", Type: "string", Bindable: true},
	)
	add("TabItem",
		PropSpec{Name: "value", Type: "string", Required: true},
		PropSpec{Name: "label", Type: "string", Required: true},
		PropSpec{Name: "children", Type: "array", Items: anyChild},
	)
	add("Divider",
		PropSpec{Name: "label", Type: "string"},
	)
	add("Collapsible",
		PropSpec{Name: "title", Type: "string", Required: true},
		PropSpec{Name: "children", Type: "array", Items: anyChild},
		PropSpec{Name: "open", Type: "boolean", Bindable: true},
	)
	add("Text",
		PropSpec{Name: "text", Type: "string", Required: true},
		PropSpec{Name: "variant", Type: "string", Enum: []string{"body", "heading", "muted", "code"}},
	)
	add("TextContent",
		PropSpec{Name: "text", Type: "string", Required: true},
	)
	add("Heading",
		PropSpec{Name: "text", Type: "string", Required: true},
		PropSpec{Name: "level", Type: "number"},
	)
	add("Markdown",
		PropSpec{Name: "content", Type: "string", Required: true},
	)
	add("Badge",
		PropSpec{Name: "text", Type: "string", Required: true},
		PropSpec{Name: "tone", Type: "string", Enum: []string{"neutral", "muted", "accent", "success", "warning", "error", "gray", "green", "red"}},
	)
	add("Tag",
		PropSpec{Name: "text", Type: "string", Required: true},
		PropSpec{Name: "color", Type: "string", Enum: []string{"gray", "green", "red", "accent", "warning"}},
	)
	add("Alert",
		PropSpec{Name: "title", Type: "string", Required: true},
		PropSpec{Name: "message", Type: "string"},
		PropSpec{Name: "tone", Type: "string", Enum: []string{"info", "success", "warning", "error"}},
	)
	add("Stat",
		PropSpec{Name: "label", Type: "string", Required: true},
		PropSpec{Name: "value", Type: "any", Required: true},
		PropSpec{Name: "delta", Type: "string"},
	)
	add("KPI",
		PropSpec{Name: "label", Type: "string", Required: true},
		PropSpec{Name: "value", Type: "any", Required: true},
		PropSpec{Name: "delta", Type: "string"},
	)
	add("Metric",
		PropSpec{Name: "label", Type: "string", Required: true},
		PropSpec{Name: "value", Type: "number", Required: true},
	)
	add("Table",
		PropSpec{Name: "columns", Type: "array", Required: true, Items: &PropSpec{Type: "any", ComponentSlot: true, AllowedComponents: []string{"Col"}}},
	)
	add("Col",
		PropSpec{Name: "label", Type: "string", Required: true},
		PropSpec{Name: "data", Type: "array"},
	)
	add("List",
		PropSpec{Name: "items", Type: "array", Required: true},
	)
	add("Code",
		PropSpec{Name: "code", Type: "string", Required: true},
		PropSpec{Name: "language", Type: "string"},
	)
	add("Diff",
		PropSpec{Name: "path", Type: "string", Required: true},
		PropSpec{Name: "patch", Type: "string", Required: true},
	)
	add("Chart",
		PropSpec{Name: "title", Type: "string", Required: true},
		PropSpec{Name: "type", Type: "string", Enum: []string{"bar", "line", "scatter"}},
		PropSpec{Name: "labels", Type: "array"},
		PropSpec{Name: "series", Type: "array"},
	)
	add("BarChart",
		PropSpec{Name: "labels", Type: "array", Required: true},
		PropSpec{Name: "series", Type: "array", Required: true},
		PropSpec{Name: "title", Type: "string"},
	)
	add("LineChart",
		PropSpec{Name: "labels", Type: "array", Required: true},
		PropSpec{Name: "series", Type: "array", Required: true},
		PropSpec{Name: "title", Type: "string"},
	)
	add("Series",
		PropSpec{Name: "name", Type: "string", Required: true},
		PropSpec{Name: "values", Type: "array", Required: true},
	)
	add("Button",
		PropSpec{Name: "label", Type: "string", Required: true},
		PropSpec{Name: "action", Type: "any", IsActionSlot: true},
		PropSpec{Name: "variant", Type: "string", Enum: []string{"primary", "secondary", "danger"}},
		PropSpec{Name: "share", Type: "any", IsActionSlot: true},
	)
	add("Buttons",
		PropSpec{Name: "children", Type: "array", Required: true, Items: anyChild},
	)
	add("Form",
		PropSpec{Name: "name", Type: "string", Required: true},
		PropSpec{Name: "children", Type: "array", Required: true, Items: anyChild},
	)
	add("FormControl",
		PropSpec{Name: "label", Type: "string", Required: true},
		PropSpec{Name: "child", Type: "any", Required: true, ComponentSlot: true},
	)
	add("Input",
		PropSpec{Name: "name", Type: "string", Required: true},
		PropSpec{Name: "placeholder", Type: "string"},
		PropSpec{Name: "value", Type: "string", Bindable: true},
		PropSpec{Name: "rules", Type: "object"},
	)
	add("TextArea",
		PropSpec{Name: "name", Type: "string", Required: true},
		PropSpec{Name: "placeholder", Type: "string"},
		PropSpec{Name: "value", Type: "string", Bindable: true},
		PropSpec{Name: "rules", Type: "object"},
	)
	add("Select",
		PropSpec{Name: "name", Type: "string", Required: true},
		PropSpec{
			Name:     "items",
			Type:     "array",
			Required: true,
			Items:    &PropSpec{Type: "any", ComponentSlot: true, AllowedComponents: []string{"SelectItem"}},
		},
		PropSpec{Name: "value", Type: "string", Bindable: true},
	)
	add("SelectItem",
		PropSpec{Name: "value", Type: "string", Required: true},
		PropSpec{Name: "label", Type: "string", Required: true},
	)
	add("Checkbox",
		PropSpec{Name: "name", Type: "string", Required: true},
		PropSpec{Name: "label", Type: "string"},
		PropSpec{Name: "checked", Type: "boolean", Bindable: true},
	)
	add("Toggle",
		PropSpec{Name: "name", Type: "string", Required: true},
		PropSpec{Name: "label", Type: "string"},
		PropSpec{Name: "checked", Type: "boolean", Bindable: true},
	)
	return lib
}

var (
	emailRuleRegex = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	parseFloatRe   = regexp.MustCompile(`^[+-]?(?:(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?)`)
)

// ValidateField validates value against OpenUI Lang 1.0 form validation rules
// (required, email, url, numeric, minLength, maxLength, min, max, pattern).
func ValidateField(rules map[string]any, value any) (bool, string) {
	if len(rules) == 0 {
		return true, ""
	}
	empty := isEmptyValidationValue(value)
	if req, ok := rules["required"].(bool); ok && req {
		if empty {
			return false, "This field is required"
		}
	}
	if empty {
		return true, ""
	}
	strVal := toStringJS(value)
	if em, ok := rules["email"].(bool); ok && em {
		if !emailRuleRegex.MatchString(strVal) {
			return false, "Enter a valid email address"
		}
	}
	if uFlag, ok := rules["url"].(bool); ok && uFlag {
		u, err := url.Parse(strVal)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return false, "Enter a valid URL"
		}
	}
	if numFlag, ok := rules["numeric"].(bool); ok && numFlag {
		if _, ok := jsParseFloat(value); !ok {
			return false, "Enter a numeric value"
		}
	}
	if minLen, ok := ruleNumber(rules["minLength"]); ok {
		if float64(len([]rune(strVal))) < minLen {
			return false, fmt.Sprintf("Must be at least %.0f characters", minLen)
		}
	}
	if maxLen, ok := ruleNumber(rules["maxLength"]); ok {
		if float64(len([]rune(strVal))) > maxLen {
			return false, fmt.Sprintf("Must be at most %.0f characters", maxLen)
		}
	}
	if minVal, ok := ruleNumber(rules["min"]); ok {
		n, ok := jsParseFloat(value)
		if !ok || n < minVal {
			return false, fmt.Sprintf("Must be at least %v", minVal)
		}
	}
	if maxVal, ok := ruleNumber(rules["max"]); ok {
		n, ok := jsParseFloat(value)
		if !ok || n > maxVal {
			return false, fmt.Sprintf("Must be at most %v", maxVal)
		}
	}
	if pat, ok := rules["pattern"].(string); ok && pat != "" {
		re, err := regexp.Compile(pat)
		if err == nil && !re.MatchString(strVal) {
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
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		trimmed := strings.TrimSpace(x)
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
	return 0, false
}
