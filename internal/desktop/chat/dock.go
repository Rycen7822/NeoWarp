package chat

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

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
			contentWidthMaxAttr(state),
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
				}, resolveSessionPrompt(state, actions))
			})

			renderNoticeBanner(t, state)
			renderUsageLimitDock(t, state, actions)
			renderComposerTrays(t, state, actions, fitSig)
			renderComposerCard(t, c, state, actions, fitSig)
		})
	})

	return dockOuter
}

func renderNoticeBanner(t kit.Tokens, state *SessionState) {
	p := t.Palette
	ui.Dynamic(func() {
		msg := strings.TrimSpace(state.Notice.Get())
		if msg == "" {
			return
		}
		ui.Row().Role(ui.RoleStatus).Label("Chat notice").Style(
			s.AlignSelf(s.Center),
			s.MaxWidth(s.Percent(100)),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(3, 4, 3, 10),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.TextMain).Alpha(0.05)),
		).Children(func() {
			ui.Text(msg).Style(kit.MonoMicroAttrs(t, msg), s.TextColor(kit.Color(p.TextSub)), s.Shrink(1), s.MinWidth(0), s.SingleLine(true))
			codeHeaderAction(t, icons.Close, "", "Dismiss notice", func() {
				state.Notice.Set("")
			})
		})
	})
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
			chatSurfaceAttrs(
				t,
				kit.Color(p.Surface1),
				kit.Color(p.StatusWarning).Alpha(0.55),
				kit.RadiusMD,
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(6, float32(r.PanelRadius)),
			)...,
		).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: badge, Tone: tone})
			msg := u.Reason
			if u.ResetHint != "" {
				msg += " \u00b7 " + u.ResetHint
			}
			compactText(t, msg, kit.Color(p.TextMain), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
			if u.CanContinue {
				promptActionButton(t, "Continue", "Continue interrupted chat", buttonPrimary, func() {
					if actions != nil {
						actions.ContinueInterrupted()
					}
				})
			}
			if u.CanSwitchAgent {
				promptActionButton(t, "Switch agent", "Switch agent", buttonSecondary, func() {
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
			chatCardAttrs(
				t,
				kit.Color(p.Surface1),
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(5, float32(r.PanelRadius)+2),
			)...,
		).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "Goal", Tone: kit.BadgeAccent})
			compactText(t, goal, kit.Color(p.TextMain), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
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
			chatCardAttrs(
				t,
				kit.Color(p.Surface1),
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(5, float32(r.PanelRadius)+2),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2))),
			)...,
		).Children(func() {
			ui.Show(planOpen, func() {
				icons.Render(icons.ChevronDown, kit.IconSizeMicro)
			}, func() {
				icons.Render(icons.ChevronRight, kit.IconSizeMicro)
			})
			compactText(t, fmt.Sprintf("Plan (%d/%d)", doneCount, len(steps)), kit.Color(p.TextMain), s.FontWeight(s.Medium))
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
					compactText(t, mark+" "+st.Title, kit.Color(p.TextSub))
				})
			}
		})
	})

	renderQueueTray(t, state, actions, fitSig)
}

