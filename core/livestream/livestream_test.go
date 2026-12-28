package livestream

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/sqliteinspect"
)

type stubTerminalReader struct {
	panes map[string]stubPane
	order []string
}

type stubPane struct {
	info TerminalPaneInfo
	text string
}

func (s *stubTerminalReader) ListPanes() []TerminalPaneInfo {
	out := make([]TerminalPaneInfo, 0, len(s.order))
	for _, id := range s.order {
		if p, ok := s.panes[id]; ok {
			out = append(out, p.info)
		}
	}
	return out
}

func (s *stubTerminalReader) ReadPane(paneID string) (string, string, bool, bool) {
	p, ok := s.panes[paneID]
	if !ok {
		return "", "", false, false
	}
	return p.text, p.info.Title, p.info.Running, true
}

func TestStripANSIAndSplitProgressFrames(t *testing.T) {
	plain := "Epoch 1/3 | step=10 | loss=1.42"
	if got := StripANSI(plain); got != plain {
		t.Fatalf("StripANSI plain = %q, want %q", got, plain)
	}
	allocs := testing.AllocsPerRun(50, func() {
		_ = StripANSI(plain)
	})
	if allocs != 0 {
		t.Fatalf("StripANSI plain allocs = %v, want 0", allocs)
	}

	colored := "\x1b]0;train\x07\x1b[36mEpoch 1/3:\x1b[0m 10%|█| 10/100 [loss=\x1b[33m1.82\x1b[0m, lr=1.2e-4]\r" +
		"\x1b[36mEpoch 1/3:\x1b[0m 20%|██| 20/100 [loss=\x1b[33m1.41\x1b[0m, lr=1.1e-4]\n" +
		"\x1b[31mWARNING: grad norm spike 42.1\x1b[0m\r\n"

	frames, tails := SplitProgressFrames(colored)
	if len(frames) != 3 {
		t.Fatalf("frames len = %d (%v), want 3", len(frames), frames)
	}
	if len(tails) != 2 {
		t.Fatalf("tails len = %d (%v), want 2", len(tails), tails)
	}
	if !strings.Contains(frames[0], "10/100") || !strings.Contains(frames[1], "20/100") {
		t.Fatalf("unexpected tqdm frames: %v", frames)
	}
	if strings.Contains(tails[0], "10/100") || !strings.Contains(tails[0], "20/100") {
		t.Fatalf("tail must keep latest CR frame, got %q", tails[0])
	}
	if tails[1] != "WARNING: grad norm spike 42.1" {
		t.Fatalf("tails[1] = %q", tails[1])
	}
}

func TestCoerceValueAndFormats(t *testing.T) {
	cases := []struct {
		raw   string
		want  float64
		isNum bool
	}{
		{raw: "1.2e-4", want: 0.00012, isNum: true},
		{raw: "91.4%", want: 91.4, isNum: true},
		{raw: "18.4GB", want: 18.4, isNum: true},
		{raw: "24.5ms", want: 24.5, isNum: true},
		{raw: "5.25it/s", want: 5.25, isNum: true},
		{raw: "NaN", isNum: false},
		{raw: "Inf", isNum: false},
		{raw: "CUDA OOM", isNum: false},
		{raw: "3/10", isNum: false},
	}
	for _, tc := range cases {
		val, num, ok := CoerceValue(tc.raw)
		if ok != tc.isNum {
			t.Errorf("CoerceValue(%q) isNum = %v, want %v (val=%v)", tc.raw, ok, tc.isNum, val)
			continue
		}
		if tc.isNum {
			if num != tc.want {
				t.Errorf("CoerceValue(%q) = %v, want %v", tc.raw, num, tc.want)
			}
		} else if s, isStr := val.(string); !isStr || s != tc.raw {
			t.Errorf("CoerceValue(%q) preserved val = %#v, want string %q", tc.raw, val, tc.raw)
		}
	}

	jsonlP, err := newLineParser("jsonl", "", "")
	if err != nil {
		t.Fatalf("jsonl parser: %v", err)
	}
	jVals, ok := jsonlP.Parse(`{"step":10,"loss":0.42,"acc":"91.4%","tag":"ok"}`)
	if !ok || jVals["loss"] != 0.42 || jVals["acc"] != 91.4 || jVals["tag"] != "ok" {
		t.Fatalf("unexpected jsonl parse: ok=%v vals=%v", ok, jVals)
	}

	csvP, err := newLineParser("csv", "", "")
	if err != nil {
		t.Fatalf("csv parser: %v", err)
	}
	if _, ok := csvP.Parse("step,loss,vram"); ok {
		t.Fatal("expected CSV header row not to emit a data point")
	}
	cVals, ok := csvP.Parse("10,0.88,18.4GB")
	if !ok || cVals["step"] != 10.0 || cVals["loss"] != 0.88 || cVals["vram"] != 18.4 {
		t.Fatalf("unexpected csv parse: ok=%v vals=%v", ok, cVals)
	}
}

