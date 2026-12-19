package desktop

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/config"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	settingsui "github.com/Rycen7822/NeoWarp/internal/desktop/settings"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/internal/diag"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/egoist/mygo/ui/editor"
)

var _ settingsui.Host = shellSettingsHost{}

type shellSettingsHost struct {
	sh *Shell
}

func (h shellSettingsHost) Translator() *i18n.Translator { return h.sh.tr }

func (h shellSettingsHost) Snapshot() settingsui.Snapshot {
	h.sh.mu.RLock()
	defer h.sh.mu.RUnlock()
	return settingsui.Snapshot{
		Settings:     h.sh.settings,
		ThemeID:      h.sh.resolvedTheme.ID(),
		ThemeName:    h.sh.resolvedTheme.Name(),
		UIFont:       h.sh.tokens.UIFont,
		TerminalFont: h.sh.tokens.TerminalFont,
		Keymap:       h.sh.keymap,
	}
}

func (h shellSettingsHost) OpenSettingsFile()                   { h.sh.openSettingsFile() }
func (h shellSettingsHost) CloseSettings()                      { h.sh.CloseSettings() }
func (h shellSettingsHost) SetLocale(loc config.Locale)         { h.sh.SetLocale(loc) }
func (h shellSettingsHost) ToggleSyncThemeWithOS()              { h.sh.toggleSyncThemeWithOS() }
func (h shellSettingsHost) SetLightTheme(ref config.ThemeRef)   { h.sh.setLightTheme(ref) }
func (h shellSettingsHost) SetDarkTheme(ref config.ThemeRef)    { h.sh.setDarkTheme(ref) }
func (h shellSettingsHost) SetTheme(ref config.ThemeRef) error  { return h.sh.SetTheme(ref) }
func (h shellSettingsHost) ApplyCustomThemePath(p string) error { return h.sh.applyCustomThemePath(p) }
func (h shellSettingsHost) ToggleConfirmBeforeClosing()         { h.sh.toggleConfirmBeforeClosing() }
func (h shellSettingsHost) ToggleOpenWindowsAtCustomSize()      { h.sh.toggleOpenWindowsAtCustomSize() }
func (h shellSettingsHost) AdjustCustomWindowCols(delta int)    { h.sh.adjustCustomWindowCols(delta) }
func (h shellSettingsHost) AdjustCustomWindowRows(delta int)    { h.sh.adjustCustomWindowRows(delta) }
func (h shellSettingsHost) AdjustWindowOpacity(delta int)       { h.sh.adjustWindowOpacity(delta) }
func (h shellSettingsHost) SetWindowOpacity(next int)           { h.sh.setWindowOpacity(next) }
func (h shellSettingsHost) SetUIZoomPercent(percent int)        { h.sh.setUIZoomPercent(percent) }
func (h shellSettingsHost) ResetUIZoom()                        { h.sh.resetUIZoom() }
func (h shellSettingsHost) SetInputMode(mode config.InputMode)  { h.sh.SetInputMode(mode) }
func (h shellSettingsHost) SetInputPosition(p config.InputPosition) {
	h.sh.setInputPosition(p)
}
func (h shellSettingsHost) ToggleDimInactivePanes()  { h.sh.toggleDimInactivePanes() }
func (h shellSettingsHost) ToggleFocusFollowsMouse() { h.sh.toggleFocusFollowsMouse() }
func (h shellSettingsHost) AvailableFontFamilies(mono bool) []string {
	return AvailableFontFamilies(mono)
}
func (h shellSettingsHost) SetUIFontFamily(family string)        { h.sh.setUIFontFamily(family) }
func (h shellSettingsHost) AdjustUIFontSize(delta float32)       { h.sh.adjustUIFontSize(delta) }
func (h shellSettingsHost) SetTerminalFontFamily(family string)  { h.sh.setTerminalFontFamily(family) }
func (h shellSettingsHost) SetTerminalFontWeight(weight int)     { h.sh.setTerminalFontWeight(weight) }
func (h shellSettingsHost) AdjustTerminalFontSize(delta float32) { h.sh.adjustTerminalFontSize(delta) }
func (h shellSettingsHost) ResetTerminalFontSize()               { h.sh.resetTerminalFontSize() }
func (h shellSettingsHost) AdjustTerminalLineHeight(delta float32) {
	h.sh.adjustTerminalLineHeight(delta)
}
func (h shellSettingsHost) ResetTerminalLineHeight()               { h.sh.resetTerminalLineHeight() }
func (h shellSettingsHost) SetMinimumContrast(ratio float32)       { h.sh.setMinimumContrast(ratio) }
func (h shellSettingsHost) ToggleTerminalFontLigatures()           { h.sh.toggleTerminalFontLigatures() }
func (h shellSettingsHost) SetCursorType(style config.CursorStyle) { h.sh.setCursorType(style) }
func (h shellSettingsHost) ToggleCursorBlink()                     { h.sh.toggleCursorBlink() }
func (h shellSettingsHost) ToggleShowTabIndicators()               { h.sh.toggleShowTabIndicators() }
func (h shellSettingsHost) SetTabClosePosition(p config.TabClosePosition) {
	h.sh.setTabClosePosition(p)
}
func (h shellSettingsHost) SetNewTabPlacement(p config.NewTabPlacement) {
	h.sh.setNewTabPlacement(p)
}
func (h shellSettingsHost) SetTerminalPadding(pad int) { h.sh.setTerminalPadding(pad) }
func (h shellSettingsHost) ToggleOpenFilesExternally() { h.sh.toggleOpenFilesExternally() }
func (h shellSettingsHost) SetEditorLineNumbers(m config.EditorLineNumbers) {
	h.sh.setEditorLineNumbers(m)
}
func (h shellSettingsHost) TogglePreviewWordWrap() { h.sh.togglePreviewWordWrap() }
func (h shellSettingsHost) ToggleReviewWordWrap()  { h.sh.toggleReviewWordWrap() }
func (h shellSettingsHost) SetReviewDiffLayout(l config.DiffLayout) {
	h.sh.setReviewDiffLayout(l)
}
func (h shellSettingsHost) SetAutoCollapseDiffLines(lines int)   { h.sh.setAutoCollapseDiffLines(lines) }
func (h shellSettingsHost) ToggleRestoreSessionOnStartup()       { h.sh.toggleRestoreSessionOnStartup() }
func (h shellSettingsHost) AdjustScrollMultiplier(delta float32) { h.sh.adjustScrollMultiplier(delta) }
func (h shellSettingsHost) SetScrollbackMiB(mib int)             { h.sh.setScrollbackMiB(mib) }
func (h shellSettingsHost) SetStartupShell(name string)          { h.sh.setStartupShell(name) }
func (h shellSettingsHost) ApplyCustomShellPath(path string)     { h.sh.applyCustomShellPath(path) }
func (h shellSettingsHost) SetWorkingDirMode(m config.WorkingDirMode) {
	h.sh.setWorkingDirMode(m)
}
func (h shellSettingsHost) ApplyCustomWorkingDir(dir string) { h.sh.applyCustomWorkingDir(dir) }
func (h shellSettingsHost) ToggleUndoCloseEnabled()          { h.sh.toggleUndoCloseEnabled() }
func (h shellSettingsHost) AdjustUndoCloseMax(delta int)     { h.sh.adjustUndoCloseMax(delta) }
func (h shellSettingsHost) ToggleShellIntegration()          { h.sh.toggleShellIntegration() }
func (h shellSettingsHost) ToggleOptionAsAlt()               { h.sh.toggleOptionAsAlt() }
func (h shellSettingsHost) ToggleMiddleClickPaste()          { h.sh.toggleMiddleClickPaste() }
func (h shellSettingsHost) SetRightClickAction(a config.RightClickAction) {
	h.sh.setRightClickAction(a)
}
func (h shellSettingsHost) ToggleCopyOnSelect() { h.sh.toggleCopyOnSelect() }
func (h shellSettingsHost) SetClipboardPolicy(p config.ClipboardPolicy) {
	h.sh.setClipboardPolicy(p)
}
func (h shellSettingsHost) ToggleShowExitMessage() { h.sh.toggleShowExitMessage() }
func (h shellSettingsHost) SetGraphicsBackend(b config.GraphicsBackend) {
	h.sh.setGraphicsBackend(b)
}
func (h shellSettingsHost) TogglePreferLowPowerGPU() { h.sh.togglePreferLowPowerGPU() }
func (h shellSettingsHost) UpdateKeybinding(action, raw string) error {
	return h.sh.UpdateKeybinding(action, raw)
}
func (h shellSettingsHost) ResetKeybinding(action string)    { h.sh.ResetKeybinding(action) }
func (h shellSettingsHost) ResetAllKeybindings()             { h.sh.ResetAllKeybindings() }
func (h shellSettingsHost) SetChatDefaultAgent(agent string) { h.sh.setChatDefaultAgent(agent) }
func (h shellSettingsHost) ToggleChatQueueFollowUps()        { h.sh.toggleChatQueueFollowUps() }
func (h shellSettingsHost) SetChatContentWidth(width string) { h.sh.setChatContentWidth(width) }
func (h shellSettingsHost) AdjustChatFontScale(delta int)    { h.sh.adjustChatFontScale(delta) }
func (h shellSettingsHost) ToggleBotsEnabled()               { h.sh.toggleBotsEnabled() }
func (h shellSettingsHost) ToggleBotsKeepDaemonAlive()       { h.sh.toggleBotsKeepDaemonAlive() }
func (h shellSettingsHost) ToggleBotsAutoApproveUIActions()  { h.sh.toggleBotsAutoApproveUIActions() }

