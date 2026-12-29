package openui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type tableSortState struct {
	col int
	dir int
}

func inferTableChartSpec(title string, cols []*ComponentNode, colData [][]any) (chart.ChartSpec, bool) {
	if len(cols) < 2 {
		return chart.ChartSpec{}, false
	}
	labelCol := -1
	var numCols []int
	rowCount := 0
	for i, data := range colData {
		if len(data) > rowCount {
			rowCount = len(data)
		}
		numHits := 0
		nonNil := 0
		for _, cell := range data {
			if cell == nil {
				continue
			}
			if _, isComp := cell.(*ComponentNode); isComp {
				continue
			}
			nonNil++
			if _, ok := stdNum(cell); ok {
				numHits++
			}
		}
		if nonNil > 0 && numHits*2 >= nonNil {
			numCols = append(numCols, i)
		} else if labelCol < 0 && nonNil > 0 {
			labelCol = i
		}
	}
	if rowCount == 0 || len(numCols) == 0 {
		return chart.ChartSpec{}, false
	}
	if labelCol < 0 {
		labelCol = 0
		if len(numCols) > 1 && numCols[0] == 0 {
			numCols = numCols[1:]
		}
	}
	labels := make([]string, rowCount)
	dateHits := 0
	for ri := range rowCount {
		if ri < len(colData[labelCol]) && colData[labelCol][ri] != nil {
			lbl := toStringJS(colData[labelCol][ri])
			labels[ri] = lbl
			if looksLikeISODate(lbl) {
				dateHits++
			}
		} else {
			labels[ri] = fmt.Sprintf("#%d", ri+1)
		}
	}
	kind := chart.SeriesBar
	if dateHits*2 >= rowCount {
		kind = chart.SeriesLine
	}
	var series []chart.ChartSeries
	for si, ci := range numCols {
		pts := make([]chart.ChartPoint, 0, rowCount)
		for ri := range rowCount {
			var v float64
			if ri < len(colData[ci]) {
				v = toNumber(colData[ci][ri])
			}
			y := v
			pts = append(pts, chart.ChartPoint{X: float64(ri), Y: &y, Label: labels[ri]})
		}
		series = append(series, chart.ChartSeries{
			ID:     fmt.Sprintf("tc%d", si+1),
			Label:  propString(cols[ci], "label"),
			Kind:   kind,
			Points: pts,
		})
	}
	if title == "" {
		title = propString(cols[labelCol], "label")
	}
	return chart.ChartSpec{
		ID:              "openui-table-chart-" + title,
		Title:           title,
		XAxis:           chart.AxisSpec{Label: propString(cols[labelCol], "label"), Scale: chart.AxisLinear, Categories: labels},
		YAxis:           chart.AxisSpec{Label: propString(cols[numCols[0]], "label"), Scale: chart.AxisLinear},
		Series:          series,
		HideAxisSummary: true,
	}, true
}

func compareTableCells(a, b any) int {
	na, okA := stdNum(a)
	nb, okB := stdNum(b)
	if okA && okB {
		return cmp.Compare(na, nb)
	}
	if looksLikeISODate(a) && looksLikeISODate(b) {
		pa, errA := parseDateInput(a)
		pb, errB := parseDateInput(b)
		if errA == nil && errB == nil {
			return cmp.Compare(pa.DayNum, pb.DayNum)
		}
	}
	return localeCompare(concatStringJS(a), concatStringJS(b))
}

type tableWidgetState struct {
	searchSig    *ui.Signal[string]
	sortSig      *ui.Signal[tableSortState]
	pageSig      *ui.Signal[int]
	chartModeSig *ui.Signal[bool]
}

