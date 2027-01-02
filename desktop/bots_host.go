package desktop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"weak"

	corebots "github.com/Rycen7822/NeoWarp/core/bots"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (sh *Shell) BotsEnabled() bool {
	if sh.botsEnabledSig == nil {
		return false
	}
	return sh.botsEnabledSig.Peek()
}

// SetBotsEnabled updates Settings.BotsEnabled and toggles Bots runtime without deleting disk data.
func (sh *Shell) SetBotsEnabled(enabled bool) error {
	sh.mutateSettings(func(st *config.Settings) {
		st.BotsEnabled = enabled
	})
	if enabled {
		sh.livestreamSuspended.Store(false)
		sh.botsEnabledSig.Set(true)
		if sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.DaemonConnected() {
			_ = sh.ensureBotsModule()
		}
		sh.bumpBots()
		return nil
	}
	return sh.DisableBots(context.Background())
}

// DisableBots closes Bot chat tabs and PaneBotHome, and suspends Bots runtime cleanly.
func (sh *Shell) DisableBots(ctx context.Context) error {
	if sh.botsEnabledSig != nil {
		sh.botsEnabledSig.Set(false)
	}
	sh.closeAllBotChatTabs()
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
	sh.syncBotHomeOpenIndicators()
	sh.bumpBots()
	sh.bumpChrome()
	return err
}

func (sh *Shell) closeAllBotChatTabs() {
	if sh.chatTabs == nil {
		return
	}
	var toClose []string
	for _, entry := range sh.chatTabs.Peek() {
		if isBotChatSessionID(entry.SessionID) {
			toClose = append(toClose, entry.ID)
		}
	}
	for _, tabID := range toClose {
		sh.CloseChatTab(tabID)
	}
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
		if mod.State != nil && mod.State.OnCollapseChange == nil {
			mod.State.OnCollapseChange = sh.persistSidebarLayout
		}
		return mod
	}
	mod := sh.wb.ade.EnableBots(sh.buildBotActions())
	if mod != nil && mod.State != nil {
		if saved := sh.savedCollapsedBots(); len(saved) > 0 && mod.State.CollapsedBots != nil {
			mod.State.CollapsedBots.Replace(saved...)
		}
		mod.State.OnCollapseChange = sh.persistSidebarLayout
	}
	return mod
}

func (sh *Shell) clearProjectSidebarSelection() {
	if sh.wb == nil || sh.wb.projectsState == nil {
		return
	}
	sh.wb.projectsState.ClearActiveSelection()
}

// SelectBotFromUI focuses the Bot's chat tab without forcing split mode, syncing PaneBotHome if open.
func (sh *Shell) SelectBotFromUI(botID string) {
	cleanID := strings.TrimSpace(botID)
	if cleanID == "" {
		return
	}
	mod := sh.ensureBotsModule()
	if mod == nil {
		return
	}
	chatID := sh.lastOpenChatForBot(cleanID)
	if chatID == "" {
		chatID = sh.firstKnownChatForBot(cleanID)
	}
	if chatID != "" {
		sh.OpenBotChatTab(cleanID, chatID, "", true)
	} else if sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.DaemonConnected() && mod.Actions != nil {
		mod.Actions.CreateChat(cleanID)
	} else {
		sh.OpenBotChatTab(cleanID, "default", "", true)
	}
	if sh.isBotHomePaneOpen() {
		mod.State.SelectedBotID.Set(cleanID)
		mod.State.ChiefOfStaffOpen.Set(false)
		mod.State.SettingsOpen.Set(false)
		mod.State.SettingsPage.Set("root")
		mod.State.ActiveItemID.Set("")
		sh.syncBotHomeOpenIndicators()
		sh.bumpBots()
	}
}

func (sh *Shell) firstKnownChatForBot(botID string) string {
	if sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	mod := sh.wb.ade.BotsModule()
	if mod == nil {
		return ""
	}
	for _, b := range mod.State.Bots.Peek() {
		if b.ID == botID {
			if len(b.Chats) > 0 {
				if cid := strings.TrimSpace(b.Chats[0].ID); cid != "" {
					return cid
				}
				return "default"
			}
			return ""
		}
	}
	return ""
}

func (sh *Shell) lastOpenChatForBot(botID string) string {
	if sh.chatTabs == nil {
		return ""
	}
	prefix := "bot-" + strings.TrimSpace(botID) + "-"
	if active := strings.TrimPrefix(sh.ActiveChatTabID(), chatTabPrefix); strings.HasPrefix(active, prefix) {
		return strings.TrimPrefix(active, prefix)
	}
	entries := sh.chatTabs.Peek()
	for i := len(entries) - 1; i >= 0; i-- {
		if strings.HasPrefix(entries[i].SessionID, prefix) {
			return strings.TrimPrefix(entries[i].SessionID, prefix)
		}
	}
	return ""
}

func (sh *Shell) isBotHomePaneOpen() bool {
	return sh.mode != nil && sh.mode.Peek() == ModeSplit &&
		sh.inspector != nil && sh.inspector.Peek() == PaneBotHome
}