func (h shellSettingsHost) ADEDiagnostics() settingsui.ADEDiagnosticsSummary {
	d := h.sh.ADEDiagnostics()
	return settingsui.ADEDiagnosticsSummary{
		BasicModeClean:    d.BasicModeClean,
		OptionalProcesses: d.OptionalProcesses,
		ActiveRuntimeRefs: d.ActiveRuntimeRefs,
	}
}

func (h shellSettingsHost) DeactivateAllOptional() {
	_ = h.sh.DeactivateAllOptional(context.Background())
	h.sh.bumpChrome()
}

func (h shellSettingsHost) OpenDeclarativePane()   { h.sh.OpenDeclarativePane() }
func (h shellSettingsHost) OpenApprovalsPane()     { h.sh.OpenApprovalsPane() }
func (h shellSettingsHost) OpenResearchWorkbench() { h.sh.OpenResearchWorkbench() }
func (h shellSettingsHost) ToggleSecretRedaction() { h.sh.toggleSecretRedaction() }
func (h shellSettingsHost) AddCustomSecretPattern(name, pattern string) error {
	return h.sh.addCustomSecretPattern(name, pattern)
}
func (h shellSettingsHost) RemoveCustomSecretPattern(idx int) { h.sh.removeCustomSecretPattern(idx) }
func (h shellSettingsHost) AddRecommendedSecretPatterns()     { h.sh.addRecommendedSecretPatterns() }

