// Command neowarp-wsl-bridge runs inside WSL2 to bridge Unix socket JSON-RPC
// and loopback /ade/mcp HTTP requests to the Windows host over stdio framing.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/runtime/wslbridge"
)

const defaultCallTimeout = 30 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: neowarp-wsl-bridge <serve|call> [flags]")
		return 2
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:], stdin, stdout, stderr)
	case "call":
		return runCall(args[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "neowarp-wsl-bridge: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runServe(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socketPath := fs.String("socket", "", "guest Unix socket path")
	mcpAddr := fs.String("mcp-addr", "127.0.0.1:0", "guest loopback MCP listen address")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	_ = procutil.EnableChildSubreaper()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bridge := wslbridge.NewGuestBridge(stdin, stdout, wslbridge.GuestConfig{
		SocketPath:    *socketPath,
		MCPListenAddr: *mcpAddr,
		ReadyWriter:   stderr,
	})
	if err := bridge.Serve(ctx); err != nil {
		fmt.Fprintf(stderr, "neowarp-wsl-bridge serve: %v\n", err)
		return 1
	}
	return 0
}

func runCall(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("call", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socketPath := fs.String("socket", "", "guest Unix socket path")
	method := fs.String("method", "", "JSON-RPC method name")
	params := fs.String("params", "{}", "JSON-RPC params JSON object")
	rawReq := fs.String("raw", "", "raw JSON-RPC 2.0 request JSON")
	id := fs.Uint64("id", 1, "JSON-RPC request id")
	timeout := fs.Duration("timeout", defaultCallTimeout, "request timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	sock := strings.TrimSpace(*socketPath)
	if sock == "" {
		sock = strings.TrimSpace(os.Getenv("NEOWARP_WSL_BRIDGE_SOCKET"))
	}
	if sock == "" {
		sock = wslbridge.DefaultGuestSocketPath()
	}

	payload, err := buildCallPayload(*method, *params, *rawReq, *id, stdin)
	if err != nil {
		fmt.Fprintf(stderr, "neowarp-wsl-bridge call: %v\n", err)
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	resp, err := wslbridge.CallUnixRPC(ctx, sock, payload)
	if err != nil {
		fmt.Fprintf(stderr, "neowarp-wsl-bridge call: %v\n", err)
		return 1
	}
	resp = bytes.TrimRight(resp, "\r\n")
	if _, err := fmt.Fprintf(stdout, "%s\n", resp); err != nil {
		fmt.Fprintf(stderr, "neowarp-wsl-bridge call: write stdout: %v\n", err)
		return 1
	}
	return 0
}

func buildCallPayload(method, params, rawReq string, id uint64, stdin io.Reader) ([]byte, error) {
	if m := strings.TrimSpace(method); m != "" {
		p := strings.TrimSpace(params)
		if p == "" {
			p = "{}"
		}
		if !json.Valid([]byte(p)) {
			return nil, errors.New("params must be valid JSON")
		}
		req := struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      uint64          `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}{
			JSONRPC: "2.0",
			ID:      id,
			Method:  m,
			Params:  json.RawMessage(p),
		}
		return json.Marshal(req)
	}

	var raw []byte
	if r := strings.TrimSpace(rawReq); r != "" {
		raw = []byte(r)
	} else {
		data, err := io.ReadAll(io.LimitReader(stdin, wslbridge.MaxFrameSize+1))
		if err != nil {
			return nil, err
		}
		if len(data) > wslbridge.MaxFrameSize {
			return nil, wslbridge.ErrFrameTooLarge
		}
		raw = bytes.TrimSpace(data)
	}
	if len(raw) == 0 {
		return nil, errors.New("provide --method, --raw, or JSON-RPC input on stdin")
	}
	if !json.Valid(raw) {
		return nil, errors.New("request payload must be valid JSON")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, err
	}
	return compact.Bytes(), nil
}
