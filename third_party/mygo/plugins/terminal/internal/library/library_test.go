package library

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFindWithOptionsExplicitAndEnv(t *testing.T) {
	dir := t.TempDir()
	name, err := DefaultLibraryName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("unsupported test platform: %v", err)
	}
	explicitFile := filepath.Join(dir, "explicit-"+name)
	envFile := filepath.Join(dir, "env-"+name)
	if err := os.WriteFile(explicitFile, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(DefaultEnvVar, envFile)

	got, err := FindWithOptions(nil, FindOptions{ExplicitPath: explicitFile, SkipCache: true})
	if err != nil {
		t.Fatalf("ExplicitPath failed: %v", err)
	}
	if got != explicitFile {
		t.Fatalf("got %q, want %q", got, explicitFile)
	}

	// Missing explicit path must fail strictly instead of falling back to env.
	missing := filepath.Join(dir, "does-not-exist-"+name)
	_, err = FindWithOptions(nil, FindOptions{ExplicitPath: missing, SkipCache: true})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing explicit path err = %v, want ErrNotFound", err)
	}

	// Empty explicit path falls through to MYGO_GHOSTTY_VT.
	got, err = FindWithOptions(nil, FindOptions{SkipCache: true})
	if err != nil {
		t.Fatalf("MYGO_GHOSTTY_VT failed: %v", err)
	}
	if got != envFile {
		t.Fatalf("got %q, want %q", got, envFile)
	}

	// Missing MYGO_GHOSTTY_VT target fails strictly without auto-download.
	t.Setenv(DefaultEnvVar, missing)
	_, err = FindWithOptions(nil, FindOptions{SkipCache: true})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing env path err = %v, want ErrNotFound", err)
	}
}

func TestFindDoesNotSearchCWDOrAutoDownload(t *testing.T) {
	name, err := DefaultLibraryName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("unsupported test platform: %v", err)
	}

	cwdDir := t.TempDir()
	cwdFile := filepath.Join(cwdDir, name)
	if err := os.WriteFile(cwdFile, []byte("cwd-rogue"), 0o600); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(cwdDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	t.Setenv(DefaultEnvVar, "")

	// Relative resource dir "." must also be ignored; cwd file must NOT be picked.
	_, err = FindWithOptions(nil, FindOptions{
		ResourceDirs: []string{"."},
		SkipCache:    true,
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound (must not search cwd or auto-download), got: %v", err)
	}
	if !strings.Contains(err.Error(), "automatic download is disabled") {
		t.Fatalf("expected clear no-download message, got: %v", err)
	}

	// Explicit absolute ResourceDirs is honored.
	resDir := t.TempDir()
	resFile := filepath.Join(resDir, name)
	if err := os.WriteFile(resFile, []byte("resource-ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := FindWithOptions(nil, FindOptions{
		ResourceDirs: []string{resDir},
		SkipCache:    true,
	})
	if err != nil {
		t.Fatalf("ResourceDirs lookup failed: %v", err)
	}
	if got != resFile {
		t.Fatalf("got %q, want %q", got, resFile)
	}
}
