package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/diag"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	"github.com/egoist/mygo/ui/editor"
)

var _ settingsui.Host = shellSettingsHost{}

type shellSettingsHost struct {
	*Shell
}

func (sh *Shell) renderSettingsView(tokens kit.Tokens) {
	settingsui.Render(settingsui.ViewProps{
		Tokens: tokens,
		State:  sh.settingsState,
		Host:   shellSettingsHost{Shell: sh},
	})
}

func (sh *Shell) OpenSettings() {
	sh.settingsState.Open.Set(true)
	sh.settingsState.Active.Set(true)
	sh.newMenuOpen.Set(false)
	sh.syncActiveContextFromCurrentTab(false)
	sh.refreshChannelsPassiveAsync()
	sh.refreshBotPluginsPassiveAsync()
	sh.refreshFactoryPluginPassiveAsync()
	sh.bumpTabs()
}

func (sh *Shell) CloseSettings() {
	sh.settingsState.Open.Set(false)
	sh.settingsState.Active.Set(false)
	hasTermTabs := sh.workspace != nil && len(sh.workspace.Tabs()) > 0
	if !hasTermTabs && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" {
		if sh.chatTabs != nil && len(sh.chatTabs.Peek()) > 0 {
			sh.ActivateChatTab(sh.chatTabs.Peek()[0].ID)
			return
		}
		if sh.blankTabs != nil && len(sh.blankTabs.Peek()) > 0 {
			sh.ActivateBlankTab(sh.blankTabs.Peek()[0].ID)
			return
		}
		if sh.ensureBlankTabIfEmpty() {
			return
		}
	}
	sh.syncActiveContextFromCurrentTab(false)
	sh.bumpTabs()
	if hasTermTabs && sh.ActiveChatTabID() == "" && sh.ActiveBlankTabID() == "" {
		sh.postUI(sh.focusActiveTerminal)
	}
}

func (sh *Shell) SettingsOpen() bool {
	return sh.settingsState.IsOpen()
}

func (sh *Shell) SettingsActive() bool {
	return sh.settingsState.IsActive()
}

func mapEditorLineNumbers(mode config.EditorLineNumbers) editor.LineNumbers {
	switch mode {
	case config.LineNumbersRelative:
		return editor.LineNumbersRelative
	case config.LineNumbersOff:
		return editor.LineNumbersOff
	default:
		return editor.LineNumbersOn
	}
}

func mapReviewDiffLayout(layout config.DiffLayout) editor.DiffLayout {
	if layout == config.DiffLayoutSplit {
		return editor.DiffSplit
	}
	return editor.DiffUnified
}

func validOrDefault[T interface{ Valid() bool }](v, def T) T {
	if !v.Valid() {
		return def
	}
	return v
}

func (sh *Shell) mutateSettingsQuiet(fn func(*config.Settings)) config.Settings {
	sh.mu.Lock()
	fn(&sh.settings)
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.store != nil {
		_ = sh.saveSettings(context.Background(), settingsCopy)
	}
	return settingsCopy
}

func (sh *Shell) mutateSettings(fn func(*config.Settings)) config.Settings {
	settingsCopy := sh.mutateSettingsQuiet(fn)
	sh.bumpChrome()
	return settingsCopy
}

func (sh *Shell) mutateWorkspaceSettings(fn func(*config.Settings)) {
	st := sh.mutateSettings(fn)
	if sh.workspace == nil {
		return
	}
	sh.workspace.SetTerminalPrefs(workspace.TerminalPrefsFromSettings(st))
	sh.workspace.SetNewTabAfterCurrent(st.EffectiveNewTabPlacement() == config.NewTabAfterCurrent)
	sh.workspace.SetUndoCloseConfig(st.UndoCloseTabEnabled(), st.EffectiveUndoCloseMax())
}

func (sh *Shell) mutateChatSettings(fn func(*config.Settings)) {
	sh.syncChatSessionsFromSettings(sh.mutateSettings(fn))
}

func (sh *Shell) mutateSanitizerSettings(fn func(*config.Settings)) {
	sh.mutateSettings(fn)
	sh.syncSanitizerSettings()
}

func (sh *Shell) mutateFontTokens(fn func(st *config.Settings, cur kit.Tokens)) {
	sh.mu.Lock()
	fn(&sh.settings, sh.tokens)
	sh.tokens = kit.TokensFromTheme(sh.resolvedTheme, sh.settings.UIFont, sh.settings.TerminalFont)
	sh.tokens.Locale = i18n.NormalizeLocale(string(sh.settings.Locale))
	kit.ApplyUIFontTheme(sh.uiTheme, sh.tokens.UIFont)
	tokensCopy := sh.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if usesBundledHackFont(settingsCopy) {
		_ = RegisterBundledFonts()
	}
	if sh.workspace != nil {
		sh.workspace.SetTerminalFont(kit.ToTerminalFont(tokensCopy.TerminalFont))
		sh.workspace.SetUIFont(tokensCopy.UIFont)
	}
	sh.applyWorkbenchTokensAndPersist(tokensCopy, settingsCopy)
	sh.bumpChrome()
}

func (sh *Shell) replaceKeybindings(transform func([]config.Keybinding) []config.Keybinding) error {
	sh.mu.Lock()
	next := transform(sh.settings.Keybindings)
	km, err := config.NewKeymap(next)
	if err != nil {
		sh.mu.Unlock()
		return err
	}
	sh.settings.Keybindings = next
	sh.keymap = km
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.store != nil {
		_ = sh.saveSettings(context.Background(), settingsCopy)
	}
	sh.bumpChrome()
	return nil
}

func (sh *Shell) syncSanitizerSettings() {
	if sh.crashReporter == nil {
		return
	}
	fr, ok := sh.crashReporter.(*diag.FileReporter)
	if !ok {
		return
	}
	ss, ok := fr.Sanitizer().(*diag.SecretSanitizer)
	if !ok || ss == nil {
		return
	}
	sh.mu.RLock()
	enabled := sh.settings.SecretRedactionOn()
	patterns := make([]string, 0, len(sh.settings.CustomSecretPatterns))
	for _, p := range sh.settings.CustomSecretPatterns {
		if trimmed := strings.TrimSpace(p.Pattern); trimmed != "" {
			patterns = append(patterns, trimmed)
		}
	}
	sh.mu.RUnlock()
	ss.SetEnabled(enabled)
	_ = ss.SetCustomPatterns(patterns)
}

func (h shellSettingsHost) Snapshot() settingsui.Snapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return settingsui.Snapshot{
		Settings:     h.settings,
		ThemeID:      h.resolvedTheme.ID(),
		ThemeName:    h.resolvedTheme.Name(),
		UIFont:       h.tokens.UIFont,
		TerminalFont: h.tokens.TerminalFont,
		Keymap:       h.keymap,
	}
}

