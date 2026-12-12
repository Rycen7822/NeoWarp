package toolbelt

import (
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// Props configures the bottom on-demand CLI Agent Toolbelt & Rich Input panel.
type Props struct {
	Tokens kit.Tokens
	State  *State

	// BindShortcut binds Ctrl+G in the current view scope to toggle Rich Input
	// whenever an external CLI Agent is active.
	BindShortcut bool

	// Optional localized labels.
	Label          string
	RichInputLabel string
	Placeholder    string
	SendLabel      string
	ClearLabel     string
	CloseLabel     string

	// Callbacks.
	OnSend          func(text string)
	OnOpenGitReview func()
	OnFocusTerminal func()
}

// Toolbelt renders the bottom on-demand CLI Agent Toolbelt & Rich Input (Ctrl+G)
// panel. When no external CLI Agent is active, nothing is mounted and zero height
// is occupied so the terminal reclaims the entire workspace area.
func Toolbelt(props Props) {
	t := kit.ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	state := props.State
	if state == nil {
		state = NewState()
	}

	barLabel := props.Label
	if barLabel == "" {
		barLabel = "CLI toolbelt"
	}
	richLabel := props.RichInputLabel
	if richLabel == "" {
		richLabel = "Rich Input"
	}
	placeholder := props.Placeholder
	if placeholder == "" {
		placeholder = "Compose multiline prompt... (Ctrl+Enter to send)"
	}
	sendLabel := props.SendLabel
	if sendLabel == "" {
		sendLabel = "Send"
	}
	clearLabel := props.ClearLabel
	if clearLabel == "" {
		clearLabel = "Clear"
	}
	closeLabel := props.CloseLabel
	if closeLabel == "" {
		closeLabel = "Hide Rich Input"
	}

	uiTheme := theme.ToUIThemeWithRuler(p, r)
	editorTheme := theme.ToEditorTheme(p, uiTheme)
	uiFont := kit.NormalizeUIFont(t.UIFont)

	if state.Editor == nil {
		state.Editor = &editor.State{
			Buffer:          editor.NewBuffer(""),
			SoftWrap:        true,
			LineNumbers:     editor.LineNumbersOff,
			NoFolding:       true,
			NoIndentGuides:  true,
			NoScrollPastEnd: true,
			NoActiveLine:    true,
			Label:           "Rich input draft",
		}
	}
	if state.Editor.Buffer == nil {
		state.Editor.Buffer = editor.NewBuffer("")
	}
	state.Editor.Theme = editorTheme
	state.Editor.Placeholder = placeholder
	state.Editor.Font = editor.Font{
		Family: uiFont.Family,
		Size:   uiFont.Size,
		Weight: uiFont.Weight,
	}
	state.Editor.OnInput = func(ev editor.InputEvent) bool {
		if ev.Kind != editor.InputKeyDown {
			return false
		}
		if IsSendShortcut(ev.Mods, ev.Key) {
			state.SendDraft(props.OnSend)
			return true
		}
		if IsRichInputShortcut(ev.Mods, ev.Key) {
			state.ToggleRichInput()
			return true
		}
		if ev.Key == ui.KeyEscape && ev.Mods == 0 {
			state.CloseRichInput()
			if props.OnFocusTerminal != nil {
				props.OnFocusTerminal()
			}
			return true
		}
		return false
	}

	if props.BindShortcut {
		ui.Shortcut(ui.Ctrl, ui.KeyG, func() {
			if state.IsAgentActive() {
				state.ToggleRichInput()
			}
		})
	}

	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)
	smallIconSz := max(float32(r.IconGlyphSize)-float32(r.ControlRadius), float32(r.PanelRadius)+float32(r.ControlRadius))
	editorHeight := float32(r.PanelHeaderHeight) * 3

	ui.Show(func() bool { return state.Agent.Get().Active }, func() {
		ui.Column().
			Role(ui.RoleRegion).
			Label(barLabel).
			Style(
				s.Width(s.Fill),
				s.NoShrink(true),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).
			Children(func() {
				// On-demand multiline native ui/editor drawer (mounted only when open).
				ui.Show(state.RichInputOpen, func() {
					ui.Column().
						Role(ui.RoleRegion).
						Label("Rich Input drawer").
						Style(
							s.Width(s.Fill),
							s.NoShrink(true),
							s.Gap(gapSm),
							s.Padding(gapMd),
							s.Background(kit.Color(p.Surface2)),
							s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
							s.BorderColor(kit.Color(p.Outline)),
						).
						Children(func() {
							// Drawer header row.
							ui.Row().Style(
								s.Width(s.Fill),
								s.Align(s.Center),
								s.Justify(s.SpaceBetween),
								s.Gap(gapMd),
							).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(gapSm)).Children(func() {
									ui.Text(richLabel).Style(
										kit.ApplyUIFont(t.UIFont),
										s.FontWeight(s.Semibold),
										s.TextColor(kit.Color(p.TextMain)),
										s.SingleLine(true),
									)
									ui.Text(func() string {
										return "for " + state.Agent.Get().DisplayName()
									}).Style(
										kit.ApplyUIFont(t.UIFont),
										s.FontSize(compactFont(t)),
										s.TextColor(kit.Color(p.TextSub)),
										s.SingleLine(true),
									)
								})
								renderGhostButton(t, closeLabel, func() {
									state.CloseRichInput()
									if props.OnFocusTerminal != nil {
										props.OnFocusTerminal()
									}
								}, func() {
									icons.Render(icons.Close, smallIconSz)
								})
							})

							// Native multiline ui/editor draft surface.
							edBox := ui.Box().Style(
								s.Width(s.Fill),
								s.Height(editorHeight),
								s.Radius(float32(r.ControlRadius)),
								s.Background(kit.Color(p.Raw.Background)),
								s.BorderWidth(float32(r.PanelSeparatorWidth)),
								s.BorderColor(kit.Color(p.Outline)),
								s.Overflow(s.Clip),
							)
							edBox.Children(func() {
								edView := editor.View(state.Editor).Style(
									s.Width(s.Fill),
									s.Height(s.Fill),
									s.Padding(gapSm),
								)
								edView.Focus()
							})

							// Drawer footer: hint on left, Clear + Send on right.
							ui.Row().Style(
								s.Width(s.Fill),
								s.Align(s.Center),
								s.Justify(s.SpaceBetween),
								s.Gap(gapMd),
							).Children(func() {
								ui.Text("Enter: newline  ·  Ctrl+Enter: send").Style(
									kit.ApplyUIFont(t.UIFont),
									s.FontSize(compactFont(t)),
									s.TextColor(kit.Color(p.TextHint)),
									s.SingleLine(true),
								)
								ui.Row().Style(s.Align(s.Center), s.Gap(gapSm)).Children(func() {
									renderActionButton(t, clearLabel, false, func() {
										state.ClearDraft()
									}, nil)
									renderActionButton(t, sendLabel, true, func() {
										state.SendDraft(props.OnSend)
									}, func() {
										kit.ShortcutBadge(t, "Ctrl+Enter")
									})
								})
							})
						})
				})

				// Compact 34px bottom Toolbelt strip: Agent badge + Rich Input toggle + Git status bar.
				ui.Row().
					Role(ui.RoleToolbar).
					Label("Toolbelt status bar").
					Style(
						s.Width(s.Fill),
						s.Height(float32(r.PanelHeaderHeight)),
						s.NoShrink(true),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(gapMd),
						s.Padding(0, gapMd),
						s.Background(kit.Color(p.Surface1)),
					).
					Children(func() {
						// Left slot: detected CLI Agent badge + Rich Input (Ctrl+G) toggle.
						ui.Row().Style(s.Align(s.Center), s.Gap(gapMd), s.NoShrink(true)).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								TextFunc: func() string {
									return state.Agent.Get().DisplayName()
								},
								Tone:  kit.BadgeAccent,
								Label: "Active CLI agent",
								RenderIcon: func() {
									icons.Render(icons.Agent, smallIconSz)
								},
							})

							renderRichInputToggle(t, richLabel, state.RichInputOpen, func() {
								state.ToggleRichInput()
							})
						})

						// Right slot: compact Git branch / ahead-behind / dirty status bar.
						ui.Show(state.HasGitStatus, func() {
							renderGitStatusBar(t, state, smallIconSz, props.OnOpenGitReview)
						})
					})
			})
	})
}

