package toolbelt

import (
	"cmp"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

type Props struct {
	Tokens kit.Tokens
	State  *State

	// BindShortcut binds Ctrl+G in the current view scope to toggle Rich Input
	// whenever an external CLI Agent is active.
	BindShortcut bool

	Label          string
	RichInputLabel string
	Placeholder    string
	SendLabel      string
	ClearLabel     string
	CloseLabel     string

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

	barLabel := cmp.Or(props.Label, "CLI toolbelt")
	richLabel := cmp.Or(props.RichInputLabel, t.L("Rich Input", "富文本输入"))
	placeholder := cmp.Or(props.Placeholder, t.L("Compose multiline prompt... (Ctrl+Enter to send)", "编写多行提示词... (Ctrl+Enter 发送)"))
	sendLabel := cmp.Or(props.SendLabel, t.L("Send", "发送"))
	clearLabel := cmp.Or(props.ClearLabel, t.L("Clear", "清空"))
	closeLabel := cmp.Or(props.CloseLabel, t.L("Hide Rich Input", "收起富文本输入"))

	uiTheme := theme.ToUIThemeWithRuler(p, r)
	editorTheme := theme.ToEditorTheme(p, uiTheme)
	editorTheme.Background = kit.Color(p.Raw.Background)
	uiFont := kit.NormalizeUIFont(t.UIFont)
	termFont := kit.NormalizeTerminalFont(t.TerminalFont)

	if state.Editor == nil {
		state.Editor = newDraftEditorState()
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
	barIconSz := kit.IconSizeControl
	editorHeight := float32(96)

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
				ui.Show(state.RichInputOpen, func() {
					ui.Box().
						Role(ui.RoleRegion).
						Label("Rich Input drawer").
						Style(
							s.Width(s.Fill),
							s.Height(editorHeight),
							s.NoShrink(true),
							s.Padding(8, 12, 6, 12),
							s.Background(kit.Color(p.Surface1)),
							s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
							s.BorderColor(kit.Color(p.Outline)),
							s.Overflow(s.Clip),
						).
						Children(func() {
							ui.Box().Style(
								s.Width(s.Fill),
								s.Height(s.Fill),
								s.Padding(4, 8),
								s.Radius(kit.RadiusMD),
								s.Background(kit.Color(p.Raw.Background)),
								s.BorderWidth(float32(r.PanelSeparatorWidth)),
								s.BorderColor(kit.Color(p.Outline)),
								s.FocusWithin(s.BorderColor(kit.AccentFill(p))),
								s.Overflow(s.Clip),
							).Children(func() {
								edView := editor.View(state.Editor).Style(
									s.Width(s.Fill),
									s.Height(s.Fill),
								)
								edView.Focus()
							})
						})
				})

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
						s.Padding(0, 14),
						s.Background(kit.Color(p.Surface1)),
					).
					Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
							ui.Dynamic(func() {
								agentName := state.Agent.Get().DisplayName()
								ui.Untrack(func() struct{} {
									ui.Row().Label(agentName).Tooltip(agentName).Style(
										s.Align(s.Center),
										s.Gap(5),
										s.TextColor(kit.Color(p.TextSub)),
										s.NoShrink(true),
									).Children(func() {
										icons.Render(icons.Agent, barIconSz)
										ui.Text(agentName).Style(
											kit.MonoMicroAttrs(t, agentName),
											s.TextColor(kit.Color(p.TextSub)),
											s.NoWrap(true),
										)
									})
									return struct{}{}
								})
							})
							ui.Box().Style(
								s.Width(float32(r.PanelSeparatorWidth)),
								s.Height(18),
								s.Background(kit.Color(p.Outline)),
								s.NoShrink(true),
							)

							ui.Dynamic(func() {
								open := state.RichInputOpen.Get()
								ui.Untrack(func() struct{} {
									btnLabel := richLabel
									if open {
										btnLabel = closeLabel
									}
									renderRichInputChip(t, btnLabel, barIconSz, func() {
										state.ToggleRichInput()
										if open && props.OnFocusTerminal != nil {
											props.OnFocusTerminal()
										}
									})
									if open {
										kit.Button(kit.ButtonProps{
											Tokens:  t,
											Text:    clearLabel,
											Label:   clearLabel,
											Variant: kit.ButtonGhost,
											Compact: true,
											OnClick: func() {
												state.ClearDraft()
											},
										})
										kit.Button(kit.ButtonProps{
											Tokens:  t,
											Text:    sendLabel,
											Label:   sendLabel,
											Variant: kit.ButtonPrimary,
											Compact: true,
											OnClick: func() {
												state.SendDraft(props.OnSend)
											},
										})
									}
									return struct{}{}
								})
							})
						})

						ui.Show(state.HasGitStatus, func() {
							renderGitStatusBar(t, state, barIconSz, props.OnOpenGitReview)
						})
					})
			})
	})
}

