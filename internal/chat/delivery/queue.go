package delivery

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

const (
	// DefaultEditLeaseTTL is the head-of-line barrier duration for queued card edits.
	DefaultEditLeaseTTL = 120 * time.Second
	// NotAnsweredBeforeStopReason marks mid-turn steers interrupted by Stop.
	NotAnsweredBeforeStopReason = "Not answered before Stop"
)

// Mode selects how an incoming user message prefers to be delivered.
type Mode string

const (
	ModeQueue Mode = "queue"
	ModeSteer Mode = "steer"
)

// AdmissionOutcome identifies whether AdmitSend created a write-ahead submission or queued card.
type AdmissionOutcome string

const (
	AdmissionImmediate AdmissionOutcome = "immediate"
	AdmissionQueued    AdmissionOutcome = "queued"
)

// PauseReason identifies one of the 4 automatic queue pause boundaries.
type PauseReason string

const (
	PauseStopped   PauseReason = "stopped"
	PauseFailed    PauseReason = "failed"
	PauseCleared   PauseReason = "cleared"
	PauseRestarted PauseReason = "restarted"
)

var (
	// ErrInvalidArgument indicates a missing or invalid parameter.
	ErrInvalidArgument = errors.New("delivery: invalid argument")
	// ErrNotFound indicates a missing session, card, or submission.
	ErrNotFound = errors.New("delivery: record not found")
	// ErrSteerRejected indicates mid-turn steering preconditions were not met.
	ErrSteerRejected = errors.New("delivery: mid-turn steer rejected")
	// ErrEditLeaseGone indicates the target card no longer exists or is no longer editable.
	ErrEditLeaseGone = errors.New("delivery: queued card gone")
	// ErrEditLeaseChanged indicates the card payload changed since the caller read it.
	ErrEditLeaseChanged = errors.New("delivery: queued card fingerprint changed")
	// ErrEditLeaseExpired indicates an edit lease expired or does not exist.
	ErrEditLeaseExpired = errors.New("delivery: edit lease expired")
	// ErrQueueRevisionMismatch indicates SendAll saw a stale queue_revision hash.
	ErrQueueRevisionMismatch = errors.New("delivery: queue revision mismatch")
	// ErrQueueEditLeaseActive indicates an active edit lease blocks queue drain or SendAll.
	ErrQueueEditLeaseActive = errors.New("delivery: active edit lease blocks delivery")
	// ErrPendingPromptBlocksSendAll indicates unresolved approval/question items block SendAll.
	ErrPendingPromptBlocksSendAll = errors.New("delivery: pending prompt blocks send all")
	// ErrHeldCardBlocksSendAll indicates a held/blocked card prevents SendAll execution.
	ErrHeldCardBlocksSendAll = errors.New("delivery: held card blocks send all")
	// ErrSessionStopping indicates delivery cannot start while the session is stopping.
	ErrSessionStopping = errors.New("delivery: session is stopping")
	// ErrSendAllUnavailable indicates SendAll cannot execute on the current queue/turn state.
	ErrSendAllUnavailable = errors.New("delivery: send all unavailable")
)

// QueueCard represents a row in chat_queue_cards.
type QueueCard struct {
	SessionID    string  `json:"session_id"`
	Epoch        string  `json:"epoch"`
	MessageID    string  `json:"message_id"`
	Position     float64 `json:"position"`
	State        string  `json:"state"`
	DeliveryMode Mode    `json:"delivery_mode"`
	HoldReason   string  `json:"hold_reason,omitempty"`
	TargetAgent  string  `json:"target_agent,omitempty"`
	OptionsJSON  string  `json:"options_json"`
	PayloadJSON  string  `json:"payload_json"`
}

// Fingerprint computes the SHA-256 identity of a queue card's editable content.
func (c QueueCard) Fingerprint() string {
	h := sha256.New()
	h.Write([]byte(c.MessageID))
	h.Write([]byte{0})
	h.Write([]byte(c.TargetAgent))
	h.Write([]byte{0})
	h.Write([]byte(c.OptionsJSON))
	h.Write([]byte{0})
	h.Write([]byte(c.PayloadJSON))
	return hex.EncodeToString(h.Sum(nil))
}

// PauseEntry records an active queue pause boundary.
type PauseEntry struct {
	Reason     PauseReason `json:"reason"`
	Sequence   int64       `json:"sequence"`
	UsageLimit bool        `json:"usage_limit,omitempty"`
	MessageIDs []string    `json:"message_ids,omitempty"`
}

// PauseState is serialized in chat_state.queue_pause_json.
type PauseState struct {
	ResumedSequence int64        `json:"resumed_sequence,omitempty"`
	Pauses          []PauseEntry `json:"pauses,omitempty"`
}

// HasReason reports whether PauseState currently holds an active pause of reason.
func (p PauseState) HasReason(reason PauseReason) bool {
	for _, entry := range p.Pauses {
		if entry.Reason == reason {
			return true
		}
	}
	return false
}

// IsPaused reports whether any pause boundary is active.
func (p PauseState) IsPaused() bool {
	return len(p.Pauses) > 0
}

// SendRequest describes a user or host message entering single-tx send admission.
type SendRequest struct {
	SessionID              string
	Epoch                  string
	MessageID              string
	Text                   string
	PayloadJSON            string
	Mode                   Mode
	TargetAgent            string
	CurrentAgent           string
	RequestedPermission    PermissionMode
	TargetSupportsApproval bool
	OptionsJSON            string
	ChildReady             bool
	Stopping               bool
	SteerIntoTurnItemID    string
	ForceQueue             bool
}

// SendAdmissionResult reports whether a send was dispatched write-ahead or queued.
type SendAdmissionResult struct {
	Outcome         AdmissionOutcome
	AttemptSeq      int64
	Position        float64
	SteerTurnItemID string
	EffectiveMode   PermissionMode
	SubmissionState string
}

// SendAllRequest merges queued cards into an idle batch or mid-turn live steer.
type SendAllRequest struct {
	SessionID           string
	Epoch               string
	ClientOpID          string
	ExpectedRevision    string
	MessageIDs          []string
	LiveTurnItemID      string
	CurrentAgent        string
	ChildReady          bool
	Stopping            bool
	TargetApprovalCheck func(agent string) bool
}