func TestStreamParsePyTorchTqdmAppendAndTruncation(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "train.log")

	now := time.Date(2026, 12, 22, 18, 45, 0, 0, time.UTC)
	reg := NewRegistry(Options{
		Policy: Policy{DefaultMaxPoints: 50, IdleSlowdownSec: 30},
		Now:    func() time.Time { return now },
	})
	defer reg.Close()

	initial := "\x1b[32mEpoch 1/3\x1b[0m 10/100 | loss=1.80 lr=1.2e-4 vram=18.4GB acc=71.2%\r" +
		"\x1b[32mEpoch 1/3\x1b[0m 20/100 | loss=1.40 lr=1.1e-4 vram=18.6GB acc=78.5%\n" +
		"WARNING: grad norm spike 42.1\n"
	if err := os.WriteFile(logPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial log: %v", err)
	}

	args := map[string]any{
		"source": "file",
		"path":   logPath,
		"format": "regex",
		"pattern": `(?P<step>\d+)/(?P<total>\d+)\s*\|\s*loss=(?P<loss>[0-9.eE+-]+)` +
			`\s+lr=(?P<lr>[0-9.eE+-]+)\s+vram=(?P<vram>\S+)\s+acc=(?P<acc>\S+)`,
		"alert_pattern":    `WARNING|OOM|NaN`,
		"progress_current": "step",
		"progress_total":   "total",
	}

	res1, err := reg.Execute(context.Background(), "stream.parse", args, nil)
	if err != nil {
		t.Fatalf("first execute: %v", err)
	}
	m1 := res1.(map[string]any)
	if m1["status"] != "live" || m1["matched_points"] != 2.0 {
		t.Fatalf("tick 1 status=%v matched=%v", m1["status"], m1["matched_points"])
	}
	if m1["alert_count"] != 1.0 {
		t.Fatalf("alert_count = %v, want 1", m1["alert_count"])
	}
	cols1 := m1["columns"].(map[string]any)
	lossCol := cols1["loss"].([]any)
	if len(lossCol) != 2 || lossCol[0] != 1.8 || lossCol[1] != 1.4 {
		t.Fatalf("loss column = %v", lossCol)
	}
	prog1 := m1["progress"].(map[string]any)
	if prog1["current"] != 20.0 || prog1["total"] != 100.0 || prog1["pct"] != 20.0 {
		t.Fatalf("progress tick 1 = %v", prog1)
	}

	now = now.Add(2 * time.Second)
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, err = f.WriteString("\x1b[32mEpoch 1/3\x1b[0m 40/100 | loss=0.90 lr=1.0e-4 vram=18.8GB acc=86.0%\n")
	_ = f.Close()
	if err != nil {
		t.Fatalf("append log: %v", err)
	}

	res2, err := reg.Execute(context.Background(), "stream.parse", args, nil)
	if err != nil {
		t.Fatalf("second execute: %v", err)
	}
	m2 := res2.(map[string]any)
	if m2["matched_points"] != 3.0 {
		t.Fatalf("tick 2 matched_points = %v, want 3", m2["matched_points"])
	}
	prog2 := m2["progress"].(map[string]any)
	if prog2["pct"] != 40.0 || prog2["rate_per_sec"] != 10.0 || prog2["eta_seconds"] != 6.0 {
		t.Fatalf("progress tick 2 = %v", prog2)
	}
	stats2 := m2["stats"].(map[string]any)["loss"].(map[string]any)
	if stats2["min"] != 0.9 || stats2["max"] != 1.8 {
		t.Fatalf("loss stats = %v", stats2)
	}

	now = now.Add(35 * time.Second)
	resIdle, err := reg.Execute(context.Background(), "stream.parse", args, nil)
	if err != nil {
		t.Fatalf("idle execute: %v", err)
	}
	if resIdle.(map[string]any)["status"] != "idle" {
		t.Fatalf("expected idle status after 35s, got %v", resIdle.(map[string]any)["status"])
	}

	now = now.Add(2 * time.Second)
	truncated := "Epoch 1/3 5/100 | loss=2.50 lr=2.0e-4 vram=16.0GB acc=40.0%\n"
	if err := os.WriteFile(logPath, []byte(truncated), 0o600); err != nil {
		t.Fatalf("truncate log: %v", err)
	}
	res3, err := reg.Execute(context.Background(), "stream.parse", args, nil)
	if err != nil {
		t.Fatalf("post-truncation execute: %v", err)
	}
	m3 := res3.(map[string]any)
	if m3["matched_points"] != 1.0 || m3["alert_count"] != 0.0 {
		t.Fatalf("truncation did not reset buffer: matched=%v alerts=%v", m3["matched_points"], m3["alert_count"])
	}
	latest3 := m3["latest"].(map[string]any)
	if latest3["step"] != 5.0 || latest3["loss"] != 2.5 {
		t.Fatalf("unexpected latest after truncation: %v", latest3)
	}

	rotatedOld := filepath.Join(tmpDir, "train.log.1")
	if err := os.Rename(logPath, rotatedOld); err != nil {
		t.Fatalf("rename for rotation: %v", err)
	}
	rotatedNew := "Epoch 2/3 1/100 | loss=3.10 lr=2.0e-4 vram=16.0GB acc=30.0%\n" +
		"Epoch 2/3 2/100 | loss=2.90 lr=2.0e-4 vram=16.0GB acc=35.0%\n"
	if err := os.WriteFile(logPath, []byte(rotatedNew), 0o600); err != nil {
		t.Fatalf("write rotated log: %v", err)
	}
	now = now.Add(2 * time.Second)
	res4, err := reg.Execute(context.Background(), "stream.parse", args, nil)
	if err != nil {
		t.Fatalf("post-rotation execute: %v", err)
	}
	m4 := res4.(map[string]any)
	if m4["matched_points"] != 2.0 || m4["latest"].(map[string]any)["loss"] != 2.9 {
		t.Fatalf("rotation did not reset on new file identity: %v", m4)
	}
}

func TestWSLRunningGuardAndUNCRejection(t *testing.T) {
	uncPaths := []string{
		`\\wsl$\Ubuntu\home\user\train.log`,
		`\\wsl.localhost\Ubuntu\home\user\train.log`,
		`\\?\UNC\wsl.localhost\Ubuntu\home\user\train.log`,
		`//wsl$/Ubuntu/home/user/train.log`,
	}
	reg := NewRegistry(Options{})
	defer reg.Close()

	for _, p := range uncPaths {
		_, err := reg.Execute(context.Background(), "stream.parse", map[string]any{
			"source": "file",
			"path":   p,
		}, nil)
		if !errors.Is(err, ErrWSLUNCRejected) {
			t.Errorf("path %q err = %v, want ErrWSLUNCRejected", p, err)
		}
	}

	execCalls := 0
	running := false
	wslReg := NewRegistry(Options{
		IsWSLDistroRunning: func(_ context.Context, distro string) bool {
			return running && distro == "Ubuntu"
		},
	})
	defer wslReg.Close()
	wslReg.wslExec = func(_ context.Context, distro string, args ...string) ([]byte, error) {
		execCalls++
		payload := "step=10 loss=1.25\n"
		header := fmt.Sprintf("META %d 10 20 0 0\n", len(payload))
		return []byte(header + payload), nil
	}

	wslArgs := map[string]any{
		"source": "file",
		"distro": "Ubuntu",
		"path":   "/home/user/train.log",
		"format": "kv",
	}
	_, err := wslReg.Execute(context.Background(), "stream.parse", wslArgs, nil)
	if !errors.Is(err, ErrWSLDistroStopped) {
		t.Fatalf("stopped distro err = %v, want ErrWSLDistroStopped", err)
	}
	if execCalls != 0 {
		t.Fatalf("wslExec invoked %d times while distro stopped, want 0", execCalls)
	}

	running = true
	res, err := wslReg.Execute(context.Background(), "stream.parse", wslArgs, nil)
	if err != nil {
		t.Fatalf("running distro execute: %v", err)
	}
	if execCalls != 1 {
		t.Fatalf("wslExec calls = %d, want 1", execCalls)
	}
	m := res.(map[string]any)
	if m["matched_points"] != 1.0 || m["latest"].(map[string]any)["loss"] != 1.25 {
		t.Fatalf("unexpected wsl parse result: %v", m)
	}
}

