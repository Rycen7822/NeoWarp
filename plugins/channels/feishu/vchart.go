package main

import (
	"fmt"
	"math"
	"strings"
)

var forbiddenVChartKeys = map[string]struct{}{
	"texture":        {},
	"texturecolor":   {},
	"texturesize":    {},
	"texturepadding": {},
}

// BuildVChartElement compiles a ChartBlock into a mobile-safe Feishu Card JSON 2.0 chart component.
func BuildVChartElement(block ChartBlock, elementID string, maxPoints int) map[string]any {
	if maxPoints <= 0 {
		maxPoints = DefaultMaxChartPoints
	}
	if block.MaxPoints > 0 && block.MaxPoints < maxPoints {
		maxPoints = block.MaxPoints
	}

	spec := compileVChartSpec(block, maxPoints)
	if len(block.CustomSpec) > 0 {
		for k, v := range block.CustomSpec {
			if k == "type" && isBlockedVChartType(v) {
				continue
			}
			spec[k] = v
		}
	}
	spec = SanitizeVChartSpec(spec)

	elem := map[string]any{
		"tag":                "chart",
		"element_id":         elementID,
		"aspect_ratio":       "16:9",
		"color_theme":        "brand",
		"preview":            true,
		"height":             "auto",
		"chart_spec":         spec,
		"show_in_fullscreen": true,
	}
	return elem
}

// SanitizeVChartSpec recursively strips attributes known to break Feishu mobile VChart rendering.
func SanitizeVChartSpec(spec map[string]any) map[string]any {
	if spec == nil {
		return map[string]any{}
	}
	cleaned, _ := sanitizeVChartValue("", spec).(map[string]any)
	if cleaned == nil {
		return map[string]any{}
	}
	if isBlockedVChartType(cleaned["type"]) {
		cleaned["type"] = "bar"
	}
	return cleaned
}

func compileVChartSpec(block ChartBlock, maxPoints int) map[string]any {
	chartType := normalizeVChartType(block.ChartType)
	values := buildSeriesValues(block.Series, maxPoints)

	spec := map[string]any{
		"data": map[string]any{
			"id":     "series_data",
			"values": values,
		},
	}
	if strings.TrimSpace(block.Title) != "" {
		spec["title"] = map[string]any{
			"visible": true,
			"text":    strings.TrimSpace(block.Title),
		}
	}

	switch chartType {
	case "line", "area", "bar", "scatter":
		spec["type"] = chartType
		spec["xField"] = "x"
		spec["yField"] = "y"
		spec["seriesField"] = "series"
		spec["legends"] = map[string]any{"visible": len(block.Series) > 1, "orient": "bottom"}
		spec["axes"] = buildCartesianAxes(block.XLabel, block.YLabel, false)
	case "hbar":
		spec["type"] = "bar"
		spec["direction"] = "horizontal"
		spec["xField"] = "y"
		spec["yField"] = "x"
		spec["seriesField"] = "series"
		spec["legends"] = map[string]any{"visible": len(block.Series) > 1, "orient": "bottom"}
		spec["axes"] = buildCartesianAxes(block.YLabel, block.XLabel, true)
	case "pie":
		spec["type"] = "pie"
		spec["categoryField"] = "x"
		spec["valueField"] = "y"
		spec["outerRadius"] = 0.8
		spec["innerRadius"] = 0.45
		spec["legends"] = map[string]any{"visible": true, "orient": "bottom"}
	case "radar":
		spec["type"] = "radar"
		spec["categoryField"] = "x"
		spec["valueField"] = "y"
		spec["seriesField"] = "series"
		spec["legends"] = map[string]any{"visible": len(block.Series) > 1, "orient": "bottom"}
	case "funnel":
		spec["type"] = "funnel"
		spec["categoryField"] = "x"
		spec["valueField"] = "y"
		spec["legends"] = map[string]any{"visible": true, "orient": "bottom"}
	case "linearProgress":
		spec["type"] = "linearProgress"
		spec["direction"] = "horizontal"
		spec["xField"] = "y"
		spec["yField"] = "x"
		spec["seriesField"] = "series"
		spec["bandWidth"] = 18
	case "circularProgress":
		spec["type"] = "circularProgress"
		spec["categoryField"] = "x"
		spec["valueField"] = "y"
		spec["seriesField"] = "series"
		spec["radius"] = 0.85
		spec["innerRadius"] = 0.65
	case "gauge":
		spec["type"] = "gauge"
		spec["categoryField"] = "x"
		spec["valueField"] = "y"
		spec["outerRadius"] = 0.85
		spec["innerRadius"] = 0.6
		spec["startAngle"] = -180
		spec["endAngle"] = 0
	default:
		spec["type"] = "line"
		spec["xField"] = "x"
		spec["yField"] = "y"
		spec["seriesField"] = "series"
		spec["legends"] = map[string]any{"visible": len(block.Series) > 1, "orient": "bottom"}
		spec["axes"] = buildCartesianAxes(block.XLabel, block.YLabel, false)
	}
	return spec
}

