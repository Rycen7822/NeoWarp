package chat

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	SubagentSheetFullHeightThresholdPX float32 = 400
	SubagentSheetMinHeightPX           float32 = 320
)

func SubagentSheetHeightPercent(containerHeight float32) float32 {
	if containerHeight > 0 && containerHeight < SubagentSheetFullHeightThresholdPX {
		return 100
	}
	return 80
}

func isWorkerNeedsAttention(w WorkerEntry) bool {
	return w.NeedsAttention || w.Status == "needs-you"
}

func isWorkerStoppable(w WorkerEntry) bool {
	return w.Status == "running" || isWorkerNeedsAttention(w)
}

func FindCrossAgentAttention(workers []WorkerEntry, activeID string) (WorkerEntry, bool) {
	for _, w := range workers {
		if w.ID != activeID && isWorkerNeedsAttention(w) {
			return w, true
		}
	}
	return WorkerEntry{}, false
}

func workerStatusColor(ct chatTokens, w WorkerEntry) s.Color {
	if isWorkerNeedsAttention(w) {
		return ct.WarnIcon
	}
	switch strings.ToLower(strings.TrimSpace(w.Status)) {
	case "running", "working", "active":
		return ct.LinkInk
	case "failed", "error":
		return ct.ErrorInk
	case "done", "completed":
		return ct.SuccessInk
	default:
		return ct.MutedInk
	}
}

func workerStatusLabel(t kit.Tokens, w WorkerEntry) string {
	if isWorkerNeedsAttention(w) {
		return t.T(i18n.KeyCommonNeedsYou)
	}
	switch strings.ToLower(strings.TrimSpace(w.Status)) {
	case "running":
		return t.T(i18n.KeyTabsRunning)
	case "done", "completed":
		return t.T(i18n.KeyCommonDone2)
	case "failed", "error":
		return t.T(i18n.KeyCommonFailed)
	case "interrupted", "stopped":
		return t.T(i18n.KeyChatStopped)
	case "":
		return t.T(i18n.KeyCommonIdle)
	default:
		return w.Status
	}
}

func orderWorkersGrouped(workers []WorkerEntry) []WorkerEntry {
	needs := make([]WorkerEntry, 0, len(workers))
	running := make([]WorkerEntry, 0, len(workers))
	rest := make([]WorkerEntry, 0, len(workers))
	for i := len(workers) - 1; i >= 0; i-- {
		w := workers[i]
		if isWorkerNeedsAttention(w) {
			needs = append(needs, w)
		} else if w.Status == "running" {
			running = append(running, w)
		} else {
			rest = append(rest, w)
		}
	}
	out := make([]WorkerEntry, 0, len(workers))
	out = append(out, needs...)
	out = append(out, running...)
	out = append(out, rest...)
	return out
}

type workerTreeRow struct {
	entry WorkerEntry
	depth int
}

func buildWorkerTreeRows(workers []WorkerEntry) []workerTreeRow {
	byID := make(map[string]WorkerEntry, len(workers))
	children := make(map[string][]WorkerEntry, len(workers))
	for _, w := range workers {
		byID[w.ID] = w
	}
	var roots []WorkerEntry
	for i := len(workers) - 1; i >= 0; i-- {
		w := workers[i]
		if w.ParentID != "" && w.ParentID != w.ID {
			if _, ok := byID[w.ParentID]; ok {
				children[w.ParentID] = append(children[w.ParentID], w)
				continue
			}
		}
		roots = append(roots, w)
	}
	visited := make(map[string]bool, len(workers))
	var out []workerTreeRow
	var walk func(list []WorkerEntry, depth int)
	walk = func(list []WorkerEntry, depth int) {
		for _, w := range list {
			if visited[w.ID] {
				continue
			}
			visited[w.ID] = true
			out = append(out, workerTreeRow{entry: w, depth: depth})
			if kids := children[w.ID]; len(kids) > 0 {
				walk(kids, min(depth+1, 4))
			}
		}
	}
	walk(roots, 0)
	for i := len(workers) - 1; i >= 0; i-- {
		w := workers[i]
		if !visited[w.ID] {
			out = append(out, workerTreeRow{entry: w, depth: 0})
		}
	}
	return out
}

func renderWorkerStatusGlyph(ct chatTokens, w WorkerEntry) {
	if isWorkerNeedsAttention(w) {
		ui.Box().Style(s.Size(13), s.Align(s.Center), s.Justify(s.Center), s.TextColor(ct.WarnIcon), s.NoShrink(true)).Children(func() {
			icons.Render(icons.AlertTriangle, 12)
		})
		return
	}
	switch strings.ToLower(strings.TrimSpace(w.Status)) {
	case "running", "working", "active":
		renderActivitySpinner(13, ct.MutedInk, ct.HairlineSubtle)
	case "done", "completed":
		ui.Box().Style(s.Size(13), s.Align(s.Center), s.Justify(s.Center), s.TextColor(ct.SuccessInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Check, 12)
		})
	case "failed", "error":
		ui.Box().Style(s.Size(13), s.Align(s.Center), s.Justify(s.Center), s.TextColor(ct.ErrorInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Close, 12)
		})
	case "interrupted", "stopped":
		ui.Box().Style(s.Size(13), s.Align(s.Center), s.Justify(s.Center), s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Stop, 11)
		})
	default:
		renderStatusDot(6, ct.MutedInk)
	}
}

func formatWorkerToolStep(t kit.Tokens, tb ToolBlock) string {
	if isReasoningBlock(tb) {
		return t.T(i18n.KeyChatThinking) + "\u2026"
	}
	status := tb.Status
	if tr := parseThenRunBlock(tb); tr.active && tr.command != "" {
		if tr.status == "running" {
			return strings.TrimSpace(t.T(i18n.KeyChatVerbRunning)+" "+tr.command) + "\u2026"
		}
		return strings.TrimSpace(t.T(i18n.KeyChatVerbRan) + " " + tr.command)
	}
	verb := ToolVerb(tb.Name, status)
	dispVerb := localizedToolVerb(t, tb.Name, status)
	target, useFileLink := formatToolTarget(verb, dispVerb, tb)
	target = displayToolStepTarget(tb, target, useFileLink)
	suffix := ""
	if status == ToolStatusRunning {
		suffix = "\u2026"
	}
	if target != "" {
		return strings.TrimSpace(dispVerb+" "+target) + suffix
	}
	return dispVerb + suffix
}

