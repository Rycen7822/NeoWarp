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

// ChatView mounts the complete 5-area native MyGo chat experience.
func ChatView(props ChatViewProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	state := props.State
	if state == nil {
		state = NewSessionState("default", "Chat")
	}
	ct := resolveChatTokens(t, state.FontScale.Peek())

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
	railJumpTrigger := ui.NewSignal[uint64](0)

	root := ui.Column().Role(ui.RoleRegion).Label("Native chat view").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(ct.CanvasBG),
		s.Overflow(s.Clip),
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

	applyScale := func(next int) {
		if props.Actions != nil {
			props.Actions.UpdateSettings(next, state.ContentWidth.Peek())
		}
	}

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
		if ev.Mods == ui.Alt && ev.Key == ui.KeyDown {
			railJumpTrigger.Set(railJumpTrigger.Peek() + 1)
			return true
		}
		if ev.Mods&(ui.Ctrl|ui.Cmd) != 0 && ev.Mods&ui.Alt == 0 {
			switch {
			case ev.Key == ui.KeyF:
				state.ToggleFind(true)
				return true
			case ev.Key == ui.KeyEqual || ev.Code == ui.CodeNumpadAdd:
				applyScale(state.StepFontScale(5))
				return true
			case ev.Key == ui.KeyMinus || ev.Code == ui.CodeNumpadSubtract:
				applyScale(state.StepFontScale(-5))
				return true
			case ev.Key == ui.Key0 || ev.Code == ui.CodeNumpad0:
				applyScale(state.ResetFontScale())
				return true
			}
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
			attH = 56
		}
		queueNatural := float32(0)
		if hasQueue {
			queueNatural = float32(min(queueLen, 4)*34 + 34)
		}
		return ComputeDockFit(DockFitInput{
			ContainerHeight:  sz.Height,
			HeaderHeight:     0,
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
			renderChatHeader(t, state, props.Actions, props.OnClose)
			renderBotHomePill(t, state, rootWidth)
			RenderFindBar(t, state, props.Actions)
			renderMessageRail(t, state, props.Actions, rootWidth, railJumpTrigger)
			RenderWorkerDockRoster(t, state, props.Actions)
			renderRestartRecoveryBanner(t, state, props.Actions)
		})

		RenderDock(t, state, props.Actions, fitMemo)
		RenderSubagentSheet(t, state, props.Actions, rootSize)
		RenderImageLightbox(t, state)
		renderFileDropScrim(t, state, dragOver)
	})

	return root
}

func chatActionAvailable(actions ChatActions, check func(*CallbackActions) bool) bool {
	if actions == nil {
		return false
	}
	if cb, ok := actions.(*CallbackActions); ok {
		return check(cb)
	}
	return true
}

func chatGhostIconButton(
	ct chatTokens,
	iconName, label, tooltip string,
	onClick func(),
	extra ...s.Attr,
) ui.Element {
	attrs := []s.Attr{
		s.Size(24),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
		s.Radius(ChatRadiusSM),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
		ct.focusRingAttr(),
	}
	attrs = append(attrs, extra...)
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().KeepFocus().Style(attrs...)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		icons.Render(iconName, 14)
	})
	return btn
}

func renderChatHeader(t kit.Tokens, state *SessionState, actions ChatActions, onClose func()) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	settingsOpen := state.SettingsOpen
	if settingsOpen == nil {
		settingsOpen = ui.NewSignal(false)
	}

	ui.Row().Role(ui.RoleRegion).Label("Chat header").PassThrough(true).Style(
		s.Position(s.Absolute),
		s.Top(0),
		s.Left(0),
		s.Right(0),
		s.ZIndex(10),
		s.Padding(4, 10, 0, 10),
		s.Align(s.Center),
		s.Justify(s.End),
		s.Gap(2),
	).Children(func() {
		if chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnHandOff != nil }) {
			chatGhostIconButton(ct, icons.Swap, "Hand off to agent", "Hand off to agent", func() {
				actions.HandOff()
			})
		}
		if chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnContinueInTerminal != nil }) {
			chatGhostIconButton(ct, icons.Terminal, "Continue in terminal", "Continue in terminal", func() {
				actions.ContinueInTerminal()
			})
		}
		if onClose == nil && chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnSplitRight != nil }) {
			chatGhostIconButton(ct, icons.Split, "Split Right", "Split Right", func() {
				actions.SplitRight()
			})
		}

		gearBtn := chatGhostIconButton(ct, icons.Settings, "Chat settings", "Chat settings", func() {
			wasOpen := settingsOpen.Peek()
			state.ClosePopovers()
			settingsOpen.Set(!wasOpen)
		})

		renderSettingsPopover(t, state, actions, gearBtn, settingsOpen)

		if onClose != nil {
			chatGhostIconButton(ct, icons.Close, "Close panel", "Close panel", onClose)
		}
	})
}

