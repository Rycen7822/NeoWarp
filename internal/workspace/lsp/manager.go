package lsp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

var (
	// ErrInvalidLanguage is returned when Acquire is called with an empty language.
	ErrInvalidLanguage = errors.New("lsp: empty language")
	// ErrInvalidWorkspace is returned when Acquire is called with an invalid workspace.
	ErrInvalidWorkspace = errors.New("lsp: invalid workspace")
	// ErrManagerClosed is returned when Acquire is called after Manager.Close.
	ErrManagerClosed = errors.New("lsp: manager closed")
)

// ServerKey uniquely scopes a language server instance to (Language, WorkspaceID).
type ServerKey struct {
	Language    string
	WorkspaceID workspace.WorkspaceID
}

// ServerSnapshot reports the live supervisor status for one active server key.
type ServerSnapshot struct {
	Key      ServerKey
	Host     workspace.Host
	RefCount int
	Starting bool
}

// ManagerConfig configures an on-demand Manager.
type ManagerConfig struct {
	// Launcher spawns language servers lazily on first Acquire. Defaults to
	// &StdioLauncher{} when nil.
	Launcher Launcher
	// ShutdownTimeout bounds graceful LSP shutdown when the last reference drops.
	// Defaults to DefaultShutdownTimeout.
	ShutdownTimeout time.Duration
}

type managedServer struct {
	key      ServerKey
	host     workspace.Host
	instance ServerInstance
	refs     int
	starting bool
	ready    chan struct{}
	startErr error
}

// Manager implements workspace.LSPManager with lazy per-(language, workspaceID)
// startup, reference counting, and capability annotations that never auto-start
// any server.
type Manager struct {
	launcher        Launcher
	shutdownTimeout time.Duration

	mu           sync.Mutex
	closed       bool
	servers      map[ServerKey]*managedServer
	capabilities map[workspace.WorkspaceID][]LanguageCapability
}

var _ workspace.LSPManager = (*Manager)(nil)

// NewManager creates an idle LSP Manager. No servers are started at creation.
func NewManager(cfg ManagerConfig) *Manager {
	launcher := cfg.Launcher
	if launcher == nil {
		launcher = &StdioLauncher{}
	}
	timeout := cfg.ShutdownTimeout
	if timeout <= 0 {
		timeout = DefaultShutdownTimeout
	}
	return &Manager{
		launcher:        launcher,
		shutdownTimeout: timeout,
		servers:         make(map[ServerKey]*managedServer),
		capabilities:    make(map[workspace.WorkspaceID][]LanguageCapability),
	}
}

// AnnotateWorkspace inspects static root marker files (such as pyproject.toml,
// go.mod, package.json) and records capability availability for ws.ID.
//
// Per NeoWarp ADE §2.1 & §5.1, annotation ONLY records availability metadata
// and NEVER auto-starts Python or any language server.
func (m *Manager) AnnotateWorkspace(wsID workspace.WorkspaceID, rootDir string) []LanguageCapability {
	caps := DetectCapabilities(rootDir)
	return m.storeCapabilities(wsID, caps)
}

// AnnotateWorkspaceFromNames records capability availability from a pre-read
// list of workspace root filenames without touching disk or starting servers.
func (m *Manager) AnnotateWorkspaceFromNames(wsID workspace.WorkspaceID, names []string) []LanguageCapability {
	caps := DetectCapabilitiesFromNames(names)
	return m.storeCapabilities(wsID, caps)
}

func (m *Manager) storeCapabilities(wsID workspace.WorkspaceID, caps []LanguageCapability) []LanguageCapability {
	if wsID == "" {
		return caps
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := cloneCapabilities(caps)
	m.capabilities[wsID] = stored
	return m.decorateCapabilitiesLocked(wsID, stored)
}

// Capabilities returns the annotated language capabilities for wsID, with
// Active reflecting whether an editor currently holds a live LSP reference.
func (m *Manager) Capabilities(wsID workspace.WorkspaceID) []LanguageCapability {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.decorateCapabilitiesLocked(wsID, m.capabilities[wsID])
}

func (m *Manager) decorateCapabilitiesLocked(
	wsID workspace.WorkspaceID,
	base []LanguageCapability,
) []LanguageCapability {
	out := cloneCapabilities(base)
	for i := range out {
		entry := m.servers[ServerKey{Language: out[i].Language, WorkspaceID: wsID}]
		out[i].Active = entry != nil && !entry.starting && entry.refs > 0
	}
	return out
}

func cloneCapabilities(in []LanguageCapability) []LanguageCapability {
	if len(in) == 0 {
		return nil
	}
	out := make([]LanguageCapability, len(in))
	for i, c := range in {
		c.Markers = append([]string(nil), c.Markers...)
		out[i] = c
	}
	return out
}

// Acquire returns a shared JSON-RPC connection to the language server for
// (lang, ws.ID), starting it lazily if not already running. The returned
// release function is idempotent; releasing the final reference terminates the
// language server cleanly.
func (m *Manager) Acquire(
	ctx context.Context,
	lang string,
	ws workspace.Workspace,
) (workspace.LSPConn, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normLang := NormalizeLanguage(lang)
	if normLang == "" {
		return nil, nil, ErrInvalidLanguage
	}
	if strings.TrimSpace(string(ws.ID)) == "" {
		return nil, nil, fmt.Errorf("%w: empty workspace id", ErrInvalidWorkspace)
	}
	if err := ws.Host.Validate(); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrInvalidWorkspace, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	key := ServerKey{Language: normLang, WorkspaceID: ws.ID}

	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, nil, ErrManagerClosed
		}

		entry, exists := m.servers[key]
		if !exists {
			entry = &managedServer{
				key:      key,
				host:     ws.Host,
				refs:     1,
				starting: true,
				ready:    make(chan struct{}),
			}
			m.servers[key] = entry
			m.mu.Unlock()

			return m.startAndAcquire(ctx, entry, normLang, ws)
		}

		if !entry.starting {
			entry.refs++
			conn := entry.instance.Conn()
			m.mu.Unlock()
			return conn, m.makeRelease(entry), nil
		}

		// Another goroutine is starting this (lang, wsID) server. Reserve a
		// reference before waiting so the server won't stop before we inspect it.
		entry.refs++
		ready := entry.ready
		m.mu.Unlock()

		select {
		case <-ready:
			m.mu.Lock()
			if entry.startErr != nil {
				entry.refs--
				err := entry.startErr
				m.mu.Unlock()
				if ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
					continue
				}
				return nil, nil, err
			}
			if m.closed || m.servers[key] != entry || entry.instance == nil {
				entry.refs--
				m.mu.Unlock()
				if m.closed {
					return nil, nil, ErrManagerClosed
				}
				continue
			}
			conn := entry.instance.Conn()
			m.mu.Unlock()
			return conn, m.makeRelease(entry), nil

		case <-ctx.Done():
			m.releaseWaiter(entry)
			return nil, nil, ctx.Err()
		}
	}
}

