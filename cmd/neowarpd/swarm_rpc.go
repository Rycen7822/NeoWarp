package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/projects"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type swarmWatchEntry struct {
	providerSessionID string
	watcher           *swarm.Watcher
	cancel            context.CancelFunc
	conns             map[*ipc.Conn]struct{}
}

func (e *swarmWatchEntry) stop() {
	if e == nil {
		return
	}
	if e.cancel != nil {
		e.cancel()
	}
	if e.watcher != nil {
		e.watcher.Stop()
	}
}

func (d *Daemon) readSwarmSnapshot(ctx context.Context, opts swarm.ResolveOptions) (string, swarm.Snapshot, bool) {
	_, appRoot, ok, err := swarm.ResolveSwarmDir(ctx, opts)
	if err != nil || !ok {
		return "", swarm.Snapshot{}, false
	}
	snap, err := swarm.ReadSnapshot(appRoot, opts.ProviderSessionID, 1)
	if err != nil || !snap.HasSwarm {
		return "", swarm.Snapshot{}, false
	}
	return appRoot, snap, true
}

func (d *Daemon) recordConnWatchLocked(conn *ipc.Conn, sessionID string) {
	if conn == nil {
		return
	}
	if d.connSwarmWatches == nil {
		d.connSwarmWatches = make(map[*ipc.Conn]map[string]struct{})
	}
	set := d.connSwarmWatches[conn]
	if set == nil {
		set = make(map[string]struct{})
		d.connSwarmWatches[conn] = set
	}
	set[sessionID] = struct{}{}
}

func (d *Daemon) removeConnWatchLocked(conn *ipc.Conn, sessionID string) {
	if conn == nil {
		return
	}
	if set := d.connSwarmWatches[conn]; set != nil {
		delete(set, sessionID)
		if len(set) == 0 {
			delete(d.connSwarmWatches, conn)
		}
	}
}

func (d *Daemon) removePendingConnLocked(sessionID string, conn *ipc.Conn) {
	if pset := d.pendingSwarmConns[sessionID]; pset != nil {
		delete(pset, conn)
		if len(pset) == 0 {
			delete(d.pendingSwarmConns, sessionID)
		}
	}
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

var (
	swarmWSLCheckerFactory = func() swarm.WSLRunningChecker {
		return daemonWSLChecker{probe: projects.NewWSLProbe("", nil)}
	}
	swarmWSLHomeQueryFunc = queryRunningWSLHome
)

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
	if distro, isWSL := bots.ParseWSLDistro(sess.EnvID); isWSL {
		opts.WSLDistro = distro
		opts.WSLChecker = swarmWSLCheckerFactory()
		opts.WSLHome = resolveWSLHomeForSession(ctx, distro, opts.WSLChecker, sess.WorkspaceDir, sess.AccountHome)
	} else if h, herr := os.UserHomeDir(); herr == nil {
		opts.UserHome = h
	}
	return opts, true, true, nil
}

func resolveWSLHomeForSession(
	ctx context.Context,
	distro string,
	checker swarm.WSLRunningChecker,
	workspaceDir, accountHome string,
) string {
	if home := inferWSLHomeFromPath(distro, workspaceDir); home != "" {
		return home
	}
	if home := inferWSLHomeFromPath(distro, accountHome); home != "" {
		return home
	}
	if checker == nil {
		return ""
	}
	running, err := checker.IsDistroRunning(ctx, distro)
	if err != nil || !running {
		return ""
	}
	return sanitizeWSLPosixHome(swarmWSLHomeQueryFunc(ctx, distro))
}

func inferWSLHomeFromPath(distro, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return ""
	}
	linuxPath := ""
	if u, ok := wspath.ParseWSLUNC(trimmed); ok {
		if !strings.EqualFold(u.Distro, distro) {
			return ""
		}
		linuxPath = u.LinuxPath
	} else if strings.HasPrefix(trimmed, "/") {
		for _, seg := range strings.Split(trimmed, "/") {
			if seg == ".." {
				return ""
			}
		}
		linuxPath = path.Clean(trimmed)
	} else {
		return ""
	}
	if linuxPath == "/root" || strings.HasPrefix(linuxPath, "/root/") {
		return "/root"
	}
	if strings.HasPrefix(linuxPath, "/home/") {
		rest := strings.TrimPrefix(linuxPath, "/home/")
		user := rest
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			user = rest[:slash]
		}
		if user != "" && user != "." && user != ".." {
			return "/home/" + user
		}
	}
	return ""
}

