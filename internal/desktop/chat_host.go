package desktop

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

const chatTabPrefix = "chat:"

type chatTabEntry struct {
	ID           string
	SessionID    string
	Title        string
	ProjectID    string
	WorkspaceID  string
	EnvID        string
	WorkspaceDir string
}

// ActiveChatTabID returns the active native Chat tab ID ("chat:<id>") or empty.
func (sh *Shell) ActiveChatTabID() string {
	if sh.activeChatTab == nil {
		return ""
	}
	return sh.activeChatTab.Peek()
}

// ChatTabIDs returns the open native Chat tab IDs in tab-strip order.
func (sh *Shell) ChatTabIDs() []string {
	if sh.chatTabs == nil {
		return nil
	}
	entries := sh.chatTabs.Peek()
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func findChatTab(entries []chatTabEntry, tabID string) (chatTabEntry, int, bool) {
	for i, entry := range entries {
		if entry.ID == tabID {
			return entry, i, true
		}
	}
	return chatTabEntry{}, -1, false
}

// ChatSessionForTab returns the SessionState bound to tabID without creating one.
func (sh *Shell) ChatSessionForTab(tabID string) *chatui.SessionState {
	if sh.wb == nil || sh.wb.ade == nil || sh.chatTabs == nil {
		return nil
	}
	if entry, _, ok := findChatTab(sh.chatTabs.Peek(), tabID); ok {
		return sh.wb.ade.ChatSession(entry.SessionID)
	}
	return nil
}

// OpenChatTab opens a new Path A parallel native Chat tab and activates it,
// detaching hidden terminal rendering immediately.
func (sh *Shell) OpenChatTab(title string) string {
	if sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	seq := sh.chatSeq.Add(1)
	sessID := fmt.Sprintf("chat-%d", seq)
	tabID := chatTabPrefix + sessID
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = fmt.Sprintf("%s %d", sh.tr.T(i18n.KeyChatTitle), seq)
	}
	if sh.openConfiguredChatSession(sessID, cleanTitle) == nil {
		return ""
	}

	cur := append([]chatTabEntry(nil), sh.chatTabs.Peek()...)
	cur = append(cur, chatTabEntry{ID: tabID, SessionID: sessID, Title: cleanTitle})
	sh.chatTabs.Set(cur)
	sh.insertTabInOrder(tabID, "")
	sh.ActivateChatTab(tabID)
	return tabID
}

// ActivateChatTab switches to an open native Chat tab and immediately detaches
// hidden workspace terminal rendering.
func (sh *Shell) ActivateChatTab(tabID string) bool {
	if sh.chatTabs == nil || strings.TrimSpace(tabID) == "" {
		return false
	}
	entry, _, ok := findChatTab(sh.chatTabs.Peek(), tabID)
	if !ok {
		return false
	}
	sh.settingsState.Active.Set(false)
	if sh.wb != nil && sh.wb.ade != nil {
		if mod := sh.wb.ade.BotsModule(); mod != nil && mod.State != nil && mod.State.WizardOpen != nil {
			mod.State.WizardOpen.Set(false)
		}
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	sh.activeChatTab.Set(tabID)
	if sh.workspace != nil {
		sh.workspace.DetachActiveTab()
	}
	if entry.WorkspaceID != "" {
		sh.syncActiveWorkspaceFromBinding(tabWorkspaceBinding{
			ProjectID:    entry.ProjectID,
			WorkspaceID:  entry.WorkspaceID,
			EnvID:        entry.EnvID,
			WorkspaceDir: entry.WorkspaceDir,
		}, entry.SessionID)
	} else {
		sh.clearProjectSidebarSelection()
	}
	if botID, _, isBot := sh.botForSessionID(entry.SessionID); isBot {
		sh.syncBotHomeSelectionOnChatFocus(botID)
	}
	sh.syncBotHomeOpenIndicators()
	sh.bumpTabs()
	return true
}

func (sh *Shell) leaveActiveChatTab() {
	wasNonTerm := sh.ActiveChatTabID() != "" || sh.ActiveBlankTabID() != ""
	sh.settingsState.Active.Set(false)
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	if wasNonTerm {
		sh.reattachActiveTerminalTab()
	}
}

func (sh *Shell) reattachActiveTerminalTab() {
	if sh.workspace == nil {
		return
	}
	if activeID := sh.workspace.ActiveTabID(); activeID != "" {
		_ = sh.workspace.SelectTab(activeID)
	}
}

// CloseChatTab closes a native Chat tab and releases its SessionState if unused
// by split chat or terminal covers.
func (sh *Shell) CloseChatTab(tabID string) bool {
	if sh.chatTabs == nil {
		return false
	}
	entries := sh.chatTabs.Peek()
	removed, idx, ok := findChatTab(entries, tabID)
	if !ok {
		return false
	}
	next := make([]chatTabEntry, 0, len(entries)-1)
	next = append(next, entries[:idx]...)
	next = append(next, entries[idx+1:]...)
	removedOrderIdx := sh.removeTabFromOrder(tabID)
	sh.chatTabs.Set(next)

	wasActive := sh.activeChatTab.Peek() == tabID
	if wasActive {
		sh.activeChatTab.Set("")
		sh.activateAdjacentAfterClose(removedOrderIdx)
	}
	sh.releaseChatSessionIfUnused(removed.SessionID)
	sh.deleteChatSessionBinding(removed.SessionID)
	sh.scheduleMemoryReclaim()
	if sh.ensureBlankTabIfEmpty() {
		return true
	}
	sh.syncBotHomeOpenIndicators()
	sh.bumpTabs()
	return true
}

func (sh *Shell) ensureSplitChatSession(title string) *chatui.SessionState {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	sh.mu.Lock()
	sessID := sh.splitChatID
	if sessID == "" {
		sessID = fmt.Sprintf("split-chat-%d", sh.chatSeq.Add(1))
		sh.splitChatID = sessID
	}
	sh.mu.Unlock()
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = sh.tr.T(i18n.KeyChatTitle)
	}
	return sh.openConfiguredChatSession(sessID, cleanTitle)
}

