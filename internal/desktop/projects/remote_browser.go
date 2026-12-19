package projects

import (
	"strings"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	coreprojects "github.com/Rycen7822/NeoWarp/internal/projects"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type dlgChipVariant uint8

const (
	dlgChipNeutral dlgChipVariant = iota
	dlgChipActive
	dlgChipPrimary
	dlgChipDanger
)

func dlgChipTone(selected bool) dlgChipVariant {
	if selected {
		return dlgChipActive
	}
	return dlgChipNeutral
}

func dlgChip(t kit.Tokens, label, accessLabel string, variant dlgChipVariant, onClick func()) ui.Element {
	return dlgChipWithIcon(t, "", label, accessLabel, variant, onClick)
}

func dlgChipWithIcon(
	t kit.Tokens,
	iconName, label, accessLabel string,
	variant dlgChipVariant,
	onClick func(),
) ui.Element {
	p := t.Palette
	r := t.Ruler
	bg := p.Surface2
	fg := p.TextMain
	border := p.Outline
	hoverBg := p.Surface3
	switch variant {
	case dlgChipActive:
		bg = p.AccentOverlay
		fg = p.TextMain
		border = p.Raw.Accent
	case dlgChipPrimary:
		bg = p.Raw.Accent
		fg = p.AccentText
		border = p.Raw.Accent
		hoverBg = p.Raw.Accent
	case dlgChipDanger:
		fg = p.StatusError
		border = p.StatusError
	}
	if strings.TrimSpace(accessLabel) == "" {
		accessLabel = label
	}
	btn := ui.Row().Role(ui.RoleButton).Label(accessLabel).Focusable().Style(
		s.Align(s.Center),
		s.Gap(5),
		s.Padding(4, 9),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(bg)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(border)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(hoverBg))),
		s.NoShrink(true),
	)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(kit.Color(fg)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 13)
			})
		}
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
	return btn
}

func dlgSectionLabel(t kit.Tokens, text string) {
	ui.Text(text).Style(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.CompactFontSize(t.UIFont)),
		s.FontWeight(s.Medium),
		s.TextColor(kit.Color(t.Palette.TextSub)),
	)
}

func dlgInputAttrs(t kit.Tokens) []s.Attr {
	p := t.Palette
	r := t.Ruler
	return []s.Attr{
		kit.ApplyUIFont(t.UIFont),
		s.Width(s.Fill),
		s.Padding(5, 8),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Raw.Background)),
		s.TextColor(kit.Color(p.TextMain)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	}
}

func dlgCardAttrs(t kit.Tokens, extra ...s.Attr) []s.Attr {
	p := t.Palette
	r := t.Ruler
	attrs := make([]s.Attr, 0, 5+len(extra))
	attrs = append(attrs,
		s.Width(s.Fill),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface2)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	)
	return append(attrs, extra...)
}

func dlgErrorBanner(t kit.Tokens, msg string) {
	if strings.TrimSpace(msg) == "" {
		return
	}
	p := t.Palette
	r := t.Ruler
	ui.Row().Role(ui.RoleAlert).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(6, 8),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface2)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.StatusError)),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.StatusError)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Error, 14)
		})
		ui.Text(msg).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.StatusError)),
			s.Grow(1),
		)
	})
}

func dlgStyleBackdropAndPanel(t kit.Tokens, backdrop, panel ui.Element, label string, width float32) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)
	if pad < 8 {
		pad = 8
	}
	backdrop.Style(
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(20),
		s.Background(kit.Color(p.UnfocusedHeaderDim)),
	)
	panel.Label(label).Style(
		s.Width(width),
		s.MaxWidth(s.Percent(92)),
		s.MaxHeight(s.Percent(90)),
		s.Overflow(s.Clip),
		s.Padding(pad*1.25),
		s.Gap(8),
		s.Radius(pad),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	)
}

func dlgHeader(t kit.Tokens, iconName, title, closeLabel string, onClose func()) {
	p := t.Palette
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 16)
			})
		}
		ui.Text(title).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)
		ui.Spacer()
		kit.IconButton(kit.IconButtonProps{
			Tokens:  t,
			Label:   closeLabel,
			Tooltip: "Close",
			OnClick: onClose,
			Content: func() { icons.Render(icons.Close, 14) },
		})
	})
}