func (sh *Shell) syncBotHomeSelectionOnChatFocus(botID string) {
	if !sh.isBotHomePaneOpen() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	mod := sh.wb.ade.BotsModule()
	if mod == nil || mod.State.ChiefOfStaffOpen.Peek() {
		return
	}
	if mod.State.SelectedBotID.Peek() == botID {
		return
	}
	mod.State.SelectedBotID.Set(botID)
	mod.State.SettingsOpen.Set(false)
	mod.State.SettingsPage.Set("root")
	mod.State.ActiveItemID.Set("")
	if sa, ok := mod.Actions.(*shellBotActions); ok {
		sa.BotActions.SelectBot(botID)
	}
}

func (sh *Shell) ToggleBotHomeForSession(sessID string) {
	botID, _, ok := sh.botForSessionID(sessID)
	if !ok {
		return
	}
	mod := sh.ensureBotsModule()
	if mod == nil {
		return
	}
	if sh.isBotHomePaneOpen() && !mod.State.ChiefOfStaffOpen.Peek() && mod.State.SelectedBotID.Peek() == botID {
		sh.SetMode(ModeTerminal)
		sh.syncBotHomeOpenIndicators()
		return
	}
	sh.OpenBotHomePane(botID)
	if sa, ok := mod.Actions.(*shellBotActions); ok {
		sa.BotActions.OpenBotHome(botID)
	}
}

func (sh *Shell) syncBotHomeOpenIndicators() {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	mod := sh.wb.ade.BotsModule()
	paneOpen := sh.isBotHomePaneOpen()
	selectedBot := ""
	chiefOpen := false
	if mod != nil {
		selectedBot = mod.State.SelectedBotID.Peek()
		chiefOpen = mod.State.ChiefOfStaffOpen.Peek()
	}
	sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
		if sess == nil || sess.BotHomeOpen == nil {
			return
		}
		botID, _, ok := sh.botForSessionID(sess.SessionID)
		if !ok {
			sess.BotHomeOpen.Set(false)
			return
		}
		sess.BotHomeOpen.Set(paneOpen && !chiefOpen && selectedBot == botID)
	})
}

func (sh *Shell) syncBotChatHomeSummaries() {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	mod := sh.wb.ade.BotsModule()
	if mod == nil {
		return
	}
	byID := make(map[string]botsui.BotSummary)
	for _, b := range mod.State.Bots.Peek() {
		byID[b.ID] = b
	}
	sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
		if sess == nil {
			return
		}
		botID, _, ok := sh.botForSessionID(sess.SessionID)
		if !ok {
			return
		}
		bot, found := byID[botID]
		if !found {
			return
		}
		sess.BotHomeName.Set(bot.Name)
		sess.BotHomeSummary.Set(sh.formatBotHomeSummary(bot))
	})
}

func (sh *Shell) formatBotHomeSummary(bot botsui.BotSummary) string {
	var parts []string
	if bot.NeedsYouCount > 0 {
		parts = append(parts, sh.Tf(i18n.KeyBotsDNeedsYou, bot.NeedsYouCount))
	}
	if bot.RunningCount > 0 {
		parts = append(parts, sh.Tf(i18n.KeyCommonDRunning, bot.RunningCount))
	}
	if bot.Paused {
		parts = append(parts, sh.T(i18n.KeyBotsPaused))
	}
	return strings.Join(parts, " · ")
}

func (sh *Shell) cacheBotRecord(rec rpcv1.BotRecord) {
	cleanID := strings.TrimSpace(rec.ID)
	if cleanID == "" {
		return
	}
	sh.botMetaMu.Lock()
	if sh.botMeta == nil {
		sh.botMeta = make(map[string]rpcv1.BotRecord)
	}
	sh.botMeta[cleanID] = rec
	sh.botMetaMu.Unlock()
}

func (sh *Shell) cachedBotRecord(botID string) (rpcv1.BotRecord, bool) {
	sh.botMetaMu.RLock()
	rec, ok := sh.botMeta[strings.TrimSpace(botID)]
	sh.botMetaMu.RUnlock()
	return rec, ok
}

func (sh *Shell) botFolderForID(botID string) string {
	cleanID := strings.TrimSpace(botID)
	if rec, ok := sh.cachedBotRecord(cleanID); ok && strings.TrimSpace(rec.Folder) != "" {
		return strings.TrimSpace(rec.Folder)
	}
	if sh.wb != nil && sh.wb.ade != nil {
		if mod := sh.wb.ade.BotsModule(); mod != nil {
			for _, b := range mod.State.Bots.Peek() {
				if b.ID != cleanID {
					continue
				}
				if slug := strings.TrimSpace(b.Slug); slug != "" {
					if dataDir := resolveDataDir(sh.cfg.DataDir); dataDir != "" {
						cand := filepath.Join(dataDir, "bots", slug)
						if info, err := os.Stat(cand); err == nil && info.IsDir() {
							return cand
						}
					}
				}
				for _, ch := range b.Chats {
					for _, w := range ch.Workers {
						if strings.TrimSpace(w.WorktreePath) != "" {
							return strings.TrimSpace(w.WorktreePath)
						}
					}
				}
			}
		}
	}
	return sh.activeWorkspaceRoot()
}

