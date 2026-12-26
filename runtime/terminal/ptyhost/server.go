package ptyhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal/core"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/shell"
)

const (
	defaultGraceTimeout = 30 * time.Second
	defaultIdleTimeout  = 30 * time.Second
	defaultNotifyQueue  = 1024
)

type ServerConfig struct {
	Version          string
	BinaryHash       string
	GraceTimeout     time.Duration
	IdleTimeout      time.Duration
	DefaultConPTYDLL string
	LoadOptions      core.LoadOptions
	OnIdleExit       func()
}

type attachedMirror struct {
	conn   *ipc.Conn
	mirror *core.Mirror
	stopCh chan struct{}
	doneCh chan struct{}
	once   sync.Once
}

func (a *attachedMirror) stop() {
	a.once.Do(func() {
		close(a.stopCh)
		a.mirror.Close()
		<-a.doneCh
	})
}

type hostPTYConn struct {
	pty       *core.PTY
	job       *procutil.Job
	parser    terminal.OSCStreamParser
	hooks     terminal.ShellIntegrationHooks
	closeOnce sync.Once
	closeErr  error
}

func (c *hostPTYConn) Read(p []byte) (int, error) {
	n, err := c.pty.Read(p)
	if n > 0 && c.parser != nil {
		c.parser.Feed(p[:n], c.hooks)
	}
	return n, err
}

func (c *hostPTYConn) Write(p []byte) (int, error) {
	return c.pty.Write(p)
}

func (c *hostPTYConn) ResizePixels(cols, rows, cellWidth, cellHeight int) error {
	return c.pty.Resize(cols, rows, cols*cellWidth, rows*cellHeight)
}

func (c *hostPTYConn) Close() error {
	c.closeOnce.Do(func() {
		ptyErr := c.pty.Close()
		var jobErr error
		if c.job != nil {
			jobErr = c.job.Close()
		}
		if ptyErr != nil {
			c.closeErr = ptyErr
		} else {
			c.closeErr = jobErr
		}
	})
	return c.closeErr
}

type hostedSession struct {
	id         string
	spec       CreateParams
	pid        int
	conn       *hostPTYConn
	job        *procutil.Job
	session    *core.Session
	mu         sync.Mutex
	cwd        string
	title      string
	runningCmd bool
	liveEnv    map[string]string
	exited     bool
	exitCode   int
	closed     bool
	mirrors    map[*ipc.Conn]*attachedMirror
	graceTimer *time.Timer
	graceGen   uint64
}

type Server struct {
	cfg       ServerConfig
	rpc       *ipc.Server
	mu        sync.Mutex
	sessions  map[string]*hostedSession
	connIndex map[*ipc.Conn]map[string]struct{}
	idleTimer *time.Timer
	idleGen   uint64
	closed    atomic.Bool
}

func NewServer(cfg ServerConfig) *Server {
	if cfg.GraceTimeout == 0 {
		cfg.GraceTimeout = defaultGraceTimeout
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = defaultIdleTimeout
	}
	s := &Server{
		cfg:       cfg,
		sessions:  make(map[string]*hostedSession),
		connIndex: make(map[*ipc.Conn]map[string]struct{}),
	}
	s.rpc = ipc.NewServer(ipc.ServerConfig{
		ServerName:         "neowarp-pty",
		Version:            cfg.Version,
		BinaryHash:         cfg.BinaryHash,
		Features:           []string{"pty-host-v1", "mirror-v1"},
		MaxMessageBytes:    rpcv1.MaxControlMessageBytes,
		MaxConcurrentCalls: rpcv1.MaxConcurrentRequests,
		NotifyQueueSize:    defaultNotifyQueue,
		OnDisconnect:       s.onConnDisconnect,
	})
	s.rpc.Register(MethodCreate, s.handleCreate)
	s.rpc.Register(MethodAttach, s.handleAttach)
	s.rpc.Register(MethodDetach, s.handleDetach)
	s.rpc.Register(MethodWrite, s.handleWrite)
	s.rpc.Register(MethodResize, s.handleResize)
	s.rpc.Register(MethodClose, s.handleClose)
	s.rpc.Register(MethodStatus, s.handleStatus)
	s.rpc.Register(MethodList, s.handleList)
	s.rpc.Register(MethodShutdown, s.handleShutdown)
	return s
}

