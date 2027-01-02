// Package config defines the versioned local JSON settings schema and atomic persistence contract.
package config

import (
	"context"
	"errors"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const (
	SchemaVersion = 1

	DefaultThemeID      = "windows_terminal_campbell"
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
	ChatContentWidthMinPX                  = 700
	ChatContentWidthMaxPX                  = 960
	ChatContentWidthStepPX                 = 20
	ChatExpandHeightCompact                = "compact"
	ChatExpandHeightLarge                  = "large"
	ChatExpandHeightFull                   = "full"
	ChatStepsExpandMinPX                   = 220
	ChatStepsExpandDefaultPX               = 480
	ChatStepsExpandMaxPX                   = 800
	ChatStepsExpandStepPX                  = 20
	ChatThinkingExpandMinPX                = 320
	ChatThinkingExpandMaxPX                = 560
	ChatThinkingExpandStepPX               = 20
	ChatToolOutputExpandMinPX              = 256
	ChatToolOutputExpandDefaultPX          = 520
	ChatToolOutputExpandMaxPX              = 880
	ChatToolOutputExpandStepPX             = 24
	ChatInlineDiffExpandMinPX              = 288
	ChatInlineDiffExpandDefaultPX          = 560
	ChatInlineDiffExpandMaxPX              = 960
	ChatInlineDiffExpandStepPX             = 16
	DefaultChatFontScale                   = 100
	MinChatFontScale                       = 85
	MaxChatFontScale                       = 130
	DefaultLiveUIMinRefreshSec             = 1
	MinLiveUIMinRefreshSec                 = 1
	MaxLiveUIMinRefreshSec                 = 60
	DefaultLiveUIMaxPoints                 = 240
	MinLiveUIMaxPoints                     = 30
	MaxLiveUIMaxPoints                     = 1000
	DefaultLiveUIIdleSlowdownSec           = 30
	MinLiveUIIdleSlowdownSec               = 0
	MaxLiveUIIdleSlowdownSec               = 600
	FactorySafetyStrict                    = "strict"
	FactorySafetyBalanced                  = "balanced"
	FactorySafetyPermissive                = "permissive"
	DefaultFactoryMaxConcurrent            = 4
	MinFactoryMaxConcurrent                = 1
	MaxFactoryMaxConcurrent                = 64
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

type InputPosition string

const (
	InputPositionBottom InputPosition = "bottom"
	InputPositionTop    InputPosition = "top"
)

func (p InputPosition) Valid() bool {
	return p == InputPositionBottom || p == InputPositionTop
}

type MotionMode string

const (
	MotionModeSystem  MotionMode = "system"
	MotionModeFull    MotionMode = "full"
	MotionModeReduced MotionMode = "reduced"
)

func (m MotionMode) Valid() bool {
	return m == MotionModeSystem || m == MotionModeFull || m == MotionModeReduced
}

type CursorStyle string

const (
	CursorBlock     CursorStyle = "block"
	CursorBar       CursorStyle = "bar"
	CursorUnderline CursorStyle = "underline"
)

func (c CursorStyle) Valid() bool {
	return c == CursorBlock || c == CursorBar || c == CursorUnderline
}

type TabClosePosition string

const (
	TabCloseRight TabClosePosition = "right"
	TabCloseLeft  TabClosePosition = "left"
)

func (p TabClosePosition) Valid() bool {
	return p == TabCloseRight || p == TabCloseLeft
}

type NewTabPlacement string

const (
	NewTabAfterAll     NewTabPlacement = "after_all"
	NewTabAfterCurrent NewTabPlacement = "after_current"
)

func (p NewTabPlacement) Valid() bool {
	return p == NewTabAfterAll || p == NewTabAfterCurrent
}

type EditorLineNumbers string

const (
	LineNumbersAbsolute EditorLineNumbers = "absolute"
	LineNumbersRelative EditorLineNumbers = "relative"
	LineNumbersOff      EditorLineNumbers = "off"
)

func (m EditorLineNumbers) Valid() bool {
	return m == LineNumbersAbsolute || m == LineNumbersRelative || m == LineNumbersOff
}

type DiffLayout string

const (
	DiffLayoutUnified DiffLayout = "unified"
	DiffLayoutSplit   DiffLayout = "split"
)

func (l DiffLayout) Valid() bool {
	return l == DiffLayoutUnified || l == DiffLayoutSplit
}

type WorkingDirMode string

const (
	WorkingDirPrevious WorkingDirMode = "previous"
	WorkingDirHome     WorkingDirMode = "home"
	WorkingDirCustom   WorkingDirMode = "custom"
)

func (m WorkingDirMode) Valid() bool {
	return m == WorkingDirPrevious || m == WorkingDirHome || m == WorkingDirCustom
}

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

type SecretPattern struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

const (
	ChannelBotSessionPerThread = "per_thread"
	ChannelBotSessionHome      = "home"
)

const (
	DefaultChannelReplyTimeoutMinutes = 30
	MinChannelReplyTimeoutMinutes     = 5
	MaxChannelReplyTimeoutMinutes     = 180
)

func NormalizeChannelBotSessionMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ChannelBotSessionHome:
		return ChannelBotSessionHome
	default:
		return ChannelBotSessionPerThread
	}
}

func NormalizeChannelReplyTimeoutMinutes(minutes int) int {
	if minutes <= 0 {
		return DefaultChannelReplyTimeoutMinutes
	}
	if minutes < MinChannelReplyTimeoutMinutes {
		return MinChannelReplyTimeoutMinutes
	}
	if minutes > MaxChannelReplyTimeoutMinutes {
		return MaxChannelReplyTimeoutMinutes
	}
	return minutes
}

