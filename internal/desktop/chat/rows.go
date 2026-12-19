package chat

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

func renderMessageRow(
	t kit.Tokens,
	state *SessionState,
	opts *markdown.Options,
	actions ChatActions,
	foldInfo *ui.Memo[TurnFoldResult],
	row *MessageRow,
	onRowMounted func(id string),
) {
	if row == nil {
		return
	}
	if onRowMounted != nil {
		onRowMounted(row.ID)
	}
	if row.Role == RoleUser {
		renderUserMessageRow(t, state, row)
		return
	}
	renderAssistantMessageRow(t, state, opts, actions, foldInfo, row)
}

func renderUserMessageRow(t kit.Tokens, state *SessionState, row *MessageRow) {
	p := t.Palette
	r := t.Ruler

	ui.Column().Role(ui.RoleGroup).Label("User message "+row.ID).Style(
		s.Width(s.Fill),
		s.Align(s.End),
		s.Padding(6, 0),
		s.Gap(4),
	).Children(func() {
		bubble := ui.Column().Style(
			chatSurfaceAttrs(
				t,
				kit.Color(p.Surface2),
				kit.Color(p.Outline),
				12,
				s.MaxWidth(s.Percent(82)),
				s.Padding(10, 14),
				s.Gap(float32(r.ControlRadius)),
			)...,
		)
		bubble.Children(func() {
			ui.Dynamic(func() {
				txt := row.Text.Get()
				folds := ShouldFoldUserMessage(txt)
				expanded := row.UserExpanded.Get()

				bodyAttrs := []s.Attr{s.Width(s.Fill)}
				if folds && !expanded {
					bodyAttrs = append(bodyAttrs, s.MaxHeight(UserMessageFoldedHeightPX), s.Overflow(s.Clip))
				}
				ui.Box().Style(bodyAttrs...).Children(func() {
					ui.Text(txt).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
						s.Width(s.Fill),
					)
				})

				if folds {
					btnLabel := "Show full message"
					if expanded {
						btnLabel = "Show less"
					}
					btn := ui.Row().Role(ui.RoleButton).Label(btnLabel).Focusable().Style(
						s.Align(s.Center),
						s.Gap(4),
						s.Padding(2, 6),
						s.Radius(float32(r.ControlRadius)),
						s.Cursor(s.CursorPointer),
						s.TextColor(kit.Color(p.Raw.Accent.Solid())),
						s.Hover(s.Background(kit.Color(p.Surface3))),
					)
					btn.OnClick(func() {
						state.HoldPlace()
						row.UserExpanded.Set(!row.UserExpanded.Peek())
					})
					btn.Children(func() {
						ui.Text(btnLabel).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Medium),
						)
					})
				}
			})
		})

		renderMessageRowActions(t, state, row, nil)
	})
}

func renderAssistantMessageRow(
	t kit.Tokens,
	state *SessionState,
	opts *markdown.Options,
	actions ChatActions,
	foldInfo *ui.Memo[TurnFoldResult],
	row *MessageRow,
) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	if row.ReportsFailure {
		renderFailureMessageCard(t, state, actions, row)
		return
	}

	ui.Column().Role(ui.RoleGroup).Label("Message "+row.ID).Style(
		s.Width(s.Fill),
		s.Padding(6, 0),
		s.Gap(float32(r.ControlRadius)),
	).Children(func() {
		ui.Dynamic(func() {
			if foldInfo == nil {
				return
			}
			res := foldInfo.Get()
			info, ok := res.AnchorsByRow[row.ID]
			if !ok {
				return
			}
			renderTurnFoldDisclosure(t, state, info)
		})

		ui.Dynamic(func() {
			tools := row.Tools.Get()
			if len(tools) == 0 {
				return
			}
			segs := GroupToolBlocks(row.ID, tools)
			for _, seg := range segs {
				if seg.Grouped {
					renderGroupedToolRun(t, state, actions, seg)
				} else {
					renderSingleToolBlock(t, state, actions, seg.Blocks[0])
				}
			}
		})

		if row.Receipt != nil {
			RenderResolutionReceipt(t, row.Receipt)
		}

		RenderMessageContent(t, opts, actions, row)

		if row.TurnSummary != nil && len(row.TurnSummary.Files) > 0 {
			renderTurnDiffRollup(t, state, actions, row)
		}

		ui.Show(func() bool { return row.Metadata.Get() != "" }, func() {
			compactText(t, row.Metadata.Get, kit.Color(p.TextHint), s.Padding(0, pad/2))
		})

		ui.Show(func() bool {
			return row.Done.Get() && strings.TrimSpace(row.Text.Get()) != ""
		}, func() {
			renderMessageRowActions(t, state, row, actions)
		})
	})
}

