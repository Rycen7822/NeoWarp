package chat

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

const (
	turnDiffRollupVisibleCap = 5
	copyConfirmDuration      = 1500 * time.Millisecond
	streamRevealFallbackMS   = 300 * time.Millisecond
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
	if row.NoticeKind != "" {
		renderNoticeDividerRow(t, state, row)
		return
	}
	if row.Role == RoleUser {
		renderUserMessageRow(t, state, opts, actions, row)
		return
	}
	renderAssistantMessageRow(t, state, opts, actions, foldInfo, row)
}

func rowTopMarginAttr(state *SessionState, row *MessageRow) s.Attr {
	return s.Dynamic(func() s.Attr {
		top := computeRowTopMargin(state.Rows.Get(), row)
		return s.Margin(top, 0, 0, 0)
	})
}

func isLatestCompletedAssistant(rows []*MessageRow, row *MessageRow) bool {
	if row == nil || row.Role != RoleAssistant || row.ReportsFailure || row.NoticeKind != "" {
		return false
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r == nil || r.NoticeKind != "" || r.ReportsFailure {
			continue
		}
		if r.Role == RoleAssistant {
			return r.ID == row.ID
		}
	}
	return false
}

func cloneMarkdownOptions(base *markdown.Options) *markdown.Options {
	if base == nil {
		return nil
	}
	var th *markdown.Theme
	if base.Theme != nil {
		cp := *base.Theme
		th = &cp
	}
	return &markdown.Options{
		Theme:              th,
		Extensions:         base.Extensions,
		PreserveLineBreaks: base.PreserveLineBreaks,
		OnLink:             base.OnLink,
		LinkMenu:           base.LinkMenu,
		Preview:            base.Preview,
		LinkIcon:           base.LinkIcon,
		LinkColor:          base.LinkColor,
		OnTask:             base.OnTask,
		Resolve:            base.Resolve,
		CodeLink:           base.CodeLink,
		Anchor:             base.Anchor,
		AnchorBlock:        base.AnchorBlock,
		LoadImage:          base.LoadImage,
		CodeBlock:          base.CodeBlock,
		Code:               base.Code,
		WrapCode:           base.WrapCode,
		Math:               base.Math,
		InlineMath:         base.InlineMath,
		HTML:               base.HTML,
		Block:              base.Block,
		Reveal:             base.Reveal,
		ShareSelection:     base.ShareSelection,
	}
}

func buildUserMarkdownOptions(t kit.Tokens, ct chatTokens, base *markdown.Options, actions ChatActions) *markdown.Options {
	out := cloneMarkdownOptions(base)
	if out == nil || out.Theme == nil {
		built, _ := BuildChatMarkdownOptions(t, ct.FontScale, actions, nil)
		out = built
	}
	if out == nil {
		out = &markdown.Options{}
	}
	if out.Theme != nil {
		out.Theme.FontSize = ct.BodySize
		out.Theme.Font = ct.UIFontFamily
		out.Theme.CodeFont = ct.MonoFontFamily
		out.Theme.LineHeight = 1.5
		out.Theme.BlockSpacing = 0.65
		out.Theme.Text = ct.BodyInk
		out.Theme.Strong = ct.StrongInk
		out.Theme.Muted = ct.MutedInk
		out.Theme.Link = ct.LinkInk
		out.Theme.Code = ct.BodyInk
		out.Theme.CodeBackground = ct.InlineCodeBG
		out.Theme.CodeBlockBackground = ct.CodeBG
		out.Theme.CodeBlockBorder = ct.HairlineSubtle
		out.Theme.CodeBlockRadius = ChatRadiusLG
		out.Theme.QuoteBar = ct.HairlineStrong
		out.Theme.QuoteText = ct.MutedInk
		out.Theme.Rule = ct.HairlineSubtle
	}
	out.PreserveLineBreaks = true
	return out
}

func buildReasoningMarkdownOptions(t kit.Tokens, ct chatTokens, actions ChatActions) *markdown.Options {
	opts := buildUserMarkdownOptions(t, ct, nil, actions)
	if opts.Theme != nil {
		opts.Theme.FontSize = ct.UISize
		opts.Theme.Text = ct.MutedInk
		opts.Theme.Strong = ct.BodyInk
		opts.Theme.Muted = ct.HintInk
		opts.Theme.Code = ct.MutedInk
		opts.Theme.CodeColors = &markdown.CodeColors{Text: ct.MutedInk}
	}
	return opts
}

func isImageAttachment(att Attachment) bool {
	if att.Thumb != nil {
		return true
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(att.MimeType)), "image/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(att.Name + att.Path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg":
		return true
	default:
		return false
	}
}

func formatCompactBytes(n int64) string {
	switch {
	case n <= 0:
		return ""
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

func formatMessageTime(ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	now := time.Now()
	if ts.Year() == now.Year() && ts.YearDay() == now.YearDay() {
		return ts.Format("15:04")
	}
	return ts.Format("Jan 2 15:04")
}

func renderUserAttachments(ct chatTokens, state *SessionState, actions ChatActions, atts []Attachment) {
	if len(atts) == 0 {
		return
	}
	var images []Attachment
	var files []Attachment
	for _, a := range atts {
		if isImageAttachment(a) {
			images = append(images, a)
		} else {
			files = append(files, a)
		}
	}

	if len(images) > 0 {
		gallery := make([]LightboxImage, len(images))
		for i, img := range images {
			title := img.Name
			if title == "" {
				title = baseName(img.Path)
			}
			var natW, natH float32
			var src ui.ImageSource
			if img.Thumb != nil {
				w, h := img.Thumb.Size()
				natW, natH = float32(w), float32(h)
				src = img.Thumb
			}
			gallery[i] = LightboxImage{
				AttachmentID: img.ID,
				Title:        title,
				Path:         img.Path,
				Source:       src,
				NaturalW:     natW,
				NaturalH:     natH,
			}
		}
		ui.Row().Style(s.Wrap(true), s.Gap(6)).Children(func() {
			for i, img := range images {
				idx := i
				title := img.Name
				if title == "" {
					title = baseName(img.Path)
				}
				tile := ui.Box().Role(ui.RoleButton).Label("Preview "+title).Tooltip(title).Focusable().Style(
					s.Size(80),
					s.Radius(ChatRadiusMD),
					s.Background(ct.SubtleFill),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineSubtle),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Overflow(s.Clip),
					s.Cursor(s.CursorPointer),
					ct.focusRingAttr(),
				)
				tile.OnClick(func() {
					state.OpenLightboxGallery(gallery, idx)
				})
				tile.Children(func() {
					if img.Thumb != nil {
						ui.Image(img.Thumb).Fit(ui.Cover).Style(s.Size(80))
						return
					}
					ui.Box().Style(s.TextColor(ct.MutedInk)).Children(func() {
						icons.Render(icons.Image, 22)
					})
				})
			}
		})
	}

	if len(files) > 0 {
		ui.Row().Style(s.Wrap(true), s.Gap(6)).Children(func() {
			for _, f := range files {
				file := f
				name := file.Name
				if name == "" {
					name = baseName(file.Path)
				}
				ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(name)), ".")
				meta := ext
				if sz := formatCompactBytes(file.SizeBytes); sz != "" {
					if meta != "" {
						meta += " \u00b7 " + sz
					} else {
						meta = sz
					}
				}
				card := ui.Row().Role(ui.RoleButton).Label("Open attachment "+name).Tooltip(file.Path).Focusable().Style(
					s.MaxWidth(288),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(6, 8),
					s.Radius(ChatRadiusMD),
					s.Background(ct.SubtleFill),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineSubtle),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.HoverBG)),
					ct.focusRingAttr(),
				)
				if actions != nil && file.Path != "" {
					card.OnClick(func() { actions.OpenFile(file.Path, 0) })
				}
				card.Children(func() {
					ui.Box().Style(
						s.Size(32),
						s.Radius(ChatRadiusSM),
						s.Background(ct.HoverBG),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.NoShrink(true),
						s.TextColor(ct.MutedInk),
					).Children(func() {
						icons.Render(icons.File, 16)
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
						ui.Text(name).Style(
							ct.sansStyle(ct.UISize, s.Medium),
							s.TextColor(ct.StrongInk),
							s.MaxLines(2),
						)
						if meta != "" {
							ui.Text(meta).Style(
								ct.tabularSansStyle(ct.MicroSize, s.Regular),
								s.TextColor(ct.MutedInk),
								s.SingleLine(true),
							)
						}
					})
				})
			}
		})
	}
}

