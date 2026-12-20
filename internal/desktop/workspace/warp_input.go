package workspace

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

const (
	warpChipMaxRunes         = 40
	warpMaxHistory           = kit.InputHistoryMaxItems
	warpMaxHistoryBytes      = kit.InputHistoryMaxBytes
	warpMaxHistoryEntryBytes = kit.InputHistoryMaxEntryBytes
	warpChunkedSendThreshold = 256 << 10
	warpMaxVisibleLines      = 8
	warpLongRunningDelay     = 180 * time.Millisecond
	warpNativeCompTimeout    = 450 * time.Millisecond
	warpInputChipGap         = 6
	warpInputChipPadV        = 5
	warpInputChipPadH        = 10
	warpInputChipIconGap     = 5
	warpInputDockPadTop      = 8
	warpInputDockPadSide     = 12
	warpInputDockPadBot      = 10
	warpMenuPopoverWidth     = 208
)

// PaneGitInfo holds compact Git repository summary metadata shown in a pane's
// Warp bottom prompt chips ([branch] and [files • +add -del]).
type PaneGitInfo struct {
	Branch  string
	Files   int
	Added   int
	Deleted int
}

// PaneEnvInfo holds live shell runtime context parsed from OSC 1337;NeoWarpEnv
// for Warp bottom prompt chips (conda/venv, Node version, home compaction, git).
type PaneEnvInfo struct {
	Home        string
	PythonEnv   string
	NodeVersion string
	GitBranch   string
}

type queuedWarpSend struct {
	payload         []byte
	clearScrollback bool
}

type paneInputState struct {
	paneID string

	mu           sync.Mutex
	history      []string
	histHead     int
	histCount    int
	histBytes    int
	histIdx      int
	savedDraft   string
	hideTimer    *time.Timer
	sendCancel   context.CancelFunc
	sendSeq      uint64
	sendActive   bool
	pendingSends []queuedWarpSend
	closed       bool

	ed                  *editor.State
	linesSig            *ui.Signal[int]
	menuOpen            *ui.Signal[bool]
	longRunning         *ui.Signal[bool]
	altScreen           *ui.Signal[bool]
	gitInfo             *ui.Signal[PaneGitInfo]
	envInfo             *ui.Signal[PaneEnvInfo]
	cwdSig              *ui.Signal[string]
	compOpen            *ui.Signal[bool]
	compItems           *ui.Signal[[]WarpCompletionItem]
	compSelected        *ui.Signal[int]
	compSourceSig       *ui.Signal[string]
	condaMenuOpen       *ui.Signal[bool]
	nodeMenuOpen        *ui.Signal[bool]
	condaHasAvail       *ui.Signal[bool]
	nodeHasAvail        *ui.Signal[bool]
	condaChoices        *ui.Signal[[]string]
	nodeChoices         *ui.Signal[nodeEnvCatalog]
	envScanBusy         bool
	envScanSeeded       bool
	compTokStart        int
	compTokEnd          int
	compQuote           string
	compNativeActive    bool
	compNativeAll       []WarpCompletionItem
	compReqSeq          uint64
	compPendingID       uint64
	compPendingExplicit bool
	compPendingInput    string
	compPendingCaret    int
	compPendingShell    string
	compTimer           *time.Timer
	ghostFull           string

	focusInput func()
	focusTerm  func()
}

func (w *Workspace) inputStateFor(paneID string) *paneInputState {
	w.inputMu.Lock()
	defer w.inputMu.Unlock()
	if st, ok := w.paneInputs[paneID]; ok {
		return st
	}
	pal := w.Palette()
	ed := w.newPaneInputEditor(paneID, pal)
	st := &paneInputState{
		paneID:        paneID,
		histIdx:       -1,
		ed:            ed,
		linesSig:      ui.NewSignal(1),
		menuOpen:      ui.NewSignal(false),
		longRunning:   ui.NewSignal(false),
		altScreen:     ui.NewSignal(false),
		gitInfo:       ui.NewSignal(PaneGitInfo{}),
		envInfo:       ui.NewSignal(extractPaneEnvInfo(w.mgr.PaneLiveEnv(paneID))),
		cwdSig:        ui.NewSignal(w.livePaneCWD(paneID)),
		compOpen:      ui.NewSignal(false),
		compItems:     ui.NewSignalFunc[[]WarpCompletionItem](nil, nil),
		compSelected:  ui.NewSignal(0),
		compSourceSig: ui.NewSignal(""),
		condaMenuOpen: ui.NewSignal(false),
		nodeMenuOpen:  ui.NewSignal(false),
		condaHasAvail: ui.NewSignal(false),
		nodeHasAvail:  ui.NewSignal(false),
		condaChoices:  ui.NewSignalFunc[[]string](nil, nil),
		nodeChoices:   ui.NewSignalFunc(nodeEnvCatalog{}, nil),
	}
	st.ed.OnInput = func(ev editor.InputEvent) bool {
		return w.handlePaneInputEvent(st, ev)
	}
	w.paneInputs[paneID] = st
	return st
}

func buildWarpInputEditorTheme(pal theme.DerivedPalette) *editor.Theme {
	uiTh := BuildWorkspaceUITheme(pal)
	edTh := theme.ToEditorTheme(pal, uiTh)
	edTh.Background = ToStyleColor(pal.Raw.Background)
	edTh.ActiveLine = s.Transparent
	if pal.Raw.IsLight {
		edTh.Cursor = kit.AccentFill(pal)
	}
	applyWarpCommandSyntaxTheme(edTh, pal)
	return edTh
}

func (w *Workspace) newPaneInputEditor(paneID string, pal theme.DerivedPalette) *editor.State {
	edTh := buildWarpInputEditorTheme(pal)

	f := w.terminalFontSpec()
	buf := editor.NewBuffer("")
	buf.SetLanguage(warpCommandLanguage())
	return &editor.State{
		Buffer:          buf,
		Theme:           edTh,
		Font:            editor.Font{Family: f.Family, Size: f.Size, Weight: f.Weight},
		LineHeight:      f.LineHeight,
		SoftWrap:        true,
		LineNumbers:     editor.LineNumbersOff,
		NoFolding:       true,
		NoIndentGuides:  true,
		NoScrollPastEnd: true,
		NoActiveLine:    true,
		Label:           "Command input " + paneID,
	}
}

func (w *Workspace) terminalFontSpec() config.FontSpec {
	w.mu.RLock()
	tf := w.termFont
	w.mu.RUnlock()
	fam := strings.TrimSpace(tf.Family)
	if fam == "" {
		fam = config.DefaultTerminalFontFamily
	}
	sz := tf.Size
	if sz <= 0 {
		if runtime.GOOS == "windows" {
			sz = config.DefaultTerminalFontSizeWindows
		} else {
			sz = config.DefaultTerminalFontSizeUnix
		}
	}
	lh := tf.LineHeight
	if lh <= 0 {
		lh = config.DefaultTerminalLineHeight
	}
	return config.FontSpec{
		Family:     fam,
		Size:       sz,
		Weight:     config.DefaultFontWeight,
		LineHeight: lh,
	}
}

func (w *Workspace) uiFontSpec() config.FontSpec {
	w.mu.RLock()
	uf := w.uiFont
	w.mu.RUnlock()
	if uf.Size <= 0 {
		uf.Size = config.DefaultUIFontSize
	}
	if uf.Weight <= 0 {
		uf.Weight = config.DefaultFontWeight
	}
	return uf
}

func (w *Workspace) prunePaneInputs(keep map[string]struct{}) {
	var stale []*paneInputState
	w.inputMu.Lock()
	for id, st := range w.paneInputs {
		if _, ok := keep[id]; !ok {
			stale = append(stale, st)
			delete(w.paneInputs, id)
		}
	}
	w.inputMu.Unlock()
	for _, st := range stale {
		st.dispose()
	}
}

func (st *paneInputState) stopHideTimerLocked() {
	if st.hideTimer != nil {
		st.hideTimer.Stop()
		st.hideTimer = nil
	}
}

func (st *paneInputState) resetPendingSendLocked() (context.CancelFunc, bool) {
	active := st.sendActive || len(st.pendingSends) > 0 || st.sendCancel != nil
	cancel := st.sendCancel
	st.sendSeq++
	st.sendCancel = nil
	st.sendActive = false
	st.pendingSends = nil
	return cancel, active
}

func (st *paneInputState) finishSendLocked(seq uint64) {
	if st.sendSeq == seq {
		st.sendActive = false
		st.sendCancel = nil
		st.pendingSends = nil
	}
}

func (st *paneInputState) clearInput() {
	st.closeCompletions()
	st.clearGhost()
	st.setEditorText("")
	st.resetHistoryCursor()
}

func (st *paneInputState) cancelPendingCompLocked() {
	if st.compTimer != nil {
		st.compTimer.Stop()
		st.compTimer = nil
	}
	st.compPendingID = 0
	st.compPendingInput = ""
	st.compPendingCaret = 0
	st.compPendingShell = ""
}

func (st *paneInputState) closeCompletions() {
	st.mu.Lock()
	st.compReqSeq++
	st.cancelPendingCompLocked()
	st.mu.Unlock()
	if st.compOpen != nil && st.compOpen.Peek() {
		st.compOpen.Set(false)
	}
	if st.compSelected != nil && st.compSelected.Peek() != 0 {
		st.compSelected.Set(0)
	}
	if st.compItems != nil {
		st.compItems.Set(nil)
	}
	if st.compSourceSig != nil && st.compSourceSig.Peek() != "" {
		st.compSourceSig.Set("")
	}
	st.compTokStart = 0
	st.compTokEnd = 0
	st.compQuote = ""
	st.compNativeActive = false
	st.compNativeAll = nil
}

func (st *paneInputState) clearGhost() {
	if st.ghostFull == "" {
		return
	}
	st.ghostFull = ""
	if st.ed != nil {
		st.ed.SetSuggestion(0, "")
	}
}

func (st *paneInputState) resetHistoryCursor() {
	st.mu.Lock()
	st.histIdx = -1
	st.savedDraft = ""
	st.mu.Unlock()
}

