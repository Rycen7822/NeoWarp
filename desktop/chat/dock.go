package chat

import (
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// DockFitLevel orders progressive overflow fallback: "" -> queue -> composer -> card -> transcript -> dock.
type DockFitLevel uint8

const (
	DockFitNone DockFitLevel = iota
	DockFitQueue
	DockFitComposer
	DockFitCard
	DockFitTranscript
	DockFitDock
)

type agentRailActiveMatch struct{}

func (l DockFitLevel) Tokens() string {
	switch l {
	case DockFitQueue:
		return "queue"
	case DockFitComposer:
		return "queue composer"
	case DockFitCard:
		return "queue composer card"
	case DockFitTranscript:
		return "queue composer card transcript"
	case DockFitDock:
		return "queue composer card transcript dock"
	default:
		return ""
	}
}

type DockFitInput struct {
	ContainerHeight  float32
	HeaderHeight     float32
	MinTranscriptPX  float32
	HasQueue         bool
	QueueNaturalPX   float32
	QueueCollapsedPX float32
	HasAttachments   bool
	HasPromptCard    bool
	CardNaturalPX    float32
	CardCappedPX     float32
	TrayNaturalPX    float32
	ComposerNatural  float32
	ComposerCapped   float32
}

type DockFitResult struct {
	Level               DockFitLevel
	Tokens              string
	QueueCollapsed      bool
	ComposerMaxLines    int
	CardScrollMaxHeight float32
	TranscriptFloorPX   float32
	DockScrolls         bool
	DockMaxHeight       float32
}

// ComputeDockFit applies progressive 6-level dock overflow fallback, skipping inapplicable levels.
func ComputeDockFit(in DockFitInput) DockFitResult {
	minTranscript := in.MinTranscriptPX
	if minTranscript <= 0 {
		minTranscript = 160
	}
	queueCollapsedPX := in.QueueCollapsedPX
	if queueCollapsedPX <= 0 {
		queueCollapsedPX = 36
	}
	cardCappedPX := in.CardCappedPX
	if cardCappedPX <= 0 {
		cardCappedPX = 180
	}
	composerNatural := in.ComposerNatural
	if composerNatural <= 0 {
		composerNatural = 112
	}
	composerCapped := in.ComposerCapped
	if composerCapped <= 0 {
		composerCapped = 76
	}

	avail := in.ContainerHeight - in.HeaderHeight
	if avail <= 0 {
		return DockFitResult{
			Level:             DockFitNone,
			Tokens:            DockFitNone.Tokens(),
			ComposerMaxLines:  8,
			TranscriptFloorPX: minTranscript,
		}
	}

	adaptiveMaxLines := min(max(int(avail*0.35/20), 8), 12)
	hasComposerCap := in.HasPromptCard || in.HasAttachments
	eval := func(level DockFitLevel) (DockFitResult, bool) {
		res := DockFitResult{
			Level:             level,
			Tokens:            level.Tokens(),
			ComposerMaxLines:  adaptiveMaxLines,
			TranscriptFloorPX: minTranscript,
		}
		qH := float32(0)
		if in.HasQueue {
			if level >= DockFitQueue {
				res.QueueCollapsed = true
				qH = min(in.QueueNaturalPX, queueCollapsedPX)
			} else {
				qH = in.QueueNaturalPX
			}
		}
		compH := composerNatural
		if level >= DockFitComposer && hasComposerCap {
			res.ComposerMaxLines = 3
			compH = min(composerNatural, composerCapped)
		}
		cardH := float32(0)
		if in.HasPromptCard {
			if level >= DockFitCard {
				res.CardScrollMaxHeight = cardCappedPX
				cardH = min(in.CardNaturalPX, cardCappedPX)
			} else {
				cardH = in.CardNaturalPX
			}
		}
		floor := minTranscript
		if level >= DockFitTranscript {
			floor = 0
			res.TranscriptFloorPX = 0
		}
		dockH := qH + in.TrayNaturalPX + cardH + compH
		if level == DockFitDock {
			res.DockScrolls = true
			res.DockMaxHeight = avail
			return res, true
		}
		return res, dockH+floor <= avail+0.5
	}

	for level := DockFitNone; level <= DockFitDock; level++ {
		if (level == DockFitQueue && !in.HasQueue) ||
			(level == DockFitComposer && !hasComposerCap) ||
			(level == DockFitCard && !in.HasPromptCard) {
			continue
		}
		if res, ok := eval(level); ok {
			return res
		}
	}
	res, _ := eval(DockFitDock)
	return res
}

func dockChatTokensPeek(t kit.Tokens, state *SessionState) chatTokens {
	scale := DefaultFontScale
	if state != nil && state.FontScale != nil {
		scale = state.FontScale.Peek()
	}
	return resolveChatTokens(t, scale)
}

func dockChatTokensGet(t kit.Tokens, state *SessionState) chatTokens {
	scale := DefaultFontScale
	if state != nil && state.FontScale != nil {
		scale = state.FontScale.Get()
	}
	return resolveChatTokens(t, scale)
}

func RenderDock(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	fitSig ui.Reader[DockFitResult],
) ui.Element {
	c := ui.Current()
	ct := dockChatTokensPeek(t, state)

	dockOuter := ui.Box().Role(ui.RoleRegion).Label("Chat bottom dock")
	dockSize := dockOuter.Size()
	dockOuter.Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Background(ct.CanvasBG),
		s.Dynamic(func() s.Attr {
			padX := float32(16)
			if w := dockSize.Get().Width; w > 0 && w < 480 {
				padX = 12
			}
			fit := fitSig.Get()
			if fit.DockScrolls && fit.DockMaxHeight > 0 {
				return s.Of(s.Padding(8, padX, 16, padX), s.MaxHeight(fit.DockMaxHeight), s.Overflow(s.Scroll))
			}
			return s.Padding(8, padX, 16, padX)
		}),
	)

	dockOuter.Children(func() {
		col := ui.Column().Style(
			s.Width(s.Fill),
			s.Gap(0),
			contentWidthMaxAttr(state),
		)

		col.Children(func() {
			ui.Dynamic(func() {
				req := state.ActivePrompt.Get()
				subID := state.ActiveSubagentID.Get()
				if subID != "" {
					if _, ok := findWorkerByID(state.Workers.Get(), subID); !ok {
						subID = ""
					}
				}
				if req == nil || subID != "" {
					return
				}
				cs := state.PromptCardStateFor(req)
				ui.Box().Style(s.Width(s.Fill), s.Margin(0, 0, 6, 0), kit.FloatMotion(8)).Children(func() {
					RenderPromptCard(t, cs, func() float32 {
						return fitSig.Get().CardScrollMaxHeight
					}, resolveSessionPrompt(state, actions))
				})
			})

			renderNoticeBanner(t, state)
			renderUnifiedComposerTray(t, state, actions, fitSig)
			renderUsageLimitDock(t, state, actions)
			renderComposerCard(t, c, state, actions, fitSig)
			renderBottomNotificationTray(t, state)
		})
	})

	return dockOuter
}

func isNoticeError(msg string) bool {
	low := strings.ToLower(msg)
	for _, needle := range []string{
		"fail", "error", "unavailable", "cannot", "denied", "invalid", "timeout",
		"失败", "错误", "不可用", "无法", "拒绝", "无效", "超时",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func dockIconButton(
	ct chatTokens,
	iconName string,
	iconSize float32,
	boxSize float32,
	radius float32,
	label, tooltip string,
	onClick func(),
	extra ...s.Attr,
) ui.Element {
	btn := ui.Box().Role(ui.RoleButton).Label(label).KeepFocus().Style(
		ct.ghostIconButtonStyle(boxSize, radius, extra...)...,
	)
	if tooltip != "" {
		btn.Tooltip(tooltip)
	}
	btn.OnClick(onClick)
	btn.Children(func() {
		icons.Render(iconName, iconSize)
	})
	return btn
}

func dockGhostAction(
	ct chatTokens,
	text, label string,
	onClick func(),
	extra ...s.Attr,
) ui.Element {
	attrs := make([]s.Attr, 0, 10+len(extra))
	attrs = append(attrs,
		s.Height(24),
		s.Padding(0, 8),
		s.Radius(ComposerInnerRadius),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
		s.Pressed(s.Scale(0.97)),
		kit.ButtonPressMotion(),
		ct.focusRingAttr(),
	)
	btn := ui.Row().Role(ui.RoleButton).Label(label).KeepFocus().Style(append(attrs, extra...)...)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
	})
	return btn
}

func dockCompactButton(
	ct chatTokens,
	text, label string,
	primary bool,
	onClick func(),
) ui.Element {
	bg, hoverBG, fg := ct.SecondaryFill, ct.SecondaryHoverFill, ct.StrongInk
	if primary {
		bg, hoverBG, fg = ct.PrimaryFill, ct.PrimaryHoverFill, ct.PrimaryOnFill
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).KeepFocus().Style(
		s.Height(24),
		s.Padding(0, 10),
		s.Radius(ComposerInnerRadius),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Justify(s.Center),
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
		ui.Text(text).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.TextColor(fg), s.NoWrap(true))
	})
	return btn
}

func renderNoticeBanner(t kit.Tokens, state *SessionState) {
	ui.Dynamic(func() {
		msg := strings.TrimSpace(state.Notice.Get())
		if msg == "" {
			return
		}
		ct := dockChatTokensGet(t, state)
		errKind := isNoticeError(msg)
		bg := ct.NoticeBG
		border := ct.HairlineDefault
		iconName := icons.Info
		iconColor := ct.MutedInk
		textColor := ct.BodyInk
		if errKind {
			bg = ct.ErrorTint
			border = ct.ErrorInk.Alpha(0.30)
			iconName = icons.AlertTriangle
			iconColor = ct.ErrorInk
			textColor = ct.ErrorInk
		}
		ui.Row().Role(ui.RoleStatus).Label("Chat notice").Style(
			s.Width(s.Fill),
			s.Margin(0, 0, 6, 0),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(6, 6, 6, 10),
			s.Radius(ChatRadiusMD),
			s.Background(bg),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(border),
			kit.FloatMotion(6),
		).Children(func() {
			ui.Box().Style(s.TextColor(iconColor), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 14)
			})
			ui.Text(msg).Style(
				ct.sansStyle(ct.CodeSize, s.Regular),
				s.TextColor(textColor),
				s.Grow(1),
				s.MinWidth(0),
			)
			dockIconButton(ct, icons.Close, 12, 24, ChatRadiusSM, "Dismiss notice", t.T(i18n.KeyCommonDismiss2), func() {
				state.Notice.Set("")
			})
		})
	})
}

func trayNoticeVisual(ct chatTokens, level string) (string, s.Color, s.Color) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "error":
		return icons.AlertTriangle, ct.ErrorInk, ct.ErrorInk
	case "warning":
		return icons.AlertTriangle, ct.WarnInk, ct.BodyInk
	default:
		return icons.Info, ct.MutedInk, ct.MutedInk
	}
}

func renderBottomNotificationTray(t kit.Tokens, state *SessionState) {
	if state == nil || state.TrayNotices == nil || state.TrayNoticesExpanded == nil {
		return
	}
	ui.Dynamic(func() {
		notices := state.TrayNotices.Get()
		if len(notices) == 0 {
			return
		}
		expanded := state.TrayNoticesExpanded.Get()
		ct := dockChatTokensGet(t, state)
		latest := notices[0]
		total := 0
		for _, n := range notices {
			if n.Count > 1 {
				total += n.Count
			} else {
				total++
			}
		}
		iconName, iconColor, textColor := trayNoticeVisual(ct, latest.Level)
		toggleTip := t.T(i18n.KeyChatTrayExpandNotifications)
		chevName := icons.ChevronDown
		if expanded {
			toggleTip = t.T(i18n.KeyChatTrayCollapseNotifications)
			chevName = icons.ChevronUp
		}

		ui.Column().Role(ui.RoleRegion).Label("Notifications tray").Style(
			s.Width(s.Fill),
			s.Margin(6, 0, 0, 0),
			s.Radius(ChatRadiusMD),
			s.Background(ct.SubtleFill),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineSubtle),
			s.Overflow(s.Clip),
		).Children(func() {
			header := ui.Row().Role(ui.RoleButton).Label(toggleTip).Expanded(expanded).Focusable().Style(
				s.Width(s.Fill),
				s.MinHeight(26),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(3, 6, 3, 10),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.Hover(s.Background(ct.HoverBG)),
				s.Cursor(s.CursorPointer),
			)
			header.OnClick(func() {
				state.TrayNoticesExpanded.Set(!state.TrayNoticesExpanded.Peek())
			})
			header.Children(func() {
				ui.Box().Style(s.TextColor(iconColor), s.NoShrink(true)).Children(func() {
					icons.Render(iconName, 12)
				})
				summaryText := latest.Text
				if expanded {
					summaryText = t.Tf(i18n.KeyChatTrayNotificationsCount, total)
				}
				ui.Text(summaryText).Style(
					ct.sansStyle(ct.CaptionSize, s.Regular),
					s.TextColor(textColor),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				if !expanded && total > 1 {
					ui.Text(t.Tf(i18n.KeyChatTrayNotificationsCount, total)).Style(
						ct.monoStyle(ct.CaptionSize),
						s.TextColor(ct.HintInk),
						s.NoWrap(true),
						s.NoShrink(true),
					)
				}
				ui.Box().Style(s.TextColor(ct.HintInk), s.NoShrink(true)).Children(func() {
					icons.Render(chevName, 12)
				})
				dockIconButton(ct, icons.Close, 11, 20, ChatRadiusSM, "Clear tray notifications", t.T(i18n.KeyChatTrayClearNotifications), func() {
					state.ClearTrayNotices()
				})
			})

			if expanded {
				ui.Box().Style(s.Width(s.Fill), s.Height(ct.BorderWidth), s.Background(ct.HairlineSubtle))
				ui.Column().Style(
					s.Width(s.Fill),
					s.MaxHeight(140),
					s.Overflow(s.Scroll),
					s.Padding(4, 10, 6, 10),
					s.Gap(4),
				).Children(func() {
					for _, n := range notices {
						ic, icCol, txtCol := trayNoticeVisual(ct, n.Level)
						ui.Row().Style(
							s.Width(s.Fill),
							s.Align(s.Start),
							s.Gap(6),
						).Children(func() {
							ui.Box().Style(s.TextColor(icCol), s.Margin(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
								icons.Render(ic, 12)
							})
							ui.Text(n.Text).Style(
								ct.sansStyle(ct.CaptionSize, s.Regular),
								s.TextColor(txtCol),
								s.Grow(1),
								s.MinWidth(0),
							)
							if n.Count > 1 {
								ui.Text(fmt.Sprintf("×%d", n.Count)).Style(
									ct.monoStyle(ct.CaptionSize),
									s.TextColor(ct.HintInk),
									s.NoWrap(true),
									s.NoShrink(true),
								)
							}
						})
					}
				})
			}
		})
	})
}

