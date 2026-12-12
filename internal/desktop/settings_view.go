package desktop

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const settingsTabID = "__settings__"

type settingsSection string

const (
	sectionAppearance  settingsSection = "appearance"
	sectionCode        settingsSection = "code"
	sectionFeatures    settingsSection = "features"
	sectionKeybindings settingsSection = "keybindings"
	sectionADE         settingsSection = "ade"
	sectionPrivacy     settingsSection = "privacy"
	sectionAbout       settingsSection = "about"
)

type settingsNavEntry struct {
	id         settingsSection
	label      string
	labelZh    string
	keywords   string
	hasChevron bool
}

var settingsNavItems = []settingsNavEntry{
	{
		id:       sectionAppearance,
		label:    "Appearance",
		labelZh:  "外观",
		keywords: "language theme dark light campbell window opacity backdrop zoom input warp shell ps1 prompt 语言 主题 窗口 输入 缩放",
	},
	{
		id:         sectionCode,
		label:      "Code",
		labelZh:    "代码",
		keywords:   "font hack cascadia consolas monospace size terminal ui 字体 字号 等宽",
		hasChevron: true,
	},
	{
		id:       sectionFeatures,
		label:    "Features",
		labelZh:  "功能",
		keywords: "scrollback budget shell integration osc 7 133 滚动 集成",
	},
	{
		id:       sectionKeybindings,
		label:    "Keyboard shortcuts",
		labelZh:  "快捷键",
		keywords: "keybinding hotkey chord split tab find palette rich input 快捷键 分屏 标签",
	},
	{
		id:       sectionADE,
		label:    "ADE & Plugins",
		labelZh:  "ADE 与插件",
		keywords: "ade plugins declarative views approvals research runtime 插件 视图 审批 研究",
	},
	{
		id:       sectionPrivacy,
		label:    "Privacy",
		labelZh:  "隐私",
		keywords: "telemetry local secret redaction crash 隐私 脱敏 本地",
	},
	{
		id:       sectionAbout,
		label:    "About",
		labelZh:  "关于",
		keywords: "version license agpl mit mygo ghostty 版本 许可",
	},
}

func (sh *Shell) st(en, zh string) string {
	if sh.tr != nil && sh.tr.Locale() == config.LocaleZhCN {
		return zh
	}
	return en
}

// OpenSettings opens (or activates) the native Settings tab in the titlebar.
func (sh *Shell) OpenSettings() {
	sh.settingsOpen.Set(true)
	sh.settingsActive.Set(true)
	sh.newMenuOpen.Set(false)
	sh.bumpTabs()
}

// CloseSettings closes the Settings tab and returns focus to the active terminal tab.
func (sh *Shell) CloseSettings() {
	sh.settingsOpen.Set(false)
	sh.settingsActive.Set(false)
	sh.bumpTabs()
	sh.postUI(sh.focusActiveTerminal)
}

// SettingsOpen reports whether the Settings tab is currently open in the tab bar.
func (sh *Shell) SettingsOpen() bool {
	return sh.settingsOpen.Peek()
}

// SettingsActive reports whether the Settings tab is currently selected.
func (sh *Shell) SettingsActive() bool {
	return sh.settingsOpen.Peek() && sh.settingsActive.Peek()
}

