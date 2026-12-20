package desktop

import (
	"context"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/config"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/preview"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (sh *Shell) BotsEnabled() bool {
	if sh.botsEnabledSig == nil {
		return false
	}
	return sh.botsEnabledSig.Peek()
}

// SetBotsEnabled updates and persists Settings.BotsEnabled, live-wiring the
// Bots left sidebar tab and ADEHost runtime suspension without deleting disk data.
func (sh *Shell) SetBotsEnabled(enabled bool) error {
	sh.mutateSettings(func(st *config.Settings) {
		st.BotsEnabled = enabled
	})
	if enabled {
		sh.botsEnabledSig.Set(true)
		if sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.DaemonConnected() {
			_ = sh.ensureBotsModule()
		}
		sh.bumpBots()
		return nil
	}
	return sh.DisableBots(context.Background())
}

// DisableBots suspends the Bots plugin module and daemon runtime (if connected),
// hides the Bots section in the unified Workspace sidebar, and closes PaneBotHome.
func (sh *Shell) DisableBots(ctx context.Context) error {
	if sh.botsEnabledSig != nil {
		sh.botsEnabledSig.Set(false)
	}
	if sh.wb != nil {
		if sh.inspector != nil && sh.inspector.Peek() == PaneBotHome {
			sh.inspector.Set(PaneEditor)
			if sh.mode.Peek() == ModeSplit {
				sh.SetMode(ModeTerminal)
			}
		}
	}
	var err error
	if sh.wb != nil && sh.wb.ade != nil {
		err = sh.wb.ade.DisableBots(ctx)
	}
	sh.bumpBots()
	sh.bumpChrome()
	return err
}

func (sh *Shell) bumpBots() {
	if sh.botsRev != nil {
		sh.botsRev.Set(sh.botsRev.Peek() + 1)
	}
}

func (sh *Shell) ensureBotsModule() *botsui.Module {
	if sh.wb == nil || sh.wb.ade == nil || !sh.BotsEnabled() {
		return nil
	}
	if mod := sh.wb.ade.BotsModule(); mod != nil {
		return mod
	}
	return sh.wb.ade.EnableBots(sh.buildBotActions())
}

// OpenBotHomePane opens the right-hand Bot Home panel for botID when Bots are enabled.
func (sh *Shell) OpenBotHomePane(botID string) *botsui.Module {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return nil
	}
	if clean := strings.TrimSpace(botID); clean != "" {
		mod.State.SelectedBotID.Set(clean)
	}
	mod.State.ChiefOfStaffOpen.Set(false)
	sh.settingsState.Active.Set(false)
	sh.bumpBots()
	sh.openInspectorPane(PaneBotHome)
	return mod
}

// OpenChiefOfStaffPane opens the cross-bot Chief of Staff digest inside PaneBotHome.
func (sh *Shell) OpenChiefOfStaffPane() *botsui.Module {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return nil
	}
	mod.State.ChiefOfStaffOpen.Set(true)
	sh.settingsState.Active.Set(false)
	sh.bumpBots()
	sh.openInspectorPane(PaneBotHome)
	return mod
}

// OpenBotChatTab opens or reuses a Bot chat tab. When focus is false, the tab
// is registered in the background without stealing the user's active tab.
func (sh *Shell) OpenBotChatTab(botID, chatID, title string, focus bool) string {
	if sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	cleanBot := strings.TrimSpace(botID)
	cleanChat := strings.TrimSpace(chatID)
	if cleanChat == "" {
		cleanChat = "default"
	}
	sessID := fmt.Sprintf("bot-%s-%s", cleanBot, cleanChat)
	tabID := chatTabPrefix + sessID
	cleanTitle := strings.TrimSpace(title)
	var bot *botsui.BotSummary
	if mod := sh.wb.ade.BotsModule(); mod != nil {
		for _, b := range mod.State.Bots.Peek() {
			if b.ID == cleanBot {
				copyBot := b
				bot = &copyBot
				break
			}
		}
	}
	if cleanTitle == "" || strings.EqualFold(cleanTitle, "default") {
		if bot != nil && strings.TrimSpace(bot.Name) != "" {
			cleanTitle = strings.TrimSpace(bot.Name)
		} else {
			cleanTitle = cleanChat
		}
	}
	sess := sh.openConfiguredChatSession(sessID, cleanTitle)
	if sess == nil {
		return ""
	}
	sess.EnableOpenUI = true
	if bot != nil {
		sess.BotHomeName.Set(bot.Name)
		if strings.TrimSpace(bot.Agent) != "" {
			sess.AgentID.Set(bot.Agent)
			sess.AgentLabel.Set(chatui.AgentDisplayName(bot.Agent))
		}
		if strings.TrimSpace(bot.Model) != "" {
			sess.ModelID.Set(bot.Model)
			sess.ModelLabel.Set(bot.Model)
		}
	}
	if sh.wb.ade.DaemonConnected() {
		if len(sess.Rows.Peek()) == 0 {
			go sh.hydrateChatHistoryAsync(sess)
		}
		if len(sess.Models.Peek()) == 0 && !sess.ModelsLoading.Peek() {
			sh.fetchChatModelsAsync(sess, sess.AgentID.Peek(), false, false)
		}
	}

	entries := sh.chatTabs.Peek()
	if _, _, exists := findChatTab(entries, tabID); !exists {
		next := append([]chatTabEntry(nil), entries...)
		next = append(next, chatTabEntry{ID: tabID, SessionID: sessID, Title: cleanTitle})
		sh.chatTabs.Set(next)
		sh.bumpTabs()
	}
	if focus {
		sh.ActivateChatTab(tabID)
	}
	return tabID
}

