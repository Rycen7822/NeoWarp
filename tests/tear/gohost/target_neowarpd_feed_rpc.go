package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var feedRPCSeq atomic.Uint64

func init() {
	registerTarget("neowarpd_feed_rpc", openNeowarpdFeedRPCTarget)
}

type feedRPCCapturedEvent struct {
	Seq            uint64 `json:"seq"`
	FeedID         string `json:"feedId"`
	State          string `json:"state"`
	Error          string `json:"error,omitempty"`
	PayloadInvalid bool   `json:"payloadInvalid,omitempty"`
	RawPayload     string `json:"rawPayload,omitempty"`
}

type feedRPCClientSlot struct {
	mu         sync.Mutex
	client     *ipc.Client
	subscribed bool
	events     []feedRPCCapturedEvent
}

type feedRPCTarget struct {
	dir       string
	ownDir    bool
	daemonExe string
	jsExe     string
	ep        ipc.Endpoint
	cmd       *exec.Cmd
	done      chan struct{}
	admin     *ipc.Client

	botID     string
	botFolder string
	sessA     string
	sessB     string
	scripts   map[string]string

	mu         sync.Mutex
	clients    map[string]*feedRPCClientSlot
	drained    atomic.Bool
	supTouched atomic.Bool
}

type feedRPCAction struct {
	Op           string `json:"op"`
	Client       string `json:"client,omitempty"`
	ClientID     string `json:"clientId,omitempty"`
	OwnerID      string `json:"ownerId,omitempty"`
	LeaseKind    string `json:"leaseKind,omitempty"`
	Immediate    bool   `json:"immediate,omitempty"`
	CanvasID     string `json:"canvasId,omitempty"`
	BoardID      string `json:"boardId,omitempty"`
	FeedID       string `json:"feedId,omitempty"`
	FromFeed     string `json:"fromFeed,omitempty"`
	Slug         string `json:"slug,omitempty"`
	Session      string `json:"session,omitempty"`
	SpoofSession string `json:"spoofSession,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Script       string `json:"script,omitempty"`
	Start        *bool  `json:"start,omitempty"`
	Refresh      bool   `json:"refresh,omitempty"`
	OpenUI       string `json:"openui,omitempty"`
	Title        string `json:"title,omitempty"`
	Force        bool   `json:"force,omitempty"`
	MS           int    `json:"ms,omitempty"`
	NoClientID   bool   `json:"noClientId,omitempty"`
}

type feedRPCReply struct {
	OK        bool           `json:"ok"`
	Code      int            `json:"code,omitempty"`
	Error     string         `json:"error,omitempty"`
	FeedID    string         `json:"feedId,omitempty"`
	BoardID   string         `json:"boardId,omitempty"`
	CanvasID  string         `json:"canvasId,omitempty"`
	State     string         `json:"state,omitempty"`
	LeaseCnt  int            `json:"leaseCount,omitempty"`
	Drained   bool           `json:"drained,omitempty"`
	FeedCount int            `json:"feedCount,omitempty"`
	Extra     map[string]any `json:"extra,omitempty"`
}

type feedRPCSnap struct {
	DaemonAlive        bool                              `json:"daemonAlive"`
	Draining           bool                              `json:"draining"`
	ActiveFeedWorkers  int                               `json:"activeFeedWorkers"`
	ActiveFeedLeases   int                               `json:"activeFeedLeases"`
	BotID              string                            `json:"botId"`
	SessA              string                            `json:"sessA"`
	SessB              string                            `json:"sessB"`
	Feeds              []feeds.StatusRecord              `json:"feeds"`
	Boards             []home.BoardRecord                `json:"boards"`
	Canvases           []home.CanvasRecord               `json:"canvases"`
	BundleHashesOnDisk []string                          `json:"bundleHashesOnDisk"`
	ConnectedClients   []string                          `json:"connectedClients"`
	EventsByClient     map[string][]feedRPCCapturedEvent `json:"eventsByClient"`
}

func resolveFeedRPCJSRuntime() string {
	for _, cand := range []string{"bun", "node"} {
		if p, err := exec.LookPath(cand); err == nil {
			return p
		}
	}
	return ""
}

func writeFeedRPCScripts(dir string, val int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	pullSrc := fmt.Sprintf("console.log(JSON.stringify({seq:1,status:'live',metrics:{v:%d},data:{v:%d}}));\n", val, val)
	rpcSrc := fmt.Sprintf(
		"import readline from 'node:readline';\n"+
			"console.log(JSON.stringify({jsonrpc:'2.0',method:'feed.ready',params:{}}));\n"+
			"let seq=0;\n"+
			"const rl=readline.createInterface({input:process.stdin,crlfDelay:Infinity});\n"+
			"rl.on('line',(line)=>{\n"+
			"  let msg; try{msg=JSON.parse(line);}catch{return;}\n"+
			"  if(msg.method==='feed.shutdown'){process.exit(0);}\n"+
			"  if(msg.method==='feed.poll'){seq++;console.log(JSON.stringify({jsonrpc:'2.0',id:msg.id,result:{seq,status:'live',metrics:{v:%d+seq}}}));}\n"+
			"});\n",
		val,
	)
	if err := os.WriteFile(filepath.Join(dir, "pull.mjs"), []byte(pullSrc), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "rpc.mjs"), []byte(rpcSrc), 0o644)
}

func openNeowarpdFeedRPCTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	daemonExe, err := resolveTestDaemonBinary()
	if err != nil {
		return nil, fmt.Errorf("resolve neowarpd binary: %w", err)
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	cleanupDir := func() {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
	}

	seq := feedRPCSeq.Add(1)
	var ep ipc.Endpoint
	args := []string{"-data-dir", dir, "-idle-timeout", "2m"}
	if runtime.GOOS == "windows" {
		pipeName := fmt.Sprintf(`\\.\pipe\neowarp-feed-tear-%d-%d`, os.Getpid(), seq)
		ep = ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: pipeName}
		args = append(args, "-pipe", pipeName)
	} else {
		sockPath := filepath.Join(dir, fmt.Sprintf("neowarp-feed-tear-%d.sock", seq))
		ep = ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: sockPath}
		args = append(args, "-socket", sockPath)
	}

	cmd := exec.Command(daemonExe, args...)
	cmd.Env = append(os.Environ(), "NEOWARP_DISABLE_LIVE_ADAPTERS=1")
	procutil.HideWindow(cmd)
	if err := cmd.Start(); err != nil {
		cleanupDir()
		return nil, fmt.Errorf("start neowarpd: %w", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	var admin *ipc.Client
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		c, derr := ipc.Dial(ctx, ep, ipc.ClientConfig{})
		if derr == nil {
			admin = c
			break
		}
		select {
		case <-done:
			cleanupDir()
			return nil, fmt.Errorf("neowarpd exited early: %w", derr)
		case <-time.After(25 * time.Millisecond):
		}
	}
	if admin == nil {
		_ = cmd.Process.Kill()
		<-done
		cleanupDir()
		return nil, fmt.Errorf("timed out dialing neowarpd at %s", ep.Address)
	}

	var botRes struct {
		ID     string `json:"id"`
		Folder string `json:"folder"`
	}
	if err := admin.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "feedbot", "name": "Feed Bot", "agent": "codex",
	}, &botRes); err != nil {
		_ = admin.Close()
		_ = cmd.Process.Kill()
		<-done
		cleanupDir()
		return nil, fmt.Errorf("bot.create: %w", err)
	}
	var sessA, sessB struct {
		SessionID string `json:"session_id"`
	}
	if err := admin.Call(ctx, rpcv1.MethodBotSessionCreate, map[string]any{"bot_id": botRes.ID, "title": "A"}, &sessA); err != nil {
		_ = admin.Close()
		_ = cmd.Process.Kill()
		<-done
		cleanupDir()
		return nil, fmt.Errorf("bot.session.create A: %w", err)
	}
	if err := admin.Call(ctx, rpcv1.MethodBotSessionCreate, map[string]any{"bot_id": botRes.ID, "title": "B"}, &sessB); err != nil {
		_ = admin.Close()
		_ = cmd.Process.Kill()
		<-done
		cleanupDir()
		return nil, fmt.Errorf("bot.session.create B: %w", err)
	}

	s1Dir := filepath.Join(dir, "scripts", "s1")
	s2Dir := filepath.Join(dir, "scripts", "s2")
	_ = writeFeedRPCScripts(s1Dir, 10)
	_ = writeFeedRPCScripts(s2Dir, 20)

	return &feedRPCTarget{
		dir:       dir,
		ownDir:    ownDir,
		daemonExe: daemonExe,
		jsExe:     resolveFeedRPCJSRuntime(),
		ep:        ep,
		cmd:       cmd,
		done:      done,
		admin:     admin,
		botID:     botRes.ID,
		botFolder: botRes.Folder,
		sessA:     sessA.SessionID,
		sessB:     sessB.SessionID,
		scripts:   map[string]string{"s1": s1Dir, "s2": s2Dir},
		clients:   map[string]*feedRPCClientSlot{"c1": {}, "c2": {}},
	}, nil
}

func (t *feedRPCTarget) resolveSession(tag string) string {
	switch tag {
	case "A":
		return t.sessA
	case "B":
		return t.sessB
	default:
		return tag
	}
}

func (t *feedRPCTarget) getOrDialClient(ctx context.Context, name string) (*ipc.Client, *feedRPCClientSlot, error) {
	if name == "" || name == "admin" {
		return t.admin, nil, nil
	}
	t.mu.Lock()
	slot, ok := t.clients[name]
	if !ok {
		slot = &feedRPCClientSlot{}
		t.clients[name] = slot
	}
	t.mu.Unlock()

	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.client != nil {
		return slot.client, slot, nil
	}
	c, err := ipc.Dial(ctx, t.ep, ipc.ClientConfig{
		OnNotification: func(method string, params json.RawMessage) {
			if method != rpcv1.MethodEventNotify {
				return
			}
			var env ipc.EventEnvelope
			if json.Unmarshal(params, &env) != nil || env.Topic != "feed" || env.Type != rpcv1.MethodFeedEvent {
				return
			}
			var ev feeds.Event
			capEv := feedRPCCapturedEvent{Seq: env.Seq, RawPayload: string(env.Payload)}
			if json.Unmarshal(env.Payload, &ev) != nil {
				capEv.PayloadInvalid = true
			} else {
				capEv.FeedID = ev.FeedID
				capEv.State = ev.State
				capEv.Error = ev.Error
			}
			slot.mu.Lock()
			slot.events = append(slot.events, capEv)
			slot.mu.Unlock()
		},
	})
	if err != nil {
		return nil, slot, err
	}
	slot.client = c
	return c, slot, nil
}

func (t *feedRPCTarget) disconnectClient(name string) bool {
	t.mu.Lock()
	slot := t.clients[name]
	t.mu.Unlock()
	if slot == nil {
		return false
	}
	slot.mu.Lock()
	c := slot.client
	slot.client = nil
	slot.subscribed = false
	slot.mu.Unlock()
	if c != nil {
		_ = c.Close()
		return true
	}
	return false
}

func feedRPCErrReply(err error) feedRPCReply {
	if err == nil {
		return feedRPCReply{OK: true}
	}
	var re *rpcv1.Error
	if errors.As(err, &re) {
		return feedRPCReply{OK: false, Code: re.Code, Error: re.Message}
	}
	return feedRPCReply{OK: false, Error: err.Error()}
}

func (t *feedRPCTarget) callRPC(ctx context.Context, clientName, method string, params any, out any) error {
	c, _, err := t.getOrDialClient(ctx, clientName)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return c.Call(callCtx, method, params, out)
}

func (t *feedRPCTarget) buildWorkerCmd(mode, scriptDir string) []string {
	if t.jsExe != "" && scriptDir != "" {
		scriptName := "pull.mjs"
		if mode == home.FeedModeRPC {
			scriptName = "rpc.mjs"
		}
		return []string{t.jsExe, filepath.Join(scriptDir, scriptName)}
	}
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/c", "echo", `{"seq":1,"status":"live","metrics":{"v":1}}`}
	}
	return []string{"sh", "-c", `echo '{"seq":1,"status":"live","metrics":{"v":1}}'`}
}

func (t *feedRPCTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a feedRPCAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	sess := t.resolveSession(a.Session)

	switch a.Op {
	case "client_connect":
		_, _, err := t.getOrDialClient(ctx, a.Client)
		return feedRPCErrReply(err), nil

	case "client_disconnect":
		wasConn := t.disconnectClient(a.Client)
		if a.MS > 0 {
			time.Sleep(time.Duration(a.MS) * time.Millisecond)
		}
		return feedRPCReply{OK: true, Extra: map[string]any{"wasConnected": wasConn}}, nil

	case "feed_subscribe":
		c, slot, err := t.getOrDialClient(ctx, a.Client)
		if err != nil {
			return feedRPCErrReply(err), nil
		}
		t.supTouched.Store(true)
		callCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		err = c.Call(callCtx, rpcv1.MethodFeedSubscribe, map[string]any{}, nil)
		if err == nil && slot != nil {
			slot.mu.Lock()
			slot.subscribed = true
			slot.mu.Unlock()
		}
		return feedRPCErrReply(err), nil

	case "canvas_create":
		openui := a.OpenUI
		if openui == "" {
			openui = `m = Query("feed.read", {id: "mon"}, {}, 2)` + "\n" + `root = Text("canvas")`
		}
		var res struct {
			ID string `json:"id"`
		}
		err := t.callRPC(ctx, a.Client, rpcv1.MethodCanvasCreate, map[string]any{
			"id": a.CanvasID, "bot_id": t.botID, "session_id": sess,
			"title": "Canvas " + a.CanvasID, "openui_source": openui,
		}, &res)
		r := feedRPCErrReply(err)
		r.CanvasID = res.ID
		return r, nil

	case "canvas_delete":
		var res struct {
			OK bool `json:"ok"`
		}
		err := t.callRPC(ctx, a.Client, rpcv1.MethodCanvasDelete, map[string]any{
			"id": a.CanvasID, "bot_id": t.botID, "session_id": sess,
		}, &res)
		r := feedRPCErrReply(err)
		r.Extra = map[string]any{"deleted": res.OK}
		return r, nil

	case "feed_attach":
		t.supTouched.Store(true)
		mode := a.Mode
		if mode == "" {
			mode = home.FeedModePull
		}
		scriptDir := t.scripts[a.Script]
		if scriptDir == "" {
			scriptDir = t.scripts["s1"]
		}
		params := map[string]any{
			"id": a.Slug, "canvas_id": a.CanvasID, "bot_id": t.botID, "session_id": sess,
			"mode": mode, "script_dir": scriptDir, "command": t.buildWorkerCmd(mode, scriptDir), "interval_ms": 60000,
		}
		if a.Start != nil {
			params["start"] = *a.Start
		}
		var res struct {
			Feed     home.FeedSpec      `json:"feed"`
			Status   feeds.StatusRecord `json:"status"`
			CanvasID string             `json:"canvas_id"`
		}
		err := t.callRPC(ctx, a.Client, rpcv1.MethodFeedAttach, params, &res)
		r := feedRPCErrReply(err)
		r.FeedID = res.Feed.ID
		r.CanvasID = res.CanvasID
		r.State = res.Status.State
		r.LeaseCnt = res.Status.LeaseCount
		return r, nil

	case "feed_consume":
		t.supTouched.Store(true)
		var res struct {
			CanvasID string             `json:"canvas_id"`
			FeedID   string             `json:"feed_id"`
			Status   feeds.StatusRecord `json:"status"`
		}
		err := t.callRPC(ctx, a.Client, rpcv1.MethodFeedConsume, map[string]any{
			"canvas_id": a.CanvasID, "from_feed": a.FromFeed, "bot_id": t.botID, "session_id": sess,
		}, &res)
		r := feedRPCErrReply(err)
		r.FeedID = res.FeedID
		r.CanvasID = res.CanvasID
		r.State = res.Status.State
		r.LeaseCnt = res.Status.LeaseCount
		return r, nil

	case "feed_detach":
		var res struct {
			OK       bool   `json:"ok"`
			FeedID   string `json:"feed_id"`
			CanvasID string `json:"canvas_id"`
		}
		err := t.callRPC(ctx, a.Client, rpcv1.MethodFeedDetach, map[string]any{
			"canvas_id": a.CanvasID, "feed_id": a.FeedID, "bot_id": t.botID, "session_id": sess,
		}, &res)
		r := feedRPCErrReply(err)
		r.FeedID = res.FeedID
		r.CanvasID = res.CanvasID
		r.Extra = map[string]any{"removed": res.OK}
		return r, nil

	case "feed_status":
		t.supTouched.Store(true)
		var res feeds.StatusRecord
		err := t.callRPC(ctx, a.Client, rpcv1.MethodFeedStatus, map[string]any{
			"id": a.FeedID, "session_id": sess,
		}, &res)
		r := feedRPCErrReply(err)
		r.FeedID = res.ID
		r.State = res.State
		r.LeaseCnt = res.LeaseCount
		return r, nil

	case "lease_acquire":
		t.supTouched.Store(true)
		params := map[string]any{"feed_id": a.FeedID, "lease_kind": a.LeaseKind, "owner_id": a.OwnerID}
		if !a.NoClientID && a.ClientID != "" {
			params["client_id"] = a.ClientID
		}
		var res feeds.StatusRecord
		err := t.callRPC(ctx, a.Client, rpcv1.MethodFeedLeaseAcquire, params, &res)
		r := feedRPCErrReply(err)
		r.FeedID = res.ID
		r.State = res.State
		r.LeaseCnt = res.LeaseCount
		return r, nil

	case "lease_release":
		params := map[string]any{
			"feed_id": a.FeedID, "lease_kind": a.LeaseKind, "owner_id": a.OwnerID, "immediate": a.Immediate,
		}
		if !a.NoClientID && a.ClientID != "" {
			params["client_id"] = a.ClientID
		}
		var res struct {
			OK    bool   `json:"ok"`
			State string `json:"state,omitempty"`
		}
		err := t.callRPC(ctx, a.Client, rpcv1.MethodFeedLeaseRelease, params, &res)
		r := feedRPCErrReply(err)
		r.State = res.State
		return r, nil

	case "board_pin":
		t.supTouched.Store(true)
		var res struct {
			ID           string          `json:"id"`
			OpenUISource string          `json:"openui_source"`
			Feeds        []home.FeedSpec `json:"feeds"`
		}
		err := t.callRPC(ctx, a.Client, rpcv1.MethodBoardPin, map[string]any{
			"id": a.BoardID, "bot_id": t.botID, "session_id": sess,
			"canvas_id": a.CanvasID, "title": a.Title, "openui_source": a.OpenUI,
		}, &res)
		r := feedRPCErrReply(err)
		r.BoardID = res.ID
		r.FeedCount = len(res.Feeds)
		if len(res.Feeds) > 0 {
			r.FeedID = res.Feeds[0].ID
			ids := make([]string, 0, len(res.Feeds))
			for _, f := range res.Feeds {
				ids = append(ids, f.ID)
			}
			r.Extra = map[string]any{"feedIds": ids}
		}
		return r, nil

	case "board_unpin":
		var res struct {
			OK bool   `json:"ok"`
			ID string `json:"id"`
		}
		err := t.callRPC(ctx, a.Client, rpcv1.MethodBoardUnpin, map[string]any{
			"id": a.BoardID, "session_id": sess,
		}, &res)
		r := feedRPCErrReply(err)
		r.BoardID = res.ID
		r.Extra = map[string]any{"unpinned": res.OK}
		return r, nil

	case "control_board_unpin":
		var res map[string]any
		err := t.callRPC(ctx, a.Client, rpcv1.MethodControlExecute, map[string]any{
			"operation": "board.unpin", "preset": "bot", "bot_id": t.botID, "session_id": t.resolveSession(a.Session),
			"arguments": map[string]any{"id": a.BoardID, "session_id": t.resolveSession(a.SpoofSession)},
		}, &res)
		r := feedRPCErrReply(err)
		r.Extra = res
		return r, nil

	case "daemon_drain":
		t.drained.Store(true)
		var rep rpcv1.DaemonDrainResult
		err := t.callRPC(ctx, a.Client, rpcv1.MethodDaemonDrain, map[string]any{
			"force": a.Force, "timeout_ms": 2000,
		}, &rep)
		r := feedRPCErrReply(err)
		r.Drained = rep.DrainedCleanly
		return r, nil

	case "wait_ms":
		d := time.Duration(a.MS) * time.Millisecond
		if d <= 0 {
			d = 30 * time.Millisecond
		}
		if d > 500*time.Millisecond {
			d = 500 * time.Millisecond
		}
		time.Sleep(d)
		return feedRPCReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown neowarpd_feed_rpc op %q", a.Op)
	}
}

func (t *feedRPCTarget) Observe(ctx context.Context) (any, error) {
	snap := feedRPCSnap{
		BotID:              t.botID,
		SessA:              t.sessA,
		SessB:              t.sessB,
		Feeds:              []feeds.StatusRecord{},
		Boards:             []home.BoardRecord{},
		Canvases:           []home.CanvasRecord{},
		BundleHashesOnDisk: []string{},
		ConnectedClients:   []string{},
		EventsByClient:     make(map[string][]feedRPCCapturedEvent),
	}

	select {
	case <-t.done:
		snap.DaemonAlive = false
	default:
		snap.DaemonAlive = true
	}

	if snap.DaemonAlive && t.admin != nil {
		sCtx, sCancel := context.WithTimeout(ctx, 2*time.Second)
		var st rpcv1.DaemonStatusResult
		if err := t.admin.Call(sCtx, rpcv1.MethodDaemonStatus, nil, &st); err == nil {
			snap.Draining = st.Draining
			snap.ActiveFeedWorkers = st.ActiveFeedWorkers
			snap.ActiveFeedLeases = st.ActiveFeedLeases
		} else {
			select {
			case <-t.done:
				snap.DaemonAlive = false
			default:
			}
		}
		sCancel()

		if snap.DaemonAlive && !t.drained.Load() && !snap.Draining && t.supTouched.Load() {
			lCtx, lCancel := context.WithTimeout(ctx, 2*time.Second)
			var listRes struct {
				Feeds []feeds.StatusRecord `json:"feeds"`
			}
			if err := t.admin.Call(lCtx, rpcv1.MethodFeedList, map[string]any{
				"bot_id": t.botID, "include_bot_shared": true,
			}, &listRes); err == nil && listRes.Feeds != nil {
				snap.Feeds = listRes.Feeds
			}
			lCancel()
		}
	}

	if boards, err := home.LoadBoards(t.dir); err == nil && boards != nil {
		snap.Boards = boards
	}
	if canvases, err := home.LoadCanvases(t.botFolder); err == nil && canvases != nil {
		snap.Canvases = canvases
	}
	if entries, err := os.ReadDir(filepath.Join(t.dir, "feed-bundles")); err == nil {
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".tmp-") {
				snap.BundleHashesOnDisk = append(snap.BundleHashesOnDisk, e.Name())
			}
		}
		sort.Strings(snap.BundleHashesOnDisk)
	}

	t.mu.Lock()
	names := make([]string, 0, len(t.clients))
	for n := range t.clients {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		slot := t.clients[n]
		slot.mu.Lock()
		if slot.client != nil {
			snap.ConnectedClients = append(snap.ConnectedClients, n)
		}
		evs := make([]feedRPCCapturedEvent, len(slot.events))
		copy(evs, slot.events)
		snap.EventsByClient[n] = evs
		slot.mu.Unlock()
	}
	t.mu.Unlock()
	return snap, nil
}

func (t *feedRPCTarget) Close() error {
	t.mu.Lock()
	for _, slot := range t.clients {
		slot.mu.Lock()
		if slot.client != nil {
			_ = slot.client.Close()
			slot.client = nil
		}
		slot.mu.Unlock()
	}
	t.mu.Unlock()

	if t.admin != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = t.admin.Call(ctx, rpcv1.MethodDaemonShutdown, nil, nil)
		cancel()
		_ = t.admin.Close()
		t.admin = nil
	}
	if t.cmd != nil && t.cmd.Process != nil {
		select {
		case <-t.done:
		case <-time.After(2 * time.Second):
			_ = t.cmd.Process.Kill()
			<-t.done
		}
		t.cmd = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
