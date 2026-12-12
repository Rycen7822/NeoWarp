package desktop

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type keybindingDescriptor struct {
	action string
	en     string
	zh     string
}

var settingsKeybindingOrder = []keybindingDescriptor{
	{action: config.ActionNewTab, en: "New tab", zh: "新建标签页"},
	{action: config.ActionCloseTab, en: "Close tab", zh: "关闭标签页"},
	{action: config.ActionUndoCloseTab, en: "Reopen closed tab", zh: "重新打开已关闭标签页"},
	{action: config.ActionNextTab, en: "Next tab", zh: "下一个标签页"},
	{action: config.ActionPrevTab, en: "Previous tab", zh: "上一个标签页"},
	{action: config.ActionSplitV, en: "Split right", zh: "向右分屏"},
	{action: config.ActionSplitH, en: "Split down", zh: "向下分屏"},
	{action: config.ActionClosePane, en: "Close pane", zh: "关闭窗格"},
	{action: config.ActionFindBar, en: "Find in terminal", zh: "在终端中查找"},
	{action: config.ActionCommandPalette, en: "Command Palette", zh: "命令面板"},
	{action: config.ActionRichInput, en: "Toggle Rich Input", zh: "切换富文本输入"},
	{action: config.ActionSettings, en: "Open Settings", zh: "打开设置"},
}

