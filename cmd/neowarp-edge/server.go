package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	wslsp "github.com/Rycen7822/NeoWarp/core/workspace/lsp"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type edgeServerConfig struct {
	DataDir          string
	Version          string
	BinaryHash       string
	PrimaryEndpoint  *ipc.Endpoint
	PreferredMCPPort int
	LSPLauncher      wslsp.Launcher
	IdleTimeout      time.Duration
	OnIdleExit       func()
	OnShutdown       func()
}

type edgeConnFeedLease struct {
	clientID  string
	leaseKind string
	ownerID   string
	feedID    string
}

type edgeServer struct {
	cfg       edgeServerConfig
	ipcServer *ipc.Server
	mcp       *edgeMCPGateway
	lsp       *edgeLSPHost
	localGit  *wsgit.Service

	attachedClients atomic.Int64
	closing         atomic.Bool

	idleMu    sync.Mutex
	idleTimer *time.Timer
	idleGen   uint64

	feedMu         sync.Mutex
	feedSup        *feeds.Supervisor
	feedUnsub      func()
	feedStateReset func(string)

	feedConnMu     sync.Mutex
	connFeedLeases map[*ipc.Conn]map[edgeConnFeedLease]struct{}
}

func newEdgeServer(cfg edgeServerConfig) *edgeServer {
	s := &edgeServer{
		cfg:            cfg,
		localGit:       wsgit.NewLocalService(),
		connFeedLeases: make(map[*ipc.Conn]map[edgeConnFeedLease]struct{}),
	}
	s.ipcServer = ipc.NewServer(ipc.ServerConfig{
		ServerName: "neowarp-edge",
		Version:    cfg.Version,
		BinaryHash: cfg.BinaryHash,
		Features: []string{
			"feeds.v1",
			"mcp.gateway.v1",
			"lsp.v1",
			"stateless.projects.v1",
		},
		MaxConcurrentCalls: rpcv1.MaxConcurrentRequests,
		OnClientChange:     s.onClientChange,
		OnDisconnect:       s.onDisconnect,
	})
	s.mcp = newEdgeMCPGateway(cfg.DataDir, cfg.Version, cfg.PrimaryEndpoint, cfg.PreferredMCPPort)
	s.lsp = newEdgeLSPHost(s.ipcServer, cfg.LSPLauncher)

	s.registerCoreMethods()
	s.registerFeedMethods()
	s.registerMCPMethods()
	s.registerLSPMethods()
	s.registerStatelessProjectMethods()
	s.scheduleIdleCheck()
	return s
}

func (s *edgeServer) IPCServer() *ipc.Server { return s.ipcServer }

func (s *edgeServer) Close() {
	if !s.closing.CompareAndSwap(false, true) {
		return
	}
	s.cancelIdleTimer()
	s.closeFeedSupervisor()
	if s.lsp != nil {
		s.lsp.close()
	}
	if s.mcp != nil {
		s.mcp.close()
	}
}

func (s *edgeServer) onClientChange(attached int) {
	s.attachedClients.Store(int64(attached))
	if attached > 0 {
		s.cancelIdleTimer()
		return
	}
	s.scheduleIdleCheck()
}

func (s *edgeServer) onDisconnect(conn *ipc.Conn) {
	s.releaseFeedClientsForConn(conn)
}

func (s *edgeServer) cancelIdleTimer() {
	s.idleMu.Lock()
	s.idleGen++
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.idleMu.Unlock()
}

func (s *edgeServer) scheduleIdleCheck() {
	if s.cfg.IdleTimeout <= 0 || s.cfg.OnIdleExit == nil {
		return
	}
	s.idleMu.Lock()
	if s.closing.Load() {
		s.idleMu.Unlock()
		return
	}
	s.idleGen++
	gen := s.idleGen
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.idleTimer = time.AfterFunc(s.cfg.IdleTimeout, func() {
		s.idleMu.Lock()
		if s.idleGen != gen || s.closing.Load() {
			s.idleMu.Unlock()
			return
		}
		s.idleMu.Unlock()
		if s.attachedClients.Load() > 0 || s.hasActiveWorkloads() {
			return
		}
		s.cfg.OnIdleExit()
	})
	s.idleMu.Unlock()
}

func (s *edgeServer) hasActiveWorkloads() bool {
	if s.mcp != nil && s.mcp.listening() {
		return true
	}
	if s.lsp != nil && s.lsp.activeCount() > 0 {
		return true
	}
	if sup := s.currentFeedSupervisor(); sup != nil {
		workers, leases := sup.Stats()
		if workers > 0 || leases > 0 {
			return true
		}
	}
	return false
}

func (s *edgeServer) registerCoreMethods() {
	s.ipcServer.Register(rpcv1.MethodEdgeStatus, s.handleEdgeStatus)
	s.ipcServer.Register(rpcv1.MethodEdgeShutdown, s.handleEdgeShutdown)
	s.ipcServer.Register(rpcv1.MethodEventSubscribe, s.handleEventSubscribe)
	s.ipcServer.Register(rpcv1.MethodEventUnsubscribe, s.handleEventUnsubscribe)
}

func (s *edgeServer) handleEdgeStatus(_ context.Context, _ json.RawMessage) (any, error) {
	var feedWorkers, feedLeases int
	if sup := s.currentFeedSupervisor(); sup != nil {
		feedWorkers, feedLeases = sup.Stats()
	}
	var mcpEnabled bool
	var mcpURL string
	var mcpPort, mcpTokens int
	var primaryAddr string
	if s.mcp != nil {
		mcpEnabled, _ = s.mcp.mcpSrv.Policy()
		mcpTokens = s.mcp.mcpSrv.ActiveTokenCount()
		mcpPort = s.mcp.gateway.Port()
		if origin := s.mcp.gateway.Origin(); origin != "" {
			mcpURL = strings.TrimRight(origin, "/") + "/ade/mcp"
		}
		primaryAddr = s.mcp.primaryEndpoint().Address
	}
	return rpcv1.EdgeStatusResult{
		PID:               os.Getpid(),
		Version:           s.cfg.Version,
		BinaryHash:        s.cfg.BinaryHash,
		DataDir:           s.cfg.DataDir,
		AttachedClients:   s.ipcServer.AttachedClients(),
		ActiveFeedWorkers: feedWorkers,
		ActiveFeedLeases:  feedLeases,
		ActiveLSPServers:  s.lsp.activeCount(),
		MCPEnabled:        mcpEnabled,
		MCPURL:            mcpURL,
		MCPPort:           mcpPort,
		MCPActiveTokens:   mcpTokens,
		PrimaryEndpoint:   primaryAddr,
	}, nil
}

