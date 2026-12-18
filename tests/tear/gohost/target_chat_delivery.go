package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

type chatDeliveryTarget struct {
	dir     string
	ownDir  bool
	db      *sql.DB
	clock   *fakeClock
	journal *journal.Store
	mgr     *delivery.Manager
	sessID  string
	epoch   string
	msgSeq  atomic.Int64
	opSeq   atomic.Int64
}

type chatDeliveryAction struct {
	Op         string `json:"op"`
	Mode       string `json:"mode,omitempty"`
	ForceQueue bool   `json:"forceQueue,omitempty"`
	Agent      string `json:"agent,omitempty"`
	Perm       string `json:"perm,omitempty"`
	Active     bool   `json:"active,omitempty"`
	StaleRev   bool   `json:"staleRev,omitempty"`
	Reason     string `json:"reason,omitempty"`
	UsageLimit bool   `json:"usageLimit,omitempty"`
	State      string `json:"state,omitempty"`
	Owner      string `json:"owner,omitempty"`
}

type chatDeliveryReply struct {
	OK            bool     `json:"ok"`
	Error         string   `json:"error,omitempty"`
	Outcome       string   `json:"outcome,omitempty"`
	MessageID     string   `json:"messageId,omitempty"`
	EffectiveMode string   `json:"effectiveMode,omitempty"`
	Dispatched    []string `json:"dispatched,omitempty"`
	ReturnedIDs   []string `json:"returnedIds,omitempty"`
	UnknownIDs    []string `json:"unknownIds,omitempty"`
}

type chatDeliverySnap struct {
	ActiveTurn     string   `json:"activeTurn"`
	PermMode       string   `json:"permMode"`
	Paused         bool     `json:"paused"`
	HasActiveLease bool     `json:"hasActiveLease"`
	WaitingIDs     []string `json:"waitingIds"`
	EditingIDs     []string `json:"editingIds"`
	PendingSubIDs  []string `json:"pendingSubIds"`
	UnknownSubIDs  []string `json:"unknownSubIds"`
	QueueRevision  string   `json:"queueRevision"`
}

func init() {
	registerTarget("chat_delivery", openChatDeliveryTarget)
}

func openChatDeliveryTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	db, err := openMigratedSQLite(dir)
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	clk := newFakeClock()
	js, err := journal.NewStore(journal.StoreOptions{Writer: db, Reader: db, Now: clk.Now})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	mgr, err := delivery.NewManager(delivery.ManagerOptions{DB: db, Now: clk.Now, LeaseTTL: 60 * time.Second})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	sessID := "sess-1"
	epoch := "epoch-1"
	if err := js.CreateSession(ctx, journal.Session{
		ID:           sessID,
		WorkspaceDir: dir,
		ProviderKind: "codex",
		Title:        "Tear Chat",
	}, epoch); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &chatDeliveryTarget{
		dir:     dir,
		ownDir:  ownDir,
		db:      db,
		clock:   clk,
		journal: js,
		mgr:     mgr,
		sessID:  sessID,
		epoch:   epoch,
	}, nil
}

