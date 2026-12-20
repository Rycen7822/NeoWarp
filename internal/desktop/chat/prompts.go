package chat

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// PromptOption is one selectable answer choice inside an AskUserQuestion step.
type PromptOption struct {
	ID          string
	Label       string
	Description string
	Recommended bool
}

// PromptQuestion defines one wizard step of an AskUserQuestion prompt.
type PromptQuestion struct {
	ID          string
	Header      string
	Prompt      string
	MultiSelect bool
	FreeText    bool
	Options     []PromptOption
}

// PromptRequest describes an interactive Approval or multi-question
// AskUserQuestion card displayed in the dock or SubagentSheet.
type PromptRequest struct {
	ID             string
	Kind           string
	SubagentID     string
	Title          string
	Summary        string
	CommandPreview string
	DiffPreview    string
	RiskLevel      string
	AllowSession   bool
	AllowBot       bool
	Questions      []PromptQuestion
}

// PromptCardState manages interactive focus, step wizard navigation, selections,
// collapse state, and decline feedback for a PromptRequest.
type PromptCardState struct {
	Request         *PromptRequest
	StepIndex       *ui.Signal[int]
	FocusedOption   *ui.Signal[int]
	Collapsed       *ui.Signal[bool]
	EditingText     *ui.Signal[bool]
	DeclineFeedback *ui.Signal[string]
	CustomAnswers   map[string]*ui.Signal[string]
	Selected        map[string][]string
	SelectionRev    *ui.Signal[int]
}

func NewPromptCardState(req *PromptRequest) *PromptCardState {
	st := &PromptCardState{
		Request:         req,
		StepIndex:       ui.NewSignal(0),
		FocusedOption:   ui.NewSignal(0),
		Collapsed:       ui.NewSignal(false),
		EditingText:     ui.NewSignal(false),
		DeclineFeedback: ui.NewSignal(""),
		CustomAnswers:   make(map[string]*ui.Signal[string]),
		Selected:        make(map[string][]string),
		SelectionRev:    ui.NewSignal(0),
	}
	if req != nil {
		for _, q := range req.Questions {
			st.CustomAnswers[q.ID] = ui.NewSignal("")
		}
	}
	return st
}

func (s *PromptCardState) CurrentQuestion() (PromptQuestion, int, bool) {
	if s == nil || s.Request == nil || len(s.Request.Questions) == 0 {
		return PromptQuestion{}, -1, false
	}
	idx := min(max(s.StepIndex.Peek(), 0), len(s.Request.Questions)-1)
	return s.Request.Questions[idx], idx, true
}

func (s *PromptCardState) PickOption(optionIndex int) bool {
	q, _, ok := s.CurrentQuestion()
	if !ok || optionIndex < 0 || optionIndex >= len(q.Options) {
		return false
	}
	optID := q.Options[optionIndex].ID
	if optID == "" {
		optID = q.Options[optionIndex].Label
	}
	if q.MultiSelect {
		cur := s.Selected[q.ID]
		if pos := slices.Index(cur, optID); pos >= 0 {
			s.Selected[q.ID] = slices.Delete(cur, pos, pos+1)
		} else {
			s.Selected[q.ID] = append(cur, optID)
		}
	} else {
		s.Selected[q.ID] = []string{optID}
	}
	s.FocusedOption.Set(optionIndex)
	s.SelectionRev.Set(s.SelectionRev.Peek() + 1)
	return true
}

// Step moves the wizard step by delta (-1 or +1) if within bounds.
func (s *PromptCardState) Step(delta int) bool {
	if s == nil || s.Request == nil || len(s.Request.Questions) <= 1 {
		return false
	}
	next := s.StepIndex.Peek() + delta
	if next < 0 || next >= len(s.Request.Questions) {
		return false
	}
	s.StepIndex.Set(next)
	s.FocusedOption.Set(0)
	return true
}

// HasDeclineFeedback reports whether the operator entered decline feedback,
// which hides Allow buttons and promotes Decline as Enter default.
func (s *PromptCardState) HasDeclineFeedback() bool {
	if s == nil {
		return false
	}
	return strings.TrimSpace(s.DeclineFeedback.Get()) != ""
}

