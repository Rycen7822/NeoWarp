package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type daemonBotRecord struct {
	ID                   string            `json:"id"`
	Slug                 string            `json:"slug"`
	Name                 string            `json:"name"`
	Agent                string            `json:"agent"`
	Model                string            `json:"model"`
	PermissionMode       string            `json:"permission_mode"`
	Folder               string            `json:"folder"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals"`
	LookAroundEnabled    bool              `json:"look_around_enabled"`
	TidyUpEnabled        bool              `json:"tidy_up_enabled"`
	SkillLearningEnabled bool              `json:"skill_learning_enabled"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides"`
	Paused               bool              `json:"paused"`
}

type daemonPendingApproval struct {
	RequestID     string `json:"request_id"`
	RunID         string `json:"run_id"`
	StepID        string `json:"step_id"`
	BotID         string `json:"bot_id"`
	Action        string `json:"action"`
	RequiredLevel string `json:"required_level"`
	Reason        string `json:"reason"`
	Preview       struct {
		Summary        string `json:"summary"`
		CommandPreview string `json:"command_preview"`
	} `json:"preview"`
}

type daemonBotDetails struct {
	rec       daemonBotRecord
	hasRec    bool
	itemsView []botsui.WorkItemView
	needs     []botsui.NeedRow
}