func (s *edgeServer) handleEdgeShutdown(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.EdgeShutdownParams
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}
	if s.cfg.OnShutdown != nil {
		go func() {
			time.Sleep(15 * time.Millisecond)
			s.cfg.OnShutdown()
		}()
	}
	return rpcv1.EdgeShutdownResult{OK: true}, nil
}

func (s *edgeServer) handleEventSubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.handleEventSubChange(ctx, raw, true)
}

func (s *edgeServer) handleEventUnsubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.handleEventSubChange(ctx, raw, false)
}

func (s *edgeServer) handleEventSubChange(ctx context.Context, raw json.RawMessage, subscribe bool) (any, error) {
	var params struct {
		Topic  string   `json:"topic,omitempty"`
		Topics []string `json:"topics,omitempty"`
	}
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}
	var topics []string
	for _, rawTopic := range append([]string{params.Topic}, params.Topics...) {
		if t := strings.TrimSpace(rawTopic); t != "" {
			topics = append(topics, t)
		}
	}
	if len(topics) == 0 {
		topics = []string{ipc.EventTopicAll}
	}
	op := s.ipcServer.UnsubscribeConn
	if subscribe {
		op = s.ipcServer.SubscribeConn
	}
	for _, topic := range topics {
		if subscribe && topic == "feed" {
			_ = s.ensureFeedSupervisor()
		}
		if err := op(ctx, topic); err != nil {
			if errors.Is(err, ipc.ErrNoConnInContext) || errors.Is(err, ipc.ErrEmptyTopic) {
				return nil, invalidEdgeParamsErr(err)
			}
			return nil, err
		}
	}
	resp := map[string]any{"ok": true, "topic": topics[0], "topics": topics}
	if subscribe {
		resp["seq"] = s.ipcServer.EventSeq()
	}
	return resp, nil
}

func (s *edgeServer) ensureFeedSupervisor() *feeds.Supervisor {
	s.feedMu.Lock()
	defer s.feedMu.Unlock()
	if s.closing.Load() {
		return nil
	}
	if s.feedSup != nil {
		return s.feedSup
	}
	sup := feeds.NewSupervisor(feeds.SupervisorOptions{
		DataDir: s.cfg.DataDir,
		IsWSLDistroAlive: func(ctx context.Context, distro string) bool {
			return edgeIsWSLDistroRunning(ctx, distro)
		},
	})
	var pubMu sync.Mutex
	lastStateKey := make(map[string]string)
	s.feedStateReset = func(feedID string) {
		clean := strings.TrimSpace(feedID)
		if clean == "" {
			return
		}
		pubMu.Lock()
		delete(lastStateKey, clean)
		pubMu.Unlock()
	}
	s.feedUnsub = sup.Subscribe(func(ev feeds.Event) {
		if s.ipcServer == nil || s.closing.Load() || strings.TrimSpace(ev.FeedID) == "" || strings.TrimSpace(ev.State) == "" {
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
			_, _ = s.ipcServer.PublishEvent("feed", rpcv1.MethodFeedEvent, json.RawMessage(raw))
		}
	})
	s.hydrateBoardsLocked(sup)
	s.feedSup = sup
	return sup
}

func (s *edgeServer) hydrateBoardsLocked(sup *feeds.Supervisor) {
	if sup == nil || strings.TrimSpace(s.cfg.DataDir) == "" {
		return
	}
	boards, err := home.LoadBoards(s.cfg.DataDir)
	if err != nil {
		return
	}
	for _, b := range boards {
		for _, f := range b.Feeds {
			f.OwnerSessionID = strings.TrimSpace(b.OwnerSessionID)
			_, _ = sup.Register(b.BotID, feeds.ScopeBoard, b.ID, f)
		}
	}
}

func (s *edgeServer) requireFeedSupervisor() (*feeds.Supervisor, error) {
	sup := s.ensureFeedSupervisor()
	if sup == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: "neowarp-edge is closing"}
	}
	return sup, nil
}

func (s *edgeServer) currentFeedSupervisor() *feeds.Supervisor {
	s.feedMu.Lock()
	defer s.feedMu.Unlock()
	return s.feedSup
}

func (s *edgeServer) resetFeedEventState(feedID string) {
	s.feedMu.Lock()
	fn := s.feedStateReset
	s.feedMu.Unlock()
	if fn != nil {
		fn(feedID)
	}
}

func (s *edgeServer) closeFeedSupervisor() {
	s.feedMu.Lock()
	sup := s.feedSup
	unsub := s.feedUnsub
	s.feedSup = nil
	s.feedUnsub = nil
	s.feedStateReset = nil
	s.feedMu.Unlock()
	if unsub != nil {
		unsub()
	}
	if sup != nil {
		sup.Close()
	}
	s.feedConnMu.Lock()
	clear(s.connFeedLeases)
	s.feedConnMu.Unlock()
}

func normalizeEdgeConnFeedLease(clientID, leaseKind, ownerID, feedID string) edgeConnFeedLease {
	lk := strings.TrimSpace(leaseKind)
	if lk == "" {
		lk = feeds.LeaseOwner
	}
	return edgeConnFeedLease{
		clientID:  strings.TrimSpace(clientID),
		leaseKind: lk,
		ownerID:   strings.TrimSpace(ownerID),
		feedID:    strings.TrimSpace(feedID),
	}
}

func (s *edgeServer) trackFeedConnLease(ctx context.Context, lease edgeConnFeedLease) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok || conn == nil || lease.clientID == "" || lease.feedID == "" {
		return
	}
	s.feedConnMu.Lock()
	leases := s.connFeedLeases[conn]
	if leases == nil {
		leases = make(map[edgeConnFeedLease]struct{})
		s.connFeedLeases[conn] = leases
	}
	leases[lease] = struct{}{}
	s.feedConnMu.Unlock()
}

func (s *edgeServer) untrackFeedConnLease(ctx context.Context, lease edgeConnFeedLease) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok || conn == nil || lease.clientID == "" || lease.feedID == "" {
		return
	}
	s.feedConnMu.Lock()
	if leases := s.connFeedLeases[conn]; leases != nil {
		delete(leases, lease)
		if len(leases) == 0 {
			delete(s.connFeedLeases, conn)
		}
	}
	s.feedConnMu.Unlock()
}

