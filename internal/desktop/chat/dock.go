package chat

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// DockFitLevel enumerates Orca's 6 progressive overflow fallback levels:
// "" -> queue -> composer -> card -> transcript -> dock.
type DockFitLevel uint8

const (
	DockFitNone DockFitLevel = iota
	DockFitQueue
	DockFitComposer
	DockFitCard
	DockFitTranscript
	DockFitDock
)

// Tokens returns the canonical cumulative token string for level.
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

// DockFitInput provides the container and component height metrics consumed by
// the pure-Go 6-level dock fit pass.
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

// DockFitResult holds the computed fallback level and height budgets for each
// dock sub-region.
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

// ComputeDockFit executes a pure-Go 6-level priority height budget matching
// Orca's NATIVE_CHAT_DOCK_FIT_LEVELS ("" -> queue -> composer -> card ->
// transcript -> dock), skipping inapplicable intermediate levels.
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

	hasComposerCap := in.HasPromptCard || in.HasAttachments
	eval := func(level DockFitLevel) (DockFitResult, bool) {
		res := DockFitResult{
			Level:             level,
			Tokens:            level.Tokens(),
			ComposerMaxLines:  8,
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

// RenderDock mounts the bottom chat dock (prompt slot, usage-limit dock,
// Plan/Goal/Queue trays, ReplyStrip, SelectionQuote, Attachments, TextArea
// composer, and toolbar) governed by fitSig.
func RenderDock(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	fitSig ui.Reader[DockFitResult],
) ui.Element {
	r := t.Ruler
	c := ui.Current()
	pad := float32(r.PanelRadius)

	dockOuter := ui.Box().Role(ui.RoleRegion).Label("Chat bottom dock").Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Padding(4, pad*2, pad, pad*2),
		s.Dynamic(func() s.Attr {
			fit := fitSig.Get()
			if fit.DockScrolls && fit.DockMaxHeight > 0 {
				return s.Of(s.MaxHeight(fit.DockMaxHeight), s.Overflow(s.Scroll))
			}
			return s.Of()
		}),
	)

	dockOuter.Children(func() {
		col := ui.Column().Style(
			s.Width(s.Fill),
			s.Gap(6),
			s.Dynamic(func() s.Attr {
				maxW := ContentWidthPX(state.ContentWidth.Get())
				if maxW <= 0 {
					return s.MaxWidth(s.Percent(100))
				}
				return s.MaxWidth(maxW)
			}),
		)

		col.Children(func() {
			ui.Dynamic(func() {
				req := state.ActivePrompt.Get()
				subID := state.ActiveSubagentID.Get()
				if req == nil || subID != "" {
					return
				}
				cs := state.PromptCardStateFor(req)
				RenderPromptCard(t, cs, func() float32 {
					return fitSig.Get().CardScrollMaxHeight
				}, func(res PromptResolution) {
					state.ActivePrompt.Set(nil)
					if actions != nil {
						actions.ResolvePrompt(res)
					}
				})
			})

			renderUsageLimitDock(t, state, actions)
			renderComposerTrays(t, state, actions, fitSig)
			renderComposerCard(t, c, state, actions, fitSig)
		})
	})

	return dockOuter
}

func renderUsageLimitDock(t kit.Tokens, state *SessionState, actions ChatActions) {
	p := t.Palette
	r := t.Ruler
	ui.Dynamic(func() {
		u := state.UsageLimit.Get()
		if !u.Active && !u.Interrupted {
			return
		}
		tone := kit.BadgeWarning
		badge := "Interrupted"
		if u.Active {
			badge = "Usage limit"
		}
		ui.Row().Role(ui.RoleStatus).Label("Usage limit or interrupted dock").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(6, float32(r.PanelRadius)),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.StatusWarning)),
		).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: badge, Tone: tone})
			msg := u.Reason
			if u.ResetHint != "" {
				msg += " \u00b7 " + u.ResetHint
			}
			ui.Text(msg).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			if u.CanContinue {
				promptActionButton(t, "Continue", "Continue interrupted chat", true, false, func() {
					if actions != nil {
						actions.ContinueInterrupted()
					}
				})
			}
			if u.CanSwitchAgent {
				promptActionButton(t, "Switch agent", "Switch agent", false, false, func() {
					if actions != nil {
						actions.SwitchAgent()
					}
				})
			}
		})
	})
}

