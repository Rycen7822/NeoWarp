package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

const (
	factoryMCPProtocolVersion = "2025-03-26"
	controlEndpointFilename   = "control-mcp.json"
)

type controlEndpointFile struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	PID   int    `json:"pid"`
}

type localControlServer struct {
	mu       sync.Mutex
	srv      *http.Server
	ln       net.Listener
	filePath string
	token    string
	url      string
	plugin   *Plugin
}

func startLocalControlServer(plugin *Plugin, factoryDataDir string) (*localControlServer, error) {
	var rawTok [32]byte
	if _, err := rand.Read(rawTok[:]); err != nil {
		return nil, fmt.Errorf("generate control token: %w", err)
	}
	token := hex.EncodeToString(rawTok[:])

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen local control endpoint: %w", err)
	}
	cs := &localControlServer{
		ln:       ln,
		filePath: filepath.Join(factoryDataDir, controlEndpointFilename),
		token:    token,
		url:      "http://" + ln.Addr().String() + "/rpc",
		plugin:   plugin,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/rpc", cs.handleHTTP)
	cs.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	rawMeta, err := json.Marshal(controlEndpointFile{URL: cs.url, Token: token, PID: os.Getpid()})
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	tmpPath := cs.filePath + ".tmp"
	if err := os.WriteFile(tmpPath, rawMeta, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	if err := os.Rename(tmpPath, cs.filePath); err != nil {
		_ = os.Remove(tmpPath)
		_ = ln.Close()
		return nil, err
	}

	go func() { _ = cs.srv.Serve(ln) }()
	return cs, nil
}

func (c *localControlServer) Close(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	srv := c.srv
	fp := c.filePath
	c.srv = nil
	c.mu.Unlock()
	if fp != "" {
		_ = os.Remove(fp)
	}
	if srv == nil {
		return nil
	}
	shutCtx, cancel := context.WithTimeout(ctxOrBg(ctx), time.Second)
	defer cancel()
	return srv.Shutdown(shutCtx)
}

type localRPCRequest struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
	BotID  string          `json:"bot_id,omitempty"`
}

type localRPCResponse struct {
	Result any            `json:"result,omitempty"`
	Error  *wire.RPCError `json:"error,omitempty"`
}

func (c *localControlServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(auth), []byte(c.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeLocalRPC(w, localRPCResponse{Error: &wire.RPCError{Code: wire.ErrCodeParseError, Message: err.Error()}})
		return
	}
	var req localRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeLocalRPC(w, localRPCResponse{Error: &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: err.Error()}})
		return
	}
	if !isAllowedBotMCPMethod(req.Method) {
		writeLocalRPC(w, localRPCResponse{
			Error: &wire.RPCError{Code: wire.ErrCodeForbidden, Message: "method forbidden for bot supervisor: " + req.Method},
		})
		return
	}

	params := req.Params
	if req.Method == wire.MethodFactoryApprovalDecide {
		sanitized, serr := forceBotCallerOnApproval(params, req.BotID)
		if serr != nil {
			writeLocalRPC(w, localRPCResponse{Error: &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: serr.Error()}})
			return
		}
		params = sanitized
	}

	res, rpcErr := c.plugin.HandleRPC(r.Context(), req.Method, params)
	writeLocalRPC(w, localRPCResponse{Result: res, Error: rpcErr})
}

func isAllowedBotMCPMethod(method string) bool {
	switch method {
	case wire.MethodFactoryList,
		wire.MethodFactoryGet,
		wire.MethodFactoryRunStart,
		wire.MethodFactoryRunList,
		wire.MethodFactoryRunGet,
		wire.MethodFactoryRunPause,
		wire.MethodFactoryRunResume,
		wire.MethodFactoryRunCancel,
		wire.MethodFactoryIssueWakeup,
		wire.MethodFactoryQuotaSummary,
		wire.MethodFactoryBrakeStatus,
		wire.MethodFactoryApprovalList,
		wire.MethodFactoryApprovalDecide:
		return true
	default:
		return false
	}
}

func forceBotCallerOnApproval(raw json.RawMessage, botID string) (json.RawMessage, error) {
	var p wire.ApprovalDecideParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	actor := "bot:" + firstString(botID, "supervisor")
	p.CallerKind = wire.CallerBot
	p.Actor = actor
	return json.Marshal(p)
}

