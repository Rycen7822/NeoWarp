package desktop

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/core/livestream"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/platform/config"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	"github.com/egoist/mygo/ui"
)

type boolReader struct {
	get  func() bool
	peek func() bool
}

func (r boolReader) Get() bool  { return r.get() }
func (r boolReader) Peek() bool { return r.peek() }

func readSignal[T any](sig *ui.Signal[T], fallback T, track bool) T {
	if sig == nil {
		return fallback
	}
	if track {
		return sig.Get()
	}
	return sig.Peek()
}

func livePolicyFromSettings(st config.Settings) openui.LivePolicy {
	return openui.LivePolicy{
		MinRefreshSeconds:   st.EffectiveLiveUIMinRefreshSec(),
		IdleSlowdownSeconds: st.EffectiveLiveUIIdleSlowdownSec(),
		AutoPauseInactive:   st.EffectiveLiveUIAutoPauseInactive(),
		MaxPollingQueries:   openui.DefaultLivePolicy().MaxPollingQueries,
	}.Normalize()
}

func livestreamPolicyFromSettings(st config.Settings) livestream.Policy {
	return livestream.Policy{
		DefaultMaxPoints:    st.EffectiveLiveUIMaxPoints(),
		IdleSlowdownSec:     st.EffectiveLiveUIIdleSlowdownSec(),
		LoopbackHTTPEnabled: st.EffectiveLiveUILoopbackHTTPEnabled(),
	}
}

func (sh *Shell) liveUIPolicySignal() *ui.Signal[openui.LivePolicy] {
	if sh == nil {
		return ui.NewSignal(openui.DefaultLivePolicy())
	}
	sh.livestreamMu.Lock()
	defer sh.livestreamMu.Unlock()
	if sh.liveUIPolicy == nil {
		sh.liveUIPolicy = ui.NewSignal(livePolicyFromSettings(sh.Settings()))
	}
	return sh.liveUIPolicy
}

func (sh *Shell) ensureLivestreamRegistry() *livestream.Registry {
	if sh == nil || sh.closed.Load() || sh.livestreamSuspended.Load() {
		return nil
	}
	sh.livestreamMu.Lock()
	defer sh.livestreamMu.Unlock()
	if sh.closed.Load() || sh.livestreamSuspended.Load() {
		return nil
	}
	if sh.livestreamReg != nil {
		return sh.livestreamReg
	}
	probe := coreprojects.NewWSLProbe("", nil)
	reg := livestream.NewRegistry(livestream.Options{
		Policy: livestreamPolicyFromSettings(sh.Settings()),
		IsWSLDistroRunning: func(ctx context.Context, distro string) bool {
			if sh.closed.Load() {
				return false
			}
			if ctx == nil {
				ctx = sh.lifeCtx
			}
			state, err := probe.DistroState(ctx, distro)
			return err == nil && state == coreprojects.DistroRunning
		},
	})
	sh.livestreamReg = reg
	return reg
}

func (sh *Shell) closeLivestreamRegistry() {
	if sh == nil {
		return
	}
	sh.livestreamMu.Lock()
	reg := sh.livestreamReg
	sh.livestreamReg = nil
	sh.livestreamMu.Unlock()
	if reg != nil {
		reg.Close()
	}
}

func (sh *Shell) setLivestreamPolicy(st config.Settings) (*ui.Signal[openui.LivePolicy], openui.LivePolicy) {
	streamPolicy := livestreamPolicyFromSettings(st)
	uiPolicy := livePolicyFromSettings(st)
	sh.livestreamMu.Lock()
	if sh.livestreamReg != nil {
		sh.livestreamReg.SetPolicy(streamPolicy)
	}
	policySig := sh.liveUIPolicy
	sh.livestreamMu.Unlock()
	return policySig, uiPolicy
}

// applyLiveUISettings updates livestream and OpenUI live policies safely from any goroutine.
func (sh *Shell) applyLiveUISettings(st config.Settings) {
	if sh == nil || sh.closed.Load() {
		return
	}
	policySig, uiPolicy := sh.setLivestreamPolicy(st)
	if policySig != nil {
		sh.postLivePolicyUI(uiPolicy)
	}
}

// applyLiveUISettingsUI updates livestream and OpenUI live policies synchronously on the UI thread.
func (sh *Shell) applyLiveUISettingsUI(st config.Settings) {
	if sh == nil || sh.closed.Load() {
		return
	}
	policySig, uiPolicy := sh.setLivestreamPolicy(st)
	sh.livePolicySeq.Add(1)
	if policySig != nil {
		policySig.Set(uiPolicy)
	}
}

func (sh *Shell) openUIToolHandler() openui.ToolHandlerCtx {
	return func(ctx context.Context, tool string, args map[string]any) (any, error) {
		if sh == nil || sh.closed.Load() || sh.livestreamSuspended.Load() {
			return nil, livestream.ErrRegistryClosed
		}
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		reg := sh.ensureLivestreamRegistry()
		if reg == nil {
			return nil, livestream.ErrRegistryClosed
		}
		return reg.Execute(ctx, tool, args, sh.livestreamTerminalReader())
	}
}

