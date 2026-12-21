// Package chat implements NeoWarp's headless native CLI chat engine and live
// session runtime (adapter orchestration, canonical journal, delivery queues,
// stream coalescing, checkpoints, attachments, and terminal handoff) with zero
// UI, terminal VT, or WebView dependencies.
package chat

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/attachments"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

var (
	// ErrInvalidArgument indicates missing or malformed chat operation parameters.
	ErrInvalidArgument = errors.New("chat: invalid argument")
	// ErrSessionClosed indicates a mutating operation targeted a closed chat session.
	ErrSessionClosed = errors.New("chat session is closed")
	// ErrStreamBackpressure indicates the per-session stream coalescer reached its cap.
	ErrStreamBackpressure = errors.New("chat stream backpressure limit reached")
	// ErrSourceNotFound indicates a referenced attachment source file does not exist.
	ErrSourceNotFound = errors.New("chat: source file not found")
)

// SessionLaunchOverrides lets the daemon host attach per-session launch context
// (such as a Bot's home directory, standing preamble instructions, and CLI env)
// without coupling internal/chat directly to bot packages.
type SessionLaunchOverrides struct {
	CWD          string
	AccountHome  string
	Instructions string
	Env          map[string]string
}

// ServiceOptions configures a headless chat Service instance.
type ServiceOptions struct {
	DB                   *sql.DB
	AttachmentsDir       string
	RepoRoot             string
	EnableLiveAdapters   bool
	AdapterFactory       func(providerKind string) (adapters.Adapter, error)
	CatalogProbe         catalog.Probe
	RevertProvider       func(ctx context.Context, rec checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error)
	ResolveSessionLaunch func(ctx context.Context, sess chatjournal.Session, providerKind string) SessionLaunchOverrides
	ResolveMCPServers    func(ctx context.Context, sess chatjournal.Session, provider string) []adapters.MCPServerSpec
	OnSessionClosed      func(sessionID string)
	EmitWireEvent        func(sessionID string, event chatjournal.WireEvent)
}

// Service owns headless chat session state, streaming coalescers, attachment
// staging, and live CLI adapter orchestration.
type Service struct {
	opts        ServiceOptions
	db          *sql.DB
	journal     *chatjournal.Store
	delivery    *delivery.Manager
	catalog     *catalog.Service
	checkpoints *checkpoints.Service
	rewinder    *checkpoints.RewindOrchestrator
	attachments *attachments.Store
	prompts     *PromptRegistry

	streamMu        sync.Mutex
	streams         map[string]*sessionStream
	liveMu          sync.Mutex
	liveOpenMu      sync.Mutex
	liveSessions    map[string]*liveSessionEntry
	liveTurns       map[string]*liveTurnState
	liveSessionLife map[string]liveSessionLife
	sessionPlans    map[string][]adapters.PlanStep
	closedSessions  map[string]struct{}
	optSchemaMu     sync.Mutex
	optSchemaReady  bool
	liveCtx         context.Context
	liveCancel      context.CancelFunc
	liveWG          sync.WaitGroup
	sendMu          sync.Mutex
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
	js, err := chatjournal.NewStore(chatjournal.StoreOptions{Writer: opts.DB, Reader: opts.DB})
	if err != nil {
		return nil, err
	}
	dm, err := delivery.NewManager(delivery.ManagerOptions{DB: opts.DB})
	if err != nil {
		return nil, err
	}
	cat, err := catalog.NewService(catalog.ServiceOptions{DB: opts.DB})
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
	liveCtx, liveCancel := context.WithCancel(context.Background())
	svc := &Service{
		opts:            opts,
		db:              opts.DB,
		journal:         js,
		delivery:        dm,
		catalog:         cat,
		checkpoints:     cpSvc,
		rewinder:        rw,
		attachments:     attStore,
		prompts:         NewPromptRegistry(opts.DB),
		streams:         make(map[string]*sessionStream),
		liveSessions:    make(map[string]*liveSessionEntry),
		liveTurns:       make(map[string]*liveTurnState),
		liveSessionLife: make(map[string]liveSessionLife),
		sessionPlans:    make(map[string][]adapters.PlanStep),
		closedSessions:  make(map[string]struct{}),
		liveCtx:         liveCtx,
		liveCancel:      liveCancel,
	}
	js.SetBeforeUpsertHook(svc.FlushStream)
	recCtx, recCancel := context.WithTimeout(svc.liveCtx, 5*time.Second)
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
	s.closeAllLiveSessions()
	s.closeAllStreams()
}

// Delivery returns the underlying delivery queue and edit-lease manager.
func (s *Service) Delivery() *delivery.Manager {
	if s == nil {
		return nil
	}
	return s.delivery
}

func newChatID(prefix string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(raw[:]))
}
