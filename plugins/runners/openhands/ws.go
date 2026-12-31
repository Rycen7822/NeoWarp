package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	wsGUID            = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	maxWSMessageBytes = 16 << 20

	wsOpContinuation byte = 0x0
	wsOpText         byte = 0x1
	wsOpBinary       byte = 0x2
	wsOpClose        byte = 0x8
	wsOpPing         byte = 0x9
	wsOpPong         byte = 0xA
)

// WSCloseError reports a WebSocket close frame received from the upstream server.
type WSCloseError struct {
	Code   uint16
	Reason string
}

// Error formats the WebSocket close status code and reason.
func (e *WSCloseError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("websocket closed (%d)", e.Code)
	}
	return fmt.Sprintf("websocket closed (%d): %s", e.Code, e.Reason)
}

// WSConn implements a minimal stdlib framed WebSocket client connection.
type WSConn struct {
	conn      net.Conn
	br        *bufio.Reader
	writeMu   sync.Mutex
	closeOnce sync.Once
	closed    bool
}

// BuildSessionWSURL builds /sockets/session/{id}[?after_seq=N] with zero auth params in the query.
func BuildSessionWSURL(baseURL, conversationID string, afterSeq int64) (string, error) {
	raw := strings.TrimSpace(baseURL)
	convID := strings.TrimSpace(conversationID)
	if raw == "" || convID == "" {
		return "", errors.New("websocket url requires base URL and conversation ID")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse base URL: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return "", errors.New("base URL host is empty")
	}
	prefix := strings.TrimRight(u.Path, "/")
	if idx := strings.Index(prefix, "/api/conversations"); idx >= 0 {
		prefix = strings.TrimRight(prefix[:idx], "/")
	}
	u.Path = prefix + "/sockets/session/" + url.PathEscape(convID)
	u.RawPath = ""
	u.Fragment = ""
	q := url.Values{}
	if afterSeq > 0 {
		q.Set("after_seq", strconv.FormatInt(afterSeq, 10))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// DialWebSocket opens a framed WebSocket connection without allowing secrets in URL queries.
func DialWebSocket(ctx context.Context, rawURL string, headers http.Header) (*WSConn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse websocket URL: %w", err)
	}
	if err := validateNoAuthQuery(u.Query()); err != nil {
		return nil, err
	}
	addr, isTLS, err := wsDialAddress(u)
	if err != nil {
		return nil, err
	}

	dialer := &net.Dialer{Timeout: 15 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial websocket %s: %w", addr, err)
	}
	if isTLS {
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName: u.Hostname(),
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("tls handshake %s: %w", addr, err)
		}
		conn = tlsConn
	}

	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	wsKey, err := randomWSKey()
	if err != nil {
		stopCancel()
		_ = conn.Close()
		return nil, err
	}
	if err := writeUpgradeRequest(conn, u, wsKey, headers); err != nil {
		stopCancel()
		_ = conn.Close()
		return nil, fmt.Errorf("write websocket upgrade: %w", err)
	}
	br := bufio.NewReaderSize(conn, 64<<10)
	dummyReq := &http.Request{Method: http.MethodGet, URL: u}
	resp, err := http.ReadResponse(br, dummyReq)
	stopCancel()
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read websocket upgrade response: %w", err)
	}
	_ = resp.Body.Close()
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := verifyUpgradeResponse(resp, wsKey); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &WSConn{conn: conn, br: br}, nil
}

// WriteJSON marshals v as JSON and writes it as a masked WebSocket text frame.
func (c *WSConn) WriteJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteText(raw)
}

// WriteText writes payload as a single masked WebSocket text frame.
func (c *WSConn) WriteText(payload []byte) error {
	return c.writeFrame(wsOpText, payload)
}

// ReadMessage reads the next complete text or binary WebSocket message, handling control frames.
func (c *WSConn) ReadMessage(ctx context.Context) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = c.conn.SetReadDeadline(time.Now())
	})
	defer func() {
		if stopCancel() {
			_ = c.conn.SetReadDeadline(time.Time{})
		}
	}()

	var msg bytes.Buffer
	inFragment := false
	for {
		fin, op, payload, err := c.readFrame()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		switch op {
		case wsOpPing:
			if err := c.writeFrame(wsOpPong, payload); err != nil {
				return nil, err
			}
		case wsOpPong:
			continue
		case wsOpClose:
			code, reason := parseClosePayload(payload)
			_ = c.writeCloseFrame(code)
			return nil, &WSCloseError{Code: code, Reason: reason}
		case wsOpText, wsOpBinary:
			if inFragment {
				return nil, errors.New("websocket protocol error: interleaved data frame")
			}
			if len(payload) > maxWSMessageBytes {
				return nil, errors.New("websocket message exceeds size limit")
			}
			if fin {
				return payload, nil
			}
			msg.Reset()
			msg.Write(payload)
			inFragment = true
		case wsOpContinuation:
			if !inFragment {
				return nil, errors.New("websocket protocol error: unexpected continuation frame")
			}
			if msg.Len()+len(payload) > maxWSMessageBytes {
				return nil, errors.New("websocket message exceeds size limit")
			}
			msg.Write(payload)
			if fin {
				out := append([]byte(nil), msg.Bytes()...)
				msg.Reset()
				inFragment = false
				return out, nil
			}
		default:
			return nil, fmt.Errorf("websocket protocol error: unsupported opcode 0x%x", op)
		}
	}
}

