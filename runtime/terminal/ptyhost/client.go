package ptyhost

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal/core"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

const (
	maxMirrorQueueBytes     = 4 << 20
	maxMirrorFullFrameBytes = 32 << 20
	activeProcsCacheTTL     = 2 * time.Second
	maxAutoRedialAttempts   = 3
	autoRedialDialTimeout   = 800 * time.Millisecond
)

type Client struct {
	ep              ipc.Endpoint
	cli             *ipc.Client
	binaryHash      string
	features        map[string]bool
	disableBinaryV2 atomic.Bool
	closing         atomic.Bool
	redialFn        func(ctx context.Context, ep ipc.Endpoint) (*Client, error)
	mu              sync.RWMutex
	conns           map[string]*MirrorConn
}

func Dial(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
	c := &Client{
		ep:       ep,
		features: make(map[string]bool),
		conns:    make(map[string]*MirrorConn),
	}
	cli, err := ipc.Dial(ctx, ep, ipc.ClientConfig{
		OnNotification: c.handleNotification,
		OnBinaryFrame:  c.handleBinaryFrame,
	})
	if err != nil {
		return nil, err
	}
	c.cli = cli
	if hello, herr := cli.Hello(ctx, "neowarp-desktop", ""); herr == nil {
		c.binaryHash = hello.BinaryHash
		for _, f := range hello.Features {
			c.features[f] = true
		}
	}
	go func() {
		<-cli.Done()
		c.handleDisconnect()
	}()
	return c, nil
}

func (c *Client) Endpoint() ipc.Endpoint { return c.ep }

func (c *Client) BinaryHash() string { return c.binaryHash }

func (c *Client) HasFeature(name string) bool {
	if c == nil {
		return false
	}
	return c.features[name]
}

func (c *Client) Closed() bool {
	return c == nil || c.cli == nil || c.cli.Closed()
}

func (c *Client) Close() error {
	if c == nil || c.cli == nil {
		return nil
	}
	c.closing.Store(true)
	return c.cli.Close()
}

func (c *Client) useBinaryFrames() bool {
	return c != nil && !c.disableBinaryV2.Load() && c.HasFeature(FeatureMirrorBinaryV2)
}

func (c *Client) handleBinaryFrame(body []byte) {
	fn, ok := decodeBinaryFrameV2(body)
	if !ok {
		return
	}
	if mc := c.lookup(fn.SessionID); mc != nil {
		mc.pushFrame(fn)
	}
}

func (c *Client) handleNotification(method string, raw json.RawMessage) {
	switch method {
	case NotifyFrame:
		var fn FrameNotification
		if json.Unmarshal(raw, &fn) != nil {
			return
		}
		if mc := c.lookup(fn.SessionID); mc != nil {
			mc.pushFrame(fn)
		}
	case NotifyMeta:
		var mn MetaNotification
		if json.Unmarshal(raw, &mn) != nil {
			return
		}
		if mc := c.lookup(mn.SessionID); mc != nil {
			mc.pushMeta(mn)
		}
	case NotifyExit:
		var en ExitNotification
		if json.Unmarshal(raw, &en) != nil {
			return
		}
		if mc := c.lookup(en.SessionID); mc != nil {
			mc.markExited(en.ExitCode)
		}
	}
}

func (c *Client) handleDisconnect() {
	c.mu.RLock()
	list := make([]*MirrorConn, 0, len(c.conns))
	for _, mc := range c.conns {
		list = append(list, mc)
	}
	c.mu.RUnlock()
	if len(list) == 0 {
		return
	}
	if c.closing.Load() {
		for _, mc := range list {
			mc.closeLocalReader()
		}
		return
	}
	go c.tryRecoverMirrors(list)
}

