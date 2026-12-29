package openui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type selectOption struct {
	Value       string
	Label       string
	Description string
}

func extractSelectOptions(raw any) []selectOption {
	arr := asAnySlice(raw)
	out := make([]selectOption, 0, len(arr))
	for _, el := range arr {
		switch x := el.(type) {
		case *ComponentNode:
			val := propString(x, "value")
			lbl := propString(x, "label")
			if lbl == "" {
				lbl = val
			}
			out = append(out, selectOption{
				Value:       val,
				Label:       lbl,
				Description: propString(x, "description"),
			})
		case map[string]any:
			val := concatStringJS(x["value"])
			lbl := concatStringJS(x["label"])
			if lbl == "" {
				lbl = val
			}
			out = append(out, selectOption{
				Value:       val,
				Label:       lbl,
				Description: concatStringJS(x["description"]),
			})
		case string:
			out = append(out, selectOption{Value: x, Label: x})
		default:
			if el != nil {
				txt := toStringJS(el)
				out = append(out, selectOption{Value: txt, Label: txt})
			}
		}
	}
	return out
}

func (rc *renderCtx) renderControlNode(node *ComponentNode, formName string) bool {
	switch node.Type {
	case "Slider":
		rc.renderSliderNode(node, formName)
	case "RangeSlider":
		rc.renderRangeSliderNode(node, formName)
	case "NumberInput":
		rc.renderNumberInputNode(node, formName)
	case "Stepper":
		rc.renderStepperNode(node, formName)
	case "DatePicker":
		rc.renderDatePickerNode(node, formName)
	case "DateRangePicker":
		rc.renderDateRangePickerNode(node, formName)
	case "Rating":
		rc.renderRatingNode(node, formName)
	case "ColorPicker":
		rc.renderColorPickerNode(node, formName)
	case "Combobox":
		rc.renderComboboxNode(node, formName)
	case "SegmentedControl":
		rc.renderSegmentedControlNode(node, formName)
	case "RadioGroup":
		rc.renderRadioGroupNode(node, formName)
	case "Choice":
		rc.renderChoiceNode(node, formName)
	case "Chips":
		rc.renderChipsNode(node, formName)
	case "OptionCards":
		rc.renderOptionCardsNode(node, formName)
	case "CheckBoxGroup":
		rc.renderMultiToggleGroupNode(node, formName, false)
	case "SwitchGroup":
		rc.renderMultiToggleGroupNode(node, formName, true)
	case "Pressable":
		rc.renderPressableNode(node, formName)
	case "Icon":
		rc.renderIconNode(node)
	case "IconButton":
		rc.renderIconButtonNode(node, formName)
	default:
		return false
	}
	return true
}

func (rc *renderCtx) renderSliderNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	minV := toNumber(node.Props["min"])
	maxV := toNumber(node.Props["max"])
	if maxV <= minV {
		maxV = minV + 100
	}
	step := toNumber(node.Props["step"])
	if step <= 0 {
		step = 1
	}
	unit := propString(node, "unit")
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	bvar := boundVarName(node.Props["value"])
	conv := func(raw any) float64 {
		if n, ok := stdNum(raw); ok {
			return min(max(n, minV), maxV)
		}
		return minV
	}
	valSig, writeVal := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], conv, func(v float64) {
		rc.rt.syncFormFieldQuiet(formName, name, v, "slider")
	})
	rc.rt.SeedFormField(formName, name, valSig.Peek(), "slider", bvar)

	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			ui.Text(label).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
			kit.TabularText(func() string {
				txt := formatGroupedNumber(valSig.Get(), 0, 2)
				if unit != "" {
					return txt + " " + unit
				}
				return txt
			}, ot.sansAttrs(ot.uiSize, s.Semibold, ot.strongInk)...)
		})
		sl := ui.StepSlider(valSig, minV, maxV, step).Label(label)
		sl.Style(s.Width(s.Fill))
		sl.OnChange(func() {
			v := valSig.Peek()
			rc.rt.SetFormField(formName, name, v, "slider")
			writeVal(v)
		})
	})
}

func (rc *renderCtx) renderRangeSliderNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	minV := toNumber(node.Props["min"])
	maxV := toNumber(node.Props["max"])
	if maxV <= minV {
		maxV = minV + 100
	}
	step := toNumber(node.Props["step"])
	if step <= 0 {
		step = 1
	}
	unit := propString(node, "unit")
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	lowVar := boundVarName(node.Props["low"])
	highVar := boundVarName(node.Props["high"])
	convLow := func(raw any) float64 {
		if n, ok := stdNum(raw); ok {
			return min(max(n, minV), maxV)
		}
		return minV
	}
	convHigh := func(raw any) float64 {
		if n, ok := stdNum(raw); ok {
			return min(max(n, minV), maxV)
		}
		return maxV
	}
	lowSig, writeLow := bindFormPropSignal(rc.rt, formName, name+"_low", node.Props["low"], convLow, func(v float64) {
		rc.rt.syncFormFieldQuiet(formName, name+"_low", v, "range_slider")
	})
	highSig, writeHigh := bindFormPropSignal(rc.rt, formName, name+"_high", node.Props["high"], convHigh, func(v float64) {
		rc.rt.syncFormFieldQuiet(formName, name+"_high", v, "range_slider")
	})
	rc.rt.SeedFormField(formName, name+"_low", lowSig.Peek(), "range_slider", lowVar)
	rc.rt.SeedFormField(formName, name+"_high", highSig.Peek(), "range_slider", highVar)

	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			ui.Text(label).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
			kit.TabularText(func() string {
				lo := formatGroupedNumber(lowSig.Get(), 0, 2)
				hi := formatGroupedNumber(highSig.Get(), 0, 2)
				if unit != "" {
					return lo + " – " + hi + " " + unit
				}
				return lo + " – " + hi
			}, ot.sansAttrs(ot.uiSize, s.Semibold, ot.strongInk)...)
		})
		rs := ui.RangeSlider(lowSig, highSig, minV, maxV, step).Label(label)
		rs.Style(s.Width(s.Fill))
		rs.OnChange(func() {
			lo, hi := lowSig.Peek(), highSig.Peek()
			rc.rt.SetFormField(formName, name+"_low", lo, "range_slider")
			rc.rt.SetFormField(formName, name+"_high", hi, "range_slider")
			writeLow(lo)
			writeHigh(hi)
		})
	})
}