// OpenSplitChat opens or focuses the right-hand native Chat split (Terminal | Chat).
func (sh *Shell) OpenSplitChat(title string) *chatui.SessionState {
	sess := sh.ensureSplitChatSession(title)
	if sess == nil {
		return nil
	}
	sh.leaveActiveChatTab()
	sh.openInspectorPane(PaneChat)
	sh.bumpTabs()
	return sess
}

func (sh *Shell) releaseSplitChatSession() {
	sh.mu.Lock()
	sessID := sh.splitChatID
	sh.splitChatID = ""
	sh.mu.Unlock()
	if sessID != "" {
		sh.releaseChatSessionIfUnused(sessID)
	}
}

// CloseSplitChat closes the right-hand PaneChat split and releases its
// SessionState when no other tab or terminal cover holds it.
func (sh *Shell) CloseSplitChat() {
	sh.releaseSplitChatSession()
	sh.scheduleMemoryReclaim()
	if sh.inspector != nil && sh.inspector.Peek() == PaneChat {
		sh.inspector.Set(PaneEditor)
	}
	if sh.mode != nil && sh.mode.Peek() == ModeSplit {
		sh.SetMode(ModeTerminal)
	}
}

func (sh *Shell) SplitChatSession() *chatui.SessionState {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	sh.mu.RLock()
	id := sh.splitChatID
	sh.mu.RUnlock()
	if id == "" {
		return nil
	}
	return sh.wb.ade.ChatSession(id)
}

// ToggleTerminalChatCover toggles the Path B live PTY TerminalChatOverlay on
// the active terminal pane (bound to Ctrl+Shift+J / Cmd+Shift+J).
func (sh *Shell) ToggleTerminalChatCover() bool {
	if sh.workspace == nil {
		return false
	}
	paneID := sh.workspace.ActivePaneID()
	if paneID == "" {
		return false
	}
	covered := sh.SetTerminalChatCover(paneID, !sh.workspace.HasPaneCover(paneID))
	if !covered {
		sh.postUI(sh.focusActiveTerminal)
	}
	return covered
}

// SetTerminalChatCover mounts or clears the Path B TerminalChatOverlay over paneID.
func (sh *Shell) SetTerminalChatCover(paneID string, enabled bool) bool {
	cleanID := strings.TrimSpace(paneID)
	if sh.workspace == nil || cleanID == "" {
		return false
	}
	if !enabled {
		sh.workspace.ClearPaneCover(cleanID)
		sh.releasePaneCoverSession(cleanID, false)
		return false
	}
	if sh.wb == nil || sh.wb.ade == nil || !sh.workspace.HasLivePane(cleanID) {
		return false
	}

	sh.leaveActiveChatTab()
	sessID := "cover-" + cleanID
	sess := sh.openConfiguredChatSession(sessID, sh.tr.T(i18n.KeyChatTitle))
	if sess == nil {
		return false
	}
	sh.mu.Lock()
	if sh.paneCovers == nil {
		sh.paneCovers = make(map[string]*chatui.SessionState)
	}
	sh.paneCovers[cleanID] = sess
	sh.mu.Unlock()

	ctrl := newPaneTermBackController(sh, sess, cleanID, sess.AgentID.Peek())
	if prev := sh.setPaneTermBack(cleanID, ctrl); prev != nil {
		prev.Close()
	}

	termLabel := sh.paneCoverLabel(cleanID)
	if !sh.workspace.SetPaneCover(cleanID, func() ui.Element {
		sh.scheduleFlushPendingChatUI(sess)
		return chatui.TerminalChatOverlay(chatui.TerminalChatOverlayProps{
			Tokens:        sh.Tokens(),
			State:         sess,
			Actions:       sh.chatActionsFor(sess, cleanID),
			TerminalLabel: termLabel,
			OnShowTerminal: func() {
				sh.SetTerminalChatCover(cleanID, false)
				sh.postUI(sh.focusActiveTerminal)
			},
		})
	}) {
		sh.releasePaneCoverSession(cleanID, false)
		return false
	}
	ctrl.StartDiscovery(sh.lifeCtx, sh.workspace.PaneCWD(cleanID), sess.AgentID.Peek())
	return true
}

func (sh *Shell) attachPaneTermBackTranscript(paneID, agent, transcriptPath string) error {
	cleanID := strings.TrimSpace(paneID)
	if cleanID == "" {
		return fmt.Errorf("desktop: paneID is required")
	}
	ctrl := sh.paneTermBackFor(cleanID)
	if ctrl == nil {
		return fmt.Errorf("desktop: no active terminal chat cover for pane %q", cleanID)
	}
	return ctrl.AttachTranscript(sh.lifeCtx, transcriptPath, agent)
}

func (sh *Shell) HasTerminalChatCover(paneID string) bool {
	if sh.workspace == nil || strings.TrimSpace(paneID) == "" {
		return false
	}
	return sh.workspace.HasPaneCover(paneID)
}

func (sh *Shell) ActivePaneHasChatCover() bool {
	if sh.workspace == nil {
		return false
	}
	return sh.HasTerminalChatCover(sh.workspace.ActivePaneID())
}