func renderUserReplyQuoteChip(ct chatTokens, state *SessionState, reply *ReplyTarget) {
	if reply == nil {
		return
	}
	who := "You"
	if reply.Author != RoleUser {
		who = strings.TrimSpace(reply.AgentLabel)
		if who == "" {
			who = "Assistant"
		}
	}
	excerpt := firstSnippetLines(reply.Excerpt, 1)
	chip := ui.Row().Role(ui.RoleButton).Label("Quoted message from "+who).Focusable().Style(
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 8),
		s.Radius(ChatRadiusMD),
		s.Background(ct.SubtleFill),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG)),
		ct.focusRingAttr(),
	)
	if reply.MessageID != "" {
		chip.OnClick(func() { state.RevealRow(reply.MessageID) })
	}
	chip.Children(func() {
		ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Reply, 12)
		})
		ui.Text(who).Style(
			ct.sansStyle(ct.UISize, s.Medium),
			s.TextColor(ct.StrongInk),
			s.NoWrap(true),
		)
		if excerpt != "" {
			ui.Text(excerpt).Style(
				ct.sansStyle(ct.UISize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
			)
		}
	})
}

func renderUserMessageRow(
	t kit.Tokens,
	state *SessionState,
	opts *markdown.Options,
	actions ChatActions,
	row *MessageRow,
) {
	hovered := ui.NewSignal(false)
	actionFocus := ui.NewSignal(0)

	root := ui.Column().Role(ui.RoleGroup).Label("User message "+row.ID).Style(
		s.Width(s.Fill),
		s.Align(s.End),
		s.Gap(4),
		rowTopMarginAttr(state, row),
	)
	root.OnHover(func(in bool) { hovered.Set(in) })
	root.Children(func() {
		ui.Dynamic(func() {
			ct := resolveChatTokens(t, state.FontScale.Get())
			txt := row.Text.Get()
			folds := ShouldFoldUserMessage(txt)
			expanded := row.UserExpanded.Get()
			userOpts := buildUserMarkdownOptions(t, ct, opts, actions)

			bubble := ui.Column().Style(
				s.MaxWidth(s.Percent(80)),
				s.Radius(ChatRadiusXL),
				s.Background(ct.UserBubbleBG),
				s.BorderWidth(ct.BorderWidth),
				s.BorderColor(ct.HairlineSubtle),
				s.Padding(10, 14),
				s.Gap(6),
			)
			bubble.Children(func() {
				if len(row.Attachments) > 0 {
					renderUserAttachments(ct, state, actions, row.Attachments)
				}
				if row.Reply != nil {
					renderUserReplyQuoteChip(ct, state, row.Reply)
				}
				if strings.TrimSpace(txt) != "" {
					folded := folds && !expanded
					bodyAttrs := []s.Attr{s.Width(s.Fill)}
					if folded {
						bodyAttrs = append(bodyAttrs, s.MaxHeight(UserMessageFoldedHeightPX), s.Overflow(s.Clip))
					}
					body := ui.Box().Style(bodyAttrs...)
					if folded {
						fadeBG := ct.UserBubbleBG
						body.DrawOver(func(p *ui.Painter, r ui.Rect) {
							fadeH := min(float32(28), r.H)
							if fadeH <= 0 {
								return
							}
							fadeRect := ui.Rect{X: r.X, Y: r.Y + r.H - fadeH, W: r.W, H: fadeH}
							p.FillGradient(fadeRect, ui.LinearGradient{
								From:  fadeBG.Alpha(0),
								To:    fadeBG,
								Angle: 180,
							}, 0)
						})
					}
					body.Children(func() {
						markdown.View(txt, userOpts).Style(s.Width(s.Fill))
					})
				}

				if folds {
					btnLabel := "Show more"
					if expanded {
						btnLabel = "Show less"
					}
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
						btn := ui.Row().Role(ui.RoleButton).Label(btnLabel).Focusable().Style(
							s.Height(24),
							s.Align(s.Center),
							s.Padding(0, 8),
							s.Radius(ChatRadiusSM),
							s.Background(s.Transparent),
							s.Cursor(s.CursorPointer),
							s.TextColor(ct.MutedInk),
							s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
							ct.focusRingAttr(),
						)
						btn.OnClick(func() {
							state.HoldPlace()
							row.UserExpanded.Set(!row.UserExpanded.Peek())
						})
						btn.Children(func() {
							ui.Text(btnLabel).Style(
								ct.sansStyle(ct.CaptionSize, s.Medium),
								s.NoWrap(true),
							)
						})
					})
				}
			})
		})

		renderMessageRowActions(t, state, row, actions, hovered, actionFocus, false)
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
	if row.ReportsFailure {
		renderFailureMessageCard(t, state, actions, row)
		return
	}

	hovered := ui.NewSignal(false)
	actionFocus := ui.NewSignal(0)

	c := ui.Current()
	wasStreaming := row.Streaming.Peek()
	revealed := ui.NewSignal(row.Done.Peek() && !row.Streaming.Peek())
	var cancelReveal func()
	ui.Watch(func() bool { return row.Done.Get() && !row.Streaming.Get() }, func(done, _ bool) {
		if cancelReveal != nil {
			cancelReveal()
			cancelReveal = nil
		}
		if !done {
			wasStreaming = true
			if revealed.Peek() {
				revealed.Set(false)
			}
			return
		}
		if !wasStreaming || c == nil {
			revealed.Set(true)
			return
		}
		cancelReveal = c.After(streamRevealFallbackMS, func() {
			revealed.Set(true)
		})
	})
	ui.OnCleanup(func() {
		if cancelReveal != nil {
			cancelReveal()
		}
	})

	root := ui.Column().Role(ui.RoleGroup).Label("Message "+row.ID).Style(
		s.Width(s.Fill),
		s.Gap(6),
		rowTopMarginAttr(state, row),
	)
	root.OnHover(func(in bool) { hovered.Set(in) })
	root.Children(func() {
		ui.Dynamic(func() {
			if foldInfo == nil {
				return
			}
			res := foldInfo.Get()
			info, ok := res.AnchorsByRow[row.ID]
			if !ok {
				return
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			renderTurnFoldDisclosure(ct, state, info)
		})

		ui.Dynamic(func() {
			tools := row.Tools.Get()
			if len(tools) == 0 {
				return
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			segs := GroupToolBlocks(row.ID, tools)
			for _, seg := range segs {
				if seg.Grouped {
					renderGroupedToolRun(t, ct, state, actions, row, seg)
				} else {
					renderToolBlock(t, ct, state, actions, row, seg.Blocks[0])
				}
			}
		})

		if row.Receipt != nil {
			RenderResolutionReceipt(t, row.Receipt)
		}

		if row.Role == RoleReasoning {
			ui.Dynamic(func() {
				txt := strings.TrimSpace(row.Text.Get())
				if txt == "" {
					return
				}
				ct := resolveChatTokens(t, state.FontScale.Get())
				blk := ToolBlock{
					ID:             row.ID + "-reasoning",
					Kind:           "thinking",
					Name:           "thinking",
					Output:         txt,
					Status:         ToolStatusDone,
					ActiveThinking: row.Streaming.Get(),
				}
				if row.Streaming.Get() {
					blk.Status = ToolStatusRunning
				}
				renderReasoningBlock(t, ct, state, actions, row, blk)
			})
		} else {
			renderMessageContentScaled(t, state.FontScale, opts, actions, row)
		}

		if row.TurnSummary != nil && len(row.TurnSummary.Files) > 0 {
			renderTurnDiffRollup(t, state, actions, row)
		}

		ui.Show(func() bool { return row.Metadata.Get() != "" }, func() {
			ui.Dynamic(func() {
				ct := resolveChatTokens(t, state.FontScale.Get())
				ui.Text(row.Metadata.Get).Style(
					ct.sansStyle(ct.CaptionSize, s.Regular),
					s.TextColor(ct.HintInk),
				)
			})
		})

		ui.Show(func() bool {
			return row.Role == RoleAssistant &&
				row.Done.Get() &&
				!row.Streaming.Get() &&
				revealed.Get() &&
				strings.TrimSpace(row.Text.Get()) != ""
		}, func() {
			renderMessageRowActions(t, state, row, actions, hovered, actionFocus, true)
		})
	})
}

func renderRotatingChevron(open *ui.Signal[bool], color s.Color) {
	ui.Box().Style(
		s.TextColor(color),
		s.NoShrink(true),
		s.Dynamic(func() s.Attr {
			if open.Get() {
				return s.Rotate(90)
			}
			return s.Rotate(0)
		}),
	).Children(func() {
		icons.Render(icons.ChevronRight, 12)
	})
}

func renderTurnFoldDisclosure(ct chatTokens, state *SessionState, info TurnFoldInfo) {
	durText := "Worked"
	if info.Summary != nil && info.Summary.Duration > 0 {
		durText = "Worked for " + FormatDuration(info.Summary.Duration)
	}
	tip := fmt.Sprintf("%s (%s)", durText, pluralCount(info.HiddenCount, "step", "steps"))

	open := ui.NewSignal(state.ExpandedTurns.PeekHas(info.TurnID))
	ui.Watch(func() bool { return state.ExpandedTurns.Has(info.TurnID) }, func(v, _ bool) {
		if open.Peek() != v {
			open.Set(v)
		}
	})

	co := ui.CollapsibleBase(open)
	co.Trigger.Label(durText).Tooltip(tip).Style(
		s.MinHeight(24),
		s.Align(s.Center),
		s.AlignSelf(s.Start),
		s.Gap(6),
		s.Padding(2, 0),
		s.Radius(ChatRadiusSM),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(ct.BodyInk)),
		ct.focusRingAttr(),
	).OnClick(func() {
		state.HoldPlace()
		next := !open.Peek()
		open.Set(next)
		state.ExpandedTurns.Set(info.TurnID, next)
	}).Children(func() {
		ui.Text(durText).Style(ct.sansStyle(ct.BodySize, s.Regular), s.NoWrap(true))
		renderRotatingChevron(open, ct.HintInk)
	})
}

func renderGroupedToolRun(
	t kit.Tokens,
	ct chatTokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	seg ToolSegment,
) {
	failed, interrupted, live, primaryIcon := toolRunStats(seg.Blocks)
	open := ui.NewSignal(state.ExpandedToolRuns.PeekHas(seg.RunKey))
	ui.Watch(func() bool { return state.ExpandedToolRuns.Has(seg.RunKey) }, func(v, _ bool) {
		if open.Peek() != v {
			open.Set(v)
		}
	})

	co := ui.CollapsibleBase(open)
	co.Trigger.Label("Tool run "+seg.Summary).Tooltip(pluralCount(len(seg.Blocks), "step", "steps")).Style(
		s.MinHeight(24),
		s.Align(s.Center),
		s.AlignSelf(s.Start),
		s.Gap(6),
		s.Padding(2, 0),
		s.Radius(ChatRadiusSM),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(ct.BodyInk)),
		ct.focusRingAttr(),
	).OnClick(func() {
		state.HoldPlace()
		next := !open.Peek()
		open.Set(next)
		state.ExpandedToolRuns.Set(seg.RunKey, next)
	}).Children(func() {
		ui.Box().Style(s.NoShrink(true)).Children(func() {
			icons.Render(primaryIcon, 14)
		})
		ui.Text(seg.Summary).Style(ct.sansStyle(ct.BodySize, s.Regular), s.SingleLine(true))
		if failed > 0 {
			ui.Text(fmt.Sprintf("\u00b7 %d failed", failed)).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.ErrorInk),
				s.NoWrap(true),
			)
		} else if interrupted > 0 {
			ui.Text(fmt.Sprintf("\u00b7 %d interrupted", interrupted)).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.WarnInk),
				s.NoWrap(true),
			)
		} else if !live {
			ui.Box().Style(s.TextColor(ct.HintInk), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Check, 12)
			})
		}
		renderRotatingChevron(open, ct.HintInk)
	})
	co.Panel(func(panel ui.Element) {
		panel.Style(
			s.Width(s.Fill),
			s.Padding(2, 0, 2, 7),
		)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(2, 0, 2, 13),
			s.BorderWidth(0, 0, 0, ct.BorderWidth),
			s.BorderColor(ct.HairlineSubtle),
			s.Gap(4),
		).Children(func() {
			for _, blk := range seg.Blocks {
				renderToolBlock(t, ct, state, actions, row, blk)
			}
		})
	})
}

