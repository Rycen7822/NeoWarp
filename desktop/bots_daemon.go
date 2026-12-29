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

	corebots "github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo"
)

type daemonBotDetails struct {
	rec           rpcv1.BotRecord
	hasRec        bool
	itemsView     []botsui.WorkItemView
	needs         []botsui.NeedRow
	upcoming      []botsui.UpcomingAutomation
	hasSchedules  bool
	upNext        []botsui.UpNextSuggestion
	hasUpNext     bool
	tools         []botsui.BotToolEntry
	hasTools      bool
	ownSkills     []botsui.BotSkillEntry
	linkedSkills  []botsui.BotSkillEntry
	hasSkills     bool
	memoryText    string
	memoryTopics  int
	memoryHistory []botsui.MemoryHistoryEntry
	hasMemory     bool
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

func (a *shellDaemonBotActions) postBotsUI(expected *botsui.Module, fn func(*botsui.Module)) {
	a.sh.postUI(func() {
		if !a.ready() {
			return
		}
		mod := a.sh.wb.ade.BotsModule()
		if mod == nil || (expected != nil && mod != expected) {
			return
		}
		fn(mod)
	})
}

func (a *shellDaemonBotActions) runDaemonAction(errPrefix string, fn func(context.Context, *ipc.Client) error) {
	a.runDaemonActionWithFinally(errPrefix, fn, nil)
}

func (a *shellDaemonBotActions) runDaemonActionWithFinally(
	errPrefix string,
	fn func(context.Context, *ipc.Client) error,
	onFinally func(),
) {
	if !a.ready() {
		if onFinally != nil {
			onFinally()
		}
		return
	}
	go func() {
		if onFinally != nil {
			defer onFinally()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err == nil {
			err = fn(ctx, client)
		}
		if err != nil && errPrefix != "" {
			a.notifyBot(errPrefix+err.Error(), kit.ToastError)
		}
	}()
}

func (a *shellDaemonBotActions) SelectBot(botID string) {
	cleanID := strings.TrimSpace(botID)
	if !a.ready() || !a.sh.BotsEnabled() || cleanID == "" {
		return
	}
	if !a.sh.isBotHomePaneOpen() {
		return
	}
	a.runDaemonAction("", func(ctx context.Context, client *ipc.Client) error {
		a.refreshBotsAndDetails(ctx, client, cleanID)
		return nil
	})
}

func (a *shellDaemonBotActions) OpenBotSettings(botID string) {
	cleanID := strings.TrimSpace(botID)
	if !a.ready() || !a.sh.BotsEnabled() || cleanID == "" {
		a.postBotsUI(nil, func(mod *botsui.Module) {
			if cleanID == "" || mod.State.SelectedBotID.Peek() == "" || mod.State.SelectedBotID.Peek() == cleanID {
				mod.State.SettingsLoading.Set(false)
			}
		})
		return
	}
	a.runDaemonActionWithFinally("", func(ctx context.Context, client *ipc.Client) error {
		a.refreshBotsAndDetails(ctx, client, cleanID)
		var rec rpcv1.BotRecord
		if err := client.Call(ctx, rpcv1.MethodBotGet, rpcv1.BotIDParams{BotID: cleanID}, &rec); err == nil {
			a.RequestBotModelsWithProbe(botsui.BotModelsRequest{
				Agent:    rec.Agent,
				BotID:    rec.ID,
				EnvID:    rec.EnvID,
				Endpoint: strings.TrimSpace(rec.CLIHomeOverrides["agui"]),
			})
		}
		return nil
	}, func() {
		a.postBotsUI(nil, func(mod *botsui.Module) {
			if mod.State.SelectedBotID.Peek() == "" || mod.State.SelectedBotID.Peek() == cleanID {
				mod.State.SettingsLoading.Set(false)
			}
		})
	})
}

func (a *shellDaemonBotActions) OpenNewBotWizard() {
	if !a.ready() || !a.sh.BotsEnabled() {
		return
	}
	a.RequestBotModels("codex")
	a.RefreshWorkEnvs()
	a.DiscoverRuntimeEnvs("", "")
	a.RefreshImportSources("")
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

	importPlan := mod.State.ImportPlan.Peek()
	wsRoot := a.sh.activeWorkspaceRoot()
	go a.runCreateBot(mod, reqCopy, importPlan, wsRoot)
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

func (a *shellDaemonBotActions) runCreateBot(
	mod *botsui.Module,
	req botsui.CreateBotRequest,
	importPlan *botsui.ImportPlanSummary,
	wsRoot string,
) {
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
		importApp, importRoot = parseImportSource(req.ImportSource, importPlan)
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
			overrides := map[string]string{}
			if ep := strings.TrimSpace(req.AGUIEndpoint); ep != "" {
				overrides["agui"] = ep
			}
			if hdr := strings.TrimSpace(req.AGUIAuthHeader); hdr != "" {
				overrides["agui_auth_header"] = hdr
			}
			params := rpcv1.BotCreateParams{
				Slug:             slug,
				Name:             strings.TrimSpace(req.Name),
				Agent:            agent,
				Model:            strings.TrimSpace(req.Model),
				Effort:           strings.TrimSpace(req.Effort),
				EnvID:            strings.TrimSpace(req.EnvID),
				WorkingDir:       strings.TrimSpace(req.WorkingDir),
				RuntimeEnv:       strings.TrimSpace(req.RuntimeEnv),
				CLIHomeOverrides: overrides,
				AGUIAuthToken:    strings.TrimSpace(req.AGUIAuthToken),
				TemplateID:       templateID,
				Soul:             strings.TrimSpace(req.Purpose),
				SelectedSkills:   append([]string(nil), req.SelectedSkills...),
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

	sessionWD := corebots.EffectiveBotWorkingDir(created.EnvID, created.WorkingDir, created.ID, created.Folder)
	if _, isWSL := corebots.ParseWSLDistro(created.EnvID); isWSL {
		if strings.TrimSpace(created.WorkingDir) == "" && sessionWD != "" {
			corebots.EnsureWSLBotWorkingDir(created.EnvID, sessionWD, corebots.RuntimeEnvDiscoveryOptions{})
		}
		if sessionWD == "" {
			sessionWD = "."
		}
	} else if sessionWD == "" {
		sessionWD = wsRoot
	}
	if err := client.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID:        created.ID,
		ChatID:       "default",
		WorkspaceDir: sessionWD,
		IsHome:       true,
	}, nil); err != nil {
		defaultChatID := "bot-" + created.ID + "-default"
		_ = client.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id":            defaultChatID,
			"env_id":        strings.TrimSpace(created.EnvID),
			"workspace_dir": sessionWD,
			"provider_kind": created.Agent,
			"title":         created.Name,
		}, nil)
	}

	summaries, _ := a.fetchBotSummaries(ctx, client)
	details := a.fetchBotDetails(ctx, client, created.ID)
	settingsData := buildBotSettingsData(created, details)

	a.postBotsUI(mod, func(mod *botsui.Module) {
		if len(summaries) > 0 {
			mod.State.Bots.Set(summaries)
		} else {
			cur := append([]botsui.BotSummary(nil), mod.State.Bots.Peek()...)
			cur = append([]botsui.BotSummary{botSummaryFromRecord(created, nil, nil, true)}, cur...)
			mod.State.Bots.Set(cur)
		}
		mod.State.SelectedBotID.Set(created.ID)
		mod.State.Settings.Set(settingsData)
		mod.State.SettingsLoading.Set(false)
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
		noticeText := a.sh.Tf(i18n.KeyShellCreatedBotS, created.Name)
		if isImport {
			noticeText = a.sh.Tf(i18n.KeyShellImportedBotS, created.Name)
		}
		mod.State.Notice.Set(noticeText)
		if a.sh.toasts != nil {
			a.sh.toasts.Push(kit.ToastItem{Title: noticeText, Tone: kit.ToastSuccess})
		}
		a.sh.OpenBotChatTab(created.ID, "default", "", true)
		a.sh.syncBotChatHomeSummaries()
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
	a.postBotsUI(mod, func(mod *botsui.Module) {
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
	cleanID := strings.TrimSpace(botID)
	if !a.ready() || !a.sh.BotsEnabled() || cleanID == "" {
		return
	}
	a.runDaemonAction("", func(ctx context.Context, client *ipc.Client) error {
		a.refreshBotsAndDetails(ctx, client, cleanID)
		return nil
	})
}

func (a *shellDaemonBotActions) OpenChiefOfStaff() {
	if !a.ready() || !a.sh.BotsEnabled() {
		return
	}
	a.runDaemonAction("", func(ctx context.Context, client *ipc.Client) error {
		a.refreshChiefOfStaffWithClient(ctx, client)
		return nil
	})
}

func (a *shellDaemonBotActions) RenameBot(botID, name string) {
	cleanID := strings.TrimSpace(botID)
	cleanName := strings.TrimSpace(name)
	if cleanID == "" || cleanName == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		var updated rpcv1.BotRecord
		if err := client.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
			BotID: cleanID,
			Name:  &cleanName,
		}, &updated); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, updated.ID)
		a.postBotsUI(nil, func(_ *botsui.Module) {
			a.sh.UpdateBotChatTabTitle(updated.ID, "default", updated.Name)
			a.sh.syncBotChatHomeSummaries()
		})
		a.notifyBot(a.sh.T(i18n.KeyShellSavedSettingsFor)+updated.Name, kit.ToastSuccess)
		return nil
	})
}

