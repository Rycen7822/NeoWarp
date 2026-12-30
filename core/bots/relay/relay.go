package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/relay/edgeproxy"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// MCPHostListOwner is the shared relay owner used by non-bot host MCP sessions.
	MCPHostListOwner = "mcp-host-list"
	// MaxRequestBodyBytes caps relay POST request bodies at 16 MiB.
	MaxRequestBodyBytes = 16 * 1024 * 1024
	// RequestHeadersTimeout bounds slow client request headers on the loopback server.
	RequestHeadersTimeout = 10 * time.Second
	// RequestBodyDeadline bounds slowloris POST body delivery on the loopback server.
	RequestBodyDeadline = 10 * time.Second
	// UpstreamPostHeadersDeadline bounds waiting for upstream response headers on POST.
	UpstreamPostHeadersDeadline = 5 * time.Minute
	// UpstreamOtherHeadersDeadline bounds waiting for upstream response headers on GET/DELETE.
	UpstreamOtherHeadersDeadline = 30 * time.Second
	// JSONRPCSignInNeededCode tells MCP clients to sign in without triggering CLI OAuth hijack.
	JSONRPCSignInNeededCode = -32001
	// JSONRPCUnavailableCode indicates a temporary upstream or local credential problem.
	JSONRPCUnavailableCode = -32000
	// SignInNeededMessage is returned inside HTTP 200 JSON-RPC -32001 errors.
	SignInNeededMessage = "Sign in to this app in NeoWarp to use it."

	endedSessionSentinel = "\x00ended"
)

var (
	reRelayPath    = regexp.MustCompile(`^/(bot-tools|mcp-servers|mcp-processes)/([A-Za-z0-9_-]{8,64})/mcp$`)
	errCredEnded   = errors.New("credential ended")
	errHeadersLate = errors.New("upstream headers deadline exceeded")

	hopByHopHeaders = map[string]bool{
		"connection":        true,
		"keep-alive":        true,
		"te":                true,
		"trailer":           true,
		"transfer-encoding": true,
		"upgrade":           true,
	}
	droppedRequestHeaders = map[string]bool{
		"host":            true,
		"content-length":  true,
		"expect":          true,
		"accept-encoding": true,
		"authorization":   true,
		"cookie":          true,
	}
	droppedResponseHeaders = map[string]bool{
		"content-length":   true,
		"content-encoding": true,
		"www-authenticate": true,
	}
)

// RelayScope identifies whether a relayed tool belongs to a bot or the host MCP list.
type RelayScope string

const (
	ScopeBot  RelayScope = "bot"
	ScopeHost RelayScope = "host"
)

// RelayFolders holds the bot and/or host folders reachable by a relay token.
type RelayFolders struct {
	Bot  string
	Host string
}

// RelayPath is the parsed route of a BotToolRelay HTTP request.
type RelayPath struct {
	Scope                   RelayScope
	CredentialID            string
	ProcessID               string
	NormalizeForAntigravity bool
}

// RelayToolURL formats a tool's loopback relay endpoint URL.
func RelayToolURL(origin string, scope RelayScope, credentialID string, normalizeForAgy bool) string {
	seg := "bot-tools"
	if scope == ScopeHost {
		seg = "mcp-servers"
	}
	return relayEndpointURL(origin, seg, credentialID, normalizeForAgy)
}

// RelayProcessURL formats a hosted stdio-process MCP relay endpoint URL.
func RelayProcessURL(origin, processID string, normalizeForAgy bool) string {
	return relayEndpointURL(origin, "mcp-processes", processID, normalizeForAgy)
}

func relayEndpointURL(origin, segment, id string, normalizeForAgy bool) string {
	suffix := ""
	if normalizeForAgy {
		suffix = "?normalize=array-items"
	}
	return strings.TrimRight(origin, "/") + "/" + segment + "/" + id + "/mcp" + suffix
}

// ParseRelayPath validates and parses a BotToolRelay request path and query string.
func ParseRelayPath(rawURL string) (RelayPath, bool) {
	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil {
		return RelayPath{}, false
	}
	m := reRelayPath.FindStringSubmatch(parsed.Path)
	if len(m) != 3 {
		return RelayPath{}, false
	}
	norm := parsed.Query().Get("normalize") == "array-items"
	switch m[1] {
	case "mcp-processes":
		return RelayPath{Scope: ScopeHost, ProcessID: m[2], NormalizeForAntigravity: norm}, true
	case "mcp-servers":
		return RelayPath{Scope: ScopeHost, CredentialID: m[2], NormalizeForAntigravity: norm}, true
	default:
		return RelayPath{Scope: ScopeBot, CredentialID: m[2], NormalizeForAntigravity: norm}, true
	}
}

// CredentialAnswerKind classifies a credential lookup for an inbound relay call.
type CredentialAnswerKind string

const (
	AnswerReady        CredentialAnswerKind = "ready"
	AnswerSignInNeeded CredentialAnswerKind = "sign-in-needed"
	AnswerUnavailable  CredentialAnswerKind = "unavailable"
	AnswerUnreadable   CredentialAnswerKind = "unreadable"
	AnswerLost         CredentialAnswerKind = "lost"
	AnswerMissing      CredentialAnswerKind = "missing"
)

type CredentialLookupRequest struct {
	Folder       string
	CredentialID string
	Rejected     string
	RefusedFresh string
}

// CredentialAnswer describes the resolved upstream URL, headers, and session identity.
type CredentialAnswer struct {
	Kind            CredentialAnswerKind
	URL             string
	Headers         map[string]string
	SessionIdentity string
	Bearer          string
}

