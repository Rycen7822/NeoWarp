package files

import (
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	treeIndentDIP   float32 = 16
	chevronSizeDIP  float32 = 14
	fileIconSizeDIP float32 = 16
	rustRowHeight   float32 = DefaultRowHeightDIP
)

type PanelProps struct {
	Tokens       kit.Tokens
	Model        *TreeModel
	Title        string
	RowHeight    float32
	PathMaxRunes int
	Overscan     int
	HideHeader   bool

	OnOpenFile         func(VisibleRow)
	OnOpenExternal     func(VisibleRow)
	OnRevealInExplorer func(VisibleRow)
	OnCopyPath         func(formatted string)
	OnRefresh          func()
	OnRowMounted       func(VisibleRow)
}

func Panel(props PanelProps) ui.Element {
	t := kit.ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	model := props.Model
	if model == nil {
		model = NewTreeModel(TreeConfig{})
	}
	ui.OnCleanup(model.bindContext(ui.Current()))

	title := props.Title
	if title == "" {
		title = t.T(i18n.KeyFilesTitle)
	}
	rowH := props.RowHeight
	if rowH <= 0 {
		rowH = rustRowHeight
	}
	overscan := props.Overscan
	if overscan <= 0 {
		overscan = DefaultOverscanRows
	}

	gapS := float32(r.ControlRadius)
	gapM := float32(r.PanelRadius)
	glyphSize := kit.IconSizeControl

	modalSig := ui.NewSignalFunc[*fileOpModalState](nil, nil).OwnedWrite()
	filterOpenSig := ui.NewSignal(model.FilterQuery() != "").OwnedWrite()
	filterInputSig := ui.NewSignal(model.FilterQuery()).OwnedWrite()
	ui.Watch(model.rootSig.Get, func(next, prev string) {
		if next == prev {
			return
		}
		if modalSig.Peek() != nil {
			modalSig.Set(nil)
		}
		if next == "" {
			if filterInputSig.Peek() != "" {
				filterInputSig.Set("")
			}
			if filterOpenSig.Peek() {
				filterOpenSig.Set(false)
			}
		}
	})
	ui.Watch(filterInputSig.Get, func(next, _ string) {
		model.SetFilter(next)
	})

	openFilter := func() {
		filterOpenSig.Set(true)
	}
	clearFilter := func() {
		filterInputSig.Set("")
		model.SetFilter("")
		filterOpenSig.Set(false)
	}
	openModal := func(st *fileOpModalState) {
		modalSig.Set(st)
	}
	doCopyPath := func(relPath string) {
		formatted, err := model.CopyPath(relPath)
		if err == nil && props.OnCopyPath != nil {
			props.OnCopyPath(formatted)
		}
	}
	doCopyRelPath := func(relPath string) {
		formatted, err := model.CopyRelativePath(relPath)
		if err == nil && props.OnCopyPath != nil {
			props.OnCopyPath(formatted)
		}
	}
	doRefreshDir := func(relDir string) {
		model.RefreshDirAsync(relDir, model.uiPoster(), func(_ error) {
			if props.OnRefresh != nil {
				props.OnRefresh()
			}
		})
	}
	canOSOpen := func() bool {
		return model.Host().Kind != workspace.HostRemote
	}
	buildContextMenu := func(row VisibleRow, isRoot bool) func(m *ui.Menu) {
		return func(m *ui.Menu) {
			kit.MenuMotion(m)
			if !isRoot && !row.IsDir && props.OnOpenFile != nil {
				m.Item(t.T(i18n.KeyFilesOpenInPreview)).OnClick(func() {
					props.OnOpenFile(row)
				})
			}
			if canOSOpen() {
				if props.OnOpenExternal != nil {
					m.Item(t.T(i18n.KeyFilesOpenWithDefaultApp)).OnClick(func() {
						props.OnOpenExternal(row)
					})
				}
				if props.OnRevealInExplorer != nil {
					m.Item(t.T(i18n.KeyFilesRevealInFileExplorer)).OnClick(func() {
						props.OnRevealInExplorer(row)
					})
				}
			}
			m.Separator()
			targetParent := row.Path
			if !isRoot && !row.IsDir {
				targetParent = parentRel(row.Path)
			}
			m.Item(t.T(i18n.KeyFilesNewFileEllipsis)).OnClick(func() {
				openModal(&fileOpModalState{Kind: fileOpNewFile, ParentRel: targetParent})
			})
			m.Item(t.T(i18n.KeyFilesNewFolderEllipsis)).OnClick(func() {
				openModal(&fileOpModalState{Kind: fileOpNewFolder, ParentRel: targetParent})
			})
			m.Item(t.T(i18n.KeyFilesFilterEllipsis)).OnClick(openFilter)
			if !isRoot {
				m.Separator()
				m.Item(t.T(i18n.KeyFilesRenameEllipsis)).OnClick(func() {
					openModal(&fileOpModalState{
						Kind:      fileOpRename,
						ParentRel: parentRel(row.Path),
						TargetRel: row.Path,
						Name:      row.Name,
						IsDir:     row.IsDir,
					})
				})
				m.Item(t.T(i18n.KeyFilesDeleteEllipsis)).Danger().OnClick(func() {
					openModal(&fileOpModalState{
						Kind:      fileOpDelete,
						ParentRel: parentRel(row.Path),
						TargetRel: row.Path,
						Name:      row.Name,
						IsDir:     row.IsDir,
					})
				})
			}
			m.Separator()
			m.Item(t.T(i18n.KeyFilesCopyPath2)).OnClick(func() {
				doCopyPath(row.Path)
			})
			if !isRoot {
				m.Item(t.T(i18n.KeyFilesCopyRelativePath)).OnClick(func() {
					doCopyRelPath(row.Path)
				})
			}
			m.Item(t.T(i18n.KeyFilesRefresh)).OnClick(func() {
				doRefreshDir(targetParent)
			})
		}
	}

	root := ui.Column().Role(ui.RoleRegion).Label(title).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Surface1)),
		s.Overflow(s.Clip),
	)

	root.Children(func() {
		if !props.HideHeader {
			kit.PanelHeader(kit.PanelHeaderProps{
				Tokens:       t,
				Title:        title,
				PathFunc:     func() string { return model.rootSig.Get() },
				PathMaxRunes: props.PathMaxRunes,
				Label:        title + " header",
				Leading: func() {
					folderSVG, _ := IconSVG(CategoryFolder, true)
					renderRowIcon(folderSVG, glyphSize, CategoryColor(p, CategoryFolder))
				},
				Actions: func() {
					kit.IconButton(kit.IconButtonProps{
						Tokens:    t,
						Label:     "Copy path",
						Tooltip:   t.T(i18n.KeyFilesCopyPath2),
						HoverBg:   p.ButtonHover,
						PressedBg: p.ButtonActive,
						OnClick: func() {
							formatted, err := model.CopySelectedPath()
							if err == nil && props.OnCopyPath != nil {
								props.OnCopyPath(formatted)
							}
						},
						Content: func() { icons.Render(icons.Copy, glyphSize) },
					})
					kit.IconButton(kit.IconButtonProps{
						Tokens:    t,
						Label:     "Refresh files",
						Tooltip:   t.T(i18n.KeyFilesRefreshFiles),
						HoverBg:   p.ButtonHover,
						PressedBg: p.ButtonActive,
						OnClick: func() {
							model.RefreshAsync(model.uiPoster(), func(_ error) {
								if props.OnRefresh != nil {
									props.OnRefresh()
								}
							})
						},
						Content: func() { icons.Render(icons.Refresh, glyphSize) },
					})
				},
			})
		}

		ui.Dynamic(func() {
			if !filterOpenSig.Get() {
				return
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(4),
				s.Padding(gapM, gapM, 2, gapM),
			).Children(func() {
				in := ui.TextInput(filterInputSig).Placeholder(t.T(i18n.KeyFilesFilterPlaceholder))
				in.Label("Filter files")
				in.AutoFocus()
				in.Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Height(28),
					s.Padding(0, 8),
					s.Radius(kit.RadiusSM),
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(1),
					s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
					s.TextColor(kit.Color(p.TextMain)),
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
				)
				in.OnTextKey(func(k ui.TextKey) bool {
					if k.Mods == 0 && k.Key == ui.KeyEscape {
						clearFilter()
						return true
					}
					return false
				})
				kit.IconButton(kit.IconButtonProps{
					Tokens:    t,
					Label:     "Clear file filter",
					Tooltip:   t.T(i18n.KeyFilesClearFilter),
					Size:      kit.IconButtonCompact,
					HoverBg:   p.ButtonHover,
					PressedBg: p.ButtonActive,
					OnClick:   clearFilter,
					Content:   func() { icons.Render(icons.Close, kit.IconSizeMicro) },
				})
			})
		})

		ui.Dynamic(func() {
			rootDir := strings.TrimSpace(model.rootSig.Get())
			if rootDir == "" {
				return
			}
			rootName := baseNameForHost(rootDir, model.Host().Kind)
			if rootName == "" || rootName == "." || rootName == "/" || rootName == string(filepath.Separator) {
				rootName = rootDir
			}
			rootRow := VisibleRow{
				Path:     "",
				FullPath: rootDir,
				Name:     rootName,
				IsDir:    true,
				Expanded: true,
				Category: CategoryFolder,
			}
			selectedChild := model.selectedSig.Get()
			hoverBg := kit.Color(p.TextMain).Alpha(0.05)
			activeBg := kit.Color(p.TextMain).Alpha(0.10)
			if p.Raw.IsLight {
				activeBg = kit.Color(p.TextMain).Alpha(0.085)
			}
			ui.Untrack(func() struct{} {
				bg := s.Transparent
				if selectedChild == "" {
					bg = activeBg
				}
				chevSVG, _ := icons.Lookup(icons.ChevronDown)
				ui.Box().Style(
					s.Width(s.Fill),
					s.NoShrink(true),
					s.Padding(gapM, gapM, 2, gapM),
				).Children(func() {
					ui.Row().Role(ui.RoleTreeItem).Label(rootName).PopoverMenu(buildContextMenu(rootRow, true)).Style(
						s.Width(s.Fill),
						s.Height(rowH),
						s.NoShrink(true),
						s.Align(s.Center),
						s.Gap(gapS+2),
						s.Padding(0, gapM+2),
						s.Radius(kit.RadiusSM),
						s.Background(bg),
						s.BorderWidth(0),
						s.Hover(s.Background(hoverBg)),
						s.Cursor(s.CursorPointer),
					).OnClick(func() {
						model.Select("")
					}).Children(func() {
						renderRowIcon(chevSVG, chevronSizeDIP, p.TextSub)
						icons.RenderFolderIcon(rootName, true, fileIconSizeDIP)
						ui.Text(rootName).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(t.UIFont.Size),
							s.FontWeight(s.Semibold),
							s.TextColor(kit.Color(p.TextMain)),
							s.SingleLine(true),
							s.Grow(1),
							s.MinWidth(0),
						)
					})
				})
				return struct{}{}
			})
		})

		listHoverBg := kit.Color(p.TextMain).Alpha(0.05)
		listSelBg := kit.Color(p.TextMain).Alpha(0.10)
		if p.Raw.IsLight {
			listSelBg = kit.Color(p.TextMain).Alpha(0.085)
		}
		dimCol := dimmedEntryColor(p)
		list := ui.List(
			model.rowsSig,
			func(row VisibleRow) string { return row.Path },
			func(row VisibleRow, _ ui.ListRow) {
				if props.OnRowMounted != nil {
					props.OnRowMounted(row)
				}
				renderTreeRow(t, model, row, rowH, gapS, gapM, dimCol, props.OnOpenFile, buildContextMenu(row, false))
			},
		).
			RowHeight(rowH).
			Overscan(overscan).
			Select(model.selectedSig).
			SelectionColor(listSelBg).
			SelectionTextColor(kit.Color(p.TextMain)).
			RowStyle(s.Of(
				s.Radius(kit.RadiusSM),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.Hover(s.Background(listHoverBg)),
			)).
			RowLabel(func(row VisibleRow) string { return row.Name }).
			OnActivate(func(row VisibleRow) {
				if row.IsDir {
					model.ToggleExpandAsync(row.Path, model.uiPoster(), nil)
					return
				}
				if props.OnOpenFile != nil {
					props.OnOpenFile(row)
				}
			}).
			Label(title+" tree").
			Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.MinHeight(0),
				s.Padding(0, gapM, gapM, gapM),
				s.Background(kit.Color(p.Surface1)),
			)

		list.Role(ui.RoleTree)
		renderFileOpModal(t, model, modalSig, props.OnOpenFile)
	})

	root.OnKey(func(k ui.KeyEvent) bool {
		if k.Mods == ui.Ctrl && k.Key == ui.KeyF {
			openFilter()
			return true
		}
		if k.Mods != 0 {
			return false
		}
		if k.Key == ui.KeyEscape && filterOpenSig.Peek() {
			clearFilter()
			return true
		}
		sel := model.selectedSig.Peek()
		if sel == "" {
			return false
		}
		switch k.Key {
		case ui.KeyRight:
			model.SetExpandedAsync(sel, true, model.uiPoster(), nil)
			return true
		case ui.KeyLeft:
			model.SetExpandedAsync(sel, false, model.uiPoster(), nil)
			return true
		case ui.KeyF2:
			if row, ok := model.RowByPath(sel); ok {
				openModal(&fileOpModalState{
					Kind:      fileOpRename,
					ParentRel: parentRel(row.Path),
					TargetRel: row.Path,
					Name:      row.Name,
					IsDir:     row.IsDir,
				})
				return true
			}
		case ui.KeyDelete:
			if row, ok := model.RowByPath(sel); ok {
				openModal(&fileOpModalState{
					Kind:      fileOpDelete,
					ParentRel: parentRel(row.Path),
					TargetRel: row.Path,
					Name:      row.Name,
					IsDir:     row.IsDir,
				})
				return true
			}
		default:
			return false
		}
		return false
	})

	return root
}

