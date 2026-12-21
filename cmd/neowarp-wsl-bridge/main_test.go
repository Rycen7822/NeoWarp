package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/wslbridge"
)

func TestRunCallCLI(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "bridge.sock")
	probeLn, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix domain sockets unavailable in test environment: %v", err)
	}
	_ = probeLn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	g2hR, g2hW := io.Pipe()
	h2gR, h2gW := io.Pipe()

	host := wslbridge.NewHostBridge(g2hR, h2gW, wslbridge.HostConfig{
		RPCHandler: func(ctx context.Context, reqPayload []byte) ([]byte, error) {
			var req struct {
				ID     uint64         `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal(reqPayload, &req); err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"method": req.Method, "ok": true},
			})
		},
	})
	guest := wslbridge.NewGuestBridge(h2gR, g2hW, wslbridge.GuestConfig{
		SocketPath:    sockPath,
		MCPListenAddr: "127.0.0.1:0",
		ReadyWriter:   io.Discard,
	})

	go func() { _ = host.Serve(ctx) }()
	go func() { _ = guest.Serve(ctx) }()

	select {
	case <-guest.ReadyCh():
	case <-ctx.Done():
		t.Fatal("timed out waiting for guest bridge")
	}

	var stdout, stderr bytes.Buffer
	code := run(
		[]string{"call", "--socket", sockPath, "--method", "tab.list", "--params", `{"workspace":"w1"}`, "--id", "42"},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if code != 0 {
		t.Fatalf("run call exit = %d (stderr=%s)", code, stderr.String())
	}
	var resp struct {
		ID     uint64         `json:"id"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); err != nil {
		t.Fatalf("unmarshal CLI output %q: %v", stdout.String(), err)
	}
	if resp.ID != 42 || resp.Result["method"] != "tab.list" {
		t.Fatalf("unexpected CLI response: %+v", resp)
	}

	cancel()
	_ = guest.Close()
	_ = host.Close()
}
