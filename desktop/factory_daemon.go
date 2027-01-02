package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	factoryui "github.com/Rycen7822/NeoWarp/desktop/factory"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var errFactoryClientNil = errors.New("desktop: factory daemon IPC client is nil")

// FactoryRegisterRequest registers or updates a software factory definition via neowarpd.
type FactoryRegisterRequest struct {
	FactoryID            string                 `json:"factory_id,omitempty"`
	Name                 string                 `json:"name"`
	RootDir              string                 `json:"root_dir,omitempty"`
	IssuePrefix          string                 `json:"issue_prefix,omitempty"`
	SafetyPresetOverride factoryv1.SafetyPreset `json:"safety_preset_override,omitempty"`
	AllowWorkerApprovals bool                   `json:"allow_worker_approvals,omitempty"`
}

// FactoryCompileResult reports blueprint compilation or hot-reload status.
type FactoryCompileResult struct {
	OK                    bool                   `json:"ok"`
	Changed               bool                   `json:"changed,omitempty"`
	DefinitionID          string                 `json:"definition_id,omitempty"`
	BlueprintName         string                 `json:"blueprint_name,omitempty"`
	SchemaVersion         string                 `json:"schema_version,omitempty"`
	BlueprintSHA256       string                 `json:"blueprint_sha256,omitempty"`
	SafetyPreset          factoryv1.SafetyPreset `json:"safety_preset,omitempty"`
	Stages                []string               `json:"stages,omitempty"`
	BlueprintSnapshotJSON json.RawMessage        `json:"blueprint_snapshot_json,omitempty"`
}

// FactoryRunStartRequest starts a blueprint run against a registered factory.
type FactoryRunStartRequest struct {
	FactoryID             string                 `json:"factory_id"`
	ProjectID             string                 `json:"project_id,omitempty"`
	IssueID               string                 `json:"issue_id,omitempty"`
	RootDir               string                 `json:"root_dir,omitempty"`
	DefinitionID          string                 `json:"definition_id,omitempty"`
	WorkDir               string                 `json:"work_dir,omitempty"`
	BaseRef               string                 `json:"base_ref,omitempty"`
	FactorySafetyOverride factoryv1.SafetyPreset `json:"safety_preset_override,omitempty"`
	InitialContext        map[string]any         `json:"initial_context,omitempty"`
}

// FactoryRunStartResult reports the created or deduplicated run identifier and status.
type FactoryRunStartResult struct {
	RunID           string                 `json:"run_id"`
	BlueprintName   string                 `json:"blueprint_name,omitempty"`
	BlueprintSHA256 string                 `json:"blueprint_sha256,omitempty"`
	SafetyPreset    factoryv1.SafetyPreset `json:"safety_preset,omitempty"`
	Status          string                 `json:"status,omitempty"`
	Deduplicated    bool                   `json:"deduplicated,omitempty"`
}

// FactoryForkRewindRequest requests a time-travel fork or rewind from a historical stage checkpoint.
type FactoryForkRewindRequest struct {
	SourceRunID  string `json:"source_run_id"`
	CheckpointID string `json:"checkpoint_id,omitempty"`
	StageRunID   string `json:"stage_run_id,omitempty"`
	RerunLast    bool   `json:"rerun_last,omitempty"`
	WorkDir      string `json:"work_dir,omitempty"`
	Actor        string `json:"actor,omitempty"`
}

// FactoryForkRewindResult reports the newly created forked or rewound run metadata.
type FactoryForkRewindResult struct {
	NewRunID           string `json:"new_run_id"`
	SourceRunID        string `json:"source_run_id"`
	CheckpointID       string `json:"checkpoint_id"`
	ResumeStageKey     string `json:"resume_stage_key,omitempty"`
	BranchName         string `json:"branch_name,omitempty"`
	Status             string `json:"status,omitempty"`
	FidelityDowngraded bool   `json:"fidelity_downgraded,omitempty"`
	SupersededSource   bool   `json:"superseded_source,omitempty"`
}

// FactoryStageLogChunk holds an incremental tail chunk read from Tier 2 stage logs.
type FactoryStageLogChunk struct {
	Data       string `json:"data"`
	NextOffset int64  `json:"next_offset"`
	EOF        bool   `json:"eof"`
}