func deriveWorkerStepSummary(t kit.Tokens, w WorkerEntry) string {
	if isWorkerNeedsAttention(w) {
		return t.T(i18n.KeyCommonNeedsYou)
	}
	if strings.ToLower(strings.TrimSpace(w.Status)) != "running" {
		return workerStatusLabel(t, w)
	}
	if w.Transcript != nil {
		rows := w.Transcript.Rows.Get()
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			if r == nil || r.Role == RoleUser {
				continue
			}
			tools := r.Tools.Get()
			for j := len(tools) - 1; j >= 0; j-- {
				tb := tools[j]
				if tb.Status == ToolStatusRunning || tb.ActiveThinking {
					return formatWorkerToolStep(t, tb)
				}
			}
			if r.Role == RoleReasoning && r.Streaming.Get() {
				return t.T(i18n.KeyChatThinking) + "\u2026"
			}
			if len(tools) > 0 {
				return formatWorkerToolStep(t, tools[len(tools)-1])
			}
			if r.Role == RoleReasoning {
				return t.T(i18n.KeyChatThinking) + "\u2026"
			}
			if r.Role == RoleAssistant && strings.TrimSpace(r.Text.Get()) != "" {
				return t.T(i18n.KeyChatWorking)
			}
		}
	}
	return t.T(i18n.KeyChatWorking)
}

func deriveWorkerCardSubtitle(t kit.Tokens, w WorkerEntry) string {
	if strings.ToLower(strings.TrimSpace(w.Status)) == "running" && !isWorkerNeedsAttention(w) {
		return deriveWorkerStepSummary(t, w)
	}
	if w.Transcript != nil {
		rows := w.Transcript.Rows.Get()
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			if r == nil || r.Role == RoleUser {
				continue
			}
			tools := r.Tools.Get()
			if len(tools) > 0 {
				return formatWorkerToolStep(t, tools[len(tools)-1])
			}
			if r.Role == RoleAssistant {
				if txt := strings.TrimSpace(r.Text.Get()); txt != "" {
					if idx := strings.IndexAny(txt, "\r\n"); idx >= 0 {
						txt = strings.TrimSpace(txt[:idx])
					}
					if txt != "" {
						return txt
					}
				}
			}
		}
	}
	return strings.TrimSpace(w.Summary)
}

func formatCompactTokens(n int) string {
	switch {
	case n <= 0:
		return ""
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM tok", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk tok", float64(n)/1000)
	default:
		return fmt.Sprintf("%d tok", n)
	}
}

func formatSubagentSubtitle(t kit.Tokens, w WorkerEntry, transcript *SessionState) string {
	parts := []string{workerStatusLabel(t, w)}
	if transcript != nil {
		if model := strings.TrimSpace(transcript.ModelLabel.Get()); model != "" && model != "Default" {
			parts = append(parts, model)
		}
		if usage := transcript.ContextUsage.Get(); usage != nil && usage.UsedTokens > 0 {
			if tok := formatCompactTokens(usage.UsedTokens); tok != "" {
				parts = append(parts, tok)
			}
		}
	}
	if sum := strings.TrimSpace(w.Summary); sum != "" {
		parts = append(parts, sum)
	}
	return strings.Join(parts, " \u00b7 ")
}

func workerDockBottomAboveActivity(ct chatTokens) float32 {
	actH := max(float32(34), ct.BodySize*1.5+14)
	return actH + 8
}

