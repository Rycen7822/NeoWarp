package control

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
)

const (
	// DefaultKeepaliveInterval is the 15s keepalive interval for blocking Check --wait calls.
	DefaultKeepaliveInterval = 15 * time.Second
	// DefaultInboxLimit bounds default Inbox/All message reads.
	DefaultInboxLimit = 50
)

// DeliveryMode controls whether Send queues behind busy workers or refuses immediately.
type DeliveryMode string

const (
	DeliveryQueue     DeliveryMode = "queue"
	DeliveryImmediate DeliveryMode = "immediate"
)

var (
	// ErrRunNotFound indicates the requested orchestration run does not exist.
	ErrRunNotFound = errors.New("bots/control: orchestration run not found")
	// ErrMessageNotFound indicates the referenced message or decision gate does not exist.
	ErrMessageNotFound = errors.New("bots/control: message not found")
	// ErrDeliveryNotFound indicates the referenced mailbox delivery does not exist.
	ErrDeliveryNotFound = errors.New("bots/control: delivery not found")
	// ErrDeliveryFenced indicates the delivery belongs to a superseded consumer generation.
	ErrDeliveryFenced = errors.New("bots/control: delivery fenced by newer generation")
	// ErrGateAlreadyResolved indicates a decision gate was already resolved.
	ErrGateAlreadyResolved = errors.New("bots/control: decision gate already resolved")
	// ErrWorkerNotImmediate indicates --delivery immediate refused a busy or non-ready worker.
	ErrWorkerNotImmediate = errors.New("bots/control: worker cannot accept immediate delivery")
	// ErrInvalidArgument indicates invalid orchestration command parameters.
	ErrInvalidArgument = errors.New("bots/control: invalid argument")
)

// Run mirrors a bot_orchestration_runs row.
type Run struct {
	ID                   string    `json:"id"`
	BotID                string    `json:"bot_id"`
	Objective            string    `json:"objective"`
	CoordinatorSessionID string    `json:"coordinator_session_id,omitempty"`
	ConsumerGeneration   int64     `json:"consumer_generation"`
	Status               string    `json:"status"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// Message mirrors a bot_orchestration_messages row.
type Message struct {
	Sequence    int64          `json:"sequence"`
	ID          string         `json:"id"`
	RunID       string         `json:"run_id"`
	FromHandle  string         `json:"from_handle"`
	ToHandle    string         `json:"to_handle"`
	Subject     string         `json:"subject"`
	Body        string         `json:"body,omitempty"`
	Type        string         `json:"type"`
	Priority    string         `json:"priority"`
	ThreadID    string         `json:"thread_id,omitempty"`
	Payload     map[string]any `json:"payload,omitempty"`
	Read        bool           `json:"read"`
	CreatedAt   time.Time      `json:"created_at"`
	DeliveredAt *time.Time     `json:"delivered_at,omitempty"`
}

// KeepaliveEvent is emitted periodically while Check(--wait) is blocked.
type KeepaliveEvent struct {
	Keepalive bool  `json:"_keepalive"`
	ElapsedMS int64 `json:"elapsed_ms"`
}

// SendRequest inserts one message into the FIFO orchestration mailbox.
type SendRequest struct {
	RunID             string
	FromHandle        string
	ToHandle          string
	Subject           string
	Body              string
	Type              string
	Priority          string
	ThreadID          string
	Payload           map[string]any
	Delivery          DeliveryMode
	CallerFingerprint string
	RequestID         string
}

// CheckRequest reads or waits on a mailbox handle.
type CheckRequest struct {
	RunID             string
	MailboxHandle     string
	Peek              bool
	All               bool
	Types             []string
	Wait              bool
	Timeout           time.Duration
	KeepaliveInterval time.Duration
	OnKeepalive       func(KeepaliveEvent)
	Limit             int
	CallerFingerprint string
	RequestID         string
}

// CheckResult returns the batch of messages and optional delivery receipt.
type CheckResult struct {
	DeliveryID         string    `json:"delivery_id,omitempty"`
	ConsumerGeneration int64     `json:"consumer_generation,omitempty"`
	Messages           []Message `json:"messages"`
	TimedOut           bool      `json:"timed_out,omitempty"`
}

// ReplyRequest replies to an existing orchestration message.
type ReplyRequest struct {
	MessageID         string
	FromHandle        string
	Body              string
	CallerFingerprint string
	RequestID         string
}

// AskRequest sends a question message into the mailbox.
type AskRequest struct {
	RunID             string
	FromHandle        string
	ToHandle          string
	Subject           string
	Question          string
	Priority          string
	CallerFingerprint string
	RequestID         string
}

// InboxFilter queries recent orchestration messages without consuming them.
type InboxFilter struct {
	RunID         string
	MailboxHandle string
	Limit         int
}

// DecisionGate represents a blocking decision gate stored as a decision_gate message.
type DecisionGate struct {
	ID         string    `json:"id"`
	RunID      string    `json:"run_id"`
	TaskID     string    `json:"task_id,omitempty"`
	FromHandle string    `json:"from_handle"`
	Question   string    `json:"question"`
	Options    []string  `json:"options,omitempty"`
	Status     string    `json:"status"`
	Resolution string    `json:"resolution,omitempty"`
	ResolvedBy string    `json:"resolved_by,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	ResolvedAt time.Time `json:"resolved_at,omitempty"`
}

