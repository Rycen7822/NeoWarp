package settings

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/egoist/mygo/ui"
)

func TestBuildExternalURLOpenSpecValidation(t *testing.T) {
	validCases := []struct {
		name       string
		rawURL     string
		wantTarget string
	}{
		{
			name:       "standard https repo",
			rawURL:     "https://github.com/Rycen7822/NeoWarp",
			wantTarget: "https://github.com/Rycen7822/NeoWarp",
		},
		{
			name:       "trimmed spaces with query and fragment",
			rawURL:     "  https://example.com/docs?v=1#top  ",
			wantTarget: "https://example.com/docs?v=1#top",
		},
		{
			name:       "uppercase scheme normalized",
			rawURL:     "HTTPS://example.com/path",
			wantTarget: "https://example.com/path",
		},
		{
			name:       "ipv6 host with port",
			rawURL:     "https://[::1]:8443/status",
			wantTarget: "https://[::1]:8443/status",
		},
	}

	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			spec, err := BuildExternalURLOpenSpec("linux", tc.rawURL)
			if err != nil {
				t.Fatalf("BuildExternalURLOpenSpec(%q) unexpected err: %v", tc.rawURL, err)
			}
			if spec.Command != "xdg-open" || spec.Target != tc.wantTarget {
				t.Fatalf("unexpected spec: %+v, want target %q", spec, tc.wantTarget)
			}
		})
	}

	invalidCases := []struct {
		name   string
		rawURL string
	}{
		{name: "empty", rawURL: ""},
		{name: "spaces", rawURL: "   "},
		{name: "http scheme", rawURL: "http://example.com"},
		{name: "javascript scheme", rawURL: "javascript:alert(1)"},
		{name: "file scheme", rawURL: "file:///etc/passwd"},
		{name: "missing host", rawURL: "https://"},
		{name: "empty host with path", rawURL: "https:///path"},
		{name: "port without hostname", rawURL: "https://:443/path"},
		{name: "trailing newline", rawURL: "https://example.com\n"},
		{name: "embedded crlf", rawURL: "https://example.com/\r\nx"},
		{name: "nul byte", rawURL: "https://example.com/\x00"},
		{name: "del byte", rawURL: "https://example.com/\x7f"},
		{name: "tab control", rawURL: "https://example.com/a\tb"},
		{name: "flag injection", rawURL: "-flag"},
		{name: "invalid host space", rawURL: "https://bad host/path"},
	}

	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			spec, err := BuildExternalURLOpenSpec("linux", tc.rawURL)
			if err == nil {
				t.Fatalf("BuildExternalURLOpenSpec(%q) succeeded (%+v), want error", tc.rawURL, spec)
			}
		})
	}
}

func TestNoHardcodedRGBHexInSettings(t *testing.T) {
	hexRe := regexp.MustCompile(`#[0-9A-Fa-f]{6}\b`)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read internal/desktop/settings dir: %v", err)
	}
	scanned := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if m := hexRe.Find(data); m != nil {
			t.Fatalf("%s contains hardcoded RGB hex literal %q; must derive via internal/desktop/theme", name, m)
		}
	}
	if scanned == 0 {
		t.Fatal("expected at least one non-test .go file in internal/desktop/settings")
	}
}

func TestSplitShortcutChord(t *testing.T) {
	cases := []struct {
		chord string
		want  []string
	}{
		{chord: "", want: nil},
		{chord: "   ", want: nil},
		{chord: "Ctrl+Shift+T", want: []string{"Ctrl", "Shift", "T"}},
		{chord: "Ctrl+,", want: []string{"Ctrl", ","}},
		{chord: "Ctrl++", want: []string{"Ctrl", "+"}},
		{chord: "+", want: []string{"+"}},
	}
	for _, tc := range cases {
		got := splitShortcutChord(tc.chord)
		if len(got) != len(tc.want) {
			t.Fatalf("splitShortcutChord(%q) = %v, want %v", tc.chord, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("splitShortcutChord(%q)[%d] = %q, want %q", tc.chord, i, got[i], tc.want[i])
			}
		}
	}
}

type fakeSettingsHost struct {
	tr                       *i18n.Translator
	st                       config.Settings
	km                       *config.Keymap
	state                    *State
	lastAction               string
	lastChord                string
	opacity                  int
	selfControlToggles       int
	externalToggles          int
	copyConfigCalls          int
	resetTokenCalls          int
	liveMinRefreshCalls      []int
	liveMaxPointsCalls       []int
	liveIdleSlowdownCalls    []int
	liveAutoPauseCalls       []bool
	liveLoopbackCalls        []bool
	botPluginRefreshCalls    int
	botPluginApplyRequests   []BotPluginApplyRequest
	hotUpdateAutoSwapToggles int
	selfHotSwapCalls         int
	channelRefreshCalls      int
	channelSaveCalls         []ChannelSaveRequest
	channelTestCalls         []ChannelTestRequest
	channelPairingCalls      []string
	channelCopiedTexts       []string
	factoryRefreshCalls      int
	factoryConfigUpdates     []config.FactoryPluginConfig
}

