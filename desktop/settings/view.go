package settings

import (
	"fmt"
	"math"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type navEntry struct {
	id          Section
	icon        string
	label       string
	labelKey    i18n.Key
	keywords    string
	isUmbrella  bool
	subLabel    string
	subLabelKey i18n.Key
}

func lowerASCIIByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func containsFoldLower(s, lowerQ string) bool {
	n := len(lowerQ)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	for i := 0; i < n; i++ {
		if lowerQ[i] >= 0x80 {
			return strings.Contains(s, lowerQ) || strings.Contains(strings.ToLower(s), lowerQ)
		}
	}
	first := lowerQ[0]
	for i := 0; i <= len(s)-n; i++ {
		if lowerASCIIByte(s[i]) != first {
			continue
		}
		j := 1
		for j < n && lowerASCIIByte(s[i+j]) == lowerQ[j] {
			j++
		}
		if j == n {
			return true
		}
	}
	return false
}

var supportedLocalesCache = i18n.SupportedLocales()

func matchesLocalizedKey(key i18n.Key, q string) bool {
	if key == "" {
		return false
	}
	for _, loc := range supportedLocalesCache {
		if containsFoldLower(i18n.T(loc, key), q) {
			return true
		}
	}
	return false
}

var navItems = []navEntry{
	{
		id:       SectionAppearance,
		icon:     icons.Settings,
		label:    "Appearance",
		labelKey: i18n.KeySettingsSectionAppearance,
		keywords: "language theme dark light campbell custom yaml json sync os window opacity backdrop zoom " +
			"motion animation reduced full custom size columns rows input warp shell ps1 prompt top bottom pane " +
			"dim inactive hover focus font interface monospace hack cascadia consolas weight size line height " +
			"contrast cursor bar block underline blink ligature ligatures tab indicator close button left right " +
			"placement padding 语言 主题 自定义 跟随系统 窗口 透明度 材质 缩放 动效 动画 减弱 完整 尺寸 行列 " +
			"输入 顶部 底部 窗格 变暗 悬停 聚焦 字体 字重 字号 行高 对比度 光标 闪烁 连字 标签 关闭 边距",
	},
	{
		id:          SectionCode,
		icon:        icons.CodeFile,
		label:       "Code",
		labelKey:    i18n.KeySettingsNavCode,
		subLabel:    "Editor",
		subLabelKey: i18n.KeySettingsNavEditor,
		isUmbrella:  true,
		keywords: "code editor review files external default app line numbers absolute relative word wrap " +
			"diff unified split auto collapse lines 代码 编辑器 审查 外部 打开 行号 换行 差异 折叠",
	},
	{
		id:       SectionFeatures,
		icon:     icons.Terminal,
		label:    "Features",
		labelKey: i18n.KeySettingsNavFeatures,
		keywords: "restore startup session scroll wheel speed multiplier scrollback budget mib default shell " +
			"pwsh powershell cmd bash zsh fish custom working directory cwd home previous undo close reopen " +
			"shell integration osc 7 133 option alt meta middle click paste right click context menu copy on " +
			"select clipboard osc 52 exit message graphics backend gpu dx11 d3d11 warp cpu software low power " +
			"integrated hot update swap background auto 恢复 启动 滚动 倍速 缓冲 默认 工作目录 重新打开 集成 中键 右键 " +
			"复制 剪贴板 退出 图形 后端 显卡 核显 软渲染 内存 热更新 热切换 后台 自动",
	},
	{
		id:       SectionKeybindings,
		icon:     icons.Swap,
		label:    "Keyboard shortcuts",
		labelKey: i18n.KeySettingsNavKeyboardShort,
		keywords: "keybinding hotkey chord edit conflict reset split tab find palette rich input " +
			"快捷键 编辑 冲突 重置 分屏 标签 查找 命令面板",
	},
	{
		id:       SectionADE,
		icon:     icons.Agent,
		label:    "ADE & Plugins",
		labelKey: i18n.KeySettingsNavAdePlugins,
		keywords: "ade plugins approvals runtime deactivate " +
			"chat agent queue follow up width expand height collapse tool output reasoning font scale bots daemon keep alive auto approve " +
			"self control mcp external client token cli wsl " +
			"live monitoring refresh polling loopback " +
			"remote channel channels plugin pairing bind sender sync timeout heartbeat 超时 心跳 " +
			"factory software blueprint safety preset strict balanced permissive feishu durability litestream tokens turns quota " +
			"插件 审批 停用 对话 聊天 智能体 队列 宽度 展开 高度 折叠 思考 输出 缩放 守护进程 自控 外部 客户端 令牌 " +
			"实时 监控 轮询 回环 降频 展板 画布 远程 通道 配对 白名单 同步 " +
			"软件工厂 工厂 蓝图 安全策略 飞书 持久化 配额 熔断",
	},
	{
		id:       SectionPrivacy,
		icon:     icons.Check,
		label:    "Privacy",
		labelKey: i18n.KeySettingsNavPrivacy,
		keywords: "telemetry local secret redaction regex custom pattern recommended crash " +
			"隐私 遥测 脱敏 正则 自定义 推荐 本地",
	},
	{
		id:       SectionAbout,
		icon:     icons.NeoWarp,
		label:    "About",
		labelKey: i18n.KeySettingsAbout,
		keywords: "version copy license agpl mit mygo ghostty source github " +
			"版本 复制 许可 源码",
	},
}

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

func (v viewRenderer) T(key i18n.Key) string {
	if v.tr != nil {
		return v.tr.T(key)
	}
	return i18n.T(i18n.LocaleEN, key)
}

func (v viewRenderer) Tf(key i18n.Key, args ...any) string {
	if v.tr != nil {
		return v.tr.Tf(key, args...)
	}
	return i18n.Tf(i18n.LocaleEN, key, args...)
}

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
						v.T(i18n.KeySettingsSearchSettings),
						"Search settings",
						"Clear settings search",
						controlHeight,
						kit.Color(p.Surface2),
						s.Transparent,
						s.Margin(0, 0, 8, 0),
					)

					kit.MicroLabel(tokens, v.T(i18n.KeyPaletteCategorySettings), s.Margin(2, 0, 4, 10))

					ui.Dynamic(func() {
						q := strings.ToLower(strings.TrimSpace(v.state.Search.Get()))
						slide := q == ""
						matched := 0
						ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
							for _, item := range navItems {
								displayLabel := v.T(item.labelKey)
								if q != "" &&
									!matchesLocalizedKey(item.labelKey, q) &&
									!matchesLocalizedKey(item.subLabelKey, q) &&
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
											itemID := string(sec) + ":umbrella"
											renderNavActiveBg(activeBg, itemID, slide)
											renderNavActiveBar(p, controlHeight, itemID, slide)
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
												v.T(navItem.subLabelKey),
												"",
												string(sec),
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
									string(sec),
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
								Title:       v.T(i18n.KeySettingsNoMatchingSettings),
								ActionText:  v.T(i18n.KeySettingsClearSearch),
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
						ui.Text(v.T(i18n.KeySettingsOpenSettingsFile)).Style(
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

func renderNavActiveBg(bg s.Color, itemID string, slide bool) {
	ui.Box().IgnoreInput(true).Style(
		s.Position(s.Absolute),
		s.Insets(0),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		kit.MatchedSlideFor(settingsNavBgMatch{}, itemID, slide),
	)
}

func renderNavActiveBar(p theme.DerivedPalette, itemHeight float32, itemID string, slide bool) {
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
		kit.MatchedSlideFor(settingsNavBarMatch{}, itemID, slide),
	)
}

func renderNavButton(
	tokens kit.Tokens,
	a11yLabel, display, iconName, itemID string,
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
			renderNavActiveBg(activeBg, itemID, slide)
			renderNavActiveBar(p, height, itemID, slide)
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

	renderPageEyebrow(tokens, v.T(i18n.KeySettingsSectionAppearance))
	renderFirstHeading(tokens, v.T(i18n.KeySettingsLanguage2))
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsInterfaceLanguage),
		v.T(i18n.KeySettingsChangesApplyImmediately),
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

	renderHeading(tokens, v.T(i18n.KeySettingsThemes))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsSyncWithOs),
		v.T(i18n.KeySettingsAutomaticallySwitchBetweenLightAnd),
		"Sync with OS",
		st.SyncThemeWithOS,
		v.host.ToggleSyncThemeWithOS,
	)

	if st.SyncThemeWithOS {
		lightID := st.EffectiveLightTheme().ID
		darkID := st.EffectiveDarkTheme().ID
		renderSelectRow(
			tokens, v.T(i18n.KeySettingsLightTheme), "", "Light theme selector", 260, lightID, themeOptions,
			func(id string) { v.host.SetLightTheme(config.ThemeRef{ID: id}) },
		)
		renderSelectRow(
			tokens, v.T(i18n.KeySettingsDarkTheme), "", "Dark theme selector", 260, darkID, themeOptions,
			func(id string) { v.host.SetDarkTheme(config.ThemeRef{ID: id}) },
		)
	} else {
		renderSelectRow(
			tokens, v.T(i18n.KeySettingsTheme2), "", "Theme selector", 260, curThemeID, themeOptions,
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
				ui.Text(v.T(i18n.KeySettingsCurrentThemeClickToCycle)).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		})

		ui.Row().Style(s.Align(s.Center), s.Gap(6), s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Swap, 15)
			ui.Text(v.T(i18n.KeySettingsCycle)).Style(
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
		v.T(i18n.KeySettingsCustomThemeFile),
		v.T(i18n.KeySettingsLoadANeowarpJsonOr),
		v.T(i18n.KeySettingsPathToYamlJsonTheme),
		"Custom theme file path",
		v.state.ThemePathInput,
		func(val string) { _ = v.host.ApplyCustomThemePath(val) },
	)
	renderDynamicError(tokens, v.state.ThemeErr)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeySettingsWindow))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsConfirmBeforeClosing),
		"",
		"Confirm before closing",
		st.ConfirmBeforeClosing,
		v.host.ToggleConfirmBeforeClosing,
	)
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsOpenNewWindowsWithCustom),
		v.T(i18n.KeySettingsOverrideSavedWindowBoundsWith),
		"Open new windows with custom size",
		st.OpenWindowsAtCustomSize,
		v.host.ToggleOpenWindowsAtCustomSize,
	)
	if st.OpenWindowsAtCustomSize {
		renderRow(tokens, v.T(i18n.KeySettingsColumns), "", func() {
			renderStepper(
				tokens,
				"columns",
				fmt.Sprintf("%d", st.EffectiveCustomWindowCols()),
				func() { v.host.AdjustCustomWindowCols(-10) },
				func() { v.host.AdjustCustomWindowCols(10) },
			)
		})
		renderRow(tokens, v.T(i18n.KeySettingsRows), "", func() {
			renderStepper(
				tokens,
				"rows",
				fmt.Sprintf("%d", st.EffectiveCustomWindowRows()),
				func() { v.host.AdjustCustomWindowRows(-5) },
				func() { v.host.AdjustCustomWindowRows(5) },
			)
		})
	}
	renderRow(tokens, fmt.Sprintf("%s: %d%%", v.T(i18n.KeySettingsWindowOpacity), curOpacity), "", func() {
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
	backdropSub := v.T(i18n.KeySettingsBackdropIsNotVisibleAt)
	if curOpacity < 100 {
		backdropVal = "translucent"
		backdropSub = v.T(i18n.KeySettingsWindowTranslucencyActiveViaOs)
	}
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsWindowBackdrop),
		backdropSub,
		"Window backdrop selector",
		240,
		backdropVal,
		[]selectOption{
			{value: "none", label: v.T(i18n.KeySettingsNoMaterial)},
			{value: "translucent", label: v.T(i18n.KeySettingsTranslucent)},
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
		v.T(i18n.KeySettingsMotion),
		v.T(i18n.KeySettingsControlInterfaceAnimationsOrFollow),
		"Motion mode selector",
		240,
		string(st.EffectiveMotionMode()),
		[]selectOption{
			{value: string(config.MotionModeSystem), label: v.T(i18n.KeySettingsFollowSystem)},
			{value: string(config.MotionModeFull), label: v.T(i18n.KeySettingsFull2)},
			{value: string(config.MotionModeReduced), label: v.T(i18n.KeySettingsReduced)},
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
		v.T(i18n.KeySettingsZoom),
		v.T(i18n.KeySettingsScalesTheEntireInterfaceLayout),
		func() {
			renderSelect(tokens, "Zoom selector", 116, strconv.Itoa(curZoomPct), zoomOpts, intSelectHandler(v.host.SetUIZoomPercent))
			renderChoice(tokens, v.T(i18n.KeySettingsResetToDefault), false, v.host.ResetUIZoom)
		},
	)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeySettingsInput))
	renderRow(
		tokens,
		v.T(i18n.KeySettingsInputType),
		v.T(i18n.KeySettingsWarpBottomPromptAndEditor),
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
		v.T(i18n.KeySettingsInputPosition),
		v.T(i18n.KeySettingsPlaceTheWarpInputDock),
		"Input position selector",
		260,
		string(curInputPos),
		[]selectOption{
			{value: string(config.InputPositionBottom), label: v.T(i18n.KeySettingsPinToTheBottomWarp)},
			{value: string(config.InputPositionTop), label: v.T(i18n.KeySettingsPinToTheTopReverse)},
		},
		func(val string) { v.host.SetInputPosition(config.InputPosition(val)) },
	)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeySettingsPanes))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsDimInactivePanes),
		v.T(i18n.KeySettingsVisuallyDimUnfocusedSplitPanes),
		"Dim inactive panes",
		st.DimInactivePanesEnabled(),
		v.host.ToggleDimInactivePanes,
	)
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsFocusFollowsMouse),
		v.T(i18n.KeySettingsFocusSplitPanesAutomaticallyWhen),
		"Focus follows mouse",
		st.FocusFollowsMouse,
		v.host.ToggleFocusFollowsMouse,
	)
	renderDivider(tokens)

	sysDefaultFontLabel := v.T(i18n.KeySettingsSystemDefault)
	curUIFontLabel := strings.TrimSpace(st.UIFont.Family)
	if curUIFontLabel == "" {
		curUIFontLabel = sysDefaultFontLabel
	}
	defaultTermFontLabel := fmt.Sprintf("%s (%s)", config.DefaultTerminalFontFamily, v.T(i18n.KeySettingsDefault))
	curTermFontLabel := strings.TrimSpace(tf.Family)
	if curTermFontLabel == "" || strings.EqualFold(curTermFontLabel, config.DefaultTerminalFontFamily) {
		curTermFontLabel = defaultTermFontLabel
	}

	renderHeading(tokens, v.T(i18n.KeySettingsText))
	renderRow(
		tokens,
		v.T(i18n.KeySettingsInterfaceFont),
		v.T(i18n.KeySettingsAppliesToMenusSettingsAnd),
		func() {
			renderFontCombobox(
				tokens,
				"Interface font",
				v.T(i18n.KeySettingsNoMatchingFonts),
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
		v.T(i18n.KeySettingsTerminalFont),
		v.T(i18n.KeySettingsSearchAndPickFromAll),
		func() {
			ui.Dynamic(func() {
				showAll := v.state.ShowAllTermFonts.Get()
				ui.Untrack(func() struct{} {
					renderFontCombobox(
						tokens,
						"Terminal font",
						v.T(i18n.KeySettingsNoMatchingFonts),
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
					v.T(i18n.KeySettingsViewAllAvailableSystemFonts),
					checked,
					func() { v.state.ShowAllTermFonts.Set(!checked) },
				)
				return struct{}{}
			})
		})
	})
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsFontWeight),
		v.T(i18n.KeySettingsControlsMonospaceStrokeWeightIn),
		"Font weight selector",
		240,
		strconv.Itoa(tf.Weight),
		[]selectOption{
			{value: "400", label: v.T(i18n.KeySettingsNormal)},
			{value: "500", label: v.T(i18n.KeySettingsMedium)},
			{value: "600", label: v.T(i18n.KeySettingsSemibold)},
			{value: "700", label: v.T(i18n.KeySettingsBold)},
		},
		intSelectHandler(v.host.SetTerminalFontWeight),
	)
	renderRow(
		tokens,
		v.T(i18n.KeySettingsFontSizePx),
		fmt.Sprintf(v.T(i18n.KeySettingsCurrent0fPxLiveTerminals), tf.Size),
		func() {
			renderStepper(
				tokens,
				"terminal font size",
				fmt.Sprintf("%.0fpx", tf.Size),
				func() { v.host.AdjustTerminalFontSize(-1) },
				func() { v.host.AdjustTerminalFontSize(1) },
			)
			renderChoice(tokens, v.T(i18n.KeySettingsResetToDefault), false, v.host.ResetTerminalFontSize)
		},
	)
	renderRow(
		tokens,
		v.T(i18n.KeySettingsLineHeight),
		v.T(i18n.KeySettingsMultiplierAppliedToTerminalAnd),
		func() {
			renderStepper(
				tokens,
				"line height",
				fmt.Sprintf("%.1f", tf.LineHeight),
				func() { v.host.AdjustTerminalLineHeight(-0.1) },
				func() { v.host.AdjustTerminalLineHeight(0.1) },
			)
			renderChoice(tokens, v.T(i18n.KeySettingsResetToDefault), false, v.host.ResetTerminalLineHeight)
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
		v.T(i18n.KeySettingsEnforceMinimumContrast),
		v.T(i18n.KeySettingsAutomaticallyAdjustsLowContrastTerminal),
		"Enforce minimum contrast selector",
		240,
		contrastVal,
		[]selectOption{
			{value: "0", label: v.T(i18n.KeySettingsNever)},
			{value: "4.5", label: v.T(i18n.KeySettingsStandardAa451)},
			{value: "7", label: v.T(i18n.KeySettingsHighAaa701)},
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
		v.T(i18n.KeySettingsEnableFontLigatures),
		v.T(i18n.KeySettingsRenderProgrammingLigaturesSuchAs),
		"Enable font ligatures",
		st.TerminalFontLigaturesEnabled(),
		v.host.ToggleTerminalFontLigatures,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeySettingsCursor))
	renderRow(
		tokens,
		v.T(i18n.KeySettingsCursorType),
		v.T(i18n.KeySettingsAppliedToNewTerminalSessions),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Cursor type",
				Selected: string(curCursor),
				Options: []kit.SegmentedOption{
					{ID: string(config.CursorBar), Label: v.T(i18n.KeySettingsBar), A11y: "Cursor type Bar"},
					{ID: string(config.CursorBlock), Label: v.T(i18n.KeySettingsBlock), A11y: "Cursor type Block"},
					{ID: string(config.CursorUnderline), Label: v.T(i18n.KeySettingsUnderline), A11y: "Cursor type Underline"},
				},
				OnSelect: func(id string) {
					v.host.SetCursorType(config.CursorStyle(id))
				},
			})
		},
	)
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsBlinkingCursor),
		v.T(i18n.KeySettingsEnableCursorBlinkingByDefault),
		"Blinking cursor",
		st.CursorBlinkEnabled(),
		v.host.ToggleCursorBlink,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeySettingsTabsPadding))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsShowTabIndicators),
		v.T(i18n.KeySettingsDisplayStatusDotsOnTabs),
		"Show tab indicators",
		st.ShowTabIndicatorsEnabled(),
		v.host.ToggleShowTabIndicators,
	)
	renderRow(
		tokens,
		v.T(i18n.KeySettingsTabCloseButtonPosition),
		v.T(i18n.KeySettingsPlaceTheTabCloseIcon),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Tab close button position",
				Selected: string(curClosePos),
				Options: []kit.SegmentedOption{
					{ID: string(config.TabCloseRight), Label: v.T(i18n.KeySettingsRight), A11y: "Tab close button Right"},
					{ID: string(config.TabCloseLeft), Label: v.T(i18n.KeySettingsLeft), A11y: "Tab close button Left"},
				},
				OnSelect: func(id string) {
					v.host.SetTabClosePosition(config.TabClosePosition(id))
				},
			})
		},
	)
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsNewTabPlacement),
		v.T(i18n.KeySettingsInsertNewTabsAtThe),
		"New tab placement selector",
		240,
		string(curTabPlace),
		[]selectOption{
			{value: string(config.NewTabAfterAll), label: v.T(i18n.KeySettingsAfterAllTabs)},
			{value: string(config.NewTabAfterCurrent), label: v.T(i18n.KeySettingsAfterCurrentTab)},
		},
		func(val string) { v.host.SetNewTabPlacement(config.NewTabPlacement(val)) },
	)
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsTerminalPadding),
		v.T(i18n.KeySettingsViewportPaddingAroundEachTerminal),
		"Terminal padding selector",
		240,
		strconv.Itoa(curPadding),
		[]selectOption{
			{value: "0", label: v.T(i18n.KeySettingsN0PxNone)},
			{value: "4", label: v.T(i18n.KeySettingsN4PxCompact)},
			{value: "6", label: v.T(i18n.KeySettingsN6PxDefault)},
			{value: "12", label: v.T(i18n.KeySettingsN12PxComfortable)},
			{value: "16", label: v.T(i18n.KeySettingsN16PxSpacious)},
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

	renderPageEyebrow(tokens, v.T(i18n.KeySettingsCode))
	renderFirstHeading(tokens, v.T(i18n.KeySettingsEditorFiles))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsOpenFilesSidebarItemsWith),
		v.T(i18n.KeySettingsWhenOffClickingAFile),
		"Open Files sidebar items externally",
		st.OpenFilesExternally,
		v.host.ToggleOpenFilesExternally,
	)
	renderRow(
		tokens,
		v.T(i18n.KeySettingsCodeEditorLineNumbers),
		v.T(i18n.KeySettingsControlsLineNumberDisplayIn),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Code editor line numbers",
				Selected: string(lineNums),
				Options: []kit.SegmentedOption{
					{ID: string(config.LineNumbersAbsolute), Label: v.T(i18n.KeySettingsAbsolute), A11y: "Line numbers Absolute"},
					{ID: string(config.LineNumbersRelative), Label: v.T(i18n.KeySettingsRelative), A11y: "Line numbers Relative"},
					{ID: string(config.LineNumbersOff), Label: v.T(i18n.KeySettingsOff), A11y: "Line numbers Off"},
				},
				OnSelect: func(id string) {
					v.host.SetEditorLineNumbers(config.EditorLineNumbers(id))
				},
			})
		},
	)
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsWordWrapInCodePreview),
		v.T(i18n.KeySettingsSoftWrapLongLinesIn),
		"Word wrap in code preview",
		st.PreviewWordWrap,
		v.host.TogglePreviewWordWrap,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeyGitReviewTitle))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsWordWrapInGitReview),
		v.T(i18n.KeySettingsSoftWrapLongDiffLines),
		"Word wrap in Git Review",
		st.ReviewWordWrap,
		v.host.ToggleReviewWordWrap,
	)
	renderRow(
		tokens,
		v.T(i18n.KeySettingsGitReviewDiffLayout),
		v.T(i18n.KeySettingsChooseUnifiedInlineDiffOr),
		func() {
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   tokens,
				Label:    "Git Review diff layout",
				Selected: string(diffLayout),
				Options: []kit.SegmentedOption{
					{ID: string(config.DiffLayoutUnified), Label: v.T(i18n.KeySettingsUnified), A11y: "Diff layout Unified"},
					{ID: string(config.DiffLayoutSplit), Label: v.T(i18n.KeySettingsSplit), A11y: "Diff layout Split"},
				},
				OnSelect: func(id string) {
					v.host.SetReviewDiffLayout(config.DiffLayout(id))
				},
			})
		},
	)
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsAutoCollapseDiffAboveLines),
		v.T(i18n.KeySettingsCollapseFileDiffsExceedingThis),
		"Auto-collapse diff selector",
		240,
		strconv.Itoa(autoCollapse),
		[]selectOption{
			{value: "0", label: v.T(i18n.KeySettingsN0CollapseAll)},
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

	renderPageEyebrow(tokens, v.T(i18n.KeySettingsFeatures))
	renderFirstHeading(tokens, v.T(i18n.KeySettingsSectionGeneral))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsRestoreTabsOnStartup),
		v.T(i18n.KeySettingsReopenTabsFromYourPrevious),
		"Restore tabs on startup",
		st.RestoreSessionEnabled(),
		v.host.ToggleRestoreSessionOnStartup,
	)
	renderRow(
		tokens,
		v.T(i18n.KeySettingsLinesScrolledByMouseWheel),
		v.T(i18n.KeySettingsScalesDiscreteMouseWheelScrolling),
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

	renderHeading(tokens, v.T(i18n.KeySettingsSession))
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsScrollbackBudgetPerTerminal),
		v.T(i18n.KeySettingsMemoryLimitPerTerminalUp),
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
		v.T(i18n.KeySettingsDefaultShellForNewSessions),
		v.T(i18n.KeySettingsSelectTheStartupShellFor),
		"Default shell selector",
		260,
		curShell,
		v.detectedStartupShellOptions(),
		v.host.SetStartupShell,
	)
	if curShell == "custom" {
		v.renderInputApplyRow(
			tokens,
			v.T(i18n.KeySettingsCustomShellExecutable),
			"",
			v.T(i18n.KeySettingsExecutablePath),
			"Custom shell executable path",
			v.state.CustomShellInput,
			v.host.ApplyCustomShellPath,
		)
	}
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsWorkingDirectoryForNewSessions),
		v.T(i18n.KeySettingsInitialDirectoryForNewlyOpened),
		"Working directory selector",
		260,
		string(cwdMode),
		[]selectOption{
			{value: string(config.WorkingDirPrevious), label: v.T(i18n.KeySettingsPreviousSessionSDirectory)},
			{value: string(config.WorkingDirHome), label: v.T(i18n.KeySettingsHomeDirectory)},
			{value: string(config.WorkingDirCustom), label: v.T(i18n.KeySettingsCustomDirectory)},
		},
		func(val string) { v.host.SetWorkingDirMode(config.WorkingDirMode(val)) },
	)
	if cwdMode == config.WorkingDirCustom {
		v.renderInputApplyRow(
			tokens,
			v.T(i18n.KeySettingsCustomDirectoryPath),
			"",
			v.T(i18n.KeyCommonDirectoryPath),
			"Custom working directory path",
			v.state.CustomCWDInput,
			v.host.ApplyCustomWorkingDir,
		)
	}
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsEnableReopeningOfClosedSessions),
		v.T(i18n.KeySettingsRememberRecentlyClosedTabsSo),
		"Enable reopening of closed sessions",
		st.UndoCloseTabEnabled(),
		v.host.ToggleUndoCloseEnabled,
	)
	if st.UndoCloseTabEnabled() {
		renderRow(tokens, v.T(i18n.KeySettingsUndoHistoryDepth), "", func() {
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
		v.T(i18n.KeySettingsShellIntegration),
		v.T(i18n.KeySettingsAutomaticallyTrackTheCurrentDirectory),
		"Shell integration",
		st.ShellIntegrationEnabled(),
		v.host.ToggleShellIntegration,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeySettingsKeysMouse))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsOptionAltKeyIsMeta),
		v.T(i18n.KeySettingsSendEscMetaPrefixFor),
		"Option/Alt as Meta",
		st.OptionAsAlt,
		v.host.ToggleOptionAsAlt,
	)
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsMiddleClickToPaste),
		v.T(i18n.KeySettingsPasteClipboardContentsOnMiddle),
		"Middle-click to paste",
		st.MiddleClickPasteEnabled(),
		v.host.ToggleMiddleClickPaste,
	)
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsRightClickAction),
		v.T(i18n.KeySettingsActionPerformedOnBareRight),
		"Right-click action selector",
		260,
		string(rightClick),
		[]selectOption{
			{value: string(config.RightClickContextMenu), label: v.T(i18n.KeySettingsOpenTheContextMenu)},
			{value: string(config.RightClickPaste), label: v.T(i18n.KeySettingsPasteFromTheClipboard)},
			{value: string(config.RightClickCopyOrPaste), label: v.T(i18n.KeySettingsCopyOrPaste)},
			{value: string(config.RightClickCopy), label: v.T(i18n.KeySettingsCopySelection)},
		},
		func(val string) { v.host.SetRightClickAction(config.RightClickAction(val)) },
	)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeySettingsTerminal))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsCopyOnSelect),
		v.T(i18n.KeySettingsAutomaticallyCopyHighlightedTerminalText),
		"Copy on select",
		st.CopyOnSelectEnabled(),
		v.host.ToggleCopyOnSelect,
	)
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsTerminalClipboardAccess),
		v.T(i18n.KeySettingsControlWhetherTerminalProgramsMay),
		"Clipboard access selector",
		260,
		string(clipPolicy),
		[]selectOption{
			{value: string(config.ClipboardDeny), label: v.T(i18n.KeyCommonDeny)},
			{value: string(config.ClipboardWriteOnly), label: v.T(i18n.KeySettingsWriteOnly)},
			{value: string(config.ClipboardReadWrite), label: v.T(i18n.KeySettingsReadAndWrite)},
		},
		func(val string) { v.host.SetClipboardPolicy(config.ClipboardPolicy(val)) },
	)
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsShowProcessExitMessage),
		v.T(i18n.KeySettingsShowASubtleStatusLine),
		"Show process exit message",
		st.ShowExitMessage,
		v.host.ToggleShowExitMessage,
	)
	renderDivider(tokens)

	renderHeading(tokens, v.T(i18n.KeySettingsSystem))
	backendOpts := []selectOption{
		{value: string(config.GraphicsBackendAuto), label: v.T(i18n.KeySettingsDefaultAuto)},
		{value: string(config.GraphicsBackendCPU), label: v.T(i18n.KeySettingsCpuSoftware0GpuVram)},
	}
	backendDesc := v.T(i18n.KeySettingsChooseAutomaticNativeGpuAcceleration)
	currentBackend := st.EffectiveGraphicsBackend()
	if runtime.GOOS == "windows" {
		backendOpts = []selectOption{
			{value: string(config.GraphicsBackendAuto), label: v.T(i18n.KeySettingsDirect3d11Auto)},
			{value: string(config.GraphicsBackendD3D11LowPower), label: v.T(i18n.KeySettingsDirect3d11LowPowerIgpu)},
			{value: string(config.GraphicsBackendD3D11), label: v.T(i18n.KeySettingsDirect3d11PrimaryGpu)},
			{value: string(config.GraphicsBackendD3D11WARP), label: v.T(i18n.KeySettingsDirect3d11WarpSoftware)},
			{value: string(config.GraphicsBackendCPU), label: v.T(i18n.KeySettingsCpuSoftware0GpuVram)},
		}
		backendDesc = v.T(i18n.KeySettingsWindowsUsesNativeDirect3d11)
	} else if currentBackend != config.GraphicsBackendCPU {
		currentBackend = config.GraphicsBackendAuto
	}
	renderSelectRow(
		tokens,
		v.T(i18n.KeySettingsGraphicsBackend),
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
			v.T(i18n.KeySettingsPreferIntegratedLowPowerGpu),
			v.T(i18n.KeySettingsPreferTheIntegratedLowPower),
			"Prefer integrated GPU",
			st.PreferLowPowerGPUEnabled(),
			v.host.TogglePreferLowPowerGPU,
		)
	}
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsHotUpdateAutoSwap),
		v.T(i18n.KeySettingsHotUpdateAutoSwapDesc),
		"Auto-swap GUI updates in background",
		st.HotUpdateAutoSwap,
		v.host.ToggleHotUpdateAutoSwap,
	)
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
			ui.Text(v.T(i18n.KeySettingsGraphicsBackendChangesApplyAfter)).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
			)
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    v.T(i18n.KeySettingsHotSwapNow),
				Label:   v.T(i18n.KeySettingsHotSwapNow),
				Icon:    icons.Refresh,
				Variant: kit.ButtonPrimary,
				Compact: true,
				OnClick: v.host.TriggerSelfHotSwap,
			})
		})
	})
}

