package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/internal/chat/attachments"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const maxChatAttachmentBytes int64 = 25 << 20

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
	catalog     *catalog.Service
	checkpoints *checkpoints.Service
	rewinder    *checkpoints.RewindOrchestrator
	attachments *attachments.Store

	streamMu        sync.Mutex
	streams         map[string]*chatSessionStream
	liveMu          sync.Mutex
	liveOpenMu      sync.Mutex
	liveSessions    map[string]*liveSessionEntry
	liveTurns       map[string]*liveTurnState
	liveSessionLife map[string]liveSessionLife
	closedSessions  map[string]struct{}
	liveCtx         context.Context
	liveCancel      context.CancelFunc
	liveWG          sync.WaitGroup
	sendMu          sync.Mutex
}

func (s *chatService) Close() {
	closeAllLiveChatSessions(s)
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
	attStore, err := attachments.NewStore(attachments.StoreOptions{
		RootDir: filepath.Join(d.cfg.DataDir, "chat-attachments"),
		DB:      db,
	})
	if err != nil {
		return nil, err
	}
	liveCtx, liveCancel := context.WithCancel(context.Background())
	svc := &chatService{
		db:              db,
		journal:         js,
		delivery:        dm,
		catalog:         cat,
		checkpoints:     cpSvc,
		rewinder:        rw,
		attachments:     attStore,
		streams:         make(map[string]*chatSessionStream),
		liveSessions:    make(map[string]*liveSessionEntry),
		liveTurns:       make(map[string]*liveTurnState),
		liveSessionLife: make(map[string]liveSessionLife),
		closedSessions:  make(map[string]struct{}),
		liveCtx:         liveCtx,
		liveCancel:      liveCancel,
	}
	js.SetBeforeUpsertHook(svc.flushStream)
	d.chatSvc = svc
	svc.liveWG.Add(1)
	go func() {
		defer svc.liveWG.Done()
		sweepCtx, cancel := context.WithTimeout(svc.liveCtx, 5*time.Second)
		defer cancel()
		_, _ = attStore.Sweep(sweepCtx)
	}()
	return svc, nil
}

func (d *Daemon) withChatService(ctx context.Context, fn func(*chatService) (any, error)) (any, error) {
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	res, err := fn(svc)
	if err != nil {
		return nil, mapChatError(err)
	}
	return res, nil
}

func (d *Daemon) withOpenChatSession(
	ctx context.Context,
	sessionID string,
	fn func(*chatService, chatjournal.Session) (any, error),
) (any, error) {
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
		svc.sendMu.Lock()
		defer svc.sendMu.Unlock()
		sess, err := svc.journal.GetSession(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if err := requireOpenChatSession(sess); err != nil {
			return nil, err
		}
		return fn(svc, sess)
	})
}

func decodeSessionID(raw json.RawMessage) (string, error) {
	var params struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return "", invalidParamsErr(errors.New("session_id is required"))
	}
	return params.SessionID, nil
}

func decodeSessionEpoch(raw json.RawMessage) (string, string, error) {
	var params struct {
		SessionID string `json:"session_id"`
		Epoch     string `json:"epoch,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return "", "", invalidParamsErr(errors.New("session_id is required"))
	}
	return params.SessionID, params.Epoch, nil
}

func (d *Daemon) registerChatMethods() {
	d.server.Register(rpcv1.MethodChatSessionCreate, d.handleChatSessionCreate)
	d.server.Register(rpcv1.MethodChatSessionList, d.handleChatSessionList)
	d.server.Register(rpcv1.MethodChatSessionGet, d.handleChatSessionGet)
	d.server.Register(rpcv1.MethodChatSessionClose, d.handleChatSessionClose)
	d.server.Register(rpcv1.MethodChatSessionSend, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return d.dispatchChatSend(ctx, raw, false)
	})
	d.server.Register(rpcv1.MethodChatSessionSteer, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return d.dispatchChatSend(ctx, raw, true)
	})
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
	d.server.Register(rpcv1.MethodChatAttachmentUpload, d.handleChatAttachmentUpload)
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

func (s *chatService) flushStream(sessionID string) {
	s.streamMu.Lock()
	st := s.streams[sessionID]
	s.streamMu.Unlock()
	if st != nil {
		st.coalescer.FlushAll()
	}
}

// FlushChatStream synchronously flushes buffered deltas for sessionID before lifecycle transitions.
func (d *Daemon) FlushChatStream(sessionID string) {
	d.svcMu.Lock()
	svc := d.chatSvc
	d.svcMu.Unlock()
	if svc == nil {
		return
	}
	svc.flushStream(sessionID)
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
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
		sess := chatjournal.Session{
			ID:                strings.TrimSpace(params.ID),
			WorkspaceDir:      strings.TrimSpace(params.WorkspaceDir),
			ProviderKind:      strings.TrimSpace(params.ProviderKind),
			ProviderSessionID: strings.TrimSpace(params.ProviderSessionID),
			AccountHome:       strings.TrimSpace(params.AccountHome),
			Title:             strings.TrimSpace(params.Title),
		}
		if err := svc.journal.CreateSession(ctx, sess, strings.TrimSpace(params.Epoch)); err != nil {
			return nil, err
		}
		svc.liveMu.Lock()
		delete(svc.closedSessions, sess.ID)
		svc.liveMu.Unlock()
		created, err := svc.journal.GetSession(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		state, err := svc.journal.GetState(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"session": created, "state": state}, nil
	})
}

func (d *Daemon) handleChatSessionList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		WorkspaceDir  string `json:"workspace_dir,omitempty"`
		IncludeClosed bool   `json:"include_closed,omitempty"`
		Limit         int    `json:"limit,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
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
	})
}