// OpenBotFilePreview loads path into the preview panel. When focus is false,
// it updates the preview buffer in the background without stealing focus.
func (sh *Shell) OpenBotFilePreview(path string, focus bool) error {
	if sh.wb == nil || sh.wb.previewState == nil {
		return fmt.Errorf("desktop: preview panel unavailable")
	}
	root := sh.activeWorkspaceRoot()
	link, err := preview.ResolveLink(path, root, sh.wb.host, sh.wb.mapper)
	if err != nil {
		return err
	}
	if err := sh.wb.previewState.OpenLink(context.Background(), link); err != nil {
		return err
	}
	if focus {
		sh.settingsState.Active.Set(false)
		sh.openInspectorPane(PanePreview)
	}
	return nil
}

// OpenBotDiffReview refreshes worktree diffs and opens PaneReview when focus is true.
func (sh *Shell) OpenBotDiffReview(_, _ string, focus bool) {
	if sh.wb == nil {
		return
	}
	if root := sh.activeWorkspaceRoot(); root != "" {
		sh.refreshGitAsync(root, "")
	}
	if focus {
		sh.settingsState.Active.Set(false)
		sh.openInspectorPane(PaneReview)
	}
}

// OpenBotWorkerTerminal opens a terminal tab for a worker. When focus is false,
// the newly opened tab stays in the background without disturbing active tabs.
func (sh *Shell) OpenBotWorkerTerminal(_, _, cwd string, focus bool) (string, error) {
	if sh.workspace == nil {
		return "", fmt.Errorf("desktop: workspace unavailable")
	}
	prevTab := sh.workspace.ActiveTabID()
	prevChat := sh.ActiveChatTabID()
	spec := sh.defaultLaunchSpec()
	if clean := strings.TrimSpace(cwd); clean != "" {
		spec.CWD = clean
	}
	tab, err := sh.workspace.OpenTab(context.Background(), spec)
	if err != nil {
		return "", err
	}
	if !focus {
		if prevTab != "" && prevTab != tab.ID {
			_ = sh.workspace.SelectTab(prevTab)
		}
		if prevChat != "" {
			sh.activeChatTab.Set(prevChat)
			sh.workspace.DetachActiveTab()
		}
		sh.bumpTabs()
		return tab.ID, nil
	}
	sh.settingsState.Active.Set(false)
	sh.activeChatTab.Set("")
	sh.syncActiveTabMetadata()
	sh.postUI(sh.focusActiveTerminal)
	return tab.ID, nil
}

func (sh *Shell) activeWorkspaceRoot() string {
	if sh.wb != nil && sh.wb.reviewState != nil {
		if root := strings.TrimSpace(sh.wb.reviewState.RepoRoot()); root != "" {
			return root
		}
	}
	if sh.activeCWD != nil {
		return strings.TrimSpace(sh.activeCWD.Peek())
	}
	return ""
}

type shellBotActions struct {
	botsui.BotActions
	sh *Shell
}

func (a *shellBotActions) OpenBotHome(botID string) {
	a.sh.OpenBotHomePane(botID)
	a.BotActions.OpenBotHome(botID)
}

func (a *shellBotActions) OpenChat(botID, chatID string) {
	a.sh.OpenBotChatTab(botID, chatID, chatID, true)
	a.BotActions.OpenChat(botID, chatID)
}

func (a *shellBotActions) OpenGroup(botID, groupID string) {
	a.sh.OpenBotChatTab(botID, "group-"+groupID, a.sh.T(i18n.KeyShellGroup)+groupID, true)
	a.BotActions.OpenGroup(botID, groupID)
}

