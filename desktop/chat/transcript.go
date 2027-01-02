package chat

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

const (
	landedRingDuration   = 1200 * time.Millisecond
	emptyLoadingDelay    = 250 * time.Millisecond
	emptyIconMinHeightPX = 192
)

type TranscriptProps struct {
	Tokens       kit.Tokens
	State        *SessionState
	Actions      ChatActions
	MarkdownOpts *markdown.Options
	InSheet      bool
	OnRowMounted func(id string)
}

func RenderTranscript(props TranscriptProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	state := props.State
	if state == nil {
		state = NewSessionState("default", "Chat")
	}
	ct := resolveChatTokens(t, state.FontScale.Peek())
	mdOpts := props.MarkdownOpts
	if mdOpts == nil {
		mdOpts, _ = buildChatMarkdownOptionsWithLoader(
			t,
			state.FontScale.Peek(),
			props.Actions,
			SharedChatImageLRU(),
			nil,
		)
		ui.OnCleanup(func() {
			unregisterChatMarkdownMeta(mdOpts)
		})
	}

	bindLandingRingClear(state)

	foldMemo := ui.NewMemoFunc(func() TurnFoldResult {
		rows := state.Rows.Get()
		settled := setToMap(state.SettledTurns)
		expanded := setToMap(state.ExpandedTurns)
		return computeTurnFoldReactive(rows, settled, expanded, true)
	}, turnFoldResultEqual)

	latestCompletedID := ui.NewMemo(func() string {
		return latestCompletedAssistantID(state.Rows.Get(), state)
	})

	visibleRows := ui.NewMemoFunc(func() []*MessageRow {
		rows := state.Rows.Get()
		fold := foldMemo.Get()
		out := make([]*MessageRow, 0, len(rows))
		for _, row := range rows {
			if isTranscriptRowHidden(row, fold, true) {
				continue
			}
			out = append(out, row)
		}
		state.setVisibleRowsSnapshot(out)
		return out
	}, slices.Equal)

	canLoadOlder := chatActionAvailable(props.Actions, func(cb *CallbackActions) bool {
		return cb.OnLoadOlderHistory != nil
	})
	var onLoadOlder func(cursor string, limit int)
	if canLoadOlder {
		onLoadOlder = func(cursor string, limit int) {
			if props.Actions != nil {
				props.Actions.LoadOlderHistory(cursor, limit)
			}
		}
	}
	loader := NewTopLoader(DefaultHistoryPageItems, onLoadOlder)

	viewport := ui.Box().Role(ui.RoleRegion).Label("Chat transcript viewport").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(0),
		s.Align(s.Center),
		s.Overflow(s.Clip),
	)
	viewportSize := viewport.Size()

	viewport.Children(func() {
		rowGutterPadMemo := ui.NewMemo(func() [2]float32 {
			w := viewportSize.Get().Width
			leftPad := float32(16)
			rightPad := float32(16)
			if w > 0 && w < 480 {
				leftPad = 12
			}
			if shouldShowMessageRail(state, w) {
				maxW := ContentWidthPX(state.ContentWidth.Get())
				if maxW <= 0 || w <= 0 || (w-maxW)/2 < 42 {
					rightPad = 42
				}
			}
			return [2]float32{leftPad, rightPad}
		})
		rowGutterAttr := s.Dynamic(func() s.Attr {
			pad := rowGutterPadMemo.Get()
			return s.Padding(0, pad[1], 0, pad[0])
		})
		var unreadSel *ui.Selector[string]
		if state.UnreadAnchorRowID != nil {
			unreadSel = ui.NewSelector(state.UnreadAnchorRowID)
		}
		var landedSel *ui.Selector[string]
		if state.LandedRowID != nil {
			landedSel = ui.NewSelector(state.LandedRowID)
		}
		watchFindReveal(state)

		renderCenteredRow := func(body func()) {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				rowGutterAttr,
			).Children(func() {
				ui.Column().Style(
					s.Width(s.Fill),
					contentWidthMaxAttr(state),
				).Children(body)
			})
		}

		col := ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.MinHeight(0),
		)

		col.Children(func() {
			nearTopSig := ui.NewSignal(false)
			showLoading := ui.NewSignal(false)
			manualFallback := ui.NewSignal(false)
			loadError := ui.NewSignal("")
			var manualTrigger func()

			activityText := ui.NewMemo(func() string {
				return deriveActivityLine(t, state)
			})
			hasActivity := ui.NewMemo(func() bool {
				return activityText.Get() != ""
			})

			renderTopLoaderOverlay(t, state, canLoadOlder, showLoading, nearTopSig, manualFallback, loadError, func() {
				if manualTrigger != nil {
					manualTrigger()
				}
			})

			var list *ui.ListElement[*MessageRow, string]
			ui.Box().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Overflow(s.Clip),
			).Children(func() {
				list = ui.List(visibleRows, func(row *MessageRow) string {
					return row.ID
				}, func(row *MessageRow, listRow ui.ListRow) {
					renderCenteredRow(func() {
						ui.Show(func() bool { return listRow.Index() == 0 }, func() {
							ui.Box().Style(
								s.Width(s.Fill),
								s.Height(8),
								s.NoShrink(true),
							)
						})

						ui.Show(func() bool {
							return unreadSel != nil && unreadSel.Is(row.ID)
						}, func() {
							renderUnreadMarker(t, state)
						})

						ui.Column().Style(
							s.Width(s.Fill),
							s.Radius(ChatRadiusMD),
							landedRingMotion,
							s.Dynamic(func() s.Attr {
								if landedSel != nil && landedSel.Is(row.ID) {
									return s.Shadow(s.BoxShadow{Spread: 2, Color: ct.FocusRing})
								}
								return s.Of()
							}),
						).Children(func() {
							renderMessageRow(
								t,
								state,
								mdOpts,
								props.Actions,
								foldMemo,
								visibleRows,
								latestCompletedID,
								listRow.Index,
								row,
								props.InSheet,
								props.OnRowMounted,
							)
						})

						ui.Show(func() bool {
							return listRow.Index() == len(visibleRows.Get())-1
						}, func() {
							ui.Box().Style(
								s.Width(s.Fill),
								s.NoShrink(true),
								s.Dynamic(func() s.Attr {
									bottomH := float32(36)
									if HasDockWorkers(state.Workers.Get()) {
										bottomH = 72
									}
									return s.Height(bottomH)
								}),
							)
						})
					})
				}).
					FollowAnimation(ui.Smooth).
					MadeWhileShown(func(row *MessageRow) bool { return row.HasHeavyDiff() }).
					EstimatedRowHeight(96).
					Overscan(2).
					Label("Chat messages").
					Style(
						s.Width(s.Fill),
						s.Height(s.Fill),
						s.MinHeight(0),
						s.Gap(0),
					)
				list.FollowEnd()
				if state.FollowingEnd != nil && !state.FollowingEnd.Peek() {
					list.HoldPlace()
				}
				list.TrackScroll(state.Scroll)
				state.listRef.Store(list)
				state.listMountSeq.Add(1)
				ui.OnCleanup(func() {
					state.listRef.CompareAndSwap(list, nil)
				})

				if state.FollowingEnd != nil {
					type scrollSnap struct {
						y     float32
						maxY  float32
						atEnd bool
					}
					prevY := ui.Untrack(state.Scroll.Y)
					ui.Watch(func() scrollSnap {
						return scrollSnap{
							y:     state.Scroll.Y(),
							maxY:  state.Scroll.MaxY(),
							atEnd: list.AtEnd(),
						}
					}, func(cur, _ scrollSnap) {
						if cur.maxY <= 0 {
							prevY = cur.y
							return
						}
						next := NextFollowingEnd(state.FollowingEnd.Peek(), prevY, cur.y, cur.maxY, false)
						if cur.atEnd {
							next = true
						} else if cur.maxY-cur.y > FollowRearmPX {
							next = false
						}
						prevY = cur.y
						if state.FollowingEnd.Peek() != next {
							state.FollowingEnd.Set(next)
						}
					})
				}

				manualTrigger = bindTopLoaderEffect(state, loader, list, func() int {
					return len(visibleRows.Get())
				}, topLoaderSignals{
					nearTop:        nearTopSig,
					showLoading:    showLoading,
					manualFallback: manualFallback,
					loadError:      loadError,
				})

				ui.Show(func() bool {
					if state.Hydrating != nil && state.Hydrating.Get() {
						return false
					}
					return len(visibleRows.Get()) == 0
				}, func() {
					renderChatEmptyState(t, state, props.Actions, viewportSize)
				})

				showJump := ui.NewMemo(func() bool {
					return ShouldShowJumpToLatest(list.AtEnd(), state.Scroll.Y(), state.Scroll.MaxY())
				})
				ui.Show(showJump, func() {
					renderJumpToLatestButton(ct, state, list, hasActivity)
				})
			})

			renderCenteredRow(func() {
				renderInStreamActivityLine(t, state, activityText)
			})
		})
	})

	return viewport
}