func (m *Manager) startAndAcquire(
	ctx context.Context,
	entry *managedServer,
	normLang string,
	ws workspace.Workspace,
) (workspace.LSPConn, func(), error) {
	// Detach launcher context from a single caller if another caller joins,
	// while still honoring cancellation if this caller is the sole waiter.
	inst, err := m.launcher.Start(ctx, normLang, ws)

	m.mu.Lock()
	entry.starting = false
	if err != nil || inst == nil {
		if err == nil {
			err = errors.New("lsp: launcher returned nil server instance")
		}
		entry.startErr = err
		entry.refs--
		if m.servers[entry.key] == entry {
			delete(m.servers, entry.key)
		}
		close(entry.ready)
		m.mu.Unlock()
		return nil, nil, err
	}

	if m.closed {
		entry.startErr = ErrManagerClosed
		entry.refs--
		if m.servers[entry.key] == entry {
			delete(m.servers, entry.key)
		}
		close(entry.ready)
		m.mu.Unlock()
		m.shutdownInstance(inst)
		return nil, nil, ErrManagerClosed
	}

	entry.instance = inst
	conn := inst.Conn()
	close(entry.ready)
	m.mu.Unlock()

	return conn, m.makeRelease(entry), nil
}

func (m *Manager) releaseWaiter(entry *managedServer) {
	var toStop ServerInstance
	m.mu.Lock()
	entry.refs--
	if !entry.starting && entry.refs == 0 && entry.instance != nil {
		if m.servers[entry.key] == entry {
			delete(m.servers, entry.key)
		}
		toStop = entry.instance
		entry.instance = nil
	}
	m.mu.Unlock()
	if toStop != nil {
		m.shutdownInstance(toStop)
	}
}

func (m *Manager) makeRelease(entry *managedServer) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			var toStop ServerInstance
			m.mu.Lock()
			if entry.refs > 0 {
				entry.refs--
			}
			if !entry.starting && entry.refs == 0 {
				if m.servers[entry.key] == entry {
					delete(m.servers, entry.key)
				}
				toStop = entry.instance
				entry.instance = nil
			}
			m.mu.Unlock()
			if toStop != nil {
				m.shutdownInstance(toStop)
			}
		})
	}
}

func (m *Manager) shutdownInstance(inst ServerInstance) {
	ctx, cancel := context.WithTimeout(context.Background(), m.shutdownTimeout)
	defer cancel()
	_ = inst.Shutdown(ctx)
}

// ActiveCount returns the number of currently active or starting language servers.
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.servers)
}

// RefCount returns the current active reference count for (lang, wsID).
func (m *Manager) RefCount(lang string, wsID workspace.WorkspaceID) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.servers[ServerKey{Language: NormalizeLanguage(lang), WorkspaceID: wsID}]
	if entry == nil {
		return 0
	}
	return entry.refs
}

// ActiveServers returns a deterministic snapshot of all currently managed servers.
func (m *Manager) ActiveServers() []ServerSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ServerSnapshot, 0, len(m.servers))
	for _, entry := range m.servers {
		out = append(out, ServerSnapshot{
			Key:      entry.key,
			Host:     entry.host,
			RefCount: entry.refs,
			Starting: entry.starting,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key.WorkspaceID != out[j].Key.WorkspaceID {
			return out[i].Key.WorkspaceID < out[j].Key.WorkspaceID
		}
		return out[i].Key.Language < out[j].Key.Language
	})
	return out
}

// Close shuts down every running language server and prevents future Acquires.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	var instances []ServerInstance
	for k, entry := range m.servers {
		if entry.instance != nil {
			instances = append(instances, entry.instance)
			entry.instance = nil
		}
		delete(m.servers, k)
	}
	m.mu.Unlock()

	for _, inst := range instances {
		m.shutdownInstance(inst)
	}
	return nil
}
