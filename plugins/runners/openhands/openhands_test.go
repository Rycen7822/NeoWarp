package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeOpenHandsServer struct {
	srv *httptest.Server

	mu                 sync.Mutex
	serverVersion      string
	serverProtoVersion int
	expectedAPIKey     string
	wsQueries          []url.Values
	wsAuthFrames       []map[string]any
	wsAuthHeaders      []string
	pauseCalls         []string
	resumeCalls        []string
	resumeSnapshots    []string
	destroyCalls       []string
	shellCalls         []map[string]any
	shellResponder     func(req map[string]any) map[string]any
	wsScript           func(conn *fakeWSServerConn, afterSeq string, authFrame map[string]any)
	totalRequests      atomic.Int64
	activeWS           atomic.Int64
}

type fakeWSServerConn struct {
	conn net.Conn
	br   *bufio.Reader
	mu   sync.Mutex
}

func (c *fakeWSServerConn) readText() ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return nil, err
	}
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, mask[:]); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return nil, err
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i&3]
		}
	}
	return payload, nil
}

func (c *fakeWSServerConn) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.writeFrame(wsOpText, raw)
}

func (c *fakeWSServerConn) writeFrame(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	header := make([]byte, 0, 10)
	header = append(header, 0x80|(opcode&0x0F))
	n := len(payload)
	switch {
	case n <= 125:
		header = append(header, byte(n))
	case n <= 65535:
		header = append(header, 126, byte(n>>8), byte(n))
	default:
		header = append(header, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, ext[:]...)
	}
	if _, err := c.conn.Write(header); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func (c *fakeWSServerConn) close() {
	_ = c.conn.Close()
}

func newFakeOpenHandsServer(t *testing.T, version, apiKey string) *fakeOpenHandsServer {
	t.Helper()
	f := &fakeOpenHandsServer{
		serverVersion:  version,
		expectedAPIKey: apiKey,
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handleHTTP))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOpenHandsServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	f.totalRequests.Add(1)

	if strings.HasPrefix(r.URL.Path, "/sockets/session/") {
		f.handleWS(w, r)
		return
	}

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/server_info":
		f.mu.Lock()
		ver := f.serverVersion
		protoVer := f.serverProtoVersion
		f.mu.Unlock()
		resp := map[string]any{"version": ver}
		if protoVer != 0 {
			resp["protocol_version"] = protoVer
		}
		writeJSONResp(w, http.StatusOK, resp)

	case r.Method == http.MethodPost && r.URL.Path == "/api/conversations":
		if !f.checkAuth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		writeJSONResp(w, http.StatusCreated, map[string]any{
			"id":         "conv-101",
			"sandbox_id": "sbx-101",
		})

	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/conversations/") && strings.HasSuffix(r.URL.Path, "/events"):
		if !f.checkAuth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		writeJSONResp(w, http.StatusOK, map[string]any{"ok": true})

	case r.Method == http.MethodPost && r.URL.Path == "/v2/agents/sessions":
		if !f.checkAuth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		writeJSONResp(w, http.StatusCreated, map[string]any{
			"session": map[string]any{"id": "mars-sess-9"},
		})

	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pause"):
		if !f.checkAuth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.pauseCalls = append(f.pauseCalls, r.URL.Path)
		f.mu.Unlock()
		writeJSONResp(w, http.StatusOK, map[string]any{
			"paused":      true,
			"snapshot_id": "snap-cloud-77",
		})

	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/resume"):
		if !f.checkAuth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.resumeCalls = append(f.resumeCalls, r.URL.Path)
		f.resumeSnapshots = append(f.resumeSnapshots, body["snapshot_id"])
		f.mu.Unlock()
		writeJSONResp(w, http.StatusOK, map[string]any{"resumed": true})

	case r.Method == http.MethodDelete &&
		(strings.HasPrefix(r.URL.Path, "/api/conversations/") || strings.HasPrefix(r.URL.Path, "/v2/agents/sessions/")):
		if !f.checkAuth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.destroyCalls = append(f.destroyCalls, r.URL.Path)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodPost && r.URL.Path == "/api/bash/execute_bash_command":
		if !f.checkAuth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.shellCalls = append(f.shellCalls, req)
		responder := f.shellResponder
		f.mu.Unlock()
		if responder != nil {
			writeJSONResp(w, http.StatusOK, responder(req))
			return
		}
		writeJSONResp(w, http.StatusOK, map[string]any{"exit_code": 0, "stdout": "ok"})

	default:
		http.NotFound(w, r)
	}
}

