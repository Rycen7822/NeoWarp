package settings

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/egoist/mygo/ui"
)

// TabID is the synthetic titlebar tab identifier used for the Settings view.
const TabID = "__settings__"

// Section identifies a top-level navigation category in the Settings view.
type Section string

const (
	SectionAppearance  Section = "appearance"
	SectionCode        Section = "code"
	SectionFeatures    Section = "features"
	SectionKeybindings Section = "keybindings"
	SectionADE         Section = "ade"
	SectionPrivacy     Section = "privacy"
	SectionAbout       Section = "about"
)

// RecommendedSecretPatterns lists built-in regex templates offered in Privacy settings.
var RecommendedSecretPatterns = []config.SecretPattern{
	{Name: "AWS Access Key", Pattern: `AKIA[0-9A-Z]{16}`},
	{Name: "GitHub Token", Pattern: `gh[pousr]_[A-Za-z0-9_]{36,}`},
	{Name: "OpenAI API Key", Pattern: `sk-[A-Za-z0-9_-]{20,}`},
	{Name: "Private Key PEM", Pattern: `-----BEGIN [A-Z ]*PRIVATE KEY-----`},
}

// State holds the reactive UI signals and scroll state for the Settings page.
type State struct {
	Open                *ui.Signal[bool]
	Active              *ui.Signal[bool]
	Section             *ui.Signal[Section]
	Search              *ui.Signal[string]
	CodeExpanded        *ui.Signal[bool]
	KBSearch            *ui.Signal[string]
	KBEditAction        *ui.Signal[string]
	KBEditInput         *ui.Signal[string]
	KBEditErr           *ui.Signal[string]
	ThemePathInput      *ui.Signal[string]
	ThemeErr            *ui.Signal[string]
	CustomShellInput    *ui.Signal[string]
	CustomCWDInput      *ui.Signal[string]
	SecretNameInput     *ui.Signal[string]
	SecretPatternInput  *ui.Signal[string]
	SecretErr           *ui.Signal[string]
	AboutCopied         *ui.Signal[bool]
	SelfControlFeedback *ui.Signal[i18n.Key]
	ShowAllTermFonts    *ui.Signal[bool]
	GraphicsChanged     *ui.Signal[bool]
	Scroll              *ui.ScrollState
}

// NewState initializes a fresh Settings UI state seeded from initial settings.
func NewState(initial config.Settings) *State {
	return &State{
		Open:                ui.NewSignal(false),
		Active:              ui.NewSignal(false),
		Section:             ui.NewSignal(SectionAppearance),
		Search:              ui.NewSignal(""),
		CodeExpanded:        ui.NewSignal(true),
		KBSearch:            ui.NewSignal(""),
		KBEditAction:        ui.NewSignal(""),
		KBEditInput:         ui.NewSignal(""),
		KBEditErr:           ui.NewSignal(""),
		ThemePathInput:      ui.NewSignal(initial.Theme.CustomPath),
		ThemeErr:            ui.NewSignal(""),
		CustomShellInput:    ui.NewSignal(initial.CustomShellPath),
		CustomCWDInput:      ui.NewSignal(initial.CustomWorkingDir),
		SecretNameInput:     ui.NewSignal(""),
		SecretPatternInput:  ui.NewSignal(""),
		SecretErr:           ui.NewSignal(""),
		AboutCopied:         ui.NewSignal(false),
		SelfControlFeedback: ui.NewSignal(i18n.Key("")),
		ShowAllTermFonts:    ui.NewSignal(false),
		GraphicsChanged:     ui.NewSignal(false),
		Scroll:              ui.NewScrollState(),
	}
}

// IsOpen reports whether the Settings tab is currently open (non-reactive).
func (st *State) IsOpen() bool {
	return st != nil && st.Open.Peek()
}

// IsActive reports whether the Settings tab is open and active (non-reactive).
func (st *State) IsActive() bool {
	return st != nil && st.Open.Peek() && st.Active.Peek()
}

// IsVisible reports whether the Settings tab is open and active (reactive).
func (st *State) IsVisible() bool {
	return st != nil && st.Open.Get() && st.Active.Get()
}

// SelectSection switches the active Settings section and resets scroll position.
func (st *State) SelectSection(sec Section) {
	if st == nil || st.Section.Peek() == sec {
		return
	}
	if st.Scroll != nil {
		st.Scroll.ScrollTo(0, 0)
	}
	st.Section.Set(sec)
}

// Snapshot carries a consistent read-only snapshot of live settings and resolved
// theme/font/keymap state for rendering the Settings view.
type Snapshot struct {
	Settings     config.Settings
	ThemeID      string
	ThemeName    string
	UIFont       config.FontSpec
	TerminalFont config.FontSpec
	Keymap       *config.Keymap
}

// ADEDiagnosticsSummary summarizes live ADE overhead shown in ADE & Plugins settings.
type ADEDiagnosticsSummary struct {
	BasicModeClean    bool
	OptionalProcesses int
	ActiveRuntimeRefs int
}

// AboutInfo describes build and runtime metadata shown in About settings.
type AboutInfo struct {
	AppVersion     string
	MyGoVersion    string
	AutomationMode string
}

