package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	botsservice "github.com/Rycen7822/NeoWarp/internal/bots/service"
	"github.com/Rycen7822/NeoWarp/internal/chat"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/controlspec"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/mcpserver"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func (d *Daemon) initControlPlane(ctx context.Context) {
	var pluginEnabled, externalEnabled, autoApprove bool
	if fs, err := config.NewFileStore(d.cfg.DataDir); err == nil {
		if settings, lerr := fs.Load(ctx); lerr == nil {
			pluginEnabled = settings.AgentSelfControlPluginEnabled
			externalEnabled = settings.EffectiveAgentSelfControlExternalClients()
			autoApprove = settings.BotsAutoApproveUIActions
		}
	}
	d.autoApproveUI.Store(autoApprove)
	d.consumedApprovals = make(map[string]struct{})
	d.receipts = controlspec.NewMemoryReceiptStore(0, 0)
	d.mcpSrv = mcpserver.New(mcpserver.Config{
		Dispatcher:             mcpserver.DispatchFunc(d.dispatchControlOp),
		CrossProjectAuthorizer: d.authorizeCrossProject,
		Receipts:               d.receipts,
		ServerName:             mcpserver.DefaultServerName,
		ServerVersion:          version,
		PluginEnabled:          pluginEnabled,
		ExternalEnabled:        externalEnabled,
	})
}

func (d *Daemon) effectiveUIExecutor() control.UIActionExecutor {
	if d.opts.UIExecutor != nil {
		return d.opts.UIExecutor
	}
	return control.NewDesktopBridgeUIExecutor(d.server)
}

func (d *Daemon) effectiveAutoApproveUI() func() bool {
	if d.opts.AutoApproveUI != nil {
		return d.opts.AutoApproveUI
	}
	return d.autoApproveUI.Load
}

func (d *Daemon) ensureADERelayOrigin(ctx context.Context) (string, error) {
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return "", err
	}
	r := svc.Relay()
	if d.mcpSrv != nil {
		r.SetADEHandler(d.mcpSrv)
	}
	return r.EnsureListening()
}

func (d *Daemon) registerControlMethods() {
	d.server.Register(rpcv1.MethodDaemonSelfControlSet, d.handleDaemonSelfControlSet)
	d.server.Register(rpcv1.MethodDaemonSelfControlStatus, d.handleDaemonSelfControlStatus)
	d.server.Register(rpcv1.MethodControlCatalog, d.handleControlCatalog)
	d.server.Register(rpcv1.MethodControlExecute, d.handleControlExecute)
	for _, m := range []string{
		rpcv1.MethodViewOpen,
		rpcv1.MethodViewPatch,
		rpcv1.MethodViewClose,
		rpcv1.MethodViewSnapshot,
		rpcv1.MethodViewAction,
		rpcv1.MethodViewStreamChunk,
	} {
		d.server.Register(m, d.viewDispatchHandler(m))
	}
}

func (d *Daemon) handleDesktopRegister(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		HostID       string   `json:"host_id"`
		Capabilities []string `json:"capabilities,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.HostID) == "" {
		return nil, invalidParamsErr(errors.New("host_id is required"))
	}
	if _, err := d.server.RegisterDesktop(ctx, params.HostID, params.Capabilities); err != nil {
		if errors.Is(err, ipc.ErrEmptyHostID) || errors.Is(err, ipc.ErrNoConnInContext) {
			return nil, invalidParamsErr(err)
		}
		return nil, err
	}
	return map[string]any{
		"ok":           true,
		"host_id":      strings.TrimSpace(params.HostID),
		"capabilities": params.Capabilities,
	}, nil
}

func (d *Daemon) handleDesktopUnregister(ctx context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{
		"ok":           true,
		"unregistered": d.server.UnregisterDesktop(ctx),
	}, nil
}

func (d *Daemon) handleEventSubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	topics, err := decodeEventTopics(raw)
	if err != nil {
		return nil, err
	}
	for _, topic := range topics {
		if err := d.server.SubscribeConn(ctx, topic); err != nil {
			if errors.Is(err, ipc.ErrNoConnInContext) || errors.Is(err, ipc.ErrEmptyTopic) {
				return nil, invalidParamsErr(err)
			}
			return nil, err
		}
	}
	return map[string]any{
		"ok":     true,
		"topic":  topics[0],
		"topics": topics,
		"seq":    d.server.EventSeq(),
	}, nil
}

func (d *Daemon) handleEventUnsubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	topics, err := decodeEventTopics(raw)
	if err != nil {
		return nil, err
	}
	for _, topic := range topics {
		if err := d.server.UnsubscribeConn(ctx, topic); err != nil {
			if errors.Is(err, ipc.ErrNoConnInContext) || errors.Is(err, ipc.ErrEmptyTopic) {
				return nil, invalidParamsErr(err)
			}
			return nil, err
		}
	}
	return map[string]any{
		"ok":     true,
		"topic":  topics[0],
		"topics": topics,
	}, nil
}

func decodeEventTopics(raw json.RawMessage) ([]string, error) {
	var params struct {
		Topic  string   `json:"topic,omitempty"`
		Topics []string `json:"topics,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	var out []string
	if t := strings.TrimSpace(params.Topic); t != "" {
		out = append(out, t)
	}
	for _, t := range params.Topics {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		out = []string{ipc.EventTopicAll}
	}
	return out, nil
}

