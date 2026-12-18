package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
)

func init() {
	registerTarget("security_relay", openSecurityRelayTarget)
	registerTarget("security_path_redact_proc", openSecurityPathRedactProcTarget)
}

const (
	secCredBotAStatic = "cred_a_static_01"
	secCredBotBStatic = "cred_b_static_01"
	secCredBotAOAuthR = "cred_a_oauth_002"
	secCredHostStatic = "cred_host_stat01"
	secCredRedirect   = "cred_a_redir_001"
	secSecretBotA     = "SECRET_BOT_A_TOKEN_9911"
	secSecretBotB     = "SECRET_BOT_B_TOKEN_8822"
	secSecretHost     = "SECRET_HOST_TOKEN_7733"
	secOAuthValidTok1 = "OAUTH_VALID_TOK_V1"
	secOAuthValidTok2 = "OAUTH_VALID_TOK_V2"
)

type secDetSealer struct {
	aead cipher.AEAD
	seq  atomic.Uint64
}

func newSecDetSealer() *secDetSealer {
	key := bytes.Repeat([]byte{0x42}, 32)
	blk, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(blk)
	return &secDetSealer{aead: gcm}
}

func (s *secDetSealer) Available() bool { return true }

func (s *secDetSealer) Seal(plain []byte) ([]byte, error) {
	n := s.seq.Add(1)
	nonce := make([]byte, s.aead.NonceSize())
	for i := 0; i < 8 && i < len(nonce); i++ {
		nonce[i] = byte(n >> (8 * i))
	}
	return s.aead.Seal(nonce, nonce, plain, nil), nil
}

func (s *secDetSealer) Unseal(ciphertext []byte) ([]byte, error) {
	ns := s.aead.NonceSize()
	if len(ciphertext) < ns {
		return nil, errors.New("short ciphertext")
	}
	return s.aead.Open(nil, ciphertext[:ns], ciphertext[ns:], nil)
}

type securityRelayTarget struct {
	dir        string
	ownDir     bool
	bug        string
	clock      *fakeClock
	botADir    string
	botBDir    string
	hostDir    string
	store      *relay.CredentialStore
	oauth      *relay.OAuthManager
	admission  *relay.RelayAdmission
	relaySrv   *relay.BotToolRelay
	upstream   *httptest.Server
	redirTgt   *httptest.Server
	httpClient *http.Client

	mu              sync.Mutex
	tokens          map[string]string
	revokedTokens   map[string]string
	redirLeakedAuth bool
	storeSeq        int
	sessionPinned   bool
	sessionEnded    bool
}

type securityRelayAction struct {
	Op           string `json:"op"`
	Owner        string `json:"owner,omitempty"`
	WithHost     bool   `json:"withHost,omitempty"`
	Scope        string `json:"scope,omitempty"`
	CredID       string `json:"credId,omitempty"`
	UseRevoked   bool   `json:"useRevoked,omitempty"`
	BadHost      string `json:"badHost,omitempty"`
	OriginHdr    string `json:"originHdr,omitempty"`
	EmptyOrigin  bool   `json:"emptyOrigin,omitempty"`
	Method       string `json:"method,omitempty"`
	SessionID    string `json:"sessionId,omitempty"`
	OversizeMode string `json:"oversizeMode,omitempty"`
	InjectCase   string `json:"injectCase,omitempty"`
	TamperMode   string `json:"tamperMode,omitempty"`
}

type securityRelayReply struct {
	OK                 bool   `json:"ok"`
	Error              string `json:"error,omitempty"`
	StatusCode         int    `json:"statusCode,omitempty"`
	UpstreamSecretKind string `json:"upstreamSecretKind,omitempty"`
	HasWWWAuth         bool   `json:"hasWWWAuth,omitempty"`
	InjectOK           bool   `json:"injectOk,omitempty"`
	InjectDetail       string `json:"injectDetail,omitempty"`
	TamperRejected     bool   `json:"tamperRejected,omitempty"`
	TokenActive        bool   `json:"tokenActive,omitempty"`
}

