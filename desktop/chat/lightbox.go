package chat

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

const (
	MinLightboxZoom  float32 = 0.25
	MaxLightboxZoom  float32 = 8.0
	StepLightboxZoom float32 = 0.25

	lightboxZoomFactor       float32 = 1.25
	lightboxFitMarginPX      float32 = 96
	lightboxToolbarBtnSize   float32 = 32
	maxLightboxOriginalBytes int64   = 64 << 20
)

type LightboxImage struct {
	AttachmentID string
	Title        string
	Path         string
	Source       ui.ImageSource
	RawPNG       []byte
	NaturalW     float32
	NaturalH     float32
	galleryGen   uint64
	sourceURL    string
	fullRes      bool
}

func localLightboxImagePath(raw string) string {
	p := normalizeChatFilePath(raw)
	if p == "" || strings.Contains(p, "://") {
		return ""
	}
	return p
}

func needsLightboxOriginalDecode(img *LightboxImage) bool {
	if img == nil || img.fullRes {
		return false
	}
	if _, isSVG := img.Source.(*ui.SVG); isSVG {
		return false
	}
	return len(img.RawPNG) > 0 || localLightboxImagePath(img.Path) != ""
}

func decodeLightboxOriginalBitmap(raw []byte, path string) (*ui.Bitmap, float32, float32) {
	data := raw
	if len(data) == 0 {
		cleanPath := localLightboxImagePath(path)
		if cleanPath == "" {
			return nil, 0, 0
		}
		info, err := os.Stat(cleanPath)
		if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxLightboxOriginalBytes {
			return nil, 0, 0
		}
		fileBytes, err := os.ReadFile(cleanPath)
		if err != nil || len(fileBytes) == 0 {
			return nil, 0, 0
		}
		data = fileBytes
	}
	bmp, err := ui.DecodeBitmap(data)
	if err != nil || bmp == nil {
		return nil, 0, 0
	}
	w, h := bmp.Size()
	if w <= 0 || h <= 0 {
		return nil, 0, 0
	}
	return bmp, float32(w), float32(h)
}

func sameLightboxEntry(a, b *LightboxImage) bool {
	if a == nil || b == nil {
		return false
	}
	if a.AttachmentID != "" || b.AttachmentID != "" {
		return a.AttachmentID == b.AttachmentID
	}
	if a.Path != "" || b.Path != "" {
		return a.Path == b.Path && a.Title == b.Title
	}
	if a.sourceURL != "" || b.sourceURL != "" {
		return a.sourceURL == b.sourceURL
	}
	return a.Title == b.Title
}

