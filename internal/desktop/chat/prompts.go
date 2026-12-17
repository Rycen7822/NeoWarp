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

// NewPromptCardState initializes reactive wizard state for req.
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

// CurrentQuestion returns the active wizard question and its index.
func (s *PromptCardState) CurrentQuestion() (PromptQuestion, int, bool) {
	if s == nil || s.Request == nil || len(s.Request.Questions) == 0 {
		return PromptQuestion{}, -1, false
	}
	idx := s.StepIndex.Peek()
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s.Request.Questions) {
		idx = len(s.Request.Questions) - 1
	}
	return s.Request.Questions[idx], idx, true
}

// PickOption selects optionIndex on the current question step.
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

// BuildResolution compiles the current prompt selections into a PromptResolution.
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

// PromptKeyOutcome reports how HandlePromptKey acted on a key event.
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

	case ui.KeyLeft:
		if editingText {
			return PromptKeyOutcome{}
		}
		return PromptKeyOutcome{Handled: state.Step(-1)}

	case ui.KeyRight:
		if editingText {
			return PromptKeyOutcome{}
		}
		return PromptKeyOutcome{Handled: state.Step(1)}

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

type approvalActionSpec struct {
	text        string
	label       string
	decision    string
	scope       string
	primary     bool
	destructive bool
}

func approvalActionsFor(req *PromptRequest, hasFeedback bool) []approvalActionSpec {
	if hasFeedback {
		return []approvalActionSpec{{
			text:        "Decline with feedback (Enter)",
			label:       "Decline prompt",
			decision:    "deny",
			primary:     true,
			destructive: true,
		}}
	}
	out := []approvalActionSpec{{
		text:     "1 Allow once",
		label:    "Allow once",
		decision: "allow",
		scope:    "allow_once",
		primary:  true,
	}}
	nextDigit := 2
	if req != nil && req.AllowSession {
		out = append(out, approvalActionSpec{
			text:     fmt.Sprintf("%d Allow for session", nextDigit),
			label:    "Allow for session",
			decision: "allow",
			scope:    "allow_session",
		})
		nextDigit++
	}
	if req != nil && req.AllowBot {
		out = append(out, approvalActionSpec{
			text:     fmt.Sprintf("%d Allow for bot", nextDigit),
			label:    "Allow for bot",
			decision: "allow",
			scope:    "allow_bot",
		})
		nextDigit++
	}
	out = append(out, approvalActionSpec{
		text:        fmt.Sprintf("%d Decline", nextDigit),
		label:       "Decline prompt",
		decision:    "deny",
		destructive: true,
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
	p := t.Palette
	r := t.Ruler
	req := cardState.Request
	pad := float32(r.PanelRadius)

	card := ui.Column().Role(ui.RoleRegion).Label("Prompt card "+req.ID).Focusable().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Raw.Accent)),
		s.Radius(pad),
		s.Overflow(s.Clip),
	)
	card.OnKey(func(k ui.KeyEvent) bool {
		out := HandlePromptKey(cardState, k)
		if out.Resolved && onResolve != nil {
			onResolve(out.Resolution)
		}
		return out.Handled
	})

	card.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(float32(r.ControlRadius)),
			s.Padding(float32(r.ControlRadius), pad),
			s.Background(kit.Color(p.Surface2)),
		).Children(func() {
			tone := kit.BadgeAccent
			if strings.EqualFold(req.RiskLevel, "L3") {
				tone = kit.BadgeError
			} else if strings.EqualFold(req.RiskLevel, "L2") {
				tone = kit.BadgeWarning
			}
			badgeText := "Question"
			if req.Kind == "approval" {
				badgeText = "Approval"
				if req.RiskLevel != "" {
					badgeText = req.RiskLevel + " Approval"
				}
			}
			kit.Badge(kit.BadgeProps{Tokens: t, Text: badgeText, Tone: tone})
			title := req.Title
			if title == "" {
				title = req.Summary
			}
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			toggle := ui.Row().Role(ui.RoleButton).Label("Toggle prompt card").Focusable().Style(
				s.Padding(2, 6),
				s.Radius(float32(r.ControlRadius)),
				s.Cursor(s.CursorPointer),
				s.TextColor(kit.Color(p.TextSub)),
				s.Hover(s.Background(kit.Color(p.Surface3))),
			)
			toggle.OnClick(func() { cardState.Collapsed.Set(!cardState.Collapsed.Peek()) })
			toggle.Children(func() {
				ui.Text(func() string {
					if cardState.Collapsed.Get() {
						return "Expand"
					}
					return "Esc"
				}).Style(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)))
			})
		})

		ui.Show(func() bool { return !cardState.Collapsed.Get() }, func() {
			bodyStyle := []s.Attr{
				s.Width(s.Fill),
				s.Padding(pad),
				s.Gap(float32(r.ControlRadius)),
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
				if req.Summary != "" && req.Summary != req.Title {
					ui.Text(req.Summary).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
						s.Width(s.Fill),
					)
				}
				if req.CommandPreview != "" {
					ui.Box().Style(
						s.Width(s.Fill),
						s.Padding(float32(r.ControlRadius), pad),
						s.Radius(float32(r.ControlRadius)),
						s.Background(kit.Color(p.Raw.Background)),
					).Children(func() {
						ui.Text(req.CommandPreview).Style(
							kit.ApplyTerminalFont(t.TerminalFont),
							s.TextColor(kit.Color(p.TextMain)),
						)
					})
				}
				if req.Kind == "approval" {
					renderApprovalPromptControls(t, cardState, onResolve)
				} else {
					renderQuestionWizardBody(t, cardState, onResolve)
				}
			})
		})
	})

	return card
}

