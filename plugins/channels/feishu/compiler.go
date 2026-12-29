package main

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
)

const (
	defaultMaxLogLines      = 20
	degradedMaxLogLines     = 8
	defaultMaxTableRows     = 10
	degradedMaxTableRows    = 5
	degradedMaxChartPoints  = 60
	defaultMaxMarkdownRunes = 4000
	pass1MaxMarkdownRunes   = 1200
	pass3MaxMarkdownRunes   = 800
	truncationNoticeText    = "已按飞书卡片预算自动裁剪部分内容"
)

// ImageResolver resolves a VisualFallbackBlock to a Feishu image_key when desktop preview capture is available.
type ImageResolver func(ctx context.Context, block VisualFallbackBlock) (string, error)

// CompileOptions configures SurfaceSnapshot compilation into Feishu Card JSON 2.0.
type CompileOptions struct {
	MaxChartPoints int
	ImageResolver  ImageResolver
}

// CompiledCard holds the compiled Feishu Card JSON 2.0 structure, serialized JSON, and budget telemetry.
type CompiledCard struct {
	Card   map[string]any
	JSON   string
	Report BudgetReport
}

type compilePassConfig struct {
	maxLogLines      int
	maxChartPoints   int
	maxTableRows     int
	maxMarkdownRunes int
	passIndex        int
	truncated        bool
}

type indexedBlock struct {
	origIndex int
	priority  int
	block     SurfaceBlock
}

// CompileSurface compiles a platform-agnostic SurfaceSnapshot into a budget-enforced Feishu Card JSON 2.0 payload.
func CompileSurface(ctx context.Context, snap SurfaceSnapshot, opts CompileOptions) (CompiledCard, error) {
	baseChartPts := opts.MaxChartPoints
	if baseChartPts <= 0 {
		baseChartPts = DefaultMaxChartPoints
	}

	resolvedImages := make(map[string]string)
	resolveOnce := func(block VisualFallbackBlock) string {
		if opts.ImageResolver == nil {
			return ""
		}
		key := block.SourceHash
		if key == "" {
			key = block.Kind + ":" + block.Title
		}
		if cached, ok := resolvedImages[key]; ok {
			return cached
		}
		imgKey, err := opts.ImageResolver(ctx, block)
		if err != nil {
			imgKey = ""
		}
		resolvedImages[key] = imgKey
		return imgKey
	}

	passes := []compilePassConfig{
		{
			maxLogLines:      defaultMaxLogLines,
			maxChartPoints:   baseChartPts,
			maxTableRows:     defaultMaxTableRows,
			maxMarkdownRunes: defaultMaxMarkdownRunes,
			passIndex:        0,
		},
		{
			maxLogLines:      degradedMaxLogLines,
			maxChartPoints:   baseChartPts,
			maxTableRows:     defaultMaxTableRows,
			maxMarkdownRunes: pass1MaxMarkdownRunes,
			passIndex:        1,
		},
		{
			maxLogLines:      degradedMaxLogLines,
			maxChartPoints:   min(baseChartPts, degradedMaxChartPoints),
			maxTableRows:     defaultMaxTableRows,
			maxMarkdownRunes: pass1MaxMarkdownRunes,
			passIndex:        2,
		},
		{
			maxLogLines:      degradedMaxLogLines,
			maxChartPoints:   min(baseChartPts, degradedMaxChartPoints),
			maxTableRows:     degradedMaxTableRows,
			maxMarkdownRunes: pass3MaxMarkdownRunes,
			passIndex:        3,
		},
	}

	var last CompiledCard
	for _, cfg := range passes {
		built, err := buildCardCandidate(snap, snap.Blocks, cfg, resolveOnce)
		if err != nil {
			return CompiledCard{}, err
		}
		last = built
		if fitsBudget(built.Report) {
			return built, nil
		}
	}

	return applyPass4BlockDrop(snap, passes[len(passes)-1], resolveOnce, last)
}

