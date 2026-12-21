package bots

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ModalsOverlay mounts all centered Bot confirmation and CRUD dialogs
// (Delete Bot, Delete Session, Rename, Schedule, Add MCP Tool) over the shell.
func ModalsOverlay(tokens kit.Tokens, mod *Module) {
	t, mod := bindView(tokens, mod)
	renderDeleteBotDialog(t, mod)
	renderDeleteChatDialog(t, mod)
	renderRenameDialog(t, mod)
	renderScheduleDialog(t, mod)
	renderToolDialog(t, mod)
}

func styleResponsiveDialog(t kit.Tokens, backdrop, panel ui.Element, label string, maxWidth float32) {
	kit.StyleDialog(t, backdrop, panel, label, maxWidth)
	backdrop.Style(s.ZIndex(62))
	panel.Style(s.Shrink(1), s.MinHeight(0))
}

func renderCheckboxRow(t kit.Tokens, label, text string, checked bool, onToggle func()) {
	p := t.Palette
	row := ui.Row().Role(ui.RoleToggleButton).Label(label).Checked(checked).Focusable().Style(
		s.Width(s.Fill),
		s.MinHeight(32),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(6, 8),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
		kit.FocusRingShadow(t),
	)
	row.OnClick(onToggle)
	row.Children(func() {
		boxBg := s.Transparent
		boxBorder := kit.Color(p.TextSub)
		if checked {
			boxBg = kit.AccentFill(p)
			boxBorder = boxBg
		}
		ui.Box().Style(
			s.Size(18),
			s.Radius(kit.RadiusSM),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(boxBg),
			s.BorderWidth(1.5),
			s.BorderColor(boxBorder),
			s.TextColor(kit.AccentOnFill(p)),
			s.NoShrink(true),
		).Children(func() {
			if checked {
				icons.Render(icons.Check, 13)
			}
		})
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
		)
	})
}

func renderDeleteBotDialog(t kit.Tokens, mod *Module) {
	p := t.Palette
	openSig := ui.NewSignal(mod.State.DeleteBotModal.Peek() != nil)
	removeFilesSig := ui.NewSignal(false)
	ui.Watch(mod.State.DeleteBotModal.Get, func(cur, _ *DeleteBotModalState) {
		if cur != nil {
			removeFilesSig.Set(false)
			openSig.Set(true)
		} else {
			openSig.Set(false)
		}
	})
	closeModal := func() {
		openSig.Set(false)
		mod.State.DeleteBotModal.Set(nil)
	}
	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		target := mod.State.DeleteBotModal.Peek()
		if target == nil {
			return
		}
		styleResponsiveDialog(t, backdrop, panel, "Delete bot confirmation", 460)
		kit.DialogHeader(t, icons.Warning, t.Tf(i18n.KeyBotsDeleteBotConfirmTitle, target.BotName), "Close delete bot dialog", closeModal)
		ui.Text(t.T(i18n.KeyBotsDeleteBotConfirmBody)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		ui.Dynamic(func() {
			checked := removeFilesSig.Get()
			renderCheckboxRow(t, "Delete local bot folder files", t.T(i18n.KeyBotsDeleteBotAlsoFiles), checked, func() {
				removeFilesSig.Set(!removeFilesSig.Peek())
			})
		})
		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   "Cancel delete bot",
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyBotsConfirmDelete),
				Label:   "Confirm delete bot",
				Variant: kit.ButtonDanger,
				OnClick: func() {
					botID := target.BotID
					rmFiles := removeFilesSig.Peek()
					closeModal()
					mod.actions().DeleteBotWithOptions(botID, rmFiles)
				},
			})
		})
	})
}

