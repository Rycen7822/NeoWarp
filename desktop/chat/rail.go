package chat

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	MessageRailMinWidthPX  float32 = 512
	ShortChatRailThreshold         = 12
	MaxVisibleRailTicks            = 24
	railCloseGrace                 = 140 * time.Millisecond
	railJumpListMaxH       float32 = 280
	railJumpRowH           float32 = 28
	railJumpRowGap         float32 = 1
	railJumpRowStride      float32 = railJumpRowH + railJumpRowGap
)

var railTickMotionAttr = ui.Animate(&ui.Transition{
	Colors:    true,
	Width:     true,
	Animation: ui.Animation{Duration: 140 * time.Millisecond, Ease: kit.EaseOut},
})

type OutlineEntry struct {
	MessageID     string
	Sequence      int64
	Role          Role
	Title         string
	Preview       string
	CreatedAtUnix int64
}

func NewOutlineEntry(messageID string, seq int64, role Role, rawText string, createdAt time.Time) OutlineEntry {
	txt := stripMarkdownForPreview(strings.TrimSpace(rawText))
	title := firstSnippetLines(txt, 1)
	if title == "" {
		title = "Message " + messageID
	}
	var createdUnix int64
	if !createdAt.IsZero() {
		createdUnix = createdAt.UTC().Unix()
	}
	return OutlineEntry{
		MessageID:     messageID,
		Sequence:      seq,
		Role:          role,
		Title:         title,
		Preview:       txt,
		CreatedAtUnix: createdUnix,
	}
}

func outlineEntryFromUserRow(r *MessageRow, seq int64) OutlineEntry {
	raw := r.Text.Peek()
	var createdUnix int64
	if !r.CreatedAt.IsZero() {
		createdUnix = r.CreatedAt.UTC().Unix()
	}
	r.textMu.Lock()
	if r.outlineCached && r.outlineSource == raw {
		title := r.outlineTitle
		prev := r.outlinePreview
		r.textMu.Unlock()
		return OutlineEntry{
			MessageID:     r.ID,
			Sequence:      seq,
			Role:          r.Role,
			Title:         title,
			Preview:       prev,
			CreatedAtUnix: createdUnix,
		}
	}
	r.textMu.Unlock()

	ent := NewOutlineEntry(r.ID, seq, r.Role, raw, r.CreatedAt)
	r.textMu.Lock()
	r.outlineSource = raw
	r.outlineTitle = ent.Title
	r.outlinePreview = ent.Preview
	r.outlineCached = true
	r.textMu.Unlock()
	return ent
}

// EffectiveOutline returns cached outline entries, or derives them from loaded user rows.
func EffectiveOutline(state *SessionState) []OutlineEntry {
	if state == nil {
		return nil
	}
	if cached := state.Outline.Get(); len(cached) > 0 {
		return cached
	}
	rows := state.Rows.Get()
	var out []OutlineEntry
	var seq int64
	for _, r := range rows {
		if r == nil || r.Role != RoleUser {
			continue
		}
		seq++
		out = append(out, outlineEntryFromUserRow(r, seq))
	}
	return out
}

func RailStepIndex(key ui.Key, index, count int) (int, bool) {
	if count <= 0 {
		return 0, false
	}
	switch key {
	case ui.KeyUp:
		if index <= 0 {
			return 0, true
		}
		return index - 1, true
	case ui.KeyDown:
		if index >= count-1 {
			return count - 1, true
		}
		return index + 1, true
	case ui.KeyHome:
		return 0, true
	case ui.KeyEnd:
		return count - 1, true
	default:
		return index, false
	}
}

