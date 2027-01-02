package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	wscontract "github.com/Rycen7822/NeoWarp/core/workspace"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/projects"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	blankTabPrefix        = "blank:"
	newTabScopeGroup      = "group"
	newTabScopeStandalone = "standalone"
)

type blankTabEntry struct {
	ID           string
	Title        string
	ProjectID    string
	WorkspaceID  string
	EnvID        string
	WorkspaceDir string
}

type newTabGroupContext struct {
	ProjectID    string
	ProjectName  string
	WorkspaceID  string
	EnvID        string
	WorkspaceDir string
	Host         termcontract.HostTarget
	WSLDistro    string
	IsSSH        bool
	LiveEnv      map[string]string
	FromTerminal bool
	HasGroup     bool
	HasLiveEnv   bool
}

func (e blankTabEntry) binding() tabWorkspaceBinding {
	return tabWorkspaceBinding{
		ProjectID:    e.ProjectID,
		WorkspaceID:  e.WorkspaceID,
		EnvID:        e.EnvID,
		WorkspaceDir: e.WorkspaceDir,
	}
}

func findBlankTab(entries []blankTabEntry, tabID string) (blankTabEntry, int, bool) {
	for i, entry := range entries {
		if entry.ID == tabID {
			return entry, i, true
		}
	}
	return blankTabEntry{}, -1, false
}

func (sh *Shell) ActiveBlankTabID() string {
	if sh.activeBlankTab == nil {
		return ""
	}
	return sh.activeBlankTab.Peek()
}