func (c *Client) tryRecoverMirrors(list []*MirrorConn) {
	live := make([]*MirrorConn, 0, len(list))
	for _, mc := range list {
		if !mc.detached.Load() && !mc.exited.Load() && !mc.closed.Load() {
			live = append(live, mc)
		}
	}
	if len(live) == 0 {
		for _, mc := range list {
			mc.closeLocalReader()
		}
		return
	}
	dialFn := c.redialFn
	if dialFn == nil {
		dialFn = Dial
	}
	backoffs := []time.Duration{50 * time.Millisecond, 150 * time.Millisecond, 300 * time.Millisecond}
	var newCli *Client
	for i := 0; i < maxAutoRedialAttempts; i++ {
		if i < len(backoffs) {
			time.Sleep(backoffs[i])
		}
		ctx, cancel := context.WithTimeout(context.Background(), autoRedialDialTimeout)
		cli, err := dialFn(ctx, c.ep)
		cancel()
		if err == nil && cli != nil && !cli.Closed() {
			newCli = cli
			break
		}
	}
	if newCli == nil {
		for _, mc := range list {
			mc.closeLocalReader()
		}
		return
	}
	for _, mc := range list {
		if mc.detached.Load() || mc.exited.Load() || mc.closed.Load() {
			mc.closeLocalReader()
			continue
		}
		if err := mc.reattachOnClient(newCli); err != nil {
			mc.closeLocalReader()
		}
	}
}

func (c *Client) lookup(sessionID string) *MirrorConn {
	c.mu.RLock()
	mc := c.conns[sessionID]
	c.mu.RUnlock()
	return mc
}

func (c *Client) register(mc *MirrorConn) {
	c.mu.Lock()
	c.conns[mc.sessionID] = mc
	c.mu.Unlock()
}

func (c *Client) unregister(sessionID string, mc *MirrorConn) {
	c.mu.Lock()
	if cur := c.conns[sessionID]; cur == mc {
		delete(c.conns, sessionID)
	}
	c.mu.Unlock()
}

func (c *Client) Create(ctx context.Context, p CreateParams) (CreateResult, error) {
	var res CreateResult
	err := c.cli.Call(ctx, MethodCreate, p, &res)
	return res, err
}

func (c *Client) Attach(
	ctx context.Context,
	p AttachParams,
	hooks terminal.ShellIntegrationHooks,
) (*MirrorConn, AttachResult, error) {
	if !p.BinaryFrames && c.useBinaryFrames() {
		p.BinaryFrames = true
	}
	mc := newMirrorConn(c, p.SessionID, hooks)
	c.register(mc)

	var res AttachResult
	if err := c.cli.Call(ctx, MethodAttach, p, &res); err != nil {
		c.unregister(p.SessionID, mc)
		mc.closeLocalReader()
		return nil, AttachResult{}, err
	}
	mc.pid = res.PID
	mc.protocolVersion = res.ProtocolVersion
	mc.binaryHash = res.BinaryHash
	if mc.binaryHash == "" {
		mc.binaryHash = c.binaryHash
	}
	mc.recordDims(res.Cols, res.Rows, res.CellWidth, res.CellHeight)
	mc.applyAttachSnapshot(res, c.HasFeature(FeaturePromptMetaV1))
	return mc, res, nil
}

func (c *Client) List(ctx context.Context) (ListResult, error) {
	var res ListResult
	err := c.cli.Call(ctx, MethodList, nil, &res)
	return res, err
}

func (c *Client) Status(ctx context.Context, sessionID string) (StatusResult, error) {
	var res StatusResult
	err := c.cli.Call(ctx, MethodStatus, StatusParams{SessionID: sessionID}, &res)
	return res, err
}

func (c *Client) Shutdown(ctx context.Context, force bool) (ShutdownResult, error) {
	var res ShutdownResult
	err := c.cli.Call(ctx, MethodShutdown, ShutdownParams{Force: force}, &res)
	return res, err
}

type readyFrame struct {
	kind    uint8
	cols    int
	rows    int
	payload []byte
}

type frameAssembly struct {
	active bool
	epoch  uint64
	seq    uint64
	kind   uint8
	cols   int
	rows   int
	total  int
	got    int
	chunks [][]byte
	bytes  int
}

func (a *frameAssembly) reset() {
	*a = frameAssembly{}
}

