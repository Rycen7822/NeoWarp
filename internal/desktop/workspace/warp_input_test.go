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

	// Regression guard: before OSC 133 PromptCount > 0, SubmitCommand must NOT
	// emit NW_V1 framing (avoids leaking protocol into unbootstrapped shells).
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

	// Once OSC 133 confirms pwsh.ps1 loaded, SubmitCommand uses ASCII Base64 framing.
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

	// Up/Down history preserves draft; Tab completes CJK subdirectory.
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

	// InputModeShell hides the dock and lets terminal paste pass through;
	// InputModeWarp intercepts terminal paste (keyed by session ID) into the bottom Warp editor.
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

	// Regression: remounting Workspace.View() on the same *ui.Context must NOT
	// clear w.uiCtx via old OnCleanup CompareAndSwap; OSC 7 updates must still fire.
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
