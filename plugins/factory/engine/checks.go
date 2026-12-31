package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// L1 deterministic verification and FinalOutput schema defaults.
const (
	MaxStderrRingBytes  = 8 * 1024
	DefaultCheckTimeout = 5 * time.Minute
	EnvAgentVerdict     = "FACTORY_AGENT_VERDICT"
)

// Sentinel errors for L1 checks and FinalOutput validation.
var (
	ErrFinalOutputMissing = errors.New("engine: final_output missing from stage response")
	ErrFinalOutputInvalid = errors.New("engine: final_output failed json schema validation")
)

// CheckCommand defines one deterministic shell verification command in an L1 check suite.
type CheckCommand struct {
	Name string
	Run  string
}

// CheckSuiteConfig configures L1 SuccessCheck::Shell execution and hybrid verdict injection.
type CheckSuiteConfig struct {
	Mode             string
	MaxIterations    int
	Timeout          time.Duration
	TimeoutAction    string
	OnFailureCleanup string
	Commands         []CheckCommand
	AgentVerdict     string
}

// ShellExecFunc runs one shell verification command and returns exit code and bounded stderr tail.
type ShellExecFunc func(
	ctx context.Context,
	command string,
	workDir string,
	env map[string]string,
	timeout time.Duration,
) (exitCode int, stderrTail string, timedOut bool, err error)

