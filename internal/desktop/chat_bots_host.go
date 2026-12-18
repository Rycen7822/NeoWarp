package desktop

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/preview"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const chatTabPrefix = "chat:"

type chatTabEntry struct {
	ID        string
	SessionID string
	Title     string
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
	sh.ActivateChatTab(tabID)
	return tabID
}

// ActivateChatTab switches to an open native Chat tab and immediately detaches
// hidden workspace terminal rendering.
func (sh *Shell) ActivateChatTab(tabID string) bool {
	if sh.chatTabs == nil || strings.TrimSpace(tabID) == "" {
		return false
	}
	if _, _, ok := findChatTab(sh.chatTabs.Peek(), tabID); !ok {
		return false
	}
	sh.settingsActive.Set(false)
	sh.activeChatTab.Set(tabID)
	if sh.workspace != nil {
		sh.workspace.DetachActiveTab()
	}
	sh.bumpTabs()
	return true
}

func (sh *Shell) leaveActiveChatTab() {
	wasChat := sh.ActiveChatTabID() != ""
	sh.settingsActive.Set(false)
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if wasChat {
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
	sh.chatTabs.Set(next)

	wasActive := sh.activeChatTab.Peek() == tabID
	if wasActive {
		sh.activeChatTab.Set("")
		sh.reattachActiveTerminalTab()
	}
	sh.releaseChatSessionIfUnused(removed.SessionID)
	sh.bumpTabs()
	if wasActive {
		sh.postUI(sh.focusActiveTerminal)
	}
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
	if sh.inspector != nil && sh.inspector.Peek() == PaneChat {
		sh.inspector.Set(PaneEditor)
	}
	if sh.mode != nil && sh.mode.Peek() == ModeSplit {
		sh.SetMode(ModeTerminal)
	}
}

// SplitChatSession returns the SessionState hosted in PaneChat, if any.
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

// HasTerminalChatCover reports whether paneID is currently covered by Chat.
func (sh *Shell) HasTerminalChatCover(paneID string) bool {
	if sh.workspace == nil || strings.TrimSpace(paneID) == "" {
		return false
	}
	return sh.workspace.HasPaneCover(paneID)
}

// ActivePaneHasChatCover reports whether the active terminal pane has a Path B cover.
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

func (sh *Shell) paneCoverLabel(paneID string) string {
	if sh.workspace != nil {
		if cwd := strings.TrimSpace(sh.workspace.PaneCWD(paneID)); cwd != "" {
			return fmt.Sprintf("Live PTY (%s)", cwd)
		}
	}
	if cwd := strings.TrimSpace(sh.activeCWD.Peek()); cwd != "" {
		return fmt.Sprintf("Live PTY (%s)", cwd)
	}
	return "Live PTY " + paneID
}

func (sh *Shell) openConfiguredChatSession(sessID, title string) *chatui.SessionState {
	if existing := sh.wb.ade.ChatSession(sessID); existing != nil {
		return existing
	}
	sess := sh.wb.ade.OpenChatSession(sessID, title)
	sh.applySettingsToChatSession(sess, sh.Settings())
	return sess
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
		sess.AgentLabel.Set(agent)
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
	sh.wb.ade.CloseChatSession(sessID)
}

func (sh *Shell) chatActionsFor(sess *chatui.SessionState, coverPaneID string) chatui.ChatActions {
	return &chatui.CallbackActions{
		OnSend: func(payload chatui.SendPayload) {
			if coverPaneID != "" {
				if ctrl := sh.paneTermBackFor(coverPaneID); ctrl != nil && ctrl.Active() {
					if strings.TrimSpace(payload.Text) == "" {
						return
					}
					if ctrl.Send(context.Background(), payload.Text) {
						if sess != nil {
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
						}
						return
					}
				}
			}
			sh.sendChatPayload(sess, payload)
		},
		OnStop: func() {
			if coverPaneID != "" {
				if ctrl := sh.paneTermBackFor(coverPaneID); ctrl != nil && ctrl.Active() {
					if sess != nil {
						sess.Busy.Set(false)
						sess.ActivityLine.Set("")
					}
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
						defer cancel()
						_ = ctrl.Stop(ctx)
					}()
					return
				}
			}
			sh.stopChatSessionAsync(sess)
		},
		OnResolvePrompt: func(res chatui.PromptResolution) {
			if coverPaneID == "" {
				return
			}
			ctrl := sh.paneTermBackFor(coverPaneID)
			if ctrl == nil || !ctrl.Active() {
				return
			}
			dec := strings.ToLower(strings.TrimSpace(res.Decision))
			if dec == "allow" || dec == "approve" {
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					_ = ctrl.Approve(ctx)
				}()
			}
		},
		OnOpenFile: func(path string, _ int) {
			_ = sh.OpenBotFilePreview(path, true)
		},
		OnRunInTerminal: func(code, _ string) {
			sh.RunCommandInActivePane(code)
		},
		OnSplitRight: func() {
			sh.OpenSplitChat("")
		},
		OnContinueInTerminal: func() {
			if coverPaneID != "" {
				sh.SetTerminalChatCover(coverPaneID, false)
			} else if sh.ActiveChatTabID() != "" {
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
			if strings.TrimSpace(agentID) != "" {
				sess.AgentID.Set(agentID)
				sess.AgentLabel.Set(agentID)
			}
			if strings.TrimSpace(modelID) != "" {
				sess.ModelID.Set(modelID)
				sess.ModelLabel.Set(modelID)
			}
			if strings.TrimSpace(effort) != "" {
				sess.Effort.Set(effort)
			}
			sess.FastMode.Set(fast)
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
			sh.rewindChatSessionAsync(sess, messageID)
		},
		OnAttachFiles: func(paths []string) {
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
				name := filepath.Base(clean)
				if name == "" || name == "." || name == string(filepath.Separator) {
					name = clean
				}
				sess.AddAttachment(chatui.Attachment{
					ID:   sess.NextAttachmentID("file"),
					Name: name,
					Path: clean,
				})
			}
		},
		OnSwitchAgent: func() {
			sh.handoffChatSessionAsync(sess)
		},
		OnHandOff: func() {
			sh.handoffChatSessionAsync(sess)
		},
	}
}