func (sh *Shell) botNameForSessionID(sessID string) string {
	botID, _, ok := sh.botForSessionID(sessID)
	if !ok {
		return ""
	}
	if bot, _ := sh.lookupBotChatNode(botID, ""); bot != nil && strings.TrimSpace(bot.Name) != "" {
		return strings.TrimSpace(bot.Name)
	}
	if rec, ok := sh.cachedBotRecord(botID); ok && strings.TrimSpace(rec.Name) != "" {
		return strings.TrimSpace(rec.Name)
	}
	return ""
}

func (sh *Shell) OpenBotHomePane(botID string) *botsui.Module {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return nil
	}
	clean := strings.TrimSpace(botID)
	if clean == "" && mod.State.SelectedBotID.Peek() == "" {
		if bots := mod.State.Bots.Peek(); len(bots) > 0 {
			clean = bots[0].ID
		}
	}
	if clean != "" {
		mod.State.SelectedBotID.Set(clean)
	}
	mod.State.ChiefOfStaffOpen.Set(false)
	mod.State.SettingsOpen.Set(false)
	mod.State.SettingsPage.Set("root")
	mod.State.ActiveItemID.Set("")
	sh.settingsState.Active.Set(false)
	sh.clearProjectSidebarSelection()
	sh.bumpBots()
	sh.openInspectorPane(PaneBotHome)
	return mod
}

func (sh *Shell) OpenBotSettingsPane(botID string) *botsui.Module {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return nil
	}
	clean := strings.TrimSpace(botID)
	if clean == "" && mod.State.SelectedBotID.Peek() == "" {
		if bots := mod.State.Bots.Peek(); len(bots) > 0 {
			clean = bots[0].ID
		}
	}
	if clean != "" {
		if mod.State.Settings.Peek().BotID != clean {
			mod.State.SettingsLoading.Set(true)
		}
		mod.State.SelectedBotID.Set(clean)
	}
	mod.State.ChiefOfStaffOpen.Set(false)
	mod.State.ActiveItemID.Set("")
	mod.State.SettingsPage.Set("root")
	mod.State.SettingsOpen.Set(true)
	sh.settingsState.Active.Set(false)
	sh.bumpBots()
	sh.openInspectorPane(PaneBotHome)
	return mod
}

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

func (sh *Shell) ToggleChiefOfStaffPane() *botsui.Module {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return nil
	}
	if sh.isBotHomePaneOpen() && mod.State.ChiefOfStaffOpen.Peek() {
		mod.State.ChiefOfStaffOpen.Set(false)
		sh.SetMode(ModeTerminal)
		sh.bumpBots()
		return mod
	}
	sh.OpenChiefOfStaffPane()
	if sa, ok := mod.Actions.(*shellBotActions); ok {
		sa.BotActions.OpenChiefOfStaff()
	}
	return mod
}

// OpenBotChatTab opens or reuses a Bot chat tab; focus=false keeps it in the background.
func (sh *Shell) OpenBotChatTab(botID, chatID, title string, focus bool) string {
	return sh.openBotChatTab(botID, chatID, title, focus, true)
}