func (s *PromptCardState) hasAnyQuestionAnswer() bool {
	if s == nil || s.Request == nil {
		return false
	}
	for _, q := range s.Request.Questions {
		if len(s.Selected[q.ID]) > 0 {
			return true
		}
		if sig := s.CustomAnswers[q.ID]; sig != nil && strings.TrimSpace(sig.Get()) != "" {
			return true
		}
	}
	return false
}

func (s *PromptCardState) BuildResolution(decision, scope string) PromptResolution {
	res := PromptResolution{
		Decision: decision,
		Scope:    scope,
		Answers:  make(map[string][]string, len(s.Selected)),
	}
	if s.Request != nil {
		res.RequestID = s.Request.ID
		res.SubagentID = s.Request.SubagentID
		res.Kind = s.Request.Kind
	}
	for k, v := range s.Selected {
		res.Answers[k] = slices.Clone(v)
	}
	if len(s.CustomAnswers) > 0 {
		res.CustomAnswers = make(map[string]string, len(s.CustomAnswers))
		for k, sig := range s.CustomAnswers {
			if txt := strings.TrimSpace(sig.Peek()); txt != "" {
				res.CustomAnswers[k] = txt
			}
		}
	}
	res.DeclineFeedback = strings.TrimSpace(s.DeclineFeedback.Peek())
	return res
}

type PromptKeyOutcome struct {
	Handled    bool
	Resolved   bool
	Resolution PromptResolution
}

// HandlePromptKey implements Orca's prompt card keyboard routing:
// 1-9 direct option pick, Up/Down option navigation, Left/Right wizard steps,
// Enter confirm (or Decline when feedback is non-empty), and Escape collapse.
func HandlePromptKey(state *PromptCardState, k ui.KeyEvent) PromptKeyOutcome {
	if state == nil || state.Request == nil {
		return PromptKeyOutcome{}
	}
	if k.Mods&(ui.Ctrl|ui.Cmd) != 0 {
		return PromptKeyOutcome{}
	}

	if k.Key == ui.KeyEscape && k.Mods == 0 {
		state.Collapsed.Set(!state.Collapsed.Peek())
		return PromptKeyOutcome{Handled: true}
	}

	if state.Collapsed.Peek() {
		return PromptKeyOutcome{}
	}

	editingText := state.EditingText != nil && state.EditingText.Peek()
	if k.Key >= ui.Key1 && k.Key <= ui.Key9 {
		if editingText {
			return PromptKeyOutcome{}
		}
		optIdx := int(k.Key - ui.Key1)
		if state.Request.Kind == "approval" {
			return handleApprovalDigit(state, optIdx)
		}
		if state.PickOption(optIdx) {
			q, stepIdx, _ := state.CurrentQuestion()
			if !q.MultiSelect && stepIdx+1 < len(state.Request.Questions) {
				state.Step(1)
			}
			return PromptKeyOutcome{Handled: true}
		}
		return PromptKeyOutcome{}
	}

	if k.Mods != 0 {
		return PromptKeyOutcome{}
	}

	switch k.Key {
	case ui.KeyUp, ui.KeyDown:
		q, _, ok := state.CurrentQuestion()
		if !ok || len(q.Options) == 0 {
			return PromptKeyOutcome{}
		}
		cur := state.FocusedOption.Peek()
		n := len(q.Options)
		if k.Key == ui.KeyUp {
			cur = (cur - 1 + n) % n
		} else {
			cur = (cur + 1) % n
		}
		state.FocusedOption.Set(cur)
		return PromptKeyOutcome{Handled: true}

	case ui.KeyLeft, ui.KeyRight:
		if editingText {
			return PromptKeyOutcome{}
		}
		delta := 1
		if k.Key == ui.KeyLeft {
			delta = -1
		}
		return PromptKeyOutcome{Handled: state.Step(delta)}

	case ui.KeyEnter:
		if strings.TrimSpace(state.DeclineFeedback.Peek()) != "" {
			return PromptKeyOutcome{
				Handled:    true,
				Resolved:   true,
				Resolution: state.BuildResolution("deny", ""),
			}
		}
		if state.Request.Kind == "approval" {
			return PromptKeyOutcome{
				Handled:    true,
				Resolved:   true,
				Resolution: state.BuildResolution("allow", "allow_once"),
			}
		}
		q, stepIdx, ok := state.CurrentQuestion()
		if ok && len(state.Selected[q.ID]) == 0 && len(q.Options) > 0 {
			state.PickOption(state.FocusedOption.Peek())
		}
		if ok && stepIdx+1 < len(state.Request.Questions) {
			state.Step(1)
			return PromptKeyOutcome{Handled: true}
		}
		return PromptKeyOutcome{
			Handled:    true,
			Resolved:   true,
			Resolution: state.BuildResolution("answer", ""),
		}
	}

	return PromptKeyOutcome{}
}