// GateCreateRequest opens a decision gate on a run.
type GateCreateRequest struct {
	RunID             string
	TaskID            string
	FromHandle        string
	ToHandle          string
	Question          string
	Options           []string
	CallerFingerprint string
	RequestID         string
}

// GateResolveRequest resolves an open decision gate.
type GateResolveRequest struct {
	GateID            string
	Resolution        string
	ResolvedBy        string
	CallerFingerprint string
	RequestID         string
}

// GateListFilter filters listed decision gates.
type GateListFilter struct {
	RunID  string
	TaskID string
	Status string
}

// ItemLinker optionally links started workers to a Bot Work Item.
type ItemLinker interface {
	LinkWorker(ctx context.Context, itemUID, dispatchID string) error
}

// Orchestrator coordinates runs, FIFO mailboxes, decision gates, worktree
// workers, archives, and delegated worker approvals over SQLite.
type Orchestrator struct {
	db         *sql.DB
	nowFn      func() time.Time
	worktrees  WorktreeProvisioner
	controller WorkerProcessController
	policy     *policy.Engine
	itemLinker ItemLinker

	mu      sync.Mutex
	waiters map[string]map[chan struct{}]struct{}
}

// OrchestratorOption configures optional Orchestrator collaborators.
type OrchestratorOption func(*Orchestrator)

// WithWorktreeProvisioner wires a Git worktree provisioner (e.g. NewWorktreeAdapter).
func WithWorktreeProvisioner(p WorktreeProvisioner) OrchestratorOption {
	return func(o *Orchestrator) { o.worktrees = p }
}

// WithWorkerController wires an active worker process controller.
func WithWorkerController(c WorkerProcessController) OrchestratorOption {
	return func(o *Orchestrator) { o.controller = c }
}

// WithPolicyEngine wires the L0-L3 policy.Engine used for worker approvals.
func WithPolicyEngine(e *policy.Engine) OrchestratorOption {
	return func(o *Orchestrator) { o.policy = e }
}

// WithItemLinker wires optional work-item worker auto-linking on WorkerStart.
func WithItemLinker(l ItemLinker) OrchestratorOption {
	return func(o *Orchestrator) { o.itemLinker = l }
}