func (s *edgeServer) releaseFeedClientsForConn(conn *ipc.Conn) {
	if conn == nil {
		return
	}
	s.feedConnMu.Lock()
	leases := s.connFeedLeases[conn]
	delete(s.connFeedLeases, conn)
	var toRelease []edgeConnFeedLease
	for l := range leases {
		stillHeld := false
		for _, other := range s.connFeedLeases {
			if _, ok := other[l]; ok {
				stillHeld = true
				break
			}
		}
		if !stillHeld {
			toRelease = append(toRelease, l)
		}
	}
	s.feedConnMu.Unlock()
	if len(toRelease) == 0 {
		return
	}
	sup := s.currentFeedSupervisor()
	if sup == nil {
		return
	}
	for _, l := range toRelease {
		sup.ReleaseLease(l.clientID, l.leaseKind, l.ownerID, l.feedID, false)
	}
}

func (s *edgeServer) registerFeedMethods() {
	s.ipcServer.Register(rpcv1.MethodFeedAttach, s.handleFeedAttach)
	s.ipcServer.Register(rpcv1.MethodFeedDetach, s.handleFeedDetach)
	s.ipcServer.Register(rpcv1.MethodFeedConsume, s.handleFeedConsume)
	s.ipcServer.Register(rpcv1.MethodFeedList, s.handleFeedList)
	s.ipcServer.Register(rpcv1.MethodFeedStatus, s.handleFeedStatus)
	s.ipcServer.Register(rpcv1.MethodFeedRead, s.handleFeedRead)
	s.ipcServer.Register(rpcv1.MethodFeedStart, s.handleFeedStart)
	s.ipcServer.Register(rpcv1.MethodFeedStop, s.handleFeedStop)
	s.ipcServer.Register(rpcv1.MethodFeedRestart, s.handleFeedRestart)
	s.ipcServer.Register(rpcv1.MethodFeedLeaseAcquire, s.handleFeedLeaseAcquire)
	s.ipcServer.Register(rpcv1.MethodFeedLeaseRelease, s.handleFeedLeaseRelease)
	s.ipcServer.Register(rpcv1.MethodFeedSubscribe, s.handleFeedSubscribe)
	s.ipcServer.Register(rpcv1.MethodFeedUnsubscribe, s.handleFeedUnsubscribe)

	s.ipcServer.Register(rpcv1.MethodEdgeFeedRegister, s.handleEdgeFeedRegister)
	s.ipcServer.Register(rpcv1.MethodEdgeFeedUnregister, s.handleEdgeFeedUnregister)
	s.ipcServer.Register(rpcv1.MethodEdgeFeedRemoveBoard, s.handleEdgeFeedRemoveBoard)
	s.ipcServer.Register(rpcv1.MethodEdgeFeedReleaseSession, s.handleEdgeFeedReleaseSession)
	s.ipcServer.Register(rpcv1.MethodEdgeFeedSyncBoards, s.handleEdgeFeedSyncBoards)
}

func mapEdgeFeedError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	switch {
	case errors.Is(err, feeds.ErrFeedNotFound),
		errors.Is(err, home.ErrCanvasNotFound),
		errors.Is(err, home.ErrBoardNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, feeds.ErrFeedAccessDenied),
		errors.Is(err, home.ErrCrossSessionDeny):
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
		return err
	}
}

type edgeBotHomeInfo struct {
	botID  string
	folder string
	cfg    home.BotConfig
}

func (s *edgeServer) listReadOnlyBotHomes() map[string]edgeBotHomeInfo {
	out := make(map[string]edgeBotHomeInfo)
	if strings.TrimSpace(s.cfg.DataDir) == "" {
		return out
	}
	botsRoot := filepath.Join(s.cfg.DataDir, "bots")
	entries, err := os.ReadDir(botsRoot)
	if err != nil {
		return out
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		folder := filepath.Join(botsRoot, ent.Name())
		raw, rerr := os.ReadFile(filepath.Join(folder, "bot.json"))
		if rerr != nil {
			continue
		}
		var cfg home.BotConfig
		if json.Unmarshal(raw, &cfg) != nil {
			continue
		}
		bid := strings.TrimSpace(cfg.ID)
		if bid == "" {
			bid = ent.Name()
		}
		out[bid] = edgeBotHomeInfo{botID: bid, folder: folder, cfg: cfg}
	}
	return out
}

func (s *edgeServer) resolveReadOnlyBotHome(botID, folderOverride string) (edgeBotHomeInfo, error) {
	if cleanFolder := strings.TrimSpace(folderOverride); cleanFolder != "" {
		info := edgeBotHomeInfo{botID: strings.TrimSpace(botID), folder: cleanFolder}
		if raw, err := os.ReadFile(filepath.Join(cleanFolder, "bot.json")); err == nil {
			_ = json.Unmarshal(raw, &info.cfg)
			if info.botID == "" {
				info.botID = strings.TrimSpace(info.cfg.ID)
			}
		}
		return info, nil
	}
	all := s.listReadOnlyBotHomes()
	bid := strings.TrimSpace(botID)
	if bid != "" {
		if info, ok := all[bid]; ok {
			return info, nil
		}
		for _, info := range all {
			if strings.EqualFold(info.cfg.Slug, bid) {
				return info, nil
			}
		}
		return edgeBotHomeInfo{}, &rpcv1.Error{
			Code:    rpcv1.CodeNotFound,
			Message: fmt.Sprintf("bot home %q not found", bid),
		}
	}
	if len(all) == 1 {
		for _, info := range all {
			return info, nil
		}
	}
	return edgeBotHomeInfo{}, invalidEdgeParamsErr(errors.New("bot_id or bot_folder is required"))
}

