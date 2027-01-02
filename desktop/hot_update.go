package desktop

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/desktop/boards"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	swarmui "github.com/Rycen7822/NeoWarp/desktop/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	"github.com/Rycen7822/NeoWarp/desktop/review"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/platform/sxs"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	EnvAppRoot       = "NEOWARP_ADE_APP_ROOT"
	EnvActiveVersion = "NEOWARP_ADE_ACTIVE_VERSION"
	EnvSwapPipe      = "NEOWARP_SWAP_PIPE"
	EnvSwapToken     = "NEOWARP_SWAP_TOKEN"
	EnvSwapV1PID     = "NEOWARP_SWAP_V1_PID"
	EnvSwapV1HWND    = "NEOWARP_SWAP_V1_HWND"

	hotSwapSchemaVersion                = 1
	defaultHotUpdatePollPeriod          = 1500 * time.Millisecond
	defaultHotUpdateWatchFallbackPeriod = 15 * time.Second
	defaultHotUpdateDebounce            = 300 * time.Millisecond
	defaultHotUpdateEventCoalesce       = 10 * time.Millisecond
	defaultPointerReadRetryGap          = 15 * time.Millisecond
	pointerReadMaxAttempts              = 3
	defaultHotSwapTimeout               = 15 * time.Second
	defaultDaemonPollPeriod             = 5 * time.Second
	defaultAutoSwapGrace                = 2 * time.Second
	defaultAutoSwapFailureCooldown      = 60 * time.Second
	maxAutoSwapFailureCooldown          = 10 * time.Minute
	defaultAutoSwapMaxFailures          = 3
	maxSwapFrameBytes                   = 32 << 20
	maxPokeReadBytes                    = 128
)

type swapListener interface {
	Address() string
	Accept(ctx context.Context) (net.Conn, error)
	Close() error
}

type swapPhysRect struct {
	Left   int32 `json:"left"`
	Top    int32 `json:"top"`
	Right  int32 `json:"right"`
	Bottom int32 `json:"bottom"`
}

type swapWindowSnapshot struct {
	DIPX           int           `json:"dip_x"`
	DIPY           int           `json:"dip_y"`
	DIPW           int           `json:"dip_w"`
	DIPH           int           `json:"dip_h"`
	PhysRect       *swapPhysRect `json:"phys_rect,omitempty"`
	NormalRect     *swapPhysRect `json:"normal_rect,omitempty"`
	Maximized      bool          `json:"maximized,omitempty"`
	Minimized      bool          `json:"minimized,omitempty"`
	FullScreen     bool          `json:"fullscreen,omitempty"`
	Focused        bool          `json:"focused,omitempty"`
	SettingsActive bool          `json:"settings_active,omitempty"`
	UIZoom         float32       `json:"ui_zoom,omitempty"`
}

type swapChatTabEntry struct {
	ID           string `json:"id"`
	SessionID    string `json:"session_id"`
	Title        string `json:"title,omitempty"`
	ProjectID    string `json:"project_id,omitempty"`
	WorkspaceID  string `json:"workspace_id,omitempty"`
	EnvID        string `json:"env_id,omitempty"`
	WorkspaceDir string `json:"workspace_dir,omitempty"`
}

type swapBlankTabEntry struct {
	ID           string `json:"id"`
	Title        string `json:"title,omitempty"`
	ProjectID    string `json:"project_id,omitempty"`
	WorkspaceID  string `json:"workspace_id,omitempty"`
	EnvID        string `json:"env_id,omitempty"`
	WorkspaceDir string `json:"workspace_dir,omitempty"`
}

type swapPaneSwarmEntry struct {
	AppDataRoot       string `json:"app_data_root,omitempty"`
	ProviderSessionID string `json:"provider_session_id,omitempty"`
	AgyCmdSeen        bool   `json:"agy_cmd_seen,omitempty"`
}

type swapFindSnapshot struct {
	Open          bool   `json:"open,omitempty"`
	Query         string `json:"query,omitempty"`
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
	UseRegex      bool   `json:"use_regex,omitempty"`
}

type swapPreviewSnapshot struct {
	Link      preview.ResolvedLink `json:"link,omitempty"`
	ZoomScale float32              `json:"zoom_scale,omitempty"`
	WordWrap  bool                 `json:"word_wrap,omitempty"`
	Editable  bool                 `json:"editable,omitempty"`
}

type swapReviewSnapshot struct {
	ViewMode      review.ViewMode   `json:"view_mode,omitempty"`
	WrapLines     bool              `json:"wrap_lines,omitempty"`
	DiffLayout    editor.DiffLayout `json:"diff_layout"`
	WorktreeCards map[string]bool   `json:"worktree_cards,omitempty"`
	ToolCards     map[string]bool   `json:"tool_cards,omitempty"`
}

type swapFilesSnapshot struct {
	Root         string   `json:"root,omitempty"`
	SelectedPath string   `json:"selected_path,omitempty"`
	FilterQuery  string   `json:"filter_query,omitempty"`
	ExpandedDirs []string `json:"expanded_dirs,omitempty"`
}

type swapSettingsSnapshot struct {
	Open     bool               `json:"open,omitempty"`
	Active   bool               `json:"active,omitempty"`
	Section  settingsui.Section `json:"section,omitempty"`
	Search   string             `json:"search,omitempty"`
	KBSearch string             `json:"kb_search,omitempty"`
	ScrollY  float32            `json:"scroll_y,omitempty"`
}

type guiHealthStamp struct {
	Version string `json:"version,omitempty"`
	PID     int    `json:"pid"`
	ReadyAt string `json:"ready_at"`
	Swapped bool   `json:"swapped,omitempty"`
}

// HotSwapManifest transfers transient UI, workspace, board, chat, and livestream state from v1 to v2.
type HotSwapManifest struct {
	SchemaVersion int `json:"schema_version"`

	Window swapWindowSnapshot `json:"window"`

	TabOrder            []string                         `json:"tab_order,omitempty"`
	ChatTabs            []swapChatTabEntry               `json:"chat_tabs,omitempty"`
	BlankTabs           []swapBlankTabEntry              `json:"blank_tabs,omitempty"`
	ActiveChatTab       string                           `json:"active_chat_tab,omitempty"`
	ActiveBlankTab      string                           `json:"active_blank_tab,omitempty"`
	FactoryTabOpen      bool                             `json:"factory_tab_open,omitempty"`
	FactoryTabActive    bool                             `json:"factory_tab_active,omitempty"`
	FactorySelectedID   string                           `json:"factory_selected_id,omitempty"`
	ActiveTerminalTabID string                           `json:"active_terminal_tab_id,omitempty"`
	NewTabScope         string                           `json:"new_tab_scope,omitempty"`
	TabWorkspace        map[string]tabWorkspaceBinding   `json:"tab_workspace,omitempty"`
	ChatBindings        map[string]tabWorkspaceBinding   `json:"chat_bindings,omitempty"`
	SplitChatID         string                           `json:"split_chat_id,omitempty"`
	PaneSwarms          map[string]swapPaneSwarmEntry    `json:"pane_swarms,omitempty"`
	SwarmStates         map[string]swarmui.PanelSnapshot `json:"swarm_states,omitempty"`

	Workspace workspace.WorkspaceHandoffState `json:"workspace"`

	ViewMode      ViewMode                    `json:"view_mode,omitempty"`
	InspectorPane InspectorPane               `json:"inspector_pane,omitempty"`
	SplitPercent  float32                     `json:"split_percent,omitempty"`
	SplitDir      termcontract.SplitDirection `json:"split_dir,omitempty"`
	SplitSwapped  bool                        `json:"split_swapped,omitempty"`
	InspectorURI  string                      `json:"inspector_uri,omitempty"`
	DiffCompare   review.ComparisonMode       `json:"diff_compare,omitempty"`
	DiffBaseRef   string                      `json:"diff_base_ref,omitempty"`
	Find          *swapFindSnapshot           `json:"find,omitempty"`
	Preview       *swapPreviewSnapshot        `json:"preview,omitempty"`
	Review        *swapReviewSnapshot         `json:"review,omitempty"`
	Files         *swapFilesSnapshot          `json:"files,omitempty"`
	Settings      *swapSettingsSnapshot       `json:"settings,omitempty"`

	LeftOpen              bool                  `json:"left_open,omitempty"`
	LeftWidth             float32               `json:"left_width,omitempty"`
	LeftPane              LeftPane              `json:"left_pane,omitempty"`
	BotsCollapsed         bool                  `json:"bots_collapsed,omitempty"`
	BotsSplitPercent      float32               `json:"bots_split_percent,omitempty"`
	FactoriesCollapsed    bool                  `json:"factories_collapsed,omitempty"`
	FactoriesSplitPercent float32               `json:"factories_split_percent,omitempty"`
	ProjectsCollapsed     bool                  `json:"projects_collapsed,omitempty"`
	CollapsedProjects     []string              `json:"collapsed_projects,omitempty"`
	SelectedBotID         string                `json:"selected_bot_id,omitempty"`
	Bots                  []botsui.BotSummary   `json:"bots,omitempty"`
	CollapsedBots         []string              `json:"collapsed_bots,omitempty"`
	RightOpen             bool                  `json:"right_open,omitempty"`
	RightWidth            float32               `json:"right_width,omitempty"`
	RightExpanded         bool                  `json:"right_expanded,omitempty"`
	RightPane             RightPane             `json:"right_pane,omitempty"`
	BoardDock             boards.DockSnapshot   `json:"board_dock,omitempty"`
	DeclarativeView       *viewsv1.ViewEnvelope `json:"declarative_view,omitempty"`

	DrainingDaemons    []DrainingDaemonInfo                     `json:"draining_daemons,omitempty"`
	ChatSessions       map[string]chatui.SessionHandoffSnapshot `json:"chat_sessions,omitempty"`
	ProjectsCatalog    *rpcv1.CatalogSnapshot                   `json:"projects_catalog,omitempty"`
	ProjectsShowHidden bool                                     `json:"projects_show_hidden,omitempty"`
	Livestream         livestream.RegistrySnapshot              `json:"livestream,omitempty"`
}

type swapAuthRequest struct {
	Token string `json:"token"`
	PID   int    `json:"pid"`
}

type swapManifestEnvelope struct {
	OK       bool            `json:"ok"`
	Error    string          `json:"error,omitempty"`
	Manifest HotSwapManifest `json:"manifest"`
}

type swapReadyAck struct {
	OK    bool   `json:"ok"`
	PID   int    `json:"pid"`
	Error string `json:"error,omitempty"`
}

type incomingHotSwap struct {
	conn     net.Conn
	manifest HotSwapManifest
	v1PID    int
	v1HWND   uintptr
	ackOnce  sync.Once
}

func readSwapJSONLine(r *bufio.Reader, out any) error {
	line, err := readBoundedLine(r, maxSwapFrameBytes)
	if err != nil {
		return err
	}
	return json.Unmarshal(line, out)
}

func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		if len(buf)+len(chunk) > limit {
			return nil, fmt.Errorf("swap: frame exceeds %d bytes", limit)
		}
		buf = append(buf, chunk...)
		if !isPrefix {
			return buf, nil
		}
	}
}

func writeSwapJSONLine(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.Write(raw)
	return err
}

func hasIncomingHotSwapEnv() bool {
	return strings.TrimSpace(os.Getenv(EnvSwapPipe)) != "" &&
		strings.TrimSpace(os.Getenv(EnvSwapToken)) != ""
}

func acceptIncomingHotSwap(ctx context.Context) (*incomingHotSwap, error) {
	addr := strings.TrimSpace(os.Getenv(EnvSwapPipe))
	token := strings.TrimSpace(os.Getenv(EnvSwapToken))
	if addr == "" || token == "" {
		return nil, nil
	}
	v1PID, _ := strconv.Atoi(strings.TrimSpace(os.Getenv(EnvSwapV1PID)))
	v1HWNDVal, _ := strconv.ParseUint(strings.TrimSpace(os.Getenv(EnvSwapV1HWND)), 10, 64)
	_ = os.Unsetenv(EnvSwapPipe)
	_ = os.Unsetenv(EnvSwapToken)
	_ = os.Unsetenv(EnvSwapV1PID)
	_ = os.Unsetenv(EnvSwapV1HWND)

	dialCtx, cancel := boundedRPCCtx(ctx, 10*time.Second)
	defer cancel()
	conn, err := dialSwapEndpoint(dialCtx, addr)
	if err != nil {
		return nil, fmt.Errorf("swap: dial v1 endpoint: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(defaultHotSwapTimeout))
	if err := writeSwapJSONLine(conn, swapAuthRequest{Token: token, PID: os.Getpid()}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("swap: send auth: %w", err)
	}
	var env swapManifestEnvelope
	if err := readSwapJSONLine(bufio.NewReaderSize(conn, 64<<10), &env); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("swap: read manifest: %w", err)
	}
	if !env.OK {
		_ = conn.Close()
		return nil, fmt.Errorf("swap: rejected by v1: %s", env.Error)
	}
	return &incomingHotSwap{
		conn:     conn,
		manifest: env.Manifest,
		v1PID:    v1PID,
		v1HWND:   uintptr(v1HWNDVal),
	}, nil
}

func (s *incomingHotSwap) SendReadyAck(ok bool, errMsg string) error {
	if s == nil || s.conn == nil {
		return nil
	}
	var sendErr error
	s.ackOnce.Do(func() {
		_ = s.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
		sendErr = writeSwapJSONLine(s.conn, swapReadyAck{
			OK:    ok,
			PID:   os.Getpid(),
			Error: errMsg,
		})
		_ = s.conn.Close()
	})
	return sendErr
}

func (s *incomingHotSwap) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	var err error
	s.ackOnce.Do(func() {
		err = s.conn.Close()
	})
	return err
}

type swapChildExit struct {
	code int
	err  error
}

type swapChildSpawnFunc func(appRoot string, env []string) (<-chan swapChildExit, error)

