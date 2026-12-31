package review

import (
	"strings"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const defaultFileRowMaxRunes = 48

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

func splitReviewPath(path, origPath string, maxRunes int) (name, dir string) {
	if origPath != "" && origPath != path {
		return kit.ElidePathStart(origPath+" \u2192 "+path, maxRunes), ""
	}
	clean := strings.ReplaceAll(strings.TrimSpace(path), "\\", "/")
	clean = strings.TrimRight(clean, "/")
	if clean == "" {
		return "", ""
	}
	idx := strings.LastIndexByte(clean, '/')
	if idx < 0 {
		return kit.ElidePathStart(clean, maxRunes), ""
	}
	base := clean[idx+1:]
	parent := clean[:idx]
	if parent == "." {
		parent = ""
	}
	if maxRunes <= 0 {
		return base, parent
	}
	nameRunes := utf8.RuneCountInString(base)
	if nameRunes >= maxRunes {
		return kit.ElidePathStart(base, maxRunes), ""
	}
	if parent == "" {
		return base, ""
	}
	dirBudget := maxRunes - nameRunes - 1
	if dirBudget < 4 {
		return base, ""
	}
	return base, kit.ElidePathStart(parent, dirBudget)
}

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
	fileName, fileDir := splitReviewPath(props.Path, props.OrigPath, maxRunes)

	const (
		rowHeight      float32 = 36
		rowIconBtnSize float32 = 26
		rowChevronSize float32 = 22
		rowGlyphSize   float32 = 14
	)

	row := ui.Row().Label("File row "+labelKey).Style(
		s.Width(s.Fill),
		s.MinHeight(rowHeight),
		s.Align(s.Center),
		s.Gap(2),
		s.Padding(0, 8, 0, 12),
		s.Background(s.Transparent),
		s.Hover(s.Background(kit.ChatSurfaceHover(p))),
		s.NoShrink(true),
	)

	row.Children(func() {
		toggleArea := ui.Row().
			Focusable().
			Role(ui.RoleButton).
			Tooltip(t.T(i18n.KeyReviewToggleDiff)).
			Style(
				s.Grow(1),
				s.MinWidth(0),
				s.MinHeight(rowHeight),
				s.Align(s.Center),
				s.Gap(8),
				s.Cursor(s.CursorPointer),
				s.Pressed(s.Background(kit.Color(p.Surface3))),
				kit.FocusRing(t),
			)
		if props.OnToggle != nil {
			toggleArea.OnClick(props.OnToggle)
		}
		toggleArea.Children(func() {
			ui.Box().Style(
				s.Align(s.Center),
				s.Justify(s.Center),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoShrink(true),
			).Children(func() {
				icons.RenderFileIcon(displayPath, rowGlyphSize)
			})

			ui.Row().Label("Path "+labelKey).Tooltip(displayPath).Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Align(s.Center),
				s.Gap(6),
				s.Overflow(s.ClipX),
			).Children(func() {
				if fileDir == "" {
					ui.Text(fileName).TruncateStart().Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.Grow(1),
						s.MinWidth(0),
					)
					return
				}
				ui.Text(fileName).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.MinWidth(0),
					s.NoShrink(true),
				)
				ui.Text(fileDir).TruncateStart().Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Regular),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
			})

			ui.Row().Label("Stats "+labelKey).Style(
				s.Align(s.Center),
				s.NoShrink(true),
			).Children(func() {
				renderCompactDiffStats(t, p.UIChatCanvas(), props.Additions, props.Deletions)
			})
		})

		copyPath := props.Path
		renderFileRowIconButton(
			t, rowIconBtnSize, rowGlyphSize, "Copy path "+labelKey, t.T(i18n.KeyReviewCopyRelativePath), icons.Copy, p.TextHint,
			func() {
				if props.OnCopyPath != nil {
					props.OnCopyPath(copyPath)
				}
			},
		)

		openPath := props.Path
		renderFileRowIconButton(
			t, rowIconBtnSize, rowGlyphSize, "Open file "+labelKey, t.T(i18n.KeyCommonOpenFile), icons.ExternalLink, p.TextHint,
			func() {
				if props.OnOpenFile != nil {
					props.OnOpenFile(openPath)
				}
			},
		)

		chevron := ui.Box().
			Role(ui.RoleButton).
			Label("Toggle "+labelKey).
			Tooltip(t.T(i18n.KeyReviewToggleDiff)).
			Style(
				s.Size(rowChevronSize),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.TextColor(kit.Color(p.TextSub)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.TextColor(kit.Color(p.TextMain))),
				s.NoShrink(true),
				kit.ChevronMotion(),
				s.Dynamic(func() s.Attr {
					if expandedFn() {
						return s.Rotate(90)
					}
					return s.Rotate(0)
				}),
			)
		if props.OnToggle != nil {
			chevron.OnClick(props.OnToggle)
		}
		chevron.Children(func() {
			icons.Render(icons.ChevronRight, rowGlyphSize)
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
		HoverBg:    t.Palette.UIChatSurfaceHover(),
		PressedBg:  t.Palette.Surface3,
		OnClick:    onClick,
		Content:    content,
	}).Style(
		s.Radius(kit.RadiusSM),
		s.Hover(s.TextColor(kit.Color(t.Palette.TextMain))),
		kit.FocusRing(t),
	)
}
