package review

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/internal/workspace/git"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	expandedCardMaxHeightPX float32 = 1000
	defaultRepoPathMaxRunes         = 44
)

type PanelProps struct {
	State        *PanelState
	Label        string
	PathMaxRunes int
	OnRefresh    func(mode ViewMode)
	OnCopyPath   func(relPath string)
	OnOpenFile   func(relPath string)
	OnClose      func()
}

type renderedCardKey struct {
	id   string
	mode ViewMode
}

// Panel renders the complete Dual-View Git Review panel featuring:
//   - Top header bar with elided repo root, branch/count summary, aggregate
//     tabular diff stats, and close action.
//   - Strictly separated Worktree Truth vs Tool Claimed Edits switcher + refresh,
//     word wrap, and fold/expand all controls.
//   - Collapsible file cards whose headers follow theme.LayoutRuler geometry and whose
//     diff bodies render via MyGo editor.DiffView themed with DerivedPalette.Diff.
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
			s.Background(kit.Color(p.Raw.Background)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Overflow(s.Clip),
		)
	}))

	root.Children(func() {
		renderTopHeader(state, props)
		renderModeToolbar(state, props)
		renderStatusBanner(state)
		renderCardList(state, props)
	})

	return root
}

func renderTopHeader(state *PanelState, props PanelProps) {
	ui.Dynamic(func() {
		_ = state.revision.Get()
		mode := state.viewMode.Get()
		t := state.tokens
		p := t.Palette

		count, addTotal, delTotal := totalsForCards(state.cardsForMode(mode))
		repoName := filepath.Base(strings.TrimRight(strings.TrimSpace(state.repoRoot), `/\`))
		if repoName == "" || repoName == "." || repoName == string(filepath.Separator) {
			repoName = kit.ElidePathStart(state.repoRoot, defaultRepoPathMaxRunes)
		}
		summaryMeta := formatHeaderSummary(state, mode, count, repoName)

		ui.Row().Role(ui.RoleBanner).Label("Git Review Header").Style(
			s.Width(s.Fill),
			s.Height(float32(t.Ruler.PanelHeaderHeight)),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(0, 12, 0, 14),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(0, 0, float32(t.Ruler.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Row().Tooltip(state.repoRoot).Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Align(s.Center),
				s.Overflow(s.ClipX),
			).Children(func() {
				ui.Text(repoName).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
			})
			if summaryMeta != "" {
				metaProbe := strings.ReplaceAll(summaryMeta, "\u00b7", ".")
				kit.TabularText(
					summaryMeta,
					kit.MonoMicroAttrs(t, metaProbe),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
			renderCompactDiffStats(t, p.Surface1, addTotal, delTotal)
			if props.OnClose != nil {
				kit.CloseButton(t, "Close Git Review", kit.IconButtonStandard, props.OnClose)
			}
		})
	})
}

func formatHeaderSummary(state *PanelState, mode ViewMode, count int, repoName string) string {
	if mode == ViewToolClaimedEdits {
		return state.tokens.Tf(i18n.KeyReviewToolEditsD, count)
	}
	branch := state.worktree.status.Branch
	if branch == "" || strings.EqualFold(branch, repoName) {
		return fmt.Sprintf("%d", count)
	}
	return fmt.Sprintf("%s \u00b7 %d", branch, count)
}

func renderModeToolbar(state *PanelState, props PanelProps) {
	ui.Row().Role(ui.RoleToolbar).Label("Git Review Toolbar").Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		return s.Of(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Wrap(true),
			s.Gap(6),
			s.Padding(10, 12, 8, 12),
			s.NoShrink(true),
		)
	})).Children(func() {
		ui.Dynamic(func() {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			t := state.tokens
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   t,
				Label:    "Review view modes",
				Selected: string(mode),
				Compact:  true,
				Options: []kit.SegmentedOption{
					{ID: string(ViewWorktreeTruth), Label: t.T(i18n.KeyReviewChanges), A11y: "Worktree Truth", Icon: icons.Swap},
					{ID: string(ViewToolClaimedEdits), Label: t.T(i18n.KeyReviewToolEdits), A11y: "Tool Claimed Edits"},
				},
				OnSelect: func(id string) { state.SetViewMode(ViewMode(id)) },
			})
		})

		ui.Dynamic(func() {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			comp := state.compMode.Get()
			if mode != ViewWorktreeTruth || state.worktree.baseRef == "" {
				return
			}
			t := state.tokens
			baseRef := state.worktree.baseRef
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(4),
				s.NoShrink(true),
			).Children(func() {
				renderCompChip(t, "Compare HEAD", t.T(i18n.KeyReviewCompareHead), "HEAD", comp == CompareHead, func() {
					state.SetComparisonMode(CompareHead, baseRef)
				})
				renderCompChip(t, "Compare Merge Base", t.T(i18n.KeyReviewCompareMergeBase), t.T(i18n.KeyReviewVs)+baseRef, comp == CompareMergeBase, func() {
					state.SetComparisonMode(CompareMergeBase, baseRef)
				})
			})
		})

		ui.Spacer()

		ui.Dynamic(func() {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			wrap := state.wrapLines.Get()
			t := state.tokens

			anyExpanded := false
			for _, c := range state.cardsForMode(mode) {
				if c.expanded.Get() {
					anyExpanded = true
				}
			}
			foldIcon := icons.ExpandAll
			if anyExpanded {
				foldIcon = icons.CollapseAll
			}

			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(4),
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
			})
		})
	})
}

func renderCompChip(t kit.Tokens, ariaLabel, tooltip, text string, active bool, onClick func()) {
	r := t.Ruler
	p := t.Palette
	bg := s.Transparent
	border := s.Transparent
	fg := p.TextSub
	weight := s.Regular
	if active {
		bg = kit.Color(p.Surface2)
		border = kit.Color(p.Outline)
		fg = p.TextMain
		weight = s.Medium
	}
	chip := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(ariaLabel).
		Tooltip(tooltip).
		Style(
			s.Height(kit.ControlHeightCompact),
			s.Padding(0, 10),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(kit.RadiusSM),
			s.Background(bg),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(border),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.06)), s.TextColor(kit.Color(p.TextMain))),
			s.NoShrink(true),
			kit.FocusRingShadow(t),
		).
		OnClick(onClick)
	chip.Children(func() {
		ui.Text(text).Style(
			kit.MonoMicroAttrs(t, text),
			s.FontWeight(weight),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
}

func renderToolbarIconButton(
	t kit.Tokens,
	label, tooltip string,
	iconName string,
	active bool,
	onClick func(),
) {
	fg := t.Palette.TextSub
	if active {
		fg = t.Palette.TextMain
	}
	kit.IconButton(kit.IconButtonProps{
		Tokens:     t,
		Label:      label,
		Tooltip:    tooltip,
		Active:     active,
		Size:       kit.IconButtonStandard,
		Foreground: fg,
		OnClick:    onClick,
		Content:    func() { icons.Render(iconName, kit.IconSizeControl) },
	}).Style(
		s.Hover(s.TextColor(kit.Color(t.Palette.TextMain))),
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
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(float32(r.PanelSeparatorWidth), 0, float32(r.PanelSeparatorWidth), 0),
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
	ui.Column().Label("Review card list").Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		return s.Of(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
			s.Padding(2, 12, 12, 12),
			s.Gap(10),
			s.Overflow(s.Scroll),
		)
	})).Children(func() {
		cardKeys := func() []renderedCardKey {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			cards := state.cardsForMode(mode)
			keys := make([]renderedCardKey, len(cards))
			for i, c := range cards {
				keys[i] = renderedCardKey{id: c.id, mode: mode}
			}
			return keys
		}

		ui.For(cardKeys, func(k renderedCardKey) renderedCardKey { return k }, func(k renderedCardKey) {
			renderFileCard(state, props, k)
		})
	})
}

func renderFileCard(state *PanelState, props PanelProps, key renderedCardKey) {
	ui.Dynamic(func() {
		_ = state.revision.Get()
		card := state.findCard(key.mode, key.id)
		if card == nil {
			return
		}

		t := state.tokens
		r := t.Ruler
		p := t.Palette

		labelKey := card.path
		if key.mode == ViewToolClaimedEdits {
			labelKey = card.id
		}

		cardEl := ui.Column().Label("Diff card "+labelKey).Style(
			s.Width(s.Fill),
			s.Background(kit.Color(p.Raw.Background)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Radius(kit.RadiusMD),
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
				if !card.renderable || card.diffState == nil {
					ui.Row().Label("Card notice "+labelKey).Style(
						s.Width(s.Fill),
						s.Padding(10, 12),
						s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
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
					s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
					s.BorderColor(kit.Color(p.Outline)),
					collapseAttr,
				).Children(func() {
					editor.DiffView(card.diffState).Style(
						s.Width(s.Fill),
						s.MinWidth(0),
					)
				})
			})
		})
	})
}