// RenderWorkerDockRoster mounts the worker pill and popover without remounting on status ticks.
func RenderWorkerDockRoster(t kit.Tokens, state *SessionState, actions ChatActions) {
	open := state.WorkerRosterOpen
	if open == nil {
		open = ui.NewSignal(false)
	}
	hasWorkers := ui.NewMemo(func() bool {
		return HasDockWorkers(state.Workers.Get())
	})
	hasActivity := ui.NewMemo(func() bool {
		return deriveActivityLine(t, state) != ""
	})
	ui.Watch(hasWorkers.Get, func(has, _ bool) {
		if !has && open.Peek() {
			open.Set(false)
		}
	})
	if !hasWorkers.Peek() && open.Peek() {
		open.Set(false)
	}

	ui.Show(hasWorkers, func() {
		baseCT := resolveChatTokens(t, state.FontScale.Peek())
		pill := ui.Row().Role(ui.RoleButton).Label("Worker dock roster").KeepFocus().Focusable().Style(
			s.Attach(s.AnchorBottom, s.AnchorBottom),
			s.Dynamic(func() s.Attr {
				if hasActivity.Get() {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return s.Bottom(workerDockBottomAboveActivity(rct))
				}
				return s.Bottom(10)
			}),
			s.ZIndex(6),
			s.Height(26),
			s.MaxWidth(s.Percent(92)),
			s.Overflow(s.Clip),
			s.Radius(ChatRadiusMD),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(0, 10),
			s.Background(baseCT.PopoverBG),
			s.BorderWidth(baseCT.BorderWidth),
			s.BorderColor(baseCT.HairlineDefault),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(baseCT.HoverBG)),
			s.Pressed(s.Scale(0.97)),
			baseCT.popoverShadowAttr(),
			kit.FloatMotion(6),
			baseCT.focusRingAttr(),
		)
		pill.OnClick(func() {
			wasOpen := open.Peek()
			state.ClosePopovers()
			open.Set(!wasOpen)
		})
		pill.Children(func() {
			ui.Dynamic(func() {
				workers := DockWorkers(state.Workers.Get())
				ct := resolveChatTokens(t, state.FontScale.Get())
				running, needsYou := 0, 0
				for _, w := range workers {
					if w.Status == "running" {
						running++
					}
					if isWorkerNeedsAttention(w) {
						needsYou++
					}
				}
				pillLabel := t.Plural(len(workers), i18n.KeyChatWorkerCountSingular, i18n.KeyChatWorkerCountPlural)
				if needsYou > 0 {
					pillLabel = t.Tf(i18n.KeyChatDNeedsYouDActive, needsYou, len(workers))
					renderWorkerStatusGlyph(ct, WorkerEntry{NeedsAttention: true})
				} else if running > 0 {
					pillLabel = t.Tf(i18n.KeyCommonDRunning, running)
					renderActivitySpinner(12, ct.MutedInk, ct.HairlineSubtle)
				} else {
					renderWorkerStatusGlyph(ct, WorkerEntry{Status: "done"})
				}
				ui.Text(pillLabel).Style(
					ct.tabularSansStyle(ct.CaptionSize, s.Medium),
					s.TextColor(ct.StrongInk),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
					s.Overflow(s.Clip),
				)
			})
			ui.Box().Style(
				s.TextColor(baseCT.MutedInk),
				s.NoShrink(true),
				kit.ChevronMotion(),
				s.Dynamic(func() s.Attr {
					if open.Get() {
						return s.Rotate(180)
					}
					return s.Rotate(0)
				}),
			).Children(func() {
				icons.Render(icons.ChevronUp, 12)
			})
		})

		ui.PopoverBase(pill, open, func(panel ui.Element) {
			panelCT := resolveChatTokens(t, state.FontScale.Peek())
			panel.KeepFocus().Style(
				append(panelCT.popoverCardMotionStyle(0, 560, ui.SideTop, s.Center), s.MinWidth(320), s.Padding(6), s.Gap(2))...,
			)
			hasStoppable := ui.NewMemo(func() bool {
				for _, w := range DockWorkers(state.Workers.Get()) {
					if isWorkerStoppable(w) {
						return true
					}
				}
				return false
			})
			ui.Show(hasStoppable, func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Padding(2, 6, 4, 6),
					s.BorderWidth(0, 0, panelCT.BorderWidth, 0),
					s.BorderColor(panelCT.HairlineSubtle),
				).Children(func() {
					ui.Text(t.T(i18n.KeyChatWorkers)).Style(
						panelCT.sansStyle(panelCT.CaptionSize, s.Medium),
						s.TextColor(panelCT.MutedInk),
					)
					ui.Spacer()
					stopAllBtn := ui.Row().Role(ui.RoleButton).Label("Stop all workers").Focusable().KeepFocus().Style(
						s.Height(24),
						s.Align(s.Center),
						s.Gap(4),
						s.Padding(0, 8),
						s.Radius(ChatRadiusSM),
						s.TextColor(panelCT.MutedInk),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(panelCT.HoverBG), s.TextColor(panelCT.StrongInk)),
						panelCT.focusRingAttr(),
					)
					stopAllBtn.OnClick(func() {
						open.Set(false)
						if actions != nil {
							actions.StopAllWorkers()
						}
					})
					stopAllBtn.Children(func() {
						icons.Render(icons.Stop, 12)
						ui.Text(t.T(i18n.KeyChatStopAll)).Style(panelCT.sansStyle(panelCT.CaptionSize, s.Medium), s.NoWrap(true))
					})
				})
			})

			workerIDs := ui.NewMemoFunc(func() []string {
				ordered := orderWorkersGrouped(DockWorkers(state.Workers.Get()))
				ids := make([]string, 0, len(ordered))
				for _, w := range ordered {
					ids = append(ids, w.ID)
				}
				return ids
			}, slices.Equal)

			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(280),
				s.Overflow(s.Scroll),
				s.Gap(2),
			).Children(func() {
				ui.For(workerIDs, func(id string) string { return id }, func(workerID string) {
					rowHover := ui.NewSignal(false)
					workerMemo := ui.NewMemoFunc(func() WorkerEntry {
						w, _ := findWorkerByID(state.Workers.Get(), workerID)
						return w
					}, sameWorkerRowDisplay)
					stoppableMemo := ui.NewMemo(func() bool {
						return isWorkerStoppable(workerMemo.Get())
					})

					rowEl := ui.Row().Style(
						s.Width(s.Fill),
						s.MinHeight(30),
						s.Align(s.Center),
						s.Gap(8),
						s.Padding(4, 8),
						s.Radius(ChatRadiusSM),
						s.Background(s.Transparent),
						s.Hover(s.Background(panelCT.HoverBG)),
					)
					rowEl.OnHover(func(in bool) { rowHover.Set(in) })
					rowEl.Children(func() {
						openRow := ui.Row().Role(ui.RoleButton).Label(func() string {
							return "Open worker " + workerMemo.Get().Name
						}).Focusable().Style(
							s.Grow(1),
							s.MinWidth(0),
							s.Align(s.Center),
							s.Gap(8),
							s.Cursor(s.CursorPointer),
							panelCT.focusRingAttr(),
						)
						openRow.OnClick(func() {
							open.Set(false)
							if actions != nil && actions.OpenSubagentPanel(workerID) {
								return
							}
							state.OpenSubagent(workerID)
						})
						openRow.Children(func() {
							ui.Dynamic(func() {
								w := workerMemo.Get()
								ct := resolveChatTokens(t, state.FontScale.Get())
								renderWorkerStatusGlyph(ct, w)
								ui.Text(w.Name).Style(
									ct.sansStyle(ct.UISize, s.Medium),
									s.TextColor(ct.StrongInk),
									s.SingleLine(true),
									s.Grow(1),
									s.MinWidth(0),
								)
								stepText := deriveWorkerStepSummary(t, w)
								isRunning := strings.ToLower(strings.TrimSpace(w.Status)) == "running" && !isWorkerNeedsAttention(w)
								stepColor := workerStatusColor(ct, w)
								if isRunning {
									stepColor = ct.MutedInk
								}
								stepEl := ui.Text(stepText).Style(
									ct.sansStyle(ct.CaptionSize, s.Regular),
									s.TextColor(stepColor),
									s.SingleLine(true),
									s.MaxWidth(210),
									s.NoShrink(true),
								)
								applyStaticTextShimmer(stepEl, isRunning, ct)
							})
						})
						ui.Show(stoppableMemo, func() {
							renderHoverIconButton(panelCT, hoverIconButtonSpec{
								Icon:     icons.Stop,
								IconSize: 12,
								HoverBG:  panelCT.ActiveBG,
								Label:    "Stop worker " + workerID,
								Tooltip:  t.T(i18n.KeyChatStop),
								OnClick: func() {
									if actions != nil {
										actions.StopWorker(workerID)
									}
								},
								Extra: []s.Attr{s.Dynamic(func() s.Attr {
									if rowHover.Get() {
										return s.Opacity(1)
									}
									return s.Opacity(0)
								})},
							})
						})
					})
				})
			})
		}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 6})
	})
}

