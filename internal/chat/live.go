package chat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/agui"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/claude"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/codex"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/pi"
	"github.com/Rycen7822/NeoWarp/internal/chat/attachments"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type liveToolState struct {
	itemID    string
	toolName  string
	rawInput  json.RawMessage
	rawOutput json.RawMessage
	isError   bool
	output    strings.Builder
	lifecycle string
}

type liveTurnState struct {
	mu              sync.Mutex
	toolEmitMu      sync.Mutex
	entry           *liveSessionEntry
	epoch           string
	turnID          string
	assistantItemID string
	textBuf         strings.Builder
	reasoningItemID string
	reasoningBuf    strings.Builder
	toolOrder       []string
	tools           map[string]*liveToolState
	active          bool
	finished        bool
}

type liveSessionEntry struct {
	session      adapters.LiveSession
	providerKind string
	perm         adapters.PermissionMode
	lost         atomic.Bool
}

type liveSessionLife struct {
	ctx    context.Context
	cancel context.CancelFunc
}

type liveDispatchInput struct {
	Session        chatjournal.Session
	Epoch          string
	MessageID      string
	Text           string
	Attachments    []rpcv1.ChatAttachmentRef
	PermissionMode delivery.PermissionMode
	Model          string
	Effort         string
	Fast           *bool
	PlanMode       *bool
	Steer          bool
}

// CanonicalProvider normalizes a provider kind identifier, defaulting empty values to "codex".
func CanonicalProvider(providerKind string) string {
	kind := strings.ToLower(strings.TrimSpace(providerKind))
	if kind == "" {
		return "codex"
	}
	return kind
}

// AgentSupportsApproval reports whether the named chat provider supports interactive approval gates.
func AgentSupportsApproval(agent string) bool {
	kind := strings.ToLower(strings.TrimSpace(agent))
	switch kind {
	case "codex", "claude", "acp", "agui":
		return true
	default:
		_, ok := acp.LookupSpec(kind)
		return ok
	}
}

func (s *Service) liveAdaptersEnabled() bool {
	return s.opts.EnableLiveAdapters || s.opts.AdapterFactory != nil
}

func (s *Service) resolveAdapter(providerKind string) (adapters.Adapter, error) {
	kind := CanonicalProvider(providerKind)
	if s.opts.AdapterFactory != nil {
		return s.opts.AdapterFactory(kind)
	}
	switch kind {
	case "codex":
		return &codex.Adapter{}, nil
	case "pi":
		return &pi.Adapter{}, nil
	case "claude":
		return &claude.Adapter{}, nil
	case "agui":
		return &agui.Adapter{
			Endpoint:   strings.TrimSpace(os.Getenv("NEOWARP_AGUI_URL")),
			AuthHeader: strings.TrimSpace(os.Getenv("AGUI_AUTH_HEADER")),
			AuthToken:  strings.TrimSpace(os.Getenv("AGUI_AUTH_TOKEN")),
		}, nil
	default:
		if _, ok := acp.LookupSpec(kind); ok {
			return &acp.Adapter{Agent: kind}, nil
		}
		return nil, fmt.Errorf("unsupported chat provider %q", providerKind)
	}
}

func (s *Service) effectiveCatalogProbe() catalog.Probe {
	if s.opts.CatalogProbe != nil {
		return s.opts.CatalogProbe
	}
	if !s.liveAdaptersEnabled() {
		return nil
	}
	return catalog.ProbeFunc(func(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
		adp, err := s.resolveAdapter(scope.AgentKind)
		if err != nil {
			return catalog.ProbeResult{}, err
		}
		return adp.ProbeModels(ctx, scope)
	})
}

func (s *Service) startLiveDispatch(in liveDispatchInput) {
	if !s.liveAdaptersEnabled() {
		return
	}
	s.liveWG.Add(1)
	go func() {
		defer s.liveWG.Done()
		s.runLiveDispatch(in)
	}()
}

func (s *Service) isSessionClosedLocked(sessionID string) bool {
	_, closed := s.closedSessions[sessionID]
	return closed
}

func (s *Service) isSessionClosed(sessionID string) bool {
	s.liveMu.Lock()
	closed := s.isSessionClosedLocked(sessionID)
	s.liveMu.Unlock()
	return closed
}

func (s *Service) getOrCreateSessionLiveCtx(sessionID string) (context.Context, bool) {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveCtx == nil || s.liveCtx.Err() != nil || s.isSessionClosedLocked(sessionID) {
		return nil, false
	}
	if life, ok := s.liveSessionLife[sessionID]; ok && life.ctx != nil && life.ctx.Err() == nil {
		return life.ctx, true
	}
	sctx, scancel := context.WithCancel(s.liveCtx)
	s.liveSessionLife[sessionID] = liveSessionLife{ctx: sctx, cancel: scancel}
	return sctx, true
}

func (s *Service) getSessionLiveCtx(sessionID string) context.Context {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveCtx == nil || s.liveCtx.Err() != nil || s.isSessionClosedLocked(sessionID) {
		return nil
	}
	if life, ok := s.liveSessionLife[sessionID]; ok && life.ctx != nil {
		return life.ctx
	}
	return s.liveCtx
}

