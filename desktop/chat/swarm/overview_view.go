package swarm

import (
	"fmt"
	"math"
	"slices"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func sameOverviewTask(a, b swarmcore.TaskItem) bool {
	return a.Member == b.Member &&
		a.Title == b.Title &&
		a.Status == b.Status &&
		a.InReview == b.InReview &&
		a.CurrentAction == b.CurrentAction &&
		a.Model == b.Model
}

func sameOverviewThread(a, b swarmcore.Thread) bool {
	return a.ID == b.ID &&
		a.Title == b.Title &&
		a.Goal == b.Goal &&
		a.Status == b.Status &&
		a.Done == b.Done &&
		a.Total == b.Total &&
		a.NowAction == b.NowAction &&
		a.IsOther == b.IsOther &&
		slices.EqualFunc(a.Tasks, b.Tasks, sameOverviewTask)
}

func sameOverviewMember(a, b swarmcore.Member) bool {
	return a.Name == b.Name &&
		a.Group == b.Group &&
		a.WakeMode == b.WakeMode &&
		a.Internal == b.Internal &&
		a.InReview == b.InReview &&
		a.TaskTitle == b.TaskTitle &&
		a.CurrentAction == b.CurrentAction &&
		a.LastPostPreview == b.LastPostPreview &&
		a.Model == b.Model
}

func sameOverviewSnapshot(a, b swarmcore.Snapshot) bool {
	return a.Title == b.Title &&
		a.Goal == b.Goal &&
		a.TasksDone == b.TasksDone &&
		a.TasksTotal == b.TasksTotal &&
		a.InReviewCount == b.InReviewCount &&
		a.OpenThreads == b.OpenThreads &&
		slices.EqualFunc(a.Threads, b.Threads, sameOverviewThread) &&
		slices.EqualFunc(a.Members, b.Members, sameOverviewMember)
}

func renderOverviewTab(t kit.Tokens, st *PanelState, actions Actions) {
	p := t.Palette
	sep := max(float32(1), float32(t.Ruler.PanelSeparatorWidth))
	overviewMemo := ui.NewMemoFunc(func() swarmcore.Snapshot {
		return st.Snapshot.Get()
	}, sameOverviewSnapshot)
	scroll := ui.Column().TrackScroll(st.OverviewScroll).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Overflow(s.Scroll),
		s.Padding(12),
		s.Gap(10),
	)
	scroll.Children(func() {
		ui.Dynamic(func() {
			snap := overviewMemo.Get()
			renderGoalCard(t, snap, sep)
			renderRunningCard(t, st, snap, actions, sep)
			renderProgressSummaryBar(t, st, snap, actions, sep)
			renderThreadsSection(t, st, snap, actions, sep)
			renderTeamSection(t, st, snap, actions, sep)
		})
	})
	_ = p
}

func renderGoalCard(t kit.Tokens, snap swarmcore.Snapshot, sep float32) {
	p := t.Palette
	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(12, 14),
		s.Gap(4),
		s.Radius(kit.RadiusMD),
		s.Background(kit.ChatSurface(p)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Text(t.T(i18n.KeyChatSwarmGoal)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextSub)),
		)
		title := strings.TrimSpace(snap.Goal.Title)
		if title == "" {
			title = snap.Title
		}
		ui.Text(title).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(t.UIFont.Size+1),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)
		if line := strings.TrimSpace(snap.Goal.Line); line != "" {
			ui.Text(line).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}
	})
}