// CredentialResolver resolves one relayed credential (static headers or OAuth 2.1).
type CredentialResolver func(ctx context.Context, req CredentialLookupRequest) CredentialAnswer

// ProcessHandler handles /mcp-processes/<id>/mcp loopback calls when configured.
type ProcessHandler func(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	folder, processID string,
	body []byte,
	normalizeForAgy bool,
) error

// ToolURLResolver returns the configured tool URL for (botDir, credentialID)
// so sealed credentials can be cross-checked against tools.json.
type ToolURLResolver func(botDir, credentialID string) (string, error)

type RelayConfig struct {
	Store           *CredentialStore
	OAuth           *OAuthManager
	ToolURLResolver ToolURLResolver
	Resolver        CredentialResolver
	UpstreamClient  *http.Client
	Admission       *RelayAdmission
	NormalizeBudget *HostNormalizeBudget
	ProcessHandler  ProcessHandler
	BodyDeadline    time.Duration
	PreferredPort   int
	BotToolsProxy   http.Handler
	GrantStorePath  string
}

// GrantOptions guards asynchronous Grant calls against concurrent revocations.
type GrantOptions struct {
	ExpectedBotRevocationGen  *uint64
	ExpectedHostRevocationGen *uint64
}

type GrantResult struct {
	Origin string
	Token  string
}

type tokenGrant struct {
	owner   string
	folders RelayFolders
}

type revocationState struct {
	gen    uint64
	active bool
}

// BotToolRelay is NeoWarp's lazy loopback HTTP/SSE MCP tool credential relay.
type BotToolRelay struct {
	cfg       RelayConfig
	resolver  CredentialResolver
	client    *http.Client
	admission *RelayAdmission
	budget    *HostNormalizeBudget
	sessions  *boundedLRU
	problems  *boundedLRU

	mu             sync.Mutex
	persistMu      sync.Mutex
	server         *http.Server
	ln             net.Listener
	port           int
	preferredPort  int
	adeHandler     http.Handler
	botToolsProxy  http.Handler
	processHandler ProcessHandler
	grantStorePath string
	grants         map[string]*tokenGrant
	tokens         map[string]string
	hashesOf       map[string]map[string]struct{}
	botRev         map[string]revocationState
	hostRev        map[string]revocationState
	closed         bool
	serveDone      chan struct{}
}

type persistedGrantRecord struct {
	Owner      string `json:"owner"`
	TokenHash  string `json:"token_hash"`
	BotFolder  string `json:"bot_folder,omitempty"`
	HostFolder string `json:"host_folder,omitempty"`
}

type persistedGrantDoc struct {
	Version int                    `json:"version"`
	Grants  []persistedGrantRecord `json:"grants,omitempty"`
}

// NewBotToolRelay constructs an idle BotToolRelay; the loopback listener is not
// started until the first Grant call.
func NewBotToolRelay(cfg RelayConfig) *BotToolRelay {
	admission := cfg.Admission
	if admission == nil {
		admission = NewRelayAdmission(nil)
	}
	budget := cfg.NormalizeBudget
	if budget == nil {
		budget = NewHostNormalizeBudget(MaxHostNormalizeBytes)
	}
	client := cfg.UpstreamClient
	if client == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		client = &http.Client{Transport: tr}
	} else {
		cp := *client
		client = &cp
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if cfg.BodyDeadline <= 0 {
		cfg.BodyDeadline = RequestBodyDeadline
	}
	r := &BotToolRelay{
		cfg:            cfg,
		client:         client,
		admission:      admission,
		budget:         budget,
		sessions:       newBoundedLRU(1000),
		problems:       newBoundedLRU(1000),
		preferredPort:  cfg.PreferredPort,
		botToolsProxy:  cfg.BotToolsProxy,
		processHandler: cfg.ProcessHandler,
		grantStorePath: strings.TrimSpace(cfg.GrantStorePath),
		grants:         make(map[string]*tokenGrant),
		tokens:         make(map[string]string),
		hashesOf:       make(map[string]map[string]struct{}),
		botRev:         make(map[string]revocationState),
		hostRev:        make(map[string]revocationState),
	}
	r.loadPersistedGrants()
	if cfg.Resolver != nil {
		r.resolver = cfg.Resolver
	} else if cfg.Store != nil {
		urlLookup := cfg.ToolURLResolver
		if urlLookup == nil {
			urlLookup = ToolsFileURL
		}
		oauth := cfg.OAuth
		if oauth == nil {
			oauth = NewOAuthManager(cfg.Store, nil, nil)
		}
		r.resolver = defaultStoreResolver(cfg.Store, oauth, urlLookup)
		cfg.Store.SetOnCredentialEnded(r.NotifyCredentialEnded)
	} else {
		r.resolver = func(context.Context, CredentialLookupRequest) CredentialAnswer {
			return CredentialAnswer{Kind: AnswerMissing}
		}
	}
	return r
}

// SetADEHandler mounts an in-process HTTP handler at /ade/mcp on the existing
// lazy loopback relay listener without opening an extra port or process.
func (r *BotToolRelay) SetADEHandler(h http.Handler) {
	r.mu.Lock()
	r.adeHandler = h
	r.mu.Unlock()
}

// SetPreferredPort sets the preferred loopback port attempted before falling back to :0.
func (r *BotToolRelay) SetPreferredPort(port int) {
	r.mu.Lock()
	r.preferredPort = port
	r.mu.Unlock()
}

