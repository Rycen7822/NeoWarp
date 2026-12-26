package desktop

import (
	"runtime"
	"sync"
	"weak"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/egoist/mygo/plugins/terminal"
)

type findSearchOwner struct {
	sessionID string
	term      weak.Pointer[terminal.Terminal]
}

var (
	findOwnersMu sync.Mutex
	findOwners   = make(map[weak.Pointer[Shell]]*findSearchOwner)
)

func cleanupFindOwner(wp weak.Pointer[Shell]) {
	findOwnersMu.Lock()
	delete(findOwners, wp)
	findOwnersMu.Unlock()
}

func (sh *Shell) getFindOwner() (string, *terminal.Terminal) {
	if sh == nil {
		return "", nil
	}
	wp := weak.Make(sh)
	findOwnersMu.Lock()
	owner := findOwners[wp]
	var sid string
	var term *terminal.Terminal
	if owner != nil {
		sid = owner.sessionID
		term = owner.term.Value()
	}
	findOwnersMu.Unlock()
	return sid, term
}

func (sh *Shell) setFindOwner(sessionID string, term *terminal.Terminal) {
	if sh == nil {
		return
	}
	wp := weak.Make(sh)
	findOwnersMu.Lock()
	owner := findOwners[wp]
	created := false
	if owner == nil {
		owner = &findSearchOwner{}
		findOwners[wp] = owner
		created = true
	}
	owner.sessionID = sessionID
	if term != nil {
		owner.term = weak.Make(term)
	} else {
		owner.term = weak.Pointer[terminal.Terminal]{}
	}
	findOwnersMu.Unlock()
	if created {
		runtime.AddCleanup(sh, cleanupFindOwner, wp)
	}
}

func (sh *Shell) clearFindOwner() (string, *terminal.Terminal) {
	if sh == nil {
		return "", nil
	}
	wp := weak.Make(sh)
	findOwnersMu.Lock()
	owner := findOwners[wp]
	var sid string
	var term *terminal.Terminal
	if owner != nil {
		sid = owner.sessionID
		term = owner.term.Value()
		owner.sessionID = ""
		owner.term = weak.Pointer[terminal.Terminal]{}
	}
	findOwnersMu.Unlock()
	return sid, term
}

func (sh *Shell) activeFindTarget() (string, *terminal.Terminal) {
	if sh == nil || sh.workspace == nil {
		return "", nil
	}
	if paneID := sh.workspace.ActivePaneID(); paneID != "" {
		if sess := sh.workspace.SessionForPane(paneID); sess != nil {
			return sess.ID(), sess.Terminal()
		}
	}
	return "", sh.workspace.ActiveTerminal()
}

func (sh *Shell) OpenFind() {
	if !sh.hasTerminalVisible() {
		sh.mode.Set(ModeSplit)
	}
	curSID, curTerm := sh.activeFindTarget()
	if prevSID, prevTerm := sh.getFindOwner(); prevTerm != nil && (prevTerm != curTerm || (prevSID != "" && curSID != "" && prevSID != curSID)) {
		prevTerm.EndSearch()
		sh.clearFindOwner()
		sh.syncSearchStatus(terminal.SearchStatus{})
	}
	sh.findState.SetOpen(true)
}

func (sh *Shell) CloseFind() {
	_, prevTerm := sh.clearFindOwner()
	if prevTerm != nil {
		prevTerm.EndSearch()
	}
	if curTerm := sh.Terminal(); curTerm != nil && curTerm != prevTerm {
		curTerm.EndSearch()
	}
	sh.findState.SetOpen(false)
	sh.findState.SetMatch(kit.FindMatchState{})
	sh.focusActiveTerminal()
}

func (sh *Shell) ToggleFind() {
	if sh.findState.IsOpen() {
		sh.CloseFind()
		return
	}
	sh.OpenFind()
}

func (sh *Shell) SetFindQuery(query string) {
	sh.findState.SetQuery(query)
	sh.applyFindQuery(query)
}

func (sh *Shell) FindNext() {
	sh.stepFindMatch(false)
}

func (sh *Shell) FindPrevious() {
	sh.stepFindMatch(true)
}

func (sh *Shell) stepFindMatch(prev bool) {
	curSID, curTerm := sh.activeFindTarget()
	if curTerm == nil || !sh.findState.IsOpen() {
		return
	}
	query := sh.findState.Query.Peek()
	if query == "" {
		return
	}
	prevSID, prevTerm := sh.getFindOwner()
	if prevTerm != curTerm || (prevSID != "" && curSID != "" && prevSID != curSID) {
		if prevTerm != nil && prevTerm != curTerm {
			prevTerm.EndSearch()
		}
		sh.setFindOwner(curSID, curTerm)
		curTerm.Search(query)
		sh.syncSearchStatus(curTerm.SearchStatus())
		return
	}
	if prev {
		curTerm.SearchPrevious()
	} else {
		curTerm.SearchNext()
	}
	sh.syncSearchStatus(curTerm.SearchStatus())
}

