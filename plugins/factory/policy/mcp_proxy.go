package policy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultSessionProxyIdleTTL = 20 * time.Minute
	maxSessionProxyBodyBytes   = 2 << 20
	defaultGHTokenCacheTTL     = 45 * time.Minute
)

// Sentinel errors returned by SessionMCPProxy slot lifecycle and binding checks.
var (
	ErrSessionSlotBusy     = errors.New("policy: session MCP proxy slot already bound to an active turn")
	ErrSessionSlotUnknown  = errors.New("policy: unknown or revoked session MCP proxy slot")
	ErrSessionSlotReleased = errors.New("policy: session MCP proxy slot already released")
	ErrSessionProxyClosed  = errors.New("policy: session MCP proxy closed")
)

type sessionProcKey struct {
	provider  string
	sessionID string
}

// MCPRoute describes one upstream HTTP route or in-process handler mounted for an active turn.
type MCPRoute struct {
	ServerName      string
	UpstreamURL     string
	UpstreamHeaders map[string]string
	Handler         http.Handler
}

type sessionMCPTurn struct {
	taskID string
	ctx    context.Context
	cancel context.CancelFunc
	routes map[string]MCPRoute
}

type sessionMCPSlot struct {
	token     string
	mu        sync.RWMutex
	active    *sessionMCPTurn
	attached  *sessionProcKey
	idleTimer *time.Timer
	released  bool
}

// SessionMCPProxy implements a Multica-style 256-bit per-process isolated loopback MCP proxy.
type SessionMCPProxy struct {
	mu           sync.Mutex
	idleTTL      time.Duration
	closed       bool
	listener     net.Listener
	server       *http.Server
	addr         string
	slotsByToken map[string]*sessionMCPSlot
	sessionSlots map[sessionProcKey]*sessionMCPSlot
	httpClient   *http.Client
}

// NewSessionMCPProxy constructs a per-process isolated 256-bit loopback SessionMCPProxy.
func NewSessionMCPProxy(idleTTL time.Duration) *SessionMCPProxy {
	if idleTTL <= 0 {
		idleTTL = defaultSessionProxyIdleTTL
	}
	return &SessionMCPProxy{
		idleTTL:      idleTTL,
		slotsByToken: make(map[string]*sessionMCPSlot),
		sessionSlots: make(map[sessionProcKey]*sessionMCPSlot),
		httpClient:   &http.Client{Timeout: 90 * time.Second},
	}
}

func (p *SessionMCPProxy) ensureStartedLocked() (string, error) {
	if p.closed {
		return "", ErrSessionProxyClosed
	}
	if p.listener != nil && p.addr != "" {
		return p.addr, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listen session MCP proxy: %w", err)
	}
	srv := &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 5 * time.Second,
	}
	p.listener = ln
	p.server = srv
	p.addr = ln.Addr().String()
	go func() {
		_ = srv.Serve(ln)
	}()
	return p.addr, nil
}

// Address returns the bound loopback host:port once started, or empty if not yet started.
func (p *SessionMCPProxy) Address() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.addr
}

// Close shuts down the loopback listener and revokes all active and parked slot tokens.
func (p *SessionMCPProxy) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	srv := p.server
	ln := p.listener
	p.server = nil
	p.listener = nil
	p.addr = ""
	slots := make([]*sessionMCPSlot, 0, len(p.slotsByToken))
	for tok, s := range p.slotsByToken {
		delete(p.slotsByToken, tok)
		slots = append(slots, s)
	}
	clear(p.sessionSlots)
	p.mu.Unlock()

	for _, slot := range slots {
		slot.mu.Lock()
		slot.released = true
		slot.attached = nil
		if slot.idleTimer != nil {
			slot.idleTimer.Stop()
			slot.idleTimer = nil
		}
		if slot.active != nil {
			slot.active.cancel()
			slot.active = nil
		}
		slot.mu.Unlock()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

// AcquireFreshSlot always mints a brand-new unique 256-bit (64 hex chars) slot token.
func (p *SessionMCPProxy) AcquireFreshSlot() (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	addr, err := p.ensureStartedLocked()
	if err != nil {
		return "", "", err
	}
	token, err := p.newFreshSlotLocked()
	if err != nil {
		return "", "", err
	}
	return addr, token, nil
}

// AcquireSlotForRun reuses an idle slot only for the exact parked (provider, priorSessionID) process.
func (p *SessionMCPProxy) AcquireSlotForRun(provider, priorSessionID string, warmEligible bool) (
	addr string, slotToken string, reused bool, err error,
) {
	p.mu.Lock()
	defer p.mu.Unlock()
	addr, err = p.ensureStartedLocked()
	if err != nil {
		return "", "", false, err
	}
	if warmEligible && provider != "" && priorSessionID != "" {
		procKey := sessionProcKey{provider: provider, sessionID: priorSessionID}
		if existing, ok := p.sessionSlots[procKey]; ok {
			existing.mu.Lock()
			if !existing.released && existing.active == nil {
				if existing.idleTimer != nil {
					existing.idleTimer.Stop()
					existing.idleTimer = nil
				}
				tok := existing.token
				existing.mu.Unlock()
				return addr, tok, true, nil
			}
			existing.mu.Unlock()
		}
	}
	token, err := p.newFreshSlotLocked()
	if err != nil {
		return "", "", false, err
	}
	return addr, token, false, nil
}

func (p *SessionMCPProxy) newFreshSlotLocked() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate 256-bit slot token: %w", err)
	}
	token := hex.EncodeToString(raw)
	p.slotsByToken[token] = &sessionMCPSlot{token: token}
	return token, nil
}

