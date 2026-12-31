package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

const (
	mcpProtocolVersion = "2025-03-26"
	mcpToolName        = "agy_bridge"
	rateWindow         = 60 * time.Second
	rateLimit          = 4
	mcpIdleShrinkDelay = 5 * time.Second
)

type mcpServer struct {
	dataDir      string
	settings     pluginSettings
	botID        string
	botName      string
	sessionID    string
	discoverOpts *discoverOptions

	rateMu sync.Mutex
	rates  map[string][]time.Time

	shrinkMu    sync.Mutex
	shrinkTimer *time.Timer
	shrinkGen   uint64
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func newMCPServerFromEnv() *mcpServer {
	var st pluginSettings
	if raw := strings.TrimSpace(os.Getenv("NEOWARP_PLUGIN_SETTINGS")); raw != "" {
		_ = json.Unmarshal([]byte(raw), &st)
	}
	return &mcpServer{
		dataDir:   strings.TrimSpace(os.Getenv("NEOWARP_DATA_DIR")),
		settings:  st,
		botID:     strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID")),
		botName:   strings.TrimSpace(os.Getenv("NEOWARP_BOT_NAME")),
		sessionID: strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID")),
		rates:     make(map[string][]time.Time),
	}
}

func rpcResult(id json.RawMessage, result any) mcpResponse {
	return mcpResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func rpcError(id json.RawMessage, code int, msg string) mcpResponse {
	return mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpError{Code: code, Message: msg}}
}

func rpcToolResult(id json.RawMessage, text string, isErr bool) mcpResponse {
	return rpcResult(id, map[string]any{
		"isError": isErr,
		"content": []map[string]any{{"type": "text", "text": text}},
	})
}

func (s *mcpServer) scheduleIdleShrink() {
	s.shrinkMu.Lock()
	defer s.shrinkMu.Unlock()
	if s.shrinkTimer != nil {
		s.shrinkTimer.Stop()
	}
	s.shrinkGen++
	gen := s.shrinkGen
	s.shrinkTimer = time.AfterFunc(mcpIdleShrinkDelay, func() {
		s.shrinkMu.Lock()
		active := s.shrinkGen == gen
		if active {
			s.shrinkTimer = nil
		}
		s.shrinkMu.Unlock()
		if active {
			debug.FreeOSMemory()
		}
	})
}

func (s *mcpServer) stopIdleShrink() {
	s.shrinkMu.Lock()
	defer s.shrinkMu.Unlock()
	s.shrinkGen++
	if s.shrinkTimer != nil {
		s.shrinkTimer.Stop()
		s.shrinkTimer = nil
	}
}

func (s *mcpServer) serveStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	defer s.stopIdleShrink()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)
	for sc.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req mcpRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcError(json.RawMessage("null"), -32700, "invalid JSON"))
			continue
		}
		resp, send := s.handleRequest(ctx, req)
		if send {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

func (s *mcpServer) handleRequest(ctx context.Context, req mcpRequest) (mcpResponse, bool) {
	id := req.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	isNotif := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "initialize":
		return rpcResult(id, map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "agy-app-bridge", "version": "1.0.0"},
		}), true
	case "notifications/initialized":
		if isNotif {
			return mcpResponse{}, false
		}
		return rpcResult(id, map[string]any{}), true
	case "ping":
		return rpcResult(id, map[string]any{}), true
	case "tools/list":
		return rpcResult(id, map[string]any{
			"tools": []map[string]any{
				{
					"name":        mcpToolName,
					"description": "Bridge to Antigravity App sessions via managed Global Plugin Sidecar & official agentapi send-message.",
					"inputSchema": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"required":             []string{"action"},
						"properties": map[string]any{
							"action": map[string]any{
								"type":        "string",
								"enum":        []string{"status", "sessions", "read_tail", "send"},
								"description": "Bridge action to execute.",
							},
							"params": map[string]any{
								"type":        "object",
								"description": "Optional action-specific parameters (see agy-app-bridge skill).",
							},
						},
					},
				},
			},
		}), true
	case "tools/call":
		return s.handleToolCall(ctx, id, req.Params), true
	default:
		return rpcError(id, -32601, fmt.Sprintf("unknown method %q", req.Method)), true
	}
}