func TestTerminalIncrementalDiffAndFinishedTransition(t *testing.T) {
	term := &stubTerminalReader{
		order: []string{"pane-1"},
		panes: map[string]stubPane{
			"pane-1": {
				info: TerminalPaneInfo{
					PaneID:  "pane-1",
					Title:   "train.py",
					CWD:     "/work",
					Running: true,
					Active:  true,
				},
				text: "step=1 loss=2.0\nstep=2 loss=1.8\nstep=3 loss=1.6\n",
			},
		},
	}

	reg := NewRegistry(Options{})
	defer reg.Close()

	listRes, err := reg.Execute(context.Background(), "terminal.list", nil, term)
	if err != nil {
		t.Fatalf("terminal.list: %v", err)
	}
	panes := listRes.(map[string]any)["panes"].([]any)
	if len(panes) != 1 || panes[0].(map[string]any)["pane_id"] != "pane-1" {
		t.Fatalf("unexpected panes: %v", panes)
	}

	args := map[string]any{"source": "terminal", "pane_id": "active", "format": "kv"}
	r1, err := reg.Execute(context.Background(), "stream.parse", args, term)
	if err != nil {
		t.Fatalf("terminal tick 1: %v", err)
	}
	if r1.(map[string]any)["matched_points"] != 3.0 {
		t.Fatalf("tick 1 matched = %v, want 3", r1.(map[string]any)["matched_points"])
	}

	p := term.panes["pane-1"]
	p.text = "step=2 loss=1.8\nstep=3 loss=1.6\nstep=4 loss=1.2\nstep=5 loss=0.9\n"
	term.panes["pane-1"] = p

	r2, err := reg.Execute(context.Background(), "stream.parse", args, term)
	if err != nil {
		t.Fatalf("terminal tick 2: %v", err)
	}
	m2 := r2.(map[string]any)
	if m2["matched_points"] != 5.0 || m2["status"] != "live" {
		t.Fatalf("scrollback shift duplicated or dropped lines: matched=%v status=%v", m2["matched_points"], m2["status"])
	}

	p.text = "step=2 loss=1.8\nstep=3 loss=1.6\nstep=4 loss=1.2\nstep=6 loss=0.7\n"
	term.panes["pane-1"] = p
	r3, err := reg.Execute(context.Background(), "stream.parse", args, term)
	if err != nil {
		t.Fatalf("terminal tick 3: %v", err)
	}
	if r3.(map[string]any)["matched_points"] != 6.0 {
		t.Fatalf("in-place last-line update matched=%v, want 6", r3.(map[string]any)["matched_points"])
	}

	p.info.Running = false
	term.panes["pane-1"] = p
	r4, err := reg.Execute(context.Background(), "stream.parse", args, term)
	if err != nil {
		t.Fatalf("terminal tick 4: %v", err)
	}
	if r4.(map[string]any)["status"] != "finished" {
		t.Fatalf("expected finished status when !running and no new lines, got %v", r4.(map[string]any)["status"])
	}
}

func TestProcessStatsCurrentPID(t *testing.T) {
	now := time.Now()
	reg := NewRegistry(Options{
		Now: func() time.Time { return now },
	})
	defer reg.Close()

	pid := os.Getpid()
	res1, err := reg.Execute(context.Background(), "process.stats", map[string]any{
		"pid":              pid,
		"include_children": false,
	}, nil)
	if err != nil {
		t.Fatalf("process.stats tick 1: %v", err)
	}
	m1 := res1.(map[string]any)
	if m1["status"] != "live" || m1["pid"] != float64(pid) {
		t.Fatalf("unexpected process.stats: %v", m1)
	}
	if m1["rss_mb"].(float64) <= 0 {
		t.Fatalf("expected positive rss_mb for current PID, got %v", m1["rss_mb"])
	}

	now = now.Add(time.Second)
	res2, err := reg.Execute(context.Background(), "process.stats", map[string]any{
		"pid":              pid,
		"include_children": true,
	}, nil)
	if err != nil {
		t.Fatalf("process.stats tick 2: %v", err)
	}
	if res2.(map[string]any)["status"] != "live" {
		t.Fatalf("include_children status = %v, want live", res2.(map[string]any)["status"])
	}

	now = now.Add(time.Second)
	res3, err := reg.Execute(context.Background(), "process.stats", map[string]any{
		"pid": pid,
	}, nil)
	if err != nil {
		t.Fatalf("process.stats tick 3: %v", err)
	}
	hist := res3.(map[string]any)["history"].(map[string]any)
	if len(hist["labels"].([]any)) != 2 || len(hist["rss_mb"].([]any)) != 2 {
		t.Fatalf("expected 2 history points, got %v", hist)
	}

	exitedRes, err := reg.Execute(context.Background(), "process.stats", map[string]any{
		"pid": 99999999,
	}, nil)
	if err != nil {
		t.Fatalf("exited pid returned error: %v", err)
	}
	if exitedRes.(map[string]any)["status"] != "exited" {
		t.Fatalf("nonexistent pid status = %v, want exited", exitedRes.(map[string]any)["status"])
	}
}