func (sh *Shell) renderSettingsView(tokens kit.Tokens) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)
	iconSz := float32(r.IconGlyphSize)

	ui.Column().Role(ui.RoleRegion).Label("Settings").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
	).Children(func() {
		// Centered 34px Settings title strip matching Rust 0.2.0 (05-settings-page).
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(float32(r.PanelHeaderHeight)),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Justify(s.Center),
		).Children(func() {
			ui.Text(sh.tr.T(i18n.KeySettingsTitle)).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
			)
		})

		ui.Row().Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
		).Children(func() {
			// Rust 0.2.0 left navigation rail (248px with footer).
			ui.Column().Style(
				s.Width(248),
				s.Height(s.Fill),
				s.NoShrink(true),
				s.Padding(12, 12),
				s.Gap(4),
				s.BorderWidth(0, sep, 0, 0),
				s.BorderColor(kit.Color(p.Outline)),
				s.Background(kit.Color(p.Raw.Background)),
			).Children(func() {
				// Borderless Search input matching 05-settings-page-150dpi.png.
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(30),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(0, 8),
					s.Margin(0, 0, 8, 0),
				).Children(func() {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.Search, iconSz)
					})
					ui.TextInput(sh.settingsSearch).
						Placeholder(sh.st("Search", "搜索")).
						Label("Search settings").
						Style(
							s.Grow(1),
							s.MinWidth(0),
							kit.ApplyUIFont(tokens.UIFont),
							s.Background(s.Transparent),
							s.BorderWidth(0),
							s.TextColor(kit.Color(p.TextMain)),
						)
				})

				ui.Dynamic(func() {
					q := strings.ToLower(strings.TrimSpace(sh.settingsSearch.Get()))
					cur := sh.settingsSec.Get()
					ui.Untrack(func() struct{} {
						for _, item := range settingsNavItems {
							displayLabel := sh.st(item.label, item.labelZh)
							if q != "" &&
								!strings.Contains(strings.ToLower(item.label), q) &&
								!strings.Contains(strings.ToLower(item.labelZh), q) &&
								!strings.Contains(item.keywords, q) {
								continue
							}
							sec := item.id
							active := cur == sec
							bg := s.Transparent
							fg := kit.Color(p.TextSub)
							hoverBg := kit.Color(p.Surface1)
							if active {
								bg = kit.Color(p.Raw.Accent)
								fg = kit.Color(p.Raw.Background)
								hoverBg = kit.Color(p.AccentHover)
							}
							ui.ButtonBase().Label(item.label).OnClick(func() {
								sh.settingsSec.Set(sec)
							}).Style(
								s.Width(s.Fill),
								s.Height(32),
								s.Padding(0, 12),
								s.Align(s.Center),
								s.Justify(s.SpaceBetween),
								s.Radius(rad),
								s.Background(bg),
								s.Hover(s.Background(hoverBg)),
								s.Cursor(s.CursorPointer),
							).Children(func() {
								ui.Text(displayLabel).Style(
									kit.ApplyUIFont(tokens.UIFont),
									s.TextColor(fg),
									s.NoWrap(true),
								)
								if item.hasChevron {
									ui.Box().Style(s.TextColor(fg), s.NoShrink(true)).Children(func() {
										icons.Render(icons.ChevronDown, iconSz-4)
									})
								}
							})
						}
						return struct{}{}
					})
				})

				ui.Spacer()

				// Rust 0.2.0 bottom footer button: "</> Open settings file".
				ui.ButtonBase().Label("Open settings file").OnClick(func() {
					sh.openSettingsFile()
				}).Style(
					s.Width(s.Fill),
					s.Height(32),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(8),
					s.Radius(rad),
					s.BorderWidth(sep),
					s.BorderColor(kit.Color(p.Outline)),
					s.Background(s.Transparent),
					s.Hover(s.Background(kit.Color(p.Surface1))),
					s.Cursor(s.CursorPointer),
				).Children(func() {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.CodeFile, iconSz)
					})
					ui.Text(sh.st("Open settings file", "打开配置文件")).Style(
						kit.ApplyUIFont(tokens.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
						s.NoWrap(true),
					)
				})
			})

			// Right scrollable settings content area aligned with 05-settings-page.
			ui.Column().Style(
				s.Grow(1),
				s.Height(s.Fill),
				s.MinWidth(0),
				s.Overflow(s.Scroll),
				s.Align(s.Center),
				s.Padding(12, 48, 24, 48),
			).Children(func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.MaxWidth(760),
					s.Gap(4),
				).Children(func() {
					ui.Dynamic(func() {
						sec := sh.settingsSec.Get()
						ui.Untrack(func() struct{} {
							switch sec {
							case sectionCode:
								sh.renderSettingsCodeSection(tokens)
							case sectionFeatures:
								sh.renderSettingsFeaturesSection(tokens)
							case sectionKeybindings:
								sh.renderSettingsKeybindingsSection(tokens)
							case sectionADE:
								sh.renderSettingsADESection(tokens)
							case sectionPrivacy:
								sh.renderSettingsPrivacySection(tokens)
							case sectionAbout:
								sh.renderSettingsAboutSection(tokens)
							default:
								sh.renderSettingsAppearanceSection(tokens)
							}
							return struct{}{}
						})
					})
				})
			})
		})
	})
}