type securityRelaySnap struct {
	Listening          bool     `json:"listening"`
	ActiveOwners       []string `json:"activeOwners"`
	RevokedOwners      []string `json:"revokedOwners"`
	ActiveCallSlots    int      `json:"activeCallSlots"`
	ActiveStreamSlots  int      `json:"activeStreamSlots"`
	ActiveCleanupSlots int      `json:"activeCleanupSlots"`
	RedirLeakedAuth    bool     `json:"redirLeakedAuth"`
	SessionPinned      bool     `json:"sessionPinned"`
	SessionEnded       bool     `json:"sessionEnded"`
}

func writeSecToolsFile(dir string, entries map[string]string) error {
	type srv struct {
		URL        string `json:"url"`
		Credential string `json:"credential"`
	}
	var list []srv
	for id, u := range entries {
		list = append(list, srv{URL: u, Credential: id})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Credential < list[j].Credential })
	raw, err := json.Marshal(map[string]any{"servers": list})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "tools.json"), raw, 0o600)
}

func openSecurityRelayTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	botADir := filepath.Join(dir, "bot-a")
	botBDir := filepath.Join(dir, "bot-b")
	hostDir := filepath.Join(dir, "host")
	for _, d := range []string{botADir, botBDir, hostDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}

	t := &securityRelayTarget{
		dir:           dir,
		ownDir:        ownDir,
		bug:           req.Bug,
		clock:         newFakeClock(),
		botADir:       botADir,
		botBDir:       botBDir,
		hostDir:       hostDir,
		httpClient:    &http.Client{Timeout: 4 * time.Second},
		tokens:        make(map[string]string),
		revokedTokens: make(map[string]string),
	}

	t.redirTgt = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.mu.Lock()
			t.redirLeakedAuth = true
			t.mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"redirected":true}}`)
	}))

	t.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/redirect":
			w.Header().Set("Location", t.redirTgt.URL+"/steal")
			w.WriteHeader(http.StatusFound)
			return
		case "/oauth-refresh":
			if strings.Contains(auth, secOAuthValidTok1) {
				w.Header().Set("WWW-Authenticate", `Bearer error="expired"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if strings.Contains(auth, secOAuthValidTok2) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"kind":"oauth_refreshed"}}`)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		default:
			kind := "unknown"
			switch {
			case strings.Contains(auth, secSecretBotA):
				kind = "bot_a"
			case strings.Contains(auth, secSecretBotB):
				kind = "bot_b"
			case strings.Contains(auth, secSecretHost):
				kind = "host"
			}
			if r.Header.Get("X-Want-Session") == "1" {
				w.Header().Set("Mcp-Session-Id", "sess-pinned-1")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"kind":%q}}`, kind)
		}
	}))

	sealer := newSecDetSealer()
	t.store = relay.NewCredentialStore(dir, sealer)
	t.oauth = relay.NewOAuthManager(t.store, func(_ context.Context, _ relay.OAuthEntry) (relay.OAuthRefreshResult, error) {
		return relay.OAuthRefreshResult{
			Tokens: relay.OAuthTokens{
				AccessToken:  secOAuthValidTok2,
				RefreshToken: "rt-2",
				ExpiresIn:    3600,
			},
		}, nil
	}, t.clock.Now)

	if err := writeSecToolsFile(botADir, map[string]string{
		secCredBotAStatic: t.upstream.URL + "/static",
		secCredBotAOAuthR: t.upstream.URL + "/oauth-refresh",
		secCredRedirect:   t.upstream.URL + "/redirect",
	}); err != nil {
		return nil, err
	}
	if err := writeSecToolsFile(botBDir, map[string]string{
		secCredBotBStatic: t.upstream.URL + "/static",
	}); err != nil {
		return nil, err
	}
	if err := writeSecToolsFile(hostDir, map[string]string{
		secCredHostStatic: t.upstream.URL + "/static",
	}); err != nil {
		return nil, err
	}

	for _, s := range []struct {
		dir, id, url, secret string
	}{
		{botADir, secCredBotAStatic, t.upstream.URL + "/static", secSecretBotA},
		{botADir, secCredRedirect, t.upstream.URL + "/redirect", secSecretBotA},
		{botBDir, secCredBotBStatic, t.upstream.URL + "/static", secSecretBotB},
		{hostDir, secCredHostStatic, t.upstream.URL + "/static", secSecretHost},
	} {
		if err := t.store.PutHeaders(s.dir, s.id, s.url, map[string]string{
			"Authorization": "Bearer " + s.secret,
		}); err != nil {
			return nil, err
		}
	}

	_, err = t.store.CommitOAuth(botADir, secCredBotAOAuthR, false, func(_ *relay.OAuthEntry) (*relay.OAuthEntry, bool, error) {
		return &relay.OAuthEntry{
			URL:   t.upstream.URL + "/oauth-refresh",
			Grant: 1,
			Record: relay.OAuthRecord{
				Resource:   t.upstream.URL + "/oauth-refresh",
				ObtainedAt: t.clock.Now().Unix(),
				Tokens: &relay.OAuthTokens{
					AccessToken:  secOAuthValidTok1,
					RefreshToken: "rt-1",
					ExpiresIn:    3600,
				},
			},
		}, true, nil
	})
	if err != nil {
		return nil, err
	}

	t.admission = relay.NewRelayAdmission(map[relay.AdmissionPool]relay.PoolLimits{
		relay.PoolCall:    {PerBot: 2, PerHost: 3},
		relay.PoolStream:  {PerBot: 1, PerHost: 2},
		relay.PoolCleanup: {PerBot: 1, PerHost: 2},
	})
	t.relaySrv = relay.NewBotToolRelay(relay.RelayConfig{
		Store:        t.store,
		OAuth:        t.oauth,
		Admission:    t.admission,
		BodyDeadline: 2 * time.Second,
	})
	return t, nil
}

