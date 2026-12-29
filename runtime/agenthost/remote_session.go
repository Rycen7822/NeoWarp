package agenthost

import (
	"context"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
)

var (
	_ adapters.LiveSession   = (*RemoteSession)(nil)
	_ adapters.CommandLister = (*RemoteSession)(nil)
	_ adapters.ModelLister   = (*RemoteSession)(nil)
	_ adapters.Compactor     = (*RemoteSession)(nil)
	_ adapters.TitleSetter   = (*RemoteSession)(nil)
	_ Reverter               = (*RemoteSession)(nil)
	_ ModelSetter            = (*RemoteSession)(nil)
	_ ModeSetter             = (*RemoteSession)(nil)
	_ PlanModeSetter         = (*RemoteSession)(nil)
	_ ReasoningSetter        = (*RemoteSession)(nil)
	_ TitleSetter            = (*RemoteSession)(nil)
)

// SessionHooks defines client-side callbacks wired into a RemoteSession.
type SessionHooks struct {
	OnEvent          func(adapters.SessionEvent)
	OnInboundRequest func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
	OnInboundNotify  func(adapters.InboundRequest)
	OnClosed         func(reason string)
}

// RemoteSession bridges a hosted neowarp-agent session to adapters.LiveSession
// and optional capability interfaces while supporting lossless detach/reattach.
type RemoteSession struct {
	client          *Client
	hostedID        string
	sessionKey      string
	provider        string
	protocolVersion int
	binaryHash      string
	capabilities    SessionCapabilities

	hooksMu sync.RWMutex
	hooks   SessionHooks

	metaMu            sync.RWMutex
	providerSessionID string

	lastSeq atomic.Uint64

	evMu         sync.Mutex
	evCond       *sync.Cond
	attaching    bool
	liveStash    []BufferedEvent
	inboundStash []adapters.InboundRequest
	evQueue      []BufferedEvent
	evDrain      []BufferedEvent
	evHead       int
	evStopped    bool
	evDone       chan struct{}

	inMu          sync.Mutex
	inboundCtx    context.Context
	inboundCancel context.CancelFunc
	seenInbound   map[string]adapters.InboundRequest
	inboundWG     sync.WaitGroup

	lossGuard  adapters.LossGuard
	detached   atomic.Bool
	closed     atomic.Bool
	closeOnce  sync.Once
	detachOnce sync.Once
	stopOnce   sync.Once
}

func newRemoteSession(c *Client, hostedID string, afterSeq uint64, hooks SessionHooks) *RemoteSession {
	inCtx, inCancel := context.WithCancel(context.Background())
	rs := &RemoteSession{
		client:        c,
		hostedID:      hostedID,
		hooks:         hooks,
		attaching:     true,
		evDone:        make(chan struct{}),
		inboundCtx:    inCtx,
		inboundCancel: inCancel,
		seenInbound:   make(map[string]adapters.InboundRequest),
	}
	rs.lastSeq.Store(afterSeq)
	rs.evCond = sync.NewCond(&rs.evMu)
	return rs
}

