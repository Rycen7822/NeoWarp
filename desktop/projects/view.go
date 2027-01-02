package projects

import (
	"slices"
	"strconv"
	"strings"

	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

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
		renderRenameChatDialog(t, props)
		renderResumeHarnessDialog(t, props)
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
		title = t.T(i18n.KeyPaletteCategoryProjects)
	}

	ui.Row().Group().Label("Projects header").Style(
		s.Width(s.Fill),
		s.Height(32),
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
					Label("Toggle Projects").
					Style(
						s.MinHeight(26),
						s.Align(s.Center),
						s.Gap(4),
						s.Padding(3, 5),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(sidebarHoverWash(p))),
						kit.FocusRingShadow(t),
					).
					OnClick(func() {
						state.ToggleSectionCollapsed()
					}).
					Children(func() {
						ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
							ui.Dynamic(func() {
								if state.SectionCollapsed.Get() {
									icons.Render(icons.ChevronRight, kit.IconSizeMicro)
									return
								}
								icons.Render(icons.ChevronDown, kit.IconSizeMicro)
							})
						})
						kit.MicroLabel(t, title, s.SingleLine(true))
					})
			} else {
				kit.MicroLabel(t, title, s.SingleLine(true))
			}

			kit.IconButton(kit.IconButtonProps{
				Tokens:  t,
				Label:   "Collapse or expand all projects",
				Tooltip: t.T(i18n.KeyProjectsCollapseOrExpandAll),
				Size:    kit.IconButtonCompact,
				OnClick: func() {
					if state.AllProjectsCollapsed() {
						state.ExpandAllProjects()
					} else {
						state.CollapseAllProjects()
					}
				},
				Content: func() {
					ui.Dynamic(func() {
						if state.AllProjectsCollapsed() {
							icons.Render(icons.ExpandAll, 15)
							return
						}
						icons.Render(icons.CollapseAll, 15)
					})
				},
			})
		})

		ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
			filterBtn := ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Filter and sort projects").
				Tooltip(t.T(i18n.KeyProjectsFilterSort)).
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
						s.Size(kit.IconButtonCompact),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(kit.RadiusSM),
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
					kit.MenuMotion(m)
					m.Item(t.T(i18n.KeyProjectsGroupByProject)).Checked(state.GroupMode.Peek() == GroupByProject).OnClick(func() {
						state.GroupMode.Set(GroupByProject)
					})
					m.Item(t.T(i18n.KeyProjectsGroupByStatus)).Checked(state.GroupMode.Peek() == GroupByStatus).OnClick(func() {
						state.GroupMode.Set(GroupByStatus)
					})
					m.Separator()
					m.Item(t.T(i18n.KeyProjectsSortByRecent)).Checked(state.SortMode.Peek() == SortByRecent).OnClick(func() {
						state.SortMode.Set(SortByRecent)
					})
					m.Item(t.T(i18n.KeyProjectsSortByName)).Checked(state.SortMode.Peek() == SortByName).OnClick(func() {
						state.SortMode.Set(SortByName)
					})
					m.Item(t.T(i18n.KeyProjectsSortManually)).Checked(state.SortMode.Peek() == SortByManual).OnClick(func() {
						state.SortMode.Set(SortByManual)
					})
					m.Separator()
					m.Item(t.T(i18n.KeyProjectsShowHiddenProjects)).Checked(state.ShowHidden.Peek()).OnClick(func() {
						next := !state.ShowHidden.Peek()
						state.ShowHidden.Set(next)
						if props.Actions.RefreshCatalog != nil {
							props.Actions.RefreshCatalog(next)
						}
					})
					m.Item(t.T(i18n.KeyCommonRefresh)).OnClick(func() {
						if props.Actions.RefreshCatalog != nil {
							props.Actions.RefreshCatalog(state.ShowHidden.Peek())
						}
					})
				}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
			filterBtn.Children(func() {
				renderSidebarIcon(iconFilter, 15)
			})

			addProjBtn := kit.IconButton(kit.IconButtonProps{
				Tokens:  t,
				Label:   "Add project",
				Tooltip: t.T(i18n.KeyProjectsAddProject),
				Size:    kit.IconButtonCompact,
				Content: func() {
					renderSidebarIcon(iconFolderPlus, 15)
				},
			})
			addProjBtn.PopoverMenuButton(func(m *ui.Menu) {
				kit.MenuMotion(m)
				m.Item(t.T(i18n.KeyProjectsBrowseExistingFolder)).OnClick(func() {
					state.OpenAddProject("", AddModeBrowse, "")
				})
				m.Item(t.T(i18n.KeyProjectsCloneGitRepository)).OnClick(func() {
					state.OpenAddProject("", AddModeClone, "")
				})
				m.Item(t.T(i18n.KeyProjectsCreateNewProject)).OnClick(func() {
					state.OpenAddProject("", AddModeCreate, "")
				})
				m.Separator()
				m.Item(t.T(i18n.KeyProjectsManageSshHosts)).OnClick(func() {
					state.OpenSSHHostDialog()
				})
			}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})

			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Toggle activity").
				Tooltip(t.T(i18n.KeyProjectsActivity)).
				Checked(state.ActivityOpen.Get).
				Style(s.Dynamic(func() s.Attr {
					bg := s.Transparent
					fg := p.TextSub
					if state.ActivityOpen.Get() {
						bg = sidebarActiveWash(p)
						fg = p.TextMain
					}
					return s.Of(
						s.Height(kit.IconButtonCompact),
						s.MinWidth(kit.IconButtonCompact),
						s.Padding(0, 5),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Gap(4),
						s.Radius(kit.RadiusSM),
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
					renderSidebarIcon(iconBell, 15)
					attnCount := ui.NewMemo(state.AttentionCount)
					ui.Show(func() bool { return attnCount.Get() > 0 }, func() {
						ui.Row().Style(
							s.Padding(0, 5),
							s.MinHeight(18),
							s.Radius(kit.RadiusXS),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Background(kit.AccentFill(p)),
							s.NoShrink(true),
						).Children(func() {
							ui.Text(func() string { return strconv.Itoa(attnCount.Get()) }).Style(
								kit.MonoMicroAttrs(t, "0"),
								s.FontSize(kit.MicroFontMinSize),
								s.FontWeight(s.Semibold),
								s.TextColor(kit.AccentOnFill(p)),
							)
						})
					})
				})

			kit.IconButton(kit.IconButtonProps{
				Tokens:   t,
				Label:    "New workspace",
				Tooltip:  t.T(i18n.KeyProjectsNewWorkspace),
				Size:     kit.IconButtonCompact,
				Icon:     icons.Plus,
				IconSize: 15,
				OnClick: func() {
					state.OpenNewWorkspace("", "")
				},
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
			kit.CollapseMotion(),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(errFg)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Warning, kit.IconSizeMicro)
			})
			ui.Text(state.Error.Get).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(errFg)),
				s.Grow(1),
				s.MinWidth(0),
			)
			kit.IconButton(kit.IconButtonProps{
				Tokens:   t,
				Label:    "Dismiss error",
				Size:     kit.IconButtonCompact,
				Icon:     icons.Close,
				IconSize: kit.IconSizeMicro,
				HoverBg:  p.Surface3,
				OnClick:  func() { state.Error.Set("") },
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
			kit.CollapseMotion(),
		).Children(func() {
			ui.Text(state.Notice.Get).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
			)
			kit.IconButton(kit.IconButtonProps{
				Tokens:   t,
				Label:    "Dismiss notice",
				Size:     kit.IconButtonCompact,
				Icon:     icons.Close,
				IconSize: kit.IconSizeMicro,
				HoverBg:  p.Surface2,
				OnClick:  func() { state.Notice.Set("") },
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
				kit.MicroLabel(t, t.T(i18n.KeyProjectsActivity), s.TextColor(kit.Color(p.TextMain)))
				ui.Text(func() string { return strconv.Itoa(state.AttentionCount()) }).Style(
					kit.MonoMicroAttrs(t, "0"),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Close activity").
				Style(
					s.MinHeight(kit.IconButtonCompact),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(4, 8),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.TextColor(kit.Color(p.TextSub)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
					kit.FocusRingShadow(t),
				).
				OnClick(func() { state.ActivityOpen.Set(false) }).
				Children(func() {
					icons.Render(icons.ChevronLeft, kit.IconSizeMicro)
					ui.Text(t.T(i18n.KeyCommonBack)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
		})

		actRows := ui.NewMemoFunc(state.ActivityRows, slices.Equal)
		ui.Show(func() bool { return len(actRows.Get()) == 0 }, func() {
			kit.EmptyState(kit.EmptyStateProps{
				Tokens:      t,
				Icon:        icons.Inbox,
				Title:       t.T(i18n.KeyProjectsAllQuiet),
				Description: t.T(i18n.KeyProjectsNoActiveOrUnreadAgent),
				Centered:    true,
			})
		})

		keyOf := func(row Row) string { return row.Key }
		ui.List(actRows.Get, keyOf, func(row Row, _ ui.ListRow) {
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
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(sidebarHoverWash(p))),
			s.Pressed(s.Scale(0.985)),
			kit.ButtonPressMotion(),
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
			renderAgentStatusGlyph(t, row, props.WindowPaused)
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				RenderHarnessIcon(row.Agent, 15)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				displayTitle := row.Title
				if !row.HasCustomTitle {
					displayTitle = localizedAgentTitle(t, row.Title)
				}
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text(displayTitle).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.Grow(1),
						s.MinWidth(0),
					)
					if row.RelativeAge != "" {
						age := localizedRelativeAge(t, row.RelativeAge)
						ui.Text(age).Style(
							kit.MonoMicroAttrs(t, age),
							s.TextColor(kit.Color(p.TextSub)),
							s.NoWrap(true),
						)
					}
				})
				if row.Subtitle != "" {
					ui.Text(row.Subtitle).Style(
						kit.MonoMicroAttrs(t, row.Subtitle),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				}
			})
		})
}

func renderProjectsList(t kit.Tokens, state *State, props Props) {
	visRows := ui.NewMemoFunc(state.VisibleRows, slices.Equal)
	ui.Show(func() bool { return len(visRows.Get()) == 0 }, func() {
		kit.EmptyState(kit.EmptyStateProps{
			Tokens:      t,
			Icon:        icons.Folder,
			Title:       t.T(i18n.KeyProjectsEmpty),
			Description: t.T(i18n.KeyProjectsAddALocalWslOr),
			ActionText:  t.T(i18n.KeyProjectsAddProject),
			ActionLabel: "Add first project",
			ActionIcon:  icons.Plus,
			OnAction:    func() { state.OpenAddProject("", AddModeBrowse, "") },
		})
	})

	keyOf := func(row Row) string { return row.Key }
	ui.List(visRows.Get, keyOf, func(row Row, _ ui.ListRow) {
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
		MoveAnimation(kit.ListMoveAnimation).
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
	topPad := float32(12)
	if row.IsFirst {
		topPad = 2
	}
	countText := strconv.Itoa(row.WorkspaceCount)
	title := localizedStatusGroupTitle(t, row.Title)
	ui.Row().Label(row.Title).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Padding(topPad, 10, 4, 10),
	).Children(func() {
		kit.MicroLabel(t, title, s.TextColor(kit.Color(p.TextHint)), s.SingleLine(true))
		ui.Text(countText).Style(
			kit.MonoMicroAttrs(t, countText),
			s.TextColor(kit.Color(p.TextHint)),
			s.NoWrap(true),
		)
	})
}

func renderProjectRow(t kit.Tokens, state *State, row Row, props Props) {
	p := t.Palette
	buildProjectMenu := func(m *ui.Menu) {
		kit.MenuMotion(m)
		m.Item(t.T(i18n.KeyProjectsNewWorkspace2)).OnClick(func() {
			state.OpenNewWorkspace(row.ProjectID, "")
		})
		m.Item(t.T(i18n.KeyProjectsBindAnotherEnvironment)).OnClick(func() {
			state.OpenAddProject("", AddModeBrowse, row.ProjectID)
		})
		m.Submenu(t.T(i18n.KeyProjectsBadgeColor), func(sub *ui.Menu) {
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
		m.Submenu(t.T(i18n.KeyProjectsIconStyle), func(sub *ui.Menu) {
			choices := []struct {
				label string
				kind  string
				val   string
			}{
				{t.T(i18n.KeyProjectsLettersMonogram), coreprojects.IconKindLetters, coreprojects.SuggestMonogram(row.Title, nil)},
				{t.T(i18n.KeyProjectsFolderIcon), coreprojects.IconKindLucide, "folder"},
				{t.T(i18n.KeyProjectsCodeIcon), coreprojects.IconKindLucide, "code"},
				{t.T(i18n.KeyProjectsTerminalIcon), coreprojects.IconKindLucide, "terminal"},
				{t.T(i18n.KeyProjectsGitIcon), coreprojects.IconKindLucide, "git"},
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
			m.Item(t.T(i18n.KeyProjectsScanGitWorktrees)).OnClick(func() {
				applyProjectUpdate(state, props, rpcv1.ProjectUpdateParams{
					ProjectID:       row.ProjectID,
					RescanWorktrees: true,
				})
			})
		}
		m.Separator()
		nextHidden := !row.Hidden
		hideLabel := t.T(i18n.KeyProjectsHideProject)
		if row.Hidden {
			hideLabel = t.T(i18n.KeyProjectsUnhideProject)
		}
		m.Item(hideLabel).OnClick(func() {
			applyProjectUpdate(state, props, rpcv1.ProjectUpdateParams{
				ProjectID: row.ProjectID,
				Hidden:    &nextHidden,
			})
		})
		m.Item(t.T(i18n.KeyProjectsRemoveProject)).Danger().OnClick(func() {
			if props.Actions.RemoveProject != nil {
				props.Actions.RemoveProject(row.ProjectID, func(err error) {
					if err != nil {
						state.Error.Set(err.Error())
					}
				})
			}
		})
	}

	topPad := float32(12)
	if row.IsFirst {
		topPad = 4
	}
	ui.Box().Style(s.Width(s.Fill), s.Padding(topPad, 6, 1, 6)).Children(func() {
		ui.Row().Group().PopoverMenu(buildProjectMenu).Style(
			s.Width(s.Fill),
			s.Height(34),
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(0, 4, 0, 6),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Hover(s.Background(sidebarHoverWash(p))),
			kit.HoverColorMotion(),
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
					s.Gap(8),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Pressed(s.Scale(0.985)),
					kit.ButtonPressMotion(),
					kit.FocusRingShadow(t),
					s.Cursor(s.CursorPointer),
					s.Overflow(s.ClipX),
				).
				OnClick(func() {
					state.SetActiveProject(row.ProjectID)
					state.ToggleProjectCollapsed(row.ProjectID)
					if props.Actions.SelectProject != nil {
						props.Actions.SelectProject(row.ProjectID)
					}
				}).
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
						kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyProjectsHidden), Tone: kit.BadgeMuted})
					}
				})

			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(4),
				s.NoShrink(true),
				s.Opacity(0),
				s.GroupHover(s.Opacity(1)),
				s.GroupFocusWithin(s.Opacity(1)),
				kit.HoverOpacityMotion(),
			).Children(func() {
				ui.Row().
					Focusable().
					Role(ui.RoleButton).
					Label("Toggle " + row.Title).
					Style(compactHoverBtnStyle(t)).
					OnClick(func() {
						state.SetActiveProject(row.ProjectID)
						state.ToggleProjectCollapsed(row.ProjectID)
						if props.Actions.SelectProject != nil {
							props.Actions.SelectProject(row.ProjectID)
						}
					}).
					Children(func() {
						projID := row.ProjectID
						ui.Box().Style(
							kit.ChevronMotion(),
							s.Dynamic(func() s.Attr {
								if state.CollapsedProjects.Has(projID) {
									return s.Rotate(0)
								}
								return s.Rotate(90)
							}),
						).Children(func() {
							icons.Render(icons.ChevronRight, kit.IconSizeMicro)
						})
					})

				moreBtn := ui.Row().
					Focusable().
					Role(ui.RoleButton).
					Label("Project menu "+row.Title).
					Style(compactHoverBtnStyle(t)).
					PopoverMenuButton(buildProjectMenu, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
				moreBtn.Children(func() {
					icons.Render(icons.MoreVertical, 15)
				})

				ui.Row().
					Focusable().
					Role(ui.RoleButton).
					Label("New workspace in " + row.Title).
					Tooltip(t.T(i18n.KeyProjectsNewWorkspace)).
					Style(compactHoverBtnStyle(t)).
					OnClick(func() { state.OpenNewWorkspace(row.ProjectID, "") }).
					Children(func() {
						icons.Render(icons.Plus, 15)
					})
			})
		})
	})
}