func renderRichInputToggle(
	t kit.Tokens,
	label string,
	open *ui.Signal[bool],
	onClick func(),
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)

	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Checked(open.Get).
		Style(s.Dynamic(func() s.Attr {
			bg := kit.Color(p.Surface2)
			border := kit.Color(p.Outline)
			fg := p.TextMain
			if open.Get() {
				bg = kit.Color(p.AccentOverlay)
				border = kit.Color(p.Raw.Accent)
			}
			return s.Of(
				s.Height(float32(r.IconButtonSize)),
				s.Align(s.Center),
				s.Gap(gapSm),
				s.Padding(0, gapMd),
				s.Radius(float32(r.ControlRadius)),
				s.Background(bg),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(border),
				s.TextColor(kit.Color(fg)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface3))),
				s.NoShrink(true),
			)
		})).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.NoWrap(true),
			)
			kit.ShortcutBadge(t, "Ctrl+G")
		})
}

func renderGitStatusBar(
	t kit.Tokens,
	state *State,
	iconSz float32,
	onOpenReview func(),
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)

	row := ui.Row().
		Role(ui.RoleStatus).
		Label("Git status").
		Style(
			s.Align(s.Center),
			s.Gap(gapSm),
			s.NoShrink(true),
		)
	if onOpenReview != nil {
		row.Focusable().Role(ui.RoleButton).Style(s.Cursor(s.CursorPointer)).OnClick(onOpenReview)
	}
	row.Children(func() {
		ui.Row().Style(
			s.Align(s.Center),
			s.Gap(gapSm),
			s.TextColor(kit.Color(p.TextSub)),
		).Children(func() {
			icons.Render(icons.Git, iconSz)
			ui.Text(func() string {
				return SummarizeGitStatus(state.GitStatus.Get()).Branch
			}).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
				s.SingleLine(true),
			)
		})

		kit.TabularText(func() string {
			return SummarizeGitStatus(state.GitStatus.Get()).FormatAheadBehind()
		},
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(compactFont(t)),
			s.TextColor(kit.Color(p.TextSub)),
		)

		ui.Dynamic(func() {
			sum := SummarizeGitStatus(state.GitStatus.Get())
			tone := kit.BadgeSuccess
			if !sum.Clean {
				tone = kit.BadgeWarning
			}
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    sum.DirtyBadgeText(),
				Tone:    tone,
				Tabular: true,
				Label:   "Git dirty state",
			})
		})
	})
}