func (rc *renderCtx) renderTableNode(node *ComponentNode) {
	ot := rc.ot
	t := rc.t
	var deps reactiveDeps
	if node.RawExpr() != nil {
		deps = rc.depsFor(node.RawExpr())
	}
	initCols := toNodeSlice(node.Props["columns"])
	if len(initCols) == 0 && deps.empty() {
		return
	}
	disc := propString(node, "title")
	if deps.empty() {
		colNames := make([]string, len(initCols))
		for i, c := range initCols {
			colNames[i] = propString(c, "label")
		}
		disc += "|" + strings.Join(colNames, "|")
	}
	tableKey := rc.widgetKey(node, disc)
	wState := getOrCreateWidgetState(rc.rt, tableKey, func() *tableWidgetState {
		return &tableWidgetState{
			searchSig:    ui.NewSignal(""),
			sortSig:      ui.NewSignal(tableSortState{col: -1, dir: 0}),
			pageSig:      ui.NewSignal(0),
			chartModeSig: ui.NewSignal(false),
		}
	})
	searchSig := wState.searchSig
	sortSig := wState.sortSig
	pageSig := wState.pageSig
	chartModeSig := wState.chartModeSig

	searchable := toBool(node.Props["searchable"])
	call, stmtID, locals := node.RawExpr(), node.StatementID, node.Locals()
	var tableNodeMemo ui.Reader[*ComponentNode]
	if !deps.empty() && call != nil {
		tableNodeMemo = ui.NewMemoFunc(func() *ComponentNode {
			rc.trackDeps(deps)
			if fresh := rc.evalComponentLive(call, stmtID, locals); fresh != nil {
				return fresh
			}
			return node
		}, sameComponentNode)
	}
	evalTableNode := func(curNode *ComponentNode) (*ComponentNode, []*ComponentNode, [][]any, []float64, []float32, int, bool, chart.ChartSpec, bool) {
		cols := toNodeSlice(curNode.Props["columns"])
		rowCount := 0
		colData := make([][]any, len(cols))
		colMax := make([]float64, len(cols))
		weights := make([]float32, len(cols))
		hasColTotal := false
		for i, c := range cols {
			w := estimateDisplayRunes(propString(c, "label"))
			totalMode := strings.ToLower(strings.TrimSpace(propString(c, "total")))
			if totalMode == "sum" || totalMode == "avg" {
				hasColTotal = true
			}
			if arr, ok := c.Props["data"].([]any); ok {
				if rc.doc != nil && rc.doc.Streaming {
					arr = SettleStreamingRows(arr, true)
				}
				colData[i] = arr
				if len(arr) > rowCount {
					rowCount = len(arr)
				}
				for _, cell := range arr {
					if n, ok := stdNum(cell); ok && math.Abs(n) > colMax[i] {
						colMax[i] = math.Abs(n)
					}
					switch cell.(type) {
					case *ComponentNode:
						w = max(w, 12)
					default:
						if cell != nil {
							w = max(w, estimateDisplayRunes(toStringJS(cell)))
						}
					}
				}
			}
			weights[i] = min(max(w, 8), 36)
		}
		showTotals := hasColTotal
		if explicit, has := curNode.Props["showTotals"]; has && explicit != nil {
			showTotals = toBool(explicit) && hasColTotal
		}
		autoSpec, canChart := inferTableChartSpec(propString(curNode, "title"), cols, colData)
		return curNode, cols, colData, colMax, weights, rowCount, showTotals, autoSpec, canChart
	}

	initNode := node
	if !deps.empty() && call != nil {
		if fresh := rc.evalComponentLive(call, stmtID, locals); fresh != nil {
			initNode = fresh
		}
	}
	_, initEvalCols, _, _, _, _, _, _, initCanChart := evalTableNode(initNode)
	canChartSig := ui.NewSignal(initCanChart)
	hasColsSig := ui.NewSignal(len(initEvalCols) > 0)

	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		if searchable || initCanChart || !deps.empty() {
			ui.Show(func() bool { return (searchable && hasColsSig.Get()) || canChartSig.Get() }, func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
					if searchable {
						in := ui.TextInput(searchSig).Placeholder(t.T(i18n.KeyChatOpenuiSearchTable)).Label("Search table")
						in.Style(openuiSurfaceAttrs(
							ot, ot.inputBG, ot.hairlineDefault, openuiRadiusInput,
							kit.ApplyUIFont(t.UIFont), s.FontSize(ot.captionSize), s.Width(200), s.Padding(4, 8), s.TextColor(ot.bodyInk),
						)...)
						in.OnChange(func() { pageSig.Set(0) })
					}
					ui.Spacer()
					ui.Show(canChartSig, func() {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyChatOpenuiAutoChart),
							Icon:    icons.Swap,
							Variant: kit.ButtonSecondary,
							Compact: true,
							OnClick: func() { chartModeSig.Set(!chartModeSig.Peek()) },
						})
					})
				})
			})
		}

		tableDepth := rc.surfaceDepth
		ui.Dynamic(func() {
			rc.runScopedPassAt(tableKey+"/body", tableDepth, func() {
				cur := node
				if tableNodeMemo != nil {
					cur = tableNodeMemo.Get()
				}
				curNode, cols, colData, colMax, weights, rowCount, showTotals, autoSpec, canChart := evalTableNode(cur)
				if hasCols := len(cols) > 0; hasColsSig.Peek() != hasCols {
					hasColsSig.OwnedWrite().Set(hasCols)
				}
				if canChartSig.Peek() != canChart {
					canChartSig.OwnedWrite().Set(canChart)
				}
				if len(cols) == 0 {
					return
				}
				if chartModeSig.Get() && canChart {
					rc.mountChartSpec(autoSpec.Title, autoSpec)
					return
				}
				pageSize := int(propFloat32(curNode, "pageSize", 0))
				needScrollX := len(cols) > 5
				q := strings.ToLower(strings.TrimSpace(searchSig.Get()))
				st := sortSig.Get()
				indices := make([]int, 0, rowCount)
				for ri := range rowCount {
					if q != "" {
						matched := false
						for ci := range cols {
							if ri < len(colData[ci]) && colData[ci][ri] != nil {
								if strings.Contains(strings.ToLower(toStringJS(colData[ci][ri])), q) {
									matched = true
									break
								}
							}
						}
						if !matched {
							continue
						}
					}
					indices = append(indices, ri)
				}
				if st.col >= 0 && st.col < len(cols) && st.dir != 0 {
					sc := st.col
					sd := st.dir
					slices.SortStableFunc(indices, func(a, b int) int {
						var va, vb any
						if a < len(colData[sc]) {
							va = colData[sc][a]
						}
						if b < len(colData[sc]) {
							vb = colData[sc][b]
						}
						return compareTableCells(va, vb) * sd
					})
				}

				totalFiltered := len(indices)
				pageCount := 1
				pageIndices := indices
				curPage := 0
				if pageSize > 0 && totalFiltered > pageSize {
					pageCount = (totalFiltered + pageSize - 1) / pageSize
					curPage = min(max(pageSig.Get(), 0), pageCount-1)
					start := curPage * pageSize
					end := min(start+pageSize, totalFiltered)
					pageIndices = indices[start:end]
				}

				renderGrid := func() {
					var tableAttrs []s.Attr
					if rc.surfaceDepth > 0 {
						tableAttrs = []s.Attr{
							s.Width(s.Fill),
							s.Radius(openuiRadiusNested),
							s.Background(ot.nestedBG),
							s.Overflow(s.Clip),
						}
					} else {
						tableAttrs = []s.Attr{
							s.Width(s.Fill),
							s.Radius(openuiRadiusCard),
							s.BorderWidth(ot.borderW),
							s.BorderColor(ot.hairlineSubtle),
							s.Overflow(s.Clip),
						}
					}
					if needScrollX {
						tableAttrs = append(tableAttrs, s.MinWidth(s.Percent(100)))
					}
					ui.Column().Role(ui.RoleTable).Label("OpenUI table").Style(tableAttrs...).Children(func() {
						ui.Row().Role(ui.RoleRow).Style(
							s.Width(s.Fill), s.Align(s.Start), s.Padding(7, 10), s.Gap(10),
							s.Background(ot.headerBG), s.BorderWidth(0, 0, ot.borderW, 0), s.BorderColor(ot.hairlineSubtle),
						).Children(func() {
							for ci, c := range cols {
								colIdx := ci
								cellAttrs := []s.Attr{s.Grow(weights[ci]), s.MinWidth(0), s.Overflow(s.Clip)}
								if needScrollX {
									cellAttrs = []s.Attr{s.Grow(weights[ci]), s.MinWidth(88), s.Overflow(s.Clip)}
								}
								sortable := true
								if sv, has := c.Props["sortable"]; has && sv != nil {
									sortable = toBool(sv)
								}
								lbl := propString(c, "label")
								hdrText := lbl
								if st.col == colIdx && st.dir == 1 {
									hdrText += " ↑"
								} else if st.col == colIdx && st.dir == -1 {
									hdrText += " ↓"
								}
								hdr := ui.Box().Role(ui.RoleColumnHeader).Label(lbl).Style(cellAttrs...)
								if sortable {
									hdr.Focusable().Style(s.Cursor(s.CursorPointer))
									hdr.OnClick(func() {
										cur := sortSig.Peek()
										if cur.col != colIdx {
											sortSig.Set(tableSortState{col: colIdx, dir: 1})
										} else if cur.dir == 1 {
											sortSig.Set(tableSortState{col: colIdx, dir: -1})
										} else {
											sortSig.Set(tableSortState{col: -1, dir: 0})
										}
									})
								}
								hdr.Children(func() {
									ui.Text(hdrText).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
								})
							}
						})

						for pos, ri := range pageIndices {
							if !rc.claimRenderNode() {
								break
							}
							rowAttrs := []s.Attr{
								s.Width(s.Fill), s.Align(s.Center), s.Padding(7, 10), s.Gap(10), s.Background(s.Transparent),
							}
							if pos > 0 {
								rowAttrs = append(rowAttrs, s.BorderWidth(ot.borderW, 0, 0, 0), s.BorderColor(ot.hairlineSubtle))
							}
							ui.Row().Role(ui.RoleRow).Style(rowAttrs...).Children(func() {
								for ci, c := range cols {
									cellAttrs := []s.Attr{s.Grow(weights[ci]), s.MinWidth(0), s.Overflow(s.Clip)}
									if needScrollX {
										cellAttrs = []s.Attr{s.Grow(weights[ci]), s.MinWidth(88), s.Overflow(s.Clip)}
									}
									var raw any
									if ri < len(colData[ci]) {
										raw = colData[ci][ri]
									}
									ui.Box().Role(ui.RoleCell).Style(cellAttrs...).Children(func() {
										rc.renderTypedTableCell(c, raw, colMax[ci])
									})
								}
							})
						}

						if showTotals && len(indices) > 0 {
							ui.Row().Role(ui.RoleRow).Style(
								s.Width(s.Fill), s.Align(s.Center), s.Padding(7, 10), s.Gap(10),
								s.Background(ot.headerBG), s.BorderWidth(ot.borderW, 0, 0, 0), s.BorderColor(ot.hairlineSubtle),
							).Children(func() {
								for ci, c := range cols {
									cellAttrs := []s.Attr{s.Grow(weights[ci]), s.MinWidth(0), s.Overflow(s.Clip)}
									if needScrollX {
										cellAttrs = []s.Attr{s.Grow(weights[ci]), s.MinWidth(88), s.Overflow(s.Clip)}
									}
									totalTxt := computeColumnTotalText(t, c, colData[ci], indices, ci == 0)
									ui.Box().Role(ui.RoleCell).Style(cellAttrs...).Children(func() {
										kit.TabularText(totalTxt, ot.sansAttrs(
											ot.uiSize, s.Semibold, ot.strongInk, s.SingleLine(true), s.Ellipsis("\u2026"),
										)...)
									})
								}
							})
						}
					})
				}

				if needScrollX {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(renderGrid)
						ui.Text(t.T(i18n.KeyChatOpenuiScrollMoreCols)).Style(
							ot.sansAttrs(ot.microSize, s.Regular, ot.hintInk, s.TextAlign(s.End), s.Width(s.Fill))...,
						)
					})
				} else {
					renderGrid()
				}

				if pageCount > 1 {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Padding(4, 0)).Children(func() {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyDeclarativePrev),
							Variant: kit.ButtonGhost,
							Compact: true,
							OnClick: func() {
								if p := pageSig.Peek(); p > 0 {
									pageSig.Set(p - 1)
								}
							},
						})
						kit.TabularText(
							t.Tf(i18n.KeyDeclarativePageDD, curPage+1, pageCount),
							ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...,
						)
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyDeclarativeNext),
							Variant: kit.ButtonGhost,
							Compact: true,
							OnClick: func() {
								if p := pageSig.Peek(); p+1 < pageCount {
									pageSig.Set(p + 1)
								}
							},
						})
					})
				}
			})
		})
	})
}