func renderWorktreeRow(t kit.Tokens, state *State, row Row, props Props) {
	p := t.Palette
	buildWorktreeMenu := func(m *ui.Menu) {
		kit.MenuMotion(m)
		m.Item(t.T(i18n.KeyProjectsNewNativeChat)).OnClick(func() {
			if props.Actions.OpenNewChat != nil {
				props.Actions.OpenNewChat(row.ProjectID, row.WorkspaceID)
			}
		})
		m.Item(t.T(i18n.KeyProjectsResumeHarnessSession)).OnClick(func() {
			if ws, ok := state.WorkspaceByID(row.WorkspaceID); ok {
				if env, ok := state.EnvironmentByID(ws.EnvID); ok && env.Kind == coreprojects.EnvKindSSH {
					if props.Actions.OpenNewChat != nil {
						props.Actions.OpenNewChat(row.ProjectID, row.WorkspaceID)
					}
					return
				}
			}
			state.OpenResumeHarness(row.ProjectID, row.WorkspaceID)
		})
		m.Item(t.T(i18n.KeyProjectsNewTerminal)).OnClick(func() {
			if props.Actions.OpenNewTerminal != nil {
				props.Actions.OpenNewTerminal(row.ProjectID, row.WorkspaceID)
			}
		})
		m.Separator()
		pinNext := !row.Pinned
		pinLabel := t.T(i18n.KeyProjectsPinWorkspace)
		if row.Pinned {
			pinLabel = t.T(i18n.KeyProjectsUnpinWorkspace)
		}
		m.Item(pinLabel).OnClick(func() {
			applyWorkspaceUpdate(state, props, rpcv1.WorkspaceUpdateParams{
				WorkspaceID: row.WorkspaceID,
				Pinned:      &pinNext,
			})
		})
		unreadNext := !row.Unread
		unreadLabel := t.T(i18n.KeyProjectsMarkAsUnread)
		if row.Unread {
			unreadLabel = t.T(i18n.KeyProjectsMarkAsRead)
		}
		m.Item(unreadLabel).OnClick(func() {
			applyWorkspaceUpdate(state, props, rpcv1.WorkspaceUpdateParams{
				WorkspaceID: row.WorkspaceID,
				Unread:      &unreadNext,
			})
		})
		m.Separator()
		m.Item(t.T(i18n.KeyProjectsOpenInFiles)).OnClick(func() {
			if props.Actions.OpenInFiles != nil {
				props.Actions.OpenInFiles(row.ProjectID, row.WorkspaceID)
			}
		})
		if row.ProjectKind == coreprojects.ProjectKindGit {
			m.Item(t.T(i18n.KeyProjectsOpenInGitReview)).OnClick(func() {
				if props.Actions.OpenInGitReview != nil {
					props.Actions.OpenInGitReview(row.ProjectID, row.WorkspaceID)
				}
			})
		}
		m.Separator()
		m.Item(t.T(i18n.KeyProjectsRemoveWorkspace)).Danger().OnClick(func() {
			if props.Actions.RemoveWorkspace != nil {
				props.Actions.RemoveWorkspace(rpcv1.WorkspaceRemoveParams{WorkspaceID: row.WorkspaceID}, func(err error) {
					if err != nil {
						state.Error.Set(err.Error())
					}
				})
			}
		})
		if !row.IsMain && row.ProjectKind == coreprojects.ProjectKindGit {
			m.Item(t.T(i18n.KeyProjectsDeleteGitWorktree)).Danger().OnClick(func() {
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
		isWorktreeActive := func() bool {
			return state.ActiveWorkspaceID.Get() == row.WorkspaceID && state.ActiveChatSessionID.Get() == ""
		}
		card := ui.Column().
			Focusable().
			Role(ui.RoleButton).
			Label("Workspace " + row.Title).
			PopoverMenu(buildWorktreeMenu).
			Style(s.Dynamic(func() s.Attr {
				hoverBg := sidebarHoverWash(p)
				if isWorktreeActive() {
					hoverBg = s.Transparent
				}
				return s.Of(
					s.Position(s.Relative),
					s.Width(s.Fill),
					s.Padding(6, 8),
					s.Gap(3),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(hoverBg)),
					s.Pressed(s.Scale(0.985)),
					kit.ButtonPressMotion(),
					kit.FocusRingShadow(t),
				)
			})).
			OnClick(func() {
				state.SelectByPointer(row.WorkspaceID, "")
				if props.Actions.ActivateWorkspace != nil {
					props.Actions.ActivateWorkspace(row.ProjectID, row.WorkspaceID)
				}
			})
		if row.Path != "" {
			card.Tooltip(row.Path)
		}
		card.Children(func() {
			ui.Show(isWorktreeActive, func() {
				ui.Box().IgnoreInput(true).Style(
					s.Position(s.Absolute),
					s.Insets(0),
					s.Radius(kit.RadiusSM),
					s.Background(sidebarActiveWash(p)),
					kit.ProjectsActiveSlideFor(row.WorkspaceID+"\x00", state.ConsumePointerNav(row.WorkspaceID, "")),
				)
			})
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				renderWorktreeStatusSlot(t, row, props.WindowPaused)
				ui.Text(row.Title).Style(s.Dynamic(func() s.Attr {
					active := state.ActiveWorkspaceID.Get() == row.WorkspaceID && state.ActiveChatSessionID.Get() == ""
					weight := s.Medium
					if active {
						weight = s.Semibold
					}
					return s.Of(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(weight),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.MinWidth(0),
					)
				}))
				if row.IsMain {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						renderSidebarIcon(iconHouse, kit.IconSizeMicro)
					})
				}
				if row.Pinned {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.Pin, 13)
					})
				}
				ui.Spacer()
				switch row.Status {
				case "needs_approval":
					kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyCommonNeedsYou), Tone: kit.BadgeWarning})
				case "failed":
					kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyCommonFailed), Tone: kit.BadgeError})
				default:
					if row.RelativeAge != "" {
						age := localizedRelativeAge(t, row.RelativeAge)
						ui.Text(age).Style(
							kit.MonoMicroAttrs(t, age),
							s.TextColor(kit.Color(p.TextSub)),
							s.NoWrap(true),
						)
					}
				}
			})

			if row.ShowEnvBadge || row.Subtitle != "" {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(5),
					s.Padding(0, 0, 0, 26),
				).Children(func() {
					if row.ShowEnvBadge {
						renderEnvMeta(t, row.EnvKind, row.EnvLabel)
					}
					if row.ShowEnvBadge && row.Subtitle != "" {
						ui.Text("\u00b7").Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextHint)),
							s.NoShrink(true),
						)
					}
					if row.Subtitle != "" {
						ui.Text(row.Subtitle).Style(
							kit.MonoMicroAttrs(t, row.Subtitle),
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

func renderWorktreeStatusSlot(t kit.Tokens, row Row, windowPaused *ui.Signal[bool]) {
	p := t.Palette
	ui.Row().Style(
		s.Position(s.Relative),
		s.Size(20),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		switch row.Status {
		case "running":
			renderRunningSpinner(15, kit.AccentFill(p), windowPaused)
		case "needs_approval":
			ui.Box().Style(s.TextColor(kit.Color(p.StatusWarning))).Children(func() {
				renderSidebarIcon(iconQuestion, 15)
			})
		case "failed":
			ui.Box().Style(s.Size(8), s.Radius(4), s.Background(kit.Color(p.StatusError)))
		default:
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() {
				if row.ProjectKind == coreprojects.ProjectKindFolder {
					icons.Render(icons.Folder, 15)
				} else {
					icons.Render(icons.Git, 15)
				}
			})
		}
		if row.Unread {
			ui.Box().IgnoreInput(true).Style(
				s.Position(s.Absolute),
				s.Right(-1),
				s.Top(0),
				s.Size(7),
				s.Radius(3.5),
				s.Background(kit.AccentFill(p)),
				s.BorderWidth(1),
				s.BorderColor(kit.Color(p.Surface1)),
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
				renderSidebarIcon(iconLinux, 13)
			})
		case coreprojects.EnvKindSSH:
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				renderSidebarIcon(iconServer, 13)
			})
		}
		display := localizedEnvLabel(t, label)
		ui.Text(display).Style(
			kit.MonoMicroAttrs(t, display),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
}

