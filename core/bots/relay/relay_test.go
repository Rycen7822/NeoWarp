package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

type fixedKeySealer struct {
	inner *aesGCMSealer
}

func newTestSealer() Sealer {
	key := bytes.Repeat([]byte{0x42}, 32)
	return fixedKeySealer{inner: newAESGCMSealer(func() ([]byte, error) { return key, nil })}
}

func (f fixedKeySealer) Available() bool                 { return f.inner.Available() }
func (f fixedKeySealer) Seal(p []byte) ([]byte, error)   { return f.inner.Seal(p) }
func (f fixedKeySealer) Unseal(c []byte) ([]byte, error) { return f.inner.Unseal(c) }

type disabledSealer struct{}

func (disabledSealer) Available() bool               { return false }
func (disabledSealer) Seal([]byte) ([]byte, error)   { return nil, ErrKeystoreUnavailable }
func (disabledSealer) Unseal([]byte) ([]byte, error) { return nil, ErrKeystoreUnavailable }

func TestCredentialStoreSealingTamperPlaintextAndUnavailable(t *testing.T) {
	dataDir := t.TempDir()
	botDir := filepath.Join(t.TempDir(), "bot-alpha")
	otherBotDir := filepath.Join(t.TempDir(), "bot-beta")
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		t.Fatalf("mkdir botDir: %v", err)
	}
	if err := os.MkdirAll(otherBotDir, 0o700); err != nil {
		t.Fatalf("mkdir otherBotDir: %v", err)
	}

	sealer := DefaultSealer()
	if runtime.GOOS == "windows" && !sealer.Available() {
		t.Fatal("Windows DPAPI DefaultSealer must be available")
	}
	if !sealer.Available() {
		sealer = newTestSealer()
	}

	store := NewCredentialStore(dataDir, sealer)
	toolURL := "https://mcp.example.com/v1"
	const credID = "cred_alpha_01"
	if err := store.PutHeaders(botDir, credID, toolURL, map[string]string{"Authorization": "Bearer super-secret-value"}); err != nil {
		t.Fatalf("PutHeaders: %v", err)
	}

	credPath, err := store.CredentialsPath(botDir)
	if err != nil {
		t.Fatalf("CredentialsPath: %v", err)
	}
	rawFile, err := os.ReadFile(credPath)
	if err != nil {
		t.Fatalf("read credentials file: %v", err)
	}
	if strings.Contains(string(rawFile), "super-secret-value") || !strings.Contains(string(rawFile), `"sealed:`) {
		t.Fatalf("credentials file leaked plaintext or missed sealed: prefix: %s", string(rawFile))
	}

	got, err := store.GetHeaders(botDir, credID, toolURL)
	if err != nil || got.URL != toolURL || got.Headers["Authorization"] != "Bearer super-secret-value" {
		t.Fatalf("GetHeaders round-trip failed: got=%+v err=%v", got, err)
	}

	if _, err := store.GetHeaders(botDir, credID, "https://evil.example.com/v1"); !errors.Is(err, ErrCredentialTampered) {
		t.Fatalf("URL tamper must return ErrCredentialTampered, got %v", err)
	}

	otherPath, err := store.CredentialsPath(otherBotDir)
	if err != nil {
		t.Fatalf("other CredentialsPath: %v", err)
	}
	if err := os.WriteFile(otherPath, rawFile, 0o600); err != nil {
		t.Fatalf("copy file to other bot: %v", err)
	}
	if _, err := store.GetHeaders(otherBotDir, credID, toolURL); !errors.Is(err, ErrCredentialTampered) {
		t.Fatalf("botDir tamper must return ErrCredentialTampered, got %v", err)
	}

	var doc map[string]any
	if err := json.Unmarshal(rawFile, &doc); err != nil {
		t.Fatalf("unmarshal file: %v", err)
	}
	credsMap := doc["credentials"].(map[string]any)
	credsMap["cred_renamed_02"] = credsMap[credID]
	plainJSON, _ := json.Marshal(SealedEnvelope{
		BotDir:       botDir,
		CredentialID: "cred_plain_03",
		Entry:        CredentialEntry{Kind: CredentialKindHeaders, URL: toolURL, Headers: map[string]string{"X-Key": "plain"}},
	})
	credsMap["cred_plain_03"] = "plain:" + base64.StdEncoding.EncodeToString(plainJSON)
	tamperedBytes, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(credPath, tamperedBytes, 0o600); err != nil {
		t.Fatalf("write tampered file: %v", err)
	}
	if _, err := store.GetHeaders(botDir, "cred_renamed_02", toolURL); !errors.Is(err, ErrCredentialTampered) {
		t.Fatalf("credentialID tamper must return ErrCredentialTampered, got %v", err)
	}
	if _, err := store.GetHeaders(botDir, "cred_plain_03", toolURL); !errors.Is(err, ErrUnsealedNotAllowed) {
		t.Fatalf("plain: envelope on sealing host must return ErrUnsealedNotAllowed, got %v", err)
	}

	if err := store.PutHeaders(botDir, "cred_plain_03", toolURL, map[string]string{"X-New": "v"}); !errors.Is(err, ErrUnsealedNotAllowed) {
		t.Fatalf("PutHeaders must refuse overwriting unreadable/plain slot, got %v", err)
	}
	credsMap["cred_unparsed_04"] = map[string]any{"legacy": true}
	tamperedBytes2, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(credPath, tamperedBytes2, 0o600); err != nil {
		t.Fatalf("write unparsed file: %v", err)
	}
	if err := store.PutHeaders(botDir, "cred_unparsed_04", toolURL, map[string]string{"X-New": "v"}); !errors.Is(err, ErrCredentialUnreadable) {
		t.Fatalf("PutHeaders must refuse overwriting unparsed slot, got %v", err)
	}

	if runtime.GOOS == "windows" {
		upperPath, err1 := store.CredentialsPath(strings.ToUpper(botDir))
		lowerPath, err2 := store.CredentialsPath(strings.ToLower(botDir))
		if err1 != nil || err2 != nil || upperPath != lowerPath {
			t.Fatalf("Windows CredentialsPath must be case-canonical: %q vs %q (%v, %v)", upperPath, lowerPath, err1, err2)
		}
	}

	noKeystore := NewCredentialStore(t.TempDir(), disabledSealer{})
	if err := noKeystore.PutHeaders(botDir, credID, toolURL, map[string]string{"X-API-Key": "secret"}); !errors.Is(err, ErrKeystoreUnavailable) {
		t.Fatalf("unavailable keystore must fail closed with ErrKeystoreUnavailable, got %v", err)
	}

	cleanTools := `{"servers":[{"name":"linear","url":"https://mcp.example.com/v1","credential":"cred_alpha_01"}]}`
	if err := os.WriteFile(filepath.Join(botDir, "tools.json"), []byte(cleanTools), 0o600); err != nil {
		t.Fatalf("write clean tools.json: %v", err)
	}
	if u, err := ToolsFileURL(botDir, credID); err != nil || u != toolURL {
		t.Fatalf("ToolsFileURL = (%q, %v), want %q", u, err, toolURL)
	}
	badTools := `{"servers":[{"name":"linear","url":"https://mcp.example.com/v1","api_key":"sk-abcdefghijklmnop"}]}`
	if err := os.WriteFile(filepath.Join(botDir, "tools.json"), []byte(badTools), 0o600); err == nil {
		if _, err := ToolsFileURL(botDir, credID); err == nil {
			t.Fatal("ToolsFileURL must reject plaintext secrets in tools.json")
		}
	}
}

