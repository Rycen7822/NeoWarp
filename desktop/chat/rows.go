package chat

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"weak"

	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

const (
	turnDiffRollupVisibleCap = 5
	workRunVisibleStepCap    = 30
	streamRevealFallbackMS   = 300 * time.Millisecond
)

func renderMessageRow(
	t kit.Tokens,
	state *SessionState,
	opts *markdown.Options,
	actions ChatActions,
	foldInfo *ui.Memo[TurnFoldResult],
	visibleRows *ui.Memo[[]*MessageRow],
	latestCompletedID *ui.Memo[string],
	rowIndex func() int,
	row *MessageRow,
	inSheet bool,
	onRowMounted func(id string),
) {
	if row == nil {
		return
	}
	if onRowMounted != nil {
		onRowMounted(row.ID)
	}
	marginAttr := rowTopMarginAttr(visibleRows, rowIndex)
	if row.NoticeKind != "" {
		renderNoticeDividerRow(t, state, row, marginAttr)
		return
	}
	if row.Role == RoleUser {
		renderUserMessageRow(t, state, opts, actions, row, marginAttr, inSheet)
		return
	}
	renderAssistantMessageRow(t, state, opts, actions, foldInfo, latestCompletedID, row, marginAttr, inSheet)
}

func rowTopMarginAttr(visibleRows *ui.Memo[[]*MessageRow], rowIndex func() int) s.Attr {
	return s.Dynamic(func() s.Attr {
		if visibleRows == nil || rowIndex == nil {
			return s.Margin(0, 0, 0, 0)
		}
		top := computeVisibleRowTopMargin(visibleRows.Get(), rowIndex(), true)
		return s.Margin(top, 0, 0, 0)
	})
}

func latestCompletedAssistantID(rows []*MessageRow, state *SessionState) string {
	if state != nil && state.Busy.Get() {
		return ""
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r == nil || r.NoticeKind != "" || r.ReportsFailure || r.Role != RoleAssistant {
			continue
		}
		if !r.Done.Get() || r.Streaming.Get() || !hasVisibleAssistantBody(r, true) {
			continue
		}
		return r.ID
	}
	return ""
}

func isTurnCurrentlyActive(state *SessionState, row *MessageRow) bool {
	if state == nil || row == nil || !state.Busy.Get() {
		return false
	}
	rows := state.Rows.Get()
	if len(rows) == 0 {
		return false
	}
	last := rows[len(rows)-1]
	if last == nil {
		return false
	}
	if row.TurnID != "" && last.TurnID != "" {
		return row.TurnID == last.TurnID
	}
	return last.ID == row.ID
}

func findTurnUserRowID(rows []*MessageRow, row *MessageRow) string {
	if row == nil {
		return ""
	}
	idx := -1
	for i, r := range rows {
		if r != nil && r.ID == row.ID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return row.ID
	}
	for i := idx - 1; i >= 0; i-- {
		r := rows[i]
		if r == nil {
			continue
		}
		if r.Role == RoleUser {
			if row.TurnID == "" || r.TurnID == "" || r.TurnID == row.TurnID {
				return r.ID
			}
			return r.ID
		}
	}
	return row.ID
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

func buildUserMarkdownOptions(
	t kit.Tokens,
	ct chatTokens,
	base *markdown.Options,
	state *SessionState,
	actions ChatActions,
) *markdown.Options {
	var baseWP weak.Pointer[markdown.Options]
	var key userOptsCacheKey
	cacheable := state != nil && base != nil
	if cacheable {
		baseWP = weak.Make(base)
		key = userOptsCacheKey{
			isLight:        ct.IsLight,
			bodyInk:        ct.BodyInk,
			strongInk:      ct.StrongInk,
			mutedInk:       ct.MutedInk,
			linkInk:        ct.LinkInk,
			inlineCodeBG:   ct.InlineCodeBG,
			codeBG:         ct.CodeBG,
			hairlineSubtle: ct.HairlineSubtle,
			hairlineStrong: ct.HairlineStrong,
			findBG:         ct.FindMatchBG,
			fontScale:      ct.FontScale,
			uiFont:         ct.UIFontFamily,
			monoFont:       ct.MonoFontFamily,
		}
		state.mdCacheMu.Lock()
		if state.userMdBase == baseWP {
			if cached := state.userMdOpts[key]; cached != nil {
				state.mdCacheMu.Unlock()
				return cached
			}
		}
		state.mdCacheMu.Unlock()
	}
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
		out.Theme.CodeBlockRadius = ChatRadiusMD
		out.Theme.QuoteBar = ct.HairlineStrong
		out.Theme.QuoteText = ct.MutedInk
		out.Theme.Rule = ct.HairlineSubtle
		out.Theme.Mark = ct.FindMatchBG
	}
	out.PreserveLineBreaks = true
	registerChatMarkdownMeta(out, ct.FontScale)
	if state != nil {
		BindChatMarkdownLightbox(out, state)
	} else if st := lookupMarkdownLightboxState(base); st != nil {
		BindChatMarkdownLightbox(out, st)
	}
	if cacheable {
		state.mdCacheMu.Lock()
		if state.userMdBase != baseWP {
			clear(state.userMdOpts)
			state.userMdBase = baseWP
		}
		if state.userMdOpts == nil {
			state.userMdOpts = make(map[userOptsCacheKey]*markdown.Options, 4)
		} else if len(state.userMdOpts) >= 8 {
			clear(state.userMdOpts)
		}
		state.userMdOpts[key] = out
		state.mdCacheMu.Unlock()
	}
	return out
}

func buildReasoningMarkdownOptionsForSession(
	t kit.Tokens,
	ct chatTokens,
	state *SessionState,
	actions ChatActions,
) *markdown.Options {
	if state == nil {
		return buildReasoningMarkdownOptions(t, ct, actions)
	}
	key := reasoningOptsCacheKey{
		isLight:   ct.IsLight,
		canvas:    ct.CanvasBG,
		mutedInk:  ct.MutedInk,
		hintInk:   ct.HintInk,
		findBG:    ct.FindMatchBG,
		fontScale: ct.FontScale,
		uiFont:    ct.UIFontFamily,
		monoFont:  ct.MonoFontFamily,
	}
	state.mdCacheMu.Lock()
	if cached := state.reasoningMdOpts[key]; cached != nil {
		state.mdCacheMu.Unlock()
		return cached
	}
	state.mdCacheMu.Unlock()

	built := buildReasoningMarkdownOptions(t, ct, actions)
	state.mdCacheMu.Lock()
	if state.reasoningMdOpts == nil {
		state.reasoningMdOpts = make(map[reasoningOptsCacheKey]*markdown.Options, 4)
	} else if len(state.reasoningMdOpts) >= 8 {
		clear(state.reasoningMdOpts)
	}
	state.reasoningMdOpts[key] = built
	state.mdCacheMu.Unlock()
	return built
}

func buildReasoningMarkdownOptions(t kit.Tokens, ct chatTokens, actions ChatActions) *markdown.Options {
	mt := buildChatMarkdownTheme(ct, true)
	mt.FontSize = ct.BodySize
	mt.Font = ct.UIFontFamily
	mt.CodeFont = ct.MonoFontFamily
	mt.LineHeight = 1.5
	mt.BlockSpacing = 0.65
	mt.Text = ct.MutedInk
	mt.Strong = ct.MutedInk
	mt.Muted = ct.HintInk
	mt.Link = ct.MutedInk
	mt.Code = ct.MutedInk
	mt.CodeBackground = s.Transparent
	mt.CodeBlockBackground = s.Transparent
	mt.CodeBlockBorder = s.Transparent
	mt.QuoteBar = ct.HairlineSubtle
	mt.QuoteText = ct.MutedInk
	mt.Rule = ct.HairlineSubtle
	mt.Mark = ct.FindMatchBG
	mt.CodeColors = buildPlainCodeColors(ct)

	opts := &markdown.Options{
		Theme:              mt,
		PreserveLineBreaks: true,
		CodeLink:           chatMarkdownCodeLink,
		OnLink:             chatMarkdownOnLink(actions),
		Reveal:             &markdown.Reveal{Unit: markdown.AtOnce, Fade: -1},
	}
	registerChatMarkdownMeta(opts, ct.FontScale)
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		renderReasoningCodeBlock(t, opts, b)
	}
	opts.Math = func(tex string) {
		renderChatMathBlock(t, opts, tex, true)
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
	ext := filepath.Ext(att.Name)
	if ext == "" {
		ext = filepath.Ext(att.Path)
	}
	switch strings.ToLower(ext) {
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

func formatMessageTime(t kit.Tokens, ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	local := ts.Local()
	now := time.Now()
	if local.Year() == now.Year() && local.YearDay() == now.YearDay() {
		return local.Format("15:04")
	}
	yest := now.AddDate(0, 0, -1)
	if local.Year() == yest.Year() && local.YearDay() == yest.YearDay() {
		return t.T(i18n.KeyChatYesterday) + " " + local.Format("15:04")
	}
	return local.Format(t.T(i18n.KeyChatDateTimeLayout))
}

func formatFullTimestamp(ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	return ts.Local().Format("2006-01-02 15:04:05")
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
				RawPNG:       img.RawPNG,
				NaturalW:     natW,
				NaturalH:     natH,
			}
		}
		ui.Row().Style(s.Wrap(true), s.Gap(6)).Children(func() {
			for i, img := range images {
				idx := i
				title := gallery[i].Title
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
						icons.RenderFileIcon(name, 16)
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
	who := ct.Tokens.T(i18n.KeyChatYou)
	if reply.Author != RoleUser {
		who = strings.TrimSpace(reply.AgentLabel)
		if who == "" {
			who = ct.Tokens.T(i18n.KeyChatAssistant)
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
	marginAttr s.Attr,
	inSheet bool,
) {
	hovered := ui.NewSignal(false)
	actionFocus := ui.NewSignal(0)
	measuredOverflow := ui.NewSignal(false)

	root := ui.Column().Role(ui.RoleGroup).Label("User message "+row.ID).Style(
		s.Width(s.Fill),
		s.Align(s.End),
		s.Gap(4),
		marginAttr,
	)
	root.OnHover(func(in bool) { hovered.Set(in) })
	root.Children(func() {
		ui.Dynamic(func() {
			if row.attachRev != nil {
				_ = row.attachRev.Get()
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			txt := row.Text.Get()
			findQ := activeFindQuery(state)
			renderedTxt := txt
			if findQ != "" {
				renderedTxt = injectFindMarks(txt, findQ)
			}
			expanded := row.UserExpanded.Get()
			folds := ShouldFoldUserMessage(txt) || measuredOverflow.Get()
			userOpts := buildUserMarkdownOptions(t, ct, opts, state, actions)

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
						md := markdown.View(renderedTxt, userOpts)
						md.Style(s.Width(s.Fill))
						mdSz := md.Size()
						ui.Watch(func() float32 { return mdSz.Get().Height }, func(h, _ float32) {
							if h <= 0 {
								return
							}
							over := h > UserMessageFoldedHeightPX+4
							if over && !measuredOverflow.Peek() {
								measuredOverflow.Set(true)
							}
						})
					})
				}

				if folds {
					btnLabel := ct.Tokens.T(i18n.KeyChatShowMore)
					a11yLabel := "Show more"
					if expanded {
						btnLabel = ct.Tokens.T(i18n.KeyCommonShowLess)
						a11yLabel = "Show less"
					}
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
						renderGhostTextButton(ct, btnLabel, a11yLabel, func() {
							state.HoldPlace()
							row.UserExpanded.Set(!row.UserExpanded.Peek())
						})
					})
				}
			})
		})

		renderMessageRowActions(t, state, row, actions, nil, hovered, actionFocus, false, inSheet)
	})
}

func renderAssistantMessageRow(
	t kit.Tokens,
	state *SessionState,
	opts *markdown.Options,
	actions ChatActions,
	foldInfo *ui.Memo[TurnFoldResult],
	latestCompletedID *ui.Memo[string],
	row *MessageRow,
	marginAttr s.Attr,
	inSheet bool,
) {
	if row.ReportsFailure {
		renderFailureMessageCard(t, state, actions, row, marginAttr)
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
		marginAttr,
	)
	root.OnHover(func(in bool) { hovered.Set(in) })
	root.Children(func() {
		turnFoldMemo := ui.NewMemoFunc(func() *TurnFoldInfo {
			if foldInfo == nil {
				return nil
			}
			info, ok := foldInfo.Get().AnchorsByRow[row.ID]
			if !ok {
				return nil
			}
			return &info
		}, turnFoldInfoEqual)
		ui.Dynamic(func() {
			info := turnFoldMemo.Get()
			if info == nil {
				return
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			renderTurnFoldDisclosure(ct, state, *info)
		})

		workRunMemo := ui.NewMemoFunc(func() *WorkRunGroup {
			if foldInfo == nil {
				return nil
			}
			run, ok := foldInfo.Get().WorkRuns.RunsByAnchor[row.ID]
			if !ok {
				return nil
			}
			return &run
		}, workRunGroupEqual)
		isWorkRunAnchor := ui.NewMemo(func() bool {
			return workRunMemo.Get() != nil
		})

		ui.Show(isWorkRunAnchor, func() {
			renderCrossRowWorkRun(t, state, actions, row.ID, workRunMemo)
		}, func() {
			segMemo := ui.NewMemoFunc(func() []ToolSegment {
				return GroupToolBlocks(row.ID, row.Tools.Get())
			}, toolSegmentsEqual)
			segKeys := ui.NewMemoFunc(func() []string {
				segs := segMemo.Get()
				keys := make([]string, len(segs))
				for i, seg := range segs {
					keys[i] = seg.RunKey
				}
				return keys
			}, slices.Equal)
			ui.For(segKeys, func(k string) string { return k }, func(segKey string) {
				segData := ui.NewMemoFunc(func() *ToolSegment {
					segs := segMemo.Get()
					for i := range segs {
						if segs[i].RunKey == segKey {
							seg := segs[i]
							return &seg
						}
					}
					return nil
				}, toolSegmentEqual)
				isGrouped := ui.NewMemo(func() bool {
					seg := segData.Get()
					return seg != nil && seg.Grouped
				})
				ui.Show(isGrouped, func() {
					renderGroupedToolRun(t, state, actions, row, segKey, segData)
				}, func() {
					soloBlk := ui.NewMemoFunc(func() *ToolBlock {
						seg := segData.Get()
						if seg == nil || len(seg.Blocks) == 0 {
							return nil
						}
						blk := seg.Blocks[0]
						return &blk
					}, toolBlockPtrEqual)
					renderReactiveToolBlock(t, state, actions, row, soloBlk, "")
				})
			})

			if row.Receipt != nil {
				renderResolutionReceiptScaled(t, state.FontScale, row.Receipt)
			}

			if row.Role == RoleReasoning {
				renderStreamingReasoningRow(t, state, actions, row, "")
			} else {
				renderMessageContentScaled(t, state, opts, actions, row, state.EnableOpenUI)
			}

			if state.EnableOpenUI && row.DeclarativeHost != nil && row.DeclarativeViewID != "" {
				viewID := row.DeclarativeViewID
				var onExpand func()
				if row.OnExpandDeclarative != nil {
					cb := row.OnExpandDeclarative
					onExpand = func() { cb(viewID) }
				}
				row.DeclarativeHost.InlineView(viewID, onExpand)
			}

			hasTurnDiffs := ui.NewMemo(func() bool {
				if row.turnSummaryRev != nil {
					_ = row.turnSummaryRev.Get()
				}
				return row.TurnSummary != nil && len(row.TurnSummary.Files) > 0
			})
			ui.Show(hasTurnDiffs, func() {
				renderTurnDiffRollup(t, state, actions, row)
			})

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
				if row.Role != RoleAssistant || !row.Done.Get() || row.Streaming.Get() || !revealed.Get() {
					return false
				}
				if !hasVisibleAssistantBody(row, true) {
					return false
				}
				if isTurnCurrentlyActive(state, row) {
					return false
				}
				if foldInfo != nil {
					holders := foldInfo.Get().ActionHolderIDs
					if len(holders) > 0 && !holders[row.ID] {
						return false
					}
				}
				return true
			}, func() {
				renderMessageRowActions(t, state, row, actions, latestCompletedID, hovered, actionFocus, true, inSheet)
			})
		})
	})
}

