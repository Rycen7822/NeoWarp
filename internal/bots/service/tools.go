package service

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
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	botToolsFileName     = "tools.json"
	oauthSessionTimeout  = 5 * time.Minute
	oauthHTTPTimeout     = 15 * time.Second
	maxBotToolsPerBot    = 64
	defaultAuthHeaderKey = "Authorization"
)

type botToolsDocument struct {
	Servers []botToolEntry `json:"servers"`
}

type botToolEntry struct {
	Name       string            `json:"name"`
	Kind       string            `json:"kind,omitempty"`
	URL        string            `json:"url,omitempty"`
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Credential string            `json:"credential,omitempty"`
	AuthMode   string            `json:"auth_mode,omitempty"`
	AuthHeader string            `json:"auth_header,omitempty"`
}

func (s *Service) ListTools(ctx context.Context, botID string) (rpcv1.BotToolsListResult, error) {
	if strings.TrimSpace(botID) == "" {
		return rpcv1.BotToolsListResult{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(botID))
	if err != nil {
		return rpcv1.BotToolsListResult{}, err
	}
	s.toolsMu.Lock()
	doc, err := readBotToolsDocument(bot.Folder)
	s.toolsMu.Unlock()
	if err != nil {
		return rpcv1.BotToolsListResult{}, err
	}
	out := make([]rpcv1.BotToolRecord, 0, len(doc.Servers))
	for _, entry := range doc.Servers {
		out = append(out, s.toolRecordFromEntry(bot.Folder, entry))
	}
	return rpcv1.BotToolsListResult{Tools: out}, nil
}

func (s *Service) UpsertTool(ctx context.Context, params rpcv1.BotToolUpsertParams) (rpcv1.BotToolRecord, error) {
	if strings.TrimSpace(params.BotID) == "" {
		return rpcv1.BotToolRecord{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	name := strings.TrimSpace(params.Name)
	if name == "" || len(name) > 80 || strings.ContainsAny(name, "\r\n\x00") {
		return rpcv1.BotToolRecord{}, fmt.Errorf("%w: valid tool name is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return rpcv1.BotToolRecord{}, err
	}
	if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
		return rpcv1.BotToolRecord{}, err
	}

	kind := strings.ToLower(strings.TrimSpace(params.Kind))
	if kind == "" {
		if strings.TrimSpace(params.Command) != "" {
			kind = "stdio"
		} else {
			kind = "http"
		}
	}
	if kind != "stdio" && kind != "http" {
		return rpcv1.BotToolRecord{}, fmt.Errorf("%w: kind must be stdio or http", ErrInvalidArgument)
	}

	var nextEntry botToolEntry
	nextEntry.Name = name
	nextEntry.Kind = kind

	switch kind {
	case "stdio":
		cmd := strings.TrimSpace(params.Command)
		if cmd == "" {
			return rpcv1.BotToolRecord{}, fmt.Errorf("%w: command is required for stdio tool", ErrInvalidArgument)
		}
		nextEntry.Command = cmd
		for _, arg := range params.Args {
			if a := strings.TrimSpace(arg); a != "" {
				nextEntry.Args = append(nextEntry.Args, a)
			}
		}
		if len(params.Env) > 0 {
			nextEntry.Env = make(map[string]string, len(params.Env))
			for k, v := range params.Env {
				if ck := strings.TrimSpace(k); ck != "" {
					nextEntry.Env[ck] = v
				}
			}
		}
	case "http":
		rawURL := strings.TrimSpace(params.URL)
		parsed, err := url.Parse(rawURL)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
			return rpcv1.BotToolRecord{}, fmt.Errorf("%w: valid http(s) URL is required", ErrInvalidArgument)
		}
		if parsed.User != nil {
			return rpcv1.BotToolRecord{}, fmt.Errorf("%w: credentials in URL are forbidden", ErrInvalidArgument)
		}
		nextEntry.URL = rawURL
		authMode := strings.ToLower(strings.TrimSpace(params.AuthMode))
		if authMode == "" {
			if strings.TrimSpace(params.APIKey) != "" {
				authMode = "bearer"
			} else {
				authMode = "none"
			}
		}
		if authMode != "none" && authMode != "bearer" && authMode != "oauth" {
			return rpcv1.BotToolRecord{}, fmt.Errorf("%w: invalid auth_mode %q", ErrInvalidArgument, params.AuthMode)
		}
		nextEntry.AuthMode = authMode
		if authMode == "bearer" {
			hdr := strings.TrimSpace(params.AuthHeader)
			if hdr == "" {
				hdr = defaultAuthHeaderKey
			}
			nextEntry.AuthHeader = hdr
		}
	}

	s.toolsMu.Lock()
	defer s.toolsMu.Unlock()

	doc, err := readBotToolsDocument(bot.Folder)
	if err != nil {
		return rpcv1.BotToolRecord{}, err
	}

	existingIdx := -1
	var prevEntry botToolEntry
	for i, srv := range doc.Servers {
		if strings.EqualFold(srv.Name, name) {
			existingIdx = i
			prevEntry = srv
			break
		}
	}
	if existingIdx < 0 && len(doc.Servers) >= maxBotToolsPerBot {
		return rpcv1.BotToolRecord{}, fmt.Errorf("%w: maximum tools limit reached", ErrOperationConflict)
	}

	var dropCredID string
	if kind == "http" && (nextEntry.AuthMode == "bearer" || nextEntry.AuthMode == "oauth") {
		credID := prevEntry.Credential
		if credID == "" || prevEntry.URL != nextEntry.URL || prevEntry.AuthMode != nextEntry.AuthMode {
			if prevEntry.Credential != "" {
				dropCredID = prevEntry.Credential
			}
			credID, err = relay.NewCredentialID()
			if err != nil {
				return rpcv1.BotToolRecord{}, err
			}
		}
		nextEntry.Credential = credID
		switch nextEntry.AuthMode {
		case "bearer":
			keyVal := strings.TrimSpace(params.APIKey)
			if keyVal == "" && prevEntry.Credential == credID {
				if existing, _ := s.credStore.GetHeaders(bot.Folder, credID, nextEntry.URL); existing == nil {
					return rpcv1.BotToolRecord{}, fmt.Errorf("%w: api_key is required for bearer auth", ErrInvalidArgument)
				}
			} else {
				if keyVal == "" {
					return rpcv1.BotToolRecord{}, fmt.Errorf("%w: api_key is required for bearer auth", ErrInvalidArgument)
				}
				hdrName := nextEntry.AuthHeader
				hdrVal := keyVal
				if strings.EqualFold(hdrName, defaultAuthHeaderKey) &&
					!strings.HasPrefix(strings.ToLower(keyVal), "bearer ") {
					hdrVal = "Bearer " + keyVal
				}
				if err := s.credStore.PutHeaders(bot.Folder, credID, nextEntry.URL, map[string]string{
					hdrName: hdrVal,
				}); err != nil {
					return rpcv1.BotToolRecord{}, err
				}
			}
		case "oauth":
			if _, err := s.credStore.CommitOAuth(bot.Folder, credID, false, func(cur *relay.OAuthEntry) (*relay.OAuthEntry, bool, error) {
				if cur != nil && cur.Record.Resource == nextEntry.URL {
					return cur, false, nil
				}
				return &relay.OAuthEntry{
					URL:    nextEntry.URL,
					Record: relay.OAuthRecord{Resource: nextEntry.URL},
				}, true, nil
			}); err != nil {
				return rpcv1.BotToolRecord{}, err
			}
		}
	} else if prevEntry.Credential != "" {
		dropCredID = prevEntry.Credential
	}

	if existingIdx >= 0 {
		doc.Servers[existingIdx] = nextEntry
	} else {
		doc.Servers = append(doc.Servers, nextEntry)
	}
	sort.Slice(doc.Servers, func(i, j int) bool {
		return strings.ToLower(doc.Servers[i].Name) < strings.ToLower(doc.Servers[j].Name)
	})
	if err := writeBotToolsDocument(bot.Folder, doc); err != nil {
		return rpcv1.BotToolRecord{}, err
	}
	if dropCredID != "" {
		_ = s.credStore.ForceDelete(bot.Folder, dropCredID)
	}
	return s.toolRecordFromEntry(bot.Folder, nextEntry), nil
}

func (s *Service) DeleteTool(ctx context.Context, params rpcv1.BotToolDeleteParams) (bool, error) {
	if strings.TrimSpace(params.BotID) == "" || strings.TrimSpace(params.Name) == "" {
		return false, fmt.Errorf("%w: bot_id and name are required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return false, err
	}
	if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
		return false, err
	}
	s.toolsMu.Lock()
	defer s.toolsMu.Unlock()

	doc, err := readBotToolsDocument(bot.Folder)
	if err != nil {
		return false, err
	}
	idx := -1
	var removed botToolEntry
	for i, srv := range doc.Servers {
		if strings.EqualFold(srv.Name, strings.TrimSpace(params.Name)) {
			idx = i
			removed = srv
			break
		}
	}
	if idx < 0 {
		return false, ErrNotFound
	}
	doc.Servers = append(doc.Servers[:idx], doc.Servers[idx+1:]...)
	if err := writeBotToolsDocument(bot.Folder, doc); err != nil {
		return false, err
	}
	if removed.Credential != "" {
		_ = s.credStore.ForceDelete(bot.Folder, removed.Credential)
	}
	return true, nil
}

// ResolveBotMCPServers resolves a bot's configured tools.json servers into
// adapter MCP specs, routing credentialed HTTP endpoints through BotToolRelay.
func (s *Service) ResolveBotMCPServers(ctx context.Context, botID, provider string) []adapters.MCPServerSpec {
	if s == nil || s.isSuspended() || strings.TrimSpace(botID) == "" {
		return nil
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(botID))
	if err != nil || bot.Paused || strings.TrimSpace(bot.Folder) == "" {
		return nil
	}
	s.toolsMu.Lock()
	doc, err := readBotToolsDocument(bot.Folder)
	s.toolsMu.Unlock()
	if err != nil || len(doc.Servers) == 0 {
		return nil
	}
	needsRelay := false
	for _, srv := range doc.Servers {
		if srv.Credential != "" && srv.URL != "" {
			needsRelay = true
			break
		}
	}
	var grant relay.GrantResult
	if needsRelay {
		grant, err = s.GrantRelay(bot.ID, relay.RelayFolders{Bot: bot.Folder}, relay.GrantOptions{})
		if err != nil {
			return nil
		}
	}
	isAgy := strings.EqualFold(strings.TrimSpace(provider), "agy") ||
		strings.EqualFold(strings.TrimSpace(provider), "antigravity")

	specs := make([]adapters.MCPServerSpec, 0, len(doc.Servers))
	for _, srv := range doc.Servers {
		if srv.Command != "" {
			specs = append(specs, adapters.MCPServerSpec{
				Name:    srv.Name,
				Command: srv.Command,
				Args:    append([]string(nil), srv.Args...),
				Env:     cloneStringMap(srv.Env),
			})
			continue
		}
		if srv.URL == "" {
			continue
		}
		if srv.Credential != "" && grant.Origin != "" {
			specs = append(specs, adapters.MCPServerSpec{
				Name: srv.Name,
				URL:  relay.RelayToolURL(grant.Origin, relay.ScopeBot, srv.Credential, isAgy),
				Headers: map[string]string{
					"Authorization": "Bearer " + grant.Token,
				},
			})
			continue
		}
		specs = append(specs, adapters.MCPServerSpec{
			Name: srv.Name,
			URL:  srv.URL,
		})
	}
	return specs
}

// StartToolOAuth discovers the MCP server's OAuth 2.1 authorization metadata,
// registers a loopback PKCE client, starts an ephemeral localhost callback
// listener, and returns the browser authorization URL.
func (s *Service) StartToolOAuth(ctx context.Context, params rpcv1.BotToolOAuthStartParams) (rpcv1.BotToolOAuthStartResult, error) {
	if strings.TrimSpace(params.BotID) == "" || strings.TrimSpace(params.Name) == "" {
		return rpcv1.BotToolOAuthStartResult{}, fmt.Errorf("%w: bot_id and name are required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return rpcv1.BotToolOAuthStartResult{}, err
	}
	s.toolsMu.Lock()
	doc, err := readBotToolsDocument(bot.Folder)
	s.toolsMu.Unlock()
	if err != nil {
		return rpcv1.BotToolOAuthStartResult{}, err
	}
	var target *botToolEntry
	for i := range doc.Servers {
		if strings.EqualFold(doc.Servers[i].Name, strings.TrimSpace(params.Name)) {
			target = &doc.Servers[i]
			break
		}
	}
	if target == nil {
		return rpcv1.BotToolOAuthStartResult{}, ErrNotFound
	}
	if target.URL == "" || target.Credential == "" || target.AuthMode != "oauth" {
		return rpcv1.BotToolOAuthStartResult{}, fmt.Errorf("%w: tool is not configured for OAuth", ErrInvalidArgument)
	}

	httpClient := &http.Client{Timeout: oauthHTTPTimeout}
	meta, err := discoverMCPOAuthMetadata(ctx, httpClient, target.URL)
	if err != nil {
		return rpcv1.BotToolOAuthStartResult{}, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return rpcv1.BotToolOAuthStartResult{}, err
	}
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	clientReg, err := registerLoopbackOAuthClient(ctx, httpClient, meta, redirectURI)
	if err != nil {
		_ = ln.Close()
		return rpcv1.BotToolOAuthStartResult{}, err
	}

	verifier, challenge := generatePKCE()
	state := randomOAuthToken(24)

	authParsed, err := url.Parse(meta.AuthorizationEndpoint)
	if err != nil {
		_ = ln.Close()
		return rpcv1.BotToolOAuthStartResult{}, err
	}
	q := authParsed.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientReg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("resource", target.URL)
	if meta.Scope != "" {
		q.Set("scope", meta.Scope)
	}
	authParsed.RawQuery = q.Encode()

	flowKey := bot.ID + ":" + target.Credential
	flowCtx, cancel := context.WithTimeout(context.Background(), oauthSessionTimeout)
	s.replacePendingOAuth(flowKey, cancel)

	credID := target.Credential
	toolURL := target.URL
	botFolder := bot.Folder
	mux := http.NewServeMux()
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			go func() {
				_ = srv.Shutdown(context.Background())
				cancel()
			}()
		}()
		gotState := r.URL.Query().Get("state")
		if gotState == "" || gotState != state {
			http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
			return
		}
		if errCode := r.URL.Query().Get("error"); errCode != "" {
			http.Error(w, "Authorization declined: "+errCode, http.StatusBadRequest)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "Missing authorization code", http.StatusBadRequest)
			return
		}
		tokens, exErr := exchangeOAuthCode(flowCtx, httpClient, meta.TokenEndpoint, clientReg, code, verifier, redirectURI, toolURL)
		if exErr != nil {
			http.Error(w, "Token exchange failed: "+exErr.Error(), http.StatusBadGateway)
			return
		}
		_, commitErr := s.credStore.CommitOAuth(botFolder, credID, false, func(cur *relay.OAuthEntry) (*relay.OAuthEntry, bool, error) {
			next := &relay.OAuthEntry{
				URL: toolURL,
				Record: relay.OAuthRecord{
					Resource:      toolURL,
					Issuer:        meta.Issuer,
					TokenEndpoint: meta.TokenEndpoint,
					Scope:         tokens.Scope,
					Client:        &clientReg,
					Tokens:        &tokens,
					ObtainedAt:    time.Now().Unix(),
				},
			}
			if cur != nil {
				next.Grant = cur.Grant + 1
				next.Revision = cur.Revision + 1
			} else {
				next.Grant = 1
				next.Revision = 1
			}
			return next, true, nil
		})
		if commitErr != nil {
			http.Error(w, "Saving credentials failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body><h3>NeoWarp OAuth connected.</h3><p>You can close this tab.</p></body></html>")
	})

	go func() {
		<-flowCtx.Done()
		_ = srv.Close()
		s.clearPendingOAuth(flowKey)
	}()
	go func() {
		_ = srv.Serve(ln)
	}()

	return rpcv1.BotToolOAuthStartResult{
		BotID:   bot.ID,
		Name:    target.Name,
		AuthURL: authParsed.String(),
	}, nil
}