// HasQueueTray reports whether the queued-messages tray should occupy layout
// space in the dock (either pending items exist or the queue is paused).
func HasQueueTray(items []QueuedMessage, pause QueuePauseState) bool {
	return len(items) > 0 || pause.Paused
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

	ui.Dynamic(func() {
		items := state.Queue.Get()
		pause := state.QueuePause.Get()
		if !HasQueueTray(items, pause) {
			return
		}
		collapsed := fitSig.Get().QueueCollapsed
		ui.Column().Role(ui.RoleRegion).Label("Queued messages").Style(
			chatCardAttrs(
				t,
				kit.Color(p.Surface1),
				s.Width(s.Fill),
				s.Gap(4),
				s.Padding(6, float32(r.PanelRadius)),
			)...,
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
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
							s.BorderColor(kit.AccentFill(p)),
							s.Radius(kit.RadiusMD),
						)
						ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
							promptActionButton(t, "Save", "Save queued edit", buttonPrimary, func() {
								txt := editBuf.Peek()
								editingID.Set("")
								updateQueuedItem(state, item.ID, txt)
								if actions != nil {
									actions.EditQueued(item.ID, txt)
								}
							})
							promptActionButton(t, "Cancel", "Cancel queued edit", buttonSecondary, func() {
								editingID.Set("")
								editBuf.Set("")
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
					s.Radius(kit.RadiusSM),
					s.Background(kit.Color(p.Surface2)),
				).Children(func() {
					compactText(t, item.Text, kit.Color(p.TextMain), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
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
	next := slices.DeleteFunc(slices.Clone(state.Queue.Peek()), func(it QueuedMessage) bool {
		return it.ID == id
	})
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

	composerBox := ui.Column().Role(ui.RoleGroup).Label("Chat composer").Style(
		chatSurfaceAttrs(
			t,
			kit.Color(p.Surface1),
			kit.Color(p.Outline),
			kit.RadiusLG,
			s.Width(s.Fill),
			s.NoShrink(true),
			s.Padding(12, 14, 12, 14),
			s.Gap(10),
			s.FocusWithin(s.BorderColor(kit.AccentFill(p))),
		)...,
	)

	var ta *ui.TextAreaElement
	submitDraft := func(mode DeliveryMode) {
		txt := strings.TrimSpace(state.Draft.String())
		atts := slices.Clone(state.Attachments.Peek())
		if txt == "" && len(atts) == 0 {
			return
		}
		if mode == "" {
			mode = resolveDeliveryMode(state.Busy.Peek(), state.QueueFollowUps.Peek(), false)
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
		state.ClosePopovers()
		state.Draft.Set("")
		state.ClearAttachments()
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
		ta.OnTextKey(func(k ui.TextKey) bool {
			if k.Mods == 0 && k.Key == ui.KeyEscape && (state.Picker == nil || !state.Picker.Open.Peek()) {
				if state.ClosePopovers() {
					return true
				}
				if state.Find != nil && state.Find.Open.Peek() {
					state.CloseFind()
					return true
				}
			}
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
				n := utf8.RuneCountInString(res.RecalledText)
				ta.SetTextSelection(n, n)
				return true
			case ComposerKeyPickerAccept:
				if res.ReplaceEnd < res.ReplaceStart {
					state.Picker.Close()
					return true
				}
				insertPickerItem(ta, res.ReplaceStart, res.ReplaceEnd, res.AcceptedItem)
				return true
			default:
				return false
			}
		})
		ta.Style(
			kit.ApplyUIFont(t.UIFont),
			s.Width(s.Fill),
			s.MinHeight(28),
			s.Padding(6, 4),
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
		start := state.Picker.TriggerStart.Peek()
		a, b := ta.TextSelection()
		end := max(a, b)
		if end <= start {
			return
		}
		insertPickerItem(ta, start, end, item)
	})
}

func insertPickerItem(ta *ui.TextAreaElement, start, end int, item PickerItem) {
	ins := item.InsertText
	if ins == "" {
		ins = item.Label
	}
	ta.ReplaceText(start, end, ins+" ")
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
			s.Radius(kit.RadiusSM),
			s.Background(kit.Color(p.Surface2)),
		).Children(func() {
			compactText(t, "Replying to "+who, kit.Color(p.TextMain), s.FontWeight(s.Medium), s.NoWrap(true))
			if available && target.Linked {
				jump := ui.Row().Role(ui.RoleButton).Label("Jump to replied message").Focusable().Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Cursor(s.CursorPointer),
				)
				jump.OnClick(func() { state.RevealRow(target.MessageID) })
				jump.Children(func() {
					compactText(t, snippet, kit.Color(p.TextSub), s.SingleLine(true))
				})
			} else if !available {
				text := "Message unavailable"
				if snippet != "" {
					text += " \u00b7 " + snippet
				}
				compactText(t, text, kit.Color(p.TextSub), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
			} else {
				compactText(t, snippet, kit.Color(p.TextSub), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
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
			s.Padding(5, float32(r.PanelRadius)),
			s.Radius(kit.RadiusSM),
			s.Background(kit.Color(p.Surface2)),
		).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: loc, Tone: kit.BadgeAccent})
			ui.Text(firstSnippetLines(q.Text, 1)).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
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
					s.Radius(kit.RadiusSM),
					s.Background(kit.Color(p.Surface2)),
				)
				chip.Children(func() {
					if att.Thumb != nil || strings.HasPrefix(strings.ToLower(att.MimeType), "image/") {
						prevBtn := ui.Row().Role(ui.RoleButton).Label("Preview "+att.Name).Focusable().Style(
							s.Align(s.Center),
							s.Cursor(s.CursorPointer),
						)
						prevBtn.OnClick(func() {
							state.OpenLightbox(&LightboxImage{
								AttachmentID: att.ID,
								Title:        att.Name,
								Path:         att.Path,
								Source:       att.Thumb,
							})
						})
						prevBtn.Children(func() {
							if att.Thumb != nil {
								ui.Image(att.Thumb).Fit(ui.Cover).Style(
									s.Width(36),
									s.Height(36),
									s.Radius(kit.RadiusSM),
								)
							} else {
								icons.Render(icons.File, 14)
							}
						})
					} else {
						icons.Render(icons.File, 14)
					}
					compactText(t, fmt.Sprintf("#%d %s", num, att.Name), kit.Color(p.TextMain), s.SingleLine(true))
					codeHeaderAction(t, icons.Close, "", "Remove attachment "+att.ID, func() {
						state.RemoveAttachment(att.ID)
					})
				})
			}
		})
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
	default:
		return icons.Agent
	}
}

func toolbarMenuButton(t kit.Tokens, label string, onClick func(), content func(), extra ...s.Attr) ui.Element {
	p := t.Palette
	attrs := make([]s.Attr, 0, 11+len(extra))
	attrs = append(attrs,
		s.Align(s.Center),
		s.Height(32),
		s.Gap(6),
		s.Padding(0, 10),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(1),
		s.BorderColor(s.Transparent),
		s.TextColor(kit.Color(p.TextSub)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRing(t),
	)
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(append(attrs, extra...)...)
	btn.OnClick(onClick)
	btn.Children(content)
	return btn
}

func popoverMenuRow(t kit.Tokens, iconName, a11yLabel, text string, onClick func()) {
	p := t.Palette
	row := ui.Row().Role(ui.RoleButton).Label(a11yLabel).KeepFocus().Style(
		s.Width(s.Fill),
		s.MinHeight(32),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(6, 10),
		s.Radius(kit.RadiusSM),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface2))),
	)
	row.OnClick(onClick)
	row.Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 15)
			})
		}
		compactText(t, text, kit.Color(p.TextMain))
	})
}