func TestHTTPLocalJSONPrometheusAndSecurityGuards(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected ambient auth header sent")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"qps":142.5,"gpu":{"util":87},"ignored":1}`))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte("# HELP reqs total\n# TYPE reqs counter\n" +
			"http_requests_total{method=\"GET\",path=\"/a,b\"} 1024\n" +
			"gpu_memory_mb 18432\n" +
			"dropped_metric 99\n"))
	})
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1/json", http.StatusFound)
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"pad":"` + strings.Repeat("x", maxLocalHTTPBytes+64) + `"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	reg := NewRegistry(Options{
		Policy: Policy{LoopbackHTTPEnabled: false},
	})
	defer reg.Close()

	_, err := reg.Execute(context.Background(), "http.get_local", map[string]any{
		"url": srv.URL + "/json",
	}, nil)
	if !errors.Is(err, ErrLoopbackHTTPDisabled) {
		t.Fatalf("disabled policy err = %v, want ErrLoopbackHTTPDisabled", err)
	}

	reg.SetPolicy(Policy{LoopbackHTTPEnabled: true})

	jRes, err := reg.Execute(context.Background(), "http.get_local", map[string]any{
		"url":     srv.URL + "/json",
		"format":  "json",
		"metrics": []any{"qps", "gpu.util"},
	}, nil)
	if err != nil {
		t.Fatalf("http.get_local json: %v", err)
	}
	jMetrics := jRes.(map[string]any)["metrics"].(map[string]any)
	if jMetrics["qps"] != 142.5 || jMetrics["gpu.util"] != 87.0 {
		t.Fatalf("filtered json metrics = %v", jMetrics)
	}
	if _, exists := jMetrics["ignored"]; exists {
		t.Fatalf("unrequested metric leaked into filtered json: %v", jMetrics)
	}

	pRes, err := reg.Execute(context.Background(), "http.get_local", map[string]any{
		"url":     srv.URL + "/metrics",
		"format":  "prometheus",
		"metrics": []string{"http_requests_total", "gpu_memory_mb"},
	}, nil)
	if err != nil {
		t.Fatalf("http.get_local prometheus: %v", err)
	}
	pMap := pRes.(map[string]any)
	pMetrics := pMap["metrics"].(map[string]any)
	if pMetrics["http_requests_total"] != 1024.0 || pMetrics["gpu_memory_mb"] != 18432.0 {
		t.Fatalf("prometheus metrics = %v", pMetrics)
	}
	if _, exists := pMetrics["dropped_metric"]; exists {
		t.Fatalf("dropped_metric should have been filtered out")
	}
	if pMap["metric_count"] != 2.0 {
		t.Fatalf("metric_count = %v, want 2", pMap["metric_count"])
	}

	if _, err := reg.Execute(context.Background(), "http.get_local", map[string]any{
		"url": srv.URL + "/redir",
	}, nil); !errors.Is(err, ErrRedirectBlocked) {
		t.Fatalf("redirect err = %v, want ErrRedirectBlocked", err)
	}

	if _, err := reg.Execute(context.Background(), "http.get_local", map[string]any{
		"url": srv.URL + "/big",
	}, nil); err == nil {
		t.Fatal("expected >512 KiB http.get_local body to be rejected")
	}

	ssrfTargets := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://192.168.1.1:8080/metrics",
		"http://0.0.0.0:8000/metrics",
		"http://[::ffff:169.254.169.254]/metrics",
		"file:///etc/passwd",
		"http://user:pass@127.0.0.1:8000/metrics",
	}
	for _, target := range ssrfTargets {
		if _, err := reg.Execute(context.Background(), "http.get_local", map[string]any{
			"url": target,
		}, nil); err == nil {
			t.Errorf("expected SSRF target %q to be rejected", target)
		}
	}

	if err := loopbackDialControl("tcp4", "127.0.0.1:8000", nil); err != nil {
		t.Fatalf("loopbackDialControl rejected 127.0.0.1: %v", err)
	}
	if err := loopbackDialControl("tcp6", "[::1]:8000", nil); err != nil {
		t.Fatalf("loopbackDialControl rejected ::1: %v", err)
	}
	if err := loopbackDialControl("tcp6", "[::ffff:127.0.0.1]:8000", nil); err != nil {
		t.Fatalf("loopbackDialControl rejected v4-mapped loopback: %v", err)
	}
	if err := loopbackDialControl("tcp4", "93.184.216.34:80", nil); !errors.Is(err, ErrNonLoopbackAddress) {
		t.Fatalf("loopbackDialControl public IP err = %v, want ErrNonLoopbackAddress", err)
	}
	if err := loopbackDialControl("tcp6", "[::ffff:192.168.1.1]:8080", nil); !errors.Is(err, ErrNonLoopbackAddress) {
		t.Fatalf("loopbackDialControl v4-mapped LAN err = %v, want ErrNonLoopbackAddress", err)
	}
}

