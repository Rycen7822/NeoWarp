// Package service implements NeoWarp's headless bots service (lifecycle, items,
// workers, groups, relay, proposals, import/export, maintenance, and zero-idle schedules).
package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/groups"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/items"
	"github.com/Rycen7822/NeoWarp/core/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/core/scheduler/triggers"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	maxOrchCheckWaiters = rpcv1.MaxConcurrentRequests / 2
	botScheduleTSFormat = "2006-01-02T15:04:05.000000000Z"
)

var (
	ErrInvalidArgument   = errors.New("bots/service: invalid argument")
	ErrCapabilityDenied  = errors.New("bots/service: capability denied")
	ErrOperationConflict = errors.New("bots/service: operation conflict")
	ErrSessionNotFound   = errors.New("bots/service: session not found")
	ErrNotFound          = errors.New("bots/service: not found")
	ErrWaitPoolExhausted = errors.New("max concurrent orchestration wait calls exceeded")
)

// BotTurnRequest describes one backend-initiated Bot chat turn (schedule, look-around, or suggestion start).
type BotTurnRequest struct {
	Bot       bots.Bot
	SessionID string
	Title     string
	Prompt    string
	ReadOnly  bool
	IsHome    bool
	Kind      string
}

type BotTurnResult struct {
	SessionID string
	ReplyText string
}

// BotTurnRunner dispatches a prompt into a Bot session through the daemon chat service.
type BotTurnRunner func(ctx context.Context, req BotTurnRequest) (BotTurnResult, error)

type Options struct {
	DB                  *sql.DB
	ReaderDB            *sql.DB
	DataDir             string
	Policy              *policy.Engine
	UIExecutor          control.UIActionExecutor
	AutoApproveUI       func() bool
	RelayConfig         *relay.RelayConfig
	RelayOriginResolver func(ctx context.Context, localOrigin string) string
	RelayProcessHandler relay.ProcessHandler
	IsSuspended         func() bool
	TurnRunner          BotTurnRunner
	ExtraSkillDirs      func(context.Context) []string
	WSLRunningCheck     func(context.Context, string) (bool, error)
}

// Service coordinates all headless bots domain subsystems over a caller-owned SQLite DB.
type Service struct {
	db                  *sql.DB
	dataDir             string
	isSuspended         func() bool
	turnRunner          BotTurnRunner
	relayOriginResolver func(ctx context.Context, localOrigin string) string
	manager             *bots.Manager
	items               *items.Store
	orch                *control.Orchestrator
	uiCtrl              *control.UIActionController
	credStore           *relay.CredentialStore
	oauthMgr            *relay.OAuthManager
	relay               *relay.BotToolRelay
	groupsStore         *groups.Store
	groupsRT            *groups.Runtime
	proposals           *maintenance.SkillProposalStore
	dispatcher          *triggers.Dispatcher
	chief               *maintenance.ChiefOfStaff
	power               *maintenance.BackgroundRunPower
	orchWaitSem         chan struct{}

	relayMu        sync.Mutex
	relayOwners    map[string]struct{}
	ownedWorkersMu sync.Mutex
	ownedWorkers   map[string]struct{}
	proposalMu     sync.Mutex
	dispOpMu       sync.Mutex
	schedMu        sync.Mutex
	toolsMu        sync.Mutex
	suggestMu      sync.Mutex
	oauthMu        sync.Mutex
	oauthCancel    map[string]context.CancelFunc
	dispCtx        context.Context
	dispCancel     context.CancelFunc
	schedules      map[string]*scheduleEntry
}

type itemWorkerLinker struct {
	store *items.Store
}

func (l itemWorkerLinker) LinkWorker(ctx context.Context, itemUID, dispatchID string) error {
	_, err := l.store.Link(
		ctx,
		itemUID,
		[]items.LinkInput{{Kind: items.LinkKindWorker, Ref: dispatchID}},
		items.Actor{Kind: "system"},
	)
	return err
}