func renderComposerTrays(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	fitSig ui.Reader[DockFitResult],
) {
	p := t.Palette
	r := t.Ruler
	planOpen := ui.NewSignal(false)

	ui.Dynamic(func() {
		goal := strings.TrimSpace(state.ThreadGoal.Get())
		if goal == "" {
			return
		}
		ui.Row().Role(ui.RoleStatus).Label("Thread goal banner").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, float32(r.PanelRadius)),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "Goal", Tone: kit.BadgeAccent})
			ui.Text(goal).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			codeHeaderAction(t, icons.Close, "Clear", "Clear thread goal", func() {
				state.ThreadGoal.Set("")
				if actions != nil {
					actions.ClearGoal()
				}
			})
		})
	})

	ui.Dynamic(func() {
		steps := state.PlanSteps.Get()
		if len(steps) == 0 {
			return
		}
		doneCount := 0
		for _, st := range steps {
			if st.Status == "done" {
				doneCount++
			}
		}
		co := ui.CollapsibleBase(planOpen)
		co.Trigger.Label("Plan progress").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, float32(r.PanelRadius)),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Cursor(s.CursorPointer),
		).Children(func() {
			ui.Show(planOpen, func() { icons.Render(icons.ChevronDown, 12) }, func() { icons.Render(icons.ChevronRight, 12) })
			ui.Text(fmt.Sprintf("Plan (%d/%d)", doneCount, len(steps))).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
		co.Panel(func(panel ui.Element) {
			panel.Style(s.Width(s.Fill), s.Padding(4, float32(r.PanelRadius)), s.Gap(2))
			for _, st := range steps {
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					mark := "\u25cb"
					if st.Status == "done" {
						mark = "\u2713"
					} else if st.Status == "in-progress" {
						mark = "\u25cf"
					}
					ui.Text(mark+" "+st.Title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
			}
		})
	})

	renderQueueTray(t, state, actions, fitSig)
}

func renderQueueTray(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	fitSig ui.Reader[DockFitResult],
) {
	p := t.Palette
	r := t.Ruler
	editingID := ui.NewSignal("")
	editBuf := ui.NewSignal("")

	ui.Dynamic(func() {
		items := state.Queue.Get()
		pause := state.QueuePause.Get()
		if len(items) == 0 && !pause.Paused {
			return
		}
		collapsed := fitSig.Get().QueueCollapsed
		ui.Column().Role(ui.RoleRegion).Label("Queued messages").Style(
			s.Width(s.Fill),
			s.Gap(4),
			s.Padding(6, float32(r.PanelRadius)),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf("%d queued", len(items)),
					Tone:    kit.BadgeMuted,
					Tabular: true,
				})
				if pause.Paused {
					reason := pause.Reason
					if reason == "" {
						reason = "paused"
					}
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Paused: " + reason, Tone: kit.BadgeWarning})
				}
				ui.Spacer()
				if pause.Paused {
					codeHeaderAction(t, icons.Play, "Resume", "Resume queue", func() {
						state.QueuePause.Set(QueuePauseState{})
						if actions != nil {
							actions.ResumeQueue()
						}
					})
				}
				if len(items) > 1 {
					codeHeaderAction(t, icons.Play, "Send all", "Send all queued messages", func() {
						if actions != nil {
							actions.SendAllQueued()
						}
					})
				}
			})

			if collapsed {
				return
			}
			curEdit := editingID.Get()
			for i, qm := range items {
				item := qm
				idx := i
				if curEdit == item.ID {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ta := ui.TextArea(editBuf).Lines(1, 4)
						ta.Label("Edit queued message").Style(
							kit.ApplyUIFont(t.UIFont),
							s.Width(s.Fill),
							s.MinHeight(0),
							s.Padding(4, 6),
							s.Background(kit.Color(p.Raw.Background)),
							s.TextColor(kit.Color(p.TextMain)),
							s.BorderWidth(1),
							s.BorderColor(kit.Color(p.Raw.Accent)),
							s.Radius(float32(r.ControlRadius)),
						)
						ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
							promptActionButton(t, "Save", "Save queued edit", true, false, func() {
								txt := editBuf.Peek()
								editingID.Set("")
								updateQueuedItem(state, item.ID, txt)
								if actions != nil {
									actions.EditQueued(item.ID, txt)
								}
							})
							promptActionButton(t, "Cancel", "Cancel queued edit", false, false, func() {
								editingID.Set("")
							})
						})
					})
					continue
				}
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(3, 4),
					s.Radius(float32(r.ControlRadius)),
					s.Background(kit.Color(p.Surface2)),
				).Children(func() {
					ui.Text(item.Text).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
						s.Grow(1),
						s.MinWidth(0),
						s.SingleLine(true),
					)
					if idx > 0 {
						codeHeaderAction(t, icons.ChevronUp, "", "Move queued up "+item.ID, func() {
							moveQueuedItem(state, item.ID, -1)
							if actions != nil {
								actions.MoveQueued(item.ID, -1)
							}
						})
					}
					if idx+1 < len(items) {
						codeHeaderAction(t, icons.ChevronDown, "", "Move queued down "+item.ID, func() {
							moveQueuedItem(state, item.ID, 1)
							if actions != nil {
								actions.MoveQueued(item.ID, 1)
							}
						})
					}
					codeHeaderAction(t, icons.FileCode, "Edit", "Edit queued "+item.ID, func() {
						editBuf.Set(item.Text)
						editingID.Set(item.ID)
					})
					codeHeaderAction(t, icons.Close, "", "Remove queued "+item.ID, func() {
						removeQueuedItem(state, item.ID)
						if actions != nil {
							actions.RemoveQueued(item.ID)
						}
					})
				})
			}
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
	cur := state.Queue.Peek()
	next := make([]QueuedMessage, 0, len(cur))
	for _, it := range cur {
		if it.ID != id {
			next = append(next, it)
		}
	}
	state.Queue.Set(next)
}