func TestAllowlistInvalidRE2DownsamplingAndEviction(t *testing.T) {
	now := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)
	reg := NewRegistry(Options{
		Policy: Policy{DefaultMaxPoints: 10},
		Now:    func() time.Time { return now },
	})
	defer reg.Close()

	if _, err := reg.Execute(context.Background(), "shell.exec", nil, nil); !errors.Is(err, ErrToolNotAllowed) {
		t.Fatalf("unknown tool err = %v, want ErrToolNotAllowed", err)
	}

	tmpFile := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(tmpFile, []byte("a=1\n"), 0o600); err != nil {
		t.Fatalf("write temp: %v", err)
	}

	invalidRE2 := []map[string]any{
		{"source": "file", "path": tmpFile, "format": "regex", "pattern": "(?P<x>[unclosed"},
		{"source": "file", "path": tmpFile, "format": "regex", "pattern": `(\d+)`},
		{"source": "file", "path": tmpFile, "format": "regex", "pattern": strings.Repeat("a", maxPatternBytes+1)},
		{"source": "file", "path": tmpFile, "format": "kv", "alert_pattern": "[bad"},
		{"source": "file", "path": tmpFile, "format": "kv", "alert_pattern": strings.Repeat("a", maxAlertPatternBytes+1)},
	}
	for i, args := range invalidRE2 {
		if _, err := reg.Execute(context.Background(), "stream.parse", args, nil); err == nil {
			t.Errorf("case %d: expected invalid RE2 rejection", i)
		}
	}

	sb := newSeriesBuffer("step", nil, "", nil)
	for i := 1; i <= 1500; i++ {
		sb.AddPoint(map[string]any{"step": float64(i), "loss": float64(1500 - i)}, now)
	}
	snap := sb.Snapshot("live", "big.log", now, 2000, 5)
	labels := snap["labels"].([]any)
	if len(labels) != hardCapSeriesMaxPoints {
		t.Fatalf("downsampled len = %d, want hard cap %d", len(labels), hardCapSeriesMaxPoints)
	}
	if labels[0] != "1" || labels[len(labels)-1] != "1500" {
		t.Fatalf("downsampling must preserve endpoints, got first=%v last=%v", labels[0], labels[len(labels)-1])
	}

	term := &stubTerminalReader{panes: make(map[string]stubPane)}
	for i := range 40 {
		id := fmt.Sprintf("p-%d", i)
		term.order = append(term.order, id)
		term.panes[id] = stubPane{
			info: TerminalPaneInfo{PaneID: id, Title: id, Running: true},
			text: fmt.Sprintf("step=%d\n", i),
		}
		now = now.Add(time.Millisecond)
		if _, err := reg.Execute(context.Background(), "stream.parse", map[string]any{
			"source":  "terminal",
			"pane_id": id,
		}, term); err != nil {
			t.Fatalf("populate %s: %v", id, err)
		}
	}
	reg.mu.Lock()
	countAfterLRU := len(reg.entries)
	reg.mu.Unlock()
	if countAfterLRU != maxCachedEntries {
		t.Fatalf("LRU cache count = %d, want %d", countAfterLRU, maxCachedEntries)
	}

	evictedEarly := reg.PruneIdle(now.Add(59 * time.Second))
	if evictedEarly != 0 {
		t.Fatalf("PruneIdle at +59s evicted %d entries, want 0", evictedEarly)
	}
	evictedAll := reg.PruneIdle(now.Add(61 * time.Second))
	if evictedAll != maxCachedEntries {
		t.Fatalf("PruneIdle at +61s evicted %d, want %d", evictedAll, maxCachedEntries)
	}
}

