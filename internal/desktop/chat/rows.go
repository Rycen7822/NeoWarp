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

	ui.Column().Role(ui.RoleGroup).Label("User message "+row.ID).Style(
		s.Width(s.Fill),
		s.Align(s.End),
		s.Padding(8, 0),
		s.Gap(4),
	).Children(func() {
		bubble := ui.Column().Style(
			chatSurfaceAttrs(
				t,
				kit.Color(p.Surface2),
				kit.Color(p.Outline),
				kit.RadiusLG,
				s.MaxWidth(s.Percent(82)),
				s.Padding(10, 14),
				s.Gap(6),
			)...,
		)
		bubble.Children(func() {
			ui.Dynamic(func() {
				st := scaledChatTokens(t, state.FontScale.Get())
				txt := row.Text.Get()
				folds := ShouldFoldUserMessage(txt)
				expanded := row.UserExpanded.Get()

				bodyAttrs := []s.Attr{s.Width(s.Fill)}
				if folds && !expanded {
					bodyAttrs = append(bodyAttrs, s.MaxHeight(UserMessageFoldedHeightPX), s.Overflow(s.Clip))
				}
				ui.Box().Style(bodyAttrs...).Children(func() {
					ui.Text(txt).Style(
						kit.ApplyUIFont(st.UIFont),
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
						s.MinHeight(kit.IconButtonCompact),
						s.Align(s.Center),
						s.Gap(4),
						s.Padding(4, 10),
						s.Radius(kit.RadiusSM),
						s.BorderWidth(1),
						s.BorderColor(s.Transparent),
						s.Cursor(s.CursorPointer),
						s.TextColor(chatAccentText(p, p.Surface2)),
						s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08))),
						kit.FocusRing(t),
					)
					btn.OnClick(func() {
						state.HoldPlace()
						row.UserExpanded.Set(!row.UserExpanded.Peek())
					})
					btn.Children(func() {
						ui.Text(btnLabel).Style(
							kit.ApplyUIFont(st.UIFont),
							s.FontSize(kit.CompactFontSize(st.UIFont)),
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
		s.Padding(8, 0),
		s.Gap(6),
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
			st := scaledChatTokens(t, state.FontScale.Get())
			segs := GroupToolBlocks(row.ID, tools)
			for _, seg := range segs {
				if seg.Grouped {
					renderGroupedToolRun(st, state, actions, seg)
				} else {
					renderSingleToolBlock(st, state, actions, seg.Blocks[0])
				}
			}
		})

		if row.Receipt != nil {
			RenderResolutionReceipt(t, row.Receipt)
		}

		renderMessageContentScaled(t, state.FontScale, opts, actions, row)

		if row.TurnSummary != nil && len(row.TurnSummary.Files) > 0 {
			renderTurnDiffRollup(t, state, actions, row)
		}

		ui.Show(func() bool { return row.Metadata.Get() != "" }, func() {
			ui.Text(row.Metadata.Get).Style(
				s.Dynamic(func() s.Attr {
					return chatMonoMicroAttrs(t, row.Metadata.Get())
				}),
				s.TextColor(kit.Color(p.TextSub)),
				s.Padding(0, pad/2),
			)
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
	open := ui.NewSignal(set.PeekHas(key))
	ui.Watch(func() bool { return set.Has(key) }, func(v, _ bool) {
		if open.Peek() != v {
			open.Set(v)
		}
	})
	co := ui.CollapsibleBase(open)
	co.Trigger.Label(a11yLabel).Style(
		s.MinHeight(kit.IconButtonCompact),
		s.Align(s.Center),
		s.AlignSelf(s.Start),
		s.Gap(5),
		s.Padding(4, 8),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(1),
		s.BorderColor(s.Transparent),
		s.TextColor(kit.Color(p.TextSub)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface1)), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRing(t),
	).OnClick(func() {
		state.HoldPlace()
		next := !open.Peek()
		open.Set(next)
		set.Set(key, next)
	}).Children(func() {
		ui.Text(text).Style(chatMonoMicroAttrs(t, text), s.TextColor(kit.Color(p.TextSub)))
		ui.Show(open, func() {
			icons.Render(icons.ChevronDown, kit.IconSizeMicro)
		}, func() {
			icons.Render(icons.ChevronRight, kit.IconSizeMicro)
		})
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
	p := t.Palette
	renderSetDisclosure(t, state, state.ExpandedToolRuns, seg.RunKey, "Tool run "+seg.Summary, seg.Summary, func(panel ui.Element) {
		panel.Style(
			s.Width(s.Fill),
			s.Margin(2, 0, 2, 8),
			s.Padding(4, 0, 4, 10),
			s.BorderWidth(0, 0, 0, float32(t.Ruler.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Gap(6),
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
	verb := ToolVerb(blk.Name, blk.Status)
	headline := strings.TrimSpace(blk.Summary)
	if headline == "" {
		headline = strings.TrimSpace(verb + " " + blk.Path)
	}
	if headline == "" {
		headline = verb
	}
	hasBody := blk.Output != "" || blk.DiffPatch != "" || blk.ViewedImage != ""
	headerBg := p.Surface1
	if hasBody {
		headerBg = p.Surface2
	}
	statusIcon := icons.Terminal
	statusColor := kit.Color(p.TextSub)
	switch blk.Status {
	case ToolStatusDone:
		statusIcon = icons.Check
	case ToolStatusFailed:
		statusIcon = icons.Error
		statusColor = chatStatusText(p.StatusError, headerBg)
	}

	headerStyle := []s.Attr{s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(6, 10)}
	if hasBody {
		headerStyle = headerBarAttrs(t, kit.Color(headerBg), kit.Color(p.Outline), s.Gap(6), s.Padding(5, 10))
	}

	ui.Column().Role(ui.RoleGroup).Label("Tool block " + blk.ID).Style(
		chatSurfaceAttrs(
			t,
			kit.Color(p.Surface1),
			kit.Color(p.Outline),
			kit.RadiusMD,
			s.Width(s.Fill),
			s.Overflow(s.Clip),
		)...,
	).Children(func() {
		ui.Row().Style(headerStyle...).Children(func() {
			ui.Box().Style(s.TextColor(statusColor), s.NoShrink(true)).Children(func() {
				icons.Render(statusIcon, kit.IconSizeMicro)
			})
			if toolName := strings.TrimSpace(blk.Name); toolName != "" && !strings.EqualFold(toolName, headline) {
				kit.MicroLabel(t, toolName, s.NoShrink(true))
			}
			compactText(t, headline, kit.Color(p.TextMain), s.FontWeight(s.Medium), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
			if blk.Path != "" && actions != nil {
				openBtn := ui.Row().Role(ui.RoleButton).Label("Open "+blk.Path).Focusable().Style(
					s.MinHeight(kit.IconButtonCompact),
					s.Align(s.Center),
					s.Padding(4, 8),
					s.Radius(kit.RadiusSM),
					s.BorderWidth(1),
					s.BorderColor(s.Transparent),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08))),
					kit.FocusRing(t),
				)
				openBtn.OnClick(func() { actions.OpenFile(blk.Path, blk.Line) })
				openBtn.Children(func() {
					ui.Text(blk.Path).Style(
						chatMonoMicroAttrs(t, blk.Path),
						s.TextColor(chatAccentText(p, headerBg)),
						s.SingleLine(true),
					)
				})
			}
			if blk.Additions > 0 || blk.Deletions > 0 {
				kit.DiffStatsBadge(t, blk.Additions, blk.Deletions)
			}
		})

		if hasBody {
			ui.Column().Style(s.Width(s.Fill), s.Padding(8, 10), s.Gap(6)).Children(func() {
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
	})
}

func renderTurnDiffRollup(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	sum := row.TurnSummary
	co := ui.CollapsibleBase(row.DiffOpen)
	countLabel := fmt.Sprintf("%s changed", pluralCount(len(sum.Files), "file", "files"))

	co.Trigger.Label("Turn diff rollup").Style(
		chatSurfaceAttrs(
			t,
			kit.Color(p.Surface1),
			kit.Color(p.Outline),
			kit.RadiusMD,
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(7, 10),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			kit.FocusRing(t),
		)...,
	).OnClick(func() {
		state.HoldPlace()
		row.DiffOpen.Set(!row.DiffOpen.Peek())
	}).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.GitDiff, kit.IconSizeMicro)
		})
		ui.Text(countLabel).Style(chatMonoMicroAttrs(t, countLabel), s.TextColor(kit.Color(p.TextMain)))
		ui.Spacer()
		kit.DiffStatsBadge(t, sum.TotalAdditions, sum.TotalDeletions)
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			ui.Show(row.DiffOpen, func() {
				icons.Render(icons.ChevronDown, kit.IconSizeMicro)
			}, func() {
				icons.Render(icons.ChevronRight, kit.IconSizeMicro)
			})
		})
	})

	co.Panel(func(panel ui.Element) {
		panel.Style(s.Width(s.Fill), s.Padding(4, 0), s.Gap(6))
		for i, f := range sum.Files {
			file := f
			colAttrs := []s.Attr{s.Width(s.Fill), s.Gap(4)}
			if i > 0 {
				colAttrs = append(colAttrs, s.Padding(6, 0, 0, 0), s.BorderWidth(sep, 0, 0, 0), s.BorderColor(kit.Color(p.Outline)))
			}
			ui.Column().Style(colAttrs...).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text(file.Path).Style(
						chatMonoMicroAttrs(t, file.Path),
						s.TextColor(kit.Color(p.TextMain)),
						s.Grow(1),
						s.MinWidth(0),
						s.SingleLine(true),
					)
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
	ds := buildInlineDiffState(t, path, patch)
	box := ui.Box().Label("Inline diff " + path).Style(
		chatSurfaceAttrs(
			t,
			kit.Color(p.Raw.Background),
			kit.Color(p.Outline),
			kit.RadiusMD,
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
			s.Padding(6),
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
		Layout:         editor.DiffUnified,
		Editable:       false,
		Inline:         editor.DiffInlineWordAlt,
		Indicators:     editor.DiffBars,
		FitContent:     true,
		KeepScrollbars: false,
		Font:           editor.Font{Family: normTerm.Family, Size: normTerm.Size},
		LineHeight:     normTerm.LineHeight,
		Theme:          declarative.BuildDiffEditorTheme(t),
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
			kit.Color(p.StatusError).Alpha(0.55),
			kit.RadiusMD,
			s.Width(s.Fill),
			s.Margin(4, 0),
			s.Padding(8, 10),
			s.Gap(6),
		)...,
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Box().Style(s.TextColor(chatStatusText(p.StatusError, p.Surface1)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Error, 15)
			})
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
			s.Dynamic(func() s.Attr {
				st := scaledChatTokens(t, state.FontScale.Get())
				return s.Of(
					kit.ApplyTerminalFont(st.TerminalFont),
					s.FontSize(kit.CompactFontSize(st.UIFont)),
				)
			}),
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
	ui.Row().Style(s.Align(s.Center), s.Gap(4), s.Padding(2, 0, 0, 0)).Children(func() {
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
		s.Size(kit.IconButtonCompact),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(kit.RadiusSM),
		s.BorderWidth(1),
		s.BorderColor(s.Transparent),
		s.TextColor(kit.Color(p.TextSub)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08)), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRing(t),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		icons.Render(iconName, 15)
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
