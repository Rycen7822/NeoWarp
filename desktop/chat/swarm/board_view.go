package swarm

import (
	"fmt"
	"slices"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

const boardPostPreviewRunes = 420

type boardListEntry struct {
	key          string
	isNewDivider bool
	post         swarmcore.Post
	group        swarmcore.MemberGroup
}

func boardListEntriesEqual(a, b []boardListEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].key != b[i].key ||
			a[i].isNewDivider != b[i].isNewDivider ||
			a[i].group != b[i].group ||
			a[i].post.Seq != b[i].post.Seq ||
			a[i].post.Agent != b[i].post.Agent ||
			a[i].post.Text != b[i].post.Text ||
			a[i].post.Time != b[i].post.Time ||
			a[i].post.HasAllMention != b[i].post.HasAllMention ||
			!slices.Equal(a[i].post.Recipients, b[i].post.Recipients) {
			return false
		}
	}
	return true
}

func renderBoardTab(t kit.Tokens, st *PanelState, actions Actions) {
	p := t.Palette
	sep := max(float32(1), float32(t.Ruler.PanelSeparatorWidth))
	mdOpts := buildSwarmMarkdownOptions(t, actions)

	entriesMemo := ui.NewMemoFunc(func() []boardListEntry {
		snap := st.Snapshot.Get()
		query := st.BoardQuery.Get()
		actor := st.BoardFilterActor.Get()
		briefOnly := st.BoardBriefOnly.Get()
		posts := filterBoardPosts(snap.Posts, query, actor, briefOnly)
		if len(posts) == 0 {
			return nil
		}
		memberGroups := make(map[string]swarmcore.MemberGroup, len(snap.Members))
		for _, m := range snap.Members {
			memberGroups[m.Name] = m.Group
		}
		lastRead := coordinatorLastReadSeq(snap)
		newShown := false
		out := make([]boardListEntry, 0, len(posts)+1)
		for _, post := range posts {
			if !newShown && lastRead > 0 && lastRead < snap.TotalPosts && post.Seq > lastRead {
				newShown = true
				out = append(out, boardListEntry{
					key:          "new-divider",
					isNewDivider: true,
				})
			}
			out = append(out, boardListEntry{
				key:   fmt.Sprintf("post:%d", post.Seq),
				post:  post,
				group: memberGroups[post.Agent],
			})
		}
		return out
	}, boardListEntriesEqual)
	isEmpty := ui.NewMemo(func() bool {
		return len(entriesMemo.Get()) == 0
	})

	var boardList *ui.ListElement[boardListEntry, string]
	onFollowToggle := func() {
		next := !st.BoardFollow.Peek()
		st.BoardFollow.Set(next)
		if boardList != nil {
			if next {
				boardList.FollowEnd()
				boardList.ScrollToEnd()
			} else {
				boardList.HoldPlace()
			}
		}
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
	).Children(func() {
		renderBoardToolbar(t, st, sep, onFollowToggle)

		ui.Show(isEmpty, func() {
			ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.Padding(24, 12), s.Align(s.Center)).Children(func() {
				ui.Text(t.T(i18n.KeyChatSwarmNoPosts)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		}, func() {
			list := ui.List(entriesMemo, func(e boardListEntry) string {
				return e.key
			}, func(e boardListEntry, _ ui.ListRow) {
				if e.isNewDivider {
					renderBoardNewDivider(t)
					return
				}
				renderBoardPostRow(t, st, e.post, e.group, mdOpts, actions, func() {
					if boardList != nil {
						boardList.HoldPlace()
					}
				})
			}).
				EstimatedRowHeight(84).
				Overscan(4).
				Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					s.Padding(8, 12, 14, 12),
					s.Gap(12),
				)
			list.TrackScroll(st.BoardScroll)
			if st.BoardFollow != nil && st.BoardFollow.Peek() {
				list.FollowEnd()
			} else {
				list.HoldPlace()
			}
			boardList = list
			ui.OnCleanup(func() {
				if boardList == list {
					boardList = nil
				}
			})
			bindBoardAutoScroll(st, list)
		})
	})
}

func bindBoardAutoScroll(st *PanelState, list *ui.ListElement[boardListEntry, string]) {
	if st == nil || st.BoardScroll == nil || st.BoardFollow == nil {
		return
	}
	scroll := st.BoardScroll
	prevY := ui.Untrack(scroll.Y)
	type scrollSnap struct {
		y     float32
		maxY  float32
		atEnd bool
	}
	ui.Watch(func() scrollSnap {
		return scrollSnap{
			y:     scroll.Y(),
			maxY:  scroll.MaxY(),
			atEnd: list != nil && list.AtEnd(),
		}
	}, func(cur, _ scrollSnap) {
		y, maxY := cur.y, cur.maxY
		if maxY > 0 {
			if y < prevY-1 && maxY-y > 1 {
				if st.BoardFollow.Peek() {
					st.BoardFollow.Set(false)
					if list != nil {
						list.HoldPlace()
					}
				}
			} else if !st.BoardFollow.Peek() &&
				(cur.atEnd || (y > prevY+1 && maxY-y <= 16) || (y > prevY && maxY-y <= 1)) {
				st.BoardFollow.Set(true)
				if list != nil {
					list.FollowEnd()
				}
			}
		}
		prevY = y
	})
}

func renderBoardToolbar(t kit.Tokens, st *PanelState, sep float32, onFollowToggle func()) {
	p := t.Palette
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(8, 12),
		s.NoShrink(true),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		renderSwarmSearchInput(t, st.BoardQuery, t.T(i18n.KeyChatSwarmSearchPosts), true)

		filterBtn := ui.Row().Role(ui.RoleButton).Label(t.T(i18n.KeyChatSwarmFilterTitle)).Focusable().KeepFocus().Style(
			s.Height(28),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(0, 8),
			s.Gap(4),
			s.Radius(kit.RadiusSM),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			s.Dynamic(func() s.Attr {
				if st.BoardFilterActor.Get() != "" || st.BoardBriefOnly.Get() {
					return s.Of(
						s.Background(kit.Color(p.UIAccentFill().Solid()).Alpha(0.16)),
						s.TextColor(kit.Color(p.UIAccentFill().Solid())),
					)
				}
				return s.Of(s.Background(s.Transparent), s.TextColor(kit.Color(p.TextSub)))
			}),
		)
		filterBtn.OnClick(func() { st.BoardFilterOpen.Set(!st.BoardFilterOpen.Peek()) })
		filterBtn.Children(func() {
			icons.Render(icons.ListChecks, 13)
		})

		ui.PopoverBase(filterBtn, st.BoardFilterOpen, func(panel ui.Element) {
			panel.KeepFocus().Style(
				s.Width(220),
				s.Padding(8),
				s.Gap(4),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(1),
				s.BorderColor(kit.Color(p.Outline)),
			)
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
				ui.Text(t.T(i18n.KeyChatSwarmFilterTitle)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextSub)),
				)
				ui.Spacer()
				clr := ui.Box().Role(ui.RoleButton).Label("Clear filter").Focusable().Style(
					s.Padding(2, 6),
					s.Radius(kit.RadiusSM),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.Surface2))),
				)
				clr.OnClick(func() {
					st.BoardFilterActor.Set("")
					st.BoardBriefOnly.Set(false)
					st.BoardFilterOpen.Set(false)
				})
				clr.Children(func() {
					ui.Text(t.T(i18n.KeyChatSwarmFilterClear)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
			})
			renderFilterOptionRow(t, t.T(i18n.KeyChatSwarmFilterBriefsOnly), func() bool { return st.BoardBriefOnly.Get() }, func() {
				st.BoardBriefOnly.Set(!st.BoardBriefOnly.Peek())
			})
			renderFilterOptionRow(t, t.T(i18n.KeyChatSwarmFilterAll), func() bool { return st.BoardFilterActor.Get() == "" }, func() {
				st.BoardFilterActor.Set("")
				st.BoardFilterOpen.Set(false)
			})
			ui.Column().Style(s.Width(s.Fill), s.MaxHeight(200), s.Overflow(s.Scroll), s.Gap(2)).Children(func() {
				ui.Dynamic(func() {
					snap := st.Snapshot.Get()
					for _, m := range snap.Members {
						name := m.Name
						renderFilterOptionRow(t, "@"+name, func() bool { return strings.EqualFold(st.BoardFilterActor.Get(), name) }, func() {
							st.BoardFilterActor.Set(name)
							st.BoardFilterOpen.Set(false)
						})
					}
				})
			})
		}, ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: 4})

		followBtn := ui.Row().Role(ui.RoleButton).Label("Toggle follow").Focusable().Style(
			s.Height(28),
			s.Align(s.Center),
			s.Padding(0, 8),
			s.Radius(kit.RadiusSM),
			s.Cursor(s.CursorPointer),
			s.Dynamic(func() s.Attr {
				if st.BoardFollow.Get() {
					return s.Of(
						s.Background(kit.Color(p.Surface2)),
						s.BorderWidth(1),
						s.BorderColor(kit.Color(p.Outline)),
						s.TextColor(kit.Color(p.TextMain)),
					)
				}
				return s.Of(s.Background(s.Transparent), s.TextColor(kit.Color(p.TextSub)))
			}),
		)
		followBtn.OnClick(func() {
			if onFollowToggle != nil {
				onFollowToggle()
			}
		})
		followBtn.Children(func() {
			ui.Text(t.T(i18n.KeyChatSwarmFollow)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.MicroFontMinSize),
				s.FontWeight(s.Medium),
				s.NoWrap(true),
			)
		})
	})
}

