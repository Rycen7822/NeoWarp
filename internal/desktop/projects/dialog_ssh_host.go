package projects

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	coreprojects "github.com/Rycen7822/NeoWarp/internal/projects"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func renderSSHHostDialog(t kit.Tokens, props Props) {
	if props.State == nil || props.State.SSHHostDialogOpen == nil {
		return
	}
	st := props.State
	p := t.Palette

	ui.Watch(st.SSHHostDialogOpen.Get, func(open, prev bool) {
		if open && !prev {
			dlgRefreshEnvironments(props, nil)
		}
	})

	ui.DialogBase(st.SSHHostDialogOpen, func(backdrop, panel ui.Element) {
		dlgStyleBackdropAndPanel(t, backdrop, panel, "SSH Hosts", 520)

		tabSig := ui.NewSignal("import").OwnedWrite()
		labelSig := ui.NewSignal("").OwnedWrite()
		hostSig := ui.NewSignal("").OwnedWrite()
		userSig := ui.NewSignal("").OwnedWrite()
		portSig := ui.NewSignal("").OwnedWrite()
		identitySig := ui.NewSignal("").OwnedWrite()
		proxyJumpSig := ui.NewSignal("").OwnedWrite()
		busySig := ui.NewSignal(false).OwnedWrite()
		errSig := ui.NewSignal("").OwnedWrite()
		statusSig := ui.NewSignal("").OwnedWrite()

		var closed atomic.Bool
		lastFocusedTab := ""
		ui.OnCleanup(func() { closed.Store(true) })

		refresh := func() {
			dlgRefreshEnvironments(props, func(err error) {
				if closed.Load() {
					return
				}
				if err != nil {
					errSig.Set(err.Error())
				}
			})
			if props.Actions.RefreshCatalog != nil {
				props.Actions.RefreshCatalog(st.ShowHidden.Peek())
			}
		}

		submitManual := func() {
			if busySig.Peek() || props.Actions.UpsertSSHHost == nil {
				return
			}
			host := strings.TrimSpace(hostSig.Peek())
			if host == "" {
				errSig.Set(t.L("Host is required.", "请输入主机地址。"))
				return
			}
			port := 0
			if rawPort := strings.TrimSpace(portSig.Peek()); rawPort != "" {
				parsed, convErr := strconv.Atoi(rawPort)
				if convErr != nil || parsed < 1 || parsed > 65535 {
					errSig.Set(t.L("Port must be a number between 1 and 65535.", "端口必须是 1 到 65535 之间的数字。"))
					return
				}
				port = parsed
			}
			busySig.Set(true)
			errSig.Set("")
			statusSig.Set("")
			params := rpcv1.EnvSSHUpsertParams{
				Label: strings.TrimSpace(labelSig.Peek()),
				SSHConfig: rpcv1.SSHConfig{
					Host:         host,
					User:         strings.TrimSpace(userSig.Peek()),
					Port:         port,
					IdentityFile: strings.TrimSpace(identitySig.Peek()),
					ProxyJump:    strings.TrimSpace(proxyJumpSig.Peek()),
				},
			}
			props.Actions.UpsertSSHHost(params, func(saved rpcv1.Environment, err error) {
				if closed.Load() {
					return
				}
				busySig.Set(false)
				if err != nil {
					errSig.Set(err.Error())
					return
				}
				labelSig.Set("")
				hostSig.Set("")
				userSig.Set("")
				portSig.Set("")
				identitySig.Set("")
				proxyJumpSig.Set("")
				statusSig.Set(t.Lf("Saved SSH host %s.", "已保存 SSH 主机 %s。", EnvBadgeLabel(saved)))
				refresh()
			})
		}

		dlgHeader(t, icons.Terminal, t.L("SSH Hosts", "SSH 主机"), "Close SSH hosts dialog", func() {
			st.CloseSSHHostDialog()
		})

		ui.Column().Style(s.Width(s.Fill), s.Shrink(1), s.Overflow(s.Scroll), s.Gap(14)).Children(func() {
			ui.Dynamic(func() {
				curTab := tabSig.Get()
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "SSH host mode",
					Selected: curTab,
					Options: []kit.SegmentedOption{
						{ID: "import", Label: t.L("Import ~/.ssh/config", "导入 ~/.ssh/config"), A11y: "SSH config import tab"},
						{ID: "manual", Label: t.L("Manual SSH Host", "手动添加 SSH 主机"), A11y: "Manual SSH host tab"},
					},
					OnSelect: func(id string) {
						tabSig.Set(id)
						errSig.Set("")
					},
				})
			})

			ui.Dynamic(func() {
				if msg := errSig.Get(); msg != "" {
					dlgErrorBanner(t, msg)
				}
				if note := statusSig.Get(); note != "" {
					base := p.Surface1
					if p.Raw.IsLight {
						base = p.Raw.Background
					}
					okFg := theme.ForegroundColorWithMinimumContrast(p.StatusGreen, base, theme.MinContrastText)
					ui.Text(note).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(okFg)),
					)
				}
			})

			ui.Dynamic(func() {
				curTab := tabSig.Get()
				if curTab == "import" {
					lastFocusedTab = "import"
					candidates := st.SSHCandidates.Get()
					ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
							kit.MicroLabel(t, t.L("SSH config candidates", "SSH 配置候选项"))
							if len(candidates) > 0 {
								cnt := strconv.Itoa(len(candidates))
								ui.Text(cnt).Style(
									kit.MonoMicroAttrs(t, cnt),
									s.TextColor(kit.Color(p.TextSub)),
								)
							}
							ui.Spacer()
							dlgChip(t, t.L("Refresh", "刷新"), "Refresh SSH config candidates", dlgChipNeutral, func() {
								if busySig.Peek() {
									return
								}
								errSig.Set("")
								statusSig.Set("")
								dlgRefreshEnvironments(props, func(err error) {
									if closed.Load() {
										return
									}
									if err != nil {
										errSig.Set(err.Error())
									}
								})
							})
							if hasImportableSSHCandidates(candidates) {
								dlgChip(t, t.L("Import all", "全部导入"), "Import all SSH config hosts", dlgChipPrimary, func() {
									if busySig.Peek() || props.Actions.ImportSSHConfig == nil {
										return
									}
									busySig.Set(true)
									errSig.Set("")
									statusSig.Set("")
									props.Actions.ImportSSHConfig(
										rpcv1.EnvSSHImportConfigParams{},
										func(res rpcv1.EnvSSHImportConfigResult, err error) {
											if closed.Load() {
												return
											}
											busySig.Set(false)
											if err != nil {
												errSig.Set(err.Error())
												return
											}
											statusSig.Set(t.Lf("Imported %d SSH host(s).", "已导入 %d 台 SSH 主机。", len(res.Imported)))
											refresh()
										},
									)
								})
							}
						})

						if len(candidates) == 0 {
							ui.Text(t.L("No concrete Host entries found in ~/.ssh/config.", "~/.ssh/config 中未找到具体的主机配置项。")).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextSub)),
								s.Padding(4, 0),
							)
						} else {
							ui.Column().Style(
								s.Width(s.Fill),
								s.MaxHeight(240),
								s.Overflow(s.Scroll),
								s.Gap(6),
							).Children(func() {
								for _, c := range candidates {
									cand := c
									spec := formatSSHConfigSummary(cand.Config)
									ui.Row().Style(
										s.Width(s.Fill),
										s.Align(s.Center),
										s.Padding(9, 12),
										s.Gap(10),
										s.Radius(kit.RadiusMD),
										s.Background(kit.Color(p.Surface2)),
										s.BorderWidth(1),
										s.BorderColor(kit.Color(p.Outline)),
									).Children(func() {
										ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
											ui.Text(cand.Alias).Style(
												kit.ApplyUIFont(t.UIFont),
												s.FontWeight(s.Medium),
												s.TextColor(kit.Color(p.TextMain)),
												s.SingleLine(true),
											)
											ui.Text(spec).Style(
												kit.MonoMicroAttrs(t, spec),
												s.TextColor(kit.Color(p.TextSub)),
												s.SingleLine(true),
											)
										})
										if cand.AlreadyAdded {
											kit.Badge(kit.BadgeProps{Tokens: t, Text: t.L("Added", "已添加"), Tone: kit.BadgeMuted})
										} else {
											dlgChip(t, t.L("Import", "导入"), "Import SSH host "+cand.Alias, dlgChipNeutral, func() {
												if busySig.Peek() || props.Actions.ImportSSHConfig == nil {
													return
												}
												busySig.Set(true)
												errSig.Set("")
												statusSig.Set("")
												props.Actions.ImportSSHConfig(
													rpcv1.EnvSSHImportConfigParams{Aliases: []string{cand.Alias}},
													func(res rpcv1.EnvSSHImportConfigResult, err error) {
														if closed.Load() {
															return
														}
														busySig.Set(false)
														if err != nil {
															errSig.Set(err.Error())
															return
														}
														statusSig.Set(t.Lf("Imported %s.", "已导入 %s。", cand.Alias))
														refresh()
													},
												)
											})
										}
									})
								}
							})
						}
					})
					return
				}

				ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						dlgSectionLabel(t, t.L("Label (optional)", "名称（可选）"))
						ui.TextInput(labelSig).Placeholder(t.L("e.g. prod-gpu", "例如 prod-gpu")).Label("SSH host label").Style(dlgInputAttrs(t)...)
					})

					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						dlgSectionLabel(t, t.L("Host", "主机地址"))
						hostIn := ui.TextInput(hostSig).Placeholder(t.L("e.g. 10.0.0.12 or prod.example.com", "例如 10.0.0.12 或 prod.example.com"))
						hostIn.Label("SSH host address").Style(dlgInputAttrs(t)...)
						if lastFocusedTab != "manual" {
							lastFocusedTab = "manual"
							hostIn.AutoFocus()
						}
					})

					ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
							dlgSectionLabel(t, t.L("User (optional)", "用户名（可选）"))
							ui.TextInput(userSig).Placeholder("ubuntu").Label("SSH user").Style(dlgInputAttrs(t)...)
						})
						ui.Column().Style(s.Width(110), s.NoShrink(true), s.Gap(6)).Children(func() {
							dlgSectionLabel(t, t.L("Port", "端口"))
							ui.TextInput(portSig).Placeholder("22").Label("SSH port").Style(dlgInputAttrs(t)...)
						})
					})

					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						dlgSectionLabel(t, t.L("Identity File (optional)", "私钥文件（可选）"))
						ui.TextInput(identitySig).Placeholder("~/.ssh/id_ed25519").Label("SSH identity file").Style(
							dlgInputAttrs(t)...,
						)
					})

					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						dlgSectionLabel(t, t.L("ProxyJump (optional)", "跳板机 ProxyJump（可选）"))
						ui.TextInput(proxyJumpSig).Placeholder("bastion.example.com").Label("SSH proxy jump").Style(
							dlgInputAttrs(t)...,
						)
					})
				})
			})

			ui.Dynamic(func() {
				snap := st.Catalog.Get()
				var saved []rpcv1.Environment
				for _, env := range snap.Environments {
					if env.Kind == coreprojects.EnvKindSSH {
						saved = append(saved, env)
					}
				}
				if len(saved) == 0 {
					return
				}
				ui.Column().Style(
					s.Width(s.Fill),
					s.Gap(8),
					s.Padding(14, 0, 0, 0),
					s.BorderWidth(1, 0, 0, 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
						kit.MicroLabel(t, t.L("Saved hosts", "已保存的主机"))
						cnt := strconv.Itoa(len(saved))
						ui.Text(cnt).Style(
							kit.MonoMicroAttrs(t, cnt),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
					for _, env := range saved {
						item := env
						ui.Row().Style(
							s.Width(s.Fill),
							s.Align(s.Center),
							s.Padding(9, 12),
							s.Gap(10),
							s.Radius(kit.RadiusMD),
							s.Background(kit.Color(p.Surface2)),
							s.BorderWidth(1),
							s.BorderColor(kit.Color(p.Outline)),
						).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
								ui.Text(EnvBadgeLabel(item)).Style(
									kit.ApplyUIFont(t.UIFont),
									s.FontWeight(s.Medium),
									s.TextColor(kit.Color(p.TextMain)),
									s.SingleLine(true),
								)
								if item.SSHConfig != nil {
									spec := formatSSHConfigSummary(*item.SSHConfig)
									ui.Text(spec).Style(
										kit.MonoMicroAttrs(t, spec),
										s.TextColor(kit.Color(p.TextSub)),
										s.SingleLine(true),
									)
								}
							})
							dlgChip(t, t.L("Delete", "删除"), "Delete SSH host "+EnvBadgeLabel(item), dlgChipDanger, func() {
								if busySig.Peek() || props.Actions.DeleteSSHHost == nil {
									return
								}
								busySig.Set(true)
								errSig.Set("")
								statusSig.Set("")
								props.Actions.DeleteSSHHost(item.ID, func(err error) {
									if closed.Load() {
										return
									}
									busySig.Set(false)
									if err != nil {
										errSig.Set(err.Error())
										return
									}
									statusSig.Set(t.Lf("Deleted SSH host %s.", "已删除 SSH 主机 %s。", EnvBadgeLabel(item)))
									refresh()
								})
							})
						})
					}
				})
			})
		})

		ui.Dynamic(func() {
			if tabSig.Get() == "manual" {
				kit.DialogFooter(t, nil, func() {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.L("Cancel", "取消"),
						Label:   "Cancel SSH host",
						Variant: kit.ButtonGhost,
						OnClick: func() { st.CloseSSHHostDialog() },
					})
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.L("Save SSH host", "保存 SSH 主机"),
						Label:   "Save SSH host",
						Variant: kit.ButtonPrimary,
						OnClick: submitManual,
					})
				})
				return
			}
			kit.DialogFooter(t, nil, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.L("Done", "完成"),
					Label:   "Done SSH hosts",
					Variant: kit.ButtonSecondary,
					OnClick: func() { st.CloseSSHHostDialog() },
				})
			})
		})
	})
}

func hasImportableSSHCandidates(candidates []rpcv1.SSHConfigCandidate) bool {
	for _, c := range candidates {
		if !c.AlreadyAdded {
			return true
		}
	}
	return false
}

func formatSSHConfigSummary(cfg rpcv1.SSHConfig) string {
	target := strings.TrimSpace(cfg.Host)
	if u := strings.TrimSpace(cfg.User); u != "" {
		target = u + "@" + target
	}
	if cfg.Port > 0 && cfg.Port != 22 {
		target = fmt.Sprintf("%s:%d", target, cfg.Port)
	}
	if pj := strings.TrimSpace(cfg.ProxyJump); pj != "" {
		target += " via " + pj
	}
	return target
}
