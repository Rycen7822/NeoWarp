package projects

import (
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	coreprojects "github.com/Rycen7822/NeoWarp/internal/projects"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Panel renders the Orca-aligned Projects sidebar section (collapsible header,
// in-place Activity view, virtualized 3-level L1 Project / L2 Worktree Card /
// L3 Agent Row list) and mounts its native dialogs.
func Panel(props Props) {
	t := kit.ResolveTokens(props.Tokens)
	p := t.Palette
	state := props.State
	if state == nil {
		state = NewState()
		props.State = state
	}

	renderBody := func() {
		renderStatusBanners(t, state)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinWidth(0),
			s.MinHeight(0),
		).Children(func() {
			ui.Show(func() bool { return state.ActivityOpen.Get() }, func() {
				renderActivityView(t, state, props)
			})
			ui.Show(func() bool { return !state.ActivityOpen.Get() }, func() {
				renderProjectsList(t, state, props)
			})
		})
	}

	baseStyle := s.Of(
		s.Width(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Surface1)),
		s.Overflow(s.Clip),
	)
	root := ui.Column().Role(ui.RoleRegion).Label("Projects panel")
	if props.Collapsible {
		root.Style(s.Dynamic(func() s.Attr {
			if state.SectionCollapsed.Get() {
				return s.Of(baseStyle, s.NoShrink(true))
			}
			return s.Of(baseStyle, s.Height(s.Fill))
		}))
	} else {
		root.Style(baseStyle, s.Height(s.Fill))
	}
	root.Children(func() {
		renderProjectsHeader(t, state, props)
		if props.Collapsible {
			ui.Show(func() bool { return !state.SectionCollapsed.Get() }, renderBody)
		} else {
			renderBody()
		}
		renderAddProjectDialog(t, props)
		renderNewWorkspaceDialog(t, props)
		renderSSHHostDialog(t, props)
	})
}

func sidebarHoverWash(p theme.DerivedPalette) s.Color {
	return kit.Color(p.TextMain).Alpha(0.05)
}

func sidebarActiveWash(p theme.DerivedPalette) s.Color {
	if p.Raw.IsLight {
		return kit.Color(p.TextMain).Alpha(0.085)
	}
	return kit.Color(p.TextMain).Alpha(0.10)
}