// NewOrchestrator creates an Orchestrator backed by db.
func NewOrchestrator(db *sql.DB, nowFn func() time.Time, opts ...OrchestratorOption) *Orchestrator {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	o := &Orchestrator{
		db:      db,
		nowFn:   nowFn,
		waiters: make(map[string]map[chan struct{}]struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return o
}

// RunCreate creates an active orchestration run.
func (o *Orchestrator) RunCreate(
	ctx context.Context,
	botID, objective, coordinatorSessionID, callerFP, requestID string,
) (Run, error) {
	if strings.TrimSpace(botID) == "" || strings.TrimSpace(objective) == "" {
		return Run{}, fmt.Errorf("%w: bot_id and objective are required", ErrInvalidArgument)
	}
	hash := PayloadDigest(map[string]string{
		"bot_id": botID, "objective": objective, "session": coordinatorSessionID,
	})
	run, _, err := RunIdempotent(ctx, o.db, o.nowFn, callerFP, requestID, "run-create", hash, func() (Run, error) {
		now := o.nowFn().UTC()
		ts := now.Format(tsFormat)
		id := newCtrlID("run")
		var sessArg any
		if strings.TrimSpace(coordinatorSessionID) != "" {
			sessArg = coordinatorSessionID
		}
		if _, err := o.db.ExecContext(ctx, `
			INSERT INTO bot_orchestration_runs (
				id, bot_id, objective, coordinator_session_id, consumer_generation, status, created_at, updated_at
			) VALUES (?, ?, ?, ?, 0, 'active', ?, ?)`,
			id, botID, strings.TrimSpace(objective), sessArg, ts, ts,
		); err != nil {
			return Run{}, err
		}
		return o.RunShow(ctx, id)
	})
	return run, err
}

// RunShow fetches one orchestration run by ID.
func (o *Orchestrator) RunShow(ctx context.Context, runID string) (Run, error) {
	r, err := scanRunRow(o.db.QueryRowContext(ctx, runSelectPrefix+` WHERE id = ?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrRunNotFound
	}
	return r, err
}

// RunList lists orchestration runs for botID (or all bots if botID is empty).
func (o *Orchestrator) RunList(ctx context.Context, botID string, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = DefaultInboxLimit
	}
	query := runSelectPrefix
	var args []any
	if strings.TrimSpace(botID) != "" {
		query += ` WHERE bot_id = ?`
		args = append(args, botID)
	}
	query += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := o.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRunRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AdvanceConsumerGeneration increments a run's consumer_generation and fences
// any outstanding deliveries from earlier generations.
func (o *Orchestrator) AdvanceConsumerGeneration(ctx context.Context, runID string) (int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE bot_orchestration_runs
		SET consumer_generation = consumer_generation + 1, updated_at = ?
		WHERE id = ?`, o.nowFn().UTC().Format(tsFormat), runID)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrRunNotFound
	}
	var gen int64
	if err := tx.QueryRowContext(ctx, `SELECT consumer_generation FROM bot_orchestration_runs WHERE id = ?`, runID).Scan(&gen); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE bot_orchestration_deliveries
		SET status = 'fenced'
		WHERE run_id = ? AND status = 'outstanding' AND consumer_generation < ?`, runID, gen); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return gen, nil
}

// Send inserts a FIFO mailbox message (honoring DeliveryImmediate refusal on
// busy/non-ready workers) and wakes matching Check --wait listeners.
func (o *Orchestrator) Send(ctx context.Context, req SendRequest) (Message, error) {
	if strings.TrimSpace(req.RunID) == "" || strings.TrimSpace(req.ToHandle) == "" || strings.TrimSpace(req.Subject) == "" {
		return Message{}, fmt.Errorf("%w: run_id, to_handle, and subject are required", ErrInvalidArgument)
	}
	msgType := strings.TrimSpace(req.Type)
	if msgType == "" {
		msgType = "status"
	}
	if !isValidMessageType(msgType) {
		return Message{}, fmt.Errorf("%w: invalid message type %q", ErrInvalidArgument, msgType)
	}
	prio := strings.TrimSpace(req.Priority)
	if prio == "" {
		prio = "normal"
	}
	if !isValidPriority(prio) {
		return Message{}, fmt.Errorf("%w: invalid priority %q", ErrInvalidArgument, prio)
	}
	delivery := req.Delivery
	if delivery == "" {
		delivery = DeliveryQueue
	}
	if delivery != DeliveryQueue && delivery != DeliveryImmediate {
		return Message{}, fmt.Errorf("%w: invalid delivery mode %q", ErrInvalidArgument, delivery)
	}
	fromHandle := strings.TrimSpace(req.FromHandle)
	if fromHandle == "" {
		fromHandle = "coordinator"
	}

	hash := PayloadDigest(map[string]any{
		"run": req.RunID, "from": fromHandle, "to": req.ToHandle, "subject": req.Subject,
		"body": req.Body, "type": msgType, "priority": prio, "thread": req.ThreadID,
		"payload": req.Payload, "delivery": delivery,
	})
	msg, replayed, err := RunIdempotent(ctx, o.db, o.nowFn, req.CallerFingerprint, req.RequestID, "send", hash, func() (Message, error) {
		if delivery == DeliveryImmediate && strings.HasPrefix(req.ToHandle, DispatchHandlePrefix) {
			dispID := strings.TrimPrefix(req.ToHandle, DispatchHandlePrefix)
			disp, derr := o.WorkerShow(ctx, dispID)
			if derr != nil {
				return Message{}, derr
			}
			if disp.State != WorkerStateReady {
				return Message{}, fmt.Errorf("%w: dispatch:%s state=%s", ErrWorkerNotImmediate, dispID, disp.State)
			}
			if o.controller != nil && o.controller.IsBusy(dispID) {
				return Message{}, fmt.Errorf("%w: dispatch:%s is busy", ErrWorkerNotImmediate, dispID)
			}
		}

		now := o.nowFn().UTC()
		ts := now.Format(tsFormat)
		id := newCtrlID("msg")
		payloadJSON := "{}"
		if len(req.Payload) > 0 {
			raw, merr := json.Marshal(req.Payload)
			if merr != nil {
				return Message{}, merr
			}
			payloadJSON = string(raw)
		}
		var threadArg any
		if strings.TrimSpace(req.ThreadID) != "" {
			threadArg = strings.TrimSpace(req.ThreadID)
		}
		if _, err := o.db.ExecContext(ctx, `
			INSERT INTO bot_orchestration_messages (
				id, run_id, from_handle, to_handle, subject, body, type, priority,
				thread_id, payload_json, read, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
			id, req.RunID, fromHandle, req.ToHandle, strings.TrimSpace(req.Subject),
			req.Body, msgType, prio, threadArg, payloadJSON, ts,
		); err != nil {
			return Message{}, err
		}
		return o.getMessageByID(ctx, id)
	})
	if err != nil {
		return Message{}, err
	}
	if !replayed {
		o.notifyMailbox(req.ToHandle)
	}
	return msg, nil
}