// BindTurn activates taskID routes on slotToken and fails closed if the slot is already active.
func (p *SessionMCPProxy) BindTurn(
	lifetimeCtx context.Context,
	slotToken string,
	taskID string,
	routes map[string]MCPRoute,
) (func(), error) {
	slot := p.lookupSlot(slotToken)
	if slot == nil {
		return nil, ErrSessionSlotUnknown
	}
	turnCtx, turnCancel := context.WithCancel(lifetimeCtx)
	turn := &sessionMCPTurn{
		taskID: taskID,
		ctx:    turnCtx,
		cancel: turnCancel,
		routes: maps.Clone(routes),
	}

	slot.mu.Lock()
	if slot.released {
		slot.mu.Unlock()
		turnCancel()
		return nil, ErrSessionSlotReleased
	}
	if slot.active != nil {
		slot.mu.Unlock()
		turnCancel()
		return nil, ErrSessionSlotBusy
	}
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
		slot.idleTimer = nil
	}
	slot.active = turn
	slot.mu.Unlock()

	var once sync.Once
	unbind := func() {
		once.Do(func() {
			turnCancel()
			p.unbindTurnTarget(slot, turn)
		})
	}
	stopWatch := context.AfterFunc(lifetimeCtx, unbind)
	return func() {
		stopWatch()
		unbind()
	}, nil
}

// UnbindTurn immediately clears active credentials and routes on slotToken so idle requests return 503.
func (p *SessionMCPProxy) UnbindTurn(slotToken string) {
	slot := p.lookupSlot(slotToken)
	if slot == nil {
		return
	}
	slot.mu.Lock()
	active := slot.active
	slot.active = nil
	if active != nil {
		active.cancel()
	}
	if slot.attached != nil && p.idleTTL > 0 && !slot.released {
		if slot.idleTimer != nil {
			slot.idleTimer.Stop()
		}
		slot.idleTimer = time.AfterFunc(p.idleTTL, func() {
			p.deleteSlotIfIdle(slot)
		})
	}
	slot.mu.Unlock()
}

func (p *SessionMCPProxy) unbindTurnTarget(slot *sessionMCPSlot, target *sessionMCPTurn) {
	slot.mu.Lock()
	if slot.active != target {
		slot.mu.Unlock()
		return
	}
	slot.active = nil
	if slot.attached != nil && p.idleTTL > 0 && !slot.released {
		if slot.idleTimer != nil {
			slot.idleTimer.Stop()
		}
		slot.idleTimer = time.AfterFunc(p.idleTTL, func() {
			p.deleteSlotIfIdle(slot)
		})
	}
	slot.mu.Unlock()
}