func sanitizeWSLPosixHome(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "/") || strings.ContainsAny(trimmed, "\x00\r\n") {
		return ""
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return ""
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "/" {
		return ""
	}
	return cleaned
}

func queryRunningWSLHome(ctx context.Context, distro string) string {
	if runtime.GOOS != "windows" || strings.TrimSpace(distro) == "" {
		return ""
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	prepared, err := procspawn.PrepareWSLCommand(procspawn.WSLSpec{
		Distro: distro,
		Script: `printf '%s' "$HOME"`,
	}, os.Environ())
	if err != nil {
		return ""
	}
	cmd := exec.CommandContext(qctx, prepared.Program, prepared.Args...)
	procutil.HideWindow(cmd)
	if prepared.HostDir != "" {
		cmd.Dir = prepared.HostDir
	}
	if len(prepared.HostEnv) > 0 {
		cmd.Env = prepared.HostEnv
	}
	if prepared.Stdin != "" {
		cmd.Stdin = strings.NewReader(prepared.Stdin)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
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
	if _, snap, ok := d.readSwarmSnapshot(ctx, opts); ok {
		return snap, nil
	}
	return swarm.Snapshot{HasSwarm: false}, nil
}

func (d *Daemon) chatSubscribersForSessionLocked(sessionID string) []*ipc.Conn {
	var out []*ipc.Conn
	for conn, subs := range d.connChatSubs {
		if conn == nil {
			continue
		}
		if _, ok := subs[chatSubscriberTopic(sessionID, conn)]; ok {
			out = append(out, conn)
		}
	}
	return out
}

func (d *Daemon) hasInterestedSwarmConns(sessionID string) bool {
	d.chatSubMu.Lock()
	d.swarmMu.Lock()
	interested := len(d.pendingSwarmConns[sessionID]) > 0 ||
		(d.swarmWatchers[sessionID] != nil && len(d.swarmWatchers[sessionID].conns) > 0) ||
		len(d.chatSubscribersForSessionLocked(sessionID)) > 0
	d.swarmMu.Unlock()
	d.chatSubMu.Unlock()
	return interested
}

func (d *Daemon) startOrAttachSwarmWatcher(
	sessionID string,
	opts swarm.ResolveOptions,
	conn *ipc.Conn,
	includeChatSubs bool,
) (*swarm.Watcher, bool) {
	var oldEntry *swarmWatchEntry
	if includeChatSubs {
		d.chatSubMu.Lock()
	}
	d.swarmMu.Lock()
	if d.draining.Load() {
		d.swarmMu.Unlock()
		if includeChatSubs {
			d.chatSubMu.Unlock()
		}
		return nil, false
	}
	if d.swarmWatchers == nil {
		d.swarmWatchers = make(map[string]*swarmWatchEntry)
	}
	if d.connSwarmWatches == nil {
		d.connSwarmWatches = make(map[*ipc.Conn]map[string]struct{})
	}
	entry := d.swarmWatchers[sessionID]
	pending := d.pendingSwarmConns[sessionID]
	var chatSubs []*ipc.Conn
	if includeChatSubs && conn == nil && (entry == nil || len(entry.conns) == 0) && len(pending) == 0 {
		chatSubs = d.chatSubscribersForSessionLocked(sessionID)
	}
	hasExistingConns := entry != nil && len(entry.conns) > 0
	if conn == nil && !hasExistingConns && len(pending) == 0 && len(chatSubs) == 0 {
		if entry != nil {
			oldEntry = entry
			delete(d.swarmWatchers, sessionID)
		}
		d.swarmMu.Unlock()
		if includeChatSubs {
			d.chatSubMu.Unlock()
		}
		oldEntry.stop()
		return nil, false
	}
	if entry != nil && entry.providerSessionID != opts.ProviderSessionID {
		oldEntry = entry
		entry = nil
	}
	created := false
	if entry == nil {
		created = true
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
				d.recordConnWatchLocked(c, sessionID)
			}
		}
		d.swarmWatchers[sessionID] = entry
		w.Start(wctx)
	}
	if len(pending) > 0 {
		for c := range pending {
			entry.conns[c] = struct{}{}
			d.recordConnWatchLocked(c, sessionID)
		}
		delete(d.pendingSwarmConns, sessionID)
	}
	for _, c := range chatSubs {
		entry.conns[c] = struct{}{}
		d.recordConnWatchLocked(c, sessionID)
	}
	if conn != nil {
		entry.conns[conn] = struct{}{}
		d.recordConnWatchLocked(conn, sessionID)
	}
	watcher := entry.watcher
	d.swarmMu.Unlock()
	if includeChatSubs {
		d.chatSubMu.Unlock()
	}

	oldEntry.stop()
	return watcher, created
}