func renderDeleteChatDialog(t kit.Tokens, mod *Module) {
	p := t.Palette
	openSig := ui.NewSignal(mod.State.DeleteChatModal.Peek() != nil)
	ui.Watch(mod.State.DeleteChatModal.Get, func(cur, _ *DeleteChatModalState) {
		openSig.Set(cur != nil)
	})
	closeModal := func() {
		openSig.Set(false)
		mod.State.DeleteChatModal.Set(nil)
	}
	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		target := mod.State.DeleteChatModal.Peek()
		if target == nil {
			return
		}
		styleResponsiveDialog(t, backdrop, panel, "Delete session confirmation", 440)
		title := FormatBotSessionTitle(t, target.Title)
		kit.DialogHeader(t, icons.Warning, t.Tf(i18n.KeyBotsDeleteSessionConfirmTitle, title), "Close delete session dialog", closeModal)
		ui.Text(t.T(i18n.KeyBotsDeleteSessionConfirmBody)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   "Cancel delete session",
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyBotsDeleteSession),
				Label:   "Confirm delete session",
				Variant: kit.ButtonDanger,
				OnClick: func() {
					botID, chatID := target.BotID, target.ChatID
					closeModal()
					mod.actions().DeleteChat(botID, chatID)
				},
			})
		})
	})
}

func renderRenameDialog(t kit.Tokens, mod *Module) {
	openSig := ui.NewSignal(mod.State.RenameModal.Peek() != nil)
	nameSig := ui.NewSignal("")
	ui.Watch(mod.State.RenameModal.Get, func(cur, _ *RenameModalState) {
		if cur != nil {
			nameSig.Set(cur.CurrentName)
			openSig.Set(true)
		} else {
			openSig.Set(false)
		}
	})
	closeModal := func() {
		openSig.Set(false)
		mod.State.RenameModal.Set(nil)
	}
	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		target := mod.State.RenameModal.Peek()
		if target == nil {
			return
		}
		styleResponsiveDialog(t, backdrop, panel, "Rename bot or session", 420)
		heading := t.T(i18n.KeyBotsRenameBot)
		if target.Kind == "chat" {
			heading = t.T(i18n.KeyBotsRenameSession)
		}
		submit := func() {
			nextName := strings.TrimSpace(nameSig.Peek())
			if nextName == "" {
				return
			}
			kind, botID, chatID := target.Kind, target.BotID, target.ChatID
			closeModal()
			if kind == "chat" {
				mod.actions().RenameChat(botID, chatID, nextName)
			} else {
				mod.actions().RenameBot(botID, nextName)
			}
		}
		kit.DialogHeader(t, icons.Agent, heading, "Close rename dialog", closeModal)
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.T(i18n.KeyBotsNewName))
			in := ui.TextInput(nameSig).OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyEnter && k.Mods == 0 {
					submit()
					return true
				}
				if k.Key == ui.KeyEscape && k.Mods == 0 {
					closeModal()
					return true
				}
				return false
			})
			in.Label("Rename value").Style(kit.InputAttrs(t)...)
			in.AutoFocus()
		})
		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   "Cancel rename",
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyBotsRename),
				Label:   "Submit rename",
				Variant: kit.ButtonPrimary,
				OnClick: submit,
			})
		})
	})
}