func (sh *Shell) livestreamTerminalReader() livestream.TerminalReader {
	if sh == nil || sh.workspace == nil {
		return nil
	}
	return shellTerminalReader{ws: sh.workspace, closed: &sh.closed}
}

type shellTerminalReader struct {
	ws     *workspace.Workspace
	closed *atomic.Bool
}

func (r shellTerminalReader) available() bool {
	return r.ws != nil && r.ws.Manager() != nil && (r.closed == nil || !r.closed.Load())
}

func (r shellTerminalReader) ListPanes() []livestream.TerminalPaneInfo {
	if !r.available() {
		return nil
	}
	activeTab := r.ws.ActiveTabID()
	activePane := r.ws.ActivePaneID()
	tabs := r.ws.Tabs()
	out := make([]livestream.TerminalPaneInfo, 0, len(tabs))
	for _, tab := range tabs {
		for _, pid := range collectPaneIDs(tab.Root) {
			out = append(out, livestream.TerminalPaneInfo{
				PaneID:  pid,
				Title:   tab.Title,
				CWD:     paneCWDForTab(r.ws, tab, pid),
				Running: isTerminalPaneRunning(r.ws, pid),
				Active:  pid == activePane && tab.ID == activeTab,
			})
		}
	}
	return out
}

func (r shellTerminalReader) ReadPane(paneID string) (string, string, bool, bool) {
	cleanID := strings.TrimSpace(paneID)
	if !r.available() || cleanID == "" {
		return "", "", false, false
	}
	term := r.ws.TerminalForPane(cleanID)
	if term == nil {
		return "", "", false, false
	}
	title := findTabTitleForPane(r.ws.Tabs(), cleanID)
	return term.Text(), title, isTerminalPaneRunning(r.ws, cleanID), true
}

func paneCWDForTab(ws *workspace.Workspace, tab termcontract.TabState, paneID string) string {
	if ps, ok := ws.PanePromptState(paneID); ok && strings.TrimSpace(ps.CWD) != "" {
		return strings.TrimSpace(ps.CWD)
	}
	if sess := ws.SessionForPane(paneID); sess != nil && strings.TrimSpace(sess.Spec().CWD) != "" {
		return strings.TrimSpace(sess.Spec().CWD)
	}
	return strings.TrimSpace(tab.CWD)
}

func findTabTitleForPane(tabs []termcontract.TabState, paneID string) string {
	for _, tab := range tabs {
		for _, pid := range collectPaneIDs(tab.Root) {
			if pid == paneID {
				if cleanTitle := strings.TrimSpace(tab.Title); cleanTitle != "" {
					return cleanTitle
				}
				return paneID
			}
		}
	}
	return paneID
}

func isTerminalPaneRunning(ws *workspace.Workspace, paneID string) bool {
	if ws == nil || ws.Manager() == nil || strings.TrimSpace(paneID) == "" {
		return false
	}
	term := ws.TerminalForPane(paneID)
	if term == nil {
		return false
	}
	select {
	case <-term.Done():
		return false
	default:
	}
	ps, ok := ws.PanePromptState(paneID)
	if !ok || ps.Phase == session.PromptPhaseUnknown {
		return true
	}
	return ps.Phase == session.PromptPhaseRunning
}

func (sh *Shell) readSettingsVisible(track bool) bool {
	if sh == nil || sh.settingsState == nil {
		return false
	}
	if track {
		return sh.settingsState.IsVisible()
	}
	return sh.settingsState.IsActive()
}

func (sh *Shell) isWindowPaused() ui.Reader[bool] {
	eval := func(track bool) bool {
		if sh == nil || sh.closed.Load() {
			return true
		}
		return readSignal(sh.windowPaused, false, track)
	}
	return boolReader{
		get:  func() bool { return eval(true) },
		peek: func() bool { return eval(false) },
	}
}

func (sh *Shell) isBotSurfacePaused(sessionID string) ui.Reader[bool] {
	targetTab := chatTabPrefix + strings.TrimSpace(sessionID)
	eval := func(track bool) bool {
		if sh == nil || sh.closed.Load() {
			return true
		}
		winPaused := readSignal(sh.windowPaused, false, track)
		settingsVis := sh.readSettingsVisible(track)
		activeBlank := readSignal(sh.activeBlankTab, "", track)
		activeChat := readSignal(sh.activeChatTab, "", track)
		return winPaused || settingsVis || activeBlank != "" || activeChat != targetTab
	}
	return boolReader{
		get:  func() bool { return eval(true) },
		peek: func() bool { return eval(false) },
	}
}

func (sh *Shell) isBotHomePaused() ui.Reader[bool] {
	eval := func(track bool) bool {
		if sh == nil || sh.closed.Load() {
			return true
		}
		winPaused := readSignal(sh.windowPaused, false, track)
		settingsVis := sh.readSettingsVisible(track)
		botsOn := readSignal(sh.botsEnabledSig, true, track)
		mode := readSignal(sh.mode, ModeTerminal, track)
		insp := readSignal(sh.inspector, PaneEditor, track)
		return winPaused || settingsVis || !botsOn || mode != ModeSplit || insp != PaneBotHome
	}
	return boolReader{
		get:  func() bool { return eval(true) },
		peek: func() bool { return eval(false) },
	}
}