func (sh *Shell) BlankTabIDs() []string {
	if sh.blankTabs == nil {
		return nil
	}
	entries := sh.blankTabs.Peek()
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func (sh *Shell) NewTabScope() string {
	if sh.newTabScope == nil {
		return newTabScopeStandalone
	}
	v := sh.newTabScope.Peek()
	if v != newTabScopeGroup && v != newTabScopeStandalone {
		return newTabScopeStandalone
	}
	return v
}

func (sh *Shell) SetNewTabScope(scope string) {
	if sh.newTabScope == nil {
		return
	}
	if scope != newTabScopeGroup {
		scope = newTabScopeStandalone
	}
	sh.newTabScope.Set(scope)
}

func (sh *Shell) activateBlankTabView(tabID string) {
	sh.settingsState.Active.Set(false)
	sh.clearFactoryTabActive()
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	sh.activeBlankTab.Set(tabID)
	if sh.workspace != nil && !sh.isSplitTerminalVisible() {
		sh.workspace.DetachActiveTab()
	}
}

func (sh *Shell) recordGroupContextAndScope(ctx newTabGroupContext) {
	sh.mu.Lock()
	sh.lastGroupCtx = ctx
	sh.mu.Unlock()
	if ctx.HasGroup || ctx.HasLiveEnv {
		sh.SetNewTabScope(newTabScopeGroup)
	} else {
		sh.SetNewTabScope(newTabScopeStandalone)
	}
}

func (sh *Shell) OpenBlankTab() string {
	if sh.blankTabs == nil || sh.activeBlankTab == nil {
		return ""
	}
	ctx := sh.captureCurrentGroupContext()

	seq := sh.blankSeq.Add(1)
	tabID := fmt.Sprintf("%s%d", blankTabPrefix, seq)
	title := sh.T(i18n.KeyShellNewTab)

	cur := append([]blankTabEntry(nil), sh.blankTabs.Peek()...)
	cur = append(cur, blankTabEntry{ID: tabID, Title: title})
	sh.blankTabs.Set(cur)
	sh.insertTabInOrder(tabID, "")

	sh.activateBlankTabView(tabID)
	sh.recordGroupContextAndScope(ctx)
	sh.syncActiveContextFromCurrentTab(false)
	sh.refreshNewTabEnvironmentsAsync()
	sh.bumpTabs()
	return tabID
}

func (sh *Shell) ActivateBlankTab(tabID string) bool {
	if sh.blankTabs == nil || sh.activeBlankTab == nil || strings.TrimSpace(tabID) == "" {
		return false
	}
	if _, _, ok := findBlankTab(sh.blankTabs.Peek(), tabID); !ok {
		return false
	}
	sh.activateBlankTabView(tabID)
	sh.syncActiveContextFromCurrentTab(false)
	sh.bumpTabs()
	return true
}

func (sh *Shell) CloseBlankTab(tabID string) bool {
	if sh.blankTabs == nil || sh.activeBlankTab == nil {
		return false
	}
	if sh.totalOpenTabs() <= 1 {
		return false
	}
	entries := sh.blankTabs.Peek()
	_, idx, ok := findBlankTab(entries, tabID)
	if !ok {
		return false
	}
	next := make([]blankTabEntry, 0, len(entries)-1)
	next = append(next, entries[:idx]...)
	next = append(next, entries[idx+1:]...)
	wasActive := sh.activeBlankTab.Peek() == tabID
	removedOrderIdx := sh.removeTabFromOrder(tabID)
	sh.blankTabs.Set(next)
	if wasActive {
		sh.activeBlankTab.Set("")
		sh.activateAdjacentAfterClose(removedOrderIdx)
	}
	sh.bumpTabs()
	return true
}

func (sh *Shell) activateAdjacentAfterClose(removedIdx int) {
	sh.mu.RLock()
	order := append([]string(nil), sh.tabOrder...)
	sh.mu.RUnlock()

	if len(order) > 0 {
		pick := removedIdx
		if pick < 0 {
			pick = 0
		}
		if pick >= len(order) {
			pick = len(order) - 1
		}
		target := order[pick]
		if target == factoryTabID {
			if sh.ActivateFactoryTab() {
				return
			}
		} else if strings.HasPrefix(target, blankTabPrefix) {
			if sh.ActivateBlankTab(target) {
				return
			}
		} else if strings.HasPrefix(target, chatTabPrefix) {
			if sh.ActivateChatTab(target) {
				return
			}
		} else if sh.workspace != nil {
			if err := sh.SelectTab(target); err == nil {
				return
			}
		}
	}
	if sh.workspace != nil && len(sh.workspace.Tabs()) > 0 {
		sh.dismissSplitTerminal()
		sh.reattachActiveTerminalTab()
		sh.syncActiveContextFromCurrentTab(false)
		sh.postUI(sh.focusActiveTerminal)
		return
	}
	if sh.chatTabs != nil {
		if chats := sh.chatTabs.Peek(); len(chats) > 0 {
			sh.ActivateChatTab(chats[0].ID)
			return
		}
	}
	if sh.blankTabs != nil {
		if blanks := sh.blankTabs.Peek(); len(blanks) > 0 {
			sh.ActivateBlankTab(blanks[0].ID)
			return
		}
	}
	if sh.FactoryTabOpen() {
		sh.ActivateFactoryTab()
		return
	}
	if sh.SettingsOpen() {
		sh.settingsState.Active.Set(true)
		sh.syncActiveContextFromCurrentTab(false)
	}
}

func (sh *Shell) captureCurrentGroupContext() newTabGroupContext {
	if blankID := sh.ActiveBlankTabID(); blankID != "" && sh.blankTabs != nil {
		if entry, _, ok := findBlankTab(sh.blankTabs.Peek(), blankID); ok && entry.ProjectID != "" {
			return sh.groupContextFromBinding(entry.binding(), false)
		}
	}
	if chatID := sh.ActiveChatTabID(); chatID != "" && sh.chatTabs != nil {
		if entry, _, ok := findChatTab(sh.chatTabs.Peek(), chatID); ok {
			b := tabWorkspaceBinding{
				ProjectID:    entry.ProjectID,
				WorkspaceID:  entry.WorkspaceID,
				EnvID:        entry.EnvID,
				WorkspaceDir: entry.WorkspaceDir,
			}
			if b.ProjectID == "" {
				if sb, found := sh.chatSessionBinding(entry.SessionID); found {
					b = sb
				}
			}
			if b.ProjectID != "" || b.WorkspaceDir != "" {
				return sh.groupContextFromBinding(b, false)
			}
		}
	}
	return sh.groupContextFromActiveTerminal()
}

func (sh *Shell) groupContextFromActiveTerminal() newTabGroupContext {
	ctx := newTabGroupContext{
		Host:         termcontract.HostLocal,
		FromTerminal: true,
	}
	if sh.workspace != nil {
		if activeID := sh.workspace.ActiveTabID(); activeID != "" {
			if b, ok := sh.terminalTabBinding(activeID); ok && (b.ProjectID != "" || b.WorkspaceDir != "") {
				ctx = sh.groupContextFromBinding(b, true)
			}
		}
		if spec, ok := sh.workspace.ActivePaneLaunchSpec(); ok {
			if spec.Host != "" {
				ctx.Host = spec.Host
			}
			if spec.WSLDistro != "" {
				ctx.WSLDistro = spec.WSLDistro
			}
			if spec.SSH != nil {
				ctx.IsSSH = true
			}
			if ctx.WorkspaceDir == "" && strings.TrimSpace(spec.CWD) != "" {
				ctx.WorkspaceDir = strings.TrimSpace(spec.CWD)
			}
		}
		if cwd := strings.TrimSpace(sh.workspace.ActivePaneCWD()); cwd != "" {
			ctx.WorkspaceDir = cwd
		}
		if live := sh.workspace.ActivePaneLiveEnv(); len(live) > 0 {
			ctx.LiveEnv = live
			ctx.HasLiveEnv = true
		}
	}
	if ctx.WorkspaceDir == "" && sh.activeCWD != nil {
		ctx.WorkspaceDir = strings.TrimSpace(sh.activeCWD.Peek())
	}
	if ctx.Host == "" {
		ctx.Host = termcontract.HostLocal
	}
	return ctx
}

func (sh *Shell) groupContextFromBinding(b tabWorkspaceBinding, fromTerminal bool) newTabGroupContext {
	ctx := newTabGroupContext{
		ProjectID:    b.ProjectID,
		WorkspaceID:  b.WorkspaceID,
		EnvID:        b.EnvID,
		WorkspaceDir: strings.TrimSpace(b.WorkspaceDir),
		Host:         termcontract.HostLocal,
		FromTerminal: fromTerminal,
		HasGroup:     b.ProjectID != "",
	}
	if distro, isWSL := coreprojects.ParseWSLEnvID(b.EnvID); isWSL {
		ctx.Host = termcontract.HostWSL
		ctx.WSLDistro = distro
	}
	if sh.wb != nil && sh.wb.projectsState != nil {
		if b.ProjectID != "" {
			if proj, ok := sh.wb.projectsState.ProjectByID(b.ProjectID); ok {
				ctx.ProjectName = proj.DisplayName
			}
		}
		if b.WorkspaceID != "" {
			if ws, env, ok := sh.lookupWorkspaceEnv(b.WorkspaceID); ok {
				if ctx.WorkspaceDir == "" {
					ctx.WorkspaceDir = strings.TrimSpace(ws.Path)
				}
				if env.Kind == coreprojects.EnvKindWSL {
					ctx.Host = termcontract.HostWSL
					ctx.WSLDistro = env.WSLDistro
				} else if env.Kind == coreprojects.EnvKindSSH {
					ctx.IsSSH = true
				}
			}
		}
	}
	return ctx
}

func (sh *Shell) resolveNewTabGroupContext() newTabGroupContext {
	if blankID := sh.ActiveBlankTabID(); blankID != "" {
		if sh.blankTabs != nil {
			if entry, _, ok := findBlankTab(sh.blankTabs.Peek(), blankID); ok && entry.ProjectID != "" {
				ctx := sh.groupContextFromBinding(entry.binding(), false)
				if sh.workspace != nil {
					if live := sh.workspace.ActivePaneLiveEnv(); len(live) > 0 {
						ctx.LiveEnv = live
						ctx.HasLiveEnv = true
					}
				}
				return ctx
			}
		}
		sh.mu.RLock()
		saved := sh.lastGroupCtx
		sh.mu.RUnlock()
		if saved.FromTerminal {
			fresh := sh.groupContextFromActiveTerminal()
			if fresh.HasGroup || fresh.HasLiveEnv || fresh.WorkspaceDir != "" {
				return fresh
			}
		}
		if saved.HasGroup || saved.HasLiveEnv || saved.WorkspaceDir != "" {
			return saved
		}
	}
	return sh.captureCurrentGroupContext()
}

func (sh *Shell) syncNewTabScopeDefault() {
	if sh.ActiveBlankTabID() != "" {
		return
	}
	sh.recordGroupContextAndScope(sh.captureCurrentGroupContext())
}

func (sh *Shell) normalizeScope(scope string) string {
	switch strings.TrimSpace(scope) {
	case newTabScopeGroup:
		return newTabScopeGroup
	case newTabScopeStandalone:
		return newTabScopeStandalone
	default:
		return sh.NewTabScope()
	}
}

func (sh *Shell) finishReplaceBlankTab(blankID, newTabID string) {
	if strings.TrimSpace(blankID) == "" {
		return
	}
	if sh.blankTabs != nil {
		entries := sh.blankTabs.Peek()
		if _, idx, ok := findBlankTab(entries, blankID); ok {
			next := make([]blankTabEntry, 0, len(entries)-1)
			next = append(next, entries[:idx]...)
			next = append(next, entries[idx+1:]...)
			sh.blankTabs.Set(next)
		}
	}
	if sh.activeBlankTab != nil && sh.activeBlankTab.Peek() == blankID {
		sh.activeBlankTab.Set("")
	}
	sh.replaceTabInOrder(blankID, newTabID)
}

func inheritedLocalEnvSlice(cwd string, gctx newTabGroupContext) []string {
	var inheritedLive map[string]string
	if gctx.Host != termcontract.HostWSL {
		inheritedLive = gctx.LiveEnv
	}
	envMap, _ := ResolveInheritedEnv(cwd, termcontract.HostLocal, inheritedLive, nil)
	return envMapToSlice(envMap)
}

func (sh *Shell) openAndActivateTerminalTab(
	spec termcontract.SessionLaunchSpec,
	binding tabWorkspaceBinding,
	replaceBlankID string,
) (string, error) {
	tab, err := sh.workspace.OpenTab(context.Background(), spec)
	if err != nil {
		return "", err
	}
	if binding.ProjectID != "" {
		sh.setTerminalTabBinding(tab.ID, binding)
	}
	if replaceBlankID != "" {
		sh.finishReplaceBlankTab(replaceBlankID, tab.ID)
	} else {
		sh.insertTabInOrder(tab.ID, binding.ProjectID)
	}
	sh.dismissSplitTerminal()
	sh.settingsState.Active.Set(false)
	sh.clearFactoryTabActive()
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncActiveTabMetadataMode(false)
	sh.bumpTabs()
	sh.postUI(sh.focusActiveTerminal)
	return tab.ID, nil
}

func (sh *Shell) openTerminalTabInSplit(
	spec termcontract.SessionLaunchSpec,
	binding tabWorkspaceBinding,
) (string, error) {
	tab, err := sh.workspace.OpenTab(context.Background(), spec)
	if err != nil {
		return "", err
	}
	if binding.ProjectID != "" {
		sh.setTerminalTabBinding(tab.ID, binding)
	}
	sh.insertTabInOrder(tab.ID, binding.ProjectID)
	sh.settingsState.Active.Set(false)
	sh.openInspectorPane(PaneTerminal)
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncActiveTabMetadataMode(false)
	sh.bumpTabs()
	sh.postUI(sh.focusActiveTerminal)
	return tab.ID, nil
}

func isLocalUsableDir(raw string) bool {
	dir := strings.TrimSpace(raw)
	if dir == "" || dir == "~" || strings.HasPrefix(dir, "~/") {
		return false
	}
	if runtime.GOOS == "windows" && wscontract.ClassifyPath(dir) == wscontract.PathLinux {
		return false
	}
	return true
}

func (sh *Shell) isForeignGroupContextForLocal(gctx newTabGroupContext) bool {
	if gctx.Host == termcontract.HostWSL || strings.TrimSpace(gctx.WSLDistro) != "" || gctx.IsSSH {
		return true
	}
	envID := strings.TrimSpace(gctx.EnvID)
	if envID != "" {
		if _, isWSL := coreprojects.ParseWSLEnvID(envID); isWSL {
			return true
		}
		if strings.HasPrefix(strings.ToLower(envID), "ssh:") {
			return true
		}
		if env := sh.resolveEnvironmentByID(envID, gctx.WorkspaceDir); env.Kind != coreprojects.EnvKindLocal {
			return true
		}
	}
	if dir := strings.TrimSpace(gctx.WorkspaceDir); dir != "" && !isLocalUsableDir(dir) {
		return true
	}
	return false
}

func (sh *Shell) buildProfileLaunchSpec(
	profile LocalShellProfile,
	scope string,
) (termcontract.SessionLaunchSpec, tabWorkspaceBinding) {
	effScope := sh.normalizeScope(scope)
	spec := termcontract.SessionLaunchSpec{
		Host:    termcontract.HostLocal,
		Shell:   profile.Kind,
		Command: append([]string(nil), profile.Command...),
	}

	var binding tabWorkspaceBinding
	if effScope == newTabScopeGroup {
		gctx := sh.resolveNewTabGroupContext()
		if sh.isForeignGroupContextForLocal(gctx) {
			spec.CWD = firstNonEmptyString(standaloneHomeDir(sh.Settings()), resolveInitialDir(sh.cfg.TerminalDir))
		} else {
			activeCWD := strings.TrimSpace(sh.activeCWD.Peek())
			if !isLocalUsableDir(activeCWD) {
				activeCWD = ""
			}
			cwd := firstNonEmptyString(gctx.WorkspaceDir, activeCWD, resolveInitialDir(sh.cfg.TerminalDir))
			spec.CWD = cwd
			spec.Env = inheritedLocalEnvSlice(cwd, gctx)
			if gctx.ProjectID != "" {
				binding = tabWorkspaceBinding{
					ProjectID:    gctx.ProjectID,
					WorkspaceID:  gctx.WorkspaceID,
					EnvID:        firstNonEmptyString(gctx.EnvID, coreprojects.EnvLocalID),
					WorkspaceDir: cwd,
				}
			}
		}
	} else {
		spec.CWD = firstNonEmptyString(standaloneHomeDir(sh.Settings()), resolveInitialDir(sh.cfg.TerminalDir))
	}
	return spec, binding
}

func (sh *Shell) LaunchProfileTab(
	profile LocalShellProfile,
	scope string,
	replaceBlankID string,
) (string, error) {
	if sh.workspace == nil {
		return "", fmt.Errorf("desktop: workspace unavailable")
	}
	spec, binding := sh.buildProfileLaunchSpec(profile, scope)
	return sh.openAndActivateTerminalTab(spec, binding, replaceBlankID)
}

func (sh *Shell) launchProfileInSplitPane(profile LocalShellProfile, scope string) (string, error) {
	if sh.workspace == nil {
		return "", fmt.Errorf("desktop: workspace unavailable")
	}
	spec, binding := sh.buildProfileLaunchSpec(profile, scope)
	return sh.openTerminalTabInSplit(spec, binding)
}

func (sh *Shell) buildEnvLaunchSpec(
	env rpcv1.Environment,
	scope string,
) (termcontract.SessionLaunchSpec, tabWorkspaceBinding, error) {
	effScope := sh.normalizeScope(scope)
	gctx := sh.resolveNewTabGroupContext()
	ws := rpcv1.Workspace{EnvID: env.ID}
	if effScope == newTabScopeGroup {
		switch env.Kind {
		case coreprojects.EnvKindWSL:
			if gctx.WorkspaceDir != "" {
				ws.Path = gctx.WorkspaceDir
			} else {
				ws.Path = "~"
			}
		case coreprojects.EnvKindSSH:
			if gctx.EnvID == env.ID && gctx.WorkspaceDir != "" {
				ws.Path = gctx.WorkspaceDir
			}
		default:
			ws.Path = firstNonEmptyString(gctx.WorkspaceDir, sh.activeCWD.Peek())
		}
	} else {
		switch env.Kind {
		case coreprojects.EnvKindWSL:
			ws.Path = "~"
		case coreprojects.EnvKindSSH:
			ws.Path = ""
		default:
			ws.Path = standaloneHomeDir(sh.Settings())
		}
	}

	spec, err := sh.buildWorkspaceTerminalSpec(ws, env)
	if err != nil {
		return termcontract.SessionLaunchSpec{}, tabWorkspaceBinding{}, err
	}
	var binding tabWorkspaceBinding
	if effScope == newTabScopeGroup {
		if env.Kind == coreprojects.EnvKindWSL {
			sameDistro := gctx.Host == termcontract.HostWSL &&
				(gctx.WSLDistro == "" || strings.EqualFold(gctx.WSLDistro, env.WSLDistro))
			if sameDistro && len(gctx.LiveEnv) > 0 {
				envMap, _ := ResolveInheritedEnv(ws.Path, termcontract.HostWSL, gctx.LiveEnv, nil)
				spec.Env = envMapToSlice(envMap)
			}
		} else if env.Kind != coreprojects.EnvKindSSH {
			spec.Env = inheritedLocalEnvSlice(spec.CWD, gctx)
		}
		if gctx.ProjectID != "" {
			binding = tabWorkspaceBinding{
				ProjectID:    gctx.ProjectID,
				WorkspaceID:  gctx.WorkspaceID,
				EnvID:        firstNonEmptyString(env.ID, gctx.EnvID, coreprojects.EnvLocalID),
				WorkspaceDir: ws.Path,
			}
		}
	}
	return spec, binding, nil
}

func (sh *Shell) LaunchEnvTab(
	env rpcv1.Environment,
	scope string,
	replaceBlankID string,
) (string, error) {
	if sh.workspace == nil {
		return "", fmt.Errorf("desktop: workspace unavailable")
	}
	spec, binding, err := sh.buildEnvLaunchSpec(env, scope)
	if err != nil {
		return "", err
	}
	return sh.openAndActivateTerminalTab(spec, binding, replaceBlankID)
}

func (sh *Shell) launchEnvInSplitPane(env rpcv1.Environment, scope string) (string, error) {
	if sh.workspace == nil {
		return "", fmt.Errorf("desktop: workspace unavailable")
	}
	spec, binding, err := sh.buildEnvLaunchSpec(env, scope)
	if err != nil {
		return "", err
	}
	return sh.openTerminalTabInSplit(spec, binding)
}

func (sh *Shell) LaunchChatForScope(scope string, replaceBlankID string) string {
	if sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	effScope := sh.normalizeScope(scope)
	var tabID string
	if effScope == newTabScopeGroup {
		gctx := sh.resolveNewTabGroupContext()
		if gctx.ProjectID != "" {
			proj := rpcv1.Project{ID: gctx.ProjectID, DisplayName: gctx.ProjectName}
			ws := rpcv1.Workspace{
				ID:        gctx.WorkspaceID,
				ProjectID: gctx.ProjectID,
				EnvID:     firstNonEmptyString(gctx.EnvID, coreprojects.EnvLocalID),
				Path:      gctx.WorkspaceDir,
			}
			env := sh.resolveEnvironmentByID(ws.EnvID, ws.Path)
			if sh.wb.projectsState != nil {
				if p, ok := sh.wb.projectsState.ProjectByID(gctx.ProjectID); ok {
					proj = p
				}
				if gctx.WorkspaceID != "" {
					if foundWS, foundEnv, ok := sh.lookupWorkspaceEnv(gctx.WorkspaceID); ok {
						ws = foundWS
						env = foundEnv
					}
				}
			}
			if env.Kind == coreprojects.EnvKindSSH {
				if sh.wb.projectsState != nil {
					sh.wb.projectsState.Notice.Set(sh.T(i18n.KeyShellSshWorkspacesUseTerminalCli))
				}
				if termID, err := sh.OpenTerminalTabForWorkspace(proj, ws, env, ""); err == nil && replaceBlankID != "" {
					sh.finishReplaceBlankTab(replaceBlankID, termID)
					sh.bumpTabs()
				}
				return ""
			}
			agent := sh.Settings().EffectiveChatDefaultAgent()
			tabID = sh.OpenChatTabForWorkspace(proj, ws, env, agent, "", "", "")
		}
	}
	if tabID == "" {
		tabID = sh.OpenChatTab("")
	}
	if tabID != "" && replaceBlankID != "" {
		sh.finishReplaceBlankTab(replaceBlankID, tabID)
		sh.bumpTabs()
	}
	return tabID
}

const (
	localWSLProbeCacheTTL = 12 * time.Second
	localWSLProbeTimeout  = 8 * time.Second
)

var (
	sharedWSLEnvsMu    sync.RWMutex
	sharedWSLEnvs      []rpcv1.Environment
	sharedWSLEnvsAt    time.Time
	sharedWSLEnvsValid bool
)

func cachedSharedWSLEnvironments(now time.Time) ([]rpcv1.Environment, time.Time, bool, bool) {
	sharedWSLEnvsMu.RLock()
	defer sharedWSLEnvsMu.RUnlock()
	if !sharedWSLEnvsValid {
		return nil, time.Time{}, false, false
	}
	cp := append([]rpcv1.Environment(nil), sharedWSLEnvs...)
	fresh := now.Sub(sharedWSLEnvsAt) < localWSLProbeCacheTTL
	return cp, sharedWSLEnvsAt, fresh, true
}

func storeSharedWSLEnvironments(envs []rpcv1.Environment, at time.Time) {
	cp := append([]rpcv1.Environment(nil), envs...)
	sharedWSLEnvsMu.Lock()
	sharedWSLEnvs = cp
	sharedWSLEnvsAt = at
	sharedWSLEnvsValid = true
	sharedWSLEnvsMu.Unlock()
}

func wslEnvSlicesEqual(a, b []rpcv1.Environment) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID ||
			a[i].Kind != b[i].Kind ||
			a[i].Label != b[i].Label ||
			a[i].WSLDistro != b[i].WSLDistro ||
			a[i].WSLState != b[i].WSLState ||
			a[i].WSLDefault != b[i].WSLDefault {
			return false
		}
	}
	return true
}

