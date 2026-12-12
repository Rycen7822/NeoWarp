package ci_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func runTool(t *testing.T, dir, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func TestCheckLineLengthScript(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "ci", "check_line_length.go")

	out, err := runTool(t, root, "go", "run", script)
	if err != nil {
		t.Fatalf("expected repo line-length check to pass: %v\n%s", err, out)
	}

	tmp := t.TempDir()
	okFile := filepath.Join(tmp, "ok.go")
	badFile := filepath.Join(tmp, "bad.go")
	line150 := "// " + strings.Repeat("a", 147) + "\n"
	line151 := "// " + strings.Repeat("b", 148) + "\n"
	if err := os.WriteFile(okFile, []byte("package p\n"+line150), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badFile, []byte("package p\n"+line151), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, err := runTool(t, root, "go", "run", script, "-files", okFile); err != nil {
		t.Fatalf("150-char line must pass: %v\n%s", err, out)
	}
	out, err = runTool(t, root, "go", "run", script, "-files", badFile)
	if err == nil {
		t.Fatalf("151-char line must fail, got PASS:\n%s", out)
	}
	if !strings.Contains(out, "length 151 > 150") {
		t.Fatalf("unexpected failure message:\n%s", out)
	}
}

func TestCheckLineLengthVendorDiff(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "ci", "check_line_length.go")

	repo := t.TempDir()
	mustGit := func(args ...string) {
		t.Helper()
		out, err := runTool(t, repo, "git", args...)
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	mustGit("init")
	mustGit("config", "user.name", "CI Test")
	mustGit("config", "user.email", "ci@example.com")
	mustGit("config", "commit.gpgsign", "false")

	vendorDir := filepath.Join(repo, "third_party", "mygo", "plugins", "terminal")
	if err := os.MkdirAll(vendorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	upstreamFile := filepath.Join(vendorDir, "upstream.go")
	longUpstream := "// " + strings.Repeat("u", 170) + "\n"
	baseContent := "package terminal\n\n" + longUpstream + "func keep() {}\n"
	if err := os.WriteFile(upstreamFile, []byte(baseContent), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", ".")
	mustGit("commit", "-m", "vendor(mygo): import pinned baseline")

	// Touching a short line must not fail on untouched upstream long line.
	patchedOK := baseContent + "func shortPatch() {}\n"
	if err := os.WriteFile(upstreamFile, []byte(patchedOK), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runTool(t, root, "go", "run", script, "-root", repo); err != nil {
		t.Fatalf("short patch in vendor file must pass: %v\n%s", err, out)
	}

	// Adding a >150-char line inside third_party/mygo/ must fail.
	patchedBad := patchedOK + "// " + strings.Repeat("x", 155) + "\n"
	if err := os.WriteFile(upstreamFile, []byte(patchedBad), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runTool(t, root, "go", "run", script, "-root", repo)
	if err == nil {
		t.Fatalf("long modified line in vendor file must fail:\n%s", out)
	}
	if !strings.Contains(out, "upstream.go:6: line length 158 > 150") {
		t.Fatalf("unexpected vendor diff error:\n%s", out)
	}
}

func TestCheckGhosttyManifestScript(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "ci", "check_ghostty_manifest.go")

	out, err := runTool(t, root, "go", "run", script)
	if err != nil {
		t.Fatalf("expected repo ghostty manifest check to pass: %v\n%s", err, out)
	}

	upstreamSrc := filepath.Join(root, "third_party", "mygo", "UPSTREAM.json")
	manifestSrc := filepath.Join(
		root, "third_party", "mygo", "plugins", "terminal", "mygo-plugin.json",
	)
	rawPlugin, err := os.ReadFile(manifestSrc)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]any
	if err := json.Unmarshal(rawPlugin, &doc); err != nil {
		t.Fatal(err)
	}
	libs := doc["libraries"].([]any)
	lib0 := libs[0].(map[string]any)
	files := lib0["files"].(map[string]any)
	win := files["windows-amd64"].(map[string]any)
	win["sha256"] = strings.Repeat("0", 64)

	badManifest := filepath.Join(t.TempDir(), "mygo-plugin.json")
	mutated, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badManifest, mutated, 0o644); err != nil {
		t.Fatal(err)
	}

	out, err = runTool(
		t, root, "go", "run", script,
		"-upstream", upstreamSrc, "-manifest", badManifest,
	)
	if err == nil {
		t.Fatalf("drifted ghostty sha256 must fail:\n%s", out)
	}
	if !strings.Contains(out, "windows-amd64 sha256 mismatch") {
		t.Fatalf("unexpected manifest failure output:\n%s", out)
	}
}

func TestCheckNoWebViewScriptNegativeAndPositive(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()

	if runtime.GOOS == "windows" {
		ps := "powershell"
		if _, err := exec.LookPath("pwsh"); err == nil {
			ps = "pwsh"
		}
		script := filepath.Join(root, "scripts", "ci", "check_no_webview.ps1")

		cleanBin := filepath.Join(tmp, "neowarp.exe")
		if out, err := runTool(
			t, root, "go", "build", "-tags", "mygo_nowebview,mygo_noinspector",
			"-o", cleanBin, "./cmd/neowarp",
		); err != nil {
			t.Fatalf("build neowarp.exe: %v\n%s", err, out)
		}
		out, err := runTool(
			t, root, ps, "-NoProfile", "-ExecutionPolicy", "Bypass",
			"-File", script, "-BinaryPath", cleanBin,
		)
		if err != nil {
			t.Fatalf("clean neowarp.exe must pass check_no_webview.ps1: %v\n%s", err, out)
		}

		// Negative 1: binary embedding WebView2Loader string must fail.
		badBin := filepath.Join(tmp, "bad.exe")
		cleanBytes, err := os.ReadFile(cleanBin)
		if err != nil {
			t.Fatal(err)
		}
		badBytes := append(cleanBytes, []byte("\x00WebView2Loader.dll\x00")...)
		if err := os.WriteFile(badBin, badBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		out, err = runTool(
			t, root, ps, "-NoProfile", "-ExecutionPolicy", "Bypass",
			"-File", script, "-BinaryPath", badBin,
		)
		if err == nil {
			t.Fatalf("binary with WebView2Loader must fail:\n%s", out)
		}
		if !strings.Contains(out, "WebView2Loader") {
			t.Fatalf("expected WebView2Loader violation, got:\n%s", out)
		}

		// Negative 2: runtime module list with msedgewebview2 must fail.
		badMods := filepath.Join(tmp, "modules.txt")
		if err := os.WriteFile(badMods, []byte("kernel32.dll\nmsedgewebview2.exe\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err = runTool(
			t, root, ps, "-NoProfile", "-ExecutionPolicy", "Bypass",
			"-File", script, "-BinaryPath", cleanBin, "-ModulesFile", badMods,
		)
		if err == nil {
			t.Fatalf("modules file with msedgewebview2 must fail:\n%s", out)
		}
		if !strings.Contains(out, "msedgewebview2") {
			t.Fatalf("expected msedgewebview2 violation, got:\n%s", out)
		}
		return
	}

	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		script := filepath.Join(root, "scripts", "ci", "check_no_webview_unix.sh")
		cleanBin := filepath.Join(tmp, "neowarp")
		if out, err := runTool(
			t, root, "go", "build", "-tags", "mygo_nowebview,mygo_noinspector",
			"-o", cleanBin, "./cmd/neowarp",
		); err != nil {
			t.Fatalf("build neowarp: %v\n%s", err, out)
		}
		out, err := runTool(t, root, "bash", script, cleanBin)
		if err != nil {
			t.Fatalf("clean neowarp must pass check_no_webview_unix.sh: %v\n%s", err, out)
		}

		if runtime.GOOS == "linux" {
			// Guard against false positive on Go's benign internal/linux.libWebKit symtab symbol.
			symBin := filepath.Join(tmp, "neowarp-sym")
			cleanBytes, err := os.ReadFile(cleanBin)
			if err != nil {
				t.Fatal(err)
			}
			symBytes := append(cleanBytes, []byte("\x00github.com/egoist/mygo/internal/linux.libWebKit\x00")...)
			if err := os.WriteFile(symBin, symBytes, 0o755); err != nil {
				t.Fatal(err)
			}
			if out, err := runTool(t, root, "bash", script, symBin); err != nil {
				t.Fatalf("benign internal/linux.libWebKit symbol must not fail:\n%s", out)
			}
		}

		badBin := filepath.Join(tmp, "neowarp-bad")
		cleanBytes, err := os.ReadFile(cleanBin)
		if err != nil {
			t.Fatal(err)
		}
		token := "libwebkitgtk-6.0.so.4"
		if runtime.GOOS == "darwin" {
			token = "/System/Library/Frameworks/WebKit.framework/WebKit"
		}
		badBytes := append(cleanBytes, []byte("\x00"+token+"\x00")...)
		if err := os.WriteFile(badBin, badBytes, 0o755); err != nil {
			t.Fatal(err)
		}
		out, err = runTool(t, root, "bash", script, badBin)
		if err == nil {
			t.Fatalf("binary with %s must fail:\n%s", token, out)
		}
	}
}

func TestCheckNoWebViewUnixLinuxPattern(t *testing.T) {
	root := repoRoot(t)
	scriptPath := filepath.Join(root, "scripts", "ci", "check_no_webview_unix.sh")
	raw, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	reExtract := regexp.MustCompile(`scan_binary_strings '([^']+)' 'Linux WebKitGTK'`)
	m := reExtract.FindSubmatch(raw)
	if len(m) != 2 {
		t.Fatalf("could not locate Linux scan_binary_strings pattern in %s", scriptPath)
	}
	pat := regexp.MustCompile("(?i)" + string(m[1]))

	benign := []string{
		"github.com/egoist/mygo/internal/linux.libWebKit",
		"internal/linux.libWebKit",
	}
	for _, s := range benign {
		if pat.MatchString(s) {
			t.Errorf("Linux binary string pattern false-positived on benign symbol %q", s)
		}
	}

	forbidden := []string{
		"libwebkitgtk-6.0.so.4",
		"libwebkit2gtk-4.1.so.0",
		"libwebkitgtk-6.0-4",
		"libwebkit-1.0.so.2",
		"libjavascriptcoregtk-6.0.so.1",
		"webkit2gtk",
	}
	for _, s := range forbidden {
		if !pat.MatchString(s) {
			t.Errorf("Linux binary string pattern missed forbidden library %q", s)
		}
	}
}
