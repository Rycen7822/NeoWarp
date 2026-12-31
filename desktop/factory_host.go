package desktop

import (
	"context"
	"strings"
	"sync"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	factoryui "github.com/Rycen7822/NeoWarp/desktop/factory"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/review"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/egoist/mygo/ui"
)

// FactoryEnabled reports whether Settings.FactoryPlugin.Enabled is currently active.
func (sh *Shell) FactoryEnabled() bool {
	if sh == nil || sh.factoryDeactivated.Load() {
		return false
	}
	return sh.Settings().FactoryPlugin.Enabled
}

// FactoryVisible reports whether LeftFactories and PaneFactory should be shown in the shell.
func (sh *Shell) FactoryVisible() bool {
	if sh == nil {
		return false
	}
	return sh.FactoryEnabled() || sh.factoryOnline.Load()
}

// SyncFactoryOnline updates the atomic online mirror and marshals factoryOnlineSig onto the UI thread.
func (sh *Shell) SyncFactoryOnline(online bool) {
	if sh == nil || sh.closed.Load() {
		return
	}
	sh.factoryOnline.Store(online)
	sh.postSurfaceUI(func() {
		if sh.closed.Load() {
			return
		}
		if sh.factoryOnlineSig != nil {
			sh.factoryOnlineSig.Set(sh.factoryOnline.Load())
		}
	})
}

func (sh *Shell) factoryVisibleTracked() bool {
	if sh == nil {
		return false
	}
	if sh.factoryEnabledSig != nil {
		_ = sh.factoryEnabledSig.Get()
	}
	online := sh.factoryOnline.Load()
	if sh.factoryOnlineSig != nil {
		online = sh.factoryOnlineSig.Get() || online
	}
	if sh.factoryDeactivated.Load() {
		return online
	}
	return sh.Settings().FactoryPlugin.Enabled || online
}

// SyncFactoryConfigVisibility reconciles LeftFactories and PaneFactory visibility after settings change.
func (sh *Shell) SyncFactoryConfigVisibility(enabled bool) {
	if sh == nil {
		return
	}
	sh.factoryDeactivated.Store(false)
	if sh.factoryEnabledSig != nil {
		sh.factoryEnabledSig.Set(enabled)
	}
	if !enabled {
		sh.factoryOnline.Store(false)
		if sh.factoryOnlineSig != nil {
			sh.factoryOnlineSig.Set(false)
		}
		sh.dismissFactorySurfaceUI()
		sh.closeFactoryHost()
		sh.bumpChrome()
		return
	}
	sh.ensureFactoryState()
	sh.refreshFactoriesIfConnectedAsync()
	sh.bumpChrome()
}

// SetFactoryPluginEnabled toggles Software Factory visibility cleanly without spawning in basic mode.
func (sh *Shell) SetFactoryPluginEnabled(enabled bool) {
	if sh == nil {
		return
	}
	sh.mutateSettings(func(st *config.Settings) {
		st.FactoryPlugin.Enabled = enabled
	})
	sh.SyncFactoryConfigVisibility(enabled)
}

func (sh *Shell) dismissFactorySurfaceUI() {
	if sh.wb != nil && sh.wb.leftPane != nil && sh.wb.leftPane.Peek() == LeftFactories {
		sh.wb.leftPane.Set(LeftWorkspace)
	}
	if sh.inspector != nil && sh.inspector.Peek() == PaneFactory {
		sh.inspector.Set(PaneEditor)
		if sh.mode != nil && sh.mode.Peek() == ModeSplit {
			sh.SetMode(ModeTerminal)
		}
	}
}

func (sh *Shell) existingFactoryState() *factoryui.State {
	if sh == nil {
		return nil
	}
	sh.factoryMu.Lock()
	st := sh.factoryState
	sh.factoryMu.Unlock()
	return st
}

func (sh *Shell) ensureFactoryState() *factoryui.State {
	if sh == nil {
		return nil
	}
	sh.factoryMu.Lock()
	st := sh.factoryState
	if st == nil {
		st = factoryui.NewState()
		sh.factoryState = st
	}
	sh.factoryMu.Unlock()
	return st
}

