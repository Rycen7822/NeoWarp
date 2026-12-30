package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/groups"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/importexport"
	"github.com/Rycen7822/NeoWarp/core/bots/items"
	"github.com/Rycen7822/NeoWarp/core/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	botsservice "github.com/Rycen7822/NeoWarp/core/bots/service"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	"github.com/Rycen7822/NeoWarp/core/scheduler/triggers"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func (d *Daemon) ensureBotsService(ctx context.Context) (*botsservice.Service, error) {
	if d.cfg.Role == RoleTools {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: "neowarpd: bots service is unavailable in tools role",
		}
	}
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.botsSvc != nil {
		return d.botsSvc, nil
	}
	db, err := d.ensureLazyDBLocked(ctx)
	if err != nil {
		return nil, err
	}
	var readerDB *sql.DB
	if d.db != nil {
		readerDB, _ = d.db.ReaderDB()
	}
	svc, err := botsservice.New(ctx, botsservice.Options{
		DB:                  db,
		ReaderDB:            readerDB,
		DataDir:             d.cfg.DataDir,
		Policy:              d.policyEngine(),
		UIExecutor:          d.effectiveUIExecutor(),
		AutoApproveUI:       d.effectiveAutoApproveUI(),
		RelayConfig:         d.opts.RelayConfig,
		RelayOriginResolver: d.resolveBotToolsRelayOrigin,
		RelayProcessHandler: d.ensureBotPluginBridge().ServeProcessHTTP,
		IsSuspended:         d.botsSuspended.Load,
		TurnRunner:          d.runBotBackgroundTurn,
		ExtraSkillDirs:      d.resolveEnabledBotPluginSkillDirs,
		WSLRunningCheck:     daemonWSLChecker{}.IsDistroRunning,
	})
	if err != nil {
		return nil, err
	}
	if d.mcpSrv != nil {
		svc.Relay().SetADEHandler(d.mcpSrv)
	}
	d.botsSvc = svc
	return svc, nil
}

// GrantBotRelay lazily grants a loopback BotToolRelay bearer token for owner,
// refusing while the bots runtime is suspended.
func (d *Daemon) GrantBotRelay(
	ctx context.Context,
	owner string,
	folders relay.RelayFolders,
	opts relay.GrantOptions,
) (relay.GrantResult, error) {
	if err := d.requireBotsActive(); err != nil {
		return relay.GrantResult{}, err
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return relay.GrantResult{}, err
	}
	return svc.GrantRelay(owner, folders, opts)
}

func (d *Daemon) requireBotsActive() error {
	if d.botsSuspended.Load() {
		return &rpcv1.Error{
			Code:    rpcv1.CodePluginUnavailable,
			Message: "bots runtime is suspended",
		}
	}
	return nil
}

func (d *Daemon) registerActiveBot(method string, h ipc.HandlerFunc) {
	d.server.Register(method, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := d.requireBotsActive(); err != nil {
			return nil, err
		}
		return h(ctx, raw)
	})
}

func (d *Daemon) registerActiveBotNewWork(method string, h ipc.HandlerFunc) {
	d.server.Register(method, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := d.requireBotsActive(); err != nil {
			return nil, err
		}
		if err := d.guardHandoffNewWork(); err != nil {
			return nil, err
		}
		return h(ctx, raw)
	})
}

func (d *Daemon) withBotsService(ctx context.Context, fn func(*botsservice.Service) (any, error)) (any, error) {
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	res, err := fn(svc)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return res, nil
}

