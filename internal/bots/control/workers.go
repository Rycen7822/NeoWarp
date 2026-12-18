package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/scheduler/worktree"
)

const (
	// DispatchHandlePrefix prefixes unified worker handles ("dispatch:<id>").
	DispatchHandlePrefix = "dispatch:"
	// DefaultAutoReleaseDelay schedules worker terminal release 2m after settlement.
	DefaultAutoReleaseDelay = 2 * time.Minute
	// DefaultWorkerReadLimit caps bytes returned by one WorkerRead call.
	DefaultWorkerReadLimit = 32768
)

// WorkerState enumerates bot_worker_dispatches lifecycle states.
type WorkerState string

const (
	WorkerStateStarting     WorkerState = "starting"
	WorkerStateReady        WorkerState = "ready"
	WorkerStateStartUnknown WorkerState = "start_unknown"
	WorkerStateFailed       WorkerState = "failed"
	WorkerStateSucceeded    WorkerState = "succeeded"
	WorkerStateStopping     WorkerState = "stopping"
	WorkerStateStopUnknown  WorkerState = "stop_unknown"
	WorkerStateStopped      WorkerState = "stopped"
	WorkerStateAbandoned    WorkerState = "abandoned"
)

// ArchiveKind enumerates bot_worker_archives snapshot kinds.
type ArchiveKind string

const (
	ArchiveTranscriptPin     ArchiveKind = "transcript_pin"
	ArchiveTerminalTail      ArchiveKind = "terminal_tail"
	ArchiveStructuredJournal ArchiveKind = "structured_journal"
)

var (
	// ErrWorkerNotFound indicates the requested dispatch_id does not exist.
	ErrWorkerNotFound = errors.New("bots/control: worker dispatch not found")
	// ErrWorkerAlreadySettled indicates the worker dispatch is already settled or terminal.
	ErrWorkerAlreadySettled = errors.New("bots/control: worker already settled")
	// ErrWorkerNotSettled indicates WorkerRelease was called before worker settlement.
	ErrWorkerNotSettled = errors.New("bots/control: worker is not yet settled")
	// ErrWorkerOutputUnavailable indicates neither live output nor archive exists.
	ErrWorkerOutputUnavailable = errors.New("bots/control: worker output unavailable")
)

// WorktreeSpec requests a headless isolated worktree (activate=false guaranteed).
type WorktreeSpec struct {
	GoalID   string
	TaskID   string
	BaseRef  string
	Branch   string
	Activate bool
}

// WorktreeInfo summarizes a provisioned worktree.
type WorktreeInfo struct {
	ID     string
	Path   string
	Branch string
}

// WorktreeProvisioner creates isolated Git worktrees without stealing UI focus.
type WorktreeProvisioner interface {
	CreateBackground(ctx context.Context, spec WorktreeSpec) (WorktreeInfo, error)
}

type worktreeManagerAdapter struct {
	mgr *worktree.Manager
}

// NewWorktreeAdapter wraps NeoWarp's scheduler worktree.Manager as a non-focusing
// WorktreeProvisioner (enforcing Activate == false).
func NewWorktreeAdapter(mgr *worktree.Manager) WorktreeProvisioner {
	if mgr == nil {
		return nil
	}
	return &worktreeManagerAdapter{mgr: mgr}
}

func (a *worktreeManagerAdapter) CreateBackground(ctx context.Context, spec WorktreeSpec) (WorktreeInfo, error) {
	if spec.Activate {
		return WorktreeInfo{}, fmt.Errorf("%w: worker worktree creation must remain non-focusing (activate=false)", ErrInvalidArgument)
	}
	wt, err := a.mgr.Create(ctx, worktree.CreateRequest{
		GoalID:  spec.GoalID,
		TaskID:  spec.TaskID,
		BaseRef: spec.BaseRef,
		Branch:  spec.Branch,
	})
	if err != nil {
		return WorktreeInfo{}, err
	}
	return WorktreeInfo{ID: wt.ID, Path: wt.Path, Branch: wt.Branch}, nil
}

// WorkerProcessController bridges live worker runtime control and output reading.
type WorkerProcessController interface {
	Start(ctx context.Context, dispatch WorkerDispatch, spec string) error
	Stop(ctx context.Context, dispatchID string) error
	Release(ctx context.Context, dispatchID string) error
	ReadOutput(ctx context.Context, dispatchID, source string) (ArchiveKind, string, error)
	IsBusy(dispatchID string) bool
}