func (v viewRenderer) renderADESection(tokens kit.Tokens) {
	st := v.host.Snapshot().Settings

	renderPageEyebrow(tokens, v.T(i18n.KeySettingsAdePlugins))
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
	renderChatSizeSlider := func(
		titleKey, descKey i18n.Key,
		sliderLabel string,
		spec config.ChatSizeSpec,
		curPX int,
		curFull bool,
		fullLabel string,
		onSelect func(string),
	) {
		steps := spec.SliderSteps()
		maxVal := float64(spec.MaxPX)
		curVal := float64(curPX)
		if spec.AllowFull {
			maxVal = float64(spec.MaxPX + spec.StepPX)
			if curFull {
				curVal = maxVal
			}
		}
		initFrac := spec.FracForResolved(curPX, curFull)
		formatVal := func(px int, full bool) string {
			if full && spec.AllowFull {
				return fullLabel
			}
			return fmt.Sprintf("%dpx", px)
		}
		renderRow(tokens, v.tr.T(titleKey), v.tr.T(descKey), func() {
			renderSliderControl(tokens, sliderControlProps{
				Label:      sliderLabel,
				Min:        float64(spec.MinPX),
				Max:        maxVal,
				Value:      curVal,
				Step:       float64(spec.StepPX),
				Frac:       initFrac,
				TrackWidth: 180,
				SnapFrac: func(f float32) float32 {
					return spec.FracForIndex(spec.IndexForFrac(f))
				},
				FormatValue: func(f float32) string {
					if f == initFrac {
						return formatVal(curPX, curFull)
					}
					px, full := spec.ResolvedForIndex(spec.IndexForFrac(f))
					return formatVal(px, full)
				},
				OnChange: func(f float32) {
					onSelect(spec.ValueForIndex(spec.IndexForFrac(f)))
				},
				OnStep: func(curFrac float32, dir int) float32 {
					nextIdx := min(max(spec.IndexForFrac(curFrac)+dir, 0), steps)
					onSelect(spec.ValueForIndex(nextIdx))
					return spec.FracForIndex(nextIdx)
				},
				OnEdge: func(end bool) float32 {
					idx := 0
					if end {
						idx = steps
					}
					onSelect(spec.ValueForIndex(idx))
					return spec.FracForIndex(idx)
				},
			})
		})
	}
	curWidthPX, curWidthFull := config.ResolveChatContentWidthPX(st.EffectiveChatContentWidth())
	renderChatSizeSlider(
		i18n.KeySettingsChatContentWidth,
		i18n.KeySettingsChatContentWidthDesc,
		"Chat transcript width slider",
		config.ChatContentWidthSpec,
		curWidthPX,
		curWidthFull,
		v.T(i18n.KeySettingsFull),
		v.host.SetChatContentWidth,
	)
	renderExpandRow := func(titleKey, descKey i18n.Key, sliderLabel, raw string, spec config.ChatSizeSpec, onSelect func(string)) {
		px, full := config.ResolveChatExpandHeightPX(raw, spec)
		renderChatSizeSlider(
			titleKey, descKey, sliderLabel, spec, px, full,
			v.tr.T(i18n.KeySettingsChatExpandFull), onSelect,
		)
	}
	renderExpandRow(
		i18n.KeySettingsChatStepsExpandHeight,
		i18n.KeySettingsChatStepsExpandHeightDesc,
		"Agent steps height slider",
		st.EffectiveChatStepsExpandHeight(),
		config.ChatStepsExpandSpec,
		v.host.SetChatStepsExpandHeight,
	)
	renderExpandRow(
		i18n.KeySettingsChatThinkingExpandHeight,
		i18n.KeySettingsChatThinkingExpandHeightDesc,
		"Thinking block height slider",
		st.EffectiveChatThinkingExpandHeight(),
		config.ChatThinkingExpandSpec,
		v.host.SetChatThinkingExpandHeight,
	)
	renderExpandRow(
		i18n.KeySettingsChatToolOutputExpandHeight,
		i18n.KeySettingsChatToolOutputExpandHeightDesc,
		"Command output height slider",
		st.EffectiveChatToolOutputExpandHeight(),
		config.ChatToolOutputExpandSpec,
		v.host.SetChatToolOutputExpandHeight,
	)
	renderExpandRow(
		i18n.KeySettingsChatInlineDiffExpandHeight,
		i18n.KeySettingsChatInlineDiffExpandHeightDesc,
		"Inline diff height slider",
		st.EffectiveChatInlineDiffExpandHeight(),
		config.ChatInlineDiffExpandSpec,
		v.host.SetChatInlineDiffExpandHeight,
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
	renderHeading(tokens, v.T(i18n.KeySettingsBotsHeading))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsBotsEnabled),
		v.T(i18n.KeySettingsBotsEnabledDesc),
		"Enable Bots plugin",
		st.BotsEnabled,
		v.host.ToggleBotsEnabled,
	)
	renderToggleRowState(
		tokens,
		v.T(i18n.KeySettingsBotsKeepDaemonAlive),
		v.T(i18n.KeySettingsBotsKeepDaemonAliveDesc),
		"Keep background daemon alive",
		st.BotsKeepDaemonAlive,
		!st.BotsEnabled,
		v.host.ToggleBotsKeepDaemonAlive,
	)
	renderToggleRowState(
		tokens,
		v.T(i18n.KeySettingsBotsAutoApproveUI),
		v.T(i18n.KeySettingsBotsAutoApproveUIDesc),
		"Auto-approve Bot UI actions",
		st.BotsAutoApproveUIActions,
		!st.BotsEnabled,
		v.host.ToggleBotsAutoApproveUIActions,
	)

	v.renderBotPluginsSection(tokens, st)
	v.renderLiveMonitoringSettings(tokens, st)

	renderDivider(tokens)
	renderHeading(tokens, v.T(i18n.KeySettingsSelfControlHeading))
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsSelfControlEnabled),
		v.T(i18n.KeySettingsSelfControlEnabledDesc),
		"Enable Agent Self-Control plugin",
		st.AgentSelfControlPluginEnabled,
		v.host.ToggleAgentSelfControlPlugin,
	)
	externalEnabled := st.EffectiveAgentSelfControlExternalClients()
	renderToggleRowState(
		tokens,
		v.T(i18n.KeySettingsSelfControlExternalClients),
		v.T(i18n.KeySettingsSelfControlExternalClientsDesc),
		"Allow external local clients",
		externalEnabled,
		!st.AgentSelfControlPluginEnabled,
		v.host.ToggleAgentSelfControlExternalClients,
	)
	if externalEnabled {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(2, 0, 8, 0),
			s.Align(s.Center),
			s.Gap(8),
			s.Wrap(true),
		).Children(func() {
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    v.T(i18n.KeySettingsSelfControlCopyConfig),
				Label:   "Copy Agent Self-Control config",
				Icon:    icons.Copy,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: v.host.CopyAgentSelfControlConfig,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    v.T(i18n.KeySettingsSelfControlResetToken),
				Label:   "Reset Agent Self-Control token",
				Icon:    icons.Refresh,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: v.host.ResetAgentSelfControlToken,
			})
			ui.Dynamic(func() {
				fb := v.state.SelfControlFeedback.Get()
				if fb == "" {
					return
				}
				kit.Badge(kit.BadgeProps{
					Tokens: tokens,
					Text:   v.T(fb),
					Tone:   kit.BadgeSuccess,
					RenderIcon: func() {
						icons.Render(icons.Check, kit.IconSizeMicro)
					},
				})
			})
		})
	}

	renderDivider(tokens)
	diag := v.host.ADEDiagnostics()
	renderHeading(tokens, v.T(i18n.KeySettingsOnDemandAdeModules))
	statusLabel := v.T(i18n.KeySettingsIdleZeroBackgroundOverhead)
	statusBadgeText := v.T(i18n.KeyCommonIdle)
	statusTone := kit.BadgeSuccess
	if !diag.BasicModeClean {
		statusLabel = v.T(i18n.KeySettingsActive)
		statusBadgeText = v.T(i18n.KeySettingsActive)
		statusTone = kit.BadgeAccent
	}
	renderRow(
		tokens,
		v.T(i18n.KeySettingsRuntimeOverheadStatus),
		fmt.Sprintf(v.T(i18n.KeySettingsSDOptionalProcessesD), statusLabel, diag.OptionalProcesses),
		func() {
			kit.Badge(kit.BadgeProps{
				Tokens: tokens,
				Text:   statusBadgeText,
				Tone:   statusTone,
			})
			renderChoice(tokens, v.T(i18n.KeySettingsDeactivateAllOptional), false, func() {
				v.host.DeactivateAllOptional()
			})
		},
	)
	renderRow(
		tokens,
		v.T(i18n.KeySettingsApprovalsPanel),
		v.T(i18n.KeySettingsOpenL2L3GovernanceWorktree),
		func() {
			renderChoice(tokens, v.T(i18n.KeySettingsOpenApprovals), false, func() {
				v.host.CloseSettings()
				v.host.OpenApprovalsPane()
			})
		},
	)

	v.renderRemoteChannelsSection(tokens)
	v.renderFactoryPluginSection(tokens, st)
}

