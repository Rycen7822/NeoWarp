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
	pad := float32(t.Ruler.PanelRadius)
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
				icons.Render(icons.Agent, 14)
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
				actionChip(t, "Back", "Close Chief of Staff", chipNeutral, func() {
					mod.State.ChiefOfStaffOpen.Set(false)
				})
			}
		})

		scroll := ui.Column().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Padding(pad*1.5),
			s.Gap(pad*1.5),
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

				ui.Column().Role(ui.RoleGroup).Label("Cross-bot Needs you").Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Text("Needs you across bots").Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontWeight(s.Semibold),
							s.TextColor(kit.Color(p.TextMain)),
						)
						if len(fold.Ordered) > 0 {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   fmt.Sprintf("%d", len(fold.Ordered)),
								Tone:   kit.BadgeWarning,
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
	ui.Column().Role(ui.RoleGroup).Label("Digest "+title).Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", len(entries)), Tone: badgeTone})
		})
		if len(entries) == 0 {
			ui.Text("Nothing in "+title+".").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextHint)),
			)
			return
		}
		for _, ent := range entries {
			item := ent
			row := ui.Row().Role(ui.RoleButton).Label("Digest entry " + item.Title).Focusable().Style(
				botsCardAttrs(
					t,
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(8, 10),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.Surface2))),
					kit.FocusRing(t),
				)...,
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
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(item.Title).Style(kit.ApplyUIFont(t.UIFont), s.TextColor(kit.Color(p.TextMain)), s.SingleLine(true))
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
		}
	})
}
