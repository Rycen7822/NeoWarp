package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"weak"

	corebots "github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/desktop/boards"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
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

func (sh *Shell) ActiveChatTabID() string {
	if sh.activeChatTab == nil {
		return ""
	}
	return sh.activeChatTab.Peek()
}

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

type chatOpenOptions struct {
	Binding    *tabWorkspaceBinding
	AgentID    string
	ModelID    string
	ModelLabel string
	Effort     string
	FastMode   *bool
	PermMode   string
	PlanMode   *bool
	SkipProbe  bool
}

func newDesktopChatSessionID(prefix string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(raw[:]))
}

func normalizeChatPermissionMode(agentID string, mode chatui.PermissionMode) chatui.PermissionMode {
	supported := chatui.SupportedPermissionModes(agentID)
	if len(supported) == 0 {
		return chatui.PermissionAsk
	}
	for _, m := range supported {
		if m == mode {
			return mode
		}
	}
	return supported[0]
}

func (sh *Shell) OpenChatTab(title string) string {
	return sh.openChatTabWithOptions(title, chatOpenOptions{})
}

func (sh *Shell) openChatTabWithOptions(title string, opts chatOpenOptions) string {
	if sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	sessID := newDesktopChatSessionID("chat")
	tabID := chatTabPrefix + sessID
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = sh.tr.T(i18n.KeyChatTitle)
	}
	if sh.openConfiguredChatSessionWithOptions(sessID, cleanTitle, opts) == nil {
		return ""
	}

	entry := chatTabEntry{ID: tabID, SessionID: sessID, Title: cleanTitle}
	if opts.Binding != nil {
		entry.ProjectID = opts.Binding.ProjectID
		entry.WorkspaceID = opts.Binding.WorkspaceID
		entry.EnvID = opts.Binding.EnvID
		entry.WorkspaceDir = opts.Binding.WorkspaceDir
	}
	cur := append([]chatTabEntry(nil), sh.chatTabs.Peek()...)
	cur = append(cur, entry)
	sh.chatTabs.Set(cur)
	sh.syncOpenChatsToSidebar()
	sh.insertTabInOrder(tabID, entry.ProjectID)
	sh.ActivateChatTab(tabID)
	return tabID
}

// ActivateChatTab switches to tabID and immediately detaches hidden terminal rendering.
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
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncFindActivePane()
	if botID, _, isBot := sh.botForSessionID(entry.SessionID); isBot {
		sh.syncBotHomeSelectionOnChatFocus(botID)
	}
	sh.syncBotHomeOpenIndicators()
	sh.ensureSwarmWatchIfAntigravity(entry.SessionID)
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
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncFindActivePane()
}

func (sh *Shell) reattachActiveTerminalTab() {
	if sh.workspace == nil {
		return
	}
	if activeID := sh.workspace.ActiveTabID(); activeID != "" {
		_ = sh.workspace.SelectTab(activeID)
	}
}

// CloseChatTab closes tabID and releases its SessionState if unused by split chat or covers.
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
	sh.syncOpenChatsToSidebar()

	wasActive := sh.activeChatTab.Peek() == tabID
	if wasActive {
		sh.activeChatTab.Set("")
		sh.activateAdjacentAfterClose(removedOrderIdx)
	}
	sh.releaseChatSessionIfUnused(removed.SessionID)
	sh.deleteChatSessionBinding(removed.SessionID)
	sh.deleteSlashIndexForSession(removed.SessionID)
	sh.scheduleMemoryReclaim()
	if sh.ensureBlankTabIfEmpty() {
		return true
	}
	sh.syncBotHomeOpenIndicators()
	sh.bumpTabs()
	return true
}

func (sh *Shell) paneWorkspaceBinding(paneID string) (tabWorkspaceBinding, bool) {
	if sh.workspace == nil {
		return tabWorkspaceBinding{}, false
	}
	var ownerTabID string
	for _, tab := range sh.workspace.Tabs() {
		if found, _ := paneNodeContainsAndCount(tab.Root, paneID); found {
			ownerTabID = tab.ID
			break
		}
	}
	if ownerTabID == "" {
		ownerTabID = sh.workspace.ActiveTabID()
	}
	if ownerTabID != "" {
		if b, ok := sh.terminalTabBinding(ownerTabID); ok && (b.WorkspaceID != "" || b.ProjectID != "" || b.EnvID != "") {
			return b, true
		}
	}
	if spec, ok := sh.workspace.ActivePaneLaunchSpec(); ok && spec.Host == termcontract.HostWSL && strings.TrimSpace(spec.WSLDistro) != "" {
		return tabWorkspaceBinding{
			EnvID:        coreprojects.WSLEnvID(spec.WSLDistro),
			WorkspaceDir: strings.TrimSpace(sh.workspace.PaneCWD(paneID)),
		}, true
	}
	return tabWorkspaceBinding{}, false
}

func (sh *Shell) ensureSplitChatSession(title string) *chatui.SessionState {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	var bindingPtr *tabWorkspaceBinding
	if b, _, bound := sh.activeTabWorkspaceBinding(); bound {
		cp := b
		bindingPtr = &cp
	} else if sh.workspace != nil {
		if b, ok := sh.paneWorkspaceBinding(sh.workspace.ActivePaneID()); ok {
			cp := b
			bindingPtr = &cp
		}
	}
	sh.mu.Lock()
	sessID := sh.splitChatID
	isNew := false
	if sessID == "" {
		sessID = newDesktopChatSessionID("split-chat")
		sh.splitChatID = sessID
		isNew = true
	}
	sh.mu.Unlock()
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = sh.tr.T(i18n.KeyChatTitle)
	}
	opts := chatOpenOptions{}
	if isNew && bindingPtr != nil {
		opts.Binding = bindingPtr
	}
	return sh.openConfiguredChatSessionWithOptions(sessID, cleanTitle, opts)
}

func (sh *Shell) OpenSplitChat(title string) *chatui.SessionState {
	sess := sh.ensureSplitChatSession(title)
	if sess == nil {
		return nil
	}
	sh.settingsState.Active.Set(false)
	if sh.ActiveChatTabID() == "" {
		sh.leaveActiveChatTab()
	}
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
		sh.deleteChatSessionBinding(sessID)
	}
}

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
	sessID := newDesktopChatSessionID("cover")
	var opts chatOpenOptions
	if b, ok := sh.paneWorkspaceBinding(cleanID); ok {
		cp := b
		opts.Binding = &cp
	}
	sess := sh.openConfiguredChatSessionWithOptions(sessID, sh.tr.T(i18n.KeyChatTitle), opts)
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
			Tokens:              sh.Tokens(),
			State:               sess,
			Actions:             sh.chatActionsFor(sess, cleanID),
			TerminalLabel:       termLabel,
			MatchEffortShortcut: sh.matchChatEffortKeyEvent,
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