// WorkerDispatch mirrors a bot_worker_dispatches row with unified handle.
type WorkerDispatch struct {
	DispatchID    string         `json:"dispatch_id"`
	Handle        string         `json:"handle"`
	RunID         string         `json:"run_id"`
	BotID         string         `json:"bot_id"`
	ItemUID       string         `json:"item_uid,omitempty"`
	ChatSessionID string         `json:"chat_session_id,omitempty"`
	WorktreeID    string         `json:"worktree_id,omitempty"`
	WorktreePath  string         `json:"worktree_path,omitempty"`
	Agent         string         `json:"agent"`
	State         WorkerState    `json:"state"`
	AutoReleaseAt *time.Time     `json:"auto_release_at,omitempty"`
	KeepOpen      bool           `json:"keep_open"`
	StartOptions  map[string]any `json:"start_options,omitempty"`
	LastError     string         `json:"last_error,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
}

// WorkerStartRequest spawns a supervised worker dispatch.
type WorkerStartRequest struct {
	RunID             string
	BotID             string
	ItemUID           string
	ChatSessionID     string
	Agent             string
	Spec              string
	WorktreeID        string
	CreateWorktree    bool
	BaseBranch        string
	Branch            string
	KeepOpen          bool
	StartOptions      map[string]any
	CallerFingerprint string
	RequestID         string
}

// WorkerListFilter scopes WorkerList queries.
type WorkerListFilter struct {
	BotID  string
	RunID  string
	States []WorkerState
}

// WorkerDoneRequest settles an active worker dispatch with a required outcome and report.
type WorkerDoneRequest struct {
	DispatchID        string
	FromHandle        string
	Outcome           string
	Subject           string
	Body              string
	FilesModified     []string
	ReportPath        string
	ArchiveKind       ArchiveKind
	ArchiveContent    string
	CallerFingerprint string
	RequestID         string
}

// WorkerSettlement summarizes an atomic worker_done settlement.
type WorkerSettlement struct {
	Dispatch      WorkerDispatch `json:"dispatch"`
	Message       Message        `json:"message"`
	AutoReleaseAt *time.Time     `json:"auto_release_at,omitempty"`
}

// FailedTurnRequest settles a failed provider turn atomically without duplicate escalation.
type FailedTurnRequest struct {
	DispatchID  string
	TurnKey     string
	FromHandle  string
	FailureKind string
	ErrorDetail string
}

// TurnFailureSettlementResult summarizes SettleFailedWorkerTurn outcome.
type TurnFailureSettlementResult struct {
	Action    string          `json:"action"`
	MessageID string          `json:"message_id,omitempty"`
	Dispatch  *WorkerDispatch `json:"dispatch,omitempty"`
}

// WorkerReadRequest reads bounded live or archived output for a worker dispatch.
type WorkerReadRequest struct {
	DispatchID string
	Source     string
	Cursor     int
	Limit      int
}

// WorkerReadResult returns bounded worker output (working even after auto-release).
type WorkerReadResult struct {
	DispatchID string      `json:"dispatch_id"`
	Source     string      `json:"source"`
	Kind       ArchiveKind `json:"kind"`
	Archived   bool        `json:"archived"`
	Content    string      `json:"content"`
	NextCursor int         `json:"next_cursor"`
	EOF        bool        `json:"eof"`
}

// ReleaseResult summarizes WorkerRelease outcome.
type ReleaseResult struct {
	DispatchID string `json:"dispatch_id"`
	Status     string `json:"status"`
	Archived   bool   `json:"archived"`
}

// WorkerStart creates a run (if absent), optionally provisions an isolated
// background worktree (`activate=false`), records bot_worker_dispatches, and
// auto-links the worker to ItemUID when provided.
func (o *Orchestrator) WorkerStart(ctx context.Context, req WorkerStartRequest) (WorkerDispatch, error) {
	if strings.TrimSpace(req.BotID) == "" || strings.TrimSpace(req.Agent) == "" || strings.TrimSpace(req.Spec) == "" {
		return WorkerDispatch{}, fmt.Errorf("%w: bot_id, agent, and spec are required", ErrInvalidArgument)
	}
	hash := PayloadDigest(map[string]any{
		"run": req.RunID, "bot": req.BotID, "item": req.ItemUID, "agent": req.Agent,
		"spec": req.Spec, "wt": req.WorktreeID, "create_wt": req.CreateWorktree,
		"keep_open": req.KeepOpen, "opts": req.StartOptions,
	})
	disp, _, err := RunIdempotent(ctx, o.db, o.nowFn, req.CallerFingerprint, req.RequestID, "worker-start", hash, func() (WorkerDispatch, error) {
		runID := strings.TrimSpace(req.RunID)
		if runID == "" {
			r, rerr := o.RunCreate(ctx, req.BotID, firstLineSummary(req.Spec), req.ChatSessionID, "", "")
			if rerr != nil {
				return WorkerDispatch{}, rerr
			}
			runID = r.ID
		} else {
			r, rerr := o.RunShow(ctx, runID)
			if rerr != nil {
				return WorkerDispatch{}, rerr
			}
			if r.BotID != req.BotID {
				return WorkerDispatch{}, fmt.Errorf("%w: run %s belongs to %s, not %s", ErrWorkerNotOwnedByBot, runID, r.BotID, req.BotID)
			}
		}

		dispID := newCtrlID("wrk")
		wtID := strings.TrimSpace(req.WorktreeID)
		opts := cloneAnyMap(req.StartOptions)
		if req.CreateWorktree {
			if o.worktrees == nil {
				return WorkerDispatch{}, fmt.Errorf("%w: worktree provisioner not configured", ErrInvalidArgument)
			}
			wt, werr := o.worktrees.CreateBackground(ctx, WorktreeSpec{
				GoalID:   runID,
				TaskID:   dispID,
				BaseRef:  req.BaseBranch,
				Branch:   req.Branch,
				Activate: false,
			})
			if werr != nil {
				return WorkerDispatch{}, werr
			}
			wtID = wt.ID
			opts["worktree_path"] = wt.Path
			opts["worktree_branch"] = wt.Branch
		}
		opts["activate"] = false
		optsJSON, _ := json.Marshal(opts)

		now := o.nowFn().UTC()
		ts := now.Format(tsFormat)
		var itemArg, sessArg any
		if strings.TrimSpace(req.ItemUID) != "" {
			itemArg = strings.TrimSpace(req.ItemUID)
		}
		if strings.TrimSpace(req.ChatSessionID) != "" {
			sessArg = strings.TrimSpace(req.ChatSessionID)
		}
		if _, err := o.db.ExecContext(ctx, `
			INSERT INTO bot_worker_dispatches (
				dispatch_id, run_id, bot_id, item_uid, chat_session_id, worktree_id,
				agent, state, keep_open, start_options_json, last_error, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, 'starting', ?, ?, '', ?, ?)`,
			dispID, runID, req.BotID, itemArg, sessArg, wtID,
			strings.TrimSpace(req.Agent), boolInt(req.KeepOpen), string(optsJSON), ts, ts,
		); err != nil {
			return WorkerDispatch{}, err
		}

		created, err := o.WorkerShow(ctx, dispID)
		if err != nil {
			return WorkerDispatch{}, err
		}
		if o.controller != nil {
			if serr := o.controller.Start(ctx, created, req.Spec); serr != nil {
				o.mu.Lock()
				_, _ = o.db.ExecContext(ctx, `
					UPDATE bot_worker_dispatches SET state = 'failed', last_error = ?, updated_at = ?
					WHERE dispatch_id = ? AND state = 'starting'`, serr.Error(), o.nowFn().UTC().Format(tsFormat), dispID)
				o.mu.Unlock()
				return WorkerDispatch{}, serr
			}
		}
		o.mu.Lock()
		res, uerr := o.db.ExecContext(ctx, `
			UPDATE bot_worker_dispatches SET state = 'ready', updated_at = ?
			WHERE dispatch_id = ? AND state = 'starting'`, o.nowFn().UTC().Format(tsFormat), dispID)
		if uerr != nil {
			o.mu.Unlock()
			return WorkerDispatch{}, uerr
		}
		updatedRows, _ := res.RowsAffected()
		cur, showErr := o.WorkerShow(ctx, dispID)
		o.mu.Unlock()
		if showErr != nil {
			return WorkerDispatch{}, showErr
		}
		if updatedRows == 0 {
			if o.controller != nil && (cur.State == WorkerStateStopped ||
				cur.State == WorkerStateAbandoned ||
				cur.State == WorkerStateStopping ||
				cur.State == WorkerStateStopUnknown) {
				_ = o.controller.Stop(ctx, dispID)
			}
			return cur, nil
		}
		if req.ItemUID != "" && o.itemLinker != nil {
			_ = o.itemLinker.LinkWorker(ctx, req.ItemUID, dispID)
		}
		return cur, nil
	})
	return disp, err
}

// WorkerShow inspects one supervised worker dispatch by ID or "dispatch:<id>" handle.
func (o *Orchestrator) WorkerShow(ctx context.Context, dispatchID string) (WorkerDispatch, error) {
	id := normalizeDispatchID(dispatchID)
	row := o.db.QueryRowContext(ctx, workerSelectPrefix+` WHERE dispatch_id = ?`, id)
	d, err := scanWorkerDispatch(row)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkerDispatch{}, ErrWorkerNotFound
	}
	return d, err
}

// WorkerList returns worker dispatches matching f.
func (o *Orchestrator) WorkerList(ctx context.Context, f WorkerListFilter) ([]WorkerDispatch, error) {
	var where []string
	var args []any
	if strings.TrimSpace(f.BotID) != "" {
		where = append(where, "bot_id = ?")
		args = append(args, strings.TrimSpace(f.BotID))
	}
	if strings.TrimSpace(f.RunID) != "" {
		where = append(where, "run_id = ?")
		args = append(args, strings.TrimSpace(f.RunID))
	}
	if len(f.States) > 0 {
		ph := make([]string, len(f.States))
		for i, s := range f.States {
			ph[i] = "?"
			args = append(args, string(s))
		}
		where = append(where, fmt.Sprintf("state IN (%s)", strings.Join(ph, ",")))
	}
	query := workerSelectPrefix
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at DESC"
	rows, err := o.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkerDispatch{}
	for rows.Next() {
		d, err := scanWorkerDispatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// SettleWorkerDone atomically records a non-empty worker_done message, settles
// the dispatch to succeeded|failed, schedules 2m auto_release_at unless
// keep_open is set, and archives readable output when provided.
func (o *Orchestrator) SettleWorkerDone(ctx context.Context, req WorkerDoneRequest) (WorkerSettlement, error) {
	id := normalizeDispatchID(req.DispatchID)
	if id == "" {
		return WorkerSettlement{}, fmt.Errorf("%w: dispatch_id is required", ErrInvalidArgument)
	}
	outcome := strings.ToLower(strings.TrimSpace(req.Outcome))
	if outcome != "succeeded" && outcome != "failed" {
		return WorkerSettlement{}, fmt.Errorf("%w: worker_done requires --outcome succeeded|failed", ErrInvalidArgument)
	}
	body := strings.TrimSpace(req.Body)
	if body == "" {
		return WorkerSettlement{}, fmt.Errorf("%w: worker_done requires non-empty body", ErrInvalidArgument)
	}
	subject := strings.TrimSpace(req.Subject)
	if subject == "" {
		subject = fmt.Sprintf("Worker %s %s", id, outcome)
	}
	fromHandle := strings.TrimSpace(req.FromHandle)
	if fromHandle == "" {
		fromHandle = DispatchHandlePrefix + id
	}

	hash := PayloadDigest(map[string]any{
		"dispatch": id, "outcome": outcome, "subject": subject, "body": body,
		"files": req.FilesModified, "report": req.ReportPath,
	})
	settled, replayed, err := RunIdempotent(
		ctx, o.db, o.nowFn, req.CallerFingerprint, req.RequestID, "worker-done", hash,
		func() (WorkerSettlement, error) {
			o.mu.Lock()
			defer o.mu.Unlock()

			tx, err := o.db.BeginTx(ctx, nil)
			if err != nil {
				return WorkerSettlement{}, err
			}
			defer func() { _ = tx.Rollback() }()

			disp, err := scanWorkerDispatch(tx.QueryRowContext(ctx, workerSelectPrefix+` WHERE dispatch_id = ?`, id))
			if errors.Is(err, sql.ErrNoRows) {
				return WorkerSettlement{}, ErrWorkerNotFound
			}
			if err != nil {
				return WorkerSettlement{}, err
			}
			if !isSettleableWorkerState(disp.State) {
				return WorkerSettlement{}, fmt.Errorf("%w: dispatch:%s state=%s", ErrWorkerAlreadySettled, id, disp.State)
			}

			now := o.nowFn().UTC()
			ts := now.Format(tsFormat)
			var autoRelArg any
			var autoRelPtr *time.Time
			if !disp.KeepOpen {
				t := now.Add(DefaultAutoReleaseDelay)
				autoRelPtr = &t
				autoRelArg = t.Format(tsFormat)
			}

			if _, err := tx.ExecContext(ctx, `
			UPDATE bot_worker_dispatches
			SET state = ?, auto_release_at = ?, updated_at = ?
			WHERE dispatch_id = ?`,
				outcome, autoRelArg, ts, id,
			); err != nil {
				return WorkerSettlement{}, err
			}

			msgID := newCtrlID("msg")
			toHandle := "run:" + disp.RunID
			payload := map[string]any{
				"dispatch_id":    id,
				"outcome":        outcome,
				"files_modified": req.FilesModified,
				"report_path":    req.ReportPath,
			}
			payloadRaw, _ := json.Marshal(payload)
			if _, err := tx.ExecContext(ctx, `
			INSERT INTO bot_orchestration_messages (
				id, run_id, from_handle, to_handle, subject, body, type, priority,
				payload_json, read, created_at
			) VALUES (?, ?, ?, ?, ?, ?, 'worker_done', 'high', ?, 0, ?)`,
				msgID, disp.RunID, fromHandle, toHandle, subject, body, string(payloadRaw), ts,
			); err != nil {
				return WorkerSettlement{}, err
			}

			if strings.TrimSpace(req.ArchiveContent) != "" {
				kind := req.ArchiveKind
				if !isValidArchiveKind(kind) {
					kind = ArchiveStructuredJournal
				}
				if err := upsertWorkerArchive(ctx, tx, id, kind, req.ArchiveContent, ts); err != nil {
					return WorkerSettlement{}, err
				}
			}

			if err := tx.Commit(); err != nil {
				return WorkerSettlement{}, err
			}
			updated, err := o.WorkerShow(ctx, id)
			if err != nil {
				return WorkerSettlement{}, err
			}
			msg, err := o.getMessageByID(ctx, msgID)
			if err != nil {
				return WorkerSettlement{}, err
			}
			return WorkerSettlement{
				Dispatch:      updated,
				Message:       msg,
				AutoReleaseAt: autoRelPtr,
			}, nil
		})
	if err != nil {
		return WorkerSettlement{}, err
	}
	if !replayed {
		o.notifyMailbox("run:" + settled.Dispatch.RunID)
	}
	return settled, nil
}

// SettleFailedWorkerTurn atomically settles an unrecoverable provider turn
// failure as failed and sends one deduplicated escalation to the coordinator
// mailbox, refusing if already settled or stopped.
func (o *Orchestrator) SettleFailedWorkerTurn(ctx context.Context, req FailedTurnRequest) (TurnFailureSettlementResult, error) {
	id := normalizeDispatchID(req.DispatchID)
	if id == "" || strings.TrimSpace(req.TurnKey) == "" {
		return TurnFailureSettlementResult{}, fmt.Errorf("%w: dispatch_id and turn_key are required", ErrInvalidArgument)
	}
	msgID := fmt.Sprintf("turn-failed:%s:%s", id, strings.TrimSpace(req.TurnKey))
	fromHandle := strings.TrimSpace(req.FromHandle)
	if fromHandle == "" {
		fromHandle = DispatchHandlePrefix + id
	}

	o.mu.Lock()
	var runToNotify string
	res, err := func() (TurnFailureSettlementResult, error) {
		defer o.mu.Unlock()

		if existing, gerr := o.getMessageByID(ctx, msgID); gerr == nil {
			disp, _ := o.WorkerShow(ctx, id)
			return TurnFailureSettlementResult{Action: "settled", MessageID: existing.ID, Dispatch: &disp}, nil
		}

		tx, err := o.db.BeginTx(ctx, nil)
		if err != nil {
			return TurnFailureSettlementResult{}, err
		}
		defer func() { _ = tx.Rollback() }()

		disp, err := scanWorkerDispatch(tx.QueryRowContext(ctx, workerSelectPrefix+` WHERE dispatch_id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return TurnFailureSettlementResult{Action: "refused"}, nil
		}
		if err != nil {
			return TurnFailureSettlementResult{}, err
		}
		if !isSettleableWorkerState(disp.State) {
			return TurnFailureSettlementResult{Action: "refused", Dispatch: &disp}, nil
		}

		now := o.nowFn().UTC()
		ts := now.Format(tsFormat)
		var autoRelArg any
		if !disp.KeepOpen {
			autoRelArg = now.Add(DefaultAutoReleaseDelay).Format(tsFormat)
		}
		detail := strings.TrimSpace(req.ErrorDetail)
		if detail == "" {
			detail = "provider turn failed"
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE bot_worker_dispatches
			SET state = 'failed', auto_release_at = ?, last_error = ?, updated_at = ?
			WHERE dispatch_id = ?`,
			autoRelArg, detail, ts, id,
		); err != nil {
			return TurnFailureSettlementResult{}, err
		}

		payload, _ := json.Marshal(map[string]any{
			"dispatch_id":  id,
			"turn_key":     req.TurnKey,
			"failure_kind": req.FailureKind,
			"outcome":      "failed",
			"failed_at":    ts,
		})
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO bot_orchestration_messages (
				id, run_id, from_handle, to_handle, subject, body, type, priority,
				payload_json, read, created_at
			) VALUES (?, ?, ?, ?, 'Worker failed on an error', ?, 'escalation', 'high', ?, 0, ?)`,
			msgID, disp.RunID, fromHandle, "run:"+disp.RunID, detail, string(payload), ts,
		); err != nil {
			return TurnFailureSettlementResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return TurnFailureSettlementResult{}, err
		}
		runToNotify = disp.RunID
		updated, err := o.WorkerShow(ctx, id)
		if err != nil {
			return TurnFailureSettlementResult{}, err
		}
		return TurnFailureSettlementResult{Action: "settled", MessageID: msgID, Dispatch: &updated}, nil
	}()
	if err != nil {
		return TurnFailureSettlementResult{}, err
	}
	if runToNotify != "" {
		o.notifyMailbox("run:" + runToNotify)
	}
	return res, nil
}

