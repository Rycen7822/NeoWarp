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
	"slices"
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
	defaultGraceTimeout    = 30 * time.Second
	defaultIdleTimeout     = 30 * time.Second
	defaultNotifyQueue     = 4096
	mirrorFloodPaceWindow  = 4 * time.Millisecond
	mirrorFloodDeltaBytes  = 2048
	mirrorFloodBurstBytes  = 8192
	mirrorFloodBurstWindow = 25 * time.Millisecond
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
	conn     *ipc.Conn
	mirror   *core.Mirror
	binaryV2 bool
	stopCh   chan struct{}
	doneCh   chan struct{}
	exitCh   chan int
	exitOnce sync.Once
	once     sync.Once
}

func (a *attachedMirror) signalExit(code int) {
	a.exitOnce.Do(func() {
		a.exitCh <- code
		close(a.exitCh)
	})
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

func (c *hostPTYConn) ClearScreen() error {
	return c.pty.ClearScreen()
}

func (c *hostPTYConn) Foreground() int {
	return c.pty.Foreground()
}

func (c *hostPTYConn) Pid() int {
	return c.pty.Pid()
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
	id           string
	spec         CreateParams
	pid          int
	conn         *hostPTYConn
	job          *procutil.Job
	session      *core.Session
	mu           sync.Mutex
	cwd          string
	title        string
	runningCmd   bool
	promptCount  int
	promptPhase  string
	lastExitCode *int
	liveEnv      map[string]string
	exited       bool
	exitCode     int
	closed       bool
	mirrors      map[*ipc.Conn]*attachedMirror
	graceTimer   *time.Timer
	graceGen     uint64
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
		ServerName: "neowarp-pty",
		Version:    cfg.Version,
		BinaryHash: cfg.BinaryHash,
		Features: []string{
			FeaturePTYHostV1,
			FeatureMirrorV1,
			FeatureMirrorBinaryV2,
			FeatureClearV1,
			FeatureThemeV1,
			FeatureResyncV1,
			FeaturePromptMetaV1,
			FeatureWin32InputV1,
			FeatureCompressV1,
		},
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
	s.rpc.Register(MethodClear, s.handleClear)
	s.rpc.Register(MethodSetTheme, s.handleSetTheme)
	s.rpc.Register(MethodSetScrollback, s.handleSetScrollback)
	s.rpc.Register(MethodResync, s.handleResync)
	s.rpc.Register(MethodCompress, s.handleCompress)
	s.scheduleIdleExit()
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

func cloneCreateParams(p CreateParams) CreateParams {
	p.Command = slices.Clone(p.Command)
	p.Env = slices.Clone(p.Env)
	if p.SSH != nil {
		cp := *p.SSH
		cp.ExtraArgs = slices.Clone(p.SSH.ExtraArgs)
		p.SSH = &cp
	}
	return p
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
		spec:    cloneCreateParams(p),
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
			case terminal.OSC133PromptStart:
				hs.promptPhase = "prompt"
				hs.runningCmd = false
				hs.promptCount++
			case terminal.OSC133CommandStart:
				hs.promptPhase = "input"
				hs.runningCmd = false
			case terminal.OSC133CommandExecuted:
				hs.promptPhase = "running"
				hs.runningCmd = true
			case terminal.OSC133CommandFinished:
				hs.promptPhase = "finished"
				hs.runningCmd = false
				if ev.ExitCode != nil {
					code := *ev.ExitCode
					hs.lastExitCode = &code
				}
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
			hs.mu.Lock()
			if len(env) == 0 {
				hs.liveEnv = nil
			} else {
				hs.liveEnv = maps.Clone(env)
			}
			hs.mu.Unlock()
			s.notifySessionMeta(hs, MetaNotification{
				SessionID: sid,
				Env:       maps.Clone(env),
				EnvSet:    true,
			})
		},
		OnComp: func(resp terminal.NativeCompletionResponse) {
			rCopy := resp
			s.notifySessionMeta(hs, MetaNotification{SessionID: sid, Comp: &rCopy})
		},
	}
	hConn := &hostPTYConn{
		pty:    ptyProc,
		job:    job,
		parser: shell.NewOSCParser(shell.WithHostTarget(terminal.HostTarget(p.Host))),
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
	if hs.session != nil {
		select {
		case <-hs.session.Done():
		case <-time.After(300 * time.Millisecond):
		}
	}
	hs.mu.Lock()
	hs.exited = true
	hs.exitCode = code
	hs.runningCmd = false
	mirrors := make([]*attachedMirror, 0, len(hs.mirrors))
	for _, am := range hs.mirrors {
		mirrors = append(mirrors, am)
	}
	hs.mu.Unlock()
	for _, am := range mirrors {
		am.signalExit(code)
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

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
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
		cur := hs.session.Dimensions()
		cw, ch := p.CellWidth, p.CellHeight
		if cw <= 0 {
			cw = cur.CellWidth
		}
		if ch <= 0 {
			ch = cur.CellHeight
		}
		if p.Cols != cur.Cols || p.Rows != cur.Rows || cw != cur.CellWidth || ch != cur.CellHeight {
			_ = hs.session.ResizePixels(p.Cols, p.Rows, cw, ch)
		}
	}
	mirror, err := hs.session.NewMirror(core.MirrorOptions{
		MaxQueueBytes:  4 << 20,
		MaxQueueFrames: 256,
	})
	if err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: err.Error()}
	}

	am := &attachedMirror{
		conn:     conn,
		mirror:   mirror,
		binaryV2: p.BinaryFrames,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
		exitCh:   make(chan int, 1),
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
	promptCount := hs.promptCount
	promptPhase := hs.promptPhase
	lastExitCode := cloneIntPtr(hs.lastExitCode)
	liveEnv := maps.Clone(hs.liveEnv)
	exited := hs.exited
	exitCode := hs.exitCode
	hs.mu.Unlock()

	if prev != nil {
		prev.stop()
	}
	if exited {
		am.signalExit(exitCode)
	}

	s.mu.Lock()
	set := s.connIndex[conn]
	if set == nil {
		set = make(map[string]struct{})
		s.connIndex[conn] = set
	}
	set[hs.id] = struct{}{}
	s.mu.Unlock()

	dims := hs.session.Dimensions()
	win32Input := hs.session.Win32InputMode()
	var activeProcs uint32
	if hs.job != nil {
		if cnt, err := hs.job.ActiveProcessCount(); err == nil {
			activeProcs = cnt
		}
	}

	go s.pumpMirrorFrames(hs.id, am)

	return AttachResult{
		SessionID:       hs.id,
		PID:             hs.pid,
		Cols:            dims.Cols,
		Rows:            dims.Rows,
		CellWidth:       dims.CellWidth,
		CellHeight:      dims.CellHeight,
		ProtocolVersion: ProtocolVersion,
		BinaryHash:      s.cfg.BinaryHash,
		CWD:             cwd,
		Title:           title,
		RunningCmd:      runningCmd,
		PromptCount:     promptCount,
		PromptPhase:     promptPhase,
		LastExitCode:    lastExitCode,
		Win32InputMode:  win32Input,
		LiveEnv:         liveEnv,
		Exited:          exited,
		ExitCode:        exitCode,
		ActiveProcs:     activeProcs,
	}, nil
}

