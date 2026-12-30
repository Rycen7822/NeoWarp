package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	mcpArgSummaryMaxPairs   = 4
	mcpArgSummaryMaxValRune = 36
	mcpArgSummaryMaxRunes   = 110
)

var mcpArgPriorityKeys = map[string]int{
	"action":          1,
	"method":          2,
	"operation":       3,
	"op":              4,
	"mode":            5,
	"view":            6,
	"name":            7,
	"title":           8,
	"id":              9,
	"session_id":      10,
	"conversation_id": 11,
	"bot_id":          12,
	"workspace_id":    13,
	"target":          14,
	"repo":            15,
	"query":           16,
	"q":               17,
	"path":            18,
	"file_path":       19,
	"url":             20,
	"message":         21,
	"prompt":          22,
	"limit":           23,
}

func isMCPWrapperToolName(name string) bool {
	switch stripToolNamespace(name) {
	case "call_mcp_tool", "use_mcp_tool", "mcp_call", "mcp_tool":
		return true
	default:
		return false
	}
}

// IsMCPToolName reports whether name represents an MCP tool invocation.
func IsMCPToolName(name string) bool {
	if isMCPWrapperToolName(name) {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(lower, "mcp__") && len(lower) > len("mcp__") {
		return true
	}
	return strings.HasPrefix(lower, "mcp:") && len(lower) > len("mcp:")
}

func isMCPToolBlock(b ToolBlock) bool {
	if strings.EqualFold(strings.TrimSpace(b.Kind), "mcp") {
		return true
	}
	return IsMCPToolName(b.Name)
}

func cleanMCPServerName(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) <= 9 || s[len(s)-9] != '_' {
		return s
	}
	tail := s[len(s)-8:]
	for i := range len(tail) {
		c := tail[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return s
		}
	}
	return s[:len(s)-9]
}

func joinMCPDisplayName(server, tool string) string {
	srv := cleanMCPServerName(server)
	tl := strings.TrimSpace(tool)
	if srv != "" && tl != "" && !strings.EqualFold(srv, tl) {
		return srv + "/" + tl
	}
	if tl != "" {
		return tl
	}
	return srv
}

func parsePrefixedMCPToolName(name string) (string, bool) {
	trimmed := strings.TrimSpace(name)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "mcp__") {
		rest := strings.TrimSpace(trimmed[len("mcp__"):])
		if rest == "" {
			return "", true
		}
		if idx := strings.Index(rest, "__"); idx > 0 && idx+2 < len(rest) {
			return joinMCPDisplayName(rest[:idx], rest[idx+2:]), true
		}
		return rest, true
	}
	if strings.HasPrefix(lower, "mcp:") {
		rest := strings.TrimSpace(trimmed[len("mcp:"):])
		if rest == "" {
			return "", true
		}
		if idx := strings.IndexByte(rest, ':'); idx > 0 && idx+1 < len(rest) {
			return joinMCPDisplayName(rest[:idx], rest[idx+1:]), true
		}
		return rest, true
	}
	return "", false
}

func mcpBlockDisplayName(b ToolBlock) string {
	if strings.EqualFold(strings.TrimSpace(b.Kind), "mcp") {
		if parsed, ok := parsePrefixedMCPToolName(b.Name); ok {
			return parsed
		}
		if isMCPWrapperToolName(b.Name) {
			return ""
		}
		return strings.TrimSpace(b.Name)
	}
	if parsed, ok := parsePrefixedMCPToolName(b.Name); ok {
		return parsed
	}
	if isMCPWrapperToolName(b.Name) {
		return ""
	}
	return strings.TrimSpace(b.Name)
}

func mcpBlockArgSummary(b ToolBlock, mcpName string) string {
	sum := strings.TrimSpace(b.Summary)
	if sum == "" {
		return ""
	}
	if strings.EqualFold(sum, strings.TrimSpace(b.Name)) ||
		(mcpName != "" && strings.EqualFold(sum, mcpName)) ||
		isMCPWrapperToolName(sum) {
		return ""
	}
	return sum
}

func firstNonEmptyMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func firstMapValue(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v, true
		}
	}
	return nil, false
}

func decodeMaybeJSONString(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	trimmed := strings.TrimSpace(s)
	if len(trimmed) < 2 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return v
	}
	var decoded any
	if json.Unmarshal([]byte(trimmed), &decoded) == nil {
		return decoded
	}
	return v
}