func sameWorkerRowDisplay(a, b WorkerEntry) bool {
	return a.ID == b.ID &&
		a.ParentID == b.ParentID &&
		a.Name == b.Name &&
		a.Status == b.Status &&
		a.Summary == b.Summary &&
		a.NeedsAttention == b.NeedsAttention &&
		a.Transcript == b.Transcript
}

type subagentMountKey struct {
	id         string
	transcript *SessionState
}

func findWorkerByID(workers []WorkerEntry, id string) (WorkerEntry, bool) {
	for _, w := range workers {
		if w.ID == id {
			return w, true
		}
	}
	return WorkerEntry{}, false
}

func renderSheetIconButton(ct chatTokens, iconName, tooltip, label string, onClick func()) {
	renderHoverIconButton(ct, hoverIconButtonSpec{
		Icon:    iconName,
		Label:   label,
		Tooltip: tooltip,
		Color:   ct.MutedInk,
		OnClick: onClick,
	}).KeepFocus()
}

// RenderSubagentSheet mounts the subagent overlay while preserving ScrollState across status/prompt ticks.
func RenderSubagentSheet(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	containerSize ui.Reader[ui.Size],
) {
	mountKey := ui.NewMemo(func() subagentMountKey {
		subID := state.ActiveSubagentID.Get()
		if subID == "" {
			return subagentMountKey{}
		}
		w, ok := findWorkerByID(state.Workers.Get(), subID)
		if !ok {
			return subagentMountKey{}
		}
		return subagentMountKey{id: w.ID, transcript: w.Transcript}
	})

	ui.Watch(func() bool {
		subID := state.ActiveSubagentID.Get()
		if subID == "" {
			return false
		}
		_, ok := findWorkerByID(state.Workers.Get(), subID)
		return !ok
	}, func(stale, _ bool) {
		if stale {
			state.CloseSubagent()
		}
	})

	isOpen := ui.NewMemo(func() bool {
		return mountKey.Get().id != ""
	})

	ui.Show(isOpen, func() {
		initScale := state.FontScale.Peek()
		initCT := resolveChatTokens(t, initScale)
		switcherOpen := state.SubagentSwitcherOpen
		if switcherOpen == nil {
			switcherOpen = ui.NewSignal(false)
		}
		ui.OnCleanup(func() {
			if switcherOpen.Peek() {
				switcherOpen.Set(false)
			}
		})

		scrim := ui.Box().Style(
			s.Position(s.Absolute),
			s.Top(0),
			s.Right(0),
			s.Bottom(0),
			s.Left(0),
			s.ZIndex(20),
			s.Background(initCT.SheetScrimBG),
			kit.ModalBackdropMotion(),
		)
		scrim.OnClick(func() { state.CloseSubagent() })

		sheet := ui.Column().Role(ui.RoleDialog).Label(func() string {
			subID := state.ActiveSubagentID.Get()
			if w, ok := findWorkerByID(state.Workers.Get(), subID); ok && w.Name != "" {
				return "Subagent sheet " + w.Name
			}
			return "Subagent sheet"
		}).Focusable().Style(
			s.Position(s.Absolute),
			s.Left(0),
			s.Right(0),
			s.Bottom(0),
			s.ZIndex(21),
			s.Width(s.Fill),
			s.Background(initCT.SheetBG),
			s.BorderWidth(initCT.BorderWidth, 0, 0, 0),
			s.BorderColor(initCT.HairlineDefault),
			s.Radius(ChatRadiusXL, ChatRadiusXL, 0, 0),
			s.Overflow(s.Clip),
			initCT.popoverShadowAttr(),
			kit.SheetMotion(),
			s.Dynamic(func() s.Attr {
				h := containerSize.Get().Height
				pct := SubagentSheetHeightPercent(h)
				minH := SubagentSheetMinHeightPX
				if h > 0 && h < minH {
					minH = h
				}
				return s.Of(s.Height(s.Percent(pct)), s.MinHeight(minH))
			}),
		)
		sheet.OnKey(func(k ui.KeyEvent) bool {
			if k.Key == ui.KeyEscape && k.Mods == 0 {
				if switcherOpen.Peek() {
					switcherOpen.Set(false)
					return true
				}
				state.CloseSubagent()
				return true
			}
			return false
		})
		sheet.Focus()
		if c := ui.Current(); c != nil {
			c.Post(func() { sheet.Focus() })
		}
		if state.Lightbox != nil {
			ui.Watch(func() bool { return state.Lightbox.Get() != nil }, func(open, prev bool) {
				if prev && !open {
					sheet.Focus()
				}
			})
		}
		ui.Watch(mountKey.Get, func(cur, prev subagentMountKey) {
			if cur == prev {
				return
			}
			if switcherOpen.Peek() {
				switcherOpen.Set(false)
			}
			if cur.id != "" && (state.Lightbox == nil || state.Lightbox.Peek() == nil) {
				sheet.Focus()
			}
		})
		if state.ActivePrompt != nil {
			ui.Watch(func() bool {
				req := state.ActivePrompt.Get()
				subID := mountKey.Get().id
				return req != nil && subID != "" && req.SubagentID == subID
			}, func(hasPrompt, prev bool) {
				if prev && !hasPrompt && mountKey.Peek().id != "" &&
					(state.Lightbox == nil || state.Lightbox.Peek() == nil) {
					sheet.Focus()
				}
			})
		}

		sheet.Children(func() {
			ui.Dynamic(func() {
				mk := mountKey.Get()
				if mk.id == "" {
					return
				}
				subID := mk.id
				initWorker, _ := findWorkerByID(state.Workers.Peek(), subID)
				curScale := state.FontScale.Peek()
				curCT := resolveChatTokens(t, curScale)

				ui.Column().Label("Subagent sheet panel").Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
				).Children(func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(8),
						s.Padding(10, 14),
						s.BorderWidth(0, 0, curCT.BorderWidth, 0),
						s.BorderColor(curCT.HairlineSubtle),
						s.NoShrink(true),
					).Children(func() {
						backTip := t.T(i18n.KeyChatMainAgent)
						backLabel := "Back to main agent"
						parentID := ""
						if initWorker.ParentID != "" && initWorker.ParentID != subID {
							if pw, ok := findWorkerByID(state.Workers.Peek(), initWorker.ParentID); ok {
								parentID = pw.ID
								backTip = pw.Name
								backLabel = "Back to " + pw.Name
							}
						}
						renderSheetIconButton(curCT, icons.ChevronLeft, backTip, backLabel, func() {
							if parentID != "" {
								state.OpenSubagent(parentID)
								return
							}
							state.CloseSubagent()
						})

						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							trigger := ui.Row().Role(ui.RoleButton).Label("Switch subagent").Focusable().Style(
								s.Align(s.Center),
								s.AlignSelf(s.Start),
								s.Gap(6),
								s.Padding(2, 6, 2, 4),
								s.Radius(ChatRadiusSM),
								s.Cursor(s.CursorPointer),
								s.Hover(s.Background(curCT.HoverBG)),
								curCT.focusRingAttr(),
							)
							trigger.OnClick(func() { switcherOpen.Set(!switcherOpen.Peek()) })
							trigger.Children(func() {
								ui.Dynamic(func() {
									ct := resolveChatTokens(t, state.FontScale.Get())
									cur, ok := findWorkerByID(state.Workers.Get(), subID)
									if !ok {
										cur = initWorker
									}
									ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
										icons.Render(icons.Agent, 14)
									})
									renderStatusDot(8, workerStatusColor(ct, cur))
									ui.Text(cur.Name).Style(
										ct.sansStyle(ct.BodySize, s.Semibold),
										s.TextColor(ct.StrongInk),
										s.SingleLine(true),
									)
									ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
										icons.Render(icons.ChevronDown, 12)
									})
								})
							})

							ui.PopoverBase(trigger, switcherOpen, func(panel ui.Element) {
								panelCT := resolveChatTokens(t, state.FontScale.Peek())
								panel.KeepFocus().Style(
									append(panelCT.popoverCardMotionStyle(320, 420, ui.SideBottom, s.Start), s.Padding(6), s.Gap(2))...,
								)
								mainOpt := ui.Row().Role(ui.RoleButton).Label("Main agent").Focusable().Style(
									s.Width(s.Fill),
									s.MinHeight(28),
									s.Align(s.Center),
									s.Gap(8),
									s.Padding(4, 8),
									s.Radius(ChatRadiusSM),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(panelCT.HoverBG)),
									panelCT.focusRingAttr(),
								)
								mainOpt.OnClick(func() {
									switcherOpen.Set(false)
									state.CloseSubagent()
								})
								mainOpt.Children(func() {
									ui.Box().Style(s.TextColor(panelCT.MutedInk), s.NoShrink(true)).Children(func() {
										icons.Render(icons.ChevronLeft, 12)
									})
									ui.Text(t.T(i18n.KeyChatMainAgent)).Style(
										panelCT.sansStyle(panelCT.UISize, s.Medium),
										s.TextColor(panelCT.StrongInk),
										s.Grow(1),
										s.MinWidth(0),
										s.SingleLine(true),
									)
								})
								ui.Box().Style(
									s.Width(s.Fill),
									s.Height(1),
									s.Margin(2, 0),
									s.Background(panelCT.HairlineSubtle),
								)

								treeIDs := ui.NewMemoFunc(func() []string {
									rows := buildWorkerTreeRows(state.Workers.Get())
									ids := make([]string, 0, len(rows))
									for _, item := range rows {
										ids = append(ids, item.entry.ID)
									}
									return ids
								}, slices.Equal)

								ui.Column().Style(
									s.Width(s.Fill),
									s.MaxHeight(280),
									s.Overflow(s.Scroll),
									s.Gap(2),
								).Children(func() {
									ui.For(treeIDs, func(id string) string { return id }, func(wid string) {
										type switcherRowData struct {
											entry WorkerEntry
											depth int
										}
										rowMemo := ui.NewMemoFunc(func() switcherRowData {
											for _, item := range buildWorkerTreeRows(state.Workers.Get()) {
												if item.entry.ID == wid {
													return switcherRowData{entry: item.entry, depth: item.depth}
												}
											}
											return switcherRowData{}
										}, func(a, b switcherRowData) bool {
											return a.depth == b.depth && sameWorkerRowDisplay(a.entry, b.entry)
										})
										active := wid == subID
										opt := ui.Row().Role(ui.RoleButton).Label(func() string {
											return rowMemo.Get().entry.Name
										}).Focusable().Style(
											s.Width(s.Fill),
											s.MinHeight(28),
											s.Align(s.Center),
											s.Gap(8),
											s.Radius(ChatRadiusSM),
											s.Cursor(s.CursorPointer),
											s.Hover(s.Background(panelCT.HoverBG)),
											panelCT.focusRingAttr(),
											s.Dynamic(func() s.Attr {
												return s.Padding(4, 8, 4, float32(8+rowMemo.Get().depth*14))
											}),
										)
										opt.OnClick(func() {
											switcherOpen.Set(false)
											state.OpenSubagent(wid)
											if wid == subID {
												sheet.Focus()
											}
										})
										opt.Children(func() {
											ui.Dynamic(func() {
												w := rowMemo.Get().entry
												ct := resolveChatTokens(t, state.FontScale.Get())
												renderStatusDot(7, workerStatusColor(ct, w))
												ui.Text(w.Name).Style(
													ct.sansStyle(ct.UISize, s.Medium),
													s.TextColor(ct.StrongInk),
													s.Grow(1),
													s.MinWidth(0),
													s.SingleLine(true),
												)
												ui.Text(workerStatusLabel(t, w)).Style(
													ct.sansStyle(ct.CaptionSize, s.Regular),
													s.TextColor(ct.MutedInk),
													s.NoWrap(true),
												)
												if active {
													ui.Box().Style(s.TextColor(ct.StrongInk), s.NoShrink(true)).Children(func() {
														icons.Render(icons.Check, 14)
													})
												}
											})
										})
									})
								})
							}, ui.Placement{Side: ui.SideBottom, Align: s.Start, Offset: 4})

							ui.Dynamic(func() {
								ct := resolveChatTokens(t, state.FontScale.Get())
								cur, ok := findWorkerByID(state.Workers.Get(), subID)
								if !ok {
									cur = initWorker
								}
								sub := formatSubagentSubtitle(t, cur, mk.transcript)
								ui.Text(sub).Style(
									ct.tabularSansStyle(ct.CaptionSize, s.Regular),
									s.TextColor(ct.MutedInk),
									s.Padding(0, 0, 0, 4),
									s.SingleLine(true),
								)
							})
						})

						ui.Dynamic(func() {
							ct := resolveChatTokens(t, state.FontScale.Get())
							if cur, ok := findWorkerByID(state.Workers.Get(), subID); ok && isWorkerStoppable(cur) {
								renderSheetIconButton(ct, icons.Stop, t.T(i18n.KeyChatStop), "Stop subagent "+subID, func() {
									if actions != nil {
										actions.StopWorker(subID)
									}
								})
							}
						})
						renderSheetIconButton(initCT, icons.Close, t.T(i18n.KeyCommonClose), "Close subagent sheet", func() {
							state.CloseSubagent()
						})
					})

					renderSubagentCrossAttentionBanner(t, state, subID, func(peerID string) {
						if peerID != "" {
							state.OpenSubagent(peerID)
						} else {
							state.CloseSubagent()
						}
					})
					renderSubagentTranscriptAndPrompt(t, state, actions, mk, initScale, true, func() float32 {
						h := containerSize.Get().Height
						sheetH := h * (SubagentSheetHeightPercent(h) / 100)
						if capH := sheetH * 0.5; capH > 0 {
							return capH
						}
						return 220
					})
				})
			})
		})
	})
}