type buttonTone uint8

const (
	buttonSecondary buttonTone = iota
	buttonPrimary
	buttonDanger
	buttonGhost
	buttonOutline
)

type approvalActionSpec struct {
	text     string
	label    string
	decision string
	scope    string
	tone     buttonTone
}

func approvalActionsFor(req *PromptRequest, hasFeedback bool) []approvalActionSpec {
	if hasFeedback {
		return []approvalActionSpec{{
			text:     "Decline \u21b5",
			label:    "Decline prompt",
			decision: "deny",
			tone:     buttonPrimary,
		}}
	}
	out := []approvalActionSpec{{
		text:     "Allow \u21b5",
		label:    "Allow once",
		decision: "allow",
		scope:    "allow_once",
		tone:     buttonPrimary,
	}}
	if req != nil && req.AllowSession {
		out = append(out, approvalActionSpec{
			text:     "Allow for session",
			label:    "Allow for session",
			decision: "allow",
			scope:    "allow_session",
			tone:     buttonSecondary,
		})
	}
	if req != nil && req.AllowBot {
		out = append(out, approvalActionSpec{
			text:     "Allow for bot",
			label:    "Allow for bot",
			decision: "allow",
			scope:    "allow_bot",
			tone:     buttonSecondary,
		})
	}
	out = append(out, approvalActionSpec{
		text:     "Decline",
		label:    "Decline prompt",
		decision: "deny",
		tone:     buttonGhost,
	})
	return out
}

func handleApprovalDigit(state *PromptCardState, optIdx int) PromptKeyOutcome {
	hasFeedback := strings.TrimSpace(state.DeclineFeedback.Peek()) != ""
	acts := approvalActionsFor(state.Request, hasFeedback)
	if optIdx < 0 || optIdx >= len(acts) {
		return PromptKeyOutcome{}
	}
	act := acts[optIdx]
	return PromptKeyOutcome{
		Handled:    true,
		Resolved:   true,
		Resolution: state.BuildResolution(act.decision, act.scope),
	}
}

// RenderPromptCard renders an interactive Approval or multi-question
// AskUserQuestion card inside the dock or SubagentSheet, applying
// maxScrollHeight reactively without recreating card state.
func RenderPromptCard(
	t kit.Tokens,
	cardState *PromptCardState,
	maxScrollHeight func() float32,
	onResolve func(PromptResolution),
) ui.Element {
	ct := resolveChatTokens(t, DefaultFontScale)
	req := cardState.Request
	if req != nil && req.Kind == "approval" {
		return renderApprovalPromptCard(ct, cardState, maxScrollHeight, onResolve)
	}
	return renderQuestionPromptCard(ct, cardState, maxScrollHeight, onResolve)
}