func (s *Server) IPCServer() *ipc.Server { return s.rpc }

func (s *Server) Close() {
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	all := make([]*hostedSession, 0, len(s.sessions))
	for _, hs := range s.sessions {
		all = append(all, hs)
	}
	clear(s.sessions)
	clear(s.connIndex)
	s.mu.Unlock()
	for _, hs := range all {
		s.closeHostedSession(hs)
	}
	s.rpc.CloseConnections()
}

func (s *Server) newSessionID(explicit string) string {
	if clean := strings.TrimSpace(explicit); clean != "" {
		return clean
	}
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return "pty-" + hex.EncodeToString(raw[:])
}

func resolvePTYCommand(cmd []string) (string, []string, error) {
	if len(cmd) > 0 {
		p, err := exec.LookPath(cmd[0])
		if err != nil {
			return "", nil, err
		}
		return p, append([]string(nil), cmd...), nil
	}
	if runtime.GOOS == "windows" {
		for _, name := range []string{"pwsh.exe", "powershell.exe", os.Getenv("COMSPEC"), "cmd.exe"} {
			if name == "" {
				continue
			}
			if p, err := exec.LookPath(name); err == nil {
				return p, []string{name}, nil
			}
		}
		return "", nil, errors.New("ptyhost: no Windows shell executable found")
	}
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
		if runtime.GOOS == "darwin" {
			sh = "/bin/zsh"
		}
	}
	return sh, []string{"-" + filepath.Base(sh)}, nil
}