// SetBotToolsProxy sets an optional proxy handler for /bot-tools/... routes when fronted by neowarp-edge.
func (r *BotToolRelay) SetBotToolsProxy(h http.Handler) {
	r.mu.Lock()
	r.botToolsProxy = h
	r.mu.Unlock()
}

// SetProcessHandler configures the handler invoked for /mcp-processes/<id>/mcp calls.
func (r *BotToolRelay) SetProcessHandler(h ProcessHandler) {
	r.mu.Lock()
	r.processHandler = h
	r.mu.Unlock()
}

// HasActiveGrants reports whether at least one bearer grant hash is currently registered.
func (r *BotToolRelay) HasActiveGrants() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.grants) > 0
}

func (r *BotToolRelay) loadPersistedGrants() {
	if r.grantStorePath == "" {
		return
	}
	raw, err := os.ReadFile(r.grantStorePath)
	if err != nil {
		return
	}
	var doc persistedGrantDoc
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	for _, rec := range doc.Grants {
		owner := strings.TrimSpace(rec.Owner)
		h := strings.TrimSpace(rec.TokenHash)
		if owner == "" || h == "" {
			continue
		}
		if rec.BotFolder == "" && rec.HostFolder == "" {
			continue
		}
		r.grants[h] = &tokenGrant{
			owner: owner,
			folders: RelayFolders{
				Bot:  rec.BotFolder,
				Host: rec.HostFolder,
			},
		}
		r.addOwnerHashLocked(owner, h)
	}
}

func (r *BotToolRelay) addOwnerHashLocked(owner, hash string) {
	if r.hashesOf[owner] == nil {
		r.hashesOf[owner] = make(map[string]struct{})
	}
	r.hashesOf[owner][hash] = struct{}{}
}

func (r *BotToolRelay) pruneOwnerHashesLocked(owner, keepHash string, maxHashes int) {
	hashes := r.hashesOf[owner]
	if len(hashes) <= maxHashes {
		return
	}
	extras := make([]string, 0, len(hashes))
	for h := range hashes {
		if h != keepHash {
			extras = append(extras, h)
		}
	}
	sort.Strings(extras)
	for _, drop := range extras[:len(hashes)-maxHashes] {
		delete(hashes, drop)
		delete(r.grants, drop)
	}
}

func (r *BotToolRelay) snapshotPersistedGrantsLocked() []persistedGrantRecord {
	if r.grantStorePath == "" {
		return nil
	}
	recs := make([]persistedGrantRecord, 0, len(r.grants))
	for h, g := range r.grants {
		if g == nil || strings.TrimSpace(g.owner) == "" {
			continue
		}
		recs = append(recs, persistedGrantRecord{
			Owner:      g.owner,
			TokenHash:  h,
			BotFolder:  g.folders.Bot,
			HostFolder: g.folders.Host,
		})
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Owner != recs[j].Owner {
			return recs[i].Owner < recs[j].Owner
		}
		return recs[i].TokenHash < recs[j].TokenHash
	})
	return recs
}

func (r *BotToolRelay) savePersistedGrants(recs []persistedGrantRecord) {
	if r.grantStorePath == "" {
		return
	}
	doc := persistedGrantDoc{Version: 1, Grants: recs}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	r.persistMu.Lock()
	_ = os.MkdirAll(filepath.Dir(r.grantStorePath), 0o700)
	_ = pathguard.WriteFileAtomic(r.grantStorePath, raw, 0o600)
	r.persistMu.Unlock()
}

// Port returns the currently bound loopback TCP port, or 0 when idle.
func (r *BotToolRelay) Port() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.port
}

// EnsureListening lazily starts the loopback listener when idle and returns its
// origin ("http://127.0.0.1:<port>").
func (r *BotToolRelay) EnsureListening() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ensureListeningLocked()
}

func (r *BotToolRelay) Listening() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ln != nil
}

// Origin returns the loopback origin ("http://127.0.0.1:<port>") when listening.
func (r *BotToolRelay) Origin() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.port == 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d", r.port)
}

// BotRevocationGeneration returns the monotonic bot-scope revocation counter for owner.
func (r *BotToolRelay) BotRevocationGeneration(owner string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.botRev[owner].gen
}

// HostRevocationGeneration returns the monotonic host-scope revocation counter for owner.
func (r *BotToolRelay) HostRevocationGeneration(owner string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hostRev[owner].gen
}

// Grant lazily starts the loopback listener and issues or updates owner's 32B
// bearer token (stored internally only as SHA-256).
func (r *BotToolRelay) Grant(owner string, folders RelayFolders, opts GrantOptions) (GrantResult, error) {
	if strings.TrimSpace(owner) == "" {
		return GrantResult{}, errors.New("bots/relay: grant owner is required")
	}

	resolved := RelayFolders{}
	if strings.TrimSpace(folders.Bot) != "" {
		if abs, err := normalizeBotDir(folders.Bot); err == nil {
			resolved.Bot = abs
		}
	}
	if strings.TrimSpace(folders.Host) != "" {
		if abs, err := normalizeBotDir(folders.Host); err == nil {
			resolved.Host = abs
		}
	}

	res, snap, err := r.grantLocked(owner, resolved, opts)
	if err != nil {
		return GrantResult{}, err
	}
	r.savePersistedGrants(snap)
	return res, nil
}

