package settings

import (
	"fmt"
	"os/exec"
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

type navEntry struct {
	id         Section
	icon       string
	label      string
	labelZh    string
	keywords   string
	isUmbrella bool
	subLabel   string
	subLabelZh string
}

var navItems = []navEntry{
	{
		id:      SectionAppearance,
		icon:    icons.Settings,
		label:   "Appearance",
		labelZh: "外观",
		keywords: "language theme dark light campbell custom yaml json sync os window opacity backdrop zoom " +
			"motion animation reduced full custom size columns rows input warp shell ps1 prompt top bottom pane " +
			"dim inactive hover focus font interface monospace hack cascadia consolas weight size line height " +
			"contrast cursor bar block underline blink ligature ligatures tab indicator close button left right " +
			"placement padding 语言 主题 自定义 跟随系统 窗口 透明度 材质 缩放 动效 动画 减弱 完整 尺寸 行列 " +
			"输入 顶部 底部 窗格 变暗 悬停 聚焦 字体 字重 字号 行高 对比度 光标 闪烁 连字 标签 关闭 边距",
	},
	{
		id:         SectionCode,
		icon:       icons.CodeFile,
		label:      "Code",
		labelZh:    "代码",
		subLabel:   "Editor",
		subLabelZh: "编辑器与审查",
		isUmbrella: true,
		keywords: "code editor review files external default app line numbers absolute relative word wrap " +
			"diff unified split auto collapse lines 代码 编辑器 审查 外部 打开 行号 换行 差异 折叠",
	},
	{
		id:      SectionFeatures,
		icon:    icons.Terminal,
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
		id:      SectionKeybindings,
		icon:    icons.Swap,
		label:   "Keyboard shortcuts",
		labelZh: "快捷键",
		keywords: "keybinding hotkey chord edit conflict reset split tab find palette rich input " +
			"快捷键 编辑 冲突 重置 分屏 标签 查找 命令面板",
	},
	{
		id:      SectionADE,
		icon:    icons.Agent,
		label:   "ADE & Plugins",
		labelZh: "ADE 与插件",
		keywords: "ade plugins declarative views approvals research runtime deactivate " +
			"chat agent queue follow up width font scale bots daemon keep alive auto approve " +
			"插件 视图 审批 研究 停用 对话 聊天 智能体 队列 宽度 缩放 机器人 守护进程",
	},
	{
		id:      SectionPrivacy,
		icon:    icons.Check,
		label:   "Privacy",
		labelZh: "隐私",
		keywords: "telemetry local secret redaction regex custom pattern recommended crash " +
			"隐私 遥测 脱敏 正则 自定义 推荐 本地",
	},
	{
		id:      SectionAbout,
		icon:    icons.NeoWarp,
		label:   "About",
		labelZh: "关于",
		keywords: "version copy license agpl mit mygo ghostty source github " +
			"版本 复制 许可 源码",
	},
}

// ViewProps configures the native Settings view renderer.
type ViewProps struct {
	Tokens kit.Tokens
	State  *State
	Host   Host
}

type viewRenderer struct {
	state *State
	host  Host
	tr    *i18n.Translator
}

func (v viewRenderer) st(en, zh string) string {
	if v.tr != nil && v.tr.Locale() == config.LocaleZhCN {
		return zh
	}
	return en
}

// Render mounts the full native Settings page using tokens, state, and host callbacks.
func Render(props ViewProps) {
	if props.State == nil || props.Host == nil {
		return
	}
	tokens := props.Tokens
	v := viewRenderer{
		state: props.State,
		host:  props.Host,
		tr:    props.Host.Translator(),
	}
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)

	ui.Column().Role(ui.RoleRegion).Label("Settings").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
	).Children(func() {
		ui.Row().Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
		).Children(func() {
			ui.Column().Style(
				s.Width(228),
				s.Height(s.Fill),
				s.NoShrink(true),
				s.BorderWidth(0, sep, 0, 0),
				s.BorderColor(kit.Color(p.Outline)),
				s.Background(kit.Color(p.Surface1)),
			).Children(func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					s.Padding(14, 10, 8, 10),
					s.Gap(4),
				).Children(func() {
					renderSearchField(
						tokens,
						v.state.Search,
						v.st("Search settings...", "搜索设置..."),
						"Search settings",
						"Clear settings search",
						controlHeight,
						kit.Color(p.Surface2),
						s.Transparent,
						s.Margin(0, 0, 8, 0),
					)

					kit.MicroLabel(tokens, v.st("Settings", "设置"), s.Margin(2, 0, 4, 10))

					ui.Dynamic(func() {
						q := strings.ToLower(strings.TrimSpace(v.state.Search.Get()))
						slide := q == ""
						matched := 0
						ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
							for _, item := range navItems {
								displayLabel := v.st(item.label, item.labelZh)
								if q != "" &&
									!strings.Contains(strings.ToLower(item.label), q) &&
									!strings.Contains(strings.ToLower(item.labelZh), q) &&
									!strings.Contains(strings.ToLower(item.subLabel), q) &&
									!strings.Contains(strings.ToLower(item.subLabelZh), q) &&
									!strings.Contains(item.keywords, q) {
									continue
								}
								matched++
								sec := item.id
								navItem := item
								if navItem.isUmbrella {
									isExpanded := func() bool {
										return v.state.CodeExpanded.Get() || q != ""
									}
									isUmbrellaActive := func() bool {
										return v.state.Section.Get() == sec && !isExpanded()
									}
									activeBg, baseHover := navItemSurfaces(p, true)
									_, inactiveHover := navItemSurfaces(p, false)
									_ = baseHover
									ui.ButtonBase().Label(navItem.label).OnClick(func() {
										v.state.CodeExpanded.Set(!v.state.CodeExpanded.Peek() || v.state.Section.Peek() != sec)
										v.state.SelectSection(sec)
									}).Style(
										s.Position(s.Relative),
										s.Width(s.Fill),
										s.Height(controlHeight),
										s.Padding(0, 10, 0, 12),
										s.Align(s.Center),
										s.Justify(s.SpaceBetween),
										s.Gap(8),
										s.Radius(kit.RadiusSM),
										s.Background(s.Transparent),
										s.BorderWidth(0),
										s.Dynamic(func() s.Attr {
											if isUmbrellaActive() {
												return s.Hover(s.Background(s.Transparent))
											}
											return s.Hover(s.Background(inactiveHover))
										}),
										s.Pressed(s.Scale(0.985)),
										kit.ButtonPressMotion(),
										kit.FocusRingShadow(tokens),
										s.Cursor(s.CursorPointer),
									).Children(func() {
										ui.Show(isUmbrellaActive, func() {
											renderNavActiveBg(activeBg, slide)
											renderNavActiveBar(p, controlHeight, slide)
										})
										ui.Row().Style(s.Align(s.Center), s.Gap(9), s.Grow(1), s.MinWidth(0)).Children(func() {
											ui.Box().Style(
												s.NoShrink(true),
												s.Dynamic(func() s.Attr {
													if v.state.Section.Get() == sec {
														return s.TextColor(kit.Color(p.TextMain))
													}
													return s.TextColor(kit.Color(p.TextSub))
												}),
											).Children(func() {
												icons.Render(navItem.icon, kit.IconSizeControl)
											})
											ui.Text(displayLabel).Style(
												kit.ApplyUIFont(tokens.UIFont),
												s.FontSize(kit.CompactFontSize(tokens.UIFont)),
												s.NoWrap(true),
												s.Dynamic(func() s.Attr {
													if v.state.Section.Get() == sec {
														return s.Of(s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
													}
													return s.Of(s.FontWeight(s.Regular), s.TextColor(kit.Color(p.TextSub)))
												}),
											)
										})
										ui.Box().Style(
											s.TextColor(kit.Color(p.TextSub)),
											s.NoShrink(true),
											kit.ChevronMotion(),
											s.Dynamic(func() s.Attr {
												if isExpanded() {
													return s.Rotate(180)
												}
												return s.Rotate(0)
											}),
										).Children(func() {
											icons.Render(icons.ChevronDown, kit.IconSizeMicro)
										})
									})
									ui.Show(isExpanded, func() {
										ui.Box().Style(s.Width(s.Fill), kit.CollapseMotion()).Children(func() {
											renderNavButton(
												tokens,
												navItem.subLabel,
												v.st(navItem.subLabel, navItem.subLabelZh),
												"",
												func() bool { return v.state.Section.Get() == sec },
												slide,
												32,
												35,
												func() { v.state.SelectSection(sec) },
											)
										})
									})
									continue
								}
								renderNavButton(
									tokens,
									navItem.label,
									displayLabel,
									navItem.icon,
									func() bool { return v.state.Section.Get() == sec },
									slide,
									controlHeight,
									12,
									func() { v.state.SelectSection(sec) },
								)
							}
						})
						if matched == 0 {
							kit.EmptyState(kit.EmptyStateProps{
								Tokens:      tokens,
								Icon:        icons.Search,
								Title:       v.st("No matching settings", "无匹配设置"),
								ActionText:  v.st("Clear search", "清除搜索"),
								ActionLabel: "Clear settings search",
								OnAction:    func() { v.state.Search.Set("") },
								Centered:    true,
							})
						}
					})
				})

				ui.Box().Style(
					s.Width(s.Fill),
					s.Height(sep),
					s.Background(kit.Color(p.Outline)),
					s.NoShrink(true),
				)

				ui.Box().Style(
					s.Width(s.Fill),
					s.Padding(8, 10, 10, 10),
					s.NoShrink(true),
				).Children(func() {
					ui.ButtonBase().Label("Open settings file").OnClick(func() {
						v.host.OpenSettingsFile()
					}).Style(
						s.Width(s.Fill),
						s.Height(controlHeight),
						s.Padding(0, 10, 0, 12),
						s.Align(s.Center),
						s.Justify(s.Start),
						s.Gap(9),
						s.Radius(kit.RadiusSM),
						s.BorderWidth(0),
						s.Background(s.Transparent),
						s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
						s.Pressed(s.Scale(0.985)),
						kit.ButtonPressMotion(),
						kit.FocusRingShadow(tokens),
						s.Cursor(s.CursorPointer),
					).Children(func() {
						ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.FileCode, kit.IconSizeControl)
						})
						ui.Text(v.st("Open settings file", "打开配置文件")).Style(
							kit.ApplyUIFont(tokens.UIFont),
							s.FontSize(kit.CompactFontSize(tokens.UIFont)),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.TextSub)),
							s.NoWrap(true),
						)
					})
				})
			})

			ui.Column().TrackScroll(v.state.Scroll).Style(
				s.Grow(1),
				s.Height(s.Fill),
				s.MinWidth(0),
				s.Overflow(s.Scroll),
				s.Align(s.Center),
				s.Padding(28, 32, 48, 32),
			).Children(func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.MaxWidth(760),
					s.Gap(2),
				).Children(func() {
					ui.Dynamic(func() {
						sec := v.state.Section.Get()
						ui.Untrack(func() struct{} {
							ui.Column().Style(s.Width(s.Fill), s.Gap(2), kit.ContentFadeMotion()).Children(func() {
								switch sec {
								case SectionCode:
									v.renderCodeSection(tokens)
								case SectionFeatures:
									v.renderFeaturesSection(tokens)
								case SectionKeybindings:
									v.renderKeybindingsSection(tokens)
								case SectionADE:
									v.renderADESection(tokens)
								case SectionPrivacy:
									v.renderPrivacySection(tokens)
								case SectionAbout:
									v.renderAboutSection(tokens)
								default:
									v.renderAppearanceSection(tokens)
								}
							})
							return struct{}{}
						})
					})
				})
			})
		})
	})
}

