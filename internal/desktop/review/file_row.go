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

	const (
		rowIconBtnSize float32 = 26
		rowGlyphSize   float32 = 14
	)

	row := ui.Row().Label("File row "+labelKey).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(5, 8),
		s.Background(kit.Color(p.Surface1)),
		s.NoShrink(true),
	)

	row.Children(func() {
		renderFileRowButton(t, rowIconBtnSize, "Toggle "+labelKey, "Toggle diff", p.TextSub, props.OnToggle, func() {
			ui.Dynamic(func() {
				iconName := icons.ChevronRight
				if expandedFn() {
					iconName = icons.ChevronDown
				}
				icons.Render(iconName, rowGlyphSize)
			})
		})

		ui.Row().Label("Path "+labelKey).Tooltip(displayPath).Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Align(s.Center),
			s.Overflow(s.ClipX),
		).Children(func() {
			ui.Text(elidedPath).TruncateStart().Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
			)
		})

		ui.Row().Label("Stats "+labelKey).Style(
			s.Align(s.Center),
			s.NoShrink(true),
		).Children(func() {
			renderCompactDiffStats(t, p.Surface1, props.Additions, props.Deletions)
		})

		copyPath := props.Path
		renderFileRowIconButton(t, rowIconBtnSize, rowGlyphSize, "Copy path "+labelKey, "Copy relative path", icons.Copy, p.TextSub, func() {
			if props.OnCopyPath != nil {
				props.OnCopyPath(copyPath)
			}
		})

		openPath := props.Path
		renderFileRowIconButton(t, rowIconBtnSize, rowGlyphSize, "Open file "+labelKey, "Open file", icons.ExternalLink, p.TextSub, func() {
			if props.OnOpenFile != nil {
				props.OnOpenFile(openPath)
			}
		})
	})

	return row
}

func renderFileRowIconButton(
	t kit.Tokens,
	btnSize, glyphSize float32,
	label, tooltip, iconName string,
	fg theme.RGBA,
	onClick func(),
) {
	renderFileRowButton(t, btnSize, label, tooltip, fg, onClick, func() {
		icons.Render(iconName, glyphSize)
	})
}

func renderFileRowButton(
	t kit.Tokens,
	btnSize float32,
	label, tooltip string,
	fg theme.RGBA,
	onClick func(),
	content func(),
) {
	kit.IconButton(kit.IconButtonProps{
		Tokens:     t,
		Label:      label,
		Tooltip:    tooltip,
		Size:       btnSize,
		Foreground: fg,
		HoverBg:    t.Palette.Surface2,
		PressedBg:  t.Palette.Surface3,
		OnClick:    onClick,
		Content:    content,
	}).Style(
		s.Radius(kit.RadiusSM),
		s.Hover(s.TextColor(kit.Color(t.Palette.TextMain))),
		kit.FocusRing(t),
	)
}