// FactoryState returns the Factory UI state when Factory is enabled or already initialized.
func (sh *Shell) FactoryState() *factoryui.State {
	if sh == nil {
		return nil
	}
	if st := sh.existingFactoryState(); st != nil {
		return st
	}
	if !sh.FactoryVisible() {
		return nil
	}
	return sh.ensureFactoryState()
}

func (sh *Shell) closeFactoryHost() {
	if sh == nil {
		return
	}
	sh.factoryMu.Lock()
	st := sh.factoryState
	sh.factoryState = nil
	sh.factoryMu.Unlock()
	if st != nil {
		st.Close()
	}
}

func (sh *Shell) resetFactoryHostState() {
	if sh == nil {
		return
	}
	sh.factoryDeactivated.Store(true)
	sh.factoryOnline.Store(false)
	if sh.factoryEnabledSig != nil {
		sh.factoryEnabledSig.Set(false)
	}
	if sh.factoryOnlineSig != nil {
		sh.factoryOnlineSig.Set(false)
	}
	sh.dismissFactorySurfaceUI()
	sh.closeFactoryHost()
}

// OpenFactoryPane opens PaneFactory in split mode and selects factoryID when non-empty.
func (sh *Shell) OpenFactoryPane(factoryID string) *factoryui.State {
	return sh.OpenFactoryPaneWithDir(factoryID, sh.SplitDirection())
}

// OpenFactoryPaneWithDir opens PaneFactory using the specified horizontal or vertical split direction.
func (sh *Shell) OpenFactoryPaneWithDir(factoryID string, dir termcontract.SplitDirection) *factoryui.State {
	if sh == nil || !sh.FactoryVisible() {
		return nil
	}
	st := sh.ensureFactoryState()
	if fid := strings.TrimSpace(factoryID); fid != "" {
		st.SelectedFactoryID.Set(fid)
	}
	sh.settingsState.Active.Set(false)
	sh.clearProjectSidebarSelection()
	if sh.splitDir != nil && isValidSplitDir(dir) {
		sh.splitDir.Set(dir)
	}
	sh.openInspectorPane(PaneFactory)
	sh.refreshFactoriesIfConnectedAsync()
	return st
}

// CloseFactoryPane closes PaneFactory back to terminal/primary mode.
func (sh *Shell) CloseFactoryPane() {
	if sh == nil {
		return
	}
	if sh.inspector != nil && sh.inspector.Peek() == PaneFactory {
		sh.inspector.Set(PaneEditor)
	}
	if sh.mode != nil && sh.mode.Peek() == ModeSplit {
		sh.SetMode(ModeTerminal)
	}
}

// OpenFactoryStageChat opens a stage's live neowarp-agent session in native desktop/chat alongside PaneFactory.
func (sh *Shell) OpenFactoryStageChat(sessionID, title string) *chatui.SessionState {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	cleanSess := strings.TrimSpace(sessionID)
	if cleanSess == "" {
		return nil
	}
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = sh.T(i18n.KeyFactoryTitle) + " · " + cleanSess
	}
	tabID := chatTabPrefix + cleanSess
	sess := sh.openConfiguredChatSessionWithOptions(cleanSess, cleanTitle, chatOpenOptions{SkipProbe: true})
	if sess == nil {
		return nil
	}
	if cleanTitle != "" {
		sess.Title.Set(cleanTitle)
	}
	if sh.wb.ade.DaemonConnected() {
		if len(sess.Rows.Peek()) == 0 {
			go sh.hydrateChatHistoryAsync(sess)
		} else {
			sh.subscribeChatSessionAsync(sess)
		}
	}
	entries := sh.chatTabs.Peek()
	if existing, idx, exists := findChatTab(entries, tabID); !exists {
		next := append([]chatTabEntry(nil), entries...)
		next = append(next, chatTabEntry{ID: tabID, SessionID: cleanSess, Title: cleanTitle})
		sh.chatTabs.Set(next)
		sh.insertTabInOrder(tabID, "")
		sh.bumpTabs()
	} else if existing.Title != cleanTitle && cleanTitle != "" {
		next := append([]chatTabEntry(nil), entries...)
		next[idx].Title = cleanTitle
		sh.chatTabs.Set(next)
		sh.bumpTabs()
	}
	sh.ActivateChatTab(tabID)
	return sess
}