func (sh *Shell) TerminalChatCoverSessionID(paneID string) string {
	cleanID := strings.TrimSpace(paneID)
	if cleanID == "" {
		return ""
	}
	sh.mu.RLock()
	sess := sh.paneCovers[cleanID]
	sh.mu.RUnlock()
	if sess == nil {
		return ""
	}
	return sess.SessionID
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

func (sh *Shell) stopPaneSwarmOnCoverClear(cleanID string) {
	if cleanID == "" {
		return
	}
	if sh.workspace == nil || !sh.workspace.HasLivePane(cleanID) {
		sh.stopPaneSwarm(cleanID)
		return
	}
	key := paneSwarmKey(cleanID)
	sh.swarmMu.Lock()
	entry := sh.paneSwarmWatchers[key]
	coverOnly := entry != nil && !entry.agyCmdSeen
	sh.swarmMu.Unlock()
	if coverOnly {
		sh.stopPaneSwarm(cleanID)
	}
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
		sh.deleteChatSessionBinding(sessID)
	}
	sh.stopPaneSwarmOnCoverClear(cleanID)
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
	for _, paneID := range paneIDs {
		sh.stopPaneSwarmOnCoverClear(paneID)
	}
	for _, sessID := range sessIDs {
		sh.releaseChatSessionIfUnused(sessID)
		sh.deleteChatSessionBinding(sessID)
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

func (sh *Shell) configureSessionOpenUI(sess *chatui.SessionState, isBot bool) {
	if sess == nil {
		return
	}
	sess.EnableOpenUI = isBot
	sess.IsBotSession = isBot
	if !isBot {
		sess.OpenUIToolHandler = nil
		sess.OpenUIHostPaused = nil
		sess.OpenUILivePolicy = nil
		return
	}
	sess.OpenUIToolHandler = sh.openUIToolHandler()
	sess.OpenUIHostPaused = sh.isBotSurfacePaused(sess.SessionID)
	sess.OpenUILivePolicy = sh.liveUIPolicySignal()
}

func (sh *Shell) openConfiguredChatSession(sessID, title string) *chatui.SessionState {
	return sh.openConfiguredChatSessionWithOptions(sessID, title, chatOpenOptions{})
}

func (sh *Shell) openConfiguredChatSessionWithOptions(sessID, title string, opts chatOpenOptions) *chatui.SessionState {
	isBot := isBotChatSessionID(sessID)
	if opts.Binding != nil {
		b := *opts.Binding
		if b.ProjectID != "" || b.WorkspaceID != "" || b.EnvID != "" || b.WorkspaceDir != "" {
			sh.setChatSessionBinding(sessID, b)
		}
	}
	if existing := sh.wb.ade.ChatSession(sessID); existing != nil {
		sh.configureSessionOpenUI(existing, isBot)
		sh.bindChatSessionCallbacks(existing)
		return existing
	}
	sess := sh.wb.ade.OpenChatSession(sessID, title)
	if sess.EnvID != nil {
		sess.EnvID.Set(sh.chatSessionEnvID(sess))
	}
	sh.configureSessionOpenUI(sess, isBot)
	sh.applySettingsToChatSession(sess, sh.Settings())
	if cleanAgent := chatui.CanonicalAgentID(opts.AgentID); cleanAgent != "" {
		sess.AgentID.Set(cleanAgent)
		sess.AgentLabel.Set(chatui.AgentDisplayName(cleanAgent))
	}
	if cleanModel := strings.TrimSpace(opts.ModelID); cleanModel != "" {
		sess.ModelID.Set(cleanModel)
		sess.ModelLabel.Set(firstNonEmptyString(opts.ModelLabel, cleanModel))
	}
	if cleanEffort := strings.TrimSpace(opts.Effort); cleanEffort != "" {
		sess.Effort.Set(cleanEffort)
	}
	if opts.FastMode != nil {
		sess.FastMode.Set(*opts.FastMode)
	}
	effAgent := sh.effectiveChatAgent(sess)
	curPerm := sess.PermissionMode.Peek()
	if parsed, ok := parsePermissionModeValue(opts.PermMode); ok {
		curPerm = parsed
	}
	sess.PermissionMode.Set(normalizeChatPermissionMode(effAgent, curPerm))
	if opts.PlanMode != nil {
		sess.PlanMode.Set(*opts.PlanMode && chatAgentSupportsPlanMode(effAgent))
	} else if !chatAgentSupportsPlanMode(effAgent) {
		sess.PlanMode.Set(false)
	}
	sh.bindChatSessionCallbacks(sess)
	sh.sweepStaleAttachmentTempFilesAsync()
	sh.prewarmLocalSkillsAsync(sess)
	if !opts.SkipProbe && sh.wb.ade.DaemonConnected() && sh.chatModelsNeedFetch(sess, sess.AgentID.Peek()) {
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
	sess.OnRemoveAttachment = func(att chatui.Attachment) {
		sh.cleanupTempAttachmentPath(att.Path)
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
	sess.OnSubmitSecret = func(key, value, scope string) {
		sh.handleSessionSubmitSecret(sess, key, value, scope)
	}
	sess.OnCancelSecret = func(key string) {
		sh.handleSessionCancelSecret(sess, key)
	}
	sess.OnReportNotDrawn = func(surfaceID string, diagnostics []openui.Diagnostic) {
		sh.handleSessionReportNotDrawn(sess, surfaceID, diagnostics)
	}
	sess.OnFollowUp = func(prompt string) {
		sh.handleSessionFollowUp(sess, prompt)
	}
	sh.bindBotCanvasCallbacks(sess)
}

func (sh *Shell) bindBotCanvasCallbacks(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	if !sess.EnableOpenUI {
		sess.OnCanvasPersistOpen = nil
		sess.OnCanvasUndo = nil
		sess.OnCanvasPinToBoard = nil
		sess.OnCanvasSaveWarehouse = nil
		sess.OnCanvasFromWarehouse = nil
		sess.OnCanvasSelect = nil
		sess.OnOpenUIPatchFence = nil
		return
	}
	sess.OnCanvasPersistOpen = func(_, title, openuiSource string) {
		sh.persistOpenCanvasAsync(sess, title, openuiSource)
	}
	sess.OnCanvasUndo = func(canvasID string) {
		sh.undoCanvasAsync(sess, canvasID)
	}
	sess.OnCanvasPinToBoard = func(canvasID, boardID, title, openuiSource string) {
		sh.pinCanvasToBoardAsync(sess, canvasID, boardID, title, openuiSource)
	}
	sess.OnCanvasSaveWarehouse = func(_, title, openuiSource string) {
		sh.openSaveWarehouseForCanvas(sess, title, openuiSource)
	}
	sess.OnCanvasFromWarehouse = func() {
		sh.openWarehousePickerForCanvas(sess)
	}
	sess.OnCanvasSelect = func(canvasID string) {
		sh.selectCanvasAsync(sess, canvasID)
	}
	sess.OnOpenUIPatchFence = func(targetID, patchSource string) {
		sh.applyOpenUIPatchFenceAsync(sess, targetID, patchSource)
	}
}

func (sh *Shell) resolveBotIDForSession(sess *chatui.SessionState) string {
	if sh == nil || sess == nil {
		return ""
	}
	if id := sh.botIDForSession(sess); id != "" {
		return id
	}
	if id, _, ok := sh.botForSessionID(sess.SessionID); ok && id != "" {
		return id
	}
	clean := strings.TrimSpace(sess.SessionID)
	if rest, ok := strings.CutPrefix(clean, "bot-"); ok {
		if idx := strings.LastIndex(rest, "-"); idx > 0 {
			return strings.TrimSpace(rest[:idx])
		}
	}
	return ""
}

func (sh *Shell) sessionMatchesBotID(sessID, botID string) bool {
	cleanBot := strings.TrimSpace(botID)
	cleanSess := strings.TrimSpace(sessID)
	if cleanBot == "" || cleanSess == "" {
		return false
	}
	if matchedBot, _, ok := sh.botForSessionID(cleanSess); ok {
		return matchedBot == cleanBot
	}
	return strings.HasPrefix(cleanSess, "bot-"+cleanBot+"-")
}

type sessionCanvasGens struct {
	listSeq   uint64
	activeSeq uint64
}

func (sh *Shell) canvasGensLocked(sessID string, create bool) *sessionCanvasGens {
	if sh == nil {
		return nil
	}
	clean := strings.TrimSpace(sessID)
	if clean == "" {
		return nil
	}
	if sh.sessionCanvas == nil {
		if !create {
			return nil
		}
		sh.sessionCanvas = make(map[string]*sessionCanvasGens)
	}
	g := sh.sessionCanvas[clean]
	if g == nil && create {
		g = &sessionCanvasGens{}
		sh.sessionCanvas[clean] = g
	}
	return g
}

func (sh *Shell) nextCanvasListSeq(sessID string) uint64 {
	if sh == nil {
		return 0
	}
	sh.sessionCanvasMu.Lock()
	defer sh.sessionCanvasMu.Unlock()
	g := sh.canvasGensLocked(sessID, true)
	if g == nil {
		return 0
	}
	g.listSeq++
	return g.listSeq
}

func (sh *Shell) canvasListSeq(sessID string) uint64 {
	if sh == nil {
		return 0
	}
	sh.sessionCanvasMu.Lock()
	defer sh.sessionCanvasMu.Unlock()
	g := sh.canvasGensLocked(sessID, false)
	if g == nil {
		return 0
	}
	return g.listSeq
}

func (sh *Shell) nextCanvasActiveSeq(sessID string) uint64 {
	if sh == nil {
		return 0
	}
	sh.sessionCanvasMu.Lock()
	defer sh.sessionCanvasMu.Unlock()
	g := sh.canvasGensLocked(sessID, true)
	if g == nil {
		return 0
	}
	g.activeSeq++
	return g.activeSeq
}

func (sh *Shell) canvasActiveSeq(sessID string) uint64 {
	if sh == nil {
		return 0
	}
	sh.sessionCanvasMu.Lock()
	defer sh.sessionCanvasMu.Unlock()
	g := sh.canvasGensLocked(sessID, false)
	if g == nil {
		return 0
	}
	return g.activeSeq
}

func (sh *Shell) deleteCanvasGens(sessID string) {
	if sh == nil {
		return
	}
	clean := strings.TrimSpace(sessID)
	if clean == "" {
		return
	}
	sh.sessionCanvasMu.Lock()
	delete(sh.sessionCanvas, clean)
	sh.sessionCanvasMu.Unlock()
}

func (sh *Shell) upsertCanvasSummary(sess *chatui.SessionState, rec bothome.CanvasRecord) {
	if sess == nil || sess.CanvasList == nil || strings.TrimSpace(rec.ID) == "" {
		return
	}
	sh.nextCanvasListSeq(sess.SessionID)
	sum := bothome.CanvasSummary{
		ID:         rec.ID,
		BotID:      rec.BotID,
		SessionID:  rec.SessionID,
		Title:      rec.Title,
		Subtitle:   rec.Subtitle,
		TemplateID: rec.TemplateID,
		BoardID:    rec.BoardID,
		Revision:   rec.Revision,
		CanUndo:    len(rec.History) > 0,
		UpdatedAt:  rec.UpdatedAt,
	}
	cur := sess.CanvasList.Peek()
	next := make([]bothome.CanvasSummary, 0, len(cur)+1)
	next = append(next, sum)
	for _, item := range cur {
		if item.ID != sum.ID {
			next = append(next, item)
		}
	}
	sess.SetCanvasList(next)
}

func (sh *Shell) removeCanvasSummary(sess *chatui.SessionState, canvasID string) {
	if sess == nil || sess.CanvasList == nil || strings.TrimSpace(canvasID) == "" {
		return
	}
	sh.nextCanvasListSeq(sess.SessionID)
	cur := sess.CanvasList.Peek()
	next := make([]bothome.CanvasSummary, 0, len(cur))
	for _, item := range cur {
		if item.ID != canvasID {
			next = append(next, item)
		}
	}
	sess.SetCanvasList(next)
}

func (sh *Shell) refreshBotCanvasesAsync(sess *chatui.SessionState, botID string) {
	if sess == nil || !sess.EnableOpenUI || !sh.hasSurfaceDaemon() {
		return
	}
	cleanBot := strings.TrimSpace(botID)
	if cleanBot == "" {
		cleanBot = sh.resolveBotIDForSession(sess)
	}
	sh.fetchBotCanvasesAsync(sess, cleanBot)
}

func (sh *Shell) fetchBotCanvasesAsync(sess *chatui.SessionState, botID string) {
	if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil || sess == nil || !sess.EnableOpenUI {
		return
	}
	cleanBot := strings.TrimSpace(botID)
	if cleanBot == "" && strings.TrimSpace(sess.SessionID) == "" {
		return
	}
	seq := sh.nextCanvasListSeq(sess.SessionID)
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		list, err := sh.wb.ade.ListCanvases(ctx, cleanBot, sess.SessionID)
		if err != nil {
			return
		}
		sh.postChatUI(sess, func() {
			if sh.canvasListSeq(sess.SessionID) == seq {
				sess.SetCanvasList(list)
			}
		})
	}()
}

func (sh *Shell) persistOpenCanvasAsync(sess *chatui.SessionState, title, openuiSource string) {
	if sess == nil || !sess.EnableOpenUI || strings.TrimSpace(openuiSource) == "" || !sh.hasSurfaceDaemon() {
		return
	}
	botID := sh.resolveBotIDForSession(sess)
	activeSeq := sh.nextCanvasActiveSeq(sess.SessionID)
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		openTrue := true
		rec, err := sh.wb.ade.CreateCanvas(ctx, CanvasCreateRequest{
			BotID:        botID,
			SessionID:    sess.SessionID,
			Title:        strings.TrimSpace(title),
			OpenUISource: openuiSource,
			Open:         &openTrue,
		})
		if err != nil {
			return
		}
		sh.postChatUI(sess, func() {
			if sh.canvasActiveSeq(sess.SessionID) == activeSeq {
				curID := ""
				if sess.CanvasID != nil {
					curID = strings.TrimSpace(sess.CanvasID.Peek())
				}
				if curID == "" && sess.CanvasSource != nil && sess.CanvasSource.Peek() == openuiSource {
					sess.SyncCanvas(rec, true)
				}
			}
			sh.upsertCanvasSummary(sess, rec)
		})
		sh.fetchBotCanvasesAsync(sess, firstNonEmptyString(rec.BotID, botID))
	}()
}

func (sh *Shell) undoCanvasAsync(sess *chatui.SessionState, canvasID string) {
	cleanID := strings.TrimSpace(canvasID)
	if sess == nil || !sess.EnableOpenUI || cleanID == "" || !sh.hasSurfaceDaemon() {
		return
	}
	botID := sh.resolveBotIDForSession(sess)
	activeSeq := sh.nextCanvasActiveSeq(sess.SessionID)
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		openTrue := true
		rec, err := sh.wb.ade.UndoCanvas(ctx, botID, sess.SessionID, cleanID, &openTrue)
		if err != nil {
			sh.setChatNotice(sess, err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			if sh.canvasActiveSeq(sess.SessionID) == activeSeq {
				sess.SyncCanvas(rec, true)
			}
			sh.upsertCanvasSummary(sess, rec)
		})
		sh.fetchBotCanvasesAsync(sess, firstNonEmptyString(rec.BotID, botID))
	}()
}

func (sh *Shell) pinCanvasToBoardAsync(sess *chatui.SessionState, canvasID, boardID, title, openuiSource string) {
	if sess == nil || !sess.EnableOpenUI || !sh.hasSurfaceDaemon() {
		return
	}
	cleanCanvas := strings.TrimSpace(canvasID)
	cleanBoard := strings.TrimSpace(boardID)
	if cleanCanvas == "" && strings.TrimSpace(openuiSource) == "" {
		return
	}
	botID := sh.resolveBotIDForSession(sess)
	deactGen := sh.surfaceDeactGen.Load()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		pinned, err := sh.wb.ade.PinBoard(ctx, BoardPinRequest{
			ID:           cleanBoard,
			BotID:        botID,
			SessionID:    sess.SessionID,
			CanvasID:     cleanCanvas,
			Title:        strings.TrimSpace(title),
			OpenUISource: openuiSource,
		})
		if err != nil {
			if sh.surfaceDeactGen.Load() == deactGen {
				sh.setChatNotice(sess, err.Error())
			}
			return
		}
		sh.postSurfaceUIForGen(deactGen, func() {
			sh.upsertBoardRecordUI(pinned)
			sh.SetRightBoardOpen(true)
			curCanvasID := ""
			if sess.CanvasID != nil {
				curCanvasID = strings.TrimSpace(sess.CanvasID.Peek())
			}
			sameCanvas := (cleanCanvas != "" && curCanvasID == cleanCanvas) ||
				(cleanCanvas == "" && curCanvasID == "" &&
					sess.CanvasSource != nil && sess.CanvasSource.Peek() == openuiSource)
			if sess.CanvasBoardID != nil && sameCanvas {
				sess.CanvasBoardID.Set(pinned.ID)
			}
			if cleanCanvas != "" && sess.CanvasList != nil {
				cur := slices.Clone(sess.CanvasList.Peek())
				changed := false
				for i := range cur {
					if cur[i].ID == cleanCanvas && cur[i].BoardID != pinned.ID {
						cur[i].BoardID = pinned.ID
						changed = true
					}
				}
				if changed {
					sess.SetCanvasList(cur)
				}
			}
		})
		sh.fetchBotCanvasesAsync(sess, firstNonEmptyString(pinned.BotID, botID))
	}()
}

func (sh *Shell) openSaveWarehouseForCanvas(sess *chatui.SessionState, title, openuiSource string) {
	if sh == nil || sess == nil || !sess.EnableOpenUI || strings.TrimSpace(openuiSource) == "" {
		return
	}
	botID := sh.resolveBotIDForSession(sess)
	if sh.warehouseDialogBotID != nil {
		sh.warehouseDialogBotID.Set(botID)
	}
	if sh.warehouseDialogSessionID != nil {
		sh.warehouseDialogSessionID.Set(sess.SessionID)
	}
	if sh.saveWarehouseDraft != nil {
		sh.saveWarehouseDraft.Set(boards.SaveWarehouseDraft{
			Name:         strings.TrimSpace(title),
			OpenUISource: openuiSource,
		})
	}
	if sh.saveWarehouseOpen != nil {
		sh.saveWarehouseOpen.Set(true)
	}
}

func (sh *Shell) openWarehousePickerForCanvas(sess *chatui.SessionState) {
	if sh == nil || sess == nil || !sess.EnableOpenUI {
		return
	}
	botID := sh.resolveBotIDForSession(sess)
	if sh.warehouseDialogBotID != nil {
		sh.warehouseDialogBotID.Set(botID)
	}
	if sh.warehouseDialogSessionID != nil {
		sh.warehouseDialogSessionID.Set(sess.SessionID)
	}
	sh.refreshWarehouseAsync(botID)
	if sh.warehouseDialogOpen != nil {
		sh.warehouseDialogOpen.Set(true)
	}
}

func (sh *Shell) selectCanvasAsync(sess *chatui.SessionState, canvasID string) {
	cleanID := strings.TrimSpace(canvasID)
	if sess == nil || !sess.EnableOpenUI || cleanID == "" || !sh.hasSurfaceDaemon() {
		return
	}
	botID := sh.resolveBotIDForSession(sess)
	activeSeq := sh.nextCanvasActiveSeq(sess.SessionID)
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		rec, _, err := sh.wb.ade.GetCanvas(ctx, botID, sess.SessionID, cleanID)
		if err != nil {
			sh.setChatNotice(sess, err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			if sh.canvasActiveSeq(sess.SessionID) == activeSeq {
				sess.SyncCanvas(rec, true)
			}
			sh.upsertCanvasSummary(sess, rec)
		})
	}()
}