func (h shellSettingsHost) About() settingsui.AboutInfo {
	return settingsui.AboutInfo{
		AppVersion:     h.sh.cfg.AppVersion,
		MyGoVersion:    MyGoVersion(),
		AutomationMode: AutomationMode(),
	}
}

func (h shellSettingsHost) CopyVersion() { h.sh.copyVersionToClipboard() }

func (sh *Shell) renderSettingsView(tokens kit.Tokens) {
	settingsui.Render(settingsui.ViewProps{
		Tokens: tokens,
		State:  sh.settingsState,
		Host:   shellSettingsHost{sh: sh},
	})
}

func (sh *Shell) OpenSettings() {
	sh.settingsState.Open.Set(true)
	sh.settingsState.Active.Set(true)
	sh.newMenuOpen.Set(false)
	sh.bumpTabs()
}

// CloseSettings closes the Settings tab and returns focus to the active terminal tab.
func (sh *Shell) CloseSettings() {
	sh.settingsState.Open.Set(false)
	sh.settingsState.Active.Set(false)
	sh.bumpTabs()
	sh.postUI(sh.focusActiveTerminal)
}

func (sh *Shell) SettingsOpen() bool {
	return sh.settingsState.IsOpen()
}

func (sh *Shell) SettingsActive() bool {
	return sh.settingsState.IsActive()
}

