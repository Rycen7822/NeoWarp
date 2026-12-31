package settings

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type keybindingDescriptor struct {
	action   string
	labelKey i18n.Key
}

var keybindingOrder = []keybindingDescriptor{
	{action: config.ActionNewTab, labelKey: i18n.KeySettingsKbNewTab},
	{action: config.ActionCloseTab, labelKey: i18n.KeySettingsKbCloseTab},
	{action: config.ActionUndoCloseTab, labelKey: i18n.KeySettingsKbReopenClosedTab},
	{action: config.ActionNextTab, labelKey: i18n.KeySettingsKbNextTab},
	{action: config.ActionPrevTab, labelKey: i18n.KeySettingsKbPrevTab},
	{action: config.ActionSplitV, labelKey: i18n.KeySettingsKbSplitRight},
	{action: config.ActionSplitH, labelKey: i18n.KeySettingsKbSplitDown},
	{action: config.ActionClosePane, labelKey: i18n.KeySettingsKbClosePane},
	{action: config.ActionFindBar, labelKey: i18n.KeySettingsKbFindInTerminal},
	{action: config.ActionCommandPalette, labelKey: i18n.KeySettingsKbCommandPalette},
	{action: config.ActionRichInput, labelKey: i18n.KeySettingsKbToggleRichInput},
	{action: config.ActionSettings, labelKey: i18n.KeySettingsKbOpenSettings},
	{action: config.ActionReasoningEffortDown, labelKey: i18n.KeySettingsKbReasoningEffortDown},
	{action: config.ActionReasoningEffortUp, labelKey: i18n.KeySettingsKbReasoningEffortUp},
}

func shortcutFromKeymap(km *config.Keymap, action string) string {
	if km == nil {
		return ""
	}
	if kb, ok := km.BindingFor(action); ok {
		return kb.Chord
	}
	return ""
}

func splitShortcutChord(chord string) []string {
	trimmed := strings.TrimSpace(chord)
	if trimmed == "" {
		return nil
	}
	parts := 1
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == '+' {
			parts++
		}
	}
	keys := make([]string, 0, parts)
	start := 0
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == '+' && i > start {
			keys = append(keys, trimmed[start:i])
			start = i + 1
		}
	}
	if start < len(trimmed) {
		keys = append(keys, trimmed[start:])
	}
	return keys
}

func renderKeycapChord(tokens kit.Tokens, chord, unboundLabel string, hasConflict bool) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	keys := splitShortcutChord(chord)
	if len(keys) == 0 {
		ui.Text(unboundLabel).Style(
			kit.MonoMicroAttrs(tokens, unboundLabel),
			s.TextColor(kit.Color(p.TextSub)),
			s.Padding(0, 4),
			s.NoWrap(true),
		)
		return
	}

	rawBg := p.Surface2
	if p.Raw.IsLight {
		rawBg = p.UIElevatedSurface()
	}
	chipBg := kit.Color(rawBg)
	chipBorder := kit.Color(p.Outline)
	chipFg := kit.Color(p.TextMain)
	if hasConflict {
		warnCol := theme.ForegroundColorWithMinimumContrast(p.StatusWarning, rawBg, theme.MinContrastText)
		chipBorder = kit.Color(warnCol)
		chipFg = kit.Color(warnCol)
	}

	ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
		for _, k := range keys {
			ui.Row().Style(
				s.MinWidth(26),
				s.Height(26),
				s.Padding(0, 8),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(kit.RadiusXS),
				s.Background(chipBg),
				s.BorderWidth(sep),
				s.BorderColor(chipBorder),
				s.NoShrink(true),
			).Children(func() {
				ui.Text(k).Style(
					kit.MonoMicroAttrs(tokens, k),
					s.TextColor(chipFg),
					s.NoWrap(true),
				)
			})
		}
	})
}

