package desktop

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/platform/config"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	"github.com/egoist/mygo/ui"
)

type boolReader struct {
	get  func() bool
	peek func() bool
}

func (r boolReader) Get() bool  { return r.get() }
func (r boolReader) Peek() bool { return r.peek() }

func readSignal[T any](sig *ui.Signal[T], fallback T, track bool) T {
	if sig == nil {
		return fallback
	}
	if track {
		return sig.Get()
	}
	return sig.Peek()
}

func livePolicyFromSettings(st config.Settings) openui.LivePolicy {
	return openui.LivePolicy{
		MinRefreshSeconds:   st.EffectiveLiveUIMinRefreshSec(),
		IdleSlowdownSeconds: st.EffectiveLiveUIIdleSlowdownSec(),
		AutoPauseInactive:   st.EffectiveLiveUIAutoPauseInactive(),
		MaxPollingQueries:   openui.DefaultLivePolicy().MaxPollingQueries,
	}.Normalize()
}

func livestreamPolicyFromSettings(st config.Settings) livestream.Policy {
	return livestream.Policy{
		DefaultMaxPoints:    st.EffectiveLiveUIMaxPoints(),
		IdleSlowdownSec:     st.EffectiveLiveUIIdleSlowdownSec(),
		LoopbackHTTPEnabled: st.EffectiveLiveUILoopbackHTTPEnabled(),
	}
}

func (sh *Shell) liveUIPolicySignal() *ui.Signal[openui.LivePolicy] {
	if sh == nil {
		return ui.NewSignal(openui.DefaultLivePolicy())
	}
	sh.livestreamMu.Lock()
	defer sh.livestreamMu.Unlock()
	if sh.liveUIPolicy == nil {
		sh.liveUIPolicy = ui.NewSignal(livePolicyFromSettings(sh.Settings()))
	}
	return sh.liveUIPolicy
}

func (sh *Shell) ensureLivestreamRegistry() *livestream.Registry {
	if sh == nil || sh.closed.Load() || sh.livestreamSuspended.Load() {
		return nil
	}
	sh.livestreamMu.Lock()
	defer sh.livestreamMu.Unlock()
	if sh.closed.Load() || sh.livestreamSuspended.Load() {
		return nil
	}
	if sh.livestreamReg != nil {
		return sh.livestreamReg
	}
	probe := coreprojects.NewWSLProbe("", nil)
	reg := livestream.NewRegistry(livestream.Options{
		Policy: livestreamPolicyFromSettings(sh.Settings()),
		IsWSLDistroRunning: func(ctx context.Context, distro string) bool {
			if sh.closed.Load() {
				return false
			}
			if ctx == nil {
				ctx = sh.lifeCtx
			}
			state, err := probe.DistroState(ctx, distro)
			return err == nil && state == coreprojects.DistroRunning
		},
		SQLiteQueryRO: func(ctx context.Context, dbPath, query string, maxRows, timeoutMS int) (livestream.SQLiteQueryResult, error) {
			if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
				return livestream.SQLiteQueryResult{}, livestream.ErrSQLiteQueryUnavailable
			}
			return sh.wb.ade.QuerySQLiteRO(ctx, dbPath, query, maxRows, timeoutMS)
		},
	})
	sh.livestreamReg = reg
	return reg
}

func (sh *Shell) closeLivestreamRegistry() {
	if sh == nil {
		return
	}
	sh.livestreamMu.Lock()
	reg := sh.livestreamReg
	sh.livestreamReg = nil
	sh.livestreamMu.Unlock()
	if reg != nil {
		reg.Close()
	}
}

func (sh *Shell) setLivestreamPolicy(st config.Settings) (*ui.Signal[openui.LivePolicy], openui.LivePolicy) {
	streamPolicy := livestreamPolicyFromSettings(st)
	uiPolicy := livePolicyFromSettings(st)
	sh.livestreamMu.Lock()
	if sh.livestreamReg != nil {
		sh.livestreamReg.SetPolicy(streamPolicy)
	}
	policySig := sh.liveUIPolicy
	sh.livestreamMu.Unlock()
	return policySig, uiPolicy
}

func (sh *Shell) applyLiveUISettings(st config.Settings) {
	if sh == nil || sh.closed.Load() {
		return
	}
	policySig, uiPolicy := sh.setLivestreamPolicy(st)
	if policySig != nil {
		sh.postLivePolicyUI(uiPolicy)
	}
}