func (h *fakeSettingsHost) Translator() *i18n.Translator { return h.tr }
func (h *fakeSettingsHost) Snapshot() Snapshot {
	return Snapshot{
		Settings:     h.st,
		ThemeID:      theme.CampbellThemeID,
		ThemeName:    "Windows Terminal Campbell",
		UIFont:       kit.NormalizeUIFont(h.st.UIFont),
		TerminalFont: kit.NormalizeTerminalFont(h.st.TerminalFont),
		Keymap:       h.km,
	}
}
func (h *fakeSettingsHost) OpenSettingsFile()                 {}
func (h *fakeSettingsHost) CloseSettings()                    {}
func (h *fakeSettingsHost) SetLocale(config.Locale)           {}
func (h *fakeSettingsHost) ToggleSyncThemeWithOS()            {}
func (h *fakeSettingsHost) SetLightTheme(config.ThemeRef)     {}
func (h *fakeSettingsHost) SetDarkTheme(config.ThemeRef)      {}
func (h *fakeSettingsHost) SetTheme(config.ThemeRef) error    { return nil }
func (h *fakeSettingsHost) ApplyCustomThemePath(string) error { return nil }
func (h *fakeSettingsHost) ToggleConfirmBeforeClosing()       {}
func (h *fakeSettingsHost) ToggleOpenWindowsAtCustomSize()    {}
func (h *fakeSettingsHost) AdjustCustomWindowCols(int)        {}
func (h *fakeSettingsHost) AdjustCustomWindowRows(int)        {}
func (h *fakeSettingsHost) AdjustWindowOpacity(delta int) {
	h.opacity = ClampWindowOpacity(h.opacity + delta)
}
func (h *fakeSettingsHost) SetWindowOpacity(next int)             { h.opacity = ClampWindowOpacity(next) }
func (h *fakeSettingsHost) SetUIZoomPercent(int)                  {}
func (h *fakeSettingsHost) ResetUIZoom()                          {}
func (h *fakeSettingsHost) SetMotionMode(mode config.MotionMode)  { h.st.MotionMode = mode }
func (h *fakeSettingsHost) SetInputMode(config.InputMode)         {}
func (h *fakeSettingsHost) SetInputPosition(config.InputPosition) {}
func (h *fakeSettingsHost) ToggleDimInactivePanes()               {}
func (h *fakeSettingsHost) ToggleFocusFollowsMouse()              {}
func (h *fakeSettingsHost) AvailableFontFamilies(bool) []string   { return []string{"Hack"} }
func (h *fakeSettingsHost) SetUIFontFamily(string)                {}
func (h *fakeSettingsHost) AdjustUIFontSize(float32)              {}
func (h *fakeSettingsHost) SetTerminalFontFamily(string)          {}
func (h *fakeSettingsHost) SetTerminalFontWeight(int)             {}
func (h *fakeSettingsHost) AdjustTerminalFontSize(float32)        {}
func (h *fakeSettingsHost) ResetTerminalFontSize()                {}
func (h *fakeSettingsHost) AdjustTerminalLineHeight(float32)      {}
func (h *fakeSettingsHost) ResetTerminalLineHeight()              {}
func (h *fakeSettingsHost) SetMinimumContrast(float32)            {}
func (h *fakeSettingsHost) ToggleTerminalFontLigatures()          {}
func (h *fakeSettingsHost) SetCursorType(config.CursorStyle)      {}
func (h *fakeSettingsHost) ToggleCursorBlink()                    {}
func (h *fakeSettingsHost) ToggleShowTabIndicators()              {}
func (h *fakeSettingsHost) SetTabClosePosition(config.TabClosePosition) {
}
func (h *fakeSettingsHost) SetNewTabPlacement(config.NewTabPlacement) {}
func (h *fakeSettingsHost) SetTerminalPadding(int)                    {}
func (h *fakeSettingsHost) ToggleOpenFilesExternally()                {}
func (h *fakeSettingsHost) SetEditorLineNumbers(config.EditorLineNumbers) {
}
func (h *fakeSettingsHost) TogglePreviewWordWrap()                  {}
func (h *fakeSettingsHost) ToggleReviewWordWrap()                   {}
func (h *fakeSettingsHost) SetReviewDiffLayout(config.DiffLayout)   {}
func (h *fakeSettingsHost) SetAutoCollapseDiffLines(int)            {}
func (h *fakeSettingsHost) ToggleRestoreSessionOnStartup()          {}
func (h *fakeSettingsHost) AdjustScrollMultiplier(float32)          {}
func (h *fakeSettingsHost) SetScrollbackMiB(int)                    {}
func (h *fakeSettingsHost) SetStartupShell(string)                  {}
func (h *fakeSettingsHost) ApplyCustomShellPath(string)             {}
func (h *fakeSettingsHost) SetWorkingDirMode(config.WorkingDirMode) {}
func (h *fakeSettingsHost) ApplyCustomWorkingDir(string)            {}
func (h *fakeSettingsHost) ToggleUndoCloseEnabled()                 {}
func (h *fakeSettingsHost) AdjustUndoCloseMax(int)                  {}
func (h *fakeSettingsHost) ToggleShellIntegration()                 {}
func (h *fakeSettingsHost) ToggleOptionAsAlt()                      {}
func (h *fakeSettingsHost) ToggleMiddleClickPaste()                 {}
func (h *fakeSettingsHost) SetRightClickAction(config.RightClickAction) {
}
func (h *fakeSettingsHost) ToggleCopyOnSelect()                       {}
func (h *fakeSettingsHost) SetClipboardPolicy(config.ClipboardPolicy) {}
func (h *fakeSettingsHost) ToggleShowExitMessage()                    {}
func (h *fakeSettingsHost) SetGraphicsBackend(config.GraphicsBackend) {
}
func (h *fakeSettingsHost) TogglePreferLowPowerGPU() {}
func (h *fakeSettingsHost) ToggleHotUpdateAutoSwap() {
	h.hotUpdateAutoSwapToggles++
	h.st.HotUpdateAutoSwap = !h.st.HotUpdateAutoSwap
}
func (h *fakeSettingsHost) TriggerSelfHotSwap() { h.selfHotSwapCalls++ }
func (h *fakeSettingsHost) UpdateKeybinding(action, rawChord string) error {
	h.lastAction = action
	h.lastChord = rawChord
	return nil
}
func (h *fakeSettingsHost) ResetKeybinding(string)     {}
func (h *fakeSettingsHost) ResetAllKeybindings()       {}
func (h *fakeSettingsHost) SetChatDefaultAgent(string) {}
func (h *fakeSettingsHost) ToggleChatQueueFollowUps()  {}
func (h *fakeSettingsHost) SetChatContentWidth(width string) {
	h.st.ChatContentWidth = width
}
func (h *fakeSettingsHost) SetChatStepsExpandHeight(mode string) {
	h.st.ChatStepsExpandHeight = mode
}
func (h *fakeSettingsHost) SetChatThinkingExpandHeight(mode string) {
	h.st.ChatThinkingExpandHeight = mode
}
func (h *fakeSettingsHost) SetChatToolOutputExpandHeight(mode string) {
	h.st.ChatToolOutputExpandHeight = mode
}
func (h *fakeSettingsHost) SetChatInlineDiffExpandHeight(mode string) {
	h.st.ChatInlineDiffExpandHeight = mode
}
func (h *fakeSettingsHost) AdjustChatFontScale(int)         {}
func (h *fakeSettingsHost) ToggleBotsEnabled()              {}
func (h *fakeSettingsHost) ToggleBotsKeepDaemonAlive()      {}
func (h *fakeSettingsHost) ToggleBotsAutoApproveUIActions() {}
func (h *fakeSettingsHost) RefreshBotPlugins() {
	h.botPluginRefreshCalls++
}
func (h *fakeSettingsHost) ApplyBotPlugin(req BotPluginApplyRequest) {
	h.botPluginApplyRequests = append(h.botPluginApplyRequests, req)
}
func (h *fakeSettingsHost) SetLiveUIMinRefreshSec(sec int) {
	h.liveMinRefreshCalls = append(h.liveMinRefreshCalls, sec)
	h.st.LiveUIMinRefreshSec = sec
}
func (h *fakeSettingsHost) SetLiveUIMaxPoints(maxPoints int) {
	h.liveMaxPointsCalls = append(h.liveMaxPointsCalls, maxPoints)
	h.st.LiveUIMaxPoints = maxPoints
}
func (h *fakeSettingsHost) SetLiveUIIdleSlowdownSec(sec int) {
	h.liveIdleSlowdownCalls = append(h.liveIdleSlowdownCalls, sec)
	h.st.LiveUIIdleSlowdownSec = config.IntPtr(sec)
}
func (h *fakeSettingsHost) SetLiveUIAutoPauseInactive(enabled bool) {
	h.liveAutoPauseCalls = append(h.liveAutoPauseCalls, enabled)
	h.st.LiveUIAutoPauseInactive = config.BoolPtr(enabled)
}
func (h *fakeSettingsHost) SetLiveUILoopbackHTTPEnabled(enabled bool) {
	h.liveLoopbackCalls = append(h.liveLoopbackCalls, enabled)
	h.st.LiveUILoopbackHTTPEnabled = config.BoolPtr(enabled)
}
func (h *fakeSettingsHost) ToggleAgentSelfControlPlugin() {
	h.selfControlToggles++
	h.st.AgentSelfControlPluginEnabled = !h.st.AgentSelfControlPluginEnabled
	if h.state != nil {
		h.state.SelfControlFeedback.Set("")
	}
}
func (h *fakeSettingsHost) ToggleAgentSelfControlExternalClients() {
	h.externalToggles++
	if !h.st.AgentSelfControlPluginEnabled {
		return
	}
	h.st.AgentSelfControlExternalClients = !h.st.AgentSelfControlExternalClients
	if h.state != nil {
		h.state.SelfControlFeedback.Set("")
	}
}
func (h *fakeSettingsHost) CopyAgentSelfControlConfig() {
	h.copyConfigCalls++
	if h.state != nil {
		h.state.SelfControlFeedback.Set(i18n.KeySettingsSelfControlConfigCopied)
	}
}
func (h *fakeSettingsHost) ResetAgentSelfControlToken() {
	h.resetTokenCalls++
	if h.state != nil {
		h.state.SelfControlFeedback.Set(i18n.KeySettingsSelfControlTokenReset)
	}
}
func (h *fakeSettingsHost) ADEDiagnostics() ADEDiagnosticsSummary {
	return ADEDiagnosticsSummary{BasicModeClean: true}
}
func (h *fakeSettingsHost) DeactivateAllOptional() {}
func (h *fakeSettingsHost) OpenApprovalsPane()     {}
func (h *fakeSettingsHost) RefreshChannels() {
	h.channelRefreshCalls++
}
func (h *fakeSettingsHost) SaveChannelConfig(req ChannelSaveRequest) {
	h.channelSaveCalls = append(h.channelSaveCalls, req)
	if h.state != nil {
		h.state.SetChannelFeedback(req.ChannelID, h.tr.T(i18n.KeySettingsChannelsSaved), false)
	}
}
func (h *fakeSettingsHost) TestChannelConnection(req ChannelTestRequest) {
	h.channelTestCalls = append(h.channelTestCalls, req)
	if h.state != nil {
		h.state.SetChannelFeedback(req.ChannelID, h.tr.Tf(i18n.KeySettingsChannelsTestOk, 42), false)
	}
}
func (h *fakeSettingsHost) CreateChannelPairing(channelID string) {
	h.channelPairingCalls = append(h.channelPairingCalls, channelID)
	if h.state != nil {
		h.state.SetChannelPairing(channelID, ChannelPairingResult{
			Code:      "654321",
			ExpiresAt: "2026-12-30T01:00:00Z",
		})
	}
}
func (h *fakeSettingsHost) CopyChannelText(text string) {
	h.channelCopiedTexts = append(h.channelCopiedTexts, text)
}
func (h *fakeSettingsHost) RefreshFactoryPlugin() {
	h.factoryRefreshCalls++
}
func (h *fakeSettingsHost) UpdateFactoryPluginConfig(cfg config.FactoryPluginConfig) {
	norm := cfg.Normalized()
	h.st.FactoryPlugin = norm
	h.factoryConfigUpdates = append(h.factoryConfigUpdates, norm)
	if h.state != nil {
		h.state.SetFactoryFeedback(h.tr.T(i18n.KeySettingsFactorySaved), false)
	}
}
func (h *fakeSettingsHost) ToggleSecretRedaction()                      {}
func (h *fakeSettingsHost) AddCustomSecretPattern(string, string) error { return nil }
func (h *fakeSettingsHost) RemoveCustomSecretPattern(int)               {}
func (h *fakeSettingsHost) AddRecommendedSecretPatterns()               {}
func (h *fakeSettingsHost) About() AboutInfo {
	return AboutInfo{AppVersion: "1.0.0-test", MyGoVersion: "1.0.0-beta.11"}
}
func (h *fakeSettingsHost) CopyVersion() {}