func (d *Daemon) registerBotsMethods() {
	withBots := d.withBotsService
	d.registerActiveBotNewWork(rpcv1.MethodBotCreate, d.handleBotCreate)
	d.server.Register(rpcv1.MethodBotList, d.handleBotList)
	d.server.Register(rpcv1.MethodBotGet, d.handleBotGet)
	d.registerActiveBotNewWork(rpcv1.MethodBotUpdate, d.handleBotUpdate)
	d.registerActiveBotNewWork(rpcv1.MethodBotDelete, d.handleBotDelete)
	d.server.Register(rpcv1.MethodBotEnvDiscover, d.handleBotEnvDiscover)
	d.registerActiveBotNewWork(rpcv1.MethodBotSessionCreate, d.handleBotSessionCreate)
	d.server.Register(rpcv1.MethodBotSessionList, d.handleBotSessionList)
	d.registerActiveBotNewWork(rpcv1.MethodBotSessionRename, rpcHandler(withBots, (*botsservice.Service).RenameSession))
	d.registerActiveBotNewWork(rpcv1.MethodBotSessionDelete, d.handleBotSessionDelete)
	d.server.Register(rpcv1.MethodBotRuntimeSuspend, d.handleBotRuntimeSuspend)
	d.server.Register(rpcv1.MethodBotRuntimeKeepAlive, d.handleBotRuntimeKeepAlive)

	d.registerActiveBot(rpcv1.MethodBotItemAdd, rpcHandler(withBots, (*botsservice.Service).AddItem))
	d.server.Register(rpcv1.MethodBotItemList, rpcOptWrapHandler(withBots, "items", (*botsservice.Service).ListItems))
	d.server.Register(rpcv1.MethodBotItemShow, d.handleBotItemShow)
	d.registerActiveBot(rpcv1.MethodBotItemSet, rpcHandler(withBots, (*botsservice.Service).SetItem))
	d.registerActiveBot(rpcv1.MethodBotItemSnooze, rpcHandler(withBots, (*botsservice.Service).SnoozeItem))
	d.registerActiveBot(rpcv1.MethodBotItemComment, rpcHandler(withBots, (*botsservice.Service).CommentItem))
	d.registerActiveBot(rpcv1.MethodBotItemDone, rpcHandler(withBots, (*botsservice.Service).DoneItem))
	d.registerActiveBot(rpcv1.MethodBotItemCancel, rpcHandler(withBots, (*botsservice.Service).CancelItem))
	d.registerActiveBot(rpcv1.MethodBotItemLink, d.handleBotItemLink)

	d.registerActiveBotNewWork(rpcv1.MethodBotOrchRunCreate, rpcHandler(withBots, (*botsservice.Service).RunCreate))
	d.registerActiveBotNewWork(rpcv1.MethodBotOrchWorkerStart, rpcHandler(withBots, (*botsservice.Service).WorkerStart))
	d.server.Register(rpcv1.MethodBotOrchWorkerShow, d.handleBotOrchWorkerShow)
	d.server.Register(rpcv1.MethodBotOrchWorkerRead, rpcHandler(withBots, (*botsservice.Service).WorkerRead))
	d.server.Register(rpcv1.MethodBotOrchWorkerList, rpcOptWrapHandler(withBots, "workers", (*botsservice.Service).WorkerList))
	d.server.Register(rpcv1.MethodBotOrchWorkerStop, rpcHandler(withBots, (*botsservice.Service).WorkerStop))
	d.server.Register(rpcv1.MethodBotOrchWorkerAbandon, rpcHandler(withBots, (*botsservice.Service).WorkerAbandon))
	d.server.Register(rpcv1.MethodBotOrchWorkerRelease, rpcHandler(withBots, (*botsservice.Service).WorkerRelease))
	d.server.Register(rpcv1.MethodBotOrchWorkerKeepOpen, rpcHandler(withBots, (*botsservice.Service).WorkerKeepOpen))
	d.server.Register(rpcv1.MethodBotOrchWorkerDone, rpcHandler(withBots, (*botsservice.Service).WorkerDone))
	d.registerActiveBot(rpcv1.MethodBotOrchSend, rpcHandler(withBots, (*botsservice.Service).OrchSend))
	d.server.Register(rpcv1.MethodBotOrchCheck, d.handleBotOrchCheck)
	d.registerActiveBot(rpcv1.MethodBotOrchReply, rpcHandler(withBots, (*botsservice.Service).OrchReply))
	d.server.Register(rpcv1.MethodBotOrchInbox, rpcOptWrapHandler(withBots, "messages", (*botsservice.Service).OrchInbox))
	d.registerActiveBot(rpcv1.MethodBotOrchGateCreate, rpcHandler(withBots, (*botsservice.Service).GateCreate))
	d.registerActiveBot(rpcv1.MethodBotOrchGateResolve, rpcHandler(withBots, (*botsservice.Service).GateResolve))
	d.server.Register(rpcv1.MethodBotOrchGateList, rpcOptWrapHandler(withBots, "gates", (*botsservice.Service).GateList))
	d.registerActiveBot(rpcv1.MethodBotOrchApprove, d.workerApprovalHandler(true))
	d.registerActiveBot(rpcv1.MethodBotOrchDeny, d.workerApprovalHandler(false))

	d.registerActiveBot(rpcv1.MethodBotUIAction, rpcHandler(withBots, (*botsservice.Service).DispatchUIAction))

	d.registerActiveBotNewWork(rpcv1.MethodBotGroupCreate, rpcHandler(withBots, (*botsservice.Service).CreateGroup))
	d.server.Register(rpcv1.MethodBotGroupList, d.handleBotGroupList)
	d.registerActiveBotNewWork(rpcv1.MethodBotGroupSend, rpcHandler(withBots, (*botsservice.Service).SendGroupMessage))
	d.server.Register(rpcv1.MethodBotGroupStop, rpcHandler(withBots, (*botsservice.Service).StopGroup))

	d.server.Register(
		rpcv1.MethodBotSkillProposalList,
		rpcOptWrapHandler(withBots, "proposals", (*botsservice.Service).ListSkillProposals),
	)
	d.registerActiveBot(rpcv1.MethodBotSkillProposalApprove, d.handleBotSkillProposalApprove)
	d.registerActiveBot(rpcv1.MethodBotSkillProposalReject, d.handleBotSkillProposalReject)

	d.server.Register(rpcv1.MethodBotImportDetect, d.handleBotImportDetect)
	d.server.Register(rpcv1.MethodBotImportPlan, d.handleBotImportPlan)
	d.registerActiveBotNewWork(rpcv1.MethodBotImportExecute, rpcHandler(withBots, (*botsservice.Service).ExecuteImport))
	d.server.Register(rpcv1.MethodBotExportPackage, rpcHandler(withBots, (*botsservice.Service).ExportPackage))
	d.registerActiveBotNewWork(rpcv1.MethodBotImportArchive, rpcHandler(withBots, (*botsservice.Service).ImportArchive))

	d.server.Register(rpcv1.MethodBotScheduleList, d.handleBotScheduleList)
	d.registerActiveBotNewWork(rpcv1.MethodBotScheduleSet, rpcHandler(withBots, (*botsservice.Service).SetSchedule))
	d.registerActiveBotNewWork(rpcv1.MethodBotScheduleRun, d.handleBotScheduleRun)
	d.server.Register(rpcv1.MethodBotSuggestList, d.handleBotSuggestList)
	d.registerActiveBotNewWork(rpcv1.MethodBotSuggestAdd, rpcHandler(withBots, (*botsservice.Service).AddSuggestion))
	d.registerActiveBotNewWork(rpcv1.MethodBotSuggestStart, rpcHandler(withBots, (*botsservice.Service).StartSuggestion))
	d.registerActiveBotNewWork(rpcv1.MethodBotSuggestDismiss, d.handleBotSuggestDismiss)
	d.server.Register(rpcv1.MethodBotToolsList, d.handleBotToolsList)
	d.registerActiveBotNewWork(rpcv1.MethodBotToolsUpsert, d.handleBotToolsUpsert)
	d.registerActiveBotNewWork(rpcv1.MethodBotToolsDelete, d.handleBotToolsDelete)
	d.registerActiveBotNewWork(rpcv1.MethodBotToolsOAuthStart, rpcHandler(withBots, (*botsservice.Service).StartToolOAuth))
	d.server.Register(rpcv1.MethodBotSkillsList, d.handleBotSkillsList)
	d.server.Register(rpcv1.MethodBotMemoryList, d.handleBotMemoryList)
	d.registerActiveBot(rpcv1.MethodBotMemoryUndo, rpcHandler(withBots, (*botsservice.Service).UndoMemory))
	d.registerActiveBotNewWork(rpcv1.MethodBotLookNow, rpcHandler(withBots, (*botsservice.Service).LookAround))
	d.registerActiveBotNewWork(rpcv1.MethodBotTidyNow, rpcHandler(withBots, (*botsservice.Service).TidyUp))
	d.server.Register(rpcv1.MethodBotChiefDigest, d.handleBotChiefDigest)
	d.registerBotUIStatefulMethods()
}