// HotUpdateController manages SxS current.json watching, overlap GUI hot swaps, and lazy neowarpd upgrades.
type HotUpdateController struct {
	sh *Shell

	mu                     sync.Mutex
	appRoot                string
	activeVersion          string
	activeExePath          string
	activeExeSize          int64
	activeExeMod           time.Time
	activeExeHash          string
	activeExeHashed        bool
	started                bool
	stopped                bool
	cancel                 context.CancelFunc
	doneCh                 chan struct{}
	watchReady             chan struct{}
	autoSwapWakeCh         chan struct{}
	lastModTime            time.Time
	lastSize               int64
	hasLastStat            bool
	lastPokeModTime        time.Time
	lastPokeSize           int64
	lastPokeContent        string
	hasLastPokeStat        bool
	pendingTarget          *sxs.ResolvedTarget
	pendingDetectedAt      time.Time
	failedVersions         map[string]bool
	swapInFlight           bool
	scheduledSwapTimer     *time.Timer
	rollbackInProgress     bool
	recheckAfterSwap       bool
	autoSwapCooldownUntil  time.Time
	autoSwapConsecFailures int

	pollPeriod          time.Duration
	debouncePeriod      time.Duration
	eventCoalesce       time.Duration
	retryGap            time.Duration
	swapTimeout         time.Duration
	daemonPollGap       time.Duration
	autoSwapGrace       time.Duration
	autoSwapCooldown    time.Duration
	autoSwapMaxFailures int

	nowFn            func() time.Time
	windowFocusedFn  func() bool
	spawnChild       swapChildSpawnFunc
	rollbackRunner   func(appRoot string) error
	stagedDaemonHash func() (string, error)
	visualSettleFn   func()
	closeForSwapFn   func() error

	autoSwapEvalQueued atomic.Bool

	daemonMu          sync.Mutex
	daemonPollCancel  context.CancelFunc
	daemonPollGen     uint64
	daemonUpgradeBusy atomic.Int32
	daemonUpgrading   atomic.Bool
	stagedHashPath    string
	stagedHashMod     time.Time
	stagedHashSize    int64
	stagedHashValue   string

	updateAvailable        *ui.Signal[bool]
	availableVersion       *ui.Signal[string]
	swapInFlightSig        *ui.Signal[bool]
	daemonUpgradePending   *ui.Signal[bool]
	daemonUpgradeBusyCount *ui.Signal[int]
	terminalGuardOpen      *ui.Signal[bool]
	terminalGuardItems     *ui.Signal[[]workspace.ActiveTerminalSummary]
	daemonConfirmOpen      *ui.Signal[bool]
}

func newHotUpdateController(sh *Shell) *HotUpdateController {
	appRoot := strings.TrimSpace(os.Getenv(EnvAppRoot))
	activeVer := firstNonEmptyString(
		strings.TrimSpace(os.Getenv(EnvActiveVersion)),
		sh.cfg.AppVersion,
		buildinfo.Version,
	)
	return &HotUpdateController{
		sh:                     sh,
		appRoot:                appRoot,
		activeVersion:          activeVer,
		failedVersions:         make(map[string]bool),
		autoSwapWakeCh:         make(chan struct{}, 1),
		debouncePeriod:         defaultHotUpdateDebounce,
		eventCoalesce:          defaultHotUpdateEventCoalesce,
		retryGap:               defaultPointerReadRetryGap,
		swapTimeout:            defaultHotSwapTimeout,
		daemonPollGap:          defaultDaemonPollPeriod,
		autoSwapGrace:          defaultAutoSwapGrace,
		autoSwapCooldown:       defaultAutoSwapFailureCooldown,
		autoSwapMaxFailures:    defaultAutoSwapMaxFailures,
		updateAvailable:        ui.NewSignal(false),
		availableVersion:       ui.NewSignal(""),
		swapInFlightSig:        ui.NewSignal(false),
		daemonUpgradePending:   ui.NewSignal(false),
		daemonUpgradeBusyCount: ui.NewSignal(0),
		terminalGuardOpen:      ui.NewSignal(false),
		terminalGuardItems:     ui.NewSignalFunc[[]workspace.ActiveTerminalSummary](nil, nil),
		daemonConfirmOpen:      ui.NewSignal(false),
	}
}

