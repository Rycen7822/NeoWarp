package review

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const expandedCardMaxHeightPX float32 = 1000

type PanelProps struct {
	State        *PanelState
	Label        string
	PathMaxRunes int
	Embedded     bool
	OnRefresh    func(mode ViewMode)
	OnCopyPath   func(relPath string)
	OnOpenFile   func(relPath string)
	OnClose      func()
}

type renderedCardKey struct {
	id   string
	mode ViewMode
}

func reviewPanelBG(p theme.DerivedPalette, _ bool) s.Color {
	return kit.ChatCanvas(p)
}

func Panel(props PanelProps) ui.Element {
	state := props.State
	if state == nil {
		toks := kit.TokensFromTheme(theme.Default(), kit.Tokens{}.UIFont, kit.Tokens{}.TerminalFont)
		state = NewPanelState("", toks, git.DefaultSizeLimits())
	}

	label := props.Label
	if label == "" {
		label = "Git Review"
	}

	root := ui.Column().Label(label).Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		p := state.tokens.Palette
		return s.Of(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.MinWidth(0),
			s.MinHeight(0),
			s.Background(reviewPanelBG(p, props.Embedded)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Overflow(s.Clip),
		)
	}))

	root.Children(func() {
		renderReviewHeader(state, props)
		renderStatusBanner(state)
		renderCardList(state, props)
	})

	return root
}

func scopeTriggerLabel(state *PanelState, t kit.Tokens, mode ViewMode, comp ComparisonMode) string {
	if mode == ViewToolClaimedEdits {
		return t.T(i18n.KeyReviewToolEdits)
	}
	if comp == CompareMergeBase && state.worktree.baseRef != "" {
		return t.Tf(i18n.KeyReviewBranchDiffRef, state.worktree.baseRef)
	}
	return t.T(i18n.KeyReviewUncommittedChanges)
}