func (r *BotToolRelay) grantLocked(
	owner string,
	resolved RelayFolders,
	opts GrantOptions,
) (GrantResult, []persistedGrantRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if opts.ExpectedBotRevocationGen != nil && *opts.ExpectedBotRevocationGen != r.botRev[owner].gen {
		return GrantResult{}, nil, errors.New("bots/relay: stale bot revocation generation")
	}
	origin, err := r.ensureListeningLocked()
	if err != nil {
		return GrantResult{}, nil, err
	}
	staleHost := resolved.Host != "" &&
		opts.ExpectedHostRevocationGen != nil &&
		*opts.ExpectedHostRevocationGen != r.hostRev[owner].gen
	if staleHost {
		resolved.Host = ""
	} else if resolved.Host != "" {
		st := r.hostRev[owner]
		st.active = false
		r.hostRev[owner] = st
	}
	if resolved.Bot != "" {
		st := r.botRev[owner]
		st.active = false
		r.botRev[owner] = st
	}

	tok := r.tokens[owner]
	if tok == "" {
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return GrantResult{}, nil, err
		}
		tok = base64.RawURLEncoding.EncodeToString(raw[:])
		r.tokens[owner] = tok
	}
	h := hashBearerToken(tok)
	for existingHash := range r.hashesOf[owner] {
		if g := r.grants[existingHash]; g != nil {
			g.folders = resolved
		}
	}
	r.grants[h] = &tokenGrant{owner: owner, folders: resolved}
	r.addOwnerHashLocked(owner, h)
	r.pruneOwnerHashesLocked(owner, h, 8)
	return GrantResult{Origin: origin, Token: tok}, r.snapshotPersistedGrantsLocked(), nil
}

// BotOf returns the bot owner of token, or empty string if revoked or host-shared.
func (r *BotToolRelay) BotOf(token string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.grants[hashBearerToken(token)]
	if g == nil || g.owner == MCPHostListOwner {
		return ""
	}
	return g.owner
}

// Revoke bumps both bot and host revocation generations for owner, deletes all
// active tokens for owner, and immediately cancels all in-flight calls.
func (r *BotToolRelay) Revoke(owner string) {
	r.mu.Lock()
	r.botRev[owner] = revocationState{gen: r.botRev[owner].gen + 1, active: true}
	r.hostRev[owner] = revocationState{gen: r.hostRev[owner].gen + 1, active: true}
	for h := range r.hashesOf[owner] {
		delete(r.grants, h)
	}
	delete(r.hashesOf, owner)
	delete(r.tokens, owner)
	snap := r.snapshotPersistedGrantsLocked()
	r.mu.Unlock()
	r.savePersistedGrants(snap)

	r.admission.AbortWhere(func(c *RelayCall) bool {
		return c.BotID == owner
	}, errCredEnded)
}

// RevokeHostMCP bumps owner's host revocation generation, strips host reach from
// owner's tokens (preserving bot-home reach), and cancels in-flight host calls.
func (r *BotToolRelay) RevokeHostMCP(owner string) {
	r.mu.Lock()
	r.hostRev[owner] = revocationState{gen: r.hostRev[owner].gen + 1, active: true}
	for h := range r.hashesOf[owner] {
		if g := r.grants[h]; g != nil {
			g.folders.Host = ""
		}
	}
	snap := r.snapshotPersistedGrantsLocked()
	r.mu.Unlock()
	r.savePersistedGrants(snap)

	r.admission.AbortWhere(func(c *RelayCall) bool {
		return c.BotID == owner && c.Scope == ScopeHost
	}, errCredEnded)
}

// NotifyCredentialEnded cancels in-flight calls and clears pinned mcp-session-id
// entries and recorded problems for (botDir, credentialID).
func (r *BotToolRelay) NotifyCredentialEnded(botDir, credentialID string) {
	absDir := botDir
	if norm, err := normalizeBotDir(botDir); err == nil {
		absDir = norm
	}
	key := credKey(absDir, credentialID)
	r.admission.AbortWhere(func(c *RelayCall) bool {
		return c.CredentialKey == key
	}, errCredEnded)
	r.sessions.MarkPrefix(key+"\x00", endedSessionSentinel)
	r.problems.Delete(key)
}

// LastProblem returns the most recent upstream refusal message for (botDir, credentialID).
func (r *BotToolRelay) LastProblem(botDir, credentialID string) string {
	absDir := botDir
	if norm, err := normalizeBotDir(botDir); err == nil {
		absDir = norm
	}
	val, _ := r.problems.Peek(credKey(absDir, credentialID))
	return val
}

// Close shuts down the loopback listener, cancels every active call, and clears
// all tokens, sessions, and recorded problems.
func (r *BotToolRelay) Close() error {
	r.mu.Lock()
	srv := r.server
	ln := r.ln
	done := r.serveDone
	r.server = nil
	r.ln = nil
	r.port = 0
	r.serveDone = nil
	r.closed = true
	clear(r.grants)
	clear(r.tokens)
	clear(r.hashesOf)
	clear(r.botRev)
	clear(r.hostRev)
	r.mu.Unlock()

	r.admission.AbortWhere(func(*RelayCall) bool { return true }, errCredEnded)
	r.sessions.Clear()
	r.problems.Clear()

	var err error
	if srv != nil {
		err = srv.Close()
	} else if ln != nil {
		err = ln.Close()
	}
	if done != nil {
		<-done
	}
	return err
}

func (r *BotToolRelay) ensureListeningLocked() (string, error) {
	if r.ln != nil {
		return fmt.Sprintf("http://127.0.0.1:%d", r.port), nil
	}
	r.closed = false
	ln, boundPort, err := edgeproxy.ListenLoopbackPreferred(r.preferredPort)
	if err != nil {
		return "", err
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(r.serveHTTP),
		ReadHeaderTimeout: RequestHeadersTimeout,
	}
	done := make(chan struct{})
	r.ln = ln
	r.server = srv
	r.port = boundPort
	r.serveDone = done

	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	return fmt.Sprintf("http://127.0.0.1:%d", boundPort), nil
}