func (s *Service) replacePendingOAuth(key string, cancel context.CancelFunc) {
	s.oauthMu.Lock()
	if prev, ok := s.oauthCancel[key]; ok {
		prev()
	}
	s.oauthCancel[key] = cancel
	s.oauthMu.Unlock()
}

func (s *Service) clearPendingOAuth(key string) {
	s.oauthMu.Lock()
	delete(s.oauthCancel, key)
	s.oauthMu.Unlock()
}

func (s *Service) cancelAllPendingOAuth() {
	s.oauthMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.oauthCancel))
	for k, fn := range s.oauthCancel {
		cancels = append(cancels, fn)
		delete(s.oauthCancel, k)
	}
	s.oauthMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (s *Service) toolRecordFromEntry(botFolder string, entry botToolEntry) rpcv1.BotToolRecord {
	kind := entry.Kind
	if kind == "" {
		if entry.Command != "" {
			kind = "stdio"
		} else {
			kind = "http"
		}
	}
	authMode := entry.AuthMode
	if authMode == "" && kind == "http" {
		authMode = "none"
	}
	rec := rpcv1.BotToolRecord{
		Name:       entry.Name,
		Kind:       kind,
		URL:        entry.URL,
		Command:    entry.Command,
		Args:       append([]string(nil), entry.Args...),
		Env:        cloneStringMap(entry.Env),
		AuthMode:   authMode,
		AuthHeader: entry.AuthHeader,
		Connected:  true,
	}
	if kind == "http" && entry.Credential != "" && s.credStore != nil {
		switch authMode {
		case "oauth":
			oEntry, err := s.credStore.GetOAuth(botFolder, entry.Credential, entry.URL)
			if err != nil || oEntry == nil || oEntry.Record.Tokens == nil || oEntry.Record.Tokens.AccessToken == "" {
				rec.Connected = false
				rec.NeedsSignIn = true
				if oEntry != nil && oEntry.Record.Lost != "" {
					rec.Problem = oEntry.Record.Lost
				}
			}
		case "bearer":
			hEntry, err := s.credStore.GetHeaders(botFolder, entry.Credential, entry.URL)
			if err != nil || hEntry == nil || len(hEntry.Headers) == 0 {
				rec.Connected = false
				rec.Problem = "missing credential"
			}
		}
	}
	return rec
}