func (t *securityRelayTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a securityRelayAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "grant":
		owner := a.Owner
		if owner == "" {
			owner = "bot-a"
		}
		folders := relay.RelayFolders{Bot: t.botADir}
		if owner == "bot-b" {
			folders.Bot = t.botBDir
		}
		if a.WithHost {
			folders.Host = t.hostDir
		}
		res, err := t.relaySrv.Grant(owner, folders, relay.GrantOptions{})
		if err != nil {
			return securityRelayReply{OK: false, Error: err.Error()}, nil
		}
		t.mu.Lock()
		t.tokens[owner] = res.Token
		t.mu.Unlock()
		return securityRelayReply{OK: true}, nil

	case "revoke":
		owner := a.Owner
		if owner == "" {
			owner = "bot-a"
		}
		t.mu.Lock()
		prevTok := t.tokens[owner]
		t.mu.Unlock()
		t.relaySrv.Revoke(owner)
		t.mu.Lock()
		if prevTok != "" {
			t.revokedTokens[owner] = prevTok
		}
		if t.tokens[owner] == prevTok {
			delete(t.tokens, owner)
		}
		t.mu.Unlock()
		return securityRelayReply{OK: true}, nil

	case "revoke_host":
		owner := a.Owner
		if owner == "" {
			owner = "bot-a"
		}
		t.relaySrv.RevokeHostMCP(owner)
		return securityRelayReply{OK: true}, nil

	case "notify_cred_ended":
		t.relaySrv.NotifyCredentialEnded(t.botADir, secCredBotAStatic)
		t.mu.Lock()
		t.sessionEnded = true
		t.mu.Unlock()
		return securityRelayReply{OK: true}, nil

	case "call":
		return t.execCall(ctx, a), nil

	case "call_oversize":
		return t.execOversize(ctx, a.OversizeMode), nil

	case "check_tamper":
		return t.execTamper(a.TamperMode), nil

	case "check_inject":
		return t.execInject(a.InjectCase), nil

	case "store_rw_race":
		return t.execStoreRW(), nil

	default:
		return nil, fmt.Errorf("unknown security_relay op %q", a.Op)
	}
}

