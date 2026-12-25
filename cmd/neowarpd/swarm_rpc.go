package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type swarmWatchEntry struct {
	watcher *swarm.Watcher
	cancel  context.CancelFunc
	conns   map[*ipc.Conn]struct{}
}

type daemonWSLChecker struct {
	probe *projects.WSLProbe
}

func (c daemonWSLChecker) IsDistroRunning(ctx context.Context, distro string) (bool, error) {
	if c.probe == nil {
		return false, nil
	}
	state, err := c.probe.DistroState(ctx, distro)
	return err == nil && state == projects.DistroRunning, err
}

func (d *Daemon) resolveSwarmOptionsForSession(ctx context.Context, sessionID string) (swarm.ResolveOptions, bool, error) {
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return swarm.ResolveOptions{}, false, mapChatError(err)
	}
	snap, err := svc.GetSession(ctx, sessionID)
	if err != nil {
		return swarm.ResolveOptions{}, false, mapChatError(err)
	}
	sess := snap.Session
	prov := strings.ToLower(strings.TrimSpace(sess.ProviderKind))
	if prov != "antigravity" && prov != "agy" {
		return swarm.ResolveOptions{}, false, nil
	}
	pid := strings.TrimSpace(sess.ProviderSessionID)
	if pid == "" {
		return swarm.ResolveOptions{}, false, nil
	}
	opts := swarm.ResolveOptions{
		ProviderSessionID: pid,
		AccountHome:       strings.TrimSpace(sess.AccountHome),
	}
	if h, herr := os.UserHomeDir(); herr == nil {
		opts.UserHome = h
	}
	if distro, isWSL := bots.ParseWSLDistro(sess.EnvID); isWSL {
		opts.WSLDistro = distro
		opts.WSLChecker = daemonWSLChecker{probe: projects.NewWSLProbe("", nil)}
		if dir := strings.TrimSpace(sess.WorkspaceDir); strings.HasPrefix(dir, "/home/") {
			parts := strings.Split(strings.TrimPrefix(dir, "/"), "/")
			if len(parts) >= 2 {
				opts.WSLHome = "/" + parts[0] + "/" + parts[1]
			}
		}
	}
	return opts, true, nil
}

func (d *Daemon) handleChatSwarmGet(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	opts, isAgy, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !isAgy {
		return swarm.Snapshot{HasSwarm: false}, nil
	}
	_, appRoot, ok, rerr := swarm.ResolveSwarmDir(ctx, opts)
	if rerr != nil || !ok {
		return swarm.Snapshot{HasSwarm: false}, nil
	}
	snap, serr := swarm.ReadSnapshot(appRoot, opts.ProviderSessionID, 1)
	if serr != nil {
		return swarm.Snapshot{HasSwarm: false}, nil
	}
	return snap, nil
}

func (d *Daemon) handleChatSwarmWatch(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	conn, _ := ipc.ConnFromContext(ctx)
	opts, isAgy, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !isAgy {
		return swarm.Snapshot{HasSwarm: false}, nil
	}

	d.svcMu.Lock()
	draining := d.svcDraining || d.draining.Load()
	d.svcMu.Unlock()
	if draining {
		return swarm.Snapshot{HasSwarm: false}, nil
	}

	d.swarmMu.Lock()
	if d.swarmWatchers == nil {
		d.swarmWatchers = make(map[string]*swarmWatchEntry)
	}
	if d.connSwarmWatches == nil {
		d.connSwarmWatches = make(map[*ipc.Conn]map[string]struct{})
	}
	entry := d.swarmWatchers[sessionID]
	if entry == nil {
		wctx, wcancel := context.WithCancel(context.Background())
		w := swarm.NewWatcher(swarm.WatcherConfig{
			Resolve: opts,
			OnSnapshot: func(snap swarm.Snapshot) {
				d.publishSwarmSnapshot(sessionID, snap)
			},
		})
		entry = &swarmWatchEntry{
			watcher: w,
			cancel:  wcancel,
			conns:   make(map[*ipc.Conn]struct{}),
		}
		d.swarmWatchers[sessionID] = entry
		w.Start(wctx)
	}
	if conn != nil {
		entry.conns[conn] = struct{}{}
		set := d.connSwarmWatches[conn]
		if set == nil {
			set = make(map[string]struct{})
			d.connSwarmWatches[conn] = set
		}
		set[sessionID] = struct{}{}
	}
	watcher := entry.watcher
	d.swarmMu.Unlock()

	watcher.Nudge()
	if cur := watcher.Latest(); cur.HasSwarm {
		return cur, nil
	}
	if _, appRoot, ok, rerr := swarm.ResolveSwarmDir(ctx, opts); rerr == nil && ok {
		if snap, serr := swarm.ReadSnapshot(appRoot, opts.ProviderSessionID, 1); serr == nil && snap.HasSwarm {
			return snap, nil
		}
	}
	return swarm.Snapshot{HasSwarm: false}, nil
}