// OpenFactoryStageDiff targets worktreeDir and baseRef in desktop/review and opens the Option-C Diff sidebar.
func (sh *Shell) OpenFactoryStageDiff(worktreeDir, baseRef string) {
	if sh == nil || sh.wb == nil || sh.wb.reviewState == nil {
		return
	}
	root := strings.TrimSpace(worktreeDir)
	if root == "" {
		root = sh.activeWorkspaceRoot()
	}
	if root != "" {
		sh.setReviewTarget(workspace.Host{Kind: workspace.HostLocal, ID: "local"}, root)
	}
	if ref := strings.TrimSpace(baseRef); ref != "" {
		sh.wb.reviewState.SetComparisonMode(review.CompareMergeBase, ref)
	}
	sh.settingsState.Active.Set(false)
	sh.OpenRightSidebar(RightDiff)
	if root != "" {
		sh.runGitRefresh(root, "", true)
	}
}

// PinFactoryBoardSummary pins a read-only OpenUI Factory card to desktop/boards (inheriting Feishu CardKit sync).
func (sh *Shell) PinFactoryBoardSummary(factoryID, title, subtitle, openUISource string) {
	if sh == nil || sh.closed.Load() {
		return
	}
	fid := strings.TrimSpace(factoryID)
	src := strings.TrimSpace(openUISource)
	if src == "" {
		if st := sh.existingFactoryState(); st != nil {
			snap := st.CaptureSnapshot()
			item := factoryui.FactoryItem{ID: fid, Name: title}
			if snap.SelectedFactory != nil {
				item = *snap.SelectedFactory
			}
			src = factoryui.BuildFactoryBoardSummary(factoryui.BoardSummaryInput{
				Factory: item,
				Run:     snap.ActiveRun,
				Quotas:  snap.Quotas,
				Brake:   snap.Brake,
				PRWatch: snap.PRWatch,
			}, sh.Tokens())
		}
	}
	if src == "" {
		return
	}
	cleanTitle := firstNonEmptyString(title, fid, sh.T(i18n.KeyFactoryBoardSummaryTitle))
	cleanSub := firstNonEmptyString(subtitle, sh.T(i18n.KeyFactoryBoardSummarySubtitle))
	boardID := "factory-" + firstNonEmptyString(fid, "summary")

	sh.livestreamSuspended.Store(false)
	if sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.DaemonConnected() {
		deactGen := sh.surfaceDeactGen.Load()
		go func() {
			ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
			defer cancel()
			pinned, err := sh.wb.ade.PinBoard(ctx, BoardPinRequest{
				ID:           boardID,
				Title:        cleanTitle,
				Subtitle:     cleanSub,
				OpenUISource: src,
			})
			if sh.surfaceDeactGen.Load() != deactGen {
				return
			}
			if err != nil {
				sh.postSurfaceUIForGen(deactGen, func() {
					sh.upsertBoardRecordUI(bothome.BoardRecord{
						ID:           boardID,
						Title:        cleanTitle,
						Subtitle:     cleanSub,
						OpenUISource: src,
					})
					sh.SetRightBoardOpen(true)
				})
				return
			}
			sh.postSurfaceUIForGen(deactGen, func() {
				sh.upsertBoardRecordUI(pinned)
				sh.SetRightBoardOpen(true)
			})
		}()
		return
	}

	sh.upsertBoardRecordUI(bothome.BoardRecord{
		ID:           boardID,
		Title:        cleanTitle,
		Subtitle:     cleanSub,
		OpenUISource: src,
	})
	sh.SetRightBoardOpen(true)
}