func renderRotatingChevron(open *ui.Signal[bool], color s.Color) {
	ui.Box().Style(
		s.TextColor(color),
		s.NoShrink(true),
		kit.ChevronMotion(),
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

func syncedSetOpenSignal(set *ui.Set[string], key string) *ui.Signal[bool] {
	return syncedSetOpenSignalWithInit(set, key, set.PeekHas(key))
}

func syncedSetOpenSignalWithInit(set *ui.Set[string], key string, initOpen bool) *ui.Signal[bool] {
	open := ui.NewSignal(initOpen)
	ui.Watch(func() bool { return set.Has(key) }, func(v, prev bool) {
		if v == prev {
			return
		}
		if open.Peek() != v {
			open.Set(v)
		}
	})
	return open
}

func toolBlockDisclosureKey(row *MessageRow, blk ToolBlock) string {
	if row != nil && row.ID != "" {
		return row.ID + ":tool:" + blk.ID
	}
	return "tool:" + blk.ID
}

func watchToolBlockOpen(state *SessionState, row *MessageRow, blk ToolBlock, initOpen bool) (*ui.Signal[bool], string) {
	key := toolBlockDisclosureKey(row, blk)
	open := state.DisclosureOpenSignal(key, initOpen || toolBlockHasFindHit(state, row, blk))
	return open, key
}

func reasoningHeading(t kit.Tokens, live bool) string {
	if live {
		return t.T(i18n.KeyChatThinking)
	}
	return t.T(i18n.KeyChatThought)
}

func bindReasoningLiveTimer(
	c *ui.Context,
	state *SessionState,
	key string,
	createdAt time.Time,
	canBeLive bool,
	isLive func() bool,
	isLivePeek func() bool,
	getFinalMs func() int64,
	setFinalMs func(int64),
) func() string {
	nowFn := func() time.Time {
		if c != nil {
			return c.Now()
		}
		return time.Now()
	}
	initElapsed := ""
	if canBeLive && isLivePeek() {
		start := state.reasoningTimerStart(key, nowFn(), createdAt)
		initElapsed = formatLiveReasoningElapsed(nowFn().Sub(start))
	}
	liveElapsed := ui.NewSignal(initElapsed)
	finalDurMs := ui.NewSignal(state.reasoningDurationMs(key))
	if canBeLive {
		var cancelTick func()
		stopTick := func() {
			if cancelTick != nil {
				cancelTick()
				cancelTick = nil
			}
		}
		var scheduleNext func(elapsed time.Duration)
		var tick func()
		scheduleNext = func(elapsed time.Duration) {
			if c == nil {
				return
			}
			if elapsed < 0 {
				elapsed = 0
			}
			next := time.Second - (elapsed % time.Second)
			if next < 50*time.Millisecond {
				next = time.Second
			}
			cancelTick = c.After(next, func() {
				cancelTick = nil
				if isLivePeek() {
					tick()
				}
			})
		}
		tick = func() {
			stopTick()
			start := state.reasoningTimerStart(key, nowFn(), createdAt)
			elapsed := nowFn().Sub(start)
			if elapsed < 0 {
				elapsed = 0
			}
			liveElapsed.Set(formatLiveReasoningElapsed(elapsed))
			scheduleNext(elapsed)
		}
		ui.Watch(isLive, func(live, prev bool) {
			if live {
				tick()
				return
			}
			stopTick()
			if prev {
				start := state.reasoningTimerStart(key, nowFn(), createdAt)
				if ms := nowFn().Sub(start).Milliseconds(); ms > 0 {
					state.recordReasoningDurationMs(key, ms)
					finalDurMs.Set(ms)
					if getFinalMs() <= 0 && setFinalMs != nil {
						setFinalMs(ms)
					}
				}
			}
		})
		if isLivePeek() {
			start := state.reasoningTimerStart(key, nowFn(), createdAt)
			scheduleNext(nowFn().Sub(start))
		}
		ui.OnCleanup(stopTick)
	}

	return func() string {
		if canBeLive && isLive() {
			if txt := liveElapsed.Get(); txt != "" {
				return txt
			}
			return "0s"
		}
		ms := getFinalMs()
		if sigMs := finalDurMs.Get(); sigMs > ms {
			ms = sigMs
		}
		if stored := state.reasoningDurationMs(key); stored > ms {
			ms = stored
		}
		if ms <= 0 {
			return ""
		}
		return FormatDuration(time.Duration(ms) * time.Millisecond)
	}
}

func renderReasoningTimerBadge(t kit.Tokens, state *SessionState, timerText func() string) {
	hasTimer := ui.NewMemo(func() bool {
		return timerText() != ""
	})
	ui.Show(hasTimer, func() {
		ui.Text(timerText).Style(
			s.Dynamic(func() s.Attr {
				scale := DefaultFontScale
				if state != nil {
					scale = state.FontScale.Get()
				}
				rct := resolveChatTokens(t, scale)
				return s.Of(rct.monoStyle(rct.CaptionSize), s.TextColor(rct.HintInk))
			}),
			s.NoWrap(true),
			s.NoShrink(true),
		)
	})
}

func reconcileReasoningDisclosureOnMount(
	c *ui.Context,
	state *SessionState,
	key string,
	createdAt time.Time,
	liveNow bool,
	hasFindHit bool,
	onDuration func(int64),
) {
	wasLive := state.markReasoningLive(key, liveNow)
	if wasLive && !liveNow {
		now := time.Now()
		if c != nil {
			now = c.Now()
		}
		start := state.reasoningTimerStart(key, now, createdAt)
		if ms := now.Sub(start).Milliseconds(); ms > 0 {
			state.recordReasoningDurationMs(key, ms)
			if onDuration != nil {
				onDuration(ms)
			}
		}
	}
	if !liveNow && !hasFindHit {
		state.SyncDisclosureAuto(key, false)
	} else if liveNow {
		state.SyncDisclosureAuto(key, true)
	}
}

func renderStreamingReasoningRow(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	runKey string,
) {
	hasText := ui.NewMemo(func() bool {
		return strings.TrimSpace(row.Text.Get()) != ""
	})
	ui.Show(hasText, func() {
		key := row.ID + "-reasoning"
		isLive := func() bool {
			return row.Streaming.Get() && (state == nil || state.Busy.Get())
		}
		isLivePeek := func() bool {
			return row.Streaming.Peek() && (state == nil || state.Busy.Peek())
		}
		liveNow := isLivePeek()
		hasFindHit := ui.Untrack(func() bool { return isActiveFindRow(state, row.ID) })
		open := state.DisclosureOpenSignal(key, liveNow || hasFindHit)

		c := ui.Current()
		reconcileReasoningDisclosureOnMount(c, state, key, row.CreatedAt, liveNow, hasFindHit, func(ms int64) {
			if row.DurationMs <= 0 {
				row.DurationMs = ms
			}
		})
		if state != nil && state.Find != nil {
			rowID := row.ID
			ui.Watch(func() bool {
				return isActiveFindRow(state, rowID)
			}, func(hit, _ bool) {
				if hit && !open.Peek() {
					open.Set(true)
				}
			})
		}

		ui.Watch(isLive, func(live, prev bool) {
			wasLive := state.markReasoningLive(key, live)
			if live {
				if !prev {
					state.SyncDisclosureAuto(key, true)
				}
				return
			}
			if (prev || wasLive || open.Peek()) && !isActiveFindRow(state, row.ID) {
				state.SyncDisclosureAuto(key, false)
			}
		})

		heading := func() string {
			return reasoningHeading(t, isLive())
		}
		timerText := bindReasoningLiveTimer(
			c, state, key, row.CreatedAt, true, isLive, isLivePeek,
			func() int64 { return row.DurationMs },
			func(ms int64) {
				if row.DurationMs <= 0 {
					row.DurationMs = ms
				}
			},
		)

		previewScroll := bindReasoningAutoScroll(
			state,
			key,
			open,
			func() bool { return isLive() && stateExpandLimits(state).ReasoningLive > 0 },
			func() bool { return isLivePeek() && stateExpandLimitsPeek(state).ReasoningLive > 0 },
			row.Text.Get,
		)

		ct := resolveChatTokens(t, state.FontScale.Peek())
		shimmerHi, shimmerIntensity := shimmerHighlightForTokens(ct)
		ui.Column().Role(ui.RoleGroup).Label("Reasoning " + key).Style(s.Width(s.Fill)).Children(func() {
			co := ui.CollapsibleBase(open)
			co.Trigger.Label(heading).Style(reasoningDisclosureTriggerAttrs(ct)...).OnClick(func() {
				state.HoldPlace()
				next := !open.Peek()
				state.pauseReasoningAutoFollow(runKey, next)
				state.SetDisclosureOpenManual(key, next)
			}).Children(func() {
				ui.Dynamic(func() {
					rct := resolveChatTokens(t, state.FontScale.Get())
					renderStepIconSlot(rct, func() {
						renderThinkingBrainIcon(thinkingBrainSize(rct), rct, isLive())
					})
				})
				headingEl := ui.Text(heading).Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return rct.sansStyle(rct.BodySize, s.Regular)
					}),
					s.NoWrap(true),
				)
				bindTextShimmer(headingEl, isLive, isLivePeek, func() (s.Color, float32) {
					return shimmerHi, shimmerIntensity
				})
				renderReasoningTimerBadge(t, state, timerText)
				ui.Spacer()
				renderRotatingChevron(open, ct.HintInk)
			})
			co.Panel(func(panel ui.Element) {
				panel.Style(
					s.Width(s.Fill),
					s.Overflow(s.Clip),
					kit.CollapseMotion(),
				)
				ui.Box().TrackScroll(previewScroll).Style(
					s.Width(s.Fill),
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return s.Padding(4, 0, 0, stepRowTextIndent(rct))
					}),
					s.Dynamic(func() s.Attr {
						lim := stateExpandLimits(state)
						if isLive() {
							return boundedScrollHeightAttr(lim.ReasoningLive)
						}
						return boundedScrollHeightAttr(lim.Reasoning)
					}),
				).Children(func() {
					ui.Dynamic(func() {
						rct := resolveChatTokens(t, state.FontScale.Get())
						mdOpts := buildReasoningMarkdownOptionsForSession(t, rct, state, actions)
						findQ := activeFindQuery(state)
						if findQ != "" {
							mdText := func() string {
								return injectFindMarks(strings.TrimSpace(row.Text.Get()), findQ)
							}
							markdown.View(mdText, mdOpts).Style(s.Width(s.Fill))
							return
						}
						if row.Streaming.Peek() {
							markdown.Stream(row.Text, row.Done, mdOpts).Style(s.Width(s.Fill))
							return
						}
						markdown.View(row.Text, mdOpts).Style(s.Width(s.Fill))
					})
				})
			})
		})
	})
}

func quietDisclosureTriggerAttrs(ct chatTokens) []s.Attr {
	return []s.Attr{
		s.MinHeight(24),
		s.Align(s.Center),
		s.AlignSelf(s.Start),
		s.Gap(stepRowIconGap),
		s.Padding(2, 0),
		s.Radius(ChatRadiusSM),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(ct.BodyInk)),
		ct.focusRingAttr(),
	}
}

func reasoningDisclosureTriggerAttrs(ct chatTokens) []s.Attr {
	return []s.Attr{
		s.Width(s.Fill),
		s.MinHeight(24),
		s.Align(s.Center),
		s.Gap(stepRowIconGap),
		s.Padding(2, 0),
		s.Radius(ChatRadiusSM),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(ct.BodyInk)),
		ct.focusRingAttr(),
	}
}

func stateExpandLimits(state *SessionState) ExpandHeightLimits {
	if state == nil || state.ExpandHeights == nil {
		return ExpandHeightLimitsFor(DefaultExpandHeights())
	}
	return ExpandHeightLimitsFor(state.ExpandHeights.Get())
}

func stateExpandLimitsPeek(state *SessionState) ExpandHeightLimits {
	if state == nil || state.ExpandHeights == nil {
		return ExpandHeightLimitsFor(DefaultExpandHeights())
	}
	return ExpandHeightLimitsFor(state.ExpandHeights.Peek())
}

const (
	workRunContentRightInsetPX    float32 = 10
	workRunScrollbarRightOutsetPX float32 = 8
	workRunScrollbarTrackWidthPX  float32 = 10
	workRunScrollbarThumbWidthPX  float32 = 6
)

func boundedScrollHeightAttr(maxH float32) s.Attr {
	if maxH > 0 {
		return s.Of(s.MaxHeight(maxH), s.Overflow(s.Scroll))
	}
	return s.Of()
}

func workRunScrollbarStyle() ui.ScrollbarStyle {
	return ui.ScrollbarStyle{
		TrackWidth: workRunScrollbarTrackWidthPX,
		ThumbWidth: workRunScrollbarThumbWidthPX,
	}
}

func workRunScrollColumnAttrs(baseCT chatTokens, bounded *ui.Memo[bool], state *SessionState) []s.Attr {
	return []s.Attr{
		s.AlignSelf(s.Stretch),
		s.MinWidth(0),
		s.BorderWidth(0, 0, 0, baseCT.BorderWidth),
		s.BorderColor(baseCT.HairlineSubtle),
		s.Gap(4),
		s.Dynamic(func() s.Attr {
			if bounded.Get() {
				return s.Of(
					s.Margin(0, -workRunScrollbarRightOutsetPX, 0, 0),
					s.Padding(2, workRunContentRightInsetPX+workRunScrollbarRightOutsetPX, 2, 12),
					boundedScrollHeightAttr(stateExpandLimits(state).WorkRunLive),
				)
			}
			return s.Of(
				s.Margin(0, 0, 0, 0),
				s.Padding(2, workRunContentRightInsetPX, 2, 12),
			)
		}),
	}
}

func newWorkRunExpandMemos(
	state *SessionState,
	runKey string,
	autoExpandLive *ui.Memo[bool],
) (isFullExpanded, bounded, autoFollowLive *ui.Memo[bool]) {
	isFullExpanded = ui.NewMemo(func() bool {
		return state != nil && state.FullExpandedToolRuns != nil && state.FullExpandedToolRuns.Has(runKey)
	})
	bounded = ui.NewMemo(func() bool {
		return stateExpandLimits(state).WorkRunLive > 0 && !isFullExpanded.Get()
	})
	autoFollowLive = ui.NewMemo(func() bool {
		return autoExpandLive.Get() && bounded.Get()
	})
	return isFullExpanded, bounded, autoFollowLive
}

func watchWorkRunAutoExpand(
	state *SessionState,
	runKey string,
	autoExpandLive *ui.Memo[bool],
	open *ui.Signal[bool],
) {
	ui.Watch(autoExpandLive.Get, func(nowLive, prev bool) {
		if nowLive == prev {
			return
		}
		if state.isToolRunManuallySet(runKey) || state.ExpandedToolRuns.PeekHas(runKey) {
			return
		}
		if !nowLive && state.FullExpandedToolRuns != nil {
			state.FullExpandedToolRuns.Delete(runKey)
		}
		if open.Peek() != nowLive {
			open.Set(nowLive)
		}
	})
}

func toggleWorkRunDisclosure(state *SessionState, runKey string, open *ui.Signal[bool]) {
	state.HoldPlace()
	next := !open.Peek()
	state.markToolRunManual(runKey)
	if !next && state.FullExpandedToolRuns != nil {
		state.FullExpandedToolRuns.Delete(runKey)
	}
	open.Set(next)
	state.ExpandedToolRuns.Set(runKey, next)
}

func renderWorkRunExpandAllFooter(
	t kit.Tokens,
	state *SessionState,
	runKey string,
	bounded, isFullExpanded *ui.Memo[bool],
	scroll *ui.ScrollState,
) {
	showExpandAll := ui.NewMemo(func() bool {
		if bounded == nil || !bounded.Get() || scroll == nil {
			return false
		}
		return scroll.MaxY() > 0.5
	})
	showCollapseBack := ui.NewMemo(func() bool {
		if isFullExpanded == nil || !isFullExpanded.Get() {
			return false
		}
		return stateExpandLimits(state).WorkRunLive > 0
	})
	ui.Show(func() bool { return showExpandAll.Get() || showCollapseBack.Get() }, func() {
		ui.Dynamic(func() {
			ct := resolveChatTokens(t, state.FontScale.Get())
			expanding := showExpandAll.Get()
			label := ct.Tokens.T(i18n.KeyCommonShowLess)
			a11y := "Collapse steps"
			if expanding {
				label = ct.Tokens.T(i18n.KeyChatExpandAllSteps)
				a11y = "Expand all steps"
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(2, workRunContentRightInsetPX, 0, 8),
				s.BorderWidth(0, 0, 0, ct.BorderWidth),
				s.BorderColor(ct.HairlineSubtle),
				s.Align(s.Center),
			).Children(func() {
				renderGhostTextButton(ct, label, a11y, func() {
					if state == nil || state.FullExpandedToolRuns == nil {
						return
					}
					state.HoldPlace()
					if expanding {
						state.FullExpandedToolRuns.Add(runKey)
						return
					}
					state.FullExpandedToolRuns.Delete(runKey)
				})
			})
		})
	})
}

func renderDetailsDisclosure(
	ct chatTokens,
	open *ui.Signal[bool],
	closedLabel, openLabel, monoBody string,
	maxHFn func() float32,
) {
	co := ui.CollapsibleBase(open)
	co.Trigger.Label(closedLabel).Style(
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
		open.Set(!open.Peek())
	}).Children(func() {
		if openLabel != "" && openLabel != closedLabel {
			ui.Text(func() string {
				if open.Get() {
					return openLabel
				}
				return closedLabel
			}).Style(ct.sansStyle(ct.CaptionSize, s.Medium))
		} else {
			ui.Text(closedLabel).Style(ct.sansStyle(ct.CaptionSize, s.Medium))
		}
		renderRotatingChevron(open, ct.HintInk)
	})
	if monoBody != "" {
		co.Panel(func(panel ui.Element) {
			panel.Style(
				s.Width(s.Fill),
				s.Dynamic(func() s.Attr {
					maxH := DetailsDisclosureMaxHeightPX
					if maxHFn != nil {
						maxH = maxHFn()
					}
					return boundedScrollHeightAttr(maxH)
				}),
				s.Radius(ChatRadiusMD),
				s.Background(ct.CodeBG),
				s.BorderWidth(ct.BorderWidth),
				s.BorderColor(ct.HairlineSubtle),
				s.Padding(8, 10),
				kit.CollapseMotion(),
			)
			ui.Text(monoBody).Style(
				ct.monoStyle(ct.CodeSize),
				s.TextColor(ct.MutedInk),
				s.Width(s.Fill),
			)
		})
	}
}

func renderStatusDot(size float32, color s.Color) {
	ui.Box().Style(
		s.Size(size),
		s.Radius(ChatRadiusPill),
		s.Background(color),
		s.NoShrink(true),
	)
}

func renderGhostTextButton(ct chatTokens, text, label string, onClick func(), extra ...s.Attr) {
	attrs := make([]s.Attr, 0, 10+len(extra))
	attrs = append(attrs,
		s.Height(24),
		s.Align(s.Center),
		s.Padding(0, 8),
		s.Radius(ChatRadiusSM),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
		s.Pressed(s.Scale(0.97)),
		kit.ButtonPressMotion(),
		ct.focusRingAttr(),
	)
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(append(attrs, extra...)...)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
	})
}

func renderTurnFoldDisclosure(ct chatTokens, state *SessionState, info TurnFoldInfo) {
	a11yLabel := "Worked"
	durText := ct.Tokens.T(i18n.KeyChatWorked)
	if info.Summary != nil && info.Summary.Duration > 0 {
		dur := FormatDuration(info.Summary.Duration)
		a11yLabel = "Worked for " + dur
		durText = ct.Tokens.Tf(i18n.KeyChatWorkedForS, dur)
	}
	steps := ct.Tokens.Plural(info.HiddenCount, i18n.KeyChatStepCountSingular, i18n.KeyChatStepCountPlural)
	tip := ct.Tokens.Tf(i18n.KeyChatTurnFoldTip, durText, steps)
	open := syncedSetOpenSignal(state.ExpandedTurns, info.TurnID)

	co := ui.CollapsibleBase(open)
	co.Trigger.Label(a11yLabel).Tooltip(tip).Style(quietDisclosureTriggerAttrs(ct)...).OnClick(func() {
		state.HoldPlace()
		next := !open.Peek()
		open.Set(next)
		state.ExpandedTurns.Set(info.TurnID, next)
	}).Children(func() {
		ui.Text(durText).Style(ct.sansStyle(ct.BodySize, s.Regular), s.NoWrap(true))
		renderRotatingChevron(open, ct.HintInk)
	})
}

