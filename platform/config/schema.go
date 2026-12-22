// Package config defines the versioned local JSON settings schema and atomic
// persistence interface for NeoWarp desktop mode.
package config

import (
	"context"
	"errors"
	"math"
	"runtime"
	"strings"
)

const (
	// SchemaVersion is the current version of the local JSON settings schema.
	SchemaVersion = 1

	DefaultThemeID = "windows_terminal_campbell"
	// DefaultLightThemeID is the default light theme identifier for OS sync.
	DefaultLightThemeID = "light"

	DefaultUIFontSize              float32 = 15.0
	DefaultFontWeight                      = 400
	DefaultTerminalFontFamily              = "Hack"
	DefaultTerminalFontSizeWindows float32 = 16.0
	DefaultTerminalFontSizeUnix    float32 = 13.0
	DefaultTerminalLineHeight      float32 = 1.2
	DefaultWindowWidth                     = 1280
	DefaultWindowHeight                    = 800
	DefaultCustomWindowCols                = 120
	DefaultCustomWindowRows                = 40
	DefaultSidebarWidth                    = 400
	DefaultWindowOpacity                   = 100
	DefaultUIZoom                          = 100
	DefaultTerminalPadding                 = 6
	DefaultScrollMultiplier        float32 = 3.0
	DefaultScrollbackMiB                   = 4
	DefaultUndoCloseMax                    = 20
	DefaultAutoCollapseDiffLines           = 1000
	ChatContentWidthDefault                = "default"
	ChatContentWidthWide                   = "wide"
	ChatContentWidthFull                   = "full"
	DefaultChatFontScale                   = 100
	MinChatFontScale                       = 85
	MaxChatFontScale                       = 130
)

// InputMode selects between Warp's bottom prompt+editor dock and classic inline Shell (PS1).
type InputMode string

const (
	InputModeWarp  InputMode = "warp"
	InputModeShell InputMode = "shell"
)

func (m InputMode) Valid() bool {
	return m == InputModeWarp || m == InputModeShell
}

// InputPosition controls where the Warp input dock sits in a terminal pane.
type InputPosition string

const (
	InputPositionBottom InputPosition = "bottom"
	InputPositionTop    InputPosition = "top"
)

func (p InputPosition) Valid() bool {
	return p == InputPositionBottom || p == InputPositionTop
}

// MotionMode controls in-app UI motion preference over the OS setting.
type MotionMode string

const (
	MotionModeSystem  MotionMode = "system"
	MotionModeFull    MotionMode = "full"
	MotionModeReduced MotionMode = "reduced"
)

func (m MotionMode) Valid() bool {
	return m == MotionModeSystem || m == MotionModeFull || m == MotionModeReduced
}

// CursorStyle selects the terminal cursor shape.
type CursorStyle string

const (
	CursorBlock     CursorStyle = "block"
	CursorBar       CursorStyle = "bar"
	CursorUnderline CursorStyle = "underline"
)

func (c CursorStyle) Valid() bool {
	return c == CursorBlock || c == CursorBar || c == CursorUnderline
}

// TabClosePosition selects which side of a tab renders the close button.
type TabClosePosition string

const (
	TabCloseRight TabClosePosition = "right"
	TabCloseLeft  TabClosePosition = "left"
)

func (p TabClosePosition) Valid() bool {
	return p == TabCloseRight || p == TabCloseLeft
}

// NewTabPlacement controls where newly opened tabs are inserted in the tab strip.
type NewTabPlacement string

const (
	NewTabAfterAll     NewTabPlacement = "after_all"
	NewTabAfterCurrent NewTabPlacement = "after_current"
)

func (p NewTabPlacement) Valid() bool {
	return p == NewTabAfterAll || p == NewTabAfterCurrent
}

// EditorLineNumbers selects the line-number gutter mode for the code preview editor.
type EditorLineNumbers string