func (st *paneInputState) dispose() {
	st.mu.Lock()
	st.closed = true
	st.stopHideTimerLocked()
	st.cancelPendingCompLocked()
	cancel, _ := st.resetPendingSendLocked()
	st.history = nil
	st.histHead = 0
	st.histCount = 0
	st.histBytes = 0
	st.histIdx = -1
	st.savedDraft = ""
	st.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (st *paneInputState) cancelPendingSend() bool {
	st.mu.Lock()
	cancel, active := st.resetPendingSendLocked()
	st.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return active
}

func (st *paneInputState) stopHideTimer() {
	st.mu.Lock()
	st.stopHideTimerLocked()
	st.mu.Unlock()
}

func (st *paneInputState) historyAtLocked(i int) string {
	return st.history[(st.histHead+i)%warpMaxHistory]
}

func (st *paneInputState) evictOldestHistoryLocked() {
	if st.histCount == 0 {
		return
	}
	st.histBytes -= len(st.history[st.histHead])
	st.history[st.histHead] = ""
	st.histHead = (st.histHead + 1) % warpMaxHistory
	st.histCount--
}

func (st *paneInputState) recordHistory(cmd string) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.histIdx = -1
	st.savedDraft = ""
	if len(trimmed) > warpMaxHistoryEntryBytes {
		return
	}
	if st.histCount > 0 && st.historyAtLocked(st.histCount-1) == trimmed {
		return
	}
	if len(st.history) == 0 {
		st.history = make([]string, warpMaxHistory)
	}
	if st.histCount == warpMaxHistory {
		st.evictOldestHistoryLocked()
	}
	for st.histCount > 0 && st.histBytes+len(trimmed) > warpMaxHistoryBytes {
		st.evictOldestHistoryLocked()
	}
	slot := (st.histHead + st.histCount) % warpMaxHistory
	st.history[slot] = trimmed
	st.histCount++
	st.histBytes += len(trimmed)
}

func (st *paneInputState) historySnapshot() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.histCount == 0 {
		return nil
	}
	out := make([]string, st.histCount)
	for i := range st.histCount {
		out[i] = st.historyAtLocked(i)
	}
	return out
}

func (st *paneInputState) navigateHistory(delta int) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.histCount == 0 || st.ed == nil || st.ed.Buffer == nil {
		return false
	}
	if delta < 0 {
		if st.histIdx == -1 {
			st.savedDraft = st.ed.Buffer.String()
			st.histIdx = st.histCount - 1
		} else if st.histIdx > 0 {
			st.histIdx--
		} else {
			return true
		}
		st.setEditorText(st.historyAtLocked(st.histIdx))
		return true
	}
	if delta > 0 {
		if st.histIdx == -1 {
			return false
		}
		if st.histIdx+1 < st.histCount {
			st.histIdx++
			st.setEditorText(st.historyAtLocked(st.histIdx))
		} else {
			st.histIdx = -1
			st.setEditorText(st.savedDraft)
			st.savedDraft = ""
		}
		return true
	}
	return false
}

func (st *paneInputState) setEditorText(text string) {
	if st.ed == nil || st.ed.Buffer == nil {
		return
	}
	st.ed.Buffer.Reset(text)
	endOff := st.ed.Buffer.Len()
	st.ed.Select(endOff, endOff)
	st.syncLineCount()
}

func (st *paneInputState) syncLineCount() {
	if st.ed == nil || st.ed.Buffer == nil || st.linesSig == nil {
		return
	}
	lines := st.ed.Buffer.LineCount()
	if lines < 1 {
		lines = 1
	}
	if lines > warpMaxVisibleLines {
		lines = warpMaxVisibleLines
	}
	if st.linesSig.Peek() != lines {
		st.linesSig.Set(lines)
	}
}

// EncodeWarpPowerShellCommand frames branch metadata and command text in pure
// printable ASCII Base64 so ConPTY delivers exact UTF-8 and multi-line commands
// to pwsh.ps1 without echo corruption.
func EncodeWarpPowerShellCommand(branch, cmd string) []byte {
	b64Branch := base64.StdEncoding.EncodeToString([]byte(strings.TrimSpace(branch)))
	b64Cmd := base64.StdEncoding.EncodeToString([]byte(cmd))
	return []byte("NW_V1:" + b64Branch + ":" + b64Cmd + "\r")
}

// EncodeWarpCompletionRequest frames a native shell completion query in pure
// printable ASCII Base64 so live Zsh/PowerShell sessions evaluate completions
// in-band without echoing to the terminal grid.
func EncodeWarpCompletionRequest(reqID uint64, lineBeforeCaret string) []byte {
	b64Line := base64.StdEncoding.EncodeToString([]byte(lineBeforeCaret))
	return []byte(fmt.Sprintf("NW_COMP:%d:%s\r", reqID, b64Line))
}

// SubmitCommand executes cmd inside paneID, recording history and honoring Warp
// mode's echo-free PowerShell framing when active.
func (w *Workspace) SubmitCommand(paneID, cmd string) bool {
	sess := w.SessionForPane(paneID)
	if sess == nil || sess.Closed() || sess.Terminal() == nil {
		return false
	}
	st := w.inputStateFor(paneID)
	term := sess.Terminal()
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return false
	}
	st.mu.Unlock()

	liveEnv := w.mgr.PaneLiveEnv(paneID)
	shellName := strings.TrimSpace(liveEnv["NEOWARP_SHELL"])
	branch := strings.TrimSpace(st.gitInfo.Peek().Branch)
	if branch == "" {
		branch = strings.TrimSpace(st.envInfo.Peek().GitBranch)
	}
	spec := sess.Spec()
	ps, hasPS := w.mgr.PanePrompt(paneID)
	supportsFrame := shellName == "pwsh" || shellName == "zsh" ||
		(shellName == "" && spec.Shell == terminal.ShellPwsh)
	useWarpFrame := w.InputMode() == config.InputModeWarp &&
		spec.ShellIntegration &&
		supportsFrame &&
		hasPS && ps.PromptCount > 0

	low := strings.ToLower(trimmed)
	isClear := low == "cls" || low == "clear" || low == "clear-host"

	var payload []byte
	if useWarpFrame {
		payload = EncodeWarpPowerShellCommand(branch, cmd)
	} else {
		payload = []byte(cmd + "\r")
	}
	st.mu.Lock()
	if st.closed || sess.Closed() {
		st.mu.Unlock()
		return false
	}
	if len(payload) <= warpChunkedSendThreshold && !st.sendActive && !term.HasPendingInput() {
		st.mu.Unlock()
		beforeDrop := term.Diagnostics().InputDroppedBytes
		term.Send(payload)
		if sess.Closed() || term.Diagnostics().InputDroppedBytes > beforeDrop {
			return false
		}
		if isClear {
			term.ClearScrollback()
		}
	} else {
		st.pendingSends = append(st.pendingSends, queuedWarpSend{
			payload:         payload,
			clearScrollback: isClear,
		})
		if !st.sendActive {
			sendCtx, cancel := context.WithCancel(context.Background())
			st.sendSeq++
			seq := st.sendSeq
			st.sendCancel = cancel
			st.sendActive = true
			st.mu.Unlock()
			go func() {
				defer cancel()
				for {
					st.mu.Lock()
					if st.closed || st.sendSeq != seq || len(st.pendingSends) == 0 {
						st.finishSendLocked(seq)
						st.mu.Unlock()
						return
					}
					next := st.pendingSends[0]
					st.pendingSends[0] = queuedWarpSend{}
					st.pendingSends = st.pendingSends[1:]
					if len(st.pendingSends) == 0 {
						st.pendingSends = nil
					}
					st.mu.Unlock()
					if err := term.SendContext(sendCtx, next.payload); err != nil {
						st.mu.Lock()
						st.finishSendLocked(seq)
						st.mu.Unlock()
						return
					}
					if next.clearScrollback {
						term.ClearScrollback()
					}
				}
			}()
		} else {
			st.mu.Unlock()
		}
	}
	st.recordHistory(cmd)
	if w.cfg.OnCommandSubmitted != nil {
		w.cfg.OnCommandSubmitted(paneID, cmd, w.livePaneCWD(paneID))
	}
	w.armLongRunningTimer(paneID, st)
	return true
}

func (w *Workspace) armLongRunningTimer(paneID string, st *paneInputState) {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return
	}
	st.stopHideTimerLocked()
	st.hideTimer = time.AfterFunc(warpLongRunningDelay, func() {
		ps, ok := w.mgr.PanePrompt(paneID)
		if !ok || ps.Phase != session.PromptPhaseRunning {
			return
		}
		w.postUI(func() {
			st.mu.Lock()
			closed := st.closed
			st.mu.Unlock()
			if closed {
				return
			}
			psNow, okNow := w.mgr.PanePrompt(paneID)
			if !okNow || psNow.Phase != session.PromptPhaseRunning {
				return
			}
			if !st.longRunning.Peek() {
				st.longRunning.Set(true)
			}
			if w.activePaneID() == paneID {
				w.focusMountedPane(paneID)
			}
		})
	})
	st.mu.Unlock()
}

func (w *Workspace) setPaneAltScreen(paneID string, st *paneInputState, alt bool) {
	if st.altScreen.Peek() == alt {
		return
	}
	st.altScreen.Set(alt)
	if w.activePaneID() == paneID {
		w.focusMountedPane(paneID)
	}
}