func (f *fakeOpenHandsServer) checkAuth(r *http.Request) bool {
	if f.expectedAPIKey == "" {
		return true
	}
	if r.Header.Get("X-Session-API-Key") == f.expectedAPIKey {
		return true
	}
	return r.Header.Get("Authorization") == "Bearer "+f.expectedAPIKey
}

func (f *fakeOpenHandsServer) handleWS(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "missing websocket key", http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	f.activeWS.Add(1)
	defer func() {
		f.activeWS.Add(-1)
		_ = conn.Close()
	}()

	accept := computeWSAccept(key)
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	_, _ = rw.WriteString("Upgrade: websocket\r\n")
	_, _ = rw.WriteString("Connection: Upgrade\r\n")
	_, _ = rw.WriteString("Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
	if err := rw.Flush(); err != nil {
		return
	}

	wsConn := &fakeWSServerConn{conn: conn, br: rw.Reader}
	f.mu.Lock()
	f.wsQueries = append(f.wsQueries, r.URL.Query())
	f.wsAuthHeaders = append(f.wsAuthHeaders, r.Header.Get("Authorization"))
	script := f.wsScript
	f.mu.Unlock()

	var authFrame map[string]any
	if f.expectedAPIKey != "" && r.Header.Get("Authorization") == "" {
		rawAuth, err := wsConn.readText()
		if err != nil {
			return
		}
		_ = json.Unmarshal(rawAuth, &authFrame)
		f.mu.Lock()
		f.wsAuthFrames = append(f.wsAuthFrames, authFrame)
		f.mu.Unlock()
		if authFrame["type"] != "auth" || authFrame["session_api_key"] != f.expectedAPIKey {
			var closePayload [2]byte
			binary.BigEndian.PutUint16(closePayload[:], 4001)
			_ = wsConn.writeFrame(wsOpClose, closePayload[:])
			return
		}
	}

	if script != nil {
		script(wsConn, r.URL.Query().Get("after_seq"), authFrame)
	}
}

func writeJSONResp(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestInitializeFailClosed(t *testing.T) {
	oldSrv := newFakeOpenHandsServer(t, "1.60.0", "")
	c := NewClient(oldSrv.srv.Client())
	res := c.Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings: map[string]any{
			"server_url":         oldSrv.srv.URL,
			"min_server_version": "1.71.1",
		},
	})
	if res.Compatible {
		t.Fatalf("expected incompatible for version 1.60.0, got compatible: %+v", res)
	}
	if res.UpstreamVersion != "1.60.0" {
		t.Fatalf("expected upstream version 1.60.0, got %q", res.UpstreamVersion)
	}

	unknownSrv := newFakeOpenHandsServer(t, "unknown", "")
	resUnknown := NewClient(unknownSrv.srv.Client()).Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings:        map[string]any{"server_url": unknownSrv.srv.URL},
	})
	if resUnknown.Compatible {
		t.Fatalf("expected fail-closed for unknown version, got %+v", resUnknown)
	}

	protoMismatch := newFakeOpenHandsServer(t, "1.73.1", "")
	protoMismatch.serverProtoVersion = 2
	resProto := NewClient(protoMismatch.srv.Client()).Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings:        map[string]any{"server_url": protoMismatch.srv.URL},
	})
	if resProto.Compatible {
		t.Fatalf("expected fail-closed for upstream protocol_version=2, got %+v", resProto)
	}

	resBadClientProto := NewClient(protoMismatch.srv.Client()).Initialize(context.Background(), InitializeParams{
		ProtocolVersion: 99,
		Settings:        map[string]any{"server_url": protoMismatch.srv.URL},
	})
	if resBadClientProto.Compatible {
		t.Fatalf("expected fail-closed for client protocol_version=99, got %+v", resBadClientProto)
	}

	closedSrv := httptest.NewServer(http.NewServeMux())
	closedURL := closedSrv.URL
	closedSrv.Close()
	resDown := NewClient(nil).Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings:        map[string]any{"server_url": closedURL, "request_timeout_ms": 500},
	})
	if resDown.Compatible {
		t.Fatalf("expected fail-closed when upstream is unreachable, got %+v", resDown)
	}

	okSrv := newFakeOpenHandsServer(t, "1.73.1", "tok-ok")
	okRes := NewClient(okSrv.srv.Client()).Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings: map[string]any{
			"server_url":      okSrv.srv.URL,
			"api_key":         "tok-ok",
			"deployment_mode": ModeCloud,
		},
	})
	if !okRes.Compatible || okRes.UpstreamVersion != "1.73.1" || okRes.SandboxTier != 4 {
		t.Fatalf("expected compatible tier 4 result, got %+v", okRes)
	}
	if !okRes.Capabilities.PauseResume || !okRes.Capabilities.SecretLookup || !okRes.Capabilities.Snapshot {
		t.Fatalf("expected full capabilities, got %+v", okRes.Capabilities)
	}
}

