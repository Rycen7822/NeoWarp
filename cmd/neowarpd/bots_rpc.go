package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/groups"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/bots/importexport"
	"github.com/Rycen7822/NeoWarp/internal/bots/items"
	"github.com/Rycen7822/NeoWarp/internal/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/triggers"
	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	methodBotOrchKeepalive = rpcv1.MethodBotOrchKeepalive
	maxOrchCheckWaiters    = rpcv1.MaxConcurrentRequests / 2
	botScheduleTSFormat    = "2006-01-02T15:04:05.000000000Z"
)

type botScheduleEntry struct {
	TriggerID           string
	BotID               string
	Name                string
	Schedule            string
	Prompt              string
	Enabled             bool
	OptInConfirmed      bool
	ConfirmedBy         string
	ConsecutiveFailures int
	AutoDisabled        bool
	LastRunAt           time.Time
}

type botsService struct {
	db          *sql.DB
	manager     *bots.Manager
	items       *items.Store
	orch        *control.Orchestrator
	uiCtrl      *control.UIActionController
	relay       *relay.BotToolRelay
	groupsStore *groups.Store
	groupsRT    *groups.Runtime
	proposals   *maintenance.SkillProposalStore
	dispatcher  *triggers.Dispatcher
	chief       *maintenance.ChiefOfStaff
	power       *maintenance.BackgroundRunPower
	orchWaitSem chan struct{}

	relayMu     sync.Mutex
	relayOwners map[string]struct{}
	proposalMu  sync.Mutex
	dispOpMu    sync.Mutex
	schedMu     sync.Mutex
	dispCtx     context.Context
	dispCancel  context.CancelFunc
	schedules   map[string]*botScheduleEntry
}

type itemWorkerLinker struct {
	store *items.Store
}

func (l itemWorkerLinker) LinkWorker(ctx context.Context, itemUID, dispatchID string) error {
	_, err := l.store.Link(
		ctx,
		itemUID,
		[]items.LinkInput{{Kind: items.LinkKindWorker, Ref: dispatchID}},
		items.Actor{Kind: "system"},
	)
	return err
}

func (s *botsService) Close() {
	s.stopDispatcher(context.Background())
	s.revokeAndCloseRelay(context.Background())
}

func (s *botsService) stopDispatcher(ctx context.Context) {
	s.dispOpMu.Lock()
	defer s.dispOpMu.Unlock()
	s.stopDispatcherLocked(ctx)
}

func (s *botsService) stopDispatcherLocked(ctx context.Context) {
	s.schedMu.Lock()
	cancel := s.dispCancel
	s.dispCancel = nil
	s.dispCtx = nil
	s.schedMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.dispatcher != nil {
		_ = s.dispatcher.Stop(ctx)
	}
}

func (s *botsService) startDispatcherLocked(ctx context.Context) error {
	if s.dispatcher == nil {
		return nil
	}
	s.schedMu.Lock()
	if s.dispCancel == nil {
		dispCtx, cancel := context.WithCancel(context.Background())
		s.dispCtx = dispCtx
		s.dispCancel = cancel
	}
	s.schedMu.Unlock()
	return s.dispatcher.Start(ctx)
}

func (s *botsService) hasEnabledSchedulesLocked() bool {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	for _, entry := range s.schedules {
		if entry.Enabled {
			return true
		}
	}
	return false
}

func (s *botsService) revokeAndCloseRelay(ctx context.Context) (int, bool) {
	s.relayMu.Lock()
	owners := make([]string, 0, len(s.relayOwners)+1)
	for owner := range s.relayOwners {
		owners = append(owners, owner)
	}
	clear(s.relayOwners)
	s.relayMu.Unlock()

	if botList, err := s.manager.List(ctx); err == nil {
		seen := make(map[string]struct{}, len(owners))
		for _, o := range owners {
			seen[o] = struct{}{}
		}
		for _, b := range botList {
			if _, ok := seen[b.ID]; !ok {
				owners = append(owners, b.ID)
				seen[b.ID] = struct{}{}
			}
		}
	}

	wasListening := s.relay.Listening()
	for _, owner := range owners {
		s.relay.Revoke(owner)
		s.relay.RevokeHostMCP(owner)
	}
	s.relay.Revoke(relay.MCPHostListOwner)
	s.relay.RevokeHostMCP(relay.MCPHostListOwner)
	_ = s.relay.Close()
	return len(owners), wasListening
}

func (d *Daemon) ensureBotsService(ctx context.Context) (*botsService, error) {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.botsSvc != nil {
		return d.botsSvc, nil
	}
	db, err := d.ensureLazyDBLocked(ctx)
	if err != nil {
		return nil, err
	}
	mgr := bots.NewManager(db, filepath.Join(d.cfg.DataDir, "bots"), nil)
	itemStore := items.NewStore(db, nil)
	orch := control.NewOrchestrator(
		db,
		nil,
		control.WithPolicyEngine(d.runtime.Policy),
		control.WithItemLinker(itemWorkerLinker{store: itemStore}),
	)
	uiCtrl := control.NewUIActionController(control.UIActionConfig{
		AutoApproveUIActions: d.opts.AutoApproveUI,
		PolicyEngine:         d.runtime.Policy,
		Executor:             d.opts.UIExecutor,
		DB:                   db,
	})
	var rcfg relay.RelayConfig
	if d.opts.RelayConfig != nil {
		rcfg = *d.opts.RelayConfig
	}
	grpStore := groups.NewStore(db, filepath.Join(d.cfg.DataDir, "bot-groups"), nil)
	grpRT := groups.NewRuntime(grpStore, func(ctx context.Context, botIDs []string) ([]groups.BotRef, error) {
		out := make([]groups.BotRef, 0, len(botIDs))
		for _, id := range botIDs {
			b, gerr := mgr.Get(ctx, id)
			if gerr != nil {
				if errors.Is(gerr, bots.ErrBotNotFound) {
					out = append(out, groups.BotRef{ID: id, Name: id, Paused: true})
					continue
				}
				return nil, gerr
			}
			out = append(out, groups.BotRef{ID: b.ID, Name: b.Name, Paused: b.Paused})
		}
		return out, nil
	}, nil)
	svc := &botsService{
		db:          db,
		manager:     mgr,
		items:       itemStore,
		orch:        orch,
		uiCtrl:      uiCtrl,
		relay:       relay.NewBotToolRelay(rcfg),
		groupsStore: grpStore,
		groupsRT:    grpRT,
		proposals:   maintenance.NewSkillProposalStore(db, nil),
		chief:       maintenance.NewChiefOfStaff(db, d.policyEngine(), nil),
		power: &maintenance.BackgroundRunPower{
			Clock:        maintenance.NewAwakeClock(maintenance.AwakeClockSources{}),
			ReadFullWake: maintenance.ReadPlatformFullWake,
			HoldAwake:    maintenance.HoldIdleSleep,
		},
		orchWaitSem: make(chan struct{}, maxOrchCheckWaiters),
		relayOwners: make(map[string]struct{}),
		schedules:   make(map[string]*botScheduleEntry),
	}
	svc.dispatcher = triggers.NewDispatcher(triggers.WithHandler(func(_ context.Context, ev triggers.TriggerEvent) error {
		return d.onScheduledBotTrigger(svc, ev)
	}))
	svc.hydrateSchedules(ctx)
	d.botsSvc = svc
	return d.botsSvc, nil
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
	res, err := svc.relay.Grant(owner, folders, opts)
	if err != nil {
		return relay.GrantResult{}, err
	}
	svc.relayMu.Lock()
	svc.relayOwners[owner] = struct{}{}
	svc.relayMu.Unlock()
	return res, nil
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

func (d *Daemon) withBotsService(ctx context.Context, fn func(*botsService) (any, error)) (any, error) {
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
	fn func(*control.Orchestrator, context.Context, string, string, string) (R, error),
) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params struct {
			DispatchID        string `json:"dispatch_id"`
			CallerFingerprint string `json:"caller_fingerprint,omitempty"`
			RequestID         string `json:"request_id,omitempty"`
		}
		if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
			return nil, invalidParamsErr(errors.New("dispatch_id is required"))
		}
		return d.withBotsService(ctx, func(svc *botsService) (any, error) {
			return fn(svc.orch, ctx, params.DispatchID, params.CallerFingerprint, params.RequestID)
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
	d.server.Register(rpcv1.MethodBotOrchWorkerStop, workerActionHandler(d, (*control.Orchestrator).WorkerStop))
	d.server.Register(rpcv1.MethodBotOrchWorkerAbandon, workerActionHandler(d, (*control.Orchestrator).WorkerAbandon))
	d.server.Register(rpcv1.MethodBotOrchWorkerRelease, workerActionHandler(d, (*control.Orchestrator).WorkerRelease))
	d.server.Register(rpcv1.MethodBotOrchWorkerKeepOpen, workerActionHandler(d, (*control.Orchestrator).WorkerKeepOpen))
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
			svc.stopDispatcher(ctx)
			revokedOwners, wasListening = svc.revokeAndCloseRelay(ctx)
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
	skills, err := normalizeSelectedSkills(params.SelectedSkills)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		bot, err := svc.manager.Create(ctx, bots.CreateRequest{
			Slug:                 params.Slug,
			Name:                 params.Name,
			Agent:                params.Agent,
			Model:                params.Model,
			Effort:               params.Effort,
			PermissionMode:       params.PermissionMode,
			AllowWorkerApprovals: params.AllowWorkerApprovals,
			LookAroundEnabled:    params.LookAroundEnabled,
			TidyUpEnabled:        params.TidyUpEnabled,
			SkillLearningEnabled: params.SkillLearningEnabled,
			CLIHomeOverrides:     params.CLIHomeOverrides,
			TemplateID:           params.TemplateID,
			Soul:                 params.Soul,
		})
		if err != nil {
			return nil, err
		}
		if len(skills) > 0 {
			if err := installBotStarterSkills(bot.Folder, skills); err != nil {
				_ = svc.manager.Delete(ctx, bot.ID, true)
				return nil, err
			}
			if _, err := svc.manager.SyncSkills(ctx, bot.ID, ""); err != nil {
				_ = svc.manager.Delete(ctx, bot.ID, true)
				return nil, err
			}
		}
		return bot, nil
	})
}