func (w *Workspace) syncPaneRuntimeStates() {
	tab, ok := w.mgr.Tab(w.mgr.ActiveTabID())
	if !ok || tab.Root == nil {
		return
	}
	visitLeaves(tab.Root, func(leaf *terminal.PaneNode) {
		paneID := leaf.ID
		st := w.inputStateFor(paneID)

		if cwd := w.livePaneCWD(paneID); cwd != "" && cwd != st.cwdSig.Peek() {
			st.cwdSig.Set(cwd)
		}
		if env := extractPaneEnvInfo(w.mgr.PaneLiveEnv(paneID)); env != st.envInfo.Peek() {
			st.envInfo.Set(env)
			if sess := w.SessionForPane(paneID); sess != nil {
				spec := sess.Spec()
				liveEnv := w.mgr.PaneLiveEnv(paneID)
				globalCompCache.getHistory(spec, env.Home, func() {
					w.postUI(func() { w.updateGhostSuggestion(st) })
				})
				globalCompCache.getPathCommands(spec, env.Home, liveEnv, nil)
			}
			w.refreshPaneEnvCatalogs(st)
		} else {
			st.mu.Lock()
			seeded := st.envScanSeeded
			st.mu.Unlock()
			if !seeded {
				w.refreshPaneEnvCatalogs(st)
			}
		}

		ps, hasPS := w.mgr.PanePrompt(paneID)
		if !hasPS {
			term := w.TerminalForPane(paneID)
			w.setPaneAltScreen(paneID, st, term != nil && term.AltScreen())
			return
		}
		switch ps.Phase {
		case session.PromptPhaseRunning:
			term := w.TerminalForPane(paneID)
			w.setPaneAltScreen(paneID, st, term != nil && term.AltScreen())
			st.mu.Lock()
			hasTimer := st.hideTimer != nil
			st.mu.Unlock()
			if !st.longRunning.Peek() && !hasTimer {
				w.armLongRunningTimer(paneID, st)
			}
		case session.PromptPhasePrompt, session.PromptPhaseInput, session.PromptPhaseFinished:
			st.stopHideTimer()
			if ps.Phase == session.PromptPhaseFinished && w.cfg.OnCommandFinished != nil {
				w.cfg.OnCommandFinished(paneID)
			}
			changed := false
			if st.altScreen.Peek() {
				st.altScreen.Set(false)
				changed = true
			}
			if st.longRunning.Peek() {
				st.longRunning.Set(false)
				changed = true
			}
			if changed && w.activePaneID() == paneID {
				w.focusMountedPane(paneID)
			}
		}
	})
}

func (w *Workspace) handlePaneInputEvent(st *paneInputState, ev editor.InputEvent) bool {
	if ev.Kind == editor.InputText {
		w.postUI(func() {
			st.syncLineCount()
			if st.compOpen != nil && st.compOpen.Peek() {
				w.refreshOpenCompletions(st)
			} else {
				w.updateGhostSuggestion(st)
			}
		})
		return false
	}
	if ev.Kind != editor.InputKeyDown {
		return false
	}

	if ev.Key == ui.KeySpace && ev.Mods == ui.Ctrl {
		w.triggerCompletions(st, true)
		return true
	}

	if w.cfg.OnKey != nil && (ev.Mods&(ui.Cmd|ui.Ctrl|ui.Alt)) != 0 {
		if w.cfg.OnKey(st.paneID, ev.Mods, ev.Key) {
			return true
		}
	}

	switch ev.Key {
	case ui.KeyEscape:
		if ev.Mods == 0 {
			if st.condaMenuOpen != nil && st.condaMenuOpen.Peek() {
				st.condaMenuOpen.Set(false)
				return true
			}
			if st.nodeMenuOpen != nil && st.nodeMenuOpen.Peek() {
				st.nodeMenuOpen.Set(false)
				return true
			}
			if st.compOpen != nil && st.compOpen.Peek() {
				st.closeCompletions()
				w.updateGhostSuggestion(st)
				return true
			}
			if st.ghostFull != "" {
				st.clearGhost()
				return true
			}
		}

	case ui.KeyEnter:
		if ev.Mods == 0 {
			if st.compOpen != nil && st.compOpen.Peek() {
				if w.acceptSelectedCompletion(st) {
					return true
				}
			}
			st.closeCompletions()
			st.clearGhost()
			cmd := st.ed.Buffer.String()
			if strings.TrimSpace(cmd) == "" {
				st.clearInput()
				return true
			}
			if w.SubmitCommand(st.paneID, cmd) {
				st.setEditorText("")
			}
			return true
		}
		if ev.Mods == ui.Shift || ev.Mods == ui.Alt {
			st.closeCompletions()
			st.clearGhost()
			st.ed.Insert("\n")
			st.syncLineCount()
			return true
		}

	case ui.KeyUp:
		if ev.Mods == 0 {
			if st.compOpen != nil && st.compOpen.Peek() {
				w.stepCompletionSelection(st, -1)
				return true
			}
			if st.ed.CursorPos().Line == 0 {
				st.clearGhost()
				return st.navigateHistory(-1)
			}
		}

	case ui.KeyDown:
		if ev.Mods == 0 {
			if st.compOpen != nil && st.compOpen.Peek() {
				w.stepCompletionSelection(st, 1)
				return true
			}
			if st.ed.CursorPos().Line >= st.ed.Buffer.LineCount()-1 {
				st.clearGhost()
				return st.navigateHistory(1)
			}
		}

	case ui.KeyRight:
		if ev.Mods == 0 && (st.compOpen == nil || !st.compOpen.Peek()) && st.ghostFull != "" {
			sel := st.ed.Selection()
			if sel.Anchor == sel.Head && sel.Head == st.ed.Buffer.Len() {
				full := st.ghostFull
				st.clearGhost()
				st.setEditorText(full)
				return true
			}
		}

	case ui.KeyTab:
		if ev.Mods == 0 {
			if st.compOpen != nil && st.compOpen.Peek() {
				w.acceptSelectedCompletion(st)
				return true
			}
			w.triggerCompletions(st, false)
			return true
		}

	case ui.KeyC:
		if ev.Mods == (ui.Ctrl | ui.Shift) {
			if sel := st.ed.SelectedText(); sel != "" {
				if w.cfg.OnCopyPath != nil {
					w.cfg.OnCopyPath(sel)
				} else if ctx := w.uiCtx.Live(); ctx != nil {
					ctx.Clipboard().SetText(sel)
				}
			}
			return true
		}
		if ev.Mods == ui.Ctrl {
			if st.ed.SelectedText() != "" {
				return false
			}
			st.closeCompletions()
			st.clearGhost()
			term := w.TerminalForPane(st.paneID)
			canceledSend := st.cancelPendingSend()
			ps, hasPS := w.mgr.PanePrompt(st.paneID)
			running := hasPS && ps.Phase == session.PromptPhaseRunning
			if !canceledSend && (term == nil || !term.HasPendingInput()) && !running && st.ed.Buffer.Len() > 0 {
				st.clearInput()
				return true
			}
			if term != nil {
				term.CancelInput()
				term.SendPriority([]byte{0x03})
			}
			return true
		}

	case ui.KeyL:
		if ev.Mods == ui.Ctrl {
			if term := w.TerminalForPane(st.paneID); term != nil {
				term.ClearScreen()
				term.ClearScrollback()
			}
			return true
		}

	case ui.KeyU:
		if ev.Mods == ui.Ctrl {
			st.clearInput()
			return true
		}

	case ui.KeyV:
		if ev.Mods == (ui.Ctrl | ui.Shift) {
			if ctx := w.uiCtx.Live(); ctx != nil {
				if txt := normalizePastedCommand(ctx.Clipboard().Text()); txt != "" {
					st.closeCompletions()
					st.ed.Insert(txt)
					st.syncLineCount()
					w.updateGhostSuggestion(st)
				}
			}
			return true
		}

	case ui.KeyBackspace, ui.KeyDelete:
		w.postUI(func() {
			st.syncLineCount()
			if st.compOpen != nil && st.compOpen.Peek() {
				w.refreshOpenCompletions(st)
			} else {
				w.updateGhostSuggestion(st)
			}
		})
	}
	return false
}

func (w *Workspace) paneSpecAndEnv(paneID string) (terminal.SessionLaunchSpec, PaneEnvInfo, map[string]string) {
	var spec terminal.SessionLaunchSpec
	if sess := w.SessionForPane(paneID); sess != nil {
		spec = sess.Spec()
	}
	liveEnv := w.mgr.PaneLiveEnv(paneID)
	env := extractPaneEnvInfo(liveEnv)
	return spec, env, liveEnv
}

func (w *Workspace) updateGhostSuggestion(st *paneInputState) {
	if st == nil || st.ed == nil || st.ed.Buffer == nil {
		return
	}
	if st.compOpen != nil && st.compOpen.Peek() {
		st.clearGhost()
		return
	}
	buf := st.ed.Buffer.String()
	sel := st.ed.Selection()
	if buf == "" || sel.Anchor != sel.Head || sel.Head != len(buf) || strings.ContainsAny(buf, "\r\n") {
		st.clearGhost()
		return
	}
	spec, env, _ := w.paneSpecAndEnv(st.paneID)
	persist := globalCompCache.getHistory(spec, env.Home, func() {
		w.postUI(func() { w.updateGhostSuggestion(st) })
	})
	match := findHistoryGhostSuggestion(buf, st.historySnapshot(), persist)
	if match == "" || len(match) <= len(buf) {
		st.clearGhost()
		return
	}
	st.ghostFull = match
	st.ed.SetSuggestion(len(buf), match[len(buf):])
}

func (w *Workspace) buildCompletionContext(st *paneInputState) warpCompletionContext {
	spec, env, liveEnv := w.paneSpecAndEnv(st.paneID)
	persist := globalCompCache.getHistory(spec, env.Home, nil)
	pathCmds := globalCompCache.getPathCommands(spec, env.Home, liveEnv, nil)
	sessHist := st.historySnapshot()
	combinedHist := make([]string, 0, len(sessHist)+len(persist))
	for i := len(sessHist) - 1; i >= 0; i-- {
		combinedHist = append(combinedHist, sessHist[i])
	}
	combinedHist = append(combinedHist, persist...)
	return warpCompletionContext{
		Input:   st.ed.Buffer.String(),
		Caret:   st.ed.Cursor(),
		CWD:     w.livePaneCWD(st.paneID),
		Spec:    spec,
		Env:     env,
		LiveEnv: liveEnv,
		History: combinedHist,
		PathCmd: pathCmds,
	}
}

func (w *Workspace) nativeCompletionShell(paneID string) (string, bool) {
	if w.InputMode() != config.InputModeWarp {
		return "", false
	}
	sess := w.SessionForPane(paneID)
	if sess == nil || sess.Closed() || sess.Terminal() == nil {
		return "", false
	}
	spec := sess.Spec()
	if !spec.ShellIntegration {
		return "", false
	}
	ps, hasPS := w.mgr.PanePrompt(paneID)
	if !hasPS || ps.PromptCount == 0 || ps.Phase == session.PromptPhaseRunning {
		return "", false
	}
	if sess.Terminal().HasPendingInput() {
		return "", false
	}
	liveEnv := w.mgr.PaneLiveEnv(paneID)
	shellName := strings.TrimSpace(liveEnv["NEOWARP_SHELL"])
	if shellName == "" && spec.Shell == terminal.ShellPwsh {
		shellName = "pwsh"
	}
	if shellName != "zsh" && shellName != "pwsh" {
		return "", false
	}
	return shellName, true
}