func renderRunningCard(t kit.Tokens, st *PanelState, snap swarmcore.Snapshot, actions Actions, sep float32) {
	p := t.Palette
	var running []swarmcore.Member
	for _, m := range snap.Members {
		if m.Internal {
			continue
		}
		if m.Group == swarmcore.GroupActive || (m.Group == swarmcore.GroupStandingBy && m.InReview) {
			running = append(running, m)
		}
	}
	if len(running) == 0 {
		return
	}
	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(10, 12),
		s.Gap(8),
		s.Radius(kit.RadiusMD),
		s.Background(kit.ChatSurface(p)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(kit.Color(p.StatusWarning.Solid())))
			ui.Text(t.T(i18n.KeyChatSwarmRunning)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			ui.Text(fmt.Sprintf("%d", len(running))).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(kit.MicroFontMinSize),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})
		for _, m := range running {
			member := m
			renderTaskRow(t, st, swarmcore.TaskItem{
				Member:        member.Name,
				Title:         firstNonEmptyStr(member.TaskTitle, member.Name),
				Status:        "running",
				InReview:      member.InReview,
				CurrentAction: firstNonEmptyStr(member.CurrentAction, member.LastPostPreview),
				Model:         member.Model,
			}, member.Group, true, actions)
		}
	})
}

func renderTaskRow(
	t kit.Tokens,
	st *PanelState,
	item swarmcore.TaskItem,
	group swarmcore.MemberGroup,
	showAction bool,
	actions Actions,
) {
	p := t.Palette
	row := ui.Row().Role(ui.RoleButton).Label("Inspect "+item.Member).Focusable().Style(
		s.Width(s.Fill),
		s.Align(s.Start),
		s.Gap(8),
		s.Padding(5, 6),
		s.Radius(kit.RadiusSM),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.ChatSurfaceHover(p))),
	)
	row.OnClick(func() { selectWorkerAction(st, actions, item.Member) })
	row.Children(func() {
		renderTaskStatusGlyph(t, item.Status)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Text(item.Title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
					s.Ellipsis("…"),
				)
				if item.InReview {
					renderInReviewPill(t)
				}
				renderWorkerChip(t, swarmcore.Member{
					Name:          item.Member,
					Group:         group,
					CurrentAction: item.CurrentAction,
					InReview:      item.InReview,
				})
			})
			if showAction && strings.TrimSpace(item.CurrentAction) != "" {
				ui.Text(item.CurrentAction).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.Ellipsis("…"),
				)
			}
		})
	})
}

const (
	taskSpinnerPeriodMS = int64(1000)
	taskSpinnerFPS      = float32(30)
	taskSpinnerSweep    = math.Pi * 1.35
)

func taskSpinnerStartAngle(nowMS int64, reduceMotion bool) float64 {
	start := -math.Pi / 2
	if reduceMotion {
		return start
	}
	ms := nowMS % taskSpinnerPeriodMS
	if ms < 0 {
		ms += taskSpinnerPeriodMS
	}
	return start + (float64(ms)/float64(taskSpinnerPeriodMS))*2*math.Pi
}

func renderTaskStatusGlyph(t kit.Tokens, status string) {
	p := t.Palette
	box := ui.Box().Style(s.Width(14), s.Height(14), s.Margin(2, 0, 0, 0), s.NoShrink(true))
	isPaused := alwaysUnpaused
	if status == "running" {
		isPaused = bindWindowMotionPause(box)
	}
	box.Draw(func(pa *ui.Painter, r ui.Rect) {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		rad := min(r.W, r.H)/2 - 1.5
		if status == "done" {
			pa.Fill(ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}, kit.Color(p.StatusGreen.Solid()), rad)
			return
		}
		var bg ui.Path
		addArcPath(&bg, cx, cy, rad, 0, math.Pi*2, 20)
		pa.StrokePath(&bg, 1.5, kit.Color(p.Outline))
		var arc ui.Path
		arc.Cap(ui.RoundCap)
		col := kit.Color(p.StatusWarning.Solid())
		startAngle := -math.Pi / 2
		if status == "standing_by" {
			col = kit.Color(p.TextSub)
		} else if status == "running" {
			reduce := pa.ReduceMotion()
			paused := isPaused()
			startAngle = taskSpinnerStartAngle(pa.Now().UnixMilli(), reduce || paused)
			if !reduce && !paused {
				pa.AnimationFrameRate(taskSpinnerFPS)
			}
		}
		addArcPath(&arc, cx, cy, rad, startAngle, startAngle+taskSpinnerSweep, 16)
		pa.StrokePath(&arc, 1.6, col)
	})
}