func (sh *Shell) openBotChatTab(botID, chatID, title string, focus, hydrate bool) string {
	if sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	sh.livestreamSuspended.Store(false)
	cleanBot := strings.TrimSpace(botID)
	cleanChat := strings.TrimSpace(chatID)
	if cleanChat == "" {
		cleanChat = "default"
	}
	sessID := fmt.Sprintf("bot-%s-%s", cleanBot, cleanChat)
	tabID := chatTabPrefix + sessID
	bot, chatNode := sh.lookupBotChatNode(cleanBot, cleanChat)
	cleanTitle := sh.formatBotChatTabTitle(bot, chatNode, cleanChat, title)
	isNew := sh.wb.ade.ChatSession(sessID) == nil
	sess := sh.openConfiguredChatSessionWithOptions(sessID, cleanTitle, chatOpenOptions{SkipProbe: true})
	if sess == nil {
		return ""
	}
	sess.EnableOpenUI = true
	sess.IsBotSession = true
	if strings.TrimSpace(cleanTitle) != "" {
		sess.Title.Set(cleanTitle)
	}
	if bot != nil {
		sess.BotHomeName.Set(bot.Name)
		sess.BotHomeSummary.Set(sh.formatBotHomeSummary(*bot))
		if isNew || strings.TrimSpace(sess.AgentID.Peek()) == "" {
			if ag := chatui.CanonicalAgentID(bot.Agent); ag != "" {
				sess.AgentID.Set(ag)
				sess.AgentLabel.Set(chatui.AgentDisplayName(ag))
			}
		}
		if isNew || strings.TrimSpace(sess.ModelID.Peek()) == "" {
			if m := strings.TrimSpace(bot.Model); m != "" {
				sess.ModelID.Set(m)
				sess.ModelLabel.Set(resolveModelDisplayLabel(sess.Models.Peek(), m, ""))
			}
		}
	}
	if isNew {
		var permRaw, effortRaw string
		if rec, ok := sh.cachedBotRecord(cleanBot); ok {
			permRaw = rec.PermissionMode
			effortRaw = rec.Effort
			if b := botTabWorkspaceBinding(rec); b.EnvID != "" || b.WorkspaceDir != "" {
				sh.setChatSessionBinding(sessID, b)
			}
		} else if mod := sh.wb.ade.BotsModule(); mod != nil {
			if st := mod.State.Settings.Peek(); st.BotID == cleanBot {
				permRaw = st.PermissionMode
				effortRaw = st.Effort
			}
		}
		curPerm := sess.PermissionMode.Peek()
		if perm, ok := parsePermissionModeValue(permRaw); ok {
			curPerm = perm
		}
		sess.PermissionMode.Set(normalizeChatPermissionMode(sh.effectiveChatAgent(sess), curPerm))
		if !chatAgentSupportsPlanMode(sh.effectiveChatAgent(sess)) {
			sess.PlanMode.Set(false)
		}
		if eff := strings.TrimSpace(effortRaw); eff != "" {
			sess.Effort.Set(eff)
		}
	}
	if sh.wb.ade.DaemonConnected() {
		if hydrate {
			if len(sess.Rows.Peek()) == 0 {
				go sh.hydrateChatHistoryForBotAsync(sess, cleanBot)
			} else {
				sh.subscribeChatSessionAsync(sess)
			}
		}
		if sh.chatModelsNeedFetch(sess, sess.AgentID.Peek()) {
			sh.fetchChatModelsAsync(sess, sess.AgentID.Peek(), false, false)
		}
		sh.refreshBotCanvasesAsync(sess, cleanBot)
	}

	entries := sh.chatTabs.Peek()
	if existing, idx, exists := findChatTab(entries, tabID); !exists {
		next := append([]chatTabEntry(nil), entries...)
		next = append(next, chatTabEntry{ID: tabID, SessionID: sessID, Title: cleanTitle})
		sh.chatTabs.Set(next)
		sh.insertTabInOrder(tabID, "")
		sh.bumpTabs()
	} else if existing.Title != cleanTitle && cleanTitle != "" {
		next := append([]chatTabEntry(nil), entries...)
		next[idx].Title = cleanTitle
		sh.chatTabs.Set(next)
		sh.bumpTabs()
	}
	if focus {
		sh.ActivateChatTab(tabID)
	}
	return tabID
}

func (sh *Shell) lookupBotChatNode(botID, chatID string) (*botsui.BotSummary, *botsui.BotChatNode) {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil, nil
	}
	mod := sh.wb.ade.BotsModule()
	if mod == nil {
		return nil, nil
	}
	for _, b := range mod.State.Bots.Peek() {
		if b.ID != botID {
			continue
		}
		copyBot := b
		for _, ch := range b.Chats {
			if strings.TrimSpace(ch.ID) == chatID {
				copyChat := ch
				return &copyBot, &copyChat
			}
		}
		return &copyBot, nil
	}
	return nil, nil
}

func (sh *Shell) formatBotChatTabTitle(
	bot *botsui.BotSummary,
	chatNode *botsui.BotChatNode,
	chatID, explicitTitle string,
) string {
	botName := ""
	if bot != nil {
		botName = strings.TrimSpace(bot.Name)
	}
	raw := strings.TrimSpace(explicitTitle)
	if (raw == "" || raw == chatID) && chatNode != nil {
		raw = strings.TrimSpace(chatNode.Title)
	}
	if raw == "" || strings.EqualFold(raw, "default") || strings.EqualFold(raw, "Main chat") {
		if botName != "" {
			return botName
		}
		if raw != "" {
			return raw
		}
		return chatID
	}
	loc := botsui.FormatBotSessionTitle(sh.Tokens(), raw)
	if botName != "" && strings.HasPrefix(loc, botName+" · ") {
		if trimmed := strings.TrimSpace(strings.TrimPrefix(loc, botName+" · ")); trimmed != "" {
			return trimmed
		}
	}
	return loc
}

func botTabWorkspaceBinding(rec rpcv1.BotRecord) tabWorkspaceBinding {
	envID := strings.TrimSpace(rec.EnvID)
	wd := corebots.EffectiveBotWorkingDir(envID, rec.WorkingDir, rec.ID, rec.Folder)
	if _, isWSL := corebots.ParseWSLDistro(envID); isWSL && strings.TrimSpace(rec.WorkingDir) == "" && wd != "" {
		corebots.EnsureWSLBotWorkingDir(envID, wd, corebots.RuntimeEnvDiscoveryOptions{})
	}
	return tabWorkspaceBinding{
		EnvID:        envID,
		WorkspaceDir: wd,
	}
}

func (sh *Shell) syncBotChatTabBindings(rec rpcv1.BotRecord) {
	if sh == nil || strings.TrimSpace(rec.ID) == "" {
		return
	}
	sh.cacheBotRecord(rec)
	binding := botTabWorkspaceBinding(rec)
	prefix := "bot-" + strings.TrimSpace(rec.ID) + "-"
	activeChatID := strings.TrimSpace(sh.ActiveChatTabID())
	activeUpdated := false
	for _, tab := range sh.chatTabs.Peek() {
		if !strings.HasPrefix(tab.SessionID, prefix) {
			continue
		}
		sh.setChatSessionBinding(tab.SessionID, binding)
		if tab.ID == activeChatID {
			activeUpdated = true
		}
	}
	if activeUpdated {
		sh.syncActiveContextFromCurrentTab(false)
	}
}