func bindLandingRingClear(state *SessionState) {
	if state == nil || state.LandedRowID == nil {
		return
	}
	ctx := ui.Current()
	var cancel func()
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	}
	ui.OnCleanup(stop)
	ui.Watch(state.LandedRowID.Get, func(id, _ string) {
		stop()
		if id == "" || ctx == nil {
			return
		}
		target := id
		cancel = ctx.After(landedRingDuration, func() {
			cancel = nil
			if state.LandedRowID.Peek() == target {
				state.LandedRowID.Set("")
			}
		})
	})
}

func renderTopLoaderOverlay(
	t kit.Tokens,
	state *SessionState,
	canLoadOlder bool,
	showLoading *ui.Signal[bool],
	nearTopSig *ui.Signal[bool],
	manualFallback *ui.Signal[bool],
	loadError *ui.Signal[string],
	onManualLoad func(),
) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	visible := ui.NewMemo(func() bool {
		if !canLoadOlder || !state.HasOlderHistory.Get() {
			return false
		}
		if showLoading.Get() {
			return true
		}
		if !nearTopSig.Get() {
			return false
		}
		return loadError.Get() != "" || manualFallback.Get()
	})

	ui.Show(visible, func() {
		ui.Row().Role(ui.RoleStatus).Label("Older history sentinel").Style(
			s.Width(s.Fill),
			s.Height(36),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(4, 12),
			s.Background(ct.CanvasBG),
		).Children(func() {
			ui.Row().Style(
				s.Height(28),
				s.Padding(0, 12),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(8),
				s.Radius(ChatRadiusMD),
				s.Background(ct.PopoverBG),
				s.BorderWidth(ct.BorderWidth),
				s.BorderColor(ct.HairlineSubtle),
			).Children(func() {
				ui.Dynamic(func() {
					rct := resolveChatTokens(t, state.FontScale.Get())
					if showLoading.Get() {
						renderActivitySpinner(14, ct.MutedInk, ct.HairlineSubtle)
						ui.Text(t.T(i18n.KeyChatLoadingEarlierMessages)).Style(
							rct.sansStyle(rct.CaptionSize, s.Regular),
							s.TextColor(ct.MutedInk),
						)
						return
					}
					if errMsg := loadError.Get(); errMsg != "" {
						ui.Text(localizedTopLoadError(t, errMsg)).Style(
							rct.sansStyle(rct.CaptionSize, s.Regular),
							s.TextColor(ct.ErrorInk),
						)
						retryBtn := ui.Row().Role(ui.RoleButton).Label("Retry loading earlier messages").
							Focusable().KeepFocus().Style(
							s.Height(22),
							s.Padding(0, 8),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Radius(ChatRadiusSM),
							s.Background(s.Transparent),
							s.BorderWidth(ct.BorderWidth),
							s.BorderColor(ct.HairlineDefault),
							s.TextColor(ct.StrongInk),
							s.Cursor(s.CursorPointer),
							s.Hover(s.Background(ct.HoverBG)),
							ct.focusRingAttr(),
						)
						retryBtn.OnClick(onManualLoad)
						retryBtn.Children(func() {
							ui.Text(t.T(i18n.KeyCommonRetry)).Style(rct.sansStyle(rct.CaptionSize, s.Medium), s.NoWrap(true))
						})
						return
					}
					if !state.LoadingOlder.Get() && manualFallback.Get() {
						manualBtn := ui.Row().Role(ui.RoleButton).Label("Load earlier messages").
							Focusable().KeepFocus().Style(
							s.Height(22),
							s.Padding(0, 8),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Radius(ChatRadiusSM),
							s.Background(s.Transparent),
							s.TextColor(ct.MutedInk),
							s.Cursor(s.CursorPointer),
							s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
							ct.focusRingAttr(),
						)
						manualBtn.OnClick(onManualLoad)
						manualBtn.Children(func() {
							ui.Text(t.T(i18n.KeyChatLoadEarlierMessages)).Style(rct.sansStyle(rct.CaptionSize, s.Regular), s.NoWrap(true))
						})
					}
				})
			})
		})
	})
}

