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
	editorTheme.Background = kit.Color(p.Surface1)
	uiFont := kit.NormalizeUIFont(t.UIFont)
	termFont := kit.NormalizeTerminalFont(t.TerminalFont)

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
		Family: termFont.Family,
		Size:   max(termFont.Size-1, uiFont.Size),
		Weight: termFont.Weight,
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

	gapMd := float32(r.PanelRadius)
	smallIconSz := float32(r.IconGlyphSize) - 2
	editorHeight := float32(84)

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
				// Rust 0.2.0 seamless inline multiline Rich Input draft above toolbelt bar.
				ui.Show(state.RichInputOpen, func() {
					ui.Box().
						Role(ui.RoleRegion).
						Label("Rich Input drawer").
						Style(
							s.Width(s.Fill),
							s.Height(editorHeight),
							s.NoShrink(true),
							s.Padding(10, 10, 4, 10),
							s.Background(kit.Color(p.Surface1)),
							s.Overflow(s.Clip),
						).
						Children(func() {
							edView := editor.View(state.Editor).Style(
								s.Width(s.Fill),
								s.Height(s.Fill),
							)
							edView.Focus()
						})
				})

				// Rust 0.2.0 compact 34px toolbelt strip: provider icon + muted bordered chips + git chip.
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
						s.Padding(0, 16),
						s.Background(kit.Color(p.Surface1)),
					).
					Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
							ui.Dynamic(func() {
								agentName := state.Agent.Get().DisplayName()
								ui.Untrack(func() struct{} {
									ui.Box().Label(agentName).Tooltip(agentName).Style(
										s.TextColor(kit.Color(p.TextSub)),
										s.NoShrink(true),
									).Children(func() {
										icons.Render(icons.Agent, float32(r.IconGlyphSize))
									})
									return struct{}{}
								})
							})

							ui.Dynamic(func() {
								open := state.RichInputOpen.Get()
								ui.Untrack(func() struct{} {
									btnLabel := richLabel
									if open {
										btnLabel = closeLabel
									}
									renderRichInputChip(t, btnLabel, smallIconSz, func() {
										state.ToggleRichInput()
										if open && props.OnFocusTerminal != nil {
											props.OnFocusTerminal()
										}
									})
									if open {
										renderActionButton(t, clearLabel, false, func() {
											state.ClearDraft()
										}, nil)
										renderActionButton(t, sendLabel, false, func() {
											state.SendDraft(props.OnSend)
										}, nil)
									}
									return struct{}{}
								})
							})
						})

						ui.Show(state.HasGitStatus, func() {
							renderGitStatusBar(t, state, smallIconSz, props.OnOpenGitReview)
						})
					})
			})
	})
}

func renderRichInputChip(
	t kit.Tokens,
	label string,
	iconSz float32,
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
		Style(
			s.Height(26),
			s.Align(s.Center),
			s.Gap(gapSm+2),
			s.Padding(0, gapMd+2),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.TextColor(kit.Color(p.TextSub)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
			s.NoShrink(true),
		).
		OnClick(onClick).
		Children(func() {
			icons.Render(icons.FileCode, iconSz)
			ui.Text(label).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
			)
			ui.Text("Ctrl G").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.TextColor(kit.Color(p.TextHint)),
				s.NoWrap(true),
			)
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
			s.Height(26),
			s.Padding(0, 8),
			s.Align(s.Center),
			s.Gap(gapSm+2),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			s.NoShrink(true),
		)
	if onOpenReview != nil {
		row.Focusable().Role(ui.RoleButton).Style(s.Cursor(s.CursorPointer)).OnClick(onOpenReview)
	}
	row.Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Git, iconSz)
		})
		ui.Dynamic(func() {
			sum := SummarizeGitStatus(state.GitStatus.Get())
			ui.Untrack(func() struct{} {
				if sum.Branch != "" {
					ui.Text(sum.Branch).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.StatusGreen)),
						s.SingleLine(true),
					)
				}
				if ab := sum.FormatAheadBehind(); ab != "" {
					kit.TabularText(
						ab,
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(compactFont(t)),
						s.TextColor(kit.Color(p.TextHint)),
					)
				}
				ui.Text("\u2022").Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextHint)),
					s.NoWrap(true),
				)
				statusColor := p.StatusGreen
				if !sum.Clean {
					statusColor = p.TextSub
				}
				kit.TabularText(
					sum.DirtyBadgeText(),
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(statusColor)),
				)
				return struct{}{}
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
	hoverBg := p.Surface2
	fg := p.TextSub
	border := p.Outline
	if primary {
		bg = p.Surface2
		hoverBg = p.Surface3
		fg = p.TextMain
	}

	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.Height(26),
			s.Align(s.Center),
			s.Gap(gapSm),
			s.Padding(0, gapMd+2),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(bg)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(border)),
			s.TextColor(kit.Color(fg)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(hoverBg)), s.TextColor(kit.Color(p.TextMain))),
			s.NoShrink(true),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(
				kit.ApplyUIFont(t.UIFont),
				s.NoWrap(true),
			)
			if trailing != nil {
				trailing()
			}
		})
}

func compactFont(t kit.Tokens) float32 {
	sz := kit.NormalizeUIFont(t.UIFont).Size - 1
	if sz < kit.UIFontMinSize {
		return kit.UIFontMinSize
	}
	return sz
}