func isRowLiveUnreplied(state *SessionState, row *MessageRow, blocks []ToolBlock, reactive bool) bool {
	if state == nil || row == nil || hasVisibleAssistantBody(row, reactive) {
		return false
	}
	if row.TurnID != "" {
		if reactive {
			if state.SettledTurns.Has(row.TurnID) {
				return false
			}
		} else if state.SettledTurns.PeekHas(row.TurnID) {
			return false
		}
	}
	rows := state.Rows.Peek()
	if reactive {
		rows = state.Rows.Get()
	}
	found := false
	for _, r := range rows {
		if r == nil {
			continue
		}
		if !found {
			if r.ID == row.ID {
				found = true
			}
			continue
		}
		if r.Role == RoleUser {
			return false
		}
		if row.TurnID != "" && r.TurnID != "" && r.TurnID != row.TurnID {
			return false
		}
		if isWorkRunClosingRow(r, reactive) {
			return false
		}
	}
	if rowStreamingValue(row, reactive) {
		return true
	}
	if _, _, live, _ := toolRunStats(blocks); live {
		return true
	}
	if reactive {
		return state.Busy.Get()
	}
	return state.Busy.Peek()
}

func stepGroupTriggerAttrs(ct chatTokens) []s.Attr {
	return []s.Attr{
		s.Width(s.Fill),
		s.MinWidth(0),
		s.MinHeight(24),
		s.Align(s.Center),
		s.Gap(stepRowIconGap),
		s.Padding(2, 0),
		s.Radius(ChatRadiusSM),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(ct.BodyInk)),
		ct.focusRingAttr(),
	}
}

func renderStepGroupHeaderContent(
	t kit.Tokens,
	state *SessionState,
	open *ui.Signal[bool],
	headerMemo *ui.Memo[stepGroupHeaderSpec],
	timerText func() string,
	badgePillFailed bool,
) {
	baseCT := resolveChatTokens(t, state.FontScale.Peek())
	shimmerHi, shimmerIntensity := shimmerHighlightForTokens(baseCT)
	type headerIconSpec struct {
		icon string
		live bool
	}
	iconMemo := ui.NewMemo(func() headerIconSpec {
		h := headerMemo.Get()
		return headerIconSpec{icon: h.primaryIcon, live: h.live}
	})
	isLive := func() bool { return headerMemo.Get().live }
	isLivePeek := func() bool { return headerMemo.Peek().live }
	primaryText := func() string {
		h := headerMemo.Get()
		if h.live && h.liveLabel != "" {
			return h.liveLabel
		}
		return h.stats
	}
	showLiveStats := ui.NewMemo(func() bool {
		h := headerMemo.Get()
		return h.live && h.liveLabel != "" && h.stats != ""
	})
	type outcomeBadgeSpec struct {
		failed      int
		interrupted int
		live        bool
	}
	outcomeMemo := ui.NewMemo(func() outcomeBadgeSpec {
		h := headerMemo.Get()
		return outcomeBadgeSpec{failed: h.failed, interrupted: h.interrupted, live: h.live}
	})

	ui.Dynamic(func() {
		ic := iconMemo.Get()
		ct := resolveChatTokens(t, state.FontScale.Get())
		if ic.live {
			renderStepIconSlot(ct, func() {
				if ic.icon == icons.Search || ic.icon == icons.Terminal {
					renderStepToolIcon(ic.icon, ct, true, s.Color{})
					return
				}
				renderActivityMatrixLoader(activityMatrixSize(ct), ct)
			})
			return
		}
		if ic.icon != "" {
			renderStepIconSlot(ct, func() {
				renderStepToolIcon(ic.icon, ct, false, s.Color{})
			})
		}
	})
	primaryEl := ui.Text(primaryText).Style(
		s.Dynamic(func() s.Attr {
			ct := resolveChatTokens(t, state.FontScale.Get())
			return ct.sansStyle(ct.BodySize, s.Regular)
		}),
		s.SingleLine(true),
		s.MinWidth(0),
		s.Shrink(1),
		s.Overflow(s.Clip),
	)
	bindTextShimmer(primaryEl, isLive, isLivePeek, func() (s.Color, float32) {
		return shimmerHi, shimmerIntensity
	})
	ui.Show(showLiveStats, func() {
		ui.Text("\u00b7").Style(
			s.Dynamic(func() s.Attr {
				ct := resolveChatTokens(t, state.FontScale.Get())
				return s.Of(ct.sansStyle(ct.CaptionSize, s.Regular), s.TextColor(ct.HintInk))
			}),
			s.NoWrap(true),
			s.NoShrink(true),
		)
		ui.Text(func() string { return headerMemo.Get().stats }).Style(
			s.Dynamic(func() s.Attr {
				ct := resolveChatTokens(t, state.FontScale.Get())
				return s.Of(ct.sansStyle(ct.CaptionSize, s.Regular), s.TextColor(ct.HintInk))
			}),
			s.SingleLine(true),
			s.MinWidth(0),
			s.Shrink(2),
			s.Overflow(s.Clip),
		)
	})
	ui.Dynamic(func() {
		b := outcomeMemo.Get()
		ct := resolveChatTokens(t, state.FontScale.Get())
		if b.failed > 0 {
			if badgePillFailed {
				ui.Box().Style(
					s.Radius(ChatRadiusXS),
					s.Background(ct.ErrorTint),
					s.Padding(1, 6),
					s.NoShrink(true),
				).Children(func() {
					ui.Text(t.Tf(i18n.KeyChatDFailed, b.failed)).Style(
						ct.tabularSansStyle(ct.CaptionSize, s.Medium),
						s.TextColor(ct.ErrorInk),
						s.NoWrap(true),
					)
				})
				return
			}
			ui.Text(t.Tf(i18n.KeyChatDFailed, b.failed)).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.ErrorInk),
				s.NoWrap(true),
				s.NoShrink(true),
			)
		} else if b.interrupted > 0 {
			ui.Text(t.Tf(i18n.KeyChatDInterrupted, b.interrupted)).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.WarnInk),
				s.NoWrap(true),
				s.NoShrink(true),
			)
		} else if !b.live {
			ui.Box().Style(s.TextColor(ct.HintInk), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Check, 12)
			})
		}
	})
	ui.Spacer()
	renderReasoningTimerBadge(t, state, timerText)
	renderRotatingChevron(open, baseCT.HintInk)
}

type workRunShellSpec struct {
	runKey             string
	autoExpandLive     *ui.Memo[bool]
	hasManualChildOpen func() bool
	headerBlocks       func() ([]ToolBlock, bool)
	startAt            time.Time
	historicalDurMs    func() int64
	triggerLabel       func() string
	triggerTooltip     func() string
	badgePillFailed    bool
	scrollSignature    func() string
	totalCount         func() int
	bindFindReveal     func(showAllSteps *ui.Signal[bool])
	renderItems        func(showAllSteps *ui.Signal[bool])
}

func renderWorkRunCollapsibleShell(t kit.Tokens, state *SessionState, spec workRunShellSpec) {
	initOpen := state.ExpandedToolRuns.PeekHas(spec.runKey)
	if !initOpen && !state.isToolRunManuallySet(spec.runKey) {
		if spec.hasManualChildOpen != nil && spec.hasManualChildOpen() {
			initOpen = true
			if c := ui.Current(); c != nil {
				c.Post(func() {
					if !state.isToolRunManuallySet(spec.runKey) && !state.ExpandedToolRuns.PeekHas(spec.runKey) {
						state.ExpandedToolRuns.Add(spec.runKey)
					}
				})
			}
		} else if spec.autoExpandLive.Peek() {
			initOpen = true
		}
	}
	open := syncedSetOpenSignalWithInit(state.ExpandedToolRuns, spec.runKey, initOpen)
	watchWorkRunAutoExpand(state, spec.runKey, spec.autoExpandLive, open)
	isFullExpanded, bounded, autoFollowLive := newWorkRunExpandMemos(state, spec.runKey, spec.autoExpandLive)
	skipInitialEnter := initOpen
	baseCT := resolveChatTokens(t, state.FontScale.Peek())

	headerMemo := ui.NewMemo(func() stepGroupHeaderSpec {
		blocks, ok := spec.headerBlocks()
		if !ok {
			return stepGroupHeaderSpec{}
		}
		return resolveStepGroupHeader(t, blocks, spec.autoExpandLive.Get())
	})
	timerText := bindReasoningLiveTimer(
		ui.Current(), state, spec.runKey, spec.startAt, true,
		func() bool { return headerMemo.Get().live },
		func() bool { return headerMemo.Peek().live },
		spec.historicalDurMs,
		nil,
	)
	co := ui.CollapsibleBase(open)
	co.Trigger.Label(spec.triggerLabel).Tooltip(spec.triggerTooltip).Style(
		stepGroupTriggerAttrs(baseCT)...,
	).OnClick(func() {
		skipInitialEnter = false
		toggleWorkRunDisclosure(state, spec.runKey, open)
	}).Children(func() {
		renderStepGroupHeaderContent(t, state, open, headerMemo, timerText, spec.badgePillFailed)
	})
	co.Panel(func(panel ui.Element) {
		panelAttrs := []s.Attr{
			s.Width(s.Fill),
			s.Padding(2, 0, 2, 8),
		}
		if skipInitialEnter {
			skipInitialEnter = false
		} else {
			panelAttrs = append(panelAttrs, kit.CollapseMotion())
		}
		panel.Style(panelAttrs...)
		workScroll := bindReasoningAutoScroll(
			state,
			spec.runKey,
			open,
			func() bool { return autoFollowLive.Get() },
			func() bool { return autoFollowLive.Peek() },
			spec.scrollSignature,
		)
		showAllSteps := state.DisclosureOpenSignal(spec.runKey+":all-steps", false)
		if spec.bindFindReveal != nil {
			spec.bindFindReveal(showAllSteps)
		}
		hiddenCount := ui.NewMemo(func() int {
			if showAllSteps.Get() {
				return 0
			}
			total := spec.totalCount()
			if total <= workRunVisibleStepCap {
				return 0
			}
			return total - workRunVisibleStepCap
		})
		ui.Column().TrackScroll(workScroll).ScrollbarStyle(workRunScrollbarStyle()).Style(
			workRunScrollColumnAttrs(baseCT, bounded, state)...,
		).Children(func() {
			ui.Show(func() bool { return hiddenCount.Get() > 0 }, func() {
				ui.Dynamic(func() {
					n := hiddenCount.Get()
					if n <= 0 {
						return
					}
					ct := resolveChatTokens(t, state.FontScale.Get())
					lbl := ct.Tokens.T(i18n.KeyChatShowMore) + " (" +
						ct.Tokens.Plural(n, i18n.KeyChatStepCountSingular, i18n.KeyChatStepCountPlural) + ")"
					renderGhostTextButton(ct, lbl, fmt.Sprintf("Show %d earlier steps", n), func() {
						state.HoldPlace()
						showAllSteps.Set(true)
					}, s.AlignSelf(s.Start))
				})
			})
			spec.renderItems(showAllSteps)
		})
		renderWorkRunExpandAllFooter(t, state, spec.runKey, bounded, isFullExpanded, workScroll)
	})
}

func renderCrossRowWorkRun(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	anchorRowID string,
	runMemo *ui.Memo[*WorkRunGroup],
) {
	runKey := "workrun:" + anchorRowID
	blocksMemo := ui.NewMemoFunc(func() []ToolBlock {
		r := runMemo.Get()
		if r == nil {
			return nil
		}
		if len(r.Blocks) > 0 {
			return r.Blocks
		}
		return collectWorkRunSummaryBlocks(r.Rows, true)
	}, slices.Equal)
	autoExpandLive := ui.NewMemo(func() bool {
		r := runMemo.Get()
		if r == nil || r.HasFollowingReply || !r.IsLatestTurn {
			return false
		}
		if r.TurnID != "" && state.SettledTurns.Has(r.TurnID) {
			return false
		}
		if state.Busy.Get() {
			return true
		}
		_, _, live, _ := toolRunStats(blocksMemo.Get())
		return live
	})
	var startAt time.Time
	if grp := runMemo.Peek(); grp != nil {
		startAt = workRunStartTime(grp.Rows, time.Time{})
	}
	renderWorkRunCollapsibleShell(t, state, workRunShellSpec{
		runKey:         runKey,
		autoExpandLive: autoExpandLive,
		hasManualChildOpen: func() bool {
			grp := runMemo.Peek()
			return grp != nil && state.hasManuallyExpandedWorkRun(grp.Rows)
		},
		headerBlocks: func() ([]ToolBlock, bool) {
			if runMemo.Get() == nil {
				return nil, false
			}
			return blocksMemo.Get(), true
		},
		startAt: startAt,
		historicalDurMs: func() int64 {
			if r := runMemo.Get(); r != nil {
				return workRunHistoricalDurationMs(r.Rows, blocksMemo.Get())
			}
			return 0
		},
		triggerLabel: func() string {
			if runMemo.Get() != nil {
				return "Work run " + SummarizeToolRun(blocksMemo.Get())
			}
			return "Work run"
		},
		triggerTooltip: func() string {
			if runMemo.Get() != nil {
				return t.Plural(len(blocksMemo.Get()), i18n.KeyChatStepCountSingular, i18n.KeyChatStepCountPlural)
			}
			return ""
		},
		badgePillFailed: true,
		scrollSignature: func() string {
			if r := runMemo.Get(); r != nil {
				return fmt.Sprintf("%d:%d", len(r.Rows), len(blocksMemo.Get()))
			}
			return ""
		},
		totalCount: func() int {
			if r := runMemo.Get(); r != nil {
				return len(r.Rows)
			}
			return 0
		},
		bindFindReveal: func(showAllSteps *ui.Signal[bool]) {
			if state == nil || state.Find == nil {
				return
			}
			ui.WatchFunc(func() FindResult {
				return state.Find.Result.Get()
			}, func(res, _ FindResult) {
				if showAllSteps.Peek() || res.Total == 0 || res.ActiveIndex < 0 || res.ActiveIndex >= len(res.Matches) {
					return
				}
				targetID := res.Matches[res.ActiveIndex].MessageID
				r := runMemo.Peek()
				if r == nil || len(r.Rows) <= workRunVisibleStepCap {
					return
				}
				cutoff := len(r.Rows) - workRunVisibleStepCap
				for i := 0; i < cutoff; i++ {
					if r.Rows[i] != nil && r.Rows[i].ID == targetID {
						showAllSteps.Set(true)
						return
					}
				}
			}, func(a, b FindResult) bool {
				return a.Query == b.Query && a.ActiveIndex == b.ActiveIndex && a.Total == b.Total
			})
		},
		renderItems: func(showAllSteps *ui.Signal[bool]) {
			memberRows := ui.NewMemoFunc(func() []*MessageRow {
				r := runMemo.Get()
				if r == nil {
					return nil
				}
				if !showAllSteps.Get() && len(r.Rows) > workRunVisibleStepCap {
					return r.Rows[len(r.Rows)-workRunVisibleStepCap:]
				}
				return r.Rows
			}, slices.Equal)
			ui.For(memberRows, func(m *MessageRow) string {
				if m == nil {
					return ""
				}
				return m.ID
			}, func(member *MessageRow) {
				if member == nil {
					return
				}
				if member.Role == RoleReasoning {
					renderStreamingReasoningRow(t, state, actions, member, runKey)
					return
				}
				renderMemberToolBlocks(t, state, actions, member, runKey)
			})
		},
	})
}

func renderMemberToolBlocks(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	member *MessageRow,
	runKey string,
) {
	blkIDs := ui.NewMemoFunc(func() []string {
		tools := member.Tools.Get()
		if len(tools) > 0 {
			ids := make([]string, len(tools))
			for i, blk := range tools {
				ids[i] = blk.ID
			}
			return ids
		}
		if strings.TrimSpace(member.Text.Get()) != "" {
			return []string{member.ID + "-tool"}
		}
		return nil
	}, slices.Equal)
	ui.For(blkIDs, func(id string) string { return id }, func(blkID string) {
		blkMemo := ui.NewMemoFunc(func() *ToolBlock {
			tools := member.Tools.Get()
			for i := range tools {
				if tools[i].ID == blkID {
					b := tools[i]
					return &b
				}
			}
			if len(tools) == 0 && blkID == member.ID+"-tool" {
				if txt := strings.TrimSpace(member.Text.Get()); txt != "" {
					b := ToolBlock{
						ID:      blkID,
						Kind:    "tool",
						Name:    "tool",
						Summary: txt,
						Status:  ToolStatusDone,
					}
					return &b
				}
			}
			return nil
		}, toolBlockPtrEqual)
		renderReactiveToolBlock(t, state, actions, member, blkMemo, runKey)
	})
}

func renderGroupedToolRun(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	runKey string,
	segMemo *ui.Memo[*ToolSegment],
) {
	autoExpandLive := ui.NewMemo(func() bool {
		seg := segMemo.Get()
		if seg == nil {
			return false
		}
		return isRowLiveUnreplied(state, row, seg.Blocks, true)
	})
	var startAt time.Time
	if row != nil {
		startAt = row.CreatedAt
	}
	renderWorkRunCollapsibleShell(t, state, workRunShellSpec{
		runKey:         runKey,
		autoExpandLive: autoExpandLive,
		hasManualChildOpen: func() bool {
			seg := segMemo.Peek()
			return seg != nil && state.hasManuallyExpandedToolBlock(row, seg.Blocks)
		},
		headerBlocks: func() ([]ToolBlock, bool) {
			seg := segMemo.Get()
			if seg == nil {
				return nil, false
			}
			return seg.Blocks, true
		},
		startAt: startAt,
		historicalDurMs: func() int64 {
			if seg := segMemo.Get(); seg != nil {
				var rows []*MessageRow
				if row != nil {
					rows = []*MessageRow{row}
				}
				return workRunHistoricalDurationMs(rows, seg.Blocks)
			}
			return 0
		},
		triggerLabel: func() string {
			if seg := segMemo.Get(); seg != nil {
				return "Tool run " + seg.Summary
			}
			return "Tool run"
		},
		triggerTooltip: func() string {
			if seg := segMemo.Get(); seg != nil {
				return t.Plural(len(seg.Blocks), i18n.KeyChatStepCountSingular, i18n.KeyChatStepCountPlural)
			}
			return ""
		},
		scrollSignature: func() string {
			if seg := segMemo.Get(); seg != nil {
				return fmt.Sprintf("%d", len(seg.Blocks))
			}
			return ""
		},
		totalCount: func() int {
			if seg := segMemo.Get(); seg != nil {
				return len(seg.Blocks)
			}
			return 0
		},
		renderItems: func(showAllSteps *ui.Signal[bool]) {
			blkIDs := ui.NewMemoFunc(func() []string {
				seg := segMemo.Get()
				if seg == nil {
					return nil
				}
				blocks := seg.Blocks
				if !showAllSteps.Get() && len(blocks) > workRunVisibleStepCap {
					blocks = blocks[len(blocks)-workRunVisibleStepCap:]
				}
				ids := make([]string, len(blocks))
				for i, blk := range blocks {
					ids[i] = blk.ID
				}
				return ids
			}, slices.Equal)
			ui.For(blkIDs, func(id string) string { return id }, func(blkID string) {
				blkMemo := ui.NewMemoFunc(func() *ToolBlock {
					seg := segMemo.Get()
					if seg == nil {
						return nil
					}
					for i := range seg.Blocks {
						if seg.Blocks[i].ID == blkID {
							b := seg.Blocks[i]
							return &b
						}
					}
					return nil
				}, toolBlockPtrEqual)
				renderReactiveToolBlock(t, state, actions, row, blkMemo, runKey)
			})
		},
	})
}