func (sh *Shell) cachedBotIDForSession(sessID string) string {
	clean := strings.TrimSpace(sessID)
	if !strings.HasPrefix(clean, "bot-") {
		return ""
	}
	sh.botMetaMu.RLock()
	bestBot := ""
	for id := range sh.botMeta {
		prefix := "bot-" + strings.TrimSpace(id) + "-"
		if chatID, ok := strings.CutPrefix(clean, prefix); ok && strings.TrimSpace(chatID) != "" && len(id) > len(bestBot) {
			bestBot = id
		}
	}
	sh.botMetaMu.RUnlock()
	return bestBot
}

func (sh *Shell) botForSessionID(sessID string) (string, string, bool) {
	clean := strings.TrimSpace(sessID)
	if !strings.HasPrefix(clean, "bot-") {
		return "", "", false
	}
	if sh.wb != nil && sh.wb.ade != nil {
		if mod := sh.wb.ade.BotsModule(); mod != nil {
			bestBot := ""
			bestChat := ""
			for _, b := range mod.State.Bots.Peek() {
				prefix := "bot-" + strings.TrimSpace(b.ID) + "-"
				if chatID, ok := strings.CutPrefix(clean, prefix); ok && len(b.ID) > len(bestBot) {
					bestBot = b.ID
					bestChat = strings.TrimSpace(chatID)
				}
			}
			if bestBot != "" && bestChat != "" {
				return bestBot, bestChat, true
			}
		}
	}
	return "", "", false
}

func (sh *Shell) CloseBotChatTab(botID, chatID string) bool {
	cleanBot := strings.TrimSpace(botID)
	cleanChat := strings.TrimSpace(chatID)
	if cleanBot == "" || cleanChat == "" {
		return false
	}
	tabID := chatTabPrefix + fmt.Sprintf("bot-%s-%s", cleanBot, cleanChat)
	return sh.CloseChatTab(tabID)
}

func (sh *Shell) CloseBotChatTabs(botID string) {
	cleanBot := strings.TrimSpace(botID)
	if cleanBot == "" || sh.chatTabs == nil {
		return
	}
	prefix := "bot-" + cleanBot + "-"
	var toClose []string
	for _, entry := range sh.chatTabs.Peek() {
		if strings.HasPrefix(entry.SessionID, prefix) {
			toClose = append(toClose, entry.ID)
		}
	}
	for _, tabID := range toClose {
		sh.CloseChatTab(tabID)
	}
}

func (sh *Shell) UpdateBotChatTabTitle(botID, chatID, rawTitle string) {
	cleanBot := strings.TrimSpace(botID)
	cleanChat := strings.TrimSpace(chatID)
	if cleanBot == "" || cleanChat == "" || sh.chatTabs == nil {
		return
	}
	sessID := fmt.Sprintf("bot-%s-%s", cleanBot, cleanChat)
	tabID := chatTabPrefix + sessID
	bot, chatNode := sh.lookupBotChatNode(cleanBot, cleanChat)
	title := sh.formatBotChatTabTitle(bot, chatNode, cleanChat, rawTitle)
	if title == "" {
		return
	}
	if sh.wb != nil && sh.wb.ade != nil {
		if sess := sh.wb.ade.ChatSession(sessID); sess != nil {
			sess.Title.Set(title)
		}
	}
	entries := sh.chatTabs.Peek()
	if existing, idx, ok := findChatTab(entries, tabID); ok && existing.Title != title {
		next := append([]chatTabEntry(nil), entries...)
		next[idx].Title = title
		sh.chatTabs.Set(next)
		sh.bumpTabs()
	}
}

// OpenBotFilePreview loads path into preview; focus=false updates it without stealing focus.
func (sh *Shell) OpenBotFilePreview(path string, focus bool) error {
	var activeSess *chatui.SessionState
	if tabID := sh.ActiveChatTabID(); tabID != "" {
		activeSess = sh.ChatSessionForTab(tabID)
	}
	return sh.OpenChatFilePreview(activeSess, path, 0, focus)
}

func normalizeChatFilePath(raw string) string {
	return preview.NormalizeFilePath(raw)
}