func (sh *Shell) applyLiveUISettingsUI(st config.Settings) {
	if sh == nil || sh.closed.Load() {
		return
	}
	policySig, uiPolicy := sh.setLivestreamPolicy(st)
	sh.livePolicySeq.Add(1)
	if policySig != nil {
		policySig.Set(uiPolicy)
	}
}

func (sh *Shell) openUIToolHandler() openui.ToolHandlerCtx {
	return func(ctx context.Context, tool string, args map[string]any) (any, error) {
		if sh == nil || sh.closed.Load() || sh.livestreamSuspended.Load() {
			return nil, livestream.ErrRegistryClosed
		}
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if strings.TrimSpace(tool) == "feed.read" {
			return sh.executeManagedFeedRead(ctx, args)
		}
		reg := sh.ensureLivestreamRegistry()
		if reg == nil {
			return nil, livestream.ErrRegistryClosed
		}
		return reg.Execute(ctx, tool, args, sh.livestreamTerminalReader())
	}
}

type feedLeaseAction uint8

const (
	feedLeaseAcquire feedLeaseAction = iota + 1
	feedLeaseRelease
	feedLeaseManualStart
	feedLeaseManualStop
	feedLeaseForcedWake
)

type feedLeaseWakeResult struct {
	state string
	err   error
	woken bool
}

type feedLeaseSyncEntry struct {
	boardID       string
	feedID        string
	action        feedLeaseAction
	visible       bool
	manualStopped bool
	pendingStop   bool
	pruned        bool
	gen           uint64
	running       bool
	wakeWaiters   []chan feedLeaseWakeResult
}

func isWSLDistroStoppedErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "wsl distro is not running")
}

func feedLeaseKey(boardID, feedID string) string {
	return strings.TrimSpace(boardID) + "\x00" + strings.TrimSpace(feedID)
}

func flushFeedWakeWaiters(waiters []chan feedLeaseWakeResult, res feedLeaseWakeResult) {
	for _, ch := range waiters {
		select {
		case ch <- res:
		default:
		}
	}
}

func (sh *Shell) visibleBoardIDsForFeed(feedID string) []string {
	clean := strings.TrimSpace(feedID)
	if sh == nil || clean == "" {
		return nil
	}
	sh.feedLeaseMu.Lock()
	var ids []string
	for _, entry := range sh.feedLeaseEntries {
		if entry != nil && entry.feedID == clean && entry.visible && entry.boardID != "" {
			ids = append(ids, entry.boardID)
		}
	}
	sh.feedLeaseMu.Unlock()
	if len(ids) > 1 {
		slices.Sort(ids)
	}
	return ids
}

func (sh *Shell) visibleBoardIDForFeed(feedID string) (string, bool) {
	ids := sh.visibleBoardIDsForFeed(feedID)
	if len(ids) == 0 {
		return "", false
	}
	return ids[0], true
}

func (sh *Shell) clearFeedStatesCache() {
	if sh == nil {
		return
	}
	sh.feedStatesMu.Lock()
	clear(sh.feedStatesCache)
	sh.feedStatesSeq.Add(1)
	sh.feedStatesMu.Unlock()
	if sh.feedStatesSig != nil && !sh.closed.Load() {
		sh.postSurfaceUI(func() {
			if sh.closed.Load() || sh.feedStatesSig == nil {
				return
			}
			sh.feedStatesMu.Lock()
			snap := maps.Clone(sh.feedStatesCache)
			sh.feedStatesMu.Unlock()
			sh.feedStatesSig.Set(snap)
		})
	}
}

func (sh *Shell) clearFeedLeaseEntries() {
	if sh == nil {
		return
	}
	sh.feedLeaseMu.Lock()
	var waiters []chan feedLeaseWakeResult
	for _, entry := range sh.feedLeaseEntries {
		if entry != nil {
			entry.visible = false
			entry.manualStopped = false
			entry.pendingStop = false
			entry.gen++
			waiters = append(waiters, entry.wakeWaiters...)
			entry.wakeWaiters = nil
		}
	}
	clear(sh.feedLeaseEntries)
	sh.feedLeaseMu.Unlock()
	flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
}