func renderToolBlock(
	t kit.Tokens,
	ct chatTokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	blk ToolBlock,
) {
	if isSubagentBlock(blk) {
		renderSubagentRunRow(ct, state, blk)
		return
	}
	if isReasoningBlock(blk) {
		renderReasoningBlock(t, ct, state, actions, row, blk)
		return
	}
	renderSingleToolBlock(t, ct, state, actions, row, blk)
}

func toolBlockHasFindHit(state *SessionState, row *MessageRow, blk ToolBlock) bool {
	if state == nil || state.Find == nil || row == nil {
		return false
	}
	res := state.Find.Result.Peek()
	return findResultMatchesBlock(res, row.ID, blk)
}

func findResultMatchesBlock(res FindResult, rowID string, blk ToolBlock) bool {
	if res.Total == 0 || res.ActiveIndex < 0 || res.ActiveIndex >= len(res.Matches) {
		return false
	}
	if res.Matches[res.ActiveIndex].MessageID != rowID {
		return false
	}
	q := strings.ToLower(strings.TrimSpace(res.Query))
	if q == "" {
		return false
	}
	hay := strings.ToLower(blk.Command + "\n" + blk.Output + "\n" + blk.DiffPatch)
	return strings.Contains(hay, q)
}

func renderReasoningBlock(
	t kit.Tokens,
	ct chatTokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	blk ToolBlock,
) {
	label := "Thought"
	body := strings.TrimSpace(blk.Output)
	sum := strings.TrimSpace(blk.Summary)
	if blk.Status == ToolStatusRunning || blk.ActiveThinking {
		label = "Thinking"
	}
	if strings.HasPrefix(strings.ToLower(sum), "thought") || strings.HasPrefix(strings.ToLower(sum), "thinking") {
		label = sum
	} else if body == "" && sum != "" {
		body = sum
	}

	initOpen := blk.ActiveThinking || toolBlockHasFindHit(state, row, blk)
	open := ui.NewSignal(initOpen)
	if state != nil && state.Find != nil && row != nil {
		rowID := row.ID
		ui.Watch(func() bool {
			return findResultMatchesBlock(state.Find.Result.Get(), rowID, blk)
		}, func(hit, _ bool) {
			if hit && !open.Peek() {
				open.Set(true)
			}
		})
	}

	ui.Column().Role(ui.RoleGroup).Label("Reasoning " + blk.ID).Style(s.Width(s.Fill)).Children(func() {
		if body == "" {
			ui.Row().Style(
				s.MinHeight(24),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(2, 0),
				s.TextColor(ct.MutedInk),
			).Children(func() {
				icons.Render(icons.Brain, 14)
				ui.Text(label).Style(ct.sansStyle(ct.BodySize, s.Regular), s.NoWrap(true))
			})
			return
		}
		co := ui.CollapsibleBase(open)
		co.Trigger.Label(label).Style(
			s.MinHeight(24),
			s.Align(s.Center),
			s.AlignSelf(s.Start),
			s.Gap(6),
			s.Padding(2, 0),
			s.Radius(ChatRadiusSM),
			s.Background(s.Transparent),
			s.TextColor(ct.MutedInk),
			s.Cursor(s.CursorPointer),
			s.Hover(s.TextColor(ct.BodyInk)),
			ct.focusRingAttr(),
		).OnClick(func() {
			state.HoldPlace()
			open.Set(!open.Peek())
		}).Children(func() {
			ui.Box().Style(s.NoShrink(true)).Children(func() {
				icons.Render(icons.Brain, 14)
			})
			ui.Text(label).Style(ct.sansStyle(ct.BodySize, s.Regular), s.NoWrap(true))
			renderRotatingChevron(open, ct.HintInk)
		})
		co.Panel(func(panel ui.Element) {
			panel.Style(
				s.Width(s.Fill),
				s.Padding(4, 0, 0, 22),
				s.MaxHeight(ReasoningMaxHeightPX),
				s.Overflow(s.Scroll),
			)
			mdOpts := buildReasoningMarkdownOptions(t, ct, actions)
			markdown.View(body, mdOpts).Style(s.Width(s.Fill))
		})
	})
}