func dlgEnvList(snap rpcv1.CatalogSnapshot) []rpcv1.Environment {
	if len(snap.Environments) > 0 {
		return snap.Environments
	}
	return []rpcv1.Environment{{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal}}
}

func dlgEnvByID(envs []rpcv1.Environment, envID string) rpcv1.Environment {
	for _, env := range envs {
		if env.ID == envID {
			return env
		}
	}
	if len(envs) > 0 {
		return envs[0]
	}
	return rpcv1.Environment{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal}
}

func dlgEnvChipLabel(env rpcv1.Environment) string {
	lbl := EnvBadgeLabel(env)
	switch env.Kind {
	case coreprojects.EnvKindWSL:
		return "WSL: " + lbl
	case coreprojects.EnvKindSSH:
		return "SSH: " + lbl
	default:
		return lbl
	}
}

func dlgRefreshEnvironments(props Props, onDone func(error)) {
	if props.Actions.ListEnvironments == nil {
		if onDone != nil {
			onDone(nil)
		}
		return
	}
	props.Actions.ListEnvironments(func(res rpcv1.EnvListResult, err error) {
		if err == nil && props.State != nil {
			props.State.SetSSHCandidates(res.SSHConfigCandidates)
			if len(res.Environments) > 0 {
				snap := props.State.Catalog.Peek()
				snap.Environments = res.Environments
				props.State.SetCatalog(snap)
			}
		}
		if onDone != nil {
			onDone(err)
		}
	})
}

type remoteBrowserProps struct {
	Tokens     kit.Tokens
	EnvID      *ui.Signal[string]
	BrowseDir  func(envID, dirPath string, cb func(rpcv1.EnvBrowseDirResult, error))
	ButtonText string
	OnSelect   func(selectedPath string)
}

type dirCrumb struct {
	Label string
	Path  string
}

func splitDirCrumbs(raw string) []dirCrumb {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if !strings.HasPrefix(trimmed, "/") {
		return []dirCrumb{{Label: trimmed, Path: trimmed}}
	}
	crumbs := []dirCrumb{{Label: "/", Path: "/"}}
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	cur := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		cur += "/" + part
		crumbs = append(crumbs, dirCrumb{Label: part, Path: cur})
	}
	return crumbs
}