func (t *chatDeliveryTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a chatDeliveryAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "admit_send":
		seq := t.msgSeq.Add(1)
		msgID := fmt.Sprintf("m-%d", seq)
		mode := delivery.Mode(a.Mode)
		if mode == "" {
			mode = delivery.ModeQueue
		}
		var activeTurn string
		_ = t.db.QueryRowContext(ctx, `SELECT active_turn_item_id FROM chat_state WHERE session_id = ?`, t.sessID).Scan(&activeTurn)
		supportsApproval := a.Agent != "pi"
		res, err := t.mgr.AdmitSend(ctx, delivery.SendRequest{
			SessionID:              t.sessID,
			Epoch:                  t.epoch,
			MessageID:              msgID,
			Text:                   "hello " + msgID,
			PayloadJSON:            fmt.Sprintf(`{"text":"hello %s"}`, msgID),
			Mode:                   mode,
			TargetAgent:            a.Agent,
			CurrentAgent:           "codex",
			RequestedPermission:    delivery.PermissionMode(a.Perm),
			TargetSupportsApproval: supportsApproval,
			ChildReady:             true,
			SteerIntoTurnItemID:    activeTurn,
			ForceQueue:             a.ForceQueue,
		})
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error(), MessageID: msgID}, nil
		}
		return chatDeliveryReply{
			OK:            true,
			Outcome:       string(res.Outcome),
			MessageID:     msgID,
			EffectiveMode: string(res.EffectiveMode),
		}, nil

	case "set_active_turn":
		turnID := ""
		if a.Active {
			turnID = "turn-1"
		}
		_, err := t.db.ExecContext(ctx, `UPDATE chat_state SET active_turn_item_id = ? WHERE session_id = ?`, turnID, t.sessID)
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error()}, nil
		}
		return chatDeliveryReply{OK: true}, nil

	case "settle_pending":
		state := a.State
		if state == "" {
			state = "accepted"
		}
		_, err := t.db.ExecContext(ctx, `
			UPDATE chat_submissions SET dispatch_state = ?, updated_at = ?
			WHERE session_id = ? AND epoch = ? AND current = 1 AND dispatch_state = 'pending'`,
			state, journal.FormatTime(t.clock.Now()), t.sessID, t.epoch,
		)
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error()}, nil
		}
		return chatDeliveryReply{OK: true}, nil

	case "acquire_lease":
		card, ok := t.firstWaitingCard(ctx)
		if !ok {
			return chatDeliveryReply{OK: false, Error: "no waiting card"}, nil
		}
		owner := a.Owner
		if owner == "" {
			owner = "owner-1"
		}
		_, err := t.mgr.AcquireEditLease(ctx, t.sessID, t.epoch, delivery.EditLeaseKey{
			OwnerID:   owner,
			CallerKey: "ui",
			EditID:    "edit-1",
		}, card.MessageID, card.Fingerprint())
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error(), MessageID: card.MessageID}, nil
		}
		return chatDeliveryReply{OK: true, MessageID: card.MessageID}, nil

	case "release_lease":
		var msgID string
		_ = t.db.QueryRowContext(ctx, `
			SELECT message_id FROM chat_edit_leases WHERE session_id = ? AND epoch = ? LIMIT 1`,
			t.sessID, t.epoch,
		).Scan(&msgID)
		if msgID == "" {
			return chatDeliveryReply{OK: true}, nil
		}
		owner := a.Owner
		if owner == "" {
			owner = "owner-1"
		}
		err := t.mgr.ReleaseEditLease(ctx, t.sessID, t.epoch, delivery.EditLeaseKey{
			OwnerID:   owner,
			CallerKey: "ui",
			EditID:    "edit-1",
		}, msgID)
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error(), MessageID: msgID}, nil
		}
		return chatDeliveryReply{OK: true, MessageID: msgID}, nil

	case "edit_card":
		card, ok := t.firstEditableCard(ctx)
		if !ok {
			return chatDeliveryReply{OK: false, Error: "no editable card"}, nil
		}
		payload := fmt.Sprintf(`{"text":"edited-%d"}`, t.opSeq.Add(1))
		req := delivery.EditQueuedCardRequest{
			SessionID:              t.sessID,
			Epoch:                  t.epoch,
			MessageID:              card.MessageID,
			OwnerID:                a.Owner,
			CallerKey:              "ui",
			EditID:                 "edit-1",
			PayloadJSON:            &payload,
			RequestedPermission:    delivery.PermissionMode(a.Perm),
			TargetSupportsApproval: a.Agent != "pi",
		}
		if a.Agent != "" {
			ag := a.Agent
			req.TargetAgent = &ag
		}
		res, err := t.mgr.EditQueuedCard(ctx, req)
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error(), MessageID: card.MessageID}, nil
		}
		return chatDeliveryReply{OK: true, MessageID: card.MessageID, EffectiveMode: string(res.EffectiveMode)}, nil

	case "send_all":
		rev, err := t.mgr.QueueRevision(ctx, t.sessID, t.epoch)
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error()}, nil
		}
		if a.StaleRev {
			rev = "stale-rev"
		}
		opID := fmt.Sprintf("sa-%d", t.opSeq.Add(1))
		res, err := t.mgr.SendAll(ctx, delivery.SendAllRequest{
			SessionID:        t.sessID,
			Epoch:            t.epoch,
			ClientOpID:       opID,
			ExpectedRevision: rev,
			CurrentAgent:     "codex",
			ChildReady:       true,
			TargetApprovalCheck: func(ag string) bool {
				return ag != "pi"
			},
		})
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error()}, nil
		}
		return chatDeliveryReply{OK: true, MessageID: res.SubmissionMessageID, Dispatched: res.DispatchedIDs}, nil

	case "set_pause":
		reason := delivery.PauseReason(a.Reason)
		if reason == "" {
			reason = delivery.PauseStopped
		}
		err := t.mgr.SetPause(ctx, t.sessID, delivery.PauseEntry{
			Reason:     reason,
			Sequence:   1,
			UsageLimit: a.UsageLimit,
		})
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error()}, nil
		}
		return chatDeliveryReply{OK: true}, nil

	case "resume_queue":
		if err := t.mgr.ResumeQueue(ctx, t.sessID, t.epoch, 100); err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error()}, nil
		}
		return chatDeliveryReply{OK: true}, nil

	case "recover_crash":
		rep, err := t.mgr.RecoverOnRestart(ctx, t.sessID, t.epoch, 1, nil, nil)
		if err != nil {
			return chatDeliveryReply{OK: false, Error: err.Error()}, nil
		}
		return chatDeliveryReply{
			OK:          true,
			ReturnedIDs: rep.ReturnedQueueIDs,
			UnknownIDs:  rep.UnknownSubmissionIDs,
		}, nil

	case "advance_clock":
		t.clock.Advance(90 * time.Second)
		return chatDeliveryReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown chat_delivery op %q", a.Op)
	}
}