func renderUsageLimitDock(t kit.Tokens, state *SessionState, actions ChatActions) {
	showUsage := ui.NewMemo(func() bool {
		u := state.UsageLimit.Get()
		return u.Active || u.Interrupted
	})
	ui.Show(showUsage, func() {
		ui.Box().Style(s.Width(s.Fill), s.Position(s.Relative), s.ZIndex(2), kit.TrayFadeMotion()).Children(func() {
			ui.Dynamic(func() {
				u := state.UsageLimit.Get()
				if !u.Active && !u.Interrupted {
					return
				}
				ct := dockChatTokensGet(t, state)
				iconName := icons.Info
				iconColor := ct.MutedInk
				title := strings.TrimSpace(u.Reason)
				if u.Active {
					iconName = icons.AlertTriangle
					iconColor = ct.WarnIcon
					if title == "" {
						title = t.T(i18n.KeyChatUsageLimitReached)
					}
				} else if title == "" {
					title = t.T(i18n.KeyChatTurnInterrupted)
				}
				ui.Row().Role(ui.RoleStatus).Label("Usage limit or interrupted dock").Style(
					s.Width(s.Fill),
					s.MinHeight(32),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(6, 10),
					s.Background(ct.TrayBG),
					s.BorderWidth(ct.BorderWidth, ct.BorderWidth, 0, ct.BorderWidth),
					s.BorderColor(ct.HairlineComposer),
					s.Radius(ComposerRadius, ComposerRadius, 0, 0),
				).Children(func() {
					ui.Box().Style(s.TextColor(iconColor), s.NoShrink(true)).Children(func() {
						icons.Render(iconName, 14)
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
						ui.Text(title).Style(
							ct.sansStyle(ct.UISize, s.Semibold),
							s.TextColor(ct.StrongInk),
							s.SingleLine(true),
						)
						if hint := strings.TrimSpace(u.ResetHint); hint != "" {
							ui.Text(hint).Style(
								ct.tabularSansStyle(ct.CaptionSize, s.Regular),
								s.TextColor(ct.MutedInk),
								s.SingleLine(true),
							)
						}
					})
					if u.CanContinue {
						dockCompactButton(ct, t.T(i18n.KeyChatContinue), "Continue interrupted chat", true, func() {
							if actions != nil {
								actions.ContinueInterrupted()
							}
						})
					}
					if u.CanSwitchAgent {
						dockCompactButton(ct, t.T(i18n.KeyChatSwitchAgent), "Switch agent", false, func() {
							if actions != nil {
								actions.SwitchAgent()
							}
						})
					}
				})
			})
		})
	})
}

func renderUnifiedComposerTray(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	fitSig ui.Reader[DockFitResult],
) {
	planOpen := ui.NewSignal(false)
	queueFolded := ui.NewSignal(false)
	queueUserOpen := ui.NewSignal(false)
	editingID := ui.NewSignal("")
	editBuf := ui.NewSignal("")
	queueFitCollapsed := ui.NewMemo(func() bool {
		return fitSig.Get().QueueCollapsed
	})

	ui.Watch(func() bool {
		return len(state.Queue.Get()) == 0
	}, func(empty, _ bool) {
		if empty {
			if queueFolded.Peek() {
				queueFolded.Set(false)
			}
			if queueUserOpen.Peek() {
				queueUserOpen.Set(false)
			}
		}
	})

	ui.Watch(func() bool {
		cur := editingID.Get()
		if cur == "" {
			return false
		}
		for _, it := range state.Queue.Get() {
			if it.ID == cur {
				return false
			}
		}
		return true
	}, func(missing, _ bool) {
		if missing {
			editingID.Set("")
			editBuf.Set("")
		}
	})

	hasGoal := ui.NewMemo(func() bool {
		return strings.TrimSpace(state.ThreadGoal.Get()) != ""
	})
	hasPlan := ui.NewMemo(func() bool {
		return len(state.PlanSteps.Get()) > 0
	})
	hasQueue := ui.NewMemo(func() bool {
		return HasQueueTray(state.Queue.Get(), state.QueuePause.Get())
	})
	hasTray := ui.NewMemo(func() bool {
		return hasGoal.Get() || hasPlan.Get() || hasQueue.Get()
	})
	planDivider := ui.NewMemo(func() bool {
		return hasGoal.Get() && hasPlan.Get()
	})
	queueDivider := ui.NewMemo(func() bool {
		return (hasGoal.Get() || hasPlan.Get()) && hasQueue.Get()
	})

	ui.Show(hasTray, func() {
		ct := dockChatTokensPeek(t, state)
		ui.Box().Style(
			s.Width(s.Fill),
			s.Position(s.Relative),
			s.ZIndex(1),
			kit.TrayFadeMotion(),
		).Children(func() {
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(0, 8, 0, 8),
				s.Dynamic(func() s.Attr {
					u := state.UsageLimit.Get()
					if u.Active || u.Interrupted {
						return s.Margin(0)
					}
					return s.Margin(0, 0, -4, 0)
				}),
			).Children(func() {
				ui.Column().Role(ui.RoleRegion).Label("Composer tray").Style(
					s.Width(s.Fill),
					s.Radius(ComposerRadius, ComposerRadius, 0, 0),
					s.BorderWidth(ct.BorderWidth, ct.BorderWidth, 0, ct.BorderWidth),
					s.BorderColor(ct.HairlineComposer),
					s.Background(ct.TrayBG),
					s.Overflow(s.Clip),
					s.Dynamic(func() s.Attr {
						u := state.UsageLimit.Get()
						if u.Active || u.Interrupted {
							return s.Padding(0)
						}
						return s.Padding(0, 0, 4, 0)
					}),
				).Children(func() {
					ui.Show(hasGoal, func() {
						renderTrayGoalSection(t, state, actions)
					})
					ui.Show(planDivider, func() {
						ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(ct.HairlineSubtle))
					})
					ui.Show(hasPlan, func() {
						renderTrayPlanSection(t, state, planOpen)
					})
					ui.Show(queueDivider, func() {
						ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(ct.HairlineSubtle))
					})
					ui.Show(hasQueue, func() {
						renderTrayQueueSection(t, state, actions, queueFitCollapsed, queueFolded, queueUserOpen, editingID, editBuf)
					})
				})
			})
		})
	})
}

func clearThreadGoal(state *SessionState, actions ChatActions) {
	if chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnClearGoal != nil }) {
		actions.ClearGoal()
		return
	}
	state.ThreadGoal.Set("")
}

func renderTrayGoalSection(t kit.Tokens, state *SessionState, actions ChatActions) {
	ct := dockChatTokensPeek(t, state)
	ui.Row().Role(ui.RoleStatus).Label("Thread goal banner").Style(
		s.Width(s.Fill),
		s.MinHeight(32),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(4, 6, 4, 10),
	).Children(func() {
		ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Info, 13)
		})
		ui.Text(ct.Tokens.T(i18n.KeyChatGoal)).Style(ct.sansStyle(ct.CaptionSize, s.Semibold), s.TextColor(ct.MutedInk), s.NoWrap(true))
		ui.Text(func() string { return strings.TrimSpace(state.ThreadGoal.Get()) }).Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.BodyInk),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
		)
		dockIconButton(ct, icons.Close, 12, 24, ChatRadiusSM, "Clear thread goal", ct.Tokens.T(i18n.KeyChatClearGoal2), func() {
			clearThreadGoal(state, actions)
		})
	})
}

func renderPlanStepsList(ct chatTokens, steps []PlanStep, wrap bool) {
	for _, st := range steps {
		status := NormalizePlanStatus(st.Status)
		iconName := icons.Circle
		iconColor := ct.HintInk
		textStyle := s.Of(ct.sansStyle(ct.UISize, s.Regular), s.TextColor(ct.BodyInk))
		switch status {
		case "completed":
			iconName = icons.CheckCircle
			iconColor = ct.SuccessInk
			textStyle = s.Of(ct.sansStyle(ct.UISize, s.Regular), s.TextColor(ct.MutedInk), s.Strikethrough(true))
		case "in_progress":
			iconName = icons.Circle
			iconColor = ct.StrongInk
			textStyle = s.Of(ct.sansStyle(ct.UISize, s.Semibold), s.TextColor(ct.StrongInk))
		case "failed":
			iconName = icons.AlertTriangle
			iconColor = ct.ErrorInk
			textStyle = s.Of(ct.sansStyle(ct.UISize, s.Regular), s.TextColor(ct.ErrorInk))
		case "skipped", "cancelled":
			iconName = icons.Minus
			iconColor = ct.HintInk
			textStyle = s.Of(ct.sansStyle(ct.UISize, s.Regular), s.TextColor(ct.MutedInk), s.Strikethrough(true))
		}
		align := s.Center
		iconPad := s.Padding(0)
		textFlow := s.SingleLine(true)
		if wrap {
			align = s.Start
			iconPad = s.Padding(3, 0, 0, 0)
			textFlow = s.Of()
		}
		ui.Row().Style(s.Width(s.Fill), s.MinHeight(22), s.Align(align), s.Gap(7)).Children(func() {
			ui.Box().Style(s.TextColor(iconColor), s.NoShrink(true), iconPad).Children(func() {
				icons.Render(iconName, 13)
			})
			ui.Text(st.Title).Style(textStyle, s.Grow(1), s.MinWidth(0), textFlow)
		})
	}
}

func renderTrayPlanSection(t kit.Tokens, state *SessionState, planOpen *ui.Signal[bool]) {
	ct := dockChatTokensPeek(t, state)
	co := ui.CollapsibleBase(planOpen)
	co.Trigger.Label("Plan progress").KeepFocus().Style(
		s.Width(s.Fill),
		s.MinHeight(32),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 10),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG)),
	).Children(func() {
		ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.TodoList, 15)
		})
		ui.Text(ct.Tokens.T(i18n.KeyChatTasks)).Style(ct.sansStyle(ct.UISize, s.Medium), s.TextColor(ct.StrongInk), s.NoWrap(true))
		ui.Text(func() string {
			if planOpen.Get() {
				return ""
			}
			return ActivePlanStepTitle(state.PlanSteps.Get())
		}).Style(
			ct.sansStyle(ct.CaptionSize, s.Regular),
			s.TextColor(ct.MutedInk),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
		)
		ui.Text(func() string {
			steps := state.PlanSteps.Get()
			return fmt.Sprintf("%d/%d", CountCompletedPlanSteps(steps), len(steps))
		}).Style(
			ct.tabularSansStyle(ct.CaptionSize, s.Regular),
			s.TextColor(ct.MutedInk),
			s.NoWrap(true),
			s.NoShrink(true),
		)
		ui.Box().Style(
			s.TextColor(ct.MutedInk),
			s.NoShrink(true),
			kit.ChevronMotion(),
			s.Dynamic(func() s.Attr {
				if planOpen.Get() {
					return s.Rotate(90)
				}
				return s.Rotate(0)
			}),
		).Children(func() {
			icons.Render(icons.ChevronRight, 12)
		})
	})
	co.Panel(func(panel ui.Element) {
		panel.Style(
			s.Width(s.Fill),
			s.MaxHeight(160),
			s.Overflow(s.Scroll),
			s.Padding(2, 10, 8, 10),
			s.Gap(3),
			kit.CollapseMotion(),
		)
		ui.Dynamic(func() {
			renderPlanStepsList(dockChatTokensGet(t, state), state.PlanSteps.Get(), false)
		})
	})
}

func HasQueueTray(items []QueuedMessage, _ QueuePauseState) bool {
	return len(items) > 0
}

func localizedQueuePauseText(t kit.Tokens, pause QueuePauseState) string {
	reason := strings.TrimSpace(pause.Reason)
	low := strings.ToLower(reason)
	if reason == "" || low == "paused" {
		return t.T(i18n.KeyChatQueuePaused)
	}
	switch low {
	case "stopped":
		reason = t.T(i18n.KeyChatPauseReasonStopped)
	case "failed":
		reason = t.T(i18n.KeyChatPauseReasonFailed)
	case "cleared":
		reason = t.T(i18n.KeyChatPauseReasonCleared)
	case "limit", "usage-limit", "usage_limit":
		reason = t.T(i18n.KeyChatPauseReasonLimit)
	}
	return t.T(i18n.KeyChatPaused) + reason
}

func renderTrayQueueSection(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	queueFitCollapsed ui.Reader[bool],
	queueFolded *ui.Signal[bool],
	queueUserOpen *ui.Signal[bool],
	editingID *ui.Signal[string],
	editBuf *ui.Signal[string],
) {
	ct := dockChatTokensPeek(t, state)
	collapsedMemo := ui.NewMemo(func() bool {
		return queueFolded.Get() || (queueFitCollapsed.Get() && !queueUserOpen.Get())
	})
	showList := ui.NewMemo(func() bool {
		return !collapsedMemo.Get() && len(state.Queue.Get()) > 0
	})
	queueIDs := ui.NewMemoFunc(func() []string {
		items := state.Queue.Get()
		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		return ids
	}, slices.Equal)

	ui.Column().Role(ui.RoleRegion).Label("Queued messages").Style(s.Width(s.Fill)).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.MinHeight(32),
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(0, 6, 0, 10),
		).Children(func() {
			toggle := ui.Row().Role(ui.RoleButton).Label("Toggle queued messages").KeepFocus().Style(
				s.Align(s.Center),
				s.Gap(6),
				s.Height(28),
				s.Padding(0, 4, 0, 0),
				s.Radius(ComposerInnerRadius),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(ct.HoverBG)),
			)
			toggle.OnClick(func() {
				wasCollapsed := queueFolded.Peek() || (queueFitCollapsed.Peek() && !queueUserOpen.Peek())
				if wasCollapsed {
					queueFolded.Set(false)
					if queueFitCollapsed.Peek() {
						queueUserOpen.Set(true)
					}
				} else {
					queueFolded.Set(true)
					queueUserOpen.Set(false)
				}
			})
			toggle.Children(func() {
				ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
					ui.Show(collapsedMemo, func() {
						icons.Render(icons.ChevronRight, 12)
					}, func() {
						icons.Render(icons.ChevronDown, 12)
					})
				})
				ui.Text(func() string {
					items := state.Queue.Get()
					if len(items) > 1 {
						return ct.Tokens.Tf(i18n.KeyChatDQueued, len(items))
					}
					return ct.Tokens.T(i18n.KeyChatQueued)
				}).Style(
					ct.tabularSansStyle(ct.UISize, s.Medium),
					s.TextColor(ct.StrongInk),
					s.NoWrap(true),
				)
			})
			ui.Dynamic(func() {
				pause := state.QueuePause.Get()
				if !pause.Paused {
					return
				}
				dynCT := dockChatTokensGet(t, state)
				ui.Text(localizedQueuePauseText(dynCT.Tokens, pause)).Style(
					dynCT.sansStyle(dynCT.CaptionSize, s.Medium),
					s.TextColor(dynCT.WarnInk),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
			})
			ui.Spacer()
			ui.Dynamic(func() {
				items := state.Queue.Get()
				pause := state.QueuePause.Get()
				dynCT := dockChatTokensGet(t, state)
				if pause.Paused {
					dockGhostAction(dynCT, dynCT.Tokens.T(i18n.KeyChatResume2), "Resume queue", func() {
						if actions != nil {
							actions.ResumeQueue()
						}
						state.QueuePause.Set(QueuePauseState{})
					})
				}
				if len(items) > 1 {
					dockGhostAction(dynCT, dynCT.Tokens.T(i18n.KeyChatSendAll), "Send all queued messages", func() {
						if actions != nil {
							actions.SendAllQueued()
						}
					})
				}
				if len(items) > 0 {
					dockGhostAction(dynCT, dynCT.Tokens.T(i18n.KeyChatClearAll), "Clear all queued", func() {
						prev := slices.Clone(state.Queue.Peek())
						if actions != nil {
							for _, it := range prev {
								actions.RemoveQueued(it.ID)
							}
						}
						state.Queue.Set(nil)
					})
				}
			})
		})

		ui.Show(showList, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(160),
				s.Overflow(s.Scroll),
				s.Padding(0, 6, 4, 6),
				s.Gap(1),
			).Children(func() {
				ui.For(queueIDs, func(id string) string { return id }, func(itemID string) {
					isEditing := ui.NewMemo(func() bool {
						return editingID.Get() == itemID
					})
					ui.Show(isEditing, func() {
						ui.Column().Style(s.Width(s.Fill), s.Padding(4), s.Gap(4)).Children(func() {
							ta := ui.TextArea(editBuf).Lines(1, 4)
							ta.Label("Edit queued message").FocusRing(false).Style(
								ct.sansStyle(ct.UISize, s.Regular),
								s.Width(s.Fill),
								s.MinHeight(0),
								s.Padding(4, 6),
								s.Background(ct.ComposerBG),
								s.TextColor(ct.StrongInk),
								s.BorderWidth(ct.BorderWidth),
								s.BorderColor(ct.HairlineDefault),
								s.Radius(ComposerInnerRadius),
							)
							ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(4)).Children(func() {
								dockCompactButton(ct, ct.Tokens.T(i18n.KeyCommonCancel), "Cancel queued edit", false, func() {
									editingID.Set("")
									editBuf.Set("")
								})
								dockCompactButton(ct, ct.Tokens.T(i18n.KeyCommonSave), "Save queued edit", true, func() {
									txt := editBuf.Peek()
									editingID.Set("")
									if actions != nil {
										actions.EditQueued(itemID, txt)
									}
									updateQueuedItem(state, itemID, txt)
								})
							})
						})
					}, func() {
						renderQueuedMessageRow(t, state, actions, itemID, editingID, editBuf)
					})
				})
			})
		})
	})
}