func renderAgentRow(t kit.Tokens, state *State, row Row, props Props) {
	p := t.Palette
	buildAgentMenu := func(m *ui.Menu) {
		kit.MenuMotion(m)
		m.Item(t.T(i18n.KeyProjectsOpenSession)).OnClick(func() {
			state.SetActiveWorkspace(row.WorkspaceID)
			state.SetActiveChatSession(row.SessionID)
			if props.Actions.ActivateChatSession != nil {
				props.Actions.ActivateChatSession(row.ProjectID, row.WorkspaceID, row.SessionID)
			}
		})
		m.Item(t.T(i18n.KeyProjectsRenameSession)).OnClick(func() {
			initial := ""
			if row.HasCustomTitle {
				initial = row.Title
			}
			state.OpenRenameChat(row.ProjectID, row.WorkspaceID, row.SessionID, initial)
		})
		m.Item(t.T(i18n.KeyCommonContinueInTerminal)).OnClick(func() {
			if props.Actions.ContinueInTerminal != nil {
				props.Actions.ContinueInTerminal(row.ProjectID, row.WorkspaceID, row.SessionID)
			}
		})
		m.Separator()
		m.Item(t.T(i18n.KeyProjectsCloseSession)).Danger().OnClick(func() {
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
			isAgentActive := func() bool {
				return state.ActiveWorkspaceID.Get() == row.WorkspaceID && state.ActiveChatSessionID.Get() == row.SessionID
			}
			ui.Row().
				Focusable().
				Role(ui.RoleButton).
				Label("Agent " + row.Title).
				PopoverMenu(buildAgentMenu).
				Style(s.Dynamic(func() s.Attr {
					hoverBg := sidebarHoverWash(p)
					if isAgentActive() {
						hoverBg = s.Transparent
					}
					return s.Of(
						s.Position(s.Relative),
						s.Width(s.Fill),
						s.Height(30),
						s.Padding(0, 8, 0, 6),
						s.Align(s.Center),
						s.Gap(6),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(hoverBg)),
						s.Pressed(s.Scale(0.985)),
						kit.ButtonPressMotion(),
						kit.FocusRingShadow(t),
					)
				})).
				OnClick(func() {
					state.SelectByPointer(row.WorkspaceID, row.SessionID)
					if props.Actions.ActivateChatSession != nil {
						props.Actions.ActivateChatSession(row.ProjectID, row.WorkspaceID, row.SessionID)
					}
				}).
				Children(func() {
					ui.Show(isAgentActive, func() {
						ui.Box().IgnoreInput(true).Style(
							s.Position(s.Absolute),
							s.Insets(0),
							s.Radius(kit.RadiusSM),
							s.Background(sidebarActiveWash(p)),
							kit.ProjectsActiveSlideFor(
								row.WorkspaceID+"\x00"+row.SessionID,
								state.ConsumePointerNav(row.WorkspaceID, row.SessionID),
							),
						)
					})
					renderAgentStatusGlyph(t, row, props.WindowPaused)
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						RenderHarnessIcon(row.Agent, 15)
					})
					displayTitle := row.Title
					if !row.HasCustomTitle {
						displayTitle = localizedAgentTitle(t, row.Title)
					}
					ui.Text(displayTitle).Style(s.Dynamic(func() s.Attr {
						active := isAgentActive()
						fg := p.TextSub
						weight := s.Regular
						if row.Unread || active {
							fg = p.TextMain
							weight = s.Medium
						}
						return s.Of(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(max(kit.CompactFontSize(t.UIFont)-0.5, kit.MicroFontMinSize)),
							s.FontWeight(weight),
							s.TextColor(kit.Color(fg)),
							s.SingleLine(true),
							s.Grow(1),
							s.MinWidth(0),
						)
					}))
					if row.RelativeAge != "" {
						age := localizedRelativeAge(t, row.RelativeAge)
						ui.Text(age).Style(
							kit.MonoMicroAttrs(t, age),
							s.TextColor(kit.Color(p.TextSub)),
							s.NoWrap(true),
						)
					}
				})
		})
	})
}

