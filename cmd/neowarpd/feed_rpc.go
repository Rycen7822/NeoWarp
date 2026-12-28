package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type connFeedLease struct {
	clientID  string
	leaseKind string
	ownerID   string
	feedID    string
}

func (d *Daemon) ensureFeedSupervisor() *feeds.Supervisor {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.svcDraining || d.draining.Load() {
		return nil
	}
	if d.feedSup != nil {
		return d.feedSup
	}
	dataDir, _ := d.surfaceDataDir()
	probe := projects.NewWSLProbe("", nil)
	sup := feeds.NewSupervisor(feeds.SupervisorOptions{
		DataDir: dataDir,
		IsWSLDistroAlive: func(ctx context.Context, distro string) bool {
			state, err := probe.DistroState(ctx, distro)
			return err == nil && state == projects.DistroRunning
		},
	})
	var pubMu sync.Mutex
	lastStateKey := make(map[string]string)
	d.feedStateReset = func(feedID string) {
		clean := strings.TrimSpace(feedID)
		if clean == "" {
			return
		}
		pubMu.Lock()
		delete(lastStateKey, clean)
		pubMu.Unlock()
	}
	d.feedUnsub = sup.Subscribe(func(ev feeds.Event) {
		if d.server == nil || d.draining.Load() || strings.TrimSpace(ev.FeedID) == "" || strings.TrimSpace(ev.State) == "" {
			return
		}
		pubMu.Lock()
		defer pubMu.Unlock()
		if ev.State == feeds.StateStopped && ev.Error == "" {
			if _, had := lastStateKey[ev.FeedID]; !had {
				return
			}
			delete(lastStateKey, ev.FeedID)
		} else {
			stateKey := ev.State + "\x00" + ev.Error
			if lastStateKey[ev.FeedID] == stateKey {
				return
			}
			lastStateKey[ev.FeedID] = stateKey
		}
		wireEv := feeds.Event{
			Type:   "state",
			FeedID: ev.FeedID,
			State:  ev.State,
			Error:  ev.Error,
		}
		if raw, err := json.Marshal(wireEv); err == nil {
			_, _ = d.server.PublishEvent("feed", rpcv1.MethodFeedEvent, json.RawMessage(raw))
		}
	})
	if dataDir != "" {
		if boards, err := home.LoadBoards(dataDir); err == nil {
			for _, b := range boards {
				for _, f := range b.Feeds {
					f.OwnerSessionID = strings.TrimSpace(b.OwnerSessionID)
					_, _ = sup.Register(b.BotID, feeds.ScopeBoard, b.ID, f)
				}
			}
		}
	}
	d.feedSup = sup
	return sup
}

func (d *Daemon) requireFeedSupervisor() (*feeds.Supervisor, error) {
	sup := d.ensureFeedSupervisor()
	if sup == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	return sup, nil
}

func (d *Daemon) currentFeedSupervisor() *feeds.Supervisor {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	return d.feedSup
}

func (d *Daemon) resetFeedEventState(feedID string) {
	d.svcMu.Lock()
	fn := d.feedStateReset
	d.svcMu.Unlock()
	if fn != nil {
		fn(feedID)
	}
}

func (d *Daemon) closeFeedSupervisor() {
	d.svcMu.Lock()
	sup := d.feedSup
	unsub := d.feedUnsub
	d.feedSup = nil
	d.feedUnsub = nil
	d.feedStateReset = nil
	d.svcMu.Unlock()
	if unsub != nil {
		unsub()
	}
	if sup != nil {
		sup.Close()
	}
	d.feedConnMu.Lock()
	clear(d.connFeedLeases)
	d.feedConnMu.Unlock()
}

func normalizeConnFeedLease(clientID, leaseKind, ownerID, feedID string) connFeedLease {
	lk := strings.TrimSpace(leaseKind)
	if lk == "" {
		lk = feeds.LeaseOwner
	}
	return connFeedLease{
		clientID:  strings.TrimSpace(clientID),
		leaseKind: lk,
		ownerID:   strings.TrimSpace(ownerID),
		feedID:    strings.TrimSpace(feedID),
	}
}