func (d *Daemon) handleChatSessionGet(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
		svc.sendMu.Lock()
		defer svc.sendMu.Unlock()
		sess, err := svc.journal.GetSession(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		state, err := svc.journal.GetState(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"session": sess, "state": state}, nil
	})
}

func (d *Daemon) handleChatSessionClose(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
		d.FlushChatStream(sessionID)
		svc.sendMu.Lock()
		now := chatjournal.FormatTime(time.Now().UTC())
		res, err := svc.db.ExecContext(ctx, `
		UPDATE chat_sessions SET claim_status = 'closed', closed_at = ?, updated_at = ?
		WHERE id = ?`, now, now, sessionID)
		if err != nil {
			svc.sendMu.Unlock()
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			svc.sendMu.Unlock()
			return nil, chatjournal.ErrNotFound
		}
		detachedLive := detachLiveChatSession(svc, sessionID, true)
		svc.sendMu.Unlock()

		svc.streamMu.Lock()
		st, hasStream := svc.streams[sessionID]
		delete(svc.streams, sessionID)
		svc.streamMu.Unlock()
		if hasStream && st != nil {
			st.coalescer.Close()
		}
		if detachedLive != nil {
			_ = detachedLive.Close(ctx)
		}
		return map[string]any{"ok": true, "session_id": sessionID}, nil
	})
}

