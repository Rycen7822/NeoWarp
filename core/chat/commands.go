package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
)

const (
	commandCacheTTL      = 5 * time.Minute
	commandEmptyCacheTTL = 30 * time.Second
	commandProbeTimeout  = 15 * time.Second
)

type cmdCacheEntry struct {
	commands  []adapters.SlashCommand
	fromAgent bool
	expiresAt time.Time
}

type cmdInFlightCall struct {
	done      chan struct{}
	commands  []adapters.SlashCommand
	fromAgent bool
	err       error
}

type ListCommandsRequest struct {
	SessionID    string `json:"session_id,omitempty"`
	ProviderKind string `json:"provider_kind,omitempty"`
	WorkspaceDir string `json:"workspace_dir,omitempty"`
	WSLDistro    string `json:"wsl_distro,omitempty"`
	AccountKey   string `json:"account_key,omitempty"`
	Refresh      bool   `json:"refresh,omitempty"`
}

type ListCommandsResult struct {
	Commands  []adapters.SlashCommand `json:"commands"`
	FromAgent bool                    `json:"from_agent"`
	Cached    bool                    `json:"cached,omitempty"`
}

type CompactSessionRequest struct {
	SessionID    string `json:"session_id"`
	Instructions string `json:"instructions,omitempty"`
}

type CompactSessionResult struct {
	Supported      bool   `json:"supported"`
	Compacted      bool   `json:"compacted"`
	InProgress     bool   `json:"in_progress,omitempty"`
	FallbackPrompt bool   `json:"fallback_prompt,omitempty"`
	Detail         string `json:"detail,omitempty"`
}

func commandScopeCacheKey(providerKind, wslDistro, cwd, accountKey string) string {
	return CanonicalProvider(providerKind) + "\x00" +
		strings.TrimSpace(wslDistro) + "\x00" +
		strings.TrimSpace(cwd) + "\x00" +
		strings.TrimSpace(accountKey)
}

func (s *Service) resolveCommandScope(
	ctx context.Context,
	sessID, providerKind, cwd, wslDistro, accountKey string,
) (string, string, string, string) {
	sessID = strings.TrimSpace(sessID)
	providerKind = strings.ToLower(strings.TrimSpace(providerKind))
	cwd = strings.TrimSpace(cwd)
	wslDistro = strings.TrimSpace(wslDistro)
	accountKey = strings.TrimSpace(accountKey)

	if sessID != "" {
		if sess, err := s.journal.GetSession(ctx, sessID); err == nil {
			if providerKind == "" {
				providerKind = strings.ToLower(strings.TrimSpace(sess.ProviderKind))
			}
			if cwd == "" {
				cwd = strings.TrimSpace(sess.WorkspaceDir)
			}
			if wslDistro == "" {
				wslDistro = resolveWSLDistro(sess.EnvID, "")
			}
			if accountKey == "" {
				accountKey = strings.TrimSpace(sess.AccountHome)
			}
			if s.opts.ResolveSessionLaunch != nil {
				ov := s.opts.ResolveSessionLaunch(ctx, sess, CanonicalProvider(providerKind))
				if wslDistro == "" && strings.TrimSpace(ov.WSLDistro) != "" {
					wslDistro = strings.TrimSpace(ov.WSLDistro)
				}
				if strings.TrimSpace(ov.CWD) != "" {
					cwd = strings.TrimSpace(ov.CWD)
				}
				if accountKey == "" {
					accountKey = strings.TrimSpace(ov.AccountHome)
				}
			}
		}
	}
	if wslDistro != "" && cwd != "" && !strings.HasPrefix(cwd, "/") && cwd != "~" && !strings.HasPrefix(cwd, "~/") {
		cwd = ""
	}
	if cwd == "" && wslDistro == "" {
		cwd = strings.TrimSpace(s.opts.RepoRoot)
	}
	return providerKind, cwd, wslDistro, accountKey
}