func renderSubagentCrossAttentionBanner(
	t kit.Tokens,
	state *SessionState,
	subID string,
	onJump func(peerID string),
) {
	ui.Dynamic(func() {
		ct := resolveChatTokens(t, state.FontScale.Get())
		workers := state.Workers.Get()
		peer, hasPeer := FindCrossAgentAttention(workers, subID)
		mainNeedsYou := false
		if !hasPeer {
			if req := state.ActivePrompt.Get(); req != nil && req.SubagentID == "" {
				mainNeedsYou = true
			}
		}
		if !hasPeer && !mainNeedsYou {
			return
		}
		bannerName := t.T(i18n.KeyChatMainAgent)
		a11yName := "Main agent"
		targetID := ""
		if hasPeer {
			bannerName = peer.Name
			a11yName = peer.Name
			targetID = peer.ID
		}
		ui.Box().Style(s.Width(s.Fill), s.Padding(8, 12, 0, 12), s.NoShrink(true)).Children(func() {
			ui.Row().Role(ui.RoleStatus).Label("Cross-agent attention banner").Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(6, 10),
				s.Radius(ChatRadiusMD),
				s.Background(ct.WarnTint),
				s.BorderWidth(ct.BorderWidth),
				s.BorderColor(ct.WarnIcon.Alpha(0.35)),
			).Children(func() {
				ui.Box().Style(s.TextColor(ct.WarnIcon), s.NoShrink(true)).Children(func() {
					icons.Render(icons.AlertTriangle, 14)
				})
				ui.Text(t.Tf(i18n.KeyChatSNeedsYou, bannerName)).Style(
					ct.sansStyle(ct.UISize, s.Medium),
					s.TextColor(ct.WarnInk),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
				)
				showBtn := ui.Row().Role(ui.RoleButton).Label("Show "+a11yName).Focusable().Style(
					s.Height(24),
					s.Align(s.Center),
					s.Padding(0, 10),
					s.Radius(ChatRadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.WarnIcon.Alpha(0.45)),
					s.TextColor(ct.WarnInk),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.WarnTint)),
					ct.focusRingAttr(),
					s.NoShrink(true),
				)
				showBtn.OnClick(func() {
					if onJump != nil {
						onJump(targetID)
					}
				})
				showBtn.Children(func() {
					ui.Text(t.T(i18n.KeyChatShow)).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
				})
			})
		})
	})
}