func (sh *Shell) openSettingsFile() {
	if sh.wb == nil {
		return
	}
	dir := resolveDataDir(sh.cfg.DataDir)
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

func (sh *Shell) mutateSettings(fn func(*config.Settings)) config.Settings {
	sh.mu.Lock()
	fn(&sh.settings)
	settingsCopy := sh.settings
	sh.mu.Unlock()
	if sh.store != nil {
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
	sh.bumpChrome()
	return settingsCopy
}

func validOrDefault[T interface{ Valid() bool }](v, def T) T {
	if !v.Valid() {
		return def
	}
	return v
}

func (sh *Shell) mutateWorkspaceSettings(fn func(*config.Settings)) {
	sh.syncWorkspacePrefs(sh.mutateSettings(fn))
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
	kit.ApplyUIFontTheme(sh.uiTheme, sh.tokens.UIFont)
	tokensCopy := sh.tokens
	settingsCopy := sh.settings
	sh.mu.Unlock()
	sh.applyUpdatedTokens(tokensCopy, settingsCopy)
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
		_ = sh.store.Save(context.Background(), settingsCopy)
	}
	sh.bumpChrome()
	return nil
}

func (sh *Shell) syncWorkspacePrefs(st config.Settings) {
	if sh.workspace == nil {
		return
	}
	sh.workspace.SetTerminalPrefs(workspace.TerminalPrefsFromSettings(st))
	sh.workspace.SetNewTabAfterCurrent(st.EffectiveNewTabPlacement() == config.NewTabAfterCurrent)
	sh.workspace.SetUndoCloseConfig(st.UndoCloseTabEnabled(), st.EffectiveUndoCloseMax())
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

func (sh *Shell) setLightTheme(ref config.ThemeRef) {
	sh.mutateSettings(func(st *config.Settings) {
		st.LightTheme = ref
	})
	if sh.syncThemeWithOSEnabled() {
		sh.syncThemeToOSNow()
	}
}

func (sh *Shell) setDarkTheme(ref config.ThemeRef) {
	sh.mutateSettings(func(st *config.Settings) {
		st.DarkTheme = ref
	})
	if sh.syncThemeWithOSEnabled() {
		sh.syncThemeToOSNow()
	}
}

func (sh *Shell) applyCustomThemePath(rawPath string) error {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		sh.settingsState.ThemeErr.Set("")
		_ = sh.SetTheme(config.ThemeRef{ID: theme.CampbellThemeID})
		return nil
	}
	if _, err := theme.ImportThemeFile(trimmed); err != nil {
		sh.settingsState.ThemeErr.Set(err.Error())
		return err
	}
	sh.settingsState.ThemeErr.Set("")
	return sh.SetTheme(config.ThemeRef{ID: "custom", CustomPath: trimmed})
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
	cur := settingsui.ClampWindowOpacity(sh.settings.WindowOpacity)
	sh.mu.RUnlock()
	sh.setWindowOpacity(cur + delta)
}

func (sh *Shell) setWindowOpacity(next int) {
	next = settingsui.ClampWindowOpacity(next)
	sh.mutateSettings(func(s *config.Settings) {
		s.WindowOpacity = next
	})
	sh.syncWindowAppearance()
}

func (sh *Shell) toggleOpenWindowsAtCustomSize() {
	sh.mutateSettings(func(st *config.Settings) {
		st.OpenWindowsAtCustomSize = !st.OpenWindowsAtCustomSize
	})
}

func (sh *Shell) adjustCustomWindowCols(delta int) {
	sh.mutateSettings(func(st *config.Settings) {
		st.CustomWindowCols = min(max(st.EffectiveCustomWindowCols()+delta, 40), 300)
	})
}

func (sh *Shell) adjustCustomWindowRows(delta int) {
	sh.mutateSettings(func(st *config.Settings) {
		st.CustomWindowRows = min(max(st.EffectiveCustomWindowRows()+delta, 15), 120)
	})
}

func (sh *Shell) resetUIZoom() {
	sh.setUIZoomPercent(config.DefaultUIZoom)
}

func (sh *Shell) setUIZoomPercent(percent int) {
	percent = min(max(percent, 50), 350)
	st := sh.mutateSettings(func(s *config.Settings) {
		s.UIZoom = percent
	})
	sh.uiZoomSig.Set(st.UIZoomFactor())
}

func (sh *Shell) setUIFontFamily(family string) {
	sh.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.UIFont.Family = strings.TrimSpace(family)
	})
}