func renderSubagentRunRow(ct chatTokens, state *SessionState, blk ToolBlock) {
	hovered := ui.NewSignal(false)
	focused := ui.NewSignal(false)

	title := strings.TrimSpace(blk.Name)
	if title == "" || strings.EqualFold(title, "subagent") {
		title = "Subagent"
	}
	summary := strings.TrimSpace(blk.Summary)
	if strings.EqualFold(summary, title) {
		summary = ""
	}

	dotColor := ct.LinkInk
	switch blk.Status {
	case ToolStatusDone:
		dotColor = ct.SuccessInk
	case ToolStatusFailed:
		dotColor = ct.ErrorInk
	case ToolStatusInterrupted:
		dotColor = ct.WarnIcon
	}

	openSubagent := func() {
		if state == nil {
			return
		}
		targetID := blk.ID
		workers := state.Workers.Peek()
		matched := false
		for _, w := range workers {
			if w.ID == targetID || (w.Name != "" && strings.EqualFold(w.Name, title)) {
				targetID = w.ID
				matched = true
				break
			}
		}
		if !matched && len(workers) == 1 {
			targetID = workers[0].ID
		}
		if targetID != "" {
			state.OpenSubagent(targetID)
		}
	}

	rowEl := ui.Row().Role(ui.RoleButton).Label("Subagent "+title).Focusable().Style(
		s.Width(s.Fill),
		s.MinHeight(28),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(2, 4),
		s.Radius(ChatRadiusMD),
		s.Background(s.Transparent),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG)),
		ct.focusRingAttr(),
	)
	rowEl.OnHover(func(in bool) { hovered.Set(in) })
	rowEl.OnFocus(func(on bool) { focused.Set(on) })
	rowEl.OnClick(openSubagent)
	rowEl.Children(func() {
		ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Agent, 14)
		})
		ui.Box().Style(
			s.Size(7),
			s.Radius(ChatRadiusPill),
			s.Background(dotColor),
			s.NoShrink(true),
		)
		ui.Text(title).Style(
			ct.sansStyle(ct.BodySize, s.Medium),
			s.TextColor(ct.BodyInk),
			s.NoWrap(true),
		)
		if summary != "" {
			ui.Text(summary).Style(
				ct.sansStyle(ct.BodySize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
			)
		} else {
			ui.Spacer()
		}
		ui.Row().Style(
			s.Align(s.Center),
			s.Gap(3),
			s.NoShrink(true),
			s.TextColor(ct.MutedInk),
			s.Dynamic(func() s.Attr {
				if hovered.Get() || focused.Get() {
					return s.Opacity(1)
				}
				return s.Opacity(0)
			}),
		).Children(func() {
			ui.Text("Open").Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
			icons.Render(icons.ArrowUpRight, 12)
		})
	})
}

func formatToolTarget(verb string, blk ToolBlock) (target string, useFileLink bool) {
	if blk.Path != "" {
		return blk.Path, true
	}
	sum := strings.TrimSpace(blk.Summary)
	if sum == "" {
		return strings.TrimSpace(blk.Command), false
	}
	lowSum := strings.ToLower(sum)
	lowVerb := strings.ToLower(verb)
	if strings.HasPrefix(lowSum, lowVerb+" ") {
		return strings.TrimSpace(sum[len(verb):]), false
	}
	if strings.EqualFold(sum, verb) {
		return strings.TrimSpace(blk.Command), false
	}
	return sum, false
}

