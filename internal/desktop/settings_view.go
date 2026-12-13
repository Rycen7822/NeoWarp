package desktop

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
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
	isUmbrella bool
	subLabel   string
	subLabelZh string
}

var settingsNavItems = []settingsNavEntry{
	{
		id:      sectionAppearance,
		label:   "Appearance",
		labelZh: "外观",
		keywords: "language theme dark light campbell custom yaml json sync os window opacity backdrop zoom " +
			"custom size columns rows input warp shell ps1 prompt top bottom pane dim inactive hover focus " +
			"font interface monospace hack cascadia consolas weight size line height contrast cursor bar block " +
			"underline blink ligature ligatures tab indicator close button left right placement padding " +
			"语言 主题 自定义 跟随系统 窗口 透明度 材质 缩放 尺寸 行列 输入 顶部 底部 窗格 变暗 悬停 聚焦 " +
			"字体 字重 字号 行高 对比度 光标 闪烁 连字 标签 关闭 边距",
	},
	{
		id:         sectionCode,
		label:      "Code",
		labelZh:    "代码",
		subLabel:   "Editor",
		subLabelZh: "编辑器与审查",
		isUmbrella: true,
		keywords: "code editor review files external default app line numbers absolute relative word wrap " +
			"diff unified split auto collapse lines 代码 编辑器 审查 外部 打开 行号 换行 差异 折叠",
	},
	{
		id:      sectionFeatures,
		label:   "Features",
		labelZh: "功能",
		keywords: "restore startup session scroll wheel speed multiplier scrollback budget mib default shell " +
			"pwsh powershell cmd bash zsh fish custom working directory cwd home previous undo close reopen " +
			"shell integration osc 7 133 option alt meta middle click paste right click context menu copy on " +
			"select clipboard osc 52 exit message graphics backend gpu dx11 d3d11 warp cpu software low power " +
			"integrated 恢复 启动 滚动 倍速 缓冲 默认 工作目录 重新打开 集成 中键 右键 复制 剪贴板 退出 " +
			"图形 后端 显卡 核显 软渲染 内存",
	},
	{
		id:      sectionKeybindings,
		label:   "Keyboard shortcuts",
		labelZh: "快捷键",
		keywords: "keybinding hotkey chord edit conflict reset split tab find palette rich input " +
			"快捷键 编辑 冲突 重置 分屏 标签 查找 命令面板",
	},
	{
		id:      sectionADE,
		label:   "ADE & Plugins",
		labelZh: "ADE 与插件",
		keywords: "ade plugins declarative views approvals research runtime deactivate " +
			"插件 视图 审批 研究 停用",
	},
	{
		id:      sectionPrivacy,
		label:   "Privacy",
		labelZh: "隐私",
		keywords: "telemetry local secret redaction regex custom pattern recommended crash " +
			"隐私 遥测 脱敏 正则 自定义 推荐 本地",
	},
	{
		id:      sectionAbout,
		label:   "About",
		labelZh: "关于",
		keywords: "version copy license agpl mit mygo ghostty source github " +
			"版本 复制 许可 源码",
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

func (sh *Shell) selectSettingsSection(sec settingsSection) {
	if sh.settingsSec.Peek() == sec {
		return
	}
	if sh.settingsScroll != nil {
		sh.settingsScroll.ScrollTo(0, 0)
	}
	sh.settingsSec.Set(sec)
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
			ui.Column().Style(
				s.Width(300),
				s.Height(s.Fill),
				s.NoShrink(true),
				s.Padding(16, 16),
				s.Gap(6),
				s.BorderWidth(0, sep, 0, 0),
				s.BorderColor(kit.Color(p.Outline)),
				s.Background(kit.Color(p.Raw.Background)),
			).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(38),
					s.Align(s.Center),
					s.Gap(10),
					s.Padding(0, 10),
					s.Margin(0, 0, 10, 0),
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
					codeExpanded := sh.settingsCodeExpanded.Get()
					ui.Untrack(func() struct{} {
						for _, item := range settingsNavItems {
							displayLabel := sh.st(item.label, item.labelZh)
							if q != "" &&
								!strings.Contains(strings.ToLower(item.label), q) &&
								!strings.Contains(strings.ToLower(item.labelZh), q) &&
								!strings.Contains(strings.ToLower(item.subLabel), q) &&
								!strings.Contains(strings.ToLower(item.subLabelZh), q) &&
								!strings.Contains(item.keywords, q) {
								continue
							}
							sec := item.id
							if item.isUmbrella {
								expanded := codeExpanded || q != ""
								ui.ButtonBase().Label(item.label).OnClick(func() {
									sh.settingsCodeExpanded.Set(!codeExpanded)
									if !codeExpanded {
										sh.selectSettingsSection(sec)
									}
								}).Style(
									s.Width(s.Fill),
									s.Height(40),
									s.Padding(0, 14),
									s.Align(s.Center),
									s.Justify(s.SpaceBetween),
									s.Radius(rad),
									s.Background(s.Transparent),
									s.Hover(s.Background(kit.Color(p.Surface1))),
									s.Cursor(s.CursorPointer),
								).Children(func() {
									ui.Text(displayLabel).Style(
										kit.ApplyUIFont(tokens.UIFont),
										s.TextColor(kit.Color(p.TextSub)),
										s.NoWrap(true),
									)
									chev := icons.ChevronDown
									if expanded {
										chev = icons.ChevronUp
									}
									ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
										icons.Render(chev, iconSz-4)
									})
								})
								if expanded {
									subActive := cur == sec
									subBg := s.Transparent
									subFg := kit.Color(p.TextSub)
									subHover := kit.Color(p.Surface1)
									if subActive {
										subBg = kit.Color(p.Raw.Accent)
										subFg = kit.Color(p.Raw.Background)
										subHover = kit.Color(p.AccentHover)
									}
									ui.ButtonBase().Label(item.subLabel).OnClick(func() {
										sh.selectSettingsSection(sec)
									}).Style(
										s.Width(s.Fill),
										s.Height(38),
										s.Padding(0, 14, 0, 28),
										s.Align(s.Center),
										s.Justify(s.Start),
										s.Radius(rad),
										s.Background(subBg),
										s.Hover(s.Background(subHover)),
										s.Cursor(s.CursorPointer),
									).Children(func() {
										ui.Text(sh.st(item.subLabel, item.subLabelZh)).Style(
											kit.ApplyUIFont(tokens.UIFont),
											s.FontSize(max(tokens.UIFont.Size-1, 10)),
											s.TextColor(subFg),
											s.NoWrap(true),
										)
									})
								}
								continue
							}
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
								sh.selectSettingsSection(sec)
							}).Style(
								s.Width(s.Fill),
								s.Height(40),
								s.Padding(0, 14),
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
							})
						}
						return struct{}{}
					})
				})

				ui.Spacer()

				ui.ButtonBase().Label("Open settings file").OnClick(func() {
					sh.openSettingsFile()
				}).Style(
					s.Width(s.Fill),
					s.Height(40),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(10),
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

			ui.Column().TrackScroll(sh.settingsScroll).Style(
				s.Grow(1),
				s.Height(s.Fill),
				s.MinWidth(0),
				s.Overflow(s.Scroll),
				s.Align(s.Center),
				s.Padding(16, 56, 40, 56),
			).Children(func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.MaxWidth(920),
					s.Gap(6),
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
	st := sh.settings
	curThemeID := sh.resolvedTheme.ID()
	curThemeName := sh.resolvedTheme.Name()
	tf := sh.tokens.TerminalFont
	uf := sh.tokens.UIFont
	sh.mu.RUnlock()

	curOpacity := clampWindowOpacity(st.WindowOpacity)
	curInputMode := st.EffectiveInputMode()
	curInputPos := st.EffectiveInputPosition()
	curCursor := st.EffectiveCursorType()
	curClosePos := st.EffectiveTabClosePosition()
	curTabPlace := st.EffectiveNewTabPlacement()
	curPadding := st.EffectiveTerminalPadding()

	renderSettingsHeading(tokens, sh.st("Language", "语言"))
	renderSettingsRow(
		tokens,
		sh.st("Interface language", "界面语言"),
		sh.st("Changes apply immediately.", "修改后立即生效。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Interface language selector",
				240,
				string(st.Locale),
				[]settingsSelectOption{
					{value: string(config.LocaleEN), label: "English"},
					{value: string(config.LocaleZhCN), label: "简体中文"},
				},
				func(v string) { sh.SetLocale(config.Locale(v)) },
			)
		},
	)
	renderSettingsDivider(tokens)

	themeOptions := make([]settingsSelectOption, 0, len(theme.Builtins()))
	for _, b := range theme.Builtins() {
		themeOptions = append(themeOptions, settingsSelectOption{value: b.ID, label: b.Name})
	}

	renderSettingsHeading(tokens, sh.st("Themes", "主题"))
	renderSettingsRow(
		tokens,
		sh.st("Sync with OS", "跟随系统外观"),
		sh.st("Automatically switch between light and dark themes when your system does.", "随系统明暗模式自动切换主题。"),
		func() {
			renderSettingsToggle(tokens, "Sync with OS", st.SyncThemeWithOS, func() {
				sh.toggleSyncThemeWithOS()
			})
		},
	)

	if st.SyncThemeWithOS {
		lightID := st.EffectiveLightTheme().ID
		darkID := st.EffectiveDarkTheme().ID
		renderSettingsRow(tokens, sh.st("Light theme", "浅色模式主题"), "", func() {
			renderSettingsSelect(tokens, "Light theme selector", 280, lightID, themeOptions, func(id string) {
				sh.setLightTheme(config.ThemeRef{ID: id})
			})
		})
		renderSettingsRow(tokens, sh.st("Dark theme", "深色模式主题"), "", func() {
			renderSettingsSelect(tokens, "Dark theme selector", 280, darkID, themeOptions, func(id string) {
				sh.setDarkTheme(config.ThemeRef{ID: id})
			})
		})
	} else {
		renderSettingsRow(tokens, sh.st("Theme", "主题预设"), "", func() {
			renderSettingsSelect(tokens, "Theme selector", 280, curThemeID, themeOptions, func(id string) {
				sh.settingsThemeErr.Set("")
				_ = sh.SetTheme(config.ThemeRef{ID: id})
			})
		})
	}

	ui.ButtonBase().Label("Cycle theme").OnClick(func() {
		sh.cycleBundledTheme(curThemeID)
	}).Style(
		s.Width(s.Fill),
		s.Padding(16, 20),
		s.Margin(6, 0, 10, 0),
		s.Align(s.Center),
		s.Justify(s.Start),
		s.Gap(28),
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

		ui.Column().Style(
			s.Width(164),
			s.Height(78),
			s.Padding(8, 10),
			s.Gap(3),
			s.Radius(rad),
			s.Background(kit.Color(p.Raw.Background)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.NoShrink(true),
		).Children(func() {
			ui.Text("ls").Style(
				kit.ApplyTerminalFont(tokens.TerminalFont),
				s.FontSize(10),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text("dir").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(10),
					s.TextColor(kit.Color(p.Raw.Accent)),
					s.NoWrap(true),
				)
				ui.Text("executable").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(10),
					s.TextColor(kit.Color(p.Raw.ANSI.Normal.Red)),
					s.NoWrap(true),
				)
				ui.Text("file").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(10),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
			})
			ui.Spacer()
			ui.Box().Style(
				s.Width(2),
				s.Height(10),
				s.Background(kit.Color(p.Raw.Accent)),
			)
		})

		ui.Text(curThemeName).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})

	renderSettingsRow(
		tokens,
		sh.st("Custom theme file", "自定义主题文件"),
		sh.st("Load a NeoWarp JSON or YAML solid-color theme file.", "加载 NeoWarp JSON 或 YAML 纯色主题文件。"),
		func() {
			renderSettingsTextInput(
				tokens,
				sh.settingsThemePathInput,
				sh.st("Path to .yaml / .json theme", ".yaml / .json 主题路径"),
				"Custom theme file path",
				275,
			)
			sh.renderSettingsChoice(tokens, sh.st("Apply", "应用"), false, func() {
				_ = sh.applyCustomThemePath(sh.settingsThemePathInput.Peek())
			})
		},
	)
	ui.Dynamic(func() {
		errMsg := sh.settingsThemeErr.Get()
		if errMsg != "" {
			ui.Text(errMsg).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(max(tokens.UIFont.Size-1, 10)),
				s.TextColor(kit.Color(p.Raw.ANSI.Normal.Red)),
			)
		}
	})
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Window", "窗口"))
	renderSettingsRow(tokens, sh.st("Confirm before closing", "关闭前确认"), "", func() {
		renderSettingsToggle(tokens, "Confirm before closing", st.ConfirmBeforeClosing, func() {
			sh.toggleConfirmBeforeClosing()
		})
	})
	renderSettingsRow(
		tokens,
		sh.st("Open new windows with custom size", "使用自定义尺寸打开新窗口"),
		sh.st("Override saved window bounds with fixed character grid dimensions.", "以固定终端行列数代替上次窗口尺寸。"),
		func() {
			renderSettingsToggle(tokens, "Open new windows with custom size", st.OpenWindowsAtCustomSize, func() {
				sh.toggleOpenWindowsAtCustomSize()
			})
		},
	)
	if st.OpenWindowsAtCustomSize {
		renderSettingsRow(tokens, sh.st("Columns", "初始列数"), "", func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() { sh.adjustCustomWindowCols(-10) })
			kit.TabularText(
				fmt.Sprintf("%d", st.EffectiveCustomWindowCols()),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() { sh.adjustCustomWindowCols(10) })
		})
		renderSettingsRow(tokens, sh.st("Rows", "初始行数"), "", func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() { sh.adjustCustomWindowRows(-5) })
			kit.TabularText(
				fmt.Sprintf("%d", st.EffectiveCustomWindowRows()),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() { sh.adjustCustomWindowRows(5) })
		})
	}
	renderSettingsRow(tokens, fmt.Sprintf("%s: %d%%", sh.st("Window Opacity", "窗口不透明度"), curOpacity), "", func() {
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
	backdropVal := "none"
	backdropSub := sh.st("Backdrop is not visible at opacity 100%", "100% 不透明度下材质不可见")
	if curOpacity < 100 {
		backdropVal = "translucent"
		backdropSub = sh.st("Window translucency active via OS layered alpha.", "已通过系统窗口透明度启用半透明显示。")
	}
	renderSettingsRow(tokens, sh.st("Window backdrop", "窗口材质"), backdropSub, func() {
		renderSettingsSelect(
			tokens,
			"Window backdrop selector",
			240,
			backdropVal,
			[]settingsSelectOption{
				{value: "none", label: sh.st("No material", "无材质")},
				{value: "translucent", label: sh.st("Translucent", "半透明")},
			},
			func(v string) {
				if v == "none" {
					sh.setWindowOpacity(100)
				} else {
					sh.setWindowOpacity(90)
				}
			},
		)
	})
	zoomStops := []int{50, 60, 70, 80, 90, 100, 110, 125, 150, 175, 200, 225, 250, 300, 350}
	curZoomPct := nearestZoomPercent(st.EffectiveUIZoom(), zoomStops)
	zoomOpts := make([]settingsSelectOption, 0, len(zoomStops))
	for _, z := range zoomStops {
		zoomOpts = append(zoomOpts, settingsSelectOption{
			value: strconv.Itoa(z),
			label: fmt.Sprintf("%d%%", z),
		})
	}
	renderSettingsRow(
		tokens,
		sh.st("Zoom", "页面缩放"),
		sh.st("Scales the entire interface (layout, buttons, icons, and text) across all windows.", "等比缩放整个界面（页面布局、按钮、图标与文字），默认 100%。"),
		func() {
			renderSettingsSelect(tokens, "Zoom selector", 136, strconv.Itoa(curZoomPct), zoomOpts, func(v string) {
				if pct, err := strconv.Atoi(v); err == nil {
					sh.setUIZoomPercent(pct)
				}
			})
			sh.renderSettingsChoice(tokens, sh.st("Reset to default", "恢复默认"), false, sh.resetUIZoom)
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Input", "输入"))
	renderSettingsRow(
		tokens,
		sh.st("Input type", "输入模式"),
		sh.st("Warp bottom prompt and editor dock, or classic inline Shell (PS1).", "Warp 底部提示与输入框，或传统行内 Shell (PS1) 模式。"),
		func() {
			renderSettingsRadio(tokens, "Input type", "Warp", curInputMode == config.InputModeWarp, func() {
				sh.SetInputMode(config.InputModeWarp)
			})
			renderSettingsRadio(tokens, "Input type", "Shell (PS1)", curInputMode == config.InputModeShell, func() {
				sh.SetInputMode(config.InputModeShell)
			})
		},
	)
	renderSettingsInputPreview(tokens, curInputMode)
	renderSettingsRow(
		tokens,
		sh.st("Input position", "输入框位置"),
		sh.st("Place the Warp input dock at the bottom or top of each pane.", "将 Warp 输入框固定在终端窗格底部或顶部。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Input position selector",
				280,
				string(curInputPos),
				[]settingsSelectOption{
					{value: string(config.InputPositionBottom), label: sh.st("Pin to the bottom (Warp mode)", "固定在底部（Warp 模式）")},
					{value: string(config.InputPositionTop), label: sh.st("Pin to the top (Reverse mode)", "固定在顶部（反向模式）")},
				},
				func(v string) { sh.setInputPosition(config.InputPosition(v)) },
			)
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Panes", "窗格"))
	renderSettingsRow(
		tokens,
		sh.st("Dim inactive panes", "暗化非活动窗格"),
		sh.st("Visually dim unfocused split panes.", "在多窗格分屏时视觉暗化非活动窗格。"),
		func() {
			renderSettingsToggle(tokens, "Dim inactive panes", st.DimInactivePanesEnabled(), func() {
				sh.toggleDimInactivePanes()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Focus follows mouse", "焦点跟随鼠标"),
		sh.st("Focus split panes automatically when hovering over them.", "鼠标悬停到分屏窗格上时自动切换焦点。"),
		func() {
			renderSettingsToggle(tokens, "Focus follows mouse", st.FocusFollowsMouse, func() {
				sh.toggleFocusFollowsMouse()
			})
		},
	)
	renderSettingsDivider(tokens)

	sysDefaultFontLabel := sh.st("System default", "系统默认")
	curUIFontLabel := strings.TrimSpace(st.UIFont.Family)
	if curUIFontLabel == "" {
		curUIFontLabel = sysDefaultFontLabel
	}
	defaultTermFontLabel := fmt.Sprintf("%s (%s)", config.DefaultTerminalFontFamily, sh.st("default", "默认"))
	curTermFontLabel := strings.TrimSpace(tf.Family)
	if curTermFontLabel == "" || strings.EqualFold(curTermFontLabel, config.DefaultTerminalFontFamily) {
		curTermFontLabel = defaultTermFontLabel
	}

	renderSettingsHeading(tokens, sh.st("Text", "文本与字体"))
	renderSettingsRow(
		tokens,
		sh.st("Interface font", "界面字体"),
		sh.st("Applies to menus, settings, and sidebars independently of terminal font.", "独立于终端字体，应用于菜单、设置与侧边栏（支持输入搜索本机全部字体）。"),
		func() {
			renderSettingsFontCombobox(
				tokens,
				"Interface font",
				sh.st("No matching fonts", "无匹配字体"),
				280,
				curUIFontLabel,
				func() []string {
					all := AvailableFontFamilies(false)
					out := make([]string, 0, len(all)+1)
					out = append(out, sysDefaultFontLabel)
					out = append(out, all...)
					return out
				},
				func(chosen string) {
					if chosen == sysDefaultFontLabel {
						sh.setUIFontFamily("")
						return
					}
					sh.setUIFontFamily(chosen)
				},
			)
			sh.renderSettingsChoice(tokens, "\u2212", false, func() { sh.adjustUIFontSize(-1) })
			kit.TabularText(
				fmt.Sprintf("%.0fpx", uf.Size),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() { sh.adjustUIFontSize(1) })
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Terminal font", "终端等宽字体"),
		sh.st("Search and pick from all installed monospace or system fonts.", "支持从本机已安装的全部等宽字体或系统字体中搜索选择。"),
		func() {
			ui.Dynamic(func() {
				showAll := sh.settingsShowAllTermFonts.Get()
				ui.Untrack(func() struct{} {
					renderSettingsFontCombobox(
						tokens,
						"Terminal font",
						sh.st("No matching fonts", "无匹配字体"),
						280,
						curTermFontLabel,
						func() []string {
							list := AvailableFontFamilies(!showAll)
							out := make([]string, 0, len(list)+1)
							out = append(out, defaultTermFontLabel)
							for _, fam := range list {
								if strings.EqualFold(fam, config.DefaultTerminalFontFamily) {
									continue
								}
								out = append(out, fam)
							}
							return out
						},
						func(chosen string) {
							if chosen == defaultTermFontLabel {
								sh.setTerminalFontFamily(config.DefaultTerminalFontFamily)
								return
							}
							sh.setTerminalFontFamily(chosen)
						},
					)
					return struct{}{}
				})
			})
		},
	)
	ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Margin(0, 0, 4, 0)).Children(func() {
		ui.Dynamic(func() {
			checked := sh.settingsShowAllTermFonts.Get()
			ui.Untrack(func() struct{} {
				renderSettingsCheckbox(
					tokens,
					sh.st("View all available system fonts", "显示所有系统字体"),
					checked,
					func() { sh.settingsShowAllTermFonts.Set(!checked) },
				)
				return struct{}{}
			})
		})
	})
	renderSettingsRow(
		tokens,
		sh.st("Font weight", "终端字重"),
		sh.st("Controls monospace stroke weight in terminals.", "调整终端等宽字体粗细。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Font weight selector",
				175,
				strconv.Itoa(tf.Weight),
				[]settingsSelectOption{
					{value: "400", label: sh.st("Normal", "常规")},
					{value: "500", label: sh.st("Medium", "中等")},
					{value: "600", label: sh.st("SemiBold", "半粗")},
					{value: "700", label: sh.st("Bold", "粗体")},
				},
				func(v string) {
					if wv, err := strconv.Atoi(v); err == nil {
						sh.setTerminalFontWeight(wv)
					}
				},
			)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Font size (px)", "终端字号 (px)"),
		fmt.Sprintf(sh.st("Current: %.0f px (live terminals & previews).", "当前：%.0f px（实时作用于终端与代码预览）。"), tf.Size),
		func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() { sh.adjustTerminalFontSize(-1) })
			kit.TabularText(
				fmt.Sprintf("%.0fpx", tf.Size),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() { sh.adjustTerminalFontSize(1) })
			sh.renderSettingsChoice(tokens, sh.st("Reset to default", "恢复默认"), false, sh.resetTerminalFontSize)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Line height", "行高"),
		sh.st("Multiplier applied to terminal and input line spacing.", "终端与命令输入框的行高倍率。"),
		func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() { sh.adjustTerminalLineHeight(-0.1) })
			kit.TabularText(
				fmt.Sprintf("%.1f", tf.LineHeight),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() { sh.adjustTerminalLineHeight(0.1) })
			sh.renderSettingsChoice(tokens, sh.st("Reset to default", "恢复默认"), false, sh.resetTerminalLineHeight)
		},
	)
	contrastVal := "0"
	if st.MinimumContrast >= 6.0 {
		contrastVal = "7"
	} else if st.MinimumContrast >= 4.0 {
		contrastVal = "4.5"
	}
	renderSettingsRow(
		tokens,
		sh.st("Enforce minimum contrast", "强制最小对比度"),
		sh.st("Automatically adjusts low-contrast terminal text against background (WCAG).", "按 WCAG 对比度自动提亮或压暗低对比度终端文字。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Enforce minimum contrast selector",
				240,
				contrastVal,
				[]settingsSelectOption{
					{value: "0", label: sh.st("Never", "关闭")},
					{value: "4.5", label: sh.st("Standard (AA 4.5:1)", "标准（AA 4.5:1）")},
					{value: "7", label: sh.st("High (AAA 7.0:1)", "高对比度（AAA 7.0:1）")},
				},
				func(v string) {
					switch v {
					case "4.5":
						sh.setMinimumContrast(4.5)
					case "7":
						sh.setMinimumContrast(7.0)
					default:
						sh.setMinimumContrast(0)
					}
				},
			)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Enable font ligatures", "启用终端字体连字"),
		sh.st(
			"Render programming ligatures such as -> and != (disable for fastest ASCII terminal output).",
			"启用 ->、!= 等编程连字；关闭时纯 ASCII 终端输出走零分配直查快路径。",
		),
		func() {
			renderSettingsToggle(tokens, "Enable font ligatures", st.TerminalFontLigaturesEnabled(), func() {
				sh.toggleTerminalFontLigatures()
			})
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Cursor", "光标"))
	renderSettingsRow(
		tokens,
		sh.st("Cursor type", "光标样式"),
		sh.st("Applied to new terminal sessions (programs may still override via DECSCUSR).", "应用于新建终端会话（全屏程序仍可通过控制序列切换）。"),
		func() {
			renderSettingsRadio(tokens, "Cursor type", "Bar", curCursor == config.CursorBar, func() {
				sh.setCursorType(config.CursorBar)
			})
			renderSettingsRadio(tokens, "Cursor type", "Block", curCursor == config.CursorBlock, func() {
				sh.setCursorType(config.CursorBlock)
			})
			renderSettingsRadio(tokens, "Cursor type", "Underline", curCursor == config.CursorUnderline, func() {
				sh.setCursorType(config.CursorUnderline)
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Blinking cursor", "光标闪烁"),
		sh.st("Enable cursor blinking by default in new sessions.", "新建终端会话默认启用光标闪烁。"),
		func() {
			renderSettingsToggle(tokens, "Blinking cursor", st.CursorBlinkEnabled(), func() {
				sh.toggleCursorBlink()
			})
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Tabs & Padding", "标签页与内边距"))
	renderSettingsRow(
		tokens,
		sh.st("Show tab indicators", "显示标签状态指示"),
		sh.st("Display status dots on tabs when activity is pending.", "在标签上显示运行/活动状态圆点。"),
		func() {
			renderSettingsToggle(tokens, "Show tab indicators", st.ShowTabIndicatorsEnabled(), func() {
				sh.toggleShowTabIndicators()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Tab close button position", "标签关闭按钮位置"),
		sh.st("Place the tab close icon on the right or left edge.", "将标签关闭按钮放在右侧或左侧。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Tab close button position selector",
				200,
				string(curClosePos),
				[]settingsSelectOption{
					{value: string(config.TabCloseRight), label: sh.st("Right", "右侧")},
					{value: string(config.TabCloseLeft), label: sh.st("Left", "左侧")},
				},
				func(v string) { sh.setTabClosePosition(config.TabClosePosition(v)) },
			)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("New tab placement", "新建标签页位置"),
		sh.st("Insert new tabs at the end or immediately after the active tab.", "新建标签页插入到末尾或当前标签右侧。"),
		func() {
			renderSettingsSelect(
				tokens,
				"New tab placement selector",
				240,
				string(curTabPlace),
				[]settingsSelectOption{
					{value: string(config.NewTabAfterAll), label: sh.st("After all tabs", "所有标签之后")},
					{value: string(config.NewTabAfterCurrent), label: sh.st("After current tab", "当前标签之后")},
				},
				func(v string) { sh.setNewTabPlacement(config.NewTabPlacement(v)) },
			)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Terminal padding", "终端内边距"),
		sh.st("Viewport padding around each terminal grid.", "终端画面四周的内边距（DIPs）。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Terminal padding selector",
				225,
				strconv.Itoa(curPadding),
				[]settingsSelectOption{
					{value: "0", label: sh.st("0 px (None)", "0 px（无边距）")},
					{value: "4", label: sh.st("4 px (Compact)", "4 px（紧凑）")},
					{value: "6", label: sh.st("6 px (Default)", "6 px（默认）")},
					{value: "12", label: sh.st("12 px (Comfortable)", "12 px（宽松）")},
					{value: "16", label: sh.st("16 px (Spacious)", "16 px（加宽）")},
				},
				func(v string) {
					if pv, err := strconv.Atoi(v); err == nil {
						sh.setTerminalPadding(pv)
					}
				},
			)
		},
	)
}

func nearestZoomPercent(actual int, stops []int) int {
	best := stops[0]
	bestDiff := actual - best
	if bestDiff < 0 {
		bestDiff = -bestDiff
	}
	for _, s := range stops[1:] {
		d := actual - s
		if d < 0 {
			d = -d
		}
		if d < bestDiff {
			best = s
			bestDiff = d
		}
	}
	return best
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
	st := sh.settings
	sh.mu.RUnlock()

	lineNums := st.EffectiveEditorLineNumbers()
	diffLayout := st.EffectiveReviewDiffLayout()
	autoCollapse := st.EffectiveAutoCollapseDiffLines()

	renderSettingsHeading(tokens, sh.st("Editor & Files", "编辑器与文件"))
	renderSettingsRow(
		tokens,
		sh.st("Open Files sidebar items with system default app", "使用系统默认程序打开侧边栏文件"),
		sh.st("When off, clicking a file opens it in the built-in preview pane.", "关闭时，点击侧边栏文件会在内置预览面板中打开。"),
		func() {
			renderSettingsToggle(tokens, "Open Files sidebar items externally", st.OpenFilesExternally, func() {
				sh.toggleOpenFilesExternally()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Code editor line numbers", "代码编辑器行号"),
		sh.st("Controls line number display in the built-in file preview.", "控制内置代码预览区的行号显示模式。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Code editor line numbers selector",
				225,
				string(lineNums),
				[]settingsSelectOption{
					{value: string(config.LineNumbersAbsolute), label: sh.st("Absolute", "绝对行号")},
					{value: string(config.LineNumbersRelative), label: sh.st("Relative", "相对行号")},
					{value: string(config.LineNumbersOff), label: sh.st("Off", "隐藏")},
				},
				func(v string) { sh.setEditorLineNumbers(config.EditorLineNumbers(v)) },
			)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Word wrap in code preview", "代码预览默认自动换行"),
		sh.st("Soft-wrap long lines in the right-hand code preview pane.", "在右侧代码预览面板中默认启用长行自动换行。"),
		func() {
			renderSettingsToggle(tokens, "Word wrap in code preview", st.PreviewWordWrap, func() {
				sh.togglePreviewWordWrap()
			})
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Git Review", "Git 变更审查"))
	renderSettingsRow(
		tokens,
		sh.st("Word wrap in Git Review", "Git 审查默认自动换行"),
		sh.st("Soft-wrap long diff lines in the Git Review panel.", "在 Git 审查面板中默认启用差异行自动换行。"),
		func() {
			renderSettingsToggle(tokens, "Word wrap in Git Review", st.ReviewWordWrap, func() {
				sh.toggleReviewWordWrap()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Git Review diff layout", "Git 审查视图布局"),
		sh.st("Choose unified inline diff or side-by-side split diff.", "选择行内统一视图或左右分栏差异视图。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Git Review diff layout selector",
				225,
				string(diffLayout),
				[]settingsSelectOption{
					{value: string(config.DiffLayoutUnified), label: sh.st("Unified", "统一视图")},
					{value: string(config.DiffLayoutSplit), label: sh.st("Split", "左右分栏")},
				},
				func(v string) { sh.setReviewDiffLayout(config.DiffLayout(v)) },
			)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Auto-collapse diff above (lines)", "超过行数自动折叠 Diff"),
		sh.st("Collapse file diffs exceeding this line count (0 collapses every file).", "超过该行数的文件变更默认折叠（0 表示全部折叠）。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Auto-collapse diff selector",
				225,
				strconv.Itoa(autoCollapse),
				[]settingsSelectOption{
					{value: "0", label: sh.st("0 (Collapse all)", "0（全部折叠）")},
					{value: "250", label: "250"},
					{value: "500", label: "500"},
					{value: "1000", label: "1000"},
					{value: "2500", label: "2500"},
					{value: "5000", label: "5000"},
					{value: "10000", label: "10000"},
				},
				func(v string) {
					if nv, err := strconv.Atoi(v); err == nil {
						sh.setAutoCollapseDiffLines(nv)
					}
				},
			)
		},
	)
}

func (sh *Shell) renderSettingsFeaturesSection(tokens kit.Tokens) {
	p := tokens.Palette
	sh.mu.RLock()
	st := sh.settings
	sh.mu.RUnlock()

	scrollMul := st.EffectiveScrollMultiplier()
	scrollMiB := st.EffectiveScrollbackMiB()
	cwdMode := st.EffectiveWorkingDirMode()
	rightClick := st.EffectiveRightClickAction()
	clipPolicy := st.EffectiveClipboardPolicy()
	curShell := strings.ToLower(strings.TrimSpace(st.StartupShell))

	renderSettingsHeading(tokens, sh.st("General", "常规"))
	renderSettingsRow(
		tokens,
		sh.st("Restore tabs on startup", "启动时恢复上次标签页"),
		sh.st("Reopen previously saved tabs in dormant mode on launch.", "启动时按休眠态恢复上次会话保存的标签页布局。"),
		func() {
			renderSettingsToggle(tokens, "Restore tabs on startup", st.RestoreSessionEnabled(), func() {
				sh.toggleRestoreSessionOnStartup()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Lines scrolled by mouse wheel", "鼠标滚轮单次滚动行数"),
		sh.st("Scales discrete mouse-wheel scrolling speed across live terminals.", "实时调整终端鼠标滚轮单格滚动倍率。"),
		func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() { sh.adjustScrollMultiplier(-0.5) })
			kit.TabularText(
				fmt.Sprintf("%.1f", scrollMul),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() { sh.adjustScrollMultiplier(0.5) })
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Session", "会话"))
	renderSettingsRow(
		tokens,
		sh.st("Scrollback budget per terminal", "单终端回滚缓冲上限"),
		sh.st("Bounded within 256 MiB global LRU cap; applies to new and restored panes.", "受 256 MiB 全局 LRU 预算约束，应用于新建及恢复的终端窗格。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Scrollback budget selector",
				200,
				strconv.Itoa(scrollMiB),
				[]settingsSelectOption{
					{value: "1", label: "1 MiB"},
					{value: "2", label: "2 MiB"},
					{value: "4", label: "4 MiB"},
					{value: "8", label: "8 MiB"},
					{value: "16", label: "16 MiB"},
				},
				func(v string) {
					if mv, err := strconv.Atoi(v); err == nil {
						sh.setScrollbackMiB(mv)
					}
				},
			)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Default shell for new sessions", "新建会话默认 Shell"),
		sh.st("Select the startup shell for new local terminal tabs.", "选择新建本地标签页时启动的默认 Shell。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Default shell selector",
				260,
				curShell,
				sh.detectedStartupShellOptions(),
				func(v string) { sh.setStartupShell(v) },
			)
		},
	)
	if curShell == "custom" {
		renderSettingsRow(tokens, sh.st("Custom shell executable", "自定义 Shell 路径"), "", func() {
			renderSettingsTextInput(
				tokens,
				sh.settingsCustomShellInput,
				sh.st("Executable path", "可执行文件路径"),
				"Custom shell executable path",
				275,
			)
			sh.renderSettingsChoice(tokens, sh.st("Apply", "应用"), false, func() {
				sh.applyCustomShellPath(sh.settingsCustomShellInput.Peek())
			})
		})
	}
	renderSettingsRow(
		tokens,
		sh.st("Working directory for new sessions", "新建会话工作目录"),
		sh.st("Initial directory for newly opened tabs.", "新建标签页的初始工作目录策略。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Working directory selector",
				260,
				string(cwdMode),
				[]settingsSelectOption{
					{value: string(config.WorkingDirPrevious), label: sh.st("Previous session's directory", "沿用上次会话目录")},
					{value: string(config.WorkingDirHome), label: sh.st("Home directory", "用户主目录")},
					{value: string(config.WorkingDirCustom), label: sh.st("Custom directory", "自定义目录")},
				},
				func(v string) { sh.setWorkingDirMode(config.WorkingDirMode(v)) },
			)
		},
	)
	if cwdMode == config.WorkingDirCustom {
		renderSettingsRow(tokens, sh.st("Custom directory path", "自定义目录路径"), "", func() {
			renderSettingsTextInput(
				tokens,
				sh.settingsCustomCWDInput,
				sh.st("Directory path", "目录路径"),
				"Custom working directory path",
				275,
			)
			sh.renderSettingsChoice(tokens, sh.st("Apply", "应用"), false, func() {
				sh.applyCustomWorkingDir(sh.settingsCustomCWDInput.Peek())
			})
		})
	}
	renderSettingsRow(
		tokens,
		sh.st("Enable reopening of closed sessions", "允许重新打开已关闭标签页"),
		sh.st("Keep a bounded undo stack so recently closed tabs can be restored.", "维护有界撤销栈以支持恢复最近关闭的标签页。"),
		func() {
			renderSettingsToggle(tokens, "Enable reopening of closed sessions", st.UndoCloseTabEnabled(), func() {
				sh.toggleUndoCloseEnabled()
			})
		},
	)
	if st.UndoCloseTabEnabled() {
		renderSettingsRow(tokens, sh.st("Undo history depth", "可恢复标签数量上限"), "", func() {
			sh.renderSettingsChoice(tokens, "\u2212", false, func() { sh.adjustUndoCloseMax(-5) })
			kit.TabularText(
				fmt.Sprintf("%d", st.EffectiveUndoCloseMax()),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() { sh.adjustUndoCloseMax(5) })
		})
	}
	renderSettingsRow(
		tokens,
		sh.st("Shell integration", "Shell 集成"),
		sh.st("Emits OSC 7 working directory and OSC 133 prompt markers.", "启用 OSC 7 工作目录同步与 OSC 133 命令块标记。"),
		func() {
			renderSettingsToggle(tokens, "Shell integration", st.ShellIntegrationEnabled(), func() {
				sh.toggleShellIntegration()
			})
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Keys & Mouse", "按键与鼠标"))
	renderSettingsRow(
		tokens,
		sh.st("Option / Alt key is Meta", "将 Option / Alt 键作为 Meta"),
		sh.st("Send Esc/Meta prefix for Option/Alt combinations in terminal apps.", "在终端应用中将 Option/Alt 组合键发送为 Meta 前缀。"),
		func() {
			renderSettingsToggle(tokens, "Option/Alt as Meta", st.OptionAsAlt, func() {
				sh.toggleOptionAsAlt()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Middle-click to paste", "中键粘贴"),
		sh.st("Paste clipboard contents on middle mouse button click.", "点击鼠标中键时从剪贴板粘贴内容。"),
		func() {
			renderSettingsToggle(tokens, "Middle-click to paste", st.MiddleClickPasteEnabled(), func() {
				sh.toggleMiddleClickPaste()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Right-click action", "右键动作"),
		sh.st("Action performed on bare right-click in terminal (Shift+right-click opens menu).", "终端内直接右键执行的动作（Shift+右键仍可打开菜单）。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Right-click action selector",
				260,
				string(rightClick),
				[]settingsSelectOption{
					{value: string(config.RightClickContextMenu), label: sh.st("Open the context menu", "打开右键菜单")},
					{value: string(config.RightClickPaste), label: sh.st("Paste from the clipboard", "从剪贴板粘贴")},
					{value: string(config.RightClickCopyOrPaste), label: sh.st("Copy or paste", "有选中则复制，否则粘贴")},
					{value: string(config.RightClickCopy), label: sh.st("Copy selection", "复制选中内容")},
				},
				func(v string) { sh.setRightClickAction(config.RightClickAction(v)) },
			)
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("Terminal", "终端行为"))
	renderSettingsRow(
		tokens,
		sh.st("Copy on select", "选中即复制"),
		sh.st("Automatically copy highlighted terminal text to the system clipboard.", "高亮选中终端文本时自动复制到系统剪贴板。"),
		func() {
			renderSettingsToggle(tokens, "Copy on select", st.CopyOnSelectEnabled(), func() {
				sh.toggleCopyOnSelect()
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Clipboard access (OSC 52)", "剪贴板访问权限（OSC 52）"),
		sh.st("Control whether terminal programs may read or write the OS clipboard.", "控制终端程序是否可通过 OSC 52 读写系统剪贴板。"),
		func() {
			renderSettingsSelect(
				tokens,
				"Clipboard access selector",
				240,
				string(clipPolicy),
				[]settingsSelectOption{
					{value: string(config.ClipboardDeny), label: sh.st("Deny", "拒绝")},
					{value: string(config.ClipboardWriteOnly), label: sh.st("Write only", "仅写入")},
					{value: string(config.ClipboardReadWrite), label: sh.st("Read and write", "允许读写")},
				},
				func(v string) { sh.setClipboardPolicy(config.ClipboardPolicy(v)) },
			)
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Show process exit message", "显示进程退出提示"),
		sh.st("Render a dim status line when a foreground shell process exits.", "前台 Shell 进程退出时在终端末尾显示退出状态行。"),
		func() {
			renderSettingsToggle(tokens, "Show process exit message", st.ShowExitMessage, func() {
				sh.toggleShowExitMessage()
			})
		},
	)
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, sh.st("System", "系统与渲染"))
	backendOpts := []settingsSelectOption{
		{value: string(config.GraphicsBackendAuto), label: sh.st("Default (Auto)", "默认（自动）")},
		{value: string(config.GraphicsBackendCPU), label: sh.st("CPU Software (0 GPU VRAM)", "纯 CPU 软渲染（0 显存）")},
	}
	backendDesc := sh.st(
		"Choose automatic native GPU acceleration or CPU software rendering (0 GPU VRAM).",
		"选择系统原生 GPU 加速，或切换为纯 CPU 软渲染（0 显存占用）。",
	)
	currentBackend := st.EffectiveGraphicsBackend()
	if runtime.GOOS == "windows" {
		backendOpts = []settingsSelectOption{
			{value: string(config.GraphicsBackendAuto), label: sh.st("Direct3D 11 (Auto)", "Direct3D 11（自动）")},
			{value: string(config.GraphicsBackendD3D11LowPower), label: sh.st("Direct3D 11 (Low-Power / iGPU)", "Direct3D 11（低功耗 / 核显优先）")},
			{value: string(config.GraphicsBackendD3D11), label: sh.st("Direct3D 11 (Primary GPU)", "Direct3D 11（主显示器 GPU）")},
			{value: string(config.GraphicsBackendD3D11WARP), label: sh.st("Direct3D 11 (WARP Software)", "Direct3D 11（WARP 软光栅）")},
			{value: string(config.GraphicsBackendCPU), label: sh.st("CPU Software (0 GPU VRAM)", "纯 CPU 软渲染（0 显存）")},
		}
		backendDesc = sh.st(
			"Windows uses pure Direct3D 11 natively; choose WARP or CPU software to eliminate GPU driver memory.",
			"Windows 默认采用纯 Direct3D 11；选择 WARP 或纯 CPU 可免加载显卡驱动以大幅降低内存与 0 显存占用。",
		)
	} else if currentBackend != config.GraphicsBackendCPU {
		currentBackend = config.GraphicsBackendAuto
	}
	renderSettingsRow(
		tokens,
		sh.st("Graphics backend", "图形后端"),
		backendDesc,
		func() {
			renderSettingsSelect(
				tokens,
				"Graphics backend selector",
				300,
				string(currentBackend),
				backendOpts,
				func(v string) { sh.setGraphicsBackend(config.GraphicsBackend(v)) },
			)
		},
	)
	if runtime.GOOS == "windows" && st.EffectiveGraphicsBackend() == config.GraphicsBackendAuto {
		renderSettingsRow(
			tokens,
			sh.st("Prefer integrated (low-power) GPU", "优先使用核显（低功耗 GPU）"),
			sh.st(
				"Uses DXGI minimum-power adapter selection on multi-GPU systems (matches Rust 0.2.0).",
				"双显卡机器上通过 DXGI 优先选用低功耗核显，避免唤醒独显（对齐旧版 Rust）。",
			),
			func() {
				renderSettingsToggle(tokens, "Prefer integrated GPU", st.PreferLowPowerGPUEnabled(), func() {
					sh.togglePreferLowPowerGPU()
				})
			},
		)
	}
	if sh.settingsGraphicsChanged.Peek() {
		ui.Text(sh.st(
			"Graphics backend changes apply after restarting NeoWarp.",
			"图形后端修改将在重启 NeoWarp 后生效。",
		)).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(max(tokens.UIFont.Size-1, 12)),
			s.TextColor(kit.Color(p.Raw.Accent)),
			s.Padding(0, 0, 6, 0),
		)
	}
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
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	sh.mu.RLock()
	redactOn := sh.settings.SecretRedactionOn()
	customPatterns := append([]config.SecretPattern(nil), sh.settings.CustomSecretPatterns...)
	sh.mu.RUnlock()

	renderSettingsHeading(tokens, sh.st("Privacy & Governance", "隐私与安全治理"))
	renderSettingsRow(
		tokens,
		sh.st("Local-only telemetry", "仅本地运行（零遥测）"),
		sh.st(
			"NeoWarp ADE never uploads telemetry or shell history; crash reports stay local.",
			"NeoWarp ADE 永不上传遥测数据或命令历史，崩溃报告仅保存在本地。",
		),
		func() {
			kit.Badge(kit.BadgeProps{
				Tokens: tokens,
				Text:   sh.st("Always local", "始终本地"),
				Tone:   kit.BadgeAccent,
			})
		},
	)
	renderSettingsRow(
		tokens,
		sh.st("Secret redaction", "敏感信息自动脱敏"),
		sh.st(
			"Scrub credentials, tokens, and custom regex rules from diagnostics and crash reports.",
			"在诊断日志与崩溃报告中自动脱敏凭据、令牌及自定义正则匹配项。",
		),
		func() {
			renderSettingsToggle(tokens, "Secret redaction", redactOn, func() {
				sh.toggleSecretRedaction()
			})
		},
	)

	if !redactOn {
		return
	}

	renderSettingsDivider(tokens)
	renderSettingsHeading(tokens, sh.st("Custom secret redaction", "自定义脱敏正则"))
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Margin(4, 0, 6, 0)).Children(func() {
		renderSettingsTextInput(
			tokens,
			sh.settingsSecretNameInput,
			sh.st("Rule name", "规则名称"),
			"Secret rule name",
			175,
		)
		renderSettingsTextInput(
			tokens,
			sh.settingsSecretPatternInput,
			sh.st("Regex pattern (e.g. MY_SECRET_[0-9]+)", "正则表达式（例如 MY_SECRET_[0-9]+）"),
			"Secret regex pattern",
			320,
		)
		sh.renderSettingsChoice(tokens, sh.st("Add regex", "添加规则"), true, func() {
			err := sh.addCustomSecretPattern(
				sh.settingsSecretNameInput.Peek(),
				sh.settingsSecretPatternInput.Peek(),
			)
			if err != nil {
				sh.settingsSecretErr.Set(err.Error())
				return
			}
			sh.settingsSecretErr.Set("")
			sh.settingsSecretNameInput.Set("")
			sh.settingsSecretPatternInput.Set("")
		})
	})
	ui.Dynamic(func() {
		errMsg := sh.settingsSecretErr.Get()
		if errMsg != "" {
			ui.Text(errMsg).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(max(tokens.UIFont.Size-1, 10)),
				s.TextColor(kit.Color(p.Raw.ANSI.Normal.Red)),
			)
		}
	})

	if len(customPatterns) > 0 {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Margin(4, 0, 10, 0),
			s.Radius(rad),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.Background(kit.Color(p.Surface1)),
		).Children(func() {
			for i, pat := range customPatterns {
				idx := i
				rule := pat
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(6, 12),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(12),
					s.BorderWidth(0, 0, sep, 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text(rule.Name).Style(
							kit.ApplyUIFont(tokens.UIFont),
							s.TextColor(kit.Color(p.TextMain)),
							s.NoWrap(true),
						)
						ui.Text(rule.Pattern).Style(
							kit.ApplyTerminalFont(tokens.TerminalFont),
							s.FontSize(max(tokens.UIFont.Size-1, 10)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
					sh.renderSettingsChoice(tokens, sh.st("Remove", "移除"), false, func() {
						sh.removeCustomSecretPattern(idx)
					})
				})
			}
		})
	}

	existing := make(map[string]struct{}, len(customPatterns))
	for _, pat := range customPatterns {
		existing[pat.Pattern] = struct{}{}
	}
	var missing []config.SecretPattern
	for _, rec := range recommendedSecretPatterns {
		if _, ok := existing[rec.Pattern]; !ok {
			missing = append(missing, rec)
		}
	}
	if len(missing) > 0 {
		renderSettingsRow(
			tokens,
			sh.st("Recommended patterns", "推荐脱敏规则"),
			sh.st("Quickly add common API key and private key patterns.", "一键添加常见 API Key 与私钥脱敏规则。"),
			func() {
				sh.renderSettingsChoice(tokens, sh.st("Add all", "全部添加"), false, func() {
					sh.addRecommendedSecretPatterns()
				})
			},
		)
		for _, rec := range missing {
			rCopy := rec
			renderSettingsRow(tokens, rCopy.Name, rCopy.Pattern, func() {
				sh.renderSettingsChoice(tokens, "+", false, func() {
					_ = sh.addCustomSecretPattern(rCopy.Name, rCopy.Pattern)
				})
			})
		}
	}
}

func (sh *Shell) renderSettingsAboutSection(tokens kit.Tokens) {
	renderSettingsHeading(tokens, sh.st("About NeoWarp ADE", "关于 NeoWarp ADE"))
	renderSettingsRow(tokens, sh.st("Version", "版本"), sh.cfg.AppVersion, func() {
		ui.Dynamic(func() {
			lbl := sh.st("Copy version", "复制版本号")
			if sh.settingsAboutCopied.Get() {
				lbl = sh.st("Copied", "已复制")
			}
			sh.renderSettingsChoice(tokens, lbl, false, sh.copyVersionToClipboard)
		})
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
	renderSettingsRow(
		tokens,
		sh.st("Source code", "源码仓库"),
		"https://github.com/Rycen7822/NeoWarp",
		func() {
			sh.renderSettingsChoice(tokens, sh.st("NeoWarp source", "打开仓库"), false, func() {
				sh.openExternalURL("https://github.com/Rycen7822/NeoWarp")
			})
		},
	)
}

func (sh *Shell) detectedStartupShellOptions() []settingsSelectOption {
	opts := []settingsSelectOption{
		{value: "", label: sh.st("Default (auto-detect)", "默认（自动检测）")},
	}
	type cand struct {
		val   string
		bin   string
		label string
	}
	var cands []cand
	if runtime.GOOS == "windows" {
		cands = []cand{
			{val: "pwsh", bin: "pwsh", label: "PowerShell 7 (pwsh)"},
			{val: "powershell", bin: "powershell", label: "Windows PowerShell"},
			{val: "cmd", bin: "cmd.exe", label: "Command Prompt (cmd)"},
			{val: "bash", bin: "bash", label: "Bash"},
		}
	} else {
		cands = []cand{
			{val: "zsh", bin: "zsh", label: "Zsh"},
			{val: "bash", bin: "bash", label: "Bash"},
			{val: "fish", bin: "fish", label: "Fish"},
			{val: "pwsh", bin: "pwsh", label: "PowerShell (pwsh)"},
		}
	}
	for _, c := range cands {
		if _, err := exec.LookPath(c.bin); err == nil {
			opts = append(opts, settingsSelectOption{value: c.val, label: c.label})
		}
	}
	opts = append(opts, settingsSelectOption{value: "custom", label: sh.st("Custom", "自定义")})
	return opts
}

func renderSettingsHeading(tokens kit.Tokens, title string) {
	ui.Text(title).Style(
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(tokens.UIFont.Size+5),
		s.FontWeight(s.Bold),
		s.TextColor(kit.Color(tokens.Palette.TextMain)),
		s.Margin(8, 0, 6, 0),
		s.NoWrap(true),
	)
}

func renderSettingsDivider(tokens kit.Tokens) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(float32(tokens.Ruler.PanelSeparatorWidth)),
		s.Margin(10, 0),
		s.Background(kit.Color(tokens.Palette.Outline)),
	)
}

func renderSettingsRow(tokens kit.Tokens, title, subtitle string, control func()) {
	p := tokens.Palette

	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(8, 0),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(20),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			if subtitle != "" {
				ui.Text(subtitle).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(max(tokens.UIFont.Size-1, 12)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
		})
		if control != nil {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true), s.NoShrink(true)).Children(control)
		}
	})
}

func renderSettingsTextInput(
	tokens kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label string,
	width float32,
) {
	p := tokens.Palette
	r := tokens.Ruler
	ui.TextInput(sig).
		Placeholder(placeholder).
		Label(label).
		Style(
			s.Width(width),
			s.Height(36),
			s.Padding(0, 10),
			s.Radius(float32(r.ControlRadius)),
			kit.ApplyUIFont(tokens.UIFont),
			s.Background(kit.Color(p.Raw.Background)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.TextColor(kit.Color(p.TextMain)),
		)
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
		s.Width(48),
		s.Height(26),
		s.Padding(3),
		s.Align(s.Center),
		s.Justify(justify),
		s.Radius(13),
		s.Background(trackBg),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		ui.Box().Style(
			s.Size(20),
			s.Radius(10),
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
	const trackW float32 = 150
	fillW := max(trackW*frac, 5)
	row := ui.Row().Label("Window Opacity slider").Style(
		s.Width(trackW),
		s.Height(26),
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
			s.Height(4),
			s.Radius(2),
			s.Background(kit.Color(p.TextSub)),
		)
		ui.Box().Style(
			s.Size(16),
			s.Radius(8),
			s.Background(kit.Color(p.Raw.Foreground)),
			s.NoShrink(true),
		)
		ui.Box().Style(
			s.Grow(1),
			s.Height(4),
			s.Radius(2),
			s.Background(kit.Color(p.Outline)),
		)
	})
}

func renderSettingsRadio(tokens kit.Tokens, group, label string, selected bool, onClick func()) {
	p := tokens.Palette
	ringCol := kit.Color(p.TextSub)
	if selected {
		ringCol = kit.Color(p.Raw.Accent)
	}
	ui.ButtonBase().Label(group+" "+label).OnClick(onClick).Style(
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(6, 10),
		s.Radius(float32(tokens.Ruler.ControlRadius)),
		s.Background(s.Transparent),
		s.Hover(s.Background(kit.Color(p.Surface1))),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Size(20),
			s.Radius(10),
			s.BorderWidth(1.5),
			s.BorderColor(ringCol),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			if selected {
				ui.Box().Style(
					s.Size(10),
					s.Radius(5),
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
	fg := kit.Color(p.TextMain)
	if selected {
		bg = kit.Color(p.Surface2)
		border = kit.Color(p.Raw.Accent)
	}
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Height(36),
		s.Padding(0, 14),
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
	st := sh.mutateSettings(func(s *config.Settings) {
		s.SyncThemeWithOS = !s.SyncThemeWithOS
	})
	if st.SyncThemeWithOS {
		sh.syncThemeToOSNow()
	}
}

func (sh *Shell) toggleConfirmBeforeClosing() {
	sh.mutateSettings(func(s *config.Settings) {
		s.ConfirmBeforeClosing = !s.ConfirmBeforeClosing
	})
}

func (sh *Shell) toggleShellIntegration() {
	sh.mutateSettings(func(s *config.Settings) {
		next := !s.ShellIntegrationEnabled()
		s.ShellIntegration = &next
	})
}

func (sh *Shell) adjustWindowOpacity(delta int) {
	sh.mu.RLock()
	cur := clampWindowOpacity(sh.settings.WindowOpacity)
	sh.mu.RUnlock()
	sh.setWindowOpacity(cur + delta)
}

func (sh *Shell) setWindowOpacity(next int) {
	next = clampWindowOpacity(next)
	sh.mutateSettings(func(s *config.Settings) {
		s.WindowOpacity = next
	})
	sh.syncWindowAppearance()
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
