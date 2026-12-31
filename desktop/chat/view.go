package chat

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

type ChatViewProps struct {
	Tokens              kit.Tokens
	State               *SessionState
	Actions             ChatActions
	LoadImage           func(url string) (ui.ImageSource, error)
	OnRowMounted        func(id string)
	OnSwap              func()
	OnClose             func()
	SplitRightActive    ui.Reader[bool]
	MatchEffortShortcut func(ev ui.KeyEvent) int
}

const (
	minChatColumnWithCanvas  float32 = 240
	minChatColumnWidthFactor float32 = 0.40
)

func ChatView(props ChatViewProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	state := props.State
	if state == nil {
		state = NewSessionState("default", "Chat")
	}
	ct := resolveChatTokens(t, state.FontScale.Peek())

	unbind := state.BindContext(ui.Current())
	ui.OnCleanup(unbind)

	var sharedCache *ImageLRU
	if props.LoadImage == nil {
		sharedCache = SharedChatImageLRU()
	}
	mdOpts, imgCache := buildChatMarkdownOptionsWithLoader(
		t,
		state.FontScale.Peek(),
		props.Actions,
		sharedCache,
		props.LoadImage,
	)
	BindChatMarkdownLightbox(mdOpts, state)
	ui.Watch(state.FontScale.Get, func(scale, _ int) {
		updateMarkdownScale(t, mdOpts, scale)
	})
	ui.OnCleanup(func() {
		if sharedCache == nil {
			imgCache.Clear()
		} else {
			unregisterChatMarkdownMeta(mdOpts)
		}
	})

	dragOver := ui.NewSignal(false)
	railJumpTrigger := ui.NewSignal[uint64](0)
	var dismissRailOverlay func() bool

	root := ui.Column().Role(ui.RoleRegion).Label("Native chat view").Focusable().FocusRing(false).Style(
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

	hasActiveSubagent := func() bool {
		if state.ActiveSubagentID == nil || state.Workers == nil {
			return false
		}
		subID := state.ActiveSubagentID.Peek()
		if subID == "" {
			return false
		}
		_, ok := findWorkerByID(state.Workers.Peek(), subID)
		return ok
	}

	root.OnKey(func(ev ui.KeyEvent) bool {
		lightboxOpen := state.Lightbox != nil && state.Lightbox.Peek() != nil
		subagentOpen := hasActiveSubagent()
		if ev.Mods == 0 && ev.Key == ui.KeyEscape {
			if lightboxOpen {
				state.CloseLightbox()
				return true
			}
			if subagentOpen {
				if state.SubagentSwitcherOpen != nil && state.SubagentSwitcherOpen.Peek() {
					state.SubagentSwitcherOpen.Set(false)
					return true
				}
				state.CloseSubagent()
				return true
			}
			if state.ClosePopovers() {
				return true
			}
			if dismissRailOverlay != nil && dismissRailOverlay() {
				return true
			}
			if state.Find != nil && state.Find.Open.Peek() {
				state.CloseFind()
				return true
			}
			if state.ReplyTarget != nil && state.ReplyTarget.Peek() != nil {
				state.ClearReplyTarget()
				return true
			}
		}
		if ev.Mods == ui.Alt && ev.Key == ui.KeyDown {
			if lightboxOpen || subagentOpen {
				return true
			}
			railJumpTrigger.Set(railJumpTrigger.Peek() + 1)
			return true
		}
		effortDelta := 0
		if props.MatchEffortShortcut != nil {
			effortDelta = props.MatchEffortShortcut(ev)
		} else if ev.Mods == ui.Alt {
			switch {
			case ev.Key == ui.KeyComma || ev.Code == ui.CodeComma:
				effortDelta = -1
			case ev.Key == ui.KeyPeriod || ev.Code == ui.CodePeriod:
				effortDelta = 1
			}
		}
		if effortDelta != 0 {
			if !lightboxOpen && !subagentOpen {
				StepReasoningEffort(state, props.Actions, effortDelta)
			}
			return true
		}
		if ev.Mods&(ui.Ctrl|ui.Cmd) != 0 && ev.Mods&ui.Alt == 0 {
			switch {
			case ev.Key == ui.KeyF:
				if lightboxOpen || subagentOpen {
					return true
				}
				if state.Find != nil {
					if anchor := currentVisibleAnchorRowID(state); anchor != "" {
						state.Find.AnchorRowID.Set(anchor)
					}
				}
				state.ToggleFind(true)
				return true
			case ev.Key == ui.KeyEqual || ev.Code == ui.CodeNumpadAdd:
				if lightboxOpen {
					return true
				}
				applyScale(state.StepFontScale(5))
				return true
			case ev.Key == ui.KeyMinus || ev.Code == ui.CodeNumpadSubtract:
				if lightboxOpen {
					return true
				}
				applyScale(state.StepFontScale(-5))
				return true
			case ev.Key == ui.Key0 || ev.Code == ui.CodeNumpad0:
				if lightboxOpen {
					return true
				}
				applyScale(state.ResetFontScale())
				return true
			}
		}
		return false
	})

	if state.Lightbox != nil {
		ui.Watch(func() bool { return state.Lightbox.Get() != nil }, func(open, prev bool) {
			if prev && !open && !hasActiveSubagent() {
				root.Focus()
			}
		})
	}
	if state.ActiveSubagentID != nil {
		ui.Watch(func() bool {
			if state.Workers == nil {
				return false
			}
			subID := state.ActiveSubagentID.Get()
			if subID == "" {
				return false
			}
			_, ok := findWorkerByID(state.Workers.Get(), subID)
			return ok
		}, func(open, prev bool) {
			if prev && !open && (state.Lightbox == nil || state.Lightbox.Peek() == nil) {
				root.Focus()
			}
		})
	}
	if state.Find != nil && state.Find.Open != nil {
		ui.Watch(state.Find.Open.Get, func(open, prev bool) {
			if prev && !open && !hasActiveSubagent() && (state.Lightbox == nil || state.Lightbox.Peek() == nil) {
				root.Focus()
			}
		})
	}

	fitMemo := ui.NewMemo(func() DockFitResult {
		sz := rootSize.Get()
		queueItems := state.Queue.Get()
		queuePause := state.QueuePause.Get()
		queueLen := len(queueItems)
		hasQueue := HasQueueTray(queueItems, queuePause)
		attLen := len(state.Attachments.Get())
		hasPrompt := state.ActivePrompt.Get() != nil && state.ActiveSubagentID.Get() == ""
		trayH := float32(0)
		if strings.TrimSpace(state.Notice.Get()) != "" {
			trayH += 36
		}
		if u := state.UsageLimit.Get(); u.Active || u.Interrupted {
			trayH += 36
		}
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
			HeaderHeight:     kit.HeaderHeight(t.Ruler),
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
		RenderImageLightbox(t, state)
		ui.Row().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.MinWidth(0),
			s.Overflow(s.Clip),
		).Children(func() {
			chatCol := ui.Column().Style(
				s.Grow(1),
				s.Dynamic(func() s.Attr {
					if state.CanvasOpen != nil && state.CanvasOpen.Get() {
						if w := rootWidth.Get(); w > 0 {
							return s.MinWidth(min(minChatColumnWithCanvas, w*minChatColumnWidthFactor))
						}
					}
					return s.MinWidth(0)
				}),
				s.Height(s.Fill),
				s.MinHeight(0),
				s.Overflow(s.Clip),
			)
			chatColSize := chatCol.Size()
			chatColWidth := ui.NewMemo(func() float32 {
				if state.CanvasOpen != nil && state.CanvasOpen.Get() {
					if w := chatColSize.Get().Width; w > 0 {
						return w
					}
				}
				return rootWidth.Get()
			})
			chatCol.Children(func() {
				renderChatHeader(t, state, props.Actions, props.OnSwap, props.OnClose, props.SplitRightActive, chatColWidth)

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
					renderFindBar(t, state, props.Actions, chatColWidth)
					renderMessageRail(t, state, props.Actions, chatColWidth, railJumpTrigger, &dismissRailOverlay)
					RenderWorkerDockRoster(t, state, props.Actions)
					renderRestartRecoveryBanner(t, state, props.Actions)
				})

				renderActiveSecretSlot(t, state)
				RenderDock(t, state, props.Actions, fitMemo)
			})
			if state.CanvasOpen != nil {
				ui.Show(state.CanvasOpen, func() {
					RenderCanvasPanel(t, state, props.Actions)
				})
			}
		})
		RenderSubagentSheet(t, state, props.Actions, rootSize)
		renderFileDropScrim(t, state, dragOver)
	})

	return root
}