func renderFilterOptionRow(t kit.Tokens, label string, active func() bool, onClick func()) {
	p := t.Palette
	row := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 6),
		s.Radius(kit.RadiusSM),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface2))),
	)
	if active != nil {
		row.Checked(active)
	}
	row.OnClick(onClick)
	row.Children(func() {
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
			s.Ellipsis("…"),
		)
		ui.Dynamic(func() {
			if active != nil && active() {
				ui.Box().Label(label+" checkmark").Style(
					s.TextColor(kit.Color(p.UIAccentFill().Solid())),
					s.NoShrink(true),
				).Children(func() {
					icons.Render(icons.Check, 12)
				})
			}
		})
	})
}

func renderBoardNewDivider(t kit.Tokens) {
	p := t.Palette
	accent := kit.Color(p.UIAccentFill().Solid())
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Padding(2, 0)).Children(func() {
		ui.Box().Style(s.Grow(1), s.Height(1), s.Background(accent.Alpha(0.45)))
		ui.Text(t.T(i18n.KeyChatSwarmNewDivider)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Semibold),
			s.TextColor(accent),
			s.NoWrap(true),
		)
		ui.Box().Style(s.Grow(1), s.Height(1), s.Background(accent.Alpha(0.45)))
	})
}

func renderBoardPostRow(
	t kit.Tokens,
	st *PanelState,
	post swarmcore.Post,
	group swarmcore.MemberGroup,
	mdOpts *markdown.Options,
	actions Actions,
	beforeToggle func(),
) {
	p := t.Palette
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(10)).Children(func() {
		av := ui.Box().Role(ui.RoleButton).Label("Inspect @" + post.Agent).Focusable().Style(s.Cursor(s.CursorPointer))
		av.OnClick(func() { selectWorkerAction(st, actions, post.Agent) })
		av.Children(func() {
			renderAvatarBox(t, post.Agent, group, 26, false)
		})

		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				senderBtn := ui.Box().Role(ui.RoleButton).Label("@" + post.Agent).Focusable().Style(s.Cursor(s.CursorPointer))
				senderBtn.OnClick(func() { selectWorkerAction(st, actions, post.Agent) })
				senderBtn.Children(func() {
					ui.Text("@"+post.Agent).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
						s.NoWrap(true),
					)
				})

				if len(post.Recipients) > 0 || post.HasAllMention {
					var recips []string
					for _, r := range post.Recipients {
						recips = append(recips, "@"+r)
					}
					if post.HasAllMention {
						recips = append(recips, "@all")
					}
					ui.Text("→ "+strings.Join(recips, " ")).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
						s.Ellipsis("…"),
						s.Grow(1),
						s.MinWidth(0),
					)
				} else {
					ui.Spacer()
				}

				meta := fmt.Sprintf("#%d", post.Seq)
				if tm := swarmcore.FormatBoardPostTime(post.Time); tm != "" {
					meta += " · " + tm
				}
				ui.Text(meta).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
			})

			runes := []rune(post.Text)
			longPost := len(runes) > boardPostPreviewRunes
			if !longPost {
				markdown.View(post.Text, mdOpts).Style(s.Width(s.Fill))
			} else {
				postSeq := post.Seq
				postText := post.Text
				previewText := string(runes[:boardPostPreviewRunes]) + "…"
				ui.Dynamic(func() {
					expanded := st.IsPostExpanded(postSeq)
					body := previewText
					if expanded {
						body = postText
					}
					markdown.View(body, mdOpts).Style(s.Width(s.Fill))

					toggle := ui.Box().Role(ui.RoleButton).Label(fmt.Sprintf("Toggle post #%d", postSeq)).Focusable().Style(
						s.AlignSelf(s.Start),
						s.Padding(1, 0),
						s.Cursor(s.CursorPointer),
					)
					toggle.OnClick(func() {
						if beforeToggle != nil {
							beforeToggle()
						}
						st.TogglePostExpanded(postSeq)
					})
					toggle.Children(func() {
						lbl := t.T(i18n.KeyChatSwarmShowMore)
						if expanded {
							lbl = t.T(i18n.KeyChatSwarmShowLess)
						}
						ui.Text(lbl).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.MicroFontMinSize),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.UIAccentFill().Solid())),
						)
					})
				})
			}
		})
	})
}

