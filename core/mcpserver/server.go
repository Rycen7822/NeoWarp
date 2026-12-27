package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/controlspec"
)

const (
	ProtocolVersion            = "2025-03-26"
	DefaultServerName          = "neowarp-ade"
	DefaultServerVersion       = "1.0.0"
	DefaultMaxBodyBytes  int64 = 2 << 20

	rpcCodeParseError       = -32700
	rpcCodeInvalidRequest   = -32600
	rpcCodeMethodNotFound   = -32601
	rpcCodeInvalidParams    = -32602
	rpcCodeInternalError    = -32603
	rpcCodeCapabilityDenied = -32002
)

// Dispatcher executes an authorized, scope-checked controlspec.Operation.
type Dispatcher interface {
	Dispatch(ctx context.Context, caller CallerIdentity, op controlspec.Operation, args map[string]any) (any, error)
}

type DispatchFunc func(ctx context.Context, caller CallerIdentity, op controlspec.Operation, args map[string]any) (any, error)

func (f DispatchFunc) Dispatch(
	ctx context.Context,
	caller CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (any, error) {
	return f(ctx, caller, op, args)
}

// ControlProxyFunc forwards an authorized controlspec.Operation to an external control plane.
type ControlProxyFunc func(
	ctx context.Context,
	caller CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (any, error)

type Config struct {
	Dispatcher             Dispatcher
	ControlProxy           ControlProxyFunc
	CrossProjectAuthorizer CrossProjectAuthorizer
	Receipts               controlspec.ReceiptStore
	TokenStore             TokenStore
	ServerName             string
	ServerVersion          string
	MaxBodyBytes           int64
	PluginEnabled          bool
	ExternalEnabled        bool
	Now                    func() time.Time
}

// Server serves NeoWarp's stateless loopback Streamable HTTP MCP endpoint (/ade/mcp)
// and manages per-session 256-bit Bearer tokens with D7 live policy enforcement.
type Server struct {
	dispMu           sync.RWMutex
	dispatcher       Dispatcher
	crossProjectAuth CrossProjectAuthorizer
	receipts         controlspec.ReceiptStore
	serverName       string
	serverVersion    string
	maxBodyBytes     int64
	tokens           *tokenRegistry
}

// New constructs a Server ready to be mounted at /ade/mcp on a loopback HTTP server.
func New(cfg Config) *Server {
	name := strings.TrimSpace(cfg.ServerName)
	if name == "" {
		name = DefaultServerName
	}
	version := strings.TrimSpace(cfg.ServerVersion)
	if version == "" {
		version = DefaultServerVersion
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	receipts := cfg.Receipts
	if receipts == nil {
		receipts = controlspec.NewMemoryReceiptStore(0, 0)
	}
	disp := cfg.Dispatcher
	if disp == nil && cfg.ControlProxy != nil {
		disp = DispatchFunc(cfg.ControlProxy)
	}
	reg := newTokenRegistryWithStore(cfg.PluginEnabled, cfg.ExternalEnabled, cfg.Now, cfg.TokenStore)
	return &Server{
		dispatcher:       disp,
		crossProjectAuth: cfg.CrossProjectAuthorizer,
		receipts:         receipts,
		serverName:       name,
		serverVersion:    version,
		maxBodyBytes:     maxBody,
		tokens:           reg,
	}
}

// SetControlProxy atomically replaces the control-plane proxy dispatcher used by tools/call.
func (s *Server) SetControlProxy(fn ControlProxyFunc) {
	s.dispMu.Lock()
	if fn == nil {
		s.dispatcher = nil
	} else {
		s.dispatcher = DispatchFunc(fn)
	}
	s.dispMu.Unlock()
}

// SetReceiptStore atomically replaces the pluggable ReceiptStore used for idempotent mutations.
func (s *Server) SetReceiptStore(store controlspec.ReceiptStore) {
	if store == nil {
		store = controlspec.NewMemoryReceiptStore(0, 0)
	}
	s.dispMu.Lock()
	s.receipts = store
	s.dispMu.Unlock()
}

func (s *Server) currentDispatcher() Dispatcher {
	s.dispMu.RLock()
	d := s.dispatcher
	s.dispMu.RUnlock()
	return d
}

func (s *Server) currentReceipts() controlspec.ReceiptStore {
	s.dispMu.RLock()
	r := s.receipts
	s.dispMu.RUnlock()
	return r
}

// MintToken issues a new 256-bit random Bearer token bound to caller.
// Only the token's SHA-256 hash is retained in memory.
func (s *Server) MintToken(caller CallerIdentity) (rawToken string, tokenID string, err error) {
	return s.tokens.mint(caller)
}

// RevokeSession revokes all active tokens bound to sessionID and returns how many were removed.
func (s *Server) RevokeSession(sessionID string) int {
	return s.tokens.revokeSession(sessionID)
}

func (s *Server) RevokeToken(tokenID string) bool {
	return s.tokens.revokeToken(tokenID)
}

// RevokeAllNonBot immediately revokes all chat-agent, terminal-cli, and external
// tokens while preserving bot, plugin, and orchestrator tokens.
func (s *Server) RevokeAllNonBot() int {
	return s.tokens.revokeAllNonBot()
}

// ResetExternalToken revokes existing external tokens and issues a fresh 256-bit
// external token when external clients are enabled by policy.
func (s *Server) ResetExternalToken() (string, error) {
	raw, _, err := s.tokens.resetExternalTokenWithID()
	return raw, err
}

// ResetExternalTokenWithID rotates the external Bearer token and returns both raw token and token ID.
func (s *Server) ResetExternalTokenWithID() (rawToken string, tokenID string, err error) {
	return s.tokens.resetExternalTokenWithID()
}

// ExternalTokenID returns the active external token's ID, or empty string if none exists.
func (s *Server) ExternalTokenID() string {
	return s.tokens.externalTokenID()
}

// ExportTokenRecords returns a sorted snapshot of active SHA-256 token records.
func (s *Server) ExportTokenRecords() []PersistedTokenRecord {
	return s.tokens.snapshotRecords()
}

// SetPolicy atomically updates the D7 plugin and external-client switches and
// immediately revokes any active tokens that are no longer permitted.
func (s *Server) SetPolicy(pluginEnabled, externalEnabled bool) {
	s.tokens.setPolicy(pluginEnabled, externalEnabled)
}

func (s *Server) Policy() (pluginEnabled, externalEnabled bool) {
	return s.tokens.policy()
}

func (s *Server) ActiveTokenCount() int {
	return s.tokens.count()
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type mcpTool struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	InputSchema map[string]any     `json:"inputSchema"`
	Annotations mcpToolAnnotations `json:"annotations"`
}

type mcpToolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
}

type mcpToolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

type mcpContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpToolCallResult struct {
	Content []mcpContentBlock `json:"content"`
	IsError bool              `json:"isError"`
}

// ServeHTTP enforces transport security, Bearer authentication, D7 live policy,
// D4 scope/anti-recursion checks, idempotency, and MCP JSON-RPC 2.0 dispatch.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if hasNonEmptyOrigin(r.Header) {
		writeHTTPError(w, http.StatusForbidden, "origin header is forbidden on loopback MCP endpoint")
		return
	}
	if !isLoopbackHost(r.Host) {
		writeHTTPError(w, http.StatusForbidden, "non-loopback Host header is forbidden")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeHTTPError(w, http.StatusMethodNotAllowed, "method not allowed; use POST")
		return
	}

	rawToken, ok := extractBearerToken(r.Header.Get("Authorization"))
	if !ok {
		writeHTTPError(w, http.StatusUnauthorized, s.unauthorizedMessage())
		return
	}
	caller, authErr := s.tokens.authenticate(rawToken)
	if authErr != nil {
		msg := authErr.Error()
		if errors.Is(authErr, ErrUnauthorized) {
			msg = s.unauthorizedMessage()
		}
		writeHTTPError(w, http.StatusUnauthorized, msg)
		return
	}

	limited := http.MaxBytesReader(w, r.Body, s.maxBodyBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeHTTPError(w, http.StatusRequestEntityTooLarge, "request body exceeds maximum allowed size")
			return
		}
		writeHTTPError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: rpcCodeParseError, Message: "invalid JSON payload"},
		})
		return
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      normalizeResponseID(req.ID),
			Error:   &rpcError{Code: rpcCodeInvalidRequest, Message: "invalid JSON-RPC 2.0 request"},
		})
		return
	}

	s.dispatchRPC(w, r.Context(), caller, req)
}