const (
	LineNumbersAbsolute EditorLineNumbers = "absolute"
	LineNumbersRelative EditorLineNumbers = "relative"
	LineNumbersOff      EditorLineNumbers = "off"
)

func (m EditorLineNumbers) Valid() bool {
	return m == LineNumbersAbsolute || m == LineNumbersRelative || m == LineNumbersOff
}

// DiffLayout selects the default diff presentation in Git Review.
type DiffLayout string

const (
	DiffLayoutUnified DiffLayout = "unified"
	DiffLayoutSplit   DiffLayout = "split"
)

func (l DiffLayout) Valid() bool {
	return l == DiffLayoutUnified || l == DiffLayoutSplit
}

// WorkingDirMode selects the starting directory policy for newly opened sessions.
type WorkingDirMode string

const (
	WorkingDirPrevious WorkingDirMode = "previous"
	WorkingDirHome     WorkingDirMode = "home"
	WorkingDirCustom   WorkingDirMode = "custom"
)

func (m WorkingDirMode) Valid() bool {
	return m == WorkingDirPrevious || m == WorkingDirHome || m == WorkingDirCustom
}

// RightClickAction selects what a bare secondary click does in a terminal pane.
type RightClickAction string

const (
	RightClickContextMenu RightClickAction = "context_menu"
	RightClickPaste       RightClickAction = "paste"
	RightClickCopyOrPaste RightClickAction = "copy_or_paste"
	RightClickCopy        RightClickAction = "copy"
)

func (a RightClickAction) Valid() bool {
	return a == RightClickContextMenu || a == RightClickPaste ||
		a == RightClickCopyOrPaste || a == RightClickCopy
}

// ClipboardPolicy controls terminal program access to the OS clipboard via OSC 52.
type ClipboardPolicy string

const (
	ClipboardWriteOnly ClipboardPolicy = "write_only"
	ClipboardDeny      ClipboardPolicy = "deny"
	ClipboardReadWrite ClipboardPolicy = "read_write"
)

func (p ClipboardPolicy) Valid() bool {
	return p == ClipboardWriteOnly || p == ClipboardDeny || p == ClipboardReadWrite
}

// GraphicsBackend selects the native window renderer backend.
type GraphicsBackend string

const (
	GraphicsBackendAuto          GraphicsBackend = "auto"
	GraphicsBackendD3D11         GraphicsBackend = "d3d11"
	GraphicsBackendD3D11LowPower GraphicsBackend = "d3d11_low_power"
	GraphicsBackendD3D11WARP     GraphicsBackend = "d3d11_warp"
	GraphicsBackendCPU           GraphicsBackend = "cpu"
)

func (b GraphicsBackend) Valid() bool {
	switch b {
	case GraphicsBackendAuto,
		GraphicsBackendD3D11,
		GraphicsBackendD3D11LowPower,
		GraphicsBackendD3D11WARP,
		GraphicsBackendCPU:
		return true
	default:
		return false
	}
}

// SecretPattern defines a user-supplied regex rule for diagnostic secret redaction.
type SecretPattern struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

// ErrUnsupportedSchemaVersion is returned when loading a settings file whose
// schema_version is newer than SchemaVersion or invalid.
var ErrUnsupportedSchemaVersion = errors.New("config: unsupported settings schema version")

// Locale selects the desktop UI display language.
type Locale string

const (
	LocaleEN   Locale = "en"
	LocaleZhCN Locale = "zh-CN"
)

func (l Locale) Valid() bool {
	return l == LocaleEN || l == LocaleZhCN
}

// FontSpec configures a font family, logical size in DIPs, CSS weight
// (100..900, 400 = Normal), and optional line-height multiplier.
type FontSpec struct {
	Family     string  `json:"family"`
	Size       float32 `json:"size"`
	Weight     int     `json:"weight,omitempty"`
	LineHeight float32 `json:"line_height,omitempty"`
}

