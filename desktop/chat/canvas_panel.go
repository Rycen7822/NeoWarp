package chat

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

const (
	MinCanvasWidthPX     float32 = 280
	DefaultCanvasWidthPX float32 = 420
	MaxCanvasWidthPX     float32 = 760
)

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

func RenderCanvasPanel(t kit.Tokens, state *SessionState, actions ChatActions) ui.Element {
	if state == nil {
		return ui.Box()
	}
	t = kit.ResolveTokensOrDefault(t)
	initScale := DefaultFontScale
	if state.FontScale != nil {
		initScale = state.FontScale.Peek()
	}
	ct := resolveChatTokens(t, initScale)

	widthSig := state.CanvasWidth
	if widthSig == nil {
		widthSig = ui.NewSignal[float32](DefaultCanvasWidthPX)
	}
	canvasPaused := ui.NewMemo(func() bool {
		if state.CanvasOpen != nil && !state.CanvasOpen.Get() {
			return true
		}
		if state.EnableOpenUI && state.OpenUIHostPaused != nil && state.OpenUIHostPaused.Get() {
			return true
		}
		return false
	})

	var dragging bool
	var startScreenX float32
	var startWidth float32

	panel := ui.Row().Role(ui.RoleRegion).Label(t.T(i18n.KeyChatCanvasTitle)).Style(
		s.Dynamic(func() s.Attr {
			return s.Width(ClampCanvasWidth(widthSig.Get()))
		}),
		s.MaxWidth(s.Percent(60)),
		s.MinWidth(0),
		s.Shrink(1),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Overflow(s.Clip),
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
			renderCanvasHeader(t, ct, state)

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
					canvasID := ""
					if state.CanvasID != nil {
						canvasID = strings.TrimSpace(state.CanvasID.Get())
					}
					sid := ""
					if state.CanvasSurfaceID != nil {
						sid = strings.TrimSpace(state.CanvasSurfaceID.Get())
					}
					runtimeKey := canvasID
					if runtimeKey == "" {
						runtimeKey = sid
					}
					if src == "" {
						return
					}
					st := scaledChatTokens(t, scale)
					doc := openui.ParseBatch(chatOpenUILib(), src)
					surfaceID := "canvas:" + runtimeKey
					if doc != nil && doc.Root != nil {
						if ctxJSON := state.canvasContextJSON(); ctxJSON != "" {
							doc.ContextJSON = ctxJSON
						}
						rt := state.canvasRuntime(runtimeKey)
						state.hydrateCanvasState(rt)
						state.clearOpenUINotDrawn(surfaceID)
						var livePolicy ui.Reader[openui.LivePolicy]
						if state.EnableOpenUI {
							livePolicy = state.OpenUILivePolicy
						}
						openui.RenderDocument(openui.RenderProps{
							Tokens:            st,
							Doc:               doc,
							Runtime:           rt,
							HostPaused:        canvasPaused,
							Policy:            livePolicy,
							OnAction:          canvasOpenUIAction(actions, runtimeKey),
							OnPreviewLightbox: openUILightboxHandler(state),
							OnQuoteAnnotate:   canvasQuoteAnnotateHandler(state),
							OnReportNotDrawn:  openUINotDrawnHandler(state, surfaceID, src),
							SourceText:        src,
							SurfaceID:         runtimeKey,
						})
						return
					}
					var diags []openui.Diagnostic
					if doc != nil {
						diags = doc.Errors
					}
					state.reportOpenUINotDrawn(surfaceID, src, diags)
					if doc != nil && (len(doc.Statements) > 0 || len(doc.Queries) > 0 ||
						len(doc.Mutations) > 0 || len(doc.StateDefaults) > 0) {
						renderCanvasOpenUIError(t, scale, diags)
						return
					}
					cache, loadImg := lookupSessionImageLoader(state)
					opts, _ := buildChatMarkdownOptionsWithLoader(t, scale, actions, cache, loadImg)
					BindChatMarkdownLightbox(opts, state)
					markdown.View(src, opts).Style(s.Width(s.Fill))
				})
			})
		})
	})

	return panel
}

func renderCanvasOpenUIError(t kit.Tokens, scale int, diags []openui.Diagnostic) {
	ct := resolveChatTokens(t, scale)
	msg := t.T(i18n.KeyDeclarativeInvalidArtifactViewPayload)
	if len(diags) > 0 && strings.TrimSpace(diags[0].Message) != "" {
		msg = diags[0].Message
	}
	ui.Row().Role(ui.RoleStatus).Label("Canvas OpenUI error").Style(
		s.Width(s.Fill),
		s.Align(s.Start),
		s.Gap(8),
		s.Padding(10, 12),
		s.Radius(ChatRadiusMD),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		ui.Box().Style(s.TextColor(ct.WarnInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.AlertTriangle, 15)
		})
		ui.Text(msg).Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.MutedInk),
			s.Grow(1),
			s.MinWidth(0),
		)
	})
}

