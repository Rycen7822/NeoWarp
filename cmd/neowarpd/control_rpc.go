package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	botsservice "github.com/Rycen7822/NeoWarp/core/bots/service"
	"github.com/Rycen7822/NeoWarp/core/chat"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func rpcErr(code int, msg string) *rpcv1.Error { return &rpcv1.Error{Code: code, Message: msg} }
func capDeniedErr(msg string) *rpcv1.Error     { return rpcErr(rpcv1.CodeCapabilityDenied, msg) }

func (d *Daemon) initControlPlane(ctx context.Context) {
	var pluginEnabled, externalEnabled, autoApprove bool
	if fs, err := config.NewFileStore(d.cfg.DataDir); err == nil {
		if s, lerr := fs.Load(ctx); lerr == nil {
			pluginEnabled = s.AgentSelfControlPluginEnabled
			externalEnabled = s.EffectiveAgentSelfControlExternalClients()
			autoApprove = s.BotsAutoApproveUIActions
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
		rpcv1.MethodViewOpen, rpcv1.MethodViewPatch, rpcv1.MethodViewClose,
		rpcv1.MethodViewSnapshot, rpcv1.MethodViewAction, rpcv1.MethodViewStreamChunk,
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
	return map[string]any{"ok": true, "host_id": strings.TrimSpace(params.HostID), "capabilities": params.Capabilities}, nil
}

func (d *Daemon) handleDesktopUnregister(ctx context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{"ok": true, "unregistered": d.server.UnregisterDesktop(ctx)}, nil
}

func (d *Daemon) handleEventSubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.handleEventSubChange(ctx, raw, true)
}

func (d *Daemon) handleEventUnsubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.handleEventSubChange(ctx, raw, false)
}

