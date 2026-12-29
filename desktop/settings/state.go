package settings

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/egoist/mygo/ui"
)

const TabID = "__settings__"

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

var RecommendedSecretPatterns = []config.SecretPattern{
	{Name: "AWS Access Key", Pattern: `AKIA[0-9A-Z]{16}`},
	{Name: "GitHub Token", Pattern: `gh[pousr]_[A-Za-z0-9_]{36,}`},
	{Name: "OpenAI API Key", Pattern: `sk-[A-Za-z0-9_-]{20,}`},
	{Name: "Private Key PEM", Pattern: `-----BEGIN [A-Z ]*PRIVATE KEY-----`},
}

type ChannelConfigField struct {
	Key      string
	Type     string
	Enum     []string
	Required bool
	Default  any
	LabelKey string
}

type ChannelBotOption struct {
	ID     string
	Slug   string
	Name   string
	Agent  string
	Paused bool
}

type ChannelPluginSummary struct {
	ID                string
	DisplayName       string
	Enabled           bool
	State             string
	StatusMessage     string
	LatencyMs         int64
	ConfigSchema      []ChannelConfigField
	Settings          map[string]any
	ConfiguredSecrets []string
	AllowedSenders    []string
	DefaultBotID      string
	BotSessionMode    string
	ActiveWatches     int
}

type ChannelSaveRequest struct {
	ChannelID      string
	Enabled        bool
	Settings       map[string]any
	Secrets        map[string]string
	AllowedSenders []string
	DefaultBotID   string
	BotSessionMode string
}

type ChannelTestRequest struct {
	ChannelID string
	Settings  map[string]any
	Secrets   map[string]string
}

type ChannelPairingResult struct {
	Code      string
	ExpiresAt string
}

type ChannelFeedback struct {
	Message string
	IsError bool
}

type ChannelCardDraft struct {
	Initialized    bool
	Enabled        *ui.Signal[bool]
	TextFields     map[string]*ui.Signal[string]
	SecretFields   map[string]*ui.Signal[string]
	BoolFields     map[string]*ui.Signal[bool]
	EnumFields     map[string]*ui.Signal[string]
	AllowedSenders *ui.Signal[[]string]
	NewSenderInput *ui.Signal[string]
	DefaultBotID   *ui.Signal[string]
	BotSessionMode *ui.Signal[string]
	Busy           *ui.Signal[bool]
	Feedback       *ui.Signal[ChannelFeedback]
	Pairing        *ui.Signal[ChannelPairingResult]
	PairingCopied  *ui.Signal[bool]
}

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
	Channels            *ui.Signal[[]ChannelPluginSummary]
	ChannelBotOptions   *ui.Signal[[]ChannelBotOption]
	ChannelsLoading     *ui.Signal[bool]
	ChannelsError       *ui.Signal[string]
	channelDrafts       map[string]*ChannelCardDraft
	Scroll              *ui.ScrollState
}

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
		Channels:            ui.NewSignalFunc[[]ChannelPluginSummary](nil, nil),
		ChannelBotOptions:   ui.NewSignalFunc[[]ChannelBotOption](nil, nil),
		ChannelsLoading:     ui.NewSignal(false),
		ChannelsError:       ui.NewSignal(""),
		channelDrafts:       make(map[string]*ChannelCardDraft),
		Scroll:              ui.NewScrollState(),
	}
}

func formatChannelFieldString(val any) string {
	switch x := val.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if math.Trunc(x) == x {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

func parseChannelFieldBool(val any) bool {
	switch x := val.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(x))
		return b
	case float64:
		return x != 0
	case int:
		return x != 0
	default:
		return false
	}
}

// ChannelDraft returns or initializes the UI-thread form draft for ch.
func (st *State) ChannelDraft(ch ChannelPluginSummary) *ChannelCardDraft {
	if st == nil {
		return nil
	}
	if st.channelDrafts == nil {
		st.channelDrafts = make(map[string]*ChannelCardDraft)
	}
	d := st.channelDrafts[ch.ID]
	if d == nil {
		d = &ChannelCardDraft{
			Initialized:    true,
			Enabled:        ui.NewSignal(ch.Enabled),
			TextFields:     make(map[string]*ui.Signal[string]),
			SecretFields:   make(map[string]*ui.Signal[string]),
			BoolFields:     make(map[string]*ui.Signal[bool]),
			EnumFields:     make(map[string]*ui.Signal[string]),
			AllowedSenders: ui.NewSignalFunc(append([]string(nil), ch.AllowedSenders...), slices.Equal),
			NewSenderInput: ui.NewSignal(""),
			DefaultBotID:   ui.NewSignal(strings.TrimSpace(ch.DefaultBotID)),
			BotSessionMode: ui.NewSignal(config.NormalizeChannelBotSessionMode(ch.BotSessionMode)),
			Busy:           ui.NewSignal(false),
			Feedback:       ui.NewSignal(ChannelFeedback{}),
			Pairing:        ui.NewSignal(ChannelPairingResult{}),
			PairingCopied:  ui.NewSignal(false),
		}
		st.channelDrafts[ch.ID] = d
	}
	hydrateChannelDraft(d, ch, false)
	d.Initialized = true
	return d
}