func TestExecStageFirstFrameAuthAndReplayIgnoresStaleTransient(t *testing.T) {
	const secretToken = "oh-secret-token-98765"
	srv := newFakeOpenHandsServer(t, "1.73.1", secretToken)
	srv.wsScript = func(conn *fakeWSServerConn, _ string, _ map[string]any) {
		_ = conn.writeJSON(map[string]any{"type": "sync", "from_seq": 3, "through_seq": 4})
		_ = conn.writeJSON(map[string]any{
			"type": "transient",
			"event": map[string]any{
				"kind":  "ConversationStateUpdateEvent",
				"key":   "full_state",
				"value": map[string]any{"execution_status": "finished"},
			},
		})
		_ = conn.writeJSON(map[string]any{
			"type": "durable",
			"seq":  3,
			"event": map[string]any{
				"kind":  "ConversationStateUpdateEvent",
				"key":   "execution_status",
				"value": "running",
			},
		})
		_ = conn.writeJSON(map[string]any{
			"type": "durable",
			"seq":  4,
			"event": map[string]any{
				"kind":  "ConversationStateUpdateEvent",
				"key":   "execution_status",
				"value": "running",
			},
		})
		_ = conn.writeJSON(map[string]any{
			"type": "transient",
			"event": map[string]any{
				"kind":  "ConversationStateUpdateEvent",
				"key":   "full_state",
				"value": map[string]any{"execution_status": "finished"},
			},
		})
		_ = conn.writeJSON(map[string]any{
			"type":    "delta",
			"item_id": "msg-5",
			"order":   1,
			"kind":    "text",
			"content": "partial ",
		})
		_ = conn.writeJSON(map[string]any{
			"type": "durable",
			"seq":  5,
			"event": map[string]any{
				"kind": "MessageEvent",
				"llm_message": map[string]any{
					"role":    "assistant",
					"content": []map[string]string{{"type": "text", "text": "verified output after replay"}},
				},
			},
		})
		_ = conn.writeJSON(map[string]any{
			"type": "durable",
			"seq":  6,
			"event": map[string]any{
				"kind": "ConversationStateUpdateEvent",
				"key":  "stats",
				"value": map[string]any{
					"usage_to_metrics": map[string]any{
						"default": map[string]any{
							"accumulated_token_usage": map[string]any{
								"prompt_tokens":     1200,
								"completion_tokens": 350,
								"cache_read_tokens": 400,
							},
						},
					},
				},
			},
		})
		_ = conn.writeJSON(map[string]any{
			"type": "durable",
			"seq":  7,
			"event": map[string]any{
				"kind":  "ConversationStateUpdateEvent",
				"key":   "execution_status",
				"value": "finished",
			},
		})
	}

	c := NewClient(srv.srv.Client())
	var eventsMu sync.Mutex
	var events []StreamEventNotification
	c.SetEventEmitter(func(ev StreamEventNotification) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	})

	initRes := c.Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings: map[string]any{
			"server_url": srv.srv.URL + "?token=must-be-stripped",
			"api_key":    secretToken,
		},
	})
	if !initRes.Compatible {
		t.Fatalf("initialize failed: %+v", initRes)
	}

	res, err := c.ExecStage(context.Background(), ExecStageParams{
		EnvID:      "conv-101",
		StageRunID: "stage-42",
		AfterSeq:   2,
		TimeoutMs:  5000,
	})
	if err != nil {
		t.Fatalf("ExecStage failed: %v", err)
	}
	if res.ExitCode != 0 || res.LastSeq != 7 {
		t.Fatalf("expected exit 0 and last_seq 7 after ignoring stale transients, got %+v", res)
	}
	if res.Output != "verified output after replay" {
		t.Fatalf("unexpected stage output: %q", res.Output)
	}
	if res.InputTokens != 1200 || res.OutputTokens != 350 || res.CachedInputTokens != 400 {
		t.Fatalf("unexpected token accounting: %+v", res)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.wsQueries) != 1 {
		t.Fatalf("expected 1 websocket dial, got %d", len(srv.wsQueries))
	}
	q := srv.wsQueries[0]
	if q.Get("after_seq") != "2" {
		t.Fatalf("expected after_seq=2, got %q", q.Get("after_seq"))
	}
	if len(q) != 1 || strings.Contains(q.Encode(), secretToken) {
		t.Fatalf("security violation: unexpected query params %q", q.Encode())
	}
	if len(srv.wsAuthFrames) != 1 || srv.wsAuthFrames[0]["type"] != "auth" || srv.wsAuthFrames[0]["session_api_key"] != secretToken {
		t.Fatalf("expected first-frame auth with token, got %+v", srv.wsAuthFrames)
	}

	eventsMu.Lock()
	defer eventsMu.Unlock()
	if len(events) < 4 {
		t.Fatalf("expected streamed notifications, got %d", len(events))
	}
	for _, ev := range events {
		if ev.Kind == "transient" {
			t.Fatalf("stale transient snapshot should have been ignored, got %+v", ev)
		}
	}
}