func renderComposerCard(
	t kit.Tokens,
	c *ui.Context,
	state *SessionState,
	actions ChatActions,
	fitSig ui.Reader[DockFitResult],
) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	composerBox := ui.Column().Role(ui.RoleGroup).Label("Chat composer").Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Padding(pad),
		s.Gap(6),
		s.Radius(pad),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	)

	var ta *ui.TextAreaElement
	submitDraft := func(mode DeliveryMode) {
		txt := strings.TrimSpace(state.Draft.String())
		atts := slices.Clone(state.Attachments.Peek())
		if txt == "" && len(atts) == 0 {
			return
		}
		if mode == "" {
			mode = DeliverySend
			if state.Busy.Peek() {
				if state.QueueFollowUps.Peek() {
					mode = DeliveryQueue
				} else {
					mode = DeliverySteer
				}
			}
		}
		state.History.Push(txt)
		payload := SendPayload{
			Text:           txt,
			Mode:           mode,
			Reply:          state.ReplyTarget.Peek(),
			Quote:          state.SelectionQuote.Peek(),
			Attachments:    atts,
			PermissionMode: state.PermissionMode.Peek(),
			ModelID:        state.ModelID.Peek(),
			Effort:         state.Effort.Peek(),
			FastMode:       state.FastMode.Peek(),
			PlanMode:       state.PlanMode.Peek(),
		}
		state.Draft.Set("")
		state.Attachments.Set(nil)
		state.ReplyTarget.Set(nil)
		state.SelectionQuote.Set(nil)
		state.Picker.Close()
		if actions != nil {
			actions.Send(payload)
		}
	}

	composerBox.Children(func() {
		renderReplyStrip(t, state)
		renderSelectionQuoteChip(t, state)
		renderAttachmentBar(t, state)

		ta = ui.TextAreaBuffer(state.Draft).
			Lines(1, 8).
			Placeholder("Message agent... (@ files, / commands)")
		ta.Label("Message input")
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
		ta.OnTextKey(func(k ui.TextKey) bool {
			a, b := ta.TextSelection()
			lo, hi := min(a, b), max(a, b)
			res := HandleComposerKey(
				k.Key,
				k.Mods,
				k.Text(),
				hi,
				state.Busy.Peek(),
				state.QueueFollowUps.Peek(),
				state.History,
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
				n := runeCount(res.RecalledText)
				ta.SetTextSelection(n, n)
				return true
			case ComposerKeyPickerAccept:
				ins := res.AcceptedItem.InsertText
				if ins == "" {
					ins = res.AcceptedItem.Label
				}
				ta.ReplaceText(res.ReplaceStart, res.ReplaceEnd, ins+" ")
				return true
			default:
				return false
			}
		})
		ta.Style(
			kit.ApplyUIFont(t.UIFont),
			s.Width(s.Fill),
			s.MinHeight(0),
			s.Padding(4, 2),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.TextColor(kit.Color(p.TextMain)),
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
			txt := state.Draft.String()
			a, b := ta.TextSelection()
			caret := max(a, b)
			var provider func(PickerMode, string) []PickerItem
			if actions != nil {
				provider = actions.QueryPicker
			}
			SyncPickerFromText(state.Picker, txt, caret, provider)
		})

		renderComposerToolbar(t, state, actions, submitDraft)
	})

	RenderPickerOverlay(t, composerBox, state.Picker, func(item PickerItem) {
		if ta == nil {
			return
		}
		ins := item.InsertText
		if ins == "" {
			ins = item.Label
		}
		start := state.Picker.TriggerStart.Peek()
		a, b := ta.TextSelection()
		end := max(a, b)
		if end < start {
			end = start
		}
		ta.ReplaceText(start, end, ins+" ")
	})
}