func (rc *renderCtx) renderNumberInputNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	minV := -1e9
	if v, ok := stdNum(node.Props["min"]); ok {
		minV = v
	}
	maxV := 1e9
	if v, ok := stdNum(node.Props["max"]); ok {
		maxV = v
	}
	if maxV < minV {
		maxV = minV
	}
	step := 1.0
	if v, ok := stdNum(node.Props["step"]); ok && v > 0 {
		step = v
	}
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	bvar := boundVarName(node.Props["value"])
	conv := func(raw any) float64 {
		if n, ok := stdNum(raw); ok {
			return min(max(n, minV), maxV)
		}
		if minV > -1e9 {
			return minV
		}
		return 0
	}
	valSig, writeVal := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], conv, func(v float64) {
		rc.rt.syncFormFieldQuiet(formName, name, v, "number_input")
	})
	rc.rt.SeedFormField(formName, name, valSig.Peek(), "number_input", bvar)

	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(6)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		ni := ui.NumberInput(valSig, minV, maxV, step).Label(label)
		ni.Style(s.MaxWidth(s.Percent(100)))
		ni.OnChange(func() {
			v := valSig.Peek()
			rc.rt.SetFormField(formName, name, v, "number_input")
			writeVal(v)
		})
	})
}

func (rc *renderCtx) renderStepperNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	minV := 0.0
	if v, ok := stdNum(node.Props["min"]); ok {
		minV = v
	}
	maxV := 100.0
	if v, ok := stdNum(node.Props["max"]); ok {
		maxV = v
	}
	if maxV < minV {
		maxV = minV
	}
	step := 1.0
	if v, ok := stdNum(node.Props["step"]); ok && v > 0 {
		step = v
	}
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	bvar := boundVarName(node.Props["value"])
	conv := func(raw any) float64 {
		if n, ok := stdNum(raw); ok {
			return min(max(n, minV), maxV)
		}
		return minV
	}
	valSig, writeVal := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], conv, func(v float64) {
		rc.rt.syncFormFieldQuiet(formName, name, v, "stepper")
	})
	rc.rt.SeedFormField(formName, name, valSig.Peek(), "stepper", bvar)

	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(6)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		kit.TabularText(func() string {
			return formatGroupedNumber(valSig.Get(), 0, 2)
		}, ot.sansAttrs(ot.uiSize, s.Semibold, ot.strongInk)...)
		st := ui.Stepper(valSig, minV, maxV, step).Label(label)
		st.OnChange(func() {
			v := valSig.Peek()
			rc.rt.SetFormField(formName, name, v, "stepper")
			writeVal(v)
		})
	})
}

func parseTimeOrNow(raw any) time.Time {
	if pd, err := parseDateInput(raw); err == nil {
		return time.Date(pd.Year, pd.Month, pd.Day, 0, 0, 0, 0, time.UTC)
	}
	n := nowFunc().UTC()
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
}

func (rc *renderCtx) renderDatePickerNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	bvar := boundVarName(node.Props["value"])
	dateSig := ui.NewSignal(parseTimeOrNow(resolveFormPropVal(rc.rt, formName, name, node.Props["value"])))
	if bvar != "" {
		stateSig := rc.rt.Signal(bvar)
		ui.Watch(
			func() string { return concatStringJS(stateSig.Get()) },
			func(v, _ string) {
				if pd, err := parseDateInput(v); err == nil {
					t := time.Date(pd.Year, pd.Month, pd.Day, 0, 0, 0, 0, time.UTC)
					if !dateSig.Peek().Equal(t) {
						dateSig.Set(t)
					}
					rc.rt.syncFormFieldQuiet(formName, name, t.Format("2006-01-02"), "date_picker")
				}
			},
		)
	}
	rc.rt.SeedFormField(formName, name, dateSig.Peek().Format("2006-01-02"), "date_picker", bvar)

	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(6)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		di := ui.DateInput(dateSig).Label(label)
		di.Style(s.MaxWidth(s.Percent(100)))
		di.OnChange(func() {
			iso := dateSig.Peek().Format("2006-01-02")
			rc.rt.SetFormField(formName, name, iso, "date_picker")
			if bvar != "" {
				rc.rt.SetState(bvar, iso)
			}
		})
	})
}

func (rc *renderCtx) renderDateRangePickerNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	startVar := boundVarName(node.Props["start"])
	endVar := boundVarName(node.Props["end"])
	initStart := parseTimeOrNow(resolveFormPropVal(rc.rt, formName, name+"_start", node.Props["start"]))
	initEnd := parseTimeOrNow(resolveFormPropVal(rc.rt, formName, name+"_end", node.Props["end"]))
	if initEnd.Before(initStart) {
		initEnd = initStart
	}
	rangeSig := ui.NewSignal(ui.DateRange{Start: initStart, End: initEnd})
	if startVar != "" || endVar != "" {
		ui.Watch(
			func() string {
				sv := ""
				if startVar != "" {
					sv = concatStringJS(rc.rt.Signal(startVar).Get())
				}
				ev := ""
				if endVar != "" {
					ev = concatStringJS(rc.rt.Signal(endVar).Get())
				}
				return sv + ".." + ev
			},
			func(pair, _ string) {
				l, r, _ := strings.Cut(pair, "..")
				cur := rangeSig.Peek()
				changed := false
				if pd, err := parseDateInput(l); err == nil {
					t := time.Date(pd.Year, pd.Month, pd.Day, 0, 0, 0, 0, time.UTC)
					if !cur.Start.Equal(t) {
						cur.Start = t
						changed = true
					}
				}
				if pd, err := parseDateInput(r); err == nil {
					t := time.Date(pd.Year, pd.Month, pd.Day, 0, 0, 0, 0, time.UTC)
					if !cur.End.Equal(t) {
						cur.End = t
						changed = true
					}
				}
				if changed {
					rangeSig.Set(cur)
				}
				rc.rt.syncFormFieldQuiet(formName, name+"_start", cur.Start.Format("2006-01-02"), "date_range")
				rc.rt.syncFormFieldQuiet(formName, name+"_end", cur.End.Format("2006-01-02"), "date_range")
			},
		)
	}
	rc.rt.SeedFormField(formName, name+"_start", initStart.Format("2006-01-02"), "date_range", startVar)
	rc.rt.SeedFormField(formName, name+"_end", initEnd.Format("2006-01-02"), "date_range", endVar)

	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(6)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		dr := ui.DateRangeInput(rangeSig).Label(label)
		dr.Style(s.MaxWidth(s.Percent(100)))
		dr.OnChange(func() {
			cur := rangeSig.Peek()
			st := cur.Start.Format("2006-01-02")
			en := cur.End.Format("2006-01-02")
			rc.rt.SetFormField(formName, name+"_start", st, "date_range")
			rc.rt.SetFormField(formName, name+"_end", en, "date_range")
			if startVar != "" {
				rc.rt.SetState(startVar, st)
			}
			if endVar != "" {
				rc.rt.SetState(endVar, en)
			}
		})
	})
}