// ChannelConfig stores non-secret per-channel settings, sender allowlists, and default Bot bindings.
type ChannelConfig struct {
	Enabled             bool           `json:"enabled,omitempty"`
	Settings            map[string]any `json:"settings,omitempty"`
	AllowedSenders      []string       `json:"allowed_senders,omitempty"`
	DefaultBotID        string         `json:"default_bot_id,omitempty"`
	BotSessionMode      string         `json:"bot_session_mode,omitempty"`
	ReplyTimeoutMinutes int            `json:"reply_timeout_minutes,omitempty"`
}

// EffectiveReplyTimeoutMinutes returns the clamped per-channel reply heartbeat timeout in minutes.
func (c ChannelConfig) EffectiveReplyTimeoutMinutes() int {
	return NormalizeChannelReplyTimeoutMinutes(c.ReplyTimeoutMinutes)
}

// Clone returns a deep defensive copy of c.
func (c ChannelConfig) Clone() ChannelConfig {
	return ChannelConfig{
		Enabled:             c.Enabled,
		Settings:            cloneAnyMap(c.Settings),
		AllowedSenders:      slices.Clone(c.AllowedSenders),
		DefaultBotID:        c.DefaultBotID,
		BotSessionMode:      c.BotSessionMode,
		ReplyTimeoutMinutes: c.ReplyTimeoutMinutes,
	}
}

// Normalized returns a defensive copy with trimmed, deduplicated sender IDs and clean keys.
func (c ChannelConfig) Normalized() ChannelConfig {
	out := ChannelConfig{
		Enabled:      c.Enabled,
		DefaultBotID: strings.TrimSpace(c.DefaultBotID),
	}
	if mode := strings.TrimSpace(c.BotSessionMode); mode != "" {
		out.BotSessionMode = NormalizeChannelBotSessionMode(mode)
	}
	if c.ReplyTimeoutMinutes > 0 {
		out.ReplyTimeoutMinutes = NormalizeChannelReplyTimeoutMinutes(c.ReplyTimeoutMinutes)
	}
	out.Settings = normalizeSettingsMap(c.Settings)
	if len(c.AllowedSenders) > 0 {
		seen := make(map[string]struct{}, len(c.AllowedSenders))
		senders := make([]string, 0, len(c.AllowedSenders))
		for _, raw := range c.AllowedSenders {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			senders = append(senders, id)
		}
		if len(senders) > 0 {
			out.AllowedSenders = senders
		}
	}
	return out
}

// Equal reports whether c and other have equivalent normalized values.
func (c ChannelConfig) Equal(other ChannelConfig) bool {
	nc := c.Normalized()
	no := other.Normalized()
	if nc.Enabled != no.Enabled || nc.DefaultBotID != no.DefaultBotID ||
		NormalizeChannelBotSessionMode(nc.BotSessionMode) != NormalizeChannelBotSessionMode(no.BotSessionMode) ||
		nc.EffectiveReplyTimeoutMinutes() != no.EffectiveReplyTimeoutMinutes() {
		return false
	}
	if !slices.Equal(nc.AllowedSenders, no.AllowedSenders) {
		return false
	}
	return reflect.DeepEqual(nc.Settings, no.Settings)
}

// CloneChannels returns a deep defensive copy of src.
func CloneChannels(src map[string]ChannelConfig) map[string]ChannelConfig {
	return cloneConfigMap(src)
}

// NormalizeChannels canonicalizes channel IDs and normalizes each ChannelConfig entry.
func NormalizeChannels(src map[string]ChannelConfig) map[string]ChannelConfig {
	return normalizeConfigMap(src)
}

// ChannelsEqual reports whether a and b have equivalent normalized channel configurations.
func ChannelsEqual(a, b map[string]ChannelConfig) bool {
	na := NormalizeChannels(a)
	nb := NormalizeChannels(b)
	if len(na) != len(nb) {
		return false
	}
	for k, va := range na {
		vb, ok := nb[k]
		if !ok || !va.Equal(vb) {
			return false
		}
	}
	return true
}

// BotPluginConfig stores generic non-secret settings for one external Bot plugin (plugins/bots.d/).
type BotPluginConfig struct {
	Enabled  bool           `json:"enabled,omitempty"`
	Settings map[string]any `json:"settings,omitempty"`
}

func (c BotPluginConfig) Clone() BotPluginConfig {
	return BotPluginConfig{
		Enabled:  c.Enabled,
		Settings: cloneAnyMap(c.Settings),
	}
}

func (c BotPluginConfig) Normalized() BotPluginConfig {
	return BotPluginConfig{
		Enabled:  c.Enabled,
		Settings: normalizeSettingsMap(c.Settings),
	}
}

func (c BotPluginConfig) Equal(other BotPluginConfig) bool {
	nc := c.Normalized()
	no := other.Normalized()
	return nc.Enabled == no.Enabled && reflect.DeepEqual(nc.Settings, no.Settings)
}

func CloneBotPlugins(src map[string]BotPluginConfig) map[string]BotPluginConfig {
	return cloneConfigMap(src)
}

func NormalizeBotPlugins(src map[string]BotPluginConfig) map[string]BotPluginConfig {
	return normalizeConfigMap(src)
}

// NormalizeFactorySafetyPreset normalizes a factory safety preset to strict, balanced, or permissive.
func NormalizeFactorySafetyPreset(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case FactorySafetyStrict:
		return FactorySafetyStrict
	case FactorySafetyPermissive:
		return FactorySafetyPermissive
	default:
		return FactorySafetyBalanced
	}
}