// SendAllResult reports the write-ahead batch and any folded multi-agent split cards.
type SendAllResult struct {
	SubmissionMessageID string
	DispatchedIDs       []string
	SplitCardIDs        []string
	SteeredTurnItemID   string
}

// HandoffState persists uncommitted harness-switch state in chat_sessions.provider_handoff_json.
type HandoffState struct {
	FromProvider      string `json:"from_provider"`
	ToProvider        string `json:"to_provider"`
	PreviousSessionID string `json:"previous_session_id,omitempty"`
	SwitchedAtFence   int64  `json:"switched_at_fence"`
	ContextRequired   bool   `json:"context_required"`
	CommittedOnTarget bool   `json:"committed_on_target,omitempty"`
}

// EditQueuedCardRequest configures a validated edit to a waiting or editing queue card.
type EditQueuedCardRequest struct {
	SessionID              string
	Epoch                  string
	MessageID              string
	OwnerID                string
	CallerKey              string
	EditID                 string
	PayloadJSON            *string
	TargetAgent            *string
	OptionsJSON            *string
	RequestedPermission    PermissionMode
	TargetSupportsApproval bool
}

// EditQueuedCardResult reports the updated queue card, effective mode, and queue revision.
type EditQueuedCardResult struct {
	Card          QueueCard
	QueueRevision string
	EffectiveMode PermissionMode
}

// Manager coordinates transactional chat queue, lease, pause, and recovery state.
type Manager struct {
	db       *sql.DB
	nowFn    func() time.Time
	leaseTTL time.Duration
	mu       sync.Mutex
}

// ManagerOptions configures a delivery Manager.
type ManagerOptions struct {
	DB       *sql.DB
	Now      func() time.Time
	LeaseTTL time.Duration
}

// NewManager creates a Manager over an already-migrated v2 SQLite DB.
func NewManager(opts ManagerOptions) (*Manager, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("%w: db is required", ErrInvalidArgument)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	ttl := opts.LeaseTTL
	if ttl <= 0 {
		ttl = DefaultEditLeaseTTL
	}
	return &Manager{
		db:       opts.DB,
		nowFn:    nowFn,
		leaseTTL: ttl,
	}, nil
}