func renderPromptCollapseButton(ct chatTokens, collapsed *ui.Signal[bool]) {
	btn := ui.Row().Role(ui.RoleButton).Label("Toggle prompt card").Tooltip("Collapse (Esc)").Focusable().Style(
		s.Size(24),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(ChatRadiusMD),
		s.TextColor(ct.HintInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
		ct.focusRingAttr(),
		s.NoShrink(true),
	)
	btn.OnClick(func() {
		collapsed.Set(!collapsed.Peek())
	})
	btn.Children(func() {
		ui.Show(collapsed, func() {
			icons.Render(icons.ChevronDown, 14)
		}, func() {
			icons.Render(icons.ChevronUp, 14)
		})
	})
}

func renderApprovalPromptCard(
	ct chatTokens,
	cardState *PromptCardState,
	maxScrollHeight func() float32,
	onResolve func(PromptResolution),
) ui.Element {
	req := cardState.Request
	detailsOpen := ui.NewSignal(false)

	card := ui.Column().Role(ui.RoleRegion).Label("Prompt card "+req.ID).Focusable().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Radius(ChatRadiusLG),
		s.Background(ct.SecurityBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineDefault),
		s.Overflow(s.Clip),
		ct.popoverShadowAttr(),
	)
	card.OnKey(func(k ui.KeyEvent) bool {
		out := HandlePromptKey(cardState, k)
		if out.Resolved && onResolve != nil {
			onResolve(out.Resolution)
		}
		return out.Handled
	})

	card.Children(func() {
		bodyStyle := []s.Attr{
			s.Width(s.Fill),
			s.Padding(12, 14),
			s.Gap(8),
		}
		if maxScrollHeight != nil {
			bodyStyle = append(bodyStyle, s.Dynamic(func() s.Attr {
				if !cardState.Collapsed.Get() {
					if h := maxScrollHeight(); h > 0 {
						return s.Of(s.MaxHeight(h), s.Overflow(s.Scroll))
					}
				}
				return s.Of()
			}))
		}

		ui.Column().Style(bodyStyle...).Children(func() {
			title := strings.TrimSpace(req.Title)
			if title == "" {
				title = strings.TrimSpace(req.Summary)
			}
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.ShieldQuestion, 14)
				})
				ui.Text(title).Style(
					ct.sansStyle(ct.BodySize, s.Semibold),
					s.TextColor(ct.StrongInk),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
				)
				renderPromptCollapseButton(ct, cardState.Collapsed)
			})

			ui.Show(func() bool { return !cardState.Collapsed.Get() }, func() {
				hasExtraDetails := req.DiffPreview != "" ||
					len(req.Summary) > 180 ||
					strings.Count(req.CommandPreview, "\n") >= 3 ||
					len(req.CommandPreview) > 160

				if req.Summary != "" && req.Summary != req.Title {
					ui.Dynamic(func() {
						attrs := []s.Attr{
							ct.sansStyle(ct.UISize, s.Regular),
							s.TextColor(ct.MutedInk),
							s.Width(s.Fill),
						}
						if !detailsOpen.Get() {
							attrs = append(attrs, s.MaxLines(3))
						}
						ui.Text(req.Summary).Style(attrs...)
					})
				}

				if req.CommandPreview != "" {
					ui.Dynamic(func() {
						cmdAttrs := []s.Attr{
							ct.monoStyle(ct.CodeSize),
							s.TextColor(ct.BodyInk),
							s.Width(s.Fill),
						}
						if !detailsOpen.Get() {
							cmdAttrs = append(cmdAttrs, s.MaxLines(3))
						}
						ui.Box().Style(
							s.Width(s.Fill),
							s.Radius(ChatRadiusMD),
							s.Background(ct.CodeBG),
							s.BorderWidth(ct.BorderWidth),
							s.BorderColor(ct.HairlineSubtle),
							s.Padding(7, 10),
						).Children(func() {
							ui.Text(req.CommandPreview).Style(cmdAttrs...)
						})
					})
				}

				if hasExtraDetails {
					co := ui.CollapsibleBase(detailsOpen)
					co.Trigger.Label("Details").Style(
						s.Height(24),
						s.Align(s.Center),
						s.AlignSelf(s.Start),
						s.Gap(4),
						s.Padding(0, 4),
						s.Radius(ChatRadiusSM),
						s.Background(s.Transparent),
						s.TextColor(ct.MutedInk),
						s.Cursor(s.CursorPointer),
						s.Hover(s.TextColor(ct.StrongInk)),
						ct.focusRingAttr(),
					).OnClick(func() {
						detailsOpen.Set(!detailsOpen.Peek())
					}).Children(func() {
						ui.Text(func() string {
							if detailsOpen.Get() {
								return "Hide details"
							}
							return "Details"
						}).Style(ct.sansStyle(ct.CaptionSize, s.Medium))
						renderRotatingChevron(detailsOpen, ct.HintInk)
					})
					if req.DiffPreview != "" {
						co.Panel(func(panel ui.Element) {
							panel.Style(
								s.Width(s.Fill),
								s.MaxHeight(200),
								s.Overflow(s.Scroll),
								s.Radius(ChatRadiusMD),
								s.Background(ct.CodeBG),
								s.BorderWidth(ct.BorderWidth),
								s.BorderColor(ct.HairlineSubtle),
								s.Padding(8, 10),
							)
							ui.Text(req.DiffPreview).Style(
								ct.monoStyle(ct.CodeSize),
								s.TextColor(ct.MutedInk),
								s.Width(s.Fill),
							)
						})
					}
				}
			})
		})

		ui.Show(func() bool { return !cardState.Collapsed.Get() }, func() {
			renderApprovalReplyFooter(ct, cardState, onResolve)
		})
	})

	return card
}