func (d *Daemon) handleBotList(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		list, err := svc.manager.List(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"bots": nonNilSlice(list), "suspended": d.botsSuspended.Load()}, nil
	})
}

func (d *Daemon) handleBotGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotIDParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.manager.Get(ctx, params.BotID)
	})
}

func (d *Daemon) handleBotUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotUpdateParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.manager.Update(ctx, params.BotID, bots.UpdateRequest{
			Name:                 params.Name,
			Agent:                params.Agent,
			Model:                params.Model,
			Effort:               params.Effort,
			PermissionMode:       params.PermissionMode,
			AllowWorkerApprovals: params.AllowWorkerApprovals,
			CLIHomeOverrides:     params.CLIHomeOverrides,
			ReplaceCLIOverrides:  params.ReplaceCLIOverrides,
			Paused:               params.Paused,
			LookAroundEnabled:    params.LookAroundEnabled,
			TidyUpEnabled:        params.TidyUpEnabled,
			SkillLearningEnabled: params.SkillLearningEnabled,
		})
	})
}

func (d *Daemon) handleBotDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotDeleteParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		bot, err := svc.manager.Get(ctx, params.BotID)
		if err != nil {
			return nil, err
		}
		svc.relay.Revoke(bot.ID)
		svc.relay.RevokeHostMCP(bot.ID)
		svc.relayMu.Lock()
		delete(svc.relayOwners, bot.ID)
		svc.relayMu.Unlock()
		svc.removeBotSchedules(ctx, bot.ID)
		if err := svc.manager.Delete(ctx, bot.ID, params.RemoveFiles); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "bot_id": bot.ID}, nil
	})
}

func (d *Daemon) handleBotItemAdd(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID       string            `json:"bot_id"`
		Title       string            `json:"title"`
		Description string            `json:"description,omitempty"`
		DoneMeans   string            `json:"done_means,omitempty"`
		Status      string            `json:"status,omitempty"`
		Urgency     items.Urgency     `json:"urgency,omitempty"`
		Links       []items.LinkInput `json:"links,omitempty"`
		Actor       items.Actor       `json:"actor,omitempty"`
		QueueMail   bool              `json:"queue_mail,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.items.Add(ctx, items.AddRequest{
			BotID:       params.BotID,
			Title:       params.Title,
			Description: params.Description,
			DoneMeans:   params.DoneMeans,
			Status:      params.Status,
			Urgency:     params.Urgency,
			Links:       params.Links,
			Actor:       params.Actor,
			QueueMail:   params.QueueMail,
		})
	})
}

func (d *Daemon) handleBotItemList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID         string             `json:"bot_id,omitempty"`
		Statuses      []items.ItemStatus `json:"statuses,omitempty"`
		IncludeClosed bool               `json:"include_closed,omitempty"`
		LinkRef       string             `json:"link_ref,omitempty"`
		Limit         int                `json:"limit,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		list, err := svc.items.List(ctx, items.ListFilter{
			BotID:         params.BotID,
			Statuses:      params.Statuses,
			IncludeClosed: params.IncludeClosed,
			LinkRef:       params.LinkRef,
			Limit:         params.Limit,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": nonNilSlice(list)}, nil
	})
}

func (d *Daemon) handleBotItemShow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotItemShowParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		item, err := svc.items.Get(ctx, params.ItemUID)
		if err != nil {
			return nil, err
		}
		events, err := svc.items.ListEvents(ctx, item.UID, 0, 100)
		if err != nil {
			return nil, err
		}
		links, err := svc.items.ListLinks(ctx, item.UID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"item": item, "events": events, "links": links}, nil
	})
}

func (d *Daemon) handleBotItemSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ItemUID         string              `json:"item_uid"`
		ExpectedVersion int64               `json:"expected_version,omitempty"`
		Title           *string             `json:"title,omitempty"`
		Description     *string             `json:"description,omitempty"`
		DoneMeans       *string             `json:"done_means,omitempty"`
		Status          *string             `json:"status,omitempty"`
		Urgency         *items.Urgency      `json:"urgency,omitempty"`
		Comment         string              `json:"comment,omitempty"`
		Asks            []items.AskQuestion `json:"asks,omitempty"`
		Note            string              `json:"note,omitempty"`
		WaitWhy         string              `json:"wait_why,omitempty"`
		Reason          string              `json:"reason,omitempty"`
		Force           bool                `json:"force,omitempty"`
		ClearSnooze     bool                `json:"clear_snooze,omitempty"`
		Actor           items.Actor         `json:"actor,omitempty"`
		QueueMail       bool                `json:"queue_mail,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.items.Set(ctx, items.SetRequest{
			ItemUID:         params.ItemUID,
			ExpectedVersion: params.ExpectedVersion,
			Title:           params.Title,
			Description:     params.Description,
			DoneMeans:       params.DoneMeans,
			Status:          params.Status,
			Urgency:         params.Urgency,
			Comment:         params.Comment,
			Asks:            params.Asks,
			Note:            params.Note,
			WaitWhy:         params.WaitWhy,
			Reason:          params.Reason,
			Force:           params.Force,
			ClearSnooze:     params.ClearSnooze,
			Actor:           params.Actor,
			QueueMail:       params.QueueMail,
		})
	})
}

func toItemsActor(a rpcv1.BotActor) items.Actor {
	return items.Actor{Kind: a.Kind, ID: a.ID, SessionID: a.SessionID}
}

func (d *Daemon) handleBotItemSnooze(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotItemSnoozeParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	untilRaw := strings.TrimSpace(params.SnoozedUntil)
	if untilRaw == "" {
		return nil, invalidParamsErr(errors.New("snoozed_until is required"))
	}
	until, err := time.Parse(time.RFC3339Nano, untilRaw)
	if err != nil {
		return nil, invalidParamsErr(errors.New("snoozed_until must be an RFC3339 timestamp"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.items.Snooze(ctx, params.ItemUID, until.UTC(), params.ExpectedVersion, toItemsActor(params.Actor))
	})
}

func (d *Daemon) handleBotItemComment(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotItemCommentParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.items.Comment(ctx, items.CommentRequest{
			ItemUID:   params.ItemUID,
			Text:      params.Text,
			Why:       params.Why,
			Files:     params.Files,
			Actor:     toItemsActor(params.Actor),
			QueueMail: params.QueueMail,
		})
	})
}

func (d *Daemon) handleBotItemDone(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ItemUID         string      `json:"item_uid"`
		ExpectedVersion int64       `json:"expected_version,omitempty"`
		Note            string      `json:"note,omitempty"`
		Reason          string      `json:"reason,omitempty"`
		Force           bool        `json:"force,omitempty"`
		Actor           items.Actor `json:"actor,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.items.Done(ctx, params.ItemUID, params.ExpectedVersion, params.Note, params.Reason, params.Force, params.Actor)
	})
}

func (d *Daemon) handleBotItemCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ItemUID         string      `json:"item_uid"`
		ExpectedVersion int64       `json:"expected_version,omitempty"`
		Reason          string      `json:"reason"`
		Force           bool        `json:"force,omitempty"`
		Actor           items.Actor `json:"actor,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.items.Cancel(ctx, params.ItemUID, params.ExpectedVersion, params.Reason, params.Force, params.Actor)
	})
}

func (d *Daemon) handleBotItemLink(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ItemUID string            `json:"item_uid"`
		Links   []items.LinkInput `json:"links"`
		Actor   items.Actor       `json:"actor,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		links, err := svc.items.Link(ctx, params.ItemUID, params.Links, params.Actor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"links": links}, nil
	})
}

func (d *Daemon) handleBotOrchRunCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID                string `json:"bot_id"`
		Objective            string `json:"objective"`
		CoordinatorSessionID string `json:"coordinator_session_id,omitempty"`
		CallerFingerprint    string `json:"caller_fingerprint,omitempty"`
		RequestID            string `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.RunCreate(
			ctx, params.BotID, params.Objective, params.CoordinatorSessionID, params.CallerFingerprint, params.RequestID,
		)
	})
}

func (d *Daemon) handleBotOrchWorkerStart(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RunID             string         `json:"run_id,omitempty"`
		BotID             string         `json:"bot_id"`
		ItemUID           string         `json:"item_uid,omitempty"`
		ChatSessionID     string         `json:"chat_session_id,omitempty"`
		Agent             string         `json:"agent"`
		Spec              string         `json:"spec"`
		WorktreeID        string         `json:"worktree_id,omitempty"`
		CreateWorktree    bool           `json:"create_worktree,omitempty"`
		BaseBranch        string         `json:"base_branch,omitempty"`
		Branch            string         `json:"branch,omitempty"`
		KeepOpen          bool           `json:"keep_open,omitempty"`
		StartOptions      map[string]any `json:"start_options,omitempty"`
		CallerFingerprint string         `json:"caller_fingerprint,omitempty"`
		RequestID         string         `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.WorkerStart(ctx, control.WorkerStartRequest{
			RunID:             params.RunID,
			BotID:             params.BotID,
			ItemUID:           params.ItemUID,
			ChatSessionID:     params.ChatSessionID,
			Agent:             params.Agent,
			Spec:              params.Spec,
			WorktreeID:        params.WorktreeID,
			CreateWorktree:    params.CreateWorktree,
			BaseBranch:        params.BaseBranch,
			Branch:            params.Branch,
			KeepOpen:          params.KeepOpen,
			StartOptions:      params.StartOptions,
			CallerFingerprint: params.CallerFingerprint,
			RequestID:         params.RequestID,
		})
	})
}