func (s *mcpServer) handleToolCall(ctx context.Context, id, rawParams json.RawMessage) mcpResponse {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil || strings.TrimSpace(p.Name) != mcpToolName {
		return rpcError(id, -32602, fmt.Sprintf("unknown tool %q", p.Name))
	}
	out, err := s.executeAction(ctx, p.Arguments)
	if err != nil {
		return rpcToolResult(id, err.Error(), true)
	}
	encoded, _ := json.Marshal(out)
	return rpcToolResult(id, string(encoded), false)
}

func (s *mcpServer) buildDiscoverOpts() discoverOptions {
	st := loadPersistedState(s.dataDir)
	return buildDiscoverOptions(s.dataDir, s.settings.TargetMode, st.InstalledTargets, s.discoverOpts)
}

func (s *mcpServer) executeAction(ctx context.Context, args map[string]any) (any, error) {
	action := strings.ToLower(strings.TrimSpace(strVal(args["action"])))
	params, _ := args["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	switch action {
	case "status":
		_, statuses := s.inspectFiltered(ctx, strVal(params["target"]))
		return map[string]any{
			"enabled":               true,
			"target_mode":           normalizeTargetMode(s.settings.TargetMode),
			"default_delivery_mode": normalizeDeliveryMode(s.settings.DefaultDeliveryMode),
			"targets":               statuses,
		}, nil
	case "sessions":
		defer s.scheduleIdleShrink()
		t, _, err := s.pickTarget(ctx, strVal(params["target"]), false)
		if err != nil {
			return nil, err
		}
		return querySessions(ctx, s.dataDir, t, sessionQuery{
			ActiveOnly:        boolVal(params["active_only"]),
			RunningOnly:       boolVal(params["running_only"]),
			WorkspaceContains: strVal(params["workspace_contains"]),
			Limit:             intVal(params["limit"]),
		})
	case "read_tail":
		defer s.scheduleIdleShrink()
		convID, err := validateConversationID(strVal(params["conversation_id"]))
		if err != nil {
			return nil, err
		}
		t, _, err := s.pickTarget(ctx, strVal(params["target"]), false)
		if err != nil {
			return nil, err
		}
		items, err := readTranscriptTail(t, convID, intVal(params["limit"]), intVal(params["max_item_chars"]))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"target_id":       t.ID,
			"conversation_id": convID,
			"items":           items,
		}, nil
	case "send":
		return s.handleSend(ctx, params)
	default:
		return nil, fmt.Errorf("unsupported action %q (want status|sessions|read_tail|send)", action)
	}
}

func (s *mcpServer) inspectFiltered(ctx context.Context, filter string) ([]targetEnv, []targetStatus) {
	now := time.Now().UTC()
	all := discoverTargets(ctx, s.buildDiscoverOpts())
	f := strings.ToLower(strings.TrimSpace(filter))
	var matched []targetEnv
	var statuses []targetStatus
	for _, t := range all {
		if f != "" && !strings.EqualFold(t.ID, f) {
			continue
		}
		matched = append(matched, t)
		statuses = append(statuses, inspectTarget(s.dataDir, t, now))
	}
	return matched, statuses
}

func (s *mcpServer) pickTarget(ctx context.Context, requested string, requireOnline bool) (targetEnv, targetStatus, error) {
	targets, statuses := s.inspectFiltered(ctx, requested)
	if len(targets) == 0 {
		if strings.TrimSpace(requested) != "" {
			return targetEnv{}, targetStatus{}, fmt.Errorf("target %q not found", requested)
		}
		return targetEnv{}, targetStatus{}, errors.New("no Antigravity App target available")
	}
	best := 0
	for i, st := range statuses {
		if st.SidecarOnline {
			best = i
			break
		}
		if st.State == stateWaiting && statuses[best].State != stateWaiting {
			best = i
		}
	}
	t, st := targets[best], statuses[best]
	if requireOnline && !st.SidecarOnline {
		hint := "confirm neowarp-agy-bridge is enabled in Antigravity App Plugins or restart Antigravity App once"
		if st.Error != "" {
			hint = st.Error
		}
		return t, st, fmt.Errorf("sidecar for target %q is offline (state=%s): %s", t.ID, st.State, hint)
	}
	return t, st, nil
}