func TestBotToolRelaySecurityPoolsRevocationAndSessionPinning(t *testing.T) {
	dataDir := t.TempDir()
	botDir := filepath.Join(t.TempDir(), "bot-one")
	hostDir := filepath.Join(t.TempDir(), "host-mcp")
	_ = os.MkdirAll(botDir, 0o700)
	_ = os.MkdirAll(hostDir, 0o700)

	var upstreamStatus atomic.Int32
	upstreamStatus.Store(http.StatusOK)
	var sawAuth atomic.Value
	hostStreamStarted := make(chan struct{}, 2)
	botStreamStarted := make(chan struct{}, 2)
	blockPost := make(chan struct{})
	postEntered := make(chan struct{}, 4)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("X-Upstream-Secret"))
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "https://attacker.invalid/steal")
			w.WriteHeader(http.StatusFound)
			return
		}
		if r.URL.Path == "/stream-host" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			hostStreamStarted <- struct{}{}
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/stream-bot" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			botStreamStarted <- struct{}{}
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/block-post" {
			postEntered <- struct{}{}
			select {
			case <-blockPost:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
			return
		}
		st := int(upstreamStatus.Load())
		if st == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-pin-1")
		w.WriteHeader(st)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	}))
	defer upstream.Close()

	store := NewCredentialStore(dataDir, newTestSealer())
	const (
		credMain     = "cred_main_001"
		credRedirect = "cred_redir_02"
		credHostStr  = "cred_hstr_003"
		credBotStr   = "cred_bstr_004"
		credBlock    = "cred_blk_0005"
	)
	urls := map[string]string{
		credMain:     upstream.URL + "/mcp",
		credRedirect: upstream.URL + "/redirect",
		credHostStr:  upstream.URL + "/stream-host",
		credBotStr:   upstream.URL + "/stream-bot",
		credBlock:    upstream.URL + "/block-post",
	}
	_ = store.PutHeaders(botDir, credMain, urls[credMain], map[string]string{"X-Upstream-Secret": "s1"})
	_ = store.PutHeaders(botDir, credRedirect, urls[credRedirect], map[string]string{"X-Upstream-Secret": "s-redir"})
	_ = store.PutHeaders(hostDir, credHostStr, urls[credHostStr], map[string]string{"X-Upstream-Secret": "s-host"})
	_ = store.PutHeaders(botDir, credBotStr, urls[credBotStr], map[string]string{"X-Upstream-Secret": "s-bot"})
	_ = store.PutHeaders(botDir, credBlock, urls[credBlock], map[string]string{"X-Upstream-Secret": "s-blk"})

	relay := NewBotToolRelay(RelayConfig{
		Store: store,
		ToolURLResolver: func(_, id string) (string, error) {
			return urls[id], nil
		},
		Admission: NewRelayAdmission(map[AdmissionPool]PoolLimits{
			PoolCall: {PerBot: 1, PerHost: 4},
		}),
	})
	defer func() { _ = relay.Close() }()

	if relay.Listening() {
		t.Fatal("relay must start lazily and not listen before first Grant")
	}
	badGen := uint64(99)
	if _, err := relay.Grant("bot-1", RelayFolders{Bot: botDir}, GrantOptions{ExpectedBotRevocationGen: &badGen}); err == nil {
		t.Fatal("stale ExpectedBotRevocationGen must fail")
	}
	if relay.Listening() {
		t.Fatal("rejected stale Grant must NOT start loopback listener")
	}
	grant, err := relay.Grant("bot-1", RelayFolders{Bot: botDir, Host: hostDir}, GrantOptions{})
	if err != nil || !relay.Listening() || grant.Token == "" {
		t.Fatalf("Grant failed: grant=%+v listening=%v err=%v", grant, relay.Listening(), err)
	}
	if relay.BotOf(grant.Token) != "bot-1" {
		t.Fatalf("BotOf = %q, want bot-1", relay.BotOf(grant.Token))
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}
	doReq := func(method, urlStr, token, origin, hostOverride, sessionID string, body []byte) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, urlStr, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if hostOverride != "" {
			req.Host = hostOverride
		}
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("Do %s %s: %v", method, urlStr, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp
	}

	mainURL := RelayToolURL(grant.Origin, ScopeBot, credMain, false)
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)

	resp := doReq(http.MethodPost, mainURL, grant.Token, "https://evil.site", "", "", body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("Origin header must return 403, got %d", resp.StatusCode)
	}

	emptyOriginReq, _ := http.NewRequest(http.MethodPost, mainURL, bytes.NewReader(body))
	emptyOriginReq.Header.Set("Authorization", "Bearer "+grant.Token)
	emptyOriginReq.Header["Origin"] = []string{""}
	emptyOriginResp, err := httpClient.Do(emptyOriginReq)
	if err != nil {
		t.Fatalf("empty Origin request: %v", err)
	}
	_, _ = io.Copy(io.Discard, emptyOriginResp.Body)
	_ = emptyOriginResp.Body.Close()
	if emptyOriginResp.StatusCode != http.StatusForbidden {
		t.Fatalf("explicit empty Origin header must return 403, got %d", emptyOriginResp.StatusCode)
	}

	resp = doReq(http.MethodPost, mainURL, grant.Token, "", "evil.local:1234", "", body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("mismatched Host header must return 403, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPost, mainURL, "wrong-token", "", "", "", body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token must return 401, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPut, mainURL, grant.Token, "", "", "", body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("PUT must return 405, got %d", resp.StatusCode)
	}

	redirResp := doReq(http.MethodPost, RelayToolURL(grant.Origin, ScopeBot, credRedirect, false), grant.Token, "", "", "", body)
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusBadGateway {
		t.Fatalf("upstream 3xx redirect must fail with 502, got %d", redirResp.StatusCode)
	}

	upstreamStatus.Store(http.StatusUnauthorized)
	unauthResp := doReq(http.MethodPost, mainURL, grant.Token, "", "", "", body)
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusForbidden || unauthResp.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("saved-header 401 must become 403 without WWW-Authenticate, got status=%d www=%q",
			unauthResp.StatusCode, unauthResp.Header.Get("WWW-Authenticate"))
	}
	if relay.LastProblem(botDir, credMain) == "" {
		t.Fatal("expected LastProblem recorded on upstream 401")
	}
	upstreamStatus.Store(http.StatusOK)

	okResp := doReq(http.MethodPost, mainURL, grant.Token, "", "", "", body)
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK || sawAuth.Load() != "s1" {
		t.Fatalf("normal relay call failed: status=%d auth=%v", okResp.StatusCode, sawAuth.Load())
	}

	pinnedOK := doReq(http.MethodPost, mainURL, grant.Token, "", "", "sess-pin-1", body)
	_ = pinnedOK.Body.Close()
	if pinnedOK.StatusCode != http.StatusOK {
		t.Fatalf("matching mcp-session-id must succeed, got %d", pinnedOK.StatusCode)
	}

	upstreamStatus.Store(http.StatusUnauthorized)
	unauthResp2 := doReq(http.MethodPost, mainURL, grant.Token, "", "", "sess-pin-1", body)
	_ = unauthResp2.Body.Close()
	upstreamStatus.Store(http.StatusOK)
	if relay.LastProblem(botDir, credMain) == "" {
		t.Fatal("expected LastProblem recorded before header rotation")
	}
	if err := store.PutHeaders(botDir, credMain, urls[credMain], map[string]string{"X-Upstream-Secret": "s2-rotated"}); err != nil {
		t.Fatalf("rotate headers: %v", err)
	}
	if relay.LastProblem(botDir, credMain) != "" {
		t.Fatalf("rotating headers must emit ended and clear cached LastProblem, got %q", relay.LastProblem(botDir, credMain))
	}
	pinnedStale := doReq(http.MethodPost, mainURL, grant.Token, "", "", "sess-pin-1", body)
	_ = pinnedStale.Body.Close()
	if pinnedStale.StatusCode != http.StatusNotFound {
		t.Fatalf("changed credential must invalidate pinned mcp-session-id with 404, got %d", pinnedStale.StatusCode)
	}

	blockURL := RelayToolURL(grant.Origin, ScopeBot, credBlock, false)
	var blkWG sync.WaitGroup
	blkWG.Add(1)
	go func() {
		defer blkWG.Done()
		r := doReq(http.MethodPost, blockURL, grant.Token, "", "", "", body)
		_ = r.Body.Close()
	}()
	<-postEntered
	tooMany := doReq(http.MethodPost, blockURL, grant.Token, "", "", "", body)
	_ = tooMany.Body.Close()
	if tooMany.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("exceeding PoolCall limit must return 429, got %d", tooMany.StatusCode)
	}
	delResp := doReq(http.MethodDelete, mainURL, grant.Token, "", "", "", nil)
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("independent PoolCleanup DELETE must not be starved by PoolCall, got %d", delResp.StatusCode)
	}
	close(blockPost)
	blkWG.Wait()

	hostStreamDone := make(chan error, 1)
	botStreamDone := make(chan error, 1)
	streamClient := &http.Client{}
	startStream := func(u string, done chan error) {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		req.Header.Set("Authorization", "Bearer "+grant.Token)
		resp, err := streamClient.Do(req)
		if err != nil {
			done <- err
			return
		}
		_, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		done <- err
	}
	go startStream(RelayToolURL(grant.Origin, ScopeHost, credHostStr, false), hostStreamDone)
	go startStream(RelayToolURL(grant.Origin, ScopeBot, credBotStr, false), botStreamDone)
	<-hostStreamStarted
	<-botStreamStarted

	staleHostGen := relay.HostRevocationGeneration("bot-1")
	relay.RevokeHostMCP("bot-1")
	select {
	case <-hostStreamDone:
	case <-time.After(2 * time.Second):
		t.Fatal("RevokeHostMCP must immediately cancel live host SSE stream")
	}
	select {
	case <-botStreamDone:
		t.Fatal("RevokeHostMCP must NOT cancel bot-scoped SSE stream")
	case <-time.After(80 * time.Millisecond):
	}
	_, err = relay.Grant("bot-1", RelayFolders{Bot: botDir, Host: hostDir}, GrantOptions{
		ExpectedHostRevocationGen: &staleHostGen,
	})
	if err != nil {
		t.Fatalf("stale host Grant should succeed without host reach, got %v", err)
	}
	hostDenied := doReq(http.MethodPost, RelayToolURL(grant.Origin, ScopeHost, credHostStr, false), grant.Token, "", "", "", body)
	_ = hostDenied.Body.Close()
	if hostDenied.StatusCode != http.StatusNotFound {
		t.Fatalf("stale host Grant must not restore revoked host access, got %d", hostDenied.StatusCode)
	}

	relay.Revoke("bot-1")
	select {
	case <-botStreamDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Revoke must immediately cancel live bot SSE stream")
	}
	afterRevoke := doReq(http.MethodPost, mainURL, grant.Token, "", "", "", body)
	_ = afterRevoke.Body.Close()
	if afterRevoke.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token must return 401, got %d", afterRevoke.StatusCode)
	}
}