func (sh *Shell) resolveChatPreviewContext(sess *chatui.SessionState, rawPath string) (string, workspace.Host, workspace.PathMapper) {
	if sh.wb == nil {
		return "", workspace.Host{Kind: workspace.HostLocal, ID: "local"}, nil
	}
	normPath := normalizeChatFilePath(rawPath)
	if workspace.ClassifyPath(normPath) == workspace.PathWindowsNative {
		wsDir := sh.activeWorkspaceRoot()
		if sess != nil {
			if dir := strings.TrimSpace(sh.chatSessionWorkspaceDir(sess)); dir != "" {
				wsDir = dir
			}
		}
		h := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
		return wsDir, h, wspath.DefaultPathMapper(h)
	}
	var envID, wsDir, wsID string
	if sess != nil {
		if b, ok := sh.chatSessionBinding(sess.SessionID); ok {
			envID = strings.TrimSpace(b.EnvID)
			wsDir = strings.TrimSpace(b.WorkspaceDir)
			wsID = strings.TrimSpace(b.WorkspaceID)
		}
		if envID == "" && sess.EnvID != nil {
			envID = strings.TrimSpace(sess.EnvID.Peek())
		}
		if wsDir == "" {
			wsDir = strings.TrimSpace(sh.chatSessionWorkspaceDir(sess))
		}
	}
	if wsID != "" && (envID == "" || wsDir == "") {
		if ws, env, ok := sh.lookupWorkspaceEnv(wsID); ok {
			if envID == "" {
				envID = strings.TrimSpace(env.ID)
			}
			if wsDir == "" {
				wsDir = strings.TrimSpace(ws.Path)
			}
		}
	}
	if distro, ok := coreprojects.ParseWSLEnvID(envID); ok {
		h := workspace.Host{Kind: workspace.HostWSL, ID: workspace.HostID(distro), Distro: distro}
		return wsDir, h, wspath.DefaultPathMapper(h)
	}
	if unc, isUNC := wspath.ParseWSLUNC(normPath); isUNC && unc.Distro != "" {
		h := workspace.Host{Kind: workspace.HostWSL, ID: workspace.HostID(unc.Distro), Distro: unc.Distro}
		return wsDir, h, wspath.DefaultPathMapper(h)
	}
	if strings.HasPrefix(normPath, "/") && sh.wb.filesModel != nil &&
		sh.wb.filesModel.Host().Kind == workspace.HostWSL {
		h := sh.wb.filesModel.Host()
		root := wsDir
		if root == "" {
			root = sh.wb.filesModel.Root()
		}
		return root, h, wspath.DefaultPathMapper(h)
	}
	if wsDir == "" {
		wsDir = sh.activeWorkspaceRoot()
	}
	return wsDir, sh.wb.host, sh.wb.mapper
}

func (sh *Shell) OpenChatFilePreview(sess *chatui.SessionState, path string, line int, focus bool) error {
	if sh.wb == nil || sh.wb.previewState == nil {
		return fmt.Errorf("desktop: preview panel unavailable")
	}
	target := normalizeChatFilePath(path)
	if target == "" {
		return preview.ErrInvalidLink
	}
	if line > 0 && !strings.Contains(target, "#L") && !strings.HasSuffix(target, fmt.Sprintf(":%d", line)) {
		target = fmt.Sprintf("%s:%d", target, line)
	}
	root, host, mapper := sh.resolveChatPreviewContext(sess, target)
	return sh.OpenPreviewPathForHost(context.Background(), target, root, host, mapper, focus)
}

func (sh *Shell) OpenChatFileExternal(sess *chatui.SessionState, path string) error {
	if sh.wb == nil {
		return fmt.Errorf("desktop: workbench unavailable")
	}
	target := normalizeChatFilePath(path)
	if target == "" {
		return preview.ErrInvalidLink
	}
	root, host, mapper := sh.resolveChatPreviewContext(sess, target)
	link, err := preview.ResolveLink(target, root, host, mapper)
	if err != nil {
		return err
	}
	return sh.openLinkExternal(link)
}

func (sh *Shell) OpenChatDiffReview(sess *chatui.SessionState, path string) {
	if sh == nil || sh.wb == nil || sh.wb.reviewState == nil {
		return
	}
	target := normalizeChatFilePath(path)
	root, host, _ := sh.resolveChatPreviewContext(sess, target)
	if root != "" {
		sh.setReviewTarget(host, root)
	}
	sh.settingsState.Active.Set(false)
	sh.OpenRightSidebar(RightDiff)
	sh.syncReviewToolChangesForSession(sess, true)
	if target != "" {
		sh.wb.reviewState.FocusFile(target)
	}
}

func (sh *Shell) OpenBotDiffReview(_, target string, focus bool) {
	if sh.wb == nil {
		return
	}
	if root := sh.activeWorkspaceRoot(); root != "" {
		sh.refreshGitAsync(root, strings.TrimSpace(target))
	}
	if focus {
		sh.settingsState.Active.Set(false)
		sh.openInspectorPane(PaneReview)
	}
}

func (sh *Shell) resolveWorkerWorktree(botID, workerID string) string {
	if sh.wb == nil || sh.wb.ade == nil || strings.TrimSpace(workerID) == "" {
		return ""
	}
	mod := sh.wb.ade.BotsModule()
	if mod == nil {
		return ""
	}
	for _, b := range mod.State.Bots.Peek() {
		if botID != "" && b.ID != botID {
			continue
		}
		for _, ch := range b.Chats {
			for _, w := range ch.Workers {
				if w.ID == workerID && strings.TrimSpace(w.WorktreePath) != "" {
					return strings.TrimSpace(w.WorktreePath)
				}
			}
		}
	}
	return ""
}