func renderReplyStrip(t kit.Tokens, state *SessionState) {
	p := t.Palette
	r := t.Ruler
	ui.Dynamic(func() {
		target := state.ReplyTarget.Get()
		if target == nil {
			return
		}
		available := !target.Linked || state.HasRow(target.MessageID)
		who := target.AgentLabel
		if target.Author == RoleUser {
			who = "your message"
		} else if who == "" {
			who = "Agent"
		}
		snippet := firstSnippetLines(target.Excerpt, 1)

		ui.Row().Role(ui.RoleGroup).Label("Replying to "+who).Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, float32(r.PanelRadius)),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface2)),
		).Children(func() {
			ui.Text("Replying to "+who).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			if available && target.Linked {
				jump := ui.Row().Role(ui.RoleButton).Label("Jump to replied message").Focusable().Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Cursor(s.CursorPointer),
				)
				jump.OnClick(func() { state.RevealRow(target.MessageID) })
				jump.Children(func() {
					ui.Text(snippet).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				})
			} else if !available {
				text := "Message unavailable"
				if snippet != "" {
					text += " \u00b7 " + snippet
				}
				ui.Text(text).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextHint)),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
				)
			} else {
				ui.Text(snippet).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
				)
			}
			codeHeaderAction(t, icons.Close, "", "Cancel reply", func() {
				state.ClearReplyTarget()
			})
		})
	})
}

func renderSelectionQuoteChip(t kit.Tokens, state *SessionState) {
	p := t.Palette
	r := t.Ruler
	ui.Dynamic(func() {
		q := state.SelectionQuote.Get()
		if q == nil {
			return
		}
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
			s.Padding(4, float32(r.PanelRadius)),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: loc, Tone: kit.BadgeAccent})
			ui.Text(firstSnippetLines(q.Text, 1)).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			codeHeaderAction(t, icons.Close, "", "Remove quote", func() {
				state.ClearSelectionQuote()
			})
		})
	})
}

func renderAttachmentBar(t kit.Tokens, state *SessionState) {
	p := t.Palette
	r := t.Ruler
	ui.Dynamic(func() {
		atts := state.Attachments.Get()
		if len(atts) == 0 {
			return
		}
		ui.Row().Role(ui.RoleGroup).Label("Attachments").Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(6),
		).Children(func() {
			for i, a := range atts {
				att := a
				num := i + 1
				chip := ui.Row().Style(
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(4, 6),
					s.Radius(float32(r.ControlRadius)),
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
				)
				chip.Children(func() {
					if att.Thumb != nil || strings.HasPrefix(strings.ToLower(att.MimeType), "image/") {
						prevBtn := ui.Row().Role(ui.RoleButton).Label("Preview "+att.Name).Focusable().Style(
							s.Align(s.Center),
							s.Cursor(s.CursorPointer),
						)
						prevBtn.OnClick(func() {
							state.OpenLightbox(&LightboxImage{
								Title:  att.Name,
								Path:   att.Path,
								Source: att.Thumb,
							})
						})
						prevBtn.Children(func() {
							if att.Thumb != nil {
								ui.Image(att.Thumb).Fit(ui.Cover).Style(
									s.Width(36),
									s.Height(36),
									s.Radius(float32(r.ControlRadius)),
								)
							} else {
								icons.Render(icons.File, 14)
							}
						})
					} else {
						icons.Render(icons.File, 14)
					}
					ui.Text(fmt.Sprintf("#%d %s", num, att.Name)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
					codeHeaderAction(t, icons.Close, "", "Remove attachment "+att.ID, func() {
						state.RemoveAttachment(att.ID)
					})
				})
			}
		})
	})
}