// ParseMCPToolCall extracts display name, concise arg summary, and pretty JSON arguments for MCP calls.
func ParseMCPToolCall(toolName string, inMap map[string]any) (mcpName, argSummary, argsJSON string, ok bool) {
	if isMCPWrapperToolName(toolName) {
		var srv, tl string
		var argsVal any
		if inMap != nil {
			srv = firstNonEmptyMapString(inMap, "ServerName", "server_name", "serverName", "server", "Server")
			tl = firstNonEmptyMapString(inMap, "ToolName", "tool_name", "toolName", "tool", "Tool")
			if v, found := firstMapValue(inMap, "Arguments", "arguments", "args", "Args", "input", "Input", "params", "Params"); found {
				argsVal = decodeMaybeJSONString(v)
			} else {
				rest := make(map[string]any, len(inMap))
				for k, v := range inMap {
					switch strings.ToLower(k) {
					case "servername", "server_name", "server", "toolname", "tool_name", "tool":
						continue
					default:
						rest[k] = v
					}
				}
				if len(rest) > 0 {
					argsVal = rest
				}
			}
		}
		return joinMCPDisplayName(srv, tl), FormatMCPArgSummary(argsVal), FormatPrettyJSONValue(argsVal), true
	}
	if parsed, matched := parsePrefixedMCPToolName(toolName); matched {
		var argsVal any
		if len(inMap) > 0 {
			argsVal = inMap
		}
		return parsed, FormatMCPArgSummary(argsVal), FormatPrettyJSONValue(argsVal), true
	}
	return "", "", "", false
}

// FormatPrettyJSONValue pretty-prints a non-empty JSON value, returning "" for empty objects/arrays.
func FormatPrettyJSONValue(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 0 {
			return ""
		}
	case []any:
		if len(x) == 0 {
			return ""
		}
	case string:
		trimmed := strings.TrimSpace(x)
		if trimmed == "" {
			return ""
		}
		if pretty := FormatPrettyJSONString(trimmed); pretty != "" {
			return pretty
		}
		return trimmed
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ""
	}
	out := strings.TrimSpace(string(b))
	if out == "{}" || out == "[]" || out == "null" {
		return ""
	}
	return out
}

// FormatPrettyJSONString pretty-prints raw if it is a single-line JSON object or array.
func FormatPrettyJSONString(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 2 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return ""
	}
	var buf bytes.Buffer
	if json.Indent(&buf, []byte(trimmed), "", "  ") != nil {
		return ""
	}
	return buf.String()
}

type mcpArgPair struct {
	key string
	val any
}

func flattenMCPArgPairs(m map[string]any) []mcpArgPair {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return compareMCPArgKeys(keys[i], keys[j])
	})
	pairs := make([]mcpArgPair, 0, len(keys))
	for _, k := range keys {
		v := m[k]
		if v == nil {
			continue
		}
		if sub, isMap := v.(map[string]any); isMap && (strings.EqualFold(k, "params") || strings.EqualFold(k, "arguments")) {
			subKeys := make([]string, 0, len(sub))
			for sk := range sub {
				subKeys = append(subKeys, sk)
			}
			sort.Slice(subKeys, func(i, j int) bool {
				return compareMCPArgKeys(subKeys[i], subKeys[j])
			})
			for _, sk := range subKeys {
				if sub[sk] != nil {
					pairs = append(pairs, mcpArgPair{key: sk, val: sub[sk]})
				}
			}
			continue
		}
		pairs = append(pairs, mcpArgPair{key: k, val: v})
	}
	return pairs
}

func compareMCPArgKeys(a, b string) bool {
	pa := mcpArgPriorityKeys[strings.ToLower(a)]
	pb := mcpArgPriorityKeys[strings.ToLower(b)]
	if pa > 0 && pb > 0 && pa != pb {
		return pa < pb
	}
	if pa > 0 != (pb > 0) {
		return pa > 0
	}
	return strings.ToLower(a) < strings.ToLower(b)
}

func formatCompactMCPArgVal(v any) string {
	switch x := v.(type) {
	case string:
		s := strings.Join(strings.Fields(x), " ")
		if s == "" {
			return ""
		}
		return clipRunesEllipsis(s, mcpArgSummaryMaxValRune)
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case []any:
		if len(x) == 0 {
			return ""
		}
		return fmt.Sprintf("[%d]", len(x))
	case map[string]any:
		if len(x) == 0 {
			return ""
		}
		return fmt.Sprintf("{%d}", len(x))
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return clipRunesEllipsis(string(b), mcpArgSummaryMaxValRune)
	}
}

func clipRunesEllipsis(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes-1 {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

// FormatMCPArgSummary builds a concise single-line summary of MCP arguments.
func FormatMCPArgSummary(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case map[string]any:
		pairs := flattenMCPArgPairs(x)
		if len(pairs) == 0 {
			return ""
		}
		parts := make([]string, 0, min(len(pairs), mcpArgSummaryMaxPairs))
		truncated := false
		for _, p := range pairs {
			fv := formatCompactMCPArgVal(p.val)
			if fv == "" {
				continue
			}
			if len(parts) >= mcpArgSummaryMaxPairs {
				truncated = true
				break
			}
			parts = append(parts, p.key+"="+fv)
		}
		if len(parts) == 0 {
			return ""
		}
		joined := strings.Join(parts, ", ")
		if truncated {
			joined += ", …"
		}
		return clipRunesEllipsis(joined, mcpArgSummaryMaxRunes)
	case string:
		s := strings.Join(strings.Fields(x), " ")
		if s == "" {
			return ""
		}
		return clipRunesEllipsis(s, mcpArgSummaryMaxRunes)
	case []any:
		if len(x) == 0 {
			return ""
		}
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return clipRunesEllipsis(string(b), mcpArgSummaryMaxRunes)
	default:
		return formatCompactMCPArgVal(v)
	}
}