// Check reads or consumes FIFO mailbox messages. With Wait=true, it blocks
// until a message matching Types arrives or Timeout expires, emitting periodic
// keepalive callbacks every KeepaliveInterval (default 15s).
func (o *Orchestrator) Check(ctx context.Context, req CheckRequest) (CheckResult, error) {
	handle := strings.TrimSpace(req.MailboxHandle)
	if handle == "" && strings.TrimSpace(req.RunID) != "" {
		handle = "run:" + strings.TrimSpace(req.RunID)
	}
	if handle == "" {
		return CheckResult{}, fmt.Errorf("%w: mailbox handle or run_id is required", ErrInvalidArgument)
	}

	if req.All {
		msgs, err := o.queryMessages(ctx, handle, false, req.Types, req.Limit)
		return CheckResult{Messages: msgs}, err
	}

	if req.Wait {
		if err := o.waitForMailbox(ctx, handle, req); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return CheckResult{Messages: []Message{}, TimedOut: true}, nil
			}
			return CheckResult{}, err
		}
	}

	if req.Peek {
		msgs, err := o.queryMessages(ctx, handle, true, req.Types, req.Limit)
		return CheckResult{Messages: msgs}, err
	}

	hash := PayloadDigest(map[string]any{"handle": handle, "run": req.RunID})
	res, _, err := RunIdempotent(ctx, o.db, o.nowFn, req.CallerFingerprint, req.RequestID, "check", hash, func() (CheckResult, error) {
		return o.consumeMailboxFIFO(ctx, handle, req.RunID)
	})
	return res, err
}

// Ack acknowledges a delivery ID idempotently, refusing fenced deliveries.
func (o *Orchestrator) Ack(ctx context.Context, deliveryID string) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	var status string
	err := o.db.QueryRowContext(ctx, `
		SELECT status FROM bot_orchestration_deliveries WHERE id = ?`, deliveryID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeliveryNotFound
	}
	if err != nil {
		return err
	}
	if status == "fenced" {
		return ErrDeliveryFenced
	}
	if status == "acknowledged" {
		return nil
	}
	res, err := o.db.ExecContext(ctx, `
		UPDATE bot_orchestration_deliveries
		SET status = 'acknowledged', acknowledged_at = ?
		WHERE id = ? AND status = 'outstanding'`,
		o.nowFn().UTC().Format(tsFormat), deliveryID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var curStatus string
		if qerr := o.db.QueryRowContext(ctx, `
			SELECT status FROM bot_orchestration_deliveries WHERE id = ?`, deliveryID).Scan(&curStatus); qerr != nil {
			if errors.Is(qerr, sql.ErrNoRows) {
				return ErrDeliveryNotFound
			}
			return qerr
		}
		if curStatus == "acknowledged" {
			return nil
		}
		return ErrDeliveryFenced
	}
	return nil
}