func (a *shellDaemonBotActions) RenameChat(botID, chatID, title string) {
	cleanBot := strings.TrimSpace(botID)
	cleanChat := strings.TrimSpace(chatID)
	cleanTitle := strings.TrimSpace(title)
	if cleanBot == "" || cleanChat == "" || cleanTitle == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotSessionRename, rpcv1.BotSessionRenameParams{
			BotID:  cleanBot,
			ChatID: cleanChat,
			Title:  cleanTitle,
		}, nil); err != nil {
			return err
		}
		summaries, _ := a.fetchBotSummaries(ctx, client)
		a.postBotsUI(nil, func(mod *botsui.Module) {
			if summaries != nil {
				mod.State.Bots.Set(summaries)
			}
			a.sh.UpdateBotChatTabTitle(cleanBot, cleanChat, cleanTitle)
			a.sh.bumpBots()
		})
		return nil
	})
}

func (a *shellDaemonBotActions) SaveBotSettings(data botsui.BotSettingsData) {
	if strings.TrimSpace(data.BotID) == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		overrides := map[string]string{}
		if v := strings.TrimSpace(data.CodexHome); v != "" {
			overrides["codex"] = v
		}
		if v := strings.TrimSpace(data.PiAgentDir); v != "" {
			overrides["pi"] = v
		}
		if v := strings.TrimSpace(data.ClaudeConfigDir); v != "" {
			overrides["claude"] = v
		}
		if v := strings.TrimSpace(data.GeminiDir); v != "" {
			overrides["agy"] = v
		}
		if v := strings.TrimSpace(data.AGUIEndpoint); v != "" {
			overrides["agui"] = v
		}
		if v := strings.TrimSpace(data.AGUIAuthHeader); v != "" {
			overrides["agui_auth_header"] = v
		}
		name := strings.TrimSpace(data.Name)
		agent := strings.TrimSpace(data.Agent)
		model := strings.TrimSpace(data.Model)
		effort := strings.TrimSpace(data.Effort)
		perm := strings.TrimSpace(data.PermissionMode)
		envID := strings.TrimSpace(data.EnvID)
		workingDir := strings.TrimSpace(data.WorkingDir)
		runtimeEnv := strings.TrimSpace(data.RuntimeEnv)
		params := rpcv1.BotUpdateParams{
			BotID:                data.BotID,
			Name:                 &name,
			Agent:                &agent,
			Model:                &model,
			Effort:               &effort,
			PermissionMode:       &perm,
			EnvID:                &envID,
			WorkingDir:           &workingDir,
			RuntimeEnv:           &runtimeEnv,
			AllowWorkerApprovals: &data.AllowWorkerApprovals,
			LookAroundEnabled:    &data.LookAroundEnabled,
			TidyUpEnabled:        &data.TidyUpEnabled,
			SkillLearningEnabled: &data.SkillLearningEnabled,
			CLIHomeOverrides:     overrides,
			ReplaceCLIOverrides:  true,
			AGUIAuthToken:        strings.TrimSpace(data.AGUIAuthToken),
			ClearAGUIAuthToken:   data.ClearAGUIAuthToken,
			Paused:               &data.Paused,
		}
		var updated rpcv1.BotRecord
		if err := client.Call(ctx, rpcv1.MethodBotUpdate, params, &updated); err != nil {
			return err
		}
		if updated.Folder != "" {
			soulPath := filepath.Join(updated.Folder, "SOUL.md")
			if err := pathguard.WriteFileAtomic(soulPath, []byte(data.SoulText), 0o600); err != nil {
				return err
			}
		}
		a.refreshBotsAndDetails(ctx, client, updated.ID)
		a.postBotsUI(nil, func(_ *botsui.Module) {
			a.sh.syncBotChatTabBindings(updated)
			a.sh.UpdateBotChatTabTitle(updated.ID, "default", updated.Name)
		})
		a.notifyBot(a.sh.T(i18n.KeyShellSavedSettingsFor)+updated.Name, kit.ToastSuccess)
		return nil
	})
}

func (a *shellDaemonBotActions) ToggleBotPaused(botID string, paused bool) {
	if strings.TrimSpace(botID) == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellPauseToggleFailed), func(ctx context.Context, client *ipc.Client) error {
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
	a.DeleteBotWithOptions(botID, false)
}