func (r *BotToolRelay) expectedHost() string {
	r.mu.Lock()
	port := r.port
	r.mu.Unlock()
	return "127.0.0.1:" + strconv.Itoa(port)
}

type bearerLookup struct {
	grant       tokenGrant
	tokenHash   string
	botRevGen   uint64
	hostRevGen  uint64
	hostRevoked bool
}

func (r *BotToolRelay) lookupBearer(req *http.Request) (bearerLookup, bool) {
	auth := strings.TrimSpace(req.Header.Get("Authorization"))
	if len(auth) < 8 || !strings.EqualFold(auth[:7], "Bearer ") {
		return bearerLookup{}, false
	}
	tok := strings.TrimSpace(auth[7:])
	if tok == "" {
		return bearerLookup{}, false
	}
	h := hashBearerToken(tok)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return bearerLookup{}, false
	}
	g := r.grants[h]
	if g == nil {
		return bearerLookup{}, false
	}
	return bearerLookup{
		grant:       *g,
		tokenHash:   h,
		botRevGen:   r.botRev[g.owner].gen,
		hostRevGen:  r.hostRev[g.owner].gen,
		hostRevoked: r.hostRev[g.owner].active,
	}, true
}

func (r *BotToolRelay) verifyAdmittedGrant(lk bearerLookup, scope RelayScope, folder string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return http.StatusUnauthorized
	}
	g := r.grants[lk.tokenHash]
	if g == nil || g.owner != lk.grant.owner || r.botRev[g.owner].gen != lk.botRevGen {
		return http.StatusUnauthorized
	}
	if scope == ScopeHost {
		if r.hostRev[g.owner].active || r.hostRev[g.owner].gen != lk.hostRevGen || g.folders.Host == "" || g.folders.Host != folder {
			return http.StatusNotFound
		}
		return 0
	}
	if r.botRev[g.owner].active || g.folders.Bot == "" {
		return http.StatusNotFound
	}
	return 0
}

func (r *BotToolRelay) serveHTTP(w http.ResponseWriter, req *http.Request) {
	if !strings.EqualFold(strings.TrimSpace(req.Host), r.expectedHost()) || len(req.Header.Values("Origin")) > 0 {
		writeJSONError(w, http.StatusForbidden, "Not allowed.")
		return
	}
	if req.URL.Path == "/ade/mcp" {
		r.mu.Lock()
		h := r.adeHandler
		r.mu.Unlock()
		if h != nil {
			h.ServeHTTP(w, req)
			return
		}
	}
	route, ok := ParseRelayPath(req.URL.RequestURI())
	if !ok {
		writeJSONError(w, http.StatusNotFound, "Not found.")
		return
	}
	r.mu.Lock()
	proxy := r.botToolsProxy
	r.mu.Unlock()
	if proxy != nil {
		proxy.ServeHTTP(w, req)
		return
	}
	switch req.Method {
	case http.MethodPost, http.MethodGet, http.MethodDelete:
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed.")
		return
	}
	lk, ok := r.lookupBearer(req)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "This tool needs the bot's NeoWarp token.")
		return
	}
	grant := lk.grant

	var folder string
	if route.Scope == ScopeHost {
		if !lk.hostRevoked {
			folder = grant.folders.Host
		}
	} else {
		folder = grant.folders.Bot
	}
	if folder == "" {
		writeJSONError(w, http.StatusNotFound, "This token has no such tool.")
		return
	}

	entryName := route.CredentialID
	isProcess := route.ProcessID != ""
	if isProcess {
		entryName = "process:" + route.ProcessID
	}
	shared := grant.owner == MCPHostListOwner
	key := credKey(folder, entryName)
	call := r.admission.Admit(req.Context(), grant.owner, route.Scope, req.Method, key, !shared, isProcess)
	if call == nil {
		writeJSONError(w, http.StatusTooManyRequests, "Too many tool calls at once.")
		return
	}
	defer r.admission.Release(call)

	if denyStatus := r.verifyAdmittedGrant(lk, route.Scope, folder); denyStatus != 0 {
		if denyStatus == http.StatusUnauthorized {
			writeJSONError(w, http.StatusUnauthorized, "This tool needs the bot's NeoWarp token.")
			return
		}
		writeJSONError(w, http.StatusNotFound, "This token has no such tool.")
		return
	}

	var body []byte
	if req.Method == http.MethodPost {
		var status int
		var msg string
		body, status, msg = readBoundedBody(w, req, MaxRequestBodyBytes, r.cfg.BodyDeadline)
		if status != 0 {
			writeJSONError(w, status, msg)
			return
		}
	}

	if isProcess {
		r.mu.Lock()
		procHandler := r.processHandler
		r.mu.Unlock()
		if procHandler == nil {
			writeJSONError(w, http.StatusNotFound, "This token has no such tool.")
			return
		}
		if err := procHandler(call.Ctx, w, req, folder, route.ProcessID, body, route.NormalizeForAntigravity); err != nil {
			r.writeCallFailure(w, call.Ctx, err)
		}
		return
	}

	r.forward(call.Ctx, w, req, folder, route, key, body)
}