func renderAgentStatusGlyph(t kit.Tokens, row Row, windowPaused *ui.Signal[bool]) {
	p := t.Palette
	ui.Row().Style(
		s.Width(20),
		s.Height(18),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(2),
		s.NoShrink(true),
	).Children(func() {
		switch row.Status {
		case "running":
			renderRunningSpinner(kit.IconSizeMicro, kit.AccentFill(p), windowPaused)
		case "needs_approval":
			ui.Box().Style(s.TextColor(kit.Color(p.StatusWarning))).Children(func() {
				renderSidebarIcon(iconQuestion, kit.IconSizeMicro)
			})
		case "failed":
			ui.Box().Style(s.Size(7), s.Radius(3.5), s.Background(kit.Color(p.StatusError)))
		case "completed":
			if row.Unread {
				greenFg := theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface1, theme.MinContrastNonText)
				ui.Box().Style(s.Size(5), s.Radius(2.5), s.Background(kit.Color(greenFg)))
				ui.Box().Style(s.TextColor(kit.Color(greenFg))).Children(func() {
					icons.Render(icons.Check, 13)
				})
			} else {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() {
					icons.Render(icons.Check, 13)
				})
			}
		default:
			dotColor := kit.Color(p.TextSub)
			if row.Unread {
				dotColor = kit.AccentFill(p)
			}
			ui.Box().Style(s.Size(6), s.Radius(3), s.Background(dotColor))
		}
	})
}