func TestCloudPauseResumeSnapshotZeroIdlePollingAndDestroy(t *testing.T) {
	srv := newFakeOpenHandsServer(t, "1.73.1", "tok-cloud")
	srv.wsScript = func(conn *fakeWSServerConn, _ string, _ map[string]any) {
		_ = conn.writeJSON(map[string]any{"type": "sync", "from_seq": nil, "through_seq": nil})
		_ = conn.writeJSON(map[string]any{
			"type": "durable",
			"seq":  1,
			"event": map[string]any{
				"kind":  "ConversationStateUpdateEvent",
				"key":   "execution_status",
				"value": "finished",
			},
		})
	}

	c := NewClient(srv.srv.Client())
	if res := c.Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings: map[string]any{
			"server_url":      srv.srv.URL,
			"api_key":         "tok-cloud",
			"deployment_mode": ModeCloud,
		},
	}); !res.Compatible {
		t.Fatalf("initialize failed: %+v", res)
	}

	prep, err := c.PrepareEnv(context.Background(), PrepareEnvParams{
		EnvID:        "env-cloud-1",
		WorkspaceDir: "/workspace/repo",
	})
	if err != nil || prep.SandboxTier != 4 {
		t.Fatalf("PrepareEnv failed: %+v, err=%v", prep, err)
	}

	stageRes, err := c.ExecStage(context.Background(), ExecStageParams{
		EnvID:      "env-cloud-1",
		StageRunID: "stage-1",
		Prompt:     "implement feature",
		TimeoutMs:  5000,
	})
	if err != nil || stageRes.ExitCode != 0 {
		t.Fatalf("ExecStage failed: %+v, err=%v", stageRes, err)
	}

	pauseRes, err := c.Pause(context.Background(), PauseParams{
		EnvID:  "env-cloud-1",
		Reason: "waiting_human",
	})
	if err != nil || !pauseRes.Paused || pauseRes.SnapshotID != "snap-cloud-77" {
		t.Fatalf("Pause failed: %+v, err=%v", pauseRes, err)
	}

	countAfterPause := srv.totalRequests.Load()
	time.Sleep(150 * time.Millisecond)
	if got := srv.totalRequests.Load(); got != countAfterPause {
		t.Fatalf("zero-idle-polling violated while paused: requests rose from %d to %d", countAfterPause, got)
	}
	if active := srv.activeWS.Load(); active != 0 {
		t.Fatalf("expected zero active websockets while paused, got %d", active)
	}

	if _, err := c.Resume(context.Background(), ResumeParams{
		EnvID:      "env-cloud-1",
		SnapshotID: "wrong-snapshot",
	}); err == nil {
		t.Fatal("expected fail-closed error on mismatched snapshot_id")
	}

	resumeRes, err := c.Resume(context.Background(), ResumeParams{
		EnvID:      "env-cloud-1",
		SnapshotID: pauseRes.SnapshotID,
	})
	if err != nil || !resumeRes.Resumed {
		t.Fatalf("Resume failed: %+v, err=%v", resumeRes, err)
	}

	destroyRes, err := c.Destroy(context.Background(), DestroyParams{EnvID: "env-cloud-1", Force: true})
	if err != nil || !destroyRes.Destroyed {
		t.Fatalf("Destroy failed: %+v, err=%v", destroyRes, err)
	}

	countAfterDestroy := srv.totalRequests.Load()
	time.Sleep(100 * time.Millisecond)
	if got := srv.totalRequests.Load(); got != countAfterDestroy {
		t.Fatalf("zero-idle-polling violated after destroy: requests rose from %d to %d", countAfterDestroy, got)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.pauseCalls) != 1 || srv.pauseCalls[0] != "/api/v1/sandboxes/sbx-101/pause" {
		t.Fatalf("unexpected pause calls: %+v", srv.pauseCalls)
	}
	if len(srv.resumeCalls) != 1 || srv.resumeCalls[0] != "/api/v1/sandboxes/sbx-101/resume" {
		t.Fatalf("unexpected resume calls: %+v", srv.resumeCalls)
	}
	if len(srv.resumeSnapshots) != 1 || srv.resumeSnapshots[0] != "snap-cloud-77" {
		t.Fatalf("unexpected resume snapshots: %+v", srv.resumeSnapshots)
	}
	if len(srv.destroyCalls) != 1 || srv.destroyCalls[0] != "/api/conversations/conv-101" {
		t.Fatalf("unexpected destroy calls: %+v", srv.destroyCalls)
	}
}