func renderApprovalReplyFooter(
	ct chatTokens,
	cs *PromptCardState,
	onResolve func(PromptResolution),
) {
	req := cs.Request
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Wrap(true),
		s.Gap(8),
		s.Padding(8, 12),
		s.BorderWidth(ct.BorderWidth, 0, 0, 0),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		fb := ui.TextInputBase(cs.DeclineFeedback).Placeholder("Decline with feedback...")
		fb.Label("Decline feedback").Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.BodyInk),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Grow(1),
			s.MinWidth(120),
			s.Padding(4, 2),
		)
		fb.OnFocus(func(on bool) { cs.EditingText.Set(on) })

		ui.Dynamic(func() {
			hasFeedback := cs.HasDeclineFeedback()
			ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6), s.NoShrink(true)).Children(func() {
				if hasFeedback {
					chatPromptButton(ct, "Cancel Esc", "Cancel decline feedback", buttonGhost, func() {
						cs.DeclineFeedback.Set("")
					})
					chatPromptButton(ct, "Decline \u21b5", "Decline prompt", buttonPrimary, func() {
						if onResolve != nil {
							onResolve(cs.BuildResolution("deny", ""))
						}
					})
					return
				}

				chatPromptButton(ct, "Decline", "Decline prompt", buttonGhost, func() {
					if onResolve != nil {
						onResolve(cs.BuildResolution("deny", ""))
					}
				})
				if req != nil && req.AllowSession {
					chatPromptButton(ct, "Allow for session", "Allow for session", buttonSecondary, func() {
						if onResolve != nil {
							onResolve(cs.BuildResolution("allow", "allow_session"))
						}
					})
				}
				if req != nil && req.AllowBot {
					chatPromptButton(ct, "Allow for bot", "Allow for bot", buttonSecondary, func() {
						if onResolve != nil {
							onResolve(cs.BuildResolution("allow", "allow_bot"))
						}
					})
				}
				chatPromptButton(ct, "Allow \u21b5", "Allow once", buttonPrimary, func() {
					if onResolve != nil {
						onResolve(cs.BuildResolution("allow", "allow_once"))
					}
				})
			})
		})
	})
}