func (sh *Shell) releasePaneCoverSession(cleanID string, fallbackToCoverID bool) {
	if ctrl := sh.takePaneTermBack(cleanID); ctrl != nil {
		ctrl.Close()
	}
	sh.mu.Lock()
	var sessID string
	if sess, ok := sh.paneCovers[cleanID]; ok && sess != nil {
		sessID = sess.SessionID
	}
	delete(sh.paneCovers, cleanID)
	sh.mu.Unlock()
	if sessID == "" && fallbackToCoverID {
		sessID = "cover-" + cleanID
	}
	if sessID != "" {
		sh.releaseChatSessionIfUnused(sessID)
	}
}

func (sh *Shell) handlePaneCoverCleared(paneID string) {
	cleanID := strings.TrimSpace(paneID)
	if cleanID == "" {
		return
	}
	sh.releasePaneCoverSession(cleanID, true)
}

func (sh *Shell) clearAllTerminalChatCovers() {
	for _, ctrl := range sh.takeAllPaneTermBack() {
		ctrl.Close()
	}
	sh.mu.Lock()
	if len(sh.paneCovers) == 0 {
		sh.mu.Unlock()
		return
	}
	paneIDs := make([]string, 0, len(sh.paneCovers))
	sessIDs := make([]string, 0, len(sh.paneCovers))
	for paneID, sess := range sh.paneCovers {
		paneIDs = append(paneIDs, paneID)
		if sess != nil && sess.SessionID != "" {
			sessIDs = append(sessIDs, sess.SessionID)
		} else {
			sessIDs = append(sessIDs, "cover-"+paneID)
		}
	}
	sh.paneCovers = nil
	sh.mu.Unlock()

	if sh.workspace != nil {
		for _, paneID := range paneIDs {
			sh.workspace.ClearPaneCover(paneID)
		}
	}
	for _, sessID := range sessIDs {
		sh.releaseChatSessionIfUnused(sessID)
	}
}

func baseNameOrFallback(path, fallback string) string {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return fallback
	}
	base := strings.TrimSpace(filepath.Base(clean))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return fallback
	}
	return base
}

func (sh *Shell) paneCoverLabel(paneID string) string {
	if sh.workspace != nil {
		if cwd := strings.TrimSpace(sh.workspace.PaneCWD(paneID)); cwd != "" {
			return baseNameOrFallback(cwd, cwd)
		}
	}
	if cwd := strings.TrimSpace(sh.activeCWD.Peek()); cwd != "" {
		return baseNameOrFallback(cwd, cwd)
	}
	return paneID
}

func isBotChatSessionID(sessID string) bool {
	return strings.HasPrefix(strings.TrimSpace(sessID), "bot-")
}

func (sh *Shell) openConfiguredChatSession(sessID, title string) *chatui.SessionState {
	isBot := isBotChatSessionID(sessID)
	if existing := sh.wb.ade.ChatSession(sessID); existing != nil {
		existing.EnableOpenUI = isBot
		sh.bindChatSessionCallbacks(existing)
		return existing
	}
	sess := sh.wb.ade.OpenChatSession(sessID, title)
	sess.EnableOpenUI = isBot
	sh.applySettingsToChatSession(sess, sh.Settings())
	sh.bindChatSessionCallbacks(sess)
	if sh.wb.ade.DaemonConnected() && len(sess.Models.Peek()) == 0 && !sess.ModelsLoading.Peek() {
		sh.fetchChatModelsAsync(sess, sess.AgentID.Peek(), false, false)
	}
	return sess
}

func (sh *Shell) bindChatSessionCallbacks(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	sess.OnOpenImageFile = func(path string) {
		if clean := strings.TrimSpace(path); clean != "" {
			_ = sh.OpenBotFilePreview(clean, true)
		}
	}
	sess.OnCopyImage = func(img chatui.LightboxImage) {
		sh.copyLightboxImageAsync(sess, img)
	}
	sess.OnDownloadImage = func(img chatui.LightboxImage) {
		sh.downloadLightboxImageAsync(sess, img)
	}
	sess.OnForkFromRow = func(rowID string) {
		sh.forkChatFromRow(sess, rowID)
	}
	sess.OnToggleBotHome = func() {
		sh.ToggleBotHomeForSession(sess.SessionID)
	}
}

func (sh *Shell) applySettingsToChatSession(sess *chatui.SessionState, st config.Settings) {
	if sess == nil {
		return
	}
	sess.FontScale.Set(st.EffectiveChatFontScale())
	sess.ContentWidth.Set(chatui.ContentWidth(st.EffectiveChatContentWidth()))
	sess.QueueFollowUps.Set(st.ChatQueueFollowUpsEnabled())
	if agent := st.EffectiveChatDefaultAgent(); agent != "" && sess.AgentID.Peek() == "" {
		sess.AgentID.Set(agent)
		sess.AgentLabel.Set(chatui.AgentDisplayName(agent))
	}
}

func (sh *Shell) syncChatSessionsFromSettings(st config.Settings) {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
		sh.applySettingsToChatSession(sess, st)
	})
}

func (sh *Shell) releaseChatSessionIfUnused(sessID string) {
	if sh.wb == nil || sh.wb.ade == nil || strings.TrimSpace(sessID) == "" {
		return
	}
	sh.mu.RLock()
	splitID := sh.splitChatID
	sh.mu.RUnlock()
	if splitID == sessID {
		return
	}
	if sh.chatTabs != nil {
		for _, entry := range sh.chatTabs.Peek() {
			if entry.SessionID == sessID {
				return
			}
		}
	}
	sh.mu.RLock()
	for _, covered := range sh.paneCovers {
		if covered != nil && covered.SessionID == sessID {
			sh.mu.RUnlock()
			return
		}
	}
	sh.mu.RUnlock()
	if sess := sh.wb.ade.ChatSession(sessID); sess != nil {
		pendingChatUI.drop(sess)
	}
	sh.wb.ade.CloseChatSession(sessID)
}