func (h shellSettingsHost) OpenSettingsFile() {
	if h.wb == nil {
		return
	}
	dir := resolveDataDir(h.cfg.DataDir)
	if dir == "" {
		return
	}
	if h.store != nil {
		_ = h.saveSettings(context.Background(), h.Settings())
	}
	settingsPath := filepath.Join(dir, "settings.json")
	if err := h.OpenPreviewPath(context.Background(), settingsPath, dir); err == nil {
		h.CloseSettings()
	}
}

func (h shellSettingsHost) ToggleSyncThemeWithOS() {
	st := h.mutateSettings(func(s *config.Settings) {
		s.SyncThemeWithOS = !s.SyncThemeWithOS
	})
	if st.SyncThemeWithOS {
		h.syncThemeToOSNow()
	}
}

func (h shellSettingsHost) SetLightTheme(ref config.ThemeRef) {
	if st := h.mutateSettings(func(s *config.Settings) { s.LightTheme = ref }); st.SyncThemeWithOS {
		h.syncThemeToOSNow()
	}
}

func (h shellSettingsHost) SetDarkTheme(ref config.ThemeRef) {
	if st := h.mutateSettings(func(s *config.Settings) { s.DarkTheme = ref }); st.SyncThemeWithOS {
		h.syncThemeToOSNow()
	}
}

func (h shellSettingsHost) ApplyCustomThemePath(rawPath string) error {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		h.settingsState.ThemeErr.Set("")
		_ = h.SetTheme(config.ThemeRef{ID: theme.CampbellThemeID})
		return nil
	}
	if _, err := theme.ImportThemeFile(trimmed); err != nil {
		h.settingsState.ThemeErr.Set(err.Error())
		return err
	}
	h.settingsState.ThemeErr.Set("")
	return h.SetTheme(config.ThemeRef{ID: "custom", CustomPath: trimmed})
}

func (h shellSettingsHost) ToggleConfirmBeforeClosing() {
	h.mutateSettings(func(s *config.Settings) {
		s.ConfirmBeforeClosing = !s.ConfirmBeforeClosing
	})
}

func (h shellSettingsHost) ToggleOpenWindowsAtCustomSize() {
	h.mutateSettings(func(s *config.Settings) {
		s.OpenWindowsAtCustomSize = !s.OpenWindowsAtCustomSize
	})
}

func (h shellSettingsHost) AdjustCustomWindowCols(delta int) {
	h.mutateSettings(func(s *config.Settings) {
		s.CustomWindowCols = min(max(s.EffectiveCustomWindowCols()+delta, 40), 300)
	})
}

func (h shellSettingsHost) AdjustCustomWindowRows(delta int) {
	h.mutateSettings(func(s *config.Settings) {
		s.CustomWindowRows = min(max(s.EffectiveCustomWindowRows()+delta, 15), 120)
	})
}

func (h shellSettingsHost) AdjustWindowOpacity(delta int) {
	cur := settingsui.ClampWindowOpacity(h.Settings().WindowOpacity)
	h.SetWindowOpacity(cur + delta)
}

func (h shellSettingsHost) SetWindowOpacity(next int) {
	next = settingsui.ClampWindowOpacity(next)
	if h.Settings().EffectiveWindowOpacity() == next {
		return
	}
	h.mutateSettings(func(s *config.Settings) {
		s.WindowOpacity = next
	})
	h.syncWindowAppearance()
}

func (h shellSettingsHost) SetUIZoomPercent(percent int) {
	percent = min(max(percent, 50), 350)
	st := h.mutateSettings(func(s *config.Settings) {
		s.UIZoom = percent
	})
	h.uiZoomSig.Set(st.UIZoomFactor())
}

func (h shellSettingsHost) ResetUIZoom() {
	h.SetUIZoomPercent(config.DefaultUIZoom)
}

func (h shellSettingsHost) SetMotionMode(mode config.MotionMode) {
	mode = validOrDefault(mode, config.MotionModeSystem)
	if h.Settings().EffectiveMotionMode() == mode {
		return
	}
	st := h.mutateSettings(func(s *config.Settings) {
		s.MotionMode = mode
	})
	if h.motionSig != nil {
		h.motionSig.Set(motionSettingFromConfig(st.EffectiveMotionMode()))
	}
}

func (h shellSettingsHost) SetInputPosition(pos config.InputPosition) {
	pos = validOrDefault(pos, config.InputPositionBottom)
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.InputPosition = pos
	})
}

func (h shellSettingsHost) ToggleDimInactivePanes() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.DimInactivePanes = config.BoolPtr(!s.DimInactivePanesEnabled())
	})
}

func (h shellSettingsHost) ToggleFocusFollowsMouse() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.FocusFollowsMouse = !s.FocusFollowsMouse
	})
}

func (h shellSettingsHost) AvailableFontFamilies(mono bool) []string {
	return AvailableFontFamilies(mono)
}

func (h shellSettingsHost) SetUIFontFamily(family string) {
	h.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.UIFont.Family = strings.TrimSpace(family)
	})
}

func (h shellSettingsHost) AdjustUIFontSize(delta float32) {
	h.mutateFontTokens(func(st *config.Settings, cur kit.Tokens) {
		st.UIFont.Size = kit.NormalizeUIFont(config.FontSpec{
			Family:     st.UIFont.Family,
			Size:       cur.UIFont.Size + delta,
			Weight:     st.UIFont.Weight,
			LineHeight: st.UIFont.LineHeight,
		}).Size
	})
}

func (h shellSettingsHost) SetTerminalFontFamily(family string) {
	h.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.TerminalFont.Family = family
	})
}

func (h shellSettingsHost) SetTerminalFontWeight(weight int) {
	if weight < 100 {
		weight = config.DefaultFontWeight
	}
	weight = min(weight, 900)
	h.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.TerminalFont.Weight = weight
	})
}

func (h shellSettingsHost) AdjustTerminalFontSize(delta float32) {
	h.mutateFontTokens(func(st *config.Settings, cur kit.Tokens) {
		st.TerminalFont.Size = kit.NormalizeTerminalFont(config.FontSpec{
			Family:     cur.TerminalFont.Family,
			Size:       cur.TerminalFont.Size + delta,
			Weight:     cur.TerminalFont.Weight,
			LineHeight: cur.TerminalFont.LineHeight,
		}).Size
	})
}

func (h shellSettingsHost) ResetTerminalFontSize() {
	h.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.TerminalFont.Size = config.DefaultSettings().TerminalFont.Size
	})
}

func (h shellSettingsHost) AdjustTerminalLineHeight(delta float32) {
	h.mutateFontTokens(func(st *config.Settings, cur kit.Tokens) {
		lh := cur.TerminalFont.LineHeight
		if lh <= 0 {
			lh = config.DefaultTerminalLineHeight
		}
		next := float32(math.Round(float64(lh+delta)*10) / 10)
		st.TerminalFont.LineHeight = min(max(next, float32(0.9)), float32(2.5))
	})
}

func (h shellSettingsHost) ResetTerminalLineHeight() {
	h.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.TerminalFont.LineHeight = config.DefaultTerminalLineHeight
	})
}

func (h shellSettingsHost) SetMinimumContrast(ratio float32) {
	if ratio < 0 || ratio > 21 {
		ratio = 0
	}
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.MinimumContrast = ratio
	})
}