func renderQuestionPromptCard(
	ct chatTokens,
	cs *PromptCardState,
	maxScrollHeight func() float32,
	onResolve func(PromptResolution),
) ui.Element {
	req := cs.Request
	card := ui.Column().Role(ui.RoleRegion).Label("Prompt card "+req.ID).Focusable().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Radius(ChatRadiusXL),
		s.Background(ct.CanvasBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.QuestionBorder),
		s.Overflow(s.Clip),
		ct.popoverShadowAttr(),
	)
	card.OnKey(func(k ui.KeyEvent) bool {
		out := HandlePromptKey(cs, k)
		if out.Resolved && onResolve != nil {
			onResolve(out.Resolution)
		}
		return out.Handled
	})

	card.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(10, 14),
			s.Background(ct.QuestionHeaderBG),
			s.BorderWidth(0, 0, ct.BorderWidth, 0),
			s.BorderColor(ct.HairlineSubtle),
		).Children(func() {
			ui.Dynamic(func() {
				stepIdx := cs.StepIndex.Get()
				heading := strings.TrimSpace(req.Title)
				if stepIdx >= 0 && stepIdx < len(req.Questions) {
					if qPrompt := strings.TrimSpace(req.Questions[stepIdx].Prompt); qPrompt != "" {
						heading = qPrompt
					} else if qHeader := strings.TrimSpace(req.Questions[stepIdx].Header); qHeader != "" {
						heading = qHeader
					}
				}
				if heading == "" {
					heading = "Question"
				}
				ui.Text(heading).Style(
					ct.sansStyle(ct.BodySize, s.Medium),
					s.TextColor(ct.StrongInk),
					s.Grow(1),
					s.MinWidth(0),
				)
			})

			if len(req.Questions) > 1 {
				ui.Dynamic(func() {
					stepIdx := cs.StepIndex.Get()
					total := len(req.Questions)
					canPrev := stepIdx > 0
					canNext := stepIdx+1 < total
					ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
						ui.Text(fmt.Sprintf("%d of %d", stepIdx+1, total)).Style(
							ct.tabularSansStyle(ct.CaptionSize, s.Regular),
							s.TextColor(ct.MutedInk),
							s.Padding(0, 4),
							s.NoWrap(true),
						)
						renderStepperButton(ct, icons.ChevronLeft, "Previous question", canPrev, func() {
							cs.Step(-1)
						})
						renderStepperButton(ct, icons.ChevronRight, "Next question", canNext, func() {
							cs.Step(1)
						})
					})
				})
			}

			renderPromptCollapseButton(ct, cs.Collapsed)
		})

		ui.Show(func() bool { return !cs.Collapsed.Get() }, func() {
			bodyStyle := []s.Attr{
				s.Width(s.Fill),
				s.Padding(10, 12),
				s.Gap(6),
			}
			if maxScrollHeight != nil {
				bodyStyle = append(bodyStyle, s.Dynamic(func() s.Attr {
					if h := maxScrollHeight(); h > 0 {
						return s.Of(s.MaxHeight(h), s.Overflow(s.Scroll))
					}
					return s.Of()
				}))
			}
			ui.Column().Style(bodyStyle...).Children(func() {
				renderQuestionWizardBody(ct, cs, onResolve)
			})
		})
	})

	return card
}

func renderStepperButton(ct chatTokens, iconName, label string, enabled bool, onClick func()) {
	fg := ct.MutedInk
	cursor := s.CursorPointer
	if !enabled {
		fg = ct.HintInk.Alpha(0.45)
		cursor = s.CursorDefault
	}
	attrs := []s.Attr{
		s.Size(24),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(ChatRadiusMD),
		s.TextColor(fg),
		s.Cursor(cursor),
		ct.focusRingAttr(),
	}
	if enabled {
		attrs = append(attrs, s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)))
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Style(attrs...)
	if enabled {
		btn.Focusable()
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		icons.Render(iconName, 14)
	})
}