func (s *Service) syncLiveSessionPermission(
	ctx context.Context,
	entry *liveSessionEntry,
	wantPerm adapters.PermissionMode,
) {
	if entry == nil || entry.session == nil {
		return
	}
	s.liveMu.Lock()
	prev := entry.perm
	s.liveMu.Unlock()
	if prev == wantPerm {
		return
	}
	if err := entry.session.SetPermissionMode(ctx, wantPerm); err == nil {
		s.liveMu.Lock()
		entry.perm = wantPerm
		s.liveMu.Unlock()
	}
}

func (s *Service) runLiveDispatch(in liveDispatchInput) {
	sessID := in.Session.ID
	ctx, ok := s.getOrCreateSessionLiveCtx(sessID)
	if !ok {
		return
	}

	live, entry, err := s.openOrGetLiveSession(ctx, in)
	if err != nil {
		if ctx.Err() != nil || s.isSessionClosed(sessID) {
			return
		}
		s.setSubmissionDispatchState(ctx, sessID, in.Epoch, in.MessageID, "rejected")
		if !in.Steer {
			turn := s.resetLiveTurn(sessID, in.Epoch, "turn-"+in.MessageID, nil)
			s.recordLiveTurnFailure(ctx, sessID, turn, fmt.Sprintf("start %s adapter failed: %v", in.Session.ProviderKind, err))
		}
		return
	}
	if ctx.Err() != nil || s.isSessionClosed(sessID) {
		return
	}

	wantPerm := mapDeliveryPermToAdapter(in.Session.ProviderKind, in.PermissionMode)
	s.syncLiveSessionPermission(ctx, entry, wantPerm)

	var turn *liveTurnState
	if in.Steer {
		turn = s.getLiveTurn(sessID, in.Epoch)
	} else {
		turn = s.resetLiveTurn(sessID, in.Epoch, "turn-"+in.MessageID, entry)
	}

	promptReq := adapters.PromptRequest{
		Text:     in.Text,
		Parts:    attachmentsToContentParts(in.Attachments),
		Model:    strings.TrimSpace(in.Model),
		Effort:   strings.TrimSpace(in.Effort),
		Fast:     in.Fast,
		PlanMode: in.PlanMode,
		Steer:    in.Steer,
	}
	err = live.Send(ctx, promptReq)
	if errors.Is(err, adapters.ErrTransportClosed) && !in.Steer && ctx.Err() == nil && !s.isSessionClosed(sessID) {
		s.evictLiveSessionEntry(sessID, entry, false)
		retryLive, retryEntry, rerr := s.openOrGetLiveSession(ctx, in)
		if rerr != nil {
			err = rerr
		} else {
			live = retryLive
			entry = retryEntry
			s.syncLiveSessionPermission(ctx, entry, wantPerm)
			turn = s.resetLiveTurn(sessID, in.Epoch, "turn-"+in.MessageID, entry)
			err = live.Send(ctx, promptReq)
		}
	}
	if err != nil {
		if ctx.Err() != nil || s.isSessionClosed(sessID) {
			return
		}
		s.setSubmissionDispatchState(ctx, sessID, in.Epoch, in.MessageID, "rejected")
		if !in.Steer {
			s.recordLiveTurnFailure(ctx, sessID, turn, fmt.Sprintf("send to %s failed: %v", in.Session.ProviderKind, err))
		}
		return
	}
	if ctx.Err() != nil || s.isSessionClosed(sessID) {
		return
	}

	turn.mu.Lock()
	turn.active = true
	alreadyFinished := turn.finished
	turn.mu.Unlock()

	s.setSubmissionDispatchState(ctx, sessID, in.Epoch, in.MessageID, "accepted")
	if strings.TrimSpace(in.Session.ProviderHandoffJSON) != "" {
		var newProviderSessionID string
		if live != nil {
			newProviderSessionID = strings.TrimSpace(live.SessionID())
		}
		_ = handoff.CommitHarnessSwitch(ctx, s.db, nil, sessID, newProviderSessionID)
	}
	if !in.Steer && !alreadyFinished && entry.lost.Load() && !s.isSessionClosed(sessID) {
		s.recordLiveTurnFailure(ctx, sessID, turn, "agent process exited unexpectedly")
	}
}