func eventTopicForNotify(eventType, source string) string {
	et := strings.TrimSpace(eventType)
	if idx := strings.IndexByte(et, '.'); idx > 0 {
		return et[:idx]
	}
	if src := strings.TrimSpace(source); src != "" {
		return src
	}
	return "daemon"
}

func (d *Daemon) handleDaemonSelfControlSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		PluginEnabled          *bool `json:"plugin_enabled,omitempty"`
		ExternalClientsEnabled *bool `json:"external_clients_enabled,omitempty"`
		ResetExternalToken     bool  `json:"reset_external_token,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	curPlugin, curExt := d.mcpSrv.Policy()
	nextPlugin := curPlugin
	if params.PluginEnabled != nil {
		nextPlugin = *params.PluginEnabled
	}
	nextExt := curExt
	if params.ExternalClientsEnabled != nil {
		nextExt = *params.ExternalClientsEnabled
	}
	if !nextPlugin {
		nextExt = false
	}

	d.mcpSrv.SetPolicy(nextPlugin, nextExt)
	d.controlMu.Lock()
	if !nextPlugin || !nextExt {
		d.externalToken = ""
	}
	d.controlMu.Unlock()

	if !nextPlugin || !nextExt {
		return d.selfControlStatusResponse(ctx, false)
	}
	return d.selfControlStatusResponse(ctx, params.ResetExternalToken)
}

func (d *Daemon) handleDaemonSelfControlStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.selfControlStatusResponse(ctx, false)
}

func (d *Daemon) selfControlStatusResponse(ctx context.Context, resetToken bool) (map[string]any, error) {
	pluginEnabled, externalEnabled := d.mcpSrv.Policy()
	resp := map[string]any{
		"plugin_enabled":           pluginEnabled,
		"external_clients_enabled": externalEnabled,
		"active_tokens":            d.mcpSrv.ActiveTokenCount(),
	}
	if !pluginEnabled || !externalEnabled {
		return resp, nil
	}
	origin, err := d.ensureADERelayOrigin(ctx)
	if err != nil {
		return nil, err
	}
	d.controlMu.Lock()
	tok := d.externalToken
	d.controlMu.Unlock()

	if resetToken || tok == "" {
		fresh, rerr := d.mcpSrv.ResetExternalToken()
		if rerr != nil {
			return nil, rerr
		}
		d.controlMu.Lock()
		d.externalToken = fresh
		d.controlMu.Unlock()
		tok = fresh
	}
	resp["mcp_url"] = strings.TrimRight(origin, "/") + "/ade/mcp"
	resp["external_token"] = tok
	resp["active_tokens"] = d.mcpSrv.ActiveTokenCount()
	return resp, nil
}

func (d *Daemon) viewDispatchHandler(method string) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var body map[string]any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				return nil, invalidParamsErr(err)
			}
		}
		if body == nil {
			body = map[string]any{}
		}
		presetStr := firstArgString(body, "preset", "caller_preset")
		botID := firstArgString(body, "bot_id")
		pluginID := firstArgString(body, "plugin_id")

		var preset controlspec.Preset
		if presetStr != "" {
			preset = controlspec.Preset(presetStr)
		} else if pluginID != "" {
			preset = controlspec.PresetPlugin
		} else if botID != "" {
			preset = controlspec.PresetBot
		}
		if preset != controlspec.PresetBot && preset != controlspec.PresetPlugin {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodeCapabilityDenied,
				Message: fmt.Sprintf("%s is restricted to Bot and Plugin callers (D5)", method),
			}
		}
		if preset == controlspec.PresetBot && d.botsSuspended.Load() {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodePluginUnavailable,
				Message: "bots runtime is suspended",
			}
		}
		return d.callDesktopRaw(ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
			"op":     method,
			"params": body,
		})
	}
}

func (d *Daemon) liveCapabilities(
	preset controlspec.Preset,
	projectID, workspaceID, sessionID string,
) controlspec.Capabilities {
	pluginEnabled, externalEnabled := d.mcpSrv.Policy()
	return controlspec.Capabilities{
		Version:                  version,
		Preset:                   preset,
		BotsEnabled:              !d.botsSuspended.Load(),
		SelfControlPluginEnabled: pluginEnabled,
		ExternalClientsEnabled:   externalEnabled,
		DesktopAttached:          d.server != nil && d.server.HasDesktop(),
		WSLBridgeEnabled:         runtime.GOOS == "windows",
		BrowserEnabled:           false,
		ProjectID:                strings.TrimSpace(projectID),
		WorkspaceID:              strings.TrimSpace(workspaceID),
		SessionID:                strings.TrimSpace(sessionID),
	}
}

func (d *Daemon) handleControlCatalog(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Preset      string `json:"preset,omitempty"`
		ProjectID   string `json:"project_id,omitempty"`
		WorkspaceID string `json:"workspace_id,omitempty"`
		SessionID   string `json:"session_id,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	preset := controlspec.Preset(strings.TrimSpace(params.Preset))
	if preset == "" {
		preset = controlspec.PresetTerminalCLI
	}
	docBytes, err := controlspec.RenderAgentContext(
		d.liveCapabilities(preset, params.ProjectID, params.WorkspaceID, params.SessionID),
	)
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	return json.RawMessage(docBytes), nil
}