func renderQuestionWizardBody(
	ct chatTokens,
	cs *PromptCardState,
	onResolve func(PromptResolution),
) {
	req := cs.Request

	ui.Dynamic(func() {
		stepIdx := cs.StepIndex.Get()
		_ = cs.SelectionRev.Get()
		focused := cs.FocusedOption.Get()
		if stepIdx < 0 || stepIdx >= len(req.Questions) {
			return
		}
		q := req.Questions[stepIdx]

		selList := cs.Selected[q.ID]
		for i, opt := range q.Options {
			optIdx := i
			optID := opt.ID
			if optID == "" {
				optID = opt.Label
			}
			chosen := slices.Contains(selList, optID)
			isFocused := focused == optIdx

			tileBg := ct.SubtleFill
			borderCol := s.Transparent
			if chosen {
				tileBg = ct.ActiveBG
				borderCol = ct.HairlineStrong
			}
			tileAttrs := []s.Attr{
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(10),
				s.Padding(8, 10),
				s.Radius(ChatRadiusLG),
				s.Background(tileBg),
				s.BorderWidth(1.5),
				s.BorderColor(borderCol),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(ct.HoverBG)),
				ct.focusRingAttr(),
			}
			if isFocused {
				tileAttrs = append(tileAttrs, s.Shadow(s.BoxShadow{Spread: 1.5, Color: ct.FocusRing}))
			}

			optRow := ui.Row().Role(ui.RoleButton).Label(fmt.Sprintf("Option %d %s", optIdx+1, opt.Label)).Focusable().Style(tileAttrs...)
			optRow.OnClick(func() { cs.PickOption(optIdx) })
			optRow.Children(func() {
				badgeBg := ct.SecondaryFill
				badgeFg := ct.MutedInk
				if chosen {
					badgeBg = ct.PrimaryFill
					badgeFg = ct.PrimaryOnFill
				}
				ui.Box().Style(
					s.Size(22),
					s.Radius(ChatRadiusSM),
					s.Background(badgeBg),
					s.TextColor(badgeFg),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.NoShrink(true),
				).Children(func() {
					if chosen {
						icons.Render(icons.Check, 13)
						return
					}
					ui.Text(fmt.Sprintf("%d", optIdx+1)).Style(
						ct.tabularSansStyle(ct.CaptionSize, s.Medium),
					)
				})

				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
						ui.Text(opt.Label).Style(
							ct.sansStyle(ct.BodySize, s.Medium),
							s.TextColor(ct.StrongInk),
						)
						if opt.Recommended {
							ui.Box().Style(
								s.Radius(ChatRadiusPill),
								s.Background(ct.SuccessTint),
								s.Padding(1, 7),
							).Children(func() {
								ui.Text("Recommended").Style(
									ct.sansStyle(ct.MicroSize, s.Medium),
									s.TextColor(ct.SuccessInk),
									s.NoWrap(true),
								)
							})
						}
					})
					if opt.Description != "" {
						ui.Text(opt.Description).Style(
							ct.sansStyle(ct.CaptionSize, s.Regular),
							s.TextColor(ct.MutedInk),
						)
					}
				})
			})
		}

		if q.FreeText {
			if sig := cs.CustomAnswers[q.ID]; sig != nil {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(10),
					s.Padding(7, 10),
					s.Radius(ChatRadiusLG),
					s.Background(ct.SubtleFill),
					s.BorderWidth(1.5),
					s.BorderColor(s.Transparent),
				).Children(func() {
					ui.Box().Style(
						s.Size(22),
						s.Radius(ChatRadiusSM),
						s.Background(ct.SecondaryFill),
						s.TextColor(ct.MutedInk),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.NoShrink(true),
					).Children(func() {
						icons.Render(icons.Pencil, 12)
					})
					in := ui.TextInputBase(sig).Placeholder("Type your own answer...")
					in.Label("Custom answer").Style(
						ct.sansStyle(ct.UISize, s.Regular),
						s.TextColor(ct.BodyInk),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Grow(1),
						s.MinWidth(0),
						s.Padding(2, 0),
					)
					in.OnFocus(func(on bool) { cs.EditingText.Set(on) })
				})
			}
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(4, 0, 0, 0), s.Gap(8)).Children(func() {
			if stepIdx > 0 {
				chatPromptButton(ct, "Back", "Previous question", buttonGhost, func() {
					cs.Step(-1)
				})
			}
			ui.Spacer()
			ui.Dynamic(func() {
				hasAns := cs.hasAnyQuestionAnswer()
				if stepIdx+1 < len(req.Questions) {
					if !hasAns {
						chatPromptButton(ct, "Skip", "Skip question", buttonOutline, func() {
							cs.Step(1)
						})
					} else {
						chatPromptButton(ct, "Next \u21b5", "Next question", buttonPrimary, func() {
							cs.Step(1)
						})
					}
					return
				}
				if !hasAns {
					chatPromptButton(ct, "Skip", "Skip question", buttonOutline, func() {
						if onResolve != nil {
							onResolve(cs.BuildResolution("skip", ""))
						}
					})
					return
				}
				chatPromptButton(ct, "Submit \u21b5", "Submit answer", buttonPrimary, func() {
					if onResolve != nil {
						onResolve(cs.BuildResolution("answer", ""))
					}
				})
			})
		})
	})
}

func resolveSessionPrompt(state *SessionState, actions ChatActions) func(PromptResolution) {
	return func(res PromptResolution) {
		state.ActivePrompt.Set(nil)
		if actions != nil {
			actions.ResolvePrompt(res)
		}
	}
}