func renderProjectsHeader(t kit.Tokens, state *State, props Props) {
	p := t.Palette
	title := strings.TrimSpace(props.Title)
	if title == "" {
		title = "Projects"
	}

	ui.Row().Group().Label("Projects header").Style(
		s.Width(s.Fill),
		s.Height(28),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Padding(0, 6, 0, 8),
		s.Gap(4),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(4), s.MinWidth(0)).Children(func() {
			if props.Collapsible {
				ui.Row().
					Focusable().
					Role(ui.RoleButton).
					Label("Toggle "+title).
					Style(
						s.Align(s.Center),
						s.Gap(4),
						s.Padding(2, 4),
						s.Radius(4),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(sidebarHoverWash(p))),
						kit.FocusRingShadow(t),
					).
					OnClick(func() {
						state.SectionCollapsed.Set(!state.SectionCollapsed.Peek())
					}).
					Children(func() {
						ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
							ui.Dynamic(func() {
								if state.SectionCollapsed.Get() {
									icons.Render(icons.ChevronRight, 11)
									return
								}
								icons.Render(icons.ChevronDown, 11)
							})
						})
						ui.Text(title).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Semibold),
							s.TextColor(kit.Color(p.TextSub)),
							s.SingleLine(true),
						)
					})
			} else {
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			}

			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Collapse or expand all projects").
				Tooltip("Collapse or expand all").
				Style(
					s.Size(22),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(4),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Cursor(s.CursorPointer),
					s.TextColor(kit.Color(p.TextSub)),
					s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
					kit.FocusRingShadow(t),
					s.NoShrink(true),
				).
				OnClick(func() {
					if state.AllProjectsCollapsed() {
						state.ExpandAllProjects()
					} else {
						state.CollapseAllProjects()
					}
				}).
				Children(func() {
					ui.Dynamic(func() {
						if state.AllProjectsCollapsed() {
							icons.Render(icons.ExpandAll, 12)
							return
						}
						icons.Render(icons.CollapseAll, 12)
					})
				})
		})

		ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
			filterBtn := ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Filter and sort projects").
				Tooltip("Filter & sort").
				Style(s.Dynamic(func() s.Attr {
					g := state.GroupMode.Get()
					sm := state.SortMode.Get()
					sh := state.ShowHidden.Get()
					active := g != GroupByProject || sm != SortByRecent || sh
					fg := kit.Color(p.TextSub)
					if active {
						fg = kit.AccentFill(p)
					}
					return s.Of(
						s.Size(22),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(4),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Cursor(s.CursorPointer),
						s.TextColor(fg),
						s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
						kit.FocusRingShadow(t),
						s.NoShrink(true),
					)
				})).
				PopoverMenuButton(func(m *ui.Menu) {
					m.Item("Group by project").Checked(state.GroupMode.Peek() == GroupByProject).OnClick(func() {
						state.GroupMode.Set(GroupByProject)
					})
					m.Item("Group by status").Checked(state.GroupMode.Peek() == GroupByStatus).OnClick(func() {
						state.GroupMode.Set(GroupByStatus)
					})
					m.Separator()
					m.Item("Sort by recent").Checked(state.SortMode.Peek() == SortByRecent).OnClick(func() {
						state.SortMode.Set(SortByRecent)
					})
					m.Item("Sort by name").Checked(state.SortMode.Peek() == SortByName).OnClick(func() {
						state.SortMode.Set(SortByName)
					})
					m.Item("Sort manually").Checked(state.SortMode.Peek() == SortByManual).OnClick(func() {
						state.SortMode.Set(SortByManual)
					})
					m.Separator()
					m.Item("Show hidden projects").Checked(state.ShowHidden.Peek()).OnClick(func() {
						next := !state.ShowHidden.Peek()
						state.ShowHidden.Set(next)
						if props.Actions.RefreshCatalog != nil {
							props.Actions.RefreshCatalog(next)
						}
					})
					m.Item("Refresh").OnClick(func() {
						if props.Actions.RefreshCatalog != nil {
							props.Actions.RefreshCatalog(state.ShowHidden.Peek())
						}
					})
				}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
			filterBtn.Children(func() {
				renderSidebarIcon(iconFilter, 13)
			})

			addProjBtn := ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Add project").
				Tooltip("Add project").
				Style(
					s.Size(22),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(4),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Cursor(s.CursorPointer),
					s.TextColor(kit.Color(p.TextSub)),
					s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
					kit.FocusRingShadow(t),
					s.NoShrink(true),
				).
				PopoverMenuButton(func(m *ui.Menu) {
					m.Item("Browse existing folder...").OnClick(func() {
						state.OpenAddProject("", AddModeBrowse, "")
					})
					m.Item("Clone Git repository...").OnClick(func() {
						state.OpenAddProject("", AddModeClone, "")
					})
					m.Item("Create new project...").OnClick(func() {
						state.OpenAddProject("", AddModeCreate, "")
					})
					m.Separator()
					m.Item("Manage SSH hosts...").OnClick(func() {
						state.OpenSSHHostDialog()
					})
				}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
			addProjBtn.Children(func() {
				renderSidebarIcon(iconFolderPlus, 13)
			})

			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Toggle activity").
				Tooltip("Activity").
				Checked(state.ActivityOpen.Get).
				Style(s.Dynamic(func() s.Attr {
					bg := s.Transparent
					fg := p.TextSub
					if state.ActivityOpen.Get() {
						bg = sidebarActiveWash(p)
						fg = p.TextMain
					}
					return s.Of(
						s.Height(22),
						s.MinWidth(22),
						s.Padding(0, 4),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Gap(3),
						s.Radius(4),
						s.Background(bg),
						s.BorderWidth(0),
						s.TextColor(kit.Color(fg)),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
						kit.FocusRingShadow(t),
						s.NoShrink(true),
					)
				})).
				OnClick(func() {
					state.ActivityOpen.Set(!state.ActivityOpen.Peek())
				}).
				Children(func() {
					renderSidebarIcon(iconBell, 13)
					ui.Show(func() bool { return state.AttentionCount() > 0 }, func() {
						ui.Row().Style(
							s.Padding(0, 4),
							s.Height(14),
							s.Radius(7),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Background(kit.AccentFill(p)),
							s.NoShrink(true),
						).Children(func() {
							kit.TabularText(
								func() string { return strconv.Itoa(state.AttentionCount()) },
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(10),
								s.FontWeight(s.Semibold),
								s.TextColor(kit.AccentOnFill(p)),
							)
						})
					})
				})

			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("New workspace").
				Tooltip("New workspace").
				Style(
					s.Size(22),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(4),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Cursor(s.CursorPointer),
					s.TextColor(kit.Color(p.TextSub)),
					s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
					kit.FocusRingShadow(t),
					s.NoShrink(true),
				).
				OnClick(func() {
					state.OpenNewWorkspace("", "")
				}).
				Children(func() {
					icons.Render(icons.Plus, 13)
				})
		})
	})
}

