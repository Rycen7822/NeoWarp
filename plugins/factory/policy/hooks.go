package policy

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

// MaxStopHookIterations caps consecutive Stop hook continuations to prevent infinite loops.
const MaxStopHookIterations = 8

// HookEvent enumerates the 12 Factory lifecycle hook events.
type HookEvent string

const (
	HookSessionStart       HookEvent = "SessionStart"
	HookSessionEnd         HookEvent = "SessionEnd"
	HookUserPromptSubmit   HookEvent = "UserPromptSubmit"
	HookPreToolUse         HookEvent = "PreToolUse"
	HookPreToolUseResult   HookEvent = "PreToolUseResult"
	HookPostToolUse        HookEvent = "PostToolUse"
	HookPostToolUseFailure HookEvent = "PostToolUseFailure"
	HookNotification       HookEvent = "Notification"
	HookSubagentStart      HookEvent = "SubagentStart"
	HookSubagentStop       HookEvent = "SubagentStop"
	HookPreCompact         HookEvent = "PreCompact"
	HookStop               HookEvent = "Stop"
)

// AllHookEvents lists all 12 supported lifecycle hook event identifiers.
func AllHookEvents() []HookEvent {
	return []HookEvent{
		HookSessionStart,
		HookSessionEnd,
		HookUserPromptSubmit,
		HookPreToolUse,
		HookPreToolUseResult,
		HookPostToolUse,
		HookPostToolUseFailure,
		HookNotification,
		HookSubagentStart,
		HookSubagentStop,
		HookPreCompact,
		HookStop,
	}
}

// Valid reports whether e is one of the 12 canonical Factory hook lifecycle events.
func (e HookEvent) Valid() bool {
	for _, known := range AllHookEvents() {
		if e == known {
			return true
		}
	}
	return false
}

// HookFailurePolicy governs whether a failing hook blocks execution fail-closed or warns.
type HookFailurePolicy string

const (
	HookOnFailureBlock  HookFailurePolicy = "block"
	HookOnFailureWarn   HookFailurePolicy = "warn"
	HookOnFailureIgnore HookFailurePolicy = "ignore"
)

// HookRequest carries the structured payload sent from neowarp-plugin-factory hook or internal callers.
type HookRequest struct {
	Event         HookEvent          `json:"event"`
	SessionID     string             `json:"session_id,omitempty"`
	RunID         string             `json:"run_id,omitempty"`
	StageID       string             `json:"stage_id,omitempty"`
	StageRole     string             `json:"stage_role,omitempty"`
	ToolRequestID string             `json:"tool_request_id,omitempty"`
	ToolName      string             `json:"tool_name,omitempty"`
	Arguments     map[string]any     `json:"arguments,omitempty"`
	ToolOutput    string             `json:"tool_output,omitempty"`
	ErrorMessage  string             `json:"error_message,omitempty"`
	SafetyPreset  model.SafetyPreset `json:"safety_preset,omitempty"`
	OnFailure     HookFailurePolicy  `json:"on_failure,omitempty"`
	StopIteration int                `json:"stop_iteration,omitempty"`
	Metadata      map[string]any     `json:"metadata,omitempty"`
}

// HookResponse communicates the hook dispatcher decision back to the caller or CLI hook binary.
type HookResponse struct {
	Event          HookEvent        `json:"event"`
	Allowed        bool             `json:"allowed"`
	Action         InspectionAction `json:"action,omitempty"`
	Reason         string           `json:"reason,omitempty"`
	FindingID      string           `json:"finding_id,omitempty"`
	PlanDigest     string           `json:"plan_digest,omitempty"`
	RequiresL3     bool             `json:"requires_l3,omitempty"`
	AllowContinue  bool             `json:"allow_continue,omitempty"`
	StopIterations int              `json:"stop_iterations,omitempty"`
	StopCapped     bool             `json:"stop_capped,omitempty"`
	Warnings       []string         `json:"warnings,omitempty"`
}