func (m *Manager) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ComputeQueueRevision computes the exact SHA-256 queue batch revision for SendAll.
// Ephemeral edit-lease state ("editing" vs "waiting") is intentionally excluded so
// lease acquisition/renewal/expiry does not spuriously invalidate the queue revision.
func ComputeQueueRevision(epoch string, cards []QueueCard, pause PauseState) string {
	type cardDigest struct {
		ID         string  `json:"id"`
		Pos        float64 `json:"pos"`
		HoldReason string  `json:"hold_reason,omitempty"`
		FP         string  `json:"fp"`
	}
	members := make([]cardDigest, 0, len(cards))
	for _, c := range cards {
		if c.State != "waiting" && c.State != "editing" {
			continue
		}
		members = append(members, cardDigest{
			ID:         c.MessageID,
			Pos:        c.Position,
			HoldReason: c.HoldReason,
			FP:         c.Fingerprint(),
		})
	}
	raw, _ := json.Marshal(struct {
		Epoch   string       `json:"epoch"`
		Members []cardDigest `json:"members"`
		Pause   PauseState   `json:"pause"`
	}{
		Epoch:   epoch,
		Members: members,
		Pause:   pause,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// AdmitSend atomically decides whether to write a pending submission (write-ahead
// before provider dispatch) or enqueue a card in chat_queue_cards.
func (m *Manager) AdmitSend(ctx context.Context, req SendRequest) (SendAdmissionResult, error) {
	if req.SessionID == "" || req.Epoch == "" || req.MessageID == "" || req.PayloadJSON == "" {
		return SendAdmissionResult{}, fmt.Errorf("%w: session_id, epoch, message_id, and payload_json required", ErrInvalidArgument)
	}
	if req.Mode == "" {
		req.Mode = ModeQueue
	}
	if req.OptionsJSON == "" {
		req.OptionsJSON = "{}"
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return SendAdmissionResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	activeTurn, permRaw, pauseRaw, err := loadSessionDeliveryState(ctx, tx, req.SessionID)
	if err != nil {
		return SendAdmissionResult{}, err
	}
	currentAgent := strings.TrimSpace(req.CurrentAgent)
	if currentAgent == "" {
		currentAgent, err = loadSessionProviderKindTx(ctx, tx, req.SessionID)
		if err != nil {
			return SendAdmissionResult{}, err
		}
	}
	currentPerm := PermissionMode(permRaw)
	if !currentPerm.Valid() {
		currentPerm = PermissionAsk
	}
	pendingPrompts, err := countPendingPrompts(ctx, tx, req.SessionID, req.Epoch)
	if err != nil {
		return SendAdmissionResult{}, err
	}

	reqPerm := req.RequestedPermission
	if reqPerm == "" {
		reqPerm = extractPermissionFromOptions(req.OptionsJSON)
	}
	switchesAgent := req.TargetAgent != "" && currentAgent != "" && req.TargetAgent != currentAgent
	effectivePerm := currentPerm
	if switchesAgent {
		needsApproval := currentPerm == PermissionAsk || currentPerm == PermissionAcceptEdits || pendingPrompts > 0
		effectivePerm, err = ValidateTargetSwitchPermission(
			currentPerm, reqPerm, needsApproval, req.TargetSupportsApproval,
		)
		if err != nil {
			return SendAdmissionResult{}, err
		}
	} else if reqPerm != "" {
		effectivePerm, err = ClampPermission(currentPerm, reqPerm)
		if err != nil {
			return SendAdmissionResult{}, err
		}
	}
	if effectivePerm != currentPerm {
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_state SET permission_mode = ? WHERE session_id = ?`,
			string(effectivePerm), req.SessionID,
		); err != nil {
			return SendAdmissionResult{}, err
		}
	}
	optionsJSON := normalizeOptionsPermission(req.OptionsJSON, effectivePerm)

	inFlight, err := countInFlightSubmissions(ctx, tx, req.SessionID, req.Epoch)
	if err != nil {
		return SendAdmissionResult{}, err
	}
	pause := parsePauseState(pauseRaw)
	now := m.nowFn()
	hasLease, err := hasActiveEditLeaseTx(ctx, tx, req.SessionID, req.Epoch, now)
	if err != nil {
		return SendAdmissionResult{}, err
	}

	isSlash := strings.HasPrefix(strings.TrimSpace(req.Text), "/")
	if req.Mode == ModeSteer {
		if req.Stopping || !req.ChildReady || isSlash || switchesAgent ||
			activeTurn == "" || req.SteerIntoTurnItemID == "" || req.SteerIntoTurnItemID != activeTurn {
			return SendAdmissionResult{}, fmt.Errorf(
				"%w: ready=%v stopping=%v slash=%v switch=%v turn=%q target=%q",
				ErrSteerRejected, req.ChildReady, req.Stopping, isSlash, switchesAgent, activeTurn, req.SteerIntoTurnItemID,
			)
		}
		if pendingPrompts > 0 {
			return SendAdmissionResult{}, fmt.Errorf("%w: pending prompt active", ErrSteerRejected)
		}
		attemptSeq, err := insertPendingSubmissionTx(ctx, tx, req.SessionID, req.Epoch, req.MessageID, "", activeTurn, req.PayloadJSON, now)
		if err != nil {
			return SendAdmissionResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return SendAdmissionResult{}, err
		}
		return SendAdmissionResult{
			Outcome:         AdmissionImmediate,
			AttemptSeq:      attemptSeq,
			SteerTurnItemID: activeTurn,
			EffectiveMode:   effectivePerm,
			SubmissionState: "pending",
		}, nil
	}

	busy := activeTurn != "" || pendingPrompts > 0 || inFlight > 0 || pause.IsPaused() || hasLease || req.Stopping
	if req.ForceQueue || busy {
		pos, err := insertQueueCardTx(ctx, tx, QueueCard{
			SessionID:    req.SessionID,
			Epoch:        req.Epoch,
			MessageID:    req.MessageID,
			State:        "waiting",
			DeliveryMode: req.Mode,
			TargetAgent:  req.TargetAgent,
			OptionsJSON:  optionsJSON,
			PayloadJSON:  req.PayloadJSON,
		})
		if err != nil {
			return SendAdmissionResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return SendAdmissionResult{}, err
		}
		return SendAdmissionResult{
			Outcome:       AdmissionQueued,
			Position:      pos,
			EffectiveMode: effectivePerm,
		}, nil
	}

	attemptSeq, err := insertPendingSubmissionTx(ctx, tx, req.SessionID, req.Epoch, req.MessageID, "", "", req.PayloadJSON, now)
	if err != nil {
		return SendAdmissionResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SendAdmissionResult{}, err
	}
	return SendAdmissionResult{
		Outcome:         AdmissionImmediate,
		AttemptSeq:      attemptSeq,
		EffectiveMode:   effectivePerm,
		SubmissionState: "pending",
	}, nil
}

// MarkNotAnsweredBeforeStop records that a mid-turn steer was cut short by Stop.
func (m *Manager) MarkNotAnsweredBeforeStop(ctx context.Context, sessionID, epoch, messageID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	res, err := m.db.ExecContext(ctx, `
		UPDATE chat_submissions
		SET not_answered_reason = ?, updated_at = ?
		WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
		NotAnsweredBeforeStopReason, journal.FormatTime(m.nowFn()), sessionID, epoch, messageID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PickNextQueued returns the head waiting card if no edit lease or pause boundary blocks it.
func (m *Manager) PickNextQueued(ctx context.Context, sessionID, epoch string) (*QueueCard, error) {
	return m.PickNextQueuedWithApproval(ctx, sessionID, epoch, nil)
}

// PickNextQueuedWithApproval returns the head waiting card after validating target-switch
// permissions and approval capability via supportsApproval when provided.
func (m *Manager) PickNextQueuedWithApproval(
	ctx context.Context,
	sessionID, epoch string,
	supportsApproval func(agent string) bool,
) (*QueueCard, error) {
	var picked *QueueCard
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		now := m.nowFn()
		if err := purgeExpiredEditLeasesTx(ctx, tx, sessionID, epoch, now); err != nil {
			return err
		}
		if held, err := hasActiveEditLeaseTx(ctx, tx, sessionID, epoch, now); err != nil {
			return err
		} else if held {
			return ErrQueueEditLeaseActive
		}
		_, permRaw, pauseRaw, err := loadSessionDeliveryState(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		currentAgent, err := loadSessionProviderKindTx(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		currentPerm := normalizePermissionMode(permRaw)
		pendingPrompts, err := countPendingPrompts(ctx, tx, sessionID, epoch)
		if err != nil {
			return err
		}
		pause := parsePauseState(pauseRaw)
		clearMembers, err := loadClearMembersTx(ctx, tx, sessionID, epoch)
		if err != nil {
			return err
		}
		cards, err := loadActiveQueueCardsTx(ctx, tx, sessionID, epoch)
		if err != nil {
			return err
		}
		for _, c := range cards {
			if c.State != "waiting" || c.HoldReason != "" || cardHeldByPause(c, pause, clearMembers) {
				return nil
			}
			if _, err := validateCardPermissionTx(
				currentPerm, currentAgent, c.TargetAgent, c.OptionsJSON, "", pendingPrompts, supportsApproval,
			); err != nil {
				return err
			}
			out := c
			picked = &out
			return nil
		}
		return nil
	})
	return picked, err
}

// EditQueuedCard validates edit leases, target-switch permissions, and approval capability
// before updating a queued card in chat_queue_cards.
func (m *Manager) EditQueuedCard(ctx context.Context, req EditQueuedCardRequest) (EditQueuedCardResult, error) {
	if req.SessionID == "" || req.Epoch == "" || req.MessageID == "" {
		return EditQueuedCardResult{}, fmt.Errorf("%w: session_id, epoch, and message_id required", ErrInvalidArgument)
	}
	if req.PayloadJSON != nil && !json.Valid([]byte(*req.PayloadJSON)) {
		return EditQueuedCardResult{}, fmt.Errorf("%w: payload_json must be valid JSON", ErrInvalidArgument)
	}
	if req.OptionsJSON != nil && !json.Valid([]byte(*req.OptionsJSON)) {
		return EditQueuedCardResult{}, fmt.Errorf("%w: options_json must be valid JSON", ErrInvalidArgument)
	}

	var out EditQueuedCardResult
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		now := m.nowFn()
		nowRaw := journal.FormatTime(now)
		if err := purgeExpiredEditLeasesTx(ctx, tx, req.SessionID, req.Epoch, now); err != nil {
			return err
		}
		if blocked, err := hasConflictingEditLeaseTx(
			ctx, tx, req.SessionID, req.Epoch, req.MessageID, req.OwnerID, req.CallerKey, req.EditID, nowRaw,
		); err != nil {
			return err
		} else if blocked {
			return ErrQueueEditLeaseActive
		}

		card, err := loadQueueCardTx(ctx, tx, req.SessionID, req.Epoch, req.MessageID)
		if err != nil {
			return err
		}
		if card.State != "waiting" && card.State != "editing" {
			return ErrNotFound
		}
		_, permRaw, pauseRaw, err := loadSessionDeliveryState(ctx, tx, req.SessionID)
		if err != nil {
			return err
		}
		currentAgent, err := loadSessionProviderKindTx(ctx, tx, req.SessionID)
		if err != nil {
			return err
		}
		currentPerm := normalizePermissionMode(permRaw)
		pendingPrompts, err := countPendingPrompts(ctx, tx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}

		if req.PayloadJSON != nil {
			card.PayloadJSON = *req.PayloadJSON
		}
		if req.TargetAgent != nil {
			card.TargetAgent = strings.TrimSpace(*req.TargetAgent)
		}
		if req.OptionsJSON != nil {
			card.OptionsJSON = *req.OptionsJSON
		}

		effectivePerm := currentPerm
		targetChanged := req.TargetAgent != nil && card.TargetAgent != "" && card.TargetAgent != currentAgent
		reqPerm := req.RequestedPermission
		if reqPerm == "" {
			reqPerm = extractPermissionFromOptions(card.OptionsJSON)
		}
		if targetChanged {
			needsApproval := currentPerm == PermissionAsk || currentPerm == PermissionAcceptEdits || pendingPrompts > 0
			effectivePerm, err = ValidateTargetSwitchPermission(
				currentPerm, reqPerm, needsApproval, req.TargetSupportsApproval,
			)
			if err != nil {
				return err
			}
		} else if reqPerm != "" {
			effectivePerm, err = ValidateTargetSwitchPermission(currentPerm, reqPerm, false, true)
			if err != nil {
				return err
			}
		}
		if effectivePerm != currentPerm {
			if _, err := tx.ExecContext(ctx, `
				UPDATE chat_state SET permission_mode = ? WHERE session_id = ?`,
				string(effectivePerm), req.SessionID,
			); err != nil {
				return err
			}
		}
		card.OptionsJSON = normalizeOptionsPermission(card.OptionsJSON, effectivePerm)

		res, err := tx.ExecContext(ctx, `
			UPDATE chat_queue_cards
			SET payload_json = ?, target_agent = ?, options_json = ?
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND state IN ('waiting', 'editing')`,
			card.PayloadJSON, card.TargetAgent, card.OptionsJSON, req.SessionID, req.Epoch, req.MessageID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if req.OwnerID != "" && req.CallerKey != "" && req.EditID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE chat_edit_leases SET card_fingerprint = ?
				WHERE session_id = ? AND epoch = ? AND owner_id = ? AND caller_key = ?
				  AND edit_id = ? AND message_id = ?`,
				card.Fingerprint(), req.SessionID, req.Epoch, req.OwnerID, req.CallerKey, req.EditID, req.MessageID,
			); err != nil {
				return err
			}
		}
		cards, err := loadActiveQueueCardsTx(ctx, tx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		out = EditQueuedCardResult{
			Card:          card,
			QueueRevision: ComputeQueueRevision(req.Epoch, cards, parsePauseState(pauseRaw)),
			EffectiveMode: effectivePerm,
		}
		return nil
	})
	return out, err
}

// SetPause records a stopped, failed (optionally usageLimit), or restarted pause boundary.
func (m *Manager) SetPause(ctx context.Context, sessionID string, entry PauseEntry) error {
	return m.withTx(ctx, func(tx *sql.Tx) error {
		_, _, pauseRaw, err := loadSessionDeliveryState(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		ps := parsePauseState(pauseRaw)
		ps.Pauses = upsertPause(ps.Pauses, entry)
		return savePauseStateTx(ctx, tx, sessionID, ps)
	})
}

// SetClearedPause records a /clear pause holding the exact message IDs in chat_queue_clear_members.
func (m *Manager) SetClearedPause(ctx context.Context, sessionID, epoch string, seq int64, messageIDs []string) error {
	return m.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM chat_queue_clear_members WHERE session_id = ? AND epoch = ?`, sessionID, epoch,
		); err != nil {
			return err
		}
		for _, id := range messageIDs {
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO chat_queue_clear_members (session_id, epoch, message_id)
				VALUES (?, ?, ?)`, sessionID, epoch, id,
			); err != nil {
				return err
			}
		}
		_, _, pauseRaw, err := loadSessionDeliveryState(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		ps := parsePauseState(pauseRaw)
		ps.Pauses = upsertPause(ps.Pauses, PauseEntry{
			Reason:     PauseCleared,
			Sequence:   seq,
			MessageIDs: append([]string(nil), messageIDs...),
		})
		return savePauseStateTx(ctx, tx, sessionID, ps)
	})
}

// ResumeQueue lifts all active queue pause boundaries and clears /clear member holds.
func (m *Manager) ResumeQueue(ctx context.Context, sessionID, epoch string, resumedSequence int64) error {
	return m.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM chat_queue_clear_members WHERE session_id = ? AND epoch = ?`, sessionID, epoch,
		); err != nil {
			return err
		}
		return savePauseStateTx(ctx, tx, sessionID, PauseState{ResumedSequence: resumedSequence})
	})
}

// AutoResumeUsageLimitOnAgentSwitch automatically lifts the queue pause when
// switching to a different agent and the only active pause is a usage-limit failure.
func (m *Manager) AutoResumeUsageLimitOnAgentSwitch(
	ctx context.Context,
	sessionID, fromAgent, toAgent string,
	resumedSequence int64,
) (bool, error) {
	if fromAgent == "" || toAgent == "" || fromAgent == toAgent {
		return false, nil
	}
	resumed := false
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		_, _, pauseRaw, err := loadSessionDeliveryState(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		ps := parsePauseState(pauseRaw)
		if len(ps.Pauses) != 1 || ps.Pauses[0].Reason != PauseFailed || !ps.Pauses[0].UsageLimit {
			return nil
		}
		ps.Pauses = nil
		if resumedSequence > ps.ResumedSequence {
			ps.ResumedSequence = resumedSequence
		}
		resumed = true
		return savePauseStateTx(ctx, tx, sessionID, ps)
	})
	return resumed, err
}

// SwitchHarness switches a session to targetAgent, preserving the original handle
// so switching A->B->A before any new message is accepted on B restores A's handle.
func (m *Manager) SwitchHarness(ctx context.Context, sessionID, targetAgent string) (restoredOriginal bool, err error) {
	if sessionID == "" || targetAgent == "" {
		return false, fmt.Errorf("%w: session_id and target_agent required", ErrInvalidArgument)
	}
	err = m.withTx(ctx, func(tx *sql.Tx) error {
		var curProvider, curProviderSessionID, handoffRaw string
		var runtimeFence int64
		err := tx.QueryRowContext(ctx, `
			SELECT provider_kind, provider_session_id, provider_handoff_json, runtime_fence
			FROM chat_sessions WHERE id = ?`, sessionID,
		).Scan(&curProvider, &curProviderSessionID, &handoffRaw, &runtimeFence)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || curProvider == targetAgent {
			return err
		}
		var hs HandoffState
		if handoffRaw != "" {
			_ = json.Unmarshal([]byte(handoffRaw), &hs)
		}
		now := journal.FormatTime(m.nowFn())
		if !hs.CommittedOnTarget && hs.ContextRequired && hs.FromProvider != "" && hs.FromProvider == targetAgent {
			restoredOriginal = true
			_, err = tx.ExecContext(ctx, `
				UPDATE chat_sessions
				SET provider_kind = ?, provider_session_id = ?, provider_handoff_json = '', updated_at = ?
				WHERE id = ?`,
				hs.FromProvider, hs.PreviousSessionID, now, sessionID,
			)
			return err
		}
		originProvider := curProvider
		originSessionID := curProviderSessionID
		if !hs.CommittedOnTarget && hs.ContextRequired && hs.FromProvider != "" {
			originProvider = hs.FromProvider
			originSessionID = hs.PreviousSessionID
		}
		hs = HandoffState{
			FromProvider:      originProvider,
			ToProvider:        targetAgent,
			PreviousSessionID: originSessionID,
			SwitchedAtFence:   runtimeFence,
			ContextRequired:   true,
		}
		encoded, _ := json.Marshal(hs)
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_sessions
			SET provider_kind = ?, provider_session_id = '', provider_handoff_json = ?, updated_at = ?
			WHERE id = ?`,
			targetAgent, string(encoded), now, sessionID,
		)
		return err
	})
	return restoredOriginal, err
}

// MarkHandoffCommitted marks the current switched harness as having accepted a
// message, preventing subsequent switches back from reusing the old handle.
func (m *Manager) MarkHandoffCommitted(ctx context.Context, sessionID string) error {
	return m.withTx(ctx, func(tx *sql.Tx) error {
		var handoffRaw string
		err := tx.QueryRowContext(ctx, `SELECT provider_handoff_json FROM chat_sessions WHERE id = ?`, sessionID).Scan(&handoffRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || handoffRaw == "" {
			return err
		}
		var hs HandoffState
		if err := json.Unmarshal([]byte(handoffRaw), &hs); err != nil {
			return err
		}
		hs.CommittedOnTarget = true
		hs.ContextRequired = false
		encoded, _ := json.Marshal(hs)
		_, err = tx.ExecContext(ctx, `
			UPDATE chat_sessions SET provider_handoff_json = ?, updated_at = ? WHERE id = ?`,
			string(encoded), journal.FormatTime(m.nowFn()), sessionID,
		)
		return err
	})
}

// QueueRevision returns the current SHA-256 queue revision for SendAll CAS checks.
func (m *Manager) QueueRevision(ctx context.Context, sessionID, epoch string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	_, _, pauseRaw, err := loadSessionDeliveryState(ctx, tx, sessionID)
	if err != nil {
		return "", err
	}
	cards, err := loadActiveQueueCardsTx(ctx, tx, sessionID, epoch)
	if err != nil {
		return "", err
	}
	return ComputeQueueRevision(epoch, cards, parsePauseState(pauseRaw)), nil
}

// SendAll atomically merges waiting cards after checking exact queue_revision,
// edit-lease absence, and pending-prompt absence. Supports both idle merged
// dispatch (splitting mixed-agent runs into synthetic :split:N cards) and
// mid-turn live steer for a single homogeneous run.
func (m *Manager) SendAll(ctx context.Context, req SendAllRequest) (SendAllResult, error) {
	if req.SessionID == "" || req.Epoch == "" || req.ClientOpID == "" || req.ExpectedRevision == "" {
		return SendAllResult{}, fmt.Errorf("%w: session_id, epoch, client_op_id, and expected_revision required", ErrInvalidArgument)
	}
	if req.Stopping {
		return SendAllResult{}, ErrSessionStopping
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return SendAllResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	now := m.nowFn()
	if err := purgeExpiredEditLeasesTx(ctx, tx, req.SessionID, req.Epoch, now); err != nil {
		return SendAllResult{}, err
	}
	if held, err := hasActiveEditLeaseTx(ctx, tx, req.SessionID, req.Epoch, now); err != nil {
		return SendAllResult{}, err
	} else if held {
		return SendAllResult{}, ErrQueueEditLeaseActive
	}
	if prompts, err := countPendingPrompts(ctx, tx, req.SessionID, req.Epoch); err != nil {
		return SendAllResult{}, err
	} else if prompts > 0 {
		return SendAllResult{}, ErrPendingPromptBlocksSendAll
	}

	activeTurn, permRaw, pauseRaw, err := loadSessionDeliveryState(ctx, tx, req.SessionID)
	if err != nil {
		return SendAllResult{}, err
	}
	currentAgent := strings.TrimSpace(req.CurrentAgent)
	if currentAgent == "" {
		currentAgent, err = loadSessionProviderKindTx(ctx, tx, req.SessionID)
		if err != nil {
			return SendAllResult{}, err
		}
	}
	currentPerm := normalizePermissionMode(permRaw)
	cards, err := loadActiveQueueCardsTx(ctx, tx, req.SessionID, req.Epoch)
	if err != nil {
		return SendAllResult{}, err
	}
	currentRev := ComputeQueueRevision(req.Epoch, cards, parsePauseState(pauseRaw))
	if currentRev != req.ExpectedRevision {
		return SendAllResult{}, fmt.Errorf("%w: got %s want %s", ErrQueueRevisionMismatch, req.ExpectedRevision, currentRev)
	}

	selected := filterSelectedCards(cards, req.MessageIDs)
	if len(selected) == 0 {
		return SendAllResult{}, fmt.Errorf("%w: no waiting cards selected", ErrSendAllUnavailable)
	}
	for _, c := range selected {
		if c.HoldReason != "" {
			return SendAllResult{}, fmt.Errorf("%w: card %s held (%s)", ErrHeldCardBlocksSendAll, c.MessageID, c.HoldReason)
		}
	}

	runs := splitCardRuns(selected)
	if req.LiveTurnItemID != "" {
		if !req.ChildReady || activeTurn == "" || req.LiveTurnItemID != activeTurn {
			return SendAllResult{}, fmt.Errorf("%w: live turn unavailable for steer", ErrSendAllUnavailable)
		}
		if len(runs) > 1 {
			return SendAllResult{}, fmt.Errorf("%w: mid-turn send all requires a single agent/option group", ErrSendAllUnavailable)
		}
		if runs[0][0].TargetAgent != "" && currentAgent != "" && runs[0][0].TargetAgent != currentAgent {
			return SendAllResult{}, fmt.Errorf("%w: cannot steer cross-agent group into active turn", ErrSendAllUnavailable)
		}
		effectivePerm, err := validateCardPermissionTx(
			currentPerm, currentAgent, runs[0][0].TargetAgent, runs[0][0].OptionsJSON, "", 0, req.TargetApprovalCheck,
		)
		if err != nil {
			return SendAllResult{}, err
		}
		if effectivePerm != currentPerm {
			if _, err := tx.ExecContext(ctx, `
				UPDATE chat_state SET permission_mode = ? WHERE session_id = ?`,
				string(effectivePerm), req.SessionID,
			); err != nil {
				return SendAllResult{}, err
			}
		}
		for _, c := range runs[0] {
			if payloadStartsWithSlash(c.PayloadJSON) {
				return SendAllResult{}, fmt.Errorf("%w: slash command cannot steer active turn", ErrSendAllUnavailable)
			}
		}
		mergedPayload := buildMergedPayload(runs[0])
		_, err = insertPendingSubmissionTx(
			ctx, tx, req.SessionID, req.Epoch, req.ClientOpID,
			runs[0][0].MessageID, activeTurn, mergedPayload, now,
		)
		if err != nil {
			return SendAllResult{}, err
		}
		dispatched := make([]string, 0, len(runs[0]))
		for _, c := range runs[0] {
			if err := updateQueueCardStateTx(ctx, tx, req.SessionID, req.Epoch, c.MessageID, "dispatched"); err != nil {
				return SendAllResult{}, err
			}
			dispatched = append(dispatched, c.MessageID)
		}
		if err := tx.Commit(); err != nil {
			return SendAllResult{}, err
		}
		return SendAllResult{
			SubmissionMessageID: req.ClientOpID,
			DispatchedIDs:       dispatched,
			SteeredTurnItemID:   activeTurn,
		}, nil
	}

	if activeTurn != "" {
		return SendAllResult{}, fmt.Errorf("%w: turn active without live_turn_item_id", ErrSendAllUnavailable)
	}
	if inFlight, err := countInFlightSubmissions(ctx, tx, req.SessionID, req.Epoch); err != nil {
		return SendAllResult{}, err
	} else if inFlight > 0 {
		return SendAllResult{}, fmt.Errorf("%w: pending submission already in flight", ErrSendAllUnavailable)
	}

	firstRun := runs[0]
	effectivePerm, err := validateCardPermissionTx(
		currentPerm, currentAgent, firstRun[0].TargetAgent, firstRun[0].OptionsJSON, "", 0, req.TargetApprovalCheck,
	)
	if err != nil {
		return SendAllResult{}, err
	}
	if effectivePerm != currentPerm {
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_state SET permission_mode = ? WHERE session_id = ?`,
			string(effectivePerm), req.SessionID,
		); err != nil {
			return SendAllResult{}, err
		}
	}
	mergedPayload := buildMergedPayload(firstRun)
	_, err = insertPendingSubmissionTx(
		ctx, tx, req.SessionID, req.Epoch, req.ClientOpID,
		firstRun[0].MessageID, "", mergedPayload, now,
	)
	if err != nil {
		return SendAllResult{}, err
	}
	dispatched := make([]string, 0, len(firstRun))
	for _, c := range firstRun {
		if err := updateQueueCardStateTx(ctx, tx, req.SessionID, req.Epoch, c.MessageID, "dispatched"); err != nil {
			return SendAllResult{}, err
		}
		dispatched = append(dispatched, c.MessageID)
	}

	var splitIDs []string
	for idx := 1; idx < len(runs); idx++ {
		run := runs[idx]
		splitID := fmt.Sprintf("%s:split:%d", req.ClientOpID, idx)
		for _, c := range run {
			if err := updateQueueCardStateTx(ctx, tx, req.SessionID, req.Epoch, c.MessageID, "withdrawn"); err != nil {
				return SendAllResult{}, err
			}
		}
		if _, err := insertQueueCardWithPositionTx(ctx, tx, QueueCard{
			SessionID:    req.SessionID,
			Epoch:        req.Epoch,
			MessageID:    splitID,
			Position:     run[0].Position,
			State:        "waiting",
			DeliveryMode: ModeQueue,
			HoldReason:   "agent-switch",
			TargetAgent:  run[0].TargetAgent,
			OptionsJSON:  run[0].OptionsJSON,
			PayloadJSON:  buildMergedPayload(run),
		}); err != nil {
			return SendAllResult{}, err
		}
		splitIDs = append(splitIDs, splitID)
	}

	if err := tx.Commit(); err != nil {
		return SendAllResult{}, err
	}
	return SendAllResult{
		SubmissionMessageID: req.ClientOpID,
		DispatchedIDs:       dispatched,
		SplitCardIDs:        splitIDs,
	}, nil
}

func loadSessionDeliveryState(ctx context.Context, tx *sql.Tx, sessionID string) (activeTurn, permMode, pauseJSON string, err error) {
	err = tx.QueryRowContext(ctx, `
		SELECT active_turn_item_id, permission_mode, queue_pause_json
		FROM chat_state WHERE session_id = ?`, sessionID,
	).Scan(&activeTurn, &permMode, &pauseJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrNotFound
	}
	return activeTurn, permMode, pauseJSON, err
}

func loadSessionProviderKindTx(ctx context.Context, tx *sql.Tx, sessionID string) (string, error) {
	var providerKind string
	err := tx.QueryRowContext(ctx, `
		SELECT provider_kind FROM chat_sessions WHERE id = ?`, sessionID,
	).Scan(&providerKind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return providerKind, err
}

func normalizePermissionMode(raw string) PermissionMode {
	p := PermissionMode(raw)
	if !p.Valid() {
		return PermissionAsk
	}
	return p
}

func extractPermissionFromOptions(optionsJSON string) PermissionMode {
	if strings.TrimSpace(optionsJSON) == "" || optionsJSON == "{}" {
		return ""
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(optionsJSON), &doc); err != nil {
		return ""
	}
	for _, key := range []string{"permission_mode", "permissionMode"} {
		if raw, ok := doc[key].(string); ok && strings.TrimSpace(raw) != "" {
			return PermissionMode(strings.TrimSpace(raw))
		}
	}
	return ""
}

func normalizeOptionsPermission(optionsJSON string, mode PermissionMode) string {
	if strings.TrimSpace(optionsJSON) == "" || optionsJSON == "{}" || !mode.Valid() {
		return optionsJSON
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(optionsJSON), &doc); err != nil {
		return optionsJSON
	}
	changed := false
	for _, key := range []string{"permission_mode", "permissionMode"} {
		if _, exists := doc[key]; exists {
			doc[key] = string(mode)
			changed = true
		}
	}
	if !changed {
		return optionsJSON
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return optionsJSON
	}
	return string(encoded)
}

func validateCardPermissionTx(
	currentPerm PermissionMode,
	currentAgent, targetAgent, optionsJSON string,
	requested PermissionMode,
	pendingPrompts int,
	supportsApproval func(agent string) bool,
) (PermissionMode, error) {
	reqPerm := requested
	if reqPerm == "" {
		reqPerm = extractPermissionFromOptions(optionsJSON)
	}
	switchesAgent := targetAgent != "" && currentAgent != "" && targetAgent != currentAgent
	if switchesAgent {
		needsApproval := currentPerm == PermissionAsk || currentPerm == PermissionAcceptEdits || pendingPrompts > 0
		targetOK := true
		if supportsApproval != nil {
			targetOK = supportsApproval(targetAgent)
		}
		return ValidateTargetSwitchPermission(currentPerm, reqPerm, needsApproval, targetOK)
	}
	if reqPerm != "" {
		return ValidateTargetSwitchPermission(currentPerm, reqPerm, false, true)
	}
	return currentPerm, nil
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

func countPendingPrompts(ctx context.Context, tx *sql.Tx, sessionID, epoch string) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chat_items
		WHERE session_id = ? AND epoch = ? AND kind IN ('approval', 'question') AND lifecycle_state = 'pending'`,
		sessionID, epoch,
	).Scan(&n)
	return n, err
}

func countInFlightSubmissions(ctx context.Context, tx *sql.Tx, sessionID, epoch string) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chat_submissions
		WHERE session_id = ? AND epoch = ? AND current = 1 AND dispatch_state = 'pending'`,
		sessionID, epoch,
	).Scan(&n)
	return n, err
}

func insertPendingSubmissionTx(
	ctx context.Context, tx *sql.Tx,
	sessionID, epoch, messageID, queuedMsgID, steerTurnID, payloadJSON string,
	now time.Time,
) (int64, error) {
	var maxAttempt sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
		SELECT MAX(attempt_seq) FROM chat_submissions
		WHERE session_id = ? AND epoch = ? AND message_id = ?`,
		sessionID, epoch, messageID,
	).Scan(&maxAttempt); err != nil {
		return 0, err
	}
	nextAttempt := int64(1)
	if maxAttempt.Valid {
		nextAttempt = maxAttempt.Int64 + 1
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE chat_submissions SET current = 0
		WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1`,
		sessionID, epoch, messageID,
	); err != nil {
		return 0, err
	}
	ts := journal.FormatTime(now)
	var qID, sTurn any
	if queuedMsgID != "" {
		qID = queuedMsgID
	}
	if steerTurnID != "" {
		sTurn = steerTurnID
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO chat_submissions (
			session_id, epoch, message_id, attempt_seq, current, dispatch_state,
			queued_message_id, steer_turn_item_id, payload_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, 1, 'pending', ?, ?, ?, ?, ?)`,
		sessionID, epoch, messageID, nextAttempt, qID, sTurn, payloadJSON, ts, ts,
	)
	return nextAttempt, err
}

func insertQueueCardTx(ctx context.Context, tx *sql.Tx, card QueueCard) (float64, error) {
	var maxPos sql.NullFloat64
	if err := tx.QueryRowContext(ctx, `
		SELECT MAX(position) FROM chat_queue_cards WHERE session_id = ? AND epoch = ?`,
		card.SessionID, card.Epoch,
	).Scan(&maxPos); err != nil {
		return 0, err
	}
	card.Position = 1
	if maxPos.Valid {
		card.Position = maxPos.Float64 + 1
	}
	return insertQueueCardWithPositionTx(ctx, tx, card)
}

func insertQueueCardWithPositionTx(ctx context.Context, tx *sql.Tx, card QueueCard) (float64, error) {
	var hold any
	if card.HoldReason != "" {
		hold = card.HoldReason
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO chat_queue_cards (
			session_id, epoch, message_id, position, state, delivery_mode,
			hold_reason, target_agent, options_json, payload_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		card.SessionID, card.Epoch, card.MessageID, card.Position, card.State,
		string(card.DeliveryMode), hold, card.TargetAgent, card.OptionsJSON, card.PayloadJSON,
	)
	return card.Position, err
}

func updateQueueCardStateTx(ctx context.Context, tx *sql.Tx, sessionID, epoch, messageID, state string) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE chat_queue_cards SET state = ?
		WHERE session_id = ? AND epoch = ? AND message_id = ?`,
		state, sessionID, epoch, messageID,
	)
	return err
}

func loadQueueCardTx(ctx context.Context, tx *sql.Tx, sessionID, epoch, messageID string) (QueueCard, error) {
	var c QueueCard
	var modeRaw string
	var hold sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT session_id, epoch, message_id, position, state, delivery_mode,
		       hold_reason, target_agent, options_json, payload_json
		FROM chat_queue_cards WHERE session_id = ? AND epoch = ? AND message_id = ?`,
		sessionID, epoch, messageID,
	).Scan(
		&c.SessionID, &c.Epoch, &c.MessageID, &c.Position, &c.State,
		&modeRaw, &hold, &c.TargetAgent, &c.OptionsJSON, &c.PayloadJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return QueueCard{}, ErrNotFound
	}
	c.DeliveryMode = Mode(modeRaw)
	c.HoldReason = hold.String
	return c, err
}

func loadActiveQueueCardsTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string) ([]QueueCard, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT session_id, epoch, message_id, position, state, delivery_mode,
		       hold_reason, target_agent, options_json, payload_json
		FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND state IN ('waiting', 'editing')
		ORDER BY position ASC, message_id ASC`, sessionID, epoch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QueueCard
	for rows.Next() {
		var c QueueCard
		var modeRaw string
		var hold sql.NullString
		if err := rows.Scan(
			&c.SessionID, &c.Epoch, &c.MessageID, &c.Position, &c.State,
			&modeRaw, &hold, &c.TargetAgent, &c.OptionsJSON, &c.PayloadJSON,
		); err != nil {
			return nil, err
		}
		c.DeliveryMode = Mode(modeRaw)
		c.HoldReason = hold.String
		out = append(out, c)
	}
	return out, rows.Err()
}

func loadClearMembersTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string) (map[string]struct{}, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT message_id FROM chat_queue_clear_members WHERE session_id = ? AND epoch = ?`,
		sessionID, epoch,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := make(map[string]struct{})
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		members[id] = struct{}{}
	}
	return members, rows.Err()
}

func cardHeldByPause(card QueueCard, pause PauseState, clearMembers map[string]struct{}) bool {
	for _, p := range pause.Pauses {
		if p.Reason == PauseCleared {
			if _, ok := clearMembers[card.MessageID]; ok {
				return true
			}
			continue
		}
		return true
	}
	return false
}

func parsePauseState(raw string) PauseState {
	if raw == "" {
		return PauseState{}
	}
	var ps PauseState
	_ = json.Unmarshal([]byte(raw), &ps)
	return ps
}

func savePauseStateTx(ctx context.Context, tx *sql.Tx, sessionID string, ps PauseState) error {
	raw, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE chat_state SET queue_pause_json = ?, queue_revision = queue_revision + 1
		WHERE session_id = ?`, string(raw), sessionID,
	)
	return err
}