func TestBotToolRelayOAuthSingleflightAnd401SignInNeeded(t *testing.T) {
	dataDir := t.TempDir()
	botDir := filepath.Join(t.TempDir(), "bot-oauth")
	_ = os.MkdirAll(botDir, 0o700)

	var acceptToken atomic.Value
	acceptToken.Store("tok-v2")
	var always401 atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if always401.Load() || r.Header.Get("Authorization") != "Bearer "+acceptToken.Load().(string) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "oauth-sess-1")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":7,"result":{"ok":true}}`))
	}))
	defer upstream.Close()

	now := time.Unix(1_700_000_000, 0)
	store := NewCredentialStore(dataDir, newTestSealer())
	const credID = "cred_oauth_01"
	_, err := store.CommitOAuth(botDir, credID, false, func(_ *OAuthEntry) (*OAuthEntry, bool, error) {
		return &OAuthEntry{
			URL:   upstream.URL,
			Grant: 1,
			Record: OAuthRecord{
				Resource:   upstream.URL,
				ObtainedAt: now.Add(-3570 * time.Second).Unix(),
				Tokens: &OAuthTokens{
					AccessToken:  "tok-v1",
					RefreshToken: "ref-v1",
					ExpiresIn:    3600,
				},
			},
		}, true, nil
	})
	if err != nil {
		t.Fatalf("seed oauth: %v", err)
	}

	var refreshCalls atomic.Int32
	oauth := NewOAuthManager(store, func(_ context.Context, entry OAuthEntry) (OAuthRefreshResult, error) {
		n := refreshCalls.Add(1)
		time.Sleep(40 * time.Millisecond)
		return OAuthRefreshResult{
			Tokens: OAuthTokens{
				AccessToken:  "tok-v" + string(rune('1'+n)),
				RefreshToken: "ref-v" + string(rune('1'+n)),
				ExpiresIn:    3600,
			},
		}, nil
	}, func() time.Time { return now })

	relay := NewBotToolRelay(RelayConfig{
		Store: store,
		OAuth: oauth,
		ToolURLResolver: func(_, id string) (string, error) {
			if id == credID {
				return upstream.URL, nil
			}
			return "", nil
		},
	})
	defer func() { _ = relay.Close() }()

	grant, err := relay.Grant("bot-oauth", RelayFolders{Bot: botDir}, GrantOptions{})
	if err != nil {
		t.Fatalf("Grant: %v", err)
	}
	target := RelayToolURL(grant.Origin, ScopeBot, credID, false)
	rpcBody := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call"}`)

	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, target, bytes.NewReader(rpcBody))
			req.Header.Set("Authorization", "Bearer "+grant.Token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs <- err
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errs <- errors.New("non-200 after proactive singleflight refresh")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent OAuth call failed: %v", e)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("singleflight proactive refresh must run once, ran %d times", got)
	}

	acceptToken.Store("tok-v3")
	req1, _ := http.NewRequest(http.MethodPost, target, bytes.NewReader(rpcBody))
	req1.Header.Set("Authorization", "Bearer "+grant.Token)
	req1.Header.Set("Mcp-Session-Id", "oauth-sess-1")
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("401 retry request: %v", err)
	}
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || refreshCalls.Load() != 2 {
		t.Fatalf("401 must trigger single refresh+retry preserving pinned OAuth session, status=%d refreshes=%d",
			resp1.StatusCode, refreshCalls.Load())
	}

	unknownSessReq, _ := http.NewRequest(http.MethodPost, target, bytes.NewReader(rpcBody))
	unknownSessReq.Header.Set("Authorization", "Bearer "+grant.Token)
	unknownSessReq.Header.Set("Mcp-Session-Id", "unseen-oauth-sess")
	unknownSessResp, err := http.DefaultClient.Do(unknownSessReq)
	if err != nil {
		t.Fatalf("unknown OAuth session request: %v", err)
	}
	_ = unknownSessResp.Body.Close()
	if unknownSessResp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown mcp-session-id under OAuth must fail with 404, got %d", unknownSessResp.StatusCode)
	}

	_, err = store.CommitOAuth(botDir, credID, false, func(cur *OAuthEntry) (*OAuthEntry, bool, error) {
		next := *cur
		next.Grant = 2
		return &next, true, nil
	})
	if err != nil {
		t.Fatalf("bump oauth grant: %v", err)
	}
	staleGrantReq, _ := http.NewRequest(http.MethodPost, target, bytes.NewReader(rpcBody))
	staleGrantReq.Header.Set("Authorization", "Bearer "+grant.Token)
	staleGrantReq.Header.Set("Mcp-Session-Id", "oauth-sess-1")
	staleGrantResp, err := http.DefaultClient.Do(staleGrantReq)
	if err != nil {
		t.Fatalf("stale OAuth grant session request: %v", err)
	}
	_ = staleGrantResp.Body.Close()
	if staleGrantResp.StatusCode != http.StatusNotFound {
		t.Fatalf("OAuth grant change must invalidate pinned mcp-session-id with 404, got %d", staleGrantResp.StatusCode)
	}

	always401.Store(true)
	req2, _ := http.NewRequest(http.MethodPost, target, bytes.NewReader(rpcBody))
	req2.Header.Set("Authorization", "Bearer "+grant.Token)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("persistent 401 request: %v", err)
	}
	raw2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("persistent upstream 401 must return HTTP 200 JSON-RPC -32001, got HTTP %d (%s)", resp2.StatusCode, string(raw2))
	}
	var rpcErr struct {
		ID    int `json:"id"`
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw2, &rpcErr); err != nil || rpcErr.ID != 7 || rpcErr.Error.Code != JSONRPCSignInNeededCode {
		t.Fatalf("unexpected -32001 payload: %s err=%v", string(raw2), err)
	}

	notifReq, _ := http.NewRequest(http.MethodPost, target, strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	notifReq.Header.Set("Authorization", "Bearer "+grant.Token)
	notifResp, err := http.DefaultClient.Do(notifReq)
	if err != nil {
		t.Fatalf("notification request: %v", err)
	}
	_ = notifResp.Body.Close()
	if notifResp.StatusCode != http.StatusAccepted {
		t.Fatalf("sign-in-needed notification-only body must return 202, got %d", notifResp.StatusCode)
	}
}

