package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/groups"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/bots/importexport"
	"github.com/Rycen7822/NeoWarp/internal/bots/items"
	"github.com/Rycen7822/NeoWarp/internal/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
	botsservice "github.com/Rycen7822/NeoWarp/internal/bots/service"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/triggers"
	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func (d *Daemon) ensureBotsService(ctx context.Context) (*botsservice.Service, error) {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.botsSvc != nil {
		return d.botsSvc, nil
	}
	db, err := d.ensureLazyDBLocked(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := botsservice.New(ctx, botsservice.Options{
		DB:            db,
		DataDir:       d.cfg.DataDir,
		Policy:        d.policyEngine(),
		UIExecutor:    d.opts.UIExecutor,
		AutoApproveUI: d.opts.AutoApproveUI,
		RelayConfig:   d.opts.RelayConfig,
		IsSuspended:   d.botsSuspended.Load,
	})
	if err != nil {
		return nil, err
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

func workerActionHandler[R any](
	d *Daemon,
	fn func(*botsservice.Service, context.Context, botsservice.OrchWorkerActionRequest) (R, error),
) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params botsservice.OrchWorkerActionRequest
		if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
			return nil, invalidParamsErr(errors.New("dispatch_id is required"))
		}
		return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
			return fn(svc, ctx, params)
		})
	}
}

func (d *Daemon) registerBotsMethods() {
	d.registerActiveBot(rpcv1.MethodBotCreate, d.handleBotCreate)
	d.server.Register(rpcv1.MethodBotList, d.handleBotList)
	d.server.Register(rpcv1.MethodBotGet, d.handleBotGet)
	d.registerActiveBot(rpcv1.MethodBotUpdate, d.handleBotUpdate)
	d.registerActiveBot(rpcv1.MethodBotDelete, d.handleBotDelete)
	d.server.Register(rpcv1.MethodBotRuntimeSuspend, d.handleBotRuntimeSuspend)
	d.server.Register(rpcv1.MethodBotRuntimeKeepAlive, d.handleBotRuntimeKeepAlive)

	d.registerActiveBot(rpcv1.MethodBotItemAdd, d.handleBotItemAdd)
	d.server.Register(rpcv1.MethodBotItemList, d.handleBotItemList)
	d.server.Register(rpcv1.MethodBotItemShow, d.handleBotItemShow)
	d.registerActiveBot(rpcv1.MethodBotItemSet, d.handleBotItemSet)
	d.registerActiveBot(rpcv1.MethodBotItemSnooze, d.handleBotItemSnooze)
	d.registerActiveBot(rpcv1.MethodBotItemComment, d.handleBotItemComment)
	d.registerActiveBot(rpcv1.MethodBotItemDone, d.handleBotItemDone)
	d.registerActiveBot(rpcv1.MethodBotItemCancel, d.handleBotItemCancel)
	d.registerActiveBot(rpcv1.MethodBotItemLink, d.handleBotItemLink)

	d.registerActiveBot(rpcv1.MethodBotOrchRunCreate, d.handleBotOrchRunCreate)
	d.registerActiveBot(rpcv1.MethodBotOrchWorkerStart, d.handleBotOrchWorkerStart)
	d.server.Register(rpcv1.MethodBotOrchWorkerShow, d.handleBotOrchWorkerShow)
	d.server.Register(rpcv1.MethodBotOrchWorkerRead, d.handleBotOrchWorkerRead)
	d.server.Register(rpcv1.MethodBotOrchWorkerList, d.handleBotOrchWorkerList)
	d.server.Register(rpcv1.MethodBotOrchWorkerStop, workerActionHandler(d, (*botsservice.Service).WorkerStop))
	d.server.Register(rpcv1.MethodBotOrchWorkerAbandon, workerActionHandler(d, (*botsservice.Service).WorkerAbandon))
	d.server.Register(rpcv1.MethodBotOrchWorkerRelease, workerActionHandler(d, (*botsservice.Service).WorkerRelease))
	d.server.Register(rpcv1.MethodBotOrchWorkerKeepOpen, workerActionHandler(d, (*botsservice.Service).WorkerKeepOpen))
	d.server.Register(rpcv1.MethodBotOrchWorkerDone, d.handleBotOrchWorkerDone)
	d.registerActiveBot(rpcv1.MethodBotOrchSend, d.handleBotOrchSend)
	d.server.Register(rpcv1.MethodBotOrchCheck, d.handleBotOrchCheck)
	d.registerActiveBot(rpcv1.MethodBotOrchReply, d.handleBotOrchReply)
	d.server.Register(rpcv1.MethodBotOrchInbox, d.handleBotOrchInbox)
	d.registerActiveBot(rpcv1.MethodBotOrchGateCreate, d.handleBotOrchGateCreate)
	d.registerActiveBot(rpcv1.MethodBotOrchGateResolve, d.handleBotOrchGateResolve)
	d.server.Register(rpcv1.MethodBotOrchGateList, d.handleBotOrchGateList)
	d.registerActiveBot(rpcv1.MethodBotOrchApprove, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return d.dispatchWorkerApproval(ctx, raw, true)
	})
	d.registerActiveBot(rpcv1.MethodBotOrchDeny, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return d.dispatchWorkerApproval(ctx, raw, false)
	})

	d.registerActiveBot(rpcv1.MethodBotUIAction, d.handleBotUIAction)

	d.registerActiveBot(rpcv1.MethodBotGroupCreate, d.handleBotGroupCreate)
	d.server.Register(rpcv1.MethodBotGroupList, d.handleBotGroupList)
	d.registerActiveBot(rpcv1.MethodBotGroupSend, d.handleBotGroupSend)
	d.server.Register(rpcv1.MethodBotGroupStop, d.handleBotGroupStop)

	d.server.Register(rpcv1.MethodBotSkillProposalList, d.handleBotSkillProposalList)
	d.registerActiveBot(rpcv1.MethodBotSkillProposalApprove, d.handleBotSkillProposalApprove)
	d.registerActiveBot(rpcv1.MethodBotSkillProposalReject, d.handleBotSkillProposalReject)

	d.server.Register(rpcv1.MethodBotImportDetect, d.handleBotImportDetect)
	d.server.Register(rpcv1.MethodBotImportPlan, d.handleBotImportPlan)
	d.registerActiveBot(rpcv1.MethodBotImportExecute, d.handleBotImportExecute)
	d.server.Register(rpcv1.MethodBotExportPackage, d.handleBotExportPackage)
	d.registerActiveBot(rpcv1.MethodBotImportArchive, d.handleBotImportArchive)

	d.server.Register(rpcv1.MethodBotScheduleList, d.handleBotScheduleList)
	d.registerActiveBot(rpcv1.MethodBotScheduleSet, d.handleBotScheduleSet)
	d.registerActiveBot(rpcv1.MethodBotLookNow, d.handleBotLookNow)
	d.registerActiveBot(rpcv1.MethodBotTidyNow, d.handleBotTidyNow)
	d.server.Register(rpcv1.MethodBotChiefDigest, d.handleBotChiefDigest)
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
		d.svcMu.Lock()
		svc := d.botsSvc
		d.svcMu.Unlock()
		if svc != nil {
			revokedOwners, wasListening = svc.SuspendRuntime(ctx)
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
	if !params.KeepAlive && d.engine != nil && d.server != nil {
		d.engine.SetAttachedClients(d.server.AttachedClients())
	}
	return map[string]any{"keep_alive": params.KeepAlive}, nil
}