func (d *Daemon) handleBotRuntimeSuspend(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotRuntimeSuspendParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	suspend := true
	if params.Suspended != nil {
		suspend = *params.Suspended
	}
	d.botsSuspended.Store(suspend)
	revokedOwners := 0
	wasListening := false
	if suspend {
		d.controlMu.Lock()
		pluginOn, _ := d.mcpSrv.Policy()
		d.svcMu.Lock()
		svc := d.botsSvc
		d.svcMu.Unlock()
		if svc != nil {
			if pluginOn {
				revokedOwners, wasListening = svc.SuspendRuntimeKeepListener(ctx)
			} else {
				revokedOwners, wasListening = svc.SuspendRuntime(ctx)
			}
		}
		d.controlMu.Unlock()
	} else {
		d.svcMu.Lock()
		svc := d.botsSvc
		d.svcMu.Unlock()
		if svc != nil && !d.isHandoffDraining() {
			_ = svc.ResumeSchedules(ctx)
		}
	}
	return map[string]any{
		"suspended":           suspend,
		"revoked_owners":      revokedOwners,
		"relay_was_listening": wasListening,
	}, nil
}

func (d *Daemon) handleBotRuntimeKeepAlive(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotRuntimeKeepAliveParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	d.keepAlive.Store(params.KeepAlive)
	if d.server != nil {
		d.attachedClients.Store(int64(d.server.AttachedClients()))
	}
	d.refreshIdleTimer()
	return map[string]any{"keep_alive": params.KeepAlive}, nil
}