// FactoryRPCClient wraps neowarpd's frozen factory.* local IPC control-plane methods.
type FactoryRPCClient struct {
	client *ipc.Client
}

// NewFactoryRPCClient constructs a lean IPC client targeting neowarpd's factory.* endpoints.
func NewFactoryRPCClient(client *ipc.Client) *FactoryRPCClient {
	return &FactoryRPCClient{client: client}
}

func (c *FactoryRPCClient) rawClient() *ipc.Client {
	if c == nil {
		return nil
	}
	return c.client
}

func callFactoryIPC[Res any](cli *ipc.Client, ctx context.Context, method string, params any) (Res, error) {
	var res Res
	if cli == nil || cli.Closed() {
		return res, errFactoryClientNil
	}
	err := cli.Call(ctx, method, params, &res)
	return res, err
}

func (c *FactoryRPCClient) Status(ctx context.Context) (rpcv1.FactoryStatusResult, error) {
	return callFactoryIPC[rpcv1.FactoryStatusResult](c.rawClient(), ctx, rpcv1.MethodFactoryStatus, struct{}{})
}

func (c *FactoryRPCClient) Configure(
	ctx context.Context,
	params rpcv1.FactoryConfigureParams,
) (rpcv1.FactoryConfigureResult, error) {
	return callFactoryIPC[rpcv1.FactoryConfigureResult](c.rawClient(), ctx, rpcv1.MethodFactoryConfigure, params)
}

func (c *FactoryRPCClient) Register(ctx context.Context, req FactoryRegisterRequest) (factoryui.FactoryItem, error) {
	return callFactoryIPC[factoryui.FactoryItem](c.rawClient(), ctx, rpcv1.MethodFactoryRegister, req)
}

func (c *FactoryRPCClient) ListFactories(ctx context.Context) ([]factoryui.FactoryItem, error) {
	var raw json.RawMessage
	raw, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryList, struct{}{})
	if err != nil {
		return nil, err
	}
	var wrapped struct {
		Factories []factoryui.FactoryItem `json:"factories"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Factories != nil {
		return wrapped.Factories, nil
	}
	var bare []factoryui.FactoryItem
	if json.Unmarshal(raw, &bare) == nil {
		return bare, nil
	}
	return nil, nil
}

func (c *FactoryRPCClient) GetFactory(ctx context.Context, factoryID string) (factoryui.FactoryItem, error) {
	return callFactoryIPC[factoryui.FactoryItem](
		c.rawClient(),
		ctx,
		rpcv1.MethodFactoryGet,
		map[string]any{"factory_id": strings.TrimSpace(factoryID)},
	)
}

func (c *FactoryRPCClient) Compile(ctx context.Context, factoryID, rootDir string) (FactoryCompileResult, error) {
	return callFactoryIPC[FactoryCompileResult](c.rawClient(), ctx, rpcv1.MethodFactoryCompile, map[string]any{
		"factory_id": strings.TrimSpace(factoryID),
		"root_dir":   strings.TrimSpace(rootDir),
	})
}

func (c *FactoryRPCClient) Reload(ctx context.Context, factoryID, rootDir string) (FactoryCompileResult, error) {
	return callFactoryIPC[FactoryCompileResult](c.rawClient(), ctx, rpcv1.MethodFactoryReload, map[string]any{
		"factory_id": strings.TrimSpace(factoryID),
		"root_dir":   strings.TrimSpace(rootDir),
	})
}

func (c *FactoryRPCClient) Delete(ctx context.Context, factoryID string) error {
	_, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryDelete, map[string]any{
		"factory_id": strings.TrimSpace(factoryID),
	})
	return err
}

func (c *FactoryRPCClient) StartRun(ctx context.Context, req FactoryRunStartRequest) (FactoryRunStartResult, error) {
	return callFactoryIPC[FactoryRunStartResult](c.rawClient(), ctx, rpcv1.MethodFactoryRunStart, req)
}

func (c *FactoryRPCClient) ListRuns(
	ctx context.Context,
	factoryID, status string,
	limit int,
) ([]factoryui.RunSummary, error) {
	params := map[string]any{"factory_id": strings.TrimSpace(factoryID)}
	if st := strings.TrimSpace(status); st != "" {
		params["status"] = st
	}
	if limit > 0 {
		params["limit"] = limit
	}
	raw, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryRunList, params)
	if err != nil {
		return nil, err
	}
	var wrapped struct {
		Runs []factoryui.RunSummary `json:"runs"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Runs != nil {
		return wrapped.Runs, nil
	}
	var bare []factoryui.RunSummary
	if json.Unmarshal(raw, &bare) == nil {
		return bare, nil
	}
	return nil, nil
}