func renderUnreadMarker(t kit.Tokens, state *SessionState) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	ui.Row().Role(ui.RoleSeparator).Label("New messages").Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(12, 0, 4, 0),
	).Children(func() {
		ui.Box().Style(s.Grow(1), s.Height(1), s.Background(ct.UnreadInk.Alpha(0.35)))
		ui.Text(t.T(i18n.KeyChatNew)).Style(
			s.Dynamic(func() s.Attr {
				rct := resolveChatTokens(t, state.FontScale.Get())
				return rct.sansStyle(rct.MicroSize, s.Semibold)
			}),
			s.TextColor(ct.UnreadInk),
			s.LetterSpacing(0.8),
			s.NoWrap(true),
		)
		ui.Box().Style(s.Grow(1), s.Height(1), s.Background(ct.UnreadInk.Alpha(0.35)))
	})
}

var (
	activityLineMotion = s.Of(
		s.Enter(s.Opacity(0)),
		ui.Animate(&ui.Transition{
			Opacity:      true,
			Animation:    ui.Animation{Duration: 120 * time.Millisecond, Ease: kit.EaseOut},
			ExitDuration: -1,
		}),
	)
	landedRingMotion = ui.Animate(&ui.Transition{
		Shadow:    true,
		Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: kit.EaseOut},
	})
)