func renderActionButton(
	t kit.Tokens,
	label string,
	primary bool,
	onClick func(),
	trailing func(),
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)

	bg := p.Surface1
	hoverBg := p.Surface3
	fg := p.TextMain
	border := p.Outline
	if primary {
		bg = p.Raw.Accent
		hoverBg = p.AccentHover
		fg = p.AccentText
		border = p.Raw.Accent
	}

	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.Height(float32(r.IconButtonSize)),
			s.Align(s.Center),
			s.Gap(gapSm),
			s.Padding(0, gapMd),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(bg)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(border)),
			s.TextColor(kit.Color(fg)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(hoverBg))),
			s.NoShrink(true),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.FontWeight(s.Medium),
				s.NoWrap(true),
			)
			if trailing != nil {
				trailing()
			}
		})
}

func renderGhostButton(t kit.Tokens, label string, onClick func(), renderIcon func()) {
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
			s.TextColor(kit.Color(p.TextSub)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
			s.NoShrink(true),
		).
		OnClick(onClick).
		Children(renderIcon)
}

func compactFont(t kit.Tokens) float32 {
	sz := kit.NormalizeUIFont(t.UIFont).Size - 1
	if sz < kit.UIFontMinSize {
		return kit.UIFontMinSize
	}
	return sz
}