func (c *FactoryRPCClient) GetRun(ctx context.Context, runID string) (factoryui.RunDetail, error) {
	raw, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryRunGet, map[string]any{
		"run_id": strings.TrimSpace(runID),
	})
	if err != nil {
		return factoryui.RunDetail{}, err
	}
	return decodeFactoryRunDetail(raw)
}

func (c *FactoryRPCClient) PauseRun(ctx context.Context, runID, reason string) error {
	_, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryRunPause, map[string]any{
		"run_id": strings.TrimSpace(runID),
		"reason": strings.TrimSpace(reason),
	})
	return err
}

func (c *FactoryRPCClient) ResumeRun(ctx context.Context, runID string) error {
	_, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryRunResume, map[string]any{
		"run_id": strings.TrimSpace(runID),
	})
	return err
}

func (c *FactoryRPCClient) CancelRun(ctx context.Context, factoryID, runID, reason string) error {
	_, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryRunCancel, map[string]any{
		"factory_id": strings.TrimSpace(factoryID),
		"run_id":     strings.TrimSpace(runID),
		"reason":     strings.TrimSpace(reason),
	})
	return err
}

func (c *FactoryRPCClient) ForkRun(ctx context.Context, req FactoryForkRewindRequest) (FactoryForkRewindResult, error) {
	return callFactoryIPC[FactoryForkRewindResult](c.rawClient(), ctx, rpcv1.MethodFactoryRunFork, req)
}

func (c *FactoryRPCClient) RewindRun(ctx context.Context, req FactoryForkRewindRequest) (FactoryForkRewindResult, error) {
	return callFactoryIPC[FactoryForkRewindResult](c.rawClient(), ctx, rpcv1.MethodFactoryRunRewind, req)
}

func (c *FactoryRPCClient) TailStageLogs(
	ctx context.Context,
	factoryID, stageRunID string,
	offset int64,
	maxBytes int,
	fromTail bool,
) (FactoryStageLogChunk, error) {
	params := map[string]any{
		"factory_id":   strings.TrimSpace(factoryID),
		"stage_run_id": strings.TrimSpace(stageRunID),
	}
	if fromTail {
		params["from_tail"] = true
	} else if offset > 0 {
		params["offset"] = offset
	}
	if maxBytes > 0 {
		params["max_bytes"] = maxBytes
	}
	return callFactoryIPC[FactoryStageLogChunk](c.rawClient(), ctx, rpcv1.MethodFactoryStageLogs, params)
}

func (c *FactoryRPCClient) QuotaSummary(
	ctx context.Context,
	params factoryv1.QuotaSummaryParams,
) ([]factoryv1.QuotaScopeUsage, error) {
	res, err := callFactoryIPC[factoryv1.QuotaSummaryResult](c.rawClient(), ctx, rpcv1.MethodFactoryQuotaSummary, params)
	return res.Scopes, err
}

func (c *FactoryRPCClient) BrakeStatus(ctx context.Context, factoryID string) (factoryui.BrakeView, error) {
	raw, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryBrakeStatus, map[string]any{
		"factory_id": strings.TrimSpace(factoryID),
	})
	if err != nil {
		return factoryui.BrakeView{}, err
	}
	return decodeFactoryBrakeView(raw, factoryID), nil
}