func renderSetDisclosure(
	t kit.Tokens,
	state *SessionState,
	set *ui.Set[string],
	key, a11yLabel, text string,
	panel func(ui.Element),
) {
	p := t.Palette
	r := t.Ruler
	open := ui.NewSignal(set.PeekHas(key))
	ui.Watch(func() bool { return set.Has(key) }, func(v, _ bool) {
		if open.Peek() != v {
			open.Set(v)
		}
	})
	co := ui.CollapsibleBase(open)
	co.Trigger.Label(a11yLabel).Style(
		chatCardAttrs(
			t,
			kit.Color(p.Surface1),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, float32(r.PanelRadius)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
		)...,
	).OnClick(func() {
		state.HoldPlace()
		next := !open.Peek()
		open.Set(next)
		set.Set(key, next)
	}).Children(func() {
		ui.Show(open, func() {
			icons.Render(icons.ChevronDown, 12)
		}, func() {
			icons.Render(icons.ChevronRight, 12)
		})
		compactText(t, text, kit.Color(p.TextSub))
	})
	if panel != nil {
		co.Panel(panel)
	}
}

func renderTurnFoldDisclosure(t kit.Tokens, state *SessionState, info TurnFoldInfo) {
	durText := "Worked"
	if info.Summary != nil && info.Summary.Duration > 0 {
		durText = "Worked for " + FormatDuration(info.Summary.Duration)
	}
	label := fmt.Sprintf("%s (%d steps)", durText, info.HiddenCount)
	renderSetDisclosure(t, state, state.ExpandedTurns, info.TurnID, label, label, nil)
}

func renderGroupedToolRun(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	seg ToolSegment,
) {
	renderSetDisclosure(t, state, state.ExpandedToolRuns, seg.RunKey, "Tool run "+seg.Summary, seg.Summary, func(panel ui.Element) {
		panel.Style(
			s.Width(s.Fill),
			s.Padding(4, 0, 4, 16),
			s.Gap(4),
		)
		for _, blk := range seg.Blocks {
			renderSingleToolBlock(t, state, actions, blk)
		}
	})
}