func hasRunningSubagentWorkers(state *SessionState) bool {
	if state == nil || state.Workers == nil {
		return false
	}
	for _, w := range state.Workers.Get() {
		if strings.EqualFold(strings.TrimSpace(w.Status), "running") {
			return true
		}
	}
	return false
}

func isWaitingOnSwarmOrSubagent(state *SessionState) bool {
	if state == nil {
		return false
	}
	if state.SwarmActive != nil && state.SwarmActive.Get() {
		return true
	}
	return hasRunningSubagentWorkers(state)
}

func deriveActivityLine(t kit.Tokens, state *SessionState) string {
	if state == nil {
		return ""
	}
	if state.Compacting != nil && state.Compacting.Get() {
		return t.T(i18n.KeyChatCompacting)
	}
	explicit := strings.TrimSpace(state.ActivityLine.Get())
	if !state.Busy.Get() {
		return explicit
	}
	rows := state.Rows.Get()
	var activeTurn string
	if len(rows) > 0 && rows[len(rows)-1] != nil {
		activeTurn = rows[len(rows)-1].TurnID
	}
	hasStreamedRow := false
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r == nil {
			continue
		}
		if r.Role == RoleUser {
			break
		}
		if activeTurn != "" && r.TurnID != "" && r.TurnID != activeTurn {
			break
		}
		if r.Role == RoleReasoning && r.Streaming.Get() {
			return t.T(i18n.KeyChatThinking) + "\u2026"
		}
		tools := r.Tools.Get()
		for j := len(tools) - 1; j >= 0; j-- {
			tb := tools[j]
			if tb.Status != ToolStatusRunning && !tb.ActiveThinking {
				continue
			}
			if isReasoningBlock(tb) {
				return t.T(i18n.KeyChatThinking) + "\u2026"
			}
			if isWaitToolName(tb.Name) {
				return t.T(i18n.KeyChatWaiting)
			}
			if tr := parseThenRunBlock(tb); tr.active && tr.status == "running" && tr.command != "" {
				return strings.TrimSpace(t.T(i18n.KeyChatVerbRunning)+" "+tr.command) + "\u2026"
			}
			_, dispVerb, target, useFileLink := resolveToolStepVerbAndTarget(t, tb, ToolStatusRunning)
			target = displayToolStepTarget(tb, target, useFileLink)
			if target != "" {
				return strings.TrimSpace(dispVerb+" "+target) + "\u2026"
			}
			return dispVerb + "\u2026"
		}
		if r.Streaming.Get() && rowHasTextReactive(r, true) {
			hasStreamedRow = true
		} else if r.Role == RoleReasoning || r.Role == RoleTool {
			hasStreamedRow = true
		}
	}
	waiting := isWaitingOnSwarmOrSubagent(state)
	if hasStreamedRow {
		if waiting {
			return t.T(i18n.KeyChatWaiting)
		}
		return t.T(i18n.KeyChatWorking)
	}
	if explicit != "" && (!waiting || explicit != t.T(i18n.KeyChatWorking)) {
		return explicit
	}
	if waiting {
		return t.T(i18n.KeyChatWaiting)
	}
	return t.T(i18n.KeyChatWorking)
}

