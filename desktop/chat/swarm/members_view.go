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
)

type membersViewData struct {
	coord    *swarmcore.Member
	active   []swarmcore.Member
	standing []swarmcore.Member
	retired  []swarmcore.Member
}

func sameMemberCard(a, b swarmcore.Member) bool {
	return a.Name == b.Name &&
		a.Group == b.Group &&
		a.WakeMode == b.WakeMode &&
		a.Internal == b.Internal &&
		a.TaskTitle == b.TaskTitle &&
		a.CurrentAction == b.CurrentAction &&
		a.LastPostPreview == b.LastPostPreview &&
		a.LastPostSeq == b.LastPostSeq &&
		a.Model == b.Model &&
		a.WorkspaceMode == b.WorkspaceMode &&
		a.WorkspacePath == b.WorkspacePath
}

func sameMembersViewData(a, b membersViewData) bool {
	if (a.coord == nil) != (b.coord == nil) {
		return false
	}
	if a.coord != nil && !sameMemberCard(*a.coord, *b.coord) {
		return false
	}
	return slices.EqualFunc(a.active, b.active, sameMemberCard) &&
		slices.EqualFunc(a.standing, b.standing, sameMemberCard) &&
		slices.EqualFunc(a.retired, b.retired, sameMemberCard)
}

func renderMembersTab(t kit.Tokens, st *PanelState, actions Actions) {
	p := t.Palette
	viewMemo := ui.NewMemoFunc(func() membersViewData {
		snap := st.Snapshot.Get()
		q := strings.ToLower(strings.TrimSpace(st.MembersQuery.Get()))
		var out membersViewData
		for i := range snap.Members {
			m := snap.Members[i]
			if m.Internal && q == "" {
				continue
			}
			if q != "" &&
				!strings.Contains(strings.ToLower(m.Name), q) &&
				!strings.Contains(strings.ToLower(m.TaskTitle), q) &&
				!strings.Contains(strings.ToLower(m.Model), q) {
				continue
			}
			switch m.Group {
			case swarmcore.GroupCoordinator:
				cp := m
				out.coord = &cp
			case swarmcore.GroupActive:
				out.active = append(out.active, m)
			case swarmcore.GroupStandingBy:
				out.standing = append(out.standing, m)
			default:
				out.retired = append(out.retired, m)
			}
		}
		return out
	}, sameMembersViewData)

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(10, 12, 6, 12),
			s.NoShrink(true),
		).Children(func() {
			renderSwarmSearchInput(t, st.MembersQuery, t.T(i18n.KeyChatSwarmSearchMembers), false)
		})

		scroll := ui.Column().TrackScroll(st.MembersScroll).Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Overflow(s.Scroll),
			s.Padding(4, 8, 16, 8),
			s.Gap(6),
		)
		scroll.Children(func() {
			ui.Dynamic(func() {
				v := viewMemo.Get()
				if v.coord == nil && len(v.active) == 0 && len(v.standing) == 0 && len(v.retired) == 0 {
					ui.Box().Style(s.Width(s.Fill), s.Padding(24, 12), s.Align(s.Center)).Children(func() {
						ui.Text(t.T(i18n.KeyChatSwarmNoMatchingMembers)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
					return
				}

				if v.coord != nil {
					renderMemberRow(t, st, *v.coord, actions)
				}
				if len(v.active) > 0 {
					renderMemberSectionHeading(t, t.T(i18n.KeyChatSwarmGroupActive), len(v.active))
					for _, m := range v.active {
						renderMemberRow(t, st, m, actions)
					}
				}
				if len(v.standing) > 0 {
					renderMemberSectionHeading(t, t.T(i18n.KeyChatSwarmGroupStandingBy), len(v.standing))
					for _, m := range v.standing {
						renderMemberRow(t, st, m, actions)
					}
				}
				if len(v.retired) > 0 {
					renderRetiredSection(t, st, v.retired, actions)
				}
			})
		})
	})
}

func renderMemberSectionHeading(t kit.Tokens, label string, count int) {
	p := t.Palette
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(10, 8, 2, 8)).Children(func() {
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextSub)),
		)
		ui.Text(fmt.Sprintf("%d", count)).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(p.TextSub)),
		)
	})
}