// ParkSession strictly calls UnbindTurn before attaching slotToken to a parked warm process.
func (p *SessionMCPProxy) ParkSession(slotToken, provider, sessionID string) error {
	if slotToken == "" || provider == "" || sessionID == "" {
		return ErrSessionSlotUnknown
	}
	p.UnbindTurn(slotToken)
	procKey := sessionProcKey{provider: provider, sessionID: sessionID}

	p.mu.Lock()
	slot, ok := p.slotsByToken[slotToken]
	if !ok {
		p.mu.Unlock()
		return ErrSessionSlotUnknown
	}
	var displaced *sessionMCPSlot
	if prev, hadPrev := p.sessionSlots[procKey]; hadPrev && prev != slot {
		displaced = prev
	}
	p.sessionSlots[procKey] = slot
	p.mu.Unlock()

	slot.mu.Lock()
	if slot.released {
		slot.mu.Unlock()
		return ErrSessionSlotReleased
	}
	keyCopy := procKey
	slot.attached = &keyCopy
	if slot.active == nil && p.idleTTL > 0 {
		if slot.idleTimer != nil {
			slot.idleTimer.Stop()
		}
		slot.idleTimer = time.AfterFunc(p.idleTTL, func() {
			p.deleteSlotIfIdle(slot)
		})
	}
	slot.mu.Unlock()

	if displaced != nil {
		displaced.mu.Lock()
		if displaced.attached != nil && *displaced.attached == procKey {
			displaced.attached = nil
		}
		displaced.mu.Unlock()
		p.deleteSlotIfIdle(displaced)
	}
	return nil
}

// ReleaseSlot strictly calls UnbindTurn before permanently revoking and deleting slotToken.
func (p *SessionMCPProxy) ReleaseSlot(slotToken string) {
	if p == nil || slotToken == "" {
		return
	}
	p.UnbindTurn(slotToken)

	p.mu.Lock()
	slot, ok := p.slotsByToken[slotToken]
	if !ok {
		p.mu.Unlock()
		return
	}
	slot.mu.Lock()
	if slot.active != nil {
		slot.active.cancel()
		slot.active = nil
	}
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
		slot.idleTimer = nil
	}
	if slot.attached != nil {
		if cur, exists := p.sessionSlots[*slot.attached]; exists && cur == slot {
			delete(p.sessionSlots, *slot.attached)
		}
		slot.attached = nil
	}
	slot.released = true
	slot.mu.Unlock()
	delete(p.slotsByToken, slotToken)
	p.mu.Unlock()
}

// DetachSession unlinks a parked process and destroys its slot token once idle.
func (p *SessionMCPProxy) DetachSession(provider, sessionID string) {
	if p == nil || provider == "" || sessionID == "" {
		return
	}
	procKey := sessionProcKey{provider: provider, sessionID: sessionID}
	p.mu.Lock()
	slot, ok := p.sessionSlots[procKey]
	if !ok {
		p.mu.Unlock()
		return
	}
	delete(p.sessionSlots, procKey)
	p.mu.Unlock()

	slot.mu.Lock()
	if slot.attached != nil && *slot.attached == procKey {
		slot.attached = nil
	}
	slot.mu.Unlock()
	p.deleteSlotIfIdle(slot)
}

func (p *SessionMCPProxy) deleteSlotIfIdle(slot *sessionMCPSlot) {
	p.mu.Lock()
	defer p.mu.Unlock()

	slot.mu.Lock()
	if slot.active != nil {
		slot.mu.Unlock()
		return
	}
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
		slot.idleTimer = nil
	}
	if slot.attached != nil {
		if cur, exists := p.sessionSlots[*slot.attached]; exists && cur == slot {
			delete(p.sessionSlots, *slot.attached)
		}
		slot.attached = nil
	}
	slot.released = true
	slot.mu.Unlock()

	if cur, ok := p.slotsByToken[slot.token]; ok && cur == slot {
		delete(p.slotsByToken, slot.token)
	}
}

func (p *SessionMCPProxy) lookupSlot(token string) *sessionMCPSlot {
	if token == "" {
		return nil
	}
	p.mu.Lock()
	slot := p.slotsByToken[token]
	p.mu.Unlock()
	if slot == nil {
		return nil
	}
	if len(slot.token) != len(token) || subtle.ConstantTimeCompare([]byte(slot.token), []byte(token)) != 1 {
		return nil
	}
	return slot
}