func (sh *Shell) adjustUIFontSize(delta float32) {
	sh.mutateFontTokens(func(st *config.Settings, cur kit.Tokens) {
		st.UIFont.Size = kit.NormalizeUIFont(config.FontSpec{
			Family:     st.UIFont.Family,
			Size:       cur.UIFont.Size + delta,
			Weight:     st.UIFont.Weight,
			LineHeight: st.UIFont.LineHeight,
		}).Size
	})
}

func (sh *Shell) setTerminalFontFamily(family string) {
	sh.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.TerminalFont.Family = family
	})
}

func (sh *Shell) adjustTerminalFontSize(delta float32) {
	sh.mutateFontTokens(func(st *config.Settings, cur kit.Tokens) {
		st.TerminalFont.Size = kit.NormalizeTerminalFont(config.FontSpec{
			Family:     cur.TerminalFont.Family,
			Size:       cur.TerminalFont.Size + delta,
			Weight:     cur.TerminalFont.Weight,
			LineHeight: cur.TerminalFont.LineHeight,
		}).Size
	})
}

func (sh *Shell) resetTerminalFontSize() {
	sh.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.TerminalFont.Size = config.DefaultSettings().TerminalFont.Size
	})
}

func (sh *Shell) setTerminalFontWeight(weight int) {
	if weight < 100 {
		weight = config.DefaultFontWeight
	}
	weight = min(weight, 900)
	sh.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.TerminalFont.Weight = weight
	})
}

func (sh *Shell) adjustTerminalLineHeight(delta float32) {
	sh.mutateFontTokens(func(st *config.Settings, cur kit.Tokens) {
		lh := cur.TerminalFont.LineHeight
		if lh <= 0 {
			lh = config.DefaultTerminalLineHeight
		}
		next := float32(math.Round(float64(lh+delta)*10) / 10)
		st.TerminalFont.LineHeight = min(max(next, float32(0.9)), float32(2.5))
	})
}

func (sh *Shell) resetTerminalLineHeight() {
	sh.mutateFontTokens(func(st *config.Settings, _ kit.Tokens) {
		st.TerminalFont.LineHeight = config.DefaultTerminalLineHeight
	})
}

func (sh *Shell) setInputPosition(pos config.InputPosition) {
	pos = validOrDefault(pos, config.InputPositionBottom)
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.InputPosition = pos
	})
}

func (sh *Shell) toggleDimInactivePanes() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.DimInactivePanes = config.BoolPtr(!s.DimInactivePanesEnabled())
	})
}