func (rc *renderCtx) renderRatingNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	maxStars := int(propFloat32(node, "max", 5))
	if maxStars < 1 {
		maxStars = 5
	}
	if maxStars > 10 {
		maxStars = 10
	}
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	bvar := boundVarName(node.Props["value"])
	conv := func(raw any) int {
		if n, ok := stdNum(raw); ok {
			return min(max(int(math.Round(n)), 0), maxStars)
		}
		return 0
	}
	valSig, _ := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], conv, func(v int) {
		rc.rt.syncFormFieldQuiet(formName, name, float64(v), "rating")
	})
	rc.rt.SeedFormField(formName, name, float64(valSig.Peek()), "rating", bvar)

	ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		rtEl := ui.Rating(valSig, maxStars).Label(label)
		rtEl.OnChange(func() {
			v := float64(valSig.Peek())
			rc.rt.SetFormField(formName, name, v, "rating")
			if bvar != "" {
				rc.rt.SetState(bvar, v)
			}
		})
	})
}

func colorFromTokenString(raw string, fallback theme.RGBA) s.Color {
	if ch, ok := parseColorChannels(raw); ok {
		return kit.Color(theme.RGBA{R: uint8(ch[0]), G: uint8(ch[1]), B: uint8(ch[2]), A: 255})
	}
	return kit.Color(fallback)
}

func colorToHexToken(c s.Color) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

func (rc *renderCtx) renderColorPickerNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	bvar := boundVarName(node.Props["value"])
	fallback := ot.t.Palette.UIAccentFill()
	initColor := colorFromTokenString(concatStringJS(resolveFormPropVal(rc.rt, formName, name, node.Props["value"])), fallback)
	colSig := ui.NewSignal(initColor)
	if bvar != "" {
		stateSig := rc.rt.Signal(bvar)
		ui.Watch(
			func() string { return concatStringJS(stateSig.Get()) },
			func(v, _ string) {
				next := colorFromTokenString(v, fallback)
				if colSig.Peek() != next {
					colSig.Set(next)
				}
				rc.rt.syncFormFieldQuiet(formName, name, colorToHexToken(next), "color_picker")
			},
		)
	}
	rc.rt.SeedFormField(formName, name, colorToHexToken(initColor), "color_picker", bvar)

	ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(6)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(func() {
			cp := ui.ColorPicker(colSig).Label(label)
			cp.OnChange(func() {
				hexStr := colorToHexToken(colSig.Peek())
				rc.rt.SetFormField(formName, name, hexStr, "color_picker")
				if bvar != "" {
					rc.rt.SetState(bvar, hexStr)
				}
			})
		})
	})
}

func (rc *renderCtx) renderComboboxNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	bvar := boundVarName(node.Props["value"])

	renderWithOpts := func(opts []selectOption) {
		labelToVal := make(map[string]string, len(opts))
		valToLabel := make(map[string]string, len(opts))
		labels := make([]string, len(opts))
		for i, o := range opts {
			labels[i] = o.Label
			labelToVal[o.Label] = o.Value
			valToLabel[o.Value] = o.Label
		}
		toDisplay := func(raw any) string {
			v := concatStringJS(raw)
			if lbl, ok := valToLabel[v]; ok {
				return lbl
			}
			return v
		}
		selSig, _ := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], toDisplay, func(lbl string) {
			val := lbl
			if mapped, ok := labelToVal[lbl]; ok {
				val = mapped
			}
			rc.rt.syncFormFieldQuiet(formName, name, val, "combobox")
		})
		initVal := selSig.Peek()
		if mapped, ok := labelToVal[initVal]; ok {
			initVal = mapped
		}
		rc.rt.SeedFormField(formName, name, initVal, "combobox", bvar)

		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			if lbl := propString(node, "label"); lbl != "" {
				ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
			}
			cb := ui.Combobox(selSig, labels)
			cb.Label(name)
			if ph := propString(node, "placeholder"); ph != "" {
				cb.Placeholder(ph)
			}
			cb.OnChange(func() {
				chosen := selSig.Peek()
				val := chosen
				if mapped, ok := labelToVal[chosen]; ok {
					val = mapped
				}
				rc.rt.SetFormField(formName, name, val, "combobox")
				if bvar != "" {
					rc.rt.SetState(bvar, val)
				}
			})
		})
	}
	if itemsExpr := rc.propExpr(node, "items"); itemsExpr != nil {
		if deps := rc.depsFor(itemsExpr); !deps.empty() {
			stmtID, locals := node.StatementID, node.Locals()
			rc.renderDynamicDeps(deps, func() {
				renderWithOpts(extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals)))
			})
			return
		}
	}
	renderWithOpts(extractSelectOptions(node.Props["items"]))
}