func TestMARSMicroVMPauseResumeAndDestroy(t *testing.T) {
	srv := newFakeOpenHandsServer(t, "1.73.1", "tok-mars")
	c := NewClient(srv.srv.Client())
	initRes := c.Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings: map[string]any{
			"server_url":           srv.srv.URL,
			"api_key":              "tok-mars",
			"deployment_mode":      ModeMARSMicroVM,
			"mars_agent_config_id": "cfg-mars-1",
		},
	})
	if !initRes.Compatible || initRes.SandboxTier != 5 {
		t.Fatalf("expected compatible MARS Tier 5, got %+v", initRes)
	}

	if _, err := c.PrepareEnv(context.Background(), PrepareEnvParams{EnvID: "mars-env-1"}); err != nil {
		t.Fatalf("PrepareEnv failed: %v", err)
	}
	pauseRes, err := c.Pause(context.Background(), PauseParams{EnvID: "mars-env-1", Reason: "waiting_human"})
	if err != nil || !pauseRes.Paused {
		t.Fatalf("MARS pause failed: %+v, err=%v", pauseRes, err)
	}
	if _, err := c.Resume(context.Background(), ResumeParams{EnvID: "mars-env-1", SnapshotID: pauseRes.SnapshotID}); err != nil {
		t.Fatalf("MARS resume failed: %v", err)
	}
	if _, err := c.Destroy(context.Background(), DestroyParams{EnvID: "mars-env-1"}); err != nil {
		t.Fatalf("MARS destroy failed: %v", err)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.pauseCalls) != 1 || srv.pauseCalls[0] != "/v2/agents/sessions/mars-sess-9/pause" {
		t.Fatalf("unexpected MARS pause endpoint: %+v", srv.pauseCalls)
	}
	if len(srv.resumeCalls) != 1 || srv.resumeCalls[0] != "/v2/agents/sessions/mars-sess-9/resume" {
		t.Fatalf("unexpected MARS resume endpoint: %+v", srv.resumeCalls)
	}
	if len(srv.destroyCalls) != 1 || srv.destroyCalls[0] != "/v2/agents/sessions/mars-sess-9" {
		t.Fatalf("unexpected MARS destroy endpoint: %+v", srv.destroyCalls)
	}
}