func navItemSurfaces(p theme.DerivedPalette, active bool) (bg, hoverBg s.Color) {
	if !active {
		return s.Transparent, kit.Color(p.TextMain).Alpha(0.05)
	}
	alpha := float32(0.095)
	if p.Raw.IsLight {
		alpha = 0.08
	}
	wash := kit.Color(p.TextMain).Alpha(alpha)
	return wash, wash
}

type (
	settingsNavBgMatch  struct{}
	settingsNavBarMatch struct{}
)

func renderNavActiveBg(bg s.Color, slide bool) {
	ui.Box().IgnoreInput(true).Style(
		s.Position(s.Absolute),
		s.Insets(0),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		kit.SlideMotionIf(settingsNavBgMatch{}, slide),
	)
}

func renderNavActiveBar(p theme.DerivedPalette, itemHeight float32, slide bool) {
	const barH float32 = 16
	top := (itemHeight - barH) / 2
	ui.Box().IgnoreInput(true).Style(
		s.Position(s.Absolute),
		s.Left(0),
		s.Top(top),
		s.Width(2),
		s.Height(barH),
		s.Radius(0),
		s.Background(kit.AccentFill(p)),
		kit.SlideMotionIf(settingsNavBarMatch{}, slide),
	)
}

func renderNavButton(
	tokens kit.Tokens,
	a11yLabel, display, iconName string,
	isActive func() bool,
	slide bool,
	height, padLeft float32,
	onClick func(),
) {
	p := tokens.Palette
	activeBg, _ := navItemSurfaces(p, true)
	_, inactiveHover := navItemSurfaces(p, false)
	ui.ButtonBase().Label(a11yLabel).OnClick(onClick).Style(
		s.Position(s.Relative),
		s.Width(s.Fill),
		s.Height(height),
		s.Padding(0, 10, 0, padLeft),
		s.Align(s.Center),
		s.Justify(s.Start),
		s.Gap(9),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Dynamic(func() s.Attr {
			if isActive() {
				return s.Hover(s.Background(s.Transparent))
			}
			return s.Hover(s.Background(inactiveHover))
		}),
		s.Pressed(s.Scale(0.985)),
		kit.ButtonPressMotion(),
		kit.FocusRingShadow(tokens),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		ui.Show(isActive, func() {
			renderNavActiveBg(activeBg, slide)
			renderNavActiveBar(p, height, slide)
		})
		if iconName != "" {
			ui.Box().Style(
				s.NoShrink(true),
				s.Dynamic(func() s.Attr {
					if isActive() {
						return s.TextColor(kit.Color(p.TextMain))
					}
					return s.TextColor(kit.Color(p.TextSub))
				}),
			).Children(func() {
				icons.Render(iconName, kit.IconSizeControl)
			})
		}
		ui.Text(display).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(kit.CompactFontSize(tokens.UIFont)),
			s.NoWrap(true),
			s.Dynamic(func() s.Attr {
				if isActive() {
					return s.Of(s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
				}
				return s.Of(s.FontWeight(s.Regular), s.TextColor(kit.Color(p.TextSub)))
			}),
		)
	})
}

func renderSearchField(
	tokens kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label, clearLabel string,
	height float32,
	bg, borderCol s.Color,
	extra ...s.Attr,
) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	attrs := []s.Attr{
		s.Width(s.Fill),
		s.Height(height),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 8, 0, 10),
		s.Radius(kit.RadiusMD),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(borderCol),
		s.FocusWithin(s.BorderColor(kit.AccentFill(p))),
	}
	attrs = append(attrs, extra...)
	ui.Row().Style(attrs...).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Search, 15)
		})
		ui.TextInput(sig).
			Placeholder(placeholder).
			Label(label).
			FocusRing(false).
			Style(
				s.Grow(1),
				s.MinWidth(0),
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.TextColor(kit.Color(p.TextMain)),
			)
		ui.Show(func() bool { return sig.Get() != "" }, func() {
			ui.ButtonBase().Label(clearLabel).KeepFocus().OnClick(func() {
				sig.Set("")
			}).Style(
				s.Size(26),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(kit.RadiusSM),
				s.Background(s.Transparent),
				s.TextColor(kit.Color(p.TextSub)),
				s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
				s.Cursor(s.CursorPointer),
				s.NoShrink(true),
			).Children(func() {
				icons.Render(icons.Close, kit.IconSizeMicro)
			})
		})
	})
}

