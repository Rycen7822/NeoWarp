package review

import (
	"fmt"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/workspace/git"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	expandedCardMaxHeightPX float32 = 1000
	defaultRepoPathMaxRunes         = 44
)

// PanelProps configures the Dual-View Git Review panel.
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
//   - Top 34px header bar with elided repo root, branch/count summary, aggregate
//     tabular diff stats, and close action.
//   - Strictly separated Worktree Truth vs Tool Claimed Edits switcher + refresh,
//     word wrap, and fold/expand all controls.
//   - Collapsible file cards whose headers follow exact 0.2.0 geometry and whose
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
		r := t.Ruler
		p := t.Palette

		count, addTotal, delTotal := totalsForCards(state.cardsForMode(mode))
		summaryMeta := formatHeaderSummary(state, mode, count)

		kit.PanelHeader(kit.PanelHeaderProps{
			Tokens:       t,
			Label:        "Git Review Header",
			Path:         state.repoRoot,
			PathMaxRunes: defaultRepoPathMaxRunes,
			Actions: func() {
				if summaryMeta != "" {
					kit.TabularText(
						summaryMeta,
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
						s.Margin(0, float32(r.PanelRadius), 0, 0),
					)
				}
				kit.DiffStatsBadge(t, addTotal, delTotal)
				if props.OnClose != nil {
					renderToolbarIconButton(t, "Close Git Review", icons.Close, false, props.OnClose)
				}
			},
		})
	})
}

func formatHeaderSummary(state *PanelState, mode ViewMode, count int) string {
	if mode == ViewToolClaimedEdits {
		return fmt.Sprintf("Tool Edits \u00b7 %d", count)
	}
	branch := state.worktree.status.Branch
	if branch == "" {
		return fmt.Sprintf("%d", count)
	}
	return fmt.Sprintf("%s \u00b7 %d", branch, count)
}

func renderModeToolbar(state *PanelState, props PanelProps) {
	ui.Row().Role(ui.RoleToolbar).Label("Git Review Toolbar").Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		t := state.tokens
		r := t.Ruler
		p := t.Palette
		padH := float32(r.PanelRadius) * 2
		padV := float32(r.PanelRadius)
		return s.Of(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(float32(r.PanelRadius)),
			s.Padding(padV, padH),
			s.Background(kit.Color(p.Raw.Background)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
			s.NoShrink(true),
		)
	})).Children(func() {
		// Strictly separated dual-view mode tabs.
		ui.Row().Role(ui.RoleTabList).Label("Review view modes").Style(s.Dynamic(func() s.Attr {
			_ = state.revision.Get()
			r := state.tokens.Ruler
			return s.Of(
				s.Align(s.Center),
				s.Gap(float32(r.ControlRadius)),
				s.NoShrink(true),
			)
		})).Children(func() {
			renderViewModeTab(state, "Worktree Truth", "Worktree", ViewWorktreeTruth)
			renderViewModeTab(state, "Tool Claimed Edits", "Tool Edits", ViewToolClaimedEdits)
		})

		// Comparison switcher (HEAD vs merge-base) shown when BaseRef is set in Worktree mode.
		ui.Dynamic(func() {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			comp := state.compMode.Get()
			if mode != ViewWorktreeTruth || state.worktree.baseRef == "" {
				return
			}
			t := state.tokens
			r := t.Ruler
			baseRef := state.worktree.baseRef
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(float32(r.ControlRadius)),
				s.NoShrink(true),
			).Children(func() {
				renderCompChip(t, "Compare HEAD", "HEAD", comp == CompareHead, func() {
					state.SetComparisonMode(CompareHead, baseRef)
				})
				renderCompChip(t, "Compare Merge Base", "vs "+baseRef, comp == CompareMergeBase, func() {
					state.SetComparisonMode(CompareMergeBase, baseRef)
				})
			})
		})

		ui.Spacer()

		// Right-aligned toolbar actions: refresh, wrap toggle, fold/expand all.
		ui.Dynamic(func() {
			_ = state.revision.Get()
			mode := state.viewMode.Get()
			wrap := state.wrapLines.Get()
			t := state.tokens
			r := t.Ruler

			anyExpanded := false
			for _, c := range state.cardsForMode(mode) {
				if c.expanded.Get() {
					anyExpanded = true
				}
			}
			foldIcon := icons.ChevronDown
			if anyExpanded {
				foldIcon = icons.ChevronUp
			}

			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(float32(r.ControlRadius)),
				s.NoShrink(true),
			).Children(func() {
				renderToolbarIconButton(t, "Refresh changes", icons.Refresh, false, func() {
					if props.OnRefresh != nil {
						props.OnRefresh(state.ViewMode())
					}
				})
				renderToolbarTextToggle(t, "Toggle word wrap", "Wrap", wrap, func() {
					state.ToggleWrapLines()
				})
				renderToolbarIconButton(t, "Toggle collapse all", foldIcon, false, func() {
					state.ToggleAllActive()
				})
			})
		})
	})
}