func (s *edgeServer) hydrateBotCanvasFeeds(sup *feeds.Supervisor, botID, botHome string) {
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

func (s *edgeServer) resolveFeedIDForCaller(sup *feeds.Supervisor, rawID, sessionID string) string {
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

func (s *edgeServer) resolveTargetWithHydration(sup *feeds.Supervisor, rawID, botID, sessionID string) string {
	resolved := s.resolveFeedIDForCaller(sup, rawID, sessionID)
	if _, _, ok := sup.Lookup(resolved); ok {
		return resolved
	}
	if kind, _, _, scoped := home.ParseScopedKey(resolved); scoped && kind == "b" {
		s.hydrateBoardsLocked(sup)
		return resolved
	}
	for bid, info := range s.listReadOnlyBotHomes() {
		if strings.TrimSpace(botID) != "" && bid != strings.TrimSpace(botID) {
			continue
		}
		s.hydrateBotCanvasFeeds(sup, bid, info.folder)
	}
	resolved = s.resolveFeedIDForCaller(sup, rawID, sessionID)
	if _, _, ok := sup.Lookup(resolved); ok {
		return resolved
	}
	for bid, info := range s.listReadOnlyBotHomes() {
		s.hydrateBotCanvasFeeds(sup, bid, info.folder)
	}
	return s.resolveFeedIDForCaller(sup, rawID, sessionID)
}

func (s *edgeServer) handleFeedAttach(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ID         string            `json:"id"`
		Slug       string            `json:"slug,omitempty"`
		CanvasID   string            `json:"canvas_id"`
		BotID      string            `json:"bot_id,omitempty"`
		BotFolder  string            `json:"bot_folder,omitempty"`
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
		return nil, invalidEdgeParamsErr(err)
	}
	canvasID := strings.TrimSpace(params.CanvasID)
	if canvasID == "" {
		return nil, invalidEdgeParamsErr(errors.New("canvas_id is required"))
	}
	sessID := strings.TrimSpace(params.SessionID)
	botInfo, err := s.resolveReadOnlyBotHome(params.BotID, params.BotFolder)
	if err != nil {
		return nil, err
	}
	slug := firstNonEmptyEdgeStr(params.Slug, params.ID)
	if slug == "" {
		return nil, invalidEdgeParamsErr(errors.New("id or slug is required"))
	}
	_, _, parsedSlug, _ := home.ParseScopedKey(slug)
	feedID := parsedSlug
	if sessID != "" {
		feedID = home.ScopedSessionKey(sessID, parsedSlug)
	}
	envID := firstNonEmptyEdgeStr(params.EnvID, botInfo.cfg.EnvID)
	wd := firstNonEmptyEdgeStr(
		params.WorkingDir,
		bots.EffectiveBotWorkingDir(envID, botInfo.cfg.WorkingDir, botInfo.botID, botInfo.folder),
	)
	scriptDir := strings.TrimSpace(params.ScriptDir)
	if scriptDir == "" && sessID != "" {
		scriptDir = bots.SessionScratchDir(envID, wd, sessID)
	}
	rtEnv := firstNonEmptyEdgeStr(params.RuntimeEnv, botInfo.cfg.RuntimeEnv)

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
		return nil, mapEdgeFeedError(err)
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	canvasRec, err := home.UpsertCanvasFeed(botInfo.folder, sessID, canvasID, normSpec)
	if err != nil {
		return nil, mapEdgeFeedError(err)
	}
	if _, err := sup.Register(botInfo.botID, feeds.ScopeCanvas, canvasRec.ID, normSpec); err != nil {
		return nil, mapEdgeFeedError(err)
	}
	var st feeds.StatusRecord
	if params.Start == nil || *params.Start {
		st, err = sup.AcquireLease(ctx, "session", feeds.LeaseOwner, firstNonEmptyEdgeStr(sessID, canvasRec.ID), normSpec.ID)
		if err != nil {
			return nil, mapEdgeFeedError(err)
		}
	} else {
		st, _ = sup.Status(normSpec.ID)
	}
	return map[string]any{"feed": normSpec, "status": st, "canvas_id": canvasRec.ID}, nil
}

func (s *edgeServer) handleFeedConsume(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		CanvasID  string `json:"canvas_id"`
		FromFeed  string `json:"from_feed"`
		BotID     string `json:"bot_id,omitempty"`
		BotFolder string `json:"bot_folder,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	canvasID := strings.TrimSpace(params.CanvasID)
	fromFeed := strings.TrimSpace(params.FromFeed)
	if canvasID == "" || fromFeed == "" {
		return nil, invalidEdgeParamsErr(errors.New("canvas_id and from_feed are required"))
	}
	sessID := strings.TrimSpace(params.SessionID)
	botInfo, err := s.resolveReadOnlyBotHome(params.BotID, params.BotFolder)
	if err != nil {
		return nil, err
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := s.resolveTargetWithHydration(sup, fromFeed, botInfo.botID, sessID)
	srcSpec, _, ok := sup.Lookup(target)
	if !ok {
		return nil, mapEdgeFeedError(fmt.Errorf("%w: %s", feeds.ErrFeedNotFound, fromFeed))
	}
	canvasRec, err := home.AddCanvasConsumedFeed(botInfo.folder, sessID, canvasID, srcSpec.ID)
	if err != nil {
		return nil, mapEdgeFeedError(err)
	}
	st, err := sup.AcquireLease(ctx, "session", feeds.LeaseConsumer, firstNonEmptyEdgeStr(sessID, canvasRec.ID), srcSpec.ID)
	if err != nil {
		return nil, mapEdgeFeedError(err)
	}
	return map[string]any{
		"canvas_id": canvasRec.ID,
		"feed_id":   srcSpec.ID,
		"read_only": true,
		"status":    st,
	}, nil
}

func (s *edgeServer) handleFeedDetach(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		CanvasID  string `json:"canvas_id"`
		FeedID    string `json:"feed_id"`
		BotID     string `json:"bot_id,omitempty"`
		BotFolder string `json:"bot_folder,omitempty"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	if strings.TrimSpace(params.CanvasID) == "" || strings.TrimSpace(params.FeedID) == "" {
		return nil, invalidEdgeParamsErr(errors.New("canvas_id and feed_id are required"))
	}
	sessID := strings.TrimSpace(params.SessionID)
	botInfo, err := s.resolveReadOnlyBotHome(params.BotID, params.BotFolder)
	if err != nil {
		return nil, err
	}
	prevCanvas, _, gerr := home.GetCanvasForSession(botInfo.folder, sessID, params.CanvasID)
	if gerr != nil {
		return nil, mapEdgeFeedError(gerr)
	}
	resolvedFeed := s.resolveFeedIDForCaller(s.currentFeedSupervisor(), params.FeedID, sessID)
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
	removeKey := firstNonEmptyEdgeStr(ownedID, consumedID, resolvedFeed)
	canvasRec, removed, err := home.RemoveCanvasFeed(botInfo.folder, sessID, params.CanvasID, removeKey)
	if err != nil {
		return nil, mapEdgeFeedError(err)
	}
	if removed {
		if sup := s.currentFeedSupervisor(); sup != nil {
			if ownedID != "" {
				if kind, _, _, _ := home.ParseScopedKey(ownedID); kind != "b" {
					if uerr := sup.Unregister(ownedID, sessID); uerr != nil && !errors.Is(uerr, feeds.ErrFeedAccessDenied) {
						return nil, mapEdgeFeedError(uerr)
					}
					s.resetFeedEventState(ownedID)
				}
			}
			if consumedID != "" {
				sup.ReleaseLease("session", feeds.LeaseConsumer, firstNonEmptyEdgeStr(sessID, canvasRec.ID), consumedID, true)
			}
		}
	}
	return map[string]any{"ok": removed, "feed_id": removeKey, "canvas_id": canvasRec.ID}, nil
}

type edgeFeedTargetParams struct {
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

func decodeEdgeFeedTarget(raw json.RawMessage) (edgeFeedTargetParams, string, error) {
	var params edgeFeedTargetParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, "", invalidEdgeParamsErr(err)
	}
	rawTarget := firstNonEmptyEdgeStr(params.ID, params.FeedID)
	if rawTarget == "" {
		return params, "", invalidEdgeParamsErr(errors.New("feed id is required"))
	}
	return params, rawTarget, nil
}

func (s *edgeServer) handleFeedList(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID            string `json:"bot_id,omitempty"`
		SessionID        string `json:"session_id,omitempty"`
		IncludeBotShared bool   `json:"include_bot_shared,omitempty"`
	}
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(params.BotID) != "" {
		if info, rerr := s.resolveReadOnlyBotHome(params.BotID, ""); rerr == nil && info.folder != "" {
			s.hydrateBotCanvasFeeds(sup, info.botID, info.folder)
		}
	}
	list := sup.List(params.BotID, params.SessionID, params.IncludeBotShared)
	if list == nil {
		list = []feeds.StatusRecord{}
	}
	return map[string]any{"feeds": list}, nil
}