func (sh *Shell) renderFactorySidebarPanel(tokens kit.Tokens) {
	st := sh.ensureFactoryState()
	factoryui.RenderSidebar(factoryui.SidebarProps{
		Tokens:  tokens,
		State:   st,
		Actions: sh.factoryActions(),
		OnCollapse: func() {
			if sh.wb != nil && sh.wb.leftSidebar != nil {
				sh.wb.leftSidebar.SetOpen(false)
				sh.syncFilesAutoRefresh()
			}
		},
		ActiveSurface: func() bool {
			return sh.mode != nil && sh.mode.Get() == ModeSplit &&
				sh.inspector != nil && sh.inspector.Get() == PaneFactory
		},
	})
}

func (sh *Shell) renderFactoryPane(tokens kit.Tokens) {
	st := sh.ensureFactoryState()
	factoryui.RenderPane(factoryui.PaneProps{
		Tokens:  tokens,
		State:   st,
		Actions: sh.factoryActions(),
	})
}

func (sh *Shell) renderFactoryOverlays(tokens kit.Tokens) {
	ui.Dynamic(func() {
		visible := sh.factoryVisibleTracked()
		paneMounted := sh.mode != nil && sh.mode.Get() == ModeSplit &&
			sh.inspector != nil && sh.inspector.Get() == PaneFactory &&
			!sh.settingsState.IsVisible()
		ui.Untrack(func() struct{} {
			if !visible || paneMounted {
				return struct{}{}
			}
			st := sh.existingFactoryState()
			if st == nil {
				return struct{}{}
			}
			factoryui.RenderOverlays(tokens, st, sh.factoryActions())
			return struct{}{}
		})
	})
}

func (sh *Shell) factoryActions() factoryui.Actions {
	return factoryui.Actions{
		OnSelectFactory: func(factoryID string) {
			sh.OpenFactoryPane(factoryID)
			sh.refreshFactoryDetailAsync(factoryID)
		},
		OnRegisterFactory: func(name, rootDir, issuePrefix string) {
			sh.registerFactoryAsync(name, rootDir, issuePrefix)
		},
		OnCompileFactory: func(factoryID, rootDir string) {
			sh.compileFactoryAsync(factoryID, rootDir)
		},
		OnStartRun: func(factoryID string) {
			sh.startFactoryRunAsync(factoryID)
		},
		OnSelectRun: func(runID string) {
			sh.loadFactoryRunDetailAsync(runID)
		},
		OnPauseRun: func(runID string) {
			sh.controlFactoryRunAsync("pause", "", runID)
		},
		OnResumeRun: func(runID string) {
			sh.controlFactoryRunAsync("resume", "", runID)
		},
		OnCancelRun: func(runID string) {
			fid := ""
			if st := sh.existingFactoryState(); st != nil {
				fid = st.SelectedFactoryID.Peek()
			}
			sh.controlFactoryRunAsync("cancel", fid, runID)
		},
		OnRefresh: func() {
			sh.refreshFactoriesIfConnectedAsync()
			sh.SyncFactoryApprovalsAsync()
		},
		OnEmergencyStop: func(factoryID, reason string) {
			sh.triggerFactoryEmergencyStopAsync(factoryID, reason)
		},
		OnEmergencyResume: func(factoryID string) {
			sh.triggerFactoryEmergencyResumeAsync(factoryID)
		},
		OnResetBrake: func(factoryID string) {
			sh.resetFactoryBrakeAsync(factoryID)
		},
		OnPinToBoard: func(factoryID, title, subtitle, openUISource string) {
			sh.PinFactoryBoardSummary(factoryID, title, subtitle, openUISource)
			if st := sh.existingFactoryState(); st != nil {
				st.Notice.Set(sh.T(i18n.KeyFactoryPinnedNotice))
			}
		},
		OnOpenStageChat: func(stage factoryui.StageRunView) {
			sessID := firstNonEmptyString(stage.ConversationID, "factory-"+stage.StageRunID, "factory-stage-"+stage.StageKey)
			title := firstNonEmptyString(stage.StageKey, stage.StageRunID)
			sh.OpenFactoryStageChat(sessID, title)
		},
		OnOpenStageDiff: func(stage factoryui.StageRunView) {
			worktreeDir := ""
			if st := sh.existingFactoryState(); st != nil {
				snap := st.CaptureSnapshot()
				if snap.SelectedFactory != nil {
					worktreeDir = strings.TrimSpace(snap.SelectedFactory.RootDir)
				}
			}
			if worktreeDir == "" {
				worktreeDir = sh.activeWorkspaceRoot()
			}
			sh.OpenFactoryStageDiff(worktreeDir, stage.GitCommitSHA)
		},
		OnLoadStageLogs: func(factoryID, stageRunID string) {
			sh.loadFactoryStageLogsAsync(factoryID, stageRunID)
		},
		OnForkStage: func(runID, stageRunID, _ string) {
			sh.forkOrRewindFactoryRunAsync(false, runID, stageRunID)
		},
		OnRewindStage: func(runID, stageRunID, _ string) {
			sh.forkOrRewindFactoryRunAsync(true, runID, stageRunID)
		},
		OnOpenSettings: func() {
			sh.OpenSettings()
		},
	}
}