func (sh *Shell) activePaneTermBack(paneID string) *paneTermBackController {
	if paneID == "" {
		return nil
	}
	ctrl := sh.paneTermBackFor(paneID)
	if ctrl == nil || !ctrl.Active() {
		return nil
	}
	return ctrl
}

func (sh *Shell) chatActionsFor(sess *chatui.SessionState, coverPaneID string) chatui.ChatActions {
	runTermBackControl := func(fn func(context.Context) bool) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = fn(ctx)
		}()
	}
	handoff := func() {
		sh.handoffChatSessionAsync(sess)
	}
	return &chatui.CallbackActions{
		OnSend: func(payload chatui.SendPayload) {
			if ctrl := sh.activePaneTermBack(coverPaneID); ctrl != nil {
				if strings.TrimSpace(payload.Text) == "" {
					return
				}
				if ctrl.Send(context.Background(), payload.Text) {
					sh.resetChatComposerForSend(sess)
					return
				}
			}
			prevLen := 0
			if sess != nil {
				prevLen = len(sess.Rows.Peek())
			}
			sh.sendChatPayload(sess, payload)
			attachMetadataToLatestUserRow(sess, prevLen, payload)
		},
		OnStop: func() {
			if ctrl := sh.activePaneTermBack(coverPaneID); ctrl != nil {
				if sess != nil {
					sess.Busy.Set(false)
					sess.ActivityLine.Set("")
				}
				runTermBackControl(ctrl.Stop)
				return
			}
			sh.stopChatSessionAsync(sess)
		},
		OnResolvePrompt: func(res chatui.PromptResolution) {
			if ctrl := sh.activePaneTermBack(coverPaneID); ctrl != nil {
				dec := strings.ToLower(strings.TrimSpace(res.Decision))
				if dec == "allow" || dec == "approve" {
					runTermBackControl(ctrl.Approve)
				}
				return
			}
			sh.resolveChatPromptAsync(sess, res)
		},
		OnOpenFile: func(path string, _ int) {
			_ = sh.OpenBotFilePreview(path, true)
		},
		OnRunInTerminal: func(code, _ string) {
			sh.RunCommandInActivePane(code)
		},
		OnSplitRight: func() {
			if sess != nil && isBotChatSessionID(sess.SessionID) {
				sh.ToggleBotHomeForSession(sess.SessionID)
				return
			}
			sh.OpenSplitChat("")
		},
		OnContinueInTerminal: func() {
			if coverPaneID != "" {
				sh.SetTerminalChatCover(coverPaneID, false)
				sh.postUI(sh.focusActiveTerminal)
				return
			}
			if sess != nil {
				if botID, _, isBot := sh.botForSessionID(sess.SessionID); isBot {
					if folder := sh.botFolderForID(botID); folder != "" {
						_, _ = sh.OpenBotWorkerTerminal(botID, "", folder, true)
						return
					}
				}
			}
			if sh.ActiveChatTabID() != "" {
				sh.leaveActiveChatTab()
				sh.bumpTabs()
			}
			sh.postUI(sh.focusActiveTerminal)
		},
		OnUpdateSettings: func(fontScale int, width chatui.ContentWidth) {
			sh.mutateChatSettings(func(st *config.Settings) {
				st.ChatFontScale = chatui.ClampFontScale(fontScale)
				st.ChatContentWidth = string(width)
			})
		},
		OnSetPermissionMode: func(mode chatui.PermissionMode) {
			if sess != nil {
				sess.PermissionMode.Set(mode)
			}
		},
		OnSetPlanMode: func(on bool) {
			if sess != nil {
				sess.PlanMode.Set(on)
			}
		},
		OnSetModel: func(agentID, modelID, effort string, fast bool) {
			if sess == nil {
				return
			}
			prevAgent := strings.ToLower(strings.TrimSpace(sess.AgentID.Peek()))
			prevModel := strings.TrimSpace(sess.ModelID.Peek())
			prevModelLabel := strings.TrimSpace(sess.ModelLabel.Peek())
			loadedAgent := strings.ToLower(strings.TrimSpace(sess.ModelsAgent.Peek()))
			nextAgent := strings.ToLower(strings.TrimSpace(agentID))
			agentChanged := nextAgent != "" && (nextAgent != prevAgent || (loadedAgent != "" && nextAgent != loadedAgent))
			if nextAgent != "" {
				sess.AgentID.Set(nextAgent)
				sess.AgentLabel.Set(chatui.AgentDisplayName(nextAgent))
			}
			trimmedModel := strings.TrimSpace(modelID)
			if trimmedModel != "" {
				sess.ModelID.Set(trimmedModel)
				lbl := trimmedModel
				for _, mc := range sess.Models.Peek() {
					if mc.ModelID == trimmedModel && strings.TrimSpace(mc.ModelLabel) != "" {
						lbl = mc.ModelLabel
						break
					}
				}
				sess.ModelLabel.Set(lbl)
			} else {
				sess.ModelID.Set("")
				sess.ModelLabel.Set("Default")
			}
			sess.Effort.Set(strings.TrimSpace(effort))
			sess.FastMode.Set(fast)
			if agentChanged {
				sess.Notice.Set("")
				sh.fetchChatModelsAsync(sess, nextAgent, false, true)
				sh.syncChatSessionAgentAsync(sess, prevAgent, prevModel, prevModelLabel, nextAgent, trimmedModel)
			}
		},
		OnRefreshModels: func(agentID string, force bool) {
			sh.fetchChatModelsAsync(sess, agentID, force, true)
		},
		OnPickAttachments: func() {
			sh.pickChatAttachmentsAsync(sess)
		},
		OnSendAllQueued: func() {
			sh.sendAllQueuedChatAsync(sess)
		},
		OnResumeQueue: func() {
			if sess != nil {
				sh.chatQueueActionAsync(sess, rpcv1.MethodChatQueueResume, map[string]any{"session_id": sess.SessionID})
			}
		},
		OnEditQueued: func(id, text string) {
			if sess != nil {
				sh.chatQueueActionAsync(sess, rpcv1.MethodChatQueueEdit, map[string]any{
					"session_id": sess.SessionID,
					"message_id": id,
					"text":       text,
				})
			}
		},
		OnMoveQueued: func(_ string, _ int) {
			if sess == nil {
				return
			}
			cur := sess.Queue.Peek()
			if len(cur) == 0 {
				return
			}
			ids := make([]string, 0, len(cur))
			for _, item := range cur {
				if item.ID != "" {
					ids = append(ids, item.ID)
				}
			}
			if len(ids) == 0 {
				return
			}
			sh.chatQueueActionAsync(sess, rpcv1.MethodChatQueueReorder, map[string]any{
				"session_id":  sess.SessionID,
				"message_ids": ids,
			})
		},
		OnRemoveQueued: func(id string) {
			if sess != nil {
				sh.chatQueueActionAsync(sess, rpcv1.MethodChatQueueRemove, map[string]any{
					"session_id": sess.SessionID,
					"message_id": id,
				})
			}
		},
		OnRewindToMessage: func(messageID string) {
			sh.rewindChatSessionWithModeAsync(sess, messageID, true)
		},
		OnAttachFiles: func(paths []string) {
			attachChatFiles(sess, paths)
		},
		OnQueryPicker: func(mode chatui.PickerMode, query string) []chatui.PickerItem {
			return sh.queryChatPicker(sess, mode, query)
		},
		OnOpenUIAction: func(_ string, ev openui.ActionEvent) {
			if sess == nil || !sess.EnableOpenUI {
				return
			}
			sh.handleBotOpenUIAction(sess, ev)
		},
		OnSwitchAgent: handoff,
		OnHandOff:     handoff,
	}
}