func (a *shellDaemonBotActions) DeleteBotWithOptions(botID string, removeFiles bool) {
	cleanID := strings.TrimSpace(botID)
	if cleanID == "" {
		return
	}
	curSelected := ""
	if a.ready() {
		if mod := a.sh.wb.ade.BotsModule(); mod != nil && mod.State != nil {
			curSelected = mod.State.SelectedBotID.Peek()
		}
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellDeleteFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotDelete, rpcv1.BotDeleteParams{
			BotID:       cleanID,
			RemoveFiles: removeFiles,
		}, nil); err != nil {
			return err
		}
		summaries, _ := a.fetchBotSummaries(ctx, client)
		nextID := ""
		if len(summaries) > 0 {
			if curSelected != "" && curSelected != cleanID {
				for _, s := range summaries {
					if s.ID == curSelected {
						nextID = curSelected
						break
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
		a.postBotsUI(nil, func(mod *botsui.Module) {
			a.sh.CloseBotChatTabs(cleanID)
			mod.State.Bots.Set(summaries)
			mod.State.SelectedBotID.Set(nextID)
			mod.State.SettingsLoading.Set(false)
			if nextID != "" && nextDetails.hasRec {
				a.applyBotDetailsLocked(mod, nextDetails)
			} else {
				mod.State.Settings.Set(botsui.BotSettingsData{})
				mod.State.WorkItems.Set(nil)
				mod.State.NeedsYou.Set(nil)
				mod.State.UpNext.Set(nil)
				mod.State.Upcoming.Set(nil)
			}
			mod.State.ActiveItemID.Set("")
			mod.State.SettingsOpen.Set(false)
			mod.State.SettingsPage.Set("root")
			msg := a.sh.T(i18n.KeyShellBotDeleted)
			mod.State.Notice.Set(msg)
			if a.sh.toasts != nil {
				a.sh.toasts.Push(kit.ToastItem{Title: msg, Tone: kit.ToastInfo})
			}
			a.sh.syncBotChatHomeSummaries()
			a.sh.syncBotHomeOpenIndicators()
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
	chiefOpen := a.snapshotChiefOpen()
	a.runDaemonAction(a.sh.T(i18n.KeyShellProposalActionFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, method, rpcv1.BotSkillProposalIDParams{ProposalID: proposalID}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		a.refreshChiefIfOpen(ctx, client, chiefOpen)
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
	chiefOpen := a.snapshotChiefOpen()
	a.runDaemonAction(a.sh.T(i18n.KeyShellApprovalActionFailed), func(ctx context.Context, client *ipc.Client) error {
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
		a.refreshChiefIfOpen(ctx, client, chiefOpen)
		return nil
	})
}

func (a *shellDaemonBotActions) LoadWorkItemDetail(botID, itemID string) {
	cleanItem := strings.TrimSpace(itemID)
	if cleanItem == "" {
		return
	}
	a.runDaemonAction("", func(ctx context.Context, client *ipc.Client) error {
		return a.fetchAndMergeWorkItemDetail(ctx, client, botID, cleanItem)
	})
}

func (a *shellDaemonBotActions) fetchAndMergeWorkItemDetail(
	ctx context.Context,
	client *ipc.Client,
	botID, itemID string,
) error {
	var shown rpcv1.BotItemShowResult
	if err := client.Call(ctx, rpcv1.MethodBotItemShow, rpcv1.BotItemShowParams{ItemUID: itemID}, &shown); err != nil {
		return err
	}
	view := workItemViewFromShow(shown, botID)
	a.postBotsUI(nil, func(mod *botsui.Module) {
		cur := append([]botsui.WorkItemView(nil), mod.State.WorkItems.Peek()...)
		replaced := false
		for i := range cur {
			if cur[i].ID == view.ID {
				cur[i] = view
				replaced = true
				break
			}
		}
		if !replaced {
			cur = append(cur, view)
		}
		mod.State.WorkItems.Set(cur)
	})
	return nil
}

func (a *shellDaemonBotActions) ReplyWorkItem(botID, itemID, answer string) {
	if strings.TrimSpace(itemID) == "" {
		return
	}
	chiefOpen := a.snapshotChiefOpen()
	a.runDaemonAction(a.sh.T(i18n.KeyShellReplyFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotItemComment, rpcv1.BotItemCommentParams{
			ItemUID: itemID,
			Text:    strings.TrimSpace(answer),
			Actor:   rpcv1.BotActor{Kind: "owner", ID: "owner"},
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		_ = a.fetchAndMergeWorkItemDetail(ctx, client, botID, itemID)
		a.refreshChiefIfOpen(ctx, client, chiefOpen)
		return nil
	})
}

func (a *shellDaemonBotActions) SnoozeWorkItem(botID, itemID, duration string) {
	if strings.TrimSpace(itemID) == "" {
		return
	}
	chiefOpen := a.snapshotChiefOpen()
	a.runDaemonAction(a.sh.T(i18n.KeyShellSnoozeFailed), func(ctx context.Context, client *ipc.Client) error {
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
		_ = a.fetchAndMergeWorkItemDetail(ctx, client, botID, itemID)
		a.refreshChiefIfOpen(ctx, client, chiefOpen)
		return nil
	})
}

func (a *shellDaemonBotActions) UpdateWorkItemStatus(botID, itemID, status string, unsnooze bool) {
	cleanItem := strings.TrimSpace(itemID)
	if cleanItem == "" {
		return
	}
	chiefOpen := a.snapshotChiefOpen()
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		var shown rpcv1.BotItemShowResult
		_ = client.Call(ctx, rpcv1.MethodBotItemShow, rpcv1.BotItemShowParams{ItemUID: cleanItem}, &shown)
		actor := rpcv1.BotActor{Kind: "owner", ID: "owner"}
		switch strings.ToLower(strings.TrimSpace(status)) {
		case "done":
			if err := client.Call(ctx, rpcv1.MethodBotItemDone, map[string]any{
				"item_uid":         cleanItem,
				"expected_version": shown.Item.Version,
				"force":            true,
				"actor":            actor,
			}, nil); err != nil {
				return err
			}
		case "cancelled", "canceled":
			if err := client.Call(ctx, rpcv1.MethodBotItemCancel, map[string]any{
				"item_uid":         cleanItem,
				"expected_version": shown.Item.Version,
				"reason":           "Cancelled by owner",
				"force":            true,
				"actor":            actor,
			}, nil); err != nil {
				return err
			}
		default:
			payload := map[string]any{
				"item_uid":         cleanItem,
				"expected_version": shown.Item.Version,
				"clear_snooze":     unsnooze,
				"actor":            actor,
			}
			if strings.TrimSpace(status) != "" {
				payload["status"] = strings.TrimSpace(status)
			}
			if err := client.Call(ctx, rpcv1.MethodBotItemSet, payload, nil); err != nil {
				return err
			}
		}
		a.refreshBotsAndDetails(ctx, client, botID)
		_ = a.fetchAndMergeWorkItemDetail(ctx, client, botID, cleanItem)
		a.refreshChiefIfOpen(ctx, client, chiefOpen)
		return nil
	})
}

func (a *shellDaemonBotActions) StartUpNext(botID, suggestionID string) {
	cleanBot := strings.TrimSpace(botID)
	cleanSug := strings.TrimSpace(suggestionID)
	if cleanBot == "" || cleanSug == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		var res rpcv1.BotSuggestStartResult
		if err := client.Call(ctx, rpcv1.MethodBotSuggestStart, rpcv1.BotSuggestIDParams{
			BotID:        cleanBot,
			SuggestionID: cleanSug,
		}, &res); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanBot)
		if res.Session.ChatID != "" {
			a.postBotsUI(nil, func(_ *botsui.Module) {
				a.sh.OpenBotChatTab(cleanBot, res.Session.ChatID, res.Session.Title, true)
			})
		}
		return nil
	})
}

func (a *shellDaemonBotActions) DismissUpNext(botID, suggestionID string) {
	cleanBot := strings.TrimSpace(botID)
	cleanSug := strings.TrimSpace(suggestionID)
	if cleanBot == "" || cleanSug == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotSuggestDismiss, rpcv1.BotSuggestIDParams{
			BotID:        cleanBot,
			SuggestionID: cleanSug,
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanBot)
		return nil
	})
}

func (a *shellDaemonBotActions) TriggerLookNow(botID string) {
	cleanID := strings.TrimSpace(botID)
	if !a.ready() || cleanID == "" {
		return
	}
	a.postBotsUI(nil, func(mod *botsui.Module) {
		mod.State.LookAroundRunning.Set(true)
	})
	a.runDaemonActionWithFinally(a.sh.T(i18n.KeyShellLookAroundFailed), func(ctx context.Context, client *ipc.Client) error {
		var res rpcv1.BotLookAroundRunResult
		if err := client.Call(
			ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{BotID: cleanID}, &res,
		); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanID)
		a.notifyBot(a.formatLookAroundNotice(res), kit.ToastInfo)
		return nil
	}, func() {
		a.postBotsUI(nil, func(mod *botsui.Module) {
			mod.State.LookAroundRunning.Set(false)
		})
	})
}

func (a *shellDaemonBotActions) UpsertSchedule(req botsui.ScheduleUpsertRequest) {
	cleanBot := strings.TrimSpace(req.BotID)
	if cleanBot == "" {
		return
	}
	trigID := strings.TrimSpace(req.TriggerID)
	if trigID == "" {
		trigID = fmt.Sprintf("sched-%s-%d", slugifyRaw(req.Name), time.Now().Unix()%100000)
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
			TriggerID:      trigID,
			BotID:          cleanBot,
			Name:           strings.TrimSpace(req.Name),
			Schedule:       strings.TrimSpace(req.Schedule),
			Prompt:         strings.TrimSpace(req.Prompt),
			Enabled:        req.Enabled,
			OptInConfirmed: true,
			ConfirmedBy:    "owner",
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanBot)
		a.notifyBot(a.sh.T(i18n.KeyBotsScheduleSaved), kit.ToastSuccess)
		return nil
	})
}

func (a *shellDaemonBotActions) ToggleSchedule(botID, triggerID string, enabled bool) {
	cleanBot := strings.TrimSpace(botID)
	cleanTrig := strings.TrimSpace(triggerID)
	if cleanBot == "" || cleanTrig == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		var list rpcv1.BotScheduleListResult
		_ = client.Call(ctx, rpcv1.MethodBotScheduleList, rpcv1.BotScheduleListParams{BotID: cleanBot}, &list)
		params := rpcv1.BotScheduleSetParams{
			TriggerID:      cleanTrig,
			BotID:          cleanBot,
			Enabled:        enabled,
			OptInConfirmed: true,
			ConfirmedBy:    "owner",
		}
		for _, sc := range list.Schedules {
			if sc.TriggerID == cleanTrig {
				params.Name = sc.Name
				params.Schedule = sc.Schedule
				params.Prompt = sc.Prompt
				break
			}
		}
		if err := client.Call(ctx, rpcv1.MethodBotScheduleSet, params, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanBot)
		return nil
	})
}

func (a *shellDaemonBotActions) DeleteSchedule(botID, triggerID string) {
	cleanBot := strings.TrimSpace(botID)
	cleanTrig := strings.TrimSpace(triggerID)
	if cleanBot == "" || cleanTrig == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellDeleteFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
			TriggerID: cleanTrig,
			BotID:     cleanBot,
			Remove:    true,
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanBot)
		return nil
	})
}

func (a *shellDaemonBotActions) RunAutomationNow(botID, automationID string) {
	cleanBot := strings.TrimSpace(botID)
	cleanTrig := strings.TrimSpace(automationID)
	if cleanTrig == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		var res rpcv1.BotScheduleRunResult
		if err := client.Call(ctx, rpcv1.MethodBotScheduleRun, rpcv1.BotScheduleRunParams{
			TriggerID: cleanTrig,
		}, &res); err != nil {
			return err
		}
		targetBot := firstNonEmptyString(res.BotID, cleanBot)
		a.refreshBotsAndDetails(ctx, client, targetBot)
		if res.ChatID != "" && targetBot != "" {
			a.postBotsUI(nil, func(_ *botsui.Module) {
				a.sh.OpenBotChatTab(targetBot, res.ChatID, "", true)
			})
		}
		a.notifyBot(a.sh.T(i18n.KeyBotsScheduleRunStarted), kit.ToastSuccess)
		return nil
	})
}