func (d *Daemon) trackFeedConnLease(ctx context.Context, lease connFeedLease) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok || conn == nil || lease.clientID == "" || lease.feedID == "" {
		return
	}
	d.feedConnMu.Lock()
	if d.connFeedLeases == nil {
		d.connFeedLeases = make(map[*ipc.Conn]map[connFeedLease]struct{})
	}
	leases := d.connFeedLeases[conn]
	if leases == nil {
		leases = make(map[connFeedLease]struct{})
		d.connFeedLeases[conn] = leases
	}
	leases[lease] = struct{}{}
	d.feedConnMu.Unlock()
}

func (d *Daemon) untrackFeedConnLease(ctx context.Context, lease connFeedLease) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok || conn == nil || lease.clientID == "" || lease.feedID == "" {
		return
	}
	d.feedConnMu.Lock()
	if leases := d.connFeedLeases[conn]; leases != nil {
		delete(leases, lease)
		if len(leases) == 0 {
			delete(d.connFeedLeases, conn)
		}
	}
	d.feedConnMu.Unlock()
}

func (d *Daemon) releaseFeedClientsForConn(conn *ipc.Conn) {
	if conn == nil {
		return
	}
	d.feedConnMu.Lock()
	leases := d.connFeedLeases[conn]
	delete(d.connFeedLeases, conn)
	var toRelease []connFeedLease
	for l := range leases {
		stillHeld := false
		for _, other := range d.connFeedLeases {
			if _, ok := other[l]; ok {
				stillHeld = true
				break
			}
		}
		if !stillHeld {
			toRelease = append(toRelease, l)
		}
	}
	d.feedConnMu.Unlock()
	if len(toRelease) == 0 {
		return
	}
	sup := d.currentFeedSupervisor()
	if sup == nil {
		return
	}
	for _, l := range toRelease {
		sup.ReleaseLease(l.clientID, l.leaseKind, l.ownerID, l.feedID, false)
	}
}

func (d *Daemon) releaseSessionFeeds(sessionID string) {
	sup := d.currentFeedSupervisor()
	if sup == nil {
		return
	}
	clean := strings.TrimSpace(sessionID)
	if clean == "" {
		return
	}
	var ownedIDs []string
	for _, st := range sup.List("", clean, false) {
		if st.Scope == feeds.ScopeCanvas && st.OwnerSessionID == clean {
			ownedIDs = append(ownedIDs, st.ID)
		}
	}
	sup.ReleaseSession(clean)
	for _, id := range ownedIDs {
		d.resetFeedEventState(id)
	}
}

func (d *Daemon) onCanvasDeletedFeeds(canvas home.CanvasRecord, callerSessionID string) {
	sup := d.currentFeedSupervisor()
	if sup == nil {
		return
	}
	sessID := firstNonEmptyStr(callerSessionID, canvas.SessionID)
	for _, f := range canvas.Feeds {
		if err := sup.Unregister(f.ID, sessID); err == nil {
			d.resetFeedEventState(f.ID)
		}
	}
	ownerID := firstNonEmptyStr(sessID, canvas.ID)
	for _, cid := range canvas.ConsumedFeeds {
		sup.ReleaseLease("session", feeds.LeaseConsumer, ownerID, cid, true)
	}
}

func (d *Daemon) feedBundleStore(dataDir string) *feeds.BundleStore {
	if sup := d.currentFeedSupervisor(); sup != nil {
		if b := sup.Bundles(); b != nil {
			return b
		}
	}
	return feeds.NewBundleStore(dataDir)
}

func (d *Daemon) syncBoardFeedsAfterPinLocked(saved home.BoardRecord, prevFeeds []home.FeedSpec, dataDir string) {
	newIDs := make(map[string]struct{}, len(saved.Feeds))
	for _, f := range saved.Feeds {
		newIDs[f.ID] = struct{}{}
	}
	if sup := d.currentFeedSupervisor(); sup != nil {
		for _, oldF := range prevFeeds {
			if _, keep := newIDs[oldF.ID]; !keep {
				_ = sup.Unregister(oldF.ID, "")
				d.resetFeedEventState(oldF.ID)
			}
		}
	}
	if len(saved.Feeds) > 0 {
		if sup, err := d.requireFeedSupervisor(); err == nil {
			for _, f := range saved.Feeds {
				_, _ = sup.Register(saved.BotID, feeds.ScopeBoard, saved.ID, f)
			}
		}
	}
	if len(prevFeeds) > 0 {
		d.gcUnreferencedFeedBundlesLocked(dataDir)
	}
}