func (v viewRenderer) renderAppearanceSection(tokens kit.Tokens) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)

	snap := v.host.Snapshot()
	st := snap.Settings
	curThemeID := snap.ThemeID
	curThemeName := snap.ThemeName
	tf := snap.TerminalFont
	uf := snap.UIFont

	curOpacity := ClampWindowOpacity(st.WindowOpacity)
	curInputMode := st.EffectiveInputMode()
	curInputPos := st.EffectiveInputPosition()
	curCursor := st.EffectiveCursorType()
	curClosePos := st.EffectiveTabClosePosition()
	curTabPlace := st.EffectiveNewTabPlacement()
	curPadding := st.EffectiveTerminalPadding()

	renderPageEyebrow(tokens, v.st("Appearance", "外观"))
	renderFirstHeading(tokens, v.st("Language", "语言"))
	renderSelectRow(
		tokens,
		v.st("Interface language", "界面语言"),
		v.st("Changes apply immediately.", "修改后立即生效。"),
		"Interface language selector",
		240,
		string(st.Locale),
		[]selectOption{
			{value: string(config.LocaleEN), label: "English"},
			{value: string(config.LocaleZhCN), label: "简体中文"},
		},
		func(val string) { v.host.SetLocale(config.Locale(val)) },
	)
	renderDivider(tokens)

	themeOptions := make([]selectOption, 0, len(theme.Builtins()))
	for _, b := range theme.Builtins() {
		themeOptions = append(themeOptions, selectOption{value: b.ID, label: b.Name})
	}

	renderHeading(tokens, v.st("Themes", "主题"))
	renderToggleRow(
		tokens,
		v.st("Sync with OS", "跟随系统外观"),
		v.st("Automatically switch between light and dark themes when your system does.", "随系统明暗模式自动切换主题。"),
		"Sync with OS",
		st.SyncThemeWithOS,
		v.host.ToggleSyncThemeWithOS,
	)

	if st.SyncThemeWithOS {
		lightID := st.EffectiveLightTheme().ID
		darkID := st.EffectiveDarkTheme().ID
		renderSelectRow(
			tokens, v.st("Light theme", "浅色模式主题"), "", "Light theme selector", 260, lightID, themeOptions,
			func(id string) { v.host.SetLightTheme(config.ThemeRef{ID: id}) },
		)
		renderSelectRow(
			tokens, v.st("Dark theme", "深色模式主题"), "", "Dark theme selector", 260, darkID, themeOptions,
			func(id string) { v.host.SetDarkTheme(config.ThemeRef{ID: id}) },
		)
	} else {
		renderSelectRow(
			tokens, v.st("Theme", "主题预设"), "", "Theme selector", 260, curThemeID, themeOptions,
			func(id string) {
				v.state.ThemeErr.Set("")
				_ = v.host.SetTheme(config.ThemeRef{ID: id})
			},
		)
	}

	dirPreviewCol := theme.ForegroundColorWithMinimumContrast(p.Raw.Accent, p.Raw.Background, theme.MinContrastText)
	exePreviewCol := theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Red, p.Raw.Background, theme.MinContrastText)
	ui.ButtonBase().Label("Cycle theme").OnClick(func() {
		v.cycleBundledTheme(curThemeID)
	}).Style(
		s.Width(s.Fill),
		s.Padding(14, 16),
		s.Margin(6, 0, 10, 0),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(18),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
		s.Hover(s.Background(kit.Color(p.Surface2))),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(18), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Column().Style(
				s.Width(168),
				s.Height(76),
				s.Padding(8, 10),
				s.Gap(3),
				s.Radius(kit.RadiusSM),
				s.Background(kit.Color(p.Raw.Background)),
				s.NoShrink(true),
			).Children(func() {
				ui.Text("ls").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextMain)),
					s.NoWrap(true),
				)
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Text("dir").Style(
						kit.ApplyTerminalFont(tokens.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(dirPreviewCol)),
						s.NoWrap(true),
					)
					ui.Text("executable").Style(
						kit.ApplyTerminalFont(tokens.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(exePreviewCol)),
						s.NoWrap(true),
					)
					ui.Text("file").Style(
						kit.ApplyTerminalFont(tokens.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.NoWrap(true),
					)
				})
				ui.Spacer()
				ui.Box().Style(
					s.Width(2),
					s.Height(12),
					s.Background(kit.AccentFill(p)),
				)
			})

			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
				ui.Text(curThemeName).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
				)
				ui.Text(v.st("Current theme · Click to cycle", "当前主题 · 点击切换")).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		})

		ui.Row().Style(s.Align(s.Center), s.Gap(6), s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Swap, 15)
			ui.Text(v.st("Cycle", "切换")).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
			)
		})
	})

	v.renderInputApplyRow(
		tokens,
		v.st("Custom theme file", "自定义主题文件"),
		v.st("Load a NeoWarp JSON or YAML solid-color theme file.", "加载 NeoWarp JSON 或 YAML 纯色主题文件。"),
		v.st("Path to .yaml / .json theme", ".yaml / .json 主题路径"),
		"Custom theme file path",
		v.state.ThemePathInput,
		func(val string) { _ = v.host.ApplyCustomThemePath(val) },
	)
	renderDynamicError(tokens, v.state.ThemeErr)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Window", "窗口"))
	renderToggleRow(
		tokens,
		v.st("Confirm before closing", "关闭前确认"),
		"",
		"Confirm before closing",
		st.ConfirmBeforeClosing,
		v.host.ToggleConfirmBeforeClosing,
	)
	renderToggleRow(
		tokens,
		v.st("Open new windows with custom size", "使用自定义尺寸打开新窗口"),
		v.st("Override saved window bounds with fixed character grid dimensions.", "以固定终端行列数代替上次窗口尺寸。"),
		"Open new windows with custom size",
		st.OpenWindowsAtCustomSize,
		v.host.ToggleOpenWindowsAtCustomSize,
	)
	if st.OpenWindowsAtCustomSize {
		renderRow(tokens, v.st("Columns", "初始列数"), "", func() {
			renderStepper(
				tokens,
				"columns",
				fmt.Sprintf("%d", st.EffectiveCustomWindowCols()),
				func() { v.host.AdjustCustomWindowCols(-10) },
				func() { v.host.AdjustCustomWindowCols(10) },
			)
		})
		renderRow(tokens, v.st("Rows", "初始行数"), "", func() {
			renderStepper(
				tokens,
				"rows",
				fmt.Sprintf("%d", st.EffectiveCustomWindowRows()),
				func() { v.host.AdjustCustomWindowRows(-5) },
				func() { v.host.AdjustCustomWindowRows(5) },
			)
		})
	}
	renderRow(tokens, fmt.Sprintf("%s: %d%%", v.st("Window Opacity", "窗口不透明度"), curOpacity), "", func() {
		renderSquareIconButton(tokens, "Decrease window opacity", icons.Minus, func() {
			v.host.AdjustWindowOpacity(-5)
		})
		renderSlider(
			tokens,
			curOpacity,
			float32(curOpacity-50)/50.0,
			func(frac float32) {
				step := int(frac*10+0.5)*5 + 50
				v.host.SetWindowOpacity(step)
			},
			func(delta int) {
				v.host.AdjustWindowOpacity(delta)
			},
		)
		renderSquareIconButton(tokens, "Increase window opacity", icons.Plus, func() {
			v.host.AdjustWindowOpacity(5)
		})
	})
	backdropVal := "none"
	backdropSub := v.st("Backdrop is not visible at opacity 100%", "100% 不透明度下材质不可见")
	if curOpacity < 100 {
		backdropVal = "translucent"
		backdropSub = v.st("Window translucency active via OS layered alpha.", "已通过系统窗口透明度启用半透明显示。")
	}
	renderSelectRow(
		tokens,
		v.st("Window backdrop", "窗口材质"),
		backdropSub,
		"Window backdrop selector",
		240,
		backdropVal,
		[]selectOption{
			{value: "none", label: v.st("No material", "无材质")},
			{value: "translucent", label: v.st("Translucent", "半透明")},
		},
		func(val string) {
			if val == "none" {
				v.host.SetWindowOpacity(100)
			} else {
				v.host.SetWindowOpacity(90)
			}
		},
	)
	renderSelectRow(
		tokens,
		v.st("Motion", "界面动效"),
		v.st("Control interface animations or follow the OS setting.", "控制界面动效，或默认跟随系统设置。"),
		"Motion mode selector",
		240,
		string(st.EffectiveMotionMode()),
		[]selectOption{
			{value: string(config.MotionModeSystem), label: v.st("Follow system", "跟随系统")},
			{value: string(config.MotionModeFull), label: v.st("Full", "完整")},
			{value: string(config.MotionModeReduced), label: v.st("Reduced", "减弱")},
		},
		func(val string) {
			v.host.SetMotionMode(config.MotionMode(val))
		},
	)
	zoomStops := []int{50, 60, 70, 80, 90, 100, 110, 125, 150, 175, 200, 225, 250, 300, 350}
	curZoomPct := nearestZoomPercent(st.EffectiveUIZoom(), zoomStops)
	zoomOpts := make([]selectOption, 0, len(zoomStops))
	for _, z := range zoomStops {
		zoomOpts = append(zoomOpts, selectOption{
			value: strconv.Itoa(z),
			label: fmt.Sprintf("%d%%", z),
		})
	}
	renderRow(
		tokens,
		v.st("Zoom", "页面缩放"),
		v.st("Scales the entire interface (layout, buttons, icons, and text) across all windows.", "等比缩放整个界面（页面布局、按钮、图标与文字），默认 100%。"),
		func() {
			renderSelect(tokens, "Zoom selector", 116, strconv.Itoa(curZoomPct), zoomOpts, intSelectHandler(v.host.SetUIZoomPercent))
			renderChoice(tokens, v.st("Reset to default", "恢复默认"), false, v.host.ResetUIZoom)
		},
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Input", "输入"))
	renderRow(
		tokens,
		v.st("Input type", "输入模式"),
		v.st("Warp bottom prompt and editor dock, or classic inline Shell (PS1).", "Warp 底部提示与输入框，或传统行内 Shell (PS1) 模式。"),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Input type",
				Selected: string(curInputMode),
				Options: []kit.SegmentedOption{
					{ID: string(config.InputModeWarp), Label: "Warp", A11y: "Input type Warp"},
					{ID: string(config.InputModeShell), Label: "Shell (PS1)", A11y: "Input type Shell (PS1)"},
				},
				OnSelect: func(id string) {
					v.host.SetInputMode(config.InputMode(id))
				},
			})
		},
	)
	renderInputPreview(tokens, curInputMode)
	renderSelectRow(
		tokens,
		v.st("Input position", "输入框位置"),
		v.st("Place the Warp input dock at the bottom or top of each pane.", "将 Warp 输入框固定在终端窗格底部或顶部。"),
		"Input position selector",
		260,
		string(curInputPos),
		[]selectOption{
			{value: string(config.InputPositionBottom), label: v.st("Pin to the bottom (Warp mode)", "固定在底部（Warp 模式）")},
			{value: string(config.InputPositionTop), label: v.st("Pin to the top (Reverse mode)", "固定在顶部（反向模式）")},
		},
		func(val string) { v.host.SetInputPosition(config.InputPosition(val)) },
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Panes", "窗格"))
	renderToggleRow(
		tokens,
		v.st("Dim inactive panes", "暗化非活动窗格"),
		v.st("Visually dim unfocused split panes.", "在多窗格分屏时视觉暗化非活动窗格。"),
		"Dim inactive panes",
		st.DimInactivePanesEnabled(),
		v.host.ToggleDimInactivePanes,
	)
	renderToggleRow(
		tokens,
		v.st("Focus follows mouse", "焦点跟随鼠标"),
		v.st("Focus split panes automatically when hovering over them.", "鼠标悬停到分屏窗格上时自动切换焦点。"),
		"Focus follows mouse",
		st.FocusFollowsMouse,
		v.host.ToggleFocusFollowsMouse,
	)
	renderDivider(tokens)

	sysDefaultFontLabel := v.st("System default", "系统默认")
	curUIFontLabel := strings.TrimSpace(st.UIFont.Family)
	if curUIFontLabel == "" {
		curUIFontLabel = sysDefaultFontLabel
	}
	defaultTermFontLabel := fmt.Sprintf("%s (%s)", config.DefaultTerminalFontFamily, v.st("default", "默认"))
	curTermFontLabel := strings.TrimSpace(tf.Family)
	if curTermFontLabel == "" || strings.EqualFold(curTermFontLabel, config.DefaultTerminalFontFamily) {
		curTermFontLabel = defaultTermFontLabel
	}

	renderHeading(tokens, v.st("Text", "文本与字体"))
	renderRow(
		tokens,
		v.st("Interface font", "界面字体"),
		v.st("Applies to menus, settings, and sidebars independently of terminal font.", "独立于终端字体，应用于菜单、设置与侧边栏（支持输入搜索本机全部字体）。"),
		func() {
			renderFontCombobox(
				tokens,
				"Interface font",
				v.st("No matching fonts", "无匹配字体"),
				240,
				curUIFontLabel,
				func() []string {
					all := v.host.AvailableFontFamilies(false)
					out := make([]string, 0, len(all)+1)
					out = append(out, sysDefaultFontLabel)
					out = append(out, all...)
					return out
				},
				func(chosen string) {
					if chosen == sysDefaultFontLabel {
						v.host.SetUIFontFamily("")
						return
					}
					v.host.SetUIFontFamily(chosen)
				},
			)
			renderStepper(
				tokens,
				"interface font size",
				fmt.Sprintf("%.0fpx", uf.Size),
				func() { v.host.AdjustUIFontSize(-1) },
				func() { v.host.AdjustUIFontSize(1) },
			)
		},
	)
	renderRow(
		tokens,
		v.st("Terminal font", "终端等宽字体"),
		v.st("Search and pick from all installed monospace or system fonts.", "支持从本机已安装的全部等宽字体或系统字体中搜索选择。"),
		func() {
			ui.Dynamic(func() {
				showAll := v.state.ShowAllTermFonts.Get()
				ui.Untrack(func() struct{} {
					renderFontCombobox(
						tokens,
						"Terminal font",
						v.st("No matching fonts", "无匹配字体"),
						240,
						curTermFontLabel,
						func() []string {
							list := v.host.AvailableFontFamilies(!showAll)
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
								v.host.SetTerminalFontFamily(config.DefaultTerminalFontFamily)
								return
							}
							v.host.SetTerminalFontFamily(chosen)
						},
					)
					return struct{}{}
				})
			})
		},
	)
	ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Margin(0, 0, 4, 0)).Children(func() {
		ui.Dynamic(func() {
			checked := v.state.ShowAllTermFonts.Get()
			ui.Untrack(func() struct{} {
				renderCheckbox(
					tokens,
					v.st("View all available system fonts", "显示所有系统字体"),
					checked,
					func() { v.state.ShowAllTermFonts.Set(!checked) },
				)
				return struct{}{}
			})
		})
	})
	renderSelectRow(
		tokens,
		v.st("Font weight", "终端字重"),
		v.st("Controls monospace stroke weight in terminals.", "调整终端等宽字体粗细。"),
		"Font weight selector",
		240,
		strconv.Itoa(tf.Weight),
		[]selectOption{
			{value: "400", label: v.st("Normal", "常规")},
			{value: "500", label: v.st("Medium", "中等")},
			{value: "600", label: v.st("SemiBold", "半粗")},
			{value: "700", label: v.st("Bold", "粗体")},
		},
		intSelectHandler(v.host.SetTerminalFontWeight),
	)
	renderRow(
		tokens,
		v.st("Font size (px)", "终端字号 (px)"),
		fmt.Sprintf(v.st("Current: %.0f px (live terminals & previews).", "当前：%.0f px（实时作用于终端与代码预览）。"), tf.Size),
		func() {
			renderStepper(
				tokens,
				"terminal font size",
				fmt.Sprintf("%.0fpx", tf.Size),
				func() { v.host.AdjustTerminalFontSize(-1) },
				func() { v.host.AdjustTerminalFontSize(1) },
			)
			renderChoice(tokens, v.st("Reset to default", "恢复默认"), false, v.host.ResetTerminalFontSize)
		},
	)
	renderRow(
		tokens,
		v.st("Line height", "行高"),
		v.st("Multiplier applied to terminal and input line spacing.", "终端与命令输入框的行高倍率。"),
		func() {
			renderStepper(
				tokens,
				"line height",
				fmt.Sprintf("%.1f", tf.LineHeight),
				func() { v.host.AdjustTerminalLineHeight(-0.1) },
				func() { v.host.AdjustTerminalLineHeight(0.1) },
			)
			renderChoice(tokens, v.st("Reset to default", "恢复默认"), false, v.host.ResetTerminalLineHeight)
		},
	)
	contrastVal := "0"
	if st.MinimumContrast >= 6.0 {
		contrastVal = "7"
	} else if st.MinimumContrast >= 4.0 {
		contrastVal = "4.5"
	}
	renderSelectRow(
		tokens,
		v.st("Enforce minimum contrast", "强制最小对比度"),
		v.st("Automatically adjusts low-contrast terminal text against background (WCAG).", "按 WCAG 对比度自动提亮或压暗低对比度终端文字。"),
		"Enforce minimum contrast selector",
		240,
		contrastVal,
		[]selectOption{
			{value: "0", label: v.st("Never", "关闭")},
			{value: "4.5", label: v.st("Standard (AA 4.5:1)", "标准（AA 4.5:1）")},
			{value: "7", label: v.st("High (AAA 7.0:1)", "高对比度（AAA 7.0:1）")},
		},
		func(val string) {
			switch val {
			case "4.5":
				v.host.SetMinimumContrast(4.5)
			case "7":
				v.host.SetMinimumContrast(7.0)
			default:
				v.host.SetMinimumContrast(0)
			}
		},
	)
	renderToggleRow(
		tokens,
		v.st("Enable font ligatures", "启用终端字体连字"),
		v.st(
			"Render programming ligatures such as -> and != (disable for fastest ASCII terminal output).",
			"启用 ->、!= 等编程连字；关闭时纯 ASCII 终端输出走零分配直查快路径。",
		),
		"Enable font ligatures",
		st.TerminalFontLigaturesEnabled(),
		v.host.ToggleTerminalFontLigatures,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Cursor", "光标"))
	renderRow(
		tokens,
		v.st("Cursor type", "光标样式"),
		v.st("Applied to new terminal sessions (programs may still override via DECSCUSR).", "应用于新建终端会话（全屏程序仍可通过控制序列切换）。"),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Cursor type",
				Selected: string(curCursor),
				Options: []kit.SegmentedOption{
					{ID: string(config.CursorBar), Label: v.st("Bar", "竖线"), A11y: "Cursor type Bar"},
					{ID: string(config.CursorBlock), Label: v.st("Block", "方块"), A11y: "Cursor type Block"},
					{ID: string(config.CursorUnderline), Label: v.st("Underline", "下划线"), A11y: "Cursor type Underline"},
				},
				OnSelect: func(id string) {
					v.host.SetCursorType(config.CursorStyle(id))
				},
			})
		},
	)
	renderToggleRow(
		tokens,
		v.st("Blinking cursor", "光标闪烁"),
		v.st("Enable cursor blinking by default in new sessions.", "新建终端会话默认启用光标闪烁。"),
		"Blinking cursor",
		st.CursorBlinkEnabled(),
		v.host.ToggleCursorBlink,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Tabs & Padding", "标签页与内边距"))
	renderToggleRow(
		tokens,
		v.st("Show tab indicators", "显示标签状态指示"),
		v.st("Display status dots on tabs when activity is pending.", "在标签上显示运行/活动状态圆点。"),
		"Show tab indicators",
		st.ShowTabIndicatorsEnabled(),
		v.host.ToggleShowTabIndicators,
	)
	renderRow(
		tokens,
		v.st("Tab close button position", "标签关闭按钮位置"),
		v.st("Place the tab close icon on the right or left edge.", "将标签关闭按钮放在右侧或左侧。"),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Tab close button position",
				Selected: string(curClosePos),
				Options: []kit.SegmentedOption{
					{ID: string(config.TabCloseRight), Label: v.st("Right", "右侧"), A11y: "Tab close button Right"},
					{ID: string(config.TabCloseLeft), Label: v.st("Left", "左侧"), A11y: "Tab close button Left"},
				},
				OnSelect: func(id string) {
					v.host.SetTabClosePosition(config.TabClosePosition(id))
				},
			})
		},
	)
	renderSelectRow(
		tokens,
		v.st("New tab placement", "新建标签页位置"),
		v.st("Insert new tabs at the end or immediately after the active tab.", "新建标签页插入到末尾或当前标签右侧。"),
		"New tab placement selector",
		240,
		string(curTabPlace),
		[]selectOption{
			{value: string(config.NewTabAfterAll), label: v.st("After all tabs", "所有标签之后")},
			{value: string(config.NewTabAfterCurrent), label: v.st("After current tab", "当前标签之后")},
		},
		func(val string) { v.host.SetNewTabPlacement(config.NewTabPlacement(val)) },
	)
	renderSelectRow(
		tokens,
		v.st("Terminal padding", "终端内边距"),
		v.st("Viewport padding around each terminal grid.", "终端画面四周的内边距（DIPs）。"),
		"Terminal padding selector",
		240,
		strconv.Itoa(curPadding),
		[]selectOption{
			{value: "0", label: v.st("0 px (None)", "0 px（无边距）")},
			{value: "4", label: v.st("4 px (Compact)", "4 px（紧凑）")},
			{value: "6", label: v.st("6 px (Default)", "6 px（默认）")},
			{value: "12", label: v.st("12 px (Comfortable)", "12 px（宽松）")},
			{value: "16", label: v.st("16 px (Spacious)", "16 px（加宽）")},
		},
		intSelectHandler(v.host.SetTerminalPadding),
	)
}