func (w *Workspace) triggerCompletions(st *paneInputState, explicit bool) {
	if st == nil || st.ed == nil || st.ed.Buffer == nil {
		return
	}
	input := st.ed.Buffer.String()
	caret := min(max(st.ed.Cursor(), 0), len(input))
	before := input[:caret]

	if shellName, ok := w.nativeCompletionShell(st.paneID); ok &&
		strings.TrimSpace(before) != "" &&
		!strings.ContainsAny(before, "\r\n") {
		sess := w.SessionForPane(st.paneID)
		if sess != nil && !sess.Closed() && sess.Terminal() != nil {
			st.mu.Lock()
			if st.closed {
				st.mu.Unlock()
				return
			}
			st.cancelPendingCompLocked()
			st.compReqSeq++
			reqID := st.compReqSeq
			st.compPendingID = reqID
			st.compPendingExplicit = explicit
			st.compPendingInput = input
			st.compPendingCaret = caret
			st.compPendingShell = shellName
			st.compTimer = time.AfterFunc(warpNativeCompTimeout, func() {
				w.postUI(func() {
					w.fallbackNativeCompletionTimeout(st, reqID)
				})
			})
			st.mu.Unlock()

			sess.Terminal().Send(EncodeWarpCompletionRequest(reqID, before))
			return
		}
	}

	res := computeWarpCompletions(w.buildCompletionContext(st))
	w.applyCompletionResult(st, res, explicit, "neowarp", false)
}

func (w *Workspace) fallbackNativeCompletionTimeout(st *paneInputState, reqID uint64) {
	if st == nil || st.ed == nil || st.ed.Buffer == nil {
		return
	}
	st.mu.Lock()
	if st.closed || st.compPendingID != reqID {
		st.mu.Unlock()
		return
	}
	explicit := st.compPendingExplicit
	wantInput := st.compPendingInput
	wantCaret := st.compPendingCaret
	st.cancelPendingCompLocked()
	st.mu.Unlock()

	if st.ed.Buffer.String() != wantInput || st.ed.Cursor() != wantCaret {
		return
	}
	res := computeWarpCompletions(w.buildCompletionContext(st))
	w.applyCompletionResult(st, res, explicit, "neowarp", false)
}

// HandleNativeCompletion delivers an OSC 1337;NeoWarpComp response from a live
// shell session. Non-empty native matches take precedence; an empty response
// automatically falls back to NeoWarp's built-in completion engine.
func (w *Workspace) HandleNativeCompletion(paneOrSessionID string, resp terminal.NativeCompletionResponse) {
	paneID := w.paneIDForSessionOrPane(paneOrSessionID)
	if paneID == "" || resp.RequestID == 0 {
		return
	}
	w.postUI(func() {
		w.inputMu.Lock()
		st, ok := w.paneInputs[paneID]
		w.inputMu.Unlock()
		if !ok || st == nil || st.ed == nil || st.ed.Buffer == nil {
			return
		}
		st.mu.Lock()
		if st.closed || st.compPendingID != resp.RequestID {
			st.mu.Unlock()
			return
		}
		explicit := st.compPendingExplicit
		wantInput := st.compPendingInput
		wantCaret := st.compPendingCaret
		shellName := st.compPendingShell
		st.cancelPendingCompLocked()
		st.mu.Unlock()

		if st.ed.Buffer.String() != wantInput || st.ed.Cursor() != wantCaret {
			return
		}
		nativeRes := convertNativeCompletionResponse(resp, wantInput, wantCaret)
		if len(nativeRes.Items) > 0 {
			w.applyCompletionResult(st, nativeRes, explicit, shellName, true)
			return
		}
		fallbackRes := computeWarpCompletions(w.buildCompletionContext(st))
		w.applyCompletionResult(st, fallbackRes, explicit, "neowarp", false)
	})
}

func (w *Workspace) applyCompletionResult(
	st *paneInputState,
	res warpCompletionResult,
	explicit bool,
	source string,
	fromNative bool,
) {
	if len(res.Items) == 0 {
		st.closeCompletions()
		if !explicit && st.ghostFull != "" {
			full := st.ghostFull
			st.clearGhost()
			st.setEditorText(full)
		}
		return
	}
	if !explicit && len(res.Items) == 1 {
		st.compTokStart = res.TokenStart
		st.compTokEnd = res.TokenEnd
		st.compQuote = res.Quote
		w.acceptCompletionItem(st, res.Items[0])
		return
	}
	if !explicit && len(res.Items) > 1 {
		lcp := longestCommonCompletionPrefix(res.Items)
		cur := st.ed.Buffer.String()
		rawSeg := ""
		if res.TokenStart <= res.TokenEnd && res.TokenEnd <= len(cur) {
			rawSeg = strings.TrimPrefix(cur[res.TokenStart:res.TokenEnd], res.Quote)
		}
		if len(lcp) > len(rawSeg) {
			rep := res.Quote + lcp
			next := cur[:res.TokenStart] + rep + cur[res.TokenEnd:]
			newCaret := res.TokenStart + len(rep)
			st.ed.Buffer.Reset(next)
			st.ed.Select(newCaret, newCaret)
			st.syncLineCount()
			if fromNative {
				res.TokenEnd = newCaret
				res.Items = filterCompletionItems(res.Items, lcp)
			} else {
				res = computeWarpCompletions(w.buildCompletionContext(st))
			}
			if len(res.Items) == 1 {
				st.compTokStart = res.TokenStart
				st.compTokEnd = res.TokenEnd
				st.compQuote = res.Quote
				w.acceptCompletionItem(st, res.Items[0])
				return
			}
		}
	}
	st.compTokStart = res.TokenStart
	st.compTokEnd = res.TokenEnd
	st.compQuote = res.Quote
	st.compNativeActive = fromNative
	if fromNative {
		st.compNativeAll = append([]WarpCompletionItem(nil), res.Items...)
	} else {
		st.compNativeAll = nil
	}
	if st.compSourceSig != nil {
		st.compSourceSig.Set(source)
	}
	st.clearGhost()
	st.compItems.Set(res.Items)
	st.compSelected.Set(0)
	st.compOpen.Set(true)
}

func (w *Workspace) refreshOpenCompletions(st *paneInputState) {
	if st == nil || st.compOpen == nil || !st.compOpen.Peek() {
		return
	}
	if st.compNativeActive && len(st.compNativeAll) > 0 {
		cur := st.ed.Buffer.String()
		caret := min(max(st.ed.Cursor(), 0), len(cur))
		if caret < st.compTokStart || strings.ContainsAny(cur[st.compTokStart:caret], " \t\r\n|;&") {
			st.closeCompletions()
			w.updateGhostSuggestion(st)
			return
		}
		filtered := filterCompletionItems(st.compNativeAll, cur[st.compTokStart:caret])
		if len(filtered) == 0 {
			st.closeCompletions()
			w.updateGhostSuggestion(st)
			return
		}
		st.compTokEnd = caret
		st.compItems.Set(filtered)
		if sel := st.compSelected.Peek(); sel >= len(filtered) {
			st.compSelected.Set(0)
		}
		return
	}
	res := computeWarpCompletions(w.buildCompletionContext(st))
	if len(res.Items) == 0 {
		st.closeCompletions()
		w.updateGhostSuggestion(st)
		return
	}
	st.compTokStart = res.TokenStart
	st.compTokEnd = res.TokenEnd
	st.compQuote = res.Quote
	st.compItems.Set(res.Items)
	if sel := st.compSelected.Peek(); sel >= len(res.Items) {
		st.compSelected.Set(0)
	}
}

func (w *Workspace) stepCompletionSelection(st *paneInputState, delta int) {
	items := st.compItems.Peek()
	if len(items) == 0 {
		return
	}
	cur := st.compSelected.Peek()
	next := (cur + delta + len(items)) % len(items)
	st.compSelected.Set(next)
}

func (w *Workspace) acceptSelectedCompletion(st *paneInputState) bool {
	items := st.compItems.Peek()
	if len(items) == 0 {
		st.closeCompletions()
		return false
	}
	idx := st.compSelected.Peek()
	if idx < 0 || idx >= len(items) {
		idx = 0
	}
	w.acceptCompletionItem(st, items[idx])
	return true
}

func (w *Workspace) acceptCompletionItem(st *paneInputState, item WarpCompletionItem) {
	if st == nil || st.ed == nil || st.ed.Buffer == nil {
		return
	}
	cur := st.ed.Buffer.String()
	start := min(max(st.compTokStart, 0), len(cur))
	end := min(max(st.compTokEnd, start), len(cur))
	inserted := formatCompletionInsert(item, st.compQuote)
	next := cur[:start] + inserted + cur[end:]
	newCaret := start + len(inserted)
	st.closeCompletions()
	st.clearGhost()
	st.ed.Buffer.Reset(next)
	st.ed.Select(newCaret, newCaret)
	st.syncLineCount()
	w.updateGhostSuggestion(st)
	if st.focusInput != nil {
		st.focusInput()
	}
}

func (w *Workspace) paneIDForSessionOrPane(id string) string {
	if id == "" {
		return ""
	}
	if paneID, ok := w.mgr.PaneIDForSession(id); ok {
		return paneID
	}
	return id
}

func (w *Workspace) handleTerminalPaste(paneOrSessionID string, d transfer.Data) bool {
	paneID := w.paneIDForSessionOrPane(paneOrSessionID)
	st := w.inputStateFor(paneID)
	if !w.isWarpDockVisiblePeek(st) {
		return false
	}
	raw, err := d.Read(transfer.Text)
	if err != nil || len(raw) == 0 {
		return false
	}
	text := normalizePastedCommand(string(raw))
	if text == "" {
		return false
	}
	w.postUI(func() {
		if !w.isWarpDockVisiblePeek(st) || st.ed == nil {
			return
		}
		st.ed.Insert(text)
		st.syncLineCount()
		if st.focusInput != nil {
			st.focusInput()
		}
	})
	return true
}

func normalizePastedCommand(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.TrimRight(text, "\n")
}

