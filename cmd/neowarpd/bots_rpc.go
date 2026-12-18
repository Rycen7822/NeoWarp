package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/groups"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/bots/items"
	"github.com/Rycen7822/NeoWarp/internal/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	methodBotRuntimeKeepAlive = "bot.runtime.keep_alive"
	methodBotOrchKeepalive    = "bot.orchestration.check.keepalive"
)

type botsService struct {
	db          *sql.DB
	manager     *bots.Manager
	items       *items.Store
	prWatch     *items.PRWatchStore
	orch        *control.Orchestrator
	uiCtrl      *control.UIActionController
	relay       *relay.BotToolRelay
	groupsStore *groups.Store
	groupsRT    *groups.Runtime
	proposals   *maintenance.SkillProposalStore

	relayMu     sync.Mutex
	relayOwners map[string]struct{}
	proposalMu  sync.Mutex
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
	s.revokeAndCloseRelay(context.Background())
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
	prStore := items.NewPRWatchStore(db, nil, nil)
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
	d.botsSvc = &botsService{
		db:          db,
		manager:     mgr,
		items:       itemStore,
		prWatch:     prStore,
		orch:        orch,
		uiCtrl:      uiCtrl,
		relay:       relay.NewBotToolRelay(rcfg),
		groupsStore: grpStore,
		groupsRT:    grpRT,
		proposals:   maintenance.NewSkillProposalStore(db, nil),
		relayOwners: make(map[string]struct{}),
	}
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

func (d *Daemon) registerBotsMethods() {
	d.server.Register(rpcv1.MethodBotCreate, d.handleBotCreate)
	d.server.Register(rpcv1.MethodBotList, d.handleBotList)
	d.server.Register(rpcv1.MethodBotGet, d.handleBotGet)
	d.server.Register(rpcv1.MethodBotUpdate, d.handleBotUpdate)
	d.server.Register(rpcv1.MethodBotDelete, d.handleBotDelete)
	d.server.Register(rpcv1.MethodBotRuntimeSuspend, d.handleBotRuntimeSuspend)
	d.server.Register(methodBotRuntimeKeepAlive, d.handleBotRuntimeKeepAlive)

	d.server.Register(rpcv1.MethodBotItemAdd, d.handleBotItemAdd)
	d.server.Register(rpcv1.MethodBotItemList, d.handleBotItemList)
	d.server.Register(rpcv1.MethodBotItemShow, d.handleBotItemShow)
	d.server.Register(rpcv1.MethodBotItemSet, d.handleBotItemSet)
	d.server.Register(rpcv1.MethodBotItemComment, d.handleBotItemComment)
	d.server.Register(rpcv1.MethodBotItemDone, d.handleBotItemDone)
	d.server.Register(rpcv1.MethodBotItemCancel, d.handleBotItemCancel)
	d.server.Register(rpcv1.MethodBotItemLink, d.handleBotItemLink)

	d.server.Register(rpcv1.MethodBotOrchRunCreate, d.handleBotOrchRunCreate)
	d.server.Register(rpcv1.MethodBotOrchWorkerStart, d.handleBotOrchWorkerStart)
	d.server.Register(rpcv1.MethodBotOrchWorkerShow, d.handleBotOrchWorkerShow)
	d.server.Register(rpcv1.MethodBotOrchWorkerRead, d.handleBotOrchWorkerRead)
	d.server.Register(rpcv1.MethodBotOrchWorkerList, d.handleBotOrchWorkerList)
	d.server.Register(rpcv1.MethodBotOrchWorkerStop, d.handleBotOrchWorkerStop)
	d.server.Register(rpcv1.MethodBotOrchWorkerAbandon, d.handleBotOrchWorkerAbandon)
	d.server.Register(rpcv1.MethodBotOrchWorkerRelease, d.handleBotOrchWorkerRelease)
	d.server.Register(rpcv1.MethodBotOrchWorkerKeepOpen, d.handleBotOrchWorkerKeepOpen)
	d.server.Register(rpcv1.MethodBotOrchWorkerDone, d.handleBotOrchWorkerDone)
	d.server.Register(rpcv1.MethodBotOrchSend, d.handleBotOrchSend)
	d.server.Register(rpcv1.MethodBotOrchCheck, d.handleBotOrchCheck)
	d.server.Register(rpcv1.MethodBotOrchReply, d.handleBotOrchReply)
	d.server.Register(rpcv1.MethodBotOrchInbox, d.handleBotOrchInbox)
	d.server.Register(rpcv1.MethodBotOrchGateCreate, d.handleBotOrchGateCreate)
	d.server.Register(rpcv1.MethodBotOrchGateResolve, d.handleBotOrchGateResolve)
	d.server.Register(rpcv1.MethodBotOrchGateList, d.handleBotOrchGateList)
	d.server.Register(rpcv1.MethodBotOrchApprove, d.handleBotOrchApprove)
	d.server.Register(rpcv1.MethodBotOrchDeny, d.handleBotOrchDeny)

	d.server.Register(rpcv1.MethodBotUIAction, d.handleBotUIAction)

	d.server.Register(rpcv1.MethodBotGroupCreate, d.handleBotGroupCreate)
	d.server.Register(rpcv1.MethodBotGroupList, d.handleBotGroupList)
	d.server.Register(rpcv1.MethodBotGroupSend, d.handleBotGroupSend)
	d.server.Register(rpcv1.MethodBotGroupStop, d.handleBotGroupStop)

	d.server.Register(rpcv1.MethodBotSkillProposalList, d.handleBotSkillProposalList)
	d.server.Register(rpcv1.MethodBotSkillProposalApprove, d.handleBotSkillProposalApprove)
	d.server.Register(rpcv1.MethodBotSkillProposalReject, d.handleBotSkillProposalReject)
}

func (d *Daemon) handleBotRuntimeSuspend(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Suspended *bool `json:"suspended,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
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
	var params struct {
		KeepAlive bool `json:"keep_alive"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	d.keepAlive.Store(params.KeepAlive)
	if !params.KeepAlive && d.engine != nil && d.server != nil {
		d.engine.SetAttachedClients(d.server.AttachedClients())
	}
	return map[string]any{"keep_alive": params.KeepAlive}, nil
}

func (d *Daemon) handleBotCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	var params struct {
		Slug                 string            `json:"slug"`
		Name                 string            `json:"name,omitempty"`
		Agent                string            `json:"agent"`
		Model                string            `json:"model,omitempty"`
		Effort               string            `json:"effort,omitempty"`
		PermissionMode       string            `json:"permission_mode,omitempty"`
		AllowWorkerApprovals bool              `json:"allow_worker_approvals,omitempty"`
		CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
		TemplateID           string            `json:"template_id,omitempty"`
		Soul                 string            `json:"soul,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	bot, err := svc.manager.Create(ctx, bots.CreateRequest{
		Slug:                 params.Slug,
		Name:                 params.Name,
		Agent:                params.Agent,
		Model:                params.Model,
		Effort:               params.Effort,
		PermissionMode:       params.PermissionMode,
		AllowWorkerApprovals: params.AllowWorkerApprovals,
		CLIHomeOverrides:     params.CLIHomeOverrides,
		TemplateID:           params.TemplateID,
		Soul:                 params.Soul,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return bot, nil
}

func (d *Daemon) handleBotList(ctx context.Context, _ json.RawMessage) (any, error) {
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	list, err := svc.manager.List(ctx)
	if err != nil {
		return nil, mapBotsError(err)
	}
	if list == nil {
		list = []bots.Bot{}
	}
	return map[string]any{"bots": list, "suspended": d.botsSuspended.Load()}, nil
}

func (d *Daemon) handleBotGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID string `json:"bot_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	bot, err := svc.manager.Get(ctx, params.BotID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return bot, nil
}

func (d *Daemon) handleBotUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	var params struct {
		BotID                string            `json:"bot_id"`
		Name                 *string           `json:"name,omitempty"`
		Agent                *string           `json:"agent,omitempty"`
		Model                *string           `json:"model,omitempty"`
		Effort               *string           `json:"effort,omitempty"`
		PermissionMode       *string           `json:"permission_mode,omitempty"`
		AllowWorkerApprovals *bool             `json:"allow_worker_approvals,omitempty"`
		CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
		ReplaceCLIOverrides  bool              `json:"replace_cli_overrides,omitempty"`
		Paused               *bool             `json:"paused,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	updated, err := svc.manager.Update(ctx, params.BotID, bots.UpdateRequest{
		Name:                 params.Name,
		Agent:                params.Agent,
		Model:                params.Model,
		Effort:               params.Effort,
		PermissionMode:       params.PermissionMode,
		AllowWorkerApprovals: params.AllowWorkerApprovals,
		CLIHomeOverrides:     params.CLIHomeOverrides,
		ReplaceCLIOverrides:  params.ReplaceCLIOverrides,
		Paused:               params.Paused,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return updated, nil
}

func (d *Daemon) handleBotDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	var params struct {
		BotID       string `json:"bot_id"`
		RemoveFiles bool   `json:"remove_files,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.BotID) == "" {
		return nil, invalidParamsErr(errors.New("bot_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	bot, err := svc.manager.Get(ctx, params.BotID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	svc.relay.Revoke(bot.ID)
	svc.relay.RevokeHostMCP(bot.ID)
	svc.relayMu.Lock()
	delete(svc.relayOwners, bot.ID)
	svc.relayMu.Unlock()
	if err := svc.manager.Delete(ctx, bot.ID, params.RemoveFiles); err != nil {
		return nil, mapBotsError(err)
	}
	return map[string]any{"ok": true, "bot_id": bot.ID}, nil
}

func (d *Daemon) handleBotItemAdd(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	item, err := svc.items.Add(ctx, items.AddRequest{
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
	if err != nil {
		return nil, mapBotsError(err)
	}
	return item, nil
}

func (d *Daemon) handleBotItemList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID         string             `json:"bot_id,omitempty"`
		Statuses      []items.ItemStatus `json:"statuses,omitempty"`
		IncludeClosed bool               `json:"include_closed,omitempty"`
		LinkRef       string             `json:"link_ref,omitempty"`
		Limit         int                `json:"limit,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	list, err := svc.items.List(ctx, items.ListFilter{
		BotID:         params.BotID,
		Statuses:      params.Statuses,
		IncludeClosed: params.IncludeClosed,
		LinkRef:       params.LinkRef,
		Limit:         params.Limit,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	if list == nil {
		list = []items.Item{}
	}
	return map[string]any{"items": list}, nil
}

func (d *Daemon) handleBotItemShow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ItemUID string `json:"item_uid"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	item, err := svc.items.Get(ctx, params.ItemUID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	events, err := svc.items.ListEvents(ctx, item.UID, 0, 100)
	if err != nil {
		return nil, mapBotsError(err)
	}
	links, err := svc.items.ListLinks(ctx, item.UID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return map[string]any{"item": item, "events": events, "links": links}, nil
}

func (d *Daemon) handleBotItemSet(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	updated, err := svc.items.Set(ctx, items.SetRequest{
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
	if err != nil {
		return nil, mapBotsError(err)
	}
	return updated, nil
}

func (d *Daemon) handleBotItemComment(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	var params struct {
		ItemUID   string      `json:"item_uid"`
		Text      string      `json:"text"`
		Why       string      `json:"why,omitempty"`
		Files     []string    `json:"files,omitempty"`
		Actor     items.Actor `json:"actor,omitempty"`
		QueueMail bool        `json:"queue_mail,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	ev, err := svc.items.Comment(ctx, items.CommentRequest{
		ItemUID:   params.ItemUID,
		Text:      params.Text,
		Why:       params.Why,
		Files:     params.Files,
		Actor:     params.Actor,
		QueueMail: params.QueueMail,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return ev, nil
}

func (d *Daemon) handleBotItemDone(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	item, err := svc.items.Done(ctx, params.ItemUID, params.ExpectedVersion, params.Note, params.Reason, params.Force, params.Actor)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return item, nil
}

func (d *Daemon) handleBotItemCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	item, err := svc.items.Cancel(ctx, params.ItemUID, params.ExpectedVersion, params.Reason, params.Force, params.Actor)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return item, nil
}

func (d *Daemon) handleBotItemLink(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	var params struct {
		ItemUID string            `json:"item_uid"`
		Links   []items.LinkInput `json:"links"`
		Actor   items.Actor       `json:"actor,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ItemUID) == "" {
		return nil, invalidParamsErr(errors.New("item_uid is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	links, err := svc.items.Link(ctx, params.ItemUID, params.Links, params.Actor)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return map[string]any{"links": links}, nil
}

func (d *Daemon) handleBotOrchRunCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	run, err := svc.orch.RunCreate(
		ctx, params.BotID, params.Objective, params.CoordinatorSessionID, params.CallerFingerprint, params.RequestID,
	)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return run, nil
}

func (d *Daemon) handleBotOrchWorkerStart(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	disp, err := svc.orch.WorkerStart(ctx, control.WorkerStartRequest{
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
	if err != nil {
		return nil, mapBotsError(err)
	}
	return disp, nil
}

func (d *Daemon) handleBotOrchWorkerShow(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID string `json:"dispatch_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	disp, err := svc.orch.WorkerShow(ctx, params.DispatchID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return disp, nil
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	out, err := svc.orch.WorkerRead(ctx, control.WorkerReadRequest{
		DispatchID: params.DispatchID,
		Source:     params.Source,
		Cursor:     params.Cursor,
		Limit:      params.Limit,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return out, nil
}

func (d *Daemon) handleBotOrchWorkerList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID  string                `json:"bot_id,omitempty"`
		RunID  string                `json:"run_id,omitempty"`
		States []control.WorkerState `json:"states,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	list, err := svc.orch.WorkerList(ctx, control.WorkerListFilter{
		BotID:  params.BotID,
		RunID:  params.RunID,
		States: params.States,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return map[string]any{"workers": list}, nil
}

func (d *Daemon) handleBotOrchWorkerStop(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID        string `json:"dispatch_id"`
		CallerFingerprint string `json:"caller_fingerprint,omitempty"`
		RequestID         string `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	disp, err := svc.orch.WorkerStop(ctx, params.DispatchID, params.CallerFingerprint, params.RequestID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return disp, nil
}

func (d *Daemon) handleBotOrchWorkerAbandon(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID        string `json:"dispatch_id"`
		CallerFingerprint string `json:"caller_fingerprint,omitempty"`
		RequestID         string `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	disp, err := svc.orch.WorkerAbandon(ctx, params.DispatchID, params.CallerFingerprint, params.RequestID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return disp, nil
}

func (d *Daemon) handleBotOrchWorkerRelease(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID        string `json:"dispatch_id"`
		CallerFingerprint string `json:"caller_fingerprint,omitempty"`
		RequestID         string `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	res, err := svc.orch.WorkerRelease(ctx, params.DispatchID, params.CallerFingerprint, params.RequestID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return res, nil
}

func (d *Daemon) handleBotOrchWorkerKeepOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		DispatchID        string `json:"dispatch_id"`
		CallerFingerprint string `json:"caller_fingerprint,omitempty"`
		RequestID         string `json:"request_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.DispatchID) == "" {
		return nil, invalidParamsErr(errors.New("dispatch_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	disp, err := svc.orch.WorkerKeepOpen(ctx, params.DispatchID, params.CallerFingerprint, params.RequestID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return disp, nil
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	res, err := svc.orch.SettleWorkerDone(ctx, control.WorkerDoneRequest{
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
	if err != nil {
		return nil, mapBotsError(err)
	}
	return res, nil
}

func (d *Daemon) handleBotOrchSend(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	msg, err := svc.orch.Send(ctx, control.SendRequest{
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
	if err != nil {
		return nil, mapBotsError(err)
	}
	return msg, nil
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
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
				_ = d.server.NotifyTopic(topic, methodBotOrchKeepalive, ev)
			}
		}
	}
	res, err := svc.orch.Check(checkCtx, control.CheckRequest{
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
	if err != nil {
		return nil, mapBotsError(err)
	}
	return res, nil
}

func (d *Daemon) handleBotOrchReply(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	msg, err := svc.orch.Reply(ctx, control.ReplyRequest{
		MessageID:         params.MessageID,
		FromHandle:        params.FromHandle,
		Body:              params.Body,
		CallerFingerprint: params.CallerFingerprint,
		RequestID:         params.RequestID,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return msg, nil
}

func (d *Daemon) handleBotOrchInbox(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RunID         string `json:"run_id,omitempty"`
		MailboxHandle string `json:"mailbox_handle,omitempty"`
		Limit         int    `json:"limit,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	msgs, err := svc.orch.Inbox(ctx, control.InboxFilter{
		RunID:         params.RunID,
		MailboxHandle: params.MailboxHandle,
		Limit:         params.Limit,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	if msgs == nil {
		msgs = []control.Message{}
	}
	return map[string]any{"messages": msgs}, nil
}

func (d *Daemon) handleBotOrchGateCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	gate, err := svc.orch.GateCreate(ctx, control.GateCreateRequest{
		RunID:             params.RunID,
		TaskID:            params.TaskID,
		FromHandle:        params.FromHandle,
		ToHandle:          params.ToHandle,
		Question:          params.Question,
		Options:           params.Options,
		CallerFingerprint: params.CallerFingerprint,
		RequestID:         params.RequestID,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return gate, nil
}

func (d *Daemon) handleBotOrchGateResolve(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	gate, err := svc.orch.GateResolve(ctx, control.GateResolveRequest{
		GateID:            params.GateID,
		Resolution:        params.Resolution,
		ResolvedBy:        params.ResolvedBy,
		CallerFingerprint: params.CallerFingerprint,
		RequestID:         params.RequestID,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return gate, nil
}

func (d *Daemon) handleBotOrchGateList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		RunID  string `json:"run_id,omitempty"`
		TaskID string `json:"task_id,omitempty"`
		Status string `json:"status,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	gates, err := svc.orch.GateList(ctx, control.GateListFilter{
		RunID:  params.RunID,
		TaskID: params.TaskID,
		Status: params.Status,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	if gates == nil {
		gates = []control.DecisionGate{}
	}
	return map[string]any{"gates": gates}, nil
}

func (d *Daemon) handleBotOrchApprove(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	return d.dispatchWorkerApproval(ctx, raw, true)
}

func (d *Daemon) handleBotOrchDeny(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	return d.dispatchWorkerApproval(ctx, raw, false)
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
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
	var res control.WorkerApprovalResult
	if approve {
		res, err = svc.orch.ApproveWorkerPrompt(ctx, req)
	} else {
		res, err = svc.orch.DenyWorkerPrompt(ctx, req)
	}
	if err != nil {
		return nil, mapBotsError(err)
	}
	return res, nil
}

func (d *Daemon) handleBotUIAction(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	outcome, err := svc.uiCtrl.Dispatch(ctx, req)
	if err != nil {
		return nil, mapBotsError(err)
	}
	return outcome, nil
}

func (d *Daemon) handleBotGroupCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	members := make([]string, 0, len(params.MemberBotIDs))
	seen := make(map[string]struct{}, len(params.MemberBotIDs))
	for _, m := range params.MemberBotIDs {
		bot, err := svc.manager.Get(ctx, strings.TrimSpace(m))
		if err != nil {
			return nil, mapBotsError(err)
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
	grp, err := svc.groupsStore.CreateGroup(ctx, groups.CreateGroupRequest{
		Slug:         slug,
		Name:         strings.TrimSpace(params.Name),
		MemberBotIDs: members,
		Topic:        strings.TrimSpace(params.Topic),
		ReplyMode:    params.ReplyMode,
	})
	if err != nil {
		return nil, mapBotsError(err)
	}
	return grp, nil
}

func (d *Daemon) handleBotGroupList(ctx context.Context, _ json.RawMessage) (any, error) {
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	list, err := svc.groupsStore.ListGroups(ctx)
	if err != nil {
		return nil, mapBotsError(err)
	}
	if list == nil {
		list = []groups.Group{}
	}
	return map[string]any{"groups": list}, nil
}

func (d *Daemon) handleBotGroupSend(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	senderKind := strings.TrimSpace(params.SenderKind)
	if senderKind == "" {
		senderKind = "owner"
	}
	switch senderKind {
	case "owner":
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
			return nil, mapBotsError(err)
		}
		return map[string]any{
			"group_id":         res.Message.GroupID,
			"message_id":       res.Message.ID,
			"message":          res.Message,
			"pending_handoffs": len(res.Queued),
			"queued":           res.Queued,
			"deduped":          res.Deduped,
		}, nil
	case "bot":
		if strings.TrimSpace(params.SenderID) == "" {
			return nil, invalidParamsErr(errors.New("sender_id is required for bot replies"))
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
			return nil, mapBotsError(err)
		}
		return map[string]any{
			"group_id":         res.Message.GroupID,
			"message_id":       res.Message.ID,
			"message":          res.Message,
			"pending_handoffs": len(res.Woken),
			"woken":            res.Woken,
			"stopped_by_owner": res.StoppedByOwner,
		}, nil
	default:
		return nil, invalidParamsErr(errors.New("sender_kind must be owner or bot"))
	}
}

func (d *Daemon) handleBotGroupStop(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		GroupID string `json:"group_id"`
		BotID   string `json:"bot_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.GroupID) == "" {
		return nil, invalidParamsErr(errors.New("group_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	res, err := svc.groupsRT.Stop(ctx, strings.TrimSpace(params.GroupID), strings.TrimSpace(params.BotID))
	if err != nil {
		return nil, mapBotsError(err)
	}
	return map[string]any{
		"ok":                 true,
		"group_id":           strings.TrimSpace(params.GroupID),
		"watermark_sequence": res.WatermarkSequence,
		"revision":           res.Revision,
		"canceled_pending":   len(res.CanceledPending),
		"canceled_bots":      res.CanceledBots,
	}, nil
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

func (d *Daemon) handleBotSkillProposalList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID  string `json:"bot_id,omitempty"`
		Status string `json:"status,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParamsErr(err)
		}
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	status := strings.TrimSpace(params.Status)
	if status == "" || status == "pending" {
		list, err := svc.proposals.ListPending(ctx, params.BotID)
		if err != nil {
			return nil, mapBotsError(err)
		}
		if list == nil {
			list = []maintenance.SkillProposal{}
		}
		return map[string]any{"proposals": list}, nil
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
			return nil, mapBotsError(err)
		}
		out = append(out, p)
	}
	return map[string]any{"proposals": out}, nil
}

func (d *Daemon) handleBotSkillProposalApprove(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	var params struct {
		ProposalID string `json:"proposal_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ProposalID) == "" {
		return nil, invalidParamsErr(errors.New("proposal_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	svc.proposalMu.Lock()
	defer svc.proposalMu.Unlock()

	prop, err := svc.proposals.Get(ctx, strings.TrimSpace(params.ProposalID))
	if err != nil {
		return nil, mapBotsError(err)
	}
	bot, err := svc.manager.Get(ctx, prop.BotID)
	if err != nil {
		return nil, mapBotsError(err)
	}
	updated, err := svc.proposals.ApproveProposal(ctx, prop.ID, bot.Folder)
	if err != nil {
		return nil, mapBotsError(err)
	}
	res := map[string]any{"proposal": updated}
	if updated.Operation != maintenance.SkillOpRemove {
		res["skill_path"] = filepath.Join(bot.Folder, "skills", updated.SkillName, "SKILL.md")
	}
	return res, nil
}

func (d *Daemon) handleBotSkillProposalReject(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.requireBotsActive(); err != nil {
		return nil, err
	}
	var params struct {
		ProposalID string `json:"proposal_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.ProposalID) == "" {
		return nil, invalidParamsErr(errors.New("proposal_id is required"))
	}
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	svc.proposalMu.Lock()
	defer svc.proposalMu.Unlock()

	updated, err := svc.proposals.RejectProposal(ctx, strings.TrimSpace(params.ProposalID))
	if err != nil {
		return nil, mapBotsError(err)
	}
	return map[string]any{"proposal": updated}, nil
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
		errors.Is(err, maintenance.ErrProposalNotFound):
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
		errors.Is(err, maintenance.ErrInvalidSkillProposal):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, items.ErrVersionConflict),
		errors.Is(err, groups.ErrRevisionConflict):
		return &rpcv1.Error{Code: rpcv1.CodeStaleRevision, Message: err.Error()}
	case errors.Is(err, control.ErrDeliveryFenced):
		return &rpcv1.Error{Code: rpcv1.CodeStaleFence, Message: err.Error()}
	case errors.Is(err, control.ErrWorkerApprovalsDisabled),
		errors.Is(err, control.ErrWorkerNotOwnedByBot),
		errors.Is(err, control.ErrHumanApprovalRequired),
		errors.Is(err, control.ErrStandingRuleForbidden),
		errors.Is(err, control.ErrUIActionDenied),
		errors.Is(err, control.ErrUnattendedL3Blocked),
		errors.Is(err, maintenance.ErrSkillPermissionEscalation),
		errors.Is(err, maintenance.ErrSkillContainsSecret),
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
		errors.Is(err, maintenance.ErrProposalAlreadyDecided):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	case errors.Is(err, control.ErrRendererUnavailable):
		return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: err.Error()}
	default:
		return mapPolicyError(err)
	}
}