func (d *Daemon) handleChatSwarmWatch(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	release, err := d.beginHandoffSessionOp(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()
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
			pset := d.pendingSwarmConns[sessionID]
			if pset == nil {
				pset = make(map[*ipc.Conn]struct{})
				d.pendingSwarmConns[sessionID] = pset
			}
			pset[conn] = struct{}{}
			d.recordConnWatchLocked(conn, sessionID)
			d.swarmMu.Unlock()
		}
		return swarm.Snapshot{HasSwarm: false}, nil
	}

	if watcher, created := d.startOrAttachSwarmWatcher(sessionID, opts, conn, false); watcher != nil {
		if !created {
			watcher.Nudge()
		}
		if cur := watcher.Latest(); cur.HasSwarm {
			return cur, nil
		}
	}
	if _, snap, ok := d.readSwarmSnapshot(ctx, opts); ok {
		return snap, nil
	}
	return swarm.Snapshot{HasSwarm: false}, nil
}

func (d *Daemon) detachSwarmWatchForConn(sessionID string, conn *ipc.Conn) {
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
		d.removePendingConnLocked(sessionID, conn)
		d.removeConnWatchLocked(conn, sessionID)
	}
	d.swarmMu.Unlock()

	toStop.stop()
}

func (d *Daemon) handleChatSwarmUnwatch(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	conn, _ := ipc.ConnFromContext(ctx)
	d.detachSwarmWatchForConn(sessionID, conn)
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
	appRoot, snap, ok := d.readSwarmSnapshot(ctx, opts)
	if !ok {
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
	if !d.hasInterestedSwarmConns(sessionID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	opts, isAgy, hasPID, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil || !isAgy || !hasPID {
		return
	}
	if watcher, _ := d.startOrAttachSwarmWatcher(sessionID, opts, nil, true); watcher != nil {
		watcher.Nudge()
	}
}

func (d *Daemon) onProviderSessionBound(sessionID string) {
	if d == nil || d.draining.Load() {
		return
	}
	d.chatSubMu.Lock()
	d.swarmMu.Lock()
	hasPending := len(d.pendingSwarmConns[sessionID]) > 0
	existing := d.swarmWatchers[sessionID]
	hasChatSubs := len(d.chatSubscribersForSessionLocked(sessionID)) > 0
	d.swarmMu.Unlock()
	d.chatSubMu.Unlock()
	if !hasPending && existing == nil && !hasChatSubs {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	opts, isAgy, hasPID, err := d.resolveSwarmOptionsForSession(ctx, sessionID)
	if err != nil || !isAgy || !hasPID {
		return
	}
	if !hasPending && existing == nil {
		if _, _, ok, rerr := swarm.ResolveSwarmDir(ctx, opts); rerr != nil || !ok {
			return
		}
	}
	if watcher, _ := d.startOrAttachSwarmWatcher(sessionID, opts, nil, true); watcher != nil {
		watcher.Nudge()
	}
}

func (d *Daemon) stopSwarmWatcher(sessionID string) {
	d.swarmMu.Lock()
	entry := d.swarmWatchers[sessionID]
	delete(d.swarmWatchers, sessionID)
	for conn := range d.pendingSwarmConns[sessionID] {
		d.removeConnWatchLocked(conn, sessionID)
	}
	delete(d.pendingSwarmConns, sessionID)
	if entry != nil {
		for conn := range entry.conns {
			d.removeConnWatchLocked(conn, sessionID)
		}
	}
	d.swarmMu.Unlock()
	entry.stop()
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
		d.removePendingConnLocked(sid, conn)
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
		entry.stop()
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
		entry.stop()
	}
}

var _ = (*chat.Service)(nil)
