package bots

import (
	"path"
	"path/filepath"
	"runtime"
	"strings"

	corebots "github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const customRuntimeEnvOptionID = "__custom__"

func normalizeWorkEnvDraft(rawEnv, rawWD, rawRT string) (envID, workingDir, runtimeEnv string, err error) {
	if envID, err = corebots.NormalizeEnvID(rawEnv); err != nil {
		return "", "", "", err
	}
	if workingDir, err = corebots.NormalizeWorkingDir(envID, rawWD); err != nil {
		return "", "", "", err
	}
	if runtimeEnv, err = corebots.NormalizeRuntimeEnv(rawRT); err != nil {
		return "", "", "", err
	}
	return envID, workingDir, runtimeEnv, nil
}

func localEnvLabel(t kit.Tokens) string {
	switch runtime.GOOS {
	case "darwin":
		return t.T(i18n.KeyBotsLocalMacOS)
	case "linux":
		return t.T(i18n.KeyBotsLocalLinux)
	default:
		return t.T(i18n.KeyBotsLocalWindows)
	}
}

func formatWorkEnvLabel(t kit.Tokens, envID string) string {
	if distro, isWSL := corebots.ParseWSLDistro(envID); isWSL {
		return "WSL2 · " + distro
	}
	return localEnvLabel(t)
}

func workEnvSummary(t kit.Tokens, d BotSettingsData) string {
	parts := []string{formatWorkEnvLabel(t, d.EnvID)}
	if wd := strings.TrimSpace(d.WorkingDir); wd != "" {
		base := filepath.Base(wd)
		if _, isWSL := corebots.ParseWSLDistro(d.EnvID); isWSL {
			base = path.Base(wd)
		}
		if base != "" && base != "." && base != "/" && base != `\` {
			parts = append(parts, base)
		} else {
			parts = append(parts, wd)
		}
	} else if _, isWSL := corebots.ParseWSLDistro(d.EnvID); isWSL {
		if bid := strings.TrimSpace(d.BotID); bid != "" {
			parts = append(parts, "neowarp/bot/"+bid)
		} else {
			parts = append(parts, t.T(i18n.KeyBotsDefaultWSLHome))
		}
	} else {
		parts = append(parts, t.T(i18n.KeyBotsDefaultFolder))
	}
	if rt := strings.TrimSpace(d.RuntimeEnv); rt != "" {
		parts = append(parts, rt)
	}
	return strings.Join(parts, " · ")
}

type workEnvFieldsProps struct {
	Tokens        kit.Tokens
	Module        *Module
	BotID         string
	BotFolder     string
	EnvSig        *ui.Signal[string]
	WorkingDirSig *ui.Signal[string]
	RuntimeEnvSig *ui.Signal[string]
	CustomModeSig *ui.Signal[bool]
	OnEnvChanged  func(nextEnvID string)
	OnSubmit      func()
	ShowDesc      bool
}

func renderBotWorkEnvFields(props workEnvFieldsProps) {
	t, mod := props.Tokens, props.Module
	p := t.Palette
	subSize := max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)

	triggerDiscover := func(envID, wd string) {
		mod.actions().DiscoverRuntimeEnvs(strings.TrimSpace(envID), strings.TrimSpace(wd))
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		ui.Dynamic(func() {
			curEnv := strings.TrimSpace(props.EnvSig.Get())
			availEnvs := mod.State.WorkEnvs.Get()
			opts := make([]kit.SelectOption, 0, len(availEnvs)+2)
			opts = append(opts, kit.SelectOption{ID: "", Label: localEnvLabel(t)})
			foundCur := curEnv == ""
			for _, e := range availEnvs {
				id := strings.TrimSpace(e.ID)
				if id == "" || strings.EqualFold(id, "local") {
					continue
				}
				lbl := strings.TrimSpace(e.Label)
				if lbl == "" {
					lbl = formatWorkEnvLabel(t, id)
				}
				opts = append(opts, kit.SelectOption{ID: id, Label: lbl, Subtitle: e.Detail})
				if id == curEnv {
					foundCur = true
				}
			}
			if !foundCur && curEnv != "" {
				opts = append(opts, kit.SelectOption{ID: curEnv, Label: formatWorkEnvLabel(t, curEnv)})
			}

			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					kit.FieldLabel(t, t.T(i18n.KeyBotsExecutionTarget))
					ui.Spacer()
					actionChip(t, t.T(i18n.KeyBotsRefresh), "Refresh execution environments", chipNeutral, func() {
						mod.actions().RefreshWorkEnvs()
						triggerDiscover(props.EnvSig.Peek(), props.WorkingDirSig.Peek())
					})
				})
				kit.SelectField(kit.SelectFieldProps{
					Tokens:      t,
					Label:       "Select bot execution environment",
					Placeholder: localEnvLabel(t),
					SelectedID:  curEnv,
					Options:     opts,
					OnSelect: func(id string) {
						prev := strings.TrimSpace(props.EnvSig.Peek())
						if id == prev {
							return
						}
						props.EnvSig.Set(id)
						if wd := strings.TrimSpace(props.WorkingDirSig.Peek()); wd != "" {
							if normWD, err := corebots.NormalizeWorkingDir(id, wd); err == nil {
								props.WorkingDirSig.Set(normWD)
							} else {
								props.WorkingDirSig.Set("")
							}
						}
						props.RuntimeEnvSig.Set("")
						if props.CustomModeSig != nil {
							props.CustomModeSig.Set(false)
						}
						triggerDiscover(id, props.WorkingDirSig.Peek())
						if props.OnEnvChanged != nil {
							props.OnEnvChanged(id)
						}
					},
				})
			})
		})

		ui.Dynamic(func() {
			curEnv := strings.TrimSpace(props.EnvSig.Get())
			_, isWSL := corebots.ParseWSLDistro(curEnv)
			ph := t.T(i18n.KeyBotsWorkingDirLocalHint)
			if isWSL {
				if defWSL := corebots.DefaultWSLBotWorkingDir(
					curEnv, props.BotID, corebots.RuntimeEnvDiscoveryOptions{},
				); defWSL != "" {
					ph = defWSL
				} else {
					ph = t.T(i18n.KeyBotsWorkingDirWSLHint)
				}
			}
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsWorkingDir))
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					wdIn := ui.TextInput(props.WorkingDirSig).Placeholder(ph).OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							triggerDiscover(props.EnvSig.Peek(), props.WorkingDirSig.Peek())
							if props.OnSubmit != nil {
								props.OnSubmit()
							}
							return true
						}
						return false
					})
					wdIn.Label("Bot working directory").Style(
						append(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont)), s.Grow(1), s.MinWidth(0))...,
					)
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyBotsBrowseFolder),
						Label:   "Browse bot working directory",
						Variant: kit.ButtonSecondary,
						Compact: true,
						OnClick: func() {
							mod.actions().BrowseFolder(t.T(i18n.KeyBotsWorkingDir), func(picked string) {
								clean := strings.TrimSpace(picked)
								if clean == "" {
									return
								}
								envNow := strings.TrimSpace(props.EnvSig.Peek())
								if uncDistro, guestPath, ok := corebots.ParseWSLUNCPath(clean); ok {
									nextEnv := "wsl:" + uncDistro
									if !strings.EqualFold(envNow, nextEnv) {
										props.EnvSig.Set(nextEnv)
										props.RuntimeEnvSig.Set("")
										if props.CustomModeSig != nil {
											props.CustomModeSig.Set(false)
										}
										if props.OnEnvChanged != nil {
											props.OnEnvChanged(nextEnv)
										}
										envNow = nextEnv
									}
									clean = guestPath
								} else if norm, err := corebots.NormalizeWorkingDir(envNow, clean); err == nil {
									clean = norm
								}
								props.WorkingDirSig.Set(clean)
								triggerDiscover(envNow, clean)
							})
						},
					})
				})
				if strings.TrimSpace(props.BotID) != "" {
					ui.Dynamic(func() {
						effWD := corebots.EffectiveBotWorkingDir(
							curEnv, props.WorkingDirSig.Get(), props.BotID, props.BotFolder,
						)
						if effWD == "" {
							return
						}
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Text(t.T(i18n.KeyBotsEffectiveWorkingDir)+": "+effWD).TruncateStart().Style(
								kit.ApplyTerminalFont(t.TerminalFont),
								s.FontSize(subSize),
								s.TextColor(kit.Color(p.TextSub)),
								s.Grow(1),
								s.MinWidth(0),
								s.NoWrap(true),
							)
							actionChip(t, t.T(i18n.KeyCommonCopy), "Copy effective working directory", chipNeutral, func() {
								mod.actions().CopyText(effWD, t.T(i18n.KeyBotsEffectiveWorkingDir))
							})
						})
					})
				}
				if props.ShowDesc {
					ui.Text(t.T(i18n.KeyBotsWorkingDirDesc)).Style(
						kit.ApplyUIFont(t.UIFont), s.FontSize(subSize), s.TextColor(kit.Color(p.TextSub)),
					)
				}
			})
		})

		ui.Dynamic(func() {
			curRuntime := strings.TrimSpace(props.RuntimeEnvSig.Get())
			discovered := mod.State.RuntimeEnvs.Get()
			loading := mod.State.RuntimeEnvsLoading.Get()
			customMode := props.CustomModeSig != nil && props.CustomModeSig.Get()

			noneLabel := t.T(i18n.KeyBotsRuntimeEnvNone)
			opts := make([]kit.SelectOption, 0, len(discovered)+3)
			opts = append(opts, kit.SelectOption{ID: "", Label: noneLabel})
			matchedDiscovered := curRuntime == ""
			for _, rt := range discovered {
				spec := strings.TrimSpace(rt.Spec)
				if spec == "" {
					continue
				}
				lbl := strings.TrimSpace(rt.Label)
				if lbl == "" {
					lbl = spec
				}
				opts = append(opts, kit.SelectOption{ID: spec, Label: lbl, Subtitle: rt.Detail})
				if strings.EqualFold(spec, curRuntime) {
					matchedDiscovered = true
					curRuntime = spec
				}
			}
			opts = append(opts, kit.SelectOption{
				ID:    customRuntimeEnvOptionID,
				Label: t.T(i18n.KeyBotsRuntimeEnvCustom),
			})

			selectedID := curRuntime
			showCustomInput := customMode || (curRuntime != "" && !matchedDiscovered)
			if showCustomInput {
				selectedID = customRuntimeEnvOptionID
			}
			ph := noneLabel
			if loading && len(discovered) == 0 {
				ph = noneLabel + " ..."
			}

			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					kit.FieldLabel(t, t.T(i18n.KeyBotsRuntimeEnv))
					ui.Spacer()
					actionChip(t, t.T(i18n.KeyBotsRuntimeEnvScan), "Scan conda and uv environments", chipNeutral, func() {
						triggerDiscover(props.EnvSig.Peek(), props.WorkingDirSig.Peek())
					})
				})
				kit.SelectField(kit.SelectFieldProps{
					Tokens:      t,
					Label:       "Select bot runtime environment",
					Placeholder: ph,
					SelectedID:  selectedID,
					Options:     opts,
					Filterable:  len(opts) > 6,
					OnSelect: func(id string) {
						if id == customRuntimeEnvOptionID {
							if props.CustomModeSig != nil {
								props.CustomModeSig.Set(true)
							}
							return
						}
						if props.CustomModeSig != nil {
							props.CustomModeSig.Set(false)
						}
						props.RuntimeEnvSig.Set(id)
					},
				})
				if showCustomInput {
					rtIn := ui.TextInput(props.RuntimeEnvSig).
						Placeholder(t.T(i18n.KeyBotsRuntimeEnvPlaceholder)).
						OnTextKey(func(k ui.TextKey) bool {
							if k.Key == ui.KeyEnter && k.Mods == 0 && props.OnSubmit != nil {
								props.OnSubmit()
								return true
							}
							return false
						})
					rtIn.Label("Custom runtime environment spec").Style(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...)
				}
				ui.Text(t.T(i18n.KeyBotsRuntimeEnvHint)).Style(
					kit.ApplyUIFont(t.UIFont), s.FontSize(subSize), s.TextColor(kit.Color(p.TextSub)),
				)
			})
		})
	})
}