func TestLookupSecretReverseRPCAndAdapter(t *testing.T) {
	srv := newFakeOpenHandsServer(t, "1.73.1", "resolved-mem-key")
	c := NewClient(srv.srv.Client())

	var calls []SecretLookupParams
	c.SetSecretLookup(func(_ context.Context, req SecretLookupParams) (SecretLookupResult, error) {
		calls = append(calls, req)
		switch req.Key {
		case "OPENHANDS_KEY_REF":
			return SecretLookupResult{Found: true, Value: "resolved-mem-key"}, nil
		case "GITHUB_TOKEN":
			return SecretLookupResult{Found: true, Value: "ghp_ephemeral_mem_only"}, nil
		default:
			return SecretLookupResult{Found: false}, nil
		}
	})

	initRes := c.Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings: map[string]any{
			"server_url":         srv.srv.URL,
			"api_key_secret_ref": "OPENHANDS_KEY_REF",
		},
	})
	if !initRes.Compatible {
		t.Fatalf("expected initialize via reverse-RPC secret lookup to succeed, got %+v", initRes)
	}

	handler := c.ServeLookupSecret("env:1", map[string]struct{}{"GITHUB_TOKEN": {}}, "ephemeral-bearer")
	recUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/api/settings/secrets/GITHUB_TOKEN", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recUnauth.Code)
	}

	reqForbid := httptest.NewRequest(http.MethodGet, "/api/settings/secrets/OTHER_KEY", nil)
	reqForbid.Header.Set("X-Session-API-Key", "ephemeral-bearer")
	recForbid := httptest.NewRecorder()
	handler.ServeHTTP(recForbid, reqForbid)
	if recForbid.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-allowlisted key, got %d", recForbid.Code)
	}

	reqOK := httptest.NewRequest(http.MethodGet, "/api/settings/secrets/GITHUB_TOKEN", nil)
	reqOK.Header.Set("X-Session-API-Key", "ephemeral-bearer")
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK || recOK.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 200 no-store, got %d %q", recOK.Code, recOK.Header().Get("Cache-Control"))
	}
	var payload map[string]string
	if err := json.Unmarshal(recOK.Body.Bytes(), &payload); err != nil || payload["value"] != "ghp_ephemeral_mem_only" {
		t.Fatalf("unexpected lookup payload: %q err=%v", recOK.Body.String(), err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 reverse-RPC secret lookups, got %d", len(calls))
	}
}

