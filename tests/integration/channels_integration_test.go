package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/channels"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/platform/store"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

type recordedCardCreate struct {
	CardID   string
	RawData  string
	CardJSON map[string]any
}

type recordedCardUpdate struct {
	CardID   string
	Sequence int
	RawData  string
	CardJSON map[string]any
}

type recordedMessage struct {
	ReceiveID     string
	ReceiveIDType string
	MsgType       string
	Content       string
}

type fakeFeishuServer struct {
	mu       sync.Mutex
	creates  []recordedCardCreate
	updates  []recordedCardUpdate
	messages []recordedMessage
}

func (f *fakeFeishuServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":                0,
			"msg":                 "ok",
			"tenant_access_token": "t-feishu-int-token",
			"expire":              7200,
		})
		return

	case r.Method == http.MethodPost && r.URL.Path == "/callback/ws/endpoint":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 1000040343,
			"msg":  "offline integration test",
		})
		return

	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/cardkit/v1/cards":
		var body struct {
			Type string `json:"type"`
			Data string `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var cardObj map[string]any
		_ = json.Unmarshal([]byte(body.Data), &cardObj)
		f.mu.Lock()
		cardID := fmt.Sprintf("card-int-%d", len(f.creates)+1)
		f.creates = append(f.creates, recordedCardCreate{
			CardID:   cardID,
			RawData:  body.Data,
			CardJSON: cardObj,
		})
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"msg":  "ok",
			"data": map[string]any{"card_id": cardID},
		})
		return

	case r.Method == http.MethodPost && r.URL.Path == "/open-apis/im/v1/messages":
		var body struct {
			ReceiveID string `json:"receive_id"`
			MsgType   string `json:"msg_type"`
			Content   string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		msgID := fmt.Sprintf("om_int_%d", len(f.messages)+1)
		f.messages = append(f.messages, recordedMessage{
			ReceiveID:     body.ReceiveID,
			ReceiveIDType: r.URL.Query().Get("receive_id_type"),
			MsgType:       body.MsgType,
			Content:       body.Content,
		})
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"msg":  "ok",
			"data": map[string]any{"message_id": msgID},
		})
		return

	case (r.Method == http.MethodPut || r.Method == http.MethodPatch) &&
		strings.HasPrefix(r.URL.Path, "/open-apis/cardkit/v1/cards/"):
		cardID := strings.TrimPrefix(r.URL.Path, "/open-apis/cardkit/v1/cards/")
		if idx := strings.IndexByte(cardID, '/'); idx > 0 {
			cardID = cardID[:idx]
		}
		var body struct {
			Sequence int `json:"sequence"`
			Card     struct {
				Type string `json:"type"`
				Data string `json:"data"`
			} `json:"card"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var cardObj map[string]any
		if body.Card.Data != "" {
			_ = json.Unmarshal([]byte(body.Card.Data), &cardObj)
		}
		f.mu.Lock()
		f.updates = append(f.updates, recordedCardUpdate{
			CardID:   cardID,
			Sequence: body.Sequence,
			RawData:  body.Card.Data,
			CardJSON: cardObj,
		})
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		return

	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
	}
}

func (f *fakeFeishuServer) snapshot() ([]recordedCardCreate, []recordedCardUpdate, []recordedMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := append([]recordedCardCreate(nil), f.creates...)
	u := append([]recordedCardUpdate(nil), f.updates...)
	m := append([]recordedMessage(nil), f.messages...)
	return c, u, m
}

func findIntegrationRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if _, perr := os.Stat(filepath.Join(dir, "plugins", "channels", "feishu", "go.mod")); perr == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate NeoWarp repo root with plugins/channels/feishu")
		}
		dir = parent
	}
}

func buildRealFeishuPluginBinary(t *testing.T, repoRoot string) string {
	t.Helper()
	binName := "neowarp-channel-feishu"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	outPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", outPath, ".")
	cmd.Dir = filepath.Join(repoRoot, "plugins", "channels", "feishu")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build plugins/channels/feishu failed: %v\n%s", err, string(out))
	}
	return outPath
}

func extractVChartPointCount(cardJSON map[string]any) int {
	body, _ := cardJSON["body"].(map[string]any)
	elems, _ := body["elements"].([]any)
	for _, raw := range elems {
		el, _ := raw.(map[string]any)
		if el["tag"] != "chart" {
			continue
		}
		spec, _ := el["chart_spec"].(map[string]any)
		data, _ := spec["data"].(map[string]any)
		vals, _ := data["values"].([]any)
		return len(vals)
	}
	return 0
}