func (sh *Shell) toggleFocusFollowsMouse() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.FocusFollowsMouse = !s.FocusFollowsMouse
	})
}

func (sh *Shell) setMinimumContrast(ratio float32) {
	if ratio < 0 || ratio > 21 {
		ratio = 0
	}
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.MinimumContrast = ratio
	})
}

func (sh *Shell) toggleTerminalFontLigatures() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.TerminalFontLigatures = config.BoolPtr(!s.TerminalFontLigaturesEnabled())
	})
}

func (sh *Shell) setCursorType(style config.CursorStyle) {
	style = validOrDefault(style, config.CursorBlock)
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.CursorType = style
	})
}

func (sh *Shell) toggleCursorBlink() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.CursorBlink = config.BoolPtr(!s.CursorBlinkEnabled())
	})
}

func (sh *Shell) toggleShowTabIndicators() {
	sh.mutateSettings(func(s *config.Settings) {
		s.ShowTabIndicators = config.BoolPtr(!s.ShowTabIndicatorsEnabled())
	})
	sh.bumpTabs()
}

func (sh *Shell) setTabClosePosition(pos config.TabClosePosition) {
	pos = validOrDefault(pos, config.TabCloseRight)
	sh.mutateSettings(func(s *config.Settings) {
		s.TabClosePosition = pos
	})
	sh.bumpTabs()
}

func (sh *Shell) setNewTabPlacement(placement config.NewTabPlacement) {
	placement = validOrDefault(placement, config.NewTabAfterAll)
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.NewTabPlacement = placement
	})
}

func (sh *Shell) setTerminalPadding(pad int) {
	pad = min(max(pad, 0), 24)
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.TerminalPadding = config.IntPtr(pad)
	})
}

func (sh *Shell) toggleOpenFilesExternally() {
	sh.mutateSettings(func(s *config.Settings) {
		s.OpenFilesExternally = !s.OpenFilesExternally
	})
}

func (sh *Shell) setEditorLineNumbers(mode config.EditorLineNumbers) {
	mode = validOrDefault(mode, config.LineNumbersAbsolute)
	sh.mutateSettings(func(s *config.Settings) {
		s.EditorLineNumbers = mode
	})
	if sh.wb != nil && sh.wb.previewState != nil {
		sh.wb.previewState.SetLineNumbers(mapEditorLineNumbers(mode))
	}
}

func (sh *Shell) togglePreviewWordWrap() {
	st := sh.mutateSettings(func(s *config.Settings) {
		s.PreviewWordWrap = !s.PreviewWordWrap
	})
	if sh.wb != nil && sh.wb.previewState != nil {
		sh.wb.previewState.SetWordWrap(st.PreviewWordWrap)
	}
}

func (sh *Shell) toggleReviewWordWrap() {
	st := sh.mutateSettings(func(s *config.Settings) {
		s.ReviewWordWrap = !s.ReviewWordWrap
	})
	if sh.wb != nil && sh.wb.reviewState != nil {
		sh.wb.reviewState.SetWrapLines(st.ReviewWordWrap)
	}
}

func (sh *Shell) setReviewDiffLayout(layout config.DiffLayout) {
	layout = validOrDefault(layout, config.DiffLayoutUnified)
	sh.mutateSettings(func(s *config.Settings) {
		s.ReviewDiffLayout = layout
	})
	if sh.wb != nil && sh.wb.reviewState != nil {
		sh.wb.reviewState.SetDiffLayout(mapReviewDiffLayout(layout))
	}
}

func (sh *Shell) setAutoCollapseDiffLines(lines int) {
	lines = min(max(lines, 0), 10000)
	sh.mutateSettings(func(s *config.Settings) {
		s.AutoCollapseDiffLines = config.IntPtr(lines)
	})
	if sh.wb != nil && sh.wb.reviewState != nil {
		sh.wb.reviewState.SetAutoCollapseLines(lines)
	}
}

