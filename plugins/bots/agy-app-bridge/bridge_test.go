package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func seedTestDB(t *testing.T, dbPath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatalf("mkdir db dir: %v", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`
CREATE TABLE conversation_summaries (
	conversation_id TEXT PRIMARY KEY,
	title TEXT NOT NULL DEFAULT "",
	preview TEXT NOT NULL DEFAULT "",
	step_count INTEGER NOT NULL DEFAULT 0,
	last_modified_time DATETIME NOT NULL,
	workspace_uris TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT "",
	source TEXT NOT NULL DEFAULT "",
	not_fully_idle NUMERIC NOT NULL DEFAULT 0,
	killed NUMERIC NOT NULL DEFAULT 0
);
INSERT INTO conversation_summaries VALUES
	('11111111-1111-1111-1111-111111111111', 'Active NeoWarp', 'building bridge', 12,
	 '2026-12-30 06:00:00+00:00', '["file:///d%3A/dev/NeoWarp"]',
	 'CASCADE_RUN_STATUS_RUNNING', 'CORTEX_TRAJECTORY_SOURCE_CLI', 1, 0),
	('22222222-2222-2222-2222-222222222222', 'Idle Repo', 'done', 5,
	 '2026-12-29 10:00:00+00:00', '["file:///d%3A/dev/Other"]',
	 'CASCADE_RUN_STATUS_IDLE', 'CORTEX_TRAJECTORY_SOURCE_CLI', 0, 0);
`)
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}
}

func createFakeAgentAPI(t *testing.T, binDir, captureFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		srcDir := t.TempDir()
		src := `package main
import (
	"os"
	"strings"
)
func main() {
	_ = os.WriteFile(` + "`" + captureFile + "`" + `, []byte(strings.Join(os.Args[1:], "\n")), 0o600)
}
`
		srcPath := filepath.Join(srcDir, "main.go")
		if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
			t.Fatalf("write fake agentapi main.go: %v", err)
		}
		exePath := filepath.Join(binDir, "agentapi.exe")
		cmd := exec.Command("go", "build", "-o", exePath, srcPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build fake agentapi.exe: %v\n%s", err, string(out))
		}
		return
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + captureFile + "\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "agentapi"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agentapi: %v", err)
	}
}

func TestInstallDriftUninstallAndSafetyGuards(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	homeDir := t.TempDir()
	cfgDir := filepath.Join(homeDir, ".gemini", "config")
	siblingDir := filepath.Join(cfgDir, "plugins", "other-user-plugin")
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatalf("mkdir sibling: %v", err)
	}
	siblingFile := filepath.Join(siblingDir, "plugin.json")
	if err := os.WriteFile(siblingFile, []byte(`{"name":"other-user-plugin"}`), 0o644); err != nil {
		t.Fatalf("write sibling: %v", err)
	}

	override := &discoverOptions{
		DataDir:          dataDir,
		LocalHomeDir:     homeDir,
		LocalPythonPath:  "/usr/bin/python3",
		DisableGoSidecar: true,
		RunningDistrosFn: func(context.Context) ([]string, error) { return nil, nil },
	}

	onRes := executeApply(ctx, dataDir, true, false, pluginSettings{TargetMode: targetModeLocal}, override)
	if !onRes.OK || !onRes.Enabled || onRes.State != stateWaiting || len(onRes.Items) != 1 {
		t.Fatalf("unexpected apply(on): %+v", onRes)
	}

	pluginDir := filepath.Join(cfgDir, "plugins", pluginID)
	bridgePy := filepath.Join(pluginDir, "sidecars", sidecarName, "bridge.py")
	if err := os.WriteFile(bridgePy, []byte("# tampered\n"), 0o755); err != nil {
		t.Fatalf("tamper bridge.py: %v", err)
	}
	stDrift := evaluateStatus(ctx, dataDir, true, pluginSettings{TargetMode: targetModeLocal}, override)
	if stDrift.State != stateDrifted {
		t.Fatalf("expected drifted state, got %+v", stDrift)
	}

	offRes := executeApply(ctx, dataDir, false, false, pluginSettings{TargetMode: targetModeLocal}, override)
	if !offRes.OK || offRes.Enabled {
		t.Fatalf("unexpected apply(off): %+v", offRes)
	}
	if _, err := os.Stat(pluginDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected managed plugin removed, err=%v", err)
	}
	if _, err := os.Stat(siblingFile); err != nil {
		t.Fatalf("sibling plugin must stay untouched: %v", err)
	}

	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir unmanaged: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "keep.txt"), []byte("user"), 0o644); err != nil {
		t.Fatalf("write keep: %v", err)
	}
	badOn := executeApply(ctx, dataDir, true, false, pluginSettings{TargetMode: targetModeLocal}, override)
	if badOn.OK || !strings.Contains(badOn.Error, "managed marker") {
		t.Fatalf("expected unmanaged directory rejected, got %+v", badOn)
	}
	if _, err := os.Stat(filepath.Join(pluginDir, "keep.txt")); err != nil {
		t.Fatalf("unmanaged file must not be deleted: %v", err)
	}
}