func (r *BotToolRelay) forward(
	ctx context.Context,
	w http.ResponseWriter,
	req *http.Request,
	folder string,
	route RelayPath,
	key string,
	body []byte,
) {
	sessionID := strings.TrimSpace(req.Header.Get("Mcp-Session-Id"))
	ask := func(rejected, refusedFresh string) CredentialAnswer {
		return r.resolver(ctx, CredentialLookupRequest{
			Folder:       folder,
			CredentialID: route.CredentialID,
			Rejected:     rejected,
			RefusedFresh: refusedFresh,
		})
	}

	answer := ask("", "")
	var upstream *http.Response
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			r.writeCallFailure(w, ctx, ctx.Err())
			return
		}
		if answer.Kind != AnswerReady {
			r.writeNonReadyAnswer(w, req, body, route.Scope, answer.Kind)
			return
		}
		if sessionID != "" {
			known, found := r.sessions.Get(key + "\x00" + sessionID)
			if (!found && answer.Bearer != "") || (found && (known == endedSessionSentinel || known != answer.SessionIdentity)) {
				writeJSONError(w, http.StatusNotFound, "This tool's session ended. Start a new one.")
				return
			}
		}

		var err error
		upstream, err = r.sendUpstream(ctx, req, answer, body)
		if err != nil {
			r.writeCallFailure(w, ctx, err)
			return
		}
		if upstream.StatusCode != http.StatusUnauthorized || answer.Bearer == "" {
			break
		}
		_ = upstream.Body.Close()
		if attempt == 2 {
			_ = ask("", answer.Bearer)
			writeSignInNeeded(w, req, body)
			return
		}
		answer = ask(answer.Bearer, "")
	}
	defer func() {
		if upstream != nil && upstream.Body != nil {
			_ = upstream.Body.Close()
		}
	}()

	if upstream.StatusCode >= 300 && upstream.StatusCode < 400 {
		writeJSONError(w, http.StatusBadGateway, "The tool's server redirected; NeoWarp will not send saved credentials elsewhere.")
		return
	}
	if ctx.Err() != nil {
		r.writeCallFailure(w, ctx, ctx.Err())
		return
	}
	ctxAlive := func() bool { return ctx.Err() == nil }
	if upstream.StatusCode == http.StatusUnauthorized || upstream.StatusCode == http.StatusForbidden {
		r.problems.SetIf(key, classifyUpstreamRefusal(upstream, answer), ctxAlive)
	} else if upstream.StatusCode >= 200 && upstream.StatusCode < 300 {
		r.problems.Delete(key)
	}

	if returned := strings.TrimSpace(upstream.Header.Get("Mcp-Session-Id")); returned != "" {
		r.sessions.SetIf(key+"\x00"+returned, answer.SessionIdentity, ctxAlive)
	}
	if req.Method == http.MethodDelete && sessionID != "" && upstream.StatusCode >= 200 && upstream.StatusCode < 300 {
		r.sessions.Delete(key + "\x00" + sessionID)
	}
	if ctx.Err() != nil {
		r.writeCallFailure(w, ctx, ctx.Err())
		return
	}

	headersSent, err := StreamNormalizedResponse(ctx, r.budget, w, req.Method, body, upstream, route.NormalizeForAntigravity)
	if err != nil {
		if headersSent {
			panic(http.ErrAbortHandler)
		}
		r.writeCallFailure(w, ctx, err)
	}
}

func (r *BotToolRelay) sendUpstream(
	ctx context.Context,
	req *http.Request,
	answer CredentialAnswer,
	body []byte,
) (*http.Response, error) {
	deadline := UpstreamOtherHeadersDeadline
	if req.Method == http.MethodPost {
		deadline = UpstreamPostHeadersDeadline
	}
	reqCtx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(deadline, func() {
		cancel(errHeadersLate)
	})

	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}
	outReq, err := http.NewRequestWithContext(reqCtx, req.Method, answer.URL, bodyReader)
	if err != nil {
		timer.Stop()
		cancel(nil)
		return nil, err
	}
	if len(body) > 0 {
		outReq.ContentLength = int64(len(body))
	}

	connNamed := parseConnectionHeaders(req.Header.Values("Connection"))
	savedLower := make(map[string]bool, len(answer.Headers))
	for k := range answer.Headers {
		savedLower[strings.ToLower(k)] = true
	}
	for name, vals := range req.Header {
		low := strings.ToLower(name)
		if hopByHopHeaders[low] ||
			droppedRequestHeaders[low] ||
			strings.HasPrefix(low, "proxy-") ||
			strings.HasPrefix(low, "sec-fetch-") ||
			connNamed[low] ||
			savedLower[low] {
			continue
		}
		for _, v := range vals {
			outReq.Header.Add(name, v)
		}
	}
	for k, v := range answer.Headers {
		outReq.Header.Set(k, v)
	}

	resp, err := r.client.Do(outReq)
	timer.Stop()
	if err != nil {
		cause := context.Cause(reqCtx)
		cancel(nil)
		if errors.Is(cause, errHeadersLate) && ctx.Err() == nil {
			return nil, errHeadersLate
		}
		return nil, err
	}
	resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
	once   sync.Once
}

func (c *cancelOnCloseBody) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(func() { c.cancel(nil) })
	return err
}

func (r *BotToolRelay) writeCallFailure(w http.ResponseWriter, ctx context.Context, err error) {
	cause := context.Cause(ctx)
	if errors.Is(cause, errCredEnded) {
		writeJSONError(w, http.StatusNotFound, "This tool's session ended. Start a new one.")
		return
	}
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, errHeadersLate) || errors.Is(err, context.DeadlineExceeded) {
		writeJSONError(w, http.StatusGatewayTimeout, "The tool's server did not answer in time.")
		return
	}
	writeJSONError(w, http.StatusBadGateway, "NeoWarp could not reach this tool's server.")
}