func activeTurnToolIcon(state *SessionState) string {
	if state == nil {
		return ""
	}
	rows := state.Rows.Get()
	if len(rows) == 0 {
		return ""
	}
	activeTurn := ""
	if rows[len(rows)-1] != nil {
		activeTurn = rows[len(rows)-1].TurnID
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r == nil {
			continue
		}
		if r.Role == RoleUser {
			break
		}
		if activeTurn != "" && r.TurnID != "" && r.TurnID != activeTurn {
			break
		}
		if r.Role == RoleReasoning && r.Streaming.Get() {
			return ""
		}
		tools := r.Tools.Get()
		for j := len(tools) - 1; j >= 0; j-- {
			tb := tools[j]
			if tb.Status != ToolStatusRunning && !tb.ActiveThinking {
				continue
			}
			if isReasoningBlock(tb) {
				return ""
			}
			if tr := parseThenRunBlock(tb); tr.active && tr.status == "running" && tr.command != "" {
				return icons.Terminal
			}
			return toolBlockIcon(tb)
		}
	}
	return ""
}

func renderInStreamActivityLine(t kit.Tokens, state *SessionState, activityText ui.Reader[string]) {
	if activityText == nil {
		activityText = ui.NewMemo(func() string {
			return deriveActivityLine(t, state)
		})
	}
	isActive := func() bool {
		if state == nil {
			return false
		}
		return state.Busy.Get() || (state.Compacting != nil && state.Compacting.Get())
	}
	isActivePeek := func() bool {
		if state == nil {
			return false
		}
		return state.Busy.Peek() || (state.Compacting != nil && state.Compacting.Peek())
	}
	isCompacting := func() bool {
		return state != nil && state.Compacting != nil && state.Compacting.Get()
	}
	isCompactingPeek := func() bool {
		return state != nil && state.Compacting != nil && state.Compacting.Peek()
	}
	activeToolIcon := ui.NewMemo(func() string {
		return activeTurnToolIcon(state)
	})
	shimmerHi, shimmerIntensity := shimmerHighlightForTokens(resolveChatTokens(t, DefaultFontScale))
	ui.Show(func() bool { return activityText.Get() != "" }, func() {
		c := ui.Current()
		nowFn := func() time.Time {
			if c != nil {
				return c.Now()
			}
			return time.Now()
		}
		compactingElapsed := ui.NewSignal("")
		var (
			cancelTick  func()
			hasAnchor   bool
			anchoredFor time.Time
			clockStart  time.Time
		)
		stopTick := func() {
			if cancelTick != nil {
				cancelTick()
				cancelTick = nil
			}
		}
		resetAnchor := func() {
			hasAnchor = false
			anchoredFor = time.Time{}
			clockStart = time.Time{}
		}
		resolveClockStart := func(now, startedAt time.Time) time.Time {
			if startedAt.IsZero() {
				if !hasAnchor {
					clockStart = now
					anchoredFor = time.Time{}
					hasAnchor = true
				}
				return clockStart
			}
			if !hasAnchor || !anchoredFor.Equal(startedAt) {
				anchoredFor = startedAt
				hasAnchor = true
				if wallElapsed := time.Since(startedAt); wallElapsed >= 0 && wallElapsed < 24*time.Hour {
					clockStart = now.Add(-wallElapsed)
				} else if d := now.Sub(startedAt); d >= 0 && d < 24*time.Hour {
					clockStart = startedAt
				} else {
					clockStart = now
				}
			}
			return clockStart
		}
		var tickCompacting func()
		tickCompacting = func() {
			stopTick()
			if !isCompactingPeek() {
				resetAnchor()
				compactingElapsed.Set("")
				return
			}
			now := nowFn()
			startedAt := time.Time{}
			if state != nil && state.CompactingStartedAt != nil {
				startedAt = state.CompactingStartedAt.Peek()
			}
			start := resolveClockStart(now, startedAt)
			elapsed := now.Sub(start)
			if elapsed < 0 {
				elapsed = 0
			}
			compactingElapsed.Set(formatLiveReasoningElapsed(elapsed))
			if c == nil {
				return
			}
			next := time.Second - (elapsed % time.Second)
			if next < 50*time.Millisecond {
				next = time.Second
			}
			cancelTick = c.After(next, func() {
				cancelTick = nil
				if isCompactingPeek() {
					tickCompacting()
				}
			})
		}
		ui.Watch(isCompacting, func(active, _ bool) {
			if active {
				tickCompacting()
			} else {
				stopTick()
				resetAnchor()
				compactingElapsed.Set("")
			}
		})
		compactingStartedAt := func() time.Time {
			if state == nil || state.CompactingStartedAt == nil {
				return time.Time{}
			}
			return state.CompactingStartedAt.Get()
		}
		ui.Watch(compactingStartedAt, func(_, _ time.Time) {
			if isCompactingPeek() {
				tickCompacting()
			}
		})
		if isCompactingPeek() {
			tickCompacting()
		}
		ui.OnCleanup(stopTick)

		ui.Row().Role(ui.RoleStatus).Label("Turn activity").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(stepRowIconGap),
			s.Padding(6, 0, 8, 0),
			s.NoShrink(true),
			activityLineMotion,
		).Children(func() {
			ui.Dynamic(func() {
				rct := resolveChatTokens(t, state.FontScale.Get())
				active := isActive()
				renderStepIconSlot(rct, func() {
					if isCompacting() {
						renderCompactingLoader(compactingLoaderSize(rct), rct)
					} else if !active {
						renderStatusDot(6, rct.HintInk)
					} else if ic := activeToolIcon.Get(); ic == icons.Search || ic == icons.Terminal {
						renderStepToolIcon(ic, rct, true, s.Color{})
					} else {
						renderActivityMatrixLoader(activityMatrixSize(rct), rct)
					}
				})
			})
			actEl := ui.Text(activityText.Get).Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					ink := rct.BodyInk
					if isActive() {
						ink = rct.MutedInk
					}
					return s.Of(rct.sansStyle(rct.BodySize, s.Regular), s.TextColor(ink))
				}),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
			)
			bindTextShimmer(
				actEl,
				isActive,
				isActivePeek,
				func() (s.Color, float32) {
					return shimmerHi, shimmerIntensity
				},
			)
			ui.Show(func() bool { return isCompacting() && compactingElapsed.Get() != "" }, func() {
				ui.Text(compactingElapsed.Get).Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return s.Of(rct.tabularSansStyle(rct.CaptionSize, s.Regular), s.TextColor(rct.MutedInk))
					}),
					s.NoWrap(true),
					s.NoShrink(true),
				)
			})
		})
	})
}