func (s *Service) setSubmissionDispatchState(ctx context.Context, sessionID, epoch, messageID, state string) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_submissions
		 SET dispatch_state = ?, updated_at = ?
		 WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1
		   AND EXISTS (
			SELECT 1 FROM chat_sessions s
			WHERE s.id = chat_submissions.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
		   )`,
		state, chatjournal.FormatTime(time.Now().UTC()), sessionID, epoch, messageID,
	)
}

func (s *Service) resetLiveTurn(sessionID, epoch, turnID string, entry *liveSessionEntry) *liveTurnState {
	t := &liveTurnState{
		entry:           entry,
		epoch:           epoch,
		turnID:          turnID,
		assistantItemID: newChatID("asst"),
		tools:           make(map[string]*liveToolState),
	}
	s.liveMu.Lock()
	s.liveTurns[sessionID] = t
	s.liveMu.Unlock()
	return t
}

func (s *Service) getLiveTurn(sessionID, fallbackEpoch string) *liveTurnState {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if t, ok := s.liveTurns[sessionID]; ok && t != nil {
		return t
	}
	t := &liveTurnState{
		epoch:           fallbackEpoch,
		turnID:          newChatID("turn"),
		assistantItemID: newChatID("asst"),
		tools:           make(map[string]*liveToolState),
	}
	s.liveTurns[sessionID] = t
	return t
}

func (s *Service) openOrGetLiveSession(
	ctx context.Context,
	in liveDispatchInput,
) (adapters.LiveSession, *liveSessionEntry, error) {
	sessID := in.Session.ID
	wantProvider := CanonicalProvider(in.Session.ProviderKind)
	if ctx.Err() != nil || s.isSessionClosed(sessID) {
		return nil, nil, context.Canceled
	}

	s.liveMu.Lock()
	if existing := s.liveSessions[sessID]; existing != nil && existing.session != nil && existing.providerKind == wantProvider {
		s.liveMu.Unlock()
		return existing.session, existing, nil
	}
	s.liveMu.Unlock()

	s.liveOpenMu.Lock()
	defer s.liveOpenMu.Unlock()

	if ctx.Err() != nil || s.isSessionClosed(sessID) {
		return nil, nil, context.Canceled
	}

	var staleToClose adapters.LiveSession
	s.liveMu.Lock()
	if existing := s.liveSessions[sessID]; existing != nil && existing.session != nil {
		if existing.providerKind == wantProvider {
			s.liveMu.Unlock()
			return existing.session, existing, nil
		}
		staleToClose = existing.session
		delete(s.liveSessions, sessID)
	}
	s.liveMu.Unlock()
	if staleToClose != nil {
		_ = staleToClose.Close(context.Background())
	}

	adp, err := s.resolveAdapter(wantProvider)
	if err != nil {
		return nil, nil, err
	}
	wslDistro := resolveWSLDistro(in.Session.EnvID, "")
	cwd := strings.TrimSpace(in.Session.WorkspaceDir)
	if cwd == "" && wslDistro == "" {
		cwd = strings.TrimSpace(s.opts.RepoRoot)
	}
	if cwd == "" && wslDistro == "" {
		cwd, _ = os.Getwd()
	}
	initialPerm := mapDeliveryPermToAdapter(wantProvider, in.PermissionMode)
	accountHome := strings.TrimSpace(in.Session.AccountHome)
	var instructions string
	var launchEnv map[string]string
	if s.opts.ResolveSessionLaunch != nil {
		ov := s.opts.ResolveSessionLaunch(ctx, in.Session, wantProvider)
		if cleanCWD := strings.TrimSpace(ov.CWD); cleanCWD != "" && wslDistro == "" {
			cwd = cleanCWD
		}
		if cleanHome := strings.TrimSpace(ov.AccountHome); cleanHome != "" {
			accountHome = cleanHome
		}
		if strings.TrimSpace(ov.Instructions) != "" {
			instructions = ov.Instructions
		}
		if len(ov.Env) > 0 {
			launchEnv = ov.Env
		}
	}
	cmd, env := liveSessionEndpointConfig(wantProvider, accountHome)
	if len(launchEnv) > 0 {
		if env == nil {
			env = make(map[string]string, len(launchEnv))
		}
		for k, v := range launchEnv {
			if strings.TrimSpace(k) != "" {
				env[k] = v
			}
		}
	}
	var mcpServers []adapters.MCPServerSpec
	if s.opts.ResolveMCPServers != nil {
		mcpServers = s.opts.ResolveMCPServers(ctx, in.Session, wantProvider)
	}
	projectKey := projectKeyForSession(in.Session)
	entry := &liveSessionEntry{
		providerKind: wantProvider,
		perm:         initialPerm,
	}
	live, err := adp.Open(ctx, adapters.SessionConfig{
		Command:        cmd,
		CWD:            cwd,
		WSLDistro:      wslDistro,
		Env:            env,
		Instructions:   instructions,
		SessionID:      strings.TrimSpace(in.Session.ProviderSessionID),
		AccountHome:    accountHome,
		PermissionMode: initialPerm,
		Model:          strings.TrimSpace(in.Model),
		Effort:         strings.TrimSpace(in.Effort),
		Fast:           in.Fast != nil && *in.Fast,
		PlanMode:       in.PlanMode != nil && *in.PlanMode,
		MCPServers:     mcpServers,
		OnEvent: func(ev adapters.SessionEvent) {
			s.handleLiveAdapterEvent(sessID, in.Epoch, entry, ev)
		},
		OnInboundRequest: func(reqCtx context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			return s.handleLiveInboundRequest(reqCtx, sessID, in.Epoch, wantProvider, projectKey, req)
		},
	})
	if err != nil {
		if len(mcpServers) > 0 && s.opts.OnSessionClosed != nil {
			s.opts.OnSessionClosed(sessID)
		}
		return nil, nil, err
	}

	s.liveMu.Lock()
	if ctx.Err() != nil || s.isSessionClosedLocked(sessID) {
		s.liveMu.Unlock()
		_ = live.Close(context.Background())
		if len(mcpServers) > 0 && s.opts.OnSessionClosed != nil {
			s.opts.OnSessionClosed(sessID)
		}
		return nil, nil, context.Canceled
	}
	entry.session = live
	s.liveSessions[sessID] = entry
	s.liveMu.Unlock()

	if pid := strings.TrimSpace(live.SessionID()); pid != "" && pid != in.Session.ProviderSessionID {
		s.updateProviderSessionID(ctx, sessID, pid)
	}
	return live, entry, nil
}

func (s *Service) currentLiveSession(sessionID string) (adapters.LiveSession, *liveSessionEntry) {
	s.liveMu.Lock()
	entry := s.liveSessions[sessionID]
	var live adapters.LiveSession
	if entry != nil {
		live = entry.session
	}
	s.liveMu.Unlock()
	return live, entry
}

func (s *Service) updateProviderSessionID(ctx context.Context, sessionID, pid string) {
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_sessions SET provider_session_id = ?, updated_at = ?
		 WHERE id = ? AND closed_at IS NULL AND claim_status != 'closed'`,
		pid, chatjournal.FormatTime(time.Now().UTC()), sessionID,
	)
}

