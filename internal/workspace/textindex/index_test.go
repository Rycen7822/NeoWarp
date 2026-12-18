package textindex

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeTestFile(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func TestIndexBuildPersistSearchAndIgnore(t *testing.T) {
	ws := t.TempDir()
	cacheDir := t.TempDir()

	writeTestFile(t, ws, ".gitignore", []byte("*.log\nignored_dir/\n!keep.log\n"))
	writeTestFile(t, ws, "main.go", []byte("package main\nfunc HandleNeedle() {}\n"))
	writeTestFile(t, ws, "pkg/util.go", []byte("package pkg\n// another needle here\n"))
	writeTestFile(t, ws, "debug.log", []byte("needle inside ignored log\n"))
	writeTestFile(t, ws, "keep.log", []byte("needle inside unignored keep.log\n"))
	writeTestFile(t, ws, "ignored_dir/secret.txt", []byte("needle inside ignored dir\n"))
	writeTestFile(t, ws, "bin/blob.dat", []byte{0x7f, 'E', 'L', 'F', 0x00, 'n', 'e', 'e', 'd', 'l', 'e'})
	writeTestFile(t, ws, "huge.txt", bytes.Repeat([]byte("needle "), 400))

	idx, err := Open(ws, Options{
		CacheDir:     cacheDir,
		MaxFileBytes: 1024,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	ctx := context.Background()
	stats, err := idx.LoadOrBuild(ctx)
	if err != nil {
		t.Fatalf("LoadOrBuild: %v", err)
	}
	if !stats.Rebuilt || stats.LoadedFromCache || stats.RecoveredCorrupt {
		t.Fatalf("unexpected initial stats: %+v", stats)
	}
	if stats.SkippedBinary != 1 {
		t.Fatalf("expected 1 skipped binary file, got %d", stats.SkippedBinary)
	}
	if stats.SkippedTooLarge != 1 {
		t.Fatalf("expected 1 skipped oversized file, got %d", stats.SkippedTooLarge)
	}
	if stats.SkippedIgnored < 2 {
		t.Fatalf("expected >= 2 ignored entries, got %d", stats.SkippedIgnored)
	}

	res, err := idx.Search(ctx, "Needle", SearchOptions{CaseSensitive: false})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Matches) != 3 {
		t.Fatalf("expected 3 matches, got %d: %+v", len(res.Matches), res.Matches)
	}
	for _, m := range res.Matches {
		if m.Path == "debug.log" || m.Path == "ignored_dir/secret.txt" ||
			m.Path == "bin/blob.dat" || m.Path == "huge.txt" {
			t.Fatalf("unexpected match in excluded file: %+v", m)
		}
	}

	csRes, err := idx.Search(ctx, "Needle", SearchOptions{CaseSensitive: true})
	if err != nil {
		t.Fatalf("Search case-sensitive: %v", err)
	}
	if len(csRes.Matches) != 1 || csRes.Matches[0].Path != "main.go" {
		t.Fatalf("expected 1 match in main.go, got %+v", csRes.Matches)
	}

	idx2, err := Open(ws, Options{CacheDir: cacheDir, MaxFileBytes: 1024})
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	stats2, err := idx2.LoadOrBuild(ctx)
	if err != nil {
		t.Fatalf("LoadOrBuild (cached): %v", err)
	}
	if !stats2.LoadedFromCache || stats2.Rebuilt || stats2.RecoveredCorrupt {
		t.Fatalf("expected clean cache hit, got %+v", stats2)
	}

	shortRes, err := idx2.Search(ctx, "{}", SearchOptions{})
	if err != nil {
		t.Fatalf("short Search: %v", err)
	}
	if len(shortRes.Matches) != 1 || shortRes.Matches[0].Path != "main.go" {
		t.Fatalf("expected 1 short match in main.go, got %+v", shortRes.Matches)
	}
}

func TestCorruptCacheIsSafelyDeletedAndRebuiltOnDemand(t *testing.T) {
	ws := t.TempDir()
	cacheDir := t.TempDir()
	writeTestFile(t, ws, "hello.txt", []byte("alpha beta gamma\n"))

	idx, err := Open(ws, Options{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := idx.LoadOrBuild(context.Background()); err != nil {
		t.Fatalf("initial build: %v", err)
	}

	cases := []struct {
		name    string
		corrupt func(path string) error
	}{
		{
			name: "garbage bytes",
			corrupt: func(p string) error {
				return os.WriteFile(p, []byte("not-a-valid-index"), 0o644)
			},
		},
		{
			name: "truncated file",
			corrupt: func(p string) error {
				raw, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				return os.WriteFile(p, raw[:len(raw)/2], 0o644)
			},
		},
		{
			name: "flipped crc payload byte",
			corrupt: func(p string) error {
				raw, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				raw[len(raw)-1] ^= 0xff
				return os.WriteFile(p, raw, 0o644)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.corrupt(idx.CacheFilePath()); err != nil {
				t.Fatalf("corrupt cache: %v", err)
			}
			freshIdx, err := Open(ws, Options{CacheDir: cacheDir})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			stats, err := freshIdx.LoadOrBuild(context.Background())
			if err != nil {
				t.Fatalf("LoadOrBuild after corruption: %v", err)
			}
			if !stats.RecoveredCorrupt || !stats.Rebuilt {
				t.Fatalf("expected RecoveredCorrupt=true, Rebuilt=true; got %+v", stats)
			}
			res, err := freshIdx.Search(context.Background(), "beta", SearchOptions{})
			if err != nil {
				t.Fatalf("Search after recovery: %v", err)
			}
			if len(res.Matches) != 1 || res.Matches[0].Path != "hello.txt" {
				t.Fatalf("unexpected matches after recovery: %+v", res.Matches)
			}
		})
	}
}

func TestVerifyFreshRebuildsOnFileMutationAndConcurrentSearchIsRaceFree(t *testing.T) {
	ws := t.TempDir()
	cacheDir := t.TempDir()
	writeTestFile(t, ws, "a.txt", []byte("initial token value\n"))

	goroutinesBefore := runtime.NumGoroutine()

	idx, err := Open(ws, Options{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	if _, err := idx.LoadOrBuild(ctx); err != nil {
		t.Fatalf("LoadOrBuild: %v", err)
	}

	time.Sleep(15 * time.Millisecond)
	writeTestFile(t, ws, "a.txt", []byte("updated fresh_marker value\n"))

	res, err := idx.Search(ctx, "fresh_marker", SearchOptions{VerifyFresh: true})
	if err != nil {
		t.Fatalf("Search VerifyFresh: %v", err)
	}
	if !res.Stats.Rebuilt {
		t.Fatalf("expected VerifyFresh rebuild, got stats %+v", res.Stats)
	}
	if len(res.Matches) != 1 || !strings.Contains(res.Matches[0].LineText, "fresh_marker") {
		t.Fatalf("expected fresh_marker match, got %+v", res.Matches)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := idx.Search(ctx, "fresh_marker", SearchOptions{})
			if err != nil {
				t.Errorf("concurrent Search: %v", err)
				return
			}
			if len(r.Matches) != 1 {
				t.Errorf("expected 1 match, got %d", len(r.Matches))
			}
		}()
	}
	wg.Wait()

	if after := runtime.NumGoroutine(); after > goroutinesBefore+1 {
		t.Fatalf("unexpected lingering goroutines: before=%d after=%d", goroutinesBefore, after)
	}
}

func TestGitIgnoreEscapedBangIsLiteral(t *testing.T) {
	ws := t.TempDir()
	cacheDir := t.TempDir()

	writeTestFile(t, ws, ".gitignore", []byte("*.txt\n\\!literal.txt\n!kept.txt\n"))
	writeTestFile(t, ws, "literal.txt", []byte("escaped_bang_token in literal\n"))
	writeTestFile(t, ws, "!literal.txt", []byte("escaped_bang_token in bangfile\n"))
	writeTestFile(t, ws, "kept.txt", []byte("escaped_bang_token in kept\n"))

	idx, err := Open(ws, Options{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	res, err := idx.Search(context.Background(), "escaped_bang_token", SearchOptions{})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Matches) != 1 || res.Matches[0].Path != "kept.txt" {
		t.Fatalf("expected only kept.txt to match, got %+v", res.Matches)
	}
}

func TestIgnoreMatcherDirRuleMatchesChildren(t *testing.T) {
	m := &IgnoreMatcher{}
	m.ParseLines("", "ignored/\n")
	if !m.Match("ignored", true) {
		t.Fatal("expected ignored/ to match directory")
	}
	if !m.Match("ignored/file.txt", false) {
		t.Fatal("expected ignored/ to match child file")
	}
	if !m.Match("a/ignored/sub/file.txt", false) {
		t.Fatal("expected ignored/ to match nested child file")
	}
	if m.Match("ignored", false) {
		t.Fatal("expected ignored/ not to match regular file named ignored")
	}
}

func TestLoadOrBuildCacheFreshWhenOverMaxIndexedFiles(t *testing.T) {
	ws := t.TempDir()
	cacheDir := t.TempDir()
	for _, name := range []string{"f1.txt", "f2.txt", "f3.txt", "f4.txt", "f5.txt", "f6.txt"} {
		writeTestFile(t, ws, name, []byte("alpha_token "+name+"\n"))
	}

	ctx := context.Background()
	idx, err := Open(ws, Options{CacheDir: cacheDir, MaxIndexedFiles: 4})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	s1, err := idx.LoadOrBuild(ctx)
	if err != nil || !s1.Rebuilt || s1.IndexedFiles != 4 {
		t.Fatalf("initial build = (%+v, %v), want rebuilt 4 files", s1, err)
	}

	idx2, err := Open(ws, Options{CacheDir: cacheDir, MaxIndexedFiles: 4})
	if err != nil {
		t.Fatalf("Open2: %v", err)
	}
	s2, err := idx2.LoadOrBuild(ctx)
	if err != nil || !s2.LoadedFromCache || s2.Rebuilt {
		t.Fatalf("unchanged over-limit reload = (%+v, %v), want cache hit", s2, err)
	}

	idx3, err := Open(ws, Options{CacheDir: cacheDir, MaxIndexedFiles: 5})
	if err != nil {
		t.Fatalf("Open3: %v", err)
	}
	s3, err := idx3.LoadOrBuild(ctx)
	if err != nil || !s3.Rebuilt || s3.RecoveredCorrupt || s3.IndexedFiles != 5 {
		t.Fatalf("options-changed reload = (%+v, %v), want clean rebuild of 5 files", s3, err)
	}
}