func (sh *Shell) initLocalWSLProbe() {
	if sh == nil {
		return
	}
	if sh.cfg.WSLProbe != nil {
		sh.wslProbe = sh.cfg.WSLProbe
		sh.wslUseShared = false
		return
	}
	if runtime.GOOS != "windows" || !sh.usesLiveLocalWorkspace() {
		return
	}
	sh.wslProbe = coreprojects.NewWSLProbe("", nil)
	sh.wslUseShared = true
	if cached, cachedAt, fresh, ok := cachedSharedWSLEnvironments(time.Now()); ok {
		if sh.localWSLEnvs != nil {
			sh.localWSLEnvs.Set(cached)
		}
		if fresh {
			sh.wslProbeMu.Lock()
			sh.wslProbeAt = cachedAt
			sh.wslProbeValid = true
			sh.wslProbeMu.Unlock()
		}
	}
}

func (sh *Shell) refreshLocalWSLEnvironmentsAsync(force bool) {
	if sh == nil || sh.closed.Load() || sh.wslProbe == nil || sh.localWSLEnvs == nil {
		return
	}
	now := time.Now()
	sh.wslProbeMu.Lock()
	if sh.wslProbeInFly {
		sh.wslProbeMu.Unlock()
		return
	}
	if !force && sh.wslProbeValid && now.Sub(sh.wslProbeAt) < localWSLProbeCacheTTL {
		sh.wslProbeMu.Unlock()
		return
	}
	if !force && sh.wslUseShared {
		if cached, cachedAt, fresh, ok := cachedSharedWSLEnvironments(now); ok && fresh {
			sh.wslProbeAt = cachedAt
			sh.wslProbeValid = true
			sh.wslProbeMu.Unlock()
			sh.postSurfaceUI(func() {
				if sh.localWSLEnvs != nil {
					sh.localWSLEnvs.Set(cached)
				}
			})
			return
		}
	}
	sh.wslProbeInFly = true
	probe := sh.wslProbe
	useShared := sh.wslUseShared
	sh.wslProbeMu.Unlock()

	go func() {
		defer func() {
			sh.wslProbeMu.Lock()
			sh.wslProbeInFly = false
			sh.wslProbeMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), localWSLProbeTimeout)
		defer cancel()
		envs, err := coreprojects.DiscoverWSLEnvironments(ctx, probe, time.Now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			if errors.Is(err, exec.ErrNotFound) && !sh.closed.Load() {
				finished := time.Now()
				sh.wslProbeMu.Lock()
				sh.wslProbeAt = finished
				sh.wslProbeValid = true
				sh.wslProbeMu.Unlock()
				if useShared {
					storeSharedWSLEnvironments(nil, finished)
				}
			}
			return
		}
		if ctx.Err() != nil || sh.closed.Load() {
			return
		}
		cloned := append([]rpcv1.Environment(nil), envs...)
		finished := time.Now()
		sh.wslProbeMu.Lock()
		sh.wslProbeAt = finished
		sh.wslProbeValid = true
		sh.wslProbeMu.Unlock()
		if useShared {
			storeSharedWSLEnvironments(cloned, finished)
		}
		sh.postSurfaceUI(func() {
			if sh.localWSLEnvs != nil {
				sh.localWSLEnvs.Set(cloned)
			}
		})
	}()
}