func (sh *Shell) renderChatTabPane(tokens kit.Tokens, tabID string) {
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil {
		return
	}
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
	sh.renderClosableInspectorWithClose(tokens, sh.tr.T(i18n.KeyChatTitle), icons.Agent, sh.CloseSplitChat, func() {
		chatui.ChatView(chatui.ChatViewProps{
			Tokens:  tokens,
			State:   sess,
			Actions: sh.chatActionsFor(sess, ""),
		})
	})
}

// BotsEnabled reports whether the Bots plugin master toggle is currently on.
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
// hides the LeftBots tab (switching back to LeftFiles), and closes PaneBotHome.
func (sh *Shell) DisableBots(ctx context.Context) error {
	if sh.botsEnabledSig != nil {
		sh.botsEnabledSig.Set(false)
	}
	if sh.wb != nil {
		if sh.wb.leftPane != nil && sh.wb.leftPane.Peek() == LeftBots {
			sh.wb.leftPane.Set(LeftFiles)
		}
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
	sh.settingsActive.Set(false)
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
	sh.settingsActive.Set(false)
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
	if cleanTitle == "" {
		cleanTitle = cleanChat
	}
	sess := sh.openConfiguredChatSession(sessID, cleanTitle)
	if sess == nil {
		return ""
	}
	if mod := sh.wb.ade.BotsModule(); mod != nil {
		for _, b := range mod.State.Bots.Peek() {
			if b.ID == cleanBot {
				sess.BotHomeName.Set(b.Name)
				if strings.TrimSpace(b.Agent) != "" {
					sess.AgentID.Set(b.Agent)
					sess.AgentLabel.Set(b.Agent)
				}
				if strings.TrimSpace(b.Model) != "" {
					sess.ModelID.Set(b.Model)
					sess.ModelLabel.Set(b.Model)
				}
				break
			}
		}
	}
	if sh.wb.ade.DaemonConnected() && len(sess.Rows.Peek()) == 0 {
		go sh.hydrateChatHistoryAsync(sess)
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
		sh.settingsActive.Set(false)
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
		sh.settingsActive.Set(false)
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
	sh.settingsActive.Set(false)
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
	a.sh.OpenBotChatTab(botID, "group-"+groupID, "Group "+groupID, true)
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

func (sh *Shell) renderBotsSidebarPanel(tokens kit.Tokens) {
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
		Tokens: tokens,
		Module: mod,
	})
}

func (sh *Shell) renderBotHomePane(tokens kit.Tokens) {
	mod := sh.ensureBotsModule()
	if mod == nil {
		return
	}
	sh.renderClosableInspector(tokens, sh.tr.T(i18n.KeyBotsHome), icons.Agent, func() {
		botsui.HomePanelView(botsui.HomePanelProps{
			Tokens: tokens,
			Module: mod,
		})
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
		if !mod.State.WizardOpen.Get() {
			mod.State.ResetWizardDraft()
			return
		}
		ui.Untrack(func() struct{} {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Right(0),
				s.Bottom(0),
				s.Left(0),
				s.ZIndex(60),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Background(kit.Color(p.UnfocusedHeaderDim)),
			).Children(func() {
				ui.Box().Style(s.Width(540), s.MaxWidth(s.Percent(92))).Children(func() {
					botsui.CreationWizardView(botsui.WizardProps{
						Tokens: tokens,
						Module: mod,
					})
				})
			})
			return struct{}{}
		})
	})
}
