package projects

import (
	"fmt"
	"strconv"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Props configures the virtualized Projects panel (mountable inside the shared
// left ResizableSidebar alongside Files).
type Props struct {
	Tokens kit.Tokens
	State  *State

	// Optional localized labels.
	Title        string
	HeaderLabel  string
	HistoryLabel string
	NewLabel     string
	EmptyText    string
	HideHeader   bool

	// Callbacks.
	OnResume           func(req ResumeRequest)
	OnToggleProjectPin func(projectID string, pinned bool)
	OnToggleSessionPin func(projectID, sessionID string, pinned bool)
	OnToggleHistory    func(showHistory bool)
	OnNewSession       func()
}

// SidebarProps wraps Projects Panel in a left-docked kit.ResizableSidebar that
// shares SidebarState width with the Files sidebar.
type SidebarProps struct {
	Props
	SidebarState   *kit.SidebarState
	MinWidth       float32
	MaxWidth       float32
	ContainerWidth func() float32
	MinMainWidth   float32
	OnWidthChange  func(width float32)
}

// Sidebar renders Projects inside a shared left kit.ResizableSidebar so Files
// and Projects share one consistent left sidebar width and collapse behavior.
func Sidebar(props SidebarProps) {
	t := kit.ResolveTokens(props.Tokens)
	kit.ResizableSidebar(kit.ResizableSidebarProps{
		Tokens:         t,
		State:          props.SidebarState,
		Side:           kit.SidebarLeft,
		MinWidth:       props.MinWidth,
		MaxWidth:       props.MaxWidth,
		ContainerWidth: props.ContainerWidth,
		MinMainWidth:   props.MinMainWidth,
		Label:          "Projects sidebar",
		HandleLabel:    "Resize left sidebar",
		OnWidthChange:  props.OnWidthChange,
		Content: func() {
			Panel(props.Props)
		},
	})
}

// Panel renders the Projects sidebar content: fixed 34px kit.PanelHeader with
// History toggle, optional error banner, and a virtualized ui.List of projects
// (Local/WSL badges + pin toggles) and sessions (provider icons + pin toggles +
// exact resume actions).
func Panel(props Props) {
	t := kit.ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	state := props.State
	if state == nil {
		state = NewState(domain.Catalog{}, false)
	}

	title := props.Title
	if title == "" {
		title = "Projects"
	}
	headerLabel := props.HeaderLabel
	if headerLabel == "" {
		headerLabel = "Projects header"
	}
	historyLabel := props.HistoryLabel
	if historyLabel == "" {
		historyLabel = "Toggle history"
	}
	newLabel := props.NewLabel
	if newLabel == "" {
		newLabel = "New CLI session"
	}
	emptyText := props.EmptyText
	if emptyText == "" {
		emptyText = "Start a CLI session or import from 0.2.0. Unpinned sessions hide after 72h."
	}

	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)
	iconSz := float32(r.IconGlyphSize)
	smallIconSz := max(iconSz-float32(r.ControlRadius), float32(r.PanelRadius)+float32(r.ControlRadius))

	triggerResume := func(projectID, sessionID string) {
		state.SelectedSession.Set(sessionID)
		req := state.ResolveResume(projectID, sessionID)
		if req.Err != nil {
			state.Error.Set(req.Err.Error())
		} else {
			state.Error.Set("")
		}
		if props.OnResume != nil {
			props.OnResume(req)
		}
	}

	ui.Column().Role(ui.RoleRegion).Label("Projects panel").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Surface1)),
		s.Overflow(s.Clip),
	).Children(func() {
		if !props.HideHeader {
			kit.PanelHeader(kit.PanelHeaderProps{
				Tokens: t,
				Title:  title,
				Label:  headerLabel,
				Leading: func() {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() {
						icons.Render(icons.Project, iconSz)
					})
				},
				Actions: func() {
					renderHeaderToggleButton(t, historyLabel, state.ShowHistory, func() {
						next := state.ToggleShowHistory()
						if props.OnToggleHistory != nil {
							props.OnToggleHistory(next)
						}
					}, func() {
						renderLocalIcon("history", smallIconSz)
					})
					if props.OnNewSession != nil {
						renderHeaderActionButton(t, newLabel, props.OnNewSession, func() {
							icons.Render(icons.Plus, smallIconSz)
						})
					}
				},
			})
		}

		// Compact filter status strip showing active filter mode and hidden 72h count.
		ui.Row().Style(
			s.Width(s.Fill),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Padding(gapSm, gapMd),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(func() string {
				if state.ShowHistory.Get() {
					return "All sessions"
				}
				return "Recent (72h)"
			}).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactTextSize(t)),
				s.TextColor(kit.Color(p.TextSub)),
				s.SingleLine(true),
			)
			kit.TabularText(func() string {
				hidden := state.HiddenCount()
				if hidden == 0 || state.ShowHistory.Get() {
					return ""
				}
				return fmt.Sprintf("%d hidden", hidden)
			},
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactTextSize(t)),
				s.TextColor(kit.Color(p.TextHint)),
			)
		})

		// Error banner for unconfirmed identity / resume errors (never silently falls back).
		ui.Show(func() bool { return state.Error.Get() != "" }, func() {
			ui.Row().Role(ui.RoleAlert).Label("Resume error").Style(
				s.Width(s.Fill),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(gapSm),
				s.Padding(gapSm, gapMd),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
				s.BorderColor(kit.Color(p.StatusError)),
			).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.StatusError))).Children(func() {
					icons.Render(icons.Warning, smallIconSz)
				})
				ui.Text(state.Error.Get).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(compactTextSize(t)),
					s.TextColor(kit.Color(p.StatusError)),
					s.Grow(1),
					s.MinWidth(0),
				)
			})
		})

		rowsFn := func() []Row {
			return state.VisibleRows()
		}
		keyOf := func(row Row) string { return row.Key }

		ui.Show(func() bool { return len(rowsFn()) == 0 }, func() {
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(gapMd*2, gapMd),
			).Children(func() {
				ui.Text(emptyText).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(compactTextSize(t)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		})

		list := ui.List(rowsFn, keyOf, func(row Row, lr ui.ListRow) {
			if row.Kind == RowProject {
				renderProjectRow(t, state, row, props, smallIconSz, iconSz)
			} else {
				renderSessionRow(t, state, row, props, smallIconSz, iconSz, triggerResume)
			}
		}).
			RowLabel(func(row Row) string { return row.Title }).
			RowStyle(s.Of(
				s.Width(s.Fill),
				s.Padding(0, gapSm),
				s.Radius(float32(r.ControlRadius)),
			))

		list.Label("Projects list").Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Padding(gapSm, 0),
		)
	})
}