func computeColumnTotalText(t kit.Tokens, col *ComponentNode, data []any, indices []int, isFirst bool) string {
	mode := strings.ToLower(strings.TrimSpace(propString(col, "total")))
	if mode != "sum" && mode != "avg" {
		if isFirst {
			return t.T(i18n.KeyChatOpenuiTotal)
		}
		return ""
	}
	var sum float64
	count := 0
	for _, ri := range indices {
		if ri < len(data) {
			if n, ok := stdNum(data[ri]); ok {
				sum += n
				count++
			}
		}
	}
	if count == 0 {
		return ""
	}
	val := sum
	if mode == "avg" {
		val = sum / float64(count)
	}
	out := formatGroupedNumber(val, 0, 2)
	if u := strings.TrimSpace(propString(col, "unit")); u != "" {
		return out + u
	}
	if strings.EqualFold(strings.TrimSpace(propString(col, "kind")), "progress") {
		return out + "%"
	}
	return out
}

func (rc *renderCtx) renderTypedTableCell(col *ComponentNode, raw any, colMax float64) {
	ot := rc.ot
	if cn, ok := raw.(*ComponentNode); ok && cn != nil {
		rc.renderNodeSafe(cn, "")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(propString(col, "kind")))
	switch kind {
	case "number":
		txt := ""
		if n, ok := stdNum(raw); ok {
			txt = formatGroupedNumber(n, 0, 2)
			if u := propString(col, "unit"); u != "" {
				txt += u
			}
		} else if raw != nil {
			txt = toStringJS(raw)
		}
		kit.TabularText(txt, ot.sansAttrs(ot.uiSize, s.Regular, ot.bodyInk, s.SingleLine(true), s.Ellipsis("\u2026"))...)

	case "bar":
		n := toNumber(raw)
		ratio := 0.0
		if colMax > 0 {
			ratio = min(1.0, max(0.0, math.Abs(n)/colMax))
		}
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(7), s.Radius(3), s.Background(ot.subtleFill), s.Overflow(s.Clip)).Children(func() {
				ui.Box().Style(s.Width(s.Percent(float32(ratio*100))), s.Height(7), s.Radius(3), s.Background(ot.infoInk))
			})
			kit.TabularText(formatGroupedNumber(n, 0, 1), ot.sansAttrs(ot.captionSize, s.Medium, ot.bodyInk)...)
		})

	case "delta":
		txt := concatStringJS(raw)
		tone := kit.BadgeNeutral
		if n, ok := stdNum(raw); ok {
			if n > 0 {
				txt = "+" + formatGroupedNumber(n, 0, 2)
				tone = kit.BadgeSuccess
			} else if n < 0 {
				txt = formatGroupedNumber(n, 0, 2)
				tone = kit.BadgeError
			}
		} else if strings.HasPrefix(strings.TrimSpace(txt), "+") {
			tone = kit.BadgeSuccess
		} else if strings.HasPrefix(strings.TrimSpace(txt), "-") {
			tone = kit.BadgeError
		}
		kit.Badge(kit.BadgeProps{Tokens: rc.t, Text: txt, Tone: tone, Tabular: true}).Style(s.AlignSelf(s.Start))

	case "sparkline":
		var vals []float64
		for _, el := range asAnySlice(raw) {
			if n, ok := stdNum(el); ok {
				vals = append(vals, n)
			}
		}
		if len(vals) >= 2 {
			chart.RenderSparkline(chart.SparklineProps{
				Tokens: rc.t, Values: vals, Width: 64, Height: 18, ShowArea: true,
			})
		}

	case "progress":
		ratio := min(1.0, max(0.0, toNumber(raw)/100.0))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(6), s.Radius(3), s.Background(ot.subtleFill), s.Overflow(s.Clip)).Children(func() {
				ui.Box().Style(s.Width(s.Percent(float32(ratio*100))), s.Height(6), s.Radius(3), s.Background(ot.successInk))
			})
			kit.TabularText(fmt.Sprintf("%.0f%%", ratio*100), ot.sansAttrs(ot.microSize, s.Medium, ot.mutedInk)...)
		})

	case "badge":
		txt := concatStringJS(raw)
		kit.Badge(kit.BadgeProps{Tokens: rc.t, Text: txt, Tone: mapBadgeTone(txt)}).Style(s.AlignSelf(s.Start))

	case "link":
		txt := concatStringJS(raw)
		if safeURL, ok := validateOpenURL(txt); ok {
			lnk := ui.Box().Role(ui.RoleLink).Label(txt).Focusable().Style(s.Cursor(s.CursorPointer))
			lnk.OnClick(func() {
				rc.rt.DispatchAction(&ActionPlan{
					Actions: []ActionStep{{Action: "OpenUrl", Args: []any{safeURL}}},
				}, "", rc.onAction)
			})
			lnk.Children(func() {
				ui.Text(txt).Style(ot.sansAttrs(ot.uiSize, s.Medium, ot.infoInk)...)
			})
			return
		}
		ui.Text(txt).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.bodyInk)...)

	default:
		cell := ""
		if raw != nil {
			cell = toStringJS(raw)
		}
		ui.Text(cell).Style(
			ot.sansAttrs(ot.uiSize, s.Regular, ot.bodyInk, s.FontFeatures(kit.TabularFeature))...,
		)
	}
}

