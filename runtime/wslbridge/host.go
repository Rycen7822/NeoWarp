package wslbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

const (
	maxReadyLineBytes       = 16 * 1024
	defaultLoopbackMCPDelay = 30 * time.Second
)

var (
	// ErrInvalidDistro is returned when a WSL distro name is empty or unsafe.
	ErrInvalidDistro = errors.New("wslbridge: invalid distro name")
	// ErrInvalidGuestBinary is returned when the Linux guest binary path is invalid.
	ErrInvalidGuestBinary = errors.New("wslbridge: invalid guest binary path")
	// ErrUnsafeWorkingDir is returned when hostWorkingDir is empty or a 9P WSL path.
	ErrUnsafeWorkingDir = errors.New("wslbridge: unsafe host working directory")
	// ErrNonLoopbackTarget is returned when an MCP target URL is not loopback.
	ErrNonLoopbackTarget = errors.New("wslbridge: MCP target URL must be loopback")
)

// RPCHandler forwards one raw JSON-RPC 2.0 request payload from the WSL guest
// to the local host neowarpd daemon and returns the raw JSON-RPC 2.0 response.
type RPCHandler func(ctx context.Context, reqPayload []byte) ([]byte, error)

// MCPHandler forwards one guest /ade/mcp HTTP request to the local host
// loopback MCP server and returns the HTTP response payload.
type MCPHandler func(ctx context.Context, req MCPRequestPayload) (MCPResponsePayload, error)

// HostConfig configures the host side of a WSL2 stdio bridge.
type HostConfig struct {
	RPCHandler   RPCHandler
	MCPHandler   MCPHandler
	MaxFrameSize int
}

// HostBridge runs on the Windows host over a wsl.exe stdio pipe, forwarding
// guest RPC and MCP frames to the local daemon and loopback MCP handler.
type HostBridge struct {
	mux *Mux
	cfg HostConfig
}

// NewHostBridge creates a HostBridge over r and w.
func NewHostBridge(r io.Reader, w io.Writer, cfg HostConfig) *HostBridge {
	return &HostBridge{
		mux: NewMuxWithLimit(r, w, cfg.MaxFrameSize),
		cfg: cfg,
	}
}

// Serve processes incoming frames from the guest until EOF, error, or ctx done.
func (h *HostBridge) Serve(ctx context.Context) error {
	return h.mux.Serve(ctx, h.handleFrame)
}

// Ping sends a liveness ping over the stdio mux to the guest.
func (h *HostBridge) Ping(ctx context.Context) error {
	return h.mux.Ping(ctx)
}

// Close closes the host bridge transport and cancels pending calls.
func (h *HostBridge) Close() error {
	return h.mux.Close()
}

func (h *HostBridge) handleFrame(ctx context.Context, req Frame) (Frame, error) {
	switch req.Type {
	case FramePing:
		return Frame{Type: FramePong, Payload: req.Payload}, nil
	case FrameRPCReq:
		if h.cfg.RPCHandler == nil {
			return Frame{}, errors.New("rpc handler unavailable")
		}
		respPayload, err := h.cfg.RPCHandler(ctx, req.Payload)
		if err != nil {
			return Frame{}, err
		}
		return Frame{Type: FrameRPCResp, Payload: respPayload}, nil
	case FrameMCPReq:
		if h.cfg.MCPHandler == nil {
			return Frame{}, errors.New("mcp handler unavailable")
		}
		var mcpReq MCPRequestPayload
		if err := json.Unmarshal(req.Payload, &mcpReq); err != nil {
			return Frame{}, fmt.Errorf("decode mcp request: %w", err)
		}
		if hasNonEmptyOrigin(mcpReq.Headers) {
			return encodeMCPResponse(MCPResponsePayload{
				StatusCode: http.StatusForbidden,
				Headers:    map[string][]string{"Content-Type": {"application/json"}},
				Body:       []byte(`{"error":"origin header forbidden"}`),
			})
		}
		mcpReq.Headers = sanitizeMCPForwardHeaders(mcpReq.Headers)
		if strings.TrimSpace(mcpReq.Path) == "" {
			mcpReq.Path = "/ade/mcp"
		}
		mcpResp, err := h.cfg.MCPHandler(ctx, mcpReq)
		if err != nil {
			return Frame{}, err
		}
		return encodeMCPResponse(mcpResp)
	default:
		return Frame{}, fmt.Errorf("%w: %d", ErrInvalidFrameType, req.Type)
	}
}