type daemonBotItem struct {
	UID          string `json:"uid"`
	BotID        string `json:"bot_id"`
	Number       int    `json:"number"`
	Version      int64  `json:"version"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	Status       string `json:"status"`
	Urgency      string `json:"urgency"`
	SnoozedUntil string `json:"snoozed_until"`
}

type daemonSkillProposal struct {
	ID        string `json:"id"`
	BotID     string `json:"bot_id"`
	SkillName string `json:"skill_name"`
	Summary   string `json:"summary"`
	ContentMD string `json:"content_md"`
	Status    string `json:"status"`
}

type shellDaemonBotActions struct {
	botsui.CallbackActions
	sh *Shell

	mu            sync.Mutex
	lastCreateReq *botsui.CreateBotRequest
	hydrating     bool
	hydrated      bool
}

func newShellDaemonBotActions(sh *Shell) *shellDaemonBotActions {
	return &shellDaemonBotActions{sh: sh}
}

func (a *shellDaemonBotActions) CreateBot(req botsui.CreateBotRequest) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil {
		return
	}
	reqCopy := req
	a.mu.Lock()
	a.lastCreateReq = &reqCopy
	a.mu.Unlock()

	mod := a.sh.ensureBotsModule()
	if mod == nil {
		return
	}
	botName := strings.TrimSpace(req.Name)
	if botName == "" {
		return
	}
	mod.State.Kickoff.Set(botsui.KickoffState{
		Active:       true,
		BotName:      botName,
		CreateStatus: botsui.KickoffRunning,
		StartStatus:  botsui.KickoffPending,
		FirstMsg:     botsui.KickoffPending,
	})
	a.sh.bumpBots()

	go a.runCreateBot(mod, reqCopy)
}

func (a *shellDaemonBotActions) RetryKickoff(_ string) {
	a.mu.Lock()
	req := a.lastCreateReq
	a.mu.Unlock()
	if req == nil {
		return
	}
	a.CreateBot(*req)
}

func (a *shellDaemonBotActions) runCreateBot(mod *botsui.Module, req botsui.CreateBotRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		a.failKickoff(mod, req.Name, botsui.KickoffFailed, botsui.KickoffPending, err)
		return
	}

	existingSlugs := a.listExistingSlugs(ctx, client)
	templateID := ""
	if req.Mode == "template" {
		templateID = strings.TrimSpace(req.TemplateID)
	}
	agent := strings.TrimSpace(req.Agent)
	if agent == "" {
		agent = "codex"
	}

	baseSlug := slugifyBotName(req.Name, templateID)
	var created daemonBotRecord
	var createErr error
	for attempt := 0; attempt < 25; attempt++ {
		slug := nextUniqueSlug(baseSlug, existingSlugs, attempt)
		params := map[string]any{
			"slug":        slug,
			"name":        strings.TrimSpace(req.Name),
			"agent":       agent,
			"model":       strings.TrimSpace(req.Model),
			"template_id": templateID,
			"soul":        strings.TrimSpace(req.Purpose),
		}
		if len(req.SelectedSkills) > 0 {
			params["selected_skills"] = append([]string(nil), req.SelectedSkills...)
		}
		createErr = client.Call(ctx, rpcv1.MethodBotCreate, params, &created)
		if createErr == nil {
			break
		}
		var rpcErr *rpcv1.Error
		if errors.As(createErr, &rpcErr) && rpcErr.Code == rpcv1.CodeOperationConflict {
			existingSlugs[slug] = true
			continue
		}
		break
	}
	if createErr != nil {
		a.failKickoff(mod, req.Name, botsui.KickoffFailed, botsui.KickoffPending, createErr)
		return
	}

	a.sh.postUI(func() {
		mod.State.Kickoff.Set(botsui.KickoffState{
			Active:       true,
			BotID:        created.ID,
			BotName:      created.Name,
			CreateStatus: botsui.KickoffDone,
			StartStatus:  botsui.KickoffRunning,
			FirstMsg:     botsui.KickoffPending,
		})
	})

	wsRoot := a.sh.activeWorkspaceRoot()
	if wsRoot == "" {
		wsRoot = created.Folder
	}
	defaultChatID := "bot-" + created.ID + "-default"
	_ = client.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            defaultChatID,
		"workspace_dir": wsRoot,
		"provider_kind": created.Agent,
		"title":         created.Name,
	}, nil)

	summaries, _ := a.fetchBotSummaries(ctx, client)
	settingsData := buildBotSettingsData(created)

	a.sh.postUI(func() {
		if a.sh.wb == nil || a.sh.wb.ade == nil || a.sh.wb.ade.BotsModule() != mod {
			return
		}
		if len(summaries) > 0 {
			mod.State.Bots.Set(summaries)
		} else {
			cur := append([]botsui.BotSummary(nil), mod.State.Bots.Peek()...)
			cur = append([]botsui.BotSummary{botSummaryFromRecord(created)}, cur...)
			mod.State.Bots.Set(cur)
		}
		mod.State.SelectedBotID.Set(created.ID)
		mod.State.Settings.Set(settingsData)
		mod.State.Kickoff.Set(botsui.KickoffState{
			Active:       false,
			BotID:        created.ID,
			BotName:      created.Name,
			CreateStatus: botsui.KickoffDone,
			StartStatus:  botsui.KickoffDone,
			FirstMsg:     botsui.KickoffDone,
		})
		mod.State.WizardOpen.Set(false)
		mod.State.ResetWizardDraft()
		mod.State.Notice.Set(fmt.Sprintf("Created bot %s", created.Name))
		a.sh.OpenBotHomePane(created.ID)
		a.sh.bumpBots()
	})
}

func (a *shellDaemonBotActions) failKickoff(
	mod *botsui.Module,
	botName string,
	createSt, startSt botsui.KickoffStepStatus,
	err error,
) {
	msg := err.Error()
	a.sh.postUI(func() {
		if a.sh.wb == nil || a.sh.wb.ade == nil || a.sh.wb.ade.BotsModule() != mod {
			return
		}
		mod.State.Kickoff.Set(botsui.KickoffState{
			Active:       true,
			BotName:      botName,
			CreateStatus: createSt,
			StartStatus:  startSt,
			FirstMsg:     botsui.KickoffPending,
			ErrorText:    msg,
		})
		a.sh.bumpBots()
	})
}

func (a *shellDaemonBotActions) OpenBotHome(botID string) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || !a.sh.BotsEnabled() {
		return
	}
	cleanID := strings.TrimSpace(botID)
	if cleanID == "" {
		return
	}
	go a.hydrateBotDetails(cleanID)
}

func (a *shellDaemonBotActions) OpenChiefOfStaff() {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || !a.sh.BotsEnabled() {
		return
	}
	go a.refreshChiefOfStaff()
}

func (a *shellDaemonBotActions) SaveBotSettings(data botsui.BotSettingsData) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || strings.TrimSpace(data.BotID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			a.setBotNotice("Save failed: " + err.Error())
			return
		}
		overrides := map[string]string{}
		if v := strings.TrimSpace(data.CodexHome); v != "" {
			overrides["codex"] = v
		}
		if v := strings.TrimSpace(data.PiAgentDir); v != "" {
			overrides["pi"] = v
		}
		if v := strings.TrimSpace(data.GeminiDir); v != "" {
			overrides["agy"] = v
		}
		params := map[string]any{
			"bot_id":                 data.BotID,
			"name":                   strings.TrimSpace(data.Name),
			"agent":                  strings.TrimSpace(data.Agent),
			"model":                  strings.TrimSpace(data.Model),
			"permission_mode":        strings.TrimSpace(data.PermissionMode),
			"allow_worker_approvals": data.AllowWorkerApprovals,
			"look_around_enabled":    data.LookAroundEnabled,
			"tidy_up_enabled":        data.TidyUpEnabled,
			"skill_learning_enabled": data.SkillLearningEnabled,
			"cli_home_overrides":     overrides,
			"replace_cli_overrides":  true,
			"paused":                 data.Paused,
		}
		var updated daemonBotRecord
		if err := client.Call(ctx, rpcv1.MethodBotUpdate, params, &updated); err != nil {
			a.setBotNotice("Save failed: " + err.Error())
			return
		}
		if updated.Folder != "" && strings.TrimSpace(data.SoulText) != "" {
			_ = pathguard.WriteFileAtomic(filepath.Join(updated.Folder, "SOUL.md"), []byte(data.SoulText), 0o600)
		}
		a.refreshBotsAndDetails(ctx, client, updated.ID)
		a.setBotNotice("Saved settings for " + updated.Name)
	}()
}

func (a *shellDaemonBotActions) ToggleBotPaused(botID string, paused bool) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || strings.TrimSpace(botID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			a.setBotNotice("Pause toggle failed: " + err.Error())
			return
		}
		if err := client.Call(ctx, rpcv1.MethodBotUpdate, map[string]any{
			"bot_id": botID,
			"paused": paused,
		}, nil); err != nil {
			a.setBotNotice("Pause toggle failed: " + err.Error())
			return
		}
		a.refreshBotsAndDetails(ctx, client, botID)
	}()
}

func (a *shellDaemonBotActions) DeleteBot(botID string) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || strings.TrimSpace(botID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			a.setBotNotice("Delete failed: " + err.Error())
			return
		}
		if err := client.Call(ctx, rpcv1.MethodBotDelete, map[string]any{
			"bot_id":       botID,
			"remove_files": true,
		}, nil); err != nil {
			a.setBotNotice("Delete failed: " + err.Error())
			return
		}
		summaries, _ := a.fetchBotSummaries(ctx, client)
		nextID := ""
		if len(summaries) > 0 {
			if mod := a.sh.wb.ade.BotsModule(); mod != nil {
				curSelected := mod.State.SelectedBotID.Peek()
				if curSelected != "" && curSelected != botID {
					for _, s := range summaries {
						if s.ID == curSelected {
							nextID = curSelected
							break
						}
					}
				}
			}
			if nextID == "" {
				nextID = summaries[0].ID
			}
		}
		var nextDetails daemonBotDetails
		if nextID != "" {
			nextDetails = a.fetchBotDetails(ctx, client, nextID)
		}
		a.sh.postUI(func() {
			mod := a.sh.wb.ade.BotsModule()
			if mod == nil {
				return
			}
			mod.State.Bots.Set(summaries)
			if len(summaries) == 0 {
				mod.State.SelectedBotID.Set("")
				mod.State.Settings.Set(botsui.BotSettingsData{})
				mod.State.WorkItems.Set(nil)
				mod.State.NeedsYou.Set(nil)
				mod.State.ActiveItemID.Set("")
			} else {
				mod.State.SelectedBotID.Set(nextID)
				if nextDetails.hasRec {
					mod.State.Settings.Set(buildBotSettingsData(nextDetails.rec))
					mod.State.WorkItems.Set(nextDetails.itemsView)
					mod.State.NeedsYou.Set(nextDetails.needs)
				} else {
					mod.State.Settings.Set(botsui.BotSettingsData{})
					mod.State.WorkItems.Set(nil)
					mod.State.NeedsYou.Set(nil)
				}
				mod.State.ActiveItemID.Set("")
			}
			mod.State.SettingsOpen.Set(false)
			mod.State.SettingsPage.Set("root")
			mod.State.Notice.Set("Bot deleted")
			a.sh.bumpBots()
		})
	}()
}

func (a *shellDaemonBotActions) ApproveSkillProposal(botID, proposalID string) {
	a.decideSkillProposal(botID, proposalID, rpcv1.MethodBotSkillProposalApprove)
}

func (a *shellDaemonBotActions) RejectSkillProposal(botID, proposalID string) {
	a.decideSkillProposal(botID, proposalID, rpcv1.MethodBotSkillProposalReject)
}

func (a *shellDaemonBotActions) decideSkillProposal(botID, proposalID, method string) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || strings.TrimSpace(proposalID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			a.setBotNotice("Proposal action failed: " + err.Error())
			return
		}
		if err := client.Call(ctx, method, map[string]any{"proposal_id": proposalID}, nil); err != nil {
			a.setBotNotice("Proposal action failed: " + err.Error())
			return
		}
		a.refreshBotsAndDetails(ctx, client, botID)
	}()
}

func (a *shellDaemonBotActions) ApproveNeed(botID, approvalID string) {
	a.resolveApprovalNeed(botID, approvalID, "approve", true)
}

func (a *shellDaemonBotActions) DenyNeed(botID, approvalID string) {
	a.resolveApprovalNeed(botID, approvalID, "deny", false)
}

func (a *shellDaemonBotActions) resolveApprovalNeed(botID, approvalID, decision string, singleUse bool) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || strings.TrimSpace(approvalID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			a.setBotNotice("Approval action failed: " + err.Error())
			return
		}
		params := map[string]any{
			"request_id": approvalID,
			"decision":   decision,
			"actor":      "owner",
		}
		if singleUse {
			params["single_use"] = true
		}
		if err := client.Call(ctx, rpcv1.MethodApprovalResolve, params, nil); err != nil {
			a.setBotNotice("Approval action failed: " + err.Error())
			return
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		if mod := a.sh.wb.ade.BotsModule(); mod != nil && mod.State.ChiefOfStaffOpen.Peek() {
			a.refreshChiefOfStaffWithClient(ctx, client)
		}
	}()
}

func (a *shellDaemonBotActions) ReplyWorkItem(botID, itemID, answer string) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || strings.TrimSpace(itemID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			a.setBotNotice("Reply failed: " + err.Error())
			return
		}
		if err := client.Call(ctx, rpcv1.MethodBotItemComment, map[string]any{
			"item_uid": itemID,
			"text":     strings.TrimSpace(answer),
			"actor":    map[string]any{"kind": "owner", "id": "owner"},
		}, nil); err != nil {
			a.setBotNotice("Reply failed: " + err.Error())
			return
		}
		a.refreshBotsAndDetails(ctx, client, botID)
	}()
}

func (a *shellDaemonBotActions) SnoozeWorkItem(botID, itemID, duration string) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || strings.TrimSpace(itemID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			a.setBotNotice("Snooze failed: " + err.Error())
			return
		}
		var shown struct {
			Item struct {
				Version int64 `json:"version"`
			} `json:"item"`
		}
		_ = client.Call(ctx, rpcv1.MethodBotItemShow, map[string]any{"item_uid": itemID}, &shown)
		until := time.Now().UTC().Add(parseSnoozeDuration(duration)).Format(time.RFC3339)
		params := map[string]any{
			"item_uid":      itemID,
			"snoozed_until": until,
			"actor":         map[string]any{"kind": "owner", "id": "owner"},
		}
		if shown.Item.Version > 0 {
			params["expected_version"] = shown.Item.Version
		}
		if err := client.Call(ctx, rpcv1.MethodBotItemSnooze, params, nil); err != nil {
			a.setBotNotice("Snooze failed: " + err.Error())
			return
		}
		a.refreshBotsAndDetails(ctx, client, botID)
	}()
}

func parseSnoozeDuration(raw string) time.Duration {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return time.Hour
	}
	if strings.HasSuffix(s, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour
		}
	}
	if strings.HasSuffix(s, "w") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "w")); err == nil && n > 0 {
			return time.Duration(n) * 7 * 24 * time.Hour
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return time.Hour
}

func (a *shellDaemonBotActions) maybeHydrateFromDisk() {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || !a.sh.BotsEnabled() {
		return
	}
	if !a.sh.wb.ade.DaemonConnected() && !hasPersistedBotDirs(a.sh.effectiveDataDir()) {
		return
	}
	a.mu.Lock()
	if a.hydrated || a.hydrating {
		a.mu.Unlock()
		return
	}
	a.hydrating = true
	a.mu.Unlock()

	go func() {
		ok := false
		defer func() {
			a.mu.Lock()
			a.hydrating = false
			if ok {
				a.hydrated = true
			}
			a.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			return
		}
		summaries, err := a.fetchBotSummaries(ctx, client)
		if err != nil {
			return
		}
		ok = true
		if len(summaries) > 0 {
			targetID := ""
			if mod := a.sh.wb.ade.BotsModule(); mod != nil {
				targetID = mod.State.SelectedBotID.Peek()
			}
			if targetID == "" {
				targetID = summaries[0].ID
			}
			a.refreshBotsAndDetails(ctx, client, targetID)
			return
		}
		a.sh.postUI(func() {
			mod := a.sh.wb.ade.BotsModule()
			if mod == nil {
				return
			}
			mod.State.Bots.Set(summaries)
			a.sh.bumpBots()
		})
	}()
}

func (a *shellDaemonBotActions) hydrateBotDetails(botID string) {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || !a.sh.BotsEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		return
	}
	a.refreshBotsAndDetails(ctx, client, botID)
}

func (a *shellDaemonBotActions) fetchBotDetails(ctx context.Context, client *ipc.Client, botID string) daemonBotDetails {
	cleanBotID := strings.TrimSpace(botID)
	if cleanBotID == "" {
		return daemonBotDetails{}
	}
	var out daemonBotDetails
	if err := client.Call(ctx, rpcv1.MethodBotGet, map[string]any{"bot_id": cleanBotID}, &out.rec); err == nil {
		out.hasRec = true
	}
	var itemListRes struct {
		Items []daemonBotItem `json:"items"`
	}
	_ = client.Call(ctx, rpcv1.MethodBotItemList, map[string]any{"bot_id": cleanBotID, "limit": 100}, &itemListRes)
	var propListRes struct {
		Proposals []daemonSkillProposal `json:"proposals"`
	}
	_ = client.Call(ctx, rpcv1.MethodBotSkillProposalList, map[string]any{"bot_id": cleanBotID, "status": "pending"}, &propListRes)
	pendingApprovals := a.fetchPendingApprovals(ctx, client)

	out.itemsView = make([]botsui.WorkItemView, 0, len(itemListRes.Items))
	out.needs = make([]botsui.NeedRow, 0, len(itemListRes.Items)+len(propListRes.Proposals)+len(pendingApprovals))
	for _, p := range pendingApprovals {
		if strings.TrimSpace(p.BotID) != cleanBotID {
			continue
		}
		out.needs = append(out.needs, needRowFromApproval(p, out.rec.Name))
	}
	for _, it := range itemListRes.Items {
		out.itemsView = append(out.itemsView, botsui.WorkItemView{
			ID:           it.UID,
			BotID:        it.BotID,
			Number:       it.Number,
			Title:        it.Title,
			Status:       it.Status,
			Urgency:      it.Urgency,
			Note:         it.Description,
			SnoozedUntil: it.SnoozedUntil,
		})
		if it.Status == "needs-you" {
			out.needs = append(out.needs, botsui.NeedRow{
				Key:        "item:" + it.UID,
				BotID:      it.BotID,
				BotName:    out.rec.Name,
				Kind:       botsui.NeedItem,
				Title:      it.Title,
				Detail:     it.Description,
				ItemID:     it.UID,
				ItemNumber: it.Number,
			})
		}
	}
	for _, p := range propListRes.Proposals {
		out.needs = append(out.needs, botsui.NeedRow{
			Key:           "prop:" + p.ID,
			BotID:         p.BotID,
			BotName:       out.rec.Name,
			Kind:          botsui.NeedSkillProposal,
			Title:         "Skill proposal: " + p.SkillName,
			Detail:        p.Summary,
			ProposalID:    p.ID,
			ProposalSkill: p.SkillName,
			ProposalDiff:  p.ContentMD,
		})
	}
	return out
}

func (a *shellDaemonBotActions) fetchPendingApprovals(ctx context.Context, client *ipc.Client) []daemonPendingApproval {
	var res struct {
		Approvals []daemonPendingApproval `json:"approvals"`
	}
	if err := client.Call(ctx, rpcv1.MethodApprovalList, map[string]any{}, &res); err != nil {
		return nil
	}
	return res.Approvals
}

func needRowFromApproval(p daemonPendingApproval, botName string) botsui.NeedRow {
	title := strings.TrimSpace(p.Preview.Summary)
	if title == "" {
		title = strings.TrimSpace(p.Action)
	}
	if title == "" {
		title = "Approval required"
	}
	return botsui.NeedRow{
		Key:         "appr:" + p.RequestID,
		BotID:       p.BotID,
		BotName:     botName,
		Kind:        botsui.NeedApproval,
		Approval:    true,
		Title:       title,
		Detail:      strings.TrimSpace(p.Reason),
		CommandChip: strings.TrimSpace(p.Preview.CommandPreview),
		ApprovalID:  p.RequestID,
	}
}

func (a *shellDaemonBotActions) refreshBotsAndDetails(ctx context.Context, client *ipc.Client, botID string) {
	summaries, _ := a.fetchBotSummaries(ctx, client)
	details := a.fetchBotDetails(ctx, client, botID)

	a.sh.postUI(func() {
		mod := a.sh.wb.ade.BotsModule()
		if mod == nil {
			return
		}
		if summaries != nil {
			mod.State.Bots.Set(summaries)
		}
		if details.hasRec && (mod.State.SelectedBotID.Peek() == "" || mod.State.SelectedBotID.Peek() == details.rec.ID) {
			if mod.State.SelectedBotID.Peek() == "" {
				mod.State.SelectedBotID.Set(details.rec.ID)
			}
			mod.State.Settings.Set(buildBotSettingsData(details.rec))
			mod.State.WorkItems.Set(details.itemsView)
			mod.State.NeedsYou.Set(details.needs)
		}
		a.sh.bumpBots()
	})
}

func (a *shellDaemonBotActions) refreshChiefOfStaff() {
	if a.sh == nil || a.sh.wb == nil || a.sh.wb.ade == nil || !a.sh.BotsEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		return
	}
	a.refreshChiefOfStaffWithClient(ctx, client)
}

func (a *shellDaemonBotActions) refreshChiefOfStaffWithClient(ctx context.Context, client *ipc.Client) {
	summaries, _ := a.fetchBotSummaries(ctx, client)
	botNames := make(map[string]string, len(summaries))
	for _, b := range summaries {
		botNames[b.ID] = b.Name
	}
	var itemListRes struct {
		Items []daemonBotItem `json:"items"`
	}
	_ = client.Call(ctx, rpcv1.MethodBotItemList, map[string]any{"include_closed": true, "limit": 100}, &itemListRes)
	pendingApprovals := a.fetchPendingApprovals(ctx, client)

	var digest botsui.ChiefOfStaffDigest
	for _, p := range pendingApprovals {
		digest.Needs = append(digest.Needs, needRowFromApproval(p, botNames[p.BotID]))
	}
	for _, it := range itemListRes.Items {
		name := botNames[it.BotID]
		entry := botsui.DigestEntry{
			ID:      it.UID,
			BotID:   it.BotID,
			BotName: name,
			Title:   it.Title,
			Detail:  it.Description,
			ItemID:  it.UID,
		}
		switch it.Status {
		case "needs-you":
			digest.Needs = append(digest.Needs, botsui.NeedRow{
				Key:        "item:" + it.UID,
				BotID:      it.BotID,
				BotName:    name,
				Kind:       botsui.NeedItem,
				Title:      it.Title,
				Detail:     it.Description,
				ItemID:     it.UID,
				ItemNumber: it.Number,
			})
			digest.Now = append(digest.Now, entry)
		case "in-progress":
			digest.BeingHandled = append(digest.BeingHandled, entry)
		case "waiting":
			digest.Today = append(digest.Today, entry)
		case "done":
			digest.Done = append(digest.Done, entry)
		}
	}
	a.sh.postUI(func() {
		mod := a.sh.wb.ade.BotsModule()
		if mod == nil {
			return
		}
		mod.State.ChiefOfStaff.Set(digest)
		a.sh.bumpBots()
	})
}

func (a *shellDaemonBotActions) listExistingSlugs(ctx context.Context, client *ipc.Client) map[string]bool {
	out := make(map[string]bool)
	var res struct {
		Bots []daemonBotRecord `json:"bots"`
	}
	if err := client.Call(ctx, rpcv1.MethodBotList, map[string]any{}, &res); err == nil {
		for _, b := range res.Bots {
			out[b.Slug] = true
		}
	}
	return out
}

func (a *shellDaemonBotActions) fetchBotSummaries(ctx context.Context, client *ipc.Client) ([]botsui.BotSummary, error) {
	var res struct {
		Bots []daemonBotRecord `json:"bots"`
	}
	if err := client.Call(ctx, rpcv1.MethodBotList, map[string]any{}, &res); err != nil {
		return nil, err
	}
	out := make([]botsui.BotSummary, 0, len(res.Bots))
	for _, b := range res.Bots {
		out = append(out, botSummaryFromRecord(b))
	}
	return out, nil
}

func (a *shellDaemonBotActions) setBotNotice(text string) {
	a.sh.postUI(func() {
		if a.sh.wb == nil || a.sh.wb.ade == nil {
			return
		}
		if mod := a.sh.wb.ade.BotsModule(); mod != nil {
			mod.State.Notice.Set(text)
		}
	})
}

func botSummaryFromRecord(b daemonBotRecord) botsui.BotSummary {
	return botsui.BotSummary{
		ID:     b.ID,
		Slug:   b.Slug,
		Name:   b.Name,
		Agent:  b.Agent,
		Model:  b.Model,
		Paused: b.Paused,
		Chats: []botsui.BotChatNode{{
			ID:        "default",
			Title:     "Main chat",
			IsDefault: true,
		}},
	}
}

func buildBotSettingsData(b daemonBotRecord) botsui.BotSettingsData {
	soulText := ""
	memText := ""
	if b.Folder != "" {
		if raw, err := os.ReadFile(filepath.Join(b.Folder, "SOUL.md")); err == nil {
			soulText = string(raw)
		}
		if raw, err := os.ReadFile(filepath.Join(b.Folder, "MEMORY.md")); err == nil {
			memText = string(raw)
		}
	}
	return botsui.BotSettingsData{
		BotID:                b.ID,
		Name:                 b.Name,
		Agent:                b.Agent,
		Model:                b.Model,
		PermissionMode:       b.PermissionMode,
		CodexHome:            b.CLIHomeOverrides["codex"],
		PiAgentDir:           b.CLIHomeOverrides["pi"],
		GeminiDir:            b.CLIHomeOverrides["agy"],
		AllowWorkerApprovals: b.AllowWorkerApprovals,
		LookAroundEnabled:    b.LookAroundEnabled,
		TidyUpEnabled:        b.TidyUpEnabled,
		SkillLearningEnabled: b.SkillLearningEnabled,
		SoulText:             soulText,
		MemoryText:           memText,
		Paused:               b.Paused,
	}
}

func slugifyRaw(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func isWindowsReservedBotSlug(slug string) bool {
	switch strings.ToUpper(slug) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func slugifyBotName(name, fallback string) string {
	slug := slugifyRaw(name)
	if slug == "" {
		slug = slugifyRaw(fallback)
	}
	if slug == "" {
		return "bot"
	}
	if isWindowsReservedBotSlug(slug) {
		return slug + "-bot"
	}
	return slug
}

func nextUniqueSlug(base string, existing map[string]bool, attempt int) string {
	if attempt == 0 && !existing[base] {
		return base
	}
	for n := max(2, attempt+1); n < 1000; n++ {
		cand := fmt.Sprintf("%s-%d", base, n)
		if !existing[cand] {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d", base, time.Now().UnixNano()%100000)
}

func hasPersistedBotDirs(dataDir string) bool {
	if strings.TrimSpace(dataDir) == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "bots"))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			return true
		}
	}
	return false
}

func (sh *Shell) effectiveDataDir() string {
	if d := strings.TrimSpace(sh.cfg.DataDir); d != "" {
		return d
	}
	if resolved, err := config.ResolveDataDir(); err == nil {
		return strings.TrimSpace(resolved)
	}
	return ""
}

func (sh *Shell) effectiveChatWorkspaceDir() string {
	if root := sh.activeWorkspaceRoot(); root != "" {
		return root
	}
	if d := sh.effectiveDataDir(); d != "" {
		return d
	}
	if cwd, err := os.Getwd(); err == nil && strings.TrimSpace(cwd) != "" {
		return cwd
	}
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return "."
}

func (sh *Shell) hydrateChatHistoryAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	client := sh.wb.ade.DaemonClient()
	if client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var page struct {
		HasMoreBefore  bool  `json:"has_more_before"`
		BeforeSequence int64 `json:"before_sequence"`
		Items          []struct {
			ItemID         string `json:"item_id"`
			TurnItemID     string `json:"turn_item_id"`
			Kind           string `json:"kind"`
			Role           string `json:"role"`
			LifecycleState string `json:"lifecycle_state"`
			PayloadJSON    string `json:"payload_json"`
		} `json:"items"`
	}
	if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": sess.SessionID}, &page); err != nil {
		return
	}
	if len(page.Items) == 0 {
		return
	}
	rows := make([]*chatui.MessageRow, 0, len(page.Items))
	for _, it := range page.Items {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal([]byte(it.PayloadJSON), &p)
		role := chatui.RoleAssistant
		switch it.Role {
		case "user":
			role = chatui.RoleUser
		case "system":
			role = chatui.RoleSystem
		case "tool":
			role = chatui.RoleTool
		case "reasoning":
			role = chatui.RoleReasoning
		}
		row := chatui.NewMessageRow(it.ItemID, it.TurnItemID, role, p.Text, false)
		if it.LifecycleState == "failed" {
			row.ReportsFailure = true
		}
		rows = append(rows, row)
	}
	cursor := ""
	if page.BeforeSequence > 0 {
		cursor = fmt.Sprintf("%d", page.BeforeSequence)
	}
	update := func() {
		sess.PrependHistory(rows, page.HasMoreBefore, cursor)
	}
	if !sess.Post(update) {
		sh.postUI(update)
	}
}

func (sh *Shell) sendChatPayload(sess *chatui.SessionState, payload chatui.SendPayload) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	text := strings.TrimSpace(payload.Text)
	if text == "" {
		return
	}
	msgID := fmt.Sprintf("u-%d", time.Now().UnixNano())
	userRow := chatui.NewMessageRow(msgID, "", chatui.RoleUser, text, false)
	sess.AppendRow(userRow)
	sess.ClearReplyTarget()
	sess.ClearSelectionQuote()
	sess.Notice.Set("")
	sess.Busy.Set(true)
	sess.ActivityLine.Set("Sending…")
	sess.ScrollToEnd()

	go sh.dispatchChatPayloadAsync(sess, msgID, text, payload)
}

func (sh *Shell) dispatchChatPayloadAsync(
	sess *chatui.SessionState,
	msgID, text string,
	payload chatui.SendPayload,
) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		sh.failChatSendUI(sess, "Daemon unavailable: "+err.Error())
		return
	}

	provider := strings.TrimSpace(sess.AgentID.Peek())
	if provider == "" {
		provider = sh.Settings().EffectiveChatDefaultAgent()
	}
	if provider == "" {
		provider = "codex"
	}
	wsRoot := sh.effectiveChatWorkspaceDir()

	if err := ensureRemoteChatSession(ctx, client, sess.SessionID, wsRoot, provider, sess.Title.Peek()); err != nil {
		sh.failChatSendUI(sess, "Create chat session failed: "+err.Error())
		return
	}
	_ = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sess.SessionID}, nil)

	method := rpcv1.MethodChatSessionSend
	mode := "queue"
	if payload.Mode == chatui.DeliverySteer {
		method = rpcv1.MethodChatSessionSteer
		mode = "steer"
	}
	sendParams := map[string]any{
		"session_id":      sess.SessionID,
		"message_id":      msgID,
		"text":            text,
		"mode":            mode,
		"permission_mode": string(payload.PermissionMode),
		"model":           strings.TrimSpace(payload.ModelID),
		"effort":          strings.TrimSpace(payload.Effort),
		"fast":            payload.FastMode,
		"plan_mode":       payload.PlanMode,
	}
	var sendRes struct {
		Admission struct {
			Outcome string `json:"outcome"`
		} `json:"admission"`
	}
	if err := client.Call(ctx, method, sendParams, &sendRes); err != nil {
		sh.failChatSendUI(sess, "Send failed: "+err.Error())
		return
	}
	if sendRes.Admission.Outcome == "queued" {
		sh.refreshChatQueueUI(ctx, client, sess)
	}
}

func ensureRemoteChatSession(ctx context.Context, client *ipc.Client, sessionID, wsRoot, provider, title string) error {
	err := client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sessionID}, nil)
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) && rpcErr.Code != rpcv1.CodeNotFound {
		return err
	}
	err = client.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            sessionID,
		"workspace_dir": wsRoot,
		"provider_kind": provider,
		"title":         title,
	}, nil)
	if err != nil {
		var cerr *rpcv1.Error
		if errors.As(err, &cerr) && cerr.Code == rpcv1.CodeOperationConflict {
			return nil
		}
		return err
	}
	return nil
}

func (sh *Shell) failChatSendUI(sess *chatui.SessionState, msg string) {
	update := func() {
		sess.Busy.Set(false)
		sess.ActivityLine.Set("")
		sess.Notice.Set(msg)
	}
	if !sess.Post(update) {
		sh.postUI(update)
	}
}

func (sh *Shell) refreshChatQueueUI(ctx context.Context, client *ipc.Client, sess *chatui.SessionState) string {
	var qRes struct {
		QueueRevision string `json:"queue_revision"`
		Cards         []struct {
			MessageID    string `json:"message_id"`
			State        string `json:"state"`
			DeliveryMode string `json:"delivery_mode"`
			HoldReason   string `json:"hold_reason"`
			TargetAgent  string `json:"target_agent"`
			PayloadJSON  string `json:"payload_json"`
		} `json:"cards"`
	}
	if err := client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": sess.SessionID}, &qRes); err != nil {
		return ""
	}
	items := make([]chatui.QueuedMessage, 0, len(qRes.Cards))
	for _, c := range qRes.Cards {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal([]byte(c.PayloadJSON), &p)
		items = append(items, chatui.QueuedMessage{
			ID:           c.MessageID,
			Text:         p.Text,
			TargetAgent:  c.TargetAgent,
			DeliveryMode: chatui.DeliveryMode(c.DeliveryMode),
			State:        c.State,
			HoldReason:   c.HoldReason,
		})
	}
	rev := strings.TrimSpace(qRes.QueueRevision)
	update := func() {
		sess.Queue.Set(items)
		if sess.QueueRevision != nil {
			sess.QueueRevision.Set(rev)
		}
	}
	if !sess.Post(update) {
		sh.postUI(update)
	}
	return rev
}

func (sh *Shell) sendAllQueuedChatAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			sh.failChatSendUI(sess, "Queue action failed: "+err.Error())
			return
		}
		rev := ""
		if sess.QueueRevision != nil {
			rev = strings.TrimSpace(sess.QueueRevision.Peek())
		}
		if rev == "" {
			var qRes struct {
				QueueRevision string `json:"queue_revision"`
			}
			if err := client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": sess.SessionID}, &qRes); err != nil {
				sh.failChatSendUI(sess, "Queue action failed: "+err.Error())
				return
			}
			rev = strings.TrimSpace(qRes.QueueRevision)
		}
		if err := client.Call(ctx, rpcv1.MethodChatQueueSendAll, map[string]any{
			"session_id":        sess.SessionID,
			"expected_revision": rev,
		}, nil); err != nil {
			sh.failChatSendUI(sess, "Queue action failed: "+err.Error())
			return
		}
		sh.refreshChatQueueUI(ctx, client, sess)
	}()
}

func (sh *Shell) stopChatSessionAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sess.Busy.Set(false)
	sess.ActivityLine.Set("")
	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Call(ctx, rpcv1.MethodChatSessionStop, map[string]any{"session_id": sess.SessionID}, nil)
	}()
}

func (sh *Shell) chatQueueActionAsync(sess *chatui.SessionState, method string, params map[string]any) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			sh.failChatSendUI(sess, "Queue action failed: "+err.Error())
			return
		}
		if err := client.Call(ctx, method, params, nil); err != nil {
			sh.failChatSendUI(sess, "Queue action failed: "+err.Error())
			return
		}
		sh.refreshChatQueueUI(ctx, client, sess)
	}()
}

func (sh *Shell) rewindChatSessionAsync(sess *chatui.SessionState, messageID string) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil || strings.TrimSpace(messageID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			return
		}
		if err := client.Call(ctx, rpcv1.MethodChatSessionRewind, map[string]any{
			"session_id": sess.SessionID,
			"item_id":    messageID,
		}, nil); err != nil {
			sh.failChatSendUI(sess, "Rewind failed: "+err.Error())
			return
		}
		update := func() {
			sess.RemoveRowsAfter(messageID, false)
		}
		if !sess.Post(update) {
			sh.postUI(update)
		}
	}()
}
