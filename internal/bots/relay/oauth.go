package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// OAuthRefreshLead proactively refreshes OAuth tokens 60s before expiry.
	OAuthRefreshLead = 60 * time.Second
	// OAuthRefreshTimeout bounds one upstream OAuth token-refresh exchange.
	OAuthRefreshTimeout = 15 * time.Second
)

// OAuthGrantResult carries a usable access token and its sign-in grant generation.
type OAuthGrantResult struct {
	Token string
	Grant int
}

// OAuthRefreshResult is returned by an OAuthRefresher call.
type OAuthRefreshResult struct {
	Tokens OAuthTokens
	Lost   string
}

// OAuthRefresher performs one OAuth 2.1 refresh-token exchange against the
// authorization server for entry.
type OAuthRefresher func(ctx context.Context, entry OAuthEntry) (OAuthRefreshResult, error)

type refreshFlight struct {
	done    chan struct{}
	err     error
	baseRev int
}

// OAuthManager coordinates singleflight OAuth 2.1 token refreshes backed by
// CredentialStore so rotated refresh tokens are never spent concurrently.
type OAuthManager struct {
	store     *CredentialStore
	refresher OAuthRefresher
	nowFn     func() time.Time

	mu       sync.Mutex
	inflight map[string]*refreshFlight
}