func (s *Server) dispatchRPC(w http.ResponseWriter, ctx context.Context, caller CallerIdentity, req rpcRequest) {
	if err := s.tokens.authorizePreset(caller.Preset); err != nil {
		writeHTTPError(w, http.StatusUnauthorized, err.Error())
		return
	}

	id := normalizeResponseID(req.ID)
	switch req.Method {
	case "initialize":
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    s.serverName,
					"version": s.serverVersion,
				},
			},
		})
	case "notifications/initialized":
		if isNotificationID(req.ID) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{}})
	case "ping":
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{}})
	case "tools/list":
		s.handleToolsList(w, caller, id)
	case "tools/call":
		s.handleToolsCall(w, ctx, caller, id, req.Params)
	default:
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: rpcCodeMethodNotFound, Message: fmt.Sprintf("unknown method %q", req.Method)},
		})
	}
}

func (s *Server) handleToolsList(w http.ResponseWriter, caller CallerIdentity, id json.RawMessage) {
	ops := controlspec.OperationsForPreset(caller.Preset)
	tools := make([]mcpTool, 0, len(ops))
	for _, op := range ops {
		if op.CLIOnly || op.MCPName == "" {
			continue
		}
		tools = append(tools, mcpTool{
			Name:        op.MCPName,
			Description: op.Summary,
			InputSchema: op.InputSchema,
			Annotations: mcpToolAnnotations{
				ReadOnlyHint:    op.ReadOnly,
				DestructiveHint: op.Destructive,
				IdempotentHint:  op.Idempotent,
			},
		})
	}
	writeRPC(w, rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  map[string]any{"tools": tools},
	})
}

