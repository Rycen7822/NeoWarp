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
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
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

func (s *Service) ListCommands(ctx context.Context, req ListCommandsRequest) (ListCommandsResult, error) {
	sessID := strings.TrimSpace(req.SessionID)
	providerKind := strings.ToLower(strings.TrimSpace(req.ProviderKind))
	cwd := strings.TrimSpace(req.WorkspaceDir)
	wslDistro := strings.TrimSpace(req.WSLDistro)
	accountKey := strings.TrimSpace(req.AccountKey)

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
				ov := s.opts.ResolveSessionLaunch(ctx, sess, providerKind)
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
			if lister, ok := live.(adapters.CommandLister); ok {
				listCtx, cancel := context.WithTimeout(ctx, commandProbeTimeout)
				cmds, err := lister.ListCommands(listCtx)
				cancel()
				if err == nil && len(cmds) > 0 {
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
	}

	if CanonicalProvider(providerKind) == "antigravity" {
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
	s.sessionCommands[sessionID] = cloned
	entry := s.liveSessions[sessionID]
	s.liveMu.Unlock()
	if entry != nil && len(cloned) > 0 {
		if sess, err := s.journal.GetSession(ctx, sessionID); err == nil {
			scopeKey := commandScopeCacheKey(
				entry.providerKind,
				resolveWSLDistro(sess.EnvID, ""),
				sess.WorkspaceDir,
				sess.AccountHome,
			)
			s.storeSessionAndScopeCommands(sessionID, scopeKey, cloned, true)
		}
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
	provider := strings.ToLower(strings.TrimSpace(sess.ProviderKind))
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
	compactor, ok := live.(adapters.Compactor)
	if !ok {
		return CompactSessionResult{Supported: true, FallbackPrompt: true}, nil
	}
	if err := compactor.Compact(ctx, strings.TrimSpace(req.Instructions)); err != nil {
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
	return CompactSessionResult{
		Supported:  true,
		Compacted:  true,
		InProgress: s.isLiveTurnCompacting(sessID),
	}, nil
}