// Reply sends a threaded reply back to the sender of req.MessageID.
func (o *Orchestrator) Reply(ctx context.Context, req ReplyRequest) (Message, error) {
	if strings.TrimSpace(req.MessageID) == "" || strings.TrimSpace(req.Body) == "" {
		return Message{}, fmt.Errorf("%w: message_id and body are required", ErrInvalidArgument)
	}
	orig, err := o.getMessageByID(ctx, req.MessageID)
	if err != nil {
		return Message{}, err
	}
	threadID := orig.ThreadID
	if threadID == "" {
		threadID = orig.ID
	}
	subject := orig.Subject
	if !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = "Re: " + subject
	}
	return o.Send(ctx, SendRequest{
		RunID:             orig.RunID,
		FromHandle:        req.FromHandle,
		ToHandle:          orig.FromHandle,
		Subject:           subject,
		Body:              req.Body,
		Type:              "status",
		Priority:          orig.Priority,
		ThreadID:          threadID,
		Payload:           map[string]any{"in_reply_to": orig.ID},
		CallerFingerprint: req.CallerFingerprint,
		RequestID:         req.RequestID,
	})
}

// Ask sends a question message to ToHandle.
func (o *Orchestrator) Ask(ctx context.Context, req AskRequest) (Message, error) {
	subject := strings.TrimSpace(req.Subject)
	if subject == "" {
		subject = "Question"
	}
	return o.Send(ctx, SendRequest{
		RunID:             req.RunID,
		FromHandle:        req.FromHandle,
		ToHandle:          req.ToHandle,
		Subject:           subject,
		Body:              req.Question,
		Type:              "question",
		Priority:          req.Priority,
		CallerFingerprint: req.CallerFingerprint,
		RequestID:         req.RequestID,
	})
}

// Inbox returns messages across a run or for a specific mailbox without marking read.
func (o *Orchestrator) Inbox(ctx context.Context, f InboxFilter) ([]Message, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = DefaultInboxLimit
	}
	var where []string
	var args []any
	if strings.TrimSpace(f.RunID) != "" {
		where = append(where, "run_id = ?")
		args = append(args, strings.TrimSpace(f.RunID))
	}
	if strings.TrimSpace(f.MailboxHandle) != "" {
		where = append(where, "to_handle = ?")
		args = append(args, strings.TrimSpace(f.MailboxHandle))
	}
	query := msgSelectPrefix
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY sequence ASC LIMIT ?"
	args = append(args, limit)
	return o.scanMessages(ctx, query, args...)
}

// GateCreate opens a blocking decision gate backed by bot_orchestration_messages.
func (o *Orchestrator) GateCreate(ctx context.Context, req GateCreateRequest) (DecisionGate, error) {
	if strings.TrimSpace(req.RunID) == "" || strings.TrimSpace(req.Question) == "" {
		return DecisionGate{}, fmt.Errorf("%w: run_id and question are required", ErrInvalidArgument)
	}
	toHandle := strings.TrimSpace(req.ToHandle)
	if toHandle == "" {
		toHandle = "run:" + strings.TrimSpace(req.RunID)
	}
	payload := map[string]any{
		"gate_status": "open",
		"task_id":     strings.TrimSpace(req.TaskID),
		"question":    strings.TrimSpace(req.Question),
		"options":     req.Options,
	}
	msg, err := o.Send(ctx, SendRequest{
		RunID:             req.RunID,
		FromHandle:        req.FromHandle,
		ToHandle:          toHandle,
		Subject:           "Decision gate: " + strings.TrimSpace(req.Question),
		Body:              strings.TrimSpace(req.Question),
		Type:              "decision_gate",
		Priority:          "high",
		Payload:           payload,
		CallerFingerprint: req.CallerFingerprint,
		RequestID:         req.RequestID,
	})
	if err != nil {
		return DecisionGate{}, err
	}
	return messageToGate(msg), nil
}