var (
	factoryMonthlyTokenStops = []int64{
		0, 1_000_000, 5_000_000, 10_000_000, 25_000_000,
		50_000_000, 100_000_000, 250_000_000, 500_000_000, 1_000_000_000,
	}
	factoryMonthlyTurnStops = []int64{
		0, 100, 250, 500, 1_000, 2_500, 5_000, 10_000, 25_000, 50_000,
	}
)

func (v viewRenderer) factoryStateBadge(status FactoryPluginStatus, enabled bool) (string, kit.BadgeTone) {
	state := strings.ToLower(strings.TrimSpace(status.State))
	if !status.Installed && state == "not_installed" {
		return v.T(i18n.KeySettingsFactoryNotInstalled), kit.BadgeMuted
	}
	switch state {
	case "connected", "online", "running":
		return v.T(i18n.KeySettingsFactoryStatusConnected), kit.BadgeSuccess
	case "connecting":
		return v.T(i18n.KeySettingsFactoryStatusConnecting), kit.BadgeWarning
	case "draining":
		return v.T(i18n.KeySettingsFactoryStatusDraining), kit.BadgeWarning
	case "error":
		return v.T(i18n.KeySettingsFactoryStatusError), kit.BadgeError
	default:
		if enabled && status.Running {
			return v.T(i18n.KeySettingsFactoryStatusConnected), kit.BadgeSuccess
		}
		return v.T(i18n.KeySettingsFactoryStatusDisconnected), kit.BadgeMuted
	}
}