func (sh *Shell) refreshNewTabEnvironmentsAsync() {
	if sh == nil || sh.closed.Load() {
		return
	}
	sh.refreshLocalWSLEnvironmentsAsync(false)
	if sh.wb != nil && sh.wb.ade != nil && sh.wb.projectsState != nil &&
		sh.wb.ade.DaemonConnected() && !sh.wb.projectsLoaded.Load() &&
		sh.wb.projectsCatalogSeq.Load() == 0 &&
		len(sh.wb.projectsState.Catalog.Peek().Environments) == 0 {
		sh.refreshProjectsCatalog(sh.wb.projectsState.ShowHidden.Peek(), false)
	}
}

func remoteEnvMergeKey(env rpcv1.Environment) string {
	if env.Kind == coreprojects.EnvKindWSL {
		distro := strings.TrimSpace(env.WSLDistro)
		if distro == "" {
			distro, _ = coreprojects.ParseWSLEnvID(env.ID)
		}
		if distro != "" {
			return "wsl:" + strings.ToLower(distro)
		}
	}
	return strings.ToLower(strings.TrimSpace(env.ID))
}

func mergeRemoteEnvironments(catalogEnvs, localWSLEnvs []rpcv1.Environment) []rpcv1.Environment {
	if len(catalogEnvs) == 0 && len(localWSLEnvs) == 0 {
		return nil
	}
	byKey := make(map[string]int, len(catalogEnvs)+len(localWSLEnvs))
	out := make([]rpcv1.Environment, 0, len(catalogEnvs)+len(localWSLEnvs))
	for _, env := range catalogEnvs {
		if env.Kind != coreprojects.EnvKindWSL && env.Kind != coreprojects.EnvKindSSH {
			continue
		}
		key := remoteEnvMergeKey(env)
		if key == "" {
			continue
		}
		if _, exists := byKey[key]; exists {
			continue
		}
		byKey[key] = len(out)
		out = append(out, env)
	}
	for _, env := range localWSLEnvs {
		if env.Kind != coreprojects.EnvKindWSL {
			continue
		}
		key := remoteEnvMergeKey(env)
		if key == "" {
			continue
		}
		if idx, exists := byKey[key]; exists {
			if out[idx].WSLDistro == "" {
				out[idx].WSLDistro = env.WSLDistro
			}
			if out[idx].Label == "" {
				out[idx].Label = env.Label
			}
			if env.WSLState != "" {
				out[idx].WSLState = env.WSLState
			}
			if env.WSLDefault {
				out[idx].WSLDefault = true
			}
			continue
		}
		byKey[key] = len(out)
		out = append(out, env)
	}
	sort.SliceStable(out, func(i, j int) bool {
		wi := out[i].Kind == coreprojects.EnvKindWSL
		wj := out[j].Kind == coreprojects.EnvKindWSL
		if wi != wj {
			return wi
		}
		if wi && out[i].WSLDefault != out[j].WSLDefault {
			return out[i].WSLDefault
		}
		li := strings.ToLower(firstNonEmptyString(out[i].Label, out[i].ID))
		lj := strings.ToLower(firstNonEmptyString(out[j].Label, out[j].ID))
		return li < lj
	})
	return out
}

