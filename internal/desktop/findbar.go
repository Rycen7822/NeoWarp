package desktop

import (
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/egoist/mygo/plugins/terminal"
)

// OpenFind opens the native terminal FindBar and focuses its search field.
func (sh *Shell) OpenFind() {
	if !sh.hasTerminalVisible() {
		sh.mode.Set(ModeSplit)
	}
	sh.findState.SetOpen(true)
}

// CloseFind closes the native terminal FindBar, ends active terminal search
// highlights, and returns focus to the active terminal view when mounted.
func (sh *Shell) CloseFind() {
	if term := sh.Terminal(); term != nil {
		term.EndSearch()
	}
	sh.findState.SetOpen(false)
	sh.findStatus.Set(terminal.SearchStatus{})
	sh.findState.SetMatch(kit.FindMatchState{})
	if sh.focusTerm != nil {
		sh.focusTerm()
	}
}

// ToggleFind opens or closes the native terminal FindBar.
func (sh *Shell) ToggleFind() {
	if sh.findState.IsOpen() {
		sh.CloseFind()
		return
	}
	sh.OpenFind()
}

// SetFindQuery updates the FindBar query text and triggers terminal.Search.
func (sh *Shell) SetFindQuery(query string) {
	sh.findState.SetQuery(query)
	sh.applyFindQuery(query)
}

// FindNext selects the next (older) match in the active terminal scrollback.
func (sh *Shell) FindNext() {
	term := sh.Terminal()
	if term == nil || !sh.findState.IsOpen() || sh.findState.Query.Peek() == "" {
		return
	}
	term.SearchNext()
	sh.syncSearchStatus(term.SearchStatus())
}

// FindPrevious selects the previous (newer) match in the active terminal scrollback.
func (sh *Shell) FindPrevious() {
	term := sh.Terminal()
	if term == nil || !sh.findState.IsOpen() || sh.findState.Query.Peek() == "" {
		return
	}
	term.SearchPrevious()
	sh.syncSearchStatus(term.SearchStatus())
}

// HandleSearchStatus updates the reactive search status from terminal OnSearch.
func (sh *Shell) HandleSearchStatus(st terminal.SearchStatus) {
	sh.syncSearchStatus(st)
}

// FindOpen reports whether the terminal FindBar is currently open.
func (sh *Shell) FindOpen() bool {
	return sh.findState.IsOpen()
}

// FindStatus returns the latest terminal SearchStatus observed by the FindBar.
func (sh *Shell) FindStatus() terminal.SearchStatus {
	return sh.findStatus.Peek()
}

func (sh *Shell) syncSearchStatus(st terminal.SearchStatus) {
	sh.findStatus.Set(st)
	sh.findState.SetMatch(kit.FindMatchState{
		Current:   st.Selected,
		Total:     st.Total,
		Searching: st.Searching,
	})
}

func (sh *Shell) applyFindQuery(query string) {
	term := sh.Terminal()
	if term == nil {
		return
	}
	if query == "" {
		term.EndSearch()
		sh.syncSearchStatus(terminal.SearchStatus{})
		return
	}
	term.Search(query)
	sh.syncSearchStatus(term.SearchStatus())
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
		RenderPrev:    func() { icons.Render(icons.ChevronUp, 12) },
		RenderNext:    func() { icons.Render(icons.ChevronDown, 12) },
		RenderClose:   func() { icons.Render(icons.Close, 12) },
		OnQueryChange: func(q string, _, _ bool) { sh.applyFindQuery(q) },
		OnNext:        sh.FindNext,
		OnPrev:        sh.FindPrevious,
		OnClose:       sh.CloseFind,
	})
}
