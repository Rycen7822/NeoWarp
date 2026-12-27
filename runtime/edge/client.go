// Package edge provides the lazy-spawning client, manager, and remote LSP adapter
// for NeoWarp's low-churn neowarp-edge micro-host.
package edge

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type eventSub struct {
	topic string
	fn    func(ipc.EventEnvelope)
}

// Client is a full-duplex JSON-RPC 2.0 client connected to a neowarp-edge micro-host.
type Client struct {
	ep         ipc.Endpoint
	cli        *ipc.Client
	version    string
	binaryHash string
	features   map[string]bool

	subMu      sync.RWMutex
	nextSubID  atomic.Uint64
	subs       map[uint64]eventSub
	topicCount map[string]int
}

// Dial connects to an existing neowarp-edge IPC endpoint and completes the rpc.hello handshake.
func Dial(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
	c := &Client{
		ep:         ep,
		features:   make(map[string]bool),
		subs:       make(map[uint64]eventSub),
		topicCount: make(map[string]int),
	}
	cli, err := ipc.Dial(ctx, ep, ipc.ClientConfig{
		OnNotification: c.handleNotification,
	})
	if err != nil {
		return nil, err
	}
	c.cli = cli
	if hello, herr := cli.Hello(ctx, "neowarp-edge-client", ""); herr == nil {
		c.version = hello.Version
		c.binaryHash = hello.BinaryHash
		for _, f := range hello.Features {
			c.features[f] = true
		}
	}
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

func (c *Client) Close() error {
	if c == nil || c.cli == nil {
		return nil
	}
	return c.cli.Close()
}

func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	if c == nil || c.cli == nil {
		return ipc.ErrClientClosed
	}
	return c.cli.Call(ctx, method, params, out)
}

func (c *Client) Notify(ctx context.Context, method string, params any) error {
	if c == nil || c.cli == nil {
		return ipc.ErrClientClosed
	}
	return c.cli.Notify(ctx, method, params)
}

// Subscribe registers fn for sequenced ipc.EventEnvelope notifications on topic (or "*").
func (c *Client) Subscribe(
	ctx context.Context,
	topic string,
	fn func(ipc.EventEnvelope),
) (func(), error) {
	if c == nil || c.cli == nil {
		return nil, ipc.ErrClientClosed
	}
	if topic == "" {
		topic = ipc.EventTopicAll
	}
	id := c.nextSubID.Add(1)

	c.subMu.Lock()
	needServerSub := c.topicCount[topic] == 0
	c.subs[id] = eventSub{topic: topic, fn: fn}
	c.topicCount[topic]++
	c.subMu.Unlock()

	if needServerSub {
		err := c.cli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topic": topic}, nil)
		if err != nil {
			c.removeSub(id, topic)
			return nil, err
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			if c.removeSub(id, topic) && !c.Closed() {
				_ = c.cli.Call(context.Background(), rpcv1.MethodEventUnsubscribe, map[string]any{"topic": topic}, nil)
			}
		})
	}, nil
}

func (c *Client) removeSub(id uint64, topic string) bool {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	if _, ok := c.subs[id]; !ok {
		return false
	}
	delete(c.subs, id)
	if c.topicCount[topic] > 1 {
		c.topicCount[topic]--
		return false
	}
	delete(c.topicCount, topic)
	return true
}

func (c *Client) handleNotification(method string, raw json.RawMessage) {
	if method != rpcv1.MethodEventNotify {
		return
	}
	var env ipc.EventEnvelope
	if json.Unmarshal(raw, &env) != nil {
		return
	}
	c.subMu.RLock()
	var targets []func(ipc.EventEnvelope)
	for _, sub := range c.subs {
		if sub.fn == nil {
			continue
		}
		if sub.topic == ipc.EventTopicAll || sub.topic == env.Topic {
			targets = append(targets, sub.fn)
		}
	}
	c.subMu.RUnlock()
	for _, fn := range targets {
		fn(env)
	}
}

func (c *Client) Status(ctx context.Context) (rpcv1.EdgeStatusResult, error) {
	var res rpcv1.EdgeStatusResult
	err := c.Call(ctx, rpcv1.MethodEdgeStatus, nil, &res)
	return res, err
}

func (c *Client) Shutdown(ctx context.Context, force bool) (rpcv1.EdgeShutdownResult, error) {
	var res rpcv1.EdgeShutdownResult
	err := c.Call(ctx, rpcv1.MethodEdgeShutdown, rpcv1.EdgeShutdownParams{Force: force}, &res)
	return res, err
}

func (c *Client) MCPInfo(ctx context.Context) (rpcv1.EdgeMCPInfoResult, error) {
	var res rpcv1.EdgeMCPInfoResult
	err := c.Call(ctx, rpcv1.MethodEdgeMCPInfo, nil, &res)
	return res, err
}

func (c *Client) MCPConfigure(
	ctx context.Context,
	params rpcv1.EdgeMCPConfigureParams,
) (rpcv1.EdgeMCPConfigureResult, error) {
	var res rpcv1.EdgeMCPConfigureResult
	err := c.Call(ctx, rpcv1.MethodEdgeMCPConfigure, params, &res)
	return res, err
}

func (c *Client) MCPMintToken(
	ctx context.Context,
	params rpcv1.EdgeMCPMintTokenParams,
) (rpcv1.EdgeMCPMintTokenResult, error) {
	var res rpcv1.EdgeMCPMintTokenResult
	err := c.Call(ctx, rpcv1.MethodEdgeMCPMintToken, params, &res)
	return res, err
}

func (c *Client) MCPRevokeSession(ctx context.Context, sessionID string) (int, error) {
	var res rpcv1.EdgeMCPRevokeSessionResult
	err := c.Call(ctx, rpcv1.MethodEdgeMCPRevokeSession, rpcv1.EdgeMCPRevokeSessionParams{
		SessionID: sessionID,
	}, &res)
	return res.Revoked, err
}

func (c *Client) MCPRevokeToken(ctx context.Context, tokenID string) (bool, error) {
	var res rpcv1.EdgeMCPRevokeTokenResult
	err := c.Call(ctx, rpcv1.MethodEdgeMCPRevokeToken, rpcv1.EdgeMCPRevokeTokenParams{
		TokenID: tokenID,
	}, &res)
	return res.Revoked, err
}

func (c *Client) MCPResetExternal(ctx context.Context) (rpcv1.EdgeMCPResetExternalResult, error) {
	var res rpcv1.EdgeMCPResetExternalResult
	err := c.Call(ctx, rpcv1.MethodEdgeMCPResetExternal, nil, &res)
	return res, err
}
