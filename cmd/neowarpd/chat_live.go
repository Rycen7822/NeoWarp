package main

import (
	"context"
	"encoding/base64"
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
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/pi"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type liveToolState struct {
	itemID    string
	toolName  string
	output    strings.Builder
	lifecycle string
}

type liveTurnState struct {
	mu              sync.Mutex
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

func (d *Daemon) liveAdaptersEnabled() bool {
	return d.opts.EnableLiveAdapters || d.opts.AdapterFactory != nil
}

func canonicalLiveProvider(providerKind string) string {
	kind := strings.ToLower(strings.TrimSpace(providerKind))
	if kind == "" {
		return "codex"
	}
	return kind
}

func (d *Daemon) resolveChatAdapter(providerKind string) (adapters.Adapter, error) {
	kind := canonicalLiveProvider(providerKind)
	if d.opts.AdapterFactory != nil {
		return d.opts.AdapterFactory(kind)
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

func (d *Daemon) effectiveCatalogProbe() catalog.Probe {
	if d.opts.CatalogProbe != nil {
		return d.opts.CatalogProbe
	}
	if !d.liveAdaptersEnabled() {
		return nil
	}
	return catalog.ProbeFunc(func(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
		adp, err := d.resolveChatAdapter(scope.AgentKind)
		if err != nil {
			return catalog.ProbeResult{}, err
		}
		return adp.ProbeModels(ctx, scope)
	})
}

func (d *Daemon) startLiveChatDispatch(svc *chatService, in liveDispatchInput) {
	if !d.liveAdaptersEnabled() || svc == nil {
		return
	}
	svc.liveWG.Add(1)
	go func() {
		defer svc.liveWG.Done()
		d.runLiveChatDispatch(svc, in)
	}()
}

func isChatSessionClosedLocked(svc *chatService, sessionID string) bool {
	if svc == nil {
		return true
	}
	_, closed := svc.closedSessions[sessionID]
	return closed
}

func (d *Daemon) isChatSessionClosed(svc *chatService, sessionID string) bool {
	if svc == nil {
		return true
	}
	svc.liveMu.Lock()
	closed := isChatSessionClosedLocked(svc, sessionID)
	svc.liveMu.Unlock()
	return closed
}

func (d *Daemon) getOrCreateSessionLiveCtx(svc *chatService, sessionID string) (context.Context, bool) {
	svc.liveMu.Lock()
	defer svc.liveMu.Unlock()
	if svc.liveCtx == nil || svc.liveCtx.Err() != nil || isChatSessionClosedLocked(svc, sessionID) {
		return nil, false
	}
	if life, ok := svc.liveSessionLife[sessionID]; ok && life.ctx != nil && life.ctx.Err() == nil {
		return life.ctx, true
	}
	sctx, scancel := context.WithCancel(svc.liveCtx)
	svc.liveSessionLife[sessionID] = liveSessionLife{ctx: sctx, cancel: scancel}
	return sctx, true
}

func (d *Daemon) getSessionLiveCtx(svc *chatService, sessionID string) context.Context {
	svc.liveMu.Lock()
	defer svc.liveMu.Unlock()
	if svc.liveCtx == nil || svc.liveCtx.Err() != nil || isChatSessionClosedLocked(svc, sessionID) {
		return nil
	}
	if life, ok := svc.liveSessionLife[sessionID]; ok && life.ctx != nil {
		return life.ctx
	}
	return svc.liveCtx
}

func (d *Daemon) syncLiveSessionPermission(
	ctx context.Context,
	svc *chatService,
	entry *liveSessionEntry,
	wantPerm adapters.PermissionMode,
) {
	if entry == nil || entry.session == nil {
		return
	}
	svc.liveMu.Lock()
	prev := entry.perm
	svc.liveMu.Unlock()
	if prev == wantPerm {
		return
	}
	if err := entry.session.SetPermissionMode(ctx, wantPerm); err == nil {
		svc.liveMu.Lock()
		entry.perm = wantPerm
		svc.liveMu.Unlock()
	}
}

func (d *Daemon) runLiveChatDispatch(svc *chatService, in liveDispatchInput) {
	sessID := in.Session.ID
	ctx, ok := d.getOrCreateSessionLiveCtx(svc, sessID)
	if !ok {
		return
	}

	live, entry, err := d.openOrGetLiveSession(ctx, svc, in)
	if err != nil {
		if ctx.Err() != nil || d.isChatSessionClosed(svc, sessID) {
			return
		}
		d.setSubmissionDispatchState(ctx, svc, sessID, in.Epoch, in.MessageID, "rejected")
		if !in.Steer {
			turn := d.resetLiveTurn(svc, sessID, in.Epoch, "turn-"+in.MessageID, nil)
			d.recordLiveTurnFailure(ctx, svc, sessID, turn, fmt.Sprintf("start %s adapter failed: %v", in.Session.ProviderKind, err))
		}
		return
	}
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessID) {
		return
	}

	wantPerm := mapDeliveryPermToAdapter(in.Session.ProviderKind, in.PermissionMode)
	d.syncLiveSessionPermission(ctx, svc, entry, wantPerm)

	var turn *liveTurnState
	if in.Steer {
		turn = d.getLiveTurn(svc, sessID, in.Epoch)
	} else {
		turn = d.resetLiveTurn(svc, sessID, in.Epoch, "turn-"+in.MessageID, entry)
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
	if errors.Is(err, jsonlrpc.ErrPeerClosed) && !in.Steer && ctx.Err() == nil && !d.isChatSessionClosed(svc, sessID) {
		d.evictLiveSessionEntry(svc, sessID, entry, false)
		retryLive, retryEntry, rerr := d.openOrGetLiveSession(ctx, svc, in)
		if rerr != nil {
			err = rerr
		} else {
			live = retryLive
			entry = retryEntry
			d.syncLiveSessionPermission(ctx, svc, entry, wantPerm)
			turn = d.resetLiveTurn(svc, sessID, in.Epoch, "turn-"+in.MessageID, entry)
			err = live.Send(ctx, promptReq)
		}
	}
	if err != nil {
		if ctx.Err() != nil || d.isChatSessionClosed(svc, sessID) {
			return
		}
		d.setSubmissionDispatchState(ctx, svc, sessID, in.Epoch, in.MessageID, "rejected")
		if !in.Steer {
			d.recordLiveTurnFailure(ctx, svc, sessID, turn, fmt.Sprintf("send to %s failed: %v", in.Session.ProviderKind, err))
		}
		return
	}
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessID) {
		return
	}

	turn.mu.Lock()
	turn.active = true
	alreadyFinished := turn.finished
	turn.mu.Unlock()

	d.setSubmissionDispatchState(ctx, svc, sessID, in.Epoch, in.MessageID, "accepted")
	if strings.TrimSpace(in.Session.ProviderHandoffJSON) != "" {
		var newProviderSessionID string
		if live != nil {
			newProviderSessionID = strings.TrimSpace(live.SessionID())
		}
		_ = handoff.CommitHarnessSwitch(ctx, svc.db, nil, sessID, newProviderSessionID)
	}
	if !in.Steer && !alreadyFinished && entry.lost.Load() && !d.isChatSessionClosed(svc, sessID) {
		d.recordLiveTurnFailure(ctx, svc, sessID, turn, "agent process exited unexpectedly")
	}
}

func (d *Daemon) setSubmissionDispatchState(ctx context.Context, svc *chatService, sessionID, epoch, messageID, state string) {
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessionID) {
		return
	}
	_, _ = svc.db.ExecContext(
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

func (d *Daemon) resetLiveTurn(
	svc *chatService,
	sessionID, epoch, turnID string,
	entry *liveSessionEntry,
) *liveTurnState {
	t := &liveTurnState{
		entry:           entry,
		epoch:           epoch,
		turnID:          turnID,
		assistantItemID: newDaemonID("asst"),
		tools:           make(map[string]*liveToolState),
	}
	svc.liveMu.Lock()
	svc.liveTurns[sessionID] = t
	svc.liveMu.Unlock()
	return t
}

func (d *Daemon) getLiveTurn(svc *chatService, sessionID, fallbackEpoch string) *liveTurnState {
	svc.liveMu.Lock()
	defer svc.liveMu.Unlock()
	if t, ok := svc.liveTurns[sessionID]; ok && t != nil {
		return t
	}
	t := &liveTurnState{
		epoch:           fallbackEpoch,
		turnID:          newDaemonID("turn"),
		assistantItemID: newDaemonID("asst"),
		tools:           make(map[string]*liveToolState),
	}
	svc.liveTurns[sessionID] = t
	return t
}

func (d *Daemon) openOrGetLiveSession(
	ctx context.Context,
	svc *chatService,
	in liveDispatchInput,
) (adapters.LiveSession, *liveSessionEntry, error) {
	sessID := in.Session.ID
	wantProvider := canonicalLiveProvider(in.Session.ProviderKind)
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessID) {
		return nil, nil, context.Canceled
	}

	svc.liveMu.Lock()
	if existing := svc.liveSessions[sessID]; existing != nil && existing.session != nil && existing.providerKind == wantProvider {
		svc.liveMu.Unlock()
		return existing.session, existing, nil
	}
	svc.liveMu.Unlock()

	svc.liveOpenMu.Lock()
	defer svc.liveOpenMu.Unlock()

	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessID) {
		return nil, nil, context.Canceled
	}

	var staleToClose adapters.LiveSession
	svc.liveMu.Lock()
	if existing := svc.liveSessions[sessID]; existing != nil && existing.session != nil {
		if existing.providerKind == wantProvider {
			svc.liveMu.Unlock()
			return existing.session, existing, nil
		}
		staleToClose = existing.session
		delete(svc.liveSessions, sessID)
	}
	svc.liveMu.Unlock()
	if staleToClose != nil {
		_ = staleToClose.Close(context.Background())
	}

	adp, err := d.resolveChatAdapter(wantProvider)
	if err != nil {
		return nil, nil, err
	}
	cwd := strings.TrimSpace(in.Session.WorkspaceDir)
	if cwd == "" {
		cwd = strings.TrimSpace(d.opts.RepoRoot)
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	initialPerm := mapDeliveryPermToAdapter(wantProvider, in.PermissionMode)
	cmd, env := liveSessionEndpointConfig(wantProvider, in.Session.AccountHome)
	entry := &liveSessionEntry{
		providerKind: wantProvider,
		perm:         initialPerm,
	}
	live, err := adp.Open(ctx, adapters.SessionConfig{
		Command:        cmd,
		CWD:            cwd,
		Env:            env,
		SessionID:      strings.TrimSpace(in.Session.ProviderSessionID),
		AccountHome:    strings.TrimSpace(in.Session.AccountHome),
		PermissionMode: initialPerm,
		Model:          strings.TrimSpace(in.Model),
		Effort:         strings.TrimSpace(in.Effort),
		Fast:           in.Fast != nil && *in.Fast,
		PlanMode:       in.PlanMode != nil && *in.PlanMode,
		OnEvent: func(ev adapters.SessionEvent) {
			d.handleLiveAdapterEvent(svc, sessID, in.Epoch, entry, ev)
		},
		OnInboundRequest: func(reqCtx context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			if req.RequiresUserInteraction || req.Kind == "question" {
				return adapters.InboundDecision{
					Allow:  false,
					Cancel: true,
					Reason: "interactive approval or question requires desktop confirmation",
				}, nil
			}
			curPerm := d.currentLivePermissionMode(reqCtx, svc, sessID, wantProvider)
			allow := curPerm == adapters.PermissionFullAccess || curPerm == adapters.PermissionOwn
			return adapters.InboundDecision{
				Allow:  allow,
				Reason: "governed by session permission mode",
			}, nil
		},
	})
	if err != nil {
		return nil, nil, err
	}

	svc.liveMu.Lock()
	if ctx.Err() != nil || isChatSessionClosedLocked(svc, sessID) {
		svc.liveMu.Unlock()
		_ = live.Close(context.Background())
		return nil, nil, context.Canceled
	}
	entry.session = live
	svc.liveSessions[sessID] = entry
	svc.liveMu.Unlock()

	if pid := strings.TrimSpace(live.SessionID()); pid != "" && pid != in.Session.ProviderSessionID {
		updateProviderSessionID(ctx, svc, sessID, pid)
	}
	return live, entry, nil
}

func currentLiveSession(svc *chatService, sessionID string) (adapters.LiveSession, *liveSessionEntry) {
	svc.liveMu.Lock()
	entry := svc.liveSessions[sessionID]
	var live adapters.LiveSession
	if entry != nil {
		live = entry.session
	}
	svc.liveMu.Unlock()
	return live, entry
}

func updateProviderSessionID(ctx context.Context, svc *chatService, sessionID, pid string) {
	_, _ = svc.db.ExecContext(
		ctx,
		`UPDATE chat_sessions SET provider_session_id = ?, updated_at = ?
		 WHERE id = ? AND closed_at IS NULL AND claim_status != 'closed'`,
		pid, chatjournal.FormatTime(time.Now().UTC()), sessionID,
	)
}

func (d *Daemon) currentLivePermissionMode(
	reqCtx context.Context,
	svc *chatService,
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
	st, err := svc.journal.GetState(qctx, sessionID)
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

func (d *Daemon) evictLiveSessionEntry(svc *chatService, sessionID string, target *liveSessionEntry, markLost bool) bool {
	if target != nil && markLost {
		target.lost.Store(true)
	}
	var toClose adapters.LiveSession
	evicted := false
	svc.liveMu.Lock()
	if cur, ok := svc.liveSessions[sessionID]; ok && cur != nil && (target == nil || cur == target) {
		delete(svc.liveSessions, sessionID)
		toClose = cur.session
		evicted = true
	}
	svc.liveMu.Unlock()
	if toClose != nil {
		_ = toClose.Close(context.Background())
	}
	return evicted
}

func (d *Daemon) handleLiveAdapterEvent(
	svc *chatService,
	sessionID, fallbackEpoch string,
	entry *liveSessionEntry,
	ev adapters.SessionEvent,
) {
	ctx := d.getSessionLiveCtx(svc, sessionID)
	if ctx == nil || ctx.Err() != nil || d.isChatSessionClosed(svc, sessionID) {
		return
	}
	turn := d.getLiveTurn(svc, sessionID, fallbackEpoch)
	switch ev.Kind {
	case adapters.EventTurnStarted:
		turn.mu.Lock()
		if tid := strings.TrimSpace(ev.TurnID); tid != "" {
			turn.turnID = tid
		}
		if turn.finished {
			turn.finished = false
			turn.assistantItemID = newDaemonID("asst")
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
		_, _ = svc.db.ExecContext(
			ctx,
			`UPDATE chat_state SET active_turn_item_id = ?, last_activity_at = ?
			 WHERE session_id = ?
			   AND EXISTS (
				SELECT 1 FROM chat_sessions s
				WHERE s.id = chat_state.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
			   )`,
			tid, chatjournal.FormatTime(time.Now().UTC()), sessionID,
		)
		d.emitChatWireBatch(sessionID, epoch, []chatjournal.WireItem{{
			ItemID:         itemID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "assistant",
			TurnItemID:     tid,
			LifecycleState: "running",
		}}, true)

	case adapters.EventTextDelta:
		d.handleLiveTextDelta(ctx, sessionID, turn, ev.Delta, false)

	case adapters.EventThinkingDelta:
		d.handleLiveTextDelta(ctx, sessionID, turn, ev.Delta, true)

	case adapters.EventToolStart, adapters.EventToolUpdate, adapters.EventToolEnd:
		d.handleLiveToolEvent(ctx, sessionID, turn, ev)

	case adapters.EventTurnCompleted:
		d.completeLiveTurn(ctx, svc, sessionID, turn)

	case adapters.EventError:
		detail := strings.TrimSpace(ev.Detail)
		if detail == "" {
			detail = "agent reported an error"
		}
		d.recordLiveTurnFailure(ctx, svc, sessionID, turn, detail)

	case adapters.EventSessionLost:
		detail := strings.TrimSpace(ev.Detail)
		if detail == "" {
			detail = "agent process exited unexpectedly"
		}
		if !d.evictLiveSessionEntry(svc, sessionID, entry, true) {
			return
		}
		turn.mu.Lock()
		belongs := turn.entry == nil || turn.entry == entry
		active := turn.active
		turn.mu.Unlock()
		if belongs && active {
			d.recordLiveTurnFailure(ctx, svc, sessionID, turn, detail)
		}
	}
}

func (d *Daemon) handleLiveTextDelta(ctx context.Context, sessionID string, turn *liveTurnState, delta string, reasoning bool) {
	if delta == "" {
		return
	}
	role := "assistant"
	turn.mu.Lock()
	turn.active = true
	var itemID string
	if reasoning {
		role = "reasoning"
		if turn.reasoningItemID == "" {
			turn.reasoningItemID = newDaemonID("think")
		}
		turn.reasoningBuf.WriteString(delta)
		itemID = turn.reasoningItemID
	} else {
		if turn.assistantItemID == "" {
			turn.assistantItemID = newDaemonID("asst")
		}
		turn.textBuf.WriteString(delta)
		itemID = turn.assistantItemID
	}
	tid := turn.turnID
	epoch := turn.epoch
	turn.mu.Unlock()
	_ = d.PublishChatDelta(ctx, sessionID, epoch, itemID, chatjournal.ItemKindMessage, role, tid, delta)
}

func (d *Daemon) handleLiveToolEvent(ctx context.Context, sessionID string, turn *liveTurnState, ev adapters.SessionEvent) {
	itemID := strings.TrimSpace(ev.ItemID)
	if itemID == "" {
		itemID = newDaemonID("tool")
	}
	turn.mu.Lock()
	turn.active = true
	if turn.tools == nil {
		turn.tools = make(map[string]*liveToolState)
	}
	ts, ok := turn.tools[itemID]
	if !ok {
		ts = &liveToolState{itemID: itemID, toolName: ev.ToolName, lifecycle: "running"}
		turn.tools[itemID] = ts
		turn.toolOrder = append(turn.toolOrder, itemID)
	}
	if name := strings.TrimSpace(ev.ToolName); name != "" {
		ts.toolName = name
	}
	if ev.Delta != "" {
		ts.output.WriteString(ev.Delta)
	}
	if ev.Kind == adapters.EventToolEnd {
		if ev.IsError {
			ts.lifecycle = "failed"
		} else {
			ts.lifecycle = "completed"
		}
	}
	outText := ts.output.String()
	toolName := ts.toolName
	lifecycle := ts.lifecycle
	tid := turn.turnID
	epoch := turn.epoch
	turn.mu.Unlock()

	if ev.Kind == adapters.EventToolUpdate && ev.Delta != "" {
		_ = d.PublishChatDelta(ctx, sessionID, epoch, itemID, chatjournal.ItemKindToolCall, "tool", tid, ev.Delta)
		return
	}
	d.emitChatWireBatch(sessionID, epoch, []chatjournal.WireItem{{
		ItemID:         itemID,
		Kind:           chatjournal.ItemKindToolCall,
		Role:           "tool",
		TurnItemID:     tid,
		LifecycleState: lifecycle,
		Text:           toolName,
		OutputHead:     outText,
	}}, true)
}

func (d *Daemon) completeLiveTurn(ctx context.Context, svc *chatService, sessionID string, turn *liveTurnState) {
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessionID) {
		return
	}
	d.FlushChatStream(sessionID)

	type toolSnap struct {
		itemID    string
		toolName  string
		output    string
		lifecycle string
	}

	turn.mu.Lock()
	if turn.finished {
		turn.mu.Unlock()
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
	for _, id := range turn.toolOrder {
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
			output:    ts.output.String(),
			lifecycle: lc,
		})
	}
	turn.mu.Unlock()

	if strings.TrimSpace(reasoningText) != "" {
		if reasoningID == "" {
			reasoningID = newDaemonID("think")
		}
		d.persistChatItem(ctx, svc, sessionID, epoch, reasoningID, tid, chatjournal.ItemKindMessage, "reasoning", "completed", reasoningText)
	}
	for _, ts := range tools {
		body := strings.TrimSpace(ts.toolName)
		if ts.output != "" {
			if body != "" {
				body += "\n" + ts.output
			} else {
				body = ts.output
			}
		}
		if strings.TrimSpace(body) == "" {
			continue
		}
		d.persistChatItem(ctx, svc, sessionID, epoch, ts.itemID, tid, chatjournal.ItemKindToolCall, "tool", ts.lifecycle, body)
	}
	if strings.TrimSpace(fullText) != "" {
		d.persistChatItem(ctx, svc, sessionID, epoch, itemID, tid, chatjournal.ItemKindMessage, "assistant", "completed", fullText)
	}
	_ = d.clearActiveTurnState(ctx, svc, sessionID)

	if live, _ := currentLiveSession(svc, sessionID); live != nil {
		if pid := strings.TrimSpace(live.SessionID()); pid != "" {
			updateProviderSessionID(ctx, svc, sessionID, pid)
		}
	}

	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessionID) {
		return
	}
	d.emitChatWireBatch(sessionID, epoch, []chatjournal.WireItem{{
		ItemID:         itemID,
		Kind:           chatjournal.ItemKindMessage,
		Role:           "assistant",
		TurnItemID:     tid,
		LifecycleState: "completed",
		Text:           fullText,
	}}, false)
}

func (d *Daemon) recordLiveTurnFailure(ctx context.Context, svc *chatService, sessionID string, turn *liveTurnState, reason string) {
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessionID) {
		return
	}
	d.FlushChatStream(sessionID)
	turn.mu.Lock()
	if turn.finished {
		turn.mu.Unlock()
		return
	}
	turn.finished = true
	epoch := turn.epoch
	tid := turn.turnID
	turn.mu.Unlock()

	errItemID := newDaemonID("err")
	d.persistChatItem(ctx, svc, sessionID, epoch, errItemID, tid, chatjournal.ItemKindStatus, "system", "failed", reason)
	_ = d.clearActiveTurnState(ctx, svc, sessionID)
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessionID) {
		return
	}
	d.emitChatWireBatch(sessionID, epoch, []chatjournal.WireItem{{
		ItemID:         errItemID,
		Kind:           chatjournal.ItemKindStatus,
		Role:           "system",
		TurnItemID:     tid,
		LifecycleState: "failed",
		Text:           reason,
	}}, false)
}