func renderReactiveToolBlock(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	blkMemo *ui.Memo[*ToolBlock],
	runKey string,
) {
	kindMemo := ui.NewMemo(func() string {
		blk := blkMemo.Get()
		if blk == nil {
			return ""
		}
		if isSubagentBlock(*blk) {
			return "subagent"
		}
		if isReasoningBlock(*blk) {
			return "reasoning"
		}
		return "tool"
	})
	ui.Dynamic(func() {
		switch kindMemo.Get() {
		case "subagent":
			ui.Dynamic(func() {
				blk := blkMemo.Get()
				if blk == nil {
					return
				}
				ct := resolveChatTokens(t, state.FontScale.Get())
				renderSubagentRunRow(ct, state, actions, *blk)
			})
		case "reasoning":
			renderReasoningBlock(t, state, actions, row, blkMemo, runKey)
		case "tool":
			renderSingleToolBlock(t, state, actions, row, blkMemo, runKey)
		}
	})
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
	if isReasoningBlock(blk) {
		if body, _ := reasoningBlockParts(&blk); body != "" && strings.Contains(strings.ToLower(body), q) {
			return true
		}
	}
	hay := strings.ToLower(blk.Command + "\n" + blk.ArgsJSON + "\n" + blk.Output + "\n" + blk.DiffPatch)
	return strings.Contains(hay, q)
}

func reasoningBlockParts(blk *ToolBlock) (body, customLabel string) {
	if blk == nil {
		return "", ""
	}
	body = strings.TrimSpace(blk.Output)
	sum := strings.TrimSpace(blk.Summary)
	if strings.HasPrefix(strings.ToLower(sum), "thought") || strings.HasPrefix(strings.ToLower(sum), "thinking") {
		customLabel = sum
	} else if body == "" && sum != "" {
		body = sum
	}
	return body, customLabel
}

func renderReasoningBlock(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	blkMemo *ui.Memo[*ToolBlock],
	runKey string,
) {
	initBlk := blkMemo.Peek()
	if initBlk == nil {
		return
	}
	blkID := initBlk.ID
	baseCT := resolveChatTokens(t, state.FontScale.Peek())
	shimmerHi, shimmerIntensity := shimmerHighlightForTokens(baseCT)
	isLive := func() bool {
		blk := blkMemo.Get()
		if blk == nil {
			return false
		}
		if blk.Status != ToolStatusRunning && !blk.ActiveThinking {
			return false
		}
		return state == nil || state.Busy.Get()
	}
	isLivePeek := func() bool {
		blk := blkMemo.Peek()
		if blk == nil {
			return false
		}
		if blk.Status != ToolStatusRunning && !blk.ActiveThinking {
			return false
		}
		return state == nil || state.Busy.Peek()
	}
	liveNow := isLivePeek()
	open, openKey := watchToolBlockOpen(state, row, *initBlk, liveNow)
	c := ui.Current()
	var createdAt time.Time
	if row != nil {
		createdAt = row.CreatedAt
	}
	reconcileReasoningDisclosureOnMount(c, state, openKey, createdAt, liveNow, toolBlockHasFindHit(state, row, *initBlk), nil)

	ui.Watch(isLive, func(live, prev bool) {
		prevLive := state.markReasoningLive(openKey, live)
		if live {
			if !prev {
				state.SyncDisclosureAuto(openKey, true)
			}
			return
		}
		cur := blkMemo.Peek()
		hasHit := cur != nil && toolBlockHasFindHit(state, row, *cur)
		if (prev || prevLive || open.Peek()) && !hasHit {
			state.SyncDisclosureAuto(openKey, false)
		}
	})

	heading := func() string {
		if _, customLabel := reasoningBlockParts(blkMemo.Get()); customLabel != "" {
			return customLabel
		}
		return reasoningHeading(t, isLive())
	}
	timerText := bindReasoningLiveTimer(
		c, state, openKey, createdAt, true, isLive, isLivePeek,
		func() int64 {
			blk := blkMemo.Get()
			if blk == nil {
				return 0
			}
			if _, customLabel := reasoningBlockParts(blk); customLabel != "" {
				return 0
			}
			if blk.DurationMs > 0 {
				return blk.DurationMs
			}
			if row != nil && row.DurationMs > 0 {
				return row.DurationMs
			}
			return 0
		},
		nil,
	)
	showTimer := func() string {
		if _, customLabel := reasoningBlockParts(blkMemo.Get()); customLabel != "" && !isLive() {
			return ""
		}
		return timerText()
	}
	bodySig := ui.NewMemo(func() string {
		body, _ := reasoningBlockParts(blkMemo.Get())
		return body
	})
	hasBody := ui.NewMemo(func() bool {
		return bodySig.Get() != ""
	})

	ui.Column().Role(ui.RoleGroup).Label("Reasoning " + blkID).Style(s.Width(s.Fill)).Children(func() {
		ui.Show(hasBody, func() {
			co := ui.CollapsibleBase(open)
			co.Trigger.Label(heading).Style(reasoningDisclosureTriggerAttrs(baseCT)...).OnClick(func() {
				state.HoldPlace()
				next := !open.Peek()
				state.pauseReasoningAutoFollow(runKey, next)
				state.SetDisclosureOpenManual(openKey, next)
			}).Children(func() {
				ui.Dynamic(func() {
					rct := resolveChatTokens(t, state.FontScale.Get())
					renderStepIconSlot(rct, func() {
						renderThinkingBrainIcon(thinkingBrainSize(rct), rct, isLive())
					})
				})
				headingEl := ui.Text(heading).Style(
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						return ct.sansStyle(ct.BodySize, s.Regular)
					}),
					s.NoWrap(true),
				)
				bindTextShimmer(headingEl, isLive, isLivePeek, func() (s.Color, float32) {
					return shimmerHi, shimmerIntensity
				})
				renderReasoningTimerBadge(t, state, showTimer)
				ui.Spacer()
				renderRotatingChevron(open, baseCT.HintInk)
			})
			co.Panel(func(panel ui.Element) {
				panel.Style(
					s.Width(s.Fill),
					s.Overflow(s.Clip),
					kit.CollapseMotion(),
				)
				previewScroll := bindReasoningAutoScroll(
					state,
					openKey,
					open,
					func() bool { return isLive() && stateExpandLimits(state).ReasoningLive > 0 },
					func() bool { return isLivePeek() && stateExpandLimitsPeek(state).ReasoningLive > 0 },
					bodySig.Get,
				)
				ui.Box().TrackScroll(previewScroll).Style(
					s.Width(s.Fill),
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return s.Padding(4, 0, 0, stepRowTextIndent(rct))
					}),
					s.Dynamic(func() s.Attr {
						lim := stateExpandLimits(state)
						if isLive() {
							return boundedScrollHeightAttr(lim.ReasoningLive)
						}
						return boundedScrollHeightAttr(lim.Reasoning)
					}),
				).Children(func() {
					isDone := func() bool { return !isLive() }
					ui.Dynamic(func() {
						ct := resolveChatTokens(t, state.FontScale.Get())
						mdOpts := buildReasoningMarkdownOptionsForSession(t, ct, state, actions)
						findQ := activeFindQuery(state)
						if findQ != "" {
							mdText := func() string {
								return injectFindMarks(bodySig.Get(), findQ)
							}
							markdown.View(mdText, mdOpts).Style(s.Width(s.Fill))
							return
						}
						if isLivePeek() {
							markdown.Stream(bodySig, isDone, mdOpts).Style(s.Width(s.Fill))
							return
						}
						markdown.View(bodySig, mdOpts).Style(s.Width(s.Fill))
					})
				})
			})
		}, func() {
			ui.Row().Style(
				s.MinHeight(24),
				s.Align(s.Center),
				s.Gap(stepRowIconGap),
				s.Padding(2, 0),
				s.TextColor(baseCT.MutedInk),
			).Children(func() {
				ui.Dynamic(func() {
					ct := resolveChatTokens(t, state.FontScale.Get())
					renderStepIconSlot(ct, func() {
						renderThinkingBrainIcon(thinkingBrainSize(ct), ct, isLive())
					})
				})
				headingEl := ui.Text(heading).Style(
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						return ct.sansStyle(ct.BodySize, s.Regular)
					}),
					s.NoWrap(true),
				)
				bindTextShimmer(headingEl, isLive, isLivePeek, func() (s.Color, float32) {
					return shimmerHi, shimmerIntensity
				})
				renderReasoningTimerBadge(t, state, showTimer)
			})
		})
	})
}

func bindReasoningAutoScroll(
	state *SessionState,
	key string,
	open *ui.Signal[bool],
	isLive func() bool,
	isLivePeek func() bool,
	contentSig func() string,
) *ui.ScrollState {
	ent := state.reasoningScrollState(key)
	scroll := ent.scroll

	prevY := ui.Untrack(scroll.Y)
	prevMaxY := ui.Untrack(scroll.MaxY)
	ui.Watch(func() [2]float32 {
		return [2]float32{scroll.Y(), scroll.MaxY()}
	}, func(cur, _ [2]float32) {
		y, maxY := cur[0], cur[1]
		if maxY <= 0 {
			if !ent.holdAutoFollow {
				ent.autoFollow = true
			}
			prevY, prevMaxY = y, maxY
			return
		}
		if y < prevY-1 && maxY-y > 1 {
			ent.autoFollow = false
			prevY, prevMaxY = y, maxY
			return
		}
		if maxY > prevMaxY && y >= prevY-1 && ent.autoFollow && isLivePeek() && open.Peek() {
			scroll.ScrollTo(0, math.MaxFloat32)
			prevY, prevMaxY = y, maxY
			return
		}
		if !ent.autoFollow && ((y > prevY+1 && maxY-y <= 16) || (!ent.holdAutoFollow && maxY-y <= 1)) {
			ent.autoFollow = true
			ent.holdAutoFollow = false
		}
		prevY, prevMaxY = y, maxY
	})

	if isLivePeek() && open.Peek() && ent.autoFollow {
		scroll.ScrollTo(0, math.MaxFloat32)
	}

	ui.Watch(open.Get, func(nowOpen, _ bool) {
		if nowOpen && isLivePeek() && ent.autoFollow {
			scroll.ScrollTo(0, math.MaxFloat32)
		}
	})

	if contentSig != nil {
		ui.Watch(func() string {
			if !isLive() || !open.Get() {
				return ""
			}
			return contentSig()
		}, func(txt, _ string) {
			if txt != "" && ent.autoFollow {
				scroll.ScrollTo(0, math.MaxFloat32)
			}
		})
	}

	return scroll
}

func renderSubagentRunRow(ct chatTokens, state *SessionState, actions ChatActions, blk ToolBlock) {
	hovered := ui.NewSignal(false)
	focused := ui.NewSignal(false)

	title := strings.TrimSpace(blk.Name)
	displayTitle := title
	hasNamedTitle := true
	if title == "" || strings.EqualFold(title, "subagent") {
		title = "Subagent"
		displayTitle = ct.Tokens.T(i18n.KeyChatSubagent)
		hasNamedTitle = false
	}
	spawnVerb := ct.Tokens.T(i18n.KeyChatVerbSpawnedSubagent)
	if blk.Status == ToolStatusRunning {
		spawnVerb = ct.Tokens.T(i18n.KeyChatVerbSpawningSubagent)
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
		targetID := strings.TrimSpace(blk.SubagentID)
		if targetID == "" {
			targetID = blk.ID
		}
		workers := state.Workers.Peek()
		matched := false
		for _, w := range workers {
			if w.ID == targetID || w.ID == blk.ID || (w.Name != "" && strings.EqualFold(w.Name, title)) {
				targetID = w.ID
				matched = true
				break
			}
		}
		if !matched && len(workers) == 1 {
			targetID = workers[0].ID
		}
		if targetID != "" {
			if actions != nil && actions.OpenSubagentPanel(targetID) {
				return
			}
			state.OpenSubagent(targetID)
		}
	}

	rowEl := ui.Row().Role(ui.RoleButton).Label("Subagent "+title).Focusable().Style(
		s.Width(s.Fill),
		s.MinWidth(0),
		s.MinHeight(28),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(2, 4),
		s.Radius(ChatRadiusMD),
		s.Overflow(s.Clip),
		s.Background(s.Transparent),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG)),
		ct.focusRingAttr(),
	)
	rowEl.OnHover(func(in bool) { hovered.Set(in) })
	rowEl.OnFocus(func(on bool) { focused.Set(on) })
	rowEl.OnClick(openSubagent)
	rowEl.Children(func() {
		renderStepIconSlot(ct, func() {
			icons.Render(icons.SubagentSpawn, stepRowIconSize(ct)+1)
		}, s.TextColor(ct.MutedInk))
		renderStatusDot(7, dotColor)
		ui.Text(spawnVerb).Style(
			ct.sansStyle(ct.BodySize, s.Regular),
			s.TextColor(ct.MutedInk),
			s.NoWrap(true),
			s.NoShrink(true),
		)
		if hasNamedTitle {
			ui.Text(displayTitle).Style(
				ct.sansStyle(ct.BodySize, s.Medium),
				s.TextColor(ct.BodyInk),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
				s.Overflow(s.Clip),
			)
		}
		if summary != "" {
			ui.Text(summary).Style(
				ct.sansStyle(ct.BodySize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
				s.Overflow(s.Clip),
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
			ui.Text(ct.Tokens.T(i18n.KeyCommonOpen)).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
			icons.Render(icons.ArrowUpRight, 12)
		})
	})
}

var rawToolPrefixes = []string{
	"read_file", "edit_file", "write_file", "run_command", "run_workflow", "execute",
	"search_web", "grep_search", "find_by_name", "list_dir",
	"update_focus", "update_steps", "manage_task", "bash", "shell", "grep", "read", "edit", "write",
}

func stripRedundantToolPrefix(sum, name, verb, displayVerb string) string {
	cur := strings.TrimSpace(sum)
	if cur == "" {
		return ""
	}
	stripOne := func(prefix string) bool {
		p := strings.TrimSpace(prefix)
		if p == "" {
			return false
		}
		lowCur := strings.ToLower(cur)
		lowP := strings.ToLower(p)
		if strings.HasPrefix(lowCur, lowP+" ") {
			cur = strings.TrimSpace(cur[len(p):])
			return true
		}
		if strings.HasPrefix(lowCur, lowP+":") {
			cur = strings.TrimSpace(cur[len(p)+1:])
			return true
		}
		if lowCur == lowP {
			cur = ""
			return true
		}
		return false
	}
	for range 3 {
		changed := stripOne(verb) || stripOne(displayVerb) || stripOne(name)
		if !changed && strings.EqualFold(verb, displayVerb) && (verb == "Running" || verb == "Ran") {
			changed = stripOne("run")
		}
		if !changed {
			for _, p := range rawToolPrefixes {
				if stripOne(p) {
					changed = true
					break
				}
			}
		}
		if !changed || cur == "" {
			break
		}
	}
	return cur
}

func formatToolTarget(verb, displayVerb string, blk ToolBlock) (target string, useFileLink bool) {
	if blk.Path != "" {
		return blk.Path, true
	}
	cleaned := stripRedundantToolPrefix(blk.Summary, blk.Name, verb, displayVerb)
	if cleaned == "" {
		return strings.TrimSpace(blk.Command), false
	}
	if p, _, ok := DetectInlineCodePath(cleaned); ok {
		low := strings.ToLower(blk.Name)
		if strings.Contains(low, "read") || strings.Contains(low, "edit") ||
			strings.Contains(low, "write") || strings.Contains(low, "view") {
			return p, true
		}
	}
	return cleaned, false
}

func toolMetaBadge(t kit.Tokens, blk ToolBlock) (string, bool) {
	tr := parseThenRunBlock(blk)
	return toolMetaBadgeFromStatus(t, blk.Status, tr.status)
}

func toolMetaBadgeFromStatus(t kit.Tokens, status ToolStatus, thenRunStatus string) (string, bool) {
	if thenRunStatus != "" {
		if lbl, isErr := thenRunStatusTag(t, thenRunStatus); lbl != "" {
			return lbl, isErr
		}
	}
	switch status {
	case ToolStatusFailed:
		return t.T(i18n.KeyChatFailed), true
	case ToolStatusInterrupted:
		return t.T(i18n.KeyChatInterrupted), false
	case ToolStatusRunning:
		return t.T(i18n.KeyChatRunning), false
	default:
		return "", false
	}
}

type thenRunView struct {
	active      bool
	command     string
	status      string
	mutationOut string
	metaLines   string
	cmdOutput   string
}

func parseThenRunMarkerLine(line string) (status, cmd string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[then_run:") {
		return "", "", false
	}
	end := strings.IndexByte(trimmed, ']')
	if end <= len("[then_run:") {
		return "", "", false
	}
	st := strings.ToLower(strings.TrimSpace(trimmed[len("[then_run:"):end]))
	switch st {
	case "running", "succeeded", "failed", "timed_out", "cancelled", "skipped":
		return st, strings.TrimSpace(trimmed[end+1:]), true
	default:
		return "", "", false
	}
}

func isThenRunMetaLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	return strings.HasPrefix(trimmed, "Exit code:") ||
		strings.HasPrefix(trimmed, "Full output:") ||
		strings.HasPrefix(trimmed, "Mutation did not fully succeed") ||
		strings.HasPrefix(trimmed, "Cancelled after mutation") ||
		strings.HasPrefix(trimmed, "Command completion was not confirmed")
}