func (h shellSettingsHost) ToggleTerminalFontLigatures() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.TerminalFontLigatures = config.BoolPtr(!s.TerminalFontLigaturesEnabled())
	})
}

func (h shellSettingsHost) SetCursorType(style config.CursorStyle) {
	style = validOrDefault(style, config.CursorBlock)
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.CursorType = style
	})
}

func (h shellSettingsHost) ToggleCursorBlink() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.CursorBlink = config.BoolPtr(!s.CursorBlinkEnabled())
	})
}

func (h shellSettingsHost) ToggleShowTabIndicators() {
	h.mutateSettings(func(s *config.Settings) {
		s.ShowTabIndicators = config.BoolPtr(!s.ShowTabIndicatorsEnabled())
	})
	h.bumpTabs()
}

func (h shellSettingsHost) SetTabClosePosition(pos config.TabClosePosition) {
	pos = validOrDefault(pos, config.TabCloseRight)
	h.mutateSettings(func(s *config.Settings) {
		s.TabClosePosition = pos
	})
	h.bumpTabs()
}

func (h shellSettingsHost) SetNewTabPlacement(placement config.NewTabPlacement) {
	placement = validOrDefault(placement, config.NewTabAfterAll)
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.NewTabPlacement = placement
	})
}

func (h shellSettingsHost) SetTerminalPadding(pad int) {
	pad = min(max(pad, 0), 24)
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.TerminalPadding = config.IntPtr(pad)
	})
}

func (h shellSettingsHost) ToggleOpenFilesExternally() {
	h.mutateSettings(func(s *config.Settings) {
		s.OpenFilesExternally = !s.OpenFilesExternally
	})
}

func (h shellSettingsHost) SetEditorLineNumbers(mode config.EditorLineNumbers) {
	mode = validOrDefault(mode, config.LineNumbersAbsolute)
	h.mutateSettings(func(s *config.Settings) {
		s.EditorLineNumbers = mode
	})
	if h.wb != nil && h.wb.previewState != nil {
		h.wb.previewState.SetLineNumbers(mapEditorLineNumbers(mode))
	}
}

func (h shellSettingsHost) TogglePreviewWordWrap() {
	st := h.mutateSettings(func(s *config.Settings) {
		s.PreviewWordWrap = !s.PreviewWordWrap
	})
	if h.wb != nil && h.wb.previewState != nil {
		h.wb.previewState.SetWordWrap(st.PreviewWordWrap)
	}
}

func (h shellSettingsHost) ToggleReviewWordWrap() {
	st := h.mutateSettings(func(s *config.Settings) {
		s.ReviewWordWrap = !s.ReviewWordWrap
	})
	if h.wb != nil && h.wb.reviewState != nil {
		h.wb.reviewState.SetWrapLines(st.ReviewWordWrap)
	}
}

func (h shellSettingsHost) SetReviewDiffLayout(layout config.DiffLayout) {
	layout = validOrDefault(layout, config.DiffLayoutUnified)
	h.mutateSettings(func(s *config.Settings) {
		s.ReviewDiffLayout = layout
	})
	if h.wb != nil && h.wb.reviewState != nil {
		h.wb.reviewState.SetDiffLayout(mapReviewDiffLayout(layout))
	}
}

func (h shellSettingsHost) SetAutoCollapseDiffLines(lines int) {
	lines = min(max(lines, 0), 10000)
	h.mutateSettings(func(s *config.Settings) {
		s.AutoCollapseDiffLines = config.IntPtr(lines)
	})
	if h.wb != nil && h.wb.reviewState != nil {
		h.wb.reviewState.SetAutoCollapseLines(lines)
	}
}

func (h shellSettingsHost) ToggleRestoreSessionOnStartup() {
	h.mutateSettings(func(s *config.Settings) {
		s.RestoreSessionOnStartup = config.BoolPtr(!s.RestoreSessionEnabled())
	})
}

func (h shellSettingsHost) AdjustScrollMultiplier(delta float32) {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		next := float32(math.Round(float64(s.EffectiveScrollMultiplier()+delta)*2) / 2)
		s.ScrollMultiplier = min(max(next, float32(1.0)), float32(10.0))
	})
}

func (h shellSettingsHost) SetScrollbackMiB(mib int) {
	mib = min(max(mib, 1), 16)
	h.mutateSettings(func(s *config.Settings) {
		s.ScrollbackMiB = mib
	})
	if h.workspace != nil {
		h.workspace.SetDefaultScrollbackBytes(mib << 20)
	}
}

func (h shellSettingsHost) SetStartupShell(shellName string) {
	h.mutateSettings(func(s *config.Settings) {
		s.StartupShell = strings.TrimSpace(shellName)
	})
}

func (h shellSettingsHost) ApplyCustomShellPath(path string) {
	trimmed := strings.TrimSpace(path)
	h.mutateSettings(func(s *config.Settings) {
		s.StartupShell = "custom"
		s.CustomShellPath = trimmed
	})
}

func (h shellSettingsHost) SetWorkingDirMode(mode config.WorkingDirMode) {
	mode = validOrDefault(mode, config.WorkingDirPrevious)
	h.mutateSettings(func(s *config.Settings) {
		s.WorkingDirMode = mode
	})
}

func (h shellSettingsHost) ApplyCustomWorkingDir(dir string) {
	trimmed := strings.TrimSpace(dir)
	h.mutateSettings(func(s *config.Settings) {
		s.WorkingDirMode = config.WorkingDirCustom
		s.CustomWorkingDir = trimmed
	})
}

func (h shellSettingsHost) ToggleUndoCloseEnabled() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.UndoCloseEnabled = config.BoolPtr(!s.UndoCloseTabEnabled())
	})
}

func (h shellSettingsHost) AdjustUndoCloseMax(delta int) {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.UndoCloseMax = min(max(s.EffectiveUndoCloseMax()+delta, 1), 50)
	})
}

func (h shellSettingsHost) ToggleShellIntegration() {
	h.mutateSettings(func(s *config.Settings) {
		s.ShellIntegration = config.BoolPtr(!s.ShellIntegrationEnabled())
	})
}

func (h shellSettingsHost) ToggleOptionAsAlt() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.OptionAsAlt = !s.OptionAsAlt
	})
}

func (h shellSettingsHost) ToggleMiddleClickPaste() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.MiddleClickPaste = config.BoolPtr(!s.MiddleClickPasteEnabled())
	})
}

func (h shellSettingsHost) SetRightClickAction(action config.RightClickAction) {
	action = validOrDefault(action, config.RightClickContextMenu)
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.RightClickAction = action
	})
}

func (h shellSettingsHost) ToggleCopyOnSelect() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.CopyOnSelect = config.BoolPtr(!s.CopyOnSelectEnabled())
	})
}

func (h shellSettingsHost) SetClipboardPolicy(policy config.ClipboardPolicy) {
	policy = validOrDefault(policy, config.ClipboardWriteOnly)
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.ClipboardPolicy = policy
	})
}