func renderApprovalPromptControls(
	t kit.Tokens,
	cs *PromptCardState,
	onResolve func(PromptResolution),
) {
	p := t.Palette
	r := t.Ruler
	req := cs.Request

	fb := ui.TextInput(cs.DeclineFeedback).Placeholder("Optional feedback to decline...")
	fb.OnFocus(func(on bool) { cs.EditingText.Set(on) })
	fb.Label("Decline feedback").Style(
		kit.ApplyUIFont(t.UIFont),
		s.Width(s.Fill),
		s.Padding(4, float32(r.PanelRadius)),
		s.Background(kit.Color(p.Raw.Background)),
		s.TextColor(kit.Color(p.TextMain)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
		s.Radius(float32(r.ControlRadius)),
	)

	ui.Dynamic(func() {
		hasFeedback := cs.HasDeclineFeedback()
		acts := approvalActionsFor(req, hasFeedback)
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(float32(r.ControlRadius))).Children(func() {
			for _, spec := range acts {
				act := spec
				promptActionButton(t, act.text, act.label, act.primary, act.destructive, func() {
					if onResolve != nil {
						onResolve(cs.BuildResolution(act.decision, act.scope))
					}
				})
			}
		})
	})
}

func renderQuestionWizardBody(
	t kit.Tokens,
	cs *PromptCardState,
	onResolve func(PromptResolution),
) {
	p := t.Palette
	r := t.Ruler
	req := cs.Request

	ui.Dynamic(func() {
		stepIdx := cs.StepIndex.Get()
		_ = cs.SelectionRev.Get()
		focused := cs.FocusedOption.Get()
		if stepIdx < 0 || stepIdx >= len(req.Questions) {
			return
		}
		q := req.Questions[stepIdx]

		if len(req.Questions) > 1 {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
				for i, stepQ := range req.Questions {
					si := i
					label := stepQ.Header
					if label == "" {
						label = fmt.Sprintf("Step %d", i+1)
					}
					tone := kit.BadgeMuted
					if i == stepIdx {
						tone = kit.BadgeAccent
					}
					b := kit.Badge(kit.BadgeProps{Tokens: t, Text: label, Tone: tone})
					b.OnClick(func() {
						cs.StepIndex.Set(si)
						cs.FocusedOption.Set(0)
					})
				}
			})
		}

		ui.Text(q.Prompt).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.TextMain)),
			s.Width(s.Fill),
		)

		selList := cs.Selected[q.ID]
		for i, opt := range q.Options {
			optIdx := i
			optID := opt.ID
			if optID == "" {
				optID = opt.Label
			}
			chosen := slices.Contains(selList, optID)
			isFocused := focused == optIdx
			rowBg := p.Surface2
			if chosen {
				rowBg = p.AccentOverlay
			}
			border := p.Outline
			if isFocused || chosen {
				border = p.Raw.Accent
			}
			optRow := ui.Row().Role(ui.RoleButton).Label(fmt.Sprintf("Option %d %s", optIdx+1, opt.Label)).Focusable().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(float32(r.ControlRadius)),
				s.Padding(6, float32(r.PanelRadius)),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(rowBg)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(border)),
				s.Cursor(s.CursorPointer),
			)
			optRow.OnClick(func() { cs.PickOption(optIdx) })
			optRow.Children(func() {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf("%d", optIdx+1),
					Tone:    kit.BadgeMuted,
					Tabular: true,
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(opt.Label).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextMain)),
					)
					if opt.Description != "" {
						ui.Text(opt.Description).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
				})
				if opt.Recommended {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Recommended", Tone: kit.BadgeSuccess})
				}
			})
		}

		if q.FreeText {
			if sig := cs.CustomAnswers[q.ID]; sig != nil {
				in := ui.TextInput(sig).Placeholder("Type custom answer...")
				in.OnFocus(func(on bool) { cs.EditingText.Set(on) })
				in.Label("Custom answer").Style(
					kit.ApplyUIFont(t.UIFont),
					s.Width(s.Fill),
					s.Padding(4, float32(r.PanelRadius)),
					s.Background(kit.Color(p.Raw.Background)),
					s.TextColor(kit.Color(p.TextMain)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.Radius(float32(r.ControlRadius)),
				)
			}
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(float32(r.ControlRadius))).Children(func() {
			if stepIdx > 0 {
				promptActionButton(t, "Back", "Previous question", false, false, func() {
					cs.Step(-1)
				})
			}
			ui.Spacer()
			if stepIdx+1 < len(req.Questions) {
				promptActionButton(t, "Next", "Next question", true, false, func() {
					cs.Step(1)
				})
			} else {
				promptActionButton(t, "Submit", "Submit answer", true, false, func() {
					if onResolve != nil {
						onResolve(cs.BuildResolution("answer", ""))
					}
				})
			}
		})
	})
}