func (sh *Shell) availableRemoteEnvironments(track bool) []rpcv1.Environment {
	var catalogEnvs []rpcv1.Environment
	if sh.wb != nil && sh.wb.projectsState != nil && sh.wb.projectsState.Catalog != nil {
		if track {
			catalogEnvs = sh.wb.projectsState.Catalog.Get().Environments
		} else {
			catalogEnvs = sh.wb.projectsState.Catalog.Peek().Environments
		}
	}
	var localWSL []rpcv1.Environment
	if sh.localWSLEnvs != nil {
		if track {
			localWSL = sh.localWSLEnvs.Get()
		} else {
			localWSL = sh.localWSLEnvs.Peek()
		}
	}
	return mergeRemoteEnvironments(catalogEnvs, localWSL)
}

func insertInOrderByGroup(order []string, id, gid string, groupOf func(string) string) []string {
	if gid != "" {
		lastIdx := -1
		for i, existing := range order {
			if groupOf(existing) == gid {
				lastIdx = i
			}
		}
		if lastIdx >= 0 {
			pos := lastIdx + 1
			order = append(order, "")
			copy(order[pos+1:], order[pos:])
			order[pos] = id
			return order
		}
	}
	return append(order, id)
}

func (sh *Shell) insertTabInOrder(tabID, groupID string) {
	if strings.TrimSpace(tabID) == "" || tabID == settingsui.TabID {
		return
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	for _, existing := range sh.tabOrder {
		if existing == tabID {
			return
		}
	}
	sh.tabOrder = insertInOrderByGroup(sh.tabOrder, tabID, groupID, sh.tabGroupIDLocked)
}

func (sh *Shell) removeTabFromOrder(tabID string) int {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	for i, id := range sh.tabOrder {
		if id == tabID {
			sh.tabOrder = append(sh.tabOrder[:i], sh.tabOrder[i+1:]...)
			return i
		}
	}
	return -1
}

func (sh *Shell) replaceTabInOrder(oldID, newID string) {
	if strings.TrimSpace(oldID) == "" || strings.TrimSpace(newID) == "" {
		return
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	gid := sh.tabGroupIDLocked(newID)
	cleaned := make([]string, 0, len(sh.tabOrder))
	oldIdx := -1
	hasOtherGroupMember := false
	for _, id := range sh.tabOrder {
		if id == newID {
			continue
		}
		if id == oldID {
			oldIdx = len(cleaned)
			cleaned = append(cleaned, newID)
			continue
		}
		if gid != "" && sh.tabGroupIDLocked(id) == gid {
			hasOtherGroupMember = true
		}
		cleaned = append(cleaned, id)
	}
	if oldIdx < 0 {
		sh.tabOrder = insertInOrderByGroup(cleaned, newID, gid, sh.tabGroupIDLocked)
		return
	}
	if gid != "" && hasOtherGroupMember {
		leftMatches := oldIdx > 0 && sh.tabGroupIDLocked(cleaned[oldIdx-1]) == gid
		rightMatches := oldIdx+1 < len(cleaned) && sh.tabGroupIDLocked(cleaned[oldIdx+1]) == gid
		if !leftMatches && !rightMatches {
			without := append(cleaned[:oldIdx], cleaned[oldIdx+1:]...)
			sh.tabOrder = insertInOrderByGroup(without, newID, gid, sh.tabGroupIDLocked)
			return
		}
	}
	sh.tabOrder = cleaned
}

func (sh *Shell) tabGroupIDLocked(tabID string) string {
	if b, ok := sh.tabWorkspace[tabID]; ok {
		return b.ProjectID
	}
	if strings.HasPrefix(tabID, chatTabPrefix) && sh.chatTabs != nil {
		if entry, _, ok := findChatTab(sh.chatTabs.Peek(), tabID); ok {
			return entry.ProjectID
		}
	}
	if strings.HasPrefix(tabID, blankTabPrefix) && sh.blankTabs != nil {
		if entry, _, ok := findBlankTab(sh.blankTabs.Peek(), tabID); ok {
			return entry.ProjectID
		}
	}
	return ""
}

func (sh *Shell) syncTabOrderLocked(present []string, groupOf func(string) string) []string {
	presentSet := make(map[string]bool, len(present))
	for _, id := range present {
		presentSet[id] = true
	}
	order := make([]string, 0, len(present))
	seen := make(map[string]bool, len(present))
	for _, id := range sh.tabOrder {
		if presentSet[id] && !seen[id] {
			order = append(order, id)
			seen[id] = true
		}
	}
	for _, id := range present {
		if seen[id] {
			continue
		}
		seen[id] = true
		order = insertInOrderByGroup(order, id, groupOf(id), groupOf)
	}
	sh.tabOrder = order
	return append([]string(nil), order...)
}

func (sh *Shell) defaultWorkspaceForProject(projectID string) tabWorkspaceBinding {
	binding := tabWorkspaceBinding{
		ProjectID: projectID,
		EnvID:     coreprojects.EnvLocalID,
	}
	if sh.wb == nil || sh.wb.projectsState == nil || sh.wb.projectsState.Catalog == nil || projectID == "" {
		return binding
	}
	snap := sh.wb.projectsState.Catalog.Peek()
	var fallback *rpcv1.Workspace
	for i := range snap.Workspaces {
		ws := &snap.Workspaces[i]
		if ws.ProjectID != projectID {
			continue
		}
		if ws.ArchivedAt != nil && strings.TrimSpace(*ws.ArchivedAt) != "" {
			continue
		}
		if ws.IsMain {
			binding.WorkspaceID = ws.ID
			binding.EnvID = firstNonEmptyString(ws.EnvID, coreprojects.EnvLocalID)
			binding.WorkspaceDir = ws.Path
			return binding
		}
		if fallback == nil {
			fallback = ws
		}
	}
	if fallback != nil {
		binding.WorkspaceID = fallback.ID
		binding.EnvID = firstNonEmptyString(fallback.EnvID, coreprojects.EnvLocalID)
		binding.WorkspaceDir = fallback.Path
	}
	return binding
}

func (sh *Shell) applyGroupToBinding(b tabWorkspaceBinding, cleanGroup string, hasExisting bool) tabWorkspaceBinding {
	prevGroup := b.ProjectID
	b.ProjectID = cleanGroup
	if !hasExisting || b.WorkspaceID == "" || prevGroup != cleanGroup {
		def := sh.defaultWorkspaceForProject(cleanGroup)
		b.WorkspaceID = def.WorkspaceID
		b.EnvID = def.EnvID
		if def.WorkspaceDir != "" {
			b.WorkspaceDir = def.WorkspaceDir
		}
	}
	return b
}

func (sh *Shell) setTabGroupMembership(tabID, targetGroupID string) {
	cleanGroup := strings.TrimSpace(targetGroupID)
	switch {
	case strings.HasPrefix(tabID, blankTabPrefix):
		if sh.blankTabs == nil {
			return
		}
		entries := append([]blankTabEntry(nil), sh.blankTabs.Peek()...)
		_, idx, ok := findBlankTab(entries, tabID)
		if !ok {
			return
		}
		if cleanGroup == "" {
			entries[idx].ProjectID = ""
			entries[idx].WorkspaceID = ""
			entries[idx].EnvID = ""
			entries[idx].WorkspaceDir = ""
		} else {
			b := sh.applyGroupToBinding(entries[idx].binding(), cleanGroup, true)
			entries[idx].ProjectID = b.ProjectID
			entries[idx].WorkspaceID = b.WorkspaceID
			entries[idx].EnvID = b.EnvID
			entries[idx].WorkspaceDir = b.WorkspaceDir
		}
		sh.blankTabs.Set(entries)

	case strings.HasPrefix(tabID, chatTabPrefix):
		if sh.chatTabs == nil {
			return
		}
		entries := append([]chatTabEntry(nil), sh.chatTabs.Peek()...)
		entry, idx, ok := findChatTab(entries, tabID)
		if !ok || isBotChatSessionID(entry.SessionID) {
			return
		}
		prevEnvID := firstNonEmptyString(entry.EnvID, coreprojects.EnvLocalID)
		if entry.EnvID == "" {
			if b, found := sh.chatSessionBinding(entry.SessionID); found {
				prevEnvID = firstNonEmptyString(b.EnvID, coreprojects.EnvLocalID)
			}
		}
		nextEnvID := coreprojects.EnvLocalID
		if cleanGroup == "" {
			entries[idx].ProjectID = ""
			entries[idx].WorkspaceID = ""
			entries[idx].EnvID = ""
			entries[idx].WorkspaceDir = ""
			sh.chatTabs.Set(entries)
			sh.deleteChatSessionBinding(entry.SessionID)
		} else {
			b := sh.applyGroupToBinding(tabWorkspaceBinding{
				ProjectID:    entries[idx].ProjectID,
				WorkspaceID:  entries[idx].WorkspaceID,
				EnvID:        entries[idx].EnvID,
				WorkspaceDir: entries[idx].WorkspaceDir,
			}, cleanGroup, true)
			entries[idx].ProjectID = b.ProjectID
			entries[idx].WorkspaceID = b.WorkspaceID
			entries[idx].EnvID = b.EnvID
			entries[idx].WorkspaceDir = b.WorkspaceDir
			sh.chatTabs.Set(entries)
			sh.setChatSessionBinding(entry.SessionID, b)
			nextEnvID = firstNonEmptyString(b.EnvID, coreprojects.EnvLocalID)
		}
		sh.syncOpenChatsToSidebar()
		if prevEnvID != nextEnvID {
			if sess := sh.ChatSessionForTab(tabID); sess != nil {
				if sess.EnvID != nil {
					sess.EnvID.Set(nextEnvID)
				}
				sess.Models.Set(nil)
				if sess.ModelsEnvID != nil {
					sess.ModelsEnvID.Set("")
				}
				sh.fetchChatModelsAsync(sess, sess.AgentID.Peek(), false, false)
			}
		}

	default:
		b, ok := sh.terminalTabBinding(tabID)
		if cleanGroup == "" {
			if ok {
				sh.deleteTerminalTabBinding(tabID)
			}
			return
		}
		sh.setTerminalTabBinding(tabID, sh.applyGroupToBinding(b, cleanGroup, ok))
	}
}

func (sh *Shell) collectPresentNonSettingsIDs() []string {
	var present []string
	if sh.workspace == nil {
		present = append(present, "legacy")
	} else {
		for _, tab := range sh.workspace.Tabs() {
			present = append(present, tab.ID)
		}
	}
	if sh.chatTabs != nil {
		for _, c := range sh.chatTabs.Peek() {
			present = append(present, c.ID)
		}
	}
	if sh.blankTabs != nil {
		for _, b := range sh.blankTabs.Peek() {
			present = append(present, b.ID)
		}
	}
	if sh.FactoryTabOpen() {
		present = append(present, factoryTabID)
	}
	return present
}

func (sh *Shell) MoveTab(tabID string, targetIndex int, targetGroupID string) {
	if strings.TrimSpace(tabID) == "" || tabID == settingsui.TabID {
		return
	}
	present := sh.collectPresentNonSettingsIDs()
	sh.mu.Lock()
	order := sh.syncTabOrderLocked(present, sh.tabGroupIDLocked)
	sh.mu.Unlock()

	found := false
	for _, id := range order {
		if id == tabID {
			found = true
			break
		}
	}
	if !found {
		return
	}

	sh.setTabGroupMembership(tabID, targetGroupID)

	sh.mu.Lock()
	rest := make([]string, 0, len(sh.tabOrder)-1)
	for _, id := range sh.tabOrder {
		if id != tabID {
			rest = append(rest, id)
		}
	}
	idx := targetIndex
	if idx < 0 {
		idx = 0
	}
	if idx > len(rest) {
		idx = len(rest)
	}

	cleanGroup := strings.TrimSpace(targetGroupID)
	firstG, lastG := -1, -1
	if cleanGroup != "" {
		for i, id := range rest {
			if sh.tabGroupIDLocked(id) == cleanGroup {
				if firstG < 0 {
					firstG = i
				}
				lastG = i
			}
		}
	}
	if firstG >= 0 {
		idx = min(max(idx, firstG), lastG+1)
	} else {
		idx = snapOutOfSplitGroup(rest, idx, sh.tabGroupIDLocked)
	}

	next := make([]string, 0, len(rest)+1)
	next = append(next, rest[:idx]...)
	next = append(next, tabID)
	next = append(next, rest[idx:]...)
	sh.tabOrder = next
	sh.mu.Unlock()

	sh.syncActiveContextFromCurrentTab(false)
	sh.bumpTabs()
}

func snapOutOfSplitGroup(rest []string, idx int, groupOf func(string) string) int {
	if idx <= 0 || idx >= len(rest) {
		return idx
	}
	leftG := groupOf(rest[idx-1])
	rightG := groupOf(rest[idx])
	if leftG == "" || leftG != rightG {
		return idx
	}
	firstG := idx - 1
	for firstG > 0 && groupOf(rest[firstG-1]) == leftG {
		firstG--
	}
	lastG := idx
	for lastG+1 < len(rest) && groupOf(rest[lastG+1]) == leftG {
		lastG++
	}
	if idx-firstG < (lastG+1)-idx {
		return firstG
	}
	return lastG + 1
}

func (sh *Shell) newTabPreviewSummary(scope string) (string, []string) {
	if scope == newTabScopeStandalone {
		home := standaloneHomeDir(sh.Settings())
		return compactHomePath(home), nil
	}
	gctx := sh.resolveNewTabGroupContext()
	cwd := firstNonEmptyString(gctx.WorkspaceDir, sh.activeCWD.Peek(), resolveInitialDir(sh.cfg.TerminalDir))
	_, badges := ResolveInheritedEnv(cwd, gctx.Host, gctx.LiveEnv, nil)
	label := compactHomePath(cwd)
	if gctx.ProjectName != "" {
		if label != "" {
			label = gctx.ProjectName + " · " + label
		} else {
			label = gctx.ProjectName
		}
	}
	return label, badges
}

func compactHomePath(p string) string {
	clean := strings.TrimSpace(p)
	if clean == "" {
		return "~"
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		normClean := filepath.Clean(clean)
		normHome := filepath.Clean(home)
		if strings.EqualFold(normClean, normHome) {
			return "~"
		}
		prefix := normHome + string(filepath.Separator)
		if len(normClean) > len(prefix) && strings.EqualFold(normClean[:len(prefix)], prefix) {
			return "~" + string(filepath.Separator) + normClean[len(prefix):]
		}
	}
	return clean
}

func (sh *Shell) renderBlankTabPane(tokens kit.Tokens, tabID string) {
	sh.renderBlankPaneBody(tokens, tabID, false)
}

func (sh *Shell) renderSplitBlankPane(tokens kit.Tokens) {
	sh.renderBlankPaneBody(tokens, "", true)
}

func (sh *Shell) renderBlankPaneBody(tokens kit.Tokens, tabID string, inSplit bool) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Overflow(s.Scroll),
		s.Background(kit.Color(p.Raw.Background)),
		s.Padding(24, 24),
	).Children(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(440),
			s.NoShrink(true),
			s.Gap(20),
		).Children(func() {
			ui.Dynamic(func() {
				scope := sh.newTabScope.Get()
				_ = sh.tabsRev.Get()
				remoteEnvs := sh.availableRemoteEnvironments(true)
				ui.Untrack(func() struct{} {
					sh.renderBlankTabContent(tokens, tabID, scope, sep, remoteEnvs, inSplit)
					return struct{}{}
				})
			})
		})
	})
}