func (d *Daemon) handleBotOrchWorkerShow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID string `json:"dispatch_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.WorkerShow(ctx, params.DispatchID)
	})
}

func (d *Daemon) handleBotOrchWorkerRead(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID string `json:"dispatch_id"`
		Source     string `json:"source,omitempty"`
		Cursor     int    `json:"cursor,omitempty"`
		Limit      int    `json:"limit,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.WorkerRead(ctx, control.WorkerReadRequest{
			DispatchID: params.DispatchID,
			Source:     params.Source,
			Cursor:     params.Cursor,
			Limit:      params.Limit,
		})
	})
}

func (d *Daemon) handleBotOrchWorkerList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID  string                `json:"bot_id,omitempty"`
		RunID  string                `json:"run_id,omitempty"`
		States []control.WorkerState `json:"states,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		list, err := svc.orch.WorkerList(ctx, control.WorkerListFilter{
			BotID:  params.BotID,
			RunID:  params.RunID,
			States: params.States,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"workers": list}, nil
	})
}

func (d *Daemon) handleBotOrchWorkerDone(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID        string              `json:"dispatch_id"`
		FromHandle        string              `json:"from_handle,omitempty"`
		Outcome           string              `json:"outcome"`
		Subject           string              `json:"subject,omitempty"`
		Body              string              `json:"body"`
		FilesModified     []string            `json:"files_modified,omitempty"`
		ReportPath        string              `json:"report_path,omitempty"`
		ArchiveKind       control.ArchiveKind `json:"archive_kind,omitempty"`
		ArchiveContent    string              `json:"archive_content,omitempty"`
		CallerFingerprint string              `json:"caller_fingerprint,omitempty"`
		RequestID         string              `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.SettleWorkerDone(ctx, control.WorkerDoneRequest{
			DispatchID:        params.DispatchID,
			FromHandle:        params.FromHandle,
			Outcome:           params.Outcome,
			Subject:           params.Subject,
			Body:              params.Body,
			FilesModified:     params.FilesModified,
			ReportPath:        params.ReportPath,
			ArchiveKind:       params.ArchiveKind,
			ArchiveContent:    params.ArchiveContent,
			CallerFingerprint: params.CallerFingerprint,
			RequestID:         params.RequestID,
		})
	})
}

func (d *Daemon) handleBotOrchSend(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RunID             string               `json:"run_id"`
		FromHandle        string               `json:"from_handle,omitempty"`
		ToHandle          string               `json:"to_handle"`
		Subject           string               `json:"subject"`
		Body              string               `json:"body,omitempty"`
		Type              string               `json:"type,omitempty"`
		Priority          string               `json:"priority,omitempty"`
		ThreadID          string               `json:"thread_id,omitempty"`
		Payload           map[string]any       `json:"payload,omitempty"`
		Delivery          control.DeliveryMode `json:"delivery,omitempty"`
		CallerFingerprint string               `json:"caller_fingerprint,omitempty"`
		RequestID         string               `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.Send(ctx, control.SendRequest{
			RunID:             params.RunID,
			FromHandle:        params.FromHandle,
			ToHandle:          params.ToHandle,
			Subject:           params.Subject,
			Body:              params.Body,
			Type:              params.Type,
			Priority:          params.Priority,
			ThreadID:          params.ThreadID,
			Payload:           params.Payload,
			Delivery:          params.Delivery,
			CallerFingerprint: params.CallerFingerprint,
			RequestID:         params.RequestID,
		})
	})
}

func (d *Daemon) handleBotOrchCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RunID             string   `json:"run_id,omitempty"`
		MailboxHandle     string   `json:"mailbox_handle,omitempty"`
		Peek              bool     `json:"peek,omitempty"`
		All               bool     `json:"all,omitempty"`
		Types             []string `json:"types,omitempty"`
		Wait              bool     `json:"wait,omitempty"`
		TimeoutMs         int64    `json:"timeout_ms,omitempty"`
		KeepaliveMs       int64    `json:"keepalive_ms,omitempty"`
		Limit             int      `json:"limit,omitempty"`
		CallerFingerprint string   `json:"caller_fingerprint,omitempty"`
		RequestID         string   `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		if params.Wait {
			select {
			case svc.orchWaitSem <- struct{}{}:
				defer func() { <-svc.orchWaitSem }()
			default:
				return nil, &rpcv1.Error{
					Code:    rpcv1.CodeResourceExhausted,
					Message: "max concurrent orchestration wait calls exceeded",
				}
			}
		}
		checkCtx := ctx
		if !params.Wait {
			var cancel context.CancelFunc
			checkCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
		} else if params.TimeoutMs > 0 {
			var cancel context.CancelFunc
			checkCtx, cancel = context.WithTimeout(ctx, time.Duration(params.TimeoutMs)*time.Millisecond+5*time.Second)
			defer cancel()
		}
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
		return svc.orch.Check(checkCtx, control.CheckRequest{
			RunID:             params.RunID,
			MailboxHandle:     params.MailboxHandle,
			Peek:              params.Peek,
			All:               params.All,
			Types:             params.Types,
			Wait:              params.Wait,
			Timeout:           time.Duration(params.TimeoutMs) * time.Millisecond,
			KeepaliveInterval: time.Duration(params.KeepaliveMs) * time.Millisecond,
			OnKeepalive:       onKeepalive,
			Limit:             params.Limit,
			CallerFingerprint: params.CallerFingerprint,
			RequestID:         params.RequestID,
		})
	})
}

func (d *Daemon) handleBotOrchReply(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		MessageID         string `json:"message_id"`
		FromHandle        string `json:"from_handle,omitempty"`
		Body              string `json:"body"`
		CallerFingerprint string `json:"caller_fingerprint,omitempty"`
		RequestID         string `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.Reply(ctx, control.ReplyRequest{
			MessageID:         params.MessageID,
			FromHandle:        params.FromHandle,
			Body:              params.Body,
			CallerFingerprint: params.CallerFingerprint,
			RequestID:         params.RequestID,
		})
	})
}

func (d *Daemon) handleBotOrchInbox(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RunID         string `json:"run_id,omitempty"`
		MailboxHandle string `json:"mailbox_handle,omitempty"`
		Limit         int    `json:"limit,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		msgs, err := svc.orch.Inbox(ctx, control.InboxFilter{
			RunID:         params.RunID,
			MailboxHandle: params.MailboxHandle,
			Limit:         params.Limit,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"messages": nonNilSlice(msgs)}, nil
	})
}

func (d *Daemon) handleBotOrchGateCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RunID             string   `json:"run_id"`
		TaskID            string   `json:"task_id,omitempty"`
		FromHandle        string   `json:"from_handle,omitempty"`
		ToHandle          string   `json:"to_handle,omitempty"`
		Question          string   `json:"question"`
		Options           []string `json:"options,omitempty"`
		CallerFingerprint string   `json:"caller_fingerprint,omitempty"`
		RequestID         string   `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.GateCreate(ctx, control.GateCreateRequest{
			RunID:             params.RunID,
			TaskID:            params.TaskID,
			FromHandle:        params.FromHandle,
			ToHandle:          params.ToHandle,
			Question:          params.Question,
			Options:           params.Options,
			CallerFingerprint: params.CallerFingerprint,
			RequestID:         params.RequestID,
		})
	})
}

func (d *Daemon) handleBotOrchGateResolve(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		GateID            string `json:"gate_id"`
		Resolution        string `json:"resolution"`
		ResolvedBy        string `json:"resolved_by,omitempty"`
		CallerFingerprint string `json:"caller_fingerprint,omitempty"`
		RequestID         string `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.orch.GateResolve(ctx, control.GateResolveRequest{
			GateID:            params.GateID,
			Resolution:        params.Resolution,
			ResolvedBy:        params.ResolvedBy,
			CallerFingerprint: params.CallerFingerprint,
			RequestID:         params.RequestID,
		})
	})
}

func (d *Daemon) handleBotOrchGateList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RunID  string `json:"run_id,omitempty"`
		TaskID string `json:"task_id,omitempty"`
		Status string `json:"status,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		gates, err := svc.orch.GateList(ctx, control.GateListFilter{
			RunID:  params.RunID,
			TaskID: params.TaskID,
			Status: params.Status,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"gates": nonNilSlice(gates)}, nil
	})
}

func (d *Daemon) dispatchWorkerApproval(ctx context.Context, raw json.RawMessage, approve bool) (any, error) {
	var params struct {
		BotID             string               `json:"bot_id"`
		SessionID         string               `json:"session_id,omitempty"`
		Initiator         policy.InitiatorKind `json:"initiator,omitempty"`
		ApprovalID        string               `json:"approval_id"`
		DispatchID        string               `json:"dispatch_id"`
		Action            policy.ActionKind    `json:"action"`
		IsHumanQuestion   bool                 `json:"is_human_question,omitempty"`
		Scope             policy.ApprovalScope `json:"scope,omitempty"`
		Reason            string               `json:"reason,omitempty"`
		CallerFingerprint string               `json:"caller_fingerprint,omitempty"`
		RequestID         string               `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	if params.Initiator == "" {
		params.Initiator = policy.InitiatorHandoff
	} else if !params.Initiator.Valid() {
		return nil, invalidParamsErr(errors.New("invalid initiator"))
	} else if params.Initiator == policy.InitiatorPerson {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeCapabilityDenied,
			Message: "worker approval cannot claim person initiator",
		}
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		req := control.WorkerApprovalDecisionRequest{
			BotID:     params.BotID,
			SessionID: params.SessionID,
			Initiator: params.Initiator,
			Prompt: control.WorkerApprovalPrompt{
				ApprovalID:      params.ApprovalID,
				DispatchID:      params.DispatchID,
				Action:          params.Action,
				IsHumanQuestion: params.IsHumanQuestion,
			},
			Scope:             params.Scope,
			Reason:            params.Reason,
			CallerFingerprint: params.CallerFingerprint,
			RequestID:         params.RequestID,
		}
		if approve {
			return svc.orch.ApproveWorkerPrompt(ctx, req)
		}
		return svc.orch.DenyWorkerPrompt(ctx, req)
	})
}

