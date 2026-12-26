package chat

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type PromptOption struct {
	ID          string
	Label       string
	Description string
	Recommended bool
}

type PromptQuestion struct {
	ID          string
	Header      string
	Prompt      string
	MultiSelect bool
	FreeText    bool
	Options     []PromptOption
}

// Approval scope constants matching neowarpd's chat.prompt.resolve contract.
const (
	PromptScopeOnce    = "once"
	PromptScopeSession = "session"
	PromptScopeProject = "project"
	PromptScopeBot     = "allow_bot"
)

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
	AllowProject   bool
	AllowBot       bool
	Questions      []PromptQuestion
}

type PromptCardState struct {
	Request         *PromptRequest
	FontScale       *ui.Signal[int]
	StepIndex       *ui.Signal[int]
	FocusedOption   *ui.Signal[int]
	Collapsed       *ui.Signal[bool]
	EditingText     *ui.Signal[bool]
	DeclineFeedback *ui.Signal[string]
	CustomAnswers   map[string]*ui.Signal[string]
	Selected        map[string][]string
	SelectionRev    *ui.Signal[int]
	activeInput     *ui.TextInputElement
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
		if sig := s.CustomAnswers[q.ID]; sig != nil && strings.TrimSpace(sig.Peek()) != "" {
			sig.Set("")
		}
	}
	s.FocusedOption.Set(optionIndex)
	s.SelectionRev.Set(s.SelectionRev.Peek() + 1)
	return true
}

func (s *PromptCardState) setEditingInput(in *ui.TextInputElement, on bool) {
	if s == nil {
		return
	}
	if on {
		s.activeInput = in
		if s.EditingText != nil {
			s.EditingText.Set(true)
		}
		return
	}
	if s.activeInput == in || s.activeInput == nil {
		s.activeInput = nil
		if s.EditingText != nil {
			s.EditingText.Set(false)
		}
	}
}

func (s *PromptCardState) clearEditingInput() {
	if s == nil {
		return
	}
	s.activeInput = nil
	if s.EditingText != nil {
		s.EditingText.Set(false)
	}
}

func (s *PromptCardState) isInputComposing() bool {
	return s != nil && s.activeInput != nil && s.activeInput.Composing()
}

func (s *PromptCardState) Step(delta int) bool {
	if s == nil || s.Request == nil || len(s.Request.Questions) <= 1 {
		return false
	}
	next := s.StepIndex.Peek() + delta
	if next < 0 || next >= len(s.Request.Questions) {
		return false
	}
	s.clearEditingInput()
	s.StepIndex.Set(next)
	s.FocusedOption.Set(0)
	return true
}

// HasDeclineFeedback reports non-empty decline feedback (hides Allow and makes Enter decline).
func (s *PromptCardState) HasDeclineFeedback() bool {
	if s == nil {
		return false
	}
	return strings.TrimSpace(s.DeclineFeedback.Get()) != ""
}

func (s *PromptCardState) hasCurrentQuestionAnswer() bool {
	if s == nil || s.Request == nil {
		return false
	}
	_ = s.SelectionRev.Get()
	idx := min(max(s.StepIndex.Get(), 0), len(s.Request.Questions)-1)
	if idx < 0 || idx >= len(s.Request.Questions) {
		return false
	}
	q := s.Request.Questions[idx]
	if len(s.Selected[q.ID]) > 0 {
		return true
	}
	if sig := s.CustomAnswers[q.ID]; sig != nil && strings.TrimSpace(sig.Get()) != "" {
		return true
	}
	return false
}