func (r *RemoteSession) finishAttach(afterSeq uint64, res AttachResult) {
	r.sessionKey = res.SessionKey
	r.provider = res.Provider
	r.protocolVersion = res.ProtocolVersion
	r.binaryHash = res.BinaryHash
	r.capabilities = res.Capabilities
	if strings.TrimSpace(res.ProviderSessionID) != "" {
		r.metaMu.Lock()
		r.providerSessionID = strings.TrimSpace(res.ProviderSessionID)
		r.metaMu.Unlock()
	}

	r.evMu.Lock()
	if r.evStopped {
		r.evMu.Unlock()
		return
	}
	var highSeq uint64
	if afterSeq > 0 {
		highSeq = afterSeq
	}
	if len(r.liveStash) == 0 && len(res.Events) > 0 {
		monotonic := true
		prev := highSeq
		for i := range res.Events {
			seq := res.Events[i].Seq
			if seq <= prev {
				monotonic = false
				break
			}
			prev = seq
		}
		if monotonic {
			r.evQueue = make([]BufferedEvent, len(res.Events))
			copy(r.evQueue, res.Events)
		} else {
			merged := make([]BufferedEvent, len(res.Events))
			copy(merged, res.Events)
			sort.Slice(merged, func(i, j int) bool { return merged[i].Seq < merged[j].Seq })
			r.evQueue = make([]BufferedEvent, 0, len(merged))
			for _, ev := range merged {
				if ev.Seq <= highSeq {
					continue
				}
				highSeq = ev.Seq
				r.evQueue = append(r.evQueue, ev)
			}
		}
	} else if len(res.Events) > 0 || len(r.liveStash) > 0 {
		merged := make([]BufferedEvent, 0, len(res.Events)+len(r.liveStash))
		merged = append(merged, res.Events...)
		merged = append(merged, r.liveStash...)
		r.liveStash = nil
		if len(merged) > 1 {
			sort.Slice(merged, func(i, j int) bool { return merged[i].Seq < merged[j].Seq })
		}
		r.evQueue = make([]BufferedEvent, 0, len(merged))
		for _, ev := range merged {
			if ev.Seq <= highSeq {
				continue
			}
			highSeq = ev.Seq
			r.evQueue = append(r.evQueue, ev)
		}
	}
	if len(r.evQueue) == 0 && res.LastSeq > r.lastSeq.Load() && afterSeq >= res.LastSeq {
		r.lastSeq.Store(res.LastSeq)
	}
	stashedInbound := r.inboundStash
	r.inboundStash = nil
	r.attaching = false
	r.evMu.Unlock()

	go r.runEventLoop()

	for _, req := range res.PendingInbound {
		r.dispatchInbound(req)
	}
	for _, req := range stashedInbound {
		r.dispatchInbound(req)
	}
}

func (r *RemoteSession) runEventLoop() {
	defer close(r.evDone)
	var lastSID string
	for {
		r.evMu.Lock()
		for r.evHead >= len(r.evQueue) && !r.evStopped {
			r.evCond.Wait()
		}
		if r.evStopped {
			r.evMu.Unlock()
			return
		}
		avail := len(r.evQueue) - r.evHead
		if avail == 1 {
			item := r.evQueue[r.evHead]
			r.evQueue[r.evHead] = BufferedEvent{}
			r.evHead++
			if cap(r.evQueue) > 256 {
				r.evQueue = nil
			} else {
				r.evQueue = r.evQueue[:0]
			}
			r.evHead = 0
			r.evMu.Unlock()
			r.deliverEvent(item, &lastSID)
			continue
		}
		batch := r.evQueue[r.evHead:]
		r.evQueue = r.evDrain[:0]
		r.evDrain = nil
		r.evHead = 0
		r.evMu.Unlock()

		for i := range batch {
			if r.detached.Load() || r.closed.Load() {
				break
			}
			r.deliverEvent(batch[i], &lastSID)
			batch[i] = BufferedEvent{}
		}
		if cap(batch) <= 512 {
			r.evMu.Lock()
			if r.evDrain == nil {
				r.evDrain = batch[:0]
			}
			r.evMu.Unlock()
		}
	}
}

func (r *RemoteSession) deliverEvent(item BufferedEvent, lastSID *string) {
	if item.Seq > 0 && item.Seq <= r.lastSeq.Load() {
		return
	}
	if sid := strings.TrimSpace(item.Event.SessionID); sid != "" && sid != *lastSID {
		r.metaMu.Lock()
		r.providerSessionID = sid
		r.metaMu.Unlock()
		*lastSID = sid
	}
	r.hooksMu.RLock()
	onEvent := r.hooks.OnEvent
	r.hooksMu.RUnlock()
	if onEvent != nil {
		onEvent(item.Event)
	}
	if item.Seq > 0 {
		r.lastSeq.Store(item.Seq)
	}
}

func (r *RemoteSession) enqueueEvent(ev BufferedEvent) {
	r.evMu.Lock()
	if r.evStopped {
		r.evMu.Unlock()
		return
	}
	if r.attaching {
		r.liveStash = append(r.liveStash, ev)
		r.evMu.Unlock()
		return
	}
	wasEmpty := r.evHead >= len(r.evQueue)
	r.evQueue = append(r.evQueue, ev)
	if wasEmpty {
		r.evCond.Signal()
	}
	r.evMu.Unlock()
}

func (r *RemoteSession) enqueueInbound(req adapters.InboundRequest) {
	r.evMu.Lock()
	if r.evStopped {
		r.evMu.Unlock()
		return
	}
	if r.attaching {
		r.inboundStash = append(r.inboundStash, req)
		r.evMu.Unlock()
		return
	}
	r.evMu.Unlock()
	r.dispatchInbound(req)
}