func (s *Server) pumpMirrorFrames(sessionID string, am *attachedMirror) {
	defer close(am.doneCh)
	var (
		lastDeltaAt   time.Time
		burstStartAt  time.Time
		burstBytes    int
		lastDeltaSize int
		paceTimer     *time.Timer
	)
	defer func() {
		if paceTimer != nil {
			paceTimer.Stop()
		}
	}()
	exitSent := false
	emitQueued := func() bool {
		am.mirror.Enqueue()
		for {
			f, ok := am.mirror.Dequeue()
			if !ok {
				return true
			}
			if f.Due {
				continue
			}
			if !s.emitChunkedFrame(am, sessionID, f) {
				return false
			}
			if f.Kind == core.FrameDelta {
				now := time.Now()
				lastDeltaAt = now
				lastDeltaSize = len(f.Payload)
				if burstStartAt.IsZero() || now.Sub(burstStartAt) > mirrorFloodBurstWindow {
					burstStartAt = now
					burstBytes = lastDeltaSize
				} else {
					burstBytes += lastDeltaSize
				}
			}
		}
	}

	if !emitQueued() {
		return
	}
	for {
		select {
		case <-am.stopCh:
			return
		case <-am.conn.Done():
			return
		case code, ok := <-am.exitCh:
			if !ok || exitSent {
				am.exitCh = nil
				continue
			}
			exitSent = true
			am.exitCh = nil
			if !emitQueued() {
				return
			}
			_ = s.rpc.NotifyConn(am.conn, NotifyExit, ExitNotification{SessionID: sessionID, ExitCode: code})
		case <-am.mirror.Notify():
			flooding := lastDeltaSize > mirrorFloodDeltaBytes || burstBytes >= mirrorFloodBurstBytes
			if flooding && !lastDeltaAt.IsZero() {
				if wait := mirrorFloodPaceWindow - time.Since(lastDeltaAt); wait > 0 {
					if paceTimer == nil {
						paceTimer = time.NewTimer(wait)
					} else {
						paceTimer.Reset(wait)
					}
					select {
					case <-am.stopCh:
						return
					case <-am.conn.Done():
						return
					case <-paceTimer.C:
					}
				}
			}
			if !emitQueued() {
				return
			}
		}
	}
}