func TestStage2AuditAndTearRegressions(t *testing.T) {
	utf8Cases := []string{
		"❌ step=10 loss=0.42",
		"平均 step=10 loss=0.42",
		"中国 step=10 loss=0.42",
		"监控：“正常” step=10 loss=0.42",
	}
	for _, s := range utf8Cases {
		got := StripANSI(s)
		if got != s || !utf8.ValidString(got) {
			t.Fatalf("StripANSI(%q) corrupted UTF-8: got %q", s, got)
		}
		if allocs := testing.AllocsPerRun(20, func() { _ = StripANSI(s) }); allocs != 0 {
			t.Fatalf("StripANSI(%q) allocs = %v, want 0", s, allocs)
		}
	}
	if got := StripANSI("\xc2\x9b31mred\xc2\x9b0m \xc2\x9d0;title\xc2\x9cok"); got != "red ok" {
		t.Fatalf("StripANSI UTF-8 C1 = %q, want %q", got, "red ok")
	}

	reg := NewRegistry(Options{
		Policy: Policy{LoopbackHTTPEnabled: true, DefaultMaxPoints: 50},
	})
	defer reg.Close()

	for _, unc := range []string{
		`\\wsl.localhost.\Ubuntu\home\u\train.log`,
		`\??\UNC\wsl.localhost\Ubuntu\home\u\train.log`,
		`\\?\GLOBALROOT\Device\Mup\wsl.localhost\Ubuntu\home\u\train.log`,
		`\\?\GLOBALROOT\Device\P9Rdr\wsl.localhost\Ubuntu\home\u\train.log`,
		`  \\wsl$\Ubuntu\home\u\train.log`,
	} {
		if _, err := reg.Execute(context.Background(), "stream.parse", map[string]any{
			"source": "file", "path": unc,
		}, nil); !errors.Is(err, ErrWSLUNCRejected) {
			t.Fatalf("path %q err = %v, want ErrWSLUNCRejected", unc, err)
		}
	}
	for _, tc := range []struct{ distro, path string }{
		{"-d", "/tmp/a.log"},
		{".bad", "/tmp/a.log"},
		{"Ubuntu\n--exec", "/tmp/a.log"},
		{"Ubuntu", "relative/a.log"},
		{"Ubuntu", "/home/u/../../etc/passwd"},
		{"Ubuntu", `/home/u\a.log`},
	} {
		if _, err := reg.Execute(context.Background(), "stream.parse", map[string]any{
			"source": "file", "distro": tc.distro, "path": tc.path,
		}, nil); err == nil {
			t.Fatalf("expected WSL rejection for distro=%q path=%q", tc.distro, tc.path)
		}
	}

	tick := 0
	exactLinePrefix := "big_metric{pad=\""
	exactLineSuffix := "\"} 42"
	padLen := maxLocalHTTPBytes - len(exactLinePrefix) - len(exactLineSuffix)
	exact512KiBLine := exactLinePrefix + strings.Repeat("a", padLen) + exactLineSuffix

	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		tick++
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = fmt.Fprintf(w,
			"http_requests_total %d\nrequest_latency_ms %.1f\nhttp_errors_total %d\nfoo.bar 99\nfoo+1 88\n",
			4200+tick*10, 12.5+float64(tick), 7,
		)
	})
	mux.HandleFunc("/exact512k", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(exact512KiBLine))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	now := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)
	httpReg := NewRegistry(Options{
		Policy: Policy{LoopbackHTTPEnabled: true, DefaultMaxPoints: 20},
		Now:    func() time.Time { return now },
	})
	defer httpReg.Close()

	for _, badHost := range []string{
		"http://evil.example.com/metrics",
		"http://127.0.0.1.nip.io/metrics",
		"http://[::1%25eth0]:8000/metrics",
	} {
		_, err := httpReg.Execute(context.Background(), "http.get_local", map[string]any{"url": badHost}, nil)
		if !errors.Is(err, ErrNonLoopbackAddress) {
			t.Fatalf("url %q err = %v, want ErrNonLoopbackAddress", badHost, err)
		}
	}

	httpArgs := map[string]any{
		"url":     srv.URL + "/metrics",
		"format":  "prometheus",
		"metrics": []string{"http_requests_total", "request_latency_ms", "http_errors_total"},
	}
	if _, err := httpReg.Execute(context.Background(), "http.get_local", httpArgs, nil); err != nil {
		t.Fatalf("http.get_local tick 1: %v", err)
	}
	now = now.Add(2 * time.Second)
	res2, err := httpReg.Execute(context.Background(), "http.get_local", httpArgs, nil)
	if err != nil {
		t.Fatalf("http.get_local tick 2: %v", err)
	}
	m2 := res2.(map[string]any)
	latest := m2["latest"].(map[string]any)
	labels := m2["labels"].([]any)
	cols := m2["columns"].(map[string]any)
	latCol := cols["request_latency_ms"].([]any)
	if latest["http_requests_total"] != 4220.0 || latest["http_errors_total"] != 7.0 {
		t.Fatalf("http.get_local latest mismatch: %v", latest)
	}
	if len(labels) != 2 || len(latCol) != 2 || latCol[0] != 13.5 || latCol[1] != 14.5 {
		t.Fatalf("http.get_local series mismatch: labels=%v latCol=%v", labels, latCol)
	}
	if _, leaked := m2["metrics"].(map[string]any)["foo"]; leaked {
		t.Fatalf("malformed prometheus line foo.bar/foo+1 leaked into metrics: %v", m2["metrics"])
	}

	res512, err := httpReg.Execute(context.Background(), "http.get_local", map[string]any{
		"url": srv.URL + "/exact512k", "format": "prometheus",
	}, nil)
	if err != nil {
		t.Fatalf("exact 512 KiB single-line prometheus failed: %v", err)
	}
	if res512.(map[string]any)["metrics"].(map[string]any)["big_metric"] != 42.0 {
		t.Fatalf("exact 512 KiB metric value mismatch: %v", res512)
	}

	sb := newSeriesBuffer("step", nil, "", nil)
	sb.AddPoint(map[string]any{"step": 1.0, "loss": 1e305}, now)
	sb.AddPoint(map[string]any{"step": 2.0, "loss": 1e305}, now.Add(time.Second))
	sb.AddPoint(map[string]any{"step": 3.0, "loss": 1e308}, now.Add(2*time.Second))
	sb.AddPoint(map[string]any{"step": 4.0, "loss": 1e308}, now.Add(3*time.Second))
	snap := sb.Snapshot("live", "extreme.log", now.Add(3*time.Second), 10, 5)
	if _, err := json.Marshal(snap); err != nil {
		t.Fatalf("json.Marshal failed on extreme float snapshot: %v", err)
	}
	if got := roundDecimal(1e305, 6); math.IsInf(got, 0) || got != 1e305 {
		t.Fatalf("roundDecimal(1e305, 6) = %v, want 1e305", got)
	}

	partialPath := filepath.Join(t.TempDir(), "partial.log")
	if err := os.WriteFile(partialPath, []byte("step=1 loss=1.5\nstep=2 lo"), 0o600); err != nil {
		t.Fatalf("write partial tick 1: %v", err)
	}
	pArgs := map[string]any{"source": "file", "path": partialPath, "format": "kv"}
	pr1, err := httpReg.Execute(context.Background(), "stream.parse", pArgs, nil)
	if err != nil {
		t.Fatalf("partial tick 1: %v", err)
	}
	if pr1.(map[string]any)["matched_points"] != 1.0 {
		t.Fatalf("partial tick 1 matched_points = %v, want 1", pr1.(map[string]any)["matched_points"])
	}
	f, err := os.OpenFile(partialPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open append partial: %v", err)
	}
	_, _ = f.WriteString("ss=0.75\n")
	_ = f.Close()
	pr2, err := httpReg.Execute(context.Background(), "stream.parse", pArgs, nil)
	if err != nil {
		t.Fatalf("partial tick 2: %v", err)
	}
	pm2 := pr2.(map[string]any)
	latest2 := pm2["latest"].(map[string]any)
	if pm2["matched_points"] != 2.0 || latest2["loss"] != 0.75 {
		t.Fatalf("partial write corrupted metric: matched=%v latest=%v", pm2["matched_points"], latest2)
	}
	if _, bogus := latest2["ss"]; bogus {
		t.Fatalf("bogus split key 'ss' leaked into latest: %v", latest2)
	}

	lruReg := NewRegistry(Options{Now: func() time.Time { return now }})
	defer lruReg.Close()
	term := &stubTerminalReader{
		order: []string{"p1"},
		panes: map[string]stubPane{
			"p1": {info: TerminalPaneInfo{PaneID: "p1", Title: "active", Running: true}, text: "step=1 loss=1.0\n"},
		},
	}
	if _, err := lruReg.Execute(context.Background(), "stream.parse", map[string]any{
		"source": "terminal", "pane_id": "p1", "format": "kv",
	}, term); err != nil {
		t.Fatalf("seed p1: %v", err)
	}
	for i := range 35 {
		_, err := lruReg.Execute(context.Background(), "stream.parse", map[string]any{
			"source": "terminal", "pane_id": fmt.Sprintf("missing-%d", i), "format": "kv",
		}, term)
		if err == nil {
			t.Fatalf("expected missing pane error on %d", i)
		}
		_, err = lruReg.Execute(context.Background(), "stream.parse", map[string]any{
			"source": "file", "path": filepath.Join(t.TempDir(), fmt.Sprintf("nope-%d.log", i)),
		}, nil)
		if err == nil {
			t.Fatalf("expected missing file error on %d", i)
		}
	}
	p1 := term.panes["p1"]
	p1.text = "step=1 loss=1.0\nstep=2 loss=0.5\n"
	term.panes["p1"] = p1
	resP1, err := lruReg.Execute(context.Background(), "stream.parse", map[string]any{
		"source": "terminal", "pane_id": "p1", "format": "kv",
	}, term)
	if err != nil {
		t.Fatalf("p1 second tick: %v", err)
	}
	if resP1.(map[string]any)["matched_points"] != 2.0 {
		t.Fatalf("healthy stream p1 was evicted by failed lookups: matched=%v", resP1.(map[string]any)["matched_points"])
	}

	pt := newProcessTracker()
	if pct := pt.deltaCPUPct(1, 50*time.Millisecond, now); pct != 0 {
		t.Fatalf("first deltaCPUPct = %v, want 0", pct)
	}
	if pct := pt.deltaCPUPct(1, 90*time.Millisecond, now); pct != 0 {
		t.Fatalf("zero-dt deltaCPUPct = %v, want 0", pct)
	}
	if _, ok := selectProcessByName([]rawProcessSample{{pid: 10, name: "python.exe"}}, ".exe"); ok {
		t.Fatal("selectProcessByName('.exe') must not match arbitrary processes")
	}
	tt := NewTerminalTailer()
	d1 := tt.IngestSnapshot("step=1 loss=1.0\r", true)
	d2 := tt.IngestSnapshot("step=1 loss=1.0", true)
	if len(d1.Frames) != 1 || len(d2.Frames) != 0 {
		t.Fatalf("trailing CR caused duplicate terminal frame: d1=%v d2=%v", d1.Frames, d2.Frames)
	}
}

