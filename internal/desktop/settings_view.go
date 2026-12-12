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
	hasChevron bool
}

var settingsNavItems = []settingsNavEntry{
	{id: sectionAppearance, label: "Appearance"},
	{id: sectionCode, label: "Code", hasChevron: true},
	{id: sectionFeatures, label: "Features"},
	{id: sectionKeybindings, label: "Keyboard shortcuts"},
	{id: sectionADE, label: "ADE & Plugins"},
	{id: sectionPrivacy, label: "Privacy"},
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
								ui.Text(item.label).Style(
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
					ui.Text("Open settings file").Style(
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
				s.Padding(20, 48, 32, 48),
			).Children(func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.MaxWidth(760),
					s.Gap(8),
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
	dir := strings.TrimSpace(sh.cfg.DataDir)
	if dir == "" {
		if resolved, err := config.ResolveDataDir(); err == nil {
			dir = resolved
		}
	}
	if dir == "" {
		return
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
	sh.mu.RUnlock()

	langLabel := "English"
	if curLocale == config.LocaleZhCN {
		langLabel = "简体中文"
	}

	renderSettingsHeading(tokens, "Language")
	renderSettingsRow(tokens, "Interface language", "Changes apply immediately.", func() {
		renderSettingsDropdown(tokens, "Interface language selector", langLabel, func() {
			if curLocale == config.LocaleEN {
				sh.SetLocale(config.LocaleZhCN)
			} else {
				sh.SetLocale(config.LocaleEN)
			}
		})
	})
	renderSettingsDivider(tokens)

	renderSettingsHeading(tokens, "Themes")
	renderSettingsRow(tokens, "Sync with OS", "Automatically switch between light and dark themes when your system does.", func() {
		renderSettingsToggle(tokens, "Sync with OS", false, nil)
	})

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
		ui.Text("Current theme").Style(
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

	renderSettingsHeading(tokens, "Window")
	renderSettingsRow(tokens, "Confirm before closing", "", func() {
		renderSettingsToggle(tokens, "Confirm before closing", false, nil)
	})
	renderSettingsRow(tokens, "Open new windows with custom size", "", func() {
		renderSettingsToggle(tokens, "Open new windows with custom size", false, nil)
	})
	renderSettingsRow(tokens, "Window Opacity: 100", "", func() {
		renderSettingsSlider(tokens, 1.0)
	})
	renderSettingsRow(tokens, "Window backdrop", "Backdrop is not visible at opacity 100%", func() {
		renderSettingsDropdown(tokens, "Window backdrop selector", "No material", nil)
	})
	renderSettingsRow(
		tokens,
		"Zoom",
		"Adjusts the default zoom level across all windows",
		func() {
			sh.renderSettingsChoice(tokens, "−", false, func() {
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

	renderSettingsHeading(tokens, "Terminal & Code Font")
	renderSettingsRow(tokens, "Monospace family", "Bundled MIT Hack font is registered at startup.", func() {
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
		fmt.Sprintf("Current: %.0f px (applied to new terminals and code previews).", tf.Size),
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
	renderSettingsRow(
		tokens,
		"UI font size",
		fmt.Sprintf("Current: %.0f px (independent of terminal font).", uf.Size),
		func() {
			sh.renderSettingsChoice(tokens, "−", false, func() {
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
	renderSettingsHeading(tokens, "Terminal & Resources")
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
	renderSettingsRow(
		tokens,
		"Shell integration",
		"Emits OSC 7 working directory and OSC 133 prompt markers.",
		func() {
			renderSettingsToggle(tokens, "Shell integration", true, nil)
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

func (sh *Shell) renderSettingsPrivacySection(tokens kit.Tokens) {
	renderSettingsHeading(tokens, "Privacy & Governance")
	renderSettingsRow(
		tokens,
		"Local-only telemetry",
		"NeoWarp ADE never uploads telemetry or shell history; crash reports stay local.",
		func() {
			renderSettingsToggle(tokens, "Local-only telemetry", true, nil)
		},
	)
	renderSettingsRow(
		tokens,
		"Secret redaction",
		"Streaming & structured credential redaction enabled for logs and artifacts.",
		func() {
			renderSettingsToggle(tokens, "Secret redaction", true, nil)
		},
	)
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
		s.FontSize(tokens.UIFont.Size+4),
		s.FontWeight(s.Semibold),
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

func renderSettingsSlider(tokens kit.Tokens, frac float32) {
	p := tokens.Palette
	ui.Row().Style(
		s.Width(160),
		s.Height(20),
		s.Align(s.Center),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Grow(1),
			s.Height(3),
			s.Radius(2),
			s.Background(kit.Color(p.TextSub)),
		)
		_ = frac
		ui.Box().Style(
			s.Size(14),
			s.Radius(7),
			s.Background(kit.Color(p.Raw.Foreground)),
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
		Weight:     sh.tokens.TerminalFont.Weight,
		LineHeight: sh.tokens.TerminalFont.LineHeight,
	}).Size
	sh.tokens = kit.TokensFromTheme(sh.resolvedTheme, sh.settings.UIFont, sh.settings.TerminalFont)
	sh.mu.Unlock()
	sh.bumpChrome()
}