func (sh *Shell) resolveActiveCanvasIDForPatch(sess *chatui.SessionState, targetID string) string {
	if cid := strings.TrimSpace(targetID); cid != "" {
		return cid
	}
	if sess == nil {
		return ""
	}
	if sess.CanvasID != nil {
		if cid := strings.TrimSpace(sess.CanvasID.Peek()); cid != "" {
			return cid
		}
	}
	if sess.CanvasList != nil {
		for _, item := range sess.CanvasList.Peek() {
			if strings.TrimSpace(item.ID) != "" && strings.TrimSpace(item.SessionID) == strings.TrimSpace(sess.SessionID) {
				return strings.TrimSpace(item.ID)
			}
		}
	}
	return ""
}

func (sh *Shell) applyOpenUIPatchFenceAsync(sess *chatui.SessionState, targetID, patchSource string) {
	if sess == nil || !sess.EnableOpenUI || strings.TrimSpace(patchSource) == "" || !sh.hasSurfaceDaemon() {
		return
	}
	cid := sh.resolveActiveCanvasIDForPatch(sess, targetID)
	if cid == "" {
		return
	}
	botID := sh.resolveBotIDForSession(sess)
	activeSeq := sh.nextCanvasActiveSeq(sess.SessionID)
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		openTrue := true
		rec, err := sh.wb.ade.PatchCanvas(ctx, CanvasPatchRequest{
			ID:        cid,
			BotID:     botID,
			SessionID: sess.SessionID,
			Patch:     patchSource,
			Open:      &openTrue,
		})
		if err != nil {
			sh.setChatNotice(sess, err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			if sh.canvasActiveSeq(sess.SessionID) == activeSeq {
				sess.SyncCanvas(rec, true)
			}
			sh.upsertCanvasSummary(sess, rec)
		})
		sh.fetchBotCanvasesAsync(sess, firstNonEmptyString(rec.BotID, botID))
	}()
}

func (sh *Shell) editBoardInCanvas(board bothome.BoardRecord) {
	if sh == nil || strings.TrimSpace(board.ID) == "" || sh.wb == nil || sh.wb.ade == nil || !sh.BotsEnabled() {
		return
	}
	botID := firstNonEmptyString(board.BotID, sh.firstActiveBotID())
	if botID == "" {
		return
	}
	chatID := firstNonEmptyString(sh.lastOpenChatForBot(botID), sh.firstKnownChatForBot(botID), "default")
	tabID := sh.OpenBotChatTab(botID, chatID, "", true)
	if tabID == "" {
		return
	}
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil || !sess.EnableOpenUI {
		return
	}
	activeSeq := sh.nextCanvasActiveSeq(sess.SessionID)
	sess.SyncCanvas(bothome.CanvasRecord{
		BotID:        botID,
		SessionID:    sess.SessionID,
		Title:        board.Title,
		Subtitle:     board.Subtitle,
		TemplateID:   board.TemplateID,
		BoardID:      board.ID,
		OpenUISource: board.OpenUISource,
		Revision:     board.Revision,
		State:        board.State,
	}, true)
	if !sh.hasSurfaceDaemon() {
		return
	}
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		var reuseID string
		if srcID := strings.TrimSpace(board.SourceCanvasID); srcID != "" {
			if existing, _, err := sh.wb.ade.GetCanvas(ctx, botID, sess.SessionID, srcID); err == nil &&
				strings.TrimSpace(existing.BoardID) == strings.TrimSpace(board.ID) {
				if existing.OpenUISource == board.OpenUISource &&
					strings.TrimSpace(existing.Title) == strings.TrimSpace(board.Title) &&
					strings.TrimSpace(existing.Subtitle) == strings.TrimSpace(board.Subtitle) &&
					reflect.DeepEqual(existing.State, board.State) {
					sh.postChatUI(sess, func() {
						if sh.canvasActiveSeq(sess.SessionID) == activeSeq {
							sess.SyncCanvas(existing, true)
						}
						sh.upsertCanvasSummary(sess, existing)
					})
					sh.fetchBotCanvasesAsync(sess, botID)
					return
				}
				reuseID = existing.ID
			}
		}
		openTrue := true
		rec, err := sh.wb.ade.CreateCanvas(ctx, CanvasCreateRequest{
			ID:           reuseID,
			BotID:        botID,
			SessionID:    sess.SessionID,
			Title:        board.Title,
			Subtitle:     board.Subtitle,
			TemplateID:   board.TemplateID,
			BoardID:      board.ID,
			OpenUISource: board.OpenUISource,
			State:        board.State,
			Open:         &openTrue,
		})
		if err != nil {
			sh.setChatNotice(sess, err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			if sh.canvasActiveSeq(sess.SessionID) == activeSeq {
				sess.SyncCanvas(rec, true)
			}
			sh.upsertCanvasSummary(sess, rec)
		})
		sh.fetchBotCanvasesAsync(sess, firstNonEmptyString(rec.BotID, botID))
	}()
}

var (
	sessionPromptsMu sync.Mutex
	sessionPrompts   = make(map[weak.Pointer[Shell]]map[string]string)
)

// SetSessionActiveUIPromptID binds or clears the active UI prompt ID for not_drawn diagnostics.
func (sh *Shell) SetSessionActiveUIPromptID(sessionID, promptID string) {
	if sh == nil {
		return
	}
	cleanSess := strings.TrimSpace(sessionID)
	if cleanSess == "" {
		return
	}
	wp := weak.Make(sh)
	sessionPromptsMu.Lock()
	defer sessionPromptsMu.Unlock()
	m := sessionPrompts[wp]
	if m == nil {
		if strings.TrimSpace(promptID) == "" {
			return
		}
		m = make(map[string]string)
		sessionPrompts[wp] = m
		runtime.AddCleanup(sh, func(key weak.Pointer[Shell]) {
			sessionPromptsMu.Lock()
			delete(sessionPrompts, key)
			sessionPromptsMu.Unlock()
		}, wp)
	}
	cleanPrompt := strings.TrimSpace(promptID)
	if cleanPrompt == "" {
		delete(m, cleanSess)
		return
	}
	m[cleanSess] = cleanPrompt
}

func (sh *Shell) ActiveUIPromptIDForSession(sessionID string) string {
	if sh == nil {
		return ""
	}
	cleanSess := strings.TrimSpace(sessionID)
	if cleanSess == "" {
		return ""
	}
	wp := weak.Make(sh)
	sessionPromptsMu.Lock()
	defer sessionPromptsMu.Unlock()
	if m := sessionPrompts[wp]; m != nil {
		return m[cleanSess]
	}
	return ""
}

func (sh *Shell) handleSessionSubmitSecret(sess *chatui.SessionState, key, value, scope string) {
	if sess == nil {
		return
	}
	if sh == nil || (!sess.IsBotSession && !isBotChatSessionID(sess.SessionID)) {
		sess.ClearActiveSecret()
		return
	}
	cleanKey := strings.TrimSpace(key)
	if cleanKey == "" || value == "" || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	var prevReq *chatui.SecretRequest
	if cur := sess.ActiveSecret.Peek(); cur != nil {
		copied := *cur
		prevReq = &copied
	} else {
		prevReq = &chatui.SecretRequest{
			Key:          cleanKey,
			DefaultScope: chatui.SecretScope(strings.TrimSpace(scope)),
		}
	}
	botID := sh.resolveBotIDForSession(sess)
	if botID == "" {
		sess.SetActiveSecret(prevReq)
		sess.Notice.Set(sh.T(i18n.KeyShellSaveFailed) + "bot session unresolved")
		return
	}
	req := control.SecretStoreRequest{
		BotID:     botID,
		SessionID: sess.SessionID,
		Key:       cleanKey,
		Value:     value,
		Scope:     control.SecretScope(strings.TrimSpace(scope)),
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := sh.wb.ade.SubmitBotSecret(ctx, req); err != nil {
			sh.postChatUI(sess, func() {
				sess.SetActiveSecret(prevReq)
				sess.Notice.Set(sh.T(i18n.KeyShellSaveFailed) + err.Error())
			})
			return
		}
		sh.postChatUI(sess, func() {
			sess.ClearActiveSecret()
		})
	}()
}

func (sh *Shell) handleSessionCancelSecret(sess *chatui.SessionState, key string) {
	if sess == nil {
		return
	}
	sess.ClearActiveSecret()
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	cleanKey := strings.TrimSpace(key)
	note := "secret declined"
	if cleanKey != "" {
		note = "secret declined: " + cleanKey
	}
	promptID := sh.ActiveUIPromptIDForSession(sess.SessionID)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if promptID != "" {
			if _, err := sh.wb.ade.DeclineBotUIPrompt(ctx, promptID, note); err == nil {
				sh.SetSessionActiveUIPromptID(sess.SessionID, "")
			}
			return
		}
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
		if client == nil || cleanKey == "" {
			return
		}
		_ = client.Call(ctx, rpcv1.MethodChatPromptCancel, map[string]any{
			"session_id": sess.SessionID,
			"prompt_id":  cleanKey,
			"reason":     note,
		}, nil)
	}()
}

func (sh *Shell) handleSessionReportNotDrawn(sess *chatui.SessionState, surfaceID string, diagnostics []openui.Diagnostic) {
	if sh == nil || sess == nil || (!sess.EnableOpenUI && !sess.IsBotSession && !isBotChatSessionID(sess.SessionID)) {
		return
	}
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	promptID := sh.ActiveUIPromptIDForSession(sess.SessionID)
	if promptID == "" {
		if trimmed, ok := strings.CutPrefix(strings.TrimSpace(surfaceID), "prompt:"); ok {
			promptID = strings.TrimSpace(trimmed)
		}
	}
	if promptID == "" {
		return
	}
	msgs := make([]string, 0, len(diagnostics))
	for _, d := range diagnostics {
		msg := strings.TrimSpace(d.Message)
		if msg == "" {
			msg = strings.TrimSpace(d.Code)
		}
		if msg != "" {
			msgs = append(msgs, msg)
		}
	}
	if len(msgs) == 0 {
		msgs = []string{"openui root not drawn"}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = sh.wb.ade.ReportBotUIPromptNotDrawn(ctx, promptID, msgs)
	}()
}

func (sh *Shell) handleSessionFollowUp(sess *chatui.SessionState, prompt string) {
	if sh == nil || sess == nil {
		return
	}
	clean := strings.TrimSpace(prompt)
	if clean == "" {
		return
	}
	if sh.wb == nil || sh.wb.ade == nil {
		if sess.Draft != nil {
			sess.Draft.Set(clean)
		}
		return
	}
	mode := chatui.DeliverySend
	if sess.Busy.Peek() {
		if sess.QueueFollowUps.Peek() {
			mode = chatui.DeliveryQueue
		} else {
			mode = chatui.DeliverySteer
		}
	}
	sh.sendChatPayload(sess, chatui.SendPayload{
		Text:           clean,
		Mode:           mode,
		PermissionMode: sess.PermissionMode.Peek(),
		ModelID:        sess.ModelID.Peek(),
		Effort:         sess.Effort.Peek(),
		FastMode:       sess.FastMode.Peek(),
		PlanMode:       sess.PlanMode.Peek(),
	})
}

func (sh *Shell) applySettingsToChatSession(sess *chatui.SessionState, st config.Settings) {
	if sess == nil {
		return
	}
	sess.FontScale.Set(st.EffectiveChatFontScale())
	sess.ContentWidth.Set(chatui.ContentWidth(st.EffectiveChatContentWidth()))
	if sess.ExpandHeights != nil {
		sess.ExpandHeights.Set(chatui.NormalizeExpandHeights(chatui.ExpandHeights{
			Steps:      chatui.ExpandHeight(st.EffectiveChatStepsExpandHeight()),
			Thinking:   chatui.ExpandHeight(st.EffectiveChatThinkingExpandHeight()),
			ToolOutput: chatui.ExpandHeight(st.EffectiveChatToolOutputExpandHeight()),
			InlineDiff: chatui.ExpandHeight(st.EffectiveChatInlineDiffExpandHeight()),
		}))
	}
	sess.QueueFollowUps.Set(st.ChatQueueFollowUpsEnabled())
	if agent := chatui.CanonicalAgentID(st.EffectiveChatDefaultAgent()); agent != "" && sess.AgentID.Peek() == "" {
		sess.AgentID.Set(agent)
		sess.AgentLabel.Set(chatui.AgentDisplayName(agent))
	}
	effAgent := sh.effectiveChatAgent(sess)
	sess.PermissionMode.Set(normalizeChatPermissionMode(effAgent, sess.PermissionMode.Peek()))
	if !chatAgentSupportsPlanMode(effAgent) {
		sess.PlanMode.Set(false)
	}
}