func (d *Daemon) syncBoardFeedsAfterClaimLocked(saved home.BoardRecord) {
	if len(saved.Feeds) == 0 {
		return
	}
	if sup := d.currentFeedSupervisor(); sup != nil {
		for _, f := range saved.Feeds {
			f.OwnerSessionID = strings.TrimSpace(saved.OwnerSessionID)
			_, _ = sup.Register(saved.BotID, feeds.ScopeBoard, saved.ID, f)
		}
	}
}

func (d *Daemon) onBoardUnpinnedFeedsLocked(boardID string, prevFeeds []home.FeedSpec, dataDir string) {
	if sup := d.currentFeedSupervisor(); sup != nil {
		sup.RemoveBoard(boardID)
	}
	for _, f := range prevFeeds {
		d.resetFeedEventState(f.ID)
	}
	d.gcUnreferencedFeedBundlesLocked(dataDir)
}

func (d *Daemon) gcUnreferencedFeedBundlesLocked(dataDir string) {
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	boards, err := home.LoadBoards(dataDir)
	if err != nil {
		return
	}
	refs := make(map[string]struct{})
	for _, b := range boards {
		for _, f := range b.Feeds {
			if h := strings.TrimSpace(f.BundleHash); h != "" {
				refs[h] = struct{}{}
			}
		}
	}
	_, _ = d.feedBundleStore(dataDir).GC(refs)
}

func (d *Daemon) registerFeedMethods() {
	d.registerActiveBot(rpcv1.MethodFeedAttach, d.handleFeedAttach)
	d.registerActiveBot(rpcv1.MethodFeedDetach, d.handleFeedDetach)
	d.registerActiveBot(rpcv1.MethodFeedConsume, d.handleFeedConsume)
	d.server.Register(rpcv1.MethodFeedList, d.handleFeedList)
	d.server.Register(rpcv1.MethodFeedStatus, d.handleFeedStatus)
	d.server.Register(rpcv1.MethodFeedRead, d.handleFeedRead)
	d.registerActiveBot(rpcv1.MethodFeedStart, d.handleFeedStart)
	d.registerActiveBot(rpcv1.MethodFeedStop, d.handleFeedStop)
	d.registerActiveBot(rpcv1.MethodFeedRestart, d.handleFeedRestart)
	d.server.Register(rpcv1.MethodFeedLeaseAcquire, d.handleFeedLeaseAcquire)
	d.server.Register(rpcv1.MethodFeedLeaseRelease, d.handleFeedLeaseRelease)
	d.server.Register(rpcv1.MethodFeedSubscribe, d.handleFeedSubscribe)
	d.server.Register(rpcv1.MethodFeedUnsubscribe, d.handleFeedUnsubscribe)
}

func mapFeedError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, feeds.ErrFeedNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, feeds.ErrFeedAccessDenied):
		return &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: err.Error()}
	case errors.Is(err, feeds.ErrSupervisorClosed):
		return &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: err.Error()}
	case errors.Is(err, home.ErrInvalidFeedSpec),
		errors.Is(err, feeds.ErrBundleSourceMissing),
		errors.Is(err, feeds.ErrBundleTooLarge):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, feeds.ErrWSLDistroStopped):
		return &rpcv1.Error{Code: rpcv1.CodePluginUnavailable, Message: err.Error()}
	case errors.Is(err, feeds.ErrPollTimeout):
		return &rpcv1.Error{Code: rpcv1.CodeTimeout, Message: err.Error()}
	default:
		return mapBotUIError(err)
	}
}

