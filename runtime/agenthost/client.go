package agenthost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var seqKeyBytes = []byte(`"seq":`)

type bufferedEventList []BufferedEvent

func (l *bufferedEventList) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*l = nil
		return nil
	}
	if est := bytes.Count(data, seqKeyBytes); est > 0 {
		*l = make([]BufferedEvent, 0, est)
	}
	return json.Unmarshal(data, (*[]BufferedEvent)(l))
}

type attachResultDecode struct {
	HostedID          string                    `json:"hosted_id"`
	SessionKey        string                    `json:"session_key"`
	Provider          string                    `json:"provider"`
	ProviderSessionID string                    `json:"provider_session_id,omitempty"`
	LastSeq           uint64                    `json:"last_seq"`
	OldestSeq         uint64                    `json:"oldest_seq,omitempty"`
	Busy              bool                      `json:"busy"`
	RingTruncated     bool                      `json:"ring_truncated,omitempty"`
	HasMore           bool                      `json:"has_more,omitempty"`
	NextAfterSeq      uint64                    `json:"next_after_seq,omitempty"`
	Events            bufferedEventList         `json:"events,omitempty"`
	PendingInbound    []adapters.InboundRequest `json:"pending_inbound,omitempty"`
	Capabilities      SessionCapabilities       `json:"capabilities"`
	ProtocolVersion   int                       `json:"protocol_version"`
	BinaryHash        string                    `json:"binary_hash,omitempty"`
}

func (d attachResultDecode) toAttachResult() AttachResult {
	return AttachResult{
		HostedID:          d.HostedID,
		SessionKey:        d.SessionKey,
		Provider:          d.Provider,
		ProviderSessionID: d.ProviderSessionID,
		LastSeq:           d.LastSeq,
		OldestSeq:         d.OldestSeq,
		Busy:              d.Busy,
		RingTruncated:     d.RingTruncated,
		HasMore:           d.HasMore,
		NextAfterSeq:      d.NextAfterSeq,
		Events:            []BufferedEvent(d.Events),
		PendingInbound:    d.PendingInbound,
		Capabilities:      d.Capabilities,
		ProtocolVersion:   d.ProtocolVersion,
		BinaryHash:        d.BinaryHash,
	}
}

// Client is a full-duplex JSON-RPC 2.0 client connected to a neowarp-agent host.
type Client struct {
	ep          ipc.Endpoint
	cli         *ipc.Client
	version     string
	binaryHash  string
	features    map[string]bool
	closing     atomic.Bool
	noteScratch EventNotification

	mu       sync.RWMutex
	sessions map[string]*RemoteSession
}

