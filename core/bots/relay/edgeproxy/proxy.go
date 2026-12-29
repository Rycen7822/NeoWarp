// Package edgeproxy provides zero-chat loopback listener binding and /bot-tools/...
// HTTP proxy routing shared between BotToolRelay and neowarp-edge.
package edgeproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	MaxProxyBodyBytes = 16 * 1024 * 1024
	DefaultHeaderWait = 10 * time.Second
)

var proxyStreamBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32*1024)
		return &b
	},
}

var (
	DefaultRetryBackoffs = []time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		200 * time.Millisecond,
		300 * time.Millisecond,
		500 * time.Millisecond,
		500 * time.Millisecond,
		750 * time.Millisecond,
		750 * time.Millisecond,
		1000 * time.Millisecond,
		1000 * time.Millisecond,
	}

	reRelayRoute = regexp.MustCompile(`^/(bot-tools|mcp-servers|mcp-processes)/([A-Za-z0-9_-]{8,64})/mcp$`)

	hopByHop = map[string]bool{
		"connection":        true,
		"keep-alive":        true,
		"te":                true,
		"trailer":           true,
		"transfer-encoding": true,
		"upgrade":           true,
	}
)

// ListenLoopbackPreferred binds 127.0.0.1:<preferredPort> when preferredPort is in 1..65535,
// falling back to an ephemeral 127.0.0.1:0 port only if the preferred port is unavailable.
func ListenLoopbackPreferred(preferredPort int) (net.Listener, int, error) {
	if preferredPort > 0 && preferredPort <= 65535 {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", preferredPort)); err == nil {
			if addr, ok := ln.Addr().(*net.TCPAddr); ok && addr.Port > 0 {
				return ln, addr.Port, nil
			}
			_ = ln.Close()
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, 0, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port == 0 {
		_ = ln.Close()
		return nil, 0, errors.New("edgeproxy: failed to resolve loopback port")
	}
	return ln, addr.Port, nil
}

// IsRelayPath reports whether rawURI targets a valid /bot-tools, /mcp-servers, or /mcp-processes route.
func IsRelayPath(rawURI string) bool {
	u, err := url.ParseRequestURI(rawURI)
	if err != nil {
		return false
	}
	return reRelayRoute.MatchString(u.Path)
}

// UpstreamResolver returns the active upstream BotToolRelay origin ("http://127.0.0.1:<port>").
type UpstreamResolver func(ctx context.Context) (string, error)

// BotToolsProxy forwards /bot-tools/..., /mcp-servers/..., and /mcp-processes/... requests
// to an active loopback BotToolRelay with bounded short retries across daemon swaps.
type BotToolsProxy struct {
	mu       sync.RWMutex
	upstream string
	resolver UpstreamResolver
	client   *http.Client
	backoffs []time.Duration
}

// NewBotToolsProxy constructs a loopback reverse proxy for relayed bot-tool MCP routes.
func NewBotToolsProxy(resolver UpstreamResolver, client *http.Client) *BotToolsProxy {
	if client == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		client = &http.Client{Transport: tr}
	}
	return &BotToolsProxy{
		resolver: resolver,
		client:   client,
		backoffs: append([]time.Duration(nil), DefaultRetryBackoffs...),
	}
}

func (p *BotToolsProxy) SetUpstream(origin string) {
	p.mu.Lock()
	p.upstream = strings.TrimRight(strings.TrimSpace(origin), "/")
	p.mu.Unlock()
}

func (p *BotToolsProxy) Upstream() string {
	p.mu.RLock()
	u := p.upstream
	p.mu.RUnlock()
	return u
}

func (p *BotToolsProxy) SetRetryBackoffs(backoffs []time.Duration) {
	p.mu.Lock()
	p.backoffs = append([]time.Duration(nil), backoffs...)
	p.mu.Unlock()
}

func (p *BotToolsProxy) resolveUpstream(ctx context.Context) (string, error) {
	p.mu.RLock()
	fixed := p.upstream
	resolver := p.resolver
	p.mu.RUnlock()
	if resolver != nil {
		if dyn, err := resolver(ctx); err == nil && strings.TrimSpace(dyn) != "" {
			return strings.TrimRight(strings.TrimSpace(dyn), "/"), nil
		}
	}
	if fixed != "" {
		return fixed, nil
	}
	return "", errors.New("bot tools upstream relay unavailable")
}

func (p *BotToolsProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !IsRelayPath(r.URL.RequestURI()) {
		writeJSONErr(w, http.StatusNotFound, "Not found.")
		return
	}
	switch r.Method {
	case http.MethodPost, http.MethodGet, http.MethodDelete:
	default:
		writeJSONErr(w, http.StatusMethodNotAllowed, "Method not allowed.")
		return
	}
	var body []byte
	if r.Method == http.MethodPost {
		if r.ContentLength > MaxProxyBodyBytes {
			writeJSONErr(w, http.StatusRequestEntityTooLarge, "The request is too large.")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, MaxProxyBodyBytes+1))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "Failed to read request body.")
			return
		}
		if int64(len(raw)) > MaxProxyBodyBytes {
			writeJSONErr(w, http.StatusRequestEntityTooLarge, "The request is too large.")
			return
		}
		body = raw
	}

	p.mu.RLock()
	backoffs := append([]time.Duration(nil), p.backoffs...)
	p.mu.RUnlock()

	var resp *http.Response
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if r.Context().Err() != nil {
			return
		}
		origin, err := p.resolveUpstream(r.Context())
		if err != nil {
			lastErr = err
		} else {
			resp, err = p.doForward(r.Context(), origin, r, body)
			if err == nil {
				break
			}
			lastErr = err
		}
		if attempt < len(backoffs) {
			timer := time.NewTimer(backoffs[attempt])
			select {
			case <-r.Context().Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
	if resp == nil {
		msg := "bot tools upstream relay unavailable"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		writeJSONErr(w, http.StatusBadGateway, msg)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	bp := proxyStreamBufPool.Get().(*[]byte)
	buf := *bp
	defer proxyStreamBufPool.Put(bp)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *BotToolsProxy) doForward(
	ctx context.Context,
	origin string,
	in *http.Request,
	body []byte,
) (*http.Response, error) {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("invalid upstream origin %q", origin)
	}
	targetURL := strings.TrimRight(origin, "/") + in.URL.RequestURI()
	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}
	outReq, err := http.NewRequestWithContext(ctx, in.Method, targetURL, bodyReader)
	if err != nil {
		return nil, err
	}
	outReq.Host = parsed.Host
	if len(body) > 0 {
		outReq.ContentLength = int64(len(body))
	}
	copyHeaders(outReq.Header, in.Header)
	outReq.Header.Del("Origin")
	return p.client.Do(outReq)
}