func (d *Daemon) handleBotUIAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var req control.UIActionRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, invalidParamsErr(err)
	}
	if req.Initiator == "" {
		req.Initiator = policy.InitiatorEvent
	} else if !req.Initiator.Valid() {
		return nil, invalidParamsErr(errors.New("invalid initiator"))
	}
	if req.Initiator == policy.InitiatorPerson {
		if strings.TrimSpace(req.BotID) != "" ||
			strings.TrimSpace(req.SessionID) != "" ||
			strings.TrimSpace(req.WorktreeSelector) != "" {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodeCapabilityDenied,
				Message: "bot/worker UI action cannot claim person initiator",
			}
		}
		isFS := req.Kind == control.UIActionFileOpen ||
			req.Kind == control.UIActionFileDiff ||
			req.Kind == control.UIActionFileOpenChanged
		if isFS && strings.TrimSpace(req.WorktreeRoot) == "" {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodeCapabilityDenied,
				Message: "worktree_root is required for file UI actions",
			}
		}
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		return svc.uiCtrl.Dispatch(ctx, req)
	})
}

func (d *Daemon) handleBotGroupCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Slug         string           `json:"slug,omitempty"`
		Name         string           `json:"name"`
		MemberBotIDs []string         `json:"member_bot_ids"`
		Topic        string           `json:"topic,omitempty"`
		ReplyMode    groups.ReplyMode `json:"reply_mode,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.Name) == "" {
		return nil, invalidParamsErr(errors.New("name is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		members := make([]string, 0, len(params.MemberBotIDs))
		seen := make(map[string]struct{}, len(params.MemberBotIDs))
		for _, m := range params.MemberBotIDs {
			bot, err := svc.manager.Get(ctx, strings.TrimSpace(m))
			if err != nil {
				return nil, err
			}
			if _, dup := seen[bot.ID]; !dup {
				seen[bot.ID] = struct{}{}
				members = append(members, bot.ID)
			}
		}
		slug := strings.TrimSpace(params.Slug)
		if slug == "" {
			slug = deriveGroupSlug(params.Name)
		}
		return svc.groupsStore.CreateGroup(ctx, groups.CreateGroupRequest{
			Slug:         slug,
			Name:         strings.TrimSpace(params.Name),
			MemberBotIDs: members,
			Topic:        strings.TrimSpace(params.Topic),
			ReplyMode:    params.ReplyMode,
		})
	})
}

func (d *Daemon) handleBotGroupList(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		list, err := svc.groupsStore.ListGroups(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"groups": nonNilSlice(list)}, nil
	})
}

func (d *Daemon) handleBotGroupSend(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		GroupID           string `json:"group_id"`
		ThreadID          string `json:"thread_id,omitempty"`
		OperationID       string `json:"operation_id,omitempty"`
		MessageID         string `json:"message_id,omitempty"`
		ExpectedRevision  int64  `json:"expected_revision,omitempty"`
		SenderKind        string `json:"sender_kind,omitempty"`
		SenderID          string `json:"sender_id,omitempty"`
		Body              string `json:"body"`
		FollowUpCutIn     bool   `json:"follow_up_cut_in,omitempty"`
		SourceOperationID string `json:"source_operation_id,omitempty"`
		RootMessageID     string `json:"root_message_id,omitempty"`
		RootSequence      int64  `json:"root_sequence,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.GroupID) == "" ||
		strings.TrimSpace(params.Body) == "" {
		return nil, invalidParamsErr(errors.New("group_id and body are required"))
	}
	senderKind := strings.TrimSpace(params.SenderKind)
	if senderKind == "" {
		senderKind = "owner"
	}
	if senderKind != "owner" && senderKind != "bot" {
		return nil, invalidParamsErr(errors.New("sender_kind must be owner or bot"))
	}
	if senderKind == "bot" && strings.TrimSpace(params.SenderID) == "" {
		return nil, invalidParamsErr(errors.New("sender_id is required for bot replies"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		if senderKind == "owner" {
			res, err := svc.groupsRT.SendOwnerMessage(ctx, groups.SendOwnerMessageRequest{
				GroupID:          strings.TrimSpace(params.GroupID),
				ThreadID:         strings.TrimSpace(params.ThreadID),
				OperationID:      strings.TrimSpace(params.OperationID),
				MessageID:        strings.TrimSpace(params.MessageID),
				ExpectedRevision: params.ExpectedRevision,
				Body:             params.Body,
				FollowUpCutIn:    params.FollowUpCutIn,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"group_id":         res.Message.GroupID,
				"message_id":       res.Message.ID,
				"message":          res.Message,
				"pending_handoffs": len(res.Queued),
				"queued":           res.Queued,
				"deduped":          res.Deduped,
			}, nil
		}
		res, err := svc.groupsRT.HandleBotReply(ctx, groups.BotReplyRequest{
			GroupID:           strings.TrimSpace(params.GroupID),
			ThreadID:          strings.TrimSpace(params.ThreadID),
			OperationID:       strings.TrimSpace(params.OperationID),
			SourceOperationID: strings.TrimSpace(params.SourceOperationID),
			RootMessageID:     strings.TrimSpace(params.RootMessageID),
			RootSequence:      params.RootSequence,
			SpeakerBotID:      strings.TrimSpace(params.SenderID),
			ReplyText:         params.Body,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"group_id":         res.Message.GroupID,
			"message_id":       res.Message.ID,
			"message":          res.Message,
			"pending_handoffs": len(res.Woken),
			"woken":            res.Woken,
			"stopped_by_owner": res.StoppedByOwner,
		}, nil
	})
}

func (d *Daemon) handleBotGroupStop(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		GroupID string `json:"group_id"`
		BotID   string `json:"bot_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.GroupID) == "" {
		return nil, invalidParamsErr(errors.New("group_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		res, err := svc.groupsRT.Stop(ctx, strings.TrimSpace(params.GroupID), strings.TrimSpace(params.BotID))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"ok":                 true,
			"group_id":           strings.TrimSpace(params.GroupID),
			"watermark_sequence": res.WatermarkSequence,
			"revision":           res.Revision,
			"canceled_pending":   len(res.CanceledPending),
			"canceled_bots":      res.CanceledBots,
		}, nil
	})
}

func deriveGroupSlug(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if err := home.ValidateSlug(slug); err != nil {
		return newDaemonID("room")
	}
	return slug
}

var starterSkillDescriptions = map[string]string{
	"pr-review":     "Structured PR diff review checklist",
	"test-triage":   "Isolate flaky and failing test causes",
	"work-items":    "Keep work item statuses and links current",
	"release-notes": "Draft changelog notes from merged commits",
	"code-audit":    "Trace call graphs and architecture boundaries",
}

func normalizeSelectedSkills(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		slug := strings.TrimSpace(item)
		if slug == "" {
			continue
		}
		if err := maintenance.ValidateSkillName(slug); err != nil {
			return nil, err
		}
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}
		out = append(out, slug)
	}
	return out, nil
}

func installBotStarterSkills(botFolder string, skills []string) error {
	root, err := pathguard.ResolveRootDir(botFolder, "bot home")
	if err != nil {
		return err
	}
	for _, slug := range skills {
		skillDir := filepath.Join(root, "skills", slug)
		skillMD := filepath.Join(skillDir, "SKILL.md")
		if !pathguard.IsStrictlyWithinRoot(root, skillDir) || !pathguard.IsStrictlyWithinRoot(root, skillMD) {
			return fmt.Errorf("%w: %s", pathguard.ErrTraversal, slug)
		}
		if err := os.MkdirAll(skillDir, 0o700); err != nil {
			return err
		}
		if err := pathguard.WriteFileAtomic(skillMD, []byte(renderStarterSkillMD(slug)), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func renderStarterSkillMD(slug string) string {
	desc := starterSkillDescriptions[slug]
	if desc == "" {
		desc = "Starter skill " + slug
	}
	return strings.Join([]string{
		"---",
		"name: " + slug,
		"description: " + strconv.Quote(desc),
		"---",
		"",
		"# " + slug,
		"",
		desc + ".",
		"",
	}, "\n")
}

func (d *Daemon) handleBotSkillProposalList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotSkillProposalListParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		status := strings.TrimSpace(params.Status)
		if status == "" || status == "pending" {
			list, err := svc.proposals.ListPending(ctx, params.BotID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"proposals": nonNilSlice(list)}, nil
		}
		var where []string
		var args []any
		if b := strings.TrimSpace(params.BotID); b != "" {
			where = append(where, "bot_id = ?")
			args = append(args, b)
		}
		where = append(where, "status = ?")
		args = append(args, status)
		rows, err := svc.db.QueryContext(
			ctx,
			`SELECT id FROM bot_skill_proposals WHERE `+strings.Join(where, " AND ")+` ORDER BY created_at DESC, rowid DESC`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, err
			}
			ids = append(ids, id)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		out := make([]maintenance.SkillProposal, 0, len(ids))
		for _, id := range ids {
			p, err := svc.proposals.Get(ctx, id)
			if err != nil {
				return nil, err
			}
			out = append(out, p)
		}
		return map[string]any{"proposals": out}, nil
	})
}

func (d *Daemon) withLockedSkillProposal(
	ctx context.Context,
	raw json.RawMessage,
	fn func(svc *botsService, proposalID string) (any, error),
) (any, error) {
	var params rpcv1.BotSkillProposalIDParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ProposalID) == "" {
		return nil, invalidParamsErr(errors.New("proposal_id is required"))
	}
	proposalID := strings.TrimSpace(params.ProposalID)
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		svc.proposalMu.Lock()
		defer svc.proposalMu.Unlock()
		return fn(svc, proposalID)
	})
}

func (d *Daemon) handleBotSkillProposalApprove(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.withLockedSkillProposal(ctx, raw, func(svc *botsService, proposalID string) (any, error) {
		prop, err := svc.proposals.Get(ctx, proposalID)
		if err != nil {
			return nil, err
		}
		bot, err := svc.manager.Get(ctx, prop.BotID)
		if err != nil {
			return nil, err
		}
		updated, err := svc.proposals.ApproveProposal(ctx, prop.ID, bot.Folder)
		if err != nil {
			return nil, err
		}
		res := map[string]any{"proposal": updated}
		if updated.Operation != maintenance.SkillOpRemove {
			res["skill_path"] = filepath.Join(bot.Folder, "skills", updated.SkillName, "SKILL.md")
		}
		return res, nil
	})
}

func (d *Daemon) handleBotSkillProposalReject(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.withLockedSkillProposal(ctx, raw, func(svc *botsService, proposalID string) (any, error) {
		updated, err := svc.proposals.RejectProposal(ctx, proposalID)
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
	homeDir := strings.TrimSpace(params.HomeDir)
	if homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = h
		}
	}
	appDataDir := strings.TrimSpace(params.AppDataDir)
	if appDataDir == "" {
		if cfgDir, err := os.UserConfigDir(); err == nil {
			appDataDir = cfgDir
		}
	}
	detected := importexport.DetectImportSources(homeDir, appDataDir)
	sources := make([]rpcv1.BotImportSource, 0, len(detected))
	for _, s := range detected {
		sources = append(sources, rpcv1.BotImportSource{
			App:     string(s.App),
			Label:   s.Name,
			RootDir: s.Dir,
		})
	}
	return rpcv1.BotImportDetectResult{Sources: sources}, nil
}

func (d *Daemon) handleBotImportPlan(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotImportPlanParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.RootDir) == "" {
		return nil, invalidParamsErr(errors.New("root_dir is required"))
	}
	app, err := parseImportApp(params.App)
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	plan, err := importexport.BuildImportPlan(importexport.ImportSource{
		App:  app,
		Name: strings.TrimSpace(params.Label),
		Dir:  strings.TrimSpace(params.RootDir),
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return rpcv1.BotImportPlanResult{
		SourceKind:     string(plan.App),
		RootDir:        plan.SourceDir,
		ProposedName:   plan.Name,
		SoulPreview:    truncateImportPreview(plan.Soul, 400),
		SkillsCount:    len(plan.Skills),
		SchedulesCount: len(plan.Schedules),
		RefusedSecrets: plan.RefusedPaths,
	}, nil
}

func (d *Daemon) handleBotImportExecute(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotImportExecuteParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.RootDir) == "" {
		return nil, invalidParamsErr(errors.New("root_dir is required"))
	}
	app, err := parseImportApp(params.App)
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	plan, err := importexport.BuildImportPlan(importexport.ImportSource{
		App:  app,
		Name: strings.TrimSpace(params.Name),
		Dir:  strings.TrimSpace(params.RootDir),
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		name := strings.TrimSpace(params.Name)
		if name == "" {
			name = strings.TrimSpace(plan.Name)
		}
		if name == "" {
			name = "imported-bot"
		}
		agent := strings.TrimSpace(params.Agent)
		if agent == "" {
			agent = "codex"
		}
		slug, err := resolveImportSlug(ctx, svc.manager, params.Slug, name)
		if err != nil {
			return nil, err
		}
		bot, err := svc.manager.Create(ctx, bots.CreateRequest{
			Slug:  slug,
			Name:  name,
			Agent: agent,
			Model: strings.TrimSpace(params.Model),
			Soul:  plan.Soul,
		})
		if err != nil {
			return nil, err
		}
		skillsImported, err := installImportedSkills(bot.Folder, plan.Skills)
		if err != nil {
			_ = svc.manager.Delete(ctx, bot.ID, true)
			return nil, err
		}
		if skillsImported > 0 {
			if _, err := svc.manager.SyncSkills(ctx, bot.ID, ""); err != nil {
				_ = svc.manager.Delete(ctx, bot.ID, true)
				return nil, err
			}
		}
		schedulesImported := 0
		for _, sc := range plan.Schedules {
			if err := svc.registerDisabledImportedSchedule(ctx, bot.ID, sc.Name, sc.Schedule, sc.Prompt); err != nil {
				svc.removeBotSchedules(ctx, bot.ID)
				_ = svc.manager.Delete(ctx, bot.ID, true)
				return nil, err
			}
			schedulesImported++
		}
		return rpcv1.BotImportExecuteResult{
			Bot:               toBotRecord(bot),
			SkillsImported:    skillsImported,
			SchedulesImported: schedulesImported,
			RefusedSecrets:    plan.RefusedPaths,
		}, nil
	})
}

func (d *Daemon) handleBotExportPackage(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotExportPackageParams
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.BotID) == "" ||
		strings.TrimSpace(params.OutputPath) == "" {
		return nil, invalidParamsErr(errors.New("bot_id and output_path are required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		bot, err := svc.manager.Get(ctx, strings.TrimSpace(params.BotID))
		if err != nil {
			return nil, err
		}
		var memTopics []string
		if params.IncludeMemory {
			memTopics = discoverExportMemoryTopics(bot.Folder)
		}
		pkgSchedules := svc.exportBotSchedules(bot.ID)
		res, err := importexport.ExportBotPackage(importexport.ExportOptions{
			BotDir:              bot.Folder,
			ArchivePath:         strings.TrimSpace(params.OutputPath),
			Name:                bot.Name,
			AgentHint:           bot.Agent,
			Schedules:           pkgSchedules,
			IncludeMemoryTopics: memTopics,
			IncludeAvatar:       true,
		})
		if err != nil {
			return nil, err
		}
		warnings := append([]string(nil), res.NotIncluded...)
		for _, fl := range res.Flags {
			warnings = append(warnings, fmt.Sprintf("%s:%d (%s)", fl.Where, fl.Line, fl.Kind))
		}
		return rpcv1.BotExportPackageResult{
			ArchivePath: res.ArchivePath,
			SHA256:      res.ArchiveSHA256,
			FileCount:   len(res.Manifest.Files),
			Bytes:       res.CompressedBytes,
			Warnings:    warnings,
		}, nil
	})
}

func (d *Daemon) handleBotImportArchive(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotImportArchiveParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ArchivePath) == "" {
		return nil, invalidParamsErr(errors.New("archive_path is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		if err := os.MkdirAll(d.cfg.DataDir, 0o700); err != nil {
			return nil, err
		}
		stageParent, err := os.MkdirTemp(d.cfg.DataDir, ".import-archive-*")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.RemoveAll(stageParent) }()

		destDir := filepath.Join(stageParent, "unpacked")
		var expect *importexport.ImportArchiveExpect
		if sha := strings.TrimSpace(params.ExpectedSHA256); sha != "" {
			expect = &importexport.ImportArchiveExpect{ArchiveSHA256: sha}
		}
		pkg, err := importexport.ImportBotPackageArchive(strings.TrimSpace(params.ArchivePath), destDir, expect)
		if err != nil {
			return nil, err
		}
		soulBytes, err := os.ReadFile(filepath.Join(destDir, importexport.BotPackageSoulPath))
		if err != nil {
			return nil, err
		}
		name := strings.TrimSpace(params.Name)
		if name == "" {
			name = strings.TrimSpace(pkg.Bot.Name)
		}
		if name == "" {
			name = "imported-bot"
		}
		agent := strings.TrimSpace(params.Agent)
		if agent == "" {
			agent = strings.TrimSpace(pkg.Bot.AgentHint)
		}
		if agent == "" {
			agent = "codex"
		}
		slug, err := resolveImportSlug(ctx, svc.manager, params.Slug, name)
		if err != nil {
			return nil, err
		}
		bot, err := svc.manager.Create(ctx, bots.CreateRequest{
			Slug:  slug,
			Name:  name,
			Agent: agent,
			Model: strings.TrimSpace(params.Model),
			Soul:  string(soulBytes),
		})
		if err != nil {
			return nil, err
		}
		if err := copyVerifiedArchiveFiles(destDir, bot.Folder, pkg.Manifest.Files); err != nil {
			_ = svc.manager.Delete(ctx, bot.ID, true)
			return nil, err
		}
		skillsImported := len(pkg.Bot.Skills)
		if skillsImported > 0 {
			if _, err := svc.manager.SyncSkills(ctx, bot.ID, ""); err != nil {
				_ = svc.manager.Delete(ctx, bot.ID, true)
				return nil, err
			}
		}
		schedulesImported := 0
		for _, sc := range pkg.Bot.Schedules {
			if err := svc.registerDisabledImportedSchedule(ctx, bot.ID, sc.Name, sc.Schedule, sc.Prompt); err != nil {
				svc.removeBotSchedules(ctx, bot.ID)
				_ = svc.manager.Delete(ctx, bot.ID, true)
				return nil, err
			}
			schedulesImported++
		}
		return rpcv1.BotImportArchiveResult{
			Bot:               toBotRecord(bot),
			SkillsImported:    skillsImported,
			SchedulesImported: schedulesImported,
		}, nil
	})
}

func (d *Daemon) handleBotScheduleList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotScheduleListParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		filterBotID := strings.TrimSpace(params.BotID)
		if filterBotID != "" {
			if bot, err := svc.manager.Get(ctx, filterBotID); err == nil {
				filterBotID = bot.ID
			}
		}
		now := time.Now().UTC()
		svc.schedMu.Lock()
		entries := make([]botScheduleEntry, 0, len(svc.schedules))
		for _, entry := range svc.schedules {
			if filterBotID != "" && entry.BotID != filterBotID {
				continue
			}
			entries = append(entries, *entry)
		}
		svc.schedMu.Unlock()

		sort.Slice(entries, func(i, j int) bool {
			return entries[i].TriggerID < entries[j].TriggerID
		})
		out := make([]rpcv1.BotScheduleRecord, 0, len(entries))
		for _, e := range entries {
			out = append(out, e.toRecord(now))
		}
		return rpcv1.BotScheduleListResult{Schedules: out}, nil
	})
}

func (d *Daemon) handleBotScheduleSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		rpcv1.BotScheduleSetParams
		PermissionCeiling string `json:"permission_ceiling,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.TriggerID) == "" {
		return nil, invalidParamsErr(errors.New("trigger_id is required"))
	}
	triggerID := strings.TrimSpace(params.TriggerID)
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		svc.dispOpMu.Lock()
		defer svc.dispOpMu.Unlock()

		if params.Remove {
			return svc.removeScheduleLocked(ctx, triggerID)
		}
		if strings.TrimSpace(params.BotID) == "" {
			return nil, invalidParamsErr(errors.New("bot_id is required"))
		}
		bot, err := svc.manager.Get(ctx, strings.TrimSpace(params.BotID))
		if err != nil {
			return nil, err
		}

		svc.schedMu.Lock()
		prev, existed := svc.schedules[triggerID]
		var prevCopy botScheduleEntry
		if existed {
			prevCopy = *prev
		}
		enabledOthers := 0
		for id, entry := range svc.schedules {
			if id != triggerID && entry.Enabled {
				enabledOthers++
			}
		}
		svc.schedMu.Unlock()

		if existed && prevCopy.BotID != bot.ID {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodeOperationConflict,
				Message: "trigger_id belongs to another bot",
			}
		}

		name := strings.TrimSpace(params.Name)
		if name == "" && existed {
			name = prevCopy.Name
		}
		if name == "" {
			name = triggerID
		}
		scheduleExpr := strings.TrimSpace(params.Schedule)
		if scheduleExpr == "" && existed {
			scheduleExpr = prevCopy.Schedule
		}
		if scheduleExpr == "" {
			return nil, invalidParamsErr(errors.New("schedule is required"))
		}

		now := time.Now().UTC()
		if _, _, err := triggers.ValidateBotRoutineCadence(scheduleExpr, now); err != nil {
			return nil, err
		}
		if params.Enabled {
			if err := triggers.ValidateEnabledRoutineCount(enabledOthers + 1); err != nil {
				return nil, err
			}
		}

		ceiling := strings.TrimSpace(params.PermissionCeiling)
		if ceiling == "" {
			ceiling = "L2"
		}
		wake := integrationsv1.DefaultOSWakePolicy()
		wake.RequireLocalAuth = true
		wake.WakeMechanism = integrationsv1.WakeNone
		confirmedBy := strings.TrimSpace(params.ConfirmedBy)
		if params.OptInConfirmed {
			if confirmedBy == "" {
				confirmedBy = "owner"
			}
			wake.OptInConfirmed = true
			wake.ConfirmedBy = confirmedBy
			wake.ConfirmedAt = now
		}

		spec := integrationsv1.TriggerSpec{
			TriggerID:         triggerID,
			WorkspaceID:       bot.ID,
			Kind:              integrationsv1.TriggerSchedule,
			Enabled:           params.Enabled,
			Schedule:          scheduleExpr,
			PermissionCeiling: ceiling,
			WakePolicy:        wake,
			CreatedAt:         now,
		}
		if err := svc.dispatcher.Register(ctx, spec); err != nil {
			return nil, err
		}

		nextEntry := botScheduleEntry{
			TriggerID:           triggerID,
			BotID:               bot.ID,
			Name:                name,
			Schedule:            scheduleExpr,
			Prompt:              prevCopy.Prompt,
			Enabled:             params.Enabled,
			OptInConfirmed:      params.OptInConfirmed,
			ConfirmedBy:         confirmedBy,
			ConsecutiveFailures: prevCopy.ConsecutiveFailures,
			AutoDisabled:        prevCopy.AutoDisabled,
			LastRunAt:           prevCopy.LastRunAt,
		}
		if params.Enabled {
			nextEntry.ConsecutiveFailures = 0
			nextEntry.AutoDisabled = false
		}
		nextRunAt := computeScheduleNextRunAt(triggerID, scheduleExpr, nextEntry.Enabled, now)
		if err := svc.upsertScheduleRow(ctx, nextEntry, nextRunAt, now); err != nil {
			if existed {
				_ = svc.dispatcher.Register(ctx, prevCopy.toTriggerSpec(now))
			} else {
				_ = svc.dispatcher.Unregister(ctx, triggerID)
			}
			return nil, err
		}

		svc.schedMu.Lock()
		svc.schedules[triggerID] = &nextEntry
		svc.schedMu.Unlock()

		if nextEntry.Enabled && !d.botsSuspended.Load() {
			if err := svc.startDispatcherLocked(ctx); err != nil {
				return nil, err
			}
		} else if !svc.hasEnabledSchedulesLocked() {
			svc.stopDispatcherLocked(ctx)
		}
		return nextEntry.toRecord(now), nil
	})
}

