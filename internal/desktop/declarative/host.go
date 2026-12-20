package declarative

import (
	"fmt"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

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
				title = t.L("Declarative View", "声明式视图")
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
						Text:   statusDisplayLabel(t, status),
						Tone:   tone,
						Label:  "View status " + string(status),
					})
				}
				if props.OnClose != nil {
					kit.CloseButton(t, "Close view", kit.IconButtonStandard, props.OnClose)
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

		accentBorder := p.StatusWarning
		iconName := icons.Warning
		tone := kit.BadgeWarning
		if status == viewsv1.StatusCrashed {
			accentBorder = p.StatusError
			iconName = icons.Error
			tone = kit.BadgeError
		}

		iconFg := theme.ForegroundColorWithMinimumContrast(accentBorder, p.Surface2, theme.MinContrastText)
		renderHostBanner(t, true, "Degraded view banner", p.Surface2, accentBorder, func() {
			ui.Row().Style(
				s.Align(s.Center),
				s.TextColor(kit.Color(iconFg)),
				s.NoShrink(true),
			).Children(func() {
				icons.Render(iconName, 14)
			})

			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   statusDisplayLabel(t, status),
				Tone:   tone,
			})

			reason := localizedDegradedReason(t, fb.Reason)
			ui.Text(reason).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
			)

			if fb.CanRetry {
				renderActionButton(t, t.L("Retry", "重试"), "Retry view", false, ctrl.TriggerRetry)
			}
			if fb.CanForceStop {
				renderButton(t, t.L("Force Stop", "强制停止"), "Force stop plugin", buttonDanger, ctrl.TriggerForceStop)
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

		renderHostBanner(t, false, "Local draft conflict banner", p.Surface1, p.StatusWarning, func() {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   t.L("Draft Protected", "草稿已保护"),
				Tone:   kit.BadgeWarning,
			})
			msg := t.Lf(
				"Remote update r%d deferred to protect local draft",
				"已暂缓远程更新 r%d 以保护本地草稿",
				pending.Patch.Revision,
			)
			ui.Text(msg).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
			)
			renderActionButton(t, t.L("Keep Local", "保留本地"), "Keep local draft", false, ctrl.KeepLocalDraft)
			renderActionButton(t, t.L("Apply Remote", "应用远程"), "Apply remote update", true, func() {
				_ = ctrl.AcceptPendingRemoteUpdate()
			})
		})
	})
}

func renderHostBanner(
	t kit.Tokens,
	isAlert bool,
	label string,
	bg, borderColor theme.RGBA,
	body func(),
) {
	r := t.Ruler
	padV := float32(r.PanelRadius)
	padH := float32(r.PanelRadius) * 2
	role := ui.RoleStatus
	if isAlert {
		role = ui.RoleAlert
	}
	ui.Row().Role(role).Label(label).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(padV),
		s.Padding(padV, padH),
		s.Background(kit.Color(bg)),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(borderColor).Alpha(0.65)),
		s.NoShrink(true),
	).Children(body)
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
				ui.Box().Style(s.Width(s.Fill), s.Padding(32, 0, 0, 0)).Children(func() {
					kit.EmptyState(kit.EmptyStateProps{
						Tokens:      t,
						Icon:        icons.Project,
						Title:       t.L("No active view", "当前无活动视图"),
						Description: t.L("Waiting for a plugin or agent to open a declarative view.", "等待插件或智能体打开声明式视图。"),
						Centered:    true,
					})
				})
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

func localizedDegradedReason(t kit.Tokens, reason string) string {
	switch reason {
	case "":
		return t.L("Showing frozen last known valid snapshot", "正在显示最后一次已知的有效冻结快照")
	case "Plugin view timed out; showing last known valid snapshot":
		return t.L(reason, "插件视图已超时；正在显示最后一次已知的有效快照")
	case "Plugin process crashed; showing last known valid snapshot":
		return t.L(reason, "插件进程已崩溃；正在显示最后一次已知的有效快照")
	case "Plugin view degraded; showing last known valid snapshot":
		return t.L(reason, "插件视图已降级；正在显示最后一次已知的有效快照")
	default:
		return reason
	}
}

func statusDisplayLabel(t kit.Tokens, status viewsv1.ViewStatus) string {
	switch status {
	case viewsv1.StatusTimedOut:
		return t.L("Timed Out", "已超时")
	case viewsv1.StatusCrashed:
		return t.L("Crashed", "已崩溃")
	case viewsv1.StatusDegraded:
		return t.L("Degraded", "已降级")
	default:
		return t.L("Ready", "就绪")
	}
}

type buttonVariant uint8

const (
	buttonDefault buttonVariant = iota
	buttonPrimary
	buttonDanger
)

func renderActionButton(t kit.Tokens, text, label string, primary bool, onClick func()) {
	variant := buttonDefault
	if primary {
		variant = buttonPrimary
	}
	renderButton(t, text, label, variant, onClick)
}

func renderCompactActionButton(t kit.Tokens, text, label string, onClick func()) {
	kit.Button(kit.ButtonProps{
		Tokens:  t,
		Text:    text,
		Label:   label,
		Variant: kit.ButtonSecondary,
		Compact: true,
		OnClick: onClick,
	})
}

func renderButton(t kit.Tokens, text, label string, variant buttonVariant, onClick func()) {
	v := kit.ButtonSecondary
	switch variant {
	case buttonPrimary:
		v = kit.ButtonPrimary
	case buttonDanger:
		v = kit.ButtonDanger
	}
	kit.Button(kit.ButtonProps{
		Tokens:  t,
		Text:    text,
		Label:   label,
		Variant: v,
		OnClick: onClick,
	})
}