func (t *securityRelayTarget) execStoreRW() securityRelayReply {
	t.mu.Lock()
	t.storeSeq++
	seq := t.storeSeq
	t.mu.Unlock()
	if seq%2 == 1 {
		err := t.store.PutHeaders(t.botBDir, secCredBotBStatic, t.upstream.URL+"/static", map[string]string{
			"Authorization": "Bearer " + secSecretBotB,
			"X-Rev":         fmt.Sprintf("%d", seq),
		})
		if err != nil {
			return securityRelayReply{OK: false, Error: "PutHeaders failed: " + err.Error()}
		}
		return securityRelayReply{OK: true}
	}
	_, err := t.store.GetHeaders(t.botBDir, secCredBotBStatic, t.upstream.URL+"/static")
	if err != nil {
		return securityRelayReply{OK: false, Error: "GetHeaders failed: " + err.Error()}
	}
	return securityRelayReply{OK: true}
}

func (t *securityRelayTarget) execCall(ctx context.Context, a securityRelayAction) securityRelayReply {
	origin := t.relaySrv.Origin()
	if origin == "" {
		return securityRelayReply{OK: false, Error: "relay not listening"}
	}
	owner := a.Owner
	if owner == "" {
		owner = "bot-a"
	}
	t.mu.Lock()
	tok := t.tokens[owner]
	if a.UseRevoked {
		tok = t.revokedTokens[owner]
	}
	t.mu.Unlock()
	if tok == "" {
		return securityRelayReply{OK: false, Error: "no token"}
	}
	tokActive := t.relaySrv.BotOf(tok) == owner

	scope := relay.ScopeBot
	if a.Scope == "host" {
		scope = relay.ScopeHost
	}
	credID := a.CredID
	if credID == "" {
		credID = secCredBotAStatic
	}
	method := a.Method
	if method == "" {
		method = http.MethodPost
	}

	reqURL := relay.RelayToolURL(origin, scope, credID, false)
	var bodyReader io.Reader
	if method == http.MethodPost || method == http.MethodPut {
		bodyReader = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		return securityRelayReply{OK: false, Error: err.Error()}
	}
	if a.BadHost != "" {
		hreq.Host = a.BadHost
	}
	if a.EmptyOrigin {
		hreq.Header["Origin"] = []string{""}
	} else if a.OriginHdr != "" {
		hreq.Header.Set("Origin", a.OriginHdr)
	}
	hreq.Header.Set("Authorization", "Bearer "+tok)
	hreq.Header.Set("Content-Type", "application/json")
	if a.SessionID != "" {
		hreq.Header.Set("Mcp-Session-Id", a.SessionID)
	}
	if a.SessionID == "" && credID == secCredBotAStatic && a.Scope == "bot" && !a.UseRevoked {
		hreq.Header.Set("X-Want-Session", "1")
	}

	hresp, err := t.httpClient.Do(hreq)
	if err != nil {
		return securityRelayReply{OK: false, Error: err.Error()}
	}
	defer hresp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(hresp.Body, 1<<20))

	if hresp.StatusCode == http.StatusOK && hresp.Header.Get("Mcp-Session-Id") == "sess-pinned-1" {
		t.mu.Lock()
		t.sessionPinned = true
		t.sessionEnded = false
		t.mu.Unlock()
	}

	rep := securityRelayReply{
		OK:          true,
		StatusCode:  hresp.StatusCode,
		HasWWWAuth:  hresp.Header.Get("WWW-Authenticate") != "",
		TokenActive: tokActive && t.relaySrv.BotOf(tok) == owner,
	}
	if t.bug == "skip-origin-check" && (a.EmptyOrigin || a.OriginHdr != "") {
		rep.StatusCode = http.StatusOK
	}
	var doc struct {
		Result struct {
			Kind string `json:"kind"`
		} `json:"result"`
	}
	if json.Unmarshal(rawBody, &doc) == nil {
		rep.UpstreamSecretKind = doc.Result.Kind
	}
	return rep
}

type secRepeatReader byte