func (sh *Shell) openSettingsFile() {
	if sh.wb == nil {
		return
	}
	dir := absIfSet(sh.cfg.DataDir)
	if dir == "" {
		if resolved, err := config.ResolveDataDir(); err == nil {
			dir = absIfSet(resolved)
		}
	}
	if dir == "" {
		return
	}
	if sh.store != nil {
		sh.mu.RLock()
		settingsCopy := sh.settings
		sh.mu.RUnlock()
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
	settingsPath := filepath.Join(dir, "settings.json")
	if err := sh.OpenPreviewPath(context.Background(), settingsPath, dir); err == nil {
		sh.CloseSettings()
	}
}

func (sh *Shell) renderSettingsAppearanceSection(tokens kit.Tokens) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	sh.mu.RLock()
	curLocale := sh.settings.Locale
	curThemeID := sh.resolvedTheme.ID()
	curThemeName := sh.resolvedTheme.Name()
	curUISize := sh.tokens.UIFont.Size
	curSyncOS := sh.settings.SyncThemeWithOS
	curConfirmClose := sh.settings.ConfirmBeforeClosing
	curOpacity := sh.settings.WindowOpacity
	if curOpacity < 50 || curOpacity > 100 {
		curOpacity = config.DefaultWindowOpacity
	}
	curInputMode := sh.settings.EffectiveInputMode()
	sh.mu.RUnlock()

	langLabel := "English"
	if curLocale == config.LocaleZhCN {
		langLabel = "简体中文"
	}

	renderSettingsHeading(tokens, sh.st("Language", "语言"))
	renderSettingsRow(
		tokens,
		sh.st("Interface language", "界面语言"),
		sh.st("Changes apply immediately.", "修改后立即生效。"),
		func() {
			renderSettingsDropdown(tokens, "Interface language selector", langLabel, func() {
				if curLocale == config.LocaleEN {
					sh.SetLocale(config.LocaleZhCN)
				} else {
					sh.SetLocale(config.LocaleEN)
				}
			})
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Themes", "主题"))
	renderSettingsRow(
		tokens,
		sh.st("Sync with OS", "跟随系统外观"),
		sh.st("Automatically switch between light and dark themes when your system does.", "随系统明暗模式自动切换主题。"),
		func() {
			renderSettingsToggle(tokens, "Sync with OS", curSyncOS, func() {
				sh.toggleSyncThemeWithOS()
			})
		},
	)

	// Rust 0.2.0 full-width Current theme card with mini terminal preview swatch.
	ui.ButtonBase().Label("Cycle theme").OnClick(func() {
		sh.cycleBundledTheme(curThemeID)
	}).Style(
		s.Width(s.Fill),
		s.Padding(12, 16),
		s.Margin(4, 0, 12, 0),
		s.Align(s.Center),
		s.Justify(s.Start),
		s.Gap(24),
		s.Radius(float32(r.PanelRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Hover(s.Background(kit.Color(p.Surface2))),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		ui.Text(sh.st("Current theme", "当前主题")).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
			s.NoWrap(true),
		)

		// Mini terminal preview tile.
		ui.Column().Style(
			s.Width(132),
			s.Height(62),
			s.Padding(6, 8),
			s.Gap(2),
			s.Radius(rad),
			s.Background(kit.Color(p.Raw.Background)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.NoShrink(true),
		).Children(func() {
			ui.Text("ls").Style(
				kit.ApplyTerminalFont(tokens.TerminalFont),
				s.FontSize(8),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.Text("dir").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(8),
					s.TextColor(kit.Color(p.Raw.Accent)),
					s.NoWrap(true),
				)
				ui.Text("executable").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(8),
					s.TextColor(kit.Color(p.Raw.ANSI.Normal.Red)),
					s.NoWrap(true),
				)
				ui.Text("file").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(8),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
			})
			ui.Spacer()
			ui.Box().Style(
				s.Width(2),
				s.Height(8),
				s.Background(kit.Color(p.Raw.Accent)),
			)
		})

		ui.Text(curThemeName).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Window", "窗口"))
	renderSettingsRow(tokens, sh.st("Confirm before closing", "关闭前确认"), "", func() {
		renderSettingsToggle(tokens, "Confirm before closing", curConfirmClose, func() {
			sh.toggleConfirmBeforeClosing()
		})
	})
	renderSettingsRow(tokens, fmt.Sprintf("%s: %d", sh.st("Window Opacity", "窗口不透明度"), curOpacity), "", func() {
		sh.renderSettingsChoice(tokens, "\u2212", false, func() {
			sh.adjustWindowOpacity(-5)
		})
		renderSettingsSlider(tokens, float32(curOpacity-50)/50.0, func(frac float32) {
			step := int(frac*10+0.5)*5 + 50
			sh.setWindowOpacity(step)
		})
		sh.renderSettingsChoice(tokens, "+", false, func() {
			sh.adjustWindowOpacity(5)
		})
	})
	backdropVal := sh.st("No material", "无材质")
	backdropSub := sh.st("Backdrop is not visible at opacity 100%", "100% 不透明度下材质不可见")
	if curOpacity < 100 {
		backdropVal = sh.st("Translucent", "半透明")
		backdropSub = sh.st("Window translucency active via OS layered alpha.", "已通过系统窗口透明度启用半透明显示。")
	}
	renderSettingsRow(
		tokens,
		sh.st("Window backdrop", "窗口材质"),
		backdropSub,
		func() {
			renderSettingsDropdown(tokens, "Window backdrop selector", backdropVal, func() {
				if curOpacity < 100 {
					sh.setWindowOpacity(100)
				} else {
					sh.setWindowOpacity(90)
				}
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Zoom", "缩放"),
		sh.st("Adjusts the default zoom level across all windows", "调整所有窗口的默认缩放比例"),
		func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() {
				sh.adjustUIFontSize(-1)
			})
			kit.TabularText(
				fmt.Sprintf("%.0f%%", (curUISize/config.DefaultUIFontSize)*100),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() {
				sh.adjustUIFontSize(1)
			})
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Input", "输入"))
	renderSettingsRow(
		tokens,
		sh.st("Input type", "输入模式"),
		sh.st("Warp bottom prompt and editor dock, or classic inline Shell (PS1).", "Warp 底部提示与输入框，或传统行内 Shell (PS1) 模式。"),
		func() {
			renderSettingsRadio(tokens, "Warp", curInputMode == config.InputModeWarp, func() {
				sh.SetInputMode(config.InputModeWarp)
			})
			renderSettingsRadio(tokens, "Shell (PS1)", curInputMode == config.InputModeShell, func() {
				sh.SetInputMode(config.InputModeShell)
			})
		},
	)
	renderSettingsInputPreview(tokens, curInputMode)
}

func (sh *Shell) cycleBundledTheme(currentID string) {
	switch currentID {
	case theme.CampbellThemeID:
		_ = sh.SetTheme(config.ThemeRef{ID: theme.DarkThemeID})
	case theme.DarkThemeID:
		_ = sh.SetTheme(config.ThemeRef{ID: theme.LightThemeID})
	default:
		_ = sh.SetTheme(config.ThemeRef{ID: theme.CampbellThemeID})
	}
}

func (sh *Shell) renderSettingsCodeSection(tokens kit.Tokens) {
	sh.mu.RLock()
	tf := sh.tokens.TerminalFont
	uf := sh.tokens.UIFont
	sh.mu.RUnlock()

	renderSettingsHeading(tokens, sh.st("Terminal & Code Font", "终端与代码字体"))
	renderSettingsRow(
		tokens,
		sh.st("Monospace family", "等宽字体"),
		sh.st("Bundled MIT Hack font is registered at startup.", "启动时自动注册内置 MIT Hack 等宽字体。"),
		func() {
			for _, fam := range []string{"Hack", "Cascadia Mono", "Consolas"} {
				family := fam
				sh.renderSettingsChoice(tokens, family, strings.EqualFold(tf.Family, family), func() {
					sh.setTerminalFontFamily(family)
				})
			}
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Terminal font size", "终端字号"),
		fmt.Sprintf(sh.st(
			"Current: %.0f px (applied to live terminals and code previews).",
			"当前：%.0f px（实时应用于终端与代码预览）。",
		), tf.Size),
		func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() {
				sh.adjustTerminalFontSize(-1)
			})
			kit.TabularText(
				fmt.Sprintf("%.0fpx", tf.Size),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(tokens.Palette.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() {
				sh.adjustTerminalFontSize(1)
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("UI font size", "界面字号"),
		fmt.Sprintf(sh.st(
			"Current: %.0f px (independent of terminal font).",
			"当前：%.0f px（独立于终端字体大小）。",
		), uf.Size),
		func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() {
				sh.adjustUIFontSize(-1)
			})
			kit.TabularText(
				fmt.Sprintf("%.0fpx", uf.Size),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(tokens.Palette.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() {
				sh.adjustUIFontSize(1)
			})
		},
	)
}

func (sh *Shell) renderSettingsFeaturesSection(tokens kit.Tokens) {
	renderSettingsHeading(tokens, sh.st("Terminal & Resources", "终端与资源"))
	renderSettingsRow(
		tokens,
		sh.st("Scrollback budget", "回滚缓冲预算"),
		fmt.Sprintf(sh.st(
			"Per-terminal cap %d MiB; Kitty image limit disabled (%d).",
			"单终端上限 %d MiB；Kitty 图像缓冲默认关闭（%d）。",
		), DefaultTerminalScrollback/(1024*1024), DefaultTerminalImageLimit),
		func() {
			kit.Badge(kit.BadgeProps{
				Tokens:  tokens,
				Text:    "4 MiB / 64 MiB",
				Tone:    kit.BadgeMuted,
				Tabular: true,
			})
		},
	)
	sh.mu.RLock()
	shellInt := sh.settings.ShellIntegrationEnabled()
	sh.mu.RUnlock()
	renderSettingsRow(
		tokens,
		sh.st("Shell integration", "Shell 集成"),
		sh.st(
			"Emits OSC 7 working directory and OSC 133 prompt markers.",
			"启用 OSC 7 工作目录同步与 OSC 133 命令块标记。",
		),
		func() {
			renderSettingsToggle(tokens, "Shell integration", shellInt, func() {
				sh.toggleShellIntegration()
			})
		},
	)
}

func (sh *Shell) renderSettingsKeybindingsSection(tokens kit.Tokens) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	renderSettingsHeading(tokens, sh.st("Keyboard shortcuts", "快捷键"))
	bindings := []struct {
		name  string
		chord string
	}{
		{name: sh.st("New tab", "新建标签页"), chord: sh.shortcutFor(config.ActionNewTab)},
		{name: sh.st("Close tab", "关闭标签页"), chord: sh.shortcutFor(config.ActionCloseTab)},
		{name: sh.st("Reopen closed tab", "重新打开已关闭标签页"), chord: sh.shortcutFor(config.ActionUndoCloseTab)},
		{name: sh.st("Split right", "向右分屏"), chord: sh.shortcutFor(config.ActionSplitV)},
		{name: sh.st("Split down", "向下分屏"), chord: sh.shortcutFor(config.ActionSplitH)},
		{name: sh.st("Close pane", "关闭窗格"), chord: sh.shortcutFor(config.ActionClosePane)},
		{name: sh.st("Find in terminal", "在终端中查找"), chord: sh.shortcutFor(config.ActionFindBar)},
		{name: sh.st("Command Palette", "命令面板"), chord: "Ctrl+Shift+P"},
		{name: sh.st("Toggle sidebar", "切换侧边栏"), chord: "Ctrl+B"},
		{name: sh.st("Toggle Rich Input", "切换富文本输入"), chord: sh.shortcutFor(config.ActionRichInput)},
		{name: sh.st("Open Settings", "打开设置"), chord: sh.shortcutFor(config.ActionSettings)},
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Radius(rad),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Background(kit.Color(p.Surface1)),
	).Children(func() {
		for _, kb := range bindings {
			if kb.chord == "" {
				continue
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Height(36),
				s.Padding(0, 14),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(kb.name).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.TextColor(kit.Color(p.TextMain)),
					s.NoWrap(true),
				)
				kit.Badge(kit.BadgeProps{
					Tokens: tokens,
					Text:   kb.chord,
					Tone:   kit.BadgeMuted,
				})
			})
		}
	})
}

func (sh *Shell) renderSettingsADESection(tokens kit.Tokens) {
	diag := sh.ADEDiagnostics()
	renderSettingsHeading(tokens, sh.st("On-Demand ADE Modules", "按需 ADE 模块"))
	renderSettingsRow(
		tokens,
		sh.st("Runtime overhead status", "运行时开销状态"),
		fmt.Sprintf(sh.st(
			"BasicModeClean=%v · Optional processes=%d · Runtime refs=%d",
			"纯终端零开销=%v · 可选进程=%d · 活跃引用=%d",
		), diag.BasicModeClean, diag.OptionalProcesses, diag.ActiveRuntimeRefs),
		func() {
			sh.renderSettingsChoice(tokens, sh.st("Deactivate All Optional", "停用全部可选模块"), false, func() {
				_ = sh.DeactivateAllOptional(context.Background())
				sh.bumpChrome()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Declarative Views", "声明式视图"),
		sh.st("Open native zero-WebView plugin view surface.", "打开零 WebView 原生插件视图面板。"),
		func() {
			sh.renderSettingsChoice(tokens, sh.st("Open Views", "打开视图"), false, func() {
				sh.CloseSettings()
				sh.OpenDeclarativePane()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Approvals Panel", "审批面板"),
		sh.st("Open L2/L3 governance & worktree approval queue.", "打开 L2/L3 治理与工作树变更审批队列。"),
		func() {
			sh.renderSettingsChoice(tokens, sh.st("Open Approvals", "打开审批"), false, func() {
				sh.CloseSettings()
				sh.OpenApprovalsPane()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Vibe Research Workbench", "科研实验台"),
		sh.st("Open 10k-row comparison table, native charts & provenance.", "打开万行实验对比表、原生图表与溯源面板。"),
		func() {
			sh.renderSettingsChoice(tokens, sh.st("Open Research", "打开实验台"), false, func() {
				sh.CloseSettings()
				sh.OpenResearchWorkbench()
			})
		},
	)
}

func (sh *Shell) renderSettingsPrivacySection(tokens kit.Tokens) {
	renderSettingsHeading(tokens, sh.st("Privacy & Governance", "隐私与安全治理"))
	renderSettingsRow(
		tokens,
		sh.st("Local-only telemetry", "仅本地运行（零遥测）"),
		sh.st(
			"NeoWarp ADE never uploads telemetry or shell history; crash reports stay local.",
			"NeoWarp ADE 永不上传遥测数据或命令历史，崩溃报告仅保存在本地。",
		),
		func() {
			renderSettingsToggle(tokens, "Local-only telemetry", true, nil)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Secret redaction", "敏感信息自动脱敏"),
		sh.st(
			"Streaming & structured credential redaction enabled for logs and artifacts.",
			"已为日志与诊断产物启用流式与结构化凭据脱敏。",
		),
		func() {
			renderSettingsToggle(tokens, "Secret redaction", true, nil)
		},
	)
}

func (sh *Shell) renderSettingsAboutSection(tokens kit.Tokens) {
	renderSettingsHeading(tokens, sh.st("About NeoWarp ADE", "关于 NeoWarp ADE"))
	renderSettingsRow(tokens, sh.st("Version", "版本"), sh.cfg.AppVersion, func() {
		kit.Badge(kit.BadgeProps{
			Tokens: tokens,
			Text:   sh.st("Zero-WebView Native", "零 WebView 原生架构"),
			Tone:   kit.BadgeAccent,
		})
	})
	renderSettingsRow(tokens, sh.st("GUI Framework", "图形框架"), "MyGo Native "+MyGoVersion(), func() {
		kit.Badge(kit.BadgeProps{Tokens: tokens, Text: AutomationMode(), Tone: kit.BadgeMuted})
	})
	renderSettingsRow(
		tokens,
		sh.st("License", "开源许可"),
		sh.st(
			"GNU AGPL v3 + MIT third-party attributions (Hack, ConPTY, Ghostty VT).",
			"GNU AGPL v3 + MIT 第三方许可归属（Hack、ConPTY、Ghostty VT）。",
		),
		nil,
	)
}

func renderSettingsHeading(tokens kit.Tokens, title string) {
	ui.Text(title).Style(
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(tokens.UIFont.Size+4),
		s.FontWeight(s.Semibold),
		s.TextColor(kit.Color(tokens.Palette.TextMain)),
		s.Margin(4, 0, 4, 0),
		s.NoWrap(true),
	)
}

func renderSettingsDivider(tokens kit.Tokens) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(float32(tokens.Ruler.PanelSeparatorWidth)),
		s.Margin(6, 0),
		s.Background(kit.Color(tokens.Palette.Outline)),
	)
}

func renderSettingsRow(tokens kit.Tokens, title, subtitle string, control func()) {
	p := tokens.Palette

	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(5, 0),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(16),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			if subtitle != "" {
				ui.Text(subtitle).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(max(tokens.UIFont.Size-1, 10)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
		})
		if control != nil {
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(control)
		}
	})
}

func renderSettingsDropdown(tokens kit.Tokens, label, value string, onClick func()) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	btn := ui.ButtonBase().Label(label).Style(
		s.Width(196),
		s.Height(32),
		s.Padding(0, 10),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Radius(rad),
		s.Background(kit.Color(p.Raw.Background)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Hover(s.Background(kit.Color(p.Surface1))),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		ui.Text(value).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.TextColor(kit.Color(p.TextMain)),
			s.NoWrap(true),
		)
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.ChevronDown, float32(r.IconGlyphSize)-4)
		})
	})
}

func renderSettingsToggle(tokens kit.Tokens, label string, on bool, onClick func()) {
	p := tokens.Palette
	trackBg := kit.Color(p.TextSub)
	justify := s.Start
	if on {
		trackBg = kit.Color(p.Raw.Accent)
		justify = s.End
	}
	btn := ui.ButtonBase().Label(label).Style(
		s.Width(38),
		s.Height(20),
		s.Padding(2),
		s.Align(s.Center),
		s.Justify(justify),
		s.Radius(10),
		s.Background(trackBg),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		ui.Box().Style(
			s.Size(16),
			s.Radius(8),
			s.Background(kit.Color(p.Raw.Foreground)),
		)
	})
}

func renderSettingsSlider(tokens kit.Tokens, frac float32, onChange func(float32)) {
	p := tokens.Palette
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	const trackW float32 = 120
	fillW := max(trackW*frac, 4)
	row := ui.Row().Label("Window Opacity slider").Style(
		s.Width(trackW),
		s.Height(20),
		s.Align(s.Center),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	if onChange != nil {
		row.OnPointer(func(ev ui.PointerEvent) {
			if ev.Kind == ui.PointerPress {
				f := min(max(ev.X/trackW, 0), 1)
				onChange(f)
			}
		})
	}
	row.Children(func() {
		ui.Box().Style(
			s.Width(fillW),
			s.Height(3),
			s.Radius(2),
			s.Background(kit.Color(p.TextSub)),
		)
		ui.Box().Style(
			s.Size(12),
			s.Radius(6),
			s.Background(kit.Color(p.Raw.Foreground)),
			s.NoShrink(true),
		)
		ui.Box().Style(
			s.Grow(1),
			s.Height(3),
			s.Radius(2),
			s.Background(kit.Color(p.Outline)),
		)
	})
}

func renderSettingsRadio(tokens kit.Tokens, label string, selected bool, onClick func()) {
	p := tokens.Palette
	ringCol := kit.Color(p.TextSub)
	if selected {
		ringCol = kit.Color(p.Raw.Accent)
	}
	ui.ButtonBase().Label("Input type "+label).OnClick(onClick).Style(
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 8),
		s.Radius(float32(tokens.Ruler.ControlRadius)),
		s.Background(s.Transparent),
		s.Hover(s.Background(kit.Color(p.Surface1))),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Size(16),
			s.Radius(8),
			s.BorderWidth(1.5),
			s.BorderColor(ringCol),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			if selected {
				ui.Box().Style(
					s.Size(8),
					s.Radius(4),
					s.Background(kit.Color(p.Raw.Accent)),
				)
			}
		})
		ui.Text(label).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.TextColor(kit.Color(p.TextMain)),
			s.NoWrap(true),
		)
	})
}