func compactHoverBtnStyle(t kit.Tokens) s.Attr {
	p := t.Palette
	return s.Of(
		s.Size(kit.IconButtonCompact),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.TextColor(kit.Color(p.TextSub)),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08)), s.TextColor(kit.Color(p.TextMain))),
		s.Pressed(s.Scale(0.95)),
		kit.ButtonPressMotion(),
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

var (
	statusGroupTitleKeys = map[string]i18n.Key{
		"Needs attention": i18n.KeyProjectsGroupNeedsAttn,
		"Running":         i18n.KeyProjectsGroupRunning,
		"Pinned":          i18n.KeyProjectsPinned,
		"Recent":          i18n.KeyProjectsRecent,
	}
	localEnvLabelKeys = map[string]i18n.Key{
		"Local Windows": i18n.KeyProjectsLocalWindows,
		"Local macOS":   i18n.KeyProjectsLocalMacOS,
		"Local Linux":   i18n.KeyProjectsLocalLinux,
	}
)

func localizedStatusGroupTitle(t kit.Tokens, title string) string {
	if key, ok := statusGroupTitleKeys[title]; ok {
		return t.T(key)
	}
	return title
}

func localizedEnvLabel(t kit.Tokens, label string) string {
	if key, ok := localEnvLabelKeys[label]; ok {
		return t.T(key)
	}
	return label
}

func localizedRelativeAge(t kit.Tokens, age string) string {
	if age == "" {
		return age
	}
	if age == "now" {
		return t.T(i18n.KeyProjectsAgeNow)
	}
	if v, ok := strings.CutSuffix(age, "m"); ok {
		return t.Tf(i18n.KeyProjectsAgeMinutes, v)
	}
	if v, ok := strings.CutSuffix(age, "h"); ok {
		return t.Tf(i18n.KeyProjectsAgeHours, v)
	}
	if v, ok := strings.CutSuffix(age, "d"); ok {
		return t.Tf(i18n.KeyProjectsAgeDays, v)
	}
	return age
}

func localizedAgentTitle(t kit.Tokens, title string) string {
	if prefix, ok := strings.CutSuffix(title, " chat"); ok {
		return t.Tf(i18n.KeyProjectsAgentChatTitle, prefix)
	}
	return title
}