func (w *Workspace) isWarpDockVisible(st *paneInputState) bool {
	if w.inputMode.Get() != config.InputModeWarp {
		return false
	}
	if w.cfg.ToolbeltActive != nil && w.cfg.ToolbeltActive() {
		return false
	}
	if st.altScreen.Get() || st.longRunning.Get() {
		return false
	}
	return true
}

func (w *Workspace) isWarpDockVisiblePeek(st *paneInputState) bool {
	if w.inputMode.Peek() != config.InputModeWarp {
		return false
	}
	if w.cfg.ToolbeltActive != nil && w.cfg.ToolbeltActive() {
		return false
	}
	if st.altScreen.Peek() || st.longRunning.Peek() {
		return false
	}
	return true
}

func (w *Workspace) renderWarpInputDock(
	paneID string,
	st *paneInputState,
	pal theme.DerivedPalette,
	ruler theme.LayoutRuler,
) {
	sep := positiveOr(float32(ruler.PanelSeparatorWidth), 1)

	ui.Show(func() bool {
		return w.isWarpDockVisible(st)
	}, func() {
		tf := w.terminalFontSpec()
		toks := kit.Tokens{Palette: pal, Ruler: ruler, UIFont: w.uiFontSpec(), TerminalFont: tf}
		iconSz := kit.IconSizeMicro
		lineH := max(tf.Size*tf.LineHeight, 22)

		st.ed.Theme = buildWarpInputEditorTheme(pal)
		st.ed.Font = editor.Font{Family: tf.Family, Size: tf.Size, Weight: tf.Weight}
		st.ed.LineHeight = tf.LineHeight

		borderAttr := s.BorderWidth(sep, 0, 0, 0)
		if w.TerminalPrefs().InputPosition == config.InputPositionTop {
			borderAttr = s.BorderWidth(0, 0, sep, 0)
		}
		dock := ui.Column().
			Role(ui.RoleRegion).
			Label("Warp input "+paneID).
			Style(
				s.Width(s.Fill),
				s.NoShrink(true),
				s.Background(ToStyleColor(pal.Raw.Background)),
				borderAttr,
				s.BorderColor(ToStyleColor(pal.Outline)),
				s.Padding(warpInputDockPadTop, warpInputDockPadSide, warpInputDockPadBot, warpInputDockPadSide),
				s.Gap(warpInputChipGap),
			)
		dock.OnPressInside(func() {
			_ = w.FocusPane(paneID)
			if st.focusInput != nil {
				st.focusInput()
			}
		})

		dock.Children(func() {
			popSide := ui.SideTop
			if w.TerminalPrefs().InputPosition == config.InputPositionTop {
				popSide = ui.SideBottom
			}
			ui.Dynamic(func() {
				cwd := st.cwdSig.Get()
				git := st.gitInfo.Get()
				env := st.envInfo.Get()
				hasConda := st.condaHasAvail.Get()
				hasNode := st.nodeHasAvail.Get()
				ui.Untrack(func() struct{} {
					w.renderWarpPromptChips(paneID, st, cwd, git, env, hasConda, hasNode, toks, iconSz, popSide)
					return struct{}{}
				})
			})

			editorBox := ui.Box().
				Label("Command editor container " + paneID).
				Style(s.Dynamic(func() s.Attr {
					lines := st.linesSig.Get()
					if lines < 1 {
						lines = 1
					}
					h := float32(lines)*lineH + 6
					return s.Of(
						s.Width(s.Fill),
						s.Height(h),
						s.MinHeight(lineH+6),
						s.Background(ToStyleColor(pal.Raw.Background)),
						s.Overflow(s.Clip),
					)
				}))
			editorBox.Children(func() {
				edView := editor.View(st.ed).Style(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.MinWidth(0),
					s.MinHeight(0),
				)
				st.focusInput = func() { edView.Focus() }
				if w.activePaneID() == paneID {
					edView.Focus()
					w.postUI(func() {
						if w.activePaneID() == paneID && st.focusInput != nil {
							st.focusInput()
						}
					})
				}
				ui.OnCleanup(func() {
					st.focusInput = nil
				})
			})
			w.renderWarpCompletionPopover(editorBox, paneID, st, toks, popSide)
		})
	})
}

func (w *Workspace) renderWarpCompletionPopover(
	anchor ui.Element,
	paneID string,
	st *paneInputState,
	toks kit.Tokens,
	side ui.Side,
) {
	pal := toks.Palette
	sep := positiveOr(float32(toks.Ruler.PanelSeparatorWidth), 1)
	zh := w.isZhCN()
	hint := "↑↓ Navigate · Tab/Enter Accept · Esc Dismiss"
	if zh {
		hint = "↑↓ 选择 · Tab/Enter 补全 · Esc 关闭"
	}

	ui.PopoverBase(anchor, st.compOpen, func(panel ui.Element) {
		panel.Role(ui.RoleList).Label("Command completions "+paneID).Style(
			s.Width(420),
			s.MaxWidth(480),
			s.Padding(4),
			s.Gap(2),
			s.Radius(kit.RadiusLG),
			s.Background(kit.ElevatedSurface(pal)),
			s.BorderWidth(sep),
			s.BorderColor(kit.PopoverBorder(pal)),
			kit.PopoverShadow(pal),
		)
		ui.Dynamic(func() {
			items := st.compItems.Get()
			sel := st.compSelected.Get()
			compSrc := ""
			if st.compSourceSig != nil {
				compSrc = strings.TrimSpace(st.compSourceSig.Get())
			}
			ui.Untrack(func() struct{} {
				if len(items) == 0 {
					return struct{}{}
				}
				hoverBg := ToStyleColor(pal.Surface2)
				activeBg := ToStyleColor(pal.Surface3)
				if pal.Raw.IsLight {
					hoverBg = ToStyleColor(pal.Surface1)
					activeBg = ToStyleColor(pal.Surface2)
				}
				const maxVisible = 8
				winStart := 0
				if len(items) > maxVisible && sel >= maxVisible {
					winStart = sel - maxVisible + 1
				}
				winEnd := min(len(items), winStart+maxVisible)
				ui.Column().Style(
					s.Width(s.Fill),
					s.Gap(1),
				).Children(func() {
					for i := winStart; i < winEnd; i++ {
						idx := i
						item := items[i]
						selected := idx == sel
						bg := s.Transparent
						weight := s.Regular
						if selected {
							bg = activeBg
							weight = s.Medium
						}
						kindCol := warpCompletionKindColor(pal, item.Kind)
						ui.ButtonBase().Role(ui.RoleOption).Label(item.Label).AccessSelected(func() bool {
							return selected
						}).OnClick(func() {
							w.acceptCompletionItem(st, item)
						}).Style(
							s.Width(s.Fill),
							s.Height(30),
							s.Padding(0, 8),
							s.Gap(8),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Radius(kit.RadiusSM),
							s.Background(bg),
							s.Hover(s.Background(hoverBg)),
							s.Cursor(s.CursorPointer),
						).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(8), s.MinWidth(0), s.Shrink(1)).Children(func() {
								ui.Text(item.Kind).Style(
									kit.MonoMicroAttrs(toks, item.Kind),
									s.MinWidth(32),
									s.TextColor(ToStyleColor(kindCol)),
									s.NoWrap(true),
									s.NoShrink(true),
								)
								ui.Text(item.Label).Style(
									kit.MonoMicroAttrs(toks, item.Label),
									s.FontWeight(weight),
									s.TextColor(ToStyleColor(pal.TextMain)),
									s.SingleLine(true),
									s.MinWidth(0),
								)
							})
							if item.Detail != "" {
								ui.Text(item.Detail).Style(
									kit.MonoMicroAttrs(toks, item.Detail),
									s.TextColor(ToStyleColor(pal.TextHint)),
									s.SingleLine(true),
									s.NoShrink(true),
								)
							}
						})
					}
				})
				ui.Box().Style(
					s.Width(s.Fill),
					s.Height(sep),
					s.Background(ToStyleColor(pal.Outline)),
				)
				srcLabel := ""
				if compSrc != "" {
					srcLabel = compSrc + " · "
				}
				footerText := fmt.Sprintf("%s%d/%d · %s", srcLabel, sel+1, len(items), hint)
				ui.Text(footerText).Style(
					kit.MonoMicroAttrs(toks, footerText),
					s.TextColor(ToStyleColor(pal.TextHint)),
					s.Padding(2, 8, 2, 8),
					s.SingleLine(true),
				)
				return struct{}{}
			})
		})
	}, ui.Placement{Side: side, Align: s.Start, Offset: 6})
}

func warpCompletionKindColor(pal theme.DerivedPalette, kind string) theme.RGBA {
	switch kind {
	case "env", "flag":
		return pal.Raw.ANSI.Normal.Yellow
	case "git", "sh":
		return pal.StatusGreen
	case "dir":
		return pal.Raw.ANSI.Normal.Cyan
	case "var":
		return pal.Raw.ANSI.Normal.Magenta
	case "cmd", "sub", "sym":
		return pal.UIAccentFill()
	default:
		return pal.TextHint
	}
}

func (w *Workspace) refreshPaneEnvCatalogs(st *paneInputState) {
	if st == nil {
		return
	}
	st.mu.Lock()
	if st.closed || st.envScanBusy {
		st.mu.Unlock()
		return
	}
	st.envScanBusy = true
	st.envScanSeeded = true
	st.mu.Unlock()

	spec, env, liveEnv := w.paneSpecAndEnv(st.paneID)
	envCopy := make(map[string]string, len(liveEnv))
	for k, v := range liveEnv {
		envCopy[k] = v
	}
	go func() {
		condaList, condaOK := discoverCondaEnvs(spec, env, envCopy)
		nodeCat := discoverNodeVersions(spec, env, envCopy)
		w.postUI(func() {
			st.mu.Lock()
			closed := st.closed
			st.envScanBusy = false
			st.mu.Unlock()
			if closed {
				return
			}
			if st.condaChoices != nil {
				st.condaChoices.Set(condaList)
			}
			if st.condaHasAvail != nil && st.condaHasAvail.Peek() != condaOK {
				st.condaHasAvail.Set(condaOK)
			}
			if st.nodeChoices != nil {
				st.nodeChoices.Set(nodeCat)
			}
			nodeAvail := len(nodeCat.Versions) > 0
			if st.nodeHasAvail != nil && st.nodeHasAvail.Peek() != nodeAvail {
				st.nodeHasAvail.Set(nodeAvail)
			}
		})
	}()
}