func renderSubagentTranscriptAndPrompt(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	mk subagentMountKey,
	initScale int,
	inSheet bool,
	maxPromptH func() float32,
) {
	subID := mk.id
	if mk.transcript != nil {
		subMdOpts, subImgCache := BuildChatMarkdownOptions(t, initScale, actions, nil)
		BindChatMarkdownLightbox(subMdOpts, state)
		ui.Watch(state.FontScale.Get, func(scale, _ int) {
			clamped := ClampFontScale(scale)
			updateMarkdownScale(t, subMdOpts, clamped)
			if mk.transcript.FontScale.Peek() != clamped {
				mk.transcript.FontScale.Set(clamped)
			}
		})
		ui.Watch(state.ContentWidth.Get, func(w, _ ContentWidth) {
			if mk.transcript.ContentWidth.Peek() != w {
				mk.transcript.ContentWidth.Set(w)
			}
		})
		if state.ExpandHeights != nil && mk.transcript.ExpandHeights != nil {
			if initExpand := NormalizeExpandHeights(state.ExpandHeights.Peek()); mk.transcript.ExpandHeights.Peek() != initExpand {
				mk.transcript.ExpandHeights.Set(initExpand)
			}
			ui.Watch(state.ExpandHeights.Get, func(eh, _ ExpandHeights) {
				norm := NormalizeExpandHeights(eh)
				if mk.transcript.ExpandHeights.Peek() != norm {
					mk.transcript.ExpandHeights.Set(norm)
				}
			})
		}
		ui.OnCleanup(func() {
			subImgCache.Clear()
		})

		ui.Box().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Align(s.Center),
		).Children(func() {
			innerAttrs := []s.Attr{
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.MinHeight(0),
			}
			if inSheet {
				innerAttrs = append(innerAttrs, contentWidthMaxAttr(state))
			}
			ui.Box().Style(innerAttrs...).Children(func() {
				RenderTranscript(TranscriptProps{
					Tokens:       t,
					State:        mk.transcript,
					Actions:      actions,
					MarkdownOpts: subMdOpts,
					InSheet:      inSheet,
				})
			})
		})
	} else {
		ui.Dynamic(func() {
			ct := resolveChatTokens(t, state.FontScale.Get())
			cur, _ := findWorkerByID(state.Workers.Get(), subID)
			ui.Box().Style(s.Grow(1), s.Padding(14)).Children(func() {
				ui.Text(cur.Summary).Style(
					ct.sansStyle(ct.BodySize, s.Regular),
					s.TextColor(ct.MutedInk),
				)
			})
		})
	}

	ui.Dynamic(func() {
		req := state.ActivePrompt.Get()
		if req == nil || req.SubagentID != subID {
			return
		}
		cs := state.PromptCardStateFor(req)
		ui.Box().Style(s.Width(s.Fill), s.Padding(12), kit.FloatMotion(8)).Children(func() {
			RenderPromptCard(t, cs, maxPromptH, resolveSessionPrompt(state, actions))
		})
	})
}