func TestSidecarAndStdioMCPServerEndToEnd(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	homeDir := t.TempDir()
	cfgDir := filepath.Join(homeDir, ".gemini", "config")
	agyDir := filepath.Join(homeDir, ".gemini", "antigravity")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir cfgDir: %v", err)
	}
	seedTestDB(t, filepath.Join(agyDir, "conversation_summaries.db"))

	convID := "11111111-1111-1111-1111-111111111111"
	logPath := filepath.Join(agyDir, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}
	if err := os.WriteFile(logPath, []byte(`{"step_index":1,"source":"assistant","content":"all checks ok"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	fakeBin := t.TempDir()
	captureFile := filepath.Join(t.TempDir(), "captured.txt")
	createFakeAgentAPI(t, fakeBin, captureFile)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	override := &discoverOptions{
		DataDir:          dataDir,
		LocalHomeDir:     homeDir,
		LocalPythonPath:  "/usr/bin/python3",
		DisableGoSidecar: true,
		RunningDistrosFn: func(context.Context) ([]string, error) { return nil, nil },
	}
	onRes := executeApply(ctx, dataDir, true, false, pluginSettings{TargetMode: targetModeLocal}, override)
	if !onRes.OK {
		t.Fatalf("apply(on) failed: %+v", onRes)
	}

	srv := &mcpServer{
		dataDir:      dataDir,
		settings:     pluginSettings{TargetMode: targetModeLocal, DefaultDeliveryMode: deliveryModeAsUser},
		botID:        "bot-1",
		botName:      "Monitor",
		sessionID:    "bot-bot-1-default",
		discoverOpts: override,
		rates:        make(map[string][]time.Time),
	}

	if _, err := srv.executeAction(ctx, map[string]any{
		"action": "send",
		"params": map[string]any{"conversation_id": convID, "message": "offline test"},
	}); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("expected fail-closed offline send error, got %v", err)
	}

	cfgPath := filepath.Join(cfgDir, "plugins", pluginID, "sidecars", sidecarName, "bridge_config.json")
	sidecarCtx, cancelSidecar := context.WithCancel(ctx)
	sidecarDone := make(chan error, 1)
	go func() {
		sidecarDone <- runSidecar(sidecarCtx, cfgPath)
	}()
	defer func() {
		cancelSidecar()
		<-sidecarDone
	}()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		st := evaluateStatus(ctx, dataDir, true, pluginSettings{TargetMode: targetModeLocal}, override)
		if st.State == stateOnline {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	var inBuf bytes.Buffer
	inBuf.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n")
	inBuf.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	inBuf.WriteString(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"agy_bridge",` +
		`"arguments":{"action":"sessions","params":{"workspace_contains":"neowarp"}}}}` + "\n")
	inBuf.WriteString(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"agy_bridge",` +
		`"arguments":{"action":"read_tail","params":{"conversation_id":"` + convID + `"}}}}` + "\n")
	inBuf.WriteString(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"agy_bridge",` +
		`"arguments":{"action":"send","params":{"conversation_id":"` + convID + `","message":"ping from bot"}}}}` + "\n")

	var outBuf bytes.Buffer
	if err := srv.serveStdio(ctx, &inBuf, &outBuf); err != nil {
		t.Fatalf("serveStdio: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 MCP responses, got %d:\n%s", len(lines), outBuf.String())
	}
	if !strings.Contains(lines[1], `"agy_bridge"`) {
		t.Fatalf("tools/list missing agy_bridge: %s", lines[1])
	}
	if !strings.Contains(lines[2], "Active NeoWarp") || strings.Contains(lines[2], "Idle Repo") {
		t.Fatalf("sessions filter mismatch: %s", lines[2])
	}
	if !strings.Contains(lines[3], "all checks ok") {
		t.Fatalf("read_tail mismatch: %s", lines[3])
	}
	var sendEnv struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[4]), &sendEnv); err != nil || sendEnv.Result.IsError ||
		len(sendEnv.Result.Content) == 0 ||
		!strings.Contains(sendEnv.Result.Content[0].Text, `"status":"sent"`) ||
		!strings.Contains(sendEnv.Result.Content[0].Text, `"mode":"as_user"`) {
		t.Fatalf("send response mismatch: %s", lines[4])
	}

	captured, err := os.ReadFile(captureFile)
	if err != nil {
		t.Fatalf("read captured args: %v", err)
	}
	gotArgs := string(captured)
	if !strings.Contains(gotArgs, "--as-user") || !strings.Contains(gotArgs, `NeoWarp Bot`) || !strings.Contains(gotArgs, "ping from bot") {
		t.Fatalf("unexpected fake agentapi args: %q", gotArgs)
	}

	for i := 0; i < rateLimit-1; i++ {
		if _, err := srv.executeAction(ctx, map[string]any{
			"action": "send",
			"params": map[string]any{"conversation_id": convID, "message": "burst"},
		}); err != nil {
			t.Fatalf("allowed send %d failed: %v", i, err)
		}
	}
	if _, err := srv.executeAction(ctx, map[string]any{
		"action": "send",
		"params": map[string]any{"conversation_id": convID, "message": "over limit"},
	}); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("expected rate limit error on 5th message, got %v", err)
	}

	offRes := executeApply(ctx, dataDir, false, false, pluginSettings{TargetMode: targetModeLocal}, override)
	if !offRes.OK {
		t.Fatalf("apply(off) while sidecar running failed: %+v", offRes)
	}
}

