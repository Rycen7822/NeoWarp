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

	patchedOK := baseContent + "func shortPatch() {}\n"
	if err := os.WriteFile(upstreamFile, []byte(patchedOK), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runTool(t, root, "go", "run", script, "-root", repo); err != nil {
		t.Fatalf("short patch in vendor file must pass: %v\n%s", err, out)
	}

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

func TestCheckCommentsScript(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "ci", "check_comments.go")

	if out, err := runTool(t, root, "go", "run", script); err != nil {
		t.Fatalf("expected repo comment check to pass: %v\n%s", err, out)
	}

	tmp := t.TempDir()
	okGo := filepath.Join(tmp, "ok.go")
	okTS := filepath.Join(tmp, "ok.ts")
	badGo := filepath.Join(tmp, "bad.go")
	badTS := filepath.Join(tmp, "bad.ts")
	badTSIgnore := filepath.Join(tmp, "bad_ts_ignore.ts")

	goOKSrc := "//go:build !ignore\n\n// Package ok documents its public API.\n" +
		"package ok\n\n// Exported documents an API contract.\nfunc Exported() {}\n"
	tsOKSrc := "/** Public API contract doc. */\n" +
		"export const u = \"https://example.com/a//b\";\n" +
		"export const r = /https?:\\/\\//;\n// prettier-ignore\nexport const x = 1;\n"
	goBadSrc := "package bad\n\nfunc f() {\n\t// step 1: compute value\n\t_ = 1\n}\n"
	tsBadSrc := "// eslint-disable-next-line no-console\nexport const y = 2;\n"
	tsBadIgnoreSrc := "/** @ts-expect-error bypass */\nexport const z = 3;\n"

	for path, src := range map[string]string{
		okGo: goOKSrc, okTS: tsOKSrc, badGo: goBadSrc, badTS: tsBadSrc, badTSIgnore: tsBadIgnoreSrc,
	} {
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if out, err := runTool(t, root, "go", "run", script, "-files", okGo+","+okTS); err != nil {
		t.Fatalf("protected Go/TS comments and URL/regex literals must pass: %v\n%s", err, out)
	}
	if out, err := runTool(t, root, "go", "run", script, "-files", badGo); err == nil {
		t.Fatalf("non-exempt narration comment must fail, got PASS:\n%s", out)
	}
	if out, err := runTool(t, root, "go", "run", script, "-files", badTS); err == nil {
		t.Fatalf("forbidden lint suppression must fail, got PASS:\n%s", out)
	}
	if out, err := runTool(t, root, "go", "run", script, "-files", badTSIgnore); err == nil {
		t.Fatalf("forbidden @ts-expect-error suppression must fail, got PASS:\n%s", out)
	}
}

func buildCheckCommentsBin(t *testing.T, root string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "check_comments")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	script := filepath.Join(root, "scripts", "ci", "check_comments.go")
	if out, err := runTool(t, root, "go", "build", "-o", bin, script); err != nil {
		t.Fatalf("build check_comments: %v\n%s", err, out)
	}
	return bin
}