func renderStatusBanners(t kit.Tokens, state *State) {
	p := t.Palette
	errFg := theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Surface2, theme.MinContrastText)
	ui.Show(func() bool { return state.Error.Get() != "" }, func() {
		ui.Row().Role(ui.RoleAlert).Label("Projects error").Style(
			s.Width(s.Fill),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(5, 8),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(kit.Color(p.StatusError).Alpha(0.5)),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(errFg)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Warning, 12)
			})
			ui.Text(state.Error.Get).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(errFg)),
				s.Grow(1),
				s.MinWidth(0),
			)
			ui.Row().Focusable().Role(ui.RoleButton).Label("Dismiss error").Style(
				s.Size(18),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(3),
				s.Cursor(s.CursorPointer),
				s.TextColor(kit.Color(p.TextSub)),
				s.Hover(s.Background(kit.Color(p.Surface3)), s.TextColor(kit.Color(p.TextMain))),
				kit.FocusRing(t),
				s.NoShrink(true),
			).OnClick(func() { state.Error.Set("") }).Children(func() {
				icons.Render(icons.Close, 10)
			})
		})
	})

	ui.Show(func() bool { return state.Notice.Get() != "" }, func() {
		ui.Row().Label("Projects notice").Style(
			s.Width(s.Fill),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(5, 8),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(state.Notice.Get).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
			)
			ui.Row().Focusable().Role(ui.RoleButton).Label("Dismiss notice").Style(
				s.Size(18),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(3),
				s.Cursor(s.CursorPointer),
				s.TextColor(kit.Color(p.TextSub)),
				s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
				kit.FocusRing(t),
				s.NoShrink(true),
			).OnClick(func() { state.Notice.Set("") }).Children(func() {
				icons.Render(icons.Close, 10)
			})
		})
	})
}

func renderActivityView(t kit.Tokens, state *State, props Props) {
	p := t.Palette
	ui.Column().Role(ui.RoleRegion).Label("Activity view").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Padding(4, 8, 4, 10),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Text("Activity").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
				kit.TabularText(
					func() string { return strconv.Itoa(state.AttentionCount()) },
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Close activity").
				Style(
					s.Align(s.Center),
					s.Gap(3),
					s.Padding(2, 6),
					s.Radius(4),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.TextColor(kit.Color(p.TextSub)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
					kit.FocusRingShadow(t),
				).
				OnClick(func() { state.ActivityOpen.Set(false) }).
				Children(func() {
					icons.Render(icons.ChevronLeft, 11)
					ui.Text("Back").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
		})

		ui.Show(func() bool { return len(state.ActivityRows()) == 0 }, func() {
			kit.EmptyState(kit.EmptyStateProps{
				Tokens:      t,
				Icon:        icons.Inbox,
				Title:       "All quiet",
				Description: "No active or unread agent sessions.",
				Centered:    true,
			})
		})

		keyOf := func(row Row) string { return row.Key }
		ui.List(state.ActivityRows, keyOf, func(row Row, _ ui.ListRow) {
			renderActivityRow(t, state, row, props)
		}).
			RowLabel(func(row Row) string { return row.Title }).
			RowStyle(s.Of(s.Width(s.Fill), s.Padding(1, 4))).
			Label("Activity list").
			Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Padding(4, 0))
	})
}