// Start activates current.json watching only when NEOWARP_ADE_APP_ROOT is configured.
func (hc *HotUpdateController) Start() {
	if hc == nil {
		return
	}
	hc.mu.Lock()
	if hc.started || hc.stopped || strings.TrimSpace(hc.appRoot) == "" {
		hc.mu.Unlock()
		return
	}
	parent := context.Background()
	if hc.sh != nil && hc.sh.lifeCtx != nil {
		parent = hc.sh.lifeCtx
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	ready := make(chan struct{})
	hc.started = true
	hc.cancel = cancel
	hc.doneCh = done
	hc.watchReady = ready
	hc.mu.Unlock()

	go func() {
		defer close(done)
		hc.watchLoop(ctx, ready)
	}()
}

// Stop terminates current.json watching and any background daemon-upgrade polling.
func (hc *HotUpdateController) Stop() {
	if hc == nil {
		return
	}
	hc.stopDaemonUpgradePoll()
	hc.autoSwapEvalQueued.Store(false)
	hc.mu.Lock()
	hc.stopped = true
	if hc.scheduledSwapTimer != nil {
		hc.scheduledSwapTimer.Stop()
		hc.scheduledSwapTimer = nil
	}
	cancel := hc.cancel
	done := hc.doneCh
	hc.cancel = nil
	hc.doneCh = nil
	hc.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// UpdateAvailable reports whether a verified newer version is ready to hot swap.
func (hc *HotUpdateController) UpdateAvailable() (bool, string) {
	if hc == nil {
		return false, ""
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.pendingTarget == nil {
		return false, ""
	}
	return true, hc.pendingTarget.Version
}

// IsVersionFailed reports whether version is marked poisoned by a prior failed swap.
func (hc *HotUpdateController) IsVersionFailed(version string) bool {
	if hc == nil {
		return false
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	return hc.failedVersions[strings.TrimSpace(version)]
}

// NotifyAutoSwapPolicyChanged wakes the watcher to re-evaluate silent auto-swap eligibility.
func (hc *HotUpdateController) NotifyAutoSwapPolicyChanged() {
	if hc == nil {
		return
	}
	hc.mu.Lock()
	hc.wakeAutoSwapLocked()
	hc.mu.Unlock()
}

// AutoSwapCircuitOpen reports whether consecutive swap failures tripped the silent auto-swap circuit breaker.
func (hc *HotUpdateController) AutoSwapCircuitOpen() bool {
	if hc == nil {
		return false
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	return hc.autoSwapConsecFailures >= hc.effectiveAutoSwapMaxFailuresLocked()
}

func (hc *HotUpdateController) nowLocked() time.Time {
	if hc.nowFn != nil {
		return hc.nowFn()
	}
	return time.Now()
}

func (hc *HotUpdateController) effectiveAutoSwapGraceLocked() time.Duration {
	if hc.autoSwapGrace < 0 {
		return 0
	}
	return hc.autoSwapGrace
}

func (hc *HotUpdateController) effectiveAutoSwapCooldownLocked() time.Duration {
	if hc.autoSwapCooldown < 0 {
		return 0
	}
	return hc.autoSwapCooldown
}

func (hc *HotUpdateController) effectiveAutoSwapMaxFailuresLocked() int {
	if hc.autoSwapMaxFailures <= 0 {
		return defaultAutoSwapMaxFailures
	}
	return hc.autoSwapMaxFailures
}

func (hc *HotUpdateController) wakeAutoSwapLocked() {
	if hc.autoSwapWakeCh == nil {
		return
	}
	select {
	case hc.autoSwapWakeCh <- struct{}{}:
	default:
	}
}

func (hc *HotUpdateController) isAutoSwapEnabled() bool {
	if hc == nil || hc.sh == nil {
		return false
	}
	return hc.sh.Settings().HotUpdateAutoSwap
}

func readPokeFileSnapshot(pokePath string) (time.Time, int64, string, bool) {
	if pokePath == "" {
		return time.Time{}, 0, "", false
	}
	info, err := os.Stat(pokePath)
	if err != nil || info.IsDir() {
		return time.Time{}, 0, "", false
	}
	f, err := os.Open(pokePath)
	if err != nil {
		return info.ModTime(), info.Size(), "", true
	}
	defer func() { _ = f.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(f, maxPokeReadBytes))
	return info.ModTime(), info.Size(), string(raw), true
}

func (hc *HotUpdateController) syncWatchSnapshot(ptrPath, pokePath string) {
	ptrInfo, ptrErr := os.Stat(ptrPath)
	pokeMod, pokeSize, pokeBody, pokeOK := readPokeFileSnapshot(pokePath)

	hc.mu.Lock()
	if ptrErr == nil && !ptrInfo.IsDir() {
		hc.lastModTime = ptrInfo.ModTime()
		hc.lastSize = ptrInfo.Size()
		hc.hasLastStat = true
	}
	if pokeOK {
		hc.lastPokeModTime = pokeMod
		hc.lastPokeSize = pokeSize
		hc.lastPokeContent = pokeBody
		hc.hasLastPokeStat = true
	}
	hc.mu.Unlock()
}

func (hc *HotUpdateController) detectWatchChanges(ptrPath, pokePath string) (ptrChanged, pokeChanged bool) {
	ptrInfo, ptrErr := os.Stat(ptrPath)
	pokeMod, pokeSize, pokeBody, pokeOK := readPokeFileSnapshot(pokePath)

	hc.mu.Lock()
	if ptrErr == nil && !ptrInfo.IsDir() {
		if !hc.hasLastStat || !ptrInfo.ModTime().Equal(hc.lastModTime) || ptrInfo.Size() != hc.lastSize {
			hc.lastModTime = ptrInfo.ModTime()
			hc.lastSize = ptrInfo.Size()
			hc.hasLastStat = true
			ptrChanged = true
		}
	}
	if pokeOK {
		if !hc.hasLastPokeStat ||
			!pokeMod.Equal(hc.lastPokeModTime) ||
			pokeSize != hc.lastPokeSize ||
			pokeBody != hc.lastPokeContent {
			hc.lastPokeModTime = pokeMod
			hc.lastPokeSize = pokeSize
			hc.lastPokeContent = pokeBody
			hc.hasLastPokeStat = true
			pokeChanged = true
		}
	}
	hc.mu.Unlock()
	return ptrChanged, pokeChanged
}

func (hc *HotUpdateController) watchLoop(ctx context.Context, ready chan struct{}) {
	hc.mu.Lock()
	configuredPeriod := hc.pollPeriod
	debounce := hc.debouncePeriod
	coalesce := hc.eventCoalesce
	appRoot := hc.appRoot
	wakeCh := hc.autoSwapWakeCh
	hc.mu.Unlock()
	basePeriod := configuredPeriod
	if basePeriod <= 0 {
		basePeriod = defaultHotUpdatePollPeriod
	}
	if coalesce < 0 {
		coalesce = 0
	}
	ptrPath := filepath.Join(appRoot, sxs.PointerFileName)
	pokePath := sxs.UpdatePokePath(appRoot)

	watchCh, _ := sxs.WatchUpdateDir(ctx, appRoot)
	defer func() {
		if watchCh != nil {
			for range watchCh {
			}
		}
	}()

	hc.syncWatchSnapshot(ptrPath, pokePath)
	_, _ = hc.CheckNow()

	var autoTimer *time.Timer
	var autoTimerC <-chan time.Time
	stopAutoTimer := func() {
		if autoTimer != nil {
			if !autoTimer.Stop() {
				select {
				case <-autoTimer.C:
				default:
				}
			}
			autoTimer = nil
			autoTimerC = nil
		}
	}
	defer stopAutoTimer()

	rearmAutoSwapTimer := func() {
		stopAutoTimer()
		delay, ok := hc.nextAutoSwapDelay()
		if !ok {
			return
		}
		if delay <= 0 {
			hc.scheduleAutoSwapEvalOnUI()
			return
		}
		autoTimer = time.NewTimer(delay)
		autoTimerC = autoTimer.C
	}
	rearmAutoSwapTimer()

	tickerPeriod := basePeriod
	if configuredPeriod <= 0 && watchCh != nil {
		tickerPeriod = defaultHotUpdateWatchFallbackPeriod
	}
	ticker := time.NewTicker(tickerPeriod)
	defer ticker.Stop()

	if ready != nil {
		close(ready)
	}

	disableWatch := func() {
		watchCh = nil
		if tickerPeriod != basePeriod {
			tickerPeriod = basePeriod
			ticker.Reset(basePeriod)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-watchCh:
			if !ok {
				disableWatch()
				continue
			}
			ptrChanged, pokeChanged := hc.detectWatchChanges(ptrPath, pokePath)
			if !ptrChanged && !pokeChanged {
				continue
			}
			if !pokeChanged && coalesce > 0 {
				wait := coalesce
				if debounce > 0 && debounce < wait {
					wait = debounce
				}
				t := time.NewTimer(wait)
				settled := false
				for !settled {
					select {
					case <-ctx.Done():
						t.Stop()
						return
					case <-t.C:
						settled = true
					case _, wok := <-watchCh:
						if !wok {
							disableWatch()
							continue
						}
						_, pChg := hc.detectWatchChanges(ptrPath, pokePath)
						if pChg {
							t.Stop()
							settled = true
						}
					}
				}
			}
			_, _ = hc.CheckNow()
			rearmAutoSwapTimer()
		case <-wakeCh:
			rearmAutoSwapTimer()
		case <-autoTimerC:
			autoTimer = nil
			autoTimerC = nil
			hc.scheduleAutoSwapEvalOnUI()
		case <-ticker.C:
			ptrChanged, pokeChanged := hc.detectWatchChanges(ptrPath, pokePath)
			if ptrChanged || pokeChanged {
				if !pokeChanged && debounce > 0 {
					t := time.NewTimer(debounce)
					select {
					case <-ctx.Done():
						t.Stop()
						return
					case <-t.C:
					}
				}
				_, _ = hc.CheckNow()
				rearmAutoSwapTimer()
				continue
			}
			if autoTimer == nil {
				if delay, ok := hc.nextAutoSwapDelay(); ok {
					if delay <= 0 {
						hc.scheduleAutoSwapEvalOnUI()
					} else {
						autoTimer = time.NewTimer(delay)
						autoTimerC = autoTimer.C
					}
				}
			}
		}
	}
}

func (hc *HotUpdateController) readCurrentPointerWithRetry(appRoot string) (sxs.CurrentPointer, error) {
	hc.mu.Lock()
	gap := hc.retryGap
	hc.mu.Unlock()
	if gap <= 0 {
		gap = defaultPointerReadRetryGap
	}
	var lastErr error
	for attempt := range pointerReadMaxAttempts {
		ptr, err := sxs.ReadCurrentPointer(appRoot)
		if err == nil {
			return ptr, nil
		}
		lastErr = err
		if attempt+1 < pointerReadMaxAttempts {
			time.Sleep(gap)
		}
	}
	return sxs.CurrentPointer{}, lastErr
}

func isRunningTargetExe(appRoot string, ptr sxs.CurrentPointer) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	exeInfo, err := os.Stat(exe)
	if err != nil || exeInfo.IsDir() {
		return false
	}
	targetPath := filepath.Join(appRoot, sxs.VersionsDirName, ptr.Version, ptr.TargetExe)
	targetInfo, err := os.Stat(targetPath)
	if err != nil || targetInfo.IsDir() {
		return false
	}
	return os.SameFile(exeInfo, targetInfo)
}

func (hc *HotUpdateController) currentExeHash() string {
	hc.mu.Lock()
	if hc.activeExeHashed && hc.activeExePath == "" {
		h := hc.activeExeHash
		hc.mu.Unlock()
		return h
	}
	cachedPath := hc.activeExePath
	cachedSize := hc.activeExeSize
	cachedMod := hc.activeExeMod
	cachedHash := hc.activeExeHash
	hc.mu.Unlock()

	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	info, err := os.Stat(exe)
	if err != nil || info.IsDir() {
		return ""
	}
	if cachedPath == exe && cachedHash != "" &&
		cachedSize == info.Size() && cachedMod.Equal(info.ModTime()) {
		return cachedHash
	}
	digest, herr := sxs.FileSHA256(exe)
	if herr != nil {
		return ""
	}
	hc.mu.Lock()
	if !(hc.activeExeHashed && hc.activeExePath == "") {
		hc.activeExePath = exe
		hc.activeExeSize = info.Size()
		hc.activeExeMod = info.ModTime()
		hc.activeExeHash = digest
		hc.activeExeHashed = true
	}
	hc.mu.Unlock()
	return digest
}

// CheckNow inspects current.json with retry and SHA-256 verification and updates hot-update availability.
func (hc *HotUpdateController) CheckNow() (bool, error) {
	if hc == nil {
		return false, nil
	}
	hc.mu.Lock()
	appRoot := strings.TrimSpace(hc.appRoot)
	if appRoot == "" || hc.stopped {
		hc.mu.Unlock()
		return false, nil
	}
	if hc.swapInFlight {
		hc.recheckAfterSwap = true
		hc.mu.Unlock()
		return false, nil
	}
	activeVer := hc.activeVersion
	manualHash := hc.activeExeHashed && hc.activeExePath == ""
	activeHash := ""
	if manualHash {
		activeHash = hc.activeExeHash
	}
	hc.mu.Unlock()

	ptr, err := hc.readCurrentPointerWithRetry(appRoot)
	if err != nil {
		return false, err
	}
	if ptr.Version == activeVer {
		if manualHash {
			if activeHash == "" || strings.EqualFold(ptr.TargetExeSHA256, activeHash) {
				hc.setPendingTarget(nil)
				return false, nil
			}
		} else if isRunningTargetExe(appRoot, ptr) {
			hc.setPendingTarget(nil)
			return false, nil
		} else {
			activeHash = hc.currentExeHash()
			if activeHash == "" || strings.EqualFold(ptr.TargetExeSHA256, activeHash) {
				hc.setPendingTarget(nil)
				return false, nil
			}
		}
	}

	hc.mu.Lock()
	poisoned := hc.failedVersions[ptr.Version]
	hc.mu.Unlock()
	if poisoned {
		hc.setPendingTarget(nil)
		return false, nil
	}

	resolved, err := sxs.ResolveAndVerify(appRoot, ptr)
	if err != nil {
		return false, err
	}
	hc.setPendingTarget(&resolved)
	return true, nil
}

func (hc *HotUpdateController) setPendingTarget(target *sxs.ResolvedTarget) {
	hc.mu.Lock()
	switch {
	case target == nil:
		hc.pendingTarget = nil
		hc.pendingDetectedAt = time.Time{}
	case hc.pendingTarget == nil ||
		hc.pendingTarget.Version != target.Version ||
		!strings.EqualFold(hc.pendingTarget.Pointer.TargetExeSHA256, target.Pointer.TargetExeSHA256):
		hc.pendingTarget = target
		hc.pendingDetectedAt = hc.nowLocked()
	default:
		hc.pendingTarget = target
	}
	hc.wakeAutoSwapLocked()
	hc.mu.Unlock()

	if target != nil {
		hc.clearDaemonUpgradePending()
	}
	avail := target != nil
	ver := ""
	if target != nil {
		ver = target.Version
	}
	if hc.sh != nil {
		hc.sh.postSurfaceUI(func() {
			if hc.availableVersion != nil {
				hc.availableVersion.Set(ver)
			}
			if hc.updateAvailable != nil {
				hc.updateAvailable.Set(avail)
			}
		})
	}
}

func (hc *HotUpdateController) targetPTYProtocolVersionLocked() int {
	if hc != nil && hc.pendingTarget != nil && hc.pendingTarget.Pointer.PTYProtocolVersion > 0 {
		return hc.pendingTarget.Pointer.PTYProtocolVersion
	}
	return ptyhost.ProtocolVersion
}

// HasInterruptibleTerminalWork reports active terminal panes incompatible with the pending target's PTY protocol.
func (hc *HotUpdateController) HasInterruptibleTerminalWork() []workspace.ActiveTerminalSummary {
	if hc == nil || hc.sh == nil || hc.sh.workspace == nil {
		return nil
	}
	hc.mu.Lock()
	targetProto := hc.targetPTYProtocolVersionLocked()
	hc.mu.Unlock()
	return hc.interruptibleTerminalWorkForTarget(targetProto)
}

func (hc *HotUpdateController) interruptibleTerminalWorkForTarget(targetProto int) []workspace.ActiveTerminalSummary {
	if hc == nil || hc.sh == nil || hc.sh.workspace == nil {
		return nil
	}
	if targetProto <= 0 {
		targetProto = ptyhost.ProtocolVersion
	}
	all := hc.sh.workspace.HasActiveTerminalWork()
	if len(all) == 0 {
		return nil
	}
	var out []workspace.ActiveTerminalSummary
	for _, item := range all {
		if !hc.paneSurvivesTargetPTYProtocol(item, targetProto) {
			item.SurvivesHotSwap = false
			out = append(out, item)
		}
	}
	return out
}

func (hc *HotUpdateController) paneSurvivesTargetPTYProtocol(
	item workspace.ActiveTerminalSummary,
	targetProto int,
) bool {
	if !item.SurvivesHotSwap {
		return false
	}
	sess := hc.sh.workspace.SessionForPane(item.PaneID)
	if sess == nil || sess.Closed() {
		return false
	}
	ref, ok := sess.HostRef()
	if !ok {
		return false
	}
	paneProto := ref.ProtocolVersion
	if paneProto <= 0 {
		paneProto = ptyhost.ProtocolVersion
	}
	return paneProto == targetProto
}

func (hc *HotUpdateController) nextAutoSwapDelay() (time.Duration, bool) {
	if !hc.isAutoSwapEnabled() {
		return 0, false
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.stopped || hc.swapInFlight || hc.rollbackInProgress || hc.pendingTarget == nil {
		return 0, false
	}
	if hc.failedVersions[hc.pendingTarget.Version] {
		return 0, false
	}
	if hc.autoSwapConsecFailures >= hc.effectiveAutoSwapMaxFailuresLocked() {
		return 0, false
	}
	now := hc.nowLocked()
	var readyAt time.Time
	grace := hc.effectiveAutoSwapGraceLocked()
	if !hc.pendingDetectedAt.IsZero() && grace > 0 {
		readyAt = hc.pendingDetectedAt.Add(grace)
	}
	if !hc.autoSwapCooldownUntil.IsZero() && hc.autoSwapCooldownUntil.After(readyAt) {
		readyAt = hc.autoSwapCooldownUntil
	}
	if readyAt.IsZero() || !now.Before(readyAt) {
		return 0, true
	}
	return readyAt.Sub(now), true
}

func (hc *HotUpdateController) scheduleAutoSwapEvalOnUI() {
	if hc == nil || hc.sh == nil || hc.sh.closed.Load() {
		return
	}
	if !hc.autoSwapEvalQueued.CompareAndSwap(false, true) {
		return
	}
	hc.sh.postSurfaceUI(func() {
		hc.autoSwapEvalQueued.Store(false)
		hc.tryAutoSwapOnUI()
	})
}

func (hc *HotUpdateController) isWindowFocusedOnUI() bool {
	if hc == nil || hc.sh == nil {
		return true
	}
	hc.mu.Lock()
	override := hc.windowFocusedFn
	hc.mu.Unlock()
	if override != nil {
		return override()
	}
	if hc.sh.windowPausedAtomic.Load() {
		return false
	}
	hc.sh.mu.RLock()
	win := hc.sh.win
	hc.sh.mu.RUnlock()
	if win != nil && !win.IsDestroyed() {
		return win.IsFocused()
	}
	if c := hc.sh.uiCtx.Live(); c != nil {
		return c.WindowActive().Peek()
	}
	return true
}

func (hc *HotUpdateController) hasActiveBlockingDialogOnUI() bool {
	if hc == nil || hc.sh == nil {
		return true
	}
	if hc.swapInFlightSig != nil && hc.swapInFlightSig.Peek() {
		return true
	}
	if hc.terminalGuardOpen != nil && hc.terminalGuardOpen.Peek() {
		return true
	}
	if hc.daemonConfirmOpen != nil && hc.daemonConfirmOpen.Peek() {
		return true
	}
	if hc.sh.confirmCloseOpen != nil && hc.sh.confirmCloseOpen.Peek() {
		return true
	}
	return false
}

func (hc *HotUpdateController) tryAutoSwapOnUI() bool {
	if hc == nil || hc.sh == nil || hc.sh.closed.Load() || hc.sh.IsClosingForHotSwap() {
		return false
	}
	if !hc.isAutoSwapEnabled() {
		return false
	}
	hc.mu.Lock()
	if hc.stopped || hc.swapInFlight || hc.rollbackInProgress || hc.pendingTarget == nil {
		hc.mu.Unlock()
		return false
	}
	if hc.failedVersions[hc.pendingTarget.Version] ||
		hc.autoSwapConsecFailures >= hc.effectiveAutoSwapMaxFailuresLocked() {
		hc.mu.Unlock()
		return false
	}
	now := hc.nowLocked()
	if !hc.autoSwapCooldownUntil.IsZero() && now.Before(hc.autoSwapCooldownUntil) {
		hc.mu.Unlock()
		return false
	}
	grace := hc.effectiveAutoSwapGraceLocked()
	if grace > 0 && !hc.pendingDetectedAt.IsZero() && now.Sub(hc.pendingDetectedAt) < grace {
		hc.mu.Unlock()
		return false
	}
	targetProto := hc.targetPTYProtocolVersionLocked()
	hc.mu.Unlock()

	if hc.hasActiveBlockingDialogOnUI() {
		return false
	}
	if hc.isWindowFocusedOnUI() {
		return false
	}
	if len(hc.interruptibleTerminalWorkForTarget(targetProto)) > 0 {
		return false
	}
	hc.StartHotSwap()
	return true
}

// TriggerHotSwap enforces the Terminal Activity Guard on the UI thread before initiating an overlap swap.
func (hc *HotUpdateController) TriggerHotSwap() {
	if hc == nil || hc.sh == nil {
		return
	}
	hc.mu.Lock()
	hasTarget := hc.pendingTarget != nil
	inFlight := hc.swapInFlight
	hc.mu.Unlock()
	if !hasTarget || inFlight {
		return
	}
	if active := hc.HasInterruptibleTerminalWork(); len(active) > 0 {
		if hc.terminalGuardItems != nil {
			hc.terminalGuardItems.Set(active)
		}
		if hc.terminalGuardOpen != nil {
			hc.terminalGuardOpen.Set(true)
		}
		return
	}
	hc.StartHotSwap()
}

func (hc *HotUpdateController) clearFailedVersions() {
	if hc == nil {
		return
	}
	hc.mu.Lock()
	clear(hc.failedVersions)
	hc.mu.Unlock()
}

func (hc *HotUpdateController) executeRemoteHotSwapOnUI(params rpcv1.DesktopHotSwapParams) rpcv1.DesktopHotSwapResult {
	if hc == nil || hc.sh == nil || hc.sh.closed.Load() {
		return rpcv1.DesktopHotSwapResult{OK: false, Message: "hot-update controller unavailable"}
	}
	hc.mu.Lock()
	stopped := hc.stopped
	inFlight := hc.swapInFlight
	scheduled := hc.scheduledSwapTimer != nil
	activeVer := hc.activeVersion
	var targetVer string
	if hc.pendingTarget != nil {
		targetVer = hc.pendingTarget.Version
	}
	hc.mu.Unlock()

	if stopped {
		return rpcv1.DesktopHotSwapResult{OK: false, ActiveVersion: activeVer, Message: "hot-update controller stopped"}
	}
	if inFlight {
		return rpcv1.DesktopHotSwapResult{
			OK: true, InFlight: true, ActiveVersion: activeVer, TargetVersion: targetVer,
			Message: "hot-swap already in progress",
		}
	}
	if scheduled {
		return rpcv1.DesktopHotSwapResult{
			OK: true, Triggered: true, Scheduled: true, InFlight: true,
			ActiveVersion: activeVer, TargetVersion: targetVer,
			Message: "hot-swap already scheduled",
		}
	}
	if targetVer == "" {
		if hc.tryTriggerDaemonOnlyUpgrade(params.Force) {
			return rpcv1.DesktopHotSwapResult{
				OK: true, Triggered: true, AlreadyCurrent: true,
				ActiveVersion: activeVer, TargetVersion: activeVer,
				Message: "desktop already current; triggered daemon upgrade",
			}
		}
		return rpcv1.DesktopHotSwapResult{
			OK: true, AlreadyCurrent: true, ActiveVersion: activeVer, TargetVersion: activeVer,
			Message: "desktop and daemon are already up to date",
		}
	}

	if !params.Force {
		if active := hc.HasInterruptibleTerminalWork(); len(active) > 0 {
			blocked := make([]string, 0, len(active))
			for _, item := range active {
				blocked = append(blocked, firstNonEmptyString(item.Title, item.TabID, item.PaneID))
			}
			return rpcv1.DesktopHotSwapResult{
				OK: false, ActiveVersion: activeVer, TargetVersion: targetVer,
				BlockedByTerms: blocked,
				Message:        "blocked by active unhosted terminals; pass --force to override",
			}
		}
	}

	delayMs := params.DelayMs
	if delayMs < 0 {
		delayMs = 0
	}
	if delayMs > 30000 {
		delayMs = 30000
	}
	if delayMs > 0 {
		hc.mu.Lock()
		if hc.stopped || hc.swapInFlight || hc.pendingTarget == nil {
			stillInFlight := hc.swapInFlight
			hc.mu.Unlock()
			return rpcv1.DesktopHotSwapResult{
				OK: true, InFlight: stillInFlight, ActiveVersion: activeVer, TargetVersion: targetVer,
			}
		}
		hc.scheduledSwapTimer = time.AfterFunc(time.Duration(delayMs)*time.Millisecond, func() {
			hc.sh.postSurfaceUI(func() {
				hc.runScheduledHotSwapOnUI(params.Force)
			})
		})
		hc.mu.Unlock()
		return rpcv1.DesktopHotSwapResult{
			OK: true, Triggered: true, Scheduled: true, DelayMs: delayMs,
			ActiveVersion: activeVer, TargetVersion: targetVer,
			Message: "hot-swap scheduled",
		}
	}

	hc.StartHotSwap()
	return rpcv1.DesktopHotSwapResult{
		OK: true, Triggered: true, ActiveVersion: activeVer, TargetVersion: targetVer,
		Message: "hot-swap started",
	}
}

func (hc *HotUpdateController) runScheduledHotSwapOnUI(force bool) {
	if hc == nil || hc.sh == nil || hc.sh.closed.Load() {
		return
	}
	hc.mu.Lock()
	hc.scheduledSwapTimer = nil
	ready := !hc.stopped && !hc.swapInFlight && hc.pendingTarget != nil
	hc.mu.Unlock()
	if !ready {
		return
	}
	if !force && len(hc.HasInterruptibleTerminalWork()) > 0 {
		return
	}
	hc.StartHotSwap()
}

func (hc *HotUpdateController) tryTriggerDaemonOnlyUpgrade(force bool) bool {
	if hc == nil || hc.sh == nil || hc.sh.wb == nil || hc.sh.wb.ade == nil || !hc.isCurrentActiveRelease() {
		return false
	}
	daemonHash := strings.TrimSpace(hc.sh.wb.ade.DaemonBinaryHash())
	if daemonHash == "" {
		return false
	}
	stagedHash, err := hc.computeStagedDaemonHash()
	if err != nil || strings.TrimSpace(stagedHash) == "" || strings.EqualFold(daemonHash, stagedHash) {
		return false
	}
	if force {
		go hc.drainAndUpgradeDaemon(true)
	} else {
		go hc.evaluateDaemonBinaryMismatch(daemonHash)
	}
	return true
}

// StartHotSwap initiates an authenticated overlap swap to the verified target version.
func (hc *HotUpdateController) StartHotSwap() {
	if hc == nil || hc.sh == nil {
		return
	}
	hc.mu.Lock()
	if hc.scheduledSwapTimer != nil {
		hc.scheduledSwapTimer.Stop()
		hc.scheduledSwapTimer = nil
	}
	if hc.swapInFlight || hc.pendingTarget == nil || hc.stopped {
		hc.mu.Unlock()
		return
	}
	target := *hc.pendingTarget
	appRoot := hc.appRoot
	activeVer := hc.activeVersion
	timeout := hc.swapTimeout
	spawnFn := hc.spawnChild
	rollbackFn := hc.rollbackRunner
	settleFn := hc.visualSettleFn
	closeSwapFn := hc.closeForSwapFn
	hc.swapInFlight = true
	hc.mu.Unlock()

	if timeout <= 0 {
		timeout = defaultHotSwapTimeout
	}
	if hc.terminalGuardOpen != nil {
		hc.terminalGuardOpen.Set(false)
	}
	if hc.swapInFlightSig != nil {
		hc.swapInFlightSig.Set(true)
	}

	manifest := hc.sh.captureHotSwapManifest()

	var v1HWND uintptr
	hc.sh.mu.RLock()
	if hc.sh.win != nil && !hc.sh.win.IsDestroyed() {
		v1HWND = hc.sh.win.NativeHandle()
	}
	hc.sh.mu.RUnlock()

	go func() {
		hc.sh.saveLayoutSnapshot(context.Background())
		hc.runHotSwap(target, appRoot, activeVer, false, manifest, v1HWND, timeout, spawnFn, rollbackFn, settleFn, closeSwapFn)
	}()
}

// StartSelfHotSwap initiates a v1-to-v1 self-swap of the current executable to apply restart-required GPU settings.
func (hc *HotUpdateController) StartSelfHotSwap() bool {
	if hc == nil || hc.sh == nil {
		return false
	}
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return false
	}
	hc.mu.Lock()
	if hc.swapInFlight || hc.stopped {
		hc.mu.Unlock()
		return false
	}
	appRoot := hc.appRoot
	activeVer := hc.activeVersion
	timeout := hc.swapTimeout
	spawnFn := hc.spawnChild
	rollbackFn := hc.rollbackRunner
	settleFn := hc.visualSettleFn
	closeSwapFn := hc.closeForSwapFn
	hc.swapInFlight = true
	hc.mu.Unlock()

	if timeout <= 0 {
		timeout = defaultHotSwapTimeout
	}
	if hc.terminalGuardOpen != nil {
		hc.terminalGuardOpen.Set(false)
	}
	if hc.swapInFlightSig != nil {
		hc.swapInFlightSig.Set(true)
	}

	target := sxs.ResolvedTarget{
		AppRoot:       appRoot,
		Version:       activeVer,
		VersionDir:    filepath.Dir(exe),
		TargetExe:     exe,
		GhosttyVTPath: strings.TrimSpace(os.Getenv("MYGO_GHOSTTY_VT")),
		ConPTYPath:    strings.TrimSpace(os.Getenv("NEOWARP_CONPTY_DLL")),
	}
	manifest := hc.sh.captureHotSwapManifest()

	var v1HWND uintptr
	hc.sh.mu.RLock()
	if hc.sh.win != nil && !hc.sh.win.IsDestroyed() {
		v1HWND = hc.sh.win.NativeHandle()
	}
	hc.sh.mu.RUnlock()

	go func() {
		hc.sh.saveLayoutSnapshot(context.Background())
		hc.runHotSwap(target, appRoot, activeVer, true, manifest, v1HWND, timeout, spawnFn, rollbackFn, settleFn, closeSwapFn)
	}()
	return true
}

func (hc *HotUpdateController) runHotSwap(
	target sxs.ResolvedTarget,
	appRoot, activeVer string,
	isSelfSwap bool,
	manifest HotSwapManifest,
	v1HWND uintptr,
	timeout time.Duration,
	spawnFn swapChildSpawnFunc,
	rollbackFn func(string) error,
	settleFn func(),
	closeSwapFn func() error,
) {
	if hc.sh.wb != nil && hc.sh.wb.ade != nil {
		hc.sh.wb.ade.SetDrainingForSwap(true)
	}
	hc.sh.stopUIWakeListener()

	rollback := func(reason string) {
		hc.mu.Lock()
		hc.rollbackInProgress = true
		hc.mu.Unlock()

		if !isSelfSwap && appRoot != "" && activeVer != "" && activeVer != target.Version {
			if target.Pointer.PreviousVersion != "" && target.Pointer.PreviousVersion == activeVer {
				if rollbackFn != nil {
					_ = rollbackFn(appRoot)
				} else {
					_ = defaultShimRollback(appRoot)
				}
			} else if rollbackFn != nil {
				_ = rollbackFn(appRoot)
			} else {
				_, _ = sxs.SwitchVersion(appRoot, activeVer, sxs.SwitchOptions{})
			}
		}

		hc.mu.Lock()
		if !isSelfSwap && target.Version != "" {
			hc.failedVersions[target.Version] = true
			hc.pendingTarget = nil
			hc.pendingDetectedAt = time.Time{}
			hc.autoSwapConsecFailures++
			if cooldown := hc.effectiveAutoSwapCooldownLocked(); cooldown > 0 {
				shift := min(hc.autoSwapConsecFailures-1, 4)
				backoff := cooldown << shift
				if backoff > maxAutoSwapFailureCooldown {
					backoff = maxAutoSwapFailureCooldown
				}
				hc.autoSwapCooldownUntil = hc.nowLocked().Add(backoff)
			}
		}
		hc.swapInFlight = false
		hc.rollbackInProgress = false
		needRecheck := hc.recheckAfterSwap
		hc.recheckAfterSwap = false
		hc.wakeAutoSwapLocked()
		hc.mu.Unlock()

		if hc.sh.wb != nil && hc.sh.wb.ade != nil {
			hc.sh.wb.ade.SetDrainingForSwap(false)
		}
		hc.sh.startUIWakeListener()

		hc.sh.postSurfaceUI(func() {
			if hc.swapInFlightSig != nil {
				hc.swapInFlightSig.Set(false)
			}
			if !isSelfSwap {
				if hc.updateAvailable != nil {
					hc.updateAvailable.Set(false)
				}
				if hc.availableVersion != nil {
					hc.availableVersion.Set("")
				}
			}
			if hc.sh.toasts != nil {
				hc.sh.toasts.Push(kit.ToastItem{
					Tone:    kit.ToastError,
					Title:   hc.sh.T(i18n.KeyShellHotUpdateFailedTitle),
					Message: hc.sh.Tf(i18n.KeyShellHotUpdateFailedMessage, reason),
				})
			}
		})
		if needRecheck {
			_, _ = hc.CheckNow()
		}
	}

	ln, err := newSwapListener()
	if err != nil {
		rollback(err.Error())
		return
	}
	defer func() { _ = ln.Close() }()

	token, err := randomHexToken(32)
	if err != nil {
		rollback(err.Error())
		return
	}

	childEnv := buildSwapChildEnv(
		os.Environ(), ln.Address(), token, os.Getpid(), v1HWND, strings.TrimSpace(hc.sh.cfg.DataDir),
	)
	childEnv = buildSwapTargetEnv(childEnv, target, isSelfSwap)
	var exitCh <-chan swapChildExit
	if spawnFn != nil {
		exitCh, err = spawnFn(appRoot, childEnv)
	} else {
		exitCh, err = defaultSpawnTargetChild(target, childEnv)
	}
	if err != nil {
		rollback(err.Error())
		return
	}

	swapCtx, swapCancel := context.WithTimeout(context.Background(), timeout)
	defer swapCancel()

	ackErr := serveSwapHandshake(swapCtx, ln, token, manifest, exitCh)
	if ackErr != nil {
		rollback(ackErr.Error())
		return
	}

	if settleFn != nil {
		settleFn()
	} else {
		waitSwapVisualSettle()
	}

	if closeSwapFn != nil {
		_ = closeSwapFn()
		return
	}
	_ = hc.sh.CloseForHotSwap()
}

func serveSwapHandshake(
	ctx context.Context,
	ln swapListener,
	expectedToken string,
	manifest HotSwapManifest,
	exitCh <-chan swapChildExit,
) error {
	childFailedCh := make(chan error, 1)
	if exitCh != nil {
		go func() {
			select {
			case ex, ok := <-exitCh:
				if !ok {
					return
				}
				if ex.err != nil {
					childFailedCh <- fmt.Errorf("v2 exited early: %w", ex.err)
				} else if ex.code != 0 {
					childFailedCh <- fmt.Errorf("v2 exited early with code %d", ex.code)
				}
			case <-ctx.Done():
			}
		}()
	}

	for {
		acceptCh := make(chan struct {
			conn net.Conn
			err  error
		}, 1)
		go func() {
			c, err := ln.Accept(ctx)
			acceptCh <- struct {
				conn net.Conn
				err  error
			}{conn: c, err: err}
		}()

		var conn net.Conn
		select {
		case err := <-childFailedCh:
			return err
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for v2 ready ack")
		case res := <-acceptCh:
			if res.err != nil {
				return fmt.Errorf("accept swap connection: %w", res.err)
			}
			conn = res.conn
		}

		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
		reader := bufio.NewReaderSize(conn, 64<<10)
		var auth swapAuthRequest
		if err := readSwapJSONLine(reader, &auth); err != nil {
			_ = conn.Close()
			continue
		}
		if subtle.ConstantTimeCompare([]byte(auth.Token), []byte(expectedToken)) != 1 {
			_ = conn.Close()
			continue
		}

		if manifest.Window.Focused && auth.PID > 0 {
			allowForegroundForPID(auth.PID)
		}
		if err := writeSwapJSONLine(conn, swapManifestEnvelope{OK: true, Manifest: manifest}); err != nil {
			_ = conn.Close()
			return fmt.Errorf("send swap manifest: %w", err)
		}

		ackCh := make(chan struct {
			ack swapReadyAck
			err error
		}, 1)
		go func() {
			var ack swapReadyAck
			err := readSwapJSONLine(reader, &ack)
			ackCh <- struct {
				ack swapReadyAck
				err error
			}{ack: ack, err: err}
		}()

		select {
		case <-ctx.Done():
			_ = conn.Close()
			return fmt.Errorf("timed out waiting for v2 ready ack")
		case err := <-childFailedCh:
			_ = conn.Close()
			return err
		case res := <-ackCh:
			_ = conn.Close()
			if res.err != nil {
				return fmt.Errorf("v2 disconnected before ready ack: %w", res.err)
			}
			if !res.ack.OK {
				return fmt.Errorf("v2 reported startup failure: %s", firstNonEmptyString(res.ack.Error, "unknown"))
			}
			return nil
		}
	}
}

func randomHexToken(numBytes int) (string, error) {
	raw := make([]byte, numBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func buildSwapChildEnv(base []string, pipeAddr, token string, v1PID int, v1HWND uintptr, dataDir string) []string {
	cleanDataDir := strings.TrimSpace(dataDir)
	out := make([]string, 0, len(base)+5)
	for _, entry := range base {
		k, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(k, EnvSwapPipe) ||
			strings.EqualFold(k, EnvSwapToken) ||
			strings.EqualFold(k, EnvSwapV1PID) ||
			strings.EqualFold(k, EnvSwapV1HWND) ||
			(cleanDataDir != "" && strings.EqualFold(k, config.EnvDataDir)) {
			continue
		}
		out = append(out, entry)
	}
	out = append(out,
		EnvSwapPipe+"="+pipeAddr,
		EnvSwapToken+"="+token,
		EnvSwapV1PID+"="+strconv.Itoa(v1PID),
		EnvSwapV1HWND+"="+strconv.FormatUint(uint64(v1HWND), 10),
	)
	if cleanDataDir != "" {
		out = append(out, config.EnvDataDir+"="+cleanDataDir)
	}
	return out
}

func buildSwapTargetEnv(base []string, target sxs.ResolvedTarget, stripGPUEnv bool) []string {
	appRoot := strings.TrimSpace(target.AppRoot)
	version := strings.TrimSpace(target.Version)
	ghostty := strings.TrimSpace(target.GhosttyVTPath)
	conpty := strings.TrimSpace(target.ConPTYPath)
	out := make([]string, 0, len(base)+4)
	for _, entry := range base {
		k, _, _ := strings.Cut(entry, "=")
		if (appRoot != "" && strings.EqualFold(k, EnvAppRoot)) ||
			(version != "" && strings.EqualFold(k, EnvActiveVersion)) ||
			(ghostty != "" && strings.EqualFold(k, "MYGO_GHOSTTY_VT")) ||
			(conpty != "" && strings.EqualFold(k, "NEOWARP_CONPTY_DLL")) {
			continue
		}
		if stripGPUEnv && (strings.EqualFold(k, "MYGO_GPU") || strings.EqualFold(k, "MYGO_D3D11_MODE")) {
			continue
		}
		out = append(out, entry)
	}
	if appRoot != "" {
		out = append(out, EnvAppRoot+"="+appRoot)
	}
	if version != "" {
		out = append(out, EnvActiveVersion+"="+version)
	}
	if ghostty != "" {
		out = append(out, "MYGO_GHOSTTY_VT="+ghostty)
	}
	if conpty != "" {
		out = append(out, "NEOWARP_CONPTY_DLL="+conpty)
	}
	return out
}

func buildSwapTargetCommand(exe string, env []string) *exec.Cmd {
	cmd := exec.Command(exe)
	cmd.Env = env
	return cmd
}

func showWindowEnsureVisible(win swapTargetWindow, focused bool) {
	if win == nil || win.IsDestroyed() {
		return
	}
	if focused {
		win.Show()
		if !win.IsVisible() {
			win.Show()
		}
		return
	}
	win.ShowInactive()
	if !win.IsVisible() {
		win.ShowInactive()
	}
}

func startSwapChild(cmd *exec.Cmd, errPrefix string) (<-chan swapChildExit, error) {
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: %w", errPrefix, err)
	}
	ch := make(chan swapChildExit, 1)
	go func() {
		err := cmd.Wait()
		code := 0
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		ch <- swapChildExit{code: code, err: err}
		close(ch)
	}()
	return ch, nil
}

func defaultSpawnTargetChild(target sxs.ResolvedTarget, env []string) (<-chan swapChildExit, error) {
	exe := strings.TrimSpace(target.TargetExe)
	if exe == "" {
		return defaultSpawnSwapChild(target.AppRoot, env)
	}
	return startSwapChild(buildSwapTargetCommand(exe, env), "launch target "+exe)
}

func defaultSpawnSwapChild(appRoot string, env []string) (<-chan swapChildExit, error) {
	shimPath := filepath.Join(appRoot, shimExecutableName())
	cmd := exec.Command(shimPath, "--shim-detach")
	cmd.Env = env
	procutil.HideWindow(cmd)
	return startSwapChild(cmd, "launch shim "+shimPath)
}

func defaultShimRollback(appRoot string) error {
	shimPath := filepath.Join(appRoot, shimExecutableName())
	cmd := exec.Command(shimPath, "--shim-rollback", "--app-root", appRoot)
	procutil.HideWindow(cmd)
	return cmd.Run()
}

// OnDaemonHello compares the connected neowarpd binary hash against the staged neowarpd binary.
func (hc *HotUpdateController) OnDaemonHello(_, daemonHash string) {
	if hc == nil || hc.sh == nil {
		return
	}
	cleanDaemonHash := strings.ToLower(strings.TrimSpace(daemonHash))
	if cleanDaemonHash == "" {
		return
	}
	go hc.evaluateDaemonBinaryMismatch(cleanDaemonHash)
}

func (hc *HotUpdateController) computeStagedDaemonHash() (string, error) {
	hc.mu.Lock()
	override := hc.stagedDaemonHash
	hc.mu.Unlock()
	if override != nil {
		return override()
	}
	bin, err := resolveDaemonBinary()
	if err != nil {
		return "", err
	}
	info, err := os.Stat(bin)
	if err != nil {
		return "", err
	}
	hc.daemonMu.Lock()
	if hc.stagedHashPath == bin && hc.stagedHashSize == info.Size() && hc.stagedHashMod.Equal(info.ModTime()) && hc.stagedHashValue != "" {
		val := hc.stagedHashValue
		hc.daemonMu.Unlock()
		return val, nil
	}
	hc.daemonMu.Unlock()

	digest, err := sxs.FileSHA256(bin)
	if err != nil {
		return "", err
	}
	hc.daemonMu.Lock()
	hc.stagedHashPath = bin
	hc.stagedHashMod = info.ModTime()
	hc.stagedHashSize = info.Size()
	hc.stagedHashValue = digest
	hc.daemonMu.Unlock()
	return digest, nil
}

func (hc *HotUpdateController) isCurrentActiveRelease() bool {
	if hc == nil {
		return false
	}
	hc.mu.Lock()
	appRoot := strings.TrimSpace(hc.appRoot)
	activeVer := strings.TrimSpace(hc.activeVersion)
	manualHash := hc.activeExeHashed && hc.activeExePath == ""
	activeHash := ""
	if manualHash {
		activeHash = hc.activeExeHash
	}
	hasPending := hc.pendingTarget != nil
	hc.mu.Unlock()
	if appRoot == "" {
		return true
	}
	if hasPending {
		return false
	}
	ptr, err := sxs.ReadCurrentPointer(appRoot)
	if err != nil {
		return false
	}
	if activeVer != "" && strings.TrimSpace(ptr.Version) != activeVer {
		return false
	}
	if !manualHash {
		if isRunningTargetExe(appRoot, ptr) {
			return true
		}
		activeHash = hc.currentExeHash()
	}
	if activeHash != "" && strings.TrimSpace(ptr.TargetExeSHA256) != "" &&
		!strings.EqualFold(ptr.TargetExeSHA256, activeHash) {
		return false
	}
	return true
}

func (hc *HotUpdateController) evaluateDaemonBinaryMismatch(daemonHash string) {
	if !hc.isCurrentActiveRelease() {
		hc.clearDaemonUpgradePending()
		return
	}
	stagedHash, err := hc.computeStagedDaemonHash()
	if err != nil || strings.TrimSpace(stagedHash) == "" {
		return
	}
	if strings.EqualFold(daemonHash, stagedHash) {
		hc.clearDaemonUpgradePending()
		return
	}
	busy, err := hc.queryDaemonBusyCount()
	if err != nil {
		return
	}
	if busy == 0 {
		hc.drainAndUpgradeDaemon(false)
		return
	}
	if hc.sh != nil && hc.sh.wb != nil && hc.sh.wb.ade != nil && hc.sh.wb.ade.DaemonSupportsHandoff() {
		if hc.handoffAndUpgradeDaemon() {
			return
		}
	}
	hc.setDaemonUpgradePending(busy)
	hc.startDaemonUpgradePoll()
}

func (hc *HotUpdateController) handoffAndUpgradeDaemon() bool {
	if hc == nil || hc.sh == nil || hc.sh.wb == nil || hc.sh.wb.ade == nil {
		return false
	}
	if !hc.isCurrentActiveRelease() {
		hc.clearDaemonUpgradePending()
		return false
	}
	if !hc.daemonUpgrading.CompareAndSwap(false, true) {
		return false
	}
	defer hc.daemonUpgrading.Store(false)

	ade := hc.sh.wb.ade
	oldClient := ade.DaemonClient()
	if oldClient == nil || oldClient.Closed() {
		return false
	}

	endHandoff := ade.BeginDaemonHandoff()
	handoffOK := false
	defer func() { endHandoff(handoffOK) }()

	ctx, cancel := context.WithTimeout(hc.sh.lifecycleCtx(), 6*time.Second)
	defer cancel()

	var res rpcv1.DaemonDrainResult
	err := oldClient.Call(ctx, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
		TimeoutMs: 5000,
		Mode:      "handoff",
		Wait:      false,
	}, &res)
	if err != nil {
		return false
	}
	if res.DrainedCleanly {
		select {
		case <-oldClient.Done():
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
			return false
		}
		reconnCtx, reconnCancel := context.WithTimeout(hc.sh.lifecycleCtx(), 8*time.Second)
		defer reconnCancel()
		if _, rerr := ade.ReconnectDaemon(reconnCtx); rerr == nil {
			handoffOK = true
			hc.clearDaemonUpgradePending()
			return true
		}
		return false
	}
	if !res.HandoffAccepted || strings.TrimSpace(res.DrainingEndpointAddress) == "" {
		return false
	}

	drainEP := ipc.Endpoint{
		Kind:    ipc.TransportKind(res.DrainingEndpointKind),
		Address: strings.TrimSpace(res.DrainingEndpointAddress),
	}
	oldHash := ade.DaemonBinaryHash()
	pinIDs := slices.Clone(res.DrainingSessionIDs)
	if len(pinIDs) == 0 && len(res.PendingApprovalIDs) > 0 {
		pinIDs = append(pinIDs, "__approvals__")
	}
	if len(pinIDs) > 0 {
		attachCtx, attachCancel := context.WithTimeout(hc.sh.lifecycleCtx(), 4*time.Second)
		_, attachErr := ade.AttachDrainingDaemonWithMeta(attachCtx, drainEP, pinIDs, 0, oldHash)
		attachCancel()
		if attachErr != nil {
			retryTimer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-retryTimer.C:
				retryCtx, retryCancel := context.WithTimeout(hc.sh.lifecycleCtx(), 3*time.Second)
				_, _ = ade.AttachDrainingDaemonWithMeta(retryCtx, drainEP, pinIDs, 0, oldHash)
				retryCancel()
			case <-hc.sh.lifecycleCtx().Done():
				retryTimer.Stop()
			}
		}
	}

	ade.DetachPrimaryClientForHandoff(oldClient)

	reconnCtx, reconnCancel := context.WithTimeout(hc.sh.lifecycleCtx(), 8*time.Second)
	defer reconnCancel()
	if _, rerr := ade.ReconnectDaemon(reconnCtx); rerr == nil {
		handoffOK = true
		hc.clearDaemonUpgradePending()
		return true
	}
	ade.TriggerReconnectWake()
	return false
}

func (hc *HotUpdateController) queryDaemonBusyCount() (int, error) {
	if hc == nil || hc.sh == nil || hc.sh.wb == nil || hc.sh.wb.ade == nil {
		return 0, ipc.ErrClientClosed
	}
	client := hc.sh.wb.ade.DaemonClient()
	if client == nil || client.Closed() {
		return 0, ipc.ErrClientClosed
	}
	ctx, cancel := context.WithTimeout(hc.sh.lifecycleCtx(), 3*time.Second)
	defer cancel()
	var st rpcv1.DaemonStatusResult
	if err := client.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		return 0, err
	}
	return st.ActiveChatTurns + st.ActiveOrchWorkers + st.PendingPrompts, nil
}

func (hc *HotUpdateController) setDaemonUpgradePending(busy int) {
	hc.daemonUpgradeBusy.Store(int32(busy))
	if hc.sh != nil {
		hc.sh.postSurfaceUI(func() {
			if hc.daemonUpgradeBusyCount != nil {
				hc.daemonUpgradeBusyCount.Set(busy)
			}
			if hc.daemonUpgradePending != nil {
				hc.daemonUpgradePending.Set(true)
			}
		})
	}
}

func (hc *HotUpdateController) clearDaemonUpgradePending() {
	hc.stopDaemonUpgradePoll()
	hc.daemonUpgradeBusy.Store(0)
	if hc.sh != nil {
		hc.sh.postSurfaceUI(func() {
			if hc.daemonUpgradeBusyCount != nil {
				hc.daemonUpgradeBusyCount.Set(0)
			}
			if hc.daemonUpgradePending != nil {
				hc.daemonUpgradePending.Set(false)
			}
			if hc.daemonConfirmOpen != nil {
				hc.daemonConfirmOpen.Set(false)
			}
		})
	}
}

func (hc *HotUpdateController) stopDaemonUpgradePoll() {
	if hc == nil {
		return
	}
	hc.daemonMu.Lock()
	cancel := hc.daemonPollCancel
	hc.daemonPollCancel = nil
	hc.daemonMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (hc *HotUpdateController) startDaemonUpgradePoll() {
	if hc == nil || hc.sh == nil || hc.sh.closed.Load() {
		return
	}
	hc.daemonMu.Lock()
	if hc.daemonPollCancel != nil {
		hc.daemonMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(hc.sh.lifecycleCtx())
	hc.daemonPollGen++
	gen := hc.daemonPollGen
	hc.daemonPollCancel = cancel
	hc.daemonMu.Unlock()

	hc.mu.Lock()
	period := hc.daemonPollGap
	hc.mu.Unlock()
	if period <= 0 {
		period = defaultDaemonPollPeriod
	}

	go func() {
		defer func() {
			hc.daemonMu.Lock()
			if hc.daemonPollGen == gen {
				hc.daemonPollCancel = nil
			}
			hc.daemonMu.Unlock()
			cancel()
		}()
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if hc.sh == nil || hc.sh.closed.Load() {
					return
				}
				if !hc.isCurrentActiveRelease() {
					hc.clearDaemonUpgradePending()
					return
				}
				daemonHash := ""
				if hc.sh.wb != nil && hc.sh.wb.ade != nil {
					daemonHash = hc.sh.wb.ade.DaemonBinaryHash()
				}
				if daemonHash == "" {
					continue
				}
				stagedHash, err := hc.computeStagedDaemonHash()
				if err != nil || strings.EqualFold(daemonHash, stagedHash) {
					hc.clearDaemonUpgradePending()
					return
				}
				busy, err := hc.queryDaemonBusyCount()
				if err != nil {
					continue
				}
				if busy == 0 {
					if hc.drainAndUpgradeDaemon(false) || ctx.Err() != nil {
						return
					}
					continue
				}
				hc.setDaemonUpgradePending(busy)
			}
		}
	}()
}

// TriggerDaemonUpgrade handles user click on the daemon-upgrade titlebar badge.
func (hc *HotUpdateController) TriggerDaemonUpgrade(force bool) {
	if hc == nil || hc.sh == nil {
		return
	}
	if !force && hc.daemonUpgradeBusy.Load() > 0 {
		if hc.daemonConfirmOpen != nil {
			hc.daemonConfirmOpen.Set(true)
		}
		return
	}
	if hc.daemonConfirmOpen != nil {
		hc.daemonConfirmOpen.Set(false)
	}
	go hc.drainAndUpgradeDaemon(force)
}

func (hc *HotUpdateController) drainAndUpgradeDaemon(force bool) bool {
	if hc == nil || hc.sh == nil || hc.sh.wb == nil || hc.sh.wb.ade == nil {
		return false
	}
	if !hc.isCurrentActiveRelease() {
		hc.clearDaemonUpgradePending()
		return false
	}
	if !hc.daemonUpgrading.CompareAndSwap(false, true) {
		return false
	}
	defer hc.daemonUpgrading.Store(false)

	rearmPoll := func() {
		if hc.sh != nil && !hc.sh.closed.Load() && hc.sh.lifecycleCtx().Err() == nil {
			hc.startDaemonUpgradePoll()
		}
	}

	ade := hc.sh.wb.ade
	client := ade.DaemonClient()
	if client == nil || client.Closed() {
		rearmPoll()
		return false
	}

	mode := "graceful"
	if force {
		mode = "force"
	}
	ctx, cancel := context.WithTimeout(hc.sh.lifecycleCtx(), 6*time.Second)
	defer cancel()

	var res rpcv1.DaemonDrainResult
	err := client.Call(ctx, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
		TimeoutMs: 5000,
		Mode:      mode,
		Force:     force,
		Wait:      true,
	}, &res)
	if err != nil && !errors.Is(err, ipc.ErrClientClosed) {
		rearmPoll()
		return false
	}
	if res.Busy && !force {
		busy := res.ActiveChatTurns + res.ActiveOrchWorkers + res.PendingPrompts
		if busy <= 0 {
			busy = 1
		}
		hc.setDaemonUpgradePending(busy)
		rearmPoll()
		return false
	}

	select {
	case <-client.Done():
	case <-time.After(3 * time.Second):
	case <-ctx.Done():
		rearmPoll()
		return false
	}

	reconnCtx, reconnCancel := context.WithTimeout(hc.sh.lifecycleCtx(), 8*time.Second)
	defer reconnCancel()
	if _, err := ade.ReconnectDaemon(reconnCtx); err == nil {
		hc.clearDaemonUpgradePending()
		return true
	}
	ade.TriggerReconnectWake()
	rearmPoll()
	return false
}

func (sh *Shell) captureHotSwapManifest() HotSwapManifest {
	m := HotSwapManifest{
		SchemaVersion: hotSwapSchemaVersion,
	}
	sh.mu.RLock()
	win := sh.win
	m.TabOrder = slices.Clone(sh.tabOrder)
	m.SplitChatID = sh.splitChatID
	m.InspectorURI = sh.inspectorURI
	if len(sh.tabWorkspace) > 0 {
		m.TabWorkspace = maps.Clone(sh.tabWorkspace)
	}
	if len(sh.chatBindings) > 0 {
		m.ChatBindings = maps.Clone(sh.chatBindings)
	}
	sh.mu.RUnlock()

	sh.swarmMu.Lock()
	if len(sh.paneSwarmWatchers) > 0 {
		m.PaneSwarms = make(map[string]swapPaneSwarmEntry, len(sh.paneSwarmWatchers))
		for key, ent := range sh.paneSwarmWatchers {
			if ent == nil {
				continue
			}
			paneID, ok := strings.CutPrefix(key, "pane:")
			if !ok || strings.TrimSpace(paneID) == "" {
				continue
			}
			if ent.appDataRoot != "" || ent.providerSessionID != "" || ent.agyCmdSeen {
				m.PaneSwarms[paneID] = swapPaneSwarmEntry{
					AppDataRoot:       ent.appDataRoot,
					ProviderSessionID: ent.providerSessionID,
					AgyCmdSeen:        ent.agyCmdSeen,
				}
			}
		}
		if len(m.PaneSwarms) == 0 {
			m.PaneSwarms = nil
		}
	}
	if len(sh.swarmStates) > 0 {
		m.SwarmStates = make(map[string]swarmui.PanelSnapshot, len(sh.swarmStates))
		for key, st := range sh.swarmStates {
			if st != nil {
				m.SwarmStates[key] = st.ExportSnapshot()
			}
		}
	}
	sh.swarmMu.Unlock()

	m.Window = captureNativeWindowSnapshot(win)
	if sh.settingsState != nil {
		m.Window.SettingsActive = sh.settingsState.IsVisible()
		if sh.settingsState.IsOpen() || sh.settingsState.IsActive() {
			var scrollY float32
			if sh.settingsState.Scroll != nil {
				scrollY = ui.Untrack(func() float32 { return sh.settingsState.Scroll.Y() })
			}
			m.Settings = &swapSettingsSnapshot{
				Open:     sh.settingsState.Open.Peek(),
				Active:   sh.settingsState.Active.Peek(),
				Section:  sh.settingsState.Section.Peek(),
				Search:   sh.settingsState.Search.Peek(),
				KBSearch: sh.settingsState.KBSearch.Peek(),
				ScrollY:  scrollY,
			}
		}
	}
	if sh.findState != nil && (sh.findState.IsOpen() || strings.TrimSpace(sh.findState.Query.Peek()) != "") {
		m.Find = &swapFindSnapshot{
			Open:          sh.findState.IsOpen(),
			Query:         sh.findState.Query.Peek(),
			CaseSensitive: sh.findState.CaseSensitive.Peek(),
			UseRegex:      sh.findState.UseRegex.Peek(),
		}
	}
	if sh.uiZoomSig != nil {
		m.Window.UIZoom = sh.uiZoomSig.Peek()
	}
	if sh.mode != nil {
		m.ViewMode = sh.mode.Peek()
	}
	if sh.inspector != nil {
		m.InspectorPane = sh.inspector.Peek()
	}
	if sh.splitPercent != nil {
		m.SplitPercent = sh.splitPercent.Peek()
	}
	if sh.splitDir != nil {
		m.SplitDir = sh.splitDir.Peek()
	}
	if sh.splitSwapped != nil {
		m.SplitSwapped = sh.splitSwapped.Peek()
	}
	if sh.newTabScope != nil {
		m.NewTabScope = sh.newTabScope.Peek()
	}
	if sh.activeChatTab != nil {
		m.ActiveChatTab = sh.activeChatTab.Peek()
	}
	if sh.activeBlankTab != nil {
		m.ActiveBlankTab = sh.activeBlankTab.Peek()
	}
	m.FactoryTabOpen = sh.FactoryTabOpen()
	m.FactoryTabActive = sh.FactoryTabActive()
	if st := sh.existingFactoryState(); st != nil {
		m.FactorySelectedID = strings.TrimSpace(st.SelectedFactoryID.Peek())
	}
	if sh.chatTabs != nil {
		entries := sh.chatTabs.Peek()
		m.ChatTabs = make([]swapChatTabEntry, len(entries))
		for i, e := range entries {
			m.ChatTabs[i] = swapChatTabEntry{
				ID:           e.ID,
				SessionID:    e.SessionID,
				Title:        e.Title,
				ProjectID:    e.ProjectID,
				WorkspaceID:  e.WorkspaceID,
				EnvID:        e.EnvID,
				WorkspaceDir: e.WorkspaceDir,
			}
		}
	}
	if sh.blankTabs != nil {
		entries := sh.blankTabs.Peek()
		m.BlankTabs = make([]swapBlankTabEntry, len(entries))
		for i, e := range entries {
			m.BlankTabs[i] = swapBlankTabEntry{
				ID:           e.ID,
				Title:        e.Title,
				ProjectID:    e.ProjectID,
				WorkspaceID:  e.WorkspaceID,
				EnvID:        e.EnvID,
				WorkspaceDir: e.WorkspaceDir,
			}
		}
	}
	if sh.workspace != nil {
		m.ActiveTerminalTabID = sh.workspace.ActiveTabID()
		m.Workspace = sh.workspace.ExportHandoffState()
	}
	if sh.wb != nil {
		if sh.wb.leftSidebar != nil {
			m.LeftOpen = sh.wb.leftSidebar.IsOpen()
			m.LeftWidth = sh.wb.leftSidebar.CurrentWidth()
		}
		if sh.wb.leftPane != nil {
			m.LeftPane = sh.wb.leftPane.Peek()
		}
		if sh.wb.botsCollapsed != nil {
			m.BotsCollapsed = sh.wb.botsCollapsed.Peek()
		}
		if sh.wb.botsSplitPercent != nil {
			m.BotsSplitPercent = sh.wb.botsSplitPercent.Peek()
		}
		if sh.wb.factoriesCollapsed != nil {
			m.FactoriesCollapsed = sh.wb.factoriesCollapsed.Peek()
		}
		if sh.wb.factoriesSplitPercent != nil {
			m.FactoriesSplitPercent = sh.wb.factoriesSplitPercent.Peek()
		}
		if sh.wb.rightPane != nil {
			m.RightPane = sh.wb.rightPane.Peek()
		}
		if sh.wb.reviewState != nil {
			m.DiffCompare = sh.wb.reviewState.ComparisonMode()
			m.DiffBaseRef = sh.wb.reviewState.BaseRef()
			revSnap := &swapReviewSnapshot{
				ViewMode:   sh.wb.reviewState.ViewMode(),
				WrapLines:  sh.wb.reviewState.WrapLines(),
				DiffLayout: sh.wb.reviewState.DiffLayout(),
			}
			if cards := sh.wb.reviewState.WorktreeCards(); len(cards) > 0 {
				revSnap.WorktreeCards = make(map[string]bool, len(cards))
				for _, c := range cards {
					revSnap.WorktreeCards[c.ID] = c.Expanded
				}
			}
			if cards := sh.wb.reviewState.ToolCards(); len(cards) > 0 {
				revSnap.ToolCards = make(map[string]bool, len(cards))
				for _, c := range cards {
					revSnap.ToolCards[c.ID] = c.Expanded
				}
			}
			m.Review = revSnap
		}
		if sh.wb.previewState != nil && sh.wb.previewState.Mode() != preview.ModeEmpty {
			link := sh.wb.previewState.CurrentLink()
			if link.Raw != "" || link.HostPath != "" || link.NativePath != "" {
				m.Preview = &swapPreviewSnapshot{
					Link:      link,
					ZoomScale: sh.wb.previewState.ZoomScale(),
					WordWrap:  sh.wb.previewState.WordWrap(),
					Editable:  !sh.wb.previewState.ReadOnly(),
				}
			}
		}
		if sh.wb.filesModel != nil {
			root := strings.TrimSpace(sh.wb.filesModel.Root())
			sel := strings.TrimSpace(sh.wb.filesModel.SelectedPath())
			filter := sh.wb.filesModel.FilterQuery()
			var expanded []string
			if !sh.wb.filesModel.HasPendingRoot() {
				for _, row := range sh.wb.filesModel.VisibleRows() {
					if row.IsDir && row.Expanded && row.Path != "" {
						expanded = append(expanded, row.Path)
					}
				}
			}
			if root != "" || sel != "" || filter != "" || len(expanded) > 0 {
				m.Files = &swapFilesSnapshot{
					Root:         root,
					SelectedPath: sel,
					FilterQuery:  filter,
					ExpandedDirs: expanded,
				}
			}
		}
		if sh.wb.projectsState != nil {
			if sh.wb.projectsState.SectionCollapsed != nil {
				m.ProjectsCollapsed = sh.wb.projectsState.SectionCollapsed.Peek()
			}
			m.CollapsedProjects = sortedSetKeys(sh.wb.projectsState.CollapsedProjects)
			if sh.wb.projectsState.ShowHidden != nil {
				m.ProjectsShowHidden = sh.wb.projectsState.ShowHidden.Peek()
			}
			if sh.wb.projectsState.Catalog != nil {
				snap := sh.wb.projectsState.Catalog.Peek()
				if len(snap.Projects) > 0 || len(snap.Workspaces) > 0 || len(snap.Environments) > 0 {
					m.ProjectsCatalog = &snap
				}
			}
		}
		if sh.wb.ade != nil {
			m.DrainingDaemons = sh.wb.ade.ExportDrainingDaemons()
			if mod := sh.wb.ade.BotsModule(); mod != nil && mod.State != nil {
				if mod.State.SelectedBotID != nil {
					m.SelectedBotID = mod.State.SelectedBotID.Peek()
				}
				if mod.State.Bots != nil {
					botsSnap := slices.Clone(mod.State.Bots.Peek())
					if len(botsSnap) > 0 {
						m.Bots = botsSnap
					}
				}
				m.CollapsedBots = sortedSetKeys(mod.State.CollapsedBots)
			} else {
				m.CollapsedBots = sh.savedCollapsedBots()
			}
			if sh.wb.ade.declHost != nil && sh.wb.ade.declHost.Active() {
				env := sh.wb.ade.declHost.Controller().Envelope()
				if env.ViewID != "" {
					m.DeclarativeView = &env
				}
			}
			ids := sh.wb.ade.ChatSessionIDs()
			if len(ids) > 0 {
				m.ChatSessions = make(map[string]chatui.SessionHandoffSnapshot, len(ids))
				for _, id := range ids {
					if sess := sh.wb.ade.ChatSession(id); sess != nil {
						m.ChatSessions[id] = sess.ExportSessionSnapshot()
					}
				}
			}
		}
	}
	if sh.rightBoardOpen != nil {
		m.RightOpen = sh.rightBoardOpen.Peek()
	}
	if sh.rightBoardWidth != nil {
		m.RightWidth = sh.rightBoardWidth.Peek()
	}
	if sh.rightBoardExpanded != nil {
		m.RightExpanded = sh.rightBoardExpanded.Peek()
	}
	if sh.boardDockState != nil {
		m.BoardDock = sh.boardDockState.ExportSnapshot()
	}
	sh.livestreamMu.Lock()
	if sh.livestreamReg != nil {
		m.Livestream = sh.livestreamReg.ExportSnapshot()
	}
	sh.livestreamMu.Unlock()
	return m
}

func (sh *Shell) applyHotSwapManifest(ctx context.Context, m HotSwapManifest) {
	if sh == nil {
		return
	}
	if len(m.Livestream.Entries) > 0 {
		if reg := sh.ensureLivestreamRegistry(); reg != nil {
			reg.ImportSnapshot(m.Livestream)
		}
	}

	origToLiveTab := make(map[string]string, len(m.Workspace.Tabs))
	origToLivePane := make(map[string]string)
	if sh.workspace != nil && len(m.Workspace.Tabs) > 0 {
		if err := sh.workspace.RestoreHandoffState(m.Workspace); err == nil {
			liveTabs := sh.workspace.Tabs()
			for i := 0; i < len(m.Workspace.Tabs) && i < len(liveTabs); i++ {
				tabSnap := m.Workspace.Tabs[i]
				if tabSnap.ID != "" {
					origToLiveTab[tabSnap.ID] = liveTabs[i].ID
				}
				var origPaneIDs []string
				if len(tabSnap.SplitTree) > 0 {
					var tree session.SplitTree
					if json.Unmarshal(tabSnap.SplitTree, &tree) == nil && tree.Root() != nil {
						origPaneIDs = collectPaneIDs(tree.Root())
					}
				}
				if len(origPaneIDs) == 0 && len(tabSnap.Panes) == 1 {
					for pid := range tabSnap.Panes {
						origPaneIDs = append(origPaneIDs, pid)
					}
				}
				livePaneIDs := collectPaneIDs(liveTabs[i].Root)
				for j := 0; j < len(origPaneIDs) && j < len(livePaneIDs); j++ {
					origToLivePane[origPaneIDs[j]] = livePaneIDs[j]
				}
			}
		}
	}

	if sh.workspace != nil && len(sh.workspace.Tabs()) == 0 && len(m.ChatTabs) == 0 && len(m.BlankTabs) == 0 {
		_, _ = sh.workspace.OpenTab(ctx, sh.defaultLaunchSpec())
	}

	sh.mu.Lock()
	if len(m.TabWorkspace) > 0 {
		sh.tabWorkspace = make(map[string]tabWorkspaceBinding, len(m.TabWorkspace))
		for origID, b := range m.TabWorkspace {
			if liveID, ok := origToLiveTab[origID]; ok {
				sh.tabWorkspace[liveID] = b
			} else {
				sh.tabWorkspace[origID] = b
			}
		}
	}
	if len(m.ChatBindings) > 0 {
		sh.chatBindings = maps.Clone(m.ChatBindings)
	}
	if len(m.TabOrder) > 0 {
		remapped := make([]string, 0, len(m.TabOrder))
		for _, id := range m.TabOrder {
			if liveID, ok := origToLiveTab[id]; ok {
				remapped = append(remapped, liveID)
			} else {
				remapped = append(remapped, id)
			}
		}
		sh.tabOrder = remapped
	}
	if m.InspectorURI != "" {
		sh.inspectorURI = m.InspectorURI
	}
	sh.mu.Unlock()

	if sh.wb != nil && sh.wb.projectsState != nil {
		if m.ProjectsShowHidden && sh.wb.projectsState.ShowHidden != nil {
			sh.wb.projectsState.ShowHidden.Set(true)
		}
		if m.ProjectsCatalog != nil {
			sh.wb.projectsState.SetCatalog(*m.ProjectsCatalog)
		}
	}

	if sh.wb != nil && sh.wb.ade != nil {
		if len(m.ChatTabs) > 0 && sh.chatTabs != nil {
			entries := make([]chatTabEntry, 0, len(m.ChatTabs))
			for _, ct := range m.ChatTabs {
				var binding *tabWorkspaceBinding
				if ct.ProjectID != "" || ct.WorkspaceID != "" || ct.EnvID != "" || ct.WorkspaceDir != "" {
					b := tabWorkspaceBinding{
						ProjectID:    ct.ProjectID,
						WorkspaceID:  ct.WorkspaceID,
						EnvID:        ct.EnvID,
						WorkspaceDir: ct.WorkspaceDir,
					}
					binding = &b
				}
				opts := chatOpenOptions{Binding: binding, SkipProbe: true}
				if snap, ok := m.ChatSessions[ct.SessionID]; ok {
					fast := snap.FastMode
					plan := snap.PlanMode
					opts.AgentID = snap.AgentID
					opts.ModelID = snap.ModelID
					opts.ModelLabel = snap.ModelLabel
					opts.Effort = snap.Effort
					opts.FastMode = &fast
					opts.PermMode = string(snap.PermissionMode)
					opts.PlanMode = &plan
				}
				sess := sh.openConfiguredChatSessionWithOptions(ct.SessionID, ct.Title, opts)
				if sess != nil {
					if snap, ok := m.ChatSessions[ct.SessionID]; ok {
						sess.ApplySessionSnapshot(snap)
					}
				}
				entries = append(entries, chatTabEntry{
					ID:           ct.ID,
					SessionID:    ct.SessionID,
					Title:        ct.Title,
					ProjectID:    ct.ProjectID,
					WorkspaceID:  ct.WorkspaceID,
					EnvID:        ct.EnvID,
					WorkspaceDir: ct.WorkspaceDir,
				})
			}
			sh.chatTabs.Set(entries)
			sh.syncOpenChatsToSidebar()
		}
		if m.SplitChatID != "" {
			sess := sh.openConfiguredChatSessionWithOptions(m.SplitChatID, sh.T(i18n.KeyChatTitle), chatOpenOptions{SkipProbe: true})
			if sess != nil {
				if snap, ok := m.ChatSessions[m.SplitChatID]; ok {
					sess.ApplySessionSnapshot(snap)
				}
				sh.mu.Lock()
				sh.splitChatID = m.SplitChatID
				sh.mu.Unlock()
			}
		}
		if m.DeclarativeView != nil && m.DeclarativeView.ViewID != "" {
			_ = sh.wb.ade.DeclarativeHost().ApplyEnvelope(*m.DeclarativeView)
		}
	}

	if len(m.SwarmStates) > 0 {
		for origKey, snap := range m.SwarmStates {
			liveKey := origKey
			if origPane, ok := strings.CutPrefix(origKey, "pane:"); ok {
				if mapped := origToLivePane[origPane]; mapped != "" {
					liveKey = paneSwarmKey(mapped)
				}
			}
			if st := sh.swarmStateFor(liveKey); st != nil {
				st.ImportSnapshot(snap)
			}
		}
	}
	if len(m.PaneSwarms) > 0 {
		for origPaneID, ps := range m.PaneSwarms {
			livePaneID := origToLivePane[origPaneID]
			if livePaneID == "" {
				continue
			}
			if ps.ProviderSessionID != "" {
				opts := swarm.ResolveOptions{
					ProviderSessionID: ps.ProviderSessionID,
					AppDataDir:        ps.AppDataRoot,
				}
				sh.attachPaneSwarmWatcher(livePaneID, ps.AppDataRoot, ps.ProviderSessionID, opts)
			}
			if ps.AgyCmdSeen {
				key := paneSwarmKey(livePaneID)
				sh.swarmMu.Lock()
				if sh.paneSwarmWatchers == nil {
					sh.paneSwarmWatchers = make(map[string]*paneSwarmEntry)
				}
				ent := sh.paneSwarmWatchers[key]
				if ent == nil {
					ent = &paneSwarmEntry{}
					sh.paneSwarmWatchers[key] = ent
				}
				ent.agyCmdSeen = true
				sh.swarmMu.Unlock()
			}
		}
	}

	if len(m.BlankTabs) > 0 && sh.blankTabs != nil {
		entries := make([]blankTabEntry, len(m.BlankTabs))
		for i, bt := range m.BlankTabs {
			entries[i] = blankTabEntry{
				ID:           bt.ID,
				Title:        bt.Title,
				ProjectID:    bt.ProjectID,
				WorkspaceID:  bt.WorkspaceID,
				EnvID:        bt.EnvID,
				WorkspaceDir: bt.WorkspaceDir,
			}
		}
		sh.blankTabs.Set(entries)
	}

	if m.NewTabScope != "" && sh.newTabScope != nil {
		sh.newTabScope.Set(m.NewTabScope)
	}
	if m.SplitPercent > 0 && sh.splitPercent != nil {
		sh.splitPercent.Set(m.SplitPercent)
	}
	if isValidSplitDir(m.SplitDir) && sh.splitDir != nil {
		sh.splitDir.Set(m.SplitDir)
	}
	if sh.splitSwapped != nil {
		sh.splitSwapped.Set(m.SplitSwapped)
	}
	legacyFactorySplit := m.InspectorPane == PaneFactory
	if m.InspectorPane != "" && sh.inspector != nil {
		if legacyFactorySplit {
			sh.inspector.Set(PaneEditor)
		} else {
			sh.inspector.Set(m.InspectorPane)
		}
	}
	if m.ViewMode != "" && sh.mode != nil {
		if legacyFactorySplit && m.ViewMode == ModeSplit {
			sh.mode.Set(ModeTerminal)
		} else {
			sh.mode.Set(m.ViewMode)
		}
	}
	if (m.FactoryTabOpen || legacyFactorySplit) && sh.FactoryVisible() {
		if st := sh.ensureFactoryState(); st != nil && strings.TrimSpace(m.FactorySelectedID) != "" {
			st.SelectedFactoryID.Set(strings.TrimSpace(m.FactorySelectedID))
		}
		if sh.factoryTabOpen != nil {
			sh.factoryTabOpen.Set(true)
		}
		sh.insertTabInOrder(factoryTabID, "")
	}
	if m.Window.UIZoom > 0 && sh.uiZoomSig != nil {
		sh.uiZoomSig.Set(m.Window.UIZoom)
	}

	if sh.wb != nil {
		if sh.wb.leftSidebar != nil {
			sh.wb.leftSidebar.SetOpen(m.LeftOpen)
			if m.LeftWidth > 0 && sh.wb.leftSidebar.Width != nil {
				sh.wb.leftSidebar.Width.Set(m.LeftWidth)
			}
		}
		if m.LeftPane != "" && sh.wb.leftPane != nil {
			lp := m.LeftPane
			if lp == LeftFactories {
				lp = LeftWorkspace
			}
			sh.wb.leftPane.Set(lp)
		}
		if sh.wb.botsCollapsed != nil {
			sh.wb.botsCollapsed.Set(m.BotsCollapsed)
		}
		if m.BotsSplitPercent > 0 && sh.wb.botsSplitPercent != nil {
			sh.wb.botsSplitPercent.Set(m.BotsSplitPercent)
		}
		if sh.wb.factoriesCollapsed != nil {
			sh.wb.factoriesCollapsed.Set(m.FactoriesCollapsed)
		}
		if m.FactoriesSplitPercent > 0 && sh.wb.factoriesSplitPercent != nil {
			sh.wb.factoriesSplitPercent.Set(m.FactoriesSplitPercent)
		}
		if sh.wb.projectsState != nil {
			if sh.wb.projectsState.SectionCollapsed != nil {
				sh.wb.projectsState.SectionCollapsed.Set(m.ProjectsCollapsed)
			}
			if sh.wb.projectsState.CollapsedProjects != nil {
				sh.wb.projectsState.CollapsedProjects.Replace(m.CollapsedProjects...)
			}
		}
		sh.mu.Lock()
		sh.settings.Layout.BotsCollapsed = m.BotsCollapsed
		sh.settings.Layout.FactoriesCollapsed = m.FactoriesCollapsed
		sh.settings.Layout.ProjectsCollapsed = m.ProjectsCollapsed
		sh.settings.Layout.CollapsedBots = slices.Clone(m.CollapsedBots)
		sh.settings.Layout.CollapsedProjects = slices.Clone(m.CollapsedProjects)
		sh.mu.Unlock()
		if sh.wb.rightPane != nil && m.RightPane != "" {
			sh.wb.rightPane.Set(m.RightPane)
		}
		if sh.wb.reviewState != nil {
			if m.DiffCompare != "" || m.DiffBaseRef != "" {
				sh.wb.reviewState.SetComparisonMode(m.DiffCompare, m.DiffBaseRef)
			}
			if m.Review != nil {
				if m.Review.ViewMode != "" {
					sh.wb.reviewState.SetViewMode(m.Review.ViewMode)
				}
				sh.wb.reviewState.SetWrapLines(m.Review.WrapLines)
				sh.wb.reviewState.SetDiffLayout(m.Review.DiffLayout)
				for id, exp := range m.Review.WorktreeCards {
					sh.wb.reviewState.SetCardExpanded(id, exp)
				}
				for id, exp := range m.Review.ToolCards {
					sh.wb.reviewState.SetCardExpanded(id, exp)
				}
			}
		}
		if sh.wb.previewState != nil && m.Preview != nil {
			sh.wb.previewState.SetWordWrap(m.Preview.WordWrap)
			if m.Preview.ZoomScale > 0 {
				sh.wb.previewState.SetZoom(m.Preview.ZoomScale)
			}
			if m.Preview.Link.Raw != "" || m.Preview.Link.HostPath != "" || m.Preview.Link.NativePath != "" {
				pLink := m.Preview.Link
				wantEdit := m.Preview.Editable
				if sh.wb.previewState.OpenLink(ctx, pLink) == nil && wantEdit {
					_ = sh.wb.previewState.SetEditable(ctx, true)
				}
			}
		}
		if sh.wb.filesModel != nil && m.Files != nil {
			needLoad := (m.LeftOpen && m.LeftPane == LeftFiles) ||
				len(m.Files.ExpandedDirs) > 0 || m.Files.SelectedPath != ""
			if strings.TrimSpace(m.Files.Root) != "" {
				if needLoad {
					_ = sh.wb.filesModel.SetRoot(ctx, m.Files.Root)
				} else {
					_ = sh.wb.filesModel.SetRootDeferred(m.Files.Root)
				}
			}
			for _, dir := range m.Files.ExpandedDirs {
				_ = sh.wb.filesModel.SetExpanded(ctx, dir, true)
			}
			if m.Files.FilterQuery != "" {
				sh.wb.filesModel.SetFilter(m.Files.FilterQuery)
			}
			if m.Files.SelectedPath != "" {
				sh.wb.filesModel.Select(m.Files.SelectedPath)
			}
		}
		if (len(m.Bots) > 0 || m.SelectedBotID != "" || len(m.CollapsedBots) > 0) && sh.BotsEnabled() {
			if mod := sh.ensureBotsModule(); mod != nil && mod.State != nil {
				if len(m.Bots) > 0 && mod.State.Bots != nil {
					mod.State.Bots.Set(slices.Clone(m.Bots))
					if mod.State.BotsLoading != nil {
						mod.State.BotsLoading.Set(false)
					}
				}
				if mod.State.CollapsedBots != nil {
					mod.State.CollapsedBots.Replace(m.CollapsedBots...)
				}
				if m.SelectedBotID != "" && mod.State.SelectedBotID != nil {
					mod.State.SelectedBotID.Set(m.SelectedBotID)
				}
				sh.syncBotChatHomeSummaries()
				sh.bumpBots()
			}
		}
	}

	if sh.boardDockState != nil {
		sh.boardDockState.ImportSnapshot(m.BoardDock)
	}
	if sh.rightBoardWidth != nil && m.RightWidth > 0 {
		sh.rightBoardWidth.Set(clampRightSidebarWidth(m.RightWidth, 0))
	}
	if sh.rightBoardOpen != nil {
		sh.rightBoardOpen.Set(m.RightOpen)
	}
	if sh.rightBoardExpanded != nil {
		sh.rightBoardExpanded.Set(m.RightExpanded)
	}
	if m.RightOpen && sh.RightPane() != RightDiff {
		sh.activateRightPaneEffects(sh.RightPane())
	}

	if sh.findState != nil && m.Find != nil {
		sh.findState.CaseSensitive.Set(m.Find.CaseSensitive)
		sh.findState.UseRegex.Set(m.Find.UseRegex)
		sh.findState.SetQuery(m.Find.Query)
		if m.Find.Open {
			sh.findState.SetOpen(true)
			if m.Find.Query != "" {
				sh.SetFindQuery(m.Find.Query)
			}
		}
	}

	if sh.settingsState != nil && m.Settings != nil {
		if m.Settings.Section != "" {
			sh.settingsState.Section.Set(m.Settings.Section)
		}
		if m.Settings.Search != "" {
			sh.settingsState.Search.Set(m.Settings.Search)
		}
		if m.Settings.KBSearch != "" {
			sh.settingsState.KBSearch.Set(m.Settings.KBSearch)
		}
		if m.Settings.Open {
			sh.settingsState.Open.Set(true)
		}
		if m.Settings.ScrollY > 0 && sh.settingsState.Scroll != nil {
			sh.settingsState.Scroll.ScrollTo(0, m.Settings.ScrollY)
		}
	}

	if (m.Window.SettingsActive || (m.Settings != nil && m.Settings.Active)) && sh.settingsState != nil {
		sh.OpenSettings()
	} else if (m.FactoryTabActive || m.InspectorPane == PaneFactory) && sh.FactoryVisible() {
		sh.OpenFactoryPane(m.FactorySelectedID)
	} else if m.ActiveChatTab != "" {
		sh.ActivateChatTab(m.ActiveChatTab)
	} else if m.ActiveBlankTab != "" {
		sh.ActivateBlankTab(m.ActiveBlankTab)
	} else if m.ActiveTerminalTabID != "" {
		if liveID, ok := origToLiveTab[m.ActiveTerminalTabID]; ok {
			_ = sh.SelectTab(liveID)
		}
	}

	if sh.wb != nil && sh.wb.reviewState != nil {
		if m.DiffCompare != "" || m.DiffBaseRef != "" {
			sh.wb.reviewState.SetComparisonMode(m.DiffCompare, m.DiffBaseRef)
		}
		if m.RightOpen && sh.RightPane() == RightDiff {
			sh.activateRightPaneEffects(RightDiff)
		} else if !sh.isGitReviewVisible() {
			sh.scheduleGitReviewRefresh(100 * time.Millisecond)
		} else if root := strings.TrimSpace(sh.wb.reviewState.RepoRoot()); root != "" {
			sh.runGitRefresh(root, "", true)
		}
		sh.syncGitReviewAutoRefresh()
	}

	sh.bumpTabs()
	sh.syncActiveTabMetadata()

	hasBoundProjects := sh.hasProjectBoundTab()
	needProjectsRefresh := sh.wb != nil && sh.wb.projectsState != nil &&
		(m.ProjectsCatalog != nil || hasBoundProjects || (m.LeftOpen && m.LeftPane != LeftFiles))
	if sh.wb != nil && sh.wb.ade != nil &&
		(sh.wb.ade.HasDaemonDemand() || len(m.DrainingDaemons) > 0 || (hasBoundProjects && m.ProjectsCatalog == nil)) {
		drainingSnaps := slices.Clone(m.DrainingDaemons)
		dataDir := strings.TrimSpace(sh.cfg.DataDir)
		showHidden := m.ProjectsShowHidden
		go func() {
			connCtx, cancel := context.WithTimeout(sh.lifecycleCtx(), 6*time.Second)
			defer cancel()
			sh.restoreDrainingDaemonsAsync(connCtx, drainingSnaps, dataDir)
			if client, err := sh.wb.ade.ConnectDaemon(connCtx, nil); err == nil && client != nil {
				sh.refreshBoardsAndWarehouseOnConnect(client)
				sh.rehydrateOpenChatSessionsOnReconnect()
				if needProjectsRefresh {
					sh.refreshProjectsCatalog(showHidden, false)
				}
			}
		}()
	}
}

func (sh *Shell) hasProjectBoundTab() bool {
	if sh == nil {
		return false
	}
	if sh.chatTabs != nil && slices.ContainsFunc(sh.chatTabs.Peek(), func(c chatTabEntry) bool {
		return strings.TrimSpace(c.ProjectID) != ""
	}) {
		return true
	}
	if sh.blankTabs != nil && slices.ContainsFunc(sh.blankTabs.Peek(), func(b blankTabEntry) bool {
		return strings.TrimSpace(b.ProjectID) != ""
	}) {
		return true
	}
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	for _, b := range sh.tabWorkspace {
		if strings.TrimSpace(b.ProjectID) != "" {
			return true
		}
	}
	return false
}

func (sh *Shell) restoreDrainingDaemonsAsync(ctx context.Context, manifestDraining []DrainingDaemonInfo, dataDir string) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	ade := sh.wb.ade
	attachedAddrs := make(map[string]struct{}, len(manifestDraining))
	for _, d := range manifestDraining {
		addr := strings.TrimSpace(d.Endpoint.Address)
		if addr == "" || len(d.SessionIDs) == 0 {
			continue
		}
		ep := d.Endpoint
		ep.Address = addr
		if _, err := ade.AttachDrainingDaemonWithMeta(ctx, ep, d.SessionIDs, d.PID, d.BinaryHash); err == nil {
			attachedAddrs[addr] = struct{}{}
		}
	}
	if dataDir == "" {
		return
	}
	openSIDs := ade.ChatSessionIDs()
	leases := ipc.ListLiveHostLeases(dataDir, "")
	for _, lease := range leases {
		if !lease.Draining {
			continue
		}
		if !strings.EqualFold(lease.Role, "neowarpd") && !strings.EqualFold(lease.Role, "runtime") {
			continue
		}
		addr := strings.TrimSpace(lease.EndpointAddress)
		if addr == "" {
			continue
		}
		if _, seen := attachedAddrs[addr]; seen {
			continue
		}
		ep := ipc.Endpoint{
			Kind:    ipc.TransportKind(strings.TrimSpace(lease.EndpointKind)),
			Address: addr,
		}
		sids := discoverDrainingLeaseSessions(ctx, ade, ep, openSIDs)
		if len(sids) == 0 {
			continue
		}
		if _, err := ade.AttachDrainingDaemonWithMeta(ctx, ep, sids, lease.PID, lease.BinaryHash); err == nil {
			attachedAddrs[addr] = struct{}{}
		}
	}
}