func (d *Daemon) handleChatSwarmUnwatch(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	conn, _ := ipc.ConnFromContext(ctx)
	var toStop *swarmWatchEntry

	d.swarmMu.Lock()
	if entry := d.swarmWatchers[sessionID]; entry != nil {
		if conn != nil {
			delete(entry.conns, conn)
		}
		if len(entry.conns) == 0 {
			delete(d.swarmWatchers, sessionID)
			toStop = entry
		}
	}
	if conn != nil {
		if set := d.connSwarmWatches[conn]; set != nil {
			delete(set, sessionID)
			if len(set) == 0 {
				delete(d.connSwarmWatches, conn)
			}
		}
	}
	d.swarmMu.Unlock()

	if toStop != nil {
		toStop.cancel()
		toStop.watcher.Stop()
	}
	return map[string]any{"ok": true, "session_id": sessionID}, nil
}

func (d *Daemon) handleChatSwarmWorkerTranscript(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id"`
		WorkerID  string `json:"worker_id"`
		AfterStep int    `json:"after_step"`
		Limit     int    `json:"limit"`
	}
	params.AfterStep = -1
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	sessionID := strings.TrimSpace(params.SessionID)
	workerID := strings.TrimSpace(params.WorkerID)
	if sessionID == "" || workerID == "" {
		return nil, invalidParamsErr(errors.New("session_id and worker_id are required"))
	}
	opts, isAgy, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !isAgy {
		return swarm.WorkerTranscriptPage{WorkerID: workerID}, nil
	}
	_, appRoot, ok, rerr := swarm.ResolveSwarmDir(ctx, opts)
	if rerr != nil || !ok {
		return swarm.WorkerTranscriptPage{WorkerID: workerID}, nil
	}
	snap, serr := swarm.ReadSnapshot(appRoot, opts.ProviderSessionID, 1)
	if serr != nil || !snap.HasSwarm {
		return swarm.WorkerTranscriptPage{WorkerID: workerID}, nil
	}
	var matched *swarm.Member
	for i := range snap.Members {
		m := &snap.Members[i]
		if m.ConversationID == workerID || strings.EqualFold(m.Name, workerID) {
			matched = m
			break
		}
	}
	if matched == nil || matched.ConversationID == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "swarm member not found"}
	}
	page, perr := swarm.ReadWorkerTranscript(appRoot, matched.ConversationID, params.AfterStep, params.Limit)
	if perr != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: perr.Error()}
	}
	page.WorkerName = matched.Name
	page.Status = matched.Group
	page.WorkspaceMode = matched.WorkspaceMode
	page.WorkspacePath = matched.WorkspacePath
	if page.Model == "" {
		page.Model = matched.Model
	}
	return page, nil
}

func (d *Daemon) publishSwarmSnapshot(sessionID string, snap swarm.Snapshot) {
	if d == nil || d.server == nil {
		return
	}
	payload := map[string]any{
		"session_id": sessionID,
		"snapshot":   snap,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = d.server.PublishEvent("swarm", rpcv1.MethodChatSwarmEvent, json.RawMessage(raw))
}

func (d *Daemon) onSwarmToolObserved(sessionID string) {
	if d == nil || d.draining.Load() {
		return
	}
	d.swarmMu.Lock()
	entry := d.swarmWatchers[sessionID]
	d.swarmMu.Unlock()
	if entry != nil {
		entry.watcher.Nudge()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	opts, isAgy, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil || !isAgy {
		return
	}
	if _, appRoot, ok, rerr := swarm.ResolveSwarmDir(ctx, opts); rerr == nil && ok {
		if snap, serr := swarm.ReadSnapshot(appRoot, opts.ProviderSessionID, 1); serr == nil && snap.HasSwarm {
			d.publishSwarmSnapshot(sessionID, snap)
		}
	}
}

func (d *Daemon) stopSwarmWatcher(sessionID string) {
	d.swarmMu.Lock()
	entry := d.swarmWatchers[sessionID]
	delete(d.swarmWatchers, sessionID)
	if entry != nil {
		for conn := range entry.conns {
			if set := d.connSwarmWatches[conn]; set != nil {
				delete(set, sessionID)
				if len(set) == 0 {
					delete(d.connSwarmWatches, conn)
				}
			}
		}
	}
	d.swarmMu.Unlock()
	if entry != nil {
		entry.cancel()
		entry.watcher.Stop()
	}
}

func (d *Daemon) releaseSwarmWatchesForConn(conn *ipc.Conn) {
	if conn == nil {
		return
	}
	var toStop []*swarmWatchEntry
	d.swarmMu.Lock()
	set := d.connSwarmWatches[conn]
	delete(d.connSwarmWatches, conn)
	for sid := range set {
		if entry := d.swarmWatchers[sid]; entry != nil {
			delete(entry.conns, conn)
			if len(entry.conns) == 0 {
				delete(d.swarmWatchers, sid)
				toStop = append(toStop, entry)
			}
		}
	}
	d.swarmMu.Unlock()
	for _, entry := range toStop {
		entry.cancel()
		entry.watcher.Stop()
	}
}

func (d *Daemon) closeSwarmWatchers() {
	var toStop []*swarmWatchEntry
	d.swarmMu.Lock()
	for sid, entry := range d.swarmWatchers {
		delete(d.swarmWatchers, sid)
		toStop = append(toStop, entry)
	}
	clear(d.connSwarmWatches)
	d.swarmMu.Unlock()
	for _, entry := range toStop {
		entry.cancel()
		entry.watcher.Stop()
	}
}

var _ = (*chat.Service)(nil)