func TestPythonSidecarWhenAvailable(t *testing.T) {
	py := resolveLocalPython()
	if py == "" {
		t.Skip("no local Python 3")
	}
	if err := exec.Command(py, "--version").Run(); err != nil {
		t.Skipf("python unusable: %v", err)
	}
	dataDir := t.TempDir()
	homeDir := t.TempDir()
	cfgDir := filepath.Join(homeDir, ".gemini", "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir cfgDir: %v", err)
	}
	fakeBin := t.TempDir()
	captureFile := filepath.Join(t.TempDir(), "py-cap.txt")
	createFakeAgentAPI(t, fakeBin, captureFile)

	override := &discoverOptions{
		DataDir:          dataDir,
		LocalHomeDir:     homeDir,
		LocalPythonPath:  py,
		DisableGoSidecar: true,
		RunningDistrosFn: func(context.Context) ([]string, error) { return nil, nil },
	}
	if res := executeApply(context.Background(), dataDir, true, false, pluginSettings{TargetMode: targetModeLocal}, override); !res.OK {
		t.Fatalf("apply(on): %+v", res)
	}
	sidecarDir := filepath.Join(cfgDir, "plugins", pluginID, "sidecars", sidecarName)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, "-u", filepath.Join(sidecarDir, "bridge.py"))
	cmd.Dir = sidecarDir
	cmd.Env = append(os.Environ(), "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := cmd.Start(); err != nil {
		t.Fatalf("start bridge.py: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if st := evaluateStatus(ctx, dataDir, true, pluginSettings{TargetMode: targetModeLocal}, override); st.State == stateOnline {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	msg, err := enqueueMessage(dataDir, targetIDLocal, outboxMessage{
		TargetID:       targetIDLocal,
		ConversationID: "22222222-2222-2222-2222-222222222222",
		Mode:           deliveryModeNotify,
		Title:          "Done",
		Message:        "hello py",
	})
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatalf("enqueueMessage: %v", err)
	}
	rec, ok, err := waitReceipt(ctx, dataDir, targetIDLocal, msg.MessageID, 5*time.Second)
	if err != nil || !ok || rec.Status != "sent" {
		_ = cmd.Process.Kill()
		t.Fatalf("waitReceipt = (%+v, %v, %v)", rec, ok, err)
	}
	var parsed map[string]any
	_ = json.Unmarshal([]byte(`{"ok":true}`), &parsed)
	_ = executeApply(ctx, dataDir, false, false, pluginSettings{TargetMode: targetModeLocal}, override)
	_ = cmd.Wait()
	captured, err := os.ReadFile(captureFile)
	if err != nil || !strings.Contains(string(captured), "--title=Done") {
		t.Fatalf("unexpected py capture: %q err=%v", string(captured), err)
	}
}