// HookAuditEntry records an immutable PreToolUseResult audit event emitted after PreToolUse inspection.
type HookAuditEntry struct {
	TimestampMS   int64            `json:"timestamp_ms"`
	SessionID     string           `json:"session_id,omitempty"`
	RunID         string           `json:"run_id,omitempty"`
	ToolRequestID string           `json:"tool_request_id,omitempty"`
	ToolName      string           `json:"tool_name,omitempty"`
	Action        InspectionAction `json:"action"`
	PlanDigest    string           `json:"plan_digest,omitempty"`
	Reason        string           `json:"reason,omitempty"`
}

// HookHandler processes one registered lifecycle hook event.
type HookHandler func(ctx context.Context, req HookRequest) (HookResponse, error)

type registeredHook struct {
	name      string
	onFailure HookFailurePolicy
	fn        HookHandler
}

// HookDispatcher executes the 12 Factory lifecycle hooks with PreToolUseResult auditing and Stop cap enforcement.
type HookDispatcher struct {
	inspector  *ToolInspectionManager
	repetition *RepetitionInspector
	maxStop    int

	mu             sync.Mutex
	handlers       map[HookEvent][]registeredHook
	stopIterations map[string]int
	auditLog       []HookAuditEntry
	maxAudit       int
}

// NewHookDispatcher creates a lifecycle hook dispatcher wired to optional inspection and repetition layers.
func NewHookDispatcher(inspector *ToolInspectionManager, repetition *RepetitionInspector) *HookDispatcher {
	return &HookDispatcher{
		inspector:      inspector,
		repetition:     repetition,
		maxStop:        MaxStopHookIterations,
		handlers:       make(map[HookEvent][]registeredHook),
		stopIterations: make(map[string]int),
		maxAudit:       512,
	}
}

// Register attaches a named handler with failure policy to one lifecycle HookEvent.
func (d *HookDispatcher) Register(event HookEvent, name string, onFailure HookFailurePolicy, fn HookHandler) error {
	if !event.Valid() {
		return fmt.Errorf("policy: unsupported hook event %q", event)
	}
	if fn == nil {
		return errors.New("policy: nil hook handler")
	}
	if onFailure == "" {
		onFailure = HookOnFailureBlock
	}
	d.mu.Lock()
	d.handlers[event] = append(d.handlers[event], registeredHook{
		name:      name,
		onFailure: onFailure,
		fn:        fn,
	})
	d.mu.Unlock()
	return nil
}

// AuditEntries returns a snapshot of recorded PreToolUseResult audit records.
func (d *HookDispatcher) AuditEntries() []HookAuditEntry {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]HookAuditEntry, len(d.auditLog))
	copy(out, d.auditLog)
	return out
}

// ResetStopCounter resets tracked Stop hook iterations for a session/run scope.
func (d *HookDispatcher) ResetStopCounter(sessionID, runID string) {
	d.mu.Lock()
	delete(d.stopIterations, sessionID+"|"+runID)
	d.mu.Unlock()
}

// Dispatch evaluates one lifecycle hook event, enforcing PreToolUse fail-closed blocks and Stop iteration caps.
func (d *HookDispatcher) Dispatch(ctx context.Context, req HookRequest) HookResponse {
	if !req.Event.Valid() {
		return HookResponse{
			Event:   req.Event,
			Allowed: false,
			Action:  InspectionDeny,
			Reason:  fmt.Sprintf("unknown hook event %q rejected fail-closed", req.Event),
		}
	}
	switch req.Event {
	case HookPreToolUse:
		return d.dispatchPreToolUse(ctx, req)
	case HookStop:
		return d.dispatchStop(ctx, req)
	case HookPostToolUse, HookPostToolUseFailure:
		if d.repetition != nil {
			isErr := req.Event == HookPostToolUseFailure || req.ErrorMessage != ""
			d.repetition.RecordOutcome(req.SessionID, req.RunID, req.ToolRequestID, isErr, req.ErrorMessage)
		}
		return d.dispatchGeneric(ctx, req)
	default:
		return d.dispatchGeneric(ctx, req)
	}
}