func renderActiveSecretSlot(t kit.Tokens, state *SessionState) {
	if state == nil || state.ActiveSecret == nil {
		return
	}
	ui.Dynamic(func() {
		req := state.ActiveSecret.Get()
		if req == nil {
			return
		}
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(6, 16, 4, 16),
			s.NoShrink(true),
		).Children(func() {
			RenderSecretRequestCard(SecretCardProps{
				Tokens:  t,
				Request: req,
				OnSubmit: func(key, value, scope string) {
					if state.OnSubmitSecret != nil {
						state.OnSubmitSecret(key, value, scope)
						return
					}
					state.ClearActiveSecret()
				},
				OnCancel: func(key string) {
					state.ClearActiveSecret()
					if state.OnCancelSecret != nil {
						state.OnCancelSecret(key)
					}
				},
			})
		})
	})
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
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().KeepFocus().
		Style(ct.ghostIconButtonStyle(kit.IconButtonCompact, ChatRadiusSM, extra...)...)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		icons.Render(iconName, kit.IconSizeControl)
	})
	return btn
}

func renderChatVerticalDivider(ct chatTokens, marginX float32) {
	attrs := []s.Attr{
		s.Width(1),
		s.Height(16),
		s.Background(ct.HairlineSubtle),
		s.NoShrink(true),
	}
	if marginX > 0 {
		attrs = append(attrs, s.Margin(0, marginX))
	}
	ui.Box().Style(attrs...)
}

