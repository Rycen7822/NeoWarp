package chat

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

type ChatViewProps struct {
	Tokens       kit.Tokens
	State        *SessionState
	Actions      ChatActions
	LoadImage    func(url string) (ui.ImageSource, error)
	OnRowMounted func(id string)
	OnClose      func()
}

// ChatView mounts the complete 5-area native MyGo chat experience:
// (1) header bar + non-focus-stealing restart recovery banner,
// (2-3) virtualized transcript with 3-layer folding, Jump to latest, and WorkerDockRoster,
// (4) pure-Go 6-level fitted bottom dock & composer,
// (5) SubagentSheet overlay preserving main transcript mount & scroll state.
func ChatView(props ChatViewProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	r := t.Ruler
	state := props.State
	if state == nil {
		state = NewSessionState("default", "Chat")
	}

	unbind := state.BindContext(ui.Current())
	ui.OnCleanup(unbind)

	mdOpts, imgCache := buildChatMarkdownOptionsWithLoader(
		t,
		state.FontScale.Peek(),
		props.Actions,
		nil,
		props.LoadImage,
		func(msg string) { state.Notice.Set(msg) },
	)
	baseMarkdownFontSize := mdOpts.Theme.FontSize
	if initScale := ClampFontScale(state.FontScale.Peek()); initScale > 0 {
		baseMarkdownFontSize = mdOpts.Theme.FontSize / (float32(initScale) / 100.0)
	}
	ui.Watch(state.FontScale.Get, func(scale, _ int) {
		mdOpts.Theme.FontSize = baseMarkdownFontSize * float32(ClampFontScale(scale)) / 100.0
	})
	ui.OnCleanup(func() {
		imgCache.Clear()
	})

	dragOver := ui.NewSignal(false)
	root := ui.Column().Role(ui.RoleRegion).Label("Native chat view").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
		s.Overflow(s.Clip),
		s.Dynamic(func() s.Attr {
			if dragOver.Get() {
				return s.Of(s.BorderWidth(2), s.BorderColor(kit.AccentFill(p)))
			}
			return s.Of()
		}),
	)

	root.OnFileDragOver(func(over bool) { dragOver.Set(over) })
	root.OnFileDrop(func(paths []string) {
		dragOver.Set(false)
		attachDroppedFiles(state, props.Actions, "drop", paths)
	})
	root.OnDataDrop(transfer.DropOptions{Formats: []transfer.Format{transfer.PNG, transfer.FileList}}, func(d transfer.Drop) {
		dragOver.Set(false)
		if pngBytes, err := d.Data.Read(transfer.PNG); err == nil && len(pngBytes) > 0 {
			attachDecodedImage(state, props.Actions, pngBytes)
			return
		}
		if files, err := d.Data.Files(); err == nil {
			attachDroppedFiles(state, props.Actions, "dropdata", files)
		}
	})

	rootSize := root.Size()
	rootWidth := ui.NewMemo(func() float32 {
		return rootSize.Get().Width
	})
	root.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods == 0 && ev.Key == ui.KeyEscape {
			if state.ClosePopovers() {
				return true
			}
			if state.Find != nil && state.Find.Open.Peek() {
				state.CloseFind()
				return true
			}
		}
		if ev.Mods&(ui.Ctrl|ui.Cmd) != 0 && ev.Key == ui.KeyF {
			state.ToggleFind(true)
			return true
		}
		return false
	})
	fitMemo := ui.NewMemo(func() DockFitResult {
		sz := rootSize.Get()
		queueItems := state.Queue.Get()
		queuePause := state.QueuePause.Get()
		queueLen := len(queueItems)
		hasQueue := HasQueueTray(queueItems, queuePause)
		attLen := len(state.Attachments.Get())
		hasPrompt := state.ActivePrompt.Get() != nil && state.ActiveSubagentID.Get() == ""
		trayH := float32(0)
		if strings.TrimSpace(state.ThreadGoal.Get()) != "" {
			trayH += 34
		}
		if len(state.PlanSteps.Get()) > 0 {
			trayH += 36
		}
		if state.ReplyTarget.Get() != nil {
			trayH += 30
		}
		if state.SelectionQuote.Get() != nil {
			trayH += 30
		}
		attH := float32(0)
		if attLen > 0 {
			attH = 52
		}
		queueNatural := float32(0)
		if hasQueue {
			queueNatural = float32(min(queueLen, 4)*34 + 34)
		}
		return ComputeDockFit(DockFitInput{
			ContainerHeight:  sz.Height,
			HeaderHeight:     float32(r.PanelHeaderHeight),
			MinTranscriptPX:  160,
			HasQueue:         hasQueue,
			QueueNaturalPX:   queueNatural,
			QueueCollapsedPX: 36,
			HasAttachments:   attLen > 0,
			HasPromptCard:    hasPrompt,
			CardNaturalPX:    240,
			CardCappedPX:     160,
			TrayNaturalPX:    trayH + attH,
			ComposerNatural:  120,
			ComposerCapped:   76,
		})
	})

	root.Children(func() {
		renderChatHeader(t, state, props.Actions, props.OnClose)
		renderRestartRecoveryBanner(t, state, props.Actions)
		RenderFindBar(t, state, props.Actions)

		body := ui.Box().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Overflow(s.Clip),
		)
		body.Children(func() {
			RenderTranscript(TranscriptProps{
				Tokens:       t,
				State:        state,
				Actions:      props.Actions,
				MarkdownOpts: mdOpts,
				OnRowMounted: props.OnRowMounted,
			})
			RenderMessageRail(t, state, props.Actions, rootWidth)
			RenderWorkerDockRoster(t, state, props.Actions)
		})

		RenderDock(t, state, props.Actions, fitMemo)
		RenderSubagentSheet(t, state, props.Actions, rootSize)
		RenderImageLightbox(t, state)
	})

	return root
}

