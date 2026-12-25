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
	providerSessionID string
	watcher           *swarm.Watcher
	cancel            context.CancelFunc
	conns             map[*ipc.Conn]struct{}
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

func (d *Daemon) resolveSwarmOptionsForSession(ctx context.Context, sessionID string) (swarm.ResolveOptions, bool, bool, error) {
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return swarm.ResolveOptions{}, false, false, mapChatError(err)
	}
	snap, err := svc.GetSession(ctx, sessionID)
	if err != nil {
		return swarm.ResolveOptions{}, false, false, mapChatError(err)
	}
	sess := snap.Session
	prov := strings.ToLower(strings.TrimSpace(sess.ProviderKind))
	if prov != "antigravity" && prov != "agy" {
		return swarm.ResolveOptions{}, false, false, nil
	}
	pid := strings.TrimSpace(sess.ProviderSessionID)
	if pid == "" {
		return swarm.ResolveOptions{}, true, false, nil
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
	return opts, true, true, nil
}

func (d *Daemon) handleChatSwarmGet(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	opts, isAgy, hasPID, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !isAgy || !hasPID {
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

func (d *Daemon) startOrAttachSwarmWatcher(sessionID string, opts swarm.ResolveOptions, conn *ipc.Conn) *swarm.Watcher {
	var oldEntry *swarmWatchEntry
	d.swarmMu.Lock()
	if d.swarmWatchers == nil {
		d.swarmWatchers = make(map[string]*swarmWatchEntry)
	}
	if d.connSwarmWatches == nil {
		d.connSwarmWatches = make(map[*ipc.Conn]map[string]struct{})
	}
	entry := d.swarmWatchers[sessionID]
	if entry != nil && entry.providerSessionID != opts.ProviderSessionID {
		oldEntry = entry
		entry = nil
	}
	if entry == nil {
		wctx, wcancel := context.WithCancel(context.Background())
		w := swarm.NewWatcher(swarm.WatcherConfig{
			Resolve: opts,
			OnSnapshot: func(snap swarm.Snapshot) {
				d.publishSwarmSnapshot(sessionID, snap)
			},
		})
		entry = &swarmWatchEntry{
			providerSessionID: opts.ProviderSessionID,
			watcher:           w,
			cancel:            wcancel,
			conns:             make(map[*ipc.Conn]struct{}),
		}
		if oldEntry != nil {
			for c := range oldEntry.conns {
				entry.conns[c] = struct{}{}
			}
		}
		if pending := d.pendingSwarmConns[sessionID]; len(pending) > 0 {
			for c := range pending {
				entry.conns[c] = struct{}{}
			}
			delete(d.pendingSwarmConns, sessionID)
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

	if oldEntry != nil {
		oldEntry.cancel()
		oldEntry.watcher.Stop()
	}
	return watcher
}

func (d *Daemon) handleChatSwarmWatch(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	conn, _ := ipc.ConnFromContext(ctx)
	opts, isAgy, hasPID, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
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

	if !hasPID {
		if conn != nil {
			d.swarmMu.Lock()
			if d.pendingSwarmConns == nil {
				d.pendingSwarmConns = make(map[string]map[*ipc.Conn]struct{})
			}
			if d.connSwarmWatches == nil {
				d.connSwarmWatches = make(map[*ipc.Conn]map[string]struct{})
			}
			pset := d.pendingSwarmConns[sessionID]
			if pset == nil {
				pset = make(map[*ipc.Conn]struct{})
				d.pendingSwarmConns[sessionID] = pset
			}
			pset[conn] = struct{}{}
			cset := d.connSwarmWatches[conn]
			if cset == nil {
				cset = make(map[string]struct{})
				d.connSwarmWatches[conn] = cset
			}
			cset[sessionID] = struct{}{}
			d.swarmMu.Unlock()
		}
		return swarm.Snapshot{HasSwarm: false}, nil
	}

	watcher := d.startOrAttachSwarmWatcher(sessionID, opts, conn)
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
		if pset := d.pendingSwarmConns[sessionID]; pset != nil {
			delete(pset, conn)
			if len(pset) == 0 {
				delete(d.pendingSwarmConns, sessionID)
			}
		}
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
	opts, isAgy, hasPID, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !isAgy || !hasPID {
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
	opts, isAgy, hasPID, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil || !isAgy || !hasPID {
		return
	}
	watcher := d.startOrAttachSwarmWatcher(sessionID, opts, nil)
	watcher.Nudge()
}

func (d *Daemon) onProviderSessionBound(sessionID string) {
	if d == nil || d.draining.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	opts, isAgy, hasPID, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil || !isAgy || !hasPID {
		return
	}
	d.swarmMu.Lock()
	hasPending := len(d.pendingSwarmConns[sessionID]) > 0
	existing := d.swarmWatchers[sessionID]
	d.swarmMu.Unlock()
	if !hasPending && existing == nil {
		if _, _, ok, rerr := swarm.ResolveSwarmDir(ctx, opts); rerr != nil || !ok {
			return
		}
	}
	watcher := d.startOrAttachSwarmWatcher(sessionID, opts, nil)
	watcher.Nudge()
}

func (d *Daemon) stopSwarmWatcher(sessionID string) {
	d.swarmMu.Lock()
	entry := d.swarmWatchers[sessionID]
	delete(d.swarmWatchers, sessionID)
	if pending := d.pendingSwarmConns[sessionID]; len(pending) > 0 {
		for conn := range pending {
			if set := d.connSwarmWatches[conn]; set != nil {
				delete(set, sessionID)
				if len(set) == 0 {
					delete(d.connSwarmWatches, conn)
				}
			}
		}
		delete(d.pendingSwarmConns, sessionID)
	}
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
		if pset := d.pendingSwarmConns[sid]; pset != nil {
			delete(pset, conn)
			if len(pset) == 0 {
				delete(d.pendingSwarmConns, sid)
			}
		}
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
	clear(d.pendingSwarmConns)
	clear(d.connSwarmWatches)
	d.swarmMu.Unlock()
	for _, entry := range toStop {
		entry.cancel()
		entry.watcher.Stop()
	}
}

var _ = (*chat.Service)(nil)