// CheckCommandOutcome captures the execution result of one L1 shell check command.
type CheckCommandOutcome struct {
	Name       string `json:"name"`
	Command    string `json:"command"`
	ExitCode   int    `json:"exit_code"`
	Passed     bool   `json:"passed"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	StderrTail string `json:"stderr_tail,omitempty"`
	Error      string `json:"error,omitempty"`
}

// CheckSuiteResult summarizes an L1 shell verification pass and any failure feedback tail.
type CheckSuiteResult struct {
	Passed        bool                  `json:"passed"`
	TimedOut      bool                  `json:"timed_out,omitempty"`
	TimeoutAction string                `json:"timeout_action,omitempty"`
	Outcomes      []CheckCommandOutcome `json:"outcomes,omitempty"`
	FeedbackText  string                `json:"feedback_text,omitempty"`
	CleanupError  string                `json:"cleanup_error,omitempty"`
}

// TruncateTailBytes returns the last maxBytes of data without exceeding the ring bound.
func TruncateTailBytes(data []byte, maxBytes int) []byte {
	if maxBytes <= 0 || len(data) <= maxBytes {
		return data
	}
	return data[len(data)-maxBytes:]
}

// RunL1Checks executes deterministic or hybrid L1 shell checks with 8 KiB stderr capping.
func RunL1Checks(
	ctx context.Context,
	cfg CheckSuiteConfig,
	workDir string,
	baseEnv map[string]string,
	execFn ShellExecFunc,
) (CheckSuiteResult, error) {
	if len(cfg.Commands) == 0 {
		return CheckSuiteResult{Passed: true}, nil
	}
	if execFn == nil {
		return CheckSuiteResult{}, errors.New("engine: shell executor is required for L1 checks")
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultCheckTimeout
	}
	timeoutAction := strings.ToLower(strings.TrimSpace(cfg.TimeoutAction))
	if timeoutAction == "" {
		timeoutAction = "iterate"
	}

	env := cloneStringMap(baseEnv)
	if strings.EqualFold(strings.TrimSpace(cfg.Mode), "hybrid") {
		env[EnvAgentVerdict] = strings.TrimSpace(cfg.AgentVerdict)
	}

	res := CheckSuiteResult{
		Passed:        true,
		TimeoutAction: timeoutAction,
		Outcomes:      make([]CheckCommandOutcome, 0, len(cfg.Commands)),
	}

	for _, cmd := range cfg.Commands {
		if strings.TrimSpace(cmd.Run) == "" {
			continue
		}
		exitCode, stderrTail, timedOut, execErr := execFn(ctx, cmd.Run, workDir, env, timeout)
		capped := string(TruncateTailBytes([]byte(stderrTail), MaxStderrRingBytes))
		outcome := CheckCommandOutcome{
			Name:       cmd.Name,
			Command:    cmd.Run,
			ExitCode:   exitCode,
			Passed:     execErr == nil && !timedOut && exitCode == 0,
			TimedOut:   timedOut,
			StderrTail: capped,
		}
		if execErr != nil {
			outcome.Error = execErr.Error()
		}
		res.Outcomes = append(res.Outcomes, outcome)
		if !outcome.Passed {
			res.Passed = false
			res.TimedOut = timedOut
			res.FeedbackText = BuildCheckFailureFeedback(outcome)
			if cleanupCmd := strings.TrimSpace(cfg.OnFailureCleanup); cleanupCmd != "" {
				cleanupTimeout := timeout
				if cleanupTimeout > 30*time.Second {
					cleanupTimeout = 30 * time.Second
				}
				cCode, cTail, cTimedOut, cErr := execFn(ctx, cleanupCmd, workDir, env, cleanupTimeout)
				if cErr != nil {
					res.CleanupError = cErr.Error()
				} else if cTimedOut || cCode != 0 {
					res.CleanupError = fmt.Sprintf(
						"cleanup exit=%d timed_out=%v stderr=%s",
						cCode, cTimedOut, string(TruncateTailBytes([]byte(cTail), 1024)),
					)
				}
			}
			return res, nil
		}
	}
	return res, nil
}

// BuildCheckFailureFeedback formats a concise failure prompt with the bounded 8 KiB stderr tail.
func BuildCheckFailureFeedback(o CheckCommandOutcome) string {
	label := strings.TrimSpace(o.Name)
	if label == "" {
		label = o.Command
	}
	var b strings.Builder
	if o.TimedOut {
		fmt.Fprintf(&b, "L1 check %q timed out.\n", label)
	} else {
		fmt.Fprintf(&b, "L1 check %q failed with exit code %d.\n", label, o.ExitCode)
	}
	if o.Error != "" {
		fmt.Fprintf(&b, "Error: %s\n", o.Error)
	}
	if o.StderrTail != "" {
		b.WriteString("Stderr tail (capped to 8 KiB):\n")
		b.WriteString(o.StderrTail)
		if !strings.HasSuffix(o.StderrTail, "\n") {
			b.WriteByte('\n')
		}
	}
	b.WriteString("Fix the failure in this workspace so all L1 checks pass, then return the final output.")
	return b.String()
}

// ValidateFinalOutput validates raw JSON bytes against a JSON Schema 2020-12 subset.
func ValidateFinalOutput(schema map[string]any, raw []byte) (string, []string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", []string{"missing structured final output"}, ErrFinalOutputMissing
	}
	var val any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&val); err != nil {
		return "", []string{"invalid json: " + err.Error()}, fmt.Errorf("%w: %v", ErrFinalOutputInvalid, err)
	}
	if len(schema) > 0 {
		errs := ValidateJSONSchema(schema, val)
		if len(errs) > 0 {
			return "", errs, fmt.Errorf("%w: %s", ErrFinalOutputInvalid, strings.Join(errs, "; "))
		}
	}
	canonical, err := json.Marshal(val)
	if err != nil {
		return "", []string{err.Error()}, fmt.Errorf("%w: %v", ErrFinalOutputInvalid, err)
	}
	return string(canonical), nil, nil
}

// BuildFinalOutputRepairPrompt builds a continuation self-repair instruction when output is missing or invalid.
func BuildFinalOutputRepairPrompt(schema map[string]any, violations []string, missing bool) string {
	schemaBytes, _ := json.MarshalIndent(schema, "", "  ")
	var b strings.Builder
	if missing {
		b.WriteString("You MUST return a valid structured final output JSON matching the required schema.\n")
	} else {
		b.WriteString("Your final output failed JSON Schema validation:\n")
		for _, v := range violations {
			b.WriteString("- ")
			b.WriteString(v)
			b.WriteByte('\n')
		}
	}
	if len(schema) > 0 {
		b.WriteString("Expected JSON Schema:\n")
		b.Write(schemaBytes)
		b.WriteByte('\n')
	}
	b.WriteString("Respond with valid JSON conforming strictly to the schema.")
	return b.String()
}

// ValidateJSONSchema validates value against a pure-Go JSON Schema 2020-12 subset and returns error paths.
func ValidateJSONSchema(schema map[string]any, value any) []string {
	if len(schema) == 0 {
		return nil
	}
	var errs []string
	validateSchemaNode(schema, value, "$", &errs)
	return errs
}

func validateSchemaNode(schema map[string]any, val any, path string, errs *[]string) {
	if rawType, ok := schema["type"]; ok {
		if !matchesSchemaType(rawType, val) {
			*errs = append(*errs, fmt.Sprintf("%s: expected type %v", path, rawType))
			return
		}
	}
	if enumRaw, ok := schema["enum"]; ok {
		if !matchesEnum(enumRaw, val) {
			*errs = append(*errs, fmt.Sprintf("%s: value not in enum", path))
		}
	}
	if constVal, ok := schema["const"]; ok {
		if !jsonDeepEqual(constVal, val) {
			*errs = append(*errs, fmt.Sprintf("%s: value does not match const", path))
		}
	}
	if allOf, ok := toAnySlice(schema["allOf"]); ok {
		for idx, sub := range allOf {
			if subMap, ok := asStringAnyMap(sub); ok {
				validateSchemaNode(subMap, val, fmt.Sprintf("%s/allOf/%d", path, idx), errs)
			}
		}
	}
	if anyOf, ok := toAnySlice(schema["anyOf"]); ok && len(anyOf) > 0 {
		matched := false
		for _, sub := range anyOf {
			if subMap, ok := asStringAnyMap(sub); ok {
				if len(ValidateJSONSchema(subMap, val)) == 0 {
					matched = true
					break
				}
			}
		}
		if !matched {
			*errs = append(*errs, fmt.Sprintf("%s: failed anyOf", path))
		}
	}
	if oneOf, ok := toAnySlice(schema["oneOf"]); ok && len(oneOf) > 0 {
		matches := 0
		for _, sub := range oneOf {
			if subMap, ok := asStringAnyMap(sub); ok {
				if len(ValidateJSONSchema(subMap, val)) == 0 {
					matches++
				}
			}
		}
		if matches != 1 {
			*errs = append(*errs, fmt.Sprintf("%s: expected exactly 1 oneOf match, got %d", path, matches))
		}
	}
	if notRaw, ok := schema["not"]; ok {
		if subMap, ok := asStringAnyMap(notRaw); ok {
			if len(ValidateJSONSchema(subMap, val)) == 0 {
				*errs = append(*errs, fmt.Sprintf("%s: matched disallowed 'not' schema", path))
			}
		}
	}

	switch typed := val.(type) {
	case map[string]any:
		validateObjectNode(schema, typed, path, errs)
	case []any:
		validateArrayNode(schema, typed, path, errs)
	case string:
		validateStringNode(schema, typed, path, errs)
	default:
		if num, ok := toFloat64(val); ok {
			validateNumberNode(schema, num, path, errs)
		}
	}
}

func validateObjectNode(schema map[string]any, obj map[string]any, path string, errs *[]string) {
	if reqs, ok := toStringSlice(schema["required"]); ok {
		for _, key := range reqs {
			if _, present := obj[key]; !present {
				*errs = append(*errs, fmt.Sprintf("%s: missing required property %q", path, key))
			}
		}
	}
	if minP, ok := toInt(schema["minProperties"]); ok && len(obj) < minP {
		*errs = append(*errs, fmt.Sprintf("%s: object has %d properties < minProperties %d", path, len(obj), minP))
	}
	if maxP, ok := toInt(schema["maxProperties"]); ok && len(obj) > maxP {
		*errs = append(*errs, fmt.Sprintf("%s: object has %d properties > maxProperties %d", path, len(obj), maxP))
	}
	props, _ := asStringAnyMap(schema["properties"])
	for k, v := range obj {
		childPath := path + "/" + k
		if propSchemaRaw, known := props[k]; known {
			if propSchema, ok := asStringAnyMap(propSchemaRaw); ok {
				validateSchemaNode(propSchema, v, childPath, errs)
			}
			continue
		}
		if addRaw, hasAdd := schema["additionalProperties"]; hasAdd {
			switch add := addRaw.(type) {
			case bool:
				if !add {
					*errs = append(*errs, fmt.Sprintf("%s: additional property %q not allowed", path, k))
				}
			case map[string]any:
				validateSchemaNode(add, v, childPath, errs)
			}
		}
	}
}

func validateArrayNode(schema map[string]any, arr []any, path string, errs *[]string) {
	if minI, ok := toInt(schema["minItems"]); ok && len(arr) < minI {
		*errs = append(*errs, fmt.Sprintf("%s: array length %d < minItems %d", path, len(arr), minI))
	}
	if maxI, ok := toInt(schema["maxItems"]); ok && len(arr) > maxI {
		*errs = append(*errs, fmt.Sprintf("%s: array length %d > maxItems %d", path, len(arr), maxI))
	}
	if unique, ok := schema["uniqueItems"].(bool); ok && unique {
		for i := range arr {
			for j := i + 1; j < len(arr); j++ {
				if jsonDeepEqual(arr[i], arr[j]) {
					*errs = append(*errs, fmt.Sprintf("%s: duplicate array items at %d and %d", path, i, j))
					break
				}
			}
		}
	}
	if itemSchema, ok := asStringAnyMap(schema["items"]); ok {
		for i, item := range arr {
			validateSchemaNode(itemSchema, item, fmt.Sprintf("%s/%d", path, i), errs)
		}
	}
}

func validateStringNode(schema map[string]any, s string, path string, errs *[]string) {
	n := utf8.RuneCountInString(s)
	if minL, ok := toInt(schema["minLength"]); ok && n < minL {
		*errs = append(*errs, fmt.Sprintf("%s: string length %d < minLength %d", path, n, minL))
	}
	if maxL, ok := toInt(schema["maxLength"]); ok && n > maxL {
		*errs = append(*errs, fmt.Sprintf("%s: string length %d > maxLength %d", path, n, maxL))
	}
	if pat, ok := schema["pattern"].(string); ok && pat != "" {
		re, err := regexp.Compile(pat)
		if err != nil {
			*errs = append(*errs, fmt.Sprintf("%s: invalid schema pattern %q", path, pat))
			return
		}
		if !re.MatchString(s) {
			*errs = append(*errs, fmt.Sprintf("%s: string does not match pattern %q", path, pat))
		}
	}
}

func validateNumberNode(schema map[string]any, num float64, path string, errs *[]string) {
	if minV, ok := toFloat64(schema["minimum"]); ok && num < minV {
		*errs = append(*errs, fmt.Sprintf("%s: %v < minimum %v", path, num, minV))
	}
	if maxV, ok := toFloat64(schema["maximum"]); ok && num > maxV {
		*errs = append(*errs, fmt.Sprintf("%s: %v > maximum %v", path, num, maxV))
	}
	if exMin, ok := toFloat64(schema["exclusiveMinimum"]); ok && num <= exMin {
		*errs = append(*errs, fmt.Sprintf("%s: %v <= exclusiveMinimum %v", path, num, exMin))
	}
	if exMax, ok := toFloat64(schema["exclusiveMaximum"]); ok && num >= exMax {
		*errs = append(*errs, fmt.Sprintf("%s: %v >= exclusiveMaximum %v", path, num, exMax))
	}
}

func matchesSchemaType(rawType any, val any) bool {
	switch t := rawType.(type) {
	case string:
		return matchesSingleType(t, val)
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && matchesSingleType(s, val) {
				return true
			}
		}
		return false
	case []string:
		for _, s := range t {
			if matchesSingleType(s, val) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

func matchesSingleType(want string, val any) bool {
	switch want {
	case "null":
		return val == nil
	case "boolean":
		_, ok := val.(bool)
		return ok
	case "string":
		_, ok := val.(string)
		return ok
	case "object":
		_, ok := val.(map[string]any)
		return ok
	case "array":
		_, ok := val.([]any)
		return ok
	case "number":
		_, ok := toFloat64(val)
		return ok
	case "integer":
		f, ok := toFloat64(val)
		return ok && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f
	default:
		return false
	}
}

func matchesEnum(raw any, val any) bool {
	items, ok := toAnySlice(raw)
	if !ok {
		return false
	}
	for _, item := range items {
		if jsonDeepEqual(item, val) {
			return true
		}
	}
	return false
}

func jsonDeepEqual(a, b any) bool {
	if fa, okA := toFloat64(a); okA {
		if fb, okB := toFloat64(b); okB {
			return fa == fb
		}
		return false
	}
	return reflect.DeepEqual(normalizeForCompare(a), normalizeForCompare(b))
}

func normalizeForCompare(v any) any {
	if f, ok := toFloat64(v); ok {
		return f
	}
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, mv := range t {
			out[k] = normalizeForCompare(mv)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = normalizeForCompare(item)
		}
		return out
	default:
		return v
	}
}

func asStringAnyMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func toAnySlice(v any) ([]any, bool) {
	if s, ok := v.([]any); ok {
		return s, true
	}
	return nil, false
}

func toStringSlice(v any) ([]string, bool) {
	switch t := v.(type) {
	case []string:
		return t, true
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out, true
	default:
		return nil, false
	}
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case uint64:
		return float64(n), true
	default:
		return 0, false
	}
}

func toInt(v any) (int, bool) {
	f, ok := toFloat64(v)
	if !ok || math.Trunc(f) != f {
		return 0, false
	}
	return int(f), true
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}