func renderScheduleDialog(t kit.Tokens, mod *Module) {
	openSig := ui.NewSignal(mod.State.ScheduleModal.Peek() != nil)
	nameSig := ui.NewSignal("")
	cronSig := ui.NewSignal("0 9 * * 1-5")
	promptSig := ui.NewSignal("")
	enabledSig := ui.NewSignal(true)
	errSig := ui.NewSignal("")
	ui.Watch(mod.State.ScheduleModal.Get, func(cur, _ *ScheduleModalState) {
		if cur != nil {
			nameSig.Set(cur.Name)
			if strings.TrimSpace(cur.Schedule) != "" {
				cronSig.Set(cur.Schedule)
			} else {
				cronSig.Set("0 9 * * 1-5")
			}
			promptSig.Set(cur.Prompt)
			enabledSig.Set(cur.Enabled)
			errSig.Set("")
			openSig.Set(true)
		} else {
			openSig.Set(false)
		}
	})
	closeModal := func() {
		openSig.Set(false)
		mod.State.ScheduleModal.Set(nil)
	}
	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		target := mod.State.ScheduleModal.Peek()
		if target == nil {
			return
		}
		styleResponsiveDialog(t, backdrop, panel, "Bot schedule dialog", 500)
		kit.DialogHeader(t, icons.History, t.T(i18n.KeyBotsNewSchedule), "Close schedule dialog", closeModal)
		ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Shrink(1), s.MinHeight(0), s.Overflow(s.Scroll), s.Gap(12), s.Padding(0, 6, 0, 0)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsScheduleName))
				in := ui.TextInput(nameSig).Placeholder("Morning PR digest")
				in.Label("Schedule name").Style(kit.InputAttrs(t)...)
				in.AutoFocus()
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsScheduleCron))
				ui.TextInput(cronSig).Placeholder("0 9 * * 1-5").Label("Schedule cron").Style(
					kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...,
				)
				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
					for _, preset := range []struct{ label, expr string }{
						{"Hourly", "0 * * * *"},
						{"Weekdays 09:00", "0 9 * * 1-5"},
						{"Daily 20:00", "0 20 * * *"},
					} {
						pr := preset
						actionChip(t, pr.label, "Preset "+pr.label, chipNeutral, func() {
							cronSig.Set(pr.expr)
						})
					}
				})
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsSchedulePrompt))
				ui.TextArea(promptSig).Lines(3, 6).Label("Schedule prompt").Style(kit.InputAttrs(t)...)
			})
			ui.Dynamic(func() {
				en := enabledSig.Get()
				renderCheckboxRow(t, "Enable schedule", t.T(i18n.KeyBotsScheduleEnabled), en, func() {
					enabledSig.Set(!enabledSig.Peek())
				})
				if msg := errSig.Get(); msg != "" {
					renderWizardErrorBanner(t, msg)
				}
			})
		})
		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   "Cancel schedule",
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonSave),
				Label:   "Save schedule",
				Variant: kit.ButtonPrimary,
				OnClick: func() {
					nm := strings.TrimSpace(nameSig.Peek())
					expr := strings.TrimSpace(cronSig.Peek())
					pr := strings.TrimSpace(promptSig.Peek())
					if nm == "" || expr == "" || pr == "" {
						errSig.Set("Name, schedule, and instruction are required.")
						return
					}
					req := ScheduleUpsertRequest{
						TriggerID: target.TriggerID,
						BotID:     target.BotID,
						Name:      nm,
						Schedule:  expr,
						Prompt:    pr,
						Enabled:   enabledSig.Peek(),
					}
					closeModal()
					mod.actions().UpsertSchedule(req)
				},
			})
		})
	})
}