// ThemeRef selects a built-in theme by ID or a custom pure-color theme file.
type ThemeRef struct {
	ID         string `json:"id"`
	CustomPath string `json:"custom_path,omitempty"`
}

// Keybinding maps a normalized key chord (e.g. "Ctrl+F", "Ctrl+Shift+P") to a
// desktop command action identifier.
type Keybinding struct {
	Action string `json:"action"`
	Chord  string `json:"chord"`
	When   string `json:"when,omitempty"`
}

// TabLayout persists minimal tab restoration metadata in local JSON.
type TabLayout struct {
	Title     string `json:"title,omitempty"`
	Host      string `json:"host,omitempty"`
	WSLDistro string `json:"wsl_distro,omitempty"`
	Shell     string `json:"shell,omitempty"`
	CWD       string `json:"cwd,omitempty"`
}

// WindowLayout persists window bounds, shared sidebar width, and open tabs.
type WindowLayout struct {
	X            int         `json:"x,omitempty"`
	Y            int         `json:"y,omitempty"`
	Width        int         `json:"width"`
	Height       int         `json:"height"`
	Maximized    bool        `json:"maximized,omitempty"`
	SidebarOpen  bool        `json:"sidebar_open,omitempty"`
	SidebarWidth int         `json:"sidebar_width"`
	ActiveTab    int         `json:"active_tab,omitempty"`
	Tabs         []TabLayout `json:"tabs,omitempty"`
}