func TestReadTranscriptTailHydratesFullFormalOutputAndFoldsOver32K(t *testing.T) {
	agyDir := t.TempDir()
	convID := "33333333-3333-3333-3333-333333333333"
	logsDir := filepath.Join(agyDir, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}

	toolOutFull := strings.Repeat("T", 6000)
	reply15K := "FINAL_START_" + strings.Repeat("A", 15000) + "_FINAL_END"
	reply36K := "HUGE_START_" + strings.Repeat("B", 36000) + "_HUGE_END"

	compactLines := []map[string]any{
		{
			"step_index":       10,
			"source":           "MODEL",
			"type":             "GENERIC",
			"content":          "tool preview... <truncated 6000 bytes>",
			"truncated_fields": []string{"content"},
		},
		{
			"step_index":       11,
			"source":           "MODEL",
			"type":             "PLANNER_RESPONSE",
			"content":          "FINAL_START... <truncated 15022 bytes>",
			"truncated_fields": []string{"content"},
		},
		{
			"step_index":       12,
			"source":           "MODEL",
			"type":             "PLANNER_RESPONSE",
			"content":          "HUGE_START... <truncated 36020 bytes>",
			"truncated_fields": []string{"content"},
		},
	}
	fullLines := []map[string]any{
		{"step_index": 10, "source": "MODEL", "type": "GENERIC", "content": toolOutFull},
		{"step_index": 11, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": reply15K},
		{"step_index": 12, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": reply36K},
	}

	writeJSONL := func(path string, rows []map[string]any) {
		var sb strings.Builder
		for _, r := range rows {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatalf("marshal row: %v", err)
			}
			sb.Write(b)
			sb.WriteByte('\n')
		}
		if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	writeJSONL(filepath.Join(logsDir, "transcript.jsonl"), compactLines)
	writeJSONL(filepath.Join(logsDir, "transcript_full.jsonl"), fullLines)

	target := targetEnv{ID: targetIDLocal, AntigravityDataDir: agyDir}
	items, err := readTranscriptTail(target, convID, 10, 0)
	if err != nil {
		t.Fatalf("readTranscriptTail: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("len(items) = %d, want 3", len(items))
	}

	if !items[0].Truncated || items[0].TotalChars != 6000 || strings.Contains(items[0].Content, "<truncated") {
		t.Fatalf("tool entry should hydrate from full and fold at default 4000: truncated=%v total=%d len=%d",
			items[0].Truncated, items[0].TotalChars, len(items[0].Content))
	}
	if items[1].Truncated || items[1].Content != reply15K {
		t.Fatalf("15K formal PLANNER_RESPONSE must return untruncated in full: truncated=%v len=%d",
			items[1].Truncated, len(items[1].Content))
	}
	if !items[2].Truncated || items[2].TotalChars != len([]rune(reply36K)) ||
		!strings.HasPrefix(items[2].Content, "HUGE_START_") || !strings.Contains(items[2].Content, "[folded:") {
		t.Fatalf("36K formal PLANNER_RESPONSE must fold over 32K: truncated=%v total=%d tail=%q",
			items[2].Truncated, items[2].TotalChars, items[2].Content[max(0, len(items[2].Content)-80):])
	}

	if err := os.Remove(filepath.Join(logsDir, "transcript_full.jsonl")); err != nil {
		t.Fatalf("remove transcript_full: %v", err)
	}
	fallbackItems, err := readTranscriptTail(target, convID, 10, 0)
	if err != nil || len(fallbackItems) != 3 || !strings.Contains(fallbackItems[1].Content, "<truncated") {
		t.Fatalf("missing transcript_full must gracefully fall back to compact transcript: (%+v, %v)", fallbackItems, err)
	}
}