func renderSettingsPopover(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	anchor ui.Element,
	open *ui.Signal[bool],
) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	ui.PopoverBase(anchor, open, func(panel ui.Element) {
		panelAttrs := ct.popoverCardStyle(256, 280)
		panelAttrs = append(panelAttrs, s.Padding(10, 12), s.Gap(10))
		panel.KeepFocus().Style(panelAttrs...)

		adjustScale := func(next int) {
			clamped := ClampFontScale(next)
			state.FontScale.Set(clamped)
			if actions != nil {
				actions.UpdateSettings(clamped, state.ContentWidth.Peek())
			}
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
			ui.Text("Font scale").Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return rct.sansStyle(rct.CaptionSize, s.Medium)
				}),
				s.TextColor(ct.MutedInk),
			)
			ui.Spacer()
			chatGhostIconButton(ct, icons.Minus, "Decrease font scale", "Decrease font scale (Ctrl+-)", func() {
				adjustScale(state.FontScale.Peek() - 5)
			})
			ui.Text(func() string {
				return fmt.Sprintf("%d%%", state.FontScale.Get())
			}).Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return rct.tabularSansStyle(rct.UISize, s.Medium)
				}),
				s.TextColor(ct.StrongInk),
				s.MinWidth(38),
				s.TextAlign(s.Center),
			)
			chatGhostIconButton(ct, icons.Plus, "Increase font scale", "Increase font scale (Ctrl+=)", func() {
				adjustScale(state.FontScale.Peek() + 5)
			})
			resetBtn := ui.Row().Role(ui.RoleButton).Label("Reset font scale").Tooltip("Reset font scale (Ctrl+0)").
				Focusable().KeepFocus().
				AccessDisabled(func() bool { return state.FontScale.Get() == DefaultFontScale }).
				Style(
					s.Height(24),
					s.Padding(0, 6),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(ChatRadiusSM),
					s.NoShrink(true),
					ct.focusRingAttr(),
					s.Dynamic(func() s.Attr {
						if state.FontScale.Get() == DefaultFontScale {
							return s.Of(s.TextColor(ct.HintInk), s.Opacity(0.5))
						}
						return s.Of(
							s.TextColor(ct.MutedInk),
							s.Cursor(s.CursorPointer),
							s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
						)
					}),
				)
			resetBtn.OnClick(func() {
				if state.FontScale.Peek() == DefaultFontScale {
					return
				}
				next := state.ResetFontScale()
				if actions != nil {
					actions.UpdateSettings(next, state.ContentWidth.Peek())
				}
			})
			resetBtn.Children(func() {
				ui.Text("Reset").Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return rct.sansStyle(rct.CaptionSize, s.Medium)
					}),
					s.NoWrap(true),
				)
			})
		})

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			ui.Text("Width").Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return rct.sansStyle(rct.CaptionSize, s.Medium)
				}),
				s.TextColor(ct.MutedInk),
			)
			renderWidthSelector(t, state, actions)
		})
	}, ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: 4})
}

func renderWidthSelector(t kit.Tokens, state *SessionState, actions ChatActions) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	options := []struct {
		id    ContentWidth
		label string
		tip   string
	}{
		{ContentWidthDefault, "Comfortable", "Comfortable reading width"},
		{ContentWidthWide, "Wide", "Wide reading width"},
		{ContentWidthFull, "Full", "Full pane width"},
	}

	ui.Row().Role(ui.RoleRadioGroup).Label("Transcript width").Style(
		s.Align(s.Center),
		s.Gap(2),
		s.Padding(2),
		s.Radius(ChatRadiusMD),
		s.Background(ct.SubtleFill),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		for _, opt := range options {
			choice := opt
			btn := ui.Row().Role(ui.RoleRadio).Label(choice.label).Tooltip(choice.tip).
				AccessSelected(func() bool { return state.ContentWidth.Get() == choice.id }).
				Focusable().KeepFocus().
				Style(
					s.Height(24),
					s.Padding(0, 8),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(ChatRadiusSM),
					s.Cursor(s.CursorPointer),
					ct.focusRingAttr(),
					s.Dynamic(func() s.Attr {
						if state.ContentWidth.Get() == choice.id {
							return s.Of(
								s.Background(ct.ActiveBG),
								s.TextColor(ct.StrongInk),
							)
						}
						return s.Of(
							s.Background(s.Transparent),
							s.TextColor(ct.MutedInk),
							s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
						)
					}),
				)
			btn.OnClick(func() {
				state.ContentWidth.Set(choice.id)
				if actions != nil {
					actions.UpdateSettings(state.FontScale.Peek(), choice.id)
				}
			})
			btn.Children(func() {
				ui.Text(choice.label).Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						w := s.Regular
						if state.ContentWidth.Get() == choice.id {
							w = s.Medium
						}
						return rct.sansStyle(rct.CaptionSize, w)
					}),
					s.NoWrap(true),
				)
			})
		}
	})
}