// NewOAuthManager creates an OAuthManager using store and optional refresher/clock.
func NewOAuthManager(store *CredentialStore, refresher OAuthRefresher, nowFn func() time.Time) *OAuthManager {
	if refresher == nil {
		refresher = DefaultOAuthRefresher
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &OAuthManager{
		store:     store,
		refresher: refresher,
		nowFn:     nowFn,
		inflight:  make(map[string]*refreshFlight),
	}
}

// AccessToken returns a valid bearer token for (botDir, credentialID), running a
// singleflight refresh when the stored token expires within OAuthRefreshLead.
func (m *OAuthManager) AccessToken(ctx context.Context, botDir, credID, expectedURL string) (*OAuthGrantResult, error) {
	entry, err := m.store.GetOAuth(botDir, credID, expectedURL)
	if err != nil {
		return nil, err
	}
	if entry.Record.Tokens == nil || entry.Record.Tokens.AccessToken == "" {
		return nil, nil
	}
	if m.isExpiring(entry.Record, OAuthRefreshLead) && entry.Record.Tokens.RefreshToken != "" {
		if err := m.waitSharedRefresh(ctx, botDir, credID, expectedURL, entry.Revision); err != nil {
			return nil, err
		}
		updated, err := m.store.GetOAuth(botDir, credID, expectedURL)
		if err != nil {
			return nil, err
		}
		return m.usableGrant(updated), nil
	}
	return m.usableGrant(entry), nil
}

// RefreshAfter401 performs one singleflight refresh after upstream rejected
// rejectedBearer with HTTP 401. Concurrent callers refused with the same token
// share one refresh; callers arriving after completion reuse the rotated token.
func (m *OAuthManager) RefreshAfter401(
	ctx context.Context,
	botDir, credID, expectedURL, rejectedBearer string,
) (*OAuthGrantResult, error) {
	entry, err := m.store.GetOAuth(botDir, credID, expectedURL)
	if err != nil {
		return nil, err
	}
	if entry.Record.Tokens == nil || entry.Record.Tokens.AccessToken == "" {
		return nil, nil
	}
	if entry.Record.Tokens.AccessToken != rejectedBearer {
		return &OAuthGrantResult{
			Token: entry.Record.Tokens.AccessToken,
			Grant: entry.Grant,
		}, nil
	}
	if entry.Record.Tokens.RefreshToken == "" {
		_ = m.loseGrant(botDir, credID, func(cur *OAuthEntry) bool {
			return cur.Revision == entry.Revision
		})
		return nil, nil
	}
	if err := m.waitSharedRefresh(ctx, botDir, credID, expectedURL, entry.Revision); err != nil {
		return nil, err
	}
	next, err := m.store.GetOAuth(botDir, credID, expectedURL)
	if err != nil {
		return nil, err
	}
	if next.Record.Tokens == nil || next.Record.Tokens.AccessToken == "" || next.Record.Tokens.AccessToken == rejectedBearer {
		return nil, nil
	}
	return &OAuthGrantResult{
		Token: next.Record.Tokens.AccessToken,
		Grant: next.Grant,
	}, nil
}

// EndRefusedSignIn clears stored tokens and marks the OAuth sign-in lost when
// upstream still rejects refusedBearer right after a refresh.
func (m *OAuthManager) EndRefusedSignIn(botDir, credID, refusedBearer string) error {
	return m.loseGrant(botDir, credID, func(cur *OAuthEntry) bool {
		return cur.Record.Tokens != nil && cur.Record.Tokens.AccessToken == refusedBearer
	})
}

// IsSignedIn reports whether (botDir, credentialID) currently holds a non-expired
// or refreshable OAuth token.
func (m *OAuthManager) IsSignedIn(botDir, credID, expectedURL string) bool {
	entry, err := m.store.GetOAuth(botDir, credID, expectedURL)
	if err != nil || entry.Record.Tokens == nil || entry.Record.Tokens.AccessToken == "" {
		return false
	}
	if entry.Record.Tokens.RefreshToken == "" && m.isExpiring(entry.Record, 0) {
		return false
	}
	return true
}

func (m *OAuthManager) isExpiring(rec OAuthRecord, lead time.Duration) bool {
	if rec.Tokens == nil || rec.Tokens.ExpiresIn <= 0 || rec.ObtainedAt <= 0 {
		return false
	}
	expiresAt := time.Unix(rec.ObtainedAt, 0).Add(time.Duration(rec.Tokens.ExpiresIn) * time.Second)
	return !m.nowFn().Add(lead).Before(expiresAt)
}

func (m *OAuthManager) usableGrant(entry *OAuthEntry) *OAuthGrantResult {
	if entry == nil || entry.Record.Tokens == nil || entry.Record.Tokens.AccessToken == "" {
		return nil
	}
	if m.isExpiring(entry.Record, 0) {
		return nil
	}
	return &OAuthGrantResult{
		Token: entry.Record.Tokens.AccessToken,
		Grant: entry.Grant,
	}
}

func (m *OAuthManager) waitSharedRefresh(ctx context.Context, botDir, credID, expectedURL string, baseRev int) error {
	absDir, err := normalizeBotDir(botDir)
	if err != nil {
		return err
	}
	key := canonicalBotDirKey(absDir) + "\x00" + credID

	for {
		m.mu.Lock()
		flight := m.inflight[key]
		if flight != nil && flight.baseRev < baseRev {
			m.mu.Unlock()
			select {
			case <-flight.done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if flight == nil {
			flight = &refreshFlight{done: make(chan struct{}), baseRev: baseRev}
			m.inflight[key] = flight
			go func(f *refreshFlight) {
				defer func() {
					m.mu.Lock()
					if m.inflight[key] == f {
						delete(m.inflight, key)
					}
					m.mu.Unlock()
					close(f.done)
				}()
				rCtx, cancel := context.WithTimeout(context.Background(), OAuthRefreshTimeout)
				defer cancel()
				f.err = m.refreshOnce(rCtx, absDir, credID, expectedURL, baseRev)
			}(flight)
		}
		m.mu.Unlock()

		select {
		case <-flight.done:
			return flight.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (m *OAuthManager) refreshOnce(ctx context.Context, absDir, credID, expectedURL string, expectedRev int) error {
	entry, err := m.store.GetOAuth(absDir, credID, expectedURL)
	if err != nil {
		return err
	}
	if expectedRev > 0 && entry.Revision != expectedRev {
		return nil
	}
	if entry.Record.Tokens == nil || entry.Record.Tokens.RefreshToken == "" {
		return nil
	}
	res, err := m.refresher(ctx, *entry)
	if err != nil {
		return nil
	}
	if res.Lost == "grant" || res.Lost == "client" {
		_, _ = m.store.CommitOAuth(absDir, credID, false, func(cur *OAuthEntry) (*OAuthEntry, bool, error) {
			if cur == nil || cur.Revision != entry.Revision {
				return cur, false, nil
			}
			next := *cur
			next.Record.Tokens = nil
			next.Record.ObtainedAt = 0
			if res.Lost == "client" {
				next.Record.Client = nil
			}
			next.Record.Lost = res.Lost
			return &next, true, nil
		})
		return nil
	}
	if res.Tokens.AccessToken == "" {
		return nil
	}
	_, commitErr := m.store.CommitOAuth(absDir, credID, false, func(cur *OAuthEntry) (*OAuthEntry, bool, error) {
		if cur == nil || cur.Revision != entry.Revision || cur.URL != entry.URL {
			return cur, false, nil
		}
		next := *cur
		toks := res.Tokens
		if toks.RefreshToken == "" && cur.Record.Tokens != nil {
			toks.RefreshToken = cur.Record.Tokens.RefreshToken
		}
		next.Record.Tokens = &toks
		next.Record.ObtainedAt = m.nowFn().Unix()
		next.Record.Lost = ""
		next.Record.Problem = ""
		return &next, true, nil
	})
	return commitErr
}

func (m *OAuthManager) loseGrant(botDir, credID string, stands func(*OAuthEntry) bool) error {
	_, err := m.store.CommitOAuth(botDir, credID, false, func(cur *OAuthEntry) (*OAuthEntry, bool, error) {
		if cur == nil || !stands(cur) {
			return cur, false, nil
		}
		next := *cur
		next.Record.Tokens = nil
		next.Record.ObtainedAt = 0
		next.Record.Lost = "grant"
		return &next, true, nil
	})
	return err
}

// DefaultOAuthRefresher executes a standard OAuth 2.1 refresh_token POST without
// following redirects so client secrets and refresh tokens never leak.
func DefaultOAuthRefresher(ctx context.Context, entry OAuthEntry) (OAuthRefreshResult, error) {
	endpoint := strings.TrimSpace(entry.Record.TokenEndpoint)
	if endpoint == "" {
		return OAuthRefreshResult{}, errors.New("bots/relay: oauth token_endpoint is not configured")
	}
	if entry.Record.Tokens == nil || entry.Record.Tokens.RefreshToken == "" {
		return OAuthRefreshResult{}, errors.New("bots/relay: oauth refresh_token missing")
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", entry.Record.Tokens.RefreshToken)
	if entry.Record.Client != nil {
		if entry.Record.Client.ClientID != "" {
			form.Set("client_id", entry.Record.Client.ClientID)
		}
		if entry.Record.Client.ClientSecret != "" {
			form.Set("client_secret", entry.Record.Client.ClientSecret)
		}
	}
	if entry.Record.Resource != "" {
		form.Set("resource", entry.Record.Resource)
	}
	if entry.Record.Scope != "" {
		form.Set("scope", entry.Record.Scope)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return OAuthRefreshResult{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return OAuthRefreshResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return OAuthRefreshResult{}, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return OAuthRefreshResult{}, errors.New("bots/relay: oauth token endpoint redirected")
	}
	if resp.StatusCode >= 400 {
		var errDoc struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errDoc) == nil {
			switch errDoc.Error {
			case "invalid_grant":
				return OAuthRefreshResult{Lost: "grant"}, nil
			case "invalid_client", "unauthorized_client":
				return OAuthRefreshResult{Lost: "client"}, nil
			}
		}
		return OAuthRefreshResult{}, fmt.Errorf("bots/relay: oauth refresh status %d", resp.StatusCode)
	}
	var toks OAuthTokens
	if err := json.Unmarshal(raw, &toks); err != nil || toks.AccessToken == "" {
		return OAuthRefreshResult{}, errors.New("bots/relay: invalid oauth refresh response")
	}
	return OAuthRefreshResult{Tokens: toks}, nil
}