func hydrateChannelDraft(d *ChannelCardDraft, ch ChannelPluginSummary, force bool) {
	if d == nil {
		return
	}
	if force {
		d.Enabled.Set(ch.Enabled)
		d.AllowedSenders.Set(append([]string(nil), ch.AllowedSenders...))
		if d.DefaultBotID != nil {
			d.DefaultBotID.Set(strings.TrimSpace(ch.DefaultBotID))
		}
		if d.BotSessionMode != nil {
			d.BotSessionMode.Set(config.NormalizeChannelBotSessionMode(ch.BotSessionMode))
		}
	}
	for _, f := range ch.ConfigSchema {
		raw, hasSetting := ch.Settings[f.Key]
		if !hasSetting {
			raw = f.Default
		}
		switch f.Type {
		case "secret":
			if sig, ok := d.SecretFields[f.Key]; !ok {
				d.SecretFields[f.Key] = ui.NewSignal("")
			} else if force {
				sig.Set("")
			}
		case "bool":
			bv := parseChannelFieldBool(raw)
			if sig, ok := d.BoolFields[f.Key]; !ok {
				d.BoolFields[f.Key] = ui.NewSignal(bv)
			} else if force {
				sig.Set(bv)
			}
		case "enum":
			ev := strings.TrimSpace(formatChannelFieldString(raw))
			if ev == "" && len(f.Enum) > 0 {
				ev = f.Enum[0]
			}
			if sig, ok := d.EnumFields[f.Key]; !ok {
				d.EnumFields[f.Key] = ui.NewSignal(ev)
			} else if force {
				sig.Set(ev)
			}
		default:
			sv := formatChannelFieldString(raw)
			if sig, ok := d.TextFields[f.Key]; !ok {
				d.TextFields[f.Key] = ui.NewSignal(sv)
			} else if force {
				sig.Set(sv)
			}
		}
	}
}

// SyncChannels replaces the channel plugin list on the UI thread; forceHydrate resets form drafts from server state.
func (st *State) SyncChannels(list []ChannelPluginSummary, forceHydrate bool) {
	if st == nil || st.Channels == nil {
		return
	}
	cloned := make([]ChannelPluginSummary, len(list))
	copy(cloned, list)
	for _, ch := range cloned {
		d := st.ChannelDraft(ch)
		if forceHydrate {
			hydrateChannelDraft(d, ch, true)
		}
	}
	st.Channels.Set(cloned)
}

// SyncChannelBotOptions updates the selectable NeoWarp Bot list for channel bindings on the UI thread.
func (st *State) SyncChannelBotOptions(list []ChannelBotOption) {
	if st == nil || st.ChannelBotOptions == nil {
		return
	}
	cloned := make([]ChannelBotOption, len(list))
	copy(cloned, list)
	st.ChannelBotOptions.Set(cloned)
}

// UpdateChannelStatus applies a live status event to an existing channel without resetting user drafts.
func (st *State) UpdateChannelStatus(channelID, state, statusMessage string, latencyMs int64) {
	if st == nil || st.Channels == nil {
		return
	}
	cid := strings.TrimSpace(channelID)
	if cid == "" {
		return
	}
	cur := st.Channels.Peek()
	if len(cur) == 0 {
		return
	}
	next := make([]ChannelPluginSummary, len(cur))
	copy(next, cur)
	found := false
	for i := range next {
		if next[i].ID == cid {
			if strings.TrimSpace(state) != "" {
				next[i].State = strings.TrimSpace(state)
			}
			next[i].StatusMessage = strings.TrimSpace(statusMessage)
			if latencyMs >= 0 {
				next[i].LatencyMs = latencyMs
			}
			found = true
			break
		}
	}
	if found {
		st.Channels.Set(next)
	}
}