func (sh *Shell) handleBotOpenUIAction(sess *chatui.SessionState, ev openui.ActionEvent) {
	if sess == nil || !sess.EnableOpenUI {
		return
	}
	switch ev.Type {
	case "continue_conversation":
		text := openui.FormatActionMessage(ev)
		if text == "" {
			return
		}
		mode := chatui.DeliverySend
		if sess.Busy.Peek() {
			mode = chatui.DeliverySteer
		}
		sh.sendChatPayload(sess, chatui.SendPayload{
			Text:           text,
			Mode:           mode,
			PermissionMode: sess.PermissionMode.Peek(),
			ModelID:        sess.ModelID.Peek(),
			Effort:         sess.Effort.Peek(),
			FastMode:       sess.FastMode.Peek(),
			PlanMode:       sess.PlanMode.Peek(),
		})
	case "open_url":
		rawURL, _ := ev.Params["url"].(string)
		if safeURL, ok := openui.SafeOpenURL(rawURL); ok {
			if c := ui.Current(); c != nil {
				c.OpenURL(safeURL)
			}
		}
	case "OpenFile":
		path, _ := ev.Params["path"].(string)
		if clean := strings.TrimSpace(path); clean != "" {
			if err := sh.OpenBotFilePreview(clean, true); err != nil {
				sh.setChatNotice(sess, sh.T(i18n.KeyShellOpenFileFailed)+err.Error())
			}
		}
	case "OpenDiff":
		path, _ := ev.Params["path"].(string)
		sh.OpenBotDiffReview("", strings.TrimSpace(path), true)
	case "ReplyItem":
		itemID, _ := ev.Params["itemId"].(string)
		answer, _ := ev.Params["answer"].(string)
		if strings.TrimSpace(itemID) == "" || strings.TrimSpace(answer) == "" {
			return
		}
		if mod := sh.ensureBotsModule(); mod != nil && mod.Actions != nil {
			botID := sh.botIDForSession(sess)
			if botID != "" {
				mod.Actions.ReplyWorkItem(botID, strings.TrimSpace(itemID), strings.TrimSpace(answer))
			}
		}
	}
}

func (sh *Shell) botIDForSession(sess *chatui.SessionState) string {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	mod := sh.wb.ade.BotsModule()
	if mod == nil {
		return ""
	}
	sessID := strings.TrimSpace(sess.SessionID)
	botName := strings.TrimSpace(sess.BotHomeName.Peek())
	bestID := ""
	bestLen := -1
	for _, b := range mod.State.Bots.Peek() {
		for _, candidate := range []string{strings.TrimSpace(b.ID), strings.TrimSpace(b.Slug)} {
			if candidate == "" {
				continue
			}
			if strings.HasPrefix(sessID, "bot-"+candidate+"-") && len(candidate) > bestLen {
				bestID = b.ID
				bestLen = len(candidate)
			}
		}
		if bestID == "" && botName != "" && strings.EqualFold(strings.TrimSpace(b.Name), botName) {
			bestID = b.ID
		}
	}
	return bestID
}