func (s *Server) emitChunkedFrame(am *attachedMirror, sessionID string, f core.MirrorFrame) bool {
	payload := f.Payload
	if am.binaryV2 {
		if len(payload) <= MaxFrameChunkBytes {
			raw, release := encodeBinaryFrameV2Pooled(
				sessionID, f.Epoch, f.Sequence, uint8(f.Kind),
				f.Dimensions.Cols, f.Dimensions.Rows, 0, 1, payload,
			)
			return s.rpc.NotifyConnPooled(am.conn, raw, release) == nil
		}
		total := (len(payload) + MaxFrameChunkBytes - 1) / MaxFrameChunkBytes
		for i := 0; i < total; i++ {
			start := i * MaxFrameChunkBytes
			end := min(start+MaxFrameChunkBytes, len(payload))
			raw, release := encodeBinaryFrameV2Pooled(
				sessionID, f.Epoch, f.Sequence, uint8(f.Kind),
				f.Dimensions.Cols, f.Dimensions.Rows, i, total, payload[start:end],
			)
			if s.rpc.NotifyConnPooled(am.conn, raw, release) != nil {
				return false
			}
		}
		return true
	}
	if len(payload) <= MaxFrameChunkBytes {
		err := s.rpc.NotifyConn(am.conn, NotifyFrame, FrameNotification{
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
		err := s.rpc.NotifyConn(am.conn, NotifyFrame, FrameNotification{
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
	empty := len(s.sessions) == 0
	s.mu.Unlock()
	for _, sid := range ids {
		s.detachConnFromSession(conn, sid)
	}
	if empty {
		s.scheduleIdleExit()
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

func (s *Server) handleClear(_ context.Context, raw json.RawMessage) (any, error) {
	var p ClearParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	if p.ScrollbackOnly {
		hs.session.ClearScrollback()
	} else {
		hs.session.ClearScreen()
		hs.session.ClearScrollback()
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleSetTheme(_ context.Context, raw json.RawMessage) (any, error) {
	var p ThemeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	th := &core.Theme{
		Foreground: core.RGB{R: p.Foreground.R, G: p.Foreground.G, B: p.Foreground.B},
		Background: core.RGB{R: p.Background.R, G: p.Background.G, B: p.Background.B},
	}
	if p.Cursor != nil {
		c := core.RGB{R: p.Cursor.R, G: p.Cursor.G, B: p.Cursor.B}
		th.Cursor = &c
	}
	for i := range p.Palette {
		th.Palette[i] = core.RGB{R: p.Palette[i].R, G: p.Palette[i].G, B: p.Palette[i].B}
	}
	hs.session.UseTheme(th)
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleSetScrollback(_ context.Context, raw json.RawMessage) (any, error) {
	var p SetScrollbackParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	hs.session.SetScrollbackLimit(p.Bytes)
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleResync(ctx context.Context, raw json.RawMessage) (any, error) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidRequest, Message: "resync requires live IPC connection"}
	}
	var p ResyncParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	hs.mu.Lock()
	am := hs.mirrors[conn]
	hs.mu.Unlock()
	if am == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "mirror not attached"}
	}
	am.mirror.Reset()
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleCompress(_ context.Context, raw json.RawMessage) (any, error) {
	var p CompressParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	if p.MinIdleMs > 0 {
		if last := hs.session.LastOutputAt(); !last.IsZero() && time.Since(last) < time.Duration(p.MinIdleMs)*time.Millisecond {
			return CompressResult{Compressed: false}, nil
		}
	}
	return CompressResult{Compressed: hs.session.Compress()}, nil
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
		dims := hs.session.Dimensions()
		hs.mu.Lock()
		var sshCopy *terminal.SSHSpec
		if hs.spec.SSH != nil {
			cp := *hs.spec.SSH
			cp.ExtraArgs = slices.Clone(hs.spec.SSH.ExtraArgs)
			sshCopy = &cp
		}
		summary := SessionSummary{
			SessionID:        hs.id,
			PID:              hs.pid,
			CWD:              hs.cwd,
			Title:            hs.title,
			Shell:            hs.spec.Shell,
			Host:             hs.spec.Host,
			WSLDistro:        hs.spec.WSLDistro,
			IsSSH:            hs.spec.IsSSH,
			SSH:              sshCopy,
			Command:          slices.Clone(hs.spec.Command),
			ShellIntegration: hs.spec.ShellIntegration,
			Cols:             dims.Cols,
			Rows:             dims.Rows,
			CellWidth:        dims.CellWidth,
			CellHeight:       dims.CellHeight,
			RunningCmd:       hs.runningCmd,
			PromptCount:      hs.promptCount,
			PromptPhase:      hs.promptPhase,
			LastExitCode:     cloneIntPtr(hs.lastExitCode),
			Mirrors:          len(hs.mirrors),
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
