package chat

import (
	"fmt"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// SubagentSheetFullHeightThresholdPX expands the sheet to 100% below 400px.
	SubagentSheetFullHeightThresholdPX float32 = 400
)

// SubagentSheetHeightPercent returns 100 when containerHeight < 400px, else 80.
func SubagentSheetHeightPercent(containerHeight float32) float32 {
	if containerHeight > 0 && containerHeight < SubagentSheetFullHeightThresholdPX {
		return 100
	}
	return 80
}

// FindCrossAgentAttention returns another worker (not equal to activeID) that
// currently requires user attention, if any.
func FindCrossAgentAttention(workers []WorkerEntry, activeID string) (WorkerEntry, bool) {
	for _, w := range workers {
		if w.ID != activeID && (w.NeedsAttention || w.Status == "needs-you") {
			return w, true
		}
	}
	return WorkerEntry{}, false
}

// RenderWorkerDockRoster mounts the floating worker/background-task pill and
// expandable grouped popover above the dock.
func RenderWorkerDockRoster(t kit.Tokens, state *SessionState, actions ChatActions) {
	p := t.Palette
	r := t.Ruler
	open := ui.NewSignal(false)

	ui.Dynamic(func() {
		workers := state.Workers.Get()
		if len(workers) == 0 {
			return
		}
		running, needsYou := 0, 0
		for _, w := range workers {
			if w.Status == "running" {
				running++
			}
			if w.NeedsAttention || w.Status == "needs-you" {
				needsYou++
			}
		}
		pillLabel := fmt.Sprintf("%d workers", len(workers))
		if needsYou > 0 {
			pillLabel = fmt.Sprintf("%d needs you \u00b7 %d active", needsYou, len(workers))
		} else if running > 0 {
			pillLabel = fmt.Sprintf("%d running", running)
		}

		pill := ui.Row().Role(ui.RoleButton).Label("Worker dock roster").Focusable().Style(
			s.Position(s.Absolute),
			s.Bottom(12),
			s.Left(16),
			s.ZIndex(6),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(5, 10),
			s.Radius(14),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
		)
		pill.OnClick(func() { open.Set(!open.Peek()) })
		pill.Children(func() {
			icons.Render(icons.Agent, 13)
			ui.Text(pillLabel).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})

		ui.Show(open, func() {
			ui.AttachTo(pill, ui.Placement{Side: ui.SideTop, Offset: 6}, func(panel ui.Element) {
				panel.Style(
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.Radius(float32(r.PanelRadius)),
					s.Padding(8),
					s.Gap(6),
					s.MinWidth(260),
				)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text("Workers & Background Tasks").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
					ui.Spacer()
					codeHeaderAction(t, icons.Stop, "Stop all", "Stop all workers", func() {
						open.Set(false)
						if actions != nil {
							actions.StopAllWorkers()
						}
					})
				})
				for _, entry := range workers {
					w := entry
					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(6),
						s.Padding(4, 6),
						s.Radius(float32(r.ControlRadius)),
						s.Background(kit.Color(p.Surface2)),
					).Children(func() {
						openRow := ui.Row().Role(ui.RoleButton).Label("Open worker "+w.Name).Focusable().Style(
							s.Grow(1),
							s.MinWidth(0),
							s.Align(s.Center),
							s.Gap(6),
							s.Cursor(s.CursorPointer),
						)
						openRow.OnClick(func() {
							open.Set(false)
							state.OpenSubagent(w.ID)
						})
						openRow.Children(func() {
							ui.Text(w.Name).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.FontWeight(s.Medium),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							tone := kit.BadgeMuted
							if w.NeedsAttention || w.Status == "needs-you" {
								tone = kit.BadgeWarning
							} else if w.Status == "running" {
								tone = kit.BadgeAccent
							}
							kit.Badge(kit.BadgeProps{Tokens: t, Text: w.Status, Tone: tone})
						})
						if w.Status == "running" || w.NeedsAttention {
							codeHeaderAction(t, icons.Stop, "Stop", "Stop worker "+w.ID, func() {
								if actions != nil {
									actions.StopWorker(w.ID)
								}
							})
						}
					})
				}
			})
		})
	})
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

