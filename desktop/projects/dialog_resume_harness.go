package projects

import (
	"fmt"
	"path"
	"strings"
	"sync/atomic"
	"time"

	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var resumeHarnessFilterChoices = []harnessChoice{
	{ID: "", Label: ""},
	{ID: "antigravity", Label: "Antigravity"},
	{ID: "codex", Label: "Codex"},
	{ID: "claude", Label: "Claude"},
	{ID: "pi", Label: "Pi"},
}

func canonicalResumeAgent(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "agy", "antigravity":
		return "antigravity"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func harnessItemKey(it rpcv1.HarnessSessionSummary) string {
	return canonicalResumeAgent(it.Agent) + "\x00" + strings.TrimSpace(it.ProviderSessionID)
}

func shortHarnessSessionID(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	if strings.ContainsAny(clean, `/\`) {
		base := path.Base(strings.ReplaceAll(clean, `\`, "/"))
		base = strings.TrimSuffix(base, ".jsonl")
		if len(base) > 36 {
			return base[:35] + "\u2026"
		}
		return base
	}
	if len(clean) > 12 {
		return clean[:12]
	}
	return clean
}

func filterHarnessSessions(
	all []rpcv1.HarnessSessionSummary,
	agentFilter, query string,
) []rpcv1.HarnessSessionSummary {
	wantAgent := canonicalResumeAgent(agentFilter)
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]rpcv1.HarnessSessionSummary, 0, len(all))
	for _, it := range all {
		if wantAgent != "" && canonicalResumeAgent(it.Agent) != wantAgent {
			continue
		}
		if q != "" {
			hay := strings.ToLower(it.Title + "\n" + it.Preview + "\n" + it.ProviderSessionID + "\n" + it.Agent)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func renderResumeHarnessDialog(t kit.Tokens, props Props) {
	if props.State == nil || props.State.ResumeHarnessOpen == nil {
		return
	}
	st := props.State
	p := t.Palette

	ui.DialogBase(st.ResumeHarnessOpen, func(backdrop, panel ui.Element) {
		dlgStyleBackdropAndPanel(t, backdrop, panel, t.T(i18n.KeyProjectsResumeHarnessTitle), 620)

		projID := ""
		wsID := ""
		if st.ResumeHarnessProjectID != nil {
			projID = strings.TrimSpace(st.ResumeHarnessProjectID.Peek())
		}
		if st.ResumeHarnessWorkspaceID != nil {
			wsID = strings.TrimSpace(st.ResumeHarnessWorkspaceID.Peek())
		}
		proj, _ := st.ProjectByID(projID)
		ws, hasWS := st.WorkspaceByID(wsID)

		itemsSig := ui.NewSignalFunc([]rpcv1.HarnessSessionSummary(nil), nil).OwnedWrite()
		loadingSig := ui.NewSignal(false).OwnedWrite()
		loadingShown := kit.BindDelayedBool(loadingSig.Get, kit.LoadingRevealDelay)
		loadErrSig := ui.NewSignal("").OwnedWrite()
		resumeErrSig := ui.NewSignal("").OwnedWrite()
		resumingSig := ui.NewSignal(false).OwnedWrite()
		agentFilterSig := ui.NewSignal("").OwnedWrite()
		querySig := ui.NewSignal("").OwnedWrite()
		selectedKeySig := ui.NewSignal("").OwnedWrite()

		var loadGen atomic.Int64
		var closed atomic.Bool
		ui.OnCleanup(func() { closed.Store(true) })

		findSelected := func() (rpcv1.HarnessSessionSummary, bool) {
			filtered := filterHarnessSessions(itemsSig.Peek(), agentFilterSig.Peek(), querySig.Peek())
			if len(filtered) == 0 {
				return rpcv1.HarnessSessionSummary{}, false
			}
			want := selectedKeySig.Peek()
			for _, it := range filtered {
				if harnessItemKey(it) == want {
					return it, true
				}
			}
			return filtered[0], true
		}

		loadSessions := func() {
			if closed.Load() || props.Actions.ListHarnessSessions == nil || wsID == "" {
				itemsSig.Set(nil)
				return
			}
			gen := loadGen.Add(1)
			loadingSig.Set(true)
			loadErrSig.Set("")
			props.Actions.ListHarnessSessions(projID, wsID, func(items []rpcv1.HarnessSessionSummary, err error) {
				if closed.Load() || loadGen.Load() != gen {
					return
				}
				loadingSig.Set(false)
				if err != nil {
					loadErrSig.Set(t.Tf(i18n.KeyProjectsResumeHarnessLoadFailed, err.Error()))
					itemsSig.Set(nil)
					return
				}
				cp := append([]rpcv1.HarnessSessionSummary(nil), items...)
				itemsSig.Set(cp)
				if len(cp) > 0 && selectedKeySig.Peek() == "" {
					selectedKeySig.Set(harnessItemKey(cp[0]))
				}
			})
		}

		submitItem := func(it rpcv1.HarnessSessionSummary) {
			if resumingSig.Peek() || strings.TrimSpace(it.ProviderSessionID) == "" {
				return
			}
			if props.Actions.ResumeHarnessSession == nil {
				st.CloseResumeHarness()
				return
			}
			resumingSig.Set(true)
			resumeErrSig.Set("")
			props.Actions.ResumeHarnessSession(projID, wsID, it, func(err error) {
				if closed.Load() {
					return
				}
				resumingSig.Set(false)
				if err != nil {
					resumeErrSig.Set(t.Tf(i18n.KeyProjectsResumeHarnessFailed, err.Error()))
					return
				}
				st.CloseResumeHarness()
			})
		}

		submitSelected := func() {
			if it, ok := findSelected(); ok {
				submitItem(it)
			}
		}

		loadSessions()

		dlgHeader(
			t,
			icons.History,
			t.T(i18n.KeyProjectsResumeHarnessTitle),
			"Close resume harness session dialog",
			func() { st.CloseResumeHarness() },
		)

		ui.Column().Style(s.Width(s.Fill), s.Gap(10), s.MinHeight(0)).Children(func() {
			if hasWS {
				wsTitle := workspaceDisplayTitle(proj, ws)
				sub := wsTitle
				if proj.DisplayName != "" && !strings.EqualFold(proj.DisplayName, wsTitle) {
					sub = proj.DisplayName + " / " + wsTitle
				}
				if ws.Path != "" {
					sub += " \u00b7 " + ws.Path
				}
				ui.Text(sub).Style(
					kit.MonoMicroAttrs(t, sub),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.Ellipsis("\u2026"),
				)
			}

			ui.Dynamic(func() {
				if msg := loadErrSig.Get(); msg != "" {
					dlgErrorBanner(t, msg)
				}
				if msg := resumeErrSig.Get(); msg != "" {
					dlgErrorBanner(t, msg)
				}
			})

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				search := ui.TextInput(querySig).Placeholder(t.T(i18n.KeyProjectsResumeHarnessSearchPlaceholder))
				search.Label("Filter harness history sessions").Style(append(dlgInputAttrs(t), s.Grow(1))...)
				search.OnTextKey(func(k ui.TextKey) bool {
					if k.Mods == 0 && k.Key == ui.KeyEnter {
						submitSelected()
						return true
					}
					if k.Mods == 0 && k.Key == ui.KeyEscape {
						st.CloseResumeHarness()
						return true
					}
					return false
				})
				search.AutoFocus()

				kit.IconButton(kit.IconButtonProps{
					Tokens:   t,
					Label:    "Refresh harness history",
					Tooltip:  t.T(i18n.KeyCommonRefresh),
					Size:     kit.IconButtonStandard,
					Icon:     icons.Refresh,
					IconSize: 15,
					OnClick:  loadSessions,
				})
			})

			ui.Dynamic(func() {
				all := itemsSig.Get()
				curAgent := agentFilterSig.Get()
				counts := make(map[string]int, 4)
				for _, it := range all {
					counts[canonicalResumeAgent(it.Agent)]++
				}
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
					for _, ch := range resumeHarnessFilterChoices {
						id := ch.ID
						lbl := ch.Label
						cnt := len(all)
						if id == "" {
							lbl = t.T(i18n.KeyProjectsResumeHarnessAll)
						} else {
							cnt = counts[id]
						}
						if cnt > 0 {
							lbl = fmt.Sprintf("%s (%d)", lbl, cnt)
						}
						variant := dlgChipNeutral
						if curAgent == id {
							variant = dlgChipActive
						}
						accessLbl := "Filter harness " + ch.Label
						if id == "" {
							accessLbl = "Filter harness All"
						}
						dlgChip(t, lbl, accessLbl, variant, func() {
							agentFilterSig.Set(id)
						})
					}
				})
			})

			ui.Box().Style(
				s.Width(s.Fill),
				s.MinHeight(180),
				s.MaxHeight(340),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(1),
				s.BorderColor(kit.Color(p.Outline)),
				s.Overflow(s.Scroll),
			).Children(func() {
				ui.Dynamic(func() {
					all := itemsSig.Get()
					loading := loadingSig.Get()
					showLoading := loadingShown.Get()
					curAgent := agentFilterSig.Get()
					curQuery := querySig.Get()
					filtered := filterHarnessSessions(all, curAgent, curQuery)

					if loading && len(all) == 0 {
						if showLoading {
							ui.Row().Style(
								s.Width(s.Fill),
								s.Padding(24, 16),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Gap(8),
							).Children(func() {
								renderRunningSpinner(15, kit.AccentFill(p), props.WindowPaused)
								ui.Text(t.T(i18n.KeyProjectsResumeHarnessLoading)).Style(
									kit.ApplyUIFont(t.UIFont),
									s.FontSize(kit.CompactFontSize(t.UIFont)),
									s.TextColor(kit.Color(p.TextSub)),
								)
							})
						}
						return
					}

					if len(all) == 0 {
						kit.EmptyState(kit.EmptyStateProps{
							Tokens:      t,
							Icon:        icons.History,
							Title:       t.T(i18n.KeyProjectsResumeHarnessEmpty),
							ActionText:  t.T(i18n.KeyProjectsNewNativeChat),
							ActionLabel: "New native chat instead",
							ActionIcon:  icons.Plus,
							OnAction: func() {
								st.CloseResumeHarness()
								if props.Actions.OpenNewChat != nil {
									props.Actions.OpenNewChat(projID, wsID)
								}
							},
						})
						return
					}

					if len(filtered) == 0 {
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(24, 16),
							s.Align(s.Center),
							s.Justify(s.Center),
						).Children(func() {
							ui.Text(t.T(i18n.KeyProjectsResumeHarnessNoMatch)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextSub)),
							)
						})
						return
					}

					selKey := selectedKeySig.Get()
					hasSel := false
					for _, it := range filtered {
						if harnessItemKey(it) == selKey {
							hasSel = true
							break
						}
					}
					if !hasSel {
						selKey = harnessItemKey(filtered[0])
					}
					now := st.now()
					ui.Column().Style(s.Width(s.Fill), s.Padding(6), s.Gap(4)).Children(func() {
						for idx := range filtered {
							it := filtered[idx]
							key := harnessItemKey(it)
							selected := key == selKey
							renderResumeHarnessRow(t, it, selected, now, func() {
								selectedKeySig.Set(key)
							}, func() {
								submitItem(it)
							}, func() {
								st.CloseResumeHarness()
							})
						}
					})
				})
			})
		})

		ui.Dynamic(func() {
			busy := resumingSig.Get()
			all := itemsSig.Get()
			filtered := filterHarnessSessions(all, agentFilterSig.Get(), querySig.Get())
			selKey := selectedKeySig.Get()
			var picked *rpcv1.HarnessSessionSummary
			for idx := range filtered {
				if harnessItemKey(filtered[idx]) == selKey {
					picked = &filtered[idx]
					break
				}
			}
			if picked == nil && len(filtered) > 0 {
				picked = &filtered[0]
			}
			primaryText := t.T(i18n.KeyProjectsResumeHarnessAction)
			if picked != nil && strings.TrimSpace(picked.ExistingSessionID) != "" {
				primaryText = t.T(i18n.KeyProjectsResumeHarnessOpenExisting)
			}
			kit.DialogFooter(t, nil, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyCommonCancel),
					Label:   "Cancel resume harness session",
					Variant: kit.ButtonGhost,
					OnClick: func() { st.CloseResumeHarness() },
				})
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     primaryText,
					Label:    "Resume selected harness session",
					Variant:  kit.ButtonPrimary,
					Disabled: busy || picked == nil,
					OnClick:  submitSelected,
				})
			})
		})
	})
}

func renderResumeHarnessRow(
	t kit.Tokens,
	item rpcv1.HarnessSessionSummary,
	selected bool,
	now time.Time,
	onSelect func(),
	onSubmit func(),
	onClose func(),
) {
	p := t.Palette
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = t.T(i18n.KeyProjectsResumeHarnessUntitled)
	}
	sub := strings.TrimSpace(item.Preview)
	if sub == "" {
		sub = shortHarnessSessionID(item.ProviderSessionID)
	}
	age := ""
	if ts := parseTimestamp(item.UpdatedAt); !ts.IsZero() {
		age = localizedRelativeAge(t, RelativeTime(ts, now))
	}
	bg := s.Transparent
	hoverBg := sidebarHoverWash(p)
	border := s.Transparent
	if selected {
		bg = sidebarActiveWash(p)
		hoverBg = bg
		border = kit.Color(p.Outline)
	}
	row := ui.Column().
		Focusable().
		Role(ui.RoleOption).
		Label("Harness session "+title).
		Style(
			s.Width(s.Fill),
			s.Padding(8, 10),
			s.Gap(3),
			s.Radius(kit.RadiusSM),
			s.Background(bg),
			s.BorderWidth(1),
			s.BorderColor(border),
			s.Hover(s.Background(hoverBg)),
			kit.FocusRingShadow(t),
			s.Cursor(s.CursorPointer),
		).
		OnClick(onSelect).
		OnKey(func(ev ui.KeyEvent) bool {
			if ev.Mods == 0 && ev.Key == ui.KeyEnter {
				if onSubmit != nil {
					onSubmit()
				}
				return true
			}
			if ev.Mods == 0 && ev.Key == ui.KeyEscape {
				if onClose != nil {
					onClose()
				}
				return true
			}
			return false
		})

	row.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				RenderHarnessIcon(item.Agent, 15)
			})
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
				s.SingleLine(true),
				s.Ellipsis("\u2026"),
				s.Grow(1),
				s.MinWidth(0),
			)
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   chatui.AgentDisplayName(item.Agent),
				Tone:   kit.BadgeMuted,
			})
			if strings.TrimSpace(item.ExistingSessionID) != "" {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   t.T(i18n.KeyProjectsResumeHarnessAlreadyOpen),
					Tone:   kit.BadgeAccent,
				})
			}
			if age != "" {
				ui.Text(age).Style(
					kit.MonoMicroAttrs(t, age),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
			}
		})
		if sub != "" {
			ui.Text(sub).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
				s.TextColor(kit.Color(p.TextSub)),
				s.SingleLine(true),
				s.Ellipsis("\u2026"),
				s.Padding(0, 0, 0, 21),
			)
		}
	})
}
