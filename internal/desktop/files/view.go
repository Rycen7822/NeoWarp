package files

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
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

	OnOpenFile   func(VisibleRow)
	OnCopyPath   func(formatted string)
	OnRefresh    func()
	OnRowMounted func(VisibleRow)
}

// Panel renders the Files sidebar panel using kit.PanelHeader and a
// virtualized MyGo ui.List with semantic icons and zero hardcoded RGB values.
func Panel(props PanelProps) ui.Element {
	t := kit.ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	model := props.Model
	if model == nil {
		model = NewTreeModel(TreeConfig{})
	}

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
							_ = model.Refresh(context.Background())
							if props.OnRefresh != nil {
								props.OnRefresh()
							}
						},
						Content: func() { icons.Render(icons.Refresh, glyphSize) },
					})
				},
			})
		}

		ui.Dynamic(func() {
			rootDir := strings.TrimSpace(model.rootSig.Get())
			if rootDir == "" {
				return
			}
			rootName := filepath.Base(rootDir)
			if rootName == "" || rootName == "." || rootName == string(filepath.Separator) {
				rootName = rootDir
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
				folderSVG, _ := icons.Lookup(icons.Folder)
				ui.Box().Style(
					s.Width(s.Fill),
					s.NoShrink(true),
					s.Padding(gapM, gapM, 2, gapM),
				).Children(func() {
					ui.Row().Role(ui.RoleTreeItem).Label(rootName).Style(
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
						renderRowIcon(folderSVG, fileIconSizeDIP, CategoryIconColor(p, CategoryFolder, p.Surface1))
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
		list := ui.List(
			model.rowsSig,
			func(row VisibleRow) string { return row.Path },
			func(row VisibleRow, _ ui.ListRow) {
				if props.OnRowMounted != nil {
					props.OnRowMounted(row)
				}
				renderTreeRow(t, model, row, rowH, gapS, gapM, props.OnOpenFile)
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
					_, _ = model.ToggleExpand(context.Background(), row.Path)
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
	})

	root.OnKey(func(k ui.KeyEvent) bool {
		if k.Mods != 0 {
			return false
		}
		sel := model.selectedSig.Peek()
		if sel == "" {
			return false
		}
		switch k.Key {
		case ui.KeyRight:
			_ = model.SetExpanded(context.Background(), sel, true)
			return true
		case ui.KeyLeft:
			_ = model.SetExpanded(context.Background(), sel, false)
			return true
		default:
			return false
		}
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
	onOpen func(VisibleRow),
) {
	p := t.Palette
	indent := float32(row.Depth+1) * treeIndentDIP
	svg, _ := IconSVG(row.Category, row.Expanded)
	hidden := isHiddenFileName(row.Name)
	chevCol := p.TextSub
	iconCol := CategoryIconColor(p, row.Category, p.Surface1)
	textCol := p.TextMain
	weight := s.Regular
	if row.IsDir {
		weight = s.Medium
	}
	if hidden {
		dim := dimmedEntryColor(p)
		chevCol = dim
		iconCol = dim
		textCol = dim
		weight = s.Regular
	}

	rowEl := ui.Row().Role(ui.RoleTreeItem).Style(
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
			_, _ = model.ToggleExpand(context.Background(), row.Path)
		} else if onOpen != nil {
			onOpen(row)
		}
	})

	rowEl.Children(func() {
		if row.IsDir {
			chevName := icons.ChevronRight
			if row.Expanded {
				chevName = icons.ChevronDown
			}
			chevSVG, _ := icons.Lookup(chevName)
			renderRowIcon(chevSVG, chevronSizeDIP, chevCol)
		} else {
			ui.Box().Style(
				s.Width(chevronSizeDIP),
				s.Height(chevronSizeDIP),
				s.NoShrink(true),
			)
		}

		renderRowIcon(svg, fileIconSizeDIP, iconCol)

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