// Settings is the root versioned local JSON configuration document for NeoWarp.
// UIFont and TerminalFont are strictly independent.
type Settings struct {
	SchemaVersion                   int               `json:"schema_version"`
	Locale                          Locale            `json:"locale"`
	Theme                           ThemeRef          `json:"theme"`
	LightTheme                      ThemeRef          `json:"light_theme,omitempty"`
	DarkTheme                       ThemeRef          `json:"dark_theme,omitempty"`
	UIFont                          FontSpec          `json:"ui_font"`
	TerminalFont                    FontSpec          `json:"terminal_font"`
	InputMode                       InputMode         `json:"input_mode,omitempty"`
	InputPosition                   InputPosition     `json:"input_position,omitempty"`
	SyncThemeWithOS                 bool              `json:"sync_theme_with_os,omitempty"`
	ConfirmBeforeClosing            bool              `json:"confirm_before_closing,omitempty"`
	OpenWindowsAtCustomSize         bool              `json:"open_windows_at_custom_size,omitempty"`
	CustomWindowCols                int               `json:"custom_window_cols,omitempty"`
	CustomWindowRows                int               `json:"custom_window_rows,omitempty"`
	ShellIntegration                *bool             `json:"shell_integration,omitempty"`
	WindowOpacity                   int               `json:"window_opacity,omitempty"`
	UIZoom                          int               `json:"ui_zoom,omitempty"`
	MotionMode                      MotionMode        `json:"motion_mode,omitempty"`
	DimInactivePanes                *bool             `json:"dim_inactive_panes,omitempty"`
	FocusFollowsMouse               bool              `json:"focus_follows_mouse,omitempty"`
	MinimumContrast                 float32           `json:"minimum_contrast,omitempty"`
	TerminalFontLigatures           *bool             `json:"terminal_font_ligatures,omitempty"`
	CursorType                      CursorStyle       `json:"cursor_type,omitempty"`
	CursorBlink                     *bool             `json:"cursor_blink,omitempty"`
	ShowTabIndicators               *bool             `json:"show_tab_indicators,omitempty"`
	TabClosePosition                TabClosePosition  `json:"tab_close_position,omitempty"`
	NewTabPlacement                 NewTabPlacement   `json:"new_tab_placement,omitempty"`
	TerminalPadding                 *int              `json:"terminal_padding,omitempty"`
	OpenFilesExternally             bool              `json:"open_files_externally,omitempty"`
	EditorLineNumbers               EditorLineNumbers `json:"editor_line_numbers,omitempty"`
	PreviewWordWrap                 bool              `json:"preview_word_wrap,omitempty"`
	ReviewWordWrap                  bool              `json:"review_word_wrap,omitempty"`
	ReviewDiffLayout                DiffLayout        `json:"review_diff_layout,omitempty"`
	AutoCollapseDiffLines           *int              `json:"auto_collapse_diff_lines,omitempty"`
	RestoreSessionOnStartup         *bool             `json:"restore_session_on_startup,omitempty"`
	ScrollMultiplier                float32           `json:"scroll_multiplier,omitempty"`
	ScrollbackMiB                   int               `json:"scrollback_mib,omitempty"`
	StartupShell                    string            `json:"startup_shell,omitempty"`
	CustomShellPath                 string            `json:"custom_shell_path,omitempty"`
	WorkingDirMode                  WorkingDirMode    `json:"working_dir_mode,omitempty"`
	CustomWorkingDir                string            `json:"custom_working_dir,omitempty"`
	UndoCloseEnabled                *bool             `json:"undo_close_enabled,omitempty"`
	UndoCloseMax                    int               `json:"undo_close_max,omitempty"`
	OptionAsAlt                     bool              `json:"option_as_alt,omitempty"`
	MiddleClickPaste                *bool             `json:"middle_click_paste,omitempty"`
	RightClickAction                RightClickAction  `json:"right_click_action,omitempty"`
	CopyOnSelect                    *bool             `json:"copy_on_select,omitempty"`
	ClipboardPolicy                 ClipboardPolicy   `json:"clipboard_policy,omitempty"`
	ShowExitMessage                 bool              `json:"show_exit_message,omitempty"`
	GraphicsBackend                 GraphicsBackend   `json:"graphics_backend,omitempty"`
	PreferLowPowerGPU               *bool             `json:"prefer_low_power_gpu,omitempty"`
	SecretRedactionEnabled          *bool             `json:"secret_redaction_enabled,omitempty"`
	CustomSecretPatterns            []SecretPattern   `json:"custom_secret_patterns,omitempty"`
	ChatDefaultAgent                string            `json:"chat_default_agent,omitempty"`
	ChatQueueFollowUps              *bool             `json:"chat_queue_follow_ups,omitempty"`
	ChatContentWidth                string            `json:"chat_content_width,omitempty"`
	ChatFontScale                   int               `json:"chat_font_scale,omitempty"`
	BotsEnabled                     bool              `json:"bots_enabled,omitempty"`
	BotsKeepDaemonAlive             bool              `json:"bots_keep_daemon_alive,omitempty"`
	BotsAutoApproveUIActions        bool              `json:"bots_auto_approve_ui_actions,omitempty"`
	AgentSelfControlPluginEnabled   bool              `json:"agent_self_control_plugin_enabled,omitempty"`
	AgentSelfControlExternalClients bool              `json:"agent_self_control_external_clients,omitempty"`
	Keybindings                     []Keybinding      `json:"keybindings,omitempty"`
	Layout                          WindowLayout      `json:"layout"`
}