func renderProjectRow(
	t kit.Tokens,
	state *State,
	row Row,
	props Props,
	smallIconSz, iconSz float32,
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	rowHeight := float32(r.PanelHeaderHeight)

	tone := kit.BadgeMuted
	if !row.Host.IsLocal() {
		tone = kit.BadgeAccent
	}
	pinLabel := "Pin project " + row.Title
	if row.Pinned {
		pinLabel = "Unpin project " + row.Title
	}

	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(rowHeight),
		s.Align(s.Center),
		s.Gap(gapSm),
		s.Padding(0, gapSm),
		s.Radius(float32(r.ControlRadius)),
		s.Hover(s.Background(kit.Color(p.Surface2))),
	).Children(func() {
		// Expand/collapse + title click target.
		ui.Row().
			Focusable().
			Role(ui.RoleButton).
			Label("Project "+row.Title).
			Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Gap(gapSm),
				s.Cursor(s.CursorPointer),
				s.Overflow(s.ClipX),
			).
			OnClick(func() {
				state.ToggleCollapsed(row.ProjectID)
			}).
			Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() {
					if row.Collapsed {
						icons.Render(icons.ChevronRight, smallIconSz)
					} else {
						icons.Render(icons.ChevronDown, smallIconSz)
					}
				})
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() {
					if row.Collapsed {
						icons.Render(icons.Folder, iconSz)
					} else {
						icons.Render(icons.FolderOpen, iconSz)
					}
				})
				ui.Text(row.Title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   HostBadgeText(row.Host),
					Tone:   tone,
					Label:  "Host " + HostBadgeText(row.Host),
				})
				kit.TabularText(
					strconv.Itoa(row.SessionCount),
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(compactTextSize(t)),
					s.TextColor(kit.Color(p.TextHint)),
				)
			})

		renderPinButton(t, pinLabel, row.Pinned, smallIconSz, func() {
			pinned, ok := state.ToggleProjectPin(row.ProjectID)
			if ok && props.OnToggleProjectPin != nil {
				props.OnToggleProjectPin(row.ProjectID, pinned)
			}
		})
	})
}

