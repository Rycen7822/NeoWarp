package settings

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type keybindingDescriptor struct {
	action string
	en     string
	zh     string
}

var keybindingOrder = []keybindingDescriptor{
	{action: config.ActionNewTab, en: "New tab", zh: "新建标签页"},
	{action: config.ActionCloseTab, en: "Close tab", zh: "关闭标签页"},
	{action: config.ActionUndoCloseTab, en: "Reopen closed tab", zh: "重新打开已关闭标签页"},
	{action: config.ActionNextTab, en: "Next tab", zh: "下一个标签页"},
	{action: config.ActionPrevTab, en: "Previous tab", zh: "上一个标签页"},
	{action: config.ActionSplitV, en: "Split right", zh: "向右分屏"},
	{action: config.ActionSplitH, en: "Split down", zh: "向下分屏"},
	{action: config.ActionClosePane, en: "Close pane", zh: "关闭窗格"},
	{action: config.ActionFindBar, en: "Find in terminal", zh: "在终端中查找"},
	{action: config.ActionCommandPalette, en: "Command palette", zh: "命令面板"},
	{action: config.ActionRichInput, en: "Toggle rich input", zh: "切换富文本输入"},
	{action: config.ActionSettings, en: "Open settings", zh: "打开设置"},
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
	var keys []string
	var cur strings.Builder
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch == '+' && cur.Len() > 0 {
			keys = append(keys, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		keys = append(keys, cur.String())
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

	renderPageEyebrow(tokens, v.st("Keybindings", "快捷键"))
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Margin(2, 0, 12, 0),
	).Children(func() {
		renderTitleText(tokens, v.st("Configure keyboard shortcuts", "配置快捷键"))
		renderChoice(tokens, v.st("Reset all", "全部重置"), false, func() {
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
		v.st(`Search by name or by keys (ex. "ctrl d")`, `按命令名或按键搜索（例如 "ctrl d"）`),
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
			v.st("%d shortcut conflict(s) detected.", "检测到 %d 处快捷键冲突。"),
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
					!strings.Contains(strings.ToLower(desc.en), q) &&
					!strings.Contains(strings.ToLower(desc.zh), q) &&
					!strings.Contains(strings.ToLower(desc.action), q) &&
					!strings.Contains(strings.ToLower(chord), q) {
					continue
				}
				filtered = append(filtered, desc)
			}

			if len(filtered) == 0 {
				kit.EmptyState(kit.EmptyStateProps{
					Tokens:      tokens,
					Icon:        icons.Search,
					Title:       v.st("No matching shortcuts", "无匹配快捷键"),
					Description: v.st("Try searching by command name or key combination.", "尝试按命令名称或按键组合搜索。"),
					ActionText:  v.st("Clear search", "清除搜索"),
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
					kit.MicroLabel(tokens, v.st("Command", "命令"))
					kit.MicroLabel(tokens, v.st("Shortcut", "快捷键"))
				})

				for i, desc := range filtered {
					chord := shortcutFromKeymap(km, desc.action)
					display := v.st(desc.en, desc.zh)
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
									ui.Text(v.st(
										"This shortcut conflicts with another keybind",
										"该快捷键与其他快捷键冲突",
									)).Style(
										kit.ApplyUIFont(tokens.UIFont),
										s.FontSize(max(kit.CompactFontSize(tokens.UIFont)-1, kit.MicroFontMinSize)),
										s.TextColor(kit.Color(warnOnSurface1)),
									)
								}
							})

							ui.Row().Style(s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
								renderKeycapChord(tokens, curChord, v.st("Unbound", "未绑定"), hasConflict)
								if !isEditing {
									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.st("Edit", "编辑"),
										Label:   v.st("Edit", "编辑") + " " + display,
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
									in.Placeholder(v.st("e.g. Ctrl+Shift+T", "例如 Ctrl+Shift+T")).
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
										Text:    v.st("Save", "保存"),
										Label:   v.st("Save", "保存"),
										Variant: kit.ButtonPrimary,
										OnClick: func() {
											applyEdit(v.state.KBEditInput.Peek())
										},
									}).Style(s.Height(controlHeight))
									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.st("Clear", "解绑"),
										Label:   v.st("Clear", "解绑"),
										Variant: kit.ButtonSecondary,
										OnClick: func() {
											applyEdit("")
										},
									}).Style(s.Height(controlHeight))
									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.st("Default", "默认"),
										Label:   v.st("Default", "默认"),
										Variant: kit.ButtonSecondary,
										OnClick: func() {
											v.host.ResetKeybinding(act)
											finishEdit()
										},
									}).Style(s.Height(controlHeight))
									kit.Button(kit.ButtonProps{
										Tokens:  tokens,
										Text:    v.st("Cancel", "取消"),
										Label:   v.st("Cancel", "取消"),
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