func renderToolDialog(t kit.Tokens, mod *Module) {
	openSig := ui.NewSignal(mod.State.ToolModal.Peek() != nil)
	kindSig := ui.NewSignal("http")
	nameSig := ui.NewSignal("")
	urlSig := ui.NewSignal("")
	cmdSig := ui.NewSignal("")
	argsSig := ui.NewSignal("")
	authSig := ui.NewSignal("none")
	keySig := ui.NewSignal("")
	hdrSig := ui.NewSignal("Authorization")
	errSig := ui.NewSignal("")
	ui.Watch(mod.State.ToolModal.Get, func(cur, _ *ToolModalState) {
		if cur != nil {
			kindSig.Set("http")
			nameSig.Set("")
			urlSig.Set("")
			cmdSig.Set("")
			argsSig.Set("")
			authSig.Set("none")
			keySig.Set("")
			hdrSig.Set("Authorization")
			errSig.Set("")
			openSig.Set(true)
		} else {
			openSig.Set(false)
		}
	})
	closeModal := func() {
		openSig.Set(false)
		mod.State.ToolModal.Set(nil)
	}
	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		target := mod.State.ToolModal.Peek()
		if target == nil {
			return
		}
		styleResponsiveDialog(t, backdrop, panel, "Add MCP tool dialog", 520)
		kit.DialogHeader(t, icons.Settings, t.T(i18n.KeyBotsAddTool), "Close add tool dialog", closeModal)
		ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Shrink(1), s.MinHeight(0), s.Overflow(s.Scroll), s.Gap(12), s.Padding(0, 6, 0, 0)).Children(func() {
			ui.Dynamic(func() {
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "MCP tool transport",
					Selected: kindSig.Get(),
					Options: []kit.SegmentedOption{
						{ID: "http", Label: t.T(i18n.KeyBotsToolKindHTTP), A11y: "MCP HTTP"},
						{ID: "stdio", Label: t.T(i18n.KeyBotsToolKindStdio), A11y: "MCP stdio"},
					},
					OnSelect: func(id string) {
						kindSig.Set(id)
						errSig.Set("")
					},
				})
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsToolName))
				in := ui.TextInput(nameSig).Placeholder("linear")
				in.Label("MCP tool name").Style(kit.InputAttrs(t)...)
				in.AutoFocus()
			})
			ui.Dynamic(func() {
				if kindSig.Get() == "stdio" {
					ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
							kit.FieldLabel(t, t.T(i18n.KeyBotsToolCommand))
							ui.TextInput(cmdSig).Placeholder("npx").Label("MCP command").Style(
								kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...,
							)
						})
						ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
							kit.FieldLabel(t, t.T(i18n.KeyBotsToolArgs))
							ui.TextInput(argsSig).Placeholder("-y @modelcontextprotocol/server-filesystem .").Label("MCP args").Style(
								kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...,
							)
						})
					})
					return
				}
				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
						kit.FieldLabel(t, t.T(i18n.KeyBotsToolURL))
						ui.TextInput(urlSig).Placeholder("https://mcp.example.com/mcp").Label("MCP endpoint URL input").Style(
							kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...,
						)
					})
					ui.Dynamic(func() {
						curAuth := authSig.Get()
						kit.SegmentedControl(kit.SegmentedProps{
							Tokens:   t,
							Label:    "MCP auth mode",
							Selected: curAuth,
							Options: []kit.SegmentedOption{
								{ID: "none", Label: t.T(i18n.KeyBotsToolAuthNone), A11y: "Auth none"},
								{ID: "bearer", Label: t.T(i18n.KeyBotsToolAuthBearer), A11y: "Auth bearer"},
								{ID: "oauth", Label: t.T(i18n.KeyBotsToolAuthOAuth), A11y: "Auth OAuth"},
							},
							OnSelect: func(id string) { authSig.Set(id) },
						})
						if curAuth == "bearer" {
							ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
								kit.FieldLabel(t, t.T(i18n.KeyBotsToolApiKey))
								ui.TextInput(keySig).Label("MCP API key").Style(
									kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...,
								)
							})
							ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
								kit.FieldLabel(t, t.T(i18n.KeyBotsToolAuthHeader))
								ui.TextInput(hdrSig).Placeholder("Authorization").Label("MCP auth header").Style(
									kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...,
								)
							})
						}
					})
				})
			})
			ui.Dynamic(func() {
				if msg := errSig.Get(); msg != "" {
					renderWizardErrorBanner(t, msg)
				}
			})
		})
		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   "Cancel add tool",
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonSave),
				Label:   "Save MCP tool",
				Variant: kit.ButtonPrimary,
				OnClick: func() {
					nm := strings.TrimSpace(nameSig.Peek())
					kind := kindSig.Peek()
					if nm == "" {
						errSig.Set("Server name is required.")
						return
					}
					req := UpsertToolRequest{
						BotID: target.BotID,
						Name:  nm,
						Kind:  kind,
					}
					if kind == "stdio" {
						req.Command = strings.TrimSpace(cmdSig.Peek())
						if req.Command == "" {
							errSig.Set("Command is required.")
							return
						}
						req.Args = strings.Fields(argsSig.Peek())
					} else {
						req.URL = strings.TrimSpace(urlSig.Peek())
						if req.URL == "" {
							errSig.Set("Endpoint URL is required.")
							return
						}
						req.AuthMode = authSig.Peek()
						req.AuthHeader = strings.TrimSpace(hdrSig.Peek())
						req.APIKey = strings.TrimSpace(keySig.Peek())
						if req.AuthMode == "bearer" && req.APIKey == "" {
							errSig.Set("API key is required.")
							return
						}
					}
					closeModal()
					mod.actions().UpsertTool(req)
				},
			})
		})
	})
}