func renderActivityRow(t kit.Tokens, state *State, row Row, props Props) {
	p := t.Palette
	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label("Activity "+row.Title).
		Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(6, 8),
			s.Radius(6),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(sidebarHoverWash(p))),
			kit.FocusRingShadow(t),
		).
		OnClick(func() {
			state.SetActiveWorkspace(row.WorkspaceID)
			state.SetActiveChatSession(row.SessionID)
			state.ActivityOpen.Set(false)
			if props.Actions.ActivateChatSession != nil {
				props.Actions.ActivateChatSession(row.ProjectID, row.WorkspaceID, row.SessionID)
			}
		}).
		Children(func() {
			renderAgentStatusGlyph(t, row)
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				RenderHarnessIcon(row.Agent, 13)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text(row.Title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.Grow(1),
						s.MinWidth(0),
					)
					if row.RelativeAge != "" {
						kit.TabularText(
							row.RelativeAge,
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(10),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
				})
				if row.Subtitle != "" {
					ui.Text(row.Subtitle).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(10),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				}
			})
		})
}

func renderProjectsList(t kit.Tokens, state *State, props Props) {
	ui.Show(func() bool { return len(state.VisibleRows()) == 0 }, func() {
		kit.EmptyState(kit.EmptyStateProps{
			Tokens:      t,
			Icon:        icons.Folder,
			Title:       "No projects yet",
			Description: "Add a local, WSL, or SSH folder to organize workspaces.",
			ActionText:  "Add project",
			ActionLabel: "Add first project",
			ActionIcon:  icons.Plus,
			OnAction:    func() { state.OpenAddProject("", AddModeBrowse, "") },
		})
	})

	keyOf := func(row Row) string { return row.Key }
	ui.List(state.VisibleRows, keyOf, func(row Row, _ ui.ListRow) {
		switch row.Kind {
		case RowStatusHeader:
			renderStatusHeaderRow(t, row)
		case RowProject:
			renderProjectRow(t, state, row, props)
		case RowWorktree:
			renderWorktreeRow(t, state, row, props)
		case RowAgent:
			renderAgentRow(t, state, row, props)
		}
	}).
		RowLabel(func(row Row) string { return row.Title }).
		RowStyle(s.Of(s.Width(s.Fill))).
		Label("Projects list").
		Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Padding(2, 0, 6, 0),
		)
}

func renderStatusHeaderRow(t kit.Tokens, row Row) {
	p := t.Palette
	topPad := float32(8)
	if row.IsFirst {
		topPad = 2
	}
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Padding(topPad, 10, 4, 10),
	).Children(func() {
		ui.Text(row.Title).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(11),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextHint)),
			s.SingleLine(true),
		)
		kit.TabularText(
			strconv.Itoa(row.WorkspaceCount),
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(10),
			s.TextColor(kit.Color(p.TextHint)),
		)
	})
}