func (a *shellBotActions) OpenWorkerTerminal(botID, workerID string) {
	_, _ = a.sh.OpenBotWorkerTerminal(botID, workerID, "", true)
	a.BotActions.OpenWorkerTerminal(botID, workerID)
}

func (a *shellBotActions) OpenWorkerDiff(botID, workerID string) {
	a.sh.OpenBotDiffReview(botID, workerID, true)
	a.BotActions.OpenWorkerDiff(botID, workerID)
}

func (a *shellBotActions) OpenNewBotWizard() {
	a.sh.bumpBots()
	a.BotActions.OpenNewBotWizard()
}

func (a *shellBotActions) OpenChiefOfStaff() {
	a.sh.OpenChiefOfStaffPane()
	a.BotActions.OpenChiefOfStaff()
}

func (a *shellBotActions) OpenLinkChip(botID string, chip botsui.ItemLinkChip) {
	switch strings.ToLower(strings.TrimSpace(chip.Kind)) {
	case "file":
		_ = a.sh.OpenBotFilePreview(chip.Target, true)
	case "diff":
		a.sh.OpenBotDiffReview(botID, chip.Target, true)
	}
	a.BotActions.OpenLinkChip(botID, chip)
}

func (a *shellBotActions) OpenNeed(row botsui.NeedRow) {
	if row.BotID != "" {
		a.sh.OpenBotHomePane(row.BotID)
	}
	a.BotActions.OpenNeed(row)
}

func (a *shellBotActions) OpenDigestEntry(entry botsui.DigestEntry) {
	if entry.BotID != "" {
		a.sh.OpenBotHomePane(entry.BotID)
	}
	a.BotActions.OpenDigestEntry(entry)
}

func (sh *Shell) buildBotActions() botsui.BotActions {
	base := sh.cfg.BotsActions
	if base == nil {
		base = newShellDaemonBotActions(sh)
	}
	return &shellBotActions{BotActions: base, sh: sh}
}

func (sh *Shell) renderBotsSidebarPanel(tokens kit.Tokens, onCollapse func()) {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return
	}
	if sa, ok := mod.Actions.(*shellBotActions); ok {
		if da, ok := sa.BotActions.(*shellDaemonBotActions); ok {
			da.maybeHydrateFromDisk()
		}
	}
	botsui.SidebarView(botsui.SidebarProps{
		Tokens:     tokens,
		Module:     mod,
		OnCollapse: onCollapse,
		ActiveSurface: func() bool {
			return sh.mode != nil && sh.mode.Get() == ModeSplit &&
				sh.inspector != nil && sh.inspector.Get() == PaneBotHome &&
				!mod.State.ChiefOfStaffOpen.Get()
		},
		ActiveChatKey: func() string {
			if sh.activeChatTab == nil {
				return ""
			}
			return strings.TrimPrefix(sh.activeChatTab.Get(), chatTabPrefix)
		},
	})
}

func (sh *Shell) renderBotHomePane(tokens kit.Tokens) {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return
	}
	botsui.HomePanelView(botsui.HomePanelProps{
		Tokens:  tokens,
		Module:  mod,
		OnClose: func() { sh.SetMode(ModeTerminal) },
	})
}

func (sh *Shell) renderNewBotWizardOverlay(tokens kit.Tokens) {
	if sh.botsEnabledSig == nil {
		return
	}
	p := tokens.Palette
	ui.Dynamic(func() {
		if !sh.botsEnabledSig.Get() || sh.wb == nil || sh.wb.ade == nil {
			return
		}
		mod := sh.wb.ade.BotsModule()
		if mod == nil {
			if sh.botsRev != nil {
				_ = sh.botsRev.Get()
			}
			return
		}
		ui.Untrack(func() struct{} {
			ui.Watch(mod.State.WizardOpen.Get, func(open, prev bool) {
				if !open && prev {
					mod.State.ResetWizardDraft()
				}
			})
			ui.DialogBase(mod.State.WizardOpen, func(backdrop, panel ui.Element) {
				backdrop.Style(
					s.Position(s.Absolute),
					s.Insets(0),
					s.ZIndex(60),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Padding(24),
					s.Background(kit.DialogScrim(p)),
					kit.ModalBackdropMotion(),
				)
				panel.Style(
					s.Width(s.Fill),
					s.MaxWidth(600),
					s.MaxHeight(680),
					s.Background(s.Transparent),
					kit.ModalPanelMotion(),
				)
				botsui.CreationWizardView(botsui.WizardProps{
					Tokens: tokens,
					Module: mod,
				})
			})
			return struct{}{}
		})
	})
}