func renderActivitySpinner(size float32, color, trackColor s.Color) {
	const (
		spinnerFPS   = float32(30)
		spinnerWidth = float32(1.75)
		sweepStep    = (math.Pi * 0.75) / 2.0
	)
	cosStep := math.Cos(sweepStep)
	sinStep := math.Sin(sweepStep)
	kFactor := (4.0 / 3.0) * math.Tan(sweepStep/4.0)
	var arc ui.Path
	box, hidden := animIconBox(size, true)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		cx := r.X + r.W/2
		cy := r.Y + r.H/2
		rad := min(r.W, r.H)/2 - 2
		if rad <= 0 {
			return
		}
		outerRad := rad + spinnerWidth*0.5
		p.Border(ui.Rect{
			X: cx - outerRad,
			Y: cy - outerRad,
			W: outerRad * 2,
			H: outerRad * 2,
		}, trackColor, spinnerWidth, outerRad)

		startAngle := -math.Pi / 2
		if !p.ReduceMotion() {
			phase := float64(p.Now().UnixMilli()%900) / 900.0
			startAngle += phase * 2 * math.Pi
			requestAnimFrame(p, r, hidden, spinnerFPS)
		}
		rf := float64(rad)
		c0, s0 := math.Cos(startAngle), math.Sin(startAngle)
		x0, y0 := float64(cx)+rf*c0, float64(cy)+rf*s0
		arc.Reset()
		arc.MoveTo(float32(x0), float32(y0))
		for range 2 {
			c1 := c0*cosStep - s0*sinStep
			s1 := s0*cosStep + c0*sinStep
			x1, y1 := float64(cx)+rf*c1, float64(cy)+rf*s1
			arc.CubeTo(
				float32(x0-kFactor*rf*s0), float32(y0+kFactor*rf*c0),
				float32(x1+kFactor*rf*s1), float32(y1-kFactor*rf*c1),
				float32(x1), float32(y1),
			)
			c0, s0, x0, y0 = c1, s1, x1, y1
		}
		p.StrokePath(&arc, spinnerWidth, color)
	})
}

