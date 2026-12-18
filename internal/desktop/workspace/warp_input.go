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
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

const (
	warpChipMaxRunes         = 40
	warpMaxHistory           = 500
	warpMaxHistoryBytes      = 4 << 20
	warpMaxHistoryEntryBytes = 64 << 10
	warpChunkedSendThreshold = 256 << 10
	warpMaxVisibleLines      = 8
	warpLongRunningDelay     = 180 * time.Millisecond
	warpInputChipGap         = 8
	warpInputChipPadV        = 2
	warpInputChipPadH        = 6
	warpInputChipIconGap     = 4
	warpInputChipRadius      = 4
	warpInputDockPadTop      = 8
	warpInputDockPadSide     = 12
	warpInputDockPadBot      = 10
	warpMenuPopoverWidth     = 192
)

// PaneGitInfo holds compact Git repository summary metadata shown in a pane's
// Rust-style Warp bottom prompt chips ([branch] and [files • +add -del]).
type PaneGitInfo struct {
	Branch  string
	Files   int
	Added   int
	Deleted int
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

	ed          *editor.State
	linesSig    *ui.Signal[int]
	menuOpen    *ui.Signal[bool]
	longRunning *ui.Signal[bool]
	altScreen   *ui.Signal[bool]
	gitInfo     *ui.Signal[PaneGitInfo]
	cwdSig      *ui.Signal[string]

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
		paneID:      paneID,
		histIdx:     -1,
		ed:          ed,
		linesSig:    ui.NewSignal(1),
		menuOpen:    ui.NewSignal(false),
		longRunning: ui.NewSignal(false),
		altScreen:   ui.NewSignal(false),
		gitInfo:     ui.NewSignal(PaneGitInfo{}),
		cwdSig:      ui.NewSignal(w.livePaneCWD(paneID)),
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
	return edTh
}

func (w *Workspace) newPaneInputEditor(paneID string, pal theme.DerivedPalette) *editor.State {
	edTh := buildWarpInputEditorTheme(pal)

	f := w.terminalFontSpec()
	return &editor.State{
		Buffer:          editor.NewBuffer(""),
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

func (w *Workspace) disposeAllPaneInputs() {
	w.inputMu.Lock()
	all := make([]*paneInputState, 0, len(w.paneInputs))
	for id, st := range w.paneInputs {
		all = append(all, st)
		delete(w.paneInputs, id)
	}
	w.inputMu.Unlock()
	for _, st := range all {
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

	branch := st.gitInfo.Peek().Branch
	spec := sess.Spec()
	ps, hasPS := w.mgr.PanePrompt(paneID)
	useWarpFrame := w.InputMode() == config.InputModeWarp &&
		spec.ShellIntegration &&
		spec.Shell == terminal.ShellPwsh &&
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
		// Defer line-count growth check after editor mutates buffer.
		w.postUI(st.syncLineCount)
		return false
	}
	if ev.Kind != editor.InputKeyDown {
		return false
	}

	if w.cfg.OnKey != nil && (ev.Mods&(ui.Cmd|ui.Ctrl|ui.Alt)) != 0 {
		if w.cfg.OnKey(st.paneID, ev.Mods, ev.Key) {
			return true
		}
	}

	switch ev.Key {
	case ui.KeyEnter:
		if ev.Mods == 0 {
			cmd := st.ed.Buffer.String()
			if strings.TrimSpace(cmd) == "" {
				st.setEditorText("")
				st.resetHistoryCursor()
				return true
			}
			if w.SubmitCommand(st.paneID, cmd) {
				st.setEditorText("")
			}
			return true
		}
		if ev.Mods == ui.Shift || ev.Mods == ui.Alt {
			st.ed.Insert("\n")
			st.syncLineCount()
			return true
		}

	case ui.KeyUp:
		if ev.Mods == 0 && st.ed.CursorPos().Line == 0 {
			return st.navigateHistory(-1)
		}

	case ui.KeyDown:
		if ev.Mods == 0 && st.ed.CursorPos().Line >= st.ed.Buffer.LineCount()-1 {
			return st.navigateHistory(1)
		}

	case ui.KeyTab:
		if ev.Mods == 0 {
			cwd := w.livePaneCWD(st.paneID)
			cur := st.ed.Buffer.String()
			if completed, ok := completeCommandPath(cur, cwd); ok {
				st.ed.Buffer.Set(completed)
				end := st.ed.Buffer.Len()
				st.ed.Select(end, end)
				st.syncLineCount()
			}
			return true
		}

	case ui.KeyC:
		if ev.Mods == (ui.Ctrl | ui.Shift) {
			if sel := st.ed.SelectedText(); sel != "" {
				if w.cfg.OnCopyPath != nil {
					w.cfg.OnCopyPath(sel)
				} else if b := w.uiCtx.Load(); b != nil && b.ctx != nil {
					b.ctx.Clipboard().SetText(sel)
				}
			}
			return true
		}
		if ev.Mods == ui.Ctrl {
			if st.ed.SelectedText() != "" {
				return false
			}
			term := w.TerminalForPane(st.paneID)
			canceledSend := st.cancelPendingSend()
			ps, hasPS := w.mgr.PanePrompt(st.paneID)
			running := hasPS && ps.Phase == session.PromptPhaseRunning
			if !canceledSend && (term == nil || !term.HasPendingInput()) && !running && st.ed.Buffer.Len() > 0 {
				st.setEditorText("")
				st.resetHistoryCursor()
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
			st.setEditorText("")
			st.resetHistoryCursor()
			return true
		}

	case ui.KeyV:
		if ev.Mods == (ui.Ctrl | ui.Shift) {
			if b := w.uiCtx.Load(); b != nil && b.ctx != nil {
				if txt := normalizePastedCommand(b.ctx.Clipboard().Text()); txt != "" {
					st.ed.Insert(txt)
					st.syncLineCount()
				}
			}
			return true
		}

	case ui.KeyBackspace, ui.KeyDelete:
		w.postUI(st.syncLineCount)
	}
	return false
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
	sep := float32(ruler.PanelSeparatorWidth)
	if sep <= 0 {
		sep = 1
	}

	ui.Show(func() bool {
		return w.isWarpDockVisible(st)
	}, func() {
		tf := w.terminalFontSpec()
		chipFontSz := max(tf.Size-2, 12)
		iconSz := chipFontSz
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
			ui.Dynamic(func() {
				cwd := st.cwdSig.Get()
				git := st.gitInfo.Get()
				ui.Untrack(func() struct{} {
					w.renderWarpPromptChips(paneID, cwd, git, pal, tf, chipFontSz, iconSz, sep)
					return struct{}{}
				})
			})

			ui.Box().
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
				})).
				Children(func() {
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
		})
	})
}