func botRecordFromBot(svc *botsservice.Service, b bots.Bot, needs, running int) rpcv1.BotRecord {
	return rpcv1.BotRecord{
		ID:                   b.ID,
		Slug:                 b.Slug,
		Name:                 b.Name,
		Agent:                b.Agent,
		Model:                b.Model,
		Effort:               b.Effort,
		PermissionMode:       b.PermissionMode,
		Folder:               b.Folder,
		EnvID:                b.EnvID,
		WorkingDir:           b.WorkingDir,
		RuntimeEnv:           b.RuntimeEnv,
		AllowWorkerApprovals: b.AllowWorkerApprovals,
		CLIHomeOverrides:     b.CLIHomeOverrides,
		AGUIHasAuthToken:     svc != nil && svc.AGUIHasAuthToken(b),
		Paused:               b.Paused,
		LookAroundEnabled:    b.LookAroundEnabled,
		TidyUpEnabled:        b.TidyUpEnabled,
		SkillLearningEnabled: b.SkillLearningEnabled,
		TemplateID:           b.TemplateID,
		NeedsYouCount:        needs,
		RunningCount:         running,
	}
}

func (d *Daemon) handleBotCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotCreateParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		b, err := svc.CreateBot(ctx, params)
		if err != nil {
			return nil, err
		}
		return botRecordFromBot(svc, b, 0, 0), nil
	})
}

func (d *Daemon) handleBotUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotUpdateParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		prev, _ := svc.GetBot(ctx, params.BotID)
		b, err := svc.UpdateBot(ctx, params)
		if err != nil {
			return nil, err
		}
		if prev.ID != "" && (prev.EnvID != b.EnvID || prev.WorkingDir != b.WorkingDir || prev.RuntimeEnv != b.RuntimeEnv) {
			if sessions, lerr := svc.ListSessions(ctx, rpcv1.BotSessionListParams{BotID: b.ID}); lerr == nil {
				d.svcMu.Lock()
				chatSvc := d.chatSvc
				d.svcMu.Unlock()
				if chatSvc != nil {
					for _, sess := range sessions {
						chatSvc.ResetLiveSession(sess.SessionID)
					}
				}
			}
		}
		return botRecordFromBot(svc, b, 0, 0), nil
	})
}