func (rc *renderCtx) renderSegmentedControlNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	itemsExpr := rc.propExpr(node, "items")
	var itemsDeps reactiveDeps
	if itemsExpr != nil {
		itemsDeps = rc.depsFor(itemsExpr)
	}
	opts := extractSelectOptions(node.Props["items"])
	if len(opts) == 0 && itemsDeps.empty() {
		return
	}
	conv := func(raw any) string {
		if v := concatStringJS(raw); v != "" {
			return v
		}
		if len(opts) > 0 {
			return opts[0].Value
		}
		return ""
	}
	bvar := boundVarName(node.Props["value"])
	var curSig *ui.Signal[string]
	var writeCur func(string)
	if name != "" {
		curSig, writeCur = bindFormPropSignal(rc.rt, formName, name, node.Props["value"], conv, func(v string) {
			rc.rt.syncFormFieldQuiet(formName, name, v, "segmented_control")
		})
		rc.rt.SeedFormField(formName, name, curSig.Peek(), "segmented_control", bvar)
	} else if bvar != "" {
		curSig, writeCur = bindPropSignal(rc.rt, node.Props["value"], conv)
	} else {
		curSig = getOrCreateWidgetState(rc.rt, rc.widgetKey(node, "seg"), func() *ui.Signal[string] {
			return ui.NewSignal(conv(resolveBoundVal(rc.rt, node.Props["value"])))
		})
		writeCur = func(string) {}
	}
	groupLabel := "Segmented"
	if name != "" {
		groupLabel = "Segmented " + name
	}
	renderSegs := func(list []selectOption) {
		if len(list) == 0 {
			return
		}
		if curSig.Peek() == "" {
			curSig.OwnedWrite().Set(list[0].Value)
			if name != "" {
				rc.rt.syncFormFieldQuiet(formName, name, list[0].Value, "segmented_control")
			}
		}
		ui.Row().Role(ui.RoleGroup).Label(groupLabel).Style(
			openuiSurfaceAttrs(
				ot, ot.subtleFill, ot.hairlineSubtle, openuiRadiusControl,
				s.AlignSelf(s.Start), s.Padding(2), s.Gap(2), s.Wrap(true),
			)...,
		).Children(func() {
			for _, opt := range list {
				if !rc.claimRenderNode() {
					break
				}
				val, lbl := opt.Value, opt.Label
				rc.renderChoiceChip(lbl, lbl, func() bool { return curSig.Get() == val }, func() {
					curSig.Set(val)
					if name != "" {
						rc.rt.SetFormField(formName, name, val, "segmented_control")
					}
					writeCur(val)
				})
			}
		})
	}
	if !itemsDeps.empty() {
		stmtID, locals := node.StatementID, node.Locals()
		rc.renderDynamicDeps(itemsDeps, func() {
			renderSegs(extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals)))
		})
		return
	}
	renderSegs(opts)
}

func (rc *renderCtx) renderRadioGroupNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	opts := extractSelectOptions(node.Props["items"])
	allowDeselect := toBool(node.Props["allowDeselect"])
	bvar := boundVarName(node.Props["value"])
	curSig, writeCur := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], concatStringJS, func(v string) {
		rc.rt.syncFormFieldQuiet(formName, name, v, "radio_group")
	})
	rc.rt.SeedFormField(formName, name, curSig.Peek(), "radio_group", bvar)

	renderOptions := func(opts []selectOption) {
		for _, opt := range opts {
			if !rc.claimRenderNode() {
				break
			}
			val, lbl, desc := opt.Value, opt.Label, opt.Description
			row := ui.Row().Role(ui.RoleRadio).Label(lbl).Focusable().Style(
				s.Width(s.Fill),
				s.Align(s.Start),
				s.Gap(8),
				s.Padding(6, 8),
				s.Radius(openuiRadiusControl),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(ot.hoverBG)),
				ot.focusRingAttr(),
			)
			row.OnClick(func() {
				next := val
				if allowDeselect && curSig.Peek() == val {
					next = ""
				}
				curSig.Set(next)
				rc.rt.SetFormField(formName, name, next, "radio_group")
				writeCur(next)
			})
			row.Children(func() {
				ui.Box().Style(
					s.Size(16),
					s.Radius(8),
					s.Margin(2, 0, 0, 0),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.BorderWidth(1.5),
					s.Dynamic(func() s.Attr {
						if curSig.Get() == val {
							return s.Of(s.BorderColor(ot.primaryFill), s.Background(ot.primaryFill))
						}
						return s.Of(s.BorderColor(ot.mutedInk.Alpha(0.55)), s.Background(ot.inputBG))
					}),
				).Children(func() {
					ui.Show(func() bool { return curSig.Get() == val }, func() {
						ui.Box().Style(s.Size(6), s.Radius(3), s.Background(ot.primaryOnFill))
					})
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(lbl).Style(ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...)
					if desc != "" {
						ui.Text(desc).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
					}
				})
			})
		}
	}

	ui.Column().Role(ui.RoleGroup).Label("RadioGroup "+name).Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		if itemsExpr := rc.propExpr(node, "items"); itemsExpr != nil {
			if deps := rc.depsFor(itemsExpr); !deps.empty() {
				stmtID, locals := node.StatementID, node.Locals()
				rc.renderDynamicDeps(deps, func() {
					renderOptions(extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals)))
				})
				return
			}
		}
		renderOptions(opts)
	})
}

