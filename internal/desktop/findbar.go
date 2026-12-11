package desktop

import (
	"fmt"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func isFindShortcut(mods ui.Modifiers, key ui.Key) bool {
	return key == ui.KeyF && mods == ui.Cmd
}

// OpenFind opens the native terminal FindBar and focuses its search field.
func (sh *Shell) OpenFind() {
	if !sh.hasTerminalVisible() {
		sh.mode.Set(ModeSplit)
	}
	wasOpen := sh.findOpen.Peek()
	sh.findOpen.Set(true)
	if wasOpen && sh.focusFind != nil {
		sh.focusFind()
	}
}

// CloseFind closes the native terminal FindBar, ends active terminal search
// highlights, and returns focus to the terminal view when mounted.
func (sh *Shell) CloseFind() {
	if sh.term != nil {
		sh.term.EndSearch()
	}
	sh.findOpen.Set(false)
	sh.findStatus.Set(terminal.SearchStatus{})
	if sh.focusTerm != nil {
		sh.focusTerm()
	}
}

// ToggleFind opens or closes the native terminal FindBar.
func (sh *Shell) ToggleFind() {
	if sh.findOpen.Peek() {
		sh.CloseFind()
		return
	}
	sh.OpenFind()
}

// SetFindQuery updates the FindBar query text and triggers terminal.Search.
func (sh *Shell) SetFindQuery(query string) {
	sh.findQuery.Set(query)
	sh.applyFindQuery(query)
}

// FindNext selects the next (older) match in the terminal scrollback.
func (sh *Shell) FindNext() {
	if sh.term == nil || !sh.findOpen.Peek() || sh.findQuery.Peek() == "" {
		return
	}
	sh.term.SearchNext()
	sh.findStatus.Set(sh.term.SearchStatus())
}

// FindPrevious selects the previous (newer) match in the terminal scrollback.
func (sh *Shell) FindPrevious() {
	if sh.term == nil || !sh.findOpen.Peek() || sh.findQuery.Peek() == "" {
		return
	}
	sh.term.SearchPrevious()
	sh.findStatus.Set(sh.term.SearchStatus())
}

// HandleSearchStatus updates the reactive search status from terminal OnSearch.
func (sh *Shell) HandleSearchStatus(st terminal.SearchStatus) {
	sh.findStatus.Set(st)
}

// FindOpen reports whether the terminal FindBar is currently open.
func (sh *Shell) FindOpen() bool {
	return sh.findOpen.Peek()
}

// FindStatus returns the latest terminal SearchStatus observed by the FindBar.
func (sh *Shell) FindStatus() terminal.SearchStatus {
	return sh.findStatus.Peek()
}

func (sh *Shell) applyFindQuery(query string) {
	if sh.term == nil {
		return
	}
	if query == "" {
		sh.term.EndSearch()
		sh.findStatus.Set(terminal.SearchStatus{})
		return
	}
	sh.term.Search(query)
	sh.findStatus.Set(sh.term.SearchStatus())
}

func formatFindStatus(query string, st terminal.SearchStatus) string {
	if query == "" {
		return ""
	}
	if st.Total == 0 {
		if st.Searching {
			return "Searching..."
		}
		return "No matches"
	}
	return fmt.Sprintf("%d of %d", st.Selected, st.Total)
}

func (sh *Shell) handleFindKey(mods ui.Modifiers, key ui.Key) bool {
	switch {
	case key == ui.KeyEscape && mods == 0:
		sh.CloseFind()
		return true
	case key == ui.KeyEnter && (mods == 0 || mods == ui.Shift):
		if mods&ui.Shift != 0 {
			sh.FindPrevious()
		} else {
			sh.FindNext()
		}
		return true
	case key == ui.KeyF3 && (mods == 0 || mods == ui.Shift):
		if mods&ui.Shift != 0 {
			sh.FindPrevious()
		} else {
			sh.FindNext()
		}
		return true
	case key == ui.KeyG && (mods == ui.Cmd || mods == ui.Cmd|ui.Shift):
		if mods&ui.Shift != 0 {
			sh.FindPrevious()
		} else {
			sh.FindNext()
		}
		return true
	default:
		return false
	}
}

func (sh *Shell) renderFindBar() {
	ui.Show(sh.findOpen, func() {
		ui.Watch(func() string {
			return sh.findQuery.Get()
		}, func(q, _ string) {
			sh.applyFindQuery(q)
		})
		ui.OnCleanup(func() {
			sh.focusFind = nil
			if sh.term != nil {
				sh.term.EndSearch()
			}
		})

		bar := ui.Row().Role(ui.RoleToolbar).Label("Terminal Find").Style(
			s.Width(s.Fill),
			s.Height(TitleBarHeight),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(0, 8),
			s.Background(s.Palette.Surface),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		)
		bar.OnKey(func(k ui.KeyEvent) bool {
			return sh.handleFindKey(k.Mods, k.Key)
		})
		bar.Children(func() {
			in := ui.TextInput(sh.findQuery)
			in.Label("Find in terminal")
			in.Placeholder("Find in terminal...")
			in.Style(
				s.Grow(1),
				s.MinWidth(120),
				s.MaxWidth(320),
				s.MinHeight(24),
				s.Padding(2, 8),
				s.FontSize(12),
			)
			in.OnTextKey(func(k ui.TextKey) bool {
				return sh.handleFindKey(k.Mods, k.Key)
			})
			in.Focus()
			sh.focusFind = func() { in.Focus() }

			ui.Text(func() string {
				return formatFindStatus(sh.findQuery.Get(), sh.findStatus.Get())
			}).Role(ui.RoleStatus).Style(
				s.MinWidth(76),
				s.FontSize(11),
				s.TextColor(s.Palette.TextMuted),
				s.NoWrap(true),
			)

			hasMatches := func() bool {
				return sh.findStatus.Get().Total == 0
			}
			findActionBtn("Prev", hasMatches, sh.FindPrevious)
			findActionBtn("Next", hasMatches, sh.FindNext)
			findActionBtn("Close", nil, sh.CloseFind)
		})
	})
}

func findActionBtn(label string, disabled func() bool, onClick func()) {
	btn := ui.Button(label).Style(
		s.Padding(2, 8),
		s.FontSize(11),
		s.MinHeight(24),
	).OnClick(onClick)
	if disabled != nil {
		btn.Disabled(disabled)
	}
}