func renderComposerToolbar(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	submitDraft func(DeliveryMode),
) {
	p := t.Palette
	r := t.Ruler
	permOpen := ui.NewSignal(false)
	modelOpen := ui.NewSignal(false)

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
		permBtn := ui.Row().Role(ui.RoleButton).Label("Permission mode picker").Focusable().Style(
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(3, 8),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Cursor(s.CursorPointer),
		)
		permBtn.OnClick(func() { permOpen.Set(!permOpen.Peek()) })
		permBtn.Children(func() {
			ui.Text(func() string {
				return PermissionLabel(state.PermissionMode.Get())
			}).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
			icons.Render(icons.ChevronDown, 12)
		})
		ui.Show(permOpen, func() {
			ui.AttachTo(permBtn, ui.Placement{Side: ui.SideTop, Offset: 4}, func(panel ui.Element) {
				panel.KeepFocus().Style(
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.Radius(float32(r.ControlRadius)),
					s.Padding(4),
					s.Gap(2),
					s.MinWidth(150),
				)
				for _, m := range AllPermissionModes() {
					mode := m
					row := ui.Row().Role(ui.RoleButton).Label("Permission "+string(mode)).KeepFocus().Style(
						s.Width(s.Fill),
						s.Padding(4, 8),
						s.Radius(float32(r.ControlRadius)),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.Surface2))),
					)
					row.OnClick(func() {
						state.PermissionMode.Set(mode)
						permOpen.Set(false)
						if actions != nil {
							actions.SetPermissionMode(mode)
						}
					})
					row.Children(func() {
						ui.Text(PermissionLabel(mode)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextMain)),
						)
					})
				}
			})
		})

		planChip := ui.Row().Role(ui.RoleButton).Label("Toggle plan mode").Focusable().Style(
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(3, 8),
			s.Radius(float32(r.ControlRadius)),
			s.Cursor(s.CursorPointer),
			s.Dynamic(func() s.Attr {
				if state.PlanMode.Get() {
					return s.Of(
						s.Background(kit.Color(p.AccentOverlay)),
						s.BorderWidth(1),
						s.BorderColor(kit.Color(p.Raw.Accent)),
					)
				}
				return s.Of(
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
				)
			}),
		)
		planChip.OnClick(func() {
			next := !state.PlanMode.Peek()
			state.PlanMode.Set(next)
			if actions != nil {
				actions.SetPlanMode(next)
			}
		})
		planChip.Children(func() {
			ui.Text(func() string {
				if state.PlanMode.Get() {
					return "Plan: On"
				}
				return "Plan"
			}).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
		})

		ui.Spacer()

		modelBtn := ui.Row().Role(ui.RoleButton).Label("Model selector").Focusable().Style(
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(3, 8),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Cursor(s.CursorPointer),
		)
		modelBtn.OnClick(func() { modelOpen.Set(!modelOpen.Peek()) })
		modelBtn.Children(func() {
			ui.Text(func() string {
				lbl := state.ModelLabel.Get()
				if eff := state.Effort.Get(); eff != "" {
					lbl += " \u00b7 " + eff
				}
				if state.FastMode.Get() {
					lbl += " \u00b7 Fast"
				}
				return lbl
			}).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
		})
		ui.Show(modelOpen, func() {
			ui.AttachTo(modelBtn, ui.Placement{Side: ui.SideTop, Align: s.End, Offset: 4}, func(panel ui.Element) {
				panel.KeepFocus().Style(
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.Radius(float32(r.ControlRadius)),
					s.Padding(6),
					s.Gap(4),
					s.MinWidth(220),
				)
				ui.Dynamic(func() {
					for _, mc := range state.Models.Get() {
						choice := mc
						row := ui.Row().Role(ui.RoleButton).Label("Model "+choice.ModelLabel).KeepFocus().Style(
							s.Width(s.Fill),
							s.Padding(4, 8),
							s.Radius(float32(r.ControlRadius)),
							s.Cursor(s.CursorPointer),
							s.Hover(s.Background(kit.Color(p.Surface2))),
						)
						row.OnClick(func() {
							state.AgentID.Set(choice.AgentID)
							state.AgentLabel.Set(choice.AgentLabel)
							state.ModelID.Set(choice.ModelID)
							state.ModelLabel.Set(choice.ModelLabel)
							modelOpen.Set(false)
							if actions != nil {
								actions.SetModel(choice.AgentID, choice.ModelID, state.Effort.Peek(), state.FastMode.Peek())
							}
						})
						row.Children(func() {
							ui.Text(choice.ModelLabel).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextMain)),
							)
						})
					}
				})
				ui.Dynamic(func() {
					models := state.Models.Get()
					efforts := []string{"low", "medium", "high"}
					showFast := true
					activeModelID := state.ModelID.Get()
					for _, mc := range models {
						if mc.ModelID == activeModelID {
							if len(mc.Efforts) > 0 {
								efforts = mc.Efforts
							}
							showFast = mc.SupportsFast
							break
						}
					}
					ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
						for _, eff := range efforts {
							level := eff
							btn := kit.Badge(kit.BadgeProps{Tokens: t, Text: level, Tone: kit.BadgeMuted})
							btn.KeepFocus().OnClick(func() {
								state.Effort.Set(level)
								if actions != nil {
									actions.SetModel(state.AgentID.Peek(), state.ModelID.Peek(), level, state.FastMode.Peek())
								}
							})
						}
						if showFast {
							fastBtn := kit.Badge(kit.BadgeProps{Tokens: t, Text: "Fast", Tone: kit.BadgeAccent})
							fastBtn.KeepFocus().OnClick(func() {
								next := !state.FastMode.Peek()
								state.FastMode.Set(next)
								if actions != nil {
									actions.SetModel(state.AgentID.Peek(), state.ModelID.Peek(), state.Effort.Peek(), next)
								}
							})
						}
					})
				})
			})
		})

		renderContextUsageRing(t, state)

		ui.Dynamic(func() {
			busy := state.Busy.Get()
			if busy {
				promptActionButton(t, "Stop", "Stop generation", false, true, func() {
					if actions != nil {
						actions.Stop()
					}
				})
				lbl := "Queue"
				if !state.QueueFollowUps.Get() {
					lbl = "Steer"
				}
				promptActionButton(t, lbl, "Submit follow-up", true, false, func() {
					submitDraft("")
				})
				return
			}
			promptActionButton(t, "Send", "Send message", true, false, func() {
				submitDraft(DeliverySend)
			})
		})
	})
}