func TestSettingsUIKeybindingsSliderAndSearch(t *testing.T) {
	cfg := config.DefaultSettings()
	cfg.WindowOpacity = 90
	km, err := config.NewKeymap(nil)
	if err != nil {
		t.Fatalf("NewKeymap: %v", err)
	}
	host := &fakeSettingsHost{
		tr:      i18n.NewTranslator(config.LocaleEN),
		st:      cfg,
		km:      km,
		opacity: 90,
	}
	st := NewState(cfg)
	st.Open.Set(true)
	st.Active.Set(true)

	for _, th := range []theme.Theme{theme.Campbell(), theme.Light()} {
		tokens := kit.TokensFromTheme(th, cfg.UIFont, cfg.TerminalFont)
		tt := ui.NewTester(func() {
			Render(ViewProps{Tokens: tokens, State: st, Host: host})
		}, 1280, 900)
		for _, sec := range []Section{
			SectionAppearance,
			SectionCode,
			SectionFeatures,
			SectionKeybindings,
			SectionADE,
			SectionPrivacy,
			SectionAbout,
		} {
			st.Section.Set(sec)
			tt.Frame()
		}
		tt.Close()
	}

	tokens := kit.TokensFromTheme(theme.Campbell(), cfg.UIFont, cfg.TerminalFont)
	st.Section.Set(SectionAppearance)
	tt := ui.NewTester(func() {
		Render(ViewProps{Tokens: tokens, State: st, Host: host})
	}, 1280, 900)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Window Opacity slider"); err != nil {
		t.Fatalf("focus opacity slider: %v", err)
	}
	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	if host.opacity != 85 {
		t.Fatalf("opacity after KeyLeft = %d, want 85", host.opacity)
	}
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if host.opacity != 90 {
		t.Fatalf("opacity after KeyRight = %d, want 90", host.opacity)
	}

	st.Search.Set("zzznomatch")
	tt.Frame()
	if !tt.HasText("No matching settings") {
		t.Fatal("expected empty nav search state")
	}
	st.Search.Set("")
	tt.Frame()

	st.SelectSection(SectionKeybindings)
	tt.Frame()
	if !tt.HasText("Decrease reasoning effort") || !tt.HasText("Increase reasoning effort") {
		t.Fatal("expected reasoning effort shortcuts to be listed in keybindings settings")
	}
	st.KBSearch.Set("zzznomatch")
	tt.Frame()
	if !tt.HasText("No matching shortcuts") {
		t.Fatal("expected empty shortcut search state")
	}
	st.KBSearch.Set("")
	tt.Frame()

	if err := tt.Click("Edit New tab"); err != nil {
		t.Fatalf("click Edit New tab: %v", err)
	}
	tt.Frame()
	if st.KBEditAction.Peek() != config.ActionNewTab {
		t.Fatalf("KBEditAction = %q, want %q", st.KBEditAction.Peek(), config.ActionNewTab)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if st.KBEditAction.Peek() != "" {
		t.Fatalf("KBEditAction after Escape = %q, want empty", st.KBEditAction.Peek())
	}

	if err := tt.Click("Edit New tab"); err != nil {
		t.Fatalf("re-open Edit New tab: %v", err)
	}
	tt.Frame()
	st.KBEditInput.Set("Ctrl+Alt+N")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if host.lastAction != config.ActionNewTab || host.lastChord != "Ctrl+Alt+N" {
		t.Fatalf("Enter submit = (%q, %q), want (%q, Ctrl+Alt+N)", host.lastAction, host.lastChord, config.ActionNewTab)
	}
}

func TestSettingsNavChevronAndSearchSuppressesSlide(t *testing.T) {
	cfg := config.DefaultSettings()
	km, err := config.NewKeymap(nil)
	if err != nil {
		t.Fatalf("NewKeymap: %v", err)
	}
	host := &fakeSettingsHost{tr: i18n.NewTranslator(config.LocaleEN), st: cfg, km: km}
	st := NewState(cfg)
	st.Open.Set(true)
	st.Active.Set(true)
	tok := kit.TokensFromTheme(theme.Campbell(), cfg.UIFont, cfg.TerminalFont)
	tt := ui.NewTester(func() {
		Render(ViewProps{Tokens: tok, State: st, Host: host})
	}, 1280, 1200)
	defer tt.Close()
	tt.Frame()
	tt.Advance(260 * time.Millisecond)

	st.CodeExpanded.Set(false)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected Code umbrella chevron + collapse to animate")
	}
	tt.Advance(260 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected Code umbrella collapse animation to settle")
	}

	st.Search.Set("term")
	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected settings nav search typing not to glide selection indicator")
	}

	st.Search.Set("")
	st.SelectSection(SectionAppearance)
	tt.Frame()
	if sr, ok := tt.Find("Window Opacity slider"); ok {
		cy := sr.Y + sr.H/2
		host.opacity = 100
		tt.PressButton(ui.Point{X: sr.X + sr.W - 8, Y: cy}, 0, 1)
		tt.MoveTo(ui.Point{X: sr.X + 8, Y: cy})
		tt.Frame()
		if host.opacity != 100 {
			t.Fatalf("expected opacity drag preview not to commit before release, got %d", host.opacity)
		}
		tt.ReleaseButton(ui.Point{X: sr.X + 8, Y: cy}, 0)
		tt.Frame()
		if host.opacity >= 100 {
			t.Fatalf("expected opacity drag release to commit new value, got %d", host.opacity)
		}
	}
}