func boolOrDefault(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

func intInRange(v, minVal, maxVal, def int) int {
	if v < minVal || v > maxVal {
		return def
	}
	return v
}

func clampIntPtr(v *int, minVal, maxVal, def int) int {
	if v == nil {
		return def
	}
	return min(max(*v, minVal), maxVal)
}

func BoolPtr(v bool) *bool { return &v }

func IntPtr(v int) *int { return &v }

// EffectiveInputMode returns InputModeWarp unless InputModeShell is explicitly set.
func (s Settings) EffectiveInputMode() InputMode {
	if s.InputMode == InputModeShell {
		return InputModeShell
	}
	return InputModeWarp
}

// EffectiveInputPosition returns InputPositionBottom unless InputPositionTop is set.
func (s Settings) EffectiveInputPosition() InputPosition {
	if s.InputPosition == InputPositionTop {
		return InputPositionTop
	}
	return InputPositionBottom
}

// EffectiveLightTheme returns the theme used when OS appearance is light.
func (s Settings) EffectiveLightTheme() ThemeRef {
	if s.LightTheme.ID != "" || s.LightTheme.CustomPath != "" {
		return s.LightTheme
	}
	return ThemeRef{ID: DefaultLightThemeID}
}

// EffectiveDarkTheme returns the theme used when OS appearance is dark.
func (s Settings) EffectiveDarkTheme() ThemeRef {
	if s.DarkTheme.ID != "" || s.DarkTheme.CustomPath != "" {
		return s.DarkTheme
	}
	return ThemeRef{ID: DefaultThemeID}
}

// ShellIntegrationEnabled reports whether OSC 7/133 shell bootstrap is enabled (default true).
func (s Settings) ShellIntegrationEnabled() bool {
	return boolOrDefault(s.ShellIntegration, true)
}

// DimInactivePanesEnabled reports whether unfocused split panes are dimmed (default true).
func (s Settings) DimInactivePanesEnabled() bool {
	return boolOrDefault(s.DimInactivePanes, true)
}

// CursorBlinkEnabled reports whether the terminal cursor blinks by default (default true).
func (s Settings) CursorBlinkEnabled() bool {
	return boolOrDefault(s.CursorBlink, true)
}

// TerminalFontLigaturesEnabled reports whether terminal programming ligatures are enabled (default false).
func (s Settings) TerminalFontLigaturesEnabled() bool {
	return boolOrDefault(s.TerminalFontLigatures, false)
}

// ShowTabIndicatorsEnabled reports whether tab status indicators are rendered (default true).
func (s Settings) ShowTabIndicatorsEnabled() bool {
	return boolOrDefault(s.ShowTabIndicators, true)
}

// RestoreSessionEnabled reports whether previous tabs are restored on startup (default true).
func (s Settings) RestoreSessionEnabled() bool {
	return boolOrDefault(s.RestoreSessionOnStartup, true)
}

// UndoCloseTabEnabled reports whether closed tabs are saved for reopening (default true).
func (s Settings) UndoCloseTabEnabled() bool {
	return boolOrDefault(s.UndoCloseEnabled, true)
}

// MiddleClickPasteEnabled reports whether middle-clicking pastes from the clipboard (default true).
func (s Settings) MiddleClickPasteEnabled() bool {
	return boolOrDefault(s.MiddleClickPaste, true)
}

// CopyOnSelectEnabled reports whether terminal text selection copies automatically (default true).
func (s Settings) CopyOnSelectEnabled() bool {
	return boolOrDefault(s.CopyOnSelect, true)
}

// SecretRedactionOn reports whether diagnostic secret redaction is enabled (default true).
func (s Settings) SecretRedactionOn() bool {
	return boolOrDefault(s.SecretRedactionEnabled, true)
}

// EffectiveCursorType returns the normalized terminal cursor shape (default block).
func (s Settings) EffectiveCursorType() CursorStyle {
	if s.CursorType.Valid() {
		return s.CursorType
	}
	return CursorBlock
}

// EffectiveTabClosePosition returns the tab close button placement (default right).
func (s Settings) EffectiveTabClosePosition() TabClosePosition {
	if s.TabClosePosition.Valid() {
		return s.TabClosePosition
	}
	return TabCloseRight
}

// EffectiveNewTabPlacement returns the new tab insertion position (default after_all).
func (s Settings) EffectiveNewTabPlacement() NewTabPlacement {
	if s.NewTabPlacement.Valid() {
		return s.NewTabPlacement
	}
	return NewTabAfterAll
}

// EffectiveTerminalPadding returns the uniform terminal viewport padding in DIPs (default 6).
func (s Settings) EffectiveTerminalPadding() int {
	return clampIntPtr(s.TerminalPadding, 0, 24, DefaultTerminalPadding)
}

// EffectiveEditorLineNumbers returns the code preview line-number mode (default absolute).
func (s Settings) EffectiveEditorLineNumbers() EditorLineNumbers {
	if s.EditorLineNumbers.Valid() {
		return s.EditorLineNumbers
	}
	return LineNumbersAbsolute
}

// EffectiveReviewDiffLayout returns the default Git Review diff layout (default unified).
func (s Settings) EffectiveReviewDiffLayout() DiffLayout {
	if s.ReviewDiffLayout.Valid() {
		return s.ReviewDiffLayout
	}
	return DiffLayoutUnified
}

// EffectiveAutoCollapseDiffLines returns the auto-collapse diff line threshold (default 1000).
func (s Settings) EffectiveAutoCollapseDiffLines() int {
	return clampIntPtr(s.AutoCollapseDiffLines, 0, 10000, DefaultAutoCollapseDiffLines)
}

func isNonFiniteFloat32(v float32) bool {
	f := float64(v)
	return math.IsNaN(f) || math.IsInf(f, 0)
}

// EffectiveScrollMultiplier returns the mouse wheel scroll multiplier (default 3.0).
func (s Settings) EffectiveScrollMultiplier() float32 {
	if isNonFiniteFloat32(s.ScrollMultiplier) || s.ScrollMultiplier < 1.0 || s.ScrollMultiplier > 10.0 {
		return DefaultScrollMultiplier
	}
	return s.ScrollMultiplier
}

// EffectiveScrollbackMiB returns the per-terminal scrollback cap in MiB (default 4).
func (s Settings) EffectiveScrollbackMiB() int {
	return intInRange(s.ScrollbackMiB, 1, 16, DefaultScrollbackMiB)
}

// EffectiveUndoCloseMax returns the bounded undo-close stack depth (default 20).
func (s Settings) EffectiveUndoCloseMax() int {
	return intInRange(s.UndoCloseMax, 1, 50, DefaultUndoCloseMax)
}

// EffectiveWorkingDirMode returns the new-session working directory mode (default previous).
func (s Settings) EffectiveWorkingDirMode() WorkingDirMode {
	if s.WorkingDirMode.Valid() {
		return s.WorkingDirMode
	}
	return WorkingDirPrevious
}

// EffectiveRightClickAction returns the terminal secondary-click action (default context_menu).
func (s Settings) EffectiveRightClickAction() RightClickAction {
	if s.RightClickAction.Valid() {
		return s.RightClickAction
	}
	return RightClickContextMenu
}

// EffectiveClipboardPolicy returns the OSC 52 clipboard access policy (default write_only).
func (s Settings) EffectiveClipboardPolicy() ClipboardPolicy {
	if s.ClipboardPolicy.Valid() {
		return s.ClipboardPolicy
	}
	return ClipboardWriteOnly
}

// EffectiveCustomWindowCols returns the custom startup column count (default 120).
func (s Settings) EffectiveCustomWindowCols() int {
	return intInRange(s.CustomWindowCols, 40, 300, DefaultCustomWindowCols)
}

// EffectiveCustomWindowRows returns the custom startup row count (default 40).
func (s Settings) EffectiveCustomWindowRows() int {
	return intInRange(s.CustomWindowRows, 15, 120, DefaultCustomWindowRows)
}

// EffectiveWindowOpacity returns the window opacity percentage (50..100, default 100).
func (s Settings) EffectiveWindowOpacity() int {
	return intInRange(s.WindowOpacity, 50, 100, DefaultWindowOpacity)
}

// EffectiveUIZoom returns the global UI zoom percentage (50..350, default 100).
func (s Settings) EffectiveUIZoom() int {
	return intInRange(s.UIZoom, 50, 350, DefaultUIZoom)
}

// UIZoomFactor returns the global UI zoom multiplier (default 1.0).
func (s Settings) UIZoomFactor() float32 {
	return float32(s.EffectiveUIZoom()) / 100.0
}

// EffectiveMotionMode returns the configured UI motion mode (default system).
func (s Settings) EffectiveMotionMode() MotionMode {
	if s.MotionMode.Valid() {
		return s.MotionMode
	}
	return MotionModeSystem
}

// EffectiveGraphicsBackend returns the configured graphics backend (default auto).
func (s Settings) EffectiveGraphicsBackend() GraphicsBackend {
	if s.GraphicsBackend.Valid() {
		return s.GraphicsBackend
	}
	return GraphicsBackendAuto
}

// PreferLowPowerGPUEnabled reports whether integrated/low-power GPU selection
// is preferred on multi-GPU systems (defaults to true on Windows/Linux).
func (s Settings) PreferLowPowerGPUEnabled() bool {
	def := runtime.GOOS == "windows" || runtime.GOOS == "linux"
	return boolOrDefault(s.PreferLowPowerGPU, def)
}

// EffectiveChatDefaultAgent returns the trimmed preferred structured CLI agent
// identifier, or empty string for automatic host detection.
func (s Settings) EffectiveChatDefaultAgent() string {
	return strings.TrimSpace(s.ChatDefaultAgent)
}

// ChatQueueFollowUpsEnabled reports whether Enter queues follow-up messages
// while a turn is active rather than steering immediately (default true).
func (s Settings) ChatQueueFollowUpsEnabled() bool {
	return boolOrDefault(s.ChatQueueFollowUps, true)
}

// EffectiveChatContentWidth returns the normalized chat viewport width preset
// ("default", "wide", or "full", defaulting to "default").
func (s Settings) EffectiveChatContentWidth() string {
	w := strings.TrimSpace(s.ChatContentWidth)
	switch w {
	case ChatContentWidthDefault, ChatContentWidthWide, ChatContentWidthFull:
		return w
	default:
		return ChatContentWidthDefault
	}
}

// EffectiveChatFontScale returns the chat font scale percentage clamped to
// 85..130, defaulting to 100 when unset or non-positive.
func (s Settings) EffectiveChatFontScale() int {
	if s.ChatFontScale <= 0 {
		return DefaultChatFontScale
	}
	return min(max(s.ChatFontScale, MinChatFontScale), MaxChatFontScale)
}

// EffectiveAgentSelfControlExternalClients reports whether external local
// clients may connect, which requires the Agent Self-Control plugin to be enabled.
func (s Settings) EffectiveAgentSelfControlExternalClients() bool {
	return s.AgentSelfControlPluginEnabled && s.AgentSelfControlExternalClients
}

// DefaultSettings returns a fresh v1 Settings value with Campbell theme,
// independent UI and terminal fonts, English locale, and native layout defaults.
func DefaultSettings() Settings {
	termSize := DefaultTerminalFontSizeUnix
	if runtime.GOOS == "windows" {
		termSize = DefaultTerminalFontSizeWindows
	}
	return Settings{
		SchemaVersion: SchemaVersion,
		Locale:        LocaleEN,
		Theme: ThemeRef{
			ID: DefaultThemeID,
		},
		UIFont: FontSpec{
			Family: "",
			Size:   DefaultUIFontSize,
			Weight: DefaultFontWeight,
		},
		TerminalFont: FontSpec{
			Family:     DefaultTerminalFontFamily,
			Size:       termSize,
			Weight:     DefaultFontWeight,
			LineHeight: DefaultTerminalLineHeight,
		},
		InputMode:     InputModeWarp,
		WindowOpacity: DefaultWindowOpacity,
		UIZoom:        DefaultUIZoom,
		Layout: WindowLayout{
			Width:        DefaultWindowWidth,
			Height:       DefaultWindowHeight,
			SidebarWidth: DefaultSidebarWidth,
		},
	}
}

// ConfigStore loads and atomically persists local JSON settings without
// touching SQLite or starting any background service.
type ConfigStore interface {
	Path() string
	Load(ctx context.Context) (Settings, error)
	Save(ctx context.Context, settings Settings) error
}