func chatPromptButton(
	ct chatTokens,
	text, label string,
	tone buttonTone,
	onClick func(),
) {
	bg := ct.SecondaryFill
	hoverBG := ct.SecondaryHoverFill
	fg := ct.StrongInk
	hoverFG := ct.StrongInk
	border := s.Transparent
	switch tone {
	case buttonPrimary:
		bg = ct.PrimaryFill
		hoverBG = ct.PrimaryHoverFill
		fg = ct.PrimaryOnFill
		hoverFG = ct.PrimaryOnFill
	case buttonGhost:
		bg = s.Transparent
		hoverBG = ct.HoverBG
		fg = ct.MutedInk
		hoverFG = ct.StrongInk
	case buttonOutline:
		bg = s.Transparent
		hoverBG = ct.HoverBG
		fg = ct.MutedInk
		hoverFG = ct.StrongInk
		border = ct.HairlineDefault
	case buttonDanger:
		bg = ct.ErrorTint
		hoverBG = ct.ErrorInk.Alpha(0.18)
		fg = ct.ErrorInk
		hoverFG = ct.ErrorInk
		border = ct.ErrorInk.Alpha(0.35)
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		s.Height(28),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(0, 12),
		s.Radius(ChatRadiusMD),
		s.Background(bg),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(border),
		s.TextColor(fg),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
		s.Hover(s.Background(hoverBG), s.TextColor(hoverFG)),
		ct.focusRingAttr(),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(ct.sansStyle(ct.UISize, s.Medium), s.NoWrap(true))
	})
}

func promptActionButton(
	t kit.Tokens,
	text, label string,
	tone buttonTone,
	onClick func(),
) {
	ct := resolveChatTokens(t, DefaultFontScale)
	chatPromptButton(ct, text, label, tone, onClick)
}

// RenderResolutionReceipt renders the persistent answered record left in the
// transcript after an approval or question prompt is resolved.
func RenderResolutionReceipt(t kit.Tokens, receipt *ResolutionReceipt) {
	if receipt == nil {
		return
	}
	ct := resolveChatTokens(t, DefaultFontScale)
	meta := receipt.Answer
	if receipt.Device != "" {
		meta += " \u00b7 " + receipt.Device
	}
	if !receipt.Timestamp.IsZero() {
		meta += " \u00b7 " + receipt.Timestamp.Format("15:04")
	}

	if strings.EqualFold(receipt.Kind, "approval") {
		iconName := icons.ShieldCheck
		iconColor := ct.MutedInk
		lowAns := strings.ToLower(strings.TrimSpace(receipt.Answer))
		if strings.Contains(lowAns, "deny") || strings.Contains(lowAns, "declin") {
			iconName = icons.Close
			iconColor = ct.HintInk
		}
		ui.Row().Role(ui.RoleStatus).Label("Resolution receipt "+receipt.ID).Style(
			s.Width(s.Fill),
			s.MinHeight(24),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(2, 0),
		).Children(func() {
			ui.Box().Style(s.TextColor(iconColor), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 14)
			})
			ui.Text(receipt.Summary).Style(
				ct.sansStyle(ct.UISize, s.Regular),
				s.TextColor(ct.BodyInk),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
			)
			if meta != "" {
				ui.Text(meta).Style(
					ct.tabularSansStyle(ct.CaptionSize, s.Regular),
					s.TextColor(ct.HintInk),
					s.NoWrap(true),
				)
			}
		})
		return
	}

	ui.Column().Role(ui.RoleStatus).Label("Resolution receipt "+receipt.ID).Style(
		s.Width(s.Fill),
		s.BorderWidth(0, 0, 0, 2),
		s.BorderColor(ct.HairlineDefault),
		s.Padding(2, 0, 2, 10),
		s.Gap(2),
	).Children(func() {
		ui.Text(receipt.Summary).Style(
			ct.sansStyle(ct.UISize, s.Medium),
			s.TextColor(ct.BodyInk),
		)
		if meta != "" {
			ui.Text(meta).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.MutedInk),
			)
		}
	})
}