func blankProfileMeta(prof LocalShellProfile) string {
	switch prof.ID {
	case "pwsh", "powershell", "cmd", "custom":
		return prof.ID
	case "git-bash":
		return "bash"
	default:
		return string(prof.Kind)
	}
}

func remoteEnvIcon(kind string) string {
	if kind == coreprojects.EnvKindSSH {
		return icons.ExternalLink
	}
	return icons.Terminal
}

func blankEnvMeta(env rpcv1.Environment) string {
	if env.Kind == coreprojects.EnvKindSSH {
		if env.SSHConfig != nil {
			host := strings.TrimSpace(env.SSHConfig.Host)
			if host != "" && !strings.EqualFold(host, env.Label) {
				return "SSH · " + host
			}
		}
		return "SSH"
	}
	if env.Kind == coreprojects.EnvKindWSL {
		return "WSL 2"
	}
	badge := projects.EnvBadgeLabel(env)
	if strings.EqualFold(badge, env.Label) {
		return ""
	}
	return badge
}

func (sh *Shell) renderBlankScopeTab(
	tokens kit.Tokens,
	label string,
	selected bool,
	onSelect func(),
) {
	p := tokens.Palette
	fg := kit.Color(p.TextHint)
	weight := s.Regular
	if selected {
		fg = kit.Color(p.TextMain)
		weight = s.Medium
	}
	ui.ButtonBase().Role(ui.RoleTab).Label(label).AccessSelected(func() bool { return selected }).OnClick(onSelect).Style(
		s.Position(s.Relative),
		s.Height(30),
		s.Padding(0, 2),
		s.Align(s.Center),
		s.Background(s.Transparent),
		s.TextColor(fg),
		s.Hover(s.TextColor(kit.Color(p.TextMain))),
		kit.HoverColorMotion(),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		ui.Text(label).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(kit.CompactFontSize(tokens.UIFont)),
			s.FontWeight(weight),
			s.NoWrap(true),
		)
		if selected {
			ui.Box().IgnoreInput(true).Style(
				s.Position(s.Absolute),
				s.Left(0),
				s.Right(0),
				s.Bottom(0),
				s.Height(2),
				s.Background(kit.Color(p.UIAccentFill())),
				kit.MatchedSlideFor(blankScopeIndicatorMatch{}, label, true),
			)
		}
	})
}

