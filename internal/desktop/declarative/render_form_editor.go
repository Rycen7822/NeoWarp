package declarative

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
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
	t := kit.ResolveTokens(rc.Tokens)
	spec, ok := rc.Spec.(viewsv1.FormSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeInvalidFormViewPayload))
	}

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
				s.Padding(6, 10),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   t.T(i18n.KeyDeclarativeLocalDraft),
					Tone:   kit.BadgeAccent,
				})
				ui.Text(t.T(i18n.KeyDeclarativeUncommittedChangesAreOwnedLocally)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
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
			kit.MicroLabel(t, labelText)
			if dirty {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   t.T(i18n.KeyDeclarativeModified),
					Tone:   kit.BadgeAccent,
				})
			}
		})

		var extraInput []s.Attr
		if validationErr != "" {
			extraInput = append(extraInput, s.BorderColor(kit.Color(p.StatusError)))
		}
		baseInputStyle := s.Of(kit.InputAttrs(t, extraInput...)...)

		if field.Kind == viewsv1.FieldBoolean {
			sig := ui.NewSignal(false)
			if rc.Controller != nil {
				sig = rc.Controller.formBoolSignal(field.ID)
			}
			cb := ui.Checkbox(sig, field.Placeholder).Label(field.Label)
			if disabled {
				cb.Disabled(true)
			}
		} else {
			sig := ui.NewSignal("")
			if rc.Controller != nil {
				sig = rc.Controller.formTextSignal(field.ID)
			}
			switch field.Kind {
			case viewsv1.FieldMultiline:
				ta := ui.TextArea(sig).Placeholder(field.Placeholder)
				ta.Label(field.Label).Style(baseInputStyle, s.MinHeight(formMultilineMinHeightPX))
				if disabled {
					ta.Disabled(true)
				}
			case viewsv1.FieldSelect:
				opts := field.Options
				if len(opts) == 0 {
					opts = []string{sig.Peek()}
				}
				sel := ui.Select(sig, opts).Label(field.Label).Style(baseInputStyle)
				if disabled {
					sel.Disabled(true)
				}
			default:
				inp := ui.TextInput(sig).Placeholder(field.Placeholder)
				if field.Kind == viewsv1.FieldNumber {
					inp.Label(field.Label).Style(baseInputStyle, kit.TabularStyle())
				} else {
					inp.Label(field.Label).Style(baseInputStyle)
				}
				if disabled {
					inp.Disabled(true)
				}
			}
		}

		if validationErr != "" {
			errFg := theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Raw.Background, theme.MinContrastText)
			ui.Text(validationErr).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(errFg)),
			)
		}
	})
}

func renderFormFooter(rc RenderContext, t kit.Tokens, spec viewsv1.FormSpec, dirty bool) {
	p := t.Palette
	r := t.Ruler
	submitLabel := spec.SubmitLabel
	if submitLabel == "" {
		submitLabel = t.T(i18n.KeyDeclarativeSubmit)
	}

	footer := ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.PanelRadius)),
		s.Padding(12, 0, 0, 0),
		s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	)
	footer.Children(func() {
		if !rc.Frozen && !rc.Envelope.ReadOnly && rc.Controller != nil {
			renderActionButton(t, submitLabel, "Submit form", true, rc.Controller.SubmitForm)
			if dirty {
				renderActionButton(t, t.T(i18n.KeyDeclarativeDiscardDraft), "Discard form draft", false, rc.Controller.DiscardDraft)
			}
			if spec.CancelActionID != "" {
				cancelID := spec.CancelActionID
				renderActionButton(t, t.T(i18n.KeyCommonCancel), "Cancel form", false, func() {
					rc.Controller.TriggerAction(cancelID, map[string]string{
						"formId": spec.FormID,
					})
				})
			}
		}
	})
}

func renderEditorView(rc RenderContext) ui.Element {
	t := kit.ResolveTokens(rc.Tokens)
	spec, ok := rc.Spec.(viewsv1.EditorSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeInvalidEditorViewPayload))
	}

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
		edState = newEditorState(
			spec.Path, spec.Language, content,
			spec.ReadOnly || rc.Envelope.ReadOnly || rc.Frozen, t,
		)
	}

	root := ui.Column().Label("Declarative Editor View").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(editorMinHeightPX),
		s.Background(kit.Color(p.Raw.Background)),
	)

	root.Children(func() {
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
					Text:    t.Tf(i18n.KeyDeclarativeDDiag, len(spec.Diagnostics)),
					Tone:    kit.BadgeWarning,
					Tabular: true,
				})
			}
			if dirty {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   t.T(i18n.KeyDeclarativeDraft),
					Tone:   kit.BadgeAccent,
				})
			}
			if !rc.Frozen && !spec.ReadOnly && !rc.Envelope.ReadOnly && rc.Controller != nil && dirty {
				renderActionButton(t, t.T(i18n.KeyDeclarativeDiscard), "Discard editor draft", false, rc.Controller.DiscardDraft)
				renderActionButton(t, t.T(i18n.KeyCommonSave), "Save editor draft", true, rc.Controller.CommitEditorDraft)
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
		kit.MicroLabel(t, t.T(i18n.KeyDeclarativeDiagnostics))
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
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
			})
		}
	})
}

func newEditorState(path, language, content string, readOnly bool, tokens kit.Tokens) *editor.State {
	buf := editor.NewBuffer(content)
	if lang := resolveEditorLanguage(path, language); lang != nil {
		buf.SetLanguage(lang)
	}
	st := &editor.State{
		Buffer:         buf,
		ReadOnly:       readOnly,
		SoftWrap:       false,
		KeepScrollbars: true,
		Label:          "Declarative Editor " + path,
	}
	applyEditorTheme(st, tokens)
	return st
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