func (rc *renderCtx) renderChoiceNode(node *ComponentNode, formName string) {
	ot := rc.ot
	t := rc.t
	name := propString(node, "name")
	opts := extractSelectOptions(node.Props["items"])
	allowDeselect := toBool(node.Props["allowDeselect"])
	showNote := toBool(node.Props["note"])
	bvar := boundVarName(node.Props["value"])
	curSig, writeCur := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], concatStringJS, func(v string) {
		rc.rt.syncFormFieldQuiet(formName, name, v, "choice")
	})
	rc.rt.SeedFormField(formName, name, curSig.Peek(), "choice", bvar)
	type choiceWidgetState struct {
		collapsedSig *ui.Signal[bool]
		noteSig      *ui.Signal[string]
	}
	choiceKey := rc.widgetKey(node, name)
	chState := getOrCreateWidgetState(rc.rt, choiceKey, func() *choiceWidgetState {
		initNote := ""
		if existing, ok := rc.rt.ExistingFormFieldValue(formName, name+"_note"); ok {
			initNote = concatStringJS(existing)
		}
		return &choiceWidgetState{
			collapsedSig: ui.NewSignal(false),
			noteSig:      ui.NewSignal(initNote),
		}
	})
	collapsedSig := chState.collapsedSig
	noteSig := chState.noteSig
	itemsExpr := rc.propExpr(node, "items")
	itemsDeps := rc.depsFor(itemsExpr)
	stmtID, locals := node.StatementID, node.Locals()
	currentOpts := func() []selectOption {
		if itemsExpr != nil && !itemsDeps.empty() {
			rc.trackDeps(itemsDeps)
			return extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals))
		}
		return opts
	}

	labelFor := func(v string) string {
		for _, o := range currentOpts() {
			if o.Value == v {
				return o.Label
			}
		}
		return v
	}

	renderChoiceItems := func(list []selectOption) {
		for _, opt := range list {
			if !rc.claimRenderNode() {
				break
			}
			val, lbl, desc := opt.Value, opt.Label, opt.Description
			card := ui.Row().Role(ui.RoleButton).Label(lbl).Focusable().Style(
				s.Width(s.Fill),
				s.Align(s.Start),
				s.Padding(8, 10),
				s.Gap(8),
				s.Radius(openuiRadiusControl),
				s.BorderWidth(ot.borderW),
				s.Cursor(s.CursorPointer),
				ot.focusRingAttr(),
				s.Dynamic(func() s.Attr {
					if curSig.Get() == val {
						return s.Of(s.Background(ot.primaryFill), s.BorderColor(ot.primaryFill), s.TextColor(ot.primaryOnFill))
					}
					return s.Of(
						s.Background(ot.secondaryFill),
						s.BorderColor(ot.hairlineSubtle),
						s.TextColor(ot.bodyInk),
						s.Hover(s.Background(ot.secondaryHover)),
					)
				}),
			)
			card.OnClick(func() {
				next := val
				if allowDeselect && curSig.Peek() == val {
					next = ""
				}
				curSig.Set(next)
				rc.rt.SetFormField(formName, name, next, "choice")
				writeCur(next)
				if next != "" && !showNote {
					collapsedSig.Set(true)
				}
			})
			card.Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(lbl).Style(s.FontSize(ot.uiSize), s.FontWeight(s.Medium))
					if desc != "" {
						ui.Text(desc).Style(s.FontSize(ot.captionSize), s.Opacity(0.8))
					}
				})
			})
		}
	}

	choiceDepth := rc.surfaceDepth + 1
	ui.Column().Role(ui.RoleGroup).Label("Choice " + name).Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Padding(10), s.Gap(8))...,
	).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.bodySize, s.Semibold, ot.strongInk)...)
		}
		choiceCollapsedScope := choiceKey + "/collapsed"
		choiceExpandedScope := choiceKey + "/expanded"
		ui.Show(func() bool { return collapsedSig.Get() && curSig.Get() != "" }, func() {
			rc.runScopedPassAt(choiceCollapsedScope, choiceDepth, func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Box().Style(s.TextColor(ot.successInk)).Children(func() {
							icons.Render(icons.CheckCircle, 14)
						})
						ui.Text(func() string { return labelFor(curSig.Get()) }).Style(
							ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...,
						)
					})
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyChatOpenuiChangeChoice),
						Variant: kit.ButtonGhost,
						Compact: true,
						OnClick: func() { collapsedSig.Set(false) },
					})
				})
			})
		}, func() {
			rc.runScopedPassAt(choiceExpandedScope, choiceDepth, func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					if itemsExpr != nil && !itemsDeps.empty() {
						rc.renderDynamicDeps(itemsDeps, func() {
							renderChoiceItems(extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals)))
						})
						return
					}
					renderChoiceItems(opts)
				})
			})
		})
		if showNote {
			in := ui.TextInput(noteSig).Placeholder(t.T(i18n.KeyChatOpenuiAddNote)).Label(name + " note")
			in.Style(openuiSurfaceAttrs(
				ot, ot.inputBG, ot.hairlineDefault, openuiRadiusInput,
				kit.ApplyUIFont(t.UIFont), s.FontSize(ot.captionSize), s.Width(s.Fill), s.Padding(5, 8), s.TextColor(ot.bodyInk),
			)...)
			in.OnChange(func() {
				rc.rt.SetFormField(formName, name+"_note", noteSig.Peek(), "choice_note")
			})
		}
	})
}

func extractMultiValues(raw any) []string {
	switch x := raw.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, el := range x {
			if el != nil {
				out = append(out, toStringJS(el))
			}
		}
		return out
	case string:
		if x == "" {
			return nil
		}
		return []string{x}
	}
	return nil
}

func stringsToAnySlice(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

func (rc *renderCtx) renderChipsNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	opts := extractSelectOptions(node.Props["items"])
	multi := toBool(node.Props["multi"])
	bvar := boundVarName(node.Props["value"])

	itemsExpr := rc.propExpr(node, "items")
	itemsDeps := rc.depsFor(itemsExpr)
	stmtID, locals := node.StatementID, node.Locals()
	renderChipsList := func(renderOne func(opt selectOption)) {
		if itemsExpr != nil && !itemsDeps.empty() {
			rc.renderDynamicDeps(itemsDeps, func() {
				for _, opt := range extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals)) {
					renderOne(opt)
				}
			})
			return
		}
		for _, opt := range opts {
			renderOne(opt)
		}
	}

	if !multi {
		curSig, writeCur := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], concatStringJS, func(v string) {
			rc.rt.syncFormFieldQuiet(formName, name, v, "chips")
		})
		rc.rt.SeedFormField(formName, name, curSig.Peek(), "chips", bvar)
		renderSingle := func(opt selectOption) {
			val, optLbl := opt.Value, opt.Label
			rc.renderChoiceChip(optLbl, optLbl, func() bool { return curSig.Get() == val }, func() {
				curSig.Set(val)
				rc.rt.SetFormField(formName, name, val, "chips")
				writeCur(val)
			})
		}
		lbl := propString(node, "label")
		if lbl == "" {
			ui.Row().Style(s.Wrap(true), s.Gap(4)).Children(func() {
				renderChipsList(renderSingle)
			})
			return
		}
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(4)).Children(func() {
				renderChipsList(renderSingle)
			})
		})
		return
	}

	selectedSig := ui.NewSignalFunc(extractMultiValues(resolveFormPropVal(rc.rt, formName, name, node.Props["value"])), nil)
	if bvar != "" {
		stateSig := rc.rt.Signal(bvar)
		ui.WatchFunc(
			func() []string { return extractMultiValues(stateSig.Get()) },
			func(v, _ []string) {
				if !slices.Equal(selectedSig.Peek(), v) {
					selectedSig.Set(v)
				}
				rc.rt.syncFormFieldQuiet(formName, name, stringsToAnySlice(v), "chips")
			},
			slices.Equal,
		)
	}
	rc.rt.SeedFormField(formName, name, stringsToAnySlice(selectedSig.Peek()), "chips", bvar)

	renderMultiChipsRow := func(fill bool) {
		rowAttrs := []s.Attr{s.Wrap(true), s.Gap(4)}
		if fill {
			rowAttrs = append(rowAttrs, s.Width(s.Fill))
		}
		ui.Row().Style(rowAttrs...).Children(func() {
			renderChipsList(func(opt selectOption) {
				val, optLbl := opt.Value, opt.Label
				rc.renderChoiceChip(optLbl, optLbl, func() bool { return slices.Contains(selectedSig.Get(), val) }, func() {
					cur := slices.Clone(selectedSig.Peek())
					if idx := slices.Index(cur, val); idx >= 0 {
						cur = slices.Delete(cur, idx, idx+1)
					} else {
						cur = append(cur, val)
					}
					selectedSig.Set(cur)
					anyVals := stringsToAnySlice(cur)
					rc.rt.SetFormField(formName, name, anyVals, "chips")
					if bvar != "" {
						rc.rt.SetState(bvar, anyVals)
					}
				})
			})
		})
	}
	if lbl := propString(node, "label"); lbl == "" {
		renderMultiChipsRow(false)
		return
	} else {
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
			renderMultiChipsRow(true)
		})
	}
}