func (s *Service) currentLivePermissionMode(
	reqCtx context.Context,
	sessionID, providerKind string,
) adapters.PermissionMode {
	qctx := reqCtx
	if qctx == nil {
		qctx = context.Background()
	}
	if _, hasDeadline := qctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		qctx, cancel = context.WithTimeout(qctx, 2*time.Second)
		defer cancel()
	}
	st, err := s.journal.GetState(qctx, sessionID)
	if err != nil {
		return adapters.PermissionAsk
	}
	return mapDeliveryPermToAdapter(providerKind, delivery.PermissionMode(strings.TrimSpace(st.PermissionMode)))
}

func mapDeliveryPermToAdapter(provider string, mode delivery.PermissionMode) adapters.PermissionMode {
	if strings.EqualFold(strings.TrimSpace(provider), "pi") {
		return adapters.PermissionFullAccess
	}
	switch mode {
	case delivery.PermissionAcceptEdits:
		return adapters.PermissionAcceptEdits
	case delivery.PermissionAuto:
		return adapters.PermissionAuto
	case delivery.PermissionFullAccess:
		return adapters.PermissionFullAccess
	case delivery.PermissionOwn:
		return adapters.PermissionOwn
	default:
		return adapters.PermissionAsk
	}
}

func (s *Service) evictLiveSessionEntry(sessionID string, target *liveSessionEntry, markLost bool) bool {
	if target != nil && markLost {
		target.lost.Store(true)
	}
	var toClose adapters.LiveSession
	evicted := false
	s.liveMu.Lock()
	if cur, ok := s.liveSessions[sessionID]; ok && cur != nil && (target == nil || cur == target) {
		delete(s.liveSessions, sessionID)
		toClose = cur.session
		evicted = true
	}
	s.liveMu.Unlock()
	if toClose != nil {
		_ = toClose.Close(context.Background())
	}
	return evicted
}

func (s *Service) handleLiveAdapterEvent(
	sessionID, fallbackEpoch string,
	entry *liveSessionEntry,
	ev adapters.SessionEvent,
) {
	ctx := s.getSessionLiveCtx(sessionID)
	if ctx == nil || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	turn := s.getLiveTurn(sessionID, fallbackEpoch)
	switch ev.Kind {
	case adapters.EventTurnStarted:
		turn.toolEmitMu.Lock()
		turn.mu.Lock()
		newTID := strings.TrimSpace(ev.TurnID)
		turnChanged := newTID != "" && turn.turnID != "" && newTID != turn.turnID
		if newTID != "" {
			turn.turnID = newTID
		}
		var staleIDs []string
		if turn.finished || turnChanged {
			if turn.assistantItemID != "" {
				staleIDs = append(staleIDs, turn.assistantItemID)
			}
			if turn.reasoningItemID != "" {
				staleIDs = append(staleIDs, turn.reasoningItemID)
			}
			staleIDs = append(staleIDs, turn.toolOrder...)
			turn.finished = false
			turn.assistantItemID = newChatID("asst")
			turn.textBuf.Reset()
			turn.reasoningItemID = ""
			turn.reasoningBuf.Reset()
			turn.toolOrder = nil
			clear(turn.tools)
		}
		turn.active = true
		tid := turn.turnID
		epoch := turn.epoch
		itemID := turn.assistantItemID
		turn.mu.Unlock()
		if len(staleIDs) > 0 {
			s.FlushStream(sessionID)
			s.forgetStreamItems(sessionID, staleIDs...)
			s.ResetStreamEncoder(sessionID)
		}
		turn.toolEmitMu.Unlock()
		_, _ = s.db.ExecContext(
			ctx,
			`UPDATE chat_state SET active_turn_item_id = ?, last_activity_at = ?
			 WHERE session_id = ?
			   AND EXISTS (
				SELECT 1 FROM chat_sessions s
				WHERE s.id = chat_state.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
			   )`,
			tid, chatjournal.FormatTime(time.Now().UTC()), sessionID,
		)
		s.emitWireBatch(sessionID, epoch, []chatjournal.WireItem{{
			ItemID:         itemID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "assistant",
			TurnItemID:     tid,
			LifecycleState: "running",
		}}, true)

	case adapters.EventTextDelta:
		s.handleLiveTextDelta(ctx, sessionID, turn, ev.Delta, false)

	case adapters.EventThinkingDelta:
		s.handleLiveTextDelta(ctx, sessionID, turn, ev.Delta, true)

	case adapters.EventToolStart, adapters.EventToolUpdate, adapters.EventToolEnd:
		s.handleLiveToolEvent(ctx, sessionID, turn, ev)

	case adapters.EventUsage:
		s.handleLiveUsageEvent(ctx, sessionID, turn, ev.Usage)

	case adapters.EventNotice:
		s.handleLiveNoticeEvent(ctx, sessionID, turn, ev.Detail)

	case adapters.EventTurnCompleted:
		s.completeLiveTurn(ctx, sessionID, turn)

	case adapters.EventError:
		detail := strings.TrimSpace(ev.Detail)
		if detail == "" {
			detail = "agent reported an error"
		}
		s.recordLiveTurnFailure(ctx, sessionID, turn, detail)

	case adapters.EventSessionLost:
		detail := strings.TrimSpace(ev.Detail)
		if detail == "" {
			detail = "agent process exited unexpectedly"
		}
		if !s.evictLiveSessionEntry(sessionID, entry, true) {
			return
		}
		turn.mu.Lock()
		belongs := turn.entry == nil || turn.entry == entry
		active := turn.active
		turn.mu.Unlock()
		if belongs && active {
			s.recordLiveTurnFailure(ctx, sessionID, turn, detail)
		}
	}
}

