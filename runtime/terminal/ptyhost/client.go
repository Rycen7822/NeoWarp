package ptyhost

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

type Client struct {
	ep         ipc.Endpoint
	cli        *ipc.Client
	binaryHash string
	mu         sync.RWMutex
	conns      map[string]*MirrorConn
}

func Dial(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
	c := &Client{
		ep:    ep,
		conns: make(map[string]*MirrorConn),
	}
	cli, err := ipc.Dial(ctx, ep, ipc.ClientConfig{
		OnNotification: c.handleNotification,
	})
	if err != nil {
		return nil, err
	}
	c.cli = cli
	go func() {
		<-cli.Done()
		c.handleDisconnect(nil)
	}()
	if hello, herr := cli.Hello(ctx, "neowarp-desktop", ""); herr == nil {
		c.binaryHash = hello.BinaryHash
	}
	return c, nil
}

func (c *Client) Endpoint() ipc.Endpoint { return c.ep }

func (c *Client) BinaryHash() string { return c.binaryHash }

func (c *Client) Closed() bool {
	return c == nil || c.cli == nil || c.cli.Closed()
}

func (c *Client) Close() error {
	if c == nil || c.cli == nil {
		return nil
	}
	return c.cli.Close()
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

func (c *Client) handleDisconnect(_ error) {
	c.mu.RLock()
	list := make([]*MirrorConn, 0, len(c.conns))
	for _, mc := range c.conns {
		list = append(list, mc)
	}
	c.mu.RUnlock()
	for _, mc := range list {
		mc.closeLocalReader()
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

const maxMirrorQueueBytes = 16 << 20

func (c *Client) Attach(
	ctx context.Context,
	p AttachParams,
	hooks terminal.ShellIntegrationHooks,
) (*MirrorConn, AttachResult, error) {
	pr, pw := io.Pipe()
	mc := &MirrorConn{
		client:    c,
		sessionID: p.SessionID,
		pr:        pr,
		pw:        pw,
		hooks:     hooks,
		frameWake: make(chan struct{}, 1),
		stopCh:    make(chan struct{}),
		exitCode:  -1,
	}
	go mc.runWriter()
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
	mc.applyAttachSnapshot(res)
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

type MirrorConn struct {
	client          *Client
	sessionID       string
	pid             int
	protocolVersion int
	binaryHash      string

	pr *io.PipeReader
	pw *io.PipeWriter

	hooksMu sync.RWMutex
	hooks   terminal.ShellIntegrationHooks

	frameMu    sync.Mutex
	frameQueue [][]byte
	frameBytes int
	frameWake  chan struct{}
	stopCh     chan struct{}
	closeLocal sync.Once
	closeOnce  sync.Once
	detached   atomic.Bool
	exited     atomic.Bool
	exitCode   int
}

func (m *MirrorConn) SetMetaHooks(hooks terminal.ShellIntegrationHooks) {
	m.hooksMu.Lock()
	m.hooks = hooks
	m.hooksMu.Unlock()
}

func (m *MirrorConn) applyAttachSnapshot(res AttachResult) {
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
	if res.RunningCmd && h.OnOSC133 != nil {
		h.OnOSC133(terminal.OSC133Event{
			SessionID: m.sessionID,
			Kind:      terminal.OSC133CommandExecuted,
			Timestamp: time.Now(),
		})
	}
	if res.Exited {
		m.markExited(res.ExitCode)
	}
}

func (m *MirrorConn) runWriter() {
	defer func() { _ = m.pw.Close() }()
	for {
		for {
			m.frameMu.Lock()
			if len(m.frameQueue) == 0 {
				m.frameMu.Unlock()
				break
			}
			batch := m.frameQueue
			m.frameQueue = nil
			m.frameBytes = 0
			m.frameMu.Unlock()

			for _, data := range batch {
				if len(data) == 0 {
					continue
				}
				if _, err := m.pw.Write(data); err != nil {
					return
				}
			}
		}
		select {
		case <-m.stopCh:
			return
		case <-m.frameWake:
		}
	}
}

func (m *MirrorConn) pushFrame(fn FrameNotification) {
	if len(fn.Payload) == 0 {
		return
	}
	select {
	case <-m.stopCh:
		return
	default:
	}
	cp := append([]byte(nil), fn.Payload...)
	m.frameMu.Lock()
	m.frameQueue = append(m.frameQueue, cp)
	m.frameBytes += len(cp)
	for m.frameBytes > maxMirrorQueueBytes && len(m.frameQueue) > 1 {
		m.frameBytes -= len(m.frameQueue[0])
		m.frameQueue[0] = nil
		m.frameQueue = m.frameQueue[1:]
	}
	m.frameMu.Unlock()
	select {
	case m.frameWake <- struct{}{}:
	default:
	}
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
	if len(mn.Env) > 0 && h.OnEnv != nil {
		h.OnEnv(mn.Env)
	}
	if mn.Comp != nil && h.OnComp != nil {
		h.OnComp(*mn.Comp)
	}
}

func (m *MirrorConn) markExited(code int) {
	if m.exited.CompareAndSwap(false, true) {
		m.exitCode = code
		m.closeLocalReader()
	}
}

func (m *MirrorConn) closeLocalReader() {
	m.closeLocal.Do(func() {
		close(m.stopCh)
		_ = m.pw.Close()
	})
}

func (m *MirrorConn) Read(p []byte) (int, error) {
	return m.pr.Read(p)
}

func (m *MirrorConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	priority := len(p) == 1 && (p[0] == 0x03 || p[0] == 0x04)
	err := m.client.cli.Call(ctx, MethodWrite, WriteParams{
		SessionID: m.sessionID,
		Data:      p,
		Priority:  priority,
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return m.client.cli.Call(ctx, MethodResize, ResizeParams{
		SessionID:  m.sessionID,
		Cols:       cols,
		Rows:       rows,
		CellWidth:  cellWidth,
		CellHeight: cellHeight,
	}, nil)
}

func (m *MirrorConn) Detach() error {
	if !m.detached.CompareAndSwap(false, true) {
		return nil
	}
	m.client.unregister(m.sessionID, m)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var err error
	if !m.client.Closed() {
		err = m.client.cli.Call(ctx, MethodDetach, DetachParams{SessionID: m.sessionID}, nil)
	}
	m.closeLocalReader()
	return err
}

func (m *MirrorConn) Close() error {
	var err error
	m.closeOnce.Do(func() {
		m.client.unregister(m.sessionID, m)
		if !m.detached.Load() && !m.client.Closed() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err = m.client.cli.Call(ctx, MethodClose, CloseParams{SessionID: m.sessionID}, nil)
		}
		m.closeLocalReader()
		_ = m.pr.Close()
	})
	return err
}

func (m *MirrorConn) Pid() int { return m.pid }

func (m *MirrorConn) Alive() bool {
	return m != nil && !m.client.Closed() && !m.detached.Load() && !m.exited.Load()
}

func (m *MirrorConn) ActiveProcessCount() (uint32, error) {
	if m.client.Closed() {
		return 0, ipc.ErrClientClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	st, err := m.client.Status(ctx, m.sessionID)
	if err != nil {
		return 0, err
	}
	return st.ActiveProcs, nil
}

func (m *MirrorConn) HostRef() HostRef {
	return HostRef{
		Endpoint:        m.client.Endpoint(),
		SessionID:       m.sessionID,
		ProtocolVersion: m.protocolVersion,
		BinaryHash:      m.binaryHash,
	}
}
