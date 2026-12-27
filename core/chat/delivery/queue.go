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

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
)

const (
	// DefaultEditLeaseTTL is the head-of-line barrier duration for queued card edits.
	DefaultEditLeaseTTL         = 120 * time.Second
	NotAnsweredBeforeStopReason = "Not answered before Stop"
)

type Mode string

const (
	ModeQueue Mode = "queue"
	ModeSteer Mode = "steer"
)

type AdmissionOutcome string

const (
	AdmissionImmediate AdmissionOutcome = "immediate"
	AdmissionQueued    AdmissionOutcome = "queued"
)

type PauseReason string

const (
	PauseStopped   PauseReason = "stopped"
	PauseFailed    PauseReason = "failed"
	PauseCleared   PauseReason = "cleared"
	PauseRestarted PauseReason = "restarted"
)

var (
	ErrInvalidArgument            = errors.New("delivery: invalid argument")
	ErrNotFound                   = errors.New("delivery: record not found")
	ErrSteerRejected              = errors.New("delivery: mid-turn steer rejected")
	ErrEditLeaseGone              = errors.New("delivery: queued card gone")
	ErrEditLeaseChanged           = errors.New("delivery: queued card fingerprint changed")
	ErrEditLeaseExpired           = errors.New("delivery: edit lease expired")
	ErrQueueRevisionMismatch      = errors.New("delivery: queue revision mismatch")
	ErrQueueEditLeaseActive       = errors.New("delivery: active edit lease blocks delivery")
	ErrPendingPromptBlocksSendAll = errors.New("delivery: pending prompt blocks send all")
	ErrHeldCardBlocksSendAll      = errors.New("delivery: held card blocks send all")
	ErrSessionStopping            = errors.New("delivery: session is stopping")
	ErrSendAllUnavailable         = errors.New("delivery: send all unavailable")
)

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

type PauseEntry struct {
	Reason     PauseReason `json:"reason"`
	Sequence   int64       `json:"sequence"`
	UsageLimit bool        `json:"usage_limit,omitempty"`
	MessageIDs []string    `json:"message_ids,omitempty"`
}

type PauseState struct {
	ResumedSequence int64        `json:"resumed_sequence,omitempty"`
	Pauses          []PauseEntry `json:"pauses,omitempty"`
}

func (p PauseState) HasReason(reason PauseReason) bool {
	for _, entry := range p.Pauses {
		if entry.Reason == reason {
			return true
		}
	}
	return false
}

func (p PauseState) IsPaused() bool {
	return len(p.Pauses) > 0
}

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

type SendAdmissionResult struct {
	Outcome         AdmissionOutcome
	AttemptSeq      int64
	Position        float64
	SteerTurnItemID string
	EffectiveMode   PermissionMode
	SubmissionState string
}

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

type SendAllResult struct {
	SubmissionMessageID string
	DispatchedIDs       []string
	SplitCardIDs        []string
	SteeredTurnItemID   string
}

type HandoffState struct {
	FromProvider      string `json:"from_provider"`
	ToProvider        string `json:"to_provider"`
	PreviousSessionID string `json:"previous_session_id,omitempty"`
	SwitchedAtFence   int64  `json:"switched_at_fence"`
	ContextRequired   bool   `json:"context_required"`
	CommittedOnTarget bool   `json:"committed_on_target,omitempty"`
}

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

type EditQueuedCardResult struct {
	Card          QueueCard
	QueueRevision string
	EffectiveMode PermissionMode
}

type SteerQueuedCardRequest struct {
	SessionID           string
	Epoch               string
	MessageID           string
	CurrentAgent        string
	SteerIntoTurnItemID string
	ChildReady          bool
	Stopping            bool
}

type SteerQueuedCardResult struct {
	Card            QueueCard
	SteerTurnItemID string
	EffectiveMode   PermissionMode
	QueueRevision   string
}

type Manager struct {
	db       *sql.DB
	nowFn    func() time.Time
	leaseTTL time.Duration
	mu       sync.Mutex
}

type ManagerOptions struct {
	DB       *sql.DB
	Now      func() time.Time
	LeaseTTL time.Duration
}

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

