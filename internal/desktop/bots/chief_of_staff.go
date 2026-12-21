package bots

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type ChiefOfStaffProps struct {
	Tokens  kit.Tokens
	Module  *Module
	OnClose func()
}

// ChiefOfStaffView renders the cross-bot unified Needs you section (approvals
// first, never folded) and non-empty digest buckets (Now, Today, Being handled, Done).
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
			ui.Dynamic(func() {
				if strings.TrimSpace(mod.State.SelectedBotID.Get()) != "" {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyCommonBack),
						Label:    "Back from Chief of Staff",
						Icon:     icons.ChevronLeft,
						IconSize: 15,
						Variant:  kit.ButtonGhost,
						Compact:  true,
						OnClick: func() {
							mod.State.ChiefOfStaffOpen.Set(false)
						},
					})
				} else {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.Inbox, kit.IconSizeChrome)
					})
				}
			})
			ui.Text(t.T(i18n.KeyBotsChiefOfStaff2)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
			)
			if props.OnClose != nil {
				renderPanelCloseButton(t, func() {
					mod.State.ChiefOfStaffOpen.Set(false)
					props.OnClose()
				})
			}
		})

		scroll := ui.Column().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Padding(18, 20),
			s.Gap(14),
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
						Title:       t.T(i18n.KeyCommonAllCaughtUp),
						Description: t.T(i18n.KeyBotsNoItemsNeedYourAttention),
						Centered:    true,
					})
					return
				}

				hasTop := false
				if len(fold.Ordered) > 0 {
					hasTop = true
					ui.Column().Role(ui.RoleGroup).Label("Cross-bot Needs you").Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
							kit.MicroLabel(t, t.T(i18n.KeyBotsNeedsYouAcrossBots))
							kit.Badge(kit.BadgeProps{
								Tokens:  t,
								Text:    fmt.Sprintf("%d", len(fold.Ordered)),
								Tone:    kit.BadgeWarning,
								Tabular: true,
							})
						})
						for _, row := range fold.Visible {
							renderNeedCard(t, mod, row, true)
						}
						if fold.Folds {
							lbl := t.Tf(i18n.KeyCommonShowDMore, fold.Hidden)
							if expandedSig.Peek() {
								lbl = t.T(i18n.KeyCommonShowLess)
							}
							renderShowMoreToggle(t, lbl, "Toggle Chief of Staff needs", func() {
								expandedSig.Set(!expandedSig.Peek())
							})
						}
					})
				}

				buckets := []struct {
					a11y    string
					title   string
					entries []DigestEntry
					tone    kit.BadgeTone
				}{
					{"Now", t.T(i18n.KeyBotsNow), digest.Now, kit.BadgeWarning},
					{"Today", t.T(i18n.KeyBotsToday), digest.Today, kit.BadgeAccent},
					{"Being handled", t.T(i18n.KeyBotsBeingHandled), digest.BeingHandled, kit.BadgeNeutral},
					{"Done", t.T(i18n.KeyCommonDone2), digest.Done, kit.BadgeSuccess},
				}
				for _, b := range buckets {
					if len(b.entries) == 0 {
						continue
					}
					renderDigestBucket(t, mod, b.a11y, b.title, b.entries, b.tone, hasTop)
					hasTop = true
				}
			})
		})
	})

	return root
}

func renderDigestBucket(
	t kit.Tokens,
	mod *Module,
	a11yTitle, title string,
	entries []DigestEntry,
	tone kit.BadgeTone,
	divider bool,
) {
	p := t.Palette
	colAttrs := []s.Attr{s.Width(s.Fill), s.Gap(8)}
	if divider {
		colAttrs = botsSectionDividerAttrs(t, 8)
	}
	ui.Column().Role(ui.RoleGroup).Label("Digest " + a11yTitle).Style(colAttrs...).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			kit.MicroLabel(t, title).Label(a11yTitle)
			kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", len(entries)), Tone: tone, Tabular: true})
		})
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
						mod.State.SettingsOpen.Set(false)
						mod.State.ActiveItemID.Set(item.ItemID)
					}
					mod.actions().OpenDigestEntry(item)
				})
				row.Children(func() {
					if item.BotName != "" {
						renderCappedBotBadge(t, item.BotName)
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