type MirrorConn struct {
	clientMu        sync.RWMutex
	client          *Client
	sessionID       string
	pid             int
	protocolVersion int
	binaryHash      string

	hooksMu sync.RWMutex
	hooks   terminal.ShellIntegrationHooks

	frameMu       sync.Mutex
	frameCond     *sync.Cond
	asm           frameAssembly
	ready         []readyFrame
	curPayload    []byte
	frameBytes    int
	eof           bool
	exitPending   bool
	legacyExitEOF bool
	onResize      func(cols, rows int)
	lastCols      int
	lastRows      int
	lastCellW     int
	lastCellH     int
	appliedCols   int
	appliedRows   int

	cachedProcs     atomic.Uint32
	cachedProcsAt   atomic.Int64
	procRefreshBusy atomic.Bool
	resyncInFlight  atomic.Bool

	closeLocal sync.Once
	closeOnce  sync.Once
	detached   atomic.Bool
	exited     atomic.Bool
	closed     atomic.Bool
	exitCode   int
}

func newMirrorConn(c *Client, sessionID string, hooks terminal.ShellIntegrationHooks) *MirrorConn {
	mc := &MirrorConn{
		client:    c,
		sessionID: sessionID,
		hooks:     hooks,
		exitCode:  -1,
	}
	mc.frameCond = sync.NewCond(&mc.frameMu)
	return mc
}

func (m *MirrorConn) ensureCondLocked() {
	if m.frameCond == nil {
		m.frameCond = sync.NewCond(&m.frameMu)
	}
}

func (m *MirrorConn) currentClient() *Client {
	m.clientMu.RLock()
	c := m.client
	m.clientMu.RUnlock()
	return c
}

func (m *MirrorConn) setClient(c *Client) {
	m.clientMu.Lock()
	m.client = c
	m.clientMu.Unlock()
}

func (m *MirrorConn) recordDims(cols, rows, cellW, cellH int) {
	m.frameMu.Lock()
	if cols > 0 {
		m.lastCols = cols
		m.appliedCols = cols
	}
	if rows > 0 {
		m.lastRows = rows
		m.appliedRows = rows
	}
	if cellW > 0 {
		m.lastCellW = cellW
	}
	if cellH > 0 {
		m.lastCellH = cellH
	}
	m.frameMu.Unlock()
}

func (m *MirrorConn) Dimensions() (cols, rows, cellW, cellH int) {
	m.frameMu.Lock()
	cols, rows, cellW, cellH = m.lastCols, m.lastRows, m.lastCellW, m.lastCellH
	m.frameMu.Unlock()
	return cols, rows, cellW, cellH
}

func (m *MirrorConn) SetResizeHandler(fn func(cols, rows int)) {
	m.frameMu.Lock()
	m.onResize = fn
	cols, rows := m.lastCols, m.lastRows
	changed := cols > 0 && rows > 0 && (cols != m.appliedCols || rows != m.appliedRows)
	if changed {
		m.appliedCols, m.appliedRows = cols, rows
	}
	m.frameMu.Unlock()
	if fn != nil && changed {
		fn(cols, rows)
	}
}

func (m *MirrorConn) SetMetaHooks(hooks terminal.ShellIntegrationHooks) {
	m.hooksMu.Lock()
	m.hooks = hooks
	m.hooksMu.Unlock()
}

func (m *MirrorConn) HasFeature(name string) bool {
	c := m.currentClient()
	return c != nil && c.HasFeature(name)
}

func (m *MirrorConn) reattachOnClient(newCli *Client) error {
	oldCli := m.currentClient()
	if oldCli != nil {
		oldCli.unregister(m.sessionID, m)
	}
	m.setClient(newCli)
	newCli.register(m)
	cols, rows, cw, ch := m.Dimensions()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var res AttachResult
	err := newCli.cli.Call(ctx, MethodAttach, AttachParams{
		SessionID:    m.sessionID,
		Cols:         cols,
		Rows:         rows,
		CellWidth:    cw,
		CellHeight:   ch,
		BinaryFrames: newCli.useBinaryFrames(),
	}, &res)
	if err != nil {
		newCli.unregister(m.sessionID, m)
		return err
	}
	m.applyAttachSnapshot(res, newCli.HasFeature(FeaturePromptMetaV1))
	return nil
}