func (d *Daemon) handleFeedAttach(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID         string            `json:"id"`
		Slug       string            `json:"slug,omitempty"`
		CanvasID   string            `json:"canvas_id"`
		BotID      string            `json:"bot_id,omitempty"`
		SessionID  string            `json:"session_id,omitempty"`
		Mode       string            `json:"mode,omitempty"`
		EnvID      string            `json:"env_id,omitempty"`
		WorkingDir string            `json:"working_dir,omitempty"`
		ScriptDir  string            `json:"script_dir,omitempty"`
		RuntimeEnv string            `json:"runtime_env,omitempty"`
		Command    []string          `json:"command"`
		IntervalMS int               `json:"interval_ms,omitempty"`
		MemoryMB   int               `json:"memory_mb,omitempty"`
		CPUPct     int               `json:"cpu_pct,omitempty"`
		EnvVars    map[string]string `json:"env_vars,omitempty"`
		Start      *bool             `json:"start,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	canvasID := strings.TrimSpace(params.CanvasID)
	if canvasID == "" {
		return nil, invalidParamsErr(errors.New("canvas_id is required"))
	}
	sessID := strings.TrimSpace(params.SessionID)
	botID, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, sessID, true)
	if err != nil {
		return nil, err
	}
	botRec, err := d.lookupBotMetadata(ctx, botID)
	if err != nil {
		return nil, mapFeedError(err)
	}

	slug := firstNonEmptyStr(params.Slug, params.ID)
	if slug == "" {
		return nil, invalidParamsErr(errors.New("id or slug is required"))
	}
	_, _, parsedSlug, _ := home.ParseScopedKey(slug)
	feedID := parsedSlug
	if sessID != "" {
		feedID = home.ScopedSessionKey(sessID, parsedSlug)
	}
	envID := firstNonEmptyStr(params.EnvID, botRec.EnvID)
	wd := firstNonEmptyStr(params.WorkingDir, bots.EffectiveBotWorkingDir(envID, botRec.WorkingDir, botRec.ID, botRec.Folder))
	scriptDir := strings.TrimSpace(params.ScriptDir)
	if scriptDir == "" && sessID != "" {
		scriptDir = bots.SessionScratchDir(envID, wd, sessID)
	}
	rtEnv := firstNonEmptyStr(params.RuntimeEnv, botRec.RuntimeEnv)

	spec := home.FeedSpec{
		ID:             feedID,
		Slug:           parsedSlug,
		OwnerSessionID: sessID,
		Mode:           params.Mode,
		EnvID:          envID,
		WorkingDir:     wd,
		ScriptDir:      scriptDir,
		RuntimeEnv:     rtEnv,
		Command:        params.Command,
		IntervalMS:     params.IntervalMS,
		Activation:     home.FeedActivationVisible,
		MemoryMB:       params.MemoryMB,
		CPUPct:         params.CPUPct,
		EnvVars:        params.EnvVars,
	}
	normSpec, err := home.NormalizeFeedSpec(spec)
	if err != nil {
		return nil, mapFeedError(err)
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	canvasRec, err := home.UpsertCanvasFeed(folder, sessID, canvasID, normSpec)
	if err != nil {
		return nil, mapFeedError(err)
	}
	if _, err := sup.Register(botID, feeds.ScopeCanvas, canvasRec.ID, normSpec); err != nil {
		return nil, mapFeedError(err)
	}
	var st feeds.StatusRecord
	if params.Start == nil || *params.Start {
		st, err = sup.AcquireLease(ctx, "session", feeds.LeaseOwner, firstNonEmptyStr(sessID, canvasRec.ID), normSpec.ID)
		if err != nil {
			return nil, mapFeedError(err)
		}
	} else {
		st, _ = sup.Status(normSpec.ID)
	}
	return map[string]any{"feed": normSpec, "status": st, "canvas_id": canvasRec.ID}, nil
}

func (d *Daemon) handleFeedConsume(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		CanvasID  string `json:"canvas_id"`
		FromFeed  string `json:"from_feed"`
		BotID     string `json:"bot_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	canvasID := strings.TrimSpace(params.CanvasID)
	fromFeed := strings.TrimSpace(params.FromFeed)
	if canvasID == "" || fromFeed == "" {
		return nil, invalidParamsErr(errors.New("canvas_id and from_feed are required"))
	}
	sessID := strings.TrimSpace(params.SessionID)
	botID, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, sessID, true)
	if err != nil {
		return nil, err
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	srcSpec, err := d.resolveFeedSpecForBot(sup, folder, botID, fromFeed)
	if err != nil {
		return nil, mapFeedError(err)
	}
	canvasRec, err := home.AddCanvasConsumedFeed(folder, sessID, canvasID, srcSpec.ID)
	if err != nil {
		return nil, mapFeedError(err)
	}
	st, err := sup.AcquireLease(ctx, "session", feeds.LeaseConsumer, firstNonEmptyStr(sessID, canvasRec.ID), srcSpec.ID)
	if err != nil {
		return nil, mapFeedError(err)
	}
	return map[string]any{
		"canvas_id": canvasRec.ID,
		"feed_id":   srcSpec.ID,
		"read_only": true,
		"status":    st,
	}, nil
}

