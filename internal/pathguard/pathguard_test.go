package pathguard

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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
