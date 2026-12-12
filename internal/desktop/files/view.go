package files

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	treeIndentDIP   float32 = 16
	chevronSizeDIP  float32 = 12
	fileIconSizeDIP float32 = 15
	rustRowHeight   float32 = 26
)

// PanelProps configures the virtualized Files sidebar view.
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

// Panel renders the Files sidebar panel using kit.PanelHeader (34px) and a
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
		title = "Files"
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
	btnSize := float32(r.IconButtonSize)
	glyphSize := float32(r.IconGlyphSize)

	root := ui.Column().Role(ui.RoleRegion).Label(title).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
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
					ui.Icon(folderSVG).Style(
						s.Width(glyphSize),
						s.Height(glyphSize),
						s.NoShrink(true),
						s.TextColor(kit.Color(CategoryColor(p, CategoryFolder))),
					)
				},
				Actions: func() {
					renderHeaderActionButton(t, btnSize, glyphSize, "Copy path", icons.Copy, func() {
						formatted, err := model.CopySelectedPath()
						if err == nil && props.OnCopyPath != nil {
							props.OnCopyPath(formatted)
						}
					})
					renderHeaderActionButton(t, btnSize, glyphSize, "Refresh files", icons.Refresh, func() {
						_ = model.Refresh(context.Background())
						if props.OnRefresh != nil {
							props.OnRefresh()
						}
					})
				},
			})
		}

		// Rust 0.2.0 root folder row (depth 0, bold, selected subtle neutral pill).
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
			ui.Untrack(func() struct{} {
				bg := s.Transparent
				if selectedChild == "" {
					bg = kit.Color(p.Surface2)
				}
				chevSVG, _ := icons.Lookup(icons.ChevronDown)
				folderSVG, _ := icons.Lookup(icons.Folder)
				ui.Row().Role(ui.RoleTreeItem).Label(rootName).Style(
					s.Width(s.Fill),
					s.Height(rowH),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Gap(gapS+2),
					s.Margin(gapM, gapM, 2, gapM),
					s.Padding(0, gapM, 0, gapM),
					s.Radius(float32(r.ControlRadius)),
					s.Background(bg),
					s.Hover(s.Background(kit.Color(p.Surface2))),
					s.Cursor(s.CursorPointer),
				).OnClick(func() {
					model.Select("")
				}).Children(func() {
					ui.Icon(chevSVG).Style(
						s.Width(chevronSizeDIP),
						s.Height(chevronSizeDIP),
						s.NoShrink(true),
						s.TextColor(kit.Color(p.TextSub)),
					)
					ui.Icon(folderSVG).Style(
						s.Width(fileIconSizeDIP),
						s.Height(fileIconSizeDIP),
						s.NoShrink(true),
						s.TextColor(kit.Color(p.TextSub)),
					)
					ui.Text(rootName).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(t.UIFont.Size+1),
						s.FontWeight(s.Bold),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.Grow(1),
						s.MinWidth(0),
					)
				})
				return struct{}{}
			})
		})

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
			SelectionColor(kit.Color(p.Surface2)).
			SelectionTextColor(kit.Color(p.TextMain)).
			RowStyle(s.Of(
				s.Radius(float32(r.ControlRadius)),
				s.Hover(s.Background(kit.Color(p.Surface1))),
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
				s.Background(kit.Color(p.Raw.Background)),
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

	rowEl := ui.Row().Role(ui.RoleTreeItem).Style(
		s.Width(s.Fill),
		s.Height(rowH),
		s.Align(s.Center),
		s.Gap(gapS+2),
		s.Padding(0, gapM, 0, gapM+indent),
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
			ui.Icon(chevSVG).Style(
				s.Width(chevronSizeDIP),
				s.Height(chevronSizeDIP),
				s.NoShrink(true),
				s.TextColor(kit.Color(p.TextSub)),
			)
		} else {
			ui.Box().Style(
				s.Width(chevronSizeDIP),
				s.Height(chevronSizeDIP),
				s.NoShrink(true),
			)
		}

		ui.Icon(svg).Style(
			s.Width(fileIconSizeDIP),
			s.Height(fileIconSizeDIP),
			s.NoShrink(true),
			s.TextColor(kit.Color(p.TextSub)),
		)

		ui.Text(row.Name).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(t.UIFont.Size+1),
			s.TextColor(kit.Color(p.TextSub)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
	})
}

func renderHeaderActionButton(
	t kit.Tokens,
	btnSize, glyphSize float32,
	label, iconName string,
	onClick func(),
) {
	p := t.Palette
	r := t.Ruler
	svg, _ := icons.Lookup(iconName)

	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Width(btnSize),
		s.Height(btnSize),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(float32(r.ControlRadius)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.ButtonHover))),
		s.Pressed(s.Background(kit.Color(p.ButtonActive))),
		s.NoShrink(true),
	).Children(func() {
		ui.Icon(svg).Style(
			s.Width(glyphSize),
			s.Height(glyphSize),
			s.TextColor(kit.Color(p.TextSub)),
		)
	})
}