func TestSQLiteQueryROGlobMetricsAndGPUStats(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "metrics.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE runs (step INTEGER, loss REAL); INSERT INTO runs VALUES (1, 0.9), (2, 0.4);`); err != nil {
		t.Fatalf("seed sqlite: %v", err)
	}
	_ = db.Close()

	reg := NewRegistry(Options{
		IsWSLDistroRunning: func(_ context.Context, distro string) bool { return distro == "Ubuntu" },
		WSLExec: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return []byte("0, RTX 4090, 92, 74, 18000, 24564, 68, 340.5\n"), nil
		},
		SQLiteQueryRO: func(ctx context.Context, path, query string, maxRows, timeoutMS int) (SQLiteQueryResult, error) {
			out, err := sqliteinspect.QueryRO(ctx, path, query, maxRows, timeoutMS)
			if err != nil {
				return SQLiteQueryResult{}, err
			}
			return SQLiteQueryResult{
				Path:      out.Path,
				Columns:   out.Columns,
				Rows:      out.Rows,
				RowCount:  out.RowCount,
				Truncated: out.Truncated,
				Latest:    out.Latest,
			}, nil
		},
	})
	defer reg.Close()

	res, err := reg.Execute(context.Background(), "sqlite.query_ro", map[string]any{
		"path":  dbPath,
		"query": "SELECT step, loss FROM runs ORDER BY step ASC",
	}, nil)
	if err != nil {
		t.Fatalf("sqlite.query_ro: %v", err)
	}
	m := res.(map[string]any)
	if m["row_count"] != 2.0 {
		t.Fatalf("sqlite row_count = %v, want 2", m["row_count"])
	}
	if _, err := reg.Execute(context.Background(), "sqlite.query_ro", map[string]any{
		"path":  dbPath,
		"query": "DELETE FROM runs",
	}, nil); !errors.Is(err, ErrReadOnlySQLViolation) {
		t.Fatalf("write query expected ErrReadOnlySQLViolation, got %v", err)
	}

	_ = os.WriteFile(filepath.Join(dir, "r1.json"), []byte(`{"loss":0.8,"acc":0.6}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "r2.jsonl"), []byte("{\"loss\":0.5}\n{\"loss\":0.3,\"acc\":0.9}\n"), 0o644)
	gres, err := reg.Execute(context.Background(), "glob.metrics", map[string]any{
		"dir":     dir,
		"pattern": "r*.json*",
		"fields":  []string{"loss", "acc"},
	}, nil)
	if err != nil {
		t.Fatalf("glob.metrics: %v", err)
	}
	gm := gres.(map[string]any)
	if gm["file_count"] != 2.0 {
		t.Fatalf("glob file_count = %v, want 2", gm["file_count"])
	}

	gpures, err := reg.Execute(context.Background(), "gpu.stats", map[string]any{"distro": "Ubuntu"}, nil)
	if err != nil {
		t.Fatalf("gpu.stats(wsl): %v", err)
	}
	gpum := gpures.(map[string]any)
	if gpum["gpu_count"] != 1.0 {
		t.Fatalf("gpu_count = %v, want 1", gpum["gpu_count"])
	}
	if _, err := reg.Execute(context.Background(), "gpu.stats", map[string]any{"distro": "StoppedDistro"}, nil); !errors.Is(err, ErrWSLDistroStopped) {
		t.Fatalf("stopped wsl gpu.stats expected ErrWSLDistroStopped, got %v", err)
	}
}

func TestRegistrySnapshotRoundTripAndCaps(t *testing.T) {
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	dir := t.TempDir()
	logPath := filepath.Join(dir, "train.log")
	if err := os.WriteFile(logPath, []byte("step=1 loss=1.5\nstep=2 loss=1.2\n"), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}

	reg1 := NewRegistry(Options{
		Policy: Policy{DefaultMaxPoints: 5, IdleSlowdownSec: 30},
		Now:    clock,
	})
	defer reg1.Close()

	res1, err := reg1.Execute(context.Background(), "stream.parse", map[string]any{
		"source":        "file",
		"path":          logPath,
		"format":        "kv",
		"alert_pattern": "ERROR",
	}, nil)
	if err != nil {
		t.Fatalf("stream.parse file 1: %v", err)
	}
	if got := res1.(map[string]any)["matched_points"]; got != 2.0 {
		t.Fatalf("matched_points = %v, want 2", got)
	}

	term := &stubTerminalReader{
		order: []string{"p1"},
		panes: map[string]stubPane{
			"p1": {
				info: TerminalPaneInfo{PaneID: "p1", Title: "train", Running: true, Active: true},
				text: "step=1 acc=0.5\nstep=2 acc=0.7\n",
			},
		},
	}
	if _, err := reg1.Execute(context.Background(), "stream.parse", map[string]any{
		"source":  "terminal",
		"pane_id": "p1",
		"format":  "kv",
	}, term); err != nil {
		t.Fatalf("stream.parse term 1: %v", err)
	}

	procEntry := newProcessTracker()
	procEntry.lastPID = 4242
	procEntry.lastNam = "worker"
	procEntry.prevCPU[4242] = cpuPrevSample{cpuTime: 250 * time.Millisecond, at: now}
	for i := range 12 {
		procEntry.appendHistory(procHistoryPoint{
			label:  fmt.Sprintf("00:00:%02d", i),
			cpuPct: float64(i),
			rssMB:  128.5,
		})
	}
	if _, _, err := reg1.insertEntry("proc|4242|worker|false", &cachedEntry{proc: procEntry}); err != nil {
		t.Fatalf("insert proc: %v", err)
	}

	httpSB := newSeriesBuffer("__ts", nil, "", nil)
	for i := range 15 {
		httpSB.AddPoint(map[string]any{"__ts": fmt.Sprintf("t%d", i), "qps": float64(i * 10)}, now.Add(time.Duration(i)*time.Second))
	}
	for i := range 140 {
		httpSB.AppendTail([]string{fmt.Sprintf("tail-%d", i)})
	}
	for i := range 70 {
		httpSB.AddAlert(i+1, fmt.Sprintf("ERROR %d", i))
	}
	if _, _, err := reg1.insertEntry("http\x00http://127.0.0.1:9000\x00json\x00", &cachedEntry{httpSeries: httpSB}); err != nil {
		t.Fatalf("insert http: %v", err)
	}

	for i := range 40 {
		now = now.Add(time.Millisecond)
		sb := newSeriesBuffer("step", nil, "", nil)
		sb.AddPoint(map[string]any{"step": float64(i), "v": float64(i)}, now)
		if _, _, err := reg1.insertEntry(fmt.Sprintf("http\x00extra-%02d", i), &cachedEntry{httpSeries: sb}); err != nil {
			t.Fatalf("insert extra %d: %v", i, err)
		}
	}

	snap := reg1.ExportSnapshot()
	if len(snap.Entries) != maxCachedEntries {
		t.Fatalf("exported entries = %d, want cap %d", len(snap.Entries), maxCachedEntries)
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var decoded RegistrySnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}

	regCap := NewRegistry(Options{
		Policy: Policy{DefaultMaxPoints: 5, IdleSlowdownSec: 30},
		Now:    clock,
	})
	defer regCap.Close()
	regCap.ImportSnapshot(decoded)
	regCap.mu.Lock()
	gotCount := len(regCap.entries)
	regCap.mu.Unlock()
	if gotCount != maxCachedEntries {
		t.Fatalf("imported entries = %d, want %d", gotCount, maxCachedEntries)
	}

	regClean := NewRegistry(Options{
		Policy: Policy{DefaultMaxPoints: 5, IdleSlowdownSec: 30},
		Now:    clock,
	})
	defer regClean.Close()

	regSmall := NewRegistry(Options{
		Policy: Policy{DefaultMaxPoints: 5, IdleSlowdownSec: 30},
		Now:    clock,
	})
	defer regSmall.Close()
	if _, err := regSmall.Execute(context.Background(), "stream.parse", map[string]any{
		"source":        "file",
		"path":          logPath,
		"format":        "kv",
		"alert_pattern": "ERROR",
	}, nil); err != nil {
		t.Fatalf("regSmall file: %v", err)
	}
	if _, err := regSmall.Execute(context.Background(), "stream.parse", map[string]any{
		"source":  "terminal",
		"pane_id": "p1",
		"format":  "kv",
	}, term); err != nil {
		t.Fatalf("regSmall term: %v", err)
	}
	_, _, _ = regSmall.insertEntry("proc|4242|worker|false", &cachedEntry{proc: procEntry})
	_, _, _ = regSmall.insertEntry("http\x00http://127.0.0.1:9000\x00json\x00", &cachedEntry{httpSeries: httpSB})

	smallSnap := regSmall.ExportSnapshot()
	smallRaw, err := json.Marshal(smallSnap)
	if err != nil {
		t.Fatalf("marshal smallSnap: %v", err)
	}
	var smallDecoded RegistrySnapshot
	if err := json.Unmarshal(smallRaw, &smallDecoded); err != nil {
		t.Fatalf("unmarshal smallSnap: %v", err)
	}
	for _, ent := range smallDecoded.Entries {
		if ent.HTTPSeries != nil {
			if len(ent.HTTPSeries.Points) != 5 {
				t.Fatalf("http points = %d, want 5", len(ent.HTTPSeries.Points))
			}
			if len(ent.HTTPSeries.Tail) != maxTailCapacity {
				t.Fatalf("http tail = %d, want %d", len(ent.HTTPSeries.Tail), maxTailCapacity)
			}
			if len(ent.HTTPSeries.Alerts) != maxAlertsRetained {
				t.Fatalf("http alerts = %d, want %d", len(ent.HTTPSeries.Alerts), maxAlertsRetained)
			}
		}
		if ent.Proc != nil && len(ent.Proc.History) != 5 {
			t.Fatalf("proc history = %d, want 5", len(ent.Proc.History))
		}
	}

	regClean.ImportSnapshot(smallDecoded)

	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString("step=3 loss=0.9\n")
	_ = f.Close()

	res2, err := regClean.Execute(context.Background(), "stream.parse", map[string]any{
		"source":        "file",
		"path":          logPath,
		"format":        "kv",
		"alert_pattern": "ERROR",
	}, nil)
	if err != nil {
		t.Fatalf("stream.parse file 2: %v", err)
	}
	m2 := res2.(map[string]any)
	if m2["matched_points"] != 3.0 {
		t.Fatalf("post-import file matched_points = %v, want 3", m2["matched_points"])
	}

	term.panes["p1"] = stubPane{
		info: term.panes["p1"].info,
		text: "step=1 acc=0.5\nstep=2 acc=0.7\nstep=3 acc=0.85\n",
	}
	tres2, err := regClean.Execute(context.Background(), "stream.parse", map[string]any{
		"source":  "terminal",
		"pane_id": "p1",
		"format":  "kv",
	}, term)
	if err != nil {
		t.Fatalf("stream.parse term 2: %v", err)
	}
	if tres2.(map[string]any)["matched_points"] != 3.0 {
		t.Fatalf("post-import term matched_points = %v, want 3", tres2.(map[string]any)["matched_points"])
	}
}