type controlExecuteParams struct {
	Operation        string         `json:"operation"`
	Arguments        map[string]any `json:"arguments,omitempty"`
	Preset           string         `json:"preset,omitempty"`
	Initiator        string         `json:"initiator,omitempty"`
	SessionID        string         `json:"session_id,omitempty"`
	BotID            string         `json:"bot_id,omitempty"`
	WorkerID         string         `json:"worker_id,omitempty"`
	ProjectID        string         `json:"project_id,omitempty"`
	WorkspaceID      string         `json:"workspace_id,omitempty"`
	TabID            string         `json:"tab_id,omitempty"`
	PaneID           string         `json:"pane_id,omitempty"`
	ClientMutationID string         `json:"client_mutation_id,omitempty"`
	ReplayOnly       bool           `json:"replay_only,omitempty"`
	ApprovalID       string         `json:"approval_id,omitempty"`
}

func (d *Daemon) handleControlExecute(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[controlExecuteParams](raw)
	if err != nil {
		return nil, err
	}
	op, ok := controlspec.LookupByName(params.Operation)
	if !ok {
		return nil, invalidParamsErr(fmt.Errorf("unknown control operation %q", params.Operation))
	}
	preset := controlspec.Preset(strings.TrimSpace(params.Preset))
	if preset == "" {
		if strings.TrimSpace(params.BotID) != "" {
			preset = controlspec.PresetBot
		} else {
			preset = controlspec.PresetTerminalCLI
		}
	}
	if !preset.Valid() {
		return nil, invalidParamsErr(fmt.Errorf("invalid preset %q", preset))
	}
	sessID := strings.TrimSpace(params.SessionID)
	botID := strings.TrimSpace(params.BotID)
	workerID := strings.TrimSpace(params.WorkerID)
	if preset.IsBotOrPlugin() && sessID != "" && !strings.HasPrefix(sessID, "bot-") && botID == "" {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeCapabilityDenied,
			Message: fmt.Sprintf("non-bot session %q cannot escalate to preset %q", sessID, preset),
		}
	}
	if err := d.checkCallerPolicy(preset); err != nil {
		return nil, err
	}
	if !op.AllowsPreset(preset) {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeCapabilityDenied,
			Message: fmt.Sprintf("operation %q is not permitted for preset %q", op.Name, preset),
		}
	}
	initiator := strings.TrimSpace(params.Initiator)
	hasAgentIdentity := sessID != "" || botID != "" || workerID != ""
	if hasAgentIdentity && strings.EqualFold(initiator, string(policy.InitiatorPerson)) {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeCapabilityDenied,
			Message: "agent/bot/session caller cannot claim initiator \"person\"",
		}
	}

	args := cloneAnyMap(params.Arguments)
	delete(args, "cross_project_approved")
	if params.ClientMutationID != "" && firstArgString(args, "client_mutation_id") == "" {
		args["client_mutation_id"] = strings.TrimSpace(params.ClientMutationID)
	}
	if params.ReplayOnly {
		args["replay_only"] = true
	}
	if op.Name == "approval.resolve" && params.ApprovalID != "" && firstArgString(args, "approval_id") == "" {
		args["approval_id"] = strings.TrimSpace(params.ApprovalID)
	}
	approvalID := firstNonEmptyStr(params.ApprovalID, firstArgString(args, "approval_id"))

	caller := mcpserver.CallerIdentity{
		Preset:      preset,
		Initiator:   initiator,
		SessionID:   strings.TrimSpace(params.SessionID),
		BotID:       strings.TrimSpace(params.BotID),
		WorkerID:    strings.TrimSpace(params.WorkerID),
		ProjectID:   strings.TrimSpace(params.ProjectID),
		WorkspaceID: strings.TrimSpace(params.WorkspaceID),
		TabID:       strings.TrimSpace(params.TabID),
		PaneID:      strings.TrimSpace(params.PaneID),
	}

	if err := mcpserver.ValidateDispatchScope(caller, op, args); err != nil {
		var ge *mcpserver.GuardError
		if errors.As(err, &ge) && errors.Is(err, mcpserver.ErrCrossProjectConfirmationRequired) {
			approved, aerr := d.authorizeCrossProjectWithApproval(ctx, caller, op, ge, approvalID)
			if aerr != nil {
				return nil, aerr
			}
			if !approved {
				rawGE, _ := json.Marshal(ge)
				return nil, &rpcv1.Error{
					Code:    rpcv1.CodeCapabilityDenied,
					Message: ge.Message,
					Data:    rawGE,
				}
			}
			caller.CrossProjectApproved = true
		} else {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodeCapabilityDenied,
				Message: err.Error(),
			}
		}
	}

	mutID := firstArgString(args, "client_mutation_id")
	replayOnly, _ := args["replay_only"].(bool)
	var receiptKey controlspec.ReceiptKey
	var fp string

	if mutID != "" {
		var ferr error
		fp, ferr = controlspec.ComputeFingerprint(op.Name, args)
		if ferr != nil {
			return nil, ferr
		}
		receiptKey = controlspec.ReceiptKey{
			CallerKey:        controlCallerKey(caller),
			OpName:           op.Name,
			ClientMutationID: mutID,
		}
		if replayOnly {
			rec, found, lerr := d.receipts.Lookup(ctx, receiptKey)
			if lerr != nil {
				return nil, lerr
			}
			if !found || rec.State != controlspec.ReceiptCompleted {
				return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: controlspec.ErrReceiptNotFound.Error()}
			}
			if rec.Fingerprint != fp {
				return nil, &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: controlspec.ErrReceiptConflict.Error()}
			}
			return rec.Result, nil
		}
		existing, acquired, aerr := d.receipts.Acquire(ctx, receiptKey, fp)
		if aerr != nil {
			if errors.Is(aerr, controlspec.ErrReceiptConflict) || errors.Is(aerr, controlspec.ErrReceiptInProgress) {
				return nil, &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: aerr.Error()}
			}
			return nil, aerr
		}
		if !acquired && existing != nil {
			return existing.Result, nil
		}
	} else if replayOnly {
		return nil, invalidParamsErr(errors.New("replay_only requires client_mutation_id"))
	}

	out, derr := d.dispatchControlOpWithApproval(ctx, caller, op, args, approvalID)
	if derr != nil {
		if mutID != "" {
			_ = d.receipts.Abort(ctx, receiptKey)
		}
		return nil, derr
	}
	if mutID != "" {
		if isConfirmationRequiredResult(out) {
			_ = d.receipts.Abort(ctx, receiptKey)
		} else if encoded, merr := json.Marshal(out); merr == nil {
			_ = d.receipts.Complete(ctx, receiptKey, fp, encoded, false)
		}
	}
	return out, nil
}