func applyPass4BlockDrop(
	snap SurfaceSnapshot,
	baseCfg compilePassConfig,
	resolveOnce func(VisualFallbackBlock) string,
	fallback CompiledCard,
) (CompiledCard, error) {
	cfg := baseCfg
	cfg.passIndex = 4
	cfg.truncated = true

	ranked := make([]indexedBlock, 0, len(snap.Blocks))
	for i, blk := range snap.Blocks {
		ranked = append(ranked, indexedBlock{
			origIndex: i,
			priority:  effectiveBlockPriority(blk),
			block:     blk,
		})
	}
	dropOrder := make([]int, len(ranked))
	for i := range ranked {
		dropOrder[i] = i
	}
	sort.Slice(dropOrder, func(i, j int) bool {
		a := ranked[dropOrder[i]]
		b := ranked[dropOrder[j]]
		if a.priority != b.priority {
			return a.priority < b.priority
		}
		return a.origIndex > b.origIndex
	})

	dropped := make(map[int]bool, len(ranked))
	for _, dropIdx := range dropOrder {
		dropped[dropIdx] = true
		kept := make([]SurfaceBlock, 0, len(ranked)-len(dropped))
		for i, item := range ranked {
			if !dropped[i] {
				kept = append(kept, item.block)
			}
		}
		built, err := buildCardCandidate(snap, kept, cfg, resolveOnce)
		if err != nil {
			return CompiledCard{}, err
		}
		fallback = built
		if fitsBudget(built.Report) {
			return built, nil
		}
	}

	for _, runeCap := range []int{400, 160} {
		cfg.maxMarkdownRunes = runeCap
		cfg.maxLogLines = 4
		cfg.maxTableRows = 2
		cfg.maxChartPoints = 20
		built, err := buildCardCandidate(snap, nil, cfg, resolveOnce)
		if err != nil {
			return CompiledCard{}, err
		}
		fallback = built
		if fitsBudget(built.Report) {
			return built, nil
		}
	}
	return fallback, nil
}

func fitsBudget(rep BudgetReport) bool {
	return rep.JSONBytes <= MaxCardJSONBytes &&
		rep.ElementCount <= MaxCardElements &&
		rep.ChartCount <= MaxChartsPerCard &&
		rep.TableCount <= MaxTablesPerCard &&
		rep.MaxDepth <= MaxNestingDepth
}

func buildCardCandidate(
	snap SurfaceSnapshot,
	blocks []SurfaceBlock,
	cfg compilePassConfig,
	resolveOnce func(VisualFallbackBlock) string,
) (CompiledCard, error) {
	idGen := newElementIDAllocator()
	rawElements := make([]map[string]any, 0, len(blocks)+2)

	for i, blk := range blocks {
		el := compileBlock(snap.SurfaceID, blk, i, cfg, idGen, resolveOnce)
		if el != nil {
			rawElements = append(rawElements, el)
		}
	}
	if cfg.truncated {
		rawElements = append(rawElements, map[string]any{
			"tag":        "markdown",
			"element_id": idGen.next("trunc_notice"),
			"content":    "⚠️ " + truncationNoticeText,
		})
	}
	if len(rawElements) == 0 {
		rawElements = append(rawElements, map[string]any{
			"tag":        "markdown",
			"element_id": idGen.next("empty_state"),
			"content":    "No active surface blocks.",
		})
	}

	normalized, hoisted, flattened := NormalizeElements(rawElements)
	capped, chartCount, tableCount := EnforceElementCounts(normalized)

	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"update_multi": true,
			"width_mode":   "fill",
		},
		"header": buildCardHeader(snap),
		"body": map[string]any{
			"direction": "vertical",
			"padding":   "12px 12px 12px 12px",
			"elements":  capped,
		},
	}

	rawJSON, err := marshalCardBytes(card)
	if err != nil {
		return CompiledCard{}, fmt.Errorf("feishu compiler: marshal card json: %w", err)
	}
	rep := BudgetReport{
		JSONBytes:       len(rawJSON),
		ElementCount:    CountCardElements(card),
		ChartCount:      chartCount,
		TableCount:      tableCount,
		MaxDepth:        MeasureMaxNestingDepth(card),
		HoistedCount:    hoisted,
		FlattenedCount:  flattened,
		DegradationPass: cfg.passIndex,
		Truncated:       cfg.truncated,
	}
	return CompiledCard{
		Card:   card,
		JSON:   string(rawJSON),
		Report: rep,
	}, nil
}

func buildCardHeader(snap SurfaceSnapshot) map[string]any {
	title := strings.TrimSpace(snap.Title)
	if title == "" {
		title = strings.TrimSpace(snap.SurfaceID)
	}
	if title == "" {
		title = "NeoWarp Monitor"
	}
	header := map[string]any{
		"template": statusHeaderTemplate(snap.Status),
		"title": map[string]any{
			"tag":     "plain_text",
			"content": title,
		},
	}
	sub := buildHeaderSubtitle(snap)
	if sub != "" {
		header["subtitle"] = map[string]any{
			"tag":     "plain_text",
			"content": sub,
		}
	}
	if tag := statusHeaderTag(snap.Status); tag != nil {
		header["text_tag_list"] = []map[string]any{tag}
	}
	return header
}

