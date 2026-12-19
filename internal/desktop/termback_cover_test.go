package desktop

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/termback"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/egoist/mygo/ui"
)

func waitUntilFrame(tt *ui.Tester, timeout time.Duration, pred func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		tt.Frame()
		if pred() {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	return pred()
}

func (p *pipeConn) snapshotWritten() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.written.String()
}

func TestPathBTermBackLiveCoverStreamSendStopAndCleanup(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	var connMu sync.Mutex
	var activeConn *pipeConn
	connFactory := func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
		c := newPipeConn()
		connMu.Lock()
		activeConn = c
		connMu.Unlock()
		return c, nil
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		ConnFactory: connFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()

	paneID := sh.Workspace().ActivePaneID()
	if got := sh.Workspace().PaneCWD(paneID); got != wsDir {
		t.Fatalf("PaneCWD(%q) = %q, want %q", paneID, got, wsDir)
	}
	if got := sh.Workspace().PaneCWD("nonexistent-pane"); got != "" {
		t.Fatalf("PaneCWD(nonexistent) = %q, want empty", got)
	}
	if err := sh.Workspace().WritePaneInput("nonexistent-pane", "x"); err == nil {
		t.Fatal("WritePaneInput(nonexistent) expected error")
	}

	transcriptPath := filepath.Join(t.TempDir(), "codex-live.jsonl")
	initialLines := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:00Z","payload":{"type":"user_message","message":"hello from pty"}}`,
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:01Z","payload":{"type":"agent_message","message":"reply from pty"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(initialLines), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	if !sh.SetTerminalChatCover(paneID, true) {
		t.Fatal("SetTerminalChatCover(true) failed")
	}
	tt.Frame()

	wslPath := `\\wsl$\Ubuntu-24.04\home\me\.codex\sessions\stopped.jsonl`
	if err := sh.attachPaneTermBackTranscript(paneID, "codex", wslPath); !errors.Is(err, termback.ErrWSLDistroStopped) {
		t.Fatalf("attachPaneTermBackTranscript(WSL) err = %v, want ErrWSLDistroStopped", err)
	}

	if err := sh.attachPaneTermBackTranscript(paneID, "codex", transcriptPath); err != nil {
		t.Fatalf("attachPaneTermBackTranscript: %v", err)
	}
	sess := sh.ADE().ChatSession("cover-" + paneID)
	if sess == nil {
		t.Fatal("cover SessionState nil")
	}

	if !waitUntilFrame(tt, 3*time.Second, func() bool { return len(sess.Rows.Peek()) == 2 }) {
		t.Fatalf("expected 2 streamed transcript rows, got %d", len(sess.Rows.Peek()))
	}
	rows := sess.Rows.Peek()
	if rows[0].Role != chatui.RoleUser || rows[0].Text.Peek() != "hello from pty" ||
		rows[1].Role != chatui.RoleAssistant || rows[1].Text.Peek() != "reply from pty" {
		t.Fatalf("unexpected initial rows: [0]=(%v,%q) [1]=(%v,%q)",
			rows[0].Role, rows[0].Text.Peek(), rows[1].Role, rows[1].Text.Peek())
	}

	f, err := os.OpenFile(transcriptPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open transcript append: %v", err)
	}
	_, _ = f.WriteString(
		`{"type":"event_msg","timestamp":"2026-12-18T01:00:02Z","payload":{"type":"agent_message","message":"streamed follow-up"}}` + "\n",
	)
	_ = f.Close()
	if ctrl := sh.paneTermBackFor(paneID); ctrl != nil && ctrl.watcher != nil {
		ctrl.watcher.NotifyChange()
	}
	if !waitUntilFrame(tt, 3*time.Second, func() bool { return len(sess.Rows.Peek()) == 3 }) {
		t.Fatalf("expected 3 rows after append, got %d", len(sess.Rows.Peek()))
	}

	connMu.Lock()
	ptyPipe := activeConn
	connMu.Unlock()
	if ptyPipe == nil {
		t.Fatal("expected captured pipeConn")
	}

	actions := sh.chatActionsFor(sess, paneID)
	actions.Send(chatui.SendPayload{Text: "line1\nline2"})
	wantPaste := termback.BracketedPasteStart + "line1\rline2" + termback.BracketedPasteEnd + termback.EnterKey
	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		return strings.Contains(ptyPipe.snapshotWritten(), wantPaste)
	}) {
		t.Fatalf("PTY did not receive bracketed paste %q, got %q", wantPaste, ptyPipe.snapshotWritten())
	}

	beforeStopLen := len(ptyPipe.snapshotWritten())
	actions.Stop()
	wantStop := strings.Join(termback.StopKeySequence("codex"), "")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cur := ptyPipe.snapshotWritten()
		return len(cur) > beforeStopLen && strings.Contains(cur[beforeStopLen:], wantStop)
	}) {
		t.Fatalf("PTY did not receive StopKeySequence %q, got tail %q", wantStop, ptyPipe.snapshotWritten()[beforeStopLen:])
	}

	beforeApproveLen := len(ptyPipe.snapshotWritten())
	actions.ResolvePrompt(chatui.PromptResolution{Decision: "allow"})
	wantApprove := termback.ApprovalAcceptKey("codex")
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		cur := ptyPipe.snapshotWritten()
		return len(cur) > beforeApproveLen && strings.Contains(cur[beforeApproveLen:], wantApprove)
	}) {
		t.Fatalf("PTY did not receive ApprovalAcceptKey %q, got tail %q", wantApprove, ptyPipe.snapshotWritten()[beforeApproveLen:])
	}

	if sh.SetTerminalChatCover(paneID, false) {
		t.Fatal("expected SetTerminalChatCover(false) to return false")
	}
	tt.Frame()
	if sh.paneTermBackFor(paneID) != nil {
		t.Fatal("expected paneTermBack controller removed on cover close")
	}
	if len(sh.ADE().ChatSessionIDs()) != 0 || !sh.ADEDiagnostics().BasicModeClean {
		t.Fatalf("cover close leaked ADE state: ids=%v diag=%+v", sh.ADE().ChatSessionIDs(), sh.ADEDiagnostics())
	}
	assertReactiveClean(t, tt)
}