func (v viewRenderer) factorySafetyHint(preset string) string {
	switch config.NormalizeFactorySafetyPreset(preset) {
	case config.FactorySafetyStrict:
		return v.T(i18n.KeySettingsFactorySafetyStrictHint)
	case config.FactorySafetyPermissive:
		return v.T(i18n.KeySettingsFactorySafetyPermissiveHint)
	default:
		return v.T(i18n.KeySettingsFactorySafetyBalancedHint)
	}
}

func nearestStopIndex(stops []int64, val int64) int {
	if len(stops) == 0 {
		return 0
	}
	bestIdx := 0
	bestDist := int64(math.MaxInt64)
	for i, sVal := range stops {
		d := val - sVal
		if d < 0 {
			d = -d
		}
		if d < bestDist {
			bestDist = d
			bestIdx = i
		}
	}
	return bestIdx
}

func stopIndexForFrac(stops []int64, frac float32) int {
	if len(stops) <= 1 {
		return 0
	}
	clamped := min(max(frac, 0), 1)
	idx := int(math.Round(float64(clamped) * float64(len(stops)-1)))
	return min(max(idx, 0), len(stops)-1)
}

func stopFracForIndex(stops []int64, idx int) float32 {
	if len(stops) <= 1 {
		return 0
	}
	idx = min(max(idx, 0), len(stops)-1)
	return float32(idx) / float32(len(stops)-1)
}

func formatFactoryQuotaStop(tr *i18n.Translator, val int64) string {
	if val <= 0 {
		return tr.T(i18n.KeyFactoryQuotaUnlimited)
	}
	switch {
	case val >= 1_000_000_000 && val%1_000_000_000 == 0:
		return fmt.Sprintf("%dB", val/1_000_000_000)
	case val >= 1_000_000 && val%1_000_000 == 0:
		return fmt.Sprintf("%dM", val/1_000_000)
	case val >= 1_000 && val%1_000 == 0:
		return fmt.Sprintf("%dk", val/1_000)
	case val >= 1_000:
		return fmt.Sprintf("%.1fk", float64(val)/1_000)
	default:
		return strconv.FormatInt(val, 10)
	}
}

func (v viewRenderer) renderFactoryPluginSection(tokens kit.Tokens, st config.Settings) {
	p := tokens.Palette
	compact := kit.CompactFontSize(tokens.UIFont)
	cfg := st.EffectiveFactoryPlugin()

	applyCfg := func(mutate func(*config.FactoryPluginConfig)) {
		next := v.host.Snapshot().Settings.EffectiveFactoryPlugin()
		if v.state.FactoryPricingPath != nil {
			next.PricingTablePath = strings.TrimSpace(v.state.FactoryPricingPath.Peek())
		}
		if mutate != nil {
			mutate(&next)
		}
		v.host.UpdateFactoryPluginConfig(next)
	}

	renderDivider(tokens)
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(12),
		s.Margin(20, 0, 4, 0),
	).Children(func() {
		renderUIText(
			tokens,
			v.T(i18n.KeySettingsFactoryHeading),
			tokens.UIFont.Size+3,
			kit.Color(p.TextMain),
			s.FontWeight(s.Semibold),
			s.NoWrap(true),
		)
		kit.Button(kit.ButtonProps{
			Tokens:  tokens,
			Text:    v.T(i18n.KeySettingsFactoryRefresh),
			Label:   "Refresh Factory plugin",
			Icon:    icons.Refresh,
			Variant: kit.ButtonSecondary,
			Compact: true,
			OnClick: v.host.RefreshFactoryPlugin,
		})
	})
	renderUIText(tokens, v.T(i18n.KeySettingsFactoryDesc), compact, kit.Color(p.TextSub), s.Margin(0, 0, 8, 0))

	renderSettingsCard(tokens, "Software Factory plugin card", 14, 16, 10, func() {
		ui.Dynamic(func() {
			status := v.state.FactoryStatus.Get()
			busy := v.state.FactoryBusy.Get()
			stateText, stateTone := v.factoryStateBadge(status, cfg.Enabled)

			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
			).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true), s.Grow(1), s.MinWidth(0)).Children(func() {
					renderUIText(tokens, v.T(i18n.KeySettingsFactoryEnable), compact, kit.Color(p.TextMain), s.FontWeight(s.Semibold))
					kit.Badge(kit.BadgeProps{Tokens: tokens, Text: stateText, Tone: stateTone})
					if strings.TrimSpace(status.PluginVersion) != "" {
						kit.Badge(kit.BadgeProps{Tokens: tokens, Text: status.PluginVersion, Tone: kit.BadgeMuted, Tabular: true})
					}
				})
				renderToggleState(tokens, "Enable Factory plugin", cfg.Enabled, busy, func() {
					applyCfg(func(c *config.FactoryPluginConfig) { c.Enabled = !c.Enabled })
				})
			})
			renderUIText(tokens, v.T(i18n.KeySettingsFactoryEnableDesc), kit.MicroFontMinSize, kit.Color(p.TextSub))
			if !status.Installed && strings.EqualFold(strings.TrimSpace(status.State), "not_installed") {
				renderUIText(tokens, v.T(i18n.KeySettingsFactoryNotInstalledDesc), kit.MicroFontMinSize, kit.Color(p.TextHint))
			}
			if strings.TrimSpace(status.LastError) != "" {
				renderErrorTextOn(tokens, status.LastError, p.Surface1)
			}
		})

		if !cfg.Enabled {
			return
		}

		preset := cfg.EffectiveSafetyPreset()
		renderRow(
			tokens,
			v.T(i18n.KeySettingsFactorySafetyPreset),
			v.T(i18n.KeySettingsFactorySafetyPresetDesc)+" "+v.factorySafetyHint(preset),
			func() {
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   tokens,
					Label:    "Factory safety preset",
					Selected: preset,
					Compact:  true,
					Options: []kit.SegmentedOption{
						{
							ID:    config.FactorySafetyStrict,
							Label: v.T(i18n.KeySettingsFactorySafetyStrict),
							A11y:  "Factory safety strict",
						},
						{
							ID:    config.FactorySafetyBalanced,
							Label: v.T(i18n.KeySettingsFactorySafetyBalanced),
							A11y:  "Factory safety balanced",
						},
						{
							ID:    config.FactorySafetyPermissive,
							Label: v.T(i18n.KeySettingsFactorySafetyPermissive),
							A11y:  "Factory safety permissive",
						},
					},
					OnSelect: func(id string) {
						applyCfg(func(c *config.FactoryPluginConfig) {
							c.SafetyPreset = config.NormalizeFactorySafetyPreset(id)
						})
					},
				})
			},
		)

		renderToggleRow(
			tokens,
			v.T(i18n.KeySettingsFactoryAllowWorkerApprovals),
			v.T(i18n.KeySettingsFactoryAllowWorkerApprovalsDesc),
			"Allow Factory worker approvals",
			cfg.AllowWorkerApprovals,
			func() {
				applyCfg(func(c *config.FactoryPluginConfig) { c.AllowWorkerApprovals = !c.AllowWorkerApprovals })
			},
		)
		renderToggleRow(
			tokens,
			v.T(i18n.KeySettingsFactoryAllowFeishuL3),
			v.T(i18n.KeySettingsFactoryAllowFeishuL3Desc),
			"Allow Feishu L3 factory approvals",
			cfg.AllowFeishuL3Approval,
			func() {
				applyCfg(func(c *config.FactoryPluginConfig) { c.AllowFeishuL3Approval = !c.AllowFeishuL3Approval })
			},
		)

		curConc := cfg.EffectiveMaxConcurrent()
		concSpan := float32(config.MaxFactoryMaxConcurrent - config.MinFactoryMaxConcurrent)
		concFrac := float32(curConc-config.MinFactoryMaxConcurrent) / concSpan
		concFromFrac := func(f float32) int {
			clamped := min(max(f, 0), 1)
			val := config.MinFactoryMaxConcurrent + int(math.Round(float64(clamped)*float64(concSpan)))
			return min(max(val, config.MinFactoryMaxConcurrent), config.MaxFactoryMaxConcurrent)
		}
		renderRow(
			tokens,
			v.T(i18n.KeySettingsFactoryDefaultConcurrency),
			v.T(i18n.KeySettingsFactoryDefaultConcurrencyDesc),
			func() {
				renderSliderControl(tokens, sliderControlProps{
					Label:      "Factory max concurrent slider",
					Min:        float64(config.MinFactoryMaxConcurrent),
					Max:        float64(config.MaxFactoryMaxConcurrent),
					Value:      float64(curConc),
					Step:       1,
					Frac:       concFrac,
					TrackWidth: 180,
					SnapFrac: func(f float32) float32 {
						return float32(concFromFrac(f)-config.MinFactoryMaxConcurrent) / concSpan
					},
					FormatValue: func(f float32) string {
						return strconv.Itoa(concFromFrac(f))
					},
					OnChange: func(f float32) {
						nextVal := concFromFrac(f)
						applyCfg(func(c *config.FactoryPluginConfig) { c.DefaultMaxConcurrent = nextVal })
					},
					OnStep: func(curFrac float32, dir int) float32 {
						nextVal := min(max(concFromFrac(curFrac)+dir, config.MinFactoryMaxConcurrent), config.MaxFactoryMaxConcurrent)
						applyCfg(func(c *config.FactoryPluginConfig) { c.DefaultMaxConcurrent = nextVal })
						return float32(nextVal-config.MinFactoryMaxConcurrent) / concSpan
					},
					OnEdge: func(end bool) float32 {
						nextVal := config.MinFactoryMaxConcurrent
						if end {
							nextVal = config.MaxFactoryMaxConcurrent
						}
						applyCfg(func(c *config.FactoryPluginConfig) { c.DefaultMaxConcurrent = nextVal })
						return float32(nextVal-config.MinFactoryMaxConcurrent) / concSpan
					},
				})
			},
		)

		renderStopSlider := func(
			titleKey, descKey i18n.Key,
			label string,
			stops []int64,
			curVal int64,
			assign func(*config.FactoryPluginConfig, int64),
		) {
			initIdx := nearestStopIndex(stops, curVal)
			initFrac := stopFracForIndex(stops, initIdx)
			maxIdx := len(stops) - 1
			renderRow(tokens, v.T(titleKey), v.T(descKey), func() {
				renderSliderControl(tokens, sliderControlProps{
					Label:      label,
					Min:        0,
					Max:        float64(maxIdx),
					Value:      float64(initIdx),
					Step:       1,
					Frac:       initFrac,
					TrackWidth: 180,
					SnapFrac: func(f float32) float32 {
						return stopFracForIndex(stops, stopIndexForFrac(stops, f))
					},
					FormatValue: func(f float32) string {
						if f == initFrac {
							return formatFactoryQuotaStop(v.tr, curVal)
						}
						return formatFactoryQuotaStop(v.tr, stops[stopIndexForFrac(stops, f)])
					},
					OnChange: func(f float32) {
						val := stops[stopIndexForFrac(stops, f)]
						applyCfg(func(c *config.FactoryPluginConfig) { assign(c, val) })
					},
					OnStep: func(curFrac float32, dir int) float32 {
						nextIdx := min(max(stopIndexForFrac(stops, curFrac)+dir, 0), maxIdx)
						applyCfg(func(c *config.FactoryPluginConfig) { assign(c, stops[nextIdx]) })
						return stopFracForIndex(stops, nextIdx)
					},
					OnEdge: func(end bool) float32 {
						idx := 0
						if end {
							idx = maxIdx
						}
						applyCfg(func(c *config.FactoryPluginConfig) { assign(c, stops[idx]) })
						return stopFracForIndex(stops, idx)
					},
				})
			})
		}

		ui.Dynamic(func() {
			advOpen := v.state.FactoryAdvancedOpen != nil && v.state.FactoryAdvancedOpen.Get()
			chev := icons.ChevronRight
			if advOpen {
				chev = icons.ChevronDown
			}
			ui.Column().Style(s.Width(s.Fill), s.Gap(8), s.Margin(4, 0, 0, 0)).Children(func() {
				ui.ButtonBase().Label("Toggle Factory advanced settings").Expanded(advOpen).OnClick(func() {
					if v.state.FactoryAdvancedOpen != nil {
						v.state.FactoryAdvancedOpen.Set(!v.state.FactoryAdvancedOpen.Peek())
					}
				}).Style(
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(4, 0),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Cursor(s.CursorPointer),
				).Children(func() {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(chev, kit.IconSizeMicro)
					})
					renderUIText(
						tokens,
						v.T(i18n.KeySettingsFactoryAdvancedToggle),
						kit.CompactFontSize(tokens.UIFont),
						kit.Color(p.TextSub),
						s.FontWeight(s.Medium),
					)
				})
				if !advOpen {
					return
				}
				renderToggleRow(
					tokens,
					v.T(i18n.KeySettingsFactoryStrictDurability),
					v.T(i18n.KeySettingsFactoryStrictDurabilityDesc),
					"Factory SQLite strict durability",
					cfg.StrictDurability,
					func() {
						applyCfg(func(c *config.FactoryPluginConfig) { c.StrictDurability = !c.StrictDurability })
					},
				)
				renderToggleRow(
					tokens,
					v.T(i18n.KeySettingsFactoryLitestreamMode),
					v.T(i18n.KeySettingsFactoryLitestreamModeDesc),
					"Factory Litestream mode",
					cfg.LitestreamMode,
					func() {
						applyCfg(func(c *config.FactoryPluginConfig) { c.LitestreamMode = !c.LitestreamMode })
					},
				)
				renderStopSlider(
					i18n.KeySettingsFactoryDefaultMonthlyTokens,
					i18n.KeySettingsFactoryDefaultMonthlyTokensDesc,
					"Factory monthly tokens slider",
					factoryMonthlyTokenStops,
					cfg.EffectiveMonthlyWeightedTokens(),
					func(c *config.FactoryPluginConfig, val int64) { c.DefaultMonthlyWeightedTokens = val },
				)
				renderStopSlider(
					i18n.KeySettingsFactoryDefaultMonthlyTurns,
					i18n.KeySettingsFactoryDefaultMonthlyTurnsDesc,
					"Factory monthly turns slider",
					factoryMonthlyTurnStops,
					cfg.EffectiveMonthlyTurns(),
					func(c *config.FactoryPluginConfig, val int64) { c.DefaultMonthlyTurns = val },
				)
				renderRow(
					tokens,
					v.T(i18n.KeySettingsFactoryPricingTablePath),
					v.T(i18n.KeySettingsFactoryPricingTablePathDesc),
					func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							renderFlexTextInput(
								tokens,
								v.state.FactoryPricingPath,
								"pricing.json",
								"Factory pricing table path",
								180,
								func() { applyCfg(nil) },
							)
							kit.Button(kit.ButtonProps{
								Tokens:   tokens,
								Text:     v.T(i18n.KeySettingsFactoryApplyPath),
								Label:    "Apply Factory pricing path",
								Variant:  kit.ButtonSecondary,
								Compact:  true,
								Disabled: v.state.FactoryBusy.Get(),
								OnClick:  func() { applyCfg(nil) },
							})
						})
					},
				)
			})
		})

		ui.Dynamic(func() {
			fb := v.state.FactoryFeedback.Get()
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
				renderUIText(tokens, v.T(i18n.KeySettingsFactoryAutoSavedHint), kit.MicroFontMinSize, kit.Color(p.TextHint))
				if fb.Message != "" {
					if fb.IsError {
						renderErrorTextOn(tokens, fb.Message, p.Surface1)
					} else {
						kit.Badge(kit.BadgeProps{
							Tokens: tokens,
							Text:   fb.Message,
							Tone:   kit.BadgeSuccess,
							RenderIcon: func() {
								icons.Render(icons.Check, kit.IconSizeMicro)
							},
						})
					}
				}
			})
		})
	})
}