func renderChatHeader(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	onSwap func(),
	onClose func(),
	splitRightActive ui.Reader[bool],
	containerWidth ui.Reader[float32],
) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	settingsOpen := state.SettingsOpen
	if settingsOpen == nil {
		settingsOpen = ui.NewSignal(false)
	}
	notBot := ui.NewMemo(func() bool {
		return !state.IsBotSession && strings.TrimSpace(state.BotHomeName.Get()) == ""
	})

	ui.Row().Role(ui.RoleRegion).Label("Chat header").Style(
		s.Width(s.Fill),
		s.Height(kit.HeaderHeight(t.Ruler)),
		s.NoShrink(true),
		s.ZIndex(10),
		s.Background(ct.CanvasBG),
		s.BorderWidth(0, 0, ct.BorderWidth, 0),
		s.Dynamic(func() s.Attr {
			if state.Scroll != nil && state.Scroll.Y() > 0 {
				return s.BorderColor(ct.HairlineSubtle)
			}
			return s.BorderColor(s.Transparent)
		}),
		s.Padding(0, 10),
		s.Align(s.Center),
		s.Gap(4),
	).Children(func() {
		renderBotHomePill(t, state, containerWidth)
		ui.Spacer()
		ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
			if state.CanvasOpen != nil && state.CanvasSource != nil {
				canOpenCanvas := ui.NewMemo(func() bool {
					return !state.CanvasOpen.Get() && strings.TrimSpace(state.CanvasSource.Get()) != ""
				})
				ui.Show(canOpenCanvas, func() {
					chatGhostIconButton(
						ct,
						icons.Sidebar,
						t.T(i18n.KeyChatCanvasOpen),
						t.T(i18n.KeyChatCanvasOpen),
						func() {
							state.CanvasOpen.Set(true)
						},
					)
				})
			}
			ui.Show(notBot, func() {
				if onClose == nil && chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnSplitRight != nil }) {
					splitBtn := chatGhostIconButton(
						ct,
						icons.Split,
						"Split Right",
						t.T(i18n.KeySplitsVertical),
						func() {
							actions.SplitRight()
						},
						s.Dynamic(func() s.Attr {
							if splitRightActive != nil && splitRightActive.Get() {
								return s.Of(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk))
							}
							return s.Of()
						}),
					)
					if splitRightActive != nil {
						splitBtn.Tooltip(func() string {
							if splitRightActive.Get() {
								return t.T(i18n.KeyChatCloseSplitRight)
							}
							return t.T(i18n.KeySplitsVertical)
						})
					}
				}
			})

			gearBtn := chatGhostIconButton(ct, icons.Settings, "Chat settings", t.T(i18n.KeyChatChatSettings), func() {
				wasOpen := settingsOpen.Peek()
				state.ClosePopovers()
				settingsOpen.Set(!wasOpen)
			})

			renderSettingsPopover(t, state, actions, gearBtn, settingsOpen)

			if onSwap != nil {
				chatGhostIconButton(ct, icons.Swap, "Swap split panes", t.T(i18n.KeySplitsSwapPanes), onSwap)
			}

			if onClose != nil {
				chatGhostIconButton(ct, icons.Close, "Close panel", t.T(i18n.KeyChatClosePanel), onClose)
			}
		})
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
		panelAttrs := ct.popoverCardMotionStyle(288, 320, ui.SideBottom, s.End)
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
			ui.Text(t.T(i18n.KeyChatFontScale)).Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return rct.sansStyle(rct.CaptionSize, s.Medium)
				}),
				s.TextColor(ct.MutedInk),
			)
			ui.Spacer()
			decBtn := chatGhostIconButton(ct, icons.Minus, "Decrease font scale", t.T(i18n.KeyChatDecreaseFontScaleCtrl), func() {
				if state.FontScale.Peek() <= MinFontScale {
					return
				}
				adjustScale(state.FontScale.Peek() - 5)
			}, s.Dynamic(func() s.Attr {
				if state.FontScale.Get() <= MinFontScale {
					return s.Of(s.Opacity(0.4), s.Cursor(s.CursorDefault))
				}
				return s.Of()
			}))
			decBtn.AccessDisabled(func() bool { return state.FontScale.Get() <= MinFontScale })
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
			incBtn := chatGhostIconButton(ct, icons.Plus, "Increase font scale", t.T(i18n.KeyChatIncreaseFontScaleCtrl), func() {
				if state.FontScale.Peek() >= MaxFontScale {
					return
				}
				adjustScale(state.FontScale.Peek() + 5)
			}, s.Dynamic(func() s.Attr {
				if state.FontScale.Get() >= MaxFontScale {
					return s.Of(s.Opacity(0.4), s.Cursor(s.CursorDefault))
				}
				return s.Of()
			}))
			incBtn.AccessDisabled(func() bool { return state.FontScale.Get() >= MaxFontScale })
			resetBtn := ui.Row().Role(ui.RoleButton).Label("Reset font scale").Tooltip(t.T(i18n.KeyChatResetFontScaleCtrl0)).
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
				ui.Text(t.T(i18n.KeyCommonReset)).Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return rct.sansStyle(rct.CaptionSize, s.Medium)
					}),
					s.NoWrap(true),
				)
			})
		})

		renderPopoverSettingRow(t, state, ct, t.T(i18n.KeyChatWidth), func() {
			renderWidthSelector(t, state, actions)
		})
		renderPopoverSettingRow(t, state, ct, t.T(i18n.KeyChatExpandSteps), func() {
			renderExpandHeightFieldSelector(
				t, state, actions, "Steps", chatExpandStepsSegMatch{}, true,
				func(h ExpandHeights) ExpandHeight { return h.Steps },
				func(h *ExpandHeights, v ExpandHeight) { h.Steps = v },
			)
		})
		renderPopoverSettingRow(t, state, ct, t.T(i18n.KeyChatExpandThinking), func() {
			renderExpandHeightFieldSelector(
				t, state, actions, "Thinking", chatExpandThinkingSegMatch{}, false,
				func(h ExpandHeights) ExpandHeight { return h.Thinking },
				func(h *ExpandHeights, v ExpandHeight) { h.Thinking = NormalizeBoundedExpandHeight(v) },
			)
		})
		renderPopoverSettingRow(t, state, ct, t.T(i18n.KeyChatExpandToolOutput), func() {
			renderExpandHeightFieldSelector(
				t, state, actions, "Output", chatExpandOutputSegMatch{}, true,
				func(h ExpandHeights) ExpandHeight { return h.ToolOutput },
				func(h *ExpandHeights, v ExpandHeight) { h.ToolOutput = v },
			)
		})
		renderPopoverSettingRow(t, state, ct, t.T(i18n.KeyChatExpandInlineDiff), func() {
			renderExpandHeightFieldSelector(
				t, state, actions, "Diff", chatExpandDiffSegMatch{}, false,
				func(h ExpandHeights) ExpandHeight { return h.InlineDiff },
				func(h *ExpandHeights, v ExpandHeight) { h.InlineDiff = NormalizeBoundedExpandHeight(v) },
			)
		})
	}, ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: 4})
}