func (d *Daemon) dispatchChatSend(ctx context.Context, raw json.RawMessage, forceSteer bool) (any, error) {
	var params struct {
		SessionID              string                    `json:"session_id"`
		MessageID              string                    `json:"message_id,omitempty"`
		Text                   string                    `json:"text"`
		Attachments            []rpcv1.ChatAttachmentRef `json:"attachments,omitempty"`
		PayloadJSON            string                    `json:"payload_json,omitempty"`
		Mode                   delivery.Mode             `json:"mode,omitempty"`
		TargetAgent            string                    `json:"target_agent,omitempty"`
		RequestedPermission    delivery.PermissionMode   `json:"permission_mode,omitempty"`
		TargetSupportsApproval *bool                     `json:"target_supports_approval,omitempty"`
		OptionsJSON            string                    `json:"options_json,omitempty"`
		ChildReady             bool                      `json:"child_ready,omitempty"`
		Stopping               bool                      `json:"stopping,omitempty"`
		SteerIntoTurnItemID    string                    `json:"steer_into_turn_item_id,omitempty"`
		ForceQueue             bool                      `json:"force_queue,omitempty"`
		Model                  string                    `json:"model,omitempty"`
		Effort                 string                    `json:"effort,omitempty"`
		Fast                   *bool                     `json:"fast,omitempty"`
		PlanMode               *bool                     `json:"plan_mode,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	return d.withOpenChatSession(ctx, params.SessionID, func(svc *chatService, sess chatjournal.Session) (any, error) {
		state, err := svc.journal.GetState(ctx, params.SessionID)
		if err != nil {
			return nil, err
		}
		stagedAttachments, err := prepareChatAttachments(ctx, svc, sess.ID, params.Attachments)
		if err != nil {
			return nil, err
		}
		msgID := strings.TrimSpace(params.MessageID)
		if msgID == "" {
			msgID = newDaemonID("msg")
		}
		payloadJSON := strings.TrimSpace(params.PayloadJSON)
		if payloadJSON == "" {
			if strings.TrimSpace(params.Text) == "" && len(stagedAttachments) == 0 {
				return nil, invalidParamsErr(errors.New("text, attachments, or payload_json is required"))
			}
			payloadJSON = encodeMessagePayload(params.Text, stagedAttachments)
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
			return nil, err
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
				return nil, err
			}
			d.startLiveChatDispatch(svc, liveDispatchInput{
				Session:        sess,
				Epoch:          state.Epoch,
				MessageID:      msgID,
				Text:           params.Text,
				Attachments:    stagedAttachments,
				PermissionMode: res.EffectiveMode,
				Model:          params.Model,
				Effort:         params.Effort,
				Fast:           params.Fast,
				PlanMode:       params.PlanMode,
				Steer:          mode == delivery.ModeSteer,
			})
		}
		return map[string]any{
			"session_id": sess.ID,
			"epoch":      state.Epoch,
			"message_id": msgID,
			"admission":  res,
		}, nil
	})
}

func (d *Daemon) handleChatSessionStop(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	return d.withOpenChatSession(ctx, sessionID, func(svc *chatService, _ chatjournal.Session) (any, error) {
		state, err := svc.journal.GetState(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		d.FlushChatStream(sessionID)
		d.interruptLiveChatSession(ctx, svc, sessionID)
		if err := d.clearActiveTurnState(ctx, svc, sessionID); err != nil {
			return nil, err
		}
		if err := svc.delivery.SetPause(ctx, sessionID, delivery.PauseEntry{
			Reason:   delivery.PauseStopped,
			Sequence: state.LastSequence,
		}); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "session_id": sessionID, "paused": string(delivery.PauseStopped)}, nil
	})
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
	return d.withOpenChatSession(ctx, params.SessionID, func(svc *chatService, _ chatjournal.Session) (any, error) {
		opID := strings.TrimSpace(params.OperationID)
		if opID == "" {
			opID = newDaemonID("rew")
		}
		callerKey := strings.TrimSpace(params.CallerKey)
		if callerKey == "" {
			callerKey = "rpc"
		}
		d.FlushChatStream(params.SessionID)
		return svc.rewinder.ExecuteRewind(ctx, checkpoints.RewindRequest{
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
	})
}

func (d *Daemon) revertChatProvider(
	ctx context.Context,
	svc *chatService,
	rec checkpoints.RewindRecord,
) (checkpoints.RewindProviderOutcome, error) {
	if d.opts.RevertProvider != nil {
		return d.opts.RevertProvider(ctx, rec)
	}
	live, entry := currentLiveSession(svc, rec.SessionID)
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
		if svc.liveSessions[rec.SessionID] == entry {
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
	return d.withOpenChatSession(ctx, params.SourceSessionID, func(svc *chatService, _ chatjournal.Session) (any, error) {
		newID := strings.TrimSpace(params.NewSessionID)
		if newID == "" {
			newID = newDaemonID("chat")
		}
		tier := params.PreferredTier
		if tier == "" {
			tier = handoff.ForkTierPortable
		}
		return handoff.ExecuteFork(ctx, svc.db, nil, handoff.ForkRequest{
			SourceSessionID: params.SourceSessionID,
			NewSessionID:    newID,
			ThroughItemID:   params.ThroughItemID,
			Capability: handoff.ForkCapability{
				Preferred:             tier,
				AllowPortableFallback: true,
			},
		})
	})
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
	var detachedLive adapters.LiveSession
	res, err := d.withOpenChatSession(ctx, params.SessionID, func(svc *chatService, sess chatjournal.Session) (any, error) {
		state, err := svc.journal.GetState(ctx, params.SessionID)
		if err != nil {
			return nil, err
		}
		targetAgent := strings.TrimSpace(params.TargetAgent)
		if params.Commit && strings.TrimSpace(sess.ProviderKind) != targetAgent {
			return nil, handoff.ErrHandoffNotAccepted
		}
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
			return nil, err
		}
		autoResumed, err := svc.delivery.AutoResumeUsageLimitOnAgentSwitch(
			ctx, params.SessionID, sw.FromProvider, sw.ToProvider, state.LastSequence,
		)
		if err != nil {
			return nil, err
		}
		if params.Commit {
			if err := handoff.CommitHarnessSwitch(
				ctx, svc.db, nil, params.SessionID, strings.TrimSpace(params.NewProviderSessionID),
			); err != nil {
				return nil, err
			}
			sw.ContextRequired = false
		}
		if !strings.EqualFold(strings.TrimSpace(sw.FromProvider), strings.TrimSpace(sw.ToProvider)) {
			detachedLive = detachLiveChatSession(svc, params.SessionID, false)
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
	})
	if detachedLive != nil {
		_ = detachedLive.Close(ctx)
	}
	return res, err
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
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
		return svc.journal.ReadHistoryPage(ctx, params.SessionID, chatjournal.HistoryPageRequest{
			Epoch:          params.Epoch,
			BeforeSequence: params.BeforeSequence,
			Limit:          params.Limit,
			BudgetBytes:    params.BudgetBytes,
		})
	})
}

func (d *Daemon) handleChatQueueList(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, explicitEpoch, err := decodeSessionEpoch(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
		epoch, err := resolveChatEpoch(ctx, svc, sessionID, explicitEpoch)
		if err != nil {
			return nil, err
		}
		cards, err := svc.delivery.ListQueueCards(ctx, sessionID, epoch)
		if err != nil {
			return nil, err
		}
		rev, err := svc.delivery.QueueRevision(ctx, sessionID, epoch)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"session_id":     sessionID,
			"epoch":          epoch,
			"queue_revision": rev,
			"cards":          cards,
		}, nil
	})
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
	return d.withOpenChatSession(ctx, params.SessionID, func(svc *chatService, _ chatjournal.Session) (any, error) {
		epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
		if err != nil {
			return nil, err
		}
		payloadPtr := params.PayloadJSON
		if payloadPtr == nil && params.Text != nil {
			encoded := encodeTextPayload(*params.Text)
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
			return nil, err
		}
		return map[string]any{
			"ok":             true,
			"message_id":     params.MessageID,
			"queue_revision": res.QueueRevision,
			"effective_mode": res.EffectiveMode,
		}, nil
	})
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
	return d.withOpenChatSession(ctx, params.SessionID, func(svc *chatService, _ chatjournal.Session) (any, error) {
		epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
		if err != nil {
			return nil, err
		}
		rev, err := svc.delivery.ReorderQueue(ctx, params.SessionID, epoch, params.MessageIDs)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "queue_revision": rev}, nil
	})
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
	return d.withOpenChatSession(ctx, params.SessionID, func(svc *chatService, _ chatjournal.Session) (any, error) {
		epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
		if err != nil {
			return nil, err
		}
		rev, err := svc.delivery.RemoveQueuedCard(ctx, params.SessionID, epoch, params.MessageID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "message_id": params.MessageID, "queue_revision": rev}, nil
	})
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
	return d.withOpenChatSession(ctx, params.SessionID, func(svc *chatService, sess chatjournal.Session) (any, error) {
		epoch, err := resolveChatEpoch(ctx, svc, params.SessionID, params.Epoch)
		if err != nil {
			return nil, err
		}
		opID := strings.TrimSpace(params.ClientOpID)
		if opID == "" {
			opID = newDaemonID("sendall")
		}
		return svc.delivery.SendAll(ctx, delivery.SendAllRequest{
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
	})
}

func (d *Daemon) handleChatQueueResume(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, explicitEpoch, err := decodeSessionEpoch(raw)
	if err != nil {
		return nil, err
	}
	return d.withOpenChatSession(ctx, sessionID, func(svc *chatService, _ chatjournal.Session) (any, error) {
		state, err := svc.journal.GetState(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		epoch := explicitEpoch
		if epoch == "" {
			epoch = state.Epoch
		}
		if err := svc.delivery.ResumeQueue(ctx, sessionID, epoch, state.LastSequence); err != nil {
			return nil, err
		}
		rev, err := svc.delivery.QueueRevision(ctx, sessionID, epoch)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "session_id": sessionID, "queue_revision": rev}, nil
	})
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
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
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
		probe := d.effectiveCatalogProbe()
		entry, err := svc.catalog.GetOrProbe(ctx, scope, probe)
		if err != nil {
			if errors.Is(err, catalog.ErrInvalidArgument) && probe == nil {
				return catalog.Entry{
					ScopeKey:  scope.ScopeKey,
					AgentKind: scope.AgentKind,
					Status:    catalog.StatusUnavailable,
					Models:    []catalog.ModelInfo{},
				}, nil
			}
			return nil, err
		}
		return entry, nil
	})
}

func (d *Daemon) handleChatAttachmentUpload(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.ChatAttachmentUploadParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	dataB64 := strings.TrimSpace(params.DataBase64)
	sourcePath := strings.TrimSpace(params.SourcePath)
	if dataB64 == "" && sourcePath == "" {
		return nil, invalidParamsErr(errors.New("data_base64 or source_path is required"))
	}
	if dataB64 != "" && sourcePath != "" {
		return nil, invalidParamsErr(errors.New("provide either data_base64 or source_path, not both"))
	}
	var data []byte
	name := strings.TrimSpace(params.Name)
	if dataB64 != "" {
		if int64(base64.StdEncoding.DecodedLen(len(dataB64))) > maxChatAttachmentBytes+3 {
			return nil, mapChatError(attachments.ErrUploadSizeExceeded)
		}
		decoded, err := base64.StdEncoding.DecodeString(dataB64)
		if err != nil {
			return nil, invalidParamsErr(fmt.Errorf("invalid data_base64: %w", err))
		}
		if int64(len(decoded)) > maxChatAttachmentBytes {
			return nil, mapChatError(attachments.ErrUploadSizeExceeded)
		}
		data = decoded
	} else {
		rawBytes, err := readBoundedRegularFile(sourcePath, maxChatAttachmentBytes)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("source_path not found: %s", sourcePath)}
			}
			return nil, mapChatError(err)
		}
		data = rawBytes
		if name == "" {
			name = filepath.Base(sourcePath)
		}
	}
	callerKey := strings.TrimSpace(params.SessionID)
	if callerKey == "" {
		callerKey = "daemon"
	}
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
		uploadID, err := svc.attachments.StartUpload(callerKey, name, int64(len(data)))
		if err != nil {
			return nil, err
		}
		if _, err := svc.attachments.AppendChunk(callerKey, uploadID, 0, data); err != nil {
			_ = svc.attachments.AbortUpload(callerKey, uploadID)
			return nil, err
		}
		res, err := svc.attachments.CommitUpload(ctx, callerKey, uploadID)
		if err != nil {
			_ = svc.attachments.AbortUpload(callerKey, uploadID)
			return nil, err
		}
		ref := rpcv1.ChatAttachmentRef{
			ID:        res.UploadID,
			Name:      res.Name,
			Path:      res.Path,
			MimeType:  attachmentMIMEType(rpcv1.ChatAttachmentRef{Name: res.Name}, data),
			SizeBytes: res.ByteLength,
			SHA256:    res.ContentHash,
		}
		return rpcv1.ChatAttachmentUploadResult{
			Attachment:   ref,
			Deduplicated: res.Deduplicated,
		}, nil
	})
}

func (d *Daemon) handleChatSubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chatService) (any, error) {
		state, err := svc.journal.GetState(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		topic := chatTopic(sessionID)
		if err := d.server.SubscribeConn(ctx, topic); err != nil {
			if errors.Is(err, ipc.ErrNoConnInContext) {
				return nil, invalidParamsErr(err)
			}
			return nil, err
		}
		svc.streamMu.Lock()
		if st, ok := svc.streams[sessionID]; ok {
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
			"session_id":         sessionID,
			"topic":              topic,
			"epoch":              state.Epoch,
			"last_sequence":      state.LastSequence,
			"text_append":        true,
			"tool_output_append": true,
		}, nil
	})
}

func (d *Daemon) handleChatUnsubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	topic := chatTopic(sessionID)
	if err := d.server.UnsubscribeConn(ctx, topic); err != nil {
		if errors.Is(err, ipc.ErrNoConnInContext) {
			return nil, invalidParamsErr(err)
		}
		return nil, err
	}
	return map[string]any{"ok": true, "session_id": sessionID, "topic": topic}, nil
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

func encodeTextPayload(text string) string {
	return encodeMessagePayload(text, nil)
}

func encodeMessagePayload(text string, atts []rpcv1.ChatAttachmentRef) string {
	payload := map[string]any{"text": text}
	if len(atts) > 0 {
		payload["attachments"] = atts
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: source_path must be a regular file", attachments.ErrInvalidArgument)
	}
	if info.Size() > maxBytes {
		return nil, attachments.ErrUploadSizeExceeded
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, attachments.ErrUploadSizeExceeded
	}
	return data, nil
}

func attachmentMIMEType(ref rpcv1.ChatAttachmentRef, data []byte) string {
	if mt := normalizeMIME(ref.MimeType); mt != "" {
		return mt
	}
	name := strings.TrimSpace(ref.Name)
	if name == "" {
		name = filepath.Base(ref.Path)
	}
	if ext := filepath.Ext(name); ext != "" {
		if mt := normalizeMIME(mime.TypeByExtension(ext)); mt != "" {
			return mt
		}
	}
	if len(data) > 0 {
		return normalizeMIME(http.DetectContentType(data))
	}
	return ""
}

func normalizeMIME(raw string) string {
	mt := strings.TrimSpace(raw)
	if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	return strings.ToLower(mt)
}

func prepareChatAttachments(
	ctx context.Context,
	svc *chatService,
	sessionID string,
	raw []rpcv1.ChatAttachmentRef,
) ([]rpcv1.ChatAttachmentRef, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	rootDir := ""
	if svc.attachments != nil {
		rootDir = svc.attachments.RootDir()
	}
	out := make([]rpcv1.ChatAttachmentRef, 0, len(raw))
	var stagedIdx []int
	var stagedPaths []string
	var claimIDs []string
	seenClaim := make(map[string]struct{})
	for _, ref := range raw {
		p := strings.TrimSpace(ref.Path)
		if p == "" {
			return nil, invalidParamsErr(errors.New("attachment path is required"))
		}
		ref.Path = p
		ref.ID = strings.TrimSpace(ref.ID)
		ref.Name = strings.TrimSpace(ref.Name)
		if ref.Name == "" {
			ref.Name = filepath.Base(p)
		}
		if rootDir != "" && attachments.IsInsidePasteFolder(rootDir, p) {
			stagedIdx = append(stagedIdx, len(out))
			stagedPaths = append(stagedPaths, p)
			if ref.ID != "" {
				if _, dup := seenClaim[ref.ID]; !dup {
					seenClaim[ref.ID] = struct{}{}
					claimIDs = append(claimIDs, ref.ID)
				}
			}
		}
		out = append(out, ref)
	}
	if len(stagedPaths) > 0 && svc.attachments != nil {
		restored := attachments.RestorePastes(rootDir, stagedPaths)
		if len(restored) != len(stagedPaths) {
			return nil, invalidParamsErr(errors.New("too many attachments in a single message"))
		}
		for i, r := range restored {
			if !r.Kept {
				return nil, fmt.Errorf("%w: %s", attachments.ErrAttachmentExpired, out[stagedIdx[i]].Name)
			}
		}
	}
	if len(claimIDs) > 0 && svc.attachments != nil {
		if err := svc.attachments.Claim(ctx, sessionID, claimIDs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func isSessionRecordClosed(sess chatjournal.Session) bool {
	return sess.ClosedAt != nil || sess.ClaimStatus == "closed"
}

func requireOpenChatSession(sess chatjournal.Session) error {
	if isSessionRecordClosed(sess) {
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: "chat session is closed"}
	}
	return nil
}

func agentSupportsApproval(agent string) bool {
	kind := strings.ToLower(strings.TrimSpace(agent))
	switch kind {
	case "codex", "claude", "acp", "agui":
		return true
	default:
		_, ok := acp.LookupSpec(kind)
		return ok
	}
}

func mapChatError(err error) error {
	switch {
	case errors.Is(err, chatjournal.ErrNotFound),
		errors.Is(err, delivery.ErrNotFound),
		errors.Is(err, handoff.ErrNotFound),
		errors.Is(err, checkpoints.ErrInvalidTarget),
		errors.Is(err, attachments.ErrUploadNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, chatjournal.ErrInvalidArgument),
		errors.Is(err, delivery.ErrInvalidArgument),
		errors.Is(err, delivery.ErrInvalidPermissionMode),
		errors.Is(err, checkpoints.ErrInvalidArgument),
		errors.Is(err, handoff.ErrInvalidArgument),
		errors.Is(err, catalog.ErrInvalidArgument),
		errors.Is(err, attachments.ErrInvalidArgument),
		errors.Is(err, attachments.ErrUploadOffsetMismatch),
		errors.Is(err, attachments.ErrUploadIncomplete):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, attachments.ErrUploadSizeExceeded):
		return &rpcv1.Error{Code: rpcv1.CodeMessageTooLarge, Message: err.Error()}
	case errors.Is(err, attachments.ErrTooManyUploads):
		return &rpcv1.Error{Code: rpcv1.CodeResourceExhausted, Message: err.Error()}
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
		errors.Is(err, handoff.ErrHandoffNotAccepted),
		errors.Is(err, handoff.ErrForkTurnActive),
		errors.Is(err, handoff.ErrForkContextUnconfirmed),
		errors.Is(err, attachments.ErrAttachmentExpired):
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