func encodeMCPResponse(resp MCPResponsePayload) (Frame, error) {
	if resp.StatusCode == 0 {
		resp.StatusCode = http.StatusOK
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		return Frame{}, fmt.Errorf("encode mcp response: %w", err)
	}
	return Frame{Type: FrameMCPResp, Payload: raw}, nil
}

// NewLoopbackMCPHandler builds an MCPHandler that forwards requests to a local
// loopback /ade/mcp URL while preserving Authorization and enforcing empty Origin.
func NewLoopbackMCPHandler(targetURL string, client *http.Client) (MCPHandler, error) {
	parsed, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%w: %q", ErrNonLoopbackTarget, targetURL)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrNonLoopbackTarget, parsed.Scheme)
	}
	if !isLoopbackHost(parsed.Host) {
		return nil, fmt.Errorf("%w: %q", ErrNonLoopbackTarget, parsed.Host)
	}
	if client == nil {
		client = &http.Client{Timeout: defaultLoopbackMCPDelay}
	}
	baseParsed := *parsed
	return func(ctx context.Context, req MCPRequestPayload) (MCPResponsePayload, error) {
		if hasNonEmptyOrigin(req.Headers) {
			return MCPResponsePayload{
				StatusCode: http.StatusForbidden,
				Headers:    map[string][]string{"Content-Type": {"application/json"}},
				Body:       []byte(`{"error":"origin header forbidden"}`),
			}, nil
		}
		method := strings.TrimSpace(req.Method)
		if method == "" {
			method = http.MethodPost
		}
		target := baseParsed
		if _, rawQuery, hasQuery := strings.Cut(strings.TrimSpace(req.Path), "?"); hasQuery {
			target.RawQuery = rawQuery
		}
		httpReq, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(req.Body))
		if err != nil {
			return MCPResponsePayload{}, err
		}
		for k, vals := range sanitizeMCPForwardHeaders(req.Headers) {
			for _, v := range vals {
				httpReq.Header.Add(k, v)
			}
		}
		httpReq.Header.Del("Origin")

		resp, err := client.Do(httpReq)
		if err != nil {
			return MCPResponsePayload{}, err
		}
		defer resp.Body.Close()

		limited := io.LimitReader(resp.Body, MaxMCPBodySize+1)
		body, err := io.ReadAll(limited)
		if err != nil {
			return MCPResponsePayload{}, err
		}
		if len(body) > MaxMCPBodySize {
			return MCPResponsePayload{}, ErrFrameTooLarge
		}
		return MCPResponsePayload{
			StatusCode: resp.StatusCode,
			Headers:    copyResponseHeaders(resp.Header),
			Body:       body,
		}, nil
	}, nil
}

// BuildWSLBridgeCommand constructs the Windows host command for launching
// neowarp-wsl-bridge in serve mode with HideWindow enabled and cmd.Dir pinned
// to a safe local Windows working directory (never a deletable 9P WSL path).
func BuildWSLBridgeCommand(distro, guestBinPath, hostWorkingDir string) (*exec.Cmd, error) {
	return BuildWSLBridgeCommandContext(context.Background(), distro, guestBinPath, hostWorkingDir)
}