func renderProjectRow(t kit.Tokens, state *State, row Row, props Props) {
	p := t.Palette
	buildProjectMenu := func(m *ui.Menu) {
		m.Item("New workspace...").OnClick(func() {
			state.OpenNewWorkspace(row.ProjectID, "")
		})
		m.Item("Bind another environment...").OnClick(func() {
			state.OpenAddProject("", AddModeBrowse, row.ProjectID)
		})
		m.Submenu("Badge color", func(sub *ui.Menu) {
			palette := append(append([]string(nil), coreprojects.AutoPalette...), coreprojects.DefaultBadgeColor)
			for _, hex := range palette {
				colorVal := hex
				sub.Item(colorVal).Checked(strings.EqualFold(row.BadgeColor, colorVal)).OnClick(func() {
					applyProjectUpdate(state, props, rpcv1.ProjectUpdateParams{
						ProjectID:  row.ProjectID,
						BadgeColor: &colorVal,
					})
				})
			}
		})
		m.Submenu("Icon style", func(sub *ui.Menu) {
			choices := []struct {
				label string
				kind  string
				val   string
			}{
				{"Letters monogram", coreprojects.IconKindLetters, coreprojects.SuggestMonogram(row.Title, nil)},
				{"Folder icon", coreprojects.IconKindLucide, "folder"},
				{"Code icon", coreprojects.IconKindLucide, "code"},
				{"Terminal icon", coreprojects.IconKindLucide, "terminal"},
				{"Git icon", coreprojects.IconKindLucide, "git"},
			}
			for _, ch := range choices {
				k, v := ch.kind, ch.val
				sub.Item(ch.label).Checked(row.IconKind == k && (k == coreprojects.IconKindLetters || row.IconValue == v)).OnClick(func() {
					applyProjectUpdate(state, props, rpcv1.ProjectUpdateParams{
						ProjectID: row.ProjectID,
						IconKind:  &k,
						IconValue: &v,
					})
				})
			}
		})
		if row.ProjectKind == coreprojects.ProjectKindGit {
			m.Item("Scan Git worktrees").OnClick(func() {
				applyProjectUpdate(state, props, rpcv1.ProjectUpdateParams{
					ProjectID:       row.ProjectID,
					RescanWorktrees: true,
				})
			})
		}
		m.Separator()
		nextHidden := !row.Hidden
		hideLabel := "Hide project"
		if row.Hidden {
			hideLabel = "Unhide project"
		}
		m.Item(hideLabel).OnClick(func() {
			applyProjectUpdate(state, props, rpcv1.ProjectUpdateParams{
				ProjectID: row.ProjectID,
				Hidden:    &nextHidden,
			})
		})
		m.Item("Remove project").Danger().OnClick(func() {
			if props.Actions.RemoveProject != nil {
				props.Actions.RemoveProject(row.ProjectID, func(err error) {
					if err != nil {
						state.Error.Set(err.Error())
					}
				})
			}
		})
	}

	topPad := float32(10)
	if row.IsFirst {
		topPad = 4
	}
	ui.Box().Style(s.Width(s.Fill), s.Padding(topPad, 6, 1, 6)).Children(func() {
		ui.Row().Group().PopoverMenu(buildProjectMenu).Style(
			s.Width(s.Fill),
			s.Height(28),
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(0, 4, 0, 6),
			s.Radius(6),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Hover(s.Background(sidebarHoverWash(p))),
		).Children(func() {
			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Project "+row.Title).
				Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Height(s.Fill),
					s.Align(s.Center),
					s.Gap(7),
					s.Radius(4),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					kit.FocusRingShadow(t),
					s.Cursor(s.CursorPointer),
					s.Overflow(s.ClipX),
				).
				OnClick(func() { state.ToggleProjectCollapsed(row.ProjectID) }).
				Children(func() {
					RenderProjectAvatar(t, row.Title, row.IconKind, row.IconValue, row.BadgeColor)
					ui.Text(row.Title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.MinWidth(0),
					)
					if row.Hidden {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: "Hidden", Tone: kit.BadgeMuted})
					}
				})

			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(1),
				s.NoShrink(true),
				s.Opacity(0),
				s.GroupHover(s.Opacity(1)),
				s.GroupFocusWithin(s.Opacity(1)),
			).Children(func() {
				ui.Row().
					Focusable().
					Role(ui.RoleButton).
					Label("Toggle " + row.Title).
					Style(compactHoverBtnStyle(t)).
					OnClick(func() { state.ToggleProjectCollapsed(row.ProjectID) }).
					Children(func() {
						if row.Collapsed {
							icons.Render(icons.ChevronRight, 11)
						} else {
							icons.Render(icons.ChevronDown, 11)
						}
					})

				moreBtn := ui.Row().
					Focusable().
					Role(ui.RoleButton).
					Label("Project menu "+row.Title).
					Style(compactHoverBtnStyle(t)).
					PopoverMenuButton(buildProjectMenu, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
				moreBtn.Children(func() {
					icons.Render(icons.MoreVertical, 12)
				})

				ui.Row().
					Focusable().
					Role(ui.RoleButton).
					Label("New workspace in " + row.Title).
					Tooltip("New workspace").
					Style(compactHoverBtnStyle(t)).
					OnClick(func() { state.OpenNewWorkspace(row.ProjectID, "") }).
					Children(func() {
						icons.Render(icons.Plus, 12)
					})
			})
		})
	})
}

