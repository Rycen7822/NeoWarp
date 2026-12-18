package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/attachments"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type streamItemMeta struct {
	kind       chatjournal.ItemKind
	role       string
	turnItemID string
}

type chatSessionStream struct {
	mu        sync.Mutex
	sessionID string
	epoch     string
	meta      map[string]streamItemMeta
	encoder   *chatjournal.TextAppendEncoder
	coalescer *chatjournal.DeltaCoalescer
}

type chatService struct {
	db          *sql.DB
	journal     *chatjournal.Store
	delivery    *delivery.Manager
	attachments *attachments.Store
	catalog     *catalog.Service
	checkpoints *checkpoints.Service
	rewinder    *checkpoints.RewindOrchestrator

	streamMu     sync.Mutex
	streams      map[string]*chatSessionStream
	liveMu       sync.Mutex
	liveSessions map[string]adapters.LiveSession
	sendMu       sync.Mutex
}

func (s *chatService) Close() {
	s.streamMu.Lock()
	streams := make([]*chatSessionStream, 0, len(s.streams))
	for _, st := range s.streams {
		streams = append(streams, st)
	}
	clear(s.streams)
	s.streamMu.Unlock()

	for _, st := range streams {
		st.coalescer.Close()
	}
}

func chatTopic(sessionID string) string {
	return "chat:" + strings.TrimSpace(sessionID)
}

func (d *Daemon) ensureChatService(ctx context.Context) (*chatService, error) {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.chatSvc != nil {
		return d.chatSvc, nil
	}
	db, err := d.ensureLazyDBLocked(ctx)
	if err != nil {
		return nil, err
	}
	js, err := chatjournal.NewStore(chatjournal.StoreOptions{Writer: db, Reader: db})
	if err != nil {
		return nil, err
	}
	dm, err := delivery.NewManager(delivery.ManagerOptions{DB: db})
	if err != nil {
		return nil, err
	}
	att, err := attachments.NewStore(attachments.StoreOptions{
		RootDir: filepath.Join(d.cfg.DataDir, "chat-attachments"),
		DB:      db,
	})
	if err != nil {
		return nil, err
	}
	cat, err := catalog.NewService(catalog.ServiceOptions{DB: db})
	if err != nil {
		return nil, err
	}
	cpSvc, err := checkpoints.NewService(checkpoints.ServiceOptions{DB: db})
	if err != nil {
		return nil, err
	}
	rw, err := checkpoints.NewRewindOrchestrator(db, cpSvc, nil)
	if err != nil {
		return nil, err
	}
	d.chatSvc = &chatService{
		db:           db,
		journal:      js,
		delivery:     dm,
		attachments:  att,
		catalog:      cat,
		checkpoints:  cpSvc,
		rewinder:     rw,
		streams:      make(map[string]*chatSessionStream),
		liveSessions: make(map[string]adapters.LiveSession),
	}
	return d.chatSvc, nil
}

func (d *Daemon) registerChatMethods() {
	d.server.Register(rpcv1.MethodChatSessionCreate, d.handleChatSessionCreate)
	d.server.Register(rpcv1.MethodChatSessionList, d.handleChatSessionList)
	d.server.Register(rpcv1.MethodChatSessionGet, d.handleChatSessionGet)
	d.server.Register(rpcv1.MethodChatSessionClose, d.handleChatSessionClose)
	d.server.Register(rpcv1.MethodChatSessionSend, d.handleChatSessionSend)
	d.server.Register(rpcv1.MethodChatSessionSteer, d.handleChatSessionSteer)
	d.server.Register(rpcv1.MethodChatSessionStop, d.handleChatSessionStop)
	d.server.Register(rpcv1.MethodChatSessionRewind, d.handleChatSessionRewind)
	d.server.Register(rpcv1.MethodChatSessionFork, d.handleChatSessionFork)
	d.server.Register(rpcv1.MethodChatSessionHandoff, d.handleChatSessionHandoff)
	d.server.Register(rpcv1.MethodChatHistoryPage, d.handleChatHistoryPage)
	d.server.Register(rpcv1.MethodChatQueueList, d.handleChatQueueList)
	d.server.Register(rpcv1.MethodChatQueueEdit, d.handleChatQueueEdit)
	d.server.Register(rpcv1.MethodChatQueueReorder, d.handleChatQueueReorder)
	d.server.Register(rpcv1.MethodChatQueueRemove, d.handleChatQueueRemove)
	d.server.Register(rpcv1.MethodChatQueueSendAll, d.handleChatQueueSendAll)
	d.server.Register(rpcv1.MethodChatQueueResume, d.handleChatQueueResume)
	d.server.Register(rpcv1.MethodChatModelsList, d.handleChatModelsList)
	d.server.Register(rpcv1.MethodChatSubscribe, d.handleChatSubscribe)
	d.server.Register(rpcv1.MethodChatUnsubscribe, d.handleChatUnsubscribe)
}