func discoverDrainingLeaseSessions(
	ctx context.Context,
	ade *ADEHost,
	ep ipc.Endpoint,
	openSIDs []string,
) []string {
	if ade == nil || strings.TrimSpace(ep.Address) == "" {
		return nil
	}
	ade.mu.Lock()
	dialer := ade.cfg.DaemonDialer
	clientCfg := ade.cfg.DaemonClientConfig
	ade.mu.Unlock()
	if dialer == nil {
		dialer = ipc.Dial
	}
	probeCtx, cancel := boundedRPCCtx(ctx, 2*time.Second)
	defer cancel()
	cli, err := dialer(probeCtx, ep, clientCfg)
	if err != nil || cli == nil {
		return nil
	}
	defer func() { _ = cli.Close() }()

	var statusRaw struct {
		DrainingSessionIDs []string `json:"draining_session_ids"`
	}
	if err := cli.Call(probeCtx, rpcv1.MethodDaemonStatus, nil, &statusRaw); err == nil && len(statusRaw.DrainingSessionIDs) > 0 {
		return statusRaw.DrainingSessionIDs
	}

	seen := make(map[string]struct{})
	var out []string
	add := func(sid string) {
		clean := strings.TrimSpace(sid)
		if clean == "" || ade.IsSessionDraining(clean) {
			return
		}
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	for sid := range fetchDrainingPendingPrompts(probeCtx, cli) {
		add(sid)
	}
	for _, sid := range openSIDs {
		if ade.IsSessionDraining(sid) {
			continue
		}
		var snap wireSessionSnapshot
		if err := cli.Call(probeCtx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sid}, &snap); err == nil {
			if snap.Busy || strings.TrimSpace(firstNonEmptyString(snap.ActiveTurnItemID, snap.State.ActiveTurnItemID)) != "" {
				add(sid)
			}
		}
	}
	return out
}

