package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// MaxCardJSONBytes is the plugin target byte ceiling below Feishu's 30KB hard limit.
	MaxCardJSONBytes = 24 * 1024
	// MaxCardElements is the plugin target component ceiling below Feishu's 200-element hard limit.
	MaxCardElements = 160
	// MaxChartsPerCard caps VChart elements per Feishu Card JSON 2.0 payload.
	MaxChartsPerCard = 5
	// MaxTablesPerCard caps native table elements per Feishu Card JSON 2.0 payload.
	MaxTablesPerCard = 5
	// MaxNestingDepth caps container depth below Feishu's 5-level nesting hard limit.
	MaxNestingDepth = 4
)

// BudgetReport records structural normalizations and degradation passes applied during compilation.
type BudgetReport struct {
	JSONBytes       int
	ElementCount    int
	ChartCount      int
	TableCount      int
	MaxDepth        int
	HoistedCount    int
	FlattenedCount  int
	DegradationPass int
	Truncated       bool
}

// NormalizeElements hoists tables/forms out of collapsible panels and flattens nesting beyond MaxNestingDepth.
func NormalizeElements(elements []map[string]any) ([]map[string]any, int, int) {
	hoisted := 0
	top := make([]map[string]any, 0, len(elements))
	for _, el := range elements {
		cleaned, lifted := hoistForbiddenChildren(el, false)
		hoisted += len(lifted)
		if cleaned != nil {
			top = append(top, cleaned)
		}
		top = append(top, lifted...)
	}

	flattened := 0
	out := make([]map[string]any, 0, len(top))
	var pendingForms []map[string]any
	for _, el := range top {
		items, liftedForms, fCount := flattenToMaxDepth(el, 1, MaxNestingDepth, false)
		flattened += fCount
		out = append(out, items...)
		pendingForms = append(pendingForms, liftedForms...)
	}
	for len(pendingForms) > 0 {
		formEl := pendingForms[0]
		pendingForms = pendingForms[1:]
		hoisted++
		items, extraForms, fCount := flattenToMaxDepth(formEl, 1, MaxNestingDepth, false)
		flattened += fCount
		out = append(out, items...)
		pendingForms = append(pendingForms, extraForms...)
	}
	return out, hoisted, flattened
}

func hoistForbiddenChildren(el map[string]any, insideCollapsible bool) (map[string]any, []map[string]any) {
	if el == nil {
		return nil, nil
	}
	tag, _ := el["tag"].(string)
	if insideCollapsible && (tag == "table" || tag == "form") {
		return nil, []map[string]any{el}
	}

	nextInside := insideCollapsible || tag == "collapsible_panel"
	var hoisted []map[string]any

	if children, ok := extractElementSlice(el["elements"]); ok {
		kept := make([]map[string]any, 0, len(children))
		for _, child := range children {
			c, lifted := hoistForbiddenChildren(child, nextInside)
			if c != nil {
				kept = append(kept, c)
			}
			hoisted = append(hoisted, lifted...)
		}
		el["elements"] = kept
	}

	if cols, ok := extractElementSlice(el["columns"]); ok {
		for _, col := range cols {
			if colChildren, ok := extractElementSlice(col["elements"]); ok {
				kept := make([]map[string]any, 0, len(colChildren))
				for _, child := range colChildren {
					c, lifted := hoistForbiddenChildren(child, nextInside)
					if c != nil {
						kept = append(kept, c)
					}
					hoisted = append(hoisted, lifted...)
				}
				col["elements"] = kept
			}
		}
		el["columns"] = cols
	}
	return el, hoisted
}

