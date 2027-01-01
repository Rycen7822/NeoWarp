package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/continuity"
	"github.com/Rycen7822/NeoWarp/plugins/factory/control"
	"github.com/Rycen7822/NeoWarp/plugins/factory/engine"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/policy"
	"github.com/Rycen7822/NeoWarp/plugins/factory/prwatch"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
	"github.com/Rycen7822/NeoWarp/plugins/factory/triggers"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

// HandleRPC dispatches all inbound factory.v1 Host-to-Plugin JSON-RPC 2.0 requests.
func (p *Plugin) HandleRPC(ctx context.Context, method string, raw json.RawMessage) (any, *wire.RPCError) {
	res, rpcErr := p.dispatchRPC(ctx, method, raw)
	if method != wire.MethodFactoryShutdown {
		p.scheduleIdleShrink()
	}
	return res, rpcErr
}

func (p *Plugin) dispatchRPC(ctx context.Context, method string, raw json.RawMessage) (any, *wire.RPCError) {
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
		return p.handleFactoryList(ctx, raw)
	case wire.MethodFactoryGet:
		return p.handleFactoryGet(ctx, raw)
	case wire.MethodFactoryDelete:
		return p.handleFactoryDelete(ctx, raw)
	case wire.MethodFactoryCompile:
		return p.handleFactoryCompile(ctx, raw)
	case wire.MethodFactoryReload:
		return p.handleFactoryReload(ctx, raw)
	case wire.MethodFactoryRunStart:
		return p.handleRunStart(ctx, raw)
	case wire.MethodFactoryRunList:
		return p.handleRunList(ctx, raw)
	case wire.MethodFactoryRunGet:
		return p.handleRunGet(ctx, raw)
	case wire.MethodFactoryRunPause:
		return p.handleRunPause(ctx, raw)
	case wire.MethodFactoryRunResume:
		return p.handleRunResume(ctx, raw)
	case wire.MethodFactoryRunCancel:
		return p.handleRunCancel(ctx, raw)
	case wire.MethodFactoryRunFork:
		return p.handleRunFork(ctx, raw)
	case wire.MethodFactoryRunRewind:
		return p.handleRunRewind(ctx, raw)
	case wire.MethodFactoryStageLogs:
		return p.handleStageLogs(ctx, raw)
	case wire.MethodFactoryBenchmarkRun:
		return p.handleBenchmarkRun(ctx, raw)
	case wire.MethodFactoryBenchmarkCompare:
		return p.handleBenchmarkCompare(raw)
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
	case wire.MethodFactoryPRWatchList:
		return p.handlePRWatchList(ctx, raw)
	case wire.MethodFactoryPRWatchSync:
		return p.handlePRWatchSync(ctx, raw)
	case wire.MethodFactoryScorerList:
		return p.handleScorerList(ctx, raw)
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

func decodeReq[T any](method string, raw json.RawMessage, allowEmpty bool) (T, *wire.RPCError) {
	var out T
	if allowEmpty && len(raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, invalidParamsErr(method, err)
	}
	return out, nil
}

func withStoreReq[T any](
	p *Plugin,
	method string,
	raw json.RawMessage,
	allowEmpty bool,
	fn func(st *store.Store, params T) (any, error),
) (any, *wire.RPCError) {
	params, rpcErr := decodeReq[T](method, raw, allowEmpty)
	if rpcErr != nil {
		return nil, rpcErr
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := fn(st, params)
	if err != nil {
		return nil, mapControlError(err)
	}
	return res, nil
}

func withEngineReq[T any](
	p *Plugin,
	method string,
	raw json.RawMessage,
	allowEmpty bool,
	fn func(eng *engine.Service, params T) (any, error),
) (any, *wire.RPCError) {
	params, rpcErr := decodeReq[T](method, raw, allowEmpty)
	if rpcErr != nil {
		return nil, rpcErr
	}
	eng, rpcErr := p.ensureEngineStarted()
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := fn(eng, params)
	if err != nil {
		return nil, mapControlError(err)
	}
	return res, nil
}

const factorySelectSQL = `SELECT f.id, f.name, f.root_dir, f.status, f.issue_prefix, f.safety_preset_override,
	        f.allow_worker_approvals, f.control_epoch, COALESCE(f.pause_reason, ''),
	        (SELECT COUNT(*) FROM blueprint_runs br
	         WHERE br.factory_id = f.id AND br.status IN ('queued', 'running', 'waiting_human', 'waiting_gate')),
	        (SELECT COUNT(*) FROM approvals a
	         WHERE a.factory_id = f.id AND a.status = 'pending')
	 FROM factories f`

func scanFactoryRecord(scan func(...any) error, globalSafety model.SafetyPreset) (factoryRecord, error) {
	var (
		rec         factoryRecord
		allowInt    int
		pauseReason string
	)
	if err := scan(
		&rec.FactoryID, &rec.Name, &rec.RootDir, &rec.Status, &rec.IssuePrefix,
		&rec.SafetyPresetOverride, &allowInt, &rec.ControlEpoch,
		&pauseReason, &rec.ActiveRuns, &rec.PendingApprovals,
	); err != nil {
		return rec, err
	}
	rec.AllowWorkerApprovals = allowInt == 1
	rec.EmergencyStopped = pauseReason == "emergency_stop"
	rec.EffectiveSafetyPreset = string(model.TightenSafetyPreset(globalSafety, model.SafetyPreset(rec.SafetyPresetOverride)))
	return rec, nil
}

type factoryRegisterParams struct {
	FactoryID            string            `json:"factory_id"`
	Name                 string            `json:"name,omitempty"`
	RootDir              string            `json:"root_dir,omitempty"`
	IssuePrefix          string            `json:"issue_prefix,omitempty"`
	SafetyPresetOverride wire.SafetyPreset `json:"safety_preset_override,omitempty"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals,omitempty"`
}

type factoryRecord struct {
	FactoryID               string          `json:"factory_id"`
	Name                    string          `json:"name"`
	RootDir                 string          `json:"root_dir,omitempty"`
	Status                  string          `json:"status"`
	IssuePrefix             string          `json:"issue_prefix"`
	SafetyPresetOverride    string          `json:"safety_preset_override,omitempty"`
	EffectiveSafetyPreset   string          `json:"effective_safety_preset,omitempty"`
	AllowWorkerApprovals    bool            `json:"allow_worker_approvals,omitempty"`
	ActiveRuns              int             `json:"active_runs,omitempty"`
	PendingApprovals        int             `json:"pending_approvals,omitempty"`
	EmergencyStopped        bool            `json:"emergency_stopped,omitempty"`
	ControlEpoch            int64           `json:"control_epoch"`
	LatestBlueprintSnapshot json.RawMessage `json:"latest_blueprint_snapshot_json,omitempty"`
}

func deriveIssuePrefixBase(name string) string {
	var b strings.Builder
	for i := 0; i < len(name) && b.Len() < 8; i++ {
		ch := name[i]
		switch {
		case ch >= 'a' && ch <= 'z':
			b.WriteByte(ch - ('a' - 'A'))
		case ch >= 'A' && ch <= 'Z':
			b.WriteByte(ch)
		case ch >= '0' && ch <= '9' && b.Len() > 0:
			b.WriteByte(ch)
		}
	}
	if b.Len() < 2 {
		return "FAC"
	}
	return b.String()
}

func resolveUniqueIssuePrefixTx(ctx context.Context, tx *store.WriteTx, fid, name, requested string) (string, error) {
	cleanReq := strings.ToUpper(strings.TrimSpace(requested))
	if cleanReq != "" {
		return cleanReq, nil
	}
	var existing string
	if err := tx.QueryRowContext(ctx, `SELECT issue_prefix FROM factories WHERE id = ?`, fid).Scan(&existing); err == nil && existing != "" {
		return existing, nil
	}
	base := deriveIssuePrefixBase(name)
	for n := 1; n <= 999; n++ {
		candidate := base
		if n > 1 {
			candidate = fmt.Sprintf("%s%d", base, n)
		}
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT id FROM factories WHERE issue_prefix = ?`, candidate).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) || owner == fid {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
	}
	return fid, nil
}

func (p *Plugin) handleFactoryRegister(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "factory.register", raw, false, func(st *store.Store, params factoryRegisterParams) (any, error) {
		fid := firstString(params.FactoryID, model.NewUUIDv7())
		name := firstString(params.Name, fid)
		rootDir := strings.TrimSpace(params.RootDir)
		safetyOverride := ""
		if strings.TrimSpace(string(params.SafetyPresetOverride)) != "" {
			safetyOverride = string(wire.TightenSafetyPreset(params.SafetyPresetOverride))
		}
		nowMS := model.NowMS()
		var resolvedPrefix, resolvedRootDir string
		err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			prefix, pErr := resolveUniqueIssuePrefixTx(wctx, tx, fid, name, params.IssuePrefix)
			if pErr != nil {
				return pErr
			}
			resolvedPrefix = prefix
			if _, err := tx.ExecContext(
				wctx,
				`INSERT INTO factories (
				     id, name, root_dir, status, safety_preset_override, allow_worker_approvals,
				     issue_prefix, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, 'active', ?, ?, ?, ?, ?)
				 ON CONFLICT(id) DO UPDATE SET
				     name = excluded.name,
				     root_dir = CASE WHEN excluded.root_dir <> '' THEN excluded.root_dir ELSE factories.root_dir END,
				     issue_prefix = excluded.issue_prefix,
				     safety_preset_override = excluded.safety_preset_override,
				     allow_worker_approvals = excluded.allow_worker_approvals,
				     updated_at_ms = excluded.updated_at_ms`,
				fid, name, rootDir, safetyOverride, boolInt(params.AllowWorkerApprovals), prefix, nowMS, nowMS,
			); err != nil {
				return err
			}
			return tx.QueryRowContext(wctx, `SELECT root_dir FROM factories WHERE id = ?`, fid).Scan(&resolvedRootDir)
		})
		if err != nil {
			return nil, err
		}
		eff := model.TightenSafetyPreset(p.currentSafetyPreset(), model.SafetyPreset(safetyOverride))
		return factoryRecord{
			FactoryID: fid, Name: name, RootDir: resolvedRootDir, Status: string(model.FactoryActive),
			IssuePrefix: resolvedPrefix, SafetyPresetOverride: safetyOverride,
			EffectiveSafetyPreset: string(eff), AllowWorkerApprovals: params.AllowWorkerApprovals,
		}, nil
	})
}

func (p *Plugin) handleFactoryList(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type listReq struct {
		IncludeArchived bool `json:"include_archived,omitempty"`
	}
	params, rpcErr := decodeReq[listReq]("factory.list", raw, true)
	if rpcErr != nil {
		return nil, rpcErr
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	globalSafety := p.currentSafetyPreset()
	query := factorySelectSQL + ` WHERE f.status <> 'archived' ORDER BY f.created_at_ms ASC, f.id ASC`
	if params.IncludeArchived {
		query = factorySelectSQL + ` ORDER BY f.created_at_ms ASC, f.id ASC`
	}
	var items []factoryRecord
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		rows, err := tx.QueryContext(rctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanFactoryRecord(rows.Scan, globalSafety)
			if err != nil {
				return err
			}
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
	type getReq struct {
		FactoryID string `json:"factory_id"`
	}
	return withStoreReq(p, "factory.get", raw, false, func(st *store.Store, params getReq) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		if fid == "" {
			return nil, fmt.Errorf("%w: factory_id is required", store.ErrInvalidArgument)
		}
		globalSafety := p.currentSafetyPreset()
		var rec factoryRecord
		err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
			var qErr error
			rec, qErr = scanFactoryRecord(tx.QueryRowContext(rctx, factorySelectSQL+` WHERE f.id = ?`, fid).Scan, globalSafety)
			if errors.Is(qErr, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			if qErr != nil {
				return qErr
			}
			var snapRaw sql.NullString
			if err := tx.QueryRowContext(
				rctx,
				`SELECT json(compiled_ir_jsonb) FROM blueprint_definitions
				 WHERE factory_id = ? ORDER BY created_at_ms DESC, id DESC LIMIT 1`,
				fid,
			).Scan(&snapRaw); err == nil && strings.TrimSpace(snapRaw.String) != "" {
				rec.LatestBlueprintSnapshot = json.RawMessage(snapRaw.String)
			}
			return nil
		})
		return rec, err
	})
}

func (p *Plugin) handleFactoryDelete(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type delReq struct {
		FactoryID string `json:"factory_id"`
	}
	return withStoreReq(p, "factory.delete", raw, false, func(st *store.Store, params delReq) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		if fid == "" {
			return nil, fmt.Errorf("%w: factory_id is required", store.ErrInvalidArgument)
		}
		nowMS := model.NowMS()
		err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			suffix := "#archived-" + fid
			if len(fid) > 8 {
				suffix = "#archived-" + fid[:8]
			}
			res, err := tx.ExecContext(
				wctx,
				`UPDATE factories
				 SET status = 'archived',
				     issue_prefix = CASE WHEN instr(issue_prefix, '#archived-') > 0 THEN issue_prefix ELSE issue_prefix || ? END,
				     updated_at_ms = ?
				 WHERE id = ?`,
				suffix, nowMS, fid,
			)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return store.ErrNotFound
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "factory_id": fid}, nil
	})
}

type compileResponse struct {
	OK                    bool                   `json:"ok"`
	Changed               bool                   `json:"changed,omitempty"`
	DefinitionID          string                 `json:"definition_id,omitempty"`
	BlueprintName         string                 `json:"blueprint_name,omitempty"`
	SchemaVersion         string                 `json:"schema_version,omitempty"`
	BlueprintSHA256       string                 `json:"blueprint_sha256,omitempty"`
	SafetyPreset          model.SafetyPreset     `json:"safety_preset,omitempty"`
	Stages                []string               `json:"stages,omitempty"`
	Workers               []string               `json:"workers,omitempty"`
	Benchmarks            []string               `json:"benchmarks,omitempty"`
	Diagnostics           []blueprint.Diagnostic `json:"diagnostics,omitempty"`
	BlueprintSnapshotJSON json.RawMessage        `json:"blueprint_snapshot_json,omitempty"`
}

func formatCompileResponse(res *blueprint.CompileResult, defID string, changed bool) compileResponse {
	out := compileResponse{OK: true, Changed: changed, DefinitionID: defID}
	if res == nil {
		return out
	}
	out.Diagnostics = res.Diagnostics
	if bp := res.Blueprint; bp != nil {
		out.BlueprintName = bp.FactoryName
		out.SchemaVersion = bp.SchemaVersion
		out.BlueprintSHA256 = bp.SHA256
		out.SafetyPreset = bp.SafetyPreset
		out.Stages = append([]string(nil), bp.StageOrder...)
		if len(bp.SnapshotJSON) > 0 {
			out.BlueprintSnapshotJSON = append(json.RawMessage(nil), bp.SnapshotJSON...)
		}
		for name := range bp.Workers {
			out.Workers = append(out.Workers, name)
		}
		slices.Sort(out.Workers)
		for slug := range bp.Benchmarks {
			out.Benchmarks = append(out.Benchmarks, slug)
		}
		slices.Sort(out.Benchmarks)
	}
	return out
}

func (p *Plugin) handleFactoryCompile(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type compileReq struct {
		FactoryID             string            `json:"factory_id,omitempty"`
		RootDir               string            `json:"root_dir"`
		StrictImports         bool              `json:"strict_imports,omitempty"`
		FactorySafetyOverride wire.SafetyPreset `json:"safety_preset_override,omitempty"`
	}
	params, rpcErr := decodeReq[compileReq]("factory.compile", raw, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	rootDir := strings.TrimSpace(params.RootDir)
	if rootDir == "" {
		return nil, &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "root_dir is required"}
	}
	eng, rpcErr := p.ensureEngineStarted()
	if rpcErr != nil {
		return nil, rpcErr
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := firstString(params.FactoryID, "default")
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		return ensureFactoryTx(wctx, tx, fid, model.NowMS())
	}); err != nil {
		return nil, mapControlError(err)
	}

	var (
		res   *blueprint.CompileResult
		defID string
		err   error
	)
	if params.StrictImports || strings.TrimSpace(string(params.FactorySafetyOverride)) != "" {
		comp := blueprint.NewCompiler(blueprint.CompileOptions{
			GlobalSafetyPreset:    p.currentSafetyPreset(),
			FactorySafetyOverride: model.SafetyPreset(params.FactorySafetyOverride),
			StrictImports:         params.StrictImports,
			ImportCacheDir:        filepath.Join(st.DataDir(), "imports-cache"),
			SkillScanner:          p.getSkillScanner(),
		})
		res, defID, err = comp.CompileAndPersist(ctx, st, fid, rootDir)
	} else {
		res, defID, err = eng.CompileFactory(ctx, fid, rootDir)
	}
	if err != nil {
		return nil, mapBlueprintError(res, err)
	}
	return formatCompileResponse(res, defID, true), nil
}

func (p *Plugin) handleFactoryReload(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type reloadReq struct {
		FactoryID string `json:"factory_id"`
		RootDir   string `json:"root_dir"`
	}
	params, rpcErr := decodeReq[reloadReq]("factory.reload", raw, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	rootDir := strings.TrimSpace(params.RootDir)
	if rootDir == "" {
		return nil, &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "root_dir is required"}
	}
	eng, rpcErr := p.ensureEngineStarted()
	if rpcErr != nil {
		return nil, rpcErr
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := firstString(params.FactoryID, "default")
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		return ensureFactoryTx(wctx, tx, fid, model.NowMS())
	}); err != nil {
		return nil, mapControlError(err)
	}
	changed, res, defID, err := eng.ReloadFactory(ctx, fid, rootDir)
	if err != nil {
		return nil, mapBlueprintError(res, err)
	}
	return formatCompileResponse(res, defID, changed), nil
}

func (p *Plugin) handleRunStart(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type runStartReq struct {
		FactoryID             string            `json:"factory_id"`
		ProjectID             string            `json:"project_id,omitempty"`
		IssueID               string            `json:"issue_id,omitempty"`
		RootDir               string            `json:"root_dir,omitempty"`
		DefinitionID          string            `json:"definition_id,omitempty"`
		WorkDir               string            `json:"work_dir,omitempty"`
		BaseRef               string            `json:"base_ref,omitempty"`
		OriginDedupKey        string            `json:"origin_dedup_key,omitempty"`
		IdempotencyKey        string            `json:"idempotency_key,omitempty"`
		FactorySafetyOverride wire.SafetyPreset `json:"safety_preset_override,omitempty"`
		InitialContext        map[string]any    `json:"initial_context,omitempty"`
		ExecuteSync           bool              `json:"execute_sync,omitempty"`
	}
	params, rpcErr := decodeReq[runStartReq]("run.start", raw, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	eng, rpcErr := p.ensureEngineStarted()
	if rpcErr != nil {
		return nil, rpcErr
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := firstString(params.FactoryID, "default")
	projID := strings.TrimSpace(params.ProjectID)
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if err := ensureFactoryTx(wctx, tx, fid, model.NowMS()); err != nil {
			return err
		}
		if projID != "" {
			return ensureProjectTx(wctx, tx, fid, projID, model.NowMS())
		}
		return nil
	}); err != nil {
		return nil, mapControlError(err)
	}

	p.mu.Lock()
	cfgOverride := p.factorySafetyOverrides[fid]
	p.mu.Unlock()
	override := model.SafetyPreset(wire.TightenSafetyPreset(cfgOverride, params.FactorySafetyOverride))
	if cfgOverride == "" && params.FactorySafetyOverride == "" {
		override = ""
	}

	res, err := eng.StartRun(ctx, engine.StartRunRequest{
		FactoryID:             fid,
		ProjectID:             projID,
		IssueID:               strings.TrimSpace(params.IssueID),
		RootDir:               strings.TrimSpace(params.RootDir),
		DefinitionID:          strings.TrimSpace(params.DefinitionID),
		WorkDir:               strings.TrimSpace(params.WorkDir),
		BaseRef:               strings.TrimSpace(params.BaseRef),
		OriginDedupKey:        firstString(params.OriginDedupKey, params.IdempotencyKey),
		FactorySafetyOverride: override,
		InitialContext:        params.InitialContext,
		ExecuteSync:           params.ExecuteSync,
	})
	if err != nil {
		return nil, mapBlueprintError(nil, err)
	}
	return res, nil
}

func (p *Plugin) handleRunList(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type listReq struct {
		FactoryID string `json:"factory_id"`
		Status    string `json:"status,omitempty"`
		Limit     int    `json:"limit,omitempty"`
	}
	return withEngineReq(p, "run.list", raw, true, func(eng *engine.Service, params listReq) (any, error) {
		runs, err := eng.ListRuns(
			ctx, strings.TrimSpace(params.FactoryID),
			model.BlueprintRunStatus(strings.TrimSpace(params.Status)), params.Limit,
		)
		if err != nil {
			return nil, err
		}
		return map[string]any{"runs": runs}, nil
	})
}

func (p *Plugin) handleRunGet(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type getReq struct {
		RunID string `json:"run_id"`
	}
	return withEngineReq(p, "run.get", raw, false, func(eng *engine.Service, params getReq) (any, error) {
		return eng.GetRun(ctx, strings.TrimSpace(params.RunID))
	})
}

func (p *Plugin) handleRunPause(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type pauseReq struct {
		RunID  string `json:"run_id"`
		Reason string `json:"reason,omitempty"`
	}
	return withEngineReq(p, "run.pause", raw, false, func(eng *engine.Service, params pauseReq) (any, error) {
		rid := strings.TrimSpace(params.RunID)
		if err := eng.PauseRun(ctx, rid, strings.TrimSpace(params.Reason)); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "run_id": rid}, nil
	})
}

func (p *Plugin) handleRunResume(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type resumeReq struct {
		RunID string `json:"run_id"`
	}
	return withEngineReq(p, "run.resume", raw, false, func(eng *engine.Service, params resumeReq) (any, error) {
		rid := strings.TrimSpace(params.RunID)
		if err := eng.ResumeRun(ctx, rid); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "run_id": rid}, nil
	})
}

type runForkOrRewindReq struct {
	SourceRunID  string `json:"source_run_id,omitempty"`
	RunID        string `json:"run_id,omitempty"`
	CheckpointID string `json:"checkpoint_id,omitempty"`
	StageRunID   string `json:"stage_run_id,omitempty"`
	RerunLast    bool   `json:"rerun_last,omitempty"`
	WorkDir      string `json:"work_dir,omitempty"`
	WorktreeDir  string `json:"worktree_dir,omitempty"`
	Actor        string `json:"actor,omitempty"`
	ExecuteSync  bool   `json:"execute_sync,omitempty"`
}

func (p *Plugin) resolveForkTargets(ctx context.Context, req runForkOrRewindReq) (string, string, *wire.RPCError) {
	srcRunID := firstString(req.SourceRunID, req.RunID)
	cpID := strings.TrimSpace(req.CheckpointID)
	if srcRunID == "" {
		return "", "", &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "source_run_id or run_id is required"}
	}
	if cpID != "" {
		return srcRunID, cpID, nil
	}
	stageRunID := strings.TrimSpace(req.StageRunID)
	if stageRunID == "" {
		return "", "", &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "checkpoint_id or stage_run_id is required"}
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return "", "", rpcErr
	}
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		qErr := tx.QueryRowContext(
			rctx,
			`SELECT id FROM stage_checkpoints
			 WHERE blueprint_run_id = ? AND stage_run_id = ?
			 ORDER BY created_at_ms DESC, id DESC LIMIT 1`,
			srcRunID, stageRunID,
		).Scan(&cpID)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		return qErr
	})
	if err != nil {
		return "", "", mapControlError(err)
	}
	return srcRunID, cpID, nil
}

func (p *Plugin) handleRunFork(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return p.handleRunForkOrRewind(ctx, raw, false)
}

func (p *Plugin) handleRunRewind(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return p.handleRunForkOrRewind(ctx, raw, true)
}

func (p *Plugin) handleRunForkOrRewind(ctx context.Context, raw json.RawMessage, rewind bool) (any, *wire.RPCError) {
	method := "run.fork"
	if rewind {
		method = "run.rewind"
	}
	params, rpcErr := decodeReq[runForkOrRewindReq](method, raw, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	srcRunID, cpID, rpcErr := p.resolveForkTargets(ctx, params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	eng, rpcErr := p.ensureEngineStarted()
	if rpcErr != nil {
		return nil, rpcErr
	}
	req := engine.ForkRunRequest{
		SourceRunID:  srcRunID,
		CheckpointID: cpID,
		RerunLast:    params.RerunLast,
		WorkDir:      strings.TrimSpace(params.WorkDir),
		WorktreeDir:  strings.TrimSpace(params.WorktreeDir),
		Actor:        strings.TrimSpace(params.Actor),
		ExecuteSync:  params.ExecuteSync,
	}
	var (
		res engine.ForkRunResult
		err error
	)
	if rewind {
		res, err = eng.RewindRun(ctx, req)
	} else {
		res, err = eng.ForkRun(ctx, req)
	}
	if err != nil {
		return nil, mapControlError(err)
	}
	return res, nil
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
	type cancelReq struct {
		FactoryID string `json:"factory_id,omitempty"`
		RunID     string `json:"run_id"`
		Reason    string `json:"reason,omitempty"`
	}
	params, rpcErr := decodeReq[cancelReq]("run.cancel", raw, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := strings.TrimSpace(params.FactoryID)
	rid := strings.TrimSpace(params.RunID)
	reason := strings.TrimSpace(params.Reason)
	if rid == "" {
		return nil, &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "run_id is required"}
	}

	var isBlueprintRun bool
	_ = st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var one int
		if err := tx.QueryRowContext(rctx, `SELECT 1 FROM blueprint_runs WHERE id = ?`, rid).Scan(&one); err == nil {
			isBlueprintRun = true
		}
		return nil
	})
	if isBlueprintRun {
		eng, eErr := p.ensureEngineStarted()
		if eErr != nil {
			return nil, eErr
		}
		if err := eng.CancelRun(ctx, rid, reason); err != nil {
			return nil, mapControlError(err)
		}
		return runCancelResult{OK: true, RunID: rid}, nil
	}

	if fid == "" {
		return nil, &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: "factory_id is required for stage run cancel"}
	}
	nowMS := model.NowMS()
	var issueID string
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var issue sql.NullString
		qErr := tx.QueryRowContext(
			wctx, `SELECT issue_id FROM stage_runs WHERE id = ? AND factory_id = ?`, rid, fid,
		).Scan(&issue)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if qErr != nil {
			return qErr
		}
		issueID = issue.String
		if issueID == "" {
			var linked string
			if err := tx.QueryRowContext(
				wctx,
				`SELECT id FROM issues WHERE factory_id = ? AND (execution_run_id = ? OR checkout_run_id = ?) LIMIT 1`,
				fid, rid, rid,
			).Scan(&linked); err == nil {
				issueID = linked
			}
		}
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET status = 'cancelled', outcome = 'cancelled', stop_reason = 'user_cancelled',
			     error_message = COALESCE(NULLIF(?, ''), error_message),
			     control_epoch = control_epoch + 1,
			     finished_at_ms = COALESCE(finished_at_ms, ?), updated_at_ms = ?
			 WHERE id = ? AND factory_id = ?
			   AND status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')`,
			reason, nowMS, nowMS, rid, fid,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE agent_wakeup_requests
			 SET status = 'cancelled', error_message = COALESCE(NULLIF(?, ''), error_message),
			     finished_at_ms = COALESCE(finished_at_ms, ?), updated_at_ms = ?
			 WHERE factory_id = ? AND run_id = ? AND status IN ('queued', 'deferred_issue_execution', 'claimed')`,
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
			FactoryID: fid, IssueID: issueID, FinishingRunID: rid, NowMS: nowMS,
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

func (p *Plugin) handleStageLogs(_ context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type logsReq struct {
		FactoryID  string `json:"factory_id"`
		StageRunID string `json:"stage_run_id,omitempty"`
		RunID      string `json:"run_id,omitempty"`
		Offset     int64  `json:"offset,omitempty"`
		MaxBytes   int    `json:"max_bytes,omitempty"`
		FromTail   bool   `json:"from_tail,omitempty"`
	}
	return withEngineReq(p, "stage.logs", raw, false, func(eng *engine.Service, params logsReq) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		sid := firstString(params.StageRunID, params.RunID)
		if params.FromTail || params.Offset < 0 {
			return eng.TailStageLogsLast(fid, sid, params.MaxBytes)
		}
		return eng.TailStageLogs(fid, sid, params.Offset, params.MaxBytes)
	})
}

func (p *Plugin) handleBenchmarkRun(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type benchReq struct {
		FactoryID string `json:"factory_id,omitempty"`
		RootDir   string `json:"root_dir"`
		SuiteSlug string `json:"suite_slug"`
		WorkDir   string `json:"work_dir,omitempty"`
	}
	params, rpcErr := decodeReq[benchReq]("benchmark.run", raw, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	eng, rpcErr := p.ensureEngineStarted()
	if rpcErr != nil {
		return nil, rpcErr
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	fid := firstString(params.FactoryID, "default")
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		return ensureFactoryTx(wctx, tx, fid, model.NowMS())
	}); err != nil {
		return nil, mapControlError(err)
	}
	rep, err := eng.RunBenchmark(ctx, engine.BenchmarkRunRequest{
		FactoryID: fid,
		RootDir:   strings.TrimSpace(params.RootDir),
		SuiteSlug: strings.TrimSpace(params.SuiteSlug),
		WorkDir:   strings.TrimSpace(params.WorkDir),
	})
	if err != nil {
		return nil, mapBlueprintError(nil, err)
	}
	return rep, nil
}

func (p *Plugin) handleBenchmarkCompare(raw json.RawMessage) (any, *wire.RPCError) {
	type cmpReq struct {
		Baseline  engine.BenchmarkRunReport `json:"baseline"`
		Candidate engine.BenchmarkRunReport `json:"candidate"`
	}
	params, rpcErr := decodeReq[cmpReq]("benchmark.compare", raw, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return engine.CompareBenchmarks(params.Baseline, params.Candidate), nil
}

func (p *Plugin) handlePRWatchList(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type listReq struct {
		FactoryID string `json:"factory_id,omitempty"`
	}
	return withStoreReq(p, "prwatch.list", raw, true, func(st *store.Store, params listReq) (any, error) {
		repo := prwatch.NewRepository(st)
		recs, err := repo.List(ctx, strings.TrimSpace(params.FactoryID))
		if err != nil {
			return nil, err
		}
		return map[string]any{"watches": recs}, nil
	})
}

func (p *Plugin) handlePRWatchSync(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type syncReq struct {
		FactoryID      string           `json:"factory_id"`
		BlueprintRunID string           `json:"blueprint_run_id,omitempty"`
		RunID          string           `json:"run_id,omitempty"`
		Repo           string           `json:"repo"`
		PRNumber       int              `json:"pr_number"`
		Snapshot       prwatch.Snapshot `json:"snapshot"`
		Config         prwatch.Config   `json:"config,omitempty"`
		NowMS          int64            `json:"now_ms,omitempty"`
	}
	return withStoreReq(p, "prwatch.sync", raw, false, func(st *store.Store, params syncReq) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		repoName := strings.TrimSpace(params.Repo)
		if fid == "" || repoName == "" || params.PRNumber <= 0 {
			return nil, fmt.Errorf("%w: factory_id, repo, and pr_number > 0 are required", store.ErrInvalidArgument)
		}
		now := time.Now().UTC()
		if params.NowMS > 0 {
			now = time.UnixMilli(params.NowMS).UTC()
		}
		repo := prwatch.NewRepository(st)
		saved, verdict, err := repo.Sync(
			ctx, fid, firstString(params.BlueprintRunID, params.RunID),
			repoName, params.PRNumber, params.Snapshot, now, params.Config,
		)
		if err != nil {
			return nil, err
		}
		return map[string]any{"record": saved, "verdict": verdict}, nil
	})
}

func (p *Plugin) handleScorerList(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type listReq struct {
		FactoryID      string `json:"factory_id,omitempty"`
		BlueprintRunID string `json:"blueprint_run_id,omitempty"`
		RunID          string `json:"run_id,omitempty"`
		ScorerSlug     string `json:"scorer_slug,omitempty"`
		Limit          int    `json:"limit,omitempty"`
	}
	return withEngineReq(p, "scorer.list", raw, true, func(eng *engine.Service, params listReq) (any, error) {
		evals, err := eng.ListScorerEvaluations(
			ctx,
			strings.TrimSpace(params.FactoryID),
			firstString(params.BlueprintRunID, params.RunID),
			strings.TrimSpace(params.ScorerSlug),
			params.Limit,
		)
		if err != nil {
			return nil, err
		}
		return map[string]any{"evaluations": evals}, nil
	})
}

func (p *Plugin) handleIssueCreate(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "issue.create", raw, false, func(st *store.Store, params wire.IssueCreateParams) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		title := strings.TrimSpace(params.Title)
		if fid == "" || title == "" {
			return nil, fmt.Errorf("%w: factory_id and title are required", store.ErrInvalidArgument)
		}
		issueID := firstString(params.IssueID, model.NewUUIDv7())
		projID := strings.TrimSpace(params.ProjectID)
		nowMS := model.NowMS()
		err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			if err := ensureFactoryTx(wctx, tx, fid, nowMS); err != nil {
				return err
			}
			if projID != "" {
				if err := ensureProjectTx(wctx, tx, fid, projID, nowMS); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(
				wctx,
				`INSERT INTO issues (
				     id, factory_id, project_id, title, title_norm, description,
				     status, priority_rank, execution_policy_jsonb, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, ?, ?, ?, 'todo', ?, jsonb(?), ?, ?)`,
				issueID, fid, nullString(projID), title, strings.ToLower(title), params.Description,
				clampPriority(params.Priority), normalizeJSONBytes(params.Metadata), nowMS, nowMS,
			)
			return err
		})
		if err != nil {
			return nil, err
		}
		return wire.IssueCreateResult{IssueID: issueID, Status: string(model.IssueTodo)}, nil
	})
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
	type listReq struct {
		FactoryID string `json:"factory_id"`
		Status    string `json:"status,omitempty"`
	}
	return withStoreReq(p, "issue.list", raw, true, func(st *store.Store, params listReq) (any, error) {
		items, err := queryIssues(ctx, st, strings.TrimSpace(params.FactoryID), strings.TrimSpace(params.Status), "")
		if err != nil {
			return nil, err
		}
		return map[string]any{"issues": items}, nil
	})
}

func (p *Plugin) handleIssueSearch(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type searchReq struct {
		FactoryID string `json:"factory_id"`
		Query     string `json:"query"`
	}
	return withStoreReq(p, "issue.search", raw, false, func(st *store.Store, params searchReq) (any, error) {
		items, err := queryIssues(ctx, st, strings.TrimSpace(params.FactoryID), "", strings.TrimSpace(params.Query))
		if err != nil {
			return nil, err
		}
		return map[string]any{"issues": items}, nil
	})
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
	return withStoreReq(p, "issue.checkout", raw, false, func(st *store.Store, params wire.IssueCheckoutParams) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		iid := strings.TrimSpace(params.IssueID)
		aid := strings.TrimSpace(params.AgentID)
		rid := strings.TrimSpace(params.RunID)
		if fid != "" && iid != "" && aid != "" && rid != "" {
			if err := ensureCheckoutPrereqs(ctx, st, fid, iid, aid, rid, model.NowMS()); err != nil {
				return nil, err
			}
		}
		expected := make([]model.IssueStatus, 0, len(params.ExpectedStatuses))
		for _, s := range params.ExpectedStatuses {
			expected = append(expected, model.IssueStatus(strings.TrimSpace(s)))
		}
		res, err := control.CheckoutIssue(ctx, st, control.CheckoutRequest{
			FactoryID: fid, IssueID: iid, AgentID: aid, RunID: rid, ExpectedStatuses: expected,
		})
		if err != nil {
			return nil, err
		}
		return wire.IssueCheckoutResult{
			CheckedOut: res.CheckedOut, Reentered: res.Reentered, IssueID: res.IssueID,
			HolderAgentID: res.HolderAgentID, HolderRunID: res.HolderRunID, Status: string(res.Status),
		}, nil
	})
}

func (p *Plugin) handleIssueWakeup(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "issue.wakeup", raw, false, func(st *store.Store, params wire.IssueWakeupParams) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		aid := firstString(params.AgentID, "default")
		if fid != "" {
			if err := ensureAgentIfFactoryExists(ctx, st, fid, aid, model.NowMS()); err != nil {
				return nil, err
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
			return nil, err
		}
		return wire.IssueWakeupResult{
			WakeupID: res.WakeupID, Status: string(res.Status), Coalesced: res.Coalesced, Deferred: res.Deferred,
		}, nil
	})
}

func (p *Plugin) handleQuotaPolicyUpsert(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "quota.policy.upsert", raw, false, func(st *store.Store, params wire.QuotaPolicyUpsertParams) (any, error) {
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
				return nil, err
			}
		}
		hardStop := params.HardStopEnabled == nil || *params.HardStopEnabled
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
			return nil, err
		}
		return wire.QuotaPolicyUpsertResult{PolicyID: policyID, OK: true}, nil
	})
}

func (p *Plugin) handleQuotaReserve(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "quota.reserve", raw, false, func(st *store.Store, params wire.QuotaReserveParams) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		pid := strings.TrimSpace(params.ProjectID)
		aid := firstString(params.AgentID, "default")
		rid := firstString(params.RunID, params.StageRunID)
		if fid != "" && rid != "" {
			if err := ensureReservePrereqs(ctx, st, fid, pid, aid, rid, model.NowMS()); err != nil {
				return nil, err
			}
		}
		res, err := control.ReserveBudget(ctx, st, control.ReserveBudgetRequest{
			FactoryID: fid, ProjectID: pid, AgentID: aid, RunID: rid,
			WeightedTokens: params.WeightedTokens, Turns: params.Turns,
			DisplayCostMicroCents: params.DisplayCostMicroCents,
		})
		if err != nil {
			var hardErr *control.BudgetHardStopError
			if errors.As(err, &hardErr) {
				p.emitEvent(wire.FactoryEventNotification{
					Kind: wire.EventQuotaHardStop, FactoryID: fid, RunID: rid,
					ApprovalID: hardErr.ApprovalID, Summary: hardErr.Error(),
				})
			}
			return nil, err
		}
		incID := ""
		if len(res.SoftIncidentIDs) > 0 {
			incID = res.SoftIncidentIDs[0]
			p.emitEvent(wire.FactoryEventNotification{
				Kind: wire.EventQuotaWarning, FactoryID: fid, RunID: rid,
				Summary: "quota soft warning threshold reached",
			})
		}
		return wire.QuotaReserveResult{ReservationID: res.ReservationID, Warning: res.Warning, IncidentID: incID}, nil
	})
}

func (p *Plugin) handleQuotaSettle(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "quota.settle", raw, false, func(st *store.Store, params wire.QuotaSettleParams) (any, error) {
		p.mu.Lock()
		pricing := p.pricing
		p.mu.Unlock()
		res, err := control.SettleBudget(ctx, st, control.SettleBudgetRequest{
			ReservationID: strings.TrimSpace(params.ReservationID),
			InputTokens:   params.InputTokens, OutputTokens: params.OutputTokens,
			CachedInputTokens: params.CachedInputTokens, ActualTurns: params.ActualTurns,
			CostMicroCents: params.CostMicroCents, CostStatus: model.CostStatus(strings.TrimSpace(params.CostStatus)),
			Pricing: pricing, Release: params.Release,
		})
		if err != nil {
			return nil, err
		}
		return wire.QuotaSettleResult{OK: true, WeightedTokens: res.WeightedTokens}, nil
	})
}

func (p *Plugin) handleQuotaSummary(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "quota.summary", raw, false, func(st *store.Store, params wire.QuotaSummaryParams) (any, error) {
		rows, err := control.SummarizeQuotas(
			ctx, st, strings.TrimSpace(params.FactoryID),
			model.BudgetScopeType(params.ScopeType), strings.TrimSpace(params.ScopeID), 0,
		)
		if err != nil {
			return nil, err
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
	})
}

type brakeStatusResponse struct {
	FactoryID        string                   `json:"factory_id"`
	State            model.BrakeState         `json:"state"`
	Reason           string                   `json:"reason,omitempty"`
	ReasonJSON       string                   `json:"reason_json,omitempty"`
	StateChangedAtMS int64                    `json:"state_changed_at_ms,omitempty"`
	OpenedAtMS       int64                    `json:"opened_at_ms,omitempty"`
	NextProbeAtMS    int64                    `json:"next_probe_at_ms,omitempty"`
	ProbeRunID       string                   `json:"probe_run_id,omitempty"`
	ProbeSuccesses   int                      `json:"probe_successes,omitempty"`
	UpdatedAtMS      int64                    `json:"updated_at_ms,omitempty"`
	EmergencyStopped bool                     `json:"emergency_stopped,omitempty"`
	SilentRuns       []control.SilenceFinding `json:"silent_runs,omitempty"`
}

func formatBrakeResponse(
	ctx context.Context,
	st *store.Store,
	watchdog *control.SilenceWatchdogService,
	bs control.BrakeStatus,
) brakeStatusResponse {
	out := brakeStatusResponse{
		FactoryID:        bs.FactoryID,
		State:            bs.State,
		ReasonJSON:       bs.ReasonJSON,
		StateChangedAtMS: bs.StateChangedAt,
		OpenedAtMS:       bs.OpenedAtMS,
		NextProbeAtMS:    bs.NextProbeAtMS,
		ProbeRunID:       bs.ProbeRunID,
		ProbeSuccesses:   bs.ProbeSuccesses,
		UpdatedAtMS:      bs.UpdatedAtMS,
	}
	if bs.ReasonJSON != "" && bs.ReasonJSON != "{}" {
		var rmap map[string]any
		if json.Unmarshal([]byte(bs.ReasonJSON), &rmap) == nil {
			if trig, ok := rmap["trigger"].(string); ok {
				out.Reason = trig
			}
		}
	}
	if st != nil && bs.FactoryID != "" {
		var pauseReason sql.NullString
		_ = st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
			return tx.QueryRowContext(
				rctx, `SELECT pause_reason FROM factories WHERE id = ?`, bs.FactoryID,
			).Scan(&pauseReason)
		})
		out.EmergencyStopped = pauseReason.String == "emergency_stop"
		if watchdog != nil {
			if silent, err := watchdog.ScanSilentRuns(ctx, bs.FactoryID, 0); err == nil && len(silent) > 0 {
				out.SilentRuns = silent
			}
		}
	}
	return out
}

func (p *Plugin) handleBrakeStatus(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type req struct {
		FactoryID string `json:"factory_id"`
		Refresh   bool   `json:"refresh,omitempty"`
	}
	return withStoreReq(p, "brake.status", raw, false, func(st *store.Store, params req) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		p.mu.Lock()
		ctrl := p.brakeCtrl
		wd := p.silenceWatchdog
		p.mu.Unlock()
		var (
			bs  control.BrakeStatus
			err error
		)
		if params.Refresh && ctrl != nil {
			bs, err = ctrl.Refresh(ctx, fid, 0)
		} else {
			bs, err = control.GetBrakeStatus(ctx, st, fid)
		}
		if err != nil {
			return nil, err
		}
		return formatBrakeResponse(ctx, st, wd, bs), nil
	})
}

func (p *Plugin) handleBrakeReset(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	type req struct {
		FactoryID  string          `json:"factory_id"`
		Actor      string          `json:"actor"`
		CallerKind wire.CallerKind `json:"caller_kind"`
	}
	return withStoreReq(p, "brake.reset", raw, false, func(st *store.Store, params req) (any, error) {
		bs, err := control.ResetBrake(
			ctx, st, strings.TrimSpace(params.FactoryID), strings.TrimSpace(params.Actor),
			model.CallerKind(params.CallerKind), 0,
		)
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		wd := p.silenceWatchdog
		p.mu.Unlock()
		return formatBrakeResponse(ctx, st, wd, bs), nil
	})
}

func (p *Plugin) handleEmergencyStop(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "emergency_stop", raw, false, func(st *store.Store, params wire.EmergencyStopParams) (any, error) {
		p.mu.Lock()
		cleanup := p.cleanup
		runners := p.runners
		p.mu.Unlock()
		if cleanup.CancelRun == nil && runners != nil {
			cleanup.CancelRun = func(cctx context.Context, target control.ActiveRunTarget) error {
				if target.Conversation == "" {
					return nil
				}
				err := runners.CancelStage(cctx, "", runnerhost.TierWorktree, target.Conversation, "emergency_stop")
				if errors.Is(err, runnerhost.ErrNoHostPeer) || errors.Is(err, runnerhost.ErrRunnerNotFound) {
					return nil
				}
				return err
			}
		}
		if cleanup.DestroySandbox == nil && runners != nil {
			cleanup.DestroySandbox = func(cctx context.Context, sandboxID string) error {
				if sandboxID == "" {
					return nil
				}
				err := runners.DestroyEnv(cctx, "", runnerhost.TierContainer, sandboxID, true)
				if errors.Is(err, runnerhost.ErrRunnerNotFound) || errors.Is(err, runnerhost.ErrUnsupportedOperation) {
					return nil
				}
				return err
			}
		}
		res, err := control.EmergencyStop(ctx, st, control.EmergencyStopRequest{
			FactoryID:  strings.TrimSpace(params.FactoryID),
			Reason:     strings.TrimSpace(params.Reason),
			Actor:      strings.TrimSpace(params.Actor),
			CallerKind: model.CallerKind(params.CallerKind),
		}, cleanup)
		if err != nil {
			return nil, err
		}
		p.emitEvent(wire.FactoryEventNotification{
			Kind: wire.EventBrakeChanged, FactoryID: res.FactoryID, Summary: "emergency stop verified",
		})
		return wire.EmergencyStopResult{
			OK: true, FactoryID: res.FactoryID, CommitMs: res.CommitMS,
			CancelledWakeups: res.CancelledWakeups, TerminatedRuns: res.TerminatedRuns,
			VerifiedStopped: res.VerifiedStopped,
		}, nil
	})
}

func (p *Plugin) handleEmergencyResume(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "emergency_resume", raw, false, func(st *store.Store, params wire.EmergencyResumeParams) (any, error) {
		fid := strings.TrimSpace(params.FactoryID)
		if err := control.EmergencyResume(ctx, st, control.EmergencyResumeRequest{
			FactoryID: fid, Actor: strings.TrimSpace(params.Actor),
			CallerKind: model.CallerKind(params.CallerKind), Reason: strings.TrimSpace(params.Reason),
		}); err != nil {
			return nil, err
		}
		p.emitEvent(wire.FactoryEventNotification{
			Kind: wire.EventBrakeChanged, FactoryID: fid, Summary: "emergency stop resumed",
		})
		return wire.EmergencyResumeResult{OK: true, FactoryID: fid}, nil
	})
}

func (p *Plugin) handleApprovalList(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "approval.list", raw, true, func(st *store.Store, params wire.ApprovalListParams) (any, error) {
		rows, err := control.ListApprovals(
			ctx, st, strings.TrimSpace(params.FactoryID),
			model.ApprovalStatus(strings.TrimSpace(params.Status)),
			model.RiskLevel(strings.TrimSpace(string(params.RiskLevel))),
		)
		if err != nil {
			return nil, err
		}
		out := make([]wire.ApprovalRecord, 0, len(rows))
		for _, r := range rows {
			payload := enrichApprovalPayload(r)
			out = append(out, wire.ApprovalRecord{
				ApprovalID: r.ID, FactoryID: r.FactoryID, RunID: firstString(r.BlueprintRunID, r.StageRunID),
				ApprovalType: string(r.Type), RiskLevel: wire.RiskLevel(r.RiskLevel),
				Status: string(r.Status), Title: r.GateName, Payload: payload, CreatedAtMs: r.CreatedAtMS,
			})
		}
		return wire.ApprovalListResult{Approvals: out}, nil
	})
}

func enrichApprovalPayload(r control.ApprovalSummary) json.RawMessage {
	m := make(map[string]any)
	if trimmed := strings.TrimSpace(r.PayloadJSON); trimmed != "" && trimmed != "{}" {
		_ = json.Unmarshal([]byte(trimmed), &m)
	}
	if r.RequiredQuorum > 0 {
		if _, exists := m["required_quorum"]; !exists {
			m["required_quorum"] = r.RequiredQuorum
		}
	}
	if r.DefaultChoice != "" {
		if _, exists := m["default_choice"]; !exists {
			m["default_choice"] = r.DefaultChoice
		}
	}
	if recTrim := strings.TrimSpace(r.RecordsJSON); recTrim != "" && recTrim != "[]" {
		var recs []json.RawMessage
		if json.Unmarshal([]byte(recTrim), &recs) == nil && len(recs) > 0 {
			m["records"] = recs
		}
	}
	if r.GateName != "" {
		if _, exists := m["gate_name"]; !exists {
			m["gate_name"] = r.GateName
		}
	}
	if len(m) == 0 {
		if strings.TrimSpace(r.PayloadJSON) != "" {
			return json.RawMessage(r.PayloadJSON)
		}
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage(r.PayloadJSON)
	}
	return b
}

type approvalDecideExtendedParams struct {
	wire.ApprovalDecideParams
	Choice      string   `json:"choice,omitempty"`
	ActorRoles  []string `json:"actor_roles,omitempty"`
	ActorGroups []string `json:"actor_groups,omitempty"`
}

type approvalDecideExtendedResult struct {
	wire.ApprovalDecideResult
	ApprovedCount    int  `json:"approved_count,omitempty"`
	RequiredQuorum   int  `json:"required_quorum,omitempty"`
	PendingMoreVotes bool `json:"pending_more_votes,omitempty"`
	RunResumed       bool `json:"run_resumed,omitempty"`
}

func (p *Plugin) handleApprovalDecide(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	params, rpcErr := decodeReq[approvalDecideExtendedParams]("approval.decide", raw, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	p.mu.Lock()
	allowBot := p.allowWorkerApprovals
	allowFeishuL3 := p.allowFeishuL3Approval
	p.mu.Unlock()

	if params.CallerKind == wire.CallerBot {
		if params.RiskLevel == wire.RiskL3 {
			return nil, &wire.RPCError{Code: wire.ErrCodeForbidden, Message: "bot caller cannot approve L3 human-redline action"}
		}
		if !allowBot {
			return nil, &wire.RPCError{Code: wire.ErrCodeForbidden, Message: "bot approvals disabled by allow_worker_approvals=false"}
		}
	}
	st, rpcErr := p.requireStore()
	if rpcErr != nil {
		return nil, rpcErr
	}
	aid := strings.TrimSpace(params.ApprovalID)
	if params.CallerKind == wire.CallerHumanChannel && !allowFeishuL3 {
		isL3 := params.RiskLevel == wire.RiskL3
		if !isL3 && aid != "" {
			var storedRisk string
			_ = st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
				return tx.QueryRowContext(rctx, `SELECT risk_level FROM approvals WHERE id = ?`, aid).Scan(&storedRisk)
			})
			isL3 = model.RiskLevel(storedRisk) == model.RiskL3
		}
		if isL3 {
			return nil, &wire.RPCError{
				Code:    wire.ErrCodeForbidden,
				Message: "remote channel L3 approval disabled; confirm on NeoWarp desktop",
			}
		}
	}

	eng, rpcErr := p.ensureEngineStarted()
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := eng.DecideApproval(ctx, engine.ApprovalDecideRequest{
		ApprovalID:             aid,
		Decision:               string(params.Decision),
		Choice:                 strings.TrimSpace(params.Choice),
		Comment:                strings.TrimSpace(params.Comment),
		CallerKind:             model.CallerKind(params.CallerKind),
		Actor:                  strings.TrimSpace(params.Actor),
		ActorRoles:             params.ActorRoles,
		ActorGroups:            params.ActorGroups,
		RiskLevel:              model.RiskLevel(params.RiskLevel),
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
		Kind: wire.EventApprovalDecided, ApprovalID: res.ApprovalID, Summary: string(res.Status),
	})
	return approvalDecideExtendedResult{
		ApprovalDecideResult: wire.ApprovalDecideResult{
			OK:            true,
			ApprovalID:    res.ApprovalID,
			Status:        string(res.Status),
			ResumeClaimID: claimID,
		},
		ApprovedCount:    res.ApprovedCount,
		RequiredQuorum:   res.RequiredQuorum,
		PendingMoreVotes: res.PendingMoreVotes,
		RunResumed:       res.RunResumed,
	}, nil
}

func (p *Plugin) handleBackupSnapshot(ctx context.Context, raw json.RawMessage) (any, *wire.RPCError) {
	return withStoreReq(p, "backup.snapshot", raw, false, func(st *store.Store, params wire.BackupSnapshotParams) (any, error) {
		res, err := st.BackupSnapshot(ctx, strings.TrimSpace(params.DestPath))
		if err != nil {
			return nil, err
		}
		return wire.BackupSnapshotResult{
			OK: true, Path: res.Path, SizeBytes: res.Bytes, DurationMs: res.Duration.Milliseconds(),
		}, nil
	})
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
	_, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO stage_runs (
		     id, factory_id, agent_id, issue_id, project_id, status, created_at_ms, updated_at_ms
		 ) VALUES (?, ?, ?, ?, ?, 'queued', ?, ?)`,
		runID, factoryID, agentID, nullString(issueID), nullString(projectID), nowMS, nowMS,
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

func mapBlueprintError(res *blueprint.CompileResult, err error) *wire.RPCError {
	var lintErr *blueprint.LintError
	if errors.As(err, &lintErr) {
		data, _ := json.Marshal(map[string]any{"diagnostics": lintErr.Diagnostics})
		return &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: lintErr.Error(), Data: data}
	}
	if res != nil && len(res.Diagnostics) > 0 {
		data, _ := json.Marshal(map[string]any{"diagnostics": res.Diagnostics})
		return &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: err.Error(), Data: data}
	}
	return mapControlError(err)
}

func mapControlError(err error) *wire.RPCError {
	if err == nil {
		return nil
	}
	var forbErr *control.ForbiddenError
	if errors.As(err, &forbErr) ||
		errors.Is(err, control.ErrForbiddenBotL3) ||
		errors.Is(err, engine.ErrApprovalForbidden) ||
		errors.Is(err, engine.ErrForbiddenBotToolApproval) ||
		errors.Is(err, policy.ErrBotL3Forbidden) ||
		errors.Is(err, continuity.ErrBotL3Forbidden) ||
		errors.Is(err, triggers.ErrForbiddenHeader) ||
		errors.Is(err, triggers.ErrInvalidSignature) ||
		errors.Is(err, triggers.ErrCronDisabled) ||
		errors.Is(err, triggers.ErrWebhookDisabled) {
		return &wire.RPCError{Code: wire.ErrCodeForbidden, Message: err.Error()}
	}
	var chkErr *control.CheckoutConflictError
	if errors.As(err, &chkErr) {
		data, _ := json.Marshal(map[string]any{
			"code": chkErr.Code, "issue_id": chkErr.IssueID, "status": chkErr.Status,
			"holder_agent_id": chkErr.HolderAgentID, "holder_run_id": chkErr.HolderRunID,
			"execution_run_id": chkErr.ExecutionRunID,
		})
		return &wire.RPCError{Code: wire.ErrCodeConflict, Message: chkErr.Error(), Data: data}
	}
	var budErr *control.BudgetHardStopError
	if errors.As(err, &budErr) {
		data, _ := json.Marshal(map[string]any{
			"scope_type": budErr.ScopeType, "scope_id": budErr.ScopeID, "metric": budErr.Metric,
			"observed": budErr.Observed, "limit": budErr.Limit,
			"incident_id": budErr.IncidentID, "approval_id": budErr.ApprovalID,
		})
		return &wire.RPCError{Code: wire.ErrCodeConflict, Message: budErr.Error(), Data: data}
	}
	if errors.Is(err, control.ErrConflict) ||
		errors.Is(err, control.ErrBudgetHardStop) ||
		errors.Is(err, control.ErrAgentSlotsFull) ||
		errors.Is(err, engine.ErrDuplicateApprovalVote) ||
		errors.Is(err, engine.ErrCannotForkParallelBranch) ||
		errors.Is(err, engine.ErrCannotForkTerminalCheckpoint) ||
		errors.Is(err, engine.ErrCannotRewindNonTerminal) ||
		errors.Is(err, engine.ErrRunAlreadySuperseded) ||
		errors.Is(err, engine.ErrRecursiveSubagentForbidden) ||
		errors.Is(err, engine.ErrApprovalAlreadyClaimed) ||
		errors.Is(err, triggers.ErrDuplicateEvent) {
		return &wire.RPCError{Code: wire.ErrCodeConflict, Message: err.Error()}
	}
	if errors.Is(err, control.ErrNotFound) || errors.Is(err, store.ErrNotFound) {
		return &wire.RPCError{Code: wire.ErrCodeNotFound, Message: err.Error()}
	}
	if errors.Is(err, store.ErrInvalidArgument) || errors.Is(err, triggers.ErrInvalidRequest) {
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

func firstString(primary, fallback string) string {
	if s := strings.TrimSpace(primary); s != "" {
		return s
	}
	return fallback
}

func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