func toolMetaBadge(blk ToolBlock) (string, bool) {
	switch blk.Status {
	case ToolStatusFailed:
		return "failed", true
	case ToolStatusInterrupted:
		return "interrupted", false
	case ToolStatusRunning:
		return "running", false
	default:
		return "", false
	}
}

func truncateRunes(text string, maxRunes int) (string, bool) {
	if maxRunes <= 0 || utf8.RuneCountInString(text) <= maxRunes {
		return text, false
	}
	count := 0
	for i := range text {
		if count == maxRunes {
			return text[:i], true
		}
		count++
	}
	return text, false
}

func renderSingleToolBlock(
	t kit.Tokens,
	ct chatTokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	blk ToolBlock,
) {
	verb := ToolVerb(blk.Name, blk.Status)
	target, useFileLink := formatToolTarget(verb, blk)
	hasDrawer := blk.Output != "" || blk.DiffPatch != "" || blk.Command != ""
	iconName := toolBlockIcon(blk)
	iconColor := ct.MutedInk
	if blk.Status == ToolStatusFailed {
		iconColor = ct.ErrorInk
	} else if blk.Status == ToolStatusInterrupted {
		iconColor = ct.WarnIcon
	}

	initOpen := toolBlockHasFindHit(state, row, blk)
	open := ui.NewSignal(initOpen)
	if state != nil && state.Find != nil && row != nil {
		rowID := row.ID
		ui.Watch(func() bool {
			return findResultMatchesBlock(state.Find.Result.Get(), rowID, blk)
		}, func(hit, _ bool) {
			if hit && !open.Peek() {
				open.Set(true)
			}
		})
	}

	renderLineContent := func(withChevron bool) {
		ui.Box().Style(s.TextColor(iconColor), s.NoShrink(true)).Children(func() {
			icons.Render(iconName, 14)
		})
		ui.Text(verb).Style(
			ct.sansStyle(ct.BodySize, s.Regular),
			s.TextColor(ct.MutedInk),
			s.NoWrap(true),
		)
		if useFileLink {
			displayPath := baseName(blk.Path)
			if blk.Line > 0 {
				displayPath = fmt.Sprintf("%s:%d", displayPath, blk.Line)
			}
			if actions != nil {
				fileBtn := ui.Row().Role(ui.RoleButton).Label("Open "+blk.Path).Tooltip(blk.Path).Focusable().Style(
					s.Align(s.Center),
					s.Padding(1, 4),
					s.Radius(ChatRadiusSM),
					s.Cursor(s.CursorPointer),
					s.TextColor(ct.BodyInk),
					s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
					s.MinWidth(0),
					s.Shrink(1),
					ct.focusRingAttr(),
				)
				fileBtn.OnClick(func() { actions.OpenFile(blk.Path, blk.Line) })
				fileBtn.Children(func() {
					ui.Text(displayPath).Style(
						ct.sansStyle(ct.BodySize, s.Regular),
						s.SingleLine(true),
					)
				})
			} else {
				ui.Text(displayPath).Style(
					ct.sansStyle(ct.BodySize, s.Regular),
					s.TextColor(ct.BodyInk),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
			}
		} else if target != "" {
			ui.Text(target).Style(
				ct.sansStyle(ct.BodySize, s.Regular),
				s.TextColor(ct.BodyInk),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
			)
		}
		if blk.Additions > 0 || blk.Deletions > 0 {
			renderChatDiffCounts(ct, blk.Additions, blk.Deletions)
		}
		ui.Spacer()
		if meta, isErr := toolMetaBadge(blk); meta != "" {
			metaColor := ct.HintInk
			if isErr {
				metaColor = ct.ErrorInk
			}
			ui.Text(meta).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(metaColor),
				s.NoWrap(true),
			)
		}
		if withChevron {
			renderRotatingChevron(open, ct.HintInk)
		}
	}

	ui.Column().Role(ui.RoleGroup).Label("Tool block " + blk.ID).Style(s.Width(s.Fill)).Children(func() {
		if hasDrawer {
			co := ui.CollapsibleBase(open)
			co.Trigger.Label(strings.TrimSpace(verb+" "+target)).Style(
				s.Width(s.Fill),
				s.MinHeight(26),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(2, 0),
				s.Radius(ChatRadiusSM),
				s.Background(s.Transparent),
				s.Cursor(s.CursorPointer),
				s.Hover(s.TextColor(ct.StrongInk)),
				ct.focusRingAttr(),
			).OnClick(func() {
				state.HoldPlace()
				open.Set(!open.Peek())
			}).Children(func() {
				renderLineContent(true)
			})
			co.Panel(func(panel ui.Element) {
				panel.Style(s.Width(s.Fill), s.Padding(4, 0, 4, 20), s.Gap(6))
				if blk.Command != "" || blk.Output != "" {
					renderToolOutputDrawer(ct, blk.Command, blk.Output)
				}
				if blk.DiffPatch != "" {
					renderInlineDiffCard(t, ct, blk.Path, blk.DiffPatch)
				}
			})
		} else {
			ui.Row().Style(
				s.Width(s.Fill),
				s.MinHeight(26),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(2, 0),
			).Children(func() {
				renderLineContent(false)
			})
		}

		if imgPath := strings.TrimSpace(blk.ViewedImage); imgPath != "" {
			ui.Row().Style(s.Padding(4, 0, 4, 20)).Children(func() {
				title := baseName(imgPath)
				thumb := ui.Column().Role(ui.RoleButton).Label("Preview "+title).Tooltip(imgPath).Focusable().Style(
					s.Size(80),
					s.Radius(ChatRadiusMD),
					s.Background(ct.SubtleFill),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineSubtle),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(4),
					s.Padding(6),
					s.Overflow(s.Clip),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.HoverBG)),
					ct.focusRingAttr(),
				)
				thumb.OnClick(func() {
					state.OpenLightbox(&LightboxImage{
						Title: title,
						Path:  imgPath,
					})
				})
				thumb.Children(func() {
					ui.Box().Style(s.TextColor(ct.MutedInk)).Children(func() {
						icons.Render(icons.Image, 20)
					})
					ui.Text(title).Style(
						ct.sansStyle(ct.MicroSize, s.Regular),
						s.TextColor(ct.MutedInk),
						s.SingleLine(true),
					)
				})
			})
		}
	})
}