func modelOptionRow(
	t kit.Tokens,
	a11yLabel, title, subtitle string,
	selected bool,
	onClick func(),
) {
	p := t.Palette
	bg := s.Transparent
	if selected {
		bg = kit.Color(p.Surface2)
	}
	row := ui.Row().Role(ui.RoleButton).Label(a11yLabel).KeepFocus().Style(
		s.Width(s.Fill),
		s.MinHeight(36),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(6, 8),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface3))),
	)
	row.OnClick(onClick)
	row.Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
			weight := s.Regular
			if selected {
				weight = s.Medium
			}
			compactText(t, title, kit.Color(p.TextMain), s.FontWeight(weight), s.SingleLine(true))
			if subtitle != "" && subtitle != title {
				ui.Text(subtitle).Style(
					kit.MonoMicroAttrs(t, subtitle),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			}
		})
		if selected {
			ui.Box().Style(s.TextColor(kit.AccentFill(p)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Check, 15)
			})
		}
	})
}

func formatChatEffortLabel(ef string) string {
	switch strings.ToLower(strings.TrimSpace(ef)) {
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "XHigh"
	case "max":
		return "Max"
	default:
		return ef
	}
}

func effectiveAgentID(raw string) string {
	if clean := strings.ToLower(strings.TrimSpace(raw)); clean != "" {
		return clean
	}
	return "codex"
}