func buildHeaderSubtitle(snap SurfaceSnapshot) string {
	var parts []string
	if s := strings.TrimSpace(snap.Subtitle); s != "" {
		parts = append(parts, s)
	}
	if snap.Revision > 0 {
		parts = append(parts, fmt.Sprintf("rev #%d", snap.Revision))
	}
	if ts := strings.TrimSpace(snap.UpdatedAt); ts != "" {
		parts = append(parts, ts)
	}
	return strings.Join(parts, " · ")
}

func statusHeaderTemplate(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "done", "completed", "success":
		return "green"
	case "warn", "warning":
		return "orange"
	case "error", "failed", "critical":
		return "red"
	case "paused", "idle", "stopped":
		return "grey"
	default:
		return "blue"
	}
}

func statusHeaderTag(status string) map[string]any {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		return nil
	}
	color := "blue"
	label := strings.ToUpper(s)
	switch s {
	case "running":
		color = "blue"
	case "ok", "done", "completed", "success":
		color = "green"
	case "warn", "warning":
		color = "orange"
	case "error", "failed", "critical":
		color = "red"
	case "paused", "idle", "stopped":
		color = "neutral"
	}
	return map[string]any{
		"tag":   "text_tag",
		"color": color,
		"text": map[string]any{
			"tag":     "plain_text",
			"content": label,
		},
	}
}

func compileBlock(
	surfaceID string,
	blk SurfaceBlock,
	idx int,
	cfg compilePassConfig,
	idGen *elementIDAllocator,
	resolveOnce func(VisualFallbackBlock) string,
) map[string]any {
	baseID := blk.NodeID
	if strings.TrimSpace(baseID) == "" {
		baseID = fmt.Sprintf("%s_%d", blk.Kind, idx)
	}
	elemID := idGen.next(baseID)

	switch strings.ToLower(strings.TrimSpace(blk.Kind)) {
	case "metric_row":
		if blk.Metrics == nil || len(blk.Metrics.Items) == 0 {
			return nil
		}
		return compileMetricRow(blk.Metrics.Items, elemID, idGen)
	case "progress":
		if blk.Progress == nil {
			return nil
		}
		return compileProgress(*blk.Progress, elemID)
	case "markdown":
		if blk.Markdown == nil {
			return nil
		}
		return compileMarkdown(*blk.Markdown, elemID, cfg)
	case "collapsible":
		if blk.Collapsible == nil {
			return nil
		}
		return compileCollapsible(surfaceID, *blk.Collapsible, elemID, cfg, idGen, resolveOnce)
	case "table":
		if blk.Table == nil {
			return nil
		}
		return compileTable(*blk.Table, elemID, cfg.maxTableRows)
	case "chart":
		if blk.Chart == nil {
			return nil
		}
		return BuildVChartElement(*blk.Chart, elemID, cfg.maxChartPoints)
	case "visual_fallback":
		if blk.Visual == nil {
			return nil
		}
		return compileVisualFallback(*blk.Visual, elemID, cfg.maxMarkdownRunes, resolveOnce)
	case "form":
		if blk.Form == nil {
			return nil
		}
		return compileForm(surfaceID, *blk.Form, elemID, idGen)
	case "actions":
		if blk.Actions == nil || len(blk.Actions.Items) == 0 {
			return nil
		}
		return compileActions(surfaceID, blk.Actions.Items, elemID, idGen)
	default:
		return nil
	}
}

func compileMetricRow(items []MetricItem, elemID string, idGen *elementIDAllocator) map[string]any {
	cols := make([]map[string]any, 0, len(items))
	for i, item := range items {
		icon := toneMarker(item.Tone)
		var b strings.Builder
		b.WriteString(fmt.Sprintf("%s **%s**\n**%s**", icon, item.Label, item.Value))
		if strings.TrimSpace(item.Delta) != "" {
			b.WriteString("\n" + strings.TrimSpace(item.Delta))
		}
		cols = append(cols, map[string]any{
			"tag":            "column",
			"width":          "weighted",
			"weight":         1,
			"vertical_align": "top",
			"elements": []map[string]any{
				{
					"tag":        "markdown",
					"element_id": idGen.next(fmt.Sprintf("m_%d", i)),
					"content":    b.String(),
				},
			},
		})
	}
	return map[string]any{
		"tag":                "column_set",
		"element_id":         elemID,
		"flex_mode":          columnFlexMode(len(cols)),
		"horizontal_spacing": "8px",
		"columns":            cols,
	}
}