func (d *HookDispatcher) dispatchPreToolUse(ctx context.Context, req HookRequest) HookResponse {
	resp := HookResponse{
		Event:      HookPreToolUse,
		Allowed:    true,
		Action:     InspectionAllow,
		PlanDigest: ComputePlanDigest(req.ToolName, req.Arguments),
	}

	if d.inspector != nil {
		agg := d.inspector.Inspect(ctx, ToolCallRequest{
			ID:           req.ToolRequestID,
			ToolName:     req.ToolName,
			Arguments:    req.Arguments,
			SessionID:    req.SessionID,
			RunID:        req.RunID,
			StageID:      req.StageID,
			StageRole:    req.StageRole,
			SafetyPreset: req.SafetyPreset,
		})
		resp.PlanDigest = agg.PlanDigest
		resp.Action = EscalateAction(resp.Action, agg.FinalAction)
		resp.RequiresL3 = agg.RequiresL3
		for _, r := range agg.Results {
			if r.Action == agg.FinalAction && r.Reason != "" {
				resp.Reason = r.Reason
				resp.FindingID = r.FindingID
				break
			}
		}
	}

	handlers := d.snapshotHandlers(HookPreToolUse)
	for _, h := range handlers {
		hResp, err := h.fn(ctx, req)
		failPolicy := h.onFailure
		if req.OnFailure != "" {
			failPolicy = req.OnFailure
		}
		if err != nil {
			if failPolicy == HookOnFailureBlock {
				resp.Action = EscalateAction(resp.Action, InspectionDeny)
				resp.Reason = fmt.Sprintf("PreToolUse hook %s failed (on_failure=block): %v", h.name, err)
				resp.FindingID = "HOOK_FAILURE_BLOCK"
			} else if failPolicy == HookOnFailureWarn {
				resp.Warnings = append(resp.Warnings, fmt.Sprintf("hook %s warning: %v", h.name, err))
			}
			continue
		}
		if hResp.Action != "" {
			prev := resp.Action
			resp.Action = EscalateAction(resp.Action, hResp.Action)
			if resp.Action != prev && hResp.Reason != "" {
				resp.Reason = hResp.Reason
				resp.FindingID = hResp.FindingID
			}
		} else if !hResp.Allowed {
			resp.Action = EscalateAction(resp.Action, InspectionDeny)
			if hResp.Reason != "" {
				resp.Reason = hResp.Reason
			}
		}
		if hResp.RequiresL3 {
			resp.RequiresL3 = true
		}
	}

	resp.Allowed = resp.Action == InspectionAllow
	d.emitPreToolUseResult(ctx, req, resp)
	return resp
}

func (d *HookDispatcher) emitPreToolUseResult(ctx context.Context, req HookRequest, decision HookResponse) {
	entry := HookAuditEntry{
		TimestampMS:   model.NowMS(),
		SessionID:     req.SessionID,
		RunID:         req.RunID,
		ToolRequestID: req.ToolRequestID,
		ToolName:      req.ToolName,
		Action:        decision.Action,
		PlanDigest:    decision.PlanDigest,
		Reason:        decision.Reason,
	}
	d.mu.Lock()
	d.auditLog = append(d.auditLog, entry)
	if len(d.auditLog) > d.maxAudit {
		d.auditLog = d.auditLog[len(d.auditLog)-d.maxAudit:]
	}
	auditHandlers := append([]registeredHook(nil), d.handlers[HookPreToolUseResult]...)
	d.mu.Unlock()

	auditReq := req
	auditReq.Event = HookPreToolUseResult
	if auditReq.Metadata == nil {
		auditReq.Metadata = map[string]any{}
	}
	auditReq.Metadata["action"] = string(decision.Action)
	auditReq.Metadata["plan_digest"] = decision.PlanDigest
	auditReq.Metadata["reason"] = decision.Reason
	for _, h := range auditHandlers {
		_, _ = h.fn(ctx, auditReq)
	}
}

