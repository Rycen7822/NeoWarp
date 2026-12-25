package bots

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type WidgetsStripProps struct {
	Tokens            kit.Tokens
	Module            *Module
	BotID             string
	Widgets           []bothome.HomeWidgetRecord
	WidgetsSignal     *ui.Signal[[]bothome.HomeWidgetRecord]
	ShowEmpty         bool
	OnWidgetAction    func(botID string, widget bothome.HomeWidgetRecord, ev openui.ActionEvent)
	OnWidgetEdit      func(botID, widgetID, fieldKey string, value any, expectedRev int64)
	OnWidgetDelete    func(botID, widgetID string)
	OpenUIToolHandler openui.ToolHandlerCtx
	OpenUIHostPaused  ui.Reader[bool]
	OpenUILivePolicy  ui.Reader[openui.LivePolicy]
}

type widgetRuntimeEntry struct {
	rt         *openui.Runtime
	lastRev    int64
	lastSource string
	lastState  map[string]any
}

// WidgetsStripView renders pinned OpenUI widgets, routing $state edits and actions to props callbacks.
func WidgetsStripView(props WidgetsStripProps) ui.Element {
	t := kit.ResolveTokens(props.Tokens)
	runtimes := make(map[string]*widgetRuntimeEntry)
	ui.OnCleanup(func() {
		for _, entry := range runtimes {
			if entry != nil && entry.rt != nil {
				entry.rt.CancelInFlight()
			}
		}
		clear(runtimes)
	})

	root := ui.Column().Role(ui.RoleGroup).Label("Pinned widgets strip").Style(
		s.Width(s.Fill),
		s.Gap(8),
	)
	root.Children(func() {
		if props.WidgetsSignal != nil {
			ui.Dynamic(func() {
				pinned := resolvePinnedWidgets(nil, props.WidgetsSignal)
				renderWidgetsStripContent(t, props, runtimes, pinned)
			})
			return
		}
		pinned := resolvePinnedWidgets(props.Widgets, nil)
		renderWidgetsStripContent(t, props, runtimes, pinned)
	})
	return root
}

func renderWidgetsStripContent(
	t kit.Tokens,
	props WidgetsStripProps,
	runtimes map[string]*widgetRuntimeEntry,
	pinned []bothome.HomeWidgetRecord,
) {
	pruneWidgetRuntimes(runtimes, pinned)
	if len(pinned) == 0 {
		if !props.ShowEmpty {
			return
		}
		renderWidgetsStripHeader(t, 0)
		ui.Text(t.T(i18n.KeyBotsHomeWidgetEmpty)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(t.Palette.TextSub)),
			s.Padding(2, 0),
		)
		return
	}
	renderWidgetsStripHeader(t, len(pinned))
	for _, rec := range pinned {
		entry := ensureWidgetRuntime(runtimes, rec, props.OpenUIToolHandler)
		renderPinnedWidgetCard(t, props, rec, entry)
	}
}

func resolvePinnedWidgets(
	staticWidgets []bothome.HomeWidgetRecord,
	sig *ui.Signal[[]bothome.HomeWidgetRecord],
) []bothome.HomeWidgetRecord {
	list := staticWidgets
	if sig != nil {
		list = sig.Get()
	}
	if len(list) == 0 {
		return nil
	}
	pinned := make([]bothome.HomeWidgetRecord, 0, len(list))
	for _, w := range list {
		if w.Pinned {
			pinned = append(pinned, w)
		}
	}
	return pinned
}

func pruneWidgetRuntimes(runtimes map[string]*widgetRuntimeEntry, active []bothome.HomeWidgetRecord) {
	if len(runtimes) == 0 {
		return
	}
	keep := make(map[string]bool, len(active))
	for _, w := range active {
		keep[w.ID] = true
	}
	for id, entry := range runtimes {
		if !keep[id] {
			if entry != nil && entry.rt != nil {
				entry.rt.CancelInFlight()
			}
			delete(runtimes, id)
		}
	}
}

func ensureWidgetRuntime(
	runtimes map[string]*widgetRuntimeEntry,
	rec bothome.HomeWidgetRecord,
	toolHandler openui.ToolHandlerCtx,
) *widgetRuntimeEntry {
	entry, ok := runtimes[rec.ID]
	if !ok || entry.lastRev != rec.Revision || entry.lastSource != rec.OpenUISource {
		if ok && entry != nil && entry.rt != nil {
			entry.rt.CancelInFlight()
		}
		entry = &widgetRuntimeEntry{
			rt:         openui.NewRuntimeCtx(toolHandler),
			lastRev:    rec.Revision,
			lastSource: rec.OpenUISource,
		}
		runtimes[rec.ID] = entry
		return entry
	}
	entry.rt.SetToolHandlerCtx(toolHandler)
	return entry
}