// FactoryPluginConfig stores non-secret settings for the out-of-process Factory plugin.
type FactoryPluginConfig struct {
	Enabled                      bool   `json:"enabled,omitempty"`
	SafetyPreset                 string `json:"safety_preset,omitempty"`
	AllowWorkerApprovals         bool   `json:"allow_worker_approvals,omitempty"`
	AllowFeishuL3Approval        bool   `json:"allow_feishu_l3_approval,omitempty"`
	StrictDurability             bool   `json:"strict_durability,omitempty"`
	LitestreamMode               bool   `json:"litestream_mode,omitempty"`
	DefaultMaxConcurrent         int    `json:"default_max_concurrent,omitempty"`
	DefaultMonthlyWeightedTokens int64  `json:"default_monthly_weighted_tokens,omitempty"`
	DefaultMonthlyTurns          int64  `json:"default_monthly_turns,omitempty"`
	PricingTablePath             string `json:"pricing_table_path,omitempty"`
}

// EffectiveSafetyPreset returns the normalized safety preset, defaulting to balanced.
func (c FactoryPluginConfig) EffectiveSafetyPreset() string {
	return NormalizeFactorySafetyPreset(c.SafetyPreset)
}

// EffectiveMaxConcurrent returns the clamped default concurrency cap (1..64, default 4).
func (c FactoryPluginConfig) EffectiveMaxConcurrent() int {
	if c.DefaultMaxConcurrent <= 0 {
		return DefaultFactoryMaxConcurrent
	}
	return min(max(c.DefaultMaxConcurrent, MinFactoryMaxConcurrent), MaxFactoryMaxConcurrent)
}

// EffectiveMonthlyWeightedTokens returns the non-negative default monthly weighted token cap.
func (c FactoryPluginConfig) EffectiveMonthlyWeightedTokens() int64 {
	return max(c.DefaultMonthlyWeightedTokens, 0)
}

// EffectiveMonthlyTurns returns the non-negative default monthly turn cap.
func (c FactoryPluginConfig) EffectiveMonthlyTurns() int64 {
	return max(c.DefaultMonthlyTurns, 0)
}

// Clone returns a defensive copy of c.
func (c FactoryPluginConfig) Clone() FactoryPluginConfig {
	return c
}

// Normalized returns c with trimmed strings, canonical non-empty safety preset, and clamped bounds.
func (c FactoryPluginConfig) Normalized() FactoryPluginConfig {
	out := c
	if strings.TrimSpace(out.SafetyPreset) != "" {
		out.SafetyPreset = NormalizeFactorySafetyPreset(out.SafetyPreset)
	} else {
		out.SafetyPreset = ""
	}
	if out.DefaultMaxConcurrent < 0 {
		out.DefaultMaxConcurrent = 0
	} else if out.DefaultMaxConcurrent > 0 {
		out.DefaultMaxConcurrent = out.EffectiveMaxConcurrent()
	}
	if out.DefaultMonthlyWeightedTokens < 0 {
		out.DefaultMonthlyWeightedTokens = 0
	}
	if out.DefaultMonthlyTurns < 0 {
		out.DefaultMonthlyTurns = 0
	}
	out.PricingTablePath = strings.TrimSpace(out.PricingTablePath)
	return out
}

// Equal reports whether c and other have identical effective factory plugin settings.
func (c FactoryPluginConfig) Equal(other FactoryPluginConfig) bool {
	nc := c.Normalized()
	no := other.Normalized()
	return nc.Enabled == no.Enabled &&
		nc.EffectiveSafetyPreset() == no.EffectiveSafetyPreset() &&
		nc.AllowWorkerApprovals == no.AllowWorkerApprovals &&
		nc.AllowFeishuL3Approval == no.AllowFeishuL3Approval &&
		nc.StrictDurability == no.StrictDurability &&
		nc.LitestreamMode == no.LitestreamMode &&
		nc.EffectiveMaxConcurrent() == no.EffectiveMaxConcurrent() &&
		nc.EffectiveMonthlyWeightedTokens() == no.EffectiveMonthlyWeightedTokens() &&
		nc.EffectiveMonthlyTurns() == no.EffectiveMonthlyTurns() &&
		nc.PricingTablePath == no.PricingTablePath
}

func cloneConfigMap[T interface{ Clone() T }](src map[string]T) map[string]T {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]T, len(src))
	for k, v := range src {
		out[k] = v.Clone()
	}
	return out
}

func normalizeConfigMap[T interface{ Normalized() T }](src map[string]T) map[string]T {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]T, len(src))
	for k, v := range src {
		if id := strings.ToLower(strings.TrimSpace(k)); id != "" {
			out[id] = v.Normalized()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeSettingsMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	cleaned := make(map[string]any, len(src))
	for k, v := range src {
		if tk := strings.TrimSpace(k); tk != "" {
			cleaned[tk] = cloneAnyValue(v)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	return cleaned
}

func cloneAnyMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = cloneAnyValue(v)
	}
	return out
}

func cloneAnyValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return cloneAnyMap(val)
	case []any:
		if len(val) == 0 {
			return nil
		}
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = cloneAnyValue(item)
		}
		return out
	case []string:
		return slices.Clone(val)
	default:
		return v
	}
}

var ErrUnsupportedSchemaVersion = errors.New("config: unsupported settings schema version")

type Locale string

const (
	LocaleEN   Locale = "en"
	LocaleZhCN Locale = "zh-CN"
)

func (l Locale) Valid() bool {
	return l == LocaleEN || l == LocaleZhCN
}

// FontSpec configures font family, logical size in DIPs, CSS weight (100..900, 400=Normal), and line-height multiplier.
type FontSpec struct {
	Family     string  `json:"family"`
	Size       float32 `json:"size"`
	Weight     int     `json:"weight,omitempty"`
	LineHeight float32 `json:"line_height,omitempty"`
}

type ThemeRef struct {
	ID         string `json:"id"`
	CustomPath string `json:"custom_path,omitempty"`
}