func (s *Service) ensureCommandCacheTable(ctx context.Context) error {
	s.cmdCacheMu.Lock()
	if s.cmdSchemaReady || s.db == nil {
		s.cmdCacheMu.Unlock()
		return nil
	}
	s.cmdCacheMu.Unlock()
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS chat_command_cache (
			scope_key TEXT PRIMARY KEY,
			provider_kind TEXT NOT NULL DEFAULT '',
			wsl_distro TEXT NOT NULL DEFAULT '',
			account_key TEXT NOT NULL DEFAULT '',
			commands_json TEXT NOT NULL DEFAULT '',
			from_agent INTEGER NOT NULL DEFAULT 0 CHECK (from_agent IN (0, 1)),
			updated_at TEXT NOT NULL DEFAULT ''
		) WITHOUT ROWID;`); err != nil {
		return err
	}
	s.cmdCacheMu.Lock()
	s.cmdSchemaReady = true
	s.cmdCacheMu.Unlock()
	return nil
}

func (s *Service) persistScopeCommands(
	ctx context.Context,
	scopeKey, providerKind, wslDistro, accountKey string,
	cmds []adapters.SlashCommand,
	fromAgent bool,
) {
	if s == nil || s.db == nil || !fromAgent || len(cmds) == 0 || scopeKey == "" {
		return
	}
	if err := s.ensureCommandCacheTable(ctx); err != nil {
		return
	}
	raw, err := json.Marshal(cmds)
	if err != nil {
		return
	}
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO chat_command_cache (
			scope_key, provider_kind, wsl_distro, account_key, commands_json, from_agent, updated_at
		) VALUES (?, ?, ?, ?, ?, 1, ?)
		ON CONFLICT(scope_key) DO UPDATE SET
			provider_kind = excluded.provider_kind,
			wsl_distro = excluded.wsl_distro,
			account_key = excluded.account_key,
			commands_json = excluded.commands_json,
			from_agent = excluded.from_agent,
			updated_at = excluded.updated_at`,
		scopeKey, CanonicalProvider(providerKind), strings.TrimSpace(wslDistro),
		strings.TrimSpace(accountKey), string(raw), chatjournal.FormatTime(time.Now().UTC()),
	)
}

func (s *Service) loadPersistedCommands(
	ctx context.Context,
	scopeKey, providerKind, wslDistro, accountKey string,
) ([]adapters.SlashCommand, bool, bool) {
	if s == nil || s.db == nil || scopeKey == "" {
		return nil, false, false
	}
	rdb := s.readerDB
	if rdb == nil {
		rdb = s.db
	}
	var raw string
	var fromInt int
	err := rdb.QueryRowContext(ctx, `
		SELECT commands_json, from_agent FROM chat_command_cache WHERE scope_key = ?`, scopeKey,
	).Scan(&raw, &fromInt)
	if err != nil {
		err = rdb.QueryRowContext(ctx, `
			SELECT commands_json, from_agent FROM chat_command_cache
			WHERE provider_kind = ? AND wsl_distro = ? AND account_key = ?
			ORDER BY updated_at DESC LIMIT 1`,
			CanonicalProvider(providerKind), strings.TrimSpace(wslDistro), strings.TrimSpace(accountKey),
		).Scan(&raw, &fromInt)
	}
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil, false, false
	}
	var cmds []adapters.SlashCommand
	if json.Unmarshal([]byte(raw), &cmds) != nil || len(cmds) == 0 {
		return nil, false, false
	}
	return cmds, fromInt != 0, true
}