func renderSingleToolBlock(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	blk ToolBlock,
) {
	p := t.Palette
	r := t.Ruler
	verb := ToolVerb(blk.Name, blk.Status)
	headline := strings.TrimSpace(blk.Summary)
	if headline == "" {
		headline = strings.TrimSpace(verb + " " + blk.Path)
	}
	if headline == "" {
		headline = verb
	}

	ui.Column().Role(ui.RoleGroup).Label("Tool block " + blk.ID).Style(
		chatCardAttrs(
			t,
			kit.Color(p.Surface1),
			s.Width(s.Fill),
			s.Padding(6, float32(r.PanelRadius)),
			s.Gap(4),
		)...,
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			compactText(t, headline, kit.Color(p.TextMain), s.FontWeight(s.Medium), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
			if blk.Path != "" && actions != nil {
				openBtn := ui.Row().Role(ui.RoleButton).Label("Open "+blk.Path).Focusable().Style(
					s.Padding(2, 6),
					s.Radius(float32(r.ControlRadius)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.Surface2))),
				)
				openBtn.OnClick(func() { actions.OpenFile(blk.Path, blk.Line) })
				openBtn.Children(func() {
					compactText(t, blk.Path, kit.Color(p.Raw.Accent.Solid()), s.SingleLine(true))
				})
			}
			if blk.Additions > 0 || blk.Deletions > 0 {
				kit.DiffStatsBadge(t, blk.Additions, blk.Deletions)
			}
		})

		if blk.Output != "" {
			ui.Text(blk.Output).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.Width(s.Fill),
			)
		}

		if blk.DiffPatch != "" {
			renderInlineDiffCard(t, blk.Path, blk.DiffPatch)
		}
		if blk.ViewedImage != "" {
			imgPath := blk.ViewedImage
			codeHeaderAction(t, icons.ExternalLink, "Preview image", "Preview "+baseName(imgPath), func() {
				state.OpenLightbox(&LightboxImage{
					Title: baseName(imgPath),
					Path:  imgPath,
				})
			})
		}
	})
}

func renderTurnDiffRollup(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
) {
	p := t.Palette
	r := t.Ruler
	sum := row.TurnSummary
	co := ui.CollapsibleBase(row.DiffOpen)

	co.Trigger.Label("Turn diff rollup").Style(
		chatCardAttrs(
			t,
			kit.Color(p.Surface1),
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(6, float32(r.PanelRadius)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
		)...,
	).OnClick(func() {
		state.HoldPlace()
		row.DiffOpen.Set(!row.DiffOpen.Peek())
	}).Children(func() {
		icons.Render(icons.GitDiff, 14)
		compactText(t, fmt.Sprintf("%s changed", pluralCount(len(sum.Files), "file", "files")), kit.Color(p.TextMain), s.FontWeight(s.Medium))
		ui.Spacer()
		kit.DiffStatsBadge(t, sum.TotalAdditions, sum.TotalDeletions)
	})

	co.Panel(func(panel ui.Element) {
		panel.Style(s.Width(s.Fill), s.Padding(4, 0), s.Gap(6))
		for _, f := range sum.Files {
			file := f
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					compactText(t, file.Path, kit.Color(p.TextMain), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
					kit.DiffStatsBadge(t, file.Additions, file.Deletions)
					if actions != nil && file.Path != "" {
						codeHeaderAction(t, icons.ExternalLink, "Open", "Open "+file.Path, func() {
							actions.OpenFile(file.Path, 1)
						})
					}
					if file.Patch != "" {
						codeHeaderAction(t, icons.Copy, "Quote", "Quote diff "+file.Path, func() {
							state.SetSelectionQuote(&SelectionQuote{
								ID:         "quote-" + file.Path,
								SourcePath: file.Path,
								LineStart:  1,
								Text:       firstSnippetLines(file.Patch, 6),
							})
						})
					}
				})
				if file.Patch != "" {
					renderInlineDiffCard(t, file.Path, file.Patch)
				}
			})
		}
	})
}

func renderInlineDiffCard(t kit.Tokens, path, patch string) {
	p := t.Palette
	r := t.Ruler
	ds := buildInlineDiffState(t, path, patch)
	box := ui.Box().Label("Inline diff " + path).Style(
		chatCardAttrs(
			t,
			kit.Color(p.Raw.Background),
			s.Width(s.Fill),
			s.MaxHeight(InlineDiffMaxHeightPX),
			s.Overflow(s.Scroll),
		)...,
	)
	box.Children(func() {
		if ds != nil {
			editor.DiffView(ds).Style(s.Width(s.Fill), s.MinWidth(0))
			return
		}
		ui.Text(patch).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.TextColor(kit.Color(p.TextMain)),
			s.Padding(float32(r.ControlRadius)),
		)
	})
}