func isConfirmationRequiredResult(v any) bool {
	switch res := v.(type) {
	case map[string]any:
		if req, ok := res["confirmation_required"].(bool); ok && req {
			return true
		}
		return res["status"] == "confirmation_required"
	case control.UIActionOutcome:
		return res.Status == control.UIStatusConfirmationRequired
	default:
		return false
	}
}

func (d *Daemon) checkCallerPolicy(preset controlspec.Preset) error {
	pluginEnabled, externalEnabled := d.mcpSrv.Policy()
	switch preset {
	case controlspec.PresetBot, controlspec.PresetOrchestrator:
		if d.botsSuspended.Load() {
			return &rpcv1.Error{
				Code:    rpcv1.CodePluginUnavailable,
				Message: "bots runtime is suspended",
			}
		}
		return nil
	case controlspec.PresetPlugin:
		return nil
	case controlspec.PresetChatAgent, controlspec.PresetTerminalCLI:
		if !pluginEnabled {
			return &rpcv1.Error{
				Code:    rpcv1.CodeCapabilityDenied,
				Message: controlspec.PluginDisabledNotice,
			}
		}
		return nil
	case controlspec.PresetExternal:
		if !pluginEnabled {
			return &rpcv1.Error{
				Code:    rpcv1.CodeCapabilityDenied,
				Message: controlspec.PluginDisabledNotice,
			}
		}
		if !externalEnabled {
			return &rpcv1.Error{
				Code:    rpcv1.CodeCapabilityDenied,
				Message: mcpserver.ErrExternalDisabled.Error(),
			}
		}
		return nil
	default:
		return invalidParamsErr(fmt.Errorf("invalid preset %q", preset))
	}
}

func (d *Daemon) dispatchControlOp(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (any, error) {
	return d.dispatchControlOpWithApproval(ctx, caller, op, args, firstArgString(args, "approval_id"))
}

func (d *Daemon) dispatchControlOpWithApproval(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
	approvalID string,
) (any, error) {
	if err := d.checkCallerPolicy(caller.Preset); err != nil {
		return nil, err
	}
	if !op.AllowsPreset(caller.Preset) {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeCapabilityDenied,
			Message: fmt.Sprintf("operation %q is not permitted for preset %q", op.Name, caller.Preset),
		}
	}

	if op.Name == "approval.resolve" {
		isHumanOperator := parseControlInitiator(caller) == policy.InitiatorPerson &&
			caller.Preset == controlspec.PresetTerminalCLI &&
			strings.TrimSpace(caller.TokenID) == "" &&
			strings.TrimSpace(caller.SessionID) == "" &&
			strings.TrimSpace(caller.BotID) == "" &&
			strings.TrimSpace(caller.WorkerID) == ""
		if !isHumanOperator {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodeCapabilityDenied,
				Message: "approval.resolve requires a human operator caller; agents cannot self-approve",
			}
		}
		return d.dispatchApprovalOp(ctx, op, args)
	}

	if op.EffectiveRequiresConfirm(args) {
		card, err := d.enforceControlConfirmation(ctx, caller, op, args, approvalID)
		if err != nil {
			return nil, err
		}
		if card != nil {
			return card, nil
		}
	}

	switch op.Group {
	case "terminal":
		return d.dispatchTerminalOp(ctx, op, args)
	case "tab":
		return d.dispatchTabOp(ctx, op, args)
	case "file":
		return d.dispatchFileOp(ctx, caller, op, args)
	case "ui":
		return d.callDesktopRaw(ctx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
			"op":     op.Name,
			"params": args,
		})
	case "view":
		return d.callDesktopRaw(ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
			"op":     op.Name,
			"params": args,
		})
	case "workspace":
		return d.dispatchWorkspaceOp(ctx, caller, op, args)
	case "chat":
		return d.dispatchChatOp(ctx, caller, op, args)
	case "approval":
		return d.dispatchApprovalOp(ctx, op, args)
	case "bot.orchestration":
		return d.dispatchBotOrchOp(ctx, caller, op, args)
	case "daemon":
		return d.handleDaemonStatus(ctx, nil)
	case "discovery":
		raw, err := controlspec.RenderAgentContext(
			d.liveCapabilities(caller.Preset, caller.ProjectID, caller.WorkspaceID, caller.SessionID),
		)
		if err != nil {
			return nil, invalidParamsErr(err)
		}
		return json.RawMessage(raw), nil
	case "skills":
		caps := d.liveCapabilities(caller.Preset, caller.ProjectID, caller.WorkspaceID, caller.SessionID)
		if op.Name == "skills.list" {
			return map[string]any{"topics": controlspec.AvailableSkillTopics(caps)}, nil
		}
		md, err := controlspec.RenderSkillGuide(firstArgString(args, "topic"), caps)
		if err != nil {
			return nil, invalidParamsErr(err)
		}
		return map[string]any{"topic": firstArgString(args, "topic"), "markdown": md}, nil
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported operation %q", op.Name))
	}
}