func (d *Daemon) persistChatItem(
	ctx context.Context,
	svc *chatService,
	sessionID, epoch, itemID, turnID string,
	kind chatjournal.ItemKind,
	role, lifecycle, text string,
) {
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessionID) {
		return
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	if ctx.Err() != nil || d.isChatSessionClosed(svc, sessionID) {
		return
	}
	sess, err := svc.journal.GetSession(ctx, sessionID)
	if err != nil || isSessionRecordClosed(sess) {
		return
	}
	st, err := svc.journal.GetState(ctx, sessionID)
	if err != nil {
		return
	}
	if epoch == "" {
		epoch = st.Epoch
	}
	nextSeq := st.LastSequence + 1
	_ = svc.journal.UpsertItem(ctx, chatjournal.Item{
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
		PayloadJSON:    encodeTextPayload(text),
	})
}

func (d *Daemon) clearActiveTurnState(ctx context.Context, svc *chatService, sessionID string) error {
	_, err := svc.db.ExecContext(
		ctx,
		`UPDATE chat_state SET active_turn_item_id = '', last_activity_at = ? WHERE session_id = ?`,
		chatjournal.FormatTime(time.Now().UTC()), sessionID,
	)
	return err
}

func (d *Daemon) emitChatWireBatch(sessionID, epoch string, items []chatjournal.WireItem, running bool) {
	if d.server == nil {
		return
	}
	_ = d.server.NotifyTopic(chatTopic(sessionID), rpcv1.MethodChatEvent, map[string]any{
		"session_id": sessionID,
		"event": chatjournal.WireEvent{
			Type:        chatjournal.WireEventBatch,
			Epoch:       epoch,
			Items:       items,
			TurnRunning: running,
		},
	})
}