func nearestZoomPercent(actual int, stops []int) int {
	best := stops[0]
	bestDiff := actual - best
	if bestDiff < 0 {
		bestDiff = -bestDiff
	}
	for _, stop := range stops[1:] {
		d := actual - stop
		if d < 0 {
			d = -d
		}
		if d < bestDiff {
			best = stop
			bestDiff = d
		}
	}
	return best
}

func (v viewRenderer) cycleBundledTheme(currentID string) {
	switch currentID {
	case theme.CampbellThemeID:
		_ = v.host.SetTheme(config.ThemeRef{ID: theme.DarkThemeID})
	case theme.DarkThemeID:
		_ = v.host.SetTheme(config.ThemeRef{ID: theme.LightThemeID})
	default:
		_ = v.host.SetTheme(config.ThemeRef{ID: theme.CampbellThemeID})
	}
}

func (v viewRenderer) renderCodeSection(tokens kit.Tokens) {
	st := v.host.Snapshot().Settings

	lineNums := st.EffectiveEditorLineNumbers()
	diffLayout := st.EffectiveReviewDiffLayout()
	autoCollapse := st.EffectiveAutoCollapseDiffLines()

	renderPageEyebrow(tokens, v.st("Code", "代码"))
	renderFirstHeading(tokens, v.st("Editor & Files", "编辑器与文件"))
	renderToggleRow(
		tokens,
		v.st("Open Files sidebar items with system default app", "使用系统默认程序打开侧边栏文件"),
		v.st("When off, clicking a file opens it in the built-in preview pane.", "关闭时，点击侧边栏文件会在内置预览面板中打开。"),
		"Open Files sidebar items externally",
		st.OpenFilesExternally,
		v.host.ToggleOpenFilesExternally,
	)
	renderRow(
		tokens,
		v.st("Code editor line numbers", "代码编辑器行号"),
		v.st("Controls line number display in the built-in file preview.", "控制内置代码预览区的行号显示模式。"),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Code editor line numbers",
				Selected: string(lineNums),
				Options: []kit.SegmentedOption{
					{ID: string(config.LineNumbersAbsolute), Label: v.st("Absolute", "绝对行号"), A11y: "Line numbers Absolute"},
					{ID: string(config.LineNumbersRelative), Label: v.st("Relative", "相对行号"), A11y: "Line numbers Relative"},
					{ID: string(config.LineNumbersOff), Label: v.st("Off", "隐藏"), A11y: "Line numbers Off"},
				},
				OnSelect: func(id string) {
					v.host.SetEditorLineNumbers(config.EditorLineNumbers(id))
				},
			})
		},
	)
	renderToggleRow(
		tokens,
		v.st("Word wrap in code preview", "代码预览默认自动换行"),
		v.st("Soft-wrap long lines in the right-hand code preview pane.", "在右侧代码预览面板中默认启用长行自动换行。"),
		"Word wrap in code preview",
		st.PreviewWordWrap,
		v.host.TogglePreviewWordWrap,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Git Review", "Git 变更审查"))
	renderToggleRow(
		tokens,
		v.st("Word wrap in Git Review", "Git 审查默认自动换行"),
		v.st("Soft-wrap long diff lines in the Git Review panel.", "在 Git 审查面板中默认启用差异行自动换行。"),
		"Word wrap in Git Review",
		st.ReviewWordWrap,
		v.host.ToggleReviewWordWrap,
	)
	renderRow(
		tokens,
		v.st("Git Review diff layout", "Git 审查视图布局"),
		v.st("Choose unified inline diff or side-by-side split diff.", "选择行内统一视图或左右分栏差异视图。"),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Git Review diff layout",
				Selected: string(diffLayout),
				Options: []kit.SegmentedOption{
					{ID: string(config.DiffLayoutUnified), Label: v.st("Unified", "统一视图"), A11y: "Diff layout Unified"},
					{ID: string(config.DiffLayoutSplit), Label: v.st("Split", "左右分栏"), A11y: "Diff layout Split"},
				},
				OnSelect: func(id string) {
					v.host.SetReviewDiffLayout(config.DiffLayout(id))
				},
			})
		},
	)
	renderSelectRow(
		tokens,
		v.st("Auto-collapse diff above (lines)", "超过行数自动折叠 Diff"),
		v.st("Collapse file diffs exceeding this line count (0 collapses every file).", "超过该行数的文件变更默认折叠（0 表示全部折叠）。"),
		"Auto-collapse diff selector",
		240,
		strconv.Itoa(autoCollapse),
		[]selectOption{
			{value: "0", label: v.st("0 (Collapse all)", "0（全部折叠）")},
			{value: "250", label: "250"},
			{value: "500", label: "500"},
			{value: "1000", label: "1000"},
			{value: "2500", label: "2500"},
			{value: "5000", label: "5000"},
			{value: "10000", label: "10000"},
		},
		intSelectHandler(v.host.SetAutoCollapseDiffLines),
	)
}