type blankScopeIndicatorMatch struct{}

func (sh *Shell) renderBlankTabContent(
	tokens kit.Tokens,
	tabID, scope string,
	sep float32,
	remoteEnvs []rpcv1.Environment,
	inSplit bool,
) {
	p := tokens.Palette
	st := sh.Settings()
	profiles := DetectLocalShellProfiles(st)
	summary, badges := sh.newTabPreviewSummary(scope)

	sub := summary
	if scope == newTabScopeStandalone {
		sub = summary + " · " + sh.T(i18n.KeyShellCleanDefaultEnvironment)
	} else if len(badges) > 0 {
		sub = summary + " · " + strings.Join(badges, " · ")
	}

	ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Terminal, 22)
				})
				ui.Text("NeoWarp").Role(ui.RoleHeading).Level(1).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(tokens.UIFont.Size+4),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.NoWrap(true),
				)
			})
			ui.Text(sub).Style(
				kit.MonoMicroAttrs(tokens, sub),
				s.TextColor(kit.Color(p.TextSub)),
				s.MaxWidth(440),
				s.SingleLine(true),
			)
		})

		ui.Row().Style(s.Align(s.Center), s.Gap(18)).Children(func() {
			sh.renderBlankScopeTab(
				tokens,
				sh.T(i18n.KeyShellCurrentGroupInheritEnv),
				scope == newTabScopeGroup,
				func() { sh.SetNewTabScope(newTabScopeGroup) },
			)
			sh.renderBlankScopeTab(
				tokens,
				sh.T(i18n.KeyShellStandalone2),
				scope == newTabScopeStandalone,
				func() { sh.SetNewTabScope(newTabScopeStandalone) },
			)
		})
	})

	sh.renderBlankSection(tokens, sh.T(i18n.KeyShellLocalShells), sep, func() {
		for _, prof := range profiles {
			item := prof
			label := item.Label
			if item.ID == "custom" {
				label = sh.T(i18n.KeyShellCustomShell)
			}
			sh.renderBlankLaunchRow(tokens, icons.Terminal, label, blankProfileMeta(item), func() {
				if inSplit {
					_, _ = sh.launchProfileInSplitPane(item, sh.NewTabScope())
					return
				}
				_, _ = sh.LaunchProfileTab(item, sh.NewTabScope(), tabID)
			})
		}
	})

	if len(remoteEnvs) > 0 {
		sh.renderBlankSection(tokens, sh.T(i18n.KeyShellEnvironments), sep, func() {
			for _, env := range remoteEnvs {
				item := env
				sh.renderBlankLaunchRow(
					tokens,
					remoteEnvIcon(item.Kind),
					firstNonEmptyString(item.Label, item.ID),
					blankEnvMeta(item),
					func() {
						if inSplit {
							_, _ = sh.launchEnvInSplitPane(item, sh.NewTabScope())
							return
						}
						_, _ = sh.LaunchEnvTab(item, sh.NewTabScope(), tabID)
					},
				)
			}
		})
	}

	sh.renderBlankSection(tokens, sh.T(i18n.KeyShellWorkspace), sep, func() {
		sh.renderBlankLaunchRow(tokens, icons.Agent, sh.tr.T(i18n.KeyChatNewTab), "", func() {
			if inSplit {
				sh.openSplitChatWithDir("", sh.SplitDirection(), false)
				return
			}
			sh.LaunchChatForScope(sh.NewTabScope(), tabID)
		})
		sh.renderBlankLaunchRow(tokens, icons.Project, sh.T(i18n.KeyShellNewWorkspace), "Ctrl+Shift+N", func() {
			gctx := sh.resolveNewTabGroupContext()
			sh.OpenNewWorkspaceDialog(gctx.ProjectID, gctx.EnvID)
		})
		sh.renderBlankLaunchRow(tokens, icons.Search, sh.tr.T(i18n.KeyPaletteTitle), "Ctrl+Shift+P", func() {
			sh.OpenCommandPalette()
		})
	})
}