type editableTableWidgetState struct {
	dirty       bool
	draft       []map[string]string
	lastSeedSig string
	resetRev    *ui.Signal[uint64]
}

func (rc *renderCtx) renderEditableTableNode(node *ComponentNode, formName string) {
	name := propString(node, "name")
	wState := getOrCreateWidgetState(rc.rt, rc.widgetKey(node, name), func() *editableTableWidgetState {
		return &editableTableWidgetState{
			resetRev: ui.NewSignal[uint64](0),
		}
	})
	rowsExpr := rc.propExpr(node, "rows")
	colsExpr := rc.propExpr(node, "columns")
	var deps reactiveDeps
	if rowsExpr != nil {
		deps = rc.depsFor(rowsExpr)
	}
	if colsExpr != nil {
		cd := rc.depsFor(colsExpr)
		deps.hasQueryOrMut = deps.hasQueryOrMut || cd.hasQueryOrMut
		for _, v := range cd.vars {
			if !slices.Contains(deps.vars, v) {
				deps.vars = append(deps.vars, v)
			}
		}
	}
	if !deps.empty() {
		stmtID, locals := node.StatementID, node.Locals()
		rc.renderDynamicDeps(deps, func() {
			_ = wState.resetRev.Get()
			colNames := extractStringList(asAnySlice(node.Props["columns"]))
			if colsExpr != nil {
				colNames = extractStringList(asAnySlice(rc.evalLive(colsExpr, stmtID, locals)))
			}
			rawRows := asAnySlice(node.Props["rows"])
			if rowsExpr != nil {
				rawRows = asAnySlice(rc.evalLive(rowsExpr, stmtID, locals))
			}
			rc.renderEditableTableStatic(wState, name, colNames, rawRows, formName)
		})
		return
	}
	scope := rc.nextScope("editable_table")
	tableDepth := rc.surfaceDepth
	colNames := extractStringList(asAnySlice(node.Props["columns"]))
	rawRows := asAnySlice(node.Props["rows"])
	ui.Dynamic(func() {
		rc.runScopedPassAt(scope, tableDepth, func() {
			_ = wState.resetRev.Get()
			rc.renderEditableTableStatic(wState, name, colNames, rawRows, formName)
		})
	})
}

