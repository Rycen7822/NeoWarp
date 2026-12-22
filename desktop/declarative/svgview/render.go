package svgview

import (
	"fmt"
	"image/color"
	"math"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	defaultMaxPreviewHeight float32 = 360
	defaultMinPreviewHeight float32 = 56
	defaultMaxPreviewWidth  float32 = 720
	maxShownWarningItems            = 6
)

type Labels struct {
	Title      string
	Preview    string
	Source     string
	Copy       string
	Copied     string
	Lightbox   string
	ResetZoom  string
	Streaming  string
	ParseError string
	Warning    string
}

type Props struct {
	Tokens            kit.Tokens
	Source            string
	Title             string
	Label             string
	Prepared          *PreparedSVG
	MaxPreviewHeight  float32
	Streaming         bool
	InitialShowSource bool
	Labels            Labels
	OnCopy            func(source string)
	OnOpenLightbox    func(title string, doc *ui.SVG, rawPNG []byte, w, h float32)
}

func resolveLabels(in Labels) Labels {
	if strings.TrimSpace(in.Title) == "" {
		in.Title = "SVG"
	}
	if strings.TrimSpace(in.Preview) == "" {
		in.Preview = "Preview"
	}
	if strings.TrimSpace(in.Source) == "" {
		in.Source = "Source"
	}
	if strings.TrimSpace(in.Copy) == "" {
		in.Copy = "Copy"
	}
	if strings.TrimSpace(in.Copied) == "" {
		in.Copied = "Copied"
	}
	if strings.TrimSpace(in.Lightbox) == "" {
		in.Lightbox = "Expand"
	}
	if strings.TrimSpace(in.ResetZoom) == "" {
		in.ResetZoom = "Reset zoom to 100%"
	}
	if strings.TrimSpace(in.Streaming) == "" {
		in.Streaming = "Streaming SVG"
	}
	if strings.TrimSpace(in.ParseError) == "" {
		in.ParseError = "Invalid SVG"
	}
	if strings.TrimSpace(in.Warning) == "" {
		in.Warning = "Sanitized"
	}
	return in
}

func surfaceColors(p theme.DerivedPalette) (cardBg, canvasBg theme.RGBA) {
	if p.Raw.IsLight {
		return p.Surface1, p.Raw.Background.Solid()
	}
	return p.Surface3, p.Surface2
}