func renderSettingsInputPreview(tokens kit.Tokens, mode config.InputMode) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	cwdCol := theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Cyan, p.Surface1, theme.MinContrastText)
	gitCol := theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface1, theme.MinContrastText)
	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(10, 12),
		s.Margin(4, 0, 8, 0),
		s.Gap(8),
		s.Radius(float32(r.PanelRadius)),
		s.Background(kit.Color(p.Raw.Background)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		if mode == config.InputModeShell {
			ui.Text("PS C:\\Users\\dev> ls -la").Style(
				kit.ApplyTerminalFont(tokens.TerminalFont),
				s.FontSize(max(tokens.TerminalFont.Size-2, 11)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			return
		}
		ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
			renderPreviewChip(tokens, icons.Folder, "~/Desktop", cwdCol)
			renderPreviewChip(tokens, icons.Git, "git-feature-branch", gitCol)
		})
		ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
			ui.Text("git status").Style(
				kit.ApplyTerminalFont(tokens.TerminalFont),
				s.FontSize(max(tokens.TerminalFont.Size-2, 11)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			ui.Box().Style(
				s.Width(2),
				s.Height(14),
				s.Background(kit.Color(p.Raw.Accent)),
			)
		})
	})
}

func renderPreviewChip(tokens kit.Tokens, iconName, text string, fg theme.RGBA) {
	p := tokens.Palette
	r := tokens.Ruler
	ui.Row().Style(
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(2, 6),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(fg)), s.NoShrink(true)).Children(func() {
			icons.Render(iconName, 12)
		})
		ui.Text(text).Style(
			kit.ApplyTerminalFont(tokens.TerminalFont),
			s.FontSize(max(tokens.TerminalFont.Size-3, 11)),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
}