func renderChatHeader(t kit.Tokens, state *SessionState, actions ChatActions, onClose func()) {
	p := t.Palette
	r := t.Ruler
	settingsOpen := state.SettingsOpen
	if settingsOpen == nil {
		settingsOpen = ui.NewSignal(false)
	}

	ui.Row().Role(ui.RoleRegion).Label("Chat header").Style(
		headerBarAttrs(
			t,
			kit.Color(p.Surface1),
			kit.Color(p.Outline),
			s.Height(kit.HeaderHeight(r)),
			s.NoShrink(true),
			s.Gap(6),
			s.Padding(0, 12),
		)...,
	).Children(func() {
		ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Dynamic(func() {
				botName := strings.TrimSpace(state.BotHomeName.Get())
				title := strings.TrimSpace(state.Title.Get())
				curAgent := effectiveAgentID(state.AgentID.Get())
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(agentIconName(curAgent), kit.IconSizeChrome)
				})
				heading := title
				if botName != "" {
					heading = botName
				}
				if heading == "" {
					heading = "Chat"
				}
				ui.Text(heading).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
				if summary := strings.TrimSpace(state.BotHomeSummary.Get()); summary != "" {
					compactText(t, summary, kit.Color(p.TextSub), s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
				}
				agentName := AgentDisplayName(curAgent)
				agentPill := ui.Row().Role(ui.RoleButton).Label("Active agent "+curAgent).Focusable().Style(
					s.Align(s.Center),
					s.MinHeight(kit.ControlHeightCompact),
					s.NoShrink(true),
					s.Gap(5),
					s.Padding(4, 10),
					s.Radius(kit.RadiusSM),
					s.Background(kit.Color(p.TextMain).Alpha(0.06)),
					s.TextColor(kit.Color(p.TextSub)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.10)), s.TextColor(kit.Color(p.TextMain))),
					kit.FocusRing(t),
				)
				agentPill.OnClick(func() { openModelPicker(state, actions) })
				agentPill.Children(func() {
					ui.Text(agentName).Style(kit.MonoMicroAttrs(t, agentName), s.NoWrap(true))
					icons.Render(icons.ChevronDown, kit.IconSizeMicro)
				})
			})
		})

		lightboxHeaderAction(t, icons.Search, "Find", "Toggle find in chat", func() {
			state.ToggleFind(!state.Find.Open.Peek())
		})
		lightboxHeaderAction(t, icons.Terminal, "Terminal", "Continue in terminal", func() {
			if actions != nil {
				actions.ContinueInTerminal()
			}
		})
		if onClose == nil {
			lightboxHeaderAction(t, icons.Split, "Split", "Split Right", func() {
				if actions != nil {
					actions.SplitRight()
				}
			})
		}

		gearBtn := kit.IconButton(kit.IconButtonProps{
			Tokens:   t,
			Label:    "Chat settings",
			Tooltip:  "Chat settings",
			Size:     kit.IconButtonStandard,
			Icon:     icons.Settings,
			IconSize: kit.IconSizeControl,
			OnClick: func() {
				wasOpen := settingsOpen.Peek()
				state.ClosePopovers()
				settingsOpen.Set(!wasOpen)
			},
		})

		ui.PopoverBase(gearBtn, settingsOpen, func(panel ui.Element) {
			panel.KeepFocus().Style(chatPopoverAttrs(t, 10, 8, s.MinWidth(252))...)
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
				kit.MicroLabel(t, "Font scale")
				ui.Spacer()
				adjustScale := func(next int) {
					clamped := ClampFontScale(next)
					state.FontScale.Set(clamped)
					if actions != nil {
						actions.UpdateSettings(clamped, state.ContentWidth.Peek())
					}
				}
				codeHeaderAction(t, icons.Minus, "", "Decrease font scale", func() {
					adjustScale(state.FontScale.Peek() - 5)
				})
				kit.TabularText(func() string {
					return fmt.Sprintf("%d%%", state.FontScale.Get())
				}, kit.MonoMicroAttrs(t, "100%"), s.TextColor(kit.Color(p.TextMain)), s.MinWidth(38), s.TextAlign(s.Center))
				codeHeaderAction(t, icons.Plus, "", "Increase font scale", func() {
					adjustScale(state.FontScale.Peek() + 5)
				})
			})
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
				kit.MicroLabel(t, "Width")
				ui.Dynamic(func() {
					curW := state.ContentWidth.Get()
					kit.SegmentedControl(kit.SegmentedProps{
						Tokens:    t,
						Label:     "Transcript width",
						Selected:  string(curW),
						KeepFocus: true,
						Options: []kit.SegmentedOption{
							{ID: string(ContentWidthDefault), Label: "Compact", A11y: "Width 46rem"},
							{ID: string(ContentWidthWide), Label: "Wide", A11y: "Width 60rem"},
							{ID: string(ContentWidthFull), Label: "Full", A11y: "Width 100%"},
						},
						OnSelect: func(id string) {
							next := ContentWidth(id)
							state.ContentWidth.Set(next)
							if actions != nil {
								actions.UpdateSettings(state.FontScale.Peek(), next)
							}
						},
					})
				})
			})
			if actions != nil {
				ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(kit.Color(p.Outline)))
				popoverMenuRow(t, icons.Swap, "Hand off to agent", "Hand off to next CLI", func() {
					settingsOpen.Set(false)
					actions.HandOff()
				})
			}
		}, ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: 4})

		if onClose != nil {
			kit.CloseButton(t, "Close panel", kit.IconButtonStandard, onClose)
		}
	})
}

