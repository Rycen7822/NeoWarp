package workspace

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

func TestWarpCommandCompletionGhostAndPopup(t *testing.T) {
	loadGhostty(t)
	tmpRoot := t.TempDir()
	homeDir := filepath.Join(tmpRoot, "home")
	condaEnvs := filepath.Join(homeDir, "miniconda3", "envs")
	for _, d := range []string{
		filepath.Join(condaEnvs, "test"),
		filepath.Join(condaEnvs, "ml"),
		filepath.Join(homeDir, "projects"),
		filepath.Join(homeDir, "docs"),
		filepath.Join(tmpRoot, ".git", "refs", "heads"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmpRoot, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatalf("write HEAD: %v", err)
	}
	for _, br := range []string{"main", "feat-completion"} {
		if err := os.WriteFile(filepath.Join(tmpRoot, ".git", "refs", "heads", br), []byte("0123456789abcdef\n"), 0o644); err != nil {
			t.Fatalf("write ref %s: %v", br, err)
		}
	}

	ws := New(Config{InputMode: config.InputModeWarp, ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		CWD:  tmpRoot,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: tmpRoot})
	ws.HandleEnv(paneID, map[string]string{"HOME": homeDir})
	ws.syncPaneRuntimeStates()

	st := ws.inputStateFor(paneID)
	st.recordHistory("conda activate test")

	tt := ui.NewTester(ws.View, 1000, 640)
	defer tt.Close()
	tt.Frame()

	tt.Type("con")
	tt.Frame()
	if st.ghostFull != "conda activate test" {
		t.Fatalf("ghostFull = %q, want %q", st.ghostFull, "conda activate test")
	}
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if got := st.ed.Buffer.String(); got != "conda activate test" {
		t.Fatalf("after Right accept = %q, want %q", got, "conda activate test")
	}

	st.setEditorText("conda activate ")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if !st.compOpen.Peek() {
		t.Fatal("expected completion popover open for 'conda activate '")
	}
	if !tt.HasText("test") || !tt.HasText("ml") || !tt.HasText("base") {
		t.Fatalf("expected conda envs in popover, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := st.ed.Buffer.String(); got != "conda activate ml " {
		t.Fatalf("after Down+Enter on conda env = %q, want %q", got, "conda activate ml ")
	}
	if st.compOpen.Peek() {
		t.Fatal("completion popover should close after Enter acceptance")
	}

	st.setEditorText("git checkout fe")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if got := st.ed.Buffer.String(); got != "git checkout feat-completion " {
		t.Fatalf("git branch completion = %q, want %q", got, "git checkout feat-completion ")
	}

	st.setEditorText("cd ~/pr")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	wantCD := "cd ~/projects" + string(filepath.Separator)
	if got := st.ed.Buffer.String(); got != wantCD {
		t.Fatalf("cd ~/pr completion = %q, want %q", got, wantCD)
	}

	st.setEditorText("git ")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if !st.compOpen.Peek() {
		t.Fatal("expected completion popover open for 'git '")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if st.compOpen.Peek() {
		t.Fatal("Escape must close completion popover")
	}
	if got := st.ed.Buffer.String(); got != "git " {
		t.Fatalf("buffer after Escape = %q, want %q", got, "git ")
	}
}

func TestWarpCommandSyntaxHighlightAndNativeCompletionPriority(t *testing.T) {
	loadGhostty(t)
	tmpRoot := t.TempDir()
	homeDir := filepath.Join(tmpRoot, "home")
	for _, d := range []string{
		filepath.Join(homeDir, "miniconda3", "envs", "test"),
		filepath.Join(homeDir, "miniconda3", "envs", "ml"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	line := `GOOS=linux git checkout -b "feat/$USER" ~/proj | rg 42 # note`
	toks, endState := tokenizeWarpCommandLine(line, warpLexGround, nil)
	if endState != warpLexGround {
		t.Fatalf("endState = %d, want ground", endState)
	}
	kindOf := func(sub string) editor.TokenKind {
		t.Helper()
		pos := strings.Index(line, sub)
		if pos < 0 {
			t.Fatalf("substring %q not found", sub)
		}
		for _, tk := range toks {
			if pos < tk.End {
				return tk.Kind
			}
		}
		t.Fatalf("no token covers %q", sub)
		return editor.TokenText
	}
	checks := []struct {
		sub  string
		want editor.TokenKind
	}{
		{"GOOS", editor.TokenVariable},
		{"git", editor.TokenFunction},
		{"checkout", editor.TokenProperty},
		{"-b", editor.TokenType},
		{"$USER", editor.TokenVariable},
		{"~/proj", editor.TokenLink},
		{"|", editor.TokenOperator},
		{"rg", editor.TokenFunction},
		{"42", editor.TokenNumber},
		{"# note", editor.TokenComment},
	}
	for _, tc := range checks {
		if got := kindOf(tc.sub); got != tc.want {
			t.Fatalf("token %q kind = %v, want %v (tokens=%+v)", tc.sub, got, tc.want, toks)
		}
	}
	_, openState := tokenizeWarpCommandLine(`echo "unterminated`, warpLexGround, nil)
	if openState != warpLexDQuote {
		t.Fatalf("openState = %d, want warpLexDQuote", openState)
	}
	_, closedState := tokenizeWarpCommandLine(`still in string"`, openState, nil)
	if closedState != warpLexGround {
		t.Fatalf("closedState = %d, want warpLexGround", closedState)
	}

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
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellZsh,
		CWD:              tmpRoot,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: tmpRoot})
	ws.HandleOSC133(paneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	ws.HandleEnv(paneID, map[string]string{"NEOWARP_SHELL": "zsh", "HOME": homeDir})
	ws.syncPaneRuntimeStates()

	st := ws.inputStateFor(paneID)
	if st.ed.Buffer.Language() == nil || st.ed.Buffer.Language().Name != "WarpCommand" {
		t.Fatalf("expected WarpCommand language attached to Warp input buffer")
	}

	tt := ui.NewTester(ws.View, 1000, 640)
	defer tt.Close()
	tt.Frame()

	st.setEditorText("git ch")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()

	deadline := time.Now().Add(time.Second)
	written := ""
	for time.Now().Before(deadline) {
		conn.mu.Lock()
		written = conn.written.String()
		conn.mu.Unlock()
		if strings.Contains(written, "NW_COMP:") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	wantReq := string(EncodeWarpCompletionRequest(1, "git ch"))
	if !strings.Contains(written, wantReq) {
		t.Fatalf("written = %q, want %q", written, wantReq)
	}
	if st.compOpen.Peek() {
		t.Fatal("popover must wait for native response before falling back")
	}

	ws.HandleNativeCompletion(paneID, terminal.NativeCompletionResponse{
		RequestID:     999,
		ReplaceStart:  4,
		ReplaceLength: 2,
		Candidates:    []terminal.NativeCompletionCandidate{{InsertText: "stale", Label: "stale"}},
	})
	tt.Frame()
	if st.compOpen.Peek() {
		t.Fatal("stale RequestID must be ignored")
	}

	ws.HandleNativeCompletion(paneID, terminal.NativeCompletionResponse{
		RequestID:     1,
		ReplaceStart:  4,
		ReplaceLength: 2,
		Candidates: []terminal.NativeCompletionCandidate{
			{InsertText: "checkout", Label: "checkout", Detail: "checkout branch", Kind: "sh"},
			{InsertText: "cherry-pick", Label: "cherry-pick", Detail: "apply commits", Kind: "sh"},
		},
	})
	tt.Frame()
	if !st.compOpen.Peek() {
		t.Fatal("expected native completion popover open")
	}
	if got := st.compSourceSig.Peek(); got != "zsh" {
		t.Fatalf("compSource = %q, want zsh", got)
	}
	if !tt.HasText("checkout") || !tt.HasText("cherry-pick") {
		t.Fatalf("expected native zsh items in popover, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := st.ed.Buffer.String(); got != "git checkout " {
		t.Fatalf("after accepting native zsh item = %q, want %q", got, "git checkout ")
	}

	conn.mu.Lock()
	conn.written.Reset()
	conn.mu.Unlock()

	st.setEditorText("conda activate ")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	st.mu.Lock()
	req2 := st.compPendingID
	st.mu.Unlock()
	if req2 == 0 {
		t.Fatal("expected pending native completion request for conda activate")
	}
	ws.HandleNativeCompletion(paneID, terminal.NativeCompletionResponse{
		RequestID:     req2,
		ReplaceStart:  -1,
		ReplaceLength: 0,
		Candidates:    nil,
	})
	tt.Frame()
	if !st.compOpen.Peek() {
		t.Fatal("expected NeoWarp fallback popover open when native shell returned 0 matches")
	}
	if got := st.compSourceSig.Peek(); got != "neowarp" {
		t.Fatalf("fallback compSource = %q, want neowarp", got)
	}
	if !tt.HasText("test") || !tt.HasText("ml") {
		t.Fatalf("expected NeoWarp fallback conda envs, texts=%v", tt.Texts())
	}
}

func TestWarpPromptChipEnvSwitchersCondaAndNode(t *testing.T) {
	loadGhostty(t)
	tmpRoot := t.TempDir()
	homeDir := filepath.Join(tmpRoot, "home")
	for _, d := range []string{
		filepath.Join(homeDir, "miniconda3", "envs", "test"),
		filepath.Join(homeDir, "miniconda3", "envs", "ml"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v22.12.0"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v24.15.0"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v26.5.1"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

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
		Host: terminal.HostLocal,
		CWD:  tmpRoot,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	paneID := tab.ActivePaneID
	ws.HandleOSC7(paneID, terminal.OSC7Event{Path: tmpRoot})
	ws.HandleEnv(paneID, map[string]string{
		"HOME":              homeDir,
		"CONDA_DEFAULT_ENV": "test",
		"NVM_DIR":           filepath.Join(homeDir, ".nvm"),
		"NVM_BIN":           filepath.Join(homeDir, ".nvm", "versions", "node", "v24.15.0", "bin"),
	})
	ws.syncPaneRuntimeStates()

	st := ws.inputStateFor(paneID)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(st.condaChoices.Peek()) >= 3 && len(st.nodeChoices.Peek().Versions) >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := st.nodeChoices.Peek().Versions; len(got) < 3 || got[0] != "v26.5.1" || got[1] != "v24.15.0" || got[2] != "v22.12.0" {
		t.Fatalf("node versions sorted desc = %v, want [v26.5.1 v24.15.0 v22.12.0]", got)
	}

	tt := ui.NewTester(ws.View, 1100, 700)
	defer tt.Close()
	tt.Frame()

	waitWritten := func(want string) string {
		t.Helper()
		dl := time.Now().Add(time.Second)
		for time.Now().Before(dl) {
			conn.mu.Lock()
			s := conn.written.String()
			conn.mu.Unlock()
			if strings.Contains(s, want) {
				return s
			}
			time.Sleep(5 * time.Millisecond)
		}
		conn.mu.Lock()
		defer conn.mu.Unlock()
		return conn.written.String()
	}

	tt.Click("Python environment " + paneID)
	tt.Frame()
	if !st.condaMenuOpen.Peek() {
		t.Fatal("clicking Python environment chip must open conda menu")
	}
	if !tt.HasText("ml") || !tt.HasText("base") {
		t.Fatalf("expected conda envs in menu, texts=%v", tt.Texts())
	}
	tt.Click("ml")
	tt.Frame()
	if st.condaMenuOpen.Peek() {
		t.Fatal("conda menu should close after selecting an environment")
	}
	if got := waitWritten("conda activate ml\r"); !strings.Contains(got, "conda activate ml\r") {
		t.Fatalf("written after conda click = %q, want conda activate ml", got)
	}

	conn.mu.Lock()
	conn.written.Reset()
	conn.mu.Unlock()

	tt.Click("Node version " + paneID)
	tt.Frame()
	if !st.nodeMenuOpen.Peek() {
		t.Fatal("clicking Node version chip must open node menu")
	}
	if !tt.HasText("v26.5.1") || !tt.HasText("v22.12.0") {
		t.Fatalf("expected node versions in menu, texts=%v", tt.Texts())
	}
	tt.Click("v26.5.1")
	tt.Frame()
	if st.nodeMenuOpen.Peek() {
		t.Fatal("node menu should close after selecting a version")
	}
	wantNodeCmd := buildNodeSwitchCommand(st.nodeChoices.Peek().Manager, "v26.5.1", false) + "\r"
	if got := waitWritten(wantNodeCmd); !strings.Contains(got, wantNodeCmd) {
		t.Fatalf("written after node click = %q, want %q", got, wantNodeCmd)
	}
}

func TestWarpInputCompletionSwitcherHighlightRegressions(t *testing.T) {
	condaCases := []struct {
		name  string
		shell terminal.ShellKind
		isWSL bool
		want  string
	}{
		{"ml", terminal.ShellZsh, false, "conda activate ml"},
		{"my env", terminal.ShellZsh, false, `conda activate "my env"`},
		{"bad;id", terminal.ShellZsh, false, "conda activate 'bad;id'"},
		{"$(whoami)", terminal.ShellPwsh, false, "conda activate '$(whoami)'"},
		{"a'b", terminal.ShellZsh, true, `conda activate 'a'\''b'`},
		{"a'b", terminal.ShellPwsh, false, "conda activate 'a''b'"},
		{`a\'b`, terminal.ShellFish, false, `conda activate 'a\\\'b'`},
		{"bad&id", terminal.ShellCmd, false, ""},
		{"bad\nid", terminal.ShellZsh, false, ""},
		{"bad\u2019id", terminal.ShellPwsh, false, ""},
	}
	for _, tc := range condaCases {
		if got := buildCondaActivateCommand(tc.name, tc.shell, tc.isWSL); got != tc.want {
			t.Fatalf("buildCondaActivateCommand(%q, %q, %v) = %q, want %q", tc.name, tc.shell, tc.isWSL, got, tc.want)
		}
	}

	orig := "cd 中文"
	res := convertNativeCompletionResponse(terminal.NativeCompletionResponse{
		RequestID:     1,
		ReplaceStart:  4,
		ReplaceLength: 2,
		Candidates:    []terminal.NativeCompletionCandidate{{InsertText: "中文目录/", Kind: "dir"}},
	}, orig, len(orig))
	if res.TokenStart != 3 || res.TokenEnd != len(orig) {
		t.Fatalf("mid-UTF8 native span = [%d,%d], want [3,%d]", res.TokenStart, res.TokenEnd, len(orig))
	}

	ws := New(Config{InputMode: config.InputModeWarp})
	defer func() { _ = ws.Close() }()
	st := ws.inputStateFor("pane-reg")
	st.ed.Buffer.Reset(orig)
	st.ed.Select(len(orig), len(orig))
	st.compTokStart = 4
	st.compTokEnd = 5
	ws.acceptCompletionItem(st, WarpCompletionItem{InsertText: "中文目录/", IsDir: true})
	if got := st.ed.Buffer.String(); !utf8.ValidString(got) || got != "cd 中文目录/文" {
		t.Fatalf("defensive acceptCompletionItem = %q (valid=%v), want valid UTF-8", got, utf8.ValidString(got))
	}

	st.ed.Buffer.Reset(`cd "my f`)
	st.ed.Select(len(`cd "my f`), len(`cd "my f`))
	ws.applyCompletionResult(st, warpCompletionResult{
		TokenStart: 3,
		TokenEnd:   8,
		Quote:      `"`,
		Items: []WarpCompletionItem{
			{InsertText: `"my file1"`, Label: `"my file1"`},
			{InsertText: `"my file2"`, Label: `"my file2"`},
		},
	}, false, "zsh", true)
	if got := st.ed.Buffer.String(); got != `cd "my file` {
		t.Fatalf("quoted native LCP = %q, want %q", got, `cd "my file`)
	}

	homeDir := t.TempDir()
	for _, d := range []string{
		filepath.Join(homeDir, "miniconda3", "envs", "ml"),
		filepath.Join(homeDir, ".conda"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v22.12.0"),
		filepath.Join(homeDir, ".fnm", "node-versions", "v24.15.0"),
		filepath.Join(homeDir, ".volta", "tools", "image", "node", "24.15.0"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	envTxt := filepath.Join(homeDir, "miniconda3") + "\n" +
		filepath.Join(homeDir, "miniconda3", "envs", "ml") + "\n"
	if err := os.WriteFile(filepath.Join(homeDir, ".conda", "environments.txt"), []byte(envTxt), 0o644); err != nil {
		t.Fatalf("write environments.txt: %v", err)
	}
	condaEnvs, ok := discoverCondaEnvsUncached(
		terminal.SessionLaunchSpec{Host: terminal.HostLocal},
		PaneEnvInfo{Home: homeDir},
		nil,
	)
	if !ok {
		t.Fatal("expected conda discovered")
	}
	for _, e := range condaEnvs {
		if e == "miniconda3" {
			t.Fatalf("conda root dir miniconda3 leaked into envs: %v", condaEnvs)
		}
	}

	fnmCat := discoverNodeVersionsUncached(
		terminal.SessionLaunchSpec{Host: terminal.HostLocal},
		PaneEnvInfo{Home: homeDir},
		map[string]string{"FNM_MULTISHELL_PATH": filepath.Join(homeDir, ".fnm", "node-versions", "v24.15.0", "installation", "bin")},
	)
	if fnmCat.Manager != "fnm" {
		t.Fatalf("fnmCat.Manager = %q, want fnm", fnmCat.Manager)
	}
	voltaCat := discoverNodeVersionsUncached(
		terminal.SessionLaunchSpec{Host: terminal.HostLocal},
		PaneEnvInfo{Home: homeDir},
		map[string]string{"VOLTA_HOME": filepath.Join(homeDir, ".volta")},
	)
	if voltaCat.Manager != "volta" {
		t.Fatalf("voltaCat.Manager = %q, want volta", voltaCat.Manager)
	}

	line := `FOO="bar" BAR='a b' git status`
	toks, endState := tokenizeWarpCommandLine(line, warpLexGround, nil)
	if endState != warpLexGround {
		t.Fatalf("endState = %d, want ground", endState)
	}
	kindAt := func(sub string) editor.TokenKind {
		pos := strings.Index(line, sub)
		for _, tk := range toks {
			if pos < tk.End {
				return tk.Kind
			}
		}
		return editor.TokenText
	}
	if kindAt("git") != editor.TokenFunction || kindAt("status") != editor.TokenProperty {
		t.Fatalf("quoted env assign highlight: git=%v status=%v", kindAt("git"), kindAt("status"))
	}
}