func (v viewRenderer) renderKeybindingsSection(tokens kit.Tokens) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)

	km := v.host.Snapshot().Keymap

	renderPageEyebrow(tokens, v.T(i18n.KeySettingsSectionKeybindings))
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Margin(2, 0, 12, 0),
	).Children(func() {
		renderTitleText(tokens, v.T(i18n.KeySettingsConfigureKeyboardShortcuts))
		renderChoice(tokens, v.T(i18n.KeySettingsResetAll), false, func() {
			v.state.KBEditAction.Set("")
			v.state.KBEditErr.Set("")
			v.host.ResetAllKeybindings()
		})
	})

	searchBg := kit.Color(p.Surface1)
	if p.Raw.IsLight {
		searchBg = kit.ElevatedSurface(p)
	}
	renderSearchField(
		tokens,
		v.state.KBSearch,
		v.T(i18n.KeySettingsSearchByNameOrBy),
		"Search keyboard shortcuts",
		"Clear shortcut search",
		controlHeight,
		searchBg,
		kit.Color(p.Outline),
		s.Margin(0, 0, 14, 0),
	)

	var conflicts []config.KeybindingConflict
	if km != nil {
		conflicts = km.Conflicts()
	}
	conflictActions := make(map[string]bool)
	for _, c := range conflicts {
		for _, act := range c.Actions {
			conflictActions[act] = true
		}
	}
	warnOnSurface1 := theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface1, theme.MinContrastText)
	if len(conflicts) > 0 {
		msg := fmt.Sprintf(
			v.T(i18n.KeySettingsDShortcutConflictSDetected),
			len(conflicts),
		)
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(9, 12),
			s.Margin(0, 0, 12, 0),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(warnOnSurface1).Alpha(0.6)),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(warnOnSurface1)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Warning, kit.IconSizeControl)
			})
			ui.Text(msg).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.TextColor(kit.Color(warnOnSurface1)),
			)
		})
	}

	ui.Dynamic(func() {
		q := strings.ToLower(strings.TrimSpace(v.state.KBSearch.Get()))
		editing := v.state.KBEditAction.Get()
		editErr := v.state.KBEditErr.Get()
		ui.Untrack(func() struct{} {
			var filtered []keybindingDescriptor
			for _, desc := range keybindingOrder {
				chord := shortcutFromKeymap(km, desc.action)
				if q != "" &&
					!matchesLocalizedKey(desc.labelKey, q) &&
					!containsFoldLower(desc.action, q) &&
					!containsFoldLower(chord, q) {
					continue
				}
				filtered = append(filtered, desc)
			}

			if len(filtered) == 0 {
				kit.EmptyState(kit.EmptyStateProps{
					Tokens:      tokens,
					Icon:        icons.Search,
					Title:       v.T(i18n.KeySettingsNoMatchingShortcuts),
					Description: v.T(i18n.KeySettingsTrySearchingByCommandName),
					ActionText:  v.T(i18n.KeySettingsClearSearch),
					ActionLabel: "Clear shortcut search",
					OnAction:    func() { v.state.KBSearch.Set("") },
					Centered:    true,
				})
				return struct{}{}
			}

			rowHoverBg := kit.Color(p.Surface1)
			editInputBg := kit.Color(p.Raw.Background)
			if p.Raw.IsLight {
				editInputBg = kit.ElevatedSurface(p)
			}
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(6, 8, 8, 8),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.BorderWidth(0, 0, sep, 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					kit.MicroLabel(tokens, v.T(i18n.KeySettingsCommand))
					kit.MicroLabel(tokens, v.T(i18n.KeySettingsKeybindingsChord))
				})

				for i, desc := range filtered {
					chord := shortcutFromKeymap(km, desc.action)
					display := v.T(desc.labelKey)
					act := desc.action
					curChord := chord
					hasConflict := conflictActions[act]
					isEditing := editing == act
					isLast := i == len(filtered)-1

					itemAttrs := []s.Attr{s.Width(s.Fill)}
					if !isLast {
						itemAttrs = append(
							itemAttrs,
							s.BorderWidth(0, 0, sep, 0),
							s.BorderColor(kit.Color(p.Outline).Alpha(0.65)),
						)
					}

					ui.Column().Style(itemAttrs...).Children(func() {
						ui.Row().Style(
							s.Width(s.Fill),
							s.MinHeight(44),
							s.Padding(6, 8),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(14),
							s.Hover(s.Background(rowHoverBg)),
						).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
								ui.Text(display).Style(
									kit.ApplyUIFont(tokens.UIFont),
									s.FontWeight(s.Medium),
									s.TextColor(kit.Color(p.TextMain)),
								)
								if hasConflict {
									ui.Text(v.T(i18n.KeySettingsThisShortcutConflictsWithAnother)).Style(
										kit.ApplyUIFont(tokens.UIFont),
										s.FontSize(max(kit.CompactFontSize(tokens.UIFont)-1, kit.MicroFontMinSize)),
										s.TextColor(kit.Color(warnOnSurface1)),
									)
								}
							})

							ui.Row().Style(s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
								renderKeycapChord(tokens, curChord, v.T(i18n.KeySettingsUnbound), hasConflict)
								if !isEditing {
									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.T(i18n.KeyCommonEdit),
										Label:   v.T(i18n.KeyCommonEdit) + " " + display,
										Variant: kit.ButtonGhost,
										OnClick: func() {
											v.state.KBEditErr.Set("")
											v.state.KBEditInput.Set(curChord)
											v.state.KBEditAction.Set(act)
										},
									}).Style(s.MinWidth(56), s.Height(controlHeight))
								}
							})
						})

						if isEditing {
							finishEdit := func() {
								v.state.KBEditErr.Set("")
								v.state.KBEditAction.Set("")
							}
							applyEdit := func(chord string) {
								if err := v.host.UpdateKeybinding(act, chord); err != nil {
									v.state.KBEditErr.Set(err.Error())
									return
								}
								finishEdit()
							}
							ui.Column().Style(
								s.Width(s.Fill),
								s.Padding(8, 10),
								s.Margin(0, 0, 8, 0),
								s.Gap(6),
								s.Radius(kit.RadiusSM),
								s.Background(kit.Color(p.Surface1)),
								s.BorderWidth(sep),
								s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
							).Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
									in := ui.TextInput(v.state.KBEditInput)
									in.Placeholder(v.T(i18n.KeySettingsEGCtrlShiftT)).
										Label("Edit shortcut "+act).
										Style(
											s.Grow(1),
											s.MinWidth(180),
											s.Height(controlHeight),
											s.Padding(0, 10),
											s.Radius(kit.RadiusMD),
											kit.ApplyUIFont(tokens.UIFont),
											s.FontSize(kit.CompactFontSize(tokens.UIFont)),
											s.Background(editInputBg),
											s.BorderWidth(sep),
											s.BorderColor(kit.Color(p.Outline)),
											s.Focused(s.BorderColor(kit.AccentFill(p))),
											s.TextColor(kit.Color(p.TextMain)),
										)
									in.OnTextKey(func(k ui.TextKey) bool {
										if k.Key == ui.KeyEnter {
											applyEdit(v.state.KBEditInput.Peek())
											return true
										}
										if k.Key == ui.KeyEscape {
											finishEdit()
											return true
										}
										return false
									})
									in.FocusRing(false)
									in.Focus()

									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.T(i18n.KeyCommonSave),
										Label:   v.T(i18n.KeyCommonSave),
										Variant: kit.ButtonPrimary,
										OnClick: func() {
											applyEdit(v.state.KBEditInput.Peek())
										},
									}).Style(s.Height(controlHeight))
									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.T(i18n.KeySettingsClear),
										Label:   v.T(i18n.KeySettingsClear),
										Variant: kit.ButtonSecondary,
										OnClick: func() {
											applyEdit("")
										},
									}).Style(s.Height(controlHeight))
									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.T(i18n.KeyCommonDefault),
										Label:   v.T(i18n.KeyCommonDefault),
										Variant: kit.ButtonSecondary,
										OnClick: func() {
											v.host.ResetKeybinding(act)
											finishEdit()
										},
									}).Style(s.Height(controlHeight))
									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.T(i18n.KeyCommonCancel),
										Label:   v.T(i18n.KeyCommonCancel),
										Variant: kit.ButtonGhost,
										OnClick: finishEdit,
									}).Style(s.Height(controlHeight))
								})
								if editErr != "" {
									renderErrorTextOn(tokens, editErr, p.Surface1)
								}
							})
						}
					})
				}
			})
			return struct{}{}
		})
	})
}