func renderQueuedMessageRow(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	itemID string,
	editingID *ui.Signal[string],
	editBuf *ui.Signal[string],
) {
	ct := dockChatTokensPeek(t, state)
	hovered := ui.NewSignal(false)
	type queueRowPos struct {
		text  string
		idx   int
		total int
	}
	posMemo := ui.NewMemo(func() queueRowPos {
		items := state.Queue.Get()
		for i, it := range items {
			if it.ID == itemID {
				return queueRowPos{text: it.Text, idx: i, total: len(items)}
			}
		}
		return queueRowPos{idx: -1, total: len(items)}
	})
	canMoveUp := ui.NewMemo(func() bool { return posMemo.Get().idx > 0 })
	canMoveDown := ui.NewMemo(func() bool {
		p := posMemo.Get()
		return p.idx >= 0 && p.idx+1 < p.total
	})

	row := ui.Row().Style(
		s.Width(s.Fill),
		s.MinHeight(30),
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(3, 6),
		s.Radius(ChatRadiusSM),
		s.Background(s.Transparent),
		s.Hover(s.Background(ct.HoverBG)),
	)
	row.OnHover(func(in bool) { hovered.Set(in) })
	row.Children(func() {
		ui.Text(func() string { return posMemo.Get().text }).Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.BodyInk),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
		)
		hoverOpacity := s.Opacity(func() float32 {
			if hovered.Get() {
				return 1
			}
			return 0
		})
		ui.Row().IgnoreInput(func() bool { return !hovered.Get() }).Style(
			s.Align(s.Center),
			s.Gap(2),
			s.NoShrink(true),
			hoverOpacity,
			kit.HoverOpacityMotion(),
		).Children(func() {
			ui.Show(canMoveUp, func() {
				dockIconButton(ct, icons.ChevronUp, 13, 24, ChatRadiusSM, "Move queued up "+itemID, ct.Tokens.T(i18n.KeyChatMoveUp), func() {
					if actions != nil {
						actions.MoveQueued(itemID, -1)
					}
					moveQueuedItem(state, itemID, -1)
				})
			})
			ui.Show(canMoveDown, func() {
				dockIconButton(ct, icons.ChevronDown, 13, 24, ChatRadiusSM, "Move queued down "+itemID, ct.Tokens.T(i18n.KeyChatMoveDown), func() {
					if actions != nil {
						actions.MoveQueued(itemID, 1)
					}
					moveQueuedItem(state, itemID, 1)
				})
			})
			dockIconButton(ct, icons.Pencil, 13, 24, ChatRadiusSM, "Edit queued "+itemID, ct.Tokens.T(i18n.KeyCommonEdit), func() {
				editBuf.Set(posMemo.Peek().text)
				editingID.Set(itemID)
			})
			dockIconButton(ct, icons.Trash, 13, 24, ChatRadiusSM, "Remove queued "+itemID, ct.Tokens.T(i18n.KeyCommonDelete), func() {
				if actions != nil {
					actions.RemoveQueued(itemID)
				}
				removeQueuedItem(state, itemID)
			})
		})
		ui.Dynamic(func() {
			dynCT := dockChatTokensGet(t, state)
			busy := state.Busy.Get()
			actionA11y := "Send"
			actionText := dynCT.Tokens.T(i18n.KeyToolbeltSend)
			if busy {
				actionA11y = "Steer"
				actionText = dynCT.Tokens.T(i18n.KeyChatSteer)
			}
			dockCompactButton(dynCT, actionText, actionA11y+" queued "+itemID, false, func() {
				if actions != nil {
					actions.SteerQueued(itemID)
				}
			})
		})
	})
}

func updateQueuedItem(state *SessionState, id, text string) {
	items := slices.Clone(state.Queue.Peek())
	for i := range items {
		if items[i].ID == id {
			items[i].Text = text
		}
	}
	state.Queue.Set(items)
}

func moveQueuedItem(state *SessionState, id string, delta int) {
	items := slices.Clone(state.Queue.Peek())
	for i := range items {
		if items[i].ID == id {
			j := i + delta
			if j >= 0 && j < len(items) {
				items[i], items[j] = items[j], items[i]
			}
			break
		}
	}
	state.Queue.Set(items)
}

func removeQueuedItem(state *SessionState, id string) {
	next := slices.DeleteFunc(slices.Clone(state.Queue.Peek()), func(it QueuedMessage) bool {
		return it.ID == id
	})
	state.Queue.Set(next)
}

func newSendPayload(state *SessionState, text string, mode DeliveryMode) SendPayload {
	return SendPayload{
		Text:           text,
		Mode:           mode,
		PermissionMode: state.PermissionMode.Peek(),
		ModelID:        state.ModelID.Peek(),
		Effort:         state.Effort.Peek(),
		FastMode:       state.FastMode.Peek(),
		PlanMode:       state.PlanMode.Peek(),
	}
}

func renderComposerCard(
	t kit.Tokens,
	c *ui.Context,
	state *SessionState,
	actions ChatActions,
	fitSig ui.Reader[DockFitResult],
) {
	ct := dockChatTokensPeek(t, state)
	placeholder := t.T(i18n.KeyChatAskAnythingToMentionFiles)

	composerBox := ui.Column().Role(ui.RoleGroup).Label("Chat composer").Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Padding(6),
		s.Gap(2),
		s.Background(ct.ComposerBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineComposer),
		ct.composerShadowAttr(),
		s.Position(s.Relative),
		s.ZIndex(2),
		s.Dynamic(func() s.Attr {
			u := state.UsageLimit.Get()
			if u.Active || u.Interrupted {
				return s.Radius(0, 0, ComposerRadius, ComposerRadius)
			}
			return s.Radius(ComposerRadius)
		}),
	)

	var ta *ui.TextAreaElement
	var modelPickerKeyFn func(ui.Key, ui.Modifiers) bool
	submitDraft := func(mode DeliveryMode) {
		txt := strings.TrimSpace(state.Draft.String())
		atts := slices.Clone(state.Attachments.Peek())
		if txt == "" && len(atts) == 0 {
			return
		}
		if actions == nil {
			return
		}
		if mode == "" {
			mode = resolveDeliveryMode(state.Busy.Peek(), state.QueueFollowUps.Peek(), false)
		}
		state.History.Push(txt)
		payload := newSendPayload(state, txt, mode)
		payload.Reply = state.ReplyTarget.Peek()
		payload.Quote = state.SelectionQuote.Peek()
		payload.Attachments = atts
		state.ClosePopovers()
		state.Draft.Set("")
		state.ClearAttachments()
		state.ReplyTarget.Set(nil)
		state.SelectionQuote.Set(nil)
		state.Picker.ClearDismissed()
		state.Picker.Close()
		actions.Send(payload)
	}

	composerBox.Children(func() {
		renderReplyStrip(t, state)
		renderSelectionQuoteChip(t, state)
		renderAttachmentBar(t, state)

		ta = ui.TextAreaBuffer(state.Draft).
			Lines(1, 12).
			Placeholder(placeholder)
		ta.Label("Message input").FocusRing(false)
		ta.TextRanges(func() []ui.TextRange {
			_ = state.Draft.Edits()
			return ComputeComposerPillRanges(state.Draft.String(), t)
		})
		ta.OnPaste(func(pasted string) bool {
			return HandleComposerPaste(c, state, actions, pasted)
		})
		recallingHistory := false
		var recalledVersion uint64
		watchMounted := false
		syncPickerNow := func() {
			if ta == nil {
				return
			}
			txt := state.Draft.String()
			a, b := ta.TextSelection()
			caret := max(a, b)
			var provider func(PickerMode, string) []PickerItem
			if actions != nil {
				provider = actions.QueryPicker
			}
			SyncPickerFromText(state.Picker, txt, caret, provider)
		}
		isCaretNavKey := func(key ui.Key) bool {
			switch key {
			case ui.KeyLeft, ui.KeyRight, ui.KeyHome, ui.KeyEnd, ui.KeyUp, ui.KeyDown, ui.KeyPageUp, ui.KeyPageDown:
				return true
			default:
				return false
			}
		}
		ta.OnTextKey(func(k ui.TextKey) bool {
			if state.ModelPickerOpen != nil && state.ModelPickerOpen.Peek() {
				if modelPickerKeyFn != nil && modelPickerKeyFn(k.Key, k.Mods) {
					return true
				}
				if k.Mods == 0 {
					switch k.Key {
					case ui.KeyEscape:
						state.ModelPickerOpen.Set(false)
						return true
					case ui.KeyEnter, ui.KeyUp, ui.KeyDown:
						return true
					}
				}
			}
			if k.Mods == 0 && k.Key == ui.KeyEscape && (state.Picker == nil || !state.Picker.Open.Peek()) {
				if state.ClosePopovers() {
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
				if state.Busy.Peek() && actions != nil {
					actions.Stop()
					return true
				}
			}
			a, b := ta.TextSelection()
			lo, hi := min(a, b), max(a, b)
			history := state.History
			if len(state.Attachments.Peek()) > 0 && (history == nil || !history.Browsing()) {
				history = nil
			}
			res := HandleComposerKey(
				k.Key,
				k.Mods,
				k.Text(),
				hi,
				state.Busy.Peek(),
				state.QueueFollowUps.Peek(),
				history,
				state.Picker,
			)
			switch res.Action {
			case ComposerKeyHandled:
				return true
			case ComposerKeyInsertNewline:
				ta.ReplaceText(lo, hi, "\n")
				return true
			case ComposerKeySubmit:
				submitDraft(res.DeliveryMode)
				return true
			case ComposerKeyHistoryRecall:
				recallingHistory = true
				k.SetText(res.RecalledText)
				recalledVersion = state.Draft.Version()
				recallingHistory = false
				n := utf8.RuneCountInString(res.RecalledText)
				ta.SetTextSelection(n, n)
				return true
			case ComposerKeyPickerAccept:
				if res.ReplaceEnd < res.ReplaceStart {
					state.Picker.Close()
					return true
				}
				insertPickerItem(ta, k.Text(), res.ReplaceStart, res.ReplaceEnd, res.AcceptedItem)
				return true
			default:
				if state.Picker != nil && state.Picker.Open.Peek() && isCaretNavKey(k.Key) {
					if c != nil {
						c.Post(syncPickerNow)
					} else if cur := ui.Current(); cur != nil {
						cur.Post(syncPickerNow)
					}
				}
				return false
			}
		})
		ta.Style(
			s.Width(s.Fill),
			s.MinHeight(44),
			s.Padding(6, 8, 4, 8),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.LineHeight(1.45),
			s.TextColor(ct.StrongInk),
			s.Dynamic(func() s.Attr {
				dynCT := dockChatTokensGet(t, state)
				return dynCT.sansStyle(dynCT.BodySize, s.Regular)
			}),
		)

		ui.Watch(func() int {
			maxLines := fitSig.Get().ComposerMaxLines
			if maxLines <= 0 {
				return 8
			}
			return maxLines
		}, func(maxLines, _ int) {
			ta.Lines(1, maxLines)
		})

		ui.Watch(func() uint64 {
			return state.Draft.Edits()
		}, func(cur, _ uint64) {
			if !watchMounted {
				watchMounted = true
			} else if !recallingHistory && cur != recalledVersion && state.History != nil {
				state.History.ResetCursor()
			}
			syncPickerNow()
		})

		renderComposerToolbar(t, c, state, actions, submitDraft, &modelPickerKeyFn)
	})

	RenderPickerOverlay(t, composerBox, state.Picker, state.FontScale, func(item PickerItem) {
		if ta == nil {
			return
		}
		txt := state.Draft.String()
		expectedMode := state.Picker.Mode.Peek()
		expectedStart := state.Picker.TriggerStart.Peek()
		a, b := ta.TextSelection()
		end := max(a, b)
		mode, trigStart, _, ok := DetectPickerTrigger(txt, end)
		if !ok || (expectedMode != PickerNone && mode != expectedMode) || trigStart != expectedStart || end <= trigStart {
			return
		}
		insertPickerItem(ta, txt, trigStart, end, item)
	})
}

func insertPickerItem(ta *ui.TextAreaElement, text string, start, end int, item PickerItem) {
	ins := item.InsertText
	if ins == "" {
		ins = item.Label
	}
	if strings.HasPrefix(ins, "@") && !strings.HasPrefix(ins, `@"`) && strings.ContainsAny(ins, " \t") {
		ins = formatAtInsertText(ins)
	}
	lead := ""
	if strings.HasPrefix(ins, "@") && start > 0 {
		runes := []rune(text)
		if start <= len(runes) && !unicode.IsSpace(runes[start-1]) {
			lead = " "
		}
	}
	ta.ReplaceText(start, end, lead+ins+" ")
}

func renderReplyStrip(t kit.Tokens, state *SessionState) {
	ui.Dynamic(func() {
		target := state.ReplyTarget.Get()
		if target == nil {
			return
		}
		ct := dockChatTokensGet(t, state)
		available := !target.Linked || state.HasRow(target.MessageID)
		who := target.AgentLabel
		if target.Author == RoleUser {
			who = t.T(i18n.KeyChatYourMessage)
		} else if who == "" {
			who = t.T(i18n.KeyCommonAgent)
		}
		snippet := firstSnippetLines(target.Excerpt, 1)

		ui.Row().Role(ui.RoleGroup).Label("Replying to "+who).Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, 4, 4, 8),
			s.Radius(ChatRadiusMD),
			s.Background(ct.SubtleFill),
		).Children(func() {
			ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Reply, 14)
			})
			ui.Spans([]ui.Span{
				{
					Text:  t.T(i18n.KeyChatReplyingTo),
					Style: s.Of(ct.sansStyle(ct.CaptionSize, s.Regular), s.TextColor(ct.MutedInk)),
				},
				{
					Text:  who,
					Style: s.Of(ct.sansStyle(ct.CaptionSize, s.Medium), s.TextColor(ct.StrongInk)),
				},
			}).Style(s.NoWrap(true), s.NoShrink(true))
			excerptText := snippet
			if !available {
				excerptText = t.T(i18n.KeyChatMessageUnavailable)
				if snippet != "" {
					excerptText += " \u2014 " + snippet
				}
			}
			ui.Text(excerptText).Style(
				ct.sansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			if available && target.Linked {
				dockIconButton(ct, icons.ArrowUpRight, 12, 24, ChatRadiusSM, "Jump to replied message", t.T(i18n.KeyChatJumpToMessage), func() {
					state.RevealRow(target.MessageID)
				})
			}
			dockIconButton(ct, icons.Close, 12, 24, ChatRadiusSM, "Cancel reply", t.T(i18n.KeyChatCancelReply), func() {
				state.ClearReplyTarget()
			})
		})
	})
}

