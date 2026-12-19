package chat

import (
	"fmt"
	"math"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// MinLightboxZoom bounds zoom-out scale in the native image lightbox.
	MinLightboxZoom float32 = 0.5
	// MaxLightboxZoom bounds zoom-in scale in the native image lightbox.
	MaxLightboxZoom float32 = 4.0
	// StepLightboxZoom is the per-click zoom increment in the image lightbox.
	StepLightboxZoom float32 = 0.25
)

// LightboxImage describes an attachment or inline image opened in the native
// modal preview lightbox.
type LightboxImage struct {
	AttachmentID string
	Title        string
	Path         string
	Source       ui.ImageSource
	NaturalW     float32
	NaturalH     float32
}

// ClampLightboxZoom clamps z into [MinLightboxZoom, MaxLightboxZoom],
// falling back to 1.0 when z is NaN or infinite.
func ClampLightboxZoom(z float32) float32 {
	if math.IsNaN(float64(z)) || math.IsInf(float64(z), 0) {
		return 1.0
	}
	return min(max(z, MinLightboxZoom), MaxLightboxZoom)
}

// RenderImageLightbox mounts the native modal image preview overlay with zoom
// in/out/reset controls and Esc / backdrop close.
func RenderImageLightbox(t kit.Tokens, state *SessionState) {
	if state == nil {
		return
	}
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	ui.Dynamic(func() {
		img := state.Lightbox.Get()
		if img == nil {
			return
		}
		overlay := ui.Column().Role(ui.RoleDialog).Label("Image lightbox").Focusable().Style(
			s.Position(s.Absolute),
			s.Top(0),
			s.Left(0),
			s.Right(0),
			s.Bottom(0),
			s.ZIndex(30),
			s.Padding(pad*2),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(kit.DialogScrim(p)),
		)
		overlay.OnKey(func(ev ui.KeyEvent) bool {
			switch ev.Key {
			case ui.KeyEscape:
				state.CloseLightbox()
				return true
			case ui.KeyEqual:
				state.ZoomLightbox(StepLightboxZoom)
				return true
			case ui.KeyMinus:
				state.ZoomLightbox(-StepLightboxZoom)
				return true
			}
			return false
		})
		overlay.Children(func() {
			frame := ui.Column().Style(
				chatSurfaceAttrs(
					t,
					kit.Color(p.Raw.Background),
					kit.Color(p.Outline),
					kit.RadiusLG,
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.Overflow(s.Clip),
					kit.DialogShadow(p),
				)...,
			)
			frame.OnPressOutside(func() { state.CloseLightbox() })
			frame.Children(func() {
				ui.Row().Style(
					headerBarAttrs(
						t,
						kit.Color(p.Surface1),
						kit.Color(p.Outline),
						s.NoShrink(true),
						s.Gap(6),
						s.Padding(8, 12),
					)...,
				).Children(func() {
					title := img.Title
					if title == "" {
						title = img.Path
					}
					if title == "" {
						title = "Image preview"
					}
					ui.Text(title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
						s.Grow(1),
						s.MinWidth(0),
						s.SingleLine(true),
					)
					lightboxHeaderAction(t, icons.Minus, "Zoom out", "Lightbox zoom out", func() {
						state.ZoomLightbox(-StepLightboxZoom)
					})
					kit.TabularText(func() string {
						return fmt.Sprintf("%d%%", int(state.LightboxZoom.Get()*100+0.5))
					}, kit.MonoMicroAttrs(t, "100%"), s.TextColor(kit.Color(p.TextMain)), s.MinWidth(42), s.TextAlign(s.Center))
					lightboxHeaderAction(t, icons.Plus, "Zoom in", "Lightbox zoom in", func() {
						state.ZoomLightbox(StepLightboxZoom)
					})
					lightboxHeaderAction(t, icons.Refresh, "Reset", "Lightbox reset zoom", func() {
						state.ResetLightboxZoom()
					})
					kit.CloseButton(t, "Close image lightbox", kit.IconButtonStandard, func() {
						state.CloseLightbox()
					})
				})

				canvas := ui.Box().Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Overflow(s.Scroll),
					s.Background(kit.Color(p.Raw.Background)),
				)
				canvas.Children(func() {
					baseW := img.NaturalW
					baseH := img.NaturalH
					if baseW <= 0 {
						baseW = 480
					}
					if baseH <= 0 {
						baseH = 320
					}
					zoomStyle := s.Dynamic(func() s.Attr {
						z := state.LightboxZoom.Get()
						return s.Of(s.Width(baseW*z), s.Height(baseH*z))
					})
					switch src := img.Source.(type) {
					case *ui.Bitmap:
						if src != nil {
							ui.Image(src).Style(zoomStyle)
							return
						}
					case *ui.SVG:
						if src != nil {
							ui.Image(src).Style(zoomStyle)
							return
						}
					}
					ui.Column().Style(s.Align(s.Center), s.Gap(4), s.Padding(pad*2)).Children(func() {
						ui.Text(img.Title).Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
						if img.Path != "" {
							ui.Text(img.Path).Style(kit.ApplyTerminalFont(t.TerminalFont), s.TextColor(kit.Color(p.TextSub)))
						}
					})
				})
			})
		})
	})
}