func (sh *Shell) pruneFeedLeaseEntriesForBoard(boardID string) {
	cleanBoard := strings.TrimSpace(boardID)
	if sh == nil || cleanBoard == "" {
		return
	}
	sh.feedLeaseMu.Lock()
	var waiters []chan feedLeaseWakeResult
	for key, entry := range sh.feedLeaseEntries {
		if entry == nil || entry.boardID != cleanBoard {
			continue
		}
		if entry.visible {
			entry.visible = false
			entry.gen++
		}
		entry.manualStopped = false
		entry.pendingStop = false
		entry.pruned = true
		waiters = append(waiters, entry.wakeWaiters...)
		entry.wakeWaiters = nil
		if !entry.running {
			delete(sh.feedLeaseEntries, key)
		}
	}
	sh.feedLeaseMu.Unlock()
	flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
}

func (sh *Shell) enqueueForcedFeedWake(ctx context.Context, boardID, feedID string) feedLeaseWakeResult {
	cleanBoard := strings.TrimSpace(boardID)
	cleanFeed := strings.TrimSpace(feedID)
	if sh == nil || cleanBoard == "" || cleanFeed == "" || sh.closed.Load() || sh.livestreamSuspended.Load() {
		return feedLeaseWakeResult{}
	}
	key := feedLeaseKey(cleanBoard, cleanFeed)
	sh.feedLeaseMu.Lock()
	entry := sh.feedLeaseEntries[key]
	if entry == nil || !entry.visible || sh.closed.Load() || sh.livestreamSuspended.Load() {
		sh.feedLeaseMu.Unlock()
		return feedLeaseWakeResult{}
	}
	ch := make(chan feedLeaseWakeResult, 1)
	entry.manualStopped = false
	entry.pendingStop = false
	entry.action = feedLeaseForcedWake
	entry.gen++
	entry.wakeWaiters = append(entry.wakeWaiters, ch)
	shouldStart := !entry.running
	if shouldStart {
		entry.running = true
	}
	sh.feedLeaseMu.Unlock()

	if shouldStart {
		go sh.drainFeedLeaseEntry(entry)
	}
	select {
	case res := <-ch:
		return res
	case <-ctx.Done():
		return feedLeaseWakeResult{err: ctx.Err()}
	}
}

func (sh *Shell) executeManagedFeedRead(ctx context.Context, args map[string]any) (any, error) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return nil, livestream.ErrRegistryClosed
	}
	rawID, _ := args["id"].(string)
	if strings.TrimSpace(rawID) == "" {
		rawID, _ = args["feed_id"].(string)
	}
	feedID := strings.TrimSpace(rawID)
	if feedID == "" {
		return nil, livestream.ErrToolNotAllowed
	}
	var metrics []string
	switch v := args["metrics"].(type) {
	case []string:
		metrics = v
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				metrics = append(metrics, s)
			}
		}
	}
	forced := openui.IsForcedRefresh(ctx)
	startStateSeq := sh.feedStatesSeq.Load()
	res, err := sh.wb.ade.FeedReadWithOptions(ctx, feedID, metrics, forced)
	wokeSuccessfully := false
	freshReceived := false
	if forced && err == nil && res != nil && !sh.closed.Load() && !sh.livestreamSuspended.Load() {
		st, _ := res["status"].(string)
		if st == "stopped" || st == "idle_grace" || st == "error" || st == "wsl_stopped" {
			if boardID, ok := sh.visibleBoardIDForFeed(feedID); ok {
				prevSeq := feedSnapshotSeq(res)
				sh.wb.ade.SetBoardsActive(true)
				wakeRes := sh.enqueueForcedFeedWake(ctx, boardID, feedID)
				if wakeRes.woken {
					wokeSuccessfully = true
					if fresh, ferr := sh.waitForWokenFeedSnapshot(ctx, feedID, metrics, prevSeq, st); ferr == nil && fresh != nil {
						res = fresh
						freshReceived = true
					}
				}
			}
		}
	}
	if err == nil && res != nil {
		if st, ok := res["status"].(string); ok && st != "" {
			if wokeSuccessfully && !freshReceived {
				return res, err
			}
			if forced || sh.feedStatesSeq.Load() == startStateSeq {
				sh.updateFeedState(feedID, st)
			}
		}
	}
	return res, err
}

func feedSnapshotSeq(res map[string]any) float64 {
	if res == nil {
		return 0
	}
	switch v := res["seq"].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case uint64:
		return float64(v)
	default:
		return 0
	}
}