func buildInlineDiffState(t kit.Tokens, path, patch string) *editor.DiffState {
	if strings.TrimSpace(patch) == "" {
		return nil
	}
	files, err := editor.ParsePatch(patch)
	if err != nil || len(files) == 0 {
		return nil
	}
	fp := files[0]
	if fp.NewName == "" {
		fp.NewName = path
	}
	if fp.OldName == "" {
		fp.OldName = path
	}
	normTerm := kit.NormalizeTerminalFont(t.TerminalFont)
	ds := &editor.DiffState{
		Layout:     editor.DiffUnified,
		Editable:   false,
		Inline:     editor.DiffInlineWordAlt,
		Indicators: editor.DiffBars,
		FitContent: true,
		Font:       editor.Font{Family: normTerm.Family, Size: normTerm.Size},
		LineHeight: normTerm.LineHeight,
		Theme:      declarative.BuildDiffEditorTheme(t),
	}
	ds.SetPatch(fp)
	return ds
}

func renderFailureMessageCard(t kit.Tokens, state *SessionState, actions ChatActions, row *MessageRow) {
	p := t.Palette
	c := ui.Current()
	ui.Column().Role(ui.RoleStatus).Label("Error message " + row.ID).Style(
		chatSurfaceAttrs(
			t,
			kit.Color(p.Surface1),
			kit.Color(p.StatusError),
			10,
			s.Width(s.Fill),
			s.Margin(4, 0),
			s.Padding(10, 12),
			s.Gap(6),
		)...,
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			icons.Render(icons.Error, 14)
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "Error", Tone: kit.BadgeError})
			ui.Spacer()
			codeHeaderAction(t, icons.Swap, "Switch CLI / Model", "Switch model from error "+row.ID, func() {
				openModelPicker(state, actions)
			})
			codeHeaderAction(t, icons.Copy, "Copy", "Copy error "+row.ID, func() {
				CopyMessageMarkdown(c, row.Text.Peek())
				state.Notice.Set("Copied error details")
			})
		})
		ui.Text(row.Text.Get).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Width(s.Fill),
		)
	})
}

func renderMessageRowActions(
	t kit.Tokens,
	state *SessionState,
	row *MessageRow,
	actions ChatActions,
) {
	c := ui.Current()
	ui.Row().Style(s.Align(s.Center), s.Gap(2), s.Padding(2, 0, 0, 0)).Children(func() {
		messageIconAction(t, icons.Copy, "Copy", "Copy Markdown "+row.ID, func() {
			CopyMessageMarkdown(c, row.Text.Peek())
			state.Notice.Set("Copied to clipboard")
		})
		messageIconAction(t, icons.Swap, "Reply", "Reply to "+row.ID, func() {
			agentName := row.AgentLabel
			if agentName == "" {
				agentName = state.AgentLabel.Peek()
			}
			state.SetReplyTarget(&ReplyTarget{
				ID:         "reply-" + row.ID,
				MessageID:  row.ID,
				Author:     row.Role,
				AgentLabel: agentName,
				Excerpt:    firstSnippetLines(row.Text.Peek(), 1),
				Linked:     true,
			})
		})
		if actions != nil && row.Role == RoleAssistant {
			messageIconAction(t, icons.History, "Rewind", "Rewind to "+row.ID, func() {
				actions.RewindToMessage(row.ID)
			})
		}
	})
}

func messageIconAction(t kit.Tokens, iconName, tooltip, label string, onClick func()) {
	p := t.Palette
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().Style(
		s.Size(24),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(5),
		s.TextColor(kit.Color(p.TextHint)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRing(t),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		icons.Render(iconName, 12)
	})
}

func firstSnippetLines(text string, maxLines int) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var out []string
	for _, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			continue
		}
		out = append(out, trimmed)
		if len(out) >= maxLines {
			break
		}
	}
	joined := strings.Join(out, "\n")
	runes := []rune(joined)
	if len(runes) > 180 {
		return string(runes[:180]) + "..."
	}
	return joined
}