func compileProgress(p ProgressBlock, elemID string) map[string]any {
	pct := p.Percent
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		pct = 0
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int(math.Round(pct / 10.0))
	if filled < 0 {
		filled = 0
	}
	if filled > 10 {
		filled = 10
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", 10-filled)
	label := strings.TrimSpace(p.Label)
	if label == "" {
		label = "Progress"
	}
	var meta []string
	curStr := formatProgressBound(p.Current)
	totStr := formatProgressBound(p.Total)
	if totStr != "" {
		if curStr == "" {
			curStr = "0"
		}
		pair := fmt.Sprintf("%s / %s", curStr, totStr)
		if strings.TrimSpace(p.Unit) != "" {
			pair += " " + strings.TrimSpace(p.Unit)
		}
		meta = append(meta, pair)
	} else if curStr != "" {
		val := curStr
		if strings.TrimSpace(p.Unit) != "" {
			val += " " + strings.TrimSpace(p.Unit)
		}
		meta = append(meta, val)
	}
	if strings.TrimSpace(p.ETA) != "" {
		meta = append(meta, "ETA: "+strings.TrimSpace(p.ETA))
	}
	content := fmt.Sprintf("**%s**  `%s` **%.1f%%**", label, bar, pct)
	if len(meta) > 0 {
		content += " · " + strings.Join(meta, " · ")
	}
	return map[string]any{
		"tag":        "markdown",
		"element_id": elemID,
		"content":    content,
	}
}

func compileMarkdown(m MarkdownBlock, elemID string, cfg compilePassConfig) map[string]any {
	text := m.Content
	if m.IsLog || looksLikeLogText(text) {
		text, _ = trimLinesKeepTail(text, cfg.maxLogLines)
	}
	text, _ = trimRunes(text, cfg.maxMarkdownRunes)
	if strings.TrimSpace(m.Title) != "" {
		text = fmt.Sprintf("**%s**\n%s", strings.TrimSpace(m.Title), text)
	}
	return map[string]any{
		"tag":        "markdown",
		"element_id": elemID,
		"content":    text,
	}
}

func compileCollapsible(
	surfaceID string,
	c CollapsibleBlock,
	elemID string,
	cfg compilePassConfig,
	idGen *elementIDAllocator,
	resolveOnce func(VisualFallbackBlock) string,
) map[string]any {
	childCfg := cfg
	children := make([]map[string]any, 0, len(c.Children))
	for i, child := range c.Children {
		if c.IsLog && child.Kind == "markdown" && child.Markdown != nil {
			cp := *child.Markdown
			cp.IsLog = true
			child.Markdown = &cp
		}
		if el := compileBlock(surfaceID, child, i, childCfg, idGen, resolveOnce); el != nil {
			children = append(children, el)
		}
	}
	title := strings.TrimSpace(c.Title)
	if title == "" {
		title = "Details"
	}
	return map[string]any{
		"tag":        "collapsible_panel",
		"element_id": elemID,
		"expanded":   c.Expanded,
		"header": map[string]any{
			"title": map[string]any{
				"tag":     "plain_text",
				"content": title,
			},
		},
		"elements": children,
	}
}

func compileTable(tbl TableBlock, elemID string, maxRows int) map[string]any {
	cols := make([]map[string]any, 0, len(tbl.Columns))
	for i, col := range tbl.Columns {
		name := strings.TrimSpace(col.Key)
		if name == "" {
			name = fmt.Sprintf("col_%d", i)
		}
		label := strings.TrimSpace(col.Label)
		if label == "" {
			label = name
		}
		align := strings.ToLower(strings.TrimSpace(col.Align))
		if align != "left" && align != "center" && align != "right" {
			align = "left"
		}
		cols = append(cols, map[string]any{
			"name":             name,
			"display_name":     label,
			"data_type":        "text",
			"horizontal_align": align,
			"width":            "auto",
		})
	}

	limit := len(tbl.Rows)
	if maxRows > 0 && limit > maxRows {
		limit = maxRows
	}
	rows := make([]map[string]any, 0, limit)
	for i := 0; i < limit; i++ {
		src := tbl.Rows[i]
		dst := make(map[string]any, len(cols))
		for _, col := range cols {
			key := col["name"].(string)
			val, ok := src[key]
			if !ok || val == nil {
				dst[key] = ""
			} else {
				dst[key] = fmt.Sprint(val)
			}
		}
		rows = append(rows, dst)
	}
	pageSize := max(len(rows), 1)
	if pageSize > 10 {
		pageSize = 10
	}
	return map[string]any{
		"tag":        "table",
		"element_id": elemID,
		"page_size":  pageSize,
		"row_height": "low",
		"header_style": map[string]any{
			"text_align":       "left",
			"text_size":        "normal",
			"background_style": "grey",
			"bold":             true,
		},
		"columns": cols,
		"rows":    rows,
	}
}

func compileVisualFallback(
	v VisualFallbackBlock,
	elemID string,
	maxRunes int,
	resolveOnce func(VisualFallbackBlock) string,
) map[string]any {
	if imgKey := resolveOnce(v); imgKey != "" {
		alt := strings.TrimSpace(v.Title)
		if alt == "" {
			alt = strings.TrimSpace(v.TextSummary)
		}
		if alt == "" {
			alt = fmt.Sprintf("%s preview", v.Kind)
		}
		return map[string]any{
			"tag":        "img",
			"element_id": elemID,
			"img_key":    imgKey,
			"mode":       "fit_horizontal",
			"preview":    true,
			"alt": map[string]any{
				"tag":     "plain_text",
				"content": alt,
			},
		}
	}

	title := strings.TrimSpace(v.Title)
	if title == "" {
		title = strings.ToUpper(strings.TrimSpace(v.Kind)) + " Summary"
	}
	summary := strings.TrimSpace(v.TextSummary)
	if summary == "" {
		summary = "Desktop preview unavailable; showing text fallback."
	}
	summary, _ = trimRunes(summary, maxRunes)
	return map[string]any{
		"tag":        "markdown",
		"element_id": elemID,
		"content":    fmt.Sprintf("**%s**\n%s", title, summary),
	}
}

func compileForm(surfaceID string, f FormBlock, elemID string, idGen *elementIDAllocator) map[string]any {
	formName := strings.TrimSpace(f.FormID)
	if formName == "" {
		formName = strings.TrimSpace(f.Name)
	}
	if formName == "" {
		formName = elemID
	}
	elements := make([]map[string]any, 0, len(f.Fields)+2)
	if strings.TrimSpace(f.Title) != "" {
		elements = append(elements, map[string]any{
			"tag":        "markdown",
			"element_id": idGen.next("f_title"),
			"content":    "**" + strings.TrimSpace(f.Title) + "**",
		})
	}
	for i, field := range f.Fields {
		elements = append(elements, compileFormField(field, i, idGen))
	}
	submitLabel := strings.TrimSpace(f.SubmitLabel)
	if submitLabel == "" {
		submitLabel = "Submit"
	}
	payload := map[string]any{
		"surface_id": surfaceID,
		"action_id":  f.ActionID,
	}
	if len(f.Params) > 0 {
		payload["params"] = f.Params
	}
	elements = append(elements, map[string]any{
		"tag":              "button",
		"element_id":       idGen.next("f_submit"),
		"name":             "submit_btn",
		"type":             "primary",
		"form_action_type": "submit",
		"text": map[string]any{
			"tag":     "plain_text",
			"content": submitLabel,
		},
		"behaviors": []map[string]any{
			{
				"type":  "callback",
				"value": payload,
			},
		},
	})
	return map[string]any{
		"tag":        "form",
		"element_id": elemID,
		"name":       formName,
		"elements":   elements,
	}
}

func compileFormField(field FormField, idx int, idGen *elementIDAllocator) map[string]any {
	name := strings.TrimSpace(field.Name)
	if name == "" {
		name = fmt.Sprintf("field_%d", idx)
	}
	label := strings.TrimSpace(field.Label)
	if label == "" {
		label = name
	}
	placeholder := strings.TrimSpace(field.Placeholder)
	if placeholder == "" {
		placeholder = label
	}
	defVal := field.EffectiveDefault()
	switch strings.ToLower(field.EffectiveKind()) {
	case "select", "radio":
		opts := make([]map[string]any, 0, len(field.Options))
		for _, opt := range field.Options {
			opts = append(opts, map[string]any{
				"value": opt.Value,
				"text": map[string]any{
					"tag":     "plain_text",
					"content": opt.Label,
				},
			})
		}
		el := map[string]any{
			"tag":        "select_static",
			"element_id": idGen.next("sel_" + name),
			"name":       name,
			"placeholder": map[string]any{
				"tag":     "plain_text",
				"content": placeholder,
			},
			"options": opts,
		}
		if defVal != nil {
			el["initial_option"] = fmt.Sprint(defVal)
		}
		return el
	case "date":
		el := map[string]any{
			"tag":        "date_picker",
			"element_id": idGen.next("dt_" + name),
			"name":       name,
			"placeholder": map[string]any{
				"tag":     "plain_text",
				"content": placeholder,
			},
		}
		if defVal != nil {
			el["initial_date"] = fmt.Sprint(defVal)
		}
		return el
	case "checkbox", "toggle", "bool", "boolean":
		return map[string]any{
			"tag":        "checker",
			"element_id": idGen.next("chk_" + name),
			"name":       name,
			"checked":    parseBoolDefault(defVal),
			"text": map[string]any{
				"tag":     "plain_text",
				"content": label,
			},
		}
	default:
		el := map[string]any{
			"tag":        "input",
			"element_id": idGen.next("inp_" + name),
			"name":       name,
			"required":   field.Required,
			"label": map[string]any{
				"tag":     "plain_text",
				"content": label,
			},
			"placeholder": map[string]any{
				"tag":     "plain_text",
				"content": placeholder,
			},
		}
		if defVal != nil {
			el["default_value"] = fmt.Sprint(defVal)
		}
		return el
	}
}

func compileActions(surfaceID string, items []ActionButton, elemID string, idGen *elementIDAllocator) map[string]any {
	cols := make([]map[string]any, 0, len(items))
	for i, act := range items {
		btnType := mapButtonStyle(act.Style)
		payload := map[string]any{
			"surface_id":       surfaceID,
			"action_id":        act.ActionID,
			"requires_confirm": act.RequiresConfirm,
		}
		if len(act.Params) > 0 {
			payload["params"] = act.Params
		}
		btn := map[string]any{
			"tag":        "button",
			"element_id": idGen.next(fmt.Sprintf("btn_%d", i)),
			"type":       btnType,
			"width":      "fill",
			"text": map[string]any{
				"tag":     "plain_text",
				"content": act.Label,
			},
			"behaviors": []map[string]any{
				{
					"type":  "callback",
					"value": payload,
				},
			},
		}
		if act.RequiresConfirm {
			cTitle := strings.TrimSpace(act.ConfirmTitle)
			if cTitle == "" {
				cTitle = "Confirm Action"
			}
			cText := strings.TrimSpace(act.ConfirmMessage)
			if cText == "" {
				cText = strings.TrimSpace(act.ConfirmText)
			}
			if cText == "" {
				cText = fmt.Sprintf("Confirm executing \"%s\"?", act.Label)
			}
			btn["confirm"] = map[string]any{
				"title": map[string]any{"tag": "plain_text", "content": cTitle},
				"text":  map[string]any{"tag": "plain_text", "content": cText},
			}
		}
		cols = append(cols, map[string]any{
			"tag":      "column",
			"width":    "weighted",
			"weight":   1,
			"elements": []map[string]any{btn},
		})
	}
	return map[string]any{
		"tag":                "column_set",
		"element_id":         elemID,
		"flex_mode":          columnFlexMode(len(cols)),
		"horizontal_spacing": "8px",
		"columns":            cols,
	}
}

// CompileAlertCard builds a standalone Feishu Card JSON 2.0 anomaly alert card.
func CompileAlertCard(p SurfaceAlertParams) (string, error) {
	template := "orange"
	sev := strings.ToLower(strings.TrimSpace(p.Severity))
	if sev == "error" || sev == "critical" || sev == "high" {
		template = "red"
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "NeoWarp Surface Alert"
	}
	var lines []string
	if strings.TrimSpace(p.Message) != "" {
		lines = append(lines, p.Message)
	}
	if strings.TrimSpace(p.Code) != "" {
		lines = append(lines, fmt.Sprintf("**Code:** `%s`", strings.TrimSpace(p.Code)))
	}
	if strings.TrimSpace(p.Metric) != "" {
		lines = append(lines, fmt.Sprintf("**Metric:** %s = `%s`", p.Metric, p.Value))
	}
	if strings.TrimSpace(p.SurfaceID) != "" {
		lines = append(lines, fmt.Sprintf("**Surface:** `%s`", p.SurfaceID))
	}
	if strings.TrimSpace(p.Timestamp) != "" {
		lines = append(lines, fmt.Sprintf("**Time:** `%s`", strings.TrimSpace(p.Timestamp)))
	}
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"update_multi": true,
			"width_mode":   "fill",
		},
		"header": map[string]any{
			"template": template,
			"title": map[string]any{
				"tag":     "plain_text",
				"content": title,
			},
		},
		"body": map[string]any{
			"direction": "vertical",
			"padding":   "12px 12px 12px 12px",
			"elements": []map[string]any{
				{
					"tag":        "markdown",
					"element_id": "alert_body",
					"content":    strings.Join(lines, "\n\n"),
				},
			},
		},
	}
	raw, err := marshalCardBytes(card)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// CompileApprovalCard builds a Feishu Card JSON 2.0 approval prompt with Approve and Reject buttons.