// WorkerKeepOpen sets keep_open=1 and cancels any scheduled auto_release_at.
func (o *Orchestrator) WorkerKeepOpen(ctx context.Context, dispatchID, callerFP, requestID string) (WorkerDispatch, error) {
	return o.updateWorkerStateIdempotent(
		ctx, dispatchID, callerFP, requestID, "worker-keep-open", "keep_open = 1, auto_release_at = NULL",
	)
}

// WorkerRelease archives output into bot_worker_archives so WorkerRead still
// succeeds afterward, releases the worker runtime resource, and clears
// keep_open/auto_release_at without touching the Git worktree.
func (o *Orchestrator) WorkerRelease(ctx context.Context, dispatchID, callerFP, requestID string) (ReleaseResult, error) {
	id := normalizeDispatchID(dispatchID)
	hash := PayloadDigest(map[string]string{"dispatch": id})
	res, _, err := RunIdempotent(ctx, o.db, o.nowFn, callerFP, requestID, "worker-release", hash, func() (ReleaseResult, error) {
		return o.releaseWorkerLocked(ctx, id, false, time.Time{})
	})
	return res, err
}

func (o *Orchestrator) releaseWorkerLocked(
	ctx context.Context,
	id string,
	onlyIfAutoRelease bool,
	now time.Time,
) (ReleaseResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	disp, err := o.WorkerShow(ctx, id)
	if err != nil {
		return ReleaseResult{}, err
	}
	if disp.State != WorkerStateSucceeded && disp.State != WorkerStateFailed && disp.State != WorkerStateStopped {
		return ReleaseResult{}, fmt.Errorf("%w: dispatch:%s state=%s", ErrWorkerNotSettled, id, disp.State)
	}
	if onlyIfAutoRelease {
		if disp.KeepOpen || disp.AutoReleaseAt == nil || disp.AutoReleaseAt.After(now.UTC()) {
			return ReleaseResult{DispatchID: id, Status: "retained"}, nil
		}
	}

	alreadyReleased := isDispatchReleased(disp)
	archived := o.archiveFromControllerIfMissing(ctx, id)
	if !alreadyReleased && o.controller != nil {
		if rerr := o.controller.Release(ctx, id); rerr != nil {
			return ReleaseResult{}, rerr
		}
	}
	opts := cloneAnyMap(disp.StartOptions)
	opts["released"] = true
	optsJSON, _ := json.Marshal(opts)
	query := `
		UPDATE bot_worker_dispatches
		SET keep_open = 0, auto_release_at = NULL, start_options_json = ?, updated_at = ?
		WHERE dispatch_id = ?`
	if onlyIfAutoRelease {
		query += ` AND keep_open = 0`
	}
	res, err := o.db.ExecContext(ctx, query, string(optsJSON), o.nowFn().UTC().Format(tsFormat), id)
	if err != nil {
		return ReleaseResult{}, err
	}
	if onlyIfAutoRelease {
		if n, _ := res.RowsAffected(); n == 0 {
			return ReleaseResult{DispatchID: id, Status: "retained"}, nil
		}
	}
	status := "released"
	if alreadyReleased {
		status = "already_released"
	}
	return ReleaseResult{DispatchID: id, Status: status, Archived: archived}, nil
}

