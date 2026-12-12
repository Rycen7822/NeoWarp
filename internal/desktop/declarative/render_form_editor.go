package declarative

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	formMultilineMinHeightPX float32 = 88
	editorMinHeightPX        float32 = 240
)

func renderFormView(rc RenderContext) ui.Element {
	spec, ok := rc.Spec.(viewsv1.FormSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, "Invalid Form view payload")
	}

	t := kit.ResolveTokens(rc.Tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius) * 2
	gap := float32(r.PanelRadius) + float32(r.ControlRadius)
	draft := viewsv1.DraftState{}
	if rc.Controller != nil {
		draft = rc.Controller.DraftState()
	}

	root := ui.Column().Role(ui.RoleForm).Label("Declarative Form "+spec.FormID).Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(gap),
		s.Background(kit.Color(p.Raw.Background)),
	)

	root.Children(func() {
		if draft.HasActiveDraft {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(float32(r.PanelRadius)),
			).Children(func() {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   "Local Draft",
					Tone:   kit.BadgeAccent,
				})
				ui.Text("Uncommitted changes are owned locally by Go").Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		}

		for _, field := range spec.Fields {
			renderFormField(rc, t, field, spec.ValidationErrors[field.ID], draft.HasDirtyField(field.ID))
		}

		renderFormFooter(rc, t, spec, draft.HasActiveDraft)
	})

	return root
}

func renderFormField(
	rc RenderContext,
	t kit.Tokens,
	field viewsv1.FormField,
	validationErr string,
	dirty bool,
) {
	p := t.Palette
	r := t.Ruler
	disabled := field.ReadOnly || rc.Envelope.ReadOnly || rc.Frozen

	group := ui.Column().Label("Form field "+field.ID).Style(
		s.Width(s.Fill),
		s.Gap(float32(r.ControlRadius)),
		s.NoShrink(true),
	)
	group.Children(func() {
		// Field label row with required marker and dirty badge.
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(float32(r.ControlRadius)),
		).Children(func() {
			labelText := field.Label
			if labelText == "" {
				labelText = field.ID
			}
			if field.Required {
				labelText += " *"
			}
			ui.Text(labelText).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if dirty {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   "Modified",
					Tone:   kit.BadgeAccent,
				})
			}
		})

		inputBorder := kit.Color(p.Outline)
		if validationErr != "" {
			inputBorder = kit.Color(p.StatusError)
		}
		baseInputStyle := s.Of(
			kit.ApplyUIFont(t.UIFont),
			s.Width(s.Fill),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(inputBorder),
			s.Radius(float32(r.ControlRadius)),
			s.TextColor(kit.Color(p.TextMain)),
		)

		switch field.Kind {
		case viewsv1.FieldBoolean:
			sig := ui.NewSignal(false)
			if rc.Controller != nil {
				sig = rc.Controller.formBoolSignal(field.ID)
			}
			cb := ui.Checkbox(sig, field.Placeholder).Label(field.Label)
			if disabled {
				cb.Disabled(true)
			}

		case viewsv1.FieldMultiline:
			sig := ui.NewSignal("")
			if rc.Controller != nil {
				sig = rc.Controller.formTextSignal(field.ID)
			}
			ta := ui.TextArea(sig).
				Placeholder(field.Placeholder)
			ta.Label(field.Label).Style(baseInputStyle, s.MinHeight(formMultilineMinHeightPX))
			if disabled {
				ta.Disabled(true)
			}

		case viewsv1.FieldSelect:
			sig := ui.NewSignal("")
			if rc.Controller != nil {
				sig = rc.Controller.formTextSignal(field.ID)
			}
			opts := field.Options
			if len(opts) == 0 {
				opts = []string{sig.Peek()}
			}
			sel := ui.Select(sig, opts).Label(field.Label).Style(baseInputStyle)
			if disabled {
				sel.Disabled(true)
			}

		case viewsv1.FieldNumber:
			sig := ui.NewSignal("")
			if rc.Controller != nil {
				sig = rc.Controller.formTextSignal(field.ID)
			}
			inp := ui.TextInput(sig).Placeholder(field.Placeholder)
			inp.Label(field.Label).Style(baseInputStyle, kit.TabularStyle())
			if disabled {
				inp.Disabled(true)
			}

		default: // FieldText
			sig := ui.NewSignal("")
			if rc.Controller != nil {
				sig = rc.Controller.formTextSignal(field.ID)
			}
			inp := ui.TextInput(sig).Placeholder(field.Placeholder)
			inp.Label(field.Label).Style(baseInputStyle)
			if disabled {
				inp.Disabled(true)
			}
		}

		if validationErr != "" {
			ui.Text(validationErr).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.StatusError)),
			)
		}
	})
}

func renderFormFooter(rc RenderContext, t kit.Tokens, spec viewsv1.FormSpec, dirty bool) {
	r := t.Ruler
	submitLabel := spec.SubmitLabel
	if submitLabel == "" {
		submitLabel = "Submit"
	}

	footer := ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.PanelRadius)),
		s.Padding(float32(r.PanelRadius), 0, 0, 0),
		s.NoShrink(true),
	)
	footer.Children(func() {
		if !rc.Frozen && !rc.Envelope.ReadOnly && rc.Controller != nil {
			renderActionButton(t, submitLabel, "Submit form", true, rc.Controller.SubmitForm)
			if dirty {
				renderActionButton(t, "Discard Draft", "Discard form draft", false, rc.Controller.DiscardDraft)
			}
			if spec.CancelActionID != "" {
				cancelID := spec.CancelActionID
				renderActionButton(t, "Cancel", "Cancel form", false, func() {
					rc.Controller.TriggerAction(cancelID, map[string]string{
						"formId": spec.FormID,
					})
				})
			}
		}
	})
}