// ServeHTTP handles /s/<slotToken>/<routePath> requests, returning 401 on stale tokens and 503 on unbound slots.
func (p *SessionMCPProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/s/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	slotToken, routePath, ok := strings.Cut(rest, "/")
	if !ok || slotToken == "" || routePath == "" {
		http.NotFound(w, r)
		return
	}
	slot := p.lookupSlot(slotToken)
	if slot == nil {
		http.Error(w, "invalid or revoked session MCP token", http.StatusUnauthorized)
		return
	}

	slot.mu.RLock()
	active := slot.active
	released := slot.released
	slot.mu.RUnlock()
	if released {
		http.Error(w, "revoked session MCP slot", http.StatusUnauthorized)
		return
	}
	if active == nil || active.ctx.Err() != nil {
		http.Error(w, "session MCP proxy inactive", http.StatusServiceUnavailable)
		return
	}
	route, ok := active.routes[routePath]
	if !ok {
		http.NotFound(w, r)
		return
	}

	fwdCtx, fwdCancel := context.WithCancel(r.Context())
	defer fwdCancel()
	stopWatch := context.AfterFunc(active.ctx, fwdCancel)
	defer stopWatch()

	if route.Handler != nil {
		route.Handler.ServeHTTP(w, r.WithContext(fwdCtx))
		return
	}
	p.forwardUpstream(w, r.WithContext(fwdCtx), route)
}