// Dial connects to a neowarp-agent IPC endpoint and completes the rpc.hello handshake.
func Dial(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
	c := &Client{
		ep:       ep,
		features: make(map[string]bool),
		sessions: make(map[string]*RemoteSession),
	}
	cli, err := ipc.Dial(ctx, ep, ipc.ClientConfig{
		OnNotification: c.handleNotification,
	})
	if err != nil {
		return nil, err
	}
	c.cli = cli
	if hello, herr := cli.Hello(ctx, "neowarp-agent-client", ""); herr == nil {
		c.version = hello.Version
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

func (c *Client) Version() string { return c.version }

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

func (c *Client) Done() <-chan struct{} {
	if c == nil || c.cli == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return c.cli.Done()
}

// Close terminates the IPC transport without closing remote hosted sessions.
func (c *Client) Close() error {
	if c == nil || c.cli == nil {
		return nil
	}
	c.closing.Store(true)
	c.mu.RLock()
	list := make([]*RemoteSession, 0, len(c.sessions))
	for _, rs := range c.sessions {
		list = append(list, rs)
	}
	c.mu.RUnlock()
	for _, rs := range list {
		rs.markDetachedLocally()
	}
	return c.cli.Close()
}

func (c *Client) lookup(hostedID string) *RemoteSession {
	c.mu.RLock()
	rs := c.sessions[hostedID]
	c.mu.RUnlock()
	return rs
}

func (c *Client) register(rs *RemoteSession) {
	c.mu.Lock()
	c.sessions[rs.hostedID] = rs
	c.mu.Unlock()
}

func (c *Client) unregister(hostedID string, rs *RemoteSession) {
	c.mu.Lock()
	if cur := c.sessions[hostedID]; cur == rs {
		delete(c.sessions, hostedID)
	}
	c.mu.Unlock()
}

func (c *Client) handleNotification(method string, raw json.RawMessage) {
	switch method {
	case NotifyEvent:
		c.noteScratch = EventNotification{}
		if json.Unmarshal(raw, &c.noteScratch) != nil {
			return
		}
		if rs := c.lookup(c.noteScratch.HostedID); rs != nil {
			ev := c.noteScratch.Event
			if c.noteScratch.UsageMeta != nil {
				ev = applyUsageMeta(ev, c.noteScratch.UsageMeta)
			}
			rs.enqueueEvent(BufferedEvent{Seq: c.noteScratch.Seq, Event: ev})
		}
	case NotifyInbound:
		var note InboundNotification
		if json.Unmarshal(raw, &note) != nil {
			return
		}
		if rs := c.lookup(note.HostedID); rs != nil {
			rs.enqueueInbound(note.Req)
		}
	case NotifyClosed:
		var note ClosedNotification
		if json.Unmarshal(raw, &note) != nil {
			return
		}
		if rs := c.lookup(note.HostedID); rs != nil {
			c.unregister(note.HostedID, rs)
			rs.handleRemoteClosed(note.Reason)
		}
	}
}

func (c *Client) handleDisconnect() {
	c.mu.Lock()
	list := make([]*RemoteSession, 0, len(c.sessions))
	for _, rs := range c.sessions {
		list = append(list, rs)
	}
	clear(c.sessions)
	c.mu.Unlock()

	intentional := c.closing.Load()
	for _, rs := range list {
		if intentional {
			rs.markDetachedLocally()
		} else {
			rs.handleTransportLost()
		}
	}
}

func decodeRemoteError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) {
		return err
	}
	if len(rpcErr.Data) > 0 {
		var d errorData
		if json.Unmarshal(rpcErr.Data, &d) == nil {
			switch d.Kind {
			case errKindSessionRestoreFailed:
				return fmt.Errorf("%w: %s", adapters.ErrSessionRestoreFailed, rpcErr.Message)
			case errKindTransportClosed:
				return fmt.Errorf("%w: %s", adapters.ErrTransportClosed, rpcErr.Message)
			case errKindTitleSyncUnsupported:
				return fmt.Errorf("%w: %s", adapters.ErrTitleSyncUnsupported, rpcErr.Message)
			}
		}
	}
	if rpcErr.Code == rpcv1.CodeUnsupportedCapability {
		return fmt.Errorf("%w: %s", ErrUnsupportedCapability, rpcErr.Message)
	}
	return err
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	if c == nil || c.cli == nil {
		return ipc.ErrClientClosed
	}
	return decodeRemoteError(c.cli.Call(ctx, method, params, out))
}

func (c *Client) Open(ctx context.Context, p OpenParams) (OpenResult, error) {
	var res OpenResult
	err := c.call(ctx, MethodOpen, p, &res)
	return res, err
}

// Attach subscribes to a hosted session, replays buffered events with seq > AfterSeq,
// and returns a RemoteSession streaming live events and pending inbound requests.
func (c *Client) Attach(
	ctx context.Context,
	p AttachParams,
	hooks SessionHooks,
) (*RemoteSession, AttachResult, error) {
	rs := newRemoteSession(c, p.HostedID, p.AfterSeq, hooks)
	c.register(rs)

	cursor := p.AfterSeq
	var combined AttachResult
	var allEvents []BufferedEvent
	for {
		var dec attachResultDecode
		err := c.call(ctx, MethodAttach, AttachParams{
			HostedID: p.HostedID,
			AfterSeq: cursor,
		}, &dec)
		if err != nil {
			c.unregister(p.HostedID, rs)
			rs.stopLocal()
			return nil, AttachResult{}, err
		}
		page := dec.toAttachResult()
		for i := range page.Events {
			if page.Events[i].UsageMeta != nil {
				page.Events[i].Event = applyUsageMeta(page.Events[i].Event, page.Events[i].UsageMeta)
			}
		}
		if len(allEvents) == 0 && (!page.HasMore || page.NextAfterSeq <= cursor) {
			allEvents = page.Events
		} else {
			allEvents = append(allEvents, page.Events...)
		}
		combined = page
		if !page.HasMore || page.NextAfterSeq <= cursor {
			break
		}
		cursor = page.NextAfterSeq
	}
	combined.Events = allEvents
	if combined.BinaryHash == "" {
		combined.BinaryHash = c.binaryHash
	}
	rs.finishAttach(p.AfterSeq, combined)
	return rs, combined, nil
}