type Keybinding struct {
	Action string `json:"action"`
	Chord  string `json:"chord"`
	When   string `json:"when,omitempty"`
}

type TabLayout struct {
	Title     string `json:"title,omitempty"`
	Host      string `json:"host,omitempty"`
	WSLDistro string `json:"wsl_distro,omitempty"`
	Shell     string `json:"shell,omitempty"`
	CWD       string `json:"cwd,omitempty"`
}

type WindowLayout struct {
	X                  int         `json:"x,omitempty"`
	Y                  int         `json:"y,omitempty"`
	Width              int         `json:"width"`
	Height             int         `json:"height"`
	Maximized          bool        `json:"maximized,omitempty"`
	SidebarOpen        bool        `json:"sidebar_open,omitempty"`
	SidebarWidth       int         `json:"sidebar_width"`
	BotsCollapsed      bool        `json:"bots_collapsed,omitempty"`
	FactoriesCollapsed bool        `json:"factories_collapsed,omitempty"`
	ProjectsCollapsed  bool        `json:"projects_collapsed,omitempty"`
	CollapsedBots      []string    `json:"collapsed_bots,omitempty"`
	CollapsedProjects  []string    `json:"collapsed_projects,omitempty"`
	RightBoardOpen     bool        `json:"right_board_open,omitempty"`
	RightBoardWidth    int         `json:"right_board_width,omitempty"`
	ActiveTab          int         `json:"active_tab,omitempty"`
	Tabs               []TabLayout `json:"tabs,omitempty"`
}