func (r *BotToolRelay) writeNonReadyAnswer(
	w http.ResponseWriter,
	req *http.Request,
	body []byte,
	scope RelayScope,
	kind CredentialAnswerKind,
) {
	switch kind {
	case AnswerSignInNeeded:
		writeSignInNeeded(w, req, body)
	case AnswerUnavailable:
		msg := "This tool cannot be used from this computer right now. Try again later."
		if req.Method == http.MethodPost {
			if errs := jsonRPCErrorsForBody(body, JSONRPCUnavailableCode, msg); errs != nil {
				writeJSONPayload(w, http.StatusBadGateway, errs)
				return
			}
		}
		writeJSONError(w, http.StatusBadGateway, msg)
	case AnswerUnreadable, AnswerLost:
		msg := "NeoWarp cannot open this server's saved sign-in or key on this computer. Sign in or enter its key again."
		writeJSONRPCErrorOrStatus(w, req, body, JSONRPCUnavailableCode, msg)
	default:
		if scope == ScopeHost {
			writeJSONError(w, http.StatusNotFound, "NeoWarp MCP servers no longer include this server.")
			return
		}
		writeJSONError(w, http.StatusNotFound, "This bot has no such tool.")
	}
}

func writeSignInNeeded(w http.ResponseWriter, req *http.Request, body []byte) {
	writeJSONRPCErrorOrStatus(w, req, body, JSONRPCSignInNeededCode, SignInNeededMessage)
}

func writeJSONRPCErrorOrStatus(w http.ResponseWriter, req *http.Request, body []byte, code int, msg string) {
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, http.StatusMethodNotAllowed, msg)
		return
	}
	parsed, err := decodeJSONUseNumber(body)
	if err != nil {
		writeJSONPayload(w, http.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   map[string]any{"code": -32700, "message": "Parse error"},
		})
		return
	}
	errs := jsonRPCErrorsForMessage(parsed, code, msg)
	if errs == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSONPayload(w, http.StatusOK, errs)
}

func decodeJSONUseNumber(raw []byte) (any, error) {
	var parsed any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}

func jsonRPCErrorsForBody(body []byte, code int, msg string) any {
	parsed, err := decodeJSONUseNumber(body)
	if err != nil {
		return nil
	}
	return jsonRPCErrorsForMessage(parsed, code, msg)
}

func jsonRPCErrorsForMessage(msg any, code int, text string) any {
	makeErr := func(id any) map[string]any {
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"error":   map[string]any{"code": code, "message": text},
		}
	}
	extractID := func(entry any) (any, bool) {
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, false
		}
		if _, hasMethod := m["method"]; !hasMethod {
			return nil, false
		}
		id, hasID := m["id"]
		if !hasID {
			return nil, false
		}
		switch id.(type) {
		case string, json.Number, float64, int, int64:
			return id, true
		default:
			return nil, false
		}
	}
	if arr, ok := msg.([]any); ok {
		var out []any
		for _, item := range arr {
			if id, ok := extractID(item); ok {
				out = append(out, makeErr(id))
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if id, ok := extractID(msg); ok {
		return makeErr(id)
	}
	return nil
}

func writeUpstreamHeaders(w http.ResponseWriter, upstream *http.Response) {
	connNamed := parseConnectionHeaders(upstream.Header.Values("Connection"))
	for name, vals := range upstream.Header {
		low := strings.ToLower(name)
		if hopByHopHeaders[low] || droppedResponseHeaders[low] || strings.HasPrefix(low, "proxy-") || connNamed[low] {
			continue
		}
		for _, v := range vals {
			w.Header().Add(name, v)
		}
	}
	status := upstream.StatusCode
	if status == http.StatusUnauthorized {
		status = http.StatusForbidden
	}
	w.WriteHeader(status)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

var relayStreamBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32*1024)
		return &b
	},
}

