package chat

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// MessageRailMinWidthPX is the minimum container width below which the right
	// MessageRail automatically hides.
	MessageRailMinWidthPX float32 = 512
	// ShortChatRailThreshold switches the rail from compact tick previews to a
	// searchable jump list when outline entries exceed this count.
	ShortChatRailThreshold = 12
	// MaxVisibleRailTicks bounds the number of rendered tick marks in the rail.
	MaxVisibleRailTicks = 24
)

// OutlineEntry represents one message anchor displayed in the right MessageRail,
// backed by chat_outline_cache or derived from loaded user turns.
type OutlineEntry struct {
	MessageID string
	Sequence  int64
	Role      Role
	Title     string
	Preview   string
}

// EffectiveOutline returns host-cached outline entries when populated, otherwise
// derives entries from user rows currently loaded in state.
func EffectiveOutline(state *SessionState) []OutlineEntry {
	if state == nil {
		return nil
	}
	if cached := state.Outline.Get(); len(cached) > 0 {
		return cached
	}
	rows := state.Rows.Get()
	var out []OutlineEntry
	var seq int64
	for _, r := range rows {
		if r == nil || r.Role != RoleUser {
			continue
		}
		seq++
		txt := strings.TrimSpace(r.Text.Peek())
		title := firstSnippetLines(txt, 1)
		if title == "" {
			title = "Message " + r.ID
		}
		out = append(out, OutlineEntry{
			MessageID: r.ID,
			Sequence:  seq,
			Role:      r.Role,
			Title:     title,
			Preview:   txt,
		})
	}
	return out
}

// RailStepIndex computes the next focused entry index for single-tab-stop
// vertical keyboard navigation (Up/Down/Home/End).
func RailStepIndex(key ui.Key, index, count int) (int, bool) {
	if count <= 0 {
		return 0, false
	}
	switch key {
	case ui.KeyUp:
		if index <= 0 {
			return 0, true
		}
		return index - 1, true
	case ui.KeyDown:
		if index >= count-1 {
			return count - 1, true
		}
		return index + 1, true
	case ui.KeyHome:
		return 0, true
	case ui.KeyEnd:
		return count - 1, true
	default:
		return index, false
	}
}

// SelectRailTicks down-samples entries to at most maxTicks while preserving the
// first, last, and active entry indices.
func SelectRailTicks(entries []OutlineEntry, activeIdx, maxTicks int) []int {
	n := len(entries)
	if n == 0 {
		return nil
	}
	if maxTicks <= 0 || n <= maxTicks {
		out := make([]int, n)
		for i := range n {
			out[i] = i
		}
		return out
	}
	picked := make(map[int]bool, maxTicks+1)
	picked[0] = true
	picked[n-1] = true
	if activeIdx >= 0 && activeIdx < n {
		picked[activeIdx] = true
	}
	step := float64(n-1) / float64(max(maxTicks-1, 1))
	for i := 0; i < maxTicks; i++ {
		idx := int(float64(i)*step + 0.5)
		if idx >= n {
			idx = n - 1
		}
		picked[idx] = true
	}
	out := make([]int, 0, len(picked))
	for i := 0; i < n; i++ {
		if picked[i] {
			out = append(out, i)
		}
	}
	return out
}