func renderViewModeTab(state *PanelState, ariaLabel, text string, target ViewMode) {
	isActive := func() bool { return state.viewMode.Get() == target }
	tab := ui.Row().
		Focusable().
		Role(ui.RoleTab).
		Label(ariaLabel).
		Selected(isActive).
		Style(s.Dynamic(func() s.Attr {
			_ = state.revision.Get()
			t := state.tokens
			r := t.Ruler
			p := t.Palette
			bg := kit.Color(p.Surface1)
			border := kit.Color(p.Outline)
			fg := p.TextSub
			if isActive() {
				bg = kit.Color(p.AccentOverlay)
				border = kit.Color(p.Raw.Accent)
				fg = p.TextMain
			}
			return s.Of(
				s.Height(float32(r.IconButtonSize)),
				s.Padding(0, float32(r.PanelRadius)),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(float32(r.ControlRadius)),
				s.Background(bg),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(border),
				s.TextColor(kit.Color(fg)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2))),
				s.NoShrink(true),
			)
		})).
		OnClick(func() { state.SetViewMode(target) })

	tab.Children(func() {
		ui.Text(text).Style(s.Dynamic(func() s.Attr {
			_ = state.revision.Get()
			t := state.tokens
			return s.Of(
				kit.ApplyUIFont(t.UIFont),
				s.NoWrap(true),
			)
		}))
	})
}

func renderCompChip(t kit.Tokens, ariaLabel, text string, active bool, onClick func()) {
	r := t.Ruler
	p := t.Palette
	bg := s.Transparent
	border := kit.Color(p.Outline)
	fg := p.TextSub
	if active {
		bg = kit.Color(p.Surface2)
		fg = p.TextMain
	}
	chip := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(ariaLabel).
		Style(
			s.Height(float32(r.IconButtonSize)),
			s.Padding(0, float32(r.PanelRadius)),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(bg),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(border),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			s.NoShrink(true),
		).
		OnClick(onClick)
	chip.Children(func() {
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
}

func renderToolbarIconButton(
	t kit.Tokens,
	label string,
	iconName string,
	active bool,
	onClick func(),
) {
	r := t.Ruler
	p := t.Palette
	size := float32(r.IconButtonSize) + float32(r.ControlRadius)
	glyph := float32(r.IconGlyphSize)
	bg := s.Transparent
	if active {
		bg = kit.Color(p.Surface2)
	}
	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Tooltip(label).
		Style(
			s.Width(size),
			s.Height(size),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(bg),
			s.TextColor(kit.Color(p.TextSub)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			s.Pressed(s.Background(kit.Color(p.Surface3))),
			s.NoShrink(true),
		).
		OnClick(onClick)
	btn.Children(func() {
		icons.Render(iconName, glyph)
	})
}

func renderToolbarTextToggle(
	t kit.Tokens,
	label string,
	text string,
	active bool,
	onClick func(),
) {
	r := t.Ruler
	p := t.Palette
	size := float32(r.IconButtonSize) + float32(r.ControlRadius)
	bg := s.Transparent
	border := kit.Color(p.Outline)
	fg := p.TextSub
	if active {
		bg = kit.Color(p.AccentOverlay)
		border = kit.Color(p.Raw.Accent)
		fg = p.TextMain
	}
	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.Height(size),
			s.Padding(0, float32(r.PanelRadius)),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(bg),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(border),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			s.NoShrink(true),
		).
		OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
}

func renderStatusBanner(state *PanelState) {
	ui.Dynamic(func() {
		_ = state.revision.Get()
		mode := state.viewMode.Get()
		t := state.tokens
		r := t.Ruler
		p := t.Palette
		padH := float32(r.PanelRadius) * 2
		padV := float32(r.PanelRadius)

		if mode == ViewToolClaimedEdits {
			ui.Row().Label("Tool capture notice").Style(
				s.Width(s.Fill),
				s.Padding(padV, padH, 0, padH),
				s.NoShrink(true),
			).Children(func() {
				ui.Text(state.ToolSessionLabel()).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			})
		}

		if msg := state.activeEmptyMessage(mode); msg != "" {
			ui.Row().Label("Review empty message").Style(
				s.Width(s.Fill),
				s.Padding(padV, padH),
				s.NoShrink(true),
			).Children(func() {
				ui.Text(msg).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		}
	})
}

func renderCardList(state *PanelState, props PanelProps) {
	ui.Column().Label("Review card list").Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		r := state.tokens.Ruler
		pad := float32(r.PanelRadius) * 2
		gap := float32(r.PanelRadius) + float32(r.ControlRadius)
		return s.Of(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
			s.Padding(pad),
			s.Gap(gap),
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
			s.Radius(float32(r.ControlRadius)),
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

			ui.Show(card.expanded, func() {
				if !card.renderable || card.diffState == nil {
					pad := float32(r.PanelRadius) + float32(r.ControlRadius)
					ui.Row().Label("Card notice "+labelKey).Style(
						s.Width(s.Fill),
						s.Padding(pad),
						s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
						s.BorderColor(kit.Color(p.Outline)),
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
