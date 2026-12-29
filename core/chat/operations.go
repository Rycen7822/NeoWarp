package chat

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/agui"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/claude"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/extplugin"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/pi"
	"github.com/Rycen7822/NeoWarp/core/chat/attachments"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	"github.com/Rycen7822/NeoWarp/core/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
)

type CreateSessionRequest struct {
	ID                string                  `json:"id,omitempty"`
	WorkspaceID       string                  `json:"workspace_id,omitempty"`
	EnvID             string                  `json:"env_id,omitempty"`
	WSLDistro         string                  `json:"wsl_distro,omitempty"`
	WorkspaceDir      string                  `json:"workspace_dir"`
	ProviderKind      string                  `json:"provider_kind"`
	ProviderSessionID string                  `json:"provider_session_id,omitempty"`
	AccountHome       string                  `json:"account_home,omitempty"`
	PermissionMode    delivery.PermissionMode `json:"permission_mode,omitempty"`
	Title             string                  `json:"title,omitempty"`
	Epoch             string                  `json:"epoch,omitempty"`
}

type SessionSnapshot struct {
	Session          chatjournal.Session  `json:"session"`
	State            chatjournal.State    `json:"state"`
	Busy             bool                 `json:"busy"`
	Compacting       bool                 `json:"compacting,omitempty"`
	ActiveTurnItemID string               `json:"active_turn_item_id,omitempty"`
	PermissionMode   string               `json:"permission_mode,omitempty"`
	Model            string               `json:"model,omitempty"`
	ModelLabel       string               `json:"model_label,omitempty"`
	Effort           string               `json:"effort,omitempty"`
	Fast             bool                 `json:"fast,omitempty"`
	PlanMode         bool                 `json:"plan_mode,omitempty"`
	ContextUsage     *adapters.TokenUsage `json:"context_usage,omitempty"`
	PlanSteps        []adapters.PlanStep  `json:"plan_steps,omitempty"`
	ThreadGoal       *delivery.ThreadGoal `json:"thread_goal,omitempty"`
	QueuePause       *delivery.PauseState `json:"queue_pause,omitempty"`
}