func (rc *renderCtx) renderOptionCardsNode(node *ComponentNode, formName string) {
	ot := rc.ot
	name := propString(node, "name")
	opts := extractSelectOptions(node.Props["items"])
	multi := toBool(node.Props["multi"])
	bvar := boundVarName(node.Props["value"])

	selectedSig := ui.NewSignalFunc(extractMultiValues(resolveFormPropVal(rc.rt, formName, name, node.Props["value"])), nil)
	if bvar != "" {
		stateSig := rc.rt.Signal(bvar)
		ui.WatchFunc(
			func() []string { return extractMultiValues(stateSig.Get()) },
			func(v, _ []string) {
				if !slices.Equal(selectedSig.Peek(), v) {
					selectedSig.Set(v)
				}
				if multi {
					rc.rt.syncFormFieldQuiet(formName, name, stringsToAnySlice(v), "option_cards")
				} else {
					first := ""
					if len(v) > 0 {
						first = v[0]
					}
					rc.rt.syncFormFieldQuiet(formName, name, first, "option_cards")
				}
			},
			slices.Equal,
		)
	}
	if multi {
		rc.rt.SeedFormField(formName, name, stringsToAnySlice(selectedSig.Peek()), "option_cards", bvar)
	} else {
		first := ""
		if cur := selectedSig.Peek(); len(cur) > 0 {
			first = cur[0]
		}
		rc.rt.SeedFormField(formName, name, first, "option_cards", bvar)
	}

	renderCards := func(list []selectOption) {
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(8)).Children(func() {
			for _, opt := range list {
				if !rc.claimRenderNode() {
					break
				}
				val, lbl, desc := opt.Value, opt.Label, opt.Description
				card := ui.Column().Role(ui.RoleButton).Label(lbl).Focusable().Style(
					s.Grow(1),
					s.MinWidth(140),
					s.Padding(10, 12),
					s.Gap(3),
					s.Radius(openuiRadiusCard),
					s.BorderWidth(ot.borderW),
					s.Cursor(s.CursorPointer),
					ot.focusRingAttr(),
					s.Dynamic(func() s.Attr {
						if slices.Contains(selectedSig.Get(), val) {
							return s.Of(s.Background(ot.primaryFill), s.BorderColor(ot.primaryFill), s.TextColor(ot.primaryOnFill))
						}
						return s.Of(
							s.Background(ot.cardBG),
							s.BorderColor(ot.hairlineSubtle),
							s.TextColor(ot.bodyInk),
							s.Hover(s.Background(ot.hoverBG)),
						)
					}),
				)
				card.OnClick(func() {
					var next []string
					if multi {
						next = slices.Clone(selectedSig.Peek())
						if idx := slices.Index(next, val); idx >= 0 {
							next = slices.Delete(next, idx, idx+1)
						} else {
							next = append(next, val)
						}
						selectedSig.Set(next)
						anyVals := stringsToAnySlice(next)
						rc.rt.SetFormField(formName, name, anyVals, "option_cards")
						if bvar != "" {
							rc.rt.SetState(bvar, anyVals)
						}
					} else {
						selectedSig.Set([]string{val})
						rc.rt.SetFormField(formName, name, val, "option_cards")
						if bvar != "" {
							rc.rt.SetState(bvar, val)
						}
					}
				})
				card.Children(func() {
					ui.Text(lbl).Style(s.FontSize(ot.uiSize), s.FontWeight(s.Semibold))
					if desc != "" {
						ui.Text(desc).Style(s.FontSize(ot.captionSize), s.Opacity(0.8))
					}
				})
			}
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		if itemsExpr := rc.propExpr(node, "items"); itemsExpr != nil {
			if deps := rc.depsFor(itemsExpr); !deps.empty() {
				stmtID, locals := node.StatementID, node.Locals()
				rc.renderDynamicDeps(deps, func() {
					renderCards(extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals)))
				})
				return
			}
		}
		renderCards(opts)
	})
}

