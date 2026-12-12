package review

import (
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const defaultFileRowMaxRunes = 48

// FileRowProps configures one collapsible diff card header row aligned with
// fixtures/ui-reference/ui-tokens.json (diff_file_row) and
// 03-git-review-diff-150dpi.png:
//
//	[ chevron ] [ start-elided file path ] [ +N −M badge ] [ copy ] [ open ]
type FileRowProps struct {
	Tokens       kit.Tokens
	Path         string
	OrigPath     string
	Additions    int
	Deletions    int
	PathMaxRunes int
	LabelKey     string
	Expanded     func() bool
	OnToggle     func()
	OnCopyPath   func(relPath string)
	OnOpenFile   func(relPath string)
}

// FileRow renders the diff card header row with exact left-to-right element
// ordering: expand/collapse chevron -> start-elided path -> right-pinned
// tabular diff stats badge -> copy relative path button -> open/preview button.
func FileRow(props FileRowProps) ui.Element {
	t := kit.ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette

	labelKey := props.LabelKey
	if labelKey == "" {
		labelKey = props.Path
	}
	maxRunes := props.PathMaxRunes
	if maxRunes <= 0 {
		maxRunes = defaultFileRowMaxRunes
	}
	expandedFn := props.Expanded
	if expandedFn == nil {
		expandedFn = func() bool { return false }
	}

	displayPath := props.Path
	if props.OrigPath != "" && props.OrigPath != props.Path {
		displayPath = props.OrigPath + " \u2192 " + props.Path
	}
	elidedPath := kit.ElidePathStart(displayPath, maxRunes)

	pad := float32(r.PanelRadius)
	gapSm := float32(r.ControlRadius)
	btnSize := float32(r.IconButtonSize)
	glyphSize := float32(r.IconGlyphSize)
	pathFontSize := kit.NormalizeUIFont(t.UIFont).Size + 1
	headerTextColor := p.TextOn(p.Surface2, theme.TextTierMain)

	row := ui.Row().Label("File row "+labelKey).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(gapSm),
		s.Padding(pad),
		s.Background(kit.Color(p.Surface2)),
		s.NoShrink(true),
	)

	row.Children(func() {
		// 1. Expand / collapse chevron button (24x24 icon_button).
		chevronBtn := ui.Row().
			Focusable().
			Role(ui.RoleButton).
			Label("Toggle "+labelKey).
			Style(
				s.Width(btnSize),
				s.Height(btnSize),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(float32(r.ControlRadius)),
				s.Background(s.Transparent),
				s.TextColor(kit.Color(headerTextColor)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface3))),
				s.Pressed(s.Background(kit.Color(p.Raw.Background))),
				s.NoShrink(true),
			)
		if props.OnToggle != nil {
			chevronBtn.OnClick(props.OnToggle)
		}
		chevronBtn.Children(func() {
			ui.Dynamic(func() {
				iconName := icons.ChevronRight
				if expandedFn() {
					iconName = icons.ChevronDown
				}
				icons.Render(iconName, glyphSize)
			})
		})

		// 2. Start-elided file path slot (flex=1, preserves trailing filename).
		ui.Row().Label("Path "+labelKey).Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Align(s.Center),
			s.Overflow(s.ClipX),
		).Children(func() {
			ui.Text(elidedPath).TruncateStart().Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(pathFontSize),
				s.TextColor(kit.Color(headerTextColor)),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
			)
		})

		// 3. Right-pinned diff stats badge (+N −M with OpenType "tnum")
		//    anchored directly left of the 2 file action buttons.
		ui.Row().Label("Stats "+labelKey).Style(
			s.Align(s.Center),
			s.Margin(0, pad, 0, 0),
			s.NoShrink(true),
		).Children(func() {
			kit.DiffStatsBadge(t, props.Additions, props.Deletions)
		})

		// 4. Copy relative path action button (24x24 icon_button).
		copyPath := props.Path
		renderFileRowIconButton(t, "Copy path "+labelKey, icons.Copy, headerTextColor, func() {
			if props.OnCopyPath != nil {
				props.OnCopyPath(copyPath)
			}
		})

		// 5. Open / preview file action button (24x24 icon_button).
		openPath := props.Path
		renderFileRowIconButton(t, "Open file "+labelKey, icons.ExternalLink, headerTextColor, func() {
			if props.OnOpenFile != nil {
				props.OnOpenFile(openPath)
			}
		})
	})

	return row
}

func renderFileRowIconButton(
	t kit.Tokens,
	label string,
	iconName string,
	fg theme.RGBA,
	onClick func(),
) {
	r := t.Ruler
	p := t.Palette
	btnSize := float32(r.IconButtonSize)
	glyphSize := float32(r.IconGlyphSize)

	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Tooltip(label).
		Style(
			s.Width(btnSize),
			s.Height(btnSize),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(s.Transparent),
			s.TextColor(kit.Color(fg)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
			s.Pressed(s.Background(kit.Color(p.Raw.Background))),
			s.NoShrink(true),
		).
		OnClick(onClick)
	btn.Children(func() {
		icons.Render(iconName, glyphSize)
	})
}