func renderPopoverSettingRow(t kit.Tokens, state *SessionState, ct chatTokens, label string, renderControl func()) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
		ui.Text(label).Style(
			s.Dynamic(func() s.Attr {
				rct := resolveChatTokens(t, state.FontScale.Get())
				return rct.sansStyle(rct.CaptionSize, s.Medium)
			}),
			s.TextColor(ct.MutedInk),
		)
		renderControl()
	})
}

type popoverSegmentedOption[T comparable] struct {
	id    T
	a11y  string
	label string
	tip   string
}

func renderPopoverSegmentedSelector[T comparable](
	t kit.Tokens,
	state *SessionState,
	groupLabel string,
	matchKey any,
	current func() T,
	onSelect func(T),
	options []popoverSegmentedOption[T],
) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	ui.Row().Role(ui.RoleRadioGroup).Label(groupLabel).Style(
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
			isSelected := func() bool { return current() == choice.id }
			btn := ui.Row().Role(ui.RoleRadio).Label(choice.a11y).Tooltip(choice.tip).
				AccessSelected(isSelected).
				Focusable().KeepFocus().
				Style(
					s.Position(s.Relative),
					s.Height(24),
					s.Padding(0, 8),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(ChatRadiusXS),
					s.Cursor(s.CursorPointer),
					kit.HoverColorMotion(),
					ct.focusRingAttr(),
					s.Dynamic(func() s.Attr {
						if isSelected() {
							return s.Of(s.Background(s.Transparent), s.TextColor(ct.StrongInk))
						}
						return s.Of(
							s.Background(s.Transparent),
							s.TextColor(ct.MutedInk),
							s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
						)
					}),
				)
			btn.OnClick(func() { onSelect(choice.id) })
			btn.Children(func() {
				ui.Show(isSelected, func() {
					ui.Box().IgnoreInput(true).Style(
						s.Position(s.Absolute),
						s.Insets(0),
						s.Radius(ChatRadiusXS),
						s.Background(ct.ActiveBG),
						kit.MatchedSlide(matchKey),
					)
				})
				ui.Text(choice.label).Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						w := s.Regular
						if isSelected() {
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

func renderWidthSelector(t kit.Tokens, state *SessionState, actions ChatActions) {
	renderPopoverSegmentedSelector(
		t,
		state,
		"Transcript width",
		chatWidthSegMatch{},
		state.ContentWidth.Get,
		func(id ContentWidth) {
			state.ContentWidth.Set(id)
			if actions != nil {
				actions.UpdateSettings(state.FontScale.Peek(), id)
			}
		},
		[]popoverSegmentedOption[ContentWidth]{
			{ContentWidthDefault, "Comfortable", t.T(i18n.KeyChatComfortable), t.T(i18n.KeyChatComfortableReadingWidth)},
			{ContentWidthWide, "Wide", t.T(i18n.KeyChatWide), t.T(i18n.KeyChatWideReadingWidth)},
			{ContentWidthFull, "Full", t.T(i18n.KeyChatFull), t.T(i18n.KeyChatFullPaneWidth)},
		},
	)
}

type chatWidthSegMatch struct{}

type chatExpandStepsSegMatch struct{}

type chatExpandThinkingSegMatch struct{}

type chatExpandOutputSegMatch struct{}

type chatExpandDiffSegMatch struct{}

func renderExpandHeightFieldSelector(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	a11yPrefix string,
	matchKey any,
	allowFull bool,
	get func(ExpandHeights) ExpandHeight,
	set func(*ExpandHeights, ExpandHeight),
) {
	opts := []popoverSegmentedOption[ExpandHeight]{
		{ExpandHeightCompact, a11yPrefix + " small expand height", t.T(i18n.KeySettingsChatExpandCompact), t.T(i18n.KeyChatExpandCompactTip)},
		{ExpandHeightLarge, a11yPrefix + " large expand height", t.T(i18n.KeySettingsChatExpandLarge), t.T(i18n.KeyChatExpandLargeTip)},
	}
	if allowFull {
		opts = append(opts, popoverSegmentedOption[ExpandHeight]{
			ExpandHeightFull, a11yPrefix + " full expand height", t.T(i18n.KeySettingsChatExpandFull), t.T(i18n.KeyChatExpandFullTip),
		})
	}
	renderPopoverSegmentedSelector(
		t,
		state,
		a11yPrefix+" expand height",
		matchKey,
		func() ExpandHeight {
			norm := NormalizeExpandHeights(state.ExpandHeights.Get())
			return get(norm)
		},
		func(id ExpandHeight) {
			next := NormalizeExpandHeights(state.ExpandHeights.Peek())
			set(&next, id)
			next = NormalizeExpandHeights(next)
			state.ExpandHeights.Set(next)
			if actions != nil {
				actions.SetExpandHeights(next)
			}
		},
		opts,
	)
}

func renderBotHomePill(t kit.Tokens, state *SessionState, containerWidth ui.Reader[float32]) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	showPill := ui.NewMemo(func() bool {
		if strings.TrimSpace(state.BotHomeName.Get()) == "" {
			return false
		}
		if containerWidth != nil && containerWidth.Get() > 0 && containerWidth.Get() <= 220 {
			return false
		}
		return true
	})

	ui.Show(showPill, func() {
		isOpen := func() bool {
			return state.BotHomeOpen != nil && state.BotHomeOpen.Get()
		}
		pill := ui.Row().Role(ui.RoleButton).Label("Toggle Bot Home").Focusable().KeepFocus().
			Tooltip(func() string {
				name := strings.TrimSpace(state.BotHomeName.Get())
				sum := strings.TrimSpace(state.BotHomeSummary.Get())
				if sum != "" {
					return name + " · " + sum
				}
				return name
			}).
			Style(
				s.Height(28),
				s.MinWidth(0),
				s.Shrink(1),
				s.MaxWidth(260),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(0, 10),
				s.Radius(ChatRadiusSM),
				s.Overflow(s.Clip),
				s.BorderWidth(ct.BorderWidth),
				s.Cursor(s.CursorPointer),
				s.Pressed(s.Scale(0.98)),
				kit.ButtonPressMotion(),
				ct.focusRingAttr(),
				s.Dynamic(func() s.Attr {
					if isOpen() {
						return s.Of(
							s.Background(kit.Color(t.Palette.TextMain).Alpha(0.11)),
							s.BorderColor(ct.HairlineStrong),
						)
					}
					return s.Of(
						s.Background(ct.PopoverBG),
						s.BorderColor(ct.HairlineDefault),
						s.Hover(s.Background(ct.HoverBG), s.BorderColor(ct.HairlineStrong)),
					)
				}),
			)
		if state.OnToggleBotHome != nil {
			pill.OnClick(state.OnToggleBotHome)
		}
		pill.Children(func() {
			ui.Dynamic(func() {
				curAgent := effectiveAgentID(state.AgentID.Get())
				ui.Box().Style(
					s.Size(13),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Margin(1, 0, 0, 0),
					s.TextColor(ct.MutedInk),
					s.NoShrink(true),
				).Children(func() {
					icons.Render(agentIconName(curAgent), 13)
				})
			})
			ui.Text(func() string {
				return strings.TrimSpace(state.BotHomeName.Get())
			}).Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return rct.sansStyle(rct.CaptionSize, s.Medium)
				}),
				s.TextColor(ct.StrongInk),
				s.SingleLine(true),
				s.MinWidth(0),
				s.MaxWidth(160),
				s.NoShrink(true),
			)
			ui.Show(func() bool {
				return strings.TrimSpace(state.BotHomeSummary.Get()) != "" &&
					(containerWidth == nil || containerWidth.Get() == 0 || containerWidth.Get() >= 420)
			}, func() {
				ui.Text(func() string {
					return "· " + strings.TrimSpace(state.BotHomeSummary.Get())
				}).Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return rct.sansStyle(rct.MicroSize, s.Regular)
					}),
					s.TextColor(ct.MutedInk),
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
	visible := ui.NewMemo(func() bool {
		b := state.RecoveryBanner.Get()
		return b.Visible && len(b.Sessions) > 0
	})
	expanded := ui.NewMemo(func() bool {
		return state.RecoveryBanner.Get().Expanded
	})

	ui.Show(visible, func() {
		ui.Column().Role(ui.RoleStatus).Label("Restart recovery banner").KeepFocus().Style(
			s.Position(s.Absolute),
			s.Bottom(12),
			s.Left(16),
			s.ZIndex(12),
			s.Width(340),
			s.MaxWidth(s.Percent(90)),
			s.Background(ct.NoticeBG),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineDefault),
			s.Radius(ChatRadiusLG),
			ct.popoverShadowAttr(),
			kit.FloatMotion(10),
			s.Padding(10, 12),
			s.Gap(8),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(8)).Children(func() {
				ui.Box().Style(s.NoShrink(true), s.Padding(2, 0, 0, 0)).Children(func() {
					ui.Dynamic(func() {
						phase := strings.ToLower(strings.TrimSpace(state.RecoveryBanner.Get().Phase))
						switch phase {
						case "resuming":
							renderActivitySpinner(14, ct.MutedInk, ct.HairlineSubtle)
						case "finished":
							ui.Box().Style(s.TextColor(ct.SuccessInk)).Children(func() {
								icons.Render(icons.CheckCircle, 14)
							})
						default:
							ui.Box().Style(s.TextColor(ct.WarnIcon)).Children(func() {
								icons.Render(icons.Refresh, 14)
							})
						}
					})
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(func() string {
						b := state.RecoveryBanner.Get()
						switch strings.ToLower(strings.TrimSpace(b.Phase)) {
						case "resuming":
							return t.T(i18n.KeyChatResumingChats)
						case "finished":
							return t.T(i18n.KeyChatRecoveryFinished)
						default:
							n := len(b.Sessions)
							return t.Plural(n, i18n.KeyChatChatsInterruptedSingular, i18n.KeyChatChatsInterruptedPlural)
						}
					}).Style(
						s.Dynamic(func() s.Attr {
							rct := resolveChatTokens(t, state.FontScale.Get())
							return rct.sansStyle(rct.UISize, s.Medium)
						}),
						s.TextColor(ct.StrongInk),
					)
					ui.Text(t.T(i18n.KeyChatResumingWonTSendYour)).Style(
						s.Dynamic(func() s.Attr {
							rct := resolveChatTokens(t, state.FontScale.Get())
							return rct.sansStyle(rct.CaptionSize, s.Regular)
						}),
						s.TextColor(ct.MutedInk),
					)
				})
				toggleBtn := ui.Row().Role(ui.RoleButton).Label("Toggle recovery details").Tooltip(t.T(i18n.KeyChatDetails)).Focusable().KeepFocus().Style(
					s.Size(26),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(ChatRadiusSM),
					s.Background(s.Transparent),
					s.TextColor(ct.MutedInk),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
					s.Pressed(s.Scale(0.95)),
					kit.ButtonPressMotion(),
					ct.focusRingAttr(),
					s.NoShrink(true),
				)
				toggleBtn.OnClick(func() {
					b := state.RecoveryBanner.Peek()
					b.Expanded = !b.Expanded
					state.RecoveryBanner.Set(b)
				})
				toggleBtn.Children(func() {
					ui.Box().Style(
						kit.ChevronMotion(),
						s.Dynamic(func() s.Attr {
							if expanded.Get() {
								return s.Rotate(180)
							}
							return s.Rotate(0)
						}),
					).Children(func() {
						icons.Render(icons.ChevronDown, 14)
					})
				})
				chatGhostIconButton(ct, icons.Close, "Dismiss recovery banner", t.T(i18n.KeyCommonDismiss2), func() {
					b := state.RecoveryBanner.Peek()
					b.Visible = false
					state.RecoveryBanner.Set(b)
					if actions != nil {
						actions.DismissRecovery()
					}
				})
			})

			ui.Dynamic(func() {
				banner := state.RecoveryBanner.Get()
				if strings.EqualFold(strings.TrimSpace(banner.Phase), "resuming") {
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
				if len(resumableIDs) == 0 && needsYouCount == 0 {
					return
				}
				rct := resolveChatTokens(t, state.FontScale.Get())
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.End), s.Gap(6)).Children(func() {
					if needsYouCount > 0 {
						renderToastButton(
							rct,
							t.Tf(i18n.KeyChatNeedsYouD, needsYouCount),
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
							t.T(i18n.KeyChatResume),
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
			})

			ui.Show(expanded, func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.MaxHeight(200),
					s.Overflow(s.Scroll),
					s.Gap(4),
					s.Padding(6, 0, 0, 0),
					s.BorderWidth(ct.BorderWidth, 0, 0, 0),
					s.BorderColor(ct.HairlineSubtle),
					kit.CollapseMotion(),
				).Children(func() {
					ui.Dynamic(func() {
						banner := state.RecoveryBanner.Get()
						rct := resolveChatTokens(t, state.FontScale.Get())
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
								ui.Text(localizedRecoveryStatus(t, item.Status)).Style(
									rct.sansStyle(rct.MicroSize, s.Medium),
									s.TextColor(ct.MutedInk),
									s.NoWrap(true),
								)
								chatGhostIconButton(ct, icons.ExternalLink, "Open recovery "+item.SessionID, t.T(i18n.KeyCommonOpen), func() {
									if actions != nil {
										actions.OpenRecoverySession(item.SessionID)
									}
								})
							})
						}
					})
				})
			})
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
		s.Pressed(s.Scale(0.97)),
		kit.ButtonPressMotion(),
		ct.focusRingAttr(),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
	})
}

func renderFileDropScrim(t kit.Tokens, state *SessionState, dragOver *ui.Signal[bool]) {
	ui.Show(dragOver, func() {
		ct := resolveChatTokens(t, state.FontScale.Peek())
		ui.Box().PassThrough(true).Style(
			s.Position(s.Absolute),
			s.Insets(0),
			s.ZIndex(25),
			s.Background(ct.CanvasBG.Alpha(0.82)),
			kit.ModalBackdropMotion(),
		)
		ui.Column().Role(ui.RoleStatus).Label("File drop overlay").PassThrough(true).Style(
			s.Position(s.Absolute),
			s.Insets(0),
			s.ZIndex(26),
			s.Align(s.Center),
			s.Justify(s.Center),
			kit.ModalPanelMotion(),
		).Children(func() {
			ui.Column().Style(
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(10),
				s.Padding(24, 32),
				s.Radius(ChatRadiusLG),
				s.Background(ct.PopoverBG),
				s.BorderWidth(1.5),
				s.BorderStyle(s.Dashed),
				s.BorderColor(ct.HairlineStrong),
				ct.popoverShadowAttr(),
			).Children(func() {
				ui.Box().Style(
					s.Size(44),
					s.Radius(ChatRadiusMD),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(ct.SubtleFill),
					s.TextColor(ct.StrongInk),
				).Children(func() {
					icons.Render(icons.Paperclip, 18)
				})
				ui.Text(t.T(i18n.KeyChatDropToAttachToThis)).Style(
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

func contentWidthMaxAttr(state *SessionState) s.Attr {
	return s.Dynamic(func() s.Attr {
		maxW := ContentWidthPX(state.ContentWidth.Get())
		if maxW <= 0 {
			return s.MaxWidth(s.Percent(100))
		}
		return s.MaxWidth(maxW)
	})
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