func (d *Daemon) handleEventSubChange(ctx context.Context, raw json.RawMessage, subscribe bool) (any, error) {
	var params struct {
		Topic  string   `json:"topic,omitempty"`
		Topics []string `json:"topics,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	var topics []string
	for _, rawTopic := range append([]string{params.Topic}, params.Topics...) {
		if t := strings.TrimSpace(rawTopic); t != "" {
			topics = append(topics, t)
		}
	}
	if len(topics) == 0 {
		topics = []string{ipc.EventTopicAll}
	}
	op := d.server.UnsubscribeConn
	if subscribe {
		op = d.server.SubscribeConn
	}
	for _, topic := range topics {
		if err := op(ctx, topic); err != nil {
			if errors.Is(err, ipc.ErrNoConnInContext) || errors.Is(err, ipc.ErrEmptyTopic) {
				return nil, invalidParamsErr(err)
			}
			return nil, err
		}
	}
	resp := map[string]any{"ok": true, "topic": topics[0], "topics": topics}
	if subscribe {
		resp["seq"] = d.server.EventSeq()
	}
	return resp, nil
}

func eventTopicForNotify(eventType, source string) string {
	et := strings.TrimSpace(eventType)
	if idx := strings.IndexByte(et, '.'); idx > 0 {
		return et[:idx]
	}
	return firstNonEmptyStr(source, "daemon")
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
	d.controlMu.Lock()
	nextPlugin, nextExt := d.mcpSrv.Policy()
	if params.PluginEnabled != nil {
		nextPlugin = *params.PluginEnabled
	}
	if params.ExternalClientsEnabled != nil {
		nextExt = *params.ExternalClientsEnabled
	}
	if !nextPlugin {
		nextExt = false
	}
	d.mcpSrv.SetPolicy(nextPlugin, nextExt)
	if !nextPlugin || !nextExt {
		d.externalToken = ""
	}
	d.controlMu.Unlock()
	d.syncExternalEdgePolicy(ctx, nextPlugin, nextExt)
	return d.selfControlStatusResponse(ctx, nextPlugin && nextExt && params.ResetExternalToken)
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
	if edgeURL, edgeTok, ok := d.resolveExternalSelfControlInfo(ctx, pluginEnabled, externalEnabled, resetToken); ok {
		resp["mcp_url"] = edgeURL
		resp["edge_gateway"] = true
		if edgeTok != "" {
			resp["external_token"] = edgeTok
		}
		return resp, nil
	}
	d.controlMu.Lock()
	defer d.controlMu.Unlock()
	origin, err := d.ensureADERelayOrigin(ctx)
	if err != nil {
		return nil, err
	}
	tok := d.externalToken
	if resetToken || tok == "" {
		fresh, rerr := d.mcpSrv.ResetExternalToken()
		if rerr != nil {
			return nil, rerr
		}
		d.externalToken = fresh
		tok = fresh
	}
	resp["mcp_url"] = strings.TrimRight(origin, "/") + "/ade/mcp"
	resp["external_token"] = tok
	resp["active_tokens"] = d.mcpSrv.ActiveTokenCount()
	return resp, nil
}

func (d *Daemon) resolveExternalSelfControlInfo(
	ctx context.Context, pluginEnabled, externalEnabled, resetToken bool,
) (string, string, bool) {
	cfg := d.ensureExternalEdgeConfig(ctx)
	if !cfg.Enabled {
		return "", "", false
	}
	if cfg.HasEndpoint {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var out struct {
			MCPURL        string `json:"mcp_url"`
			URL           string `json:"url"`
			Origin        string `json:"origin"`
			ExternalToken string `json:"external_token"`
			Token         string `json:"token"`
		}
		if err := d.callExternalIPC(cctx, cfg.Endpoint, "edge.mcp.configure", map[string]any{
			"plugin_enabled":           pluginEnabled,
			"external_clients_enabled": externalEnabled,
			"reset_external_token":     resetToken,
		}, &out); err == nil {
			rawURL := firstNonEmptyStr(out.MCPURL, out.URL, cfg.MCPURL)
			if rawURL == "" && strings.TrimSpace(out.Origin) != "" {
				rawURL = strings.TrimRight(strings.TrimSpace(out.Origin), "/") + "/ade/mcp"
			}
			tok := firstNonEmptyStr(out.ExternalToken, out.Token, cfg.MCPToken)
			if normURL, nerr := normalizeLoopbackMCPURL(rawURL); nerr == nil && normURL != "" && tok != "" {
				return normURL, tok, true
			}
		}
	}
	if cfg.MCPURL != "" && cfg.MCPToken != "" {
		return cfg.MCPURL, cfg.MCPToken, true
	}
	return "", "", false
}

func (d *Daemon) viewDispatchHandler(method string) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		body := map[string]any{}
		if err := decodeOptionalParams(raw, &body); err != nil {
			return nil, err
		}
		preset := controlspec.Preset(firstArgString(body, "preset", "caller_preset"))
		if preset == "" {
			if firstArgString(body, "plugin_id") != "" {
				preset = controlspec.PresetPlugin
			} else if firstArgString(body, "bot_id") != "" {
				preset = controlspec.PresetBot
			}
		}
		if preset != controlspec.PresetBot && preset != controlspec.PresetPlugin {
			return nil, capDeniedErr(fmt.Sprintf("%s is restricted to Bot and Plugin callers (D5)", method))
		}
		if preset == controlspec.PresetBot && d.botsSuspended.Load() {
			return nil, rpcErr(rpcv1.CodePluginUnavailable, "bots runtime is suspended")
		}
		return d.callDesktopRaw(ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{"op": method, "params": body})
	}
}

func (d *Daemon) liveCapabilities(preset controlspec.Preset, projectID, workspaceID, sessionID string) controlspec.Capabilities {
	pluginEnabled, externalEnabled := d.mcpSrv.Policy()
	return controlspec.Capabilities{
		Version:                  version,
		Preset:                   preset,
		BotsEnabled:              !d.botsSuspended.Load(),
		SelfControlPluginEnabled: pluginEnabled,
		ExternalClientsEnabled:   externalEnabled,
		DesktopAttached:          d.server != nil && d.server.HasDesktop(),
		WSLBridgeEnabled:         runtime.GOOS == "windows",
		ProjectID:                strings.TrimSpace(projectID),
		WorkspaceID:              strings.TrimSpace(workspaceID),
		SessionID:                strings.TrimSpace(sessionID),
	}
}

func (d *Daemon) renderAgentContext(preset controlspec.Preset, projectID, workspaceID, sessionID string) (json.RawMessage, error) {
	raw, err := controlspec.RenderAgentContext(d.liveCapabilities(preset, projectID, workspaceID, sessionID))
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	return json.RawMessage(raw), nil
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
	preset := controlspec.Preset(firstNonEmptyStr(params.Preset, string(controlspec.PresetTerminalCLI)))
	return d.renderAgentContext(preset, params.ProjectID, params.WorkspaceID, params.SessionID)
}

const maxControlForwardDepth = 2

type controlProxyContextKey struct{}

type controlProxyMeta struct {
	proxiedBy string
	depth     int
}

func withControlProxyContext(ctx context.Context, proxiedBy string, depth int) context.Context {
	return context.WithValue(ctx, controlProxyContextKey{}, controlProxyMeta{
		proxiedBy: strings.ToLower(strings.TrimSpace(proxiedBy)),
		depth:     depth,
	})
}

func controlProxyFromContext(ctx context.Context) (controlProxyMeta, bool) {
	if ctx == nil {
		return controlProxyMeta{}, false
	}
	meta, ok := ctx.Value(controlProxyContextKey{}).(controlProxyMeta)
	return meta, ok && meta.proxiedBy != ""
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
	TokenID          string         `json:"token_id,omitempty"`
	ProxiedBy        string         `json:"proxied_by,omitempty"`
	ProxyAuthToken   string         `json:"proxy_auth_token,omitempty"`
	ForwardDepth     int            `json:"forward_depth,omitempty"`
	ClientMutationID string         `json:"client_mutation_id,omitempty"`
	ReplayOnly       bool           `json:"replay_only,omitempty"`
	ApprovalID       string         `json:"approval_id,omitempty"`
}

func (d *Daemon) verifyControlProxyOrigin(proxiedByRaw, proxyAuthToken string) (bool, bool, error) {
	proxiedBy := strings.ToLower(strings.TrimSpace(proxiedByRaw))
	if proxiedBy == "" {
		return false, false, nil
	}
	if proxiedBy != "edge" && proxiedBy != "neowarp-edge" {
		return false, false, capDeniedErr(fmt.Sprintf("unsupported control proxy origin %q", proxiedByRaw))
	}
	cfg := d.resolveEdgeConfig()
	if cfg.ProxyAuthToken != "" {
		provided := strings.TrimSpace(proxyAuthToken)
		if subtle.ConstantTimeCompare([]byte(provided), []byte(cfg.ProxyAuthToken)) != 1 {
			return false, false, capDeniedErr("invalid edge proxy auth token")
		}
		return true, true, nil
	}
	if !cfg.Enabled {
		return false, false, capDeniedErr("proxied control.execute requires a configured or live edge host")
	}
	return true, false, nil
}

func (d *Daemon) handleControlExecute(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[controlExecuteParams](raw)
	if err != nil {
		return nil, err
	}
	if params.ForwardDepth < 0 || params.ForwardDepth >= maxControlForwardDepth {
		return nil, rpcErr(rpcv1.CodeOperationConflict, "control.execute proxy forward depth exceeded")
	}
	proxied, proxyTokenVerified, err := d.verifyControlProxyOrigin(params.ProxiedBy, params.ProxyAuthToken)
	if err != nil {
		return nil, err
	}
	op, ok := controlspec.LookupByName(params.Operation)
	if !ok {
		return nil, invalidParamsErr(fmt.Errorf("unknown control operation %q", params.Operation))
	}
	sessID, botID, workerID := strings.TrimSpace(params.SessionID), strings.TrimSpace(params.BotID), strings.TrimSpace(params.WorkerID)
	tokenID := strings.TrimSpace(params.TokenID)
	initiator := strings.TrimSpace(params.Initiator)

	preset := controlspec.Preset(strings.TrimSpace(params.Preset))
	if preset == "" {
		if botID != "" {
			preset = controlspec.PresetBot
		} else {
			preset = controlspec.PresetTerminalCLI
		}
	}
	if !preset.Valid() {
		return nil, invalidParamsErr(fmt.Errorf("invalid preset %q", preset))
	}
	isHumanCLIApproval := op.Name == "approval.resolve" &&
		!proxied &&
		tokenID == "" &&
		preset == controlspec.PresetTerminalCLI &&
		strings.EqualFold(initiator, string(policy.InitiatorPerson)) &&
		firstNonEmptyStr(sessID, botID, workerID) == ""
	if op.Name == "approval.resolve" && !isHumanCLIApproval {
		return nil, capDeniedErr("approval.resolve requires a human operator caller; agents cannot self-approve")
	}
	if !isHumanCLIApproval {
		if preset == controlspec.PresetPlugin && !(proxied && proxyTokenVerified) {
			return nil, capDeniedErr(fmt.Sprintf("caller cannot escalate to preset %q via control.execute", preset))
		}
		if (preset == controlspec.PresetBot || preset == controlspec.PresetOrchestrator) && !d.verifyBotCaller(ctx, botID, sessID) {
			return nil, capDeniedErr(fmt.Sprintf("unverified caller cannot escalate to preset %q", preset))
		}
		if err := d.checkCallerAndOp(preset, op); err != nil {
			return nil, err
		}
	}
	if (sessID != "" || botID != "" || workerID != "" || proxied) && strings.EqualFold(initiator, string(policy.InitiatorPerson)) {
		return nil, capDeniedErr(`agent/bot/session caller cannot claim initiator "person"`)
	}

	args := maps.Clone(params.Arguments)
	if args == nil {
		args = map[string]any{}
	}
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
		TokenID:     tokenID,
		Preset:      preset,
		Initiator:   initiator,
		SessionID:   sessID,
		BotID:       botID,
		WorkerID:    workerID,
		ProjectID:   strings.TrimSpace(params.ProjectID),
		WorkspaceID: strings.TrimSpace(params.WorkspaceID),
		TabID:       strings.TrimSpace(params.TabID),
		PaneID:      strings.TrimSpace(params.PaneID),
	}
	if !isHumanCLIApproval {
		if err := mcpserver.ValidateDispatchScope(caller, op, args); err != nil {
			var ge *mcpserver.GuardError
			if !errors.As(err, &ge) || !errors.Is(err, mcpserver.ErrCrossProjectConfirmationRequired) {
				return nil, capDeniedErr(err.Error())
			}
			approved, aerr := d.authorizeCrossProjectWithApproval(ctx, caller, op, args, ge, approvalID)
			if aerr != nil {
				return nil, aerr
			}
			if !approved {
				rawGE, _ := json.Marshal(ge)
				return nil, &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: ge.Message, Data: rawGE}
			}
			caller.CrossProjectApproved = true
			caller.CrossProjectAuthVerified = true
		}
	}
	if proxied {
		ctx = withControlProxyContext(ctx, params.ProxiedBy, params.ForwardDepth+1)
	}
	releaseHandoff, herr := d.beginHandoffControlOp(op, args)
	if herr != nil {
		return nil, herr
	}
	defer releaseHandoff()
	return d.executeWithReceipt(ctx, caller, op, args, approvalID)
}

func (d *Daemon) beginHandoffControlOp(op controlspec.Operation, args map[string]any) (func(), error) {
	if d == nil {
		return func() {}, nil
	}
	if op.Name == "chat.send" {
		return d.beginHandoffSessionOp(firstArgString(args, "target_session_id", "session_id"))
	}
	if op.Name == "bot.collab" && strings.EqualFold(firstArgString(args, "action"), "send") {
		params, _ := args["params"].(map[string]any)
		targetSessID := firstArgString(params, "target_session_id", "session_id")
		if targetSessID == "" {
			if targetBot := firstArgString(params, "target_bot_id"); targetBot != "" {
				targetSessID = d.resolveTargetBotSessionIDForHandoff(
					context.Background(), targetBot, firstArgString(params, "target_chat_id"),
				)
			}
		}
		return d.beginHandoffSessionOp(targetSessID)
	}
	if d.draining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	if !d.handoffDraining.Load() {
		return func() {}, nil
	}
	switch op.Group {
	case "approval", "daemon", "discovery", "skills":
		return func() {}, nil
	default:
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
}

func (d *Daemon) verifyBotCaller(ctx context.Context, botID, sessID string) bool {
	if botID == "" && sessID == "" {
		return false
	}
	db, err := d.readOnlyDB(ctx)
	if err != nil || db == nil {
		return false
	}
	if botID != "" {
		bot, ok := loadBotLaunchRow(ctx, db, botID)
		if !ok {
			return false
		}
		if sessID == "" {
			return true
		}
		linked, ok := lookupBotForSession(ctx, db, sessID)
		return ok && linked.id == bot.id
	}
	_, ok := lookupBotForSession(ctx, db, sessID)
	return ok
}

func (d *Daemon) ensureDB(ctx context.Context) (*sql.DB, error) {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	return d.ensureLazyDBLocked(ctx)
}

func (d *Daemon) executeWithReceipt(
	ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any, approvalID string,
) (any, error) {
	mutID, replayOnly := firstArgString(args, "client_mutation_id"), argBool(args, "replay_only")
	if mutID == "" {
		if replayOnly {
			return nil, invalidParamsErr(errors.New("replay_only requires client_mutation_id"))
		}
		return d.dispatchControlOpWithApproval(ctx, caller, op, args, approvalID)
	}
	fp, err := controlspec.ComputeFingerprint(op.Name, args)
	if err != nil {
		return nil, err
	}
	key := controlspec.ReceiptKey{CallerKey: controlCallerKey(caller), OpName: op.Name, ClientMutationID: mutID}
	if replayOnly {
		rec, found, lerr := d.receipts.Lookup(ctx, key)
		if lerr != nil {
			return nil, lerr
		}
		if !found || rec.State != controlspec.ReceiptCompleted {
			return nil, rpcErr(rpcv1.CodeNotFound, controlspec.ErrReceiptNotFound.Error())
		}
		if rec.Fingerprint != fp {
			return nil, rpcErr(rpcv1.CodeOperationConflict, controlspec.ErrReceiptConflict.Error())
		}
		return rec.Result, nil
	}
	existing, acquired, aerr := d.receipts.Acquire(ctx, key, fp)
	if aerr != nil {
		if errors.Is(aerr, controlspec.ErrReceiptConflict) || errors.Is(aerr, controlspec.ErrReceiptInProgress) {
			return nil, rpcErr(rpcv1.CodeOperationConflict, aerr.Error())
		}
		return nil, aerr
	}
	if !acquired && existing != nil {
		return existing.Result, nil
	}
	out, derr := d.dispatchControlOpWithApproval(ctx, caller, op, args, approvalID)
	if derr != nil || isConfirmationRequiredResult(out) {
		_ = d.receipts.Abort(ctx, key)
		return out, derr
	}
	if encoded, merr := json.Marshal(out); merr == nil {
		_ = d.receipts.Complete(ctx, key, fp, encoded, false)
	}
	return out, nil
}

func isConfirmationRequiredResult(v any) bool {
	switch res := v.(type) {
	case map[string]any:
		return argBool(res, "confirmation_required") || res["status"] == "confirmation_required"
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
			return rpcErr(rpcv1.CodePluginUnavailable, "bots runtime is suspended")
		}
		return nil
	case controlspec.PresetPlugin:
		return nil
	case controlspec.PresetChatAgent, controlspec.PresetTerminalCLI, controlspec.PresetExternal:
		if !pluginEnabled {
			return capDeniedErr(controlspec.PluginDisabledNotice)
		}
		if preset == controlspec.PresetExternal && !externalEnabled {
			return capDeniedErr(mcpserver.ErrExternalDisabled.Error())
		}
		return nil
	default:
		return invalidParamsErr(fmt.Errorf("invalid preset %q", preset))
	}
}

func (d *Daemon) checkCallerAndOp(preset controlspec.Preset, op controlspec.Operation) error {
	if err := d.checkCallerPolicy(preset); err != nil {
		return err
	}
	if !op.AllowsPreset(preset) {
		return capDeniedErr(fmt.Sprintf("operation %q is not permitted for preset %q", op.Name, preset))
	}
	return nil
}

func (d *Daemon) dispatchControlOp(ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any) (any, error) {
	return d.dispatchControlOpWithApproval(ctx, caller, op, args, firstArgString(args, "approval_id"))
}

func (d *Daemon) dispatchControlOpWithApproval(
	ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any, approvalID string,
) (any, error) {
	if op.Name == "approval.resolve" {
		if parseControlInitiator(caller) != policy.InitiatorPerson ||
			caller.Preset != controlspec.PresetTerminalCLI ||
			firstNonEmptyStr(caller.TokenID, caller.SessionID, caller.BotID, caller.WorkerID) != "" {
			return nil, capDeniedErr("approval.resolve requires a human operator caller; agents cannot self-approve")
		}
		return d.dispatchApprovalOp(ctx, op, args)
	}
	if err := d.checkCallerAndOp(caller.Preset, op); err != nil {
		return nil, err
	}
	if op.EffectiveRequiresConfirm(args) && !caller.CrossProjectAuthVerified {
		if card, err := d.enforceControlConfirmation(ctx, caller, op, args, approvalID); err != nil || card != nil {
			return card, err
		}
	}

	switch op.Group {
	case "terminal":
		return d.dispatchTerminalOp(ctx, op, args)
	case "tab":
		return d.dispatchTabOp(ctx, op, args)
	case "file":
		return d.dispatchFileOp(ctx, caller, op, args)
	case "ui", "view":
		m := rpcv1.MethodDesktopStatusUpdate
		params := args
		if op.Group == "view" {
			m = rpcv1.MethodDesktopViewDispatch
			params = maps.Clone(args)
			if params == nil {
				params = map[string]any{}
			}
			if caller.SessionID != "" && firstArgString(params, "session_id", "sessionId") == "" {
				params["session_id"] = caller.SessionID
			}
			if caller.BotID != "" && firstArgString(params, "bot_id", "botId") == "" {
				params["bot_id"] = caller.BotID
			}
		}
		return d.callDesktopRaw(ctx, m, map[string]any{"op": op.Name, "params": params})
	case "workspace":
		return d.dispatchWorkspaceOp(ctx, caller, op, args)
	case "chat":
		return d.dispatchChatOp(ctx, caller, op, args)
	case "approval":
		return d.dispatchApprovalOp(ctx, op, args)
	case "bot":
		if op.Name == "bot.collab" {
			return d.handleBotCollab(ctx, caller, args)
		}
		return nil, invalidParamsErr(fmt.Errorf("unsupported bot op %q", op.Name))
	case "bot.orchestration":
		return d.dispatchBotOrchOp(ctx, caller, op, args)
	case "warehouse", "canvas", "board":
		return d.dispatchSurfaceOp(ctx, caller, op, args)
	case "feed":
		return d.dispatchFeedControlOp(ctx, caller, op, args)
	case "daemon":
		return d.handleDaemonStatus(ctx, nil)
	case "discovery":
		return d.renderAgentContext(caller.Preset, caller.ProjectID, caller.WorkspaceID, caller.SessionID)
	case "skills":
		caps := d.liveCapabilities(caller.Preset, caller.ProjectID, caller.WorkspaceID, caller.SessionID)
		if op.Name == "skills.list" {
			return map[string]any{"topics": controlspec.AvailableSkillTopics(caps)}, nil
		}
		topic := firstArgString(args, "topic")
		md, err := controlspec.RenderSkillGuide(topic, caps)
		if err != nil {
			return nil, invalidParamsErr(err)
		}
		return map[string]any{"topic": topic, "markdown": md}, nil
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported operation %q", op.Name))
	}
}

func (d *Daemon) enforceControlConfirmation(
	ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any, approvalID string,
) (map[string]any, error) {
	initKind := parseControlInitiator(caller)
	if op.Risk == controlspec.RiskL3 && initKind.IsUnattended() {
		return nil, capDeniedErr(control.ErrUnattendedL3Blocked.Error())
	}
	fp, err := controlspec.ComputeFingerprint(op.Name, args)
	if err != nil {
		return nil, err
	}
	planDigest := "ctrl:" + op.Name + ":" + fp
	if d.hasApprovedDigestGrant(caller, op.Name, planDigest, approvalID, op.Risk != controlspec.RiskL3) {
		return nil, nil
	}
	action := policy.ActionPostComment
	if op.Risk == controlspec.RiskL3 {
		action = policy.ActionDeleteExternalAsset
	}
	reqID := d.enqueuePolicyApproval(
		ctx, caller, initKind, op.Name, planDigest, action, fmt.Sprintf("Confirm %s (%s)", op.Name, op.Summary),
	)
	return map[string]any{
		"status": "confirmation_required", "confirmation_required": true, "approval_id": reqID,
		"operation": op.Name, "risk_level": string(op.Risk),
		"reason": fmt.Sprintf("%s requires explicit confirmation (D2)", op.Name),
		"card": map[string]any{
			"card_id": reqID, "kind": op.Name, "title": "Confirm " + op.Name,
			"summary": op.Summary, "risk": string(op.Risk), "arguments": args,
		},
	}, nil
}

func (d *Daemon) authorizeCrossProject(
	ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any, ge *mcpserver.GuardError,
) (bool, error) {
	return d.authorizeCrossProjectWithApproval(ctx, caller, op, args, ge, firstArgString(args, "approval_id"))
}

func (d *Daemon) authorizeCrossProjectWithApproval(
	ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation,
	args map[string]any, ge *mcpserver.GuardError, approvalID string,
) (bool, error) {
	if op.Name == "approval.resolve" {
		return false, nil
	}
	initKind := parseControlInitiator(caller)
	needsConfirm := op.EffectiveRequiresConfirm(args)
	if needsConfirm && op.Risk == controlspec.RiskL3 && initKind.IsUnattended() {
		return false, capDeniedErr(control.ErrUnattendedL3Blocked.Error())
	}
	fp, err := controlspec.ComputeFingerprint(op.Name, args)
	if err != nil {
		return false, err
	}
	targetProj, targetWS, msg := "", "", "cross-project access requires explicit human confirmation"
	if ge != nil {
		targetProj, targetWS, msg = ge.TargetProjectID, ge.TargetWorkspaceID, ge.Message
	}
	digest := fmt.Sprintf("cross:%s:%s:%s:%s", op.Name, targetProj, targetWS, fp)
	if d.hasApprovedDigestGrant(caller, op.Name, digest, approvalID, false) {
		return true, nil
	}
	action := policy.ActionPostComment
	if needsConfirm && op.Risk == controlspec.RiskL3 {
		action = policy.ActionDeleteExternalAsset
	}
	summary := msg
	if needsConfirm {
		summary = fmt.Sprintf("%s; confirm %s (%s)", msg, op.Name, op.Summary)
	}
	reqID := d.enqueuePolicyApproval(ctx, caller, initKind, op.Name, digest, action, summary)
	if ge != nil {
		ge.ApprovalID = reqID
	}
	return false, nil
}

func (d *Daemon) hasApprovedDigestGrant(caller mcpserver.CallerIdentity, stepID, planDigest, approvalID string, allowSessionReuse bool) bool {
	eng := d.policyEngine()
	if eng == nil {
		return false
	}
	runID := controlCallerKey(caller)
	if approvalID != "" {
		if pa, ok := eng.GetApproval(approvalID); ok &&
			pa.Status == policy.ApprovalApproved && pa.RunID == runID && pa.StepID == stepID && pa.PlanDigest == planDigest {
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
	ctx context.Context, caller mcpserver.CallerIdentity, initiator policy.InitiatorKind,
	stepID, planDigest string, action policy.ActionKind, summary string,
) string {
	reqID := newDaemonID("appr")
	eng := d.policyEngine()
	if eng == nil {
		return reqID
	}
	level, _ := policy.RequiredLevel(action)
	root := "/neowarp-control"
	if wsID := strings.TrimSpace(caller.WorkspaceID); wsID != "" {
		root += "/" + wsID
	}
	_, _ = eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:    reqID,
		RunID:        controlCallerKey(caller),
		StepID:       stepID,
		BotID:        caller.BotID,
		Initiator:    initiator,
		Action:       action,
		WorktreeRoot: root,
		PlanDigest:   planDigest,
		PlanMaxLevel: level,
		RequestedAt:  time.Now().UTC(),
	}, nil, policy.ApprovalPreview{Summary: summary, CommandPreview: stepID})
	if d.server != nil {
		_, _ = d.server.PublishEvent("approval", "approval.requested", map[string]any{
			"request_id": reqID, "operation": stepID, "summary": summary, "risk_level": string(level),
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
	return d.callDesktopRaw(ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{"op": op.Name, "args": args})
}

func (d *Daemon) dispatchTabOp(ctx context.Context, op controlspec.Operation, args map[string]any) (any, error) {
	if (op.Name == "tab.focus" || op.Name == "tab.close") && firstArgString(args, "tab_id") == "" {
		return nil, invalidParamsErr(fmt.Errorf("%s requires tab_id", op.Name))
	}
	return d.callDesktopRaw(ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind": op.Name, "tab_kind": firstArgString(args, "kind"), "tab_id": firstArgString(args, "tab_id"),
		"title": firstArgString(args, "title"), "cwd": firstArgString(args, "cwd"), "focus": argBool(args, "focus"), "args": args,
	})
}

func (d *Daemon) dispatchFileOp(ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any) (any, error) {
	boundRoot := firstNonEmptyStr(d.lookupWorkspacePath(ctx, caller.WorkspaceID), d.opts.RepoRoot)
	if caller.CrossProjectApproved {
		if targetWS := firstArgString(args, "workspace_id"); targetWS != "" {
			if targetRoot := d.lookupWorkspacePath(ctx, targetWS); targetRoot != "" {
				boundRoot = targetRoot
			}
		}
	}
	clientRoot := firstArgString(args, "worktree_root")
	effectiveRoot := boundRoot
	if boundRoot != "" && clientRoot != "" {
		if !pathWithinWorkspaceDir(clientRoot, boundRoot) {
			return nil, capDeniedErr(fmt.Sprintf("worktree_root %q escapes caller workspace", clientRoot))
		}
		effectiveRoot = clientRoot
	} else if effectiveRoot == "" &&
		caller.Preset == controlspec.PresetTerminalCLI &&
		firstNonEmptyStr(caller.TokenID, caller.SessionID, caller.BotID, caller.WorkerID) == "" {
		effectiveRoot = clientRoot
	}
	req := control.UIActionRequest{
		Kind:         control.UIActionKind(op.Name),
		BotID:        caller.BotID,
		SessionID:    caller.SessionID,
		Initiator:    parseControlInitiator(caller),
		WorktreeRoot: effectiveRoot,
		Path:         firstArgString(args, "path"),
		Line:         argInt(args, "line"),
		Column:       argInt(args, "column"),
		Staged:       argBool(args, "staged"),
		Mode:         firstArgString(args, "mode"),
		Focus:        argBool(args, "focus"),
	}
	out, err := control.NewUIActionController(control.UIActionConfig{
		AutoApproveUIActions: func() bool { return true },
		PolicyEngine:         d.policyEngine(),
		Executor:             d.effectiveUIExecutor(),
		DB:                   d.currentLazyDB(),
	}).Dispatch(ctx, req)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return out, nil
}

func (d *Daemon) dispatchWorkspaceOp(
	ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any,
) (any, error) {
	svc, err := d.ensureProjectsService(ctx)
	if err != nil {
		return nil, err
	}
	projID := firstNonEmptyStr(firstArgString(args, "project_id"), caller.ProjectID)
	var out any
	var cerr error
	switch op.Name {
	case "workspace.list":
		if snap, err := svc.Catalog(ctx, rpcv1.ProjectCatalogParams{}); err != nil {
			cerr = err
		} else {
			filtered := make([]rpcv1.Workspace, 0, len(snap.Workspaces))
			for _, ws := range snap.Workspaces {
				if projID == "" || ws.ProjectID == projID {
					filtered = append(filtered, ws)
				}
			}
			out = map[string]any{"workspaces": filtered}
		}
	case "workspace.create":
		out, cerr = svc.CreateWorkspace(ctx, rpcv1.WorkspaceCreateParams{
			ProjectID: projID, Mode: "new_worktree", Name: firstArgString(args, "name"),
			BranchOverride: firstArgString(args, "branch"), BaseRef: firstArgString(args, "base_branch"),
		})
	case "workspace.remove":
		out, cerr = d.removeWorkspaceSafely(ctx, svc, rpcv1.WorkspaceRemoveParams{
			WorkspaceID: firstArgString(args, "target_workspace_id", "workspace_id"), RemoveWorktree: true, Force: argBool(args, "force"),
		})
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported workspace op %q", op.Name))
	}
	if cerr != nil {
		return nil, mapProjectsError(cerr)
	}
	return out, nil
}

func (d *Daemon) dispatchChatOp(ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any) (any, error) {
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	var out any
	var cerr error
	switch op.Name {
	case "chat.list":
		wsDir := d.lookupWorkspacePath(ctx, firstNonEmptyStr(firstArgString(args, "workspace_id"), caller.WorkspaceID))
		if sessions, err := svc.ListSessions(ctx, chat.ListSessionsRequest{WorkspaceDir: wsDir}); err != nil {
			cerr = err
		} else {
			out = map[string]any{"sessions": sessions}
		}
	case "chat.send":
		out, cerr = svc.Send(ctx, chat.SendRequest{
			SessionID: firstArgString(args, "target_session_id", "session_id"),
			MessageID: firstArgString(args, "message_id"),
			Text:      firstArgString(args, "message", "text"),
		})
	case "chat.read":
		out, cerr = svc.HistoryPage(ctx, chat.HistoryPageRequest{SessionID: firstArgString(args, "session_id"), Limit: argInt(args, "limit")})
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported chat op %q", op.Name))
	}
	if cerr != nil {
		return nil, mapChatError(cerr)
	}
	return out, nil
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
		return map[string]any{"approvals": d.policy.PendingApprovals(), "prompts": prompts}, nil
	case "approval.resolve":
		id := firstArgString(args, "approval_id", "request_id", "prompt_id")
		dec := strings.ToLower(firstArgString(args, "decision"))
		feedback := firstArgString(args, "feedback")
		if id == "" || dec == "" {
			return nil, invalidParamsErr(errors.New("approval_id and decision are required"))
		}
		if _, exists := d.policy.GetApproval(id); exists {
			if dec == "reject" || dec == "deny" {
				if err := d.policy.Deny(id, "operator", feedback); err != nil {
					return nil, mapPolicyError(err)
				}
				return map[string]any{"status": "denied", "approval_id": id}, nil
			}
			grant, err := d.policy.Approve(id, policy.ApproveOptions{ApprovedBy: "operator", SingleUse: dec == "allow_once", Note: feedback})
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
		res, rerr := svc.ResolvePrompt(ctx, chat.PromptResolveRequest{PromptID: id, Decision: promptDec, Scope: scope, Feedback: feedback})
		if rerr != nil {
			return nil, mapChatError(rerr)
		}
		return res, nil
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported approval op %q", op.Name))
	}
}

func (d *Daemon) dispatchBotOrchOp(ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	mutID, runID := firstArgString(args, "client_mutation_id"), firstArgString(args, "run_id")
	botID := firstNonEmptyStr(firstArgString(args, "bot_id"), caller.BotID)
	var out any
	var cerr error
	switch op.Name {
	case "bot.orchestration.run_create":
		out, cerr = svc.RunCreate(ctx, botsservice.OrchRunCreateRequest{
			BotID: botID, Objective: firstArgString(args, "goal", "objective"),
			CoordinatorSessionID: caller.SessionID, RequestID: mutID,
		})
	case "bot.orchestration.worker_start":
		if botID == "" && runID != "" {
			botID = d.querySingleString(ctx, `SELECT bot_id FROM bot_orchestration_runs WHERE id = ? LIMIT 1`, runID)
		}
		out, cerr = svc.WorkerStart(ctx, botsservice.OrchWorkerStartRequest{
			RunID: runID, BotID: botID,
			Agent: firstNonEmptyStr(firstArgString(args, "agent"), "codex"), Spec: firstArgString(args, "prompt", "spec"), RequestID: mutID,
		})
	case "bot.orchestration.worker_list":
		var list []control.WorkerDispatch
		list, cerr = svc.WorkerList(ctx, botsservice.OrchWorkerListRequest{RunID: runID, BotID: botID})
		out = map[string]any{"workers": list}
	case "bot.orchestration.worker_read":
		out, cerr = svc.WorkerRead(ctx, botsservice.OrchWorkerReadRequest{
			DispatchID: firstArgString(args, "worker_id", "dispatch_id"), Limit: argInt(args, "limit"),
		})
	case "bot.orchestration.send":
		rawTo := firstArgString(args, "worker_id", "target_session_id", "to_handle")
		to := rawTo
		targetSessionID := ""
		if to != "" {
			runID, to, targetSessionID = d.lookupWorkerRunAndHandle(ctx, runID, to)
		}
		from := firstNonEmptyStr(caller.WorkerID, caller.SessionID, "coordinator")
		if to != "" && (to == from ||
			(caller.SessionID != "" && (to == caller.SessionID || rawTo == caller.SessionID ||
				targetSessionID == caller.SessionID)) ||
			(caller.WorkerID != "" && (to == caller.WorkerID || rawTo == caller.WorkerID ||
				strings.TrimPrefix(to, control.DispatchHandlePrefix) == strings.TrimPrefix(caller.WorkerID, control.DispatchHandlePrefix)))) {
			return nil, capDeniedErr("cannot send bot.orchestration.send to caller's own session or worker")
		}
		out, cerr = svc.OrchSend(ctx, botsservice.OrchSendRequest{
			RunID: runID, FromHandle: from, ToHandle: to,
			Subject: firstNonEmptyStr(firstArgString(args, "subject"), "message"), Body: firstArgString(args, "message", "body"), RequestID: mutID,
		})
	case "bot.orchestration.check":
		out, cerr = svc.OrchCheck(ctx, botsservice.OrchCheckRequest{RunID: runID, RequestID: mutID}, nil)
	case "bot.orchestration.inbox":
		var msgs []control.Message
		msgs, cerr = svc.OrchInbox(ctx, botsservice.OrchInboxRequest{RunID: runID, Limit: argInt(args, "limit")})
		out = map[string]any{"messages": msgs}
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported orchestration op %q", op.Name))
	}
	if cerr != nil {
		return nil, mapBotsError(cerr)
	}
	return out, nil
}

func (d *Daemon) dispatchSurfaceOp(
	ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any,
) (any, error) {
	if !op.ReadOnly {
		if err := d.requireBotsActive(); err != nil {
			return nil, err
		}
	}
	params := maps.Clone(args)
	if params == nil {
		params = map[string]any{}
	}
	if caller.Preset == controlspec.PresetBot && caller.BotID != "" {
		if explicit := firstArgString(params, "bot_id", "botId"); explicit != "" && explicit != caller.BotID {
			resolvedID, _, err := d.resolveOwnedBotHome(ctx, explicit, false)
			if err != nil || resolvedID != caller.BotID {
				return nil, capDeniedErr("bot caller cannot access another bot's surfaces")
			}
		}
		delete(params, "botId")
		params["bot_id"] = caller.BotID
	} else if caller.BotID != "" && firstArgString(params, "bot_id", "botId") == "" {
		params["bot_id"] = caller.BotID
	}
	if caller.SessionID != "" {
		if caller.Preset == controlspec.PresetBot || caller.Preset == controlspec.PresetOrchestrator {
			if explicit := firstArgString(params, "session_id", "sessionId"); explicit != "" && explicit != caller.SessionID {
				return nil, capDeniedErr("bot caller cannot access another session's surfaces")
			}
			delete(params, "sessionId")
			params["session_id"] = caller.SessionID
		} else if firstArgString(params, "session_id", "sessionId") == "" {
			params["session_id"] = caller.SessionID
		}
	}
	rpcMethod, ok := surfaceRPCMethodForOp(op.Name)
	if !ok {
		return nil, invalidParamsErr(fmt.Errorf("unsupported surface op %q", op.Name))
	}
	if out, handled, ferr := d.tryForwardToolsOrEdge(ctx, rpcMethod, params); handled {
		return out, ferr
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	switch op.Name {
	case "warehouse.list":
		return d.handleWarehouseList(ctx, raw)
	case "warehouse.get":
		return d.handleWarehouseGet(ctx, raw)
	case "warehouse.save":
		return d.handleWarehouseSave(ctx, raw)
	case "warehouse.delete":
		return d.handleWarehouseDelete(ctx, raw)
	case "canvas.list":
		return d.handleCanvasList(ctx, raw)
	case "canvas.get":
		return d.handleCanvasGet(ctx, raw)
	case "canvas.create":
		return d.handleCanvasCreate(ctx, raw)
	case "canvas.patch":
		return d.handleCanvasPatch(ctx, raw)
	case "canvas.undo":
		return d.handleCanvasUndo(ctx, raw)
	case "canvas.delete":
		return d.handleCanvasDelete(ctx, raw)
	case "board.list":
		return d.handleBoardList(ctx, raw)
	case "board.get":
		return d.handleBoardGet(ctx, raw)
	case "board.pin":
		return d.handleBoardPin(ctx, raw)
	case "board.patch":
		return d.handleBoardPatch(ctx, raw)
	case "board.unpin":
		return d.handleBoardUnpin(ctx, raw)
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported surface op %q", op.Name))
	}
}

func surfaceRPCMethodForOp(opName string) (string, bool) {
	switch opName {
	case "warehouse.list":
		return rpcv1.MethodWarehouseList, true
	case "warehouse.get":
		return rpcv1.MethodWarehouseGet, true
	case "warehouse.save":
		return rpcv1.MethodWarehouseSave, true
	case "warehouse.delete":
		return rpcv1.MethodWarehouseDelete, true
	case "canvas.list":
		return rpcv1.MethodCanvasList, true
	case "canvas.get":
		return rpcv1.MethodCanvasGet, true
	case "canvas.create":
		return rpcv1.MethodCanvasCreate, true
	case "canvas.patch":
		return rpcv1.MethodCanvasPatch, true
	case "canvas.undo":
		return rpcv1.MethodCanvasUndo, true
	case "canvas.delete":
		return rpcv1.MethodCanvasDelete, true
	case "board.list":
		return rpcv1.MethodBoardList, true
	case "board.get":
		return rpcv1.MethodBoardGet, true
	case "board.pin":
		return rpcv1.MethodBoardPin, true
	case "board.patch":
		return rpcv1.MethodBoardPatch, true
	case "board.unpin":
		return rpcv1.MethodBoardUnpin, true
	default:
		return "", false
	}
}

func shouldSkipExternalForward(ctx context.Context, targetRole, localRole string) bool {
	if localRole == RoleRuntime {
		return false
	}
	meta, proxied := controlProxyFromContext(ctx)
	if !proxied {
		return false
	}
	return targetRole == "edge" && (meta.proxiedBy == "edge" || meta.proxiedBy == "neowarp-edge")
}

func (d *Daemon) tryForwardToolsOrEdge(ctx context.Context, rpcMethod string, params map[string]any) (any, bool, error) {
	ep, roleName, ok := d.resolveToolsOrEdgeEndpoint()
	if !ok {
		if d.cfg.Role == RoleRuntime {
			return nil, true, rpcErr(rpcv1.CodePluginUnavailable, "no tools or edge endpoint available for "+rpcMethod)
		}
		return nil, false, nil
	}
	if shouldSkipExternalForward(ctx, roleName, d.cfg.Role) {
		return nil, false, nil
	}
	var remoteRes json.RawMessage
	err := d.callExternalIPC(ctx, ep, rpcMethod, params, &remoteRes)
	if err == nil {
		if len(remoteRes) == 0 {
			return map[string]any{"ok": true}, true, nil
		}
		return remoteRes, true, nil
	}
	var re *rpcv1.Error
	if errors.As(err, &re) {
		if re.Code == rpcv1.CodeMethodNotFound && d.cfg.Role != RoleRuntime {
			return nil, false, nil
		}
		return nil, true, re
	}
	if d.cfg.Role == RoleRuntime {
		return nil, true, rpcErr(rpcv1.CodePluginUnavailable, fmt.Sprintf("tools/edge forward failed: %v", err))
	}
	return nil, false, nil
}

func (d *Daemon) dispatchFeedControlOp(
	ctx context.Context, caller mcpserver.CallerIdentity, op controlspec.Operation, args map[string]any,
) (any, error) {
	if !op.ReadOnly {
		if err := d.requireBotsActive(); err != nil {
			return nil, err
		}
	}
	params := maps.Clone(args)
	if params == nil {
		params = map[string]any{}
	}
	if caller.BotID != "" && firstArgString(params, "bot_id", "botId") == "" {
		params["bot_id"] = caller.BotID
	}
	if caller.SessionID != "" && firstArgString(params, "session_id", "sessionId") == "" {
		params["session_id"] = caller.SessionID
	}
	if out, handled, ferr := d.tryForwardToolsOrEdge(ctx, op.Name, params); handled {
		return out, ferr
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	switch op.Name {
	case rpcv1.MethodFeedList:
		return d.handleFeedList(ctx, raw)
	case rpcv1.MethodFeedStatus:
		return d.handleFeedStatus(ctx, raw)
	case rpcv1.MethodFeedRead:
		return d.handleFeedRead(ctx, raw)
	case rpcv1.MethodFeedStart:
		return d.handleFeedStart(ctx, raw)
	case rpcv1.MethodFeedStop:
		return d.handleFeedStop(ctx, raw)
	case rpcv1.MethodFeedRestart:
		return d.handleFeedRestart(ctx, raw)
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported feed op %q", op.Name))
	}
}

func (d *Daemon) callDesktopRaw(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if d.server == nil || !d.server.HasDesktop() {
		return nil, rpcErr(rpcv1.CodePluginUnavailable, control.ErrRendererUnavailable.Error())
	}
	var res json.RawMessage
	if err := d.server.CallDesktop(ctx, method, params, &res); err != nil {
		if errors.Is(err, ipc.ErrNoDesktopRegistered) {
			return nil, rpcErr(rpcv1.CodePluginUnavailable, control.ErrRendererUnavailable.Error())
		}
		return nil, err
	}
	if len(res) == 0 {
		return json.RawMessage(`{"ok":true}`), nil
	}
	return res, nil
}

func (d *Daemon) currentLazyDB() *sql.DB {
	d.svcMu.Lock()
	db := d.lazyDB
	d.svcMu.Unlock()
	return db
}

func (d *Daemon) querySingleString(ctx context.Context, query, arg string) string {
	db := d.currentLazyDB()
	if db == nil || strings.TrimSpace(arg) == "" {
		return ""
	}
	var out string
	if db.QueryRowContext(ctx, query, arg).Scan(&out) != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (d *Daemon) lookupWorkspacePath(ctx context.Context, workspaceID string) string {
	return d.querySingleString(ctx, `SELECT path FROM workspaces WHERE id = ? LIMIT 1`, workspaceID)
}

func (d *Daemon) lookupWorkerRunAndHandle(ctx context.Context, explicitRunID, workerOrHandle string) (string, string, string) {
	db := d.currentLazyDB()
	trimmedRun := strings.TrimSpace(explicitRunID)
	trimmed := strings.TrimSpace(workerOrHandle)
	if db == nil || trimmed == "" {
		return trimmedRun, workerOrHandle, ""
	}
	lookupID := strings.TrimPrefix(trimmed, control.DispatchHandlePrefix)
	var runID, dispatchID, chatSessionID string
	var err error
	if trimmedRun != "" {
		err = db.QueryRowContext(
			ctx,
			`SELECT run_id, dispatch_id, COALESCE(chat_session_id, '')
			 FROM bot_worker_dispatches
			 WHERE run_id = ? AND (dispatch_id = ? OR chat_session_id = ?) LIMIT 1`,
			trimmedRun, lookupID, trimmed,
		).Scan(&runID, &dispatchID, &chatSessionID)
	} else {
		err = db.QueryRowContext(
			ctx,
			`SELECT run_id, dispatch_id, COALESCE(chat_session_id, '')
			 FROM bot_worker_dispatches
			 WHERE dispatch_id = ? OR chat_session_id = ? LIMIT 1`,
			lookupID, trimmed,
		).Scan(&runID, &dispatchID, &chatSessionID)
	}
	if err != nil {
		return trimmedRun, workerOrHandle, ""
	}
	handle := workerOrHandle
	if id := strings.TrimSpace(dispatchID); id != "" {
		handle = control.DispatchHandlePrefix + id
	}
	resolvedRun := strings.TrimSpace(runID)
	if trimmedRun != "" {
		resolvedRun = trimmedRun
	}
	return resolvedRun, handle, strings.TrimSpace(chatSessionID)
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

func parseControlInitiator(caller mcpserver.CallerIdentity) policy.InitiatorKind {
	if kind := policy.InitiatorKind(strings.TrimSpace(caller.Initiator)); kind.Valid() {
		return kind
	}
	if caller.Preset == controlspec.PresetBot || caller.Preset == controlspec.PresetOrchestrator {
		return policy.InitiatorHandoff
	}
	return policy.InitiatorEvent
}

func controlCallerKey(caller mcpserver.CallerIdentity) string {
	if s := strings.TrimSpace(caller.SessionID); s != "" {
		return "session:" + s
	}
	if s := strings.TrimSpace(caller.TokenID); s != "" {
		return "token:" + s
	}
	if s := strings.TrimSpace(caller.BotID); s != "" {
		return "bot:" + s
	}
	return "preset:" + string(caller.Preset)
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
	return int(argInt64(m, key))
}

func argInt64(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	default:
		return 0
	}
}

func timeNowUTCFormat() string { return chatjournal.FormatTime(time.Now().UTC()) }