func renderRestartRecoveryBanner(t kit.Tokens, state *SessionState, actions ChatActions) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	ui.Dynamic(func() {
		banner := state.RecoveryBanner.Get()
		if !banner.Visible || len(banner.Sessions) == 0 {
			return
		}
		var resumableIDs []string
		needsYouCount := 0
		var firstNeedsYou string
		for _, sess := range banner.Sessions {
			if sess.Status == "resumable" || sess.Status == "failed" {
				resumableIDs = append(resumableIDs, sess.SessionID)
			}
			if sess.Status == "needs-you" {
				needsYouCount++
				if firstNeedsYou == "" {
					firstNeedsYou = sess.SessionID
				}
			}
		}

		ui.Column().Role(ui.RoleStatus).Label("Restart recovery banner").KeepFocus().Style(
			headerBarAttrs(
				t,
				kit.Color(p.Surface2),
				kit.Color(p.StatusWarning).Alpha(0.55),
				s.NoShrink(true),
				s.Padding(6, pad*2),
				s.Gap(6),
			)...,
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Box().Style(s.TextColor(chatStatusText(p.StatusWarning, p.Surface2)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Refresh, 15)
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					compactText(
						t,
						fmt.Sprintf("%s interrupted before restart", pluralCount(len(banner.Sessions), "chat", "chats")),
						kit.Color(p.TextMain),
						s.FontWeight(s.Medium),
					)
					compactText(t, "Resuming won't send your prompts again.", kit.Color(p.TextSub))
				})
				if len(resumableIDs) > 0 {
					promptActionButton(t, "Resume", "Resume interrupted chats", buttonPrimary, func() {
						if actions != nil {
							actions.ResumeRecovery(resumableIDs)
						}
					})
				}
				if needsYouCount > 0 {
					promptActionButton(t, fmt.Sprintf("Needs you (%d)", needsYouCount), "Open needs you chat", buttonSecondary, func() {
						if actions != nil {
							actions.OpenRecoverySession(firstNeedsYou)
						}
					})
				}
				lightboxHeaderAction(t, icons.ChevronDown, "Details", "Toggle recovery details", func() {
					b := state.RecoveryBanner.Peek()
					b.Expanded = !b.Expanded
					state.RecoveryBanner.Set(b)
				})
				lightboxHeaderAction(t, icons.Close, "Dismiss", "Dismiss recovery banner", func() {
					b := state.RecoveryBanner.Peek()
					b.Visible = false
					state.RecoveryBanner.Set(b)
					if actions != nil {
						actions.DismissRecovery()
					}
				})
			})

			if banner.Expanded {
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					for _, sess := range banner.Sessions {
						item := sess
						ui.Row().Style(
							s.Width(s.Fill),
							s.Align(s.Center),
							s.Gap(6),
							s.Padding(3, 6),
							s.Radius(kit.RadiusSM),
							s.Background(kit.Color(p.Surface1)),
						).Children(func() {
							compactText(t, item.Title, kit.Color(p.TextMain), s.Grow(1), s.SingleLine(true))
							kit.Badge(kit.BadgeProps{Tokens: t, Text: item.Status, Tone: kit.BadgeMuted})
							codeHeaderAction(t, icons.ExternalLink, "Open", "Open recovery "+item.SessionID, func() {
								if actions != nil {
									actions.OpenRecoverySession(item.SessionID)
								}
							})
						})
					}
				})
			}
		})
	})
}