func CompileApprovalCard(p ApprovalPromptParams) (string, error) {
	template := "orange"
	if strings.EqualFold(strings.TrimSpace(p.RiskLevel), "high") || strings.EqualFold(strings.TrimSpace(p.RiskLevel), "critical") {
		template = "red"
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "Approval Required"
	}
	approveID := strings.TrimSpace(p.ApproveActionID)
	if approveID == "" {
		approveID = "approval.approve"
	}
	rejectID := strings.TrimSpace(p.RejectActionID)
	if rejectID == "" {
		rejectID = "approval.deny"
	}
	var md strings.Builder
	md.WriteString(strings.TrimSpace(p.Summary))
	if strings.TrimSpace(p.Details) != "" {
		md.WriteString("\n\n" + strings.TrimSpace(p.Details))
	}
	if strings.TrimSpace(p.ActionID) != "" {
		md.WriteString(fmt.Sprintf("\n\n**Action:** `%s`", strings.TrimSpace(p.ActionID)))
	}
	if strings.TrimSpace(p.RiskLevel) != "" {
		md.WriteString(fmt.Sprintf("\n\n**Risk Level:** `%s`", strings.TrimSpace(p.RiskLevel)))
	}
	if strings.TrimSpace(p.ExpiresAt) != "" {
		md.WriteString(fmt.Sprintf("\n\n**Expires:** `%s`", strings.TrimSpace(p.ExpiresAt)))
	}

	approveParams := cloneAnyMap(p.Params)
	if approveParams == nil {
		approveParams = make(map[string]any, 2)
	}
	approveParams["decision"] = "approve"
	if strings.TrimSpace(p.ApprovalID) != "" {
		approveParams["approval_id"] = strings.TrimSpace(p.ApprovalID)
	}

	rejectParams := cloneAnyMap(p.Params)
	if rejectParams == nil {
		rejectParams = make(map[string]any, 2)
	}
	rejectParams["decision"] = "deny"
	if strings.TrimSpace(p.ApprovalID) != "" {
		rejectParams["approval_id"] = strings.TrimSpace(p.ApprovalID)
	}

	idGen := newElementIDAllocator()
	actionRow := compileActions(p.SurfaceID, []ActionButton{
		{
			ActionID:        approveID,
			Label:           "Approve",
			Style:           "danger",
			RequiresConfirm: true,
			ConfirmTitle:    "Confirm Approval",
			ConfirmText:     "Approve this high-risk action on your local machine?",
			Params:          approveParams,
		},
		{
			ActionID: rejectID,
			Label:    "Reject",
			Style:    "default",
			Params:   rejectParams,
		},
	}, idGen.next("approval_actions"), idGen)

	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"update_multi": true,
			"width_mode":   "fill",
		},
		"header": map[string]any{
			"template": template,
			"title": map[string]any{
				"tag":     "plain_text",
				"content": title,
			},
		},
		"body": map[string]any{
			"direction": "vertical",
			"padding":   "12px 12px 12px 12px",
			"elements": []map[string]any{
				{
					"tag":        "markdown",
					"element_id": "approval_body",
					"content":    md.String(),
				},
				actionRow,
			},
		},
	}
	raw, err := marshalCardBytes(card)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// BuildConfirmCard builds an interactive Card JSON 2.0 prompt carrying confirm_token for 2-step confirmation.