func TestSettingsAgentSelfControlPluginCardAndLocales(t *testing.T) {
	for _, loc := range []config.Locale{config.LocaleEN, config.LocaleZhCN} {
		t.Run(string(loc), func(t *testing.T) {
			cfg := config.DefaultSettings()
			cfg.Locale = loc
			cfg.AgentSelfControlPluginEnabled = false
			cfg.AgentSelfControlExternalClients = true
			km, err := config.NewKeymap(nil)
			if err != nil {
				t.Fatalf("NewKeymap: %v", err)
			}
			tr := i18n.NewTranslator(loc)
			st := NewState(cfg)
			st.Open.Set(true)
			st.Active.Set(true)
			st.Section.Set(SectionADE)

			host := &fakeSettingsHost{tr: tr, st: cfg, km: km, state: st}
			rev := ui.NewSignal(0)
			tok := kit.TokensFromTheme(theme.Campbell(), cfg.UIFont, cfg.TerminalFont)
			tok.Locale = loc
			tt := ui.NewTester(func() {
				ui.Dynamic(func() {
					_ = rev.Get()
					Render(ViewProps{Tokens: tok, State: st, Host: host})
				})
			}, 1280, 1600)
			defer tt.Close()
			tt.Frame()

			if !tt.HasText(tr.T(i18n.KeySettingsSelfControlHeading)) {
				t.Fatalf("missing self-control heading %q", tr.T(i18n.KeySettingsSelfControlHeading))
			}
			for _, key := range []i18n.Key{
				i18n.KeySettingsChatContentWidth,
				i18n.KeySettingsChatStepsExpandHeight,
				i18n.KeySettingsChatThinkingExpandHeight,
				i18n.KeySettingsChatToolOutputExpandHeight,
				i18n.KeySettingsChatInlineDiffExpandHeight,
			} {
				if !tt.HasText(tr.T(key)) {
					t.Fatalf("missing chat size label %q", tr.T(key))
				}
			}
			if _, ok := tt.Find(tr.T(i18n.KeySettingsChatWidthDefault)); ok {
				t.Fatal("chat width must use a slider instead of fixed preset buttons")
			}
			if _, ok := tt.Find(tr.T(i18n.KeySettingsChatStepsExpandHeight) + ": " + tr.T(i18n.KeySettingsChatExpandFullA11y)); ok {
				t.Fatal("chat expand heights must use sliders instead of fixed preset buttons")
			}

			if err := tt.Focus("Chat transcript width slider"); err != nil {
				t.Fatalf("focus chat transcript width slider: %v", err)
			}
			tt.Key(0, ui.KeyRight)
			tt.Frame()
			if host.st.EffectiveChatContentWidth() != "720" {
				t.Fatalf("width after KeyRight = %q, want %q", host.st.EffectiveChatContentWidth(), "720")
			}
			tt.Key(0, ui.KeyEnd)
			tt.Frame()
			if host.st.EffectiveChatContentWidth() != config.ChatContentWidthFull {
				t.Fatalf("width after KeyEnd = %q, want %q", host.st.EffectiveChatContentWidth(), config.ChatContentWidthFull)
			}
			tt.Key(0, ui.KeyLeft)
			tt.Frame()
			if host.st.EffectiveChatContentWidth() != "960" {
				t.Fatalf("width after KeyLeft from full = %q, want %q", host.st.EffectiveChatContentWidth(), "960")
			}
			tt.Key(0, ui.KeyHome)
			tt.Frame()
			if host.st.EffectiveChatContentWidth() != "700" {
				t.Fatalf("width after KeyHome = %q, want %q", host.st.EffectiveChatContentWidth(), "700")
			}

			if err := tt.Focus("Agent steps height slider"); err != nil {
				t.Fatalf("focus agent steps slider: %v", err)
			}
			tt.Key(0, ui.KeyEnd)
			tt.Frame()
			if host.st.EffectiveChatStepsExpandHeight() != config.ChatExpandHeightFull ||
				host.st.EffectiveChatThinkingExpandHeight() != config.ChatExpandHeightLarge ||
				host.st.EffectiveChatToolOutputExpandHeight() != config.ChatExpandHeightLarge ||
				host.st.EffectiveChatInlineDiffExpandHeight() != config.ChatExpandHeightLarge {
				t.Fatalf("steps full must not affect other expand heights: %+v", host.st)
			}
			if !tt.HasText(tr.T(i18n.KeySettingsChatExpandFull)) {
				t.Fatalf("expected live readout %q when steps slider is at end", tr.T(i18n.KeySettingsChatExpandFull))
			}

			if err := tt.Focus("Thinking block height slider"); err != nil {
				t.Fatalf("focus thinking slider: %v", err)
			}
			tt.Key(0, ui.KeyEnd)
			tt.Frame()
			if host.st.EffectiveChatThinkingExpandHeight() != "560" {
				t.Fatalf("thinking max must remain bounded at 560, got %q", host.st.EffectiveChatThinkingExpandHeight())
			}
			tt.Key(0, ui.KeyHome)
			tt.Frame()
			if host.st.EffectiveChatThinkingExpandHeight() != "320" {
				t.Fatalf("thinking min = %q, want %q", host.st.EffectiveChatThinkingExpandHeight(), "320")
			}

			if err := tt.Focus("Command output height slider"); err != nil {
				t.Fatalf("focus command output slider: %v", err)
			}
			tt.Key(0, ui.KeyEnd)
			tt.Frame()
			if host.st.EffectiveChatToolOutputExpandHeight() != config.ChatExpandHeightFull {
				t.Fatalf("command output at end = %q, want %q", host.st.EffectiveChatToolOutputExpandHeight(), config.ChatExpandHeightFull)
			}
			if r, ok := tt.Find("Command output height slider"); !ok {
				t.Fatal("missing command output slider rect")
			} else {
				tt.Drag(
					ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2},
					ui.Point{X: r.X + 4, Y: r.Y + r.H/2},
				)
				tt.Frame()
			}
			if host.st.EffectiveChatToolOutputExpandHeight() != "256" {
				t.Fatalf("command output after drag to left edge = %q, want %q", host.st.EffectiveChatToolOutputExpandHeight(), "256")
			}

			if err := tt.Focus("Inline diff height slider"); err != nil {
				t.Fatalf("focus inline diff slider: %v", err)
			}
			tt.Key(0, ui.KeyEnd)
			tt.Frame()
			if host.st.EffectiveChatInlineDiffExpandHeight() != "960" {
				t.Fatalf("inline diff max must remain bounded at 960, got %q", host.st.EffectiveChatInlineDiffExpandHeight())
			}
			tt.Key(0, ui.KeyHome)
			tt.Frame()
			if host.st.EffectiveChatInlineDiffExpandHeight() != "288" {
				t.Fatalf("inline diff min = %q, want %q", host.st.EffectiveChatInlineDiffExpandHeight(), "288")
			}
			if !tt.HasText(tr.T(i18n.KeySettingsSelfControlEnabled)) {
				t.Fatalf("missing self-control main toggle label %q", tr.T(i18n.KeySettingsSelfControlEnabled))
			}
			if !tt.HasText(tr.T(i18n.KeySettingsSelfControlExternalClients)) {
				t.Fatalf("missing self-control external label %q", tr.T(i18n.KeySettingsSelfControlExternalClients))
			}
			if tt.HasText("机器人") {
				t.Fatal("rendered ADE section must never contain forbidden translation")
			}
			wantOverhead := tr.Tf(
				i18n.KeySettingsSDOptionalProcessesD,
				tr.T(i18n.KeySettingsIdleZeroBackgroundOverhead),
				0,
			)
			if !tt.HasText(wantOverhead) {
				t.Fatalf("missing runtime overhead status %q", wantOverhead)
			}
			if _, ok := tt.Find("Copy Agent Self-Control config"); ok {
				t.Fatal("copy config button must be hidden when master toggle is off")
			}
			if _, ok := tt.Find("Reset Agent Self-Control token"); ok {
				t.Fatal("reset token button must be hidden when master toggle is off")
			}

			_ = tt.Click("Allow external local clients")
			tt.Frame()
			if host.externalToggles != 0 {
				t.Fatalf("disabled external toggle invoked callback %d times, want 0", host.externalToggles)
			}

			if err := tt.Click("Enable Agent Self-Control plugin"); err != nil {
				t.Fatalf("click master toggle: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if host.selfControlToggles != 1 || !host.st.AgentSelfControlPluginEnabled {
				t.Fatalf("master toggle did not enable plugin: calls=%d enabled=%v",
					host.selfControlToggles, host.st.AgentSelfControlPluginEnabled)
			}
			if !tt.HasText(tr.T(i18n.KeySettingsSelfControlCopyConfig)) {
				t.Fatalf("missing copy config button %q", tr.T(i18n.KeySettingsSelfControlCopyConfig))
			}
			if !tt.HasText(tr.T(i18n.KeySettingsSelfControlResetToken)) {
				t.Fatalf("missing reset token button %q", tr.T(i18n.KeySettingsSelfControlResetToken))
			}

			if err := tt.Click("Copy Agent Self-Control config"); err != nil {
				t.Fatalf("click copy config: %v", err)
			}
			tt.Frame()
			if host.copyConfigCalls != 1 || !tt.HasText(tr.T(i18n.KeySettingsSelfControlConfigCopied)) {
				t.Fatalf("copy config feedback missing: calls=%d", host.copyConfigCalls)
			}

			if err := tt.Click("Reset Agent Self-Control token"); err != nil {
				t.Fatalf("click reset token: %v", err)
			}
			tt.Frame()
			if host.resetTokenCalls != 1 || !tt.HasText(tr.T(i18n.KeySettingsSelfControlTokenReset)) {
				t.Fatalf("reset token feedback missing: calls=%d", host.resetTokenCalls)
			}

			if err := tt.Click("Allow external local clients"); err != nil {
				t.Fatalf("click external toggle: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if host.externalToggles != 1 || host.st.EffectiveAgentSelfControlExternalClients() {
				t.Fatalf("external toggle did not disable: calls=%d effective=%v",
					host.externalToggles, host.st.EffectiveAgentSelfControlExternalClients())
			}
			if _, ok := tt.Find("Copy Agent Self-Control config"); ok {
				t.Fatal("copy config button must hide when external clients toggle is off")
			}
		})
	}
}

func TestSettingsLiveMonitoringControlsAndSearch(t *testing.T) {
	for _, tc := range []struct {
		loc         config.Locale
		searchQuery string
	}{
		{loc: config.LocaleEN, searchQuery: "loopback"},
		{loc: config.LocaleZhCN, searchQuery: "回环"},
	} {
		t.Run(string(tc.loc), func(t *testing.T) {
			cfg := config.DefaultSettings()
			cfg.Locale = tc.loc
			cfg.BotsEnabled = false
			km, err := config.NewKeymap(nil)
			if err != nil {
				t.Fatalf("NewKeymap: %v", err)
			}
			tr := i18n.NewTranslator(tc.loc)
			st := NewState(cfg)
			st.Open.Set(true)
			st.Active.Set(true)
			st.Section.Set(SectionADE)

			host := &fakeSettingsHost{tr: tr, st: cfg, km: km, state: st}
			rev := ui.NewSignal(0)
			tok := kit.TokensFromTheme(theme.Campbell(), cfg.UIFont, cfg.TerminalFont)
			tok.Locale = tc.loc
			tt := ui.NewTester(func() {
				ui.Dynamic(func() {
					_ = rev.Get()
					Render(ViewProps{Tokens: tok, State: st, Host: host})
				})
			}, 1280, 1800)
			defer tt.Close()
			tt.Frame()

			st.Search.Set(tc.searchQuery)
			tt.Frame()
			if !tt.HasText(tr.T(i18n.KeySettingsNavAdePlugins)) {
				t.Fatalf("search %q did not match ADE & Plugins section", tc.searchQuery)
			}
			st.Search.Set("")
			tt.Frame()

			if !tt.HasText(tr.T(i18n.KeySettingsBotsLiveMonitoring)) {
				t.Fatalf("missing Live Monitoring sub-group heading %q", tr.T(i18n.KeySettingsBotsLiveMonitoring))
			}
			_ = tt.Click("Live monitoring minimum refresh selector")
			_ = tt.Click("Auto-pause inactive surfaces")
			_ = tt.Click("Allow local loopback HTTP probes")
			tt.Frame()
			if len(host.liveMinRefreshCalls) != 0 || len(host.liveAutoPauseCalls) != 0 || len(host.liveLoopbackCalls) != 0 {
				t.Fatalf("disabled Live Monitoring controls invoked callbacks when BotsEnabled=false")
			}

			host.st.BotsEnabled = true
			rev.Set(rev.Peek() + 1)
			tt.Frame()

			for _, key := range []i18n.Key{
				i18n.KeySettingsBotsLiveMinRefresh,
				i18n.KeySettingsBotsLiveMaxPoints,
				i18n.KeySettingsBotsLiveIdleSlowdown,
				i18n.KeySettingsBotsLiveAutoPause,
				i18n.KeySettingsBotsLiveLoopbackHTTP,
			} {
				if !tt.HasText(tr.T(key)) {
					t.Fatalf("missing Live Monitoring label %q", tr.T(key))
				}
			}

			if err := tt.Click("Live monitoring minimum refresh selector"); err != nil {
				t.Fatalf("open min refresh selector: %v", err)
			}
			tt.Frame()
			if err := tt.Click("5s"); err != nil {
				t.Fatalf("select 5s: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if len(host.liveMinRefreshCalls) != 1 || host.liveMinRefreshCalls[0] != 5 {
				t.Fatalf("SetLiveUIMinRefreshSec calls = %v, want [5]", host.liveMinRefreshCalls)
			}

			if err := tt.Click("Live monitoring default history points selector"); err != nil {
				t.Fatalf("open max points selector: %v", err)
			}
			tt.Frame()
			if err := tt.Click("500"); err != nil {
				t.Fatalf("select 500: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if len(host.liveMaxPointsCalls) != 1 || host.liveMaxPointsCalls[0] != 500 {
				t.Fatalf("SetLiveUIMaxPoints calls = %v, want [500]", host.liveMaxPointsCalls)
			}

			if err := tt.Click("Live monitoring idle slowdown selector"); err != nil {
				t.Fatalf("open idle slowdown selector: %v", err)
			}
			tt.Frame()
			if err := tt.Click(tr.T(i18n.KeySettingsBotsLiveIdleOff)); err != nil {
				t.Fatalf("select Off: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if len(host.liveIdleSlowdownCalls) != 1 || host.liveIdleSlowdownCalls[0] != 0 {
				t.Fatalf("SetLiveUIIdleSlowdownSec calls = %v, want [0]", host.liveIdleSlowdownCalls)
			}

			if err := tt.Click("Live monitoring idle slowdown selector"); err != nil {
				t.Fatalf("re-open idle slowdown selector: %v", err)
			}
			tt.Frame()
			if err := tt.Click("60s"); err != nil {
				t.Fatalf("select 60s: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if len(host.liveIdleSlowdownCalls) != 2 || host.liveIdleSlowdownCalls[1] != 60 {
				t.Fatalf("SetLiveUIIdleSlowdownSec calls = %v, want [0 60]", host.liveIdleSlowdownCalls)
			}

			if err := tt.Click("Auto-pause inactive surfaces"); err != nil {
				t.Fatalf("click auto-pause toggle: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if len(host.liveAutoPauseCalls) != 1 || host.liveAutoPauseCalls[0] != false {
				t.Fatalf("SetLiveUIAutoPauseInactive calls = %v, want [false]", host.liveAutoPauseCalls)
			}

			if err := tt.Click("Allow local loopback HTTP probes"); err != nil {
				t.Fatalf("click loopback HTTP toggle: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if len(host.liveLoopbackCalls) != 1 || host.liveLoopbackCalls[0] != false {
				t.Fatalf("SetLiveUILoopbackHTTPEnabled calls = %v, want [false]", host.liveLoopbackCalls)
			}
		})
	}
}

func TestGraphicsChangedShowsHotSwapNowButton(t *testing.T) {
	for _, loc := range []i18n.Locale{i18n.LocaleEN, i18n.LocaleZhCN} {
		t.Run(string(loc), func(t *testing.T) {
			tr := i18n.NewTranslator(loc)
			st := config.DefaultSettings()
			km, _ := config.NewKeymap(nil)
			state := NewState(st)
			state.Open.Set(true)
			state.Active.Set(true)
			state.Section.Set(SectionFeatures)
			state.GraphicsChanged.Set(true)

			host := &fakeSettingsHost{tr: tr, st: st, km: km, state: state, opacity: 100}
			tokens := kit.TokensFromTheme(theme.Campbell(), st.UIFont, st.TerminalFont)
			tokens.Locale = loc

			tt := ui.NewTester(func() {
				Render(ViewProps{
					Tokens: tokens,
					State:  state,
					Host:   host,
				})
			}, 1280, 2600)
			defer tt.Close()
			tt.Frame()

			btnLabel := tr.T(i18n.KeySettingsHotSwapNow)
			if !tt.HasText(btnLabel) {
				t.Fatalf("expected %q button visible when GraphicsChanged=true", btnLabel)
			}
			if err := tt.Click(btnLabel); err != nil {
				t.Fatalf("click %q: %v", btnLabel, err)
			}
			tt.Frame()
			if host.selfHotSwapCalls != 1 {
				t.Fatalf("TriggerSelfHotSwap calls = %d, want 1", host.selfHotSwapCalls)
			}
		})
	}
}

func TestSettingsHotUpdateAutoSwapToggleAndLocales(t *testing.T) {
	for _, tc := range []struct {
		loc   i18n.Locale
		query string
	}{
		{loc: i18n.LocaleEN, query: "hot update"},
		{loc: i18n.LocaleZhCN, query: "热切换"},
	} {
		t.Run(string(tc.loc), func(t *testing.T) {
			tr := i18n.NewTranslator(tc.loc)
			st := config.DefaultSettings()
			st.Locale = tc.loc
			km, _ := config.NewKeymap(nil)
			state := NewState(st)
			state.Open.Set(true)
			state.Active.Set(true)
			state.Section.Set(SectionFeatures)

			host := &fakeSettingsHost{tr: tr, st: st, km: km, state: state, opacity: 100}
			rev := ui.NewSignal(0)
			tokens := kit.TokensFromTheme(theme.Campbell(), st.UIFont, st.TerminalFont)
			tokens.Locale = tc.loc

			tt := ui.NewTester(func() {
				ui.Dynamic(func() {
					_ = rev.Get()
					Render(ViewProps{
						Tokens: tokens,
						State:  state,
						Host:   host,
					})
				})
			}, 1280, 2600)
			defer tt.Close()
			tt.Frame()

			state.Search.Set(tc.query)
			tt.Frame()
			if !tt.HasText(tr.T(i18n.KeySettingsNavFeatures)) {
				t.Fatalf("search %q did not match Features nav item", tc.query)
			}
			state.Search.Set("")
			tt.Frame()

			if !tt.HasText(tr.T(i18n.KeySettingsHotUpdateAutoSwap)) {
				t.Fatalf("missing auto-swap title %q", tr.T(i18n.KeySettingsHotUpdateAutoSwap))
			}
			if !tt.HasText(tr.T(i18n.KeySettingsHotUpdateAutoSwapDesc)) {
				t.Fatalf("missing auto-swap desc %q", tr.T(i18n.KeySettingsHotUpdateAutoSwapDesc))
			}

			if err := tt.Click("Auto-swap GUI updates in background"); err != nil {
				t.Fatalf("click auto-swap toggle: %v", err)
			}
			rev.Set(rev.Peek() + 1)
			tt.Frame()
			if host.hotUpdateAutoSwapToggles != 1 || !host.st.HotUpdateAutoSwap {
				t.Fatalf("toggle state = (calls=%d, enabled=%v), want (1, true)",
					host.hotUpdateAutoSwapToggles, host.st.HotUpdateAutoSwap)
			}
		})
	}
}

func TestSettingsScrolledToggleDoesNotJumpOnRebuild(t *testing.T) {
	tr := i18n.NewTranslator(i18n.LocaleZhCN)
	st := config.DefaultSettings()
	st.Locale = i18n.LocaleZhCN
	st.BotsEnabled = true
	km, _ := config.NewKeymap(nil)
	state := NewState(st)
	state.Open.Set(true)
	state.Active.Set(true)
	state.Section.Set(SectionADE)

	host := &fakeSettingsHost{tr: tr, st: st, km: km, state: state, opacity: 100}
	rev := ui.NewSignal(0)
	tokens := kit.TokensFromTheme(theme.Campbell(), st.UIFont, st.TerminalFont)
	tokens.Locale = i18n.LocaleZhCN

	tt := ui.NewTester(func() {
		ui.Dynamic(func() {
			_ = rev.Get()
			Render(ViewProps{
				Tokens: tokens,
				State:  state,
				Host:   host,
			})
		})
	}, 1280, 960)
	defer tt.Close()
	tt.Frame()

	state.Scroll.ScrollTo(0, state.Scroll.MaxY())
	tt.Frame()
	if state.Scroll.Y() < 200 {
		t.Fatalf("expected ADE settings to scroll >=200, got %v", state.Scroll.Y())
	}

	botsRect, ok := tt.Find("Enable Bots plugin")
	if !ok {
		t.Fatal("missing Enable Bots plugin toggle")
	}
	beforeImg := tt.Image()
	botsCx, botsCy := int(botsRect.X+botsRect.W*0.75), int(botsRect.Y+botsRect.H/2)
	beforeThumb := beforeImg.RGBAAt(botsCx, botsCy)

	if err := tt.Click("Enable Agent Self-Control plugin"); err != nil {
		t.Fatalf("click self-control toggle: %v", err)
	}
	rev.Set(rev.Peek() + 1)
	tt.Frame()

	for _, label := range []string{"frame0", "mid-animation"} {
		afterImg := tt.Image()
		afterThumb := afterImg.RGBAAt(botsCx, botsCy)
		if afterThumb != beforeThumb {
			t.Fatalf("%s: untouched Bots toggle pixel at (%d,%d) jumped on scrolled rebuild: before=%v after=%v",
				label, botsCx, botsCy, beforeThumb, afterThumb)
		}
		tt.Advance(40 * time.Millisecond)
	}
	tt.Advance(200 * time.Millisecond)

	state.Scroll.ScrollTo(0, 10000)
	tt.Frame()
	if err := tt.Click("Enable Factory plugin"); err != nil {
		t.Fatalf("enable factory plugin: %v", err)
	}
	rev.Set(rev.Peek() + 1)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)

	state.Scroll.ScrollTo(0, 10000)
	tt.Frame()
	beforeScrollY := state.Scroll.Y()
	beforeFactory, ok := tt.Find("Enable Factory plugin")
	if !ok {
		t.Fatal("missing Enable Factory plugin toggle before collapse")
	}

	if err := tt.Click("Enable Factory plugin"); err != nil {
		t.Fatalf("disable factory plugin: %v", err)
	}
	rev.Set(rev.Peek() + 1)
	tt.Frame()

	afterScrollY := state.Scroll.Y()
	if beforeScrollY-afterScrollY < 200 {
		t.Fatalf("expected collapsing Factory card at bottom to clamp scrollY by >=200px: before=%v after=%v",
			beforeScrollY, afterScrollY)
	}
	afterFactory, ok := tt.Find("Enable Factory plugin")
	if !ok {
		t.Fatal("missing Enable Factory plugin toggle after collapse")
	}
	if afterFactory.Y-beforeFactory.Y < 200 {
		t.Fatalf("expected Enable Factory plugin row to flush down by >=200px: before=%+v after=%+v",
			beforeFactory, afterFactory)
	}
	selfCtrl, ok := tt.Find("Enable Agent Self-Control plugin")
	if !ok {
		t.Fatal("missing Enable Agent Self-Control plugin toggle after collapse")
	}
	accent := kit.AccentFill(tokens.Palette)
	for _, step := range []string{"collapse-frame0", "collapse-mid"} {
		img := tt.Image()
		oldPx := img.RGBAAt(int(beforeFactory.X+beforeFactory.W*0.25), int(beforeFactory.Y+beforeFactory.H/2))
		if oldPx.R == accent.R && oldPx.G == accent.G && oldPx.B == accent.B {
			t.Fatalf("%s: Factory toggle remained floating at stale pre-collapse Y=%v: pixel=%v",
				step, beforeFactory.Y, oldPx)
		}
		scPx := img.RGBAAt(int(selfCtrl.X+selfCtrl.W*0.25), int(selfCtrl.Y+selfCtrl.H/2))
		if scPx.R != accent.R || scPx.G != accent.G || scPx.B != accent.B {
			t.Fatalf("%s: Self-Control toggle detached from its flushed row at %+v: pixel=%v want accent=%v",
				step, selfCtrl, scPx, accent)
		}
		tt.Advance(40 * time.Millisecond)
	}
	tt.Advance(200 * time.Millisecond)
	if tt.FrameRequested() {
		t.Fatal("expected toggle animations to settle after collapse")
	}

	state.Search.Set("plugins")
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	navBefore, ok := tt.Find("ADE & Plugins")
	if !ok {
		t.Fatal("missing ADE & Plugins nav item while filtered")
	}
	state.Search.Set("")
	tt.Frame()
	navAfter, ok := tt.Find("ADE & Plugins")
	if !ok {
		t.Fatal("missing ADE & Plugins nav item after clearing search")
	}
	if navAfter.Y-navBefore.Y < 40 {
		t.Fatalf("expected Plugins nav row to shift down after clearing search: before=%+v after=%+v",
			navBefore, navAfter)
	}
	if tt.Animating() {
		t.Fatal("clearing settings search must not detach or glide the active nav indicator")
	}
	navImg := tt.Image()
	newBarPx := navImg.RGBAAt(int(navAfter.X+1), int(navAfter.Y+navAfter.H/2))
	oldBarPx := navImg.RGBAAt(int(navBefore.X+1), int(navBefore.Y+navBefore.H/2))
	if newBarPx.R != accent.R || newBarPx.G != accent.G || newBarPx.B != accent.B {
		t.Fatalf("expected active nav accent bar immediately at shifted Plugins row %+v: pixel=%v want accent=%v",
			navAfter, newBarPx, accent)
	}
	if oldBarPx.R == accent.R && oldBarPx.G == accent.G && oldBarPx.B == accent.B {
		t.Fatalf("stale active nav accent bar remained at pre-reset Y=%v: pixel=%v", navBefore.Y, oldBarPx)
	}
}

func TestSettingsRemoteChannelsSchemaRenderingAndCallbacks(t *testing.T) {
	for _, loc := range []config.Locale{config.LocaleEN, config.LocaleZhCN} {
		t.Run(string(loc), func(t *testing.T) {
			cfg := config.DefaultSettings()
			cfg.Locale = loc
			km, err := config.NewKeymap(nil)
			if err != nil {
				t.Fatalf("NewKeymap: %v", err)
			}
			tr := i18n.NewTranslator(loc)
			st := NewState(cfg)
			st.Open.Set(true)
			st.Active.Set(true)
			st.Section.Set(SectionADE)

			host := &fakeSettingsHost{tr: tr, st: cfg, km: km, state: st}
			tok := kit.TokensFromTheme(theme.Campbell(), cfg.UIFont, cfg.TerminalFont)
			tok.Locale = loc

			tt := ui.NewTester(func() {
				Render(ViewProps{Tokens: tok, State: st, Host: host})
			}, 1280, 2800)
			defer tt.Close()
			tt.Frame()

			if !tt.HasText(tr.T(i18n.KeySettingsChannelsHeading)) {
				t.Fatalf("missing channels heading %q", tr.T(i18n.KeySettingsChannelsHeading))
			}
			if !tt.HasText(tr.T(i18n.KeySettingsChannelsEmptyTitle)) {
				t.Fatalf("missing channels empty state %q", tr.T(i18n.KeySettingsChannelsEmptyTitle))
			}
			if err := tt.Click("Refresh channel plugins"); err != nil {
				t.Fatalf("click refresh channels: %v", err)
			}
			tt.Frame()
			if host.channelRefreshCalls != 1 {
				t.Fatalf("channelRefreshCalls = %d, want 1", host.channelRefreshCalls)
			}

			st.SyncChannelBotOptions([]ChannelBotOption{
				{ID: "bot-exp", Slug: "exp", Name: "Exp Monitor", Agent: "codex"},
				{ID: "bot-ops", Slug: "ops", Name: "Ops Helper", Agent: "claude", Paused: true},
			})
			st.SyncChannels([]ChannelPluginSummary{
				{
					ID:          "generic-chat",
					DisplayName: "Generic Relay",
					Enabled:     true,
					State:       "connected",
					LatencyMs:   18,
					ConfigSchema: []ChannelConfigField{
						{Key: "region", Type: "enum", Enum: []string{"global", "cn"}, Default: "global", LabelKey: "Region"},
						{Key: "client_id", Type: "string", Required: true, LabelKey: "Client ID"},
						{Key: "client_secret", Type: "secret", Required: true, LabelKey: "Client Secret"},
						{Key: "poll_sec", Type: "number", Default: 5, LabelKey: "Poll Seconds"},
						{Key: "tls_strict", Type: "bool", Default: true, LabelKey: "Strict TLS"},
					},
					Settings: map[string]any{
						"region":     "global",
						"client_id":  "app-001",
						"poll_sec":   10,
						"tls_strict": true,
					},
					ConfiguredSecrets: []string{"client_secret"},
					AllowedSenders:    []string{"sender-alice"},
					DefaultBotID:      "bot-exp",
					ActiveWatches:     2,
				},
			}, true)
			tt.Frame()

			if !tt.HasText("Generic Relay") {
				t.Fatal("expected discovered channel plugin display name")
			}
			if !tt.HasText(tr.T(i18n.KeySettingsChannelsSecretConfiguredBadge)) {
				t.Fatal("expected configured secret badge")
			}
			if !tt.HasText("sender-alice") {
				t.Fatal("expected allowed sender chip")
			}

			draft := st.ChannelDraft(st.Channels.Peek()[0])
			if draft.SecretFields["client_secret"].Peek() != "" {
				t.Fatal("configured secret input must start empty without leaking plaintext")
			}

			if err := tt.Click("Channel generic-chat region cn"); err != nil {
				t.Fatalf("select enum option cn: %v", err)
			}
			if err := tt.Click("Channel generic-chat tls_strict"); err != nil {
				t.Fatalf("toggle bool field tls_strict: %v", err)
			}
			if draft.BotSessionMode.Peek() != config.ChannelBotSessionPerThread {
				t.Fatalf("default BotSessionMode = %q, want %q", draft.BotSessionMode.Peek(), config.ChannelBotSessionPerThread)
			}
			if draft.ReplyTimeoutMinutes.Peek() != config.DefaultChannelReplyTimeoutMinutes {
				t.Fatalf("default ReplyTimeoutMinutes = %d, want %d", draft.ReplyTimeoutMinutes.Peek(), config.DefaultChannelReplyTimeoutMinutes)
			}
			if !tt.HasText(tr.T(i18n.KeySettingsChannelsReplyTimeout)) {
				t.Fatalf("expected reply heartbeat timeout label %q", tr.T(i18n.KeySettingsChannelsReplyTimeout))
			}
			if err := tt.Focus("Reply heartbeat timeout generic-chat"); err != nil {
				t.Fatalf("focus reply timeout slider: %v", err)
			}
			tt.Key(0, ui.KeyRight)
			tt.Frame()
			if draft.ReplyTimeoutMinutes.Peek() != 35 {
				t.Fatalf("ReplyTimeoutMinutes after KeyRight = %d, want 35", draft.ReplyTimeoutMinutes.Peek())
			}
			if !tt.HasText(tr.Tf(i18n.KeySettingsChannelsReplyTimeoutFmt, 35)) {
				t.Fatalf("expected live readout %q", tr.Tf(i18n.KeySettingsChannelsReplyTimeoutFmt, 35))
			}
			if err := tt.Click("Bot session mode generic-chat home"); err != nil {
				t.Fatalf("select bot session mode home: %v", err)
			}
			draft.NewSenderInput.Set("sender-bob")
			if err := tt.Click("Add allowed sender generic-chat"); err != nil {
				t.Fatalf("add allowed sender: %v", err)
			}
			tt.Frame()
			if !tt.HasText("sender-bob") {
				t.Fatal("expected newly added sender-bob chip")
			}

			if err := tt.Click("Generate pairing code generic-chat"); err != nil {
				t.Fatalf("click generate pairing code: %v", err)
			}
			tt.Frame()
			if len(host.channelPairingCalls) != 1 || host.channelPairingCalls[0] != "generic-chat" {
				t.Fatalf("pairing calls = %v, want [generic-chat]", host.channelPairingCalls)
			}
			if !tt.HasText("/bind 654321") {
				t.Fatal("expected generated /bind 654321 command in UI")
			}
			if err := tt.Click("Copy bind command generic-chat"); err != nil {
				t.Fatalf("click copy bind command: %v", err)
			}
			tt.Frame()
			if len(host.channelCopiedTexts) != 1 || host.channelCopiedTexts[0] != "/bind 654321" {
				t.Fatalf("copied texts = %v, want [/bind 654321]", host.channelCopiedTexts)
			}

			if err := tt.Click("Save channel generic-chat"); err != nil {
				t.Fatalf("click save channel: %v", err)
			}
			tt.Frame()
			if len(host.channelSaveCalls) != 1 {
				t.Fatalf("channelSaveCalls = %d, want 1", len(host.channelSaveCalls))
			}
			gotSave := host.channelSaveCalls[0]
			if gotSave.ChannelID != "generic-chat" || !gotSave.Enabled {
				t.Fatalf("unexpected save header: %+v", gotSave)
			}
			if gotSave.Settings["region"] != "cn" || gotSave.Settings["tls_strict"] != false {
				t.Fatalf("unexpected save settings: %+v", gotSave.Settings)
			}
			if gotSave.Settings["poll_sec"] != int64(10) {
				t.Fatalf("poll_sec = %#v, want int64(10)", gotSave.Settings["poll_sec"])
			}
			if len(gotSave.Secrets) != 0 {
				t.Fatalf("blank secret input must not overwrite configured secret, got %+v", gotSave.Secrets)
			}
			if len(gotSave.AllowedSenders) != 2 || gotSave.AllowedSenders[1] != "sender-bob" {
				t.Fatalf("AllowedSenders = %v, want [sender-alice sender-bob]", gotSave.AllowedSenders)
			}
			if gotSave.DefaultBotID != "bot-exp" || gotSave.BotSessionMode != config.ChannelBotSessionHome ||
				gotSave.ReplyTimeoutMinutes != 35 {
				t.Fatalf("bot binding save = (%q, %q, %d), want (bot-exp, home, 35)",
					gotSave.DefaultBotID, gotSave.BotSessionMode, gotSave.ReplyTimeoutMinutes)
			}
			if !tt.HasText(tr.T(i18n.KeySettingsChannelsSaved)) {
				t.Fatal("expected inline saved feedback")
			}

			draft.SecretFields["client_secret"].Set("new-secret-val")
			if err := tt.Click("Test channel generic-chat"); err != nil {
				t.Fatalf("click test channel: %v", err)
			}
			tt.Frame()
			if len(host.channelTestCalls) != 1 || host.channelTestCalls[0].Secrets["client_secret"] != "new-secret-val" {
				t.Fatalf("channelTestCalls = %+v, want secret override passed", host.channelTestCalls)
			}
			if !tt.HasText(tr.Tf(i18n.KeySettingsChannelsTestOk, 42)) {
				t.Fatal("expected inline test connection success feedback")
			}

			draft.TextFields["client_id"].Set("unsaved-app-002")
			st.UpdateChannelStatus("generic-chat", "error", "gateway timeout", 0)
			tt.Frame()
			if !tt.HasText("gateway timeout") {
				t.Fatal("expected live status error message")
			}
			if draft.TextFields["client_id"].Peek() != "unsaved-app-002" {
				t.Fatal("live status event must not overwrite unsaved form draft")
			}
		})
	}
}

func TestGenericBotPluginsSettingsCards(t *testing.T) {
	cfg := config.DefaultSettings()
	cfg.Locale = config.LocaleEN
	cfg.BotsEnabled = true
	km, err := config.NewKeymap(nil)
	if err != nil {
		t.Fatalf("NewKeymap: %v", err)
	}
	tr := i18n.NewTranslator(cfg.Locale)
	st := NewState(cfg)
	st.Open.Set(true)
	st.Active.Set(true)
	st.Section.Set(SectionADE)

	host := &fakeSettingsHost{tr: tr, st: cfg, km: km, state: st}
	tok := kit.TokensFromTheme(theme.Campbell(), cfg.UIFont, cfg.TerminalFont)
	tok.Locale = cfg.Locale
	tt := ui.NewTester(func() {
		Render(ViewProps{Tokens: tok, State: st, Host: host})
	}, 1280, 1800)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText(tr.T(i18n.KeySettingsBotPluginsEmpty)) {
		t.Fatal("expected empty Bot plugins notice when none discovered")
	}

	st.SyncBotPlugins([]BotPluginSummary{
		{
			ID:          "demo-bridge",
			DisplayName: "Demo Bridge",
			Description: "External bridge plugin",
			Enabled:     true,
			State:       "waiting",
			Message:     "Waiting for external host",
			Items: []BotPluginStatusItem{
				{ID: "local", Label: "Local host", State: "online", Detail: "/tmp/plugin"},
			},
			ConfigSchema: []BotPluginConfigField{
				{Key: "mode", Type: "enum", Enum: []string{"a", "b"}, Default: "a", Label: "Delivery mode"},
			},
		},
	}, "")
	tt.Frame()

	if !tt.HasText("Demo Bridge") || !tt.HasText("Local host") || !tt.HasText("Waiting for external host") {
		t.Fatal("expected generic Bot plugin card, target item, and message rendered")
	}
	if err := tt.Click("Refresh Bot plugins"); err != nil {
		t.Fatalf("click refresh: %v", err)
	}
	if err := tt.Click("Sync Bot plugin demo-bridge"); err != nil {
		t.Fatalf("click sync: %v", err)
	}
	tt.Frame()
	if host.botPluginRefreshCalls != 1 || len(host.botPluginApplyRequests) != 1 || !host.botPluginApplyRequests[0].Reinstall {
		t.Fatalf("unexpected callbacks: refresh=%d apply=%+v", host.botPluginRefreshCalls, host.botPluginApplyRequests)
	}
}

func TestFactoryPluginSettingsCardBilingualControlsAndSliders(t *testing.T) {
	for _, loc := range []config.Locale{config.LocaleEN, config.LocaleZhCN} {
		t.Run(string(loc), func(t *testing.T) {
			cfg := config.DefaultSettings()
			cfg.Locale = loc
			km, err := config.NewKeymap(nil)
			if err != nil {
				t.Fatalf("NewKeymap: %v", err)
			}
			tr := i18n.NewTranslator(loc)
			st := NewState(cfg)
			st.Open.Set(true)
			st.Active.Set(true)
			st.Section.Set(SectionADE)
			st.SyncFactoryStatus(FactoryPluginStatus{
				Installed:             true,
				Enabled:               false,
				Running:               false,
				State:                 "disconnected",
				PluginVersion:         "v1.0.0",
				EffectiveSafetyPreset: config.FactorySafetyBalanced,
			})

			host := &fakeSettingsHost{tr: tr, st: cfg, km: km, state: st}
			tok := kit.TokensFromTheme(theme.Campbell(), cfg.UIFont, cfg.TerminalFont)
			tok.Locale = loc

			tt := ui.NewTester(func() {
				ui.Dynamic(func() {
					_ = st.FactoryStatus.Get()
					Render(ViewProps{Tokens: tok, State: st, Host: host})
				})
			}, 1280, 1200)
			defer tt.Close()
			tt.Frame()
			st.Scroll.ScrollTo(0, 10000)
			tt.Frame()

			if !tt.HasText(tr.T(i18n.KeySettingsFactoryHeading)) ||
				!tt.HasText(tr.T(i18n.KeySettingsFactoryEnable)) {
				t.Fatalf("missing localized Factory settings card copy for %s", loc)
			}

			if err := tt.Click("Refresh Factory plugin"); err != nil {
				t.Fatalf("click refresh factory plugin: %v", err)
			}
			if host.factoryRefreshCalls != 1 {
				t.Fatalf("factoryRefreshCalls = %d, want 1", host.factoryRefreshCalls)
			}

			if err := tt.Click("Enable Factory plugin"); err != nil {
				t.Fatalf("toggle enable factory plugin: %v", err)
			}
			st.SyncFactoryStatus(FactoryPluginStatus{
				Installed:             true,
				Enabled:               true,
				Running:               true,
				State:                 "connected",
				PluginVersion:         "v1.0.0",
				EffectiveSafetyPreset: config.FactorySafetyBalanced,
			})
			tt.Frame()
			st.Scroll.ScrollTo(0, 10000)
			tt.Frame()

			if !tt.HasText(tr.T(i18n.KeySettingsFactorySafetyBalanced)) ||
				!tt.HasText(tr.T(i18n.KeySettingsFactoryAllowFeishuL3)) {
				t.Fatalf("missing expanded Factory settings controls for %s", loc)
			}
			if err := tt.Click("Factory safety strict"); err != nil {
				t.Fatalf("select strict safety preset: %v", err)
			}
			if err := tt.Click("Allow Factory worker approvals"); err != nil {
				t.Fatalf("toggle worker approvals: %v", err)
			}
			if err := tt.Click("Allow Feishu L3 factory approvals"); err != nil {
				t.Fatalf("toggle feishu l3 approvals: %v", err)
			}
			if _, ok := tt.Find("Factory SQLite strict durability"); ok {
				t.Fatalf("expected advanced Factory storage controls collapsed by default for %s", loc)
			}
			if err := tt.Click("Toggle Factory advanced settings"); err != nil {
				t.Fatalf("expand advanced factory settings: %v", err)
			}
			tt.Frame()
			st.Scroll.ScrollTo(0, 10000)
			tt.Frame()

			if err := tt.Click("Factory SQLite strict durability"); err != nil {
				t.Fatalf("toggle strict durability: %v", err)
			}
			if err := tt.Click("Factory Litestream mode"); err != nil {
				t.Fatalf("toggle litestream mode: %v", err)
			}
			tt.Frame()

			if err := tt.Focus("Factory max concurrent slider"); err != nil {
				t.Fatalf("focus concurrency slider: %v", err)
			}
			tt.Key(0, ui.KeyRight)
			tt.Frame()

			if err := tt.Focus("Factory monthly tokens slider"); err != nil {
				t.Fatalf("focus monthly tokens slider: %v", err)
			}
			tt.Key(0, ui.KeyRight)
			tt.Key(0, ui.KeyRight)
			tt.Frame()

			turnsRect, ok := tt.Find("Factory monthly turns slider")
			if !ok {
				t.Fatal("missing Factory monthly turns slider")
			}
			tt.Drag(
				ui.Point{X: turnsRect.X + 12, Y: turnsRect.Y + turnsRect.H/2},
				ui.Point{X: turnsRect.X + turnsRect.W - 12, Y: turnsRect.Y + turnsRect.H/2},
			)
			tt.Frame()

			st.FactoryPricingPath.Set("D:/config/factory-pricing.json")
			if err := tt.Click("Apply Factory pricing path"); err != nil {
				t.Fatalf("click apply factory pricing path: %v", err)
			}
			tt.Frame()

			got := host.st.EffectiveFactoryPlugin()
			if !got.Enabled || got.EffectiveSafetyPreset() != config.FactorySafetyStrict {
				t.Fatalf("expected enabled=true preset=strict, got %+v", got)
			}
			if !got.AllowWorkerApprovals || !got.AllowFeishuL3Approval || !got.StrictDurability || !got.LitestreamMode {
				t.Fatalf("expected all four Factory governance/durability toggles true, got %+v", got)
			}
			if got.EffectiveMaxConcurrent() != config.DefaultFactoryMaxConcurrent+1 {
				t.Fatalf("DefaultMaxConcurrent = %d, want %d", got.EffectiveMaxConcurrent(), config.DefaultFactoryMaxConcurrent+1)
			}
			if got.EffectiveMonthlyWeightedTokens() != factoryMonthlyTokenStops[2] {
				t.Fatalf("DefaultMonthlyWeightedTokens = %d, want %d", got.EffectiveMonthlyWeightedTokens(), factoryMonthlyTokenStops[2])
			}
			if got.EffectiveMonthlyTurns() != factoryMonthlyTurnStops[len(factoryMonthlyTurnStops)-1] {
				t.Fatalf("DefaultMonthlyTurns = %d, want %d", got.EffectiveMonthlyTurns(), factoryMonthlyTurnStops[len(factoryMonthlyTurnStops)-1])
			}
			if got.PricingTablePath != "D:/config/factory-pricing.json" {
				t.Fatalf("PricingTablePath = %q, want D:/config/factory-pricing.json", got.PricingTablePath)
			}
			if !tt.HasText(tr.T(i18n.KeySettingsFactorySaved)) {
				t.Fatalf("expected saved feedback text %q", tr.T(i18n.KeySettingsFactorySaved))
			}
		})
	}
}