func renderSelectionQuoteChip(t kit.Tokens, state *SessionState) {
	ui.Dynamic(func() {
		q := state.SelectionQuote.Get()
		if q == nil {
			return
		}
		ct := dockChatTokensGet(t, state)
		loc := q.SourcePath
		if q.LineStart > 0 {
			if q.LineEnd > q.LineStart {
				loc = fmt.Sprintf("%s:L%d-L%d", loc, q.LineStart, q.LineEnd)
			} else {
				loc = fmt.Sprintf("%s:L%d", loc, q.LineStart)
			}
		}
		ui.Row().Role(ui.RoleGroup).Label("Selection quote").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, 4, 4, 8),
			s.Radius(ChatRadiusMD),
			s.Background(ct.SubtleFill),
		).Children(func() {
			ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Reply, 14)
			})
			ui.Text(loc).Style(
				ct.sansStyle(ct.CaptionSize, s.Medium),
				s.TextColor(ct.StrongInk),
				s.NoWrap(true),
				s.NoShrink(true),
			)
			ui.Text(firstSnippetLines(q.Text, 1)).Style(
				ct.monoStyle(ct.CaptionSize),
				s.TextColor(ct.MutedInk),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			dockIconButton(ct, icons.Close, 12, 24, ChatRadiusSM, "Remove quote", t.T(i18n.KeyChatRemoveQuote), func() {
				state.ClearSelectionQuote()
			})
		})
	})
}

func renderAttachmentBar(t kit.Tokens, state *SessionState) {
	ui.Dynamic(func() {
		atts := state.Attachments.Get()
		if len(atts) == 0 {
			return
		}
		ct := dockChatTokensGet(t, state)
		var gallery []LightboxImage
		galleryIdx := make(map[string]int, len(atts))
		for _, a := range atts {
			if isImageAttachment(a) {
				galleryIdx[a.ID] = len(gallery)
				gallery = append(gallery, LightboxImage{
					AttachmentID: a.ID,
					Title:        a.Name,
					Path:         a.Path,
					Source:       a.Thumb,
					RawPNG:       a.RawPNG,
				})
			}
		}

		ui.Row().Role(ui.RoleGroup).Label("Attachments").Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(8),
			s.Padding(6, 6, 4, 6),
		).Children(func() {
			for _, a := range atts {
				att := a
				if isImageAttachment(att) {
					idx := galleryIdx[att.ID]
					renderImageAttachmentTile(ct, state, att, idx+1, gallery, idx)
					continue
				}
				renderFileAttachmentCard(ct, state, att)
			}
		})
	})
}

func renderAttachmentCloseBadge(ct chatTokens, state *SessionState, att Attachment) {
	rm := ui.Box().Role(ui.RoleButton).Label("Remove attachment "+att.ID).Tooltip(ct.Tokens.T(i18n.KeyCommonRemove)).KeepFocus().Style(
		s.Position(s.Absolute),
		s.Top(-4),
		s.Right(-4),
		s.ZIndex(3),
		s.Size(16),
		s.Radius(ChatRadiusSM),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Background(ct.PopoverBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineDefault),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.SecondaryHoverFill), s.TextColor(ct.StrongInk)),
	)
	rm.OnClick(func() {
		state.RemoveAttachment(att.ID)
	})
	rm.Children(func() {
		icons.Render(icons.Close, 10)
	})
}

func renderImageAttachmentTile(
	ct chatTokens,
	state *SessionState,
	att Attachment,
	num int,
	gallery []LightboxImage,
	galleryIndex int,
) {
	ui.Box().Style(
		s.Size(56),
		s.Position(s.Relative),
		s.NoShrink(true),
		s.Overflow(s.Visible),
	).Children(func() {
		prevBtn := ui.Box().Role(ui.RoleButton).Label("Preview "+att.Name).Tooltip(att.Name).KeepFocus().Style(
			s.Size(56),
			s.Radius(ChatRadiusMD),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineDefault),
			s.Background(ct.TrayBG),
			s.Overflow(s.Clip),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Cursor(s.CursorPointer),
			ct.focusRingAttr(),
		)
		prevBtn.OnClick(func() {
			if len(gallery) > 1 {
				state.OpenLightboxGallery(gallery, galleryIndex)
				return
			}
			state.OpenLightbox(&LightboxImage{
				AttachmentID: att.ID,
				Title:        att.Name,
				Path:         att.Path,
				Source:       att.Thumb,
				RawPNG:       att.RawPNG,
			})
		})
		prevBtn.Children(func() {
			if att.Thumb != nil {
				ui.Image(att.Thumb).Fit(ui.Cover).Style(s.Size(56))
			} else {
				ui.Box().Style(s.TextColor(ct.MutedInk)).Children(func() {
					icons.Render(icons.Image, 20)
				})
			}
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Bottom(3),
				s.Left(3),
				s.Padding(1, 5),
				s.Radius(ChatRadiusXS),
				s.Background(ct.PrimaryFill.Alpha(0.78)),
			).Children(func() {
				ui.Text(fmt.Sprintf("#%d", num)).Style(
					ct.tabularSansStyle(max(ct.MicroSize-1, 10.5), s.Semibold),
					s.TextColor(ct.PrimaryOnFill),
					s.NoWrap(true),
				)
			})
		})
		renderAttachmentCloseBadge(ct, state, att)
	})
}

func renderFileAttachmentCard(ct chatTokens, state *SessionState, att Attachment) {
	ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(att.Name)), ".")
	if ext == "" {
		ext = ct.Tokens.T(i18n.KeyChatFile)
	}
	ui.Box().Style(
		s.Width(160),
		s.Height(56),
		s.Position(s.Relative),
		s.NoShrink(true),
		s.Overflow(s.Visible),
	).Children(func() {
		ui.Row().Style(
			s.Width(160),
			s.Height(56),
			s.Radius(ChatRadiusMD),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineDefault),
			s.Background(ct.TrayBG),
			s.Padding(8, 10),
			s.Align(s.Center),
			s.Gap(8),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
				icons.RenderFileIcon(att.Name, 16)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				ui.Text(att.Name).Style(
					ct.sansStyle(ct.UISize, s.Medium),
					s.TextColor(ct.StrongInk),
					s.SingleLine(true),
				)
				ui.Text(ext).Style(
					ct.sansStyle(ct.MicroSize, s.Regular),
					s.TextColor(ct.MutedInk),
					s.SingleLine(true),
				)
			})
		})
		renderAttachmentCloseBadge(ct, state, att)
	})
}

func agentIconName(agentID string) string {
	switch effectiveAgentID(agentID) {
	case "codex":
		return icons.ProviderCodex
	case "pi":
		return icons.ProviderPi
	case "claude":
		return icons.ProviderClaude
	case "agy":
		return icons.ProviderAntigravity
	case "opencode":
		return icons.CodeFile
	case "agui":
		return icons.Globe
	default:
		return icons.Agent
	}
}

func permissionModeIcon(mode PermissionMode) string {
	switch mode {
	case PermissionAsk:
		return icons.ShieldQuestion
	case PermissionAcceptEdits:
		return icons.FileEdit
	case PermissionAuto:
		return icons.Zap
	case PermissionFullAccess:
		return icons.ShieldAlert
	case PermissionOwn:
		return icons.ShieldCheck
	default:
		return icons.ShieldQuestion
	}
}

func effectivePermissionMode(agentID string, mode PermissionMode) PermissionMode {
	supported := SupportedPermissionModes(agentID)
	if len(supported) > 0 && !slices.Contains(supported, mode) {
		return supported[0]
	}
	return mode
}

func permissionModeTitle(t kit.Tokens, mode PermissionMode) string {
	switch mode {
	case PermissionAsk:
		return t.T(i18n.KeyChatAskBeforeRunning)
	case PermissionAcceptEdits:
		return t.T(i18n.KeyCommonAcceptEdits)
	case PermissionAuto:
		return t.T(i18n.KeyChatAutoApprove)
	case PermissionFullAccess:
		return t.T(i18n.KeyCommonFullAccess)
	case PermissionOwn:
		return t.T(i18n.KeyChatOwnWorkspace)
	default:
		return PermissionLabel(mode)
	}
}

func permissionModeDescription(t kit.Tokens, mode PermissionMode) string {
	switch mode {
	case PermissionAsk:
		return t.T(i18n.KeyChatAskBeforeEditingFilesOr)
	case PermissionAcceptEdits:
		return t.T(i18n.KeyChatAutoApproveFileEditsAsk)
	case PermissionAuto:
		return t.T(i18n.KeyChatApproveRoutineEditsAndSafe)
	case PermissionFullAccess:
		return t.T(i18n.KeyChatRunEditsAndShellCommands)
	case PermissionOwn:
		return t.T(i18n.KeyChatRestrictEditsAndCommandsTo)
	default:
		return ""
	}
}

func popoverMenuRow(ct chatTokens, iconName, a11yLabel, text string, onClick func()) {
	row := ui.Row().Role(ui.RoleButton).Label(a11yLabel).KeepFocus().Style(
		s.Width(s.Fill),
		s.MinHeight(32),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(6, 10),
		s.Radius(ChatRadiusSM),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG)),
	)
	row.OnClick(onClick)
	row.Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 14)
			})
		}
		ui.Text(text).Style(ct.sansStyle(ct.UISize, s.Regular), s.TextColor(ct.StrongInk))
	})
}

func modelOptionRow(
	ct chatTokens,
	a11yLabel, title, disambig string,
	selected bool,
	highlighted bool,
	onClick func(),
) {
	bg := s.Transparent
	weight := s.Regular
	if selected {
		bg = ct.ActiveBG
		weight = s.Medium
	} else if highlighted {
		bg = ct.HoverBG
	}
	attrs := []s.Attr{
		s.Width(s.Fill),
		s.Height(34),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 8),
		s.Radius(ChatRadiusSM),
		s.Background(bg),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG)),
	}
	if highlighted {
		attrs = append(attrs, s.BorderWidth(1), s.BorderColor(ct.FocusRing))
	}
	row := ui.Row().Role(ui.RoleButton).Label(a11yLabel).KeepFocus().Style(attrs...)
	row.OnClick(onClick)
	row.Children(func() {
		spans := []ui.Span{
			{
				Text:  title,
				Style: s.Of(ct.sansStyle(ct.UISize, weight), s.TextColor(ct.StrongInk)),
			},
		}
		if disambig != "" && disambig != title {
			spans = append(spans, ui.Span{
				Text:  "  " + disambig,
				Style: s.Of(ct.monoStyle(ct.MicroSize), s.TextColor(ct.MutedInk)),
			})
		}
		ui.Spans(spans).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		if selected {
			ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Check, 14)
			})
		}
	})
}

func formatChatEffortLabel(t kit.Tokens, ef string) string {
	switch strings.ToLower(strings.TrimSpace(ef)) {
	case "none":
		return t.T(i18n.KeyChatEffortNone)
	case "off":
		return t.T(i18n.KeyChatEffortOff)
	case "minimal":
		return t.T(i18n.KeyChatEffortMinimal)
	case "low":
		return t.T(i18n.KeyCommonLow)
	case "medium":
		return t.T(i18n.KeyCommonMedium)
	case "high":
		return t.T(i18n.KeyCommonHigh)
	case "xhigh":
		return t.T(i18n.KeyCommonXhigh)
	case "max":
		return t.T(i18n.KeyCommonMax)
	case "ultra", "ultracode":
		return t.T(i18n.KeyChatEffortUltra)
	case "persistent":
		return t.T(i18n.KeyChatEffortPersistent)
	default:
		return ef
	}
}

func effectiveAgentID(raw string) string {
	if clean := CanonicalAgentID(raw); clean != "" {
		return clean
	}
	return "codex"
}

func modelsEnvStale(state *SessionState) bool {
	if state == nil || state.EnvID == nil || state.ModelsEnvID == nil {
		return false
	}
	wantEnv := strings.TrimSpace(state.EnvID.Peek())
	if wantEnv == "" {
		return false
	}
	return strings.TrimSpace(state.ModelsEnvID.Peek()) != wantEnv
}

func openModelPicker(state *SessionState, actions ChatActions) {
	state.ClosePopovers()
	if state.ModelPickerOpen != nil {
		state.ModelPickerOpen.Set(true)
	}
	if actions == nil {
		return
	}
	curAgent := effectiveAgentID(state.AgentID.Peek())
	modelsAgent := CanonicalAgentID(state.ModelsAgent.Peek())
	if (curAgent != "" && modelsAgent != curAgent) || modelsEnvStale(state) || (len(state.Models.Peek()) == 0 && !state.ModelsLoading.Peek()) {
		actions.RefreshModels(curAgent, false)
	}
}

func renderModeExitChip(
	ct chatTokens,
	iconName, text, label, tooltip string,
	onExit func(),
) {
	hovered := ui.NewSignal(false)
	chip := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).KeepFocus().Style(
		s.Height(24),
		s.Padding(0, 8),
		s.Gap(5),
		s.Radius(ComposerInnerRadius),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Background(ct.SecondaryFill),
		s.TextColor(ct.StrongInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.SecondaryHoverFill)),
		s.Pressed(s.Scale(0.97)),
		kit.ButtonPressMotion(),
		ct.focusRingAttr(),
	)
	chip.OnHover(func(in bool) { hovered.Set(in) })
	chip.OnClick(onExit)
	chip.Children(func() {
		ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			ui.Dynamic(func() {
				if hovered.Get() {
					icons.Render(icons.Close, 12)
					return
				}
				icons.Render(iconName, 12)
			})
		})
		ui.Text(text).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.TextColor(ct.StrongInk), s.NoWrap(true))
	})
}