func BuildConfirmCard(params InboundActionParams, res InboundActionResult) map[string]any {
	title := strings.TrimSpace(res.ConfirmTitle)
	if title == "" {
		title = "Confirm High-Risk Action"
	}
	msg := strings.TrimSpace(res.ConfirmMessage)
	if msg == "" {
		msg = fmt.Sprintf("Confirm executing `%s`?", params.ActionID)
	}
	confirmParams := cloneAnyMap(params.Params)
	if confirmParams == nil {
		confirmParams = make(map[string]any, 1)
	}
	confirmParams["confirm_token"] = strings.TrimSpace(res.ConfirmToken)

	confirmVal := map[string]any{
		"surface_id": params.SurfaceID,
		"action_id":  params.ActionID,
		"params":     confirmParams,
	}
	if len(params.FormValues) > 0 {
		confirmVal["form_values"] = cloneAnyMap(params.FormValues)
	}
	cancelVal := map[string]any{
		"surface_id": params.SurfaceID,
		"action_id":  confirmCancelActionID,
	}

	actionRow := map[string]any{
		"tag":                "column_set",
		"element_id":         "confirm_actions",
		"flex_mode":          "bisect",
		"horizontal_spacing": "8px",
		"columns": []map[string]any{
			{
				"tag":    "column",
				"width":  "weighted",
				"weight": 1,
				"elements": []map[string]any{
					{
						"tag":        "button",
						"element_id": "btn_confirm",
						"type":       "danger",
						"width":      "fill",
						"text":       map[string]any{"tag": "plain_text", "content": "Confirm"},
						"behaviors":  []map[string]any{{"type": "callback", "value": confirmVal}},
					},
				},
			},
			{
				"tag":    "column",
				"width":  "weighted",
				"weight": 1,
				"elements": []map[string]any{
					{
						"tag":        "button",
						"element_id": "btn_cancel",
						"type":       "default",
						"width":      "fill",
						"text":       map[string]any{"tag": "plain_text", "content": "Cancel"},
						"behaviors":  []map[string]any{{"type": "callback", "value": cancelVal}},
					},
				},
			},
		},
	}

	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"update_multi": true,
			"width_mode":   "fill",
		},
		"header": map[string]any{
			"template": "red",
			"title": map[string]any{
				"tag":     "plain_text",
				"content": title,
			},
		},
		"body": map[string]any{
			"direction": "vertical",
			"padding":   "12px 12px 12px 12px",
			"elements": []map[string]any{
				{
					"tag":        "markdown",
					"element_id": "confirm_body",
					"content":    msg,
				},
				actionRow,
			},
		},
	}
}