func (d *Daemon) handleBotEnvDiscover(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotEnvDiscoverParams](raw)
	if err != nil {
		return nil, err
	}
	envID, err := bots.NormalizeEnvID(params.EnvID)
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	workingDir, err := bots.NormalizeWorkingDir(envID, params.WorkingDir)
	if err != nil {
		workingDir = ""
	}
	found := bots.DiscoverRuntimeEnvs(envID, workingDir, bots.RuntimeEnvDiscoveryOptions{})
	opts := make([]rpcv1.BotRuntimeEnvOption, 0, len(found))
	for _, item := range found {
		opts = append(opts, rpcv1.BotRuntimeEnvOption{
			Spec:   item.Spec,
			Kind:   item.Kind,
			Label:  item.Label,
			Detail: item.Detail,
		})
	}
	return rpcv1.BotEnvDiscoverResult{
		EnvID:       envID,
		WorkingDir:  workingDir,
		RuntimeEnvs: opts,
	}, nil
}

func (d *Daemon) handleBotList(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		list, err := svc.ListBots(ctx)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		stats := d.collectBotActivityStats(ctx)
		records := make([]rpcv1.BotRecord, 0, len(list))
		for _, b := range list {
			rec := botRecordFromBot(svc, b, 0, 0)
			applyBotActivityStats(&rec, b, stats, now)
			records = append(records, rec)
		}
		return map[string]any{"bots": records, "suspended": d.botsSuspended.Load()}, nil
	})
}