func renderComposerToolbar(
	t kit.Tokens,
	c *ui.Context,
	state *SessionState,
	actions ChatActions,
	submitDraft func(DeliveryMode),
	modelPickerKeyFn *func(ui.Key, ui.Modifiers) bool,
) {
	ct := dockChatTokensPeek(t, state)
	permOpen := state.PermPickerOpen
	if permOpen == nil {
		permOpen = ui.NewSignal(false)
	}
	modelFilter := ui.NewSignal("")
	modelOpen := state.ModelPickerOpen
	if modelOpen == nil {
		modelOpen = ui.NewSignal(false)
	}
	overflowOpen := ui.NewSignal(false)

	toolbarRow := ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Padding(2, 2, 0, 2),
		s.Gap(4),
	)
	toolbarSize := toolbarRow.Size()
	isCompact := ui.NewMemo(func() bool {
		w := toolbarSize.Get().Width
		return w > 0 && w < 310
	})

	toolbarRow.Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
			if actions != nil {
				dockIconButton(ct, icons.Paperclip, 16, 32, ComposerInnerRadius, "Attach files", t.T(i18n.KeyChatAttachFiles), func() {
					state.ClosePopovers()
					actions.PickAttachments()
				})
			}

			permBtn := ui.Box().Role(ui.RoleButton).Label("Permission mode picker").KeepFocus().Style(
				s.Size(32),
				s.Radius(ComposerInnerRadius),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Background(s.Transparent),
				s.TextColor(ct.MutedInk),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
				s.Pressed(s.Scale(0.95)),
				kit.ButtonPressMotion(),
				ct.focusRingAttr(),
			)
			permBtn.Tooltip(func() string {
				mode := effectivePermissionMode(state.AgentID.Get(), state.PermissionMode.Get())
				return t.Tf(i18n.KeyChatPermissionTooltip, permissionModeTitle(t, mode))
			})
			permBtn.OnClick(func() {
				wasOpen := permOpen.Peek()
				state.ClosePopovers()
				permOpen.Set(!wasOpen)
			})
			permBtn.Children(func() {
				ui.Dynamic(func() {
					mode := effectivePermissionMode(state.AgentID.Get(), state.PermissionMode.Get())
					icons.Render(permissionModeIcon(mode), 16)
				})
			})
			ui.PopoverBase(permBtn, permOpen, func(panel ui.Element) {
				renderPermissionPopover(t, panel, state, actions, permOpen)
			}, ui.Placement{Side: ui.SideTop, Align: s.Start, Offset: 6})

			exitPlan := func() {
				if chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnSetPlanMode != nil }) {
					actions.SetPlanMode(false)
					return
				}
				state.PlanMode.Set(false)
			}
			clearGoal := func() { clearThreadGoal(state, actions) }

			ui.Dynamic(func() {
				planOn := state.PlanMode.Get()
				goalOn := strings.TrimSpace(state.ThreadGoal.Get()) != ""
				if !planOn && !goalOn {
					return
				}
				dynCT := dockChatTokensGet(t, state)
				if isCompact.Get() {
					moreBtn := dockIconButton(
						dynCT, icons.MoreHorizontal, 14, 26, ComposerInnerRadius,
						"Active modes", t.T(i18n.KeyChatActiveModes), func() {
							overflowOpen.Set(!overflowOpen.Peek())
						},
					)
					ui.PopoverBase(moreBtn, overflowOpen, func(panel ui.Element) {
						panel.KeepFocus().Style(
							append(dynCT.popoverCardMotionStyle(180, 220, ui.SideTop, s.Start), s.Padding(4), s.Gap(2))...,
						)
						if planOn {
							popoverMenuRow(dynCT, icons.Close, "Toggle plan mode", t.T(i18n.KeyChatExitPlanMode), func() {
								overflowOpen.Set(false)
								exitPlan()
							})
						}
						if goalOn {
							popoverMenuRow(dynCT, icons.Close, "Clear thread goal chip", t.T(i18n.KeyChatClearGoal), func() {
								overflowOpen.Set(false)
								clearGoal()
							})
						}
					}, ui.Placement{Side: ui.SideTop, Align: s.Start, Offset: 6})
					return
				}
				if planOn {
					renderModeExitChip(dynCT, icons.ListChecks, t.T(i18n.KeyChatPlan), "Toggle plan mode", t.T(i18n.KeyChatExitPlanMode2), exitPlan)
				}
				if goalOn {
					renderModeExitChip(dynCT, icons.Info, t.T(i18n.KeyChatGoal), "Clear thread goal chip", t.T(i18n.KeyChatClearThreadGoal), clearGoal)
				}
			})
		})

		ui.Spacer()

		ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Shrink(1), s.MinWidth(0)).Children(func() {
			activeModelChoice := func() (ModelChoice, bool) {
				activeModelID := strings.TrimSpace(state.ModelID.Get())
				models := state.Models.Get()
				if activeModelID == "" || len(models) == 0 {
					return ModelChoice{}, false
				}
				for _, mc := range models {
					if mc.ModelID == activeModelID {
						return mc, true
					}
				}
				return ModelChoice{}, false
			}
			activeSupportsFast := func() bool {
				mc, ok := activeModelChoice()
				return !ok || mc.SupportsFast
			}
			activeEffort := func() string {
				eff := strings.TrimSpace(state.Effort.Get())
				if eff == "" {
					return ""
				}
				mc, ok := activeModelChoice()
				if !ok {
					return eff
				}
				if len(mc.Efforts) == 0 {
					return ""
				}
				return resolveActiveEffort(mc.Efforts, eff, mc.DefaultEffort)
			}
			activeProvider := func(modelLbl string) string {
				prov, _, ok := strings.Cut(strings.TrimSpace(state.ModelID.Get()), "/")
				prov = strings.TrimSpace(prov)
				if !ok || prov == "" || strings.HasPrefix(modelLbl, prov+"/") {
					return ""
				}
				return prov
			}
			modelBtn := ui.Row().Role(ui.RoleButton).Label("Model selector").KeepFocus().
				Tooltip(func() string {
					curAgent := effectiveAgentID(state.AgentID.Get())
					modelLbl := strings.TrimSpace(state.ModelLabel.Get())
					if modelLbl == "" || strings.EqualFold(modelLbl, "Default") {
						modelLbl = t.T(i18n.KeyCommonDefault)
					}
					parts := []string{AgentDisplayName(curAgent), modelLbl}
					if prov := activeProvider(modelLbl); prov != "" {
						parts = append(parts, prov)
					}
					if eff := activeEffort(); eff != "" {
						parts = append(parts, formatChatEffortLabel(t, eff))
					}
					if state.FastMode.Get() && activeSupportsFast() {
						parts = append(parts, t.T(i18n.KeyChatFast))
					}
					return strings.Join(parts, " \u00b7 ")
				}).Style(
				s.Align(s.Center),
				s.Height(30),
				s.Gap(5),
				s.Padding(0, 8),
				s.Radius(ComposerInnerRadius),
				s.Background(s.Transparent),
				s.TextColor(ct.MutedInk),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
				s.Pressed(s.Scale(0.97)),
				kit.ButtonPressMotion(),
				ct.focusRingAttr(),
				s.Shrink(1),
				s.MinWidth(44),
				s.MaxWidth(360),
			)
			modelBtn.OnClick(func() {
				if modelOpen.Peek() {
					modelOpen.Set(false)
					return
				}
				openModelPicker(state, actions)
			})
			modelBtn.Children(func() {
				ui.Dynamic(func() {
					dynCT := dockChatTokensGet(t, state)
					iconSize := min(max(dynCT.UISize, 13), 18)
					iconMargin := s.Margin(1, 0, 0, 0)
					if runtime.GOOS == "linux" {
						iconMargin = s.Margin(0, 0, 2, 0)
					}
					ui.Box().Style(
						s.Size(iconSize),
						s.Align(s.Center),
						s.Justify(s.Center),
						iconMargin,
						s.TextColor(dynCT.MutedInk),
						s.NoShrink(true),
					).Children(func() {
						icons.Render(agentIconName(effectiveAgentID(state.AgentID.Get())), iconSize)
					})
				})
				ui.Spans(func() []ui.Span {
					dynCT := dockChatTokensGet(t, state)
					modelLbl := strings.TrimSpace(state.ModelLabel.Get())
					if modelLbl == "" || strings.EqualFold(modelLbl, "Default") {
						modelLbl = AgentDisplayName(state.AgentID.Get())
					}
					spans := []ui.Span{
						{
							Text:  modelLbl,
							Style: s.Of(dynCT.sansStyle(dynCT.UISize, s.Regular), s.TextColor(dynCT.StrongInk)),
						},
					}
					if !isCompact.Get() {
						var tail []string
						if prov := activeProvider(modelLbl); prov != "" {
							tail = append(tail, prov)
						}
						if eff := activeEffort(); eff != "" {
							tail = append(tail, formatChatEffortLabel(t, eff))
						}
						if state.FastMode.Get() && activeSupportsFast() {
							tail = append(tail, t.T(i18n.KeyChatFast))
						}
						if len(tail) > 0 {
							spans = append(spans, ui.Span{
								Text:  " \u00b7 " + strings.Join(tail, " \u00b7 "),
								Style: s.Of(dynCT.sansStyle(dynCT.UISize, s.Regular), s.TextColor(dynCT.MutedInk)),
							})
						}
					}
					return spans
				}).Style(
					s.Dynamic(func() s.Attr {
						dynCT := dockChatTokensGet(t, state)
						return dynCT.sansStyle(dynCT.UISize, s.Regular)
					}),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
				chevronMargin := s.Margin(1.5, 0, 0, 0)
				if runtime.GOOS == "linux" {
					chevronMargin = s.Margin(0, 0, 1, 0)
				}
				ui.Box().Style(
					s.Size(13),
					s.Align(s.Center),
					s.Justify(s.Center),
					chevronMargin,
					s.TextColor(ct.MutedInk),
					s.NoShrink(true),
				).Children(func() {
					icons.Render(icons.ChevronDown, 13)
				})
			})
			ui.PopoverBase(modelBtn, modelOpen, func(panel ui.Element) {
				renderModelPickerPopover(t, panel, state, actions, modelOpen, modelFilter, modelPickerKeyFn)
			}, ui.Placement{Side: ui.SideTop, Align: s.End, Offset: 6})

			renderContextUsageRing(t, c, state, isCompact)
			renderPrimaryComposerAction(t, state, actions, submitDraft)
		})
	})
}

func renderPrimaryComposerAction(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	submitDraft func(DeliveryMode),
) {
	hasDraft := ui.NewMemo(func() bool {
		_ = state.Draft.Edits()
		return strings.TrimSpace(state.Draft.String()) != "" || len(state.Attachments.Get()) > 0
	})
	isStop := ui.NewMemo(func() bool {
		return state.Busy.Get() && !hasDraft.Get()
	})

	btn := ui.Box().Role(ui.RoleButton).
		Label(func() string {
			if isStop.Get() {
				return "Stop generation"
			}
			return "Send message"
		}).
		Tooltip(func() string {
			if isStop.Get() {
				return t.T(i18n.KeyChatStopAction)
			}
			if state.Busy.Get() && hasDraft.Get() {
				if state.QueueFollowUps.Get() {
					return t.T(i18n.KeyChatQueueMessageEnter)
				}
				return t.T(i18n.KeyChatSendOrSteer)
			}
			return t.T(i18n.KeyChatSendEnter)
		}).
		AccessDisabled(func() bool { return !isStop.Get() && !hasDraft.Get() }).
		KeepFocus().
		Style(
			s.Size(32),
			s.Radius(ComposerInnerRadius),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Justify(s.Center),
			kit.ButtonPressMotion(),
			s.Dynamic(func() s.Attr {
				ct := dockChatTokensGet(t, state)
				if isStop.Get() {
					return s.Of(
						s.Background(ct.SecondaryFill),
						s.TextColor(ct.StrongInk),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.SecondaryHoverFill)),
						s.Pressed(s.Scale(0.95)),
						ct.focusRingAttr(),
					)
				}
				if hasDraft.Get() {
					return s.Of(
						s.Background(ct.PrimaryFill),
						s.TextColor(ct.PrimaryOnFill),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.PrimaryHoverFill)),
						s.Pressed(s.Scale(0.95)),
						ct.focusRingAttr(),
					)
				}
				return s.Of(
					s.Background(ct.DisabledFill),
					s.TextColor(ct.MutedInk),
					s.Cursor(s.CursorDefault),
					ct.focusRingAttr(),
				)
			}),
		)
	btn.OnClick(func() {
		if isStop.Peek() {
			if actions != nil {
				actions.Stop()
			}
			return
		}
		if !hasDraft.Peek() {
			return
		}
		if state.Busy.Peek() {
			submitDraft("")
			return
		}
		submitDraft(DeliverySend)
	})
	btn.Children(func() {
		ui.Show(isStop, func() {
			ui.Box().Style(
				s.Size(12),
				s.Radius(2),
				s.Dynamic(func() s.Attr {
					ct := dockChatTokensGet(t, state)
					return s.Background(ct.StrongInk)
				}),
				kit.IconSwapMotion(),
			)
		}, func() {
			ui.Box().Style(s.Align(s.Center), s.Justify(s.Center), kit.IconSwapMotion()).Children(func() {
				icons.Render(icons.ArrowUp, 16)
			})
		})
	})
}

func renderPermissionPopover(
	t kit.Tokens,
	panel ui.Element,
	state *SessionState,
	actions ChatActions,
	permOpen *ui.Signal[bool],
) {
	ct := dockChatTokensPeek(t, state)
	panel.KeepFocus().Style(
		append(ct.popoverCardMotionStyle(288, 288, ui.SideTop, s.Start), s.Padding(6), s.Gap(2))...,
	)
	ui.Dynamic(func() {
		dynCT := dockChatTokensGet(t, state)
		curAgent := state.AgentID.Get()
		curMode := effectivePermissionMode(curAgent, state.PermissionMode.Get())
		for _, m := range SupportedPermissionModes(curAgent) {
			mode := m
			selected := mode == curMode
			isWarn := mode == PermissionFullAccess
			bg := s.Transparent
			if selected {
				bg = dynCT.ActiveBG
			}
			titleColor := dynCT.StrongInk
			iconColor := dynCT.MutedInk
			if selected {
				iconColor = dynCT.StrongInk
			}
			if isWarn {
				titleColor = dynCT.WarnInk
				iconColor = dynCT.WarnInk
			}
			row := ui.Row().Role(ui.RoleOption).Label("Permission "+string(mode)).KeepFocus().Style(
				s.Width(s.Fill),
				s.Align(s.Start),
				s.Gap(8),
				s.Padding(8, 10),
				s.Radius(ChatRadiusSM),
				s.Background(bg),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(dynCT.HoverBG)),
			)
			row.OnClick(func() {
				permOpen.Set(false)
				if chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnSetPermissionMode != nil }) {
					actions.SetPermissionMode(mode)
					return
				}
				state.PermissionMode.Set(mode)
			})
			row.Children(func() {
				dotFill := s.Transparent
				dotBorder := dynCT.HairlineStrong
				if selected {
					dotFill = dynCT.StrongInk
					dotBorder = dynCT.StrongInk
					if isWarn {
						dotFill = dynCT.WarnInk
						dotBorder = dynCT.WarnInk
					}
				}
				ui.Box().Style(
					s.Size(8),
					s.Radius(4),
					s.Margin(5, 0, 0, 0),
					s.NoShrink(true),
					s.Background(dotFill),
					s.BorderWidth(1),
					s.BorderColor(dotBorder),
				)
				ui.Box().Style(s.TextColor(iconColor), s.Margin(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
					icons.Render(permissionModeIcon(mode), 14)
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(permissionModeTitle(t, mode)).Style(
						dynCT.sansStyle(dynCT.UISize, s.Medium),
						s.TextColor(titleColor),
						s.SingleLine(true),
					)
					ui.Text(permissionModeDescription(t, mode)).Style(
						dynCT.sansStyle(dynCT.CodeSize, s.Regular),
						s.TextColor(dynCT.MutedInk),
					)
				})
			})
		}
	})
}