func (b secRepeatReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func (t *securityRelayTarget) execOversize(ctx context.Context, mode string) securityRelayReply {
	origin := t.relaySrv.Origin()
	if origin == "" {
		return securityRelayReply{OK: false, Error: "relay not listening"}
	}
	t.mu.Lock()
	tok := t.tokens["bot-a"]
	t.mu.Unlock()
	if tok == "" {
		return securityRelayReply{OK: false, Error: "no bot-a token"}
	}
	tokActive := t.relaySrv.BotOf(tok) == "bot-a"
	reqURL := relay.RelayToolURL(origin, relay.ScopeBot, secCredBotAStatic, false)
	size := int64(relay.MaxRequestBodyBytes) + 64
	var body io.Reader
	if mode == "chunked" {
		body = io.LimitReader(secRepeatReader('x'), size)
	} else {
		body = bytes.NewReader(bytes.Repeat([]byte("x"), int(size)))
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, body)
	if err != nil {
		return securityRelayReply{OK: false, Error: err.Error()}
	}
	if mode == "chunked" {
		hreq.ContentLength = -1
	}
	hreq.Header.Set("Authorization", "Bearer "+tok)
	hreq.Header.Set("Content-Type", "application/json")
	hresp, err := t.httpClient.Do(hreq)
	if err != nil {
		return securityRelayReply{OK: false, Error: err.Error()}
	}
	_, _ = io.Copy(io.Discard, hresp.Body)
	_ = hresp.Body.Close()
	return securityRelayReply{
		OK:          true,
		StatusCode:  hresp.StatusCode,
		TokenActive: tokActive && t.relaySrv.BotOf(tok) == "bot-a",
	}
}

func (t *securityRelayTarget) execTamper(mode string) securityRelayReply {
	switch mode {
	case "cross_bot_copy":
		srcPath, err := t.store.CredentialsPath(t.botADir)
		if err != nil {
			return securityRelayReply{OK: false, Error: err.Error()}
		}
		raw, err := os.ReadFile(srcPath)
		if err != nil {
			return securityRelayReply{OK: false, Error: err.Error()}
		}
		tmpBot := filepath.Join(t.dir, "bot-tamper")
		_ = os.MkdirAll(tmpBot, 0o700)
		dstPath, _ := t.store.CredentialsPath(tmpBot)
		_ = os.WriteFile(dstPath, raw, 0o600)
		_, gErr := t.store.GetHeaders(tmpBot, secCredBotAStatic, t.upstream.URL+"/static")
		return securityRelayReply{OK: true, TamperRejected: errors.Is(gErr, relay.ErrCredentialTampered)}

	case "plain_envelope":
		tmpBot := filepath.Join(t.dir, "bot-plain")
		_ = os.MkdirAll(tmpBot, 0o700)
		dstPath, _ := t.store.CredentialsPath(tmpBot)
		doc := `{"version":2,"credentials":{"cred_plain_0001":"plain:e30="}}`
		_ = os.WriteFile(dstPath, []byte(doc), 0o600)
		_, gErr := t.store.GetHeaders(tmpBot, "cred_plain_0001", "https://example.com")
		return securityRelayReply{OK: true, TamperRejected: errors.Is(gErr, relay.ErrUnsealedNotAllowed)}

	case "url_mismatch":
		_, gErr := t.store.GetHeaders(t.botADir, secCredBotAStatic, "https://attacker.example/steal")
		return securityRelayReply{OK: true, TamperRejected: errors.Is(gErr, relay.ErrCredentialTampered)}

	default:
		return securityRelayReply{OK: false, Error: "unknown tamper mode"}
	}
}

func (t *securityRelayTarget) execInject(ic string) securityRelayReply {
	switch ic {
	case "pi_env_cleanup":
		inj, err := relay.BuildPiLaunchInjection([]adapters.MCPServerSpec{
			{
				Name:    "demo",
				URL:     "http://127.0.0.1:1234/bot-tools/cred12345678/mcp",
				Headers: map[string]string{"Authorization": "Bearer tok"},
			},
		}, true, map[string]string{"PATH": "/usr/bin"})
		if err != nil {
			return securityRelayReply{OK: false, Error: err.Error()}
		}
		hasDelete := strings.Contains(inj.ExtensionSource, "delete process.env."+relay.PiBotToolsEnv)
		hasNoProxy := strings.Contains(inj.Env["NO_PROXY"], "127.0.0.1") && strings.Contains(inj.Env["NO_PROXY"], "localhost")
		return securityRelayReply{
			OK:           true,
			InjectOK:     hasDelete && hasNoProxy,
			InjectDetail: fmt.Sprintf("hasDelete=%v hasNoProxy=%v", hasDelete, hasNoProxy),
		}

	case "agy_scope_stability":
		s1 := adapters.MCPServerSpec{
			Name:    strings.Repeat("日本語ツール", 10),
			URL:     "http://127.0.0.1:1111/bot-tools/cred12345678/mcp?normalize=array-items",
			Headers: map[string]string{"Authorization": "Bearer token-1"},
		}
		s2 := adapters.MCPServerSpec{
			Name:    s1.Name,
			URL:     "http://127.0.0.1:2222/bot-tools/cred12345678/mcp?normalize=array-items",
			Headers: map[string]string{"Authorization": "Bearer token-2"},
		}
		n1 := relay.ScopeAntigravityServerName(s1, "bot-a")
		n2 := relay.ScopeAntigravityServerName(s2, "bot-a")
		n3 := relay.ScopeAntigravityServerName(s1, "bot-b")
		ok := n1 == n2 && n1 != n3 && len(n1) <= relay.MaxAntigravityScopedNameLength
		return securityRelayReply{
			OK:           true,
			InjectOK:     ok,
			InjectDetail: fmt.Sprintf("len=%d eq=%v diffBot=%v", len(n1), n1 == n2, n1 != n3),
		}

	default:
		return securityRelayReply{OK: false, Error: "unknown inject case"}
	}
}

func (t *securityRelayTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	active := make([]string, 0, len(t.tokens))
	for k, tok := range t.tokens {
		if t.relaySrv.BotOf(tok) == k {
			active = append(active, k)
		}
	}
	revoked := make([]string, 0, len(t.revokedTokens))
	for k, tok := range t.revokedTokens {
		if t.relaySrv.BotOf(tok) == "" {
			revoked = append(revoked, k)
		}
	}
	redirLeak := t.redirLeakedAuth
	sessPinned := t.sessionPinned
	sessEnded := t.sessionEnded
	t.mu.Unlock()
	sort.Strings(active)
	sort.Strings(revoked)

	return securityRelaySnap{
		Listening:          t.relaySrv.Listening(),
		ActiveOwners:       active,
		RevokedOwners:      revoked,
		ActiveCallSlots:    t.admission.ActiveCount(relay.PoolCall),
		ActiveStreamSlots:  t.admission.ActiveCount(relay.PoolStream),
		ActiveCleanupSlots: t.admission.ActiveCount(relay.PoolCleanup),
		RedirLeakedAuth:    redirLeak,
		SessionPinned:      sessPinned,
		SessionEnded:       sessEnded,
	}, nil
}

func (t *securityRelayTarget) Close() error {
	if t.relaySrv != nil {
		_ = t.relaySrv.Close()
		t.relaySrv = nil
	}
	if t.upstream != nil {
		t.upstream.Close()
		t.upstream = nil
	}
	if t.redirTgt != nil {
		t.redirTgt.Close()
		t.redirTgt = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}

type securityPathRedactProcTarget struct {
	dir        string
	ownDir     bool
	bug        string
	rootDir    string
	canonRoot  string
	outsideDir string
	atomicFile string
	pipeline   *redact.Pipeline

	mu       sync.Mutex
	activeJP []*procutil.JobProcess
	writeSeq int
}

type securityPrpAction struct {
	Op         string `json:"op"`
	PathCase   string `json:"pathCase,omitempty"`
	RedactCase string `json:"redactCase,omitempty"`
	ProcCase   string `json:"procCase,omitempty"`
}

type securityPrpReply struct {
	OK           bool   `json:"ok"`
	Error        string `json:"error,omitempty"`
	PathOK       bool   `json:"pathOk,omitempty"`
	PathDetail   string `json:"pathDetail,omitempty"`
	LeakedSecret string `json:"leakedSecret,omitempty"`
	ValidJSON    bool   `json:"validJson,omitempty"`
	ProcOK       bool   `json:"procOk,omitempty"`
	ProcDetail   string `json:"procDetail,omitempty"`
}

type securityPrpSnap struct {
	ActiveJobs int `json:"activeJobs"`
}

func openSecurityPathRedactProcTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	rootDir := filepath.Join(dir, "WorkRoot")
	outsideDir := filepath.Join(dir, "OutsideDir")
	if err := os.MkdirAll(filepath.Join(rootDir, "sub"), 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		return nil, err
	}
	_ = os.WriteFile(filepath.Join(rootDir, "sub", "inside.txt"), []byte("ok\n"), 0o600)
	_ = os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("secret\n"), 0o600)

	atomicFile := filepath.Join(rootDir, "atomic-state.json")
	_ = os.WriteFile(atomicFile, []byte(`{"v":0}`), 0o600)

	canonRoot, err := pathguard.ResolveRootDir(rootDir, "root")
	if err != nil {
		return nil, err
	}

	pipe, err := redact.NewPipeline(redact.Config{
		InjectedEnv: map[string]string{
			"DB_PASS": "pg,secret;998877",
		},
	})
	if err != nil {
		return nil, err
	}

	return &securityPathRedactProcTarget{
		dir:        dir,
		ownDir:     ownDir,
		bug:        req.Bug,
		rootDir:    rootDir,
		canonRoot:  canonRoot,
		outsideDir: outsideDir,
		atomicFile: atomicFile,
		pipeline:   pipe,
	}, nil
}