func View(props Props) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	labels := resolveLabels(props.Labels)
	cardBg, canvasBg := surfaceColors(p)

	title := strings.TrimSpace(props.Title)
	if title == "" {
		title = labels.Title
	}
	rootLabel := strings.TrimSpace(props.Label)
	if rootLabel == "" {
		rootLabel = title
	}
	maxPreviewH := props.MaxPreviewHeight
	if maxPreviewH <= 0 {
		maxPreviewH = defaultMaxPreviewHeight
	}

	var prep PreparedSVG
	if !props.Streaming {
		if props.Prepared != nil {
			prep = *props.Prepared
		} else {
			prep = ParseAndPrepare(props.Source)
		}
	}

	canPreview := !props.Streaming && prep.ParseErr == nil && prep.Doc != nil
	var themedDoc *ui.SVG
	if canPreview {
		themedDoc = prep.Doc.WithDark(!p.Raw.IsLight)
	}

	showSource := ui.NewSignal(props.InitialShowSource || !canPreview)
	copied := ui.NewSignal(false)
	c := ui.Current()
	var cancelCopy func()
	ui.OnCleanup(func() {
		if cancelCopy != nil {
			cancelCopy()
		}
	})

	triggerCopy := func() {
		if props.OnCopy != nil {
			props.OnCopy(props.Source)
		} else if c != nil {
			c.WriteClipboard(props.Source)
		}
		copied.Set(true)
		if cancelCopy != nil {
			cancelCopy()
		}
		if c != nil {
			cancelCopy = c.After(kit.CopyConfirmDuration, func() { copied.Set(false) })
		}
	}

	triggerLightbox := func() {
		if props.OnOpenLightbox == nil || themedDoc == nil {
			return
		}
		fg := color.NRGBA{R: p.TextMain.R, G: p.TextMain.G, B: p.TextMain.B, A: p.TextMain.A}
		rawPNG, w, h := RenderPNGForLightbox(themedDoc, fg)
		props.OnOpenLightbox(title, themedDoc, rawPNG, w, h)
	}

	dimBadge := "SVG"
	if canPreview && prep.Width > 0 && prep.Height > 0 {
		dimBadge = fmt.Sprintf("SVG · %dx%d", int(math.Round(float64(prep.Width))), int(math.Round(float64(prep.Height))))
	}

	root := ui.Column().Label(rootLabel).Style(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(12),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(cardBg)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	)

	root.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Wrap(true),
			s.Gap(6),
		).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    dimBadge,
				Tone:    kit.BadgeNeutral,
				Tabular: true,
			})
			if props.Streaming {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   labels.Streaming,
					Tone:   kit.BadgeAccent,
				})
			} else if prep.ParseErr != nil {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   labels.ParseError,
					Tone:   kit.BadgeError,
				})
			} else if len(prep.Warnings) > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf("%s (%d)", labels.Warning, len(prep.Warnings)),
					Tone:    kit.BadgeWarning,
					Tabular: true,
					Label:   labels.Warning,
				})
			}

			ui.Box().Style(s.Grow(1), s.MinWidth(0))

			if canPreview {
				renderModeButton(t, labels.Preview, func() bool { return !showSource.Get() }, func() {
					showSource.Set(false)
				})
				renderModeButton(t, labels.Source, showSource.Get, func() {
					showSource.Set(true)
				})
				if props.OnOpenLightbox != nil {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    labels.Lightbox,
						Label:   labels.Lightbox,
						Tooltip: labels.Lightbox,
						Icon:    icons.ExpandAll,
						Variant: kit.ButtonGhost,
						Compact: true,
						OnClick: triggerLightbox,
					})
				}
			}

			ui.Dynamic(func() {
				isCopied := copied.Get()
				btnText := labels.Copy
				btnIcon := icons.Copy
				if isCopied {
					btnText = labels.Copied
					btnIcon = icons.Check
				}
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    btnText,
					Label:   labels.Copy,
					Tooltip: labels.Copy,
					Icon:    btnIcon,
					Variant: kit.ButtonGhost,
					Compact: true,
					OnClick: triggerCopy,
				})
			})
		})

		if props.Streaming {
			renderSourceCodeBox(t, canvasBg, props.Source)
			return
		}
		if !canPreview {
			if prep.ParseErr != nil {
				ui.Text(prep.ParseErr.Error()).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.UIDangerText(cardBg))),
				)
			}
			renderSourceCodeBox(t, canvasBg, props.Source)
			return
		}

		ui.Show(showSource, func() {
			renderSourceCodeBox(t, canvasBg, props.Source)
		}, func() {
			renderSVGPreview(t, canvasBg, title, themedDoc, prep, maxPreviewH, labels.ResetZoom, props.OnOpenLightbox != nil, triggerLightbox)
		})
	})

	return root
}

func renderModeButton(t kit.Tokens, text string, active func() bool, onClick func()) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	btn := ui.Row().Role(ui.RoleButton).Label(text).Focusable().OnClick(onClick).Style(
		s.Dynamic(func() s.Attr {
			isActive := active()
			bg := s.Transparent
			border := s.Transparent
			fg := kit.Color(p.TextSub)
			weight := s.Regular
			if isActive {
				bg = kit.Color(p.Surface2)
				if p.Raw.IsLight {
					bg = kit.ElevatedSurface(p)
				}
				border = kit.Color(p.Outline)
				fg = kit.Color(p.TextMain)
				weight = s.Medium
			}
			return s.Of(
				s.Align(s.Center),
				s.Justify(s.Center),
				s.MinHeight(kit.ControlHeightCompact),
				s.Padding(3, 8),
				s.Radius(kit.RadiusSM),
				s.Background(bg),
				s.BorderWidth(sep),
				s.BorderColor(border),
				s.TextColor(fg),
				s.FontWeight(weight),
				s.Cursor(s.CursorPointer),
				s.NoShrink(true),
			)
		}),
	)
	btn.Children(func() {
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.NoWrap(true),
		)
	})
}