func flattenToMaxDepth(
	el map[string]any,
	depth, maxDepth int,
	insideForm bool,
) ([]map[string]any, []map[string]any, int) {
	if el == nil {
		return nil, nil, 0
	}
	tag, _ := el["tag"].(string)
	if !isContainerTag(tag) {
		if !insideForm {
			stripFormActionType(el)
		}
		return []map[string]any{el}, nil, 0
	}

	if tag == "form" {
		if insideForm || depth >= maxDepth {
			if depth > 1 || insideForm {
				return nil, []map[string]any{el}, 0
			}
			leaves, forms := collectLeavesAndForms(el, false)
			return leaves, forms, 1
		}
		flattened := 0
		var hoistedForms []map[string]any
		if children, ok := extractElementSlice(el["elements"]); ok {
			next := make([]map[string]any, 0, len(children))
			for _, child := range children {
				sub, lf, f := flattenToMaxDepth(child, depth+1, maxDepth, true)
				flattened += f
				hoistedForms = append(hoistedForms, lf...)
				next = append(next, sub...)
			}
			el["elements"] = next
		}
		return []map[string]any{el}, hoistedForms, flattened
	}

	if tag == "column_set" {
		if depth+1 >= maxDepth {
			leaves, forms := collectLeavesAndForms(el, insideForm)
			return leaves, forms, 1
		}
		flattened := 0
		var hoistedForms []map[string]any
		if cols, ok := extractElementSlice(el["columns"]); ok {
			for _, col := range cols {
				if colChildren, ok := extractElementSlice(col["elements"]); ok {
					next := make([]map[string]any, 0, len(colChildren))
					for _, child := range colChildren {
						sub, lf, f := flattenToMaxDepth(child, depth+2, maxDepth, insideForm)
						flattened += f
						hoistedForms = append(hoistedForms, lf...)
						next = append(next, sub...)
					}
					col["elements"] = next
				}
			}
			el["columns"] = cols
		}
		return []map[string]any{el}, hoistedForms, flattened
	}

	if depth >= maxDepth {
		leaves, forms := collectLeavesAndForms(el, insideForm)
		return leaves, forms, 1
	}

	flattened := 0
	var hoistedForms []map[string]any
	if children, ok := extractElementSlice(el["elements"]); ok {
		next := make([]map[string]any, 0, len(children))
		for _, child := range children {
			sub, lf, f := flattenToMaxDepth(child, depth+1, maxDepth, insideForm)
			flattened += f
			hoistedForms = append(hoistedForms, lf...)
			next = append(next, sub...)
		}
		el["elements"] = next
	}
	if cols, ok := extractElementSlice(el["columns"]); ok {
		for _, col := range cols {
			if colChildren, ok := extractElementSlice(col["elements"]); ok {
				next := make([]map[string]any, 0, len(colChildren))
				for _, child := range colChildren {
					sub, lf, f := flattenToMaxDepth(child, depth+2, maxDepth, insideForm)
					flattened += f
					hoistedForms = append(hoistedForms, lf...)
					next = append(next, sub...)
				}
				col["elements"] = next
			}
		}
		el["columns"] = cols
	}
	return []map[string]any{el}, hoistedForms, flattened
}

func collectLeavesAndForms(el map[string]any, insideForm bool) ([]map[string]any, []map[string]any) {
	if el == nil {
		return nil, nil
	}
	tag, _ := el["tag"].(string)
	if !isContainerTag(tag) {
		if !insideForm {
			stripFormActionType(el)
		}
		return []map[string]any{el}, nil
	}
	var out []map[string]any
	var forms []map[string]any
	if children, ok := extractElementSlice(el["elements"]); ok {
		for _, child := range children {
			if childTag, _ := child["tag"].(string); childTag == "form" {
				forms = append(forms, child)
				continue
			}
			sub, lf := collectLeavesAndForms(child, insideForm)
			out = append(out, sub...)
			forms = append(forms, lf...)
		}
	}
	if cols, ok := extractElementSlice(el["columns"]); ok {
		for _, col := range cols {
			if colChildren, ok := extractElementSlice(col["elements"]); ok {
				for _, child := range colChildren {
					if childTag, _ := child["tag"].(string); childTag == "form" {
						forms = append(forms, child)
						continue
					}
					sub, lf := collectLeavesAndForms(child, insideForm)
					out = append(out, sub...)
					forms = append(forms, lf...)
				}
			}
		}
	}
	return out, forms
}

func stripFormActionType(el map[string]any) {
	if el == nil {
		return
	}
	delete(el, "form_action_type")
}

func isContainerTag(tag string) bool {
	switch tag {
	case "collapsible_panel", "column_set", "column", "form", "interactive_container":
		return true
	default:
		return false
	}
}

// EnforceElementCounts caps charts to MaxChartsPerCard and tables to MaxTablesPerCard.
func EnforceElementCounts(elements []map[string]any) ([]map[string]any, int, int) {
	charts := 0
	tables := 0
	out := make([]map[string]any, 0, len(elements))
	for _, el := range elements {
		out = append(out, capChartsAndTables(el, &charts, &tables))
	}
	return out, charts, tables
}

func capChartsAndTables(el map[string]any, charts, tables *int) map[string]any {
	if el == nil {
		return nil
	}
	tag, _ := el["tag"].(string)
	switch tag {
	case "chart":
		if *charts >= MaxChartsPerCard {
			return map[string]any{
				"tag":     "markdown",
				"content": "_Chart omitted: Feishu card limit (5 charts) reached._",
			}
		}
		*charts++
		return el
	case "table":
		if *tables >= MaxTablesPerCard {
			return map[string]any{
				"tag":     "markdown",
				"content": "_Table omitted: Feishu card limit (5 tables) reached._",
			}
		}
		*tables++
		return el
	}
	if children, ok := extractElementSlice(el["elements"]); ok {
		for i, child := range children {
			children[i] = capChartsAndTables(child, charts, tables)
		}
		el["elements"] = children
	}
	if cols, ok := extractElementSlice(el["columns"]); ok {
		for _, col := range cols {
			if colChildren, ok := extractElementSlice(col["elements"]); ok {
				for i, child := range colChildren {
					colChildren[i] = capChartsAndTables(child, charts, tables)
				}
				col["elements"] = colChildren
			}
		}
		el["columns"] = cols
	}
	return el
}

// CountCardElements recursively counts all elements inside a Feishu Card JSON 2.0 map.
func CountCardElements(card map[string]any) int {
	body, ok := card["body"].(map[string]any)
	if !ok {
		return 0
	}
	elems, ok := extractElementSlice(body["elements"])
	if !ok {
		return 0
	}
	return countElementsSlice(elems)
}