func renderSettingsCard(
	tokens kit.Tokens,
	label string,
	padV, padH, gap float32,
	children func(),
) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	col := ui.Column()
	if label != "" {
		col = col.Role(ui.RoleRegion).Label(label)
	}
	col.Style(
		s.Width(s.Fill),
		s.Padding(padV, padH),
		s.Gap(gap),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(children)
}

func renderUIText(tokens kit.Tokens, text string, size float32, col s.Color, extra ...s.Attr) {
	attrs := make([]s.Attr, 0, 3+len(extra))
	attrs = append(attrs, kit.ApplyUIFont(tokens.UIFont), s.FontSize(size), s.TextColor(col))
	attrs = append(attrs, extra...)
	ui.Text(text).Style(attrs...)
}

func channelSubDescSize(tokens kit.Tokens) float32 {
	return max(kit.CompactFontSize(tokens.UIFont)-1, kit.MicroFontMinSize)
}

func subSectionHeadingColor(p theme.DerivedPalette, disabled bool) s.Color {
	if disabled {
		return kit.Color(p.TextHint).Alpha(0.75)
	}
	return kit.Color(p.TextSub)
}

func (v viewRenderer) renderRemoteChannelsSection(tokens kit.Tokens) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	compact := kit.CompactFontSize(tokens.UIFont)

	renderDivider(tokens)
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(12),
		s.Margin(20, 0, 4, 0),
	).Children(func() {
		renderUIText(
			tokens,
			v.T(i18n.KeySettingsChannelsHeading),
			tokens.UIFont.Size+3,
			kit.Color(p.TextMain),
			s.FontWeight(s.Semibold),
			s.NoWrap(true),
		)
		kit.Button(kit.ButtonProps{
			Tokens:  tokens,
			Text:    v.T(i18n.KeySettingsChannelsRefresh),
			Label:   "Refresh channel plugins",
			Icon:    icons.Refresh,
			Variant: kit.ButtonSecondary,
			Compact: true,
			OnClick: v.host.RefreshChannels,
		})
	})
	renderUIText(tokens, v.T(i18n.KeySettingsChannelsDesc), compact, kit.Color(p.TextSub), s.Margin(0, 0, 8, 0))

	renderDynamicError(tokens, v.state.ChannelsError)

	ui.Dynamic(func() {
		list := v.state.Channels.Get()
		if len(list) == 0 {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(12, 14),
				s.Align(s.Center),
				s.Gap(12),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Globe, 18)
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					renderUIText(tokens, v.T(i18n.KeySettingsChannelsEmptyTitle), tokens.UIFont.Size, kit.Color(p.TextMain), s.FontWeight(s.Medium))
					renderUIText(tokens, v.T(i18n.KeySettingsChannelsEmptyDesc), compact, kit.Color(p.TextSub))
				})
			})
			return
		}

		ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			for _, ch := range list {
				v.renderChannelPluginCard(tokens, ch)
			}
		})
	})
}

func (v viewRenderer) channelStateBadge(ch ChannelPluginSummary) (text string, tone kit.BadgeTone) {
	switch strings.ToLower(strings.TrimSpace(ch.State)) {
	case "connected":
		label := v.T(i18n.KeySettingsChannelsStateConnected)
		if ch.LatencyMs > 0 {
			label = fmt.Sprintf("%s · %dms", label, ch.LatencyMs)
		}
		return label, kit.BadgeSuccess
	case "connecting":
		return v.T(i18n.KeySettingsChannelsStateConnecting), kit.BadgeWarning
	case "error":
		return v.T(i18n.KeySettingsChannelsStateError), kit.BadgeError
	default:
		return v.T(i18n.KeySettingsChannelsStateDisconnected), kit.BadgeMuted
	}
}

func (v viewRenderer) channelFieldLabel(f ChannelConfigField) string {
	lk := strings.TrimSpace(f.LabelKey)
	if lk != "" {
		loc := i18n.LocaleEN
		if v.tr != nil {
			loc = v.tr.Locale()
		}
		if i18n.Has(loc, i18n.Key(lk)) {
			return v.T(i18n.Key(lk))
		}
		return lk
	}
	return f.Key
}

func peekTrimmedSignal(sig *ui.Signal[string]) (string, bool) {
	if sig == nil {
		return "", false
	}
	return strings.TrimSpace(sig.Peek()), true
}

func buildChannelRequests(ch ChannelPluginSummary, draft *ChannelCardDraft) (ChannelSaveRequest, ChannelTestRequest) {
	settingsMap := make(map[string]any, len(ch.ConfigSchema))
	secretsMap := make(map[string]string)
	for _, f := range ch.ConfigSchema {
		switch f.Type {
		case "secret":
			if val, ok := peekTrimmedSignal(draft.SecretFields[f.Key]); ok && val != "" {
				secretsMap[f.Key] = val
			}
		case "bool":
			if sig := draft.BoolFields[f.Key]; sig != nil {
				settingsMap[f.Key] = sig.Peek()
			}
		case "enum":
			if val, ok := peekTrimmedSignal(draft.EnumFields[f.Key]); ok {
				settingsMap[f.Key] = val
			}
		case "number":
			if raw, ok := peekTrimmedSignal(draft.TextFields[f.Key]); ok && raw != "" {
				if fv, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) {
					if math.Trunc(fv) == fv {
						settingsMap[f.Key] = int64(fv)
					} else {
						settingsMap[f.Key] = fv
					}
				}
			}
		default:
			if val, ok := peekTrimmedSignal(draft.TextFields[f.Key]); ok {
				settingsMap[f.Key] = val
			}
		}
	}
	defaultBotID, _ := peekTrimmedSignal(draft.DefaultBotID)
	sessionMode := config.ChannelBotSessionPerThread
	if rawMode, ok := peekTrimmedSignal(draft.BotSessionMode); ok {
		sessionMode = config.NormalizeChannelBotSessionMode(rawMode)
	}
	replyTimeoutMinutes := config.DefaultChannelReplyTimeoutMinutes
	if draft.ReplyTimeoutMinutes != nil {
		replyTimeoutMinutes = config.NormalizeChannelReplyTimeoutMinutes(draft.ReplyTimeoutMinutes.Peek())
	}
	saveReq := ChannelSaveRequest{
		ChannelID:           ch.ID,
		Enabled:             draft.Enabled.Peek(),
		Settings:            settingsMap,
		Secrets:             secretsMap,
		AllowedSenders:      slices.Clone(draft.AllowedSenders.Peek()),
		DefaultBotID:        defaultBotID,
		BotSessionMode:      sessionMode,
		ReplyTimeoutMinutes: replyTimeoutMinutes,
	}
	testReq := ChannelTestRequest{
		ChannelID: ch.ID,
		Settings:  settingsMap,
		Secrets:   secretsMap,
	}
	return saveReq, testReq
}

func (v viewRenderer) renderChannelPluginCard(tokens kit.Tokens, ch ChannelPluginSummary) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	compact := kit.CompactFontSize(tokens.UIFont)
	draft := v.state.ChannelDraft(ch)
	title := strings.TrimSpace(ch.DisplayName)
	if title == "" {
		title = ch.ID
	}
	stateText, stateTone := v.channelStateBadge(ch)

	saveNow := func() {
		saveReq, _ := buildChannelRequests(ch, draft)
		v.host.SaveChannelConfig(saveReq)
	}
	testNow := func() {
		_, testReq := buildChannelRequests(ch, draft)
		v.host.TestChannelConnection(testReq)
	}

	renderSettingsCard(tokens, "Channel plugin "+ch.ID, 14, 16, 10, func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(12),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true), s.Grow(1), s.MinWidth(0)).Children(func() {
				renderUIText(tokens, title, tokens.UIFont.Size+1, kit.Color(p.TextMain), s.FontWeight(s.Semibold), s.NoWrap(true))
				if title != ch.ID {
					kit.Badge(kit.BadgeProps{Tokens: tokens, Text: ch.ID, Tone: kit.BadgeMuted})
				}
				kit.Badge(kit.BadgeProps{
					Tokens: tokens,
					Text:   stateText,
					Tone:   stateTone,
					Label:  "Channel status " + ch.ID,
				})
				if ch.ActiveWatches > 0 {
					kit.Badge(kit.BadgeProps{
						Tokens:  tokens,
						Text:    v.Tf(i18n.KeySettingsChannelsActiveWatches, ch.ActiveWatches),
						Tone:    kit.BadgeAccent,
						Tabular: true,
					})
				}
			})

			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
				renderUIText(tokens, v.T(i18n.KeySettingsChannelsEnable), compact, kit.Color(p.TextSub), s.NoWrap(true))
				ui.Dynamic(func() {
					on := draft.Enabled.Get()
					renderToggle(tokens, "Enable channel "+ch.ID, on, func() {
						draft.Enabled.Set(!draft.Enabled.Peek())
					})
				})
			})
		})

		if msg := strings.TrimSpace(ch.StatusMessage); msg != "" {
			if strings.EqualFold(ch.State, "error") {
				renderErrorTextOn(tokens, msg, p.Surface1)
			} else {
				renderUIText(tokens, msg, compact, kit.Color(p.TextSub))
			}
		}

		for _, field := range ch.ConfigSchema {
			v.renderChannelSchemaField(tokens, ch, draft, field, saveNow)
		}

		v.renderChannelBotBindingSection(tokens, ch, draft)
		v.renderChannelAllowedSenders(tokens, ch, draft)
		v.renderChannelPairingSection(tokens, ch, draft)

		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(6, 0, 0, 0),
			s.BorderWidth(sep, 0, 0, 0),
			s.BorderColor(kit.Color(p.Outline).Alpha(0.6)),
			s.Align(s.Center),
			s.Gap(8),
			s.Wrap(true),
		).Children(func() {
			ui.Dynamic(func() {
				busy := draft.Busy.Get()
				kit.Button(kit.ButtonProps{
					Tokens:   tokens,
					Text:     v.T(i18n.KeySettingsChannelsSave),
					Label:    "Save channel " + ch.ID,
					Icon:     icons.Check,
					Variant:  kit.ButtonPrimary,
					Compact:  true,
					Disabled: busy,
					OnClick:  saveNow,
				})
				kit.Button(kit.ButtonProps{
					Tokens:   tokens,
					Text:     v.T(i18n.KeySettingsChannelsTest),
					Label:    "Test channel " + ch.ID,
					Icon:     icons.Zap,
					Variant:  kit.ButtonSecondary,
					Compact:  true,
					Disabled: busy,
					OnClick:  testNow,
				})
			})
			ui.Dynamic(func() {
				fb := draft.Feedback.Get()
				if strings.TrimSpace(fb.Message) == "" {
					return
				}
				if fb.IsError {
					renderErrorTextOn(tokens, fb.Message, p.Surface1)
					return
				}
				kit.Badge(kit.BadgeProps{
					Tokens: tokens,
					Text:   fb.Message,
					Tone:   kit.BadgeSuccess,
					RenderIcon: func() {
						icons.Render(icons.Check, kit.IconSizeMicro)
					},
				})
			})
		})
	})
}