func (r *RemoteSession) dispatchInbound(req adapters.InboundRequest) {
	if r.detached.Load() || r.closed.Load() {
		return
	}
	reqID := strings.TrimSpace(req.RequestID)
	r.inMu.Lock()
	if reqID != "" {
		if _, dup := r.seenInbound[reqID]; dup {
			r.inMu.Unlock()
			return
		}
		r.seenInbound[reqID] = req
	}
	inCtx := r.inboundCtx
	r.inMu.Unlock()

	r.hooksMu.RLock()
	onNotify := r.hooks.OnInboundNotify
	onReq := r.hooks.OnInboundRequest
	r.hooksMu.RUnlock()

	if onNotify != nil {
		onNotify(req)
	}
	if onReq == nil {
		return
	}

	r.inboundWG.Add(1)
	go func() {
		defer r.inboundWG.Done()
		decision, err := onReq(inCtx, req)
		if r.detached.Load() || r.closed.Load() || inCtx.Err() != nil {
			return
		}
		r.inMu.Lock()
		delete(r.seenInbound, reqID)
		r.inMu.Unlock()

		respCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p := RespondInboundParams{
			HostedID:  r.hostedID,
			RequestID: reqID,
			Decision:  decision,
		}
		if err != nil {
			p.Error = err.Error()
		}
		_ = r.client.RespondInbound(respCtx, p)
	}()
}

func (r *RemoteSession) handleRemoteClosed(reason string) {
	r.lossGuard.MarkClosing()
	r.closed.Store(true)
	r.stopLocal()
	r.hooksMu.RLock()
	onClosed := r.hooks.OnClosed
	r.hooksMu.RUnlock()
	if onClosed != nil {
		onClosed(reason)
	}
}

func (r *RemoteSession) handleTransportLost() {
	if r.detached.Load() || r.closed.Load() {
		return
	}
	r.closed.Store(true)
	r.hooksMu.RLock()
	onEvent := r.hooks.OnEvent
	onClosed := r.hooks.OnClosed
	r.hooksMu.RUnlock()
	r.stopLocal()
	r.lossGuard.EmitLost(onEvent, r.SessionID(), "agent host connection lost")
	if onClosed != nil {
		onClosed("transport_lost")
	}
}

func (r *RemoteSession) markDetachedLocally() {
	r.detached.Store(true)
	r.lossGuard.MarkClosing()
	r.stopLocal()
}

func (r *RemoteSession) stopLocal() {
	r.stopOnce.Do(func() {
		if r.inboundCancel != nil {
			r.inboundCancel()
		}
		r.evMu.Lock()
		wasAttaching := r.attaching
		r.evStopped = true
		r.evCond.Broadcast()
		r.evMu.Unlock()
		if !wasAttaching {
			<-r.evDone
		} else {
			close(r.evDone)
		}
	})
}

func (r *RemoteSession) HostedID() string { return r.hostedID }

func (r *RemoteSession) SessionKey() string { return r.sessionKey }

func (r *RemoteSession) Provider() string { return r.provider }

func (r *RemoteSession) Endpoint() ipc.Endpoint {
	if r == nil || r.client == nil {
		return ipc.Endpoint{}
	}
	return r.client.Endpoint()
}

func (r *RemoteSession) LastSeq() uint64 {
	if r == nil {
		return 0
	}
	return r.lastSeq.Load()
}

func (r *RemoteSession) Capabilities() SessionCapabilities { return r.capabilities }

func (r *RemoteSession) HostRef() HostRef {
	return HostRef{
		Endpoint:        r.Endpoint(),
		HostedID:        r.hostedID,
		SessionKey:      r.sessionKey,
		Provider:        r.provider,
		ProtocolVersion: r.protocolVersion,
		BinaryHash:      r.binaryHash,
	}
}

func (r *RemoteSession) SetHooks(hooks SessionHooks) {
	r.hooksMu.Lock()
	r.hooks = hooks
	r.hooksMu.Unlock()
}

func (r *RemoteSession) PendingInbound() []adapters.InboundRequest {
	r.inMu.Lock()
	defer r.inMu.Unlock()
	out := make([]adapters.InboundRequest, 0, len(r.seenInbound))
	for _, req := range r.seenInbound {
		out = append(out, req)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RequestID < out[j].RequestID })
	return out
}

