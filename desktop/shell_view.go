package desktop

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

func (sh *Shell) View() {
	if usesBundledHackFont(sh.Settings()) {
		_ = RegisterBundledFonts()
	}
	c := ui.Current()
	c.SetTooltipStyle(kit.TooltipMotion())
	ui.OnCleanup(sh.uiCtx.Bind(c))
	if sh.workspace != nil {
		sh.uiCtx.Post(sh.workspace.FlushPendingUI)
	}
	sh.uiCtx.Post(sh.flushAllPendingChatUI)
	sh.uiCtx.Post(sh.flushPendingSurfaceUI)
	ui.Effect(func() {
		c.SetZoom(sh.uiZoomSig.Get())
	})
	ui.Effect(func() {
		c.SetMotion(sh.motionSig.Get())
	})

	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		ui.Dynamic(func() {
			_ = sh.chromeRev.Get()
			ui.Untrack(func() struct{} {
				sh.renderShellRoot()
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderShellRoot() {
	sh.mu.RLock()
	uiTheme := sh.uiTheme
	tokens := sh.tokens
	sh.mu.RUnlock()

	ui.Themed(uiTheme).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	).Children(func() {
		for _, sc := range sh.resolvedShortcuts(false) {
			run := sc.run
			ui.Shortcut(sc.mods, sc.key, func() {
				if sh.newMenuOpen != nil {
					sh.newMenuOpen.Set(false)
				}
				run(sh)
			})
		}

		sh.renderTitleBar(tokens)

		ui.Box().Style(
			s.Position(s.Relative),
			s.Grow(1),
			s.Width(s.Fill),
			s.MinWidth(0),
			s.MinHeight(0),
			s.Background(s.Palette.Background),
		).Children(func() {
			ui.Dynamic(func() {
				showSettings := sh.settingsState.IsVisible()
				ui.Untrack(func() struct{} {
					if showSettings {
						sh.renderSettingsView(tokens)
						return struct{}{}
					}
					sh.renderWorkspaceBody(tokens)
					return struct{}{}
				})
			})
			sh.renderNewTabMenuPopover(tokens)
			if sh.toasts != nil {
				kit.ToastHostView(kit.ToastHostProps{
					Tokens: tokens,
					Host:   sh.toasts,
					OnJumpTab: func(tabID string) {
						sh.jumpToTab(tabID)
					},
				})
			}
			sh.renderCollapsedStatusPillsOverlay(tokens)
		})

		sh.renderCommandPalette(tokens)
		sh.renderConfirmCloseDialog(tokens)
		sh.renderHotUpdateDialogs(tokens)
		sh.renderNewBotWizardOverlay(tokens)
		sh.renderWarehouseDialogsOverlay(tokens)
		sh.renderFactoryOverlays(tokens)
	})
}

func (sh *Shell) renderCollapsedStatusPillsOverlay(tokens kit.Tokens) {
	if sh.statusPills == nil {
		return
	}
	ui.Box().Style(
		s.Position(s.Absolute),
		s.Left(12),
		s.Bottom(12),
		s.MaxWidth(320),
		s.ZIndex(44),
		s.NoShrink(true),
	).Children(func() {
		ui.Dynamic(func() {
			sidebarOpen := sh.wb != nil && sh.wb.leftSidebar != nil && sh.wb.leftSidebar.Open.Get()
			_ = sh.statusPills.Rev().Get()
			empty := sh.statusPills.Empty()
			ui.Untrack(func() struct{} {
				if sidebarOpen || empty {
					return struct{}{}
				}
				p := tokens.Palette
				sep := float32(tokens.Ruler.PanelSeparatorWidth)
				ui.Box().Style(
					s.Radius(kit.RadiusMD),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(sep),
					s.BorderColor(kit.PopoverBorder(p)),
					kit.PopoverShadow(p),
				).Children(func() {
					kit.StatusPillStrip(kit.StatusPillStripProps{
						Tokens:     tokens,
						Store:      sh.statusPills,
						Compact:    true,
						Borderless: true,
					})
				})
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderConfirmCloseDialog(tokens kit.Tokens) {
	p := tokens.Palette

	ui.DialogBase(sh.confirmCloseOpen, func(backdrop, panel ui.Element) {
		kit.StyleDialog(tokens, backdrop, panel, sh.T(i18n.KeyShellConfirmClose), 380)
		closeDlg := func() {
			sh.confirmCloseOpen.Set(false)
			sh.postUI(sh.focusActiveTerminal)
		}
		kit.DialogHeader(
			tokens,
			icons.Warning,
			sh.T(i18n.KeyShellCloseNeowarp),
			sh.T(i18n.KeyShellCloseDialog),
			closeDlg,
		)
		ui.Text(sh.T(i18n.KeyShellActiveTerminalSessionsInThis)).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
		)
		kit.DialogFooter(tokens, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    sh.T(i18n.KeyCommonCancel),
				Label:   sh.T(i18n.KeyCommonCancel),
				Variant: kit.ButtonGhost,
				OnClick: closeDlg,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    sh.T(i18n.KeyCommonClose),
				Label:   sh.T(i18n.KeyShellCloseWindow),
				Variant: kit.ButtonDanger,
				OnClick: func() {
					sh.confirmCloseOpen.Set(false)
					sh.forceClose.Store(true)
					sh.mu.RLock()
					win := sh.win
					sh.mu.RUnlock()
					if win != nil && !win.IsDestroyed() {
						win.Close()
					}
				},
			})
		})
	})
}

func (sh *Shell) renderWorkspaceBody(tokens kit.Tokens) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(s.Palette.Background),
	).Children(func() {
		if sh.wb != nil {
			sh.renderLeftSidebar(tokens)
		}
		contentHost := ui.Row().Style(
			s.Position(s.Relative),
			s.Grow(1),
			s.Height(s.Fill),
			s.MinWidth(0),
			s.MinHeight(0),
			s.Background(s.Palette.Background),
		)
		contentHostSize := contentHost.Size()
		contentHost.Children(func() {
			ui.Box().Style(
				s.Grow(1),
				s.Height(s.Fill),
				s.MinWidth(0),
				s.MinHeight(0),
				s.Background(s.Palette.Background),
			).Children(func() {
				ui.Dynamic(func() {
					mode := sh.mode.Get()
					factoryActive := sh.isFactoryTabVisibleTracked()
					activeChat := sh.activeChatTab.Get()
					activeBlank := sh.activeBlankTab.Get()
					var splitDir termcontract.SplitDirection
					var splitSwapped bool
					if mode == ModeSplit {
						splitDir = sh.splitDir.Get()
						splitSwapped = sh.splitSwapped.Get()
					}
					ui.Untrack(func() struct{} {
						if factoryActive {
							if mode == ModeSplit {
								sh.renderMainSplit(tokens, splitDir, splitSwapped, func() {
									sh.renderFactoryPane(tokens)
								})
								return struct{}{}
							}
							sh.renderFactoryPane(tokens)
							return struct{}{}
						}
						if activeBlank != "" {
							if mode == ModeSplit {
								sh.renderMainSplit(tokens, splitDir, splitSwapped, func() {
									sh.renderBlankTabPane(tokens, activeBlank)
								})
								return struct{}{}
							}
							sh.renderBlankTabPane(tokens, activeBlank)
							return struct{}{}
						}
						if activeChat != "" {
							if mode == ModeSplit {
								sh.renderMainSplit(tokens, splitDir, splitSwapped, func() {
									sh.renderChatTabPane(tokens, activeChat)
								})
								return struct{}{}
							}
							sh.renderChatTabPane(tokens, activeChat)
							return struct{}{}
						}
						switch mode {
						case ModeTerminal:
							sh.renderTerminalPane(tokens)
						case ModeEditor:
							sh.renderEditorPane()
						case ModeDiff:
							sh.renderDiffPane()
						default:
							if sh.inspector.Peek() == PaneTerminal {
								sh.renderTerminalPane(tokens)
								return struct{}{}
							}
							sh.renderMainSplit(tokens, splitDir, splitSwapped, func() {
								sh.renderTerminalPane(tokens)
							})
						}
						return struct{}{}
					})
				})
			})
			if sh.wb != nil {
				sh.renderRightSidebar(tokens, contentHostSize)
			}
		})
	})
}

func (sh *Shell) renderMainSplit(
	tokens kit.Tokens,
	dir termcontract.SplitDirection,
	swapped bool,
	primary func(),
) {
	first := primary
	second := func() { sh.renderInspectorPane(tokens, dir, swapped) }
	if swapped {
		first, second = second, first
	}
	var splitEl *ui.SplitElement
	if dir == termcontract.SplitVertical {
		splitEl = ui.SplitVerticalPercent(sh.splitPercent, first, second).Limits(ui.SplitLimits{
			FirstMin:  140,
			SecondMin: 140,
		})
	} else {
		splitEl = ui.SplitPercent(sh.splitPercent, first, second).Limits(ui.SplitLimits{
			FirstMin:  240,
			SecondMin: 240,
		})
	}
	splitEl.Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
	)
}

func (sh *Shell) renderTitleBar(tokens kit.Tokens) {
	iconSize := kit.IconSizeChrome
	tabIcon := kit.IconSizeControl
	microIcon := kit.IconSizeMicro
	sh.mu.RLock()
	closeLeft := sh.settings.EffectiveTabClosePosition() == config.TabCloseLeft
	hideIndicators := !sh.settings.ShowTabIndicatorsEnabled()
	sh.mu.RUnlock()
	kit.TitleTabBar(kit.TitleTabBarProps{
		Tokens:            tokens,
		Label:             sh.tr.T(i18n.KeyAppName),
		NewTabLabel:       sh.tr.T(i18n.KeyTabsNew),
		CloseButtonOnLeft: closeLeft,
		HideTabIndicators: hideIndicators,
		Tabs:              sh.titleBarTabs,
		ActiveID: func() string {
			_ = sh.activeTabRev.Get()
			if sh.settingsState.IsVisible() {
				return settingsui.TabID
			}
			if sh.isFactoryTabVisibleTracked() {
				return factoryTabID
			}
			if blankID := sh.activeBlankTab.Get(); blankID != "" {
				return blankID
			}
			if chatID := sh.activeChatTab.Get(); chatID != "" {
				return chatID
			}
			if sh.workspace == nil {
				return "legacy"
			}
			return sh.workspace.ActiveTabID()
		},
		Leading: func() {
			if sh.wb != nil {
				sh.renderTitleIconAction(tokens, "Toggle Sidebar", func() bool {
					return sh.wb.leftSidebar.IsOpen()
				}, func() {
					sh.newMenuOpen.Set(false)
					sh.ToggleSidebar()
				}, func() {
					ui.Dynamic(func() {
						if sh.wb.leftSidebar.Open.Get() {
							icons.Render(icons.SidebarClose, iconSize)
							return
						}
						icons.Render(icons.Sidebar, iconSize)
					})
				})
			}
		},
		RenderTabIcon: func(tab kit.TabItem) {
			if tab.ID == settingsui.TabID {
				return
			}
			if tab.ID == factoryTabID {
				icons.Render(icons.Zap, tabIcon)
				return
			}
			if strings.HasPrefix(tab.ID, blankTabPrefix) {
				icons.Render(icons.Plus, tabIcon)
				return
			}
			if strings.HasPrefix(tab.ID, chatTabPrefix) {
				iconName := tab.Icon
				if iconName == "" {
					iconName = icons.Agent
				}
				icons.Render(iconName, tabIcon)
				return
			}
			icons.Render(icons.Terminal, tabIcon)
		},
		RenderNewTab: func() {
			icons.Render(icons.Plus, tabIcon)
		},
		AfterNewTab: func() {
			r := tokens.Ruler
			menuBtn := ui.ButtonBase().Label("New Tab Menu").OnClick(func() {
				next := !sh.newMenuOpen.Peek()
				if next {
					sh.syncNewTabScopeDefault()
					sh.refreshNewTabEnvironmentsAsync()
				}
				sh.newMenuOpen.Set(next)
			}).Style(s.Dynamic(func() s.Attr {
				return titleBarActionStyle(
					tokens,
					sh.newMenuOpen.Get(),
					s.Width(26),
					s.Height(float32(r.IconButtonSize)),
					s.Justify(s.Center),
				)
			}))
			menuBtn.Children(func() {
				icons.Render(icons.ChevronDown, microIcon)
			})
			ui.PopoverBase(menuBtn, sh.newMenuOpen, func(panel ui.Element) {
				sh.renderNewTabMenuContent(tokens, panel)
			}, ui.Placement{Side: ui.SideBottom, Align: s.Start, Offset: 4})
		},
		RenderCloseTab: func() {
			icons.Render(icons.Close, microIcon)
		},
		OnSelect: func(id string) {
			sh.newMenuOpen.Set(false)
			if id == settingsui.TabID {
				sh.OpenSettings()
				return
			}
			if id == factoryTabID {
				sh.ActivateFactoryTab()
				return
			}
			if strings.HasPrefix(id, blankTabPrefix) {
				sh.ActivateBlankTab(id)
				return
			}
			if strings.HasPrefix(id, chatTabPrefix) {
				sh.ActivateChatTab(id)
				return
			}
			sh.settingsState.Active.Set(false)
			sh.clearFactoryTabActive()
			sh.activeChatTab.Set("")
			sh.activeBlankTab.Set("")
			_ = sh.SelectTab(id)
		},
		OnClose: func(id string) {
			if id == settingsui.TabID {
				sh.CloseSettings()
				return
			}
			if id == factoryTabID {
				sh.CloseFactoryPane()
				return
			}
			if strings.HasPrefix(id, blankTabPrefix) {
				sh.CloseBlankTab(id)
				return
			}
			if strings.HasPrefix(id, chatTabPrefix) {
				sh.CloseChatTab(id)
				return
			}
			_ = sh.CloseTab(id)
		},
		OnNewTab: func() {
			sh.newMenuOpen.Set(false)
			sh.OpenBlankTab()
		},
		OnMoveTab: sh.MoveTab,
		CanTearOutTab: func(tabID string) bool {
			return sh.CanTearOutTab(tabID)
		},
		OnTearOutTab: func(tabID string, grabOffsetX float32, _ ui.Point) {
			if sh.winMgr == nil {
				return
			}
			sh.postUI(func() {
				_, _ = sh.winMgr.TearOutTab(sh, tabID, grabOffsetX, true)
			})
		},
		OnDragSingleTab: func(_ string, _ float32, _ ui.Point) {
			if sh.winMgr == nil {
				return
			}
			sh.postUI(func() {
				sh.winMgr.DragSingleTab(sh)
			})
		},
		DropController: sh.tabBarDrop,
		Trailing: func() {
			sh.renderTitleHotUpdateActions(tokens)
			if sh.wb != nil {
				sh.renderTitleGitReviewButton(tokens)
				sh.renderTitleBoardButton(tokens)
			}
			sh.renderTitleIconAction(tokens, "Open Settings", func() bool {
				return sh.settingsState.IsVisible()
			}, func() {
				sh.newMenuOpen.Set(false)
				if sh.SettingsActive() {
					sh.CloseSettings()
					return
				}
				sh.OpenSettings()
			}, func() {
				icons.Render(icons.Settings, iconSize)
			})
			if sh.wb != nil {
				sh.renderTitleRightSidebarButton(tokens)
			}
		},
	})
}

func titleBarActionStyle(tokens kit.Tokens, active bool, extra ...s.Attr) s.Attr {
	p := tokens.Palette
	r := tokens.Ruler
	bg := s.Transparent
	fg := p.TextSub
	if active {
		bg = kit.Color(p.Surface2)
		fg = p.TextMain
	}
	attrs := make([]s.Attr, 0, len(extra)+11)
	attrs = append(attrs, extra...)
	attrs = append(attrs,
		s.Align(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(s.Transparent),
		s.TextColor(kit.Color(fg)),
		s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
		s.Pressed(s.Background(kit.Color(p.Surface3)), s.Scale(0.95)),
		kit.ButtonPressMotion(),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	return s.Of(attrs...)
}

func (sh *Shell) renderTitleIconAction(
	tokens kit.Tokens,
	label string,
	activeFn func() bool,
	onClick func(),
	content func(),
) {
	btnSize := float32(tokens.Ruler.IconButtonSize)
	ui.ButtonBase().Label(label).OnClick(onClick).Style(s.Dynamic(func() s.Attr {
		active := activeFn != nil && activeFn()
		return titleBarActionStyle(tokens, active, s.Size(btnSize), s.Justify(s.Center))
	})).Children(content)
}

func (sh *Shell) renderTitleGitReviewButton(tokens kit.Tokens) {
	r := tokens.Ruler
	iconSz := kit.IconSizeControl
	ui.ButtonBase().Label("Toggle Git Review").OnClick(func() {
		sh.newMenuOpen.Set(false)
		sh.settingsState.Active.Set(false)
		sh.ToggleGitReview()
	}).Style(s.Dynamic(func() s.Attr {
		active := sh.rightBoardOpen != nil && sh.rightBoardOpen.Get() &&
			sh.wb != nil && sh.wb.rightPane != nil && sh.wb.rightPane.Get() == RightDiff &&
			!sh.settingsState.IsVisible()
		return titleBarActionStyle(tokens, active, s.Height(float32(r.IconButtonSize)), s.Padding(0, 6), s.Gap(2))
	})).Children(func() {
		icons.Render(icons.GitDiff, iconSz)
		ui.Dynamic(func() {
			_ = sh.gitDiffRev.Get()
			_, _, added, deleted := sh.gitDiffSummary()
			ui.Untrack(func() struct{} {
				if added > 0 || deleted > 0 {
					kit.DiffStatsBadge(tokens, added, deleted)
				}
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderTitleBoardButton(tokens kit.Tokens) {
	r := tokens.Ruler
	iconSz := kit.IconSizeControl
	lbl := sh.T(i18n.KeyBoardToggle)
	ui.ButtonBase().Label(lbl).Tooltip(lbl).OnClick(func() {
		sh.newMenuOpen.Set(false)
		if sh.settingsState.IsActive() && sh.RightSidebarOpen() && sh.RightPane() == RightBoard {
			sh.settingsState.Active.Set(false)
			return
		}
		if !sh.RightSidebarOpen() || sh.RightPane() != RightBoard {
			sh.settingsState.Active.Set(false)
		}
		sh.ToggleRightBoard()
	}).Style(s.Dynamic(func() s.Attr {
		active := sh.rightBoardOpen != nil && sh.rightBoardOpen.Get() &&
			sh.wb != nil && sh.wb.rightPane != nil && sh.wb.rightPane.Get() == RightBoard &&
			!sh.settingsState.IsVisible()
		return titleBarActionStyle(tokens, active, s.Height(float32(r.IconButtonSize)), s.Padding(0, 6), s.Gap(4))
	})).Children(func() {
		icons.Render(icons.Pin, iconSz)
		ui.Dynamic(func() {
			count := 0
			if sh.boardsSig != nil {
				count = len(sh.boardsSig.Get())
			}
			ui.Untrack(func() struct{} {
				if count > 0 {
					kit.Badge(kit.BadgeProps{
						Tokens:  tokens,
						Text:    strconv.Itoa(count),
						Tone:    kit.BadgeAccent,
						Tabular: true,
					})
				}
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderTitleHotUpdateActions(tokens kit.Tokens) {
	if sh == nil || sh.hotUpdate == nil {
		return
	}
	hc := sh.hotUpdate
	r := tokens.Ruler
	iconSz := kit.IconSizeMicro

	ui.Show(hc.updateAvailable.Get, func() {
		ui.Dynamic(func() {
			ver := hc.availableVersion.Get()
			swapping := hc.swapInFlightSig.Get()
			ui.Untrack(func() struct{} {
				lbl := sh.T(i18n.KeyShellHotUpdateAvailable)
				if swapping {
					lbl = sh.T(i18n.KeyShellHotUpdateSwapping)
				}
				tip := sh.Tf(i18n.KeyShellHotUpdateTooltip, ver)
				ui.ButtonBase().Label(lbl).Tooltip(tip).OnClick(func() {
					if swapping {
						return
					}
					sh.newMenuOpen.Set(false)
					hc.TriggerHotSwap()
				}).Style(
					titleBarActionStyle(tokens, swapping, s.Height(float32(r.IconButtonSize)), s.Padding(0, 4), s.Gap(4)),
				).Children(func() {
					kit.Badge(kit.BadgeProps{
						Tokens: tokens,
						Text:   lbl,
						Tone:   kit.BadgeAccent,
						RenderIcon: func() {
							icons.Render(icons.Zap, iconSz)
						},
					})
				})
				return struct{}{}
			})
		})
	})

	ui.Show(hc.daemonUpgradePending.Get, func() {
		ui.Dynamic(func() {
			busy := hc.daemonUpgradeBusyCount.Get()
			ui.Untrack(func() struct{} {
				lbl := sh.T(i18n.KeyShellDaemonUpgradePending)
				tip := sh.Tf(i18n.KeyShellDaemonUpgradeTooltip, busy)
				ui.ButtonBase().Label(lbl).Tooltip(tip).OnClick(func() {
					sh.newMenuOpen.Set(false)
					hc.TriggerDaemonUpgrade(false)
				}).Style(
					titleBarActionStyle(tokens, false, s.Height(float32(r.IconButtonSize)), s.Padding(0, 4), s.Gap(4)),
				).Children(func() {
					kit.Badge(kit.BadgeProps{
						Tokens: tokens,
						Text:   lbl,
						Tone:   kit.BadgeWarning,
						RenderIcon: func() {
							icons.Render(icons.Refresh, iconSz)
						},
					})
				})
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderHotUpdateDialogs(tokens kit.Tokens) {
	if sh == nil || sh.hotUpdate == nil {
		return
	}
	hc := sh.hotUpdate
	p := tokens.Palette

	ui.DialogBase(hc.terminalGuardOpen, func(backdrop, panel ui.Element) {
		kit.StyleDialog(tokens, backdrop, panel, sh.T(i18n.KeyShellHotUpdateGuardTitle), 420)
		closeDlg := func() {
			hc.terminalGuardOpen.Set(false)
			sh.postUI(sh.focusActiveTerminal)
		}
		kit.DialogHeader(
			tokens,
			icons.Warning,
			sh.T(i18n.KeyShellHotUpdateGuardTitle),
			sh.T(i18n.KeyShellCloseDialog),
			closeDlg,
		)
		ui.Dynamic(func() {
			items := hc.terminalGuardItems.Get()
			ui.Untrack(func() struct{} {
				ui.Column().Style(s.Gap(6), s.Width(s.Fill)).Children(func() {
					ui.Text(sh.Tf(i18n.KeyShellHotUpdateGuardSummary, len(items))).Style(
						kit.ApplyUIFont(tokens.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
					)
					limit := min(len(items), 5)
					for i := range limit {
						it := items[i]
						ui.Text("• "+it.Title).Style(
							kit.MonoMicroAttrs(tokens, it.Title),
							s.TextColor(kit.Color(p.TextMain)),
							s.SingleLine(true),
						)
					}
				})
				return struct{}{}
			})
		})
		kit.DialogFooter(tokens, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    sh.T(i18n.KeyShellHotUpdateGuardLater),
				Label:   sh.T(i18n.KeyShellHotUpdateGuardLater),
				Variant: kit.ButtonGhost,
				OnClick: closeDlg,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    sh.T(i18n.KeyShellHotUpdateGuardConfirm),
				Label:   sh.T(i18n.KeyShellHotUpdateGuardConfirm),
				Variant: kit.ButtonDanger,
				OnClick: func() {
					hc.StartHotSwap()
				},
			})
		})
	})

	ui.DialogBase(hc.daemonConfirmOpen, func(backdrop, panel ui.Element) {
		kit.StyleDialog(tokens, backdrop, panel, sh.T(i18n.KeyShellDaemonUpgradeConfirmTitle), 420)
		closeDlg := func() {
			hc.daemonConfirmOpen.Set(false)
		}
		kit.DialogHeader(
			tokens,
			icons.Warning,
			sh.T(i18n.KeyShellDaemonUpgradeConfirmTitle),
			sh.T(i18n.KeyShellCloseDialog),
			closeDlg,
		)
		ui.Dynamic(func() {
			busy := hc.daemonUpgradeBusyCount.Get()
			ui.Untrack(func() struct{} {
				ui.Text(sh.Tf(i18n.KeyShellDaemonUpgradeConfirmBody, busy)).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
				return struct{}{}
			})
		})
		kit.DialogFooter(tokens, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    sh.T(i18n.KeyShellHotUpdateGuardLater),
				Label:   sh.T(i18n.KeyShellHotUpdateGuardLater),
				Variant: kit.ButtonGhost,
				OnClick: closeDlg,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  tokens,
				Text:    sh.T(i18n.KeyShellDaemonUpgradeForceNow),
				Label:   sh.T(i18n.KeyShellDaemonUpgradeForceNow),
				Variant: kit.ButtonDanger,
				OnClick: func() {
					hc.TriggerDaemonUpgrade(true)
				},
			})
		})
	})
}

func (sh *Shell) renderTitleRightSidebarButton(tokens kit.Tokens) {
	iconSize := kit.IconSizeChrome
	btnSize := float32(tokens.Ruler.IconButtonSize)
	tip := sh.T(i18n.KeyShellToggleRightSidebar)
	ui.ButtonBase().Label("Toggle Right Sidebar").Tooltip(tip).OnClick(func() {
		sh.newMenuOpen.Set(false)
		if sh.settingsState.IsActive() && sh.RightSidebarOpen() {
			sh.settingsState.Active.Set(false)
			return
		}
		if !sh.RightSidebarOpen() {
			sh.settingsState.Active.Set(false)
		}
		sh.ToggleRightSidebar()
	}).Style(s.Dynamic(func() s.Attr {
		active := sh.rightBoardOpen != nil && sh.rightBoardOpen.Get() && !sh.settingsState.IsVisible()
		return titleBarActionStyle(tokens, active, s.Size(btnSize), s.Justify(s.Center))
	})).Children(func() {
		ui.Dynamic(func() {
			if sh.rightBoardOpen != nil && sh.rightBoardOpen.Get() && !sh.settingsState.IsVisible() {
				icons.Render(icons.SidebarRightClose, iconSize)
				return
			}
			icons.Render(icons.SidebarRight, iconSize)
		})
	})
}

func (sh *Shell) renderNewTabMenuPopover(_ kit.Tokens) {
	ui.Show(sh.newMenuOpen.Get, func() {
		ui.ButtonBase().Label("Dismiss menu").OnClick(func() {
			sh.newMenuOpen.Set(false)
		}).Style(
			s.Position(s.Absolute),
			s.Insets(0),
			s.ZIndex(40),
			s.Background(s.Transparent),
		)
	})
}

func (sh *Shell) renderMenuItem(tokens kit.Tokens, iconName, label, shortcut string, onClick func()) {
	p := tokens.Palette
	r := tokens.Ruler
	hoverBg := kit.Color(p.Surface3)
	if p.Raw.IsLight {
		hoverBg = kit.Color(p.Surface2)
	}
	ui.ButtonBase().Label(label).OnClick(func() {
		sh.newMenuOpen.Set(false)
		if onClick != nil {
			onClick()
		}
	}).Style(
		s.Width(s.Fill),
		s.Height(32),
		s.Padding(0, 10),
		s.Gap(10),
		s.Align(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(s.Transparent),
		s.Hover(s.Background(hoverBg)),
		s.Pressed(s.Background(kit.Color(p.Surface3))),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 15)
			})
		}
		ui.Text(label).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(kit.CompactFontSize(tokens.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
		if shortcut != "" {
			ui.Text(shortcut).Style(
				kit.MonoMicroAttrs(tokens, shortcut),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
				s.NoShrink(true),
			)
		}
	})
}

func renderMenuSeparator(tokens kit.Tokens) {
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(float32(tokens.Ruler.PanelSeparatorWidth)),
		s.Margin(4, 0),
		s.Background(kit.Color(tokens.Palette.Outline)),
	)
}

func (sh *Shell) titleBarTabs() []kit.TabItem {
	_ = sh.tabsRev.Get()
	settingsOpen := sh.settingsState.Open.Get()
	chatEntries := sh.chatTabs.Get()
	var blankEntries []blankTabEntry
	if sh.blankTabs != nil {
		blankEntries = sh.blankTabs.Get()
	}
	var projectByID map[string]struct{ name, color string }
	if sh.wb != nil && sh.wb.projectsState != nil && sh.wb.projectsState.Catalog != nil {
		snap := sh.wb.projectsState.Catalog.Get()
		if len(snap.Projects) > 0 {
			projectByID = make(map[string]struct{ name, color string }, len(snap.Projects))
			for _, p := range snap.Projects {
				projectByID[p.ID] = struct{ name, color string }{name: p.DisplayName, color: p.BadgeColor}
			}
		}
	}
	groupForProject := func(projectID string) (string, string, string) {
		if projectID == "" {
			return "", "", ""
		}
		if meta, ok := projectByID[projectID]; ok {
			return projectID, meta.name, meta.color
		}
		return projectID, "", ""
	}

	termCount := 1
	var raw []termcontract.TabState
	if sh.workspace != nil {
		raw = sh.workspace.Tabs()
		termCount = len(raw)
	}
	factoryOpen := sh.factoryTabOpen != nil && sh.factoryTabOpen.Get() && sh.factoryVisibleTracked()
	totalTabs := termCount + len(chatEntries) + len(blankEntries)
	if factoryOpen {
		totalTabs++
	}
	if settingsOpen {
		totalTabs++
	}
	canCloseBlank := totalTabs > 1

	rawItems := make([]kit.TabItem, 0, totalTabs)
	byIdx := make(map[string]int, totalTabs)
	addItem := func(it kit.TabItem) {
		byIdx[it.ID] = len(rawItems)
		rawItems = append(rawItems, it)
	}

	if sh.workspace == nil {
		addItem(kit.TabItem{
			ID:       "legacy",
			Title:    sh.fallbackTabTitle(0, sh.activeCWD.Peek()),
			Closable: false,
		})
	} else {
		sh.mu.RLock()
		hasBindings := len(sh.tabWorkspace) > 0
		for i, tab := range raw {
			title := strings.TrimSpace(tab.Title)
			if isGenericShellTitle(title) {
				title = sh.fallbackTabTitle(i, tab.CWD)
			}
			var gid, glabel, gcolor string
			if hasBindings {
				if b, ok := sh.tabWorkspace[tab.ID]; ok && b.ProjectID != "" {
					gid, glabel, gcolor = groupForProject(b.ProjectID)
				}
			}
			addItem(kit.TabItem{
				ID:         tab.ID,
				Title:      title,
				Closable:   true,
				GroupID:    gid,
				GroupLabel: glabel,
				GroupColor: gcolor,
			})
		}
		sh.mu.RUnlock()
	}
	var defaultChatAgent string
	var defaultChatAgentLoaded bool
	for _, c := range chatEntries {
		gid, glabel, gcolor := groupForProject(c.ProjectID)
		if isBotChatSessionID(c.SessionID) && glabel == "" {
			glabel = sh.botNameForSessionID(c.SessionID)
		}
		agentID := ""
		if sh.wb != nil && sh.wb.ade != nil {
			if sess := sh.wb.ade.ChatSession(c.SessionID); sess != nil && sess.AgentID != nil {
				agentID = sess.AgentID.Get()
			}
		}
		if strings.TrimSpace(agentID) == "" {
			if !defaultChatAgentLoaded {
				sh.mu.RLock()
				defaultChatAgent = sh.settings.EffectiveChatDefaultAgent()
				sh.mu.RUnlock()
				defaultChatAgentLoaded = true
			}
			agentID = defaultChatAgent
		}
		addItem(kit.TabItem{
			ID:         c.ID,
			Title:      c.Title,
			Icon:       chatHarnessIconName(agentID),
			Closable:   true,
			GroupID:    gid,
			GroupLabel: glabel,
			GroupColor: gcolor,
		})
	}
	for _, b := range blankEntries {
		gid, glabel, gcolor := groupForProject(b.ProjectID)
		addItem(kit.TabItem{
			ID:         b.ID,
			Title:      b.Title,
			Closable:   canCloseBlank,
			GroupID:    gid,
			GroupLabel: glabel,
			GroupColor: gcolor,
		})
	}
	if factoryOpen {
		addItem(kit.TabItem{
			ID:       factoryTabID,
			Title:    sh.factoryTabTitle(),
			Icon:     icons.Zap,
			Closable: true,
		})
	}

	sh.mu.Lock()
	items := sh.orderTitleBarTabsLocked(rawItems, byIdx)
	sh.mu.Unlock()
	if settingsOpen {
		items = append(items, kit.TabItem{
			ID:       settingsui.TabID,
			Title:    sh.tr.T(i18n.KeySettingsTitle),
			Closable: true,
		})
	}
	return items
}

func (sh *Shell) orderTitleBarTabsLocked(rawItems []kit.TabItem, byIdx map[string]int) []kit.TabItem {
	items := make([]kit.TabItem, 0, len(rawItems)+1)
	if len(sh.tabOrder) == len(rawItems) {
		var stackSeen [32]bool
		seen := stackSeen[:0]
		if len(rawItems) <= len(stackSeen) {
			seen = stackSeen[:len(rawItems)]
		} else {
			seen = make([]bool, len(rawItems))
		}
		matched := true
		for _, id := range sh.tabOrder {
			idx, ok := byIdx[id]
			if !ok || seen[idx] {
				matched = false
				break
			}
			seen[idx] = true
			items = append(items, rawItems[idx])
		}
		if matched {
			return items
		}
		items = items[:0]
	}
	present := make([]string, len(rawItems))
	for i := range rawItems {
		present[i] = rawItems[i].ID
	}
	orderedIDs := sh.syncTabOrderLocked(present, func(id string) string {
		if idx, ok := byIdx[id]; ok {
			return rawItems[idx].GroupID
		}
		return ""
	})
	for _, id := range orderedIDs {
		if idx, ok := byIdx[id]; ok {
			items = append(items, rawItems[idx])
		}
	}
	return items
}

func (sh *Shell) fallbackTabTitle(idx int, cwd string) string {
	clean := strings.TrimSpace(cwd)
	if clean == "" {
		clean = strings.TrimSpace(sh.activeCWD.Peek())
	}
	if clean != "" {
		base := filepath.Base(clean)
		if base != "" && base != "." && base != string(filepath.Separator) {
			return base
		}
		return clean
	}
	return fmt.Sprintf("%s %d", sh.tr.T(i18n.KeyTabsUntitled), idx+1)
}

func chatHarnessIconName(agent string) string {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "codex":
		return icons.ProviderCodex
	case "pi":
		return icons.ProviderPi
	case "claude":
		return icons.ProviderClaude
	case "agy", "antigravity":
		return icons.ProviderAntigravity
	case "opencode":
		return icons.CodeFile
	case "hermes":
		return icons.ProviderHermes
	case "agui":
		return icons.Globe
	default:
		return icons.Agent
	}
}

func isGenericShellTitle(title string) bool {
	if title == "" {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(title))
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(low, `\`, "/")))
	switch base {
	case "terminal", "pwsh", "pwsh.exe", "powershell", "powershell.exe",
		"cmd", "cmd.exe", "bash", "zsh", "fish", "sh":
		return true
	}
	return strings.HasPrefix(low, "windows powershell") || strings.HasPrefix(low, "powershell ")
}

func (sh *Shell) renderTerminalPane(tokens kit.Tokens) {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		sh.renderFindBar(tokens)
		if sh.workspace != nil {
			ui.Box().Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.MinHeight(0),
			).Children(func() {
				sh.workspace.View()
			})
		} else {
			ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.Padding(12)).Children(func() {
				ui.Text(sh.tr.T(i18n.KeySplitsTerminalUnavailable)).Style(
					s.TextColor(s.Palette.TextMuted),
				)
			})
		}
		if sh.wb != nil {
			sh.renderToolbelt(tokens)
		}
	})
}

func (sh *Shell) renderInspectorPane(
	tokens kit.Tokens,
	dir termcontract.SplitDirection,
	swapped bool,
) {
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	borderAttr := s.BorderWidth(0, 0, 0, sep)
	if dir == termcontract.SplitVertical {
		if swapped {
			borderAttr = s.BorderWidth(0, 0, sep, 0)
		} else {
			borderAttr = s.BorderWidth(sep, 0, 0, 0)
		}
	} else if swapped {
		borderAttr = s.BorderWidth(0, sep, 0, 0)
	}
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		borderAttr,
		s.BorderColor(kit.Color(tokens.Palette.Outline)),
	).Children(func() {
		ui.Dynamic(func() {
			pane := sh.inspector.Get()
			ui.Untrack(func() struct{} {
				switch pane {
				case PaneBlank:
					sh.renderClosableInspector(tokens, sh.T(i18n.KeyShellNewTab), icons.Plus, func() {
						sh.renderSplitBlankPane(tokens)
					})
					return struct{}{}
				case PaneTerminal:
					sh.renderClosableInspector(tokens, sh.T(i18n.KeyPaletteCategoryTerminal), icons.Terminal, func() {
						sh.renderTerminalPane(tokens)
					})
					return struct{}{}
				case PanePreview:
					if sh.wb != nil {
						sh.renderPreviewPane(tokens)
						return struct{}{}
					}
				case PaneReview:
					if sh.wb != nil {
						sh.renderReviewPane(false)
						return struct{}{}
					}
				case PaneDeclarative:
					if sh.wb != nil {
						sh.renderDeclarativePane()
						return struct{}{}
					}
				case PaneApprovals:
					if sh.wb != nil {
						sh.renderApprovalsPane(tokens)
						return struct{}{}
					}
				case PaneChat:
					if sh.wb != nil {
						sh.renderClosableInspectorWithClose(
							tokens,
							sh.T(i18n.KeyChatTitle),
							icons.Agent,
							sh.CloseSplitChat,
							func() { sh.renderSplitChatPane(tokens) },
						)
						return struct{}{}
					}
				case PaneBotHome:
					if sh.wb != nil && sh.BotsEnabled() {
						sh.renderBotHomePane(tokens)
						return struct{}{}
					}
				case PaneDiff:
					sh.renderClosableInspector(tokens, sh.inspectorURI, icons.GitDiff, sh.renderDiffPane)
					return struct{}{}
				}
				sh.renderClosableInspectorWithLeading(tokens, sh.inspectorURI, func() {
					if strings.TrimSpace(sh.inspectorURI) != "" {
						icons.RenderFileIcon(sh.inspectorURI, kit.IconSizeControl)
						return
					}
					icons.Render(icons.FileCode, kit.IconSizeControl)
				}, func() {
					sh.SetMode(ModeTerminal)
				}, sh.renderEditorPane)
				return struct{}{}
			})
		})
	})
}

func (sh *Shell) renderClosableInspector(
	tokens kit.Tokens,
	title, iconName string,
	body func(),
) {
	sh.renderClosableInspectorWithClose(tokens, title, iconName, func() {
		sh.SetMode(ModeTerminal)
	}, body)
}

func (sh *Shell) renderClosableInspectorWithClose(
	tokens kit.Tokens,
	title, iconName string,
	onClose func(),
	body func(),
) {
	sh.renderClosableInspectorWithLeading(tokens, title, func() {
		icons.Render(iconName, kit.IconSizeControl)
	}, onClose, body)
}

func (sh *Shell) renderClosableInspectorWithLeading(
	tokens kit.Tokens,
	title string,
	leading func(),
	onClose func(),
	body func(),
) {
	iconSize := kit.IconSizeControl
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		kit.PanelHeader(kit.PanelHeaderProps{
			Tokens:  tokens,
			Title:   title,
			Leading: leading,
			Actions: func() {
				if sh.Mode() == ModeSplit {
					kit.IconButton(kit.IconButtonProps{
						Tokens:   tokens,
						Label:    "Swap split panes",
						Tooltip:  sh.tr.T(i18n.KeySplitsSwapPanes),
						Icon:     icons.Swap,
						IconSize: iconSize,
						OnClick: func() {
							sh.SwapSplitPanes()
						},
					})
				}
				kit.CloseButton(tokens, "Close panel", kit.IconButtonStandard, func() {
					if onClose != nil {
						onClose()
					}
				})
			},
		})
		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(body)
	})
}

func (sh *Shell) renderEditorPane() {
	editor.View(sh.EditorState()).Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	)
}

func (sh *Shell) renderDiffPane() {
	editor.DiffView(sh.DiffState()).Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	)
}

func (sh *Shell) renderCommandPalette(tokens kit.Tokens) {
	kit.CommandPalette(kit.CommandPaletteProps{
		Tokens:      tokens,
		State:       sh.paletteState,
		Label:       sh.tr.T(i18n.KeyPaletteTitle),
		Placeholder: sh.tr.T(i18n.KeyPalettePlaceholder),
		EmptyText:   sh.tr.T(i18n.KeyPaletteNoResults),
		Items:       sh.commandItems,
		OnExecute:   sh.executeCommand,
		OnClose: func() {
			sh.postUI(sh.focusActiveTerminal)
		},
	})
}

func (sh *Shell) shortcutFor(action string) string {
	sh.mu.RLock()
	km := sh.keymap
	sh.mu.RUnlock()
	if km == nil {
		return ""
	}
	if kb, ok := km.BindingFor(action); ok {
		return kb.Chord
	}
	return ""
}

func (sh *Shell) commandItems() []kit.CommandItem {
	items := []kit.CommandItem{
		{
			ID:       config.ActionNewTab,
			Title:    sh.tr.T(i18n.KeyTabsNew),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Shortcut: sh.shortcutFor(config.ActionNewTab),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionCloseTab,
			Title:    sh.tr.T(i18n.KeyTabsClose),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Shortcut: sh.shortcutFor(config.ActionCloseTab),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionUndoCloseTab,
			Title:    sh.tr.T(i18n.KeyTabsUndoClose),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Shortcut: sh.shortcutFor(config.ActionUndoCloseTab),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionSplitV,
			Title:    sh.tr.T(i18n.KeySplitsVertical),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Shortcut: sh.shortcutFor(config.ActionSplitV),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionSplitH,
			Title:    sh.tr.T(i18n.KeySplitsHorizontal),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Shortcut: sh.shortcutFor(config.ActionSplitH),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       "splits.swap",
			Title:    sh.tr.T(i18n.KeySplitsSwapPanes),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Keywords: "split swap panes exchange left right top bottom 交换 分屏 位置 左右 上下",
			Disabled: !sh.CanSwapSplitPanes(),
		},
		{
			ID:       config.ActionClosePane,
			Title:    sh.tr.T(i18n.KeySplitsClosePane),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Shortcut: sh.shortcutFor(config.ActionClosePane),
			Disabled: sh.workspace == nil,
		},
		{
			ID:       config.ActionFindBar,
			Title:    sh.tr.T(i18n.KeyFindTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTerminal),
			Shortcut: sh.shortcutFor(config.ActionFindBar),
		},
		{
			ID:       "workbench.files",
			Title:    sh.tr.T(i18n.KeyFilesTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "files sidebar tree explorer",
		},
		{
			ID:       "workbench.projects",
			Title:    sh.tr.T(i18n.KeyProjectsTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryProjects),
			Keywords: "projects sessions resume",
		},
		{
			ID:       "workbench.preview",
			Title:    sh.tr.T(i18n.KeyFilesPreviewTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "preview file image markdown",
		},
		{
			ID:       "workbench.review",
			Title:    sh.tr.T(i18n.KeyGitReviewTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryGit),
			Keywords: "git review diff worktree",
		},
		{
			ID:       config.ActionSettings,
			Title:    sh.T(i18n.KeyShellOpenSettings),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "settings preferences appearance theme font input 设置 偏好",
			Shortcut: sh.shortcutFor(config.ActionSettings),
		},
		{
			ID:       "chat.new",
			Title:    sh.tr.T(i18n.KeyChatNewTab),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Keywords: "chat native agent conversation 对话 聊天",
		},
		{
			ID:       "window.new",
			Title:    sh.T(i18n.KeyShellNewWindow),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Keywords: "window new separate multi 新建 窗口 独立",
			Disabled: sh.winMgr == nil,
		},
		{
			ID:       "window.move_tab_to_new",
			Title:    sh.T(i18n.KeyShellMoveTabToNewWindow),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTabs),
			Keywords: "window tear detach move tab pop out 拖出 标签 独立 窗口",
			Disabled: !sh.CanTearOutTab(sh.activeDetachableTabID()),
		},
		{
			ID:       "chat.split",
			Title:    sh.tr.T(i18n.KeyChatSplitRight),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryPanes),
			Keywords: "chat split right btw 对话 分屏",
		},
		{
			ID:       config.ActionReasoningEffortDown,
			Title:    sh.tr.T(i18n.KeySettingsKbReasoningEffortDown),
			Subtitle: sh.tr.T(i18n.KeyChatTitle),
			Keywords: "chat reasoning effort thinking lower decrease 推理 思考 档位 降低",
			Shortcut: sh.shortcutFor(config.ActionReasoningEffortDown),
			Disabled: sh.activeChatSessionForShortcuts() == nil,
		},
		{
			ID:       config.ActionReasoningEffortUp,
			Title:    sh.tr.T(i18n.KeySettingsKbReasoningEffortUp),
			Subtitle: sh.tr.T(i18n.KeyChatTitle),
			Keywords: "chat reasoning effort thinking higher increase 推理 思考 档位 提高",
			Shortcut: sh.shortcutFor(config.ActionReasoningEffortUp),
			Disabled: sh.activeChatSessionForShortcuts() == nil,
		},
		{
			ID:       "bots.home",
			Title:    sh.tr.T(i18n.KeyBotsHome),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "bots home assistant plugin 机器人 主页",
			Disabled: !sh.BotsEnabled(),
		},
		{
			ID:       "bots.chief_of_staff",
			Title:    sh.tr.T(i18n.KeyBotsChiefOfStaff),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "bots chief of staff digest needs you 机器人 总管 简报",
			Disabled: !sh.BotsEnabled(),
		},
		{
			ID:       "ade.approvals",
			Title:    sh.T(i18n.KeyShellAdeApprovalsPanel),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryView),
			Keywords: "ade approvals policy l2 l3 审批",
		},
		{
			ID:       "ade.deactivate_optional",
			Title:    sh.T(i18n.KeyShellAdeDeactivateOptionalModules),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "ade deactivate baseline terminal zero overhead 停用",
		},
		{
			ID:       config.ActionRichInput,
			Title:    sh.tr.T(i18n.KeyToolbeltRichInputTitle),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryTerminal),
			Shortcut: sh.shortcutFor(config.ActionRichInput),
		},
		{
			ID:       "theme.campbell",
			Title:    sh.T(i18n.KeyShellThemeWindowsTerminalCampbell),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "theme dark campbell default 主题 深色",
		},
		{
			ID:       "theme.dark",
			Title:    sh.T(i18n.KeyShellThemeDark),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "theme dark 主题 深色",
		},
		{
			ID:       "theme.light",
			Title:    sh.T(i18n.KeyShellThemeLight),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "theme light 主题 浅色",
		},
		{
			ID:       "locale.en",
			Title:    sh.T(i18n.KeyShellLanguageEnglishEn),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "locale language english 语言 英文",
		},
		{
			ID:       "locale.zh-CN",
			Title:    sh.T(i18n.KeyShellLanguageZhCn),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategorySettings),
			Keywords: "locale language chinese zh 语言 中文",
		},
		{
			ID:       "project.new_workspace",
			Title:    sh.T(i18n.KeyCommonNewWorkspace),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryProjects),
			Keywords: "workspace worktree project new create 工作区 项目",
			Shortcut: "Ctrl+Shift+N",
		},
		{
			ID:       "project.add",
			Title:    sh.T(i18n.KeyProjectsNewProject),
			Subtitle: sh.tr.T(i18n.KeyPaletteCategoryProjects),
			Keywords: "project repo folder clone add 项目 仓库",
		},
	}
	if sh.wb != nil && sh.wb.projectsState != nil && sh.wb.projectsState.Catalog != nil {
		snap := sh.wb.projectsState.Catalog.Peek()
		projNames := make(map[string]string, len(snap.Projects))
		for _, p := range snap.Projects {
			projNames[p.ID] = p.DisplayName
		}
		for _, ws := range snap.Workspaces {
			if ws.ArchivedAt != nil && strings.TrimSpace(*ws.ArchivedAt) != "" {
				continue
			}
			pName := projNames[ws.ProjectID]
			wsLabel := firstNonEmptyString(ws.DisplayName, ws.Branch, ws.Path)
			items = append(items, kit.CommandItem{
				ID:       "jump.workspace:" + ws.ProjectID + ":" + ws.ID,
				Title:    pName + " / " + wsLabel,
				Subtitle: sh.T(i18n.KeyShellWorkspace2) + " · " + ws.EnvID,
				Keywords: strings.Join([]string{pName, ws.Branch, ws.DisplayName, ws.Path, ws.EnvID}, " "),
			})
			for _, cs := range ws.ChatSessions {
				items = append(items, kit.CommandItem{
					ID:       "jump.chat:" + ws.ProjectID + ":" + ws.ID + ":" + cs.SessionID,
					Title:    firstNonEmptyString(cs.Title, cs.Agent),
					Subtitle: pName + " / " + wsLabel + " · " + cs.Agent,
					Keywords: strings.Join([]string{pName, wsLabel, cs.Title, cs.Agent, cs.Status}, " "),
				})
			}
		}
	}
	if sh.BotsEnabled() && sh.wb != nil && sh.wb.ade != nil {
		if mod := sh.wb.ade.BotsModule(); mod != nil {
			for _, b := range mod.State.Bots.Peek() {
				items = append(items, kit.CommandItem{
					ID:       "jump.bot:" + b.ID,
					Title:    b.Name,
					Subtitle: sh.T(i18n.KeyBotsTitle) + " · " + b.Agent,
					Keywords: strings.Join([]string{"bot", b.Name, b.Slug, b.Agent, b.Model}, " "),
				})
				for _, ch := range b.Chats {
					if ch.IsDefault || strings.EqualFold(ch.ID, "default") {
						continue
					}
					chatLbl := botsui.FormatBotSessionTitle(sh.Tokens(), ch.Title)
					items = append(items, kit.CommandItem{
						ID:       "jump.bot_chat:" + b.ID + ":" + ch.ID,
						Title:    b.Name + " · " + chatLbl,
						Subtitle: sh.T(i18n.KeyBotsTitle),
						Keywords: strings.Join([]string{"bot", "session", b.Name, ch.Title, chatLbl}, " "),
					})
				}
			}
		}
	}
	if sh.FactoryVisible() {
		items = append(items, kit.CommandItem{
			ID:       "factory.open",
			Title:    sh.T(i18n.KeyFactoryTitle),
			Subtitle: sh.T(i18n.KeyFactorySidebarLabel),
			Keywords: "factory blueprint dag pipeline",
		})
	}
	return items
}

func (sh *Shell) executeCommand(item kit.CommandItem) {
	ctx := context.Background()
	switch item.ID {
	case config.ActionNewTab:
		sh.settingsState.Active.Set(false)
		_, _ = sh.NewTab(ctx)
	case config.ActionCloseTab:
		sh.closeActiveTabOrSettings()
	case config.ActionUndoCloseTab:
		sh.settingsState.Active.Set(false)
		_, _ = sh.UndoCloseTab(ctx)
	case config.ActionSplitV:
		sh.settingsState.Active.Set(false)
		_, _ = sh.SplitActivePane(ctx, termcontract.SplitHorizontal)
	case config.ActionSplitH:
		sh.settingsState.Active.Set(false)
		_, _ = sh.SplitActivePane(ctx, termcontract.SplitVertical)
	case "splits.swap":
		sh.SwapSplitPanes()
	case config.ActionClosePane:
		_ = sh.CloseActivePane()
	case config.ActionFindBar:
		sh.settingsState.Active.Set(false)
		sh.OpenFind()
	case config.ActionSettings:
		sh.OpenSettings()
	case "workbench.files":
		if sh.wb != nil {
			sh.settingsState.Active.Set(false)
			sh.ToggleLeftPane(LeftFiles)
		}
	case "workbench.projects":
		if sh.wb != nil {
			sh.settingsState.Active.Set(false)
			sh.ToggleLeftPane(LeftProjects)
		}
	case "workbench.preview":
		sh.settingsState.Active.Set(false)
		sh.openInspectorPane(PanePreview)
	case "workbench.review":
		sh.settingsState.Active.Set(false)
		sh.ToggleGitReview()
	case "chat.new":
		sh.LaunchChatForScope(newTabScopeGroup, "")
	case "window.new":
		sh.OpenNewWindow()
	case "window.move_tab_to_new":
		sh.MoveActiveTabToNewWindow()
	case "chat.split":
		sh.OpenSplitChat("")
	case config.ActionReasoningEffortDown:
		sh.stepActiveChatEffort(-1)
	case config.ActionReasoningEffortUp:
		sh.stepActiveChatEffort(1)
	case "bots.home":
		sh.OpenBotHomePane("")
	case "bots.chief_of_staff":
		sh.OpenChiefOfStaffPane()
	case "factory.open":
		if sh.FactoryVisible() {
			sh.OpenLeftPane(LeftFactories)
			sh.OpenFactoryPane("")
		}
	case "ade.approvals":
		sh.settingsState.Active.Set(false)
		sh.OpenApprovalsPane()
	case "ade.deactivate_optional":
		_ = sh.DeactivateAllOptional(ctx)
		sh.postUI(sh.focusActiveTerminal)
	case config.ActionRichInput:
		if sh.wb != nil {
			sh.wb.toolbeltState.ToggleRichInput()
		}
	case "theme.campbell":
		_ = sh.SetTheme(config.ThemeRef{ID: theme.CampbellThemeID})
		sh.postUI(sh.focusActiveTerminal)
	case "theme.dark":
		_ = sh.SetTheme(config.ThemeRef{ID: theme.DarkThemeID})
		sh.postUI(sh.focusActiveTerminal)
	case "theme.light":
		_ = sh.SetTheme(config.ThemeRef{ID: theme.LightThemeID})
		sh.postUI(sh.focusActiveTerminal)
	case "locale.en":
		sh.SetLocale(config.LocaleEN)
		sh.postUI(sh.focusActiveTerminal)
	case "locale.zh-CN":
		sh.SetLocale(config.LocaleZhCN)
		sh.postUI(sh.focusActiveTerminal)
	case "project.new_workspace":
		sh.OpenNewWorkspaceDialog("", "")
	case "project.add":
		sh.OpenAddProjectDialog("", "", "")
	default:
		if rest, ok := strings.CutPrefix(item.ID, "jump.workspace:"); ok {
			if pid, wid, split := strings.Cut(rest, ":"); split {
				sh.activateProjectWorkspace(pid, wid)
			}
		} else if rest, ok := strings.CutPrefix(item.ID, "jump.chat:"); ok {
			parts := strings.SplitN(rest, ":", 3)
			if len(parts) == 3 {
				sh.activateWorkspaceChatSession(parts[0], parts[1], parts[2])
			}
		} else if botID, ok := strings.CutPrefix(item.ID, "jump.bot:"); ok {
			sh.SelectBotFromUI(botID)
		} else if rest, ok := strings.CutPrefix(item.ID, "jump.bot_chat:"); ok {
			if botID, chatID, split := strings.Cut(rest, ":"); split {
				sh.OpenBotChatTab(botID, chatID, "", true)
			}
		}
	}
}

const defaultEditorSample = `package desktop

// NeoWarp ADE P1a native desktop shell.
const (
	TitleBarHeight    = 34
	TerminalScrollMiB = 4
)
`

const defaultDiffOldSample = `package desktop

// Legacy baseline configuration.
const (
	TitleBarHeight    = 32
	TerminalScrollMiB = 10
	ImageLimit        = 0
)
`

const defaultDiffNewSample = `package desktop

// NeoWarp ADE P1a native verification baseline.
const (
	TitleBarHeight    = 34
	TerminalScrollMiB = 4
	ImageLimit        = -1
)
`