func (c *FactoryRPCClient) ResetBrake(ctx context.Context, factoryID, actor string) (factoryui.BrakeView, error) {
	raw, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryBrakeReset, map[string]any{
		"factory_id":  strings.TrimSpace(factoryID),
		"actor":       firstNonEmptyString(actor, "operator"),
		"caller_kind": factoryv1.CallerHumanDesktop,
	})
	if err != nil {
		return factoryui.BrakeView{}, err
	}
	return decodeFactoryBrakeView(raw, factoryID), nil
}

func (c *FactoryRPCClient) EmergencyStop(
	ctx context.Context,
	factoryID, actor, reason string,
) (factoryv1.EmergencyStopResult, error) {
	return callFactoryIPC[factoryv1.EmergencyStopResult](
		c.rawClient(),
		ctx,
		rpcv1.MethodFactoryEmergencyStop,
		factoryv1.EmergencyStopParams{
			FactoryID:  strings.TrimSpace(factoryID),
			Reason:     strings.TrimSpace(reason),
			Actor:      firstNonEmptyString(actor, "operator"),
			CallerKind: factoryv1.CallerHumanDesktop,
		},
	)
}

func (c *FactoryRPCClient) EmergencyResume(
	ctx context.Context,
	factoryID, actor, reason string,
) (factoryv1.EmergencyResumeResult, error) {
	return callFactoryIPC[factoryv1.EmergencyResumeResult](
		c.rawClient(),
		ctx,
		rpcv1.MethodFactoryEmergencyResume,
		factoryv1.EmergencyResumeParams{
			FactoryID:  strings.TrimSpace(factoryID),
			Actor:      firstNonEmptyString(actor, "operator"),
			CallerKind: factoryv1.CallerHumanDesktop,
			Reason:     strings.TrimSpace(reason),
		},
	)
}

func (c *FactoryRPCClient) ListApprovals(
	ctx context.Context,
	params factoryv1.ApprovalListParams,
) ([]factoryv1.ApprovalRecord, error) {
	res, err := callFactoryIPC[factoryv1.ApprovalListResult](c.rawClient(), ctx, rpcv1.MethodFactoryApprovalList, params)
	return res.Approvals, err
}

func (c *FactoryRPCClient) DecideApproval(
	ctx context.Context,
	params factoryv1.ApprovalDecideParams,
) (factoryv1.ApprovalDecideResult, error) {
	if params.CallerKind == "" {
		params.CallerKind = factoryv1.CallerHumanDesktop
	}
	params.Actor = firstNonEmptyString(params.Actor, "operator")
	return callFactoryIPC[factoryv1.ApprovalDecideResult](c.rawClient(), ctx, rpcv1.MethodFactoryApprovalDecide, params)
}

func (c *FactoryRPCClient) ListPRWatchSummary(ctx context.Context, factoryID string) (factoryui.PRWatchSummary, error) {
	raw, err := callFactoryIPC[json.RawMessage](c.rawClient(), ctx, rpcv1.MethodFactoryPRWatchList, map[string]any{
		"factory_id": strings.TrimSpace(factoryID),
	})
	if err != nil {
		return factoryui.PRWatchSummary{}, err
	}
	var direct struct {
		OpenPRs        int `json:"open_prs"`
		AttentionCount int `json:"attention_count"`
		FixPushes      int `json:"fix_pushes"`
		Watches        []struct {
			Status     string `json:"status"`
			Attention  bool   `json:"attention"`
			FixPushes  int    `json:"fix_pushes"`
			NeedsHuman bool   `json:"needs_human"`
		} `json:"watches"`
	}
	if json.Unmarshal(raw, &direct) != nil {
		return factoryui.PRWatchSummary{}, nil
	}
	if len(direct.Watches) == 0 {
		return factoryui.PRWatchSummary{
			OpenPRs:        direct.OpenPRs,
			AttentionCount: direct.AttentionCount,
			FixPushes:      direct.FixPushes,
		}, nil
	}
	out := factoryui.PRWatchSummary{}
	for _, w := range direct.Watches {
		st := strings.ToLower(strings.TrimSpace(w.Status))
		if st == "" || st == "open" || st == "watching" || st == "active" {
			out.OpenPRs++
		}
		if w.Attention || w.NeedsHuman {
			out.AttentionCount++
		}
		out.FixPushes += w.FixPushes
	}
	return out, nil
}