func (d *HookDispatcher) dispatchStop(ctx context.Context, req HookRequest) HookResponse {
	scopeKey := req.SessionID + "|" + req.RunID
	d.mu.Lock()
	cur := d.stopIterations[scopeKey] + 1
	if req.StopIteration > cur {
		cur = req.StopIteration
	}
	d.stopIterations[scopeKey] = cur
	d.mu.Unlock()

	if cur > d.maxStop {
		return HookResponse{
			Event:          HookStop,
			Allowed:        true,
			Action:         InspectionAllow,
			AllowContinue:  false,
			StopIterations: cur,
			StopCapped:     true,
			Reason:         fmt.Sprintf("Stop hook continuation capped at %d iterations", d.maxStop),
		}
	}

	resp := HookResponse{
		Event:          HookStop,
		Allowed:        true,
		Action:         InspectionAllow,
		AllowContinue:  false,
		StopIterations: cur,
	}
	for _, h := range d.snapshotHandlers(HookStop) {
		hResp, err := h.fn(ctx, req)
		if err != nil {
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("stop hook %s error: %v", h.name, err))
			continue
		}
		if hResp.AllowContinue {
			resp.AllowContinue = true
			if hResp.Reason != "" {
				resp.Reason = hResp.Reason
			}
		}
	}
	return resp
}

func (d *HookDispatcher) dispatchGeneric(ctx context.Context, req HookRequest) HookResponse {
	resp := HookResponse{
		Event:   req.Event,
		Allowed: true,
		Action:  InspectionAllow,
	}
	for _, h := range d.snapshotHandlers(req.Event) {
		hResp, err := h.fn(ctx, req)
		failPolicy := h.onFailure
		if req.OnFailure != "" {
			failPolicy = req.OnFailure
		}
		if err != nil {
			if failPolicy == HookOnFailureBlock {
				resp.Action = EscalateAction(resp.Action, InspectionDeny)
				resp.Allowed = false
				resp.Reason = fmt.Sprintf("hook %s failed: %v", h.name, err)
			} else if failPolicy == HookOnFailureWarn {
				resp.Warnings = append(resp.Warnings, fmt.Sprintf("hook %s warning: %v", h.name, err))
			}
			continue
		}
		if hResp.Action != "" {
			resp.Action = EscalateAction(resp.Action, hResp.Action)
		} else if !hResp.Allowed {
			resp.Action = EscalateAction(resp.Action, InspectionDeny)
		}
		if hResp.Reason != "" {
			resp.Reason = hResp.Reason
		}
	}
	resp.Allowed = resp.Action == InspectionAllow
	return resp
}

func (d *HookDispatcher) snapshotHandlers(event HookEvent) []registeredHook {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]registeredHook(nil), d.handlers[event]...)
}

const hookAuthHeader = "X-Factory-Hook-Token"

// HookServerOptions configures the local IPC/HTTP hook server exposed to neowarp-plugin-factory hook.
type HookServerOptions struct {
	Network   string
	Address   string
	AuthToken string
}

// HookServer serves local lifecycle hook dispatches over loopback TCP or a Unix domain socket.
type HookServer struct {
	dispatcher *HookDispatcher
	authToken  string
	network    string
	endpoint   string
	unixPath   string
	sockInfo   os.FileInfo

	ln     net.Listener
	server *http.Server
	mu     sync.Mutex
	closed bool
}

// StartHookServer starts a local IPC/HTTP HookServer bound to loopback TCP (default) or a Unix socket.
func StartHookServer(dispatcher *HookDispatcher, opts HookServerOptions) (*HookServer, error) {
	if dispatcher == nil {
		return nil, errors.New("policy: hook server requires non-nil dispatcher")
	}
	network := strings.TrimSpace(opts.Network)
	addr := strings.TrimSpace(opts.Address)
	if network == "" {
		if strings.HasPrefix(addr, "unix://") {
			network = "unix"
			addr = strings.TrimPrefix(addr, "unix://")
		} else {
			network = "tcp"
		}
	}
	if network == "tcp" && addr == "" {
		addr = "127.0.0.1:0"
	}
	authToken := strings.TrimSpace(opts.AuthToken)
	if authToken == "" {
		tok, err := randomHexToken(32)
		if err != nil {
			return nil, err
		}
		authToken = tok
	}

	var unixPath string
	if network == "unix" {
		unixPath = addr
		_ = os.Remove(unixPath)
	}
	ln, err := net.Listen(network, addr)
	if err != nil {
		return nil, fmt.Errorf("listen hook server (%s %s): %w", network, addr, err)
	}
	var sockInfo os.FileInfo
	if network == "unix" {
		_ = os.Chmod(unixPath, 0o600)
		sockInfo, _ = os.Lstat(unixPath)
	}

	hs := &HookServer{
		dispatcher: dispatcher,
		authToken:  authToken,
		network:    network,
		unixPath:   unixPath,
		sockInfo:   sockInfo,
		ln:         ln,
	}
	if network == "unix" {
		hs.endpoint = "unix://" + unixPath
	} else {
		hs.endpoint = "http://" + ln.Addr().String()
	}
	hs.server = &http.Server{
		Handler:           http.HandlerFunc(hs.handleHTTP),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = hs.server.Serve(ln)
	}()
	return hs, nil
}