func (sh *Shell) waitForWokenFeedSnapshot(
	ctx context.Context,
	feedID string,
	metrics []string,
	prevSeq float64,
	prevStatus string,
) (map[string]any, error) {
	deadline := time.Now().Add(4000 * time.Millisecond)
	var latest map[string]any
	refreshSent := false
	for {
		if sh.closed.Load() || sh.livestreamSuspended.Load() {
			return latest, nil
		}
		if _, vis := sh.visibleBoardIDForFeed(feedID); !vis {
			return latest, nil
		}
		snap, err := sh.wb.ade.FeedReadWithOptions(ctx, feedID, metrics, false)
		if err != nil {
			return latest, err
		}
		latest = snap
		st, _ := snap["status"].(string)
		if st == "error" || st == "wsl_stopped" || st == "stopped" || st == "idle_grace" {
			return latest, nil
		}
		if st == "running" {
			seq := feedSnapshotSeq(snap)
			if seq > 0 && seq != prevSeq {
				return latest, nil
			}
			if !refreshSent {
				refreshSent = true
				if fresh, ferr := sh.wb.ade.FeedReadWithOptions(ctx, feedID, metrics, true); ferr == nil && fresh != nil {
					latest = fresh
					if fseq := feedSnapshotSeq(fresh); fseq > 0 && fseq != prevSeq {
						return latest, nil
					}
				}
			}
		}
		if time.Now().After(deadline) {
			return latest, nil
		}
		timer := time.NewTimer(120 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return latest, ctx.Err()
		case <-timer.C:
		}
	}
}

func (sh *Shell) updateFeedState(feedID, state string) {
	cleanFeed := strings.TrimSpace(feedID)
	cleanState := strings.TrimSpace(state)
	if sh == nil || cleanFeed == "" || cleanState == "" || sh.closed.Load() || sh.livestreamSuspended.Load() {
		return
	}
	sh.feedStatesMu.Lock()
	if sh.feedStatesCache == nil {
		sh.feedStatesCache = make(map[string]string)
	}
	prevState := sh.feedStatesCache[cleanFeed]
	if prevState == cleanState {
		sh.feedStatesMu.Unlock()
		return
	}
	sh.feedStatesCache[cleanFeed] = cleanState
	sh.feedStatesSeq.Add(1)
	sh.feedStatesMu.Unlock()

	if sh.feedStatesSig != nil && !sh.closed.Load() {
		sh.postSurfaceUI(func() {
			if sh.closed.Load() || sh.feedStatesSig == nil || sh.livestreamSuspended.Load() {
				return
			}
			sh.feedStatesMu.Lock()
			snap := maps.Clone(sh.feedStatesCache)
			sh.feedStatesMu.Unlock()
			sh.feedStatesSig.Set(snap)
		})
	}
	if cleanState == "running" && prevState != "running" && sh.boardDockState != nil && !sh.closed.Load() {
		if boardIDs := sh.visibleBoardIDsForFeed(cleanFeed); len(boardIDs) > 0 {
			sh.postSurfaceUI(func() {
				if sh.closed.Load() || sh.boardDockState == nil || sh.livestreamSuspended.Load() {
					return
				}
				for _, bid := range boardIDs {
					sh.boardDockState.RefreshBoard(bid, false)
				}
			})
		}
	}
}

func (sh *Shell) updateFeedStateIfLive(feedID, nextState string) {
	cleanFeed := strings.TrimSpace(feedID)
	cleanNext := strings.TrimSpace(nextState)
	if sh == nil || cleanFeed == "" || cleanNext == "" {
		return
	}
	sh.feedStatesMu.Lock()
	cur := sh.feedStatesCache[cleanFeed]
	sh.feedStatesMu.Unlock()
	if cur != "running" && cur != "starting" {
		return
	}
	sh.updateFeedState(cleanFeed, cleanNext)
}

