package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type daemonBotDetails struct {
	rec          rpcv1.BotRecord
	hasRec       bool
	itemsView    []botsui.WorkItemView
	needs        []botsui.NeedRow
	upcoming     []botsui.UpcomingAutomation
	hasSchedules bool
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

func (a *shellDaemonBotActions) ready() bool {
	return a.sh != nil && a.sh.wb != nil && a.sh.wb.ade != nil
}

func (a *shellDaemonBotActions) runDaemonAction(errPrefix string, fn func(context.Context, *ipc.Client) error) {
	if !a.ready() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err == nil {
			err = fn(ctx, client)
		}
		if err != nil {
			a.setBotNotice(errPrefix + err.Error())
		}
	}()
}

func (a *shellDaemonBotActions) CreateBot(req botsui.CreateBotRequest) {
	if !a.ready() {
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
	if botName == "" && req.Mode == "import" && strings.TrimSpace(req.ImportSource) != "" {
		if plan := mod.State.ImportPlan.Peek(); plan != nil && strings.TrimSpace(plan.ProposedName) != "" {
			botName = strings.TrimSpace(plan.ProposedName)
		} else {
			_, rootDir := parseImportSource(req.ImportSource, nil)
			botName = strings.TrimSpace(filepath.Base(rootDir))
		}
		reqCopy.Name = botName
	}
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
	isImport := req.Mode == "import" && strings.TrimSpace(req.ImportSource) != ""
	var importApp, importRoot string
	if isImport {
		importApp, importRoot = parseImportSource(req.ImportSource, mod.State.ImportPlan.Peek())
	}

	baseSlug := slugifyBotName(req.Name, templateID)
	var created rpcv1.BotRecord
	var createErr error
	for attempt := 0; attempt < 25; attempt++ {
		slug := nextUniqueSlug(baseSlug, existingSlugs, attempt)
		if isImport {
			var importRes rpcv1.BotImportExecuteResult
			params := rpcv1.BotImportExecuteParams{
				App:     importApp,
				RootDir: importRoot,
				Slug:    slug,
				Name:    strings.TrimSpace(req.Name),
				Agent:   agent,
				Model:   strings.TrimSpace(req.Model),
			}
			createErr = client.Call(ctx, rpcv1.MethodBotImportExecute, params, &importRes)
			if createErr == nil {
				created = importRes.Bot
				if strings.TrimSpace(created.Name) == "" {
					created.Name = strings.TrimSpace(req.Name)
				}
				break
			}
		} else {
			params := rpcv1.BotCreateParams{
				Slug:           slug,
				Name:           strings.TrimSpace(req.Name),
				Agent:          agent,
				Model:          strings.TrimSpace(req.Model),
				TemplateID:     templateID,
				Soul:           strings.TrimSpace(req.Purpose),
				SelectedSkills: append([]string(nil), req.SelectedSkills...),
			}
			createErr = client.Call(ctx, rpcv1.MethodBotCreate, params, &created)
			if createErr == nil {
				break
			}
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
		noticeText := fmt.Sprintf("Created bot %s", created.Name)
		if isImport {
			noticeText = fmt.Sprintf("Imported bot %s", created.Name)
		}
		mod.State.Notice.Set(noticeText)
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
	if !a.ready() || !a.sh.BotsEnabled() {
		return
	}
	cleanID := strings.TrimSpace(botID)
	if cleanID == "" {
		return
	}
	go a.hydrateBotDetails(cleanID)
}

func (a *shellDaemonBotActions) OpenChiefOfStaff() {
	if !a.ready() || !a.sh.BotsEnabled() {
		return
	}
	go a.refreshChiefOfStaff()
}

func (a *shellDaemonBotActions) SaveBotSettings(data botsui.BotSettingsData) {
	if strings.TrimSpace(data.BotID) == "" {
		return
	}
	a.runDaemonAction("Save failed: ", func(ctx context.Context, client *ipc.Client) error {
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
		name := strings.TrimSpace(data.Name)
		agent := strings.TrimSpace(data.Agent)
		model := strings.TrimSpace(data.Model)
		perm := strings.TrimSpace(data.PermissionMode)
		params := rpcv1.BotUpdateParams{
			BotID:                data.BotID,
			Name:                 &name,
			Agent:                &agent,
			Model:                &model,
			PermissionMode:       &perm,
			AllowWorkerApprovals: &data.AllowWorkerApprovals,
			LookAroundEnabled:    &data.LookAroundEnabled,
			TidyUpEnabled:        &data.TidyUpEnabled,
			SkillLearningEnabled: &data.SkillLearningEnabled,
			CLIHomeOverrides:     overrides,
			ReplaceCLIOverrides:  true,
			Paused:               &data.Paused,
		}
		var updated rpcv1.BotRecord
		if err := client.Call(ctx, rpcv1.MethodBotUpdate, params, &updated); err != nil {
			return err
		}
		if updated.Folder != "" && strings.TrimSpace(data.SoulText) != "" {
			_ = pathguard.WriteFileAtomic(filepath.Join(updated.Folder, "SOUL.md"), []byte(data.SoulText), 0o600)
		}
		a.refreshBotsAndDetails(ctx, client, updated.ID)
		a.setBotNotice("Saved settings for " + updated.Name)
		return nil
	})
}

func (a *shellDaemonBotActions) ToggleBotPaused(botID string, paused bool) {
	if strings.TrimSpace(botID) == "" {
		return
	}
	a.runDaemonAction("Pause toggle failed: ", func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
			BotID:  botID,
			Paused: &paused,
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		return nil
	})
}

func (a *shellDaemonBotActions) DeleteBot(botID string) {
	if strings.TrimSpace(botID) == "" {
		return
	}
	a.runDaemonAction("Delete failed: ", func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotDelete, rpcv1.BotDeleteParams{
			BotID:       botID,
			RemoveFiles: true,
		}, nil); err != nil {
			return err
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
			mod.State.SelectedBotID.Set(nextID)
			if nextID != "" && nextDetails.hasRec {
				mod.State.Settings.Set(buildBotSettingsData(nextDetails.rec))
				mod.State.WorkItems.Set(nextDetails.itemsView)
				mod.State.NeedsYou.Set(nextDetails.needs)
				if nextDetails.hasSchedules {
					mod.State.Upcoming.Set(nextDetails.upcoming)
				} else {
					mod.State.Upcoming.Set(nil)
				}
			} else {
				mod.State.Settings.Set(botsui.BotSettingsData{})
				mod.State.WorkItems.Set(nil)
				mod.State.NeedsYou.Set(nil)
				mod.State.Upcoming.Set(nil)
			}
			mod.State.ActiveItemID.Set("")
			mod.State.SettingsOpen.Set(false)
			mod.State.SettingsPage.Set("root")
			mod.State.Notice.Set("Bot deleted")
			a.sh.bumpBots()
		})
		return nil
	})
}