func (s *Service) ListCommands(ctx context.Context, req ListCommandsRequest) (ListCommandsResult, error) {
	sessID := strings.TrimSpace(req.SessionID)
	providerKind, cwd, wslDistro, accountKey := s.resolveCommandScope(
		ctx, sessID, req.ProviderKind, req.WorkspaceDir, req.WSLDistro, req.AccountKey,
	)
	if providerKind == "" {
		return ListCommandsResult{}, nil
	}

	scopeKey := commandScopeCacheKey(providerKind, wslDistro, cwd, accountKey)

	if sessID != "" {
		if !req.Refresh {
			s.liveMu.Lock()
			cached := slices.Clone(s.sessionCommands[sessID])
			s.liveMu.Unlock()
			if len(cached) > 0 {
				return ListCommandsResult{Commands: cached, FromAgent: true, Cached: true}, nil
			}
		}
		if live, _ := s.currentLiveSession(sessID); live != nil {
			if lister, ok := liveCapability[adapters.CommandLister](
				live, func(c agenthost.SessionCapabilities) bool { return c.CommandLister },
			); ok {
				listCtx, cancel := context.WithTimeout(ctx, commandProbeTimeout)
				cmds, err := lister.ListCommands(listCtx)
				cancel()
				if err == nil && len(cmds) > 0 {
					s.persistScopeCommands(ctx, scopeKey, providerKind, wslDistro, accountKey, cmds, true)
					s.storeSessionAndScopeCommands(sessID, scopeKey, cmds, true)
					return ListCommandsResult{Commands: cmds, FromAgent: true}, nil
				}
			}
		}
	}

	if !req.Refresh {
		if ent, ok := s.getCachedCommands(scopeKey); ok {
			return ListCommandsResult{Commands: ent.commands, FromAgent: ent.fromAgent, Cached: true}, nil
		}
		if cmds, fromAgent, ok := s.loadPersistedCommands(ctx, scopeKey, providerKind, wslDistro, accountKey); ok {
			s.storeSessionAndScopeCommands(sessID, scopeKey, cmds, fromAgent)
			return ListCommandsResult{Commands: cmds, FromAgent: fromAgent, Cached: true}, nil
		}
	}

	if CanonicalProvider(providerKind) == "antigravity" {
		if req.Refresh {
			if cmds, fromAgent, ok := s.loadPersistedCommands(ctx, scopeKey, providerKind, wslDistro, accountKey); ok {
				s.storeSessionAndScopeCommands(sessID, scopeKey, cmds, fromAgent)
				return ListCommandsResult{Commands: cmds, FromAgent: fromAgent, Cached: true}, nil
			}
		}
		return ListCommandsResult{}, nil
	}

	adp, err := s.resolveAdapter(providerKind)
	if err != nil {
		return ListCommandsResult{}, nil
	}
	prober, ok := adp.(adapters.CommandProber)
	if !ok {
		return ListCommandsResult{}, nil
	}

	cmds, fromAgent, err := s.probeCommandsSingleflight(ctx, scopeKey, prober, adapters.CommandScope{
		CWD:        cwd,
		WSLDistro:  wslDistro,
		AccountKey: accountKey,
	})
	if err != nil {
		return ListCommandsResult{}, nil
	}
	if fromAgent && len(cmds) > 0 {
		s.persistScopeCommands(ctx, scopeKey, providerKind, wslDistro, accountKey, cmds, true)
	}
	if sessID != "" && len(cmds) > 0 {
		s.liveMu.Lock()
		if len(s.sessionCommands[sessID]) == 0 {
			s.sessionCommands[sessID] = slices.Clone(cmds)
		}
		s.liveMu.Unlock()
	}
	return ListCommandsResult{Commands: cmds, FromAgent: fromAgent}, nil
}

func (s *Service) getCachedCommands(scopeKey string) (cmdCacheEntry, bool) {
	now := time.Now()
	s.cmdCacheMu.Lock()
	defer s.cmdCacheMu.Unlock()
	ent, ok := s.cmdCache[scopeKey]
	if !ok || now.After(ent.expiresAt) {
		return cmdCacheEntry{}, false
	}
	return cmdCacheEntry{
		commands:  slices.Clone(ent.commands),
		fromAgent: ent.fromAgent,
		expiresAt: ent.expiresAt,
	}, true
}

