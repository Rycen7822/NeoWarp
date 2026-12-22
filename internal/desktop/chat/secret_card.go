package chat

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// SecretCardProps configures RenderSecretRequestCard for masked secret input
// that routes directly to a secure callback without touching transcript rows.
type SecretCardProps struct {
	Tokens   kit.Tokens
	Request  *SecretRequest
	OnSubmit func(key, value, scope string)
	OnCancel func(key string)
}

func resolveSecretScope(in SecretScope) SecretScope {
	switch in {
	case SecretScopeOnce, SecretScopeSession, SecretScopeBot:
		return in
	default:
		return SecretScopeOnce
	}
}

// RenderSecretRequestCard renders a masked credential input card with
// retention scope selection (once, session, bot) and secure submission.
func RenderSecretRequestCard(props SecretCardProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	ct := resolveChatTokens(t, DefaultFontScale)
	req := props.Request
	if req == nil {
		return ui.Box()
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(req.Key)
	}
	if title == "" {
		title = t.T(i18n.KeyChatSecretSubmit)
	}
	placeholder := strings.TrimSpace(req.Placeholder)
	if placeholder == "" {
		placeholder = req.Key
	}

	secretVal := ui.NewSignal("")
	masked := ui.NewSignal(true)
	scope := ui.NewSignal(resolveSecretScope(req.DefaultScope))

	submit := func() {
		val := secretVal.Peek()
		if strings.TrimSpace(val) == "" {
			return
		}
		chosen := string(scope.Peek())
		secretVal.Set("")
		if props.OnSubmit != nil {
			props.OnSubmit(req.Key, val, chosen)
		}
	}

	cancel := func() {
		secretVal.Set("")
		if props.OnCancel != nil {
			props.OnCancel(req.Key)
		}
	}

	card := ui.Column().Role(ui.RoleForm).Label("Secret request "+title).Style(
		s.Width(s.Fill),
		s.Gap(10),
		s.Padding(12, 14),
		s.Radius(ChatRadiusMD),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineStrong),
	)

	card.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Box().Style(s.TextColor(ct.WarnInk), s.NoShrink(true)).Children(func() {
				icons.Render(icons.ShieldAlert, 16)
			})
			ui.Text(title).Style(
				ct.sansStyle(ct.BodySize, s.Semibold),
				s.TextColor(ct.StrongInk),
				s.Grow(1),
				s.MinWidth(0),
			)
			if strings.TrimSpace(req.Key) != "" {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   req.Key,
					Tone:   kit.BadgeMuted,
				})
			}
		})

		if desc := strings.TrimSpace(req.Description); desc != "" {
			ui.Text(desc).Style(
				ct.sansStyle(ct.UISize, s.Regular),
				s.TextColor(ct.MutedInk),
				s.Width(s.Fill),
			)
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			input := ui.TextInputBase(secretVal).
				Password(masked).
				Placeholder(placeholder).
				OnSubmit(submit)
			input.Label("Secret value "+req.Key).Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Height(kit.ControlHeightCompact),
				s.Padding(4, 10),
				s.Radius(kit.RadiusSM),
				s.Background(ct.CanvasBG),
				s.BorderWidth(ct.BorderWidth),
				s.BorderColor(ct.HairlineStrong),
				ct.monoStyle(ct.CodeSize),
				s.TextColor(ct.StrongInk),
			)
			chatGhostIconButton(
				ct,
				icons.Eye,
				t.T(i18n.KeyChatShow),
				t.T(i18n.KeyChatShow),
				func() {
					masked.Set(!masked.Peek())
				},
				s.Dynamic(func() s.Attr {
					if !masked.Get() {
						return s.Of(s.Background(ct.ActiveBG), s.TextColor(ct.StrongInk))
					}
					return s.Of()
				}),
			)
		})

		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(6)).Children(func() {
			scopes := []struct {
				val   SecretScope
				label string
			}{
				{SecretScopeOnce, t.T(i18n.KeyChatSecretScopeOnce)},
				{SecretScopeSession, t.T(i18n.KeyChatSecretScopeSession)},
				{SecretScopeBot, t.T(i18n.KeyChatSecretScopeBot)},
			}
			for _, item := range scopes {
				opt := item
				btn := ui.ButtonBase().Label(opt.label).Style(
					s.Height(26),
					s.Padding(0, 10),
					s.Radius(kit.RadiusSM),
					s.BorderWidth(ct.BorderWidth),
					s.Cursor(s.CursorPointer),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Dynamic(func() s.Attr {
						if scope.Get() == opt.val {
							return s.Of(
								s.Background(ct.ActiveBG),
								s.BorderColor(ct.LinkInk),
								s.TextColor(ct.StrongInk),
							)
						}
						return s.Of(
							s.Background(ct.CanvasBG),
							s.BorderColor(ct.HairlineSubtle),
							s.TextColor(ct.MutedInk),
						)
					}),
				)
				btn.OnClick(func() {
					scope.Set(opt.val)
				})
				btn.Children(func() {
					ui.Text(opt.label).Style(ct.sansStyle(ct.CaptionSize, s.Medium), s.NoWrap(true))
				})
			}
		})

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text(t.T(i18n.KeyChatSecretHint)).Style(
				ct.sansStyle(ct.CaptionSize, s.Regular),
				s.TextColor(ct.HintInk),
				s.Grow(1),
				s.MinWidth(0),
			)
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyChatDecline),
				Label:   t.T(i18n.KeyChatDecline),
				Variant: kit.ButtonGhost,
				Compact: true,
				OnClick: cancel,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyChatSecretSubmit),
				Label:   t.T(i18n.KeyChatSecretSubmit),
				Variant: kit.ButtonPrimary,
				Compact: true,
				OnClick: submit,
			})
		})
	})

	return card
}