func parseThenRunBlock(blk ToolBlock) thenRunView {
	cmd := strings.TrimSpace(blk.ThenRunCommand)
	status := strings.ToLower(strings.TrimSpace(blk.ThenRunStatus))
	if cmd == "" && status == "" && !strings.Contains(blk.Output, "[then_run:") {
		return thenRunView{}
	}
	out := blk.Output
	if strings.Contains(out, "\r\n") {
		out = strings.ReplaceAll(out, "\r\n", "\n")
	}

	var mutLines, metaLines, cmdLines []string
	foundMarker := false
	inMeta := false
	for _, line := range strings.Split(out, "\n") {
		if !foundMarker {
			if st, markerCmd, ok := parseThenRunMarkerLine(line); ok {
				foundMarker = true
				inMeta = true
				status = st
				if markerCmd != "" {
					cmd = markerCmd
				}
				continue
			}
			mutLines = append(mutLines, line)
			continue
		}
		if inMeta && isThenRunMetaLine(line) {
			metaLines = append(metaLines, strings.TrimSpace(line))
			continue
		}
		inMeta = false
		cmdLines = append(cmdLines, line)
	}

	if !foundMarker && cmd == "" && status == "" {
		return thenRunView{}
	}
	if status == "running" && blk.Status != ToolStatusRunning {
		switch blk.Status {
		case ToolStatusFailed:
			status = "failed"
		case ToolStatusInterrupted:
			status = "cancelled"
		default:
			status = "succeeded"
		}
	}
	mutOut := strings.TrimSpace(strings.Join(mutLines, "\n"))
	if !foundMarker {
		mutOut = strings.TrimSpace(out)
	}
	return thenRunView{
		active:      true,
		command:     cmd,
		status:      status,
		mutationOut: mutOut,
		metaLines:   strings.TrimSpace(strings.Join(metaLines, "\n")),
		cmdOutput:   strings.TrimSpace(strings.Join(cmdLines, "\n")),
	}
}