// Settings is the root versioned local JSON config document; UIFont and TerminalFont are strictly independent.
type Settings struct {
	SchemaVersion                   int                        `json:"schema_version"`
	Locale                          Locale                     `json:"locale"`
	Theme                           ThemeRef                   `json:"theme"`
	LightTheme                      ThemeRef                   `json:"light_theme,omitempty"`
	DarkTheme                       ThemeRef                   `json:"dark_theme,omitempty"`
	UIFont                          FontSpec                   `json:"ui_font"`
	TerminalFont                    FontSpec                   `json:"terminal_font"`
	InputMode                       InputMode                  `json:"input_mode,omitempty"`
	InputPosition                   InputPosition              `json:"input_position,omitempty"`
	SyncThemeWithOS                 bool                       `json:"sync_theme_with_os,omitempty"`
	ConfirmBeforeClosing            bool                       `json:"confirm_before_closing,omitempty"`
	OpenWindowsAtCustomSize         bool                       `json:"open_windows_at_custom_size,omitempty"`
	CustomWindowCols                int                        `json:"custom_window_cols,omitempty"`
	CustomWindowRows                int                        `json:"custom_window_rows,omitempty"`
	ShellIntegration                *bool                      `json:"shell_integration,omitempty"`
	WindowOpacity                   int                        `json:"window_opacity,omitempty"`
	UIZoom                          int                        `json:"ui_zoom,omitempty"`
	MotionMode                      MotionMode                 `json:"motion_mode,omitempty"`
	DimInactivePanes                *bool                      `json:"dim_inactive_panes,omitempty"`
	FocusFollowsMouse               bool                       `json:"focus_follows_mouse,omitempty"`
	MinimumContrast                 float32                    `json:"minimum_contrast,omitempty"`
	TerminalFontLigatures           *bool                      `json:"terminal_font_ligatures,omitempty"`
	CursorType                      CursorStyle                `json:"cursor_type,omitempty"`
	CursorBlink                     *bool                      `json:"cursor_blink,omitempty"`
	ShowTabIndicators               *bool                      `json:"show_tab_indicators,omitempty"`
	TabClosePosition                TabClosePosition           `json:"tab_close_position,omitempty"`
	NewTabPlacement                 NewTabPlacement            `json:"new_tab_placement,omitempty"`
	TerminalPadding                 *int                       `json:"terminal_padding,omitempty"`
	OpenFilesExternally             bool                       `json:"open_files_externally,omitempty"`
	EditorLineNumbers               EditorLineNumbers          `json:"editor_line_numbers,omitempty"`
	PreviewWordWrap                 bool                       `json:"preview_word_wrap,omitempty"`
	ReviewWordWrap                  bool                       `json:"review_word_wrap,omitempty"`
	ReviewDiffLayout                DiffLayout                 `json:"review_diff_layout,omitempty"`
	AutoCollapseDiffLines           *int                       `json:"auto_collapse_diff_lines,omitempty"`
	RestoreSessionOnStartup         *bool                      `json:"restore_session_on_startup,omitempty"`
	ScrollMultiplier                float32                    `json:"scroll_multiplier,omitempty"`
	ScrollbackMiB                   int                        `json:"scrollback_mib,omitempty"`
	StartupShell                    string                     `json:"startup_shell,omitempty"`
	CustomShellPath                 string                     `json:"custom_shell_path,omitempty"`
	WorkingDirMode                  WorkingDirMode             `json:"working_dir_mode,omitempty"`
	CustomWorkingDir                string                     `json:"custom_working_dir,omitempty"`
	UndoCloseEnabled                *bool                      `json:"undo_close_enabled,omitempty"`
	UndoCloseMax                    int                        `json:"undo_close_max,omitempty"`
	OptionAsAlt                     bool                       `json:"option_as_alt,omitempty"`
	MiddleClickPaste                *bool                      `json:"middle_click_paste,omitempty"`
	RightClickAction                RightClickAction           `json:"right_click_action,omitempty"`
	CopyOnSelect                    *bool                      `json:"copy_on_select,omitempty"`
	ClipboardPolicy                 ClipboardPolicy            `json:"clipboard_policy,omitempty"`
	ShowExitMessage                 bool                       `json:"show_exit_message,omitempty"`
	GraphicsBackend                 GraphicsBackend            `json:"graphics_backend,omitempty"`
	PreferLowPowerGPU               *bool                      `json:"prefer_low_power_gpu,omitempty"`
	HotUpdateAutoSwap               bool                       `json:"hot_update_auto_swap,omitempty"`
	SecretRedactionEnabled          *bool                      `json:"secret_redaction_enabled,omitempty"`
	CustomSecretPatterns            []SecretPattern            `json:"custom_secret_patterns,omitempty"`
	ChatDefaultAgent                string                     `json:"chat_default_agent,omitempty"`
	ChatQueueFollowUps              *bool                      `json:"chat_queue_follow_ups,omitempty"`
	ChatContentWidth                string                     `json:"chat_content_width,omitempty"`
	ChatExpandHeight                string                     `json:"chat_expand_height,omitempty"`
	ChatStepsExpandHeight           string                     `json:"chat_steps_expand_height,omitempty"`
	ChatThinkingExpandHeight        string                     `json:"chat_thinking_expand_height,omitempty"`
	ChatToolOutputExpandHeight      string                     `json:"chat_tool_output_expand_height,omitempty"`
	ChatInlineDiffExpandHeight      string                     `json:"chat_inline_diff_expand_height,omitempty"`
	ChatFontScale                   int                        `json:"chat_font_scale,omitempty"`
	BotsEnabled                     bool                       `json:"bots_enabled,omitempty"`
	BotsKeepDaemonAlive             bool                       `json:"bots_keep_daemon_alive,omitempty"`
	BotsAutoApproveUIActions        bool                       `json:"bots_auto_approve_ui_actions,omitempty"`
	LiveUIMinRefreshSec             int                        `json:"live_ui_min_refresh_sec,omitempty"`
	LiveUIMaxPoints                 int                        `json:"live_ui_max_points,omitempty"`
	LiveUIIdleSlowdownSec           *int                       `json:"live_ui_idle_slowdown_sec,omitempty"`
	LiveUIAutoPauseInactive         *bool                      `json:"live_ui_auto_pause_inactive,omitempty"`
	LiveUILoopbackHTTPEnabled       *bool                      `json:"live_ui_loopback_http_enabled,omitempty"`
	AgentSelfControlPluginEnabled   bool                       `json:"agent_self_control_plugin_enabled,omitempty"`
	AgentSelfControlExternalClients bool                       `json:"agent_self_control_external_clients,omitempty"`
	BotPlugins                      map[string]BotPluginConfig `json:"bot_plugins,omitempty"`
	Channels                        map[string]ChannelConfig   `json:"channels,omitempty"`
	FactoryPlugin                   FactoryPluginConfig        `json:"factory_plugin,omitzero"`
	Keybindings                     []Keybinding               `json:"keybindings,omitempty"`
	Layout                          WindowLayout               `json:"layout"`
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

func (s Settings) EffectiveInputMode() InputMode {
	if s.InputMode == InputModeShell {
		return InputModeShell
	}
	return InputModeWarp
}

func (s Settings) EffectiveInputPosition() InputPosition {
	if s.InputPosition == InputPositionTop {
		return InputPositionTop
	}
	return InputPositionBottom
}

func (s Settings) EffectiveLightTheme() ThemeRef {
	if s.LightTheme.ID != "" || s.LightTheme.CustomPath != "" {
		return s.LightTheme
	}
	return ThemeRef{ID: DefaultLightThemeID}
}

func (s Settings) EffectiveDarkTheme() ThemeRef {
	if s.DarkTheme.ID != "" || s.DarkTheme.CustomPath != "" {
		return s.DarkTheme
	}
	return ThemeRef{ID: DefaultThemeID}
}

func (s Settings) ShellIntegrationEnabled() bool {
	return boolOrDefault(s.ShellIntegration, true)
}

func (s Settings) DimInactivePanesEnabled() bool {
	return boolOrDefault(s.DimInactivePanes, true)
}

func (s Settings) CursorBlinkEnabled() bool {
	return boolOrDefault(s.CursorBlink, true)
}

func (s Settings) TerminalFontLigaturesEnabled() bool {
	return boolOrDefault(s.TerminalFontLigatures, false)
}

func (s Settings) ShowTabIndicatorsEnabled() bool {
	return boolOrDefault(s.ShowTabIndicators, true)
}

func (s Settings) RestoreSessionEnabled() bool {
	return boolOrDefault(s.RestoreSessionOnStartup, true)
}

func (s Settings) UndoCloseTabEnabled() bool {
	return boolOrDefault(s.UndoCloseEnabled, true)
}

func (s Settings) MiddleClickPasteEnabled() bool {
	return boolOrDefault(s.MiddleClickPaste, true)
}

func (s Settings) CopyOnSelectEnabled() bool {
	return boolOrDefault(s.CopyOnSelect, true)
}

func (s Settings) SecretRedactionOn() bool {
	return boolOrDefault(s.SecretRedactionEnabled, true)
}

func (s Settings) EffectiveCursorType() CursorStyle {
	if s.CursorType.Valid() {
		return s.CursorType
	}
	return CursorBlock
}

func (s Settings) EffectiveTabClosePosition() TabClosePosition {
	if s.TabClosePosition.Valid() {
		return s.TabClosePosition
	}
	return TabCloseRight
}

func (s Settings) EffectiveNewTabPlacement() NewTabPlacement {
	if s.NewTabPlacement.Valid() {
		return s.NewTabPlacement
	}
	return NewTabAfterAll
}

// EffectiveTerminalPadding returns uniform terminal viewport padding in DIPs (0..24, default 6).
func (s Settings) EffectiveTerminalPadding() int {
	return clampIntPtr(s.TerminalPadding, 0, 24, DefaultTerminalPadding)
}

func (s Settings) EffectiveEditorLineNumbers() EditorLineNumbers {
	if s.EditorLineNumbers.Valid() {
		return s.EditorLineNumbers
	}
	return LineNumbersAbsolute
}

func (s Settings) EffectiveReviewDiffLayout() DiffLayout {
	if s.ReviewDiffLayout.Valid() {
		return s.ReviewDiffLayout
	}
	return DiffLayoutUnified
}

func (s Settings) EffectiveAutoCollapseDiffLines() int {
	return clampIntPtr(s.AutoCollapseDiffLines, 0, 10000, DefaultAutoCollapseDiffLines)
}

func isNonFiniteFloat32(v float32) bool {
	f := float64(v)
	return math.IsNaN(f) || math.IsInf(f, 0)
}

func (s Settings) EffectiveScrollMultiplier() float32 {
	if isNonFiniteFloat32(s.ScrollMultiplier) || s.ScrollMultiplier < 1.0 || s.ScrollMultiplier > 10.0 {
		return DefaultScrollMultiplier
	}
	return s.ScrollMultiplier
}

func (s Settings) EffectiveScrollbackMiB() int {
	return intInRange(s.ScrollbackMiB, 1, 16, DefaultScrollbackMiB)
}

func (s Settings) EffectiveUndoCloseMax() int {
	return intInRange(s.UndoCloseMax, 1, 50, DefaultUndoCloseMax)
}

func (s Settings) EffectiveWorkingDirMode() WorkingDirMode {
	if s.WorkingDirMode.Valid() {
		return s.WorkingDirMode
	}
	return WorkingDirPrevious
}

func (s Settings) EffectiveRightClickAction() RightClickAction {
	if s.RightClickAction.Valid() {
		return s.RightClickAction
	}
	return RightClickContextMenu
}

func (s Settings) EffectiveClipboardPolicy() ClipboardPolicy {
	if s.ClipboardPolicy.Valid() {
		return s.ClipboardPolicy
	}
	return ClipboardWriteOnly
}

func (s Settings) EffectiveCustomWindowCols() int {
	return intInRange(s.CustomWindowCols, 40, 300, DefaultCustomWindowCols)
}

func (s Settings) EffectiveCustomWindowRows() int {
	return intInRange(s.CustomWindowRows, 15, 120, DefaultCustomWindowRows)
}

func (s Settings) EffectiveWindowOpacity() int {
	return intInRange(s.WindowOpacity, 50, 100, DefaultWindowOpacity)
}

func (s Settings) EffectiveUIZoom() int {
	return intInRange(s.UIZoom, 50, 350, DefaultUIZoom)
}

func (s Settings) UIZoomFactor() float32 {
	return float32(s.EffectiveUIZoom()) / 100.0
}

func (s Settings) EffectiveMotionMode() MotionMode {
	if s.MotionMode.Valid() {
		return s.MotionMode
	}
	return MotionModeSystem
}

func (s Settings) EffectiveGraphicsBackend() GraphicsBackend {
	if s.GraphicsBackend.Valid() {
		return s.GraphicsBackend
	}
	return GraphicsBackendAuto
}

func (s Settings) PreferLowPowerGPUEnabled() bool {
	def := runtime.GOOS == "windows" || runtime.GOOS == "linux"
	return boolOrDefault(s.PreferLowPowerGPU, def)
}

func (s Settings) EffectiveChatDefaultAgent() string {
	return strings.TrimSpace(s.ChatDefaultAgent)
}

func (s Settings) ChatQueueFollowUpsEnabled() bool {
	return boolOrDefault(s.ChatQueueFollowUps, true)
}

type ChatSizeSpec struct {
	MinPX     int
	MaxPX     int
	StepPX    int
	DefaultPX int
	AllowFull bool
}

var (
	ChatContentWidthSpec = ChatSizeSpec{
		MinPX: ChatContentWidthMinPX, MaxPX: ChatContentWidthMaxPX, StepPX: ChatContentWidthStepPX,
		DefaultPX: ChatContentWidthMinPX, AllowFull: true,
	}
	ChatStepsExpandSpec = ChatSizeSpec{
		MinPX: ChatStepsExpandMinPX, MaxPX: ChatStepsExpandMaxPX, StepPX: ChatStepsExpandStepPX,
		DefaultPX: ChatStepsExpandDefaultPX, AllowFull: true,
	}
	ChatThinkingExpandSpec = ChatSizeSpec{
		MinPX: ChatThinkingExpandMinPX, MaxPX: ChatThinkingExpandMaxPX, StepPX: ChatThinkingExpandStepPX,
		DefaultPX: ChatThinkingExpandMaxPX, AllowFull: false,
	}
	ChatToolOutputExpandSpec = ChatSizeSpec{
		MinPX: ChatToolOutputExpandMinPX, MaxPX: ChatToolOutputExpandMaxPX, StepPX: ChatToolOutputExpandStepPX,
		DefaultPX: ChatToolOutputExpandDefaultPX, AllowFull: true,
	}
	ChatInlineDiffExpandSpec = ChatSizeSpec{
		MinPX: ChatInlineDiffExpandMinPX, MaxPX: ChatInlineDiffExpandMaxPX, StepPX: ChatInlineDiffExpandStepPX,
		DefaultPX: ChatInlineDiffExpandDefaultPX, AllowFull: false,
	}
)

func (sp ChatSizeSpec) ClampPX(px int) int {
	return min(max(px, sp.MinPX), sp.MaxPX)
}

func (sp ChatSizeSpec) SliderSteps() int {
	step := max(sp.StepPX, 1)
	steps := max((sp.MaxPX-sp.MinPX)/step, 1)
	if sp.AllowFull {
		steps++
	}
	return steps
}

func (sp ChatSizeSpec) IndexForFrac(frac float32) int {
	clamped := min(max(frac, 0), 1)
	return int(math.Round(float64(clamped) * float64(sp.SliderSteps())))
}

func (sp ChatSizeSpec) FracForIndex(idx int) float32 {
	steps := sp.SliderSteps()
	clamped := min(max(idx, 0), steps)
	return float32(clamped) / float32(steps)
}

func (sp ChatSizeSpec) ResolvedForIndex(idx int) (px int, full bool) {
	steps := sp.SliderSteps()
	clamped := min(max(idx, 0), steps)
	if sp.AllowFull && clamped == steps {
		return 0, true
	}
	return sp.ClampPX(sp.MinPX + clamped*max(sp.StepPX, 1)), false
}

func (sp ChatSizeSpec) ValueForIndex(idx int) string {
	px, full := sp.ResolvedForIndex(idx)
	if full {
		return ChatExpandHeightFull
	}
	return strconv.Itoa(px)
}

func (sp ChatSizeSpec) FracForResolved(px int, full bool) float32 {
	steps := sp.SliderSteps()
	if full && sp.AllowFull {
		return 1
	}
	bounded := steps
	if sp.AllowFull {
		bounded--
	}
	if sp.MaxPX <= sp.MinPX || bounded <= 0 {
		return 0
	}
	t := float32(sp.ClampPX(px)-sp.MinPX) / float32(sp.MaxPX-sp.MinPX)
	return min(max(t, 0), 1) * float32(bounded) / float32(steps)
}

func (sp ChatSizeSpec) StepValue(curPX int, curFull bool, dir int) string {
	idx := sp.IndexForFrac(sp.FracForResolved(curPX, curFull))
	return sp.ValueForIndex(idx + dir)
}

func parseChatSizePX(raw string) (int, bool) {
	s := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), "px")
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func NormalizeChatContentWidth(raw string) (string, bool) {
	w := strings.TrimSpace(raw)
	switch w {
	case ChatContentWidthDefault, ChatContentWidthWide, ChatContentWidthFull:
		return w, true
	}
	if px, ok := parseChatSizePX(w); ok {
		return strconv.Itoa(ChatContentWidthSpec.ClampPX(px)), true
	}
	return "", false
}