func (m *MirrorConn) applyAttachSnapshot(res AttachResult, orderedExit bool) {
	m.cachedProcs.Store(res.ActiveProcs)
	m.cachedProcsAt.Store(time.Now().UnixNano())

	m.hooksMu.RLock()
	h := m.hooks
	m.hooksMu.RUnlock()
	if res.CWD != "" && h.OnOSC7 != nil {
		h.OnOSC7(terminal.OSC7Event{SessionID: m.sessionID, Path: res.CWD, Timestamp: time.Now()})
	}
	if res.Title != "" && h.OnTitle != nil {
		h.OnTitle(res.Title)
	}
	if len(res.LiveEnv) > 0 && h.OnEnv != nil {
		h.OnEnv(res.LiveEnv)
	}
	if h.OnOSC133 != nil {
		now := time.Now()
		if res.PromptCount > 0 {
			h.OnOSC133(terminal.OSC133Event{
				SessionID: m.sessionID,
				Kind:      terminal.OSC133PromptStart,
				Timestamp: now,
			})
			switch res.PromptPhase {
			case "input":
				h.OnOSC133(terminal.OSC133Event{
					SessionID: m.sessionID,
					Kind:      terminal.OSC133CommandStart,
					Timestamp: now,
				})
			case "running":
				h.OnOSC133(terminal.OSC133Event{
					SessionID: m.sessionID,
					Kind:      terminal.OSC133CommandExecuted,
					Timestamp: now,
				})
			}
		} else if res.RunningCmd {
			h.OnOSC133(terminal.OSC133Event{
				SessionID: m.sessionID,
				Kind:      terminal.OSC133CommandExecuted,
				Timestamp: now,
			})
		}
	}
	if res.Exited && !orderedExit {
		m.frameMu.Lock()
		m.legacyExitEOF = true
		m.exitCode = res.ExitCode
		m.frameMu.Unlock()
	}
}

func (m *MirrorConn) pushFrame(fn FrameNotification) {
	needResync := false
	m.frameMu.Lock()
	m.ensureCondLocked()
	if m.eof {
		m.frameMu.Unlock()
		return
	}
	if fn.Kind == uint8(core.FrameResize) {
		m.asm.reset()
		m.ready = append(m.ready, readyFrame{
			kind: fn.Kind,
			cols: fn.Cols,
			rows: fn.Rows,
		})
		m.frameCond.Signal()
		m.frameMu.Unlock()
		return
	}
	chunkCnt := fn.ChunkCnt
	if chunkCnt <= 0 {
		chunkCnt = 1
	}
	if fn.ChunkIdx < 0 || fn.ChunkIdx >= chunkCnt {
		m.asm.reset()
		m.frameMu.Unlock()
		m.requestResyncAsync()
		return
	}
	if len(fn.Payload) == 0 && chunkCnt == 1 {
		m.frameMu.Unlock()
		return
	}

	var assembled []byte
	if chunkCnt == 1 {
		m.asm.reset()
		assembled = fn.Payload
	} else {
		sameFrame := m.asm.active && m.asm.epoch == fn.Epoch && m.asm.seq == fn.Sequence && m.asm.total == chunkCnt
		if !sameFrame {
			if fn.ChunkIdx != 0 {
				m.asm.reset()
				m.frameMu.Unlock()
				m.requestResyncAsync()
				return
			}
			m.asm = frameAssembly{
				active: true,
				epoch:  fn.Epoch,
				seq:    fn.Sequence,
				kind:   fn.Kind,
				cols:   fn.Cols,
				rows:   fn.Rows,
				total:  chunkCnt,
				chunks: make([][]byte, chunkCnt),
			}
		}
		if m.asm.chunks[fn.ChunkIdx] == nil {
			cp := append([]byte(nil), fn.Payload...)
			m.asm.chunks[fn.ChunkIdx] = cp
			m.asm.got++
			m.asm.bytes += len(cp)
		}
		if m.asm.got < m.asm.total {
			m.frameMu.Unlock()
			return
		}
		assembled = make([]byte, 0, m.asm.bytes)
		for _, ch := range m.asm.chunks {
			assembled = append(assembled, ch...)
		}
		m.asm.reset()
	}

	rf := readyFrame{
		kind:    fn.Kind,
		cols:    fn.Cols,
		rows:    fn.Rows,
		payload: assembled,
	}
	needResync = m.enqueueCompleteFrameLocked(rf)
	if m.legacyExitEOF && fn.Kind == uint8(core.FrameFull) {
		m.legacyExitEOF = false
		m.exitPending = true
		m.exited.Store(true)
	}
	m.frameCond.Signal()
	m.frameMu.Unlock()

	if needResync {
		m.requestResyncAsync()
	}
}