func (d *Daemon) handleBotSessionList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID                string `json:"bot_id,omitempty"`
		RunningOnly          bool   `json:"running_only,omitempty"`
		UpdatedWithinSeconds int64  `json:"updated_within_seconds,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	sessions, err := d.listEnrichedBotSessions(
		ctx, time.Now().UTC(), params.BotID, params.RunningOnly, params.UpdatedWithinSeconds, false,
	)
	if err != nil {
		return nil, err
	}
	return map[string]any{"sessions": sessions}, nil
}

func (d *Daemon) runBotBackgroundTurn(ctx context.Context, req botsservice.BotTurnRequest) (botsservice.BotTurnResult, error) {
	chatSvc, err := d.ensureChatService(ctx)
	if err != nil {
		return botsservice.BotTurnResult{}, err
	}
	sessID := req.SessionID
	if _, gerr := chatSvc.GetSession(ctx, sessID); gerr != nil {
		wsDir := bots.EffectiveBotWorkingDir(req.Bot.EnvID, req.Bot.WorkingDir, req.Bot.ID, req.Bot.Folder)
		if _, isWSL := bots.ParseWSLDistro(req.Bot.EnvID); isWSL && strings.TrimSpace(req.Bot.WorkingDir) == "" && wsDir != "" {
			bots.EnsureWSLBotWorkingDir(req.Bot.EnvID, wsDir, bots.RuntimeEnvDiscoveryOptions{})
		}
		if wsDir == "" {
			if _, isWSL := bots.ParseWSLDistro(req.Bot.EnvID); isWSL {
				wsDir = "."
			} else {
				wsDir = d.cfg.DataDir
			}
		}
		agent := req.Bot.Agent
		if agent == "" {
			agent = "codex"
		}
		_, cerr := chatSvc.CreateSession(ctx, chat.CreateSessionRequest{
			ID:           sessID,
			EnvID:        req.Bot.EnvID,
			WorkspaceDir: wsDir,
			ProviderKind: agent,
			Title:        req.Title,
		})
		if cerr != nil {
			return botsservice.BotTurnResult{}, cerr
		}
	}
	perm := delivery.PermissionMode(req.Bot.PermissionMode)
	if req.ReadOnly {
		perm = delivery.PermissionAsk
	}
	pushStreams := d.attachChannelBotTurnPush(ctx, chatSvc, req.Bot, sessID, req.Title, req.Kind)
	_, err = chatSvc.Send(ctx, chat.SendRequest{
		SessionID:           sessID,
		Text:                req.Prompt,
		TargetAgent:         req.Bot.Agent,
		Model:               req.Bot.Model,
		Effort:              req.Bot.Effort,
		RequestedPermission: perm,
	})
	if err != nil {
		for _, ps := range pushStreams {
			ps.Abort(err.Error())
		}
		return botsservice.BotTurnResult{SessionID: sessID}, err
	}
	return botsservice.BotTurnResult{SessionID: sessID}, nil
}

func (d *Daemon) handleBotGet(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotIDParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		b, err := svc.GetBot(ctx, params.BotID)
		if err != nil {
			return nil, err
		}
		return botRecordFromBot(svc, b, 0, 0), nil
	})
}

func (d *Daemon) handleBotDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotDeleteParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		sessions, _ := svc.ListSessions(ctx, rpcv1.BotSessionListParams{BotID: params.BotID})
		botID, err := svc.DeleteBot(ctx, params.BotID, params.RemoveFiles)
		if err != nil {
			return nil, err
		}
		for _, sess := range sessions {
			d.closeBotSessionRuntime(ctx, sess.SessionID)
		}
		d.clearBotSecrets(botID)
		return map[string]any{"ok": true, "bot_id": botID}, nil
	})
}

func (d *Daemon) publishBotSessionChanged(botID, sessionID, chatID string) {
	if d == nil || d.server == nil {
		return
	}
	_, _ = d.server.PublishEvent("chat", "bot.session.changed", map[string]any{
		"bot_id":     strings.TrimSpace(botID),
		"session_id": strings.TrimSpace(sessionID),
		"chat_id":    strings.TrimSpace(chatID),
	})
}

func (d *Daemon) handleBotSessionCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotSessionCreateParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		rec, err := svc.CreateSession(ctx, params)
		if err != nil {
			return nil, err
		}
		d.reopenBotSessionRuntime(rec.SessionID)
		d.publishBotSessionChanged(rec.BotID, rec.SessionID, rec.ChatID)
		return rec, nil
	})
}

func (d *Daemon) handleBotSessionDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotSessionDeleteParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		sessionID, err := svc.DeleteSession(ctx, params)
		if err != nil {
			return nil, err
		}
		d.closeBotSessionRuntime(ctx, sessionID)
		d.publishBotSessionChanged(params.BotID, sessionID, params.ChatID)
		return map[string]any{"ok": true, "session_id": sessionID}, nil
	})
}

func (d *Daemon) reopenBotSessionRuntime(sessionID string) {
	if sessionID == "" {
		return
	}
	d.svcMu.Lock()
	chatSvc := d.chatSvc
	d.svcMu.Unlock()
	if chatSvc != nil {
		chatSvc.ReopenSessionRuntime(sessionID)
	}
}

func (d *Daemon) closeBotSessionRuntime(ctx context.Context, sessionID string) {
	if sessionID == "" {
		return
	}
	d.svcMu.Lock()
	chatSvc := d.chatSvc
	d.svcMu.Unlock()
	if chatSvc != nil {
		_ = chatSvc.CloseSession(ctx, sessionID)
	}
	if d.mcpSrv != nil {
		d.mcpSrv.RevokeSession(sessionID)
	}
	d.revokeExternalEdgeSession(sessionID)
	d.releaseSessionFeeds(sessionID)
	d.clearBotSessionSecrets(sessionID)
}

func (d *Daemon) handleBotItemShow(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotItemShowParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ShowItem(ctx, params.ItemUID)
	})
}

func (d *Daemon) handleBotItemLink(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[botsservice.ItemLinkRequest](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		links, err := svc.LinkItem(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"links": links}, nil
	})
}

func (d *Daemon) handleBotOrchWorkerShow(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[struct {
		DispatchID string `json:"dispatch_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.WorkerShow(ctx, params.DispatchID)
	})
}

func (d *Daemon) handleBotOrchCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[botsservice.OrchCheckRequest](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		var onKeepalive func(control.KeepaliveEvent)
		if params.Wait && d.server != nil {
			topic := "orch-keepalive:" + newDaemonID("chk")
			if d.server.SubscribeConn(ctx, topic) == nil {
				defer func() { _ = d.server.UnsubscribeConn(ctx, topic) }()
				onKeepalive = func(ev control.KeepaliveEvent) {
					_ = d.server.NotifyTopic(topic, rpcv1.MethodBotOrchKeepalive, ev)
				}
			}
		}
		return svc.OrchCheck(ctx, params, onKeepalive)
	})
}