func renderCanvasHeader(t kit.Tokens, ct chatTokens, state *SessionState) {
	curScale := func() int {
		if state != nil && state.FontScale != nil {
			return state.FontScale.Get()
		}
		return DefaultFontScale
	}
	ui.Row().Role(ui.RoleBanner).Label("Canvas header").Style(
		s.Width(s.Fill),
		s.MinHeight(kit.HeaderHeight(t.Ruler)),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(4, 8, 4, 10),
		s.BorderWidth(0, 0, ct.BorderWidth, 0),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		ui.Row().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Shrink(1),
			s.Wrap(true),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(4),
		).Children(func() {
			ui.Row().Style(
				s.Grow(1),
				s.MinWidth(72),
				s.Shrink(1),
				s.MinHeight(28),
				s.Align(s.Center),
				s.Gap(6),
				s.Overflow(s.Clip),
			).Children(func() {
				ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Sidebar, 14)
				})
				ui.Text(func() string {
					if state.CanvasTitle != nil {
						if title := strings.TrimSpace(state.CanvasTitle.Get()); title != "" {
							return title
						}
					}
					return t.T(i18n.KeyChatCanvasTitle)
				}).Style(
					s.Dynamic(func() s.Attr {
						sct := resolveChatTokens(t, curScale())
						return sct.sansStyle(sct.UISize, s.Semibold)
					}),
					s.TextColor(ct.StrongInk),
					s.SingleLine(true),
					s.Ellipsis("\u2026"),
					s.Grow(1),
					s.MinWidth(0),
					s.Shrink(1),
				)
				if state.CanvasRevision != nil {
					hasRev := ui.NewMemo(func() bool { return state.CanvasRevision.Get() > 0 })
					ui.Show(hasRev, func() {
						ui.Row().Style(
							s.Align(s.Center),
							s.Padding(2, 6),
							s.Radius(ChatRadiusSM),
							s.Background(ct.SubtleFill),
							s.BorderWidth(ct.BorderWidth),
							s.BorderColor(ct.HairlineSubtle),
							s.NoShrink(true),
						).Children(func() {
							kit.TabularText(func() string {
								return fmt.Sprintf("v%d", state.CanvasRevision.Get())
							}, s.Dynamic(func() s.Attr {
								sct := resolveChatTokens(t, curScale())
								return sct.sansStyle(sct.MicroSize, s.Medium)
							}), s.TextColor(ct.MutedInk), s.NoWrap(true))
						})
					})
				}
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(2), s.Wrap(true), s.MinWidth(0), s.Shrink(1)).Children(func() {
				if state.CanvasList != nil {
					hasMulti := ui.NewMemo(func() bool { return len(state.CanvasList.Get()) > 1 })
					ui.Show(hasMulti, func() {
						switchOpen := ui.NewSignal(false)
						lbl := t.T(i18n.KeyChatCanvasSwitch)
						anchor := chatGhostIconButton(ct, icons.Swap, lbl, lbl, func() {
							switchOpen.Set(!switchOpen.Peek())
						})
						renderCanvasSwitchPopover(ct, state, anchor, switchOpen)
					})
				}
				if state.CanvasCanUndo != nil && state.OnCanvasUndo != nil {
					ui.Show(state.CanvasCanUndo, func() {
						lbl := t.T(i18n.KeyChatCanvasUndo)
						chatGhostIconButton(ct, icons.History, lbl, lbl, func() {
							if state.OnCanvasUndo != nil {
								state.OnCanvasUndo(canvasPersistedIDPeek(state))
							}
						})
					})
				}
				if state.OnCanvasPinToBoard != nil {
					hasBoard := ui.NewMemo(func() bool {
						return state.CanvasBoardID != nil && strings.TrimSpace(state.CanvasBoardID.Get()) != ""
					})
					ui.Show(hasBoard, func() {
						lbl := t.T(i18n.KeyChatCanvasUpdateBoard)
						chatGhostIconButton(ct, icons.Pin, lbl, lbl, func() {
							fireCanvasPinToBoard(state)
						}, s.TextColor(ct.LinkInk))
					}, func() {
						lbl := t.T(i18n.KeyChatCanvasPinToBoard)
						chatGhostIconButton(ct, icons.Pin, lbl, lbl, func() {
							fireCanvasPinToBoard(state)
						})
					})
				}
				if state.OnCanvasSaveWarehouse != nil {
					lbl := t.T(i18n.KeyChatCanvasSaveWarehouse)
					chatGhostIconButton(ct, icons.Inbox, lbl, lbl, func() {
						fireCanvasSaveWarehouse(state)
					})
				}
				if state.OnCanvasFromWarehouse != nil {
					lbl := t.T(i18n.KeyChatCanvasFromWarehouse)
					chatGhostIconButton(ct, icons.FolderOpen, lbl, lbl, func() {
						if state.OnCanvasFromWarehouse != nil {
							state.OnCanvasFromWarehouse()
						}
					})
				}
			})
		})
		ui.Box().Style(s.NoShrink(true)).Children(func() {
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
	})
}

