package boards

import (
	"strconv"
	"strings"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// WarehousePickerProps configures the reusable Warehouse template picker modal dialog.
type WarehousePickerProps struct {
	Tokens       kit.Tokens
	Open         *ui.Signal[bool]
	Templates    ui.Reader[[]bothome.WarehouseSummary]
	OnClose      func()
	OnOpenCanvas func(templateID string)
	OnPinBoard   func(templateID string)
	OnDelete     func(templateID string)
}

// SaveWarehouseDraft holds prefilled values for RenderSaveWarehouseDialog.
type SaveWarehouseDraft struct {
	ID           string
	Name         string
	Description  string
	Tags         []string
	OpenUISource string
}

// SaveWarehouseProps configures the reusable Save-to-Warehouse modal dialog for Board and Canvas.
type SaveWarehouseProps struct {
	Tokens       kit.Tokens
	Open         *ui.Signal[bool]
	InitialID    string
	InitialName  string
	InitialDesc  string
	InitialTags  []string
	OpenUISource string
	Draft        ui.Reader[SaveWarehouseDraft]
	OnClose      func()
	OnSubmit     func(id, name, desc string, tags []string, openuiSource string)
}

// RenderWarehousePickerDialog mounts a searchable Warehouse catalog modal via ui.DialogBase.
func RenderWarehousePickerDialog(props WarehousePickerProps) {
	if props.Open == nil {
		return
	}
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	if sep <= 0 {
		sep = 1
	}

	closeModal := func() {
		props.Open.Set(false)
		if props.OnClose != nil {
			props.OnClose()
		}
	}

	ui.DialogBase(props.Open, func(backdrop, panel ui.Element) {
		kit.StyleDialog(t, backdrop, panel, t.T(i18n.KeyWarehouseTitle), 640)
		backdrop.Style(s.ZIndex(62))
		panel.Style(s.Shrink(1), s.MinHeight(0))

		searchSig := ui.NewSignal("").OwnedWrite()
		matchedMemo := ui.NewMemoFunc(func() []bothome.WarehouseSummary {
			var items []bothome.WarehouseSummary
			if props.Templates != nil {
				items = props.Templates.Get()
			}
			return filterWarehouseSummaries(items, searchSig.Get())
		}, nil)

		kit.DialogHeader(t, icons.Inbox, t.T(i18n.KeyWarehouseTitle), t.T(i18n.KeyCommonClose), closeModal)

		searchBg := kit.Color(p.Raw.Background)
		if p.Raw.IsLight {
			searchBg = kit.ElevatedSurface(p)
		}
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(0, 10),
			s.Height(kit.ControlHeight),
			s.Radius(kit.RadiusMD),
			s.Background(searchBg),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.FocusWithin(s.BorderColor(kit.AccentFill(p))),
			s.NoShrink(true),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Search, 15)
			})
			in := ui.TextInput(searchSig).Placeholder(t.T(i18n.KeyWarehouseSearch))
			in.Label(t.T(i18n.KeyWarehouseSearch)).FocusRing(false).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.Grow(1),
				s.MinWidth(0),
				s.Background(s.Transparent),
				s.TextColor(kit.Color(p.TextMain)),
				s.BorderWidth(0),
			)
			in.OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyEscape && k.Mods == 0 {
					closeModal()
					return true
				}
				return false
			})
			in.AutoFocus()
		})

		ui.Column().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.Shrink(1),
			s.MinHeight(0),
			s.MaxHeight(420),
			s.Overflow(s.Scroll),
			s.Gap(8),
		).Children(func() {
			ui.Dynamic(func() {
				matched := matchedMemo.Get()
				if len(matched) == 0 {
					kit.EmptyState(kit.EmptyStateProps{
						Tokens:   t,
						Icon:     icons.Inbox,
						Title:    t.T(i18n.KeyWarehouseEmpty),
						Centered: true,
					})
					return
				}
				for _, tpl := range matched {
					renderWarehouseSummaryCard(t, sep, tpl, closeModal, props)
				}
			})
		})

		kit.DialogFooter(t, func() {
			ui.Dynamic(func() {
				matched := matchedMemo.Get()
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    strconv.Itoa(len(matched)),
					Tone:    kit.BadgeMuted,
					Tabular: true,
					Label:   "Matching templates",
				})
			})
		}, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonClose),
				Label:   t.T(i18n.KeyCommonClose),
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
		})
	})
}