func (d *Daemon) workerApprovalHandler(approve bool) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		params, err := decodeParams[botsservice.WorkerApprovalRequest](raw)
		if err != nil {
			return nil, err
		}
		return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
			return svc.DecideWorkerApproval(ctx, params, approve)
		})
	}
}

func (d *Daemon) handleBotGroupList(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		list, err := svc.ListGroups(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"groups": list}, nil
	})
}

func (d *Daemon) handleBotSkillProposalApprove(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotSkillProposalIDParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ApproveSkillProposal(ctx, params.ProposalID)
	})
}

func (d *Daemon) handleBotSkillProposalReject(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotSkillProposalIDParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		updated, err := svc.RejectSkillProposal(ctx, params.ProposalID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"proposal": updated}, nil
	})
}

func (d *Daemon) handleBotImportDetect(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotImportDetectParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return botsservice.DetectImportSources(params), nil
}

func (d *Daemon) handleBotImportPlan(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotImportPlanParams](raw)
	if err != nil {
		return nil, err
	}
	res, err := botsservice.PlanImport(params)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return res, nil
}

func (d *Daemon) handleBotScheduleList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotScheduleListParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ListSchedules(ctx, params.BotID)
	})
}

func (d *Daemon) handleBotScheduleRun(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotScheduleRunParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.RunSchedule(ctx, params.TriggerID)
	})
}

func (d *Daemon) handleBotSuggestList(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotSuggestListParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ListSuggestions(ctx, params.BotID)
	})
}

func (d *Daemon) handleBotSuggestDismiss(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotSuggestIDParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		ok, err := svc.DismissSuggestion(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": ok}, nil
	})
}

func (d *Daemon) handleBotToolsList(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotToolsListParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ListTools(ctx, params.BotID)
	})
}

func (d *Daemon) handleBotToolsUpsert(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotToolUpsertParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		res, err := svc.UpsertTool(ctx, params)
		if err != nil {
			return nil, err
		}
		d.markBotSessionsMCPDirty(params.BotID)
		return res, nil
	})
}

func (d *Daemon) handleBotToolsDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotToolDeleteParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		ok, err := svc.DeleteTool(ctx, params)
		if err != nil {
			return nil, err
		}
		if ok {
			d.markBotSessionsMCPDirty(params.BotID)
		}
		return map[string]any{"ok": ok}, nil
	})
}

func (d *Daemon) handleBotSkillsList(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotSkillsListParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ListSkills(ctx, params.BotID)
	})
}

func (d *Daemon) handleBotMemoryList(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.BotMemoryListParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ListMemory(ctx, params.BotID)
	})
}