func (rc *renderCtx) renderMultiToggleGroupNode(node *ComponentNode, formName string, asSwitch bool) {
	ot := rc.ot
	name := propString(node, "name")
	opts := extractSelectOptions(node.Props["items"])
	bvar := boundVarName(node.Props["value"])
	compType := "checkbox_group"
	if asSwitch {
		compType = "switch_group"
	}
	selectedSig := ui.NewSignalFunc(extractMultiValues(resolveFormPropVal(rc.rt, formName, name, node.Props["value"])), nil)
	if bvar != "" {
		stateSig := rc.rt.Signal(bvar)
		ui.WatchFunc(
			func() []string { return extractMultiValues(stateSig.Get()) },
			func(v, _ []string) {
				if !slices.Equal(selectedSig.Peek(), v) {
					selectedSig.Set(v)
				}
				rc.rt.syncFormFieldQuiet(formName, name, stringsToAnySlice(v), compType)
			},
			slices.Equal,
		)
	}
	rc.rt.SeedFormField(formName, name, stringsToAnySlice(selectedSig.Peek()), compType, bvar)

	renderItems := func(list []selectOption) {
		for _, opt := range list {
			if !rc.claimRenderNode() {
				break
			}
			val, lbl := opt.Value, opt.Label
			role := ui.RoleCheckBox
			if asSwitch {
				role = ui.RoleSwitch
			}
			row := ui.Row().Role(role).Label(lbl).Focusable().Style(
				s.Align(s.Center),
				s.AlignSelf(s.Start),
				s.MinHeight(26),
				s.Gap(8),
				s.Padding(2, 4),
				s.Radius(openuiRadiusControl),
				s.Cursor(s.CursorPointer),
				ot.focusRingAttr(),
			)
			row.OnClick(func() {
				cur := slices.Clone(selectedSig.Peek())
				if idx := slices.Index(cur, val); idx >= 0 {
					cur = slices.Delete(cur, idx, idx+1)
				} else {
					cur = append(cur, val)
				}
				selectedSig.Set(cur)
				anyVals := stringsToAnySlice(cur)
				rc.rt.SetFormField(formName, name, anyVals, compType)
				if bvar != "" {
					rc.rt.SetState(bvar, anyVals)
				}
			})
			row.Children(func() {
				if asSwitch {
					ui.Box().Style(
						s.Width(32), s.Height(18), s.Radius(9), s.NoShrink(true), s.BorderWidth(ot.borderW),
						s.Dynamic(func() s.Attr {
							if slices.Contains(selectedSig.Get(), val) {
								return s.Of(s.Background(ot.primaryFill), s.BorderColor(ot.primaryFill))
							}
							return s.Of(s.Background(ot.secondaryFill), s.BorderColor(ot.hairlineDefault))
						}),
					).Children(func() {
						ui.Box().Style(
							s.Position(s.Absolute), s.Top(2), s.Size(12), s.Radius(6),
							s.Dynamic(func() s.Attr {
								if slices.Contains(selectedSig.Get(), val) {
									return s.Of(s.Left(16), s.Background(ot.primaryOnFill))
								}
								return s.Of(s.Left(2), s.Background(ot.mutedInk))
							}),
						)
					})
				} else {
					ui.Box().Style(
						s.Size(16), s.Radius(kit.RadiusXS), s.Align(s.Center), s.Justify(s.Center),
						s.NoShrink(true), s.BorderWidth(1.5),
						s.Dynamic(func() s.Attr {
							if slices.Contains(selectedSig.Get(), val) {
								return s.Of(s.Background(ot.primaryFill), s.BorderColor(ot.primaryFill), s.TextColor(ot.primaryOnFill))
							}
							return s.Of(s.Background(ot.inputBG), s.BorderColor(ot.mutedInk.Alpha(0.55)), s.TextColor(s.Transparent))
						}),
					).Children(func() {
						ui.Show(func() bool { return slices.Contains(selectedSig.Get(), val) }, func() {
							icons.Render(icons.Check, 11)
						})
					})
				}
				ui.Text(lbl).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.bodyInk)...)
			})
		}
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		if itemsExpr := rc.propExpr(node, "items"); itemsExpr != nil {
			if deps := rc.depsFor(itemsExpr); !deps.empty() {
				stmtID, locals := node.StatementID, node.Locals()
				rc.renderDynamicDeps(deps, func() {
					renderItems(extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals)))
				})
				return
			}
		}
		renderItems(opts)
	})
}

func (rc *renderCtx) pressableSingleChildType(node *ComponentNode) string {
	if children := toNodeSlice(node.Props["children"]); len(children) == 1 && children[0] != nil {
		return children[0].Type
	}
	chExpr := unwrapRefToArray(rc.doc, rc.propExpr(node, "children"))
	if arr, ok := chExpr.(*ArrayExpr); ok && len(arr.Elements) == 1 {
		if call, ok := arr.Elements[0].(*CallExpr); ok && !call.IsFunc {
			return call.Name
		}
	}
	return ""
}