func (s *edgeServer) handleFeedStatus(_ context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := decodeEdgeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := s.resolveTargetWithHydration(sup, rawTarget, params.BotID, params.SessionID)
	st, err := sup.Status(target)
	if err != nil {
		return nil, mapEdgeFeedError(err)
	}
	return st, nil
}

func (s *edgeServer) handleFeedRead(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := decodeEdgeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := s.resolveTargetWithHydration(sup, rawTarget, params.BotID, params.SessionID)
	var snap feeds.Snapshot
	if params.Refresh {
		snap, err = sup.Refresh(ctx, target, params.Metrics)
	} else {
		snap, err = sup.Read(ctx, target, params.Metrics)
	}
	if err != nil {
		return nil, mapEdgeFeedError(err)
	}
	return snap, nil
}

func (s *edgeServer) acquireTrackedFeedLease(
	ctx context.Context,
	sup *feeds.Supervisor,
	clientID, leaseKind, ownerID, feedID string,
	bindConn bool,
) (feeds.StatusRecord, error) {
	st, err := sup.AcquireLease(ctx, clientID, leaseKind, ownerID, feedID)
	if err != nil {
		return feeds.StatusRecord{}, mapEdgeFeedError(err)
	}
	if bindConn {
		s.trackFeedConnLease(ctx, normalizeEdgeConnFeedLease(clientID, leaseKind, ownerID, feedID))
	}
	return st, nil
}

func (s *edgeServer) assertSessionCanOwnFeed(sup *feeds.Supervisor, target, sessionID string) error {
	sess := strings.TrimSpace(sessionID)
	if sess == "" {
		return nil
	}
	spec, _, ok := sup.Lookup(target)
	if ok && spec.OwnerSessionID != "" && spec.OwnerSessionID != sess {
		return mapEdgeFeedError(fmt.Errorf("%w: feed %q is owned by %q", feeds.ErrFeedAccessDenied, target, spec.OwnerSessionID))
	}
	return nil
}

func (s *edgeServer) handleFeedStart(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := decodeEdgeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := s.resolveTargetWithHydration(sup, rawTarget, params.BotID, params.SessionID)
	if err := s.assertSessionCanOwnFeed(sup, target, params.SessionID); err != nil {
		return nil, err
	}
	explicitClient := strings.TrimSpace(params.ClientID)
	clientID := firstNonEmptyEdgeStr(explicitClient, "manual")
	ownerID := firstNonEmptyEdgeStr(params.OwnerID, params.SessionID, "manual")
	return s.acquireTrackedFeedLease(ctx, sup, clientID, feeds.LeaseOwner, ownerID, target, explicitClient != "")
}

func (s *edgeServer) handleFeedStop(_ context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := decodeEdgeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := s.resolveTargetWithHydration(sup, rawTarget, params.BotID, params.SessionID)
	if err := sup.StopFeed(target, params.SessionID); err != nil {
		return nil, mapEdgeFeedError(err)
	}
	return map[string]any{"ok": true, "id": target}, nil
}

func (s *edgeServer) handleFeedRestart(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := decodeEdgeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := s.resolveTargetWithHydration(sup, rawTarget, params.BotID, params.SessionID)
	if err := s.assertSessionCanOwnFeed(sup, target, params.SessionID); err != nil {
		return nil, err
	}
	if err := sup.StopFeed(target, params.SessionID); err != nil {
		return nil, mapEdgeFeedError(err)
	}
	explicitClient := strings.TrimSpace(params.ClientID)
	clientID := firstNonEmptyEdgeStr(explicitClient, "manual")
	ownerID := firstNonEmptyEdgeStr(params.OwnerID, params.SessionID, "manual")
	return s.acquireTrackedFeedLease(ctx, sup, clientID, feeds.LeaseOwner, ownerID, target, explicitClient != "")
}

func (s *edgeServer) handleFeedLeaseAcquire(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := decodeEdgeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	target := s.resolveTargetWithHydration(sup, rawTarget, params.BotID, params.SessionID)
	clientID := firstNonEmptyEdgeStr(params.ClientID, "desktop")
	leaseKind := firstNonEmptyEdgeStr(params.LeaseKind, feeds.LeaseOwner)
	ownerID := firstNonEmptyEdgeStr(params.OwnerID, "desktop")
	return s.acquireTrackedFeedLease(ctx, sup, clientID, leaseKind, ownerID, target, true)
}