func renderBotHomePill(t kit.Tokens, state *SessionState, rootWidth ui.Reader[float32]) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	showPill := ui.NewMemo(func() bool {
		if strings.TrimSpace(state.BotHomeName.Get()) == "" {
			return false
		}
		if rootWidth != nil && rootWidth.Get() <= 264 {
			return false
		}
		return true
	})

	ui.Show(showPill, func() {
		ui.Row().PassThrough(true).Style(
			s.Position(s.Absolute),
			s.Top(8),
			s.Left(0),
			s.Right(0),
			s.ZIndex(9),
			s.Justify(s.Center),
		).Children(func() {
			pill := ui.Row().Role(ui.RoleStatus).Label("Bot home banner").
				Tooltip(func() string {
					if sum := strings.TrimSpace(state.BotHomeSummary.Get()); sum != "" {
						return sum
					}
					return strings.TrimSpace(state.BotHomeName.Get())
				}).
				Style(
					s.Height(32),
					s.MaxWidth(240),
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(0, 12),
					s.Radius(16),
					s.Background(ct.PopoverBG),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineDefault),
					ct.popoverShadowAttr(),
				)
			pill.Children(func() {
				ui.Dynamic(func() {
					curAgent := effectiveAgentID(state.AgentID.Get())
					ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
						icons.Render(agentIconName(curAgent), 14)
					})
				})
				ui.Text(func() string {
					return strings.TrimSpace(state.BotHomeName.Get())
				}).Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return rct.sansStyle(rct.UISize, s.Medium)
					}),
					s.TextColor(ct.StrongInk),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
			})
		})
	})
}

