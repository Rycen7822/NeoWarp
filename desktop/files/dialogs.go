package files

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type fileOpKind uint8

const (
	fileOpNone fileOpKind = iota
	fileOpNewFile
	fileOpNewFolder
	fileOpRename
	fileOpDelete
)

type fileOpModalState struct {
	Kind      fileOpKind
	ParentRel string
	TargetRel string
	Name      string
	IsDir     bool
}

func currentUIPoster() func(func()) {
	cur := ui.Current()
	if cur == nil {
		return nil
	}
	return cur.Post
}

func renderFileOpModal(
	t kit.Tokens,
	model *TreeModel,
	modalSig *ui.Signal[*fileOpModalState],
	onOpenFile func(VisibleRow),
) {
	p := t.Palette
	openSig := ui.NewSignal(modalSig.Peek() != nil).OwnedWrite()
	nameSig := ui.NewSignal("").OwnedWrite()
	errSig := ui.NewSignal("").OwnedWrite()
	busySig := ui.NewSignal(false).OwnedWrite()

	ui.Watch(modalSig.Get, func(cur, _ *fileOpModalState) {
		if cur == nil {
			openSig.Set(false)
			busySig.Set(false)
			errSig.Set("")
			return
		}
		if cur.Kind == fileOpRename {
			nameSig.Set(cur.Name)
		} else {
			nameSig.Set("")
		}
		errSig.Set("")
		busySig.Set(false)
		openSig.Set(true)
	})

	closeModal := func() {
		openSig.Set(false)
		modalSig.Set(nil)
	}

	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		target := modalSig.Peek()
		if target == nil {
			return
		}
		switch target.Kind {
		case fileOpDelete:
			kit.StyleDialog(t, backdrop, panel, "Delete file confirmation", 440)
			backdrop.Style(s.ZIndex(62))
			renderDeleteFileDialog(t, p, model, target, errSig, busySig, closeModal)
		case fileOpNewFile, fileOpNewFolder, fileOpRename:
			renderNameInputDialog(t, p, backdrop, panel, model, target, nameSig, errSig, busySig, closeModal, onOpenFile)
		}
	})
}

func renderNameInputDialog(
	t kit.Tokens,
	p theme.DerivedPalette,
	backdrop, panel ui.Element,
	model *TreeModel,
	target *fileOpModalState,
	nameSig, errSig *ui.Signal[string],
	busySig *ui.Signal[bool],
	closeModal func(),
	onOpenFile func(VisibleRow),
) {
	iconName := icons.File
	title := t.T(i18n.KeyFilesNewFileTitle)
	actionText := t.T(i18n.KeyFilesCreate)
	actionLabel := "Confirm create file"
	dialogLabel := "New file dialog"
	switch target.Kind {
	case fileOpNewFolder:
		iconName = icons.Folder
		title = t.T(i18n.KeyFilesNewFolderTitle)
		actionLabel = "Confirm create folder"
		dialogLabel = "New folder dialog"
	case fileOpRename:
		iconName = icons.Pencil
		title = t.T(i18n.KeyFilesRenameTitle)
		actionText = t.T(i18n.KeyFilesRename)
		actionLabel = "Confirm rename file"
		dialogLabel = "Rename file dialog"
	}

	kit.StyleDialog(t, backdrop, panel, dialogLabel, 420)
	backdrop.Style(s.ZIndex(62))
	submit := func() {
		if busySig.Peek() {
			return
		}
		rawName := strings.TrimSpace(nameSig.Peek())
		if _, err := ValidateEntryName(rawName, model.Host().Kind); err != nil {
			errSig.Set(err.Error())
			return
		}
		busySig.Set(true)
		errSig.Set("")
		postUI := currentUIPoster()
		onDone := func(row VisibleRow, err error) {
			busySig.Set(false)
			if err != nil {
				errSig.Set(err.Error())
				return
			}
			closeModal()
			if target.Kind == fileOpNewFile && !row.IsDir && row.Path != "" && onOpenFile != nil {
				onOpenFile(row)
			}
		}
		switch target.Kind {
		case fileOpNewFile:
			model.CreateChildAsync(target.ParentRel, rawName, false, postUI, onDone)
		case fileOpNewFolder:
			model.CreateChildAsync(target.ParentRel, rawName, true, postUI, onDone)
		case fileOpRename:
			model.RenameAsync(target.TargetRel, rawName, postUI, onDone)
		}
	}

	kit.DialogHeader(t, iconName, title, "Close file operation dialog", closeModal)
	if ctxPath := target.ParentRel; ctxPath != "" && target.Kind != fileOpRename {
		ui.Text(ctxPath).Style(
			kit.MonoMicroAttrs(t, ctxPath),
			s.TextColor(kit.Color(p.TextSub)),
			s.SingleLine(true),
		)
	}
	in := ui.TextInput(nameSig).Placeholder(t.T(i18n.KeyFilesNamePlaceholder))
	in.Label("File or folder name")
	in.AutoFocus()
	in.Style(
		s.Width(s.Fill),
		s.Height(kit.ControlHeight),
		s.Padding(0, 10),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.Outline)),
		s.TextColor(kit.Color(p.TextMain)),
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(t.UIFont.Size),
	)
	in.OnTextKey(func(k ui.TextKey) bool {
		if k.Mods == 0 && k.Key == ui.KeyEnter {
			submit()
			return true
		}
		if k.Mods == 0 && k.Key == ui.KeyEscape {
			closeModal()
			return true
		}
		return false
	})

	renderFileModalError(t, p, errSig)

	kit.DialogFooter(t, nil, func() {
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyCommonCancel),
			Label:   "Cancel file operation",
			Variant: kit.ButtonGhost,
			OnClick: closeModal,
		})
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    actionText,
			Label:   actionLabel,
			Variant: kit.ButtonPrimary,
			OnClick: submit,
		})
	})
}