func (d *Daemon) handleBotLookNow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		rpcv1.BotLookAroundRunParams
		TriggerID string `json:"trigger_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		bot, err := svc.manager.Get(ctx, strings.TrimSpace(params.BotID))
		if err != nil {
			return nil, err
		}
		return d.executeBotLookAround(ctx, svc, bot, params.BotLookAroundRunParams, strings.TrimSpace(params.TriggerID))
	})
}

func (d *Daemon) executeBotLookAround(
	ctx context.Context,
	svc *botsService,
	bot bots.Bot,
	params rpcv1.BotLookAroundRunParams,
	triggerID string,
) (rpcv1.BotLookAroundRunResult, error) {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if bot.Paused && !params.Scheduled {
		return rpcv1.BotLookAroundRunResult{}, &rpcv1.Error{
			Code:    rpcv1.CodeOperationConflict,
			Message: "bot is paused",
		}
	}

	var gate *maintenance.RunGate
	if params.Scheduled {
		watch := svc.power.WatchRun(5 * time.Minute)
		defer watch.End()
		mayStart := func() bool {
			if d.botsSuspended.Load() {
				return false
			}
			cur, gerr := svc.manager.Get(ctx, bot.ID)
			return gerr == nil && !cur.Paused
		}
		gate = maintenance.NewRunGate(svc.power, watch, true, mayStart)
		if err := gate.BeforeFirstMessage(ctx); err != nil {
			return rpcv1.BotLookAroundRunResult{
				BotID:   bot.ID,
				Allowed: false,
				Status:  "deferred",
				Reason:  err.Error(),
				RanAt:   nowStr,
			}, nil
		}
		defer gate.Finish()
	}

	toolName := strings.TrimSpace(params.ToolName)
	cmd := strings.TrimSpace(params.Command)
	if toolName != "" || cmd != "" {
		if toolName == "" {
			toolName = "Bash"
		}
		dec := maintenance.LookAroundToolCallDecision(toolName, params.Command, runtime.GOOS == "windows")
		if !dec.Allowed {
			return rpcv1.BotLookAroundRunResult{
				BotID:   bot.ID,
				Allowed: false,
				Status:  "denied",
				Reason:  dec.Reason,
				RanAt:   nowStr,
			}, nil
		}
	}

	if gate != nil && !gate.BeforeDelivery() {
		return rpcv1.BotLookAroundRunResult{
			BotID:   bot.ID,
			Allowed: false,
			Status:  "withheld",
			Reason:  maintenance.ErrRunWithheld.Error(),
			RanAt:   nowStr,
		}, nil
	}

	quiet := false
	status := "ok"
	summary := ""
	if strings.TrimSpace(params.ReplyText) != "" {
		if maintenance.IsQuietBotResult(params.ReplyText) {
			quiet = true
			status = "quiet"
		} else {
			summary = strings.TrimSpace(maintenance.StripQuietBotMarker(params.ReplyText))
		}
	}

	if params.Scheduled && triggerID != "" {
		svc.recordScheduleOutcome(ctx, triggerID, nil)
	}
	return rpcv1.BotLookAroundRunResult{
		BotID:   bot.ID,
		Allowed: true,
		Quiet:   quiet,
		Status:  status,
		Summary: summary,
		RanAt:   nowStr,
	}, nil
}

func (d *Daemon) handleBotTidyNow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.BotTidyUpRunParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		bot, err := svc.manager.Get(ctx, strings.TrimSpace(params.BotID))
		if err != nil {
			return nil, err
		}
		if err := home.AssertBotOwnsHome(bot.Folder, bot.ID); err != nil {
			return nil, err
		}
		memPath := filepath.Join(bot.Folder, "MEMORY.md")
		memBytes, err := os.ReadFile(memPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		memoryText := string(memBytes)
		snapshot := maintenance.BuildMemorySnapshot(memoryText)
		memRec := svc.manager.Memory()
		if strings.TrimSpace(params.ReplyText) == "" {
			return rpcv1.BotTidyUpRunResult{
				BotID:         bot.ID,
				SnapshotLines: len(snapshot),
				AppliedOps:    0,
				NewVersion:    memRec.Version(bot.ID),
			}, nil
		}
		rawOps, ok := maintenance.ParseTidyUpOps(params.ReplyText)
		if !ok {
			return nil, maintenance.ErrTidyUpInvalidOps
		}
		_, _ = maintenance.CheckTidyUpOps(memoryText, rawOps, nil)
		applied, err := maintenance.ApplyTidyUpOps(ctx, svc.db, nil, maintenance.TidyUpApplyRequest{
			BotID:  bot.ID,
			Folder: bot.Folder,
			Memory: memoryText,
			Reply:  params.ReplyText,
			Record: memRec,
		})
		if err != nil {
			if errors.Is(err, maintenance.ErrTidyUpAllSkipped) {
				return rpcv1.BotTidyUpRunResult{
					BotID:         bot.ID,
					SnapshotLines: len(snapshot),
					AppliedOps:    0,
					Errors:        applied.Skipped,
					NewVersion:    memRec.Version(bot.ID),
				}, nil
			}
			return nil, err
		}
		appliedOps := 0
		if !applied.Change.Empty() {
			appliedOps = len(rawOps) - len(applied.Skipped)
			if appliedOps < 1 {
				appliedOps = len(applied.Change.Removed)
			}
		}
		return rpcv1.BotTidyUpRunResult{
			BotID:         bot.ID,
			SnapshotLines: len(snapshot),
			AppliedOps:    appliedOps,
			Errors:        applied.Skipped,
			NewVersion:    memRec.Version(bot.ID),
		}, nil
	})
}

func (d *Daemon) handleBotChiefDigest(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		LookbackHours int `json:"lookback_hours,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withBotsService(ctx, func(svc *botsService) (any, error) {
		var lookback time.Duration
		if params.LookbackHours > 0 {
			lookback = time.Duration(params.LookbackHours) * time.Hour
		}
		needsYou, err := svc.chief.AggregateNeedsYou(ctx)
		if err != nil {
			return nil, err
		}
		digest, err := svc.chief.BuildDigest(ctx, lookback)
		if err != nil {
			return nil, err
		}
		nyOut := make([]rpcv1.BotChiefNeedsYou, 0, len(needsYou))
		for _, ny := range needsYou {
			summary := strings.TrimSpace(ny.Title)
			if extra := strings.TrimSpace(ny.Summary); extra != "" {
				if summary != "" {
					summary += ": " + extra
				} else {
					summary = extra
				}
			}
			nyOut = append(nyOut, rpcv1.BotChiefNeedsYou{
				ID:      ny.ID,
				Kind:    string(ny.Kind),
				BotID:   ny.BotID,
				Summary: summary,
				Urgency: ny.Urgency,
			})
		}
		var highlights []rpcv1.BotChiefEntry
		appendBucket := func(entries []maintenance.DigestEntry) {
			for _, e := range entries {
				highlights = append(highlights, rpcv1.BotChiefEntry{
					Section: string(e.Section),
					BotID:   e.BotID,
					Summary: strings.TrimSpace(e.Title),
				})
			}
		}
		appendBucket(digest.Now)
		appendBucket(digest.Today)
		appendBucket(digest.BeingHandled)
		appendBucket(digest.Done)
		return rpcv1.BotChiefDigestResult{
			GeneratedAt:   digest.GeneratedAt.UTC().Format(time.RFC3339Nano),
			NeedsYouCount: len(nyOut),
			NeedsYou:      nyOut,
			Highlights:    highlights,
		}, nil
	})
}