func renderJumpToLatestButton(
	ct chatTokens,
	state *SessionState,
	list *ui.ListElement[*MessageRow, string],
	hasActivity ui.Reader[bool],
) {
	jumpBG := ct.PopoverBG.Alpha(0.92)
	if ct.IsLight {
		jumpBG = ct.PopoverBG.Alpha(0.88)
	}
	ui.Row().PassThrough(true).Style(
		s.Position(s.Absolute),
		s.Left(0),
		s.Right(0),
		s.ZIndex(5),
		s.Justify(s.Center),
		kit.FloatMotion(8),
		s.Dynamic(func() s.Attr {
			hasWorkers := HasDockWorkers(state.Workers.Get())
			act := hasActivity != nil && hasActivity.Get()
			bottom := float32(16)
			if hasWorkers {
				bottom = 52
			} else if act {
				bottom = 12
			}
			return s.Bottom(bottom)
		}),
	).Children(func() {
		jumpBtn := ui.Row().Role(ui.RoleButton).Label("Jump to latest").Tooltip(ct.Tokens.T(i18n.KeyChatJumpToLatest)).KeepFocus().Style(
			s.Size(32),
			s.Radius(ChatRadiusMD),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(jumpBG),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineStrong),
			s.TextColor(ct.MutedInk),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(ct.PopoverBG), s.TextColor(ct.StrongInk)),
			s.Pressed(s.Scale(0.95)),
			ct.popoverShadowAttr(),
			kit.ButtonPressMotion(),
			ct.focusRingAttr(),
		)
		jumpBtn.OnClick(func() {
			if state.FollowingEnd != nil {
				state.FollowingEnd.Set(true)
			}
			list.ScrollToEnd()
		})
		jumpBtn.Children(func() {
			icons.Render(icons.ArrowDown, 16)
		})
	})
}

func renderChatEmptyState(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	viewportSize ui.Reader[ui.Size],
) {
	ct := resolveChatTokens(t, state.FontScale.Peek())
	showLoadingCue := ui.NewSignal(false)
	bindDelayedBoolSignal(state.ModelsLoading, emptyLoadingDelay, showLoadingCue)

	ui.Column().Role(ui.RoleRegion).Label("Chat empty state").Style(
		s.Position(s.Absolute),
		s.Insets(0),
		s.ZIndex(2),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(24, 24, 48, 24),
		kit.ContentFadeMotion(),
	).Children(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(384),
			s.Align(s.Center),
			s.Gap(12),
		).Children(func() {
			ui.Dynamic(func() {
				rct := resolveChatTokens(t, state.FontScale.Get())
				curAgent := effectiveAgentID(state.AgentID.Get())
				heading := strings.TrimSpace(state.BotHomeName.Get())
				if heading == "" {
					heading = strings.TrimSpace(state.Title.Get())
				}
				if heading == "" {
					heading = t.T(i18n.KeyChatNewChat)
				}
				errTxt := strings.TrimSpace(state.ModelsError.Get())
				hasErr := errTxt != ""
				vh := float32(0)
				if viewportSize != nil {
					vh = viewportSize.Get().Height
				}
				showIcon := vh == 0 || vh >= emptyIconMinHeightPX

				if showIcon {
					iconBG := ct.SubtleFill
					iconFG := ct.MutedInk
					iconName := agentIconName(curAgent)
					if hasErr {
						iconBG = ct.ErrorTint
						iconFG = ct.ErrorInk
						iconName = icons.AlertTriangle
					}
					ui.Box().Style(
						s.Size(48),
						s.Radius(ChatRadiusLG),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Background(iconBG),
						s.BorderWidth(ct.BorderWidth),
						s.BorderColor(ct.HairlineSubtle),
						s.TextColor(iconFG),
					).Children(func() {
						icons.Render(iconName, 20)
					})
				}

				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
					ui.Text(heading).Style(
						rct.sansStyle(rct.BodySize+1, s.Medium),
						s.TextColor(ct.StrongInk),
						s.TextAlign(s.Center),
					)
					modelLbl := strings.TrimSpace(state.ModelLabel.Get())
					if modelLbl == "" || strings.EqualFold(modelLbl, "Default") {
						modelLbl = t.T(i18n.KeyCommonDefault)
					}
					sub := AgentDisplayName(curAgent) + " \u00b7 " + modelLbl
					subColor := ct.MutedInk
					if state.ModelsLoading.Get() {
						sub = t.Tf(i18n.KeyChatLoadingSModels, AgentDisplayName(curAgent))
					} else if hasErr {
						sub = errTxt
						subColor = ct.ErrorInk
					}
					ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(6)).Children(func() {
						if showLoadingCue.Get() {
							renderActivitySpinner(14, ct.MutedInk, ct.HairlineSubtle)
						}
						ui.Text(sub).Style(
							rct.sansStyle(rct.UISize, s.Regular),
							s.TextColor(subColor),
							s.TextAlign(s.Center),
						)
					})
				})

				if hasErr {
					switchBtn := ui.Row().Role(ui.RoleButton).Label("Open model selector").Focusable().KeepFocus().Style(
						s.Height(28),
						s.Padding(0, 12),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Gap(6),
						s.Radius(ChatRadiusSM),
						s.Background(ct.SecondaryFill),
						s.TextColor(ct.StrongInk),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.SecondaryHoverFill)),
						s.Pressed(s.Scale(0.97)),
						kit.ButtonPressMotion(),
						ct.focusRingAttr(),
					)
					switchBtn.OnClick(func() { openModelPicker(state, actions) })
					switchBtn.Children(func() {
						icons.Render(icons.Swap, 14)
						ui.Text(t.T(i18n.KeyChatSwitchCliOrModel)).Style(rct.sansStyle(rct.CaptionSize, s.Medium), s.NoWrap(true))
					})
				}
			})

			ui.Text(t.T(i18n.KeyChatEnterToSendFilesCommands)).Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return rct.sansStyle(rct.CaptionSize, s.Regular)
				}),
				s.TextColor(ct.HintInk),
				s.TextAlign(s.Center),
			)
		})
	})
}