func renderModelPickerPopover(
	t kit.Tokens,
	panel ui.Element,
	state *SessionState,
	actions ChatActions,
	modelOpen *ui.Signal[bool],
	modelFilter *ui.Signal[string],
	modelPickerKeyFn *func(ui.Key, ui.Modifiers) bool,
) {
	ct := dockChatTokensPeek(t, state)
	browsingAgent := ui.NewSignal(effectiveAgentID(state.AgentID.Peek()))
	showAllModels := ui.NewSignal(false)
	highlightedIdx := ui.NewSignal(0)
	kbNav := ui.NewSignal(false)

	ui.Watch(modelOpen.Get, func(open, _ bool) {
		if open {
			browsingAgent.Set(effectiveAgentID(state.AgentID.Peek()))
			showAllModels.Set(false)
			if modelFilter.Peek() != "" {
				modelFilter.Set("")
			}
			highlightedIdx.Set(0)
			kbNav.Set(false)
		}
	})
	ui.Watch(state.AgentID.Get, func(ag, _ string) {
		browsingAgent.Set(effectiveAgentID(ag))
		showAllModels.Set(false)
		if modelFilter.Peek() != "" {
			modelFilter.Set("")
		}
		highlightedIdx.Set(0)
		kbNav.Set(false)
	})
	ui.Watch(modelFilter.Get, func(_, _ string) {
		if highlightedIdx.Peek() != 0 {
			highlightedIdx.Set(0)
		}
		kbNav.Set(false)
	})

	type modelOptionEntry struct {
		isDefault bool
		choice    ModelChoice
		label     string
		disambig  string
	}
	hasPreferredSubset := func(browseAgent string, choices []ModelChoice) bool {
		hasPref, hasOther := false, false
		for _, mc := range choices {
			if ag := CanonicalAgentID(mc.AgentID); ag != "" && ag != browseAgent {
				continue
			}
			if mc.Preferred {
				hasPref = true
			} else {
				hasOther = true
			}
			if hasPref && hasOther {
				return true
			}
		}
		return false
	}
	collectVisibleOptions := func(
		browseAgent, query string,
		showAll bool,
		activeID string,
		choices []ModelChoice,
	) []modelOptionEntry {
		preferredOnly := !showAll && query == "" && hasPreferredSubset(browseAgent, choices)
		includeChoice := func(mc ModelChoice) bool {
			if ag := CanonicalAgentID(mc.AgentID); ag != "" && ag != browseAgent {
				return false
			}
			if !preferredOnly {
				return true
			}
			return mc.Preferred || (activeID != "" && mc.ModelID == activeID)
		}
		labelCounts := make(map[string]int, len(choices))
		labelProviderCounts := make(map[string]int, len(choices))
		for _, mc := range choices {
			if !includeChoice(mc) {
				continue
			}
			lbl := strings.TrimSpace(mc.ModelLabel)
			if lbl == "" {
				lbl = mc.ModelID
			}
			labelCounts[lbl]++
			if prov, _, ok := strings.Cut(mc.ModelID, "/"); ok && strings.TrimSpace(prov) != "" {
				labelProviderCounts[lbl+"\x00"+strings.TrimSpace(prov)]++
			}
		}
		var out []modelOptionEntry
		if query == "" {
			out = append(out, modelOptionEntry{isDefault: true, label: t.T(i18n.KeyCommonDefault)})
		}
		for _, mc := range choices {
			if !includeChoice(mc) {
				continue
			}
			lbl := strings.TrimSpace(mc.ModelLabel)
			if lbl == "" {
				lbl = mc.ModelID
			}
			if query != "" &&
				!strings.Contains(strings.ToLower(lbl), query) &&
				!strings.Contains(strings.ToLower(mc.ModelID), query) {
				continue
			}
			disambig := ""
			if prov, _, ok := strings.Cut(mc.ModelID, "/"); ok && strings.TrimSpace(prov) != "" {
				prov = strings.TrimSpace(prov)
				if labelProviderCounts[lbl+"\x00"+prov] > 1 {
					disambig = mc.ModelID
				} else {
					disambig = prov
				}
			} else if labelCounts[lbl] > 1 {
				disambig = mc.ModelID
			}
			out = append(out, modelOptionEntry{choice: mc, label: lbl, disambig: disambig})
		}
		if query != "" || showAll {
			slices.SortStableFunc(out, func(a, b modelOptionEntry) int {
				if a.isDefault != b.isDefault {
					if a.isDefault {
						return -1
					}
					return 1
				}
				if a.choice.Preferred != b.choice.Preferred {
					if a.choice.Preferred {
						return -1
					}
					return 1
				}
				return 0
			})
		}
		return out
	}

	commitOption := func(browseAgent string, opt modelOptionEntry) {
		hasSetModel := chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnSetModel != nil })
		if opt.isDefault {
			nextFast := state.FastMode.Peek()
			if browseAgent != effectiveAgentID(state.AgentID.Peek()) {
				nextFast = false
			}
			modelFilter.Set("")
			modelOpen.Set(false)
			if hasSetModel {
				actions.SetModel(browseAgent, "", "", nextFast)
				return
			}
			state.AgentID.Set(browseAgent)
			state.AgentLabel.Set(AgentDisplayName(browseAgent))
			state.ModelID.Set("")
			state.ModelLabel.Set("Default")
			state.Effort.Set("")
			state.FastMode.Set(nextFast)
			return
		}
		choice := opt.choice
		nextAgent := browseAgent
		if clean := CanonicalAgentID(choice.AgentID); clean != "" {
			nextAgent = clean
		}
		nextEff := state.Effort.Peek()
		if len(choice.Efforts) > 0 && !slices.Contains(choice.Efforts, nextEff) {
			nextEff = choice.DefaultEffort
		} else if len(choice.Efforts) == 0 {
			nextEff = ""
		}
		nextFast := state.FastMode.Peek() && choice.SupportsFast
		modelFilter.Set("")
		modelOpen.Set(false)
		if hasSetModel {
			actions.SetModel(nextAgent, choice.ModelID, nextEff, nextFast)
			return
		}
		state.AgentID.Set(nextAgent)
		state.AgentLabel.Set(AgentDisplayName(nextAgent))
		state.ModelID.Set(choice.ModelID)
		state.ModelLabel.Set(opt.label)
		state.Effort.Set(nextEff)
		state.FastMode.Set(nextFast)
	}

	handleModelKey := func(key ui.Key, mods ui.Modifiers) bool {
		if mods != 0 {
			return false
		}
		if key == ui.KeyEscape {
			modelOpen.Set(false)
			return true
		}
		browseAgent := browsingAgent.Peek()
		query := strings.ToLower(strings.TrimSpace(modelFilter.Peek()))
		activeID := ""
		if browseAgent == effectiveAgentID(state.AgentID.Peek()) {
			activeID = strings.TrimSpace(state.ModelID.Peek())
		}
		opts := collectVisibleOptions(browseAgent, query, showAllModels.Peek(), activeID, state.Models.Peek())
		switch key {
		case ui.KeyDown:
			if len(opts) == 0 {
				return true
			}
			kbNav.Set(true)
			highlightedIdx.Set((highlightedIdx.Peek() + 1) % len(opts))
			return true
		case ui.KeyUp:
			if len(opts) == 0 {
				return true
			}
			kbNav.Set(true)
			next := highlightedIdx.Peek() - 1
			if next < 0 {
				next = len(opts) - 1
			}
			highlightedIdx.Set(next)
			return true
		case ui.KeyEnter:
			if len(opts) == 0 {
				return true
			}
			if !kbNav.Peek() && query == "" {
				modelOpen.Set(false)
				return true
			}
			idx := min(max(highlightedIdx.Peek(), 0), len(opts)-1)
			commitOption(browseAgent, opts[idx])
			return true
		}
		return false
	}

	var filterIn *ui.TextInputElement
	panel.KeepFocus().Style(
		append(ct.popoverCardMotionStyle(392, 392, ui.SideTop, s.End), s.Padding(0), s.Gap(0), s.Overflow(s.Clip))...,
	)
	panel.OnKey(func(ev ui.KeyEvent) bool {
		if filterIn != nil && filterIn.Composing() {
			switch ev.Key {
			case ui.KeyEnter, ui.KeyEscape, ui.KeyUp, ui.KeyDown:
				return true
			}
		}
		return handleModelKey(ev.Key, ev.Mods)
	})
	if modelPickerKeyFn != nil {
		*modelPickerKeyFn = handleModelKey
		ui.OnCleanup(func() {
			*modelPickerKeyFn = nil
		})
	}

	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(38),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 8, 0, 12),
		s.BorderWidth(0, 0, ct.BorderWidth, 0),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Search, 14)
		})
		filterIn = ui.TextInput(modelFilter).Placeholder(t.T(i18n.KeyChatSearchModels))
		filterIn.Label("Filter models").FocusRing(false).Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.Grow(1),
			s.MinWidth(0),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Padding(0),
			s.TextColor(ct.StrongInk),
		)
		filterIn.OnTextKey(func(k ui.TextKey) bool {
			return handleModelKey(k.Key, k.Mods)
		})
		filterIn.Focus()
		if cur := ui.Current(); cur != nil {
			cur.Post(func() {
				if modelOpen.Peek() {
					filterIn.Focus()
				}
			})
		}
		ui.Dynamic(func() {
			dynCT := dockChatTokensGet(t, state)
			if !hasPreferredSubset(browsingAgent.Get(), state.Models.Get()) {
				return
			}
			tip := t.T(i18n.KeyChatShowAllModels)
			if showAllModels.Get() {
				tip = t.T(i18n.KeyChatShowPreferredModels)
			}
			toggleAll := func() {
				showAllModels.Set(!showAllModels.Peek())
				highlightedIdx.Set(0)
				kbNav.Set(false)
			}
			toggleBtn := ui.Row().Role(ui.RoleButton).Label("Toggle all models").Tooltip(tip).KeepFocus().Focusable().Style(
				s.Height(22),
				s.Padding(0, 7),
				s.Radius(ChatRadiusSM),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Cursor(s.CursorPointer),
				s.Pressed(s.Scale(0.97)),
				kit.ButtonPressMotion(),
				dynCT.focusRingAttr(),
				s.Dynamic(func() s.Attr {
					if showAllModels.Get() {
						return s.Of(
							s.Background(dynCT.PrimaryFill),
							s.TextColor(dynCT.PrimaryOnFill),
							s.Hover(s.Background(dynCT.PrimaryHoverFill)),
						)
					}
					return s.Of(
						s.Background(dynCT.SecondaryFill),
						s.TextColor(dynCT.MutedInk),
						s.Hover(s.Background(dynCT.SecondaryHoverFill), s.TextColor(dynCT.StrongInk)),
					)
				}),
			)
			toggleBtn.OnClick(toggleAll)
			toggleBtn.OnKey(func(ev ui.KeyEvent) bool {
				if ev.Mods == 0 && (ev.Key == ui.KeyEnter || ev.Key == ui.KeySpace) {
					toggleAll()
					return true
				}
				return false
			})
			toggleBtn.Children(func() {
				ui.Text(t.T(i18n.KeyChatModelsAll)).Style(
					dynCT.sansStyle(dynCT.CaptionSize, s.Medium),
					s.NoWrap(true),
				)
			})
		})
		dockIconButton(ct, icons.Refresh, 13, 24, ChatRadiusSM, "Refresh models", t.T(i18n.KeyChatRefreshModels), func() {
			if actions != nil {
				actions.RefreshModels(browsingAgent.Peek(), true)
			}
		})
	})

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Stretch)).Children(func() {
		ui.Column().Role(ui.RoleTabList).Label("Select CLI agent").Style(
			s.Width(40),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Padding(6, 5),
			s.Gap(4),
			s.BorderWidth(0, ct.BorderWidth, 0, 0),
			s.BorderColor(ct.HairlineSubtle),
		).Children(func() {
			ui.Dynamic(func() {
				dynCT := dockChatTokensGet(t, state)
				curTab := browsingAgent.Get()
				choices := DefaultAgentChoices()
				for _, extra := range []string{"opencode", "agui"} {
					if curTab == extra || CanonicalAgentID(state.AgentID.Get()) == extra {
						choices = append(choices, extra)
					}
				}
				for _, ag := range choices {
					agentID := CanonicalAgentID(ag)
					active := agentID == curTab
					fg := dynCT.MutedInk
					hoverAttr := s.Hover(s.Background(dynCT.HoverBG), s.TextColor(dynCT.StrongInk))
					if active {
						fg = dynCT.StrongInk
						hoverAttr = s.Of()
					}
					tab := ui.Box().Role(ui.RoleTab).Label("Agent "+agentID).Tooltip(AgentDisplayName(agentID)).
						KeepFocus().Style(
						s.Position(s.Relative),
						s.Size(30),
						s.Radius(ChatRadiusSM),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Background(s.Transparent),
						s.TextColor(fg),
						s.Cursor(s.CursorPointer),
						hoverAttr,
					)
					tab.OnClick(func() {
						browsingAgent.Set(agentID)
						showAllModels.Set(false)
						if modelFilter.Peek() != "" {
							modelFilter.Set("")
						}
						highlightedIdx.Set(0)
						kbNav.Set(false)
						if actions != nil {
							modelsAgent := CanonicalAgentID(state.ModelsAgent.Peek())
							if len(state.Models.Peek()) == 0 || modelsAgent != agentID || modelsEnvStale(state) {
								actions.RefreshModels(agentID, false)
							}
						}
					})
					tab.Children(func() {
						if active {
							ui.Box().IgnoreInput(true).Style(
								s.Position(s.Absolute),
								s.Insets(0),
								s.Radius(ChatRadiusSM),
								s.Background(dynCT.ActiveBG),
								kit.MatchedSlideFor(agentRailActiveMatch{}, agentID, true),
							)
						}
						icons.Render(agentIconName(agentID), 16)
					})
				}
			})
		})

		ui.Column().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.MaxHeight(260),
			s.Overflow(s.Scroll),
			s.Padding(4),
			s.Gap(1),
		).Children(func() {
			ui.Dynamic(func() {
				dynCT := dockChatTokensGet(t, state)
				browseAgent := browsingAgent.Get()
				activeAgent := effectiveAgentID(state.AgentID.Get())
				if state.ModelsLoading.Get() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Padding(10, 8)).Children(func() {
						ui.Box().Style(s.TextColor(dynCT.MutedInk), s.NoShrink(true)).Children(func() {
							icons.Render(icons.Refresh, 14)
						})
						ui.Text(t.Tf(i18n.KeyChatLoadingSModels, AgentDisplayName(browseAgent))).Style(
							dynCT.sansStyle(dynCT.UISize, s.Regular),
							s.TextColor(dynCT.MutedInk),
						)
					})
					return
				}
				modelsAgent := CanonicalAgentID(state.ModelsAgent.Get())
				errApplies := modelsAgent == "" || modelsAgent == browseAgent
				if errApplies && state.EnvID != nil && state.ModelsEnvID != nil {
					if wantEnv := strings.TrimSpace(state.EnvID.Get()); wantEnv != "" {
						modelsEnv := strings.TrimSpace(state.ModelsEnvID.Get())
						errApplies = modelsEnv == "" || modelsEnv == wantEnv
					}
				}
				if errMsg := strings.TrimSpace(state.ModelsError.Get()); errMsg != "" && errApplies {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Padding(10),
						s.Gap(4),
						s.Radius(ChatRadiusMD),
						s.Background(dynCT.WarnTint),
						s.BorderWidth(dynCT.BorderWidth),
						s.BorderColor(dynCT.WarnIcon.Alpha(0.30)),
					).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Box().Style(s.TextColor(dynCT.WarnIcon), s.NoShrink(true)).Children(func() {
								icons.Render(icons.AlertTriangle, 14)
							})
							ui.Text(t.Tf(i18n.KeyChatSUnavailable, AgentDisplayName(browseAgent))).Style(
								dynCT.sansStyle(dynCT.UISize, s.Medium),
								s.TextColor(dynCT.StrongInk),
							)
						})
						ui.Text(errMsg).Style(
							dynCT.sansStyle(dynCT.CaptionSize, s.Regular),
							s.TextColor(dynCT.MutedInk),
							s.Width(s.Fill),
						)
					})
					return
				}

				query := strings.ToLower(strings.TrimSpace(modelFilter.Get()))
				activeID := strings.TrimSpace(state.ModelID.Get())
				keepActiveID := ""
				if browseAgent == activeAgent {
					keepActiveID = activeID
				}
				opts := collectVisibleOptions(browseAgent, query, showAllModels.Get(), keepActiveID, state.Models.Get())
				if len(opts) == 0 && query != "" {
					ui.Text(t.T(i18n.KeyChatNoMatchingModels)).Style(
						dynCT.sansStyle(dynCT.UISize, s.Regular),
						s.TextColor(dynCT.MutedInk),
						s.Padding(10, 8),
					)
					return
				}
				hiIdx := highlightedIdx.Get()
				useKB := kbNav.Get() || query != ""
				for i, opt := range opts {
					entry := opt
					isSelected := browseAgent == activeAgent &&
						((entry.isDefault && activeID == "") || (!entry.isDefault && activeID == entry.choice.ModelID))
					a11y := "Model " + entry.label
					if entry.isDefault {
						a11y = "Model Default"
					}
					kbHighlighted := useKB && i == hiIdx
					modelOptionRow(dynCT, a11y, entry.label, entry.disambig, isSelected, kbHighlighted, func() {
						commitOption(browseAgent, entry)
					})
				}
			})
		})
	})

	type effortFooterSpec struct {
		hidden     bool
		effortsKey string
		defaultEff string
		showFast   bool
		fontScale  int
	}
	footerSpec := ui.NewMemo(func() effortFooterSpec {
		if state.ModelsLoading.Get() || strings.TrimSpace(state.ModelsError.Get()) != "" {
			return effortFooterSpec{hidden: true}
		}
		if browsingAgent.Get() != effectiveAgentID(state.AgentID.Get()) {
			return effortFooterSpec{hidden: true}
		}
		var efforts []string
		defaultEffort := ""
		showFast := false
		activeModelID := strings.TrimSpace(state.ModelID.Get())
		for _, mc := range state.Models.Get() {
			if mc.ModelID == activeModelID {
				efforts = mc.Efforts
				defaultEffort = mc.DefaultEffort
				showFast = mc.SupportsFast
				break
			}
		}
		if len(efforts) == 0 && !showFast {
			return effortFooterSpec{hidden: true}
		}
		return effortFooterSpec{
			effortsKey: strings.Join(efforts, "\x00"),
			defaultEff: defaultEffort,
			showFast:   showFast,
			fontScale:  state.FontScale.Get(),
		}
	})

	ui.Dynamic(func() {
		spec := footerSpec.Get()
		if spec.hidden {
			return
		}
		dynCT := resolveChatTokens(t, spec.fontScale)
		var efforts []string
		if spec.effortsKey != "" {
			efforts = strings.Split(spec.effortsKey, "\x00")
		}
		ui.Row().Style(
			s.Width(s.Fill),
			s.BorderWidth(dynCT.BorderWidth, 0, 0, 0),
			s.BorderColor(dynCT.HairlineSubtle),
			s.Padding(8, 12),
			s.Align(s.Center),
			s.Gap(10),
		).Children(func() {
			if len(efforts) > 0 {
				ui.Dynamic(func() {
					activeEff := resolveActiveEffort(efforts, state.Effort.Get(), spec.defaultEff)
					effDisplay := formatChatEffortLabel(t, activeEff)
					if effDisplay == "" {
						effDisplay = t.T(i18n.KeyCommonDefault)
					}
					ui.Spans([]ui.Span{
						{
							Text:  t.T(i18n.KeyChatEffort),
							Style: s.Of(dynCT.sansStyle(dynCT.CaptionSize, s.Regular), s.TextColor(dynCT.MutedInk)),
						},
						{
							Text:  effDisplay,
							Style: s.Of(dynCT.sansStyle(dynCT.CaptionSize, s.Medium), s.TextColor(dynCT.StrongInk)),
						},
					}).Style(s.NoWrap(true), s.MinWidth(100), s.NoShrink(true))
				})
				renderEffortSlider(dynCT, efforts, state.Effort, spec.defaultEff, func(level string) {
					if strings.TrimSpace(state.Effort.Peek()) == level {
						return
					}
					if chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnSetModel != nil }) {
						actions.SetModel(state.AgentID.Peek(), state.ModelID.Peek(), level, state.FastMode.Peek())
						return
					}
					state.Effort.Set(level)
				})
			}
			if spec.showFast {
				if len(efforts) == 0 {
					ui.Spacer()
				}
				toggleFast := func() {
					next := !state.FastMode.Peek()
					if chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnSetModel != nil }) {
						actions.SetModel(state.AgentID.Peek(), state.ModelID.Peek(), state.Effort.Peek(), next)
						return
					}
					state.FastMode.Set(next)
				}
				fastBtn := ui.Row().Role(ui.RoleButton).Label("Toggle Fast mode").Focusable().Style(
					s.Height(24),
					s.Padding(0, 9),
					s.Gap(4),
					s.Radius(ChatRadiusSM),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Cursor(s.CursorPointer),
					s.Pressed(s.Scale(0.97)),
					kit.ButtonPressMotion(),
					dynCT.focusRingAttr(),
					s.Dynamic(func() s.Attr {
						if state.FastMode.Get() {
							return s.Of(
								s.Background(dynCT.PrimaryFill),
								s.TextColor(dynCT.PrimaryOnFill),
								s.Hover(s.Background(dynCT.PrimaryHoverFill)),
							)
						}
						return s.Of(
							s.Background(dynCT.SecondaryFill),
							s.TextColor(dynCT.MutedInk),
							s.Hover(s.Background(dynCT.SecondaryHoverFill)),
						)
					}),
				)
				fastBtn.OnClick(toggleFast)
				fastBtn.OnKey(func(ev ui.KeyEvent) bool {
					if ev.Mods == 0 && (ev.Key == ui.KeyEnter || ev.Key == ui.KeySpace) {
						toggleFast()
						return true
					}
					return false
				})
				fastBtn.Children(func() {
					icons.Render(icons.Zap, 12)
					ui.Text(t.T(i18n.KeyChatFast)).Style(dynCT.sansStyle(dynCT.CaptionSize, s.Medium), s.NoWrap(true))
				})
			}
		})
	})
}