type SubagentPanelProps struct {
	Tokens  kit.Tokens
	State   *SessionState
	Actions ChatActions
}

func RenderSubagentPanel(props SubagentPanelProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	state := props.State
	actions := props.Actions

	root := ui.Column().Role(ui.RoleRegion).Label(t.T(i18n.KeyChatSubagent)).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
		s.Overflow(s.Clip),
	)
	root.Children(func() {
		if state == nil {
			renderSubagentPanelEmpty(t, t.T(i18n.KeyChatSubagentPanelEmptyChat))
			return
		}

		selectedID := state.SelectedSidebarSubagent
		if selectedID == nil {
			selectedID = ui.NewSignal("")
		}
		if selectedID.Peek() == "" {
			if active := state.ActiveSubagentID.Peek(); active != "" {
				if _, ok := findWorkerByID(state.Workers.Peek(), active); ok {
					selectedID.Set(active)
				}
			}
		}

		mountKey := ui.NewMemo(func() subagentMountKey {
			id := selectedID.Get()
			if id == "" {
				return subagentMountKey{}
			}
			w, ok := findWorkerByID(state.Workers.Get(), id)
			if !ok {
				return subagentMountKey{}
			}
			return subagentMountKey{id: w.ID, transcript: w.Transcript}
		})

		ui.Watch(func() bool {
			return selectedID.Get() != "" && mountKey.Get().id == ""
		}, func(stale, _ bool) {
			if stale {
				selectedID.Set("")
			}
		})

		hasWorkers := ui.NewMemo(func() bool {
			return len(state.Workers.Get()) > 0
		})

		selectWorker := func(wid string) {
			if wid != "" {
				if w, ok := findWorkerByID(state.Workers.Peek(), wid); ok && w.Transcript != nil {
					w.Transcript.ScrollToEnd()
				}
			}
			selectedID.Set(wid)
		}

		ui.Show(hasWorkers, func() {
			ui.Dynamic(func() {
				mk := mountKey.Get()
				if mk.id == "" {
					renderSubagentPanelList(t, state, actions, selectWorker)
					return
				}
				renderSubagentPanelDetail(t, state, actions, mk, selectWorker)
			})
		}, func() {
			renderSubagentPanelEmpty(t, t.T(i18n.KeyChatSubagentPanelEmptyDesc))
		})
	})
	return root
}

func renderSubagentPanelEmpty(t kit.Tokens, desc string) {
	p := t.Palette
	ui.Column().Label("Subagent empty state").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(24, 18),
		s.Gap(8),
	).Children(func() {
		ui.Box().Style(
			s.Width(32),
			s.Height(32),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.TextColor(kit.Color(p.TextSub)),
		).Children(func() {
			icons.Render(icons.Agent, 16)
		})
		ui.Text(t.T(i18n.KeyChatSubagentPanelEmptyTitle)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.TextMain)),
		)
		ui.Text(desc).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
			s.TextAlign(s.Center),
		)
	})
}

