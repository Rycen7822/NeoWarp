package swarm

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

const (
	boardPostPreviewRunes    = 420
	boardPostPreviewMaxLines = 6
	boardPostFadeRunes       = 220
	boardPostFadeNewlines    = 4
	boardPostFadeMaxHeight   = float32(96)
	boardPostFadeHeight      = float32(36)
)

func boardPostNeedsFade(text string) bool {
	newlines := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			newlines++
			if newlines >= boardPostFadeNewlines {
				return true
			}
		}
	}
	if len(text) <= boardPostFadeRunes {
		return false
	}
	return utf8.RuneCountInString(text) > boardPostFadeRunes
}

func truncateBoardPreview(text string) string {
	lines := 1
	runes := 0
	cutIdx := len(text)
	for i := 0; i < len(text); {
		b := text[i]
		if b == '\n' {
			if lines >= boardPostPreviewMaxLines {
				cutIdx = i
				break
			}
			lines++
			runes++
			if runes > boardPostPreviewRunes {
				cutIdx = i
				break
			}
			i++
			continue
		}
		var sz int
		if b < utf8.RuneSelf {
			sz = 1
		} else {
			_, sz = utf8.DecodeRuneInString(text[i:])
		}
		if runes >= boardPostPreviewRunes {
			cutIdx = i
			break
		}
		runes++
		i += sz
	}
	if cutIdx >= len(text) {
		return text
	}
	trimmed := text[:cutIdx]
	if strings.Count(trimmed, "```")%2 == 1 {
		return trimmed + "\n```"
	}
	return trimmed + "…"
}

type boardListEntry struct {
	key          int
	isNewDivider bool
	post         swarmcore.Post
}