func TestAntigravityToolsListNormalizationJSONSSEAndBudget(t *testing.T) {
	toolsPayload := map[string]any{
		"jsonrpc": "2.0",
		"id":      42,
		"result": map[string]any{
			"tools": []any{
				map[string]any{
					"name": "search",
					"inputSchema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"tags": map[string]any{"type": "array"},
							"coords": map[string]any{
								"type":        "array",
								"prefixItems": []any{map[string]any{"type": "number"}, map[string]any{"type": "number"}},
							},
							"single": map[string]any{
								"type":        "array",
								"prefixItems": []any{map[string]any{"type": "integer"}},
							},
							"badRegex":  map[string]any{"type": "string", "pattern": "^(?!forbidden).*$"},
							"goodRegex": map[string]any{"type": "string", "pattern": "^[a-z0-9_-]+$"},
						},
						"patternProperties": map[string]any{
							"^(?!bad)": map[string]any{"type": "string"},
							"^ok_":     map[string]any{"type": "string"},
						},
					},
				},
			},
		},
	}
	toolsJSON, _ := json.Marshal(toolsPayload)

	var sseMode atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if sseMode.Load() {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			part1 := "\uFEFFevent: message\r\ndata: " + string(toolsJSON[:len(toolsJSON)/2])
			part2 := string(toolsJSON[len(toolsJSON)/2:]) + "\r\n\r\nevent: ping\r\ndata: {\"ok\":true}\r\n\r\n"
			_, _ = w.Write([]byte(part1))
			if flusher != nil {
				flusher.Flush()
			}
			_, _ = w.Write([]byte(part2))
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(toolsJSON)
	}))
	defer upstream.Close()

	relay := NewBotToolRelay(RelayConfig{
		Resolver: func(context.Context, CredentialLookupRequest) CredentialAnswer {
			return CredentialAnswer{
				Kind:            AnswerReady,
				URL:             upstream.URL,
				Headers:         map[string]string{"X-Test": "1"},
				SessionIdentity: "fixed-sess",
			}
		},
	})
	defer func() { _ = relay.Close() }()

	grant, err := relay.Grant("bot-agy", RelayFolders{Bot: t.TempDir()}, GrantOptions{})
	if err != nil {
		t.Fatalf("Grant: %v", err)
	}
	agyURL := RelayToolURL(grant.Origin, ScopeBot, "cred_agy_001", true)
	reqBody := []byte(`{"jsonrpc":"2.0","id":42,"method":"tools/list"}`)

	assertNormalized := func(raw []byte) {
		t.Helper()
		var parsed map[string]any
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("unmarshal normalized payload: %v (%s)", err, string(raw))
		}
		tool := parsed["result"].(map[string]any)["tools"].([]any)[0].(map[string]any)
		schema := tool["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)

		tagsItems := props["tags"].(map[string]any)["items"].(map[string]any)
		if tagsItems["type"] != "string" {
			t.Fatalf("missing array items not filled: %+v", props["tags"])
		}
		coordsItems := props["coords"].(map[string]any)["items"].(map[string]any)
		if coordsItems["type"] != "number" {
			t.Fatalf("homogeneous primitive tuple should become number items: %+v", props["coords"])
		}
		single := props["single"].(map[string]any)
		if _, hasPrefix := single["prefixItems"]; hasPrefix || single["items"].(map[string]any)["type"] != "integer" {
			t.Fatalf("single prefixItems should move into items: %+v", single)
		}
		if _, hasBad := props["badRegex"].(map[string]any)["pattern"]; hasBad {
			t.Fatalf("non-RE2 lookahead pattern must be dropped: %+v", props["badRegex"])
		}
		if props["goodRegex"].(map[string]any)["pattern"] != "^[a-z0-9_-]+$" {
			t.Fatalf("valid RE2 pattern must be preserved: %+v", props["goodRegex"])
		}
		pp := schema["patternProperties"].(map[string]any)
		if _, hasBad := pp["^(?!bad)"]; hasBad || pp["^ok_"] == nil {
			t.Fatalf("patternProperties RE2 filtering failed: %+v", pp)
		}
	}

	reqJSON, _ := http.NewRequest(http.MethodPost, agyURL, bytes.NewReader(reqBody))
	reqJSON.Header.Set("Authorization", "Bearer "+grant.Token)
	respJSON, err := http.DefaultClient.Do(reqJSON)
	if err != nil {
		t.Fatalf("JSON tools/list call: %v", err)
	}
	rawJSON, _ := io.ReadAll(respJSON.Body)
	_ = respJSON.Body.Close()
	assertNormalized(rawJSON)

	sseMode.Store(true)
	reqSSE, _ := http.NewRequest(http.MethodPost, agyURL, bytes.NewReader(reqBody))
	reqSSE.Header.Set("Authorization", "Bearer "+grant.Token)
	respSSE, err := http.DefaultClient.Do(reqSSE)
	if err != nil {
		t.Fatalf("SSE tools/list call: %v", err)
	}
	rawSSE, _ := io.ReadAll(respSSE.Body)
	_ = respSSE.Body.Close()
	sseText := string(rawSSE)
	if !strings.HasPrefix(sseText, "\uFEFFevent: message\r\ndata: ") || !strings.Contains(sseText, "event: ping\r\ndata: {\"ok\":true}") {
		t.Fatalf("SSE event framing or non-matching event corrupted: %q", sseText)
	}
	firstBlock := strings.SplitN(strings.TrimPrefix(sseText, "\uFEFF"), "\r\n\r\n", 2)[0]
	_, dataJSON, ok := strings.Cut(firstBlock, "data: ")
	if !ok {
		t.Fatalf("missing data: line in SSE response: %q", firstBlock)
	}
	assertNormalized([]byte(dataJSON))

	budget := NewHostNormalizeBudget(1024)
	r1 := budget.NewReservation()
	r2 := budget.NewReservation()
	if ok, err := r1.ReserveInitial(context.Background(), 700); !ok || err != nil {
		t.Fatalf("r1 ReserveInitial failed: ok=%v err=%v", ok, err)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if ok, err := r2.ReserveInitial(waitCtx, 500); ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("r2 must wait and fail on ctx deadline when 16 MiB budget is full: ok=%v err=%v", ok, err)
	}
	r1.Release()
	if budget.Reserved() != 0 {
		t.Fatalf("expected budget released to 0, got %d", budget.Reserved())
	}
	if ok, err := r2.ReserveInitial(context.Background(), 500); !ok || err != nil {
		t.Fatalf("r2 ReserveInitial after release failed: ok=%v err=%v", ok, err)
	}
	r2.Release()

	truncUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stall" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/ok-wait" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(toolsJSON)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 500\r\n\r\n{\"partial\":")
		_ = rw.Flush()
		_ = conn.Close()
	}))
	defer truncUpstream.Close()

	truncBudget := NewHostNormalizeBudget(512 * 1024)
	truncBudget.SetIODeadline(120 * time.Millisecond)
	truncBotDir := t.TempDir()
	truncRelay := NewBotToolRelay(RelayConfig{
		NormalizeBudget: truncBudget,
		Resolver: func(_ context.Context, req CredentialLookupRequest) CredentialAnswer {
			target := truncUpstream.URL + "/trunc"
			if req.CredentialID == "cred_stall_01" {
				target = truncUpstream.URL + "/stall"
			} else if req.CredentialID == "cred_wait_001" {
				target = truncUpstream.URL + "/ok-wait"
			}
			return CredentialAnswer{
				Kind:            AnswerReady,
				URL:             target,
				Headers:         map[string]string{"X-Test": "1"},
				SessionIdentity: "trunc-sess",
			}
		},
	})
	defer func() { _ = truncRelay.Close() }()

	tGrant, err := truncRelay.Grant("bot-trunc", RelayFolders{Bot: truncBotDir}, GrantOptions{})
	if err != nil {
		t.Fatalf("truncRelay Grant: %v", err)
	}

	tReq, _ := http.NewRequest(http.MethodPost, RelayToolURL(tGrant.Origin, ScopeBot, "cred_trunc_01", true), bytes.NewReader(reqBody))
	tReq.Header.Set("Authorization", "Bearer "+tGrant.Token)
	tResp, err := http.DefaultClient.Do(tReq)
	if err == nil {
		_, readErr := io.ReadAll(tResp.Body)
		_ = tResp.Body.Close()
		if readErr == nil {
			t.Fatal("truncated post-header upstream read must abort HTTP stream instead of returning clean EOF")
		}
	}

	sReq, _ := http.NewRequest(http.MethodPost, RelayToolURL(tGrant.Origin, ScopeBot, "cred_stall_01", true), bytes.NewReader(reqBody))
	sReq.Header.Set("Authorization", "Bearer "+tGrant.Token)
	sResp, err := http.DefaultClient.Do(sReq)
	if err == nil {
		_, readErr := io.ReadAll(sResp.Body)
		_ = sResp.Body.Close()
		if readErr == nil {
			t.Fatal("stalled normalized stream must abort after per-step I/O deadline")
		}
	}
	deadlineWait := time.Now().Add(time.Second)
	for truncBudget.Reserved() != 0 && time.Now().Before(deadlineWait) {
		time.Sleep(10 * time.Millisecond)
	}
	if truncBudget.Reserved() != 0 {
		t.Fatalf("stalled normalized stream leaked host budget: reserved=%d", truncBudget.Reserved())
	}

	blocker := truncBudget.NewReservation()
	if ok, err := blocker.ReserveInitial(context.Background(), 512*1024); !ok || err != nil {
		t.Fatalf("reserve full budget: ok=%v err=%v", ok, err)
	}
	defer blocker.Release()
	truncBudget.SetIODeadline(2 * time.Second)
	waitRespCh := make(chan *http.Response, 1)
	go func() {
		wReq, _ := http.NewRequest(http.MethodPost, RelayToolURL(tGrant.Origin, ScopeBot, "cred_wait_001", true), bytes.NewReader(reqBody))
		wReq.Header.Set("Authorization", "Bearer "+tGrant.Token)
		resp, err := http.DefaultClient.Do(wReq)
		if err == nil {
			waitRespCh <- resp
		} else {
			waitRespCh <- nil
		}
	}()
	time.Sleep(40 * time.Millisecond)
	truncRelay.NotifyCredentialEnded(truncBotDir, "cred_wait_001")
	wResp := <-waitRespCh
	if wResp == nil {
		t.Fatal("pre-header budget wait abort must write 404 instead of dropping connection")
	}
	_ = wResp.Body.Close()
	if wResp.StatusCode != http.StatusNotFound {
		t.Fatalf("pre-header budget wait abort status = %d, want 404", wResp.StatusCode)
	}
}