func scopeTriggerTooltip(state *PanelState, t kit.Tokens) string {
	repoName := filepath.Base(strings.TrimRight(strings.TrimSpace(state.repoRoot), `/\`))
	if repoName == "" || repoName == "." || repoName == string(filepath.Separator) {
		repoName = strings.TrimSpace(state.repoRoot)
	}
	branch := strings.TrimSpace(state.worktree.status.Branch)
	hint := t.T(i18n.KeyReviewSwitchDiffScope)
	if repoName == "" {
		return hint
	}
	if branch != "" && !strings.EqualFold(branch, repoName) {
		return fmt.Sprintf("%s (%s) · %s", repoName, branch, hint)
	}
	return fmt.Sprintf("%s · %s", repoName, hint)
}

func renderReviewHeader(state *PanelState, props PanelProps) {
	scopeOpen := ui.NewSignal(false).OwnedWrite()

	header := ui.Row().Role(ui.RoleBanner).Label("Git Review Header").Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		t := state.tokens
		p := t.Palette
		headerH := kit.HeaderHeight(t.Ruler)
		headerPad := s.Padding(0, 10, 0, 12)
		headerBG := kit.ChatCanvas(p)
		if props.Embedded {
			headerH = 38
			headerPad = s.Padding(0, 8, 0, 10)
		}
		return s.Of(
			s.Width(s.Fill),
			s.Height(headerH),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(6),
			headerPad,
			s.Background(headerBG),
			s.BorderWidth(0, 0, float32(t.Ruler.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
		)
	}))

	header.Children(func() {
		renderScopeSelector(state, props, scopeOpen)

		ui.Dynamic(func() {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			t := state.tokens
			p := t.Palette
			_, addTotal, delTotal := totalsForCards(state.cardsForMode(mode))
			renderCompactDiffStats(t, p.UIChatCanvas(), addTotal, delTotal)
		})

		ui.Spacer()

		anyExpandedMemo := ui.NewMemo(func() bool {
			_ = state.cardsRev.Get()
			mode := state.viewMode.Get()
			for _, c := range state.cardsForMode(mode) {
				if c.expanded.Get() {
					return true
				}
			}
			return false
		})

		ui.Dynamic(func() {
			_ = state.themeRev.Get()
			wrap := state.wrapLines.Get()
			anyExpanded := anyExpandedMemo.Get()
			t := state.tokens

			foldIcon := icons.ExpandAll
			if anyExpanded {
				foldIcon = icons.CollapseAll
			}

			ui.Row().Role(ui.RoleToolbar).Label("Git Review Toolbar").Style(
				s.Align(s.Center),
				s.Gap(2),
				s.NoShrink(true),
			).Children(func() {
				renderToolbarIconButton(t, "Refresh changes", t.T(i18n.KeyReviewRefreshChanges), icons.Refresh, false, func() {
					if props.OnRefresh != nil {
						props.OnRefresh(state.ViewMode())
					}
				})
				renderToolbarIconButton(t, "Toggle word wrap", t.T(i18n.KeyPreviewToggleWordWrap), icons.WordWrap, wrap, func() {
					state.ToggleWrapLines()
				})
				renderToolbarIconButton(t, "Toggle collapse all", t.T(i18n.KeyReviewToggleCollapseAll), foldIcon, false, func() {
					state.ToggleAllActive()
				})
				if !props.Embedded && props.OnClose != nil {
					kit.CloseButton(t, "Close Git Review", kit.IconButtonStandard, props.OnClose)
				}
			})
		})
	})
}

func renderScopeSelector(state *PanelState, props PanelProps, scopeOpen *ui.Signal[bool]) {
	trigger := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label("Review scope selector").
		Style(s.Dynamic(func() s.Attr {
			_ = state.revision.Get()
			t := state.tokens
			p := t.Palette
			sep := float32(t.Ruler.PanelSeparatorWidth)
			bg := kit.ChatSurface(p)
			border := kit.Color(p.Outline)
			if scopeOpen.Get() {
				border = kit.AccentFill(p)
			}
			return s.Of(
				s.Height(28),
				s.MinWidth(0),
				s.MaxWidth(210),
				s.Shrink(1),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(0, 8, 0, 10),
				s.Radius(kit.RadiusMD),
				s.Background(bg),
				s.BorderWidth(sep),
				s.BorderColor(border),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.ChatSurfaceHover(p))),
				s.Pressed(s.Background(kit.Color(p.Surface3))),
				kit.FocusRing(t),
			)
		})).
		OnClick(func() {
			scopeOpen.Set(!scopeOpen.Peek())
		}).
		OnKey(func(ev ui.KeyEvent) bool {
			if ev.Mods != 0 {
				return false
			}
			if scopeOpen.Peek() {
				if ev.Key == ui.KeyEscape {
					scopeOpen.Set(false)
					return true
				}
				return false
			}
			switch ev.Key {
			case ui.KeyDown, ui.KeyEnter, ui.KeySpace:
				scopeOpen.Set(true)
				return true
			default:
				return false
			}
		})

	trigger.Children(func() {
		ui.Dynamic(func() {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			comp := state.compMode.Get()
			t := state.tokens
			p := t.Palette
			labelText := scopeTriggerLabel(state, t, mode, comp)
			ui.Row().Tooltip(scopeTriggerTooltip(state, t)).Style(
				s.Align(s.Center),
				s.Gap(6),
				s.MinWidth(0),
				s.Shrink(1),
				s.Overflow(s.ClipX),
			).Children(func() {
				ui.Text(labelText).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
				ui.Box().Style(
					s.TextColor(kit.Color(p.TextHint)),
					s.NoShrink(true),
					kit.ChevronMotion(),
					s.Dynamic(func() s.Attr {
						if scopeOpen.Get() {
							return s.Rotate(180)
						}
						return s.Rotate(0)
					}),
				).Children(func() {
					icons.Render(icons.ChevronDown, kit.IconSizeMicro)
				})
			})
		})
	})

	placement := ui.Placement{
		Side:   ui.SideBottom,
		Align:  s.Start,
		Offset: 4,
	}
	ui.PopoverBase(trigger, scopeOpen, func(panel ui.Element) {
		panel.Role(ui.RoleMenu).Label("Review scope options").Style(s.Dynamic(func() s.Attr {
			_ = state.revision.Get()
			t := state.tokens
			p := t.Palette
			popBG := kit.ChatSurface(p)
			if p.Raw.IsLight {
				popBG = kit.ElevatedSurface(p)
			}
			return s.Of(
				s.MinWidth(224),
				s.MaxWidth(300),
				s.Padding(6),
				s.Gap(2),
				s.Radius(kit.RadiusLG),
				s.Background(popBG),
				s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
				s.BorderColor(kit.PopoverBorder(p)),
				kit.PopoverShadow(p),
				s.ZIndex(60),
				kit.PopoverMotion(ui.SideBottom, s.Start),
			)
		}))

		ui.Dynamic(func() {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			comp := state.compMode.Get()
			t := state.tokens
			p := t.Palette
			sep := float32(t.Ruler.PanelSeparatorWidth)

			branchBadge := strings.TrimSpace(state.worktree.status.Branch)
			renderScopeOption(
				t,
				"Worktree Truth",
				t.T(i18n.KeyReviewUncommittedChanges),
				branchBadge,
				icons.GitDiff,
				mode == ViewWorktreeTruth && comp == CompareHead,
				func() {
					scopeOpen.Set(false)
					state.SetViewMode(ViewWorktreeTruth)
					state.SetComparisonMode(CompareHead, state.BaseRef())
					if props.OnRefresh != nil {
						props.OnRefresh(ViewWorktreeTruth)
					}
				},
			)

			toolBadge := ""
			if n := state.ToolSummaryCount(); n > 0 {
				toolBadge = fmt.Sprintf("%d", n)
			}
			renderScopeOption(
				t,
				"Tool Claimed Edits",
				t.T(i18n.KeyReviewToolEdits),
				toolBadge,
				icons.Wrench,
				mode == ViewToolClaimedEdits,
				func() {
					scopeOpen.Set(false)
					state.SetViewMode(ViewToolClaimedEdits)
					if props.OnRefresh != nil {
						props.OnRefresh(ViewToolClaimedEdits)
					}
				},
			)

			ui.Box().Style(
				s.Width(s.Fill),
				s.Height(sep),
				s.Margin(4, 2),
				s.Background(kit.Color(p.Outline)),
				s.NoShrink(true),
			)

			sectionTitle := t.T(i18n.KeyReviewBranchDiff)
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(3, 8, 2, 8),
				s.Align(s.Center),
				s.NoShrink(true),
			).Children(func() {
				ui.Text(sectionTitle).Style(
					kit.MonoMicroAttrs(t, sectionTitle),
					s.TextColor(kit.Color(p.TextHint)),
					s.SingleLine(true),
				)
			})

			targets := state.BranchDiffTargets()
			if len(targets) == 0 {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(6, 8),
					s.NoShrink(true),
				).Children(func() {
					ui.Text(t.T(i18n.KeyReviewNoOtherBranches)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextHint)),
						s.SingleLine(true),
					)
				})
				return
			}

			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(220),
				s.Gap(2),
				s.Overflow(s.Scroll),
			).Children(func() {
				for _, target := range targets {
					ref := target.Ref
					badge := ""
					switch target.Kind {
					case BranchTargetDefault:
						badge = t.T(i18n.KeyReviewBranchDefaultBadge)
					case BranchTargetUpstream:
						badge = t.T(i18n.KeyReviewBranchUpstreamBadge)
					}
					selected := mode == ViewWorktreeTruth && comp == CompareMergeBase && state.BaseRef() == ref
					renderScopeOption(
						t,
						"Compare branch "+ref,
						ref,
						badge,
						icons.GitFork,
						selected,
						func() {
							scopeOpen.Set(false)
							state.SetViewMode(ViewWorktreeTruth)
							state.SetComparisonMode(CompareMergeBase, ref)
							if props.OnRefresh != nil {
								props.OnRefresh(ViewWorktreeTruth)
							}
						},
					)
				}
			})
		})
	}, placement)
}

func renderScopeOption(
	t kit.Tokens,
	ariaLabel, title, badge, iconName string,
	selected bool,
	onClick func(),
) {
	p := t.Palette
	bg := s.Transparent
	fg := p.TextMain
	iconColor := p.TextSub
	weight := s.Regular
	if selected {
		bg = kit.ChatSurfaceHover(p)
		iconColor = p.TextMain
		weight = s.Medium
	}
	item := ui.Row().
		Focusable().
		Role(ui.RoleMenuItem).
		Label(ariaLabel).
		Style(
			s.Width(s.Fill),
			s.MinHeight(30),
			s.Padding(4, 8),
			s.Align(s.Center),
			s.Gap(8),
			s.Radius(kit.RadiusSM),
			s.Background(bg),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.ChatSurfaceHover(p))),
			s.Pressed(s.Background(kit.Color(p.Surface3))),
			s.NoShrink(true),
			kit.FocusRing(t),
		).
		OnClick(onClick)
	item.Children(func() {
		ui.Box().Style(
			s.Align(s.Center),
			s.Justify(s.Center),
			s.TextColor(kit.Color(iconColor)),
			s.NoShrink(true),
		).Children(func() {
			icons.Render(iconName, 14)
		})
		ui.Text(title).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(weight),
			s.TextColor(kit.Color(fg)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
		if badge != "" {
			ui.Text(badge).Style(
				kit.MonoMicroAttrs(t, badge),
				s.TextColor(kit.Color(p.TextHint)),
				s.SingleLine(true),
				s.NoShrink(true),
			)
		}
		if selected {
			ui.Box().Style(
				s.Align(s.Center),
				s.Justify(s.Center),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoShrink(true),
			).Children(func() {
				icons.Render(icons.Check, 14)
			})
		}
	})
}

func renderToolbarIconButton(
	t kit.Tokens,
	label, tooltip string,
	iconName string,
	active bool,
	onClick func(),
) {
	p := t.Palette
	fg := p.TextSub
	if active {
		fg = p.TextMain
	}
	btn := kit.IconButton(kit.IconButtonProps{
		Tokens:     t,
		Label:      label,
		Tooltip:    tooltip,
		Active:     active,
		Size:       kit.IconButtonStandard,
		Foreground: fg,
		HoverBg:    p.UIChatSurfaceHover(),
		OnClick:    onClick,
		Content:    func() { icons.Render(iconName, kit.IconSizeControl) },
	})
	if active {
		btn.Style(s.Background(kit.ChatSurfaceHover(p)))
	}
	btn.Style(
		s.Hover(s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRing(t),
	)
}

func renderStatusBanner(state *PanelState) {
	ui.Dynamic(func() {
		_ = state.revision.Get()
		mode := state.viewMode.Get()
		t := state.tokens
		p := t.Palette
		r := t.Ruler

		if mode == ViewToolClaimedEdits {
			noticeText := state.ToolSessionLabel()
			noticeProbe := strings.ReplaceAll(noticeText, "\u00b7", ".")
			ui.Row().Label("Tool capture notice").Style(
				s.Width(s.Fill),
				s.Padding(6, 12),
				s.Background(kit.ChatSurface(p)),
				s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
				s.BorderColor(kit.Color(p.Outline)),
				s.NoShrink(true),
			).Children(func() {
				ui.Text(noticeText).Style(
					kit.MonoMicroAttrs(t, noticeProbe),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			})
		}

		if msg := state.activeEmptyMessage(mode); msg != "" {
			iconName := icons.Check
			title := t.T(i18n.KeyReviewWorkingTreeClean)
			hasErr := (mode == ViewToolClaimedEdits && state.toolEdits.errMsg != "") ||
				(mode == ViewWorktreeTruth && state.worktree.errMsg != "")
			if hasErr {
				iconName = icons.Warning
				title = t.T(i18n.KeyReviewUnableToLoadChanges)
			} else if mode == ViewToolClaimedEdits {
				iconName = icons.Swap
				title = t.T(i18n.KeyReviewNoToolEditsCaptured)
			}
			ui.Box().Label("Review empty message").Style(
				s.Width(s.Fill),
				s.Padding(28, 12, 16, 12),
				s.NoShrink(true),
			).Children(func() {
				kit.EmptyState(kit.EmptyStateProps{
					Tokens:      t,
					Icon:        iconName,
					Title:       title,
					Description: msg,
					Centered:    true,
				})
			})
		}
	})
}

func renderCardList(state *PanelState, props PanelProps) {
	ui.Column().Label("Review card list").Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.MinHeight(0),
		s.Padding(0, 0, 12, 0),
		s.Gap(0),
		s.Overflow(s.Scroll),
	).Children(func() {
		cardKeys := ui.NewMemoFunc(func() []renderedCardKey {
			_ = state.cardsRev.Get()
			mode := state.viewMode.Get()
			cards := state.cardsForMode(mode)
			keys := make([]renderedCardKey, len(cards))
			for i, c := range cards {
				keys[i] = renderedCardKey{id: c.id, mode: mode}
			}
			return keys
		}, slices.Equal)

		ui.For(cardKeys, func(k renderedCardKey) renderedCardKey { return k }, func(k renderedCardKey) {
			renderFileCard(state, props, k)
		})
	})
}

func renderFileCard(state *PanelState, props PanelProps, key renderedCardKey) {
	cardMemo := ui.NewMemo(func() *reviewCard {
		_ = state.cardsRev.Get()
		return state.findCard(key.mode, key.id)
	})
	ui.Dynamic(func() {
		_ = state.themeRev.Get()
		card := cardMemo.Get()
		if card == nil {
			return
		}

		t := state.tokens
		r := t.Ruler
		p := t.Palette
		sepW := float32(r.PanelSeparatorWidth)

		labelKey := card.path
		if key.mode == ViewToolClaimedEdits {
			labelKey = card.id
		}

		cardEl := ui.Column().Label("Diff card "+labelKey).Style(
			s.Width(s.Fill),
			s.Background(reviewPanelBG(p, props.Embedded)),
			s.BorderWidth(0, 0, sepW, 0),
			s.BorderColor(kit.Color(p.Outline)),
			s.Overflow(s.Clip),
			s.NoShrink(true),
		)

		cardEl.Children(func() {
			FileRow(FileRowProps{
				Tokens:       t,
				Path:         card.path,
				OrigPath:     card.origPath,
				Additions:    card.additions,
				Deletions:    card.deletions,
				PathMaxRunes: props.PathMaxRunes,
				LabelKey:     labelKey,
				Expanded:     card.expanded.Get,
				OnToggle: func() {
					state.ToggleCard(key.id)
				},
				OnCopyPath: props.OnCopyPath,
				OnOpenFile: props.OnOpenFile,
			})

			collapseAttr := s.Dynamic(func() s.Attr {
				if state.bulkToggle != nil && state.bulkToggle.Get() {
					return s.Of()
				}
				return kit.CollapseMotion()
			})
			ui.Show(card.expanded, func() {
				ds := state.ensureCardDiffState(card)
				if !card.renderable || ds == nil {
					ui.Row().Label("Card notice "+labelKey).Style(
						s.Width(s.Fill),
						s.Padding(10, 12),
						s.BorderWidth(sepW, 0, 0, 0),
						s.BorderColor(kit.Color(p.Outline)),
						collapseAttr,
					).Children(func() {
						ui.Text(card.notice).Style(
							kit.ApplyUIFont(t.UIFont),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
					return
				}

				ui.Box().Label("Diff body "+labelKey).Style(
					s.Width(s.Fill),
					s.MaxHeight(expandedCardMaxHeightPX),
					s.Overflow(s.Scroll),
					s.BorderWidth(sepW, 0, 0, 0),
					s.BorderColor(kit.Color(p.Outline)),
					collapseAttr,
				).Children(func() {
					editor.DiffView(ds).Style(
						s.Width(s.Fill),
						s.MinWidth(0),
					)
				})
			})
		})
	})
}
