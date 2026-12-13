package declarative

import (
	"fmt"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// HostViewProps configures the native declarative view host panel.
type HostViewProps struct {
	Controller *ViewController
	Registry   *Registry
	Label      string
	OnClose    func()
}

// HostView renders a complete native declarative view container featuring:
//   - Fixed-height kit.PanelHeader with view title, kind badge, tabular revision
//     counter, and status badge.
//   - Degraded / TimedOut / Crashed banner with explicit Retry and ForceStop
//     buttons while preserving the frozen last known valid static snapshot.
//   - Local draft conflict banner when an incoming remote patch was blocked
//     from clobbering Go-owned Form/Editor user input.
//   - Dispatched native body for any of the 8 protocol/viewsv1 view kinds.
func HostView(props HostViewProps) ui.Element {
	ctrl := props.Controller
	if ctrl == nil {
		ctrl = NewViewController(kit.Tokens{}, HostCallbacks{})
	}
	reg := props.Registry
	if reg == nil {
		reg = DefaultRegistry()
	}

	label := props.Label
	if label == "" {
		label = "Declarative View Host"
	}

	root := ui.Column().Label(label).Style(s.Dynamic(func() s.Attr {
		_ = ctrl.renderTick.Get()
		t := ctrl.Tokens()
		p := t.Palette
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
		renderHostHeader(ctrl, props)
		renderDegradedBanner(ctrl)
		renderDraftConflictBanner(ctrl)
		renderHostBody(ctrl, reg)
	})

	return root
}

func renderHostHeader(ctrl *ViewController, props HostViewProps) {
	ui.Dynamic(func() {
		_ = ctrl.renderTick.Get()
		t := ctrl.Tokens()
		env := ctrl.Envelope()
		status := ctrl.Status()

		title := env.Title
		if title == "" {
			if env.ViewID != "" {
				title = env.ViewID
			} else {
				title = "Declarative View"
			}
		}

		kit.PanelHeader(kit.PanelHeaderProps{
			Tokens: t,
			Title:  title,
			Label:  "Declarative View Header",
			Actions: func() {
				if env.Kind.Valid() {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   string(env.Kind),
						Tone:   kit.BadgeMuted,
						Label:  "View kind " + string(env.Kind),
					})
				}
				if env.Revision > 0 {
					kit.Badge(kit.BadgeProps{
						Tokens:  t,
						Text:    fmt.Sprintf("r%d", env.Revision),
						Tone:    kit.BadgeNeutral,
						Tabular: true,
						Label:   fmt.Sprintf("Revision %d", env.Revision),
					})
				}
				if status != viewsv1.StatusReady {
					tone := kit.BadgeWarning
					if status == viewsv1.StatusCrashed {
						tone = kit.BadgeError
					}
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   statusDisplayLabel(status),
						Tone:   tone,
						Label:  "View status " + string(status),
					})
				}
				if props.OnClose != nil {
					renderCompactIconButton(t, "Close view", icons.Close, props.OnClose)
				}
			},
		})
	})
}

func renderDegradedBanner(ctrl *ViewController) {
	ui.Dynamic(func() {
		_ = ctrl.renderTick.Get()
		status := ctrl.Status()
		if status == viewsv1.StatusReady {
			return
		}
		fb := ctrl.FallbackControls()
		t := ctrl.Tokens()
		p := t.Palette
		r := t.Ruler

		accentBorder := p.StatusWarning
		iconName := icons.Warning
		tone := kit.BadgeWarning
		if status == viewsv1.StatusCrashed {
			accentBorder = p.StatusError
			iconName = icons.Error
			tone = kit.BadgeError
		}

		padV := float32(r.PanelRadius)
		padH := float32(r.PanelRadius) * 2
		banner := ui.Row().Role(ui.RoleAlert).Label("Degraded view banner").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(float32(r.PanelRadius)),
			s.Padding(padV, padH),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(accentBorder)),
			s.NoShrink(true),
		)
		banner.Children(func() {
			ui.Row().Style(
				s.Align(s.Center),
				s.TextColor(kit.Color(accentBorder)),
				s.NoShrink(true),
			).Children(func() {
				icons.Render(iconName, float32(r.IconGlyphSize))
			})

			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   statusDisplayLabel(status),
				Tone:   tone,
			})

			reason := fb.Reason
			if reason == "" {
				reason = "Showing frozen last known valid snapshot"
			}
			ui.Text(reason).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
			)

			if fb.CanRetry {
				renderActionButton(t, "Retry", "Retry view", false, ctrl.TriggerRetry)
			}
			if fb.CanForceStop {
				renderDangerButton(t, "Force Stop", "Force stop plugin", ctrl.TriggerForceStop)
			}
		})
	})
}