type UpdateSessionOptionsRequest struct {
	SessionID      string                  `json:"session_id"`
	PermissionMode delivery.PermissionMode `json:"permission_mode,omitempty"`
	Model          *string                 `json:"model,omitempty"`
	Effort         *string                 `json:"effort,omitempty"`
	Fast           *bool                   `json:"fast,omitempty"`
	PlanMode       *bool                   `json:"plan_mode,omitempty"`
	Title          *string                 `json:"title,omitempty"`
	ThreadGoal     *string                 `json:"thread_goal,omitempty"`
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
	SessionID   string                       `json:"session_id"`
	Epoch       string                       `json:"epoch"`
	MessageID   string                       `json:"message_id"`
	Admission   delivery.SendAdmissionResult `json:"admission"`
	TurnRunning bool                         `json:"turn_running"`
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

type ClearSessionResult struct {
	OK              bool   `json:"ok"`
	SessionID       string `json:"session_id"`
	Epoch           string `json:"epoch"`
	ContextBoundary int64  `json:"context_boundary"`
	DividerItemID   string `json:"divider_item_id"`
	QueuePaused     bool   `json:"queue_paused"`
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

type SteerQueuedCardRequest struct {
	SessionID      string `json:"session_id"`
	Epoch          string `json:"epoch,omitempty"`
	MessageID      string `json:"message_id"`
	LiveTurnItemID string `json:"live_turn_item_id,omitempty"`
	ChildReady     bool   `json:"child_ready,omitempty"`
	Stopping       bool   `json:"stopping,omitempty"`
}

type SteerQueuedCardResult struct {
	OK              bool                    `json:"ok"`
	SessionID       string                  `json:"session_id"`
	Epoch           string                  `json:"epoch"`
	MessageID       string                  `json:"message_id"`
	SteerTurnItemID string                  `json:"steer_turn_item_id"`
	EffectiveMode   delivery.PermissionMode `json:"effective_mode"`
	QueueRevision   string                  `json:"queue_revision"`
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
	ScopeKey     string `json:"scope_key,omitempty"`
	AgentKind    string `json:"agent_kind"`
	AccountKey   string `json:"account_key,omitempty"`
	InputStamp   string `json:"input_stamp,omitempty"`
	ForceRefresh bool   `json:"force_refresh,omitempty"`
	WorkspaceID  string `json:"workspace_id,omitempty"`
	EnvID        string `json:"env_id,omitempty"`
	WSLDistro    string `json:"wsl_distro,omitempty"`
	BotID        string `json:"bot_id,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	AuthHeader   string `json:"auth_header,omitempty"`
	AuthToken    string `json:"auth_token,omitempty"`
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
	if rawPerm := delivery.PermissionMode(strings.TrimSpace(string(req.PermissionMode))); rawPerm != "" && !rawPerm.Valid() {
		return SessionSnapshot{}, fmt.Errorf("%w: %q", delivery.ErrInvalidPermissionMode, req.PermissionMode)
	}
	providerKind := strings.TrimSpace(req.ProviderKind)
	if providerKind != "" {
		providerKind = CanonicalProvider(providerKind)
	}
	initialPerm := delivery.InitialPermissionForProvider(providerKind, req.PermissionMode)
	sess := chatjournal.Session{
		ID:                id,
		WorkspaceID:       workspaceID,
		EnvID:             normalizeSessionEnvID(envID, wslDistro),
		WorkspaceDir:      strings.TrimSpace(req.WorkspaceDir),
		ProviderKind:      providerKind,
		ProviderSessionID: strings.TrimSpace(req.ProviderSessionID),
		AccountHome:       strings.TrimSpace(req.AccountHome),
		PermissionMode:    string(initialPerm),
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

	rows, err := s.readDB().QueryContext(ctx, query, args...)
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

type ItemOutputRequest struct {
	SessionID string `json:"session_id"`
	Epoch     string `json:"epoch,omitempty"`
	ItemID    string `json:"item_id"`
}

type ItemOutputResult struct {
	SessionID string `json:"session_id"`
	Epoch     string `json:"epoch"`
	ItemID    string `json:"item_id"`
	Output    string `json:"output"`
	Found     bool   `json:"found"`
}

func (s *Service) GetSession(ctx context.Context, sessionID string) (SessionSnapshot, error) {
	if strings.TrimSpace(sessionID) != "" && !s.isTurnRunning(sessionID) && !s.hasActiveDispatch(sessionID) {
		syncCtx, syncCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		_, _ = s.syncExternalTranscript(syncCtx, sessionID, false, false)
		syncCancel()
	}
	return s.loadSessionSnapshot(ctx, sessionID)
}

func (s *Service) loadSessionSnapshot(ctx context.Context, sessionID string) (SessionSnapshot, error) {
	sess, state, err := s.journal.GetSessionAndState(ctx, sessionID)
	if err != nil {
		return SessionSnapshot{}, err
	}
	opts := s.loadSessionOptions(ctx, sessionID)
	liveTurnID, liveRunning := s.activeLiveTurnInfo(sessionID)
	activeTurn := strings.TrimSpace(state.ActiveTurnItemID)
	if liveRunning && liveTurnID != "" {
		activeTurn = liveTurnID
	}
	busy := liveRunning || s.hasActiveDispatch(sessionID) || strings.TrimSpace(state.ActiveTurnItemID) != ""
	permMode := strings.TrimSpace(state.PermissionMode)
	if permMode == "" {
		permMode = string(delivery.PermissionAsk)
	}
	if strings.EqualFold(strings.TrimSpace(sess.ProviderKind), "pi") {
		permMode = string(delivery.PermissionFullAccess)
	}
	model := opts.Model
	effort := opts.Effort
	if _, entry := s.currentLiveSession(sessionID); entry != nil {
		s.liveMu.Lock()
		if model == "" {
			model = entry.model
		}
		if effort == "" {
			effort = entry.effort
		}
		s.liveMu.Unlock()
	}
	var usage *adapters.TokenUsage
	if liveUsage := s.activeLiveTurnUsage(sessionID); liveUsage != nil {
		cp := *liveUsage
		usage = &cp
	} else if raw := strings.TrimSpace(state.ContextUsageJSON); raw != "" {
		var u adapters.TokenUsage
		if json.Unmarshal([]byte(raw), &u) == nil {
			usage = &u
		}
	}
	modelLabel := ""
	if cachedModel, ok := s.lookupCachedModel(ctx, sess, model); ok {
		modelLabel = strings.TrimSpace(cachedModel.DisplayName)
		if usage != nil && usage.ContextWindow <= 0 && cachedModel.ContextWindow > 0 {
			usage.ContextWindow = int64(cachedModel.ContextWindow)
		}
	}
	if usage != nil && usage.ContextWindow > 0 {
		usage.ContextWindow = adapters.EffectiveProviderContextWindow(sess.ProviderKind, usage.ContextWindow)
	}
	planSteps := s.getCachedPlanSteps(sessionID)
	if len(planSteps) == 0 && strings.TrimSpace(opts.PlanStepsJSON) != "" {
		var parsed []adapters.PlanStep
		if json.Unmarshal([]byte(opts.PlanStepsJSON), &parsed) == nil && len(parsed) > 0 {
			planSteps = parsed
		}
	}
	var goal *delivery.ThreadGoal
	if raw := strings.TrimSpace(state.ThreadGoalJSON); raw != "" {
		var g delivery.ThreadGoal
		if json.Unmarshal([]byte(raw), &g) == nil && strings.TrimSpace(g.Text) != "" {
			goal = &g
		}
	}
	var pause *delivery.PauseState
	if raw := strings.TrimSpace(state.QueuePauseJSON); raw != "" {
		var ps delivery.PauseState
		if json.Unmarshal([]byte(raw), &ps) == nil && (ps.IsPaused() || ps.ResumedSequence > 0) {
			pause = &ps
		}
	}
	return SessionSnapshot{
		Session:          sess,
		State:            state,
		Busy:             busy,
		Compacting:       s.isLiveTurnCompacting(sessionID),
		ActiveTurnItemID: activeTurn,
		PermissionMode:   permMode,
		Model:            model,
		ModelLabel:       modelLabel,
		Effort:           effort,
		Fast:             opts.Fast,
		PlanMode:         strings.EqualFold(strings.TrimSpace(state.InteractionMode), "plan"),
		ContextUsage:     usage,
		PlanSteps:        planSteps,
		ThreadGoal:       goal,
		QueuePause:       pause,
	}, nil
}

// UpdateSessionOptions persists session option updates and propagates permission,
// model, and effort changes immediately to any active LiveSession.
func (s *Service) UpdateSessionOptions(
	ctx context.Context,
	req UpdateSessionOptionsRequest,
) (SessionSnapshot, error) {
	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		return SessionSnapshot{}, fmt.Errorf("%w: session_id is required", ErrInvalidArgument)
	}
	sess, err := s.journal.GetSession(ctx, sessID)
	if err != nil {
		return SessionSnapshot{}, err
	}
	if isSessionRecordClosed(sess) {
		return SessionSnapshot{}, ErrSessionClosed
	}
	var validatedPerm delivery.PermissionMode
	if req.PermissionMode != "" {
		validatedPerm, err = delivery.ValidateExplicitPermissionUpdate(
			sess.ProviderKind, req.PermissionMode, AgentSupportsApproval(sess.ProviderKind),
		)
		if err != nil {
			return SessionSnapshot{}, err
		}
	}
	curOpts := s.loadSessionOptions(ctx, sessID)
	nextOpts := curOpts
	if req.Model != nil {
		nextOpts.Model = strings.TrimSpace(*req.Model)
	}
	if req.Effort != nil {
		nextOpts.Effort = strings.TrimSpace(*req.Effort)
	}
	if req.Fast != nil {
		nextOpts.Fast = *req.Fast
	}

	if live, entry := s.currentLiveSession(sessID); live != nil &&
		entry != nil && entry.providerKind == CanonicalProvider(sess.ProviderKind) {
		if validatedPerm != "" {
			wantPerm := mapDeliveryPermToAdapter(sess.ProviderKind, validatedPerm)
			if serr := live.SetPermissionMode(ctx, wantPerm); serr != nil {
				if errors.Is(serr, adapters.ErrTransportClosed) {
					s.evictLiveSessionEntry(sessID, entry, false)
					live = nil
				} else {
					return SessionSnapshot{}, serr
				}
			} else {
				s.liveMu.Lock()
				entry.perm = wantPerm
				s.liveMu.Unlock()
			}
		}
		if live != nil && s.getSessionLiveCtx(sessID, entry) != nil && (req.Model != nil || req.Effort != nil) {
			if serr := live.SetModel(ctx, nextOpts.Model, nextOpts.Effort); serr != nil {
				if errors.Is(serr, adapters.ErrTransportClosed) {
					s.evictLiveSessionEntry(sessID, entry, false)
				} else {
					return SessionSnapshot{}, serr
				}
			} else {
				s.liveMu.Lock()
				if req.Model != nil && entry.model != nextOpts.Model {
					entry.contextWindow = 0
					entry.lastUsageJSON = ""
				}
				entry.model = nextOpts.Model
				entry.effort = nextOpts.Effort
				s.liveMu.Unlock()
			}
		}
	}

	var snap SessionSnapshot
	err = s.withOpenSession(ctx, sessID, func(curSess chatjournal.Session) error {
		providerChanged := CanonicalProvider(curSess.ProviderKind) != CanonicalProvider(sess.ProviderKind)
		if providerChanged && (req.PermissionMode != "" || req.Model != nil || req.Effort != nil || req.Fast != nil) {
			return fmt.Errorf("%w: session provider changed from %s to %s",
				handoff.ErrHandoffNotAccepted, sess.ProviderKind, curSess.ProviderKind)
		}
		now := chatjournal.FormatTime(time.Now().UTC())
		if req.PermissionMode != "" {
			revalidatedPerm, verr := delivery.ValidateExplicitPermissionUpdate(
				curSess.ProviderKind, req.PermissionMode, AgentSupportsApproval(curSess.ProviderKind),
			)
			if verr != nil {
				return verr
			}
			if _, err := s.db.ExecContext(ctx,
				`UPDATE chat_state SET permission_mode = ?, last_activity_at = ? WHERE session_id = ?`,
				string(revalidatedPerm), now, sessID,
			); err != nil {
				return err
			}
		}
		if req.PlanMode != nil {
			mode := "default"
			if *req.PlanMode {
				mode = "plan"
			}
			if _, err := s.db.ExecContext(ctx,
				`UPDATE chat_state SET interaction_mode = ?, last_activity_at = ? WHERE session_id = ?`,
				mode, now, sessID,
			); err != nil {
				return err
			}
		}
		if req.ThreadGoal != nil {
			goalJSON := ""
			if trimmed := strings.TrimSpace(*req.ThreadGoal); trimmed != "" {
				raw, _ := json.Marshal(delivery.ThreadGoal{
					Text:   trimmed,
					SentAs: "goal",
					Status: "active",
				})
				goalJSON = string(raw)
			}
			if _, err := s.db.ExecContext(ctx,
				`UPDATE chat_state SET thread_goal_json = ?, last_activity_at = ? WHERE session_id = ?`,
				goalJSON, now, sessID,
			); err != nil {
				return err
			}
		}
		if req.Title != nil {
			trimmedTitle := strings.TrimSpace(*req.Title)
			if _, err := s.db.ExecContext(ctx,
				`UPDATE chat_sessions SET title = ?, updated_at = ? WHERE id = ?`,
				trimmedTitle, now, sessID,
			); err != nil {
				return err
			}
			titleSource := ""
			if trimmedTitle != "" {
				titleSource = "user"
			}
			if err := s.saveSessionTitleSource(ctx, sessID, titleSource); err != nil {
				return err
			}
		}
		if req.Model != nil || req.Effort != nil || req.Fast != nil {
			mergedOpts := s.loadSessionOptions(ctx, sessID)
			modelChanged := req.Model != nil && mergedOpts.Model != strings.TrimSpace(*req.Model)
			if req.Model != nil {
				mergedOpts.Model = strings.TrimSpace(*req.Model)
			}
			if req.Effort != nil {
				mergedOpts.Effort = strings.TrimSpace(*req.Effort)
			}
			if req.Fast != nil {
				mergedOpts.Fast = *req.Fast
			}
			if err := s.saveSessionOptions(ctx, sessID, mergedOpts); err != nil {
				return err
			}
			if modelChanged {
				var prevUsageRaw string
				if s.db.QueryRowContext(ctx,
					`SELECT context_usage_json FROM chat_state WHERE session_id = ?`, sessID,
				).Scan(&prevUsageRaw) == nil && strings.TrimSpace(prevUsageRaw) != "" {
					var prevUsage adapters.TokenUsage
					if json.Unmarshal([]byte(prevUsageRaw), &prevUsage) == nil && prevUsage.ContextWindow > 0 {
						prevUsage.ContextWindow = 0
						if updatedRaw, merr := json.Marshal(&prevUsage); merr == nil {
							_, _ = s.db.ExecContext(ctx,
								`UPDATE chat_state SET context_usage_json = ?, last_activity_at = ? WHERE session_id = ?`,
								string(updatedRaw), now, sessID,
							)
						}
					}
				}
			}
		}
		var lerr error
		snap, lerr = s.loadSessionSnapshot(ctx, sessID)
		return lerr
	})
	if err == nil && req.Title != nil {
		trimmedTitle := strings.TrimSpace(*req.Title)
		s.syncSessionTitleToProvider(ctx, snap.Session, trimmedTitle)
		s.emitSessionTitleEvent(sessID, snap.State.Epoch, trimmedTitle, "user", snap.Busy)
		if s.opts.OnSessionTitleChanged != nil {
			s.opts.OnSessionTitleChanged(sessID, trimmedTitle, "user")
		}
	}
	return snap, err
}

func (s *Service) syncSessionTitleToProvider(ctx context.Context, sess chatjournal.Session, title string) {
	sessID := strings.TrimSpace(sess.ID)
	if sessID == "" {
		return
	}
	canonProvider := CanonicalProvider(sess.ProviderKind)
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if live, entry := s.currentLiveSession(sessID); live != nil && entry != nil && entry.providerKind == canonProvider {
		if setter, ok := liveCapability[adapters.TitleSetter](
			live, func(c agenthost.SessionCapabilities) bool { return c.TitleSetter },
		); ok {
			syncCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
			serr := setter.SetTitle(syncCtx, title)
			cancel()
			if serr == nil || !errors.Is(serr, adapters.ErrTransportClosed) {
				return
			}
			s.evictLiveSessionEntry(sessID, entry, false)
		} else {
			return
		}
	}
	if title == "" {
		return
	}
	pid := strings.TrimSpace(sess.ProviderSessionID)
	if pid == "" {
		return
	}
	wslDistro := resolveWSLDistro(sess.EnvID, "")
	if wslDistro != "" {
		return
	}
	switch canonProvider {
	case "claude":
		_ = claude.WriteCustomTitle(sess.WorkspaceDir, sess.AccountHome, pid, title)
	case "pi":
		_ = pi.AppendSessionNameToFile(pid, title)
	case "antigravity":
		syncCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
		_ = acp.SyncAntigravityTitleIfConfigured(syncCtx, nil, "", pid, title)
		cancel()
	}
}

func (s *Service) GetState(ctx context.Context, sessionID string) (chatjournal.State, error) {
	return s.journal.GetState(ctx, sessionID)
}

func (s *Service) CloseSession(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.FlushStream(sessionID)
	var preSettled []PendingPrompt
	if s.prompts != nil && !s.isSessionClosed(sessionID) &&
		(s.hasActiveLiveSession(sessionID) || s.prompts.HasActiveForSession(sessionID)) {
		preSettled = s.prompts.CancelSession(sessionID, "session closed")
	}
	s.sendMu.Lock()
	now := chatjournal.FormatTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx, `
	UPDATE chat_sessions
	SET claim_status = 'closed', owner_pid = 0, owner_started_at = 0,
	    lease_expires_at = '', closed_at = ?, updated_at = ?
	WHERE id = ?`, now, now, sessionID)
	if err != nil {
		s.sendMu.Unlock()
		if len(preSettled) > 0 {
			s.recordSettledPrompts(nil, preSettled)
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		s.sendMu.Unlock()
		if len(preSettled) > 0 {
			s.recordSettledPrompts(nil, preSettled)
		}
		return chatjournal.ErrNotFound
	}
	detachedLive := s.detachLiveSession(sessionID, true)
	settled := preSettled
	if s.prompts != nil {
		settled = append(settled, s.prompts.CloseSession(sessionID, "session closed")...)
	}
	s.sendMu.Unlock()

	if len(settled) > 0 {
		s.emitSettledPromptWires(settled)
	}
	s.stopExternalSyncPoller(sessionID)
	s.resetExternalSyncState(sessionID)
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
	if !s.isTurnRunning(req.SessionID) && !s.hasActiveDispatch(req.SessionID) {
		syncCtx, syncCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		_, _ = s.syncExternalTranscript(syncCtx, req.SessionID, true, false)
		syncCancel()
	}
	var out SendResult
	var dispatch *liveDispatchInput
	var userWire *chatjournal.WireItem
	var dividerWire *chatjournal.WireItem
	var detachedLive adapters.LiveSession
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
		if mode == delivery.ModeSteer && steerTurn == "" {
			steerTurn = state.ActiveTurnItemID
		}
		childReady := req.ChildReady || s.hasActiveLiveSession(sess.ID)
		targetAgent := strings.TrimSpace(req.TargetAgent)
		targetSupportsApproval := AgentSupportsApproval(targetAgent)
		if req.TargetSupportsApproval != nil {
			targetSupportsApproval = *req.TargetSupportsApproval
		}
		foreignOwned := s.isOwnedByAnotherLiveProcess(ctx, sess.ID)
		forceQueue := req.ForceQueue ||
			(mode != delivery.ModeSteer && (s.isTurnRunning(sess.ID) || s.hasActiveDispatch(sess.ID) || foreignOwned))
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
			ChildReady:             childReady,
			Stopping:               req.Stopping,
			SteerIntoTurnItemID:    steerTurn,
			ForceQueue:             forceQueue,
		})
		if err != nil {
			return err
		}
		turnRunning := s.isTurnRunning(sess.ID) || s.hasActiveDispatch(sess.ID) || strings.TrimSpace(state.ActiveTurnItemID) != ""
		if res.Outcome == delivery.AdmissionImmediate {
			if res.SteerTurnItemID == "" && targetAgent != "" &&
				CanonicalProvider(targetAgent) != CanonicalProvider(sess.ProviderKind) {
				sw, serr := handoff.PrepareHarnessSwitch(ctx, s.db, nil, handoff.HarnessSwitchRequest{
					SessionID:              sess.ID,
					TargetProvider:         targetAgent,
					TargetModel:            strings.TrimSpace(req.Model),
					RequestedPermission:    res.EffectiveMode,
					TargetSupportsApproval: targetSupportsApproval,
					ExcludeSubmissionMsgID: msgID,
				})
				if serr != nil {
					s.setSubmissionDispatchState(ctx, sess.ID, state.Epoch, msgID, "rejected")
					return serr
				}
				dividerWire = buildHarnessSwitchDividerWire(sw)
				_, _ = s.delivery.AutoResumeUsageLimitOnAgentSwitch(
					ctx, sess.ID, sw.FromProvider, sw.ToProvider, state.LastSequence,
				)
				opts := s.loadSessionOptions(ctx, sess.ID)
				opts.Model = strings.TrimSpace(req.Model)
				opts.Effort = ""
				opts.Fast = false
				_ = s.saveSessionOptions(ctx, sess.ID, opts)
				detachedLive = s.detachLiveSession(sess.ID, false)
				if refreshed, gerr := s.journal.GetSession(ctx, sess.ID); gerr == nil {
					sess = refreshed
				}
				if updatedState, gerr := s.journal.GetState(ctx, sess.ID); gerr == nil {
					state = updatedState
				}
			}
			opts := s.loadSessionOptions(ctx, sess.ID)
			model := strings.TrimSpace(req.Model)
			if model == "" {
				model = opts.Model
			}
			effort := strings.TrimSpace(req.Effort)
			if effort == "" {
				effort = opts.Effort
			}
			fast := req.Fast
			if fast == nil {
				v := opts.Fast
				fast = &v
			}
			planMode := req.PlanMode
			if planMode == nil {
				v := strings.EqualFold(strings.TrimSpace(state.InteractionMode), "plan")
				planMode = &v
			}
			userTurnID := res.SteerTurnItemID
			if userTurnID == "" {
				userTurnID = "turn-" + msgID
			}
			nextSeq := state.LastSequence + 1
			if err := s.journal.UpsertItem(ctx, chatjournal.Item{
				SessionID:      sess.ID,
				Epoch:          state.Epoch,
				ItemID:         msgID,
				Ordinal:        nextSeq,
				Revision:       1,
				Sequence:       nextSeq,
				TurnItemID:     userTurnID,
				Kind:           chatjournal.ItemKindMessage,
				Role:           "user",
				LifecycleState: "completed",
				PayloadJSON:    payloadJSON,
			}); err != nil {
				return err
			}
			userWire = &chatjournal.WireItem{
				ItemID:         msgID,
				Kind:           chatjournal.ItemKindMessage,
				Role:           "user",
				TurnItemID:     userTurnID,
				LifecycleState: "completed",
				Text:           req.Text,
				PayloadJSON:    payloadJSON,
				CreatedAt:      chatjournal.FormatTime(time.Now().UTC()),
			}
			if s.liveAdaptersEnabled() {
				turnRunning = true
			}
			dispatch = &liveDispatchInput{
				Session:        sess,
				Epoch:          state.Epoch,
				MessageID:      msgID,
				Text:           req.Text,
				Attachments:    stagedAttachments,
				PermissionMode: res.EffectiveMode,
				Model:          model,
				Effort:         effort,
				Fast:           fast,
				PlanMode:       planMode,
				Steer:          mode == delivery.ModeSteer,
			}
		}
		out = SendResult{
			SessionID:   sess.ID,
			Epoch:       state.Epoch,
			MessageID:   msgID,
			Admission:   res,
			TurnRunning: turnRunning,
		}
		return nil
	})
	if detachedLive != nil {
		_ = detachedLive.Close(ctx)
	}
	if err != nil {
		return SendResult{}, err
	}
	if dividerWire != nil || userWire != nil {
		wires := make([]chatjournal.WireItem, 0, 2)
		if dividerWire != nil {
			wires = append(wires, *dividerWire)
		}
		if userWire != nil {
			wires = append(wires, *userWire)
		}
		s.emitWireBatch(out.SessionID, out.Epoch, wires, out.TurnRunning)
	}
	if dispatch != nil {
		s.startLiveDispatch(*dispatch)
	} else if out.Admission.Outcome == delivery.AdmissionQueued && s.liveAdaptersEnabled() &&
		!s.isTurnRunning(out.SessionID) && !s.hasActiveDispatch(out.SessionID) {
		if st, serr := s.journal.GetState(ctx, out.SessionID); serr == nil &&
			(strings.TrimSpace(st.ActiveTurnItemID) != "" || s.isOwnedByAnotherLiveProcess(ctx, out.SessionID)) {
			s.ensureForeignQueueWatcher(out.SessionID, out.Epoch)
		}
	}
	return out, nil
}

func (s *Service) StopSession(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var settled []PendingPrompt
	if s.prompts != nil && !s.isSessionClosed(sessionID) &&
		(s.hasActiveLiveSession(sessionID) || s.prompts.HasActiveForSession(sessionID)) {
		settled = s.prompts.CancelSession(sessionID, "session stopped")
	}
	var stateEpoch string
	var wasBusy bool
	var liveToInterrupt adapters.LiveSession
	var turnToStop *liveTurnState
	var stopClearGen uint64
	err := s.withOpenSession(ctx, sessionID, func(_ chatjournal.Session) error {
		state, err := s.journal.GetState(ctx, sessionID)
		if err != nil {
			return err
		}
		stateEpoch = state.Epoch
		stopClearGen = s.sessionClearGen(sessionID)
		s.FlushStream(sessionID)
		if s.prompts != nil {
			settled = append(settled, s.prompts.CancelSession(sessionID, "session stopped")...)
		}
		hadDispatch := s.cancelLiveDispatches(sessionID, true)
		turnToStop = s.currentLiveTurn(sessionID)
		wasBusy = hadDispatch || s.isTurnRunning(sessionID) || strings.TrimSpace(state.ActiveTurnItemID) != ""
		liveToInterrupt, _ = s.currentLiveSession(sessionID)
		s.rejectPendingSubmissions(ctx, sessionID, state.Epoch, delivery.NotAnsweredBeforeStopReason)
		if err := s.clearActiveTurnState(ctx, sessionID); err != nil {
			return err
		}
		if cards, qerr := s.delivery.ListQueueCards(ctx, sessionID, state.Epoch); qerr == nil && len(cards) > 0 {
			return s.delivery.SetPause(ctx, sessionID, delivery.PauseEntry{
				Reason:   delivery.PauseStopped,
				Sequence: state.LastSequence,
			})
		}
		return nil
	})
	finalized := false
	if err == nil && turnToStop != nil {
		finalized = s.finalizeLiveTurn(ctx, sessionID, turnToStop, "cancelled", "")
	}
	if len(settled) > 0 {
		recordCtx := ctx
		if err != nil {
			recordCtx = nil
		}
		s.recordSettledPrompts(recordCtx, settled)
	}
	if err == nil && !finalized && wasBusy && !s.isTurnRunning(sessionID) {
		s.emitWireBatchAtClearGen(sessionID, stateEpoch, stopClearGen, nil, false)
	}
	if err == nil && liveToInterrupt != nil {
		_ = liveToInterrupt.Interrupt(ctx)
	}
	if err == nil {
		s.maybeReleaseSessionOwnership(ctx, sessionID)
	}
	return err
}

func (s *Service) RewindSession(ctx context.Context, req RewindRequest) (checkpoints.RewindResult, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.ItemID) == "" {
		return checkpoints.RewindResult{}, fmt.Errorf("%w: session_id and item_id are required", ErrInvalidArgument)
	}
	if err := s.withOpenSession(ctx, req.SessionID, func(_ chatjournal.Session) error {
		return nil
	}); err != nil {
		return checkpoints.RewindResult{}, err
	}
	opID := strings.TrimSpace(req.OperationID)
	if opID == "" {
		opID = newChatID("rew")
	}
	callerKey := strings.TrimSpace(req.CallerKey)
	if callerKey == "" {
		callerKey = "rpc"
	}
	s.FlushStream(req.SessionID)
	res, err := s.rewinder.ExecuteRewind(ctx, checkpoints.RewindRequest{
		OperationID:   opID,
		CallerKey:     callerKey,
		SessionID:     req.SessionID,
		ItemID:        req.ItemID,
		ExpectedEpoch: req.ExpectedEpoch,
		RestoreFiles:  req.effectiveRestoreFiles(),
	}, checkpoints.RewindHooks{
		RevertProvider: s.revertProvider,
	})
	var settled []PendingPrompt
	if err == nil && res.Phase == checkpoints.PhaseCompleted {
		s.sendMu.Lock()
		s.cancelLiveDispatches(req.SessionID, false)
		s.liveMu.Lock()
		delete(s.liveTurns, req.SessionID)
		delete(s.turn1Ineligible, req.SessionID)
		if entry := s.liveSessions[req.SessionID]; entry != nil {
			entry.resetUsageCache()
		}
		s.liveMu.Unlock()
		if s.prompts != nil {
			settled = s.prompts.CancelSession(req.SessionID, "session rewound")
		}
		s.sendMu.Unlock()
	}
	if len(settled) > 0 {
		s.emitSettledPromptWires(settled)
	}
	if err == nil && res.Phase == checkpoints.PhaseCompleted {
		s.markExternalTranscriptBaseline(ctx, req.SessionID)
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

func buildHarnessSwitchDividerWire(sw handoff.HarnessSwitchResult) *chatjournal.WireItem {
	if strings.TrimSpace(sw.DividerItemID) == "" {
		return nil
	}
	return &chatjournal.WireItem{
		ItemID:         sw.DividerItemID,
		Kind:           chatjournal.ItemKindStatus,
		Role:           "system",
		LifecycleState: "completed",
		Text:           fmt.Sprintf("Switched from %s to %s", sw.FromProvider, sw.ToProvider),
		PayloadJSON:    sw.DividerPayloadJSON,
		CreatedAt:      sw.DividerCreatedAt,
		UpdatedAt:      sw.DividerCreatedAt,
	}
}

func (s *Service) HandoffSession(ctx context.Context, req HandoffRequest) (HandoffResult, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.TargetAgent) == "" {
		return HandoffResult{}, fmt.Errorf("%w: session_id and target_agent are required", ErrInvalidArgument)
	}
	var detachedLive adapters.LiveSession
	var activeTurn *liveTurnState
	var wasBusy bool
	var stateEpoch string
	var dividerWire *chatjournal.WireItem
	var handoffClearGen uint64
	var out HandoffResult
	err := s.withOpenSession(ctx, req.SessionID, func(sess chatjournal.Session) error {
		state, err := s.journal.GetState(ctx, req.SessionID)
		if err != nil {
			return err
		}
		stateEpoch = state.Epoch
		handoffClearGen = s.sessionClearGen(req.SessionID)
		targetAgent := strings.TrimSpace(req.TargetAgent)
		if req.Commit && CanonicalProvider(sess.ProviderKind) != CanonicalProvider(targetAgent) {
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
		dividerWire = buildHarnessSwitchDividerWire(sw)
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
		if CanonicalProvider(sw.FromProvider) != CanonicalProvider(sw.ToProvider) {
			opts := s.loadSessionOptions(ctx, req.SessionID)
			opts.Model = strings.TrimSpace(req.TargetModel)
			opts.Effort = ""
			opts.Fast = false
			if err := s.saveSessionOptions(ctx, req.SessionID, opts); err != nil {
				return err
			}
			hadDispatch := s.cancelLiveDispatches(req.SessionID, true)
			activeTurn = s.currentLiveTurn(req.SessionID)
			wasBusy = hadDispatch || s.isTurnRunning(req.SessionID) || strings.TrimSpace(state.ActiveTurnItemID) != ""
			if wasBusy {
				s.rejectPendingSubmissions(ctx, req.SessionID, state.Epoch, delivery.NotAnsweredBeforeStopReason)
				_ = s.clearActiveTurnState(ctx, req.SessionID)
			}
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
	if err == nil {
		finalized := false
		if activeTurn != nil {
			finalized = s.finalizeLiveTurn(ctx, req.SessionID, activeTurn, "cancelled", "")
		}
		running := s.isTurnRunning(req.SessionID)
		if dividerWire != nil {
			s.emitWireBatchAtClearGen(req.SessionID, stateEpoch, handoffClearGen, []chatjournal.WireItem{*dividerWire}, running)
		} else if !finalized && wasBusy && !running {
			s.emitWireBatchAtClearGen(req.SessionID, stateEpoch, handoffClearGen, nil, false)
		}
	}
	if detachedLive != nil {
		_ = detachedLive.Close(ctx)
	}
	if err == nil {
		s.resetExternalSyncState(req.SessionID)
		s.maybeReleaseSessionOwnership(ctx, req.SessionID)
	}
	return out, err
}

// ClearSession advances chat_state.context_boundary, resets the live provider
// session so subsequent turns start fresh, pauses queued cards, and persists a divider.
func (s *Service) ClearSession(ctx context.Context, sessionID string) (ClearSessionResult, error) {
	sessID := strings.TrimSpace(sessionID)
	if sessID == "" {
		return ClearSessionResult{}, fmt.Errorf("%w: session_id is required", ErrInvalidArgument)
	}
	if err := ctx.Err(); err != nil {
		return ClearSessionResult{}, err
	}

	var out ClearSessionResult
	var dividerWire chatjournal.WireItem
	var detachedLive adapters.LiveSession
	var activeTurn *liveTurnState
	var settled []PendingPrompt
	if s.prompts != nil && !s.isSessionClosed(sessID) &&
		(s.hasActiveLiveSession(sessID) || s.prompts.HasActiveForSession(sessID)) {
		settled = s.prompts.CancelSession(sessID, "session cleared")
	}
	var clearGen uint64
	var clearGenBumped bool
	var itemsCancelledInDB bool
	err := s.withOpenSession(ctx, sessID, func(_ chatjournal.Session) error {
		s.FlushStream(sessID)
		if s.prompts != nil {
			settled = append(settled, s.prompts.CancelSession(sessID, "session cleared")...)
		}
		s.cancelLiveDispatches(sessID, true)
		activeTurn = s.currentLiveTurn(sessID)
		detachedLive = s.detachLiveSession(sessID, false)
		clearGen = s.bumpClearGen(sessID)
		clearGenBumped = true
		if activeTurn != nil {
			activeTurn.mu.Lock()
			activeTurn.finished = true
			activeTurn.active = false
			activeTurn.stopped = true
			clear(activeTurn.activeText)
			activeTurn.mu.Unlock()
		}

		state, err := s.journal.GetState(ctx, sessID)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		nowRaw := chatjournal.FormatTime(now)
		if _, uerr := s.db.ExecContext(ctx, `
			UPDATE chat_items SET lifecycle_state = 'cancelled', updated_at = ?
			WHERE session_id = ? AND epoch = ? AND lifecycle_state IN ('running', 'pending')`,
			nowRaw, sessID, state.Epoch,
		); uerr == nil {
			itemsCancelledInDB = true
		}
		s.rejectPendingSubmissions(ctx, sessID, state.Epoch, delivery.NotAnsweredBeforeStopReason)
		if _, err := s.db.ExecContext(ctx, `
			UPDATE chat_sessions
			SET provider_session_id = '', provider_handoff_json = '', updated_at = ?
			WHERE id = ?`, nowRaw, sessID,
		); err != nil {
			return err
		}
		s.liveMu.Lock()
		delete(s.sessionPlans, sessID)
		delete(s.turn1Ineligible, sessID)
		s.liveMu.Unlock()
		_ = s.saveSessionPlanSteps(ctx, sessID, "")

		nextSeq := state.LastSequence + 1
		dividerID := fmt.Sprintf("context-clear:%d", nextSeq)
		dividerBytes, _ := json.Marshal(map[string]any{
			"presentation": "cleared",
			"notice":       true,
			"text":         "Context cleared",
		})
		dividerPayload := string(dividerBytes)
		if err := s.journal.UpsertItem(ctx, chatjournal.Item{
			SessionID:      sessID,
			Epoch:          state.Epoch,
			ItemID:         dividerID,
			Ordinal:        nextSeq,
			Revision:       1,
			Sequence:       nextSeq,
			Kind:           chatjournal.ItemKindStatus,
			Role:           "system",
			LifecycleState: "completed",
			PayloadJSON:    dividerPayload,
			CreatedAt:      now,
			UpdatedAt:      now,
		}); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `
			UPDATE chat_state
			SET context_boundary = MAX(context_boundary, ?),
			    active_turn_item_id = '',
			    context_usage_json = '',
			    last_activity_at = ?
			WHERE session_id = ?`, nextSeq, nowRaw, sessID,
		); err != nil {
			return err
		}

		queuePaused := false
		if cards, qerr := s.delivery.ListQueueCards(ctx, sessID, state.Epoch); qerr == nil && len(cards) > 0 {
			var queuedIDs []string
			for _, c := range cards {
				if c.State == "waiting" || c.State == "editing" {
					queuedIDs = append(queuedIDs, c.MessageID)
				}
			}
			if len(queuedIDs) > 0 {
				if perr := s.delivery.SetClearedPause(ctx, sessID, state.Epoch, nextSeq, queuedIDs); perr != nil {
					return perr
				}
				queuePaused = true
			}
		}

		dividerWire = chatjournal.WireItem{
			ItemID:         dividerID,
			Kind:           chatjournal.ItemKindStatus,
			Role:           "system",
			LifecycleState: "completed",
			Text:           "Context cleared",
			PayloadJSON:    dividerPayload,
			CreatedAt:      nowRaw,
			UpdatedAt:      nowRaw,
		}
		out = ClearSessionResult{
			OK:              true,
			SessionID:       sessID,
			Epoch:           state.Epoch,
			ContextBoundary: nextSeq,
			DividerItemID:   dividerID,
			QueuePaused:     queuePaused,
		}
		return nil
	})
	if activeTurn != nil {
		activeTurn.toolEmitMu.Lock()
		activeTurn.mu.Lock()
		forgetIDs := make([]string, 0, len(activeTurn.order))
		for _, ent := range activeTurn.order {
			forgetIDs = append(forgetIDs, ent.itemID)
		}
		activeTurn.mu.Unlock()
		if len(forgetIDs) > 0 {
			s.forgetStreamItems(sessID, forgetIDs...)
		}
		s.FlushStream(sessID)
		activeTurn.toolEmitMu.Unlock()
	}
	if err == nil {
		if len(settled) > 0 {
			var matching []PendingPrompt
			for _, p := range settled {
				if p.clearGen+1 == clearGen {
					matching = append(matching, p)
				}
			}
			if len(matching) > 0 {
				s.emitSettledPromptWiresAtClearGen(matching, clearGen)
			}
		}
		s.emitWireBatchAtClearGen(sessID, out.Epoch, clearGen, []chatjournal.WireItem{dividerWire}, s.isTurnRunning(sessID))
	} else if len(settled) > 0 && !itemsCancelledInDB {
		if !clearGenBumped {
			s.recordSettledPrompts(nil, settled)
		} else {
			var matching []PendingPrompt
			for _, p := range settled {
				if p.clearGen+1 == clearGen {
					matching = append(matching, p)
				}
			}
			if len(matching) > 0 {
				s.recordSettledPromptsTimeoutAtClearGen(clearGen, matching...)
			}
		}
	}
	if detachedLive != nil {
		_ = detachedLive.Interrupt(ctx)
		_ = detachedLive.Close(ctx)
	}
	if err != nil {
		return ClearSessionResult{}, err
	}
	s.resetExternalSyncState(sessID)
	s.maybeReleaseSessionOwnership(ctx, sessID)
	return out, nil
}

func (s *Service) HistoryPage(ctx context.Context, req HistoryPageRequest) (chatjournal.HistoryPage, error) {
	if strings.TrimSpace(req.SessionID) == "" {
		return chatjournal.HistoryPage{}, fmt.Errorf("%w: session_id is required", ErrInvalidArgument)
	}
	if req.BeforeSequence == 0 && strings.TrimSpace(req.Epoch) == "" {
		syncCtx, syncCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		_, _ = s.syncExternalTranscript(syncCtx, req.SessionID, false, false)
		syncCancel()
	}
	return s.journal.ReadHistoryPage(ctx, req.SessionID, chatjournal.HistoryPageRequest{
		Epoch:          req.Epoch,
		BeforeSequence: req.BeforeSequence,
		Limit:          req.Limit,
		BudgetBytes:    req.BudgetBytes,
	})
}

func (s *Service) ReadItemOutput(ctx context.Context, req ItemOutputRequest) (ItemOutputResult, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	itemID := strings.TrimSpace(req.ItemID)
	if sessionID == "" || itemID == "" {
		return ItemOutputResult{}, fmt.Errorf("%w: session_id and item_id are required", ErrInvalidArgument)
	}
	epoch, err := s.resolveEpoch(ctx, sessionID, req.Epoch)
	if err != nil {
		return ItemOutputResult{}, err
	}
	blob, err := s.journal.ReadItemOutputBlob(ctx, sessionID, epoch, itemID)
	if errors.Is(err, chatjournal.ErrNotFound) {
		return ItemOutputResult{
			SessionID: sessionID,
			Epoch:     epoch,
			ItemID:    itemID,
			Found:     false,
		}, nil
	}
	if err != nil {
		return ItemOutputResult{}, err
	}
	return ItemOutputResult{
		SessionID: sessionID,
		Epoch:     epoch,
		ItemID:    itemID,
		Output:    string(blob),
		Found:     len(blob) > 0,
	}, nil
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

func (s *Service) SteerQueuedCard(ctx context.Context, req SteerQueuedCardRequest) (SteerQueuedCardResult, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.MessageID) == "" {
		return SteerQueuedCardResult{}, fmt.Errorf("%w: session_id and message_id are required", ErrInvalidArgument)
	}
	var out SteerQueuedCardResult
	var dispatch *liveDispatchInput
	var userWire *chatjournal.WireItem
	err := s.withOpenSession(ctx, req.SessionID, func(sess chatjournal.Session) error {
		state, err := s.journal.GetState(ctx, req.SessionID)
		if err != nil {
			return err
		}
		epoch := strings.TrimSpace(req.Epoch)
		if epoch == "" {
			epoch = state.Epoch
		}
		targetTurn := strings.TrimSpace(req.LiveTurnItemID)
		if targetTurn == "" {
			targetTurn = state.ActiveTurnItemID
		}
		res, err := s.delivery.SteerQueuedCard(ctx, delivery.SteerQueuedCardRequest{
			SessionID:           sess.ID,
			Epoch:               epoch,
			MessageID:           req.MessageID,
			CurrentAgent:        sess.ProviderKind,
			SteerIntoTurnItemID: targetTurn,
			ChildReady:          req.ChildReady || s.hasActiveLiveSession(sess.ID),
			Stopping:            req.Stopping,
		})
		if err != nil {
			return err
		}
		text, atts := extractQueuePayload(res.Card.PayloadJSON)
		model, effort, fast, planMode := s.resolveDispatchOptions(ctx, sess.ID, state.InteractionMode, res.Card.OptionsJSON)
		nextSeq := state.LastSequence + 1
		if err := s.journal.UpsertItem(ctx, chatjournal.Item{
			SessionID:      sess.ID,
			Epoch:          epoch,
			ItemID:         res.Card.MessageID,
			Ordinal:        nextSeq,
			Revision:       1,
			Sequence:       nextSeq,
			TurnItemID:     res.SteerTurnItemID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "user",
			LifecycleState: "completed",
			PayloadJSON:    res.Card.PayloadJSON,
		}); err != nil {
			return err
		}
		userWire = &chatjournal.WireItem{
			ItemID:         res.Card.MessageID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "user",
			TurnItemID:     res.SteerTurnItemID,
			LifecycleState: "completed",
			Text:           text,
			PayloadJSON:    res.Card.PayloadJSON,
			CreatedAt:      chatjournal.FormatTime(time.Now().UTC()),
		}
		dispatch = &liveDispatchInput{
			Session:        sess,
			Epoch:          epoch,
			MessageID:      res.Card.MessageID,
			Text:           text,
			Attachments:    atts,
			PermissionMode: res.EffectiveMode,
			Model:          model,
			Effort:         effort,
			Fast:           fast,
			PlanMode:       planMode,
			Steer:          true,
		}
		out = SteerQueuedCardResult{
			OK:              true,
			SessionID:       sess.ID,
			Epoch:           epoch,
			MessageID:       res.Card.MessageID,
			SteerTurnItemID: res.SteerTurnItemID,
			EffectiveMode:   res.EffectiveMode,
			QueueRevision:   res.QueueRevision,
		}
		return nil
	})
	if err != nil {
		return SteerQueuedCardResult{}, err
	}
	if userWire != nil {
		s.emitWireBatch(out.SessionID, out.Epoch, []chatjournal.WireItem{*userWire}, true)
	}
	if dispatch != nil {
		s.startLiveDispatch(*dispatch)
	}
	return out, nil
}

func (s *Service) SendAllQueue(ctx context.Context, req SendAllQueueRequest) (delivery.SendAllResult, error) {
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.ExpectedRevision) == "" {
		return delivery.SendAllResult{}, fmt.Errorf("%w: session_id and expected_revision are required", ErrInvalidArgument)
	}
	var res delivery.SendAllResult
	var dispatch *liveDispatchInput
	var userWire *chatjournal.WireItem
	var dividerWire *chatjournal.WireItem
	var detachedLive adapters.LiveSession
	var resolvedEpoch string
	err := s.withOpenSession(ctx, req.SessionID, func(sess chatjournal.Session) error {
		if strings.TrimSpace(req.LiveTurnItemID) == "" && (s.isTurnRunning(sess.ID) || s.hasActiveDispatch(sess.ID)) {
			return delivery.ErrSendAllUnavailable
		}
		state, err := s.journal.GetState(ctx, req.SessionID)
		if err != nil {
			return err
		}
		epoch := strings.TrimSpace(req.Epoch)
		if epoch == "" {
			epoch = state.Epoch
		}
		resolvedEpoch = epoch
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
			ChildReady:          req.ChildReady || s.hasActiveLiveSession(sess.ID),
			Stopping:            req.Stopping,
			TargetApprovalCheck: AgentSupportsApproval,
		})
		if err != nil || !s.liveAdaptersEnabled() {
			return err
		}
		var mergedRaw string
		if qerr := s.db.QueryRowContext(ctx, `
			SELECT payload_json FROM chat_submissions
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
			sess.ID, epoch, res.SubmissionMessageID,
		).Scan(&mergedRaw); qerr != nil {
			return nil
		}
		text, atts := extractQueuePayload(mergedRaw)
		cardPayload := encodeMessagePayload(text, atts)
		updatedState, _ := s.journal.GetState(ctx, sess.ID)
		effPerm := delivery.PermissionMode(strings.TrimSpace(updatedState.PermissionMode))
		if !effPerm.Valid() {
			effPerm = delivery.PermissionAsk
		}
		var cardOpts, cardTargetAgent string
		if len(res.DispatchedIDs) > 0 {
			_ = s.db.QueryRowContext(ctx, `
				SELECT options_json, target_agent FROM chat_queue_cards
				WHERE session_id = ? AND epoch = ? AND message_id = ?`,
				sess.ID, epoch, res.DispatchedIDs[0],
			).Scan(&cardOpts, &cardTargetAgent)
		}
		targetAgent := strings.TrimSpace(cardTargetAgent)
		if res.SteeredTurnItemID == "" && targetAgent != "" &&
			CanonicalProvider(targetAgent) != CanonicalProvider(sess.ProviderKind) {
			if sw, serr := handoff.PrepareHarnessSwitch(ctx, s.db, nil, handoff.HarnessSwitchRequest{
				SessionID:              sess.ID,
				TargetProvider:         targetAgent,
				RequestedPermission:    effPerm,
				TargetSupportsApproval: AgentSupportsApproval(targetAgent),
				ExcludeSubmissionMsgID: res.SubmissionMessageID,
			}); serr == nil {
				dividerWire = buildHarnessSwitchDividerWire(sw)
				opts := s.loadSessionOptions(ctx, sess.ID)
				opts.Model = ""
				opts.Effort = ""
				opts.Fast = false
				_ = s.saveSessionOptions(ctx, sess.ID, opts)
				detachedLive = s.detachLiveSession(sess.ID, false)
				if refreshed, gerr := s.journal.GetSession(ctx, sess.ID); gerr == nil {
					sess = refreshed
				}
				updatedState, _ = s.journal.GetState(ctx, sess.ID)
			}
		}
		model, effort, fast, planMode := s.resolveDispatchOptions(ctx, sess.ID, updatedState.InteractionMode, cardOpts)
		turnID := res.SteeredTurnItemID
		if turnID == "" {
			turnID = "turn-" + res.SubmissionMessageID
		}
		nextSeq := updatedState.LastSequence + 1
		_ = s.journal.UpsertItem(ctx, chatjournal.Item{
			SessionID:      sess.ID,
			Epoch:          epoch,
			ItemID:         res.SubmissionMessageID,
			Ordinal:        nextSeq,
			Revision:       1,
			Sequence:       nextSeq,
			TurnItemID:     turnID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "user",
			LifecycleState: "completed",
			PayloadJSON:    cardPayload,
		})
		userWire = &chatjournal.WireItem{
			ItemID:         res.SubmissionMessageID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "user",
			TurnItemID:     turnID,
			LifecycleState: "completed",
			Text:           text,
			PayloadJSON:    cardPayload,
			CreatedAt:      chatjournal.FormatTime(time.Now().UTC()),
		}
		dispatch = &liveDispatchInput{
			Session:        sess,
			Epoch:          epoch,
			MessageID:      res.SubmissionMessageID,
			Text:           text,
			Attachments:    atts,
			PermissionMode: effPerm,
			Model:          model,
			Effort:         effort,
			Fast:           fast,
			PlanMode:       planMode,
			Steer:          res.SteeredTurnItemID != "",
		}
		return nil
	})
	if detachedLive != nil {
		_ = detachedLive.Close(ctx)
	}
	if err != nil {
		return delivery.SendAllResult{}, err
	}
	if dividerWire != nil || userWire != nil {
		wires := make([]chatjournal.WireItem, 0, 2)
		if dividerWire != nil {
			wires = append(wires, *dividerWire)
		}
		if userWire != nil {
			wires = append(wires, *userWire)
		}
		s.emitWireBatch(req.SessionID, resolvedEpoch, wires, true)
	}
	if dispatch != nil {
		s.startLiveDispatch(*dispatch)
	}
	return res, nil
}

