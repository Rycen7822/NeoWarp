// Command neowarp-plugin-factory runs the standalone NeoWarp Software Factory plugin
// speaking factory.v1 bidirectional JSON-RPC 2.0 over stdio.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/control"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

const (
	// PluginID is the canonical manifest identifier for the Factory plugin.
	PluginID = "factory"
	// PluginVersion is the semantic version reported during factory.initialize.
	PluginVersion = "0.1.0"
)

// Plugin owns the Factory SQLite store, controller boot lease, and JSON-RPC dispatch.
type Plugin struct {
	peer        *wire.Peer
	lifecycleMu sync.Mutex

	mu                           sync.Mutex
	shuttingDown                 bool
	st                           *store.Store
	lease                        *control.ControllerLease
	leaseCancel                  context.CancelFunc
	leaseDone                    chan struct{}
	leaseRenewInterval           time.Duration
	dataDir                      string
	strictDurability             bool
	litestreamMode               bool
	safetyPreset                 wire.SafetyPreset
	factorySafetyOverrides       map[string]wire.SafetyPreset
	allowWorkerApprovals         bool
	allowFeishuL3Approval        bool
	defaultMaxConcurrent         int
	defaultMonthlyWeightedTokens int64
	defaultMonthlyTurns          int64
	pricing                      *control.PricingTable
	cleanup                      control.EmergencyStopCleanup
	extensions                   map[string]wire.RequestHandler

	eventSeq   atomic.Int64
	shutdownCh chan struct{}
	stopOnce   sync.Once
}

// NewPlugin allocates a Factory plugin controller ready to attach to a wire.Peer.
func NewPlugin() *Plugin {
	return &Plugin{
		leaseRenewInterval: control.DefaultLeaseRenewInterval,
		safetyPreset:       wire.SafetyBalanced,
		extensions:         make(map[string]wire.RequestHandler),
		shutdownCh:         make(chan struct{}),
	}
}

// AttachPeer binds the bidirectional stdio JSON-RPC 2.0 peer to the plugin.
func (p *Plugin) AttachPeer(peer *wire.Peer) {
	p.mu.Lock()
	p.peer = peer
	p.mu.Unlock()
}

// RegisterHandler registers or clears a Phase 1-3 extension JSON-RPC handler.
func (p *Plugin) RegisterHandler(method string, fn wire.RequestHandler) {
	key := strings.TrimSpace(method)
	if key == "" {
		return
	}
	p.mu.Lock()
	if fn == nil {
		delete(p.extensions, key)
	} else {
		p.extensions[key] = fn
	}
	p.mu.Unlock()
}

// SetEmergencyCleanup sets optional out-of-tx teardown callbacks used by EmergencyStop.
func (p *Plugin) SetEmergencyCleanup(cleanup control.EmergencyStopCleanup) {
	p.mu.Lock()
	p.cleanup = cleanup
	p.mu.Unlock()
}

// Close releases the controller boot lease and closes the SQLite store in Windows-safe order.
func (p *Plugin) Close(ctx context.Context) error {
	return p.closeStore(ctx, false)
}

// HandleRPC dispatches all inbound factory.v1 Host-to-Plugin JSON-RPC 2.0 requests.
func (p *Plugin) HandleRPC(ctx context.Context, method string, raw json.RawMessage) (any, *wire.RPCError) {
	switch method {
	case wire.MethodFactoryInitialize:
		return p.handleInitialize(ctx, raw)
	case wire.MethodFactoryConfigure:
		return p.handleConfigure(ctx, raw)
	case wire.MethodFactoryShutdown:
		return p.handleShutdown(ctx, raw)
	case wire.MethodFactoryRegister:
		return p.handleFactoryRegister(ctx, raw)
	case wire.MethodFactoryList:
		return p.handleFactoryList(ctx)
	case wire.MethodFactoryGet:
		return p.handleFactoryGet(ctx, raw)
	case wire.MethodFactoryRunCancel:
		return p.handleRunCancel(ctx, raw)
	case wire.MethodFactoryIssueCreate:
		return p.handleIssueCreate(ctx, raw)
	case wire.MethodFactoryIssueList:
		return p.handleIssueList(ctx, raw)
	case wire.MethodFactoryIssueSearch:
		return p.handleIssueSearch(ctx, raw)
	case wire.MethodFactoryIssueCheckout:
		return p.handleIssueCheckout(ctx, raw)
	case wire.MethodFactoryIssueWakeup:
		return p.handleIssueWakeup(ctx, raw)
	case wire.MethodFactoryQuotaPolicyUpsert:
		return p.handleQuotaPolicyUpsert(ctx, raw)
	case wire.MethodFactoryQuotaReserve:
		return p.handleQuotaReserve(ctx, raw)
	case wire.MethodFactoryQuotaSettle:
		return p.handleQuotaSettle(ctx, raw)
	case wire.MethodFactoryQuotaSummary:
		return p.handleQuotaSummary(ctx, raw)
	case wire.MethodFactoryBrakeStatus:
		return p.handleBrakeStatus(ctx, raw)
	case wire.MethodFactoryBrakeReset:
		return p.handleBrakeReset(ctx, raw)
	case wire.MethodFactoryEmergencyStop:
		return p.handleEmergencyStop(ctx, raw)
	case wire.MethodFactoryEmergencyResume:
		return p.handleEmergencyResume(ctx, raw)
	case wire.MethodFactoryApprovalList:
		return p.handleApprovalList(ctx, raw)
	case wire.MethodFactoryApprovalDecide:
		return p.handleApprovalDecide(ctx, raw)
	case wire.MethodFactoryBackupSnapshot:
		return p.handleBackupSnapshot(ctx, raw)
	default:
		p.mu.Lock()
		ext := p.extensions[method]
		p.mu.Unlock()
		if ext != nil {
			return ext(ctx, method, raw)
		}
		return nil, &wire.RPCError{Code: wire.ErrCodeMethodNotFound, Message: "method not found: " + method}
	}
}