func readBotToolsDocument(botFolder string) (botToolsDocument, error) {
	if strings.TrimSpace(botFolder) == "" {
		return botToolsDocument{}, nil
	}
	raw, err := os.ReadFile(filepath.Join(botFolder, botToolsFileName))
	if errors.Is(err, os.ErrNotExist) {
		return botToolsDocument{}, nil
	}
	if err != nil {
		return botToolsDocument{}, err
	}
	if err := home.ValidateToolsJSONNoSecrets(raw); err != nil {
		return botToolsDocument{}, err
	}
	var doc botToolsDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return botToolsDocument{}, err
	}
	return doc, nil
}

func writeBotToolsDocument(botFolder string, doc botToolsDocument) error {
	if doc.Servers == nil {
		doc.Servers = []botToolEntry{}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := home.ValidateToolsJSONNoSecrets(raw); err != nil {
		return err
	}
	return pathguard.WriteFileAtomic(filepath.Join(botFolder, botToolsFileName), raw, 0o600)
}

type discoveredOAuthMeta struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RegistrationEndpoint  string `json:"registration_endpoint"`
	Scope                 string `json:"-"`
}

func discoverMCPOAuthMetadata(ctx context.Context, client *http.Client, toolURL string) (discoveredOAuthMeta, error) {
	parsed, err := url.Parse(toolURL)
	if err != nil {
		return discoveredOAuthMeta{}, err
	}
	origin := parsed.Scheme + "://" + parsed.Host
	var authServers []string

	prmURL := origin + "/.well-known/oauth-protected-resource"
	if resp, err := httpGetJSON(ctx, client, prmURL); err == nil {
		var prm struct {
			AuthorizationServers []string `json:"authorization_servers"`
			ScopesSupported      []string `json:"scopes_supported"`
		}
		if json.Unmarshal(resp, &prm) == nil && len(prm.AuthorizationServers) > 0 {
			authServers = prm.AuthorizationServers
		}
	}
	if len(authServers) == 0 {
		authServers = []string{origin}
	}

	for _, issuer := range authServers {
		base := strings.TrimRight(issuer, "/")
		for _, suffix := range []string{"/.well-known/oauth-authorization-server", "/.well-known/openid-configuration"} {
			raw, err := httpGetJSON(ctx, client, base+suffix)
			if err != nil {
				continue
			}
			var meta discoveredOAuthMeta
			if json.Unmarshal(raw, &meta) == nil && meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" {
				if meta.Issuer == "" {
					meta.Issuer = base
				}
				return meta, nil
			}
		}
	}
	return discoveredOAuthMeta{}, fmt.Errorf("%w: OAuth metadata discovery failed for %s", ErrOperationConflict, toolURL)
}