// EncodeLightboxPNG returns PNG bytes for img from RawPNG or Path (transcoding non-PNG sources).
func EncodeLightboxPNG(img LightboxImage) ([]byte, error) {
	raw := img.RawPNG
	if len(raw) == 0 && strings.TrimSpace(img.Path) != "" {
		b, err := os.ReadFile(strings.TrimSpace(img.Path))
		if err != nil {
			return nil, err
		}
		raw = b
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("lightbox image bytes unavailable")
	}
	pngSig := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	if bytes.HasPrefix(raw, pngSig) {
		return raw, nil
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, decoded); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ClampLightboxZoom clamps z into [MinLightboxZoom, MaxLightboxZoom], defaulting NaN/Inf to 1.0.
func ClampLightboxZoom(z float32) float32 {
	if math.IsNaN(float64(z)) || math.IsInf(float64(z), 0) {
		return 1.0
	}
	return min(max(z, MinLightboxZoom), MaxLightboxZoom)
}

type lightboxSessionBinding struct {
	state *SessionState
}

var (
	lightboxSessionMu      sync.RWMutex
	lightboxSessionByScale = make(map[*ui.Signal[int]]*lightboxSessionBinding)
)

func registerLightboxSession(state *SessionState) func() {
	if state == nil || state.FontScale == nil {
		return func() {}
	}
	key := state.FontScale
	binding := &lightboxSessionBinding{state: state}
	lightboxSessionMu.Lock()
	lightboxSessionByScale[key] = binding
	lightboxSessionMu.Unlock()
	return func() {
		lightboxSessionMu.Lock()
		if lightboxSessionByScale[key] == binding {
			delete(lightboxSessionByScale, key)
		}
		lightboxSessionMu.Unlock()
	}
}

func lookupSessionByFontScale(scaleSig *ui.Signal[int]) *SessionState {
	if scaleSig == nil {
		return nil
	}
	lightboxSessionMu.RLock()
	binding := lightboxSessionByScale[scaleSig]
	lightboxSessionMu.RUnlock()
	if binding == nil {
		return nil
	}
	return binding.state
}

func resolveLightboxNaturalSize(img *LightboxImage) (float32, float32) {
	if img == nil {
		return 0, 0
	}
	if img.NaturalW > 0 && img.NaturalH > 0 {
		return img.NaturalW, img.NaturalH
	}
	return markdownImageDimensions(img.Source)
}

func computeLightboxFitSize(natW, natH, viewW, viewH float32) (float32, float32) {
	baseW, baseH := natW, natH
	if baseW <= 0 {
		baseW = 480
	}
	if baseH <= 0 {
		baseH = 320
	}
	availW := viewW - lightboxFitMarginPX
	availH := viewH - lightboxFitMarginPX
	if availW <= 64 || availH <= 64 {
		return baseW, baseH
	}
	fitScale := min(float32(1.0), min(availW/baseW, availH/baseH))
	if fitScale <= 0 {
		fitScale = 1.0
	}
	return baseW * fitScale, baseH * fitScale
}

func stepLightboxZoomFactor(state *SessionState, factor float32) float32 {
	if state == nil {
		return 1.0
	}
	cur := ClampLightboxZoom(state.LightboxZoom.Peek())
	next := ClampLightboxZoom(cur * factor)
	if math.Abs(float64(next-1.0)) < 0.01 {
		next = 1.0
	}
	state.LightboxZoom.Set(next)
	return next
}

func lightboxDisplayTitle(t kit.Tokens, img *LightboxImage) string {
	if img == nil {
		return t.T(i18n.KeyChatImagePreview)
	}
	if title := strings.TrimSpace(img.Title); title != "" {
		if title == "Image" {
			return t.T(i18n.KeyChatImageFallback)
		}
		return title
	}
	if p := strings.TrimSpace(img.Path); p != "" {
		if base := filepath.Base(p); base != "" && base != "." {
			return base
		}
		return p
	}
	return t.T(i18n.KeyChatImagePreview)
}

func lightboxIconButton(
	ct chatTokens,
	label, tooltip string,
	onClick func(),
	content func(),
	extra ...s.Attr,
) ui.Element {
	attrs := ct.ghostIconButtonStyle(
		lightboxToolbarBtnSize,
		ChatRadiusSM,
		s.Disabled(s.Opacity(0.36), s.Background(s.Transparent), s.Cursor(s.CursorDefault)),
	)
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().KeepFocus().
		Style(append(attrs, extra...)...)
	btn.OnClick(onClick)
	btn.Children(content)
	return btn
}

func lightboxSurfaceAttrs(ct chatTokens, radius float32, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 5+len(extra))
	attrs = append(attrs,
		s.Radius(radius),
		s.Background(ct.PopoverBG.Alpha(0.88)),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineDefault),
		ct.popoverShadowAttr(),
	)
	return append(attrs, extra...)
}