func renderInReviewPill(t kit.Tokens) {
	p := t.Palette
	bg := kit.Color(p.StatusWarning.Solid()).Alpha(0.16)
	ui.Box().Style(
		s.Padding(2, 6),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(t.T(i18n.KeyChatSwarmInReview)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.StatusWarning.Solid())),
			s.NoWrap(true),
		)
	})
}

func renderWorkerChip(t kit.Tokens, member swarmcore.Member) {
	p := t.Palette
	ui.Row().Style(
		s.Align(s.Center),
		s.Gap(5),
		s.Padding(2, 7, 2, 3),
		s.Radius(10),
		s.Background(kit.ChatSurfaceHover(p)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		renderMemberAvatarBox(t, member, 16, false)
		ui.Text(member.Name).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(p.TextMain)),
			s.NoWrap(true),
		)
	})
}

func memberGroupIndex(members []swarmcore.Member) map[string]swarmcore.MemberGroup {
	out := make(map[string]swarmcore.MemberGroup, len(members))
	for _, m := range members {
		out[m.Name] = m.Group
	}
	return out
}

func taskStatusSortRank(status string) int {
	switch status {
	case "running":
		return 0
	case "standing_by":
		return 1
	default:
		return 2
	}
}

func collectOrderedOverviewTasks(threads []swarmcore.Thread) []swarmcore.TaskItem {
	total := 0
	for _, th := range threads {
		total += len(th.Tasks)
	}
	if total == 0 {
		return nil
	}
	out := make([]swarmcore.TaskItem, 0, total)
	for _, th := range threads {
		out = append(out, th.Tasks...)
	}
	slices.SortStableFunc(out, func(a, b swarmcore.TaskItem) int {
		return taskStatusSortRank(a.Status) - taskStatusSortRank(b.Status)
	})
	return out
}

func renderProgressSummaryBar(t kit.Tokens, st *PanelState, snap swarmcore.Snapshot, actions Actions, sep float32) {
	p := t.Palette
	if snap.TasksTotal == 0 {
		return
	}
	openSig := st.ProgressExpanded
	if openSig == nil {
		openSig = ui.NewSignal(false)
	}
	allTasks := collectOrderedOverviewTasks(snap.Threads)
	memberGroup := memberGroupIndex(snap.Members)
	summaryLabel := t.Tf(i18n.KeyChatSwarmTasksDoneFmt, snap.TasksDone, snap.TasksTotal)
	ratio := float32(snap.TasksDone) / float32(snap.TasksTotal)

	ui.Column().Style(
		s.Width(s.Fill),
		s.Radius(kit.RadiusMD),
		s.Background(kit.ChatSurface(p)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
	).Children(func() {
		hdr := ui.Row().Role(ui.RoleButton).Label(summaryLabel).Focusable().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(9, 12),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.ChatSurfaceHover(p))),
		)
		hdr.OnClick(func() { openSig.Set(!openSig.Peek()) })
		hdr.Children(func() {
			ring := ui.Box().Style(s.Width(16), s.Height(16), s.NoShrink(true))
			ring.Draw(func(pa *ui.Painter, r ui.Rect) {
				cx, cy := r.X+r.W/2, r.Y+r.H/2
				rad := min(r.W, r.H)/2 - 1.5
				var bg ui.Path
				addArcPath(&bg, cx, cy, rad, 0, math.Pi*2, 24)
				pa.StrokePath(&bg, 1.8, kit.Color(p.Outline))
				if ratio > 0 {
					var fg ui.Path
					addArcPath(&fg, cx, cy, rad, -math.Pi/2, -math.Pi/2+float64(ratio)*math.Pi*2, 24)
					pa.StrokePath(&fg, 2, kit.Color(p.StatusGreen.Solid()))
				}
			})
			ui.Text(summaryLabel).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			ui.Spacer()
			if snap.InReviewCount > 0 {
				ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
					ui.Box().Style(s.Width(5), s.Height(5), s.Radius(3), s.Background(kit.Color(p.StatusWarning.Solid())))
					ui.Text(t.Tf(i18n.KeyChatSwarmInReviewCountFmt, snap.InReviewCount)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.StatusWarning.Solid())),
						s.NoWrap(true),
					)
				})
			}
			if snap.OpenThreads > 0 {
				ui.Text(t.Tf(i18n.KeyChatSwarmThreadsOpenFmt, snap.OpenThreads)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
			}
			if len(allTasks) > 0 {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					ui.Dynamic(func() {
						if openSig.Get() {
							icons.Render(icons.ChevronDown, 12)
						} else {
							icons.Render(icons.ChevronRight, 12)
						}
					})
				})
			}
		})

		if len(allTasks) > 0 {
			ui.Show(openSig, func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.Padding(6, 12, 10, 12),
					s.Gap(4),
					s.BorderWidth(sep, 0, 0, 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					for _, tk := range allTasks {
						renderTaskRow(t, st, tk, memberGroup[tk.Member], false, actions)
					}
				})
			})
		}
	})
}

