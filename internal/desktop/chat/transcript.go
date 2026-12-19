package chat

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type TranscriptProps struct {
	Tokens       kit.Tokens
	State        *SessionState
	Actions      ChatActions
	MarkdownOpts *markdown.Options
	OnRowMounted func(id string)
}

// RenderTranscript mounts the virtualized ui.List with FollowEnd, Smooth
// FollowAnimation, HoldPlace support, MadeWhileShown diff deferral, top
// history prefetching, and the floating Jump to latest button.
func RenderTranscript(props TranscriptProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	r := t.Ruler
	state := props.State
	if state == nil {
		state = NewSessionState("default", "Chat")
	}
	mdOpts := props.MarkdownOpts
	if mdOpts == nil {
		mdOpts, _ = BuildChatMarkdownOptions(t, state.FontScale.Peek(), props.Actions, nil)
	}

	foldMemo := ui.NewMemoFunc(func() TurnFoldResult {
		rows := state.Rows.Get()
		settled := setToMap(state.SettledTurns)
		expanded := setToMap(state.ExpandedTurns)
		return ComputeTurnFold(rows, settled, expanded)
	}, nil)

	visibleRows := ui.NewMemoFunc(func() []*MessageRow {
		rows := state.Rows.Get()
		fold := foldMemo.Get()
		if len(fold.FoldedRowIDs) == 0 {
			return rows
		}
		out := make([]*MessageRow, 0, len(rows))
		for _, row := range rows {
			if row != nil && !fold.FoldedRowIDs[row.ID] {
				out = append(out, row)
			}
		}
		return out
	}, nil)

	loader := NewTopLoader(DefaultHistoryPageItems, func(cursor string, limit int) {
		if props.Actions != nil {
			props.Actions.LoadOlderHistory(cursor, limit)
		}
	})

	viewport := ui.Box().Role(ui.RoleRegion).Label("Chat transcript viewport").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(0),
		s.Align(s.Center),
		s.Overflow(s.Clip),
	)

	viewport.Children(func() {
		col := ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.MinHeight(0),
			s.Padding(0, float32(r.PanelRadius)*2),
			contentWidthMaxAttr(state),
		)

		col.Children(func() {
			sentinelVisible := ui.NewSignal(false)
			nearTopSig := ui.NewSignal(false)
			ui.Show(func() bool {
				return state.HasOlderHistory.Get() && (state.LoadingOlder.Get() || nearTopSig.Get())
			}, func() {
				sentinel := ui.Row().Role(ui.RoleStatus).Label("Older history sentinel").Style(
					s.Width(s.Fill),
					s.Justify(s.Center),
					s.Padding(6, 0),
				)
				inView := sentinel.InView(ui.InViewOptions{Amount: 0})
				ui.Watch(inView.Get, func(v, _ bool) {
					sentinelVisible.Set(v)
				})
				ui.OnCleanup(func() {
					sentinelVisible.Set(false)
				})
				sentinel.Children(func() {
					ui.Text(func() string {
						if state.LoadingOlder.Get() {
							return "Loading earlier messages..."
						}
						return "Load earlier messages"
					}).Style(chatMonoMicroAttrs(t, "Load earlier messages"), s.TextColor(kit.Color(p.TextSub)))
				})
			})

			ui.Show(func() bool {
				return len(visibleRows.Get()) == 0
			}, func() {
				renderChatEmptyState(t, state, props.Actions)
			})

			list := ui.List(visibleRows, func(row *MessageRow) string {
				return row.ID
			}, func(row *MessageRow, _ ui.ListRow) {
				renderMessageRow(t, state, mdOpts, props.Actions, foldMemo, row, props.OnRowMounted)
			}).
				FollowEnd().
				FollowAnimation(ui.Smooth).
				MadeWhileShown(func(row *MessageRow) bool { return row.HasHeavyDiff() }).
				EstimatedRowHeight(96).
				Overscan(4).
				Label("Chat messages").
				Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					s.Justify(s.End),
					s.Gap(8),
				)
			list.TrackScroll(state.Scroll)
			state.listRef.Store(list)
			state.listMountSeq.Add(1)
			ui.OnCleanup(func() {
				state.listRef.CompareAndSwap(list, nil)
			})

			bindTopLoaderEffect(state, loader, list, sentinelVisible, nearTopSig)

			ui.Show(func() bool { return state.ActivityLine.Get() != "" }, func() {
				ui.Row().Role(ui.RoleStatus).Label("Turn activity").Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(4, 2),
					s.NoShrink(true),
				).Children(func() {
					ui.Text(state.ActivityLine.Get).Style(
						s.Dynamic(func() s.Attr {
							return chatMonoMicroAttrs(t, state.ActivityLine.Get())
						}),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				})
			})

			showJump := ui.NewMemo(func() bool {
				return ShouldShowJumpToLatest(list.AtEnd(), state.Scroll.Y(), state.Scroll.MaxY())
			})
			ui.Show(showJump, func() {
				jumpBG := kit.Color(p.Surface2)
				if p.Raw.IsLight {
					jumpBG = kit.ElevatedSurface(p)
				}
				jumpBtn := ui.Row().Role(ui.RoleButton).Label("Jump to latest").Focusable().Style(
					chatSurfaceAttrs(
						t,
						jumpBG,
						kit.PopoverBorder(p),
						kit.RadiusMD,
						s.Position(s.Absolute),
						s.Bottom(12),
						s.Right(16),
						s.ZIndex(5),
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
				jumpBtn.OnClick(func() { list.ScrollToEnd() })
				jumpBtn.Children(func() {
					compactText(t, "Jump to latest", kit.Color(p.TextMain), s.FontWeight(s.Medium), s.NoWrap(true))
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.ChevronDown, kit.IconSizeMicro)
					})
				})
			})
		})
	})

	return viewport
}