func (d *Daemon) getOrCreateChatStream(svc *chatService, sessionID, epoch string) *chatSessionStream {
	svc.streamMu.Lock()
	defer svc.streamMu.Unlock()
	if st, ok := svc.streams[sessionID]; ok {
		if epoch != "" {
			st.mu.Lock()
			st.epoch = epoch
			st.mu.Unlock()
		}
		return st
	}
	st := &chatSessionStream{
		sessionID: sessionID,
		epoch:     epoch,
		meta:      make(map[string]streamItemMeta),
		encoder: chatjournal.NewTextAppendEncoder(chatjournal.TextAppendCaps{
			TextAppend:       true,
			ToolOutputAppend: true,
		}),
	}
	st.coalescer = chatjournal.NewDeltaCoalescer(chatjournal.DeltaCoalescerOptions{
		Window: chatjournal.DefaultCoalesceWindow,
		Emit: func(itemID string, snap chatjournal.DeltaSnapshot) bool {
			st.mu.Lock()
			meta := st.meta[itemID]
			curEpoch := st.epoch
			wire := chatjournal.WireItem{
				ItemID:         itemID,
				Kind:           meta.kind,
				Role:           meta.role,
				TurnItemID:     meta.turnItemID,
				LifecycleState: "running",
			}
			if wire.Kind == chatjournal.ItemKindToolCall {
				wire.OutputHead = snap.Text
			} else {
				wire.Text = snap.Text
			}
			encoded := st.encoder.Encode(chatjournal.WireEvent{
				Type:        chatjournal.WireEventBatch,
				Epoch:       curEpoch,
				Items:       []chatjournal.WireItem{wire},
				TurnRunning: true,
			})
			st.mu.Unlock()
			_ = d.server.NotifyTopic(chatTopic(sessionID), rpcv1.MethodChatEvent, map[string]any{
				"session_id": sessionID,
				"event":      encoded,
			})
			return true
		},
	})
	svc.streams[sessionID] = st
	return st
}

// PublishChatDelta appends streaming text for a chat item into the session's
// 60ms coalescer and emits textAppend/toolOutputAppend frames to subscribed clients.
func (d *Daemon) PublishChatDelta(
	ctx context.Context,
	sessionID, epoch, itemID string,
	kind chatjournal.ItemKind,
	role, turnItemID, delta string,
) error {
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(itemID) == "" {
		return invalidParamsErr(errors.New("session_id and item_id are required"))
	}
	if epoch == "" {
		st, gerr := svc.journal.GetState(ctx, sessionID)
		if gerr != nil {
			return mapChatError(gerr)
		}
		epoch = st.Epoch
	}
	if kind == "" {
		kind = chatjournal.ItemKindMessage
	}
	if kind == chatjournal.ItemKindMessage && role == "" {
		role = "assistant"
	}
	stream := d.getOrCreateChatStream(svc, sessionID, epoch)
	stream.mu.Lock()
	stream.epoch = epoch
	stream.meta[itemID] = streamItemMeta{kind: kind, role: role, turnItemID: turnItemID}
	stream.mu.Unlock()
	if !stream.coalescer.Append(itemID, delta) {
		return &rpcv1.Error{Code: rpcv1.CodeResourceExhausted, Message: "chat stream backpressure limit reached"}
	}
	return nil
}

// FlushChatStream synchronously flushes buffered deltas for sessionID before lifecycle transitions.
func (d *Daemon) FlushChatStream(sessionID string) {
	d.svcMu.Lock()
	svc := d.chatSvc
	d.svcMu.Unlock()
	if svc == nil {
		return
	}
	svc.streamMu.Lock()
	st := svc.streams[sessionID]
	svc.streamMu.Unlock()
	if st != nil {
		st.coalescer.FlushAll()
	}
}