// SelectRailTicks down-samples entries to at most maxTicks, preserving first, last, and activeIdx.
func SelectRailTicks(entries []OutlineEntry, activeIdx, maxTicks int) []int {
	n := len(entries)
	if n == 0 {
		return nil
	}
	if maxTicks <= 0 || n <= maxTicks {
		out := make([]int, n)
		for i := range n {
			out[i] = i
		}
		return out
	}
	if maxTicks == 1 {
		if activeIdx >= 0 && activeIdx < n {
			return []int{activeIdx}
		}
		return []int{0}
	}
	out := make([]int, 0, maxTicks)
	seen := make(map[int]bool, maxTicks)
	step := float64(n-1) / float64(maxTicks-1)
	for i := 0; i < maxTicks; i++ {
		idx := int(float64(i)*step + 0.5)
		if idx >= n {
			idx = n - 1
		}
		if !seen[idx] {
			seen[idx] = true
			out = append(out, idx)
		}
	}
	if activeIdx >= 0 && activeIdx < n && !seen[activeIdx] {
		if len(out) < maxTicks {
			out = append(out, activeIdx)
			slices.Sort(out)
		} else if len(out) >= 3 {
			bestPos := 1
			bestDist := absInt(out[1] - activeIdx)
			for pos := 2; pos < len(out)-1; pos++ {
				if d := absInt(out[pos] - activeIdx); d < bestDist {
					bestDist = d
					bestPos = pos
				}
			}
			out[bestPos] = activeIdx
			slices.Sort(out)
		}
	}
	return out
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func shouldShowMessageRail(state *SessionState, width float32) bool {
	if state == nil || width < MessageRailMinWidthPX {
		return false
	}
	if len(state.Outline.Get()) > 0 {
		return true
	}
	for _, r := range state.Rows.Get() {
		if r != nil && r.Role == RoleUser {
			return true
		}
	}
	return false
}

func RenderMessageRail(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	containerWidth ui.Reader[float32],
) {
	renderMessageRail(t, state, actions, containerWidth, nil, nil)
}

func renderMessageRail(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	containerWidth ui.Reader[float32],
	altDownTrigger *ui.Signal[uint64],
	dismissOut *func() bool,
) {
	if state == nil {
		return
	}
	ct := resolveChatTokens(t, state.FontScale.Peek())
	ctx := ui.Current()
	focusedIdx := ui.NewSignal(0)
	hoveredIdx := ui.NewSignal(-1)
	previewOpen := ui.NewSignal(false)
	jumpListOpen := ui.NewSignal(false)
	jumpListKeyboardOpen := ui.NewSignal(false)
	jumpListFocusRev := ui.NewSignal(uint64(0))
	railHovered := ui.NewSignal(false)
	panelHovered := ui.NewSignal(false)
	railFocused := ui.NewSignal(false)
	filterFocused := ui.NewSignal(false)
	searchQuery := ui.NewSignal("")
	filterSelected := ui.NewSignal(0)
	filterSelectedSel := ui.NewSelector(filterSelected)
	jumpListScroll := ui.NewScrollState()
	railKeyStep := ui.NewSignal(false)
	var jumpHoldID string
	var jumpHoldCancel func()
	clearJumpHold := func() {
		jumpHoldID = ""
		if jumpHoldCancel != nil {
			jumpHoldCancel()
			jumpHoldCancel = nil
		}
	}
	ui.OnCleanup(clearJumpHold)

	var closeCancel func()
	cancelClose := func() {
		if closeCancel != nil {
			closeCancel()
			closeCancel = nil
		}
	}
	closeIfIdle := func() {
		if !railHovered.Peek() && !panelHovered.Peek() && !railFocused.Peek() && !filterFocused.Peek() {
			previewOpen.Set(false)
			jumpListOpen.Set(false)
		}
	}
	scheduleClose := func() {
		cancelClose()
		if ctx == nil {
			closeIfIdle()
			return
		}
		closeCancel = ctx.After(railCloseGrace, func() {
			closeCancel = nil
			closeIfIdle()
		})
	}
	onPanelHover := func(in bool) {
		panelHovered.Set(in)
		if in {
			cancelClose()
			return
		}
		scheduleClose()
	}
	ui.OnCleanup(cancelClose)

	outline := ui.NewMemoFunc(func() []OutlineEntry {
		return EffectiveOutline(state)
	}, slices.Equal)

	showRail := ui.NewMemo(func() bool {
		if containerWidth != nil && containerWidth.Get() < MessageRailMinWidthPX {
			return false
		}
		return len(outline.Get()) >= 1
	})

	railExpanded := ui.NewMemo(func() bool {
		return railHovered.Get() || railFocused.Get() || previewOpen.Get() || jumpListOpen.Get()
	})

	activeAnchorIdx := func(entries []OutlineEntry) int {
		if len(entries) == 0 {
			return 0
		}
		if hov := hoveredIdx.Peek(); hov >= 0 && hov < len(entries) {
			return hov
		}
		if activeID := state.ActiveOutlineID.Peek(); activeID != "" {
			for i, e := range entries {
				if e.MessageID == activeID {
					return i
				}
			}
		}
		return min(max(focusedIdx.Peek(), 0), len(entries)-1)
	}

	syncJumpListToOutlineIdx := func(targetOutlineIdx int) {
		entries := outline.Peek()
		if len(entries) == 0 {
			filterSelected.Set(0)
			jumpListScroll.ScrollTo(0, 0)
			return
		}
		lowQ := strings.ToLower(strings.TrimSpace(searchQuery.Peek()))
		var pos, count int
		if lowQ == "" {
			count = len(entries)
			pos = min(max(targetOutlineIdx, 0), count-1)
		} else {
			matched := filteredRailIndices(entries, lowQ)
			count = len(matched)
			pos = jumpListMatchPos(matched, targetOutlineIdx)
		}
		if filterSelected.Peek() != pos {
			filterSelected.Set(pos)
		}
		jumpListScroll.ScrollTo(0, jumpListCenteredScrollY(pos, count, railJumpListMaxH))
	}

	openOverlay := func(longMode bool) {
		cancelClose()
		if !longMode {
			jumpListKeyboardOpen.Set(false)
		}
		previewOpen.Set(!longMode)
		jumpListOpen.Set(longMode)
	}
	openJumpListKeyboard := func() {
		cancelClose()
		jumpListKeyboardOpen.Set(true)
		jumpListFocusRev.Set(jumpListFocusRev.Peek() + 1)
		previewOpen.Set(false)
		jumpListOpen.Set(true)
		syncJumpListToOutlineIdx(activeAnchorIdx(outline.Peek()))
	}
	closeOverlays := func() {
		cancelClose()
		jumpListKeyboardOpen.Set(false)
		filterFocused.Set(false)
		previewOpen.Set(false)
		jumpListOpen.Set(false)
	}
	if dismissOut != nil {
		*dismissOut = func() bool {
			if !previewOpen.Peek() && !jumpListOpen.Peek() {
				return false
			}
			closeOverlays()
			return true
		}
		ui.OnCleanup(func() {
			*dismissOut = nil
		})
	}

	jumpTo := func(ent OutlineEntry) {
		clearJumpHold()
		jumpHoldID = ent.MessageID
		if ctx != nil {
			jumpHoldCancel = ctx.After(450*time.Millisecond, func() {
				jumpHoldCancel = nil
				jumpHoldID = ""
			})
		}
		state.ActiveOutlineID.Set(ent.MessageID)
		if state.LandedRowID != nil {
			state.LandedRowID.Set(ent.MessageID)
		}
		if !state.RevealRow(ent.MessageID) && actions != nil {
			actions.JumpToOutline(ent)
		}
	}

	type railScrollSnap struct {
		y            float32
		maxY         float32
		scrolling    bool
		atEnd        bool
		followingEnd bool
		rowCount     int
		outlineLen   int
		lastOutline  string
	}
	ui.Watch(func() railScrollSnap {
		entries := outline.Get()
		lastID := ""
		if len(entries) > 0 {
			lastID = entries[len(entries)-1].MessageID
		}
		var y, maxY float32
		var scrolling bool
		if state.Scroll != nil {
			y = state.Scroll.Y()
			maxY = state.Scroll.MaxY()
			scrolling = state.Scroll.Scrolling()
		}
		atEnd := false
		if list := state.listRef.Load(); list != nil {
			atEnd = list.AtEnd()
		}
		following := true
		if state.FollowingEnd != nil {
			following = state.FollowingEnd.Get()
		}
		return railScrollSnap{
			y:            y,
			maxY:         maxY,
			scrolling:    scrolling,
			atEnd:        atEnd,
			followingEnd: following,
			rowCount:     len(state.Rows.Get()),
			outlineLen:   len(entries),
			lastOutline:  lastID,
		}
	}, func(snap, prev railScrollSnap) {
		if snap.outlineLen == 0 || snap.rowCount == 0 || snap.scrolling {
			return
		}
		if railKeyStep.Peek() && snap.y == prev.y && snap.rowCount == prev.rowCount {
			return
		}
		entries := outline.Peek()
		idx := resolveActiveOutlineIndex(state, entries, snap.atEnd, snap.y, snap.maxY, snap.followingEnd)
		if idx < 0 || idx >= len(entries) {
			return
		}
		if jumpHoldID != "" {
			if entries[idx].MessageID == jumpHoldID {
				clearJumpHold()
			} else {
				return
			}
		}
		if focusedIdx.Peek() != idx {
			focusedIdx.Set(idx)
		}
		if state.ActiveOutlineID != nil && state.ActiveOutlineID.Peek() != entries[idx].MessageID {
			state.ActiveOutlineID.Set(entries[idx].MessageID)
		}
	})

	ui.Watch(searchQuery.Get, func(q, _ string) {
		if strings.TrimSpace(q) != "" {
			if filterSelected.Peek() != 0 {
				filterSelected.Set(0)
			}
			jumpListScroll.ScrollTo(0, 0)
			return
		}
		if jumpListOpen.Peek() {
			syncJumpListToOutlineIdx(activeAnchorIdx(outline.Peek()))
		} else if filterSelected.Peek() != 0 {
			filterSelected.Set(0)
		}
	})

	ui.Watch(state.ActiveOutlineID.Get, func(activeID, _ string) {
		if activeID == "" {
			return
		}
		for i, e := range outline.Peek() {
			if e.MessageID == activeID {
				if focusedIdx.Peek() != i {
					focusedIdx.Set(i)
				}
				return
			}
		}
	})

	ui.Watch(func() bool {
		return len(outline.Get()) > ShortChatRailThreshold
	}, func(longMode, _ bool) {
		if longMode {
			if previewOpen.Peek() {
				previewOpen.Set(false)
			}
		} else if jumpListOpen.Peek() {
			jumpListOpen.Set(false)
		}
	})

	ui.Watch(showRail.Get, func(visible, _ bool) {
		if visible {
			return
		}
		closeOverlays()
		railHovered.Set(false)
		panelHovered.Set(false)
		railFocused.Set(false)
		hoveredIdx.Set(-1)
		railKeyStep.Set(false)
	})

	ui.Watch(jumpListOpen.Get, func(open, _ bool) {
		if !open {
			jumpListKeyboardOpen.Set(false)
			filterFocused.Set(false)
			filterSelected.Set(0)
			if searchQuery.Peek() != "" {
				searchQuery.Set("")
			}
		}
	})

	if altDownTrigger != nil {
		ui.Watch(altDownTrigger.Get, func(v, prev uint64) {
			if v == 0 || v == prev {
				return
			}
			if !showRail.Peek() || len(outline.Peek()) == 0 {
				return
			}
			openJumpListKeyboard()
		})
	}

	focusedSel := ui.NewSelector(focusedIdx)
	hoveredSel := ui.NewSelector(hoveredIdx)
	tickStyleExpActive := s.Of(s.Width(20), s.Background(ct.FgBase))
	tickStyleExpIdle := s.Of(s.Width(12), s.Background(ct.FgBase.Alpha(0.50)))
	tickStyleColActive := s.Of(s.Width(10), s.Background(ct.FgBase.Alpha(0.30)))
	tickStyleColIdle := s.Of(s.Width(8), s.Background(ct.FgBase.Alpha(0.18)))
	tickStyleExpActiveAnim := s.Of(railTickMotionAttr, tickStyleExpActive)
	tickStyleExpIdleAnim := s.Of(railTickMotionAttr, tickStyleExpIdle)
	tickStyleColActiveAnim := s.Of(railTickMotionAttr, tickStyleColActive)
	tickStyleColIdleAnim := s.Of(railTickMotionAttr, tickStyleColIdle)
	tickHitStyle := s.Of(
		s.Width(24),
		s.Height(11),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Background(s.Transparent),
		s.Cursor(s.CursorPointer),
	)
	tickBarStaticStyle := s.Of(s.Height(2), s.Radius(1))

	type railTickItem struct {
		idx   int
		msgID string
	}

	ui.Show(showRail, func() {
		railHost := ui.Column().PassThrough(true).Style(
			s.Position(s.Absolute),
			s.Top(0),
			s.Bottom(0),
			s.Right(10),
			s.ZIndex(4),
			s.Justify(s.Center),
			s.Align(s.End),
		)
		hostSize := railHost.Size()
		maxTicksMemo := ui.NewMemo(func() int {
			maxTicks := MaxVisibleRailTicks
			if h := hostSize.Get().Height; h > 0 {
				adaptive := min(max(int(h*0.7/11), 3), MaxVisibleRailTicks)
				maxTicks = min(adaptive, MaxVisibleRailTicks)
			}
			return maxTicks
		})
		isLongRail := func(count int) bool {
			return count > ShortChatRailThreshold || count > maxTicksMemo.Peek()
		}
		tickItemsMemo := ui.NewMemoFunc(func() []railTickItem {
			entries := outline.Get()
			if len(entries) == 0 {
				return nil
			}
			maxTicks := maxTicksMemo.Get()
			curIdx := 0
			if len(entries) > maxTicks {
				curIdx = min(max(focusedIdx.Get(), 0), len(entries)-1)
			}
			indices := SelectRailTicks(entries, curIdx, maxTicks)
			items := make([]railTickItem, len(indices))
			for i, idx := range indices {
				items[i] = railTickItem{idx: idx, msgID: entries[idx].MessageID}
			}
			return items
		}, slices.Equal)

		railHost.Children(func() {
			rail := ui.Column().Role(ui.RoleRegion).Label("Message rail").Focusable().Style(
				s.Width(24),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(0),
				s.Padding(4, 0),
				s.Background(s.Transparent),
			)
			rail.OnScroll(func(ev ui.ScrollEvent) bool {
				clearJumpHold()
				if list := state.listRef.Load(); list != nil && ev.DY != 0 {
					return list.ScrollBy(ev.DY)
				}
				return false
			})
			rail.OnFocus(func(in bool) {
				railFocused.Set(in)
				if !in && !railHovered.Peek() && !panelHovered.Peek() {
					scheduleClose()
				}
			})
			rail.OnHover(func(in bool) {
				railHovered.Set(in)
				if in {
					cancelClose()
					if isLongRail(len(outline.Peek())) {
						wasOpen := jumpListOpen.Peek()
						openOverlay(true)
						if !wasOpen {
							syncJumpListToOutlineIdx(activeAnchorIdx(outline.Peek()))
						}
					}
					return
				}
				hoveredIdx.Set(-1)
				scheduleClose()
			})

			rail.OnKey(func(ev ui.KeyEvent) bool {
				entries := outline.Peek()
				if len(entries) == 0 {
					return false
				}
				if ev.Mods == ui.Alt && ev.Key == ui.KeyDown {
					openJumpListKeyboard()
					return true
				}
				cur := min(max(focusedIdx.Peek(), 0), len(entries)-1)
				if next, ok := RailStepIndex(ev.Key, cur, len(entries)); ok {
					railKeyStep.Set(true)
					hoveredIdx.Set(-1)
					focusedIdx.Set(next)
					longMode := isLongRail(len(entries))
					openOverlay(longMode)
					if longMode {
						syncJumpListToOutlineIdx(next)
					}
					return true
				}
				switch ev.Key {
				case ui.KeyEnter:
					railKeyStep.Set(false)
					jumpTo(entries[cur])
					closeOverlays()
					return true
				case ui.KeyEscape:
					railKeyStep.Set(false)
					closeOverlays()
					return true
				}
				return false
			})

			rail.Children(func() {
				ui.For(tickItemsMemo, func(it railTickItem) railTickItem { return it }, func(it railTickItem) {
					tickIdx := it.idx
					tickHit := ui.Row().Role(ui.RoleButton).Label("Rail item " + it.msgID).
						AccessSelected(func() bool {
							return focusedSel.Is(tickIdx)
						}).Style(tickHitStyle)
					tickHit.OnHover(func(in bool) {
						if !in {
							return
						}
						cancelClose()
						railKeyStep.Set(false)
						hoveredIdx.Set(tickIdx)
						longMode := isLongRail(len(outline.Peek()))
						openOverlay(longMode)
						if longMode {
							syncJumpListToOutlineIdx(tickIdx)
						}
					})
					tickHit.OnClick(func() {
						entries := outline.Peek()
						if tickIdx < 0 || tickIdx >= len(entries) {
							return
						}
						railKeyStep.Set(false)
						focusedIdx.Set(tickIdx)
						jumpTo(entries[tickIdx])
						closeOverlays()
					})
					tickHit.Children(func() {
						ui.Box().Label("Rail tick "+it.msgID).Style(
							tickBarStaticStyle,
							s.Dynamic(func() s.Attr {
								noAnim := railKeyStep.Get()
								exp := railExpanded.Get()
								active := focusedSel.Is(tickIdx) || hoveredSel.Is(tickIdx)
								if exp {
									if active {
										if noAnim {
											return tickStyleExpActive
										}
										return tickStyleExpActiveAnim
									}
									if noAnim {
										return tickStyleExpIdle
									}
									return tickStyleExpIdleAnim
								}
								if active {
									if noAnim {
										return tickStyleColActive
									}
									return tickStyleColActiveAnim
								}
								if noAnim {
									return tickStyleColIdle
								}
								return tickStyleColIdleAnim
							}),
						)
					})
				})
			})

			ui.Show(previewOpen, func() {
				ui.AttachTo(rail, ui.Placement{Side: ui.SideLeft, Align: s.Center, Offset: 8}, func(panel ui.Element) {
					panelAttrs := ct.popoverCardMotionStyle(288, 288, ui.SideLeft, s.Center)
					panelAttrs = append(panelAttrs, s.MaxWidth(s.Percent(88)), s.Padding(10, 12), s.Gap(6), s.Cursor(s.CursorPointer))
					panel.Role(ui.RoleStatus).Label("Rail preview").KeepFocus().
						OnPressOutside(func() { previewOpen.Set(false) }).
						OnHover(onPanelHover).
						OnClick(func() {
							entries := outline.Peek()
							if len(entries) == 0 {
								return
							}
							idx := hoveredIdx.Peek()
							if idx < 0 || idx >= len(entries) {
								idx = min(max(focusedIdx.Peek(), 0), len(entries)-1)
							}
							focusedIdx.Set(idx)
							jumpTo(entries[idx])
							closeOverlays()
						}).
						Style(panelAttrs...)

					ui.Dynamic(func() {
						entries := outline.Get()
						if len(entries) == 0 {
							return
						}
						idx := hoveredIdx.Get()
						if idx < 0 || idx >= len(entries) {
							idx = min(max(focusedIdx.Get(), 0), len(entries)-1)
						}
						ent := entries[idx]
						rct := resolveChatTokens(t, state.FontScale.Get())

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
							ui.Text(fmt.Sprintf("%d / %d", idx+1, len(entries))).Style(
								rct.tabularSansStyle(rct.MicroSize, s.Medium),
								s.TextColor(ct.HintInk),
							)
							if ts := findEntryTimestamp(t, state, ent); ts != "" {
								ui.Text(ts).Style(
									rct.tabularSansStyle(rct.MicroSize, s.Regular),
									s.TextColor(ct.HintInk),
								)
							}
						})

						promptTxt := firstSnippetLines(stripMarkdownForPreview(strings.TrimSpace(ent.Preview)), 2)
						if promptTxt == "" {
							promptTxt = stripMarkdownForPreview(ent.Title)
						}
						ui.Text(promptTxt).Style(
							rct.sansStyle(rct.UISize, s.Medium),
							s.TextColor(ct.StrongInk),
							s.MaxLines(2),
						)

						if reply := findReplyExcerpt(state, ent); reply != "" {
							ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(ct.HairlineSubtle))
							ui.Text(reply).Style(
								rct.sansStyle(rct.CaptionSize, s.Regular),
								s.TextColor(ct.MutedInk),
								s.MaxLines(2),
							)
						}
					})
				})
			})

			ui.Show(jumpListOpen, func() {
				ui.AttachTo(rail, ui.Placement{Side: ui.SideLeft, Align: s.Center, Offset: 8}, func(panel ui.Element) {
					panelAttrs := ct.popoverCardMotionStyle(300, 300, ui.SideLeft, s.Center)
					panelAttrs = append(panelAttrs, s.MaxWidth(s.Percent(88)), s.Padding(6), s.Gap(4), s.MaxHeight(340))
					handleJumpListKey := func(key ui.Key, mods ui.Modifiers) bool {
						if mods != 0 {
							return false
						}
						entries := outline.Peek()
						lowQ := strings.ToLower(strings.TrimSpace(searchQuery.Peek()))
						matched := filteredRailIndices(entries, lowQ)
						switch key {
						case ui.KeyEscape:
							if searchQuery.Peek() != "" {
								searchQuery.Set("")
								return true
							}
							jumpListOpen.Set(false)
							return true
						case ui.KeyDown:
							if len(matched) == 0 {
								return true
							}
							next := (filterSelected.Peek() + 1) % len(matched)
							filterSelected.Set(next)
							if ty, ok := jumpListNearestScrollY(next, len(matched), jumpListScroll.Y(), railJumpListMaxH); ok {
								jumpListScroll.ScrollTo(0, ty)
							}
							return true
						case ui.KeyUp:
							if len(matched) == 0 {
								return true
							}
							next := filterSelected.Peek() - 1
							if next < 0 {
								next = len(matched) - 1
							}
							filterSelected.Set(next)
							if ty, ok := jumpListNearestScrollY(next, len(matched), jumpListScroll.Y(), railJumpListMaxH); ok {
								jumpListScroll.ScrollTo(0, ty)
							}
							return true
						case ui.KeyEnter:
							if len(matched) == 0 {
								return true
							}
							selPos := min(max(filterSelected.Peek(), 0), len(matched)-1)
							origIdx := matched[selPos]
							focusedIdx.Set(origIdx)
							closeOverlays()
							jumpTo(entries[origIdx])
							return true
						}
						return false
					}
					panel.Role(ui.RoleDialog).Label("Rail jump list").
						OnPressOutside(func() { jumpListOpen.Set(false) }).
						OnHover(onPanelHover).
						OnKey(func(ev ui.KeyEvent) bool {
							return handleJumpListKey(ev.Key, ev.Mods)
						}).
						Style(panelAttrs...)

					ui.Row().Style(
						s.Width(s.Fill),
						s.Height(28),
						s.Align(s.Center),
						s.Gap(6),
						s.Padding(0, 6),
						s.BorderWidth(0, 0, ct.BorderWidth, 0),
						s.BorderColor(ct.HairlineSubtle),
					).Children(func() {
						in := ui.TextInput(searchQuery).Placeholder(t.T(i18n.KeyChatJumpToMessage2))
						in.Label("Filter rail messages").FocusRing(false).Style(
							s.Dynamic(func() s.Attr {
								rct := resolveChatTokens(t, state.FontScale.Get())
								return rct.sansStyle(rct.UISize, s.Regular)
							}),
							s.Grow(1),
							s.MinWidth(0),
							s.Background(s.Transparent),
							s.BorderWidth(0),
							s.Padding(0),
							s.TextColor(ct.StrongInk),
						)
						in.OnFocus(func(focused bool) {
							filterFocused.Set(focused)
						})
						in.OnTextKey(func(k ui.TextKey) bool {
							return handleJumpListKey(k.Key, k.Mods)
						})
						if jumpListKeyboardOpen.Peek() {
							in.Focus()
						}
						ui.Watch(jumpListFocusRev.Get, func(rev, prev uint64) {
							if rev != prev && jumpListKeyboardOpen.Peek() {
								in.Focus()
							}
						})
						ui.Text(func() string {
							q := strings.ToLower(strings.TrimSpace(searchQuery.Get()))
							entries := outline.Get()
							if q == "" {
								return fmt.Sprintf("%d", len(entries))
							}
							return fmt.Sprintf("%d/%d", len(filteredRailIndices(entries, q)), len(entries))
						}).Style(
							s.Dynamic(func() s.Attr {
								rct := resolveChatTokens(t, state.FontScale.Get())
								return rct.tabularSansStyle(rct.MicroSize, s.Regular)
							}),
							s.TextColor(ct.HintInk),
							s.NoWrap(true),
							s.NoShrink(true),
						)
					})

					ui.Column().TrackScroll(jumpListScroll).Style(
						s.Width(s.Fill),
						s.MaxHeight(railJumpListMaxH),
						s.Overflow(s.Scroll),
						s.Gap(railJumpRowGap),
					).Children(func() {
						ui.Dynamic(func() {
							q := strings.TrimSpace(searchQuery.Get())
							lowQ := strings.ToLower(q)
							entries := outline.Get()
							matched := filteredRailIndices(entries, lowQ)
							curIdx := min(max(focusedIdx.Get(), 0), max(len(entries)-1, 0))
							activeID := state.ActiveOutlineID.Get()
							rct := resolveChatTokens(t, state.FontScale.Get())

							for pos, origIdx := range matched {
								ent := entries[origIdx]
								idx := origIdx
								matchPos := pos
								isCurrent := (activeID != "" && ent.MessageID == activeID) || (activeID == "" && idx == curIdx)
								btn := ui.Row().Role(ui.RoleButton).Label("Jump "+ent.MessageID).Focusable().Style(
									s.Width(s.Fill),
									s.Height(railJumpRowH),
									s.Align(s.Center),
									s.Gap(6),
									s.Padding(0, 8, 0, 4),
									s.Radius(ChatRadiusSM),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(ct.HoverBG)),
									ct.focusRingAttr(),
									s.Dynamic(func() s.Attr {
										if filterSelectedSel.Is(matchPos) {
											return s.Background(ct.ActiveBG)
										}
										if isCurrent {
											return s.Background(ct.SubtleFill)
										}
										return s.Background(s.Transparent)
									}),
								)
								btn.OnClick(func() {
									focusedIdx.Set(idx)
									closeOverlays()
									jumpTo(ent)
								})
								rowInk := ct.BodyInk
								barColor := s.Transparent
								if isCurrent {
									rowInk = ct.StrongInk
									barColor = ct.StrongInk
								}
								title := stripMarkdownForPreview(ent.Title)
								btn.Children(func() {
									ui.Box().Style(
										s.Width(3),
										s.Height(14),
										s.Radius(1.5),
										s.Background(barColor),
										s.NoShrink(true),
									)
									ui.Text(fmt.Sprintf("%d", idx+1)).Style(
										rct.tabularSansStyle(rct.MicroSize, s.Regular),
										s.TextColor(ct.HintInk),
										s.MinWidth(14),
										s.NoWrap(true),
										s.NoShrink(true),
									)
									if lowQ == "" {
										ui.Text(title).Style(
											rct.sansStyle(rct.CaptionSize, s.Regular),
											s.TextColor(rowInk),
											s.Grow(1),
											s.MinWidth(0),
											s.SingleLine(true),
										)
									} else {
										ui.Spans(highlightFilterSpans(title, lowQ, rct, rowInk)).Style(
											s.Grow(1),
											s.MinWidth(0),
											s.SingleLine(true),
										)
									}
									if ts := findEntryTimestamp(t, state, ent); ts != "" {
										ui.Text(ts).Style(
											rct.tabularSansStyle(rct.MicroSize, s.Regular),
											s.TextColor(ct.HintInk),
											s.NoWrap(true),
											s.NoShrink(true),
										)
									}
								})
							}
						})
					})
				})
			})
		})
	})
}