func streamUpstreamDirect(w http.ResponseWriter, upstream *http.Response) error {
	writeUpstreamHeaders(w, upstream)
	if upstream.Body == nil {
		return nil
	}
	flusher, _ := w.(http.Flusher)
	bp := relayStreamBufPool.Get().(*[]byte)
	buf := *bp
	defer relayStreamBufPool.Put(bp)
	for {
		n, err := upstream.Body.Read(buf)
		if n > 0 {
			if _, wErr := w.Write(buf[:n]); wErr != nil {
				return wErr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func readBoundedBody(w http.ResponseWriter, req *http.Request, maxBytes int64, deadline time.Duration) ([]byte, int, string) {
	if req.ContentLength > maxBytes {
		return nil, http.StatusRequestEntityTooLarge, "The request is too large."
	}
	rc := http.NewResponseController(w)
	deadlineSet := rc.SetReadDeadline(time.Now().Add(deadline)) == nil
	if deadlineSet {
		defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	}

	limited := io.LimitReader(req.Body, maxBytes+1)
	raw, err := io.ReadAll(limited)
	if int64(len(raw)) > maxBytes {
		return nil, http.StatusRequestEntityTooLarge, "The request is too large."
	}
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, http.StatusRequestTimeout, "The request took too long to arrive."
		}
		return nil, http.StatusBadRequest, "Failed to read request body."
	}
	return raw, 0, ""
}

func parseConnectionHeaders(vals []string) map[string]bool {
	out := make(map[string]bool)
	for _, v := range vals {
		for _, tok := range strings.Split(v, ",") {
			if name := strings.ToLower(strings.TrimSpace(tok)); name != "" {
				out[name] = true
			}
		}
	}
	return out
}

func classifyUpstreamRefusal(upstream *http.Response, answer CredentialAnswer) string {
	if answer.Bearer == "" {
		return "The tool's server refused its saved values."
	}
	wwwAuth := strings.ToLower(upstream.Header.Get("WWW-Authenticate"))
	if strings.Contains(wwwAuth, "insufficient_scope") {
		return "The app needs more access than this sign-in allows."
	}
	return "The app refused this with the current sign-in."
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSONPayload(w, status, map[string]string{"error": msg})
}

func writeJSONPayload(w http.ResponseWriter, status int, v any) {
	raw, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func defaultStoreResolver(store *CredentialStore, oauth *OAuthManager, urlLookup ToolURLResolver) CredentialResolver {
	return func(ctx context.Context, req CredentialLookupRequest) CredentialAnswer {
		toolURL, urlErr := urlLookup(req.Folder, req.CredentialID)
		if urlErr != nil {
			return CredentialAnswer{Kind: AnswerUnavailable}
		}
		if strings.TrimSpace(toolURL) == "" {
			return CredentialAnswer{Kind: AnswerMissing}
		}
		entry, err := store.GetAny(req.Folder, req.CredentialID, toolURL)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return CredentialAnswer{Kind: AnswerLost}
			}
			if errors.Is(err, ErrCredentialTampered) {
				return CredentialAnswer{Kind: AnswerMissing}
			}
			if errors.Is(err, ErrCredentialUnreadable) || errors.Is(err, ErrUnsealedNotAllowed) {
				return CredentialAnswer{Kind: AnswerUnreadable}
			}
			return CredentialAnswer{Kind: AnswerUnavailable}
		}

		if entry.Kind == CredentialKindOAuth {
			if req.RefusedFresh != "" {
				_ = oauth.EndRefusedSignIn(req.Folder, req.CredentialID, req.RefusedFresh)
				return CredentialAnswer{Kind: AnswerSignInNeeded}
			}
			var grant *OAuthGrantResult
			var gErr error
			if req.Rejected != "" {
				grant, gErr = oauth.RefreshAfter401(ctx, req.Folder, req.CredentialID, toolURL, req.Rejected)
			} else {
				grant, gErr = oauth.AccessToken(ctx, req.Folder, req.CredentialID, toolURL)
			}
			if gErr != nil {
				return CredentialAnswer{Kind: AnswerUnavailable}
			}
			if grant == nil {
				if oauth.IsSignedIn(req.Folder, req.CredentialID, toolURL) {
					return CredentialAnswer{Kind: AnswerUnavailable}
				}
				return CredentialAnswer{Kind: AnswerSignInNeeded}
			}
			return CredentialAnswer{
				Kind:            AnswerReady,
				URL:             entry.URL,
				Headers:         map[string]string{"Authorization": "Bearer " + grant.Token},
				SessionIdentity: digestStrings("oauth", entry.URL, strconv.Itoa(grant.Grant)),
				Bearer:          grant.Token,
			}
		}

		headers := cloneStringMap(entry.Headers)
		return CredentialAnswer{
			Kind:            AnswerReady,
			URL:             entry.URL,
			Headers:         headers,
			SessionIdentity: digestHeadersSession(entry.URL, headers),
		}
	}
}

func digestStrings(parts ...string) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func digestHeadersSession(toolURL string, headers map[string]string) string {
	raw, _ := json.Marshal([]any{toolURL, sortedPairs(headers, false)})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func hashBearerToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func credKey(folder, id string) string {
	return canonicalBotDirKey(folder) + "\x00" + id
}

// MergeNoProxy ensures 127.0.0.1 and localhost appear in both NO_PROXY and
// no_proxy so CLI subprocesses bypass HTTP(S) proxies for loopback relay calls.
func MergeNoProxy(env map[string]string) map[string]string {
	out := make(map[string]string, len(env)+2)
	var existing []string
	for k, v := range env {
		if strings.EqualFold(k, "NO_PROXY") {
			existing = append(existing, splitCommaTrim(v)...)
			continue
		}
		out[k] = v
	}
	merged := mergeUniqueStrings(existing, []string{"127.0.0.1", "localhost"})
	val := strings.Join(merged, ",")
	out["NO_PROXY"] = val
	out["no_proxy"] = val
	return out
}

// MergeNoProxySlice ensures 127.0.0.1 and localhost are included in NO_PROXY
// (and no_proxy on POSIX) within a KEY=VALUE environment slice.
func MergeNoProxySlice(env []string, windowsCI bool) []string {
	var existing []string
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			out = append(out, kv)
			continue
		}
		if strings.EqualFold(k, "NO_PROXY") {
			existing = append(existing, splitCommaTrim(v)...)
			continue
		}
		out = append(out, kv)
	}
	val := strings.Join(mergeUniqueStrings(existing, []string{"127.0.0.1", "localhost"}), ",")
	out = append(out, "NO_PROXY="+val)
	if !windowsCI {
		out = append(out, "no_proxy="+val)
	}
	return out
}

// RedactSecrets replaces every non-empty secret in text with "[redacted]",
// applying secrets longest-first so shorter substrings cannot leave fragments.
func RedactSecrets(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	seen := make(map[string]struct{}, len(secrets))
	unique := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		unique = append(unique, s)
	}
	sort.Slice(unique, func(i, j int) bool {
		if len(unique[i]) != len(unique[j]) {
			return len(unique[i]) > len(unique[j])
		}
		return unique[i] < unique[j]
	})
	out := text
	for _, s := range unique {
		out = strings.ReplaceAll(out, s, "[redacted]")
	}
	return out
}

func splitCommaTrim(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func mergeUniqueStrings(lists ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, list := range lists {
		for _, item := range list {
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}