// ProcessDueAutoReleases releases all settled workers whose auto_release_at <= now
// and keep_open == 0, archiving their readable output beforehand.
func (o *Orchestrator) ProcessDueAutoReleases(ctx context.Context, now time.Time) ([]string, error) {
	cutoff := now.UTC().Format(tsFormat)
	rows, err := o.db.QueryContext(ctx, `
		SELECT dispatch_id
		FROM bot_worker_dispatches
		WHERE keep_open = 0
		  AND auto_release_at IS NOT NULL
		  AND auto_release_at <= ?
		  AND state IN ('succeeded', 'failed')
		ORDER BY auto_release_at ASC`, cutoff)
	if err != nil {
		return nil, err
	}
	var due []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		due = append(due, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	var released []string
	for _, id := range due {
		res, err := o.releaseWorkerLocked(ctx, id, true, now)
		if err != nil {
			return released, err
		}
		if res.Status == "released" || res.Status == "already_released" {
			released = append(released, id)
		}
	}
	return released, nil
}

// WorkerRead returns bounded live or archived worker output so settled and
// auto-released workers remain inspectable via bot_worker_archives.
func (o *Orchestrator) WorkerRead(ctx context.Context, req WorkerReadRequest) (WorkerReadResult, error) {
	id := normalizeDispatchID(req.DispatchID)
	disp, err := o.WorkerShow(ctx, id)
	if err != nil {
		return WorkerReadResult{}, err
	}
	source := strings.ToLower(strings.TrimSpace(req.Source))
	if source == "" {
		source = "auto"
	}
	if source != "auto" && source != "transcript" && source != "terminal" {
		return WorkerReadResult{}, fmt.Errorf("%w: invalid source %q", ErrInvalidArgument, source)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultWorkerReadLimit
	}
	cursor := req.Cursor
	if cursor < 0 {
		cursor = 0
	}

	var (
		kind     ArchiveKind
		content  string
		archived bool
	)
	if o.controller != nil && isSettleableWorkerState(disp.State) {
		if k, c, rerr := o.controller.ReadOutput(ctx, id, source); rerr == nil && c != "" {
			kind, content = k, c
		}
	}
	if content == "" {
		var kindRaw string
		err = o.db.QueryRowContext(ctx, `
			SELECT kind, content FROM bot_worker_archives WHERE dispatch_id = ?`, id).Scan(&kindRaw, &content)
		if errors.Is(err, sql.ErrNoRows) {
			return WorkerReadResult{}, ErrWorkerOutputUnavailable
		}
		if err != nil {
			return WorkerReadResult{}, err
		}
		kind = ArchiveKind(kindRaw)
		archived = true
	}
	slice, next, eof := sliceContent(content, cursor, limit)
	return WorkerReadResult{
		DispatchID: id, Source: source, Kind: kind,
		Archived: archived, Content: slice, NextCursor: next, EOF: eof,
	}, nil
}

// WorkerStop fences a dispatch, archives available output, and stops its live
// process without deleting its Git worktree.
func (o *Orchestrator) WorkerStop(ctx context.Context, dispatchID, callerFP, requestID string) (WorkerDispatch, error) {
	id := normalizeDispatchID(dispatchID)
	hash := PayloadDigest(map[string]string{"dispatch": id})
	disp, _, err := RunIdempotent(ctx, o.db, o.nowFn, callerFP, requestID, "worker-stop", hash, func() (WorkerDispatch, error) {
		o.mu.Lock()
		defer o.mu.Unlock()
		disp, err := o.WorkerShow(ctx, id)
		if err != nil {
			return WorkerDispatch{}, err
		}
		if disp.State == WorkerStateStopped {
			return disp, nil
		}
		if !isStoppableWorkerState(disp.State) {
			return WorkerDispatch{}, fmt.Errorf("%w: dispatch:%s state=%s", ErrWorkerAlreadySettled, id, disp.State)
		}
		o.archiveFromControllerIfMissing(ctx, id)
		state := WorkerStateStopped
		lastErr := ""
		if o.controller != nil {
			if serr := o.controller.Stop(ctx, id); serr != nil {
				state = WorkerStateStopUnknown
				lastErr = serr.Error()
			}
		}
		if _, err := o.db.ExecContext(ctx, `
			UPDATE bot_worker_dispatches
			SET state = ?, auto_release_at = NULL, last_error = ?, updated_at = ?
			WHERE dispatch_id = ?`,
			string(state), lastErr, o.nowFn().UTC().Format(tsFormat), id,
		); err != nil {
			return WorkerDispatch{}, err
		}
		return o.WorkerShow(ctx, id)
	})
	return disp, err
}

// WorkerAbandon fences a dispatch as abandoned with no process or filesystem action.
func (o *Orchestrator) WorkerAbandon(ctx context.Context, dispatchID, callerFP, requestID string) (WorkerDispatch, error) {
	id := normalizeDispatchID(dispatchID)
	hash := PayloadDigest(map[string]string{"dispatch": id})
	disp, _, err := RunIdempotent(ctx, o.db, o.nowFn, callerFP, requestID, "worker-abandon", hash, func() (WorkerDispatch, error) {
		o.mu.Lock()
		defer o.mu.Unlock()

		cur, err := o.WorkerShow(ctx, id)
		if err != nil {
			return WorkerDispatch{}, err
		}
		if cur.State == WorkerStateAbandoned {
			return cur, nil
		}
		if !isStoppableWorkerState(cur.State) {
			return WorkerDispatch{}, fmt.Errorf("%w: dispatch:%s state=%s", ErrWorkerAlreadySettled, id, cur.State)
		}
		if _, err := o.db.ExecContext(ctx, `
			UPDATE bot_worker_dispatches
			SET state = 'abandoned', auto_release_at = NULL, updated_at = ?
			WHERE dispatch_id = ?`, o.nowFn().UTC().Format(tsFormat), id); err != nil {
			return WorkerDispatch{}, err
		}
		return o.WorkerShow(ctx, id)
	})
	return disp, err
}

func (o *Orchestrator) updateWorkerStateIdempotent(
	ctx context.Context,
	dispatchID, callerFP, requestID, method, setClause string,
) (WorkerDispatch, error) {
	id := normalizeDispatchID(dispatchID)
	hash := PayloadDigest(map[string]string{"dispatch": id})
	disp, _, err := RunIdempotent(ctx, o.db, o.nowFn, callerFP, requestID, method, hash, func() (WorkerDispatch, error) {
		o.mu.Lock()
		defer o.mu.Unlock()

		res, err := o.db.ExecContext(ctx, `
			UPDATE bot_worker_dispatches
			SET `+setClause+`, updated_at = ?
			WHERE dispatch_id = ?`, o.nowFn().UTC().Format(tsFormat), id)
		if err != nil {
			return WorkerDispatch{}, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return WorkerDispatch{}, ErrWorkerNotFound
		}
		return o.WorkerShow(ctx, id)
	})
	return disp, err
}

func (o *Orchestrator) archiveFromControllerIfMissing(ctx context.Context, dispatchID string) bool {
	var existing int
	if err := o.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM bot_worker_archives WHERE dispatch_id = ?`, dispatchID).Scan(&existing); err == nil && existing > 0 {
		return true
	}
	if o.controller == nil {
		return false
	}
	kind, content, err := o.controller.ReadOutput(ctx, dispatchID, "auto")
	if err != nil || content == "" {
		return false
	}
	if !isValidArchiveKind(kind) {
		kind = ArchiveTerminalTail
	}
	return upsertWorkerArchive(ctx, o.db, dispatchID, kind, content, o.nowFn().UTC().Format(tsFormat)) == nil
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func upsertWorkerArchive(ctx context.Context, exec sqlExecer, dispatchID string, kind ArchiveKind, content, ts string) error {
	_, err := exec.ExecContext(ctx, `
		INSERT INTO bot_worker_archives (dispatch_id, kind, content, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (dispatch_id) DO UPDATE SET kind = excluded.kind, content = excluded.content`,
		dispatchID, string(kind), content, ts,
	)
	return err
}

const workerSelectPrefix = `
	SELECT dispatch_id, run_id, bot_id, item_uid, chat_session_id, worktree_id,
	       agent, state, auto_release_at, keep_open, start_options_json, last_error,
	       created_at, updated_at
	FROM bot_worker_dispatches`

func scanWorkerDispatch(sc rowScan) (WorkerDispatch, error) {
	var d WorkerDispatch
	var itemUID, sessID, autoRelRaw sql.NullString
	var stateRaw, optsRaw, createdRaw, updatedRaw string
	var keepOpenInt int
	if err := sc.Scan(
		&d.DispatchID, &d.RunID, &d.BotID, &itemUID, &sessID, &d.WorktreeID,
		&d.Agent, &stateRaw, &autoRelRaw, &keepOpenInt, &optsRaw, &d.LastError,
		&createdRaw, &updatedRaw,
	); err != nil {
		return WorkerDispatch{}, err
	}
	d.Handle = DispatchHandlePrefix + d.DispatchID
	d.ItemUID = itemUID.String
	d.ChatSessionID = sessID.String
	d.State = WorkerState(stateRaw)
	d.KeepOpen = keepOpenInt == 1
	if autoRelRaw.Valid && autoRelRaw.String != "" {
		if t, perr := time.Parse(time.RFC3339Nano, autoRelRaw.String); perr == nil {
			d.AutoReleaseAt = &t
		}
	}
	if strings.TrimSpace(optsRaw) != "" && optsRaw != "{}" {
		_ = json.Unmarshal([]byte(optsRaw), &d.StartOptions)
		if p, ok := d.StartOptions["worktree_path"].(string); ok {
			d.WorktreePath = p
		}
	}
	d.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	d.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	return d, nil
}

func normalizeDispatchID(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), DispatchHandlePrefix)
}

func isDispatchReleased(d WorkerDispatch) bool {
	if d.StartOptions == nil {
		return false
	}
	v, _ := d.StartOptions["released"].(bool)
	return v
}

func isSettleableWorkerState(s WorkerState) bool {
	return s == WorkerStateStarting || s == WorkerStateReady || s == WorkerStateStartUnknown
}

func isStoppableWorkerState(s WorkerState) bool {
	return isSettleableWorkerState(s) || s == WorkerStateStopping || s == WorkerStateStopUnknown
}

func isValidArchiveKind(k ArchiveKind) bool {
	return k == ArchiveTranscriptPin || k == ArchiveTerminalTail || k == ArchiveStructuredJournal
}

func sliceContent(content string, cursor, limit int) (string, int, bool) {
	if cursor >= len(content) {
		return "", len(content), true
	}
	end := cursor + limit
	if end > len(content) {
		end = len(content)
	}
	return content[cursor:end], end, end >= len(content)
}

func firstLineSummary(s string) string {
	line := strings.TrimSpace(strings.SplitN(strings.ReplaceAll(s, "\r\n", "\n"), "\n", 2)[0])
	if len(line) > 120 {
		return line[:120]
	}
	return line
}

func cloneAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