func (s *Service) ResumeQueue(ctx context.Context, sessionID, explicitEpoch string) (string, error) {
	var rev string
	var resolvedEpoch string
	err := s.withOpenSession(ctx, sessionID, func(_ chatjournal.Session) error {
		state, err := s.journal.GetState(ctx, sessionID)
		if err != nil {
			return err
		}
		epoch := explicitEpoch
		if epoch == "" {
			epoch = state.Epoch
		}
		resolvedEpoch = epoch
		if err := s.delivery.ResumeQueue(ctx, sessionID, epoch, state.LastSequence); err != nil {
			return err
		}
		rev, err = s.delivery.QueueRevision(ctx, sessionID, epoch)
		return err
	})
	if err == nil {
		s.tryDrainNextQueued(ctx, sessionID, resolvedEpoch)
	}
	return rev, err
}

// RecoverOnRestart reconciles interrupted turns, pending submissions, and stale
// leases across open sessions, then dispatches eligible queued cards if live adapters run.
func (s *Service) RecoverOnRestart(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT cs.id, st.epoch, cs.runtime_fence, cs.claim_status, cs.owner_pid
		FROM chat_sessions cs
		JOIN chat_state st ON st.session_id = cs.id
		WHERE cs.closed_at IS NULL AND cs.claim_status != 'closed' AND st.epoch != ''
		  AND (
			st.active_turn_item_id != ''
			OR EXISTS (
				SELECT 1 FROM chat_submissions sub
				WHERE sub.session_id = cs.id AND sub.epoch = st.epoch AND sub.current = 1 AND sub.dispatch_state = 'pending'
			)
			OR EXISTS (
				SELECT 1 FROM chat_items ci
				WHERE ci.session_id = cs.id AND ci.epoch = st.epoch AND ci.lifecycle_state IN ('running', 'pending')
			)
			OR EXISTS (
				SELECT 1 FROM chat_edit_leases el
				WHERE el.session_id = cs.id AND el.epoch = st.epoch
			)
			OR EXISTS (
				SELECT 1 FROM chat_queue_cards qc
				WHERE qc.session_id = cs.id AND qc.epoch = st.epoch AND qc.state IN ('waiting', 'editing')
			)
		  )`)
	if err != nil {
		return err
	}
	type openRec struct {
		sessionID   string
		epoch       string
		fence       int64
		claimStatus string
		ownerPID    int
	}
	var targets []openRec
	for rows.Next() {
		var r openRec
		if rows.Scan(&r.sessionID, &r.epoch, &r.fence, &r.claimStatus, &r.ownerPID) == nil {
			targets = append(targets, r)
		}
	}
	_ = rows.Close()

	myPID := s.effectiveOwnerPID()
	now := time.Now().UTC()
	for _, t := range targets {
		if s.hasHostedLiveSession(t.sessionID) {
			continue
		}
		if t.ownerPID > 0 && t.ownerPID != myPID && s.isProcessAlive(t.ownerPID) {
			continue
		}
		if t.ownerPID > 0 || t.claimStatus == "active" || t.claimStatus == "reserved" {
			_, _ = s.db.ExecContext(ctx, `
				UPDATE chat_sessions
				SET claim_status = 'idle', owner_pid = 0, owner_started_at = 0,
				    lease_expires_at = '', updated_at = ?
				WHERE id = ? AND runtime_fence = ? AND claim_status != 'closed'`,
				chatjournal.FormatTime(now), t.sessionID, t.fence,
			)
		}
		evidence := &delivery.DeathEvidence{
			Kind:          delivery.DeathExitObserved,
			OwnerFence:    t.fence,
			HasOwnerFence: true,
			ObservedAt:    now,
		}
		if _, err := s.delivery.RecoverOnRestart(ctx, t.sessionID, t.epoch, t.fence, evidence, nil); err != nil {
			continue
		}
		s.tryDrainNextQueued(ctx, t.sessionID, t.epoch)
	}
	return nil
}

func (s *Service) tryDrainNextQueued(ctx context.Context, sessionID, explicitEpoch string) {
	s.tryDrainNextQueuedWithUnregister(ctx, sessionID, explicitEpoch, 0)
}

const (
	foreignQueuePollInterval = 120 * time.Millisecond
	foreignQueueMaxWatchTime = 10 * time.Minute
)

func (s *Service) ensureForeignQueueWatcher(sessionID, explicitEpoch string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" || !s.liveAdaptersEnabled() || s.liveCtx == nil {
		return
	}
	s.liveMu.Lock()
	if s.liveCtx.Err() != nil || s.isSessionClosedLocked(sid) {
		s.liveMu.Unlock()
		return
	}
	if _, exists := s.foreignQueueWatchers[sid]; exists {
		s.liveMu.Unlock()
		return
	}
	s.foreignQueueWatchers[sid] = struct{}{}
	s.liveWG.Add(1)
	s.liveMu.Unlock()

	go func() {
		defer s.liveWG.Done()
		defer func() {
			s.liveMu.Lock()
			delete(s.foreignQueueWatchers, sid)
			s.liveMu.Unlock()
		}()

		ticker := time.NewTicker(foreignQueuePollInterval)
		defer ticker.Stop()
		deadline := time.NewTimer(foreignQueueMaxWatchTime)
		defer deadline.Stop()

		for {
			select {
			case <-s.liveCtx.Done():
				return
			case <-deadline.C:
				return
			case <-ticker.C:
				if s.stepForeignQueueWatcher(sid, explicitEpoch) {
					return
				}
			}
		}
	}()
}

func (s *Service) stepForeignQueueWatcher(sid, explicitEpoch string) bool {
	if s.isSessionClosed(sid) || (s.opts.AllowQueueAutoDrain != nil && !s.opts.AllowQueueAutoDrain()) {
		return true
	}
	if s.isTurnRunning(sid) || s.hasActiveDispatch(sid) {
		return true
	}
	checkCtx, cancel := context.WithTimeout(s.liveCtx, 2*time.Second)
	defer cancel()

	state, err := s.journal.GetState(checkCtx, sid)
	if err != nil {
		return true
	}
	epoch := strings.TrimSpace(state.Epoch)
	if epoch == "" {
		epoch = strings.TrimSpace(explicitEpoch)
	}
	cards, err := s.delivery.ListQueueCards(checkCtx, sid, epoch)
	if err != nil {
		return true
	}
	hasWaiting := false
	for _, c := range cards {
		if c.State == "waiting" {
			hasWaiting = true
			break
		}
	}
	if !hasWaiting {
		return true
	}
	if s.isOwnedByAnotherLiveProcess(checkCtx, sid) {
		return false
	}
	if strings.TrimSpace(state.ActiveTurnItemID) != "" {
		if s.leases == nil {
			return false
		}
		obs, oerr := s.leases.Observe(checkCtx, sid)
		if oerr != nil || obs.OwnerPID <= 0 || obs.OwnerPID == s.effectiveOwnerPID() || s.isProcessAlive(obs.OwnerPID) {
			return false
		}
		now := time.Now().UTC()
		_, _ = s.db.ExecContext(checkCtx, `
			UPDATE chat_sessions
			SET claim_status = 'idle', owner_pid = 0, owner_started_at = 0,
			    lease_expires_at = '', updated_at = ?
			WHERE id = ? AND runtime_fence = ? AND claim_status != 'closed'`,
			chatjournal.FormatTime(now), sid, obs.RuntimeFence,
		)
		evidence := &delivery.DeathEvidence{
			Kind:          delivery.DeathExitObserved,
			OwnerFence:    obs.RuntimeFence,
			HasOwnerFence: true,
			ObservedAt:    now,
		}
		_, _ = s.delivery.RecoverOnRestart(checkCtx, sid, epoch, obs.RuntimeFence, evidence, nil)
	}
	s.tryDrainNextQueued(s.liveCtx, sid, epoch)
	return true
}

func (s *Service) tryDrainNextQueuedWithUnregister(
	ctx context.Context, sessionID, explicitEpoch string, unregisterDispatchID uint64,
) {
	if unregisterDispatchID != 0 {
		defer s.unregisterDispatch(sessionID, unregisterDispatchID)
	}
	if s == nil || !s.liveAdaptersEnabled() || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	if s.opts.AllowQueueAutoDrain != nil && !s.opts.AllowQueueAutoDrain() {
		return
	}
	var dispatch *liveDispatchInput
	var userWire *chatjournal.WireItem
	var dividerWire *chatjournal.WireItem
	var detachedLive adapters.LiveSession
	var resolvedEpoch string

	_ = s.withOpenSession(ctx, sessionID, func(sess chatjournal.Session) error {
		if unregisterDispatchID != 0 {
			s.unregisterDispatch(sessionID, unregisterDispatchID)
		}
		if s.opts.AllowQueueAutoDrain != nil && !s.opts.AllowQueueAutoDrain() {
			return nil
		}
		if s.isTurnRunning(sessionID) || s.hasActiveDispatch(sessionID) || s.isOwnedByAnotherLiveProcess(ctx, sessionID) {
			return nil
		}
		state, err := s.journal.GetState(ctx, sessionID)
		if err != nil {
			return err
		}
		epoch := strings.TrimSpace(explicitEpoch)
		if epoch == "" {
			epoch = state.Epoch
		}
		resolvedEpoch = epoch
		card, effPerm, err := s.delivery.ClaimNextQueuedWithApproval(ctx, sessionID, epoch, AgentSupportsApproval)
		if err != nil || card == nil {
			return nil
		}
		if card.TargetAgent != "" && CanonicalProvider(card.TargetAgent) != CanonicalProvider(sess.ProviderKind) {
			if sw, serr := handoff.PrepareHarnessSwitch(ctx, s.db, nil, handoff.HarnessSwitchRequest{
				SessionID:              sessionID,
				TargetProvider:         card.TargetAgent,
				RequestedPermission:    effPerm,
				TargetSupportsApproval: AgentSupportsApproval(card.TargetAgent),
				ExcludeSubmissionMsgID: card.MessageID,
			}); serr == nil {
				dividerWire = buildHarnessSwitchDividerWire(sw)
				opts := s.loadSessionOptions(ctx, sessionID)
				opts.Model = ""
				opts.Effort = ""
				opts.Fast = false
				_ = s.saveSessionOptions(ctx, sessionID, opts)
				detachedLive = s.detachLiveSession(sessionID, false)
				if refreshed, gerr := s.journal.GetSession(ctx, sessionID); gerr == nil {
					sess = refreshed
				}
			}
		}
		text, atts := extractQueuePayload(card.PayloadJSON)
		cardPayload := card.PayloadJSON
		if strings.TrimSpace(text) != "" || len(atts) > 0 {
			cardPayload = encodeMessagePayload(text, atts)
		}
		model, effort, fast, planMode := s.resolveDispatchOptions(ctx, sessionID, state.InteractionMode, card.OptionsJSON)
		turnID := "turn-" + card.MessageID
		updatedState, _ := s.journal.GetState(ctx, sessionID)
		nextSeq := updatedState.LastSequence + 1
		_ = s.journal.UpsertItem(ctx, chatjournal.Item{
			SessionID:      sessionID,
			Epoch:          epoch,
			ItemID:         card.MessageID,
			Ordinal:        nextSeq,
			Revision:       1,
			Sequence:       nextSeq,
			TurnItemID:     turnID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "user",
			LifecycleState: "completed",
			PayloadJSON:    cardPayload,
		})
		userWire = &chatjournal.WireItem{
			ItemID:         card.MessageID,
			Kind:           chatjournal.ItemKindMessage,
			Role:           "user",
			TurnItemID:     turnID,
			LifecycleState: "completed",
			Text:           text,
			PayloadJSON:    cardPayload,
			CreatedAt:      chatjournal.FormatTime(time.Now().UTC()),
		}
		dispatch = &liveDispatchInput{
			Session:        sess,
			Epoch:          epoch,
			MessageID:      card.MessageID,
			Text:           text,
			Attachments:    atts,
			PermissionMode: effPerm,
			Model:          model,
			Effort:         effort,
			Fast:           fast,
			PlanMode:       planMode,
		}
		return nil
	})

	if detachedLive != nil {
		_ = detachedLive.Close(ctx)
	}
	if dividerWire != nil || userWire != nil {
		wires := make([]chatjournal.WireItem, 0, 2)
		if dividerWire != nil {
			wires = append(wires, *dividerWire)
		}
		if userWire != nil {
			wires = append(wires, *userWire)
		}
		s.emitWireBatch(sessionID, resolvedEpoch, wires, true)
	}
	if dispatch != nil {
		s.startLiveDispatch(*dispatch)
	}
}

func (s *Service) ListModels(ctx context.Context, req ListModelsRequest) (catalog.Entry, error) {
	agentKind := strings.TrimSpace(req.AgentKind)
	if agentKind == "" {
		return catalog.Entry{}, fmt.Errorf("%w: agent_kind is required", ErrInvalidArgument)
	}
	envID := strings.TrimSpace(req.EnvID)
	wslDistro := strings.TrimSpace(req.WSLDistro)
	workspaceID := strings.TrimSpace(req.WorkspaceID)
	fromSession := false
	if envID == "" && wslDistro == "" && workspaceID == "" && strings.TrimSpace(req.SessionID) != "" {
		if sess, serr := s.journal.GetSession(ctx, strings.TrimSpace(req.SessionID)); serr == nil {
			envID = strings.TrimSpace(sess.EnvID)
			workspaceID = strings.TrimSpace(sess.WorkspaceID)
			fromSession = true
		}
	}
	if (envID == "" || (fromSession && strings.EqualFold(envID, "local"))) && wslDistro == "" && workspaceID != "" {
		if wsEnv := s.lookupWorkspaceEnvID(ctx, workspaceID); wsEnv != "" {
			envID = wsEnv
		}
	}
	wslDistro = resolveWSLDistro(envID, wslDistro)
	var probeOverrides ModelProbeOverrides
	if s.opts.ResolveModelProbe != nil {
		probeOverrides = s.opts.ResolveModelProbe(ctx, req)
		if wslDistro == "" && strings.TrimSpace(probeOverrides.WSLDistro) != "" {
			wslDistro = strings.TrimSpace(probeOverrides.WSLDistro)
		}
	}
	scopeKey := strings.TrimSpace(req.ScopeKey)
	if scopeKey == "" {
		scopeKey = agentKind
	}
	accountKey := strings.TrimSpace(req.AccountKey)
	probe := s.effectiveCatalogProbe()
	if CanonicalProvider(agentKind) == "agui" {
		endpoint := accountKey
		authHeader := strings.TrimSpace(req.AuthHeader)
		authToken := strings.TrimSpace(req.AuthToken)
		if s.opts.ResolveModelProbe != nil {
			ov := probeOverrides
			savedEP := strings.TrimSpace(ov.Endpoint)
			sameEndpoint := endpoint == "" || strings.EqualFold(endpoint, savedEP)
			if endpoint == "" {
				endpoint = savedEP
			}
			if authHeader == "" && sameEndpoint {
				authHeader = strings.TrimSpace(ov.AuthHeader)
			}
			if authToken == "" && sameEndpoint {
				authToken = strings.TrimSpace(ov.AuthToken)
			}
		}
		if endpoint == "" {
			endpoint = strings.TrimSpace(os.Getenv("NEOWARP_AGUI_URL"))
		}
		if authHeader == "" {
			authHeader = strings.TrimSpace(os.Getenv("AGUI_AUTH_HEADER"))
		}
		if authToken == "" {
			authToken = strings.TrimSpace(os.Getenv("AGUI_AUTH_TOKEN"))
		}
		if endpoint != "" {
			accountKey = endpoint
			if scopeKey == agentKind || scopeKey == "" {
				scopeKey = "agui:" + endpoint
			}
			if s.opts.CatalogProbe == nil && s.opts.AdapterFactory == nil && s.opts.EnableLiveAdapters {
				adp := &agui.Adapter{Endpoint: endpoint, AuthHeader: authHeader, AuthToken: authToken}
				probe = catalog.ProbeFunc(func(pctx context.Context, pscope catalog.Scope) (catalog.ProbeResult, error) {
					return adp.ProbeModels(pctx, pscope)
				})
			}
		}
	}
	scopeKey = catalog.CanonicalScopeKey(scopeKey, wslDistro)
	inputStamp := strings.TrimSpace(req.InputStamp)
	if inputStamp == "" && wslDistro == "" &&
		s.opts.CatalogProbe == nil && s.opts.AdapterFactory == nil && s.opts.EnableLiveAdapters {
		inputStamp = computeLocalAgentInputStamp(agentKind)
	}
	scope := catalog.Scope{
		ScopeKey:     scopeKey,
		AccountKey:   accountKey,
		AgentKind:    agentKind,
		WSLDistro:    wslDistro,
		InputStamp:   inputStamp,
		ForceRefresh: req.ForceRefresh,
	}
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
	for i := range entry.Models {
		if entry.Models[i].ContextWindow > 0 {
			entry.Models[i].ContextWindow = int(
				adapters.EffectiveProviderContextWindow(agentKind, int64(entry.Models[i].ContextWindow)),
			)
		}
	}
	return entry, nil
}

func (s *Service) lookupCachedModel(
	ctx context.Context,
	sess chatjournal.Session,
	modelID string,
) (catalog.ModelInfo, bool) {
	target := strings.TrimSpace(modelID)
	if target == "" || s == nil || s.catalog == nil {
		return catalog.ModelInfo{}, false
	}
	envID := strings.TrimSpace(sess.EnvID)
	if (envID == "" || strings.EqualFold(envID, "local")) && strings.TrimSpace(sess.WorkspaceID) != "" {
		if wsEnv := s.lookupWorkspaceEnvID(ctx, sess.WorkspaceID); wsEnv != "" {
			envID = wsEnv
		}
	}
	wslDistro := resolveWSLDistro(envID, "")
	rawProvider := strings.TrimSpace(sess.ProviderKind)
	canon := CanonicalProvider(rawProvider)
	keys := make([]string, 0, 4)
	addKey := func(k string) {
		if k = strings.TrimSpace(k); k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	addKey(rawProvider)
	addKey(canon)
	if canon == "antigravity" {
		addKey("agy")
	}
	if canon == "agui" {
		ep := strings.TrimSpace(os.Getenv("NEOWARP_AGUI_URL"))
		if s.opts.ResolveModelProbe != nil {
			if ov := s.opts.ResolveModelProbe(ctx, ListModelsRequest{
				AgentKind:   rawProvider,
				SessionID:   sess.ID,
				WorkspaceID: sess.WorkspaceID,
				EnvID:       envID,
				WSLDistro:   wslDistro,
			}); strings.TrimSpace(ov.Endpoint) != "" {
				ep = strings.TrimSpace(ov.Endpoint)
			}
		}
		if ep != "" {
			addKey("agui:" + ep)
		}
	}
	for _, key := range keys {
		ent, ok, err := s.catalog.GetCached(ctx, key, wslDistro)
		if err != nil || !ok || ent.Status != catalog.StatusReady || len(ent.Models) == 0 {
			continue
		}
		if matched, found := matchCatalogModelInfo(ent.Models, target, canon); found {
			return matched, true
		}
	}
	return catalog.ModelInfo{}, false
}

func matchCatalogModelInfo(models []catalog.ModelInfo, target, canonProvider string) (catalog.ModelInfo, bool) {
	for _, m := range models {
		if m.ID == target {
			return m, true
		}
	}
	for _, m := range models {
		if strings.EqualFold(m.ID, target) {
			return m, true
		}
	}
	if canonProvider == "antigravity" {
		for _, m := range models {
			for k, v := range m.Metadata {
				if strings.HasPrefix(k, "effort_wire:") && strings.EqualFold(strings.TrimSpace(v), target) {
					return m, true
				}
			}
		}
		if fam, _, _, ok := catalog.SplitEffortSuffix(target); ok {
			for _, m := range models {
				if strings.EqualFold(m.ID, fam) || (m.Family != "" && strings.EqualFold(m.Family, fam)) {
					return m, true
				}
			}
		}
	}
	for _, m := range models {
		if m.Family != "" && strings.EqualFold(m.Family, target) {
			return m, true
		}
	}
	return catalog.ModelInfo{}, false
}

func computeLocalAgentInputStamp(agentKind string) string {
	cmdName := resolveLocalAgentCommand(agentKind)
	if cmdName == "" {
		return ""
	}
	exePath, err := exec.LookPath(cmdName)
	if err != nil || strings.TrimSpace(exePath) == "" {
		return ""
	}
	stamp, err := catalog.ComputeInputStamp(catalog.InputStampSpec{ExecutablePath: exePath})
	if err != nil {
		return ""
	}
	return stamp
}

func resolveLocalAgentCommand(agentKind string) string {
	if ext, ok := extplugin.Lookup(agentKind); ok {
		return strings.TrimSpace(ext.Command)
	}
	canon := CanonicalProvider(agentKind)
	switch canon {
	case "codex", "claude", "pi":
		return canon
	case "agui":
		return ""
	default:
		if spec, ok := acp.LookupSpec(canon); ok {
			return strings.TrimSpace(spec.Command)
		}
		return ""
	}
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
	rdb := s.readDB()
	if rdb == nil || workspaceID == "" {
		return ""
	}
	var envID string
	if err := rdb.QueryRowContext(ctx, `SELECT env_id FROM workspaces WHERE id = ?`, workspaceID).Scan(&envID); err != nil {
		return ""
	}
	return strings.TrimSpace(envID)
}

type sessionOptionsRecord struct {
	Model         string
	Effort        string
	Fast          bool
	PlanStepsJSON string
	TitleSource   string
}

func (s *Service) ensureSessionOptionsTable(ctx context.Context) error {
	s.optSchemaMu.Lock()
	defer s.optSchemaMu.Unlock()
	if s.optSchemaReady || s.db == nil {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS chat_session_options (
			session_id TEXT PRIMARY KEY,
			model TEXT NOT NULL DEFAULT '',
			effort TEXT NOT NULL DEFAULT '',
			fast INTEGER NOT NULL DEFAULT 0 CHECK (fast IN (0, 1)),
			plan_steps_json TEXT NOT NULL DEFAULT '',
			title_source TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (session_id) REFERENCES chat_sessions (id) ON DELETE CASCADE
		) WITHOUT ROWID;`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx,
		`ALTER TABLE chat_session_options ADD COLUMN title_source TEXT NOT NULL DEFAULT ''`,
	); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return err
	}
	s.optSchemaReady = true
	return nil
}