func railEntryMatches(entry OutlineEntry, queryLower string) bool {
	return strings.Contains(strings.ToLower(entry.Title+" "+entry.Preview), queryLower)
}

func filteredRailIndices(entries []OutlineEntry, queryLower string) []int {
	out := make([]int, 0, len(entries))
	for i, e := range entries {
		if queryLower == "" || railEntryMatches(e, queryLower) {
			out = append(out, i)
		}
	}
	return out
}

func jumpListMatchPos(matched []int, targetOutlineIdx int) int {
	if len(matched) == 0 || targetOutlineIdx < 0 {
		return 0
	}
	pos, found := slices.BinarySearch(matched, targetOutlineIdx)
	if found {
		return pos
	}
	if pos == 0 {
		return 0
	}
	if pos >= len(matched) {
		return len(matched) - 1
	}
	if targetOutlineIdx-matched[pos-1] <= matched[pos]-targetOutlineIdx {
		return pos - 1
	}
	return pos
}

func jumpListCenteredScrollY(pos, count int, viewH float32) float32 {
	if count <= 0 || pos <= 0 {
		return 0
	}
	if viewH <= 0 {
		viewH = railJumpListMaxH
	}
	contentH := float32(count)*railJumpRowStride - railJumpRowGap
	maxY := max(contentH-viewH, 0)
	if maxY <= 0 {
		return 0
	}
	centerY := float32(pos)*railJumpRowStride + railJumpRowH/2 - viewH/2
	return min(max(centerY, 0), maxY)
}