func (p *SessionMCPProxy) forwardUpstream(w http.ResponseWriter, r *http.Request, route MCPRoute) {
	switch r.Method {
	case http.MethodPost, http.MethodGet, http.MethodDelete:
	default:
		w.Header().Set("Allow", "POST, GET, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body io.Reader
	if r.Body != nil && r.Method == http.MethodPost {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxSessionProxyBodyBytes+1))
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		if len(raw) > maxSessionProxyBodyBytes {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, route.UpstreamURL, body)
	if err != nil {
		http.Error(w, "invalid upstream URL", http.StatusInternalServerError)
		return
	}
	for _, hdr := range []string{"Content-Type", "Accept", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-ID"} {
		if v := r.Header.Get(hdr); v != "" {
			req.Header.Set(hdr, v)
		}
	}
	for k, v := range route.UpstreamHeaders {
		req.Header.Set(k, v)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		http.Error(w, "upstream MCP server unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, hdr := range []string{"Content-Type", "Mcp-Session-Id", "Mcp-Protocol-Version"} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, maxSessionProxyBodyBytes))
}

// GHAuthMode classifies the resolved GitHub CLI credential routing mode.
type GHAuthMode string

const (
	GHAuthModeBot          GHAuthMode = "bot"
	GHAuthModeHostFallback GHAuthMode = "host_fallback"
	GHAuthModeBlocked      GHAuthMode = "blocked"
)

// GHRunContext carries the four ownership and execution invariants evaluated by GHAuthGuard.
type GHRunContext struct {
	TaskID                 string
	TaskCtx                context.Context
	RuntimeMode            string
	RuntimeOwnerID         string
	InitiatorID            string
	Unattended             bool
	WorkspaceGitHubEnabled bool
	RepoURL                string
	OperationKind          string
}

// GHAuthDecision reports whether gh credentials may use a minted bot token, personal local fallback, or are blocked.
type GHAuthDecision struct {
	Mode   GHAuthMode `json:"mode"`
	Token  string     `json:"token,omitempty"`
	Reason string     `json:"reason,omitempty"`
}

// GHRepoTokenMinter mints short-lived GitHub App installation tokens scoped to a repository.
type GHRepoTokenMinter func(ctx context.Context, repoURL string) (token string, managed bool, err error)

type cachedGHToken struct {
	taskID    string
	token     string
	expiresAt time.Time
}

// GHAuthGuard enforces the 4-layer fail-closed local gh credential isolation guard.
type GHAuthGuard struct {
	minter GHRepoTokenMinter
	ttl    time.Duration
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]cachedGHToken
}

// NewGHAuthGuard constructs a 4-layer fail-closed local gh credential guard.
func NewGHAuthGuard(minter GHRepoTokenMinter) *GHAuthGuard {
	return &GHAuthGuard{
		minter: minter,
		ttl:    defaultGHTokenCacheTTL,
		now:    time.Now,
		cache:  make(map[string]cachedGHToken),
	}
}

// CanUsePersonalLocalFallback fails closed unless all 4 ownership and direct-human invariants hold.
func CanUsePersonalLocalFallback(run GHRunContext) bool {
	if !strings.EqualFold(strings.TrimSpace(run.RuntimeMode), "local") {
		return false
	}
	if run.Unattended {
		return false
	}
	owner := strings.TrimSpace(run.RuntimeOwnerID)
	initiator := strings.TrimSpace(run.InitiatorID)
	if owner == "" || initiator == "" {
		return false
	}
	return owner == initiator
}

// ClearTaskTokens evicts every cached GitHub App installation token belonging to taskID.
func (g *GHAuthGuard) ClearTaskTokens(taskID string) {
	if taskID == "" {
		return
	}
	g.mu.Lock()
	for k, v := range g.cache {
		if v.taskID == taskID {
			delete(g.cache, k)
		}
	}
	g.mu.Unlock()
}

// Resolve determines scoped gh credentials fail-closed so unattended runs never borrow ~/.config/gh.
func (g *GHAuthGuard) Resolve(ctx context.Context, run GHRunContext) GHAuthDecision {
	if run.TaskCtx != nil && run.TaskCtx.Err() != nil {
		return GHAuthDecision{Mode: GHAuthModeBlocked, Reason: "task context is no longer active"}
	}
	allowPersonal := CanUsePersonalLocalFallback(run)

	if strings.EqualFold(strings.TrimSpace(run.OperationKind), "host_only") {
		if !allowPersonal {
			return GHAuthDecision{
				Mode:   GHAuthModeBlocked,
				Reason: "host-only gh operations cannot borrow personal ~/.config/gh outside confirmed owner-initiated local runs",
			}
		}
		return GHAuthDecision{Mode: GHAuthModeHostFallback, Reason: "confirmed owner-initiated local host fallback"}
	}

	if !run.WorkspaceGitHubEnabled {
		if !allowPersonal {
			return GHAuthDecision{
				Mode:   GHAuthModeBlocked,
				Reason: "workspace GitHub integration disabled and unattended/non-owner runs cannot borrow local gh credentials",
			}
		}
		return GHAuthDecision{Mode: GHAuthModeHostFallback, Reason: "workspace GitHub paused; direct local owner fallback"}
	}

	repoURL := strings.TrimSpace(run.RepoURL)
	if repoURL != "" && g.minter != nil && strings.Contains(strings.ToLower(repoURL), "github.com") {
		cacheKey := run.TaskID + "|" + strings.ToLower(repoURL)
		if run.TaskID != "" {
			if tok, ok := g.getCachedToken(cacheKey); ok {
				return GHAuthDecision{Mode: GHAuthModeBot, Token: tok}
			}
		}
		token, managed, err := g.minter(ctx, repoURL)
		if err != nil {
			return GHAuthDecision{
				Mode:   GHAuthModeBlocked,
				Reason: "failed to mint repository GitHub App token (fail-closed): " + err.Error(),
			}
		}
		if run.TaskCtx != nil && run.TaskCtx.Err() != nil {
			return GHAuthDecision{Mode: GHAuthModeBlocked, Reason: "task ended while minting repository token"}
		}
		if managed && token != "" {
			if run.TaskID != "" {
				g.putCachedToken(cacheKey, run.TaskID, token)
			}
			return GHAuthDecision{Mode: GHAuthModeBot, Token: token}
		}
	}

	if !allowPersonal {
		return GHAuthDecision{
			Mode:   GHAuthModeBlocked,
			Reason: "repository outside workspace GitHub App scope; unattended/non-owner runs cannot borrow ~/.config/gh",
		}
	}
	return GHAuthDecision{Mode: GHAuthModeHostFallback, Reason: "direct local owner fallback"}
}

func (g *GHAuthGuard) getCachedToken(key string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, ok := g.cache[key]
	if !ok {
		return "", false
	}
	if g.now().After(entry.expiresAt) {
		delete(g.cache, key)
		return "", false
	}
	return entry.token, true
}

func (g *GHAuthGuard) putCachedToken(key, taskID, token string) {
	g.mu.Lock()
	g.cache[key] = cachedGHToken{
		taskID:    taskID,
		token:     token,
		expiresAt: g.now().Add(g.ttl),
	}
	g.mu.Unlock()
}

// EnsureEmptyGHConfigDir prepares an isolated empty GH_CONFIG_DIR preventing fallback to ~/.config/gh.
func EnsureEmptyGHConfigDir(baseDir string) (string, error) {
	dir := filepath.Join(baseDir, "empty-gh-config")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create empty gh config dir: %w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dir, 0o700)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("read empty gh config dir: %w", err)
	}
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dir, 0o500)
	}
	return dir, nil
}