// GateResolve resolves an open decision gate atomically.
func (o *Orchestrator) GateResolve(ctx context.Context, req GateResolveRequest) (DecisionGate, error) {
	if strings.TrimSpace(req.GateID) == "" || strings.TrimSpace(req.Resolution) == "" {
		return DecisionGate{}, fmt.Errorf("%w: gate_id and resolution are required", ErrInvalidArgument)
	}
	hash := PayloadDigest(map[string]string{
		"gate_id": req.GateID, "resolution": req.Resolution, "by": req.ResolvedBy,
	})
	gate, _, err := RunIdempotent(ctx, o.db, o.nowFn, req.CallerFingerprint, req.RequestID, "gate-resolve", hash, func() (DecisionGate, error) {
		o.mu.Lock()
		defer o.mu.Unlock()

		msg, err := o.getMessageByID(ctx, req.GateID)
		if err != nil {
			return DecisionGate{}, err
		}
		if msg.Type != "decision_gate" {
			return DecisionGate{}, ErrMessageNotFound
		}
		g := messageToGate(msg)
		if g.Status != "open" {
			return DecisionGate{}, ErrGateAlreadyResolved
		}
		now := o.nowFn().UTC()
		if msg.Payload == nil {
			msg.Payload = map[string]any{}
		}
		msg.Payload["gate_status"] = "resolved"
		msg.Payload["resolution"] = strings.TrimSpace(req.Resolution)
		msg.Payload["resolved_by"] = strings.TrimSpace(req.ResolvedBy)
		msg.Payload["resolved_at"] = now.Format(tsFormat)
		raw, err := json.Marshal(msg.Payload)
		if err != nil {
			return DecisionGate{}, err
		}
		if _, err := o.db.ExecContext(ctx, `
			UPDATE bot_orchestration_messages SET payload_json = ?, read = 1 WHERE id = ?`,
			string(raw), msg.ID,
		); err != nil {
			return DecisionGate{}, err
		}
		msg.Read = true
		return messageToGate(msg), nil
	})
	return gate, err
}