func selectChatAgent(state *SessionState, actions ChatActions, agentID string) {
	id := effectiveAgentID(agentID)
	state.ModelID.Set("")
	state.ModelLabel.Set("Default")
	state.Effort.Set("")
	if actions != nil {
		actions.SetModel(id, "", "", state.FastMode.Peek())
	}
	if strings.ToLower(strings.TrimSpace(state.AgentID.Peek())) != id {
		state.AgentID.Set(id)
		state.AgentLabel.Set(AgentDisplayName(id))
	}
}

func openModelPicker(state *SessionState, actions ChatActions) {
	state.ClosePopovers()
	if state.ModelPickerOpen != nil {
		state.ModelPickerOpen.Set(true)
	}
	if actions == nil || state.ModelsLoading.Peek() {
		return
	}
	curAgent := strings.ToLower(strings.TrimSpace(state.AgentID.Peek()))
	if len(state.Models.Peek()) == 0 || (curAgent != "" && state.ModelsAgent.Peek() != curAgent) {
		actions.RefreshModels(curAgent, false)
	}
}

func renderComposerToolbar(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	submitDraft func(DeliveryMode),
) {
	p := t.Palette
	permOpen := state.PermPickerOpen
	if permOpen == nil {
		permOpen = ui.NewSignal(false)
	}
	modelFilter := ui.NewSignal("")
	modelOpen := state.ModelPickerOpen
	if modelOpen == nil {
		modelOpen = ui.NewSignal(false)
	}

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
		if actions != nil {
			toolbarMenuButton(t, "Attach files", func() {
				state.ClosePopovers()
				actions.PickAttachments()
			}, func() {
				icons.Render(icons.Plus, kit.IconSizeControl)
			}, s.Size(32), s.Justify(s.Center), s.Padding(0), s.NoShrink(true))
		}

		permBtn := toolbarMenuButton(t, "Permission mode picker", func() {
			wasOpen := permOpen.Peek()
			state.ClosePopovers()
			permOpen.Set(!wasOpen)
		}, func() {
			compactText(t, func() string {
				return PermissionLabel(state.PermissionMode.Get())
			}, kit.Color(p.TextMain), s.NoWrap(true))
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.ChevronDown, kit.IconSizeMicro)
			})
		}, s.NoShrink(true))
		ui.PopoverBase(permBtn, permOpen, func(panel ui.Element) {
			panel.KeepFocus().Style(chatPopoverAttrs(t, 6, 2, s.MinWidth(176))...)
			kit.MicroLabel(t, "Permission", s.Padding(2, 9, 4, 9))
			ui.Dynamic(func() {
				curMode := state.PermissionMode.Get()
				for _, m := range AllPermissionModes() {
					mode := m
					selected := mode == curMode
					bg := s.Transparent
					weight := s.Regular
					if selected {
						bg = kit.Color(p.Surface2)
						weight = s.Medium
					}
					row := ui.Row().Role(ui.RoleButton).Label("Permission "+string(mode)).KeepFocus().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(10),
						s.Padding(6, 9),
						s.Radius(kit.RadiusSM),
						s.Background(bg),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.Surface3))),
					)
					row.OnClick(func() {
						state.PermissionMode.Set(mode)
						permOpen.Set(false)
						if actions != nil {
							actions.SetPermissionMode(mode)
						}
					})
					row.Children(func() {
						compactText(t, PermissionLabel(mode), kit.Color(p.TextMain), s.FontWeight(weight), s.NoWrap(true))
						if selected {
							ui.Box().Style(s.TextColor(kit.AccentFill(p)), s.NoShrink(true)).Children(func() {
								icons.Render(icons.Check, 15)
							})
						}
					})
				}
			})
		}, ui.Placement{Side: ui.SideTop, Offset: 8})

		planChip := ui.Row().Role(ui.RoleButton).Label("Toggle plan mode").Focusable().Style(
			s.Align(s.Center),
			s.Height(32),
			s.Gap(5),
			s.Padding(0, 10),
			s.Radius(kit.RadiusSM),
			s.NoShrink(true),
			s.Cursor(s.CursorPointer),
			kit.FocusRing(t),
			s.Dynamic(func() s.Attr {
				if state.PlanMode.Get() {
					return s.Of(
						s.Background(kit.AccentFill(p).Alpha(0.14)),
						s.BorderWidth(1),
						s.BorderColor(kit.AccentFill(p)),
						s.TextColor(chatAccentText(p, p.Surface1)),
					)
				}
				return s.Of(
					s.Background(s.Transparent),
					s.BorderWidth(1),
					s.BorderColor(s.Transparent),
					s.TextColor(kit.Color(p.TextSub)),
					s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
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
				s.NoWrap(true),
			)
		})

		ui.Spacer()

		modelLabelText := func() string {
			agentName := AgentDisplayName(state.AgentID.Get())
			modelLbl := strings.TrimSpace(state.ModelLabel.Get())
			if modelLbl == "" {
				modelLbl = "Default"
			}
			lbl := agentName + " \u00b7 " + modelLbl
			if eff := strings.TrimSpace(state.Effort.Get()); eff != "" {
				lbl += " \u00b7 " + formatChatEffortLabel(eff)
			}
			if state.FastMode.Get() {
				lbl += " \u00b7 Fast"
			}
			return lbl
		}
		modelBtn := toolbarMenuButton(t, "Model selector", func() {
			if modelOpen.Peek() {
				modelOpen.Set(false)
				return
			}
			openModelPicker(state, actions)
		}, func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				ui.Dynamic(func() {
					icons.Render(agentIconName(effectiveAgentID(state.AgentID.Get())), 15)
				})
			})
			compactText(t, modelLabelText, kit.Color(p.TextMain), s.SingleLine(true), s.MinWidth(0))
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.ChevronDown, kit.IconSizeMicro)
			})
		}, s.Shrink(1), s.MinWidth(68), s.MaxWidth(360))
		ui.PopoverBase(modelBtn, modelOpen, func(panel ui.Element) {
			renderModelPickerPopover(t, panel, state, actions, modelOpen, modelFilter)
		}, ui.Placement{Side: ui.SideTop, Align: s.End, Offset: 8})

		renderContextUsageRing(t, state)

		ui.Dynamic(func() {
			busy := state.Busy.Get()
			if busy {
				stopBtn := ui.Row().Role(ui.RoleButton).Label("Stop generation").Tooltip("Stop").Focusable().Style(
					s.Size(32),
					s.Radius(kit.RadiusSM),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(kit.Color(p.StatusError)),
					s.TextColor(kit.ControlThumb(p)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.StatusError).Alpha(0.85))),
					kit.FocusRingShadow(t),
				)
				stopBtn.OnClick(func() {
					if actions != nil {
						actions.Stop()
					}
				})
				stopBtn.Children(func() {
					icons.Render(icons.Stop, 15)
				})
				lbl := "Queue"
				if !state.QueueFollowUps.Get() {
					lbl = "Steer"
				}
				followBtn := ui.Row().Role(ui.RoleButton).Label("Submit follow-up").Focusable().Style(
					s.Height(32),
					s.Padding(0, 12),
					s.Radius(kit.RadiusSM),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(kit.PrimaryFill(p)),
					s.BorderWidth(1),
					s.BorderColor(kit.PrimaryFill(p)),
					s.TextColor(kit.PrimaryOnFill(p)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.PrimaryHoverFill(p)), s.BorderColor(kit.PrimaryHoverFill(p))),
					s.Pressed(s.Background(kit.PrimaryPressedFill(p)), s.BorderColor(kit.PrimaryPressedFill(p))),
					kit.FocusRingShadow(t),
				)
				followBtn.OnClick(func() { submitDraft("") })
				followBtn.Children(func() {
					compactText(t, lbl, kit.PrimaryOnFill(p), s.FontWeight(s.Medium), s.NoWrap(true))
				})
				return
			}
			canSend := func() bool {
				_ = state.Draft.Edits()
				return strings.TrimSpace(state.Draft.String()) != "" || len(state.Attachments.Get()) > 0
			}
			sendBtn := ui.Row().Role(ui.RoleButton).Label("Send message").Tooltip("Send (Enter)").
				AccessDisabled(func() bool { return !canSend() }).
				Focusable().Style(
				s.Size(32),
				s.Radius(kit.RadiusSM),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Justify(s.Center),
				kit.FocusRingShadow(t),
				s.Dynamic(func() s.Attr {
					if canSend() {
						return s.Of(
							s.Background(kit.PrimaryFill(p)),
							s.TextColor(kit.PrimaryOnFill(p)),
							s.Cursor(s.CursorPointer),
							s.Hover(s.Background(kit.PrimaryHoverFill(p))),
							s.Pressed(s.Background(kit.PrimaryPressedFill(p))),
						)
					}
					return s.Of(
						s.Background(kit.Color(p.Surface2)),
						s.TextColor(kit.Color(p.TextSub)),
						s.Cursor(s.CursorDefault),
					)
				}),
			)
			sendBtn.OnClick(func() {
				submitDraft(DeliverySend)
			})
			sendBtn.Children(func() {
				icons.Render(icons.ArrowUp, kit.IconSizeControl)
			})
		})
	})
}