func (sh *Shell) refreshFactoriesIfConnectedAsync() {
	cli := sh.factoryRPCClient()
	if cli == nil {
		return
	}
	sh.refreshFactoriesWithClientAsync(cli)
}

func (sh *Shell) refreshFactoriesWithClientAsync(cli *FactoryRPCClient) {
	if sh == nil || sh.closed.Load() || cli == nil {
		return
	}
	st := sh.ensureFactoryState()
	gen := st.NextFactoryGen()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		statusRes, sErr := cli.Status(ctx)
		if sErr == nil {
			st.PostUpdate(func(s *factoryui.State) {
				s.PluginConnected.Set(statusRes.Running)
				s.PluginState.Set(factoryv1.ConnectionState(firstNonEmptyString(statusRes.State, string(factoryv1.StateDisconnected))))
			})
			sh.SyncFactoryOnline(statusRes.Running)
		}
		items, err := cli.ListFactories(ctx)
		if err != nil {
			if !isFactoryRPCUnavailable(err) {
				st.PostUpdate(func(s *factoryui.State) {
					if s.IsFactoryGenCurrent(gen) {
						s.ErrorBanner.Set(err.Error())
					}
				})
			}
			return
		}
		st.PostUpdate(func(s *factoryui.State) {
			if !s.ApplyFactoriesSnapshot(gen, items) {
				return
			}
			s.ErrorBanner.Set("")
			if fid := s.SelectedFactoryID.Peek(); fid != "" {
				sh.refreshFactoryDetailWithClientAsync(cli, fid, gen)
			}
		})
	}()
}

func (sh *Shell) refreshFactoryDetailAsync(factoryID string) {
	cli := sh.factoryRPCClient()
	if cli == nil || strings.TrimSpace(factoryID) == "" {
		return
	}
	st := sh.ensureFactoryState()
	gen := st.NextFactoryGen()
	sh.refreshFactoryDetailWithClientAsync(cli, factoryID, gen)
}

func (sh *Shell) isFactorySurfaceVisible() bool {
	if sh == nil || sh.closed.Load() {
		return false
	}
	if sh.mode != nil && sh.mode.Peek() == ModeSplit &&
		sh.inspector != nil && sh.inspector.Peek() == PaneFactory {
		return true
	}
	return sh.wb != nil && sh.wb.leftSidebar != nil && sh.wb.leftSidebar.IsOpen() &&
		sh.wb.leftPane != nil && sh.wb.leftPane.Peek() == LeftFactories
}