func (s *edgeServer) handleFeedLeaseRelease(ctx context.Context, raw json.RawMessage) (any, error) {
	params, rawTarget, err := decodeEdgeFeedTarget(raw)
	if err != nil {
		return nil, err
	}
	clientID := firstNonEmptyEdgeStr(params.ClientID, "desktop")
	leaseKind := firstNonEmptyEdgeStr(params.LeaseKind, feeds.LeaseOwner)
	ownerID := firstNonEmptyEdgeStr(params.OwnerID, "desktop")
	target := rawTarget
	resp := map[string]any{"ok": true}
	if sup := s.currentFeedSupervisor(); sup != nil {
		target = s.resolveFeedIDForCaller(sup, rawTarget, params.SessionID)
		sup.ReleaseLease(clientID, leaseKind, ownerID, target, params.Immediate)
		if st, serr := sup.Status(target); serr == nil {
			resp["state"] = st.State
		}
	}
	s.untrackFeedConnLease(ctx, normalizeEdgeConnFeedLease(clientID, leaseKind, ownerID, target))
	return resp, nil
}

var edgeFeedTopicPayload = json.RawMessage(`{"topics":["feed"]}`)

func (s *edgeServer) handleFeedSubscribe(ctx context.Context, _ json.RawMessage) (any, error) {
	if _, err := s.requireFeedSupervisor(); err != nil {
		return nil, err
	}
	return s.handleEventSubscribe(ctx, edgeFeedTopicPayload)
}

func (s *edgeServer) handleFeedUnsubscribe(ctx context.Context, _ json.RawMessage) (any, error) {
	return s.handleEventUnsubscribe(ctx, edgeFeedTopicPayload)
}

func (s *edgeServer) handleEdgeFeedRegister(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BotID     string        `json:"bot_id,omitempty"`
		Scope     string        `json:"scope"`
		SurfaceID string        `json:"surface_id,omitempty"`
		Spec      home.FeedSpec `json:"spec"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	scope := strings.TrimSpace(params.Scope)
	if scope == "" {
		scope = feeds.ScopeBoard
	}
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	norm, err := sup.Register(params.BotID, scope, params.SurfaceID, params.Spec)
	if err != nil {
		return nil, mapEdgeFeedError(err)
	}
	return map[string]any{"ok": true, "feed": norm}, nil
}

func (s *edgeServer) handleEdgeFeedUnregister(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		FeedID    string `json:"feed_id"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	if sup := s.currentFeedSupervisor(); sup != nil {
		if err := sup.Unregister(params.FeedID, params.SessionID); err != nil {
			return nil, mapEdgeFeedError(err)
		}
		s.resetFeedEventState(params.FeedID)
	}
	return map[string]any{"ok": true}, nil
}