func TestChannelFeishuEndToEndRealSubprocess(t *testing.T) {
	ctx := context.Background()
	repoRoot := findIntegrationRepoRoot(t)
	feishuBin := buildRealFeishuPluginBinary(t, repoRoot)

	fakeAPI := &fakeFeishuServer{}
	srv := httptest.NewServer(fakeAPI)
	t.Cleanup(srv.Close)

	dataDir := t.TempDir()
	metricsPath := filepath.Join(dataDir, "experiment.jsonl")
	initialMetrics := strings.Join([]string{
		`{"step": 1, "loss": 1.25, "acc": 0.42}`,
		`{"step": 2, "loss": 0.94, "acc": 0.58}`,
		`{"step": 3, "loss": 0.71, "acc": 0.70}`,
	}, "\n") + "\n"
	if err := os.WriteFile(metricsPath, []byte(initialMetrics), 0o600); err != nil {
		t.Fatalf("write initial metrics: %v", err)
	}

	openUISource := strings.Join([]string{
		fmt.Sprintf(
			`m = Query("stream.parse", {source: "file", path: %q, format: "jsonl", x_field: "step", alert_pattern: "NaN|OOM"}, {}, 3)`,
			metricsPath,
		),
		`root = Card("Experiment Metrics", [`,
		`  Stat("Loss", m.latest.loss),`,
		`  Stat("Accuracy", m.latest.acc),`,
		`  LineChart(m.labels, [Series("Loss", m.columns.loss)], "Training Loss")`,
		`])`,
	}, "\n")
	board, err := bothome.PinBoard(dataDir, bothome.BoardRecord{
		ID:           "board-exp-1",
		Title:        "Experiment Metrics",
		OpenUISource: openUISource,
	})
	if err != nil {
		t.Fatalf("PinBoard: %v", err)
	}

	channelsDir := channels.PluginDir(dataDir)
	if err := os.MkdirAll(channelsDir, 0o755); err != nil {
		t.Fatalf("mkdir channels.d: %v", err)
	}
	manifest := channelv1.Manifest{
		ProtocolVersion: 1,
		ID:              "feishu",
		DisplayName:     "Feishu / Lark",
		Command:         feishuBin,
		Capabilities: channelv1.Capabilities{
			RealtimeSurface: true,
			NativeChart:     true,
			StreamingChat:   true,
			ImageUpload:     true,
			ApprovalCard:    true,
		},
		Limits: channelv1.Limits{
			MinUpdateIntervalMs: 3000,
			MaxChartPoints:      120,
			MaxChartsPerSurface: 5,
			MaxTablesPerSurface: 5,
		},
	}
	rawManifest, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(channelsDir, "feishu.json"), rawManifest, 0o600); err != nil {
		t.Fatalf("write feishu.json: %v", err)
	}

	st, err := store.Open(ctx, store.OpenOptions{Path: filepath.Join(dataDir, "automation.db")})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db, err := st.WriterDB()
	if err != nil {
		t.Fatalf("WriterDB: %v", err)
	}
	chStore := channels.NewStore(db)

	reg := livestream.NewRegistry(livestream.Options{})
	t.Cleanup(reg.Close)
	eval := channels.NewOpenUISurfaceEvaluator(channels.OpenUIEvaluatorOptions{
		DataDir:    dataDir,
		Livestream: reg,
	})
	t.Cleanup(eval.Close)

	nowVal := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return nowVal
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		nowVal = nowVal.Add(d)
		clockMu.Unlock()
	}

	host := channels.NewHost(channels.HostOptions{
		StartupTimeout:  10 * time.Second,
		CallTimeout:     10 * time.Second,
		ShutdownTimeout: 2 * time.Second,
		Clock:           clock,
	})
	t.Cleanup(func() { _ = host.ShutdownAll(context.Background()) })

	loadedCount, err := host.LoadManifests(dataDir)
	if err != nil || loadedCount != 1 {
		t.Fatalf("LoadManifests = (%d, %v), want (1, nil)", loadedCount, err)
	}

	if err := host.Configure(ctx, "feishu", channelv1.ConfigureParams{
		Enabled: true,
		Settings: map[string]any{
			"domain":   "feishu",
			"base_url": srv.URL,
			"app_id":   "cli_integration_test",
		},
		Secrets: map[string]string{
			"app_secret": "sec_integration_test",
		},
	}); err != nil {
		t.Fatalf("host.Configure(feishu): %v", err)
	}

	testRes, err := host.TestConnection(ctx, "feishu", channelv1.TestParams{})
	if err != nil || !testRes.OK {
		t.Fatalf("host.TestConnection(feishu) = (%+v, %v), want OK", testRes, err)
	}

	wm := channels.NewWatchManager(channels.WatchOptions{
		Store:           chStore,
		Evaluator:       eval,
		Deliverer:       host,
		DefaultInterval: 3 * time.Second,
		MinInterval:     3 * time.Second,
		AlertCooldown:   60 * time.Second,
		Clock:           clock,
	})

	rec, err := wm.Watch(ctx, channels.WatchRequest{
		ChannelID:        "feishu",
		SourceKind:       "board",
		SourceID:         board.ID,
		ExternalThreadID: "oc_experiment_group",
		Title:            board.Title,
	})
	if err != nil {
		t.Fatalf("wm.Watch: %v", err)
	}
	if rec.SurfaceID == "" {
		t.Fatal("expected non-empty SurfaceID")
	}

	creates, updates, msgs := fakeAPI.snapshot()
	if len(creates) != 1 || len(msgs) != 1 || len(updates) != 0 {
		t.Fatalf("initial publish: creates=%d msgs=%d updates=%d, want 1/1/0", len(creates), len(msgs), len(updates))
	}
	if creates[0].CardJSON["schema"] != "2.0" {
		t.Fatalf("expected Feishu Card JSON 2.0, got schema=%v", creates[0].CardJSON["schema"])
	}
	if pts := extractVChartPointCount(creates[0].CardJSON); pts != 3 {
		t.Fatalf("initial VChart point count = %d, want 3", pts)
	}
	if !strings.Contains(msgs[0].Content, creates[0].CardID) || msgs[0].ReceiveID != "oc_experiment_group" {
		t.Fatalf("im/v1/messages payload = %+v, want card_id %q", msgs[0], creates[0].CardID)
	}

	advanceClock(4 * time.Second)
	if err := wm.TickOnce(ctx); err != nil {
		t.Fatalf("TickOnce unchanged: %v", err)
	}
	_, updatesAfterUnchanged, _ := fakeAPI.snapshot()
	if len(updatesAfterUnchanged) != 0 {
		t.Fatalf("expected SHA-256 dedup to skip unchanged tick, got %d updates", len(updatesAfterUnchanged))
	}

	appendMetrics := func(lines string) {
		t.Helper()
		f, oerr := os.OpenFile(metricsPath, os.O_APPEND|os.O_WRONLY, 0o600)
		if oerr != nil {
			t.Fatalf("open metrics for append: %v", oerr)
		}
		if _, werr := f.WriteString(lines); werr != nil {
			_ = f.Close()
			t.Fatalf("append metrics: %v", werr)
		}
		_ = f.Close()
	}

	appendMetrics("{\"step\": 4, \"loss\": 0.52, \"acc\": 0.81}\n{\"step\": 5, \"loss\": 0.38, \"acc\": 0.88}\n")
	advanceClock(4 * time.Second)
	if err := wm.TickOnce(ctx); err != nil {
		t.Fatalf("TickOnce update 1: %v", err)
	}
	_, updates1, _ := fakeAPI.snapshot()
	if len(updates1) != 1 || updates1[0].CardID != creates[0].CardID || updates1[0].Sequence != 1 {
		t.Fatalf("update 1 = %+v, want card=%s seq=1", updates1, creates[0].CardID)
	}
	if pts := extractVChartPointCount(updates1[0].CardJSON); pts != 5 {
		t.Fatalf("update 1 VChart point count = %d, want 5", pts)
	}

	appendMetrics("{\"step\": 6, \"loss\": 0.29, \"acc\": 0.91}\n")
	advanceClock(4 * time.Second)
	if err := wm.TickOnce(ctx); err != nil {
		t.Fatalf("TickOnce update 2: %v", err)
	}
	_, updates2, _ := fakeAPI.snapshot()
	if len(updates2) != 2 || updates2[1].Sequence <= updates2[0].Sequence {
		t.Fatalf("expected monotonic sequence on update 2: %+v", updates2)
	}
	if pts := extractVChartPointCount(updates2[1].CardJSON); pts != 6 {
		t.Fatalf("update 2 VChart point count = %d, want 6", pts)
	}

	appendMetrics("ERROR: CUDA OOM NaN detected at step 7\n")
	advanceClock(4 * time.Second)
	if err := wm.TickOnce(ctx); err != nil {
		t.Fatalf("TickOnce alert: %v", err)
	}
	createsFinal, updatesFinal, msgsFinal := fakeAPI.snapshot()
	if len(updatesFinal) != 3 || updatesFinal[2].Sequence <= updatesFinal[1].Sequence {
		t.Fatalf("expected 3rd monotonic card update on alert transition, got %d updates", len(updatesFinal))
	}
	if len(createsFinal) < 2 || len(msgsFinal) < 2 {
		t.Fatalf("expected standalone alert card emitted: creates=%d msgs=%d", len(createsFinal), len(msgsFinal))
	}

	if err := host.ShutdownAll(ctx); err != nil {
		t.Fatalf("host.ShutdownAll: %v", err)
	}
}