func (s *Service) storeSessionAndScopeCommands(
	sessID, scopeKey string,
	cmds []adapters.SlashCommand,
	fromAgent bool,
) {
	cloned := slices.Clone(cmds)
	if sessID != "" {
		s.liveMu.Lock()
		s.sessionCommands[sessID] = cloned
		s.liveMu.Unlock()
	}
	if scopeKey != "" {
		ttl := commandCacheTTL
		if len(cloned) == 0 {
			ttl = commandEmptyCacheTTL
		}
		s.cmdCacheMu.Lock()
		s.cmdCache[scopeKey] = &cmdCacheEntry{
			commands:  slices.Clone(cloned),
			fromAgent: fromAgent,
			expiresAt: time.Now().Add(ttl),
		}
		s.cmdCacheMu.Unlock()
	}
}

func (s *Service) probeCommandsSingleflight(
	ctx context.Context,
	scopeKey string,
	prober adapters.CommandProber,
	scope adapters.CommandScope,
) ([]adapters.SlashCommand, bool, error) {
	s.cmdCacheMu.Lock()
	if call, ok := s.cmdInFlight[scopeKey]; ok {
		s.cmdCacheMu.Unlock()
		select {
		case <-call.done:
			return slices.Clone(call.commands), call.fromAgent, call.err
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	call := &cmdInFlightCall{done: make(chan struct{})}
	s.cmdInFlight[scopeKey] = call
	s.cmdCacheMu.Unlock()

	go func() {
		defer close(call.done)
		baseCtx := s.liveCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		pCtx, cancel := context.WithTimeout(baseCtx, commandProbeTimeout)
		defer cancel()
		cmds, err := prober.ProbeCommands(pCtx, scope)
		fromAgent := err == nil
		ttl := commandCacheTTL
		if err != nil || len(cmds) == 0 {
			ttl = commandEmptyCacheTTL
		}
		s.cmdCacheMu.Lock()
		call.commands = slices.Clone(cmds)
		call.fromAgent = fromAgent
		call.err = err
		s.cmdCache[scopeKey] = &cmdCacheEntry{
			commands:  slices.Clone(cmds),
			fromAgent: fromAgent,
			expiresAt: time.Now().Add(ttl),
		}
		delete(s.cmdInFlight, scopeKey)
		s.cmdCacheMu.Unlock()
	}()

	select {
	case <-call.done:
		return slices.Clone(call.commands), call.fromAgent, call.err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

func (s *Service) handleLiveCommandsEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	cmds []adapters.SlashCommand,
) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	cloned := slices.Clone(cmds)
	s.liveMu.Lock()
	entry := s.liveSessions[sessionID]
	s.liveMu.Unlock()
	if entry != nil && len(cloned) > 0 {
		providerKind, cwd, wslDistro, accountKey := s.resolveCommandScope(ctx, sessionID, entry.providerKind, "", "", "")
		scopeKey := commandScopeCacheKey(providerKind, wslDistro, cwd, accountKey)
		s.persistScopeCommands(ctx, scopeKey, providerKind, wslDistro, accountKey, cloned, true)
		s.storeSessionAndScopeCommands(sessionID, scopeKey, cloned, true)
	} else {
		s.liveMu.Lock()
		s.sessionCommands[sessionID] = cloned
		s.liveMu.Unlock()
	}
	raw, err := json.Marshal(cloned)
	if err != nil {
		return
	}
	turn.mu.Lock()
	epoch := turn.epoch
	running := turn.active && !turn.finished
	turnClearGen := turn.clearGen
	turn.mu.Unlock()
	if !running {
		running = s.hasActiveDispatch(sessionID)
	}
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
		Type:         chatjournal.WireEventBatch,
		Epoch:        epoch,
		TurnRunning:  running,
		CommandsJSON: string(raw),
	})
}