func renderToolOutputDrawer(ct chatTokens, command, output string) {
	showFull := ui.NewSignal(false)
	preview, truncated := truncateRunes(output, ToolOutputMaxPreviewRunes)

	ui.Column().Style(
		s.Width(s.Fill),
		s.MaxHeight(ToolOutputMaxHeightPX),
		s.Overflow(s.Scroll),
		s.Radius(ChatRadiusLG),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Padding(8, 10),
		s.Gap(6),
	).Children(func() {
		if strings.TrimSpace(command) != "" {
			ui.Text("$ "+command).Style(
				ct.monoStyle(ct.CodeSize),
				s.TextColor(ct.StrongInk),
				s.Width(s.Fill),
			)
		}
		if output != "" {
			ui.Dynamic(func() {
				shown := preview
				if !truncated || showFull.Get() {
					shown = output
				}
				ui.Text(shown).Style(
					ct.monoStyle(ct.CodeSize),
					s.TextColor(ct.MutedInk),
					s.Width(s.Fill),
				)
				if truncated && !showFull.Get() {
					btn := ui.Row().Role(ui.RoleButton).Label("Show full output").Focusable().Style(
						s.Height(24),
						s.Align(s.Center),
						s.AlignSelf(s.Start),
						s.Padding(0, 8),
						s.Radius(ChatRadiusSM),
						s.Background(s.Transparent),
						s.TextColor(ct.MutedInk),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
						ct.focusRingAttr(),
					)
					btn.OnClick(func() { showFull.Set(true) })
					btn.Children(func() {
						ui.Text("Show full output").Style(ct.sansStyle(ct.CaptionSize, s.Medium))
					})
				}
			})
		}
	})
}

func renderChatDiffCounts(ct chatTokens, add, del int) {
	if add <= 0 && del <= 0 {
		return
	}
	addCol, delCol := ct.diffCountColors()
	ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
		if add > 0 {
			ui.Text(fmt.Sprintf("+%d", add)).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Medium),
				s.TextColor(addCol),
				s.NoWrap(true),
			)
		}
		if del > 0 {
			ui.Text(fmt.Sprintf("-%d", del)).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Medium),
				s.TextColor(delCol),
				s.NoWrap(true),
			)
		}
	})
}

func splitDirAndBase(path string) (dir, name string) {
	clean := strings.ReplaceAll(strings.TrimSpace(path), "\\", "/")
	clean = strings.TrimRight(clean, "/")
	if clean == "" {
		return "", ""
	}
	idx := strings.LastIndexByte(clean, '/')
	if idx < 0 {
		return "", clean
	}
	dir = clean[:idx]
	name = clean[idx+1:]
	if dir == "." {
		dir = ""
	}
	return dir, name
}

func renderTurnDiffRollup(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
) {
	sum := row.TurnSummary
	if sum == nil || len(sum.Files) == 0 {
		return
	}
	rollupOpen := ui.NewSignal(true)
	showAllFiles := ui.NewSignal(false)
	singleFile := len(sum.Files) == 1

	ui.Dynamic(func() {
		ct := resolveChatTokens(t, state.FontScale.Get())
		frame := ui.Column().Role(ui.RoleGroup).Label("Turn diff rollup").Style(
			s.Width(s.Fill),
			s.Radius(ChatRadiusLG),
			s.Background(s.Transparent),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineSubtle),
			s.Overflow(s.Clip),
		)
		frame.Children(func() {
			if !singleFile {
				countLabel := fmt.Sprintf("%s changed", pluralCount(len(sum.Files), "file", "files"))
				hdr := ui.Row().Role(ui.RoleButton).Label("Toggle changed files").Focusable().Style(
					s.Width(s.Fill),
					s.MinHeight(30),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(4, 10),
					s.Background(s.Transparent),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.HoverBG)),
					ct.focusRingAttr(),
					s.Dynamic(func() s.Attr {
						if rollupOpen.Get() {
							return s.Of(s.BorderWidth(0, 0, ct.BorderWidth, 0), s.BorderColor(ct.HairlineSubtle))
						}
						return s.Of()
					}),
				)
				hdr.OnClick(func() {
					state.HoldPlace()
					next := !rollupOpen.Peek()
					rollupOpen.Set(next)
					row.DiffOpen.Set(next)
				})
				hdr.Children(func() {
					ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
						icons.Render(icons.GitDiff, 14)
					})
					ui.Text(countLabel).Style(
						ct.sansStyle(ct.UISize, s.Medium),
						s.TextColor(ct.BodyInk),
						s.NoWrap(true),
					)
					ui.Spacer()
					renderChatDiffCounts(ct, sum.TotalAdditions, sum.TotalDeletions)
					renderRotatingChevron(rollupOpen, ct.HintInk)
				})
			}

			ui.Show(func() bool { return singleFile || rollupOpen.Get() }, func() {
				ui.Dynamic(func() {
					files := sum.Files
					capped := len(files) > turnDiffRollupVisibleCap && !showAllFiles.Get()
					visible := files
					if capped {
						visible = files[:turnDiffRollupVisibleCap]
					}
					ui.Column().Style(s.Width(s.Fill), s.Padding(2, 0)).Children(func() {
						for _, f := range visible {
							renderTurnDiffFileRow(t, ct, state, actions, row, f, singleFile)
						}
						if capped {
							more := len(files) - turnDiffRollupVisibleCap
							moreLabel := fmt.Sprintf("Show %d more", more)
							ui.Row().Style(s.Width(s.Fill), s.Padding(2, 6)).Children(func() {
								moreBtn := ui.Row().Role(ui.RoleButton).Label(moreLabel).Focusable().Style(
									s.Height(24),
									s.Align(s.Center),
									s.AlignSelf(s.Start),
									s.Padding(0, 8),
									s.Radius(ChatRadiusSM),
									s.Background(s.Transparent),
									s.TextColor(ct.MutedInk),
									s.Cursor(s.CursorPointer),
									s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
									ct.focusRingAttr(),
								)
								moreBtn.OnClick(func() {
									state.HoldPlace()
									showAllFiles.Set(true)
								})
								moreBtn.Children(func() {
									ui.Text(moreLabel).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
								})
							})
						}
					})
				})
			})
		})
	})
}