func renderChatEmptyState(t kit.Tokens, state *SessionState, actions ChatActions) {
	p := t.Palette
	ui.Column().Role(ui.RoleRegion).Label("Chat empty state").Style(
		s.Position(s.Absolute),
		s.Top(0),
		s.Right(0),
		s.Bottom(0),
		s.Left(0),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(24, 24, 48, 24),
	).Children(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(420),
			s.Align(s.Center),
			s.Gap(14),
		).Children(func() {
			ui.Dynamic(func() {
				curAgent := effectiveAgentID(state.AgentID.Get())
				heading := strings.TrimSpace(state.BotHomeName.Get())
				if heading == "" {
					heading = strings.TrimSpace(state.Title.Get())
				}
				if heading == "" {
					heading = "New Chat"
				}
				ui.Box().Style(
					s.Size(48),
					s.Radius(kit.RadiusLG),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.TextColor(kit.Color(p.TextMain)),
				).Children(func() {
					icons.Render(agentIconName(curAgent), 22)
				})
				ui.Column().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
					ui.Text(heading).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(t.UIFont.Size+5),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
					modelLbl := strings.TrimSpace(state.ModelLabel.Get())
					if modelLbl == "" {
						modelLbl = "Default"
					}
					sub := AgentDisplayName(curAgent) + " \u00b7 " + modelLbl
					errTxt := strings.TrimSpace(state.ModelsError.Get())
					if state.ModelsLoading.Get() {
						sub = "Loading " + AgentDisplayName(curAgent) + " models..."
					} else if errTxt != "" {
						sub = AgentDisplayName(curAgent) + " CLI not found on PATH"
					}
					ui.Text(sub).Style(chatMonoMicroAttrs(t, sub), s.TextColor(kit.Color(p.TextSub)))
				})

				if strings.TrimSpace(state.ModelsError.Get()) != "" {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    "Switch CLI or model",
						Label:   "Open model selector",
						Icon:    icons.Swap,
						Variant: kit.ButtonSecondary,
						Compact: true,
						OnClick: func() { openModelPicker(state, actions) },
					})
				}
			})

			hint := "Enter to send \u00b7 @ files \u00b7 / commands"
			ui.Text(hint).Style(
				chatMonoMicroAttrs(t, hint),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})
	})
}