func renderSubagentPanelList(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	onSelect func(workerID string),
) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	sep := float32(t.Ruler.PanelSeparatorWidth)
	if sep <= 0 {
		sep = 1
	}

	ui.Column().Label("Subagent list").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(0),
	).Children(func() {
		ui.Row().Role(ui.RoleToolbar).Label("Subagent list toolbar").Style(
			s.Width(s.Fill),
			s.Height(34),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(0, 10),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(t.Palette.Outline)),
		).Children(func() {
			ui.Dynamic(func() {
				workers := state.Workers.Get()
				running := 0
				for _, w := range workers {
					if w.Status == "running" {
						running++
					}
				}
				summary := t.Plural(len(workers), i18n.KeyChatWorkerCountSingular, i18n.KeyChatWorkerCountPlural)
				if running > 0 {
					summary = t.Tf(i18n.KeyCommonDRunning, running)
				}
				ui.Text(summary).Style(
					ct.tabularSansStyle(ct.CaptionSize, s.Medium),
					s.TextColor(ct.MutedInk),
					s.SingleLine(true),
				)
			})
			ui.Spacer()
			hasStoppable := ui.NewMemo(func() bool {
				for _, w := range state.Workers.Get() {
					if isWorkerStoppable(w) {
						return true
					}
				}
				return false
			})
			ui.Show(hasStoppable, func() {
				stopAllBtn := ui.Row().Role(ui.RoleButton).Label("Stop all subagents").Focusable().Style(
					s.Height(24),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(0, 8),
					s.Radius(ChatRadiusSM),
					s.TextColor(ct.MutedInk),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
					ct.focusRingAttr(),
				)
				stopAllBtn.OnClick(func() {
					if actions != nil {
						actions.StopAllWorkers()
					}
				})
				stopAllBtn.Children(func() {
					icons.Render(icons.Stop, 12)
					ui.Text(t.T(i18n.KeyChatStopAll)).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
				})
			})
		})

		treeRows := ui.NewMemoFunc(func() []workerTreeRow {
			return buildWorkerTreeRows(state.Workers.Get())
		}, nil)
		treeIDs := ui.NewMemoFunc(func() []string {
			rows := treeRows.Get()
			ids := make([]string, 0, len(rows))
			for _, item := range rows {
				ids = append(ids, item.entry.ID)
			}
			return ids
		}, slices.Equal)

		ui.Column().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Overflow(s.Scroll),
			s.Padding(8),
			s.Gap(4),
		).Children(func() {
			ui.For(treeIDs, func(id string) string { return id }, func(wid string) {
				type listRowData struct {
					entry WorkerEntry
					depth int
				}
				rowMemo := ui.NewMemoFunc(func() listRowData {
					for _, item := range treeRows.Get() {
						if item.entry.ID == wid {
							return listRowData{entry: item.entry, depth: item.depth}
						}
					}
					return listRowData{}
				}, func(a, b listRowData) bool {
					return a.depth == b.depth && sameWorkerRowDisplay(a.entry, b.entry)
				})
				stoppableMemo := ui.NewMemo(func() bool {
					return isWorkerStoppable(rowMemo.Get().entry)
				})

				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(6),
					s.Radius(ChatRadiusMD),
					s.Background(kit.Color(t.Palette.Surface1)),
					s.BorderWidth(sep),
					s.BorderColor(kit.Color(t.Palette.Outline)),
					s.Hover(s.Background(ct.HoverBG)),
					s.Dynamic(func() s.Attr {
						return s.Padding(8, 8, 8, float32(10+rowMemo.Get().depth*14))
					}),
				).Children(func() {
					openBtn := ui.Column().Role(ui.RoleButton).Label(func() string {
						return "Inspect subagent " + rowMemo.Get().entry.Name
					}).Focusable().Style(
						s.Grow(1),
						s.MinWidth(0),
						s.Gap(2),
						s.Cursor(s.CursorPointer),
						ct.focusRingAttr(),
					)
					openBtn.OnClick(func() {
						if onSelect != nil {
							onSelect(wid)
						}
					})
					openBtn.Children(func() {
						ui.Dynamic(func() {
							w := rowMemo.Get().entry
							rct := resolveChatTokens(t, state.FontScale.Get())
							isRunning := strings.ToLower(strings.TrimSpace(w.Status)) == "running" && !isWorkerNeedsAttention(w)
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
								renderWorkerStatusGlyph(rct, w)
								ui.Text(w.Name).Style(
									rct.sansStyle(rct.UISize, s.Medium),
									s.TextColor(rct.StrongInk),
									s.Grow(1),
									s.MinWidth(0),
									s.SingleLine(true),
								)
								statusColor := workerStatusColor(rct, w)
								if isRunning {
									statusColor = rct.MutedInk
								}
								statusEl := ui.Text(workerStatusLabel(t, w)).Style(
									rct.sansStyle(rct.CaptionSize, s.Regular),
									s.TextColor(statusColor),
									s.NoWrap(true),
								)
								applyStaticTextShimmer(statusEl, isRunning, rct)
							})
							if sub := deriveWorkerCardSubtitle(t, w); sub != "" {
								subEl := ui.Text(sub).Style(
									rct.sansStyle(rct.CaptionSize, s.Regular),
									s.TextColor(rct.MutedInk),
									s.SingleLine(true),
								)
								applyStaticTextShimmer(subEl, isRunning, rct)
							}
						})
					})
					ui.Show(stoppableMemo, func() {
						renderSheetIconButton(ct, icons.Stop, t.T(i18n.KeyChatStop), "Stop subagent "+wid, func() {
							if actions != nil {
								actions.StopWorker(wid)
							}
						})
					})
				})
			})
		})
	})
}

func renderSubagentPanelDetail(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	mk subagentMountKey,
	onSelect func(nextID string),
) {
	subID := mk.id
	initWorker, _ := findWorkerByID(state.Workers.Peek(), subID)
	initScale := state.FontScale.Peek()
	curCT := resolveChatTokens(t, initScale)

	ui.Column().Label("Subagent detail panel").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(0),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(6, 10),
			s.BorderWidth(0, 0, curCT.BorderWidth, 0),
			s.BorderColor(curCT.HairlineSubtle),
			s.NoShrink(true),
		).Children(func() {
			renderSheetIconButton(curCT, icons.ChevronLeft, t.T(i18n.KeyChatSubagentBackToList), "Back to subagents", func() {
				if onSelect != nil {
					onSelect("")
				}
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
				ui.Dynamic(func() {
					ct := resolveChatTokens(t, state.FontScale.Get())
					cur, ok := findWorkerByID(state.Workers.Get(), subID)
					if !ok {
						cur = initWorker
					}
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						renderWorkerStatusGlyph(ct, cur)
						ui.Text(cur.Name).Style(
							ct.sansStyle(ct.UISize, s.Semibold),
							s.TextColor(ct.StrongInk),
							s.SingleLine(true),
							s.Grow(1),
							s.MinWidth(0),
						)
					})
					sub := formatSubagentSubtitle(t, cur, mk.transcript)
					ui.Text(sub).Style(
						ct.tabularSansStyle(ct.CaptionSize, s.Regular),
						s.TextColor(ct.MutedInk),
						s.SingleLine(true),
					)
				})
			})
			ui.Dynamic(func() {
				ct := resolveChatTokens(t, state.FontScale.Get())
				if cur, ok := findWorkerByID(state.Workers.Get(), subID); ok && isWorkerStoppable(cur) {
					renderSheetIconButton(ct, icons.Stop, t.T(i18n.KeyChatStop), "Stop subagent "+subID, func() {
						if actions != nil {
							actions.StopWorker(subID)
						}
					})
				}
			})
		})

		renderSubagentCrossAttentionBanner(t, state, subID, func(peerID string) {
			if onSelect != nil {
				onSelect(peerID)
			}
		})
		renderSubagentTranscriptAndPrompt(t, state, actions, mk, initScale, false, func() float32 {
			return 240
		})
	})
}

type TerminalChatOverlayProps struct {
	Tokens              kit.Tokens
	State               *SessionState
	Actions             ChatActions
	TerminalLabel       string
	OnShowTerminal      func()
	MatchEffortShortcut func(ev ui.KeyEvent) int
}

// TerminalChatOverlay wraps ChatView as a live PTY cover without adding a duplicate top header.
func TerminalChatOverlay(props TerminalChatOverlayProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	scale := DefaultFontScale
	if props.State != nil {
		scale = props.State.FontScale.Peek()
	}
	ct := resolveChatTokens(t, scale)

	root := ui.Box().Role(ui.RoleRegion).Label("Terminal chat overlay").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(ct.CanvasBG),
	)
	root.Children(func() {
		ChatView(ChatViewProps{
			Tokens:              t,
			State:               props.State,
			Actions:             props.Actions,
			OnClose:             props.OnShowTerminal,
			MatchEffortShortcut: props.MatchEffortShortcut,
		})
	})
	return root
}