func buildSwarmMarkdownOptions(t kit.Tokens, actions Actions) *markdown.Options {
	p := t.Palette
	baseSize := kit.CompactFontSize(t.UIFont)
	return &markdown.Options{
		Extensions:         parser.Default,
		PreserveLineBreaks: true,
		Theme: &markdown.Theme{
			FontSize:            baseSize,
			Font:                t.UIFont.Family,
			CodeFont:            t.TerminalFont.Family,
			LineHeight:          1.45,
			BlockSpacing:        0.65,
			ItemSpacing:         0.2,
			ListIndent:          1.4,
			CodeSize:            0.9,
			InlineCodeSize:      0.9,
			CodeLineHeight:      1.35,
			StrongWeight:        s.Semibold,
			Text:                kit.Color(p.TextMain),
			Strong:              kit.Color(p.TextMain),
			Muted:               kit.Color(p.TextSub),
			QuoteText:           kit.Color(p.TextSub),
			QuoteBar:            kit.Color(p.Outline),
			QuoteBarWidth:       2,
			Link:                kit.Color(p.UIAccentFill().Solid()),
			Code:                kit.Color(p.TextMain),
			CodeBackground:      kit.Color(p.Surface2),
			CodeBlockBackground: kit.Color(p.Surface1),
			CodeBlockBorder:     kit.Color(p.Outline),
			CodeBlockRadius:     kit.RadiusSM,
			CodeBlockPadding:    0.7,
			Rule:                kit.Color(p.Outline),
			TableBorder:         kit.Color(p.Outline),
			TableHeader:         kit.Color(p.Surface1),
		},
		OnLink: func(dest string) {
			if actions.OnOpenURL != nil {
				actions.OnOpenURL(dest)
				return
			}
			if ui.SafeToOpen(dest) {
				if c := ui.Current(); c != nil {
					c.OpenURL(dest)
				}
			}
		},
	}
}