func renderRetiredSection(t kit.Tokens, st *PanelState, retired []swarmcore.Member, actions Actions) {
	p := t.Palette
	hdr := ui.Row().Role(ui.RoleButton).Label("Toggle retired members").Focusable().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(7, 8),
		s.Radius(kit.RadiusMD),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.ChatSurfaceHover(p))),
		kit.HoverColorMotion(),
	)
	hdr.OnClick(func() { st.RetiredExpanded.Set(!st.RetiredExpanded.Peek()) })
	hdr.Children(func() {
		ui.Text(t.T(i18n.KeyChatSwarmGroupRetired)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextSub)),
		)
		ui.Text(fmt.Sprintf("%d", len(retired))).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(p.TextSub)),
		)
		ui.Spacer()
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			ui.Dynamic(func() {
				if st.RetiredExpanded.Get() {
					icons.Render(icons.ChevronUp, 12)
				} else {
					icons.Render(icons.ChevronDown, 12)
				}
			})
		})
	})

	ui.Show(st.RetiredExpanded, func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			for _, m := range retired {
				renderMemberRow(t, st, m, actions)
			}
		})
	})
}

func renderMemberRow(t kit.Tokens, st *PanelState, m swarmcore.Member, actions Actions) {
	p := t.Palette
	dimmed := m.Group == swarmcore.GroupRetired
	nameInk := kit.Color(p.TextMain)
	if dimmed {
		nameInk = kit.Color(p.TextSub)
	}
	row := ui.Row().Role(ui.RoleButton).Label("Inspect @"+m.Name).Focusable().Style(
		s.Width(s.Fill),
		s.Align(s.Start),
		s.Gap(11),
		s.Padding(8, 8),
		s.Radius(kit.RadiusLG),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.ChatSurfaceHover(p))),
		kit.HoverColorMotion(),
	)
	row.OnClick(func() { selectWorkerAction(st, actions, m.Name) })
	row.Children(func() {
		renderMemberAvatarBox(t, m, 36, true)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Text("@"+m.Name).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Semibold),
					s.TextColor(nameInk),
					s.NoWrap(true),
				)
				switch m.Group {
				case swarmcore.GroupCoordinator:
					ui.Text(t.T(i18n.KeyChatSwarmCoordinator)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.NoWrap(true),
					)
				case swarmcore.GroupActive:
					ui.Text(t.T(i18n.KeyChatSwarmWorking)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.StatusWarning.Solid())),
						s.NoWrap(true),
					)
				default:
					if m.TaskTitle != "" {
						ui.Text(m.TaskTitle).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.MicroFontMinSize),
							s.TextColor(kit.Color(p.TextSub)),
							s.SingleLine(true),
							s.Ellipsis("…"),
							s.Grow(1),
							s.MinWidth(0),
						)
					}
				}
				if m.Group == swarmcore.GroupCoordinator || m.Group == swarmcore.GroupActive || m.TaskTitle == "" {
					ui.Spacer()
				}
				metaParts := make([]string, 0, 2)
				if m.Model != "" {
					metaParts = append(metaParts, m.Model)
				}
				if m.LastPostSeq > 0 && m.Group != swarmcore.GroupActive {
					metaParts = append(metaParts, fmt.Sprintf("#%d", m.LastPostSeq))
				}
				if len(metaParts) > 0 {
					ui.Text(strings.Join(metaParts, " · ")).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.NoWrap(true),
					)
				}
			})

			if m.Group == swarmcore.GroupActive && m.TaskTitle != "" {
				ui.Text(m.TaskTitle).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.Ellipsis("…"),
				)
			}

			if m.WorkspacePath != "" && (m.WorkspaceMode == "share" || m.WorkspaceMode == "branch") {
				ui.Box().Style(
					s.AlignSelf(s.Start),
					s.Padding(2, 7),
					s.Radius(kit.RadiusSM),
					s.Background(kit.ChatSurface(p)),
				).Children(func() {
					ui.Text(m.WorkspaceMode+" · "+m.WorkspacePath).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
						s.Ellipsis("…"),
					)
				})
			}

			if m.Group == swarmcore.GroupActive && m.CurrentAction != "" {
				ui.Text(m.CurrentAction).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Ellipsis("…"),
				)
			} else if m.LastPostPreview != "" {
				ui.Text(m.LastPostPreview).Style(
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