func (d *Daemon) handleBotCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotCreateParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.CreateBot(ctx, params)
	})
}

func (d *Daemon) handleBotList(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		list, err := svc.ListBots(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"bots": list, "suspended": d.botsSuspended.Load()}, nil
	})
}

func (d *Daemon) handleBotGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotIDParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.GetBot(ctx, params.BotID)
	})
}

func (d *Daemon) handleBotUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotUpdateParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.UpdateBot(ctx, params)
	})
}

func (d *Daemon) handleBotDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotDeleteParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		botID, err := svc.DeleteBot(ctx, params.BotID, params.RemoveFiles)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "bot_id": botID}, nil
	})
}

func (d *Daemon) handleBotItemAdd(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.ItemAddRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.AddItem(ctx, params)
	})
}

func (d *Daemon) handleBotItemList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.ItemListRequest
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		list, err := svc.ListItems(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": list}, nil
	})
}

func (d *Daemon) handleBotItemShow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotItemShowParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ShowItem(ctx, params.ItemUID)
	})
}

func (d *Daemon) handleBotItemSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.ItemSetRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.SetItem(ctx, params)
	})
}

func (d *Daemon) handleBotItemSnooze(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotItemSnoozeParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.SnoozeItem(ctx, params)
	})
}

func (d *Daemon) handleBotItemComment(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotItemCommentParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.CommentItem(ctx, params)
	})
}

func (d *Daemon) handleBotItemDone(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.ItemDoneRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.DoneItem(ctx, params)
	})
}

func (d *Daemon) handleBotItemCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.ItemCancelRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.CancelItem(ctx, params)
	})
}

func (d *Daemon) handleBotItemLink(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.ItemLinkRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		links, err := svc.LinkItem(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"links": links}, nil
	})
}

func (d *Daemon) handleBotOrchRunCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchRunCreateRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.RunCreate(ctx, params)
	})
}

func (d *Daemon) handleBotOrchWorkerStart(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchWorkerStartRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.WorkerStart(ctx, params)
	})
}

