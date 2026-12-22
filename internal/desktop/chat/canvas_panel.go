package chat

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

const (
	// MinCanvasWidthPX is the minimum width of the right-side Canvas split pane.
	MinCanvasWidthPX float32 = 280
	// DefaultCanvasWidthPX is the initial width of the right-side Canvas pane.
	DefaultCanvasWidthPX float32 = 420
	// MaxCanvasWidthPX is the maximum width of the right-side Canvas split pane.
	MaxCanvasWidthPX float32 = 760
)

// ClampCanvasWidth clamps w into [MinCanvasWidthPX, MaxCanvasWidthPX].
func ClampCanvasWidth(w float32) float32 {
	if w <= 0 {
		return DefaultCanvasWidthPX
	}
	if w < MinCanvasWidthPX {
		return MinCanvasWidthPX
	}
	if w > MaxCanvasWidthPX {
		return MaxCanvasWidthPX
	}
	return w
}

// RenderCanvasPanel renders the collapsible, drag-resizable right-side OpenUI
// Canvas split panel attached to state.
func RenderCanvasPanel(t kit.Tokens, state *SessionState, actions ChatActions) ui.Element {
	if state == nil {
		return ui.Box()
	}
	t = kit.ResolveTokensOrDefault(t)
	ct := resolveChatTokens(t, state.FontScale.Peek())

	widthSig := state.CanvasWidth
	if widthSig == nil {
		widthSig = ui.NewSignal[float32](DefaultCanvasWidthPX)
	}

	var dragging bool
	var startScreenX float32
	var startWidth float32

	panel := ui.Row().Role(ui.RoleRegion).Label(t.T(i18n.KeyChatCanvasTitle)).Style(
		s.Dynamic(func() s.Attr {
			return s.Width(ClampCanvasWidth(widthSig.Get()))
		}),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.NoShrink(true),
		s.Background(ct.CanvasBG),
	)

	panel.Children(func() {
		divider := ui.Box().Label("Resize canvas").Style(
			s.Width(5),
			s.Height(s.Fill),
			s.NoShrink(true),
			s.Cursor(s.CursorResizeEW),
			s.BorderWidth(0, 0, 0, ct.BorderWidth),
			s.BorderColor(ct.HairlineSubtle),
			s.Hover(s.BorderColor(ct.LinkInk)),
		)
		divider.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				if ev.Button == 0 {
					dragging = true
					startScreenX = ev.Window.X
					startWidth = ClampCanvasWidth(widthSig.Peek())
				}
			case ui.PointerMove:
				if dragging {
					delta := startScreenX - ev.Window.X
					widthSig.Set(ClampCanvasWidth(startWidth + delta))
				}
			case ui.PointerRelease, ui.PointerCancel:
				dragging = false
			}
		})

		ui.Column().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Height(s.Fill),
			s.MinHeight(0),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.Row().Role(ui.RoleBanner).Label("Canvas header").Style(
				s.Width(s.Fill),
				s.Height(chatHeaderHeightPX),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(0, 10, 0, 12),
				s.BorderWidth(0, 0, ct.BorderWidth, 0),
				s.BorderColor(ct.HairlineSubtle),
			).Children(func() {
				icons.Render(icons.Sidebar, 14)
				ui.Text(func() string {
					if state.CanvasTitle != nil {
						if title := strings.TrimSpace(state.CanvasTitle.Get()); title != "" {
							return title
						}
					}
					return t.T(i18n.KeyChatCanvasTitle)
				}).Style(
					ct.sansStyle(ct.UISize, s.Semibold),
					s.TextColor(ct.StrongInk),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				chatGhostIconButton(
					ct,
					icons.Close,
					t.T(i18n.KeyChatCanvasClose),
					t.T(i18n.KeyChatCanvasClose),
					func() {
						state.CloseCanvas()
					},
				)
			})

			ui.Box().Label("Canvas body").Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Overflow(s.Scroll),
				s.Padding(12),
			).Children(func() {
				ui.Dynamic(func() {
					scale := DefaultFontScale
					if state.FontScale != nil {
						scale = state.FontScale.Get()
					}
					src := ""
					if state.CanvasSource != nil {
						src = strings.TrimSpace(state.CanvasSource.Get())
					}
					sid := ""
					if state.CanvasSurfaceID != nil {
						sid = state.CanvasSurfaceID.Get()
					}
					if src == "" {
						return
					}
					st := scaledChatTokens(t, scale)
					doc := openui.ParseBatch(chatOpenUILib(), src)
					if doc != nil && doc.Root != nil {
						openui.RenderDocument(openui.RenderProps{
							Tokens:            st,
							Doc:               doc,
							Runtime:           state.canvasRuntime(sid),
							OnAction:          canvasOpenUIAction(actions, sid),
							OnPreviewLightbox: openUILightboxHandler(state),
							OnQuoteAnnotate:   openUIQuoteAnnotateHandler(state),
							OnReportNotDrawn:  openUINotDrawnHandler(state, "canvas:"+sid, src),
							SourceText:        src,
							SurfaceID:         sid,
						})
						return
					}
					opts, _ := BuildChatMarkdownOptions(t, scale, actions, nil)
					BindChatMarkdownLightbox(opts, state)
					markdown.View(src, opts).Style(s.Width(s.Fill))
				})
			})
		})
	})

	return panel
}

func canvasOpenUIAction(actions ChatActions, sid string) func(openui.ActionEvent) {
	return func(ev openui.ActionEvent) {
		if actions != nil {
			actions.OpenUIAction("canvas:"+sid, ev)
		}
	}
}