func (w *Workspace) renderWarpPromptChips(
	paneID, cwd string,
	git PaneGitInfo,
	pal theme.DerivedPalette,
	tf config.FontSpec,
	chipFontSz, iconSz, sep float32,
) {
	cwdColor := theme.ForegroundColorWithMinimumContrast(
		pal.Raw.ANSI.Normal.Cyan, pal.Surface1, theme.MinContrastText,
	)
	branchColor := theme.ForegroundColorWithMinimumContrast(
		pal.StatusGreen, pal.Surface1, theme.MinContrastText,
	)
	addCol, delCol, _ := pal.DiffBadgeColors()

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
			if strings.TrimSpace(cwd) != "" {
				displayPath := truncateStartRunes(friendlyPath(cwd), warpChipMaxRunes)
				w.renderChipButton(
					"Working directory "+paneID,
					cwd,
					pal, sep,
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
							s.Font(tf.Family),
							s.FontSize(chipFontSz),
							s.FontWeight(s.Semibold),
							s.TextColor(ToStyleColor(cwdColor)),
							s.SingleLine(true),
							s.MinWidth(0),
						)
					},
				)
			}

			if strings.TrimSpace(git.Branch) != "" {
				w.renderChipButton(
					"Git branch "+paneID,
					"Git branch: "+git.Branch,
					pal, sep,
					func() {
						if w.cfg.OnClickGit != nil {
							w.cfg.OnClickGit(paneID, cwd)
						}
					},
					func() {
						ui.Box().Style(s.TextColor(ToStyleColor(branchColor)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.Git, iconSz)
						})
						ui.Text(truncateStartRunes(git.Branch, warpChipMaxRunes)).Style(
							s.Font(tf.Family),
							s.FontSize(chipFontSz),
							s.FontWeight(s.Semibold),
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
					pal, sep,
					func() {
						if w.cfg.OnClickGit != nil {
							w.cfg.OnClickGit(paneID, cwd)
						}
					},
					func() {
						ui.Box().Style(s.TextColor(ToStyleColor(pal.TextSub)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.File, iconSz)
						})
						ui.Text(fmt.Sprintf("%d", git.Files)).Style(
							s.Font(tf.Family),
							s.FontSize(chipFontSz),
							s.FontWeight(s.Semibold),
							s.FontFeatures("tnum"),
							s.TextColor(ToStyleColor(pal.TextSub)),
							s.NoWrap(true),
						)
						if git.Added > 0 || git.Deleted > 0 {
							ui.Text(" \u2022 ").Style(
								s.Font(tf.Family),
								s.FontSize(chipFontSz),
								s.FontWeight(s.Semibold),
								s.TextColor(ToStyleColor(pal.TextSub)),
								s.NoWrap(true),
							)
						}
						if git.Added > 0 {
							ui.Text(fmt.Sprintf("+%d", git.Added)).Style(
								s.Font(tf.Family),
								s.FontSize(chipFontSz),
								s.FontWeight(s.Semibold),
								s.FontFeatures("tnum"),
								s.TextColor(ToStyleColor(addCol)),
								s.NoWrap(true),
							)
						}
						if git.Deleted > 0 {
							ui.Text(fmt.Sprintf("\u2212%d", git.Deleted)).Style(
								s.Font(tf.Family),
								s.FontSize(chipFontSz),
								s.FontWeight(s.Semibold),
								s.FontFeatures("tnum"),
								s.TextColor(ToStyleColor(delCol)),
								s.NoWrap(true),
							)
						}
					},
				)
			}
		})
}