func upsertPause(existing []PauseEntry, next PauseEntry) []PauseEntry {
	out := make([]PauseEntry, 0, len(existing)+1)
	replaced := false
	for _, p := range existing {
		if p.Reason == next.Reason {
			out = append(out, next)
			replaced = true
		} else {
			out = append(out, p)
		}
	}
	if !replaced {
		out = append(out, next)
	}
	return out
}

func filterSelectedCards(cards []QueueCard, ids []string) []QueueCard {
	if len(ids) == 0 {
		out := make([]QueueCard, 0, len(cards))
		for _, c := range cards {
			if c.State == "waiting" {
				out = append(out, c)
			}
		}
		return out
	}
	want := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	var out []QueueCard
	for _, c := range cards {
		if _, ok := want[c.MessageID]; ok && c.State == "waiting" {
			out = append(out, c)
		}
	}
	return out
}

func splitCardRuns(cards []QueueCard) [][]QueueCard {
	var runs [][]QueueCard
	for _, c := range cards {
		if len(runs) == 0 {
			runs = append(runs, []QueueCard{c})
			continue
		}
		last := runs[len(runs)-1]
		prev := last[len(last)-1]
		if prev.TargetAgent == c.TargetAgent && prev.OptionsJSON == c.OptionsJSON {
			runs[len(runs)-1] = append(last, c)
		} else {
			runs = append(runs, []QueueCard{c})
		}
	}
	return runs
}

func buildMergedPayload(cards []QueueCard) string {
	type mergedDoc struct {
		MergedMessageIDs []string          `json:"merged_message_ids"`
		Payloads         []json.RawMessage `json:"payloads"`
	}
	doc := mergedDoc{
		MergedMessageIDs: make([]string, 0, len(cards)),
		Payloads:         make([]json.RawMessage, 0, len(cards)),
	}
	for _, c := range cards {
		doc.MergedMessageIDs = append(doc.MergedMessageIDs, c.MessageID)
		doc.Payloads = append(doc.Payloads, json.RawMessage(c.PayloadJSON))
	}
	raw, _ := json.Marshal(doc)
	return string(raw)
}

func payloadStartsWithSlash(payloadJSON string) bool {
	var doc struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &doc); err != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(doc.Text), "/")
}