func TestExecShellStderrRingAndExportPatchCap(t *testing.T) {
	srv := newFakeOpenHandsServer(t, "1.73.1", "tok-shell")
	bigStderr := strings.Repeat("a", 10000) + "TAIL-MARKER"
	bigPatch := "diff --git a/f.txt b/f.txt\n+" + strings.Repeat("x", 400)
	srv.shellResponder = func(req map[string]any) map[string]any {
		cmd, _ := req["command"].(string)
		switch {
		case strings.Contains(cmd, "rev-parse HEAD"):
			return map[string]any{"exit_code": 0, "stdout": "aaaa1111\n"}
		case strings.Contains(cmd, "rev-parse main"):
			return map[string]any{"exit_code": 0, "stdout": "bbbb2222\n"}
		case strings.Contains(cmd, "diff --binary"):
			return map[string]any{"exit_code": 0, "stdout": bigPatch}
		default:
			return map[string]any{"exit_code": 2, "stdout": "out", "stderr": bigStderr}
		}
	}

	c := NewClient(srv.srv.Client())
	if res := c.Initialize(context.Background(), InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Settings:        map[string]any{"server_url": srv.srv.URL, "api_key": "tok-shell"},
	}); !res.Compatible {
		t.Fatalf("initialize failed: %+v", res)
	}

	shRes, err := c.ExecShell(context.Background(), ExecShellParams{
		EnvID:   "env-sh",
		Command: "go",
		Args:    []string{"test", "./..."},
	})
	if err != nil {
		t.Fatalf("ExecShell failed: %v", err)
	}
	if shRes.ExitCode != 2 || !shRes.StderrTruncated || len(shRes.StderrTail) != DefaultStderrRingBytes {
		t.Fatalf("expected 8 KiB truncated stderr tail, got len=%d truncated=%v", len(shRes.StderrTail), shRes.StderrTruncated)
	}
	if !strings.HasSuffix(shRes.StderrTail, "TAIL-MARKER") {
		t.Fatalf("expected stderr ring tail to preserve newest bytes")
	}

	if _, err := c.ExportPatch(context.Background(), ExportPatchParams{
		EnvID:   "env-sh",
		BaseRef: "--upload-pack=evil",
	}); err == nil {
		t.Fatal("expected invalid base_ref to be rejected")
	}

	patchRes, err := c.ExportPatch(context.Background(), ExportPatchParams{
		EnvID:    "env-sh",
		BaseRef:  "main",
		MaxBytes: 64,
	})
	if err != nil {
		t.Fatalf("ExportPatch failed: %v", err)
	}
	if !patchRes.Truncated || len(patchRes.Patch) != 64 || patchRes.BaseSHA != "bbbb2222" || patchRes.HeadSHA != "aaaa1111" {
		t.Fatalf("unexpected patch export result: %+v", patchRes)
	}
	expectedSum := sha256.Sum256([]byte(patchRes.Patch))
	if patchRes.SHA256 != hex.EncodeToString(expectedSum[:]) {
		t.Fatalf("patch sha256 mismatch: got %q", patchRes.SHA256)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	lastCall := srv.shellCalls[len(srv.shellCalls)-1]
	envMap, _ := lastCall["env"].(map[string]any)
	if envMap["GIT_ALLOW_PROTOCOL"] != "" || envMap["GIT_NO_LAZY_FETCH"] != "1" {
		t.Fatalf("expected offline git env hardening, got %+v", envMap)
	}
}