func (p *Plugin) handleInitialize(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.InitializeParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr("initialize", err)
		}
	}
	if params.ProtocolVersion != 0 && params.ProtocolVersion != wire.ProtocolVersion {
		return nil, &wire.RPCError{
			Code:    wire.ErrCodeInvalidParams,
			Message: fmt.Sprintf("unsupported protocol_version %d (want %d)", params.ProtocolVersion, wire.ProtocolVersion),
		}
	}
	var bootEpoch int64
	if dir := strings.TrimSpace(params.DataDir); dir != "" {
		epoch, err := p.ensureStore(ctx, dir, false, false, 0)
		if err != nil {
			return nil, mapControlError(err)
		}
		bootEpoch = epoch
	}
	return wire.InitializeResult{
		ProtocolVersion: wire.ProtocolVersion,
		PluginID:        PluginID,
		PluginVersion:   PluginVersion,
		Capabilities: wire.Capabilities{
			ControlPlane: true,
			Approvals:    true,
			Backup:       true,
		},
		BootEpoch: bootEpoch,
	}, nil
}

func (p *Plugin) handleConfigure(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.ConfigureParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("configure", err)
	}
	effectiveSafety := wire.TightenSafetyPreset(params.SafetyPreset)
	if !params.Enabled {
		_ = p.closeStore(ctx, false)
		p.mu.Lock()
		p.safetyPreset = effectiveSafety
		p.allowWorkerApprovals = params.AllowWorkerApprovals
		p.allowFeishuL3Approval = params.AllowFeishuL3Approval
		p.mu.Unlock()
		p.emitStatus(wire.StateDisconnected, "factory plugin disabled")
		return wire.ConfigureResult{
			OK:                    true,
			State:                 wire.StateDisconnected,
			EffectiveSafetyPreset: effectiveSafety,
		}, nil
	}

	targetDir := strings.TrimSpace(params.DataDir)
	if targetDir == "" {
		p.mu.Lock()
		targetDir = p.dataDir
		p.mu.Unlock()
	}
	if targetDir == "" {
		msg := "data_dir is required to enable factory plugin"
		p.emitStatus(wire.StateError, msg)
		return wire.ConfigureResult{OK: false, State: wire.StateError, Message: msg}, nil
	}

	var pricing *control.PricingTable
	if path := strings.TrimSpace(params.PricingTablePath); path != "" {
		tbl, err := control.LoadPricingTable(path)
		if err != nil {
			p.emitStatus(wire.StateError, err.Error())
			return wire.ConfigureResult{OK: false, State: wire.StateError, Message: err.Error()}, nil
		}
		pricing = tbl
	}

	renewInterval := parseLeaseRenewInterval(params.Settings)
	if _, err := p.ensureStore(ctx, targetDir, params.StrictDurability, params.LitestreamMode, renewInterval); err != nil {
		p.emitStatus(wire.StateError, err.Error())
		return wire.ConfigureResult{OK: false, State: wire.StateError, Message: err.Error()}, nil
	}

	overrides := make(map[string]wire.SafetyPreset, len(params.FactorySafetyOverrides))
	for k, v := range params.FactorySafetyOverrides {
		overrides[k] = wire.TightenSafetyPreset(effectiveSafety, v)
	}

	p.mu.Lock()
	p.safetyPreset = effectiveSafety
	p.factorySafetyOverrides = overrides
	p.allowWorkerApprovals = params.AllowWorkerApprovals
	p.allowFeishuL3Approval = params.AllowFeishuL3Approval
	p.defaultMaxConcurrent = params.DefaultMaxConcurrent
	p.defaultMonthlyWeightedTokens = params.DefaultMonthlyWeightedTokens
	p.defaultMonthlyTurns = params.DefaultMonthlyTurns
	p.pricing = pricing
	p.mu.Unlock()

	p.emitStatus(wire.StateConnected, "factory control plane ready")
	return wire.ConfigureResult{
		OK:                    true,
		State:                 wire.StateConnected,
		EffectiveSafetyPreset: effectiveSafety,
	}, nil
}

func (p *Plugin) handleShutdown(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.ShutdownParams
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &params)
	}
	drainCtx := ctx
	if params.TimeoutMs > 0 {
		var cancel context.CancelFunc
		drainCtx, cancel = context.WithTimeout(ctx, time.Duration(params.TimeoutMs)*time.Millisecond)
		defer cancel()
	}
	isDrain := strings.EqualFold(strings.TrimSpace(params.Reason), "sxs_drain")
	p.lifecycleMu.Lock()
	p.mu.Lock()
	p.shuttingDown = true
	p.mu.Unlock()
	closeErr := p.closeStoreLocked(drainCtx, isDrain)
	p.lifecycleMu.Unlock()
	p.emitStatus(wire.StateDisconnected, "factory plugin shutdown")
	p.stopOnce.Do(func() {
		close(p.shutdownCh)
	})
	return wire.ShutdownResult{OK: closeErr == nil, Drained: closeErr == nil}, nil
}

type factoryRegisterParams struct {
	FactoryID            string            `json:"factory_id"`
	Name                 string            `json:"name,omitempty"`
	IssuePrefix          string            `json:"issue_prefix,omitempty"`
	SafetyPresetOverride wire.SafetyPreset `json:"safety_preset_override,omitempty"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals,omitempty"`
}

type factoryRecord struct {
	FactoryID            string `json:"factory_id"`
	Name                 string `json:"name"`
	Status               string `json:"status"`
	IssuePrefix          string `json:"issue_prefix"`
	SafetyPresetOverride string `json:"safety_preset_override,omitempty"`
	AllowWorkerApprovals bool   `json:"allow_worker_approvals,omitempty"`
	ControlEpoch         int64  `json:"control_epoch"`
}