func resolvePTYDir(cwd string) string {
	for _, cand := range []string{strings.TrimSpace(cwd)} {
		if cand != "" {
			if info, err := os.Stat(cand); err == nil && info.IsDir() {
				return cand
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if info, err := os.Stat(home); err == nil && info.IsDir() {
			return home
		}
	}
	wd, _ := os.Getwd()
	return wd
}

func (s *Server) handleCreate(_ context.Context, raw json.RawMessage) (any, error) {
	var p CreateParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
	}
	if s.closed.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: "pty host closing"}
	}
	path, args, err := resolvePTYCommand(p.Command)
	if err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	cols, rows := p.Cols, p.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	cellW, cellH := p.CellWidth, p.CellHeight
	if cellW <= 0 {
		cellW = 8
	}
	if cellH <= 0 {
		cellH = 16
	}
	conptyDLL := strings.TrimSpace(p.ConPTYDLL)
	if conptyDLL == "" {
		conptyDLL = s.cfg.DefaultConPTYDLL
	}
	dir := resolvePTYDir(p.CWD)
	ptyProc, err := core.StartPTY(core.PTYOptions{
		Path:      path,
		Args:      args,
		Dir:       dir,
		Env:       p.Env,
		Cols:      cols,
		Rows:      rows,
		Width:     cols * cellW,
		Height:    rows * cellH,
		ConPTYDLL: conptyDLL,
	})
	if err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: fmt.Sprintf("start pty: %v", err)}
	}
	job, err := procutil.NewJob()
	if err != nil {
		_ = ptyProc.Close()
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: fmt.Sprintf("create job: %v", err)}
	}
	pid := ptyProc.Pid()
	if pid > 0 {
		if assignErr := job.AssignProcess(pid); assignErr != nil {
			select {
			case <-ptyProc.Exited():
				_ = job.Close()
				job = nil
			default:
				_ = ptyProc.Close()
				_ = job.Close()
				return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: fmt.Sprintf("assign job: %v", assignErr)}
			}
		}
	}

	sid := s.newSessionID(p.SessionID)
	hs := &hostedSession{
		id:      sid,
		spec:    p,
		pid:     pid,
		job:     job,
		cwd:     dir,
		mirrors: make(map[*ipc.Conn]*attachedMirror),
	}
	hooks := terminal.ShellIntegrationHooks{
		OnOSC7: func(ev terminal.OSC7Event) {
			ev.SessionID = sid
			hs.mu.Lock()
			if strings.TrimSpace(ev.Path) != "" {
				hs.cwd = ev.Path
			}
			hs.mu.Unlock()
			s.notifySessionMeta(hs, MetaNotification{SessionID: sid, OSC7: &ev})
		},
		OnOSC133: func(ev terminal.OSC133Event) {
			ev.SessionID = sid
			hs.mu.Lock()
			switch ev.Kind {
			case terminal.OSC133CommandExecuted:
				hs.runningCmd = true
			case terminal.OSC133CommandFinished, terminal.OSC133PromptStart:
				hs.runningCmd = false
			}
			hs.mu.Unlock()
			s.notifySessionMeta(hs, MetaNotification{SessionID: sid, OSC133: &ev})
		},
		OnTitle: func(title string) {
			hs.mu.Lock()
			hs.title = title
			hs.mu.Unlock()
			tCopy := title
			s.notifySessionMeta(hs, MetaNotification{SessionID: sid, Title: &tCopy})
		},
		OnEnv: func(env map[string]string) {
			if len(env) == 0 {
				return
			}
			hs.mu.Lock()
			if hs.liveEnv == nil {
				hs.liveEnv = make(map[string]string, len(env))
			}
			maps.Copy(hs.liveEnv, env)
			hs.mu.Unlock()
			s.notifySessionMeta(hs, MetaNotification{SessionID: sid, Env: maps.Clone(env)})
		},
		OnComp: func(resp terminal.NativeCompletionResponse) {
			rCopy := resp
			s.notifySessionMeta(hs, MetaNotification{SessionID: sid, Comp: &rCopy})
		},
	}
	hConn := &hostPTYConn{
		pty:    ptyProc,
		job:    job,
		parser: shell.NewOSCParser(),
		hooks:  hooks,
	}
	hs.conn = hConn

	sbBytes := p.ScrollbackBytes
	if sbBytes <= 0 {
		sbBytes = terminal.DefaultPerTerminalScrollbackBytes
	}
	sess, err := core.NewSession(core.SessionOptions{
		ID:            sid,
		Conn:          hConn,
		Cols:          cols,
		Rows:          rows,
		CellWidth:     cellW,
		CellHeight:    cellH,
		Scrollback:    sbBytes,
		NoExitMessage: true,
		LoadOptions:   s.cfg.LoadOptions,
	})
	if err != nil {
		_ = hConn.Close()
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: fmt.Sprintf("new vt session: %v", err)}
	}
	hs.session = sess

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		_ = sess.Close()
		_ = hConn.Close()
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: "pty host closing"}
	}
	if _, exists := s.sessions[sid]; exists {
		sid = s.newSessionID("")
		hs.id = sid
	}
	s.cancelIdleTimerLocked()
	s.sessions[sid] = hs
	s.mu.Unlock()

	go s.watchPTYExit(hs, ptyProc)
	s.armGraceTimer(hs)

	return CreateResult{
		SessionID:       sid,
		PID:             pid,
		Cols:            cols,
		Rows:            rows,
		ProtocolVersion: ProtocolVersion,
		BinaryHash:      s.cfg.BinaryHash,
	}, nil
}

func (s *Server) watchPTYExit(hs *hostedSession, ptyProc *core.PTY) {
	code, _ := ptyProc.Wait()
	hs.mu.Lock()
	hs.exited = true
	hs.exitCode = code
	hs.runningCmd = false
	targets := make([]*ipc.Conn, 0, len(hs.mirrors))
	for c := range hs.mirrors {
		targets = append(targets, c)
	}
	hs.mu.Unlock()
	for _, c := range targets {
		_ = s.rpc.NotifyConn(c, NotifyExit, ExitNotification{SessionID: hs.id, ExitCode: code})
	}
}

func (s *Server) notifySessionMeta(hs *hostedSession, note MetaNotification) {
	hs.mu.Lock()
	targets := make([]*ipc.Conn, 0, len(hs.mirrors))
	for c := range hs.mirrors {
		targets = append(targets, c)
	}
	hs.mu.Unlock()
	for _, c := range targets {
		_ = s.rpc.NotifyConn(c, NotifyMeta, note)
	}
}