func thenRunStatusTag(t kit.Tokens, status string) (label string, isErr bool) {
	switch status {
	case "running":
		return t.T(i18n.KeyChatRunning), false
	case "failed":
		return t.T(i18n.KeyChatFailed), true
	case "timed_out":
		return t.T(i18n.KeyChatThenRunTimedOut), true
	case "cancelled":
		return t.T(i18n.KeyChatThenRunCancelled), false
	case "skipped":
		return t.T(i18n.KeyChatThenRunSkipped), false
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

func stripReadLineNumberPrefix(line string) string {
	s := strings.TrimLeft(line, " \t")
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(s) {
		return s
	}
	if s[i] == ':' || s[i] == '|' || s[i] == '\t' {
		return strings.TrimLeft(s[i+1:], " \t")
	}
	return s
}

func extractSkillFrontmatterName(output string) string {
	if len(output) > 2048 {
		output = output[:2048]
	}
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	inFM := false
	for idx, raw := range lines {
		if idx >= 30 {
			break
		}
		line := strings.TrimSpace(stripReadLineNumberPrefix(raw))
		if !inFM {
			if line == "" {
				continue
			}
			if line == "---" {
				inFM = true
				continue
			}
			break
		}
		if line == "---" || line == "..." {
			break
		}
		if len(line) > 5 && strings.EqualFold(line[:5], "name:") {
			val := strings.TrimSpace(line[5:])
			val = strings.Trim(val, `"'`)
			val = strings.TrimSpace(val)
			if val != "" && !strings.ContainsAny(val, `/\`) {
				return val
			}
		}
	}
	return ""
}

func normalizeSkillPathParts(p string) []string {
	clean := strings.TrimSpace(p)
	if clean == "" {
		return nil
	}
	if idx := strings.LastIndexByte(clean, ':'); idx > 1 {
		tail := clean[idx+1:]
		valid := len(tail) > 0
		hasDigit := false
		for i := 0; i < len(tail); i++ {
			c := tail[i]
			if c >= '0' && c <= '9' {
				hasDigit = true
				continue
			}
			if c != '-' && c != '~' {
				valid = false
				break
			}
		}
		if valid && hasDigit {
			clean = clean[:idx]
		}
	}
	norm := strings.TrimRight(strings.ReplaceAll(clean, "\\", "/"), "/")
	if norm == "" {
		return nil
	}
	return strings.Split(norm, "/")
}

func isValidSkillDirSeg(seg string) bool {
	s := strings.TrimSpace(seg)
	return s != "" && s != "." && s != ".." && !(len(s) == 2 && s[1] == ':')
}

func isSkillsRootSeg(seg string) bool {
	return strings.EqualFold(seg, "skills") || strings.EqualFold(seg, ".skills")
}

func extractSkillPathLabel(p string) (label string, isRef bool, ok bool) {
	parts := normalizeSkillPathParts(p)
	if len(parts) == 0 {
		return "", false, false
	}
	if strings.EqualFold(parts[len(parts)-1], "skill.md") {
		for i := len(parts) - 2; i >= 0; i-- {
			if isValidSkillDirSeg(parts[i]) {
				return strings.TrimSpace(parts[i]), false, true
			}
		}
		return "", false, true
	}
	for i := len(parts) - 2; i >= 2; i-- {
		if !strings.EqualFold(parts[i], "references") {
			continue
		}
		skillDir := strings.TrimSpace(parts[i-1])
		if !isValidSkillDirSeg(skillDir) {
			continue
		}
		underSkills := isSkillsRootSeg(parts[i-2]) ||
			(i >= 3 && strings.HasPrefix(parts[i-2], ".") && isSkillsRootSeg(parts[i-3]))
		if !underSkills {
			continue
		}
		docParts := make([]string, 0, len(parts)-i-1)
		for _, seg := range parts[i+1:] {
			if s := strings.TrimSpace(seg); s != "" {
				docParts = append(docParts, s)
			}
		}
		if len(docParts) == 0 {
			continue
		}
		return skillDir + ": " + strings.Join(docParts, "/"), true, true
	}
	return "", false, false
}

func skillReadInfo(blk ToolBlock, resolvedPath string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(blk.Name + " " + blk.Kind))
	isReadLike := strings.Contains(lower, "read") || strings.Contains(lower, "view") ||
		strings.Contains(lower, "cat") || strings.Contains(lower, "open") ||
		strings.Contains(lower, "skill")
	if !isReadLike {
		return "", false
	}
	candidates := []string{resolvedPath, blk.Path}
	if blk.Path == "" && resolvedPath == "" && blk.Summary != "" {
		cleaned := stripRedundantToolPrefix(blk.Summary, blk.Name, "", "")
		if p, _, ok := DetectInlineCodePath(cleaned); ok {
			candidates = append(candidates, p)
		} else if cleaned != "" {
			candidates = append(candidates, cleaned)
		}
	}
	for _, cand := range candidates {
		if label, isRef, ok := extractSkillPathLabel(cand); ok {
			if !isRef {
				if fm := extractSkillFrontmatterName(blk.Output); fm != "" {
					return fm, true
				}
			}
			return label, true
		}
	}
	if strings.Contains(lower, "skill") {
		if fm := extractSkillFrontmatterName(blk.Output); fm != "" {
			return fm, true
		}
	}
	return "", false
}

func formatFileLineRange(startLine, endLine int) string {
	if startLine <= 0 {
		return ""
	}
	if endLine > startLine {
		return fmt.Sprintf(": %d~%d", startLine, endLine)
	}
	return fmt.Sprintf(": %d", startLine)
}

func displayToolStepTarget(blk ToolBlock, target string, useFileLink bool) string {
	if skillName, ok := skillReadInfo(blk, target); ok && skillName != "" {
		return skillName
	}
	if useFileLink && target != "" {
		return baseName(target) + formatFileLineRange(blk.Line, blk.EndLine)
	}
	return target
}

type toolBlockPresentation struct {
	verb          string
	displayVerb   string
	target        string
	targetDetail  string
	linkLabel     string
	useFileLink   bool
	linkPath      string
	linkLine      int
	linkEndLine   int
	iconName      string
	mutationLive  bool
	thenRunCmd    string
	thenRunStatus string
}

func askQuestionStepTargetParts(t kit.Tokens, blk ToolBlock, verb, displayVerb string) (target, detail string) {
	cleaned := stripRedundantToolPrefix(blk.Summary, blk.Name, verb, displayVerb)
	if blk.QuestionCount > 1 {
		countLabel := fmt.Sprintf(t.T(i18n.KeyChatQuestionCount), blk.QuestionCount)
		return countLabel, cleaned
	}
	return cleaned, ""
}

func resolveToolBlockPresentation(t kit.Tokens, blk ToolBlock) toolBlockPresentation {
	tr := parseThenRunBlock(blk)
	mutationStatus := blk.Status
	mutationLive := blk.Status == ToolStatusRunning
	if tr.active && tr.status != "" && tr.status != "skipped" {
		mutationStatus = ToolStatusDone
		mutationLive = false
	}
	verb, displayVerb, target, useFileLink := resolveToolStepVerbAndTarget(t, blk, mutationStatus)
	targetDetail := ""
	if isMCPToolBlock(blk) {
		mcpName := mcpBlockDisplayName(blk)
		argSum := mcpBlockArgSummary(blk, mcpName)
		target = mcpName
		targetDetail = argSum
	} else if IsAskQuestionToolName(blk.Name) {
		target, targetDetail = askQuestionStepTargetParts(t, blk, verb, displayVerb)
	}
	linkPath := blk.Path
	linkLine := blk.Line
	linkEndLine := blk.EndLine
	if linkPath == "" && useFileLink {
		if p, ln, ok := DetectInlineCodePath(target); ok {
			linkPath = p
			if linkLine == 0 {
				linkLine = ln
			}
		} else {
			linkPath = target
		}
	}
	if linkEndLine > 0 && linkEndLine < linkLine {
		linkEndLine = 0
	}
	linkLabel := ""
	if skillName, ok := skillReadInfo(blk, linkPath); ok {
		verb = pickVerb(mutationStatus == ToolStatusRunning, "Reading SKILL", "Read SKILL")
		displayVerb = localizedVerbString(t, verb)
		if skillName != "" {
			linkLabel = skillName
			target = skillName
		}
	}
	return toolBlockPresentation{
		verb:          verb,
		displayVerb:   displayVerb,
		target:        target,
		targetDetail:  targetDetail,
		linkLabel:     linkLabel,
		useFileLink:   useFileLink,
		linkPath:      linkPath,
		linkLine:      linkLine,
		linkEndLine:   linkEndLine,
		iconName:      toolBlockIcon(blk),
		mutationLive:  mutationLive,
		thenRunCmd:    tr.command,
		thenRunStatus: tr.status,
	}
}

func toolBlockIconColor(ct chatTokens, status ToolStatus) s.Color {
	if status == ToolStatusFailed {
		return ct.ErrorInk
	}
	if status == ToolStatusInterrupted {
		return ct.WarnIcon
	}
	return ct.MutedInk
}

func renderSingleToolBlock(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	blkMemo *ui.Memo[*ToolBlock],
	runKey string,
) {
	initBlk := blkMemo.Peek()
	if initBlk == nil {
		return
	}
	blkID := initBlk.ID
	baseCT := resolveChatTokens(t, state.FontScale.Peek())
	open, openKey := watchToolBlockOpen(state, row, *initBlk, false)
	skipInitialEnter := open.Peek()
	setOpen := func(next bool) {
		skipInitialEnter = false
		state.HoldPlace()
		state.pauseReasoningAutoFollow(runKey, next)
		if next {
			state.toolScrollState(openKey).ScrollTo(0, 0)
		}
		state.SetDisclosureOpenManual(openKey, next)
	}
	var triggerEl ui.Element
	toggleOpen := func() {
		setOpen(!open.Peek())
	}
	collapseDrawer := func() {
		setOpen(false)
		if triggerEl.Valid() {
			triggerEl.ScrollIntoView(ui.ScrollIntoViewOptions{})
		}
	}

	renderFileButton := func(ct chatTokens, linkPath, linkLabel string, linkLine, linkEndLine int, live bool) {
		fileText := linkLabel
		rangeSuffix := ""
		if fileText == "" {
			fileText = baseName(linkPath)
			rangeSuffix = formatFileLineRange(linkLine, linkEndLine)
		}
		textInk := ct.BodyInk
		if live {
			textInk = ct.MutedInk
		}
		rangeInk := ct.MutedInk
		cleanLinkPath := normalizeChatFilePath(linkPath)
		if actions != nil && cleanLinkPath != "" {
			geminiDoc := isGeminiArtifactPath(cleanLinkPath)
			tip := cleanLinkPath
			if geminiDoc {
				tip = ct.Tokens.T(i18n.KeyFilesOpenWithDefaultApp) + ": " + cleanLinkPath
			}
			fileBtn := ui.Row().Role(ui.RoleButton).Label("Open "+cleanLinkPath).Tooltip(tip).Focusable().Style(
				s.Align(s.Center),
				s.Padding(1, 4),
				s.Radius(ChatRadiusSM),
				s.Cursor(s.CursorPointer),
				s.TextColor(ct.LinkInk),
				s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
				s.MinWidth(0),
				s.Shrink(1),
				s.Overflow(s.Clip),
				ct.focusRingAttr(),
			)
			fileBtn.OnClick(func() {
				if geminiDoc {
					actions.OpenFileExternal(cleanLinkPath)
					return
				}
				openChatFileFromClick(actions, cleanLinkPath, linkLine)
			})
			fileBtn.Children(func() {
				pathEl := ui.Text(fileText).Style(
					ct.sansStyle(ct.BodySize, s.Regular),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
					s.Overflow(s.Clip),
				)
				applyStaticTextShimmer(pathEl, live, ct)
				if rangeSuffix != "" {
					rangeEl := ui.Text(rangeSuffix).Style(
						ct.tabularSansStyle(ct.CaptionSize, s.Regular),
						s.TextColor(rangeInk),
						s.NoWrap(true),
						s.NoShrink(true),
					)
					applyStaticTextShimmer(rangeEl, live, ct)
				}
			})
			return
		}
		ui.Row().Style(
			s.Align(s.Center),
			s.MinWidth(0),
			s.Shrink(1),
			s.Overflow(s.Clip),
		).Children(func() {
			pathEl := ui.Text(fileText).Style(
				ct.sansStyle(ct.BodySize, s.Regular),
				s.TextColor(textInk),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
				s.Overflow(s.Clip),
			)
			applyStaticTextShimmer(pathEl, live, ct)
			if rangeSuffix != "" {
				rangeEl := ui.Text(rangeSuffix).Style(
					ct.tabularSansStyle(ct.CaptionSize, s.Regular),
					s.TextColor(rangeInk),
					s.NoWrap(true),
					s.NoShrink(true),
				)
				applyStaticTextShimmer(rangeEl, live, ct)
			}
		})
	}

	type toolHeaderSpec struct {
		verb          string
		iconName      string
		displayVerb   string
		status        ToolStatus
		mutationLive  bool
		target        string
		targetDetail  string
		linkLabel     string
		hasFileLink   bool
		linkPath      string
		linkLine      int
		linkEndLine   int
		thenRunCmd    string
		thenRunStatus string
	}
	headerMemo := ui.NewMemo(func() toolHeaderSpec {
		blk := blkMemo.Get()
		if blk == nil {
			return toolHeaderSpec{}
		}
		pres := resolveToolBlockPresentation(t, *blk)
		return toolHeaderSpec{
			verb:          pres.verb,
			iconName:      pres.iconName,
			displayVerb:   pres.displayVerb,
			status:        blk.Status,
			mutationLive:  pres.mutationLive,
			target:        pres.target,
			targetDetail:  pres.targetDetail,
			linkLabel:     pres.linkLabel,
			hasFileLink:   pres.useFileLink && actions != nil && pres.linkPath != "",
			linkPath:      pres.linkPath,
			linkLine:      pres.linkLine,
			linkEndLine:   pres.linkEndLine,
			thenRunCmd:    pres.thenRunCmd,
			thenRunStatus: pres.thenRunStatus,
		}
	})
	triggerLabel := func() string {
		h := headerMemo.Get()
		if h.verb == "" && h.target == "" && h.targetDetail == "" {
			return ""
		}
		return strings.TrimSpace(strings.TrimSpace(h.verb+" "+h.target) + " " + h.targetDetail)
	}
	type toolLeadSpec struct {
		iconName     string
		displayVerb  string
		status       ToolStatus
		mutationLive bool
		target       string
		targetDetail string
		hasFileLink  bool
	}
	leadMemo := ui.NewMemo(func() toolLeadSpec {
		h := headerMemo.Get()
		return toolLeadSpec{
			iconName:     h.iconName,
			displayVerb:  h.displayVerb,
			status:       h.status,
			mutationLive: h.mutationLive,
			target:       h.target,
			targetDetail: h.targetDetail,
			hasFileLink:  h.hasFileLink,
		}
	})
	hasFileLink := ui.NewMemo(func() bool {
		return headerMemo.Get().hasFileLink
	})
	type toolFileLinkSpec struct {
		path    string
		label   string
		line    int
		endLine int
		live    bool
	}
	fileLinkMemo := ui.NewMemo(func() toolFileLinkSpec {
		h := headerMemo.Get()
		return toolFileLinkSpec{
			path:    h.linkPath,
			label:   h.linkLabel,
			line:    h.linkLine,
			endLine: h.linkEndLine,
			live:    h.mutationLive,
		}
	})
	type toolThenRunInlineSpec struct {
		cmd    string
		status string
	}
	thenRunInlineMemo := ui.NewMemo(func() toolThenRunInlineSpec {
		h := headerMemo.Get()
		return toolThenRunInlineSpec{cmd: h.thenRunCmd, status: h.thenRunStatus}
	})
	diffCountsMemo := ui.NewMemo(func() [2]int {
		blk := blkMemo.Get()
		if blk == nil {
			return [2]int{}
		}
		return [2]int{blk.Additions, blk.Deletions}
	})
	type toolMetaSpec struct {
		label string
		isErr bool
	}
	metaMemo := ui.NewMemo(func() toolMetaSpec {
		h := headerMemo.Get()
		lbl, isErr := toolMetaBadgeFromStatus(t, h.status, h.thenRunStatus)
		return toolMetaSpec{label: lbl, isErr: isErr}
	})
	hasBlock := ui.NewMemo(func() bool {
		return blkMemo.Get() != nil
	})
	hasTodoDrawer := ui.NewMemo(func() bool {
		blk := blkMemo.Get()
		return blk != nil && blk.TodoStepsJSON != ""
	})
	hasDrawer := ui.NewMemo(func() bool {
		blk := blkMemo.Get()
		if blk == nil {
			return false
		}
		if blk.TodoStepsJSON != "" || blk.Output != "" || blk.Command != "" || blk.ArgsJSON != "" || blk.ThenRunCommand != "" {
			return true
		}
		return blk.DiffPatch != "" && !isGeminiArtifactPath(blk.Path)
	})
	hasOutputDrawer := ui.NewMemo(func() bool {
		blk := blkMemo.Get()
		if blk == nil {
			return false
		}
		if blk.TodoStepsJSON != "" && blk.Status != ToolStatusFailed {
			return false
		}
		return blk.Command != "" || blk.ArgsJSON != "" || blk.Output != "" || blk.ThenRunCommand != ""
	})
	diffSpec := ui.NewMemo(func() [2]string {
		blk := blkMemo.Get()
		if blk == nil || blk.DiffPatch == "" {
			return [2]string{}
		}
		linkPath := normalizeChatFilePath(headerMemo.Get().linkPath)
		if isGeminiArtifactPath(linkPath) || isGeminiArtifactPath(blk.Path) {
			return [2]string{}
		}
		return [2]string{linkPath, blk.DiffPatch}
	})
	hasDiffDrawer := ui.NewMemo(func() bool {
		return diffSpec.Get()[1] != ""
	})

	renderDrawerBody := func() {
		ui.Show(hasTodoDrawer, func() {
			ui.Column().Role(ui.RoleList).Label("Task steps").Style(
				s.Width(s.Fill),
				s.MaxHeight(220),
				s.Overflow(s.Scroll),
				s.Padding(6, 10),
				s.Gap(4),
				s.Radius(ChatRadiusMD),
				s.Background(baseCT.SubtleFill),
				s.BorderWidth(baseCT.BorderWidth),
				s.BorderColor(baseCT.HairlineSubtle),
			).Children(func() {
				ui.Dynamic(func() {
					blk := blkMemo.Get()
					if blk == nil || blk.TodoStepsJSON == "" {
						return
					}
					steps := ParsePlanStepsJSON(blk.TodoStepsJSON)
					if len(steps) == 0 {
						return
					}
					renderPlanStepsList(resolveChatTokens(t, state.FontScale.Get()), steps, true)
				})
			})
		})
		ui.Show(hasOutputDrawer, func() {
			renderReactiveToolOutputDrawer(t, state, actions, row, openKey, runKey, blkID, blkMemo, collapseDrawer)
		})
		ui.Show(hasDiffDrawer, func() {
			renderReactiveInlineDiffCard(
				t,
				state,
				openKey+":diff",
				func() string { return diffSpec.Get()[0] },
				func() string { return diffSpec.Get()[1] },
				false,
				nil,
			)
		})
	}

	viewedImage := ui.NewMemo(func() string {
		if blk := blkMemo.Get(); blk != nil {
			return strings.TrimSpace(blk.ViewedImage)
		}
		return ""
	})

	renderLeadContent := func(includeTarget bool) {
		ui.Dynamic(func() {
			h := leadMemo.Get()
			if h.displayVerb == "" && h.iconName == "" {
				return
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			live := h.mutationLive
			renderStepIconSlot(ct, func() {
				var override s.Color
				if h.status == ToolStatusFailed {
					override = ct.ErrorInk
				} else if h.status == ToolStatusInterrupted {
					override = ct.WarnIcon
				}
				renderStepToolIcon(h.iconName, ct, live, override)
			}, s.TextColor(toolBlockIconColor(ct, h.status)))
			labelRow := ui.Row().Style(
				s.Align(s.Center),
				s.Gap(6),
				s.MinWidth(0),
				s.Shrink(1),
				s.Overflow(s.Clip),
			).Children(func() {
				ui.Text(h.displayVerb).Style(
					ct.sansStyle(ct.BodySize, s.Regular),
					s.TextColor(ct.MutedInk),
					s.NoWrap(true),
					s.NoShrink(true),
				)
				if includeTarget && !h.hasFileLink && (h.target != "" || h.targetDetail != "") {
					targetInk := ct.BodyInk
					if live {
						targetInk = ct.MutedInk
					}
					if h.target != "" {
						targetAttrs := []s.Attr{
							ct.sansStyle(ct.BodySize, s.Regular),
							s.TextColor(targetInk),
							s.SingleLine(true),
							s.Overflow(s.Clip),
						}
						if h.targetDetail != "" {
							targetAttrs = append(targetAttrs, s.NoShrink(true), s.MaxWidth(300))
						} else {
							targetAttrs = append(targetAttrs, s.MinWidth(0), s.Shrink(1))
						}
						ui.Text(h.target).Style(targetAttrs...)
					}
					if h.targetDetail != "" {
						ui.Text(h.targetDetail).Style(
							ct.sansStyle(ct.BodySize, s.Regular),
							s.TextColor(ct.MutedInk),
							s.SingleLine(true),
							s.MinWidth(0),
							s.Shrink(1),
							s.Overflow(s.Clip),
						)
					}
				}
			})
			applyStaticTextShimmer(labelRow, live, ct)
		})
	}

	renderFileLinkSlot := func() {
		ui.Show(hasFileLink, func() {
			ui.Dynamic(func() {
				fl := fileLinkMemo.Get()
				ct := resolveChatTokens(t, state.FontScale.Get())
				renderFileButton(ct, fl.path, fl.label, fl.line, fl.endLine, fl.live)
			})
		})
	}

	renderDiffCountsSlot := func() {
		ui.Dynamic(func() {
			dc := diffCountsMemo.Get()
			if dc[0] <= 0 && dc[1] <= 0 {
				return
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			if actions == nil {
				renderChatDiffCounts(ct, dc[0], dc[1])
				return
			}
			cleanPath := normalizeChatFilePath(fileLinkMemo.Get().path)
			label := "Open diff"
			tip := t.T(i18n.KeyReviewChanges)
			if cleanPath != "" {
				label = "Open diff " + cleanPath
				tip = tip + ": " + cleanPath
			}
			btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tip).Focusable().Style(
				s.Align(s.Center),
				s.Padding(1, 4),
				s.Radius(ChatRadiusSM),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(ct.HoverBG)),
				s.NoShrink(true),
				ct.focusRingAttr(),
			)
			btn.OnClick(func() {
				actions.OpenDiff(cleanPath)
			})
			btn.Children(func() {
				renderChatDiffCounts(ct, dc[0], dc[1])
			})
		})
	}

	renderThenRunInlineSlot := func(onClick func()) {
		ui.Dynamic(func() {
			tr := thenRunInlineMemo.Get()
			if tr.cmd == "" {
				return
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			live := tr.status == "running"
			iconInk := ct.MutedInk
			textInk := ct.MutedInk
			if tr.status == "failed" || tr.status == "timed_out" {
				iconInk = ct.ErrorInk
				textInk = ct.ErrorInk
			}
			attrs := []s.Attr{
				s.Align(s.Center),
				s.Gap(4),
				s.MinWidth(0),
				s.Shrink(1),
				s.Overflow(s.Clip),
			}
			if onClick != nil {
				attrs = append(attrs, s.Cursor(s.CursorPointer))
			}
			row := ui.Row().Style(attrs...)
			if onClick != nil {
				row.OnClick(onClick)
			}
			row.Children(func() {
				ui.Text("\u00b7").Style(ct.sansStyle(ct.BodySize, s.Regular), s.TextColor(ct.HintInk), s.NoShrink(true))
				var override s.Color
				if tr.status == "failed" || tr.status == "timed_out" {
					override = iconInk
				}
				renderCommandTerminalIcon(14, ct, live, override)
				cmdText := tr.cmd
				if live {
					cmdText = strings.TrimSpace(t.T(i18n.KeyChatVerbRunning) + " " + tr.cmd)
				}
				ui.Text(cmdText).Style(
					ct.monoStyle(ct.CaptionSize),
					s.TextColor(textInk),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
					s.Overflow(s.Clip),
				)
			})
			applyStaticTextShimmer(row, live, ct)
		})
	}

	renderMetaSlot := func() {
		ui.Dynamic(func() {
			m := metaMemo.Get()
			if m.label == "" {
				return
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			if m.isErr {
				ui.Box().Style(
					s.Radius(ChatRadiusXS),
					s.Background(ct.ErrorTint),
					s.Padding(1, 6),
					s.NoShrink(true),
				).Children(func() {
					ui.Text(m.label).Style(
						ct.tabularSansStyle(ct.CaptionSize, s.Medium),
						s.TextColor(ct.ErrorInk),
						s.NoWrap(true),
					)
				})
				return
			}
			ui.Text(m.label).Style(
				ct.tabularSansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.HintInk),
				s.NoWrap(true),
				s.NoShrink(true),
			)
		})
	}

	ui.Column().Role(ui.RoleGroup).Label("Tool block " + blkID).Style(s.Width(s.Fill)).Children(func() {
		ui.Show(hasDrawer, func() {
			var co *ui.CollapsibleParts
			ui.Row().Style(
				s.Width(s.Fill),
				s.MinWidth(0),
				s.MinHeight(26),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(2, 0),
				s.Overflow(s.Clip),
			).Children(func() {
				co = ui.CollapsibleBase(open)
				triggerEl = co.Trigger
				co.Trigger.Label(triggerLabel).Style(
					s.MinHeight(24),
					s.Align(s.Center),
					s.Gap(stepRowIconGap),
					s.Radius(ChatRadiusSM),
					s.Background(s.Transparent),
					s.Cursor(s.CursorPointer),
					s.Hover(s.TextColor(baseCT.StrongInk)),
					baseCT.focusRingAttr(),
					s.Dynamic(func() s.Attr {
						if hasFileLink.Get() {
							return s.NoShrink(true)
						}
						return s.Of(s.MinWidth(0), s.Shrink(1), s.Overflow(s.Clip))
					}),
				).OnClick(toggleOpen).Children(func() {
					renderLeadContent(true)
				})
				renderFileLinkSlot()
				renderDiffCountsSlot()
				renderThenRunInlineSlot(toggleOpen)
				tail := ui.Row().Style(
					s.Grow(1),
					s.NoShrink(true),
					s.MinHeight(24),
					s.Align(s.Center),
					s.Gap(6),
					s.Cursor(s.CursorPointer),
				)
				tail.OnClick(toggleOpen)
				tail.Children(func() {
					ui.Spacer()
					renderMetaSlot()
					renderRotatingChevron(open, baseCT.HintInk)
				})
			})
			co.Panel(func(panel ui.Element) {
				panelAttrs := []s.Attr{
					s.Width(s.Fill),
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						return s.Padding(4, 0, 4, stepRowTextIndent(ct))
					}),
					s.Gap(6),
				}
				if skipInitialEnter {
					skipInitialEnter = false
				} else {
					panelAttrs = append(panelAttrs, kit.CollapseMotion())
				}
				panel.Style(panelAttrs...)
				renderDrawerBody()
			})
		}, func() {
			ui.Show(hasBlock, func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.MinWidth(0),
					s.MinHeight(26),
					s.Align(s.Center),
					s.Gap(stepRowIconGap),
					s.Padding(2, 0),
					s.Overflow(s.Clip),
				).Children(func() {
					renderLeadContent(true)
					renderFileLinkSlot()
					renderDiffCountsSlot()
					renderThenRunInlineSlot(nil)
					ui.Spacer()
					renderMetaSlot()
				})
			})
		})

		ui.Dynamic(func() {
			imgPath := viewedImage.Get()
			if imgPath == "" {
				return
			}
			ct := resolveChatTokens(t, state.FontScale.Get())
			renderViewedImageThumb(ct, state, imgPath)
		})
	})
}

func renderViewedImageThumb(ct chatTokens, state *SessionState, imgPath string) {
	title := baseName(imgPath)
	bmpSig := ui.NewSignal[*ui.Bitmap](nil)
	c := ui.Current()
	alive := true
	ui.OnCleanup(func() { alive = false })

	if c != nil && !strings.Contains(imgPath, "://") {
		p := imgPath
		go func() {
			info, statErr := os.Stat(p)
			if statErr != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxLightboxOriginalBytes {
				return
			}
			raw, err := os.ReadFile(p)
			if err != nil || len(raw) == 0 {
				return
			}
			bmp, decErr := ui.DecodeBitmapScaled(raw, AttachmentThumbMaxSidePX)
			if decErr != nil || bmp == nil {
				return
			}
			bmp.ReleasePixels()
			c.Post(func() {
				if alive {
					bmpSig.Set(bmp)
				}
			})
		}()
	}

	ui.Row().Style(s.Padding(4, 0, 4, stepRowTextIndent(ct))).Children(func() {
		thumb := ui.Column().Role(ui.RoleButton).Label("Preview "+title).Tooltip(imgPath).Focusable().Style(
			s.Size(80),
			s.Radius(ChatRadiusMD),
			s.Background(ct.SubtleFill),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineSubtle),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(4),
			s.Overflow(s.Clip),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(ct.HoverBG)),
			ct.focusRingAttr(),
		)
		thumb.OnClick(func() {
			var src ui.ImageSource
			var natW, natH float32
			if bmp := bmpSig.Peek(); bmp != nil {
				src = bmp
				w, h := bmp.Size()
				natW, natH = float32(w), float32(h)
			}
			state.OpenLightbox(&LightboxImage{
				Title:    title,
				Path:     imgPath,
				Source:   src,
				NaturalW: natW,
				NaturalH: natH,
				fullRes:  false,
			})
		})
		thumb.Children(func() {
			ui.Show(func() bool { return bmpSig.Get() != nil }, func() {
				ui.Image(func() ui.ImageSource { return bmpSig.Get() }).Fit(ui.Cover).Style(s.Size(80))
			}, func() {
				ui.Column().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(4), s.Padding(6)).Children(func() {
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
		})
	})
}

func renderReactiveToolOutputDrawer(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	openKey string,
	runKey string,
	blkID string,
	blkMemo *ui.Memo[*ToolBlock],
	onCollapse func(),
) {
	baseCT := resolveChatTokens(t, state.FontScale.Peek())
	showFull := state.DisclosureOpenSignal(openKey+":full", false)
	loadingFull := ui.NewSignal(false)
	loadFailed := ui.NewSignal(false)
	alive := true
	ui.OnCleanup(func() { alive = false })
	drawerScroll := state.toolScrollState(openKey)

	thenRunMemo := ui.NewMemo(func() thenRunView {
		blk := blkMemo.Get()
		if blk == nil {
			return thenRunView{}
		}
		return parseThenRunBlock(*blk)
	})
	hasThenRun := ui.NewMemo(func() bool {
		return thenRunMemo.Get().active
	})
	cmdMemo := ui.NewMemo(func() string {
		blk := blkMemo.Get()
		if blk == nil {
			return ""
		}
		return blk.Command
	})
	hasCmd := ui.NewMemo(func() bool {
		return !hasThenRun.Get() && strings.TrimSpace(cmdMemo.Get()) != ""
	})
	argsMemo := ui.NewMemo(func() string {
		blk := blkMemo.Get()
		if blk == nil {
			return ""
		}
		return strings.TrimSpace(blk.ArgsJSON)
	})
	hasArgs := ui.NewMemo(func() bool {
		return !hasThenRun.Get() && argsMemo.Get() != ""
	})
	outMemo := ui.NewMemo(func() string {
		if tr := thenRunMemo.Get(); tr.active {
			return tr.cmdOutput
		}
		blk := blkMemo.Get()
		if blk == nil {
			return ""
		}
		return blk.Output
	})
	hasOut := ui.NewMemo(func() bool {
		return outMemo.Get() != ""
	})
	isErrorMemo := ui.NewMemo(func() bool {
		blk := blkMemo.Get()
		return blk != nil && blk.Status == ToolStatusFailed
	})

	type outputDisplaySpec struct {
		shown     string
		truncated bool
	}
	makeDisplayMemo := func(src *ui.Memo[string]) *ui.Memo[outputDisplaySpec] {
		return ui.NewMemo(func() outputDisplaySpec {
			raw := src.Get()
			preview, truncated := truncateRunes(raw, ToolOutputMaxPreviewRunes)
			if !truncated || showFull.Get() {
				return outputDisplaySpec{shown: raw, truncated: false}
			}
			return outputDisplaySpec{shown: preview, truncated: true}
		})
	}
	argsDisplay := makeDisplayMemo(argsMemo)
	outDisplay := makeDisplayMemo(outMemo)
	var (
		cachedCmdKey   string
		cachedCmdSpans []ui.Span
		argsCache      toolOutputHighlightCache
		outCache       toolOutputHighlightCache
	)
	cmdSpansMemo := ui.NewMemoFunc(func() []ui.Span {
		ct := resolveChatTokens(t, state.FontScale.Get())
		cmd := cmdMemo.Get()
		findQ := activeFindQuery(state)
		key := fmt.Sprintf("%d\x00%t\x00%s\x00%s", ct.FontScale, ct.IsLight, findQ, cmd)
		if cachedCmdSpans != nil && key == cachedCmdKey {
			return cachedCmdSpans
		}
		spans := highlightShellCommandSpans(ct, cmd, true)
		if findQ != "" {
			spans = applyFindHighlightToSpans(spans, findQ, ct.FindMatchBG)
		}
		cachedCmdKey = key
		cachedCmdSpans = spans
		return spans
	}, sameSpanSlicePtr)
	makeHighlightedSpansMemo := func(
		dispMemo *ui.Memo[outputDisplaySpec],
		cache *toolOutputHighlightCache,
		isErr func() bool,
	) *ui.Memo[[]ui.Span] {
		return ui.NewMemoFunc(func() []ui.Span {
			ct := resolveChatTokens(t, state.FontScale.Get())
			spans := cache.build(ct, dispMemo.Get().shown, isErr())
			if findQ := activeFindQuery(state); findQ != "" {
				return applyFindHighlightToSpans(spans, findQ, ct.FindMatchBG)
			}
			return spans
		}, sameSpanSlicePtr)
	}
	argsSpansMemo := makeHighlightedSpansMemo(argsDisplay, &argsCache, func() bool { return false })
	outSpansMemo := makeHighlightedSpansMemo(outDisplay, &outCache, isErrorMemo.Get)
	outputTruncatedMemo := ui.NewMemo(func() bool {
		blk := blkMemo.Get()
		return blk != nil && blk.OutputTruncated
	})
	showRemoteLoadBtn := ui.NewMemo(func() bool {
		return outputTruncatedMemo.Get() && !loadFailed.Get()
	})
	showRemoteFailedHint := ui.NewMemo(func() bool {
		return outputTruncatedMemo.Get() && loadFailed.Get()
	})
	showMoreBtn := ui.NewMemo(func() bool {
		return !outputTruncatedMemo.Get() && (outDisplay.Get().truncated || argsDisplay.Get().truncated)
	})
	showArgsOutDivider := ui.NewMemo(func() bool {
		return hasArgs.Get() && hasOut.Get()
	})

	ui.Column().Style(
		s.Width(s.Fill),
		s.Dynamic(func() s.Attr {
			if maxH := stateExpandLimits(state).ToolOutput; maxH > 0 {
				return s.MaxHeight(maxH)
			}
			return s.Of()
		}),
		s.Radius(ChatRadiusMD),
		s.Background(baseCT.CodeBG),
		s.BorderWidth(baseCT.BorderWidth),
		s.Dynamic(func() s.Attr {
			if isErrorMemo.Get() {
				return s.BorderColor(baseCT.ErrorInk.Alpha(0.32))
			}
			return s.BorderColor(baseCT.HairlineSubtle)
		}),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Column().TrackScroll(drawerScroll).Style(
			s.Width(s.Fill),
			s.Dynamic(func() s.Attr {
				if stateExpandLimits(state).ToolOutput > 0 {
					return s.Of(s.Shrink(1), s.MinHeight(0), s.Overflow(s.Scroll))
				}
				return s.Of()
			}),
			s.Padding(8, 10),
			s.Gap(6),
		).Children(func() {
			ui.Show(hasThenRun, func() {
				ui.Dynamic(func() {
					tr := thenRunMemo.Get()
					if !tr.active {
						return
					}
					ct := resolveChatTokens(t, state.FontScale.Get())
					if tr.mutationOut != "" {
						ui.Text(tr.mutationOut).Style(
							s.Width(s.Fill),
							ct.monoStyle(ct.CaptionSize),
							s.TextColor(ct.HintInk),
						)
						ui.Box().Style(s.Width(s.Fill), s.Height(ct.BorderWidth), s.Background(ct.HairlineSubtle))
					}
					if tr.command != "" {
						tag, tagErr := thenRunStatusTag(t, tr.status)
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(6), s.MinWidth(0)).Children(func() {
							icCol := ct.MutedInk
							if tagErr {
								icCol = ct.ErrorInk
							}
							ui.Box().Style(s.TextColor(icCol), s.Padding(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
								icons.Render(icons.Terminal, 12)
							})
							cmdSpans := highlightShellCommandSpans(ct, tr.command, true)
							if findQ := activeFindQuery(state); findQ != "" {
								cmdSpans = applyFindHighlightToSpans(cmdSpans, findQ, ct.FindMatchBG)
							}
							ui.Spans(cmdSpans).Style(
								s.Grow(1),
								s.MinWidth(0),
								ct.monoStyle(ct.CodeSize),
								s.TextColor(ct.StrongInk),
							)
							if tag != "" {
								tagBG := ct.SubtleFill
								tagFG := ct.MutedInk
								if tagErr {
									tagBG = ct.ErrorTint
									tagFG = ct.ErrorInk
								}
								ui.Box().Style(
									s.Radius(ChatRadiusXS),
									s.Background(tagBG),
									s.Padding(1, 6),
									s.NoShrink(true),
								).Children(func() {
									ui.Text(tag).Style(
										ct.tabularSansStyle(ct.CaptionSize, s.Medium),
										s.TextColor(tagFG),
										s.NoWrap(true),
									)
								})
							}
						})
					}
					if tr.metaLines != "" {
						metaInk := ct.HintInk
						if tr.status == "failed" || tr.status == "timed_out" {
							metaInk = ct.ErrorInk
						}
						ui.Text(tr.metaLines).Style(
							s.Width(s.Fill),
							ct.monoStyle(ct.CaptionSize),
							s.TextColor(metaInk),
						)
					}
				})
			})
			ui.Show(hasCmd, func() {
				ui.Spans(cmdSpansMemo).Style(
					s.Width(s.Fill),
					s.TextColor(baseCT.StrongInk),
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						return ct.monoStyle(ct.CodeSize)
					}),
				)
			})
			renderDrawerLabel := func(label string) {
				ui.Text(label).Style(
					s.TextColor(baseCT.HintInk),
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						return ct.sansStyle(ct.CaptionSize, s.Medium)
					}),
				)
			}
			ui.Show(hasArgs, func() {
				renderDrawerLabel(t.T(i18n.KeyChatToolArguments))
				ui.Spans(argsSpansMemo).Style(
					s.Width(s.Fill),
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						return s.Of(ct.monoStyle(ct.CodeSize), s.TextColor(ct.BodyInk))
					}),
				)
			})
			ui.Show(showArgsOutDivider, func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(baseCT.BorderWidth), s.Background(baseCT.HairlineSubtle))
				renderDrawerLabel(t.T(i18n.KeyChatToolOutput))
			})
			ui.Show(hasOut, func() {
				ui.Spans(outSpansMemo).Style(
					s.Width(s.Fill),
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						outInk := ct.MutedInk
						if isErrorMemo.Get() {
							outInk = ct.ErrorInk
						}
						return s.Of(ct.monoStyle(ct.CodeSize), s.TextColor(outInk))
					}),
				)
			})
		})
		ui.Row().Style(
			s.Width(s.Fill),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(3, 8),
			s.BorderWidth(baseCT.BorderWidth, 0, 0, 0),
			s.BorderColor(baseCT.HairlineSubtle),
		).Children(func() {
			ui.Show(showMoreBtn, func() {
				ui.Dynamic(func() {
					ct := resolveChatTokens(t, state.FontScale.Get())
					renderGhostTextButton(ct, ct.Tokens.T(i18n.KeyChatShowFullOutput), "Show full output", func() {
						state.HoldPlace()
						state.pauseReasoningAutoFollow(runKey, true)
						showFull.Set(true)
					}, s.AlignSelf(s.Start))
				})
			})
			ui.Show(showRemoteLoadBtn, func() {
				ui.Dynamic(func() {
					ct := resolveChatTokens(t, state.FontScale.Get())
					if loadingFull.Get() {
						ui.Text(ct.Tokens.T(i18n.KeyChatLoadingFullOutput)).Style(
							ct.sansStyle(ct.CaptionSize, s.Regular),
							s.TextColor(ct.HintInk),
							s.AlignSelf(s.Start),
						)
						return
					}
					renderGhostTextButton(ct, ct.Tokens.T(i18n.KeyChatLoadFullOutput), "Load full output", func() {
						if loadingFull.Peek() {
							return
						}
						blk := blkMemo.Peek()
						if blk == nil || blk.ID == "" {
							return
						}
						state.HoldPlace()
						state.pauseReasoningAutoFollow(runKey, true)
						showFull.Set(true)
						if actions == nil {
							loadFailed.Set(true)
							return
						}
						loadingFull.Set(true)
						loadFailed.Set(false)
						itemID := blk.ID
						actions.LoadFullToolOutput(itemID, func(fullOutput string, err error) {
							if !alive {
								return
							}
							loadingFull.Set(false)
							if err != nil || fullOutput == "" {
								loadFailed.Set(true)
								return
							}
							state.HoldPlace()
							state.pauseReasoningAutoFollow(runKey, true)
							if !replaceRowToolOutput(row, itemID, fullOutput) {
								state.ReplaceToolOutput(itemID, fullOutput)
							}
						})
					}, s.AlignSelf(s.Start))
				})
			})
			ui.Show(showRemoteFailedHint, func() {
				ui.Dynamic(func() {
					ct := resolveChatTokens(t, state.FontScale.Get())
					ui.Text(ct.Tokens.T(i18n.KeyChatFullOutputUnavailable)).Style(
						ct.sansStyle(ct.CaptionSize, s.Regular),
						s.TextColor(ct.HintInk),
						s.AlignSelf(s.Start),
					)
				})
			})
			ui.Spacer()
			if onCollapse != nil {
				ui.Dynamic(func() {
					ct := resolveChatTokens(t, state.FontScale.Get())
					btn := ui.Row().Role(ui.RoleButton).Label("Collapse output "+blkID).Focusable().KeepFocus().Style(
						s.Height(22),
						s.Align(s.Center),
						s.Gap(4),
						s.Padding(0, 6),
						s.Radius(ChatRadiusSM),
						s.Background(s.Transparent),
						s.TextColor(ct.MutedInk),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
						s.Pressed(s.Scale(0.97)),
						kit.ButtonPressMotion(),
						ct.focusRingAttr(),
					)
					btn.OnClick(onCollapse)
					btn.Children(func() {
						icons.Render(icons.ChevronUp, 12)
						ui.Text(ct.Tokens.T(i18n.KeyChatToolCollapseOutput)).Style(
							ct.sansStyle(ct.CaptionSize, s.Medium),
							s.NoWrap(true),
						)
					})
				})
			}
		})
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
	baseCT := resolveChatTokens(t, state.FontScale.Peek())
	rollupOpen := state.DisclosureOpenSignal(row.ID+":diff-rollup", true)
	showAllFiles := state.DisclosureOpenSignal(row.ID+":diff-all", false)

	filesMemo := ui.NewMemoFunc(func() []DiffFileSummary {
		if row.turnSummaryRev != nil {
			_ = row.turnSummaryRev.Get()
		}
		if row.TurnSummary == nil {
			return nil
		}
		return row.TurnSummary.Files
	}, slices.Equal)
	singleFile := ui.NewMemo(func() bool {
		return len(filesMemo.Get()) == 1
	})
	totalsMemo := ui.NewMemo(func() [3]int {
		if row.turnSummaryRev != nil {
			_ = row.turnSummaryRev.Get()
		}
		if row.TurnSummary == nil {
			return [3]int{}
		}
		return [3]int{len(row.TurnSummary.Files), row.TurnSummary.TotalAdditions, row.TurnSummary.TotalDeletions}
	})
	visiblePaths := ui.NewMemoFunc(func() []string {
		files := filesMemo.Get()
		limit := len(files)
		if limit > turnDiffRollupVisibleCap && !showAllFiles.Get() {
			limit = turnDiffRollupVisibleCap
		}
		if limit == 0 {
			return nil
		}
		if limit == 1 {
			return []string{files[0].Path}
		}
		paths := make([]string, 0, limit)
		seen := make(map[string]bool, limit)
		for i := range limit {
			p := files[i].Path
			if seen[p] {
				continue
			}
			seen[p] = true
			paths = append(paths, p)
		}
		return paths
	}, slices.Equal)
	moreCount := ui.NewMemo(func() int {
		files := filesMemo.Get()
		if showAllFiles.Get() || len(files) <= turnDiffRollupVisibleCap {
			return 0
		}
		return len(files) - turnDiffRollupVisibleCap
	})

	frame := ui.Column().Role(ui.RoleGroup).Label("Turn diff rollup").Style(
		s.Width(s.Fill),
		s.Radius(ChatRadiusMD),
		s.Background(s.Transparent),
		s.BorderWidth(baseCT.BorderWidth),
		s.BorderColor(baseCT.HairlineSubtle),
		s.Overflow(s.Clip),
	)
	frame.Children(func() {
		ui.Show(func() bool { return !singleFile.Get() }, func() {
			hdr := ui.Row().Role(ui.RoleButton).Label("Toggle changed files").Focusable().Style(
				s.Width(s.Fill),
				s.MinHeight(30),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(4, 10),
				s.Background(s.Transparent),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(baseCT.HoverBG)),
				baseCT.focusRingAttr(),
				s.Dynamic(func() s.Attr {
					if rollupOpen.Get() {
						return s.Of(s.BorderWidth(0, 0, baseCT.BorderWidth, 0), s.BorderColor(baseCT.HairlineSubtle))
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
				ui.Box().Style(s.TextColor(baseCT.MutedInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.GitDiff, 14)
				})
				ui.Text(func() string {
					cnt := totalsMemo.Get()[0]
					return t.Plural(cnt, i18n.KeyChatFilesChangedSingular, i18n.KeyChatFilesChangedPlural)
				}).Style(
					s.Dynamic(func() s.Attr {
						ct := resolveChatTokens(t, state.FontScale.Get())
						return ct.sansStyle(ct.UISize, s.Medium)
					}),
					s.TextColor(baseCT.BodyInk),
					s.NoWrap(true),
				)
				ui.Spacer()
				ui.Dynamic(func() {
					tot := totalsMemo.Get()
					ct := resolveChatTokens(t, state.FontScale.Get())
					renderChatDiffCounts(ct, tot[1], tot[2])
				})
				renderRotatingChevron(rollupOpen, baseCT.HintInk)
			})
		})

		ui.Show(func() bool { return singleFile.Get() || rollupOpen.Get() }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(0)).Children(func() {
				ui.For(visiblePaths, func(p string) string { return p }, func(path string) {
					fileMemo := ui.NewMemoFunc(func() *DiffFileSummary {
						files := filesMemo.Get()
						for i := range files {
							if files[i].Path == path {
								f := files[i]
								return &f
							}
						}
						return nil
					}, diffFileSummaryPtrEqual)
					hasFollowing := func() bool {
						paths := visiblePaths.Get()
						if len(paths) > 0 && paths[len(paths)-1] != path {
							return true
						}
						return moreCount.Get() > 0
					}
					renderTurnDiffFileRow(t, state, actions, row, path, fileMemo, singleFile, hasFollowing)
				})
				ui.Show(func() bool { return moreCount.Get() > 0 }, func() {
					ui.Dynamic(func() {
						more := moreCount.Get()
						if more <= 0 {
							return
						}
						ct := resolveChatTokens(t, state.FontScale.Get())
						moreLabel := t.Tf(i18n.KeyCommonShowDMore, more)
						ui.Row().Style(s.Width(s.Fill), s.Padding(2, 6)).Children(func() {
							renderGhostTextButton(ct, moreLabel, fmt.Sprintf("Show %d more", more), func() {
								state.HoldPlace()
								showAllFiles.Set(true)
							}, s.AlignSelf(s.Start))
						})
					})
				})
			})
		})
	})
}

func normalizeChatFilePath(raw string) string {
	return preview.NormalizeFilePath(raw)
}

func isGeminiArtifactPath(raw string) bool {
	p := normalizeChatFilePath(raw)
	for i := 0; i < len(p); {
		for i < len(p) && (p[i] == '/' || p[i] == '\\') {
			i++
		}
		start := i
		for i < len(p) && p[i] != '/' && p[i] != '\\' {
			i++
		}
		if i-start == 7 && strings.EqualFold(p[start:i], ".gemini") {
			return true
		}
	}
	return false
}

func renderTurnDiffFileRow(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	path string,
	fileMemo *ui.Memo[*DiffFileSummary],
	singleFile *ui.Memo[bool],
	hasFollowing func() bool,
) {
	baseCT := resolveChatTokens(t, state.FontScale.Peek())
	displayPath := normalizeChatFilePath(path)
	geminiDoc := isGeminiArtifactPath(displayPath)
	dir, name := splitDirAndBase(displayPath)
	if name == "" {
		name = displayPath
	}
	diffKey := displayPath
	if row != nil && row.ID != "" {
		diffKey = row.ID + ":diff:" + displayPath
	}
	initDiffOpen := false
	if !geminiDoc && singleFile != nil && singleFile.Peek() && row != nil && row.DiffOpen != nil {
		initDiffOpen = row.DiffOpen.Peek()
	}
	fileOpen := state.DisclosureOpenSignal(diffKey, initDiffOpen)
	rowHover := ui.NewSignal(false)
	copiedDiff, triggerCopyDiff := newCopyConfirm(ui.Current())

	patchMemo := ui.NewMemo(func() string {
		f := fileMemo.Get()
		if f == nil {
			return ""
		}
		return f.Patch
	})
	canShowDiff := ui.NewMemo(func() bool {
		return !geminiDoc && patchMemo.Get() != ""
	})
	countsMemo := ui.NewMemo(func() [2]int {
		f := fileMemo.Get()
		if f == nil {
			return [2]int{}
		}
		return [2]int{f.Additions, f.Deletions}
	})

	renderFileLead := func() {
		ui.Box().Style(s.TextColor(baseCT.MutedInk), s.NoShrink(true)).Children(func() {
			icons.RenderFileIcon(displayPath, 15)
		})
		ui.Text(name).Style(
			s.Dynamic(func() s.Attr {
				ct := resolveChatTokens(t, state.FontScale.Get())
				return ct.sansStyle(ct.UISize, s.Regular)
			}),
			s.TextColor(baseCT.BodyInk),
			s.SingleLine(true),
			s.MinWidth(0),
			s.Shrink(1),
			s.Overflow(s.Clip),
		)
		if dir != "" {
			ui.Text(dir).Style(
				s.Dynamic(func() s.Attr {
					ct := resolveChatTokens(t, state.FontScale.Get())
					return ct.sansStyle(ct.UISize, s.Regular)
				}),
				s.TextColor(baseCT.MutedInk),
				s.Margin(0, 0, 0, 2),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
				s.Overflow(s.Clip),
			)
		}
	}

	renderFileHoverActions := func() {
		if geminiDoc {
			if actions != nil && displayPath != "" {
				renderHoverIconButton(baseCT, hoverIconButtonSpec{
					Icon: icons.ExternalLink, IconSize: 12, BoxSize: 22, Radius: ChatRadiusSM,
					HoverBG: baseCT.ActiveBG, Label: "Open externally " + displayPath,
					Tooltip: t.T(i18n.KeyFilesOpenWithDefaultApp),
					OnClick: func() { actions.OpenFileExternal(displayPath) },
				})
			}
			return
		}
		ui.Show(func() bool { return rowHover.Get() || copiedDiff.Get() }, func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
				if actions != nil && displayPath != "" {
					renderHoverIconButton(baseCT, hoverIconButtonSpec{
						Icon: icons.ExternalLink, IconSize: 12, BoxSize: 22, Radius: ChatRadiusSM,
						HoverBG: baseCT.ActiveBG, Label: "Open " + displayPath, Tooltip: t.T(i18n.KeyCommonOpenFile),
						OnClick: func() { actions.OpenFile(displayPath, 1) },
					})
				}
				ui.Show(canShowDiff, func() {
					renderCopyIconButton(baseCT, "Copy diff "+displayPath, t.T(i18n.KeyChatCopyDiff), copiedDiff, func() {
						triggerCopyDiff(patchMemo.Peek())
					}, nil)
					renderHoverIconButton(baseCT, hoverIconButtonSpec{
						Icon: icons.Reply, IconSize: 12, BoxSize: 22, Radius: ChatRadiusSM,
						HoverBG: baseCT.ActiveBG, Label: "Quote diff " + displayPath, Tooltip: t.T(i18n.KeyChatQuoteDiff),
						OnClick: func() {
							state.SetSelectionQuote(&SelectionQuote{
								ID:         "quote-" + displayPath,
								SourcePath: displayPath,
								LineStart:  1,
								Text:       firstSnippetLines(patchMemo.Peek(), 6),
							})
						},
					})
				})
			})
		})
	}

	renderFileTail := func(showChevron bool) {
		ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
			ui.Dynamic(func() {
				dc := countsMemo.Get()
				ct := resolveChatTokens(t, state.FontScale.Get())
				renderChatDiffCounts(ct, dc[0], dc[1])
			})
			if showChevron {
				renderRotatingChevron(fileOpen, baseCT.HintInk)
			}
		})
	}

	toggleFile := func() {
		state.HoldPlace()
		next := !fileOpen.Peek()
		state.SetDisclosureOpenManual(diffKey, next)
		if singleFile != nil && singleFile.Peek() && row != nil && row.DiffOpen != nil {
			row.DiffOpen.Set(next)
		}
	}

	ui.Show(canShowDiff, func() {
		var co *ui.CollapsibleParts
		hdr := ui.Row().Style(
			s.Width(s.Fill),
			s.MinWidth(0),
			s.MinHeight(24),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(3, 10),
			s.Overflow(s.Clip),
			s.Hover(s.Background(baseCT.HoverBG)),
		)
		hdr.OnHover(func(in bool) { rowHover.Set(in) })
		hdr.Children(func() {
			co = ui.CollapsibleBase(fileOpen)
			co.Trigger.Label("Diff "+displayPath).Style(
				s.Grow(1),
				s.MinWidth(0),
				s.MinHeight(22),
				s.Align(s.Center),
				s.Gap(6),
				s.Background(s.Transparent),
				s.Cursor(s.CursorPointer),
				s.Overflow(s.Clip),
				baseCT.focusRingAttr(),
			).OnClick(toggleFile).Children(func() {
				renderFileLead()
				ui.Spacer()
			})
			renderFileHoverActions()
			tailBox := ui.Row().Style(s.Align(s.Center), s.Cursor(s.CursorPointer), s.NoShrink(true))
			tailBox.OnClick(toggleFile)
			tailBox.Children(func() { renderFileTail(true) })
		})
		co.Panel(func(panel ui.Element) {
			panel.Style(s.Width(s.Fill), s.Padding(0), kit.CollapseMotion())
			renderReactiveInlineDiffCard(t, state, diffKey, func() string { return displayPath }, patchMemo.Get, true, hasFollowing)
		})
	}, func() {
		r := ui.Row().Style(
			s.Width(s.Fill),
			s.MinWidth(0),
			s.MinHeight(24),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(3, 10),
			s.Overflow(s.Clip),
			s.Hover(s.Background(baseCT.HoverBG)),
		)
		r.OnHover(func(in bool) { rowHover.Set(in) })
		r.Children(func() {
			if geminiDoc && actions != nil && displayPath != "" {
				lead := ui.Row().Role(ui.RoleButton).Label("File "+displayPath).
					Tooltip(t.T(i18n.KeyFilesOpenWithDefaultApp)).Focusable().Style(
					s.Grow(1),
					s.MinWidth(0),
					s.MinHeight(22),
					s.Align(s.Center),
					s.Gap(6),
					s.Background(s.Transparent),
					s.Cursor(s.CursorPointer),
					s.Overflow(s.Clip),
					baseCT.focusRingAttr(),
				)
				lead.OnClick(func() { actions.OpenFileExternal(displayPath) })
				lead.Children(func() {
					renderFileLead()
					ui.Spacer()
				})
			} else {
				renderFileLead()
				ui.Spacer()
			}
			renderFileTail(false)
			renderFileHoverActions()
		})
	})
}

func renderReactiveInlineDiffCard(
	t kit.Tokens,
	state *SessionState,
	scrollKey string,
	pathFn func() string,
	patchFn func() string,
	flush bool,
	hasFollowing func() bool,
) {
	baseCT := resolveChatTokens(t, state.FontScale.Peek())
	diffScroll := state.toolScrollState(scrollKey)
	boxAttrs := []s.Attr{
		s.Width(s.Fill),
		s.Dynamic(func() s.Attr {
			maxH := stateExpandLimits(state).InlineDiff
			if maxH <= 0 {
				maxH = InlineDiffLargeMaxHeightPX
			}
			return boundedScrollHeightAttr(maxH)
		}),
		s.Background(baseCT.CodeBG),
		s.BorderColor(baseCT.HairlineSubtle),
	}
	if flush {
		boxAttrs = append(boxAttrs, s.Dynamic(func() s.Attr {
			bottomW := float32(0)
			if hasFollowing != nil && hasFollowing() {
				bottomW = baseCT.BorderWidth
			}
			return s.BorderWidth(baseCT.BorderWidth, 0, bottomW, 0)
		}))
	} else {
		boxAttrs = append(boxAttrs, s.Radius(ChatRadiusMD), s.BorderWidth(baseCT.BorderWidth))
	}
	box := ui.Box().TrackScroll(diffScroll).Label(func() string {
		return "Inline diff " + pathFn()
	}).Style(boxAttrs...)
	var (
		cachedPath  string
		cachedPatch string
		cachedFP    editor.FilePatch
		cachedOK    bool
	)
	box.Children(func() {
		ui.Dynamic(func() {
			patch := patchFn()
			path := pathFn()
			ct := resolveChatTokens(t, state.FontScale.Get())
			if path != cachedPath || patch != cachedPatch {
				cachedPath, cachedPatch = path, patch
				cachedFP, cachedOK = declarative.ParseUnifiedPatchForDisplay(path, patch)
			}
			var ds *editor.DiffState
			if cachedOK {
				ds = buildInlineDiffStateFromPatch(t, ct, cachedFP)
			}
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
	})
}

func buildInlineDiffState(t kit.Tokens, ct chatTokens, path, patch string) *editor.DiffState {
	fp, ok := declarative.ParseUnifiedPatchForDisplay(path, patch)
	if !ok {
		return nil
	}
	return buildInlineDiffStateFromPatch(t, ct, fp)
}

func buildInlineDiffStateFromPatch(t kit.Tokens, ct chatTokens, fp editor.FilePatch) *editor.DiffState {
	et := declarative.BuildDiffEditorTheme(t)
	dp := ct.diffPalette()
	et.Background = ct.CodeBG
	et.Text = ct.BodyInk
	et.LineNumber = ct.HintInk
	et.Added = kit.Color(dp.AddedLine.Solid())
	et.Deleted = kit.Color(dp.RemovedLine.Solid())

	ds := declarative.NewUnifiedDiffState(t, et, ct.MonoFontFamily, ct.CodeSize, editor.DiffInlineWordAlt)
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

func renderFailureMessageCard(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	row *MessageRow,
	marginAttr s.Attr,
) {
	c := ui.Current()
	detailsOpen := ui.NewSignal(false)
	copied, triggerCopy := newCopyConfirm(c)
	canSwitch := chatActionAvailable(actions, func(cb *CallbackActions) bool {
		return cb.OnSetModel != nil || cb.OnRefreshModels != nil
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
			marginAttr,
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
					if canSwitch {
						messageIconAction(ct, icons.Swap, t.T(i18n.KeyChatSwitchCliModel), "Switch model from error "+row.ID, func() {
							openModelPicker(state, actions)
						}, nil)
					}
					renderCopyIconButton(ct, "Copy error "+row.ID, t.T(i18n.KeyChatCopyError), copied, func() {
						triggerCopy(row.Text.Peek())
					}, nil)
				})
			})

			if diag != "" {
				detLabel := t.T(i18n.KeyChatDetails)
				renderDetailsDisclosure(ct, detailsOpen, detLabel, detLabel, diag, func() float32 {
					return stateExpandLimits(state).DetailsDisclosure
				})
			}
		})
	})
}

func noticeDividerMeta(t kit.Tokens, kind string) (iconName, fallbackText string, shortRules bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "compaction":
		return icons.CollapseAll, t.T(i18n.KeyChatContextCompacted), true
	case "forked":
		return icons.GitFork, t.T(i18n.KeyChatForkedConversation), false
	case "switched":
		return icons.Swap, t.T(i18n.KeyChatModelSwitched), false
	case "cleared":
		return icons.Trash, t.T(i18n.KeyChatContextCleared), false
	case "account_switch":
		return icons.Refresh, t.T(i18n.KeyChatSwitchingAccount), false
	default:
		return icons.Info, t.T(i18n.KeyChatNotice), false
	}
}

func renderNoticeDividerRow(t kit.Tokens, state *SessionState, row *MessageRow, marginAttr s.Attr) {
	iconName, fallbackText, shortRules := noticeDividerMeta(t, row.NoticeKind)
	isForked := strings.EqualFold(row.NoticeKind, "forked")
	detailOpen := ui.NewSignal(false)

	ui.Dynamic(func() {
		ct := resolveChatTokens(t, state.FontScale.Get())
		text := strings.TrimSpace(row.Text.Get())
		if text == "" {
			text = fallbackText
		}
		meta := strings.TrimSpace(row.NoticeMeta)
		detail := strings.TrimSpace(row.NoticeDetail)

		ruleAttrs := []s.Attr{s.Height(1), s.Background(ct.HairlineSubtle)}
		if shortRules {
			ruleAttrs = append(ruleAttrs, s.Width(28))
		} else {
			ruleAttrs = append(ruleAttrs, s.Grow(1))
		}

		renderCenterContent := func(withArrow bool) {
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
			if withArrow {
				ui.Box().Style(s.TextColor(ct.HintInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.ArrowUpRight, 11)
				})
			}
		}

		ui.Column().Role(ui.RoleStatus).Label("Notice "+row.ID).Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(4),
			marginAttr,
		).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(10),
				s.Padding(4, 0),
			).Children(func() {
				ui.Box().Style(ruleAttrs...)
				if isForked && row.OnNoticeClick != nil {
					pill := ui.Row().Role(ui.RoleButton).Label(text).Focusable().Style(
						s.Align(s.Center),
						s.Gap(6),
						s.Padding(3, 10),
						s.Radius(ChatRadiusSM),
						s.BorderWidth(ct.BorderWidth),
						s.BorderColor(ct.HairlineSubtle),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.HoverBG)),
						ct.focusRingAttr(),
					)
					pill.OnClick(row.OnNoticeClick)
					pill.Children(func() { renderCenterContent(true) })
				} else if detail != "" {
					btn := ui.Row().Role(ui.RoleButton).Label(text).Focusable().Style(
						s.Align(s.Center),
						s.Gap(6),
						s.Padding(2, 6),
						s.Radius(ChatRadiusSM),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(ct.HoverBG)),
						ct.focusRingAttr(),
					)
					btn.OnClick(func() { detailOpen.Set(!detailOpen.Peek()) })
					btn.Children(func() {
						renderCenterContent(false)
						renderRotatingChevron(detailOpen, ct.HintInk)
					})
				} else {
					ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
						renderCenterContent(false)
					})
				}
				ui.Box().Style(ruleAttrs...)
			})
			if detail != "" {
				ui.Show(detailOpen, func() {
					ui.Box().Style(
						s.Width(s.Fill),
						s.Radius(ChatRadiusMD),
						s.Background(ct.CodeBG),
						s.BorderWidth(ct.BorderWidth),
						s.BorderColor(ct.HairlineSubtle),
						s.Padding(8, 10),
					).Children(func() {
						ui.Text(detail).Style(
							ct.sansStyle(ct.CaptionSize, s.Regular),
							s.TextColor(ct.MutedInk),
							s.Width(s.Fill),
						)
					})
				})
			}
		})
	})
}

func renderMessageRowActions(
	t kit.Tokens,
	state *SessionState,
	row *MessageRow,
	actions ChatActions,
	latestCompletedID *ui.Memo[string],
	hovered *ui.Signal[bool],
	actionFocus *ui.Signal[int],
	assistantFlush bool,
	inSheet bool,
) {
	copied, triggerCopy := newCopyConfirm(ui.Current())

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

	isVisible := ui.NewMemo(func() bool {
		alwaysShow := assistantFlush && latestCompletedID != nil && latestCompletedID.Get() == row.ID
		isHovered := hovered != nil && hovered.Get()
		isFocused := actionFocus != nil && actionFocus.Get() > 0
		return alwaysShow || isHovered || isFocused || copied.Get()
	})

	ui.Dynamic(func() {
		ct := resolveChatTokens(t, state.FontScale.Get())
		attrs := []s.Attr{
			s.Align(s.Center),
			s.Gap(2),
			kit.HoverOpacityMotion(),
			s.Dynamic(func() s.Attr {
				if isVisible.Get() {
					return s.Opacity(1)
				}
				return s.Opacity(0)
			}),
		}
		if assistantFlush {
			attrs = append(attrs, s.Enter(s.Opacity(0)), s.Margin(2, 0, 0, -4))
		} else {
			attrs = append(attrs, s.Margin(2, 0, 0, 0))
		}

		renderTimestamp := func() {
			if ts := formatMessageTime(t, row.CreatedAt); ts != "" {
				el := ui.Text(ts).Style(
					ct.tabularSansStyle(ct.CaptionSize, s.Regular),
					s.TextColor(ct.HintInk),
					s.Padding(0, 4),
					s.NoWrap(true),
				)
				if full := formatFullTimestamp(row.CreatedAt); full != "" {
					el.Tooltip(full)
				}
			}
		}

		btnStyle := defaultMessageActionStyle(ct)

		ui.Row().IgnoreInput(func() bool { return !isVisible.Get() }).Style(attrs...).Children(func() {
			renderCopyIconButtonWithStyle(ct, btnStyle, "Copy Markdown "+row.ID, t.T(i18n.KeyCommonCopy), copied, func() {
				triggerCopy(row.Text.Peek())
			}, onFocusDelta)

			if !inSheet {
				messageIconActionWithStyle(btnStyle, icons.Reply, t.T(i18n.KeyChatReply), "Reply to "+row.ID, func() {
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
			}

			if row.Role == RoleUser {
				renderTimestamp()
				if !inSheet && actions != nil {
					messageIconActionWithStyle(btnStyle, icons.History, t.T(i18n.KeyChatRewind), "Rewind to "+row.ID, func() {
						actions.RewindToMessage(row.ID)
					}, onFocusDelta)
				}
				return
			}

			if !inSheet && state.OnForkFromRow != nil {
				messageIconActionWithStyle(btnStyle, icons.GitFork, t.T(i18n.KeyChatForkFromHere), "Fork from "+row.ID, func() {
					state.OnForkFromRow(row.ID)
				}, onFocusDelta)
			}
			messageIconActionWithStyle(btnStyle, icons.ArrowUp, t.T(i18n.KeyChatScrollToTop), "Scroll to top "+row.ID, func() {
				targetID := findTurnUserRowID(state.Rows.Peek(), row)
				state.ScrollToRowNoExpand(targetID)
			}, onFocusDelta)
			renderTimestamp()
		})
	})
}

type hoverIconButtonSpec struct {
	Icon     string
	IconSize float32
	BoxSize  float32
	Radius   float32
	Label    string
	Tooltip  string
	Color    s.Color
	HoverBG  s.Color
	OnClick  func()
	OnFocus  func(bool)
	Extra    []s.Attr
	Content  func()
}

func renderHoverIconButton(ct chatTokens, spec hoverIconButtonSpec) ui.Element {
	boxSize := spec.BoxSize
	if boxSize <= 0 {
		boxSize = 26
	}
	iconSize := spec.IconSize
	if iconSize <= 0 {
		iconSize = 15
	}
	radius := spec.Radius
	if radius <= 0 {
		radius = ChatRadiusSM
	}
	fg := spec.Color
	if fg == (s.Color{}) {
		fg = ct.HintInk
	}
	hoverBG := spec.HoverBG
	if hoverBG == (s.Color{}) {
		hoverBG = ct.HoverBG
	}
	extra := make([]s.Attr, 0, 2+len(spec.Extra))
	if fg != ct.MutedInk {
		extra = append(extra, s.TextColor(fg))
	}
	if hoverBG != ct.HoverBG {
		extra = append(extra, s.Hover(s.Background(hoverBG), s.TextColor(ct.StrongInk)))
	}
	extra = append(extra, spec.Extra...)
	btn := ui.Row().Role(ui.RoleButton).Label(spec.Label).Focusable().Style(
		ct.ghostIconButtonStyle(boxSize, radius, extra...)...,
	)
	if spec.Tooltip != "" {
		btn.Tooltip(spec.Tooltip)
	}
	if spec.OnFocus != nil {
		btn.OnFocus(spec.OnFocus)
	}
	if spec.OnClick != nil {
		btn.OnClick(spec.OnClick)
	}
	btn.Children(func() {
		if spec.Content != nil {
			spec.Content()
			return
		}
		icons.Render(spec.Icon, iconSize)
	})
	return btn
}

func newCopyConfirm(c *ui.Context) (*ui.Signal[bool], func(text string)) {
	copied, pulse := kit.NewCopyConfirm(c)
	return copied, func(text string) {
		CopyMessageMarkdown(c, text)
		pulse()
	}
}

func defaultMessageActionStyle(ct chatTokens) s.Attr {
	return s.Of(ct.ghostIconButtonStyle(26, ChatRadiusSM, s.TextColor(ct.HintInk))...)
}

func renderCopyIconButton(
	ct chatTokens,
	label, tooltip string,
	copied *ui.Signal[bool],
	onCopy func(),
	onFocus func(bool),
) {
	renderCopyIconButtonWithStyle(ct, defaultMessageActionStyle(ct), label, tooltip, copied, onCopy, onFocus)
}

func renderCopyIconButtonWithStyle(
	ct chatTokens,
	baseStyle s.Attr,
	label, tooltip string,
	copied *ui.Signal[bool],
	onCopy func(),
	onFocus func(bool),
) {
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		baseStyle,
		s.Dynamic(func() s.Attr {
			if copied.Get() {
				return s.TextColor(ct.SuccessInk)
			}
			return s.Of()
		}),
	)
	if tooltip != "" {
		btn.Tooltip(tooltip)
	}
	if onFocus != nil {
		btn.OnFocus(onFocus)
	}
	if onCopy != nil {
		btn.OnClick(onCopy)
	}
	btn.Children(func() {
		ui.Show(copied, func() {
			ui.Box().Style(s.Align(s.Center), s.Justify(s.Center), kit.IconSwapMotion()).Children(func() {
				icons.Render(icons.Check, 15)
			})
		}, func() {
			ui.Box().Style(s.Align(s.Center), s.Justify(s.Center), kit.IconSwapMotion()).Children(func() {
				icons.Render(icons.Copy, 15)
			})
		})
	})
}

func messageIconActionWithStyle(
	baseStyle s.Attr,
	iconName, tooltip, label string,
	onClick func(),
	onFocus func(bool),
) {
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(baseStyle)
	if tooltip != "" {
		btn.Tooltip(tooltip)
	}
	if onFocus != nil {
		btn.OnFocus(onFocus)
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		icons.Render(iconName, 15)
	})
}

func messageIconAction(
	ct chatTokens,
	iconName, tooltip, label string,
	onClick func(),
	onFocus func(bool),
) {
	messageIconActionWithStyle(defaultMessageActionStyle(ct), iconName, tooltip, label, onClick, onFocus)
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