func (t *chatDeliveryTarget) firstWaitingCard(ctx context.Context) (delivery.QueueCard, bool) {
	return t.queryFirstCard(ctx, "waiting")
}

func (t *chatDeliveryTarget) firstEditableCard(ctx context.Context) (delivery.QueueCard, bool) {
	if c, ok := t.queryFirstCard(ctx, "editing"); ok {
		return c, true
	}
	return t.queryFirstCard(ctx, "waiting")
}

func (t *chatDeliveryTarget) queryFirstCard(ctx context.Context, state string) (delivery.QueueCard, bool) {
	var c delivery.QueueCard
	var mode string
	err := t.db.QueryRowContext(ctx, `
		SELECT session_id, epoch, message_id, position, state, delivery_mode,
		       COALESCE(hold_reason, ''), COALESCE(target_agent, ''), options_json, payload_json
		FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND state = ?
		ORDER BY position ASC, message_id ASC LIMIT 1`,
		t.sessID, t.epoch, state,
	).Scan(&c.SessionID, &c.Epoch, &c.MessageID, &c.Position, &c.State, &mode,
		&c.HoldReason, &c.TargetAgent, &c.OptionsJSON, &c.PayloadJSON)
	if err != nil {
		return delivery.QueueCard{}, false
	}
	c.DeliveryMode = delivery.Mode(mode)
	return c, true
}

func (t *chatDeliveryTarget) Observe(ctx context.Context) (any, error) {
	var activeTurn, permRaw, pauseRaw string
	if err := t.db.QueryRowContext(ctx, `
		SELECT active_turn_item_id, permission_mode, queue_pause_json
		FROM chat_state WHERE session_id = ?`, t.sessID,
	).Scan(&activeTurn, &permRaw, &pauseRaw); err != nil {
		return nil, err
	}
	var ps delivery.PauseState
	_ = json.Unmarshal([]byte(pauseRaw), &ps)

	var leaseCount int
	_ = t.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chat_edit_leases
		WHERE session_id = ? AND epoch = ? AND expires_at > ?`,
		t.sessID, t.epoch, journal.FormatTime(t.clock.Now()),
	).Scan(&leaseCount)

	waitingIDs := queryIDs(ctx, t.db, `
		SELECT message_id FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND state = 'waiting'
		ORDER BY position ASC, message_id ASC`, t.sessID, t.epoch)
	editingIDs := queryIDs(ctx, t.db, `
		SELECT message_id FROM chat_queue_cards
		WHERE session_id = ? AND epoch = ? AND state = 'editing'
		ORDER BY position ASC, message_id ASC`, t.sessID, t.epoch)
	pendingSubs := queryIDs(ctx, t.db, `
		SELECT message_id FROM chat_submissions
		WHERE session_id = ? AND epoch = ? AND current = 1 AND dispatch_state = 'pending'
		ORDER BY message_id ASC`, t.sessID, t.epoch)
	unknownSubs := queryIDs(ctx, t.db, `
		SELECT message_id FROM chat_submissions
		WHERE session_id = ? AND epoch = ? AND current = 1 AND dispatch_state = 'unknown'
		ORDER BY message_id ASC`, t.sessID, t.epoch)
	rev, _ := t.mgr.QueueRevision(ctx, t.sessID, t.epoch)

	return chatDeliverySnap{
		ActiveTurn:     activeTurn,
		PermMode:       permRaw,
		Paused:         ps.IsPaused(),
		HasActiveLease: leaseCount > 0,
		WaitingIDs:     waitingIDs,
		EditingIDs:     editingIDs,
		PendingSubIDs:  pendingSubs,
		UnknownSubIDs:  unknownSubs,
		QueueRevision:  rev,
	}, nil
}

func queryIDs(ctx context.Context, db *sql.DB, q string, args ...any) []string {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return []string{}
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

func (t *chatDeliveryTarget) Close() error {
	var err error
	if t.db != nil {
		err = t.db.Close()
		t.db = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return err
}