func (s *Server) lookupSession(id string) (*hostedSession, error) {
	clean := strings.TrimSpace(id)
	if clean == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "session_id is required"}
	}
	s.mu.Lock()
	hs := s.sessions[clean]
	s.mu.Unlock()
	if hs == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("pty session %q not found", clean)}
	}
	return hs, nil
}

func (s *Server) handleAttach(ctx context.Context, raw json.RawMessage) (any, error) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidRequest, Message: "attach requires live IPC connection"}
	}
	var p AttachParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	if p.Cols > 0 && p.Rows > 0 {
		_ = hs.session.ResizePixels(p.Cols, p.Rows, p.CellWidth, p.CellHeight)
	}
	mirror, err := hs.session.NewMirror(core.MirrorOptions{
		MaxQueueBytes:  8 << 20,
		MaxQueueFrames: 256,
	})
	if err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: err.Error()}
	}

	am := &attachedMirror{
		conn:   conn,
		mirror: mirror,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}

	hs.mu.Lock()
	if hs.closed {
		hs.mu.Unlock()
		mirror.Close()
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "pty session closed"}
	}
	prev := hs.mirrors[conn]
	hs.mirrors[conn] = am
	if hs.graceTimer != nil {
		hs.graceTimer.Stop()
		hs.graceTimer = nil
	}
	cwd := hs.cwd
	title := hs.title
	runningCmd := hs.runningCmd
	liveEnv := maps.Clone(hs.liveEnv)
	exited := hs.exited
	exitCode := hs.exitCode
	hs.mu.Unlock()

	if prev != nil {
		prev.stop()
	}

	s.mu.Lock()
	set := s.connIndex[conn]
	if set == nil {
		set = make(map[string]struct{})
		s.connIndex[conn] = set
	}
	set[hs.id] = struct{}{}
	s.mu.Unlock()

	go s.pumpMirrorFrames(hs.id, am)

	dims := hs.session.Dimensions()
	var activeProcs uint32
	if hs.job != nil {
		if cnt, err := hs.job.ActiveProcessCount(); err == nil {
			activeProcs = cnt
		}
	}
	return AttachResult{
		SessionID:       hs.id,
		PID:             hs.pid,
		Cols:            dims.Cols,
		Rows:            dims.Rows,
		ProtocolVersion: ProtocolVersion,
		BinaryHash:      s.cfg.BinaryHash,
		CWD:             cwd,
		Title:           title,
		RunningCmd:      runningCmd,
		LiveEnv:         liveEnv,
		Exited:          exited,
		ExitCode:        exitCode,
		ActiveProcs:     activeProcs,
	}, nil
}

func (s *Server) pumpMirrorFrames(sessionID string, am *attachedMirror) {
	defer close(am.doneCh)
	sendFrames := func() bool {
		frames := am.mirror.DrainFrames()
		for _, f := range frames {
			if f.Due {
				continue
			}
			if !s.emitChunkedFrame(am.conn, sessionID, f) {
				return false
			}
		}
		return true
	}
	if !sendFrames() {
		return
	}
	for {
		select {
		case <-am.stopCh:
			return
		case <-am.conn.Done():
			return
		case <-am.mirror.Notify():
			if !sendFrames() {
				return
			}
		}
	}
}

func (s *Server) emitChunkedFrame(conn *ipc.Conn, sessionID string, f core.MirrorFrame) bool {
	payload := f.Payload
	if len(payload) <= MaxFrameChunkBytes {
		err := s.rpc.NotifyConn(conn, NotifyFrame, FrameNotification{
			SessionID: sessionID,
			Epoch:     f.Epoch,
			Sequence:  f.Sequence,
			Kind:      uint8(f.Kind),
			Cols:      f.Dimensions.Cols,
			Rows:      f.Dimensions.Rows,
			ChunkIdx:  0,
			ChunkCnt:  1,
			Payload:   payload,
		})
		return err == nil
	}
	total := (len(payload) + MaxFrameChunkBytes - 1) / MaxFrameChunkBytes
	for i := 0; i < total; i++ {
		start := i * MaxFrameChunkBytes
		end := min(start+MaxFrameChunkBytes, len(payload))
		err := s.rpc.NotifyConn(conn, NotifyFrame, FrameNotification{
			SessionID: sessionID,
			Epoch:     f.Epoch,
			Sequence:  f.Sequence,
			Kind:      uint8(f.Kind),
			Cols:      f.Dimensions.Cols,
			Rows:      f.Dimensions.Rows,
			ChunkIdx:  i,
			ChunkCnt:  total,
			Payload:   payload[start:end],
		})
		if err != nil {
			return false
		}
	}
	return true
}