func (d *Daemon) enforceControlConfirmation(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
	approvalID string,
) (map[string]any, error) {
	initKind := parseControlInitiator(caller)
	if op.Risk == controlspec.RiskL3 && initKind.IsUnattended() {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeCapabilityDenied,
			Message: control.ErrUnattendedL3Blocked.Error(),
		}
	}
	if d.hasApprovedControlGrant(caller, op, approvalID) {
		return nil, nil
	}
	reqID := d.enqueuePolicyApproval(
		ctx, caller, initKind, op.Name, "ctrl:"+op.Name, policyActionForRisk(op.Risk),
		fmt.Sprintf("Confirm %s (%s)", op.Name, op.Summary),
	)
	return map[string]any{
		"status":                "confirmation_required",
		"confirmation_required": true,
		"approval_id":           reqID,
		"operation":             op.Name,
		"risk_level":            string(op.Risk),
		"reason":                fmt.Sprintf("%s requires explicit confirmation (D2)", op.Name),
		"card": map[string]any{
			"card_id":   reqID,
			"kind":      op.Name,
			"title":     "Confirm " + op.Name,
			"summary":   op.Summary,
			"risk":      string(op.Risk),
			"arguments": args,
		},
	}, nil
}

func (d *Daemon) authorizeCrossProject(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
	ge *mcpserver.GuardError,
) (bool, error) {
	return d.authorizeCrossProjectWithApproval(ctx, caller, op, ge, firstArgString(args, "approval_id"))
}

func (d *Daemon) authorizeCrossProjectWithApproval(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	ge *mcpserver.GuardError,
	approvalID string,
) (bool, error) {
	digest := fmt.Sprintf("cross:%s:%s:%s", op.Name, ge.TargetProjectID, ge.TargetWorkspaceID)
	if d.hasApprovedDigestGrant(caller, op.Name, digest, approvalID, false) {
		return true, nil
	}
	d.enqueuePolicyApproval(
		ctx, caller, parseControlInitiator(caller), op.Name, digest, policy.ActionPostComment, ge.Message,
	)
	return false, nil
}

func (d *Daemon) hasApprovedControlGrant(
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	approvalID string,
) bool {
	allowSessionReuse := op.Risk != controlspec.RiskL3
	return d.hasApprovedDigestGrant(caller, op.Name, "ctrl:"+op.Name, approvalID, allowSessionReuse)
}

func (d *Daemon) hasApprovedDigestGrant(
	caller mcpserver.CallerIdentity,
	stepID, planDigest, approvalID string,
	allowSessionReuse bool,
) bool {
	eng := d.policyEngine()
	if eng == nil {
		return false
	}
	runID := controlCallerKey(caller)
	if approvalID != "" {
		if pa, ok := eng.GetApproval(approvalID); ok &&
			pa.Status == policy.ApprovalApproved &&
			pa.RunID == runID &&
			pa.StepID == stepID &&
			pa.PlanDigest == planDigest {
			d.controlMu.Lock()
			_, used := d.consumedApprovals[approvalID]
			if !used {
				d.consumedApprovals[approvalID] = struct{}{}
			}
			d.controlMu.Unlock()
			if !used {
				return true
			}
		}
	}
	if !allowSessionReuse {
		return false
	}
	for _, g := range eng.ActiveGrants(runID) {
		if !g.SingleUse && g.PlanDigest == planDigest {
			return true
		}
	}
	return false
}

func (d *Daemon) enqueuePolicyApproval(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	initiator policy.InitiatorKind,
	stepID, planDigest string,
	action policy.ActionKind,
	summary string,
) string {
	reqID := newDaemonID("appr")
	eng := d.policyEngine()
	if eng == nil {
		return reqID
	}
	level, _ := policy.RequiredLevel(action)
	_, _ = eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:    reqID,
		RunID:        controlCallerKey(caller),
		StepID:       stepID,
		BotID:        caller.BotID,
		Initiator:    initiator,
		Action:       action,
		WorktreeRoot: nonEmptyControlRoot(caller.WorkspaceID),
		PlanDigest:   planDigest,
		PlanMaxLevel: level,
		RequestedAt:  time.Now().UTC(),
	}, nil, policy.ApprovalPreview{
		Summary:        summary,
		CommandPreview: stepID,
	})
	if d.server != nil {
		_, _ = d.server.PublishEvent("approval", "approval.requested", map[string]any{
			"request_id": reqID,
			"operation":  stepID,
			"summary":    summary,
			"risk_level": string(level),
		})
	}
	return reqID
}