func renderWidgetsStripHeader(t kit.Tokens, count int) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		kit.MicroLabel(t, t.T(i18n.KeyBotsHomeWidgetsTitle))
		if count > 0 {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    fmt.Sprintf("%d", count),
				Tone:    kit.BadgeAccent,
				Tabular: true,
			})
		}
	})
}

func formatWidgetContextJSON(state map[string]any) string {
	if len(state) == 0 {
		return ""
	}
	normalized := make(map[string]any, len(state))
	for k, v := range state {
		clean := strings.TrimSpace(k)
		if clean == "" {
			continue
		}
		if !strings.HasPrefix(clean, "$") {
			clean = "$" + clean
		}
		normalized[clean] = v
	}
	if len(normalized) == 0 {
		return ""
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return ""
	}
	return string(raw)
}

func renderPinnedWidgetCard(
	t kit.Tokens,
	props WidgetsStripProps,
	rec bothome.HomeWidgetRecord,
	entry *widgetRuntimeEntry,
) {
	p := t.Palette
	widget := rec
	doc := openui.ParseBatch(botOpenUILib(), widget.OpenUISource)
	if ctxJSON := formatWidgetContextJSON(widget.State); ctxJSON != "" {
		doc.ContextJSON = ctxJSON
	}

	onAction := func(ev openui.ActionEvent) {
		if props.OnWidgetAction != nil {
			props.OnWidgetAction(props.BotID, widget, ev)
			return
		}
		dispatchDefaultWidgetAction(props.Module, props.BotID, ev)
	}

	ui.Column().Role(ui.RoleGroup).Label("Widget " + widget.Title).Style(
		botsCardAttrs(t, s.Padding(12, 14), s.Gap(8))...,
	).Children(func() {
		if strings.TrimSpace(widget.Title) != "" || props.OnWidgetDelete != nil {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					if title := strings.TrimSpace(widget.Title); title != "" {
						ui.Text(title).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontWeight(s.Semibold),
							s.TextColor(kit.Color(p.TextMain)),
							s.SingleLine(true),
						)
					}
					if sub := strings.TrimSpace(widget.Subtitle); sub != "" {
						ui.Text(sub).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
							s.SingleLine(true),
						)
					}
				})
				if props.OnWidgetDelete != nil {
					kit.IconButton(kit.IconButtonProps{
						Tokens:   t,
						Label:    "Delete widget " + widget.ID,
						Tooltip:  t.T(i18n.KeyCommonDelete),
						Size:     kit.IconButtonCompact,
						Icon:     icons.Close,
						IconSize: 13,
						OnClick: func() {
							props.OnWidgetDelete(props.BotID, widget.ID)
						},
					})
				}
			})
		}

		openui.RenderDocument(openui.RenderProps{
			Tokens:     t,
			Doc:        doc,
			Runtime:    entry.rt,
			HostPaused: props.OpenUIHostPaused,
			Policy:     props.OpenUILivePolicy,
			OnAction:   onAction,
			Embedded:   true,
		})

		if props.OnWidgetEdit != nil {
			ui.Watch(
				func() uint64 { return entry.rt.Revision().Get() },
				func(_, prev uint64) {
					snap := entry.rt.StateSnapshot()
					if prev == 0 || entry.lastState == nil {
						entry.lastState = snap
						return
					}
					for _, k := range slices.Sorted(maps.Keys(snap)) {
						val := snap[k]
						if prevVal, existed := entry.lastState[k]; existed && reflect.DeepEqual(prevVal, val) {
							continue
						}
						entry.lastState[k] = val
						fieldKey := strings.TrimPrefix(k, "$")
						if _, hadDollar := widget.State[k]; hadDollar {
							fieldKey = k
						}
						props.OnWidgetEdit(props.BotID, widget.ID, fieldKey, val, widget.Revision)
					}
				},
			)
		}
	})
}

func dispatchDefaultWidgetAction(mod *Module, botID string, ev openui.ActionEvent) {
	switch ev.Type {
	case "OpenFile":
		if mod == nil {
			return
		}
		path, _ := ev.Params["path"].(string)
		if clean := strings.TrimSpace(path); clean != "" {
			mod.actions().OpenLinkChip(botID, ItemLinkChip{Kind: "file", Target: clean, Label: clean})
		}
	case "OpenDiff":
		if mod == nil {
			return
		}
		path, _ := ev.Params["path"].(string)
		clean := strings.TrimSpace(path)
		lbl := clean
		if lbl == "" {
			lbl = "Git diff"
		}
		mod.actions().OpenLinkChip(botID, ItemLinkChip{Kind: "diff", Target: clean, Label: lbl})
	case "open_url":
		rawURL, _ := ev.Params["url"].(string)
		if safeURL, ok := openui.SafeOpenURL(rawURL); ok {
			if c := ui.Current(); c != nil {
				c.OpenURL(safeURL)
			}
		}
	}
}