func (s *Server) handleDetach(ctx context.Context, raw json.RawMessage) (any, error) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidRequest, Message: "detach requires live IPC connection"}
	}
	var p DetachParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	s.detachConnFromSession(conn, strings.TrimSpace(p.SessionID))
	return map[string]bool{"ok": true}, nil
}

func (s *Server) detachConnFromSession(conn *ipc.Conn, sessionID string) {
	if conn == nil || sessionID == "" {
		return
	}
	s.mu.Lock()
	hs := s.sessions[sessionID]
	if set := s.connIndex[conn]; set != nil {
		delete(set, sessionID)
		if len(set) == 0 {
			delete(s.connIndex, conn)
		}
	}
	s.mu.Unlock()
	if hs == nil {
		return
	}
	hs.mu.Lock()
	am := hs.mirrors[conn]
	delete(hs.mirrors, conn)
	remaining := len(hs.mirrors)
	closed := hs.closed
	hs.mu.Unlock()
	if am != nil {
		am.stop()
	}
	if remaining == 0 && !closed {
		s.armGraceTimer(hs)
	}
}

func (s *Server) onConnDisconnect(conn *ipc.Conn) {
	s.mu.Lock()
	set := s.connIndex[conn]
	delete(s.connIndex, conn)
	ids := make([]string, 0, len(set))
	for sid := range set {
		ids = append(ids, sid)
	}
	s.mu.Unlock()
	for _, sid := range ids {
		s.detachConnFromSession(conn, sid)
	}
}

func (s *Server) armGraceTimer(hs *hostedSession) {
	if s.cfg.GraceTimeout <= 0 || s.closed.Load() {
		return
	}
	hs.mu.Lock()
	if hs.closed || len(hs.mirrors) > 0 {
		hs.mu.Unlock()
		return
	}
	if hs.graceTimer != nil {
		hs.graceTimer.Stop()
	}
	hs.graceGen++
	gen := hs.graceGen
	hs.graceTimer = time.AfterFunc(s.cfg.GraceTimeout, func() {
		hs.mu.Lock()
		if hs.closed || hs.graceGen != gen || len(hs.mirrors) > 0 {
			hs.mu.Unlock()
			return
		}
		hs.graceTimer = nil
		hs.mu.Unlock()
		s.removeAndCloseSession(hs.id)
	})
	hs.mu.Unlock()
}

func (s *Server) handleWrite(_ context.Context, raw json.RawMessage) (any, error) {
	var p WriteParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	if len(p.Data) == 0 {
		return map[string]bool{"ok": true}, nil
	}
	if p.Priority {
		err = hs.session.SendPriority(p.Data)
	} else {
		err = hs.session.Send(p.Data)
	}
	if err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: err.Error()}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleResize(_ context.Context, raw json.RawMessage) (any, error) {
	var p ResizeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	if err := hs.session.ResizePixels(p.Cols, p.Rows, p.CellWidth, p.CellHeight); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: err.Error()}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleClose(_ context.Context, raw json.RawMessage) (any, error) {
	var p CloseParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	s.removeAndCloseSession(strings.TrimSpace(p.SessionID))
	return map[string]bool{"ok": true}, nil
}

func (s *Server) removeAndCloseSession(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	hs := s.sessions[id]
	delete(s.sessions, id)
	for conn, set := range s.connIndex {
		delete(set, id)
		if len(set) == 0 {
			delete(s.connIndex, conn)
		}
	}
	empty := len(s.sessions) == 0
	s.mu.Unlock()
	if hs != nil {
		s.closeHostedSession(hs)
	}
	if empty {
		s.scheduleIdleExit()
	}
}