func (sh *Shell) toggleRestoreSessionOnStartup() {
	sh.mutateSettings(func(s *config.Settings) {
		s.RestoreSessionOnStartup = config.BoolPtr(!s.RestoreSessionEnabled())
	})
}

func (sh *Shell) adjustScrollMultiplier(delta float32) {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		next := float32(math.Round(float64(s.EffectiveScrollMultiplier()+delta)*2) / 2)
		s.ScrollMultiplier = min(max(next, float32(1.0)), float32(10.0))
	})
}

func (sh *Shell) setScrollbackMiB(mib int) {
	mib = min(max(mib, 1), 16)
	sh.mutateSettings(func(s *config.Settings) {
		s.ScrollbackMiB = mib
	})
	if sh.workspace != nil {
		sh.workspace.SetDefaultScrollbackBytes(mib << 20)
	}
}

func (sh *Shell) setStartupShell(shellName string) {
	sh.mutateSettings(func(s *config.Settings) {
		s.StartupShell = strings.TrimSpace(shellName)
	})
}

func (sh *Shell) applyCustomShellPath(path string) {
	trimmed := strings.TrimSpace(path)
	sh.mutateSettings(func(s *config.Settings) {
		s.StartupShell = "custom"
		s.CustomShellPath = trimmed
	})
}

func (sh *Shell) setWorkingDirMode(mode config.WorkingDirMode) {
	mode = validOrDefault(mode, config.WorkingDirPrevious)
	sh.mutateSettings(func(s *config.Settings) {
		s.WorkingDirMode = mode
	})
}

func (sh *Shell) applyCustomWorkingDir(dir string) {
	trimmed := strings.TrimSpace(dir)
	sh.mutateSettings(func(s *config.Settings) {
		s.WorkingDirMode = config.WorkingDirCustom
		s.CustomWorkingDir = trimmed
	})
}

func (sh *Shell) toggleUndoCloseEnabled() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.UndoCloseEnabled = config.BoolPtr(!s.UndoCloseTabEnabled())
	})
}

func (sh *Shell) adjustUndoCloseMax(delta int) {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.UndoCloseMax = min(max(s.EffectiveUndoCloseMax()+delta, 1), 50)
	})
}

func (sh *Shell) toggleOptionAsAlt() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.OptionAsAlt = !s.OptionAsAlt
	})
}

func (sh *Shell) toggleMiddleClickPaste() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.MiddleClickPaste = config.BoolPtr(!s.MiddleClickPasteEnabled())
	})
}

func (sh *Shell) setRightClickAction(action config.RightClickAction) {
	action = validOrDefault(action, config.RightClickContextMenu)
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.RightClickAction = action
	})
}

func (sh *Shell) toggleCopyOnSelect() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.CopyOnSelect = config.BoolPtr(!s.CopyOnSelectEnabled())
	})
}

func (sh *Shell) setClipboardPolicy(policy config.ClipboardPolicy) {
	policy = validOrDefault(policy, config.ClipboardWriteOnly)
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.ClipboardPolicy = policy
	})
}

func (sh *Shell) toggleShowExitMessage() {
	sh.mutateWorkspaceSettings(func(s *config.Settings) {
		s.ShowExitMessage = !s.ShowExitMessage
	})
}

