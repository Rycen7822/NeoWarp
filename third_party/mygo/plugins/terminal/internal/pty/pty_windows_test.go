package pty

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/wait"
)

func bundledConPTYDLL(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		cand := filepath.Join(dir, "assets", "windows", "x64", "conpty.dll")
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// TestConPTYClearScreen verifies the safe ConPTY ClearScreen contract:
//   - System kernel32.dll returns errors.ErrUnsupported (no undocumented HPCON
//     pointer dereference).
//   - Bundled MIT conpty.dll invokes official ConptyClearPseudoConsole(hpcon, 1)
//     so after clearing a PowerShell screen whose prompt sat on the last row,
//     PSReadLine's next redraw targets row 1 (\x1b[1;<col>H) instead of jumping
//     back to the old bottom row.
func TestConPTYClearScreen(t *testing.T) {
	t.Run("Kernel32ReturnsErrUnsupported", func(t *testing.T) {
		t.Setenv(ConPTYEnvVar, "")
		prev := ConPTYDLL()
		SetConPTYDLL("")
		t.Cleanup(func() { SetConPTYDLL(prev) })

		cmd := os.Getenv("COMSPEC")
		if cmd == "" {
			cmd = "cmd.exe"
		}
		p, err := Start(Options{Path: cmd, Args: []string{"cmd", "/c", "ping -n 3 127.0.0.1 >nul"}, Cols: 80, Rows: 10})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = p.Kill()
			_ = p.Close()
		})
		if p.IsBundledConPTY() {
			t.Fatalf("expected system kernel32.dll fallback when unconfigured, got %s", p.Backend())
		}
		if p.SupportsClearScreen() {
			t.Fatal("kernel32.dll unexpectedly reports SupportsClearScreen=true")
		}
		if err := p.ClearScreen(); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("kernel32 ClearScreen() = %v, want errors.ErrUnsupported", err)
		}
	})

	t.Run("BundledConPTYRepaintsOnRowOne", func(t *testing.T) {
		if windowsBuild() < 26100 {
			t.Skip("ClearScreen test expects Windows 11 24H2+")
		}
		dll := bundledConPTYDLL(t)
		if dll == "" {
			t.Skip("bundled assets/windows/x64/conpty.dll not found")
		}
		shell, err := exec.LookPath("pwsh")
		if err != nil {
			if shell, err = exec.LookPath("powershell"); err != nil {
				t.Skip("no PowerShell")
			}
		}
		p, err := StartWithConPTY(Options{
			Path: shell,
			Args: []string{"pwsh", "-NoLogo", "-NoProfile"},
			Dir:  t.TempDir(),
			Cols: 80,
			Rows: 10,
		}, dll)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = p.Kill()
			_ = p.Close()
		})
		if !p.IsBundledConPTY() || !p.SupportsClearScreen() {
			t.Fatalf("expected bundled conpty.dll with official ClearPseudoConsole, got backend=%s", p.Backend())
		}

		var mu sync.Mutex
		var out bytes.Buffer
		var da1Once sync.Once
		go func() {
			buf := make([]byte, 4096)
			for {
				n, rerr := p.Read(buf)
				if n > 0 {
					chunk := buf[:n]
					mu.Lock()
					out.Write(chunk)
					mu.Unlock()
					// Answer OpenConsole.exe DA1 query promptly so startup does not wait 3s.
					if bytes.Contains(chunk, []byte("\x1b[c")) {
						da1Once.Do(func() { _, _ = p.Write([]byte("\x1b[?62;c")) })
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		since := func(n int) string {
			mu.Lock()
			defer mu.Unlock()
			return out.String()[n:]
		}
		length := func() int {
			mu.Lock()
			defer mu.Unlock()
			return out.Len()
		}

		hasPrompt := func(s string) bool {
			i := strings.Index(s, "PS ")
			return i >= 0 && strings.Contains(s[i:], "> ")
		}

		wait.Until(t, "the prompt", func() bool { return hasPrompt(since(0)) })
		n := length()
		if _, err := p.Write([]byte("1..20\r")); err != nil {
			t.Fatal(err)
		}
		// The numbers, then the full prompt again on the bottom row (row 10).
		wait.Until(t, "the numbers and the prompt", func() bool {
			s := since(n)
			i := strings.Index(s, "20")
			return i >= 0 && hasPrompt(s[i:])
		})

		n = length()
		if err := p.ClearScreen(); err != nil {
			t.Fatalf("bundled ClearScreen() failed: %v", err)
		}
		// ConptyClearPseudoConsole writes PTY_SIGNAL_CLEAR_WINDOW on the async
		// ConPTY signal pipe; yield briefly so OpenConsole.exe processes the
		// signal before the next keystroke arrives on the input pipe.
		time.Sleep(150 * time.Millisecond)

		// Modern OpenConsole.exe passthrough updates the console cursor row to
		// row 1 without redundant repaint churn; running a command proves BOTH
		// PSReadLine redraws on row 1 (\x1b[1;<col>H) and PowerShell's console
		// CursorTop moved from row 9 (bottom) to row 1 (top + newline).
		if _, err := p.Write([]byte("echo TOP=$([Console]::CursorTop)\r")); err != nil {
			t.Fatal(err)
		}
		top := regexp.MustCompile(`\x1b\[1;\d+H`)
		wait.Until(t, "prompt redrawn on row 1 and TOP=1", func() bool {
			s := since(n)
			return top.MatchString(s) && strings.Contains(s, "TOP=1")
		})
	})
}
