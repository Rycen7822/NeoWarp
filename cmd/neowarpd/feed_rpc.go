package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func (d *Daemon) ensureFeedSupervisor() *feeds.Supervisor {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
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
	d.feedUnsub = sup.Subscribe(func(ev feeds.Event) {
		if d.server == nil || d.draining.Load() || strings.TrimSpace(ev.FeedID) == "" || strings.TrimSpace(ev.State) == "" {
			return
		}
		stateKey := ev.State + "\x00" + ev.Error
		pubMu.Lock()
		if lastStateKey[ev.FeedID] == stateKey {
			pubMu.Unlock()
			return
		}
		lastStateKey[ev.FeedID] = stateKey
		pubMu.Unlock()
		wireEv := feeds.Event{
			Type:   "state",
			FeedID: ev.FeedID,
			State:  ev.State,
			Error:  ev.Error,
		}
		if raw, err := json.Marshal(wireEv); err == nil {
			_, _ = d.server.PublishEvent("feed", rpcv1.MethodFeedEvent, raw)
		}
	})
	if dataDir != "" {
		if boards, err := home.LoadBoards(dataDir); err == nil {
			for _, b := range boards {
				for _, f := range b.Feeds {
					_, _ = sup.Register(b.BotID, feeds.ScopeBoard, b.ID, f)
				}
			}
		}
	}
	d.feedSup = sup
	return sup
}

func (d *Daemon) currentFeedSupervisor() *feeds.Supervisor {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	return d.feedSup
}

func (d *Daemon) closeFeedSupervisor() {
	d.svcMu.Lock()
	sup := d.feedSup
	unsub := d.feedUnsub
	d.feedSup = nil
	d.feedUnsub = nil
	d.svcMu.Unlock()
	if unsub != nil {
		unsub()
	}
	if sup != nil {
		sup.Close()
	}
}

func (d *Daemon) trackFeedClientConn(ctx context.Context, clientID string) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok || conn == nil {
		return
	}
	clean := strings.TrimSpace(clientID)
	if clean == "" {
		return
	}
	d.feedConnMu.Lock()
	if d.connFeedClients == nil {
		d.connFeedClients = make(map[*ipc.Conn]map[string]struct{})
	}
	clients := d.connFeedClients[conn]
	if clients == nil {
		clients = make(map[string]struct{})
		d.connFeedClients[conn] = clients
	}
	clients[clean] = struct{}{}
	d.feedConnMu.Unlock()
}