func (s *Server) handleToolsCall(
	w http.ResponseWriter,
	ctx context.Context,
	caller CallerIdentity,
	id json.RawMessage,
	rawParams json.RawMessage,
) {
	var params mcpToolCallParams
	if err := json.Unmarshal(rawParams, &params); err != nil || strings.TrimSpace(params.Name) == "" {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: rpcCodeInvalidParams, Message: "tools/call requires a non-empty tool name"},
		})
		return
	}
	op, ok := controlspec.LookupByMCP(params.Name)
	if !ok || op.CLIOnly {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: rpcCodeInvalidParams, Message: fmt.Sprintf("unknown tool %q", params.Name)},
		})
		return
	}
	if !op.AllowsPreset(caller.Preset) {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error: &rpcError{
				Code:    rpcCodeCapabilityDenied,
				Message: fmt.Sprintf("tool %q is not permitted for preset %q", params.Name, caller.Preset),
			},
		})
		return
	}
	if op.Name == "approval.resolve" {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error: &rpcError{
				Code:    rpcCodeCapabilityDenied,
				Message: "approval.resolve requires a human CLI operator; MCP callers cannot self-approve",
			},
		})
		return
	}

	args := params.Arguments
	if args == nil {
		args = map[string]any{}
	}
	delete(args, "cross_project_approved")

	if rejected, ok := s.enforceScope(ctx, &caller, op, args); !ok {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: id, Result: rejected})
		return
	}

	mutID := firstStringArg(args, "client_mutation_id")
	replayOnly, _ := args["replay_only"].(bool)
	var receiptKey controlspec.ReceiptKey
	var fingerprint string

	receipts := s.currentReceipts()
	if mutID != "" {
		fp, err := controlspec.ComputeFingerprint(op.Name, args)
		if err != nil {
			writeRPC(w, rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &rpcError{Code: rpcCodeInternalError, Message: "failed to compute mutation fingerprint"},
			})
			return
		}
		fingerprint = fp
		receiptKey = controlspec.ReceiptKey{
			CallerKey:        caller.receiptCallerKey(),
			OpName:           op.Name,
			ClientMutationID: mutID,
		}

		if replayOnly {
			s.handleReplayOnly(w, ctx, id, receiptKey, fingerprint)
			return
		}

		existing, acquired, err := receipts.Acquire(ctx, receiptKey, fingerprint)
		if err != nil {
			switch {
			case errors.Is(err, controlspec.ErrReceiptConflict):
				writeRPC(w, rpcResponse{
					JSONRPC: "2.0",
					ID:      id,
					Result:  toolErrorMap("receipt_conflict", err.Error()),
				})
			case errors.Is(err, controlspec.ErrReceiptInProgress):
				writeRPC(w, rpcResponse{
					JSONRPC: "2.0",
					ID:      id,
					Result:  toolErrorMap("receipt_in_progress", err.Error()),
				})
			default:
				writeRPC(w, rpcResponse{
					JSONRPC: "2.0",
					ID:      id,
					Result:  toolErrorMap("receipt_error", err.Error()),
				})
			}
			return
		}
		if !acquired && existing != nil {
			writeRPC(w, rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Result:  decodeReceiptResult(existing.Result, existing.IsError),
			})
			return
		}
	} else if replayOnly {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  toolErrorMap("receipt_not_found", "replay_only requires client_mutation_id"),
		})
		return
	}

	dispatcher := s.currentDispatcher()
	if dispatcher == nil {
		if mutID != "" {
			_ = receipts.Abort(ctx, receiptKey)
		}
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  toolErrorMap("dispatcher_unavailable", ErrDispatcherUnavailable.Error()),
		})
		return
	}

	out, err := dispatcher.Dispatch(ctx, caller, op, args)
	if err != nil {
		if mutID != "" {
			_ = receipts.Abort(ctx, receiptKey)
		}
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  toolErrorMap("dispatch_error", err.Error()),
		})
		return
	}

	text, err := formatToolOutput(out)
	if err != nil {
		if mutID != "" {
			_ = receipts.Abort(ctx, receiptKey)
		}
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: rpcCodeInternalError, Message: "failed to encode tool output"},
		})
		return
	}
	res := mcpTextResult(text, false)
	if mutID != "" {
		if isConfirmationRequiredPayload(out, text) {
			_ = receipts.Abort(ctx, receiptKey)
		} else if encoded, merr := json.Marshal(res); merr == nil {
			_ = receipts.Complete(ctx, receiptKey, fingerprint, encoded, false)
		}
	}
	writeRPC(w, rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  res,
	})
}