func renderWarehouseSummaryCard(
	t kit.Tokens,
	sep float32,
	tpl bothome.WarehouseSummary,
	closeModal func(),
	props WarehousePickerProps,
) {
	p := t.Palette
	item := tpl
	builtin := isBuiltinWarehouseScope(item.Scope)
	cardBg := kit.Color(p.Raw.Background)
	if p.Raw.IsLight {
		cardBg = kit.Color(p.Surface1)
	}

	ui.Column().Role(ui.RoleGroup).Label("Template "+item.Name).Style(
		s.Width(s.Fill),
		s.Padding(10, 12),
		s.Gap(6),
		s.Radius(kit.RadiusMD),
		s.Background(cardBg),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Text(item.Name).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
				)
				scopeText := t.T(i18n.KeyWarehouseCustom)
				scopeTone := kit.BadgeAccent
				if builtin {
					scopeText = t.T(i18n.KeyWarehouseBuiltin)
					scopeTone = kit.BadgeMuted
				}
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   scopeText,
					Tone:   scopeTone,
				})
			})
			ui.Text(item.ID).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
				s.NoShrink(true),
			)
		})

		if desc := strings.TrimSpace(item.Description); desc != "" {
			ui.Text(desc).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
			if len(item.Tags) > 0 {
				ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(4)).Children(func() {
					for _, tag := range item.Tags {
						clean := strings.TrimSpace(tag)
						if clean == "" {
							continue
						}
						kit.Badge(kit.BadgeProps{
							Tokens: t,
							Text:   clean,
							Tone:   kit.BadgeMuted,
						})
					}
				})
			}

			ui.Spacer()

			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
				if !builtin && props.OnDelete != nil {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyWarehouseDelete),
						Label:    t.T(i18n.KeyWarehouseDelete) + " " + item.ID,
						Tooltip:  t.T(i18n.KeyWarehouseDelete),
						Icon:     icons.Trash,
						IconSize: kit.IconSizeMicro,
						Variant:  kit.ButtonDanger,
						Compact:  true,
						OnClick: func() {
							props.OnDelete(item.ID)
						},
					})
				}
				if props.OnOpenCanvas != nil {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyWarehouseOpenCanvas),
						Label:    t.T(i18n.KeyWarehouseOpenCanvas),
						Icon:     icons.FileEdit,
						IconSize: kit.IconSizeMicro,
						Variant:  kit.ButtonSecondary,
						Compact:  true,
						OnClick: func() {
							closeModal()
							props.OnOpenCanvas(item.ID)
						},
					})
				}
				if props.OnPinBoard != nil {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyWarehousePinBoard),
						Label:    t.T(i18n.KeyWarehousePinBoard),
						Icon:     icons.Pin,
						IconSize: kit.IconSizeMicro,
						Variant:  kit.ButtonPrimary,
						Compact:  true,
						OnClick: func() {
							closeModal()
							props.OnPinBoard(item.ID)
						},
					})
				}
			})
		})
	})
}