func (d *Daemon) releaseFeedClientsForConn(conn *ipc.Conn) {
	if conn == nil {
		return
	}
	d.feedConnMu.Lock()
	clients := d.connFeedClients[conn]
	delete(d.connFeedClients, conn)
	var toRelease []string
	for cid := range clients {
		stillTracked := false
		for _, other := range d.connFeedClients {
			if _, ok := other[cid]; ok {
				stillTracked = true
				break
			}
		}
		if !stillTracked {
			toRelease = append(toRelease, cid)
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
	for _, cid := range toRelease {
		sup.ReleaseClient(cid, false)
	}
}

func (d *Daemon) releaseSessionFeeds(sessionID string) {
	if sup := d.currentFeedSupervisor(); sup != nil {
		sup.ReleaseSession(sessionID)
	}
}

func (d *Daemon) onBoardUnpinnedFeeds(boardID, dataDir string) {
	sup := d.currentFeedSupervisor()
	if sup != nil {
		sup.RemoveBoard(boardID)
	}
	d.gcUnreferencedFeedBundles(dataDir)
}

func (d *Daemon) gcUnreferencedFeedBundles(dataDir string) {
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
	_, _ = feeds.NewBundleStore(dataDir).GC(refs)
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
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, mapFeedError(err)
	}
	botRec, err := svc.GetBot(ctx, botID)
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
	canvasRec, err := home.UpsertCanvasFeed(folder, sessID, canvasID, normSpec)
	if err != nil {
		return nil, mapFeedError(err)
	}

	sup := d.ensureFeedSupervisor()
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
	sup := d.ensureFeedSupervisor()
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
	resolvedFeed := d.resolveFeedIDForCaller(params.FeedID, sessID)
	canvasRec, removed, err := home.RemoveCanvasFeed(folder, sessID, params.CanvasID, resolvedFeed)
	if err != nil {
		return nil, mapFeedError(err)
	}
	if sup := d.currentFeedSupervisor(); sup != nil {
		if uerr := sup.Unregister(resolvedFeed, sessID); uerr != nil && !errors.Is(uerr, feeds.ErrFeedAccessDenied) {
			return nil, mapFeedError(uerr)
		}
		sup.ReleaseLease("session", feeds.LeaseConsumer, firstNonEmptyStr(sessID, canvasRec.ID), resolvedFeed, true)
	}
	return map[string]any{"ok": removed, "feed_id": resolvedFeed, "canvas_id": canvasRec.ID}, nil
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
	sup := d.ensureFeedSupervisor()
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
	ClientID  string   `json:"client_id,omitempty"`
	OwnerID   string   `json:"owner_id,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Metrics   []string `json:"metrics,omitempty"`
	Refresh   bool     `json:"refresh,omitempty"`
}

func (d *Daemon) decodeFeedTarget(raw json.RawMessage) (feedTargetParams, string, error) {
	var params feedTargetParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, "", invalidParamsErr(err)
	}
	target := d.resolveFeedIDForCaller(firstNonEmptyStr(params.ID, params.FeedID), params.SessionID)
	if target == "" {
		return params, "", invalidParamsErr(errors.New("feed id is required"))
	}
	return params, target, nil
}

func (d *Daemon) handleFeedStatus(_ context.Context, raw json.RawMessage) (any, error) {
	_, target, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	st, err := d.ensureFeedSupervisor().Status(target)
	if err != nil {
		return nil, mapFeedError(err)
	}
	return st, nil
}

func (d *Daemon) handleFeedRead(ctx context.Context, raw json.RawMessage) (any, error) {
	params, target, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup := d.ensureFeedSupervisor()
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

func (d *Daemon) handleFeedStart(ctx context.Context, raw json.RawMessage) (any, error) {
	params, target, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	clientID := firstNonEmptyStr(params.ClientID, "desktop")
	ownerID := firstNonEmptyStr(params.OwnerID, params.SessionID, "manual")
	d.trackFeedClientConn(ctx, clientID)
	st, err := d.ensureFeedSupervisor().AcquireLease(ctx, clientID, feeds.LeaseOwner, ownerID, target)
	if err != nil {
		return nil, mapFeedError(err)
	}
	return st, nil
}

func (d *Daemon) handleFeedStop(_ context.Context, raw json.RawMessage) (any, error) {
	params, target, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	if err := d.ensureFeedSupervisor().StopFeed(target, params.SessionID); err != nil {
		return nil, mapFeedError(err)
	}
	return map[string]any{"ok": true, "id": target}, nil
}

func (d *Daemon) handleFeedRestart(ctx context.Context, raw json.RawMessage) (any, error) {
	params, target, err := d.decodeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup := d.ensureFeedSupervisor()
	if err := sup.StopFeed(target, params.SessionID); err != nil {
		return nil, mapFeedError(err)
	}
	clientID := firstNonEmptyStr(params.ClientID, "desktop")
	ownerID := firstNonEmptyStr(params.OwnerID, params.SessionID, "manual")
	d.trackFeedClientConn(ctx, clientID)
	st, err := sup.AcquireLease(ctx, clientID, feeds.LeaseOwner, ownerID, target)
	if err != nil {
		return nil, mapFeedError(err)
	}
	return st, nil
}

func (d *Daemon) handleFeedLeaseAcquire(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		FeedID    string `json:"feed_id"`
		ClientID  string `json:"client_id,omitempty"`
		LeaseKind string `json:"lease_kind,omitempty"`
		OwnerID   string `json:"owner_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	if strings.TrimSpace(params.FeedID) == "" {
		return nil, invalidParamsErr(errors.New("feed_id is required"))
	}
	clientID := firstNonEmptyStr(params.ClientID, "desktop")
	d.trackFeedClientConn(ctx, clientID)
	st, err := d.ensureFeedSupervisor().AcquireLease(
		ctx,
		clientID,
		firstNonEmptyStr(params.LeaseKind, feeds.LeaseOwner),
		firstNonEmptyStr(params.OwnerID, "desktop"),
		params.FeedID,
	)
	if err != nil {
		return nil, mapFeedError(err)
	}
	return st, nil
}