func renderWorktreeRow(t kit.Tokens, state *State, row Row, props Props) {
	p := t.Palette
	buildWorktreeMenu := func(m *ui.Menu) {
		m.Item("New Native Chat").OnClick(func() {
			if props.Actions.OpenNewChat != nil {
				props.Actions.OpenNewChat(row.ProjectID, row.WorkspaceID)
			}
		})
		m.Item("New Terminal").OnClick(func() {
			if props.Actions.OpenNewTerminal != nil {
				props.Actions.OpenNewTerminal(row.ProjectID, row.WorkspaceID)
			}
		})
		m.Separator()
		pinNext := !row.Pinned
		pinLabel := "Pin workspace"
		if row.Pinned {
			pinLabel = "Unpin workspace"
		}
		m.Item(pinLabel).OnClick(func() {
			applyWorkspaceUpdate(state, props, rpcv1.WorkspaceUpdateParams{
				WorkspaceID: row.WorkspaceID,
				Pinned:      &pinNext,
			})
		})
		unreadNext := !row.Unread
		unreadLabel := "Mark as unread"
		if row.Unread {
			unreadLabel = "Mark as read"
		}
		m.Item(unreadLabel).OnClick(func() {
			applyWorkspaceUpdate(state, props, rpcv1.WorkspaceUpdateParams{
				WorkspaceID: row.WorkspaceID,
				Unread:      &unreadNext,
			})
		})
		m.Separator()
		m.Item("Open in Files").OnClick(func() {
			if props.Actions.OpenInFiles != nil {
				props.Actions.OpenInFiles(row.ProjectID, row.WorkspaceID)
			}
		})
		if row.ProjectKind == coreprojects.ProjectKindGit {
			m.Item("Open in Git Review").OnClick(func() {
				if props.Actions.OpenInGitReview != nil {
					props.Actions.OpenInGitReview(row.ProjectID, row.WorkspaceID)
				}
			})
		}
		m.Separator()
		m.Item("Remove workspace").Danger().OnClick(func() {
			if props.Actions.RemoveWorkspace != nil {
				props.Actions.RemoveWorkspace(rpcv1.WorkspaceRemoveParams{WorkspaceID: row.WorkspaceID}, func(err error) {
					if err != nil {
						state.Error.Set(err.Error())
					}
				})
			}
		})
		if !row.IsMain && row.ProjectKind == coreprojects.ProjectKindGit {
			m.Item("Delete Git worktree").Danger().OnClick(func() {
				if props.Actions.RemoveWorkspace != nil {
					props.Actions.RemoveWorkspace(rpcv1.WorkspaceRemoveParams{
						WorkspaceID:    row.WorkspaceID,
						RemoveWorktree: true,
					}, func(err error) {
						if err != nil {
							state.Error.Set(err.Error())
						}
					})
				}
			})
		}
	}

	ui.Box().Style(s.Width(s.Fill), s.Padding(1, 6, 1, 14)).Children(func() {
		card := ui.Column().
			Focusable().
			Role(ui.RoleButton).
			Label("Workspace " + row.Title).
			PopoverMenu(buildWorktreeMenu).
			Style(s.Dynamic(func() s.Attr {
				active := state.ActiveWorkspaceID.Get() == row.WorkspaceID && state.ActiveChatSessionID.Get() == ""
				bg := s.Transparent
				hoverBg := sidebarHoverWash(p)
				if active {
					bg = sidebarActiveWash(p)
					hoverBg = bg
				}
				return s.Of(
					s.Width(s.Fill),
					s.Padding(5, 8),
					s.Gap(2),
					s.Radius(6),
					s.Background(bg),
					s.BorderWidth(0),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(hoverBg)),
					kit.FocusRingShadow(t),
				)
			})).
			OnClick(func() {
				state.SetActiveWorkspace(row.WorkspaceID)
				state.SetActiveChatSession("")
				if props.Actions.ActivateWorkspace != nil {
					props.Actions.ActivateWorkspace(row.ProjectID, row.WorkspaceID)
				}
			})
		if row.Path != "" {
			card.Tooltip(row.Path)
		}
		card.Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				renderWorktreeStatusSlot(t, row)
				ui.Text(row.Title).Style(s.Dynamic(func() s.Attr {
					active := state.ActiveWorkspaceID.Get() == row.WorkspaceID && state.ActiveChatSessionID.Get() == ""
					weight := s.Medium
					if active {
						weight = s.Semibold
					}
					return s.Of(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(weight),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.MinWidth(0),
					)
				}))
				if row.IsMain {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						renderSidebarIcon(iconHouse, 11)
					})
				}
				if row.Pinned {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.Pin, 10)
					})
				}
				ui.Spacer()
				switch row.Status {
				case "needs_approval":
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Needs you", Tone: kit.BadgeWarning})
				case "failed":
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Failed", Tone: kit.BadgeError})
				default:
					if row.RelativeAge != "" {
						kit.TabularText(
							row.RelativeAge,
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
				}
			})

			if row.ShowEnvBadge || row.Subtitle != "" {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(5),
					s.Padding(0, 0, 0, 22),
				).Children(func() {
					if row.ShowEnvBadge {
						renderEnvMeta(t, row.EnvKind, row.EnvLabel)
					}
					if row.ShowEnvBadge && row.Subtitle != "" {
						ui.Text("\u00b7").Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(11),
							s.TextColor(kit.Color(p.TextHint)),
							s.NoShrink(true),
						)
					}
					if row.Subtitle != "" {
						ui.Text(row.Subtitle).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(11),
							s.TextColor(kit.Color(p.TextSub)),
							s.SingleLine(true),
							s.Grow(1),
							s.MinWidth(0),
						)
					}
				})
			}
		})
	})
}