// Gateway serves /ade/mcp and proxied /bot-tools/... routes on a stable loopback port.
type Gateway struct {
	mu            sync.Mutex
	preferredPort int
	adeHandler    http.Handler
	botToolsProxy http.Handler
	server        *http.Server
	ln            net.Listener
	port          int
	serveDone     chan struct{}
}

// NewGateway creates an idle loopback HTTP gateway for neowarp-edge.
func NewGateway(preferredPort int, adeHandler, botToolsProxy http.Handler) *Gateway {
	return &Gateway{
		preferredPort: preferredPort,
		adeHandler:    adeHandler,
		botToolsProxy: botToolsProxy,
	}
}

func (g *Gateway) SetPreferredPort(port int) {
	g.mu.Lock()
	g.preferredPort = port
	g.mu.Unlock()
}

func (g *Gateway) SetHandlers(adeHandler, botToolsProxy http.Handler) {
	g.mu.Lock()
	if adeHandler != nil {
		g.adeHandler = adeHandler
	}
	if botToolsProxy != nil {
		g.botToolsProxy = botToolsProxy
	}
	g.mu.Unlock()
}

func (g *Gateway) EnsureListening() (string, int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ln != nil {
		return fmt.Sprintf("http://127.0.0.1:%d", g.port), g.port, nil
	}
	ln, port, err := ListenLoopbackPreferred(g.preferredPort)
	if err != nil {
		return "", 0, err
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(g.serveHTTP),
		ReadHeaderTimeout: DefaultHeaderWait,
	}
	done := make(chan struct{})
	g.ln = ln
	g.server = srv
	g.port = port
	g.preferredPort = port
	g.serveDone = done
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	return fmt.Sprintf("http://127.0.0.1:%d", port), port, nil
}

func (g *Gateway) Listening() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ln != nil
}

func (g *Gateway) Port() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.port
}

func (g *Gateway) Origin() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.port == 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d", g.port)
}

func (g *Gateway) Close() error {
	g.mu.Lock()
	srv := g.server
	ln := g.ln
	done := g.serveDone
	g.server = nil
	g.ln = nil
	g.port = 0
	g.serveDone = nil
	g.mu.Unlock()
	var err error
	if srv != nil {
		err = srv.Close()
	} else if ln != nil {
		err = ln.Close()
	}
	if done != nil {
		<-done
	}
	return err
}

func (g *Gateway) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) > 0 {
		writeJSONErr(w, http.StatusForbidden, "origin header is forbidden on loopback gateway")
		return
	}
	g.mu.Lock()
	port := g.port
	ade := g.adeHandler
	botTools := g.botToolsProxy
	g.mu.Unlock()

	if !matchesBoundLoopbackHost(r.Host, port) {
		writeJSONErr(w, http.StatusForbidden, "non-loopback or mismatched Host header is forbidden")
		return
	}
	if r.URL.Path == "/ade/mcp" {
		if ade != nil {
			ade.ServeHTTP(w, r)
			return
		}
		writeJSONErr(w, http.StatusNotFound, "Not found.")
		return
	}
	if IsRelayPath(r.URL.RequestURI()) {
		if botTools != nil {
			botTools.ServeHTTP(w, r)
			return
		}
		writeJSONErr(w, http.StatusServiceUnavailable, "bot tools relay unavailable")
		return
	}
	writeJSONErr(w, http.StatusNotFound, "Not found.")
}

func matchesBoundLoopbackHost(rawHost string, boundPort int) bool {
	if boundPort <= 0 {
		return false
	}
	h, p, err := net.SplitHostPort(strings.TrimSpace(rawHost))
	if err != nil {
		return false
	}
	portNum, err := strconv.Atoi(p)
	if err != nil || portNum != boundPort {
		return false
	}
	return h == "127.0.0.1" || h == "::1" || strings.EqualFold(h, "localhost")
}

func copyHeaders(dst, src http.Header) {
	connDrop := make(map[string]bool)
	for _, v := range src.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if name := strings.ToLower(strings.TrimSpace(tok)); name != "" {
				connDrop[name] = true
			}
		}
	}
	for name, vals := range src {
		low := strings.ToLower(name)
		if hopByHop[low] || connDrop[low] {
			continue
		}
		for _, v := range vals {
			dst.Add(name, v)
		}
	}
}

func writeJSONErr(w http.ResponseWriter, status int, msg string) {
	raw, _ := json.Marshal(map[string]string{"error": msg})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