func (sh *Shell) rehydrateOpenChatSessionsOnReconnect() {
	if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
		if sess != nil {
			go sh.hydrateChatHistoryAsync(sess)
		}
	})
}

func (sh *Shell) handleDaemonReconnect(_ *ipc.Client) {
	if sh == nil || sh.closed.Load() {
		return
	}
	sh.clearFeedStatesCache()
	if sh.boardDockState != nil {
		sh.postUI(func() {
			if !sh.closed.Load() && sh.boardDockState != nil &&
				!sh.livestreamSuspended.Load() && sh.RightSidebarOpen() && sh.RightPane() == RightBoard {
				sh.boardDockState.ReacquireVisibleFeedLeases()
			}
		})
	}
	sh.rehydrateOpenChatSessionsOnReconnect()
	if sh.wb != nil && sh.wb.projectsState != nil {
		hasPersisted := sh.hasPersistedProjectsDataOnDisk()
		projectsActive := sh.wb.ade != nil && sh.wb.ade.ProjectsActive()
		sh.postSurfaceUI(func() {
			if sh.closed.Load() || sh.wb == nil || sh.wb.projectsState == nil {
				return
			}
			leftWorkspaceOpen := sh.wb.leftSidebar != nil &&
				sh.wb.leftSidebar.Open.Peek() &&
				sh.wb.leftPane != nil &&
				sh.wb.leftPane.Peek() == LeftWorkspace
			if projectsActive ||
				sh.wb.projectsLoaded.Load() ||
				hasPersisted ||
				sh.hasProjectBoundTab() ||
				strings.TrimSpace(sh.wb.projectsState.Error.Peek()) != "" ||
				leftWorkspaceOpen {
				sh.RefreshProjectsCatalog(sh.wb.projectsState.ShowHidden.Peek())
			}
		})
	}
}