// OpenBotWorkerTerminal opens a worker terminal tab; focus=false leaves it in the background.
func (sh *Shell) OpenBotWorkerTerminal(botID, workerID, cwd string, focus bool) (string, error) {
	if sh.workspace == nil {
		return "", fmt.Errorf("desktop: workspace unavailable")
	}
	resolvedCWD := strings.TrimSpace(cwd)
	if resolvedCWD == "" {
		resolvedCWD = sh.resolveWorkerWorktree(botID, workerID)
	}
	prevTab := sh.workspace.ActiveTabID()
	prevChat := sh.ActiveChatTabID()
	spec := sh.defaultLaunchSpec()
	if resolvedCWD != "" {
		spec.CWD = resolvedCWD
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
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncActiveTabMetadata()
	sh.postUI(sh.focusActiveTerminal)
	return tab.ID, nil
}

func (sh *Shell) openExternalSafeURL(rawURL string) bool {
	safeURL, ok := openui.SafeOpenURL(rawURL)
	if !ok {
		return false
	}
	sh.postUI(func() {
		if ctx := sh.uiCtx.Live(); ctx != nil {
			ctx.OpenURL(safeURL)
		}
	})
	return true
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

func (a *shellBotActions) SelectBot(botID string) {
	a.sh.SelectBotFromUI(botID)
	a.BotActions.SelectBot(botID)
}

func (a *shellBotActions) OpenBotHome(botID string) {
	a.sh.OpenBotHomePane(botID)
	a.BotActions.OpenBotHome(botID)
}

func (a *shellBotActions) OpenBotSettings(botID string) {
	mod := a.sh.OpenBotSettingsPane(botID)
	targetID := strings.TrimSpace(botID)
	if targetID == "" && mod != nil {
		targetID = strings.TrimSpace(mod.State.SelectedBotID.Peek())
	}
	a.BotActions.OpenBotSettings(targetID)
}

func (a *shellBotActions) OpenChat(botID, chatID string) {
	a.sh.OpenBotChatTab(botID, chatID, "", true)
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

func (a *shellBotActions) ToggleChiefOfStaff() {
	a.sh.ToggleChiefOfStaffPane()
}

func (a *shellBotActions) OpenLinkChip(botID string, chip botsui.ItemLinkChip) {
	switch strings.ToLower(strings.TrimSpace(chip.Kind)) {
	case "file":
		_ = a.sh.OpenBotFilePreview(chip.Target, true)
	case "diff":
		a.sh.OpenBotDiffReview(botID, chip.Target, true)
	case "url", "pr", "issue":
		a.sh.openExternalSafeURL(chip.Target)
	case "chat", "session":
		if bID, cID, ok := a.sh.botForSessionID(chip.Target); ok {
			a.sh.OpenBotChatTab(bID, cID, "", true)
		} else if strings.TrimSpace(chip.Target) != "" {
			a.sh.OpenBotChatTab(botID, chip.Target, "", true)
		}
	case "worker":
		_, _ = a.sh.OpenBotWorkerTerminal(botID, chip.Target, "", true)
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
		ActiveBotID: func() string {
			if sh.activeChatTab == nil {
				return ""
			}
			sessID := strings.TrimPrefix(sh.activeChatTab.Get(), chatTabPrefix)
			botID, _, ok := sh.botForSessionID(sessID)
			if !ok {
				return ""
			}
			return botID
		},
		ChiefActive: func() bool {
			return sh.mode != nil && sh.mode.Get() == ModeSplit &&
				sh.inspector != nil && sh.inspector.Get() == PaneBotHome &&
				mod.State.ChiefOfStaffOpen.Get()
		},
	})
}

var (
	botHomeWidgetsMu sync.Mutex
	botHomeWidgets   = make(map[weak.Pointer[Shell]]*ui.Signal[[]bothome.HomeWidgetRecord])
)

func (sh *Shell) botHomeWidgetsSignal() *ui.Signal[[]bothome.HomeWidgetRecord] {
	if sh == nil {
		return nil
	}
	wp := weak.Make(sh)
	botHomeWidgetsMu.Lock()
	defer botHomeWidgetsMu.Unlock()
	if sig, ok := botHomeWidgets[wp]; ok {
		return sig
	}
	sig := ui.NewSignalFunc[[]bothome.HomeWidgetRecord](nil, nil)
	botHomeWidgets[wp] = sig
	runtime.AddCleanup(sh, func(key weak.Pointer[Shell]) {
		botHomeWidgetsMu.Lock()
		delete(botHomeWidgets, key)
		botHomeWidgetsMu.Unlock()
	}, wp)
	return sig
}

func (sh *Shell) refreshBotHomeWidgetsAsync(
	mod *botsui.Module,
	widgetsSig *ui.Signal[[]bothome.HomeWidgetRecord],
	botID string,
) {
	if sh == nil || mod == nil || widgetsSig == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	cleanBotID := strings.TrimSpace(botID)
	if cleanBotID == "" {
		sh.postUI(func() {
			widgetsSig.Set(nil)
		})
		return
	}
	if !sh.wb.ade.DaemonConnected() && sh.wb.ade.cfg.DaemonDialer == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		list, err := sh.wb.ade.ListBotWidgets(ctx, cleanBotID)
		if err != nil {
			return
		}
		sh.postUI(func() {
			if strings.TrimSpace(mod.State.SelectedBotID.Peek()) != cleanBotID {
				return
			}
			widgetsSig.Set(list)
		})
	}()
}

func (sh *Shell) editBotHomeWidgetAsync(
	mod *botsui.Module,
	widgetsSig *ui.Signal[[]bothome.HomeWidgetRecord],
	botID, widgetID, fieldKey string,
	value any,
	expectedRev int64,
) {
	if sh == nil || mod == nil || widgetsSig == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	cleanBotID := strings.TrimSpace(botID)
	cleanWidgetID := strings.TrimSpace(widgetID)
	cleanField := strings.TrimSpace(fieldKey)
	if cleanBotID == "" || cleanWidgetID == "" || cleanField == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		updated, err := sh.wb.ade.EditBotWidget(ctx, cleanBotID, cleanWidgetID, cleanField, value, expectedRev)
		if err != nil {
			sh.refreshBotHomeWidgetsAsync(mod, widgetsSig, cleanBotID)
			return
		}
		sh.postUI(func() {
			if strings.TrimSpace(mod.State.SelectedBotID.Peek()) != cleanBotID {
				return
			}
			cur := widgetsSig.Peek()
			next := make([]bothome.HomeWidgetRecord, len(cur))
			replaced := false
			for i := range cur {
				if cur[i].ID == updated.ID {
					next[i] = updated
					replaced = true
				} else {
					next[i] = cur[i]
				}
			}
			if !replaced {
				next = append(next, updated)
			}
			widgetsSig.Set(next)
		})
	}()
}