// Endpoint returns the dialable hook endpoint URI (http://127.0.0.1:<port> or unix://<path>).
func (s *HookServer) Endpoint() string {
	return s.endpoint
}

// AuthToken returns the 256-bit shared token required by the HookServer.
func (s *HookServer) AuthToken() string {
	return s.authToken
}

// Close shuts down the HookServer and removes its own Unix socket only after inode verification.
func (s *HookServer) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	srv := s.server
	ln := s.ln
	unixPath := s.unixPath
	sockInfo := s.sockInfo
	s.mu.Unlock()

	if unixPath != "" && sockInfo != nil {
		if cur, err := os.Lstat(unixPath); err == nil && os.SameFile(cur, sockInfo) {
			_ = os.Remove(unixPath)
		}
	}
	var err error
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err = srv.Shutdown(ctx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	return err
}

func (s *HookServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/hook" {
		http.NotFound(w, r)
		return
	}
	gotToken := r.Header.Get(hookAuthHeader)
	if len(gotToken) != len(s.authToken) || subtle.ConstantTimeCompare([]byte(gotToken), []byte(s.authToken)) != 1 {
		http.Error(w, "unauthorized hook caller", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "failed to read hook payload", http.StatusBadRequest)
		return
	}
	var req HookRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid hook JSON", http.StatusBadRequest)
		return
	}
	resp := s.dispatcher.Dispatch(r.Context(), req)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// CallHookServer sends a HookRequest to a running HookServer and fails closed on PreToolUse when on_failure is block.
func CallHookServer(ctx context.Context, endpoint, authToken string, req HookRequest) (HookResponse, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return failClosedHookResp(req, err), err
	}
	client, targetURL, err := buildHookHTTPClient(endpoint)
	if err != nil {
		return failClosedHookResp(req, err), err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return failClosedHookResp(req, err), err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		httpReq.Header.Set(hookAuthHeader, authToken)
	}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return failClosedHookResp(req, err), err
	}
	defer httpResp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(httpResp.Body, 1<<20))
	if err != nil {
		return failClosedHookResp(req, err), err
	}
	if httpResp.StatusCode != http.StatusOK {
		statusErr := fmt.Errorf("hook server returned HTTP %d: %s", httpResp.StatusCode, strings.TrimSpace(string(raw)))
		return failClosedHookResp(req, statusErr), statusErr
	}
	var resp HookResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return failClosedHookResp(req, err), err
	}
	return resp, nil
}

func buildHookHTTPClient(endpoint string) (*http.Client, string, error) {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return nil, "", errors.New("policy: empty hook server endpoint")
	}
	if strings.HasPrefix(trimmed, "unix://") {
		sockPath := strings.TrimPrefix(trimmed, "unix://")
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		}
		return &http.Client{Transport: tr, Timeout: 10 * time.Second}, "http://unix/hook", nil
	}
	base := strings.TrimRight(trimmed, "/")
	return &http.Client{Timeout: 10 * time.Second}, base + "/hook", nil
}

func failClosedHookResp(req HookRequest, err error) HookResponse {
	onFail := req.OnFailure
	if onFail == "" && req.Event == HookPreToolUse {
		onFail = HookOnFailureBlock
	}
	if onFail == HookOnFailureBlock {
		return HookResponse{
			Event:     req.Event,
			Allowed:   false,
			Action:    InspectionDeny,
			FindingID: "HOOK_TRANSPORT_FAIL_CLOSED",
			Reason:    fmt.Sprintf("hook transport failed (on_failure=block): %v", err),
		}
	}
	return HookResponse{
		Event:    req.Event,
		Allowed:  true,
		Action:   InspectionAllow,
		Warnings: []string{fmt.Sprintf("hook transport warning: %v", err)},
	}
}