func promptActionButton(
	t kit.Tokens,
	text, label string,
	primary, destructive bool,
	onClick func(),
) {
	p := t.Palette
	r := t.Ruler
	bg := p.Surface2
	fg := p.TextMain
	border := p.Outline
	if primary && !destructive {
		bg = p.Raw.Accent
		fg = p.AccentText
		border = p.Raw.Accent
	} else if destructive {
		bg = p.Surface2
		fg = p.StatusError
		border = p.StatusError
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		s.Align(s.Center),
		s.Padding(4, float32(r.PanelRadius)),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(bg)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(border)),
		s.Cursor(s.CursorPointer),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
}

// RenderResolutionReceipt renders the persistent answered card left in the
// transcript after an approval or question prompt is resolved.
func RenderResolutionReceipt(t kit.Tokens, receipt *ResolutionReceipt) {
	if receipt == nil {
		return
	}
	p := t.Palette
	r := t.Ruler
	ui.Row().Role(ui.RoleStatus).Label("Resolution receipt "+receipt.ID).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.ControlRadius)),
		s.Padding(6, float32(r.PanelRadius)),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		icons.Render(icons.Check, 14)
		ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text(receipt.Summary).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
			)
			meta := receipt.Answer
			if receipt.Device != "" {
				meta += " \u00b7 " + receipt.Device
			}
			if !receipt.Timestamp.IsZero() {
				meta += " \u00b7 " + receipt.Timestamp.Format("15:04")
			}
			ui.Text(meta).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})
	})
}