// CompileChatStreamCard builds a Card JSON 2.0 chat reply card with optional streaming_mode enabled.
func CompileChatStreamCard(text string, streaming bool) (string, error) {
	if strings.TrimSpace(text) == "" {
		text = "Thinking..."
	}
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"update_multi":   true,
			"width_mode":     "fill",
			"streaming_mode": streaming,
		},
		"body": map[string]any{
			"direction": "vertical",
			"padding":   "12px 12px 12px 12px",
			"elements": []map[string]any{
				{
					"tag":        "markdown",
					"element_id": defaultChatElementID,
					"content":    text,
				},
			},
		},
	}
	raw, err := marshalCardBytes(card)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func effectiveBlockPriority(blk SurfaceBlock) int {
	if blk.Priority != 0 {
		return blk.Priority
	}
	switch strings.ToLower(strings.TrimSpace(blk.Kind)) {
	case "metric_row", "progress":
		return 100
	case "actions":
		return 90
	case "chart":
		return 80
	case "table", "form":
		return 70
	case "markdown":
		if blk.Markdown != nil && blk.Markdown.IsLog {
			return 20
		}
		return 50
	case "visual_fallback":
		return 40
	case "collapsible":
		return 10
	default:
		return 30
	}
}

func toneMarker(tone string) string {
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case "ok", "good", "green", "success":
		return "🟢"
	case "warn", "warning", "orange":
		return "🟠"
	case "error", "danger", "red":
		return "🔴"
	default:
		return "🔵"
	}
}