func (sh *Shell) syncChatSessionsFromSettings(st config.Settings) {
	if sh.wb == nil {
		return
	}
	if sh.wb.projectsState != nil && sh.wb.projectsState.DefaultAgent != nil {
		sh.wb.projectsState.DefaultAgent.Set(st.EffectiveChatDefaultAgent())
	}
	if sh.wb.ade == nil {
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
		pendingChatUI.close(sess)
	}
	sh.releaseChatSwarm(sessID)
	sh.deleteCanvasGens(sessID)
	sh.deleteSlashIndexForSession(sessID)
	clearChatSubscribeForSession(sessID)
	if client := sh.wb.ade.DaemonClientForSession(sessID); client != nil && !client.Closed() {
		go func(id string, cli *ipc.Client) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = cli.Call(ctx, rpcv1.MethodChatUnsubscribe, map[string]any{"session_id": id}, nil)
		}(sessID, client)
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

func (sh *Shell) openChatModelPicker(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	sess.ClosePopovers()
	if sess.ModelPickerOpen != nil {
		sess.ModelPickerOpen.Set(true)
	}
	curAgent := chatui.CanonicalAgentID(sess.AgentID.Peek())
	if curAgent == "" {
		curAgent = chatui.CanonicalAgentID(sh.effectiveChatAgent(sess))
	}
	if sh.chatModelsNeedFetch(sess, curAgent) {
		sh.fetchChatModelsAsync(sess, curAgent, false, true)
	}
}

func (sh *Shell) chatActionsFor(sess *chatui.SessionState, coverPaneID string) chatui.ChatActions {
	runTermBackControl := func(fn func(context.Context) bool) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = fn(ctx)
		}()
	}
	isBot := sess != nil && (sess.IsBotSession || isBotChatSessionID(sess.SessionID))
	openAgentPicker := func() {
		sh.openChatModelPicker(sess)
	}
	var onSplitRight func()
	if !isBot {
		onSplitRight = func() {
			if sh.mode != nil && sh.mode.Peek() == ModeSplit &&
				sh.inspector != nil && sh.inspector.Peek() == PaneChat {
				sh.CloseSplitChat()
				return
			}
			sh.OpenSplitChat("")
		}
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
			sh.sendChatPayload(sess, payload)
		},
		OnStop: func() {
			if ctrl := sh.activePaneTermBack(coverPaneID); ctrl != nil {
				if sess != nil {
					settleChatSessionStreamingRows(sess, true)
				}
				runTermBackControl(ctrl.Stop)
				return
			}
			sh.stopChatSessionAsync(sess)
		},
		OnLoadOlderHistory: func(cursor string, limit int) {
			sh.loadOlderChatHistoryAsync(sess, cursor, limit)
		},
		OnLoadFullToolOutput: func(itemID string, done func(string, error)) {
			sh.loadChatToolFullOutputAsync(sess, itemID, done)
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
		OnOpenFile: func(path string, line int) {
			if err := sh.OpenChatFilePreview(sess, path, line, true); err != nil {
				sh.setChatNotice(sess, sh.T(i18n.KeyShellOpenFileFailed)+err.Error())
			}
		},
		OnOpenFileExternal: func(path string) {
			if err := sh.OpenChatFileExternal(sess, path); err != nil {
				sh.setChatNotice(sess, sh.T(i18n.KeyShellOpenFileFailed)+err.Error())
			}
		},
		OnRunInTerminal: func(code, _ string) {
			sh.RunCommandInActivePane(code)
		},
		OnSplitRight: onSplitRight,
		OnUpdateSettings: func(fontScale int, width chatui.ContentWidth) {
			sh.mutateChatSettings(func(st *config.Settings) {
				st.ChatFontScale = chatui.ClampFontScale(fontScale)
				st.ChatContentWidth = string(width)
			})
		},
		OnSetExpandHeights: func(heights chatui.ExpandHeights) {
			sh.setChatExpandHeights(heights)
		},
		OnSetPermissionMode: func(mode chatui.PermissionMode) {
			if sess == nil {
				return
			}
			prev := sess.PermissionMode.Peek()
			sh.bumpChatLocalOptGen(sess, "perm")
			sess.PermissionMode.Set(mode)
			sh.updateChatSessionOptionsAsync(sess, map[string]any{
				"permission_mode": string(mode),
			}, func() {
				sess.PermissionMode.Set(prev)
			})
		},
		OnSetPlanMode: func(on bool) {
			if sess == nil {
				return
			}
			if on && !chatAgentSupportsPlanMode(sh.effectiveChatAgent(sess)) {
				return
			}
			prev := sess.PlanMode.Peek()
			sh.bumpChatLocalOptGen(sess, "plan_mode")
			sess.PlanMode.Set(on)
			sh.updateChatSessionOptionsAsync(sess, map[string]any{
				"plan_mode": on,
			}, func() {
				sess.PlanMode.Set(prev)
			})
		},
		OnClearGoal: func() {
			if sess == nil {
				return
			}
			prev := sess.ThreadGoal.Peek()
			sh.bumpChatLocalOptGen(sess, "goal")
			sess.ThreadGoal.Set("")
			sh.updateChatSessionOptionsAsync(sess, map[string]any{
				"thread_goal": "",
			}, func() {
				sess.ThreadGoal.Set(prev)
			})
		},
		OnContinueInterrupted: func() {
			if sess == nil {
				return
			}
			sess.UsageLimit.Set(chatui.UsageLimitNotice{})
			if len(sess.Queue.Peek()) > 0 {
				sh.chatQueueActionAsync(sess, rpcv1.MethodChatQueueResume, map[string]any{"session_id": sess.SessionID})
				return
			}
			sh.sendChatPayload(sess, chatui.SendPayload{
				Text:           "Continue",
				Mode:           chatui.DeliverySend,
				PermissionMode: sess.PermissionMode.Peek(),
				ModelID:        sess.ModelID.Peek(),
				Effort:         sess.Effort.Peek(),
				FastMode:       sess.FastMode.Peek(),
				PlanMode:       sess.PlanMode.Peek(),
			})
		},
		OnSetModel: func(agentID, modelID, effort string, fast bool) {
			if sess == nil {
				return
			}
			prevAgent := chatui.CanonicalAgentID(sess.AgentID.Peek())
			if prevAgent == "" {
				prevAgent = chatui.CanonicalAgentID(sh.effectiveChatAgent(sess))
			}
			prevModel := strings.TrimSpace(sess.ModelID.Peek())
			prevModelLabel := strings.TrimSpace(sess.ModelLabel.Peek())
			prevEffort := strings.TrimSpace(sess.Effort.Peek())
			prevFast := sess.FastMode.Peek()
			prevPerm := sess.PermissionMode.Peek()
			prevPlanMode := sess.PlanMode.Peek()
			loadedAgent := chatui.CanonicalAgentID(sess.ModelsAgent.Peek())
			nextAgent := chatui.CanonicalAgentID(agentID)
			agentChanged := nextAgent != "" && nextAgent != prevAgent
			if nextAgent != "" {
				sess.AgentID.Set(nextAgent)
				sess.AgentLabel.Set(chatui.AgentDisplayName(nextAgent))
			}
			trimmedModel := strings.TrimSpace(modelID)
			effectiveFast := fast
			selectedCtxWin := 0
			if trimmedModel != "" {
				sess.ModelID.Set(trimmedModel)
				lbl := trimmedModel
				for _, mc := range sess.Models.Peek() {
					mcAgent := chatui.CanonicalAgentID(mc.AgentID)
					if mc.ModelID == trimmedModel && (nextAgent == "" || mcAgent == "" || mcAgent == nextAgent) {
						if strings.TrimSpace(mc.ModelLabel) != "" {
							lbl = mc.ModelLabel
						}
						if !mc.SupportsFast {
							effectiveFast = false
						}
						if mc.ContextWindow > 0 {
							selectedCtxWin = mc.ContextWindow
						}
						break
					}
				}
				sess.ModelLabel.Set(lbl)
			} else {
				sess.ModelID.Set("")
				sess.ModelLabel.Set("Default")
				if agentChanged {
					effectiveFast = false
				}
			}
			trimmedEffort := strings.TrimSpace(effort)
			if agentChanged {
				nextPerm := normalizeChatPermissionMode(nextAgent, prevPerm)
				nextPlanMode := prevPlanMode && chatAgentSupportsPlanMode(nextAgent)
				sess.PermissionMode.Set(nextPerm)
				sess.PlanMode.Set(nextPlanMode)
				sh.bumpChatLocalOptGen(sess, "agent", "model", "effort", "fast", "perm", "plan_mode")
				sh.syncOpenChatsToSidebar()
			} else {
				var changed []string
				if trimmedModel != prevModel {
					changed = append(changed, "model")
				}
				if trimmedEffort != prevEffort {
					changed = append(changed, "effort")
				}
				if effectiveFast != prevFast {
					changed = append(changed, "fast")
				}
				if len(changed) == 0 && trimmedModel == "" {
					changed = append(changed, "model")
				}
				if len(changed) > 0 {
					sh.bumpChatLocalOptGen(sess, changed...)
				}
			}
			sess.Effort.Set(trimmedEffort)
			sess.FastMode.Set(effectiveFast)
			if agentChanged {
				sess.ClearPendingEffortStep()
				sess.Notice.Set("")
				sh.fetchChatModelsAsync(sess, nextAgent, false, true)
				sh.syncChatSessionAgentAsync(
					sess, prevAgent, prevModel, prevModelLabel, prevEffort, prevFast, prevPerm, prevPlanMode,
					nextAgent, trimmedModel, trimmedEffort, effectiveFast,
				)
				return
			}
			if nextAgent != "" && loadedAgent != "" && nextAgent != loadedAgent {
				sh.fetchChatModelsAsync(sess, nextAgent, false, false)
			}
			var prevUsage *chatui.ContextUsage
			if !agentChanged && trimmedModel != prevModel && sess.ContextUsage != nil {
				if cur := sess.ContextUsage.Peek(); cur != nil {
					cpPrev := *cur
					prevUsage = &cpPrev
					cpNext := *cur
					cpNext.WindowTokens = selectedCtxWin
					cpNext.Percentage = 0
					if selectedCtxWin > 0 && cpNext.UsedTokens > 0 {
						cpNext.Percentage = min(float32(cpNext.UsedTokens)*100/float32(selectedCtxWin), 100)
					}
					cpNext.Critical = cpNext.Percentage >= 85
					sess.ContextUsage.Set(&cpNext)
				}
			}
			sh.updateChatSessionOptionsAsync(sess, map[string]any{
				"model":  trimmedModel,
				"effort": trimmedEffort,
				"fast":   effectiveFast,
			}, func() {
				sess.ModelID.Set(prevModel)
				sess.ModelLabel.Set(firstNonEmptyString(prevModelLabel, "Default"))
				sess.Effort.Set(prevEffort)
				sess.FastMode.Set(prevFast)
				if prevUsage != nil && sess.ContextUsage != nil {
					sess.ContextUsage.Set(prevUsage)
				}
			})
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
			if sess == nil {
				return
			}
			rb := chatQueueRollback{pause: sess.QueuePause.Peek(), hasPause: true}
			sh.chatQueueActionWithRollbackAsync(sess, rpcv1.MethodChatQueueResume, map[string]any{"session_id": sess.SessionID}, rb)
		},
		OnEditQueued: func(id, text string) {
			if sess == nil {
				return
			}
			rb := chatQueueRollback{queue: slices.Clone(sess.Queue.Peek()), hasQueue: true}
			sh.chatQueueActionWithRollbackAsync(sess, rpcv1.MethodChatQueueEdit, map[string]any{
				"session_id": sess.SessionID,
				"message_id": id,
				"text":       text,
			}, rb)
		},
		OnMoveQueued: func(id string, delta int) {
			if sess == nil {
				return
			}
			prev := slices.Clone(sess.Queue.Peek())
			if len(prev) == 0 {
				return
			}
			reordered := slices.Clone(prev)
			for i := range reordered {
				if reordered[i].ID == id {
					j := i + delta
					if j >= 0 && j < len(reordered) {
						reordered[i], reordered[j] = reordered[j], reordered[i]
					}
					break
				}
			}
			ids := make([]string, 0, len(reordered))
			for _, item := range reordered {
				if item.ID != "" {
					ids = append(ids, item.ID)
				}
			}
			if len(ids) == 0 {
				return
			}
			rb := chatQueueRollback{queue: prev, hasQueue: true}
			sh.chatQueueActionWithRollbackAsync(sess, rpcv1.MethodChatQueueReorder, map[string]any{
				"session_id":  sess.SessionID,
				"message_ids": ids,
			}, rb)
		},
		OnRemoveQueued: func(id string) {
			if sess == nil {
				return
			}
			rb := chatQueueRollback{queue: slices.Clone(sess.Queue.Peek()), hasQueue: true}
			sh.chatQueueActionWithRollbackAsync(sess, rpcv1.MethodChatQueueRemove, map[string]any{
				"session_id": sess.SessionID,
				"message_id": id,
			}, rb)
		},
		OnSteerQueued: func(id string) {
			sh.steerQueuedChatAsync(sess, id)
		},
		OnRewindToMessage: func(messageID string) {
			sh.rewindChatSessionWithModeAsync(sess, messageID, true)
		},
		OnAttachFiles: func(paths []string) {
			attachChatFiles(sess, paths)
		},
		OnAttachImageBytes: func(name, mime string, raw []byte) {
			sh.attachChatImageBytes(sess, name, mime, raw)
		},
		OnQueryPicker: func(mode chatui.PickerMode, query string) []chatui.PickerItem {
			return sh.queryChatPicker(sess, mode, query)
		},
		OnJumpToOutline: func(entry chatui.OutlineEntry) {
			sh.jumpToOutlineAsync(sess, entry)
		},
		OnStopWorker: func(workerID string) {
			sh.stopChatWorkerAsync(sess, workerID)
		},
		OnStopAllWorkers: func() {
			if sess == nil {
				return
			}
			for _, w := range sess.Workers.Peek() {
				if strings.EqualFold(strings.TrimSpace(w.Status), "running") ||
					strings.EqualFold(strings.TrimSpace(w.Status), "needs-you") ||
					w.NeedsAttention {
					sh.stopChatWorkerAsync(sess, w.ID)
				}
			}
		},
		OnOpenSubagentPanel: func(workerID string) bool {
			if sess == nil || strings.TrimSpace(workerID) == "" {
				return false
			}
			for _, w := range sess.Workers.Peek() {
				if w.ID == workerID && w.Transcript != nil {
					w.Transcript.ScrollToEnd()
					break
				}
			}
			if sess.SelectedSidebarSubagent != nil {
				sess.SelectedSidebarSubagent.Set(workerID)
			}
			sh.OpenRightSidebar(RightSubagent)
			return true
		},
		OnOpenSwarmPanel: func() bool {
			sh.openSwarmPanel()
			return true
		},
		OnSearchHistory: func(query, anchorID string) []chatui.FindMatch {
			return sh.searchChatHistory(sess, query, anchorID)
		},
		OnOpenUIAction: func(_ string, ev openui.ActionEvent) {
			if sess == nil || !sess.EnableOpenUI {
				return
			}
			sh.handleBotOpenUIAction(sess, ev)
		},
		OnSwitchAgent: openAgentPicker,
	}
}