// New constructs a bots Service, hydrates persisted bot_schedules rows, and starts
// the schedule dispatcher only when at least one hydrated schedule is enabled.
func New(ctx context.Context, opts Options) (*Service, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("%w: database is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(opts.DataDir) == "" {
		return nil, fmt.Errorf("%w: data directory is required", ErrInvalidArgument)
	}
	_, _ = home.InstallSystemSkills(opts.DataDir)
	isSuspended := opts.IsSuspended
	if isSuspended == nil {
		isSuspended = func() bool { return false }
	}
	mgr := bots.NewManager(opts.DB, filepath.Join(opts.DataDir, "bots"), nil)
	mgr.SetReaderDB(opts.ReaderDB)
	if opts.ExtraSkillDirs != nil {
		mgr.SetExtraSkillDirsProvider(opts.ExtraSkillDirs)
	}
	if opts.WSLRunningCheck != nil {
		mgr.SetWSLRunningChecker(opts.WSLRunningCheck)
	}
	itemStore := items.NewStore(opts.DB, nil)
	orch := control.NewOrchestrator(
		opts.DB,
		nil,
		control.WithPolicyEngine(opts.Policy),
		control.WithItemLinker(itemWorkerLinker{store: itemStore}),
	)
	uiCtrl := control.NewUIActionController(control.UIActionConfig{
		AutoApproveUIActions: opts.AutoApproveUI,
		PolicyEngine:         opts.Policy,
		Executor:             opts.UIExecutor,
		DB:                   opts.DB,
	})
	var rcfg relay.RelayConfig
	if opts.RelayConfig != nil {
		rcfg = *opts.RelayConfig
	}
	credStore := rcfg.Store
	if credStore == nil {
		credStore = relay.NewCredentialStore(opts.DataDir, nil)
		rcfg.Store = credStore
	}
	oauthMgr := rcfg.OAuth
	if oauthMgr == nil {
		oauthMgr = relay.NewOAuthManager(credStore, nil, nil)
		rcfg.OAuth = oauthMgr
	}
	if rcfg.ToolURLResolver == nil {
		rcfg.ToolURLResolver = relay.ToolsFileURL
	}
	if rcfg.ProcessHandler == nil && opts.RelayProcessHandler != nil {
		rcfg.ProcessHandler = opts.RelayProcessHandler
	}
	if rcfg.GrantStorePath == "" && opts.RelayConfig == nil {
		rcfg.GrantStorePath = filepath.Join(opts.DataDir, "run", "bot-relay-grants.json")
	}
	grpStore := groups.NewStore(opts.DB, filepath.Join(opts.DataDir, "bot-groups"), nil)
	grpRT := groups.NewRuntime(grpStore, func(ctx context.Context, botIDs []string) ([]groups.BotRef, error) {
		out := make([]groups.BotRef, 0, len(botIDs))
		for _, id := range botIDs {
			b, gerr := mgr.Get(ctx, id)
			if gerr != nil {
				if errors.Is(gerr, bots.ErrBotNotFound) {
					out = append(out, groups.BotRef{ID: id, Name: id, Paused: true})
					continue
				}
				return nil, gerr
			}
			out = append(out, groups.BotRef{ID: b.ID, Name: b.Name, Paused: b.Paused})
		}
		return out, nil
	}, nil)
	svc := &Service{
		db:                  opts.DB,
		dataDir:             opts.DataDir,
		isSuspended:         isSuspended,
		turnRunner:          opts.TurnRunner,
		relayOriginResolver: opts.RelayOriginResolver,
		manager:             mgr,
		items:               itemStore,
		orch:                orch,
		uiCtrl:              uiCtrl,
		credStore:           credStore,
		oauthMgr:            oauthMgr,
		relay:               relay.NewBotToolRelay(rcfg),
		groupsStore:         grpStore,
		groupsRT:            grpRT,
		proposals:           maintenance.NewSkillProposalStore(opts.DB, nil),
		chief:               maintenance.NewChiefOfStaff(opts.DB, opts.Policy, nil),
		power: &maintenance.BackgroundRunPower{
			Clock:        maintenance.NewAwakeClock(maintenance.AwakeClockSources{}),
			ReadFullWake: maintenance.ReadPlatformFullWake,
			HoldAwake:    maintenance.HoldIdleSleep,
		},
		orchWaitSem:  make(chan struct{}, maxOrchCheckWaiters),
		relayOwners:  make(map[string]struct{}),
		ownedWorkers: make(map[string]struct{}),
		oauthCancel:  make(map[string]context.CancelFunc),
		schedules:    make(map[string]*scheduleEntry),
	}
	svc.dispatcher = triggers.NewDispatcher(triggers.WithHandler(func(_ context.Context, ev triggers.TriggerEvent) error {
		return svc.onScheduledTrigger(ev)
	}))
	svc.hydrateSchedules(ctx)
	_ = svc.ResumeSchedules(ctx)
	return svc, nil
}

// Close stops the schedule dispatcher and revokes/closes the loopback relay
// without closing the caller-owned database pool.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.cancelAllPendingOAuth()
	s.stopDispatcher(context.Background())
	s.revokeRelay(context.Background(), true)
}

// SuspendRuntime halts scheduled dispatchers and revokes/closes all relay tokens,
// returning the count of revoked owners and whether the relay listener was active.
func (s *Service) SuspendRuntime(ctx context.Context) (int, bool) {
	if s == nil {
		return 0, false
	}
	s.stopDispatcher(ctx)
	return s.revokeRelay(ctx, true)
}

// StopDispatcher halts scheduled triggers without closing BotToolRelay or revoking tokens.
func (s *Service) StopDispatcher(ctx context.Context) {
	if s == nil {
		return
	}
	s.stopDispatcher(ctx)
}

// ResumeSchedules starts the schedule dispatcher if at least one schedule is enabled and not suspended.
func (s *Service) ResumeSchedules(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.dispOpMu.Lock()
	defer s.dispOpMu.Unlock()
	if s.hasEnabledSchedulesLocked() && !s.isSuspended() {
		return s.startDispatcherLocked(ctx)
	}
	return nil
}

