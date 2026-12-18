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
	if z < MinLightboxZoom {
		return MinLightboxZoom
	}
	if z > MaxLightboxZoom {
		return MaxLightboxZoom
	}
	return z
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
			s.Gap(pad),
			s.Background(kit.Color(p.Raw.Background)),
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
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(6, pad),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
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
					s.SingleLine(true),
				)
				codeHeaderAction(t, icons.Minus, "Zoom out", "Lightbox zoom out", func() {
					state.ZoomLightbox(-StepLightboxZoom)
				})
				kit.TabularText(func() string {
					return fmt.Sprintf("%d%%", int(state.LightboxZoom.Get()*100+0.5))
				}, kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)), s.TextColor(kit.Color(p.TextMain)))
				codeHeaderAction(t, icons.Plus, "Zoom in", "Lightbox zoom in", func() {
					state.ZoomLightbox(StepLightboxZoom)
				})
				codeHeaderAction(t, icons.Refresh, "Reset", "Lightbox reset zoom", func() {
					state.ResetLightboxZoom()
				})
				codeHeaderAction(t, icons.Close, "Close", "Close image lightbox", func() {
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
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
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
}