func (d *Daemon) dispatchTerminalOp(ctx context.Context, op controlspec.Operation, args map[string]any) (any, error) {
	switch op.Name {
	case "terminal.send":
		if firstArgString(args, "pane_id") == "" || firstArgString(args, "input") == "" {
			return nil, invalidParamsErr(errors.New("terminal.send requires pane_id and input"))
		}
	case "terminal.split", "terminal.read", "terminal.wait", "terminal.close":
		if firstArgString(args, "pane_id") == "" {
			return nil, invalidParamsErr(fmt.Errorf("%s requires pane_id", op.Name))
		}
	}
	return d.callDesktopRaw(ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   op.Name,
		"args": args,
	})
}

func (d *Daemon) dispatchTabOp(ctx context.Context, op controlspec.Operation, args map[string]any) (any, error) {
	if (op.Name == "tab.focus" || op.Name == "tab.close") && firstArgString(args, "tab_id") == "" {
		return nil, invalidParamsErr(fmt.Errorf("%s requires tab_id", op.Name))
	}
	payload := map[string]any{
		"kind":     op.Name,
		"tab_kind": firstArgString(args, "kind"),
		"tab_id":   firstArgString(args, "tab_id"),
		"title":    firstArgString(args, "title"),
		"cwd":      firstArgString(args, "cwd"),
		"focus":    argBool(args, "focus"),
		"args":     args,
	}
	return d.callDesktopRaw(ctx, rpcv1.MethodDesktopUIExecute, payload)
}