func normalizeVChartType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "line":
		return "line"
	case "area":
		return "area"
	case "bar", "column":
		return "bar"
	case "hbar", "horizontal_bar", "horizontalbar":
		return "hbar"
	case "pie", "donut":
		return "pie"
	case "scatter":
		return "scatter"
	case "radar":
		return "radar"
	case "funnel":
		return "funnel"
	case "gauge":
		return "gauge"
	case "linearprogress", "linear_progress":
		return "linearProgress"
	case "circularprogress", "circular_progress":
		return "circularProgress"
	default:
		return "line"
	}
}

func buildCartesianAxes(xTitle, yTitle string, horizontal bool) []map[string]any {
	xOrient := "bottom"
	yOrient := "left"
	xType := "band"
	yType := "linear"
	if horizontal {
		xType = "linear"
		yType = "band"
	}
	xAxis := map[string]any{"orient": xOrient, "type": xType}
	if strings.TrimSpace(xTitle) != "" {
		xAxis["title"] = map[string]any{"visible": true, "text": strings.TrimSpace(xTitle)}
	}
	yAxis := map[string]any{"orient": yOrient, "type": yType}
	if strings.TrimSpace(yTitle) != "" {
		yAxis["title"] = map[string]any{"visible": true, "text": strings.TrimSpace(yTitle)}
	}
	return []map[string]any{xAxis, yAxis}
}

func buildSeriesValues(seriesList []ChartSeries, maxPoints int) []map[string]any {
	values := make([]map[string]any, 0, len(seriesList)*min(maxPoints, 32))
	for sIdx, s := range seriesList {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = fmt.Sprintf("series_%d", sIdx+1)
		}
		pts := DownsampleLTTB(s.Points, maxPoints)
		for pIdx, pt := range pts {
			xVal := pt.X
			if xVal == nil {
				if pt.Label != "" {
					xVal = pt.Label
				} else {
					xVal = pIdx
				}
			}
			row := map[string]any{
				"x":      sanitizePrimitiveValue(xVal),
				"y":      sanitizeFloat(pt.Y),
				"series": name,
			}
			if pt.Alert {
				row["alert"] = true
			}
			values = append(values, row)
		}
	}
	return values
}