func (sh *Shell) handleBotOpenUIAction(sess *chatui.SessionState, ev openui.ActionEvent) {
	if sh == nil || sess == nil || !sess.EnableOpenUI {
		return
	}
	switch ev.Type {
	case "copy_to_clipboard":
		text, _ := ev.Params["text"].(string)
		if text != "" {
			sh.copyToClipboard(text)
		}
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

const (
	workspaceFileIndexTTL        = 15 * time.Second
	workspaceFileIndexMaxFiles   = 5000
	workspaceFileIndexMaxDepth   = 16
	workspaceFileIndexMaxEntries = 8
	maxThumbDecodeBytes          = 20 << 20
	localSkillCacheTTL           = 30 * time.Second
	localSkillCacheMaxEntries    = 32
	staleAttachmentTmpMaxAge     = time.Hour
)

type fileIndexEntry struct {
	items      []chatui.PickerItem
	updatedAt  time.Time
	lastAccess time.Time
	scanning   bool
	done       chan struct{}
	waiters    []*chatui.SessionState
}

type workspaceFileIndex struct {
	mu      sync.Mutex
	entries map[string]*fileIndexEntry
}

func scanWorkspaceFilesFullDepth(root string) []chatui.PickerItem {
	cleanRoot := strings.TrimSpace(root)
	if cleanRoot == "" {
		return nil
	}
	skipDirs := map[string]bool{
		".git": true, "node_modules": true, ".work": true, "vendor": true,
		".venv": true, "__pycache__": true, "third_party": true, "dist": true, "target": true,
	}
	var items []chatui.PickerItem
	_ = filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == cleanRoot {
			return nil
		}
		name := d.Name()
		if name == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && (skipDirs[name] || (strings.HasPrefix(name, ".") && name != ".agents")) {
			return filepath.SkipDir
		}
		rel, relErr := filepath.Rel(cleanRoot, path)
		if relErr != nil || rel == "." {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if strings.Count(slashRel, "/") >= workspaceFileIndexMaxDepth {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		kind := "file"
		detail := "File"
		if d.IsDir() {
			kind = "dir"
			detail = "Folder"
		}
		items = append(items, chatui.PickerItem{
			ID:         kind + ":" + slashRel,
			Kind:       kind,
			Label:      slashRel,
			Detail:     detail,
			InsertText: "@" + slashRel,
		})
		if len(items) >= workspaceFileIndexMaxFiles {
			return fs.SkipAll
		}
		return nil
	})
	slices.SortFunc(items, func(a, b chatui.PickerItem) int {
		if a.Kind != b.Kind {
			if a.Kind == "file" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Label, b.Label)
	})
	chatui.PreparePickerItems(items)
	return items
}

func (sh *Shell) chatSessionWorkspaceDir(sess *chatui.SessionState) string {
	if sess != nil {
		if binding, ok := sh.chatSessionBinding(sess.SessionID); ok && strings.TrimSpace(binding.WorkspaceDir) != "" {
			return strings.TrimSpace(binding.WorkspaceDir)
		}
		if sess.IsBotSession || isBotChatSessionID(sess.SessionID) {
			botID, _, ok := sh.botForSessionID(sess.SessionID)
			if !ok {
				botID = sh.botIDForSession(sess)
			}
			if botID == "" {
				botID = sh.cachedBotIDForSession(sess.SessionID)
			}
			if botID != "" {
				if rec, ok := sh.cachedBotRecord(botID); ok {
					wd := corebots.EffectiveBotWorkingDir(rec.EnvID, rec.WorkingDir, rec.ID, rec.Folder)
					if strings.TrimSpace(wd) != "" {
						return strings.TrimSpace(wd)
					}
				}
				if folder := strings.TrimSpace(sh.botFolderForID(botID)); folder != "" {
					return folder
				}
			}
		}
	}
	return sh.effectiveChatWorkspaceDir()
}

func (sh *Shell) queryCachedWorkspaceFiles(sess *chatui.SessionState, wsRoot string) []chatui.PickerItem {
	cleanRoot := strings.TrimSpace(wsRoot)
	if cleanRoot == "" {
		return nil
	}
	idx := &sh.fileIndex
	now := time.Now()
	idx.mu.Lock()
	if idx.entries == nil {
		idx.entries = make(map[string]*fileIndexEntry)
	}
	ent, ok := idx.entries[cleanRoot]
	if ok && len(ent.items) > 0 && now.Sub(ent.updatedAt) < workspaceFileIndexTTL {
		ent.lastAccess = now
		items := ent.items
		idx.mu.Unlock()
		return items
	}
	if !ok {
		ent = &fileIndexEntry{lastAccess: now}
		idx.entries[cleanRoot] = ent
		idx.evictLRULocked(cleanRoot)
	} else {
		ent.lastAccess = now
	}
	staleItems := ent.items
	needStart := !ent.scanning
	var waitCh chan struct{}
	if needStart {
		ent.scanning = true
		ent.done = make(chan struct{})
		waitCh = ent.done
	} else {
		waitCh = ent.done
	}
	if sess != nil && sess.Picker != nil && !slices.Contains(ent.waiters, sess) {
		ent.waiters = append(ent.waiters, sess)
	}
	idx.mu.Unlock()

	if needStart {
		go func(doneCh chan struct{}) {
			scanned := scanWorkspaceFilesFullDepth(cleanRoot)
			idx.mu.Lock()
			ent.items = scanned
			ent.updatedAt = time.Now()
			ent.scanning = false
			waiters := ent.waiters
			ent.waiters = nil
			close(doneCh)
			idx.mu.Unlock()
			for _, w := range waiters {
				if w == nil || w.Picker == nil {
					continue
				}
				target := w
				sh.postChatUI(target, func() {
					if target.Picker.Mode.Peek() == chatui.PickerAt {
						q := target.Picker.Query.Peek()
						filtered := chatui.FilterPickerItems(chatui.PickerAt, q, scanned)
						target.Picker.Items.Set(filtered)
						target.Picker.Open.Set(len(filtered) > 0 || strings.TrimSpace(q) != "")
					}
				})
			}
		}(waitCh)
	}
	if len(staleItems) > 0 {
		return staleItems
	}
	if sess != nil && sess.HasMountedContext() {
		return nil
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-waitCh:
		idx.mu.Lock()
		items := ent.items
		idx.mu.Unlock()
		return items
	case <-timer.C:
		return nil
	}
}

func (idx *workspaceFileIndex) evictLRULocked(keepKey string) {
	for len(idx.entries) > workspaceFileIndexMaxEntries {
		oldestKey := ""
		var oldestAt time.Time
		for k, e := range idx.entries {
			if k == keepKey || (e != nil && e.scanning) {
				continue
			}
			ts := time.Time{}
			if e != nil {
				ts = e.lastAccess
				if ts.IsZero() {
					ts = e.updatedAt
				}
			}
			if oldestKey == "" || ts.Before(oldestAt) {
				oldestKey = k
				oldestAt = ts
			}
		}
		if oldestKey == "" {
			break
		}
		delete(idx.entries, oldestKey)
	}
}

func (sh *Shell) queryChatPicker(
	sess *chatui.SessionState,
	mode chatui.PickerMode,
	_ string,
) []chatui.PickerItem {
	wsRoot := sh.chatSessionWorkspaceDir(sess)
	switch mode {
	case chatui.PickerSlash:
		return sh.buildSlashPickerItems(sess, wsRoot)
	case chatui.PickerAt:
		return sh.queryCachedWorkspaceFiles(sess, wsRoot)
	default:
		return nil
	}
}

var skillFrontmatterBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 8192)
		return &b
	},
}

func parseSkillFrontmatter(skillMDPath string) (name, desc string, disableSlash bool) {
	f, err := os.Open(skillMDPath)
	if err != nil {
		return "", "", false
	}
	defer func() { _ = f.Close() }()
	bp := skillFrontmatterBufPool.Get().(*[]byte)
	buf := *bp
	defer skillFrontmatterBufPool.Put(bp)
	n, _ := f.Read(buf)
	if n <= 0 {
		return "", "", false
	}
	content := strings.ReplaceAll(string(buf[:n]), "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return "", "", false
	}
	rest := content[4:]
	endIdx := strings.Index(rest, "\n---")
	if endIdx < 0 {
		return "", "", false
	}
	lines := strings.Split(rest[:endIdx], "\n")
	for i := 0; i < len(lines); i++ {
		rawLine := lines[i]
		if len(rawLine) > 0 && (rawLine[0] == ' ' || rawLine[0] == '\t') {
			continue
		}
		trimmed := strings.TrimSpace(rawLine)
		if val, ok := strings.CutPrefix(trimmed, "name:"); ok {
			name = strings.TrimSpace(strings.Trim(strings.TrimSpace(val), `"'`))
			continue
		}
		if val, ok := strings.CutPrefix(trimmed, "disable-slash-command:"); ok {
			if strings.EqualFold(strings.TrimSpace(val), "true") {
				disableSlash = true
			}
			continue
		}
		if val, ok := strings.CutPrefix(trimmed, "description:"); ok {
			val = strings.TrimSpace(val)
			if val == ">" || val == ">-" || val == ">+" || val == "|" || val == "|-" || val == "|+" {
				var parts []string
				for j := i + 1; j < len(lines); j++ {
					sub := lines[j]
					if strings.TrimSpace(sub) == "" {
						continue
					}
					if sub[0] != ' ' && sub[0] != '\t' {
						break
					}
					parts = append(parts, strings.TrimSpace(sub))
					i = j
				}
				desc = strings.Join(parts, " ")
			} else {
				desc = strings.TrimSpace(strings.Trim(val, `"'`))
			}
		}
	}
	return name, desc, disableSlash
}

func canonicalSlashAgentID(agentID string) string {
	switch norm := strings.ToLower(strings.TrimSpace(agentID)); norm {
	case "agy", "antigravity":
		return "antigravity"
	case "auggie":
		return "aug"
	case "mimo":
		return "mimo-code"
	default:
		return norm
	}
}

func agentLocalSkillDirs(canonAgent, wsRoot, homeDir string) []string {
	var dirs []string
	switch canonAgent {
	case "antigravity":
		dirs = append(dirs, antigravityLocalSkillDirs(homeDir)...)
	case "claude":
		if wsRoot != "" {
			dirs = append(dirs, filepath.Join(wsRoot, ".claude", "skills"))
		}
		if homeDir != "" {
			dirs = append(dirs, filepath.Join(homeDir, ".claude", "skills"))
		}
	case "codex":
		if wsRoot != "" {
			dirs = append(dirs, filepath.Join(wsRoot, ".codex", "skills"))
		}
		if homeDir != "" {
			dirs = append(dirs, filepath.Join(homeDir, ".codex", "skills"))
		}
	}
	return dirs
}