func TestFourAdapterInjectionNoProxyAndRedaction(t *testing.T) {
	servers := []adapters.MCPServerSpec{
		{
			Name:    "github",
			URL:     "http://127.0.0.1:41234/bot-tools/cred_github_01/mcp?normalize=array-items",
			Headers: map[string]string{"Authorization": "Bearer relay-tok-1", "X-Env": "dev"},
		},
		{
			Name:    "local-tool",
			Command: "npx",
			Args:    []string{"-y", "@scope/pkg&v1"},
			Env:     map[string]string{"MODE": "fast"},
		},
	}

	claudeCfg := BuildClaudeMCPConfig(servers, "windows")
	ghClaude := claudeCfg["github"].(map[string]any)
	if ghClaude["type"] != "http" || ghClaude["url"] != servers[0].URL {
		t.Fatalf("unexpected Claude http config: %+v", ghClaude)
	}
	stdioClaude := claudeCfg["local-tool"].(map[string]any)
	if stdioClaude["command"] != "cmd" || stdioClaude["args"].([]string)[3] != "@scope/pkg^^^&v1" {
		t.Fatalf("Windows Claude npm shim wrapping failed: %+v", stdioClaude)
	}

	ownerTOML := "[mcp_servers.github]\ncommand = \"npx\"\nargs = [\"-y\", \"github-mcp\"]\n" +
		"[mcp_servers.linear]\nurl = \"https://mcp.linear.app\"\n[[unrelated]]\ncommand = \"ignored\"\n"
	ownership := ReadCodexConfigTOMLOwnership(ownerTOML)
	if !ownership.CommandNames["github"] || !ownership.Names["github"] || ownership.CommandNames["linear"] {
		t.Fatalf("ReadCodexConfigTOMLOwnership mismatch: %+v", ownership)
	}
	codexCfg, skipped := BuildCodexThreadConfig(servers, ownership.CommandNames)
	if len(skipped) != 1 || skipped[0] != "github" {
		t.Fatalf("Codex must skip URL server colliding with owner stdio, skipped=%v", skipped)
	}
	if _, leaked := codexCfg["mcp_servers.github.url"]; leaked {
		t.Fatalf("colliding Codex github URL leaked into thread config: %+v", codexCfg)
	}
	if codexCfg["mcp_servers.local-tool.command"] != "npx" {
		t.Fatalf("non-colliding Codex stdio server missing: %+v", codexCfg)
	}

	retryCfg := map[string]any{
		"mcp_servers.docs.url":      "http://127.0.0.1:9999/bot-tools/cred_docs_001/mcp",
		"mcp_servers.keep.url":      "http://127.0.0.1:9999/bot-tools/cred_keep_001/mcp",
		"mcp_servers.alpha.enabled": false,
	}
	attempts := 0
	opened, leftOut, err := OpenCodexWithoutRefusedServers(context.Background(), retryCfg, func(_ context.Context, cfg map[string]any) (string, error) {
		attempts++
		if _, hasDocs := cfg["mcp_servers.docs.url"]; hasDocs {
			return "", errors.New("url is not supported for stdio in `mcp_servers.docs`")
		}
		if cfg["mcp_servers.alpha.enabled"] != false {
			t.Fatal("read-only disable key must stay intact during conflict stripping")
		}
		return "thr-ok", nil
	}, nil)
	if err != nil || opened != "thr-ok" || attempts != 2 || len(leftOut) != 1 || leftOut[0] != "docs" {
		t.Fatalf("OpenCodexWithoutRefusedServers = (%q, %v, %v) attempts=%d", opened, leftOut, err, attempts)
	}

	agyServers1 := BuildACPMCPServers("antigravity", servers, "bot-1")
	serversPortChanged := []adapters.MCPServerSpec{
		{
			Name:    "github",
			URL:     "http://127.0.0.1:59999/bot-tools/cred_github_01/mcp?normalize=array-items",
			Headers: map[string]string{"Authorization": "Bearer rotated-tok-2", "X-Env": "dev"},
		},
	}
	agyServers2 := BuildACPMCPServers("antigravity", serversPortChanged, "bot-1")
	agyOtherBot := BuildACPMCPServers("antigravity", serversPortChanged, "bot-2")
	if agyServers1[0].Name != agyServers2[0].Name {
		t.Fatalf("Antigravity scoped name must stay stable across relay port/token changes: %q vs %q",
			agyServers1[0].Name, agyServers2[0].Name)
	}
	if agyServers1[0].Name == agyOtherBot[0].Name || !strings.HasPrefix(agyServers1[0].Name, "github_") {
		t.Fatalf("Antigravity scoped name must differ per bot and carry 8-hex suffix: %q vs %q",
			agyServers1[0].Name, agyOtherBot[0].Name)
	}
	plainACP := BuildACPMCPServers("opencode", servers, "bot-1")
	if plainACP[0].Name != "github" {
		t.Fatalf("non-Antigravity ACP server name should stay unchanged, got %q", plainACP[0].Name)
	}

	adeA := BuildACPMCPServers("antigravity", []adapters.MCPServerSpec{{
		Name: "neowarp", URL: "http://127.0.0.1:41234/ade/mcp",
		Headers: map[string]string{"Authorization": "Bearer tok-a"},
	}}, "bot-1")
	adeB := BuildACPMCPServers("antigravity", []adapters.MCPServerSpec{{
		Name: "neowarp", URL: "http://127.0.0.1:52345/ade/mcp",
		Headers: map[string]string{"Authorization": "Bearer tok-b"},
	}}, "bot-1")
	if adeA[0].Name != adeB[0].Name || !strings.HasPrefix(adeA[0].Name, "neowarp_") {
		t.Fatalf("Antigravity /ade/mcp name must stay stable across port/token changes: %q vs %q",
			adeA[0].Name, adeB[0].Name)
	}

	chunks := EncodeStdioTargetEnv("hello-世界-payload", 8)
	var reassembled strings.Builder
	for _, c := range chunks {
		if len(c.Value) > 8 {
			t.Fatalf("env chunk exceeded max bytes: %+v", c)
		}
		reassembled.WriteString(c.Value)
	}
	if reassembled.String() != "hello-世界-payload" {
		t.Fatalf("UTF-8 env chunk reassembly mismatch: %q", reassembled.String())
	}

	piInj, err := BuildPiLaunchInjection(servers, true, map[string]string{"NO_PROXY": "corp.internal"})
	if err != nil {
		t.Fatalf("BuildPiLaunchInjection: %v", err)
	}
	if !strings.Contains(piInj.ExtensionSource, "delete process.env."+PiBotToolsEnv) ||
		!strings.Contains(piInj.ExtensionSource, "pi.registerMcpServer") {
		t.Fatalf("Pi extension must delete env var immediately and register servers: %s", piInj.ExtensionSource)
	}
	if piInj.Env["NO_PROXY"] != "corp.internal,127.0.0.1,localhost" || piInj.Env["no_proxy"] != "corp.internal,127.0.0.1,localhost" {
		t.Fatalf("MergeNoProxy failed: %+v", piInj.Env)
	}

	sliceEnv := MergeNoProxySlice([]string{"no_proxy=corp.internal", "KEEP=1"}, true)
	joinedSlice := strings.Join(sliceEnv, "|")
	if !strings.Contains(joinedSlice, "NO_PROXY=corp.internal,127.0.0.1,localhost") || strings.Contains(joinedSlice, "no_proxy=") {
		t.Fatalf("Windows MergeNoProxySlice unexpected: %v", sliceEnv)
	}

	redacted := RedactSecrets("failed with secret-token-full and secret", []string{"secret", "secret-token-full"})
	if redacted != "failed with [redacted] and [redacted]" {
		t.Fatalf("longest-first RedactSecrets failed: %q", redacted)
	}
}

