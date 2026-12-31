// Package chat implements NeoWarp's headless native CLI chat engine (adapters,
// journal, delivery queues, coalescing, checkpoints, handoff) with zero UI deps.
package chat

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/attachments"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	"github.com/Rycen7822/NeoWarp/core/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/chat/termback"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
)

var (
	ErrInvalidArgument    = errors.New("chat: invalid argument")
	ErrSessionClosed      = errors.New("chat session is closed")
	ErrStreamBackpressure = errors.New("chat stream backpressure limit reached")
	ErrSourceNotFound     = errors.New("chat: source file not found")
)

// SessionLaunchOverrides lets the host attach per-session bot launch context
// (home dir, preamble, CLI env) without coupling core/chat to bot packages.
type SessionLaunchOverrides struct {
	WSLDistro    string
	CWD          string
	EnsureCWD    bool
	AccountHome  string
	Instructions string
	Env          map[string]string
	SkillDirs    []string
}

type ModelProbeOverrides struct {
	WSLDistro  string
	Endpoint   string
	AuthHeader string
	AuthToken  string
}

type ServiceOptions struct {
	DB                        *sql.DB
	ReaderDB                  *sql.DB
	AttachmentsDir            string
	RepoRoot                  string
	EnableLiveAdapters        bool
	AdapterFactory            func(providerKind string) (adapters.Adapter, error)
	AgentHost                 *agenthost.Manager
	HandoffDataDir            string
	CatalogProbe              catalog.Probe
	RevertProvider            func(ctx context.Context, rec checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error)
	ResolveSessionLaunch      func(ctx context.Context, sess chatjournal.Session, providerKind string) SessionLaunchOverrides
	ResolveModelProbe         func(ctx context.Context, req ListModelsRequest) ModelProbeOverrides
	ResolveMCPServers         func(ctx context.Context, sess chatjournal.Session, provider string) []adapters.MCPServerSpec
	OnSessionClosed           func(sessionID string)
	OnSwarmToolObserved       func(sessionID string)
	OnProviderSessionBound    func(sessionID, providerSessionID string)
	OnSessionTitleChanged     func(sessionID, title, source string)
	OnTurnFinalized           func()
	EmitWireEvent             func(sessionID string, event chatjournal.WireEvent)
	OwnerPID                  int
	IsProcessAlive            func(int) bool
	AllowQueueAutoDrain       func() bool
	WSLRunningChecker         termback.WSLRunningChecker
	ResolveExternalTranscript func(ctx context.Context, sess chatjournal.Session) (string, error)
	ExternalSyncPollInterval  time.Duration
}

// Service owns headless chat session state, streaming coalescers, attachment
// staging, and live CLI adapter orchestration.
type Service struct {
	opts        ServiceOptions
	db          *sql.DB
	readerDB    *sql.DB
	journal     *chatjournal.Store
	delivery    *delivery.Manager
	catalog     *catalog.Service
	checkpoints *checkpoints.Service
	rewinder    *checkpoints.RewindOrchestrator
	attachments *attachments.Store
	prompts     *PromptRegistry
	leases      *handoff.LeaseStore

	ownerPID             int
	ownerStartedAt       int64
	ownerFences          map[string]int64
	streamMu             sync.RWMutex
	streams              map[string]*sessionStream
	liveMu               sync.Mutex
	liveOpenLocks        map[string]*sync.Mutex
	liveSessions         map[string]*liveSessionEntry
	liveTurns            map[string]*liveTurnState
	liveSessionLife      map[string]liveSessionLife
	dispatchGen          map[string]uint64
	liveResetGen         map[string]uint64
	clearGen             map[string]uint64
	activeDispatches     map[string]map[uint64]uint64
	nextDispatchID       atomic.Uint64
	sessionPlans         map[string][]adapters.PlanStep
	sessionCommands      map[string][]adapters.SlashCommand
	closedSessions       map[string]struct{}
	turn1Ineligible      map[string]bool
	foreignQueueWatchers map[string]struct{}
	cmdCacheMu           sync.Mutex
	cmdCache             map[string]*cmdCacheEntry
	cmdInFlight          map[string]*cmdInFlightCall
	cmdSchemaReady       bool
	optSchemaMu          sync.Mutex
	optSchemaReady       bool
	liveCtx              context.Context
	liveCancel           context.CancelFunc
	liveWG               sync.WaitGroup
	sendMu               sync.Mutex
	detachingForHotSwap  atomic.Bool
	extSyncMu            sync.Mutex
	extSyncLocks         map[string]*sync.Mutex
	extSyncStates        map[string]*externalTranscriptSyncState
	extSyncPollers       map[string]context.CancelFunc
}