func (s *edgeServer) handleEdgeFeedRemoveBoard(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		BoardID string `json:"board_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	if sup := s.currentFeedSupervisor(); sup != nil {
		sup.RemoveBoard(params.BoardID)
	}
	return map[string]any{"ok": true}, nil
}

func (s *edgeServer) handleEdgeFeedReleaseSession(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	if sup := s.currentFeedSupervisor(); sup != nil {
		sup.ReleaseSession(params.SessionID)
	}
	return map[string]any{"ok": true}, nil
}

func (s *edgeServer) handleEdgeFeedSyncBoards(_ context.Context, _ json.RawMessage) (any, error) {
	sup, err := s.requireFeedSupervisor()
	if err != nil {
		return nil, err
	}
	s.hydrateBoardsLocked(sup)
	return map[string]any{"ok": true, "feeds": sup.List("", "", true)}, nil
}

func (s *edgeServer) registerStatelessProjectMethods() {
	s.ipcServer.Register(rpcv1.MethodEnvList, s.handleStatelessEnvList)
	s.ipcServer.Register(rpcv1.MethodEnvBrowseDir, s.handleStatelessEnvBrowseDir)
	s.ipcServer.Register(rpcv1.MethodEnvFileOp, s.handleStatelessEnvFileOp)
	s.ipcServer.Register(rpcv1.MethodProjectInspect, s.handleStatelessProjectInspect)
	s.ipcServer.Register(rpcv1.MethodWorkspaceBranches, s.handleStatelessWorkspaceBranches)
}

func (s *edgeServer) handleStatelessEnvList(ctx context.Context, _ json.RawMessage) (any, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	envs := []rpcv1.Environment{{
		ID:             "local",
		Kind:           "local",
		Label:          localEnvLabel(),
		AutoDiscovered: true,
		CreatedAt:      now,
		UpdatedAt:      now,
	}}
	if runtime.GOOS == "windows" {
		if wslEnvs, err := edgeListWSLEnvironments(ctx, now); err == nil {
			envs = append(envs, wslEnvs...)
		}
	}
	candidates := parseSSHConfigCandidates("")
	return rpcv1.EnvListResult{
		Environments:        envs,
		SSHConfigCandidates: candidates,
	}, nil
}

func (s *edgeServer) handleStatelessEnvBrowseDir(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.EnvBrowseDirParams
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		envID = "local"
	}
	if envID != "local" {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: fmt.Sprintf("stateless edge browse only supports local env, got %q", envID),
		}
	}
	return statelessBrowseLocalDir(envID, params.Path)
}

func statelessBrowseLocalDir(envID, rawPath string) (rpcv1.EnvBrowseDirResult, error) {
	target := strings.TrimSpace(rawPath)
	if target == "" || target == "~" {
		homeDir, err := os.UserHomeDir()
		if err != nil || homeDir == "" {
			homeDir = "."
		}
		target = homeDir
	} else if strings.HasPrefix(target, "~/") || strings.HasPrefix(target, `~\`) {
		if homeDir, err := os.UserHomeDir(); err == nil && homeDir != "" {
			target = filepath.Join(homeDir, target[2:])
		}
	}
	if wspath.IsWSLUNC(target) {
		return rpcv1.EnvBrowseDirResult{}, invalidEdgeParamsErr(errors.New("WSL UNC path requires a WSL environment"))
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return rpcv1.EnvBrowseDirResult{}, invalidEdgeParamsErr(err)
	}
	dirEntries, err := os.ReadDir(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rpcv1.EnvBrowseDirResult{}, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
		}
		return rpcv1.EnvBrowseDirResult{}, err
	}
	entries := make([]rpcv1.DirEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		isDir := de.IsDir()
		if !isDir && de.Type()&os.ModeSymlink != 0 {
			if st, statErr := os.Stat(filepath.Join(abs, name)); statErr == nil {
				isDir = st.IsDir()
			}
		}
		entries = append(entries, rpcv1.DirEntry{
			Name:  name,
			Path:  filepath.Join(abs, name),
			IsDir: isDir,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		li, lj := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if li != lj {
			return li < lj
		}
		return entries[i].Name < entries[j].Name
	})
	parent := filepath.Dir(abs)
	if parent == abs {
		parent = ""
	}
	return rpcv1.EnvBrowseDirResult{
		EnvID:   envID,
		Path:    abs,
		Parent:  parent,
		Entries: entries,
	}, nil
}

func (s *edgeServer) handleStatelessEnvFileOp(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.EnvFileOpParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		envID = "local"
	}
	if envID != "local" {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: fmt.Sprintf("stateless edge fileOp only supports local env, got %q", envID),
		}
	}
	normRoot, err := cleanLocalPathArg(params.RootPath)
	if err != nil {
		return nil, invalidEdgeParamsErr(fmt.Errorf("invalid root_path: %w", err))
	}
	normPath, err := cleanLocalPathArg(params.Path)
	if err != nil {
		return nil, invalidEdgeParamsErr(fmt.Errorf("invalid path: %w", err))
	}
	if !isStrictLocalChild(normRoot, normPath) {
		return nil, invalidEdgeParamsErr(fmt.Errorf("path %q must be strictly inside root %q", normPath, normRoot))
	}
	op := strings.ToLower(strings.TrimSpace(params.Op))
	var normNew string
	if op == "rename" {
		normNew, err = cleanLocalPathArg(params.NewPath)
		if err != nil {
			return nil, invalidEdgeParamsErr(fmt.Errorf("invalid new_path: %w", err))
		}
		if !isStrictLocalChild(normRoot, normNew) {
			return nil, invalidEdgeParamsErr(fmt.Errorf("new_path %q must be strictly inside root %q", normNew, normRoot))
		}
		if normPath == normNew {
			return rpcv1.EnvFileOpResult{EnvID: envID, Path: normNew}, nil
		}
	}
	if err := applyStatelessLocalFileOp(op, normPath, normNew, params.Recursive); err != nil {
		return nil, err
	}
	outPath := normPath
	if op == "rename" {
		outPath = normNew
	}
	return rpcv1.EnvFileOpResult{EnvID: envID, Path: outPath}, nil
}

func applyStatelessLocalFileOp(op, targetPath, newPath string, recursive bool) error {
	switch op {
	case "create_file":
		f, err := os.OpenFile(targetPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
			}
			return err
		}
		return f.Close()
	case "create_dir":
		if err := os.Mkdir(targetPath, 0o755); err != nil {
			if errors.Is(err, os.ErrExist) {
				return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
			}
			return err
		}
		return nil
	case "rename":
		oldInfo, err := os.Lstat(targetPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
			}
			return err
		}
		if newInfo, statErr := os.Lstat(newPath); statErr == nil {
			if !(os.SameFile(oldInfo, newInfo) && strings.EqualFold(filepath.Clean(targetPath), filepath.Clean(newPath))) {
				return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: fmt.Sprintf("%q already exists", newPath)}
			}
		}
		return os.Rename(targetPath, newPath)
	case "delete":
		if _, err := os.Lstat(targetPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
			}
			return err
		}
		if recursive {
			return os.RemoveAll(targetPath)
		}
		return os.Remove(targetPath)
	default:
		return invalidEdgeParamsErr(fmt.Errorf("unsupported file op %q", op))
	}
}

func (s *edgeServer) handleStatelessProjectInspect(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.ProjectInspectParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		envID = "local"
	}
	if envID != "local" {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: fmt.Sprintf("stateless edge inspect only supports local env, got %q", envID),
		}
	}
	normPath, err := cleanLocalPathArg(params.Path)
	if err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	info, err := os.Stat(normPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("directory %q does not exist", normPath)}
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, invalidEdgeParamsErr(fmt.Errorf("%q is not a directory", normPath))
	}
	var (
		insp    wsgit.RepoInspection
		inspErr error
		wts     []wsgit.WorktreeInfo
		wtErr   error
		wg      sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		insp, inspErr = s.localGit.InspectRepo(ctx, normPath)
	}()
	go func() {
		defer wg.Done()
		wts, wtErr = s.localGit.ListWorktrees(ctx, normPath)
	}()
	wg.Wait()
	if inspErr != nil {
		return nil, inspErr
	}
	out := rpcv1.ProjectInspectResult{
		EnvID:         envID,
		ResolvedPath:  normPath,
		IsGit:         insp.IsGit,
		RepoRoot:      insp.Root,
		Branch:        insp.Branch,
		SuggestedName: baseNameEdge(normPath),
	}
	if insp.IsGit && insp.Root != "" {
		out.SuggestedName = baseNameEdge(insp.Root)
		if wtErr == nil {
			for _, wt := range wts {
				if wt.Bare {
					continue
				}
				out.Worktrees = append(out.Worktrees, rpcv1.WorktreePreview{
					Path:     wt.Path,
					Branch:   wt.Branch,
					IsMain:   wt.IsMain,
					Detached: wt.Detached,
				})
			}
		}
	}
	return out, nil
}

func (s *edgeServer) handleStatelessWorkspaceBranches(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ProjectID string `json:"project_id,omitempty"`
		EnvID     string `json:"env_id,omitempty"`
		RootPath  string `json:"root_path,omitempty"`
		Path      string `json:"path,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		envID = "local"
	}
	rootRaw := firstNonEmptyEdgeStr(params.RootPath, params.Path)
	if rootRaw == "" {
		return nil, invalidEdgeParamsErr(errors.New("root_path or path is required in stateless edge mode"))
	}
	rootPath, err := cleanLocalPathArg(rootRaw)
	if err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	out := rpcv1.WorkspaceBranchesResult{
		ProjectID: strings.TrimSpace(params.ProjectID),
		EnvID:     envID,
		RootPath:  rootPath,
	}
	var (
		insp    wsgit.RepoInspection
		inspErr error
		br      wsgit.BranchList
		brErr   error
		wg      sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		insp, inspErr = s.localGit.InspectRepo(ctx, rootPath)
	}()
	go func() {
		defer wg.Done()
		br, brErr = s.localGit.ListBranches(ctx, rootPath)
	}()
	wg.Wait()
	if inspErr != nil {
		return nil, inspErr
	}
	if !insp.IsGit {
		return out, nil
	}
	if insp.Root != "" {
		out.RootPath = insp.Root
	}
	if brErr != nil {
		return nil, brErr
	}
	out.Current = br.Current
	out.DefaultBranch = br.DefaultBranch
	out.Branches = br.Branches
	return out, nil
}