func writeLocalRPC(w http.ResponseWriter, resp localRPCResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

type mcpRPCReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *wire.RPCError  `json:"error,omitempty"`
}

type factoryMCPServer struct {
	dataDir    string
	controlURL string
	token      string
	botID      string
	httpClient *http.Client
}

func newFactoryMCPServerFromEnv() *factoryMCPServer {
	dataDir := firstString(os.Getenv("NEOWARP_DATA_DIR"), os.Getenv("NEOWARP_ADE_DATA_DIR"))
	return &factoryMCPServer{
		dataDir:    dataDir,
		controlURL: strings.TrimSpace(os.Getenv("NEOWARP_FACTORY_CONTROL_URL")),
		token:      strings.TrimSpace(os.Getenv("NEOWARP_FACTORY_CONTROL_TOKEN")),
		botID:      firstString(os.Getenv("NEOWARP_BOT_ID"), "supervisor"),
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

func runMCP() int {
	mcpOut := os.Stdout
	os.Stdout = os.Stderr
	srv := newFactoryMCPServerFromEnv()
	if err := srv.serveStdio(context.Background(), os.Stdin, mcpOut); err != nil {
		fmt.Fprintf(os.Stderr, "factory mcp error: %v\n", err)
		return 1
	}
	return 0
}

func (s *factoryMCPServer) serveStdio(ctx context.Context, r io.Reader, w io.Writer) error {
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
		var req mcpRPCReq
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(mcpRPCResp{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &wire.RPCError{Code: wire.ErrCodeParseError, Message: "invalid JSON"},
			})
			continue
		}
		resp, send := s.handleMCPRequest(ctx, req)
		if send {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

func (s *factoryMCPServer) handleMCPRequest(ctx context.Context, req mcpRPCReq) (mcpRPCResp, bool) {
	id := req.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	isNotif := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "initialize":
		return mcpRPCResp{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"protocolVersion": factoryMCPProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": "neowarp-factory", "version": PluginVersion},
			},
		}, true
	case "notifications/initialized":
		if isNotif {
			return mcpRPCResp{}, false
		}
		return mcpRPCResp{JSONRPC: "2.0", ID: id, Result: map[string]any{}}, true
	case "ping":
		return mcpRPCResp{JSONRPC: "2.0", ID: id, Result: map[string]any{}}, true
	case "tools/list":
		return mcpRPCResp{JSONRPC: "2.0", ID: id, Result: map[string]any{"tools": factoryMCPToolDefs()}}, true
	case "tools/call":
		return s.handleMCPToolCall(ctx, id, req.Params), true
	default:
		if isNotif && strings.HasPrefix(req.Method, "notifications/") {
			return mcpRPCResp{}, false
		}
		return mcpRPCResp{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &wire.RPCError{Code: wire.ErrCodeMethodNotFound, Message: "unknown method: " + req.Method},
		}, true
	}
}

func (s *factoryMCPServer) handleMCPToolCall(ctx context.Context, id, rawParams json.RawMessage) mcpRPCResp {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return mcpRPCResp{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: err.Error()},
		}
	}
	args := p.Arguments
	if args == nil {
		args = map[string]any{}
	}
	out, rpcErr := s.dispatchTool(ctx, strings.TrimSpace(p.Name), args)
	if rpcErr != nil {
		errPayload, _ := json.Marshal(rpcErr)
		return mcpRPCResp{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"isError": true,
				"content": []map[string]any{{"type": "text", "text": string(errPayload)}},
			},
		}
	}
	encoded, _ := json.Marshal(out)
	return mcpRPCResp{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"isError": false,
			"content": []map[string]any{{"type": "text", "text": string(encoded)}},
		},
	}
}