func (sh *Shell) enqueueFeedLeaseAction(boardID, feedID string, action feedLeaseAction) {
	cleanBoard := strings.TrimSpace(boardID)
	cleanFeed := strings.TrimSpace(feedID)
	if sh == nil || cleanBoard == "" || cleanFeed == "" {
		return
	}
	key := feedLeaseKey(cleanBoard, cleanFeed)
	sh.feedLeaseMu.Lock()
	if sh.feedLeaseEntries == nil {
		sh.feedLeaseEntries = make(map[string]*feedLeaseSyncEntry)
	}
	entry := sh.feedLeaseEntries[key]
	if entry == nil {
		entry = &feedLeaseSyncEntry{boardID: cleanBoard, feedID: cleanFeed}
		sh.feedLeaseEntries[key] = entry
	}
	entry.pruned = false
	var dropWaiters []chan feedLeaseWakeResult
	switch action {
	case feedLeaseAcquire:
		entry.visible = true
		if entry.manualStopped {
			sh.feedLeaseMu.Unlock()
			return
		}
		entry.action = action
	case feedLeaseRelease:
		entry.visible = false
		dropWaiters = entry.wakeWaiters
		entry.wakeWaiters = nil
		if !entry.pendingStop {
			entry.action = action
		}
	case feedLeaseManualStart:
		if !entry.visible {
			sh.feedLeaseMu.Unlock()
			return
		}
		entry.manualStopped = false
		entry.pendingStop = false
		entry.action = action
	case feedLeaseManualStop:
		entry.manualStopped = true
		entry.pendingStop = true
		dropWaiters = entry.wakeWaiters
		entry.wakeWaiters = nil
		entry.action = action
	}
	entry.gen++
	shouldStart := !entry.running
	if shouldStart {
		entry.running = true
	}
	sh.feedLeaseMu.Unlock()

	flushFeedWakeWaiters(dropWaiters, feedLeaseWakeResult{})
	if shouldStart {
		go sh.drainFeedLeaseEntry(entry)
	}
}

func (sh *Shell) drainFeedLeaseEntry(entry *feedLeaseSyncEntry) {
	for {
		sh.feedLeaseMu.Lock()
		if sh.closed.Load() {
			waiters := entry.wakeWaiters
			entry.wakeWaiters = nil
			entry.running = false
			sh.feedLeaseMu.Unlock()
			flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
			return
		}
		act := entry.action
		gen := entry.gen
		vis := entry.visible
		boardID := entry.boardID
		feedID := entry.feedID
		waiters := entry.wakeWaiters
		entry.wakeWaiters = nil
		if act == feedLeaseManualStop {
			entry.pendingStop = false
		}
		sh.feedLeaseMu.Unlock()

		ctx, cancel := context.WithTimeout(sh.lifeCtx, 15*time.Second)
		switch act {
		case feedLeaseAcquire:
			flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
			if vis && !sh.livestreamSuspended.Load() {
				if st, err := sh.wb.ade.FeedLeaseAcquire(ctx, boardID, feedID); err == nil && st != "" {
					if sh.isFeedLeaseActiveGen(entry, gen) {
						sh.updateFeedState(feedID, st)
					}
				} else if isWSLDistroStoppedErr(err) && sh.isFeedLeaseActiveGen(entry, gen) {
					sh.updateFeedState(feedID, "wsl_stopped")
				}
			}
		case feedLeaseForcedWake:
			if !vis || sh.livestreamSuspended.Load() {
				flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
			} else if st, err := sh.wb.ade.FeedLeaseAcquire(ctx, boardID, feedID); err == nil {
				if sh.isFeedLeaseActiveGen(entry, gen) {
					if st != "" {
						sh.updateFeedState(feedID, st)
					}
					flushFeedWakeWaiters(waiters, feedLeaseWakeResult{state: st, woken: true})
				} else {
					flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
				}
			} else {
				if isWSLDistroStoppedErr(err) && sh.isFeedLeaseActiveGen(entry, gen) {
					sh.updateFeedState(feedID, "wsl_stopped")
				}
				flushFeedWakeWaiters(waiters, feedLeaseWakeResult{err: err})
			}
		case feedLeaseRelease:
			flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
			if !sh.IsClosingForHotSwap() {
				relState, relErr := sh.wb.ade.FeedLeaseReleaseState(ctx, boardID, feedID, false)
				if relErr == nil && sh.isFeedLeaseGenCurrent(entry, gen) {
					if relState != "" {
						sh.updateFeedState(feedID, relState)
					} else {
						sh.updateFeedStateIfLive(feedID, "idle_grace")
					}
				}
			}
		case feedLeaseManualStart:
			flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
			if vis && !sh.livestreamSuspended.Load() {
				if st, err := sh.wb.ade.FeedStart(ctx, boardID, feedID); err == nil && st != "" {
					if sh.isFeedLeaseActiveGen(entry, gen) {
						sh.updateFeedState(feedID, st)
						if sh.boardDockState != nil && !sh.closed.Load() {
							bid := boardID
							sh.postSurfaceUI(func() {
								if !sh.closed.Load() && sh.boardDockState != nil && !sh.livestreamSuspended.Load() {
									sh.boardDockState.RefreshBoard(bid, true)
								}
							})
						}
					}
				} else if isWSLDistroStoppedErr(err) && sh.isFeedLeaseActiveGen(entry, gen) {
					sh.updateFeedState(feedID, "wsl_stopped")
				}
			}
		case feedLeaseManualStop:
			flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
			if err := sh.wb.ade.FeedStop(ctx, feedID); err == nil && sh.isFeedLeaseGenCurrent(entry, gen) {
				sh.updateFeedState(feedID, "stopped")
			}
		default:
			flushFeedWakeWaiters(waiters, feedLeaseWakeResult{})
		}
		cancel()

		sh.feedLeaseMu.Lock()
		if (entry.gen == gen && len(entry.wakeWaiters) == 0) || sh.closed.Load() {
			rem := entry.wakeWaiters
			entry.wakeWaiters = nil
			entry.running = false
			if entry.pruned {
				key := feedLeaseKey(entry.boardID, entry.feedID)
				if sh.feedLeaseEntries[key] == entry {
					delete(sh.feedLeaseEntries, key)
				}
			}
			sh.feedLeaseMu.Unlock()
			flushFeedWakeWaiters(rem, feedLeaseWakeResult{})
			return
		}
		sh.feedLeaseMu.Unlock()
	}
}