func ResolveChatContentWidthPX(raw string) (px int, full bool) {
	switch strings.TrimSpace(raw) {
	case ChatContentWidthFull:
		return 0, true
	case ChatContentWidthWide:
		return ChatContentWidthMaxPX, false
	case ChatContentWidthDefault, "":
		return ChatContentWidthMinPX, false
	}
	if v, ok := parseChatSizePX(raw); ok {
		return ChatContentWidthSpec.ClampPX(v), false
	}
	return ChatContentWidthMinPX, false
}

func NormalizeChatExpandHeight(raw string, spec ChatSizeSpec) (string, bool) {
	switch strings.TrimSpace(raw) {
	case ChatExpandHeightCompact:
		return ChatExpandHeightCompact, true
	case ChatExpandHeightLarge:
		return ChatExpandHeightLarge, true
	case ChatExpandHeightFull:
		if spec.AllowFull {
			return ChatExpandHeightFull, true
		}
		return ChatExpandHeightLarge, true
	}
	if px, ok := parseChatSizePX(raw); ok {
		return strconv.Itoa(spec.ClampPX(px)), true
	}
	return "", false
}

func ResolveChatExpandHeightPX(raw string, spec ChatSizeSpec) (px int, full bool) {
	switch strings.TrimSpace(raw) {
	case ChatExpandHeightCompact:
		return spec.MinPX, false
	case ChatExpandHeightLarge, "":
		return spec.DefaultPX, false
	case ChatExpandHeightFull:
		if spec.AllowFull {
			return 0, true
		}
		return spec.DefaultPX, false
	}
	if v, ok := parseChatSizePX(raw); ok {
		return spec.ClampPX(v), false
	}
	return spec.DefaultPX, false
}