func (sh *Shell) refreshFactoryDetailWithClientAsync(cli *FactoryRPCClient, factoryID string, gen uint64) {
	fid := strings.TrimSpace(factoryID)
	if sh == nil || sh.closed.Load() || cli == nil || fid == "" {
		return
	}
	st := sh.ensureFactoryState()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		var (
			runs      []factoryui.RunSummary
			rErr      error
			scopes    []factoryv1.QuotaScopeUsage
			qErr      error
			brake     factoryui.BrakeView
			bErr      error
			prSummary factoryui.PRWatchSummary
			pErr      error
		)
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			runs, rErr = cli.ListRuns(ctx, fid, "", 30)
		}()
		go func() {
			defer wg.Done()
			scopes, qErr = cli.QuotaSummary(ctx, factoryv1.QuotaSummaryParams{FactoryID: fid})
		}()
		go func() {
			defer wg.Done()
			brake, bErr = cli.BrakeStatus(ctx, fid)
		}()
		go func() {
			defer wg.Done()
			prSummary, pErr = cli.ListPRWatchSummary(ctx, fid)
		}()
		wg.Wait()
		st.PostUpdate(func(s *factoryui.State) {
			if !s.IsFactoryGenCurrent(gen) {
				return
			}
			if sel := strings.TrimSpace(s.SelectedFactoryID.Peek()); sel != "" && sel != fid {
				return
			}
			if rErr == nil {
				s.ApplyRunsSnapshot(gen, runs)
				if rid := s.SelectedRunID.Peek(); rid != "" {
					sh.loadFactoryRunDetailWithClientAsync(cli, rid)
				}
			}
			if qErr == nil {
				s.ApplyQuotaSnapshot(gen, scopes)
			}
			if bErr == nil {
				if !brake.EmergencyStopped {
					for _, item := range s.Factories.Peek() {
						if item.ID == fid && item.EmergencyStopped {
							brake.EmergencyStopped = true
							break
						}
					}
				}
				s.ApplyBrakeSnapshot(gen, brake)
			}
			if pErr == nil {
				s.PRWatch.Set(prSummary)
			}
		})
	}()
}

func (sh *Shell) refreshFactoryListOnlyWithClientAsync(cli *FactoryRPCClient) {
	if sh == nil || sh.closed.Load() || cli == nil {
		return
	}
	st := sh.existingFactoryState()
	if st == nil {
		return
	}
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		items, err := cli.ListFactories(ctx)
		if err != nil {
			return
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.Factories.Set(items)
		})
	}()
}

func (sh *Shell) refreshFactoryRunEventAsync(factoryID, runID string) {
	if sh == nil || sh.closed.Load() {
		return
	}
	if sh.windowPausedAtomic.Load() {
		sh.factoryRefreshDirty.Store(true)
		return
	}
	cli := sh.factoryRPCClient()
	if cli == nil {
		return
	}
	st := sh.existingFactoryState()
	if st == nil {
		return
	}
	evFID := strings.TrimSpace(factoryID)
	evRunID := strings.TrimSpace(runID)
	st.PostUpdate(func(s *factoryui.State) {
		if sh.windowPausedAtomic.Load() {
			sh.factoryRefreshDirty.Store(true)
			return
		}
		if !sh.isFactorySurfaceVisible() {
			return
		}
		selFID := strings.TrimSpace(s.SelectedFactoryID.Peek())
		selRunID := strings.TrimSpace(s.SelectedRunID.Peek())
		if evFID != "" && selFID != "" && evFID != selFID {
			sh.refreshFactoryListOnlyWithClientAsync(cli)
			return
		}
		targetFID := firstNonEmptyString(selFID, evFID)
		if targetFID != "" {
			sh.refreshFactoryDetailAsync(targetFID)
		}
		if evRunID != "" && (selRunID == "" || (targetFID == "" && evRunID == selRunID)) {
			sh.loadFactoryRunDetailWithClientAsync(cli, evRunID)
		}
	})
}