// BuildWSLBridgeCommandContext is like BuildWSLBridgeCommand with ctx bound.
func BuildWSLBridgeCommandContext(
	ctx context.Context,
	distro, guestBinPath, hostWorkingDir string,
) (*exec.Cmd, error) {
	cleanDistro := strings.TrimSpace(distro)
	if cleanDistro == "" || strings.HasPrefix(cleanDistro, "-") || strings.ContainsAny(cleanDistro, "\x00\r\n") {
		return nil, fmt.Errorf("%w: %q", ErrInvalidDistro, distro)
	}
	cleanBin := strings.TrimSpace(guestBinPath)
	if !strings.HasPrefix(cleanBin, "/") || strings.ContainsAny(cleanBin, "\x00\r\n") {
		return nil, fmt.Errorf("%w: %q", ErrInvalidGuestBinary, guestBinPath)
	}
	cleanBin = path.Clean(cleanBin)
	if cleanBin == "/" || cleanBin == "/mnt" || strings.HasPrefix(cleanBin, "/mnt/") {
		return nil, fmt.Errorf("%w: DrvFS path forbidden: %q", ErrInvalidGuestBinary, guestBinPath)
	}
	cleanDir := strings.TrimSpace(hostWorkingDir)
	if cleanDir == "" || isWSL9PPath(cleanDir) {
		return nil, fmt.Errorf("%w: %q", ErrUnsafeWorkingDir, hostWorkingDir)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "wsl.exe", "--distribution", cleanDistro, "--exec", cleanBin, "serve")
	cmd.Dir = cleanDir
	procutil.HideWindow(cmd)
	return cmd, nil
}

func isWSL9PPath(dir string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(dir), "/", `\`))
	for _, prefix := range []string{
		`\\wsl$`,
		`\\wsl.localhost`,
		`\\?\unc\wsl$`,
		`\\?\unc\wsl.localhost`,
		`\\.\unc\wsl$`,
		`\\.\unc\wsl.localhost`,
	} {
		if norm == prefix || strings.HasPrefix(norm, prefix+`\`) {
			return true
		}
	}
	return false
}

// ReadReadyInfo reads lines from r until it parses the guest ready JSON line.
func ReadReadyInfo(r io.Reader) (ReadyInfo, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1024), maxReadyLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] != '{' {
			continue
		}
		var info ReadyInfo
		if err := json.Unmarshal([]byte(line), &info); err != nil {
			continue
		}
		if info.UnixSocket != "" && info.MCPURL != "" {
			return info, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return ReadyInfo{}, err
	}
	return ReadyInfo{}, io.EOF
}

func hasNonEmptyOrigin(headers map[string][]string) bool {
	for k, vals := range headers {
		if !strings.EqualFold(k, "Origin") {
			continue
		}
		for _, v := range vals {
			if strings.TrimSpace(v) != "" {
				return true
			}
		}
	}
	return false
}

func sanitizeMCPForwardHeaders(headers map[string][]string) map[string][]string {
	out := make(map[string][]string, len(headers))
	for k, vals := range headers {
		if strings.EqualFold(k, "Origin") ||
			strings.EqualFold(k, "Host") ||
			strings.EqualFold(k, "Connection") ||
			strings.EqualFold(k, "Keep-Alive") ||
			strings.EqualFold(k, "Transfer-Encoding") ||
			strings.EqualFold(k, "Content-Length") {
			continue
		}
		cloned := make([]string, len(vals))
		copy(cloned, vals)
		out[http.CanonicalHeaderKey(k)] = cloned
	}
	return out
}

func copyResponseHeaders(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, vals := range h {
		if strings.EqualFold(k, "Connection") ||
			strings.EqualFold(k, "Keep-Alive") ||
			strings.EqualFold(k, "Transfer-Encoding") ||
			strings.EqualFold(k, "Content-Length") {
			continue
		}
		cloned := make([]string, len(vals))
		copy(cloned, vals)
		out[http.CanonicalHeaderKey(k)] = cloned
	}
	return out
}

func isLoopbackHost(hostport string) bool {
	trimmed := strings.TrimSpace(hostport)
	if trimmed == "" {
		return false
	}
	host := trimmed
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		host = h
	} else if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		host = trimmed[1 : len(trimmed)-1]
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
