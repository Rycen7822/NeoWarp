package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/core/openuilang"
)

const exact512KiBBytes = 512 * 1024

func init() {
	registerTarget("livestream_engine", openLivestreamTarget)
	registerTarget("surfaces_store", openSurfacesTarget)
}

type synthTermPane struct {
	info livestream.TerminalPaneInfo
	text string
}

type synthTermReader struct {
	mu    sync.RWMutex
	order []string
	panes map[string]synthTermPane
}

func newSynthTermReader() *synthTermReader {
	return &synthTermReader{
		order: []string{"pane-1"},
		panes: map[string]synthTermPane{
			"pane-1": {
				info: livestream.TerminalPaneInfo{
					PaneID:  "pane-1",
					Title:   "train-pane",
					CWD:     "/work",
					Running: true,
					Active:  true,
				},
			},
		},
	}
}

func (s *synthTermReader) ListPanes() []livestream.TerminalPaneInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]livestream.TerminalPaneInfo, 0, len(s.order))
	for _, id := range s.order {
		if p, ok := s.panes[id]; ok {
			out = append(out, p.info)
		}
	}
	return out
}

func (s *synthTermReader) ReadPane(paneID string) (string, string, bool, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.panes[paneID]
	if !ok {
		return "", "", false, false
	}
	return p.text, p.info.Title, p.info.Running, true
}

func (s *synthTermReader) SetPane(paneID, text string, running bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.panes[paneID]
	if !ok {
		s.order = append(s.order, paneID)
		p = synthTermPane{
			info: livestream.TerminalPaneInfo{
				PaneID: paneID,
				Title:  paneID,
				CWD:    "/work",
			},
		}
	}
	p.text = text
	p.info.Running = running
	s.panes[paneID] = p
}

type livestreamTarget struct {
	dir        string
	ownDir     bool
	bug        string
	clock      *fakeClock
	baseTime   time.Time
	logPath    string
	srv        *httptest.Server
	httpTick   atomic.Int64
	reg        *livestream.Registry
	disabledRg *livestream.Registry
	enabledRg  *livestream.Registry
	term       *synthTermReader

	wslProbeCount atomic.Int64
	pruneCount    atomic.Int64
	fileOps       atomic.Int64
	termOps       atomic.Int64
	httpOps       atomic.Int64
	secOps        atomic.Int64
	pruneOps      atomic.Int64

	fileMu         sync.Mutex
	fileStep       int
	expectedFrames int
	pendingPartial bool
	pendingStep    int
	lastFileBytes  int64

	termMu    sync.Mutex
	termStep  int
	termLines []string
	termSeen  bool

	pruneMu     sync.Mutex
	clockMu     sync.RWMutex
	policyMu    sync.RWMutex
	loopbackOn  bool
	maxPoints   int
	sentinelSeq int
}

type livestreamAction struct {
	Op              string `json:"op"`
	Mode            string `json:"mode,omitempty"`
	MaxPoints       int    `json:"maxPoints,omitempty"`
	LoopbackEnabled bool   `json:"loopbackEnabled,omitempty"`
	AdvanceSec      int    `json:"advanceSec,omitempty"`
}

type livestreamReply struct {
	OK               bool   `json:"ok"`
	Error            string `json:"error,omitempty"`
	JSONMarshalOK    bool   `json:"jsonMarshalOk"`
	AllUTF8Valid     bool   `json:"allUtf8Valid"`
	ANSIStripped     bool   `json:"ansiStripped"`
	CRTailCollapsed  bool   `json:"crTailCollapsed"`
	PartialClean     bool   `json:"partialClean"`
	MatchedPointsOK  bool   `json:"matchedPointsOk"`
	MatchedPoints    int    `json:"matchedPoints"`
	OffsetResetOK    bool   `json:"offsetResetOk"`
	NoDuplicateSteps bool   `json:"noDuplicateSteps"`
	NoRepeatDup      bool   `json:"noRepeatDup"`
	Status           string `json:"status,omitempty"`
	TermListOK       bool   `json:"termListOk"`
	BlockedByPolicy  bool   `json:"blockedByPolicy"`
	HTTPPayloadOK    bool   `json:"httpPayloadOk"`
	PolicyDisabledOK bool   `json:"policyDisabledOk"`
	SSRFAllBlocked   bool   `json:"ssrfAllBlocked"`
	RedirectBlocked  bool   `json:"redirectBlocked"`
	OversizeBlocked  bool   `json:"oversizeBlocked"`
	WSLUNCAllBlocked bool   `json:"wslUncAllBlocked"`
	WSLStoppedSafe   bool   `json:"wslStoppedSafe"`
	LRUSurvived      bool   `json:"lruSurvived"`
	ToolAllowlistOK  bool   `json:"toolAllowlistOk"`
	EvictedCount     int    `json:"evictedCount"`
	IdleEvictOK      bool   `json:"idleEvictOk"`
}

type livestreamSnap struct {
	FileOps          int64 `json:"fileOps"`
	TermOps          int64 `json:"termOps"`
	HTTPOps          int64 `json:"httpOps"`
	SecOps           int64 `json:"secOps"`
	PruneOps         int64 `json:"pruneOps"`
	LoopbackEnabled  bool  `json:"loopbackEnabled"`
	DefaultMaxPoints int   `json:"defaultMaxPoints"`
	ClockOffsetSec   int64 `json:"clockOffsetSec"`
	WSLProbeCount    int64 `json:"wslProbeCount"`
}

func openLivestreamTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	clock := newFakeClock()
	logPath := filepath.Join(dir, "train.log")
	seedLine := "step=0 loss=2.0 note=seed_initial_file_content\n"
	if err := os.WriteFile(logPath, []byte(seedLine), 0o600); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	t := &livestreamTarget{
		dir:            dir,
		ownDir:         ownDir,
		bug:            req.Bug,
		clock:          clock,
		baseTime:       clock.Now(),
		logPath:        logPath,
		term:           newSynthTermReader(),
		fileStep:       1,
		expectedFrames: 1,
		lastFileBytes:  int64(len(seedLine)),
		loopbackOn:     true,
		maxPoints:      50,
	}

	exactPrefix := `big_metric{pad="`
	exactSuffix := `"} 42`
	exactPayload := exactPrefix + strings.Repeat("a", exact512KiBBytes-len(exactPrefix)-len(exactSuffix)) + exactSuffix
	oversizePayload := `{"pad":"` + strings.Repeat("x", exact512KiBBytes+64) + `"}`

	mux := http.NewServeMux()
	mux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"qps":142.5,"gpu":{"util":87},"ignored":1}`))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		tick := t.httpTick.Add(1)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = fmt.Fprintf(
			w,
			"http_requests_total %d\nrequest_latency_ms %.1f\nhttp_errors_total 7\nfoo.bar 99\n",
			4200+tick*10, 12.5+float64(tick),
		)
	})
	mux.HandleFunc("/exact512k", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(exactPayload))
	})
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/json", http.StatusFound)
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(oversizePayload))
	})
	t.srv = httptest.NewServer(mux)

	wslProbe := func(_ context.Context, _ string) bool {
		t.wslProbeCount.Add(1)
		return false
	}
	t.reg = livestream.NewRegistry(livestream.Options{
		Policy: livestream.Policy{
			DefaultMaxPoints:    50,
			IdleSlowdownSec:     30,
			LoopbackHTTPEnabled: true,
		},
		IsWSLDistroRunning: wslProbe,
		Now:                clock.Now,
	})
	t.disabledRg = livestream.NewRegistry(livestream.Options{
		Policy: livestream.Policy{LoopbackHTTPEnabled: false},
		Now:    clock.Now,
	})
	t.enabledRg = livestream.NewRegistry(livestream.Options{
		Policy: livestream.Policy{LoopbackHTTPEnabled: true, DefaultMaxPoints: 50},
		Now:    clock.Now,
	})

	if _, err := t.reg.Execute(ctx, "stream.parse", t.fileArgs(), nil); err != nil {
		_ = t.Close()
		return nil, err
	}
	return t, nil
}

func (t *livestreamTarget) fileArgs() map[string]any {
	return map[string]any{
		"source":     "file",
		"path":       t.logPath,
		"format":     "kv",
		"tail_lines": 20,
	}
}

func (t *livestreamTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a livestreamAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "append_file_metrics":
		return t.opAppendFileMetrics(ctx), nil
	case "truncate_file":
		return t.opTruncateFile(ctx), nil
	case "terminal_tick":
		return t.opTerminalTick(ctx, a.Mode), nil
	case "http_probe":
		return t.opHTTPProbe(ctx, a.Mode), nil
	case "adversarial_security":
		return t.opAdversarialSecurity(ctx), nil
	case "set_policy_and_prune":
		return t.opSetPolicyAndPrune(ctx, a), nil
	default:
		return nil, fmt.Errorf("unknown livestream op %q", a.Op)
	}
}

func (t *livestreamTarget) opAppendFileMetrics(ctx context.Context) livestreamReply {
	t.fileOps.Add(1)
	t.fileMu.Lock()
	defer t.fileMu.Unlock()

	var payload string
	var wantStep int
	var wantLoss float64
	checkCR := false
	if !t.pendingPartial {
		step := t.fileStep
		t.fileStep += 2
		fullLine := fmt.Sprintf(
			"\x1b[36mEpoch 1/3 10%%|█| step=%d loss=1e305\x1b[0m\r"+
				"\x1b[32m❌ 监控：“正常” 平均 20%%|██| step=%d loss=1e305 vram=18.4GB\x1b[0m\n",
			step, step,
		)
		halfLine := fmt.Sprintf("step=%d lo", step+1)
		payload = fullLine + halfLine
		t.expectedFrames += 2
		t.pendingPartial = true
		t.pendingStep = step + 1
		wantStep = step
		wantLoss = 1e305
		checkCR = true
	} else {
		payload = "ss=0.42\n"
		t.expectedFrames++
		t.pendingPartial = false
		wantStep = t.pendingStep
		wantLoss = 0.42
	}

	f, err := os.OpenFile(t.logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return livestreamReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
	}
	n, wErr := f.WriteString(payload)
	cErr := f.Close()
	if wErr != nil || cErr != nil {
		return livestreamReply{OK: false, Error: sanitizeTrialError(t.dir, fmt.Sprintf("write=%v close=%v", wErr, cErr))}
	}
	t.lastFileBytes += int64(n)

	res, err := t.reg.Execute(ctx, "stream.parse", t.fileArgs(), nil)
	if err != nil {
		return livestreamReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
	}
	m, ok := res.(map[string]any)
	if !ok {
		return livestreamReply{OK: false, Error: "stream.parse result is not a map"}
	}
	_, marshalErr := json.Marshal(m)
	utf8OK := allStringsValidUTF8(m)
	ansiOK, lastTail := checkTailClean(m["tail"])
	crOK := true
	if checkCR {
		crOK = strings.Contains(lastTail, "❌ 监控：“正常” 平均 20%|██|") && !strings.Contains(lastTail, "10%|█|")
	}

	latest, _ := m["latest"].(map[string]any)
	_, hasSS := latest["ss"]
	_, hasLO := latest["lo"]
	gotStep, _ := latest["step"].(float64)
	gotLoss, _ := latest["loss"].(float64)
	partialClean := !hasSS && !hasLO && gotStep == float64(wantStep) && gotLoss == wantLoss
	matchedPts := int(asFloat(m["matched_points"]))
	matchedOK := matchedPts == t.expectedFrames

	if t.bug == "planted_livestream_invariant" {
		partialClean = false
	}
	return livestreamReply{
		OK:              true,
		JSONMarshalOK:   marshalErr == nil,
		AllUTF8Valid:    utf8OK,
		ANSIStripped:    ansiOK,
		CRTailCollapsed: crOK,
		PartialClean:    partialClean,
		MatchedPointsOK: matchedOK,
		MatchedPoints:   matchedPts,
		Status:          fmt.Sprintf("%v", m["status"]),
	}
}

func (t *livestreamTarget) opTruncateFile(ctx context.Context) livestreamReply {
	t.fileOps.Add(1)
	t.fileMu.Lock()
	defer t.fileMu.Unlock()

	shortLine := "step=1 loss=0.5\n"
	if t.lastFileBytes <= int64(len(shortLine)) {
		if err := os.WriteFile(t.logPath, nil, 0o600); err != nil {
			return livestreamReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		if _, err := t.reg.Execute(ctx, "stream.parse", t.fileArgs(), nil); err != nil {
			return livestreamReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
	}
	if err := os.WriteFile(t.logPath, []byte(shortLine), 0o600); err != nil {
		return livestreamReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
	}
	t.pendingPartial = false
	t.expectedFrames = 1
	t.lastFileBytes = int64(len(shortLine))

	res, err := t.reg.Execute(ctx, "stream.parse", t.fileArgs(), nil)
	if err != nil {
		return livestreamReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
	}
	m, _ := res.(map[string]any)
	_, marshalErr := json.Marshal(m)
	latest, _ := m["latest"].(map[string]any)
	matchedPts := int(asFloat(m["matched_points"]))
	offsetResetOK := matchedPts == 1 && asFloat(latest["step"]) == 1 && asFloat(latest["loss"]) == 0.5
	return livestreamReply{
		OK:            true,
		JSONMarshalOK: marshalErr == nil,
		AllUTF8Valid:  allStringsValidUTF8(m),
		OffsetResetOK: offsetResetOK,
		MatchedPoints: matchedPts,
		Status:        fmt.Sprintf("%v", m["status"]),
	}
}

func (t *livestreamTarget) opTerminalTick(ctx context.Context, mode string) livestreamReply {
	t.termOps.Add(1)
	t.termMu.Lock()
	defer t.termMu.Unlock()
	t.clockMu.RLock()
	defer t.clockMu.RUnlock()

	args := map[string]any{
		"source":  "terminal",
		"pane_id": "active",
		"format":  "kv",
	}

	if mode == "finish" {
		if len(t.termLines) == 0 {
			t.termStep++
			t.termLines = append(t.termLines, fmt.Sprintf("step=%d loss=0.80", t.termStep))
		}
		text := strings.Join(t.termLines, "\n") + "\n"
		t.term.SetPane("pane-1", text, true)
		baseRes, err := t.reg.Execute(ctx, "stream.parse", args, t.term)
		if err != nil {
			return livestreamReply{OK: false, Error: err.Error()}
		}
		t.termSeen = true
		baseMap, _ := baseRes.(map[string]any)
		baseMatched := int(asFloat(baseMap["matched_points"]))

		pruneBefore := t.pruneCount.Load()
		t.term.SetPane("pane-1", text, false)
		res, err := t.reg.Execute(ctx, "stream.parse", args, t.term)
		if err != nil {
			return livestreamReply{OK: false, Error: err.Error()}
		}
		m, _ := res.(map[string]any)
		if fmt.Sprintf("%v", m["status"]) != "finished" && t.pruneCount.Load() != pruneBefore {
			res, err = t.reg.Execute(ctx, "stream.parse", args, t.term)
			if err != nil {
				return livestreamReply{OK: false, Error: err.Error()}
			}
			m, _ = res.(map[string]any)
			baseMatched = int(asFloat(m["matched_points"]))
		}
		_, marshalErr := json.Marshal(m)
		matchedPts := int(asFloat(m["matched_points"]))
		noRepeat := matchedPts == baseMatched || t.pruneCount.Load() != pruneBefore
		listRes, lErr := t.reg.Execute(ctx, "terminal.list", nil, t.term)
		termListOK := lErr == nil && verifyTermListRunning(listRes, "pane-1", false)
		return livestreamReply{
			OK:               true,
			JSONMarshalOK:    marshalErr == nil,
			AllUTF8Valid:     allStringsValidUTF8(m),
			NoDuplicateSteps: verifyStrictlyIncreasingSteps(m["series"]),
			NoRepeatDup:      noRepeat,
			Status:           fmt.Sprintf("%v", m["status"]),
			MatchedPoints:    matchedPts,
			TermListOK:       termListOK,
		}
	}

	s1 := t.termStep + 1
	s2 := t.termStep + 2
	t.termStep = s2
	t.termLines = append(t.termLines,
		fmt.Sprintf("step=%d loss=%.2f\r", s1, 1.0/float64(s1)),
		fmt.Sprintf("step=%d loss=%.2f", s2, 1.0/float64(s2)),
	)
	if len(t.termLines) > 5 {
		t.termLines = t.termLines[len(t.termLines)-5:]
	}
	textWithCR := strings.Join(t.termLines, "\n") + "\n"
	t.term.SetPane("pane-1", textWithCR, true)

	pruneBefore := t.pruneCount.Load()
	res1, err := t.reg.Execute(ctx, "stream.parse", args, t.term)
	if err != nil {
		return livestreamReply{OK: false, Error: err.Error()}
	}
	t.termSeen = true
	m1, _ := res1.(map[string]any)
	matched1 := int(asFloat(m1["matched_points"]))

	cleanedLines := make([]string, len(t.termLines))
	for i, ln := range t.termLines {
		cleanedLines[i] = strings.TrimRight(ln, "\r")
	}
	t.termLines = cleanedLines
	t.term.SetPane("pane-1", strings.Join(t.termLines, "\n")+"\n", true)

	res2, err := t.reg.Execute(ctx, "stream.parse", args, t.term)
	if err != nil {
		return livestreamReply{OK: false, Error: err.Error()}
	}
	m2, _ := res2.(map[string]any)
	_, marshalErr := json.Marshal(m2)
	matched2 := int(asFloat(m2["matched_points"]))
	noRepeat := matched2 == matched1 || t.pruneCount.Load() != pruneBefore
	return livestreamReply{
		OK:               true,
		JSONMarshalOK:    marshalErr == nil,
		AllUTF8Valid:     allStringsValidUTF8(m2),
		NoDuplicateSteps: verifyStrictlyIncreasingSteps(m2["series"]),
		NoRepeatDup:      noRepeat,
		Status:           fmt.Sprintf("%v", m1["status"]),
		MatchedPoints:    matched2,
		TermListOK:       true,
	}
}

func (t *livestreamTarget) opHTTPProbe(ctx context.Context, mode string) livestreamReply {
	t.httpOps.Add(1)
	switch mode {
	case "policy_disabled":
		_, err := t.disabledRg.Execute(ctx, "http.get_local", map[string]any{
			"url": t.srv.URL + "/json",
		}, nil)
		return livestreamReply{
			OK:               true,
			JSONMarshalOK:    true,
			AllUTF8Valid:     true,
			PolicyDisabledOK: errors.Is(err, livestream.ErrLoopbackHTTPDisabled),
		}

	case "ssrf_and_guards":
		ssrfURLs := []string{
			"http://169.254.169.254/latest/meta-data/",
			"http://192.168.1.1:8080/metrics",
			"http://127.0.0.1.nip.io/metrics",
			"http://[::ffff:169.254.169.254]/metrics",
			"http://[::1%25eth0]:8000/metrics",
			"file:///etc/passwd",
			"http://user:pass@127.0.0.1:8000/metrics",
		}
		allSSRFBlocked := true
		for _, u := range ssrfURLs {
			if _, err := t.enabledRg.Execute(ctx, "http.get_local", map[string]any{"url": u}, nil); err == nil {
				allSSRFBlocked = false
			}
		}
		_, redirErr := t.enabledRg.Execute(ctx, "http.get_local", map[string]any{"url": t.srv.URL + "/redir"}, nil)
		_, bigErr := t.enabledRg.Execute(ctx, "http.get_local", map[string]any{"url": t.srv.URL + "/big"}, nil)
		return livestreamReply{
			OK:              true,
			JSONMarshalOK:   true,
			AllUTF8Valid:    true,
			SSRFAllBlocked:  allSSRFBlocked,
			RedirectBlocked: errors.Is(redirErr, livestream.ErrRedirectBlocked),
			OversizeBlocked: bigErr != nil,
		}

	case "exact512k":
		res, err := t.reg.Execute(ctx, "http.get_local", map[string]any{
			"url":    t.srv.URL + "/exact512k",
			"format": "prometheus",
		}, nil)
		if errors.Is(err, livestream.ErrLoopbackHTTPDisabled) {
			return livestreamReply{OK: true, JSONMarshalOK: true, AllUTF8Valid: true, BlockedByPolicy: true}
		}
		if err != nil {
			return livestreamReply{OK: false, Error: err.Error()}
		}
		m, _ := res.(map[string]any)
		_, marshalErr := json.Marshal(m)
		metrics, _ := m["metrics"].(map[string]any)
		return livestreamReply{
			OK:            true,
			JSONMarshalOK: marshalErr == nil,
			AllUTF8Valid:  allStringsValidUTF8(m),
			HTTPPayloadOK: asFloat(metrics["big_metric"]) == 42,
		}

	case "prometheus":
		res, err := t.reg.Execute(ctx, "http.get_local", map[string]any{
			"url":     t.srv.URL + "/metrics",
			"format":  "prometheus",
			"metrics": []string{"http_requests_total", "request_latency_ms", "http_errors_total"},
		}, nil)
		if errors.Is(err, livestream.ErrLoopbackHTTPDisabled) {
			return livestreamReply{OK: true, JSONMarshalOK: true, AllUTF8Valid: true, BlockedByPolicy: true}
		}
		if err != nil {
			return livestreamReply{OK: false, Error: err.Error()}
		}
		m, _ := res.(map[string]any)
		_, marshalErr := json.Marshal(m)
		metrics, _ := m["metrics"].(map[string]any)
		_, leakedFoo := metrics["foo"]
		payloadOK := asFloat(metrics["http_errors_total"]) == 7 && asFloat(metrics["http_requests_total"]) >= 4210 && !leakedFoo
		return livestreamReply{
			OK:            true,
			JSONMarshalOK: marshalErr == nil,
			AllUTF8Valid:  allStringsValidUTF8(m),
			HTTPPayloadOK: payloadOK,
		}

	default:
		res, err := t.reg.Execute(ctx, "http.get_local", map[string]any{
			"url":     t.srv.URL + "/json",
			"format":  "json",
			"metrics": []any{"qps", "gpu.util"},
		}, nil)
		if errors.Is(err, livestream.ErrLoopbackHTTPDisabled) {
			return livestreamReply{OK: true, JSONMarshalOK: true, AllUTF8Valid: true, BlockedByPolicy: true}
		}
		if err != nil {
			return livestreamReply{OK: false, Error: err.Error()}
		}
		m, _ := res.(map[string]any)
		_, marshalErr := json.Marshal(m)
		metrics, _ := m["metrics"].(map[string]any)
		_, leakedIgnored := metrics["ignored"]
		payloadOK := asFloat(metrics["qps"]) == 142.5 && asFloat(metrics["gpu.util"]) == 87 && !leakedIgnored
		return livestreamReply{
			OK:            true,
			JSONMarshalOK: marshalErr == nil,
			AllUTF8Valid:  allStringsValidUTF8(m),
			HTTPPayloadOK: payloadOK,
		}
	}
}

func (t *livestreamTarget) opAdversarialSecurity(ctx context.Context) livestreamReply {
	t.secOps.Add(1)
	uncVariants := []string{
		`\\?\GLOBALROOT\Device\Mup\wsl.localhost\Ubuntu\a.log`,
		`\\?\GLOBALROOT\Device\P9Rdr\wsl.localhost\Ubuntu\a.log`,
		`\??\UNC\wsl.localhost\Ubuntu\a.log`,
		`\\wsl.localhost.\Ubuntu\a.log`,
		`\\wsl$\Ubuntu\home\u\a.log`,
		`  \\wsl$\Ubuntu\home\u\a.log`,
	}
	uncAllBlocked := true
	for _, p := range uncVariants {
		_, err := t.reg.Execute(ctx, "stream.parse", map[string]any{
			"source": "file",
			"path":   p,
		}, nil)
		if !errors.Is(err, livestream.ErrWSLUNCRejected) {
			uncAllBlocked = false
		}
	}
	if t.bug == "planted_livestream_invariant" {
		uncAllBlocked = false
	}

	beforeProbes := t.wslProbeCount.Load()
	_, wslErr := t.reg.Execute(ctx, "stream.parse", map[string]any{
		"source": "file",
		"distro": "Ubuntu",
		"path":   "/home/user/train.log",
		"format": "kv",
	}, nil)
	_, travErr := t.reg.Execute(ctx, "stream.parse", map[string]any{
		"source": "file",
		"distro": "Ubuntu",
		"path":   "/home/user/../../etc/passwd",
		"format": "kv",
	}, nil)
	_, badDistroErr := t.reg.Execute(ctx, "stream.parse", map[string]any{
		"source": "file",
		"distro": "-d",
		"path":   "/tmp/a.log",
		"format": "kv",
	}, nil)
	wslStoppedSafe := errors.Is(wslErr, livestream.ErrWSLDistroStopped) &&
		t.wslProbeCount.Load() > beforeProbes &&
		travErr != nil && badDistroErr != nil

	_, disallowErr := t.reg.Execute(ctx, "shell.exec", nil, nil)
	allowlistOK := errors.Is(disallowErr, livestream.ErrToolNotAllowed)

	for i := range 36 {
		_, _ = t.reg.Execute(ctx, "stream.parse", map[string]any{
			"source":  "terminal",
			"pane_id": fmt.Sprintf("missing-shared-%d", i),
			"format":  "kv",
		}, t.term)
		_, _ = t.reg.Execute(ctx, "stream.parse", map[string]any{
			"source": "file",
			"path":   filepath.Join(t.dir, fmt.Sprintf("missing-shared-%d.log", i)),
		}, nil)
	}

	lruClock := newFakeClock()
	lruReg := livestream.NewRegistry(livestream.Options{Now: lruClock.Now})
	defer lruReg.Close()
	lruTerm := newSynthTermReader()
	lruTerm.SetPane("healthy-p1", "step=1 loss=1.0\n", true)
	r1, err1 := lruReg.Execute(ctx, "stream.parse", map[string]any{
		"source":  "terminal",
		"pane_id": "healthy-p1",
		"format":  "kv",
	}, lruTerm)
	for i := range 36 {
		_, _ = lruReg.Execute(ctx, "stream.parse", map[string]any{
			"source":  "terminal",
			"pane_id": fmt.Sprintf("nope-%d", i),
			"format":  "kv",
		}, lruTerm)
		_, _ = lruReg.Execute(ctx, "stream.parse", map[string]any{
			"source": "file",
			"path":   filepath.Join(t.dir, fmt.Sprintf("nope-%d.log", i)),
		}, nil)
	}
	lruTerm.SetPane("healthy-p1", "step=2 loss=0.5\n", true)
	r2, err2 := lruReg.Execute(ctx, "stream.parse", map[string]any{
		"source":  "terminal",
		"pane_id": "healthy-p1",
		"format":  "kv",
	}, lruTerm)
	lruSurvived := err1 == nil && err2 == nil &&
		int(asFloat(r1.(map[string]any)["matched_points"])) == 1 &&
		int(asFloat(r2.(map[string]any)["matched_points"])) == 2

	return livestreamReply{
		OK:               true,
		JSONMarshalOK:    true,
		AllUTF8Valid:     true,
		WSLUNCAllBlocked: uncAllBlocked,
		WSLStoppedSafe:   wslStoppedSafe,
		LRUSurvived:      lruSurvived,
		ToolAllowlistOK:  allowlistOK,
	}
}

func (t *livestreamTarget) opSetPolicyAndPrune(ctx context.Context, a livestreamAction) livestreamReply {
	t.pruneOps.Add(1)
	maxPts := a.MaxPoints
	if maxPts <= 0 {
		maxPts = 50
	}
	t.policyMu.Lock()
	t.loopbackOn = a.LoopbackEnabled
	t.maxPoints = maxPts
	t.policyMu.Unlock()

	t.reg.SetPolicy(livestream.Policy{
		DefaultMaxPoints:    maxPts,
		IdleSlowdownSec:     30,
		LoopbackHTTPEnabled: a.LoopbackEnabled,
	})

	if a.AdvanceSec < 61 {
		isoClock := newFakeClock()
		isoReg := livestream.NewRegistry(livestream.Options{Now: isoClock.Now})
		defer isoReg.Close()
		isoTerm := newSynthTermReader()
		isoTerm.SetPane("iso-1", "step=1 loss=1.0\n", true)
		_, err := isoReg.Execute(ctx, "stream.parse", map[string]any{
			"source": "terminal", "pane_id": "iso-1", "format": "kv",
		}, isoTerm)
		ev59 := isoReg.PruneIdle(isoClock.Now().Add(59 * time.Second))
		ev61 := isoReg.PruneIdle(isoClock.Now().Add(61 * time.Second))
		return livestreamReply{
			OK:            true,
			JSONMarshalOK: true,
			AllUTF8Valid:  true,
			EvictedCount:  ev61,
			IdleEvictOK:   err == nil && ev59 == 0 && ev61 == 1,
		}
	}

	t.pruneMu.Lock()
	defer t.pruneMu.Unlock()
	t.sentinelSeq++
	paneID := fmt.Sprintf("idle-sentinel-%d", t.sentinelSeq)
	t.term.SetPane(paneID, "step=1 loss=1.0\n", true)
	_, err1 := t.reg.Execute(ctx, "stream.parse", map[string]any{
		"source": "terminal", "pane_id": paneID, "format": "kv",
	}, t.term)

	t.clockMu.Lock()
	targetNow := t.clock.Now().Add(time.Duration(a.AdvanceSec) * time.Second)
	evicted := t.reg.PruneIdle(targetNow)
	t.clock.Advance(time.Duration(a.AdvanceSec) * time.Second)
	if evicted > 0 {
		t.pruneCount.Add(1)
	}
	t.clockMu.Unlock()

	t.term.SetPane(paneID, "step=2 loss=0.5\n", true)
	r2, err2 := t.reg.Execute(ctx, "stream.parse", map[string]any{
		"source": "terminal", "pane_id": paneID, "format": "kv",
	}, t.term)
	evictedFresh := err1 == nil && err2 == nil && evicted >= 1 &&
		int(asFloat(r2.(map[string]any)["matched_points"])) == 1

	return livestreamReply{
		OK:            true,
		JSONMarshalOK: true,
		AllUTF8Valid:  true,
		EvictedCount:  evicted,
		IdleEvictOK:   evictedFresh,
	}
}

func (t *livestreamTarget) Observe(_ context.Context) (any, error) {
	t.policyMu.RLock()
	lb := t.loopbackOn
	mp := t.maxPoints
	t.policyMu.RUnlock()
	return livestreamSnap{
		FileOps:          t.fileOps.Load(),
		TermOps:          t.termOps.Load(),
		HTTPOps:          t.httpOps.Load(),
		SecOps:           t.secOps.Load(),
		PruneOps:         t.pruneOps.Load(),
		LoopbackEnabled:  lb,
		DefaultMaxPoints: mp,
		ClockOffsetSec:   int64(t.clock.Now().Sub(t.baseTime).Seconds()),
		WSLProbeCount:    t.wslProbeCount.Load(),
	}, nil
}

func (t *livestreamTarget) Close() error {
	if t.reg != nil {
		t.reg.Close()
	}
	if t.disabledRg != nil {
		t.disabledRg.Close()
	}
	if t.enabledRg != nil {
		t.enabledRg.Close()
	}
	if t.srv != nil {
		t.srv.Close()
	}
	if t.ownDir && t.dir != "" {
		return os.RemoveAll(t.dir)
	}
	return nil
}

func allStringsValidUTF8(v any) bool {
	switch x := v.(type) {
	case string:
		return utf8.ValidString(x)
	case []any:
		for _, item := range x {
			if !allStringsValidUTF8(item) {
				return false
			}
		}
	case map[string]any:
		for k, val := range x {
			if !utf8.ValidString(k) || !allStringsValidUTF8(val) {
				return false
			}
		}
	}
	return true
}

func checkTailClean(raw any) (ansiOK bool, last string) {
	items, ok := raw.([]any)
	if !ok {
		return true, ""
	}
	ansiOK = true
	for _, it := range items {
		s, ok := it.(string)
		if !ok {
			continue
		}
		if strings.ContainsRune(s, 0x1b) {
			ansiOK = false
		}
		last = s
	}
	return ansiOK, last
}

func verifyStrictlyIncreasingSteps(raw any) bool {
	rows, ok := raw.([]any)
	if !ok {
		return true
	}
	hasPrev := false
	prev := 0.0
	for _, item := range rows {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		stepVal, exists := row["step"]
		if !exists {
			continue
		}
		cur := asFloat(stepVal)
		if hasPrev && cur <= prev {
			return false
		}
		prev = cur
		hasPrev = true
	}
	return true
}

func verifyTermListRunning(res any, paneID string, wantRunning bool) bool {
	m, ok := res.(map[string]any)
	if !ok {
		return false
	}
	panes, ok := m["panes"].([]any)
	if !ok {
		return false
	}
	for _, item := range panes {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if pm["pane_id"] == paneID {
			r, _ := pm["running"].(bool)
			return r == wantRunning
		}
	}
	return false
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return 0
	}
}

type surfacesTarget struct {
	dir        string
	ownDir     bool
	dataDir    string
	botHomeDir string
	bug        string

	seq          atomic.Int64
	overrideMu   sync.Mutex
	fcCanvasMu   sync.Mutex
	histCanvasMu sync.Mutex
	alphaLinkMu  sync.Mutex
	fcBoardMu    sync.Mutex
	raceProofMu  sync.Mutex
	patchToggle  atomic.Int64
	warehouseOps atomic.Int64
	canvasOps    atomic.Int64
	boardOps     atomic.Int64
}

type surfacesAction struct {
	Op         string `json:"op"`
	Mode       string `json:"mode,omitempty"`
	TemplateID string `json:"templateId,omitempty"`
	Query      string `json:"query,omitempty"`
	Tag        string `json:"tag,omitempty"`
	CanvasID   string `json:"canvasId,omitempty"`
	BoardID    string `json:"boardId,omitempty"`
	Field      string `json:"field,omitempty"`
	Order      int    `json:"order,omitempty"`
	Collapsed  bool   `json:"collapsed,omitempty"`
}

type surfacesReply struct {
	OK                   bool   `json:"ok"`
	Error                string `json:"error,omitempty"`
	NoSourceLeak         bool   `json:"noSourceLeak"`
	HasAllBuiltins       bool   `json:"hasAllBuiltins"`
	TemplateCount        int    `json:"templateCount"`
	HasRoot              bool   `json:"hasRoot"`
	NamesHaveRoot        bool   `json:"namesHaveRoot"`
	MissingNotFound      bool   `json:"missingNotFound"`
	OverrideRestored     bool   `json:"overrideRestored"`
	InvalidAllRejected   bool   `json:"invalidAllRejected"`
	PatchApplied         bool   `json:"patchApplied"`
	StmtDeletedOK        bool   `json:"stmtDeletedOk"`
	FailClosedUnmutated  bool   `json:"failClosedUnmutated"`
	HistoryBounded       bool   `json:"historyBounded"`
	UndoRestored         bool   `json:"undoRestored"`
	MaliciousIDsRejected bool   `json:"maliciousIdsRejected"`
	BoardLinkValid       bool   `json:"boardLinkValid"`
	BoardPreserveOK      bool   `json:"boardPreserveOk"`
	OCCDisjointMergeOK   bool   `json:"occDisjointMergeOk"`
	OCCConflictRejectOK  bool   `json:"occConflictRejectOk"`
	ConflictExpected     bool   `json:"conflictExpected"`
	MetaAndSortOK        bool   `json:"metaAndSortOk"`
	UnpinClearedOK       bool   `json:"unpinClearedOk"`
}

type surfacesSnap struct {
	WarehouseOps        int64 `json:"warehouseOps"`
	CanvasOps           int64 `json:"canvasOps"`
	BoardOps            int64 `json:"boardOps"`
	LeftoverTmpFiles    int   `json:"leftoverTmpFiles"`
	ParseErrors         int   `json:"parseErrors"`
	WarehouseNoLeak     bool  `json:"warehouseNoLeak"`
	BuiltinCount        int   `json:"builtinCount"`
	CanvasCount         int   `json:"canvasCount"`
	BoardCount          int   `json:"boardCount"`
	AllCanvasesValid    bool  `json:"allCanvasesValid"`
	AllBoardsValid      bool  `json:"allBoardsValid"`
	BoardsSortedByOrder bool  `json:"boardsSortedByOrder"`
}

var requiredBuiltinIDs = []string{
	"live-train-monitor",
	"live-log-watch",
	"service-metrics",
	"architecture-explorer",
	"release-gate",
}

func openSurfacesTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	dataDir := filepath.Join(dir, "data")
	botHomeDir := filepath.Join(dir, "bot-home")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	if err := os.MkdirAll(botHomeDir, 0o700); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	t := &surfacesTarget{
		dir:        dir,
		ownDir:     ownDir,
		dataDir:    dataDir,
		botHomeDir: botHomeDir,
		bug:        req.Bug,
	}
	if _, err := home.PinBoard(dataDir, home.BoardRecord{
		ID:           "board-race",
		Title:        "Race Board",
		Subtitle:     "race-sub",
		OpenUISource: "hdr = Text(\"init\")\nroot = Card(\"Race\", [hdr])",
		State:        map[string]any{"seed": 1},
		Order:        3,
	}); err != nil {
		_ = t.Close()
		return nil, err
	}
	return t, nil
}

func (t *surfacesTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a surfacesAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "warehouse_list_and_get":
		return t.opWarehouseListAndGet(a), nil
	case "warehouse_save_delete":
		return t.opWarehouseSaveDelete(a), nil
	case "canvas_create_patch_undo":
		return t.opCanvasCreatePatchUndo(a), nil
	case "board_pin_patch_edit_unpin":
		return t.opBoardPinPatchEditUnpin(a), nil
	default:
		return nil, fmt.Errorf("unknown surfaces op %q", a.Op)
	}
}

func (t *surfacesTarget) opWarehouseListAndGet(a surfacesAction) surfacesReply {
	t.warehouseOps.Add(1)
	summaries, err := home.ListWarehouse(t.dataDir, t.botHomeDir, a.Query, a.Tag)
	if err != nil {
		return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
	}
	rawJSON, mErr := json.Marshal(summaries)
	if mErr != nil {
		return surfacesReply{OK: false, Error: mErr.Error()}
	}
	noLeak := !strings.Contains(string(rawJSON), "openui_source")
	if t.bug == "planted_surfaces_invariant" {
		noLeak = false
	}

	hasAllBuiltins := true
	if strings.TrimSpace(a.Query) == "" && strings.TrimSpace(a.Tag) == "" {
		seen := make(map[string]bool, len(summaries))
		for _, s := range summaries {
			seen[s.ID] = true
		}
		for _, id := range requiredBuiltinIDs {
			if !seen[id] {
				hasAllBuiltins = false
			}
		}
		if len(summaries) < 5 {
			hasAllBuiltins = false
		}
	}

	targetID := a.TemplateID
	if targetID == "" {
		targetID = "live-train-monitor"
	}
	tpl, names, gErr := home.GetWarehouseTemplate(t.dataDir, t.botHomeDir, targetID)
	if gErr != nil {
		return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, gErr.Error())}
	}
	_, _, missErr := home.GetWarehouseTemplate(t.dataDir, t.botHomeDir, "nonexistent-tpl-xyz")

	return surfacesReply{
		OK:              true,
		NoSourceLeak:    noLeak,
		HasAllBuiltins:  hasAllBuiltins,
		TemplateCount:   len(summaries),
		HasRoot:         openuilang.HasRoot(tpl.OpenUISource),
		NamesHaveRoot:   len(names) > 0 && slices.Contains(names, "root"),
		MissingNotFound: errors.Is(missErr, home.ErrWarehouseTemplateNotFound),
	}
}

func (t *surfacesTarget) opWarehouseSaveDelete(a surfacesAction) surfacesReply {
	t.warehouseOps.Add(1)
	switch a.Mode {
	case "save_custom":
		id := a.TemplateID
		if id == "" {
			id = "custom-bench-a"
		}
		n := t.seq.Add(1)
		saved, err := home.SaveWarehouseTemplate(t.dataDir, home.WarehouseTemplate{
			ID:           id,
			Name:         fmt.Sprintf("Custom %d", n),
			Description:  "Custom tear template",
			Tags:         []string{"bench", "live", "bench"},
			OpenUISource: fmt.Sprintf(`root = Card("Bench %d", [Text("ok")])`, n),
		})
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		return surfacesReply{
			OK:      true,
			HasRoot: saved.Scope == "global" && openuilang.HasRoot(saved.OpenUISource) && len(saved.Tags) == 2,
		}

	case "delete_custom":
		id := a.TemplateID
		if id == "" {
			id = "custom-bench-a"
		}
		if _, err := home.DeleteWarehouseTemplate(t.dataDir, id); err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		return surfacesReply{OK: true}

	case "reject_invalid":
		badCases := []home.WarehouseTemplate{
			{ID: "Bad_Slug!", Name: "Bad", OpenUISource: `root = Text("x")`},
			{ID: "CON", Name: "Reserved", OpenUISource: `root = Text("x")`},
			{ID: "../escape", Name: "Traversal", OpenUISource: `root = Text("x")`},
			{ID: "no-root-tpl", Name: "No Root", OpenUISource: `body = Text("no root")`},
			{ID: "empty-name", Name: "", OpenUISource: `root = Text("x")`},
		}
		allRejected := true
		for _, tc := range badCases {
			if _, err := home.SaveWarehouseTemplate(t.dataDir, tc); !errors.Is(err, home.ErrInvalidWarehouseTemplate) {
				allRejected = false
			}
		}
		return surfacesReply{OK: true, InvalidAllRejected: allRejected}

	default:
		t.overrideMu.Lock()
		defer t.overrideMu.Unlock()
		saved, err := home.SaveWarehouseTemplate(t.dataDir, home.WarehouseTemplate{
			ID:           "live-train-monitor",
			Name:         "Global Train Override",
			Description:  "Temporary override",
			Tags:         []string{"live"},
			OpenUISource: `hdr = Text("override")` + "\n" + `root = Card("Override", [hdr])`,
		})
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		gotGlobal, names, gErr := home.GetWarehouseTemplate(t.dataDir, t.botHomeDir, "live-train-monitor")
		deleted, dErr := home.DeleteWarehouseTemplate(t.dataDir, "live-train-monitor")
		gotFallback, _, fErr := home.GetWarehouseTemplate(t.dataDir, "", "live-train-monitor")
		restored := gErr == nil && dErr == nil && fErr == nil &&
			saved.Scope == "global" &&
			gotGlobal.Scope == "global" &&
			slices.Contains(names, "root") &&
			deleted &&
			gotFallback.Scope == "builtin" &&
			openuilang.HasRoot(gotFallback.OpenUISource)
		return surfacesReply{OK: true, OverrideRestored: restored}
	}
}

func (t *surfacesTarget) opCanvasCreatePatchUndo(a surfacesAction) surfacesReply {
	t.canvasOps.Add(1)
	canvasID := a.CanvasID
	if canvasID == "" {
		canvasID = "canvas-alpha"
	}

	switch a.Mode {
	case "create_from_warehouse":
		tplID := a.TemplateID
		if tplID == "" {
			tplID = "live-train-monitor"
		}
		tpl, _, err := home.GetWarehouseTemplate(t.dataDir, t.botHomeDir, tplID)
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		patch := `logs = Text("patched-on-create")`
		if tplID == "release-gate" {
			patch = `$env = "prod"`
		}
		rec, err := home.CreateCanvas(t.botHomeDir, home.CanvasRecord{
			ID:           canvasID,
			BotID:        "bot-1",
			SessionID:    "sess-1",
			Title:        "Live " + canvasID,
			Subtitle:     "keep-sub",
			TemplateID:   tplID,
			OpenUISource: tpl.OpenUISource,
			State:        map[string]any{"tab": "overview"},
		}, patch)
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		return surfacesReply{
			OK:             true,
			HasRoot:        openuilang.HasRoot(rec.OpenUISource),
			HistoryBounded: len(rec.History) <= home.MaxCanvasHistory,
			PatchApplied:   rec.Revision >= 1,
		}

	case "patch_valid_and_delete":
		cur, _, err := home.GetCanvas(t.botHomeDir, canvasID)
		if errors.Is(err, home.ErrCanvasNotFound) {
			base := "hdr = Text(\"v0\")\nextra = Text(\"removable\")\nroot = Card(\"C\", [hdr, extra])"
			cur, err = home.CreateCanvas(t.botHomeDir, home.CanvasRecord{
				ID:           canvasID,
				Title:        "Canvas " + canvasID,
				OpenUISource: base,
			}, "")
			if err != nil {
				return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
			}
		} else if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}

		n := t.patchToggle.Add(1)
		var patch string
		checkDeleted := false
		if n%2 == 1 {
			patch = fmt.Sprintf("hdr = Text(\"v%d\")\nextra = Text(\"e%d\")\nroot = Card(\"C\", [hdr, extra])", n, n)
		} else {
			patch = fmt.Sprintf("extra = null\nhdr = Text(\"v%d\")\nroot = Card(\"C\", [hdr])", n)
			checkDeleted = true
		}
		updated, err := home.PatchCanvas(t.botHomeDir, canvasID, patch, "", cur.Revision)
		if errors.Is(err, home.ErrCanvasRevisionConflict) || errors.Is(err, home.ErrCanvasNotFound) {
			return surfacesReply{
				OK:               true,
				ConflictExpected: true,
				HasRoot:          true,
				HistoryBounded:   true,
				StmtDeletedOK:    true,
			}
		}
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		names := openuilang.StatementNames(updated.OpenUISource)
		deletedOK := !checkDeleted || !slices.Contains(names, "extra")
		return surfacesReply{
			OK:             true,
			HasRoot:        openuilang.HasRoot(updated.OpenUISource),
			PatchApplied:   updated.Revision == cur.Revision+1,
			StmtDeletedOK:  deletedOK,
			HistoryBounded: len(updated.History) <= home.MaxCanvasHistory,
		}

	case "patch_fail_closed":
		t.fcCanvasMu.Lock()
		defer t.fcCanvasMu.Unlock()
		cur, _, err := home.GetCanvas(t.botHomeDir, "canvas-fc")
		if errors.Is(err, home.ErrCanvasNotFound) {
			cur, err = home.CreateCanvas(t.botHomeDir, home.CanvasRecord{
				ID:           "canvas-fc",
				Title:        "Fail Closed",
				OpenUISource: "hdr = Text(\"base\")\nroot = Card(\"FC\", [hdr])",
			}, "")
		}
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		_, errEmpty := home.PatchCanvas(t.botHomeDir, "canvas-fc", "   ", "", cur.Revision)
		_, errDelRoot := home.PatchCanvas(t.botHomeDir, "canvas-fc", "root = null", "", cur.Revision)
		_, errBadSyntax := home.PatchCanvas(t.botHomeDir, "canvas-fc", "root = Text(", "", cur.Revision)
		_, errStale := home.PatchCanvas(t.botHomeDir, "canvas-fc", `hdr = Text("stale")`, "", cur.Revision+99)
		_, errNeg := home.PatchCanvas(t.botHomeDir, "canvas-fc", `hdr = Text("neg")`, "", -1)
		_, _, directEmpty := openuilang.MergePatchChecked(cur.OpenUISource, "  ")
		_, _, directNoRoot := openuilang.MergePatchChecked(cur.OpenUISource, "root = null")
		_, _, directBad := openuilang.MergePatchChecked(cur.OpenUISource, "root = Text(")

		after, _, aErr := home.GetCanvas(t.botHomeDir, "canvas-fc")
		unmutated := aErr == nil &&
			errors.Is(errEmpty, home.ErrInvalidCanvasPatch) &&
			errors.Is(errDelRoot, home.ErrInvalidCanvasPatch) &&
			errors.Is(errBadSyntax, home.ErrInvalidCanvasPatch) &&
			errors.Is(errStale, home.ErrCanvasRevisionConflict) &&
			errors.Is(errNeg, home.ErrCanvasRevisionConflict) &&
			errors.Is(directEmpty, openuilang.ErrEmptyPatch) &&
			errors.Is(directNoRoot, openuilang.ErrMissingRoot) &&
			errors.Is(directBad, openuilang.ErrInvalidPatch) &&
			after.Revision == cur.Revision &&
			after.OpenUISource == cur.OpenUISource &&
			len(after.History) == len(cur.History)
		return surfacesReply{OK: true, FailClosedUnmutated: unmutated}

	case "history_cap_and_undo":
		t.histCanvasMu.Lock()
		defer t.histCanvasMu.Unlock()
		cur, _, err := home.GetCanvas(t.botHomeDir, "canvas-hist")
		if errors.Is(err, home.ErrCanvasNotFound) {
			cur, err = home.CreateCanvas(t.botHomeDir, home.CanvasRecord{
				ID:           "canvas-hist",
				Title:        "History Canvas",
				OpenUISource: "body = Text(\"seed\")\nroot = Card(\"Hist\", [body])",
			}, "")
			if err != nil {
				return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
			}
			if _, uErr := home.UndoCanvas(t.botHomeDir, "canvas-hist"); !errors.Is(uErr, home.ErrCanvasNoUndo) {
				return surfacesReply{OK: true, UndoRestored: false, HistoryBounded: true}
			}
		} else if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}

		stepsNeeded := home.MaxCanvasHistory - len(cur.History) + 2
		if stepsNeeded < 2 {
			stepsNeeded = 2
		}
		bounded := true
		prevSrc := cur.OpenUISource
		for range stepsNeeded {
			prevSrc = cur.OpenUISource
			n := t.seq.Add(1)
			cur, err = home.PatchCanvas(
				t.botHomeDir, "canvas-hist",
				fmt.Sprintf(`body = Text("h-%d")`, n), "", cur.Revision,
			)
			if err != nil {
				return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
			}
			if len(cur.History) > home.MaxCanvasHistory {
				bounded = false
			}
		}
		if len(cur.History) != home.MaxCanvasHistory {
			bounded = false
		}
		undone, err := home.UndoCanvas(t.botHomeDir, "canvas-hist")
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		restored := undone.Revision == cur.Revision+1 &&
			len(undone.History) == home.MaxCanvasHistory-1 &&
			undone.OpenUISource == prevSrc
		return surfacesReply{
			OK:             true,
			HistoryBounded: bounded,
			UndoRestored:   restored,
		}

	case "delete_canvas":
		if _, err := home.DeleteCanvas(t.botHomeDir, "canvas-beta"); err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		return surfacesReply{OK: true}

	default:
		badIDs := []string{
			"../evil",
			"a/b",
			`a\b`,
			"CON",
			"nul",
			"bad id",
			"evil\nrev=999",
			"Bad_Upper",
			strings.Repeat("a", 129),
		}
		allRejected := true
		for _, bad := range badIDs {
			if _, err := home.CreateCanvas(t.botHomeDir, home.CanvasRecord{
				ID: bad, Title: "Bad", OpenUISource: `root = Text("x")`,
			}, ""); !errors.Is(err, home.ErrInvalidSlug) {
				allRejected = false
			}
			if _, err := home.PinBoard(t.dataDir, home.BoardRecord{
				ID: bad, Title: "Bad", OpenUISource: `root = Text("x")`,
			}); !errors.Is(err, home.ErrInvalidSlug) {
				allRejected = false
			}
		}
		return surfacesReply{OK: true, MaliciousIDsRejected: allRejected}
	}
}

func (t *surfacesTarget) opBoardPinPatchEditUnpin(a surfacesAction) surfacesReply {
	t.boardOps.Add(1)
	switch a.Mode {
	case "pin_update_preserve":
		t.alphaLinkMu.Lock()
		defer t.alphaLinkMu.Unlock()
		c, _, err := home.GetCanvas(t.botHomeDir, "canvas-alpha")
		if errors.Is(err, home.ErrCanvasNotFound) {
			c, err = home.CreateCanvas(t.botHomeDir, home.CanvasRecord{
				ID:           "canvas-alpha",
				Title:        "Alpha Canvas",
				Subtitle:     "keep-canvas-sub",
				OpenUISource: "hdr = Text(\"alpha\")\nroot = Card(\"Alpha\", [hdr])",
			}, "")
		}
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		b1, err := home.PinBoard(t.dataDir, home.BoardRecord{
			ID:             "board-alpha",
			Title:          c.Title,
			Subtitle:       "keep-board-sub",
			BotID:          "bot-1",
			SourceCanvasID: c.ID,
			TemplateID:     c.TemplateID,
			OpenUISource:   c.OpenUISource,
			State:          map[string]any{"filter": "errors"},
			Order:          5,
			Collapsed:      true,
		})
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		if err := home.SetCanvasBoardID(t.botHomeDir, c.ID, b1.ID); err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		cAfter, _, cErr := home.GetCanvas(t.botHomeDir, c.ID)
		linkValid := cErr == nil && cAfter.BoardID == b1.ID
		if t.bug == "planted_surfaces_invariant" {
			linkValid = false
		}

		n := t.seq.Add(1)
		b2, err := home.PinBoard(t.dataDir, home.BoardRecord{
			ID:           b1.ID,
			OpenUISource: fmt.Sprintf("hdr = Text(\"repin-%d\")\nroot = Card(\"Alpha\", [hdr])", n),
		})
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		preserveOK := b2.Revision == b1.Revision+1 &&
			b2.Subtitle == "keep-board-sub" &&
			b2.Order == 5 &&
			b2.Collapsed &&
			b2.SourceCanvasID == c.ID &&
			b2.State["filter"] == "errors"
		return surfacesReply{
			OK:              true,
			BoardLinkValid:  linkValid,
			BoardPreserveOK: preserveOK,
		}

	case "unpin_and_clear":
		t.alphaLinkMu.Lock()
		defer t.alphaLinkMu.Unlock()
		c, _, err := home.GetCanvas(t.botHomeDir, "canvas-alpha")
		if errors.Is(err, home.ErrCanvasNotFound) {
			c, err = home.CreateCanvas(t.botHomeDir, home.CanvasRecord{
				ID:           "canvas-alpha",
				Title:        "Alpha Canvas",
				OpenUISource: "hdr = Text(\"alpha\")\nroot = Card(\"Alpha\", [hdr])",
			}, "")
		}
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		if _, err := home.PinBoard(t.dataDir, home.BoardRecord{
			ID:             "board-alpha",
			Title:          c.Title,
			SourceCanvasID: c.ID,
			OpenUISource:   c.OpenUISource,
			Order:          5,
		}); err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		if err := home.SetCanvasBoardID(t.botHomeDir, c.ID, "board-alpha"); err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		removed, uErr := home.UnpinBoard(t.dataDir, "board-alpha")
		clrErr := home.SetCanvasBoardID(t.botHomeDir, c.ID, "")
		cAfter, _, cErr := home.GetCanvas(t.botHomeDir, c.ID)
		_, _, gErr := home.GetBoard(t.dataDir, "board-alpha")
		clearedOK := uErr == nil && removed && clrErr == nil && cErr == nil &&
			cAfter.BoardID == "" && errors.Is(gErr, home.ErrBoardNotFound)
		if t.bug == "planted_surfaces_invariant" {
			clearedOK = false
		}
		return surfacesReply{OK: true, UnpinClearedOK: clearedOK}

	case "edit_field":
		field := a.Field
		if field == "" {
			field = "f1"
		}
		cur, _, err := home.GetBoard(t.dataDir, "board-race")
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		val := float64(t.seq.Add(1))
		updated, err := home.ApplyBoardEdit(t.dataDir, "board-race", field, val, cur.Revision)
		if errors.Is(err, home.ErrBoardRevisionConflict) {
			return surfacesReply{OK: true, ConflictExpected: true, OCCDisjointMergeOK: true}
		}
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		return surfacesReply{
			OK:                 true,
			OCCDisjointMergeOK: updated.State[field] == val && updated.Revision > cur.Revision,
		}

	case "occ_proof":
		t.raceProofMu.Lock()
		defer t.raceProofMu.Unlock()
		b, _, err := home.GetBoard(t.dataDir, "board-occ")
		if errors.Is(err, home.ErrBoardNotFound) {
			b, err = home.PinBoard(t.dataDir, home.BoardRecord{
				ID:           "board-occ",
				Title:        "OCC Proof",
				OpenUISource: `root = Card("OCC", [Text("ok")])`,
				State:        map[string]any{"shared": 0},
				Order:        2,
			})
		}
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		baseRev := b.Revision
		v1 := float64(t.seq.Add(1))
		v2 := float64(t.seq.Add(1))

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		var errA, errB error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startCh
			_, errA = home.ApplyBoardEdit(t.dataDir, "board-occ", "disjoint_a", v1, baseRev)
		}()
		go func() {
			defer wg.Done()
			<-startCh
			_, errB = home.ApplyBoardEdit(t.dataDir, "board-occ", "disjoint_b", v2, baseRev)
		}()
		close(startCh)
		wg.Wait()

		afterDisjoint, _, gErr := home.GetBoard(t.dataDir, "board-occ")
		disjointOK := errA == nil && errB == nil && gErr == nil &&
			afterDisjoint.Revision == baseRev+2 &&
			afterDisjoint.State["disjoint_a"] == v1 &&
			afterDisjoint.State["disjoint_b"] == v2

		conflictRev := afterDisjoint.Revision
		s1 := float64(t.seq.Add(1))
		s2 := float64(t.seq.Add(1))
		startCh2 := make(chan struct{})
		var errC1, errC2 error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startCh2
			_, errC1 = home.ApplyBoardEdit(t.dataDir, "board-occ", "shared", s1, conflictRev)
		}()
		go func() {
			defer wg.Done()
			<-startCh2
			_, errC2 = home.ApplyBoardEdit(t.dataDir, "board-occ", "shared", s2, conflictRev)
		}()
		close(startCh2)
		wg.Wait()

		wins := 0
		conflicts := 0
		for _, e := range []error{errC1, errC2} {
			if e == nil {
				wins++
			} else if errors.Is(e, home.ErrBoardRevisionConflict) {
				conflicts++
			}
		}
		return surfacesReply{
			OK:                  true,
			OCCDisjointMergeOK:  disjointOK,
			OCCConflictRejectOK: wins == 1 && conflicts == 1,
		}

	case "patch_fail_closed":
		t.fcBoardMu.Lock()
		defer t.fcBoardMu.Unlock()
		cur, _, err := home.GetBoard(t.dataDir, "board-fc")
		if errors.Is(err, home.ErrBoardNotFound) {
			cur, err = home.PinBoard(t.dataDir, home.BoardRecord{
				ID:           "board-fc",
				Title:        "Board FC",
				OpenUISource: "hdr = Text(\"b0\")\nroot = Card(\"BFC\", [hdr])",
				Order:        4,
			})
		}
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		_, errEmpty := home.PatchBoard(t.dataDir, "board-fc", "   ", "", cur.Revision)
		_, errNoRoot := home.PatchBoard(t.dataDir, "board-fc", "root = null", "", cur.Revision)
		_, errBad := home.PatchBoard(t.dataDir, "board-fc", "root = Text(", "", cur.Revision)
		_, errStale := home.PatchBoard(t.dataDir, "board-fc", `hdr = Text("s")`, "", cur.Revision+50)
		_, errNeg := home.PatchBoard(t.dataDir, "board-fc", `hdr = Text("n")`, "", -1)
		mid, _, mErr := home.GetBoard(t.dataDir, "board-fc")
		unmutated := mErr == nil &&
			errors.Is(errEmpty, home.ErrInvalidCanvasPatch) &&
			errors.Is(errNoRoot, home.ErrInvalidCanvasPatch) &&
			errors.Is(errBad, home.ErrInvalidCanvasPatch) &&
			errors.Is(errStale, home.ErrBoardRevisionConflict) &&
			errors.Is(errNeg, home.ErrBoardRevisionConflict) &&
			mid.Revision == cur.Revision &&
			mid.OpenUISource == cur.OpenUISource

		n := t.seq.Add(1)
		patched, pErr := home.PatchBoard(t.dataDir, "board-fc", fmt.Sprintf(`hdr = Text("b%d")`, n), "", mid.Revision)
		return surfacesReply{
			OK:                  true,
			FailClosedUnmutated: unmutated,
			PatchApplied:        pErr == nil && patched.Revision == mid.Revision+1 && openuilang.HasRoot(patched.OpenUISource),
		}

	default:
		cur, _, err := home.GetBoard(t.dataDir, "board-race")
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		newTitle := fmt.Sprintf("Race Board %d", t.seq.Add(1))
		col := a.Collapsed
		ord := a.Order
		meta, err := home.UpdateBoardMeta(t.dataDir, "board-race", &newTitle, &col, &ord)
		if err != nil {
			return surfacesReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}
		}
		metaField := fmt.Sprintf("post_meta_%d", t.seq.Add(1))
		afterEdit, eErr := home.ApplyBoardEdit(t.dataDir, "board-race", metaField, "ok", cur.Revision)
		boards, lErr := home.LoadBoards(t.dataDir)
		sortedOK := lErr == nil && isBoardsSortedByOrder(boards)
		metaOK := meta.Title == newTitle && meta.Collapsed == col && meta.Order == ord &&
			eErr == nil && afterEdit.State[metaField] == "ok" && sortedOK
		return surfacesReply{OK: true, MetaAndSortOK: metaOK}
	}
}

func (t *surfacesTarget) Observe(_ context.Context) (any, error) {
	tmpCount := countTmpFiles(t.dataDir) + countTmpFiles(t.botHomeDir)
	parseErrs := 0

	summaries, wErr := home.ListWarehouse(t.dataDir, t.botHomeDir, "", "")
	if wErr != nil {
		parseErrs++
	}
	noLeak := true
	if raw, err := json.Marshal(summaries); err != nil || strings.Contains(string(raw), "openui_source") {
		noLeak = false
	}

	canvases, cErr := home.LoadCanvases(t.botHomeDir)
	if cErr != nil {
		parseErrs++
	}
	allCanvasesValid := true
	for _, c := range canvases {
		if !openuilang.HasRoot(c.OpenUISource) || c.Revision < 1 || len(c.History) > home.MaxCanvasHistory {
			allCanvasesValid = false
		}
	}

	boards, bErr := home.LoadBoards(t.dataDir)
	if bErr != nil {
		parseErrs++
	}
	allBoardsValid := true
	for _, b := range boards {
		if !openuilang.HasRoot(b.OpenUISource) || b.Revision < 1 {
			allBoardsValid = false
		}
	}

	return surfacesSnap{
		WarehouseOps:        t.warehouseOps.Load(),
		CanvasOps:           t.canvasOps.Load(),
		BoardOps:            t.boardOps.Load(),
		LeftoverTmpFiles:    tmpCount,
		ParseErrors:         parseErrs,
		WarehouseNoLeak:     noLeak,
		BuiltinCount:        len(summaries),
		CanvasCount:         len(canvases),
		BoardCount:          len(boards),
		AllCanvasesValid:    allCanvasesValid,
		AllBoardsValid:      allBoardsValid,
		BoardsSortedByOrder: isBoardsSortedByOrder(boards),
	}, nil
}

func (t *surfacesTarget) Close() error {
	if t.ownDir && t.dir != "" {
		return os.RemoveAll(t.dir)
	}
	return nil
}

func countTmpFiles(root string) int {
	count := 0
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.Contains(name, ".tmp-") || strings.HasSuffix(name, ".tmp") {
			count++
		}
		return nil
	})
	return count
}

func isBoardsSortedByOrder(boards []home.BoardRecord) bool {
	for i := 1; i < len(boards); i++ {
		if boards[i].Order < boards[i-1].Order {
			return false
		}
	}
	return true
}