func (sh *Shell) renderSettingsChoice(tokens kit.Tokens, label string, selected bool, onClick func()) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	bg := kit.Color(p.Surface1)
	border := kit.Color(p.Outline)
	fg := kit.Color(p.TextSub)
	if selected {
		bg = kit.Color(p.Surface2)
		border = kit.Color(p.Raw.Accent)
		fg = kit.Color(p.TextMain)
	}
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Height(28),
		s.Padding(0, 10),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(rad),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(border),
		s.Hover(s.Background(kit.Color(p.Surface2))),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(label).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.TextColor(fg),
			s.NoWrap(true),
		)
	})
}

func (sh *Shell) toggleSyncThemeWithOS() {
	sh.mu.Lock()
	sh.settings.SyncThemeWithOS = !sh.settings.SyncThemeWithOS
	enabled := sh.settings.SyncThemeWithOS
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.store != nil {
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
	if enabled {
		sh.syncThemeToOSNow()
	}
	sh.bumpChrome()
}

func (sh *Shell) toggleConfirmBeforeClosing() {
	sh.mu.Lock()
	sh.settings.ConfirmBeforeClosing = !sh.settings.ConfirmBeforeClosing
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.store != nil {
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
	sh.bumpChrome()
}

func (sh *Shell) toggleShellIntegration() {
	sh.mu.Lock()
	next := !sh.settings.ShellIntegrationEnabled()
	sh.settings.ShellIntegration = &next
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.store != nil {
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
	sh.bumpChrome()
}

func (sh *Shell) adjustWindowOpacity(delta int) {
	sh.mu.RLock()
	cur := clampWindowOpacity(sh.settings.WindowOpacity)
	sh.mu.RUnlock()
	sh.setWindowOpacity(cur + delta)
}

func (sh *Shell) setWindowOpacity(next int) {
	next = clampWindowOpacity(next)
	sh.mu.Lock()
	sh.settings.WindowOpacity = next
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.store != nil {
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
	sh.syncWindowAppearance()
	sh.bumpChrome()
}

func clampWindowOpacity(v int) int {
	if v < 50 {
		return 50
	}
	if v > 100 {
		return 100
	}
	return v
}

func (sh *Shell) applyUpdatedTokens(tokensCopy kit.Tokens, settingsCopy config.Settings) {
	if sh.workspace != nil {
		sh.workspace.SetTerminalFont(kit.ToTerminalFont(tokensCopy.TerminalFont))
		sh.workspace.SetUIFont(tokensCopy.UIFont)
	}
	sh.applyWorkbenchTokensAndPersist(tokensCopy, settingsCopy)
	sh.bumpChrome()
}

func (sh *Shell) applyWorkbenchTokensAndPersist(tokensCopy kit.Tokens, settingsCopy config.Settings) {
	if sh.wb != nil {
		if sh.wb.previewState != nil {
			sh.wb.previewState.SetTokens(tokensCopy)
		}
		if sh.wb.reviewState != nil {
			sh.wb.reviewState.SetTokens(tokensCopy)
		}
		if sh.wb.ade != nil {
			sh.wb.ade.SetTokens(tokensCopy)
		}
	}
	if sh.store != nil {
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
}

func (sh *Shell) adjustUIFontSize(delta float32) {
	sh.mu.Lock()
	sh.settings.UIFont.Size = kit.NormalizeUIFont(config.FontSpec{
		Family:     sh.settings.UIFont.Family,
		Size:       sh.tokens.UIFont.Size + delta,
		Weight:     sh.settings.UIFont.Weight,
		LineHeight: sh.settings.UIFont.LineHeight,
	}).Size
	sh.tokens = kit.TokensFromTheme(sh.resolvedTheme, sh.settings.UIFont, sh.settings.TerminalFont)
	kit.ApplyUIFontTheme(sh.uiTheme, sh.tokens.UIFont)
	tokensCopy := sh.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()
	sh.applyUpdatedTokens(tokensCopy, settingsCopy)
}

func (sh *Shell) setTerminalFontFamily(family string) {
	sh.mu.Lock()
	sh.settings.TerminalFont.Family = family
	sh.tokens = kit.TokensFromTheme(sh.resolvedTheme, sh.settings.UIFont, sh.settings.TerminalFont)
	tokensCopy := sh.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()
	sh.applyUpdatedTokens(tokensCopy, settingsCopy)
}

func (sh *Shell) adjustTerminalFontSize(delta float32) {
	sh.mu.Lock()
	sh.settings.TerminalFont.Size = kit.NormalizeTerminalFont(config.FontSpec{
		Family:     sh.tokens.TerminalFont.Family,
		Size:       sh.tokens.TerminalFont.Size + delta,
		Weight:     sh.tokens.TerminalFont.Weight,
		LineHeight: sh.tokens.TerminalFont.LineHeight,
	}).Size
	sh.tokens = kit.TokensFromTheme(sh.resolvedTheme, sh.settings.UIFont, sh.settings.TerminalFont)
	tokensCopy := sh.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()
	sh.applyUpdatedTokens(tokensCopy, settingsCopy)
}

func (sh *Shell) resetTerminalFontSize() {
	sh.mu.Lock()
	sh.settings.TerminalFont.Size = config.DefaultSettings().TerminalFont.Size
	sh.tokens = kit.TokensFromTheme(sh.resolvedTheme, sh.settings.UIFont, sh.settings.TerminalFont)
	tokensCopy := sh.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()
	sh.applyUpdatedTokens(tokensCopy, settingsCopy)
}