func renderDeleteFileDialog(
	t kit.Tokens,
	p theme.DerivedPalette,
	model *TreeModel,
	target *fileOpModalState,
	errSig *ui.Signal[string],
	busySig *ui.Signal[bool],
	closeModal func(),
) {
	body := t.T(i18n.KeyFilesDeleteFileConfirmBody)
	if target.IsDir {
		body = t.T(i18n.KeyFilesDeleteFolderConfirmBody)
	}
	kit.DialogHeader(
		t,
		icons.Warning,
		t.Tf(i18n.KeyFilesDeleteItemConfirmTitle, target.Name),
		"Close delete file dialog",
		closeModal,
	)
	ui.Text(body).Style(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.CompactFontSize(t.UIFont)),
		s.TextColor(kit.Color(p.TextSub)),
	)
	if target.TargetRel != "" {
		ui.Text(target.TargetRel).Style(
			kit.MonoMicroAttrs(t, target.TargetRel),
			s.TextColor(kit.Color(p.TextHint)),
			s.SingleLine(true),
		)
	}
	renderFileModalError(t, p, errSig)
	kit.DialogFooter(t, nil, func() {
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyCommonCancel),
			Label:   "Cancel delete file",
			Variant: kit.ButtonGhost,
			OnClick: closeModal,
		})
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyFilesConfirmDelete),
			Label:   "Confirm delete file",
			Variant: kit.ButtonDanger,
			OnClick: func() {
				if busySig.Peek() {
					return
				}
				busySig.Set(true)
				errSig.Set("")
				model.DeleteAsync(target.TargetRel, currentUIPoster(), func(err error) {
					busySig.Set(false)
					if err != nil {
						errSig.Set(err.Error())
						return
					}
					closeModal()
				})
			},
		})
	})
}

func renderFileModalError(t kit.Tokens, p theme.DerivedPalette, errSig *ui.Signal[string]) {
	ui.Dynamic(func() {
		msg := strings.TrimSpace(errSig.Get())
		if msg == "" {
			return
		}
		fg := theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Surface2, theme.MinContrastText)
		ui.Text(msg).Role(ui.RoleAlert).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(fg)),
		)
	})
}