func (w *Workspace) renderChipButton(
	label, tip string,
	pal theme.DerivedPalette,
	sep float32,
	onClick func(),
	content func(),
) {
	btn := ui.ButtonBase().Label(label).Tooltip(tip).Style(
		s.MaxWidth(s.Fill),
		s.MinWidth(0),
		s.Overflow(s.ClipX),
		s.Align(s.Center),
		s.Gap(warpInputChipIconGap),
		s.Padding(warpInputChipPadV, warpInputChipPadH),
		s.Radius(warpInputChipRadius),
		s.Background(ToStyleColor(pal.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(ToStyleColor(pal.Outline)),
		s.Hover(s.Background(ToStyleColor(pal.Surface2))),
		s.Pressed(s.Background(ToStyleColor(pal.Surface3))),
		s.Cursor(s.CursorPointer),
	)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(content)
}

func (w *Workspace) renderSplitPaneMenuPopover(
	paneID string,
	st *paneInputState,
	pal theme.DerivedPalette,
	ruler theme.LayoutRuler,
) {
	sep := float32(ruler.PanelSeparatorWidth)
	if sep <= 0 {
		sep = 1
	}
	rad := float32(ruler.PanelRadius)
	if rad <= 0 {
		rad = 6
	}
	ctrlRad := float32(ruler.ControlRadius)
	if ctrlRad <= 0 {
		ctrlRad = 4
	}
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

		ui.Column().Role(ui.RoleMenu).Label("Pane actions "+paneID).Style(
			s.Position(s.Absolute),
			s.Right(8),
			s.Top(float32(ruler.PanelHeaderHeight)+2),
			s.Width(warpMenuPopoverWidth),
			s.ZIndex(35),
			s.Padding(6),
			s.Gap(2),
			s.Radius(rad),
			s.Background(ToStyleColor(pal.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(ToStyleColor(pal.Outline)),
		).Children(func() {
			splitRightLabel := "Split Right"
			splitDownLabel := "Split Down"
			clearLabel := "Clear Terminal"
			copyDirLabel := "Copy Working Directory"
			closeLabel := "Close Pane"
			if w.isZhCN() {
				splitRightLabel = "向右分屏"
				splitDownLabel = "向下分屏"
				clearLabel = "清空终端"
				copyDirLabel = "复制工作目录"
				closeLabel = "关闭窗格"
			}
			renderPaneMenuItem(pal, uf, ctrlRad, splitRightLabel, func() {
				st.menuOpen.Set(false)
				if w.cfg.OnSplitPane != nil {
					w.cfg.OnSplitPane(paneID, terminal.SplitHorizontal)
				}
			})
			renderPaneMenuItem(pal, uf, ctrlRad, splitDownLabel, func() {
				st.menuOpen.Set(false)
				if w.cfg.OnSplitPane != nil {
					w.cfg.OnSplitPane(paneID, terminal.SplitVertical)
				}
			})
			renderPaneMenuItem(pal, uf, ctrlRad, clearLabel, func() {
				st.menuOpen.Set(false)
				if term := w.TerminalForPane(paneID); term != nil {
					term.ClearScreen()
					term.ClearScrollback()
				}
			})
			renderPaneMenuItem(pal, uf, ctrlRad, copyDirLabel, func() {
				st.menuOpen.Set(false)
				if w.cfg.OnCopyPath != nil {
					w.cfg.OnCopyPath(w.livePaneCWD(paneID))
				}
			})
			renderPaneMenuItem(pal, uf, ctrlRad, closeLabel, func() {
				st.menuOpen.Set(false)
				_ = w.ClosePane(paneID)
			})
		})
	})
}

func renderPaneMenuItem(
	pal theme.DerivedPalette,
	uf config.FontSpec,
	rad float32,
	label string,
	onClick func(),
) {
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Width(s.Fill),
		s.Height(26),
		s.Padding(0, 8),
		s.Align(s.Center),
		s.Justify(s.Start),
		s.Radius(rad),
		s.Background(s.Transparent),
		s.Hover(s.Background(ToStyleColor(pal.Surface2))),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		ui.Text(label).Style(
			s.FontSize(uf.Size),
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

func friendlyPath(p string) string {
	clean := strings.TrimSpace(p)
	if clean == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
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
	if strings.TrimSpace(cwd) == "" {
		return "", false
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
		if filepath.IsAbs(dirPart) {
			searchDir = dirPart
		} else {
			searchDir = filepath.Join(cwd, dirPart)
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