func renderModelPickerPopover(
	t kit.Tokens,
	panel ui.Element,
	state *SessionState,
	actions ChatActions,
	modelOpen *ui.Signal[bool],
	modelFilter *ui.Signal[string],
) {
	p := t.Palette
	panel.KeepFocus().Style(chatPopoverAttrs(t, 10, 8, s.MinWidth(300), s.MaxWidth(376))...)
	panel.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods == 0 && ev.Key == ui.KeyEscape {
			modelOpen.Set(false)
			return true
		}
		return false
	})
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
		kit.MicroLabel(t, "CLI & Model")
		ui.Spacer()
		codeHeaderAction(t, icons.Refresh, "Refresh", "Refresh models", func() {
			if actions != nil {
				actions.RefreshModels(state.AgentID.Peek(), true)
			}
		})
		kit.IconButton(kit.IconButtonProps{
			Tokens:    t,
			Label:     "Close model selector",
			Tooltip:   "Close model selector",
			Size:      kit.IconButtonCompact,
			Icon:      icons.Close,
			IconSize:  15,
			KeepFocus: true,
			OnClick:   func() { modelOpen.Set(false) },
		})
	})

	ui.Dynamic(func() {
		curAgent := effectiveAgentID(state.AgentID.Get())
		opts := make([]kit.SegmentedOption, 0, len(DefaultAgentChoices()))
		for _, ag := range DefaultAgentChoices() {
			opts = append(opts, kit.SegmentedOption{
				ID:    ag,
				Label: AgentDisplayName(ag),
				A11y:  "Agent " + ag,
				Icon:  agentIconName(ag),
			})
		}
		kit.SegmentedControl(kit.SegmentedProps{
			Tokens:    t,
			Label:     "Select CLI agent",
			Selected:  curAgent,
			KeepFocus: true,
			Options:   opts,
			OnSelect:  func(id string) { selectChatAgent(state, actions, id) },
		})
	})

	ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(kit.Color(p.Outline)))
	ui.Watch(state.AgentID.Get, func(_, _ string) {
		if modelFilter.Peek() != "" {
			modelFilter.Set("")
		}
	})
	filterBG := kit.Color(p.Raw.Background)
	if p.Raw.IsLight {
		filterBG = kit.Color(p.Surface1)
	}
	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(kit.ControlHeight),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(0, 8),
		s.Radius(kit.RadiusMD),
		s.Background(filterBG),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.Outline)),
		s.FocusWithin(s.BorderColor(kit.AccentFill(p))),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Search, 15)
		})
		filterIn := ui.TextInput(modelFilter).Placeholder("Filter models...")
		filterIn.Label("Filter models").FocusRing(false).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.Grow(1),
			s.MinWidth(0),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Padding(0),
			s.TextColor(kit.Color(p.TextMain)),
		)
		filterIn.OnTextKey(func(k ui.TextKey) bool {
			if k.Mods == 0 && k.Key == ui.KeyEscape {
				modelOpen.Set(false)
				return true
			}
			return false
		})
	})

	ui.Column().Style(
		s.Width(s.Fill),
		s.MaxHeight(216),
		s.Overflow(s.Scroll),
		s.Padding(2, 0, 6, 0),
		s.Gap(2),
	).Children(func() {
		ui.Dynamic(func() {
			curAgent := effectiveAgentID(state.AgentID.Get())
			if state.ModelsLoading.Get() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(8, 6)).Children(func() {
					icons.Render(icons.Refresh, 15)
					compactText(t, "Probing "+AgentDisplayName(curAgent)+" models...", kit.Color(p.TextSub))
				})
				return
			}
			if errMsg := strings.TrimSpace(state.ModelsError.Get()); errMsg != "" {
				ui.Column().Style(
					chatSurfaceAttrs(
						t,
						kit.Color(p.StatusWarning).Alpha(0.08),
						kit.Color(p.StatusWarning).Alpha(0.40),
						kit.RadiusMD,
						s.Width(s.Fill),
						s.Padding(10, 12),
						s.Gap(4),
					)...,
				).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Box().Style(s.TextColor(chatStatusText(p.StatusWarning, p.Surface1)), s.NoShrink(true)).Children(func() {
							icons.Render(icons.Warning, 15)
						})
						compactText(t, AgentDisplayName(curAgent)+" unavailable", kit.Color(p.TextMain), s.FontWeight(s.Medium))
					})
					compactText(t, errMsg, kit.Color(p.TextSub), s.Width(s.Fill))
				})
				return
			}

			query := strings.ToLower(strings.TrimSpace(modelFilter.Get()))
			activeID := strings.TrimSpace(state.ModelID.Get())
			if query == "" {
				modelOptionRow(t, "Model Default", "CLI Default", "Use "+AgentDisplayName(curAgent)+" default model", activeID == "", func() {
					state.ModelID.Set("")
					state.ModelLabel.Set("Default")
					modelOpen.Set(false)
					if actions != nil {
						actions.SetModel(curAgent, "", state.Effort.Peek(), state.FastMode.Peek())
					}
				})
			}

			shown := 0
			for _, mc := range state.Models.Get() {
				choice := mc
				label := strings.TrimSpace(choice.ModelLabel)
				if label == "" {
					label = choice.ModelID
				}
				if query != "" &&
					!strings.Contains(strings.ToLower(label), query) &&
					!strings.Contains(strings.ToLower(choice.ModelID), query) {
					continue
				}
				shown++
				modelOptionRow(t, "Model "+label, label, choice.ModelID, activeID == choice.ModelID, func() {
					nextAgent := effectiveAgentID(choice.AgentID)
					if strings.TrimSpace(choice.AgentID) == "" {
						nextAgent = curAgent
					}
					nextEff := state.Effort.Peek()
					if len(choice.Efforts) > 0 && !slices.Contains(choice.Efforts, nextEff) {
						nextEff = choice.DefaultEffort
					} else if len(choice.Efforts) == 0 {
						nextEff = ""
					}
					state.AgentID.Set(nextAgent)
					state.AgentLabel.Set(AgentDisplayName(nextAgent))
					state.ModelID.Set(choice.ModelID)
					state.ModelLabel.Set(label)
					state.Effort.Set(nextEff)
					modelFilter.Set("")
					modelOpen.Set(false)
					if actions != nil {
						actions.SetModel(nextAgent, choice.ModelID, nextEff, state.FastMode.Peek())
					}
				})
			}
			if query != "" && shown == 0 {
				compactText(t, "No matching models", kit.Color(p.TextSub), s.Padding(8, 6))
			}
		})
	})

	ui.Dynamic(func() {
		if state.ModelsLoading.Get() || strings.TrimSpace(state.ModelsError.Get()) != "" {
			return
		}
		efforts := []string{"low", "medium", "high"}
		showFast := false
		activeModelID := strings.TrimSpace(state.ModelID.Get())
		activeEff := strings.TrimSpace(state.Effort.Get())
		fastOn := state.FastMode.Get()
		for _, mc := range state.Models.Get() {
			if mc.ModelID == activeModelID {
				efforts = mc.Efforts
				showFast = mc.SupportsFast
				break
			}
		}
		if len(efforts) == 0 && !showFast {
			return
		}
		ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(kit.Color(p.Outline)))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
			if len(efforts) > 0 {
				kit.MicroLabel(t, "Effort", s.Margin(0, 2, 0, 0))
				effOpts := make([]kit.SegmentedOption, 0, len(efforts))
				for _, eff := range efforts {
					effOpts = append(effOpts, kit.SegmentedOption{
						ID:    eff,
						Label: formatChatEffortLabel(eff),
						A11y:  "Effort " + eff,
					})
				}
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:    t,
					Label:     "Reasoning effort",
					Selected:  activeEff,
					KeepFocus: true,
					Options:   effOpts,
					OnSelect: func(level string) {
						nextEff := level
						if state.Effort.Peek() == level {
							nextEff = ""
						}
						state.Effort.Set(nextEff)
						if actions != nil {
							actions.SetModel(state.AgentID.Peek(), state.ModelID.Peek(), nextEff, state.FastMode.Peek())
						}
					},
				})
			}
			if showFast {
				ui.Spacer()
				variant := kit.ButtonSecondary
				if fastOn {
					variant = kit.ButtonPrimary
				}
				kit.Button(kit.ButtonProps{
					Tokens:    t,
					Text:      "Fast",
					Label:     "Toggle Fast mode",
					Variant:   variant,
					KeepFocus: true,
					OnClick: func() {
						next := !state.FastMode.Peek()
						state.FastMode.Set(next)
						if actions != nil {
							actions.SetModel(state.AgentID.Peek(), state.ModelID.Peek(), state.Effort.Peek(), next)
						}
					},
				})
			}
		})
	})
}