func (m *MirrorConn) enqueueCompleteFrameLocked(rf readyFrame) (needResync bool) {
	if rf.kind == uint8(core.FrameFull) {
		var keepResize *readyFrame
		if n := len(m.ready); n > 0 && m.ready[n-1].kind == uint8(core.FrameResize) {
			last := m.ready[n-1]
			if last.cols == rf.cols && last.rows == rf.rows {
				keepResize = &last
			}
		}
		m.ready = m.ready[:0]
		m.frameBytes = 0
		if keepResize != nil {
			m.ready = append(m.ready, *keepResize)
		}
	}
	m.ready = append(m.ready, rf)
	m.frameBytes += len(rf.payload)
	if m.frameBytes <= maxMirrorQueueBytes {
		return false
	}

	if rf.kind == uint8(core.FrameFull) && len(rf.payload) <= maxMirrorFullFrameBytes {
		m.ready = []readyFrame{rf}
		m.frameBytes = len(rf.payload)
		return false
	}
	var latestResize *readyFrame
	for i := len(m.ready) - 1; i >= 0; i-- {
		if m.ready[i].kind == uint8(core.FrameResize) {
			cp := m.ready[i]
			latestResize = &cp
			break
		}
	}
	m.ready = m.ready[:0]
	m.frameBytes = 0
	if latestResize != nil {
		m.ready = append(m.ready, *latestResize)
	}
	return true
}

func (m *MirrorConn) requestResyncAsync() {
	if m.detached.Load() || m.closed.Load() || m.exited.Load() {
		return
	}
	c := m.currentClient()
	if c == nil || c.Closed() {
		return
	}
	if !m.resyncInFlight.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer m.resyncInFlight.Store(false)
		_ = m.Resync()
	}()
}

func (m *MirrorConn) pushMeta(mn MetaNotification) {
	m.hooksMu.RLock()
	h := m.hooks
	m.hooksMu.RUnlock()
	if mn.OSC7 != nil && h.OnOSC7 != nil {
		h.OnOSC7(*mn.OSC7)
	}
	if mn.OSC133 != nil && h.OnOSC133 != nil {
		h.OnOSC133(*mn.OSC133)
	}
	if mn.Title != nil && h.OnTitle != nil {
		h.OnTitle(*mn.Title)
	}
	if (mn.EnvSet || len(mn.Env) > 0) && h.OnEnv != nil {
		h.OnEnv(mn.Env)
	}
	if mn.Comp != nil && h.OnComp != nil {
		h.OnComp(*mn.Comp)
	}
}

func (m *MirrorConn) markExited(code int) {
	if m.exited.CompareAndSwap(false, true) {
		m.frameMu.Lock()
		m.ensureCondLocked()
		m.exitCode = code
		m.exitPending = true
		m.frameCond.Broadcast()
		m.frameMu.Unlock()
	}
}

func (m *MirrorConn) closeLocalReader() {
	m.closeLocal.Do(func() {
		m.frameMu.Lock()
		m.ensureCondLocked()
		m.eof = true
		m.frameCond.Broadcast()
		m.frameMu.Unlock()
	})
}

