package chat

import (
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// TranscriptProps configures the virtualized native chat transcript list.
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
			s.Dynamic(func() s.Attr {
				maxW := ContentWidthPX(state.ContentWidth.Get())
				if maxW <= 0 {
					return s.MaxWidth(s.Percent(100))
				}
				return s.MaxWidth(maxW)
			}),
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
					}).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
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
					s.Gap(6),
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
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				})
			})

			showJump := ui.NewMemo(func() bool {
				return ShouldShowJumpToLatest(list.AtEnd(), state.Scroll.Y(), state.Scroll.MaxY())
			})
			ui.Show(showJump, func() {
				jumpBtn := ui.Row().Role(ui.RoleButton).Label("Jump to latest").Focusable().Style(
					s.Position(s.Absolute),
					s.Bottom(12),
					s.Right(16),
					s.ZIndex(5),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(6, 10),
					s.Radius(14),
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.Surface3))),
				)
				jumpBtn.OnClick(func() { list.ScrollToEnd() })
				jumpBtn.Children(func() {
					ui.Text("Jump to latest").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextMain)),
					)
					icons.Render(icons.ChevronDown, 12)
				})
			})
		})
	})

	return viewport
}