func localizedTopLoadError(t kit.Tokens, msg string) string {
	if msg == "Couldn't load earlier messages." {
		return t.T(i18n.KeyChatTopLoadErrEarlier)
	}
	return msg
}

var recoveryStatusKeys = map[string]i18n.Key{
	"resumable": i18n.KeyChatRecoveryResumable,
	"failed":    i18n.KeyChatRecoveryFailed,
	"needs-you": i18n.KeyChatRecoveryNeedsYou,
}

func localizedRecoveryStatus(t kit.Tokens, status string) string {
	if key, ok := recoveryStatusKeys[status]; ok {
		return t.T(key)
	}
	return status
}

func activeFindMatchMessageID(res FindResult) string {
	if res.Total == 0 || res.ActiveIndex < 0 || res.ActiveIndex >= len(res.Matches) {
		return ""
	}
	return res.Matches[res.ActiveIndex].MessageID
}

func watchFindReveal(state *SessionState) {
	if state == nil || state.Find == nil {
		return
	}
	type findRevealSnap struct {
		open      bool
		query     string
		activeIdx int
		total     int
		msgID     string
	}
	syncActiveFindRow := func(open bool, res FindResult) {
		targetID := activeFindMatchMessageID(res)
		if targetID == "" {
			return
		}
		target := state.Row(targetID)
		if target == nil {
			for _, r := range state.Rows.Peek() {
				if r != nil && r.ID == targetID {
					target = r
					break
				}
			}
		}
		if target == nil {
			return
		}
		if target.Role == RoleUser {
			if open && !target.UserExpanded.Peek() {
				target.UserExpanded.Set(true)
			}
			return
		}
		for _, blk := range target.Tools.Peek() {
			if findResultMatchesBlock(res, target.ID, blk) {
				sig := state.DisclosureOpenSignal(toolBlockDisclosureKey(target, blk), true)
				if !sig.Peek() {
					sig.Set(true)
				}
			}
		}
	}
	syncActiveFindRow(state.Find.Open.Peek(), state.Find.Result.Peek())
	ui.Watch(func() findRevealSnap {
		open := state.Find.Open.Get()
		res := state.Find.Result.Get()
		return findRevealSnap{
			open:      open,
			query:     res.Query,
			activeIdx: res.ActiveIndex,
			total:     res.Total,
			msgID:     activeFindMatchMessageID(res),
		}
	}, func(snap, _ findRevealSnap) {
		if snap.msgID != "" {
			syncActiveFindRow(snap.open, state.Find.Result.Peek())
		}
	})
}