// SuspendRuntimeKeepListener halts scheduled dispatchers and revokes all bot/host
// relay tokens without closing the shared loopback HTTP listener serving /ade/mcp.
func (s *Service) SuspendRuntimeKeepListener(ctx context.Context) (int, bool) {
	if s == nil {
		return 0, false
	}
	s.stopDispatcher(ctx)
	return s.revokeRelay(ctx, false)
}

// GrantRelay lazily grants a loopback BotToolRelay bearer token for owner.
func (s *Service) GrantRelay(
	owner string,
	folders relay.RelayFolders,
	opts relay.GrantOptions,
) (relay.GrantResult, error) {
	res, err := s.relay.Grant(owner, folders, opts)
	if err != nil {
		return relay.GrantResult{}, err
	}
	if s.relayOriginResolver != nil {
		if pub := strings.TrimSpace(s.relayOriginResolver(context.Background(), res.Origin)); pub != "" {
			res.Origin = pub
		}
	}
	s.relayMu.Lock()
	s.relayOwners[owner] = struct{}{}
	s.relayMu.Unlock()
	return res, nil
}

// HasRelayOwner reports whether owner currently has a tracked relay token grant.
func (s *Service) HasRelayOwner(owner string) bool {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	_, ok := s.relayOwners[owner]
	return ok
}

func isActiveWorkerState(state control.WorkerState) bool {
	switch state {
	case control.WorkerStateStarting,
		control.WorkerStateReady,
		control.WorkerStateStartUnknown,
		control.WorkerStateStopping:
		return true
	default:
		return false
	}
}

func (s *Service) trackOwnedWorker(dispatchID string) {
	id := strings.TrimSpace(dispatchID)
	if s == nil || id == "" {
		return
	}
	s.ownedWorkersMu.Lock()
	s.ownedWorkers[id] = struct{}{}
	s.ownedWorkersMu.Unlock()
}

func (s *Service) untrackOwnedWorker(dispatchID string) {
	id := strings.TrimSpace(dispatchID)
	if s == nil || id == "" {
		return
	}
	s.ownedWorkersMu.Lock()
	delete(s.ownedWorkers, id)
	s.ownedWorkersMu.Unlock()
}

// ActiveOwnedWorkers returns active orchestration workers started by this Service instance.
func (s *Service) ActiveOwnedWorkers(ctx context.Context) []control.WorkerDispatch {
	if s == nil {
		return nil
	}
	s.ownedWorkersMu.Lock()
	ids := make([]string, 0, len(s.ownedWorkers))
	for id := range s.ownedWorkers {
		ids = append(ids, id)
	}
	s.ownedWorkersMu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	active := make([]control.WorkerDispatch, 0, len(ids))
	var stale []string
	for _, id := range ids {
		w, err := s.orch.WorkerShow(ctx, id)
		if err != nil || !isActiveWorkerState(w.State) {
			stale = append(stale, id)
			continue
		}
		active = append(active, w)
	}
	if len(stale) > 0 {
		s.ownedWorkersMu.Lock()
		for _, id := range stale {
			delete(s.ownedWorkers, id)
		}
		s.ownedWorkersMu.Unlock()
	}
	return active
}

func (s *Service) Dispatcher() *triggers.Dispatcher { return s.dispatcher }

func (s *Service) Power() *maintenance.BackgroundRunPower { return s.power }

func (s *Service) Relay() *relay.BotToolRelay { return s.relay }

func (s *Service) Proposals() *maintenance.SkillProposalStore { return s.proposals }

func (s *Service) ActiveWaiters() int { return len(s.orchWaitSem) }

func (s *Service) WaitCapacity() int { return cap(s.orchWaitSem) }

func (s *Service) AcquireWaitSlot() bool {
	select {
	case s.orchWaitSem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Service) ReleaseWaitSlot() {
	select {
	case <-s.orchWaitSem:
	default:
	}
}

func (s *Service) revokeRelay(ctx context.Context, closeListener bool) (int, bool) {
	s.relayMu.Lock()
	owners := make([]string, 0, len(s.relayOwners)+1)
	for owner := range s.relayOwners {
		owners = append(owners, owner)
	}
	clear(s.relayOwners)
	s.relayMu.Unlock()

	if botList, err := s.manager.List(ctx); err == nil {
		seen := make(map[string]struct{}, len(owners))
		for _, o := range owners {
			seen[o] = struct{}{}
		}
		for _, b := range botList {
			if _, ok := seen[b.ID]; !ok {
				owners = append(owners, b.ID)
				seen[b.ID] = struct{}{}
			}
		}
	}

	wasListening := s.relay.Listening()
	for _, owner := range owners {
		s.relay.Revoke(owner)
		s.relay.RevokeHostMCP(owner)
	}
	s.relay.Revoke(relay.MCPHostListOwner)
	s.relay.RevokeHostMCP(relay.MCPHostListOwner)
	if closeListener {
		_ = s.relay.Close()
	}
	return len(owners), wasListening
}

func newServiceID(prefix string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(raw[:]))
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