func (r *RemoteSession) SessionID() string {
	r.metaMu.RLock()
	id := r.providerSessionID
	r.metaMu.RUnlock()
	return id
}

func (r *RemoteSession) activeClient() (*Client, error) {
	if r == nil {
		return nil, ErrSessionClosed
	}
	if r.detached.Load() {
		return nil, ErrSessionDetached
	}
	if r.closed.Load() {
		return nil, ErrSessionClosed
	}
	if r.client == nil || r.client.Closed() {
		return nil, adapters.ErrTransportClosed
	}
	return r.client, nil
}

func (r *RemoteSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.Send(ctx, r.hostedID, req)
}

func (r *RemoteSession) Interrupt(ctx context.Context) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.Interrupt(ctx, r.hostedID)
}

func (r *RemoteSession) SetModel(ctx context.Context, model, effort string) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.SetModel(ctx, r.hostedID, model, effort)
}

func (r *RemoteSession) SetPermissionMode(ctx context.Context, mode adapters.PermissionMode) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.SetMode(ctx, r.hostedID, mode)
}

func (r *RemoteSession) SetMode(ctx context.Context, mode string) error {
	return r.SetPermissionMode(ctx, adapters.PermissionMode(mode))
}

func (r *RemoteSession) SetPlanMode(ctx context.Context, enabled bool) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.SetPlanMode(ctx, r.hostedID, enabled)
}

func (r *RemoteSession) SetReasoning(ctx context.Context, effort string) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.SetReasoning(ctx, r.hostedID, effort)
}

func (r *RemoteSession) SetTitle(ctx context.Context, title string) error {
	if !r.Capabilities().TitleSetter {
		return adapters.ErrTitleSyncUnsupported
	}
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.SetTitle(ctx, r.hostedID, title)
}

func (r *RemoteSession) Compact(ctx context.Context, instructions string) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.Compact(ctx, r.hostedID, instructions)
}

func (r *RemoteSession) ListCommands(ctx context.Context) ([]adapters.SlashCommand, error) {
	cli, err := r.activeClient()
	if err != nil {
		return nil, err
	}
	return cli.ListCommands(ctx, r.hostedID)
}

func (r *RemoteSession) ListModels(ctx context.Context) ([]catalog.ModelInfo, error) {
	if !r.Capabilities().ModelLister {
		return nil, nil
	}
	cli, err := r.activeClient()
	if err != nil {
		return nil, err
	}
	return cli.ListModels(ctx, r.hostedID)
}

func (r *RemoteSession) Revert(ctx context.Context, turnID string) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	return cli.Revert(ctx, r.hostedID, turnID)
}

func (r *RemoteSession) RespondInbound(
	ctx context.Context,
	requestID string,
	decision adapters.InboundDecision,
) error {
	cli, err := r.activeClient()
	if err != nil {
		return err
	}
	r.inMu.Lock()
	delete(r.seenInbound, strings.TrimSpace(requestID))
	r.inMu.Unlock()
	return cli.RespondInbound(ctx, RespondInboundParams{
		HostedID:  r.hostedID,
		RequestID: requestID,
		Decision:  decision,
	})
}

// Detach disconnects this client handle without closing the hosted CLI session
// or interrupting running turns, compaction, or pending inbound approvals.
func (r *RemoteSession) Detach() error {
	var err error
	r.detachOnce.Do(func() {
		r.detached.Store(true)
		r.lossGuard.MarkClosing()
		if r.client != nil {
			r.client.unregister(r.hostedID, r)
		}
		r.stopLocal()
		if r.client != nil && !r.client.Closed() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err = r.client.Detach(ctx, r.hostedID)
		}
	})
	return err
}

// Close tears down the remote hosted CLI session unless Detach was called first.
func (r *RemoteSession) Close(ctx context.Context) error {
	var err error
	r.closeOnce.Do(func() {
		r.closed.Store(true)
		r.lossGuard.MarkClosing()
		if r.client != nil {
			r.client.unregister(r.hostedID, r)
		}
		r.stopLocal()
		if !r.detached.Load() && r.client != nil && !r.client.Closed() {
			if ctx == nil {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
			}
			err = r.client.CloseSession(ctx, r.hostedID)
		}
	})
	return err
}
