package edgeproxy

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestListenLoopbackPreferredAndFallback(t *testing.T) {
	ln1, port1, err := ListenLoopbackPreferred(0)
	if err != nil || port1 <= 0 {
		t.Fatalf("ListenLoopbackPreferred(0): port=%d err=%v", port1, err)
	}

	ln2, port2, err := ListenLoopbackPreferred(port1)
	if err != nil || port2 <= 0 {
		_ = ln1.Close()
		t.Fatalf("fallback ListenLoopbackPreferred(%d): port=%d err=%v", port1, port2, err)
	}
	if port2 == port1 {
		_ = ln1.Close()
		_ = ln2.Close()
		t.Fatalf("expected fallback to different port while %d is busy", port1)
	}
	_ = ln2.Close()
	_ = ln1.Close()

	ln3, port3, err := ListenLoopbackPreferred(port1)
	if err != nil {
		t.Fatalf("rebind preferred port %d: %v", port1, err)
	}
	defer func() { _ = ln3.Close() }()
	if port3 != port1 {
		t.Fatalf("rebind preferred port got %d, want %d", port3, port1)
	}
}

func TestGatewayMountsADEAndProxiesBotToolsWithRetry(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	upstreamAddr := ln.Addr().String()
	_ = ln.Close()

	proxy := NewBotToolsProxy(nil, nil)
	proxy.SetUpstream("http://" + upstreamAddr)
	proxy.SetRetryBackoffs([]time.Duration{
		30 * time.Millisecond,
		60 * time.Millisecond,
		120 * time.Millisecond,
	})

	ade := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ade":true}`))
	})
	gw := NewGateway(0, ade, proxy)
	origin, _, err := gw.EnsureListening()
	if err != nil {
		t.Fatalf("EnsureListening: %v", err)
	}
	defer func() { _ = gw.Close() }()

	adeResp, err := http.Post(origin+"/ade/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST /ade/mcp: %v", err)
	}
	adeBody, _ := io.ReadAll(adeResp.Body)
	_ = adeResp.Body.Close()
	if adeResp.StatusCode != http.StatusOK || string(adeBody) != `{"ade":true}` {
		t.Fatalf("unexpected /ade/mcp response: %d %s", adeResp.StatusCode, string(adeBody))
	}

	var srv *httptest.Server
	started := make(chan struct{})
	go func() {
		time.Sleep(50 * time.Millisecond)
		reLn, rerr := net.Listen("tcp", upstreamAddr)
		if rerr == nil {
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Host != upstreamAddr {
					http.Error(w, "bad host", http.StatusForbidden)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			s.Listener = reLn
			s.Start()
			srv = s
		}
		close(started)
	}()

	botResp, err := http.Post(origin+"/bot-tools/cred_abcd1234/mcp", "application/json", strings.NewReader(`{"ping":1}`))
	<-started
	if srv != nil {
		defer srv.Close()
	}
	if err != nil {
		t.Fatalf("POST /bot-tools/...: %v", err)
	}
	botBody, _ := io.ReadAll(botResp.Body)
	_ = botResp.Body.Close()
	if botResp.StatusCode != http.StatusOK || string(botBody) != `{"ok":true}` {
		t.Fatalf("expected retry proxy success, got status=%d body=%s", botResp.StatusCode, string(botBody))
	}
}