func (a *shellDaemonBotActions) OpenScheduleRun(botID, sessionID string) {
	cleanSess := strings.TrimSpace(sessionID)
	if cleanSess == "" {
		return
	}
	if bID, cID, ok := a.sh.botForSessionID(cleanSess); ok {
		a.sh.OpenBotChatTab(bID, cID, "", true)
		return
	}
	if cleanBot := strings.TrimSpace(botID); cleanBot != "" {
		chatID := strings.TrimPrefix(cleanSess, "bot-"+cleanBot+"-")
		a.sh.OpenBotChatTab(cleanBot, chatID, "", true)
	}
}

func (a *shellDaemonBotActions) UndoMemoryEntry(botID, entryID string) {
	cleanBot := strings.TrimSpace(botID)
	cleanID := strings.TrimSpace(entryID)
	if cleanBot == "" || cleanID == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotMemoryUndo, rpcv1.BotMemoryUndoParams{
			BotID:     cleanBot,
			HistoryID: cleanID,
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanBot)
		a.notifyBot(a.sh.T(i18n.KeyBotsMemoryUndone), kit.ToastSuccess)
		return nil
	})
}

func (a *shellDaemonBotActions) UpsertTool(req botsui.UpsertToolRequest) {
	cleanBot := strings.TrimSpace(req.BotID)
	if cleanBot == "" || strings.TrimSpace(req.Name) == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotToolsUpsert, rpcv1.BotToolUpsertParams{
			BotID:      cleanBot,
			Name:       strings.TrimSpace(req.Name),
			Kind:       strings.TrimSpace(req.Kind),
			URL:        strings.TrimSpace(req.URL),
			Command:    strings.TrimSpace(req.Command),
			Args:       append([]string(nil), req.Args...),
			AuthMode:   strings.TrimSpace(req.AuthMode),
			AuthHeader: strings.TrimSpace(req.AuthHeader),
			APIKey:     strings.TrimSpace(req.APIKey),
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanBot)
		a.notifyBot(a.sh.T(i18n.KeyBotsToolSaved), kit.ToastSuccess)
		return nil
	})
}

func (a *shellDaemonBotActions) ConnectToolOAuth(botID, toolID string) {
	cleanBot := strings.TrimSpace(botID)
	cleanTool := strings.TrimSpace(toolID)
	if cleanBot == "" || cleanTool == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellSaveFailed), func(ctx context.Context, client *ipc.Client) error {
		var res rpcv1.BotToolOAuthStartResult
		if err := client.Call(ctx, rpcv1.MethodBotToolsOAuthStart, rpcv1.BotToolOAuthStartParams{
			BotID: cleanBot,
			Name:  cleanTool,
		}, &res); err != nil {
			return err
		}
		if res.AuthURL != "" {
			a.sh.openExternalSafeURL(res.AuthURL)
		}
		a.notifyBot(a.sh.T(i18n.KeyBotsOpenBrowserOAuth), kit.ToastInfo)
		go func() {
			for _, delay := range []time.Duration{4 * time.Second, 12 * time.Second} {
				time.Sleep(delay)
				rctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				if c, err := a.sh.wb.ade.EnsureDaemonRunning(rctx, nil); err == nil {
					a.refreshBotsAndDetails(rctx, c, cleanBot)
				}
				cancel()
			}
		}()
		return nil
	})
}

func (a *shellDaemonBotActions) RemoveTool(botID, toolID string) {
	cleanBot := strings.TrimSpace(botID)
	cleanTool := strings.TrimSpace(toolID)
	if cleanBot == "" || cleanTool == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellDeleteFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotToolsDelete, rpcv1.BotToolDeleteParams{
			BotID: cleanBot,
			Name:  cleanTool,
		}, nil); err != nil {
			return err
		}
		a.refreshBotsAndDetails(ctx, client, cleanBot)
		a.notifyBot(a.sh.T(i18n.KeyBotsToolRemoved), kit.ToastInfo)
		return nil
	})
}

func (a *shellDaemonBotActions) RequestBotModels(agent string) {
	req := botsui.BotModelsRequest{Agent: agent}
	if strings.EqualFold(strings.TrimSpace(agent), "agui") {
		if mod := a.sh.wb.ade.BotsModule(); mod != nil {
			if st := mod.State.Settings.Peek(); st.BotID != "" {
				req.BotID = st.BotID
				req.Endpoint = strings.TrimSpace(st.AGUIEndpoint)
			}
		}
	}
	a.RequestBotModelsWithProbe(req)
}

func (a *shellDaemonBotActions) RequestBotModelsWithProbe(req botsui.BotModelsRequest) {
	if !a.ready() {
		return
	}
	cleanAgent := strings.ToLower(strings.TrimSpace(req.Agent))
	if cleanAgent == "" {
		cleanAgent = "codex"
	}
	a.postBotsUI(nil, func(mod *botsui.Module) {
		if mod.State.ModelsAgent.Peek() != cleanAgent {
			mod.State.Models.Set(nil)
		}
		mod.State.ModelsAgent.Set(cleanAgent)
		mod.State.ModelsLoading.Set(true)
		mod.State.ModelsNotice.Set("")
	})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client, err := a.sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			a.postBotsUI(nil, func(mod *botsui.Module) {
				if mod.State.ModelsAgent.Peek() == cleanAgent {
					mod.State.ModelsLoading.Set(false)
					if cleanAgent == "agui" {
						mod.State.ModelsNotice.Set(err.Error())
					}
				}
			})
			return
		}
		params := map[string]any{
			"scope_key":  cleanAgent,
			"agent_kind": cleanAgent,
		}
		if envID := strings.TrimSpace(req.EnvID); envID != "" {
			params["env_id"] = envID
			if distro, ok := corebots.ParseWSLDistro(envID); ok {
				params["wsl_distro"] = distro
			}
		}
		if bid := strings.TrimSpace(req.BotID); bid != "" {
			params["bot_id"] = bid
		}
		if ep := strings.TrimSpace(req.Endpoint); ep != "" {
			params["account_key"] = ep
		}
		if hdr := strings.TrimSpace(req.AuthHeader); hdr != "" {
			params["auth_header"] = hdr
		}
		if tok := strings.TrimSpace(req.AuthToken); tok != "" {
			params["auth_token"] = tok
		}
		if req.Force {
			params["force_refresh"] = true
		}
		var entry catalog.Entry
		callErr := client.Call(ctx, rpcv1.MethodChatModelsList, params, &entry)
		a.postBotsUI(nil, func(mod *botsui.Module) {
			if mod.State.ModelsAgent.Peek() != cleanAgent {
				return
			}
			mod.State.ModelsLoading.Set(false)
			if callErr != nil {
				if cleanAgent == "agui" {
					mod.State.ModelsNotice.Set(callErr.Error())
				}
				return
			}
			opts := make([]botsui.BotModelOption, 0, len(entry.Models))
			for _, m := range entry.Models {
				if strings.TrimSpace(m.ID) == "" {
					continue
				}
				lbl := firstNonEmptyString(m.DisplayName, m.ID)
				opts = append(opts, botsui.BotModelOption{
					ID:      m.ID,
					Label:   lbl,
					Efforts: append([]string(nil), m.Efforts...),
				})
			}
			mod.State.Models.Set(opts)
			if cleanAgent == "agui" {
				switch {
				case len(opts) > 0:
					mod.State.ModelsNotice.Set(a.sh.Tf(i18n.KeyBotsAguiProbeConnectedN, len(opts)))
				case entry.UnavailableReason == "unsupported" || entry.UnavailableReason == "empty":
					mod.State.ModelsNotice.Set(a.sh.T(i18n.KeyBotsAguiProbeUnsupported))
				case entry.UnavailableReason == "signedOut":
					mod.State.ModelsNotice.Set(a.sh.T(i18n.KeyBotsAguiProbeSignedOut))
				case strings.TrimSpace(entry.ErrorDetail) != "":
					mod.State.ModelsNotice.Set(strings.TrimSpace(entry.ErrorDetail))
				}
			}
		})
	}()
}