func (s *Service) loadSessionOptions(ctx context.Context, sessionID string) sessionOptionsRecord {
	rdb := s.readDB()
	if s == nil || rdb == nil || strings.TrimSpace(sessionID) == "" {
		return sessionOptionsRecord{}
	}
	_ = s.ensureSessionOptionsTable(ctx)
	var rec sessionOptionsRecord
	var fastInt int
	err := rdb.QueryRowContext(ctx, `
		SELECT model, effort, fast, plan_steps_json, title_source
		FROM chat_session_options WHERE session_id = ?`, sessionID,
	).Scan(&rec.Model, &rec.Effort, &fastInt, &rec.PlanStepsJSON, &rec.TitleSource)
	if err != nil {
		return sessionOptionsRecord{}
	}
	rec.Fast = fastInt != 0
	return rec
}

func (s *Service) saveSessionOptions(ctx context.Context, sessionID string, rec sessionOptionsRecord) error {
	if err := s.ensureSessionOptionsTable(ctx); err != nil {
		return err
	}
	fastInt := 0
	if rec.Fast {
		fastInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chat_session_options (session_id, model, effort, fast, plan_steps_json, title_source, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			model = excluded.model,
			effort = excluded.effort,
			fast = excluded.fast,
			updated_at = excluded.updated_at`,
		sessionID, rec.Model, rec.Effort, fastInt, rec.PlanStepsJSON, rec.TitleSource, chatjournal.FormatTime(time.Now().UTC()),
	)
	return err
}

func (s *Service) saveSessionTitleSource(ctx context.Context, sessionID, titleSource string) error {
	if s == nil || s.db == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	if err := s.ensureSessionOptionsTable(ctx); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chat_session_options (session_id, title_source, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			title_source = excluded.title_source,
			updated_at = excluded.updated_at`,
		sessionID, strings.TrimSpace(titleSource), chatjournal.FormatTime(time.Now().UTC()),
	)
	return err
}

func (s *Service) saveSessionPlanSteps(ctx context.Context, sessionID, planJSON string) error {
	if s == nil || s.db == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	if err := s.ensureSessionOptionsTable(ctx); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chat_session_options (session_id, plan_steps_json, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			plan_steps_json = excluded.plan_steps_json,
			updated_at = excluded.updated_at`,
		sessionID, planJSON, chatjournal.FormatTime(time.Now().UTC()),
	)
	return err
}

func (s *Service) resolveDispatchOptions(
	ctx context.Context,
	sessionID, interactionMode, cardOptionsJSON string,
) (model, effort string, fast, planMode *bool) {
	opts := s.loadSessionOptions(ctx, sessionID)
	model = opts.Model
	effort = opts.Effort
	fastVal := opts.Fast
	fast = &fastVal
	planVal := strings.EqualFold(strings.TrimSpace(interactionMode), "plan")
	planMode = &planVal
	if strings.TrimSpace(cardOptionsJSON) == "" || cardOptionsJSON == "{}" {
		return model, effort, fast, planMode
	}
	var doc struct {
		Model    string `json:"model"`
		Effort   string `json:"effort"`
		Fast     *bool  `json:"fast"`
		PlanMode *bool  `json:"plan_mode"`
	}
	if json.Unmarshal([]byte(cardOptionsJSON), &doc) != nil {
		return model, effort, fast, planMode
	}
	if strings.TrimSpace(doc.Model) != "" {
		model = strings.TrimSpace(doc.Model)
	}
	if strings.TrimSpace(doc.Effort) != "" {
		effort = strings.TrimSpace(doc.Effort)
	}
	if doc.Fast != nil {
		fast = doc.Fast
	}
	if doc.PlanMode != nil {
		planMode = doc.PlanMode
	}
	return model, effort, fast, planMode
}

func extractQueuePayload(payloadJSON string) (string, []rpcv1.ChatAttachmentRef) {
	var merged struct {
		MergedMessageIDs []string          `json:"merged_message_ids"`
		Payloads         []json.RawMessage `json:"payloads"`
	}
	if json.Unmarshal([]byte(payloadJSON), &merged) == nil && len(merged.Payloads) > 0 {
		var texts []string
		var allAtts []rpcv1.ChatAttachmentRef
		for _, raw := range merged.Payloads {
			t, atts := extractSingleMessagePayload(string(raw))
			if strings.TrimSpace(t) != "" {
				texts = append(texts, t)
			}
			allAtts = append(allAtts, atts...)
		}
		return strings.Join(texts, "\n\n"), allAtts
	}
	return extractSingleMessagePayload(payloadJSON)
}

func extractSingleMessagePayload(payloadJSON string) (string, []rpcv1.ChatAttachmentRef) {
	var doc struct {
		Text        string                    `json:"text"`
		Attachments []rpcv1.ChatAttachmentRef `json:"attachments"`
	}
	if json.Unmarshal([]byte(payloadJSON), &doc) != nil {
		return "", nil
	}
	return doc.Text, doc.Attachments
}
