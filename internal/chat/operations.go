package chat

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/attachments"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type CreateSessionRequest struct {
	ID                string `json:"id,omitempty"`
	WorkspaceID       string `json:"workspace_id,omitempty"`
	EnvID             string `json:"env_id,omitempty"`
	WSLDistro         string `json:"wsl_distro,omitempty"`
	WorkspaceDir      string `json:"workspace_dir"`
	ProviderKind      string `json:"provider_kind"`
	ProviderSessionID string `json:"provider_session_id,omitempty"`
	AccountHome       string `json:"account_home,omitempty"`
	Title             string `json:"title,omitempty"`
	Epoch             string `json:"epoch,omitempty"`
}

type SessionSnapshot struct {
	Session chatjournal.Session `json:"session"`
	State   chatjournal.State   `json:"state"`
}

type ListSessionsRequest struct {
	WorkspaceDir  string `json:"workspace_dir,omitempty"`
	IncludeClosed bool   `json:"include_closed,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

type SendRequest struct {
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
	ForceSteer             bool                      `json:"-"`
}

type SendResult struct {
	SessionID string                       `json:"session_id"`
	Epoch     string                       `json:"epoch"`
	MessageID string                       `json:"message_id"`
	Admission delivery.SendAdmissionResult `json:"admission"`
}

type RewindRequest struct {
	SessionID     string `json:"session_id"`
	OperationID   string `json:"operation_id,omitempty"`
	CallerKey     string `json:"caller_key,omitempty"`
	ItemID        string `json:"item_id"`
	ExpectedEpoch string `json:"expected_epoch,omitempty"`
	RestoreFiles  bool   `json:"restore_files,omitempty"`
	Files         *bool  `json:"files,omitempty"`
}

func (r RewindRequest) effectiveRestoreFiles() bool {
	if r.Files != nil {
		return *r.Files
	}
	return r.RestoreFiles
}

type ForkRequest struct {
	SourceSessionID string           `json:"source_session_id"`
	NewSessionID    string           `json:"new_session_id,omitempty"`
	ThroughItemID   string           `json:"through_item_id"`
	PreferredTier   handoff.ForkTier `json:"preferred_tier,omitempty"`
}

type HandoffRequest struct {
	SessionID              string                  `json:"session_id"`
	TargetAgent            string                  `json:"target_agent"`
	TargetModel            string                  `json:"target_model,omitempty"`
	RequestedPermission    delivery.PermissionMode `json:"permission_mode,omitempty"`
	TargetSupportsApproval *bool                   `json:"target_supports_approval,omitempty"`
	Commit                 bool                    `json:"commit,omitempty"`
	NewProviderSessionID   string                  `json:"new_provider_session_id,omitempty"`
}

type HandoffResult struct {
	SessionID        string                  `json:"session_id"`
	FromAgent        string                  `json:"from_agent"`
	TargetAgent      string                  `json:"target_agent"`
	EffectiveMode    delivery.PermissionMode `json:"effective_mode"`
	RestoredOriginal bool                    `json:"restored_original"`
	DividerItemID    string                  `json:"divider_item_id"`
	ContextRequired  bool                    `json:"context_required"`
	AutoResumed      bool                    `json:"auto_resumed"`
}

type HistoryPageRequest struct {
	SessionID      string `json:"session_id"`
	Epoch          string `json:"epoch,omitempty"`
	BeforeSequence int64  `json:"before_sequence,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	BudgetBytes    int    `json:"budget_bytes,omitempty"`
}

type QueueListResult struct {
	SessionID     string               `json:"session_id"`
	Epoch         string               `json:"epoch"`
	QueueRevision string               `json:"queue_revision"`
	Cards         []delivery.QueueCard `json:"cards"`
}