func TestCheckCommentsBaselineIntegrity(t *testing.T) {
	root := repoRoot(t)
	bin := buildCheckCommentsBin(t, root)
	repo := t.TempDir()

	mustGit := func(args ...string) {
		t.Helper()
		if out, err := runTool(t, repo, "git", args...); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	mustGit("init")
	mustGit("config", "user.name", "CI Test")
	mustGit("config", "user.email", "ci@example.com")
	mustGit("config", "commit.gpgsign", "false")

	keepGo := "package p\n\nfunc f() {\n\t// external OS quirk\n\t_ = 1\n}\n"
	bootSh := "# shellcheck shell=bash\n# shellcheck disable=SC2178\nPROMPT_COMMAND=x\n"
	if err := os.WriteFile(filepath.Join(repo, "keep.go"), []byte(keepGo), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "boot.sh"), []byte(bootSh), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", ".")
	mustGit("commit", "-m", "fixture")

	writeBase := func(name string, content string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	validBase := writeBase("valid.json", `{"schema_version":1,"total":2,"files":{"boot.sh":1,"keep.go":1}}`)
	if out, err := runTool(t, root, bin, "-root", repo, "-baseline", validBase); err != nil {
		t.Fatalf("valid baseline must pass: %v\n%s", err, out)
	}

	staleBase := writeBase("stale.json", `{"schema_version":1,"total":3,"files":{"boot.sh":1,"deleted.go":1,"keep.go":1}}`)
	out, err := runTool(t, root, bin, "-root", repo, "-baseline", staleBase)
	if err == nil || !strings.Contains(out, "stale baseline entry") {
		t.Fatalf("stale baseline entry must fail, err=%v\n%s", err, out)
	}

	mismatchBase := writeBase("mismatch.json", `{"schema_version":1,"total":9,"files":{"boot.sh":1,"keep.go":1}}`)
	out, err = runTool(t, root, bin, "-root", repo, "-baseline", mismatchBase)
	if err == nil || !strings.Contains(out, "baseline total mismatch") {
		t.Fatalf("baseline total mismatch must fail, err=%v\n%s", err, out)
	}

	zeroBase := writeBase("zero.json", `{"schema_version":1,"total":1,"files":{"boot.sh":1,"keep.go":0}}`)
	out, err = runTool(t, root, bin, "-root", repo, "-baseline", zeroBase)
	if err == nil || !strings.Contains(out, "invalid baseline count 0") {
		t.Fatalf("non-positive baseline count must fail, err=%v\n%s", err, out)
	}

	extraBoot := bootSh + "# shellcheck disable=SC2178\nPROMPT_COMMAND=y\n"
	if err := os.WriteFile(filepath.Join(repo, "boot.sh"), []byte(extraBoot), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runTool(t, root, bin, "-root", repo, "-baseline", validBase)
	if err == nil || !strings.Contains(out, "non-exempt comments increased") {
		t.Fatalf("adding ratcheted shellcheck directive above baseline must fail, err=%v\n%s", err, out)
	}
}

func TestCheckCommentsScriptLanguages(t *testing.T) {
	root := repoRoot(t)
	bin := buildCheckCommentsBin(t, root)
	tmp := t.TempDir()

	writeTmp := func(name, src string) string {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	okSh := writeTmp("ok.sh", "#!/usr/bin/env bash\n"+
		"# CLI contract header right after shebang.\n"+
		"# shellcheck shell=bash\n"+
		"len=${#str}\n"+
		"if [[ $# -gt 0 ]]; then\n"+
		"  a=\"#quoted\" b='#single' c=https://example.com/#frag\n"+
		"fi\n")
	okFish := writeTmp("ok.fish", "set x (string replace -a '#' '%23' -- \"$p\")\n")
	okPS1 := writeTmp("ok.ps1", "<#\n.SYNOPSIS\nCLI contract doc.\n#>\n"+
		"#requires -Version 5.1\n"+
		"$a = '#quoted'\n$b = \"https://example.com/#frag\"\n")
	okMJS := writeTmp("ok.mjs", "/** Public helper. */\nexport const u = \"https://example.com/a//b\";\n")
	okISS := writeTmp("ok.iss", "; See docs/adr/0007-runtime-isolation-and-coexistence-boundaries.md.\n"+
		"#define MyApp \"NeoWarp\"\n"+
		"[Registry]\n"+
		"Root: HKCU; Subkey: \"SOFTWARE\\NeoWarpADE\"; Flags: uninsdeletekey\n")

	okFiles := strings.Join([]string{okSh, okFish, okPS1, okMJS, okISS}, ",")
	if out, err := runTool(t, root, bin, "-files", okFiles); err != nil {
		t.Fatalf("clean script files must pass: %v\n%s", err, out)
	}

	cases := []struct {
		name string
		file string
		want string
	}{
		{
			name: "sh narration",
			file: writeTmp("bad_narr.sh", "#!/usr/bin/env bash\nset -e\n# step one\necho ok\n"),
			want: "non-exempt comment",
		},
		{
			name: "sh unaudited shellcheck disable",
			file: writeTmp("bad_sc.sh", "# shellcheck disable=SC2086\necho $x\n"),
			want: "forbidden lint or typechecker suppression",
		},
		{
			name: "sh ratcheted shellcheck without baseline",
			file: writeTmp("ratchet_sc.sh", "# shellcheck disable=SC2178\nPROMPT_COMMAND=x\n"),
			want: "ratcheted shellcheck directive",
		},
		{
			name: "fish narration",
			file: writeTmp("bad.fish", "# step one\necho ok\n"),
			want: "non-exempt comment",
		},
		{
			name: "ps1 narration",
			file: writeTmp("bad_narr.ps1", "# step one\nWrite-Output 1\n"),
			want: "non-exempt comment",
		},
		{
			name: "ps1 SuppressMessageAttribute in code",
			file: writeTmp("bad_attr.ps1",
				"[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingWriteHost', '')]\nparam()\n"),
			want: "forbidden lint or typechecker suppression",
		},
		{
			name: "mjs narration",
			file: writeTmp("bad.mjs", "// step one\nexport const x = 1;\n"),
			want: "non-exempt comment",
		},
		{
			name: "iss narration",
			file: writeTmp("bad_narr.iss", "[Setup]\n; step one\nAppName=Test\n"),
			want: "non-exempt comment",
		},
		{
			name: "iss forbidden section tag",
			file: writeTmp("bad_sec.iss", "; See spec §10.2\n[Setup]\n"),
			want: "forbidden stale spec section reference",
		},
	}
	for _, tc := range cases {
		out, err := runTool(t, root, bin, "-files", tc.file)
		if err == nil || !strings.Contains(out, tc.want) {
			t.Errorf("%s: want failure containing %q, err=%v\n%s", tc.name, tc.want, err, out)
		}
	}
}

func TestCheckCommentsHardenedRules(t *testing.T) {
	root := repoRoot(t)
	bin := buildCheckCommentsBin(t, root)
	tmp := t.TempDir()

	writeTmp := func(name, src string) string {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	okGo := writeTmp("ok_rules.go", "package p\n\n"+
		"// PublicCfg documents exported config.\n"+
		"type PublicCfg struct {\n\t// Timeout is the deadline.\n\tTimeout int\n}\n\n"+
		"func f() {\n\t// See issue #42 and RFC 3629.\n\t_ = 1\n}\n")
	okTS := writeTmp("ok_rules.ts", "/** Public API contract. */\n"+
		"export interface Cfg {\n  /** Field doc. */\n  readonly timeout: number;\n}\n"+
		"export class Client {\n  /** Public method doc. */\n  run(): void {}\n}\n")
	if out, err := runTool(t, root, bin, "-files", okGo+","+okTS); err != nil {
		t.Fatalf("valid exported docs and issue/RFC refs must pass: %v\n%s", err, out)
	}

	cases := []struct {
		name string
		file string
		want string
	}{
		{
			name: "tear.ts JSDoc non-exempt",
			file: writeTmp("model.tear.ts", "/** Model test helper. */\nexport const n = 1;\n"),
			want: "non-exempt comment",
		},
		{
			name: "spec.ts JSDoc non-exempt",
			file: writeTmp("unit.spec.ts", "/** Spec helper. */\nexport const n = 1;\n"),
			want: "non-exempt comment",
		},
		{
			name: "unexported TS JSDoc non-exempt",
			file: writeTmp("unexp.ts", "/** Internal helper. */\nfunction helper() { return 1; }\n"),
			want: "non-exempt comment",
		},
		{
			name: "private TS class method JSDoc non-exempt",
			file: writeTmp("priv_member.ts", "export class C {\n  /** Private helper. */\n  private helper() {}\n}\n"),
			want: "non-exempt comment",
		},
		{
			name: "Go exported field on unexported struct",
			file: writeTmp("unexp_struct.go", "package p\n\ntype internalCfg struct {\n\t// Internal field.\n\tTimeout int\n}\n"),
			want: "non-exempt comment",
		},
		{
			name: "bare #1 not treated as link ref",
			file: writeTmp("bare_num.go", "package p\n\nfunc f() {\n\t// Step #1: parse input\n\t_ = 1\n}\n"),
			want: "non-exempt comment",
		},
		{
			name: "Go lint:ignore suppression",
			file: writeTmp("bad_lint_ignore.go", "package p\n\n//lint:ignore SA1019 legacy\nfunc f() {}\n"),
			want: "forbidden lint or typechecker suppression",
		},
		{
			name: "Go #nosec suppression",
			file: writeTmp("bad_nosec.go", "package p\n\nfunc f() {\n\t// #nosec G304\n\t_ = 1\n}\n"),
			want: "forbidden lint or typechecker suppression",
		},
	}
	for _, tc := range cases {
		out, err := runTool(t, root, bin, "-files", tc.file)
		if err == nil || !strings.Contains(out, tc.want) {
			t.Errorf("%s: want failure containing %q, err=%v\n%s", tc.name, tc.want, err, out)
		}
	}
}

func TestWindowsInstallerCoexistenceAndHandoffISS(t *testing.T) {
	root := repoRoot(t)
	issPath := filepath.Join(root, "packaging", "windows", "neowarp-ade.iss")
	raw, err := os.ReadFile(issPath)
	if err != nil {
		t.Fatalf("read %s: %v", issPath, err)
	}
	src := string(raw)
	if vs := validateWindowsInstallerISS(src); len(vs) != 0 {
		t.Fatalf("packaging/windows/neowarp-ade.iss failed contract checks: %v", vs)
	}

	mustReplace := func(old, repl string) string {
		t.Helper()
		if !strings.Contains(src, old) {
			t.Fatalf("fixture anchor %q not found in %s", old, issPath)
		}
		return strings.Replace(src, old, repl, 1)
	}

	drainBlock := "Filename: \"{app}\\{#MyAppExeName}\"; \\\r\n" +
		"  Parameters: \"--drain-handoff --target-version={#MyAppVersion}\"; \\\r\n" +
		"  Flags: runhidden waituntilterminated; \\\r\n" +
		"  StatusMsg: \"Preparing NeoWarp ADE upgrade handoff...\""
	switchBlock := "Filename: \"{app}\\{#MyAppExeName}\"; \\\r\n" +
		"  Parameters: \"--shim-switch-version={#MyAppVersion} --gc\"; \\\r\n" +
		"  Flags: runhidden waituntilterminated; \\\r\n" +
		"  StatusMsg: \"Activating NeoWarp ADE {#MyAppVersion}...\""
	normSrc := strings.ReplaceAll(src, "\r\n", "\n")
	drainNorm := strings.ReplaceAll(drainBlock, "\r\n", "\n")
	switchNorm := strings.ReplaceAll(switchBlock, "\r\n", "\n")
	if !strings.Contains(normSrc, drainNorm+"\n"+switchNorm) {
		t.Fatalf("expected adjacent --drain-handoff and --shim-switch-version entries in %s", issPath)
	}

	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "legacy AppId overwrites Rust install",
			src:  mustReplace("AppId=neowarp-ade-{#ReleaseChannel}", "AppId=neowarp-{#ReleaseChannel}"),
			want: "AppId",
		},
		{
			name: "legacy DefaultDirName overwrites Rust install",
			src:  mustReplace(`DefaultDirName={autopf}\NeoWarp ADE`, `DefaultDirName={autopf}\NeoWarp`),
			want: "DefaultDirName",
		},
		{
			name: "legacy localappdata cleanup touches Rust data dir",
			src:  mustReplace(`{localappdata}\neowarp-ade`, `{localappdata}\neowarp`),
			want: "neowarp-ade",
		},
		{
			name: "legacy registry subkey touches Rust hive",
			src:  mustReplace(`SOFTWARE\NeoWarpADE\{#MyAppName}`, `SOFTWARE\NeoWarp\{#MyAppName}`),
			want: "legacy Rust registry",
		},
		{
			name: "legacy App Paths touches Rust exe",
			src:  mustReplace(`App Paths\neowarp-ade.exe`, `App Paths\neowarp.exe`),
			want: "legacy Rust App Paths",
		},
		{
			name: "CloseApplications enabled breaks live upgrade",
			src:  mustReplace("CloseApplications=no", "CloseApplications=yes"),
			want: "CloseApplications=no",
		},
		{
			name: "shim-switch-version runs before drain-handoff",
			src:  strings.Replace(normSrc, drainNorm+"\n"+switchNorm, switchNorm+"\n"+drainNorm, 1),
			want: "must precede --shim-switch-version",
		},
		{
			name: "missing drain-handoff in Run",
			src:  strings.Replace(normSrc, drainNorm+"\n", "", 1),
			want: "missing --drain-handoff",
		},
		{
			name: "drain-handoff missing waituntilterminated",
			src: strings.Replace(
				normSrc,
				drainNorm,
				strings.Replace(drainNorm, "waituntilterminated", "nowait", 1),
				1,
			),
			want: "waituntilterminated",
		},
	}

	for _, tc := range cases {
		t.Run("rejects/"+tc.name, func(t *testing.T) {
			vs := validateWindowsInstallerISS(tc.src)
			if len(vs) == 0 {
				t.Fatalf("expected violation containing %q, got none", tc.want)
			}
			matched := false
			for _, v := range vs {
				if strings.Contains(v, tc.want) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("expected violation containing %q, got: %v", tc.want, vs)
			}
		})
	}
}

var (
	reISSQuotedName   = regexp.MustCompile(`(?i)\bName:\s*"([^"]+)"`)
	reISSQuotedSubkey = regexp.MustCompile(`(?i)\bSubkey:\s*"([^"]+)"`)
	reISSQuotedParams = regexp.MustCompile(`(?i)\bParameters:\s*"([^"]+)"`)
)

func parseISSSections(src string) map[string][]string {
	sections := make(map[string][]string)
	section := ""
	pending := ""
	for _, rawLine := range strings.Split(src, "\n") {
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if pending == "" {
			if line == "" || strings.HasPrefix(line, ";") {
				continue
			}
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
				continue
			}
		}
		if strings.HasSuffix(line, `\`) {
			part := strings.TrimSpace(strings.TrimSuffix(line, `\`))
			if pending == "" {
				pending = part
			} else {
				pending += " " + part
			}
			continue
		}
		if pending != "" {
			line = pending + " " + line
			pending = ""
		}
		sections[section] = append(sections[section], line)
	}
	if pending != "" {
		sections[section] = append(sections[section], pending)
	}
	return sections
}

func validateWindowsInstallerISS(src string) []string {
	sections := parseISSSections(src)
	var violations []string

	setup := make(map[string]string)
	for _, line := range sections["setup"] {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		setup[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}

	if appID := setup["appid"]; !strings.HasPrefix(strings.ToLower(appID), "neowarp-ade") {
		violations = append(violations, "[Setup] AppId must stay isolated under neowarp-ade*, got "+appID)
	}
	if dirName := setup["defaultdirname"]; !strings.Contains(strings.ToLower(dirName), "neowarp ade") {
		violations = append(violations, "[Setup] DefaultDirName must stay isolated under NeoWarp ADE, got "+dirName)
	}
	if closeApps := setup["closeapplications"]; !strings.EqualFold(closeApps, "no") {
		violations = append(violations, "[Setup] must keep CloseApplications=no, got "+closeApps)
	}

	hasUserAppDataADE := false
	hasLocalAppDataADE := false
	for _, entry := range sections["uninstalldelete"] {
		m := reISSQuotedName.FindStringSubmatch(entry)
		if len(m) != 2 {
			continue
		}
		lowerName := strings.ToLower(strings.TrimSpace(m[1]))
		for _, prefix := range []string{`{userappdata}\`, `{localappdata}\`} {
			if !strings.HasPrefix(lowerName, prefix) {
				continue
			}
			sub := strings.TrimPrefix(lowerName, prefix)
			if sub != "neowarp-ade" && !strings.HasPrefix(sub, `neowarp-ade\`) {
				violations = append(violations, "[UninstallDelete] must isolate data dir under neowarp-ade, got "+m[1])
			} else if sub == "neowarp-ade" {
				if prefix == `{userappdata}\` {
					hasUserAppDataADE = true
				} else {
					hasLocalAppDataADE = true
				}
			}
		}
	}
	if !hasUserAppDataADE || !hasLocalAppDataADE {
		violations = append(violations, "[UninstallDelete] must declare both {userappdata}\\neowarp-ade and {localappdata}\\neowarp-ade")
	}

	for _, entry := range sections["registry"] {
		lowerEntry := strings.ToLower(entry)
		if strings.Contains(lowerEntry, "neowarp://") {
			violations = append(violations, "[Registry] must not register legacy Rust neowarp:// URI scheme")
		}
		m := reISSQuotedSubkey.FindStringSubmatch(entry)
		if len(m) != 2 {
			continue
		}
		lowerKey := strings.ToLower(strings.TrimSpace(m[1]))
		if lowerKey == `software\neowarp` || strings.HasPrefix(lowerKey, `software\neowarp\`) {
			violations = append(violations, "[Registry] must not write legacy Rust registry key "+m[1])
		}
		if strings.HasSuffix(lowerKey, `\app paths\neowarp.exe`) {
			violations = append(violations, "[Registry] must not overwrite legacy Rust App Paths "+m[1])
		}
	}

	drainIdx := -1
	switchIdx := -1
	drainEntry := ""
	for i, entry := range sections["run"] {
		m := reISSQuotedParams.FindStringSubmatch(entry)
		if len(m) != 2 {
			continue
		}
		params := strings.ToLower(m[1])
		if strings.Contains(params, "--drain-handoff") && drainIdx < 0 {
			drainIdx = i
			drainEntry = entry
		}
		if strings.Contains(params, "--shim-switch-version") && switchIdx < 0 {
			switchIdx = i
		}
	}
	if drainIdx < 0 {
		violations = append(violations, "[Run] missing --drain-handoff entry")
	}
	if switchIdx < 0 {
		violations = append(violations, "[Run] missing --shim-switch-version entry")
	}
	if drainIdx >= 0 && switchIdx >= 0 && drainIdx >= switchIdx {
		violations = append(violations, "[Run] --drain-handoff must precede --shim-switch-version")
	}
	if drainIdx >= 0 && !strings.Contains(strings.ToLower(drainEntry), "waituntilterminated") {
		violations = append(violations, "[Run] --drain-handoff entry must include waituntilterminated")
	}

	return violations
}