func renderContextUsageRing(t kit.Tokens, state *SessionState) {
	p := t.Palette
	open := ui.NewSignal(false)

	ui.Dynamic(func() {
		usage := state.ContextUsage.Get()
		if usage == nil {
			return
		}
		pct := min(max(usage.Percentage, 0), 100)
		ringColor := kit.AccentFill(p)
		if usage.Critical || pct >= 85 {
			ringColor = kit.Color(p.StatusWarning)
		}
		trackColor := kit.Color(p.Outline)

		ring := ui.Box().Role(ui.RoleButton).Label(fmt.Sprintf("Context usage %.0f%%", pct)).KeepFocus().Style(
			s.Size(kit.IconButtonStandard),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(kit.RadiusSM),
			s.NoShrink(true),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
		)
		ring.OnHover(func(in bool) { open.Set(in) })
		ring.OnClick(func() { open.Set(!open.Peek()) })
		ring.Draw(func(painter *ui.Painter, rect ui.Rect) {
			cx := rect.X + rect.W/2
			cy := rect.Y + rect.H/2
			rad := min(min(rect.W, rect.H)/2-5, 9)
			var track ui.Path
			track.Circle(cx, cy, rad)
			painter.StrokePath(&track, 2, trackColor)
			if pct > 0 {
				arc := buildRingArcPath(cx, cy, rad, pct/100.0)
				painter.StrokePath(arc, 2, ringColor)
			}
		})

		ui.PopoverBase(ring, open, func(panel ui.Element) {
			panel.KeepFocus().Style(chatPopoverAttrs(t, 8, 4, s.MinWidth(200))...)
			kit.MicroLabel(t, "Context usage")
			summary := fmt.Sprintf("Context: %d / %d (%.0f%%)", usage.UsedTokens, usage.WindowTokens, pct)
			ui.Text(summary).Style(kit.MonoMicroAttrs(t, summary), s.TextColor(kit.Color(p.TextMain)))
			for _, cat := range usage.Categories {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					compactText(t, cat.Name, kit.Color(p.TextSub), s.Grow(1))
					val := fmt.Sprintf("%.0f%%", cat.Percentage)
					if cat.Deferred {
						val = fmt.Sprintf("%d tok", cat.Tokens)
					}
					kit.TabularText(val, kit.MonoMicroAttrs(t, val), s.TextColor(kit.Color(p.TextSub)))
				})
			}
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