func (s *factoryMCPServer) dispatchTool(ctx context.Context, name string, args map[string]any) (any, *wire.RPCError) {
	switch name {
	case "factory_list":
		return s.callPlugin(ctx, wire.MethodFactoryList, map[string]any{})
	case "factory_run_start":
		return s.callPlugin(ctx, wire.MethodFactoryRunStart, args)
	case "factory_run_status":
		if rid := mcpStr(args["run_id"]); rid != "" {
			return s.callPlugin(ctx, wire.MethodFactoryRunGet, map[string]any{"run_id": rid})
		}
		return s.callPlugin(ctx, wire.MethodFactoryRunList, args)
	case "factory_run_pause":
		return s.callPlugin(ctx, wire.MethodFactoryRunPause, args)
	case "factory_run_resume":
		return s.callPlugin(ctx, wire.MethodFactoryRunResume, args)
	case "factory_stage_retry":
		if iid := mcpStr(args["issue_id"]); iid != "" {
			return s.callPlugin(ctx, wire.MethodFactoryIssueWakeup, map[string]any{
				"factory_id": mcpStr(args["factory_id"]),
				"issue_id":   iid,
				"agent_id":   mcpStr(args["agent_id"]),
				"source":     "bot_supervisor",
				"reason":     firstString(mcpStr(args["reason"]), "bot_retry"),
			})
		}
		return s.callPlugin(ctx, wire.MethodFactoryRunCancel, args)
	case "factory_run_summary":
		return s.buildRunSummary(ctx, args)
	case "factory_approve_low_risk":
		risk := wire.RiskLevel(strings.ToUpper(mcpStr(args["risk_level"])))
		if risk == wire.RiskL3 {
			return nil, &wire.RPCError{
				Code:    wire.ErrCodeForbidden,
				Message: "bot supervisor cannot approve L3 human-redline actions",
			}
		}
		if risk == "" {
			risk = wire.RiskL1
		}
		return s.callPlugin(ctx, wire.MethodFactoryApprovalDecide, wire.ApprovalDecideParams{
			ApprovalID: mcpStr(args["approval_id"]),
			Decision:   wire.ApprovalDecision(strings.ToLower(mcpStr(args["decision"]))),
			RiskLevel:  risk,
			CallerKind: wire.CallerBot,
			Actor:      "bot:" + s.botID,
			Comment:    mcpStr(args["comment"]),
		})
	default:
		return nil, &wire.RPCError{Code: wire.ErrCodeMethodNotFound, Message: "unknown tool: " + name}
	}
}

func (s *factoryMCPServer) buildRunSummary(ctx context.Context, args map[string]any) (any, *wire.RPCError) {
	fid := mcpStr(args["factory_id"])
	rid := mcpStr(args["run_id"])
	summary := map[string]any{"factory_id": fid}
	if rid != "" {
		runDetail, err := s.callPlugin(ctx, wire.MethodFactoryRunGet, map[string]any{"run_id": rid})
		if err != nil {
			return nil, err
		}
		summary["run"] = runDetail
	} else {
		runs, err := s.callPlugin(ctx, wire.MethodFactoryRunList, map[string]any{"factory_id": fid, "limit": 10})
		if err != nil {
			return nil, err
		}
		summary["runs"] = runs
	}
	if fid != "" {
		if quota, err := s.callPlugin(ctx, wire.MethodFactoryQuotaSummary, map[string]any{"factory_id": fid}); err == nil {
			summary["quota"] = quota
		}
		if approvals, err := s.callPlugin(ctx, wire.MethodFactoryApprovalList, map[string]any{
			"factory_id": fid, "status": "pending",
		}); err == nil {
			summary["pending_approvals"] = approvals
		}
	}
	return summary, nil
}

func (s *factoryMCPServer) callPlugin(ctx context.Context, method string, params any) (any, *wire.RPCError) {
	endpoint, token, err := s.resolveControlEndpoint()
	if err != nil {
		return nil, &wire.RPCError{Code: wire.ErrCodeInternal, Message: err.Error()}
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return nil, &wire.RPCError{Code: wire.ErrCodeInvalidParams, Message: err.Error()}
	}
	payload, err := json.Marshal(localRPCRequest{
		Method: method,
		Params: rawParams,
		BotID:  s.botID,
	})
	if err != nil {
		return nil, &wire.RPCError{Code: wire.ErrCodeInternal, Message: err.Error()}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, &wire.RPCError{Code: wire.ErrCodeInternal, Message: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, &wire.RPCError{Code: wire.ErrCodeInternal, Message: "connect factory control endpoint: " + err.Error()}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, &wire.RPCError{Code: wire.ErrCodeInternal, Message: err.Error()}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &wire.RPCError{Code: wire.ErrCodeForbidden, Message: strings.TrimSpace(string(body))}
	}
	var rpcResp localRPCResponse
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		return nil, &wire.RPCError{Code: wire.ErrCodeInternal, Message: fmt.Sprintf("decode factory response: %v", err)}
	}
	if rpcResp.Error != nil {
		return nil, rpcResp.Error
	}
	return rpcResp.Result, nil
}