func (sh *Shell) queryChatPicker(
	sess *chatui.SessionState,
	mode chatui.PickerMode,
	_ string,
) []chatui.PickerItem {
	wsRoot := sh.effectiveChatWorkspaceDir()
	if sess != nil {
		if binding, ok := sh.chatSessionBinding(sess.SessionID); ok && strings.TrimSpace(binding.WorkspaceDir) != "" {
			wsRoot = binding.WorkspaceDir
		}
	}
	switch mode {
	case chatui.PickerSlash:
		return sh.buildSlashPickerItems(sess, wsRoot)
	case chatui.PickerAt:
		return chatui.ScanWorkspacePickerItems(wsRoot)
	default:
		return nil
	}
}

func (sh *Shell) buildSlashPickerItems(sess *chatui.SessionState, wsRoot string) []chatui.PickerItem {
	agentID := ""
	if sess != nil {
		agentID = strings.ToLower(strings.TrimSpace(sess.AgentID.Peek()))
	}
	items := []chatui.PickerItem{
		{
			ID: "cmd-compact", Kind: "command", Label: "/compact",
			Detail: sh.T(i18n.KeyShellSummarizeConversationContext), InsertText: "/compact",
		},
		{
			ID: "cmd-review", Kind: "command", Label: "/review",
			Detail: sh.T(i18n.KeyShellReviewWorkspaceChanges), InsertText: "/review",
		},
		{
			ID: "cmd-plan", Kind: "command", Label: "/plan",
			Detail: sh.T(i18n.KeyShellDraftAnImplementationPlan), InsertText: "/plan",
		},
		{
			ID: "cmd-status", Kind: "command", Label: "/status",
			Detail: sh.T(i18n.KeyShellShowSessionStatus), InsertText: "/status",
		},
	}
	if agentID != "claude" {
		items = append(items, chatui.PickerItem{
			ID: "cmd-clear", Kind: "command", Label: "/clear",
			Detail: sh.T(i18n.KeyShellResetConversationContext), InsertText: "/clear",
		})
	}
	skillsDir := filepath.Join(wsRoot, ".agents", "skills")
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return items
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := strings.TrimSpace(ent.Name())
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(skillsDir, name, "SKILL.md")); err != nil {
			continue
		}
		items = append(items, chatui.PickerItem{
			ID:         "skill-" + name,
			Kind:       "skill",
			Label:      "/" + name,
			Detail:     sh.T(i18n.KeyShellWorkspaceSkill),
			InsertText: "/" + name,
		})
	}
	return items
}

func attachChatFiles(sess *chatui.SessionState, paths []string) {
	if sess == nil || len(paths) == 0 {
		return
	}
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		clean := strings.TrimSpace(p)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		sess.AddAttachment(chatui.Attachment{
			ID:   sess.NextAttachmentID("file"),
			Name: baseNameOrFallback(clean, clean),
			Path: clean,
		})
	}
}

func (sh *Shell) setChatNotice(sess *chatui.SessionState, msg string) {
	sh.postChatUI(sess, func() {
		sess.Notice.Set(msg)
	})
}

func (sh *Shell) pickChatAttachmentsAsync(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	win := sh.win
	defaultDir := sh.effectiveChatWorkspaceDir()
	title := sh.T(i18n.KeyShellAttachFiles)
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      win,
			Title:       title,
			DefaultPath: defaultDir,
			Multiple:    true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		sh.postChatUI(sess, func() {
			attachChatFiles(sess, paths)
		})
	}()
}

func attachMetadataToLatestUserRow(sess *chatui.SessionState, prevLen int, payload chatui.SendPayload) {
	if sess == nil || (len(payload.Attachments) == 0 && payload.Reply == nil) {
		return
	}
	rows := sess.Rows.Peek()
	if len(rows) <= prevLen {
		return
	}
	last := rows[len(rows)-1]
	if last == nil || last.Role != chatui.RoleUser {
		return
	}
	if len(payload.Attachments) > 0 {
		last.Attachments = slices.Clone(payload.Attachments)
	}
	if payload.Reply != nil {
		copied := *payload.Reply
		last.Reply = &copied
	}
}

func (sh *Shell) defaultImageDownloadDir() string {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		dl := filepath.Join(home, "Downloads")
		if info, statErr := os.Stat(dl); statErr == nil && info.IsDir() {
			return dl
		}
		return home
	}
	return sh.effectiveChatWorkspaceDir()
}

func uniqueDownloadPath(dir, name string) string {
	cleanName := baseNameOrFallback(name, "image.png")
	candidate := filepath.Join(dir, cleanName)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(cleanName)
	stem := strings.TrimSuffix(cleanName, ext)
	for i := 2; i < 1000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, i, ext))
		if _, err := os.Stat(next); os.IsNotExist(err) {
			return next
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, time.Now().Unix(), ext))
}

func (sh *Shell) downloadLightboxImageAsync(sess *chatui.SessionState, img chatui.LightboxImage) {
	if sess == nil {
		return
	}
	srcPath := strings.TrimSpace(img.Path)
	if srcPath == "" {
		sh.setChatNotice(sess, sh.T(i18n.KeyShellImageFileIsNotAvailable))
		return
	}
	win := sh.win
	defaultDir := sh.defaultImageDownloadDir()
	defaultName := baseNameOrFallback(img.Title, baseNameOrFallback(srcPath, "image.png"))
	saveTitle := sh.T(i18n.KeyShellSaveImage)
	go func() {
		raw, err := os.ReadFile(srcPath)
		if err != nil {
			sh.setChatNotice(sess, sh.T(i18n.KeyShellCouldNotReadImage)+err.Error())
			return
		}
		dst := ""
		if win != nil {
			chosen, dlgErr := mygo.Dialog.Save(mygo.SaveDialogOptions{
				Parent:      win,
				Title:       saveTitle,
				DefaultPath: filepath.Join(defaultDir, defaultName),
			})
			if dlgErr != nil {
				sh.setChatNotice(sess, sh.T(i18n.KeyShellSaveImageFailed)+dlgErr.Error())
				return
			}
			if strings.TrimSpace(chosen) == "" {
				return
			}
			dst = chosen
		} else {
			dst = uniqueDownloadPath(defaultDir, defaultName)
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			sh.setChatNotice(sess, sh.T(i18n.KeyShellSaveImageFailed)+err.Error())
			return
		}
		sh.setChatNotice(sess, sh.T(i18n.KeyShellSavedImageTo)+filepath.Base(dst))
	}()
}