func (s *Service) handleLiveTextDelta(ctx context.Context, sessionID string, turn *liveTurnState, delta string, reasoning bool) {
	if delta == "" {
		return
	}
	role := "assistant"
	turn.mu.Lock()
	if turn.finished {
		turn.mu.Unlock()
		return
	}
	turn.active = true
	var itemID string
	if reasoning {
		role = "reasoning"
		if turn.reasoningItemID == "" {
			turn.reasoningItemID = newChatID("think")
		}
		turn.reasoningBuf.WriteString(delta)
		itemID = turn.reasoningItemID
	} else {
		if turn.assistantItemID == "" {
			turn.assistantItemID = newChatID("asst")
		}
		turn.textBuf.WriteString(delta)
		itemID = turn.assistantItemID
	}
	tid := turn.turnID
	epoch := turn.epoch
	turn.mu.Unlock()
	_ = s.PublishDelta(ctx, sessionID, epoch, itemID, chatjournal.ItemKindMessage, role, tid, delta)
}

func (s *Service) handleLiveUsageEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	usage *adapters.TokenUsage,
) {
	if usage == nil || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		return
	}
	usageJSON := string(raw)
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_state SET context_usage_json = ?, last_activity_at = ?
		 WHERE session_id = ?
		   AND EXISTS (
			SELECT 1 FROM chat_sessions s
			WHERE s.id = chat_state.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
		   )`,
		usageJSON, chatjournal.FormatTime(time.Now().UTC()), sessionID,
	)
	turn.mu.Lock()
	epoch := turn.epoch
	running := turn.active && !turn.finished
	turn.mu.Unlock()
	s.emitWireEvent(sessionID, chatjournal.WireEvent{
		Type:             chatjournal.WireEventBatch,
		Epoch:            epoch,
		TurnRunning:      running,
		ContextUsageJSON: usageJSON,
	})
}

func (s *Service) handleLiveNoticeEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	detail string,
) {
	text := strings.TrimSpace(detail)
	if text == "" || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	turn.mu.Lock()
	tid := turn.turnID
	epoch := turn.epoch
	running := turn.active && !turn.finished
	turn.mu.Unlock()

	itemID := newChatID("ntc")
	payloadBytes, _ := json.Marshal(map[string]any{"text": text, "notice": true})
	payloadJSON := string(payloadBytes)
	s.PersistItemPayload(ctx, sessionID, epoch, itemID, tid, chatjournal.ItemKindStatus, "system", "completed", payloadJSON)
	s.emitWireBatch(sessionID, epoch, []chatjournal.WireItem{{
		ItemID:         itemID,
		Kind:           chatjournal.ItemKindStatus,
		Role:           "system",
		TurnItemID:     tid,
		LifecycleState: "completed",
		Text:           text,
		PayloadJSON:    payloadJSON,
	}}, running)
}

func (s *Service) handleLiveToolEvent(ctx context.Context, sessionID string, turn *liveTurnState, ev adapters.SessionEvent) {
	itemID := strings.TrimSpace(ev.ItemID)
	if itemID == "" {
		itemID = newChatID("tool")
	}
	turn.toolEmitMu.Lock()
	defer turn.toolEmitMu.Unlock()

	turn.mu.Lock()
	if turn.finished {
		turn.mu.Unlock()
		return
	}
	turn.active = true
	if turn.tools == nil {
		turn.tools = make(map[string]*liveToolState)
	}
	ts, ok := turn.tools[itemID]
	if ok && (ts.lifecycle == "completed" || ts.lifecycle == "failed") {
		turn.mu.Unlock()
		return
	}
	if !ok {
		ts = &liveToolState{itemID: itemID, toolName: ev.ToolName, lifecycle: "running"}
		turn.tools[itemID] = ts
		turn.toolOrder = append(turn.toolOrder, itemID)
	}
	if name := strings.TrimSpace(ev.ToolName); name != "" {
		ts.toolName = name
	}
	hasStructuredUpdate := false
	if len(ev.RawInput) > 0 {
		ts.rawInput = bytes.Clone(ev.RawInput)
		hasStructuredUpdate = true
	}
	if len(ev.RawOutput) > 0 {
		ts.rawOutput = bytes.Clone(ev.RawOutput)
		hasStructuredUpdate = true
	}
	if ev.IsError {
		ts.isError = true
	}
	if ev.Delta != "" {
		ts.output.WriteString(ev.Delta)
	}
	if ev.Kind == adapters.EventToolEnd {
		if ts.isError {
			ts.lifecycle = "failed"
		} else {
			ts.lifecycle = "completed"
		}
	}
	outText := ts.output.String()
	toolName := ts.toolName
	rawInput := bytes.Clone(ts.rawInput)
	rawOutput := bytes.Clone(ts.rawOutput)
	isErr := ts.isError
	lifecycle := ts.lifecycle
	tid := turn.turnID
	epoch := turn.epoch
	turn.mu.Unlock()

	if toolName != "" {
		s.setStreamToolName(sessionID, epoch, itemID, toolName)
	}
	if ev.Delta != "" && (ev.Kind == adapters.EventToolUpdate || ev.Kind == adapters.EventToolStart) {
		_ = s.PublishDelta(ctx, sessionID, epoch, itemID, chatjournal.ItemKindToolCall, "tool", tid, ev.Delta)
		if ev.Kind == adapters.EventToolUpdate && !hasStructuredUpdate && !ev.IsError {
			return
		}
	}
	if ev.Kind == adapters.EventToolEnd || hasStructuredUpdate || ev.Delta != "" || ev.IsError {
		s.FlushStream(sessionID)
		s.ResetStreamEncoder(sessionID)
	}
	if ev.Kind == adapters.EventToolEnd {
		s.forgetStreamItems(sessionID, itemID)
	}
	payloadJSON := encodeToolPayload(toolName, rawInput, rawOutput, outText, isErr, lifecycle)
	s.emitWireBatch(sessionID, epoch, []chatjournal.WireItem{{
		ItemID:         itemID,
		Kind:           chatjournal.ItemKindToolCall,
		Role:           "tool",
		TurnItemID:     tid,
		LifecycleState: lifecycle,
		Text:           toolName,
		OutputHead:     outText,
		ToolName:       toolName,
		RawInput:       rawInput,
		RawOutput:      rawOutput,
		IsError:        isErr,
		PayloadJSON:    payloadJSON,
	}}, true)
}

func (s *Service) completeLiveTurn(ctx context.Context, sessionID string, turn *liveTurnState) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	type toolSnap struct {
		itemID    string
		toolName  string
		rawInput  json.RawMessage
		rawOutput json.RawMessage
		isError   bool
		output    string
		lifecycle string
	}

	turn.toolEmitMu.Lock()
	turn.mu.Lock()
	if turn.finished {
		turn.mu.Unlock()
		turn.toolEmitMu.Unlock()
		return
	}
	turn.finished = true
	fullText := turn.textBuf.String()
	itemID := turn.assistantItemID
	reasoningID := turn.reasoningItemID
	reasoningText := turn.reasoningBuf.String()
	tid := turn.turnID
	epoch := turn.epoch
	tools := make([]toolSnap, 0, len(turn.toolOrder))
	forgetIDs := make([]string, 0, len(turn.toolOrder)+2)
	if itemID != "" {
		forgetIDs = append(forgetIDs, itemID)
	}
	if reasoningID != "" {
		forgetIDs = append(forgetIDs, reasoningID)
	}
	for _, id := range turn.toolOrder {
		forgetIDs = append(forgetIDs, id)
		ts := turn.tools[id]
		if ts == nil {
			continue
		}
		lc := ts.lifecycle
		if lc == "" || lc == "running" {
			lc = "completed"
		}
		tools = append(tools, toolSnap{
			itemID:    ts.itemID,
			toolName:  ts.toolName,
			rawInput:  bytes.Clone(ts.rawInput),
			rawOutput: bytes.Clone(ts.rawOutput),
			isError:   ts.isError,
			output:    ts.output.String(),
			lifecycle: lc,
		})
	}
	turn.mu.Unlock()
	s.FlushStream(sessionID)
	s.forgetStreamItems(sessionID, forgetIDs...)
	s.ResetStreamEncoder(sessionID)
	turn.toolEmitMu.Unlock()

	if strings.TrimSpace(reasoningText) != "" {
		if reasoningID == "" {
			reasoningID = newChatID("think")
		}
		s.PersistItem(ctx, sessionID, epoch, reasoningID, tid, chatjournal.ItemKindMessage, "reasoning", "completed", reasoningText)
	}
	for _, ts := range tools {
		if strings.TrimSpace(ts.toolName) == "" && strings.TrimSpace(ts.output) == "" &&
			len(ts.rawInput) == 0 && len(ts.rawOutput) == 0 {
			continue
		}
		payload := encodeToolPayload(ts.toolName, ts.rawInput, ts.rawOutput, ts.output, ts.isError, ts.lifecycle)
		s.PersistItemPayload(ctx, sessionID, epoch, ts.itemID, tid, chatjournal.ItemKindToolCall, "tool", ts.lifecycle, payload)
	}
	if strings.TrimSpace(fullText) != "" {
		s.PersistItem(ctx, sessionID, epoch, itemID, tid, chatjournal.ItemKindMessage, "assistant", "completed", fullText)
	}
	_ = s.clearActiveTurnState(ctx, sessionID)

	if live, _ := s.currentLiveSession(sessionID); live != nil {
		if pid := strings.TrimSpace(live.SessionID()); pid != "" {
			s.updateProviderSessionID(ctx, sessionID, pid)
		}
	}

	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	s.emitWireBatch(sessionID, epoch, []chatjournal.WireItem{{
		ItemID:         itemID,
		Kind:           chatjournal.ItemKindMessage,
		Role:           "assistant",
		TurnItemID:     tid,
		LifecycleState: "completed",
		Text:           fullText,
	}}, false)
}

func (s *Service) recordLiveTurnFailure(ctx context.Context, sessionID string, turn *liveTurnState, reason string) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	turn.toolEmitMu.Lock()
	turn.mu.Lock()
	if turn.finished {
		turn.mu.Unlock()
		turn.toolEmitMu.Unlock()
		return
	}
	turn.finished = true
	epoch := turn.epoch
	tid := turn.turnID
	forgetIDs := make([]string, 0, len(turn.toolOrder)+2)
	if turn.assistantItemID != "" {
		forgetIDs = append(forgetIDs, turn.assistantItemID)
	}
	if turn.reasoningItemID != "" {
		forgetIDs = append(forgetIDs, turn.reasoningItemID)
	}
	forgetIDs = append(forgetIDs, turn.toolOrder...)
	turn.mu.Unlock()
	s.FlushStream(sessionID)
	s.forgetStreamItems(sessionID, forgetIDs...)
	s.ResetStreamEncoder(sessionID)
	turn.toolEmitMu.Unlock()

	errItemID := newChatID("err")
	s.PersistItem(ctx, sessionID, epoch, errItemID, tid, chatjournal.ItemKindStatus, "system", "failed", reason)
	_ = s.clearActiveTurnState(ctx, sessionID)
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	s.emitWireBatch(sessionID, epoch, []chatjournal.WireItem{{
		ItemID:         errItemID,
		Kind:           chatjournal.ItemKindStatus,
		Role:           "system",
		TurnItemID:     tid,
		LifecycleState: "failed",
		Text:           reason,
	}}, false)
}

// PersistItem records a single journal item for an open chat session, flushing
// any buffered streaming deltas before the upsert runs.
func (s *Service) PersistItem(
	ctx context.Context,
	sessionID, epoch, itemID, turnID string,
	kind chatjournal.ItemKind,
	role, lifecycle, text string,
) {
	s.PersistItemPayload(ctx, sessionID, epoch, itemID, turnID, kind, role, lifecycle, encodeTextPayload(text))
}

// PersistItemPayload records a single journal item with an already-encoded JSON
// payload for an open chat session, flushing buffered deltas first.
func (s *Service) PersistItemPayload(
	ctx context.Context,
	sessionID, epoch, itemID, turnID string,
	kind chatjournal.ItemKind,
	role, lifecycle, payloadJSON string,
) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || strings.TrimSpace(payloadJSON) == "" {
		return
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	sess, err := s.journal.GetSession(ctx, sessionID)
	if err != nil || isSessionRecordClosed(sess) {
		return
	}
	st, err := s.journal.GetState(ctx, sessionID)
	if err != nil {
		return
	}
	if epoch == "" {
		epoch = st.Epoch
	}
	nextSeq := st.LastSequence + 1
	_ = s.journal.UpsertItem(ctx, chatjournal.Item{
		SessionID:      sessionID,
		Epoch:          epoch,
		ItemID:         itemID,
		Ordinal:        nextSeq,
		Revision:       1,
		Sequence:       nextSeq,
		TurnItemID:     turnID,
		Kind:           kind,
		Role:           role,
		LifecycleState: lifecycle,
		PayloadJSON:    payloadJSON,
	})
}

func encodeToolPayload(
	toolName string,
	rawInput, rawOutput json.RawMessage,
	output string,
	isError bool,
	lifecycle string,
) string {
	body := strings.TrimSpace(toolName)
	if output != "" {
		if body != "" {
			body += "\n" + output
		} else {
			body = output
		}
	}
	payload := struct {
		Text      string          `json:"text,omitempty"`
		ToolName  string          `json:"tool_name,omitempty"`
		RawInput  json.RawMessage `json:"raw_input,omitempty"`
		RawOutput json.RawMessage `json:"raw_output,omitempty"`
		Output    string          `json:"output,omitempty"`
		IsError   bool            `json:"is_error,omitempty"`
		Lifecycle string          `json:"lifecycle_state,omitempty"`
	}{
		Text:      body,
		ToolName:  strings.TrimSpace(toolName),
		RawInput:  rawInput,
		RawOutput: rawOutput,
		Output:    output,
		IsError:   isError,
		Lifecycle: lifecycle,
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func (s *Service) clearActiveTurnState(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(
		ctx,
		`UPDATE chat_state SET active_turn_item_id = '', last_activity_at = ? WHERE session_id = ?`,
		chatjournal.FormatTime(time.Now().UTC()), sessionID,
	)
	return err
}

func (s *Service) interruptLiveSession(ctx context.Context, sessionID string) {
	if live, _ := s.currentLiveSession(sessionID); live != nil {
		_ = live.Interrupt(ctx)
	}
}

func (s *Service) revertProvider(
	ctx context.Context,
	rec checkpoints.RewindRecord,
) (checkpoints.RewindProviderOutcome, error) {
	if s.opts.RevertProvider != nil {
		return s.opts.RevertProvider(ctx, rec)
	}
	live, entry := s.currentLiveSession(rec.SessionID)
	if live != nil {
		type turnReverter interface {
			Revert(ctx context.Context, turnID string) error
		}
		if rev, ok := live.(turnReverter); ok {
			var turnID string
			_ = s.db.QueryRowContext(ctx, `
				SELECT turn_item_id FROM chat_items WHERE session_id = ? AND epoch = ? AND item_id = ?`,
				rec.SessionID, rec.ExpectedEpoch, rec.ItemID,
			).Scan(&turnID)
			if strings.TrimSpace(turnID) == "" {
				turnID = rec.ItemID
			}
			if err := rev.Revert(ctx, turnID); err != nil {
				return checkpoints.RewindProviderOutcome{OK: false, OutcomeUnknown: true}, err
			}
			return checkpoints.RewindProviderOutcome{OK: true}, nil
		}
		_ = live.Close(ctx)
		s.liveMu.Lock()
		if s.liveSessions[rec.SessionID] == entry {
			delete(s.liveSessions, rec.SessionID)
		}
		s.liveMu.Unlock()
	}
	sess, err := s.journal.GetSession(ctx, rec.SessionID)
	if err != nil {
		return checkpoints.RewindProviderOutcome{OK: false}, err
	}
	if sess.ProviderSessionID != "" {
		now := chatjournal.FormatTime(time.Now().UTC())
		if _, err := s.db.ExecContext(ctx, `
			UPDATE chat_sessions
			SET provider_session_id = '', claim_status = 'idle', owner_pid = 0, updated_at = ?
			WHERE id = ?`, now, rec.SessionID,
		); err != nil {
			return checkpoints.RewindProviderOutcome{OK: false}, err
		}
	}
	return checkpoints.RewindProviderOutcome{OK: true}, nil
}

func (s *Service) detachLiveSession(sessionID string, markClosed bool) adapters.LiveSession {
	s.liveMu.Lock()
	if markClosed {
		s.closedSessions[sessionID] = struct{}{}
	}
	if life, ok := s.liveSessionLife[sessionID]; ok {
		delete(s.liveSessionLife, sessionID)
		if life.cancel != nil {
			life.cancel()
		}
	}
	entry := s.liveSessions[sessionID]
	delete(s.liveSessions, sessionID)
	delete(s.liveTurns, sessionID)
	s.liveMu.Unlock()
	if entry != nil {
		return entry.session
	}
	return nil
}

func (s *Service) closeAllLiveSessions() {
	if s.liveCancel != nil {
		s.liveCancel()
	}
	s.liveMu.Lock()
	for _, life := range s.liveSessionLife {
		if life.cancel != nil {
			life.cancel()
		}
	}
	clear(s.liveSessionLife)
	sessions := make([]adapters.LiveSession, 0, len(s.liveSessions))
	closedIDs := make([]string, 0, len(s.liveSessions))
	for id, entry := range s.liveSessions {
		closedIDs = append(closedIDs, id)
		if entry != nil && entry.session != nil {
			sessions = append(sessions, entry.session)
		}
	}
	clear(s.liveSessions)
	clear(s.liveTurns)
	s.liveMu.Unlock()

	for _, live := range sessions {
		_ = live.Close(context.Background())
	}
	s.liveWG.Wait()
	if s.opts.OnSessionClosed != nil {
		for _, id := range closedIDs {
			s.opts.OnSessionClosed(id)
		}
	}
}

func liveSessionEndpointConfig(providerKind, accountHome string) (string, map[string]string) {
	if providerKind != "agui" {
		return "", nil
	}
	acct := strings.TrimSpace(accountHome)
	cmd := strings.TrimSpace(os.Getenv("NEOWARP_AGUI_URL"))
	if strings.HasPrefix(strings.ToLower(acct), "http://") ||
		strings.HasPrefix(strings.ToLower(acct), "https://") {
		cmd = acct
	}
	var env map[string]string
	if hdr := strings.TrimSpace(os.Getenv("AGUI_AUTH_HEADER")); hdr != "" {
		env = map[string]string{"AGUI_AUTH_HEADER": hdr}
	}
	if tok := strings.TrimSpace(os.Getenv("AGUI_AUTH_TOKEN")); tok != "" {
		if env == nil {
			env = make(map[string]string, 1)
		}
		env["AGUI_AUTH_TOKEN"] = tok
	}
	return cmd, env
}

func attachmentsToContentParts(atts []rpcv1.ChatAttachmentRef) []adapters.ContentPart {
	if len(atts) == 0 {
		return nil
	}
	parts := make([]adapters.ContentPart, 0, len(atts))
	for _, att := range atts {
		p := strings.TrimSpace(att.Path)
		if p == "" {
			continue
		}
		mt := attachments.AttachmentMIMEType(att, nil)
		if strings.HasPrefix(mt, "image/") {
			var encoded string
			if raw, err := attachments.ReadBoundedRegularFile(p, attachments.MaxAttachmentBytes); err == nil {
				encoded = base64.StdEncoding.EncodeToString(raw)
			}
			parts = append(parts, adapters.ContentPart{
				Type:     "image",
				MIMEType: mt,
				Data:     encoded,
				FilePath: p,
			})
			continue
		}
		name := strings.TrimSpace(att.Name)
		if name == "" {
			name = filepath.Base(p)
		}
		parts = append(parts, adapters.ContentPart{
			Type:     "file",
			Text:     fmt.Sprintf("[attachment: %s] %s", name, p),
			MIMEType: mt,
			FilePath: p,
		})
	}
	if len(parts) == 0 {
		return nil
	}
	return parts
}