func (s *PromptCardState) hasAnyQuestionAnswer() bool {
	if s == nil || s.Request == nil {
		return false
	}
	_ = s.SelectionRev.Get()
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
		res.Prompt = s.Request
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

// HandlePromptKey routes 1-9 picks, Up/Down options, Left/Right steps, Enter confirm/decline, and Esc collapse.
func HandlePromptKey(state *PromptCardState, k ui.KeyEvent) PromptKeyOutcome {
	if state == nil || state.Request == nil {
		return PromptKeyOutcome{}
	}
	if k.Mods&(ui.Ctrl|ui.Cmd) != 0 {
		return PromptKeyOutcome{}
	}

	if k.Key == ui.KeyEscape && k.Mods == 0 {
		if strings.TrimSpace(state.DeclineFeedback.Peek()) != "" {
			state.DeclineFeedback.Set("")
			return PromptKeyOutcome{Handled: true}
		}
		nextCollapsed := !state.Collapsed.Peek()
		if nextCollapsed {
			state.clearEditingInput()
		}
		state.Collapsed.Set(nextCollapsed)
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
		if editingText {
			return PromptKeyOutcome{Handled: true}
		}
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
			if editingText {
				return PromptKeyOutcome{Handled: true}
			}
			return PromptKeyOutcome{
				Handled:    true,
				Resolved:   true,
				Resolution: state.BuildResolution("allow", PromptScopeOnce),
			}
		}
		q, stepIdx, ok := state.CurrentQuestion()
		hasCustom := ok && q.FreeText && state.CustomAnswers[q.ID] != nil &&
			strings.TrimSpace(state.CustomAnswers[q.ID].Peek()) != ""
		if ok && !hasCustom && len(state.Selected[q.ID]) == 0 && len(q.Options) > 0 {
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
	buttonGhost
	buttonOutline
)

type approvalDigitAction struct {
	decision string
	scope    string
}

func approvalDigitActionsFor(req *PromptRequest, hasFeedback bool) []approvalDigitAction {
	if hasFeedback {
		return []approvalDigitAction{{decision: "deny"}}
	}
	out := []approvalDigitAction{{decision: "allow", scope: PromptScopeOnce}}
	if req != nil && req.AllowSession {
		out = append(out, approvalDigitAction{decision: "allow", scope: PromptScopeSession})
	}
	if req != nil && req.AllowProject {
		out = append(out, approvalDigitAction{decision: "allow", scope: PromptScopeProject})
	}
	if req != nil && req.AllowBot {
		out = append(out, approvalDigitAction{decision: "allow", scope: PromptScopeBot})
	}
	return append(out, approvalDigitAction{decision: "deny"})
}

func handleApprovalDigit(state *PromptCardState, optIdx int) PromptKeyOutcome {
	hasFeedback := strings.TrimSpace(state.DeclineFeedback.Peek()) != ""
	acts := approvalDigitActionsFor(state.Request, hasFeedback)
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

// RenderPromptCard renders an approval/question card, applying maxScrollHeight reactively without resetting state.
func RenderPromptCard(
	t kit.Tokens,
	cardState *PromptCardState,
	maxScrollHeight func() float32,
	onResolve func(PromptResolution),
) ui.Element {
	scale := DefaultFontScale
	if cardState != nil && cardState.FontScale != nil {
		scale = cardState.FontScale.Peek()
	}
	ct := resolveChatTokens(t, scale)
	req := cardState.Request
	if req != nil && req.Kind == "approval" {
		return renderApprovalPromptCard(ct, cardState, maxScrollHeight, onResolve)
	}
	return renderQuestionPromptCard(ct, cardState, maxScrollHeight, onResolve)
}

func renderPromptCollapseButton(ct chatTokens, cs *PromptCardState) {
	collapsed := cs.Collapsed
	renderHoverIconButton(ct, hoverIconButtonSpec{
		Label:   "Toggle prompt card",
		Tooltip: ct.Tokens.T(i18n.KeyChatCollapseEsc),
		OnClick: func() {
			nextCollapsed := !collapsed.Peek()
			if nextCollapsed {
				cs.clearEditingInput()
			}
			collapsed.Set(nextCollapsed)
		},
		Content: func() {
			ui.Box().Style(
				kit.ChevronMotion(),
				s.Dynamic(func() s.Attr {
					if collapsed.Get() {
						return s.Rotate(180)
					}
					return s.Rotate(0)
				}),
			).Children(func() {
				icons.Render(icons.ChevronUp, 14)
			})
		},
	})
}

func newPromptCardFrame(
	ct chatTokens,
	cs *PromptCardState,
	radius float32,
	bg, border s.Color,
	onResolve func(PromptResolution),
) ui.Element {
	card := ui.Column().Role(ui.RoleRegion).Label("Prompt card "+cs.Request.ID).Focusable().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Radius(radius),
		s.Background(bg),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(border),
		s.Overflow(s.Clip),
	)
	card.OnKey(func(k ui.KeyEvent) bool {
		if cs.isInputComposing() {
			switch k.Key {
			case ui.KeyEnter, ui.KeyEscape, ui.KeyUp, ui.KeyDown:
				return true
			}
		}
		out := HandlePromptKey(cs, k)
		if out.Resolved {
			cs.clearEditingInput()
			if onResolve != nil {
				onResolve(out.Resolution)
			}
		}
		return out.Handled
	})
	return card
}

func renderApprovalPromptCard(
	ct chatTokens,
	cardState *PromptCardState,
	maxScrollHeight func() float32,
	onResolve func(PromptResolution),
) ui.Element {
	req := cardState.Request
	detailsOpen := ui.NewSignal(false)
	card := newPromptCardFrame(ct, cardState, ChatRadiusLG, ct.SecurityBG, ct.HairlineDefault, onResolve)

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
				renderPromptCollapseButton(ct, cardState)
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
							ui.Spans(highlightShellCommandSpans(ct, req.CommandPreview, false)).Style(cmdAttrs...)
						})
					})
				}

				if hasExtraDetails {
					renderDetailsDisclosure(
						ct,
						detailsOpen,
						ct.Tokens.T(i18n.KeyChatDetails),
						ct.Tokens.T(i18n.KeyChatHideDetails),
						req.DiffPreview,
						nil,
					)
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
		fb := ui.TextInputBase(cs.DeclineFeedback).Placeholder(ct.Tokens.T(i18n.KeyChatDeclineWithFeedback))
		fb.Label("Decline feedback").Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.BodyInk),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Grow(1),
			s.MinWidth(120),
			s.Padding(4, 2),
		)
		fb.OnFocus(func(on bool) { cs.setEditingInput(fb, on) })
		ui.OnCleanup(func() { cs.setEditingInput(fb, false) })

		resolve := func(decision, scope string) func() {
			return func() {
				cs.clearEditingInput()
				if onResolve != nil {
					onResolve(cs.BuildResolution(decision, scope))
				}
			}
		}
		fb.OnTextKey(func(k ui.TextKey) bool {
			if k.Mods != 0 {
				return false
			}
			switch k.Key {
			case ui.KeyEnter:
				if strings.TrimSpace(cs.DeclineFeedback.Peek()) != "" {
					resolve("deny", "")()
				}
				return true
			case ui.KeyEscape:
				if strings.TrimSpace(cs.DeclineFeedback.Peek()) != "" {
					cs.DeclineFeedback.Set("")
					return true
				}
			case ui.KeyUp, ui.KeyDown:
				return true
			}
			return false
		})

		ui.Dynamic(func() {
			hasFeedback := cs.HasDeclineFeedback()
			ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6), s.NoShrink(true)).Children(func() {
				if hasFeedback {
					chatPromptButton(ct, ct.Tokens.T(i18n.KeyChatCancelEsc), "Cancel decline feedback", buttonGhost, func() {
						cs.DeclineFeedback.Set("")
					})
					chatPromptButton(ct, ct.Tokens.T(i18n.KeyChatDecline2), "Decline prompt", buttonPrimary, resolve("deny", ""))
					return
				}

				digit := 1
				allowText := ct.Tokens.T(i18n.KeyChatAllow)
				if req != nil && req.AllowProject {
					allowText = ct.Tokens.T(i18n.KeyShellApprovalScopeOnce)
				}
				chatPromptButtonWithDigit(ct, digit, allowText, "Allow once", buttonPrimary, resolve("allow", PromptScopeOnce))
				digit++
				if req != nil && req.AllowSession {
					chatPromptButtonWithDigit(
						ct,
						digit,
						ct.Tokens.T(i18n.KeyShellApprovalScopeSession),
						"Allow for session",
						buttonSecondary,
						resolve("allow", PromptScopeSession),
					)
					digit++
				}
				if req != nil && req.AllowProject {
					chatPromptButtonWithDigit(
						ct,
						digit,
						ct.Tokens.T(i18n.KeyShellApprovalScopeProject),
						"Allow for project",
						buttonSecondary,
						resolve("allow", PromptScopeProject),
					)
					digit++
				}
				if req != nil && req.AllowBot {
					chatPromptButtonWithDigit(
						ct,
						digit,
						ct.Tokens.T(i18n.KeyChatAllowForBot),
						"Allow for bot",
						buttonSecondary,
						resolve("allow", PromptScopeBot),
					)
					digit++
				}
				chatPromptButtonWithDigit(ct, digit, ct.Tokens.T(i18n.KeyChatDecline), "Decline prompt", buttonGhost, resolve("deny", ""))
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
	card := newPromptCardFrame(ct, cs, ChatRadiusXL, ct.CanvasBG, ct.QuestionBorder, onResolve)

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
					heading = ct.Tokens.T(i18n.KeyCommonQuestion)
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
						ui.Text(ct.Tokens.Tf(i18n.KeyChatDOfD, stepIdx+1, total)).Style(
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

			renderPromptCollapseButton(ct, cs)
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
		s.Radius(ChatRadiusSM),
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
		if stepIdx < 0 || stepIdx >= len(req.Questions) {
			return
		}
		q := req.Questions[stepIdx]

		for i, opt := range q.Options {
			optIdx := i
			optID := opt.ID
			if optID == "" {
				optID = opt.Label
			}
			chosenMemo := ui.NewMemo(func() bool {
				_ = cs.SelectionRev.Get()
				return slices.Contains(cs.Selected[q.ID], optID)
			})

			optRow := ui.Row().Role(ui.RoleButton).Label(fmt.Sprintf("Option %d %s", optIdx+1, opt.Label)).Focusable().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(10),
				s.Padding(8, 10),
				s.Radius(ChatRadiusMD),
				s.BorderWidth(1.5),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(ct.HoverBG)),
				ct.focusRingAttr(),
				s.Dynamic(func() s.Attr {
					tileBg := ct.SubtleFill
					borderCol := s.Transparent
					if chosenMemo.Get() {
						tileBg = ct.ActiveBG
						borderCol = ct.HairlineStrong
					}
					if cs.FocusedOption.Get() == optIdx {
						return s.Of(
							s.Background(tileBg),
							s.BorderColor(borderCol),
							s.Shadow(s.BoxShadow{Spread: 1.5, Color: ct.FocusRing}),
						)
					}
					return s.Of(
						s.Background(tileBg),
						s.BorderColor(borderCol),
					)
				}),
			)
			optRow.OnClick(func() {
				if cs.PickOption(optIdx) && !q.MultiSelect && stepIdx+1 < len(req.Questions) {
					cs.Step(1)
				}
			})
			optRow.Children(func() {
				ui.Box().Style(
					s.Size(22),
					s.Radius(ChatRadiusXS),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.NoShrink(true),
					s.Dynamic(func() s.Attr {
						if chosenMemo.Get() {
							return s.Of(s.Background(ct.PrimaryFill), s.TextColor(ct.PrimaryOnFill))
						}
						return s.Of(s.Background(ct.SecondaryFill), s.TextColor(ct.MutedInk))
					}),
				).Children(func() {
					ui.Show(chosenMemo, func() {
						icons.Render(icons.Check, 13)
					}, func() {
						ui.Text(fmt.Sprintf("%d", optIdx+1)).Style(
							ct.tabularSansStyle(ct.CaptionSize, s.Medium),
						)
					})
				})

				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
						ui.Text(opt.Label).Style(
							ct.sansStyle(ct.BodySize, s.Medium),
							s.TextColor(ct.StrongInk),
						)
						if opt.Recommended {
							ui.Box().Style(
								s.Radius(ChatRadiusXS),
								s.Background(ct.SuccessTint),
								s.Padding(1, 7),
							).Children(func() {
								ui.Text(ct.Tokens.T(i18n.KeyChatRecommended)).Style(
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
					s.Radius(ChatRadiusMD),
					s.Background(ct.SubtleFill),
					s.BorderWidth(1.5),
					s.BorderColor(s.Transparent),
				).Children(func() {
					ui.Box().Style(
						s.Size(22),
						s.Radius(ChatRadiusXS),
						s.Background(ct.SecondaryFill),
						s.TextColor(ct.MutedInk),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.NoShrink(true),
					).Children(func() {
						icons.Render(icons.Pencil, 12)
					})
					in := ui.TextInputBase(sig).Placeholder(ct.Tokens.T(i18n.KeyChatTypeYourOwnAnswer))
					in.Label("Custom answer").Style(
						ct.sansStyle(ct.UISize, s.Regular),
						s.TextColor(ct.BodyInk),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Grow(1),
						s.MinWidth(0),
						s.Padding(2, 0),
					)
					in.OnFocus(func(on bool) { cs.setEditingInput(in, on) })
					ui.OnCleanup(func() { cs.setEditingInput(in, false) })
					in.OnTextKey(func(k ui.TextKey) bool {
						if k.Mods == 0 && (k.Key == ui.KeyUp || k.Key == ui.KeyDown) {
							return true
						}
						return false
					})
					in.OnChange(func() {
						if !q.MultiSelect && strings.TrimSpace(sig.Peek()) != "" && len(cs.Selected[q.ID]) > 0 {
							delete(cs.Selected, q.ID)
							cs.SelectionRev.Set(cs.SelectionRev.Peek() + 1)
						}
					})
				})
			}
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(4, 0, 0, 0), s.Gap(8)).Children(func() {
			if stepIdx > 0 {
				chatPromptButton(ct, ct.Tokens.T(i18n.KeyChatBack), "Previous question", buttonGhost, func() {
					cs.Step(-1)
				})
			}
			ui.Spacer()
			ui.Dynamic(func() {
				if stepIdx+1 < len(req.Questions) {
					hasCur := cs.hasCurrentQuestionAnswer()
					if !hasCur {
						chatPromptButton(ct, ct.Tokens.T(i18n.KeyChatSkip), "Skip question", buttonOutline, func() {
							cs.Step(1)
						})
					} else {
						chatPromptButton(ct, ct.Tokens.T(i18n.KeyChatNext), "Next question", buttonPrimary, func() {
							cs.Step(1)
						})
					}
					return
				}
				hasAns := cs.hasAnyQuestionAnswer()
				if !hasAns {
					chatPromptButton(ct, ct.Tokens.T(i18n.KeyChatSkip), "Skip question", buttonOutline, func() {
						cs.clearEditingInput()
						if onResolve != nil {
							onResolve(cs.BuildResolution("skip", ""))
						}
					})
					return
				}
				chatPromptButton(ct, ct.Tokens.T(i18n.KeyChatSubmit), "Submit answer", buttonPrimary, func() {
					cs.clearEditingInput()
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
		if res.Prompt == nil {
			res.Prompt = state.ActivePrompt.Peek()
		}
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
	chatPromptButtonWithDigit(ct, 0, text, label, tone, onClick)
}

func chatPromptButtonWithDigit(
	ct chatTokens,
	digit int,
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
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		s.Height(28),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(6),
		s.Padding(0, 12),
		s.Radius(ChatRadiusSM),
		s.Background(bg),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(border),
		s.TextColor(fg),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
		s.Hover(s.Background(hoverBG), s.TextColor(hoverFG)),
		s.Pressed(s.Scale(0.97)),
		kit.ButtonPressMotion(),
		ct.focusRingAttr(),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		if digit > 0 {
			ui.Text(fmt.Sprintf("%d", digit)).Style(
				ct.tabularSansStyle(ct.MicroSize, s.Medium),
				s.Opacity(0.65),
				s.NoWrap(true),
			)
		}
		ui.Text(text).Style(ct.sansStyle(ct.UISize, s.Medium), s.NoWrap(true))
	})
}

func RenderResolutionReceipt(t kit.Tokens, receipt *ResolutionReceipt) {
	renderResolutionReceiptScaled(t, nil, receipt)
}

func renderResolutionReceiptScaled(t kit.Tokens, scaleSig *ui.Signal[int], receipt *ResolutionReceipt) {
	if receipt == nil {
		return
	}
	scale := DefaultFontScale
	if scaleSig != nil {
		scale = scaleSig.Peek()
	}
	ct := resolveChatTokens(t, scale)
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