func (s *mcpServer) handleSend(ctx context.Context, params map[string]any) (any, error) {
	convID, err := validateConversationID(strVal(params["conversation_id"]))
	if err != nil {
		return nil, err
	}
	rawMsg := strings.TrimSpace(strVal(params["message"]))
	if rawMsg == "" {
		return nil, errors.New("message is required")
	}
	if len(rawMsg) > maxMessageBytes {
		return nil, fmt.Errorf("message exceeds %d byte limit", maxMessageBytes)
	}
	mode, err := validateDeliveryMode(strVal(params["mode"]), s.settings.DefaultDeliveryMode)
	if err != nil {
		return nil, err
	}
	model, err := validateModel(strVal(params["model"]))
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(strVal(params["title"]))
	if len(title) > 160 {
		title = title[:160]
	}

	t, _, err := s.pickTarget(ctx, strVal(params["target"]), true)
	if err != nil {
		return nil, err
	}
	if !s.allowSend(convID, time.Now().UTC()) {
		return nil, fmt.Errorf("rate limit exceeded (max %d messages / %ds per target conversation)", rateLimit, int(rateWindow.Seconds()))
	}

	body := s.formatAttribution() + "\n" + rawMsg
	if len(body) > maxMessageBytes {
		return nil, fmt.Errorf("message with attribution exceeds %d byte limit", maxMessageBytes)
	}
	pruneExpired(s.dataDir, t.Key, time.Now().UTC())
	queued, err := enqueueMessage(s.dataDir, t.Key, outboxMessage{
		TargetID:       t.ID,
		ConversationID: convID,
		Mode:           mode,
		Title:          title,
		Model:          model,
		Message:        body,
	})
	if err != nil {
		return nil, err
	}

	waitMs := intVal(params["wait_receipt_ms"])
	if waitMs <= 0 {
		waitMs = defaultWaitMs
	}
	rec, got, waitErr := waitReceipt(ctx, s.dataDir, t.Key, queued.MessageID, time.Duration(waitMs)*time.Millisecond)
	if waitErr != nil {
		return nil, waitErr
	}
	if !got {
		return map[string]any{
			"message_id":      queued.MessageID,
			"target_id":       t.ID,
			"conversation_id": convID,
			"mode":            mode,
			"status":          "queued",
		}, nil
	}
	return map[string]any{
		"message_id":      rec.MessageID,
		"target_id":       t.ID,
		"conversation_id": convID,
		"mode":            mode,
		"status":          rec.Status,
		"stderr":          rec.Stderr,
		"sent_at":         rec.SentAt,
	}, nil
}

func (s *mcpServer) allowSend(convID string, now time.Time) bool {
	callerKey := s.sessionID
	if callerKey == "" {
		callerKey = s.botID
	}
	key := callerKey + "\x00" + convID
	cutoff := now.Add(-rateWindow)
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.rates == nil {
		s.rates = make(map[string][]time.Time)
	}
	hist := s.rates[key]
	kept := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= rateLimit {
		s.rates[key] = kept
		return false
	}
	s.rates[key] = append(kept, now)
	return true
}

func (s *mcpServer) formatAttribution() string {
	if s.botID != "" {
		name := s.botName
		if name == "" {
			name = s.botID
		}
		if s.sessionID != "" {
			return fmt.Sprintf("[NeoWarp Bot %q (bot_id=%s, session_id=%s)]", name, s.botID, s.sessionID)
		}
		return fmt.Sprintf("[NeoWarp Bot %q (bot_id=%s)]", name, s.botID)
	}
	if s.sessionID != "" {
		return fmt.Sprintf("[NeoWarp Session %s]", s.sessionID)
	}
	return "[NeoWarp Bot]"
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func intVal(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	default:
		return 0
	}
}