func (sh *Shell) refreshFactoryTelemetryAsync(factoryID string) {
	if sh == nil || sh.closed.Load() {
		return
	}
	if sh.windowPausedAtomic.Load() {
		sh.factoryRefreshDirty.Store(true)
		return
	}
	cli := sh.factoryRPCClient()
	evFID := strings.TrimSpace(factoryID)
	if cli == nil || evFID == "" {
		return
	}
	st := sh.existingFactoryState()
	if st == nil {
		return
	}
	st.PostUpdate(func(s *factoryui.State) {
		if sh.windowPausedAtomic.Load() {
			sh.factoryRefreshDirty.Store(true)
			return
		}
		if !sh.isFactorySurfaceVisible() {
			return
		}
		selFID := strings.TrimSpace(s.SelectedFactoryID.Peek())
		if selFID != "" && selFID != evFID {
			sh.refreshFactoryListOnlyWithClientAsync(cli)
			return
		}
		gen := s.NextFactoryGen()
		go func() {
			ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
			defer cancel()
			var (
				scopes []factoryv1.QuotaScopeUsage
				qErr   error
				brake  factoryui.BrakeView
				bErr   error
			)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				scopes, qErr = cli.QuotaSummary(ctx, factoryv1.QuotaSummaryParams{FactoryID: evFID})
			}()
			go func() {
				defer wg.Done()
				brake, bErr = cli.BrakeStatus(ctx, evFID)
			}()
			wg.Wait()
			st.PostUpdate(func(cur *factoryui.State) {
				if curSel := strings.TrimSpace(cur.SelectedFactoryID.Peek()); curSel != "" && curSel != evFID {
					return
				}
				if qErr == nil {
					cur.ApplyQuotaSnapshot(gen, scopes)
				}
				if bErr == nil {
					if !brake.EmergencyStopped {
						for _, item := range cur.Factories.Peek() {
							if item.ID == evFID && item.EmergencyStopped {
								brake.EmergencyStopped = true
								break
							}
						}
					}
					cur.ApplyBrakeSnapshot(gen, brake)
				}
			})
		}()
	})
}

func (sh *Shell) loadFactoryRunDetailAsync(runID string) {
	cli := sh.factoryRPCClient()
	if cli == nil {
		return
	}
	sh.loadFactoryRunDetailWithClientAsync(cli, runID)
}

func (sh *Shell) loadFactoryRunDetailWithClientAsync(cli *FactoryRPCClient, runID string) {
	rid := strings.TrimSpace(runID)
	if sh == nil || sh.closed.Load() || cli == nil || rid == "" {
		return
	}
	st := sh.ensureFactoryState()
	gen := st.NextRunGen()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		detail, err := cli.GetRun(ctx, rid)
		if err != nil {
			if !isFactoryRPCUnavailable(err) {
				st.PostUpdate(func(s *factoryui.State) {
					if s.IsRunGenCurrent(gen) {
						s.ErrorBanner.Set(err.Error())
					}
				})
			}
			return
		}
		st.PostUpdate(func(s *factoryui.State) {
			if curRun := strings.TrimSpace(s.SelectedRunID.Peek()); curRun != "" && curRun != rid {
				return
			}
			s.ApplyRunDetailSnapshot(gen, &detail)
		})
	}()
}

func (sh *Shell) runFactoryActionAsync(timeout time.Duration, fn func(context.Context, *FactoryRPCClient, *factoryui.State) error) {
	st := sh.ensureFactoryState()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(timeout)
		defer cancel()
		cli, err := sh.ensureFactoryRPCClient(ctx)
		if err == nil {
			err = fn(ctx, cli, st)
		}
		if err != nil {
			st.PostUpdate(func(s *factoryui.State) { s.ErrorBanner.Set(err.Error()) })
		}
	}()
}

func (sh *Shell) registerFactoryAsync(name, rootDir, issuePrefix string) {
	sh.runFactoryActionAsync(8*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		item, err := cli.Register(ctx, FactoryRegisterRequest{
			Name:        strings.TrimSpace(name),
			RootDir:     strings.TrimSpace(rootDir),
			IssuePrefix: strings.TrimSpace(issuePrefix),
		})
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.SelectedFactoryID.Set(item.ID)
			s.ErrorBanner.Set("")
		})
		sh.refreshFactoriesWithClientAsync(cli)
		return nil
	})
}

func (sh *Shell) compileFactoryAsync(factoryID, rootDir string) {
	root := firstNonEmptyString(rootDir, sh.activeWorkspaceRoot())
	sh.runFactoryActionAsync(15*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		res, err := cli.Compile(ctx, factoryID, root)
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.ErrorBanner.Set("")
			s.Notice.Set(firstNonEmptyString(res.BlueprintName, factoryID))
		})
		sh.refreshFactoryDetailAsync(factoryID)
		return nil
	})
}