// RenderSubagentSheet mounts the 80%-height (100% if <400px) subagent overlay
// while keeping both main and subagent ui.List transcripts mounted with
// preserved ScrollState across worker status ticks and prompt updates.
func RenderSubagentSheet(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	containerSize ui.Reader[ui.Size],
) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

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

	ui.Dynamic(func() {
		mk := mountKey.Get()
		if mk.id == "" {
			return
		}
		subID := mk.id
		initWorker, _ := findWorkerByID(state.Workers.Peek(), subID)

		backdrop := ui.Box().Role(ui.RoleDialog).Label("Subagent sheet "+initWorker.Name).Style(
			s.Position(s.Absolute),
			s.Top(0),
			s.Right(0),
			s.Bottom(0),
			s.Left(0),
			s.ZIndex(20),
			s.Justify(s.End),
			s.Background(kit.Color(p.Raw.Background).Alpha(0.55)),
		)
		backdrop.OnKey(func(k ui.KeyEvent) bool {
			if k.Key == ui.KeyEscape && k.Mods == 0 {
				state.CloseSubagent()
				return true
			}
			return false
		})

		backdrop.Children(func() {
			sheet := ui.Column().Label("Subagent sheet panel").Style(
				s.Width(s.Fill),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
				s.BorderColor(kit.Color(p.Outline)),
				s.Radius(pad, pad, 0, 0),
				s.Overflow(s.Clip),
				s.Dynamic(func() s.Attr {
					pct := SubagentSheetHeightPercent(containerSize.Get().Height)
					return s.Height(s.Percent(pct))
				}),
			)

			sheet.Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(6, pad),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					codeHeaderAction(t, icons.ChevronLeft, "Main agent", "Back to main agent", func() {
						state.CloseSubagent()
					})
					ui.Dynamic(func() {
						workers := state.Workers.Get()
						for _, w := range workers {
							item := w
							tone := kit.BadgeMuted
							if item.ID == subID {
								tone = kit.BadgeAccent
							}
							b := kit.Badge(kit.BadgeProps{Tokens: t, Text: item.Name, Tone: tone})
							b.OnClick(func() { state.OpenSubagent(item.ID) })
						}
					})
					ui.Spacer()
					ui.Dynamic(func() {
						if cur, ok := findWorkerByID(state.Workers.Get(), subID); ok && cur.Status == "running" {
							codeHeaderAction(t, icons.Stop, "Stop", "Stop subagent "+subID, func() {
								if actions != nil {
									actions.StopWorker(subID)
								}
							})
						}
					})
					codeHeaderAction(t, icons.Close, "Close", "Close subagent sheet", func() {
						state.CloseSubagent()
					})
				})

				ui.Dynamic(func() {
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
					bannerName := "Main agent"
					if hasPeer {
						bannerName = peer.Name
					}
					ui.Row().Role(ui.RoleStatus).Label("Cross-agent attention banner").Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(8),
						s.Padding(5, pad),
						s.Background(kit.Color(p.Surface2)),
						s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
						s.BorderColor(kit.Color(p.StatusWarning)),
					).Children(func() {
						ui.Text(bannerName+" needs you").Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.StatusWarning)),
						)
						ui.Spacer()
						promptActionButton(t, "Show", "Show "+bannerName, true, false, func() {
							if hasPeer {
								state.OpenSubagent(peer.ID)
							} else {
								state.CloseSubagent()
							}
						})
					})
				})

				if mk.transcript != nil {
					RenderTranscript(TranscriptProps{
						Tokens:  t,
						State:   mk.transcript,
						Actions: actions,
					})
				} else {
					ui.Dynamic(func() {
						cur, _ := findWorkerByID(state.Workers.Get(), subID)
						ui.Box().Style(s.Grow(1), s.Padding(pad)).Children(func() {
							ui.Text(cur.Summary).Style(
								kit.ApplyUIFont(t.UIFont),
								s.TextColor(kit.Color(p.TextSub)),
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
					ui.Box().Style(s.Width(s.Fill), s.Padding(pad)).Children(func() {
						RenderPromptCard(t, cs, func() float32 {
							h := containerSize.Get().Height
							sheetH := h * (SubagentSheetHeightPercent(h) / 100)
							if capH := sheetH * 0.5; capH > 0 {
								return capH
							}
							return 220
						}, func(res PromptResolution) {
							state.ActivePrompt.Set(nil)
							if actions != nil {
								actions.ResolvePrompt(res)
							}
						})
					})
				})
			})
		})
	})
}

// TerminalChatOverlayProps configures the Path B live PTY cover wrapper view.
type TerminalChatOverlayProps struct {
	Tokens         kit.Tokens
	State          *SessionState
	Actions        ChatActions
	TerminalLabel  string
	OnShowTerminal func()
}

// TerminalChatOverlay wraps ChatView as a Path B live PTY cover with a compact
// return-to-terminal banner.
func TerminalChatOverlay(props TerminalChatOverlayProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	r := t.Ruler
	termLabel := props.TerminalLabel
	if termLabel == "" {
		termLabel = "Live Terminal PTY"
	}

	root := ui.Column().Role(ui.RoleRegion).Label("Terminal chat overlay").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(kit.Color(p.Raw.Background)),
	)
	root.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(4, float32(r.PanelRadius)),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			icons.Render(icons.Terminal, 14)
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "Live PTY Cover", Tone: kit.BadgeAccent})
			ui.Text(termLabel).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.SingleLine(true),
			)
			promptActionButton(t, "Show terminal", "Show underlying terminal", false, false, func() {
				if props.OnShowTerminal != nil {
					props.OnShowTerminal()
				}
			})
		})

		ChatView(ChatViewProps{
			Tokens:  t,
			State:   props.State,
			Actions: props.Actions,
		})
	})
	return root
}