func (d *Daemon) handleBotOrchWorkerShow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID string `json:"dispatch_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.WorkerShow(ctx, params.DispatchID)
	})
}

func (d *Daemon) handleBotOrchWorkerRead(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchWorkerReadRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.WorkerRead(ctx, params)
	})
}

func (d *Daemon) handleBotOrchWorkerList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchWorkerListRequest
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		list, err := svc.WorkerList(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"workers": list}, nil
	})
}

func (d *Daemon) handleBotOrchWorkerDone(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchWorkerDoneRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.WorkerDone(ctx, params)
	})
}

func (d *Daemon) handleBotOrchSend(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchSendRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.OrchSend(ctx, params)
	})
}

func (d *Daemon) handleBotOrchCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchCheckRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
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

func (d *Daemon) handleBotOrchReply(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchReplyRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.OrchReply(ctx, params)
	})
}

func (d *Daemon) handleBotOrchInbox(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchInboxRequest
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		msgs, err := svc.OrchInbox(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"messages": msgs}, nil
	})
}

func (d *Daemon) handleBotOrchGateCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchGateCreateRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.GateCreate(ctx, params)
	})
}

func (d *Daemon) handleBotOrchGateResolve(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchGateResolveRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.GateResolve(ctx, params)
	})
}

func (d *Daemon) handleBotOrchGateList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.OrchGateListRequest
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		gates, err := svc.GateList(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"gates": gates}, nil
	})
}

func (d *Daemon) dispatchWorkerApproval(ctx context.Context, raw json.RawMessage, approve bool) (any, error) {
	var params botsservice.WorkerApprovalRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.DecideWorkerApproval(ctx, params, approve)
	})
}

func (d *Daemon) handleBotUIAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var req control.UIActionRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.DispatchUIAction(ctx, req)
	})
}

func (d *Daemon) handleBotGroupCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.GroupCreateRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.Name) == "" {
		return nil, invalidParamsErr(errors.New("name is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.CreateGroup(ctx, params)
	})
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

func (d *Daemon) handleBotGroupSend(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.GroupSendRequest
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.GroupID) == "" ||
		strings.TrimSpace(params.Body) == "" {
		return nil, invalidParamsErr(errors.New("group_id and body are required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.SendGroupMessage(ctx, params)
	})
}

func (d *Daemon) handleBotGroupStop(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.GroupStopRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.GroupID) == "" {
		return nil, invalidParamsErr(errors.New("group_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.StopGroup(ctx, params)
	})
}

func (d *Daemon) handleBotSkillProposalList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotSkillProposalListParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		list, err := svc.ListSkillProposals(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"proposals": list}, nil
	})
}

func (d *Daemon) handleBotSkillProposalApprove(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotSkillProposalIDParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ProposalID) == "" {
		return nil, invalidParamsErr(errors.New("proposal_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ApproveSkillProposal(ctx, params.ProposalID)
	})
}

func (d *Daemon) handleBotSkillProposalReject(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotSkillProposalIDParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ProposalID) == "" {
		return nil, invalidParamsErr(errors.New("proposal_id is required"))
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
	var params rpcv1.BotImportPlanParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.RootDir) == "" {
		return nil, invalidParamsErr(errors.New("root_dir is required"))
	}
	res, err := botsservice.PlanImport(params)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return res, nil
}

func (d *Daemon) handleBotImportExecute(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotImportExecuteParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.RootDir) == "" {
		return nil, invalidParamsErr(errors.New("root_dir is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ExecuteImport(ctx, params)
	})
}

func (d *Daemon) handleBotExportPackage(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotExportPackageParams
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.BotID) == "" ||
		strings.TrimSpace(params.OutputPath) == "" {
		return nil, invalidParamsErr(errors.New("bot_id and output_path are required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ExportPackage(ctx, params)
	})
}

func (d *Daemon) handleBotImportArchive(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotImportArchiveParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ArchivePath) == "" {
		return nil, invalidParamsErr(errors.New("archive_path is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.ImportArchive(ctx, params)
	})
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

func (d *Daemon) handleBotScheduleSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.ScheduleSetRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.TriggerID) == "" {
		return nil, invalidParamsErr(errors.New("trigger_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.SetSchedule(ctx, params)
	})
}

func (d *Daemon) handleBotLookNow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params botsservice.LookAroundRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.LookAround(ctx, params)
	})
}

func (d *Daemon) handleBotTidyNow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotTidyUpRunParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsservice.Service) (any, error) {
		return svc.TidyUp(ctx, params)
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

func mapBotsError(err error) error {
	switch {
	case errors.Is(err, bots.ErrBotNotFound),
		errors.Is(err, items.ErrNotFound),
		errors.Is(err, control.ErrRunNotFound),
		errors.Is(err, control.ErrMessageNotFound),
		errors.Is(err, control.ErrDeliveryNotFound),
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
		errors.Is(err, home.ErrHomeNotOwned):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	case errors.Is(err, control.ErrRendererUnavailable):
		return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: err.Error()}
	default:
		return mapPolicyError(err)
	}
}
