package projects

import (
	"strings"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func renderRenameChatDialog(t kit.Tokens, props Props) {
	if props.State == nil || props.State.RenameChatOpen == nil {
		return
	}
	st := props.State

	ui.DialogBase(st.RenameChatOpen, func(backdrop, panel ui.Element) {
		dlgStyleBackdropAndPanel(t, backdrop, panel, "Rename Session", 420)

		initial := ""
		if st.RenameChatInitialTitle != nil {
			initial = strings.TrimSpace(st.RenameChatInitialTitle.Peek())
		}
		titleSig := ui.NewSignal(initial).OwnedWrite()
		submittingSig := ui.NewSignal(false).OwnedWrite()

		var closed atomic.Bool
		ui.OnCleanup(func() { closed.Store(true) })

		setErr := func(msg string) {
			if st.RenameChatError != nil {
				st.RenameChatError.Set(msg)
			}
		}

		submit := func() {
			if submittingSig.Peek() {
				return
			}
			trimmed := strings.TrimSpace(titleSig.Peek())
			if trimmed == "" {
				setErr(t.T(i18n.KeyProjectsSessionTitleRequired))
				return
			}
			projectID := ""
			workspaceID := ""
			sessionID := ""
			if st.RenameChatProjectID != nil {
				projectID = strings.TrimSpace(st.RenameChatProjectID.Peek())
			}
			if st.RenameChatWorkspaceID != nil {
				workspaceID = strings.TrimSpace(st.RenameChatWorkspaceID.Peek())
			}
			if st.RenameChatSessionID != nil {
				sessionID = strings.TrimSpace(st.RenameChatSessionID.Peek())
			}
			if sessionID == "" {
				st.CloseRenameChat()
				return
			}
			if props.Actions.RenameChatSession == nil {
				st.UpdateChatSessionTitle(sessionID, trimmed)
				st.CloseRenameChat()
				return
			}
			submittingSig.Set(true)
			setErr("")
			props.Actions.RenameChatSession(projectID, workspaceID, sessionID, trimmed, func(err error) {
				if closed.Load() {
					return
				}
				submittingSig.Set(false)
				if err != nil {
					setErr(t.Tf(i18n.KeyProjectsRenameSessionFailed, err.Error()))
					return
				}
				st.UpdateChatSessionTitle(sessionID, trimmed)
				st.CloseRenameChat()
			})
		}

		dlgHeader(t, icons.Pencil, t.T(i18n.KeyProjectsRenameSession), "Close rename session dialog", func() {
			st.CloseRenameChat()
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			ui.Dynamic(func() {
				if st.RenameChatError == nil {
					return
				}
				if msg := st.RenameChatError.Get(); msg != "" {
					dlgErrorBanner(t, msg)
				}
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				dlgSectionLabel(t, t.T(i18n.KeyProjectsSessionTitle))
				in := ui.TextInput(titleSig).Placeholder(t.T(i18n.KeyProjectsEnterSessionTitle))
				in.Label("Rename session title").Style(dlgInputAttrs(t)...)
				in.OnTextKey(func(k ui.TextKey) bool {
					if k.Mods == 0 && k.Key == ui.KeyEnter {
						submit()
						return true
					}
					if k.Mods == 0 && k.Key == ui.KeyEscape {
						st.CloseRenameChat()
						return true
					}
					return false
				})
				in.AutoFocus()
			})
		})

		ui.Dynamic(func() {
			busy := submittingSig.Get()
			kit.DialogFooter(t, nil, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyCommonCancel),
					Label:   "Cancel rename session",
					Variant: kit.ButtonGhost,
					OnClick: func() { st.CloseRenameChat() },
				})
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     t.T(i18n.KeyCommonSave),
					Label:    "Save session title",
					Variant:  kit.ButtonPrimary,
					Disabled: busy,
					OnClick:  submit,
				})
			})
		})
	})
}