func (w *Workspace) renderWarpPromptChips(
	paneID string,
	st *paneInputState,
	cwd string,
	git PaneGitInfo,
	env PaneEnvInfo,
	hasConda bool,
	hasNode bool,
	toks kit.Tokens,
	iconSz float32,
	popSide ui.Side,
) {
	pal := toks.Palette
	pyTint := theme.WithOpacity(pal.Raw.ANSI.Normal.Yellow, 14)
	pyHover := theme.WithOpacity(pal.Raw.ANSI.Normal.Yellow, 22)
	pyPress := theme.WithOpacity(pal.Raw.ANSI.Normal.Yellow, 28)
	pyColor := theme.ForegroundColorWithMinimumContrast(
		pal.Raw.ANSI.Normal.Yellow, theme.Blend(pal.Raw.Background, pyTint), theme.MinContrastText,
	)

	nodeTint := theme.WithOpacity(pal.StatusGreen, 14)
	nodeHover := theme.WithOpacity(pal.StatusGreen, 22)
	nodePress := theme.WithOpacity(pal.StatusGreen, 28)
	nodeColor := theme.ForegroundColorWithMinimumContrast(
		pal.StatusGreen, theme.Blend(pal.Raw.Background, nodeTint), theme.MinContrastText,
	)

	cwdTint := theme.WithOpacity(pal.Raw.ANSI.Normal.Cyan, 14)
	cwdHover := theme.WithOpacity(pal.Raw.ANSI.Normal.Cyan, 22)
	cwdPress := theme.WithOpacity(pal.Raw.ANSI.Normal.Cyan, 28)
	cwdColor := theme.ForegroundColorWithMinimumContrast(
		pal.Raw.ANSI.Normal.Cyan, theme.Blend(pal.Raw.Background, cwdTint), theme.MinContrastText,
	)

	branchTint := theme.WithOpacity(pal.StatusGreen, 14)
	branchHover := theme.WithOpacity(pal.StatusGreen, 22)
	branchPress := theme.WithOpacity(pal.StatusGreen, 28)
	branchColor := theme.ForegroundColorWithMinimumContrast(
		pal.StatusGreen, theme.Blend(pal.Raw.Background, branchTint), theme.MinContrastText,
	)

	diffTint := pal.Surface2
	diffHover := pal.Surface3
	diffPress := pal.Neutral4
	diffBg := theme.Blend(pal.Raw.Background, diffTint)
	rawAdd, rawDel, _ := pal.DiffBadgeColors()
	addCol := theme.ForegroundColorWithMinimumContrast(rawAdd, diffBg, theme.MinContrastText)
	delCol := theme.ForegroundColorWithMinimumContrast(rawDel, diffBg, theme.MinContrastText)

	effectiveBranch := strings.TrimSpace(git.Branch)
	if effectiveBranch == "" {
		effectiveBranch = strings.TrimSpace(env.GitBranch)
	}

	ui.Row().
		Role(ui.RoleGroup).
		Label("Prompt chips "+paneID).
		Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Align(s.Center),
			s.Gap(warpInputChipGap),
		).
		Children(func() {
			pyName := strings.TrimSpace(env.PythonEnv)
			if pyName != "" || hasConda {
				chipText := pyName
				tip := "Switch Conda environment"
				if w.isZhCN() {
					tip = "点击切换 Conda 环境"
				}
				if chipText == "" {
					chipText = "conda"
				} else {
					tip = tip + " (" + chipText + ")"
				}
				pyBtn := w.renderChipButton(
					"Python environment "+paneID,
					tip,
					toks, pyTint, pyHover, pyPress,
					func() {
						st.closeCompletions()
						if st.nodeMenuOpen != nil && st.nodeMenuOpen.Peek() {
							st.nodeMenuOpen.Set(false)
						}
						next := !st.condaMenuOpen.Peek()
						if next {
							w.refreshPaneEnvCatalogs(st)
						}
						st.condaMenuOpen.Set(next)
					},
					func() {
						ui.Box().Style(s.TextColor(ToStyleColor(pyColor)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.Terminal, iconSz)
						})
						ui.Text(chipText).Style(
							kit.MonoMicroAttrs(toks, chipText),
							s.TextColor(ToStyleColor(pyColor)),
							s.NoWrap(true),
						)
						ui.Box().Style(s.TextColor(ToStyleColor(pyColor)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.ChevronDown, 13)
						})
					},
				)
				w.renderCondaSwitcherPopover(pyBtn, paneID, st, toks, popSide)
			}

			nodeVer := strings.TrimSpace(env.NodeVersion)
			if nodeVer != "" || hasNode {
				chipText := nodeVer
				tip := "Switch Node / npm environment"
				if w.isZhCN() {
					tip = "点击切换 Node / npm 环境"
				}
				if chipText == "" {
					chipText = "node"
				} else {
					tip = tip + " (" + chipText + ")"
				}
				nodeBtn := w.renderChipButton(
					"Node version "+paneID,
					tip,
					toks, nodeTint, nodeHover, nodePress,
					func() {
						st.closeCompletions()
						if st.condaMenuOpen != nil && st.condaMenuOpen.Peek() {
							st.condaMenuOpen.Set(false)
						}
						next := !st.nodeMenuOpen.Peek()
						if next {
							w.refreshPaneEnvCatalogs(st)
						}
						st.nodeMenuOpen.Set(next)
					},
					func() {
						ui.Text("JS").Style(
							kit.MonoMicroAttrs(toks, "JS"),
							s.FontWeight(s.Semibold),
							s.TextColor(ToStyleColor(nodeColor)),
							s.NoWrap(true),
						)
						ui.Text(chipText).Style(
							kit.MonoMicroAttrs(toks, chipText),
							s.TextColor(ToStyleColor(nodeColor)),
							s.NoWrap(true),
						)
						ui.Box().Style(s.TextColor(ToStyleColor(nodeColor)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.ChevronDown, 13)
						})
					},
				)
				w.renderNodeSwitcherPopover(nodeBtn, paneID, st, toks, popSide)
			}

			if strings.TrimSpace(cwd) != "" {
				displayPath := truncateStartRunes(friendlyPathWithHome(cwd, env.Home), warpChipMaxRunes)
				w.renderChipButton(
					"Working directory "+paneID,
					cwd,
					toks, cwdTint, cwdHover, cwdPress,
					func() {
						if w.cfg.OnClickCWD != nil {
							w.cfg.OnClickCWD(paneID, cwd)
						}
					},
					func() {
						ui.Box().Style(s.TextColor(ToStyleColor(cwdColor)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.Folder, iconSz)
						})
						ui.Text(displayPath).TruncateStart().Style(
							kit.MonoMicroAttrs(toks, displayPath),
							s.TextColor(ToStyleColor(cwdColor)),
							s.SingleLine(true),
							s.MinWidth(0),
						)
					},
				)
			}

			if effectiveBranch != "" {
				branchLabel := truncateStartRunes(effectiveBranch, warpChipMaxRunes)
				w.renderChipButton(
					"Git branch "+paneID,
					"Git branch: "+effectiveBranch,
					toks, branchTint, branchHover, branchPress,
					func() {
						if w.cfg.OnClickGit != nil {
							w.cfg.OnClickGit(paneID, cwd)
						}
					},
					func() {
						ui.Box().Style(s.TextColor(ToStyleColor(branchColor)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.Git, iconSz)
						})
						ui.Text(branchLabel).Style(
							kit.MonoMicroAttrs(toks, branchLabel),
							s.TextColor(ToStyleColor(branchColor)),
							s.NoWrap(true),
						)
					},
				)
			}

			if git.Files > 0 || git.Added > 0 || git.Deleted > 0 {
				w.renderChipButton(
					"Git diff stats "+paneID,
					fmt.Sprintf("%d files changed (+%d -%d)", git.Files, git.Added, git.Deleted),
					toks, diffTint, diffHover, diffPress,
					func() {
						if w.cfg.OnClickGit != nil {
							w.cfg.OnClickGit(paneID, cwd)
						}
					},
					func() {
						renderStat := func(text string, col theme.RGBA) {
							ui.Text(text).Style(
								kit.MonoMicroAttrs(toks, text),
								s.TextColor(ToStyleColor(col)),
								s.NoWrap(true),
							)
						}
						ui.Box().Style(s.TextColor(ToStyleColor(pal.TextSub)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.File, iconSz)
						})
						renderStat(fmt.Sprintf("%d", git.Files), pal.TextSub)
						if git.Added > 0 || git.Deleted > 0 {
							renderStat("\u00b7", pal.TextHint)
						}
						if git.Added > 0 {
							renderStat(fmt.Sprintf("+%d", git.Added), addCol)
						}
						if git.Deleted > 0 {
							renderStat(fmt.Sprintf("\u2212%d", git.Deleted), delCol)
						}
					},
				)
			}
		})
}