func (d *Daemon) handleChatSessionCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID                string `json:"id,omitempty"`
		WorkspaceDir      string `json:"workspace_dir"`
		ProviderKind      string `json:"provider_kind"`
		ProviderSessionID string `json:"provider_session_id,omitempty"`
		AccountHome       string `json:"account_home,omitempty"`
		Title             string `json:"title,omitempty"`
		Epoch             string `json:"epoch,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	if strings.TrimSpace(params.ID) == "" {
		params.ID = newDaemonID("chat")
	}
	if strings.TrimSpace(params.Epoch) == "" {
		params.Epoch = "epoch-1"
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	sess := chatjournal.Session{
		ID:                strings.TrimSpace(params.ID),
		WorkspaceDir:      strings.TrimSpace(params.WorkspaceDir),
		ProviderKind:      strings.TrimSpace(params.ProviderKind),
		ProviderSessionID: strings.TrimSpace(params.ProviderSessionID),
		AccountHome:       strings.TrimSpace(params.AccountHome),
		Title:             strings.TrimSpace(params.Title),
	}
	if err := svc.journal.CreateSession(ctx, sess, strings.TrimSpace(params.Epoch)); err != nil {
		return nil, mapChatError(err)
	}
	created, err := svc.journal.GetSession(ctx, sess.ID)
	if err != nil {
		return nil, mapChatError(err)
	}
	state, err := svc.journal.GetState(ctx, sess.ID)
	if err != nil {
		return nil, mapChatError(err)
	}
	return map[string]any{"session": created, "state": state}, nil
}

func (d *Daemon) handleChatSessionList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		WorkspaceDir  string `json:"workspace_dir,omitempty"`
		IncludeClosed bool   `json:"include_closed,omitempty"`
		Limit         int    `json:"limit,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	limit := params.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var where []string
	var args []any
	if ws := strings.TrimSpace(params.WorkspaceDir); ws != "" {
		where = append(where, "workspace_dir = ?")
		args = append(args, ws)
	}
	if !params.IncludeClosed {
		where = append(where, "closed_at IS NULL")
	}
	query := `
		SELECT id, workspace_dir, provider_kind, provider_session_id, adopted_native_id,
		       account_home, runtime_fence, claim_status, owner_pid, owner_started_at,
		       lease_expires_at, forked_from_session_id, forked_through_item_id,
		       provider_handoff_json, title, created_at, updated_at, closed_at
		FROM chat_sessions`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY updated_at DESC, id ASC LIMIT ?"
	args = append(args, limit)

	rows, err := svc.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	sessions := []chatjournal.Session{}
	for rows.Next() {
		var out chatjournal.Session
		var forkedFrom, closedAt sql.NullString
		var createdRaw, updatedRaw string
		if err := rows.Scan(
			&out.ID, &out.WorkspaceDir, &out.ProviderKind, &out.ProviderSessionID, &out.AdoptedNativeID,
			&out.AccountHome, &out.RuntimeFence, &out.ClaimStatus, &out.OwnerPID, &out.OwnerStartedAt,
			&out.LeaseExpiresAt, &forkedFrom, &out.ForkedThroughItemID,
			&out.ProviderHandoffJSON, &out.Title, &createdRaw, &updatedRaw, &closedAt,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out.ForkedFromSessionID = forkedFrom.String
		out.CreatedAt = chatjournal.ParseTime(createdRaw)
		out.UpdatedAt = chatjournal.ParseTime(updatedRaw)
		if closedAt.Valid && closedAt.String != "" {
			t := chatjournal.ParseTime(closedAt.String)
			out.ClosedAt = &t
		}
		sessions = append(sessions, out)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return map[string]any{"sessions": sessions}, nil
}

func (d *Daemon) handleChatSessionGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	sess, err := svc.journal.GetSession(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	state, err := svc.journal.GetState(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	return map[string]any{"session": sess, "state": state}, nil
}

func (d *Daemon) handleChatSessionClose(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	d.FlushChatStream(params.SessionID)
	now := chatjournal.FormatTime(time.Now().UTC())
	res, err := svc.db.ExecContext(ctx, `
		UPDATE chat_sessions SET claim_status = 'closed', closed_at = ?, updated_at = ?
		WHERE id = ?`, now, now, params.SessionID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, mapChatError(chatjournal.ErrNotFound)
	}
	svc.streamMu.Lock()
	if st, ok := svc.streams[params.SessionID]; ok {
		delete(svc.streams, params.SessionID)
		st.coalescer.Close()
	}
	svc.streamMu.Unlock()
	return map[string]any{"ok": true, "session_id": params.SessionID}, nil
}

func (d *Daemon) handleChatSessionSend(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.dispatchChatSend(ctx, raw, false)
}

func (d *Daemon) handleChatSessionSteer(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.dispatchChatSend(ctx, raw, true)
}

func (d *Daemon) dispatchChatSend(ctx context.Context, raw json.RawMessage, forceSteer bool) (any, error) {
	var params struct {
		SessionID              string                  `json:"session_id"`
		MessageID              string                  `json:"message_id,omitempty"`
		Text                   string                  `json:"text"`
		PayloadJSON            string                  `json:"payload_json,omitempty"`
		Mode                   delivery.Mode           `json:"mode,omitempty"`
		TargetAgent            string                  `json:"target_agent,omitempty"`
		RequestedPermission    delivery.PermissionMode `json:"permission_mode,omitempty"`
		TargetSupportsApproval *bool                   `json:"target_supports_approval,omitempty"`
		OptionsJSON            string                  `json:"options_json,omitempty"`
		ChildReady             bool                    `json:"child_ready,omitempty"`
		Stopping               bool                    `json:"stopping,omitempty"`
		SteerIntoTurnItemID    string                  `json:"steer_into_turn_item_id,omitempty"`
		ForceQueue             bool                    `json:"force_queue,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	sess, err := svc.journal.GetSession(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if err := requireOpenChatSession(sess); err != nil {
		return nil, err
	}
	state, err := svc.journal.GetState(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	msgID := strings.TrimSpace(params.MessageID)
	if msgID == "" {
		msgID = newDaemonID("msg")
	}
	payloadJSON := strings.TrimSpace(params.PayloadJSON)
	if payloadJSON == "" {
		if strings.TrimSpace(params.Text) == "" {
			return nil, invalidParamsErr(errors.New("text or payload_json is required"))
		}
		b, _ := json.Marshal(map[string]any{"text": params.Text})
		payloadJSON = string(b)
	}
	mode := params.Mode
	if forceSteer {
		mode = delivery.ModeSteer
	}
	if mode == "" {
		mode = delivery.ModeQueue
	}
	steerTurn := params.SteerIntoTurnItemID
	if forceSteer && steerTurn == "" {
		steerTurn = state.ActiveTurnItemID
	}
	targetAgent := strings.TrimSpace(params.TargetAgent)
	targetSupportsApproval := agentSupportsApproval(targetAgent)
	if params.TargetSupportsApproval != nil {
		targetSupportsApproval = *params.TargetSupportsApproval
	}
	res, err := svc.delivery.AdmitSend(ctx, delivery.SendRequest{
		SessionID:              sess.ID,
		Epoch:                  state.Epoch,
		MessageID:              msgID,
		Text:                   params.Text,
		PayloadJSON:            payloadJSON,
		Mode:                   mode,
		TargetAgent:            targetAgent,
		CurrentAgent:           sess.ProviderKind,
		RequestedPermission:    params.RequestedPermission,
		TargetSupportsApproval: targetSupportsApproval,
		OptionsJSON:            params.OptionsJSON,
		ChildReady:             params.ChildReady,
		Stopping:               params.Stopping,
		SteerIntoTurnItemID:    steerTurn,
		ForceQueue:             params.ForceQueue,
	})
	if err != nil {
		return nil, mapChatError(err)
	}
	if res.Outcome == delivery.AdmissionImmediate {
		nextSeq := state.LastSequence + 1
		if err := svc.journal.UpsertItem(ctx, chatjournal.Item{
			SessionID:      sess.ID,
			Epoch:          state.Epoch,
			ItemID:         msgID,
			Ordinal:        nextSeq,
			Revision:       1,
			Sequence:       nextSeq,
			TurnItemID:     res.SteerTurnItemID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "user",
			LifecycleState: "completed",
			PayloadJSON:    payloadJSON,
		}); err != nil {
			return nil, mapChatError(err)
		}
	}
	return map[string]any{
		"session_id": sess.ID,
		"epoch":      state.Epoch,
		"message_id": msgID,
		"admission":  res,
	}, nil
}

func (d *Daemon) handleChatSessionStop(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	sess, err := svc.journal.GetSession(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if err := requireOpenChatSession(sess); err != nil {
		return nil, err
	}
	state, err := svc.journal.GetState(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	d.FlushChatStream(params.SessionID)
	if _, err := svc.db.ExecContext(ctx, `
		UPDATE chat_state SET active_turn_item_id = '', last_activity_at = ?
		WHERE session_id = ?`, chatjournal.FormatTime(time.Now().UTC()), params.SessionID); err != nil {
		return nil, err
	}
	if err := svc.delivery.SetPause(ctx, params.SessionID, delivery.PauseEntry{
		Reason:   delivery.PauseStopped,
		Sequence: state.LastSequence,
	}); err != nil {
		return nil, mapChatError(err)
	}
	return map[string]any{"ok": true, "session_id": params.SessionID, "paused": string(delivery.PauseStopped)}, nil
}

func (d *Daemon) handleChatSessionRewind(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID     string `json:"session_id"`
		OperationID   string `json:"operation_id,omitempty"`
		CallerKey     string `json:"caller_key,omitempty"`
		ItemID        string `json:"item_id"`
		ExpectedEpoch string `json:"expected_epoch,omitempty"`
		RestoreFiles  bool   `json:"restore_files,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.ItemID) == "" {
		return nil, invalidParamsErr(errors.New("session_id and item_id are required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	sess, err := svc.journal.GetSession(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if err := requireOpenChatSession(sess); err != nil {
		return nil, err
	}
	opID := strings.TrimSpace(params.OperationID)
	if opID == "" {
		opID = newDaemonID("rew")
	}
	callerKey := strings.TrimSpace(params.CallerKey)
	if callerKey == "" {
		callerKey = "rpc"
	}
	d.FlushChatStream(params.SessionID)
	res, err := svc.rewinder.ExecuteRewind(ctx, checkpoints.RewindRequest{
		OperationID:   opID,
		CallerKey:     callerKey,
		SessionID:     params.SessionID,
		ItemID:        params.ItemID,
		ExpectedEpoch: params.ExpectedEpoch,
		RestoreFiles:  params.RestoreFiles,
	}, checkpoints.RewindHooks{
		RevertProvider: func(rctx context.Context, rec checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
			return d.revertChatProvider(rctx, svc, rec)
		},
	})
	if err != nil {
		return nil, mapChatError(err)
	}
	return res, nil
}

func (d *Daemon) revertChatProvider(
	ctx context.Context,
	svc *chatService,
	rec checkpoints.RewindRecord,
) (checkpoints.RewindProviderOutcome, error) {
	if d.opts.RevertProvider != nil {
		return d.opts.RevertProvider(ctx, rec)
	}
	svc.liveMu.Lock()
	live := svc.liveSessions[rec.SessionID]
	svc.liveMu.Unlock()
	if live != nil {
		type turnReverter interface {
			Revert(ctx context.Context, turnID string) error
		}
		if rev, ok := live.(turnReverter); ok {
			var turnID string
			_ = svc.db.QueryRowContext(ctx, `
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
		svc.liveMu.Lock()
		if svc.liveSessions[rec.SessionID] == live {
			delete(svc.liveSessions, rec.SessionID)
		}
		svc.liveMu.Unlock()
	}
	sess, err := svc.journal.GetSession(ctx, rec.SessionID)
	if err != nil {
		return checkpoints.RewindProviderOutcome{OK: false}, err
	}
	if sess.ProviderSessionID != "" {
		now := chatjournal.FormatTime(time.Now().UTC())
		if _, err := svc.db.ExecContext(ctx, `
			UPDATE chat_sessions
			SET provider_session_id = '', claim_status = 'idle', owner_pid = 0, updated_at = ?
			WHERE id = ?`, now, rec.SessionID,
		); err != nil {
			return checkpoints.RewindProviderOutcome{OK: false}, err
		}
	}
	return checkpoints.RewindProviderOutcome{OK: true}, nil
}

func (d *Daemon) handleChatSessionFork(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SourceSessionID string           `json:"source_session_id"`
		NewSessionID    string           `json:"new_session_id,omitempty"`
		ThroughItemID   string           `json:"through_item_id"`
		PreferredTier   handoff.ForkTier `json:"preferred_tier,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SourceSessionID) == "" ||
		strings.TrimSpace(params.ThroughItemID) == "" {
		return nil, invalidParamsErr(errors.New("source_session_id and through_item_id are required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	sess, err := svc.journal.GetSession(ctx, params.SourceSessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if err := requireOpenChatSession(sess); err != nil {
		return nil, err
	}
	newID := strings.TrimSpace(params.NewSessionID)
	if newID == "" {
		newID = newDaemonID("chat")
	}
	tier := params.PreferredTier
	if tier == "" {
		tier = handoff.ForkTierPortable
	}
	res, err := handoff.ExecuteFork(ctx, svc.db, nil, handoff.ForkRequest{
		SourceSessionID: params.SourceSessionID,
		NewSessionID:    newID,
		ThroughItemID:   params.ThroughItemID,
		Capability: handoff.ForkCapability{
			Preferred:             tier,
			AllowPortableFallback: true,
		},
	})
	if err != nil {
		return nil, mapChatError(err)
	}
	return res, nil
}

func (d *Daemon) handleChatSessionHandoff(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID              string                  `json:"session_id"`
		TargetAgent            string                  `json:"target_agent"`
		TargetModel            string                  `json:"target_model,omitempty"`
		RequestedPermission    delivery.PermissionMode `json:"permission_mode,omitempty"`
		TargetSupportsApproval *bool                   `json:"target_supports_approval,omitempty"`
		Commit                 bool                    `json:"commit,omitempty"`
		NewProviderSessionID   string                  `json:"new_provider_session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.TargetAgent) == "" {
		return nil, invalidParamsErr(errors.New("session_id and target_agent are required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	sess, err := svc.journal.GetSession(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if err := requireOpenChatSession(sess); err != nil {
		return nil, err
	}
	state, err := svc.journal.GetState(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	targetAgent := strings.TrimSpace(params.TargetAgent)
	supportsApproval := agentSupportsApproval(targetAgent)
	if params.TargetSupportsApproval != nil {
		supportsApproval = *params.TargetSupportsApproval
	}
	sw, err := handoff.PrepareHarnessSwitch(ctx, svc.db, nil, handoff.HarnessSwitchRequest{
		SessionID:              params.SessionID,
		TargetProvider:         targetAgent,
		TargetModel:            strings.TrimSpace(params.TargetModel),
		RequestedPermission:    params.RequestedPermission,
		TargetSupportsApproval: supportsApproval,
	})
	if err != nil {
		return nil, mapChatError(err)
	}
	autoResumed, err := svc.delivery.AutoResumeUsageLimitOnAgentSwitch(
		ctx, params.SessionID, sw.FromProvider, sw.ToProvider, state.LastSequence,
	)
	if err != nil {
		return nil, mapChatError(err)
	}
	if params.Commit {
		if err := handoff.CommitHarnessSwitch(
			ctx, svc.db, nil, params.SessionID, strings.TrimSpace(params.NewProviderSessionID),
		); err != nil {
			return nil, mapChatError(err)
		}
	}
	return map[string]any{
		"session_id":        params.SessionID,
		"from_agent":        sw.FromProvider,
		"target_agent":      sw.ToProvider,
		"effective_mode":    sw.EffectiveMode,
		"restored_original": sw.RestoredOriginal,
		"divider_item_id":   sw.DividerItemID,
		"context_required":  sw.ContextRequired,
		"auto_resumed":      autoResumed,
	}, nil
}

func (d *Daemon) handleChatHistoryPage(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID      string `json:"session_id"`
		Epoch          string `json:"epoch,omitempty"`
		BeforeSequence int64  `json:"before_sequence,omitempty"`
		Limit          int    `json:"limit,omitempty"`
		BudgetBytes    int    `json:"budget_bytes,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	page, err := svc.journal.ReadHistoryPage(ctx, params.SessionID, chatjournal.HistoryPageRequest{
		Epoch:          params.Epoch,
		BeforeSequence: params.BeforeSequence,
		Limit:          params.Limit,
		BudgetBytes:    params.BudgetBytes,
	})
	if err != nil {
		return nil, mapChatError(err)
	}
	return page, nil
}

func (d *Daemon) handleChatQueueList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
		Epoch     string `json:"epoch,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	cards, err := listQueueCards(ctx, svc.db, params.SessionID, epoch)
	if err != nil {
		return nil, err
	}
	rev, err := svc.delivery.QueueRevision(ctx, params.SessionID, epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	return map[string]any{
		"session_id":     params.SessionID,
		"epoch":          epoch,
		"queue_revision": rev,
		"cards":          cards,
	}, nil
}

func (d *Daemon) handleChatQueueEdit(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID              string                  `json:"session_id"`
		Epoch                  string                  `json:"epoch,omitempty"`
		MessageID              string                  `json:"message_id"`
		OwnerID                string                  `json:"owner_id,omitempty"`
		CallerKey              string                  `json:"caller_key,omitempty"`
		EditID                 string                  `json:"edit_id,omitempty"`
		Text                   *string                 `json:"text,omitempty"`
		PayloadJSON            *string                 `json:"payload_json,omitempty"`
		TargetAgent            *string                 `json:"target_agent,omitempty"`
		OptionsJSON            *string                 `json:"options_json,omitempty"`
		RequestedPermission    delivery.PermissionMode `json:"permission_mode,omitempty"`
		TargetSupportsApproval *bool                   `json:"target_supports_approval,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.MessageID) == "" {
		return nil, invalidParamsErr(errors.New("session_id and message_id are required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()

	sess, err := svc.journal.GetSession(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if err := requireOpenChatSession(sess); err != nil {
		return nil, err
	}
	epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	payloadPtr := params.PayloadJSON
	if payloadPtr == nil && params.Text != nil {
		b, _ := json.Marshal(map[string]any{"text": *params.Text})
		encoded := string(b)
		payloadPtr = &encoded
	}
	supportsApproval := true
	if params.TargetSupportsApproval != nil {
		supportsApproval = *params.TargetSupportsApproval
	} else if params.TargetAgent != nil && strings.TrimSpace(*params.TargetAgent) != "" {
		supportsApproval = agentSupportsApproval(strings.TrimSpace(*params.TargetAgent))
	}
	res, err := svc.delivery.EditQueuedCard(ctx, delivery.EditQueuedCardRequest{
		SessionID:              params.SessionID,
		Epoch:                  epoch,
		MessageID:              params.MessageID,
		OwnerID:                params.OwnerID,
		CallerKey:              params.CallerKey,
		EditID:                 params.EditID,
		PayloadJSON:            payloadPtr,
		TargetAgent:            params.TargetAgent,
		OptionsJSON:            params.OptionsJSON,
		RequestedPermission:    params.RequestedPermission,
		TargetSupportsApproval: supportsApproval,
	})
	if err != nil {
		return nil, mapChatError(err)
	}
	return map[string]any{
		"ok":             true,
		"message_id":     params.MessageID,
		"queue_revision": res.QueueRevision,
		"effective_mode": res.EffectiveMode,
	}, nil
}

func (d *Daemon) handleChatQueueReorder(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID  string   `json:"session_id"`
		Epoch      string   `json:"epoch,omitempty"`
		MessageIDs []string `json:"message_ids"`
	}
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		len(params.MessageIDs) == 0 {
		return nil, invalidParamsErr(errors.New("session_id and message_ids are required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()

	epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	tx, err := svc.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := chatjournal.FormatTime(time.Now().UTC())
	if err := purgeExpiredQueueEditLeasesTx(ctx, tx, params.SessionID, epoch, now); err != nil {
		return nil, err
	}
	if blocked, err := hasAnyActiveEditLeaseTx(ctx, tx, params.SessionID, epoch, now); err != nil {
		return nil, err
	} else if blocked {
		return nil, mapChatError(delivery.ErrQueueEditLeaseActive)
	}

	existing, err := listQueueCardsTx(ctx, tx, params.SessionID, epoch)
	if err != nil {
		return nil, err
	}
	present := make(map[string]struct{}, len(existing))
	for _, c := range existing {
		present[c.MessageID] = struct{}{}
	}
	ordered := make([]string, 0, len(existing))
	seen := make(map[string]struct{}, len(existing))
	for _, id := range params.MessageIDs {
		if _, ok := present[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ordered = append(ordered, id)
	}
	for _, c := range existing {
		if _, dup := seen[c.MessageID]; !dup {
			ordered = append(ordered, c.MessageID)
		}
	}
	for i, id := range ordered {
		res, err := tx.ExecContext(ctx, `
			UPDATE chat_queue_cards SET position = ?
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND state IN ('waiting', 'editing')`,
			float64(i+1), params.SessionID, epoch, id,
		)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, mapChatError(delivery.ErrNotFound)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	rev, err := svc.delivery.QueueRevision(ctx, params.SessionID, epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	return map[string]any{"ok": true, "queue_revision": rev}, nil
}

func (d *Daemon) handleChatQueueRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
		Epoch     string `json:"epoch,omitempty"`
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.MessageID) == "" {
		return nil, invalidParamsErr(errors.New("session_id and message_id are required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()

	epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	tx, err := svc.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := chatjournal.FormatTime(time.Now().UTC())
	if err := purgeExpiredQueueEditLeasesTx(ctx, tx, params.SessionID, epoch, now); err != nil {
		return nil, err
	}
	if blocked, err := hasConflictingEditLeaseTx(
		ctx, tx, params.SessionID, epoch, params.MessageID, "", "", "", now,
	); err != nil {
		return nil, err
	} else if blocked {
		return nil, mapChatError(delivery.ErrQueueEditLeaseActive)
	}
	res, err := tx.ExecContext(ctx, `
		DELETE FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND message_id = ? AND state IN ('waiting', 'editing')`,
		params.SessionID, epoch, params.MessageID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, mapChatError(delivery.ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	rev, err := svc.delivery.QueueRevision(ctx, params.SessionID, epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	return map[string]any{"ok": true, "message_id": params.MessageID, "queue_revision": rev}, nil
}

func (d *Daemon) handleChatQueueSendAll(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID        string   `json:"session_id"`
		Epoch            string   `json:"epoch,omitempty"`
		ClientOpID       string   `json:"client_op_id,omitempty"`
		ExpectedRevision string   `json:"expected_revision"`
		MessageIDs       []string `json:"message_ids,omitempty"`
		LiveTurnItemID   string   `json:"live_turn_item_id,omitempty"`
		ChildReady       bool     `json:"child_ready,omitempty"`
		Stopping         bool     `json:"stopping,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.ExpectedRevision) == "" {
		return nil, invalidParamsErr(errors.New("session_id and expected_revision are required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	sess, err := svc.journal.GetSession(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if err := requireOpenChatSession(sess); err != nil {
		return nil, err
	}
	epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	opID := strings.TrimSpace(params.ClientOpID)
	if opID == "" {
		opID = newDaemonID("sendall")
	}
	res, err := svc.delivery.SendAll(ctx, delivery.SendAllRequest{
		SessionID:           params.SessionID,
		Epoch:               epoch,
		ClientOpID:          opID,
		ExpectedRevision:    params.ExpectedRevision,
		MessageIDs:          params.MessageIDs,
		LiveTurnItemID:      params.LiveTurnItemID,
		CurrentAgent:        sess.ProviderKind,
		ChildReady:          params.ChildReady,
		Stopping:            params.Stopping,
		TargetApprovalCheck: agentSupportsApproval,
	})
	if err != nil {
		return nil, mapChatError(err)
	}
	return res, nil
}

func (d *Daemon) handleChatQueueResume(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
		Epoch     string `json:"epoch,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	svc.sendMu.Lock()
	defer svc.sendMu.Unlock()
	sess, err := svc.journal.GetSession(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if err := requireOpenChatSession(sess); err != nil {
		return nil, err
	}
	state, err := svc.journal.GetState(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	epoch := params.Epoch
	if epoch == "" {
		epoch = state.Epoch
	}
	if err := svc.delivery.ResumeQueue(ctx, params.SessionID, epoch, state.LastSequence); err != nil {
		return nil, mapChatError(err)
	}
	rev, err := svc.delivery.QueueRevision(ctx, params.SessionID, epoch)
	if err != nil {
		return nil, mapChatError(err)
	}
	return map[string]any{"ok": true, "session_id": params.SessionID, "queue_revision": rev}, nil
}

func (d *Daemon) handleChatModelsList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ScopeKey   string `json:"scope_key,omitempty"`
		AgentKind  string `json:"agent_kind"`
		AccountKey string `json:"account_key,omitempty"`
		InputStamp string `json:"input_stamp,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.AgentKind) == "" {
		return nil, invalidParamsErr(errors.New("agent_kind is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	scopeKey := strings.TrimSpace(params.ScopeKey)
	if scopeKey == "" {
		scopeKey = strings.TrimSpace(params.AgentKind)
	}
	scope := catalog.Scope{
		ScopeKey:   scopeKey,
		AccountKey: strings.TrimSpace(params.AccountKey),
		AgentKind:  strings.TrimSpace(params.AgentKind),
		InputStamp: strings.TrimSpace(params.InputStamp),
	}
	entry, err := svc.catalog.GetOrProbe(ctx, scope, d.opts.CatalogProbe)
	if err != nil {
		if errors.Is(err, catalog.ErrInvalidArgument) && d.opts.CatalogProbe == nil {
			return catalog.Entry{
				ScopeKey:  scope.ScopeKey,
				AgentKind: scope.AgentKind,
				Status:    catalog.StatusUnavailable,
				Models:    []catalog.ModelInfo{},
			}, nil
		}
		return nil, mapChatError(err)
	}
	return entry, nil
}

func (d *Daemon) handleChatSubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	state, err := svc.journal.GetState(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	topic := chatTopic(params.SessionID)
	if err := d.server.SubscribeConn(ctx, topic); err != nil {
		if errors.Is(err, ipc.ErrNoConnInContext) {
			return nil, invalidParamsErr(err)
		}
		return nil, err
	}
	svc.streamMu.Lock()
	if st, ok := svc.streams[params.SessionID]; ok {
		st.mu.Lock()
		st.encoder = chatjournal.NewTextAppendEncoder(chatjournal.TextAppendCaps{
			TextAppend:       true,
			ToolOutputAppend: true,
		})
		st.mu.Unlock()
	}
	svc.streamMu.Unlock()
	return map[string]any{
		"ok":                 true,
		"session_id":         params.SessionID,
		"topic":              topic,
		"epoch":              state.Epoch,
		"last_sequence":      state.LastSequence,
		"text_append":        true,
		"tool_output_append": true,
	}, nil
}

func (d *Daemon) handleChatUnsubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	topic := chatTopic(params.SessionID)
	if err := d.server.UnsubscribeConn(ctx, topic); err != nil {
		if errors.Is(err, ipc.ErrNoConnInContext) {
			return nil, invalidParamsErr(err)
		}
		return nil, err
	}
	return map[string]any{"ok": true, "session_id": params.SessionID, "topic": topic}, nil
}

func resolveChatEpoch(ctx context.Context, svc *chatService, sessionID, explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit), nil
	}
	st, err := svc.journal.GetState(ctx, sessionID)
	if err != nil {
		return "", err
	}
	return st.Epoch, nil
}

func listQueueCards(ctx context.Context, db *sql.DB, sessionID, epoch string) ([]delivery.QueueCard, error) {
	return queryQueueCards(ctx, db, sessionID, epoch)
}

func listQueueCardsTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string) ([]delivery.QueueCard, error) {
	return queryQueueCards(ctx, tx, sessionID, epoch)
}

type sqlQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryQueueCards(ctx context.Context, q sqlQuerier, sessionID, epoch string) ([]delivery.QueueCard, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT session_id, epoch, message_id, position, state, delivery_mode,
		       COALESCE(hold_reason, ''), COALESCE(target_agent, ''), options_json, payload_json
		FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND state IN ('waiting', 'editing')
		ORDER BY position ASC, message_id ASC`, sessionID, epoch)
	if err != nil {
		return nil, err
	}
	cards := []delivery.QueueCard{}
	for rows.Next() {
		var c delivery.QueueCard
		var modeRaw string
		if err := rows.Scan(
			&c.SessionID, &c.Epoch, &c.MessageID, &c.Position, &c.State, &modeRaw,
			&c.HoldReason, &c.TargetAgent, &c.OptionsJSON, &c.PayloadJSON,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
		c.DeliveryMode = delivery.Mode(modeRaw)
		cards = append(cards, c)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return cards, rows.Err()
}

func purgeExpiredQueueEditLeasesTx(ctx context.Context, tx *sql.Tx, sessionID, epoch, now string) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM chat_edit_leases WHERE session_id = ? AND epoch = ? AND expires_at <= ?`,
		sessionID, epoch, now,
	); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE chat_queue_cards SET state = 'waiting'
		WHERE session_id = ? AND epoch = ? AND state = 'editing'
		  AND NOT EXISTS (
			SELECT 1 FROM chat_edit_leases l
			WHERE l.session_id = chat_queue_cards.session_id
			  AND l.epoch = chat_queue_cards.epoch
			  AND l.message_id = chat_queue_cards.message_id
		  )`, sessionID, epoch)
	return err
}

func hasAnyActiveEditLeaseTx(ctx context.Context, tx *sql.Tx, sessionID, epoch, now string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chat_edit_leases
		WHERE session_id = ? AND epoch = ? AND expires_at > ?`,
		sessionID, epoch, now,
	).Scan(&n)
	return n > 0, err
}

func hasConflictingEditLeaseTx(
	ctx context.Context,
	tx *sql.Tx,
	sessionID, epoch, messageID, ownerID, callerKey, editID, now string,
) (bool, error) {
	var n int
	if ownerID != "" && callerKey != "" && editID != "" {
		err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM chat_edit_leases
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND expires_at > ?
			  AND NOT (owner_id = ? AND caller_key = ? AND edit_id = ?)`,
			sessionID, epoch, messageID, now, ownerID, callerKey, editID,
		).Scan(&n)
		return n > 0, err
	}
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chat_edit_leases
		WHERE session_id = ? AND epoch = ? AND message_id = ? AND expires_at > ?`,
		sessionID, epoch, messageID, now,
	).Scan(&n)
	return n > 0, err
}

func requireOpenChatSession(sess chatjournal.Session) error {
	if sess.ClosedAt != nil || sess.ClaimStatus == "closed" {
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: "chat session is closed"}
	}
	return nil
}

func agentSupportsApproval(agent string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "codex", "claude", "acp", "agui":
		return true
	default:
		return false
	}
}

func mapChatError(err error) error {
	switch {
	case errors.Is(err, chatjournal.ErrNotFound),
		errors.Is(err, delivery.ErrNotFound),
		errors.Is(err, handoff.ErrNotFound),
		errors.Is(err, checkpoints.ErrInvalidTarget):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, chatjournal.ErrInvalidArgument),
		errors.Is(err, delivery.ErrInvalidArgument),
		errors.Is(err, delivery.ErrInvalidPermissionMode),
		errors.Is(err, checkpoints.ErrInvalidArgument),
		errors.Is(err, handoff.ErrInvalidArgument),
		errors.Is(err, catalog.ErrInvalidArgument):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, delivery.ErrPermissionWidening),
		errors.Is(err, delivery.ErrTargetLacksApprovals):
		return &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: err.Error()}
	case errors.Is(err, delivery.ErrQueueRevisionMismatch),
		errors.Is(err, checkpoints.ErrStaleEpoch):
		return &rpcv1.Error{Code: rpcv1.CodeStaleRevision, Message: err.Error()}
	case errors.Is(err, handoff.ErrForkUnsupported):
		return &rpcv1.Error{Code: rpcv1.CodeUnsupportedCapability, Message: err.Error()}
	case errors.Is(err, chatjournal.ErrReceiptConflict),
		errors.Is(err, delivery.ErrSteerRejected),
		errors.Is(err, delivery.ErrEditLeaseGone),
		errors.Is(err, delivery.ErrEditLeaseChanged),
		errors.Is(err, delivery.ErrEditLeaseExpired),
		errors.Is(err, delivery.ErrQueueEditLeaseActive),
		errors.Is(err, delivery.ErrPendingPromptBlocksSendAll),
		errors.Is(err, delivery.ErrHeldCardBlocksSendAll),
		errors.Is(err, delivery.ErrSessionStopping),
		errors.Is(err, delivery.ErrSendAllUnavailable),
		errors.Is(err, checkpoints.ErrWorkspaceBusy),
		errors.Is(err, checkpoints.ErrOutcomeUnknown),
		errors.Is(err, checkpoints.ErrCheckpointUnavailable),
		errors.Is(err, handoff.ErrActiveTurnMustSettle),
		errors.Is(err, handoff.ErrForkTurnActive),
		errors.Is(err, handoff.ErrForkContextUnconfirmed):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	default:
		return err
	}
}

func newDaemonID(prefix string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(raw[:]))
}