func renderSessionRow(
	t kit.Tokens,
	state *State,
	row Row,
	props Props,
	smallIconSz, iconSz float32,
	onResume func(projectID, sessionID string),
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)
	rowHeight := float32(r.PanelHeaderHeight + r.IconGlyphSize)
	indent := float32(r.IconGlyphSize)

	pinLabel := "Pin session " + row.Title
	if row.Pinned {
		pinLabel = "Unpin session " + row.Title
	}
	resumeLabel := "Resume session " + row.Title

	ui.Row().Style(s.Dynamic(func() s.Attr {
		bg := s.Transparent
		if state.SelectedSession != nil && state.SelectedSession.Get() == row.SessionID {
			bg = kit.Color(p.Surface2)
		}
		return s.Of(
			s.Width(s.Fill),
			s.Height(rowHeight),
			s.Align(s.Center),
			s.Gap(gapSm),
			s.Padding(gapSm/2, gapSm, gapSm/2, indent),
			s.Radius(float32(r.ControlRadius)),
			s.Background(bg),
			s.Hover(s.Background(kit.Color(p.Surface2))),
		)
	})).Children(func() {
		// Primary session click area -> exact resume action.
		ui.Row().
			Focusable().
			Role(ui.RoleButton).
			Label(resumeLabel).
			Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Gap(gapMd),
				s.Cursor(s.CursorPointer),
				s.Overflow(s.ClipX),
			).
			OnClick(func() {
				onResume(row.ProjectID, row.SessionID)
			}).
			Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(providerIconColor(p, row)))).Children(func() {
					RenderProviderIcon(row.Provider, iconSz)
				})
				ui.Column().Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Gap(gapSm/2),
				).Children(func() {
					ui.Text(row.Title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(gapMd),
					).Children(func() {
						subColor := p.TextSub
						if row.NeedsSessionID {
							subColor = p.StatusWarning
						}
						ui.Text(row.Subtitle).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(compactTextSize(t)),
							s.TextColor(kit.Color(subColor)),
							s.SingleLine(true),
							s.Grow(1),
							s.MinWidth(0),
						)
						if row.RelativeAge != "" {
							ageColor := p.TextHint
							if row.Running {
								ageColor = p.StatusGreen
							}
							kit.TabularText(
								row.RelativeAge,
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(compactTextSize(t)),
								s.TextColor(kit.Color(ageColor)),
							)
						}
					})
				})
			})

		renderPinButton(t, pinLabel, row.Pinned, smallIconSz, func() {
			pinned, ok := state.ToggleSessionPin(row.ProjectID, row.SessionID)
			if ok && props.OnToggleSessionPin != nil {
				props.OnToggleSessionPin(row.ProjectID, row.SessionID, pinned)
			}
		})
	})
}

func renderPinButton(t kit.Tokens, label string, pinned bool, iconSz float32, onClick func()) {
	r := t.Ruler
	p := t.Palette
	bg := s.Transparent
	fg := p.TextHint
	border := s.Transparent
	if pinned {
		bg = kit.Color(p.AccentOverlay)
		fg = p.TextMain
		border = kit.Color(p.Raw.Accent)
	}
	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Checked(pinned).
		Style(
			s.Width(float32(r.IconButtonSize)),
			s.Height(float32(r.IconButtonSize)),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(bg),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(border),
			s.TextColor(kit.Color(fg)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
			s.NoShrink(true),
		).
		OnClick(onClick).
		Children(func() {
			renderLocalIcon("pin", iconSz)
		})
}

func renderHeaderToggleButton(
	t kit.Tokens,
	label string,
	active *ui.Signal[bool],
	onClick func(),
	renderIcon func(),
) {
	r := t.Ruler
	p := t.Palette
	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Checked(active.Get).
		Style(s.Dynamic(func() s.Attr {
			bg := s.Transparent
			border := kit.Color(p.Outline)
			fg := p.TextSub
			if active.Get() {
				bg = kit.Color(p.AccentOverlay)
				border = kit.Color(p.Raw.Accent)
				fg = p.TextMain
			}
			return s.Of(
				s.Width(float32(r.IconButtonSize)),
				s.Height(float32(r.IconButtonSize)),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(float32(r.ControlRadius)),
				s.Background(bg),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(border),
				s.TextColor(kit.Color(fg)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2))),
				s.NoShrink(true),
			)
		})).
		OnClick(onClick).
		Children(renderIcon)
}

func renderHeaderActionButton(t kit.Tokens, label string, onClick func(), renderIcon func()) {
	r := t.Ruler
	p := t.Palette
	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.Width(float32(r.IconButtonSize)),
			s.Height(float32(r.IconButtonSize)),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(s.Transparent),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.TextColor(kit.Color(p.TextSub)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			s.NoShrink(true),
		).
		OnClick(onClick).
		Children(renderIcon)
}

func providerIconColor(p theme.DerivedPalette, row Row) theme.RGBA {
	if row.Running {
		return p.StatusGreen
	}
	if row.NeedsSessionID {
		return p.StatusWarning
	}
	return p.TextSub
}

func compactTextSize(t kit.Tokens) float32 {
	sz := kit.NormalizeUIFont(t.UIFont).Size - 1
	if sz < kit.UIFontMinSize {
		return kit.UIFontMinSize
	}
	return sz
}