func renderContextUsageRing(t kit.Tokens, state *SessionState) {
	p := t.Palette
	r := t.Ruler
	open := ui.NewSignal(false)

	ui.Dynamic(func() {
		usage := state.ContextUsage.Get()
		if usage == nil {
			return
		}
		pct := usage.Percentage
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		ringColor := kit.Color(p.Raw.Accent.Solid())
		if usage.Critical || pct >= 85 {
			ringColor = kit.Color(p.StatusWarning)
		}
		trackColor := kit.Color(p.Outline)

		ring := ui.Box().Role(ui.RoleButton).Label(fmt.Sprintf("Context usage %.0f%%", pct)).KeepFocus().Style(
			s.Width(16),
			s.Height(16),
			s.NoShrink(true),
			s.Cursor(s.CursorPointer),
		)
		ring.OnHover(func(in bool) { open.Set(in) })
		ring.OnClick(func() { open.Set(!open.Peek()) })
		ring.Draw(func(painter *ui.Painter, rect ui.Rect) {
			cx := rect.X + rect.W/2
			cy := rect.Y + rect.H/2
			rad := min(rect.W, rect.H)/2 - 1.5
			var track ui.Path
			track.Circle(cx, cy, rad)
			painter.StrokePath(&track, 2, trackColor)
			if pct > 0 {
				arc := buildRingArcPath(cx, cy, rad, pct/100.0)
				painter.StrokePath(arc, 2, ringColor)
			}
		})

		ui.Show(open, func() {
			ui.AttachTo(ring, ui.Placement{Side: ui.SideTop, Align: s.End, Offset: 6}, func(panel ui.Element) {
				panel.KeepFocus().Style(
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.Radius(float32(r.ControlRadius)),
					s.Padding(8),
					s.Gap(4),
					s.MinWidth(200),
				)
				ui.Text(fmt.Sprintf("Context: %d / %d (%.0f%%)", usage.UsedTokens, usage.WindowTokens, pct)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				for _, cat := range usage.Categories {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Text(cat.Name).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
							s.Grow(1),
						)
						val := fmt.Sprintf("%.0f%%", cat.Percentage)
						if cat.Deferred {
							val = fmt.Sprintf("%d tok", cat.Tokens)
						}
						kit.TabularText(val, kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
				}
			})
		})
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