func RenderImageLightbox(t kit.Tokens, state *SessionState) {
	if state == nil {
		return
	}
	unbind := registerLightboxSession(state)
	ui.OnCleanup(unbind)

	isOpen := ui.NewMemo(func() bool {
		return state.Lightbox.Get() != nil
	})

	ui.Show(isOpen, func() {
		baseCT := resolveChatTokens(t, state.FontScale.Peek())
		c := ui.Current()
		panX := ui.NewSignal[float32](0)
		panY := ui.NewSignal[float32](0)
		dragging := ui.NewSignal(false)
		copied := ui.NewSignal(false)
		var cancelCopy func()
		alive := true
		var loadSeq uint64
		ui.OnCleanup(func() {
			alive = false
			loadSeq++
			if cancelCopy != nil {
				cancelCopy()
			}
			resetSessionLightboxGallery(state)
		})

		requestOriginalDecode := func(target *LightboxImage) {
			loadSeq++
			if !needsLightboxOriginalDecode(target) || c == nil {
				return
			}
			seq := loadSeq
			rawCopy := target.RawPNG
			pathCopy := target.Path
			go func() {
				bmp, natW, natH := decodeLightboxOriginalBitmap(rawCopy, pathCopy)
				if bmp == nil {
					return
				}
				c.Post(func() {
					if !alive || seq != loadSeq || state.Lightbox.Peek() != target {
						return
					}
					bmp.ReleasePixels()
					upgraded := *target
					upgraded.Source = bmp
					upgraded.NaturalW = natW
					upgraded.NaturalH = natH
					upgraded.fullRes = true
					state.Lightbox.Set(&upgraded)
				})
			}()
		}

		resetTransient := func() {
			if panX.Peek() != 0 {
				panX.Set(0)
			}
			if panY.Peek() != 0 {
				panY.Set(0)
			}
			if dragging.Peek() {
				dragging.Set(false)
			}
			if copied.Peek() {
				copied.Set(false)
			}
		}

		scrim := ui.Box().Style(
			s.Position(s.Absolute),
			s.Top(0),
			s.Left(0),
			s.Right(0),
			s.Bottom(0),
			s.ZIndex(30),
			s.Background(baseCT.LightboxScrimBG),
			kit.ModalBackdropMotion(),
		)
		scrim.OnClick(func() { state.CloseLightbox() })

		overlay := ui.Box().Role(ui.RoleDialog).Label("Image lightbox").Focusable().Style(
			s.Position(s.Absolute),
			s.Top(0),
			s.Left(0),
			s.Right(0),
			s.Bottom(0),
			s.ZIndex(31),
			s.Overflow(s.Clip),
			kit.ModalPanelMotion(),
		)
		overlaySize := overlay.Size()

		panLimits := func() (float32, float32) {
			sz := overlaySize.Peek()
			z := ClampLightboxZoom(state.LightboxZoom.Peek())
			if z <= 1.0 || sz.Width <= 0 || sz.Height <= 0 {
				return 0, 0
			}
			natW, natH := resolveLightboxNaturalSize(state.Lightbox.Peek())
			fitW, fitH := computeLightboxFitSize(natW, natH, sz.Width, sz.Height)
			maxX := max((fitW*z-sz.Width)/2+48, 0)
			maxY := max((fitH*z-sz.Height)/2+48, 0)
			return maxX, maxY
		}

		clampPan := func(x, y float32) (float32, float32) {
			maxX, maxY := panLimits()
			if maxX == 0 && maxY == 0 {
				return 0, 0
			}
			return min(max(x, -maxX), maxX), min(max(y, -maxY), maxY)
		}

		syncPanAfterZoom := func(z float32) {
			if z <= 1.0 {
				panX.Set(0)
				panY.Set(0)
				return
			}
			cx, cy := clampPan(panX.Peek(), panY.Peek())
			panX.Set(cx)
			panY.Set(cy)
		}

		zoomAt := func(factor, anchorX, anchorY float32) {
			if factor <= 0 || math.IsNaN(float64(factor)) || math.IsInf(float64(factor), 0) {
				return
			}
			oldZ := ClampLightboxZoom(state.LightboxZoom.Peek())
			nextZ := ClampLightboxZoom(oldZ * factor)
			if math.Abs(float64(nextZ-1.0)) < 0.015 {
				nextZ = 1.0
			}
			sz := overlaySize.Peek()
			nx, ny := kit.ZoomAroundAnchor(oldZ, nextZ, panX.Peek(), panY.Peek(), anchorX, anchorY, sz.Width, sz.Height)
			state.LightboxZoom.Set(nextZ)
			if nextZ <= 1.0 {
				panX.Set(0)
				panY.Set(0)
				return
			}
			cx, cy := clampPan(nx, ny)
			panX.Set(cx)
			panY.Set(cy)
		}

		zoomIn := func() {
			z := stepLightboxZoomFactor(state, lightboxZoomFactor)
			syncPanAfterZoom(z)
		}

		zoomOut := func() {
			z := stepLightboxZoomFactor(state, 1/lightboxZoomFactor)
			syncPanAfterZoom(z)
		}

		resetView := func() {
			state.ResetLightboxZoom()
			panX.Set(0)
			panY.Set(0)
		}

		overlay.OnKey(func(ev ui.KeyEvent) bool {
			switch {
			case ev.Key == ui.KeyEscape:
				state.CloseLightbox()
				return true
			case ev.Mods == 0 && ev.Key == ui.KeyLeft:
				state.StepLightboxGallery(-1)
				return true
			case ev.Mods == 0 && ev.Key == ui.KeyRight:
				state.StepLightboxGallery(1)
				return true
			case ev.Key == ui.KeyEqual || ev.Code == ui.CodeNumpadAdd:
				zoomIn()
				return true
			case ev.Key == ui.KeyMinus || ev.Code == ui.CodeNumpadSubtract:
				zoomOut()
				return true
			case ev.Key == ui.Key0 || ev.Code == ui.CodeNumpad0:
				resetView()
				return true
			}
			return false
		})

		overlay.OnScroll(func(ev ui.ScrollEvent) bool {
			if ev.Mods&(ui.Ctrl|ui.Cmd) != 0 {
				if ev.DY != 0 {
					zoomAt(kit.ZoomWheelFactor(ev.DY, ev.Precise), ev.X, ev.Y)
				}
				return true
			}
			if !ev.Precise {
				if ev.DY != 0 {
					zoomAt(kit.ZoomWheelFactor(ev.DY, false), ev.X, ev.Y)
				}
				return true
			}
			z := ClampLightboxZoom(state.LightboxZoom.Peek())
			maxX, maxY := panLimits()
			if z > 1.0 && (maxX > 0 || maxY > 0) {
				cx, cy := clampPan(panX.Peek()-ev.DX, panY.Peek()-ev.DY)
				panX.Set(cx)
				panY.Set(cy)
				return true
			}
			if ev.DY != 0 && (maxX == 0 && maxY == 0) {
				zoomAt(kit.ZoomWheelFactor(ev.DY, true), ev.X, ev.Y)
			}
			return true
		})

		overlay.OnPinch(func(p ui.Pinch) {
			if p.Scale > 0 && p.Scale != 1 {
				zoomAt(p.Scale, p.X, p.Y)
			}
		})

		overlay.Focus()
		if c != nil {
			c.Post(func() { overlay.Focus() })
		}
		requestOriginalDecode(state.Lightbox.Peek())
		ui.Watch(state.Lightbox.Get, func(cur, prev *LightboxImage) {
			if cur != nil && prev != nil && cur.fullRes && !prev.fullRes && sameLightboxEntry(cur, prev) {
				return
			}
			resetTransient()
			if cur != nil && cur != prev {
				overlay.Focus()
				requestOriginalDecode(cur)
			}
		})
		if state.LightboxIndex != nil {
			ui.Watch(state.LightboxIndex.Get, func(cur, prev int) {
				if cur != prev && cur >= 0 && state.Lightbox.Peek() != nil {
					overlay.Focus()
				}
			})
		}

		overlay.Children(func() {
			stage := ui.Box().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Overflow(s.Clip),
				s.ZIndex(1),
			)
			stage.OnClick(func() { state.CloseLightbox() })
			stage.Children(func() {
				ui.Dynamic(func() {
					img := state.Lightbox.Get()
					if img == nil {
						return
					}
					ct := resolveChatTokens(t, state.FontScale.Get())
					natW, natH := resolveLightboxNaturalSize(img)
					title := lightboxDisplayTitle(t, img)

					var dragActive bool
					var dragStartWin ui.Point
					var dragStartPanX, dragStartPanY float32

					imgFrame := ui.Box().Style(
						s.Dynamic(func() s.Attr {
							z := ClampLightboxZoom(state.LightboxZoom.Get())
							curX, curY := panX.Get(), panY.Get()
							if z <= 1.0 {
								curX, curY = 0, 0
							}
							cursor := s.CursorDefault
							if dragging.Get() {
								cursor = s.CursorGrabbing
							} else if z > 1.0 {
								cursor = s.CursorGrab
							}
							return s.Of(s.X(curX), s.Y(curY), s.Cursor(cursor))
						}),
					)
					imgFrame.OnClick(func() {})
					imgFrame.OnPointer(func(ev ui.PointerEvent) {
						switch ev.Kind {
						case ui.PointerPress:
							if ev.Button != 0 {
								return
							}
							if ev.Clicks >= 2 {
								if ClampLightboxZoom(state.LightboxZoom.Peek()) > 1.0 {
									resetView()
								} else {
									state.LightboxZoom.Set(2.0)
									syncPanAfterZoom(2.0)
								}
								return
							}
							if ClampLightboxZoom(state.LightboxZoom.Peek()) > 1.0 {
								dragActive = true
								dragStartWin = ev.Window
								dragStartPanX = panX.Peek()
								dragStartPanY = panY.Peek()
								dragging.Set(true)
							}
						case ui.PointerMove:
							if !dragActive {
								return
							}
							dx := ev.Window.X - dragStartWin.X
							dy := ev.Window.Y - dragStartWin.Y
							cx, cy := clampPan(dragStartPanX+dx, dragStartPanY+dy)
							panX.Set(cx)
							panY.Set(cy)
						case ui.PointerRelease, ui.PointerCancel:
							if dragActive {
								dragActive = false
								dragging.Set(false)
							}
						}
					})
					imgFrame.Children(func() {
						imgSizeAttr := s.Dynamic(func() s.Attr {
							sz := overlaySize.Get()
							z := ClampLightboxZoom(state.LightboxZoom.Get())
							fitW, fitH := computeLightboxFitSize(natW, natH, sz.Width, sz.Height)
							return s.Of(s.Width(fitW*z), s.Height(fitH*z))
						})
						switch src := img.Source.(type) {
						case *ui.Bitmap:
							if src != nil {
								ui.Image(src).Fit(ui.Contain).Label(title).Style(imgSizeAttr)
								return
							}
						case *ui.SVG:
							if src != nil {
								ui.Image(src).Fit(ui.Contain).Label(title).Style(imgSizeAttr)
								return
							}
						}
						ui.Column().Style(lightboxSurfaceAttrs(ct, ChatRadiusLG,
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Gap(6),
							s.Padding(20, 24),
						)...).Children(func() {
							ui.Box().Style(s.TextColor(ct.MutedInk)).Children(func() {
								icons.Render(icons.Image, 24)
							})
							ui.Text(title).Style(
								ct.sansStyle(ct.BodySize, s.Medium),
								s.TextColor(ct.StrongInk),
							)
							if img.Path != "" {
								ui.Text(img.Path).Style(
									ct.monoStyle(ct.CaptionSize),
									s.TextColor(ct.MutedInk),
								)
							}
						})
					})
				})
			})

			titlePill := ui.Row().Style(lightboxSurfaceAttrs(baseCT, ChatRadiusMD,
				s.Position(s.Absolute),
				s.Top(16),
				s.Left(16),
				s.ZIndex(2),
				s.MaxWidth(s.Percent(45)),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(6, 10),
			)...)
			titlePill.OnClick(func() {})
			titlePill.Children(func() {
				ui.Text(func() string {
					img := state.Lightbox.Get()
					if img == nil {
						return ""
					}
					return lightboxDisplayTitle(t, img)
				}).Style(
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						return ct.sansStyle(ct.UISize, s.Medium)
					}),
					s.TextColor(baseCT.StrongInk),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
				ui.Show(func() bool {
					img := state.Lightbox.Get()
					if img == nil {
						return false
					}
					natW, natH := resolveLightboxNaturalSize(img)
					return natW > 0 && natH > 0
				}, func() {
					ui.Text(func() string {
						img := state.Lightbox.Get()
						if img == nil {
							return ""
						}
						natW, natH := resolveLightboxNaturalSize(img)
						if natW <= 0 || natH <= 0 {
							return ""
						}
						return fmt.Sprintf("%d \u00d7 %d", int(natW+0.5), int(natH+0.5))
					}).Style(
						s.Dynamic(func() s.Attr {
							ct := resolveChatTokens(t, state.FontScale.Get())
							return ct.tabularSansStyle(ct.CaptionSize, s.Regular)
						}),
						s.TextColor(baseCT.MutedInk),
						s.NoWrap(true),
						s.NoShrink(true),
					)
				})
			})

			toolbar := ui.Row().Style(lightboxSurfaceAttrs(baseCT, ChatRadiusMD,
				s.Position(s.Absolute),
				s.Top(16),
				s.Right(16),
				s.ZIndex(2),
				s.Align(s.Center),
				s.Gap(2),
				s.Padding(3),
			)...)
			toolbar.OnClick(func() {})
			toolbar.Children(func() {
				if state.Gallery != nil && state.LightboxIndex != nil {
					ui.Dynamic(func() {
						gallery := state.Gallery.Get()
						idx := state.LightboxIndex.Get()
						if len(gallery) <= 1 {
							return
						}
						ct := resolveChatTokens(t, state.FontScale.Get())
						lightboxIconButton(ct, "Previous image", t.T(i18n.KeyChatPreviousImage), func() {
							state.StepLightboxGallery(-1)
						}, func() {
							icons.Render(icons.ChevronLeft, 15)
						}).Disabled(idx <= 0)

						lightboxIconButton(ct, "Next image", t.T(i18n.KeyChatNextImage), func() {
							state.StepLightboxGallery(1)
						}, func() {
							icons.Render(icons.ChevronRight, 15)
						}).Disabled(idx >= len(gallery)-1)

						ui.Text(fmt.Sprintf("%d / %d", idx+1, len(gallery))).Style(
							ct.tabularSansStyle(ct.CaptionSize, s.Regular),
							s.TextColor(ct.MutedInk),
							s.Padding(0, 6),
							s.NoWrap(true),
							s.NoShrink(true),
						)
						renderChatVerticalDivider(ct, 3)
					})
				}

				lightboxIconButton(baseCT, "Lightbox zoom out", t.T(i18n.KeyChatZoomOut), zoomOut, func() {
					icons.Render(icons.Minus, 15)
				}).Disabled(func() bool {
					return ClampLightboxZoom(state.LightboxZoom.Get()) <= MinLightboxZoom
				})

				lightboxIconButton(baseCT, "Lightbox zoom in", t.T(i18n.KeyChatZoomIn), zoomIn, func() {
					icons.Render(icons.Plus, 15)
				}).Disabled(func() bool {
					return ClampLightboxZoom(state.LightboxZoom.Get()) >= MaxLightboxZoom
				})

				lightboxIconButton(baseCT, "Lightbox reset zoom", t.T(i18n.KeyChatFitToScreen0), resetView, func() {
					icons.Render(icons.Refresh, 15)
				})

				renderChatVerticalDivider(baseCT, 3)

				ui.Dynamic(func() {
					img := state.Lightbox.Get()
					if img == nil {
						return
					}
					ct := resolveChatTokens(t, state.FontScale.Get())
					canCopy := state.OnCopyImage != nil || len(img.RawPNG) > 0 || img.Path != ""
					lightboxIconButton(ct, "Copy image as PNG", t.T(i18n.KeyChatCopyAsPng), func() {
						if state.OnCopyImage != nil {
							state.OnCopyImage(*img)
						} else if pngBytes, err := EncodeLightboxPNG(*img); err == nil && len(pngBytes) > 0 && c != nil {
							item := transfer.NewItem(transfer.Bytes(transfer.PNG, pngBytes))
							c.Clipboard().SetData(transfer.New(item))
						} else if img.Path != "" && c != nil {
							c.WriteClipboard(img.Path)
						} else {
							return
						}
						copied.Set(true)
						if cancelCopy != nil {
							cancelCopy()
						}
						if c != nil {
							cancelCopy = c.After(kit.CopyConfirmDuration, func() { copied.Set(false) })
						}
					}, func() {
						ui.Show(copied, func() {
							ui.Box().Style(s.Align(s.Center), s.Justify(s.Center), kit.IconSwapMotion()).Children(func() {
								icons.Render(icons.Check, 15)
							})
						}, func() {
							ui.Box().Style(s.Align(s.Center), s.Justify(s.Center), kit.IconSwapMotion()).Children(func() {
								icons.Render(icons.Copy, 15)
							})
						})
					}, s.When(copied, s.TextColor(ct.SuccessInk))).Disabled(!canCopy)

					canDownload := state.OnDownloadImage != nil && (img.Path != "" || len(img.RawPNG) > 0 || img.Source != nil)
					lightboxIconButton(ct, "Download image", t.T(i18n.KeyChatDownloadImage), func() {
						if state.OnDownloadImage != nil {
							state.OnDownloadImage(*img)
						}
					}, func() {
						icons.Render(icons.Download, 15)
					}).Disabled(!canDownload)

					if img.Path != "" && state.OnOpenImageFile != nil {
						lightboxIconButton(ct, "Open image file", t.T(i18n.KeyCommonOpenFile), func() {
							state.OnOpenImageFile(img.Path)
						}, func() {
							icons.Render(icons.ExternalLink, 15)
						})
					}
				})

				lightboxIconButton(baseCT, "Close image lightbox", t.T(i18n.KeyChatCloseEsc), func() {
					state.CloseLightbox()
				}, func() {
					icons.Render(icons.Close, 15)
				})
			})
		})
	})
}