func (v viewRenderer) renderFeaturesSection(tokens kit.Tokens) {
	p := tokens.Palette
	st := v.host.Snapshot().Settings

	scrollMul := st.EffectiveScrollMultiplier()
	scrollMiB := st.EffectiveScrollbackMiB()
	cwdMode := st.EffectiveWorkingDirMode()
	rightClick := st.EffectiveRightClickAction()
	clipPolicy := st.EffectiveClipboardPolicy()
	curShell := strings.ToLower(strings.TrimSpace(st.StartupShell))

	renderPageEyebrow(tokens, v.st("Features", "功能"))
	renderFirstHeading(tokens, v.st("General", "常规"))
	renderToggleRow(
		tokens,
		v.st("Restore tabs on startup", "启动时恢复上次标签页"),
		v.st("Reopen tabs from your previous session when launching NeoWarp.", "启动时自动恢复上次会话保存的标签页布局。"),
		"Restore tabs on startup",
		st.RestoreSessionEnabled(),
		v.host.ToggleRestoreSessionOnStartup,
	)
	renderRow(
		tokens,
		v.st("Lines scrolled by mouse wheel", "鼠标滚轮单次滚动行数"),
		v.st("Scales discrete mouse-wheel scrolling speed across live terminals.", "实时调整终端鼠标滚轮单格滚动倍率。"),
		func() {
			renderStepper(
				tokens,
				"scroll multiplier",
				fmt.Sprintf("%.1f", scrollMul),
				func() { v.host.AdjustScrollMultiplier(-0.5) },
				func() { v.host.AdjustScrollMultiplier(0.5) },
			)
		},
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Session", "会话"))
	renderSelectRow(
		tokens,
		v.st("Scrollback budget per terminal", "单终端回滚缓冲上限"),
		v.st("Memory limit per terminal (up to 256 MiB shared across all panes).", "单个终端的回滚内存上限（所有窗格共享 256 MiB 上限）。"),
		"Scrollback budget selector",
		260,
		strconv.Itoa(scrollMiB),
		[]selectOption{
			{value: "1", label: "1 MiB"},
			{value: "2", label: "2 MiB"},
			{value: "4", label: "4 MiB"},
			{value: "8", label: "8 MiB"},
			{value: "16", label: "16 MiB"},
		},
		intSelectHandler(v.host.SetScrollbackMiB),
	)
	renderSelectRow(
		tokens,
		v.st("Default shell for new sessions", "新建会话默认 Shell"),
		v.st("Select the startup shell for new local terminal tabs.", "选择新建本地标签页时启动的默认 Shell。"),
		"Default shell selector",
		260,
		curShell,
		v.detectedStartupShellOptions(),
		v.host.SetStartupShell,
	)
	if curShell == "custom" {
		v.renderInputApplyRow(
			tokens,
			v.st("Custom shell executable", "自定义 Shell 路径"),
			"",
			v.st("Executable path", "可执行文件路径"),
			"Custom shell executable path",
			v.state.CustomShellInput,
			v.host.ApplyCustomShellPath,
		)
	}
	renderSelectRow(
		tokens,
		v.st("Working directory for new sessions", "新建会话工作目录"),
		v.st("Initial directory for newly opened tabs.", "新建标签页的初始工作目录策略。"),
		"Working directory selector",
		260,
		string(cwdMode),
		[]selectOption{
			{value: string(config.WorkingDirPrevious), label: v.st("Previous session's directory", "沿用上次会话目录")},
			{value: string(config.WorkingDirHome), label: v.st("Home directory", "用户主目录")},
			{value: string(config.WorkingDirCustom), label: v.st("Custom directory", "自定义目录")},
		},
		func(val string) { v.host.SetWorkingDirMode(config.WorkingDirMode(val)) },
	)
	if cwdMode == config.WorkingDirCustom {
		v.renderInputApplyRow(
			tokens,
			v.st("Custom directory path", "自定义目录路径"),
			"",
			v.st("Directory path", "目录路径"),
			"Custom working directory path",
			v.state.CustomCWDInput,
			v.host.ApplyCustomWorkingDir,
		)
	}
	renderToggleRow(
		tokens,
		v.st("Enable reopening of closed sessions", "允许重新打开已关闭标签页"),
		v.st("Remember recently closed tabs so they can be reopened.", "记住最近关闭的标签页，以便随时重新打开。"),
		"Enable reopening of closed sessions",
		st.UndoCloseTabEnabled(),
		v.host.ToggleUndoCloseEnabled,
	)
	if st.UndoCloseTabEnabled() {
		renderRow(tokens, v.st("Undo history depth", "可恢复标签数量上限"), "", func() {
			renderStepper(
				tokens,
				"undo history depth",
				fmt.Sprintf("%d", st.EffectiveUndoCloseMax()),
				func() { v.host.AdjustUndoCloseMax(-5) },
				func() { v.host.AdjustUndoCloseMax(5) },
			)
		})
	}
	renderToggleRow(
		tokens,
		v.st("Shell integration", "Shell 集成"),
		v.st("Automatically track the current directory and command blocks.", "自动同步当前工作目录与命令块边界。"),
		"Shell integration",
		st.ShellIntegrationEnabled(),
		v.host.ToggleShellIntegration,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Keys & Mouse", "按键与鼠标"))
	renderToggleRow(
		tokens,
		v.st("Option / Alt key is Meta", "将 Option / Alt 键作为 Meta"),
		v.st("Send Esc/Meta prefix for Option/Alt combinations in terminal apps.", "在终端应用中将 Option/Alt 组合键发送为 Meta 前缀。"),
		"Option/Alt as Meta",
		st.OptionAsAlt,
		v.host.ToggleOptionAsAlt,
	)
	renderToggleRow(
		tokens,
		v.st("Middle-click to paste", "中键粘贴"),
		v.st("Paste clipboard contents on middle mouse button click.", "点击鼠标中键时从剪贴板粘贴内容。"),
		"Middle-click to paste",
		st.MiddleClickPasteEnabled(),
		v.host.ToggleMiddleClickPaste,
	)
	renderSelectRow(
		tokens,
		v.st("Right-click action", "右键动作"),
		v.st("Action performed on bare right-click in terminal (Shift+right-click opens menu).", "终端内直接右键执行的动作（Shift+右键仍可打开菜单）。"),
		"Right-click action selector",
		260,
		string(rightClick),
		[]selectOption{
			{value: string(config.RightClickContextMenu), label: v.st("Open the context menu", "打开右键菜单")},
			{value: string(config.RightClickPaste), label: v.st("Paste from the clipboard", "从剪贴板粘贴")},
			{value: string(config.RightClickCopyOrPaste), label: v.st("Copy or paste", "有选中则复制，否则粘贴")},
			{value: string(config.RightClickCopy), label: v.st("Copy selection", "复制选中内容")},
		},
		func(val string) { v.host.SetRightClickAction(config.RightClickAction(val)) },
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("Terminal", "终端行为"))
	renderToggleRow(
		tokens,
		v.st("Copy on select", "选中即复制"),
		v.st("Automatically copy highlighted terminal text to the system clipboard.", "高亮选中终端文本时自动复制到系统剪贴板。"),
		"Copy on select",
		st.CopyOnSelectEnabled(),
		v.host.ToggleCopyOnSelect,
	)
	renderSelectRow(
		tokens,
		v.st("Terminal clipboard access", "终端剪贴板访问权限"),
		v.st("Control whether terminal programs may read or write the system clipboard.", "控制终端程序是否可读写系统剪贴板。"),
		"Clipboard access selector",
		260,
		string(clipPolicy),
		[]selectOption{
			{value: string(config.ClipboardDeny), label: v.st("Deny", "拒绝")},
			{value: string(config.ClipboardWriteOnly), label: v.st("Write only", "仅写入")},
			{value: string(config.ClipboardReadWrite), label: v.st("Read and write", "允许读写")},
		},
		func(val string) { v.host.SetClipboardPolicy(config.ClipboardPolicy(val)) },
	)
	renderToggleRow(
		tokens,
		v.st("Show process exit message", "显示进程退出提示"),
		v.st("Show a subtle status line when a foreground shell process exits.", "前台 Shell 进程退出时在终端末尾显示退出状态行。"),
		"Show process exit message",
		st.ShowExitMessage,
		v.host.ToggleShowExitMessage,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.st("System", "系统与渲染"))
	backendOpts := []selectOption{
		{value: string(config.GraphicsBackendAuto), label: v.st("Default (Auto)", "默认（自动）")},
		{value: string(config.GraphicsBackendCPU), label: v.st("CPU Software (0 GPU VRAM)", "纯 CPU 软渲染（0 显存）")},
	}
	backendDesc := v.st(
		"Choose automatic native GPU acceleration or CPU software rendering (0 GPU VRAM).",
		"选择系统原生 GPU 加速，或切换为纯 CPU 软渲染（0 显存占用）。",
	)
	currentBackend := st.EffectiveGraphicsBackend()
	if runtime.GOOS == "windows" {
		backendOpts = []selectOption{
			{value: string(config.GraphicsBackendAuto), label: v.st("Direct3D 11 (Auto)", "Direct3D 11（自动）")},
			{value: string(config.GraphicsBackendD3D11LowPower), label: v.st("Direct3D 11 (Low-Power / iGPU)", "Direct3D 11（低功耗 / 核显优先）")},
			{value: string(config.GraphicsBackendD3D11), label: v.st("Direct3D 11 (Primary GPU)", "Direct3D 11（主显示器 GPU）")},
			{value: string(config.GraphicsBackendD3D11WARP), label: v.st("Direct3D 11 (WARP Software)", "Direct3D 11（WARP 软光栅）")},
			{value: string(config.GraphicsBackendCPU), label: v.st("CPU Software (0 GPU VRAM)", "纯 CPU 软渲染（0 显存）")},
		}
		backendDesc = v.st(
			"Windows uses native Direct3D 11 by default; CPU software saves ~65 MiB RAM and avoids idle GPU wakeups.",
			"Windows 默认采用原生 Direct3D 11；纯 CPU 软渲染可省约 65 MiB 内存并实现零空闲显卡唤醒。",
		)
	} else if currentBackend != config.GraphicsBackendCPU {
		currentBackend = config.GraphicsBackendAuto
	}
	renderSelectRow(
		tokens,
		v.st("Graphics backend", "图形后端"),
		backendDesc,
		"Graphics backend selector",
		260,
		string(currentBackend),
		backendOpts,
		func(val string) { v.host.SetGraphicsBackend(config.GraphicsBackend(val)) },
	)
	if runtime.GOOS == "windows" && st.EffectiveGraphicsBackend() == config.GraphicsBackendAuto {
		renderToggleRow(
			tokens,
			v.st("Prefer integrated (low-power) GPU", "优先使用核显（低功耗 GPU）"),
			v.st(
				"Prefer the integrated low-power GPU on multi-GPU systems to save power.",
				"双显卡设备上优先选用低功耗核显以降低功耗。",
			),
			"Prefer integrated GPU",
			st.PreferLowPowerGPUEnabled(),
			v.host.TogglePreferLowPowerGPU,
		)
	}
	ui.Dynamic(func() {
		if !v.state.GraphicsChanged.Get() {
			return
		}
		sep := float32(tokens.Ruler.PanelSeparatorWidth)
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(10, 12),
			s.Margin(4, 0, 8, 0),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(kit.AccentFill(p).Alpha(0.55)),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.AccentFill(p)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Refresh, 14)
			})
			ui.Text(v.st(
				"Graphics backend changes apply after restarting NeoWarp.",
				"图形后端修改将在重启 NeoWarp 后生效。",
			)).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
	})
}