func renderEditorView(rc RenderContext) ui.Element {
	spec, ok := rc.Spec.(viewsv1.EditorSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, "Invalid Editor view payload")
	}

	t := kit.ResolveTokens(rc.Tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	var edState *editor.State
	dirty := false
	if rc.Controller != nil {
		edState = rc.Controller.EditorState()
		dirty = rc.Controller.DraftState().HasActiveDraft
	}
	if edState == nil {
		content := ""
		if spec.InitialContent != nil {
			content = *spec.InitialContent
		}
		buf := editor.NewBuffer(content)
		if lang := resolveEditorLanguage(spec.Path, spec.Language); lang != nil {
			buf.SetLanguage(lang)
		}
		edState = &editor.State{
			Buffer:   buf,
			ReadOnly: spec.ReadOnly || rc.Envelope.ReadOnly || rc.Frozen,
			Label:    "Declarative Editor " + spec.Path,
		}
		applyEditorTheme(edState, t)
	}

	root := ui.Column().Label("Declarative Editor View").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(editorMinHeightPX),
		s.Background(kit.Color(p.Raw.Background)),
	)

	root.Children(func() {
		// Compact metadata toolbar showing path, language, diagnostic count, and draft actions.
		ui.Row().Role(ui.RoleToolbar).Label("Editor toolbar").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(pad),
			s.Padding(float32(r.ControlRadius), pad*2),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
			s.NoShrink(true),
		).Children(func() {
			if spec.Path != "" {
				ui.Text(kit.ElidePathStart(spec.Path, 48)).TruncateStart().Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
			}
			if spec.Language != "" {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   spec.Language,
					Tone:   kit.BadgeMuted,
				})
			}
			if len(spec.Diagnostics) > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf("%d diag", len(spec.Diagnostics)),
					Tone:    kit.BadgeWarning,
					Tabular: true,
				})
			}
			if dirty {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   "Draft",
					Tone:   kit.BadgeAccent,
				})
			}
			if !rc.Frozen && !spec.ReadOnly && !rc.Envelope.ReadOnly && rc.Controller != nil && dirty {
				renderActionButton(t, "Discard", "Discard editor draft", false, rc.Controller.DiscardDraft)
				renderActionButton(t, "Save", "Save editor draft", true, rc.Controller.CommitEditorDraft)
			}
		})

		ui.Box().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(editorMinHeightPX),
		).Children(func() {
			editor.View(edState).Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
			)
		})

		if len(spec.Diagnostics) > 0 {
			renderEditorDiagnosticsBar(t, spec.Diagnostics)
		}
	})

	return root
}

func renderEditorDiagnosticsBar(t kit.Tokens, diags []viewsv1.EditorDiagnostic) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	bar := ui.Column().Label("Editor diagnostics").Style(
		s.Width(s.Fill),
		s.Padding(pad, pad*2),
		s.Gap(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	)
	bar.Children(func() {
		limit := min(len(diags), 5)
		for i := 0; i < limit; i++ {
			d := diags[i]
			tone := kit.BadgeMuted
			switch strings.ToLower(strings.TrimSpace(d.Severity)) {
			case "error":
				tone = kit.BadgeError
			case "warning", "warn":
				tone = kit.BadgeWarning
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(pad),
			).Children(func() {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf("L%d", max(d.Line, 1)),
					Tone:    tone,
					Tabular: true,
				})
				ui.Text(d.Message).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
			})
		}
	})
}

func applyEditorTheme(st *editor.State, tokens kit.Tokens) {
	if st == nil {
		return
	}
	t := kit.ResolveTokens(tokens)
	p := t.Palette
	normTerm := kit.NormalizeTerminalFont(t.TerminalFont)
	uiTheme := theme.ToUIThemeWithRuler(p, t.Ruler)
	kit.ApplyUIFontTheme(uiTheme, t.UIFont)

	st.Font = editor.Font{
		Family: normTerm.Family,
		Size:   normTerm.Size,
	}
	st.LineHeight = normTerm.LineHeight
	st.Theme = theme.ToEditorTheme(p, uiTheme)
}

func resolveEditorLanguage(path, language string) *editor.Language {
	if path != "" {
		if lang := editor.LanguageFor(path); lang != nil {
			return lang
		}
	}
	langName := strings.TrimSpace(strings.ToLower(language))
	if langName == "" {
		return nil
	}
	return editor.LanguageFor("file." + langName)
}

func convertEditorDiagnostics(buf *editor.Buffer, in []viewsv1.EditorDiagnostic) []editor.Diagnostic {
	if buf == nil || len(in) == 0 {
		return nil
	}
	lineCount := buf.LineCount()
	out := make([]editor.Diagnostic, 0, len(in))
	for _, d := range in {
		lineIdx := max(d.Line-1, 0)
		if lineCount > 0 && lineIdx >= lineCount {
			lineIdx = lineCount - 1
		}
		col := max(d.Column-1, 0)
		start := buf.Offset(editor.Pos{Line: lineIdx, Col: col})
		lineText := ""
		if lineCount > 0 {
			lineText = buf.Line(lineIdx)
		}
		endCol := len(lineText)
		if endCol < col {
			endCol = col
		}
		end := buf.Offset(editor.Pos{Line: lineIdx, Col: endCol})
		if end < start {
			end = start
		}
		out = append(out, editor.Diagnostic{
			Start:    start,
			End:      end,
			Severity: mapDiagnosticSeverity(d.Severity),
			Message:  d.Message,
		})
	}
	return out
}

func mapDiagnosticSeverity(sev string) editor.Severity {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "error":
		return editor.SeverityError
	case "warning", "warn":
		return editor.SeverityWarning
	case "hint":
		return editor.SeverityHint
	default:
		return editor.SeverityInfo
	}
}
