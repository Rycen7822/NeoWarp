package bots

import (
	"fmt"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type ChiefOfStaffProps struct {
	Tokens  kit.Tokens
	Module  *Module
	OnClose func()
}

// ChiefOfStaffView renders the cross-bot unified Needs you section (approvals
// first, never folded) and the 4-bucket digest (Now, Today, Being handled, Done).
func ChiefOfStaffView(props ChiefOfStaffProps) ui.Element {
	t, mod := bindView(props.Tokens, props.Module)
	p := t.Palette
	expandedSig := ui.NewSignal(false)

	root := ui.Column().Role(ui.RoleRegion).Label("Chief of Staff view").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
	)

	root.Children(func() {
		botsPanelHeader(t, func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Agent, kit.IconSizeChrome)
			})
			ui.Text("Chief of Staff").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			ui.Spacer()
			if props.OnClose != nil {
				renderPanelCloseButton(t, func() {
					mod.State.ChiefOfStaffOpen.Set(false)
					props.OnClose()
				})
			} else {
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     "Back",
					Label:    "Close Chief of Staff",
					Icon:     icons.ChevronLeft,
					IconSize: 15,
					Variant:  kit.ButtonGhost,
					Compact:  true,
					OnClick: func() {
						mod.State.ChiefOfStaffOpen.Set(false)
					},
				})
			}
		})

		scroll := ui.Column().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Padding(20, 22),
			s.Gap(18),
			s.Overflow(s.Scroll),
		)
		scroll.Children(func() {
			ui.Dynamic(func() {
				digest := mod.State.ChiefOfStaff.Get()
				fold := ComputeNeedsYouFold(digest.Needs, expandedSig.Get(), "", false)
				allEmpty := len(fold.Ordered) == 0 &&
					len(digest.Now) == 0 &&
					len(digest.Today) == 0 &&
					len(digest.BeingHandled) == 0 &&
					len(digest.Done) == 0
				if allEmpty {
					kit.EmptyState(kit.EmptyStateProps{
						Tokens:      t,
						Icon:        icons.Inbox,
						Title:       "All caught up",
						Description: "No items need your attention across bots right now.",
						Centered:    true,
					})
					return
				}

				ui.Column().Role(ui.RoleGroup).Label("Cross-bot Needs you").Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
						kit.MicroLabel(t, "Needs you across bots")
						if len(fold.Ordered) > 0 {
							kit.Badge(kit.BadgeProps{
								Tokens:  t,
								Text:    fmt.Sprintf("%d", len(fold.Ordered)),
								Tone:    kit.BadgeWarning,
								Tabular: true,
							})
						}
					})
					for _, row := range fold.Visible {
						renderNeedCard(t, mod, row)
					}
					if fold.Folds {
						lbl := fmt.Sprintf("Show %d more", fold.Hidden)
						if expandedSig.Peek() {
							lbl = "Show less"
						}
						actionChip(t, lbl, "Toggle Chief of Staff needs", chipNeutral, func() {
							expandedSig.Set(!expandedSig.Peek())
						})
					}
				})

				renderDigestBucket(t, mod, "Now", digest.Now, kit.BadgeWarning)
				renderDigestBucket(t, mod, "Today", digest.Today, kit.BadgeAccent)
				renderDigestBucket(t, mod, "Being handled", digest.BeingHandled, kit.BadgeNeutral)
				renderDigestBucket(t, mod, "Done", digest.Done, kit.BadgeSuccess)
			})
		})
	})

	return root
}

func renderDigestBucket(
	t kit.Tokens,
	mod *Module,
	title string,
	entries []DigestEntry,
	tone kit.BadgeTone,
) {
	p := t.Palette
	badgeTone := tone
	if len(entries) == 0 {
		badgeTone = kit.BadgeMuted
	}
	ui.Column().Role(ui.RoleGroup).Label("Digest " + title).Style(botsSectionDividerAttrs(t, 8)...).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			kit.MicroLabel(t, title).Label(title)
			kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", len(entries)), Tone: badgeTone, Tabular: true})
		})
		if len(entries) == 0 {
			ui.Text("Nothing in "+title+".").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextHint)),
			)
			return
		}
		ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(func() {
			for idx, ent := range entries {
				item := ent
				row := ui.Row().Role(ui.RoleButton).Label("Digest entry "+item.Title).Focusable().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(8, 10),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
					kit.FocusRingShadow(t),
				)
				row.OnClick(func() {
					if item.BotID != "" {
						mod.State.SelectedBotID.Set(item.BotID)
						mod.State.ChiefOfStaffOpen.Set(false)
						if item.ItemID != "" {
							mod.State.ActiveItemID.Set(item.ItemID)
						}
					}
					mod.actions().OpenDigestEntry(item)
				})
				row.Children(func() {
					if item.BotName != "" {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: item.BotName, Tone: kit.BadgeMuted})
					}
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text(item.Title).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.TextMain)),
							s.SingleLine(true),
						)
						if item.Detail != "" {
							ui.Text(item.Detail).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextSub)),
								s.SingleLine(true),
							)
						}
					})
				})
				if idx+1 < len(entries) {
					botsRowDivider(t)
				}
			}
		})
	})
}