func (d *Daemon) onScheduledBotTrigger(svc *botsService, ev triggers.TriggerEvent) error {
	if d.botsSuspended.Load() {
		return nil
	}
	svc.schedMu.Lock()
	entry, ok := svc.schedules[ev.TriggerID]
	dispCtx := svc.dispCtx
	if !ok || !entry.Enabled || dispCtx == nil {
		svc.schedMu.Unlock()
		return nil
	}
	botID := entry.BotID
	svc.schedMu.Unlock()

	runCtx, cancel := context.WithTimeout(dispCtx, 10*time.Second)
	defer cancel()
	bot, err := svc.manager.Get(runCtx, botID)
	if err != nil {
		svc.recordScheduleOutcome(runCtx, ev.TriggerID, err)
		return err
	}
	_, runErr := d.executeBotLookAround(runCtx, svc, bot, rpcv1.BotLookAroundRunParams{
		BotID:     bot.ID,
		Scheduled: true,
	}, ev.TriggerID)
	if runErr != nil {
		svc.recordScheduleOutcome(runCtx, ev.TriggerID, runErr)
	}
	return runErr
}

func (s *botsService) hydrateSchedules(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, bot_id, name, schedule_expr, prompt, enabled, consecutive_failures, paused_reason
		FROM bot_schedules
		ORDER BY id ASC`)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	now := time.Now().UTC()
	for rows.Next() {
		var e botScheduleEntry
		var enabledInt int
		var pausedReason string
		if scanErr := rows.Scan(
			&e.TriggerID, &e.BotID, &e.Name, &e.Schedule, &e.Prompt,
			&enabledInt, &e.ConsecutiveFailures, &pausedReason,
		); scanErr != nil {
			continue
		}
		e.Enabled = enabledInt == 1
		e.AutoDisabled = pausedReason == "auto_disabled"
		if e.Enabled {
			e.OptInConfirmed = true
			e.ConfirmedBy = "owner"
		}
		entryCopy := e
		s.schedules[e.TriggerID] = &entryCopy
		_ = s.dispatcher.Register(ctx, entryCopy.toTriggerSpec(now))
	}
}

func (s *botsService) registerDisabledImportedSchedule(
	ctx context.Context,
	botID, name, scheduleExpr, prompt string,
) error {
	s.dispOpMu.Lock()
	defer s.dispOpMu.Unlock()

	triggerID := newDaemonID("sched")
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		cleanName = "imported-schedule"
	}
	now := time.Now().UTC()
	entry := botScheduleEntry{
		TriggerID: triggerID,
		BotID:     botID,
		Name:      cleanName,
		Schedule:  strings.TrimSpace(scheduleExpr),
		Prompt:    prompt,
		Enabled:   false,
	}
	if err := s.dispatcher.Register(ctx, entry.toTriggerSpec(now)); err != nil {
		return err
	}
	if err := s.upsertScheduleRow(ctx, entry, "", now); err != nil {
		_ = s.dispatcher.Unregister(ctx, triggerID)
		return err
	}
	s.schedMu.Lock()
	s.schedules[triggerID] = &entry
	s.schedMu.Unlock()
	return nil
}

func (s *botsService) removeScheduleLocked(ctx context.Context, triggerID string) (rpcv1.BotScheduleRecord, error) {
	s.schedMu.Lock()
	prev, ok := s.schedules[triggerID]
	var prevCopy botScheduleEntry
	if ok {
		prevCopy = *prev
	}
	s.schedMu.Unlock()
	if !ok {
		return rpcv1.BotScheduleRecord{}, triggers.ErrTriggerNotFound
	}
	if err := s.dispatcher.Unregister(ctx, triggerID); err != nil && !errors.Is(err, triggers.ErrTriggerNotFound) {
		return rpcv1.BotScheduleRecord{}, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM bot_schedules WHERE id = ?`, triggerID); err != nil {
		return rpcv1.BotScheduleRecord{}, err
	}
	s.schedMu.Lock()
	delete(s.schedules, triggerID)
	s.schedMu.Unlock()
	if !s.hasEnabledSchedulesLocked() {
		s.stopDispatcherLocked(ctx)
	}
	prevCopy.Enabled = false
	return prevCopy.toRecord(time.Now().UTC()), nil
}

