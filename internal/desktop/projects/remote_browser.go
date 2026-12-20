package projects

import (
	"strings"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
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

func dlgChip(t kit.Tokens, label, accessLabel string, variant dlgChipVariant, onClick func()) ui.Element {
	v := kit.ButtonSecondary
	switch variant {
	case dlgChipPrimary, dlgChipActive:
		v = kit.ButtonPrimary
	case dlgChipDanger:
		v = kit.ButtonDanger
	}
	return kit.Button(kit.ButtonProps{
		Tokens:  t,
		Text:    label,
		Label:   accessLabel,
		Variant: v,
		OnClick: onClick,
	})
}

func dlgSectionLabel(t kit.Tokens, text string) {
	kit.FieldLabel(t, text)
}

func dlgInputAttrs(t kit.Tokens) []s.Attr {
	return kit.InputAttrs(t)
}

func dlgDivider(t kit.Tokens) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(1),
		s.Background(kit.Color(t.Palette.Outline)),
		s.NoShrink(true),
	)
}

func dlgCardAttrs(t kit.Tokens, extra ...s.Attr) []s.Attr {
	p := t.Palette
	attrs := make([]s.Attr, 0, 5+len(extra))
	attrs = append(attrs,
		s.Width(s.Fill),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.Surface2)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.Outline)),
	)
	return append(attrs, extra...)
}

func dlgErrorBanner(t kit.Tokens, msg string) {
	if strings.TrimSpace(msg) == "" {
		return
	}
	p := t.Palette
	base := p.Surface1
	if p.Raw.IsLight {
		base = p.Raw.Background
	}
	errBg := theme.WithOpacity(p.StatusError, 12)
	errFg := theme.ForegroundColorWithMinimumContrast(p.StatusError, theme.Blend(base, errBg), theme.MinContrastText)
	ui.Row().Role(ui.RoleAlert).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(8, 10),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(errBg)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.StatusError).Alpha(0.45)),
		kit.CollapseMotion(),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(errFg)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Error, kit.IconSizeControl)
		})
		ui.Text(msg).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(errFg)),
			s.Grow(1),
		)
	})
}

func dlgStyleBackdropAndPanel(t kit.Tokens, backdrop, panel ui.Element, label string, width float32) {
	kit.StyleDialog(t, backdrop, panel, label, width)
}

func dlgHeader(t kit.Tokens, iconName, title, closeLabel string, onClose func()) {
	kit.DialogHeader(t, iconName, title, closeLabel, onClose)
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
	Tokens      kit.Tokens
	EnvID       *ui.Signal[string]
	BrowseDir   func(envID, dirPath string, cb func(rpcv1.EnvBrowseDirResult, error))
	ButtonText  string
	ButtonLabel string
	OnSelect    func(selectedPath string)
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
	btnText := strings.TrimSpace(props.ButtonText)
	if btnText == "" {
		btnText = t.T(i18n.KeyProjectsSelectThisFolder)
	}
	btnLabel := strings.TrimSpace(props.ButtonLabel)
	if btnLabel == "" {
		btnLabel = btnText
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
			errText.Set(t.T(i18n.KeyProjectsRemoteDirectoryBrowsingIsUnavailable))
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
		dlgCardAttrs(t, s.Padding(10, 12), s.Gap(8))...,
	).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyProjectsRemotePath))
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
				in.AutoFocus()
				dlgChip(t, t.T(i18n.KeyProjectsGo), "Open remote directory path", dlgChipNeutral, func() {
					loadDir(props.EnvID.Peek(), strings.TrimSpace(pathInput.Peek()))
				})
				dlgChip(t, t.T(i18n.KeyProjectsUp), "Go to parent directory", dlgChipNeutral, func() {
					if par := strings.TrimSpace(parentPath.Peek()); par != "" {
						loadDir(props.EnvID.Peek(), par)
					}
				})
			})
		})

		ui.Dynamic(func() {
			cur := currentPath.Get()
			crumbs := splitDirCrumbs(cur)
			if len(crumbs) == 0 {
				return
			}
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(4)).Children(func() {
				for idx, c := range crumbs {
					crumb := c
					if idx > 1 {
						ui.Text("/").Style(
							kit.MonoMicroAttrs(t, "/"),
							s.TextColor(kit.Color(p.TextHint)),
						)
					}
					btn := ui.Row().Role(ui.RoleButton).Label("Breadcrumb "+crumb.Path).Focusable().Style(
						s.MinHeight(kit.IconButtonCompact),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Padding(4, 8),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.Surface3))),
						kit.FocusRing(t),
					).OnClick(func() {
						loadDir(props.EnvID.Peek(), crumb.Path)
					})
					btn.Children(func() {
						ui.Text(crumb.Label).Style(
							kit.MonoMicroAttrs(t, crumb.Label),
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
			listBg := kit.Color(p.Raw.Background)
			if p.Raw.IsLight {
				listBg = kit.ElevatedSurface(p)
			}

			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(240),
				s.Overflow(s.Scroll),
				s.Gap(2),
				s.Padding(4),
				s.Radius(kit.RadiusMD),
				s.Background(listBg),
				s.BorderWidth(1),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				if isLoading {
					loadingText := t.T(i18n.KeyProjectsLoadingDirectories)
					ui.Text(loadingText).Style(
						kit.MonoMicroAttrs(t, loadingText),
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
					ui.Text(t.T(i18n.KeyProjectsNoSubdirectories)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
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
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(8, 0, 0, 0),
				s.BorderWidth(1, 0, 0, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(target).Style(
					kit.MonoMicroAttrs(t, target),
					s.TextColor(kit.Color(p.TextSub)),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
				)
				dlgChip(t, btnText, btnLabel, dlgChipPrimary, func() {
					chosen := strings.TrimSpace(currentPath.Peek())
					if chosen == "" {
						chosen = strings.TrimSpace(pathInput.Peek())
					}
					if chosen == "" {
						errText.Set(t.T(i18n.KeyProjectsEnterOrSelectARemote))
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
	row := ui.Row().Role(ui.RoleButton).Label(accessLabel).Focusable().Style(
		s.Width(s.Fill),
		s.MinHeight(32),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(5, 8),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
		kit.FocusRing(t),
	).OnClick(onClick)
	row.Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Folder, kit.IconSizeControl)
		})
		ui.Text(name).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
		)
	})
}