func (d *Daemon) handleFeedDetach(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		CanvasID  string `json:"canvas_id"`
		FeedID    string `json:"feed_id"`
		BotID     string `json:"bot_id,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	if strings.TrimSpace(params.CanvasID) == "" || strings.TrimSpace(params.FeedID) == "" {
		return nil, invalidParamsErr(errors.New("canvas_id and feed_id are required"))
	}
	sessID := strings.TrimSpace(params.SessionID)
	_, folder, err := d.resolveCanvasBotHome(ctx, params.BotID, sessID, true)
	if err != nil {
		return nil, err
	}
	prevCanvas, _, gerr := home.GetCanvasForSession(folder, sessID, params.CanvasID)
	if gerr != nil {
		return nil, mapFeedError(gerr)
	}
	resolvedFeed := d.resolveFeedIDForCaller(d.currentFeedSupervisor(), params.FeedID, sessID)
	cleanRaw := strings.TrimSpace(params.FeedID)
	ownedID := ""
	for _, f := range prevCanvas.Feeds {
		if f.ID == resolvedFeed || f.Slug == resolvedFeed || f.ID == cleanRaw || f.Slug == cleanRaw {
			ownedID = f.ID
			break
		}
	}
	consumedID := ""
	for _, cid := range prevCanvas.ConsumedFeeds {
		if cid == resolvedFeed || cid == cleanRaw {
			consumedID = cid
			break
		}
	}
	removeKey := firstNonEmptyStr(ownedID, consumedID, resolvedFeed)
	canvasRec, removed, err := home.RemoveCanvasFeed(folder, sessID, params.CanvasID, removeKey)
	if err != nil {
		return nil, mapFeedError(err)
	}
	if removed {
		if sup := d.currentFeedSupervisor(); sup != nil {
			if ownedID != "" {
				if kind, _, _, _ := home.ParseScopedKey(ownedID); kind != "b" {
					if uerr := sup.Unregister(ownedID, sessID); uerr != nil && !errors.Is(uerr, feeds.ErrFeedAccessDenied) {
						return nil, mapFeedError(uerr)
					}
					d.resetFeedEventState(ownedID)
				}
			}
			if consumedID != "" {
				sup.ReleaseLease("session", feeds.LeaseConsumer, firstNonEmptyStr(sessID, canvasRec.ID), consumedID, true)
			}
		}
	}
	return map[string]any{"ok": removed, "feed_id": removeKey, "canvas_id": canvasRec.ID}, nil
}

func (d *Daemon) handleFeedList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID            string `json:"bot_id,omitempty"`
		SessionID        string `json:"session_id,omitempty"`
		IncludeBotShared bool   `json:"include_bot_shared,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(params.BotID) != "" {
		if _, folder, err := d.resolveOptionalBotHome(ctx, params.BotID); err == nil && folder != "" {
			d.hydrateBotCanvasFeeds(sup, params.BotID, folder)
		}
	}
	list := sup.List(params.BotID, params.SessionID, params.IncludeBotShared)
	if list == nil {
		list = []feeds.StatusRecord{}
	}
	return map[string]any{"feeds": list}, nil
}