func jumpListNearestScrollY(pos, count int, curY, viewH float32) (float32, bool) {
	if count <= 0 {
		return 0, false
	}
	if viewH <= 0 {
		viewH = railJumpListMaxH
	}
	contentH := float32(count)*railJumpRowStride - railJumpRowGap
	maxY := max(contentH-viewH, 0)
	rowTop := float32(pos) * railJumpRowStride
	rowBottom := rowTop + railJumpRowH
	if rowTop < curY {
		return min(max(rowTop, 0), maxY), true
	}
	if rowBottom > curY+viewH {
		return min(max(rowBottom-viewH, 0), maxY), true
	}
	return curY, false
}

func resolveActiveOutlineIndex(
	state *SessionState,
	entries []OutlineEntry,
	atEnd bool,
	scrollY, maxY float32,
	followingEnd bool,
) int {
	if state == nil || len(entries) == 0 {
		return -1
	}
	rows := state.Rows.Peek()
	if len(rows) == 0 {
		return -1
	}
	if atEnd || (maxY > 0 && maxY-scrollY <= FollowRearmPX) || (maxY <= 0 && followingEnd) {
		return len(entries) - 1
	}
	anchorRowIdx := -1
	if list := state.listRef.Load(); list != nil {
		first, last := list.Visible()
		if first >= 0 && last > first {
			if vis := state.visibleRowsSnapshot(); first < len(vis) && vis[first] != nil {
				if idx, ok := state.rowIndex(vis[first].ID); ok {
					anchorRowIdx = idx
				}
			} else {
				fold := ComputeTurnFold(rows, peekSetToMap(state.SettledTurns), peekSetToMap(state.ExpandedTurns))
				visIdx := 0
				for i, r := range rows {
					if isTranscriptRowHidden(r, fold, false) {
						continue
					}
					if visIdx == first {
						anchorRowIdx = i
						break
					}
					visIdx++
				}
			}
		}
	}
	if anchorRowIdx < 0 && maxY > 0 {
		frac := min(max(scrollY/maxY, 0), 1)
		anchorRowIdx = int(frac * float32(len(rows)-1))
	}
	if anchorRowIdx < 0 {
		return 0
	}
	best := -1
	firstLoadedIdx := -1
	firstLoadedPos := -1
	for i, ent := range entries {
		pos, ok := state.rowIndex(ent.MessageID)
		if !ok {
			continue
		}
		if firstLoadedIdx < 0 {
			firstLoadedIdx = i
			firstLoadedPos = pos
		}
		if pos <= anchorRowIdx {
			best = i
		} else {
			break
		}
	}
	if best >= 0 {
		return best
	}
	if firstLoadedIdx >= 0 {
		if anchorRowIdx < firstLoadedPos && firstLoadedIdx > 0 {
			return firstLoadedIdx - 1
		}
		return firstLoadedIdx
	}
	return 0
}