func renderWorktreeStatusSlot(t kit.Tokens, row Row) {
	p := t.Palette
	ui.Row().Style(
		s.Position(s.Relative),
		s.Size(16),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		switch row.Status {
		case "running":
			ui.Box().Style(s.TextColor(kit.AccentFill(p))).Children(func() {
				renderSidebarIcon(iconSpinner, 13)
			})
		case "needs_approval":
			ui.Box().Style(s.TextColor(kit.Color(p.StatusWarning))).Children(func() {
				renderSidebarIcon(iconQuestion, 13)
			})
		case "failed":
			ui.Box().Style(s.Size(8), s.Radius(4), s.Background(kit.Color(p.StatusError)))
		default:
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() {
				if row.ProjectKind == coreprojects.ProjectKindFolder {
					icons.Render(icons.Folder, 13)
				} else {
					icons.Render(icons.Git, 13)
				}
			})
		}
		if row.Unread {
			ui.Box().IgnoreInput(true).Style(
				s.Position(s.Absolute),
				s.Right(0),
				s.Bottom(0),
				s.Size(6),
				s.Radius(3),
				s.Background(kit.AccentFill(p)),
			)
		}
	})
}

func renderEnvMeta(t kit.Tokens, envKind, label string) {
	p := t.Palette
	ui.Row().Style(
		s.Align(s.Center),
		s.Gap(4),
		s.NoShrink(true),
	).Children(func() {
		switch envKind {
		case coreprojects.EnvKindWSL:
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				renderSidebarIcon(iconLinux, 11)
			})
		case coreprojects.EnvKindSSH:
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				renderSidebarIcon(iconServer, 11)
			})
		}
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(11),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
}