func (s *factoryMCPServer) resolveControlEndpoint() (string, string, error) {
	if s.controlURL != "" && s.token != "" {
		return s.controlURL, s.token, nil
	}
	if s.dataDir == "" {
		return "", "", errors.New("factory plugin control endpoint unavailable (NEOWARP_DATA_DIR not set)")
	}
	fp := filepath.Join(s.dataDir, "factory", controlEndpointFilename)
	raw, err := os.ReadFile(fp)
	if err != nil {
		return "", "", fmt.Errorf("factory plugin is not running (%w)", err)
	}
	var meta controlEndpointFile
	if err := json.Unmarshal(raw, &meta); err != nil || meta.URL == "" || meta.Token == "" {
		return "", "", errors.New("corrupt factory control endpoint metadata")
	}
	return meta.URL, meta.Token, nil
}

func mcpStr(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func factoryMCPToolDefs() []map[string]any {
	objSchema := func(req []string, props map[string]any) map[string]any {
		return map[string]any{
			"type":       "object",
			"required":   req,
			"properties": props,
		}
	}
	strProp := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	return []map[string]any{
		{
			"name":        "factory_list",
			"description": "List registered NeoWarp Software Factories.",
			"inputSchema": objSchema(nil, map[string]any{}),
		},
		{
			"name":        "factory_run_start",
			"description": "Start a frozen blueprint run on a registered Factory.",
			"inputSchema": objSchema([]string{"factory_id"}, map[string]any{
				"factory_id":       strProp("Factory identifier."),
				"root_dir":         strProp("Blueprint root directory."),
				"definition_id":    strProp("Optional compiled definition ID."),
				"work_dir":         strProp("Target Git repository or worktree directory."),
				"base_ref":         strProp("Optional Git base ref."),
				"origin_dedup_key": strProp("Optional idempotency key."),
			}),
		},
		{
			"name":        "factory_run_status",
			"description": "Inspect one blueprint run by run_id or list runs for factory_id.",
			"inputSchema": objSchema(nil, map[string]any{
				"run_id":     strProp("Specific blueprint run ID."),
				"factory_id": strProp("Factory ID when listing runs."),
				"status":     strProp("Optional run status filter."),
			}),
		},
		{
			"name":        "factory_run_pause",
			"description": "Pause an active blueprint run safely via control_epoch CAS.",
			"inputSchema": objSchema([]string{"run_id"}, map[string]any{
				"run_id": strProp("Blueprint run ID."),
				"reason": strProp("Pause reason."),
			}),
		},
		{
			"name":        "factory_run_resume",
			"description": "Resume a paused blueprint run.",
			"inputSchema": objSchema([]string{"run_id"}, map[string]any{
				"run_id": strProp("Blueprint run ID."),
			}),
		},
		{
			"name":        "factory_stage_retry",
			"description": "Retry a stalled issue wakeup or cancel a stuck stage run.",
			"inputSchema": objSchema([]string{"factory_id"}, map[string]any{
				"factory_id": strProp("Factory identifier."),
				"issue_id":   strProp("Issue identifier to re-wake."),
				"run_id":     strProp("Stage run ID to cancel/release."),
				"agent_id":   strProp("Optional worker agent ID."),
				"reason":     strProp("Retry reason."),
			}),
		},
		{
			"name":        "factory_run_summary",
			"description": "Summarize run status, Token+Turn quota usage, and pending approvals.",
			"inputSchema": objSchema([]string{"factory_id"}, map[string]any{
				"factory_id": strProp("Factory identifier."),
				"run_id":     strProp("Optional specific blueprint run ID."),
			}),
		},
		{
			"name":        "factory_approve_low_risk",
			"description": "Approve or reject L1/L2 low-risk tool confirmations (L3 always 403).",
			"inputSchema": objSchema([]string{"approval_id", "decision"}, map[string]any{
				"approval_id": strProp("Pending approval ID."),
				"decision":    map[string]any{"type": "string", "enum": []string{"approve", "reject"}},
				"risk_level":  map[string]any{"type": "string", "enum": []string{"L1", "L2"}},
				"comment":     strProp("Optional approval note."),
			}),
		},
	}
}
