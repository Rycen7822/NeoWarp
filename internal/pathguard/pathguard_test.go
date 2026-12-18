package pathguard

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestIsStrictlyWithinRootGuards(t *testing.T) {
	root := t.TempDir()
	if !IsStrictlyWithinRoot(root, filepath.Join(root, "sub", "file.txt")) {
		t.Fatal("expected normal child to be strictly within root")
	}
	if !IsStrictlyWithinRoot(root, filepath.Join(root, ".gitignore")) {
		t.Fatal("expected dotfile to be strictly within root")
	}
	if IsStrictlyWithinRoot(root, root) {
		t.Fatal("expected equal root to be rejected")
	}
	if IsStrictlyWithinRoot(root, filepath.Join(root, "..", "escape.txt")) {
		t.Fatal("expected parent traversal to be rejected")
	}
	for _, bad := range []string{
		filepath.Join(root, "sub\x00evil"),
		filepath.Join(root, "sub\revil"),
		filepath.Join(root, "sub\nevil"),
		"",
	} {
		if IsStrictlyWithinRoot(root, bad) {
			t.Fatalf("expected invalid/control candidate %q to be rejected", bad)
		}
	}
	if runtime.GOOS == "windows" {
		winRejected := []string{
			root + `\ `,
			root + `\sub.`,
			root + `\sub `,
			root + `\.. \secret.txt`,
			root + `\.. \..\secret.txt`,
			`\\?\` + filepath.Join(filepath.Dir(root), "outside.txt"),
		}
		for _, cand := range winRejected {
			if IsStrictlyWithinRoot(root, cand) {
				t.Fatalf("expected Windows candidate %q to be rejected", cand)
			}
		}
		extRoot := `\\?\` + root
		child := filepath.Join(root, "src", "a.go")
		if !IsStrictlyWithinRoot(extRoot, child) {
			t.Fatalf("expected extended root %q to accept child %q", extRoot, child)
		}
		if !IsStrictlyWithinRoot(root, `\\?\`+child) {
			t.Fatalf("expected normal root %q to accept extended child", root)
		}
		if !IsStrictlyWithinRoot(`\\?\UNC\server\share\repo`, `\\server\share\repo\sub\a.go`) {
			t.Fatal("expected extended UNC root to accept matching UNC child")
		}
		if !IsStrictlyWithinRoot(`\\?\wsl.localhost\Ubuntu\repo`, `\\wsl.localhost\Ubuntu\repo\sub\a.go`) {
			t.Fatal("expected extended WSL root to accept matching WSL child")
		}
		if !IsStrictlyWithinRoot(`\\.\`+root, child) {
			t.Fatal("expected device-prefix root to accept matching child")
		}
	}
}

func TestWriteFileAtomicConcurrentReadWrite(t *testing.T) {
	target := filepath.Join(t.TempDir(), "state.json")
	if err := WriteFileAtomic(target, []byte(`{"v":0}`), 0o600); err != nil {
		t.Fatalf("initial WriteFileAtomic: %v", err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				payload := fmt.Sprintf(`{"w":%d,"i":%d,"pad":"%s"}`, id, i, strings.Repeat("x", 64))
				if err := WriteFileAtomic(target, []byte(payload), 0o600); err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				data, err := os.ReadFile(target)
				if err != nil {
					continue
				}
				if !strings.HasPrefix(string(data), "{") || !strings.HasSuffix(string(data), "}") {
					errCh <- fmt.Errorf("torn read: %q", string(data))
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent WriteFileAtomic failed: %v", err)
	}
}

func TestIsWindowsReservedNameAndStripWinExtendedPrefix(t *testing.T) {
	for _, r := range []string{"con", "PRN", "aux.md", "Nul.txt", "COM1", "com9.log", "lpt1", "LPT9", "con .txt"} {
		if !IsWindowsReservedName(r) {
			t.Fatalf("IsWindowsReservedName(%q) = false, want true", r)
		}
	}
	for _, ok := range []string{"", "con-bot", "com10", "lpt0", "nul-helper", "readme.md"} {
		if IsWindowsReservedName(ok) {
			t.Fatalf("IsWindowsReservedName(%q) = true, want false", ok)
		}
	}
	stripCases := [][2]string{
		{`\\?\C:\dev\repo`, `C:\dev\repo`},
		{`\\.\D:\a\b`, `D:\a\b`},
		{`\\?/C:/Users/me/repo`, `C:/Users/me/repo`},
		{`\\?\UNC\server\share\dir`, `\\server\share\dir`},
		{`\\.\unc\wsl$\Ubuntu\home\me`, `\\wsl$\Ubuntu\home\me`},
		{`//?/UNC/wsl.localhost/Ubuntu/home`, `\\wsl.localhost/Ubuntu/home`},
		{`\\?/UNC/wsl.localhost/Ubuntu/home`, `\\wsl.localhost/Ubuntu/home`},
		{`\\?\wsl.localhost\Ubuntu\home\me`, `\\wsl.localhost\Ubuntu\home\me`},
		{`\\.\wsl$\Ubuntu\home\me`, `\\wsl$\Ubuntu\home\me`},
		{`\\.\pipe\neowarp-ipc`, `\\.\pipe\neowarp-ipc`},
		{`\\?\Volume{1234}\file`, `\\?\Volume{1234}\file`},
		{`C:\dev\repo`, `C:\dev\repo`},
	}
	for _, tc := range stripCases {
		if got := StripWinExtendedPrefix(tc[0]); got != tc[1] {
			t.Fatalf("StripWinExtendedPrefix(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
	if !HasWinExtendedPrefix(`\\.\pipe\demo`) || !HasWinExtendedPrefix(`//?/C:/a`) || HasWinExtendedPrefix(`\\server\share`) {
		t.Fatal("HasWinExtendedPrefix classification mismatch")
	}
}

func TestLockPathSerializesAndReclaims(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "state.json")
	aliases := []string{target, filepath.Join(dir, ".", "state.json")}
	if runtime.GOOS == "windows" {
		aliases = append(aliases, strings.ToUpper(target), `\\?\`+target)
	}
	var active, maxActive int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(lockTarget string) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				unlock := LockPath(lockTarget)
				if cur := atomic.AddInt32(&active, 1); cur > atomic.LoadInt32(&maxActive) {
					atomic.StoreInt32(&maxActive, cur)
				}
				atomic.AddInt32(&active, -1)
				unlock()
				unlock()
			}
		}(aliases[i%len(aliases)])
	}
	wg.Wait()
	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Fatalf("LockPath allowed %d concurrent holders, want 1", got)
	}
	pathLocksMu.Lock()
	remaining := len(pathLocks)
	pathLocksMu.Unlock()
	if remaining != 0 {
		t.Fatalf("pathLocks retained %d idle entries after unlock, want 0", remaining)
	}
}

func TestRenameAtomicReplacesTarget(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "dst.txt")
	if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
		t.Fatalf("seed dst: %v", err)
	}
	src := filepath.Join(dir, "src.txt")
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatalf("seed src: %v", err)
	}
	if err := RenameAtomic(src, dst); err != nil {
		t.Fatalf("RenameAtomic: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "new" {
		t.Fatalf("dst = (%q, %v), want %q", string(got), err, "new")
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("src still exists after RenameAtomic: err=%v", err)
	}
}