// RenderMessageRail mounts the right-edge MessageRail that auto-hides below
// 512px width, supports single tab-stop + Arrow/Home/End/Enter navigation, and
// adapts between compact tick previews (short chats) and a searchable jump list
// (long chats).
func RenderMessageRail(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	containerWidth ui.Reader[float32],
) {
	if state == nil {
		return
	}
	p := t.Palette
	r := t.Ruler
	focusedIdx := ui.NewSignal(0)
	previewOpen := ui.NewSignal(false)
	jumpListOpen := ui.NewSignal(false)
	searchQuery := ui.NewSignal("")

	showRail := ui.NewMemo(func() bool {
		if containerWidth != nil && containerWidth.Get() < MessageRailMinWidthPX {
			return false
		}
		return len(EffectiveOutline(state)) > 0
	})

	jumpTo := func(ent OutlineEntry) {
		state.ActiveOutlineID.Set(ent.MessageID)
		if !state.RevealRow(ent.MessageID) && actions != nil {
			actions.JumpToOutline(ent)
		}
	}

	ui.Watch(state.ActiveOutlineID.Get, func(activeID, _ string) {
		if activeID == "" {
			return
		}
		entries := ui.Untrack(func() []OutlineEntry { return EffectiveOutline(state) })
		for i, e := range entries {
			if e.MessageID == activeID {
				if focusedIdx.Peek() != i {
					focusedIdx.Set(i)
				}
				return
			}
		}
	})

	ui.Show(showRail, func() {
		rail := ui.Column().Role(ui.RoleRegion).Label("Message rail").Focusable().Style(
			s.Position(s.Absolute),
			s.Top(12),
			s.Bottom(12),
			s.Right(6),
			s.ZIndex(4),
			s.Width(28),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(4),
			s.Padding(6, 4),
			s.Radius(10),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		)

		rail.OnKey(func(ev ui.KeyEvent) bool {
			entries := ui.Untrack(func() []OutlineEntry { return EffectiveOutline(state) })
			if len(entries) == 0 {
				return false
			}
			cur := min(max(focusedIdx.Peek(), 0), len(entries)-1)
			if next, ok := RailStepIndex(ev.Key, cur, len(entries)); ok {
				focusedIdx.Set(next)
				if len(entries) > ShortChatRailThreshold {
					jumpListOpen.Set(true)
				} else {
					previewOpen.Set(true)
				}
				return true
			}
			switch ev.Key {
			case ui.KeyEnter:
				jumpTo(entries[cur])
				previewOpen.Set(false)
				jumpListOpen.Set(false)
				return true
			case ui.KeyEscape:
				previewOpen.Set(false)
				jumpListOpen.Set(false)
				return true
			}
			return false
		})

		rail.Children(func() {
			ui.Dynamic(func() {
				entries := EffectiveOutline(state)
				if len(entries) == 0 {
					return
				}
				longMode := len(entries) > ShortChatRailThreshold
				curIdx := min(max(focusedIdx.Get(), 0), len(entries)-1)
				tickIndices := SelectRailTicks(entries, curIdx, MaxVisibleRailTicks)
				for _, idx := range tickIndices {
					ent := entries[idx]
					isActive := idx == curIdx
					w := float32(10)
					bg := p.Outline
					if isActive {
						w = 16
						bg = p.Raw.Accent
					}
					tick := ui.Box().Role(ui.RoleButton).Label("Rail tick "+ent.MessageID).Style(
						s.Width(w),
						s.Height(4),
						s.Radius(2),
						s.Background(kit.Color(bg)),
						s.Cursor(s.CursorPointer),
					)
					tickIdx := idx
					tick.OnClick(func() {
						focusedIdx.Set(tickIdx)
						if longMode {
							jumpListOpen.Set(true)
							return
						}
						previewOpen.Set(true)
						jumpTo(ent)
					})
				}

				if longMode {
					searchBtn := ui.Row().Role(ui.RoleButton).Label("Open message jump list").Style(
						s.Padding(2),
						s.Radius(4),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.Surface2))),
					)
					searchBtn.OnClick(func() {
						jumpListOpen.Set(!jumpListOpen.Peek())
					})
					searchBtn.Children(func() {
						icons.Render(icons.Search, 11)
					})
				}
			})
		})

		ui.Show(previewOpen, func() {
			ui.AttachTo(rail, ui.Placement{Side: ui.SideLeft, Align: s.Center, Offset: 8}, func(panel ui.Element) {
				panel.Role(ui.RoleStatus).Label("Rail preview").KeepFocus().Style(
					s.MaxWidth(240),
					s.Padding(8),
					s.Gap(4),
					s.Radius(float32(r.ControlRadius)),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
				)
				ui.Dynamic(func() {
					entries := EffectiveOutline(state)
					if len(entries) == 0 {
						return
					}
					idx := min(max(focusedIdx.Get(), 0), len(entries)-1)
					ent := entries[idx]
					ui.Text(fmt.Sprintf("%d / %d", idx+1, len(entries))).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextHint)),
					)
					ui.Text(ent.Title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
			})
		})

		ui.Show(jumpListOpen, func() {
			ui.AttachTo(rail, ui.Placement{Side: ui.SideLeft, Align: s.Center, Offset: 8}, func(panel ui.Element) {
				panel.Role(ui.RoleDialog).Label("Rail jump list").OnKey(func(ev ui.KeyEvent) bool {
					if ev.Key == ui.KeyEscape {
						jumpListOpen.Set(false)
						return true
					}
					return false
				}).Style(
					s.Width(280),
					s.MaxHeight(300),
					s.Padding(8),
					s.Gap(6),
					s.Radius(float32(r.ControlRadius)),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
				)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
					ui.TextInput(searchQuery).Placeholder("Filter messages...").Label("Filter rail messages").Style(
						kit.ApplyUIFont(t.UIFont),
						s.Grow(1),
						s.Padding(4, 6),
						s.Radius(float32(r.ControlRadius)),
						s.Background(kit.Color(p.Raw.Background)),
						s.TextColor(kit.Color(p.TextMain)),
						s.BorderWidth(float32(r.PanelSeparatorWidth)),
						s.BorderColor(kit.Color(p.Outline)),
					)
					codeHeaderAction(t, icons.Close, "", "Close jump list", func() {
						jumpListOpen.Set(false)
					})
				})
				ui.Column().Style(s.Width(s.Fill), s.MaxHeight(220), s.Overflow(s.Scroll), s.Gap(3)).Children(func() {
					ui.Dynamic(func() {
						q := strings.ToLower(strings.TrimSpace(searchQuery.Get()))
						entries := EffectiveOutline(state)
						for i, e := range entries {
							ent := e
							if q != "" && !strings.Contains(strings.ToLower(ent.Title+" "+ent.Preview), q) {
								continue
							}
							btn := ui.Row().Role(ui.RoleButton).Label("Jump "+ent.MessageID).Focusable().Style(
								s.Width(s.Fill),
								s.Align(s.Center),
								s.Gap(6),
								s.Padding(4, 6),
								s.Radius(float32(r.ControlRadius)),
								s.Cursor(s.CursorPointer),
								s.Hover(s.Background(kit.Color(p.Surface2))),
							)
							idx := i
							btn.OnClick(func() {
								focusedIdx.Set(idx)
								jumpListOpen.Set(false)
								jumpTo(ent)
							})
							btn.Children(func() {
								kit.TabularText(
									fmt.Sprintf("#%d", i+1),
									kit.ApplyUIFont(t.UIFont),
									s.FontSize(kit.CompactFontSize(t.UIFont)),
									s.TextColor(kit.Color(p.TextHint)),
								)
								ui.Text(ent.Title).Style(
									kit.ApplyUIFont(t.UIFont),
									s.FontSize(kit.CompactFontSize(t.UIFont)),
									s.TextColor(kit.Color(p.TextMain)),
									s.Grow(1),
									s.MinWidth(0),
									s.SingleLine(true),
								)
							})
						}
					})
				})
			})
		})
	})
}