func (a *shellDaemonBotActions) RefreshWorkEnvs() {
	if !a.ready() {
		return
	}
	a.runDaemonAction("", func(ctx context.Context, client *ipc.Client) error {
		var res struct {
			Environments []rpcv1.Environment `json:"environments"`
		}
		if err := client.Call(ctx, rpcv1.MethodEnvList, nil, &res); err != nil {
			return nil
		}
		opts := make([]botsui.BotEnvOption, 0, len(res.Environments))
		for _, env := range res.Environments {
			if env.Kind != coreprojects.EnvKindWSL || strings.TrimSpace(env.WSLDistro) == "" {
				continue
			}
			label := "WSL2 · " + strings.TrimSpace(env.WSLDistro)
			detail := strings.TrimSpace(env.WSLState)
			opts = append(opts, botsui.BotEnvOption{
				ID:     strings.TrimSpace(env.ID),
				Label:  label,
				Detail: detail,
			})
		}
		a.postBotsUI(nil, func(mod *botsui.Module) {
			mod.State.WorkEnvs.Set(opts)
			a.sh.bumpBots()
		})
		return nil
	})
}

func (a *shellDaemonBotActions) DiscoverRuntimeEnvs(envID, workingDir string) {
	if !a.ready() {
		return
	}
	cleanEnv := strings.TrimSpace(envID)
	cleanWD := strings.TrimSpace(workingDir)
	wantKey := cleanEnv + "|" + cleanWD
	a.postBotsUI(nil, func(mod *botsui.Module) {
		mod.State.RuntimeEnvsKey.Set(wantKey)
		mod.State.RuntimeEnvsLoading.Set(true)
	})
	a.runDaemonActionWithFinally("", func(ctx context.Context, client *ipc.Client) error {
		var res rpcv1.BotEnvDiscoverResult
		if err := client.Call(ctx, rpcv1.MethodBotEnvDiscover, rpcv1.BotEnvDiscoverParams{
			EnvID:      cleanEnv,
			WorkingDir: cleanWD,
		}, &res); err != nil {
			return err
		}
		opts := make([]botsui.BotRuntimeEnvOption, 0, len(res.RuntimeEnvs))
		for _, rt := range res.RuntimeEnvs {
			opts = append(opts, botsui.BotRuntimeEnvOption{
				Spec:   rt.Spec,
				Kind:   rt.Kind,
				Label:  rt.Label,
				Detail: rt.Detail,
			})
		}
		a.postBotsUI(nil, func(mod *botsui.Module) {
			if mod.State.RuntimeEnvsKey.Peek() != wantKey {
				return
			}
			mod.State.RuntimeEnvs.Set(opts)
			a.sh.bumpBots()
		})
		return nil
	}, func() {
		a.postBotsUI(nil, func(mod *botsui.Module) {
			if mod.State.RuntimeEnvsKey.Peek() == wantKey {
				mod.State.RuntimeEnvsLoading.Set(false)
			}
		})
	})
}

func (a *shellDaemonBotActions) RefreshImportSources(customPath string) {
	if !a.ready() {
		return
	}
	cleanPath := strings.TrimSpace(customPath)
	a.runDaemonAction("", func(ctx context.Context, client *ipc.Client) error {
		var detectRes rpcv1.BotImportDetectResult
		_ = client.Call(ctx, rpcv1.MethodBotImportDetect, rpcv1.BotImportDetectParams{}, &detectRes)
		sources := make([]botsui.ImportSourceOption, 0, len(detectRes.Sources))
		for _, src := range detectRes.Sources {
			sources = append(sources, botsui.ImportSourceOption{
				App:     src.App,
				Label:   firstNonEmptyString(src.Label, src.App),
				RootDir: src.RootDir,
			})
		}
		var planParams rpcv1.BotImportPlanParams
		if cleanPath != "" {
			app, root := parseImportSource(cleanPath, nil)
			planParams = rpcv1.BotImportPlanParams{App: app, RootDir: root}
		} else if len(detectRes.Sources) > 0 {
			src := detectRes.Sources[0]
			planParams = rpcv1.BotImportPlanParams{App: src.App, Label: src.Label, RootDir: src.RootDir}
		}
		var summary *botsui.ImportPlanSummary
		if planParams.RootDir != "" {
			var planRes rpcv1.BotImportPlanResult
			if err := client.Call(ctx, rpcv1.MethodBotImportPlan, planParams, &planRes); err == nil {
				summary = &botsui.ImportPlanSummary{
					SourceKind:     firstNonEmptyString(planRes.SourceKind, planParams.App),
					SourcePath:     firstNonEmptyString(planRes.RootDir, planParams.RootDir),
					ProposedName:   firstNonEmptyString(planRes.ProposedName, planParams.Label, filepath.Base(planParams.RootDir)),
					SkillsCount:    planRes.SkillsCount,
					SchedulesCount: planRes.SchedulesCount,
					RefusedSecrets: append([]string(nil), planRes.RefusedSecrets...),
				}
			}
		}
		a.postBotsUI(nil, func(mod *botsui.Module) {
			mod.State.ImportSources.Set(sources)
			mod.State.ImportPlan.Set(summary)
			a.sh.bumpBots()
		})
		return nil
	})
}

func (a *shellDaemonBotActions) BrowseFolder(title string, onPicked func(path string)) {
	if a.sh == nil || onPicked == nil {
		return
	}
	win := a.sh.win
	defaultDir := a.sh.activeWorkspaceRoot()
	dlgTitle := firstNonEmptyString(title, a.sh.T(i18n.KeyShellSelectProjectFolder))
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      win,
			Title:       dlgTitle,
			DefaultPath: defaultDir,
			Directory:   true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		picked := strings.TrimSpace(paths[0])
		if picked == "" {
			return
		}
		a.sh.postUI(func() {
			onPicked(picked)
		})
	}()
}

func (a *shellDaemonBotActions) CopyText(text, label string) {
	if a.sh == nil {
		return
	}
	clean := strings.TrimSpace(text)
	if clean == "" {
		return
	}
	a.sh.copyToClipboard(clean)
	lbl := strings.TrimSpace(label)
	if lbl == "" {
		lbl = clean
	}
	a.notifyBot(a.sh.Tf(i18n.KeyBotsCopiedLabel, lbl), kit.ToastInfo)
}

func (a *shellDaemonBotActions) OpenNeed(row botsui.NeedRow) {
	if !a.ready() {
		return
	}
	if row.BotID != "" {
		a.runDaemonAction("", func(ctx context.Context, client *ipc.Client) error {
			a.refreshBotsAndDetails(ctx, client, row.BotID)
			if row.ItemID != "" {
				_ = a.fetchAndMergeWorkItemDetail(ctx, client, row.BotID, row.ItemID)
				a.postBotsUI(nil, func(mod *botsui.Module) {
					mod.State.ActiveItemID.Set(row.ItemID)
				})
			}
			return nil
		})
	}
}