func (h shellSettingsHost) ToggleShowExitMessage() {
	h.mutateWorkspaceSettings(func(s *config.Settings) {
		s.ShowExitMessage = !s.ShowExitMessage
	})
}

func (h shellSettingsHost) SetGraphicsBackend(backend config.GraphicsBackend) {
	backend = validOrDefault(backend, config.GraphicsBackendAuto)
	h.settingsState.GraphicsChanged.Set(true)
	h.mutateSettings(func(s *config.Settings) {
		s.GraphicsBackend = backend
	})
}

func (h shellSettingsHost) TogglePreferLowPowerGPU() {
	h.settingsState.GraphicsChanged.Set(true)
	h.mutateSettings(func(s *config.Settings) {
		s.PreferLowPowerGPU = config.BoolPtr(!s.PreferLowPowerGPUEnabled())
	})
}

func (h shellSettingsHost) ToggleHotUpdateAutoSwap() {
	h.mutateSettings(func(s *config.Settings) {
		s.HotUpdateAutoSwap = !s.HotUpdateAutoSwap
	})
	if h.hotUpdate != nil {
		h.hotUpdate.NotifyAutoSwapPolicyChanged()
	}
}

func (h shellSettingsHost) TriggerSelfHotSwap() {
	if h.hotUpdate != nil {
		h.hotUpdate.StartSelfHotSwap()
	}
}

func (h shellSettingsHost) SetChatDefaultAgent(agent string) {
	clean := strings.TrimSpace(agent)
	h.mutateChatSettings(func(s *config.Settings) {
		s.ChatDefaultAgent = clean
	})
}

func (h shellSettingsHost) ToggleChatQueueFollowUps() {
	h.mutateChatSettings(func(s *config.Settings) {
		s.ChatQueueFollowUps = config.BoolPtr(!s.ChatQueueFollowUpsEnabled())
	})
}

func (h shellSettingsHost) SetChatContentWidth(width string) {
	if norm, ok := config.NormalizeChatContentWidth(width); ok {
		width = norm
	} else {
		width = config.ChatContentWidthDefault
	}
	h.mutateChatSettings(func(s *config.Settings) {
		s.ChatContentWidth = width
	})
}

func normalizeChatExpandSetting(mode string, spec config.ChatSizeSpec) string {
	if norm, ok := config.NormalizeChatExpandHeight(mode, spec); ok {
		return norm
	}
	return config.ChatExpandHeightLarge
}

func (h shellSettingsHost) SetChatStepsExpandHeight(mode string) {
	mode = normalizeChatExpandSetting(mode, config.ChatStepsExpandSpec)
	h.mutateChatSettings(func(s *config.Settings) {
		s.ChatStepsExpandHeight = mode
	})
}

func (h shellSettingsHost) SetChatThinkingExpandHeight(mode string) {
	mode = normalizeChatExpandSetting(mode, config.ChatThinkingExpandSpec)
	h.mutateChatSettings(func(s *config.Settings) {
		s.ChatThinkingExpandHeight = mode
	})
}

func (h shellSettingsHost) SetChatToolOutputExpandHeight(mode string) {
	mode = normalizeChatExpandSetting(mode, config.ChatToolOutputExpandSpec)
	h.mutateChatSettings(func(s *config.Settings) {
		s.ChatToolOutputExpandHeight = mode
	})
}

func (h shellSettingsHost) SetChatInlineDiffExpandHeight(mode string) {
	mode = normalizeChatExpandSetting(mode, config.ChatInlineDiffExpandSpec)
	h.mutateChatSettings(func(s *config.Settings) {
		s.ChatInlineDiffExpandHeight = mode
	})
}

func (h shellSettingsHost) AdjustChatFontScale(delta int) {
	h.mutateChatSettings(func(s *config.Settings) {
		cur := s.EffectiveChatFontScale()
		s.ChatFontScale = chatui.ClampFontScale(cur + delta)
	})
}

func (h shellSettingsHost) ToggleBotsEnabled() {
	_ = h.SetBotsEnabled(!h.BotsEnabled())
}

func (h shellSettingsHost) ToggleBotsKeepDaemonAlive() {
	st := h.mutateSettings(func(s *config.Settings) {
		s.BotsKeepDaemonAlive = !s.BotsKeepDaemonAlive
	})
	if h.wb != nil && h.wb.ade != nil {
		h.wb.ade.SetBotsKeepDaemonAlive(st.BotsKeepDaemonAlive)
	}
}

func (h shellSettingsHost) ToggleBotsAutoApproveUIActions() {
	h.mutateSettings(func(s *config.Settings) {
		s.BotsAutoApproveUIActions = !s.BotsAutoApproveUIActions
	})
}

func (h shellSettingsHost) RefreshBotPlugins() {
	h.refreshBotPluginsAsync(true)
}

func (h shellSettingsHost) ApplyBotPlugin(req settingsui.BotPluginApplyRequest) {
	if !h.Settings().BotsEnabled {
		return
	}
	h.applyBotPluginAsync(req)
}

func (sh *Shell) refreshBotPluginsPassiveAsync() {
	if ade := sh.activeADEHost(); ade != nil && ade.DaemonClient() != nil {
		sh.refreshBotPluginsAsync(false)
	}
}

func toSettingsBotPluginSummary(in rpcv1.BotPluginSummary) settingsui.BotPluginSummary {
	items := make([]settingsui.BotPluginStatusItem, 0, len(in.Items))
	for _, it := range in.Items {
		items = append(items, settingsui.BotPluginStatusItem{
			ID:     it.ID,
			Label:  it.Label,
			State:  it.State,
			Detail: it.Detail,
			Error:  it.Error,
		})
	}
	schema := make([]settingsui.BotPluginConfigField, 0, len(in.ConfigSchema))
	for _, f := range in.ConfigSchema {
		schema = append(schema, settingsui.BotPluginConfigField{
			Key:        f.Key,
			Type:       string(f.Type),
			Enum:       f.Enum,
			EnumLabels: f.EnumLabels,
			Required:   f.Required,
			Default:    f.Default,
			Label:      f.Label,
			Desc:       f.Desc,
		})
	}
	return settingsui.BotPluginSummary{
		ID:           in.ID,
		DisplayName:  in.DisplayName,
		Description:  in.Description,
		Enabled:      in.Enabled,
		State:        in.State,
		Message:      in.Message,
		Error:        in.Error,
		Items:        items,
		ConfigSchema: schema,
		Settings:     in.Settings,
	}
}