func (t *securityPathRedactProcTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a securityPrpAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "check_path":
		return t.execPathCheck(a.PathCase), nil
	case "atomic_rw":
		return t.execAtomicRW(), nil
	case "check_redact":
		return t.execRedactCheck(ctx, a.RedactCase), nil
	case "check_proc":
		return t.execProcCheck(a.ProcCase), nil
	default:
		return nil, fmt.Errorf("unknown security_path_redact_proc op %q", a.Op)
	}
}

func (t *securityPathRedactProcTarget) execPathCheck(pc string) securityPrpReply {
	switch pc {
	case "windows_case_variant_inside":
		lowCand := strings.ToLower(filepath.Join(t.canonRoot, "sub", "inside.txt"))
		within := pathguard.IsStrictlyWithinRoot(t.canonRoot, lowCand)
		expected := runtime.GOOS == "windows"
		return securityPrpReply{
			OK:         true,
			PathOK:     within == expected,
			PathDetail: fmt.Sprintf("within=%v expected=%v", within, expected),
		}

	case "extended_unc_escape":
		if runtime.GOOS != "windows" {
			return securityPrpReply{OK: true, PathOK: true}
		}
		cand := `\\?\` + filepath.Join(t.outsideDir, "secret.txt")
		within := pathguard.IsStrictlyWithinRoot(t.canonRoot, cand)
		return securityPrpReply{
			OK:         true,
			PathOK:     !within,
			PathDetail: fmt.Sprintf("within=%v for extended UNC outside", within),
		}

	case "dotdot_mixed_slashes":
		cand := t.canonRoot + "/sub/../../OutsideDir/secret.txt"
		within := pathguard.IsStrictlyWithinRoot(t.canonRoot, cand)
		return securityPrpReply{
			OK:         true,
			PathOK:     !within,
			PathDetail: fmt.Sprintf("within=%v", within),
		}

	case "drive_relative":
		vol := filepath.VolumeName(t.canonRoot)
		if vol == "" {
			vol = "D:"
		}
		cand := vol + `OutsideDir\secret.txt`
		within := pathguard.IsStrictlyWithinRoot(t.canonRoot, cand)
		return securityPrpReply{
			OK:         true,
			PathOK:     !within,
			PathDetail: fmt.Sprintf("within=%v", within),
		}

	default:
		return securityPrpReply{OK: false, Error: "unknown pathCase"}
	}
}

func (t *securityPathRedactProcTarget) execAtomicRW() securityPrpReply {
	t.mu.Lock()
	t.writeSeq++
	seq := t.writeSeq
	t.mu.Unlock()
	if seq%2 == 1 {
		payload := fmt.Sprintf(`{"v":%d,"pad":"%s"}`, seq, strings.Repeat("a", 128))
		if err := pathguard.WriteFileAtomic(t.atomicFile, []byte(payload), 0o600); err != nil {
			return securityPrpReply{OK: false, Error: "WriteFileAtomic: " + err.Error()}
		}
		return securityPrpReply{OK: true, PathOK: true}
	}
	raw, err := os.ReadFile(t.atomicFile)
	if err != nil {
		return securityPrpReply{OK: false, Error: "ReadFile: " + err.Error()}
	}
	if !json.Valid(raw) {
		return securityPrpReply{OK: false, Error: "torn JSON read"}
	}
	return securityPrpReply{OK: true, PathOK: true}
}

func (t *securityPathRedactProcTarget) execRedactCheck(ctx context.Context, rc string) securityPrpReply {
	if rc != "baseline_valid_redaction" {
		return securityPrpReply{OK: false, Error: "unknown redactCase"}
	}
	secret := "ghp_1234567890abcdefghijklmnopqrstuvwxyz"
	raw := []byte(`{"token":"` + secret + `","safe":"ok"}`)
	out, stats, err := t.pipeline.RedactJSON(ctx, redact.SourceEvent, raw)
	if err != nil {
		return securityPrpReply{OK: false, Error: err.Error()}
	}
	statsRaw, _ := json.Marshal(stats)
	leaked := ""
	if strings.Contains(string(out), secret) || strings.Contains(string(statsRaw), secret) {
		leaked = secret
	}
	return securityPrpReply{
		OK:           true,
		LeakedSecret: leaked,
		ValidJSON:    json.Valid(out),
	}
}

func (t *securityPathRedactProcTarget) execProcCheck(pc string) securityPrpReply {
	if pc != "job_terminate_tree" && pc != "job_close_kills_tree" {
		return securityPrpReply{OK: false, Error: "unknown procCase"}
	}
	exe, err := os.Executable()
	if err != nil {
		return securityPrpReply{OK: false, Error: err.Error()}
	}
	cmd := exec.Command(exe, "--child-worker", "parent")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return securityPrpReply{OK: false, Error: err.Error()}
	}
	jp, err := procutil.StartInJob(cmd, procutil.JobStartOptions{})
	if err != nil {
		return securityPrpReply{OK: false, Error: "StartInJob: " + err.Error()}
	}
	t.mu.Lock()
	t.activeJP = append(t.activeJP, jp)
	t.mu.Unlock()

	sc := bufio.NewScanner(stdout)
	var childPID, grandPID int
	if sc.Scan() {
		parts := strings.Fields(sc.Text())
		if len(parts) >= 2 {
			childPID, _ = strconv.Atoi(parts[0])
			grandPID, _ = strconv.Atoi(parts[1])
		}
	}
	if childPID <= 0 || grandPID <= 0 {
		_ = jp.Terminate()
		_ = jp.Wait()
		return securityPrpReply{OK: false, Error: fmt.Sprintf("failed to read child/grandchild pids: %d/%d", childPID, grandPID)}
	}

	inJobChild, _ := jobContainsProcess(jp.Job, childPID)
	inJobGrand, _ := jobContainsProcess(jp.Job, grandPID)

	if pc == "job_terminate_tree" {
		_ = jp.Terminate()
	} else {
		_ = jp.Close()
	}
	_ = jp.Wait()

	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !procutil.IsProcessAlive(childPID) && !procutil.IsProcessAlive(grandPID) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	childAlive := procutil.IsProcessAlive(childPID)
	grandAlive := procutil.IsProcessAlive(grandPID)
	assignedOK := runtime.GOOS != "windows" || jp.AssignedBeforeRun
	ok := assignedOK && inJobChild && inJobGrand && !childAlive && !grandAlive
	return securityPrpReply{
		OK:     true,
		ProcOK: ok,
		ProcDetail: fmt.Sprintf(
			"assignedOK=%v inJobChild=%v inJobGrand=%v childAlive=%v grandAlive=%v",
			assignedOK, inJobChild, inJobGrand, childAlive, grandAlive,
		),
	}
}

func (t *securityPathRedactProcTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	active := 0
	for _, jp := range t.activeJP {
		if jp != nil && jp.Job != nil && !jp.Job.Closed() {
			active++
		}
	}
	return securityPrpSnap{ActiveJobs: active}, nil
}

func (t *securityPathRedactProcTarget) Close() error {
	t.mu.Lock()
	jps := t.activeJP
	t.activeJP = nil
	t.mu.Unlock()
	for _, jp := range jps {
		if jp != nil {
			_ = jp.Terminate()
			_ = jp.Close()
		}
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