func (sh *Shell) isFeedLeaseGenCurrent(entry *feedLeaseSyncEntry, gen uint64) bool {
	sh.feedLeaseMu.Lock()
	ok := entry.gen == gen
	sh.feedLeaseMu.Unlock()
	return ok
}

func (sh *Shell) isFeedLeaseActiveGen(entry *feedLeaseSyncEntry, gen uint64) bool {
	sh.feedLeaseMu.Lock()
	ok := entry.gen == gen && entry.visible && !entry.manualStopped && !sh.livestreamSuspended.Load()
	sh.feedLeaseMu.Unlock()
	return ok
}

func (sh *Shell) syncBoardFeedLeasesAsync(board bothome.BoardRecord, visible bool) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || len(board.Feeds) == 0 || sh.closed.Load() {
		return
	}
	if visible && sh.livestreamSuspended.Load() {
		return
	}
	if !visible && sh.IsClosingForHotSwap() {
		return
	}
	if visible {
		sh.wb.ade.SetBoardsActive(true)
	}
	boardID := strings.TrimSpace(board.ID)
	action := feedLeaseRelease
	if visible {
		action = feedLeaseAcquire
	}
	for _, f := range bothome.CloneFeedSpecs(board.Feeds) {
		sh.enqueueFeedLeaseAction(boardID, f.ID, action)
	}
}

func (sh *Shell) toggleBoardFeedsAsync(board bothome.BoardRecord, start bool) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || len(board.Feeds) == 0 || sh.closed.Load() {
		return
	}
	if start {
		if sh.livestreamSuspended.Load() {
			return
		}
		sh.wb.ade.SetBoardsActive(true)
	}
	boardID := strings.TrimSpace(board.ID)
	action := feedLeaseManualStop
	if start {
		action = feedLeaseManualStart
	}
	for _, f := range bothome.CloneFeedSpecs(board.Feeds) {
		sh.enqueueFeedLeaseAction(boardID, f.ID, action)
	}
}

func (sh *Shell) livestreamTerminalReader() livestream.TerminalReader {
	if sh == nil || sh.workspace == nil {
		return nil
	}
	return shellTerminalReader{ws: sh.workspace, closed: &sh.closed}
}

type shellTerminalReader struct {
	ws     *workspace.Workspace
	closed *atomic.Bool
}

func (r shellTerminalReader) available() bool {
	return r.ws != nil && r.ws.Manager() != nil && (r.closed == nil || !r.closed.Load())
}

func (r shellTerminalReader) ListPanes() []livestream.TerminalPaneInfo {
	if !r.available() {
		return nil
	}
	activeTab := r.ws.ActiveTabID()
	activePane := r.ws.ActivePaneID()
	tabs := r.ws.Tabs()
	out := make([]livestream.TerminalPaneInfo, 0, len(tabs))
	for _, tab := range tabs {
		for _, pid := range collectPaneIDs(tab.Root) {
			out = append(out, livestream.TerminalPaneInfo{
				PaneID:  pid,
				Title:   tab.Title,
				CWD:     paneCWDForTab(r.ws, tab, pid),
				Running: isTerminalPaneRunning(r.ws, pid),
				Active:  pid == activePane && tab.ID == activeTab,
			})
		}
	}
	return out
}