func (v viewRenderer) renderChannelSchemaField(
	tokens kit.Tokens,
	ch ChannelPluginSummary,
	draft *ChannelCardDraft,
	field ChannelConfigField,
	onSubmit func(),
) {
	p := tokens.Palette
	compact := kit.CompactFontSize(tokens.UIFont)
	label := v.channelFieldLabel(field)
	a11y := "Channel " + ch.ID + " " + field.Key
	isConfiguredSecret := field.Type == "secret" && slices.Contains(ch.ConfiguredSecrets, field.Key)

	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(4, 0),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(16),
	).Children(func() {
		ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
			renderUIText(tokens, label, compact, kit.Color(p.TextMain), s.FontWeight(s.Medium))
			if field.Required {
				renderUIText(tokens, "*", compact, kit.Color(p.StatusError), s.NoWrap(true))
			}
			if isConfiguredSecret {
				kit.Badge(kit.BadgeProps{
					Tokens: tokens,
					Text:   v.T(i18n.KeySettingsChannelsSecretConfiguredBadge),
					Tone:   kit.BadgeSuccess,
					Label:  "Configured secret " + ch.ID + " " + field.Key,
				})
			}
		})

		ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
			switch field.Type {
			case "secret":
				sig := draft.SecretFields[field.Key]
				placeholder := v.T(i18n.KeySettingsChannelsSecretPlaceholder)
				if isConfiguredSecret {
					placeholder = v.T(i18n.KeySettingsChannelsSecretConfigured)
				}
				renderPasswordInput(tokens, sig, placeholder, a11y, 260, onSubmit)
			case "bool":
				sig := draft.BoolFields[field.Key]
				ui.Dynamic(func() {
					on := sig.Get()
					renderToggle(tokens, a11y, on, func() {
						sig.Set(!sig.Peek())
					})
				})
			case "enum":
				sig := draft.EnumFields[field.Key]
				if len(field.Enum) <= 3 && len(field.Enum) > 0 {
					ui.Dynamic(func() {
						cur := sig.Get()
						opts := make([]kit.SegmentedOption, len(field.Enum))
						for i, ev := range field.Enum {
							opts[i] = kit.SegmentedOption{
								ID:    ev,
								Label: ev,
								A11y:  a11y + " " + ev,
							}
						}
						kit.SegmentedControl(kit.SegmentedProps{
							Tokens:   tokens,
							Label:    a11y,
							Selected: cur,
							Compact:  true,
							Options:  opts,
							OnSelect: func(id string) { sig.Set(id) },
						})
					})
				} else {
					opts := make([]selectOption, len(field.Enum))
					for i, ev := range field.Enum {
						opts[i] = selectOption{value: ev, label: ev}
					}
					ui.Dynamic(func() {
						cur := sig.Get()
						renderSelect(tokens, a11y, 260, cur, opts, func(val string) {
							sig.Set(val)
						})
					})
				}
			default:
				sig := draft.TextFields[field.Key]
				ph := formatChannelFieldString(field.Default)
				renderTextInput(tokens, sig, ph, a11y, 260, onSubmit)
			}
		})
	})
}

func renderChannelCardSubSection(tokens kit.Tokens, gap float32, children func()) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(8, 0, 2, 0),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
		s.Gap(gap),
	).Children(children)
}

func (v viewRenderer) renderChannelBotBindingSection(
	tokens kit.Tokens,
	ch ChannelPluginSummary,
	draft *ChannelCardDraft,
) {
	if draft == nil || draft.DefaultBotID == nil || draft.BotSessionMode == nil {
		return
	}
	p := tokens.Palette
	compact := kit.CompactFontSize(tokens.UIFont)
	subDesc := channelSubDescSize(tokens)

	renderChannelCardSubSection(tokens, 8, func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(12),
			s.Wrap(true),
		).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(160), s.Gap(2)).Children(func() {
				renderUIText(tokens, v.T(i18n.KeySettingsChannelsDefaultBot), compact, kit.Color(p.TextMain), s.FontWeight(s.Semibold))
				renderUIText(tokens, v.T(i18n.KeySettingsChannelsDefaultBotDesc), subDesc, kit.Color(p.TextSub))
			})
			ui.Dynamic(func() {
				cur := strings.TrimSpace(draft.DefaultBotID.Get())
				var bots []ChannelBotOption
				if v.state != nil && v.state.ChannelBotOptions != nil {
					bots = v.state.ChannelBotOptions.Get()
				}
				opts := make([]selectOption, 0, len(bots)+2)
				opts = append(opts, selectOption{
					value: "",
					label: v.T(i18n.KeySettingsChannelsDefaultBotNone),
				})
				matched := cur == ""
				for _, b := range bots {
					label := strings.TrimSpace(b.Name)
					if label == "" {
						label = b.ID
					}
					if b.Slug != "" && !strings.EqualFold(b.Slug, label) {
						label = fmt.Sprintf("%s (%s)", label, b.Slug)
					}
					if b.Paused {
						label += " [" + v.T(i18n.KeySettingsChannelsBotPausedTag) + "]"
					}
					if strings.EqualFold(b.ID, cur) || strings.EqualFold(b.Slug, cur) {
						matched = true
					}
					opts = append(opts, selectOption{value: b.ID, label: label})
				}
				if !matched && cur != "" {
					opts = append(opts, selectOption{
						value: cur,
						label: v.Tf(i18n.KeySettingsChannelsBotMissingFmt, cur),
					})
				}
				renderSelect(tokens, "Default Bot "+ch.ID, 260, cur, opts, func(val string) {
					draft.DefaultBotID.Set(strings.TrimSpace(val))
				})
			})
		})

		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(12),
			s.Wrap(true),
		).Children(func() {
			renderUIText(tokens, v.T(i18n.KeySettingsChannelsBotSessionMode), compact, kit.Color(p.TextMain))
			ui.Dynamic(func() {
				mode := config.NormalizeChannelBotSessionMode(draft.BotSessionMode.Get())
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   tokens,
					Label:    "Bot session mode " + ch.ID,
					Selected: mode,
					Compact:  true,
					Options: []kit.SegmentedOption{
						{
							ID:    config.ChannelBotSessionPerThread,
							Label: v.T(i18n.KeySettingsChannelsBotSessionPerThread),
							A11y:  "Bot session mode " + ch.ID + " per_thread",
						},
						{
							ID:    config.ChannelBotSessionHome,
							Label: v.T(i18n.KeySettingsChannelsBotSessionHome),
							A11y:  "Bot session mode " + ch.ID + " home",
						},
					},
					OnSelect: func(id string) {
						draft.BotSessionMode.Set(config.NormalizeChannelBotSessionMode(id))
					},
				})
			})
		})

		if draft.ReplyTimeoutMinutes != nil {
			const timeoutStep = 5
			minMin := config.MinChannelReplyTimeoutMinutes
			maxMin := config.MaxChannelReplyTimeoutMinutes
			spanMin := maxMin - minMin
			steps := spanMin / timeoutStep
			minsForFrac := func(f float32) int {
				idx := int(math.Round(float64(min(max(f, 0), 1)) * float64(steps)))
				return config.NormalizeChannelReplyTimeoutMinutes(minMin + idx*timeoutStep)
			}
			fracForMins := func(m int) float32 {
				norm := config.NormalizeChannelReplyTimeoutMinutes(m)
				return float32(norm-minMin) / float32(spanMin)
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(12),
				s.Wrap(true),
			).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(160), s.Gap(2)).Children(func() {
					renderUIText(tokens, v.T(i18n.KeySettingsChannelsReplyTimeout), compact, kit.Color(p.TextMain), s.FontWeight(s.Semibold))
					renderUIText(tokens, v.T(i18n.KeySettingsChannelsReplyTimeoutDesc), subDesc, kit.Color(p.TextSub))
				})
				ui.Dynamic(func() {
					curMin := config.NormalizeChannelReplyTimeoutMinutes(draft.ReplyTimeoutMinutes.Get())
					initFrac := fracForMins(curMin)
					renderSliderControl(tokens, sliderControlProps{
						Label:      "Reply heartbeat timeout " + ch.ID,
						Min:        float64(minMin),
						Max:        float64(maxMin),
						Value:      float64(curMin),
						Step:       float64(timeoutStep),
						Frac:       initFrac,
						TrackWidth: 180,
						SnapFrac: func(f float32) float32 {
							return fracForMins(minsForFrac(f))
						},
						FormatValue: func(f float32) string {
							if f == initFrac {
								return v.Tf(i18n.KeySettingsChannelsReplyTimeoutFmt, curMin)
							}
							return v.Tf(i18n.KeySettingsChannelsReplyTimeoutFmt, minsForFrac(f))
						},
						OnChange: func(f float32) {
							draft.ReplyTimeoutMinutes.Set(minsForFrac(f))
						},
						OnStep: func(curFrac float32, dir int) float32 {
							nextMin := config.NormalizeChannelReplyTimeoutMinutes(minsForFrac(curFrac) + dir*timeoutStep)
							draft.ReplyTimeoutMinutes.Set(nextMin)
							return fracForMins(nextMin)
						},
						OnEdge: func(end bool) float32 {
							nextMin := minMin
							if end {
								nextMin = maxMin
							}
							draft.ReplyTimeoutMinutes.Set(nextMin)
							return fracForMins(nextMin)
						},
					})
				})
			})
		}
	})
}

func (v viewRenderer) renderChannelAllowedSenders(
	tokens kit.Tokens,
	ch ChannelPluginSummary,
	draft *ChannelCardDraft,
) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	compact := kit.CompactFontSize(tokens.UIFont)
	subDesc := channelSubDescSize(tokens)

	addSender := func() {
		raw := strings.TrimSpace(draft.NewSenderInput.Peek())
		if raw == "" {
			return
		}
		cur := draft.AllowedSenders.Peek()
		if !slices.Contains(cur, raw) {
			draft.AllowedSenders.Set(append(slices.Clone(cur), raw))
		}
		draft.NewSenderInput.Set("")
	}

	renderChannelCardSubSection(tokens, 6, func() {
		renderUIText(tokens, v.T(i18n.KeySettingsChannelsAllowedSenders), compact, kit.Color(p.TextMain), s.FontWeight(s.Semibold))
		renderUIText(tokens, v.T(i18n.KeySettingsChannelsAllowedSendersDesc), subDesc, kit.Color(p.TextSub))
		ui.Dynamic(func() {
			senders := draft.AllowedSenders.Get()
			if len(senders) == 0 {
				renderUIText(tokens, v.T(i18n.KeySettingsChannelsAllowedSendersEmpty), subDesc, kit.Color(p.TextHint))
				return
			}
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
				for _, senderID := range senders {
					sid := senderID
					ui.Row().Style(
						s.Align(s.Center),
						s.Gap(4),
						s.Padding(3, 6, 3, 8),
						s.Radius(kit.RadiusSM),
						s.Background(kit.Color(p.Surface2)),
						s.BorderWidth(sep),
						s.BorderColor(kit.Color(p.Outline)),
					).Children(func() {
						ui.Text(sid).Style(
							kit.MonoMicroAttrs(tokens, sid),
							s.TextColor(kit.Color(p.TextMain)),
							s.NoWrap(true),
						)
						kit.IconButton(kit.IconButtonProps{
							Tokens:   tokens,
							Label:    "Remove sender " + sid,
							Tooltip:  v.T(i18n.KeySettingsChannelsRemoveSender),
							Size:     kit.IconButtonCompact,
							Icon:     icons.Close,
							IconSize: 12,
							OnClick: func() {
								next := slices.DeleteFunc(slices.Clone(draft.AllowedSenders.Peek()), func(item string) bool {
									return item == sid
								})
								draft.AllowedSenders.Set(next)
							},
						})
					})
				}
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			renderTextInput(
				tokens,
				draft.NewSenderInput,
				v.T(i18n.KeySettingsChannelsAddSenderPlaceholder),
				"Allowed sender input "+ch.ID,
				220,
				addSender,
			)
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    v.T(i18n.KeySettingsChannelsAddSender),
				Label:   "Add allowed sender " + ch.ID,
				Icon:    icons.Plus,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: addSender,
			})
		})
	})
}