type feedTargetParams struct {
	ID        string   `json:"id,omitempty"`
	FeedID    string   `json:"feed_id,omitempty"`
	BotID     string   `json:"bot_id,omitempty"`
	ClientID  string   `json:"client_id,omitempty"`
	LeaseKind string   `json:"lease_kind,omitempty"`
	OwnerID   string   `json:"owner_id,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Metrics   []string `json:"metrics,omitempty"`
	Refresh   bool     `json:"refresh,omitempty"`
	Immediate bool     `json:"immediate,omitempty"`
}

func (d *Daemon) decodeFeedTarget(raw json.RawMessage) (feedTargetParams, string, error) {
	var params feedTargetParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, "", invalidParamsErr(err)
	}
	rawTarget := firstNonEmptyStr(params.ID, params.FeedID)
	if rawTarget == "" {
		return params, "", invalidParamsErr(errors.New("feed id is required"))
	}
	return params, rawTarget, nil
}

func (d *Daemon) resolveTargetWithHydration(
	ctx context.Context,
	sup *feeds.Supervisor,
	rawID, botID, sessionID string,
) string {
	resolved := d.resolveFeedIDForCaller(sup, rawID, sessionID)
	if _, _, ok := sup.Lookup(resolved); ok {
		return resolved
	}
	if kind, _, _, scoped := home.ParseScopedKey(resolved); scoped && kind == "b" {
		return resolved
	}
	if strings.TrimSpace(botID) != "" || strings.TrimSpace(sessionID) != "" {
		if rBot, folder, err := d.resolveCanvasBotHome(ctx, botID, sessionID, false); err == nil && folder != "" {
			d.hydrateBotCanvasFeeds(sup, rBot, folder)
			resolved = d.resolveFeedIDForCaller(sup, rawID, sessionID)
			if _, _, ok := sup.Lookup(resolved); ok {
				return resolved
			}
		}
	}
	for bID, folder := range d.listBotHomeDirsForPrompts() {
		d.hydrateBotCanvasFeeds(sup, bID, folder)
	}
	return d.resolveFeedIDForCaller(sup, rawID, sessionID)
}

func (d *Daemon) acquireTrackedLease(
	ctx context.Context,
	sup *feeds.Supervisor,
	clientID, leaseKind, ownerID, feedID string,
	bindConn bool,
) (feeds.StatusRecord, error) {
	st, err := sup.AcquireLease(ctx, clientID, leaseKind, ownerID, feedID)
	if err != nil {
		return feeds.StatusRecord{}, mapFeedError(err)
	}
	if bindConn {
		d.trackFeedConnLease(ctx, normalizeConnFeedLease(clientID, leaseKind, ownerID, feedID))
	}
	return st, nil
}

func (d *Daemon) handleFeedStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := d.resolveTargetWithHydration(ctx, sup, rawTarget, params.BotID, params.SessionID)
	st, err := sup.Status(target)
	if err != nil {
		return nil, mapFeedError(err)
	}
	return st, nil
}

func (d *Daemon) handleFeedRead(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := d.resolveTargetWithHydration(ctx, sup, rawTarget, params.BotID, params.SessionID)
	var snap feeds.Snapshot
	if params.Refresh {
		snap, err = sup.Refresh(ctx, target, params.Metrics)
	} else {
		snap, err = sup.Read(ctx, target, params.Metrics)
	}
	if err != nil {
		return nil, mapFeedError(err)
	}
	return snap, nil
}

func (d *Daemon) assertSessionCanOwnFeed(sup *feeds.Supervisor, target, sessionID string) error {
	sess := strings.TrimSpace(sessionID)
	if sess == "" {
		return nil
	}
	spec, _, ok := sup.Lookup(target)
	if ok && spec.OwnerSessionID != "" && spec.OwnerSessionID != sess {
		return mapFeedError(fmt.Errorf("%w: feed %q is owned by %q", feeds.ErrFeedAccessDenied, target, spec.OwnerSessionID))
	}
	return nil
}

func (d *Daemon) handleFeedStart(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := d.resolveTargetWithHydration(ctx, sup, rawTarget, params.BotID, params.SessionID)
	if err := d.assertSessionCanOwnFeed(sup, target, params.SessionID); err != nil {
		return nil, err
	}
	explicitClient := strings.TrimSpace(params.ClientID)
	clientID := firstNonEmptyStr(explicitClient, "manual")
	ownerID := firstNonEmptyStr(params.OwnerID, params.SessionID, "manual")
	return d.acquireTrackedLease(ctx, sup, clientID, feeds.LeaseOwner, ownerID, target, explicitClient != "")
}

func (d *Daemon) handleFeedStop(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := d.resolveTargetWithHydration(ctx, sup, rawTarget, params.BotID, params.SessionID)
	if err := sup.StopFeed(target, params.SessionID); err != nil {
		return nil, mapFeedError(err)
	}
	return map[string]any{"ok": true, "id": target}, nil
}

func (d *Daemon) handleFeedRestart(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := d.resolveTargetWithHydration(ctx, sup, rawTarget, params.BotID, params.SessionID)
	if err := d.assertSessionCanOwnFeed(sup, target, params.SessionID); err != nil {
		return nil, err
	}
	if err := sup.StopFeed(target, params.SessionID); err != nil {
		return nil, mapFeedError(err)
	}
	explicitClient := strings.TrimSpace(params.ClientID)
	clientID := firstNonEmptyStr(explicitClient, "manual")
	ownerID := firstNonEmptyStr(params.OwnerID, params.SessionID, "manual")
	return d.acquireTrackedLease(ctx, sup, clientID, feeds.LeaseOwner, ownerID, target, explicitClient != "")
}

func (d *Daemon) handleFeedLeaseAcquire(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := d.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := d.resolveTargetWithHydration(ctx, sup, rawTarget, params.BotID, params.SessionID)
	clientID := firstNonEmptyStr(params.ClientID, "desktop")
	leaseKind := firstNonEmptyStr(params.LeaseKind, feeds.LeaseOwner)
	ownerID := firstNonEmptyStr(params.OwnerID, "desktop")
	return d.acquireTrackedLease(ctx, sup, clientID, leaseKind, ownerID, target, true)
}

func (d *Daemon) handleFeedLeaseRelease(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	clientID := firstNonEmptyStr(params.ClientID, "desktop")
	leaseKind := firstNonEmptyStr(params.LeaseKind, feeds.LeaseOwner)
	ownerID := firstNonEmptyStr(params.OwnerID, "desktop")
	target := rawTarget
	resp := map[string]any{"ok": true}
	if sup := d.currentFeedSupervisor(); sup != nil {
		target = d.resolveFeedIDForCaller(sup, rawTarget, params.SessionID)
		sup.ReleaseLease(clientID, leaseKind, ownerID, target, params.Immediate)
		if st, serr := sup.Status(target); serr == nil {
			resp["state"] = st.State
		}
	}
	d.untrackFeedConnLease(ctx, normalizeConnFeedLease(clientID, leaseKind, ownerID, target))
	return resp, nil
}

var feedTopicPayload = json.RawMessage(`{"topics":["feed"]}`)

func (d *Daemon) handleFeedSubscribe(ctx context.Context, _ json.RawMessage) (any, error) {
	d.svcMu.Lock()
	draining := d.svcDraining || d.draining.Load()
	d.svcMu.Unlock()
	if draining {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	return d.handleEventSubscribe(ctx, feedTopicPayload)
}

func (d *Daemon) handleFeedUnsubscribe(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.handleEventUnsubscribe(ctx, feedTopicPayload)
}

func (d *Daemon) resolveFeedIDForCaller(sup *feeds.Supervisor, rawID, sessionID string) string {
	clean := strings.TrimSpace(rawID)
	if clean == "" {
		return ""
	}
	if _, _, _, scoped := home.ParseScopedKey(clean); scoped {
		return clean
	}
	if sess := strings.TrimSpace(sessionID); sess != "" {
		cand := home.ScopedSessionKey(sess, clean)
		if sup != nil {
			if _, _, ok := sup.Lookup(cand); ok {
				return cand
			}
		}
	}
	return clean
}

func (d *Daemon) resolveFeedSpecForBot(
	sup *feeds.Supervisor, botHome, botID, feedID string,
) (home.FeedSpec, error) {
	if spec, _, ok := sup.Lookup(feedID); ok {
		return spec, nil
	}
	d.hydrateBotCanvasFeeds(sup, botID, botHome)
	if spec, _, ok := sup.Lookup(feedID); ok {
		return spec, nil
	}
	return home.FeedSpec{}, fmt.Errorf("%w: %s", feeds.ErrFeedNotFound, feedID)
}

func (d *Daemon) hydrateBotCanvasFeeds(sup *feeds.Supervisor, botID, botHome string) {
	if sup == nil || strings.TrimSpace(botHome) == "" {
		return
	}
	canvases, err := home.LoadCanvases(botHome)
	if err != nil {
		return
	}
	for _, c := range canvases {
		for _, f := range c.Feeds {
			if _, _, ok := sup.Lookup(f.ID); !ok {
				_, _ = sup.Register(botID, feeds.ScopeCanvas, c.ID, f)
			}
		}
	}
}

func uniqueBoardFeedSlug(base string, used map[string]struct{}) string {
	clean := strings.TrimSpace(base)
	if clean == "" {
		clean = "feed"
	}
	if _, taken := used[clean]; !taken {
		used[clean] = struct{}{}
		return clean
	}
	for n := 2; ; n++ {
		cand := clean + "-" + strconv.Itoa(n)
		if _, taken := used[cand]; !taken {
			used[cand] = struct{}{}
			return cand
		}
	}
}

func (d *Daemon) cloneFeedsForBoardPin(
	sup *feeds.Supervisor,
	dataDir, botID, botHome, boardID, ownerSessionID string,
	canvas home.CanvasRecord,
	openUISource string,
) (string, []home.FeedSpec, error) {
	if len(canvas.Feeds) == 0 && len(canvas.ConsumedFeeds) == 0 {
		return openUISource, nil, nil
	}
	bundles := sup.Bundles()
	if bundles == nil {
		bundles = d.feedBundleStore(dataDir)
	}

	type srcEntry struct {
		spec  home.FeedSpec
		owned bool
	}
	var srcEntries []srcEntry
	seen := make(map[string]struct{})
	for _, f := range canvas.Feeds {
		if _, dup := seen[f.ID]; !dup {
			seen[f.ID] = struct{}{}
			srcEntries = append(srcEntries, srcEntry{spec: f, owned: true})
		}
	}
	for _, consumedID := range canvas.ConsumedFeeds {
		if _, dup := seen[consumedID]; dup {
			continue
		}
		src, err := d.resolveFeedSpecForBot(sup, botHome, botID, consumedID)
		if err != nil {
			return "", nil, err
		}
		seen[consumedID] = struct{}{}
		srcEntries = append(srcEntries, srcEntry{spec: src, owned: false})
	}

	rewrittenSrc := openUISource
	clonedSpecs := make([]home.FeedSpec, 0, len(srcEntries))
	usedSlugs := make(map[string]struct{}, len(srcEntries))
	for _, entry := range srcEntries {
		src := entry.spec
		boardSlug := uniqueBoardFeedSlug(src.Slug, usedSlugs)
		cloned, err := freezeFeedSpecForBoard(bundles, boardID, boardSlug, ownerSessionID, src)
		if err != nil {
			return "", nil, err
		}
		rewrittenSrc = feeds.RewriteOpenUIFeedID(rewrittenSrc, src.ID, cloned.ID)
		if entry.owned || boardSlug == src.Slug {
			rewrittenSrc = feeds.RewriteOpenUIFeedID(rewrittenSrc, src.Slug, cloned.ID)
		}
		clonedSpecs = append(clonedSpecs, cloned)
	}
	return rewrittenSrc, clonedSpecs, nil
}

func freezeFeedSpecForBoard(
	bundles *feeds.BundleStore,
	boardID, boardSlug, ownerSessionID string,
	src home.FeedSpec,
) (home.FeedSpec, error) {
	cloned := src
	cloned.ClonedFrom = src.ID
	cloned.Slug = boardSlug
	cloned.ID = home.ScopedBoardKey(boardID, boardSlug)
	cloned.OwnerSessionID = strings.TrimSpace(ownerSessionID)
	cloned.Command = slices.Clone(src.Command)

	if src.BundleHash != "" {
		if bp := bundles.BundlePath(src.BundleHash); bp != "" {
			if info, err := os.Stat(bp); err == nil && info.IsDir() {
				return home.NormalizeFeedSpec(cloned)
			}
		}
		cloned.BundleHash = ""
	}

	_, isWSL := bots.ParseWSLDistro(src.EnvID)
	srcDir := strings.TrimSpace(src.ScriptDir)
	if srcDir == "" {
		srcDir = strings.TrimSpace(src.WorkingDir)
	}
	hostSrcPath := srcDir
	if isWSL {
		if distro, ok := bots.ParseWSLDistro(src.EnvID); ok && strings.HasPrefix(srcDir, "/") {
			hostSrcPath = `\\wsl.localhost\` + distro + filepath.FromSlash(srcDir)
		}
	}
	if hostSrcPath != "" {
		if hash, bundleHostDir, _, err := bundles.SnapshotPath(hostSrcPath); err == nil {
			cloned.BundleHash = hash
			bundleExecDir := bundleHostDir
			if isWSL {
				if distro, ok := bots.ParseWSLDistro(src.EnvID); ok {
					if wslBundle, convOK := bots.ConvertWindowsPathToWSL(distro, bundleHostDir); convOK {
						bundleExecDir = wslBundle
					}
				}
			}
			cloned.Command = feeds.RewriteCommandForBundle(cloned.Command, srcDir, bundleExecDir, isWSL)
			cloned.ScriptDir = bundleExecDir
			if cloned.WorkingDir == srcDir {
				cloned.WorkingDir = bundleExecDir
			}
		} else if !errors.Is(err, feeds.ErrBundleSourceMissing) {
			return home.FeedSpec{}, err
		}
	}
	return home.NormalizeFeedSpec(cloned)
}

func generateBoardID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "board-" + hex.EncodeToString(b[:])
}