func (sh *Shell) startFactoryRunAsync(factoryID string) {
	st := sh.ensureFactoryState()
	snap := st.CaptureSnapshot()
	rootDir := sh.activeWorkspaceRoot()
	if snap.SelectedFactory != nil && strings.TrimSpace(snap.SelectedFactory.RootDir) != "" {
		rootDir = strings.TrimSpace(snap.SelectedFactory.RootDir)
	}
	sh.runFactoryActionAsync(15*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		res, err := cli.StartRun(ctx, FactoryRunStartRequest{
			FactoryID: strings.TrimSpace(factoryID),
			RootDir:   rootDir,
		})
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.SelectedRunID.Set(res.RunID)
			s.ErrorBanner.Set("")
		})
		sh.refreshFactoryDetailAsync(factoryID)
		return nil
	})
}

func (sh *Shell) controlFactoryRunAsync(action, factoryID, runID string) {
	sh.runFactoryActionAsync(8*time.Second, func(ctx context.Context, cli *FactoryRPCClient, _ *factoryui.State) error {
		var err error
		switch action {
		case "pause":
			err = cli.PauseRun(ctx, runID, "paused by operator")
		case "resume":
			err = cli.ResumeRun(ctx, runID)
		default:
			err = cli.CancelRun(ctx, factoryID, runID, "cancelled by operator")
		}
		if err != nil {
			return err
		}
		sh.loadFactoryRunDetailWithClientAsync(cli, runID)
		return nil
	})
}

func (sh *Shell) triggerFactoryEmergencyStopAsync(factoryID, reason string) {
	fid := strings.TrimSpace(factoryID)
	sh.runFactoryActionAsync(10*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		res, err := cli.EmergencyStop(ctx, fid, "operator", reason)
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			cur := s.Brake.Peek()
			cur.FactoryID = firstNonEmptyString(res.FactoryID, fid)
			cur.EmergencyStopped = true
			cur.Reason = strings.TrimSpace(reason)
			s.Brake.Set(cur)
			s.ErrorBanner.Set("")
		})
		sh.refreshFactoriesWithClientAsync(cli)
		return nil
	})
}

func (sh *Shell) triggerFactoryEmergencyResumeAsync(factoryID string) {
	fid := strings.TrimSpace(factoryID)
	sh.runFactoryActionAsync(10*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		if _, err := cli.EmergencyResume(ctx, fid, "operator", "resumed by operator"); err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			cur := s.Brake.Peek()
			cur.FactoryID = fid
			cur.EmergencyStopped = false
			cur.Reason = ""
			s.Brake.Set(cur)
			s.ErrorBanner.Set("")
		})
		sh.refreshFactoriesWithClientAsync(cli)
		return nil
	})
}

func (sh *Shell) resetFactoryBrakeAsync(factoryID string) {
	fid := strings.TrimSpace(factoryID)
	gen := sh.ensureFactoryState().NextFactoryGen()
	sh.runFactoryActionAsync(8*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		brake, err := cli.ResetBrake(ctx, fid, "operator")
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.ApplyBrakeSnapshot(gen, brake)
			s.ErrorBanner.Set("")
		})
		return nil
	})
}

func (sh *Shell) loadFactoryStageLogsAsync(factoryID, stageRunID string) {
	gen := sh.ensureFactoryState().NextStageGen()
	sh.runFactoryActionAsync(8*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		chunk, err := cli.TailStageLogs(ctx, factoryID, stageRunID, 0, 8192)
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.ApplyStageLogs(gen, stageRunID, chunk.Data)
		})
		return nil
	})
}

func (sh *Shell) forkOrRewindFactoryRunAsync(rewind bool, runID, stageRunID string) {
	sh.runFactoryActionAsync(15*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		req := FactoryForkRewindRequest{
			SourceRunID: strings.TrimSpace(runID),
			StageRunID:  strings.TrimSpace(stageRunID),
			Actor:       "operator",
		}
		var (
			res FactoryForkRewindResult
			err error
		)
		if rewind {
			res, err = cli.RewindRun(ctx, req)
		} else {
			res, err = cli.ForkRun(ctx, req)
		}
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.SelectedRunID.Set(res.NewRunID)
			s.ErrorBanner.Set("")
		})
		sh.loadFactoryRunDetailWithClientAsync(cli, res.NewRunID)
		return nil
	})
}