func (sh *Shell) deleteBotHomeWidgetAsync(
	mod *botsui.Module,
	widgetsSig *ui.Signal[[]bothome.HomeWidgetRecord],
	botID, widgetID string,
) {
	if sh == nil || mod == nil || widgetsSig == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	cleanBotID := strings.TrimSpace(botID)
	cleanWidgetID := strings.TrimSpace(widgetID)
	if cleanBotID == "" || cleanWidgetID == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := sh.wb.ade.DeleteBotWidget(ctx, cleanBotID, cleanWidgetID); err != nil {
			return
		}
		sh.postUI(func() {
			if strings.TrimSpace(mod.State.SelectedBotID.Peek()) != cleanBotID {
				return
			}
			cur := widgetsSig.Peek()
			next := make([]bothome.HomeWidgetRecord, 0, len(cur))
			for _, w := range cur {
				if w.ID != cleanWidgetID {
					next = append(next, w)
				}
			}
			widgetsSig.Set(next)
		})
		sh.refreshBotHomeWidgetsAsync(mod, widgetsSig, cleanBotID)
	}()
}

func (sh *Shell) handleBotHomeWidgetAction(botID string, widget bothome.HomeWidgetRecord, ev openui.ActionEvent) {
	if sh == nil {
		return
	}
	sess := sh.resolveBotActionSession(botID, "main", widget.Title, ev.Type == "continue_conversation")
	sh.handleBotOpenUIAction(sess, ev)
}

func (sh *Shell) renderBotHomePane(tokens kit.Tokens) {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return
	}
	widgetsSig := sh.botHomeWidgetsSignal()
	ui.Untrack(func() struct{} {
		ui.Watch(mod.State.SelectedBotID.Get, func(botID, _ string) {
			sh.refreshBotHomeWidgetsAsync(mod, widgetsSig, botID)
		})
		return struct{}{}
	})
	if curBotID := strings.TrimSpace(mod.State.SelectedBotID.Peek()); curBotID != "" {
		sh.refreshBotHomeWidgetsAsync(mod, widgetsSig, curBotID)
	}
	botsui.HomePanelView(botsui.HomePanelProps{
		Tokens:         tokens,
		Module:         mod,
		OnClose:        func() { sh.SetMode(ModeTerminal) },
		WidgetsSignal:  widgetsSig,
		OnWidgetAction: sh.handleBotHomeWidgetAction,
		OnWidgetEdit: func(botID, widgetID, fieldKey string, value any, expectedRev int64) {
			sh.editBotHomeWidgetAsync(mod, widgetsSig, botID, widgetID, fieldKey, value, expectedRev)
		},
		OnWidgetDelete: func(botID, widgetID string) {
			sh.deleteBotHomeWidgetAsync(mod, widgetsSig, botID, widgetID)
		},
		OpenUIToolHandler: sh.openUIToolHandler(),
		OpenUIHostPaused:  sh.isBotHomePaused(),
		OpenUILivePolicy:  sh.liveUIPolicySignal(),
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
					s.Padding(20),
					s.Background(kit.DialogScrim(p)),
					kit.ModalBackdropMotion(),
				)
				panel.Style(
					s.Width(s.Fill),
					s.MaxWidth(600),
					s.Shrink(1),
					s.MinHeight(0),
					s.Background(s.Transparent),
					kit.ModalPanelMotion(),
				)
				botsui.CreationWizardView(botsui.WizardProps{
					Tokens: tokens,
					Module: mod,
				})
			})
			botsui.ModalsOverlay(tokens, mod)
			return struct{}{}
		})
	})
}