// NewService constructs a chat Service over opts.DB and launches an initial
// bounded attachment sweep. Callers retain ownership of opts.DB.
func NewService(opts ServiceOptions) (*Service, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("%w: database is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(opts.AttachmentsDir) == "" {
		return nil, fmt.Errorf("%w: attachments directory is required", ErrInvalidArgument)
	}
	readerDB := opts.ReaderDB
	if readerDB == nil {
		readerDB = opts.DB
	}
	js, err := chatjournal.NewStore(chatjournal.StoreOptions{Writer: opts.DB, Reader: readerDB})
	if err != nil {
		return nil, err
	}
	dm, err := delivery.NewManager(delivery.ManagerOptions{DB: opts.DB})
	if err != nil {
		return nil, err
	}
	cat, err := catalog.NewService(catalog.ServiceOptions{DB: opts.DB, ReaderDB: readerDB})
	if err != nil {
		return nil, err
	}
	cpSvc, err := checkpoints.NewService(checkpoints.ServiceOptions{DB: opts.DB})
	if err != nil {
		return nil, err
	}
	rw, err := checkpoints.NewRewindOrchestrator(opts.DB, cpSvc, nil)
	if err != nil {
		return nil, err
	}
	attStore, err := attachments.NewStore(attachments.StoreOptions{
		RootDir: opts.AttachmentsDir,
		DB:      opts.DB,
	})
	if err != nil {
		return nil, err
	}
	leaseStore, err := handoff.NewLeaseStore(opts.DB, nil, handoff.DefaultLeaseTTL)
	if err != nil {
		return nil, err
	}
	ownerPID := opts.OwnerPID
	if ownerPID <= 0 {
		ownerPID = os.Getpid()
	}
	liveCtx, liveCancel := context.WithCancel(context.Background())
	svc := &Service{
		opts:                 opts,
		db:                   opts.DB,
		readerDB:             readerDB,
		journal:              js,
		delivery:             dm,
		catalog:              cat,
		checkpoints:          cpSvc,
		rewinder:             rw,
		attachments:          attStore,
		prompts:              NewPromptRegistry(opts.DB),
		leases:               leaseStore,
		ownerPID:             ownerPID,
		ownerStartedAt:       time.Now().UTC().UnixNano(),
		ownerFences:          make(map[string]int64),
		streams:              make(map[string]*sessionStream),
		liveOpenLocks:        make(map[string]*sync.Mutex),
		liveSessions:         make(map[string]*liveSessionEntry),
		liveTurns:            make(map[string]*liveTurnState),
		liveSessionLife:      make(map[string]liveSessionLife),
		dispatchGen:          make(map[string]uint64),
		liveResetGen:         make(map[string]uint64),
		clearGen:             make(map[string]uint64),
		activeDispatches:     make(map[string]map[uint64]uint64),
		sessionPlans:         make(map[string][]adapters.PlanStep),
		sessionCommands:      make(map[string][]adapters.SlashCommand),
		closedSessions:       make(map[string]struct{}),
		turn1Ineligible:      make(map[string]bool),
		foreignQueueWatchers: make(map[string]struct{}),
		cmdCache:             make(map[string]*cmdCacheEntry),
		cmdInFlight:          make(map[string]*cmdInFlightCall),
		extSyncLocks:         make(map[string]*sync.Mutex),
		extSyncStates:        make(map[string]*externalTranscriptSyncState),
		extSyncPollers:       make(map[string]context.CancelFunc),
		liveCtx:              liveCtx,
		liveCancel:           liveCancel,
	}
	js.SetBeforeUpsertHook(svc.FlushStream)
	recCtx, recCancel := context.WithTimeout(svc.liveCtx, 5*time.Second)
	_ = svc.ensureSessionOptionsTable(recCtx)
	_, _ = svc.ReattachHostedSessionsOnStartup(recCtx)
	_ = svc.RecoverOnRestart(recCtx)
	recCancel()
	svc.liveWG.Add(1)
	go func() {
		defer svc.liveWG.Done()
		sweepCtx, cancel := context.WithTimeout(svc.liveCtx, 5*time.Second)
		defer cancel()
		_, _ = attStore.Sweep(sweepCtx)
	}()
	return svc, nil
}

// Close cancels and drains all live adapter sessions and shuts down every
// active stream coalescer without closing the caller-owned database pool.
func (s *Service) Close() {
	if s == nil {
		return
	}
	if s.prompts != nil {
		s.prompts.Close("service closed")
	}
	s.stopAllExternalSyncPollers()
	s.closeAllLiveSessions()
	s.closeAllStreams()
}

func (s *Service) Delivery() *delivery.Manager {
	if s == nil {
		return nil
	}
	return s.delivery
}

// IsSessionLiveRunning reports whether sessionID currently has an active turn
// or in-flight dispatch in this Service instance.
func (s *Service) IsSessionLiveRunning(sessionID string) bool {
	if s == nil {
		return false
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	return s.isTurnRunning(sid) || s.hasActiveDispatch(sid)
}

func (s *Service) readDB() *sql.DB {
	if s == nil {
		return nil
	}
	if s.readerDB != nil {
		return s.readerDB
	}
	return s.db
}

func newChatID(prefix string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(raw[:]))
}