func renderTurnDiffFileRow(
	t kit.Tokens,
	ct chatTokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	file DiffFileSummary,
	syncRowDiff bool,
) {
	dir, name := splitDirAndBase(file.Path)
	if name == "" {
		name = file.Path
	}
	fileOpen := ui.NewSignal(false)
	rowHover := ui.NewSignal(false)

	triggerContent := func() {
		ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			icons.Render(icons.FileCode, 14)
		})
		ui.Text(name).Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.BodyInk),
			s.NoWrap(true),
		)
		if dir != "" {
			ui.Text(dir).Style(
				ct.sansStyle(ct.UISize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.Margin(0, 0, 0, 2),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
			)
		}
		ui.Spacer()
		ui.Show(rowHover, func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
				if actions != nil && file.Path != "" {
					openBtn := ui.Row().Role(ui.RoleButton).Label("Open "+file.Path).Tooltip("Open file").Focusable().Style(
						s.Size(22),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(ChatRadiusSM),
						s.TextColor(ct.HintInk),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.ActiveBG), s.TextColor(ct.StrongInk)),
						ct.focusRingAttr(),
					)
					openBtn.OnClick(func() { actions.OpenFile(file.Path, 1) })
					openBtn.Children(func() {
						icons.Render(icons.ExternalLink, 12)
					})
				}
				if file.Patch != "" {
					quoteBtn := ui.Row().Role(ui.RoleButton).Label("Quote diff "+file.Path).Tooltip("Quote diff").Focusable().Style(
						s.Size(22),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(ChatRadiusSM),
						s.TextColor(ct.HintInk),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.ActiveBG), s.TextColor(ct.StrongInk)),
						ct.focusRingAttr(),
					)
					quoteBtn.OnClick(func() {
						state.SetSelectionQuote(&SelectionQuote{
							ID:         "quote-" + file.Path,
							SourcePath: file.Path,
							LineStart:  1,
							Text:       firstSnippetLines(file.Patch, 6),
						})
					})
					quoteBtn.Children(func() {
						icons.Render(icons.Copy, 12)
					})
				}
			})
		})
		ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
			renderChatDiffCounts(ct, file.Additions, file.Deletions)
			if file.Patch != "" {
				renderRotatingChevron(fileOpen, ct.HintInk)
			}
		})
	}

	if file.Patch == "" {
		r := ui.Row().Style(
			s.Width(s.Fill),
			s.MinHeight(24),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(3, 10),
			s.Hover(s.Background(ct.HoverBG)),
		)
		r.OnHover(func(in bool) { rowHover.Set(in) })
		r.Children(triggerContent)
		return
	}

	co := ui.CollapsibleBase(fileOpen)
	co.Trigger.Label("Diff "+file.Path).Style(
		s.Width(s.Fill),
		s.MinHeight(24),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(3, 10),
		s.Background(s.Transparent),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG)),
		ct.focusRingAttr(),
	).OnClick(func() {
		state.HoldPlace()
		next := !fileOpen.Peek()
		fileOpen.Set(next)
		if syncRowDiff {
			row.DiffOpen.Set(next)
		}
	}).Children(triggerContent)
	co.Trigger.OnHover(func(in bool) { rowHover.Set(in) })
	co.Panel(func(panel ui.Element) {
		panel.Style(s.Width(s.Fill), s.Padding(4, 10, 8, 10))
		renderInlineDiffCard(t, ct, file.Path, file.Patch)
	})
}

func renderInlineDiffCard(t kit.Tokens, ct chatTokens, path, patch string) {
	ds := buildInlineDiffState(t, ct, path, patch)
	box := ui.Box().Label("Inline diff "+path).Style(
		s.Width(s.Fill),
		s.MaxHeight(InlineDiffMaxHeightPX),
		s.Overflow(s.Scroll),
		s.Radius(ChatRadiusLG),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
	)
	box.Children(func() {
		if ds != nil {
			editor.DiffView(ds).Style(s.Width(s.Fill), s.MinWidth(0))
			return
		}
		ui.Text(patch).Style(
			ct.monoStyle(ct.CodeSize),
			s.TextColor(ct.BodyInk),
			s.Padding(8, 10),
		)
	})
}

func buildInlineDiffState(t kit.Tokens, ct chatTokens, path, patch string) *editor.DiffState {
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
	et := declarative.BuildDiffEditorTheme(t)
	dp := ct.diffPalette()
	et.Background = ct.CodeBG
	et.Text = ct.BodyInk
	et.LineNumber = ct.HintInk
	et.Added = kit.Color(dp.AddedLine.Solid())
	et.Deleted = kit.Color(dp.RemovedLine.Solid())

	normTerm := kit.NormalizeTerminalFont(t.TerminalFont)
	ds := &editor.DiffState{
		Layout:         editor.DiffUnified,
		Editable:       false,
		Inline:         editor.DiffInlineWordAlt,
		Indicators:     editor.DiffClassic,
		FitContent:     true,
		KeepScrollbars: false,
		Font:           editor.Font{Family: ct.MonoFontFamily, Size: ct.CodeSize},
		LineHeight:     normTerm.LineHeight,
		Theme:          et,
	}
	ds.SetPatch(fp)
	return ds
}

func splitFailureDiagnostics(raw, detail string) (summary, diag string) {
	clean := strings.TrimSpace(raw)
	extra := strings.TrimSpace(detail)
	if extra != "" {
		return clean, extra
	}
	if idx := strings.IndexByte(clean, '\n'); idx >= 0 {
		head := strings.TrimSpace(clean[:idx])
		tail := strings.TrimSpace(clean[idx+1:])
		if head != "" && tail != "" {
			return head, tail
		}
	}
	return clean, ""
}

func renderFailureMessageCard(t kit.Tokens, state *SessionState, actions ChatActions, row *MessageRow) {
	c := ui.Current()
	detailsOpen := ui.NewSignal(false)
	copied := ui.NewSignal(false)
	var cancelCopy func()
	ui.OnCleanup(func() {
		if cancelCopy != nil {
			cancelCopy()
		}
	})

	ui.Dynamic(func() {
		ct := resolveChatTokens(t, state.FontScale.Get())
		summary, diag := splitFailureDiagnostics(row.Text.Get(), row.NoticeDetail)

		ui.Column().Role(ui.RoleStatus).Label("Error message "+row.ID).Style(
			s.Width(s.Fill),
			s.Radius(ChatRadiusMD),
			s.Background(ct.SubtleFill),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineSubtle),
			s.Padding(12),
			s.Gap(8),
			rowTopMarginAttr(state, row),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(8)).Children(func() {
				ui.Box().Style(s.TextColor(ct.ErrorInk), s.Margin(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
					icons.Render(icons.AlertTriangle, 16)
				})
				ui.Text(summary).Style(
					ct.sansStyle(ct.BodySize, s.Regular),
					s.TextColor(ct.ErrorInk),
					s.Grow(1),
					s.MinWidth(0),
				)
				ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
					messageIconAction(ct, icons.Swap, "Switch CLI / Model", "Switch model from error "+row.ID, func() {
						openModelPicker(state, actions)
					}, nil)
					copyBtn := ui.Row().Role(ui.RoleButton).Label("Copy error "+row.ID).Tooltip("Copy error").Focusable().Style(
						s.Size(24),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(ChatRadiusMD),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
						ct.focusRingAttr(),
						s.Dynamic(func() s.Attr {
							if copied.Get() {
								return s.TextColor(ct.SuccessInk)
							}
							return s.TextColor(ct.HintInk)
						}),
					)
					copyBtn.OnClick(func() {
						CopyMessageMarkdown(c, row.Text.Peek())
						copied.Set(true)
						if cancelCopy != nil {
							cancelCopy()
						}
						if c != nil {
							cancelCopy = c.After(copyConfirmDuration, func() { copied.Set(false) })
						}
					})
					copyBtn.Children(func() {
						ui.Show(copied, func() {
							icons.Render(icons.Check, 14)
						}, func() {
							icons.Render(icons.Copy, 14)
						})
					})
				})
			})

			if diag != "" {
				co := ui.CollapsibleBase(detailsOpen)
				co.Trigger.Label("Details").Style(
					s.Height(24),
					s.Align(s.Center),
					s.AlignSelf(s.Start),
					s.Gap(5),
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
					ui.Text("Details").Style(ct.sansStyle(ct.CaptionSize, s.Medium))
					renderRotatingChevron(detailsOpen, ct.HintInk)
				})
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
					ui.Text(diag).Style(
						ct.monoStyle(ct.CodeSize),
						s.TextColor(ct.MutedInk),
						s.Width(s.Fill),
					)
				})
			}
		})
	})
}