func encodeBytesAsPNG(raw []byte) ([]byte, error) {
	pngSig := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	if bytes.HasPrefix(raw, pngSig) {
		return raw, nil
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, decoded); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (sh *Shell) copyLightboxImageAsync(sess *chatui.SessionState, img chatui.LightboxImage) {
	if sess == nil {
		return
	}
	srcPath := strings.TrimSpace(img.Path)
	if srcPath == "" {
		sh.setChatNotice(sess, sh.T(i18n.KeyShellImageFileIsNotAvailable2))
		return
	}
	go func() {
		raw, err := os.ReadFile(srcPath)
		if err != nil {
			sh.setChatNotice(sess, sh.T(i18n.KeyShellCouldNotCopyImage)+err.Error())
			return
		}
		pngBytes, encErr := encodeBytesAsPNG(raw)
		sh.postChatUI(sess, func() {
			ctx := sh.uiCtx.Live()
			if ctx == nil {
				return
			}
			if encErr == nil && len(pngBytes) > 0 {
				item := transfer.NewItem(
					transfer.Bytes(transfer.PNG, pngBytes),
					transfer.Bytes(transfer.Text, []byte(srcPath)),
				)
				ctx.Clipboard().SetData(transfer.New(item))
				return
			}
			ctx.Clipboard().SetText(srcPath)
		})
	}()
}

func (sh *Shell) forkChatFromRow(src *chatui.SessionState, rowID string) {
	if src == nil || strings.TrimSpace(rowID) == "" {
		return
	}
	srcTitle := strings.TrimSpace(src.Title.Peek())
	if srcTitle == "" {
		srcTitle = sh.tr.T(i18n.KeyChatTitle)
	}
	forkSuffix := sh.T(i18n.KeyShellFork)
	forkTitle := srcTitle
	hasForkSuffix := false
	for _, loc := range i18n.SupportedLocales() {
		if suf := i18n.T(loc, i18n.KeyShellFork); suf != "" && strings.HasSuffix(forkTitle, suf) {
			hasForkSuffix = true
			break
		}
	}
	if !hasForkSuffix {
		forkTitle += forkSuffix
	}
	var srcTabID string
	if sh.chatTabs != nil {
		for _, entry := range sh.chatTabs.Peek() {
			if entry.SessionID == src.SessionID {
				srcTabID = entry.ID
				break
			}
		}
	}

	var newTabID string
	if botID, srcChatID, isBot := sh.botForSessionID(src.SessionID); isBot {
		botForkTitle := forkTitle
		if strings.EqualFold(srcChatID, "default") {
			botForkTitle = botsui.FormatBotSessionTitle(sh.Tokens(), "Main chat") + forkSuffix
		} else if bot, _ := sh.lookupBotChatNode(botID, ""); bot != nil && strings.TrimSpace(bot.Name) != "" {
			botForkTitle = strings.TrimPrefix(botForkTitle, strings.TrimSpace(bot.Name)+" · ")
		}
		newChatID := fmt.Sprintf("fork-%x-%d", time.Now().UnixNano()&0xffff, sh.chatSeq.Add(1))
		newTabID = sh.OpenBotChatTab(botID, newChatID, botForkTitle, true)
		if newTabID != "" && sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.DaemonConnected() {
			sh.persistForkedBotSessionAsync(botID, newChatID, botForkTitle)
		}
	} else {
		newTabID = sh.OpenChatTab(forkTitle)
	}
	if newTabID == "" {
		return
	}
	dst := sh.ChatSessionForTab(newTabID)
	if dst == nil {
		return
	}
	if binding, ok := sh.chatSessionBinding(src.SessionID); ok {
		sh.setChatSessionBinding(dst.SessionID, binding)
		if sh.chatTabs != nil {
			entries := slices.Clone(sh.chatTabs.Peek())
			for i := range entries {
				if entries[i].ID == newTabID {
					entries[i].ProjectID = binding.ProjectID
					entries[i].WorkspaceID = binding.WorkspaceID
					entries[i].EnvID = binding.EnvID
					entries[i].WorkspaceDir = binding.WorkspaceDir
					break
				}
			}
			sh.chatTabs.Set(entries)
		}
	}
	dst.AgentID.Set(src.AgentID.Peek())
	dst.AgentLabel.Set(src.AgentLabel.Peek())
	dst.ModelID.Set(src.ModelID.Peek())
	dst.ModelLabel.Set(src.ModelLabel.Peek())
	dst.Effort.Set(src.Effort.Peek())
	dst.FastMode.Set(src.FastMode.Peek())
	dst.PermissionMode.Set(src.PermissionMode.Peek())
	dst.PlanMode.Set(src.PlanMode.Peek())

	for _, row := range src.Rows.Peek() {
		if row == nil {
			continue
		}
		cloned := chatui.NewMessageRow(row.ID, row.TurnID, row.Role, row.Text.Peek(), false)
		cloned.AgentLabel = row.AgentLabel
		cloned.CreatedAt = row.CreatedAt
		cloned.OutlivesTurn = row.OutlivesTurn
		cloned.ExplainsTurn = row.ExplainsTurn
		cloned.ReportsFailure = row.ReportsFailure
		cloned.EndsAnswer = row.EndsAnswer
		cloned.HasReceipt = row.HasReceipt
		cloned.Receipt = row.Receipt
		cloned.TurnSummary = row.TurnSummary
		if len(row.Attachments) > 0 {
			cloned.Attachments = slices.Clone(row.Attachments)
		}
		if row.Reply != nil {
			rc := *row.Reply
			cloned.Reply = &rc
		}
		cloned.NoticeKind = row.NoticeKind
		cloned.NoticeDetail = row.NoticeDetail
		cloned.NoticeMeta = row.NoticeMeta
		cloned.SetTools(row.Tools.Peek())
		cloned.Metadata.Set(row.Metadata.Peek())
		if dst.EnableOpenUI && row.OpenUISource != nil {
			cloned.OpenUISource.Set(row.OpenUISource.Peek())
		}
		dst.AppendRow(cloned)
		if row.ID == rowID {
			break
		}
	}

	notice := chatui.NewMessageRow("", "", chatui.RoleSystem, sh.T(i18n.KeyShellForkedFrom)+srcTitle, false)
	notice.NoticeKind = "forked"
	if srcTabID != "" {
		notice.OnNoticeClick = func() {
			sh.ActivateChatTab(srcTabID)
		}
	}
	dst.AppendRow(notice)
}

func normalizeWirePromptDecision(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "allow", "approve", "accept", "answer":
		return "approve"
	case "deny", "reject", "decline":
		return "reject"
	case "skip", "cancel", "dismiss":
		return "cancel"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func normalizeWirePromptScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "once", "allow_once":
		return chatui.PromptScopeOnce
	case "session", "allow_session":
		return chatui.PromptScopeSession
	case "project", "allow_project", "allow_bot", "always":
		return chatui.PromptScopeProject
	default:
		return ""
	}
}

