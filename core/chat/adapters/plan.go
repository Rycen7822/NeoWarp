package adapters

import (
	"bytes"
	"encoding/json"
	"strings"
)

func NormalizePlanStepStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "done", "completed", "complete", "finished":
		return "completed"
	case "in_progress", "in-progress", "inprogress", "running", "active":
		return "in_progress"
	case "skipped":
		return "skipped"
	case "failed", "error":
		return "failed"
	case "cancelled", "canceled":
		return "cancelled"
	default:
		return "pending"
	}
}

func IsPlanStepFinished(status string) bool {
	switch NormalizePlanStepStatus(status) {
	case "completed", "skipped", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func ArePlanStepsAllFinished(steps []PlanStep) bool {
	if len(steps) == 0 {
		return false
	}
	for _, st := range steps {
		if !IsPlanStepFinished(st.Status) {
			return false
		}
	}
	return true
}

func CanonicalPlanToolName(name string) string {
	norm := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(norm, "run ") {
		norm = strings.TrimSpace(norm[4:])
	}
	switch norm {
	case "update_steps":
		return "update_steps"
	case "todowrite", "todo_write":
		return "todowrite"
	case "update_plan":
		return "update_plan"
	default:
		return ""
	}
}

func ExtractPlanStepsFromTool(toolName string, rawInput json.RawMessage) ([]PlanStep, bool) {
	canonical := CanonicalPlanToolName(toolName)
	if canonical == "" || len(bytes.TrimSpace(rawInput)) == 0 {
		return nil, false
	}
	var m map[string]any
	if json.Unmarshal(rawInput, &m) != nil || m == nil {
		return nil, false
	}
	var rawList any
	var primaryKey string
	switch canonical {
	case "update_steps":
		rawList = m["steps"]
		primaryKey = "title"
	case "todowrite":
		rawList = m["todos"]
		primaryKey = "content"
	case "update_plan":
		if v, ok := m["plan"]; ok {
			rawList = v
			primaryKey = "step"
		} else if v, ok := m["steps"]; ok {
			rawList = v
			primaryKey = "title"
		}
	}
	return decodePlanEntriesAny(rawList, primaryKey)
}

func decodePlanEntriesAny(raw any, primaryKey string) ([]PlanStep, bool) {
	if raw == nil {
		return nil, false
	}
	if str, ok := raw.(string); ok {
		trimmed := strings.TrimSpace(str)
		if trimmed == "" {
			return nil, false
		}
		var parsed []any
		if json.Unmarshal([]byte(trimmed), &parsed) != nil {
			return nil, false
		}
		raw = parsed
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	steps := make([]PlanStep, 0, len(list))
	for _, item := range list {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		label := firstPlanString(em, primaryKey, "title", "content", "step", "subject")
		if label == "" {
			continue
		}
		status := NormalizePlanStepStatus(firstPlanString(em, "status"))
		priority := firstPlanString(em, "priority")
		steps = append(steps, PlanStep{
			Content:  label,
			Status:   status,
			Priority: priority,
		})
	}
	if len(list) > 0 && len(steps) == 0 {
		return nil, false
	}
	return steps, true
}

func firstPlanString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if s, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}