func isConfirmationRequiredPayload(out any, text string) bool {
	if m, ok := out.(map[string]any); ok {
		if b, ok := m["confirmation_required"].(bool); ok && b {
			return true
		}
		if st, ok := m["status"].(string); ok && st == "confirmation_required" {
			return true
		}
	}
	if strings.Contains(text, "confirmation_required") {
		var m map[string]any
		if json.Unmarshal([]byte(text), &m) == nil {
			if b, ok := m["confirmation_required"].(bool); ok && b {
				return true
			}
			if st, ok := m["status"].(string); ok && st == "confirmation_required" {
				return true
			}
		}
	}
	return false
}

func (s *Server) enforceScope(
	ctx context.Context,
	caller *CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (mcpToolCallResult, bool) {
	err := ValidateDispatchScope(*caller, op, args)
	if err == nil {
		return mcpToolCallResult{}, true
	}
	var ge *GuardError
	if !errors.As(err, &ge) {
		return toolErrorMap("scope_denied", err.Error()), false
	}
	if errors.Is(err, ErrCrossProjectConfirmationRequired) && s.crossProjectAuth != nil {
		approved, authErr := s.crossProjectAuth(ctx, *caller, op, args, ge)
		if authErr != nil {
			return toolErrorMap("cross_project_authorization_error", authErr.Error()), false
		}
		if approved {
			caller.CrossProjectApproved = true
			caller.CrossProjectAuthVerified = true
			return mcpToolCallResult{}, true
		}
	}
	return toolErrorJSON(ge), false
}

func (s *Server) handleReplayOnly(
	w http.ResponseWriter,
	ctx context.Context,
	id json.RawMessage,
	key controlspec.ReceiptKey,
	fingerprint string,
) {
	rec, found, err := s.currentReceipts().Lookup(ctx, key)
	if err != nil {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  toolErrorMap("receipt_error", err.Error()),
		})
		return
	}
	if !found || rec.State != controlspec.ReceiptCompleted {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  toolErrorMap("receipt_not_found", controlspec.ErrReceiptNotFound.Error()),
		})
		return
	}
	if rec.Fingerprint != fingerprint {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  toolErrorMap("receipt_conflict", controlspec.ErrReceiptConflict.Error()),
		})
		return
	}
	writeRPC(w, rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  decodeReceiptResult(rec.Result, rec.IsError),
	})
}