func TestStdioJSONRPCEndToEndAndShutdown(t *testing.T) {
	srv := newFakeOpenHandsServer(t, "1.73.1", "rpc-secret-key")
	srv.wsScript = func(conn *fakeWSServerConn, _ string, _ map[string]any) {
		_ = conn.writeJSON(map[string]any{"type": "sync", "from_seq": nil, "through_seq": nil})
		_ = conn.writeJSON(map[string]any{
			"type": "durable",
			"seq":  1,
			"event": map[string]any{
				"kind": "MessageEvent",
				"llm_message": map[string]any{
					"role":    "assistant",
					"content": []map[string]string{{"type": "text", "text": "rpc stage ok"}},
				},
			},
		})
		_ = conn.writeJSON(map[string]any{
			"type": "durable",
			"seq":  2,
			"event": map[string]any{
				"kind":  "ConversationStateUpdateEvent",
				"key":   "execution_status",
				"value": "finished",
			},
		})
	}

	hostToRunnerR, hostToRunnerW := io.Pipe()
	runnerToHostR, runnerToHostW := io.Pipe()

	runnerSrv := NewServer(NewClient(srv.srv.Client()))
	runnerPeer := NewPeer(hostToRunnerR, runnerToHostW, runnerSrv.Handle, nil, hostToRunnerR)
	runnerSrv.AttachPeer(runnerPeer)

	var streamedCount atomic.Int64
	hostPeer := NewPeer(runnerToHostR, hostToRunnerW, func(_ context.Context, method string, params json.RawMessage) (any, *RPCError) {
		if method != MethodHostSecretLookup {
			return nil, &RPCError{Code: ErrCodeMethodNotFound, Message: method}
		}
		var req SecretLookupParams
		_ = json.Unmarshal(params, &req)
		if req.Key == "OH_SECRET" {
			return SecretLookupResult{Found: true, Value: "rpc-secret-key"}, nil
		}
		return SecretLookupResult{Found: false}, nil
	}, func(_ context.Context, method string, _ json.RawMessage) {
		if method == NotificationRunnerStreamEvent {
			streamedCount.Add(1)
		}
	}, hostToRunnerW)

	runnerDone := make(chan error, 1)
	go func() {
		defer runnerToHostW.Close()
		runnerDone <- runnerPeer.Run()
	}()
	hostDone := make(chan error, 1)
	go func() {
		defer hostToRunnerW.Close()
		hostDone <- hostPeer.Run()
	}()
	defer func() {
		_ = hostPeer.Close()
		_ = runnerPeer.Close()
		_ = runnerToHostR.Close()
		_ = hostToRunnerR.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var initRes InitializeResult
	if err := hostPeer.Call(ctx, MethodRunnerInitialize, InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Client:          "neowarp-plugin-factory",
		Settings: map[string]any{
			"server_url":         srv.srv.URL,
			"api_key_secret_ref": "OH_SECRET",
			"deployment_mode":    ModeCloud,
		},
	}, &initRes); err != nil || !initRes.Compatible {
		t.Fatalf("RPC initialize failed: %+v err=%v", initRes, err)
	}

	var prepRes PrepareEnvResult
	if err := hostPeer.Call(ctx, MethodRunnerPrepareEnv, PrepareEnvParams{
		EnvID:        "rpc-env-1",
		WorkspaceDir: "/workspace",
	}, &prepRes); err != nil {
		t.Fatalf("RPC prepare_env failed: %v", err)
	}

	var stageRes ExecStageResult
	if err := hostPeer.Call(ctx, MethodRunnerExecStage, ExecStageParams{
		EnvID:      "rpc-env-1",
		StageRunID: "stage-rpc-1",
		Prompt:     "hello",
		TimeoutMs:  5000,
	}, &stageRes); err != nil || stageRes.ExitCode != 0 || stageRes.Output != "rpc stage ok" {
		t.Fatalf("RPC exec_stage failed: %+v err=%v", stageRes, err)
	}

	var shutRes ShutdownResult
	if err := hostPeer.Call(ctx, MethodRunnerShutdown, ShutdownParams{Reason: "test"}, &shutRes); err != nil || !shutRes.OK {
		t.Fatalf("RPC shutdown failed: %+v err=%v", shutRes, err)
	}

	select {
	case err := <-runnerDone:
		if err != nil {
			t.Fatalf("runner peer exited with error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runner peer shutdown")
	}
	_ = hostPeer.Close()
	select {
	case <-hostDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for host peer close")
	}
	if streamedCount.Load() == 0 {
		t.Fatal("expected at least one runner.stream_event notification over stdio JSON-RPC")
	}
}

func TestWSRejectsAuthQueryParam(t *testing.T) {
	if _, err := DialWebSocket(context.Background(), "ws://127.0.0.1:1/sockets/session/abc?token=leak", nil); err == nil {
		t.Fatal("expected DialWebSocket to reject token query parameter")
	}
	if _, err := DialWebSocket(context.Background(), "ws://127.0.0.1:1/sockets/session/abc?session_api_key=leak", nil); err == nil {
		t.Fatal("expected DialWebSocket to reject session_api_key query parameter")
	}
	u, err := BuildSessionWSURL("https://oh.example.com/prefix/api/conversations/old?api_key=bad", "conv-9", 12)
	if err != nil {
		t.Fatalf("BuildSessionWSURL failed: %v", err)
	}
	if u != "wss://oh.example.com/prefix/sockets/session/conv-9?after_seq=12" {
		t.Fatalf("unexpected sanitized WS URL: %q", u)
	}
}