func (rc *renderCtx) renderPressableNode(node *ComponentNode, formName string) {
	ot := rc.ot
	staticSel := toBool(resolveBoundVal(rc.rt, node.Props["selected"]))
	selBvar := boundVarName(node.Props["selected"])
	selExpr := rc.propExpr(node, "selected")
	selDeps := rc.depsFor(selExpr)
	stmtID, locals := node.StatementID, node.Locals()
	isSelected := func() bool {
		if selBvar != "" {
			return toBool(rc.rt.Signal(selBvar).Get())
		}
		if selExpr != nil && !selDeps.empty() {
			rc.trackDeps(selDeps)
			return toBool(rc.evalLive(selExpr, stmtID, locals))
		}
		return staticSel
	}
	label := propString(node, "label")
	if label == "" {
		label = "Pressable"
	}
	variant := strings.ToLower(strings.TrimSpace(propString(node, "variant")))
	singleType := rc.pressableSingleChildType(node)
	unwrapCard := variant != "plain" && singleType == "Card"
	passthroughTile := variant != "plain" && (singleType == "KPI" || singleType == "Stat" || singleType == "Metric" || singleType == "Goal")
	nested := rc.surfaceDepth > 0
	rad := openuiRadiusCard
	if nested {
		rad = openuiRadiusNested
	}

	var styleAttrs []s.Attr
	switch {
	case variant == "plain":
		styleAttrs = []s.Attr{
			s.Radius(rad),
			s.Width(s.Fill),
			s.Cursor(s.CursorPointer),
			s.Pressed(s.Scale(0.99)),
			kit.ButtonPressMotion(),
			ot.focusRingAttr(),
			s.Dynamic(func() s.Attr {
				if isSelected() {
					return s.Background(ot.subtleFill)
				}
				return s.Of(s.Background(s.Transparent), s.Hover(s.Background(ot.hoverBG)))
			}),
		}
	case passthroughTile:
		styleAttrs = []s.Attr{
			s.Radius(rad),
			s.BorderWidth(ot.borderW),
			s.Width(s.Fill),
			s.Cursor(s.CursorPointer),
			s.Pressed(s.Scale(0.99)),
			kit.ButtonPressMotion(),
			ot.focusRingAttr(),
			s.Dynamic(func() s.Attr {
				if isSelected() {
					return s.BorderColor(ot.primaryFill)
				}
				return s.Of(s.BorderColor(s.Transparent), s.Hover(s.BorderColor(ot.hairlineDefault)))
			}),
		}
	default:
		restBG := ot.cardBG
		restBorder := ot.hairlineSubtle
		if nested {
			restBG = ot.nestedBG
			restBorder = s.Transparent
		}
		styleAttrs = []s.Attr{
			s.Radius(rad),
			s.BorderWidth(ot.borderW),
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Cursor(s.CursorPointer),
			s.Pressed(s.Scale(0.99)),
			kit.ButtonPressMotion(),
			ot.focusRingAttr(),
			s.Dynamic(func() s.Attr {
				if isSelected() {
					return s.Of(s.Background(ot.subtleFill), s.BorderColor(ot.primaryFill))
				}
				return s.Of(
					s.Background(restBG),
					s.BorderColor(restBorder),
					s.Hover(s.Background(ot.hoverBG), s.BorderColor(ot.hairlineDefault)),
				)
			}),
		}
	}

	el := ui.Box().Role(ui.RoleButton).Label(label).Focusable().Style(styleAttrs...)
	el.OnClick(func() {
		if plan, ok := node.Props["action"].(*ActionPlan); ok && plan != nil {
			if planRequiresValidation(plan) && !rc.rt.ValidateForm(formName) {
				return
			}
			rc.rt.DispatchAction(plan, formName, rc.onAction)
		}
	})
	el.Children(func() {
		switch {
		case unwrapCard:
			prevSuppress := rc.suppressCardFrame
			prevBump := rc.suppressCardBump
			rc.suppressCardFrame = true
			rc.suppressCardBump = true
			defer func() {
				rc.suppressCardFrame = prevSuppress
				rc.suppressCardBump = prevBump
			}()
			rc.renderChildrenProp(node, "children", formName, false)
		case variant == "plain" || passthroughTile:
			rc.renderChildrenProp(node, "children", formName, false)
		default:
			rc.withSurfaceDepth(rc.surfaceDepth+1, func() {
				rc.renderChildrenProp(node, "children", formName, false)
			})
		}
	})
}

func (rc *renderCtx) toneColor(tone string) s.Color {
	ot := rc.ot
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case "success", "green":
		return ot.successInk
	case "warning", "amber", "yellow":
		return ot.warnInk
	case "error", "danger", "red":
		return ot.errorInk
	case "accent", "info", "blue":
		return ot.infoInk
	case "muted", "gray":
		return ot.mutedInk
	default:
		return ot.bodyInk
	}
}

func resolveOpenUIIconName(raw string) string {
	name := strings.TrimSpace(raw)
	switch strings.ToLower(name) {
	case "alert", "warn", "warning", "alert-triangle":
		return icons.AlertTriangle
	case "ok", "success":
		return icons.Check
	case "fail", "x":
		return icons.Close
	case "bot":
		return icons.Agent
	case "code":
		return icons.FileCode
	default:
		return name
	}
}

func (rc *renderCtx) renderIconNode(node *ComponentNode) {
	name := resolveOpenUIIconName(propString(node, "name"))
	size := propFloat32(node, "size", 16)
	col := rc.toneColor(propString(node, "tone"))
	ui.Box().Style(s.TextColor(col), s.NoShrink(true)).Children(func() {
		icons.Render(name, size)
	})
}

func (rc *renderCtx) renderIconButtonNode(node *ComponentNode, formName string) {
	ot := rc.ot
	iconName := resolveOpenUIIconName(propString(node, "icon"))
	label := propString(node, "label")
	variant := propString(node, "variant")
	bg := ot.secondaryFill
	hoverBg := ot.secondaryHover
	fg := ot.strongInk
	border := ot.hairlineSubtle
	switch variant {
	case "primary":
		bg = ot.primaryFill
		hoverBg = ot.primaryHover
		fg = ot.primaryOnFill
		border = ot.primaryFill
	case "danger":
		bg = ot.errorTint
		hoverBg = ot.errorInk.Alpha(0.18)
		fg = ot.errorInk
		border = ot.errorInk.Alpha(0.35)
	case "ghost":
		bg = s.Transparent
		hoverBg = ot.hoverBG
		fg = ot.mutedInk
		border = s.Transparent
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(label).Focusable().Style(
		openuiSurfaceAttrs(
			ot, bg, border, openuiRadiusControl,
			s.MinHeight(28), s.Align(s.Center), s.Justify(s.Center), s.Padding(4, 8), s.Gap(6),
			s.Cursor(s.CursorPointer), s.Hover(s.Background(hoverBg)), s.Pressed(s.Scale(0.97)),
			kit.ButtonPressMotion(), ot.focusRingAttr(),
		)...,
	)
	btn.OnClick(func() {
		if plan, ok := node.Props["action"].(*ActionPlan); ok && plan != nil {
			if planRequiresValidation(plan) && !rc.rt.ValidateForm(formName) {
				return
			}
			rc.rt.DispatchAction(plan, formName, rc.onAction)
			return
		}
		if !rc.rt.ValidateForm(formName) {
			return
		}
		rc.rt.DispatchAction(&ActionPlan{
			Actions: []ActionStep{{Action: "ToAssistant", Args: []any{label}}},
		}, formName, rc.onAction)
	})
	btn.Children(func() {
		ui.Box().Style(s.TextColor(fg), s.NoShrink(true)).Children(func() {
			icons.Render(iconName, 14)
		})
		if label != "" {
			ui.Text(label).Style(ot.sansAttrs(ot.captionSize, s.Medium, fg, s.NoWrap(true))...)
		}
	})
}