func mapButtonStyle(style string) string {
	switch strings.ToLower(strings.TrimSpace(style)) {
	case "primary":
		return "primary"
	case "danger", "destructive":
		return "danger"
	default:
		return "default"
	}
}

func looksLikeLogText(text string) bool {
	return strings.Count(text, "\n") >= 10
}

func formatProgressBound(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return ""
		}
		if x == math.Trunc(x) {
			return fmt.Sprintf("%.0f", x)
		}
		return fmt.Sprintf("%.2f", x)
	case int:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	case int32:
		return fmt.Sprintf("%d", x)
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

func columnFlexMode(colCount int) string {
	switch {
	case colCount <= 1:
		return "none"
	case colCount == 2:
		return "bisect"
	case colCount == 3:
		return "trisect"
	default:
		return "flow"
	}
}

func parseBoolDefault(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "true" || s == "1" || s == "yes"
	case float64:
		return x != 0
	case int:
		return x != 0
	default:
		return false
	}
}

func cloneAnyMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

type elementIDAllocator struct {
	used map[string]struct{}
	seq  int
}

func newElementIDAllocator() *elementIDAllocator {
	return &elementIDAllocator{used: make(map[string]struct{})}
}

func (a *elementIDAllocator) next(raw string) string {
	sanitized := sanitizeElementID(raw)
	if _, exists := a.used[sanitized]; !exists {
		a.used[sanitized] = struct{}{}
		return sanitized
	}
	for {
		a.seq++
		suffix := fmt.Sprintf("_%d", a.seq)
		maxPrefix := 20 - len(suffix)
		prefix := sanitized
		if len(prefix) > maxPrefix {
			prefix = prefix[:maxPrefix]
		}
		candidate := prefix + suffix
		if _, exists := a.used[candidate]; !exists {
			a.used[candidate] = struct{}{}
			return candidate
		}
	}
}

func sanitizeElementID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if isAlpha || isDigit || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 20 {
			break
		}
	}
	s := b.String()
	if s == "" {
		return "el_node"
	}
	first := s[0]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z')) {
		s = "e_" + s
		if len(s) > 20 {
			s = s[:20]
		}
	}
	return s
}