func (v viewRenderer) renderADESection(tokens kit.Tokens) {
	st := v.host.Snapshot().Settings

	renderPageEyebrow(tokens, v.st("ADE & Plugins", "ADE 与插件"))
	renderFirstHeading(tokens, v.tr.T(i18n.KeySettingsChatHeading))
	renderSelectRow(
		tokens,
		v.tr.T(i18n.KeySettingsChatDefaultAgent),
		v.tr.T(i18n.KeySettingsChatDefaultAgentDesc),
		"Chat default agent",
		240,
		st.EffectiveChatDefaultAgent(),
		[]selectOption{
			{value: "", label: v.tr.T(i18n.KeySettingsChatAgentAuto)},
			{value: "codex", label: "Codex"},
			{value: "pi", label: "Pi"},
			{value: "agy", label: "Antigravity"},
			{value: "claude", label: "Claude"},
		},
		v.host.SetChatDefaultAgent,
	)
	renderToggleRow(
		tokens,
		v.tr.T(i18n.KeySettingsChatQueueFollowUps),
		v.tr.T(i18n.KeySettingsChatQueueFollowUpsDesc),
		"Queue follow-up messages",
		st.ChatQueueFollowUpsEnabled(),
		v.host.ToggleChatQueueFollowUps,
	)
	curWidth := st.EffectiveChatContentWidth()
	renderRow(
		tokens,
		v.tr.T(i18n.KeySettingsChatContentWidth),
		v.tr.T(i18n.KeySettingsChatContentWidthDesc),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Chat transcript width",
				Selected: string(curWidth),
				Options: []kit.SegmentedOption{
					{ID: string(config.ChatContentWidthDefault), Label: v.st("Compact", "标准"), A11y: v.tr.T(i18n.KeySettingsChatWidthDefault)},
					{ID: string(config.ChatContentWidthWide), Label: v.st("Wide", "宽版"), A11y: v.tr.T(i18n.KeySettingsChatWidthWide)},
					{ID: string(config.ChatContentWidthFull), Label: v.st("Full", "全宽"), A11y: v.tr.T(i18n.KeySettingsChatWidthFull)},
				},
				OnSelect: func(id string) {
					v.host.SetChatContentWidth(id)
				},
			})
		},
	)
	renderRow(
		tokens,
		v.tr.T(i18n.KeySettingsChatFontScale),
		v.tr.T(i18n.KeySettingsChatFontScaleDesc),
		func() {
			renderStepper(
				tokens,
				"chat font scale",
				fmt.Sprintf("%d%%", st.EffectiveChatFontScale()),
				func() { v.host.AdjustChatFontScale(-5) },
				func() { v.host.AdjustChatFontScale(5) },
			)
		},
	)

	renderDivider(tokens)
	renderHeading(tokens, v.tr.T(i18n.KeySettingsBotsHeading))
	renderToggleRow(
		tokens,
		v.tr.T(i18n.KeySettingsBotsEnabled),
		v.tr.T(i18n.KeySettingsBotsEnabledDesc),
		"Enable Bots plugin",
		st.BotsEnabled,
		v.host.ToggleBotsEnabled,
	)
	renderToggleRow(
		tokens,
		v.tr.T(i18n.KeySettingsBotsKeepDaemonAlive),
		v.tr.T(i18n.KeySettingsBotsKeepDaemonAliveDesc),
		"Keep background daemon alive",
		st.BotsKeepDaemonAlive,
		v.host.ToggleBotsKeepDaemonAlive,
	)
	renderToggleRow(
		tokens,
		v.tr.T(i18n.KeySettingsBotsAutoApproveUI),
		v.tr.T(i18n.KeySettingsBotsAutoApproveUIDesc),
		"Auto-approve Bot UI actions",
		st.BotsAutoApproveUIActions,
		v.host.ToggleBotsAutoApproveUIActions,
	)

	renderDivider(tokens)
	diag := v.host.ADEDiagnostics()
	renderHeading(tokens, v.st("On-Demand ADE Modules", "按需 ADE 模块"))
	statusLabel := v.st("Idle (zero background overhead)", "空闲（零后台开销）")
	statusBadgeText := v.st("Idle", "空闲")
	statusTone := kit.BadgeSuccess
	if !diag.BasicModeClean {
		statusLabel = v.st("Active", "运行中")
		statusBadgeText = v.st("Active", "运行中")
		statusTone = kit.BadgeAccent
	}
	renderRow(
		tokens,
		v.st("Runtime overhead status", "运行时开销状态"),
		fmt.Sprintf(v.st(
			"%s · %d optional processes · %d active runtimes",
			"%s · %d 个可选进程 · %d 个活跃运行实例",
		), statusLabel, diag.OptionalProcesses, diag.ActiveRuntimeRefs),
		func() {
			kit.Badge(kit.BadgeProps{
				Tokens: tokens,
				Text:   statusBadgeText,
				Tone:   statusTone,
			})
			renderChoice(tokens, v.st("Deactivate All Optional", "停用全部可选模块"), false, func() {
				v.host.DeactivateAllOptional()
			})
		},
	)
	renderRow(
		tokens,
		v.st("Declarative Views", "声明式视图"),
		v.st("Open native zero-WebView plugin view surface.", "打开零 WebView 原生插件视图面板。"),
		func() {
			renderChoice(tokens, v.st("Open Views", "打开视图"), false, func() {
				v.host.CloseSettings()
				v.host.OpenDeclarativePane()
			})
		},
	)
	renderRow(
		tokens,
		v.st("Approvals Panel", "审批面板"),
		v.st("Open L2/L3 governance & worktree approval queue.", "打开 L2/L3 治理与工作树变更审批队列。"),
		func() {
			renderChoice(tokens, v.st("Open Approvals", "打开审批"), false, func() {
				v.host.CloseSettings()
				v.host.OpenApprovalsPane()
			})
		},
	)
	renderRow(
		tokens,
		v.st("Vibe Research Workbench", "科研实验台"),
		v.st("Open 10k-row comparison table, native charts & provenance.", "打开万行实验对比表、原生图表与溯源面板。"),
		func() {
			renderChoice(tokens, v.st("Open Research", "打开实验台"), false, func() {
				v.host.CloseSettings()
				v.host.OpenResearchWorkbench()
			})
		},
	)
}