func renderThreadsSection(t kit.Tokens, st *PanelState, snap swarmcore.Snapshot, actions Actions, sep float32) {
	p := t.Palette
	if len(snap.Threads) == 0 {
		return
	}
	ui.Text(t.T(i18n.KeyChatSwarmThreads)).Style(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.CompactFontSize(t.UIFont)),
		s.FontWeight(s.Semibold),
		s.TextColor(kit.Color(p.TextMain)),
		s.Padding(4, 2, 0, 2),
	)

	memberGroup := memberGroupIndex(snap.Members)

	for _, th := range snap.Threads {
		thread := th
		openSig := st.ThreadOpenSignal(thread.ID, !thread.IsOther)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Radius(kit.RadiusMD),
			s.Background(kit.ChatSurface(p)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			hdr := ui.Row().Role(ui.RoleButton).Label(thread.Title).Focusable().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(10, 12),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.ChatSurfaceHover(p))),
			)
			hdr.OnClick(func() { openSig.Set(!openSig.Peek()) })
			hdr.Children(func() {
				dotCol := kit.Color(p.StatusWarning.Solid())
				stTxt := t.T(i18n.KeyChatSwarmThreadMoving)
				if thread.Status == "done" {
					dotCol = kit.Color(p.StatusGreen.Solid())
					stTxt = t.T(i18n.KeyChatSwarmThreadDone)
				}
				ui.Box().Style(s.Width(7), s.Height(7), s.Radius(4), s.Background(dotCol), s.NoShrink(true))
				ui.Text(thread.Title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Ellipsis("…"),
				)
				ui.Text(stTxt).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
				ui.Spacer()
				renderMiniBar(t, thread.Done, thread.Total, thread.Status == "done")
				ui.Text(fmt.Sprintf("%d/%d", thread.Done, thread.Total)).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					ui.Dynamic(func() {
						if openSig.Get() {
							icons.Render(icons.ChevronDown, 12)
						} else {
							icons.Render(icons.ChevronRight, 12)
						}
					})
				})
			})

			ui.Show(openSig, func() {
				ui.Column().Style(s.Width(s.Fill), s.Padding(0, 12, 10, 12), s.Gap(5)).Children(func() {
					if thread.Goal != "" {
						ui.Text(thread.Goal).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
					if thread.NowAction != "" {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Text(t.T(i18n.KeyChatSwarmNowPrefix)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.MicroFontMinSize),
								s.FontWeight(s.Semibold),
								s.TextColor(kit.Color(p.TextMain)),
								s.NoWrap(true),
							)
							ui.Text(thread.NowAction).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.MicroFontMinSize),
								s.TextColor(kit.Color(p.TextSub)),
								s.SingleLine(true),
								s.Ellipsis("…"),
								s.Grow(1),
								s.MinWidth(0),
							)
						})
					}
					limit := min(len(thread.Tasks), 24)
					for i := 0; i < limit; i++ {
						tk := thread.Tasks[i]
						renderTaskRow(t, st, tk, memberGroup[tk.Member], false, actions)
					}
				})
			})
		})
	}
}