func (d *Daemon) handleBotChiefDigest(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		LookbackHours int `json:"lookback_hours,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ChiefDigest(ctx, params.LookbackHours)
	})
}

func newDaemonID(prefix string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(raw[:]))
}

func mapBotsError(err error) error {
	switch {
	case errors.Is(err, bots.ErrBotNotFound),
		errors.Is(err, items.ErrNotFound),
		errors.Is(err, control.ErrRunNotFound),
		errors.Is(err, control.ErrMessageNotFound),
		errors.Is(err, control.ErrDeliveryNotFound),
		errors.Is(err, botsservice.ErrSessionNotFound),
		errors.Is(err, botsservice.ErrNotFound),
		errors.Is(err, home.ErrHistoryNotFound),
		errors.Is(err, control.ErrWorkerNotFound),
		errors.Is(err, groups.ErrGroupNotFound),
		errors.Is(err, maintenance.ErrProposalNotFound),
		errors.Is(err, triggers.ErrTriggerNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, botsservice.ErrInvalidArgument),
		errors.Is(err, bots.ErrInvalidAgent),
		errors.Is(err, bots.ErrInvalidPermissionMode),
		errors.Is(err, bots.ErrUnknownTemplate),
		errors.Is(err, home.ErrInvalidSlug),
		errors.Is(err, items.ErrInvalidArgument),
		errors.Is(err, control.ErrInvalidArgument),
		errors.Is(err, groups.ErrInvalidGroup),
		errors.Is(err, groups.ErrAmbiguousMention),
		errors.Is(err, groups.ErrUnknownLeadingMention),
		errors.Is(err, groups.ErrReplyBotNotMember),
		errors.Is(err, maintenance.ErrInvalidSkillProposal),
		errors.Is(err, maintenance.ErrTidyUpInvalidOps),
		errors.Is(err, importexport.ErrImportFileTooLarge),
		errors.Is(err, importexport.ErrImportBinaryFile),
		errors.Is(err, importexport.ErrPackageInvalid),
		errors.Is(err, importexport.ErrPackageLimitExceeded),
		errors.Is(err, importexport.ErrPackageDigestMismatch),
		errors.Is(err, triggers.ErrRoutineCadenceTooShort),
		errors.Is(err, triggers.ErrInvalidOnceSpec),
		errors.Is(err, triggers.ErrInvalidWebhook),
		errors.Is(err, integrationsv1.ErrInvalidTriggerSpec):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, items.ErrVersionConflict),
		errors.Is(err, groups.ErrRevisionConflict):
		return &rpcv1.Error{Code: rpcv1.CodeStaleRevision, Message: err.Error()}
	case errors.Is(err, control.ErrDeliveryFenced):
		return &rpcv1.Error{Code: rpcv1.CodeStaleFence, Message: err.Error()}
	case errors.Is(err, botsservice.ErrWaitPoolExhausted),
		errors.Is(err, triggers.ErrRoutineLimitExceeded):
		return &rpcv1.Error{Code: rpcv1.CodeResourceExhausted, Message: err.Error()}
	case errors.Is(err, botsservice.ErrCapabilityDenied),
		errors.Is(err, control.ErrWorkerApprovalsDisabled),
		errors.Is(err, control.ErrWorkerNotOwnedByBot),
		errors.Is(err, control.ErrHumanApprovalRequired),
		errors.Is(err, control.ErrStandingRuleForbidden),
		errors.Is(err, control.ErrUIActionDenied),
		errors.Is(err, control.ErrUnattendedL3Blocked),
		errors.Is(err, maintenance.ErrSkillPermissionEscalation),
		errors.Is(err, maintenance.ErrSkillContainsSecret),
		errors.Is(err, importexport.ErrImportRefused),
		errors.Is(err, importexport.ErrImportSymlinkRefused),
		errors.Is(err, importexport.ErrExportBlockedBySecret),
		errors.Is(err, importexport.ErrPackagePathDisallowed),
		errors.Is(err, importexport.ErrPackageSymlinkRejected),
		errors.Is(err, integrationsv1.ErrOSWakeOptInRequired),
		errors.Is(err, integrationsv1.ErrDefaultStartupDaemon),
		errors.Is(err, integrationsv1.ErrTriggerAuthRequired),
		errors.Is(err, integrationsv1.ErrTriggerCeilingForbidden),
		errors.Is(err, pathguard.ErrTraversal):
		return &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: err.Error()}
	case errors.Is(err, botsservice.ErrOperationConflict),
		errors.Is(err, bots.ErrBotSlugExists),
		errors.Is(err, items.ErrItemClosed),
		errors.Is(err, items.ErrCanceledByOwner),
		errors.Is(err, items.ErrForbiddenTransition),
		errors.Is(err, items.ErrOpenWorkBlocked),
		errors.Is(err, control.ErrGateAlreadyResolved),
		errors.Is(err, control.ErrWorkerNotImmediate),
		errors.Is(err, control.ErrWorkerAlreadySettled),
		errors.Is(err, control.ErrWorkerNotSettled),
		errors.Is(err, control.ErrReceiptPayloadMismatch),
		errors.Is(err, control.ErrReceiptInProgress),
		errors.Is(err, groups.ErrGroupExists),
		errors.Is(err, groups.ErrOperationConflict),
		errors.Is(err, maintenance.ErrProposalAlreadyDecided),
		errors.Is(err, maintenance.ErrTidyUpMemoryChanged),
		errors.Is(err, maintenance.ErrTidyUpAllSkipped),
		errors.Is(err, triggers.ErrTriggerDisabled),
		errors.Is(err, home.ErrHomeNotOwned),
		errors.Is(err, home.ErrHistoryNotUndoable):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	case errors.Is(err, control.ErrRendererUnavailable):
		return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: err.Error()}
	default:
		return mapPolicyError(err)
	}
}