func (sh *Shell) refreshBotPluginsAsync(allowSpawn bool) {
	if sh.activeADEHost() == nil {
		return
	}
	seq := sh.botPluginsSeq.Add(1)
	sh.runADEAsync(8*time.Second, func(ctx context.Context, ade *ADEHost) {
		cli, err := ade.daemonClientOrSpawn(ctx, allowSpawn)
		if err != nil {
			if allowSpawn && !sh.closed.Load() {
				sh.postSurfaceUI(func() {
					if sh.botPluginsSeq.Load() == seq && sh.settingsState != nil {
						sh.settingsState.SyncBotPlugins(nil, err.Error())
					}
				})
			}
			return
		}
		var res rpcv1.BotPluginListResult
		err = cli.Call(ctx, rpcv1.MethodBotPluginList, map[string]any{}, &res)
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if sh.botPluginsSeq.Load() != seq || sh.settingsState == nil {
				return
			}
			if err != nil {
				if allowSpawn {
					sh.settingsState.SyncBotPlugins(nil, err.Error())
				}
				return
			}
			out := make([]settingsui.BotPluginSummary, 0, len(res.Plugins))
			for _, p := range res.Plugins {
				out = append(out, toSettingsBotPluginSummary(p))
			}
			sh.settingsState.SyncBotPlugins(out, "")
		})
	})
}

func (sh *Shell) applyBotPluginAsync(req settingsui.BotPluginApplyRequest) {
	ade := sh.activeADEHost()
	pid := strings.TrimSpace(req.PluginID)
	if ade == nil || pid == "" {
		return
	}
	if sh.settingsState != nil {
		sh.settingsState.SetBotPluginBusy(pid, true)
	}
	go func() {
		sh.botPluginsSyncMu.Lock()
		defer sh.botPluginsSyncMu.Unlock()
		if sh.closed.Load() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
		defer cancel()
		var res rpcv1.BotPluginApplyResult
		cli, err := ade.daemonClientOrSpawn(ctx, true)
		if err == nil {
			err = cli.Call(ctx, rpcv1.MethodBotPluginApply, rpcv1.BotPluginApplyParams{
				PluginID:  pid,
				Enabled:   req.Enabled,
				Settings:  req.Settings,
				Reinstall: req.Reinstall,
			}, &res)
		}
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if sh.settingsState == nil {
				return
			}
			sh.settingsState.SetBotPluginBusy(pid, false)
			if err != nil {
				sh.settingsState.BotPluginsError.Set(err.Error())
				return
			}
			sh.settingsState.BotPluginsError.Set("")
			sh.settingsState.UpdateBotPlugin(toSettingsBotPluginSummary(res.Plugin))
			sh.invalidateLocalSkillsCache()
		})
	}()
}

func (sh *Shell) updateLiveUISetting(mutate func(*config.Settings)) {
	st := sh.mutateSettings(mutate)
	sh.applyLiveUISettingsUI(st)
}

func (h shellSettingsHost) SetLiveUIMinRefreshSec(sec int) {
	h.updateLiveUISetting(func(s *config.Settings) {
		s.LiveUIMinRefreshSec = sec
		s.LiveUIMinRefreshSec = s.EffectiveLiveUIMinRefreshSec()
	})
}

func (h shellSettingsHost) SetLiveUIMaxPoints(maxPoints int) {
	h.updateLiveUISetting(func(s *config.Settings) {
		s.LiveUIMaxPoints = maxPoints
		s.LiveUIMaxPoints = s.EffectiveLiveUIMaxPoints()
	})
}

func (h shellSettingsHost) SetLiveUIIdleSlowdownSec(sec int) {
	h.updateLiveUISetting(func(s *config.Settings) {
		s.LiveUIIdleSlowdownSec = config.IntPtr(sec)
		s.LiveUIIdleSlowdownSec = config.IntPtr(s.EffectiveLiveUIIdleSlowdownSec())
	})
}

func (h shellSettingsHost) SetLiveUIAutoPauseInactive(enabled bool) {
	h.updateLiveUISetting(func(s *config.Settings) {
		s.LiveUIAutoPauseInactive = config.BoolPtr(enabled)
	})
}

func (h shellSettingsHost) SetLiveUILoopbackHTTPEnabled(enabled bool) {
	h.updateLiveUISetting(func(s *config.Settings) {
		s.LiveUILoopbackHTTPEnabled = config.BoolPtr(enabled)
	})
}

type selfControlSetParams struct {
	PluginEnabled          bool `json:"plugin_enabled"`
	ExternalClientsEnabled bool `json:"external_clients_enabled"`
	ResetExternalToken     bool `json:"reset_external_token,omitempty"`
}

type selfControlStatusResult struct {
	PluginEnabled          bool   `json:"plugin_enabled"`
	ExternalClientsEnabled bool   `json:"external_clients_enabled"`
	MCPURL                 string `json:"mcp_url,omitempty"`
	ExternalToken          string `json:"external_token,omitempty"`
	ActiveTokens           int    `json:"active_tokens,omitempty"`
}

func (sh *Shell) selfControlDaemonClient() *ipc.Client {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	return sh.wb.ade.DaemonClient()
}

func (sh *Shell) applySelfControlUIUpdate(fn func()) {
	sh.postSurfaceUI(fn)
}

func (sh *Shell) syncWorkspaceEnvSeal() {
	if sh == nil || sh.workspace == nil || sh.workspace.Manager() == nil {
		return
	}
	sh.workspace.Manager().SetEnvSealProvider(func(
		tabID, paneID string,
		spec terminal.SessionLaunchSpec,
	) session.SealEnvOptions {
		if !sh.Settings().AgentSelfControlPluginEnabled {
			return session.SealEnvOptions{WSLDistro: spec.WSLDistro}
		}
		var epAddr string
		if ep, err := ipc.DefaultEndpoint(resolveDataDir(sh.cfg.DataDir)); err == nil {
			epAddr = ep.Address
		}
		cliPath, _ := resolveDaemonBinary()
		wsID := strings.TrimSpace(sh.activeWorkspaceRoot())
		if wsID == "" {
			wsID = "local-default"
		}
		return session.SealEnvOptions{
			SelfControlEnabled: true,
			IPCEndpoint:        epAddr,
			WorkspaceID:        wsID,
			TabID:              tabID,
			PaneID:             paneID,
			LifecycleID:        spec.SessionID,
			CLIPath:            cliPath,
			WSLDistro:          spec.WSLDistro,
		}
	})
}

func (sh *Shell) syncSelfControlPolicyAsync(_, _ bool) {
	sh.enqueueSelfControlSet(false, nil)
}

func (sh *Shell) enqueueSelfControlSet(resetToken bool, onResetDone func()) {
	if sh.selfControlDaemonClient() == nil {
		return
	}
	go func() {
		sh.selfControlSyncMu.Lock()
		defer sh.selfControlSyncMu.Unlock()
		if sh.closed.Load() {
			return
		}
		client := sh.selfControlDaemonClient()
		if client == nil {
			return
		}
		st := sh.Settings()
		pluginOn := st.AgentSelfControlPluginEnabled
		extOn := st.EffectiveAgentSelfControlExternalClients()
		doReset := resetToken && extOn
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var out selfControlStatusResult
		err := client.Call(ctx, rpcv1.MethodDaemonSelfControlSet, selfControlSetParams{
			PluginEnabled:          pluginOn,
			ExternalClientsEnabled: extOn,
			ResetExternalToken:     doReset,
		}, &out)
		if err == nil && doReset && onResetDone != nil {
			onResetDone()
		}
	}()
}