func renderRemoteDirBrowser(t kit.Tokens, props remoteBrowserProps) {
	p := t.Palette
	r := t.Ruler
	btnText := strings.TrimSpace(props.ButtonText)
	if btnText == "" {
		btnText = "Select this folder"
	}

	pathInput := ui.NewSignal("~").OwnedWrite()
	currentPath := ui.NewSignal("").OwnedWrite()
	parentPath := ui.NewSignal("").OwnedWrite()
	entries := ui.NewSignalFunc([]rpcv1.DirEntry(nil), nil).OwnedWrite()
	loading := ui.NewSignal(false).OwnedWrite()
	errText := ui.NewSignal("").OwnedWrite()

	var reqGen atomic.Int64
	var closed atomic.Bool
	ui.OnCleanup(func() { closed.Store(true) })

	loadDir := func(targetEnv, targetPath string) {
		if closed.Load() {
			return
		}
		if props.BrowseDir == nil {
			errText.Set("Remote directory browsing is unavailable.")
			return
		}
		gen := reqGen.Add(1)
		loading.Set(true)
		errText.Set("")
		props.BrowseDir(targetEnv, targetPath, func(res rpcv1.EnvBrowseDirResult, err error) {
			if closed.Load() || reqGen.Load() != gen {
				return
			}
			loading.Set(false)
			if err != nil {
				errText.Set(err.Error())
				return
			}
			dirs := make([]rpcv1.DirEntry, 0, len(res.Entries))
			for _, ent := range res.Entries {
				if ent.IsDir {
					dirs = append(dirs, ent)
				}
			}
			currentPath.Set(res.Path)
			pathInput.Set(res.Path)
			parentPath.Set(res.Parent)
			entries.Set(dirs)
		})
	}

	lastEnv := ""
	if initEnv := strings.TrimSpace(props.EnvID.Peek()); initEnv != "" {
		lastEnv = initEnv
		loadDir(initEnv, "")
	}
	ui.Watch(props.EnvID.Get, func(envID, _ string) {
		trimmed := strings.TrimSpace(envID)
		if trimmed != "" && trimmed != lastEnv {
			lastEnv = trimmed
			loadDir(trimmed, "")
		}
	})

	ui.Column().Role(ui.RoleGroup).Label("Remote directory browser").Style(
		dlgCardAttrs(t, s.Padding(8), s.Gap(6))...,
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			in := ui.TextInput(pathInput).Placeholder("/home/user/projects")
			in.Label("Remote directory path")
			in.Style(append(dlgInputAttrs(t), s.Grow(1))...)
			in.OnTextKey(func(k ui.TextKey) bool {
				if k.Mods == 0 && k.Key == ui.KeyEnter {
					loadDir(props.EnvID.Peek(), strings.TrimSpace(pathInput.Peek()))
					return true
				}
				return false
			})
			dlgChip(t, "Go", "Open remote directory path", dlgChipNeutral, func() {
				loadDir(props.EnvID.Peek(), strings.TrimSpace(pathInput.Peek()))
			})
			dlgChip(t, "Up", "Go to parent directory", dlgChipNeutral, func() {
				if par := strings.TrimSpace(parentPath.Peek()); par != "" {
					loadDir(props.EnvID.Peek(), par)
				}
			})
		})

		ui.Dynamic(func() {
			cur := currentPath.Get()
			crumbs := splitDirCrumbs(cur)
			if len(crumbs) == 0 {
				return
			}
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(2)).Children(func() {
				for idx, c := range crumbs {
					crumb := c
					if idx > 1 {
						ui.Text("/").Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextHint)),
						)
					}
					btn := ui.Box().Role(ui.RoleButton).Label("Breadcrumb "+crumb.Path).Focusable().Style(
						s.Padding(2, 5),
						s.Radius(float32(r.ControlRadius)),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.Surface3))),
					).OnClick(func() {
						loadDir(props.EnvID.Peek(), crumb.Path)
					})
					btn.Children(func() {
						ui.Text(crumb.Label).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
				}
			})
		})

		ui.Dynamic(func() {
			if msg := errText.Get(); msg != "" {
				dlgErrorBanner(t, msg)
			}
			isLoading := loading.Get()
			cur := currentPath.Get()
			par := parentPath.Get()
			dirs := entries.Get()

			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(180),
				s.Overflow(s.Scroll),
				s.Gap(2),
				s.Padding(4),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				if isLoading {
					ui.Text("Loading directories...").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
						s.Padding(6),
					)
					return
				}
				if par != "" && par != cur {
					renderRemoteDirRow(t, "..", "Parent directory", func() {
						loadDir(props.EnvID.Peek(), par)
					})
				}
				if len(dirs) == 0 {
					ui.Text("No subdirectories").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextHint)),
						s.Padding(6),
					)
					return
				}
				for _, ent := range dirs {
					item := ent
					renderRemoteDirRow(t, item.Name, "Open folder "+item.Name, func() {
						loadDir(props.EnvID.Peek(), item.Path)
					})
				}
			})
		})

		ui.Dynamic(func() {
			cur := strings.TrimSpace(currentPath.Get())
			typed := strings.TrimSpace(pathInput.Get())
			target := cur
			if target == "" {
				target = typed
			}
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Text(target).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.Grow(1),
					s.NoWrap(true),
					s.Overflow(s.Clip),
				)
				dlgChip(t, btnText, btnText, dlgChipPrimary, func() {
					chosen := strings.TrimSpace(currentPath.Peek())
					if chosen == "" {
						chosen = strings.TrimSpace(pathInput.Peek())
					}
					if chosen == "" {
						errText.Set("Enter or select a remote directory first.")
						return
					}
					if props.OnSelect != nil {
						props.OnSelect(chosen)
					}
				})
			})
		})
	})
}

func renderRemoteDirRow(t kit.Tokens, name, accessLabel string, onClick func()) {
	p := t.Palette
	r := t.Ruler
	row := ui.Row().Role(ui.RoleButton).Label(accessLabel).Focusable().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 6),
		s.Radius(float32(r.ControlRadius)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface2))),
	).OnClick(onClick)
	row.Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Folder, 14)
		})
		ui.Text(name).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.NoWrap(true),
		)
	})
}
