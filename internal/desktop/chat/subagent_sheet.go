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
			chatSurfaceAttrs(
				t,
				chatPopoverBG(p),
				kit.Color(p.Outline),
				kit.RadiusMD,
				s.Position(s.Absolute),
				s.Bottom(12),
				s.Left(16),
				s.ZIndex(6),
				s.MinHeight(32),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(6, 12),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface3))),
				kit.PopoverShadow(p),
				kit.FocusRing(t),
			)...,
		)
		pill.OnClick(func() { open.Set(!open.Peek()) })
		pill.Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Agent, 15)
			})
			compactText(t, pillLabel, kit.Color(p.TextMain), s.FontWeight(s.Medium), s.FontFeatures(kit.TabularFeature), s.NoWrap(true))
		})

		ui.PopoverBase(pill, open, func(panel ui.Element) {
			panel.KeepFocus().Style(chatPopoverAttrs(t, 8, 6, s.MinWidth(260))...)
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				kit.MicroLabel(t, "Workers & Background Tasks")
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
					s.Radius(kit.RadiusSM),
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
						compactText(t, w.Name, kit.Color(p.TextMain), s.FontWeight(s.Medium), s.SingleLine(true))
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
		}, ui.Placement{Side: ui.SideTop, Offset: 6})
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
			s.Background(kit.DialogScrim(p)),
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
				s.Radius(kit.RadiusLG, kit.RadiusLG, 0, 0),
				s.Overflow(s.Clip),
				kit.DialogShadow(p),
				s.Dynamic(func() s.Attr {
					pct := SubagentSheetHeightPercent(containerSize.Get().Height)
					return s.Height(s.Percent(pct))
				}),
			)

			sheet.Children(func() {
				ui.Row().Style(
					headerBarAttrs(
						t,
						kit.Color(p.Surface1),
						kit.Color(p.Outline),
						s.Gap(6),
						s.Padding(6, pad),
					)...,
				).Children(func() {
					lightboxHeaderAction(t, icons.ChevronLeft, "Main agent", "Back to main agent", func() {
						state.CloseSubagent()
					})
					ui.Dynamic(func() {
						workers := state.Workers.Get()
						for _, w := range workers {
							item := w
							active := item.ID == subID
							bg := kit.Color(p.Surface2)
							border := kit.Color(p.Outline)
							fg := kit.Color(p.TextSub)
							weight := s.Regular
							if active {
								bg = kit.AccentFill(p).Alpha(0.14)
								border = kit.AccentFill(p)
								fg = chatAccentText(p, p.Surface1)
								weight = s.Medium
							}
							tab := ui.Row().Role(ui.RoleTab).Label(item.Name).AccessSelected(active).Focusable().Style(
								chatSurfaceAttrs(
									t,
									bg,
									border,
									kit.RadiusSM,
									s.MinHeight(kit.IconButtonCompact),
									s.Align(s.Center),
									s.Padding(4, 10),
									s.NoShrink(true),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(kit.Color(p.Surface3)), s.TextColor(kit.Color(p.TextMain))),
									kit.FocusRing(t),
								)...,
							)
							tab.OnClick(func() { state.OpenSubagent(item.ID) })
							tab.Children(func() {
								compactText(t, item.Name, fg, s.FontWeight(weight), s.NoWrap(true))
							})
						}
					})
					ui.Spacer()
					ui.Dynamic(func() {
						if cur, ok := findWorkerByID(state.Workers.Get(), subID); ok && cur.Status == "running" {
							lightboxHeaderAction(t, icons.Stop, "Stop", "Stop subagent "+subID, func() {
								if actions != nil {
									actions.StopWorker(subID)
								}
							})
						}
					})
					kit.CloseButton(t, "Close subagent sheet", kit.IconButtonStandard, func() {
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
						headerBarAttrs(
							t,
							kit.Color(p.Surface2),
							kit.Color(p.StatusWarning).Alpha(0.55),
							s.Gap(8),
							s.Padding(5, pad),
						)...,
					).Children(func() {
						compactText(t, bannerName+" needs you", chatStatusText(p.StatusWarning, p.Surface2), s.FontWeight(s.Medium))
						ui.Spacer()
						promptActionButton(t, "Show", "Show "+bannerName, buttonPrimary, func() {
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
						}, resolveSessionPrompt(state, actions))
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
			headerBarAttrs(
				t,
				kit.Color(p.Surface2),
				kit.Color(p.Outline),
				s.Height(38),
				s.NoShrink(true),
				s.Gap(8),
				s.Padding(0, 12),
			)...,
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Terminal, 15)
			})
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "Live PTY Cover", Tone: kit.BadgeMuted})
			ui.Text(termLabel).Style(
				kit.MonoMicroAttrs(t, termLabel),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			kit.Button(kit.ButtonProps{
				Tokens:   t,
				Text:     "Show terminal",
				Label:    "Show underlying terminal",
				Icon:     icons.Terminal,
				IconSize: 15,
				Variant:  kit.ButtonGhost,
				Compact:  true,
				OnClick: func() {
					if props.OnShowTerminal != nil {
						props.OnShowTerminal()
					}
				},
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