func renderMiniBar(t kit.Tokens, done, total int, isDone bool) {
	p := t.Palette
	bar := ui.Box().Style(s.Width(28), s.Height(4), s.NoShrink(true))
	bar.Draw(func(pa *ui.Painter, r ui.Rect) {
		pa.Fill(r, kit.Color(p.Surface3), 2)
		if total <= 0 {
			return
		}
		frac := min(float32(1), max(float32(0), float32(done)/float32(total)))
		if frac <= 0 {
			frac = 0.28
		}
		col := kit.Color(p.StatusWarning.Solid())
		if isDone {
			col = kit.Color(p.StatusGreen.Solid())
		}
		pa.Fill(ui.Rect{X: r.X, Y: r.Y, W: r.W * frac, H: r.H}, col, 2)
	})
}

func renderTeamSection(t kit.Tokens, st *PanelState, snap swarmcore.Snapshot, actions Actions, sep float32) {
	p := t.Palette
	if len(snap.Members) == 0 {
		return
	}
	ui.Text(t.T(i18n.KeyChatSwarmTheTeam)).Style(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.CompactFontSize(t.UIFont)),
		s.FontWeight(s.Semibold),
		s.TextColor(kit.Color(p.TextMain)),
		s.Padding(6, 2, 0, 2),
	)

	if coord, ok := findMember(snap, "coordinator"); ok {
		card := ui.Row().Role(ui.RoleButton).Label("Inspect coordinator").Focusable().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(10),
			s.Padding(10, 12),
			s.Radius(kit.RadiusMD),
			s.Background(kit.ChatSurface(p)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.ChatSurfaceHover(p))),
		)
		card.OnClick(func() { selectWorkerAction(st, actions, coord.Name) })
		card.Children(func() {
			renderMemberAvatarBox(t, coord, 40, true)
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				ui.Text(t.T(i18n.KeyChatSwarmCoordinator)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(t.UIFont.Size),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
				if prev := strings.TrimSpace(coord.LastPostPreview); prev != "" {
					ui.Text(prev).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
						s.Ellipsis("…"),
					)
				}
			})
		})
	}

	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Start),
		s.Gap(8),
		s.Padding(4, 0),
		s.Overflow(s.Scroll),
	).Children(func() {
		allTile := ui.Column().Role(ui.RoleButton).Label("All members").Focusable().Style(
			s.Width(48),
			s.Align(s.Center),
			s.Gap(4),
			s.Cursor(s.CursorPointer),
		)
		allTile.OnClick(func() { st.ActiveTab.Set(TabMembers) })
		allTile.Children(func() {
			renderAllTeamAvatarBox(t, snap.Members, 40)
			ui.Text(t.T(i18n.KeyChatSwarmAll)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.MicroFontMinSize),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
				s.SingleLine(true),
			)
		})

		shown := 0
		for _, m := range snap.Members {
			if m.Group == swarmcore.GroupCoordinator || m.Group == swarmcore.GroupRetired || m.Internal {
				continue
			}
			member := m
			shown++
			tile := ui.Column().Role(ui.RoleButton).Label("Inspect @"+member.Name).Focusable().Style(
				s.Width(52),
				s.Align(s.Center),
				s.Gap(4),
				s.Cursor(s.CursorPointer),
			)
			tile.OnClick(func() { selectWorkerAction(st, actions, member.Name) })
			tile.Children(func() {
				renderMemberAvatarBox(t, member, 40, true)
				ui.Text("@"+member.Name).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.Ellipsis("…"),
				)
			})
			if shown >= 12 {
				break
			}
		}
	})
}

func addArcPath(path *ui.Path, cx, cy, r float32, startAngle, endAngle float64, steps int) {
	if steps < 4 {
		steps = 4
	}
	for i := 0; i <= steps; i++ {
		ang := startAngle + (endAngle-startAngle)*float64(i)/float64(steps)
		x := cx + r*float32(math.Cos(ang))
		y := cy + r*float32(math.Sin(ang))
		if i == 0 {
			path.MoveTo(x, y)
		} else {
			path.LineTo(x, y)
		}
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
