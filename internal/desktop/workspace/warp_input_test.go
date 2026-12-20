package workspace

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

func TestWarpInputDockSubmitHistoryCompletionAndRemount(t *testing.T) {
	loadGhostty(t)

	tmpDir := t.TempDir()
	cjkDir := filepath.Join(tmpDir, "测试目录")
	if err := os.MkdirAll(cjkDir, 0o755); err != nil {
		t.Fatalf("mkdir cjkDir: %v", err)
	}

	var conn *testPipeConn
	metaHits := 0
	remountSig := ui.NewSignal(0)

	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			conn = newTestPipeConn()
			return conn, nil
		},
		OnMetadataChange: func() {
			metaHits++
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		CWD:              tmpDir,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	ws.SetPaneGitInfo(paneID, PaneGitInfo{Branch: "main", Files: 2, Added: 6, Deleted: 2})

	tt := ui.NewTester(func() {
		ui.Dynamic(func() {
			_ = remountSig.Get()
			ui.Untrack(func() struct{} {
				ws.View()
				return struct{}{}
			})
		})
	}, 1024, 640)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Warp input " + paneID) {
		t.Fatalf("expected Warp bottom input dock rendered")
	}

	waitWritten := func(wantSubstr string) string {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			conn.mu.Lock()
			s := conn.written.String()
			conn.mu.Unlock()
			if strings.Contains(s, wantSubstr) {
				return s
			}
			time.Sleep(5 * time.Millisecond)
		}
		conn.mu.Lock()
		defer conn.mu.Unlock()
		return conn.written.String()
	}

	if !ws.SubmitCommand(paneID, "echo raw_first") {
		t.Fatal("SubmitCommand returned false")
	}
	rawWritten := waitWritten("echo raw_first\r")
	conn.mu.Lock()
	conn.written.Reset()
	conn.mu.Unlock()
	if strings.Contains(rawWritten, "NW_V1:") || !strings.Contains(rawWritten, "echo raw_first\r") {
		t.Fatalf("unbootstrapped submit = %q, want plain command without NW_V1", rawWritten)
	}

	ws.HandleOSC133(paneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	tt.Frame()
	if !ws.SubmitCommand(paneID, "echo 中文") {
		t.Fatal("SubmitCommand framed returned false")
	}
	wantFramed := string(EncodeWarpPowerShellCommand("main", "echo 中文"))
	framed := waitWritten(wantFramed)
	conn.mu.Lock()
	conn.written.Reset()
	conn.mu.Unlock()
	if framed != wantFramed {
		t.Fatalf("framed submit = %q, want %q", framed, wantFramed)
	}

	ed := ws.PaneInputEditor(paneID)
	ed.Buffer.Set("draft_text")
	st := ws.inputStateFor(paneID)
	if !st.navigateHistory(-1) || ed.Buffer.String() != "echo 中文" {
		t.Fatalf("history Up #1 = %q, want %q", ed.Buffer.String(), "echo 中文")
	}
	if !st.navigateHistory(1) || ed.Buffer.String() != "draft_text" {
		t.Fatalf("history Down restore = %q, want %q", ed.Buffer.String(), "draft_text")
	}
	completed, ok := completeCommandPath("cd 测", tmpDir)
	if !ok || !strings.Contains(completed, "测试目录") {
		t.Fatalf("completeCommandPath = (%q, %v), want CJK dir", completed, ok)
	}

	ed.Buffer.Set("")
	sessID := paneID
	if sess := ws.SessionForPane(paneID); sess != nil {
		sessID = sess.ID()
	}
	pasteData := transfer.New(transfer.NewItem(transfer.Bytes(transfer.Text, []byte("echo pasted\r\n"))))
	if !ws.handleTerminalPaste(sessID, pasteData) {
		t.Fatal("handleTerminalPaste in Warp mode should intercept paste into editor")
	}
	tt.Frame()
	if got := ed.Buffer.String(); got != "echo pasted" {
		t.Fatalf("editor buffer after Warp terminal paste = %q, want %q", got, "echo pasted")
	}
	ws.SetInputMode(config.InputModeShell)
	tt.Frame()
	if tt.HasText("Warp input " + paneID) {
		t.Fatal("Warp input dock must hide in InputModeShell")
	}
	if ws.handleTerminalPaste(sessID, pasteData) {
		t.Fatal("handleTerminalPaste in Shell mode must pass through to PTY")
	}
	ws.SetInputMode(config.InputModeWarp)
	tt.Frame()
	if !tt.HasText("Warp input " + paneID) {
		t.Fatal("Warp input dock must reappear in InputModeWarp")
	}

	remountSig.Set(1)
	tt.Frame()
	beforeHits := metaHits
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: cjkDir})
	tt.Frame()
	if metaHits <= beforeHits {
		t.Fatalf("OnMetadataChange did not fire after Workspace.View() remount (hits=%d)", metaHits)
	}
	if got := ws.ActivePaneCWD(); got != cjkDir {
		t.Fatalf("ActivePaneCWD after remount OSC7 = %q, want %q", got, cjkDir)
	}

	assertReactiveClean(t, tt)
}