func renderAgentRow(t kit.Tokens, state *State, row Row, props Props) {
	p := t.Palette
	buildAgentMenu := func(m *ui.Menu) {
		m.Item("Open session").OnClick(func() {
			state.SetActiveWorkspace(row.WorkspaceID)
			state.SetActiveChatSession(row.SessionID)
			if props.Actions.ActivateChatSession != nil {
				props.Actions.ActivateChatSession(row.ProjectID, row.WorkspaceID, row.SessionID)
			}
		})
		m.Item("Continue in terminal").OnClick(func() {
			if props.Actions.ContinueInTerminal != nil {
				props.Actions.ContinueInTerminal(row.ProjectID, row.WorkspaceID, row.SessionID)
			}
		})
		m.Separator()
		m.Item("Close session").Danger().OnClick(func() {
			if props.Actions.CloseChatSession != nil {
				props.Actions.CloseChatSession(row.ProjectID, row.WorkspaceID, row.SessionID)
			}
		})
	}

	ui.Box().Style(s.Width(s.Fill), s.Padding(0, 6, 0, 21)).Children(func() {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(1, 0, 1, 7),
			s.BorderWidth(0, 0, 0, 1),
			s.BorderColor(kit.Color(p.Outline).Alpha(0.35)),
		).Children(func() {
			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Agent " + row.Title).
				PopoverMenu(buildAgentMenu).
				Style(s.Dynamic(func() s.Attr {
					active := state.ActiveChatSessionID.Get() == row.SessionID
					bg := s.Transparent
					hoverBg := sidebarHoverWash(p)
					if active {
						bg = sidebarActiveWash(p)
						hoverBg = bg
					}
					return s.Of(
						s.Width(s.Fill),
						s.Height(24),
						s.Padding(0, 8, 0, 6),
						s.Align(s.Center),
						s.Gap(6),
						s.Radius(5),
						s.Background(bg),
						s.BorderWidth(0),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(hoverBg)),
						kit.FocusRingShadow(t),
					)
				})).
				OnClick(func() {
					state.SetActiveWorkspace(row.WorkspaceID)
					state.SetActiveChatSession(row.SessionID)
					if props.Actions.ActivateChatSession != nil {
						props.Actions.ActivateChatSession(row.ProjectID, row.WorkspaceID, row.SessionID)
					}
				}).
				Children(func() {
					renderAgentStatusGlyph(t, row)
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						RenderHarnessIcon(row.Agent, 12)
					})
					ui.Text(row.Title).Style(s.Dynamic(func() s.Attr {
						active := state.ActiveChatSessionID.Get() == row.SessionID
						fg := p.TextSub
						weight := s.Regular
						if row.Unread || active {
							fg = p.TextMain
							weight = s.Medium
						}
						return s.Of(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(weight),
							s.TextColor(kit.Color(fg)),
							s.SingleLine(true),
							s.Grow(1),
							s.MinWidth(0),
						)
					}))
					if row.RelativeAge != "" {
						kit.TabularText(
							row.RelativeAge,
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(10),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
				})
		})
	})
}

func renderAgentStatusGlyph(t kit.Tokens, row Row) {
	p := t.Palette
	greenFg := theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface1, theme.MinContrastNonText)
	ui.Row().Style(
		s.Width(16),
		s.Height(14),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(2),
		s.NoShrink(true),
	).Children(func() {
		switch row.Status {
		case "running":
			ui.Box().Style(s.TextColor(kit.AccentFill(p))).Children(func() {
				renderSidebarIcon(iconSpinner, 11)
			})
		case "needs_approval":
			ui.Box().Style(s.TextColor(kit.Color(p.StatusWarning))).Children(func() {
				renderSidebarIcon(iconQuestion, 11)
			})
		case "failed":
			ui.Box().Style(s.Size(6), s.Radius(3), s.Background(kit.Color(p.StatusError)))
		case "completed":
			if row.Unread {
				ui.Box().Style(s.Size(5), s.Radius(3), s.Background(kit.Color(greenFg)))
				ui.Box().Style(s.TextColor(kit.Color(greenFg))).Children(func() {
					icons.Render(icons.Check, 10)
				})
			} else {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() {
					icons.Render(icons.Check, 10)
				})
			}
		default:
			dotColor := kit.Color(p.TextSub)
			if row.Unread {
				dotColor = kit.AccentFill(p)
			}
			ui.Box().Style(s.Size(5), s.Radius(3), s.Background(dotColor))
		}
	})
}

func compactHoverBtnStyle(t kit.Tokens) s.Attr {
	p := t.Palette
	return s.Of(
		s.Size(20),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(4),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.TextColor(kit.Color(p.TextSub)),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08)), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRingShadow(t),
		s.NoShrink(true),
	)
}

func applyProjectUpdate(state *State, props Props, params rpcv1.ProjectUpdateParams) {
	if props.Actions.UpdateProject == nil {
		return
	}
	props.Actions.UpdateProject(params, func(_ rpcv1.Project, err error) {
		if err != nil {
			state.Error.Set(err.Error())
		}
	})
}

func applyWorkspaceUpdate(state *State, props Props, params rpcv1.WorkspaceUpdateParams) {
	if props.Actions.UpdateWorkspace == nil {
		return
	}
	props.Actions.UpdateWorkspace(params, func(_ rpcv1.Workspace, err error) {
		if err != nil {
			state.Error.Set(err.Error())
		}
	})
}