func stripMarkdownForPreview(raw string) string {
	if raw == "" {
		return ""
	}
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	inFence := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if trim == "" {
			continue
		}
		for strings.HasPrefix(trim, "#") {
			trim = strings.TrimLeft(trim[1:], " ")
		}
		for strings.HasPrefix(trim, ">") {
			trim = strings.TrimLeft(trim[1:], " ")
		}
		if len(trim) >= 2 && (trim[0] == '-' || trim[0] == '*' || trim[0] == '+') && trim[1] == ' ' {
			trim = strings.TrimSpace(trim[2:])
		}
		trim = stripInlineMarkdownLinks(trim)
		trim = strings.ReplaceAll(trim, "**", "")
		trim = strings.ReplaceAll(trim, "__", "")
		trim = strings.ReplaceAll(trim, "~~", "")
		trim = strings.ReplaceAll(trim, "`", "")
		trim = strings.TrimSpace(trim)
		if trim != "" {
			cleaned = append(cleaned, trim)
		}
	}
	return strings.Join(cleaned, "\n")
}

func stripInlineMarkdownLinks(line string) string {
	if strings.IndexByte(line, '[') < 0 {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	for i := 0; i < len(line); {
		isImg := line[i] == '!' && i+1 < len(line) && line[i+1] == '['
		startBracket := i
		if isImg {
			startBracket = i + 1
		}
		if line[startBracket] == '[' {
			closeBracket := strings.IndexByte(line[startBracket+1:], ']')
			if closeBracket >= 0 {
				cbIdx := startBracket + 1 + closeBracket
				if cbIdx+1 < len(line) && line[cbIdx+1] == '(' {
					depth := 0
					endParen := -1
					for j := cbIdx + 1; j < len(line); j++ {
						if line[j] == '(' {
							depth++
						} else if line[j] == ')' {
							depth--
							if depth == 0 {
								endParen = j
								break
							}
						}
					}
					if endParen > cbIdx+1 {
						b.WriteString(line[startBracket+1 : cbIdx])
						i = endParen + 1
						continue
					}
				}
			}
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
}

func highlightFilterSpans(text, queryLower string, ct chatTokens, baseInk s.Color) []ui.Span {
	normal := s.Of(ct.sansStyle(ct.CaptionSize, s.Regular), s.TextColor(baseInk))
	ranges := findAllSubstringRangesFold(text, queryLower)
	if len(ranges) == 0 {
		return []ui.Span{{Text: text, Style: normal}}
	}
	matched := s.Of(
		ct.sansStyle(ct.CaptionSize, s.Medium),
		s.TextColor(ct.StrongInk),
		s.Background(ct.FindMatchBG),
		s.Radius(2),
	)
	var spans []ui.Span
	cursor := 0
	for _, rg := range ranges {
		start, end := rg[0], rg[1]
		if start < cursor || end <= start || end > len(text) {
			continue
		}
		if start > cursor {
			spans = append(spans, ui.Span{Text: text[cursor:start], Style: normal})
		}
		spans = append(spans, ui.Span{Text: text[start:end], Style: matched})
		cursor = end
	}
	if cursor < len(text) {
		spans = append(spans, ui.Span{Text: text[cursor:], Style: normal})
	}
	return spans
}

func findReplyExcerpt(state *SessionState, entry OutlineEntry) string {
	if state == nil || entry.MessageID == "" {
		return ""
	}
	rows := state.Rows.Peek()
	foundIdx := -1
	for i, r := range rows {
		if r != nil && r.ID == entry.MessageID {
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		return ""
	}
	turnID := rows[foundIdx].TurnID
	for i := foundIdx + 1; i < len(rows); i++ {
		r := rows[i]
		if r == nil {
			continue
		}
		if r.Role == RoleUser {
			break
		}
		if turnID != "" && r.TurnID != "" && r.TurnID != turnID {
			break
		}
		if r.Role == RoleAssistant {
			if txt := stripMarkdownForPreview(strings.TrimSpace(r.Text.Peek())); txt != "" {
				return firstSnippetLines(txt, 2)
			}
		}
	}
	return ""
}

func findEntryTimestamp(t kit.Tokens, state *SessionState, entry OutlineEntry) string {
	if state == nil || entry.MessageID == "" {
		return ""
	}
	var ts time.Time
	if row := state.Row(entry.MessageID); row != nil && !row.CreatedAt.IsZero() {
		ts = row.CreatedAt
	} else if entry.CreatedAtUnix > 0 {
		ts = time.Unix(entry.CreatedAtUnix, 0).Local()
	}
	if ts.IsZero() {
		return ""
	}
	now := time.Now()
	if ts.Year() == now.Year() && ts.YearDay() == now.YearDay() {
		return ts.Format("15:04")
	}
	return ts.Format(t.T(i18n.KeyChatDateShortLayout))
}