// GateList lists decision gates matching f.
func (o *Orchestrator) GateList(ctx context.Context, f GateListFilter) ([]DecisionGate, error) {
	query := msgSelectPrefix + ` WHERE type = 'decision_gate'`
	var args []any
	if strings.TrimSpace(f.RunID) != "" {
		query += ` AND run_id = ?`
		args = append(args, strings.TrimSpace(f.RunID))
	}
	query += ` ORDER BY sequence ASC`
	msgs, err := o.scanMessages(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var out []DecisionGate
	for _, m := range msgs {
		g := messageToGate(m)
		if f.TaskID != "" && g.TaskID != f.TaskID {
			continue
		}
		if f.Status != "" && !strings.EqualFold(g.Status, f.Status) {
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

func (o *Orchestrator) waitForMailbox(ctx context.Context, handle string, req CheckRequest) error {
	waitCtx := ctx
	var cancel context.CancelFunc
	if req.Timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	ch := o.subscribeMailbox(handle)
	defer o.unsubscribeMailbox(handle, ch)

	started := o.nowFn()
	interval := req.KeepaliveInterval
	if interval <= 0 {
		interval = DefaultKeepaliveInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		matched, err := o.hasMatchingUnread(waitCtx, handle, req.Types)
		if err != nil {
			return err
		}
		if matched {
			return nil
		}
		select {
		case <-ch:
		case <-ticker.C:
			if req.OnKeepalive != nil {
				req.OnKeepalive(KeepaliveEvent{
					Keepalive: true,
					ElapsedMS: o.nowFn().Sub(started).Milliseconds(),
				})
			}
		case <-waitCtx.Done():
			if ctx.Err() == nil {
				if matched, merr := o.hasMatchingUnread(ctx, handle, req.Types); merr == nil && matched {
					return nil
				}
			}
			return waitCtx.Err()
		}
	}
}

func (o *Orchestrator) consumeMailboxFIFO(ctx context.Context, handle, runID string) (CheckResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return CheckResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, msgSelectPrefix+`
		WHERE to_handle = ? AND read = 0
		ORDER BY sequence ASC`, handle)
	if err != nil {
		return CheckResult{}, err
	}
	var msgs []Message
	for rows.Next() {
		m, serr := scanMessageRow(rows)
		if serr != nil {
			_ = rows.Close()
			return CheckResult{}, serr
		}
		msgs = append(msgs, m)
	}
	if err := rows.Close(); err != nil {
		return CheckResult{}, err
	}
	if len(msgs) == 0 {
		return CheckResult{Messages: []Message{}}, nil
	}

	effRunID := strings.TrimSpace(runID)
	if effRunID == "" {
		effRunID = msgs[0].RunID
	}
	var gen int64
	_ = tx.QueryRowContext(ctx, `SELECT consumer_generation FROM bot_orchestration_runs WHERE id = ?`, effRunID).Scan(&gen)

	now := o.nowFn().UTC()
	ts := now.Format(tsFormat)
	ids := make([]string, len(msgs))
	placeholders := make([]string, len(msgs))
	args := make([]any, 0, len(msgs)+1)
	args = append(args, ts)
	for i, m := range msgs {
		ids[i] = m.ID
		placeholders[i] = "?"
		args = append(args, m.ID)
		msgs[i].Read = true
		t := now
		msgs[i].DeliveredAt = &t
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
		UPDATE bot_orchestration_messages
		SET read = 1, delivered_at = ?
		WHERE id IN (%s)`, strings.Join(placeholders, ",")), args...); err != nil {
		return CheckResult{}, err
	}

	delID := newCtrlID("del")
	idsJSON, _ := json.Marshal(ids)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO bot_orchestration_deliveries (
			id, run_id, mailbox_handle, consumer_generation, message_ids_json,
			status, created_at
		) VALUES (?, ?, ?, ?, ?, 'outstanding', ?)`,
		delID, effRunID, handle, gen, string(idsJSON), ts,
	); err != nil {
		return CheckResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return CheckResult{}, err
	}
	return CheckResult{
		DeliveryID:         delID,
		ConsumerGeneration: gen,
		Messages:           msgs,
	}, nil
}

func (o *Orchestrator) hasMatchingUnread(ctx context.Context, handle string, types []string) (bool, error) {
	msgs, err := o.queryMessages(ctx, handle, true, types, 1)
	return len(msgs) > 0, err
}

func (o *Orchestrator) queryMessages(
	ctx context.Context,
	handle string,
	unreadOnly bool,
	types []string,
	limit int,
) ([]Message, error) {
	if limit <= 0 {
		limit = DefaultInboxLimit
	}
	where := []string{"to_handle = ?"}
	args := []any{handle}
	if unreadOnly {
		where = append(where, "read = 0")
	}
	if len(types) > 0 {
		ph := make([]string, len(types))
		for i, t := range types {
			ph[i] = "?"
			args = append(args, strings.TrimSpace(t))
		}
		where = append(where, fmt.Sprintf("type IN (%s)", strings.Join(ph, ",")))
	}
	query := msgSelectPrefix + " WHERE " + strings.Join(where, " AND ") + " ORDER BY sequence ASC LIMIT ?"
	args = append(args, limit)
	return o.scanMessages(ctx, query, args...)
}

func (o *Orchestrator) getMessageByID(ctx context.Context, id string) (Message, error) {
	msgs, err := o.scanMessages(ctx, msgSelectPrefix+` WHERE id = ?`, id)
	if err != nil {
		return Message{}, err
	}
	if len(msgs) == 0 {
		return Message{}, ErrMessageNotFound
	}
	return msgs[0], nil
}

func (o *Orchestrator) scanMessages(ctx context.Context, query string, args ...any) ([]Message, error) {
	rows, err := o.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		m, err := scanMessageRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (o *Orchestrator) subscribeMailbox(handle string) chan struct{} {
	ch := make(chan struct{}, 1)
	o.mu.Lock()
	set := o.waiters[handle]
	if set == nil {
		set = make(map[chan struct{}]struct{})
		o.waiters[handle] = set
	}
	set[ch] = struct{}{}
	o.mu.Unlock()
	return ch
}

func (o *Orchestrator) unsubscribeMailbox(handle string, ch chan struct{}) {
	o.mu.Lock()
	if set := o.waiters[handle]; set != nil {
		delete(set, ch)
		if len(set) == 0 {
			delete(o.waiters, handle)
		}
	}
	o.mu.Unlock()
}

func (o *Orchestrator) notifyMailbox(handle string) {
	o.mu.Lock()
	for ch := range o.waiters[handle] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	o.mu.Unlock()
}

const (
	runSelectPrefix = `
		SELECT id, bot_id, objective, coordinator_session_id, consumer_generation, status, created_at, updated_at
		FROM bot_orchestration_runs`
	msgSelectPrefix = `
		SELECT sequence, id, run_id, from_handle, to_handle, subject, body, type,
		       priority, thread_id, payload_json, read, created_at, delivered_at
		FROM bot_orchestration_messages`
)

type rowScan interface {
	Scan(dest ...any) error
}

func scanRunRow(sc rowScan) (Run, error) {
	var r Run
	var sess sql.NullString
	var createdRaw, updatedRaw string
	if err := sc.Scan(
		&r.ID, &r.BotID, &r.Objective, &sess, &r.ConsumerGeneration, &r.Status, &createdRaw, &updatedRaw,
	); err != nil {
		return Run{}, err
	}
	r.CoordinatorSessionID = sess.String
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	r.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	return r, nil
}

func scanMessageRow(sc rowScan) (Message, error) {
	var m Message
	var threadID, delRaw sql.NullString
	var payloadRaw, createdRaw string
	var readInt int
	if err := sc.Scan(
		&m.Sequence, &m.ID, &m.RunID, &m.FromHandle, &m.ToHandle, &m.Subject,
		&m.Body, &m.Type, &m.Priority, &threadID, &payloadRaw, &readInt,
		&createdRaw, &delRaw,
	); err != nil {
		return Message{}, err
	}
	m.ThreadID = threadID.String
	m.Read = readInt == 1
	if strings.TrimSpace(payloadRaw) != "" && payloadRaw != "{}" {
		_ = json.Unmarshal([]byte(payloadRaw), &m.Payload)
	}
	m.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	if delRaw.Valid && delRaw.String != "" {
		if t, perr := time.Parse(time.RFC3339Nano, delRaw.String); perr == nil {
			m.DeliveredAt = &t
		}
	}
	return m, nil
}

func messageToGate(m Message) DecisionGate {
	g := DecisionGate{
		ID:         m.ID,
		RunID:      m.RunID,
		FromHandle: m.FromHandle,
		Question:   m.Body,
		Status:     "open",
		CreatedAt:  m.CreatedAt,
	}
	if m.Payload != nil {
		if st, ok := m.Payload["gate_status"].(string); ok && st != "" {
			g.Status = st
		}
		if tid, ok := m.Payload["task_id"].(string); ok {
			g.TaskID = tid
		}
		if q, ok := m.Payload["question"].(string); ok && q != "" {
			g.Question = q
		}
		if res, ok := m.Payload["resolution"].(string); ok {
			g.Resolution = res
		}
		if by, ok := m.Payload["resolved_by"].(string); ok {
			g.ResolvedBy = by
		}
		if at, ok := m.Payload["resolved_at"].(string); ok && at != "" {
			g.ResolvedAt, _ = time.Parse(time.RFC3339Nano, at)
		}
		if rawOpts, ok := m.Payload["options"].([]any); ok {
			for _, v := range rawOpts {
				if s, ok := v.(string); ok {
					g.Options = append(g.Options, s)
				}
			}
		} else if strOpts, ok := m.Payload["options"].([]string); ok {
			g.Options = append([]string(nil), strOpts...)
		}
	}
	return g
}

func isValidMessageType(t string) bool {
	switch t {
	case "status", "dispatch", "worker_done", "merge_ready",
		"escalation", "handoff", "decision_gate", "question", "heartbeat":
		return true
	default:
		return false
	}
}

func isValidPriority(p string) bool {
	return p == "normal" || p == "high" || p == "urgent"
}

func newCtrlID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}