func (v viewRenderer) renderPrivacySection(tokens kit.Tokens) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)

	st := v.host.Snapshot().Settings
	redactOn := st.SecretRedactionOn()
	customPatterns := append([]config.SecretPattern(nil), st.CustomSecretPatterns...)

	renderPageEyebrow(tokens, v.st("Privacy", "隐私"))
	renderFirstHeading(tokens, v.st("Privacy & Governance", "隐私与安全治理"))
	renderRow(
		tokens,
		v.st("Local-only telemetry", "仅本地运行（零遥测）"),
		v.st(
			"NeoWarp ADE never uploads telemetry or shell history; crash reports stay local.",
			"NeoWarp ADE 永不上传遥测数据或命令历史，崩溃报告仅保存在本地。",
		),
		func() {
			kit.Badge(kit.BadgeProps{
				Tokens: tokens,
				Text:   v.st("Always local", "始终本地"),
				Tone:   kit.BadgeSuccess,
			})
		},
	)
	renderToggleRow(
		tokens,
		v.st("Secret redaction", "敏感信息自动脱敏"),
		v.st(
			"Scrub credentials, tokens, and custom regex rules from diagnostics and crash reports.",
			"在诊断日志与崩溃报告中自动脱敏凭据、令牌及自定义正则匹配项。",
		),
		"Secret redaction",
		redactOn,
		v.host.ToggleSecretRedaction,
	)

	if !redactOn {
		return
	}

	renderDivider(tokens)
	renderHeading(tokens, v.st("Custom secret redaction", "自定义脱敏正则"))
	submitSecret := func() {
		err := v.host.AddCustomSecretPattern(
			v.state.SecretNameInput.Peek(),
			v.state.SecretPatternInput.Peek(),
		)
		if err != nil {
			v.state.SecretErr.Set(err.Error())
			return
		}
		v.state.SecretErr.Set("")
		v.state.SecretNameInput.Set("")
		v.state.SecretPatternInput.Set("")
	}
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Margin(4, 0, 10, 0)).Children(func() {
		renderTextInput(
			tokens,
			v.state.SecretNameInput,
			v.st("Rule name", "规则名称"),
			"Secret rule name",
			180,
			submitSecret,
		)
		renderFlexTextInput(
			tokens,
			v.state.SecretPatternInput,
			v.st("Regex pattern (e.g. MY_SECRET_[0-9]+)", "正则表达式（例如 MY_SECRET_[0-9]+）"),
			"Secret regex pattern",
			200,
			submitSecret,
		)
		kit.Button(kit.ButtonProps{
			Tokens:  tokens,
			Text:    v.st("Add regex", "添加规则"),
			Label:   v.st("Add regex", "添加规则"),
			Variant: kit.ButtonPrimary,
			OnClick: submitSecret,
		}).Style(s.Height(controlHeight))
	})
	renderDynamicError(tokens, v.state.SecretErr)

	rowHoverBg := kit.Color(p.Surface1)
	if len(customPatterns) > 0 {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Margin(6, 0, 16, 0),
		).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(6, 8, 8, 8),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				kit.MicroLabel(tokens, v.st("Active rule & pattern", "已启用规则与正则"))
				kit.MicroLabel(tokens, v.st("Action", "操作"))
			})
			for i, pat := range customPatterns {
				idx := i
				rule := pat
				itemAttrs := []s.Attr{s.Width(s.Fill)}
				if i < len(customPatterns)-1 {
					itemAttrs = append(
						itemAttrs,
						s.BorderWidth(0, 0, sep, 0),
						s.BorderColor(kit.Color(p.Outline).Alpha(0.65)),
					)
				}
				ui.Box().Style(itemAttrs...).Children(func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(10, 8),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(12),
						s.Hover(s.Background(rowHoverBg)),
					).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
							ui.Text(rule.Name).Style(
								kit.ApplyUIFont(tokens.UIFont),
								s.FontWeight(s.Medium),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							ui.Text(rule.Pattern).Style(
								kit.ApplyTerminalFont(tokens.TerminalFont),
								s.FontSize(max(kit.CompactFontSize(tokens.UIFont)-1, kit.MicroFontMinSize)),
								s.TextColor(kit.Color(p.TextSub)),
							)
						})
						kit.Button(kit.ButtonProps{
							Tokens:  tokens,
							Text:    v.st("Remove", "移除"),
							Label:   v.st("Remove", "移除") + " " + rule.Name,
							Variant: kit.ButtonGhost,
							OnClick: func() {
								v.host.RemoveCustomSecretPattern(idx)
							},
						}).Style(s.MinWidth(56), s.Height(controlHeight))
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
	for _, rec := range RecommendedSecretPatterns {
		if _, ok := existing[rec.Pattern]; !ok {
			missing = append(missing, rec)
		}
	}
	if len(missing) > 0 {
		renderRow(
			tokens,
			v.st("Recommended patterns", "推荐脱敏规则"),
			v.st("Quickly add common API key and private key patterns.", "一键添加常见 API Key 与私钥脱敏规则。"),
			func() {
				renderChoice(tokens, v.st("Add all", "全部添加"), false, func() {
					v.host.AddRecommendedSecretPatterns()
				})
			},
		)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Margin(4, 0, 8, 0),
		).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(6, 8, 8, 8),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				kit.MicroLabel(tokens, v.st("Template & regex", "模板与正则"))
				kit.MicroLabel(tokens, v.st("Action", "操作"))
			})
			for i, rec := range missing {
				rCopy := rec
				itemAttrs := []s.Attr{s.Width(s.Fill)}
				if i < len(missing)-1 {
					itemAttrs = append(
						itemAttrs,
						s.BorderWidth(0, 0, sep, 0),
						s.BorderColor(kit.Color(p.Outline).Alpha(0.65)),
					)
				}
				ui.Box().Style(itemAttrs...).Children(func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(10, 8),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(12),
						s.Hover(s.Background(rowHoverBg)),
					).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
							ui.Text(rCopy.Name).Style(
								kit.ApplyUIFont(tokens.UIFont),
								s.FontWeight(s.Medium),
								s.TextColor(kit.Color(p.TextMain)),
							)
							ui.Text(rCopy.Pattern).Style(
								kit.ApplyTerminalFont(tokens.TerminalFont),
								s.FontSize(max(kit.CompactFontSize(tokens.UIFont)-1, kit.MicroFontMinSize)),
								s.TextColor(kit.Color(p.TextSub)),
							)
						})
						kit.Button(kit.ButtonProps{
							Tokens:   tokens,
							Text:     v.st("Add", "添加"),
							Label:    v.st("Add", "添加") + " " + rCopy.Name,
							Icon:     icons.Plus,
							IconSize: 15,
							Variant:  kit.ButtonGhost,
							OnClick: func() {
								_ = v.host.AddCustomSecretPattern(rCopy.Name, rCopy.Pattern)
							},
						}).Style(s.MinWidth(56), s.Height(controlHeight))
					})
				})
			}
		})
	}
}

func (v viewRenderer) renderAboutSection(tokens kit.Tokens) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	about := v.host.About()

	renderPageEyebrow(tokens, v.st("About", "关于"))
	renderFirstHeading(tokens, v.st("About NeoWarp ADE", "关于 NeoWarp ADE"))

	tileBg := kit.Color(p.Surface2)
	if p.Raw.IsLight {
		tileBg = kit.ElevatedSurface(p)
	}
	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(16, 18),
		s.Margin(4, 0, 16, 0),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(16),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(14), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Box().Style(
				s.Size(42),
				s.Radius(kit.RadiusSM),
				s.Background(tileBg),
				s.TextColor(kit.Color(p.TextMain)),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.NoShrink(true),
			).Children(func() {
				icons.Render(icons.NeoWarp, 22)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
				ui.Text("NeoWarp ADE").Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(tokens.UIFont.Size+5),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
				)
				verText := v.st("Version ", "版本 ") + about.AppVersion
				ui.Text(verText).Style(
					kit.MonoMicroAttrs(tokens, verText),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
			})
		})
		ui.Dynamic(func() {
			copied := v.state.AboutCopied.Get()
			lbl := v.st("Copy version", "复制版本号")
			iconName := icons.Copy
			if copied {
				lbl = v.st("Copied", "已复制")
				iconName = icons.Check
			}
			kit.Button(kit.ButtonProps{
				Tokens:   tokens,
				Text:     lbl,
				Label:    lbl,
				Icon:     iconName,
				IconSize: 15,
				Variant:  kit.ButtonSecondary,
				OnClick:  v.host.CopyVersion,
			}).Style(s.Height(controlHeight))
		})
	})

	ui.Column().Style(
		s.Width(s.Fill),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(16, 0),
			s.Align(s.Start),
			s.Gap(24),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
		).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(5)).Children(func() {
				kit.MicroLabel(tokens, v.st("GUI Framework", "图形框架"))
				ui.Text("MyGo Native "+about.MyGoVersion).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				ui.Text(v.st("Zero-WebView native architecture", "零 WebView 原生架构")).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(5)).Children(func() {
				kit.MicroLabel(tokens, v.st("License", "开源许可"))
				ui.Text("GNU AGPL v3").Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				ui.Text(v.st(
					"MIT third-party attributions (Hack, ConPTY, Ghostty VT).",
					"含 MIT 第三方许可归属（Hack、ConPTY、Ghostty VT）。",
				)).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		})

		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(16, 0),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(24),
		).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(5)).Children(func() {
				kit.MicroLabel(tokens, v.st("Source code", "源码仓库"))
				ui.Text("https://github.com/Rycen7822/NeoWarp").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
			kit.Button(kit.ButtonProps{
				Tokens:   tokens,
				Text:     v.st("NeoWarp source", "打开仓库"),
				Label:    v.st("NeoWarp source", "打开仓库"),
				Icon:     icons.ExternalLink,
				IconSize: 15,
				Variant:  kit.ButtonSecondary,
				OnClick: func() {
					OpenExternalURL("https://github.com/Rycen7822/NeoWarp")
				},
			}).Style(s.Height(controlHeight))
		})
	})
}

func (v viewRenderer) detectedStartupShellOptions() []selectOption {
	opts := []selectOption{
		{value: "", label: v.st("Default (auto-detect)", "默认（自动检测）")},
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
			opts = append(opts, selectOption{value: c.val, label: c.label})
		}
	}
	opts = append(opts, selectOption{value: "custom", label: v.st("Custom", "自定义")})
	return opts
}

func renderPageEyebrow(tokens kit.Tokens, label string) {
	kit.MicroLabel(tokens, label, s.Margin(0, 0, 2, 0))
}

func renderTitleText(tokens kit.Tokens, title string) {
	ui.Text(title).Style(
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(tokens.UIFont.Size+3),
		s.FontWeight(s.Semibold),
		s.TextColor(kit.Color(tokens.Palette.TextMain)),
		s.NoWrap(true),
	)
}

func renderFirstHeading(tokens kit.Tokens, title string) {
	ui.Text(title).Style(
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(tokens.UIFont.Size+3),
		s.FontWeight(s.Semibold),
		s.TextColor(kit.Color(tokens.Palette.TextMain)),
		s.Margin(2, 0, 8, 0),
		s.NoWrap(true),
	)
}

func renderHeading(tokens kit.Tokens, title string) {
	ui.Text(title).Style(
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(tokens.UIFont.Size+3),
		s.FontWeight(s.Semibold),
		s.TextColor(kit.Color(tokens.Palette.TextMain)),
		s.Margin(20, 0, 8, 0),
		s.NoWrap(true),
	)
}

func renderDivider(tokens kit.Tokens) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(float32(tokens.Ruler.PanelSeparatorWidth)),
		s.Margin(16, 0, 0, 0),
		s.Background(kit.Color(tokens.Palette.Outline).Alpha(0.75)),
	)
}

func renderRow(tokens kit.Tokens, title, subtitle string, control func()) {
	p := tokens.Palette

	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(9, 0),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(20),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if subtitle != "" {
				ui.Text(subtitle).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
		})
		if control != nil {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true), s.NoShrink(true)).Children(control)
		}
	})
}

func renderToggleRow(
	tokens kit.Tokens,
	title, subtitle, toggleLabel string,
	on bool,
	onClick func(),
) {
	renderRow(tokens, title, subtitle, func() {
		renderToggle(tokens, toggleLabel, on, onClick)
	})
}

func renderSelectRow(
	tokens kit.Tokens,
	title, subtitle, selectLabel string,
	width float32,
	currentVal string,
	options []selectOption,
	onChange func(string),
) {
	renderRow(tokens, title, subtitle, func() {
		renderSelect(tokens, selectLabel, width, currentVal, options, onChange)
	})
}

func renderStepper(tokens kit.Tokens, name, valueText string, onDec, onInc func()) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	bg, hoverBg := controlSurfaceColors(p)

	ui.Row().Style(
		s.Height(controlHeight),
		s.Align(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
		s.NoShrink(true),
	).Children(func() {
		ui.ButtonBase().Label("Decrease "+name).OnClick(onDec).Style(
			s.Width(32),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.Transparent),
			s.BorderWidth(0, sep, 0, 0),
			s.BorderColor(kit.Color(p.Outline)),
			s.TextColor(kit.Color(p.TextSub)),
			s.Hover(s.Background(hoverBg), s.TextColor(kit.Color(p.TextMain))),
			kit.FocusRing(tokens),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
		).Children(func() {
			icons.Render(icons.Minus, kit.IconSizeControl)
		})

		ui.Row().Style(
			s.MinWidth(54),
			s.Height(s.Fill),
			s.Padding(0, 8),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			ui.Text(valueText).Style(
				kit.MonoMicroAttrs(tokens, valueText),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
		})

		ui.ButtonBase().Label("Increase "+name).OnClick(onInc).Style(
			s.Width(32),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.Transparent),
			s.BorderWidth(0, 0, 0, sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.TextColor(kit.Color(p.TextSub)),
			s.Hover(s.Background(hoverBg), s.TextColor(kit.Color(p.TextMain))),
			kit.FocusRing(tokens),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
		).Children(func() {
			icons.Render(icons.Plus, kit.IconSizeControl)
		})
	})
}