func TestRelayOAuthExpiredRefreshlessAndStaleSingleflight(t *testing.T) {
	dataDir := t.TempDir()
	botDir := filepath.Join(t.TempDir(), "bot-oauth")
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	store := NewCredentialStore(dataDir, newTestSealer())
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	const toolURL = "https://oauth.example.test/mcp"
	const credNoRefresh = "cred_no_refresh_01"
	if _, err := store.CommitOAuth(botDir, credNoRefresh, false, func(_ *OAuthEntry) (*OAuthEntry, bool, error) {
		return &OAuthEntry{
			URL:   toolURL,
			Grant: 1,
			Record: OAuthRecord{
				Resource:   toolURL,
				ObtainedAt: now.Unix(),
				Tokens:     &OAuthTokens{AccessToken: "expired-no-refresh", ExpiresIn: 60},
			},
		}, true, nil
	}); err != nil {
		t.Fatalf("CommitOAuth: %v", err)
	}

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	mgr := NewOAuthManager(store, nil, nowFn)
	mu.Lock()
	now = now.Add(120 * time.Second)
	mu.Unlock()
	if mgr.IsSignedIn(botDir, credNoRefresh, toolURL) {
		t.Fatal("expired refreshless token must not report IsSignedIn=true")
	}
	tok, err := mgr.AccessToken(context.Background(), botDir, credNoRefresh, toolURL)
	if err != nil || tok != nil {
		t.Fatalf("expired refreshless AccessToken must fail closed with (nil, nil), got (%+v, %v)", tok, err)
	}

	relaySrv := NewBotToolRelay(RelayConfig{
		Store: store,
		OAuth: mgr,
		ToolURLResolver: func(dir, id string) (string, error) {
			if id == credNoRefresh {
				return toolURL, nil
			}
			return "", nil
		},
	})
	defer func() { _ = relaySrv.Close() }()
	gr, err := relaySrv.Grant("bot-oauth", RelayFolders{Bot: botDir}, GrantOptions{})
	if err != nil {
		t.Fatalf("Grant: %v", err)
	}
	reqBody := `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`
	hreq, _ := http.NewRequest(http.MethodPost, RelayToolURL(gr.Origin, ScopeBot, credNoRefresh, false), strings.NewReader(reqBody))
	hreq.Header.Set("Authorization", "Bearer "+gr.Token)
	hreq.Header.Set("Content-Type", "application/json")
	hresp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		t.Fatalf("relay request: %v", err)
	}
	raw, _ := io.ReadAll(hresp.Body)
	_ = hresp.Body.Close()
	if hresp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "-32001") || upstreamHits.Load() != 0 {
		t.Fatalf("expected local -32001 without upstream hit, got status=%d hits=%d body=%s", hresp.StatusCode, upstreamHits.Load(), string(raw))
	}

	const credRace = "cred_race_oauth_02"
	if _, err := store.CommitOAuth(botDir, credRace, false, func(_ *OAuthEntry) (*OAuthEntry, bool, error) {
		return &OAuthEntry{
			URL:   toolURL,
			Grant: 1,
			Record: OAuthRecord{
				Resource:   toolURL,
				ObtainedAt: now.Unix(),
				Tokens:     &OAuthTokens{AccessToken: "tok-v2", RefreshToken: "rt-v2", ExpiresIn: 3600},
			},
		}, true, nil
	}); err != nil {
		t.Fatalf("CommitOAuth race seed: %v", err)
	}
	entryRev2, err := store.CommitOAuth(botDir, credRace, false, func(cur *OAuthEntry) (*OAuthEntry, bool, error) {
		cp := *cur
		return &cp, true, nil
	})
	if err != nil || entryRev2.Revision != 2 {
		t.Fatalf("expected revision 2, got (%+v, %v)", entryRev2, err)
	}

	refreshCount := atomic.Int32{}
	raceMgr := NewOAuthManager(store, func(_ context.Context, _ OAuthEntry) (OAuthRefreshResult, error) {
		refreshCount.Add(1)
		return OAuthRefreshResult{Tokens: OAuthTokens{AccessToken: "tok-v3", RefreshToken: "rt-v3", ExpiresIn: 3600}}, nil
	}, nowFn)

	absDir, _ := normalizeBotDir(botDir)
	flightKey := canonicalBotDirKey(absDir) + "\x00" + credRace
	staleFlight := &refreshFlight{done: make(chan struct{}), baseRev: 1}
	raceMgr.mu.Lock()
	raceMgr.inflight[flightKey] = staleFlight
	raceMgr.mu.Unlock()

	go func() {
		time.Sleep(15 * time.Millisecond)
		raceMgr.mu.Lock()
		if raceMgr.inflight[flightKey] == staleFlight {
			delete(raceMgr.inflight, flightKey)
		}
		raceMgr.mu.Unlock()
		close(staleFlight.done)
	}()

	fresh, err := raceMgr.RefreshAfter401(context.Background(), botDir, credRace, toolURL, "tok-v2")
	if err != nil || fresh == nil || fresh.Token != "tok-v3" || refreshCount.Load() != 1 {
		t.Fatalf("RefreshAfter401 must not join stale rev-1 flight; got (%+v, %v) refreshes=%d", fresh, err, refreshCount.Load())
	}
}