func (d *Daemon) dispatchFileOp(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (any, error) {
	req := control.UIActionRequest{
		Kind:         control.UIActionKind(op.Name),
		BotID:        caller.BotID,
		SessionID:    caller.SessionID,
		Initiator:    parseControlInitiator(caller),
		WorktreeRoot: firstArgString(args, "worktree_root"),
		Path:         firstArgString(args, "path"),
		Line:         argInt(args, "line"),
		Column:       argInt(args, "column"),
		Staged:       argBool(args, "staged"),
		Mode:         firstArgString(args, "mode"),
		Focus:        argBool(args, "focus"),
	}
	if req.WorktreeRoot == "" && caller.WorkspaceID != "" {
		req.WorktreeRoot = d.lookupWorkspacePath(ctx, caller.WorkspaceID)
	}
	if req.WorktreeRoot == "" {
		req.WorktreeRoot = d.opts.RepoRoot
	}
	if req.WorktreeRoot == "" && req.Initiator != policy.InitiatorPerson {
		req.Initiator = policy.InitiatorPerson
	}
	d.svcMu.Lock()
	db := d.lazyDB
	d.svcMu.Unlock()
	uiCtrl := control.NewUIActionController(control.UIActionConfig{
		AutoApproveUIActions: func() bool { return true },
		PolicyEngine:         d.policyEngine(),
		Executor:             d.effectiveUIExecutor(),
		DB:                   db,
	})
	out, err := uiCtrl.Dispatch(ctx, req)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return out, nil
}

func (d *Daemon) dispatchWorkspaceOp(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (any, error) {
	svc, err := d.ensureProjectsService(ctx)
	if err != nil {
		return nil, err
	}
	switch op.Name {
	case "workspace.list":
		snap, cerr := svc.Catalog(ctx, rpcv1.ProjectCatalogParams{})
		if cerr != nil {
			return nil, mapProjectsError(cerr)
		}
		filterProj := firstArgString(args, "project_id")
		if filterProj == "" {
			filterProj = caller.ProjectID
		}
		out := make([]rpcv1.Workspace, 0, len(snap.Workspaces))
		for _, ws := range snap.Workspaces {
			if filterProj != "" && ws.ProjectID != filterProj {
				continue
			}
			out = append(out, ws)
		}
		return map[string]any{"workspaces": out}, nil
	case "workspace.create":
		projID := firstArgString(args, "project_id")
		if projID == "" {
			projID = caller.ProjectID
		}
		ws, cerr := svc.CreateWorkspace(ctx, rpcv1.WorkspaceCreateParams{
			ProjectID:      projID,
			Mode:           "new_worktree",
			Name:           firstArgString(args, "name"),
			BranchOverride: firstArgString(args, "branch"),
			BaseRef:        firstArgString(args, "base_branch"),
		})
		if cerr != nil {
			return nil, mapProjectsError(cerr)
		}
		return ws, nil
	case "workspace.remove":
		targetWS := firstArgString(args, "target_workspace_id", "workspace_id")
		res, rerr := d.removeWorkspaceSafely(ctx, svc, rpcv1.WorkspaceRemoveParams{
			WorkspaceID:    targetWS,
			RemoveWorktree: true,
			Force:          argBool(args, "force"),
		})
		if rerr != nil {
			return nil, mapProjectsError(rerr)
		}
		return res, nil
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported workspace op %q", op.Name))
	}
}

func (d *Daemon) dispatchChatOp(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (any, error) {
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	switch op.Name {
	case "chat.list":
		wsDir := ""
		wsID := firstArgString(args, "workspace_id")
		if wsID == "" {
			wsID = caller.WorkspaceID
		}
		if wsID != "" {
			wsDir = d.lookupWorkspacePath(ctx, wsID)
		}
		sessions, lerr := svc.ListSessions(ctx, chat.ListSessionsRequest{WorkspaceDir: wsDir})
		if lerr != nil {
			return nil, mapChatError(lerr)
		}
		return map[string]any{"sessions": sessions}, nil
	case "chat.send":
		res, serr := svc.Send(ctx, chat.SendRequest{
			SessionID: firstArgString(args, "target_session_id", "session_id"),
			Text:      firstArgString(args, "message", "text"),
		})
		if serr != nil {
			return nil, mapChatError(serr)
		}
		return res, nil
	case "chat.read":
		page, herr := svc.HistoryPage(ctx, chat.HistoryPageRequest{
			SessionID: firstArgString(args, "session_id"),
			Limit:     argInt(args, "limit"),
		})
		if herr != nil {
			return nil, mapChatError(herr)
		}
		return page, nil
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported chat op %q", op.Name))
	}
}

func (d *Daemon) dispatchApprovalOp(ctx context.Context, op controlspec.Operation, args map[string]any) (any, error) {
	switch op.Name {
	case "approval.list":
		prompts := []chat.PendingPrompt{}
		d.svcMu.Lock()
		chatSvc := d.chatSvc
		d.svcMu.Unlock()
		if chatSvc != nil {
			if list, err := chatSvc.ListPrompts(ctx, firstArgString(args, "session_id")); err == nil && list != nil {
				prompts = list
			}
		}
		return map[string]any{
			"approvals": d.runtime.Policy.PendingApprovals(),
			"prompts":   prompts,
		}, nil
	case "approval.resolve":
		id := firstArgString(args, "approval_id", "request_id", "prompt_id")
		dec := strings.ToLower(firstArgString(args, "decision"))
		feedback := firstArgString(args, "feedback")
		if id == "" || dec == "" {
			return nil, invalidParamsErr(errors.New("approval_id and decision are required"))
		}
		if _, exists := d.runtime.Policy.GetApproval(id); exists {
			if dec == "reject" || dec == "deny" {
				if err := d.runtime.Policy.Deny(id, "operator", feedback); err != nil {
					return nil, mapPolicyError(err)
				}
				return map[string]any{"status": "denied", "approval_id": id}, nil
			}
			grant, err := d.runtime.Policy.Approve(id, policy.ApproveOptions{
				ApprovedBy: "operator",
				SingleUse:  dec == "allow_once",
				Note:       feedback,
			})
			if err != nil {
				return nil, mapPolicyError(err)
			}
			return map[string]any{"status": "approved", "grant": grant}, nil
		}
		svc, err := d.ensureChatService(ctx)
		if err != nil {
			return nil, err
		}
		promptDec, scope := mapControlApprovalDecision(dec)
		res, rerr := svc.ResolvePrompt(ctx, chat.PromptResolveRequest{
			PromptID: id,
			Decision: promptDec,
			Scope:    scope,
			Feedback: feedback,
		})
		if rerr != nil {
			return nil, mapChatError(rerr)
		}
		return res, nil
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported approval op %q", op.Name))
	}
}

func (d *Daemon) dispatchBotOrchOp(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	mutID := firstArgString(args, "client_mutation_id")
	var out any
	var cerr error
	switch op.Name {
	case "bot.orchestration.run_create":
		out, cerr = svc.RunCreate(ctx, botsservice.OrchRunCreateRequest{
			BotID:                firstNonEmptyStr(firstArgString(args, "bot_id"), caller.BotID),
			Objective:            firstArgString(args, "goal", "objective"),
			CoordinatorSessionID: caller.SessionID,
			RequestID:            mutID,
		})
	case "bot.orchestration.worker_start":
		runID := firstArgString(args, "run_id")
		botID := firstNonEmptyStr(firstArgString(args, "bot_id"), caller.BotID, d.lookupBotIDForRun(ctx, runID))
		out, cerr = svc.WorkerStart(ctx, botsservice.OrchWorkerStartRequest{
			RunID:     runID,
			BotID:     botID,
			Agent:     firstNonEmptyStr(firstArgString(args, "agent"), "codex"),
			Spec:      firstArgString(args, "prompt", "spec"),
			RequestID: mutID,
		})
	case "bot.orchestration.worker_list":
		var list []control.WorkerDispatch
		list, cerr = svc.WorkerList(ctx, botsservice.OrchWorkerListRequest{
			RunID: firstArgString(args, "run_id"),
			BotID: firstNonEmptyStr(firstArgString(args, "bot_id"), caller.BotID),
		})
		out = map[string]any{"workers": list}
	case "bot.orchestration.worker_read":
		out, cerr = svc.WorkerRead(ctx, botsservice.OrchWorkerReadRequest{
			DispatchID: firstArgString(args, "worker_id", "dispatch_id"),
			Limit:      argInt(args, "limit"),
		})
	case "bot.orchestration.send":
		to := firstArgString(args, "worker_id", "target_session_id", "to_handle")
		runID := firstArgString(args, "run_id")
		if runID == "" && to != "" {
			runID, to = d.lookupWorkerRunAndHandle(ctx, to)
		}
		out, cerr = svc.OrchSend(ctx, botsservice.OrchSendRequest{
			RunID:      runID,
			FromHandle: firstNonEmptyStr(caller.WorkerID, caller.SessionID, "coordinator"),
			ToHandle:   to,
			Subject:    firstNonEmptyStr(firstArgString(args, "subject"), "message"),
			Body:       firstArgString(args, "message", "body"),
			RequestID:  mutID,
		})
	case "bot.orchestration.check":
		out, cerr = svc.OrchCheck(ctx, botsservice.OrchCheckRequest{
			RunID:     firstArgString(args, "run_id"),
			RequestID: mutID,
		}, nil)
	case "bot.orchestration.inbox":
		var msgs []control.Message
		msgs, cerr = svc.OrchInbox(ctx, botsservice.OrchInboxRequest{
			RunID: firstArgString(args, "run_id"),
			Limit: argInt(args, "limit"),
		})
		out = map[string]any{"messages": msgs}
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported orchestration op %q", op.Name))
	}
	if cerr != nil {
		return nil, mapBotsError(cerr)
	}
	return out, nil
}

func (d *Daemon) callDesktopRaw(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if d.server == nil || !d.server.HasDesktop() {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodePluginUnavailable,
			Message: control.ErrRendererUnavailable.Error(),
		}
	}
	var res json.RawMessage
	if err := d.server.CallDesktop(ctx, method, params, &res); err != nil {
		if errors.Is(err, ipc.ErrNoDesktopRegistered) {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodePluginUnavailable,
				Message: control.ErrRendererUnavailable.Error(),
			}
		}
		return nil, err
	}
	if len(res) == 0 {
		return json.RawMessage(`{"ok":true}`), nil
	}
	return res, nil
}

func (d *Daemon) lookupWorkspacePath(ctx context.Context, workspaceID string) string {
	d.svcMu.Lock()
	db := d.lazyDB
	d.svcMu.Unlock()
	if db == nil || strings.TrimSpace(workspaceID) == "" {
		return ""
	}
	var p string
	if err := db.QueryRowContext(
		ctx, `SELECT path FROM workspaces WHERE id = ? LIMIT 1`, workspaceID,
	).Scan(&p); err != nil {
		return ""
	}
	return strings.TrimSpace(p)
}

func (d *Daemon) lookupBotIDForRun(ctx context.Context, runID string) string {
	d.svcMu.Lock()
	db := d.lazyDB
	d.svcMu.Unlock()
	if db == nil || strings.TrimSpace(runID) == "" {
		return ""
	}
	var botID string
	if err := db.QueryRowContext(
		ctx, `SELECT bot_id FROM bot_runs WHERE id = ? LIMIT 1`, runID,
	).Scan(&botID); err != nil {
		return ""
	}
	return strings.TrimSpace(botID)
}

func (d *Daemon) lookupWorkerRunAndHandle(ctx context.Context, workerOrHandle string) (string, string) {
	d.svcMu.Lock()
	db := d.lazyDB
	d.svcMu.Unlock()
	if db == nil || strings.TrimSpace(workerOrHandle) == "" {
		return "", workerOrHandle
	}
	var runID, handle string
	if err := db.QueryRowContext(
		ctx,
		`SELECT run_id, handle FROM bot_worker_dispatches WHERE dispatch_id = ? OR chat_session_id = ? LIMIT 1`,
		workerOrHandle, workerOrHandle,
	).Scan(&runID, &handle); err != nil {
		return "", workerOrHandle
	}
	if strings.TrimSpace(handle) == "" {
		handle = workerOrHandle
	}
	return strings.TrimSpace(runID), strings.TrimSpace(handle)
}

func mapControlApprovalDecision(dec string) (string, chat.PromptScope) {
	switch dec {
	case "allow_session":
		return "approve", chat.PromptScopeSession
	case "allow_project":
		return "approve", chat.PromptScopeProject
	case "reject", "deny":
		return "reject", chat.PromptScopeOnce
	default:
		return "approve", chat.PromptScopeOnce
	}
}

func policyActionForRisk(r controlspec.RiskLevel) policy.ActionKind {
	if r == controlspec.RiskL3 {
		return policy.ActionDeleteExternalAsset
	}
	return policy.ActionPostComment
}

func parseControlInitiator(caller mcpserver.CallerIdentity) policy.InitiatorKind {
	if kind := policy.InitiatorKind(strings.TrimSpace(caller.Initiator)); kind.Valid() {
		return kind
	}
	switch caller.Preset {
	case controlspec.PresetBot, controlspec.PresetOrchestrator:
		return policy.InitiatorHandoff
	case controlspec.PresetChatAgent, controlspec.PresetTerminalCLI, controlspec.PresetExternal:
		return policy.InitiatorEvent
	default:
		return policy.InitiatorEvent
	}
}

func controlCallerKey(caller mcpserver.CallerIdentity) string {
	switch {
	case strings.TrimSpace(caller.SessionID) != "":
		return "session:" + strings.TrimSpace(caller.SessionID)
	case strings.TrimSpace(caller.TokenID) != "":
		return "token:" + strings.TrimSpace(caller.TokenID)
	case strings.TrimSpace(caller.BotID) != "":
		return "bot:" + strings.TrimSpace(caller.BotID)
	default:
		return "preset:" + string(caller.Preset)
	}
}

func nonEmptyControlRoot(wsID string) string {
	if s := strings.TrimSpace(wsID); s != "" {
		return "/neowarp-control/" + s
	}
	return "/neowarp-control"
}

func cloneAnyMap(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func firstArgString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func argBool(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func argInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func timeNowUTCFormat() string {
	return chatjournal.FormatTime(time.Now().UTC())
}