func TestWarpInputHistoryByteBudgetResetAndChunkedSend(t *testing.T) {
	loadGhostty(t)

	t.Run("history_byte_budget_and_reset", func(t *testing.T) {
		ws := New(Config{
			InputMode:   config.InputModeWarp,
			ConnFactory: pipeConnFactory,
		})
		defer func() { _ = ws.Close() }()

		tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
		if err != nil {
			t.Fatalf("OpenTab: %v", err)
		}
		paneID := tab.ActivePaneID
		st := ws.inputStateFor(paneID)
		ed := st.ed

		oversized := "echo " + strings.Repeat("A", warpMaxHistoryEntryBytes+1024)
		if !ws.SubmitCommand(paneID, oversized) {
			t.Fatal("SubmitCommand(oversized) returned false")
		}
		if hist := ws.PaneInputHistory(paneID); len(hist) != 0 {
			t.Fatalf("oversized entry should be skipped from history, got len=%d", len(hist))
		}

		entry := strings.Repeat("x", 32<<10)
		for i := range 200 {
			cmd := string(rune('a'+(i%26))) + entry + string(rune('0'+(i%10)))
			ed.Buffer.Reset(cmd)
			ws.SubmitCommand(paneID, cmd)
		}
		hist := ws.PaneInputHistory(paneID)
		if len(hist) == 0 {
			t.Fatal("history should retain entries within byte budget")
		}
		totalBytes := 0
		for _, h := range hist {
			totalBytes += len(h)
		}
		if totalBytes > warpMaxHistoryBytes {
			t.Fatalf("history totalBytes = %d, exceeds 4 MiB cap %d", totalBytes, warpMaxHistoryBytes)
		}
		if !st.navigateHistory(-1) || ed.Buffer.CanUndo() {
			t.Fatalf("navigateHistory should use Buffer.Reset (CanUndo=%v)", ed.Buffer.CanUndo())
		}
	})

	t.Run("chunked_large_command_send", func(t *testing.T) {
		var conn *testPipeConn
		ws := New(Config{
			InputMode: config.InputModeWarp,
			ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
				conn = newTestPipeConn()
				return conn, nil
			},
		})
		defer func() { _ = ws.Close() }()

		tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
		if err != nil {
			t.Fatalf("OpenTab: %v", err)
		}
		paneID := tab.ActivePaneID

		largeCmd := "echo " + strings.Repeat("Z", warpChunkedSendThreshold+32<<10)
		if !ws.SubmitCommand(paneID, largeCmd) {
			t.Fatal("SubmitCommand(largeCmd) returned false")
		}
		want := largeCmd + "\r"
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			conn.mu.Lock()
			gotLen := conn.written.Len()
			conn.mu.Unlock()
			if gotLen >= len(want) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		conn.mu.Lock()
		got := conn.written.String()
		conn.mu.Unlock()
		if got != want {
			t.Fatalf("chunked large command delivered %d bytes (match=%v), want %d", len(got), got == want, len(want))
		}
		if d := ws.TerminalForPane(paneID).Diagnostics(); d.InputDroppedBytes != 0 {
			t.Fatalf("chunked large command dropped %d bytes", d.InputDroppedBytes)
		}
	})
}

func TestWarpCtrlUResetsHistoryCursor(t *testing.T) {
	loadGhostty(t)
	ws := New(Config{InputMode: config.InputModeWarp, ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	if !ws.SubmitCommand(paneID, "echo first") {
		t.Fatal("SubmitCommand failed")
	}
	ed := ws.PaneInputEditor(paneID)
	ed.Buffer.Reset("draft")
	if !ed.OnInput(editor.InputEvent{Kind: editor.InputKeyDown, Key: ui.KeyUp}) {
		t.Fatal("Up should navigate history")
	}
	if !ed.OnInput(editor.InputEvent{Kind: editor.InputKeyDown, Mods: ui.Ctrl, Key: ui.KeyU}) {
		t.Fatal("Ctrl+U should clear editor")
	}
	if ed.OnInput(editor.InputEvent{Kind: editor.InputKeyDown, Key: ui.KeyDown}) {
		t.Fatal("Down after Ctrl+U must not revive history cursor")
	}
	if got := ed.Buffer.String(); got != "" {
		t.Fatalf("editor after Ctrl+U + Down = %q, want empty", got)
	}
}

func TestWarpWSLPromptChipsHomeCompactionAndZshFraming(t *testing.T) {
	loadGhostty(t)
	var conn *testPipeConn
	ws := New(Config{
		InputMode: config.InputModeWarp,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			conn = newTestPipeConn()
			return conn, nil
		},
	})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostWSL,
		WSLDistro:        "Ubuntu-24.04",
		CWD:              "/home/xu",
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab(wsl): %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: "/home/xu"})
	ws.HandleOSC133(paneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleOSC133(paneID, terminal.OSC133Event{Kind: terminal.OSC133CommandStart})
	ws.HandleEnv(paneID, map[string]string{
		"HOME":               "/home/xu",
		"NEOWARP_SHELL":      "zsh",
		"NEOWARP_GIT_BRANCH": "master",
		"CONDA_DEFAULT_ENV":  "test",
		"NVM_BIN":            "/home/xu/.nvm/versions/node/v24.15.0/bin",
	})
	ws.syncPaneRuntimeStates()

	tt := ui.NewTester(ws.View, 1000, 640)
	defer tt.Close()
	tt.Frame()

	for _, want := range []string{"test", "JS", "v24.15.0", "~", "master"} {
		if !tt.HasText(want) {
			t.Fatalf("expected Warp prompt chip text %q, got texts=%v", want, tt.Texts())
		}
	}
	if tt.HasExactText("/home/xu") {
		t.Fatalf("expected /home/xu compacted to ~ in prompt chips, got texts=%v", tt.Texts())
	}

	if !ws.SubmitCommand(paneID, "conda activate test") {
		t.Fatal("SubmitCommand(wsl zsh) returned false")
	}
	wantPayload := string(EncodeWarpPowerShellCommand("master", "conda activate test"))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn.mu.Lock()
		got := conn.written.String()
		conn.mu.Unlock()
		if got == wantPayload {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	conn.mu.Lock()
	got := conn.written.String()
	conn.mu.Unlock()
	t.Fatalf("WSL zsh framed payload = %q, want %q", got, wantPayload)
}