func (s *Server) unauthorizedMessage() string {
	pluginEnabled, _ := s.tokens.policy()
	if !pluginEnabled {
		return ErrUnauthorized.Error() + "; " + controlspec.PluginDisabledNotice
	}
	return ErrUnauthorized.Error()
}

func extractBearerToken(headerVal string) (string, bool) {
	trimmed := strings.TrimSpace(headerVal)
	if len(trimmed) < 8 || !strings.EqualFold(trimmed[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(trimmed[7:])
	if tok == "" {
		return "", false
	}
	return tok, true
}

func isNotificationID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func normalizeResponseID(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return json.RawMessage("null")
	}
	return append(json.RawMessage(nil), trimmed...)
}

func formatToolOutput(v any) (string, error) {
	switch typed := v.(type) {
	case nil:
		return "{}", nil
	case string:
		return typed, nil
	case json.RawMessage:
		if len(bytes.TrimSpace(typed)) == 0 {
			return "{}", nil
		}
		return string(typed), nil
	case []byte:
		if len(bytes.TrimSpace(typed)) == 0 {
			return "{}", nil
		}
		return string(typed), nil
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
}

func mcpTextResult(text string, isError bool) mcpToolCallResult {
	return mcpToolCallResult{
		Content: []mcpContentBlock{{Type: "text", Text: text}},
		IsError: isError,
	}
}

func decodeReceiptResult(raw json.RawMessage, isError bool) mcpToolCallResult {
	var res mcpToolCallResult
	if err := json.Unmarshal(raw, &res); err == nil && len(res.Content) > 0 {
		return res
	}
	return mcpTextResult(string(raw), isError)
}

func toolErrorJSON(payload any) mcpToolCallResult {
	raw, err := json.Marshal(payload)
	if err != nil {
		return mcpTextResult(`{"error_code":"internal_error"}`, true)
	}
	return mcpTextResult(string(raw), true)
}

func toolErrorMap(code, message string) mcpToolCallResult {
	return toolErrorJSON(map[string]any{
		"error_code": code,
		"message":    message,
	})
}

func writeHTTPError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]string{"error": message})
}

func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(resp)
}
