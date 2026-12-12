package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// HostCallHandler handles an authorized JSON-RPC call made by a plugin to the
// Go host.
type HostCallHandler func(
	ctx context.Context,
	pluginID string,
	method string,
	params json.RawMessage,
) (any, error)

// CapabilityAuditEvent records an authorization decision made by CapabilityProxy.
type CapabilityAuditEvent struct {
	PluginID   string
	Method     string
	Capability rpcv1.Capability
	Allowed    bool
	Reason     string
}

// CapabilityProxy intercepts inbound plugin -> host JSON-RPC calls and rejects
// any call whose required capability is not declared in the calling plugin's
// manifest (ADE §5.1, §5.2).
type CapabilityProxy struct {
	mu          sync.RWMutex
	handlers    map[string]HostCallHandler
	extraGating map[string]rpcv1.Capability
	onAudit     func(CapabilityAuditEvent)
}

// NewCapabilityProxy creates an empty CapabilityProxy.
func NewCapabilityProxy() *CapabilityProxy {
	return &CapabilityProxy{
		handlers:    make(map[string]HostCallHandler),
		extraGating: make(map[string]rpcv1.Capability),
	}
}

// Handle registers a Go host handler for method (e.g., rpcv1.MethodHostWorkspaceRead).
func (p *CapabilityProxy) Handle(method string, handler HostCallHandler) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if handler == nil {
		delete(p.handlers, method)
		return
	}
	p.handlers[method] = handler
}

// RequireCapability binds an additional method to a required manifest capability
// beyond the canonical rpcv1.RequiredCapability mapping.
func (p *CapabilityProxy) RequireCapability(method string, capName rpcv1.Capability) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.extraGating[method] = capName
}

// SetAuditHook sets an optional callback invoked for every capability check.
func (p *CapabilityProxy) SetAuditHook(fn func(CapabilityAuditEvent)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onAudit = fn
}

// RequiredCapability returns the capability required to invoke method.
func (p *CapabilityProxy) RequiredCapability(method string) (rpcv1.Capability, bool) {
	p.mu.RLock()
	extra, ok := p.extraGating[method]
	p.mu.RUnlock()
	if ok {
		return extra, true
	}
	return rpcv1.RequiredCapability(method)
}

// Check verifies whether manifest authorizes method, returning
// ErrCapabilityDenied when the required capability is undeclared.
func (p *CapabilityProxy) Check(manifest PluginManifest, method string) error {
	reqCap, gated := p.RequiredCapability(method)
	if !gated {
		return nil
	}
	if !manifest.HasCapability(reqCap) {
		p.emitAudit(CapabilityAuditEvent{
			PluginID:   manifest.ID,
			Method:     method,
			Capability: reqCap,
			Allowed:    false,
			Reason:     "capability not declared in plugin manifest",
		})
		return fmt.Errorf("%w: plugin %q lacks capability %q required by %q",
			ErrCapabilityDenied, manifest.ID, reqCap, method)
	}
	p.emitAudit(CapabilityAuditEvent{
		PluginID:   manifest.ID,
		Method:     method,
		Capability: reqCap,
		Allowed:    true,
	})
	return nil
}

// Dispatch enforces manifest capability authorization BEFORE looking up or
// invoking any host handler. Undeclared capabilities are rejected immediately
// with ErrCapabilityDenied (JSON-RPC code -32002).
func (p *CapabilityProxy) Dispatch(
	ctx context.Context,
	manifest PluginManifest,
	method string,
	params json.RawMessage,
) (any, error) {
	if err := p.Check(manifest, method); err != nil {
		return nil, err
	}

	p.mu.RLock()
	handler := p.handlers[method]
	p.mu.RUnlock()
	if handler == nil {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeMethodNotFound,
			Message: fmt.Sprintf("host method not found: %s", method),
		}
	}
	return handler(ctx, manifest.ID, method, params)
}

func (p *CapabilityProxy) emitAudit(ev CapabilityAuditEvent) {
	p.mu.RLock()
	cb := p.onAudit
	p.mu.RUnlock()
	if cb != nil {
		cb(ev)
	}
}

// mapToRPCError converts a Go error into a JSON-RPC 2.0 error code and message.
func mapToRPCError(err error) (int, string) {
	if err == nil {
		return 0, ""
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code, rpcErr.Message
	}
	switch {
	case errors.Is(err, ErrCapabilityDenied):
		return rpcv1.CodeCapabilityDenied, err.Error()
	case errors.Is(err, ErrPluginDisabled), errors.Is(err, ErrPluginNotActive),
		errors.Is(err, ErrPluginCrashed):
		return rpcv1.CodePluginUnavailable, err.Error()
	case errors.Is(err, ErrConcurrentLimitExceeded), errors.Is(err, ErrQueueLimitExceeded):
		return rpcv1.CodeResourceExhausted, err.Error()
	case errors.Is(err, context.Canceled):
		return rpcv1.CodeCancelled, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return rpcv1.CodeTimeout, err.Error()
	default:
		return rpcv1.CodeInternalError, err.Error()
	}
}