func renderCanvasSwitchPopover(
	ct chatTokens,
	state *SessionState,
	anchor ui.Element,
	open *ui.Signal[bool],
) {
	ui.PopoverBase(anchor, open, func(panel ui.Element) {
		panelAttrs := ct.popoverCardMotionStyle(224, 280, ui.SideBottom, s.End)
		panelAttrs = append(panelAttrs, s.Padding(4), s.Gap(2), s.MaxHeight(260), s.Overflow(s.Scroll))
		panel.KeepFocus().Style(panelAttrs...)

		ui.Dynamic(func() {
			if state.CanvasList == nil {
				return
			}
			curID := ""
			if state.CanvasID != nil {
				curID = strings.TrimSpace(state.CanvasID.Get())
			}
			for _, item := range state.CanvasList.Get() {
				entry := item
				title := strings.TrimSpace(entry.Title)
				if title == "" {
					title = entry.ID
				}
				active := entry.ID != "" && entry.ID == curID
				bg := s.Transparent
				ink := ct.BodyInk
				if active {
					bg = ct.ActiveBG
					ink = ct.StrongInk
				}
				row := ui.Row().Role(ui.RoleButton).Label(title).Focusable().KeepFocus().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(6, 8),
					s.Radius(ChatRadiusSM),
					s.Background(bg),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.HoverBG)),
					ct.focusRingAttr(),
				)
				row.OnClick(func() {
					open.Set(false)
					if state.OnCanvasSelect != nil {
						state.OnCanvasSelect(entry.ID)
					}
				})
				row.Children(func() {
					ui.Text(title).Style(
						ct.sansStyle(ct.CaptionSize, s.Medium),
						s.TextColor(ink),
						s.SingleLine(true),
						s.Grow(1),
						s.MinWidth(0),
					)
					if entry.Revision > 0 {
						kit.TabularText(
							fmt.Sprintf("v%d", entry.Revision),
							ct.sansStyle(ct.MicroSize, s.Regular),
							s.TextColor(ct.MutedInk),
							s.NoWrap(true),
						)
					}
				})
			}
		})
	}, ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: 4})
}

func canvasPersistedIDPeek(state *SessionState) string {
	if state == nil || state.CanvasID == nil {
		return ""
	}
	return strings.TrimSpace(state.CanvasID.Peek())
}

func fireCanvasPinToBoard(state *SessionState) {
	if state == nil || state.OnCanvasPinToBoard == nil {
		return
	}
	boardID := ""
	if state.CanvasBoardID != nil {
		boardID = strings.TrimSpace(state.CanvasBoardID.Peek())
	}
	title := ""
	if state.CanvasTitle != nil {
		title = strings.TrimSpace(state.CanvasTitle.Peek())
	}
	src := ""
	if state.CanvasSource != nil {
		src = state.CanvasSource.Peek()
	}
	state.OnCanvasPinToBoard(canvasPersistedIDPeek(state), boardID, title, src)
}

func fireCanvasSaveWarehouse(state *SessionState) {
	if state == nil || state.OnCanvasSaveWarehouse == nil {
		return
	}
	title := ""
	if state.CanvasTitle != nil {
		title = strings.TrimSpace(state.CanvasTitle.Peek())
	}
	src := ""
	if state.CanvasSource != nil {
		src = state.CanvasSource.Peek()
	}
	state.OnCanvasSaveWarehouse(canvasPersistedIDPeek(state), title, src)
}

func canvasQuoteAnnotateHandler(state *SessionState) func(anchor, snippet, note string) {
	base := openUIQuoteAnnotateHandler(state)
	if base == nil {
		return nil
	}
	return func(anchor, snippet, note string) {
		if cid := canvasPersistedIDPeek(state); cid != "" {
			rev := int64(0)
			if state.CanvasRevision != nil {
				rev = state.CanvasRevision.Peek()
			}
			anchor = "canvas:" + cid + " rev=" + strconv.FormatInt(rev, 10)
		}
		base(anchor, snippet, note)
	}
}

func canvasOpenUIAction(actions ChatActions, sid string) func(openui.ActionEvent) {
	return func(ev openui.ActionEvent) {
		if actions != nil {
			actions.OpenUIAction("canvas:"+sid, ev)
		}
	}
}