func sanitizeVChartValue(key string, val any) any {
	switch v := val.(type) {
	case map[string]any:
		if isConicalGradient(v) {
			return nil
		}
		if key != "" && isGridWordCloudMap(v) {
			return nil
		}
		out := make(map[string]any, len(v))
		for k, item := range v {
			lower := strings.ToLower(strings.TrimSpace(k))
			if _, forbidden := forbiddenVChartKeys[lower]; forbidden {
				continue
			}
			if lower == "wordcloudconfig" {
				continue
			}
			if lower == "layoutmode" {
				if s, ok := item.(string); ok && strings.EqualFold(strings.TrimSpace(s), "grid") {
					continue
				}
			}
			if lower == "background" && isSVGBackground(item) {
				continue
			}
			if lower == "extensionmark" {
				filtered := sanitizeExtensionMark(item)
				if filtered != nil {
					out[k] = filtered
				}
				continue
			}
			if lower == "gradient" && isConicalString(item) {
				continue
			}
			if isJSExpression(item) {
				continue
			}
			cleaned := sanitizeVChartValue(lower, item)
			if cleaned != nil {
				out[k] = cleaned
			}
		}
		return out
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			if isJSExpression(item) {
				continue
			}
			cleaned := sanitizeVChartValue(key, item)
			if cleaned != nil {
				out = append(out, cleaned)
			}
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			cleaned, ok := sanitizeVChartValue(key, item).(map[string]any)
			if ok && len(cleaned) > 0 {
				out = append(out, cleaned)
			}
		}
		return out
	case string:
		if isJSString(v) {
			return nil
		}
		if key == "background" && isSVGString(v) {
			return nil
		}
		return v
	case float64:
		return sanitizeFloat(v)
	case float32:
		return sanitizeFloat(float64(v))
	default:
		return val
	}
}

func sanitizeExtensionMark(raw any) any {
	switch marks := raw.(type) {
	case []any:
		out := make([]any, 0, len(marks))
		for _, m := range marks {
			if hasExtensionMarkRepeat(m) {
				continue
			}
			if cleaned := sanitizeVChartValue("extensionmark", m); cleaned != nil {
				out = append(out, cleaned)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, 0, len(marks))
		for _, m := range marks {
			if hasExtensionMarkRepeat(m) {
				continue
			}
			if cleaned, ok := sanitizeVChartValue("extensionmark", m).(map[string]any); ok && len(cleaned) > 0 {
				out = append(out, cleaned)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case map[string]any:
		if hasExtensionMarkRepeat(marks) {
			return nil
		}
		return sanitizeVChartValue("extensionmark", marks)
	default:
		return nil
	}
}

func hasExtensionMarkRepeat(raw any) bool {
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	for k, v := range m {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "repeat" {
			if b, ok := v.(bool); ok && b {
				return true
			}
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" && !strings.EqualFold(s, "false") {
				return true
			}
		}
		if lower == "style" {
			if sub, ok := v.(map[string]any); ok {
				if hasExtensionMarkRepeat(sub) {
					return true
				}
			}
		}
	}
	return false
}

func isBlockedVChartType(raw any) bool {
	s, ok := raw.(string)
	if !ok {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(s))
	return lower == "wordcloud" || lower == "word_cloud"
}

func isConicalGradient(m map[string]any) bool {
	for k, v := range m {
		if strings.EqualFold(strings.TrimSpace(k), "gradient") && isConicalString(v) {
			return true
		}
	}
	return false
}

func isConicalString(v any) bool {
	s, ok := v.(string)
	return ok && strings.EqualFold(strings.TrimSpace(s), "conical")
}

func isGridWordCloudMap(m map[string]any) bool {
	if isBlockedVChartType(m["type"]) {
		return true
	}
	if mode, ok := m["layoutMode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "grid") {
		return true
	}
	return false
}

func isSVGBackground(v any) bool {
	switch x := v.(type) {
	case string:
		return isSVGString(x)
	case map[string]any:
		for _, sub := range x {
			if isSVGBackground(sub) {
				return true
			}
		}
	}
	return false
}

func isSVGString(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(lower, "<svg") ||
		strings.Contains(lower, "data:image/svg+xml") ||
		strings.HasSuffix(lower, ".svg")
}

func isJSExpression(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	return isJSString(s)
}

func isJSString(s string) bool {
	trimmed := strings.TrimSpace(s)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "function(") || strings.HasPrefix(lower, "function (") ||
		strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "async function") {
		return true
	}
	if strings.Contains(trimmed, "=>") && (strings.HasPrefix(trimmed, "(") || strings.Contains(trimmed, "return ")) {
		return true
	}
	return false
}

func sanitizeFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func sanitizePrimitiveValue(v any) any {
	switch x := v.(type) {
	case float64:
		return sanitizeFloat(x)
	case float32:
		return sanitizeFloat(float64(x))
	case string:
		if isJSString(x) {
			return ""
		}
		return x
	default:
		return v
	}
}