func (a *shellDaemonBotActions) ApproveSkillProposal(botID, proposalID string) {
	a.decideSkillProposal(botID, proposalID, rpcv1.MethodBotSkillProposalApprove)
}

func (a *shellDaemonBotActions) RejectSkillProposal(botID, proposalID string) {
	a.decideSkillProposal(botID, proposalID, rpcv1.MethodBotSkillProposalReject)
}

func (a *shellDaemonBotActions) decideSkillProposal(botID, proposalID, method string) {
	if strings.TrimSpace(proposalID) == "" {
		return
	}
	a.runDaemonAction("Proposal action failed: ", func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, method, rpcv1.BotSkillProposalIDParams{ProposalID: proposalID}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		return nil
	})
}

func (a *shellDaemonBotActions) ApproveNeed(botID, approvalID string) {
	a.resolveApprovalNeed(botID, approvalID, "approve", true)
}

func (a *shellDaemonBotActions) DenyNeed(botID, approvalID string) {
	a.resolveApprovalNeed(botID, approvalID, "deny", false)
}

func (a *shellDaemonBotActions) resolveApprovalNeed(botID, approvalID, decision string, singleUse bool) {
	if strings.TrimSpace(approvalID) == "" {
		return
	}
	a.runDaemonAction("Approval action failed: ", func(ctx context.Context, client *ipc.Client) error {
		params := rpcv1.ApprovalResolveParams{
			RequestID: approvalID,
			Decision:  decision,
			Actor:     "owner",
			SingleUse: singleUse,
		}
		if err := client.Call(ctx, rpcv1.MethodApprovalResolve, params, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		if mod := a.sh.wb.ade.BotsModule(); mod != nil && mod.State.ChiefOfStaffOpen.Peek() {
			a.refreshChiefOfStaffWithClient(ctx, client)
		}
		return nil
	})
}

func (a *shellDaemonBotActions) ReplyWorkItem(botID, itemID, answer string) {
	if strings.TrimSpace(itemID) == "" {
		return
	}
	a.runDaemonAction("Reply failed: ", func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotItemComment, rpcv1.BotItemCommentParams{
			ItemUID: itemID,
			Text:    strings.TrimSpace(answer),
			Actor:   rpcv1.BotActor{Kind: "owner", ID: "owner"},
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		return nil
	})
}

func (a *shellDaemonBotActions) SnoozeWorkItem(botID, itemID, duration string) {
	if strings.TrimSpace(itemID) == "" {
		return
	}
	a.runDaemonAction("Snooze failed: ", func(ctx context.Context, client *ipc.Client) error {
		var shown rpcv1.BotItemShowResult
		_ = client.Call(ctx, rpcv1.MethodBotItemShow, rpcv1.BotItemShowParams{ItemUID: itemID}, &shown)
		until := time.Now().UTC().Add(parseSnoozeDuration(duration)).Format(time.RFC3339)
		params := rpcv1.BotItemSnoozeParams{
			ItemUID:         itemID,
			SnoozedUntil:    until,
			ExpectedVersion: shown.Item.Version,
			Actor:           rpcv1.BotActor{Kind: "owner", ID: "owner"},
		}
		if err := client.Call(ctx, rpcv1.MethodBotItemSnooze, params, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		return nil
	})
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

func (a *shellDaemonBotActions) TriggerLookNow(botID string) {
	cleanID := strings.TrimSpace(botID)
	if cleanID == "" {
		return
	}
	a.runDaemonAction("Look around failed: ", func(ctx context.Context, client *ipc.Client) error {
		var res rpcv1.BotLookAroundRunResult
		if err := client.Call(
			ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{BotID: cleanID}, &res,
		); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanID)
		a.setBotNotice(formatLookAroundNotice(res))
		return nil
	})
}

func formatLookAroundNotice(res rpcv1.BotLookAroundRunResult) string {
	status := strings.TrimSpace(res.Status)
	detail := strings.TrimSpace(res.Summary)
	if detail == "" {
		detail = strings.TrimSpace(res.Reason)
	}
	switch {
	case status != "" && detail != "":
		return fmt.Sprintf("Look around (%s): %s", status, detail)
	case detail != "":
		return "Look around: " + detail
	case status != "":
		return "Look around: " + status
	case res.Quiet:
		return "Look around: quiet"
	default:
		return "Look around complete"
	}
}

func (a *shellDaemonBotActions) maybeHydrateFromDisk() {
	if !a.ready() || !a.sh.BotsEnabled() {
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
		mod := a.sh.wb.ade.BotsModule()
		a.hydrateImportPlan(ctx, client, mod)
		if len(summaries) > 0 {
			targetID := ""
			if mod != nil {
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

func (a *shellDaemonBotActions) hydrateImportPlan(ctx context.Context, client *ipc.Client, mod *botsui.Module) {
	if client == nil || mod == nil || mod.State == nil || mod.State.ImportPlan.Peek() != nil {
		return
	}
	var detectRes rpcv1.BotImportDetectResult
	if err := client.Call(ctx, rpcv1.MethodBotImportDetect, rpcv1.BotImportDetectParams{}, &detectRes); err != nil {
		return
	}
	if len(detectRes.Sources) == 0 {
		return
	}
	src := detectRes.Sources[0]
	var planRes rpcv1.BotImportPlanResult
	if err := client.Call(ctx, rpcv1.MethodBotImportPlan, rpcv1.BotImportPlanParams{
		App:     src.App,
		Label:   src.Label,
		RootDir: src.RootDir,
	}, &planRes); err != nil {
		return
	}
	sourceKind := strings.TrimSpace(planRes.SourceKind)
	if sourceKind == "" {
		sourceKind = strings.TrimSpace(src.App)
	}
	sourcePath := strings.TrimSpace(planRes.RootDir)
	if sourcePath == "" {
		sourcePath = strings.TrimSpace(src.RootDir)
	}
	proposedName := strings.TrimSpace(planRes.ProposedName)
	if proposedName == "" {
		proposedName = strings.TrimSpace(src.Label)
	}
	summary := &botsui.ImportPlanSummary{
		SourceKind:     sourceKind,
		SourcePath:     sourcePath,
		ProposedName:   proposedName,
		SkillsCount:    planRes.SkillsCount,
		SchedulesCount: planRes.SchedulesCount,
		RefusedSecrets: append([]string(nil), planRes.RefusedSecrets...),
	}
	a.sh.postUI(func() {
		if a.sh.wb == nil || a.sh.wb.ade == nil || a.sh.wb.ade.BotsModule() != mod {
			return
		}
		if mod.State.ImportPlan.Peek() == nil {
			mod.State.ImportPlan.Set(summary)
			a.sh.bumpBots()
		}
	})
}

func (a *shellDaemonBotActions) hydrateBotDetails(botID string) {
	if !a.ready() || !a.sh.BotsEnabled() {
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
	if err := client.Call(ctx, rpcv1.MethodBotGet, rpcv1.BotIDParams{BotID: cleanBotID}, &out.rec); err == nil {
		out.hasRec = true
	}
	var itemListRes rpcv1.BotItemListResult
	_ = client.Call(ctx, rpcv1.MethodBotItemList, rpcv1.BotItemListParams{BotID: cleanBotID, Limit: 100}, &itemListRes)
	var propListRes rpcv1.BotSkillProposalListResult
	_ = client.Call(
		ctx, rpcv1.MethodBotSkillProposalList,
		rpcv1.BotSkillProposalListParams{BotID: cleanBotID, Status: "pending"}, &propListRes,
	)
	var schedRes rpcv1.BotScheduleListResult
	if err := client.Call(
		ctx, rpcv1.MethodBotScheduleList,
		rpcv1.BotScheduleListParams{BotID: cleanBotID}, &schedRes,
	); err == nil {
		out.hasSchedules = true
		out.upcoming = make([]botsui.UpcomingAutomation, 0, len(schedRes.Schedules))
		for _, sc := range schedRes.Schedules {
			out.upcoming = append(out.upcoming, upcomingAutomationFromRecord(sc))
		}
	}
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
			out.needs = append(out.needs, needRowFromItem(it, out.rec.Name))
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

func (a *shellDaemonBotActions) fetchPendingApprovals(ctx context.Context, client *ipc.Client) []rpcv1.PendingApproval {
	var res rpcv1.ApprovalListResult
	if err := client.Call(ctx, rpcv1.MethodApprovalList, struct{}{}, &res); err != nil {
		return nil
	}
	return res.Approvals
}

func needRowFromItem(it rpcv1.BotItem, botName string) botsui.NeedRow {
	return botsui.NeedRow{
		Key:        "item:" + it.UID,
		BotID:      it.BotID,
		BotName:    botName,
		Kind:       botsui.NeedItem,
		Title:      it.Title,
		Detail:     it.Description,
		ItemID:     it.UID,
		ItemNumber: it.Number,
	}
}

func needRowFromApproval(p rpcv1.PendingApproval, botName string) botsui.NeedRow {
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
			if details.hasSchedules {
				mod.State.Upcoming.Set(details.upcoming)
			}
		}
		a.sh.bumpBots()
	})
}

func (a *shellDaemonBotActions) refreshChiefOfStaff() {
	if !a.ready() || !a.sh.BotsEnabled() {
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
	var itemListRes rpcv1.BotItemListResult
	_ = client.Call(ctx, rpcv1.MethodBotItemList, rpcv1.BotItemListParams{IncludeClosed: true, Limit: 100}, &itemListRes)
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
			digest.Needs = append(digest.Needs, needRowFromItem(it, name))
			digest.Now = append(digest.Now, entry)
		case "in-progress":
			digest.BeingHandled = append(digest.BeingHandled, entry)
		case "waiting":
			digest.Today = append(digest.Today, entry)
		case "done":
			digest.Done = append(digest.Done, entry)
		}
	}
	var chiefRes rpcv1.BotChiefDigestResult
	if err := client.Call(ctx, rpcv1.MethodBotChiefDigest, struct{}{}, &chiefRes); err == nil {
		mergeChiefDigestResult(&digest, chiefRes, botNames)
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

func upcomingAutomationFromRecord(sc rpcv1.BotScheduleRecord) botsui.UpcomingAutomation {
	name := strings.TrimSpace(sc.Name)
	if name == "" {
		name = strings.TrimSpace(sc.TriggerID)
	}
	hint := strings.TrimSpace(sc.NextRunAt)
	if sc.AutoDisabled {
		if hint != "" {
			hint += " (auto-disabled)"
		} else {
			hint = "auto-disabled"
		}
	}
	return botsui.UpcomingAutomation{
		ID:          sc.TriggerID,
		BotID:       sc.BotID,
		Name:        name,
		Schedule:    sc.Schedule,
		NextRunHint: hint,
		Paused:      !sc.Enabled || sc.AutoDisabled,
		Kind:        "schedule",
	}
}

func mergeChiefDigestResult(
	digest *botsui.ChiefOfStaffDigest,
	res rpcv1.BotChiefDigestResult,
	botNames map[string]string,
) {
	seenNeeds := make(map[string]bool, len(digest.Needs)*2)
	for _, n := range digest.Needs {
		if n.Key != "" {
			seenNeeds[n.Key] = true
		}
		if n.ApprovalID != "" {
			seenNeeds[n.ApprovalID] = true
		}
		if n.ItemID != "" {
			seenNeeds[n.ItemID] = true
		}
		if n.ProposalID != "" {
			seenNeeds[n.ProposalID] = true
		}
	}
	for i, ny := range res.NeedsYou {
		id := strings.TrimSpace(ny.ID)
		if id != "" && (seenNeeds[id] || seenNeeds["appr:"+id] || seenNeeds["item:"+id] || seenNeeds["prop:"+id]) {
			continue
		}
		kind := botsui.NeedItem
		isApproval := false
		keyPrefix := "chief:"
		switch strings.ToLower(strings.TrimSpace(ny.Kind)) {
		case "approval":
			kind = botsui.NeedApproval
			isApproval = true
			keyPrefix = "appr:"
		case "question":
			kind = botsui.NeedQuestion
			keyPrefix = "q:"
		case "skill-proposal", "proposal":
			kind = botsui.NeedSkillProposal
			keyPrefix = "prop:"
		}
		keyID := id
		if keyID == "" {
			keyID = strconv.Itoa(i)
		}
		row := botsui.NeedRow{
			Key:      keyPrefix + keyID,
			BotID:    ny.BotID,
			BotName:  botNames[ny.BotID],
			Kind:     kind,
			Approval: isApproval,
			Title:    strings.TrimSpace(ny.Summary),
			Detail:   strings.TrimSpace(ny.Urgency),
		}
		if isApproval {
			row.ApprovalID = id
		} else if kind == botsui.NeedSkillProposal {
			row.ProposalID = id
		} else {
			row.ItemID = id
		}
		digest.Needs = append(digest.Needs, row)
		if id != "" {
			seenNeeds[id] = true
		}
	}

	seenHighlights := make(map[string]bool, len(digest.Now)+len(digest.Today)+len(digest.BeingHandled)+len(digest.Done))
	recordBucket := func(entries []botsui.DigestEntry) {
		for _, e := range entries {
			seenHighlights[e.BotID+"\x00"+strings.TrimSpace(e.Title)] = true
		}
	}
	recordBucket(digest.Now)
	recordBucket(digest.Today)
	recordBucket(digest.BeingHandled)
	recordBucket(digest.Done)

	for i, hi := range res.Highlights {
		title := strings.TrimSpace(hi.Summary)
		if title == "" {
			continue
		}
		dedupKey := hi.BotID + "\x00" + title
		if seenHighlights[dedupKey] {
			continue
		}
		seenHighlights[dedupKey] = true
		entry := botsui.DigestEntry{
			ID:      fmt.Sprintf("chief-%d", i),
			BotID:   hi.BotID,
			BotName: botNames[hi.BotID],
			Title:   title,
		}
		switch strings.ToLower(strings.TrimSpace(hi.Section)) {
		case "now", "needs", "needs-you", "urgent":
			digest.Now = append(digest.Now, entry)
		case "being_handled", "being-handled", "in-progress", "active":
			digest.BeingHandled = append(digest.BeingHandled, entry)
		case "done", "completed":
			digest.Done = append(digest.Done, entry)
		default:
			digest.Today = append(digest.Today, entry)
		}
	}
}

func parseImportSource(raw string, plan *botsui.ImportPlanSummary) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if app, rest, ok := strings.Cut(trimmed, ":"); ok && len(app) > 1 && !strings.ContainsAny(app, `/\`) {
		cleanApp := strings.ToLower(strings.TrimSpace(app))
		cleanRoot := strings.TrimSpace(rest)
		if cleanApp != "" && cleanRoot != "" {
			return cleanApp, cleanRoot
		}
	}
	app := ""
	if plan != nil {
		app = strings.ToLower(strings.TrimSpace(plan.SourceKind))
	}
	if app == "" {
		app = "folder"
	}
	return app, trimmed
}

func (a *shellDaemonBotActions) listBots(ctx context.Context, client *ipc.Client) ([]rpcv1.BotRecord, error) {
	var res rpcv1.BotListResult
	if err := client.Call(ctx, rpcv1.MethodBotList, struct{}{}, &res); err != nil {
		return nil, err
	}
	return res.Bots, nil
}

func (a *shellDaemonBotActions) listExistingSlugs(ctx context.Context, client *ipc.Client) map[string]bool {
	out := make(map[string]bool)
	if bots, err := a.listBots(ctx, client); err == nil {
		for _, b := range bots {
			out[b.Slug] = true
		}
	}
	return out
}

func (a *shellDaemonBotActions) fetchBotSummaries(ctx context.Context, client *ipc.Client) ([]botsui.BotSummary, error) {
	bots, err := a.listBots(ctx, client)
	if err != nil {
		return nil, err
	}
	out := make([]botsui.BotSummary, 0, len(bots))
	for _, b := range bots {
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

func botSummaryFromRecord(b rpcv1.BotRecord) botsui.BotSummary {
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

func buildBotSettingsData(b rpcv1.BotRecord) botsui.BotSettingsData {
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

func slugifyBotName(name, fallback string) string {
	slug := slugifyRaw(name)
	if slug == "" {
		slug = slugifyRaw(fallback)
	}
	if slug == "" {
		return "bot"
	}
	if pathguard.IsWindowsReservedName(slug) {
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
	return resolveDataDir(sh.cfg.DataDir)
}

func (sh *Shell) postChatUI(sess *chatui.SessionState, update func()) {
	if !sess.Post(update) {
		sh.postUI(update)
	}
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
	var page chatHistoryPage
	if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": sess.SessionID}, &page); err != nil {
		return
	}
	if len(page.Items) == 0 {
		return
	}
	rows := make([]*chatui.MessageRow, 0, len(page.Items))
	for _, it := range page.Items {
		row := chatui.NewMessageRow(
			it.ItemID, it.TurnItemID, chatRoleFromWire(it.Kind, it.Role), extractJSONTextField(it.PayloadJSON), false,
		)
		if it.LifecycleState == "failed" {
			row.ReportsFailure = true
		}
		rows = append(rows, row)
	}
	cursor := ""
	if page.BeforeSequence > 0 {
		cursor = fmt.Sprintf("%d", page.BeforeSequence)
	}
	sh.postChatUI(sess, func() {
		sess.PrependHistory(rows, page.HasMoreBefore, cursor)
	})
}

func (sh *Shell) sendChatPayload(sess *chatui.SessionState, payload chatui.SendPayload) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	text := strings.TrimSpace(payload.Text)
	if text == "" && len(payload.Attachments) == 0 {
		return
	}
	displayText := text
	if displayText == "" {
		displayText = formatAttachmentSummary(payload.Attachments)
	}
	msgID := fmt.Sprintf("u-%d", time.Now().UnixNano())
	userRow := chatui.NewMessageRow(msgID, "", chatui.RoleUser, displayText, false)
	sess.AppendRow(userRow)
	if sess.Draft != nil {
		sess.Draft.Set("")
	}
	sess.ClearAttachments()
	sess.ClearReplyTarget()
	sess.ClearSelectionQuote()
	sess.Notice.Set("")
	sess.Busy.Set(true)
	sess.ActivityLine.Set("Sending…")
	sess.ScrollToEnd()

	go sh.dispatchChatPayloadAsync(sess, msgID, text, payload)
}

func formatAttachmentSummary(atts []chatui.Attachment) string {
	names := make([]string, 0, len(atts))
	for _, att := range atts {
		name := strings.TrimSpace(att.Name)
		if name == "" {
			name = strings.TrimSpace(filepath.Base(att.Path))
		}
		if name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "[Attachment]"
	}
	return "[Attached: " + strings.Join(names, ", ") + "]"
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

	var uploaded []rpcv1.ChatAttachmentRef
	if len(payload.Attachments) > 0 {
		uploaded = make([]rpcv1.ChatAttachmentRef, 0, len(payload.Attachments))
		for _, att := range payload.Attachments {
			uploadParams := rpcv1.ChatAttachmentUploadParams{
				SessionID:  sess.SessionID,
				Name:       strings.TrimSpace(att.Name),
				SourcePath: strings.TrimSpace(att.Path),
			}
			var upRes rpcv1.ChatAttachmentUploadResult
			err := client.Call(ctx, rpcv1.MethodChatAttachmentUpload, uploadParams, &upRes)
			if err != nil {
				var rpcErr *rpcv1.Error
				if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeMethodNotFound {
					uploaded = append(uploaded, rpcv1.ChatAttachmentRef{
						ID:        att.ID,
						Name:      att.Name,
						Path:      att.Path,
						MimeType:  att.MimeType,
						SizeBytes: att.SizeBytes,
					})
					continue
				}
				sh.failChatSendUI(sess, "Attachment upload failed: "+err.Error())
				return
			}
			ref := upRes.Attachment
			if strings.TrimSpace(ref.Path) == "" {
				ref.Path = att.Path
			}
			if strings.TrimSpace(ref.Name) == "" {
				ref.Name = att.Name
			}
			uploaded = append(uploaded, ref)
		}
	}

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
	if len(uploaded) > 0 {
		sendParams["attachments"] = uploaded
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

func (sh *Shell) handoffChatSessionAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	curAgent := strings.TrimSpace(sess.AgentID.Peek())
	if curAgent == "" {
		curAgent = sh.Settings().EffectiveChatDefaultAgent()
	}
	if curAgent == "" {
		curAgent = "codex"
	}
	targetAgent, targetModel := nextHandoffTarget(sess, curAgent)
	permMode := string(sess.PermissionMode.Peek())
	wsRoot := sh.effectiveChatWorkspaceDir()
	title := sess.Title.Peek()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			sh.postChatUI(sess, func() {
				sess.Notice.Set("Handoff failed: " + err.Error())
			})
			return
		}
		params := map[string]any{
			"session_id":      sess.SessionID,
			"target_agent":    targetAgent,
			"target_model":    targetModel,
			"permission_mode": permMode,
		}
		var res struct {
			FromAgent   string `json:"from_agent"`
			TargetAgent string `json:"target_agent"`
		}
		err = client.Call(ctx, rpcv1.MethodChatSessionHandoff, params, &res)
		if err != nil {
			var rpcErr *rpcv1.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeNotFound {
				if ensureErr := ensureRemoteChatSession(ctx, client, sess.SessionID, wsRoot, curAgent, title); ensureErr == nil {
					err = client.Call(ctx, rpcv1.MethodChatSessionHandoff, params, &res)
				}
			}
		}
		if err != nil {
			sh.postChatUI(sess, func() {
				sess.Notice.Set("Handoff failed: " + err.Error())
			})
			return
		}
		nextAgent := strings.TrimSpace(res.TargetAgent)
		if nextAgent == "" {
			nextAgent = targetAgent
		}
		sh.postChatUI(sess, func() {
			sess.AgentID.Set(nextAgent)
			sess.AgentLabel.Set(nextAgent)
			if targetModel != "" {
				sess.ModelID.Set(targetModel)
				sess.ModelLabel.Set(targetModel)
			}
			sess.Notice.Set(fmt.Sprintf("Handed off to %s", nextAgent))
		})
	}()
}

func nextHandoffTarget(sess *chatui.SessionState, curAgent string) (string, string) {
	if sess != nil && sess.Models != nil {
		for _, m := range sess.Models.Peek() {
			ag := strings.TrimSpace(m.AgentID)
			if ag != "" && !strings.EqualFold(ag, curAgent) {
				return ag, strings.TrimSpace(m.ModelID)
			}
		}
	}
	candidates := []string{"codex", "claude", "pi", "agy", "agui"}
	for idx, c := range candidates {
		if strings.EqualFold(c, curAgent) {
			return candidates[(idx+1)%len(candidates)], ""
		}
	}
	return "claude", ""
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
	sh.postChatUI(sess, func() {
		sess.Busy.Set(false)
		sess.ActivityLine.Set("")
		sess.Notice.Set(msg)
	})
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
		items = append(items, chatui.QueuedMessage{
			ID:           c.MessageID,
			Text:         extractJSONTextField(c.PayloadJSON),
			TargetAgent:  c.TargetAgent,
			DeliveryMode: chatui.DeliveryMode(c.DeliveryMode),
			State:        c.State,
			HoldReason:   c.HoldReason,
		})
	}
	rev := strings.TrimSpace(qRes.QueueRevision)
	sh.postChatUI(sess, func() {
		sess.Queue.Set(items)
		if sess.QueueRevision != nil {
			sess.QueueRevision.Set(rev)
		}
	})
	return rev
}

func (sh *Shell) runChatQueueRPC(sess *chatui.SessionState, fn func(context.Context, *ipc.Client) error) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err == nil {
			err = fn(ctx, client)
		}
		if err != nil {
			sh.failChatSendUI(sess, "Queue action failed: "+err.Error())
			return
		}
		sh.refreshChatQueueUI(ctx, client, sess)
	}()
}

func (sh *Shell) sendAllQueuedChatAsync(sess *chatui.SessionState) {
	sh.runChatQueueRPC(sess, func(ctx context.Context, client *ipc.Client) error {
		rev := ""
		if sess.QueueRevision != nil {
			rev = strings.TrimSpace(sess.QueueRevision.Peek())
		}
		if rev == "" {
			var qRes struct {
				QueueRevision string `json:"queue_revision"`
			}
			if err := client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": sess.SessionID}, &qRes); err != nil {
				return err
			}
			rev = strings.TrimSpace(qRes.QueueRevision)
		}
		return client.Call(ctx, rpcv1.MethodChatQueueSendAll, map[string]any{
			"session_id":        sess.SessionID,
			"expected_revision": rev,
		}, nil)
	})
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
	sh.runChatQueueRPC(sess, func(ctx context.Context, client *ipc.Client) error {
		return client.Call(ctx, method, params, nil)
	})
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
		sh.postChatUI(sess, func() {
			sess.RemoveRowsAfter(messageID, false)
		})
	}()
}