func (v viewRenderer) renderChannelPairingSection(
	tokens kit.Tokens,
	ch ChannelPluginSummary,
	draft *ChannelCardDraft,
) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	compact := kit.CompactFontSize(tokens.UIFont)
	subDesc := channelSubDescSize(tokens)

	renderChannelCardSubSection(tokens, 6, func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			renderUIText(tokens, v.T(i18n.KeySettingsChannelsPairingHeading), compact, kit.Color(p.TextMain), s.FontWeight(s.Semibold))
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    v.T(i18n.KeySettingsChannelsGeneratePairing),
				Label:   "Generate pairing code " + ch.ID,
				Icon:    icons.ShieldCheck,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					v.host.CreateChannelPairing(ch.ID)
				},
			})
		})
		ui.Dynamic(func() {
			pair := draft.Pairing.Get()
			code := strings.TrimSpace(pair.Code)
			if code == "" {
				return
			}
			bindCmd := "/bind " + code
			hint := v.Tf(i18n.KeySettingsChannelsPairingHintNoExp, code)
			if exp := strings.TrimSpace(pair.ExpiresAt); exp != "" {
				hint = v.Tf(i18n.KeySettingsChannelsPairingHint, code, exp)
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(8, 10),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
				s.Wrap(true),
				s.Radius(kit.RadiusSM),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(bindCmd).Style(
						kit.MonoMicroAttrs(tokens, bindCmd),
						s.FontSize(tokens.UIFont.Size+1),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
					renderUIText(tokens, hint, subDesc, kit.Color(p.TextSub))
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
					kit.Button(kit.ButtonProps{
						Tokens:  tokens,
						Text:    v.T(i18n.KeySettingsChannelsCopyBind),
						Label:   "Copy bind command " + ch.ID,
						Icon:    icons.Copy,
						Variant: kit.ButtonSecondary,
						Compact: true,
						OnClick: func() {
							v.host.CopyChannelText(bindCmd)
							draft.PairingCopied.Set(true)
						},
					})
					if draft.PairingCopied.Get() {
						kit.Badge(kit.BadgeProps{
							Tokens: tokens,
							Text:   v.T(i18n.KeySettingsChannelsCopied),
							Tone:   kit.BadgeSuccess,
						})
					}
				})
			})
		})
	})
}

func (v viewRenderer) renderBotPluginsSection(tokens kit.Tokens, st config.Settings) {
	p := tokens.Palette
	compact := kit.CompactFontSize(tokens.UIFont)
	disabled := !st.BotsEnabled
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Margin(12, 0, 4, 0),
		s.Gap(8),
	).Children(func() {
		renderUIText(
			tokens,
			v.T(i18n.KeySettingsBotPluginsHeading),
			compact,
			subSectionHeadingColor(p, disabled),
			s.FontWeight(s.Semibold),
			s.NoWrap(true),
		)
		kit.Button(kit.ButtonProps{
			Tokens:   tokens,
			Text:     v.T(i18n.KeySettingsBotPluginsRefresh),
			Label:    "Refresh Bot plugins",
			Icon:     icons.Refresh,
			Variant:  kit.ButtonSecondary,
			Compact:  true,
			Disabled: disabled,
			OnClick:  v.host.RefreshBotPlugins,
		})
	})
	renderUIText(tokens, v.T(i18n.KeySettingsBotPluginsDesc), kit.MicroFontMinSize, kit.Color(p.TextHint), s.Margin(0, 0, 6, 0))

	ui.Dynamic(func() {
		list := v.state.BotPlugins.Get()
		busyMap := v.state.BotPluginsBusy.Get()
		errMsg := strings.TrimSpace(v.state.BotPluginsError.Get())
		ui.Untrack(func() struct{} {
			if errMsg != "" {
				renderErrorTextOn(tokens, errMsg, p.Raw.Background)
			}
			if len(list) == 0 {
				renderSettingsCard(tokens, "", 10, 12, 3, func() {
					renderUIText(tokens, v.T(i18n.KeySettingsBotPluginsEmpty), compact, kit.Color(p.TextSub))
					renderUIText(tokens, v.T(i18n.KeySettingsBotPluginsEmptyHint), kit.MicroFontMinSize, kit.Color(p.TextHint))
				})
				return struct{}{}
			}
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				for _, plug := range list {
					v.renderBotPluginCard(tokens, plug, disabled, busyMap[plug.ID])
				}
			})
			return struct{}{}
		})
	})
}

func (v viewRenderer) renderBotPluginCard(
	tokens kit.Tokens,
	plug BotPluginSummary,
	botsDisabled, busy bool,
) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	compact := kit.CompactFontSize(tokens.UIFont)
	title := strings.TrimSpace(plug.DisplayName)
	if title == "" {
		title = plug.ID
	}
	stateText, stateTone := v.botPluginStateBadge(plug.State)
	cardDisabled := botsDisabled || busy

	renderSettingsCard(tokens, "Bot plugin "+plug.ID, 12, 14, 8, func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(10),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true), s.Grow(1), s.MinWidth(0)).Children(func() {
				renderUIText(tokens, title, compact, kit.Color(p.TextMain), s.FontWeight(s.Semibold))
				kit.Badge(kit.BadgeProps{Tokens: tokens, Text: plug.ID, Tone: kit.BadgeMuted})
				kit.Badge(kit.BadgeProps{Tokens: tokens, Text: stateText, Tone: stateTone})
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
				renderUIText(tokens, v.T(i18n.KeySettingsBotPluginsEnable), compact, kit.Color(p.TextSub), s.NoWrap(true))
				renderToggleState(tokens, "Toggle Bot plugin "+plug.ID, plug.Enabled, cardDisabled, func() {
					next := !plug.Enabled
					v.host.ApplyBotPlugin(BotPluginApplyRequest{PluginID: plug.ID, Enabled: &next})
				})
			})
		})

		if strings.TrimSpace(plug.Description) != "" {
			renderUIText(tokens, plug.Description, kit.MicroFontMinSize, kit.Color(p.TextSub))
		}

		if plug.Enabled {
			for _, f := range plug.ConfigSchema {
				v.renderBotPluginConfigField(tokens, plug, f, cardDisabled)
			}
		}

		for _, it := range plug.Items {
			itText, itTone := v.botPluginStateBadge(it.State)
			itLabel := strings.TrimSpace(it.Label)
			if itLabel == "" {
				itLabel = it.ID
			}
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(7, 9),
				s.Gap(2),
				s.Radius(kit.RadiusSM),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
			).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).Children(func() {
					renderUIText(tokens, itLabel, compact, kit.Color(p.TextMain), s.FontWeight(s.Semibold))
					kit.Badge(kit.BadgeProps{Tokens: tokens, Text: itText, Tone: itTone})
				})
				if strings.TrimSpace(it.Detail) != "" {
					renderUIText(tokens, it.Detail, kit.MicroFontMinSize, kit.Color(p.TextHint))
				}
				if strings.TrimSpace(it.Error) != "" {
					renderErrorTextOn(tokens, it.Error, p.Surface2)
				}
			})
		}

		if strings.TrimSpace(plug.Message) != "" {
			renderUIText(tokens, plug.Message, kit.MicroFontMinSize, kit.Color(p.TextSub))
		}
		if strings.TrimSpace(plug.Error) != "" {
			renderErrorTextOn(tokens, plug.Error, p.Surface1)
		}

		if plug.Enabled || strings.TrimSpace(plug.Error) != "" {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
				if plug.Enabled {
					syncText := v.T(i18n.KeySettingsBotPluginsReinstall)
					if busy {
						syncText = v.T(i18n.KeySettingsBotPluginsWorking)
					}
					kit.Button(kit.ButtonProps{
						Tokens:   tokens,
						Text:     syncText,
						Label:    "Sync Bot plugin " + plug.ID,
						Icon:     icons.Refresh,
						Variant:  kit.ButtonSecondary,
						Compact:  true,
						Disabled: cardDisabled,
						OnClick: func() {
							on := true
							v.host.ApplyBotPlugin(BotPluginApplyRequest{PluginID: plug.ID, Enabled: &on, Reinstall: true})
						},
					})
				} else if strings.TrimSpace(plug.Error) != "" {
					kit.Button(kit.ButtonProps{
						Tokens:   tokens,
						Text:     v.T(i18n.KeySettingsBotPluginsRetryUninstall),
						Label:    "Retry uninstall Bot plugin " + plug.ID,
						Icon:     icons.Refresh,
						Variant:  kit.ButtonSecondary,
						Compact:  true,
						Disabled: cardDisabled,
						OnClick: func() {
							off := false
							v.host.ApplyBotPlugin(BotPluginApplyRequest{PluginID: plug.ID, Enabled: &off})
						},
					})
				}
			})
		}
	})
}

func (v viewRenderer) renderBotPluginConfigField(
	tokens kit.Tokens,
	plug BotPluginSummary,
	f BotPluginConfigField,
	disabled bool,
) {
	label := strings.TrimSpace(f.Label)
	if label == "" {
		label = f.Key
	}
	curVal := f.Default
	if plug.Settings != nil {
		if existing, ok := plug.Settings[f.Key]; ok && existing != nil {
			curVal = existing
		}
	}
	switch strings.ToLower(strings.TrimSpace(f.Type)) {
	case "enum":
		curStr := formatChannelFieldString(curVal)
		opts := make([]selectOption, 0, len(f.Enum))
		for _, val := range f.Enum {
			optLabel := val
			if f.EnumLabels != nil && strings.TrimSpace(f.EnumLabels[val]) != "" {
				optLabel = f.EnumLabels[val]
			}
			opts = append(opts, selectOption{value: val, label: optLabel})
		}
		renderSelectRowState(
			tokens,
			label,
			f.Desc,
			"Bot plugin "+plug.ID+" "+f.Key,
			230,
			curStr,
			opts,
			disabled,
			func(next string) {
				v.host.ApplyBotPlugin(BotPluginApplyRequest{
					PluginID: plug.ID,
					Settings: map[string]any{f.Key: next},
				})
			},
		)
	case "bool":
		checked := parseChannelFieldBool(curVal)
		renderToggleRowState(
			tokens,
			label,
			f.Desc,
			"Bot plugin "+plug.ID+" "+f.Key,
			checked,
			disabled,
			func() {
				v.host.ApplyBotPlugin(BotPluginApplyRequest{
					PluginID: plug.ID,
					Settings: map[string]any{f.Key: !checked},
				})
			},
		)
	}
}

func (v viewRenderer) botPluginStateBadge(state string) (string, kit.BadgeTone) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "online":
		return v.T(i18n.KeySettingsBotPluginsStateOnline), kit.BadgeSuccess
	case "waiting", "installed_waiting_app":
		return v.T(i18n.KeySettingsBotPluginsStateWaiting), kit.BadgeWarning
	case "drifted":
		return v.T(i18n.KeySettingsBotPluginsStateDrifted), kit.BadgeWarning
	case "error":
		return v.T(i18n.KeySettingsBotPluginsStateError), kit.BadgeError
	default:
		return v.T(i18n.KeySettingsBotPluginsStateNotInstalled), kit.BadgeMuted
	}
}

func (v viewRenderer) renderLiveMonitoringSettings(tokens kit.Tokens, st config.Settings) {
	disabled := !st.BotsEnabled
	renderUIText(
		tokens,
		v.T(i18n.KeySettingsBotsLiveMonitoring),
		kit.CompactFontSize(tokens.UIFont),
		subSectionHeadingColor(tokens.Palette, disabled),
		s.FontWeight(s.Semibold),
		s.Margin(12, 0, 2, 0),
		s.NoWrap(true),
	)
	renderSelectRowState(
		tokens,
		v.T(i18n.KeySettingsBotsLiveMinRefresh),
		v.T(i18n.KeySettingsBotsLiveMinRefreshDesc),
		"Live monitoring minimum refresh selector",
		240,
		strconv.Itoa(st.EffectiveLiveUIMinRefreshSec()),
		[]selectOption{
			{value: "1", label: "1s"},
			{value: "2", label: "2s"},
			{value: "3", label: "3s"},
			{value: "5", label: "5s"},
			{value: "10", label: "10s"},
		},
		disabled,
		intSelectHandler(v.host.SetLiveUIMinRefreshSec),
	)
	renderSelectRowState(
		tokens,
		v.T(i18n.KeySettingsBotsLiveMaxPoints),
		v.T(i18n.KeySettingsBotsLiveMaxPointsDesc),
		"Live monitoring default history points selector",
		240,
		strconv.Itoa(st.EffectiveLiveUIMaxPoints()),
		[]selectOption{
			{value: "120", label: "120"},
			{value: "240", label: "240"},
			{value: "500", label: "500"},
			{value: "1000", label: "1000"},
		},
		disabled,
		intSelectHandler(v.host.SetLiveUIMaxPoints),
	)
	renderSelectRowState(
		tokens,
		v.T(i18n.KeySettingsBotsLiveIdleSlowdown),
		v.T(i18n.KeySettingsBotsLiveIdleSlowdownDesc),
		"Live monitoring idle slowdown selector",
		240,
		strconv.Itoa(st.EffectiveLiveUIIdleSlowdownSec()),
		[]selectOption{
			{value: "0", label: v.T(i18n.KeySettingsBotsLiveIdleOff)},
			{value: "15", label: "15s"},
			{value: "30", label: "30s"},
			{value: "60", label: "60s"},
			{value: "120", label: "120s"},
		},
		disabled,
		intSelectHandler(v.host.SetLiveUIIdleSlowdownSec),
	)
	autoPause := st.EffectiveLiveUIAutoPauseInactive()
	renderToggleRowState(
		tokens,
		v.T(i18n.KeySettingsBotsLiveAutoPause),
		v.T(i18n.KeySettingsBotsLiveAutoPauseDesc),
		"Auto-pause inactive surfaces",
		autoPause,
		disabled,
		func() { v.host.SetLiveUIAutoPauseInactive(!autoPause) },
	)
	loopbackHTTP := st.EffectiveLiveUILoopbackHTTPEnabled()
	renderToggleRowState(
		tokens,
		v.T(i18n.KeySettingsBotsLiveLoopbackHTTP),
		v.T(i18n.KeySettingsBotsLiveLoopbackHTTPDesc),
		"Allow local loopback HTTP probes",
		loopbackHTTP,
		disabled,
		func() { v.host.SetLiveUILoopbackHTTPEnabled(!loopbackHTTP) },
	)
}