// ComputeQueueRevision computes the SHA-256 queue revision for SendAll, excluding
// ephemeral edit-lease state ("editing"/"waiting") so lease churn doesn't invalidate it.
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

	var out SendAdmissionResult
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		activeTurn, permRaw, pauseRaw, err := loadSessionDeliveryState(ctx, tx, req.SessionID)
		if err != nil {
			return err
		}
		currentAgent, err := resolveCurrentAgentTx(ctx, tx, req.SessionID, req.CurrentAgent)
		if err != nil {
			return err
		}
		currentPerm := normalizePermissionMode(permRaw)
		pendingPrompts, err := countPendingPrompts(ctx, tx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}

		reqPerm := req.RequestedPermission
		if reqPerm == "" {
			reqPerm = extractPermissionFromOptions(req.OptionsJSON)
		}
		switchesAgent := req.TargetAgent != "" && currentAgent != "" && req.TargetAgent != currentAgent
		effectivePerm := currentPerm
		if switchesAgent {
			needsApproval := sessionNeedsApproval(currentPerm, pendingPrompts)
			effectivePerm, err = ValidateTargetSwitchPermission(
				currentPerm, reqPerm, needsApproval, req.TargetSupportsApproval,
			)
			if err != nil {
				return err
			}
		} else if reqPerm != "" {
			effectivePerm, err = ClampPermission(currentPerm, reqPerm)
			if err != nil {
				return err
			}
		}
		if err := updatePermissionModeTx(ctx, tx, req.SessionID, currentPerm, effectivePerm); err != nil {
			return err
		}
		optionsJSON := normalizeOptionsPermission(req.OptionsJSON, effectivePerm)

		inFlight, err := countInFlightSubmissions(ctx, tx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		queuedCards, err := countActiveQueueCardsTx(ctx, tx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		pause := parsePauseState(pauseRaw)
		now := m.nowFn()
		hasLease, err := hasActiveEditLeaseTx(ctx, tx, req.SessionID, req.Epoch, now)
		if err != nil {
			return err
		}

		isSlash := strings.HasPrefix(strings.TrimSpace(req.Text), "/")
		if req.Mode == ModeSteer {
			if req.Stopping || !req.ChildReady || isSlash || switchesAgent ||
				activeTurn == "" || req.SteerIntoTurnItemID == "" || req.SteerIntoTurnItemID != activeTurn {
				return fmt.Errorf(
					"%w: ready=%v stopping=%v slash=%v switch=%v turn=%q target=%q",
					ErrSteerRejected, req.ChildReady, req.Stopping, isSlash, switchesAgent, activeTurn, req.SteerIntoTurnItemID,
				)
			}
			if pendingPrompts > 0 {
				return fmt.Errorf("%w: pending prompt active", ErrSteerRejected)
			}
			attemptSeq, err := insertPendingSubmissionTx(ctx, tx, req.SessionID, req.Epoch, req.MessageID, "", activeTurn, req.PayloadJSON, now)
			if err != nil {
				return err
			}
			out = SendAdmissionResult{
				Outcome:         AdmissionImmediate,
				AttemptSeq:      attemptSeq,
				SteerTurnItemID: activeTurn,
				EffectiveMode:   effectivePerm,
				SubmissionState: "pending",
			}
			return nil
		}

		if queuedCards == 0 && pause.IsPaused() && !req.ForceQueue {
			if err := clearPauseStateTx(ctx, tx, req.SessionID, req.Epoch, &pause); err != nil {
				return err
			}
		}

		busy := activeTurn != "" || pendingPrompts > 0 || inFlight > 0 ||
			queuedCards > 0 || pause.IsPaused() || hasLease || req.Stopping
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
				return err
			}
			out = SendAdmissionResult{
				Outcome:       AdmissionQueued,
				Position:      pos,
				EffectiveMode: effectivePerm,
			}
			return nil
		}

		attemptSeq, err := insertPendingSubmissionTx(ctx, tx, req.SessionID, req.Epoch, req.MessageID, "", "", req.PayloadJSON, now)
		if err != nil {
			return err
		}
		out = SendAdmissionResult{
			Outcome:         AdmissionImmediate,
			AttemptSeq:      attemptSeq,
			EffectiveMode:   effectivePerm,
			SubmissionState: "pending",
		}
		return nil
	})
	if err != nil {
		return SendAdmissionResult{}, err
	}
	return out, nil
}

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
		if inFlight, err := countInFlightSubmissions(ctx, tx, sessionID, epoch); err != nil {
			return err
		} else if inFlight > 0 {
			return nil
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

// ClaimNextQueuedWithApproval atomically claims the head waiting card (recording
// its write-ahead submission) when idle, unpaused, unleased, and prompt-free.
func (m *Manager) ClaimNextQueuedWithApproval(
	ctx context.Context,
	sessionID, epoch string,
	supportsApproval func(agent string) bool,
) (*QueueCard, PermissionMode, error) {
	var claimed *QueueCard
	var effectivePerm PermissionMode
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
		if inFlight, err := countInFlightSubmissions(ctx, tx, sessionID, epoch); err != nil {
			return err
		} else if inFlight > 0 {
			return nil
		}
		activeTurn, permRaw, pauseRaw, err := loadSessionDeliveryState(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		if activeTurn != "" {
			return nil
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
		if pendingPrompts > 0 {
			return nil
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
			effPerm, err := validateCardPermissionTx(
				currentPerm, currentAgent, c.TargetAgent, c.OptionsJSON, "", pendingPrompts, supportsApproval,
			)
			if err != nil {
				return err
			}
			if err := updatePermissionModeTx(ctx, tx, sessionID, currentPerm, effPerm); err != nil {
				return err
			}
			if _, err := insertPendingSubmissionTx(
				ctx, tx, sessionID, epoch, c.MessageID, c.MessageID, "", c.PayloadJSON, now,
			); err != nil {
				return err
			}
			if err := updateQueueCardStateTx(ctx, tx, sessionID, epoch, c.MessageID, "dispatched"); err != nil {
				return err
			}
			out := c
			out.State = "dispatched"
			claimed = &out
			effectivePerm = effPerm
			return nil
		}
		return nil
	})
	return claimed, effectivePerm, err
}

// SteerQueuedCard atomically validates steer admission, writes the write-ahead
// pending submission, and deletes the card from SQLite only on admission success.
func (m *Manager) SteerQueuedCard(ctx context.Context, req SteerQueuedCardRequest) (SteerQueuedCardResult, error) {
	if req.SessionID == "" || req.Epoch == "" || req.MessageID == "" {
		return SteerQueuedCardResult{}, fmt.Errorf("%w: session_id, epoch, and message_id required", ErrInvalidArgument)
	}
	var out SteerQueuedCardResult
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		now := m.nowFn()
		if err := purgeExpiredEditLeasesTx(ctx, tx, req.SessionID, req.Epoch, now); err != nil {
			return err
		}
		if blocked, err := hasConflictingEditLeaseTx(
			ctx, tx, req.SessionID, req.Epoch, req.MessageID, "", "", "", journal.FormatTime(now),
		); err != nil {
			return err
		} else if blocked {
			return ErrQueueEditLeaseActive
		}
		card, err := loadQueueCardTx(ctx, tx, req.SessionID, req.Epoch, req.MessageID)
		if err != nil {
			return err
		}
		if card.State != "waiting" {
			return ErrNotFound
		}
		if card.HoldReason != "" {
			return fmt.Errorf("%w: card held (%s)", ErrSteerRejected, card.HoldReason)
		}
		activeTurn, permRaw, pauseRaw, err := loadSessionDeliveryState(ctx, tx, req.SessionID)
		if err != nil {
			return err
		}
		currentAgent, err := resolveCurrentAgentTx(ctx, tx, req.SessionID, req.CurrentAgent)
		if err != nil {
			return err
		}
		currentPerm := normalizePermissionMode(permRaw)
		pendingPrompts, err := countPendingPrompts(ctx, tx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		targetTurn := strings.TrimSpace(req.SteerIntoTurnItemID)
		if targetTurn == "" {
			targetTurn = activeTurn
		}
		switchesAgent := card.TargetAgent != "" && currentAgent != "" && card.TargetAgent != currentAgent
		isSlash := payloadStartsWithSlash(card.PayloadJSON)
		if req.Stopping || !req.ChildReady || isSlash || switchesAgent ||
			activeTurn == "" || targetTurn == "" || targetTurn != activeTurn {
			return fmt.Errorf(
				"%w: ready=%v stopping=%v slash=%v switch=%v turn=%q target=%q",
				ErrSteerRejected, req.ChildReady, req.Stopping, isSlash, switchesAgent, activeTurn, targetTurn,
			)
		}
		if pendingPrompts > 0 {
			return fmt.Errorf("%w: pending prompt active", ErrSteerRejected)
		}
		effectivePerm, err := validateCardPermissionTx(
			currentPerm, currentAgent, card.TargetAgent, card.OptionsJSON, "", pendingPrompts, nil,
		)
		if err != nil {
			return err
		}
		if err := updatePermissionModeTx(ctx, tx, req.SessionID, currentPerm, effectivePerm); err != nil {
			return err
		}
		if _, err := insertPendingSubmissionTx(
			ctx, tx, req.SessionID, req.Epoch, card.MessageID, card.MessageID, activeTurn, card.PayloadJSON, now,
		); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM chat_queue_cards
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND state = 'waiting'`,
			req.SessionID, req.Epoch, req.MessageID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		remaining, err := loadActiveQueueCardsTx(ctx, tx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		out = SteerQueuedCardResult{
			Card:            card,
			SteerTurnItemID: activeTurn,
			EffectiveMode:   effectivePerm,
			QueueRevision:   ComputeQueueRevision(req.Epoch, remaining, parsePauseState(pauseRaw)),
		}
		return nil
	})
	return out, err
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

		targetForValidation := ""
		if req.TargetAgent != nil {
			targetForValidation = card.TargetAgent
		}
		effectivePerm, err := validateCardPermissionTx(
			currentPerm, currentAgent, targetForValidation, card.OptionsJSON,
			req.RequestedPermission, pendingPrompts,
			func(string) bool { return req.TargetSupportsApproval },
		)
		if err != nil {
			return err
		}
		if err := updatePermissionModeTx(ctx, tx, req.SessionID, currentPerm, effectivePerm); err != nil {
			return err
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

// ListQueueCards returns all waiting and editing cards ordered by queue position.
func (m *Manager) ListQueueCards(ctx context.Context, sessionID, epoch string) ([]QueueCard, error) {
	if sessionID == "" || epoch == "" {
		return nil, fmt.Errorf("%w: session_id and epoch required", ErrInvalidArgument)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return loadActiveQueueCardsTx(ctx, tx, sessionID, epoch)
}

// ReorderQueue rewrites queue card positions after purging expired edit leases and
// ensuring no active edit lease blocks the session epoch, returning the new queue revision.
func (m *Manager) ReorderQueue(ctx context.Context, sessionID, epoch string, messageIDs []string) (string, error) {
	if sessionID == "" || epoch == "" || len(messageIDs) == 0 {
		return "", fmt.Errorf("%w: session_id, epoch, and message_ids required", ErrInvalidArgument)
	}
	var rev string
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
		existing, err := loadActiveQueueCardsTx(ctx, tx, sessionID, epoch)
		if err != nil {
			return err
		}
		present := make(map[string]struct{}, len(existing))
		for _, c := range existing {
			present[c.MessageID] = struct{}{}
		}
		ordered := make([]string, 0, len(existing))
		seen := make(map[string]struct{}, len(existing))
		for _, id := range messageIDs {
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
				float64(i+1), sessionID, epoch, id,
			)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return ErrNotFound
			}
		}
		_, _, pauseRaw, err := loadSessionDeliveryState(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		updated, err := loadActiveQueueCardsTx(ctx, tx, sessionID, epoch)
		if err != nil {
			return err
		}
		rev = ComputeQueueRevision(epoch, updated, parsePauseState(pauseRaw))
		return nil
	})
	return rev, err
}

// RemoveQueuedCard deletes a waiting or editing card after purging expired edit leases and
// ensuring the card is not actively leased, returning the new queue revision.
func (m *Manager) RemoveQueuedCard(ctx context.Context, sessionID, epoch, messageID string) (string, error) {
	if sessionID == "" || epoch == "" || messageID == "" {
		return "", fmt.Errorf("%w: session_id, epoch, and message_id required", ErrInvalidArgument)
	}
	var rev string
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		now := m.nowFn()
		if err := purgeExpiredEditLeasesTx(ctx, tx, sessionID, epoch, now); err != nil {
			return err
		}
		if blocked, err := hasConflictingEditLeaseTx(
			ctx, tx, sessionID, epoch, messageID, "", "", "", journal.FormatTime(now),
		); err != nil {
			return err
		} else if blocked {
			return ErrQueueEditLeaseActive
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM chat_queue_cards
			WHERE session_id = ? AND epoch = ? AND message_id = ? AND state IN ('waiting', 'editing')`,
			sessionID, epoch, messageID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		_, _, pauseRaw, err := loadSessionDeliveryState(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		updated, err := loadActiveQueueCardsTx(ctx, tx, sessionID, epoch)
		if err != nil {
			return err
		}
		ps := parsePauseState(pauseRaw)
		if len(updated) == 0 && ps.IsPaused() {
			if err := clearPauseStateTx(ctx, tx, sessionID, epoch, &ps); err != nil {
				return err
			}
		}
		rev = ComputeQueueRevision(epoch, updated, ps)
		return nil
	})
	return rev, err
}

func clearPauseStateTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string, ps *PauseState) error {
	ps.Pauses = nil
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM chat_queue_clear_members WHERE session_id = ? AND epoch = ?`,
		sessionID, epoch,
	); err != nil {
		return err
	}
	return savePauseStateTx(ctx, tx, sessionID, *ps)
}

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

// SendAll atomically merges waiting cards after verifying queue_revision, no edit
// leases, and no pending prompts (splitting mixed-agent runs or steering a single run).
func (m *Manager) SendAll(ctx context.Context, req SendAllRequest) (SendAllResult, error) {
	if req.SessionID == "" || req.Epoch == "" || req.ClientOpID == "" || req.ExpectedRevision == "" {
		return SendAllResult{}, fmt.Errorf("%w: session_id, epoch, client_op_id, and expected_revision required", ErrInvalidArgument)
	}
	if req.Stopping {
		return SendAllResult{}, ErrSessionStopping
	}

	var out SendAllResult
	err := m.withTx(ctx, func(tx *sql.Tx) error {
		now := m.nowFn()
		if err := purgeExpiredEditLeasesTx(ctx, tx, req.SessionID, req.Epoch, now); err != nil {
			return err
		}
		if held, err := hasActiveEditLeaseTx(ctx, tx, req.SessionID, req.Epoch, now); err != nil {
			return err
		} else if held {
			return ErrQueueEditLeaseActive
		}
		if prompts, err := countPendingPrompts(ctx, tx, req.SessionID, req.Epoch); err != nil {
			return err
		} else if prompts > 0 {
			return ErrPendingPromptBlocksSendAll
		}

		activeTurn, permRaw, pauseRaw, err := loadSessionDeliveryState(ctx, tx, req.SessionID)
		if err != nil {
			return err
		}
		currentAgent, err := resolveCurrentAgentTx(ctx, tx, req.SessionID, req.CurrentAgent)
		if err != nil {
			return err
		}
		currentPerm := normalizePermissionMode(permRaw)
		cards, err := loadActiveQueueCardsTx(ctx, tx, req.SessionID, req.Epoch)
		if err != nil {
			return err
		}
		currentRev := ComputeQueueRevision(req.Epoch, cards, parsePauseState(pauseRaw))
		if currentRev != req.ExpectedRevision {
			return fmt.Errorf("%w: got %s want %s", ErrQueueRevisionMismatch, req.ExpectedRevision, currentRev)
		}

		selected := filterSelectedCards(cards, req.MessageIDs)
		if len(selected) == 0 {
			return fmt.Errorf("%w: no waiting cards selected", ErrSendAllUnavailable)
		}
		for _, c := range selected {
			if c.HoldReason != "" {
				return fmt.Errorf("%w: card %s held (%s)", ErrHeldCardBlocksSendAll, c.MessageID, c.HoldReason)
			}
		}

		runs := splitCardRuns(selected)
		if req.LiveTurnItemID != "" {
			if !req.ChildReady || activeTurn == "" || req.LiveTurnItemID != activeTurn {
				return fmt.Errorf("%w: live turn unavailable for steer", ErrSendAllUnavailable)
			}
			if len(runs) > 1 {
				return fmt.Errorf("%w: mid-turn send all requires a single agent/option group", ErrSendAllUnavailable)
			}
			if runs[0][0].TargetAgent != "" && currentAgent != "" && runs[0][0].TargetAgent != currentAgent {
				return fmt.Errorf("%w: cannot steer cross-agent group into active turn", ErrSendAllUnavailable)
			}
			for _, c := range runs[0] {
				if payloadStartsWithSlash(c.PayloadJSON) {
					return fmt.Errorf("%w: slash command cannot steer active turn", ErrSendAllUnavailable)
				}
			}
			dispatched, err := dispatchCardRunTx(
				ctx, tx, req.SessionID, req.Epoch, req.ClientOpID, activeTurn,
				runs[0], currentPerm, currentAgent, req.TargetApprovalCheck, now,
			)
			if err != nil {
				return err
			}
			out = SendAllResult{
				SubmissionMessageID: req.ClientOpID,
				DispatchedIDs:       dispatched,
				SteeredTurnItemID:   activeTurn,
			}
			return nil
		}

		if activeTurn != "" {
			return fmt.Errorf("%w: turn active without live_turn_item_id", ErrSendAllUnavailable)
		}
		if inFlight, err := countInFlightSubmissions(ctx, tx, req.SessionID, req.Epoch); err != nil {
			return err
		} else if inFlight > 0 {
			return fmt.Errorf("%w: pending submission already in flight", ErrSendAllUnavailable)
		}

		dispatched, err := dispatchCardRunTx(
			ctx, tx, req.SessionID, req.Epoch, req.ClientOpID, "",
			runs[0], currentPerm, currentAgent, req.TargetApprovalCheck, now,
		)
		if err != nil {
			return err
		}

		var splitIDs []string
		for idx := 1; idx < len(runs); idx++ {
			run := runs[idx]
			splitID := fmt.Sprintf("%s:split:%d", req.ClientOpID, idx)
			for _, c := range run {
				if err := updateQueueCardStateTx(ctx, tx, req.SessionID, req.Epoch, c.MessageID, "withdrawn"); err != nil {
					return err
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
				return err
			}
			splitIDs = append(splitIDs, splitID)
		}

		out = SendAllResult{
			SubmissionMessageID: req.ClientOpID,
			DispatchedIDs:       dispatched,
			SplitCardIDs:        splitIDs,
		}
		return nil
	})
	if err != nil {
		return SendAllResult{}, err
	}
	return out, nil
}

func dispatchCardRunTx(
	ctx context.Context,
	tx *sql.Tx,
	sessionID, epoch, clientOpID, steerTurnID string,
	run []QueueCard,
	currentPerm PermissionMode,
	currentAgent string,
	supportsApproval func(agent string) bool,
	now time.Time,
) ([]string, error) {
	effectivePerm, err := validateCardPermissionTx(
		currentPerm, currentAgent, run[0].TargetAgent, run[0].OptionsJSON, "", 0, supportsApproval,
	)
	if err != nil {
		return nil, err
	}
	if err := updatePermissionModeTx(ctx, tx, sessionID, currentPerm, effectivePerm); err != nil {
		return nil, err
	}
	mergedPayload := buildMergedPayload(run)
	if _, err := insertPendingSubmissionTx(
		ctx, tx, sessionID, epoch, clientOpID,
		run[0].MessageID, steerTurnID, mergedPayload, now,
	); err != nil {
		return nil, err
	}
	dispatched := make([]string, 0, len(run))
	for _, c := range run {
		if err := updateQueueCardStateTx(ctx, tx, sessionID, epoch, c.MessageID, "dispatched"); err != nil {
			return nil, err
		}
		dispatched = append(dispatched, c.MessageID)
	}
	return dispatched, nil
}

func resolveCurrentAgentTx(ctx context.Context, tx *sql.Tx, sessionID, explicit string) (string, error) {
	if agent := strings.TrimSpace(explicit); agent != "" {
		return agent, nil
	}
	return loadSessionProviderKindTx(ctx, tx, sessionID)
}

func updatePermissionModeTx(ctx context.Context, tx *sql.Tx, sessionID string, currentPerm, effectivePerm PermissionMode) error {
	if effectivePerm == currentPerm {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE chat_state SET permission_mode = ? WHERE session_id = ?`,
		string(effectivePerm), sessionID,
	)
	return err
}