// UpdateKeybinding saves a normalized user keybinding override for action
// (or unbinds it when chord is empty / "-"), updating the live Keymap immediately.
func (sh *Shell) UpdateKeybinding(action, rawChord string) error {
	action = strings.TrimSpace(action)
	if action == "" {
		return fmt.Errorf("empty action")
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

// ResetKeybinding removes any user override for action, restoring its OS default.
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

// ResetAllKeybindings clears all user keybinding overrides back to OS defaults.
func (sh *Shell) ResetAllKeybindings() {
	_ = sh.replaceKeybindings(func([]config.Keybinding) []config.Keybinding {
		return nil
	})
}

func (sh *Shell) toggleSecretRedaction() {
	sh.mutateSanitizerSettings(func(s *config.Settings) {
		s.SecretRedactionEnabled = config.BoolPtr(!s.SecretRedactionOn())
	})
}

func (sh *Shell) addCustomSecretPattern(name, pattern string) error {
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return fmt.Errorf("pattern cannot be empty")
	}
	if _, err := regexp.Compile(pat); err != nil {
		return err
	}
	label := strings.TrimSpace(name)
	if label == "" {
		label = pat
	}
	sh.mutateSanitizerSettings(func(s *config.Settings) {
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

func (sh *Shell) removeCustomSecretPattern(idx int) {
	sh.mutateSanitizerSettings(func(s *config.Settings) {
		if idx < 0 || idx >= len(s.CustomSecretPatterns) {
			return
		}
		s.CustomSecretPatterns = append(
			s.CustomSecretPatterns[:idx],
			s.CustomSecretPatterns[idx+1:]...,
		)
	})
}

func (sh *Shell) addRecommendedSecretPatterns() {
	sh.mutateSanitizerSettings(func(s *config.Settings) {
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

func (sh *Shell) copyVersionToClipboard() {
	ver := strings.TrimSpace(sh.cfg.AppVersion)
	if ver == "" {
		ver = "1.0.0-dev"
	}
	sh.copyToClipboard(ver)
	sh.settingsState.AboutCopied.Set(true)
}

func (sh *Shell) setGraphicsBackend(backend config.GraphicsBackend) {
	backend = validOrDefault(backend, config.GraphicsBackendAuto)
	sh.settingsState.GraphicsChanged.Set(true)
	sh.mutateSettings(func(s *config.Settings) {
		s.GraphicsBackend = backend
	})
}

func (sh *Shell) togglePreferLowPowerGPU() {
	sh.settingsState.GraphicsChanged.Set(true)
	sh.mutateSettings(func(s *config.Settings) {
		s.PreferLowPowerGPU = config.BoolPtr(!s.PreferLowPowerGPUEnabled())
	})
}

func (sh *Shell) setChatDefaultAgent(agent string) {
	clean := strings.TrimSpace(agent)
	sh.mutateChatSettings(func(s *config.Settings) {
		s.ChatDefaultAgent = clean
	})
}

func (sh *Shell) toggleChatQueueFollowUps() {
	sh.mutateChatSettings(func(s *config.Settings) {
		s.ChatQueueFollowUps = config.BoolPtr(!s.ChatQueueFollowUpsEnabled())
	})
}

func (sh *Shell) setChatContentWidth(width string) {
	switch strings.TrimSpace(width) {
	case config.ChatContentWidthDefault, config.ChatContentWidthWide, config.ChatContentWidthFull:
	default:
		width = config.ChatContentWidthDefault
	}
	sh.mutateChatSettings(func(s *config.Settings) {
		s.ChatContentWidth = width
	})
}

func (sh *Shell) adjustChatFontScale(delta int) {
	sh.mutateChatSettings(func(s *config.Settings) {
		cur := s.EffectiveChatFontScale()
		s.ChatFontScale = chatui.ClampFontScale(cur + delta)
	})
}

func (sh *Shell) toggleBotsEnabled() {
	_ = sh.SetBotsEnabled(!sh.BotsEnabled())
}

func (sh *Shell) toggleBotsKeepDaemonAlive() {
	st := sh.mutateSettings(func(s *config.Settings) {
		s.BotsKeepDaemonAlive = !s.BotsKeepDaemonAlive
	})
	if sh.wb != nil && sh.wb.ade != nil {
		sh.wb.ade.SetBotsKeepDaemonAlive(st.BotsKeepDaemonAlive)
	}
}

func (sh *Shell) toggleBotsAutoApproveUIActions() {
	sh.mutateSettings(func(s *config.Settings) {
		s.BotsAutoApproveUIActions = !s.BotsAutoApproveUIActions
	})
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