func decodeFactoryRunDetail(raw json.RawMessage) (factoryui.RunDetail, error) {
	var detail factoryui.RunDetail
	if err := json.Unmarshal(raw, &detail); err != nil {
		return factoryui.RunDetail{}, err
	}
	var aux struct {
		BlueprintSnapshot json.RawMessage `json:"blueprint_snapshot"`
		Stages            []struct {
			ResultJSON string `json:"result_json"`
		} `json:"stages"`
	}
	if json.Unmarshal(raw, &aux) == nil {
		if len(detail.BlueprintSnapshotJSON) == 0 && len(aux.BlueprintSnapshot) > 0 {
			detail.BlueprintSnapshotJSON = aux.BlueprintSnapshot
		}
		for i := range detail.Stages {
			if i < len(aux.Stages) && detail.Stages[i].FinalOutputJSON == "" && aux.Stages[i].ResultJSON != "" {
				detail.Stages[i].FinalOutputJSON = aux.Stages[i].ResultJSON
			}
		}
	}
	if len(detail.Blueprint.Stages) == 0 && len(detail.BlueprintSnapshotJSON) > 0 {
		if parsed, err := factoryui.ParseBlueprintSnapshot(detail.BlueprintSnapshotJSON); err == nil {
			detail.Blueprint = parsed
		}
	}
	return detail, nil
}

func decodeFactoryBrakeView(raw json.RawMessage, fallbackFactoryID string) factoryui.BrakeView {
	var v factoryui.BrakeView
	_ = json.Unmarshal(raw, &v)
	var aux struct {
		BrakeState        string `json:"brake_state"`
		OpenReason        string `json:"open_reason"`
		ReasonJSON        string `json:"ReasonJSON"`
		NextProbeMS       int64  `json:"next_probe_ms"`
		ConsecutiveHealth int    `json:"consecutive_healthy"`
		EmergencyStop     bool   `json:"emergency_stop"`
		PascalFactoryID   string `json:"FactoryID"`
		PascalState       string `json:"State"`
		PascalNextProbe   int64  `json:"NextProbeAtMS"`
		PascalSuccesses   int    `json:"ProbeSuccesses"`
	}
	if json.Unmarshal(raw, &aux) == nil {
		if v.FactoryID == "" && aux.PascalFactoryID != "" {
			v.FactoryID = aux.PascalFactoryID
		}
		if v.State == "" {
			v.State = firstNonEmptyString(aux.BrakeState, aux.PascalState)
		}
		if v.Reason == "" {
			v.Reason = firstNonEmptyString(aux.OpenReason, aux.ReasonJSON)
		}
		if v.NextProbeAtMS == 0 {
			if aux.NextProbeMS > 0 {
				v.NextProbeAtMS = aux.NextProbeMS
			} else if aux.PascalNextProbe > 0 {
				v.NextProbeAtMS = aux.PascalNextProbe
			}
		}
		if v.ProbeSuccesses == 0 {
			if aux.ConsecutiveHealth > 0 {
				v.ProbeSuccesses = aux.ConsecutiveHealth
			} else if aux.PascalSuccesses > 0 {
				v.ProbeSuccesses = aux.PascalSuccesses
			}
		}
		if !v.EmergencyStopped && aux.EmergencyStop {
			v.EmergencyStopped = true
		}
	}
	if v.FactoryID == "" {
		v.FactoryID = strings.TrimSpace(fallbackFactoryID)
	}
	if v.State == "" {
		v.State = "closed"
	}
	return v
}

func decodeFactoryEventNotification(method string, params json.RawMessage) (factoryv1.FactoryEventNotification, bool) {
	if len(params) == 0 {
		return factoryv1.FactoryEventNotification{}, false
	}
	if method == rpcv1.MethodFactoryEvent {
		var ev factoryv1.FactoryEventNotification
		if json.Unmarshal(params, &ev) == nil && ev.Kind.Valid() {
			return ev, true
		}
		return factoryv1.FactoryEventNotification{}, false
	}
	if method == rpcv1.MethodEventNotify {
		var env ipc.EventEnvelope
		if json.Unmarshal(params, &env) != nil {
			return factoryv1.FactoryEventNotification{}, false
		}
		topic := strings.TrimSpace(env.Topic)
		if topic != "factory" && env.Type != rpcv1.MethodFactoryEvent {
			return factoryv1.FactoryEventNotification{}, false
		}
		var ev factoryv1.FactoryEventNotification
		if json.Unmarshal(env.Payload, &ev) == nil && ev.Kind.Valid() {
			return ev, true
		}
	}
	return factoryv1.FactoryEventNotification{}, false
}