func (m *MirrorConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	m.frameMu.Lock()
	m.ensureCondLocked()
	for {
		if len(m.curPayload) > 0 {
			n := copy(p, m.curPayload)
			m.curPayload = m.curPayload[n:]
			if len(m.curPayload) == 0 {
				m.curPayload = nil
			}
			m.frameMu.Unlock()
			return n, nil
		}
		if len(m.ready) > 0 {
			rf := m.ready[0]
			m.ready[0] = readyFrame{}
			m.ready = m.ready[1:]
			if len(m.ready) == 0 {
				m.ready = nil
			}
			m.frameBytes -= len(rf.payload)
			if m.frameBytes < 0 {
				m.frameBytes = 0
			}
			if rf.kind == uint8(core.FrameResize) {
				if rf.cols > 0 && rf.rows > 0 {
					m.lastCols, m.lastRows = rf.cols, rf.rows
					fn := m.onResize
					if fn != nil {
						m.appliedCols, m.appliedRows = rf.cols, rf.rows
						m.frameMu.Unlock()
						fn(rf.cols, rf.rows)
						m.frameMu.Lock()
					}
				}
				continue
			}
			if rf.kind == uint8(core.FrameFull) && rf.cols > 0 && rf.rows > 0 &&
				(rf.cols != m.appliedCols || rf.rows != m.appliedRows) {
				m.lastCols, m.lastRows = rf.cols, rf.rows
				fn := m.onResize
				if fn != nil {
					m.appliedCols, m.appliedRows = rf.cols, rf.rows
					m.frameMu.Unlock()
					fn(rf.cols, rf.rows)
					m.frameMu.Lock()
				}
			}
			if len(rf.payload) > 0 {
				m.curPayload = rf.payload
				continue
			}
			continue
		}
		if m.eof || m.exitPending {
			m.frameMu.Unlock()
			return 0, io.EOF
		}
		m.frameCond.Wait()
	}
}

func isPriorityInput(p []byte) bool {
	if len(p) == 1 {
		switch p[0] {
		case 0x03, 0x04, 0x1a, 0x1c:
			return true
		}
		return false
	}
	return bytes.Equal(p, []byte("\x1b[99;5u")) || bytes.Equal(p, []byte("\x1b[27;5;99~"))
}