func (s *Service) CompactSession(ctx context.Context, req CompactSessionRequest) (CompactSessionResult, error) {
	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		return CompactSessionResult{}, fmt.Errorf("%w: session_id is required", ErrInvalidArgument)
	}
	sess, err := s.journal.GetSession(ctx, sessID)
	if err != nil {
		return CompactSessionResult{}, err
	}
	if sess.ClaimStatus == "closed" || sess.ClosedAt != nil {
		return CompactSessionResult{}, ErrSessionClosed
	}
	st, err := s.journal.GetState(ctx, sessID)
	if err != nil {
		return CompactSessionResult{}, err
	}
	provider := CanonicalProvider(sess.ProviderKind)
	if !providerSupportsCompaction(provider) {
		return CompactSessionResult{
			Supported: false,
			Compacted: false,
			Detail:    "Compaction is not supported by this agent",
		}, nil
	}
	live, entry := s.currentLiveSession(sessID)
	if live == nil {
		if !s.liveAdaptersEnabled() || (provider != "pi" && provider != "codex") {
			return CompactSessionResult{Supported: true, FallbackPrompt: true}, nil
		}
		if strings.TrimSpace(sess.ProviderSessionID) == "" {
			return CompactSessionResult{
				Supported: true,
				Compacted: false,
				Detail:    "Nothing to compact (session is empty)",
			}, nil
		}
		s.liveMu.Lock()
		gen := s.dispatchGen[sessID]
		s.liveMu.Unlock()
		liveCtx, ok := s.getOrCreateSessionLiveCtx(sessID)
		if !ok {
			return CompactSessionResult{}, ErrSessionClosed
		}
		opened, openedEntry, _, oerr := s.openOrGetLiveSession(liveCtx, liveDispatchInput{
			Session:        sess,
			Epoch:          st.Epoch,
			PermissionMode: delivery.PermissionMode(strings.TrimSpace(st.PermissionMode)),
		}, gen)
		if oerr != nil {
			return CompactSessionResult{}, oerr
		}
		live = opened
		entry = openedEntry
	}
	compactor, ok := liveCapability[adapters.Compactor](
		live, func(c agenthost.SessionCapabilities) bool { return c.Compactor },
	)
	if !ok {
		return CompactSessionResult{Supported: true, FallbackPrompt: true}, nil
	}
	s.claimSessionOwnership(ctx, sessID, strings.TrimSpace(sess.ProviderSessionID))
	if err := compactor.Compact(ctx, strings.TrimSpace(req.Instructions)); err != nil {
		s.maybeReleaseSessionOwnership(ctx, sessID)
		if errors.Is(err, agenthost.ErrUnsupportedCapability) {
			return CompactSessionResult{Supported: true, FallbackPrompt: true}, nil
		}
		msg := strings.TrimSpace(err.Error())
		if strings.Contains(strings.ToLower(msg), "nothing to compact") {
			if turn := s.getLiveTurn(sessID, st.Epoch); turn != nil {
				s.handleLiveNoticeEvent(ctx, sessID, turn, strings.TrimPrefix(msg, "pi: "), "info", true)
			}
			return CompactSessionResult{
				Supported: true,
				Compacted: false,
				Detail:    strings.TrimPrefix(msg, "pi: "),
			}, nil
		}
		if errors.Is(err, adapters.ErrTransportClosed) && entry != nil {
			s.evictLiveSessionEntry(sessID, entry, false)
		}
		return CompactSessionResult{}, err
	}
	inProgress := s.isLiveTurnCompacting(sessID)
	if !inProgress {
		s.maybeReleaseSessionOwnership(ctx, sessID)
	}
	return CompactSessionResult{
		Supported:  true,
		Compacted:  true,
		InProgress: inProgress,
	}, nil
}

func providerSupportsCompaction(provider string) bool {
	switch CanonicalProvider(provider) {
	case "pi", "codex", "claude":
		return true
	case "agui":
		return false
	default:
		if spec, ok := acp.LookupSpec(provider); ok {
			return spec.Compaction
		}
		return true
	}
}