func isFactoryRPCUnavailable(err error) bool {
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) {
		return false
	}
	return rpcErr.Code == rpcv1.CodeMethodNotFound || rpcErr.Code == rpcv1.CodeUnsupportedCapability
}

func (sh *Shell) factoryRPCClient() *FactoryRPCClient {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	cli := sh.wb.ade.DaemonClient()
	if cli == nil || cli.Closed() {
		return nil
	}
	return NewFactoryRPCClient(cli)
}

func (sh *Shell) ensureFactoryRPCClient(ctx context.Context) (*FactoryRPCClient, error) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return nil, errFactoryClientNil
	}
	if cli := sh.wb.ade.DaemonClient(); cli != nil && !cli.Closed() {
		return NewFactoryRPCClient(cli), nil
	}
	if !sh.FactoryEnabled() {
		return nil, errFactoryClientNil
	}
	cli, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		return nil, err
	}
	return NewFactoryRPCClient(cli), nil
}

func (sh *Shell) handleFactoryDaemonNotification(method string, params json.RawMessage) {
	if sh == nil || sh.closed.Load() {
		return
	}
	ev, ok := decodeFactoryEventNotification(method, params)
	if !ok {
		return
	}
	if ev.Kind == factoryv1.EventPluginStatus && ev.State != "" {
		online := ev.State == factoryv1.StateConnected
		sh.SyncFactoryOnline(online)
		if online && sh.FactoryVisible() {
			sh.refreshFactoriesIfConnectedAsync()
			sh.SyncFactoryApprovalsAsync()
		}
	}
	if st := sh.existingFactoryState(); st != nil {
		st.EnqueueEvent(ev)
	}
	switch ev.Kind {
	case factoryv1.EventApprovalNeeded, factoryv1.EventApprovalDecided:
		sh.SyncFactoryApprovalsAsync()
		if sh.FactoryVisible() {
			sh.refreshFactoriesIfConnectedAsync()
		}
	case factoryv1.EventRunUpdated, factoryv1.EventStageUpdated:
		if sh.FactoryVisible() {
			sh.refreshFactoryRunEventAsync(ev.FactoryID, ev.RunID)
		}
	case factoryv1.EventQuotaWarning, factoryv1.EventQuotaHardStop, factoryv1.EventBrakeChanged:
		if sh.FactoryVisible() {
			sh.refreshFactoryTelemetryAsync(ev.FactoryID)
		}
	}
}

func (sh *Shell) refreshFactoriesOnConnect(client *ipc.Client) {
	if sh == nil || sh.closed.Load() || !sh.FactoryVisible() {
		return
	}
	if client == nil || client.Closed() {
		return
	}
	sh.refreshFactoriesWithClientAsync(NewFactoryRPCClient(client))
	sh.SyncFactoryApprovalsAsync()
}

func (sh *Shell) handleFactoryDaemonReconnect(client *ipc.Client) {
	if sh == nil || sh.closed.Load() || !sh.FactoryEnabled() {
		return
	}
	if sh.bridge != nil && sh.bridge.Registered() {
		return
	}
	sh.refreshFactoriesOnConnect(client)
}

// SyncFactoryApprovalsAsync refreshes the unified approvals panel (including SourceFactoryGate) from neowarpd.
func (sh *Shell) SyncFactoryApprovalsAsync() {
	if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	cli := sh.wb.ade.DaemonClient()
	if cli == nil || cli.Closed() {
		return
	}
	appState := sh.wb.ade.ApprovalsState()
	if appState == nil {
		return
	}
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(5 * time.Second)
		defer cancel()
		_ = appState.SyncFromDaemon(ctx, cli)
	}()
}