func (r shellTerminalReader) ReadPane(paneID string) (string, string, bool, bool) {
	cleanID := strings.TrimSpace(paneID)
	if !r.available() || cleanID == "" {
		return "", "", false, false
	}
	term := r.ws.TerminalForPane(cleanID)
	if term == nil {
		return "", "", false, false
	}
	title := findTabTitleForPane(r.ws.Tabs(), cleanID)
	return term.Text(), title, isTerminalPaneRunning(r.ws, cleanID), true
}

func paneCWDForTab(ws *workspace.Workspace, tab termcontract.TabState, paneID string) string {
	if ps, ok := ws.PanePromptState(paneID); ok && strings.TrimSpace(ps.CWD) != "" {
		return strings.TrimSpace(ps.CWD)
	}
	if sess := ws.SessionForPane(paneID); sess != nil && strings.TrimSpace(sess.Spec().CWD) != "" {
		return strings.TrimSpace(sess.Spec().CWD)
	}
	return strings.TrimSpace(tab.CWD)
}

func findTabTitleForPane(tabs []termcontract.TabState, paneID string) string {
	for _, tab := range tabs {
		for _, pid := range collectPaneIDs(tab.Root) {
			if pid == paneID {
				if cleanTitle := strings.TrimSpace(tab.Title); cleanTitle != "" {
					return cleanTitle
				}
				return paneID
			}
		}
	}
	return paneID
}

func isTerminalPaneRunning(ws *workspace.Workspace, paneID string) bool {
	if ws == nil || ws.Manager() == nil || strings.TrimSpace(paneID) == "" {
		return false
	}
	term := ws.TerminalForPane(paneID)
	if term == nil {
		return false
	}
	select {
	case <-term.Done():
		return false
	default:
	}
	ps, ok := ws.PanePromptState(paneID)
	if !ok || ps.Phase == session.PromptPhaseUnknown {
		return true
	}
	return ps.Phase == session.PromptPhaseRunning
}

func (sh *Shell) readSettingsVisible(track bool) bool {
	if sh == nil || sh.settingsState == nil {
		return false
	}
	if track {
		return sh.settingsState.IsVisible()
	}
	return sh.settingsState.IsActive()
}

func (sh *Shell) isWindowPaused() ui.Reader[bool] {
	eval := func(track bool) bool {
		if sh == nil || sh.closed.Load() {
			return true
		}
		return readSignal(sh.windowPaused, false, track)
	}
	return boolReader{
		get:  func() bool { return eval(true) },
		peek: func() bool { return eval(false) },
	}
}

func (sh *Shell) isBotSurfacePaused(sessionID string) ui.Reader[bool] {
	targetTab := chatTabPrefix + strings.TrimSpace(sessionID)
	eval := func(track bool) bool {
		if sh == nil || sh.closed.Load() {
			return true
		}
		winPaused := readSignal(sh.windowPaused, false, track)
		settingsVis := sh.readSettingsVisible(track)
		factoryActive := readSignal(sh.factoryTabOpen, false, track) && readSignal(sh.factoryTabActive, false, track)
		activeBlank := readSignal(sh.activeBlankTab, "", track)
		activeChat := readSignal(sh.activeChatTab, "", track)
		return winPaused || settingsVis || factoryActive || activeBlank != "" || activeChat != targetTab
	}
	return boolReader{
		get:  func() bool { return eval(true) },
		peek: func() bool { return eval(false) },
	}
}

func (sh *Shell) isBotHomePaused() ui.Reader[bool] {
	eval := func(track bool) bool {
		if sh == nil || sh.closed.Load() {
			return true
		}
		winPaused := readSignal(sh.windowPaused, false, track)
		settingsVis := sh.readSettingsVisible(track)
		botsOn := readSignal(sh.botsEnabledSig, true, track)
		mode := readSignal(sh.mode, ModeTerminal, track)
		insp := readSignal(sh.inspector, PaneEditor, track)
		return winPaused || settingsVis || !botsOn || mode != ModeSplit || insp != PaneBotHome
	}
	return boolReader{
		get:  func() bool { return eval(true) },
		peek: func() bool { return eval(false) },
	}
}
