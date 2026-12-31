package swarm

import (
	"fmt"
	"strings"
	"time"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type Actions struct {
	OnSelectWorker   func(memberName string)
	OnRefreshWorker  func(memberName string)
	OnExportSVG      func(svgContent string)
	OnOpenURL        func(url string)
	ChatActions      chatui.ChatActions
	ToolBlockBuilder ToolBlockBuilder
	HostSession      *chatui.SessionState
}

type PanelProps struct {
	Tokens  kit.Tokens
	State   *PanelState
	Actions Actions
}

func RenderPanel(props PanelProps) ui.Element {
	swarmAvatars.activePanels.Add(1)
	if c := ui.Current(); c != nil {
		swarmAvatars.registerContext(c)
	}
	ui.OnCleanup(func() {
		if swarmAvatars.activePanels.Add(-1) <= 0 {
			swarmAvatars.pruneOnPanelUnmount(time.Now().UnixMilli())
		}
	})
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	st := props.State
	actions := props.Actions

	root := ui.Column().Role(ui.RoleRegion).Label(t.T(i18n.KeyChatSwarmTitle)).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.ChatCanvas(p)),
		s.Overflow(s.Clip),
	)
	root.Children(func() {
		if st == nil {
			return
		}
		renderSwarmHeader(t, st)
		ui.Box().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.Dynamic(func() {
				selWorker := st.SelectedWorker.Get()
				if selWorker != "" {
					renderWorkerDetailView(t, st, selWorker, actions)
					return
				}
				switch st.ActiveTab.Get() {
				case TabBoard:
					renderBoardTab(t, st, actions)
				case TabMembers:
					renderMembersTab(t, st, actions)
				case TabGraph:
					renderGraphTab(t, st, actions)
				default:
					renderOverviewTab(t, st, actions)
				}
			})
		})
	})
	return root
}

func renderSwarmHeader(t kit.Tokens, st *PanelState) {
	p := t.Palette
	sep := max(float32(1), float32(t.Ruler.PanelSeparatorWidth))
	ui.Column().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Background(kit.ChatCanvas(p)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(10, 12, 4, 12),
		).Children(func() {
			ui.Dynamic(func() {
				snap := st.Snapshot.Get()
				title := strings.TrimSpace(snap.Title)
				if title == "" {
					title = t.T(i18n.KeyChatSwarmTitle)
				}
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(t.UIFont.Size+1),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
					s.Ellipsis("…"),
				)
				stLabel := t.T(i18n.KeyChatSwarmStatusIdle)
				switch snap.Status {
				case swarmcore.StatusLive:
					stLabel = t.T(i18n.KeyChatSwarmStatusLive)
				case swarmcore.StatusDone:
					stLabel = t.T(i18n.KeyChatSwarmStatusDone)
				}
				dotCol := statusDotColor(p, snap.Status)
				ui.Row().Style(s.Align(s.Center), s.Gap(5), s.NoShrink(true)).Children(func() {
					ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.Background(dotCol))
					ui.Text(stLabel).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextSub)),
						s.NoWrap(true),
					)
				})
			})
		})

		ui.Row().Role(ui.RoleTabList).Label("Swarm tabs").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(14),
			s.Padding(2, 12, 0, 12),
		).Children(func() {
			renderHeaderTab(t, st, TabOverview, t.T(i18n.KeyChatSwarmTabOverview), func(swarmcore.Snapshot) int { return 0 })
			renderHeaderTab(t, st, TabBoard, t.T(i18n.KeyChatSwarmTabBoard), func(snap swarmcore.Snapshot) int { return snap.TotalPosts })
			renderHeaderTab(t, st, TabMembers, t.T(i18n.KeyChatSwarmTabMembers), func(snap swarmcore.Snapshot) int {
				live := snap.ActiveCount + snap.StandingByCount
				if snap.HasSwarm {
					live++
				}
				return live
			})
			renderHeaderTab(t, st, TabGraph, t.T(i18n.KeyChatSwarmTabGraph), func(swarmcore.Snapshot) int { return 0 })
		})
	})
}

func renderHeaderTab(t kit.Tokens, st *PanelState, tab Tab, label string, countFn func(swarmcore.Snapshot) int) {
	p := t.Palette
	btn := ui.Column().Role(ui.RoleTab).Label(label).Focusable().Style(
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 2, 0, 2),
		s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(kit.Color(p.TextMain))),
	)
	btn.OnClick(func() {
		st.SelectedWorker.Set("")
		st.ActiveTab.Set(tab)
	})
	btn.Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(5)).Children(func() {
			ui.Dynamic(func() {
				active := st.ActiveTab.Get() == tab && st.SelectedWorker.Get() == ""
				ink := kit.Color(p.TextSub)
				weight := s.Regular
				if active {
					ink = kit.Color(p.TextMain)
					weight = s.Medium
				}
				ui.Text(label).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(weight),
					s.TextColor(ink),
					s.NoWrap(true),
				)
				if n := countFn(st.Snapshot.Get()); n > 0 {
					ui.Text(fmt.Sprintf("%d", n)).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.NoWrap(true),
					)
				}
			})
		})
		ui.Box().Style(
			s.Width(s.Fill),
			s.Height(2),
			s.Radius(1),
			s.Dynamic(func() s.Attr {
				if st.ActiveTab.Get() == tab && st.SelectedWorker.Get() == "" {
					return s.Background(kit.Color(p.TextMain))
				}
				return s.Background(s.Transparent)
			}),
		)
	})
}

func selectWorkerAction(st *PanelState, actions Actions, name string) {
	if st != nil {
		st.OpenWorker(name)
	}
	if actions.OnSelectWorker != nil {
		actions.OnSelectWorker(name)
	}
}

func renderSwarmSearchInput(t kit.Tokens, query *ui.Signal[string], placeholder string, grow bool) {
	p := t.Palette
	attrs := []s.Attr{
		s.Height(30),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(0, 9),
		s.Radius(kit.RadiusMD),
		s.Background(kit.ChatSurface(p)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.Outline)),
	}
	if grow {
		attrs = append(attrs, s.Grow(1), s.MinWidth(0))
	} else {
		attrs = append(attrs, s.Width(s.Fill))
	}
	ui.Row().Style(attrs...).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Search, 13)
		})
		ui.TextInput(query).Placeholder(placeholder).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Padding(0),
			s.Grow(1),
			s.MinWidth(0),
		)
	})
}