func (sh *Shell) renderSettingsKeybindingsSection(tokens kit.Tokens) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)
	iconSz := float32(r.IconGlyphSize)

	sh.mu.RLock()
	km := sh.keymap
	sh.mu.RUnlock()

	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Margin(4, 0, 8, 0),
	).Children(func() {
		renderSettingsHeading(tokens, sh.st("Configure keyboard shortcuts", "配置快捷键"))
		sh.renderSettingsChoice(tokens, sh.st("Reset all", "全部重置"), false, func() {
			sh.settingsKBEditAction.Set("")
			sh.settingsKBEditErr.Set("")
			sh.ResetAllKeybindings()
		})
	})

	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(40),
		s.Align(s.Center),
		s.Gap(10),
		s.Padding(0, 12),
		s.Margin(0, 0, 12, 0),
		s.Radius(rad),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Search, iconSz)
		})
		ui.TextInput(sh.settingsKBSearch).
			Placeholder(sh.st(`Search by name or by keys (ex. "ctrl d")`, `按命令名或按键搜索（例如 "ctrl d"）`)).
			Label("Search keyboard shortcuts").
			Style(
				s.Grow(1),
				s.MinWidth(0),
				kit.ApplyUIFont(tokens.UIFont),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.TextColor(kit.Color(p.TextMain)),
			)
	})

	conflicts := km.Conflicts()
	conflictActions := make(map[string]bool)
	for _, c := range conflicts {
		for _, act := range c.Actions {
			conflictActions[act] = true
		}
	}
	if len(conflicts) > 0 {
		msg := fmt.Sprintf(
			sh.st("%d shortcut conflict(s) detected.", "检测到 %d 处快捷键冲突。"),
			len(conflicts),
		)
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(8, 12),
			s.Margin(0, 0, 10, 0),
			s.Radius(rad),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Raw.ANSI.Normal.Yellow)),
		).Children(func() {
			ui.Text(msg).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.Raw.ANSI.Normal.Yellow)),
			)
		})
	}

	ui.Dynamic(func() {
		q := strings.ToLower(strings.TrimSpace(sh.settingsKBSearch.Get()))
		editing := sh.settingsKBEditAction.Get()
		editErr := sh.settingsKBEditErr.Get()
		ui.Untrack(func() struct{} {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Radius(rad),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
				s.Background(kit.Color(p.Surface1)),
			).Children(func() {
				for _, desc := range settingsKeybindingOrder {
					chord := sh.shortcutFor(desc.action)
					display := sh.st(desc.en, desc.zh)
					if q != "" &&
						!strings.Contains(strings.ToLower(desc.en), q) &&
						!strings.Contains(strings.ToLower(desc.zh), q) &&
						!strings.Contains(strings.ToLower(desc.action), q) &&
						!strings.Contains(strings.ToLower(chord), q) {
						continue
					}
					act := desc.action
					curChord := chord
					hasConflict := conflictActions[act]
					isEditing := editing == act

					ui.Column().Style(
						s.Width(s.Fill),
						s.BorderWidth(0, 0, sep, 0),
						s.BorderColor(kit.Color(p.Outline)),
					).Children(func() {
						ui.Row().Style(
							s.Width(s.Fill),
							s.MinHeight(48),
							s.Padding(8, 16),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(14),
						).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
								ui.Text(display).Style(
									kit.ApplyUIFont(tokens.UIFont),
									s.TextColor(kit.Color(p.TextMain)),
									s.NoWrap(true),
								)
								if hasConflict {
									ui.Text(sh.st(
										"This shortcut conflicts with another keybind",
										"该快捷键与其他快捷键冲突",
									)).Style(
										kit.ApplyUIFont(tokens.UIFont),
										s.FontSize(max(tokens.UIFont.Size-1, 10)),
										s.TextColor(kit.Color(p.Raw.ANSI.Normal.Yellow)),
									)
								}
							})

							ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
								badgeText := curChord
								if badgeText == "" {
									badgeText = sh.st("Unbound", "未绑定")
								}
								tone := kit.BadgeMuted
								if hasConflict {
									tone = kit.BadgeWarning
								}
								kit.Badge(kit.BadgeProps{
									Tokens: tokens,
									Text:   badgeText,
									Tone:   tone,
								})
								if !isEditing {
									sh.renderSettingsChoice(tokens, sh.st("Edit", "编辑"), false, func() {
										sh.settingsKBEditErr.Set("")
										sh.settingsKBEditInput.Set(curChord)
										sh.settingsKBEditAction.Set(act)
									})
								}
							})
						})

						if isEditing {
							ui.Column().Style(
								s.Width(s.Fill),
								s.Padding(6, 14, 10, 14),
								s.Gap(6),
								s.Background(kit.Color(p.Surface2)),
							).Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
									ui.TextInput(sh.settingsKBEditInput).
										Placeholder(sh.st("e.g. Ctrl+Shift+T", "例如 Ctrl+Shift+T")).
										Label("Edit shortcut "+act).
										Style(
											s.Grow(1),
											s.MinWidth(180),
											s.Height(36),
											s.Padding(0, 10),
											s.Radius(rad),
											kit.ApplyUIFont(tokens.UIFont),
											s.Background(kit.Color(p.Raw.Background)),
											s.BorderWidth(sep),
											s.BorderColor(kit.Color(p.Outline)),
											s.TextColor(kit.Color(p.TextMain)),
										)
									sh.renderSettingsChoice(tokens, sh.st("Save", "保存"), true, func() {
										if err := sh.UpdateKeybinding(act, sh.settingsKBEditInput.Peek()); err != nil {
											sh.settingsKBEditErr.Set(err.Error())
											return
										}
										sh.settingsKBEditErr.Set("")
										sh.settingsKBEditAction.Set("")
									})
									sh.renderSettingsChoice(tokens, sh.st("Clear", "解绑"), false, func() {
										if err := sh.UpdateKeybinding(act, ""); err != nil {
											sh.settingsKBEditErr.Set(err.Error())
											return
										}
										sh.settingsKBEditErr.Set("")
										sh.settingsKBEditAction.Set("")
									})
									sh.renderSettingsChoice(tokens, sh.st("Default", "默认"), false, func() {
										sh.ResetKeybinding(act)
										sh.settingsKBEditErr.Set("")
										sh.settingsKBEditAction.Set("")
									})
									sh.renderSettingsChoice(tokens, sh.st("Cancel", "取消"), false, func() {
										sh.settingsKBEditErr.Set("")
										sh.settingsKBEditAction.Set("")
									})
								})
								if editErr != "" {
									ui.Text(editErr).Style(
										kit.ApplyUIFont(tokens.UIFont),
										s.FontSize(max(tokens.UIFont.Size-1, 10)),
										s.TextColor(kit.Color(p.Raw.ANSI.Normal.Red)),
									)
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