func renderDraftConflictBanner(ctrl *ViewController) {
	ui.Dynamic(func() {
		_ = ctrl.renderTick.Get()
		pending := ctrl.PendingRemoteUpdate()
		if pending == nil {
			return
		}
		t := ctrl.Tokens()
		p := t.Palette
		r := t.Ruler
		padV := float32(r.PanelRadius)
		padH := float32(r.PanelRadius) * 2

		banner := ui.Row().Role(ui.RoleStatus).Label("Local draft conflict banner").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(float32(r.PanelRadius)),
			s.Padding(padV, padH),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.StatusWarning)),
			s.NoShrink(true),
		)
		banner.Children(func() {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   "Draft Protected",
				Tone:   kit.BadgeWarning,
			})
			msg := fmt.Sprintf(
				"Remote update r%d deferred to protect local draft",
				pending.Patch.Revision,
			)
			ui.Text(msg).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
			)
			renderActionButton(t, "Keep Local", "Keep local draft", false, ctrl.KeepLocalDraft)
			renderActionButton(t, "Apply Remote", "Apply remote update", true, func() {
				_ = ctrl.AcceptPendingRemoteUpdate()
			})
		})
	})
}

func renderHostBody(ctrl *ViewController, reg *Registry) {
	ui.Column().Label("Declarative view body").Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Overflow(s.Scroll),
	).Children(func() {
		ui.Dynamic(func() {
			_ = ctrl.renderTick.Get()
			t := ctrl.Tokens()
			env := ctrl.Envelope()
			spec := ctrl.Spec()
			if !env.Kind.Valid() || spec == nil {
				renderMissingNotice(t, "Waiting for declarative view snapshot")
				return
			}
			rc := RenderContext{
				Controller: ctrl,
				Tokens:     t,
				Envelope:   env,
				Spec:       spec,
				Status:     ctrl.Status(),
				Frozen:     ctrl.Frozen(),
			}
			reg.Render(rc)
		})
	})
}

func statusDisplayLabel(status viewsv1.ViewStatus) string {
	switch status {
	case viewsv1.StatusTimedOut:
		return "Timed Out"
	case viewsv1.StatusCrashed:
		return "Crashed"
	case viewsv1.StatusDegraded:
		return "Degraded"
	default:
		return "Ready"
	}
}

func renderCompactIconButton(t kit.Tokens, label, iconName string, onClick func()) {
	r := t.Ruler
	p := t.Palette
	size := float32(r.IconButtonSize)
	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.Width(size),
			s.Height(size),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.TextColor(kit.Color(p.TextSub)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			s.Pressed(s.Background(kit.Color(p.Surface3))),
			s.NoShrink(true),
		).
		OnClick(onClick)
	btn.Children(func() {
		icons.Render(iconName, float32(r.IconGlyphSize))
	})
}

func renderActionButton(t kit.Tokens, text, label string, primary bool, onClick func()) {
	r := t.Ruler
	p := t.Palette
	bg := kit.Color(p.Surface1)
	border := kit.Color(p.Outline)
	fg := kit.Color(p.TextMain)
	hoverBg := kit.Color(p.Surface2)
	if primary {
		bg = kit.Color(p.Raw.Accent.Solid())
		border = kit.Color(p.Raw.Accent.Solid())
		fg = kit.Color(p.AccentText)
		hoverBg = kit.Color(p.AccentHover)
	}
	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.Height(float32(r.IconButtonSize)),
			s.Padding(0, float32(r.PanelRadius)+float32(r.ControlRadius)),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(bg),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(border),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(hoverBg)),
			s.NoShrink(true),
		).
		OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(fg),
			s.NoWrap(true),
		)
	})
}

func renderDangerButton(t kit.Tokens, text, label string, onClick func()) {
	r := t.Ruler
	p := t.Palette
	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.Height(float32(r.IconButtonSize)),
			s.Padding(0, float32(r.PanelRadius)+float32(r.ControlRadius)),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.StatusError)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
			s.NoShrink(true),
		).
		OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.StatusError)),
			s.NoWrap(true),
		)
	})
}