func renderSVGPreview(
	t kit.Tokens,
	canvasBg theme.RGBA,
	title string,
	doc *ui.SVG,
	prep PreparedSVG,
	maxPreviewH float32,
	resetZoomLabel string,
	canLightbox bool,
	onLightbox func(),
) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	dispW, dispH := computePreviewDimensions(prep.Width, prep.Height, defaultMaxPreviewWidth, maxPreviewH)
	zp := kit.NewZoomPan(kit.ZoomPanConfig{})

	shell := ui.Box().Style(
		s.Position(s.Relative),
		s.Width(s.Fill),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(canvasBg)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
	)
	shell.Children(func() {
		var frame ui.Element
		frameDims := func() (float32, float32, float32, float32) {
			b := frame.Bounds()
			baseW := min(max(b.W-24, 1), dispW)
			return baseW, dispH, b.W, b.H
		}

		frame = ui.Column().Label(title+" Preview").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(12),
			s.Overflow(s.Clip),
			s.TextColor(kit.Color(p.TextMain)),
			s.Dynamic(func() s.Attr {
				v := zp.State.Get()
				baseW, baseH, viewW, viewH := frameDims()
				cursor := s.CursorDefault
				if canLightbox {
					cursor = s.CursorPointer
				}
				if zp.Dragging.Get() {
					cursor = s.CursorGrabbing
				} else if mx, my := kit.ZoomPanLimits(v.Scale, baseW, baseH, viewW, viewH, 0); mx > 0.5 || my > 0.5 {
					cursor = s.CursorGrab
				}
				return s.Of(s.Cursor(cursor))
			}),
		)
		frame.OnScroll(func(ev ui.ScrollEvent) bool {
			baseW, baseH, viewW, viewH := frameDims()
			return zp.HandleScroll(ev, baseW, baseH, viewW, viewH)
		})
		frame.OnPinch(func(p ui.Pinch) {
			baseW, baseH, viewW, viewH := frameDims()
			zp.HandlePinch(p, baseW, baseH, viewW, viewH)
		})
		frame.OnPointer(func(ev ui.PointerEvent) {
			baseW, baseH, viewW, viewH := frameDims()
			zp.HandlePointer(ev, baseW, baseH, viewW, viewH)
		})
		if canLightbox {
			frame.OnClick(func() {
				if zp.ConsumeClickSuppression() || zp.IsModified() {
					return
				}
				onLightbox()
			})
		}
		frame.Children(func() {
			ui.Image(doc).Fit(ui.ScaleDown).Label(title+" Image").Style(
				s.Width(s.Fill),
				s.MaxWidth(dispW),
				s.Height(dispH),
				s.Dynamic(func() s.Attr {
					v := zp.State.Get()
					sc := v.Scale
					if sc <= 0 {
						sc = 1
					}
					return s.Of(s.Translate(v.X, v.Y), s.Scale(sc))
				}),
			)
		})
		kit.RenderZoomOverlay(t, zp, resetZoomLabel, "", nil)
	})

	if len(prep.Warnings) > 0 {
		summary := formatWarningSummary(prep.Warnings)
		ui.Text(summary).Style(
			kit.MonoMicroAttrs(t, summary),
			s.TextColor(kit.Color(p.TextSub)),
		)
	}
}

func renderSourceCodeBox(t kit.Tokens, canvasBg theme.RGBA, source string) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	ui.Box().Label("SVG Source").Style(
		s.Width(s.Fill),
		s.MaxHeight(defaultMaxPreviewHeight),
		s.Overflow(s.Scroll),
		s.Padding(10),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(canvasBg)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(func() {
			ui.Text(source).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
	})
}

func computePreviewDimensions(natW, natH, maxW, maxH float32) (float32, float32) {
	w, h := natW, natH
	if w <= 0 {
		w = 320
	}
	if h <= 0 {
		h = 180
	}
	scale := float32(1)
	if w > maxW {
		scale = min(scale, maxW/w)
	}
	if h > maxH {
		scale = min(scale, maxH/h)
	}
	w *= scale
	h *= scale
	if h < defaultMinPreviewHeight {
		h = defaultMinPreviewHeight
	}
	return w, h
}

func formatWarningSummary(warnings []string) string {
	if len(warnings) <= maxShownWarningItems {
		return strings.Join(warnings, ", ")
	}
	head := strings.Join(warnings[:maxShownWarningItems], ", ")
	return fmt.Sprintf("%s (+%d)", head, len(warnings)-maxShownWarningItems)
}