func scaledChatTokens(t kit.Tokens, scale int) kit.Tokens {
	clamped := ClampFontScale(scale)
	if clamped == DefaultFontScale {
		return t
	}
	factor := float32(clamped) / 100.0
	t.UIFont.Size = t.UIFont.Size * factor
	t.TerminalFont.Size = t.TerminalFont.Size * factor
	return kit.ResolveTokens(t)
}

func chatSurfaceAttrs(t kit.Tokens, bg, border s.Color, radius float32, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 4+len(extra))
	attrs = append(attrs,
		s.Background(bg),
		s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
		s.BorderColor(border),
		s.Radius(radius),
	)
	return append(attrs, extra...)
}

func chatCardAttrs(t kit.Tokens, bg s.Color, extra ...s.Attr) []s.Attr {
	return chatSurfaceAttrs(t, bg, kit.Color(t.Palette.Outline), kit.RadiusMD, extra...)
}

func chatPopoverBG(p theme.DerivedPalette) s.Color {
	if p.Raw.IsLight {
		return kit.ElevatedSurface(p)
	}
	return kit.Color(p.Surface1)
}

func chatAccentText(p theme.DerivedPalette, bg theme.RGBA) s.Color {
	return kit.Color(theme.ForegroundColorWithMinimumContrast(p.UIAccentFill(), bg, theme.MinContrastText))
}

func chatStatusText(fg, bg theme.RGBA) s.Color {
	return kit.Color(theme.ForegroundColorWithMinimumContrast(fg, bg, theme.MinContrastText))
}

func chatPopoverAttrs(t kit.Tokens, pad, gap float32, extra ...s.Attr) []s.Attr {
	base := []s.Attr{s.Padding(pad), s.Gap(gap), kit.PopoverShadow(t.Palette)}
	return chatSurfaceAttrs(t, chatPopoverBG(t.Palette), kit.Color(t.Palette.Outline), kit.RadiusLG, append(base, extra...)...)
}

func headerBarAttrs(t kit.Tokens, bg, border s.Color, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 5+len(extra))
	attrs = append(attrs,
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Background(bg),
		s.BorderWidth(0, 0, float32(t.Ruler.PanelSeparatorWidth), 0),
		s.BorderColor(border),
	)
	return append(attrs, extra...)
}

func compactTextAttrs(t kit.Tokens, color s.Color, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 3+len(extra))
	attrs = append(attrs,
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.CompactFontSize(t.UIFont)),
		s.TextColor(color),
	)
	return append(attrs, extra...)
}

func compactText[V ui.StringValue](t kit.Tokens, text V, color s.Color, extra ...s.Attr) ui.Element {
	return ui.Text(text).Style(compactTextAttrs(t, color, extra...)...)
}

func contentWidthMaxAttr(state *SessionState) s.Attr {
	return s.Dynamic(func() s.Attr {
		maxW := ContentWidthPX(state.ContentWidth.Get())
		if maxW <= 0 {
			return s.MaxWidth(s.Percent(100))
		}
		return s.MaxWidth(maxW)
	})
}

func chatTextInput(
	t kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label string,
	extra ...s.Attr,
) *ui.TextInputElement {
	p := t.Palette
	in := ui.TextInput(sig).Placeholder(placeholder)
	in.Label(label).Style(
		chatCardAttrs(
			t,
			kit.Color(p.Raw.Background),
			append([]s.Attr{
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			}, extra...)...,
		)...,
	)
	return in
}

func attachDroppedFiles(state *SessionState, actions ChatActions, prefix string, paths []string) {
	if state == nil || len(paths) == 0 {
		return
	}
	if actions != nil {
		if cb, ok := actions.(*CallbackActions); !ok || cb.OnAttachFiles != nil {
			actions.AttachFiles(paths)
			return
		}
	}
	for _, fp := range paths {
		clean := strings.TrimSpace(fp)
		if clean == "" {
			continue
		}
		state.AddAttachment(Attachment{
			ID:   state.NextAttachmentID(prefix),
			Name: baseName(clean),
			Path: clean,
		})
	}
}