func antigravityLocalSkillDirs(homeDir string) []string {
	geminiDir := strings.TrimSpace(os.Getenv("GEMINI_DIR"))
	if geminiDir != "" {
		if !filepath.IsAbs(geminiDir) {
			geminiDir = ""
		} else if info, err := os.Stat(geminiDir); err != nil || !info.IsDir() {
			geminiDir = ""
		}
	}
	if geminiDir == "" {
		if strings.TrimSpace(homeDir) == "" {
			return nil
		}
		geminiDir = filepath.Join(homeDir, ".gemini")
	}
	dirs := []string{
		filepath.Join(geminiDir, "config", "skills"),
		filepath.Join(geminiDir, "skills"),
		filepath.Join(geminiDir, "antigravity-cli", "skills"),
	}
	disabledPlugins := loadAntigravityDisabledPlugins(filepath.Join(geminiDir, "config", "config.json"))
	pluginsRoot := filepath.Join(geminiDir, "config", "plugins")
	if entries, err := os.ReadDir(pluginsRoot); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			pName := strings.TrimSpace(ent.Name())
			if pName == "" || strings.HasPrefix(pName, ".") || disabledPlugins[strings.ToLower(pName)] {
				continue
			}
			dirs = append(dirs, filepath.Join(pluginsRoot, pName, "skills"))
		}
	}
	dirs = append(dirs, filepath.Join(geminiDir, "antigravity-cli", "builtin", "skills"))
	return dirs
}