func (w *Workspace) renderCondaSwitcherPopover(
	anchor ui.Element,
	paneID string,
	st *paneInputState,
	toks kit.Tokens,
	side ui.Side,
) {
	pal := toks.Palette
	sep := positiveOr(float32(toks.Ruler.PanelSeparatorWidth), 1)
	zh := w.isZhCN()
	title := "Conda Environment"
	emptyText := "No Conda environments found"
	deactLabel := "Deactivate environment"
	if zh {
		title = "Conda 环境"
		emptyText = "未检测到可用的 Conda 环境"
		deactLabel = "退出当前环境 (conda deactivate)"
	}

	ui.PopoverBase(anchor, st.condaMenuOpen, func(panel ui.Element) {
		panel.Role(ui.RoleMenu).Label("Conda environments "+paneID).Style(
			s.Width(248),
			s.MaxWidth(300),
			s.Padding(4),
			s.Gap(2),
			s.Radius(kit.RadiusLG),
			s.Background(kit.ElevatedSurface(pal)),
			s.BorderWidth(sep),
			s.BorderColor(kit.PopoverBorder(pal)),
			kit.PopoverShadow(pal),
		)
		ui.Text(title).Style(
			kit.MonoMicroAttrs(toks, title),
			s.TextColor(ToStyleColor(pal.TextHint)),
			s.Padding(4, 8, 2, 8),
			s.SingleLine(true),
		)
		ui.Box().Style(s.Width(s.Fill), s.Height(sep), s.Background(ToStyleColor(pal.Outline)))
		ui.Dynamic(func() {
			choices := st.condaChoices.Get()
			active := strings.TrimSpace(st.envInfo.Get().PythonEnv)
			ui.Untrack(func() struct{} {
				hoverBg := ToStyleColor(pal.Surface2)
				activeBg := ToStyleColor(pal.Surface3)
				if pal.Raw.IsLight {
					hoverBg = ToStyleColor(pal.Surface1)
					activeBg = ToStyleColor(pal.Surface2)
				}
				if len(choices) == 0 {
					ui.Text(emptyText).Style(
						kit.MonoMicroAttrs(toks, emptyText),
						s.TextColor(ToStyleColor(pal.TextHint)),
						s.Padding(8, 8, 8, 8),
					)
				} else {
					ui.Column().Style(
						s.Width(s.Fill),
						s.MaxHeight(240),
						s.Overflow(s.Scroll),
						s.Gap(1),
					).Children(func() {
						for _, envName := range choices {
							name := envName
							isCur := active != "" && name == active
							bg := s.Transparent
							weight := s.Regular
							if isCur {
								bg = activeBg
								weight = s.Medium
							}
							ui.ButtonBase().Role(ui.RoleMenuItem).Label(name).OnClick(func() {
								st.condaMenuOpen.Set(false)
								if cmd := buildCondaActivateCommand(name); cmd != "" {
									w.SubmitCommand(paneID, cmd)
								}
								if st.focusInput != nil {
									st.focusInput()
								}
							}).Style(
								s.Width(s.Fill),
								s.Height(30),
								s.Padding(0, 8),
								s.Gap(8),
								s.Align(s.Center),
								s.Justify(s.SpaceBetween),
								s.Radius(kit.RadiusSM),
								s.Background(bg),
								s.Hover(s.Background(hoverBg)),
								s.Cursor(s.CursorPointer),
							).Children(func() {
								ui.Text(name).Style(
									kit.MonoMicroAttrs(toks, name),
									s.FontWeight(weight),
									s.TextColor(ToStyleColor(pal.TextMain)),
									s.SingleLine(true),
									s.MinWidth(0),
								)
								if isCur {
									ui.Box().Style(s.TextColor(ToStyleColor(pal.Raw.ANSI.Normal.Yellow)), s.NoShrink(true)).Children(func() {
										icons.Render(icons.Check, 13)
									})
								}
							})
						}
					})
				}
				if active != "" {
					ui.Box().Style(s.Width(s.Fill), s.Height(sep), s.Background(ToStyleColor(pal.Outline)))
					ui.ButtonBase().Role(ui.RoleMenuItem).Label(deactLabel).OnClick(func() {
						st.condaMenuOpen.Set(false)
						w.SubmitCommand(paneID, "conda deactivate")
						if st.focusInput != nil {
							st.focusInput()
						}
					}).Style(
						s.Width(s.Fill),
						s.Height(30),
						s.Padding(0, 8),
						s.Align(s.Center),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
						s.Hover(s.Background(hoverBg)),
						s.Cursor(s.CursorPointer),
					).Children(func() {
						ui.Text(deactLabel).Style(
							kit.MonoMicroAttrs(toks, deactLabel),
							s.TextColor(ToStyleColor(pal.TextSub)),
							s.SingleLine(true),
						)
					})
				}
				return struct{}{}
			})
		})
	}, ui.Placement{Side: side, Align: s.Start, Offset: 6})
}

func (w *Workspace) renderNodeSwitcherPopover(
	anchor ui.Element,
	paneID string,
	st *paneInputState,
	toks kit.Tokens,
	side ui.Side,
) {
	pal := toks.Palette
	sep := positiveOr(float32(toks.Ruler.PanelSeparatorWidth), 1)
	zh := w.isZhCN()
	emptyText := "No Node versions found (nvm / fnm / volta)"
	if zh {
		emptyText = "未检测到已安装的 Node 版本 (nvm / fnm / volta)"
	}

	ui.PopoverBase(anchor, st.nodeMenuOpen, func(panel ui.Element) {
		panel.Role(ui.RoleMenu).Label("Node versions "+paneID).Style(
			s.Width(248),
			s.MaxWidth(300),
			s.Padding(4),
			s.Gap(2),
			s.Radius(kit.RadiusLG),
			s.Background(kit.ElevatedSurface(pal)),
			s.BorderWidth(sep),
			s.BorderColor(kit.PopoverBorder(pal)),
			kit.PopoverShadow(pal),
		)
		ui.Dynamic(func() {
			cat := st.nodeChoices.Get()
			active := strings.TrimSpace(st.envInfo.Get().NodeVersion)
			ui.Untrack(func() struct{} {
				mgr := cat.Manager
				if mgr == "" {
					mgr = "nvm"
				}
				header := fmt.Sprintf("Node / npm (%s)", mgr)
				if zh {
					header = fmt.Sprintf("Node / npm 环境 (%s)", mgr)
				}
				ui.Text(header).Style(
					kit.MonoMicroAttrs(toks, header),
					s.TextColor(ToStyleColor(pal.TextHint)),
					s.Padding(4, 8, 2, 8),
					s.SingleLine(true),
				)
				ui.Box().Style(s.Width(s.Fill), s.Height(sep), s.Background(ToStyleColor(pal.Outline)))

				hoverBg := ToStyleColor(pal.Surface2)
				activeBg := ToStyleColor(pal.Surface3)
				if pal.Raw.IsLight {
					hoverBg = ToStyleColor(pal.Surface1)
					activeBg = ToStyleColor(pal.Surface2)
				}
				if len(cat.Versions) == 0 {
					ui.Text(emptyText).Style(
						kit.MonoMicroAttrs(toks, emptyText),
						s.TextColor(ToStyleColor(pal.TextHint)),
						s.Padding(8, 8, 8, 8),
					)
					return struct{}{}
				}
				isWSL := false
				if sess := w.SessionForPane(paneID); sess != nil {
					isWSL = sess.Spec().Host == terminal.HostWSL
				}
				ui.Column().Style(
					s.Width(s.Fill),
					s.MaxHeight(240),
					s.Overflow(s.Scroll),
					s.Gap(1),
				).Children(func() {
					for _, ver := range cat.Versions {
						v := ver
						isCur := active != "" && strings.EqualFold(v, active)
						bg := s.Transparent
						weight := s.Regular
						if isCur {
							bg = activeBg
							weight = s.Medium
						}
						ui.ButtonBase().Role(ui.RoleMenuItem).Label(v).OnClick(func() {
							st.nodeMenuOpen.Set(false)
							if cmd := buildNodeSwitchCommand(mgr, v, isWSL); cmd != "" {
								w.SubmitCommand(paneID, cmd)
							}
							if st.focusInput != nil {
								st.focusInput()
							}
						}).Style(
							s.Width(s.Fill),
							s.Height(30),
							s.Padding(0, 8),
							s.Gap(8),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Radius(kit.RadiusSM),
							s.Background(bg),
							s.Hover(s.Background(hoverBg)),
							s.Cursor(s.CursorPointer),
						).Children(func() {
							ui.Text(v).Style(
								kit.MonoMicroAttrs(toks, v),
								s.FontWeight(weight),
								s.TextColor(ToStyleColor(pal.TextMain)),
								s.SingleLine(true),
								s.MinWidth(0),
							)
							if isCur {
								ui.Box().Style(s.TextColor(ToStyleColor(pal.StatusGreen)), s.NoShrink(true)).Children(func() {
									icons.Render(icons.Check, 13)
								})
							}
						})
					}
				})
				return struct{}{}
			})
		})
	}, ui.Placement{Side: side, Align: s.Start, Offset: 6})
}

func (w *Workspace) renderChipButton(
	label, tip string,
	toks kit.Tokens,
	bg, hoverBg, pressedBg theme.RGBA,
	onClick func(),
	content func(),
) ui.Element {
	btn := ui.ButtonBase().Label(label).Tooltip(tip).Style(
		s.MaxWidth(s.Fill),
		s.MinWidth(0),
		s.MinHeight(kit.IconButtonCompact),
		s.Overflow(s.ClipX),
		s.Align(s.Center),
		s.Gap(warpInputChipIconGap),
		s.Padding(warpInputChipPadV, warpInputChipPadH),
		s.Radius(kit.RadiusSM),
		s.Background(ToStyleColor(bg)),
		s.Hover(s.Background(ToStyleColor(hoverBg))),
		s.Pressed(s.Background(ToStyleColor(pressedBg))),
		kit.FocusRingShadow(toks),
		s.Cursor(s.CursorPointer),
	)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(content)
	return btn
}

func (w *Workspace) renderSplitPaneMenuPopover(
	paneID string,
	st *paneInputState,
	pal theme.DerivedPalette,
	ruler theme.LayoutRuler,
) {
	sep := positiveOr(float32(ruler.PanelSeparatorWidth), 1)
	uf := w.uiFontSpec()

	ui.Show(st.menuOpen.Get, func() {
		ui.ButtonBase().Label("Dismiss pane menu "+paneID).OnClick(func() {
			st.menuOpen.Set(false)
		}).Style(
			s.Position(s.Absolute),
			s.Insets(0),
			s.ZIndex(30),
			s.Background(s.Transparent),
		)

		menu := ui.Column().Role(ui.RoleMenu).Label("Pane actions "+paneID).Style(
			s.Position(s.Absolute),
			s.Right(8),
			s.Top(float32(ruler.PanelHeaderHeight)+2),
			s.Width(warpMenuPopoverWidth),
			s.ZIndex(35),
			s.Padding(6),
			s.Gap(2),
			s.Radius(kit.RadiusLG),
			s.Background(kit.ElevatedSurface(pal)),
			s.BorderWidth(sep),
			s.BorderColor(kit.PopoverBorder(pal)),
			kit.PopoverShadow(pal),
		)
		menu.OnKey(func(ev ui.KeyEvent) bool {
			if ev.Key == ui.KeyEscape && ev.Mods == 0 {
				st.menuOpen.Set(false)
				return true
			}
			return false
		})
		menu.Children(func() {
			zh := w.isZhCN()
			addItem := func(iconName, en, cn string, fn func()) {
				label := en
				if zh {
					label = cn
				}
				renderPaneMenuItem(pal, uf, kit.RadiusSM, iconName, label, func() {
					st.menuOpen.Set(false)
					fn()
				})
			}
			addItem(icons.Split, "Split Right", "向右分屏", func() {
				if w.cfg.OnSplitPane != nil {
					w.cfg.OnSplitPane(paneID, terminal.SplitHorizontal)
				}
			})
			addItem(icons.SplitVertical, "Split Down", "向下分屏", func() {
				if w.cfg.OnSplitPane != nil {
					w.cfg.OnSplitPane(paneID, terminal.SplitVertical)
				}
			})
			addItem(icons.Refresh, "Clear Terminal", "清空终端", func() {
				if term := w.TerminalForPane(paneID); term != nil {
					term.ClearScreen()
					term.ClearScrollback()
				}
			})
			addItem(icons.Copy, "Copy Working Directory", "复制工作目录", func() {
				if w.cfg.OnCopyPath != nil {
					w.cfg.OnCopyPath(w.livePaneCWD(paneID))
				}
			})
			addItem(icons.Close, "Close Pane", "关闭窗格", func() {
				_ = w.ClosePane(paneID)
			})
		})
	})
}