func (p *Plugin) handleFactoryRegister(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params factoryRegisterParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("factory.register", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := strings.TrimSpace(params.FactoryID)
	if fid == "" {
		fid = model.NewUUIDv7()
	}
	name := strings.TrimSpace(params.Name)
	if name == "" {
		name = fid
	}
	prefix := strings.TrimSpace(params.IssuePrefix)
	if prefix == "" {
		prefix = fid
	}
	safetyOverride := ""
	if strings.TrimSpace(string(params.SafetyPresetOverride)) != "" {
		safetyOverride = string(wire.TightenSafetyPreset(params.SafetyPresetOverride))
	}
	nowMS := model.NowMS()
	allowWorker := 0
	if params.AllowWorkerApprovals {
		allowWorker = 1
	}
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO factories (
			     id, name, status, safety_preset_override, allow_worker_approvals,
			     issue_prefix, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, 'active', ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
			     name = excluded.name,
			     safety_preset_override = excluded.safety_preset_override,
			     allow_worker_approvals = excluded.allow_worker_approvals,
			     updated_at_ms = excluded.updated_at_ms`,
			fid, name, safetyOverride, allowWorker, prefix, nowMS, nowMS,
		)
		return err
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	return factoryRecord{
		FactoryID:            fid,
		Name:                 name,
		Status:               string(model.FactoryActive),
		IssuePrefix:          prefix,
		SafetyPresetOverride: safetyOverride,
		AllowWorkerApprovals: params.AllowWorkerApprovals,
	}, nil
}

func (p *Plugin) handleFactoryList(ctx context.Context) (any, *wire.RPCError) {
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	var items []factoryRecord
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		rows, err := tx.QueryContext(
			rctx,
			`SELECT id, name, status, issue_prefix, safety_preset_override, allow_worker_approvals, control_epoch
			 FROM factories ORDER BY created_at_ms ASC, id ASC`,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rec factoryRecord
			var allowInt int
			if err := rows.Scan(
				&rec.FactoryID, &rec.Name, &rec.Status, &rec.IssuePrefix,
				&rec.SafetyPresetOverride, &allowInt, &rec.ControlEpoch,
			); err != nil {
				return err
			}
			rec.AllowWorkerApprovals = allowInt == 1
			items = append(items, rec)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	return map[string]any{"factories": items}, nil
}

func (p *Plugin) handleFactoryGet(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params struct {
		FactoryID string `json:"factory_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("factory.get", err)
	}
	fid := strings.TrimSpace(params.FactoryID)
	if fid == "" {
		return nil, &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "factory_id is required"}
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	var rec factoryRecord
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var allowInt int
		qErr := tx.QueryRowContext(
			rctx,
			`SELECT id, name, status, issue_prefix, safety_preset_override, allow_worker_approvals, control_epoch
			 FROM factories WHERE id = ?`,
			fid,
		).Scan(
			&rec.FactoryID, &rec.Name, &rec.Status, &rec.IssuePrefix,
			&rec.SafetyPresetOverride, &allowInt, &rec.ControlEpoch,
		)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		rec.AllowWorkerApprovals = allowInt == 1
		return qErr
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	return rec, nil
}

type runCancelResult struct {
	OK               bool   `json:"ok"`
	RunID            string `json:"run_id"`
	LockReleased     bool   `json:"lock_released"`
	Promoted         bool   `json:"promoted"`
	PromotedWakeupID string `json:"promoted_wakeup_id,omitempty"`
	PromotedRunID    string `json:"promoted_run_id,omitempty"`
}

func (p *Plugin) handleRunCancel(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params struct {
		FactoryID string `json:"factory_id"`
		RunID     string `json:"run_id"`
		Reason    string `json:"reason,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("run.cancel", err)
	}
	fid := strings.TrimSpace(params.FactoryID)
	rid := strings.TrimSpace(params.RunID)
	if fid == "" || rid == "" {
		return nil, &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "factory_id and run_id are required"}
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	reason := strings.TrimSpace(params.Reason)
	nowMS := model.NowMS()
	var issueID string
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var issue sql.NullString
		qErr := tx.QueryRowContext(
			wctx,
			`SELECT issue_id FROM stage_runs WHERE id = ? AND factory_id = ?`,
			rid, fid,
		).Scan(&issue)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if qErr != nil {
			return qErr
		}
		issueID = issue.String
		if issueID == "" {
			var linkedIssue string
			if err := tx.QueryRowContext(
				wctx,
				`SELECT id FROM issues WHERE factory_id = ? AND (execution_run_id = ? OR checkout_run_id = ?) LIMIT 1`,
				fid, rid, rid,
			).Scan(&linkedIssue); err == nil {
				issueID = linkedIssue
			}
		}

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET status = 'cancelled',
			     outcome = 'cancelled',
			     stop_reason = 'user_cancelled',
			     error_message = COALESCE(NULLIF(?, ''), error_message),
			     control_epoch = control_epoch + 1,
			     finished_at_ms = COALESCE(finished_at_ms, ?),
			     updated_at_ms = ?
			 WHERE id = ? AND factory_id = ?
			   AND status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')`,
			reason, nowMS, nowMS, rid, fid,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE agent_wakeup_requests
			 SET status = 'cancelled',
			     error_message = COALESCE(NULLIF(?, ''), error_message),
			     finished_at_ms = COALESCE(finished_at_ms, ?),
			     updated_at_ms = ?
			 WHERE factory_id = ? AND run_id = ?
			   AND status IN ('queued', 'deferred_issue_execution', 'claimed')`,
			reason, nowMS, nowMS, fid, rid,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			wctx,
			`UPDATE budget_reservations
			 SET state = 'released', settled_weighted_tokens = 0, settled_turns = 0, settled_at_ms = ?
			 WHERE factory_id = ? AND run_id = ? AND state = 'held'`,
			nowMS, fid, rid,
		)
		return err
	})
	if err != nil {
		return nil, mapControlError(err)
	}

	out := runCancelResult{OK: true, RunID: rid}
	if issueID != "" {
		rel, rErr := control.ReleaseIssueExecutionAndPromote(ctx, st, control.ReleasePromoteRequest{
			FactoryID:      fid,
			IssueID:        issueID,
			FinishingRunID: rid,
			NowMS:          nowMS,
		})
		if rErr != nil && !errors.Is(rErr, control.ErrNotFound) {
			return nil, mapControlError(rErr)
		}
		if rErr == nil {
			out.LockReleased = rel.LockReleased
			out.Promoted = rel.Promoted
			out.PromotedWakeupID = rel.WakeupID
			out.PromotedRunID = rel.RunID
		}
	}
	return out, nil
}

func (p *Plugin) handleIssueCreate(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.IssueCreateParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("issue.create", err)
	}
	fid := strings.TrimSpace(params.FactoryID)
	title := strings.TrimSpace(params.Title)
	if fid == "" || title == "" {
		return nil, &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "factory_id and title are required"}
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	issueID := strings.TrimSpace(params.IssueID)
	if issueID == "" {
		issueID = model.NewUUIDv7()
	}
	projID := strings.TrimSpace(params.ProjectID)
	priority := clampPriority(params.Priority)
	nowMS := model.NowMS()
	metaJSON := normalizeJSONBytes(params.Metadata)

	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if err := ensureFactoryTx(wctx, tx, fid, nowMS); err != nil {
			return err
		}
		if projID != "" {
			if err := ensureProjectTx(wctx, tx, fid, projID, nowMS); err != nil {
				return err
			}
		}
		var nullProj sql.NullString
		if projID != "" {
			nullProj = sql.NullString{String: projID, Valid: true}
		}
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO issues (
			     id, factory_id, project_id, title, title_norm, description,
			     status, priority_rank, execution_policy_jsonb, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, 'todo', ?, jsonb(?), ?, ?)`,
			issueID, fid, nullProj, title, strings.ToLower(title), params.Description,
			priority, metaJSON, nowMS, nowMS,
		)
		return err
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	return wire.IssueCreateResult{IssueID: issueID, Status: string(model.IssueTodo)}, nil
}

type issueListItem struct {
	IssueID       string `json:"issue_id"`
	FactoryID     string `json:"factory_id"`
	ProjectID     string `json:"project_id,omitempty"`
	Title         string `json:"title"`
	Status        string `json:"status"`
	Priority      int    `json:"priority"`
	HolderAgentID string `json:"holder_agent_id,omitempty"`
	HolderRunID   string `json:"holder_run_id,omitempty"`
}

func (p *Plugin) handleIssueList(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params struct {
		FactoryID string `json:"factory_id"`
		Status    string `json:"status,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr("issue.list", err)
		}
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	items, err := queryIssues(ctx, st, strings.TrimSpace(params.FactoryID), strings.TrimSpace(params.Status), "")
	if err != nil {
		return nil, mapControlError(err)
	}
	return map[string]any{"issues": items}, nil
}

func (p *Plugin) handleIssueSearch(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params struct {
		FactoryID string `json:"factory_id"`
		Query     string `json:"query"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("issue.search", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	items, err := queryIssues(ctx, st, strings.TrimSpace(params.FactoryID), "", strings.TrimSpace(params.Query))
	if err != nil {
		return nil, mapControlError(err)
	}
	return map[string]any{"issues": items}, nil
}

func queryIssues(ctx context.Context, st *store.Store, factoryID, status, search string) ([]issueListItem, error) {
	var items []issueListItem
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		q := `SELECT id, factory_id, project_id, title, status, priority_rank, assignee_agent_id, checkout_run_id
		      FROM issues WHERE hidden_at_ms IS NULL`
		var args []any
		if factoryID != "" {
			q += ` AND factory_id = ?`
			args = append(args, factoryID)
		}
		if status != "" {
			q += ` AND status = ?`
			args = append(args, status)
		}
		if search != "" {
			q += ` AND (title_norm LIKE ? OR description LIKE ?)`
			pat := "%" + strings.ToLower(search) + "%"
			args = append(args, pat, pat)
		}
		q += ` ORDER BY priority_rank ASC, created_at_ms ASC`
		rows, err := tx.QueryContext(rctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it issueListItem
			var proj, agent, run sql.NullString
			if err := rows.Scan(
				&it.IssueID, &it.FactoryID, &proj, &it.Title,
				&it.Status, &it.Priority, &agent, &run,
			); err != nil {
				return err
			}
			it.ProjectID = proj.String
			it.HolderAgentID = agent.String
			it.HolderRunID = run.String
			items = append(items, it)
		}
		return rows.Err()
	})
	return items, err
}

func (p *Plugin) handleIssueCheckout(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.IssueCheckoutParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("issue.checkout", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := strings.TrimSpace(params.FactoryID)
	iid := strings.TrimSpace(params.IssueID)
	aid := strings.TrimSpace(params.AgentID)
	rid := strings.TrimSpace(params.RunID)
	if fid != "" && iid != "" && aid != "" && rid != "" {
		if err := ensureCheckoutPrereqs(ctx, st, fid, iid, aid, rid, model.NowMS()); err != nil {
			return nil, mapControlError(err)
		}
	}
	expected := make([]model.IssueStatus, 0, len(params.ExpectedStatuses))
	for _, s := range params.ExpectedStatuses {
		expected = append(expected, model.IssueStatus(strings.TrimSpace(s)))
	}
	res, err := control.CheckoutIssue(ctx, st, control.CheckoutRequest{
		FactoryID:        fid,
		IssueID:          iid,
		AgentID:          aid,
		RunID:            rid,
		ExpectedStatuses: expected,
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	return wire.IssueCheckoutResult{
		CheckedOut:    res.CheckedOut,
		Reentered:     res.Reentered,
		IssueID:       res.IssueID,
		HolderAgentID: res.HolderAgentID,
		HolderRunID:   res.HolderRunID,
		Status:        string(res.Status),
	}, nil
}

func (p *Plugin) handleIssueWakeup(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.IssueWakeupParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("issue.wakeup", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := strings.TrimSpace(params.FactoryID)
	aid := strings.TrimSpace(params.AgentID)
	if aid == "" {
		aid = "default"
	}
	if fid != "" {
		if err := ensureAgentIfFactoryExists(ctx, st, fid, aid, model.NowMS()); err != nil {
			return nil, mapControlError(err)
		}
	}
	res, err := control.EnqueueWakeup(ctx, st, control.WakeupRequest{
		FactoryID:      fid,
		IssueID:        strings.TrimSpace(params.IssueID),
		AgentID:        aid,
		Source:         strings.TrimSpace(params.Source),
		Reason:         strings.TrimSpace(params.Reason),
		IdempotencyKey: strings.TrimSpace(params.IdempotencyKey),
		PayloadJSON:    normalizeJSONBytes(params.Payload),
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	return wire.IssueWakeupResult{
		WakeupID:  res.WakeupID,
		Status:    string(res.Status),
		Coalesced: res.Coalesced,
		Deferred:  res.Deferred,
	}, nil
}

func (p *Plugin) handleQuotaPolicyUpsert(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.QuotaPolicyUpsertParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("quota.policy.upsert", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := strings.TrimSpace(params.FactoryID)
	sid := strings.TrimSpace(params.ScopeID)
	if fid != "" {
		nowMS := model.NowMS()
		if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			if err := ensureFactoryTx(wctx, tx, fid, nowMS); err != nil {
				return err
			}
			switch params.ScopeType {
			case wire.ScopeProject:
				if sid != "" {
					return ensureProjectTx(wctx, tx, fid, sid, nowMS)
				}
			case wire.ScopeAgent:
				if sid != "" {
					return ensureAgentTx(wctx, tx, fid, sid, nowMS)
				}
			}
			return nil
		}); err != nil {
			return nil, mapControlError(err)
		}
	}
	hardStop := true
	if params.HardStopEnabled != nil {
		hardStop = *params.HardStopEnabled
	}
	policyID, err := control.UpsertBudgetPolicy(ctx, st, control.BudgetPolicyUpsert{
		FactoryID:                  fid,
		ScopeType:                  model.BudgetScopeType(params.ScopeType),
		ScopeID:                    sid,
		WindowKind:                 model.BudgetWindowKind(strings.TrimSpace(params.WindowKind)),
		WeightedTokensLimit:        params.WeightedTokensLimit,
		TurnsLimit:                 params.TurnsLimit,
		DisplayUSDBudgetMicroCents: params.DisplayUSDBudgetMicroCents,
		WarnPercent:                params.WarnPercent,
		HardStopEnabled:            hardStop,
		NotifyEnabled:              true,
		IsActive:                   true,
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	return wire.QuotaPolicyUpsertResult{PolicyID: policyID, OK: true}, nil
}

func (p *Plugin) handleQuotaReserve(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.QuotaReserveParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("quota.reserve", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := strings.TrimSpace(params.FactoryID)
	pid := strings.TrimSpace(params.ProjectID)
	aid := strings.TrimSpace(params.AgentID)
	if aid == "" {
		aid = "default"
	}
	rid := strings.TrimSpace(params.RunID)
	if rid == "" {
		rid = strings.TrimSpace(params.StageRunID)
	}
	if fid != "" && rid != "" {
		if err := ensureReservePrereqs(ctx, st, fid, pid, aid, rid, model.NowMS()); err != nil {
			return nil, mapControlError(err)
		}
	}
	res, err := control.ReserveBudget(ctx, st, control.ReserveBudgetRequest{
		FactoryID:             fid,
		ProjectID:             pid,
		AgentID:               aid,
		RunID:                 rid,
		WeightedTokens:        params.WeightedTokens,
		Turns:                 params.Turns,
		DisplayCostMicroCents: params.DisplayCostMicroCents,
	})
	if err != nil {
		var hardErr *control.BudgetHardStopError
		if errors.As(err, &hardErr) {
			p.emitEvent(wire.FactoryEventNotification{
				Kind:       wire.EventQuotaHardStop,
				FactoryID:  fid,
				RunID:      rid,
				ApprovalID: hardErr.ApprovalID,
				Summary:    hardErr.Error(),
			})
		}
		return nil, mapControlError(err)
	}
	incID := ""
	if len(res.SoftIncidentIDs) > 0 {
		incID = res.SoftIncidentIDs[0]
		p.emitEvent(wire.FactoryEventNotification{
			Kind:      wire.EventQuotaWarning,
			FactoryID: fid,
			RunID:     rid,
			Summary:   "quota soft warning threshold reached",
		})
	}
	return wire.QuotaReserveResult{
		ReservationID: res.ReservationID,
		Warning:       res.Warning,
		IncidentID:    incID,
	}, nil
}

func (p *Plugin) handleQuotaSettle(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.QuotaSettleParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("quota.settle", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	p.mu.Lock()
	pricing := p.pricing
	p.mu.Unlock()
	res, err := control.SettleBudget(ctx, st, control.SettleBudgetRequest{
		ReservationID:     strings.TrimSpace(params.ReservationID),
		InputTokens:       params.InputTokens,
		OutputTokens:      params.OutputTokens,
		CachedInputTokens: params.CachedInputTokens,
		ActualTurns:       params.ActualTurns,
		CostMicroCents:    params.CostMicroCents,
		CostStatus:        model.CostStatus(strings.TrimSpace(params.CostStatus)),
		Pricing:           pricing,
		Release:           params.Release,
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	return wire.QuotaSettleResult{OK: true, WeightedTokens: res.WeightedTokens}, nil
}

func (p *Plugin) handleQuotaSummary(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.QuotaSummaryParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("quota.summary", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	rows, err := control.SummarizeQuotas(
		ctx, st, strings.TrimSpace(params.FactoryID),
		model.BudgetScopeType(params.ScopeType), strings.TrimSpace(params.ScopeID), 0,
	)
	if err != nil {
		return nil, mapControlError(err)
	}
	scopes := make([]wire.QuotaScopeUsage, 0, len(rows))
	for _, r := range rows {
		scopes = append(scopes, wire.QuotaScopeUsage{
			ScopeType:                  wire.QuotaScopeType(r.ScopeType),
			ScopeID:                    r.ScopeID,
			WeightedTokensLimit:        r.WeightedTokensLimit,
			WeightedTokensUsed:         r.WeightedTokensUsed,
			WeightedTokensHeld:         r.WeightedTokensHeld,
			TurnsLimit:                 r.TurnsLimit,
			TurnsUsed:                  r.TurnsUsed,
			TurnsHeld:                  r.TurnsHeld,
			DisplayUSDBudgetMicroCents: r.DisplayUSDBudgetMicroCents,
			DisplayUSDUsedMicroCents:   r.DisplayUSDUsedMicroCents,
			Paused:                     r.Paused,
		})
	}
	return wire.QuotaSummaryResult{Scopes: scopes}, nil
}

func (p *Plugin) handleBrakeStatus(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params struct {
		FactoryID string `json:"factory_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("brake.status", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := control.GetBrakeStatus(ctx, st, strings.TrimSpace(params.FactoryID))
	if err != nil {
		return nil, mapControlError(err)
	}
	return res, nil
}

func (p *Plugin) handleBrakeReset(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params struct {
		FactoryID  string          `json:"factory_id"`
		Actor      string          `json:"actor"`
		CallerKind wire.CallerKind `json:"caller_kind"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("brake.reset", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := control.ResetBrake(
		ctx, st, strings.TrimSpace(params.FactoryID), strings.TrimSpace(params.Actor),
		model.CallerKind(params.CallerKind), 0,
	)
	if err != nil {
		return nil, mapControlError(err)
	}
	return res, nil
}

func (p *Plugin) handleEmergencyStop(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.EmergencyStopParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("emergency_stop", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	p.mu.Lock()
	cleanup := p.cleanup
	p.mu.Unlock()
	res, err := control.EmergencyStop(ctx, st, control.EmergencyStopRequest{
		FactoryID:  strings.TrimSpace(params.FactoryID),
		Reason:     strings.TrimSpace(params.Reason),
		Actor:      strings.TrimSpace(params.Actor),
		CallerKind: model.CallerKind(params.CallerKind),
	}, cleanup)
	if err != nil {
		return nil, mapControlError(err)
	}
	p.emitEvent(wire.FactoryEventNotification{
		Kind:      wire.EventBrakeChanged,
		FactoryID: res.FactoryID,
		Summary:   "emergency stop verified",
	})
	return wire.EmergencyStopResult{
		OK:               true,
		FactoryID:        res.FactoryID,
		CommitMs:         res.CommitMS,
		CancelledWakeups: res.CancelledWakeups,
		TerminatedRuns:   res.TerminatedRuns,
		VerifiedStopped:  res.VerifiedStopped,
	}, nil
}

func (p *Plugin) handleEmergencyResume(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.EmergencyResumeParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("emergency_resume", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := strings.TrimSpace(params.FactoryID)
	err := control.EmergencyResume(ctx, st, control.EmergencyResumeRequest{
		FactoryID:  fid,
		Actor:      strings.TrimSpace(params.Actor),
		CallerKind: model.CallerKind(params.CallerKind),
		Reason:     strings.TrimSpace(params.Reason),
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	p.emitEvent(wire.FactoryEventNotification{
		Kind:      wire.EventBrakeChanged,
		FactoryID: fid,
		Summary:   "emergency stop resumed",
	})
	return wire.EmergencyResumeResult{OK: true, FactoryID: fid}, nil
}

func (p *Plugin) handleApprovalList(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.ApprovalListParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr("approval.list", err)
		}
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	rows, err := control.ListApprovals(
		ctx, st, strings.TrimSpace(params.FactoryID),
		model.ApprovalStatus(strings.TrimSpace(params.Status)),
		model.RiskLevel(strings.TrimSpace(string(params.RiskLevel))),
	)
	if err != nil {
		return nil, mapControlError(err)
	}
	out := make([]wire.ApprovalRecord, 0, len(rows))
	for _, r := range rows {
		var payload json.RawMessage
		if strings.TrimSpace(r.PayloadJSON) != "" {
			payload = json.RawMessage(r.PayloadJSON)
		}
		out = append(out, wire.ApprovalRecord{
			ApprovalID:   r.ID,
			FactoryID:    r.FactoryID,
			RunID:        r.StageRunID,
			ApprovalType: string(r.Type),
			RiskLevel:    wire.RiskLevel(r.RiskLevel),
			Status:       string(r.Status),
			Title:        r.GateName,
			Payload:      payload,
			CreatedAtMs:  r.CreatedAtMS,
		})
	}
	return wire.ApprovalListResult{Approvals: out}, nil
}

func (p *Plugin) handleApprovalDecide(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.ApprovalDecideParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("approval.decide", err)
	}
	if params.CallerKind == wire.CallerBot {
		if params.RiskLevel == wire.RiskL3 {
			return nil, &wire.RPCError{
				Code:    wire.ErrCodeForbidden,
				Message: "bot caller cannot approve L3 human-redline action",
			}
		}
		p.mu.Lock()
		allowBot := p.allowWorkerApprovals
		p.mu.Unlock()
		if !allowBot {
			return nil, &wire.RPCError{
				Code:    wire.ErrCodeForbidden,
				Message: "bot approvals disabled by allow_worker_approvals=false",
			}
		}
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := control.DecideApproval(ctx, st, control.ApprovalDecideRequest{
		ApprovalID:             strings.TrimSpace(params.ApprovalID),
		Decision:               string(params.Decision),
		RiskLevel:              model.RiskLevel(params.RiskLevel),
		CallerKind:             model.CallerKind(params.CallerKind),
		Actor:                  strings.TrimSpace(params.Actor),
		Comment:                strings.TrimSpace(params.Comment),
		IncreaseWeightedTokens: params.IncreaseWeightedTokens,
		IncreaseTurns:          params.IncreaseTurns,
	})
	if err != nil {
		return nil, mapControlError(err)
	}
	claimID := ""
	if len(res.ResumeClaimIDs) > 0 {
		claimID = res.ResumeClaimIDs[0]
	}
	p.emitEvent(wire.FactoryEventNotification{
		Kind:       wire.EventApprovalDecided,
		ApprovalID: res.ApprovalID,
		Summary:    string(res.Status),
	})
	return wire.ApprovalDecideResult{
		OK:            true,
		ApprovalID:    res.ApprovalID,
		Status:        string(res.Status),
		ResumeClaimID: claimID,
	}, nil
}

func (p *Plugin) handleBackupSnapshot(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	var params wire.BackupSnapshotParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr("backup.snapshot", err)
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := st.BackupSnapshot(ctx, strings.TrimSpace(params.DestPath))
	if err != nil {
		return nil, mapControlError(err)
	}
	return wire.BackupSnapshotResult{
		OK:         true,
		Path:       res.Path,
		SizeBytes:  res.Bytes,
		DurationMs: res.Duration.Milliseconds(),
	}, nil
}

func (p *Plugin) ensureStore(
	ctx context.Context,
	rawDataDir string,
	strict, litestream bool,
	renewInterval time.Duration,
) (int64, error) {
	trimmed := strings.TrimSpace(rawDataDir)
	if trimmed == "" {
		return 0, fmt.Errorf("%w: data_dir is required", store.ErrInvalidArgument)
	}
	if store.IsNetworkPathSyntax(trimmed) {
		return 0, fmt.Errorf("%w: remote data_dir %q rejected", store.ErrNetworkFilesystem, trimmed)
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	p.mu.Lock()
	if p.shuttingDown {
		p.mu.Unlock()
		return 0, store.ErrClosed
	}
	targetInterval := p.leaseRenewInterval
	if renewInterval > 0 {
		targetInterval = renewInterval
	}
	if targetInterval <= 0 {
		targetInterval = control.DefaultLeaseRenewInterval
	}
	if p.st != nil && p.dataDir == trimmed && p.strictDurability == strict && p.litestreamMode == litestream {
		lease := p.lease
		oldInterval := p.leaseRenewInterval
		oldCancel := p.leaseCancel
		oldDone := p.leaseDone
		var epoch int64
		if lease != nil {
			epoch = lease.Epoch()
		}
		p.mu.Unlock()

		if lease != nil && targetInterval != oldInterval {
			if oldCancel != nil {
				oldCancel()
			}
			if oldDone != nil {
				<-oldDone
			}
			leaseCtx, leaseCancel := context.WithCancel(context.Background())
			leaseDone := make(chan struct{})
			go runLeaseRenewLoop(leaseCtx, lease, targetInterval, leaseDone)
			p.mu.Lock()
			p.leaseCancel = leaseCancel
			p.leaseDone = leaseDone
			p.leaseRenewInterval = targetInterval
			p.mu.Unlock()
		}
		return epoch, nil
	}
	p.mu.Unlock()

	if err := p.closeStoreLocked(ctx, false); err != nil {
		return 0, err
	}

	factoryDir := filepath.Join(trimmed, "factory")
	st, err := store.Open(ctx, store.OpenOptions{
		DataDir:          factoryDir,
		StrictDurability: strict,
		LitestreamMode:   litestream,
	})
	if err != nil {
		return 0, err
	}

	lease, err := control.AcquireBootLease(ctx, st, control.LeaseConfig{})
	if err != nil {
		_ = st.Close()
		return 0, err
	}

	leaseCtx, leaseCancel := context.WithCancel(context.Background())
	leaseDone := make(chan struct{})
	go runLeaseRenewLoop(leaseCtx, lease, targetInterval, leaseDone)

	p.mu.Lock()
	p.st = st
	p.lease = lease
	p.leaseCancel = leaseCancel
	p.leaseDone = leaseDone
	p.leaseRenewInterval = targetInterval
	p.dataDir = trimmed
	p.strictDurability = strict
	p.litestreamMode = litestream
	p.mu.Unlock()

	return lease.Epoch(), nil
}

func (p *Plugin) closeStore(ctx context.Context, drain bool) error {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	return p.closeStoreLocked(ctx, drain)
}

func (p *Plugin) closeStoreLocked(ctx context.Context, drain bool) error {
	p.mu.Lock()
	st := p.st
	lease := p.lease
	leaseCancel := p.leaseCancel
	leaseDone := p.leaseDone
	p.st = nil
	p.lease = nil
	p.leaseCancel = nil
	p.leaseDone = nil
	p.mu.Unlock()

	if leaseCancel != nil {
		leaseCancel()
	}
	if leaseDone != nil {
		<-leaseDone
	}
	var errs []error
	if lease != nil {
		stopCtx, cancel := context.WithTimeout(ctxOrBg(ctx), time.Second)
		if drain {
			_ = lease.BeginDrain(stopCtx)
		}
		if err := lease.Stop(stopCtx); err != nil && !errors.Is(err, store.ErrClosed) {
			errs = append(errs, err)
		}
		cancel()
	}
	if st != nil {
		if err := st.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Plugin) requireStore() (*store.Store, *wire.RPCError) {
	p.mu.Lock()
	st := p.st
	p.mu.Unlock()
	if st == nil {
		return nil, &wire.RPCError{
			Code:    wire.ErrCodeConflict,
			Message: "factory plugin store is not initialized or disabled",
		}
	}
	return st, nil
}

func (p *Plugin) emitStatus(state wire.ConnectionState, summary string) {
	p.emitEvent(wire.FactoryEventNotification{
		Kind:    wire.EventPluginStatus,
		State:   state,
		Summary: summary,
	})
}

func (p *Plugin) emitEvent(ev wire.FactoryEventNotification) {
	p.mu.Lock()
	peer := p.peer
	p.mu.Unlock()
	if peer == nil {
		return
	}
	ev.Seq = p.eventSeq.Add(1)
	if ev.TimestampMs == 0 {
		ev.TimestampMs = model.NowMS()
	}
	_ = peer.Notify(wire.NotificationFactoryEvent, ev)
}

func parseLeaseRenewInterval(settings map[string]any) time.Duration {
	if settings == nil {
		return control.DefaultLeaseRenewInterval
	}
	raw, ok := settings["lease_renew_interval_ms"]
	if !ok || raw == nil {
		return control.DefaultLeaseRenewInterval
	}
	var ms int64
	switch v := raw.(type) {
	case float64:
		ms = int64(v)
	case int:
		ms = int64(v)
	case int64:
		ms = v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			ms = n
		}
	default:
		return control.DefaultLeaseRenewInterval
	}
	if ms <= 0 {
		return control.DefaultLeaseRenewInterval
	}
	d := time.Duration(ms) * time.Millisecond
	if d < 20*time.Millisecond {
		return 20 * time.Millisecond
	}
	return d
}

func runLeaseRenewLoop(
	ctx context.Context,
	lease *control.ControllerLease,
	interval time.Duration,
	done chan struct{},
) {
	defer close(done)
	if interval < 20*time.Millisecond {
		interval = control.DefaultLeaseRenewInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			renewCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := lease.Renew(renewCtx, true)
			cancel()
			if errors.Is(err, control.ErrLeaseFenced) {
				return
			}
		}
	}
}

func ensureFactoryTx(ctx context.Context, tx *store.WriteTx, factoryID string, nowMS int64) error {
	_, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO factories (id, name, status, issue_prefix, created_at_ms, updated_at_ms)
		 VALUES (?, ?, 'active', ?, ?, ?)`,
		factoryID, factoryID, factoryID, nowMS, nowMS,
	)
	return err
}

func ensureProjectTx(ctx context.Context, tx *store.WriteTx, factoryID, projectID string, nowMS int64) error {
	_, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO projects (id, factory_id, name, status, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, 'active', ?, ?)`,
		projectID, factoryID, projectID, nowMS, nowMS,
	)
	return err
}

func ensureAgentTx(ctx context.Context, tx *store.WriteTx, factoryID, agentID string, nowMS int64) error {
	_, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO agents (id, factory_id, name, status, lifecycle_state, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, 'idle', 'ready', ?, ?)`,
		agentID, factoryID, agentID, nowMS, nowMS,
	)
	return err
}

func ensureStageRunTx(ctx context.Context, tx *store.WriteTx, factoryID, projectID, agentID, issueID, runID string, nowMS int64) error {
	var nullProj, nullIssue sql.NullString
	if projectID != "" {
		nullProj = sql.NullString{String: projectID, Valid: true}
	}
	if issueID != "" {
		nullIssue = sql.NullString{String: issueID, Valid: true}
	}
	_, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO stage_runs (
		     id, factory_id, agent_id, issue_id, project_id, status, created_at_ms, updated_at_ms
		 ) VALUES (?, ?, ?, ?, ?, 'queued', ?, ?)`,
		runID, factoryID, agentID, nullIssue, nullProj, nowMS, nowMS,
	)
	return err
}

func ensureCheckoutPrereqs(ctx context.Context, st *store.Store, factoryID, issueID, agentID, runID string, nowMS int64) error {
	return st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var exists int
		if err := tx.QueryRowContext(
			wctx, `SELECT 1 FROM issues WHERE id = ? AND factory_id = ?`, issueID, factoryID,
		).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		if err := ensureAgentTx(wctx, tx, factoryID, agentID, nowMS); err != nil {
			return err
		}
		return ensureStageRunTx(wctx, tx, factoryID, "", agentID, issueID, runID, nowMS)
	})
}

func ensureAgentIfFactoryExists(ctx context.Context, st *store.Store, factoryID, agentID string, nowMS int64) error {
	return st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var exists int
		if err := tx.QueryRowContext(wctx, `SELECT 1 FROM factories WHERE id = ?`, factoryID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		return ensureAgentTx(wctx, tx, factoryID, agentID, nowMS)
	})
}

func ensureReservePrereqs(ctx context.Context, st *store.Store, factoryID, projectID, agentID, runID string, nowMS int64) error {
	return st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var exists int
		if err := tx.QueryRowContext(wctx, `SELECT 1 FROM factories WHERE id = ?`, factoryID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		if projectID != "" {
			if err := ensureProjectTx(wctx, tx, factoryID, projectID, nowMS); err != nil {
				return err
			}
		}
		if err := ensureAgentTx(wctx, tx, factoryID, agentID, nowMS); err != nil {
			return err
		}
		return ensureStageRunTx(wctx, tx, factoryID, projectID, agentID, "", runID, nowMS)
	})
}

func mapControlError(err error) *wire.RPCError {
	if err == nil {
		return nil
	}
	var forbErr *control.ForbiddenError
	if errors.As(err, &forbErr) || errors.Is(err, control.ErrForbiddenBotL3) {
		return &wire.RPCError{Code: wire.ErrCodeForbidden, Message: err.Error()}
	}
	var chkErr *control.CheckoutConflictError
	if errors.As(err, &chkErr) {
		data, _ := json.Marshal(map[string]any{
			"code":             chkErr.Code,
			"issue_id":         chkErr.IssueID,
			"status":           chkErr.Status,
			"holder_agent_id":  chkErr.HolderAgentID,
			"holder_run_id":    chkErr.HolderRunID,
			"execution_run_id": chkErr.ExecutionRunID,
		})
		return &wire.RPCError{Code: wire.ErrCodeConflict, Message: chkErr.Error(), Data: data}
	}
	var budErr *control.BudgetHardStopError
	if errors.As(err, &budErr) {
		data, _ := json.Marshal(map[string]any{
			"scope_type":  budErr.ScopeType,
			"scope_id":    budErr.ScopeID,
			"metric":      budErr.Metric,
			"observed":    budErr.Observed,
			"limit":       budErr.Limit,
			"incident_id": budErr.IncidentID,
			"approval_id": budErr.ApprovalID,
		})
		return &wire.RPCError{Code: wire.ErrCodeConflict, Message: budErr.Error(), Data: data}
	}
	if errors.Is(err, control.ErrConflict) || errors.Is(err, control.ErrBudgetHardStop) ||
		errors.Is(err, control.ErrAgentSlotsFull) {
		return &wire.RPCError{Code: wire.ErrCodeConflict, Message: err.Error()}
	}
	if errors.Is(err, control.ErrNotFound) || errors.Is(err, store.ErrNotFound) {
		return &wire.RPCError{Code: wire.ErrCodeNotFound, Message: err.Error()}
	}
	if errors.Is(err, store.ErrInvalidArgument) {
		return &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: err.Error()}
	}
	return &wire.RPCError{Code: wire.ErrCodeInternal, Message: err.Error()}
}

func invalidParamsErr(method string, err error) *wire.RPCError {
	return &wire.RPCError{
		Code:    wire.ErrCodeInvalidParams,
		Message: fmt.Sprintf("invalid %s params: %v", method, err),
	}
}

func normalizeJSONBytes(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "{}"
	}
	return trimmed
}

func clampPriority(p int) int {
	if p < 0 {
		return 0
	}
	if p > 4 {
		return 4
	}
	return p
}

func ctxOrBg(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func runServe() int {
	rpcOut := os.Stdout
	os.Stdout = os.Stderr

	plugin := NewPlugin()
	peer := wire.NewPeer(os.Stdin, rpcOut, plugin.HandleRPC)
	plugin.AttachPeer(peer)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	runDone := make(chan error, 1)
	go func() {
		runDone <- peer.Run()
	}()

	select {
	case <-plugin.shutdownCh:
		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		peer.WaitRequests(waitCtx)
		cancel()
		_ = peer.Close()
		_ = plugin.Close(context.Background())
		return 0
	case <-sigCh:
		_ = plugin.Close(context.Background())
		_ = peer.Close()
		return 0
	case err := <-runDone:
		_ = plugin.Close(context.Background())
		if err != nil {
			fmt.Fprintf(os.Stderr, "factory plugin exited with error: %v\n", err)
			return 1
		}
		return 0
	}
}

func main() {
	sub := "serve"
	if len(os.Args) > 1 {
		sub = strings.ToLower(strings.TrimSpace(os.Args[1]))
	}
	switch sub {
	case "serve":
		os.Exit(runServe())
	case "version", "--version", "-v":
		fmt.Printf("neowarp-plugin-factory %s (protocol factory.v%d)\n", PluginVersion, wire.ProtocolVersion)
	case "hook":
		fmt.Fprintln(os.Stderr, "neowarp-plugin-factory hook: phase 2 policy hook gate stub")
		os.Exit(2)
	case "mcp":
		fmt.Fprintln(os.Stderr, "neowarp-plugin-factory mcp: phase 2 bot supervision MCP stub")
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "usage: neowarp-plugin-factory [serve|hook|mcp|version]\n")
		os.Exit(2)
	}
}
