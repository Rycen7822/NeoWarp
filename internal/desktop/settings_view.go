package desktop

import (
	"context"
	"fmt"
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
	sectionTerminal    settingsSection = "terminal"
	sectionKeybindings settingsSection = "keybindings"
	sectionADE         settingsSection = "ade"
	sectionAbout       settingsSection = "about"
)

type settingsNavEntry struct {
	id    settingsSection
	label string
}

var settingsNavItems = []settingsNavEntry{
	{id: sectionAppearance, label: "Appearance"},
	{id: sectionTerminal, label: "Terminal"},
	{id: sectionKeybindings, label: "Keyboard shortcuts"},
	{id: sectionADE, label: "ADE & Plugins"},
	{id: sectionAbout, label: "About"},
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
	iconSz := float32(r.IconGlyphSize) - 2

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
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(p.Outline)),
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
			// Left navigation rail (220px).
			ui.Column().Style(
				s.Width(220),
				s.Height(s.Fill),
				s.NoShrink(true),
				s.Padding(12, 10),
				s.Gap(4),
				s.BorderWidth(0, sep, 0, 0),
				s.BorderColor(kit.Color(p.Outline)),
				s.Background(kit.Color(p.Raw.Background)),
			).Children(func() {
				// Search box.
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(28),
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(0, 8),
					s.Margin(0, 0, 8, 0),
					s.Radius(rad),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(sep),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					ui.Box().Style(s.TextColor(kit.Color(p.TextHint)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.Search, iconSz)
					})
					ui.TextInput(sh.settingsSearch).
						Placeholder("Search").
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
							if q != "" && !strings.Contains(strings.ToLower(item.label), q) {
								continue
							}
							sec := item.id
							active := cur == sec
							bg := s.Transparent
							fg := kit.Color(p.TextSub)
							hoverBg := kit.Color(p.Surface1)
							if active {
								bg = kit.Color(p.Raw.Accent)
								fg = kit.Color(p.AccentText)
								hoverBg = kit.Color(p.AccentHover)
							}
							ui.ButtonBase().Label(item.label).OnClick(func() {
								sh.settingsSec.Set(sec)
							}).Style(
								s.Width(s.Fill),
								s.Height(30),
								s.Padding(0, 10),
								s.Align(s.Center),
								s.Justify(s.Start),
								s.Radius(rad),
								s.Background(bg),
								s.Hover(s.Background(hoverBg)),
								s.Cursor(s.CursorPointer),
							).Children(func() {
								ui.Text(item.label).Style(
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

				ui.ButtonBase().Label("Close Settings").OnClick(sh.CloseSettings).Style(
					s.Width(s.Fill),
					s.Height(30),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(rad),
					s.BorderWidth(sep),
					s.BorderColor(kit.Color(p.Outline)),
					s.Background(kit.Color(p.Surface1)),
					s.Hover(s.Background(kit.Color(p.Surface2))),
					s.Cursor(s.CursorPointer),
				).Children(func() {
					ui.Text("Back to Terminal").Style(
						kit.ApplyUIFont(tokens.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
						s.NoWrap(true),
					)
				})
			})

			// Right scrollable settings content area.
			ui.Column().Style(
				s.Grow(1),
				s.Height(s.Fill),
				s.MinWidth(0),
				s.Overflow(s.Scroll),
				s.Padding(24, 40),
				s.Gap(20),
			).Children(func() {
				ui.Dynamic(func() {
					sec := sh.settingsSec.Get()
					ui.Untrack(func() struct{} {
						switch sec {
						case sectionTerminal:
							sh.renderSettingsTerminalSection(tokens)
						case sectionKeybindings:
							sh.renderSettingsKeybindingsSection(tokens)
						case sectionADE:
							sh.renderSettingsADESection(tokens)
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
}

func (sh *Shell) renderSettingsAppearanceSection(tokens kit.Tokens) {
	sh.mu.RLock()
	curLocale := sh.settings.Locale
	curThemeID := sh.resolvedTheme.ID()
	curUISize := sh.tokens.UIFont.Size
	sh.mu.RUnlock()

	renderSettingsHeading(tokens, "Language")
	renderSettingsRow(tokens, "Interface language", "Changes apply immediately.", func() {
		sh.renderSettingsChoice(tokens, "English", curLocale == config.LocaleEN, func() {
			sh.SetLocale(config.LocaleEN)
		})
		sh.renderSettingsChoice(tokens, "简体中文", curLocale == config.LocaleZhCN, func() {
			sh.SetLocale(config.LocaleZhCN)
		})
	})

	renderSettingsHeading(tokens, "Themes")
	renderSettingsRow(tokens, "Current theme", "Bundled NeoWarp color schemes.", func() {
		sh.renderSettingsChoice(tokens, "Windows Terminal Campbell", curThemeID == theme.CampbellThemeID, func() {
			_ = sh.SetTheme(config.ThemeRef{ID: theme.CampbellThemeID})
		})
		sh.renderSettingsChoice(tokens, "Dark", curThemeID == theme.DarkThemeID, func() {
			_ = sh.SetTheme(config.ThemeRef{ID: theme.DarkThemeID})
		})
		sh.renderSettingsChoice(tokens, "Light", curThemeID == theme.LightThemeID, func() {
			_ = sh.SetTheme(config.ThemeRef{ID: theme.LightThemeID})
		})
	})

	renderSettingsHeading(tokens, "Interface Typography")
	renderSettingsRow(
		tokens,
		"UI font size",
		fmt.Sprintf("Current: %.0f px (independent of terminal font).", curUISize),
		func() {
			sh.renderSettingsChoice(tokens, "−", false, func() {
				sh.adjustUIFontSize(-1)
			})
			kit.TabularText(
				fmt.Sprintf("%.0fpx", curUISize),
				kit.ApplyUIFont(tokens.UIFont),
				s.TextColor(kit.Color(tokens.Palette.TextMain)),
			)
			sh.renderSettingsChoice(tokens, "+", false, func() {
				sh.adjustUIFontSize(1)
			})
		},
	)
}

func (sh *Shell) renderSettingsTerminalSection(tokens kit.Tokens) {
	sh.mu.RLock()
	tf := sh.tokens.TerminalFont
	sh.mu.RUnlock()

	renderSettingsHeading(tokens, "Terminal Font")
	renderSettingsRow(tokens, "Monospace family", "Bundled Hack typeface is registered at startup.", func() {
		for _, fam := range []string{"Hack", "Cascadia Mono", "Consolas"} {
			family := fam
			sh.renderSettingsChoice(tokens, family, strings.EqualFold(tf.Family, family), func() {
				sh.setTerminalFontFamily(family)
			})
		}
	})
	renderSettingsRow(
		tokens,
		"Terminal font size",
		fmt.Sprintf("Current: %.0f px (applied to new terminals).", tf.Size),
		func() {
			sh.renderSettingsChoice(tokens, "−", false, func() {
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

	renderSettingsHeading(tokens, "Resources")
	renderSettingsRow(
		tokens,
		"Scrollback budget",
		fmt.Sprintf("Per-terminal cap %d MiB; Kitty image limit disabled (%d).",
			DefaultTerminalScrollback/(1024*1024), DefaultTerminalImageLimit),
		func() {
			kit.Badge(kit.BadgeProps{
				Tokens:  tokens,
				Text:    "4 MiB / 64 MiB",
				Tone:    kit.BadgeMuted,
				Tabular: true,
			})
		},
	)
}

func (sh *Shell) renderSettingsKeybindingsSection(tokens kit.Tokens) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	renderSettingsHeading(tokens, "Keyboard shortcuts")
	bindings := []struct {
		name  string
		chord string
	}{
		{name: "New tab", chord: sh.shortcutFor(config.ActionNewTab)},
		{name: "Close tab", chord: sh.shortcutFor(config.ActionCloseTab)},
		{name: "Reopen closed tab", chord: sh.shortcutFor(config.ActionUndoCloseTab)},
		{name: "Split right", chord: sh.shortcutFor(config.ActionSplitV)},
		{name: "Split down", chord: sh.shortcutFor(config.ActionSplitH)},
		{name: "Find in terminal", chord: sh.shortcutFor(config.ActionFindBar)},
		{name: "Command Palette", chord: "Ctrl+Shift+P"},
		{name: "Toggle Rich Input", chord: sh.shortcutFor(config.ActionRichInput)},
		{name: "Open Settings", chord: "Ctrl+,"},
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.MaxWidth(640),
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
	renderSettingsHeading(tokens, "On-Demand ADE Modules")
	renderSettingsRow(
		tokens,
		"Runtime overhead status",
		fmt.Sprintf("BasicModeClean=%v · Optional processes=%d · Runtime refs=%d",
			diag.BasicModeClean, diag.OptionalProcesses, diag.ActiveRuntimeRefs),
		func() {
			sh.renderSettingsChoice(tokens, "Deactivate All Optional", false, func() {
				_ = sh.DeactivateAllOptional(context.Background())
				sh.bumpChrome()
			})
		},
	)
	renderSettingsRow(tokens, "Declarative Views", "Open native zero-WebView plugin view surface.", func() {
		sh.renderSettingsChoice(tokens, "Open Views", false, func() {
			sh.CloseSettings()
			sh.OpenDeclarativePane()
		})
	})
	renderSettingsRow(tokens, "Approvals Panel", "Open L2/L3 governance & worktree approval queue.", func() {
		sh.renderSettingsChoice(tokens, "Open Approvals", false, func() {
			sh.CloseSettings()
			sh.OpenApprovalsPane()
		})
	})
	renderSettingsRow(tokens, "Vibe Research Workbench", "Open 10k-row comparison table, native charts & provenance.", func() {
		sh.renderSettingsChoice(tokens, "Open Research", false, func() {
			sh.CloseSettings()
			sh.OpenResearchWorkbench()
		})
	})
}

func (sh *Shell) renderSettingsAboutSection(tokens kit.Tokens) {
	renderSettingsHeading(tokens, "About NeoWarp ADE")
	renderSettingsRow(tokens, "Version", sh.cfg.AppVersion, func() {
		kit.Badge(kit.BadgeProps{Tokens: tokens, Text: "Zero-WebView Native", Tone: kit.BadgeAccent})
	})
	renderSettingsRow(tokens, "GUI Framework", "MyGo Native "+MyGoVersion(), func() {
		kit.Badge(kit.BadgeProps{Tokens: tokens, Text: AutomationMode(), Tone: kit.BadgeMuted})
	})
	renderSettingsRow(tokens, "License", "GNU AGPL v3 + MIT third-party attributions (Hack, ConPTY, Ghostty VT).", nil)
}

func renderSettingsHeading(tokens kit.Tokens, title string) {
	ui.Text(title).Style(
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(tokens.UIFont.Size+3),
		s.FontWeight(s.Semibold),
		s.TextColor(kit.Color(tokens.Palette.TextMain)),
		s.Margin(4, 0, 0, 0),
		s.NoWrap(true),
	)
}

func renderSettingsRow(tokens kit.Tokens, title, subtitle string, control func()) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)

	ui.Row().Style(
		s.Width(s.Fill),
		s.MaxWidth(680),
		s.Padding(12, 0),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(16),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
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

func (sh *Shell) renderSettingsChoice(tokens kit.Tokens, label string, selected bool, onClick func()) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	bg := kit.Color(p.Surface1)
	border := kit.Color(p.Outline)
	fg := kit.Color(p.TextSub)
	if selected {
		bg = kit.Color(p.AccentOverlay)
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
	sh.mu.Unlock()
	sh.bumpChrome()
}

func (sh *Shell) setTerminalFontFamily(family string) {
	sh.mu.Lock()
	sh.settings.TerminalFont.Family = family
	sh.tokens = kit.TokensFromTheme(sh.resolvedTheme, sh.settings.UIFont, sh.settings.TerminalFont)
	sh.mu.Unlock()
	sh.bumpChrome()
}

func (sh *Shell) adjustTerminalFontSize(delta float32) {
	sh.mu.Lock()
	sh.settings.TerminalFont.Size = kit.NormalizeTerminalFont(config.FontSpec{
		Family:     sh.tokens.TerminalFont.Family,
		Size:       sh.tokens.TerminalFont.Size + delta,
		Weight:     sh.settings.TerminalFont.Weight,
		LineHeight: sh.settings.TerminalFont.LineHeight,
	}).Size
	sh.tokens = kit.TokensFromTheme(sh.resolvedTheme, sh.settings.UIFont, sh.settings.TerminalFont)
	sh.mu.Unlock()
	sh.bumpChrome()
}