func cleanLocalPathArg(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", errors.New("path is required")
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("path %q must not start with '-'", trimmed)
	}
	if wspath.IsWSLUNC(trimmed) {
		return "", errors.New("WSL UNC path requires a WSL environment")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func isStrictLocalChild(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "" || rel == "." {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	return clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

func baseNameEdge(p string) string {
	slash := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"), "/")
	if slash == "" {
		return strings.TrimSpace(p)
	}
	base := path.Base(slash)
	if base == "." || base == "/" {
		return slash
	}
	return base
}

func localEnvLabel() string {
	switch runtime.GOOS {
	case "windows":
		return "Local Windows"
	case "darwin":
		return "Local macOS"
	default:
		return "Local Linux"
	}
}

func edgeRunWSLList(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "wsl.exe", "--list", "--verbose")
	procutil.HideWindow(cmd)
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

func edgeIsWSLDistroRunning(ctx context.Context, distro string) bool {
	if runtime.GOOS != "windows" || strings.TrimSpace(distro) == "" {
		return false
	}
	raw, err := edgeRunWSLList(ctx)
	if err != nil {
		return false
	}
	for _, row := range parseEdgeWSLList(raw) {
		if strings.EqualFold(row.name, distro) {
			return strings.EqualFold(row.state, "running")
		}
	}
	return false
}

func edgeListWSLEnvironments(ctx context.Context, now string) ([]rpcv1.Environment, error) {
	raw, err := edgeRunWSLList(ctx)
	if err != nil {
		return nil, err
	}
	var out []rpcv1.Environment
	for _, row := range parseEdgeWSLList(raw) {
		lower := strings.ToLower(row.name)
		if row.version != "2" || lower == "docker-desktop" || strings.HasPrefix(lower, "docker-desktop-") {
			continue
		}
		out = append(out, rpcv1.Environment{
			ID:             "wsl:" + row.name,
			Kind:           "wsl",
			Label:          row.name,
			WSLDistro:      row.name,
			WSLState:       strings.ToLower(row.state),
			WSLDefault:     row.isDefault,
			AutoDiscovered: true,
			CreatedAt:      now,
			UpdatedAt:      now,
		})
	}
	return out, nil
}

type edgeWSLRow struct {
	name      string
	state     string
	version   string
	isDefault bool
}

func parseEdgeWSLList(raw []byte) []edgeWSLRow {
	text := strings.ReplaceAll(decodeEdgeCmdOutput(raw), "\r\n", "\n")
	var out []edgeWSLRow
	headerSkipped := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !headerSkipped {
			headerSkipped = true
			fields := strings.Fields(trimmed)
			if len(fields) >= 3 && !isEdgeDigits(fields[len(fields)-1]) {
				continue
			}
		}
		isDef := false
		if strings.HasPrefix(trimmed, "*") {
			isDef = true
			trimmed = strings.TrimSpace(trimmed[1:])
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 3 {
			continue
		}
		ver := fields[len(fields)-1]
		if !isEdgeDigits(ver) {
			continue
		}
		st := fields[len(fields)-2]
		idxVer := strings.LastIndex(trimmed, ver)
		beforeVer := strings.TrimRight(trimmed[:idxVer], " \t")
		idxState := strings.LastIndex(beforeVer, st)
		if idxState <= 0 {
			continue
		}
		name := strings.TrimSpace(beforeVer[:idxState])
		if name == "" {
			continue
		}
		out = append(out, edgeWSLRow{name: name, state: st, version: ver, isDefault: isDef})
	}
	return out
}

func decodeEdgeCmdOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeEdgeUTF16LE(raw[2:])
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return string(raw[3:])
	}
	if len(raw) >= 2 && len(raw)%2 == 0 {
		n := min(len(raw), 64)
		oddZero, evenZero := 0, 0
		for i := 0; i < n; i += 2 {
			if raw[i] == 0 {
				evenZero++
			}
			if raw[i+1] == 0 {
				oddZero++
			}
		}
		if oddZero > (n/2)/2 && evenZero == 0 {
			return decodeEdgeUTF16LE(raw)
		}
	}
	return string(raw)
}

func decodeEdgeUTF16LE(raw []byte) string {
	u16 := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		v := binary.LittleEndian.Uint16(raw[i : i+2])
		if v != 0 {
			u16 = append(u16, v)
		}
	}
	return string(utf16.Decode(u16))
}

func isEdgeDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseSSHConfigCandidates(configPath string) []rpcv1.SSHConfigCandidate {
	resolved := strings.TrimSpace(configPath)
	if resolved == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil || homeDir == "" {
			return nil
		}
		resolved = filepath.Join(homeDir, ".ssh", "config")
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	type draft struct {
		alias string
		cfg   rpcv1.SSHConfig
	}
	var drafts []*draft
	byAlias := make(map[string]*draft)
	var active []*draft
	sc := bufio.NewScanner(io.LimitReader(f, 1<<20))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		sep := strings.IndexAny(line, " \t=")
		if sep <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:sep]))
		val := strings.TrimSpace(strings.TrimLeft(line[sep:], " \t="))
		switch key {
		case "host":
			active = nil
			for _, pat := range strings.Fields(val) {
				if pat == "" || strings.HasPrefix(pat, "!") || strings.ContainsAny(pat, "*?") {
					continue
				}
				low := strings.ToLower(pat)
				d, ok := byAlias[low]
				if !ok {
					d = &draft{alias: pat, cfg: rpcv1.SSHConfig{Host: pat}}
					byAlias[low] = d
					drafts = append(drafts, d)
				}
				active = append(active, d)
			}
		case "match":
			active = nil
		case "hostname":
			for _, d := range active {
				if d.cfg.Host == d.alias && val != "" {
					d.cfg.Host = strings.Trim(val, `"`)
				}
			}
		case "user":
			for _, d := range active {
				if d.cfg.User == "" && val != "" {
					d.cfg.User = strings.Trim(val, `"`)
				}
			}
		case "port":
			if p, perr := strconv.Atoi(strings.Trim(val, `"`)); perr == nil && p >= 1 && p <= 65535 {
				for _, d := range active {
					if d.cfg.Port == 0 {
						d.cfg.Port = p
					}
				}
			}
		}
	}
	out := make([]rpcv1.SSHConfigCandidate, 0, len(drafts))
	for _, d := range drafts {
		out = append(out, rpcv1.SSHConfigCandidate{Alias: d.alias, Config: d.cfg})
	}
	return out
}

func invalidEdgeParamsErr(err error) error {
	return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
}

func decodeOptionalEdgeParams(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return invalidEdgeParamsErr(err)
	}
	return nil
}

func firstNonEmptyEdgeStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