func (s *botsService) removeBotSchedules(ctx context.Context, botID string) {
	s.dispOpMu.Lock()
	defer s.dispOpMu.Unlock()

	s.schedMu.Lock()
	var ids []string
	for id, entry := range s.schedules {
		if entry.BotID == botID {
			ids = append(ids, id)
		}
	}
	s.schedMu.Unlock()

	for _, id := range ids {
		_ = s.dispatcher.Unregister(ctx, id)
		_, _ = s.db.ExecContext(ctx, `DELETE FROM bot_schedules WHERE id = ?`, id)
		s.schedMu.Lock()
		delete(s.schedules, id)
		s.schedMu.Unlock()
	}
	if !s.hasEnabledSchedulesLocked() {
		s.stopDispatcherLocked(ctx)
	}
}

func (s *botsService) recordScheduleOutcome(ctx context.Context, triggerID string, runErr error) {
	now := time.Now().UTC()
	s.schedMu.Lock()
	entry, ok := s.schedules[triggerID]
	if !ok {
		s.schedMu.Unlock()
		return
	}
	nextFailures, autoPause := triggers.RecordRoutineOutcome(entry.ConsecutiveFailures, runErr)
	entry.ConsecutiveFailures = nextFailures
	entry.LastRunAt = now
	if autoPause {
		entry.Enabled = false
		entry.AutoDisabled = true
	}
	snapshot := *entry
	s.schedMu.Unlock()

	pausedReason := ""
	if snapshot.AutoDisabled {
		pausedReason = "auto_disabled"
	}
	enabledInt := 0
	if snapshot.Enabled {
		enabledInt = 1
	}
	nextRun := computeScheduleNextRunAt(snapshot.TriggerID, snapshot.Schedule, snapshot.Enabled, now)
	var nextArg any
	if nextRun != "" {
		nextArg = nextRun
	}
	_, _ = s.db.ExecContext(ctx, `
		UPDATE bot_schedules
		SET enabled = ?, paused_reason = ?, consecutive_failures = ?,
		    last_run_at = ?, next_run_at = ?, updated_at = ?
		WHERE id = ?`,
		enabledInt, pausedReason, snapshot.ConsecutiveFailures,
		now.Format(botScheduleTSFormat), nextArg, now.Format(botScheduleTSFormat), snapshot.TriggerID,
	)
}