func (d *Daemon) interruptLiveChatSession(ctx context.Context, svc *chatService, sessionID string) {
	if live, _ := currentLiveSession(svc, sessionID); live != nil {
		_ = live.Interrupt(ctx)
	}
}

func detachLiveChatSession(svc *chatService, sessionID string, markClosed bool) adapters.LiveSession {
	svc.liveMu.Lock()
	if markClosed {
		svc.closedSessions[sessionID] = struct{}{}
	}
	if life, ok := svc.liveSessionLife[sessionID]; ok {
		delete(svc.liveSessionLife, sessionID)
		if life.cancel != nil {
			life.cancel()
		}
	}
	entry := svc.liveSessions[sessionID]
	delete(svc.liveSessions, sessionID)
	delete(svc.liveTurns, sessionID)
	svc.liveMu.Unlock()
	if entry != nil {
		return entry.session
	}
	return nil
}

func closeAllLiveChatSessions(svc *chatService) {
	if svc == nil {
		return
	}
	if svc.liveCancel != nil {
		svc.liveCancel()
	}
	svc.liveMu.Lock()
	for _, life := range svc.liveSessionLife {
		if life.cancel != nil {
			life.cancel()
		}
	}
	clear(svc.liveSessionLife)
	sessions := make([]adapters.LiveSession, 0, len(svc.liveSessions))
	for _, entry := range svc.liveSessions {
		if entry != nil && entry.session != nil {
			sessions = append(sessions, entry.session)
		}
	}
	clear(svc.liveSessions)
	clear(svc.liveTurns)
	svc.liveMu.Unlock()

	for _, live := range sessions {
		_ = live.Close(context.Background())
	}
	svc.liveWG.Wait()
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
		mt := attachmentMIMEType(att, nil)
		if strings.HasPrefix(mt, "image/") {
			var encoded string
			if raw, err := readBoundedRegularFile(p, maxChatAttachmentBytes); err == nil {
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