type EditQueueCardRequest struct {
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

type EditQueueCardResult struct {
	OK            bool                    `json:"ok"`
	MessageID     string                  `json:"message_id"`
	QueueRevision string                  `json:"queue_revision"`
	EffectiveMode delivery.PermissionMode `json:"effective_mode"`
}

type ReorderQueueRequest struct {
	SessionID  string   `json:"session_id"`
	Epoch      string   `json:"epoch,omitempty"`
	MessageIDs []string `json:"message_ids"`
}

type RemoveQueueCardRequest struct {
	SessionID string `json:"session_id"`
	Epoch     string `json:"epoch,omitempty"`
	MessageID string `json:"message_id"`
}

type SendAllQueueRequest struct {
	SessionID        string   `json:"session_id"`
	Epoch            string   `json:"epoch,omitempty"`
	ClientOpID       string   `json:"client_op_id,omitempty"`
	ExpectedRevision string   `json:"expected_revision"`
	MessageIDs       []string `json:"message_ids,omitempty"`
	LiveTurnItemID   string   `json:"live_turn_item_id,omitempty"`
	ChildReady       bool     `json:"child_ready,omitempty"`
	Stopping         bool     `json:"stopping,omitempty"`
}

type ListModelsRequest struct {
	ScopeKey    string `json:"scope_key,omitempty"`
	AgentKind   string `json:"agent_kind"`
	AccountKey  string `json:"account_key,omitempty"`
	InputStamp  string `json:"input_stamp,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	EnvID       string `json:"env_id,omitempty"`
	WSLDistro   string `json:"wsl_distro,omitempty"`
}

func (s *Service) withOpenSession(
	ctx context.Context,
	sessionID string,
	fn func(chatjournal.Session) error,
) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	sess, err := s.journal.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if isSessionRecordClosed(sess) {
		return ErrSessionClosed
	}
	return fn(sess)
}

func (s *Service) CreateSession(ctx context.Context, req CreateSessionRequest) (SessionSnapshot, error) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = newChatID("chat")
	}
	epoch := strings.TrimSpace(req.Epoch)
	if epoch == "" {
		epoch = "epoch-1"
	}
	workspaceID := strings.TrimSpace(req.WorkspaceID)
	envID := strings.TrimSpace(req.EnvID)
	wslDistro := strings.TrimSpace(req.WSLDistro)
	if envID == "" && wslDistro == "" && workspaceID != "" {
		envID = s.lookupWorkspaceEnvID(ctx, workspaceID)
	}
	sess := chatjournal.Session{
		ID:                id,
		WorkspaceID:       workspaceID,
		EnvID:             normalizeSessionEnvID(envID, wslDistro),
		WorkspaceDir:      strings.TrimSpace(req.WorkspaceDir),
		ProviderKind:      strings.TrimSpace(req.ProviderKind),
		ProviderSessionID: strings.TrimSpace(req.ProviderSessionID),
		AccountHome:       strings.TrimSpace(req.AccountHome),
		Title:             strings.TrimSpace(req.Title),
	}
	if err := s.journal.CreateSession(ctx, sess, epoch); err != nil {
		return SessionSnapshot{}, err
	}
	s.liveMu.Lock()
	delete(s.closedSessions, sess.ID)
	s.liveMu.Unlock()
	if s.prompts != nil {
		s.prompts.ReopenSession(sess.ID)
	}
	return s.loadSessionSnapshot(ctx, sess.ID)
}

func (s *Service) ListSessions(ctx context.Context, req ListSessionsRequest) ([]chatjournal.Session, error) {
	limit := req.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var where []string
	var args []any
	if ws := strings.TrimSpace(req.WorkspaceDir); ws != "" {
		where = append(where, "workspace_dir = ?")
		args = append(args, ws)
	}
	if !req.IncludeClosed {
		where = append(where, "closed_at IS NULL")
	}
	query := `
	SELECT id, workspace_id, env_id, workspace_dir, provider_kind, provider_session_id,
	       adopted_native_id, account_home, runtime_fence, claim_status, owner_pid,
	       owner_started_at, lease_expires_at, forked_from_session_id, forked_through_item_id,
	       provider_handoff_json, title, created_at, updated_at, closed_at
	FROM chat_sessions`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY updated_at DESC, id ASC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	sessions := []chatjournal.Session{}
	for rows.Next() {
		var out chatjournal.Session
		var forkedFrom, closedAt sql.NullString
		var createdRaw, updatedRaw string
		if err := rows.Scan(
			&out.ID, &out.WorkspaceID, &out.EnvID, &out.WorkspaceDir, &out.ProviderKind,
			&out.ProviderSessionID, &out.AdoptedNativeID, &out.AccountHome, &out.RuntimeFence,
			&out.ClaimStatus, &out.OwnerPID, &out.OwnerStartedAt, &out.LeaseExpiresAt,
			&forkedFrom, &out.ForkedThroughItemID, &out.ProviderHandoffJSON, &out.Title,
			&createdRaw, &updatedRaw, &closedAt,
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
	return sessions, nil
}

func (s *Service) GetSession(ctx context.Context, sessionID string) (SessionSnapshot, error) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.loadSessionSnapshot(ctx, sessionID)
}

func (s *Service) loadSessionSnapshot(ctx context.Context, sessionID string) (SessionSnapshot, error) {
	sess, err := s.journal.GetSession(ctx, sessionID)
	if err != nil {
		return SessionSnapshot{}, err
	}
	state, err := s.journal.GetState(ctx, sessionID)
	if err != nil {
		return SessionSnapshot{}, err
	}
	return SessionSnapshot{Session: sess, State: state}, nil
}

func (s *Service) GetState(ctx context.Context, sessionID string) (chatjournal.State, error) {
	return s.journal.GetState(ctx, sessionID)
}

func (s *Service) CloseSession(ctx context.Context, sessionID string) error {
	s.FlushStream(sessionID)
	s.sendMu.Lock()
	now := chatjournal.FormatTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx, `
	UPDATE chat_sessions SET claim_status = 'closed', closed_at = ?, updated_at = ?
	WHERE id = ?`, now, now, sessionID)
	if err != nil {
		s.sendMu.Unlock()
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		s.sendMu.Unlock()
		return chatjournal.ErrNotFound
	}
	detachedLive := s.detachLiveSession(sessionID, true)
	var settled []PendingPrompt
	if s.prompts != nil {
		settled = s.prompts.CloseSession(sessionID, "session closed")
	}
	s.sendMu.Unlock()

	if len(settled) > 0 {
		s.emitSettledPromptWires(settled)
	}
	s.closeStream(sessionID)
	if detachedLive != nil {
		_ = detachedLive.Close(ctx)
	}
	if s.opts.OnSessionClosed != nil {
		s.opts.OnSessionClosed(sessionID)
	}
	return nil
}

func (s *Service) Send(ctx context.Context, req SendRequest) (SendResult, error) {
	if strings.TrimSpace(req.SessionID) == "" {
		return SendResult{}, fmt.Errorf("%w: session_id is required", ErrInvalidArgument)
	}
	var out SendResult
	err := s.withOpenSession(ctx, req.SessionID, func(sess chatjournal.Session) error {
		state, err := s.journal.GetState(ctx, req.SessionID)
		if err != nil {
			return err
		}
		stagedAttachments, err := attachments.PrepareAttachments(ctx, s.attachments, sess.ID, req.Attachments)
		if err != nil {
			return err
		}
		msgID := strings.TrimSpace(req.MessageID)
		if msgID == "" {
			msgID = newChatID("msg")
		}
		payloadJSON := strings.TrimSpace(req.PayloadJSON)
		if payloadJSON == "" {
			if strings.TrimSpace(req.Text) == "" && len(stagedAttachments) == 0 {
				return fmt.Errorf("%w: text, attachments, or payload_json is required", ErrInvalidArgument)
			}
			payloadJSON = encodeMessagePayload(req.Text, stagedAttachments)
		}
		mode := req.Mode
		if req.ForceSteer {
			mode = delivery.ModeSteer
		}
		if mode == "" {
			mode = delivery.ModeQueue
		}
		steerTurn := req.SteerIntoTurnItemID
		if req.ForceSteer && steerTurn == "" {
			steerTurn = state.ActiveTurnItemID
		}
		targetAgent := strings.TrimSpace(req.TargetAgent)
		targetSupportsApproval := AgentSupportsApproval(targetAgent)
		if req.TargetSupportsApproval != nil {
			targetSupportsApproval = *req.TargetSupportsApproval
		}
		res, err := s.delivery.AdmitSend(ctx, delivery.SendRequest{
			SessionID:              sess.ID,
			Epoch:                  state.Epoch,
			MessageID:              msgID,
			Text:                   req.Text,
			PayloadJSON:            payloadJSON,
			Mode:                   mode,
			TargetAgent:            targetAgent,
			CurrentAgent:           sess.ProviderKind,
			RequestedPermission:    req.RequestedPermission,
			TargetSupportsApproval: targetSupportsApproval,
			OptionsJSON:            req.OptionsJSON,
			ChildReady:             req.ChildReady,
			Stopping:               req.Stopping,
			SteerIntoTurnItemID:    steerTurn,
			ForceQueue:             req.ForceQueue,
		})
		if err != nil {
			return err
		}
		if res.Outcome == delivery.AdmissionImmediate {
			nextSeq := state.LastSequence + 1
			if err := s.journal.UpsertItem(ctx, chatjournal.Item{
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
				return err
			}
			s.startLiveDispatch(liveDispatchInput{
				Session:        sess,
				Epoch:          state.Epoch,
				MessageID:      msgID,
				Text:           req.Text,
				Attachments:    stagedAttachments,
				PermissionMode: res.EffectiveMode,
				Model:          req.Model,
				Effort:         req.Effort,
				Fast:           req.Fast,
				PlanMode:       req.PlanMode,
				Steer:          mode == delivery.ModeSteer,
			})
		}
		out = SendResult{
			SessionID: sess.ID,
			Epoch:     state.Epoch,
			MessageID: msgID,
			Admission: res,
		}
		return nil
	})
	return out, err
}

func (s *Service) StopSession(ctx context.Context, sessionID string) error {
	var settled []PendingPrompt
	err := s.withOpenSession(ctx, sessionID, func(_ chatjournal.Session) error {
		state, err := s.journal.GetState(ctx, sessionID)
		if err != nil {
			return err
		}
		s.FlushStream(sessionID)
		if s.prompts != nil {
			settled = s.prompts.CancelSession(sessionID, "session stopped")
		}
		s.interruptLiveSession(ctx, sessionID)
		if err := s.clearActiveTurnState(ctx, sessionID); err != nil {
			return err
		}
		return s.delivery.SetPause(ctx, sessionID, delivery.PauseEntry{
			Reason:   delivery.PauseStopped,
			Sequence: state.LastSequence,
		})
	})
	if len(settled) > 0 {
		s.recordSettledPrompts(ctx, settled)
	}
	return err
}

func (s *Service) RewindSession(ctx context.Context, req RewindRequest) (checkpoints.RewindResult, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.ItemID) == "" {
		return checkpoints.RewindResult{}, fmt.Errorf("%w: session_id and item_id are required", ErrInvalidArgument)
	}
	var res checkpoints.RewindResult
	var settled []PendingPrompt
	err := s.withOpenSession(ctx, req.SessionID, func(_ chatjournal.Session) error {
		opID := strings.TrimSpace(req.OperationID)
		if opID == "" {
			opID = newChatID("rew")
		}
		callerKey := strings.TrimSpace(req.CallerKey)
		if callerKey == "" {
			callerKey = "rpc"
		}
		s.FlushStream(req.SessionID)
		var rerr error
		res, rerr = s.rewinder.ExecuteRewind(ctx, checkpoints.RewindRequest{
			OperationID:   opID,
			CallerKey:     callerKey,
			SessionID:     req.SessionID,
			ItemID:        req.ItemID,
			ExpectedEpoch: req.ExpectedEpoch,
			RestoreFiles:  req.effectiveRestoreFiles(),
		}, checkpoints.RewindHooks{
			RevertProvider: s.revertProvider,
		})
		if rerr == nil && res.Phase == checkpoints.PhaseCompleted && s.prompts != nil {
			settled = s.prompts.CancelSession(req.SessionID, "session rewound")
		}
		return rerr
	})
	if len(settled) > 0 {
		s.emitSettledPromptWires(settled)
	}
	return res, err
}

func (s *Service) ForkSession(ctx context.Context, req ForkRequest) (handoff.ForkResult, error) {
	if strings.TrimSpace(req.SourceSessionID) == "" || strings.TrimSpace(req.ThroughItemID) == "" {
		return handoff.ForkResult{}, fmt.Errorf("%w: source_session_id and through_item_id are required", ErrInvalidArgument)
	}
	var res handoff.ForkResult
	err := s.withOpenSession(ctx, req.SourceSessionID, func(_ chatjournal.Session) error {
		newID := strings.TrimSpace(req.NewSessionID)
		if newID == "" {
			newID = newChatID("chat")
		}
		tier := req.PreferredTier
		if tier == "" {
			tier = handoff.ForkTierPortable
		}
		var ferr error
		res, ferr = handoff.ExecuteFork(ctx, s.db, nil, handoff.ForkRequest{
			SourceSessionID: req.SourceSessionID,
			NewSessionID:    newID,
			ThroughItemID:   req.ThroughItemID,
			Capability: handoff.ForkCapability{
				Preferred:             tier,
				AllowPortableFallback: true,
			},
		})
		return ferr
	})
	return res, err
}

func (s *Service) HandoffSession(ctx context.Context, req HandoffRequest) (HandoffResult, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.TargetAgent) == "" {
		return HandoffResult{}, fmt.Errorf("%w: session_id and target_agent are required", ErrInvalidArgument)
	}
	var detachedLive adapters.LiveSession
	var out HandoffResult
	err := s.withOpenSession(ctx, req.SessionID, func(sess chatjournal.Session) error {
		state, err := s.journal.GetState(ctx, req.SessionID)
		if err != nil {
			return err
		}
		targetAgent := strings.TrimSpace(req.TargetAgent)
		if req.Commit && strings.TrimSpace(sess.ProviderKind) != targetAgent {
			return handoff.ErrHandoffNotAccepted
		}
		supportsApproval := AgentSupportsApproval(targetAgent)
		if req.TargetSupportsApproval != nil {
			supportsApproval = *req.TargetSupportsApproval
		}
		sw, err := handoff.PrepareHarnessSwitch(ctx, s.db, nil, handoff.HarnessSwitchRequest{
			SessionID:              req.SessionID,
			TargetProvider:         targetAgent,
			TargetModel:            strings.TrimSpace(req.TargetModel),
			RequestedPermission:    req.RequestedPermission,
			TargetSupportsApproval: supportsApproval,
		})
		if err != nil {
			return err
		}
		autoResumed, err := s.delivery.AutoResumeUsageLimitOnAgentSwitch(
			ctx, req.SessionID, sw.FromProvider, sw.ToProvider, state.LastSequence,
		)
		if err != nil {
			return err
		}
		if req.Commit {
			if err := handoff.CommitHarnessSwitch(
				ctx, s.db, nil, req.SessionID, strings.TrimSpace(req.NewProviderSessionID),
			); err != nil {
				return err
			}
			sw.ContextRequired = false
		}
		if !strings.EqualFold(strings.TrimSpace(sw.FromProvider), strings.TrimSpace(sw.ToProvider)) {
			detachedLive = s.detachLiveSession(req.SessionID, false)
		}
		out = HandoffResult{
			SessionID:        req.SessionID,
			FromAgent:        sw.FromProvider,
			TargetAgent:      sw.ToProvider,
			EffectiveMode:    sw.EffectiveMode,
			RestoredOriginal: sw.RestoredOriginal,
			DividerItemID:    sw.DividerItemID,
			ContextRequired:  sw.ContextRequired,
			AutoResumed:      autoResumed,
		}
		return nil
	})
	if detachedLive != nil {
		_ = detachedLive.Close(ctx)
	}
	return out, err
}

func (s *Service) HistoryPage(ctx context.Context, req HistoryPageRequest) (chatjournal.HistoryPage, error) {
	if strings.TrimSpace(req.SessionID) == "" {
		return chatjournal.HistoryPage{}, fmt.Errorf("%w: session_id is required", ErrInvalidArgument)
	}
	return s.journal.ReadHistoryPage(ctx, req.SessionID, chatjournal.HistoryPageRequest{
		Epoch:          req.Epoch,
		BeforeSequence: req.BeforeSequence,
		Limit:          req.Limit,
		BudgetBytes:    req.BudgetBytes,
	})
}

func (s *Service) ListQueue(ctx context.Context, sessionID, explicitEpoch string) (QueueListResult, error) {
	epoch, err := s.resolveEpoch(ctx, sessionID, explicitEpoch)
	if err != nil {
		return QueueListResult{}, err
	}
	cards, err := s.delivery.ListQueueCards(ctx, sessionID, epoch)
	if err != nil {
		return QueueListResult{}, err
	}
	rev, err := s.delivery.QueueRevision(ctx, sessionID, epoch)
	if err != nil {
		return QueueListResult{}, err
	}
	return QueueListResult{
		SessionID:     sessionID,
		Epoch:         epoch,
		QueueRevision: rev,
		Cards:         cards,
	}, nil
}

func (s *Service) EditQueueCard(ctx context.Context, req EditQueueCardRequest) (EditQueueCardResult, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.MessageID) == "" {
		return EditQueueCardResult{}, fmt.Errorf("%w: session_id and message_id are required", ErrInvalidArgument)
	}
	var out EditQueueCardResult
	err := s.withOpenSession(ctx, req.SessionID, func(_ chatjournal.Session) error {
		epoch, err := s.resolveEpoch(ctx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		payloadPtr := req.PayloadJSON
		if payloadPtr == nil && req.Text != nil {
			encoded := encodeTextPayload(*req.Text)
			payloadPtr = &encoded
		}
		supportsApproval := true
		if req.TargetSupportsApproval != nil {
			supportsApproval = *req.TargetSupportsApproval
		} else if req.TargetAgent != nil && strings.TrimSpace(*req.TargetAgent) != "" {
			supportsApproval = AgentSupportsApproval(strings.TrimSpace(*req.TargetAgent))
		}
		res, err := s.delivery.EditQueuedCard(ctx, delivery.EditQueuedCardRequest{
			SessionID:              req.SessionID,
			Epoch:                  epoch,
			MessageID:              req.MessageID,
			OwnerID:                req.OwnerID,
			CallerKey:              req.CallerKey,
			EditID:                 req.EditID,
			PayloadJSON:            payloadPtr,
			TargetAgent:            req.TargetAgent,
			OptionsJSON:            req.OptionsJSON,
			RequestedPermission:    req.RequestedPermission,
			TargetSupportsApproval: supportsApproval,
		})
		if err != nil {
			return err
		}
		out = EditQueueCardResult{
			OK:            true,
			MessageID:     req.MessageID,
			QueueRevision: res.QueueRevision,
			EffectiveMode: res.EffectiveMode,
		}
		return nil
	})
	return out, err
}

func (s *Service) ReorderQueue(ctx context.Context, req ReorderQueueRequest) (string, error) {
	if strings.TrimSpace(req.SessionID) == "" || len(req.MessageIDs) == 0 {
		return "", fmt.Errorf("%w: session_id and message_ids are required", ErrInvalidArgument)
	}
	var rev string
	err := s.withOpenSession(ctx, req.SessionID, func(_ chatjournal.Session) error {
		epoch, err := s.resolveEpoch(ctx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		rev, err = s.delivery.ReorderQueue(ctx, req.SessionID, epoch, req.MessageIDs)
		return err
	})
	return rev, err
}

func (s *Service) RemoveQueueCard(ctx context.Context, req RemoveQueueCardRequest) (string, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.MessageID) == "" {
		return "", fmt.Errorf("%w: session_id and message_id are required", ErrInvalidArgument)
	}
	var rev string
	err := s.withOpenSession(ctx, req.SessionID, func(_ chatjournal.Session) error {
		epoch, err := s.resolveEpoch(ctx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		rev, err = s.delivery.RemoveQueuedCard(ctx, req.SessionID, epoch, req.MessageID)
		return err
	})
	return rev, err
}

func (s *Service) SendAllQueue(ctx context.Context, req SendAllQueueRequest) (delivery.SendAllResult, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.ExpectedRevision) == "" {
		return delivery.SendAllResult{}, fmt.Errorf("%w: session_id and expected_revision are required", ErrInvalidArgument)
	}
	var res delivery.SendAllResult
	err := s.withOpenSession(ctx, req.SessionID, func(sess chatjournal.Session) error {
		epoch, err := s.resolveEpoch(ctx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		opID := strings.TrimSpace(req.ClientOpID)
		if opID == "" {
			opID = newChatID("sendall")
		}
		res, err = s.delivery.SendAll(ctx, delivery.SendAllRequest{
			SessionID:           req.SessionID,
			Epoch:               epoch,
			ClientOpID:          opID,
			ExpectedRevision:    req.ExpectedRevision,
			MessageIDs:          req.MessageIDs,
			LiveTurnItemID:      req.LiveTurnItemID,
			CurrentAgent:        sess.ProviderKind,
			ChildReady:          req.ChildReady,
			Stopping:            req.Stopping,
			TargetApprovalCheck: AgentSupportsApproval,
		})
		return err
	})
	return res, err
}

func (s *Service) ResumeQueue(ctx context.Context, sessionID, explicitEpoch string) (string, error) {
	var rev string
	err := s.withOpenSession(ctx, sessionID, func(_ chatjournal.Session) error {
		state, err := s.journal.GetState(ctx, sessionID)
		if err != nil {
			return err
		}
		epoch := explicitEpoch
		if epoch == "" {
			epoch = state.Epoch
		}
		if err := s.delivery.ResumeQueue(ctx, sessionID, epoch, state.LastSequence); err != nil {
			return err
		}
		rev, err = s.delivery.QueueRevision(ctx, sessionID, epoch)
		return err
	})
	return rev, err
}

func (s *Service) ListModels(ctx context.Context, req ListModelsRequest) (catalog.Entry, error) {
	agentKind := strings.TrimSpace(req.AgentKind)
	if agentKind == "" {
		return catalog.Entry{}, fmt.Errorf("%w: agent_kind is required", ErrInvalidArgument)
	}
	envID := strings.TrimSpace(req.EnvID)
	wslDistro := strings.TrimSpace(req.WSLDistro)
	if envID == "" && wslDistro == "" && strings.TrimSpace(req.WorkspaceID) != "" {
		envID = s.lookupWorkspaceEnvID(ctx, strings.TrimSpace(req.WorkspaceID))
	}
	wslDistro = resolveWSLDistro(envID, wslDistro)
	scopeKey := strings.TrimSpace(req.ScopeKey)
	if scopeKey == "" {
		scopeKey = agentKind
	}
	scopeKey = catalog.CanonicalScopeKey(scopeKey, wslDistro)
	scope := catalog.Scope{
		ScopeKey:   scopeKey,
		AccountKey: strings.TrimSpace(req.AccountKey),
		AgentKind:  agentKind,
		WSLDistro:  wslDistro,
		InputStamp: strings.TrimSpace(req.InputStamp),
	}
	probe := s.effectiveCatalogProbe()
	entry, err := s.catalog.GetOrProbe(ctx, scope, probe)
	if err != nil {
		if errors.Is(err, catalog.ErrInvalidArgument) && probe == nil {
			return catalog.Entry{
				ScopeKey:  scope.ScopeKey,
				AgentKind: scope.AgentKind,
				Status:    catalog.StatusUnavailable,
				Models:    []catalog.ModelInfo{},
			}, nil
		}
		return catalog.Entry{}, err
	}
	return entry, nil
}

func (s *Service) UploadAttachment(
	ctx context.Context,
	params rpcv1.ChatAttachmentUploadParams,
) (rpcv1.ChatAttachmentUploadResult, error) {
	dataB64 := strings.TrimSpace(params.DataBase64)
	sourcePath := strings.TrimSpace(params.SourcePath)
	if dataB64 == "" && sourcePath == "" {
		return rpcv1.ChatAttachmentUploadResult{}, fmt.Errorf("%w: data_base64 or source_path is required", ErrInvalidArgument)
	}
	if dataB64 != "" && sourcePath != "" {
		return rpcv1.ChatAttachmentUploadResult{}, fmt.Errorf("%w: provide either data_base64 or source_path, not both", ErrInvalidArgument)
	}
	var data []byte
	name := strings.TrimSpace(params.Name)
	if dataB64 != "" {
		if int64(base64.StdEncoding.DecodedLen(len(dataB64))) > attachments.MaxAttachmentBytes+3 {
			return rpcv1.ChatAttachmentUploadResult{}, attachments.ErrUploadSizeExceeded
		}
		decoded, err := base64.StdEncoding.DecodeString(dataB64)
		if err != nil {
			return rpcv1.ChatAttachmentUploadResult{}, fmt.Errorf("%w: invalid data_base64: %v", ErrInvalidArgument, err)
		}
		if int64(len(decoded)) > attachments.MaxAttachmentBytes {
			return rpcv1.ChatAttachmentUploadResult{}, attachments.ErrUploadSizeExceeded
		}
		data = decoded
	} else {
		rawBytes, err := attachments.ReadBoundedRegularFile(sourcePath, attachments.MaxAttachmentBytes)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return rpcv1.ChatAttachmentUploadResult{}, fmt.Errorf("%w: source_path not found: %s", ErrSourceNotFound, sourcePath)
			}
			return rpcv1.ChatAttachmentUploadResult{}, err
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
	uploadID, err := s.attachments.StartUpload(callerKey, name, int64(len(data)))
	if err != nil {
		return rpcv1.ChatAttachmentUploadResult{}, err
	}
	if _, err := s.attachments.AppendChunk(callerKey, uploadID, 0, data); err != nil {
		_ = s.attachments.AbortUpload(callerKey, uploadID)
		return rpcv1.ChatAttachmentUploadResult{}, err
	}
	res, err := s.attachments.CommitUpload(ctx, callerKey, uploadID)
	if err != nil {
		_ = s.attachments.AbortUpload(callerKey, uploadID)
		return rpcv1.ChatAttachmentUploadResult{}, err
	}
	ref := rpcv1.ChatAttachmentRef{
		ID:        res.UploadID,
		Name:      res.Name,
		Path:      res.Path,
		MimeType:  attachments.AttachmentMIMEType(rpcv1.ChatAttachmentRef{Name: res.Name}, data),
		SizeBytes: res.ByteLength,
		SHA256:    res.ContentHash,
	}
	return rpcv1.ChatAttachmentUploadResult{
		Attachment:   ref,
		Deduplicated: res.Deduplicated,
	}, nil
}

func (s *Service) resolveEpoch(ctx context.Context, sessionID, explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit), nil
	}
	st, err := s.journal.GetState(ctx, sessionID)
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

func isSessionRecordClosed(sess chatjournal.Session) bool {
	return sess.ClosedAt != nil || sess.ClaimStatus == "closed"
}

func normalizeSessionEnvID(envID, wslDistro string) string {
	env := strings.TrimSpace(envID)
	distro := strings.TrimSpace(wslDistro)
	if env == "" {
		if distro != "" {
			return "wsl:" + distro
		}
		return "local"
	}
	return env
}

func resolveWSLDistro(envID, wslDistro string) string {
	if distro := strings.TrimSpace(wslDistro); distro != "" {
		return distro
	}
	env := strings.TrimSpace(envID)
	if len(env) > 4 && strings.EqualFold(env[:4], "wsl:") {
		return strings.TrimSpace(env[4:])
	}
	return ""
}

func (s *Service) lookupWorkspaceEnvID(ctx context.Context, workspaceID string) string {
	if s.db == nil || workspaceID == "" {
		return ""
	}
	var envID string
	if err := s.db.QueryRowContext(ctx, `SELECT env_id FROM workspaces WHERE id = ?`, workspaceID).Scan(&envID); err != nil {
		return ""
	}
	return strings.TrimSpace(envID)
}