func noticeDividerMeta(kind string) (iconName, fallbackText string, shortRules bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "compaction":
		return icons.CollapseAll, "Context compacted", true
	case "forked":
		return icons.GitFork, "Forked conversation", false
	case "switched":
		return icons.Swap, "Model switched", false
	case "cleared":
		return icons.Trash, "Context cleared", false
	case "account_switch":
		return icons.Refresh, "Switching account", false
	default:
		return icons.Info, "Notice", false
	}
}

func renderNoticeDividerRow(t kit.Tokens, state *SessionState, row *MessageRow) {
	iconName, fallbackText, shortRules := noticeDividerMeta(row.NoticeKind)
	isForked := strings.EqualFold(row.NoticeKind, "forked")

	ui.Dynamic(func() {
		ct := resolveChatTokens(t, state.FontScale.Get())
		text := strings.TrimSpace(row.Text.Get())
		if text == "" {
			text = fallbackText
		}
		meta := strings.TrimSpace(row.NoticeMeta)

		ruleAttrs := []s.Attr{s.Height(1), s.Background(ct.HairlineSubtle)}
		if shortRules {
			ruleAttrs = append(ruleAttrs, s.Width(28))
		} else {
			ruleAttrs = append(ruleAttrs, s.Grow(1))
		}

		renderCenterContent := func() {
			ui.Box().Style(s.TextColor(ct.HintInk), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 12)
			})
			ui.Text(text).Style(
				ct.sansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.NoWrap(true),
			)
			if meta != "" {
				ui.Text(meta).Style(
					ct.tabularSansStyle(ct.CaptionSize, s.Regular),
					s.TextColor(ct.HintInk),
					s.NoWrap(true),
				)
			}
		}

		ui.Row().Role(ui.RoleStatus).Label("Notice "+row.ID).Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(10),
			s.Padding(4, 0),
			rowTopMarginAttr(state, row),
		).Children(func() {
			ui.Box().Style(ruleAttrs...)
			if isForked && row.OnNoticeClick != nil {
				pill := ui.Row().Role(ui.RoleButton).Label(text).Focusable().Style(
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(3, 10),
					s.Radius(ChatRadiusPill),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineSubtle),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.HoverBG)),
					ct.focusRingAttr(),
				)
				pill.OnClick(row.OnNoticeClick)
				pill.Children(renderCenterContent)
			} else {
				ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(renderCenterContent)
			}
			ui.Box().Style(ruleAttrs...)
		})
	})
}

func renderMessageRowActions(
	t kit.Tokens,
	state *SessionState,
	row *MessageRow,
	actions ChatActions,
	hovered *ui.Signal[bool],
	actionFocus *ui.Signal[int],
	assistantFlush bool,
) {
	c := ui.Current()
	copied := ui.NewSignal(false)
	var cancelCopy func()
	ui.OnCleanup(func() {
		if cancelCopy != nil {
			cancelCopy()
		}
	})

	onFocusDelta := func(on bool) {
		if actionFocus == nil {
			return
		}
		cur := actionFocus.Peek()
		if on {
			actionFocus.Set(cur + 1)
		} else {
			actionFocus.Set(max(cur-1, 0))
		}
	}

	ui.Dynamic(func() {
		ct := resolveChatTokens(t, state.FontScale.Get())
		attrs := []s.Attr{
			s.Align(s.Center),
			s.Gap(2),
			s.Dynamic(func() s.Attr {
				alwaysShow := assistantFlush && isLatestCompletedAssistant(state.Rows.Get(), row)
				isHovered := hovered != nil && hovered.Get()
				isFocused := actionFocus != nil && actionFocus.Get() > 0
				if alwaysShow || isHovered || isFocused || copied.Get() {
					return s.Opacity(1)
				}
				return s.Opacity(0)
			}),
		}
		if assistantFlush {
			attrs = append(attrs, s.Margin(6, 0, 0, -4))
		} else {
			attrs = append(attrs, s.Margin(2, 0, 0, 0))
		}

		ui.Row().Style(attrs...).Children(func() {
			copyBtn := ui.Row().Role(ui.RoleButton).Label("Copy Markdown "+row.ID).Tooltip("Copy").Focusable().Style(
				s.Size(24),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(ChatRadiusMD),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
				ct.focusRingAttr(),
				s.Dynamic(func() s.Attr {
					if copied.Get() {
						return s.TextColor(ct.SuccessInk)
					}
					return s.TextColor(ct.HintInk)
				}),
			)
			copyBtn.OnFocus(onFocusDelta)
			copyBtn.OnClick(func() {
				CopyMessageMarkdown(c, row.Text.Peek())
				copied.Set(true)
				if cancelCopy != nil {
					cancelCopy()
				}
				if c != nil {
					cancelCopy = c.After(copyConfirmDuration, func() { copied.Set(false) })
				}
			})
			copyBtn.Children(func() {
				ui.Show(copied, func() {
					icons.Render(icons.Check, 14)
				}, func() {
					icons.Render(icons.Copy, 14)
				})
			})

			messageIconAction(ct, icons.Reply, "Reply", "Reply to "+row.ID, func() {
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
			}, onFocusDelta)

			if row.Role == RoleUser {
				if ts := formatMessageTime(row.CreatedAt); ts != "" {
					ui.Text(ts).Style(
						ct.sansStyle(ct.UISize, s.Regular),
						s.TextColor(ct.HintInk),
						s.Padding(0, 4),
						s.NoWrap(true),
					)
				}
				if actions != nil {
					messageIconAction(ct, icons.History, "Rewind", "Rewind to "+row.ID, func() {
						actions.RewindToMessage(row.ID)
					}, onFocusDelta)
				}
				return
			}

			if state.OnForkFromRow != nil {
				messageIconAction(ct, icons.GitFork, "Fork from here", "Fork from "+row.ID, func() {
					state.OnForkFromRow(row.ID)
				}, onFocusDelta)
			}
			messageIconAction(ct, icons.ArrowUp, "Scroll to top", "Scroll to top "+row.ID, func() {
				state.RevealRow(row.ID)
			}, onFocusDelta)
			if ts := formatMessageTime(row.CreatedAt); ts != "" {
				ui.Text(ts).Style(
					ct.sansStyle(ct.UISize, s.Regular),
					s.TextColor(ct.HintInk),
					s.Padding(0, 4),
					s.NoWrap(true),
				)
			}
		})
	})
}

func messageIconAction(
	ct chatTokens,
	iconName, tooltip, label string,
	onClick func(),
	onFocus func(bool),
) {
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().Style(
		s.Size(24),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(ChatRadiusMD),
		s.TextColor(ct.HintInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
		ct.focusRingAttr(),
	)
	if onFocus != nil {
		btn.OnFocus(onFocus)
	}
	btn.OnClick(onClick)
	btn.Children(func() {
		icons.Render(iconName, 14)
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