func loadAntigravityDisabledPlugins(configPath string) map[string]bool {
	raw, err := os.ReadFile(configPath)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var cfg struct {
		Plugins map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"plugins"`
	}
	if json.Unmarshal(raw, &cfg) != nil || len(cfg.Plugins) == 0 {
		return nil
	}
	disabled := make(map[string]bool)
	for name, entry := range cfg.Plugins {
		if entry.Enabled != nil && !*entry.Enabled {
			disabled[strings.ToLower(strings.TrimSpace(name))] = true
		}
	}
	return disabled
}

type slashCommandEntry struct {
	commands  []slashWireCommand
	fromAgent bool
	updatedAt time.Time
	fetching  bool
	waiters   []*chatui.SessionState
}

type slashWireCommand struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	Source       string `json:"source,omitempty"`
	ArgumentHint string `json:"argument_hint,omitempty"`
}

type discoveredLocalSkill struct {
	name string
	desc string
}

type localSkillEntry struct {
	skills     []discoveredLocalSkill
	updatedAt  time.Time
	lastAccess time.Time
	scanning   bool
	done       chan struct{}
	waiters    []*chatui.SessionState
}

type slashCommandIndex struct {
	mu          sync.Mutex
	entries     map[string]*slashCommandEntry
	localSkills map[string]*localSkillEntry
}

func (sh *Shell) deleteSlashIndexForSession(sessID string) {
	cleanID := strings.TrimSpace(sessID)
	if sh == nil || cleanID == "" {
		return
	}
	suffix := "\x00" + cleanID
	idx := &sh.slashIndex
	idx.mu.Lock()
	for k := range idx.entries {
		if strings.HasSuffix(k, suffix) {
			delete(idx.entries, k)
		}
	}
	idx.mu.Unlock()
}

func (sh *Shell) invalidateLocalSkillsCache() {
	if sh == nil {
		return
	}
	idx := &sh.slashIndex
	idx.mu.Lock()
	idx.localSkills = nil
	idx.mu.Unlock()
}

func scanLocalSkillsDisk(
	canonAgent, wslDistro, wsRoot string,
	isBot, fromAgent bool,
) []discoveredLocalSkill {
	scanRoot := strings.TrimSpace(wsRoot)
	if wslDistro != "" && scanRoot != "" {
		if unc, err := mapWSLPathToUNC(wslDistro, scanRoot); err == nil {
			scanRoot = unc
		} else {
			scanRoot = ""
		}
	}
	var skillDirs []string
	if scanRoot != "" {
		skillDirs = append(skillDirs,
			filepath.Join(scanRoot, ".agents", "skills"),
			filepath.Join(scanRoot, "skills"),
		)
		if isBot {
			skillDirs = append(skillDirs, filepath.Join(scanRoot, "skills", ".system"))
		}
	}
	if wslDistro == "" && !fromAgent {
		homeDir, _ := os.UserHomeDir()
		if strings.TrimSpace(homeDir) != "" {
			skillDirs = append(skillDirs, filepath.Join(homeDir, ".agents", "skills"))
		}
		skillDirs = append(skillDirs, agentLocalSkillDirs(canonAgent, scanRoot, homeDir)...)
	}
	var out []discoveredLocalSkill
	seen := make(map[string]bool, 32)
	for _, skillsDir := range skillDirs {
		entries, err := os.ReadDir(skillsDir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			dirName := strings.TrimSpace(ent.Name())
			if dirName == "" || strings.HasPrefix(dirName, ".") {
				continue
			}
			skillMD := filepath.Join(skillsDir, dirName, "SKILL.md")
			if _, err := os.Stat(skillMD); err != nil {
				continue
			}
			fmName, desc, disableSlash := parseSkillFrontmatter(skillMD)
			if disableSlash {
				continue
			}
			skillName := strings.TrimPrefix(strings.TrimSpace(fmName), "/")
			if skillName == "" {
				skillName = dirName
			}
			skKey := strings.ToLower(skillName)
			if seen[skKey] {
				continue
			}
			seen[skKey] = true
			out = append(out, discoveredLocalSkill{name: skillName, desc: desc})
		}
	}
	return out
}

func (sh *Shell) queryCachedLocalSkills(
	sess *chatui.SessionState,
	canonAgent, wslDistro, wsRoot string,
	isBot, fromAgent bool,
) []discoveredLocalSkill {
	geminiDir := ""
	if wslDistro == "" && !fromAgent && canonAgent == "antigravity" {
		geminiDir = strings.TrimSpace(os.Getenv("GEMINI_DIR"))
	}
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%t\x00%t\x00%s",
		canonAgent, strings.TrimSpace(wslDistro), strings.TrimSpace(wsRoot), isBot, fromAgent, geminiDir)
	now := time.Now()
	idx := &sh.slashIndex
	idx.mu.Lock()
	if idx.localSkills == nil {
		idx.localSkills = make(map[string]*localSkillEntry)
	}
	ent, ok := idx.localSkills[key]
	if ok && !ent.updatedAt.IsZero() && now.Sub(ent.updatedAt) < localSkillCacheTTL {
		ent.lastAccess = now
		skills := ent.skills
		idx.mu.Unlock()
		return skills
	}
	if !ok {
		ent = &localSkillEntry{lastAccess: now}
		idx.localSkills[key] = ent
		for len(idx.localSkills) > localSkillCacheMaxEntries {
			oldestKey := ""
			var oldestAt time.Time
			for k, e := range idx.localSkills {
				if k == key || (e != nil && e.scanning) {
					continue
				}
				ts := e.lastAccess
				if oldestKey == "" || ts.Before(oldestAt) {
					oldestKey = k
					oldestAt = ts
				}
			}
			if oldestKey == "" {
				break
			}
			delete(idx.localSkills, oldestKey)
		}
	} else {
		ent.lastAccess = now
	}
	stale := ent.skills
	hasStale := !ent.updatedAt.IsZero()
	needStart := !ent.scanning
	var waitCh chan struct{}
	if needStart {
		ent.scanning = true
		ent.done = make(chan struct{})
		waitCh = ent.done
	} else {
		waitCh = ent.done
	}
	if sess != nil && sess.Picker != nil && !slices.Contains(ent.waiters, sess) {
		ent.waiters = append(ent.waiters, sess)
	}
	idx.mu.Unlock()

	if needStart {
		go func(doneCh chan struct{}) {
			scanned := scanLocalSkillsDisk(canonAgent, wslDistro, wsRoot, isBot, fromAgent)
			idx.mu.Lock()
			ent.skills = scanned
			ent.updatedAt = time.Now()
			ent.scanning = false
			waiters := ent.waiters
			ent.waiters = nil
			close(doneCh)
			idx.mu.Unlock()
			for _, w := range waiters {
				if w == nil || w.Picker == nil {
					continue
				}
				target := w
				sh.postChatUI(target, func() {
					sh.refreshOpenSlashPicker(target, sh.chatSessionWorkspaceDir(target))
				})
			}
		}(waitCh)
	}
	if hasStale {
		return stale
	}
	if sess != nil && sess.HasMountedContext() {
		return nil
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-waitCh:
		idx.mu.Lock()
		skills := ent.skills
		idx.mu.Unlock()
		return skills
	case <-timer.C:
		return nil
	}
}

func (sh *Shell) prewarmLocalSkillsAsync(sess *chatui.SessionState) {
	if sh == nil || sess == nil {
		return
	}
	canonAgent := canonicalSlashAgentID(sh.effectiveChatAgent(sess))
	wsRoot := sh.chatSessionWorkspaceDir(sess)
	wslDistro := sh.chatSessionWSLDistro(sess)
	isBot := sess.IsBotSession || isBotChatSessionID(sess.SessionID)
	go func() {
		_ = sh.queryCachedLocalSkills(nil, canonAgent, wslDistro, wsRoot, isBot, false)
	}()
}

const (
	slashCommandCacheTTL      = 5 * time.Minute
	slashCommandEmptyCacheTTL = 20 * time.Second
)

func slashCommandScopeKey(sessionID, agentID, wslDistro, wsRoot string) string {
	return canonicalSlashAgentID(agentID) + "\x00" +
		strings.TrimSpace(wslDistro) + "\x00" +
		strings.TrimSpace(wsRoot) + "\x00" +
		strings.TrimSpace(sessionID)
}

func chatAgentSupportsPlanMode(agentID string) bool {
	switch canonicalSlashAgentID(agentID) {
	case "codex", "claude":
		return true
	default:
		return false
	}
}

func chatAgentSupportsCompaction(agentID string) bool {
	switch canonicalSlashAgentID(agentID) {
	case "agui", "cursor", "kiro", "aug", "gemini", "cline", "dsh", "qoder-cn":
		return false
	default:
		return true
	}
}

func (sh *Shell) refreshOpenSlashPicker(sess *chatui.SessionState, wsRoot string) {
	if sess == nil || sess.Picker == nil || sess.Picker.Mode.Peek() != chatui.PickerSlash {
		return
	}
	q := sess.Picker.Query.Peek()
	filtered := chatui.FilterPickerItems(chatui.PickerSlash, q, sh.buildSlashPickerItems(sess, wsRoot))
	sess.Picker.Items.Set(filtered)
	if idx := sess.Picker.SelectedIndex.Peek(); len(filtered) == 0 || idx >= len(filtered) {
		sess.Picker.SelectedIndex.Set(0)
	}
	sess.Picker.Open.Set(len(filtered) > 0 || strings.TrimSpace(q) != "")
}

func (sh *Shell) chatSessionWSLDistro(sess *chatui.SessionState) string {
	if sess == nil {
		return ""
	}
	if binding, ok := sh.chatSessionBinding(sess.SessionID); ok {
		if d, ok := coreprojects.ParseWSLEnvID(binding.EnvID); ok {
			return d
		}
		if _, env, envOK := sh.lookupWorkspaceEnv(binding.WorkspaceID); envOK {
			if env.Kind == coreprojects.EnvKindWSL {
				if d := strings.TrimSpace(env.WSLDistro); d != "" {
					return d
				}
				if d, ok := coreprojects.ParseWSLEnvID(env.ID); ok {
					return d
				}
			}
		}
	}
	if sess.EnvID != nil {
		if d, ok := coreprojects.ParseWSLEnvID(sess.EnvID.Peek()); ok {
			return d
		}
	}
	if sess.IsBotSession || isBotChatSessionID(sess.SessionID) {
		botID, _, ok := sh.botForSessionID(sess.SessionID)
		if !ok {
			botID = sh.botIDForSession(sess)
		}
		if botID == "" {
			botID = sh.cachedBotIDForSession(sess.SessionID)
		}
		if botID != "" {
			if rec, ok := sh.cachedBotRecord(botID); ok {
				if d, ok := coreprojects.ParseWSLEnvID(rec.EnvID); ok {
					return d
				}
			}
		}
	}
	return ""
}

func (sh *Shell) applyLiveSlashCommands(sess *chatui.SessionState, commandsJSON string) {
	if sess == nil || strings.TrimSpace(commandsJSON) == "" {
		return
	}
	var cmds []slashWireCommand
	if json.Unmarshal([]byte(commandsJSON), &cmds) != nil {
		return
	}
	agentID := strings.ToLower(strings.TrimSpace(sh.effectiveChatAgent(sess)))
	wsRoot := sh.chatSessionWorkspaceDir(sess)
	wslDistro := sh.chatSessionWSLDistro(sess)
	key := slashCommandScopeKey(sess.SessionID, agentID, wslDistro, wsRoot)
	sharedKey := slashCommandScopeKey("", agentID, wslDistro, wsRoot)
	now := time.Now()

	idx := &sh.slashIndex
	idx.mu.Lock()
	if idx.entries == nil {
		idx.entries = make(map[string]*slashCommandEntry)
	}
	ent := idx.entries[key]
	if ent == nil {
		ent = &slashCommandEntry{}
		idx.entries[key] = ent
	}
	ent.commands = cmds
	ent.fromAgent = true
	ent.updatedAt = now
	ent.fetching = false
	if len(cmds) > 0 && sharedKey != key {
		shared := idx.entries[sharedKey]
		if shared == nil {
			shared = &slashCommandEntry{}
			idx.entries[sharedKey] = shared
		}
		shared.commands = slices.Clone(cmds)
		shared.fromAgent = true
		shared.updatedAt = now
		shared.fetching = false
	}
	idx.mu.Unlock()

	sh.refreshOpenSlashPicker(sess, wsRoot)
}

func (idx *slashCommandIndex) lookupSharedLocked(
	sharedKey, key string,
	now time.Time,
	enforceTTL bool,
) ([]slashWireCommand, bool, bool) {
	if sharedKey == key {
		return nil, false, false
	}
	shared := idx.entries[sharedKey]
	if shared == nil || len(shared.commands) == 0 {
		return nil, false, false
	}
	if enforceTTL && now.Sub(shared.updatedAt) >= slashCommandCacheTTL {
		return nil, false, false
	}
	return slices.Clone(shared.commands), shared.fromAgent, true
}

func (sh *Shell) queryCachedSlashCommands(
	sess *chatui.SessionState,
	agentID, wsRoot, wslDistro string,
) ([]slashWireCommand, bool) {
	if sh == nil {
		return nil, false
	}
	normAgent := canonicalSlashAgentID(agentID)
	if normAgent == "" {
		return nil, false
	}
	sessID := ""
	if sess != nil {
		sessID = strings.TrimSpace(sess.SessionID)
	}
	key := slashCommandScopeKey(sessID, normAgent, wslDistro, wsRoot)
	sharedKey := slashCommandScopeKey("", normAgent, wslDistro, wsRoot)
	now := time.Now()

	idx := &sh.slashIndex
	idx.mu.Lock()
	if idx.entries == nil {
		idx.entries = make(map[string]*slashCommandEntry)
	}
	ent, ok := idx.entries[key]
	if ok && !ent.updatedAt.IsZero() {
		ttl := slashCommandCacheTTL
		if len(ent.commands) == 0 {
			ttl = slashCommandEmptyCacheTTL
		}
		if now.Sub(ent.updatedAt) < ttl {
			if len(ent.commands) > 0 {
				cmds := slices.Clone(ent.commands)
				fromAgent := ent.fromAgent
				idx.mu.Unlock()
				return cmds, fromAgent
			}
			if cmds, fromAgent, hit := idx.lookupSharedLocked(sharedKey, key, now, true); hit {
				idx.mu.Unlock()
				return cmds, fromAgent
			}
			cmds := slices.Clone(ent.commands)
			fromAgent := ent.fromAgent
			idx.mu.Unlock()
			return cmds, fromAgent
		}
	}
	if sh.wb == nil || sh.wb.ade == nil || !sh.wb.ade.DaemonConnected() {
		if ok && len(ent.commands) > 0 {
			cmds := slices.Clone(ent.commands)
			fromAgent := ent.fromAgent
			idx.mu.Unlock()
			return cmds, fromAgent
		}
		if cmds, fromAgent, hit := idx.lookupSharedLocked(sharedKey, key, now, false); hit {
			idx.mu.Unlock()
			return cmds, fromAgent
		}
		idx.mu.Unlock()
		return nil, false
	}
	if !ok {
		ent = &slashCommandEntry{}
		idx.entries[key] = ent
	}
	staleCmds := slices.Clone(ent.commands)
	staleFromAgent := ent.fromAgent
	if len(staleCmds) == 0 {
		if cmds, fromAgent, hit := idx.lookupSharedLocked(sharedKey, key, now, false); hit {
			staleCmds = cmds
			staleFromAgent = fromAgent
		}
	}
	needFetch := !ent.fetching
	if needFetch {
		ent.fetching = true
	}
	if sess != nil && sess.Picker != nil && !slices.Contains(ent.waiters, sess) {
		ent.waiters = append(ent.waiters, sess)
	}
	idx.mu.Unlock()

	if needFetch {
		reqStarted := now
		go func() {
			client := sh.wb.ade.DaemonClientForSession(sessID)
			var res struct {
				Commands  []slashWireCommand `json:"commands"`
				FromAgent bool               `json:"from_agent"`
			}
			if client != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_ = client.Call(ctx, rpcv1.MethodChatCommandsList, map[string]any{
					"session_id":    sessID,
					"provider_kind": normAgent,
					"workspace_dir": wsRoot,
					"wsl_distro":    wslDistro,
				}, &res)
			}
			doneAt := time.Now()
			idx.mu.Lock()
			if !ent.updatedAt.After(reqStarted) &&
				!(len(res.Commands) == 0 && len(ent.commands) > 0 && ent.fromAgent) {
				ent.commands = res.Commands
				ent.fromAgent = res.FromAgent
				ent.updatedAt = doneAt
			}
			if res.FromAgent && len(res.Commands) > 0 && sharedKey != key {
				shared := idx.entries[sharedKey]
				if shared == nil {
					shared = &slashCommandEntry{}
					idx.entries[sharedKey] = shared
				}
				if !shared.updatedAt.After(reqStarted) {
					shared.commands = slices.Clone(res.Commands)
					shared.fromAgent = true
					shared.updatedAt = doneAt
				}
			}
			ent.fetching = false
			waiters := ent.waiters
			ent.waiters = nil
			idx.mu.Unlock()
			for _, w := range waiters {
				if w == nil || w.Picker == nil {
					continue
				}
				target := w
				sh.postChatUI(target, func() {
					sh.refreshOpenSlashPicker(target, sh.chatSessionWorkspaceDir(target))
				})
			}
		}()
	}
	return staleCmds, staleFromAgent
}

func (sh *Shell) buildSlashPickerItems(sess *chatui.SessionState, wsRoot string) []chatui.PickerItem {
	agentID := ""
	if sess != nil {
		agentID = strings.ToLower(strings.TrimSpace(sh.effectiveChatAgent(sess)))
	}
	wslDistro := sh.chatSessionWSLDistro(sess)
	items := make([]chatui.PickerItem, 0, 64)
	if chatAgentSupportsPlanMode(agentID) {
		items = append(items, chatui.PickerItem{
			ID: "cmd-plan", Kind: "command", Label: "/plan",
			Detail: sh.T(i18n.KeyShellDraftAnImplementationPlan), InsertText: "/plan",
		})
	}
	if chatAgentSupportsCompaction(agentID) {
		items = append(items, chatui.PickerItem{
			ID: "cmd-compact", Kind: "command", Label: "/compact",
			Detail: sh.T(i18n.KeyShellSummarizeConversationContext), InsertText: "/compact",
		})
	}
	items = append(items,
		chatui.PickerItem{
			ID: "cmd-new", Kind: "command", Label: "/new",
			Detail: sh.T(i18n.KeyChatNewChat), InsertText: "/new",
		},
		chatui.PickerItem{
			ID: "cmd-model", Kind: "command", Label: "/model",
			Detail: sh.T(i18n.KeyChatSwitchCliModel), InsertText: "/model",
		},
		chatui.PickerItem{
			ID: "cmd-clear", Kind: "command", Label: "/clear",
			Detail: sh.T(i18n.KeyShellResetConversationContext), InsertText: "/clear",
		},
	)

	seenLabels := make(map[string]bool, len(items)+32)
	seenSkillNames := make(map[string]bool, 32)
	for _, it := range items {
		seenLabels[strings.ToLower(it.Label)] = true
	}

	dynCmds, fromAgent := sh.queryCachedSlashCommands(sess, agentID, wsRoot, wslDistro)
	for _, cmd := range dynCmds {
		name := strings.TrimPrefix(strings.TrimSpace(cmd.Name), "/")
		if name == "" {
			continue
		}
		label := "/" + name
		lKey := strings.ToLower(label)
		if seenLabels[lKey] {
			continue
		}
		seenLabels[lKey] = true
		kind := strings.ToLower(strings.TrimSpace(cmd.Source))
		switch kind {
		case "extension", "prompt", "skill":
		default:
			kind = "command"
		}
		if kind == "skill" {
			skName := strings.ToLower(strings.TrimPrefix(name, "skill:"))
			seenSkillNames[skName] = true
		}
		desc := strings.TrimSpace(cmd.Description)
		if desc == "" && kind == "skill" {
			desc = sh.T(i18n.KeyShellWorkspaceSkill)
		}
		items = append(items, chatui.PickerItem{
			ID:           kind + "-" + name,
			Kind:         kind,
			Label:        label,
			ArgumentHint: strings.TrimSpace(cmd.ArgumentHint),
			Detail:       desc,
			InsertText:   label,
		})
	}

	isBot := sess != nil && (sess.IsBotSession || isBotChatSessionID(sess.SessionID))
	skillPrefix := "/"
	if agentID == "pi" {
		skillPrefix = "/skill:"
	}
	localSkills := sh.queryCachedLocalSkills(sess, canonicalSlashAgentID(agentID), wslDistro, wsRoot, isBot, fromAgent)
	for _, sk := range localSkills {
		skKey := strings.ToLower(sk.name)
		label := skillPrefix + sk.name
		if seenSkillNames[skKey] || seenLabels[strings.ToLower(label)] {
			continue
		}
		seenSkillNames[skKey] = true
		seenLabels[strings.ToLower(label)] = true
		desc := sk.desc
		if desc == "" {
			desc = sh.T(i18n.KeyShellWorkspaceSkill)
		}
		items = append(items, chatui.PickerItem{
			ID:         "skill-" + sk.name,
			Kind:       "skill",
			Label:      label,
			Detail:     desc,
			InsertText: label,
		})
	}
	chatui.PreparePickerItems(items)
	return items
}

func imageMIMETypeForPath(path string) string {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	default:
		return ""
	}
}

func decodeImageBytesThumb(raw []byte) *ui.Bitmap {
	if len(raw) == 0 {
		return nil
	}
	bmp, err := ui.DecodeBitmapScaled(raw, chatui.AttachmentThumbMaxSidePX)
	if err != nil || bmp == nil {
		return nil
	}
	bmp.ReleasePixels()
	return bmp
}

const maxCachedAttachmentThumbs = 64

type cachedThumbEntry struct {
	size    int64
	mtime   int64
	bmp     *ui.Bitmap
	usedSeq uint64
}

var attachmentThumbCache = struct {
	mu      sync.Mutex
	seq     uint64
	entries map[string]*cachedThumbEntry
}{
	entries: make(map[string]*cachedThumbEntry),
}

func decodeImageAttachmentThumb(path string) *ui.Bitmap {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxThumbDecodeBytes {
		return nil
	}
	sz := info.Size()
	mt := info.ModTime().UTC().UnixNano()
	attachmentThumbCache.mu.Lock()
	if ent, ok := attachmentThumbCache.entries[path]; ok && ent.size == sz && ent.mtime == mt {
		attachmentThumbCache.seq++
		ent.usedSeq = attachmentThumbCache.seq
		bmp := ent.bmp
		attachmentThumbCache.mu.Unlock()
		return bmp
	}
	attachmentThumbCache.mu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	bmp := decodeImageBytesThumb(raw)
	if bmp == nil {
		return nil
	}

	attachmentThumbCache.mu.Lock()
	if len(attachmentThumbCache.entries) >= maxCachedAttachmentThumbs {
		var oldestKey string
		var oldestSeq uint64
		for k, v := range attachmentThumbCache.entries {
			if oldestKey == "" || v.usedSeq < oldestSeq {
				oldestKey = k
				oldestSeq = v.usedSeq
			}
		}
		if oldestKey != "" {
			delete(attachmentThumbCache.entries, oldestKey)
		}
	}
	attachmentThumbCache.seq++
	attachmentThumbCache.entries[path] = &cachedThumbEntry{
		size:    sz,
		mtime:   mt,
		bmp:     bmp,
		usedSeq: attachmentThumbCache.seq,
	}
	attachmentThumbCache.mu.Unlock()
	return bmp
}

func buildFileAttachments(sess *chatui.SessionState, paths []string) []chatui.Attachment {
	if sess == nil || len(paths) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(paths))
	out := make([]chatui.Attachment, 0, len(paths))
	for _, p := range paths {
		clean := strings.TrimSpace(p)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		mime := imageMIMETypeForPath(clean)
		var size int64
		if info, err := os.Stat(clean); err == nil && !info.IsDir() {
			size = info.Size()
		}
		var thumb *ui.Bitmap
		if strings.HasPrefix(mime, "image/") {
			thumb = decodeImageAttachmentThumb(clean)
		}
		out = append(out, chatui.Attachment{
			ID:        sess.NextAttachmentID("file"),
			Name:      baseNameOrFallback(clean, clean),
			Path:      clean,
			MimeType:  mime,
			SizeBytes: size,
			Thumb:     thumb,
		})
	}
	return out
}

func attachChatFiles(sess *chatui.SessionState, paths []string) {
	for _, att := range buildFileAttachments(sess, paths) {
		sess.AddAttachment(att)
	}
}

func (sh *Shell) chatAttachmentsTempDir() string {
	if d := resolveDataDir(sh.cfg.DataDir); d != "" {
		return filepath.Join(d, "attachments-tmp")
	}
	return filepath.Join(os.TempDir(), "neowarp-attachments")
}

var (
	sweptAttachmentTmpMu   sync.Mutex
	sweptAttachmentTmpDirs = make(map[string]bool)
)

func (sh *Shell) isTempAttachmentPath(path string) bool {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return false
	}
	tmpDir := filepath.Clean(sh.chatAttachmentsTempDir())
	absTmp, err1 := filepath.Abs(tmpDir)
	absPath, err2 := filepath.Abs(clean)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absTmp, absPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !strings.ContainsRune(rel, filepath.Separator)
}

func (sh *Shell) cleanupTempAttachmentPath(path string) {
	if !sh.isTempAttachmentPath(path) {
		return
	}
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	_ = os.Remove(path)
}

func (sh *Shell) sweepStaleAttachmentTempFilesAsync() {
	if sh == nil {
		return
	}
	dir := filepath.Clean(sh.chatAttachmentsTempDir())
	sweptAttachmentTmpMu.Lock()
	if sweptAttachmentTmpDirs[dir] {
		sweptAttachmentTmpMu.Unlock()
		return
	}
	sweptAttachmentTmpDirs[dir] = true
	sweptAttachmentTmpMu.Unlock()
	go sweepStaleAttachmentTempDir(dir, staleAttachmentTmpMaxAge)
}

func sweepStaleAttachmentTempDir(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, ent := range entries {
		if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, infoErr := ent.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, ent.Name()))
		}
	}
}

func (sh *Shell) attachChatImageBytes(sess *chatui.SessionState, name, mime string, raw []byte) {
	if sess == nil || len(raw) == 0 {
		return
	}
	sh.sweepStaleAttachmentTempFilesAsync()
	cleanName := baseNameOrFallback(name, fmt.Sprintf("pasted-%d.png", time.Now().UnixNano()))
	if filepath.Ext(cleanName) == "" {
		cleanName += ".png"
	}
	cleanMime := strings.TrimSpace(mime)
	if cleanMime == "" {
		cleanMime = firstNonEmptyString(imageMIMETypeForPath(cleanName), "image/png")
	}
	dir := sh.chatAttachmentsTempDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		sh.setChatNotice(sess, sh.T(i18n.KeyShellAttachmentUploadFailed)+err.Error())
		return
	}
	dst := uniqueDownloadPath(dir, cleanName)
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		sh.setChatNotice(sess, sh.T(i18n.KeyShellAttachmentUploadFailed)+err.Error())
		return
	}

	cur := slices.Clone(sess.Attachments.Peek())
	for i := len(cur) - 1; i >= 0; i-- {
		if cur[i].Path == "" && (cur[i].Name == name || cur[i].Name == cleanName) {
			cur[i].Path = dst
			if cur[i].MimeType == "" {
				cur[i].MimeType = cleanMime
			}
			if cur[i].SizeBytes == 0 {
				cur[i].SizeBytes = int64(len(raw))
			}
			if cur[i].Thumb == nil {
				cur[i].Thumb = decodeImageBytesThumb(raw)
			}
			sess.Attachments.Set(cur)
			return
		}
	}
	sess.AddAttachment(chatui.Attachment{
		ID:        sess.NextAttachmentID("img"),
		Name:      cleanName,
		Path:      dst,
		MimeType:  cleanMime,
		SizeBytes: int64(len(raw)),
		Thumb:     decodeImageBytesThumb(raw),
	})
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
	defaultDir := sh.chatSessionWorkspaceDir(sess)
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
		atts := buildFileAttachments(sess, paths)
		sh.postChatUI(sess, func() {
			for _, att := range atts {
				sess.AddAttachment(att)
			}
		})
	}()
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
	var srcEntry chatTabEntry
	if sh.chatTabs != nil {
		for _, entry := range sh.chatTabs.Peek() {
			if entry.SessionID == src.SessionID {
				srcTabID = entry.ID
				srcEntry = entry
				break
			}
		}
	}

	srcAgent := chatui.CanonicalAgentID(src.AgentID.Peek())
	srcModel := strings.TrimSpace(src.ModelID.Peek())
	srcModelLabel := strings.TrimSpace(src.ModelLabel.Peek())
	srcEffort := strings.TrimSpace(src.Effort.Peek())
	srcFast := src.FastMode.Peek()
	srcPerm := src.PermissionMode.Peek()
	srcPlan := src.PlanMode.Peek()
	forkOpts := chatOpenOptions{
		AgentID:    srcAgent,
		ModelID:    srcModel,
		ModelLabel: srcModelLabel,
		Effort:     srcEffort,
		FastMode:   &srcFast,
		PermMode:   string(srcPerm),
		PlanMode:   &srcPlan,
	}

	var newTabID string
	var botFork *botForkTarget
	if botID, srcChatID, isBot := sh.botForSessionID(src.SessionID); isBot {
		botForkTitle := forkTitle
		if strings.EqualFold(srcChatID, "default") {
			botForkTitle = botsui.FormatBotSessionTitle(sh.Tokens(), "Main chat") + forkSuffix
		} else if bot, _ := sh.lookupBotChatNode(botID, ""); bot != nil && strings.TrimSpace(bot.Name) != "" {
			botForkTitle = strings.TrimPrefix(botForkTitle, strings.TrimSpace(bot.Name)+" · ")
		}
		newChatID := newDesktopChatSessionID("fork")
		newTabID = sh.openBotChatTab(botID, newChatID, botForkTitle, true, false)
		if newTabID != "" {
			botFork = &botForkTarget{
				botID:        botID,
				chatID:       newChatID,
				title:        botForkTitle,
				workspaceDir: sh.activeWorkspaceRoot(),
			}
		}
	} else {
		binding, hasBinding := sh.chatSessionBinding(src.SessionID)
		if !hasBinding && (srcEntry.WorkspaceID != "" || srcEntry.ProjectID != "" || srcEntry.EnvID != "" || srcEntry.WorkspaceDir != "") {
			binding = tabWorkspaceBinding{
				ProjectID:    srcEntry.ProjectID,
				WorkspaceID:  srcEntry.WorkspaceID,
				EnvID:        srcEntry.EnvID,
				WorkspaceDir: srcEntry.WorkspaceDir,
			}
			hasBinding = true
		}
		if hasBinding && (binding.WorkspaceID != "" || binding.ProjectID != "") {
			proj, ws, env := sh.resolveBindingTarget(binding)
			newTabID = sh.openBoundChatTabWithOptions(newDesktopChatSessionID("chat"), forkTitle, proj, ws, env, forkOpts, false)
		} else {
			if hasBinding && (binding.EnvID != "" || binding.WorkspaceDir != "") {
				cp := binding
				forkOpts.Binding = &cp
			}
			newTabID = sh.openChatTabWithOptions(forkTitle, forkOpts)
		}
	}
	if newTabID == "" {
		return
	}
	dst := sh.ChatSessionForTab(newTabID)
	if dst == nil {
		return
	}
	dst.IsBotSession = src.IsBotSession
	if botFork != nil {
		dst.AgentID.Set(srcAgent)
		dst.AgentLabel.Set(src.AgentLabel.Peek())
		dst.ModelID.Set(srcModel)
		dst.ModelLabel.Set(firstNonEmptyString(srcModelLabel, srcModel))
		dst.Effort.Set(srcEffort)
		dst.FastMode.Set(srcFast)
		dst.PermissionMode.Set(normalizeChatPermissionMode(sh.effectiveChatAgent(dst), srcPerm))
		dst.PlanMode.Set(srcPlan && chatAgentSupportsPlanMode(sh.effectiveChatAgent(dst)))
	}
	sh.bumpChatLocalOptGen(dst, "agent", "model", "effort", "fast", "perm", "plan_mode")

	for _, row := range src.Rows.Peek() {
		if row == nil {
			continue
		}
		cloned := chatui.NewMessageRow(row.ID, row.TurnID, row.Role, row.Text.Peek(), false)
		cloned.AgentLabel = row.AgentLabel
		cloned.CreatedAt = row.CreatedAt
		cloned.DurationMs = row.DurationMs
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
		clonedTools := slices.Clone(row.Tools.Peek())
		for i := range clonedTools {
			if clonedTools[i].Status == chatui.ToolStatusRunning {
				clonedTools[i].Status = chatui.ToolStatusDone
			}
		}
		cloned.SetTools(clonedTools)
		cloned.Metadata.Set(row.Metadata.Peek())
		if dst.EnableOpenUI && row.OpenUISource != nil {
			cloned.OpenUISource.Set(row.OpenUISource.Peek())
		}
		cloned.MarkDone()
		if row.TurnID != "" && src.SettledTurns.PeekHas(row.TurnID) {
			dst.SettledTurns.Add(row.TurnID)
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

	sh.forkChatSessionDaemonAsync(
		src.SessionID,
		dst,
		strings.TrimSpace(rowID),
		strings.TrimSpace(dst.Title.Peek()),
		strings.TrimSpace(dst.ModelID.Peek()),
		strings.TrimSpace(dst.Effort.Peek()),
		dst.FastMode.Peek(),
		string(dst.PermissionMode.Peek()),
		dst.PlanMode.Peek(),
		botFork,
	)
}

type botForkTarget struct {
	botID        string
	chatID       string
	title        string
	workspaceDir string
}

func (sh *Shell) forkChatSessionDaemonAsync(
	srcSessionID string,
	dst *chatui.SessionState,
	throughItemID, title, model, effort string,
	fast bool,
	permMode string,
	planMode bool,
	botFork *botForkTarget,
) {
	if dst == nil || sh.wb == nil || sh.wb.ade == nil ||
		(sh.wb.ade.DaemonClientForSession(srcSessionID) == nil && !sh.wb.ade.DaemonConnected()) {
		return
	}
	done := beginChatForkSync(dst.SessionID)
	go func() {
		defer done()
		client := sh.wb.ade.DaemonClientForSession(srcSessionID)
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		forkParams := map[string]any{
			"source_session_id": srcSessionID,
			"new_session_id":    dst.SessionID,
			"through_item_id":   throughItemID,
		}
		err := client.Call(ctx, rpcv1.MethodChatSessionFork, forkParams, nil)
		if err != nil {
			primary := sh.wb.ade.DaemonClient()
			if primary != nil && primary != client && !primary.Closed() {
				if fallbackErr := primary.Call(ctx, rpcv1.MethodChatSessionFork, forkParams, nil); fallbackErr == nil {
					client = primary
					err = nil
				}
			}
		}
		forkCreated := err == nil
		if err != nil {
			var rpcErr *rpcv1.Error
			if !errors.As(err, &rpcErr) || (rpcErr.Code != rpcv1.CodeNotFound && rpcErr.Code != rpcv1.CodeMethodNotFound) {
				sh.setChatNotice(dst, sh.T(i18n.KeyShellCreateChatSessionFailed)+err.Error())
				return
			}
		}
		if botFork != nil {
			sh.registerForkedBotSession(ctx, client, botFork.botID, botFork.chatID, botFork.title, botFork.workspaceDir)
		}
		if !forkCreated {
			return
		}
		_, _ = callChatSubscribeRPC(ctx, client, dst.SessionID, false, false)
		updateParams := map[string]any{
			"session_id":      dst.SessionID,
			"model":           model,
			"effort":          effort,
			"fast":            fast,
			"permission_mode": permMode,
			"plan_mode":       planMode,
		}
		if title != "" {
			updateParams["title"] = title
		}
		_ = client.Call(ctx, rpcv1.MethodChatSessionUpdate, updateParams, nil)
		if binding, ok := sh.chatSessionBinding(dst.SessionID); ok && binding.WorkspaceID != "" {
			sh.scheduleProjectsCatalogRefresh()
		}
	}()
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
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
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
		sh.wb.ade.clearDrainingPendingPrompt(sess.SessionID, promptID)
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
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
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
			sh.setChatNotice(sess, sh.T(i18n.KeyShellRewindFailed)+err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			sess.RemoveRowsAfter(messageID, true)
			if sess.Busy != nil {
				sess.Busy.Set(false)
			}
			if sess.ActivityLine != nil {
				sess.ActivityLine.Set("")
			}
			if sess.ActivePrompt != nil {
				sess.ActivePrompt.Set(nil)
			}
			if sess.ContextUsage != nil {
				sess.ContextUsage.Set(nil)
			}
			if sess.QueuePause != nil {
				sess.QueuePause.Set(chatui.QueuePauseState{})
			}
			sh.syncOpenChatsToSidebar()
		})
	}()
}

func (sh *Shell) renderChatTabPane(tokens kit.Tokens, tabID string) {
	sess := sh.ChatSessionForTab(tabID)
	if sess == nil {
		return
	}
	sh.scheduleFlushPendingChatUI(sess)
	splitActive := ui.NewMemo(func() bool {
		return sh.mode != nil && sh.mode.Get() == ModeSplit &&
			sh.inspector != nil && sh.inspector.Get() == PaneChat
	})
	chatui.ChatView(chatui.ChatViewProps{
		Tokens:              tokens,
		State:               sess,
		Actions:             sh.chatActionsFor(sess, ""),
		SplitRightActive:    splitActive,
		MatchEffortShortcut: sh.matchChatEffortKeyEvent,
	})
}

func (sh *Shell) renderSplitChatPane(tokens kit.Tokens) {
	sess := sh.SplitChatSession()
	if sess == nil {
		return
	}
	sh.scheduleFlushPendingChatUI(sess)
	chatui.ChatView(chatui.ChatViewProps{
		Tokens:              tokens,
		State:               sess,
		Actions:             sh.chatActionsFor(sess, ""),
		OnClose:             sh.CloseSplitChat,
		MatchEffortShortcut: sh.matchChatEffortKeyEvent,
	})
}