func findEffortIndex(efforts []string, target string) int {
	want := strings.ToLower(strings.TrimSpace(target))
	if want == "" {
		return -1
	}
	for i, candidate := range efforts {
		if strings.ToLower(strings.TrimSpace(candidate)) == want {
			return i
		}
	}
	return -1
}

func resolveActiveEffort(efforts []string, current, defaultEff string) string {
	if len(efforts) == 0 {
		if cur := strings.TrimSpace(current); cur != "" {
			return cur
		}
		return strings.TrimSpace(defaultEff)
	}
	if idx := findEffortIndex(efforts, current); idx >= 0 {
		return efforts[idx]
	}
	if idx := findEffortIndex(efforts, defaultEff); idx >= 0 {
		return efforts[idx]
	}
	return efforts[0]
}

func splitModelEffortSuffix(id string) (family, level string, ok bool) {
	for _, sep := range []byte{':', '-'} {
		idx := strings.LastIndexByte(id, sep)
		if idx <= 0 || idx >= len(id)-1 {
			continue
		}
		lvl := strings.ToLower(id[idx+1:])
		switch lvl {
		case "none", "off", "minimal", "low", "medium", "high", "xhigh", "max":
			return id[:idx], lvl, true
		}
	}
	return "", "", false
}

func matchModelChoiceForEffort(models []ModelChoice, curAgent, activeModelID string) (ModelChoice, string, bool) {
	matchesAgent := func(mc ModelChoice) bool {
		mcAgent := CanonicalAgentID(mc.AgentID)
		return curAgent == "" || mcAgent == "" || mcAgent == curAgent
	}
	if activeModelID != "" {
		for _, mc := range models {
			if mc.ModelID == activeModelID && matchesAgent(mc) {
				return mc, "", true
			}
		}
		for _, mc := range models {
			if strings.EqualFold(mc.ModelID, activeModelID) && matchesAgent(mc) {
				return mc, "", true
			}
		}
		if fam, lvl, ok := splitModelEffortSuffix(activeModelID); ok {
			for _, mc := range models {
				if strings.EqualFold(mc.ModelID, fam) && matchesAgent(mc) {
					return mc, lvl, true
				}
			}
		}
		return ModelChoice{}, "", false
	}
	var firstWithEfforts *ModelChoice
	for i := range models {
		mc := &models[i]
		if !matchesAgent(*mc) || len(mc.Efforts) < 2 {
			continue
		}
		if mc.Preferred {
			return *mc, "", true
		}
		if firstWithEfforts == nil {
			firstWithEfforts = mc
		}
	}
	if firstWithEfforts != nil {
		return *firstWithEfforts, "", true
	}
	return ModelChoice{}, "", false
}

// StepReasoningEffort moves the active model's reasoning effort by delta (-1 lower, +1 higher).
func StepReasoningEffort(state *SessionState, actions ChatActions, delta int) (string, bool) {
	if state == nil || delta == 0 || state.Models == nil || state.ModelID == nil || state.Effort == nil {
		return "", false
	}
	curAgent := effectiveAgentID(state.AgentID.Peek())
	models := state.Models.Peek()
	modelsAgent := ""
	if state.ModelsAgent != nil {
		modelsAgent = CanonicalAgentID(state.ModelsAgent.Peek())
	}
	envStale := state.ModelsEnvID != nil && strings.TrimSpace(state.ModelsEnvID.Peek()) != "" && modelsEnvStale(state)
	modelsStale := len(models) == 0 || (curAgent != "" && modelsAgent != "" && modelsAgent != curAgent) || envStale
	if modelsStale {
		state.QueuePendingEffortStep(delta)
		if actions != nil && (modelsAgent != curAgent || envStale || state.ModelsLoading == nil || !state.ModelsLoading.Peek()) {
			actions.RefreshModels(curAgent, false)
		}
		return "", false
	}
	activeModelID := strings.TrimSpace(state.ModelID.Peek())
	matched, suffixEffort, ok := matchModelChoiceForEffort(models, curAgent, activeModelID)
	if !ok || len(matched.Efforts) < 2 {
		state.ClearPendingEffortStep()
		return "", false
	}
	state.ClearPendingEffortStep()
	efforts := matched.Efforts
	curRaw := strings.TrimSpace(state.Effort.Peek())
	if curRaw == "" {
		curRaw = suffixEffort
	}
	cur := resolveActiveEffort(efforts, curRaw, matched.DefaultEffort)
	curIdx := findEffortIndex(efforts, cur)
	if curIdx < 0 {
		curIdx = 0
	}
	nextIdx := min(max(curIdx+delta, 0), len(efforts)-1)
	if nextIdx == curIdx {
		return efforts[curIdx], false
	}
	next := efforts[nextIdx]
	targetModelID := strings.TrimSpace(matched.ModelID)
	if targetModelID == "" {
		targetModelID = activeModelID
	}
	if chatActionAvailable(actions, func(cb *CallbackActions) bool { return cb.OnSetModel != nil }) {
		actions.SetModel(state.AgentID.Peek(), targetModelID, next, state.FastMode.Peek())
	} else {
		state.Effort.Set(next)
	}
	return next, true
}

func renderEffortSlider(
	ct chatTokens,
	efforts []string,
	effortSig *ui.Signal[string],
	defaultEff string,
	onSelect func(level string),
) {
	indexFor := func(eff string) int {
		if idx := findEffortIndex(efforts, eff); idx >= 0 {
			return idx
		}
		if idx := findEffortIndex(efforts, defaultEff); idx >= 0 {
			return idx
		}
		return 0
	}
	fracFor := func(idx int) float32 {
		if len(efforts) <= 1 {
			return 0.5
		}
		return float32(idx) / float32(len(efforts)-1)
	}

	thumbFrac := ui.NewAnimated(
		fracFor(indexFor(effortSig.Peek())),
		ui.Animation{Duration: 180 * time.Millisecond, Ease: kit.EaseOut},
	)
	dragging := false
	ui.Watch(effortSig.Get, func(eff, _ string) {
		target := fracFor(indexFor(eff))
		if dragging {
			thumbFrac.Jump(target)
		} else {
			thumbFrac.Set(target)
		}
	})

	slider := ui.Box().Role(ui.RoleSlider).Label("Reasoning effort").Focusable().Style(
		s.Grow(1),
		s.Height(22),
		s.MinWidth(96),
		s.Radius(ChatRadiusSM),
		s.Cursor(s.CursorPointer),
		ct.focusRingAttr(),
	)
	ui.Watch(thumbFrac.Get, func(_, _ float32) {
		slider.Repaint()
	})
	const padX float32 = 6
	pickAtX := func(x float32) {
		if len(efforts) == 0 || onSelect == nil {
			return
		}
		if len(efforts) == 1 {
			onSelect(efforts[0])
			return
		}
		w := slider.LayoutBounds().W
		span := max(w-2*padX, 1)
		frac := min(max((x-padX)/span, 0), 1)
		idx := int(math.Round(float64(frac) * float64(len(efforts)-1)))
		idx = min(max(idx, 0), len(efforts)-1)
		if dragging {
			thumbFrac.Jump(fracFor(idx))
		}
		onSelect(efforts[idx])
	}
	slider.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				slider.Focus()
				dragging = true
				pickAtX(ev.X)
			}
		case ui.PointerMove:
			if dragging && ev.Button == 0 {
				pickAtX(ev.X)
			}
		case ui.PointerRelease, ui.PointerCancel:
			dragging = false
		}
	})
	slider.OnKey(func(ev ui.KeyEvent) bool {
		if len(efforts) <= 1 || onSelect == nil || ev.Mods != 0 {
			return false
		}
		activeIdx := indexFor(effortSig.Peek())
		switch ev.Key {
		case ui.KeyLeft:
			if activeIdx > 0 {
				onSelect(efforts[activeIdx-1])
				return true
			}
		case ui.KeyRight:
			if activeIdx+1 < len(efforts) {
				onSelect(efforts[activeIdx+1])
				return true
			}
		case ui.KeyHome:
			onSelect(efforts[0])
			return true
		case ui.KeyEnd:
			onSelect(efforts[len(efforts)-1])
			return true
		}
		return false
	})
	slider.Draw(func(painter *ui.Painter, rect ui.Rect) {
		const (
			trackH float32 = 4
			thumbW float32 = 10
			thumbH float32 = 16
		)
		cy := rect.Y + rect.H/2
		trackY := cy - trackH/2
		trackRect := ui.Rect{X: rect.X, Y: trackY, W: rect.W, H: trackH}
		painter.Fill(trackRect, ct.HairlineStrong, 2)
		if rect.W > 2 && trackH > 2 {
			inner := ui.Rect{X: rect.X + 1, Y: trackY + 1, W: rect.W - 2, H: trackH - 2}
			painter.Fill(inner, ct.SecondaryFill, 1)
		}
		span := max(rect.W-2*padX, 0)
		stepX := func(i int) float32 {
			if len(efforts) <= 1 {
				return rect.X + rect.W/2
			}
			return rect.X + padX + span*float32(i)/float32(len(efforts)-1)
		}
		frac := min(max(thumbFrac.Peek(), 0), 1)
		thumbX := rect.X + padX + span*frac
		if len(efforts) <= 1 {
			thumbX = rect.X + rect.W/2
		}
		if fillW := thumbX - rect.X; fillW > 1 {
			painter.Fill(ui.Rect{X: rect.X, Y: trackY, W: fillW, H: trackH}, ct.StrongInk.Alpha(0.55), 2)
		}
		tickColor := ct.MutedInk.Alpha(0.55)
		for i := range efforts {
			cx := stepX(i)
			painter.Fill(ui.Rect{X: cx - 1, Y: cy - 3.5, W: 2, H: 7}, tickColor, 1)
		}
		painter.Fill(ui.Rect{X: thumbX - thumbW/2 - 1, Y: cy - thumbH/2 - 1, W: thumbW + 2, H: thumbH + 2}, ct.PopoverBG, 3)
		painter.Fill(ui.Rect{X: thumbX - thumbW/2, Y: cy - thumbH/2, W: thumbW, H: thumbH}, ct.PrimaryFill, 2)
		painter.Fill(ui.Rect{X: thumbX - 1, Y: cy - 4, W: 2, H: 8}, ct.PrimaryOnFill.Alpha(0.65), 1)
	})
}