func (sh *Shell) renderBlankSection(tokens kit.Tokens, title string, sep float32, body func()) {
	p := tokens.Palette
	ui.Column().Style(
		s.Width(s.Fill),
		s.Gap(4),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(10),
			s.Padding(0, 8, 4, 8),
		).Children(func() {
			ui.Text(title).Style(
				kit.MonoMicroAttrs(tokens, title),
				s.TextColor(kit.Color(p.TextHint)),
				s.NoWrap(true),
			)
			ui.Box().Style(
				s.Grow(1),
				s.Height(sep),
				s.Background(kit.Color(p.Outline)),
			)
		})
		ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(body)
	})
}

func (sh *Shell) renderBlankLaunchRow(
	tokens kit.Tokens,
	iconName, title, meta string,
	onClick func(),
) {
	p := tokens.Palette
	hoverBg := kit.Color(p.Surface1)
	if !p.Raw.IsLight {
		hoverBg = kit.Color(p.Surface2)
	}
	ui.ButtonBase().Label(title).OnClick(onClick).Style(
		s.Width(s.Fill),
		s.Height(34),
		s.Padding(0, 8),
		s.Gap(10),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.Hover(s.Background(hoverBg)),
		s.Pressed(s.Background(kit.Color(p.Surface3))),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(10), s.MinWidth(0), s.Shrink(1)).Children(func() {
			if iconName != "" {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(iconName, kit.IconSizeControl)
				})
			}
			ui.Text(title).Style(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.FontWeight(s.Regular),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
		})
		if meta != "" {
			ui.Text(meta).Style(
				kit.MonoMicroAttrs(tokens, meta),
				s.TextColor(kit.Color(p.TextHint)),
				s.NoWrap(true),
				s.NoShrink(true),
			)
		}
	})
}

func (sh *Shell) renderNewTabMenuContent(tokens kit.Tokens, panel ui.Element) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)

	panel.Role(ui.RoleMenu).Label("New tab menu").Style(
		s.Width(312),
		s.ZIndex(50),
		s.Padding(6),
		s.Gap(2),
		s.Radius(kit.RadiusLG),
		s.Background(kit.ElevatedSurface(p)),
		s.BorderWidth(sep),
		s.BorderColor(kit.PopoverBorder(p)),
		kit.PopoverShadow(p),
		kit.PopoverMotion(ui.SideBottom, s.Start),
	)
	panel.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Key == ui.KeyEscape && ev.Mods == 0 {
			sh.newMenuOpen.Set(false)
			return true
		}
		return false
	})

	ui.Dynamic(func() {
		scope := sh.newTabScope.Get()
		_ = sh.tabsRev.Get()
		ui.Untrack(func() struct{} {
			summary, badges := sh.newTabPreviewSummary(scope)
			previewLine := summary
			if len(badges) > 0 {
				previewLine = summary + " · " + strings.Join(badges, " ")
			}
			ui.Column().Style(s.Width(s.Fill), s.Padding(4, 4, 2, 4), s.Gap(4)).Children(func() {
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   tokens,
					Label:    sh.T(i18n.KeyShellNewTabScope),
					Selected: scope,
					Compact:  true,
					Options: []kit.SegmentedOption{
						{ID: newTabScopeGroup, Label: sh.T(i18n.KeyShellCurrentGroup)},
						{ID: newTabScopeStandalone, Label: sh.T(i18n.KeyShellStandalone)},
					},
					OnSelect: func(id string) {
						sh.SetNewTabScope(id)
					},
				})
				ui.Text(previewLine).Style(
					kit.MonoMicroAttrs(tokens, previewLine),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			})
			return struct{}{}
		})
	})

	renderMenuSeparator(tokens)
	renderMenuSectionHeader(tokens, sh.T(i18n.KeyShellLocalShells))
	for _, prof := range DetectLocalShellProfiles(sh.Settings()) {
		item := prof
		label := item.Label
		if item.ID == "custom" {
			label = sh.T(i18n.KeyShellCustomShell)
		}
		sh.renderMenuItem(tokens, icons.Terminal, label, "", func() {
			_, _ = sh.LaunchProfileTab(item, sh.NewTabScope(), sh.ActiveBlankTabID())
		})
	}

	ui.Dynamic(func() {
		remoteEnvs := sh.availableRemoteEnvironments(true)
		if len(remoteEnvs) == 0 {
			return
		}
		ui.Untrack(func() struct{} {
			ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
				renderMenuSeparator(tokens)
				renderMenuSectionHeader(tokens, "WSL / SSH")
				for _, env := range remoteEnvs {
					item := env
					label := firstNonEmptyString(item.Label, item.ID)
					sh.renderMenuItem(tokens, remoteEnvIcon(item.Kind), label, blankEnvMeta(item), func() {
						_, _ = sh.LaunchEnvTab(item, sh.NewTabScope(), sh.ActiveBlankTabID())
					})
				}
			})
			return struct{}{}
		})
	})

	renderMenuSeparator(tokens)
	renderMenuSectionHeader(tokens, sh.T(i18n.KeyShellAiTabs))
	sh.renderMenuItem(tokens, icons.Plus, sh.T(i18n.KeyShellNewBlankTab), "", func() {
		sh.OpenBlankTab()
	})
	if sh.winMgr != nil {
		sh.renderMenuItem(tokens, icons.ExternalLink, sh.T(i18n.KeyShellNewWindow), "", func() {
			sh.OpenNewWindow()
		})
	}
	sh.renderMenuItem(tokens, icons.Agent, sh.tr.T(i18n.KeyChatNewTab), "", func() {
		sh.LaunchChatForScope(sh.NewTabScope(), sh.ActiveBlankTabID())
	})
	sh.renderMenuItem(tokens, icons.Project, sh.T(i18n.KeyShellNewWorkspace), "Ctrl+Shift+N", func() {
		gctx := sh.resolveNewTabGroupContext()
		sh.OpenNewWorkspaceDialog(gctx.ProjectID, gctx.EnvID)
	})

	renderMenuSeparator(tokens)
	renderMenuSectionHeader(tokens, sh.T(i18n.KeyShellSplit))
	sh.renderMenuItem(tokens, icons.Split, sh.T(i18n.KeySplitsVertical), sh.shortcutFor(config.ActionSplitV), func() {
		_, _ = sh.SplitActivePane(context.Background(), termcontract.SplitHorizontal)
	})
	sh.renderMenuItem(tokens, icons.SplitVertical, sh.T(i18n.KeySplitsHorizontal), sh.shortcutFor(config.ActionSplitH), func() {
		_, _ = sh.SplitActivePane(context.Background(), termcontract.SplitVertical)
	})
	sh.renderMenuItem(tokens, icons.Split, sh.tr.T(i18n.KeyChatSplitRight), "", func() {
		sh.OpenSplitChat("")
	})
	ui.Dynamic(func() {
		_ = sh.mode.Get()
		_ = sh.activeChatTab.Get()
		_ = sh.activeBlankTab.Get()
		_ = sh.settingsState.Active.Get()
		_ = sh.tabsRev.Get()
		canSwap := sh.CanSwapSplitPanes()
		if !canSwap {
			return
		}
		ui.Untrack(func() struct{} {
			sh.renderMenuItem(tokens, icons.Swap, sh.tr.T(i18n.KeySplitsSwapPanes), "", func() {
				sh.SwapSplitPanes()
			})
			return struct{}{}
		})
	})
}

func renderMenuSectionHeader(tokens kit.Tokens, label string) {
	ui.Text(label).Style(
		kit.MonoMicroAttrs(tokens, label),
		s.TextColor(kit.Color(tokens.Palette.TextSub)),
		s.Padding(4, 10, 2, 10),
	)
}