func (c *Client) Detach(ctx context.Context, hostedID string) error {
	return c.call(ctx, MethodDetach, DetachParams{HostedID: hostedID}, nil)
}

func (c *Client) Send(ctx context.Context, hostedID string, req adapters.PromptRequest) error {
	return c.call(ctx, MethodSend, SendParams{HostedID: hostedID, Request: req}, nil)
}

func (c *Client) Interrupt(ctx context.Context, hostedID string) error {
	return c.call(ctx, MethodInterrupt, InterruptParams{HostedID: hostedID}, nil)
}

func (c *Client) Compact(ctx context.Context, hostedID, instructions string) error {
	return c.call(ctx, MethodCompact, CompactParams{HostedID: hostedID, Instructions: instructions}, nil)
}

func (c *Client) SetModel(ctx context.Context, hostedID, model, effort string) error {
	return c.call(ctx, MethodSetModel, SetModelParams{HostedID: hostedID, Model: model, Effort: effort}, nil)
}

func (c *Client) SetMode(ctx context.Context, hostedID string, mode adapters.PermissionMode) error {
	return c.call(ctx, MethodSetMode, SetModeParams{HostedID: hostedID, Mode: mode}, nil)
}

func (c *Client) SetPlanMode(ctx context.Context, hostedID string, enabled bool) error {
	return c.call(ctx, MethodSetPlanMode, SetPlanModeParams{HostedID: hostedID, Enabled: enabled}, nil)
}

func (c *Client) SetReasoning(ctx context.Context, hostedID, effort string) error {
	return c.call(ctx, MethodSetReasoning, SetReasoningParams{HostedID: hostedID, Effort: effort}, nil)
}

func (c *Client) SetTitle(ctx context.Context, hostedID, title string) error {
	return c.call(ctx, MethodSetTitle, SetTitleParams{HostedID: hostedID, Title: title}, nil)
}

func (c *Client) RespondInbound(ctx context.Context, p RespondInboundParams) error {
	return c.call(ctx, MethodRespondInbound, p, nil)
}

func (c *Client) ListCommands(ctx context.Context, hostedID string) ([]adapters.SlashCommand, error) {
	var res ListCommandsResult
	if err := c.call(ctx, MethodListCommands, ListCommandsParams{HostedID: hostedID}, &res); err != nil {
		return nil, err
	}
	return res.Commands, nil
}

func (c *Client) ListModels(ctx context.Context, hostedID string) ([]catalog.ModelInfo, error) {
	var res ListModelsResult
	if err := c.call(ctx, MethodListModels, ListModelsParams{HostedID: hostedID}, &res); err != nil {
		return nil, err
	}
	return res.Models, nil
}

func (c *Client) Revert(ctx context.Context, hostedID, turnID string) error {
	return c.call(ctx, MethodRevert, RevertParams{HostedID: hostedID, TurnID: turnID}, nil)
}

func (c *Client) CloseSession(ctx context.Context, hostedID string) error {
	return c.call(ctx, MethodClose, CloseParams{HostedID: hostedID}, nil)
}

func (c *Client) List(ctx context.Context) (ListResult, error) {
	var res ListResult
	err := c.call(ctx, MethodList, nil, &res)
	return res, err
}

func (c *Client) Status(ctx context.Context, hostedID string) (StatusResult, error) {
	var res StatusResult
	err := c.call(ctx, MethodStatus, StatusParams{HostedID: hostedID}, &res)
	return res, err
}

func (c *Client) ReloadConfig(ctx context.Context) (ReloadConfigResult, error) {
	var res ReloadConfigResult
	err := c.call(ctx, MethodReloadConfig, nil, &res)
	return res, err
}

func (c *Client) Shutdown(ctx context.Context, force bool) (ShutdownResult, error) {
	var res ShutdownResult
	err := c.call(ctx, MethodShutdown, ShutdownParams{Force: force}, &res)
	return res, err
}