// Host bridges the Settings view to the desktop shell's persisted configuration,
// theme/font tokens, keymap, workspace preferences, and optional ADE modules.
type Host interface {
	Translator() *i18n.Translator
	Snapshot() Snapshot
	OpenSettingsFile()
	CloseSettings()

	SetLocale(loc config.Locale)
	ToggleSyncThemeWithOS()
	SetLightTheme(ref config.ThemeRef)
	SetDarkTheme(ref config.ThemeRef)
	SetTheme(ref config.ThemeRef) error
	ApplyCustomThemePath(rawPath string) error

	ToggleConfirmBeforeClosing()
	ToggleOpenWindowsAtCustomSize()
	AdjustCustomWindowCols(delta int)
	AdjustCustomWindowRows(delta int)
	AdjustWindowOpacity(delta int)
	SetWindowOpacity(next int)
	SetUIZoomPercent(percent int)
	ResetUIZoom()
	SetMotionMode(mode config.MotionMode)

	SetInputMode(mode config.InputMode)
	SetInputPosition(pos config.InputPosition)
	ToggleDimInactivePanes()
	ToggleFocusFollowsMouse()

	AvailableFontFamilies(monospacedOnly bool) []string
	SetUIFontFamily(family string)
	AdjustUIFontSize(delta float32)
	SetTerminalFontFamily(family string)
	SetTerminalFontWeight(weight int)
	AdjustTerminalFontSize(delta float32)
	ResetTerminalFontSize()
	AdjustTerminalLineHeight(delta float32)
	ResetTerminalLineHeight()
	SetMinimumContrast(ratio float32)
	ToggleTerminalFontLigatures()
	SetCursorType(style config.CursorStyle)
	ToggleCursorBlink()
	ToggleShowTabIndicators()
	SetTabClosePosition(pos config.TabClosePosition)
	SetNewTabPlacement(placement config.NewTabPlacement)
	SetTerminalPadding(pad int)

	ToggleOpenFilesExternally()
	SetEditorLineNumbers(mode config.EditorLineNumbers)
	TogglePreviewWordWrap()
	ToggleReviewWordWrap()
	SetReviewDiffLayout(layout config.DiffLayout)
	SetAutoCollapseDiffLines(lines int)

	ToggleRestoreSessionOnStartup()
	AdjustScrollMultiplier(delta float32)
	SetScrollbackMiB(mib int)
	SetStartupShell(shellName string)
	ApplyCustomShellPath(path string)
	SetWorkingDirMode(mode config.WorkingDirMode)
	ApplyCustomWorkingDir(dir string)
	ToggleUndoCloseEnabled()
	AdjustUndoCloseMax(delta int)
	ToggleShellIntegration()
	ToggleOptionAsAlt()
	ToggleMiddleClickPaste()
	SetRightClickAction(action config.RightClickAction)
	ToggleCopyOnSelect()
	SetClipboardPolicy(policy config.ClipboardPolicy)
	ToggleShowExitMessage()
	SetGraphicsBackend(backend config.GraphicsBackend)
	TogglePreferLowPowerGPU()

	UpdateKeybinding(action, rawChord string) error
	ResetKeybinding(action string)
	ResetAllKeybindings()

	SetChatDefaultAgent(agent string)
	ToggleChatQueueFollowUps()
	SetChatContentWidth(width string)
	AdjustChatFontScale(delta int)
	ToggleBotsEnabled()
	ToggleBotsKeepDaemonAlive()
	ToggleBotsAutoApproveUIActions()
	ToggleAgentSelfControlPlugin()
	ToggleAgentSelfControlExternalClients()
	CopyAgentSelfControlConfig()
	ResetAgentSelfControlToken()
	ADEDiagnostics() ADEDiagnosticsSummary
	DeactivateAllOptional()
	OpenDeclarativePane()
	OpenApprovalsPane()
	OpenResearchWorkbench()

	ToggleSecretRedaction()
	AddCustomSecretPattern(name, pattern string) error
	RemoveCustomSecretPattern(idx int)
	AddRecommendedSecretPatterns()

	About() AboutInfo
	CopyVersion()
}

// ClampWindowOpacity bounds a window opacity percentage to [50, 100].
func ClampWindowOpacity(v int) int {
	return min(max(v, 50), 100)
}

// BuildExternalURLOpenSpec validates rawURL as a control-free HTTPS URL and
// returns a safe OS launcher spec.
func BuildExternalURLOpenSpec(goos, rawURL string) (procutil.OpenSpec, error) {
	for _, r := range rawURL {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return procutil.OpenSpec{}, fmt.Errorf("invalid external URL: contains control character")
		}
	}
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return procutil.OpenSpec{}, fmt.Errorf("invalid external URL: %w", err)
	}
	if parsed.Scheme != "https" || parsed.Host == "" || parsed.Hostname() == "" {
		return procutil.OpenSpec{}, fmt.Errorf("invalid external URL: requires https scheme and host")
	}
	return procutil.BuildOpenSpec(goos, parsed.String())
}

// OpenExternalURL opens a validated HTTPS URL in the host OS default browser.
func OpenExternalURL(rawURL string) {
	spec, err := BuildExternalURLOpenSpec("", rawURL)
	if err != nil {
		return
	}
	_ = procutil.ExecuteOpen(context.Background(), spec)
}