func boardListEntriesEqual(a, b []boardListEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].key != b[i].key ||
			a[i].isNewDivider != b[i].isNewDivider ||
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
		lastRead := coordinatorLastReadSeq(snap)
		newShown := false
		out := make([]boardListEntry, 0, len(posts)+1)
		for _, post := range posts {
			if !newShown && lastRead > 0 && lastRead < snap.TotalPosts && post.Seq > lastRead {
				newShown = true
				out = append(out, boardListEntry{
					key:          -1,
					isNewDivider: true,
				})
			}
			out = append(out, boardListEntry{
				key:  post.Seq,
				post: post,
			})
		}
		return out
	}, boardListEntriesEqual)
	isEmpty := ui.NewMemo(func() bool {
		return len(entriesMemo.Get()) == 0
	})

	var boardList *ui.ListElement[boardListEntry, int]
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
		renderBoardToolbar(t, st, onFollowToggle)

		ui.Show(isEmpty, func() {
			ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.Padding(24, 12), s.Align(s.Center)).Children(func() {
				ui.Text(t.T(i18n.KeyChatSwarmNoPosts)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		}, func() {
			list := ui.List(entriesMemo, func(e boardListEntry) int {
				return e.key
			}, func(e boardListEntry, _ ui.ListRow) {
				if e.isNewDivider {
					renderBoardNewDivider(t)
					return
				}
				renderBoardPostRow(t, st, e.post, mdOpts, actions, func() {
					if boardList != nil {
						boardList.HoldPlace()
					}
				})
			}).
				EstimatedRowHeight(104).
				Overscan(2).
				Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					s.Padding(6, 8, 16, 8),
					s.Gap(10),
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

func bindBoardAutoScroll(st *PanelState, list *ui.ListElement[boardListEntry, int]) {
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

func renderBoardToolbar(t kit.Tokens, st *PanelState, onFollowToggle func()) {
	p := t.Palette
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(10, 12, 6, 12),
		s.NoShrink(true),
	).Children(func() {
		renderSwarmSearchInput(t, st.BoardQuery, t.T(i18n.KeyChatSwarmSearchPosts), true)

		filterBtn := ui.Row().Role(ui.RoleButton).Label(t.T(i18n.KeyChatSwarmFilterTitle)).Focusable().KeepFocus().Style(
			s.Height(30),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(0, 8),
			s.Gap(4),
			s.Radius(kit.RadiusMD),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.ChatSurfaceHover(p))),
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
				s.Background(kit.ChatSurface(p)),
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
					s.Hover(s.Background(kit.ChatSurfaceHover(p))),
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
			s.Height(30),
			s.Align(s.Center),
			s.Padding(0, 8),
			s.Radius(kit.RadiusMD),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.ChatSurfaceHover(p))),
			s.Dynamic(func() s.Attr {
				if st.BoardFollow.Get() {
					return s.Of(
						s.Background(kit.ChatSurface(p)),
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
		s.Hover(s.Background(kit.ChatSurfaceHover(p))),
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
	mdOpts *markdown.Options,
	actions Actions,
	beforeToggle func(),
) {
	p := t.Palette
	rowHovered := ui.NewSignal(false)
	row := ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Start),
		s.Gap(10),
		s.Padding(9, 10),
		s.Radius(kit.RadiusLG),
		s.Background(s.Transparent),
		s.Hover(s.Background(kit.ChatSurfaceHover(p))),
	)
	row.OnHover(func(in bool) { rowHovered.Set(in) })
	row.Children(func() {
		av := ui.Box().Role(ui.RoleButton).Label("Inspect @"+post.Agent).Focusable().Style(
			s.Margin(1, 0, 0, 0),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
		)
		av.OnClick(func() { selectWorkerAction(st, actions, post.Agent) })
		av.Children(func() {
			renderReactiveAvatarBox(t, st, post.Agent, 24, false)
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
					var rb strings.Builder
					rb.WriteString("→ ")
					for i, r := range post.Recipients {
						if i > 0 {
							rb.WriteByte(' ')
						}
						rb.WriteByte('@')
						rb.WriteString(r)
					}
					if post.HasAllMention {
						if len(post.Recipients) > 0 {
							rb.WriteByte(' ')
						}
						rb.WriteString("@all")
					}
					ui.Text(rb.String()).Style(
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

				seqStr := strconv.Itoa(post.Seq)
				meta := "#" + seqStr
				if tm := swarmcore.FormatBoardPostTime(post.Time); tm != "" {
					meta += " · " + tm
				}
				ui.Text(meta).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub).Alpha(0.8)),
					s.NoWrap(true),
				)
			})

			if !boardPostNeedsFade(post.Text) {
				markdown.View(post.Text, mdOpts).Style(s.Width(s.Fill))
			} else {
				postSeq := post.Seq
				postText := post.Text
				previewText := truncateBoardPreview(postText)
				expandedSig := st.PostExpandedSignal(postSeq)
				toggleLabel := "Toggle post #" + strconv.Itoa(postSeq)
				togglePost := func() {
					if beforeToggle != nil {
						beforeToggle()
					}
					st.TogglePostExpanded(postSeq)
				}
				ui.Show(expandedSig, func() {
					markdown.View(postText, mdOpts).Style(s.Width(s.Fill))
					toggle := ui.Box().Role(ui.RoleButton).Label(toggleLabel).Focusable().Style(
						s.AlignSelf(s.Start),
						s.Padding(2, 0),
						s.Cursor(s.CursorPointer),
					)
					toggle.OnClick(togglePost)
					toggle.Children(func() {
						ui.Text(t.T(i18n.KeyChatSwarmShowLess)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.MicroFontMinSize),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
				}, func() {
					faded := ui.Box().Role(ui.RoleButton).Label(toggleLabel).Focusable().Style(
						s.Width(s.Fill),
						s.MaxHeight(boardPostFadeMaxHeight),
						s.Overflow(s.Clip),
						s.Cursor(s.CursorPointer),
					)
					ui.Watch(rowHovered.Get, func(_, _ bool) { faded.Repaint() })
					faded.DrawOver(func(pa *ui.Painter, r ui.Rect) {
						fadeH := min(boardPostFadeHeight, r.H)
						if fadeH <= 0 {
							return
						}
						fadeBG := kit.ChatCanvas(p)
						if rowHovered.Peek() {
							fadeBG = kit.ChatSurfaceHover(p)
						}
						fadeRect := ui.Rect{X: r.X, Y: r.Y + r.H - fadeH, W: r.W, H: fadeH}
						pa.FillGradient(fadeRect, ui.LinearGradient{
							From:  fadeBG.Alpha(0),
							To:    fadeBG,
							Angle: 180,
						}, 0)
					})
					faded.OnClick(togglePost)
					faded.Children(func() {
						ui.Box().IgnoreInput(true).Style(s.Width(s.Fill)).Children(func() {
							markdown.View(previewText, mdOpts).Style(s.Width(s.Fill))
						})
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
			CodeBackground:      kit.ChatSurfaceHover(p),
			CodeBlockBackground: kit.ChatSurface(p),
			CodeBlockBorder:     kit.Color(p.Outline),
			CodeBlockRadius:     kit.RadiusSM,
			CodeBlockPadding:    0.7,
			Rule:                kit.Color(p.Outline),
			TableBorder:         kit.Color(p.Outline),
			TableHeader:         kit.ChatSurface(p),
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