func renderPaneMenuItem(
	pal theme.DerivedPalette,
	uf config.FontSpec,
	rad float32,
	iconName, label string,
	onClick func(),
) {
	hoverBg := ToStyleColor(pal.Surface3)
	if pal.Raw.IsLight {
		hoverBg = ToStyleColor(pal.Surface2)
	}
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Width(s.Fill),
		s.Height(32),
		s.Padding(0, 10),
		s.Gap(8),
		s.Align(s.Center),
		s.Justify(s.Start),
		s.Radius(rad),
		s.Background(s.Transparent),
		s.Hover(s.Background(hoverBg)),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(ToStyleColor(pal.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 15)
			})
		}
		ui.Text(label).Style(
			kit.ApplyUIFont(uf),
			s.FontSize(kit.CompactFontSize(uf)),
			s.TextColor(ToStyleColor(pal.TextMain)),
			s.NoWrap(true),
		)
	})
}

func (w *Workspace) livePaneCWD(paneID string) string {
	if ps, ok := w.mgr.PanePrompt(paneID); ok && strings.TrimSpace(ps.CWD) != "" {
		return strings.TrimSpace(ps.CWD)
	}
	if sess := w.SessionForPane(paneID); sess != nil && strings.TrimSpace(sess.Spec().CWD) != "" {
		return strings.TrimSpace(sess.Spec().CWD)
	}
	if tab, ok := w.mgr.Tab(w.mgr.ActiveTabID()); ok && strings.TrimSpace(tab.CWD) != "" {
		return strings.TrimSpace(tab.CWD)
	}
	return ""
}

func extractPaneEnvInfo(env map[string]string) PaneEnvInfo {
	if len(env) == 0 {
		return PaneEnvInfo{}
	}
	info := PaneEnvInfo{
		Home:      strings.TrimSpace(env["HOME"]),
		GitBranch: strings.TrimSpace(env["NEOWARP_GIT_BRANCH"]),
	}
	if conda := strings.TrimSpace(env["CONDA_DEFAULT_ENV"]); conda != "" {
		info.PythonEnv = conda
	} else if venv := strings.TrimSpace(env["VIRTUAL_ENV"]); venv != "" {
		info.PythonEnv = cleanEnvBaseName(venv)
	} else if uvEnv := strings.TrimSpace(env["UV_PROJECT_ENVIRONMENT"]); uvEnv != "" {
		info.PythonEnv = cleanEnvBaseName(uvEnv)
	}
	info.NodeVersion = extractNodeVersionFromEnv(env)
	return info
}

func cleanEnvBaseName(p string) string {
	trimmed := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"), "/")
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}

func extractNodeVersionFromEnv(env map[string]string) string {
	for _, key := range []string{"NVM_BIN", "FNM_MULTISHELL_PATH"} {
		raw := strings.ReplaceAll(strings.TrimSpace(env[key]), `\`, "/")
		if raw == "" {
			continue
		}
		for _, seg := range strings.Split(raw, "/") {
			if len(seg) >= 3 && seg[0] == 'v' && seg[1] >= '0' && seg[1] <= '9' && strings.Contains(seg, ".") {
				return seg
			}
		}
	}
	return ""
}

func friendlyPath(p string) string {
	return friendlyPathWithHome(p, "")
}

func friendlyPathWithHome(p, paneHome string) string {
	clean := strings.TrimSpace(p)
	if clean == "" {
		return ""
	}
	if strings.HasPrefix(clean, "/") {
		home := strings.TrimRight(strings.TrimSpace(paneHome), "/")
		if home != "" && strings.HasPrefix(home, "/") {
			if clean == home {
				return "~"
			}
			if strings.HasPrefix(clean, home+"/") {
				return "~/" + clean[len(home)+1:]
			}
		}
		return clean
	}
	home := strings.TrimSpace(paneHome)
	if home == "" || strings.HasPrefix(home, "/") {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		return clean
	}
	if strings.EqualFold(clean, home) {
		return "~"
	}
	sep := string(filepath.Separator)
	prefix := home
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	if len(clean) > len(prefix) && strings.EqualFold(clean[:len(prefix)], prefix) {
		return "~" + sep + clean[len(prefix):]
	}
	return clean
}

func truncateStartRunes(text string, maxRunes int) string {
	if maxRunes <= 3 || utf8.RuneCountInString(text) <= maxRunes {
		return text
	}
	runes := []rune(text)
	keep := maxRunes - 3
	return "..." + string(runes[len(runes)-keep:])
}

func completeCommandPath(input, cwd string) (string, bool) {
	return completeCommandPathForSpec(input, cwd, terminal.SessionLaunchSpec{})
}

func completeCommandPathForSpec(input, cwd string, spec terminal.SessionLaunchSpec) (string, bool) {
	if strings.TrimSpace(cwd) == "" {
		return "", false
	}
	isWSL := spec.Host == terminal.HostWSL || strings.HasPrefix(strings.TrimSpace(cwd), "/")
	if runtime.GOOS == "windows" && isWSL {
		cwd = resolveWSLPathToHost(cwd, spec.WSLDistro)
		if cwd == "" {
			return "", false
		}
	}
	tokStart := len(input)
	inQuote := byte(0)
	for i := 0; i < len(input); i++ {
		ch := input[i]
		if inQuote != 0 {
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			if i == 0 || input[i-1] == ' ' || input[i-1] == '\t' {
				tokStart = i
			}
			continue
		}
		if ch == ' ' || ch == '\t' {
			tokStart = i + 1
		}
	}
	if tokStart == len(input) && len(input) > 0 && input[len(input)-1] != ' ' && input[len(input)-1] != '\t' {
		tokStart = 0
	}
	prefix := input[:tokStart]
	rawTok := input[tokStart:]
	quote := ""
	if strings.HasPrefix(rawTok, `"`) {
		quote = `"`
		rawTok = strings.TrimPrefix(rawTok, `"`)
	} else if strings.HasPrefix(rawTok, `'`) {
		quote = `'`
		rawTok = strings.TrimPrefix(rawTok, `'`)
	}

	dirPart, basePart := splitPathPrefix(rawTok)
	searchDir := cwd
	if dirPart != "" {
		if runtime.GOOS == "windows" && isWSL && strings.HasPrefix(dirPart, "/") {
			searchDir = resolveWSLPathToHost(dirPart, spec.WSLDistro)
		} else if filepath.IsAbs(dirPart) {
			searchDir = dirPart
		} else {
			searchDir = filepath.Join(cwd, filepath.FromSlash(dirPart))
		}
	}
	entries, err := os.ReadDir(searchDir)
	if err != nil || len(entries) == 0 {
		return "", false
	}

	lowBase := strings.ToLower(basePart)
	type cand struct {
		name  string
		isDir bool
	}
	var matches []cand
	for _, e := range entries {
		name := e.Name()
		if basePart == "" && strings.HasPrefix(name, ".") {
			continue
		}
		if strings.HasPrefix(strings.ToLower(name), lowBase) {
			matches = append(matches, cand{name: name, isDir: e.IsDir()})
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].name < matches[j].name })

	sep := string(filepath.Separator)
	if isWSL {
		sep = "/"
	}
	var chosen string
	if len(matches) == 1 {
		chosen = dirPart + matches[0].name
		if matches[0].isDir {
			chosen += sep
		}
	} else {
		lcp := matches[0].name
		for _, m := range matches[1:] {
			lcp = commonPrefixFold(lcp, m.name)
			if lcp == "" {
				break
			}
		}
		if len(lcp) <= len(basePart) {
			return "", false
		}
		chosen = dirPart + lcp
	}

	if quote != "" {
		chosen = quote + chosen
	} else if strings.ContainsAny(chosen, " \t") {
		chosen = `"` + chosen + `"`
	}
	out := prefix + chosen
	if out == input {
		return "", false
	}
	return out, true
}

func resolveWSLPathToHost(p, distro string) string {
	clean := strings.TrimSpace(p)
	if !strings.HasPrefix(clean, "/") {
		return clean
	}
	if len(clean) >= 6 && strings.HasPrefix(clean, "/mnt/") &&
		((clean[5] >= 'a' && clean[5] <= 'z') || (clean[5] >= 'A' && clean[5] <= 'Z')) &&
		(len(clean) == 6 || clean[6] == '/') {
		drive := strings.ToUpper(clean[5:6])
		rest := ""
		if len(clean) > 7 {
			rest = strings.ReplaceAll(clean[7:], "/", `\`)
		}
		if rest == "" {
			return drive + `:\`
		}
		return drive + `:\` + rest
	}
	if d := strings.TrimSpace(distro); d != "" {
		return `\\wsl.localhost\` + d + strings.ReplaceAll(clean, "/", `\`)
	}
	return ""
}

func splitPathPrefix(tok string) (dirPart, basePart string) {
	idx := strings.LastIndexAny(tok, `/\`)
	if idx < 0 {
		return "", tok
	}
	return tok[:idx+1], tok[idx+1:]
}

func commonPrefixFold(a, b string) string {
	ra, rb := []rune(a), []rune(b)
	n := min(len(ra), len(rb))
	i := 0
	for i < n && strings.EqualFold(string(ra[i]), string(rb[i])) {
		i++
	}
	return string(ra[:i])
}