func (s Settings) EffectiveChatContentWidth() string {
	if v, ok := NormalizeChatContentWidth(s.ChatContentWidth); ok {
		return v
	}
	return ChatContentWidthDefault
}

func normalizeChatExpandHeightValue(raw string, allowFull bool) (string, bool) {
	switch strings.TrimSpace(raw) {
	case ChatExpandHeightCompact:
		return ChatExpandHeightCompact, true
	case ChatExpandHeightLarge:
		return ChatExpandHeightLarge, true
	case ChatExpandHeightFull:
		if allowFull {
			return ChatExpandHeightFull, true
		}
		return ChatExpandHeightLarge, true
	default:
		return "", false
	}
}

func (s Settings) EffectiveChatExpandHeight() string {
	if v, ok := normalizeChatExpandHeightValue(s.ChatExpandHeight, true); ok {
		return v
	}
	return ChatExpandHeightLarge
}

func (s Settings) EffectiveChatStepsExpandHeight() string {
	if v, ok := NormalizeChatExpandHeight(s.ChatStepsExpandHeight, ChatStepsExpandSpec); ok {
		return v
	}
	return s.EffectiveChatExpandHeight()
}

func (s Settings) EffectiveChatThinkingExpandHeight() string {
	if v, ok := NormalizeChatExpandHeight(s.ChatThinkingExpandHeight, ChatThinkingExpandSpec); ok {
		return v
	}
	if v, ok := normalizeChatExpandHeightValue(s.ChatExpandHeight, false); ok {
		return v
	}
	return ChatExpandHeightLarge
}