// Close sends a normal WebSocket closure frame and closes the underlying connection.
func (c *WSConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		_ = c.writeCloseFrame(1000)
		c.writeMu.Lock()
		c.closed = true
		c.writeMu.Unlock()
		err = c.conn.Close()
	})
	return err
}

func (c *WSConn) writeCloseFrame(code uint16) error {
	var payload [2]byte
	binary.BigEndian.PutUint16(payload[:], code)
	return c.writeFrame(wsOpClose, payload[:])
}

var wsWriteBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 1024)
		return &b
	},
}

func (c *WSConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	var mask [4]byte
	if _, err := io.ReadFull(rand.Reader, mask[:]); err != nil {
		return err
	}
	n := len(payload)
	bp := wsWriteBufPool.Get().(*[]byte)
	frame := (*bp)[:0]
	if cap(frame) < 14+n {
		frame = make([]byte, 0, 14+n)
	}
	frame = append(frame, 0x80|(opcode&0x0F))
	switch {
	case n <= 125:
		frame = append(frame, 0x80|byte(n))
	case n <= 65535:
		frame = append(frame, 0x80|126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 0x80|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		frame = append(frame, ext[:]...)
	}
	frame = append(frame, mask[:]...)
	base := len(frame)
	frame = frame[:base+n]
	for i := 0; i < n; i++ {
		frame[base+i] = payload[i] ^ mask[i&3]
	}
	_, err := c.conn.Write(frame)
	if cap(frame) <= 64<<10 {
		*bp = frame
		wsWriteBufPool.Put(bp)
	}
	return err
}

func (c *WSConn) readFrame() (bool, byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin := hdr[0]&0x80 != 0
	op := hdr[0] & 0x0F
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > maxWSMessageBytes {
		return false, 0, nil, errors.New("websocket frame exceeds size limit")
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, mask[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload := make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return false, 0, nil, err
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i&3]
		}
	}
	return fin, op, payload, nil
}

func validateNoAuthQuery(q url.Values) error {
	for k := range q {
		lower := strings.ToLower(strings.TrimSpace(k))
		switch lower {
		case "token", "api_key", "session_api_key", "key", "secret", "auth", "authorization", "access_token":
			return fmt.Errorf("security violation: forbidden auth query parameter %q in websocket URL", k)
		}
	}
	return nil
}

func wsDialAddress(u *url.URL) (string, bool, error) {
	scheme := strings.ToLower(u.Scheme)
	var isTLS bool
	var defaultPort string
	switch scheme {
	case "ws":
		isTLS, defaultPort = false, "80"
	case "wss":
		isTLS, defaultPort = true, "443"
	default:
		return "", false, fmt.Errorf("unsupported websocket scheme %q", u.Scheme)
	}
	host := u.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(u.Hostname(), defaultPort)
	}
	return host, isTLS, nil
}

func randomWSKey() (string, error) {
	var raw [16]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw[:]), nil
}

func computeWSAccept(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func writeUpgradeRequest(w io.Writer, u *url.URL, key string, headers http.Header) error {
	reqURI := u.RequestURI()
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "GET %s HTTP/1.1\r\n", reqURI)
	fmt.Fprintf(&buf, "Host: %s\r\n", u.Host)
	buf.WriteString("Upgrade: websocket\r\n")
	buf.WriteString("Connection: Upgrade\r\n")
	buf.WriteString("Sec-WebSocket-Version: 13\r\n")
	fmt.Fprintf(&buf, "Sec-WebSocket-Key: %s\r\n", key)
	for k, vals := range headers {
		if strings.ContainsAny(k, "\r\n") {
			continue
		}
		for _, v := range vals {
			if strings.ContainsAny(v, "\r\n") {
				continue
			}
			fmt.Fprintf(&buf, "%s: %s\r\n", k, v)
		}
	}
	buf.WriteString("\r\n")
	_, err := w.Write(buf.Bytes())
	return err
}

func verifyUpgradeResponse(resp *http.Response, key string) error {
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return fmt.Errorf("websocket upgrade rejected: HTTP %d", resp.StatusCode)
	}
	if !strings.EqualFold(strings.TrimSpace(resp.Header.Get("Upgrade")), "websocket") {
		return errors.New("websocket upgrade missing Upgrade: websocket header")
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Connection")), "upgrade") {
		return errors.New("websocket upgrade missing Connection: Upgrade header")
	}
	expected := computeWSAccept(key)
	if strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != expected {
		return errors.New("websocket upgrade invalid Sec-WebSocket-Accept")
	}
	return nil
}

func parseClosePayload(payload []byte) (uint16, string) {
	if len(payload) < 2 {
		return 1005, ""
	}
	code := binary.BigEndian.Uint16(payload[:2])
	return code, string(payload[2:])
}