func (s *Server) closeHostedSession(hs *hostedSession) {
	hs.mu.Lock()
	if hs.closed {
		hs.mu.Unlock()
		return
	}
	hs.closed = true
	if hs.graceTimer != nil {
		hs.graceTimer.Stop()
		hs.graceTimer = nil
	}
	mirrors := make([]*attachedMirror, 0, len(hs.mirrors))
	for _, am := range hs.mirrors {
		mirrors = append(mirrors, am)
	}
	clear(hs.mirrors)
	hs.mu.Unlock()

	for _, am := range mirrors {
		am.stop()
	}
	if hs.session != nil {
		_ = hs.session.Close()
	}
	if hs.conn != nil {
		_ = hs.conn.Close()
	}
}

func (s *Server) cancelIdleTimerLocked() {
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.idleGen++
}

func (s *Server) scheduleIdleExit() {
	if s.cfg.IdleTimeout <= 0 || s.cfg.OnIdleExit == nil || s.closed.Load() {
		return
	}
	s.mu.Lock()
	if len(s.sessions) > 0 {
		s.mu.Unlock()
		return
	}
	s.cancelIdleTimerLocked()
	gen := s.idleGen
	s.idleTimer = time.AfterFunc(s.cfg.IdleTimeout, func() {
		s.mu.Lock()
		shouldExit := !s.closed.Load() && s.idleGen == gen && len(s.sessions) == 0
		if shouldExit {
			s.idleTimer = nil
		}
		s.mu.Unlock()
		if shouldExit {
			s.cfg.OnIdleExit()
		}
	})
	s.mu.Unlock()
}

func (s *Server) handleStatus(_ context.Context, raw json.RawMessage) (any, error) {
	var p StatusParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	hs.mu.Lock()
	exited := hs.exited
	exitCode := hs.exitCode
	runningCmd := hs.runningCmd
	cwd := hs.cwd
	title := hs.title
	mirrors := len(hs.mirrors)
	hs.mu.Unlock()

	var activeProcs uint32
	if hs.job != nil {
		if cnt, err := hs.job.ActiveProcessCount(); err == nil {
			activeProcs = cnt
		}
	}
	return StatusResult{
		SessionID:   hs.id,
		PID:         hs.pid,
		Alive:       !exited,
		Exited:      exited,
		ExitCode:    exitCode,
		ActiveProcs: activeProcs,
		RunningCmd:  runningCmd,
		IsSSH:       hs.spec.IsSSH,
		CWD:         cwd,
		Title:       title,
		Mirrors:     mirrors,
	}, nil
}

func (s *Server) handleList(_ context.Context, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	all := make([]*hostedSession, 0, len(s.sessions))
	for _, hs := range s.sessions {
		all = append(all, hs)
	}
	s.mu.Unlock()

	out := make([]SessionSummary, 0, len(all))
	for _, hs := range all {
		hs.mu.Lock()
		summary := SessionSummary{
			SessionID:  hs.id,
			PID:        hs.pid,
			CWD:        hs.cwd,
			Title:      hs.title,
			Shell:      hs.spec.Shell,
			Host:       hs.spec.Host,
			WSLDistro:  hs.spec.WSLDistro,
			IsSSH:      hs.spec.IsSSH,
			RunningCmd: hs.runningCmd,
			Mirrors:    len(hs.mirrors),
		}
		hs.mu.Unlock()
		if hs.job != nil {
			if cnt, err := hs.job.ActiveProcessCount(); err == nil {
				summary.ActiveProcs = cnt
			}
		}
		out = append(out, summary)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return ListResult{
		ProtocolVersion: ProtocolVersion,
		BinaryHash:      s.cfg.BinaryHash,
		Sessions:        out,
	}, nil
}

func (s *Server) handleShutdown(_ context.Context, raw json.RawMessage) (any, error) {
	var p ShutdownParams
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	s.mu.Lock()
	active := len(s.sessions)
	s.mu.Unlock()
	if active > 0 && !p.Force {
		return ShutdownResult{Accepted: false, ActiveSessions: active}, nil
	}
	if s.cfg.OnIdleExit != nil {
		go s.cfg.OnIdleExit()
	}
	return ShutdownResult{Accepted: true, ActiveSessions: active}, nil
}