func (s Settings) EffectiveChatToolOutputExpandHeight() string {
	if v, ok := NormalizeChatExpandHeight(s.ChatToolOutputExpandHeight, ChatToolOutputExpandSpec); ok {
		return v
	}
	return s.EffectiveChatExpandHeight()
}

func (s Settings) EffectiveChatInlineDiffExpandHeight() string {
	if v, ok := NormalizeChatExpandHeight(s.ChatInlineDiffExpandHeight, ChatInlineDiffExpandSpec); ok {
		return v
	}
	if v, ok := normalizeChatExpandHeightValue(s.ChatExpandHeight, false); ok {
		return v
	}
	return ChatExpandHeightLarge
}

func (s Settings) EffectiveChatFontScale() int {
	if s.ChatFontScale <= 0 {
		return DefaultChatFontScale
	}
	return min(max(s.ChatFontScale, MinChatFontScale), MaxChatFontScale)
}

func (s Settings) EffectiveAgentSelfControlExternalClients() bool {
	return s.AgentSelfControlPluginEnabled && s.AgentSelfControlExternalClients
}

func (s Settings) EffectiveLiveUIMinRefreshSec() int {
	if s.LiveUIMinRefreshSec <= 0 {
		return DefaultLiveUIMinRefreshSec
	}
	return min(max(s.LiveUIMinRefreshSec, MinLiveUIMinRefreshSec), MaxLiveUIMinRefreshSec)
}

func (s Settings) EffectiveLiveUIMaxPoints() int {
	if s.LiveUIMaxPoints <= 0 {
		return DefaultLiveUIMaxPoints
	}
	return min(max(s.LiveUIMaxPoints, MinLiveUIMaxPoints), MaxLiveUIMaxPoints)
}

func (s Settings) EffectiveLiveUIIdleSlowdownSec() int {
	return clampIntPtr(
		s.LiveUIIdleSlowdownSec,
		MinLiveUIIdleSlowdownSec,
		MaxLiveUIIdleSlowdownSec,
		DefaultLiveUIIdleSlowdownSec,
	)
}

func (s Settings) EffectiveLiveUIAutoPauseInactive() bool {
	return boolOrDefault(s.LiveUIAutoPauseInactive, true)
}

func (s Settings) EffectiveLiveUILoopbackHTTPEnabled() bool {
	return boolOrDefault(s.LiveUILoopbackHTTPEnabled, true)
}

// EffectiveFactoryPlugin returns the Factory plugin config with canonical defaults applied.
func (s Settings) EffectiveFactoryPlugin() FactoryPluginConfig {
	n := s.FactoryPlugin.Normalized()
	n.SafetyPreset = n.EffectiveSafetyPreset()
	n.DefaultMaxConcurrent = n.EffectiveMaxConcurrent()
	n.DefaultMonthlyWeightedTokens = n.EffectiveMonthlyWeightedTokens()
	n.DefaultMonthlyTurns = n.EffectiveMonthlyTurns()
	return n
}

// ChannelConfig returns a defensive copy of the configured channel entry by ID.
func (s Settings) ChannelConfig(channelID string) (ChannelConfig, bool) {
	if len(s.Channels) == 0 {
		return ChannelConfig{}, false
	}
	id := strings.ToLower(strings.TrimSpace(channelID))
	if id == "" {
		return ChannelConfig{}, false
	}
	if cfg, ok := s.Channels[id]; ok {
		return cfg.Clone(), true
	}
	for k, cfg := range s.Channels {
		if strings.ToLower(strings.TrimSpace(k)) == id {
			return cfg.Clone(), true
		}
	}
	return ChannelConfig{}, false
}

// Clone returns a defensive copy of s with slices, maps, and pointer fields detached.
func (s Settings) Clone() Settings {
	cp := s
	cp.ShellIntegration = clonePtr(s.ShellIntegration)
	cp.DimInactivePanes = clonePtr(s.DimInactivePanes)
	cp.TerminalFontLigatures = clonePtr(s.TerminalFontLigatures)
	cp.CursorBlink = clonePtr(s.CursorBlink)
	cp.ShowTabIndicators = clonePtr(s.ShowTabIndicators)
	cp.TerminalPadding = clonePtr(s.TerminalPadding)
	cp.AutoCollapseDiffLines = clonePtr(s.AutoCollapseDiffLines)
	cp.RestoreSessionOnStartup = clonePtr(s.RestoreSessionOnStartup)
	cp.UndoCloseEnabled = clonePtr(s.UndoCloseEnabled)
	cp.MiddleClickPaste = clonePtr(s.MiddleClickPaste)
	cp.CopyOnSelect = clonePtr(s.CopyOnSelect)
	cp.PreferLowPowerGPU = clonePtr(s.PreferLowPowerGPU)
	cp.SecretRedactionEnabled = clonePtr(s.SecretRedactionEnabled)
	cp.ChatQueueFollowUps = clonePtr(s.ChatQueueFollowUps)
	cp.LiveUIIdleSlowdownSec = clonePtr(s.LiveUIIdleSlowdownSec)
	cp.LiveUIAutoPauseInactive = clonePtr(s.LiveUIAutoPauseInactive)
	cp.LiveUILoopbackHTTPEnabled = clonePtr(s.LiveUILoopbackHTTPEnabled)
	cp.CustomSecretPatterns = slices.Clone(s.CustomSecretPatterns)
	cp.BotPlugins = CloneBotPlugins(s.BotPlugins)
	cp.Channels = CloneChannels(s.Channels)
	cp.FactoryPlugin = s.FactoryPlugin.Clone()
	cp.Keybindings = slices.Clone(s.Keybindings)
	cp.Layout.Tabs = slices.Clone(s.Layout.Tabs)
	return cp
}

func clonePtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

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