func isHiddenFileName(name string) bool {
	return strings.HasPrefix(name, ".") && name != "." && name != ".."
}

func dimmedEntryColor(p theme.DerivedPalette) theme.RGBA {
	return theme.ForegroundColorWithMinimumContrast(p.TextHint, p.Surface1, theme.MinContrastNonText)
}

func renderTreeRow(
	t kit.Tokens,
	model *TreeModel,
	row VisibleRow,
	rowH, gapS, gapM float32,
	dimCol theme.RGBA,
	onOpen func(VisibleRow),
	contextMenu func(*ui.Menu),
) {
	p := t.Palette
	indent := float32(row.Depth+1) * treeIndentDIP
	hidden := isHiddenFileName(row.Name)
	chevCol := p.TextSub
	textCol := p.TextMain
	weight := s.Regular
	if row.IsDir {
		weight = s.Medium
	}
	if hidden {
		chevCol = dimCol
		textCol = dimCol
		weight = s.Regular
	}

	rowEl := ui.Row().Role(ui.RoleTreeItem).Label(row.Name).PopoverMenu(contextMenu).Style(
		s.Width(s.Fill),
		s.Height(rowH),
		s.Align(s.Center),
		s.Gap(gapS+2),
		s.Padding(0, gapM, 0, gapM+2+indent),
		s.Cursor(s.CursorPointer),
	)

	rowEl.OnClick(func() {
		model.Select(row.Path)
		if row.IsDir {
			model.ToggleExpandAsync(row.Path, model.uiPoster(), nil)
		} else if onOpen != nil {
			onOpen(row)
		}
	})

	rowEl.Children(func() {
		if row.IsDir {
			chevName := icons.ChevronRight
			col := chevCol
			if row.Loading {
				chevName = icons.Refresh
				col = dimCol
			} else if row.Expanded {
				chevName = icons.ChevronDown
			}
			chevSVG, _ := icons.Lookup(chevName)
			renderRowIcon(chevSVG, chevronSizeDIP, col)
		} else {
			ui.Box().Style(
				s.Width(chevronSizeDIP),
				s.Height(chevronSizeDIP),
				s.NoShrink(true),
			)
		}

		var entryIcon ui.Element
		if row.IsDir {
			entryIcon = icons.RenderFolderIcon(row.Name, row.Expanded, fileIconSizeDIP)
		} else {
			entryIcon = icons.RenderFileIcon(row.Name, fileIconSizeDIP)
		}
		if hidden {
			entryIcon.Style(s.Opacity(0.55))
		}

		ui.Text(row.Name).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(t.UIFont.Size),
			s.FontWeight(weight),
			s.TextColor(kit.Color(textCol)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
	})
}

func renderRowIcon(svg *ui.SVG, size float32, color theme.RGBA) {
	ui.Icon(svg).Style(
		s.Width(size),
		s.Height(size),
		s.NoShrink(true),
		s.TextColor(kit.Color(color)),
	)
}