func renderToolbeltButton(t kit.Tokens, label, tooltip string, gap float32, onClick func(), children func()) {
	p := t.Palette

	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.Height(kit.ControlHeightCompact),
			s.Align(s.Center),
			s.Gap(gap),
			s.Padding(0, 10),
			s.Radius(kit.RadiusSM),
			s.Background(kit.Color(p.TextMain).Alpha(0.06)),
			s.TextColor(kit.Color(p.TextSub)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.10)), s.TextColor(kit.Color(p.TextMain))),
			s.Pressed(s.Background(kit.Color(p.TextMain).Alpha(0.14))),
			s.NoShrink(true),
			kit.FocusRingShadow(t),
		).
		OnClick(onClick)
	if tooltip != "" {
		btn.Tooltip(tooltip)
	}
	btn.Children(children)
}

func renderRichInputChip(
	t kit.Tokens,
	label string,
	iconSz float32,
	onClick func(),
) {
	r := t.Ruler
	p := t.Palette
	renderToolbeltButton(t, label, t.L("Toggle multiline Rich Input (Ctrl+G)", "切换多行富文本输入 (Ctrl+G)"), 6, onClick, func() {
		icons.Render(icons.FileCode, iconSz)
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.TextMain)),
			s.NoWrap(true),
		)
		ui.Box().Style(
			s.Padding(1, 5),
			s.Radius(kit.RadiusXS),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.NoShrink(true),
		).Children(func() {
			ui.Text("Ctrl+G").Style(
				kit.MonoMicroAttrs(t, "Ctrl+G"),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
			)
		})
	})
}

func renderGitStatusBar(
	t kit.Tokens,
	state *State,
	iconSz float32,
	onOpenReview func(),
) {
	p := t.Palette
	greenFg := theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface1, theme.MinContrastText)

	row := ui.Row().
		Role(ui.RoleStatus).
		Label("Git status").
		Style(
			s.Height(kit.ControlHeightCompact),
			s.Padding(0, 10),
			s.Align(s.Center),
			s.Gap(6),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.06))),
			s.NoShrink(true),
		)
	if onOpenReview != nil {
		row.Focusable().
			Role(ui.RoleButton).
			Tooltip(t.L("Open Git Review", "打开 Git 审查")).
			Style(s.Cursor(s.CursorPointer), kit.FocusRingShadow(t)).
			OnClick(onOpenReview)
	}
	row.Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(greenFg)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Git, iconSz)
		})
		ui.Dynamic(func() {
			sum := SummarizeGitStatus(state.GitStatus.Get())
			ui.Untrack(func() struct{} {
				if sum.Branch != "" {
					branch := sum.Branch
					if branch == "detached" && t.IsZH() {
						branch = "游离 HEAD"
					}
					ui.Text(branch).Style(
						kit.MonoMicroAttrs(t, branch),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
				}
				if ab := sum.FormatAheadBehind(); ab != "" {
					kit.TabularText(
						ab,
						kit.MonoMicroAttrs(t, "0"),
						s.TextColor(kit.Color(p.TextSub)),
					)
				}
				ui.Text("\u00b7").Style(
					kit.MonoMicroAttrs(t, "\u00b7"),
					s.TextColor(kit.Color(p.TextHint)),
					s.NoWrap(true),
				)
				statusColor := greenFg
				if !sum.Clean {
					statusColor = p.TextSub
				}
				dirtyText := sum.DirtyBadgeText()
				if t.IsZH() {
					if sum.Clean {
						dirtyText = "干净"
					} else {
						dirtyText = t.Lf("%d dirty", "%d 处变更", sum.DirtyCount)
					}
				}
				kit.TabularText(
					dirtyText,
					kit.MonoMicroAttrs(t, dirtyText),
					s.TextColor(kit.Color(statusColor)),
				)
				return struct{}{}
			})
		})
	})
}
