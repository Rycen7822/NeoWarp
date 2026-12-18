package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/claude"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/codex"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/pi"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type liveTurnState struct {
	mu              sync.Mutex
	epoch           string
	turnID          string
	assistantItemID string
	textBuf         strings.Builder
	reasoningItemID string
	reasoningBuf    strings.Builder
	toolTexts       map[string]*strings.Builder
	finished        bool
}

type liveDispatchInput struct {
	Session        chatjournal.Session
	Epoch          string
	MessageID      string
	Text           string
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

func (d *Daemon) resolveChatAdapter(providerKind string) (adapters.Adapter, error) {
	kind := strings.ToLower(strings.TrimSpace(providerKind))
	if kind == "" {
		kind = "codex"
	}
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

func (d *Daemon) runLiveChatDispatch(svc *chatService, in liveDispatchInput) {
	ctx := svc.liveCtx
	if ctx == nil || ctx.Err() != nil {
		return
	}
	sessID := in.Session.ID
	turn := d.resetLiveTurn(svc, sessID, in.Epoch, "turn-"+in.MessageID)

	live, err := d.openOrGetLiveSession(ctx, svc, in)
	if err != nil {
		d.setSubmissionDispatchState(ctx, svc, sessID, in.Epoch, in.MessageID, "rejected")
		d.recordLiveTurnFailure(ctx, svc, sessID, turn, fmt.Sprintf("start %s adapter failed: %v", in.Session.ProviderKind, err))
		return
	}
	if err := live.Send(ctx, adapters.PromptRequest{
		Text:     in.Text,
		Model:    strings.TrimSpace(in.Model),
		Effort:   strings.TrimSpace(in.Effort),
		Fast:     in.Fast,
		PlanMode: in.PlanMode,
		Steer:    in.Steer,
	}); err != nil {
		d.setSubmissionDispatchState(ctx, svc, sessID, in.Epoch, in.MessageID, "rejected")
		d.recordLiveTurnFailure(ctx, svc, sessID, turn, fmt.Sprintf("send to %s failed: %v", in.Session.ProviderKind, err))
		return
	}
	d.setSubmissionDispatchState(ctx, svc, sessID, in.Epoch, in.MessageID, "accepted")
}

func (d *Daemon) setSubmissionDispatchState(ctx context.Context, svc *chatService, sessionID, epoch, messageID, state string) {
	_, _ = svc.db.ExecContext(
		ctx,
		`UPDATE chat_submissions
		 SET dispatch_state = ?, updated_at = ?
		 WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
		state, chatjournal.FormatTime(time.Now().UTC()), sessionID, epoch, messageID,
	)
}

func (d *Daemon) resetLiveTurn(svc *chatService, sessionID, epoch, turnID string) *liveTurnState {
	t := &liveTurnState{
		epoch:           epoch,
		turnID:          turnID,
		assistantItemID: newDaemonID("asst"),
		toolTexts:       make(map[string]*strings.Builder),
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
		toolTexts:       make(map[string]*strings.Builder),
	}
	svc.liveTurns[sessionID] = t
	return t
}

func (d *Daemon) openOrGetLiveSession(
	ctx context.Context,
	svc *chatService,
	in liveDispatchInput,
) (adapters.LiveSession, error) {
	sessID := in.Session.ID
	svc.liveMu.Lock()
	if existing, ok := svc.liveSessions[sessID]; ok && existing != nil {
		svc.liveMu.Unlock()
		return existing, nil
	}
	svc.liveMu.Unlock()

	svc.liveOpenMu.Lock()
	defer svc.liveOpenMu.Unlock()

	svc.liveMu.Lock()
	if existing, ok := svc.liveSessions[sessID]; ok && existing != nil {
		svc.liveMu.Unlock()
		return existing, nil
	}
	svc.liveMu.Unlock()

	adp, err := d.resolveChatAdapter(in.Session.ProviderKind)
	if err != nil {
		return nil, err
	}
	cwd := strings.TrimSpace(in.Session.WorkspaceDir)
	if cwd == "" {
		cwd = strings.TrimSpace(d.opts.RepoRoot)
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	perm := mapDeliveryPermToAdapter(in.Session.ProviderKind, in.PermissionMode)
	live, err := adp.Open(ctx, adapters.SessionConfig{
		CWD:            cwd,
		SessionID:      strings.TrimSpace(in.Session.ProviderSessionID),
		AccountHome:    strings.TrimSpace(in.Session.AccountHome),
		PermissionMode: perm,
		Model:          strings.TrimSpace(in.Model),
		Effort:         strings.TrimSpace(in.Effort),
		Fast:           in.Fast != nil && *in.Fast,
		PlanMode:       in.PlanMode != nil && *in.PlanMode,
		OnEvent: func(ev adapters.SessionEvent) {
			d.handleLiveAdapterEvent(svc, sessID, in.Epoch, ev)
		},
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			if req.RequiresUserInteraction || req.Kind == "question" {
				return adapters.InboundDecision{
					Allow:  false,
					Cancel: true,
					Reason: "interactive approval or question requires desktop confirmation",
				}, nil
			}
			allow := perm == adapters.PermissionFullAccess || perm == adapters.PermissionOwn
			return adapters.InboundDecision{
				Allow:  allow,
				Reason: "governed by session permission mode",
			}, nil
		},
	})
	if err != nil {
		return nil, err
	}

	svc.liveMu.Lock()
	if ctx.Err() != nil {
		svc.liveMu.Unlock()
		_ = live.Close(context.Background())
		return nil, ctx.Err()
	}
	svc.liveSessions[sessID] = live
	svc.liveMu.Unlock()

	if pid := strings.TrimSpace(live.SessionID()); pid != "" && pid != in.Session.ProviderSessionID {
		now := chatjournal.FormatTime(time.Now().UTC())
		_, _ = svc.db.ExecContext(
			ctx,
			`UPDATE chat_sessions SET provider_session_id = ?, updated_at = ? WHERE id = ?`,
			pid, now, sessID,
		)
	}
	return live, nil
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

func (d *Daemon) handleLiveAdapterEvent(svc *chatService, sessionID, fallbackEpoch string, ev adapters.SessionEvent) {
	ctx := svc.liveCtx
	if ctx == nil || ctx.Err() != nil {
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
		}
		tid := turn.turnID
		epoch := turn.epoch
		itemID := turn.assistantItemID
		turn.mu.Unlock()
		_, _ = svc.db.ExecContext(
			ctx,
			`UPDATE chat_state SET active_turn_item_id = ?, last_activity_at = ? WHERE session_id = ?`,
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
		if ev.Delta == "" {
			return
		}
		turn.mu.Lock()
		if turn.assistantItemID == "" {
			turn.assistantItemID = newDaemonID("asst")
		}
		turn.textBuf.WriteString(ev.Delta)
		itemID := turn.assistantItemID
		tid := turn.turnID
		epoch := turn.epoch
		turn.mu.Unlock()
		_ = d.PublishChatDelta(ctx, sessionID, epoch, itemID, chatjournal.ItemKindMessage, "assistant", tid, ev.Delta)

	case adapters.EventThinkingDelta:
		if ev.Delta == "" {
			return
		}
		turn.mu.Lock()
		if turn.reasoningItemID == "" {
			turn.reasoningItemID = newDaemonID("think")
		}
		turn.reasoningBuf.WriteString(ev.Delta)
		itemID := turn.reasoningItemID
		tid := turn.turnID
		epoch := turn.epoch
		turn.mu.Unlock()
		_ = d.PublishChatDelta(ctx, sessionID, epoch, itemID, chatjournal.ItemKindMessage, "reasoning", tid, ev.Delta)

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
		d.closeLiveChatSession(context.Background(), svc, sessionID)
		d.recordLiveTurnFailure(ctx, svc, sessionID, turn, detail)
	}
}

func (d *Daemon) handleLiveToolEvent(ctx context.Context, sessionID string, turn *liveTurnState, ev adapters.SessionEvent) {
	itemID := strings.TrimSpace(ev.ItemID)
	if itemID == "" {
		itemID = newDaemonID("tool")
	}
	turn.mu.Lock()
	buf, ok := turn.toolTexts[itemID]
	if !ok {
		buf = &strings.Builder{}
		turn.toolTexts[itemID] = buf
	}
	if ev.Delta != "" {
		buf.WriteString(ev.Delta)
	}
	outText := buf.String()
	tid := turn.turnID
	epoch := turn.epoch
	turn.mu.Unlock()

	if ev.Kind == adapters.EventToolUpdate && ev.Delta != "" {
		_ = d.PublishChatDelta(ctx, sessionID, epoch, itemID, chatjournal.ItemKindToolCall, "tool", tid, ev.Delta)
		return
	}
	lifecycle := "running"
	if ev.Kind == adapters.EventToolEnd {
		lifecycle = "completed"
		if ev.IsError {
			lifecycle = "failed"
		}
	}
	d.emitChatWireBatch(sessionID, epoch, []chatjournal.WireItem{{
		ItemID:         itemID,
		Kind:           chatjournal.ItemKindToolCall,
		Role:           "tool",
		TurnItemID:     tid,
		LifecycleState: lifecycle,
		Text:           ev.ToolName,
		OutputHead:     outText,
	}}, true)
}

func (d *Daemon) completeLiveTurn(ctx context.Context, svc *chatService, sessionID string, turn *liveTurnState) {
	d.FlushChatStream(sessionID)

	turn.mu.Lock()
	if turn.finished {
		turn.mu.Unlock()
		return
	}
	turn.finished = true
	fullText := turn.textBuf.String()
	itemID := turn.assistantItemID
	tid := turn.turnID
	epoch := turn.epoch
	turn.mu.Unlock()

	if strings.TrimSpace(fullText) != "" {
		d.persistChatItem(ctx, svc, sessionID, epoch, itemID, tid, chatjournal.ItemKindMessage, "assistant", "completed", fullText)
	}
	d.clearActiveTurnState(ctx, svc, sessionID)

	svc.liveMu.Lock()
	live := svc.liveSessions[sessionID]
	svc.liveMu.Unlock()
	if live != nil {
		if pid := strings.TrimSpace(live.SessionID()); pid != "" {
			_, _ = svc.db.ExecContext(
				ctx,
				`UPDATE chat_sessions SET provider_session_id = ?, updated_at = ? WHERE id = ?`,
				pid, chatjournal.FormatTime(time.Now().UTC()), sessionID,
			)
		}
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
	d.clearActiveTurnState(ctx, svc, sessionID)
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
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	st, err := svc.journal.GetState(ctx, sessionID)
	if err != nil {
		return
	}
	if epoch == "" {
		epoch = st.Epoch
	}
	payloadRaw, _ := json.Marshal(map[string]any{"text": text})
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
		PayloadJSON:    string(payloadRaw),
	})
}

func (d *Daemon) clearActiveTurnState(ctx context.Context, svc *chatService, sessionID string) {
	_, _ = svc.db.ExecContext(
		ctx,
		`UPDATE chat_state SET active_turn_item_id = '', last_activity_at = ? WHERE session_id = ?`,
		chatjournal.FormatTime(time.Now().UTC()), sessionID,
	)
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
	svc.liveMu.Lock()
	live := svc.liveSessions[sessionID]
	svc.liveMu.Unlock()
	if live != nil {
		_ = live.Interrupt(ctx)
	}
}

func (d *Daemon) closeLiveChatSession(ctx context.Context, svc *chatService, sessionID string) {
	svc.liveMu.Lock()
	live := svc.liveSessions[sessionID]
	delete(svc.liveSessions, sessionID)
	delete(svc.liveTurns, sessionID)
	svc.liveMu.Unlock()
	if live != nil {
		_ = live.Close(ctx)
	}
}

func closeAllLiveChatSessions(svc *chatService) {
	if svc == nil {
		return
	}
	if svc.liveCancel != nil {
		svc.liveCancel()
	}
	svc.liveMu.Lock()
	sessions := make([]adapters.LiveSession, 0, len(svc.liveSessions))
	for _, live := range svc.liveSessions {
		if live != nil {
			sessions = append(sessions, live)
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