func (s *botsService) upsertScheduleRow(
	ctx context.Context,
	entry botScheduleEntry,
	nextRunAt string,
	now time.Time,
) error {
	enabledInt := 0
	if entry.Enabled {
		enabledInt = 1
	}
	pausedReason := ""
	if entry.AutoDisabled {
		pausedReason = "auto_disabled"
	}
	var nextArg any
	if nextRunAt != "" {
		nextArg = nextRunAt
	}
	ts := now.Format(botScheduleTSFormat)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO bot_schedules (
			id, bot_id, name, schedule_expr, prompt, enabled,
			paused_reason, consecutive_failures, next_run_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			schedule_expr = excluded.schedule_expr,
			prompt = excluded.prompt,
			enabled = excluded.enabled,
			paused_reason = excluded.paused_reason,
			consecutive_failures = excluded.consecutive_failures,
			next_run_at = excluded.next_run_at,
			updated_at = excluded.updated_at`,
		entry.TriggerID, entry.BotID, entry.Name, entry.Schedule, entry.Prompt,
		enabledInt, pausedReason, entry.ConsecutiveFailures, nextArg, ts, ts,
	)
	return err
}

func (s *botsService) exportBotSchedules(botID string) []importexport.PackageSchedule {
	s.schedMu.Lock()
	var entries []botScheduleEntry
	for _, entry := range s.schedules {
		if entry.BotID == botID {
			entries = append(entries, *entry)
		}
	}
	s.schedMu.Unlock()
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].TriggerID < entries[j].TriggerID
	})
	out := make([]importexport.PackageSchedule, 0, len(entries))
	for _, e := range entries {
		out = append(out, importexport.PackageSchedule{
			Name:     e.Name,
			Schedule: e.Schedule,
			Prompt:   e.Prompt,
			Disabled: true,
		})
	}
	return out
}

func (e botScheduleEntry) toTriggerSpec(now time.Time) integrationsv1.TriggerSpec {
	wake := integrationsv1.DefaultOSWakePolicy()
	wake.RequireLocalAuth = true
	wake.WakeMechanism = integrationsv1.WakeNone
	if e.OptInConfirmed {
		confirmedBy := strings.TrimSpace(e.ConfirmedBy)
		if confirmedBy == "" {
			confirmedBy = "owner"
		}
		wake.OptInConfirmed = true
		wake.ConfirmedBy = confirmedBy
		wake.ConfirmedAt = now
	}
	return integrationsv1.TriggerSpec{
		TriggerID:         e.TriggerID,
		WorkspaceID:       e.BotID,
		Kind:              integrationsv1.TriggerSchedule,
		Enabled:           e.Enabled,
		Schedule:          e.Schedule,
		PermissionCeiling: "L2",
		WakePolicy:        wake,
		CreatedAt:         now,
	}
}

func (e botScheduleEntry) toRecord(now time.Time) rpcv1.BotScheduleRecord {
	return rpcv1.BotScheduleRecord{
		TriggerID:           e.TriggerID,
		BotID:               e.BotID,
		Name:                e.Name,
		Schedule:            e.Schedule,
		Enabled:             e.Enabled,
		NextRunAt:           computeScheduleNextRunAt(e.TriggerID, e.Schedule, e.Enabled, now),
		ConsecutiveFailures: e.ConsecutiveFailures,
		AutoDisabled:        e.AutoDisabled,
	}
}

func computeScheduleNextRunAt(triggerID, expr string, enabled bool, now time.Time) string {
	if !enabled || strings.TrimSpace(expr) == "" {
		return ""
	}
	sched, err := triggers.ParseSchedule(expr)
	if err != nil {
		return ""
	}
	nextAt, _, ok := sched.NextWithSpread(triggerID, now)
	if !ok {
		return ""
	}
	return triggers.ShownNextRunAt(nextAt, now).UTC().Format(botScheduleTSFormat)
}

func parseImportApp(raw string) (importexport.ImportApp, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(importexport.AppFolder):
		return importexport.AppFolder, nil
	case string(importexport.AppOrca):
		return importexport.AppOrca, nil
	case string(importexport.AppOpenClaw):
		return importexport.AppOpenClaw, nil
	case string(importexport.AppHermes):
		return importexport.AppHermes, nil
	case string(importexport.AppOpenBot):
		return importexport.AppOpenBot, nil
	default:
		return "", fmt.Errorf("unsupported import app %q", raw)
	}
}

func truncateImportPreview(text string, maxRunes int) string {
	trimmed := strings.TrimSpace(text)
	if maxRunes <= 0 || utf8.RuneCountInString(trimmed) <= maxRunes {
		return trimmed
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String() + "..."
}

func resolveImportSlug(ctx context.Context, mgr *bots.Manager, explicitSlug, fallbackName string) (string, error) {
	if trimmed := strings.TrimSpace(explicitSlug); trimmed != "" {
		return trimmed, nil
	}
	base := deriveGroupSlug(fallbackName)
	if home.ValidateSlug(base) != nil {
		base = newDaemonID("bot")
	}
	if _, err := mgr.Get(ctx, base); errors.Is(err, bots.ErrBotNotFound) {
		return base, nil
	}
	for i := 2; i <= 100; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, err := mgr.Get(ctx, cand); errors.Is(err, bots.ErrBotNotFound) {
			return cand, nil
		}
	}
	return newDaemonID("bot"), nil
}

func installImportedSkills(botFolder string, skills []importexport.ImportedSkill) (int, error) {
	if len(skills) == 0 {
		return 0, nil
	}
	root, err := pathguard.ResolveRootDir(botFolder, "bot home")
	if err != nil {
		return 0, err
	}
	imported := 0
	for _, sk := range skills {
		if home.ValidateSlug(sk.Name) != nil {
			continue
		}
		rawMD, hasMD := sk.Files["SKILL.md"]
		if !hasMD {
			continue
		}
		sanitizedMD, _, ok := importexport.SanitizeSkillMD(rawMD, sk.Name)
		if !ok {
			if strings.HasPrefix(strings.TrimLeft(rawMD, "\ufeff \t\r\n"), "---") {
				continue
			}
			sanitizedMD = "---\nname: " + sk.Name + "\n---\n" + importexport.WithoutHiddenCharacters(rawMD)
		}
		skillDir := filepath.Join(root, "skills", sk.Name)
		skillMD := filepath.Join(skillDir, "SKILL.md")
		if !pathguard.IsStrictlyWithinRoot(root, skillDir) || !pathguard.IsStrictlyWithinRoot(root, skillMD) {
			return imported, fmt.Errorf("%w: %s", pathguard.ErrTraversal, sk.Name)
		}
		if err := os.MkdirAll(skillDir, 0o700); err != nil {
			return imported, err
		}
		if err := pathguard.WriteFileAtomic(skillMD, []byte(sanitizedMD), 0o600); err != nil {
			return imported, err
		}
		for rel, content := range sk.Files {
			if rel == "SKILL.md" || !importexport.IsSafeSkillDocument(rel) {
				continue
			}
			target := filepath.Join(skillDir, filepath.FromSlash(rel))
			if !pathguard.IsStrictlyWithinRoot(skillDir, target) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return imported, err
			}
			clean := importexport.WithoutHiddenCharacters(content)
			if err := pathguard.WriteFileAtomic(target, []byte(clean), 0o600); err != nil {
				return imported, err
			}
		}
		imported++
	}
	return imported, nil
}

func copyVerifiedArchiveFiles(stageDir, botFolder string, entries []importexport.TransportFileEntry) error {
	stageRoot, err := pathguard.ResolveRootDir(stageDir, "import stage")
	if err != nil {
		return err
	}
	botRoot, err := pathguard.ResolveRootDir(botFolder, "bot home")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Role, "skill:") && entry.Role != "memory" && entry.Role != "avatar" {
			continue
		}
		src := filepath.Join(stageRoot, filepath.FromSlash(entry.Path))
		dst := filepath.Join(botRoot, filepath.FromSlash(entry.Path))
		if !pathguard.IsStrictlyWithinRoot(stageRoot, src) || !pathguard.IsStrictlyWithinRoot(botRoot, dst) {
			return fmt.Errorf("%w: %s", pathguard.ErrTraversal, entry.Path)
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := pathguard.WriteFileAtomic(dst, raw, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func discoverExportMemoryTopics(botFolder string) []string {
	entries, err := os.ReadDir(filepath.Join(botFolder, "memory"))
	if err != nil {
		return nil
	}
	var topics []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		topic := strings.TrimSuffix(e.Name(), ".md")
		if home.ValidateSlug(topic) == nil {
			topics = append(topics, topic)
		}
	}
	sort.Strings(topics)
	return topics
}

func toBotRecord(b bots.Bot) rpcv1.BotRecord {
	return rpcv1.BotRecord{
		ID:                   b.ID,
		Slug:                 b.Slug,
		Name:                 b.Name,
		Agent:                b.Agent,
		Model:                b.Model,
		Effort:               b.Effort,
		PermissionMode:       b.PermissionMode,
		Folder:               b.Folder,
		AllowWorkerApprovals: b.AllowWorkerApprovals,
		CLIHomeOverrides:     b.CLIHomeOverrides,
		Paused:               b.Paused,
		LookAroundEnabled:    b.LookAroundEnabled,
		TidyUpEnabled:        b.TidyUpEnabled,
		SkillLearningEnabled: b.SkillLearningEnabled,
		TemplateID:           b.TemplateID,
	}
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
	case errors.Is(err, bots.ErrInvalidAgent),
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
	case errors.Is(err, triggers.ErrRoutineLimitExceeded):
		return &rpcv1.Error{Code: rpcv1.CodeResourceExhausted, Message: err.Error()}
	case errors.Is(err, control.ErrWorkerApprovalsDisabled),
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
	case errors.Is(err, bots.ErrBotSlugExists),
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