func renderRestartRecoveryBanner(t kit.Tokens, state *SessionState, actions ChatActions) {
	ct := resolveChatTokens(t, state.FontScale.Peek())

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

		rct := resolveChatTokens(t, state.FontScale.Get())
		ui.Column().Role(ui.RoleStatus).Label("Restart recovery banner").KeepFocus().Style(
			s.Position(s.Absolute),
			s.Bottom(12),
			s.Right(16),
			s.ZIndex(12),
			s.Width(360),
			s.MaxWidth(s.Percent(92)),
			s.Background(ct.NoticeBG),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineDefault),
			s.Radius(ChatRadiusLG),
			ct.popoverShadowAttr(),
			s.Padding(10, 12),
			s.Gap(8),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(8)).Children(func() {
				ui.Box().Style(s.TextColor(ct.WarnIcon), s.NoShrink(true), s.Padding(2, 0, 0, 0)).Children(func() {
					icons.Render(icons.Refresh, 14)
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(fmt.Sprintf("%s interrupted before restart", pluralCount(len(banner.Sessions), "chat", "chats"))).Style(
						rct.sansStyle(rct.UISize, s.Medium),
						s.TextColor(ct.StrongInk),
					)
					ui.Text("Resuming won't send your prompts again.").Style(
						rct.sansStyle(rct.CaptionSize, s.Regular),
						s.TextColor(ct.MutedInk),
					)
				})
				chatGhostIconButton(ct, icons.ChevronDown, "Toggle recovery details", "Details", func() {
					b := state.RecoveryBanner.Peek()
					b.Expanded = !b.Expanded
					state.RecoveryBanner.Set(b)
				})
				chatGhostIconButton(ct, icons.Close, "Dismiss recovery banner", "Dismiss", func() {
					b := state.RecoveryBanner.Peek()
					b.Visible = false
					state.RecoveryBanner.Set(b)
					if actions != nil {
						actions.DismissRecovery()
					}
				})
			})

			if len(resumableIDs) > 0 || needsYouCount > 0 {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.End), s.Gap(6)).Children(func() {
					if needsYouCount > 0 {
						renderToastButton(
							rct,
							fmt.Sprintf("Needs you (%d)", needsYouCount),
							"Open needs you chat",
							false,
							func() {
								if actions != nil {
									actions.OpenRecoverySession(firstNeedsYou)
								}
							},
						)
					}
					if len(resumableIDs) > 0 {
						renderToastButton(
							rct,
							"Resume",
							"Resume interrupted chats",
							true,
							func() {
								if actions != nil {
									actions.ResumeRecovery(resumableIDs)
								}
							},
						)
					}
				})
			}

			if banner.Expanded {
				ui.Column().Style(
					s.Width(s.Fill),
					s.Gap(4),
					s.Padding(6, 0, 0, 0),
					s.BorderWidth(ct.BorderWidth, 0, 0, 0),
					s.BorderColor(ct.HairlineSubtle),
				).Children(func() {
					for _, sess := range banner.Sessions {
						item := sess
						ui.Row().Style(
							s.Width(s.Fill),
							s.Align(s.Center),
							s.Gap(6),
							s.Padding(4, 6),
							s.Radius(ChatRadiusSM),
							s.Background(ct.SubtleFill),
						).Children(func() {
							ui.Text(item.Title).Style(
								rct.sansStyle(rct.CaptionSize, s.Regular),
								s.TextColor(ct.BodyInk),
								s.Grow(1),
								s.MinWidth(0),
								s.SingleLine(true),
							)
							ui.Text(item.Status).Style(
								rct.sansStyle(rct.MicroSize, s.Medium),
								s.TextColor(ct.MutedInk),
								s.NoWrap(true),
							)
							chatGhostIconButton(ct, icons.ExternalLink, "Open recovery "+item.SessionID, "Open", func() {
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

func renderToastButton(ct chatTokens, text, label string, primary bool, onClick func()) {
	bg := ct.SecondaryFill
	hoverBG := ct.SecondaryHoverFill
	fg := ct.StrongInk
	if primary {
		bg = ct.PrimaryFill
		hoverBG = ct.PrimaryHoverFill
		fg = ct.PrimaryOnFill
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().KeepFocus().Style(
		s.Height(24),
		s.Padding(0, 10),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(ChatRadiusSM),
		s.Background(bg),
		s.TextColor(fg),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(hoverBG)),
		ct.focusRingAttr(),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
	})
}

func renderFileDropScrim(t kit.Tokens, state *SessionState, dragOver *ui.Signal[bool]) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	ui.Show(dragOver, func() {
		ui.Column().Role(ui.RoleStatus).Label("File drop overlay").PassThrough(true).Style(
			s.Position(s.Absolute),
			s.Insets(0),
			s.ZIndex(25),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(ct.CanvasBG.Alpha(0.82)),
		).Children(func() {
			ui.Column().Style(
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(10),
				s.Padding(24, 32),
				s.Radius(ChatRadiusXL),
				s.Background(ct.PopoverBG),
				s.BorderWidth(1.5),
				s.BorderStyle(s.Dashed),
				s.BorderColor(ct.HairlineStrong),
				ct.popoverShadowAttr(),
			).Children(func() {
				ui.Box().Style(
					s.Size(44),
					s.Radius(22),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(ct.SubtleFill),
					s.TextColor(ct.StrongInk),
				).Children(func() {
					icons.Render(icons.Paperclip, 18)
				})
				ui.Text("Drop to attach to this chat").Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return rct.sansStyle(rct.BodySize, s.Medium)
					}),
					s.TextColor(ct.StrongInk),
				)
			})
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
	return resolveChatTokens(kit.Tokens{Palette: p}, DefaultFontScale).PopoverBG
}

func chatAccentText(p theme.DerivedPalette, bg theme.RGBA) s.Color {
	return kit.Color(theme.ForegroundColorWithMinimumContrast(p.UIAccentFill(), bg, theme.MinContrastText))
}

func chatStatusText(fg, bg theme.RGBA) s.Color {
	return kit.Color(theme.ForegroundColorWithMinimumContrast(fg, bg, theme.MinContrastText))
}

func chatPopoverAttrs(t kit.Tokens, pad, gap float32, extra ...s.Attr) []s.Attr {
	ct := resolveChatTokens(t, DefaultFontScale)
	base := []s.Attr{s.Padding(pad), s.Gap(gap), ct.popoverShadowAttr()}
	return chatSurfaceAttrs(t, ct.PopoverBG, ct.HairlineDefault, ChatRadiusLG, append(base, extra...)...)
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