func (sh *Shell) SyncFindActivePane() {
	if sh == nil {
		return
	}
	prevSID, prevTerm := sh.getFindOwner()
	if !sh.hasTerminalVisible() {
		if prevTerm != nil {
			prevTerm.EndSearch()
		}
		if prevTerm != nil || prevSID != "" {
			sh.clearFindOwner()
			sh.syncSearchStatus(terminal.SearchStatus{})
		}
		return
	}
	curSID, curTerm := sh.activeFindTarget()
	if prevTerm == curTerm && prevSID == curSID {
		return
	}
	if prevTerm != nil && prevTerm != curTerm {
		prevTerm.EndSearch()
	}
	if !sh.findState.IsOpen() || curTerm == nil {
		sh.clearFindOwner()
		sh.syncSearchStatus(terminal.SearchStatus{})
		return
	}
	if query := sh.findState.Query.Peek(); query != "" {
		sh.setFindOwner(curSID, curTerm)
		curTerm.Search(query)
		sh.syncSearchStatus(curTerm.SearchStatus())
		return
	}
	sh.clearFindOwner()
	sh.syncSearchStatus(terminal.SearchStatus{})
}

func (sh *Shell) HandleSearchStatusForSession(sessionID string, st terminal.SearchStatus) {
	if sh == nil || !sh.findState.IsOpen() {
		return
	}
	ownerSID, ownerTerm := sh.getFindOwner()
	curSID, curTerm := sh.activeFindTarget()
	if ownerSID != "" {
		if sessionID != ownerSID {
			return
		}
		if curSID != "" && ownerSID != curSID {
			return
		}
	} else if sessionID != "" && curSID != "" && sessionID != curSID {
		return
	}
	if ownerTerm != nil && curTerm != nil && ownerTerm != curTerm {
		return
	}
	sh.syncSearchStatus(st)
}

func (sh *Shell) HandleSearchStatus(st terminal.SearchStatus) {
	if sh == nil || !sh.findState.IsOpen() {
		return
	}
	_, ownerTerm := sh.getFindOwner()
	_, curTerm := sh.activeFindTarget()
	if ownerTerm != nil && curTerm != nil && ownerTerm != curTerm {
		return
	}
	sh.syncSearchStatus(st)
}

func (sh *Shell) FindOpen() bool {
	return sh.findState.IsOpen()
}

func (sh *Shell) syncSearchStatus(st terminal.SearchStatus) {
	sh.findState.SetMatch(kit.FindMatchState{
		Current:   st.Selected,
		Total:     st.Total,
		Searching: st.Searching,
	})
}

func (sh *Shell) applyFindQuery(query string) {
	curSID, curTerm := sh.activeFindTarget()
	_, prevTerm := sh.getFindOwner()
	if prevTerm != nil && prevTerm != curTerm {
		prevTerm.EndSearch()
	}
	if curTerm == nil {
		sh.clearFindOwner()
		sh.syncSearchStatus(terminal.SearchStatus{})
		return
	}
	if query == "" {
		curTerm.EndSearch()
		sh.clearFindOwner()
		sh.syncSearchStatus(terminal.SearchStatus{})
		return
	}
	sh.setFindOwner(curSID, curTerm)
	curTerm.Search(query)
	sh.syncSearchStatus(curTerm.SearchStatus())
}

func (sh *Shell) renderFindBar(tokens kit.Tokens) {
	kit.FindBar(kit.FindBarProps{
		Tokens:        tokens,
		State:         sh.findState,
		Label:         sh.tr.T(i18n.KeyFindTitle),
		Placeholder:   sh.tr.T(i18n.KeyFindPlaceholder),
		CaseLabel:     sh.tr.T(i18n.KeyFindCaseSensitive),
		RegexLabel:    sh.tr.T(i18n.KeyFindRegex),
		PrevLabel:     sh.tr.T(i18n.KeyFindPrevious),
		NextLabel:     sh.tr.T(i18n.KeyFindNext),
		CloseLabel:    sh.tr.T(i18n.KeyFindClose),
		RenderPrev:    func() { icons.Render(icons.ChevronUp, kit.IconSizeControl) },
		RenderNext:    func() { icons.Render(icons.ChevronDown, kit.IconSizeControl) },
		RenderClose:   func() { icons.Render(icons.Close, kit.IconSizeControl) },
		OnQueryChange: func(q string, _, _ bool) { sh.applyFindQuery(q) },
		OnNext:        sh.FindNext,
		OnPrev:        sh.FindPrevious,
		OnClose:       sh.CloseFind,
	})
}
