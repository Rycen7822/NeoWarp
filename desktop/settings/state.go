package settings

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	ID                  string
	DisplayName         string
	Enabled             bool
	State               string
	StatusMessage       string
	LatencyMs           int64
	ConfigSchema        []ChannelConfigField
	Settings            map[string]any
	ConfiguredSecrets   []string
	AllowedSenders      []string
	DefaultBotID        string
	BotSessionMode      string
	ReplyTimeoutMinutes int
	ActiveWatches       int
}

type ChannelSaveRequest struct {
	ChannelID           string
	Enabled             bool
	Settings            map[string]any
	Secrets             map[string]string
	AllowedSenders      []string
	DefaultBotID        string
	BotSessionMode      string
	ReplyTimeoutMinutes int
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

type BotPluginConfigField struct {
	Key        string
	Type       string
	Enum       []string
	EnumLabels map[string]string
	Required   bool
	Default    any
	Label      string
	Desc       string
}

type BotPluginStatusItem struct {
	ID     string
	Label  string
	State  string
	Detail string
	Error  string
}

type BotPluginSummary struct {
	ID           string
	DisplayName  string
	Description  string
	Enabled      bool
	State        string
	Message      string
	Error        string
	Items        []BotPluginStatusItem
	ConfigSchema []BotPluginConfigField
	Settings     map[string]any
}

type BotPluginApplyRequest struct {
	PluginID  string
	Enabled   *bool
	Settings  map[string]any
	Reinstall bool
}

// FactoryPluginStatus tracks live runtime and installation status for the Factory plugin card.
type FactoryPluginStatus struct {
	Installed             bool
	Enabled               bool
	Running               bool
	State                 string
	PluginVersion         string
	EffectiveSafetyPreset string
	LastError             string
	Details               string
}

// FactoryFeedback carries inline save or refresh feedback on the Factory plugin card.
type FactoryFeedback struct {
	Message string
	IsError bool
}

type ChannelCardDraft struct {
	Initialized         bool
	Enabled             *ui.Signal[bool]
	TextFields          map[string]*ui.Signal[string]
	SecretFields        map[string]*ui.Signal[string]
	BoolFields          map[string]*ui.Signal[bool]
	EnumFields          map[string]*ui.Signal[string]
	AllowedSenders      *ui.Signal[[]string]
	NewSenderInput      *ui.Signal[string]
	DefaultBotID        *ui.Signal[string]
	BotSessionMode      *ui.Signal[string]
	ReplyTimeoutMinutes *ui.Signal[int]
	Busy                *ui.Signal[bool]
	Feedback            *ui.Signal[ChannelFeedback]
	Pairing             *ui.Signal[ChannelPairingResult]
	PairingCopied       *ui.Signal[bool]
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
	BotPlugins          *ui.Signal[[]BotPluginSummary]
	BotPluginsBusy      *ui.Signal[map[string]bool]
	BotPluginsError     *ui.Signal[string]
	FactoryStatus       *ui.Signal[FactoryPluginStatus]
	FactoryBusy         *ui.Signal[bool]
	FactoryFeedback     *ui.Signal[FactoryFeedback]
	FactoryPricingPath  *ui.Signal[string]
	FactoryAdvancedOpen *ui.Signal[bool]
	channelDrafts       map[string]*ChannelCardDraft
	factorySeq          atomic.Uint64
	factorySyncMu       sync.Mutex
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
		BotPlugins:          ui.NewSignalFunc[[]BotPluginSummary](nil, nil),
		BotPluginsBusy:      ui.NewSignalFunc[map[string]bool](nil, nil),
		BotPluginsError:     ui.NewSignal(""),
		FactoryStatus:       ui.NewSignal(FactoryPluginStatus{Installed: true, State: "disconnected"}),
		FactoryBusy:         ui.NewSignal(false),
		FactoryFeedback:     ui.NewSignal(FactoryFeedback{}),
		FactoryPricingPath:  ui.NewSignal(initial.EffectiveFactoryPlugin().PricingTablePath),
		FactoryAdvancedOpen: ui.NewSignal(false),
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

func hydrateFieldSignal[T comparable](fields map[string]*ui.Signal[T], key string, val T, force bool) {
	if sig, ok := fields[key]; !ok {
		fields[key] = ui.NewSignal(val)
	} else if force {
		sig.Set(val)
	}
}

// ChannelDraft returns or initializes the UI-thread form draft for ch.
func (st *State) ChannelDraft(ch ChannelPluginSummary) *ChannelCardDraft {
	return st.channelDraft(ch, false)
}

func (st *State) channelDraft(ch ChannelPluginSummary, force bool) *ChannelCardDraft {
	if st == nil {
		return nil
	}
	if st.channelDrafts == nil {
		st.channelDrafts = make(map[string]*ChannelCardDraft)
	}
	d := st.channelDrafts[ch.ID]
	if d == nil {
		d = &ChannelCardDraft{
			Initialized:         true,
			Enabled:             ui.NewSignal(ch.Enabled),
			TextFields:          make(map[string]*ui.Signal[string]),
			SecretFields:        make(map[string]*ui.Signal[string]),
			BoolFields:          make(map[string]*ui.Signal[bool]),
			EnumFields:          make(map[string]*ui.Signal[string]),
			AllowedSenders:      ui.NewSignalFunc(append([]string(nil), ch.AllowedSenders...), slices.Equal),
			NewSenderInput:      ui.NewSignal(""),
			DefaultBotID:        ui.NewSignal(strings.TrimSpace(ch.DefaultBotID)),
			BotSessionMode:      ui.NewSignal(config.NormalizeChannelBotSessionMode(ch.BotSessionMode)),
			ReplyTimeoutMinutes: ui.NewSignal(config.NormalizeChannelReplyTimeoutMinutes(ch.ReplyTimeoutMinutes)),
			Busy:                ui.NewSignal(false),
			Feedback:            ui.NewSignal(ChannelFeedback{}),
			Pairing:             ui.NewSignal(ChannelPairingResult{}),
			PairingCopied:       ui.NewSignal(false),
		}
		st.channelDrafts[ch.ID] = d
		force = false
	}
	hydrateChannelDraft(d, ch, force)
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
		if d.ReplyTimeoutMinutes != nil {
			d.ReplyTimeoutMinutes.Set(config.NormalizeChannelReplyTimeoutMinutes(ch.ReplyTimeoutMinutes))
		}
	}
	for _, f := range ch.ConfigSchema {
		raw, hasSetting := ch.Settings[f.Key]
		if !hasSetting {
			raw = f.Default
		}
		switch f.Type {
		case "secret":
			hydrateFieldSignal(d.SecretFields, f.Key, "", force)
		case "bool":
			hydrateFieldSignal(d.BoolFields, f.Key, parseChannelFieldBool(raw), force)
		case "enum":
			ev := strings.TrimSpace(formatChannelFieldString(raw))
			if ev == "" && len(f.Enum) > 0 {
				ev = f.Enum[0]
			}
			hydrateFieldSignal(d.EnumFields, f.Key, ev, force)
		default:
			hydrateFieldSignal(d.TextFields, f.Key, formatChannelFieldString(raw), force)
		}
	}
}

// SyncChannels replaces the channel plugin list on the UI thread; forceHydrate resets form drafts from server state.
func (st *State) SyncChannels(list []ChannelPluginSummary, forceHydrate bool) {
	if st == nil || st.Channels == nil {
		return
	}
	cloned := slices.Clone(list)
	for _, ch := range cloned {
		st.channelDraft(ch, forceHydrate)
	}
	st.Channels.Set(cloned)
}

// SyncChannelBotOptions updates the selectable NeoWarp Bot list for channel bindings on the UI thread.
func (st *State) SyncChannelBotOptions(list []ChannelBotOption) {
	if st == nil || st.ChannelBotOptions == nil {
		return
	}
	st.ChannelBotOptions.Set(slices.Clone(list))
}

// SyncBotPlugins replaces the discovered external Bot plugin list on the UI thread.
func (st *State) SyncBotPlugins(list []BotPluginSummary, errMsg string) {
	if st == nil {
		return
	}
	if st.BotPlugins != nil {
		st.BotPlugins.Set(slices.Clone(list))
	}
	if st.BotPluginsError != nil {
		st.BotPluginsError.Set(strings.TrimSpace(errMsg))
	}
}

// UpdateBotPlugin replaces one plugin entry in BotPlugins on the UI thread.
func (st *State) UpdateBotPlugin(item BotPluginSummary) {
	if st == nil || st.BotPlugins == nil {
		return
	}
	next := slices.Clone(st.BotPlugins.Peek())
	replaced := false
	for i := range next {
		if next[i].ID == item.ID {
			next[i] = item
			replaced = true
			break
		}
	}
	if !replaced {
		next = append(next, item)
	}
	st.BotPlugins.Set(next)
}

// SetBotPluginBusy updates the busy state of one external Bot plugin card on the UI thread.
func (st *State) SetBotPluginBusy(pluginID string, busy bool) {
	if st == nil || st.BotPluginsBusy == nil {
		return
	}
	next := maps.Clone(st.BotPluginsBusy.Peek())
	id := strings.TrimSpace(pluginID)
	if busy {
		if next == nil {
			next = make(map[string]bool, 1)
		}
		next[id] = true
	} else {
		delete(next, id)
	}
	st.BotPluginsBusy.Set(next)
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
	next := slices.Clone(cur)
	for i := range next {
		if next[i].ID != cid {
			continue
		}
		if s := strings.TrimSpace(state); s != "" {
			next[i].State = s
		}
		next[i].StatusMessage = strings.TrimSpace(statusMessage)
		if latencyMs >= 0 {
			next[i].LatencyMs = latencyMs
		}
		st.Channels.Set(next)
		return
	}
}

func (st *State) lookupChannelDraft(channelID string) *ChannelCardDraft {
	if st == nil || st.channelDrafts == nil {
		return nil
	}
	return st.channelDrafts[strings.TrimSpace(channelID)]
}

// SetChannelBusy updates the busy spinner/disabled state for a channel card on the UI thread.
func (st *State) SetChannelBusy(channelID string, busy bool) {
	if d := st.lookupChannelDraft(channelID); d != nil && d.Busy != nil {
		d.Busy.Set(busy)
	}
}

// SetChannelFeedback updates inline save/test feedback for a channel card on the UI thread.
func (st *State) SetChannelFeedback(channelID, message string, isErr bool) {
	if d := st.lookupChannelDraft(channelID); d != nil && d.Feedback != nil {
		d.Feedback.Set(ChannelFeedback{Message: message, IsError: isErr})
	}
}

// SetChannelPairing updates the generated pairing code display for a channel card on the UI thread.
func (st *State) SetChannelPairing(channelID string, res ChannelPairingResult) {
	if d := st.lookupChannelDraft(channelID); d != nil && d.Pairing != nil {
		d.Pairing.Set(res)
		if d.PairingCopied != nil {
			d.PairingCopied.Set(false)
		}
	}
}

// SyncFactoryStatus updates the live Software Factory plugin status on the UI thread.
func (st *State) SyncFactoryStatus(status FactoryPluginStatus) {
	if st != nil && st.FactoryStatus != nil {
		st.FactoryStatus.Set(status)
	}
}

// SetFactoryBusy updates the busy state of the Software Factory plugin card on the UI thread.
func (st *State) SetFactoryBusy(busy bool) {
	if st != nil && st.FactoryBusy != nil {
		st.FactoryBusy.Set(busy)
	}
}

// SetFactoryFeedback updates inline save/refresh feedback for the Factory plugin card on the UI thread.
func (st *State) SetFactoryFeedback(message string, isErr bool) {
	if st != nil && st.FactoryFeedback != nil {
		st.FactoryFeedback.Set(FactoryFeedback{Message: strings.TrimSpace(message), IsError: isErr})
	}
}

// NextFactorySeq advances and returns the async status-refresh sequence token.
func (st *State) NextFactorySeq() uint64 {
	if st == nil {
		return 0
	}
	return st.factorySeq.Add(1)
}

// IsFactorySeqCurrent reports whether seq matches the latest Factory status-refresh token.
func (st *State) IsFactorySeqCurrent(seq uint64) bool {
	return st != nil && st.factorySeq.Load() == seq
}

// LockFactorySync serializes outbound factory.configure daemon RPCs per Settings State.
func (st *State) LockFactorySync() func() {
	if st == nil {
		return func() {}
	}
	st.factorySyncMu.Lock()
	return st.factorySyncMu.Unlock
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
	RefreshBotPlugins()
	ApplyBotPlugin(req BotPluginApplyRequest)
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
	RefreshFactoryPlugin()
	UpdateFactoryPluginConfig(cfg config.FactoryPluginConfig)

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