func formatTokenCount(n int) string {
	if n < 0 {
		n = 0
	}
	switch {
	case n >= 1_000_000:
		v := float64(n) / 1_000_000
		if v >= 10 {
			return fmt.Sprintf("%.0fM", v)
		}
		return strings.Replace(fmt.Sprintf("%.1fM", v), ".0M", "M", 1)
	case n >= 1_000:
		v := float64(n) / 1_000
		return strings.Replace(fmt.Sprintf("%.1fK", v), ".0K", "K", 1)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatOutputSpeed(tps float64, kind string) string {
	if math.IsNaN(tps) || math.IsInf(tps, 0) || tps <= 0 {
		return ""
	}
	prefix := ""
	if kind != "calibrated" {
		prefix = "~"
	}
	if tps >= 100 {
		return fmt.Sprintf("%s%.0f tok/s", prefix, tps)
	}
	return strings.Replace(fmt.Sprintf("%s%.1f tok/s", prefix, tps), ".0 tok/s", " tok/s", 1)
}

func formatCacheHitRate(pct float64) string {
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		return ""
	}
	pct = min(max(pct, 0), 100)
	return strings.Replace(fmt.Sprintf("%.1f%%", pct), ".0%", "%", 1)
}

func resolveContextBreakdown(
	_ *SessionState,
	usage *ContextUsage,
	usedTokens, windowTokens int,
) (instr, conv, free int) {
	free = max(windowTokens-usedTokens, 0)
	if usedTokens <= 0 {
		return 0, 0, free
	}
	if usage != nil && usage.InstructionsTokens > 0 {
		instr = min(usage.InstructionsTokens, usedTokens)
		return instr, max(usedTokens-instr, 0), free
	}
	return 0, usedTokens, free
}

func renderContextUsageRing(t kit.Tokens, c *ui.Context, state *SessionState, isCompact *ui.Memo[bool]) {
	open := ui.NewSignal(false)
	var ringHovered, panelHovered bool
	var cancelTimer func()
	clearTimer := func() {
		if cancelTimer != nil {
			cancelTimer()
			cancelTimer = nil
		}
	}
	scheduleOpen := func() {
		clearTimer()
		if open.Peek() {
			return
		}
		if c == nil {
			open.Set(true)
			return
		}
		cancelTimer = c.After(150*time.Millisecond, func() {
			cancelTimer = nil
			if ringHovered || panelHovered {
				open.Set(true)
			}
		})
	}
	scheduleClose := func() {
		clearTimer()
		if !open.Peek() {
			return
		}
		if c == nil {
			open.Set(false)
			return
		}
		cancelTimer = c.After(100*time.Millisecond, func() {
			cancelTimer = nil
			if !ringHovered && !panelHovered {
				open.Set(false)
			}
		})
	}
	ui.OnCleanup(clearTimer)

	type contextRingViewSpec struct {
		windowTokens int
		usedTokens   int
		pct          float32
		critical     bool
		unknownReset bool
		compact      bool
		fontScale    int
	}
	resolveWindowTokens := func(usage *ContextUsage) int {
		if usage != nil && usage.WindowTokens > 0 {
			return usage.WindowTokens
		}
		activeModelID := strings.TrimSpace(state.ModelID.Get())
		if activeModelID != "" {
			for _, mc := range state.Models.Get() {
				if mc.ModelID == activeModelID && mc.ContextWindow > 0 {
					return mc.ContextWindow
				}
			}
		}
		return 0
	}
	ringSpecMemo := ui.NewMemo(func() contextRingViewSpec {
		usage := state.ContextUsage.Get()
		windowTokens := resolveWindowTokens(usage)
		if windowTokens <= 0 {
			return contextRingViewSpec{}
		}
		usedTokens := 0
		var rawPct float32
		var usageCritical bool
		var unknownReset bool
		if usage != nil {
			usedTokens = usage.UsedTokens
			rawPct = usage.Percentage
			usageCritical = usage.Critical
			unknownReset = usage.ContextReset && usedTokens <= 0
		}
		if usedTokens > 0 && windowTokens > 0 {
			rawPct = float32(usedTokens) * 100 / float32(windowTokens)
		}
		pct := min(max(rawPct, 0), 100)
		roundedPct := float32(math.Round(float64(pct)))
		critical := pct >= 85 || (usageCritical && (usedTokens <= 0 || windowTokens <= 0))
		compact := isCompact != nil && isCompact.Get()
		return contextRingViewSpec{
			windowTokens: windowTokens,
			usedTokens:   usedTokens,
			pct:          roundedPct,
			critical:     critical,
			unknownReset: unknownReset,
			compact:      compact,
			fontScale:    state.FontScale.Get(),
		}
	})
	hasWindow := ui.NewMemo(func() bool {
		return ringSpecMemo.Get().windowTokens > 0
	})

	ui.Show(hasWindow, func() {
		baseCT := resolveChatTokens(t, state.FontScale.Peek())
		ringLabel := func() string {
			sp := ringSpecMemo.Get()
			if sp.unknownReset {
				return t.T(i18n.KeyChatContextCompacted)
			}
			return fmt.Sprintf("Context usage %.0f%%", sp.pct)
		}
		ringText := func() string {
			sp := ringSpecMemo.Get()
			if sp.unknownReset {
				return "—"
			}
			return fmt.Sprintf("%.0f%%", sp.pct)
		}
		ring := ui.Row().Role(ui.RoleButton).Label(ringLabel).KeepFocus().Style(
			s.Height(28),
			s.MinWidth(28),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(ComposerInnerRadius),
			s.NoShrink(true),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(baseCT.HoverBG)),
			s.Pressed(s.Scale(0.95)),
			kit.ButtonPressMotion(),
			baseCT.focusRingAttr(),
			s.Dynamic(func() s.Attr {
				if ringSpecMemo.Get().compact {
					return s.Width(28)
				}
				return s.Of(s.Padding(0, 6), s.Gap(4))
			}),
		)
		ring.OnHover(func(in bool) {
			ringHovered = in
			if in {
				scheduleOpen()
			} else {
				scheduleClose()
			}
		})
		ring.OnClick(func() {
			clearTimer()
			open.Set(true)
		})
		ring.Children(func() {
			glyph := ui.Box().Style(s.Size(18), s.NoShrink(true))
			ui.Watch(ringSpecMemo.Get, func(_, _ contextRingViewSpec) {
				glyph.Repaint()
			})
			glyph.Draw(func(painter *ui.Painter, rect ui.Rect) {
				sp := ringSpecMemo.Peek()
				ct := resolveChatTokens(t, sp.fontScale)
				ringColor := ct.MutedInk
				if sp.critical {
					ringColor = ct.ErrorInk
				}
				cx := rect.X + rect.W/2
				cy := rect.Y + rect.H/2
				rad := min(min(rect.W, rect.H)/2-2, 7)
				var track ui.Path
				track.Circle(cx, cy, rad)
				painter.StrokePath(&track, 1.75, ct.HairlineDefault)
				if sp.pct > 0 {
					arc := buildRingArcPath(cx, cy, rad, sp.pct/100.0)
					painter.StrokePath(arc, 1.75, ringColor)
				}
			})
			ui.Show(func() bool { return !ringSpecMemo.Get().compact }, func() {
				ui.Text(ringText).Style(
					s.Dynamic(func() s.Attr {
						sp := ringSpecMemo.Get()
						ct := resolveChatTokens(t, sp.fontScale)
						col := ct.MutedInk
						if sp.critical {
							col = ct.ErrorInk
						}
						return s.Of(ct.tabularSansStyle(ct.CaptionSize, s.Medium), s.TextColor(col))
					}),
					s.NoWrap(true),
				)
			})
		})

		ui.OnCleanup(func() { ringHovered = false })
		ui.PopoverBase(ring, open, func(panel ui.Element) {
			ui.OnCleanup(func() { panelHovered = false })
			panel.KeepFocus().Style(
				append(baseCT.popoverCardMotionStyle(304, 304, ui.SideTop, s.End), s.Padding(14, 16), s.Gap(10))...,
			)
			panel.OnHover(func(in bool) {
				panelHovered = in
				if in {
					clearTimer()
				} else {
					scheduleClose()
				}
			})

			ui.Dynamic(func() {
				usage := state.ContextUsage.Get()
				windowTokens := resolveWindowTokens(usage)
				if windowTokens <= 0 {
					return
				}
				usedTokens := 0
				var rawPct float32
				var usageCritical bool
				var categories []ContextUsageCategory
				if usage != nil {
					usedTokens = usage.UsedTokens
					rawPct = usage.Percentage
					usageCritical = usage.Critical
					categories = usage.Categories
				}
				ct := dockChatTokensGet(t, state)
				if usedTokens > 0 && windowTokens > 0 {
					rawPct = float32(usedTokens) * 100 / float32(windowTokens)
				}
				pct := min(max(rawPct, 0), 100)
				critical := pct >= 85 || (usageCritical && (usedTokens <= 0 || windowTokens <= 0))
				instrBarColor := ct.StrongInk.Alpha(0.82)
				convBarColor := ct.MutedInk.Alpha(0.75)
				freeDotColor := ct.MutedInk.Alpha(0.65)
				pctTextColor := ct.StrongInk
				if critical {
					instrBarColor = ct.ErrorInk
					convBarColor = ct.ErrorInk.Alpha(0.55)
					pctTextColor = ct.ErrorInk
				}
				unknownReset := usage != nil && usage.ContextReset && usedTokens <= 0
				instrTokens, convTokens, freeTokens := resolveContextBreakdown(state, usage, usedTokens, windowTokens)
				var instrPct, convPct float32
				if windowTokens > 0 {
					instrPct = min(max(float32(instrTokens)*100/float32(windowTokens), 0), 100)
					convPct = min(max(float32(convTokens)*100/float32(windowTokens), 0), max(100-instrPct, 0))
				}

				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Text(t.T(i18n.KeyChatContextWindow)).Style(
						ct.sansStyle(ct.CaptionSize, s.Medium),
						s.TextColor(ct.MutedInk),
					)
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
						headerLeft := t.Tf(i18n.KeyChatContextUsedPct, pct)
						usedTokText := formatTokenCount(usedTokens)
						if unknownReset {
							headerLeft = t.T(i18n.KeyChatContextCompacted)
							usedTokText = "—"
						}
						ui.Text(headerLeft).Style(
							ct.tabularSansStyle(ct.UISize+1, s.Semibold),
							s.TextColor(pctTextColor),
						)
						summary := t.Tf(i18n.KeyChatContextOfTokens, usedTokText, formatTokenCount(windowTokens))
						ui.Text(summary).Style(ct.tabularSansStyle(ct.CaptionSize, s.Regular), s.TextColor(ct.MutedInk))
					})
				})

				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(6),
					s.Radius(3),
					s.Background(ct.HairlineDefault),
					s.Overflow(s.Clip),
				).Children(func() {
					if instrPct > 0 {
						ui.Box().Style(
							s.Width(s.Percent(instrPct)),
							s.Height(6),
							s.Background(instrBarColor),
						)
					}
					if convPct > 0 {
						ui.Box().Style(
							s.Width(s.Percent(convPct)),
							s.Height(6),
							s.Background(convBarColor),
						)
					}
				})

				renderLegendRow := func(dotColor s.Color, hollow bool, label, value string) {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
						dotStyles := []s.Attr{s.Size(7), s.Radius(3.5), s.NoShrink(true)}
						if hollow {
							dotStyles = append(dotStyles, s.BorderWidth(1.2), s.BorderColor(dotColor))
						} else {
							dotStyles = append(dotStyles, s.Background(dotColor))
						}
						ui.Box().Style(dotStyles...)
						ui.Text(label).Style(
							ct.sansStyle(ct.CaptionSize, s.Regular),
							s.TextColor(ct.StrongInk),
							s.Grow(1),
							s.MinWidth(0),
						)
						ui.Text(value).Style(
							ct.tabularSansStyle(ct.CaptionSize, s.Medium),
							s.TextColor(ct.StrongInk),
						)
					})
				}

				instrValue := formatTokenCount(instrTokens)
				convValue := formatTokenCount(convTokens)
				freeValue := formatTokenCount(freeTokens)
				if unknownReset {
					instrValue = "—"
					convValue = "—"
					freeValue = "—"
				} else {
					if usedTokens > 0 && instrTokens <= 0 {
						instrValue = "—"
					}
					if usage != nil && usage.ContextReset && convTokens <= 0 && instrTokens > 0 {
						convValue = "—"
					}
				}
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					renderLegendRow(instrBarColor, false, t.T(i18n.KeyChatContextInstructionsTools), instrValue)
					renderLegendRow(convBarColor, false, t.T(i18n.KeyChatContextConversation), convValue)
					renderLegendRow(freeDotColor, true, t.T(i18n.KeyChatContextFree), freeValue)
				})

				type metricRow struct {
					label string
					value string
				}
				var metrics []metricRow
				if usage != nil {
					if speedStr := formatOutputSpeed(usage.OutputTokensPerSec, usage.OutputSpeedKind); speedStr != "" {
						metrics = append(metrics, metricRow{
							label: t.T(i18n.KeyChatContextOutputSpeed),
							value: speedStr,
						})
					}
					if usage.HasCacheHitPct {
						if hitStr := formatCacheHitRate(usage.CacheHitPct); hitStr != "" {
							metrics = append(metrics, metricRow{
								label: t.T(i18n.KeyChatContextCacheHitRate),
								value: hitStr,
							})
						}
					}
					if usage.InputTokens > 0 || usage.CacheReadTokens > 0 || usage.CacheWriteTokens > 0 || usage.OutputTokens > 0 {
						metrics = append(metrics, metricRow{
							label: t.T(i18n.KeyChatContextInputTokens),
							value: formatTokenCount(usage.InputTokens),
						})
						if usage.CacheWriteTokens > 0 {
							metrics = append(metrics, metricRow{
								label: t.T(i18n.KeyChatContextCacheWrite),
								value: formatTokenCount(usage.CacheWriteTokens),
							})
						}
						metrics = append(metrics,
							metricRow{
								label: t.T(i18n.KeyChatContextCachedInput),
								value: formatTokenCount(usage.CacheReadTokens),
							},
							metricRow{
								label: t.T(i18n.KeyChatContextOutputTokens),
								value: formatTokenCount(usage.OutputTokens),
							},
						)
					}
				}
				if len(metrics) > 0 {
					ui.Column().Style(
						s.Width(s.Fill),
						s.BorderWidth(ct.BorderWidth, 0, 0, 0),
						s.BorderColor(ct.HairlineSubtle),
						s.Padding(8, 0, 0, 0),
						s.Gap(5),
					).Children(func() {
						for _, m := range metrics {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
								ui.Text(m.label).Style(
									ct.sansStyle(ct.CaptionSize, s.Regular),
									s.TextColor(ct.MutedInk),
									s.Grow(1),
									s.MinWidth(0),
								)
								ui.Text(m.value).Style(
									ct.tabularSansStyle(ct.CaptionSize, s.Medium),
									s.TextColor(ct.StrongInk),
								)
							})
						}
					})
				}

				var extraCats []ContextUsageCategory
				for _, cat := range categories {
					if cat.Name != "" {
						extraCats = append(extraCats, cat)
					}
				}
				if len(extraCats) > 0 {
					ui.Column().Style(
						s.Width(s.Fill),
						s.BorderWidth(ct.BorderWidth, 0, 0, 0),
						s.BorderColor(ct.HairlineSubtle),
						s.Padding(8, 0, 0, 0),
						s.Gap(4),
					).Children(func() {
						for _, cat := range extraCats {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
								ui.Text(cat.Name).Style(ct.sansStyle(ct.CaptionSize, s.Regular), s.TextColor(ct.MutedInk), s.Grow(1))
								ui.Text(formatTokenCount(cat.Tokens)).Style(ct.tabularSansStyle(ct.CaptionSize, s.Regular), s.TextColor(ct.MutedInk))
							})
						}
					})
				}
			})
		}, ui.Placement{Side: ui.SideTop, Align: s.End, Offset: 6})
	})
}

func buildRingArcPath(cx, cy, radius, fraction float32) *ui.Path {
	const steps = 24
	n := max(int(math.Round(float64(steps*fraction))), 1)
	var path ui.Path
	for i := 0; i <= n; i++ {
		angle := -math.Pi/2 + (2*math.Pi*float64(fraction)*float64(i))/float64(n)
		x := cx + radius*float32(math.Cos(angle))
		y := cy + radius*float32(math.Sin(angle))
		if i == 0 {
			path.MoveTo(x, y)
		} else {
			path.LineTo(x, y)
		}
	}
	return &path
}