func (rc *renderCtx) renderEditableTableStatic(
	wState *editableTableWidgetState,
	name string,
	colNames []string,
	rawRows []any,
	formName string,
) {
	ot := rc.ot
	t := rc.t
	if len(colNames) == 0 {
		return
	}

	cloneRows := func(src []any) []map[string]string {
		out := make([]map[string]string, 0, len(src))
		for _, el := range src {
			m := make(map[string]string, len(colNames))
			if rm, ok := el.(map[string]any); ok {
				for _, cn := range colNames {
					m[cn] = concatStringJS(rm[cn])
				}
			} else if arr, ok := el.([]any); ok {
				for ci, cn := range colNames {
					if ci < len(arr) {
						m[cn] = concatStringJS(arr[ci])
					} else {
						m[cn] = ""
					}
				}
			}
			out = append(out, m)
		}
		return out
	}

	initial := cloneRows(rawRows)
	toAnyRows := func(rows []map[string]string) []any {
		out := make([]any, len(rows))
		for i, r := range rows {
			cp := make(map[string]any, len(r))
			for k, v := range r {
				cp[k] = v
			}
			out[i] = cp
		}
		return out
	}
	cloneDraft := func(rows []map[string]string) []map[string]string {
		out := make([]map[string]string, len(rows))
		for i, r := range rows {
			cp := make(map[string]string, len(colNames))
			for _, cn := range colNames {
				cp[cn] = r[cn]
			}
			out[i] = cp
		}
		return out
	}

	seedSig := fmt.Sprintf("%v|%v", colNames, initial)
	if wState.lastSeedSig == "" || (!wState.dirty && wState.lastSeedSig != seedSig) {
		wState.draft = cloneDraft(initial)
		wState.lastSeedSig = seedSig
		rc.rt.syncFormFieldQuiet(formName, name, toAnyRows(initial), "editable_table")
	}
	activeRows := wState.draft

	cellSigs := make([][]*ui.Signal[string], len(activeRows))
	for ri, row := range activeRows {
		cellSigs[ri] = make([]*ui.Signal[string], len(colNames))
		for ci, cn := range colNames {
			cellSigs[ri][ci] = ui.NewSignal(row[cn])
		}
	}

	snapshotDraftStrings := func() []map[string]string {
		out := make([]map[string]string, len(cellSigs))
		for ri := range cellSigs {
			m := make(map[string]string, len(colNames))
			for ci, cn := range colNames {
				m[cn] = cellSigs[ri][ci].Peek()
			}
			out[ri] = m
		}
		return out
	}

	ui.Column().Role(ui.RoleTable).Label("EditableTable " + name).Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Padding(8), s.Gap(6))...,
	).Children(func() {
		ui.Row().Role(ui.RoleRow).Style(
			s.Width(s.Fill), s.Padding(6, 8), s.Gap(8), s.Background(ot.headerBG), s.Radius(openuiRadiusControl),
		).Children(func() {
			for _, cn := range colNames {
				ui.Box().Role(ui.RoleColumnHeader).Style(s.Grow(1), s.MinWidth(60)).Children(func() {
					ui.Text(cn).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
				})
			}
		})
		for ri := range cellSigs {
			if !rc.claimRenderNode() {
				break
			}
			rowIdx := ri
			ui.Row().Role(ui.RoleRow).Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
				for ci, cn := range colNames {
					colName := cn
					sig := cellSigs[rowIdx][ci]
					ui.Box().Role(ui.RoleCell).Style(s.Grow(1), s.MinWidth(60)).Children(func() {
						in := ui.TextInput(sig).Label(fmt.Sprintf("%s[%d].%s", name, rowIdx, colName))
						in.Style(openuiSurfaceAttrs(
							ot, ot.inputBG, ot.hairlineDefault, openuiRadiusInput,
							kit.ApplyUIFont(t.UIFont), s.FontSize(ot.captionSize), s.Width(s.Fill), s.Padding(4, 6), s.TextColor(ot.bodyInk),
						)...)
						in.OnChange(func() {
							wState.dirty = true
							if rowIdx < len(wState.draft) {
								wState.draft[rowIdx][colName] = sig.Peek()
							}
						})
					})
				}
			})
		}
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(6), s.Padding(4, 0, 0, 0)).Children(func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyChatOpenuiResetChanges),
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					wState.dirty = false
					wState.draft = cloneDraft(initial)
					wState.lastSeedSig = seedSig
					rc.rt.SetFormField(formName, name, toAnyRows(initial), "editable_table")
					if len(initial) != len(cellSigs) && wState.resetRev != nil {
						wState.resetRev.Set(wState.resetRev.Peek() + 1)
						return
					}
					for ri, row := range initial {
						for ci, cn := range colNames {
							cellSigs[ri][ci].Set(row[cn])
						}
					}
				},
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyChatOpenuiSaveChanges),
				Variant: kit.ButtonPrimary,
				Compact: true,
				OnClick: func() {
					draft := snapshotDraftStrings()
					wState.dirty = false
					wState.draft = draft
					wState.lastSeedSig = seedSig
					rc.rt.SetFormField(formName, name, toAnyRows(draft), "editable_table")
				},
			})
		})
	})
}