func sessionNeedsApproval(mode PermissionMode, pendingPrompts int) bool {
	return mode == PermissionAsk || mode == PermissionAcceptEdits || pendingPrompts > 0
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
		needsApproval := sessionNeedsApproval(currentPerm, pendingPrompts)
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
		WHERE session_id = ? AND epoch = ? AND current = 1 AND dispatch_state IN ('pending', 'unknown')`,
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
	_, err := tx.ExecContext(ctx, `
		INSERT INTO chat_submissions (
			session_id, epoch, message_id, attempt_seq, current, dispatch_state,
			queued_message_id, steer_turn_item_id, payload_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, 1, 'pending', ?, ?, ?, ?, ?)`,
		sessionID, epoch, messageID, nextAttempt, journal.NullableText(queuedMsgID), journal.NullableText(steerTurnID), payloadJSON, ts, ts,
	)
	return nextAttempt, err
}

func countActiveQueueCardsTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND state IN ('waiting', 'editing')`,
		sessionID, epoch,
	).Scan(&n)
	return n, err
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
	_, err := tx.ExecContext(ctx, `
		INSERT INTO chat_queue_cards (
			session_id, epoch, message_id, position, state, delivery_mode,
			hold_reason, target_agent, options_json, payload_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		card.SessionID, card.Epoch, card.MessageID, card.Position, card.State,
		string(card.DeliveryMode), journal.NullableText(card.HoldReason), card.TargetAgent, card.OptionsJSON, card.PayloadJSON,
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

const queueCardColumns = `session_id, epoch, message_id, position, state, delivery_mode, hold_reason, target_agent, options_json, payload_json`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanQueueCard(s rowScanner) (QueueCard, error) {
	var c QueueCard
	var modeRaw string
	var hold sql.NullString
	if err := s.Scan(
		&c.SessionID, &c.Epoch, &c.MessageID, &c.Position, &c.State,
		&modeRaw, &hold, &c.TargetAgent, &c.OptionsJSON, &c.PayloadJSON,
	); err != nil {
		return QueueCard{}, err
	}
	c.DeliveryMode = Mode(modeRaw)
	c.HoldReason = hold.String
	return c, nil
}

func loadQueueCardTx(ctx context.Context, tx *sql.Tx, sessionID, epoch, messageID string) (QueueCard, error) {
	c, err := scanQueueCard(tx.QueryRowContext(ctx,
		`SELECT `+queueCardColumns+` FROM chat_queue_cards WHERE session_id = ? AND epoch = ? AND message_id = ?`,
		sessionID, epoch, messageID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return QueueCard{}, ErrNotFound
	}
	return c, err
}

func loadActiveQueueCardsTx(ctx context.Context, tx *sql.Tx, sessionID, epoch string) ([]QueueCard, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT `+queueCardColumns+` FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND state IN ('waiting', 'editing')
		ORDER BY position ASC, message_id ASC`,
		sessionID, epoch,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueueCard{}
	for rows.Next() {
		c, err := scanQueueCard(rows)
		if err != nil {
			return nil, err
		}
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
	var want map[string]struct{}
	if len(ids) > 0 {
		want = make(map[string]struct{}, len(ids))
		for _, id := range ids {
			want[id] = struct{}{}
		}
	}
	out := make([]QueueCard, 0, len(cards))
	for _, c := range cards {
		if c.State != "waiting" {
			continue
		}
		if want != nil {
			if _, ok := want[c.MessageID]; !ok {
				continue
			}
		}
		out = append(out, c)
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

type mergedQueuePayload struct {
	MergedMessageIDs []string          `json:"merged_message_ids"`
	Payloads         []json.RawMessage `json:"payloads"`
}

func buildMergedPayload(cards []QueueCard) string {
	doc := mergedQueuePayload{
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