func (v viewRenderer) renderPrivacySection(tokens kit.Tokens) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)

	st := v.host.Snapshot().Settings
	redactOn := st.SecretRedactionOn()
	customPatterns := append([]config.SecretPattern(nil), st.CustomSecretPatterns...)

	renderPageEyebrow(tokens, v.T(i18n.KeySettingsPrivacy))
	renderFirstHeading(tokens, v.T(i18n.KeySettingsPrivacyGovernance))
	renderRow(
		tokens,
		v.T(i18n.KeySettingsLocalOnlyTelemetry),
		v.T(i18n.KeySettingsNeowarpAdeNeverUploadsTelemetry),
		func() {
			kit.Badge(kit.BadgeProps{
				Tokens: tokens,
				Text:   v.T(i18n.KeySettingsAlwaysLocal),
				Tone:   kit.BadgeSuccess,
			})
		},
	)
	renderToggleRow(
		tokens,
		v.T(i18n.KeySettingsSecretRedaction),
		v.T(i18n.KeySettingsScrubCredentialsTokensAndCustom),
		"Secret redaction",
		redactOn,
		v.host.ToggleSecretRedaction,
	)

	if !redactOn {
		return
	}

	renderDivider(tokens)
	renderHeading(tokens, v.T(i18n.KeySettingsCustomSecretRedaction))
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
			v.T(i18n.KeySettingsRuleName),
			"Secret rule name",
			180,
			submitSecret,
		)
		renderFlexTextInput(
			tokens,
			v.state.SecretPatternInput,
			v.T(i18n.KeySettingsRegexPatternEGMy),
			"Secret regex pattern",
			200,
			submitSecret,
		)
		kit.Button(kit.ButtonProps{
			Tokens:  tokens,
			Text:    v.T(i18n.KeySettingsAddRegex),
			Label:   v.T(i18n.KeySettingsAddRegex),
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
				kit.MicroLabel(tokens, v.T(i18n.KeySettingsActiveRulePattern))
				kit.MicroLabel(tokens, v.T(i18n.KeySettingsKeybindingsAction))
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
							Text:    v.T(i18n.KeyCommonRemove),
							Label:   v.T(i18n.KeyCommonRemove) + " " + rule.Name,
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
			v.T(i18n.KeySettingsRecommendedPatterns),
			v.T(i18n.KeySettingsQuicklyAddCommonApiKey),
			func() {
				renderChoice(tokens, v.T(i18n.KeySettingsAddAll), false, func() {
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
				kit.MicroLabel(tokens, v.T(i18n.KeySettingsTemplateRegex))
				kit.MicroLabel(tokens, v.T(i18n.KeySettingsKeybindingsAction))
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
							Text:     v.T(i18n.KeyCommonAdd),
							Label:    v.T(i18n.KeyCommonAdd) + " " + rCopy.Name,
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

	renderPageEyebrow(tokens, v.T(i18n.KeySettingsAbout))
	renderFirstHeading(tokens, v.T(i18n.KeySettingsAboutNeowarpAde))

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
				verText := v.T(i18n.KeySettingsVersion) + about.AppVersion
				ui.Text(verText).Style(
					kit.MonoMicroAttrs(tokens, verText),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
			})
		})
		ui.Dynamic(func() {
			copied := v.state.AboutCopied.Get()
			lbl := v.T(i18n.KeySettingsCopyVersion)
			iconName := icons.Copy
			if copied {
				lbl = v.T(i18n.KeyCommonCopied)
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
				kit.MicroLabel(tokens, v.T(i18n.KeySettingsGuiFramework))
				ui.Text("MyGo Native "+about.MyGoVersion).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				ui.Text(v.T(i18n.KeySettingsZeroWebviewNativeArchitecture)).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(5)).Children(func() {
				kit.MicroLabel(tokens, v.T(i18n.KeySettingsLicense))
				ui.Text("GNU AGPL v3").Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				ui.Text(v.T(i18n.KeySettingsMitThirdPartyAttributionsHack)).Style(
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
				kit.MicroLabel(tokens, v.T(i18n.KeySettingsSourceCode))
				ui.Text("https://github.com/Rycen7822/NeoWarp").Style(
					kit.ApplyTerminalFont(tokens.TerminalFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
			kit.Button(kit.ButtonProps{
				Tokens:   tokens,
				Text:     v.T(i18n.KeySettingsNeowarpSource),
				Label:    v.T(i18n.KeySettingsNeowarpSource),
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
		{value: "", label: v.T(i18n.KeySettingsDefaultAutoDetect)},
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
	opts = append(opts, selectOption{value: "custom", label: v.T(i18n.KeySettingsCustom)})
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
	renderRowState(tokens, title, subtitle, false, control)
}

func renderRowState(tokens kit.Tokens, title, subtitle string, muted bool, control func()) {
	p := tokens.Palette
	titleCol := kit.Color(p.TextMain)
	subCol := kit.Color(p.TextSub)
	if muted {
		titleCol = kit.Color(p.TextSub).Alpha(0.65)
		subCol = kit.Color(p.TextHint).Alpha(0.75)
	}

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
				s.TextColor(titleCol),
			)
			if subtitle != "" {
				ui.Text(subtitle).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(subCol),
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
	renderToggleRowState(tokens, title, subtitle, toggleLabel, on, false, onClick)
}

func renderToggleRowState(
	tokens kit.Tokens,
	title, subtitle, toggleLabel string,
	on, disabled bool,
	onClick func(),
) {
	renderRowState(tokens, title, subtitle, disabled, func() {
		renderToggleState(tokens, toggleLabel, on, disabled, onClick)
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
	renderSelectRowState(tokens, title, subtitle, selectLabel, width, currentVal, options, false, onChange)
}

func renderSelectRowState(
	tokens kit.Tokens,
	title, subtitle, selectLabel string,
	width float32,
	currentVal string,
	options []selectOption,
	disabled bool,
	onChange func(string),
) {
	renderRowState(tokens, title, subtitle, disabled, func() {
		if disabled {
			renderDisabledSelect(tokens, selectLabel, width, currentVal, options)
			return
		}
		renderSelect(tokens, selectLabel, width, currentVal, options, onChange)
	})
}

func renderDisabledSelect(
	tokens kit.Tokens,
	label string,
	width float32,
	currentVal string,
	options []selectOption,
) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	bg, _ := controlSurfaceColors(p)

	display := currentVal
	for _, opt := range options {
		if opt.value == currentVal {
			display = opt.label
			break
		}
	}

	ui.ButtonBase().Label(label).Disabled(true).Style(
		s.Width(width),
		s.Height(controlHeight),
		s.Padding(0, 10, 0, 12),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(8),
		s.Radius(kit.RadiusMD),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Opacity(0.45),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(display).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(kit.CompactFontSize(tokens.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.ChevronDown, 15)
		})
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
		renderChoice(tokens, v.T(i18n.KeyCommonApply), false, applyNow)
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
	renderStyledTextInput(tokens, sig, placeholder, label, false, onSubmit, s.Width(width))
}

func renderFlexTextInput(
	tokens kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label string,
	minWidth float32,
	onSubmit func(),
) {
	renderStyledTextInput(tokens, sig, placeholder, label, false, onSubmit, s.Grow(1), s.MinWidth(minWidth))
}

func renderStyledTextInput(
	tokens kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label string,
	password bool,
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
	if password {
		in = in.Password(true)
	}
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

type settingsToggleKey string

func renderToggle(tokens kit.Tokens, label string, on bool, onClick func()) {
	renderToggleState(tokens, label, on, false, onClick)
}

func renderToggleState(tokens kit.Tokens, label string, on, disabled bool, onClick func()) {
	p := tokens.Palette
	offBorder := kit.Color(p.TextHint).Alpha(0.75)
	accent := kit.AccentFill(p)
	focusBorder := accent
	if on {
		focusBorder = kit.Color(p.TextMain)
	}
	btnAttrs := []s.Attr{
		s.Width(44),
		s.Height(26),
		s.Radius(13),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.NoShrink(true),
	}
	if disabled {
		btnAttrs = append(btnAttrs, s.Opacity(0.45))
	} else {
		btnAttrs = append(
			btnAttrs,
			s.FocusVisible(s.Shadow(s.BoxShadow{Spread: 1.5, Color: focusBorder})),
			s.Pressed(s.Scale(0.96)),
			kit.ButtonPressMotion(),
			s.Cursor(s.CursorPointer),
		)
	}
	btn := ui.ButtonBase().Label(label).Style(btnAttrs...)
	if disabled {
		btn.Disabled(true)
	} else if onClick != nil {
		btn.OnClick(onClick)
	}
	var toggleKey any
	if label != "" {
		toggleKey = settingsToggleKey(label)
	}
	offThumbBorder := s.Transparent
	if p.Raw.IsLight {
		offThumbBorder = offBorder
	}
	thumbBg := kit.ControlThumb(p)
	btn.Children(func() {
		kit.RenderToggleTrack(kit.ToggleTrackSpec{
			Key:            toggleKey,
			On:             on,
			Width:          44,
			Height:         26,
			ThumbSize:      20,
			BorderWidth:    1,
			OffTrackBg:     kit.Color(p.Surface3),
			OnTrackBg:      accent,
			OffTrackBorder: offBorder,
			OnTrackBorder:  accent,
			OffThumbBg:     thumbBg,
			OnThumbBg:      thumbBg,
			OffThumbBorder: offThumbBorder,
			OnThumbBorder:  s.Transparent,
		})
	})
}

type sliderControlProps struct {
	Label       string
	Min         float64
	Max         float64
	Value       float64
	Step        float64
	Frac        float32
	TrackWidth  float32
	SnapFrac    func(float32) float32
	FormatValue func(float32) string
	OnChange    func(float32)
	OnStep      func(float32, int) float32
	OnEdge      func(bool) float32
}

func renderSlider(
	tokens kit.Tokens,
	curPct int,
	frac float32,
	onChange func(float32),
	onStep func(int),
) {
	renderSliderControl(tokens, sliderControlProps{
		Label:      "Window Opacity slider",
		Min:        50,
		Max:        100,
		Value:      float64(curPct),
		Step:       5,
		Frac:       frac,
		TrackWidth: 162,
		OnChange:   onChange,
		OnStep: func(curFrac float32, dir int) float32 {
			if onStep != nil {
				onStep(dir * 5)
			}
			return min(max(curFrac+float32(dir)*0.1, 0), 1)
		},
	})
}

func renderSliderControl(tokens kit.Tokens, props sliderControlProps) {
	p := tokens.Palette
	frac := min(max(props.Frac, 0), 1)
	trackW := props.TrackWidth
	if trackW <= 0 {
		trackW = 162
	}
	const thumbW float32 = 16
	const thumbH float32 = 20
	const insetX float32 = 3
	usableW := trackW - thumbW - insetX*2
	dragFrac := ui.NewSignal(frac)
	dragging := false
	snap := func(f float32) float32 {
		f = min(max(f, 0), 1)
		if props.SnapFrac != nil {
			return min(max(props.SnapFrac(f), 0), 1)
		}
		return f
	}

	row := ui.Row().
		Focusable().
		Role(ui.RoleSlider).
		Label(props.Label).
		Range(props.Min, props.Max, props.Value).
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
	if props.Step > 0 {
		row.Step(props.Step)
	}
	if props.FormatValue != nil {
		row.Value(func() string {
			return props.FormatValue(dragFrac.Get())
		})
	}
	if props.OnChange != nil {
		fracAt := func(x float32) float32 {
			return snap((x - insetX - thumbW/2) / usableW)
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
					props.OnChange(final)
				}
			case ui.PointerCancel:
				if dragging {
					dragging = false
					dragFrac.Set(frac)
				}
			}
		})
	}
	if props.OnStep != nil || props.OnEdge != nil {
		row.OnKey(func(ev ui.KeyEvent) bool {
			switch ev.Key {
			case ui.KeyLeft, ui.KeyDown:
				if props.OnStep != nil {
					dragFrac.Set(min(max(props.OnStep(dragFrac.Peek(), -1), 0), 1))
					return true
				}
			case ui.KeyRight, ui.KeyUp:
				if props.OnStep != nil {
					dragFrac.Set(min(max(props.OnStep(dragFrac.Peek(), 1), 0), 1))
					return true
				}
			case ui.KeyHome:
				if props.OnEdge != nil {
					dragFrac.Set(min(max(props.OnEdge(false), 0), 1))
					return true
				}
			case ui.KeyEnd:
				if props.OnEdge != nil {
					dragFrac.Set(min(max(props.OnEdge(true), 0), 1))
					return true
				}
			}
			return false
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
	if props.FormatValue != nil {
		ui.Row().Style(
			s.MinWidth(68),
			s.Justify(s.End),
			s.Align(s.Center),
			s.NoShrink(true),
		).Children(func() {
			ui.Text(func() string {
				return props.FormatValue(dragFrac.Get())
			}).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
			)
		})
	}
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