// SetChannelBusy updates the busy spinner/disabled state for a channel card on the UI thread.
func (st *State) SetChannelBusy(channelID string, busy bool) {
	if st == nil || st.channelDrafts == nil {
		return
	}
	if d := st.channelDrafts[strings.TrimSpace(channelID)]; d != nil && d.Busy != nil {
		d.Busy.Set(busy)
	}
}

// SetChannelFeedback updates inline save/test feedback for a channel card on the UI thread.
func (st *State) SetChannelFeedback(channelID, message string, isErr bool) {
	if st == nil || st.channelDrafts == nil {
		return
	}
	if d := st.channelDrafts[strings.TrimSpace(channelID)]; d != nil && d.Feedback != nil {
		d.Feedback.Set(ChannelFeedback{Message: message, IsError: isErr})
	}
}

// SetChannelPairing updates the generated pairing code display for a channel card on the UI thread.
func (st *State) SetChannelPairing(channelID string, res ChannelPairingResult) {
	if st == nil || st.channelDrafts == nil {
		return
	}
	if d := st.channelDrafts[strings.TrimSpace(channelID)]; d != nil && d.Pairing != nil {
		d.Pairing.Set(res)
		if d.PairingCopied != nil {
			d.PairingCopied.Set(false)
		}
	}
}

// IsOpen reports whether Settings is open without tracking.
func (st *State) IsOpen() bool {
	return st != nil && st.Open.Peek()
}

// IsActive reports whether Settings is open and active without tracking.
func (st *State) IsActive() bool {
	return st != nil && st.Open.Peek() && st.Active.Peek()
}

// IsVisible reactively reports whether Settings is open and active.
func (st *State) IsVisible() bool {
	return st != nil && st.Open.Get() && st.Active.Get()
}

func (st *State) SelectSection(sec Section) {
	if st == nil || st.Section.Peek() == sec {
		return
	}
	if st.Scroll != nil {
		st.Scroll.ScrollTo(0, 0)
	}
	st.Section.Set(sec)
}

type Snapshot struct {
	Settings     config.Settings
	ThemeID      string
	ThemeName    string
	UIFont       config.FontSpec
	TerminalFont config.FontSpec
	Keymap       *config.Keymap
}

type ADEDiagnosticsSummary struct {
	BasicModeClean    bool
	OptionalProcesses int
}

type AboutInfo struct {
	AppVersion     string
	MyGoVersion    string
	AutomationMode string
}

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
	ToggleHotUpdateAutoSwap()
	TriggerSelfHotSwap()

	UpdateKeybinding(action, rawChord string) error
	ResetKeybinding(action string)
	ResetAllKeybindings()

	SetChatDefaultAgent(agent string)
	ToggleChatQueueFollowUps()
	SetChatContentWidth(width string)
	SetChatStepsExpandHeight(mode string)
	SetChatThinkingExpandHeight(mode string)
	SetChatToolOutputExpandHeight(mode string)
	SetChatInlineDiffExpandHeight(mode string)
	AdjustChatFontScale(delta int)
	ToggleBotsEnabled()
	ToggleBotsKeepDaemonAlive()
	ToggleBotsAutoApproveUIActions()
	SetLiveUIMinRefreshSec(sec int)
	SetLiveUIMaxPoints(maxPoints int)
	SetLiveUIIdleSlowdownSec(sec int)
	SetLiveUIAutoPauseInactive(enabled bool)
	SetLiveUILoopbackHTTPEnabled(enabled bool)
	ToggleAgentSelfControlPlugin()
	ToggleAgentSelfControlExternalClients()
	CopyAgentSelfControlConfig()
	ResetAgentSelfControlToken()
	ADEDiagnostics() ADEDiagnosticsSummary
	DeactivateAllOptional()
	OpenApprovalsPane()
	RefreshChannels()
	SaveChannelConfig(req ChannelSaveRequest)
	TestChannelConnection(req ChannelTestRequest)
	CreateChannelPairing(channelID string)
	CopyChannelText(text string)

	ToggleSecretRedaction()
	AddCustomSecretPattern(name, pattern string) error
	RemoveCustomSecretPattern(idx int)
	AddRecommendedSecretPatterns()

	About() AboutInfo
	CopyVersion()
}

func ClampWindowOpacity(v int) int {
	return min(max(v, 50), 100)
}

// BuildExternalURLOpenSpec validates rawURL as a control-free HTTPS URL and builds an OS open spec.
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

func OpenExternalURL(rawURL string) {
	spec, err := BuildExternalURLOpenSpec("", rawURL)
	if err != nil {
		return
	}
	_ = procutil.ExecuteOpen(context.Background(), spec)
}