func (sh *Shell) resolveChatPromptAsync(sess *chatui.SessionState, res chatui.PromptResolution) {
	if sess == nil {
		return
	}
	prevPrompt := res.Prompt
	if prevPrompt == nil {
		prevPrompt = sess.ActivePrompt.Peek()
	}
	epoch := sess.BumpPromptEpoch()
	if sess.ActivePrompt.Peek() != nil {
		sess.ActivePrompt.Set(nil)
	}
	promptID := strings.TrimSpace(res.RequestID)
	if promptID == "" && prevPrompt != nil {
		promptID = strings.TrimSpace(prevPrompt.ID)
	}
	if promptID == "" {
		return
	}

	params := map[string]any{
		"session_id": sess.SessionID,
		"prompt_id":  promptID,
		"decision":   normalizeWirePromptDecision(res.Decision),
	}
	if scope := normalizeWirePromptScope(res.Scope); scope != "" {
		params["scope"] = scope
	}
	if fb := strings.TrimSpace(res.DeclineFeedback); fb != "" {
		params["feedback"] = fb
	}
	if len(res.Answers) > 0 {
		params["answers"] = res.Answers
	}
	if len(res.CustomAnswers) > 0 {
		params["custom_answers"] = res.CustomAnswers
	}

	go func() {
		rollback := func(errText string) {
			sh.postChatUI(sess, func() {
				if sess.PromptEpoch() != epoch {
					return
				}
				if prevPrompt != nil && sess.ActivePrompt.Peek() == nil {
					sess.ActivePrompt.Set(prevPrompt)
				}
				sess.Notice.Set(sh.T(i18n.KeyShellApprovalActionFailed) + errText)
			})
		}
		if sh.wb == nil || sh.wb.ade == nil {
			rollback(sh.T(i18n.KeyShellNeowarpdUnavailable))
			return
		}
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			rollback(sh.T(i18n.KeyShellNeowarpdUnavailable))
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := client.Call(ctx, rpcv1.MethodChatPromptResolve, params, nil); err != nil {
			rollback(err.Error())
			return
		}
		sh.wb.ade.refreshApprovalsFromDaemonAsync()
	}()
}

func (sh *Shell) rewindChatSessionWithModeAsync(
	sess *chatui.SessionState,
	messageID string,
	conversationOnly bool,
) {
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
		restoreFiles := !conversationOnly
		if err := client.Call(ctx, rpcv1.MethodChatSessionRewind, map[string]any{
			"session_id":    sess.SessionID,
			"item_id":       messageID,
			"files":         restoreFiles,
			"restore_files": restoreFiles,
		}, nil); err != nil {
			sh.failChatSendUI(sess, sh.T(i18n.KeyShellRewindFailed)+err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			sess.RemoveRowsAfter(messageID, false)
		})
	}()
}

func (sh *Shell) renderChatTabPane(tokens kit.Tokens, tabID string) {
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil {
		return
	}
	sh.scheduleFlushPendingChatUI(sess)
	chatui.ChatView(chatui.ChatViewProps{
		Tokens:  tokens,
		State:   sess,
		Actions: sh.chatActionsFor(sess, ""),
	})
}

func (sh *Shell) renderSplitChatPane(tokens kit.Tokens) {
	sess := sh.SplitChatSession()
	if sess == nil {
		return
	}
	sh.scheduleFlushPendingChatUI(sess)
	chatui.ChatView(chatui.ChatViewProps{
		Tokens:  tokens,
		State:   sess,
		Actions: sh.chatActionsFor(sess, ""),
		OnClose: sh.CloseSplitChat,
	})
}