func writeGUIHealthStamp(dataDir, version string, swapped bool) error {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		return nil
	}
	runDir := filepath.Join(dir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(guiHealthStamp{
		Version: strings.TrimSpace(version),
		PID:     os.Getpid(),
		ReadyAt: time.Now().UTC().Format(time.RFC3339Nano),
		Swapped: swapped,
	})
	if err != nil {
		return err
	}
	target := filepath.Join(runDir, "gui-health.json")
	tmp := fmt.Sprintf("%s.%d.tmp", target, time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(target, raw, 0o600)
	}
	return nil
}

func (sh *Shell) recordHealthyFirstFrame(swapped bool) {
	if sh == nil {
		return
	}
	ver := firstNonEmptyString(strings.TrimSpace(os.Getenv(EnvActiveVersion)), sh.cfg.AppVersion, buildinfo.Version)
	_ = writeGUIHealthStamp(sh.cfg.DataDir, ver, swapped)
}

func (sh *Shell) finishIncomingSwapOnWindow(win *mygo.Window) {
	if sh == nil || win == nil || sh.incomingSwap == nil {
		return
	}
	swap := sh.incomingSwap
	applyNativeWindowSnapshot(win, swap.manifest.Window, swap.v1HWND)

	var doneOnce sync.Once
	complete := func() {
		doneOnce.Do(func() {
			showSwappedWindow(win, swap.manifest.Window, swap.v1HWND)
			if !swap.manifest.Window.Minimized && !win.IsVisible() {
				_ = swap.SendReadyAck(false, "swapped window failed to become visible")
				if !win.IsDestroyed() {
					win.Close()
				}
				_ = sh.Close()
				return
			}
			sh.recordHealthyFirstFrame(true)
			_ = swap.SendReadyAck(true, "")
			sh.startUIWakeListenerWithRetry()
			if sh.hotUpdate != nil {
				sh.hotUpdate.Start()
			}
			if sh.boardDockState != nil && sh.RightSidebarOpen() && sh.RightPane() == RightBoard {
				sh.postUI(func() {
					if !sh.closed.Load() && sh.boardDockState != nil {
						sh.boardDockState.ReacquireVisibleFeedLeases()
					}
				})
			}
		})
	}
	failTimeout := func() {
		doneOnce.Do(func() {
			if !win.IsDestroyed() && (swap.manifest.Window.Minimized || win.IsVisible()) {
				showSwappedWindow(win, swap.manifest.Window, swap.v1HWND)
				sh.recordHealthyFirstFrame(true)
				_ = swap.SendReadyAck(true, "")
				sh.startUIWakeListenerWithRetry()
				if sh.hotUpdate != nil {
					sh.hotUpdate.Start()
				}
				return
			}
			_ = swap.SendReadyAck(false, "window failed to become ready within 5s")
			if !win.IsDestroyed() {
				win.Close()
			}
			_ = sh.Close()
		})
	}

	win.OnReadyToShow(complete)
	go func() {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			if !sh.closed.Load() {
				if !sh.uiCtx.Post(failTimeout) {
					failTimeout()
				}
			}
		case <-sh.lifeCtx.Done():
		}
	}()
}
