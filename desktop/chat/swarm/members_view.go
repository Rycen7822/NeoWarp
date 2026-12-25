package swarm

import (
	"fmt"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func renderMembersTab(t kit.Tokens, st *PanelState, actions Actions) {
	p := t.Palette
	sep := max(float32(1), float32(t.Ruler.PanelSeparatorWidth))
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(8, 12),
			s.NoShrink(true),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Height(28),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(0, 8),
				s.Radius(kit.RadiusSM),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(1),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Search, 13)
				})
				ui.TextInput(st.MembersQuery).Placeholder(t.T(i18n.KeyChatSwarmSearchMembers)).Style(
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
		})

		scroll := ui.Column().TrackScroll(st.MembersScroll).Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Overflow(s.Scroll),
			s.Padding(8, 12, 16, 12),
			s.Gap(10),
		)
		scroll.Children(func() {
			ui.Dynamic(func() {
				snap := st.Snapshot.Get()
				q := strings.ToLower(strings.TrimSpace(st.MembersQuery.Get()))

				var coord *swarmcore.Member
				var active, standing, retired []swarmcore.Member
				for i := range snap.Members {
					m := snap.Members[i]
					if q != "" &&
						!strings.Contains(strings.ToLower(m.Name), q) &&
						!strings.Contains(strings.ToLower(m.TaskTitle), q) &&
						!strings.Contains(strings.ToLower(m.Model), q) {
						continue
					}
					switch m.Group {
					case swarmcore.GroupCoordinator:
						cp := m
						coord = &cp
					case swarmcore.GroupActive:
						active = append(active, m)
					case swarmcore.GroupStandingBy:
						standing = append(standing, m)
					default:
						retired = append(retired, m)
					}
				}

				if coord == nil && len(active) == 0 && len(standing) == 0 && len(retired) == 0 {
					ui.Box().Style(s.Width(s.Fill), s.Padding(24, 12), s.Align(s.Center)).Children(func() {
						ui.Text(t.T(i18n.KeyChatSwarmNoMatchingMembers)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
					return
				}

				if coord != nil {
					renderMemberRow(t, st, *coord, actions)
				}
				if len(active) > 0 {
					renderMemberSectionHeading(t, t.T(i18n.KeyChatSwarmGroupActive), len(active))
					for _, m := range active {
						renderMemberRow(t, st, m, actions)
					}
				}
				if len(standing) > 0 {
					renderMemberSectionHeading(t, t.T(i18n.KeyChatSwarmGroupStandingBy), len(standing))
					for _, m := range standing {
						renderMemberRow(t, st, m, actions)
					}
				}
				if len(retired) > 0 {
					renderRetiredSection(t, st, retired, actions)
				}
			})
		})
	})
}

func renderMemberSectionHeading(t kit.Tokens, label string, count int) {
	p := t.Palette
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(6, 2, 0, 2)).Children(func() {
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
		s.Padding(6, 4),
		s.Radius(kit.RadiusSM),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface1))),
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
					icons.Render(icons.ChevronDown, 12)
				} else {
					icons.Render(icons.ChevronRight, 12)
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
		s.Gap(10),
		s.Padding(7, 8),
		s.Radius(kit.RadiusMD),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface1))),
	)
	row.OnClick(func() { selectWorkerAction(st, actions, m.Name) })
	row.Children(func() {
		renderAvatarBox(t, m.Name, m.Group, 34, true)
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
					s.Background(kit.Color(p.Surface2)),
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