func (a *shellDaemonBotActions) OpenDigestEntry(entry botsui.DigestEntry) {
	if !a.ready() || strings.TrimSpace(entry.BotID) == "" {
		return
	}
	a.runDaemonAction("", func(ctx context.Context, client *ipc.Client) error {
		a.refreshBotsAndDetails(ctx, client, entry.BotID)
		if entry.ItemID != "" {
			_ = a.fetchAndMergeWorkItemDetail(ctx, client, entry.BotID, entry.ItemID)
			a.postBotsUI(nil, func(mod *botsui.Module) {
				mod.State.ActiveItemID.Set(entry.ItemID)
			})
		}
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

func (a *shellDaemonBotActions) formatLookAroundNotice(res rpcv1.BotLookAroundRunResult) string {
	status := strings.TrimSpace(res.Status)
	detail := strings.TrimSpace(res.Summary)
	if detail == "" {
		detail = strings.TrimSpace(res.Reason)
	}
	switch {
	case detail != "":
		return detail
	case res.SuggestionsAdded > 0:
		return a.sh.Tf(i18n.KeyBotsLookAroundFoundN, res.SuggestionsAdded)
	case strings.EqualFold(status, "ok"), res.Quiet, status == "":
		return a.sh.T(i18n.KeyShellWorkspaceScanCompleteNothingNew)
	default:
		return a.sh.T(i18n.KeyShellWorkspaceScan) + status
	}
}

func (a *shellDaemonBotActions) maybeHydrateFromDisk() {
	if !a.ready() || !a.sh.BotsEnabled() {
		return
	}
	if !a.sh.wb.ade.DaemonConnected() && !hasPersistedBotDirs(resolveDataDir(a.sh.cfg.DataDir)) {
		return
	}
	a.mu.Lock()
	if a.hydrated || a.hydrating {
		a.mu.Unlock()
		return
	}
	a.hydrating = true
	a.mu.Unlock()

	selectedBotID := ""
	hasImportPlan := false
	needLoading := false
	if mod := a.sh.wb.ade.BotsModule(); mod != nil && mod.State != nil {
		selectedBotID = mod.State.SelectedBotID.Peek()
		hasImportPlan = mod.State.ImportPlan.Peek() != nil
		needLoading = mod.State.BotsLoading != nil && len(mod.State.Bots.Peek()) == 0
	}
	if needLoading {
		a.postBotsUI(nil, func(mod *botsui.Module) {
			if mod.State.BotsLoading != nil && len(mod.State.Bots.Peek()) == 0 {
				mod.State.BotsLoading.Set(true)
			}
		})
	}

	go func() {
		ok := false
		defer func() {
			a.mu.Lock()
			a.hydrating = false
			if ok {
				a.hydrated = true
			}
			a.mu.Unlock()
			a.postBotsUI(nil, func(mod *botsui.Module) {
				if mod.State.BotsLoading != nil {
					mod.State.BotsLoading.Set(false)
				}
			})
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
		a.postBotsUI(nil, func(mod *botsui.Module) {
			mod.State.Bots.Set(summaries)
			if mod.State.BotsLoading != nil {
				mod.State.BotsLoading.Set(false)
			}
			a.sh.syncBotChatHomeSummaries()
			a.sh.bumpBots()
		})
		mod := a.sh.wb.ade.BotsModule()
		a.hydrateImportPlan(ctx, client, mod, hasImportPlan)
		if len(summaries) > 0 {
			targetID := selectedBotID
			if targetID == "" {
				targetID = summaries[0].ID
			}
			details := a.fetchBotDetails(ctx, client, targetID)
			a.postBotsUI(nil, func(mod *botsui.Module) {
				if details.hasRec && (mod.State.SelectedBotID.Peek() == "" || mod.State.SelectedBotID.Peek() == details.rec.ID) {
					if mod.State.SelectedBotID.Peek() == "" {
						mod.State.SelectedBotID.Set(details.rec.ID)
					}
					a.applyBotDetailsLocked(mod, details)
				} else {
					mod.State.SettingsLoading.Set(false)
				}
				a.sh.syncBotChatHomeSummaries()
				a.sh.bumpBots()
			})
		}
	}()
}

func (a *shellDaemonBotActions) hydrateImportPlan(
	ctx context.Context,
	client *ipc.Client,
	mod *botsui.Module,
	hasImportPlan bool,
) {
	if client == nil || mod == nil || mod.State == nil {
		return
	}
	var detectRes rpcv1.BotImportDetectResult
	if err := client.Call(ctx, rpcv1.MethodBotImportDetect, rpcv1.BotImportDetectParams{}, &detectRes); err != nil {
		return
	}
	sources := make([]botsui.ImportSourceOption, 0, len(detectRes.Sources))
	for _, src := range detectRes.Sources {
		sources = append(sources, botsui.ImportSourceOption{
			App:     src.App,
			Label:   firstNonEmptyString(src.Label, src.App),
			RootDir: src.RootDir,
		})
	}
	var summary *botsui.ImportPlanSummary
	if len(detectRes.Sources) > 0 && !hasImportPlan {
		src := detectRes.Sources[0]
		var planRes rpcv1.BotImportPlanResult
		if err := client.Call(ctx, rpcv1.MethodBotImportPlan, rpcv1.BotImportPlanParams{
			App:     src.App,
			Label:   src.Label,
			RootDir: src.RootDir,
		}, &planRes); err == nil {
			summary = &botsui.ImportPlanSummary{
				SourceKind:     firstNonEmptyString(planRes.SourceKind, src.App),
				SourcePath:     firstNonEmptyString(planRes.RootDir, src.RootDir),
				ProposedName:   firstNonEmptyString(planRes.ProposedName, src.Label),
				SkillsCount:    planRes.SkillsCount,
				SchedulesCount: planRes.SchedulesCount,
				RefusedSecrets: append([]string(nil), planRes.RefusedSecrets...),
			}
		}
	}
	a.postBotsUI(mod, func(mod *botsui.Module) {
		mod.State.ImportSources.Set(sources)
		if summary != nil && mod.State.ImportPlan.Peek() == nil {
			mod.State.ImportPlan.Set(summary)
		}
		a.sh.bumpBots()
	})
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
	var suggestRes rpcv1.BotSuggestListResult
	if err := client.Call(
		ctx, rpcv1.MethodBotSuggestList,
		rpcv1.BotSuggestListParams{BotID: cleanBotID}, &suggestRes,
	); err == nil {
		out.hasUpNext = true
		for _, sg := range suggestRes.Suggestions {
			if sg.Status != "" && sg.Status != "open" {
				continue
			}
			out.upNext = append(out.upNext, botsui.UpNextSuggestion{
				ID:      sg.ID,
				BotID:   cleanBotID,
				Title:   sg.Title,
				Summary: sg.Why,
				Ask:     sg.Ask,
				Source:  sg.Source,
			})
		}
	}
	var toolsRes rpcv1.BotToolsListResult
	if err := client.Call(
		ctx, rpcv1.MethodBotToolsList,
		rpcv1.BotToolsListParams{BotID: cleanBotID}, &toolsRes,
	); err == nil {
		out.hasTools = true
		for _, tl := range toolsRes.Tools {
			out.tools = append(out.tools, botsui.BotToolEntry{
				ID:          tl.Name,
				Name:        tl.Name,
				Kind:        tl.Kind,
				URL:         tl.URL,
				Command:     tl.Command,
				Args:        append([]string(nil), tl.Args...),
				AuthKind:    tl.AuthMode,
				AuthHeader:  tl.AuthHeader,
				Connected:   tl.Connected,
				NeedsSignIn: tl.NeedsSignIn,
				Problem:     tl.Problem,
			})
		}
	}
	var skillsRes rpcv1.BotSkillsListResult
	if err := client.Call(
		ctx, rpcv1.MethodBotSkillsList,
		rpcv1.BotSkillsListParams{BotID: cleanBotID}, &skillsRes,
	); err == nil {
		out.hasSkills = true
		for _, sk := range skillsRes.Own {
			out.ownSkills = append(out.ownSkills, botsui.BotSkillEntry{
				Name:        sk.Name,
				Description: sk.Description,
				Enabled:     sk.Enabled,
			})
		}
		for _, sk := range skillsRes.Linked {
			out.linkedSkills = append(out.linkedSkills, botsui.BotSkillEntry{
				Name:        sk.Name,
				Description: sk.Description,
				Linked:      true,
				Enabled:     sk.Enabled,
			})
		}
	}
	var memRes rpcv1.BotMemoryListResult
	if err := client.Call(
		ctx, rpcv1.MethodBotMemoryList,
		rpcv1.BotMemoryListParams{BotID: cleanBotID}, &memRes,
	); err == nil {
		out.hasMemory = true
		out.memoryText = memRes.MemoryText
		out.memoryTopics = memRes.TopicsCount
		for _, mh := range memRes.History {
			out.memoryHistory = append(out.memoryHistory, botsui.MemoryHistoryEntry{
				ID:         mh.ID,
				Version:    int(mh.Version),
				AuthorKind: mh.AuthorKind,
				Summary:    mh.Summary,
				CreatedAt:  mh.CreatedAt,
				CanUndo:    mh.Undoable,
			})
		}
	}
	pendingApprovals := a.fetchPendingApprovals(ctx, client)

	out.itemsView = make([]botsui.WorkItemView, 0, len(itemListRes.Items))
	out.needs = make([]botsui.NeedRow, 0, len(itemListRes.Items)+len(propListRes.Proposals)+len(pendingApprovals))
	for _, p := range pendingApprovals {
		if strings.TrimSpace(p.BotID) != cleanBotID {
			continue
		}
		out.needs = append(out.needs, a.needRowFromApproval(p, out.rec.Name))
	}
	for _, it := range itemListRes.Items {
		out.itemsView = append(out.itemsView, botsui.WorkItemView{
			ID:           it.UID,
			BotID:        it.BotID,
			Number:       it.Number,
			Version:      it.Version,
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
			Title:         a.sh.T(i18n.KeyShellSkillProposal) + p.SkillName,
			Detail:        p.Summary,
			ProposalID:    p.ID,
			ProposalSkill: p.SkillName,
			ProposalDiff:  p.ContentMD,
		})
	}
	return out
}

func (a *shellDaemonBotActions) applyBotDetailsLocked(mod *botsui.Module, details daemonBotDetails) {
	mod.State.Settings.Set(buildBotSettingsData(details.rec, details))
	mod.State.SettingsLoading.Set(false)
	mod.State.WorkItems.Set(details.itemsView)
	mod.State.NeedsYou.Set(details.needs)
	if details.hasUpNext {
		mod.State.UpNext.Set(details.upNext)
	}
	if details.hasSchedules {
		mod.State.Upcoming.Set(details.upcoming)
	}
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

func (a *shellDaemonBotActions) needRowFromApproval(p rpcv1.PendingApproval, botName string) botsui.NeedRow {
	return botsui.NeedRow{
		Key:         "appr:" + p.RequestID,
		BotID:       p.BotID,
		BotName:     botName,
		Kind:        botsui.NeedApproval,
		Approval:    true,
		Title:       firstNonEmptyString(p.Preview.Summary, p.Action, a.sh.T(i18n.KeyShellApprovalRequired)),
		Detail:      strings.TrimSpace(p.Reason),
		CommandChip: strings.TrimSpace(p.Preview.CommandPreview),
		ApprovalID:  p.RequestID,
	}
}

func workItemViewFromShow(shown rpcv1.BotItemShowResult, fallbackBotID string) botsui.WorkItemView {
	it := shown.Item
	botID := firstNonEmptyString(it.BotID, fallbackBotID)
	view := botsui.WorkItemView{
		ID:           it.UID,
		BotID:        botID,
		Number:       it.Number,
		Version:      it.Version,
		Title:        it.Title,
		Status:       it.Status,
		Urgency:      it.Urgency,
		Note:         it.Description,
		SnoozedUntil: it.SnoozedUntil,
	}
	for _, lk := range shown.Links {
		view.Links = append(view.Links, botsui.ItemLinkChip{
			Kind:   lk.Kind,
			Label:  firstNonEmptyString(lk.Label, lk.Ref),
			Target: lk.Ref,
		})
	}
	for _, ev := range shown.Events {
		summary := summarizeItemEvent(ev)
		view.Events = append(view.Events, botsui.WorkItemEventView{
			ID:        ev.ID,
			Kind:      ev.Kind,
			ActorKind: firstNonEmptyString(ev.Actor.Kind, ev.Actor.ID),
			Text:      summary,
			CreatedAt: ev.CreatedAt,
		})
		if strings.EqualFold(ev.Kind, "question") || strings.EqualFold(ev.Kind, "ask") {
			if q, _ := ev.Data["question"].(string); strings.TrimSpace(q) != "" {
				ask := botsui.WorkItemAsk{
					ID:       fmt.Sprintf("ev-%d", ev.ID),
					Question: strings.TrimSpace(q),
				}
				if rawOpts, ok := ev.Data["options"].([]any); ok {
					for _, ro := range rawOpts {
						switch v := ro.(type) {
						case string:
							if strings.TrimSpace(v) != "" {
								ask.Options = append(ask.Options, botsui.QuickOption{Label: strings.TrimSpace(v)})
							}
						case map[string]any:
							lbl, _ := v["label"].(string)
							rec, _ := v["recommended"].(bool)
							if strings.TrimSpace(lbl) != "" {
								ask.Options = append(ask.Options, botsui.QuickOption{
									Label:       strings.TrimSpace(lbl),
									Recommended: rec,
								})
							}
						}
					}
				}
				view.Asks = append(view.Asks, ask)
			}
		}
	}
	return view
}

func summarizeItemEvent(ev rpcv1.BotItemEvent) string {
	for _, k := range []string{"text", "comment", "note", "reason", "question", "status", "summary"} {
		if s, ok := ev.Data[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ev.Kind
}

func (a *shellDaemonBotActions) refreshBotsAndDetails(ctx context.Context, client *ipc.Client, botID string) {
	summaries, _ := a.fetchBotSummaries(ctx, client)
	details := a.fetchBotDetails(ctx, client, botID)

	a.postBotsUI(nil, func(mod *botsui.Module) {
		if summaries != nil {
			mod.State.Bots.Set(summaries)
		}
		if details.hasRec && (mod.State.SelectedBotID.Peek() == "" || mod.State.SelectedBotID.Peek() == details.rec.ID) {
			if mod.State.SelectedBotID.Peek() == "" {
				mod.State.SelectedBotID.Set(details.rec.ID)
			}
			a.applyBotDetailsLocked(mod, details)
		} else {
			mod.State.SettingsLoading.Set(false)
		}
		a.sh.syncBotChatHomeSummaries()
		a.sh.bumpBots()
	})
}

func (a *shellDaemonBotActions) snapshotChiefOpen() bool {
	if !a.ready() {
		return false
	}
	if mod := a.sh.wb.ade.BotsModule(); mod != nil && mod.State != nil {
		return mod.State.ChiefOfStaffOpen.Peek()
	}
	return false
}

func (a *shellDaemonBotActions) refreshChiefIfOpen(ctx context.Context, client *ipc.Client, chiefOpen bool) {
	if chiefOpen {
		a.refreshChiefOfStaffWithClient(ctx, client)
	}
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
		digest.Needs = append(digest.Needs, a.needRowFromApproval(p, botNames[p.BotID]))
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
		case "in-progress":
			if strings.EqualFold(it.Urgency, "urgent") || strings.EqualFold(it.Urgency, "now") {
				digest.Now = append(digest.Now, entry)
			} else {
				digest.BeingHandled = append(digest.BeingHandled, entry)
			}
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
	a.postBotsUI(nil, func(mod *botsui.Module) {
		if summaries != nil {
			mod.State.Bots.Set(summaries)
		}
		mod.State.ChiefOfStaff.Set(digest)
		a.sh.syncBotChatHomeSummaries()
		a.sh.bumpBots()
	})
}

func upcomingAutomationFromRecord(sc rpcv1.BotScheduleRecord) botsui.UpcomingAutomation {
	name := firstNonEmptyString(sc.Name, sc.TriggerID)
	hint := strings.TrimSpace(sc.NextRunAt)
	if sc.AutoDisabled {
		if hint != "" {
			hint += " (auto-disabled)"
		} else {
			hint = "auto-disabled"
		}
	}
	return botsui.UpcomingAutomation{
		ID:            sc.TriggerID,
		BotID:         sc.BotID,
		Name:          name,
		Schedule:      sc.Schedule,
		Prompt:        sc.Prompt,
		NextRunHint:   hint,
		LastRunAt:     sc.LastRunAt,
		LastSessionID: sc.LastSessionID,
		Paused:        !sc.Enabled || sc.AutoDisabled,
		Kind:          "schedule",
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
		normKind := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(ny.Kind)), "_", "-")
		switch normKind {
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

	seenHighlights := make(map[string]bool, len(digest.Now)+len(digest.Today)+len(digest.BeingHandled)+len(digest.Done)+len(digest.Needs))
	for _, n := range digest.Needs {
		seenHighlights[n.BotID+"\x00"+strings.TrimSpace(n.Title)] = true
	}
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

func (a *shellDaemonBotActions) CreateChat(botID string) {
	cleanID := strings.TrimSpace(botID)
	if cleanID == "" {
		return
	}
	wsRoot := a.sh.activeWorkspaceRoot()
	a.runDaemonAction(a.sh.T(i18n.KeyShellCreateChatSessionFailed), func(ctx context.Context, client *ipc.Client) error {
		var created rpcv1.BotSessionRecord
		if err := client.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
			BotID:        cleanID,
			WorkspaceDir: wsRoot,
		}, &created); err != nil {
			return err
		}
		summaries, _ := a.fetchBotSummaries(ctx, client)
		a.postBotsUI(nil, func(mod *botsui.Module) {
			if summaries != nil {
				mod.State.Bots.Set(summaries)
			} else {
				appendBotChatSummary(mod, created)
			}
			mod.State.CollapsedBots.Set(created.BotID, false)
			a.sh.OpenBotChatTab(created.BotID, created.ChatID, created.Title, true)
			a.sh.bumpBots()
		})
		return nil
	})
}

func (a *shellDaemonBotActions) DeleteChat(botID, chatID string) {
	cleanBot := strings.TrimSpace(botID)
	cleanChat := strings.TrimSpace(chatID)
	if cleanBot == "" || cleanChat == "" {
		return
	}
	a.runDaemonAction(a.sh.T(i18n.KeyShellDeleteFailed), func(ctx context.Context, client *ipc.Client) error {
		if err := client.Call(ctx, rpcv1.MethodBotSessionDelete, rpcv1.BotSessionDeleteParams{
			BotID:  cleanBot,
			ChatID: cleanChat,
		}, nil); err != nil {
			return err
		}
		summaries, _ := a.fetchBotSummaries(ctx, client)
		a.postBotsUI(nil, func(mod *botsui.Module) {
			a.sh.CloseBotChatTab(cleanBot, cleanChat)
			if summaries != nil {
				mod.State.Bots.Set(summaries)
			}
			a.sh.bumpBots()
		})
		return nil
	})
}

func (a *shellDaemonBotActions) fetchBotSummaries(ctx context.Context, client *ipc.Client) ([]botsui.BotSummary, error) {
	bots, err := a.listBots(ctx, client)
	if err != nil {
		return nil, err
	}
	botNames := make(map[string]string, len(bots))
	for _, b := range bots {
		botNames[b.ID] = b.Name
	}
	var sessRes rpcv1.BotSessionListResult
	sessionsByBot := make(map[string][]botsui.BotChatNode, len(bots))
	sessionsLoaded := false
	if err := client.Call(ctx, rpcv1.MethodBotSessionList, rpcv1.BotSessionListParams{}, &sessRes); err == nil {
		sessionsLoaded = true
		for _, rec := range sessRes.Sessions {
			sessionsByBot[rec.BotID] = append(sessionsByBot[rec.BotID], botsui.BotChatNode{
				ID:        rec.ChatID,
				Title:     rec.Title,
				IsDefault: rec.IsHome || strings.EqualFold(rec.ChatID, "default"),
			})
		}
	}
	var grpRes struct {
		Groups []struct {
			ID           string   `json:"id"`
			Name         string   `json:"name"`
			MemberBotIDs []string `json:"member_bot_ids"`
		} `json:"groups"`
	}
	groupsByBot := make(map[string][]botsui.BotGroupNode)
	if err := client.Call(ctx, rpcv1.MethodBotGroupList, struct{}{}, &grpRes); err == nil {
		for _, g := range grpRes.Groups {
			var members []string
			for _, id := range g.MemberBotIDs {
				if nm := botNames[id]; nm != "" {
					members = append(members, nm)
				}
			}
			node := botsui.BotGroupNode{ID: g.ID, Name: g.Name, MemberNames: members}
			for _, id := range g.MemberBotIDs {
				groupsByBot[id] = append(groupsByBot[id], node)
			}
		}
	}
	out := make([]botsui.BotSummary, 0, len(bots))
	for _, b := range bots {
		out = append(out, botSummaryFromRecord(b, sessionsByBot[b.ID], groupsByBot[b.ID], !sessionsLoaded))
	}
	return out, nil
}

func (a *shellDaemonBotActions) notifyBot(text string, tone kit.ToastTone) {
	a.postBotsUI(nil, func(mod *botsui.Module) {
		mod.State.Notice.Set(text)
		if a.sh.toasts != nil && strings.TrimSpace(text) != "" {
			a.sh.toasts.Push(kit.ToastItem{Title: text, Tone: tone})
		}
	})
}

func appendBotChatSummary(mod *botsui.Module, rec rpcv1.BotSessionRecord) {
	if mod == nil {
		return
	}
	cur := append([]botsui.BotSummary(nil), mod.State.Bots.Peek()...)
	for i := range cur {
		if cur[i].ID != rec.BotID {
			continue
		}
		chats := append([]botsui.BotChatNode(nil), cur[i].Chats...)
		chats = append(chats, botsui.BotChatNode{
			ID:        rec.ChatID,
			Title:     rec.Title,
			IsDefault: rec.IsHome,
		})
		cur[i].Chats = chats
		mod.State.Bots.Set(cur)
		return
	}
}

func botSummaryFromRecord(
	b rpcv1.BotRecord,
	chats []botsui.BotChatNode,
	groups []botsui.BotGroupNode,
	synthesizeDefault bool,
) botsui.BotSummary {
	if len(chats) == 0 && synthesizeDefault {
		chats = []botsui.BotChatNode{{
			ID:        "default",
			Title:     "Main chat",
			IsDefault: true,
		}}
	}
	return botsui.BotSummary{
		ID:            b.ID,
		Slug:          b.Slug,
		Name:          b.Name,
		Agent:         b.Agent,
		Model:         b.Model,
		Paused:        b.Paused,
		NeedsYouCount: b.NeedsYouCount,
		RunningCount:  b.RunningCount,
		Chats:         chats,
		Groups:        groups,
	}
}

type botAutoTitleTarget struct {
	botID  string
	chatID string
}

func (sh *Shell) snapshotBotAutoTitleTarget(sessID string) botAutoTitleTarget {
	botID, chatID, ok := sh.botForSessionID(sessID)
	if !ok || strings.EqualFold(chatID, "default") || strings.HasPrefix(chatID, "group-") {
		return botAutoTitleTarget{}
	}
	_, chatNode := sh.lookupBotChatNode(botID, chatID)
	if chatNode != nil {
		curTitle := strings.TrimSpace(chatNode.Title)
		if curTitle != "" {
			if _, isAuto := botsui.ParseAutoBotSessionNumber(curTitle); !isAuto && curTitle != chatID {
				return botAutoTitleTarget{}
			}
		}
	}
	return botAutoTitleTarget{botID: botID, chatID: chatID}
}

func (sh *Shell) registerForkedBotSession(
	ctx context.Context,
	client *ipc.Client,
	botID, chatID, title, wsRoot string,
) {
	if sh.wb == nil || sh.wb.ade == nil || client == nil || strings.TrimSpace(botID) == "" || strings.TrimSpace(chatID) == "" {
		return
	}
	var created rpcv1.BotSessionRecord
	if err := client.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID:        botID,
		ChatID:       chatID,
		Title:        title,
		WorkspaceDir: wsRoot,
	}, &created); err != nil {
		return
	}
	sh.refreshBotSummariesWithClient(ctx, client)
}

func (sh *Shell) maybeAutoTitleBotSession(ctx context.Context, client *ipc.Client, target botAutoTitleTarget, text string) {
	if target.botID == "" || target.chatID == "" {
		return
	}
	derived := deriveBotSessionTitleFromPrompt(text)
	if derived == "" {
		return
	}
	if err := client.Call(ctx, rpcv1.MethodBotSessionRename, rpcv1.BotSessionRenameParams{
		BotID:  target.botID,
		ChatID: target.chatID,
		Title:  derived,
	}, nil); err != nil {
		return
	}
	sh.postUI(func() {
		sh.UpdateBotChatTabTitle(target.botID, target.chatID, derived)
	})
	sh.refreshBotSummariesWithClient(ctx, client)
}

func (sh *Shell) refreshBotSummariesWithClient(ctx context.Context, client *ipc.Client) {
	if sh.wb == nil || sh.wb.ade == nil || client == nil {
		return
	}
	mod := sh.wb.ade.BotsModule()
	if mod == nil {
		return
	}
	da := newShellDaemonBotActions(sh)
	summaries, err := da.fetchBotSummaries(ctx, client)
	if err != nil || summaries == nil {
		return
	}
	sh.postUI(func() {
		if m := sh.wb.ade.BotsModule(); m != nil {
			m.State.Bots.Set(summaries)
			sh.syncBotChatHomeSummaries()
			sh.bumpBots()
		}
	})
}

func deriveBotSessionTitleFromPrompt(prompt string) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(prompt)), " ")
	runes := []rune(clean)
	const maxRunes = 36
	if len(runes) > maxRunes {
		return strings.TrimSpace(string(runes[:maxRunes])) + "…"
	}
	return clean
}

func buildBotSettingsData(b rpcv1.BotRecord, details daemonBotDetails) botsui.BotSettingsData {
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
	if details.hasMemory && details.memoryText != "" {
		memText = details.memoryText
	}
	out := botsui.BotSettingsData{
		BotID:                b.ID,
		Folder:               b.Folder,
		Name:                 b.Name,
		Agent:                b.Agent,
		Model:                b.Model,
		Effort:               b.Effort,
		PermissionMode:       b.PermissionMode,
		EnvID:                b.EnvID,
		WorkingDir:           b.WorkingDir,
		RuntimeEnv:           b.RuntimeEnv,
		CodexHome:            b.CLIHomeOverrides["codex"],
		PiAgentDir:           b.CLIHomeOverrides["pi"],
		ClaudeConfigDir:      b.CLIHomeOverrides["claude"],
		GeminiDir:            b.CLIHomeOverrides["agy"],
		AGUIEndpoint:         b.CLIHomeOverrides["agui"],
		AGUIAuthHeader:       b.CLIHomeOverrides["agui_auth_header"],
		AGUIHasAuthToken:     b.AGUIHasAuthToken,
		AllowWorkerApprovals: b.AllowWorkerApprovals,
		LookAroundEnabled:    b.LookAroundEnabled,
		TidyUpEnabled:        b.TidyUpEnabled,
		SkillLearningEnabled: b.SkillLearningEnabled,
		SoulText:             soulText,
		MemoryText:           memText,
		Paused:               b.Paused,
	}
	if details.hasMemory {
		out.MemoryTopicsCount = details.memoryTopics
		out.MemoryHistory = details.memoryHistory
	}
	if details.hasTools {
		out.Tools = details.tools
	}
	if details.hasSkills {
		out.OwnSkills = details.ownSkills
		out.LinkedSkills = details.linkedSkills
	}
	return out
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