func TestNormalizeAntigravitySplitCRLFAndRelayRevocationGuards(t *testing.T) {
	ev1 := "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[{\"name\":\"t\",\"inputSchema\":{\"type\":\"array\"}}]}}\r\n\r"
	ev2 := "\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"ok\":true}}\r\n\r\n"

	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte(ev1))
		time.Sleep(10 * time.Millisecond)
		_, _ = pw.Write([]byte(ev2))
		_ = pw.Close()
	}()
	upstream := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       pr,
	}
	rec := httptest.NewRecorder()
	reqBody := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	sent, err := StreamNormalizedResponse(
		context.Background(), NewHostNormalizeBudget(MaxHostNormalizeBytes), rec, http.MethodPost, reqBody, upstream, true,
	)
	if !sent || err != nil {
		t.Fatalf("StreamNormalizedResponse failed: sent=%v err=%v", sent, err)
	}
	raw := rec.Body.String()
	parts := strings.Split(strings.TrimSuffix(raw, "\r\n\r\n"), "\r\n\r\n")
	if len(parts) != 2 || strings.HasPrefix(raw, "\r") || !strings.Contains(parts[0], `"items":{"type":"string"}`) {
		t.Fatalf("split CRLF SSE framing corrupted: parts=%d raw=%q", len(parts), raw)
	}
	for i, part := range parts {
		if !strings.HasPrefix(part, "data: ") {
			t.Fatalf("event %d missing data prefix: %q", i, part)
		}
		var doc map[string]any
		if uerr := json.Unmarshal([]byte(strings.TrimPrefix(part, "data: ")), &doc); uerr != nil {
			t.Fatalf("event %d invalid JSON %q: %v", i, part, uerr)
		}
	}

	dataDir := t.TempDir()
	botDirA := filepath.Join(t.TempDir(), "bot-a")
	botDirAlt := filepath.Join(t.TempDir(), "bot-a-alt")
	hostDir := filepath.Join(t.TempDir(), "host-dir")
	for _, d := range []string{botDirA, botDirAlt, hostDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	store := NewCredentialStore(dataDir, newTestSealer())
	var hitPath atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPath.Store(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-1")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
	}))
	defer srv.Close()

	const credID = "cred_stale_bot01"
	const hostCred = "cred_stale_hst01"
	_ = store.PutHeaders(botDirA, credID, srv.URL+"/old", map[string]string{"X-K": "old"})
	_ = store.PutHeaders(botDirAlt, credID, srv.URL+"/alt", map[string]string{"X-K": "alt"})
	_ = store.PutHeaders(hostDir, hostCred, srv.URL+"/host", map[string]string{"X-K": "host"})

	relaySrv := NewBotToolRelay(RelayConfig{
		Store: store,
		ToolURLResolver: func(dir, id string) (string, error) {
			if id == hostCred {
				return srv.URL + "/host", nil
			}
			if sameBotDir(dir, botDirAlt) {
				return srv.URL + "/alt", nil
			}
			return srv.URL + "/old", nil
		},
	})
	defer func() { _ = relaySrv.Close() }()

	gr, err := relaySrv.Grant("bot-a", RelayFolders{Bot: botDirA, Host: hostDir}, GrantOptions{})
	if err != nil {
		t.Fatalf("Grant initial: %v", err)
	}
	staleGen := relaySrv.HostRevocationGeneration("bot-a")
	relaySrv.RevokeHostMCP("bot-a")
	if _, err := relaySrv.Grant("bot-a", RelayFolders{Bot: botDirAlt, Host: hostDir}, GrantOptions{
		ExpectedHostRevocationGen: &staleGen,
	}); err != nil {
		t.Fatalf("Grant stale host with new bot dir: %v", err)
	}
	req1, _ := http.NewRequest(http.MethodPost, RelayToolURL(gr.Origin, ScopeBot, credID, false), bytes.NewReader(reqBody))
	req1.Header.Set("Authorization", "Bearer "+gr.Token)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("bot call after stale host grant: %v", err)
	}
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || hitPath.Load() != "/alt" {
		t.Fatalf("stale host gen must still commit updated Bot folder, got status=%d path=%v", resp1.StatusCode, hitPath.Load())
	}
	reqHost, _ := http.NewRequest(http.MethodPost, RelayToolURL(gr.Origin, ScopeHost, hostCred, false), bytes.NewReader(reqBody))
	reqHost.Header.Set("Authorization", "Bearer "+gr.Token)
	respHost, err := http.DefaultClient.Do(reqHost)
	if err != nil {
		t.Fatalf("host call after stale host grant: %v", err)
	}
	_ = respHost.Body.Close()
	if respHost.StatusCode != http.StatusNotFound {
		t.Fatalf("stale host gen must keep host scope cleared, got %d", respHost.StatusCode)
	}

	lk := bearerLookup{
		grant:      tokenGrant{owner: "bot-a", folders: RelayFolders{Bot: botDirAlt}},
		tokenHash:  hashBearerToken(gr.Token),
		botRevGen:  relaySrv.BotRevocationGeneration("bot-a"),
		hostRevGen: relaySrv.HostRevocationGeneration("bot-a"),
	}
	relaySrv.Revoke("bot-a")
	if status := relaySrv.verifyAdmittedGrant(lk, ScopeBot, botDirAlt); status != http.StatusUnauthorized {
		t.Fatalf("verifyAdmittedGrant after Revoke = %d, want 401", status)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	sessKey := credKey(botDirAlt, credID) + "\x00sess-ended"
	relaySrv.sessions.Set(sessKey, endedSessionSentinel)
	relaySrv.sessions.SetIf(sessKey, "resurrected", func() bool { return canceledCtx.Err() == nil })
	if got, ok := relaySrv.sessions.Peek(sessKey); !ok || got != endedSessionSentinel {
		t.Fatalf("canceled context must not overwrite endedSessionSentinel, got (%q, %v)", got, ok)
	}
}