func countElementsSlice(elems []map[string]any) int {
	total := 0
	for _, el := range elems {
		if el == nil {
			continue
		}
		total++
		if children, ok := extractElementSlice(el["elements"]); ok {
			total += countElementsSlice(children)
		}
		if cols, ok := extractElementSlice(el["columns"]); ok {
			for _, col := range cols {
				total++
				if colChildren, ok := extractElementSlice(col["elements"]); ok {
					total += countElementsSlice(colChildren)
				}
			}
		}
	}
	return total
}

// MeasureMaxNestingDepth returns the deepest container nesting level in card body elements.
func MeasureMaxNestingDepth(card map[string]any) int {
	body, ok := card["body"].(map[string]any)
	if !ok {
		return 0
	}
	elems, ok := extractElementSlice(body["elements"])
	if !ok {
		return 0
	}
	maxD := 0
	for _, el := range elems {
		if d := measureElemDepth(el, 1); d > maxD {
			maxD = d
		}
	}
	return maxD
}

func measureElemDepth(el map[string]any, depth int) int {
	if el == nil {
		return depth - 1
	}
	maxD := depth
	if children, ok := extractElementSlice(el["elements"]); ok {
		for _, child := range children {
			if d := measureElemDepth(child, depth+1); d > maxD {
				maxD = d
			}
		}
	}
	if cols, ok := extractElementSlice(el["columns"]); ok {
		for _, col := range cols {
			colDepth := depth + 1
			if colDepth > maxD {
				maxD = colDepth
			}
			if colChildren, ok := extractElementSlice(col["elements"]); ok {
				for _, child := range colChildren {
					if d := measureElemDepth(child, colDepth+1); d > maxD {
						maxD = d
					}
				}
			}
		}
	}
	return maxD
}

// HasTableOrFormInsideCollapsible reports whether any table or form remains nested in a collapsible_panel.
func HasTableOrFormInsideCollapsible(card map[string]any) bool {
	body, ok := card["body"].(map[string]any)
	if !ok {
		return false
	}
	elems, ok := extractElementSlice(body["elements"])
	if !ok {
		return false
	}
	return checkForbiddenNesting(elems, false)
}

// HasOrphanedFormSubmitButton reports whether any element carries form_action_type outside a form container.
func HasOrphanedFormSubmitButton(card map[string]any) bool {
	body, ok := card["body"].(map[string]any)
	if !ok {
		return false
	}
	elems, ok := extractElementSlice(body["elements"])
	if !ok {
		return false
	}
	return checkOrphanedFormAction(elems, false)
}

func checkOrphanedFormAction(elems []map[string]any, insideForm bool) bool {
	for _, el := range elems {
		if el == nil {
			continue
		}
		if !insideForm {
			if _, has := el["form_action_type"]; has {
				return true
			}
		}
		tag, _ := el["tag"].(string)
		nextInside := insideForm || tag == "form"
		if children, ok := extractElementSlice(el["elements"]); ok {
			if checkOrphanedFormAction(children, nextInside) {
				return true
			}
		}
		if cols, ok := extractElementSlice(el["columns"]); ok {
			for _, col := range cols {
				if colChildren, ok := extractElementSlice(col["elements"]); ok {
					if checkOrphanedFormAction(colChildren, nextInside) {
						return true
					}
				}
			}
		}
	}
	return false
}

func checkForbiddenNesting(elems []map[string]any, insideCollapsible bool) bool {
	for _, el := range elems {
		if el == nil {
			continue
		}
		tag, _ := el["tag"].(string)
		if insideCollapsible && (tag == "table" || tag == "form") {
			return true
		}
		nextInside := insideCollapsible || tag == "collapsible_panel"
		if children, ok := extractElementSlice(el["elements"]); ok {
			if checkForbiddenNesting(children, nextInside) {
				return true
			}
		}
		if cols, ok := extractElementSlice(el["columns"]); ok {
			for _, col := range cols {
				if colChildren, ok := extractElementSlice(col["elements"]); ok {
					if checkForbiddenNesting(colChildren, nextInside) {
						return true
					}
				}
			}
		}
	}
	return false
}

func extractElementSlice(raw any) ([]map[string]any, bool) {
	switch s := raw.(type) {
	case []map[string]any:
		return s, true
	case []any:
		out := make([]map[string]any, 0, len(s))
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out, true
	default:
		return nil, false
	}
}

func trimLinesKeepTail(text string, maxLines int) (string, bool) {
	if maxLines <= 0 {
		return "", text != ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) <= maxLines {
		return text, false
	}
	tail := lines[len(lines)-maxLines:]
	prefix := fmt.Sprintf("... (%d earlier lines trimmed)\n", len(lines)-maxLines)
	return prefix + strings.Join(tail, "\n"), true
}

func trimRunes(text string, maxRunes int) (string, bool) {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text, false
	}
	if maxRunes <= 4 {
		return string(runes[:maxRunes]), true
	}
	return string(runes[:maxRunes-3]) + "...", true
}

func marshalCardBytes(card map[string]any) ([]byte, error) {
	return json.Marshal(card)
}