func (m *MirrorConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c := m.currentClient()
	if c == nil || c.Closed() {
		return 0, ipc.ErrClientClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := c.cli.Call(ctx, MethodWrite, WriteParams{
		SessionID: m.sessionID,
		Data:      p,
		Priority:  isPriorityInput(p),
	}, nil)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (m *MirrorConn) Resize(cols, rows int) error {
	return m.ResizePixels(cols, rows, 0, 0)
}

func (m *MirrorConn) ResizePixels(cols, rows, cellWidth, cellHeight int) error {
	c := m.currentClient()
	if c == nil || c.Closed() {
		return ipc.ErrClientClosed
	}
	m.frameMu.Lock()
	if cols > 0 {
		m.lastCols = cols
	}
	if rows > 0 {
		m.lastRows = rows
	}
	if cellWidth > 0 {
		m.lastCellW = cellWidth
	}
	if cellHeight > 0 {
		m.lastCellH = cellHeight
	}
	m.frameMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return c.cli.Call(ctx, MethodResize, ResizeParams{
		SessionID:  m.sessionID,
		Cols:       cols,
		Rows:       rows,
		CellWidth:  cellWidth,
		CellHeight: cellHeight,
	}, nil)
}

func (m *MirrorConn) Clear(scrollbackOnly bool) error {
	c := m.currentClient()
	if c == nil || c.Closed() {
		return ipc.ErrClientClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return c.cli.Call(ctx, MethodClear, ClearParams{
		SessionID:      m.sessionID,
		ScrollbackOnly: scrollbackOnly,
	}, nil)
}

func (m *MirrorConn) SetTheme(th core.Theme) error {
	c := m.currentClient()
	if c == nil || c.Closed() {
		return ipc.ErrClientClosed
	}
	p := ThemeParams{
		SessionID:  m.sessionID,
		Foreground: ThemeRGB{R: th.Foreground.R, G: th.Foreground.G, B: th.Foreground.B},
		Background: ThemeRGB{R: th.Background.R, G: th.Background.G, B: th.Background.B},
	}
	if th.Cursor != nil {
		cur := ThemeRGB{R: th.Cursor.R, G: th.Cursor.G, B: th.Cursor.B}
		p.Cursor = &cur
	}
	for i := range th.Palette {
		p.Palette[i] = ThemeRGB{R: th.Palette[i].R, G: th.Palette[i].G, B: th.Palette[i].B}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return c.cli.Call(ctx, MethodSetTheme, p, nil)
}

func (m *MirrorConn) SetScrollbackLimit(bytes int) error {
	c := m.currentClient()
	if c == nil || c.Closed() {
		return ipc.ErrClientClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return c.cli.Call(ctx, MethodSetScrollback, SetScrollbackParams{
		SessionID: m.sessionID,
		Bytes:     bytes,
	}, nil)
}

func (m *MirrorConn) Resync() error {
	c := m.currentClient()
	if c == nil || c.Closed() {
		return ipc.ErrClientClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return c.cli.Call(ctx, MethodResync, ResyncParams{SessionID: m.sessionID}, nil)
}

func (m *MirrorConn) Compress(minIdle time.Duration) error {
	c := m.currentClient()
	if c == nil || c.Closed() || !c.HasFeature(FeatureCompressV1) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := c.cli.Call(ctx, MethodCompress, CompressParams{
		SessionID: m.sessionID,
		MinIdleMs: minIdle.Milliseconds(),
	}, nil)
	if err != nil {
		if rpcErr, ok := err.(*rpcv1.Error); ok && rpcErr.Code == rpcv1.CodeMethodNotFound {
			return nil
		}
	}
	return err
}

func (m *MirrorConn) Detach() error {
	if !m.detached.CompareAndSwap(false, true) {
		return nil
	}
	c := m.currentClient()
	if c != nil {
		c.unregister(m.sessionID, m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var err error
	if c != nil && !c.Closed() {
		err = c.cli.Call(ctx, MethodDetach, DetachParams{SessionID: m.sessionID}, nil)
	}
	m.closeLocalReader()
	return err
}

func (m *MirrorConn) Close() error {
	var err error
	m.closeOnce.Do(func() {
		m.closed.Store(true)
		c := m.currentClient()
		if c != nil {
			c.unregister(m.sessionID, m)
		}
		if !m.detached.Load() && c != nil && !c.Closed() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err = c.cli.Call(ctx, MethodClose, CloseParams{SessionID: m.sessionID}, nil)
		}
		m.closeLocalReader()
	})
	return err
}

func (m *MirrorConn) Pid() int { return m.pid }

func (m *MirrorConn) Alive() bool {
	c := m.currentClient()
	return m != nil && c != nil && !c.Closed() && !m.detached.Load() && !m.exited.Load()
}

func (m *MirrorConn) ActiveProcessCount() (uint32, error) {
	c := m.currentClient()
	if c == nil || c.Closed() {
		return 0, ipc.ErrClientClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	st, err := c.Status(ctx, m.sessionID)
	if err != nil {
		return 0, err
	}
	m.cachedProcs.Store(st.ActiveProcs)
	m.cachedProcsAt.Store(time.Now().UnixNano())
	return st.ActiveProcs, nil
}

// CachedActiveProcessCount returns the cached process count without blocking and refreshes asynchronously.
func (m *MirrorConn) CachedActiveProcessCount() uint32 {
	if m == nil {
		return 0
	}
	cnt := m.cachedProcs.Load()
	last := m.cachedProcsAt.Load()
	if !m.detached.Load() && !m.closed.Load() && !m.exited.Load() &&
		(last == 0 || time.Since(time.Unix(0, last)) >= activeProcsCacheTTL) &&
		m.procRefreshBusy.CompareAndSwap(false, true) {
		go func() {
			defer m.procRefreshBusy.Store(false)
			_, _ = m.ActiveProcessCount()
		}()
	}
	return cnt
}

func (m *MirrorConn) HostRef() HostRef {
	c := m.currentClient()
	var ep ipc.Endpoint
	if c != nil {
		ep = c.Endpoint()
	}
	return HostRef{
		Endpoint:        ep,
		SessionID:       m.sessionID,
		ProtocolVersion: m.protocolVersion,
		BinaryHash:      m.binaryHash,
	}
}