func formatSelfControlMCPConfig(mcpURL, token string) string {
	type mcpEntry struct {
		Type    string            `json:"type"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	}
	payload := struct {
		MCPServers map[string]mcpEntry `json:"mcpServers"`
	}{
		MCPServers: map[string]mcpEntry{
			"neowarp-ade": {
				Type: "http",
				URL:  mcpURL,
				Headers: map[string]string{
					"Authorization": "Bearer " + token,
				},
			},
		},
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return ""
	}
	return string(raw)
}

func (h shellSettingsHost) ToggleAgentSelfControlPlugin() {
	st := h.mutateSettings(func(s *config.Settings) {
		s.AgentSelfControlPluginEnabled = !s.AgentSelfControlPluginEnabled
	})
	h.settingsState.SelfControlFeedback.Set("")
	h.syncWorkspaceEnvSeal()
	h.syncSelfControlPolicyAsync(
		st.AgentSelfControlPluginEnabled,
		st.EffectiveAgentSelfControlExternalClients(),
	)
}

func (h shellSettingsHost) ToggleAgentSelfControlExternalClients() {
	if !h.Settings().AgentSelfControlPluginEnabled {
		return
	}
	st := h.mutateSettings(func(s *config.Settings) {
		if !s.AgentSelfControlPluginEnabled {
			return
		}
		s.AgentSelfControlExternalClients = !s.AgentSelfControlExternalClients
	})
	h.settingsState.SelfControlFeedback.Set("")
	h.syncSelfControlPolicyAsync(
		st.AgentSelfControlPluginEnabled,
		st.EffectiveAgentSelfControlExternalClients(),
	)
}

func (h shellSettingsHost) CopyAgentSelfControlConfig() {
	if !h.Settings().EffectiveAgentSelfControlExternalClients() {
		return
	}
	if h.selfControlDaemonClient() == nil {
		snippet := formatSelfControlMCPConfig(
			"http://127.0.0.1:<port>/ade/mcp",
			"<NEOWARP_EXTERNAL_TOKEN>",
		)
		h.copyToClipboard(snippet)
		h.settingsState.SelfControlFeedback.Set(i18n.KeySettingsSelfControlConfigCopied)
		return
	}
	go func() {
		h.selfControlSyncMu.Lock()
		defer h.selfControlSyncMu.Unlock()
		if h.closed.Load() {
			return
		}
		st := h.Settings()
		if !st.EffectiveAgentSelfControlExternalClients() {
			return
		}
		client := h.selfControlDaemonClient()
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var status selfControlStatusResult
		err := client.Call(ctx, rpcv1.MethodDaemonSelfControlStatus, map[string]any{}, &status)
		if err != nil || strings.TrimSpace(status.MCPURL) == "" || strings.TrimSpace(status.ExternalToken) == "" {
			st = h.Settings()
			if !st.EffectiveAgentSelfControlExternalClients() {
				return
			}
			status = selfControlStatusResult{}
			err = client.Call(ctx, rpcv1.MethodDaemonSelfControlSet, selfControlSetParams{
				PluginEnabled:          st.AgentSelfControlPluginEnabled,
				ExternalClientsEnabled: st.EffectiveAgentSelfControlExternalClients(),
			}, &status)
		}
		if err != nil {
			return
		}
		mcpURL := strings.TrimSpace(status.MCPURL)
		token := strings.TrimSpace(status.ExternalToken)
		if mcpURL == "" || token == "" {
			return
		}
		snippet := formatSelfControlMCPConfig(mcpURL, token)
		if snippet == "" {
			return
		}
		h.applySelfControlUIUpdate(func() {
			if !h.Settings().EffectiveAgentSelfControlExternalClients() {
				return
			}
			h.copyToClipboard(snippet)
			h.settingsState.SelfControlFeedback.Set(i18n.KeySettingsSelfControlConfigCopied)
		})
	}()
}

func (h shellSettingsHost) ResetAgentSelfControlToken() {
	if !h.Settings().EffectiveAgentSelfControlExternalClients() {
		return
	}
	if h.selfControlDaemonClient() == nil {
		h.settingsState.SelfControlFeedback.Set(i18n.KeySettingsSelfControlTokenReset)
		return
	}
	h.enqueueSelfControlSet(true, func() {
		h.applySelfControlUIUpdate(func() {
			if !h.Settings().EffectiveAgentSelfControlExternalClients() {
				return
			}
			h.settingsState.SelfControlFeedback.Set(i18n.KeySettingsSelfControlTokenReset)
		})
	})
}

func (h shellSettingsHost) ADEDiagnostics() settingsui.ADEDiagnosticsSummary {
	d := h.Shell.ADEDiagnostics()
	return settingsui.ADEDiagnosticsSummary{
		BasicModeClean:    d.BasicModeClean,
		OptionalProcesses: d.OptionalProcesses,
	}
}

func (h shellSettingsHost) DeactivateAllOptional() {
	_ = h.Shell.DeactivateAllOptional(context.Background())
	h.bumpChrome()
}

func (h shellSettingsHost) RefreshChannels() {
	h.refreshChannelsAsync(true, false)
}

func (h shellSettingsHost) SaveChannelConfig(req settingsui.ChannelSaveRequest) {
	h.saveChannelConfigAsync(req)
}

func (h shellSettingsHost) TestChannelConnection(req settingsui.ChannelTestRequest) {
	h.testChannelConnectionAsync(req)
}

func (h shellSettingsHost) CreateChannelPairing(channelID string) {
	h.createChannelPairingAsync(channelID)
}

func (h shellSettingsHost) CopyChannelText(text string) {
	if strings.TrimSpace(text) != "" {
		h.copyToClipboard(text)
	}
}

func (h shellSettingsHost) RefreshFactoryPlugin() {
	h.refreshFactoryPluginAsync(true)
}

func (h shellSettingsHost) UpdateFactoryPluginConfig(cfg config.FactoryPluginConfig) {
	norm := cfg.Normalized()
	h.mutateSettings(func(s *config.Settings) {
		s.FactoryPlugin = norm
	})
	if h.settingsState != nil {
		if h.settingsState.FactoryPricingPath != nil {
			h.settingsState.FactoryPricingPath.Set(norm.PricingTablePath)
		}
		h.settingsState.SetFactoryFeedback("", false)
	}
	h.SyncFactoryConfigVisibility(norm.Enabled)
	h.applyFactoryPluginConfigAsync(norm)
}

func (sh *Shell) refreshFactoryPluginPassiveAsync() {
	if ade := sh.activeADEHost(); ade != nil && ade.DaemonClient() != nil {
		sh.refreshFactoryPluginAsync(false)
	}
}

func toSettingsFactoryStatus(res rpcv1.FactoryStatusResult) settingsui.FactoryPluginStatus {
	state := strings.TrimSpace(res.State)
	if !res.Installed && state == "" {
		state = "not_installed"
	}
	return settingsui.FactoryPluginStatus{
		Installed:             res.Installed,
		Enabled:               res.Enabled,
		Running:               res.Running,
		State:                 state,
		PluginVersion:         strings.TrimSpace(res.PluginVersion),
		EffectiveSafetyPreset: string(res.EffectiveSafetyPreset),
		LastError:             strings.TrimSpace(res.LastError),
		Details:               strings.TrimSpace(res.Details),
	}
}

func (sh *Shell) refreshFactoryPluginAsync(allowSpawn bool) {
	if sh.activeADEHost() == nil || sh.settingsState == nil {
		return
	}
	seq := sh.settingsState.NextFactorySeq()
	sh.runADEAsync(8*time.Second, func(ctx context.Context, ade *ADEHost) {
		cli, err := ade.daemonClientOrSpawn(ctx, allowSpawn)
		if err != nil {
			if allowSpawn && !sh.closed.Load() {
				sh.postSurfaceUI(func() {
					if sh.settingsState != nil && sh.settingsState.IsFactorySeqCurrent(seq) {
						sh.settingsState.SyncFactoryStatus(settingsui.FactoryPluginStatus{
							State:     "error",
							LastError: err.Error(),
						})
					}
				})
			}
			return
		}
		var res rpcv1.FactoryStatusResult
		err = cli.Call(ctx, rpcv1.MethodFactoryStatus, map[string]any{}, &res)
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if sh.settingsState == nil || !sh.settingsState.IsFactorySeqCurrent(seq) {
				return
			}
			if err != nil {
				if allowSpawn {
					sh.settingsState.SyncFactoryStatus(settingsui.FactoryPluginStatus{
						State:     "error",
						LastError: err.Error(),
					})
				}
				return
			}
			sh.settingsState.SyncFactoryStatus(toSettingsFactoryStatus(res))
			sh.SyncFactoryOnline(res.Running)
		})
	})
}

func (sh *Shell) applyFactoryPluginConfigAsync(cfg config.FactoryPluginConfig) {
	var seq uint64
	if sh.settingsState != nil {
		seq = sh.settingsState.NextFactorySeq()
	}
	ade := sh.activeADEHost()
	if ade == nil || (!cfg.Enabled && ade.DaemonClient() == nil) {
		if sh.settingsState != nil {
			sh.settingsState.SetFactoryBusy(false)
			sh.settingsState.SetFactoryFeedback(sh.T(i18n.KeySettingsFactorySaved), false)
		}
		if !cfg.Enabled {
			sh.SyncFactoryOnline(false)
		}
		return
	}
	if sh.settingsState != nil {
		sh.settingsState.SetFactoryBusy(true)
	}
	go func() {
		unlock := sh.settingsState.LockFactorySync()
		defer unlock()
		if sh.closed.Load() || (sh.settingsState != nil && !sh.settingsState.IsFactorySeqCurrent(seq)) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		enabled := cfg.Enabled
		preset := factoryv1.SafetyPreset(cfg.EffectiveSafetyPreset())
		allowWorker := cfg.AllowWorkerApprovals
		allowFeishu := cfg.AllowFeishuL3Approval
		strictDur := cfg.StrictDurability
		litestream := cfg.LitestreamMode
		maxConc := cfg.EffectiveMaxConcurrent()
		monthlyTok := cfg.EffectiveMonthlyWeightedTokens()
		monthlyTurns := cfg.EffectiveMonthlyTurns()
		pricingPath := cfg.PricingTablePath

		var res rpcv1.FactoryConfigureResult
		cli, err := ade.daemonClientOrSpawn(ctx, cfg.Enabled)
		if err == nil {
			err = cli.Call(ctx, rpcv1.MethodFactoryConfigure, rpcv1.FactoryConfigureParams{
				Enabled:                      &enabled,
				SafetyPreset:                 &preset,
				AllowWorkerApprovals:         &allowWorker,
				AllowFeishuL3Approval:        &allowFeishu,
				StrictDurability:             &strictDur,
				LitestreamMode:               &litestream,
				DefaultMaxConcurrent:         &maxConc,
				DefaultMonthlyWeightedTokens: &monthlyTok,
				DefaultMonthlyTurns:          &monthlyTurns,
				PricingTablePath:             &pricingPath,
			}, &res)
		}
		if sh.closed.Load() {
			return
		}
		sh.postSurfaceUI(func() {
			if sh.settingsState == nil || !sh.settingsState.IsFactorySeqCurrent(seq) {
				return
			}
			sh.settingsState.SetFactoryBusy(false)
			if err != nil {
				sh.settingsState.SetFactoryFeedback(sh.Tf(i18n.KeySettingsFactorySaveFailed, err.Error()), true)
				return
			}
			sh.settingsState.SyncFactoryStatus(toSettingsFactoryStatus(res.Status))
			sh.SyncFactoryOnline(res.Status.Running)
			sh.settingsState.SetFactoryFeedback(sh.T(i18n.KeySettingsFactorySaved), false)
		})
	}()
}

func (h shellSettingsHost) ToggleSecretRedaction() {
	h.mutateSanitizerSettings(func(s *config.Settings) {
		s.SecretRedactionEnabled = config.BoolPtr(!s.SecretRedactionOn())
	})
}

func (h shellSettingsHost) AddCustomSecretPattern(name, pattern string) error {
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return fmt.Errorf("%s", h.T(i18n.KeyShellPatternCannotBeEmpty))
	}
	if _, err := regexp.Compile(pat); err != nil {
		return err
	}
	label := firstNonEmptyString(name, pat)
	h.mutateSanitizerSettings(func(s *config.Settings) {
		for _, cur := range s.CustomSecretPatterns {
			if cur.Pattern == pat {
				return
			}
		}
		s.CustomSecretPatterns = append(s.CustomSecretPatterns, config.SecretPattern{
			Name:    label,
			Pattern: pat,
		})
	})
	return nil
}

func (h shellSettingsHost) RemoveCustomSecretPattern(idx int) {
	h.mutateSanitizerSettings(func(s *config.Settings) {
		if idx < 0 || idx >= len(s.CustomSecretPatterns) {
			return
		}
		s.CustomSecretPatterns = append(
			s.CustomSecretPatterns[:idx],
			s.CustomSecretPatterns[idx+1:]...,
		)
	})
}

func (h shellSettingsHost) AddRecommendedSecretPatterns() {
	h.mutateSanitizerSettings(func(s *config.Settings) {
		existing := make(map[string]struct{}, len(s.CustomSecretPatterns))
		for _, p := range s.CustomSecretPatterns {
			existing[p.Pattern] = struct{}{}
		}
		for _, rec := range settingsui.RecommendedSecretPatterns {
			if _, ok := existing[rec.Pattern]; !ok {
				s.CustomSecretPatterns = append(s.CustomSecretPatterns, rec)
				existing[rec.Pattern] = struct{}{}
			}
		}
	})
}

func (h shellSettingsHost) About() settingsui.AboutInfo {
	return settingsui.AboutInfo{
		AppVersion:     h.cfg.AppVersion,
		MyGoVersion:    MyGoVersion(),
		AutomationMode: AutomationMode(),
	}
}

func (h shellSettingsHost) CopyVersion() {
	ver := firstNonEmptyString(h.cfg.AppVersion, "1.0.0-dev")
	h.copyToClipboard(ver)
	h.settingsState.AboutCopied.Set(true)
}

// UpdateKeybinding saves a normalized chord override for action (empty or "-" unbinds it).
func (sh *Shell) UpdateKeybinding(action, rawChord string) error {
	action = strings.TrimSpace(action)
	if action == "" {
		return fmt.Errorf("%s", sh.T(i18n.KeyShellEmptyAction))
	}
	trimmed := strings.TrimSpace(rawChord)
	normChord := ""
	if trimmed != "" && trimmed != "-" && !strings.EqualFold(trimmed, "unbound") {
		var err error
		normChord, err = config.NormalizeChord(trimmed)
		if err != nil {
			return err
		}
	}
	return sh.replaceKeybindings(func(cur []config.Keybinding) []config.Keybinding {
		overrides := make([]config.Keybinding, 0, len(cur)+1)
		replaced := false
		for _, kb := range cur {
			if kb.Action == action && strings.TrimSpace(kb.When) == "" {
				overrides = append(overrides, config.Keybinding{Action: action, Chord: normChord})
				replaced = true
			} else {
				overrides = append(overrides, kb)
			}
		}
		if !replaced {
			overrides = append(overrides, config.Keybinding{Action: action, Chord: normChord})
		}
		return overrides
	})
}

func (sh *Shell) ResetKeybinding(action string) {
	action = strings.TrimSpace(action)
	_ = sh.replaceKeybindings(func(cur []config.Keybinding) []config.Keybinding {
		filtered := make([]config.Keybinding, 0, len(cur))
		for _, kb := range cur {
			if kb.Action == action && strings.TrimSpace(kb.When) == "" {
				continue
			}
			filtered = append(filtered, kb)
		}
		return filtered
	})
}

func (sh *Shell) ResetAllKeybindings() {
	_ = sh.replaceKeybindings(func([]config.Keybinding) []config.Keybinding {
		return nil
	})
}

func (sh *Shell) toggleOpenWindowsAtCustomSize() {
	shellSettingsHost{sh}.ToggleOpenWindowsAtCustomSize()
}
func (sh *Shell) adjustCustomWindowCols(delta int) {
	shellSettingsHost{sh}.AdjustCustomWindowCols(delta)
}
func (sh *Shell) setUIZoomPercent(percent int) { shellSettingsHost{sh}.SetUIZoomPercent(percent) }
func (sh *Shell) resetUIZoom()                 { shellSettingsHost{sh}.ResetUIZoom() }
func (sh *Shell) adjustTerminalFontSize(delta float32) {
	shellSettingsHost{sh}.AdjustTerminalFontSize(delta)
}
func (sh *Shell) resetTerminalFontSize() { shellSettingsHost{sh}.ResetTerminalFontSize() }
func (sh *Shell) setInputPosition(p config.InputPosition) {
	shellSettingsHost{sh}.SetInputPosition(p)
}
func (sh *Shell) toggleTerminalFontLigatures() { shellSettingsHost{sh}.ToggleTerminalFontLigatures() }
func (sh *Shell) setEditorLineNumbers(m config.EditorLineNumbers) {
	shellSettingsHost{sh}.SetEditorLineNumbers(m)
}
func (sh *Shell) setAutoCollapseDiffLines(lines int) {
	shellSettingsHost{sh}.SetAutoCollapseDiffLines(lines)
}
func (sh *Shell) addCustomSecretPattern(name, pattern string) error {
	return shellSettingsHost{sh}.AddCustomSecretPattern(name, pattern)
}
func (sh *Shell) setGraphicsBackend(b config.GraphicsBackend) {
	shellSettingsHost{sh}.SetGraphicsBackend(b)
}
func (sh *Shell) setChatDefaultAgent(agent string) { shellSettingsHost{sh}.SetChatDefaultAgent(agent) }
func (sh *Shell) toggleChatQueueFollowUps()        { shellSettingsHost{sh}.ToggleChatQueueFollowUps() }
func (sh *Shell) setChatContentWidth(width string) { shellSettingsHost{sh}.SetChatContentWidth(width) }
func (sh *Shell) setChatStepsExpandHeight(mode string) {
	shellSettingsHost{sh}.SetChatStepsExpandHeight(mode)
}
func (sh *Shell) setChatThinkingExpandHeight(mode string) {
	shellSettingsHost{sh}.SetChatThinkingExpandHeight(mode)
}
func (sh *Shell) setChatToolOutputExpandHeight(mode string) {
	shellSettingsHost{sh}.SetChatToolOutputExpandHeight(mode)
}
func (sh *Shell) setChatInlineDiffExpandHeight(mode string) {
	shellSettingsHost{sh}.SetChatInlineDiffExpandHeight(mode)
}
func (sh *Shell) setChatExpandHeights(heights chatui.ExpandHeights) {
	norm := chatui.NormalizeExpandHeights(heights)
	sh.mutateChatSettings(func(s *config.Settings) {
		s.ChatExpandHeight = ""
		s.ChatStepsExpandHeight = string(norm.Steps)
		s.ChatThinkingExpandHeight = string(norm.Thinking)
		s.ChatToolOutputExpandHeight = string(norm.ToolOutput)
		s.ChatInlineDiffExpandHeight = string(norm.InlineDiff)
	})
}
func (sh *Shell) adjustChatFontScale(delta int) { shellSettingsHost{sh}.AdjustChatFontScale(delta) }
func (sh *Shell) toggleBotsEnabled()            { shellSettingsHost{sh}.ToggleBotsEnabled() }
func (sh *Shell) toggleBotsKeepDaemonAlive()    { shellSettingsHost{sh}.ToggleBotsKeepDaemonAlive() }
func (sh *Shell) toggleBotsAutoApproveUIActions() {
	shellSettingsHost{sh}.ToggleBotsAutoApproveUIActions()
}

func applyGraphicsBackendRuntime(st config.Settings) {
	backend := st.EffectiveGraphicsBackend()
	if _, set := os.LookupEnv("MYGO_GPU"); !set && backend == config.GraphicsBackendCPU {
		workspace.MarkInternalEnv("MYGO_GPU")
		_ = os.Setenv("MYGO_GPU", "0")
	}
	if runtime.GOOS != "windows" {
		return
	}
	if _, set := os.LookupEnv("MYGO_D3D11_MODE"); set {
		return
	}
	setD3D11Mode := func(val string) {
		workspace.MarkInternalEnv("MYGO_D3D11_MODE")
		_ = os.Setenv("MYGO_D3D11_MODE", val)
	}
	switch backend {
	case config.GraphicsBackendD3D11WARP:
		setD3D11Mode("warp")
	case config.GraphicsBackendD3D11LowPower:
		setD3D11Mode("low_power")
	case config.GraphicsBackendD3D11:
		setD3D11Mode("hardware")
	case config.GraphicsBackendAuto:
		if st.PreferLowPowerGPUEnabled() {
			setD3D11Mode("low_power")
		}
	}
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
		_ = sh.saveSettings(context.Background(), settingsCopy)
	}
}