func renderSquareIconButton(tokens kit.Tokens, label, iconName string, onClick func()) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	bg, hoverBg := controlSurfaceColors(p)

	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Size(controlHeight),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.TextColor(kit.Color(p.TextSub)),
		s.Hover(s.Background(hoverBg), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		icons.Render(iconName, kit.IconSizeControl)
	})
}

func (v viewRenderer) renderInputApplyRow(
	tokens kit.Tokens,
	title, subtitle, placeholder, inputLabel string,
	sig *ui.Signal[string],
	onApply func(string),
) {
	applyNow := func() { onApply(sig.Peek()) }
	renderRow(tokens, title, subtitle, func() {
		renderTextInput(tokens, sig, placeholder, inputLabel, 260, applyNow)
		renderChoice(tokens, v.st("Apply", "应用"), false, applyNow)
	})
}

func intSelectHandler(fn func(int)) func(string) {
	return func(val string) {
		if n, err := strconv.Atoi(val); err == nil {
			fn(n)
		}
	}
}

func renderErrorTextOn(tokens kit.Tokens, msg string, bg theme.RGBA) {
	errCol := theme.ForegroundColorWithMinimumContrast(tokens.Palette.StatusError, bg, theme.MinContrastText)
	ui.Text(msg).Style(
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(max(kit.CompactFontSize(tokens.UIFont)-1, kit.MicroFontMinSize)),
		s.TextColor(kit.Color(errCol)),
	)
}

func renderDynamicError(tokens kit.Tokens, sig *ui.Signal[string]) {
	ui.Dynamic(func() {
		if errMsg := sig.Get(); errMsg != "" {
			renderErrorTextOn(tokens, errMsg, tokens.Palette.Raw.Background)
		}
	})
}

func renderTextInput(
	tokens kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label string,
	width float32,
	onSubmit func(),
) {
	renderStyledTextInput(tokens, sig, placeholder, label, onSubmit, s.Width(width))
}

func renderFlexTextInput(
	tokens kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label string,
	minWidth float32,
	onSubmit func(),
) {
	renderStyledTextInput(tokens, sig, placeholder, label, onSubmit, s.Grow(1), s.MinWidth(minWidth))
}

func renderStyledTextInput(
	tokens kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label string,
	onSubmit func(),
	sizeAttrs ...s.Attr,
) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	bg := kit.Color(p.Raw.Background)
	if p.Raw.IsLight {
		bg = kit.ElevatedSurface(p)
	}
	attrs := []s.Attr{
		s.Height(controlHeight),
		s.Padding(0, 10),
		s.Radius(kit.RadiusMD),
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(kit.CompactFontSize(tokens.UIFont)),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Focused(s.BorderColor(kit.AccentFill(p))),
		s.TextColor(kit.Color(p.TextMain)),
	}
	attrs = append(attrs, sizeAttrs...)
	in := ui.TextInput(sig)
	in.Placeholder(placeholder).
		Label(label).
		Style(attrs...)
	in.FocusRing(false)
	if onSubmit != nil {
		in.OnTextKey(func(k ui.TextKey) bool {
			if k.Key == ui.KeyEnter {
				onSubmit()
				return true
			}
			return false
		})
	}
}

type (
	settingsToggleTrackMatch string
	settingsToggleThumbMatch string
)

func renderToggle(tokens kit.Tokens, label string, on bool, onClick func()) {
	p := tokens.Palette
	trackBg := kit.Color(p.Surface3)
	offBorder := kit.Color(p.TextHint).Alpha(0.75)
	borderCol := offBorder
	focusBorder := kit.AccentFill(p)
	justify := s.Start
	if on {
		trackBg = kit.AccentFill(p)
		borderCol = trackBg
		focusBorder = kit.Color(p.TextMain)
		justify = s.End
	}
	btn := ui.ButtonBase().Label(label).Style(
		s.Width(44),
		s.Height(26),
		s.Radius(13),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.FocusVisible(s.Shadow(s.BoxShadow{Spread: 1.5, Color: focusBorder})),
		s.Pressed(s.Scale(0.96)),
		kit.ButtonPressMotion(),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	trackAttrs := []s.Attr{
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Padding(2),
		s.Align(s.Center),
		s.Justify(justify),
		s.Radius(13),
		s.Background(trackBg),
		s.BorderWidth(1),
		s.BorderColor(borderCol),
	}
	if label != "" {
		trackAttrs = append(trackAttrs, kit.MatchedSlideNoPose(settingsToggleTrackMatch(label)))
	}
	thumbAttrs := []s.Attr{
		s.Size(20),
		s.Radius(10),
		s.Background(kit.ControlThumb(p)),
	}
	if p.Raw.IsLight && !on {
		thumbAttrs = append(thumbAttrs, s.BorderWidth(1), s.BorderColor(offBorder))
	}
	if label != "" {
		thumbAttrs = append(thumbAttrs, kit.MatchedSlide(settingsToggleThumbMatch(label)))
	}
	btn.Children(func() {
		ui.Row().Style(trackAttrs...).Children(func() {
			ui.Box().Style(thumbAttrs...)
		})
	})
}

func renderSlider(
	tokens kit.Tokens,
	curPct int,
	frac float32,
	onChange func(float32),
	onStep func(int),
) {
	p := tokens.Palette
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	const trackW float32 = 162
	const thumbW float32 = 16
	const thumbH float32 = 20
	const insetX float32 = 3
	usableW := trackW - thumbW - insetX*2
	dragFrac := ui.NewSignal(frac)
	dragging := false

	row := ui.Row().
		Focusable().
		Role(ui.RoleSlider).
		Label("Window Opacity slider").
		Range(50, 100, float64(curPct)).
		Style(
			s.Width(trackW),
			s.Height(controlHeight),
			s.Padding(0, 2),
			s.Align(s.Center),
			s.Radius(kit.RadiusSM),
			s.BorderWidth(1),
			s.BorderColor(s.Transparent),
			kit.FocusRing(tokens),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
		)
	if onChange != nil {
		fracAt := func(x float32) float32 {
			return min(max((x-insetX-thumbW/2)/usableW, 0), 1)
		}
		row.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				if ev.Button == 0 {
					dragging = true
					dragFrac.Set(fracAt(ev.X))
				}
			case ui.PointerMove:
				if dragging && ev.Button == 0 {
					dragFrac.Set(fracAt(ev.X))
				}
			case ui.PointerRelease:
				if dragging {
					dragging = false
					final := fracAt(ev.X)
					dragFrac.Set(final)
					onChange(final)
				}
			case ui.PointerCancel:
				if dragging {
					dragging = false
					dragFrac.Set(frac)
				}
			}
		})
	}
	if onStep != nil {
		row.OnKey(func(ev ui.KeyEvent) bool {
			switch ev.Key {
			case ui.KeyLeft, ui.KeyDown:
				onStep(-5)
				return true
			case ui.KeyRight, ui.KeyUp:
				onStep(5)
				return true
			default:
				return false
			}
		})
	}
	thumbBorder := kit.AccentFill(p)
	row.Children(func() {
		ui.Box().IgnoreInput(true).Style(
			s.Height(6),
			s.Radius(kit.RadiusSM),
			s.Background(kit.AccentFill(p)),
			s.NoShrink(true),
			s.Dynamic(func() s.Attr {
				return s.Width(usableW * dragFrac.Get())
			}),
		)
		ui.Box().IgnoreInput(true).Style(
			s.Width(thumbW),
			s.Height(thumbH),
			s.Radius(kit.RadiusSM),
			s.Background(kit.ControlThumb(p)),
			s.BorderWidth(1.5),
			s.BorderColor(thumbBorder),
			s.NoShrink(true),
		)
		ui.Box().IgnoreInput(true).Style(
			s.Height(6),
			s.Radius(kit.RadiusSM),
			s.Background(kit.Color(p.Surface3)),
			s.NoShrink(true),
			s.Dynamic(func() s.Attr {
				return s.Width(usableW * (1 - dragFrac.Get()))
			}),
		)
	})
}

func renderInputPreview(tokens kit.Tokens, mode config.InputMode) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	chipBg := p.Surface2
	if p.Raw.IsLight {
		chipBg = p.UIElevatedSurface()
	}
	cwdCol := theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Cyan, chipBg, theme.MinContrastText)
	gitCol := theme.ForegroundColorWithMinimumContrast(p.StatusGreen, chipBg, theme.MinContrastText)
	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(12, 14),
		s.Margin(4, 0, 10, 0),
		s.Gap(8),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
	).Children(func() {
		if mode == config.InputModeShell {
			ui.Text("PS C:\\Users\\dev> ls -la").Style(
				kit.ApplyTerminalFont(tokens.TerminalFont),
				s.FontSize(max(tokens.TerminalFont.Size-2, kit.MicroFontMinSize)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			return
		}
		ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
			renderPreviewChip(tokens, icons.Folder, "~/Desktop", chipBg, cwdCol)
			renderPreviewChip(tokens, icons.Git, "git-feature-branch", chipBg, gitCol)
		})
		ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
			ui.Text("git status").Style(
				kit.ApplyTerminalFont(tokens.TerminalFont),
				s.FontSize(max(tokens.TerminalFont.Size-2, kit.MicroFontMinSize)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			ui.Box().Style(
				s.Width(2),
				s.Height(14),
				s.Background(kit.AccentFill(p)),
			)
		})
	})
}

func renderPreviewChip(tokens kit.Tokens, iconName, text string, chipBg, fg theme.RGBA) {
	ui.Row().Style(
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(3, 8),
		s.Radius(kit.RadiusSM),
		s.Background(kit.Color(chipBg)),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(fg)), s.NoShrink(true)).Children(func() {
			icons.Render(iconName, kit.IconSizeMicro)
		})
		ui.Text(text).Style(
			kit.ApplyTerminalFont(tokens.TerminalFont),
			s.FontSize(max(tokens.TerminalFont.Size-3, kit.MicroFontMinSize)),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
}

func renderChoice(tokens kit.Tokens, label string, selected bool, onClick func()) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)

	bg, hoverBg := controlSurfaceColors(p)
	border := kit.Color(p.Outline)
	fg := kit.Color(p.TextMain)
	if selected {
		bg = kit.Color(p.Surface2)
		border = kit.AccentFill(p)
	}
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Height(controlHeight),
		s.Padding(0, 12),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(border),
		s.Hover(s.Background(hoverBg)),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(label).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(kit.CompactFontSize(tokens.UIFont)),
			s.FontWeight(s.Medium),
			s.TextColor(fg),
			s.NoWrap(true),
		)
	})
}