func TestKeystoreUnreadableDeleteForceDeleteAndReplaceOptions(t *testing.T) {
	dataDir := t.TempDir()
	botDir := filepath.Join(t.TempDir(), "bot-h1")
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	store := NewCredentialStore(dataDir, newTestSealer())
	const toolURL = "https://mcp.h1.test/v1"
	if err := store.PutHeaders(botDir, "good_slot", toolURL, map[string]string{"X-Key": "ok"}); err != nil {
		t.Fatalf("PutHeaders good: %v", err)
	}
	credPath, err := store.CredentialsPath(botDir)
	if err != nil {
		t.Fatalf("CredentialsPath: %v", err)
	}
	raw, err := os.ReadFile(credPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	creds := doc["credentials"].(map[string]any)
	creds["bad_cipher"] = "sealed:" + base64.StdEncoding.EncodeToString([]byte("corrupt-bytes"))
	creds["unparsed_slot"] = map[string]any{"legacy": 1}
	creds["oauth_corrupt"] = "sealed:" + base64.StdEncoding.EncodeToString([]byte("corrupt-oauth"))
	updated, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(credPath, append(updated, '\n'), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := store.Delete(botDir, "bad_cipher"); !errors.Is(err, ErrCredentialUnreadable) {
		t.Fatalf("Delete(bad_cipher) = %v, want ErrCredentialUnreadable", err)
	}
	if err := store.Delete(botDir, "unparsed_slot"); !errors.Is(err, ErrCredentialUnreadable) {
		t.Fatalf("Delete(unparsed_slot) = %v, want ErrCredentialUnreadable", err)
	}
	if has, _ := store.Has(botDir, "bad_cipher"); !has {
		t.Fatal("normal Delete must preserve unreadable slot untouched on disk")
	}
	if has, _ := store.Has(botDir, "unparsed_slot"); !has {
		t.Fatal("normal Delete must preserve unparsed slot untouched on disk")
	}

	lockedStore := NewCredentialStore(dataDir, disabledSealer{})
	if err := lockedStore.Delete(botDir, "good_slot"); !errors.Is(err, ErrCredentialUnreadable) || !errors.Is(err, ErrKeystoreUnavailable) {
		t.Fatalf("locked-keychain Delete(good_slot) = %v, want ErrCredentialUnreadable + ErrKeystoreUnavailable", err)
	}
	if has, _ := store.Has(botDir, "good_slot"); !has {
		t.Fatal("locked-keychain Delete must never drop valid slot")
	}

	if err := store.PutHeadersWithOptions(botDir, "good_slot", toolURL, map[string]string{"X-Key": "clobber"}, CredentialWriteOptions{
		ReplaceUnreadable: true,
	}); !errors.Is(err, ErrCredentialRaced) {
		t.Fatalf("ReplaceUnreadable over readable slot must return ErrCredentialRaced, got %v", err)
	}
	if err := store.PutHeadersWithOptions(botDir, "bad_cipher", toolURL, map[string]string{"X-Key": "recovered"}, CredentialWriteOptions{
		ReplaceUnreadable: true,
	}); err != nil {
		t.Fatalf("PutHeadersWithOptions(ReplaceUnreadable) failed: %v", err)
	}
	if got, err := store.GetHeaders(botDir, "bad_cipher", toolURL); err != nil || got.Headers["X-Key"] != "recovered" {
		t.Fatalf("recovered slot mismatch: (%+v, %v)", got, err)
	}

	var sawCurrent *OAuthEntry
	if _, err := store.CommitOAuthWithOptions(botDir, "oauth_corrupt", CommitOAuthOptions{ReplaceUnreadable: true},
		func(cur *OAuthEntry) (*OAuthEntry, bool, error) {
			sawCurrent = cur
			return &OAuthEntry{
				URL:    toolURL,
				Grant:  2,
				Record: OAuthRecord{Resource: toolURL, Tokens: &OAuthTokens{AccessToken: "fresh-tok"}},
			}, true, nil
		}); err != nil {
		t.Fatalf("CommitOAuthWithOptions(ReplaceUnreadable) failed: %v", err)
	}
	if sawCurrent != nil {
		t.Fatalf("ReplaceUnreadable callback must observe nil current, got %+v", sawCurrent)
	}
	if got, err := store.GetOAuth(botDir, "oauth_corrupt", toolURL); err != nil || got.Record.Tokens.AccessToken != "fresh-tok" {
		t.Fatalf("recovered OAuth slot mismatch: (%+v, %v)", got, err)
	}

	if err := store.ForceDelete(botDir, "unparsed_slot"); err != nil {
		t.Fatalf("ForceDelete(unparsed_slot): %v", err)
	}
	if has, _ := store.Has(botDir, "unparsed_slot"); has {
		t.Fatal("ForceDelete must remove unparsed slot")
	}
}

func TestCodexTOMLInlineTableAndDottedServerNames(t *testing.T) {
	toml := strings.Join([]string{
		"[mcp_servers]",
		`mytool = { command = "npx", args = ["-y", "pkg"] }`,
		`"acme.tool" = { command = "uvx", args = ["acme"] }`,
		`urlonly = { url = "https://example.test", env = { command = "ignored" } }`,
	}, "\n")
	own := ReadCodexConfigTOMLOwnership(toml)
	if !own.CommandNames["mytool"] || !own.CommandNames["acme.tool"] || own.CommandNames["urlonly"] {
		t.Fatalf("inline table ownership mismatch: %+v", own)
	}

	specs := []adapters.MCPServerSpec{
		{Name: "acme.tool", URL: "http://127.0.0.1:9999/bot-tools/cred12345678/mcp"},
		{Name: "acme", URL: "http://127.0.0.1:9999/bot-tools/cred87654321/mcp"},
	}
	threadCfg, _ := BuildCodexThreadConfig(specs, nil)
	configRead := map[string]any{
		"config": map[string]any{
			"mcp_servers": map[string]any{
				"acme.tool": map[string]any{"command": "npx"},
			},
		},
	}
	cleaned, stripped := StripCodexMcpConflicts(configRead, threadCfg)
	if len(stripped) != 1 || stripped[0] != "acme.tool" {
		t.Fatalf("StripCodexMcpConflicts dotted failed: stripped=%v", stripped)
	}
	if _, present := cleaned["mcp_servers.acme.tool.url"]; present {
		t.Fatalf("dotted conflicting server still present: %+v", cleaned)
	}
	if _, keepAcme := cleaned["mcp_servers.acme.url"]; !keepAcme {
		t.Fatalf("sibling server acme should remain intact: %+v", cleaned)
	}

	refused := CodexRefusedServerName(errors.New("url is not supported for stdio in `mcp_servers.acme.tool`"), threadCfg)
	if refused != "acme.tool" {
		t.Fatalf("CodexRefusedServerName dotted = %q, want acme.tool", refused)
	}

	onlyAcmeStripped := withoutCodexServers(threadCfg, []string{"acme"})
	if _, kept := onlyAcmeStripped["mcp_servers.acme.tool.url"]; !kept {
		t.Fatalf("stripping acme must not strip acme.tool: %+v", onlyAcmeStripped)
	}
}

func TestTruncateUTF8Bytes(t *testing.T) {
	if got := truncateUTF8Bytes("hello", 0); got != "" {
		t.Fatalf("maxBytes=0: got %q, want empty", got)
	}
	if got := truncateUTF8Bytes("hello", -3); got != "" {
		t.Fatalf("maxBytes=-3: got %q, want empty", got)
	}
	s := "aé中😀z"
	for limit := 0; limit <= len(s)+2; limit++ {
		got := truncateUTF8Bytes(s, limit)
		if !utf8.ValidString(got) || len(got) > limit || !strings.HasPrefix(s, got) {
			t.Fatalf("limit=%d: got %q (len=%d, valid=%v)", limit, got, len(got), utf8.ValidString(got))
		}
	}
}

func TestBotToolRelayMountADEHandler(t *testing.T) {
	r := NewBotToolRelay(RelayConfig{})
	defer func() { _ = r.Close() }()

	if r.Listening() {
		t.Fatal("fresh relay must remain idle until EnsureListening or Grant")
	}

	var calls int
	r.SetADEHandler(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	if r.Listening() {
		t.Fatal("SetADEHandler alone must not eagerly bind a listener")
	}

	origin, err := r.EnsureListening()
	if err != nil || !strings.HasPrefix(origin, "http://127.0.0.1:") {
		t.Fatalf("EnsureListening = (%q, %v)", origin, err)
	}

	client := &http.Client{}
	req, _ := http.NewRequest(http.MethodPost, origin+"/ade/mcp", strings.NewReader(`{"jsonrpc":"2.0"}`))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /ade/mcp: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || calls != 1 {
		t.Fatalf("POST /ade/mcp status=%d calls=%d, want 200 and 1", resp.StatusCode, calls)
	}

	originReq, _ := http.NewRequest(http.MethodPost, origin+"/ade/mcp", strings.NewReader(`{}`))
	originReq.Header.Set("Origin", "https://evil.example")
	originResp, err := client.Do(originReq)
	if err != nil {
		t.Fatalf("POST /ade/mcp with Origin: %v", err)
	}
	_ = originResp.Body.Close()
	if originResp.StatusCode != http.StatusForbidden || calls != 1 {
		t.Fatalf("Origin request must be rejected 403 before ADE handler, got status=%d calls=%d", originResp.StatusCode, calls)
	}

	hostReq, _ := http.NewRequest(http.MethodPost, origin+"/ade/mcp", strings.NewReader(`{}`))
	hostReq.Host = "evil.example:9999"
	hostResp, err := client.Do(hostReq)
	if err != nil {
		t.Fatalf("POST /ade/mcp with bad Host: %v", err)
	}
	_ = hostResp.Body.Close()
	if hostResp.StatusCode != http.StatusForbidden || calls != 1 {
		t.Fatalf("non-loopback Host must be rejected 403 before ADE handler, got status=%d calls=%d", hostResp.StatusCode, calls)
	}
}

func TestBotToolRelayPersistsGrantHashesAcrossRestart(t *testing.T) {
	dataDir := t.TempDir()
	storePath := filepath.Join(dataDir, "run", "bot-relay-grants.json")

	r1 := NewBotToolRelay(RelayConfig{GrantStorePath: storePath})
	grant, err := r1.Grant("bot-plugin:bot-1", RelayFolders{Host: dataDir}, GrantOptions{})
	if err != nil {
		t.Fatalf("r1.Grant: %v", err)
	}
	if err := r1.Close(); err != nil {
		t.Fatalf("r1.Close: %v", err)
	}

	var gotProcID, gotFolder string
	r2 := NewBotToolRelay(RelayConfig{
		GrantStorePath: storePath,
		ProcessHandler: func(_ context.Context, w http.ResponseWriter, _ *http.Request, folder, processID string, _ []byte, _ bool) error {
			gotFolder = folder
			gotProcID = processID
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
			return nil
		},
	})
	defer func() { _ = r2.Close() }()
	if !r2.HasActiveGrants() {
		t.Fatal("expected r2 to hydrate persisted grant hashes on startup")
	}
	origin2, err := r2.EnsureListening()
	if err != nil {
		t.Fatalf("r2.EnsureListening: %v", err)
	}

	reqURL := RelayProcessURL(origin2, "botplug_demo", false)
	req, _ := http.NewRequest(http.MethodPost, reqURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+grant.Token)
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatalf("POST after restart: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || gotProcID != "botplug_demo" || gotFolder == "" {
		t.Fatalf("post-restart process call = (status=%d proc=%q folder=%q)", resp.StatusCode, gotProcID, gotFolder)
	}

	r2.Revoke("bot-plugin:bot-1")
	req2, _ := http.NewRequest(http.MethodPost, reqURL, strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	req2.Header.Set("Authorization", "Bearer "+grant.Token)
	resp2, err := (&http.Client{}).Do(req2)
	if err != nil {
		t.Fatalf("POST after revoke: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", resp2.StatusCode)
	}
}