func registerLoopbackOAuthClient(
	ctx context.Context,
	client *http.Client,
	meta discoveredOAuthMeta,
	redirectURI string,
) (relay.OAuthClient, error) {
	if meta.RegistrationEndpoint == "" {
		return relay.OAuthClient{}, fmt.Errorf("%w: server does not advertise dynamic OAuth client registration", ErrOperationConflict)
	}
	body, _ := json.Marshal(map[string]any{
		"client_name":                "NeoWarp",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, meta.RegistrationEndpoint, bytes.NewReader(body))
	if err != nil {
		return relay.OAuthClient{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return relay.OAuthClient{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return relay.OAuthClient{}, fmt.Errorf("OAuth client registration failed (%d)", resp.StatusCode)
	}
	var out relay.OAuthClient
	if err := json.Unmarshal(raw, &out); err != nil || out.ClientID == "" {
		return relay.OAuthClient{}, fmt.Errorf("invalid OAuth client registration response")
	}
	return out, nil
}

func exchangeOAuthCode(
	ctx context.Context,
	client *http.Client,
	tokenEndpoint string,
	reg relay.OAuthClient,
	code, verifier, redirectURI, resource string,
) (relay.OAuthTokens, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {reg.ClientID},
		"code_verifier": {verifier},
		"resource":      {resource},
	}
	if reg.ClientSecret != "" {
		form.Set("client_secret", reg.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return relay.OAuthTokens{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return relay.OAuthTokens{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return relay.OAuthTokens{}, fmt.Errorf("token endpoint returned %d", resp.StatusCode)
	}
	var tokens relay.OAuthTokens
	if err := json.Unmarshal(raw, &tokens); err != nil || tokens.AccessToken == "" {
		return relay.OAuthTokens{}, fmt.Errorf("invalid OAuth token response")
	}
	return tokens, nil
}

func httpGetJSON(ctx context.Context, client *http.Client, targetURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 128*1024))
}

func generatePKCE() (string, string) {
	verifier := randomOAuthToken(32)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

func randomOAuthToken(byteLen int) string {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