func (d *Daemon) handleFeedLeaseRelease(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		FeedID    string `json:"feed_id"`
		ClientID  string `json:"client_id,omitempty"`
		LeaseKind string `json:"lease_kind,omitempty"`
		OwnerID   string `json:"owner_id,omitempty"`
		Immediate bool   `json:"immediate,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	clientID := firstNonEmptyStr(params.ClientID, "desktop")
	d.trackFeedClientConn(ctx, clientID)
	if sup := d.currentFeedSupervisor(); sup != nil {
		sup.ReleaseLease(
			clientID,
			firstNonEmptyStr(params.LeaseKind, feeds.LeaseOwner),
			firstNonEmptyStr(params.OwnerID, "desktop"),
			params.FeedID,
			params.Immediate,
		)
	}
	return map[string]any{"ok": true}, nil
}

var feedTopicPayload = json.RawMessage(`{"topics":["feed"]}`)

func (d *Daemon) handleFeedSubscribe(ctx context.Context, _ json.RawMessage) (any, error) {
	_ = d.ensureFeedSupervisor()
	return d.handleEventSubscribe(ctx, feedTopicPayload)
}

func (d *Daemon) handleFeedUnsubscribe(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.handleEventUnsubscribe(ctx, feedTopicPayload)
}

func (d *Daemon) resolveFeedIDForCaller(rawID, sessionID string) string {
	clean := strings.TrimSpace(rawID)
	if clean == "" {
		return ""
	}
	if _, _, _, scoped := home.ParseScopedKey(clean); scoped {
		return clean
	}
	if sess := strings.TrimSpace(sessionID); sess != "" {
		cand := home.ScopedSessionKey(sess, clean)
		if sup := d.currentFeedSupervisor(); sup != nil {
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

func (d *Daemon) cloneFeedsForBoardPin(
	dataDir, botID, botHome, boardID string,
	canvas home.CanvasRecord,
	openUISource string,
) (string, []home.FeedSpec, error) {
	if len(canvas.Feeds) == 0 && len(canvas.ConsumedFeeds) == 0 {
		return openUISource, nil, nil
	}
	sup := d.ensureFeedSupervisor()
	bundles := feeds.NewBundleStore(dataDir)

	var srcSpecs []home.FeedSpec
	seen := make(map[string]struct{})
	for _, f := range canvas.Feeds {
		if _, dup := seen[f.ID]; !dup {
			seen[f.ID] = struct{}{}
			srcSpecs = append(srcSpecs, f)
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
		srcSpecs = append(srcSpecs, src)
	}

	rewrittenSrc := openUISource
	clonedSpecs := make([]home.FeedSpec, 0, len(srcSpecs))
	for _, src := range srcSpecs {
		cloned, err := freezeFeedSpecForBoard(bundles, boardID, src)
		if err != nil {
			return "", nil, err
		}
		rewrittenSrc = feeds.RewriteOpenUIFeedID(rewrittenSrc, src.ID, cloned.ID)
		rewrittenSrc = feeds.RewriteOpenUIFeedID(rewrittenSrc, src.Slug, cloned.ID)
		clonedSpecs = append(clonedSpecs, cloned)
	}
	return rewrittenSrc, clonedSpecs, nil
}

func freezeFeedSpecForBoard(
	bundles *feeds.BundleStore,
	boardID string,
	src home.FeedSpec,
) (home.FeedSpec, error) {
	cloned := src
	cloned.ClonedFrom = src.ID
	cloned.ID = home.ScopedBoardKey(boardID, src.Slug)
	cloned.Command = slices.Clone(src.Command)

	if src.BundleHash != "" && bundles.BundlePath(src.BundleHash) != "" {
		return home.NormalizeFeedSpec(cloned)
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