// RenderSaveWarehouseDialog mounts a reusable modal form to save an OpenUI view into the Warehouse.
func RenderSaveWarehouseDialog(props SaveWarehouseProps) {
	if props.Open == nil {
		return
	}
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette

	closeModal := func() {
		props.Open.Set(false)
		if props.OnClose != nil {
			props.OnClose()
		}
	}

	ui.DialogBase(props.Open, func(backdrop, panel ui.Element) {
		kit.StyleDialog(t, backdrop, panel, t.T(i18n.KeyWarehouseSaveTitle), 480)
		backdrop.Style(s.ZIndex(62))
		panel.Style(s.Shrink(1), s.MinHeight(0))

		draft := resolveSaveWarehouseDraft(props)
		idSig := ui.NewSignal(draft.ID).OwnedWrite()
		nameSig := ui.NewSignal(draft.Name).OwnedWrite()
		descSig := ui.NewSignal(draft.Description).OwnedWrite()
		tagsSig := ui.NewSignal(strings.Join(draft.Tags, ", ")).OwnedWrite()
		errSig := ui.NewSignal("").OwnedWrite()

		submit := func() {
			name := strings.TrimSpace(nameSig.Peek())
			if name == "" {
				errSig.Set(t.T(i18n.KeyChatOpenuiValRequired))
				return
			}
			errSig.Set("")
			id := strings.TrimSpace(idSig.Peek())
			desc := strings.TrimSpace(descSig.Peek())
			tags := parseWarehouseTags(tagsSig.Peek())
			src := draft.OpenUISource
			closeModal()
			if props.OnSubmit != nil {
				props.OnSubmit(id, name, desc, tags, src)
			}
		}

		onFieldKey := func(k ui.TextKey) bool {
			if k.Mods != 0 {
				return false
			}
			switch k.Key {
			case ui.KeyEnter:
				submit()
				return true
			case ui.KeyEscape:
				closeModal()
				return true
			default:
				return false
			}
		}

		kit.DialogHeader(t, icons.Inbox, t.T(i18n.KeyWarehouseSaveTitle), t.T(i18n.KeyCommonClose), closeModal)

		ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyWarehouseFieldName))
				in := ui.TextInput(nameSig).OnTextKey(onFieldKey)
				in.Label("Warehouse template name").Style(kit.InputAttrs(t)...)
				in.AutoFocus()
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyWarehouseFieldID))
				in := ui.TextInput(idSig).Placeholder("live-train-monitor").OnTextKey(onFieldKey)
				in.Label("Warehouse template ID").Style(
					kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...,
				)
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyWarehouseFieldDesc))
				in := ui.TextInput(descSig).OnTextKey(onFieldKey)
				in.Label("Warehouse template description").Style(kit.InputAttrs(t)...)
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyWarehouseFieldTags))
				in := ui.TextInput(tagsSig).Placeholder("live, monitor").OnTextKey(onFieldKey)
				in.Label("Warehouse template tags").Style(kit.InputAttrs(t)...)
			})

			ui.Show(func() bool { return errSig.Get() != "" }, func() {
				ui.Text(errSig.Get).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.StatusError)),
				)
			})
		})

		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   t.T(i18n.KeyCommonCancel),
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonSave),
				Label:   t.T(i18n.KeyCommonSave),
				Variant: kit.ButtonPrimary,
				OnClick: submit,
			})
		})
	})
}

func resolveSaveWarehouseDraft(props SaveWarehouseProps) SaveWarehouseDraft {
	draft := SaveWarehouseDraft{
		ID:           strings.TrimSpace(props.InitialID),
		Name:         strings.TrimSpace(props.InitialName),
		Description:  strings.TrimSpace(props.InitialDesc),
		Tags:         props.InitialTags,
		OpenUISource: props.OpenUISource,
	}
	if props.Draft != nil {
		d := props.Draft.Peek()
		if v := strings.TrimSpace(d.ID); v != "" {
			draft.ID = v
		}
		if v := strings.TrimSpace(d.Name); v != "" {
			draft.Name = v
		}
		if v := strings.TrimSpace(d.Description); v != "" {
			draft.Description = v
		}
		if len(d.Tags) > 0 {
			draft.Tags = d.Tags
		}
		if d.OpenUISource != "" {
			draft.OpenUISource = d.OpenUISource
		}
	}
	return draft
}

func filterWarehouseSummaries(items []bothome.WarehouseSummary, query string) []bothome.WarehouseSummary {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return items
	}
	out := make([]bothome.WarehouseSummary, 0, len(items))
	for _, item := range items {
		if matchesWarehouseSummary(item, q) {
			out = append(out, item)
		}
	}
	return out
}

func matchesWarehouseSummary(item bothome.WarehouseSummary, q string) bool {
	if strings.Contains(strings.ToLower(item.ID), q) ||
		strings.Contains(strings.ToLower(item.Name), q) ||
		strings.Contains(strings.ToLower(item.Description), q) ||
		strings.Contains(strings.ToLower(item.DataDescription), q) {
		return true
	}
	for _, tag := range item.Tags {
		if strings.Contains(strings.ToLower(tag), q) {
			return true
		}
	}
	return false
}

func isBuiltinWarehouseScope(scope string) bool {
	return strings.EqualFold(strings.TrimSpace(scope), "builtin")
}

func parseWarehouseTags(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	normalized := strings.ReplaceAll(raw, "，", ",")
	parts := strings.Split(normalized, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		clean := strings.TrimSpace(part)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
