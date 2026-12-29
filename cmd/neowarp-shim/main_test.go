package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func createVersionFixture(
	t *testing.T,
	appRoot, version string,
	exeContent, vtContent, conptyContent []byte,
	writeSums bool,
) CurrentPointer {
	t.Helper()
	verDir := filepath.Join(appRoot, versionsDirName, version)
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", verDir, err)
	}
	exePath := filepath.Join(verDir, defaultTargetExe)
	if err := os.WriteFile(exePath, exeContent, 0o755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	vtPath := filepath.Join(verDir, defaultGhosttyVTDLL)
	if err := os.WriteFile(vtPath, vtContent, 0o644); err != nil {
		t.Fatalf("write ghostty-vt.dll: %v", err)
	}

	exeHash, err := HashFileSHA256(exePath)
	if err != nil {
		t.Fatalf("hash exe: %v", err)
	}
	vtHash, err := HashFileSHA256(vtPath)
	if err != nil {
		t.Fatalf("hash ghostty-vt.dll: %v", err)
	}

	ptr := CurrentPointer{
		SchemaVersion:   pointerSchemaVersion,
		Version:         version,
		TargetExe:       defaultTargetExe,
		TargetExeSHA256: exeHash,
		GhosttyVTDLL:    defaultGhosttyVTDLL,
		GhosttyVTSHA256: vtHash,
		UpdatedAt:       "2026-12-12T00:00:00Z",
	}

	var sumLines []string
	sumLines = append(sumLines, exeHash+"  "+defaultTargetExe)
	sumLines = append(sumLines, vtHash+"  "+defaultGhosttyVTDLL)

	if conptyContent != nil {
		conptyPath := filepath.Join(verDir, defaultConPTYDLL)
		if err := os.WriteFile(conptyPath, conptyContent, 0o644); err != nil {
			t.Fatalf("write conpty.dll: %v", err)
		}
		conptyHash, err := HashFileSHA256(conptyPath)
		if err != nil {
			t.Fatalf("hash conpty.dll: %v", err)
		}
		ptr.ConPTYDLL = defaultConPTYDLL
		ptr.ConPTYDLLSHA256 = conptyHash
		sumLines = append(sumLines, conptyHash+"  "+defaultConPTYDLL)
	}

	if writeSums {
		sumsPath := filepath.Join(verDir, checksumsFileName)
		content := strings.Join(sumLines, "\n") + "\n"
		if err := os.WriteFile(sumsPath, []byte(content), 0o644); err != nil {
			t.Fatalf("write SHA256SUMS.txt: %v", err)
		}
	}
	return ptr
}

func TestShimImportsStdlibOnly(t *testing.T) {
	const allowedSXSImport = "github.com/Rycen7822/NeoWarp/platform/sxs"
	checkDir := func(dir string, allowSXS bool) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s dir: %v", dir, err)
		}
		fset := token.NewFileSet()
		checked := 0
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") ||
				strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			fullPath := filepath.Join(dir, entry.Name())
			file, err := parser.ParseFile(fset, fullPath, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", fullPath, err)
			}
			checked++
			for _, imp := range file.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				if strings.Contains(path, ".") {
					if !allowSXS || path != allowedSXSImport {
						t.Errorf("%s imports non-stdlib package %q (must be stdlib-only)", fullPath, path)
					}
				}
				lower := strings.ToLower(path)
				for _, bad := range []string{"mygo", "terminal", "webview", "webkit"} {
					if strings.Contains(lower, bad) {
						t.Errorf("%s imports forbidden package %q", fullPath, path)
					}
				}
			}
		}
		if checked == 0 {
			t.Fatalf("checked zero source files in %s", dir)
		}
	}

	checkDir(".", true)
	checkDir(filepath.Join("..", "..", "platform", "sxs"), false)
}

func TestVersionResolutionAndSafeChildEnv(t *testing.T) {
	appRoot := t.TempDir()
	ptr := createVersionFixture(
		t, appRoot, "1.0.0-alpha.1",
		[]byte("fake-neowarp-exe-v1"),
		[]byte("fake-ghostty-vt-v1"),
		[]byte("fake-conpty-v1"),
		true,
	)
	if err := WriteCurrentPointerAtomic(appRoot, ptr); err != nil {
		t.Fatalf("write current.json: %v", err)
	}

	decoyCWD := t.TempDir()
	if err := os.WriteFile(filepath.Join(decoyCWD, "ghostty-vt.dll"), []byte("evil-vt"), 0o644); err != nil {
		t.Fatalf("write decoy vt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(decoyCWD, "conpty.dll"), []byte("evil-conpty"), 0o644); err != nil {
		t.Fatalf("write decoy conpty: %v", err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(decoyCWD); err != nil {
		t.Fatalf("chdir decoy: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	var captured LaunchRequest
	var dllDirSet string
	var hardened bool
	var stdout, stderr bytes.Buffer

	deps := shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
		baseEnv: []string{
			"PATH=C:\\Windows\\System32",
			"MYGO_GHOSTTY_VT=" + filepath.Join(decoyCWD, "ghostty-vt.dll"),
			"NEOWARP_CONPTY_DLL=.\\conpty.dll",
			"USER_KEEP=yes",
		},
		hardenDLL: func() error {
			hardened = true
			return HardenProcessDLLSearch()
		},
		setDLLDir: func(dir string) error {
			dllDirSet = dir
			return SetSafeDLLDirectory(dir)
		},
		launcher: func(req LaunchRequest) (int, error) {
			captured = req
			return 0, nil
		},
	}

	code := run([]string{"-version", "--extra"}, deps)
	if code != 0 {
		t.Fatalf("run returned %d, stderr=%s", code, stderr.String())
	}
	if !hardened {
		t.Error("expected HardenProcessDLLSearch to be called")
	}

	realAppRoot, _ := evalExistingPath(appRoot)
	wantVerDir := filepath.Join(realAppRoot, versionsDirName, "1.0.0-alpha.1")
	wantExe := filepath.Join(wantVerDir, defaultTargetExe)
	wantVT := filepath.Join(wantVerDir, defaultGhosttyVTDLL)
	wantConPTY := filepath.Join(wantVerDir, defaultConPTYDLL)

	if dllDirSet != wantVerDir {
		t.Errorf("setDLLDir = %q, want %q", dllDirSet, wantVerDir)
	}
	if runtime.GOOS == "windows" {
		liveDir, err := GetSafeDLLDirectory()
		if err != nil {
			t.Fatalf("GetSafeDLLDirectory: %v", err)
		}
		if !strings.EqualFold(filepath.Clean(liveDir), filepath.Clean(wantVerDir)) {
			t.Errorf("Win32 GetDllDirectoryW = %q, want %q (CWD was %q)", liveDir, wantVerDir, decoyCWD)
		}
		if strings.EqualFold(filepath.Clean(liveDir), filepath.Clean(decoyCWD)) {
			t.Errorf("Win32 DLL directory must never equal CWD %q", decoyCWD)
		}
		t.Cleanup(func() { _ = HardenProcessDLLSearch() })
	}

	if captured.Target.TargetExe != wantExe {
		t.Errorf("TargetExe = %q, want %q", captured.Target.TargetExe, wantExe)
	}
	if len(captured.Args) != 2 || captured.Args[0] != "-version" || captured.Args[1] != "--extra" {
		t.Errorf("forwarded args = %v, want [-version --extra]", captured.Args)
	}

	envMap := envSliceToMap(captured.Env)
	if envMap[envGhosttyVT] != wantVT {
		t.Errorf("%s = %q, want %q", envGhosttyVT, envMap[envGhosttyVT], wantVT)
	}
	if !filepath.IsAbs(envMap[envGhosttyVT]) {
		t.Errorf("%s must be absolute: %q", envGhosttyVT, envMap[envGhosttyVT])
	}
	if envMap[envConPTYDLL] != wantConPTY {
		t.Errorf("%s = %q, want %q", envConPTYDLL, envMap[envConPTYDLL], wantConPTY)
	}
	if !filepath.IsAbs(envMap[envConPTYDLL]) {
		t.Errorf("%s must be absolute: %q", envConPTYDLL, envMap[envConPTYDLL])
	}
	if envMap[envActiveVersion] != "1.0.0-alpha.1" {
		t.Errorf("%s = %q, want 1.0.0-alpha.1", envActiveVersion, envMap[envActiveVersion])
	}
	if envMap["USER_KEEP"] != "yes" {
		t.Errorf("expected unrelated env var USER_KEEP to be preserved")
	}
}

func TestMaliciousCurrentJSONTraversalRejected(t *testing.T) {
	appRoot := t.TempDir()
	validPtr := createVersionFixture(
		t, appRoot, "1.0.0-alpha.1",
		[]byte("exe"), []byte("vt"), []byte("conpty"), false,
	)

	cases := []struct {
		name   string
		mutate func(p *CurrentPointer)
	}{
		{
			name:   "parent traversal in version",
			mutate: func(p *CurrentPointer) { p.Version = "../evil" },
		},
		{
			name:   "backslash traversal in version",
			mutate: func(p *CurrentPointer) { p.Version = `..\evil` },
		},
		{
			name:   "double dot inside version",
			mutate: func(p *CurrentPointer) { p.Version = "1.0..2" },
		},
		{
			name:   "absolute drive path in version",
			mutate: func(p *CurrentPointer) { p.Version = `C:\Windows\System32` },
		},
		{
			name:   "floating @latest version",
			mutate: func(p *CurrentPointer) { p.Version = "@latest" },
		},
		{
			name:   "floating latest version",
			mutate: func(p *CurrentPointer) { p.Version = "latest" },
		},
		{
			name:   "windows reserved device name",
			mutate: func(p *CurrentPointer) { p.Version = "CON" },
		},
		{
			name:   "traversal in previous_version",
			mutate: func(p *CurrentPointer) { p.PreviousVersion = `..\old` },
		},
		{
			name:   "traversal in target_exe",
			mutate: func(p *CurrentPointer) { p.TargetExe = `..\calc.exe` },
		},
		{
			name:   "absolute path in ghostty_vt_dll",
			mutate: func(p *CurrentPointer) { p.GhosttyVTDLL = `C:\evil\ghostty-vt.dll` },
		},
		{
			name:   "subdirectory in conpty_dll",
			mutate: func(p *CurrentPointer) { p.ConPTYDLL = `sub/conpty.dll` },
		},
		{
			name:   "wrong schema version",
			mutate: func(p *CurrentPointer) { p.SchemaVersion = 99 },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			malicious := validPtr
			tc.mutate(&malicious)
			raw, err := json.Marshal(malicious)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			ptrPath := filepath.Join(appRoot, pointerFileName)
			if err := os.WriteFile(ptrPath, raw, 0o644); err != nil {
				t.Fatalf("write malicious current.json: %v", err)
			}

			launched := false
			var stderr bytes.Buffer
			code := run(nil, shimDeps{
				appRoot: appRoot,
				stdout:  &bytes.Buffer{},
				stderr:  &stderr,
				launcher: func(req LaunchRequest) (int, error) {
					launched = true
					return 0, nil
				},
			})
			if code == 0 || launched {
				t.Fatalf("expected rejection for %s, got code=%d launched=%v", tc.name, code, launched)
			}
		})
	}
}

func TestSHA256MismatchRejected(t *testing.T) {
	cases := []struct {
		name       string
		tamperFile string
		wantErrSub string
	}{
		{
			name:       "tampered target executable",
			tamperFile: defaultTargetExe,
			wantErrSub: "target executable integrity check failed",
		},
		{
			name:       "tampered ghostty-vt.dll",
			tamperFile: defaultGhosttyVTDLL,
			wantErrSub: "ghostty-vt integrity check failed",
		},
		{
			name:       "tampered conpty.dll",
			tamperFile: defaultConPTYDLL,
			wantErrSub: "conpty.dll integrity check failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			appRoot := t.TempDir()
			ptr := createVersionFixture(
				t, appRoot, "1.0.0-alpha.1",
				[]byte("good-exe"), []byte("good-vt"), []byte("good-conpty"), true,
			)
			if err := WriteCurrentPointerAtomic(appRoot, ptr); err != nil {
				t.Fatalf("write current.json: %v", err)
			}

			targetPath := filepath.Join(appRoot, versionsDirName, "1.0.0-alpha.1", tc.tamperFile)
			if err := os.WriteFile(targetPath, []byte("TAMPERED-PAYLOAD"), 0o644); err != nil {
				t.Fatalf("tamper %s: %v", tc.tamperFile, err)
			}

			launched := false
			var stderr bytes.Buffer
			code := run(nil, shimDeps{
				appRoot: appRoot,
				stdout:  &bytes.Buffer{},
				stderr:  &stderr,
				launcher: func(req LaunchRequest) (int, error) {
					launched = true
					return 0, nil
				},
			})
			if code == 0 || launched {
				t.Fatalf("expected SHA-256 rejection, got code=%d launched=%v", code, launched)
			}
			if !strings.Contains(stderr.String(), tc.wantErrSub) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tc.wantErrSub)
			}
		})
	}
}

func TestAtomicSwitchVersionAndRollback(t *testing.T) {
	appRoot := t.TempDir()
	ptrV1 := createVersionFixture(
		t, appRoot, "1.0.0-alpha.1",
		[]byte("exe-v1"), []byte("vt-v1"), []byte("conpty-v1"), true,
	)
	_ = createVersionFixture(
		t, appRoot, "1.0.0-alpha.2",
		[]byte("exe-v2"), []byte("vt-v2"), []byte("conpty-v2"), true,
	)
	if err := WriteCurrentPointerAtomic(appRoot, ptrV1); err != nil {
		t.Fatalf("write initial current.json: %v", err)
	}

	fixedNow := func() time.Time { return time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC) }
	ptrV2, err := SwitchVersion(appRoot, "1.0.0-alpha.2", SwitchOptions{Now: fixedNow})
	if err != nil {
		t.Fatalf("SwitchVersion to v2: %v", err)
	}
	if ptrV2.Version != "1.0.0-alpha.2" {
		t.Errorf("Version = %q, want 1.0.0-alpha.2", ptrV2.Version)
	}
	if ptrV2.PreviousVersion != "1.0.0-alpha.1" {
		t.Errorf("PreviousVersion = %q, want 1.0.0-alpha.1", ptrV2.PreviousVersion)
	}

	corruptV3 := createVersionFixture(
		t, appRoot, "1.0.0-alpha.3",
		[]byte("exe-v3"), []byte("vt-v3"), []byte("conpty-v3"), true,
	)
	_ = corruptV3
	v3VT := filepath.Join(appRoot, versionsDirName, "1.0.0-alpha.3", defaultGhosttyVTDLL)
	if err := os.WriteFile(v3VT, []byte("corrupted-v3-vt"), 0o644); err != nil {
		t.Fatalf("corrupt v3: %v", err)
	}
	if _, err := SwitchVersion(appRoot, "1.0.0-alpha.3", SwitchOptions{Now: fixedNow}); err == nil {
		t.Fatal("expected SwitchVersion to reject SHA256SUMS.txt mismatch for v3")
	}

	afterFail, err := ReadCurrentPointer(appRoot)
	if err != nil {
		t.Fatalf("ReadCurrentPointer after failed switch: %v", err)
	}
	if afterFail.Version != "1.0.0-alpha.2" {
		t.Errorf("current.json mutated on failed switch: got %q", afterFail.Version)
	}

	rolled, err := RollbackVersion(appRoot, fixedNow)
	if err != nil {
		t.Fatalf("RollbackVersion: %v", err)
	}
	if rolled.Version != "1.0.0-alpha.1" || rolled.PreviousVersion != "1.0.0-alpha.2" {
		t.Errorf("rollback pointer = %+v", rolled)
	}

	entries, err := os.ReadDir(appRoot)
	if err != nil {
		t.Fatalf("readdir appRoot: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "current.json.tmp-") {
			t.Errorf("stray temp pointer file left behind: %s", e.Name())
		}
	}
}

func TestOldVersionGCSkipsLockedDirAndPreservesReferenced(t *testing.T) {
	appRoot := t.TempDir()
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.1", []byte("e1"), []byte("v1"), nil, false)
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.2", []byte("e2"), []byte("v2"), nil, false)
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.3", []byte("e3"), []byte("v3"), nil, false)
	ptrActive := createVersionFixture(t, appRoot, "1.0.0-alpha.4", []byte("e4"), []byte("v4"), nil, false)
	ptrActive.PreviousVersion = "1.0.0-alpha.3"
	if err := WriteCurrentPointerAtomic(appRoot, ptrActive); err != nil {
		t.Fatalf("write current.json: %v", err)
	}

	lockedDir := filepath.Join(appRoot, versionsDirName, "1.0.0-alpha.2")
	lockedFilePath := filepath.Join(lockedDir, defaultTargetExe)
	var lockFile *os.File
	if runtime.GOOS == "windows" {
		var err error
		lockFile, err = os.OpenFile(lockedFilePath, os.O_RDWR, 0)
		if err != nil {
			t.Fatalf("open lock file: %v", err)
		}
		defer lockFile.Close()
	} else {
		if err := os.Chmod(lockedDir, 0o555); err != nil {
			t.Fatalf("chmod locked dir: %v", err)
		}
		defer os.Chmod(lockedDir, 0o755)
	}

	res, err := CleanupOldVersions(appRoot, ptrActive.Version, ptrActive.PreviousVersion)
	if err != nil {
		t.Fatalf("CleanupOldVersions returned fatal error on locked dir: %v", err)
	}

	if _, err := os.Stat(filepath.Join(appRoot, versionsDirName, "1.0.0-alpha.1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected 1.0.0-alpha.1 to be removed, stat err=%v", err)
	}
	if !containsString(res.Removed, "1.0.0-alpha.1") {
		t.Errorf("res.Removed = %v, want 1.0.0-alpha.1", res.Removed)
	}

	for _, kept := range []string{"1.0.0-alpha.3", "1.0.0-alpha.4"} {
		if _, err := os.Stat(filepath.Join(appRoot, versionsDirName, kept)); err != nil {
			t.Errorf("referenced version %s missing: %v", kept, err)
		}
		if !containsString(res.Kept, kept) {
			t.Errorf("res.Kept = %v, want %s", res.Kept, kept)
		}
	}

	if runtime.GOOS == "windows" {
		if _, err := os.Stat(filepath.Join(lockedDir, defaultGhosttyVTDLL)); err != nil {
			t.Errorf("locked dir sibling file was partially deleted: %v", err)
		}
		skippedAlpha2 := false
		for _, s := range res.Skipped {
			if s.Version == "1.0.0-alpha.2" {
				skippedAlpha2 = true
			}
		}
		if !skippedAlpha2 {
			t.Errorf("expected 1.0.0-alpha.2 in res.Skipped, got %+v", res.Skipped)
		}

		_ = lockFile.Close()
		res2, err := CleanupOldVersions(appRoot, ptrActive.Version, ptrActive.PreviousVersion)
		if err != nil {
			t.Fatalf("second CleanupOldVersions: %v", err)
		}
		if !containsString(res2.Removed, "1.0.0-alpha.2") {
			t.Errorf("expected 1.0.0-alpha.2 removed after unlock, got %+v", res2)
		}
	}
}

type fakeDrainNotifier struct {
	gotOpts DrainHandoffOptions
	res     DrainHandoffResult
	err     error
}

func (f *fakeDrainNotifier) RequestDrain(
	_ context.Context,
	opts DrainHandoffOptions,
) (DrainHandoffResult, error) {
	f.gotOpts = opts
	return f.res, f.err
}

func TestDrainHandoffHook(t *testing.T) {
	appRoot := t.TempDir()

	t.Run("noop when neowarpd pipe does not exist", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		nonexistentPipe := filepath.Join(t.TempDir(), "no-such-neowarp-ade-pipe")
		code := run([]string{
			"--drain-handoff",
			"--app-root", appRoot,
			"--target-version", "1.0.0-alpha.2",
			"--pipe", nonexistentPipe,
		}, shimDeps{
			appRoot:       appRoot,
			stdout:        &stdout,
			stderr:        &stderr,
			drainNotifier: PipeDrainNotifier{},
		})
		if code != 0 {
			t.Fatalf("drain-handoff noop returned %d, stderr=%s", code, stderr.String())
		}
		var res DrainHandoffResult
		if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal stdout %q: %v", stdout.String(), err)
		}
		if res.Status != "noop" || res.Protocol != drainHandoffProtocol {
			t.Errorf("unexpected noop result: %+v", res)
		}
	})

	t.Run("drains running daemon via notifier", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		fake := &fakeDrainNotifier{
			res: DrainHandoffResult{
				Protocol:      drainHandoffProtocol,
				Status:        "drained",
				TargetVersion: "1.0.0-alpha.2",
				PipeName:      DefaultDaemonPipeName,
				Message:       "released sqlite writer lock",
			},
		}
		code := run([]string{
			"--drain-handoff",
			"--app-root", appRoot,
			"--target-version", "1.0.0-alpha.2",
			"--timeout", "2s",
		}, shimDeps{
			appRoot:       appRoot,
			stdout:        &stdout,
			stderr:        &stderr,
			drainNotifier: fake,
		})
		if code != 0 {
			t.Fatalf("drain-handoff returned %d, stderr=%s", code, stderr.String())
		}
		if fake.gotOpts.TargetVersion != "1.0.0-alpha.2" || fake.gotOpts.Timeout != 2*time.Second {
			t.Errorf("unexpected notifier opts: %+v", fake.gotOpts)
		}
		var res DrainHandoffResult
		if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal stdout: %v", err)
		}
		if res.Status != "drained" {
			t.Errorf("status = %q, want drained", res.Status)
		}
	})

	t.Run("rejects traversal target version", func(t *testing.T) {
		var stderr bytes.Buffer
		code := run([]string{
			"--drain-handoff",
			"--target-version", "../escape",
		}, shimDeps{
			appRoot:       appRoot,
			stdout:        &bytes.Buffer{},
			stderr:        &stderr,
			drainNotifier: &fakeDrainNotifier{},
		})
		if code == 0 {
			t.Fatal("expected non-zero exit code for traversal --target-version")
		}
	})
}

func TestResolveDaemonPipeNamePortableDataDir(t *testing.T) {
	expectedPipeForDir := func(t *testing.T, dir string) string {
		t.Helper()
		abs, err := filepath.Abs(dir)
		if err != nil {
			t.Fatalf("filepath.Abs(%s): %v", dir, err)
		}
		clean := filepath.Clean(abs)
		if runtime.GOOS == "windows" {
			clean = strings.ToLower(evalWindowsExistingAncestors(clean))
		}
		sum := sha256.Sum256([]byte(clean))
		return daemonPipePrefix + hex.EncodeToString(sum[:8])
	}

	portableRoot := t.TempDir()
	portableData := filepath.Join(portableRoot, portableDataDirName)
	if err := os.MkdirAll(portableData, 0o755); err != nil {
		t.Fatalf("mkdir portable data: %v", err)
	}
	realPortableData, err := evalExistingPath(portableData)
	if err != nil {
		t.Fatalf("evalExistingPath: %v", err)
	}
	wantPortablePipe := expectedPipeForDir(t, realPortableData)

	t.Setenv(envDataDir, "")
	if got := resolveDaemonPipeName(DefaultDaemonPipeName, portableRoot); got != wantPortablePipe {
		t.Fatalf("portable pipe = %q, want %q", got, wantPortablePipe)
	}
	if got := resolveDaemonPipeName("", portableRoot); got != wantPortablePipe {
		t.Fatalf("portable pipe (empty explicit) = %q, want %q", got, wantPortablePipe)
	}

	explicitPipe := `\\.\pipe\neowarp-explicit-override`
	if got := resolveDaemonPipeName(explicitPipe, portableRoot); got != explicitPipe {
		t.Fatalf("explicit pipe override = %q, want %q", got, explicitPipe)
	}

	nonPortableRoot := t.TempDir()
	if got := resolveDaemonPipeName(DefaultDaemonPipeName, nonPortableRoot); got == wantPortablePipe {
		t.Fatalf("non-portable root unexpectedly resolved to portable pipe %q", got)
	}

	envOverrideDir := filepath.Join(t.TempDir(), "custom-data")
	t.Setenv(envDataDir, envOverrideDir)
	wantEnvPipe := expectedPipeForDir(t, envOverrideDir)
	if got := resolveDaemonPipeName(DefaultDaemonPipeName, portableRoot); got != wantEnvPipe {
		t.Fatalf("env override pipe = %q, want %q", got, wantEnvPipe)
	}
}

func TestDrainHandoffWireProtocolAndDeferredBusy(t *testing.T) {
	runExchange := func(
		t *testing.T,
		opts DrainHandoffOptions,
		drainReply map[string]any,
	) (DrainHandoffResult, map[string]any, map[string]any, error) {
		t.Helper()
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		var gotHelloParams map[string]any
		var gotDrainParams map[string]any
		srvDone := make(chan error, 1)

		go func() {
			defer close(srvDone)
			r := bufio.NewReader(serverConn)

			line1, err := r.ReadBytes('\n')
			if err != nil {
				srvDone <- err
				return
			}
			var req1 struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal(line1, &req1); err != nil {
				srvDone <- err
				return
			}
			if req1.Method != "rpc.hello" {
				srvDone <- errors.New("expected rpc.hello first")
				return
			}
			gotHelloParams = req1.Params
			helloResp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req1.ID,
				"result":  map[string]any{"apiVersion": "1", "server": "neowarpd"},
			})
			if _, err := serverConn.Write(append(helloResp, '\n')); err != nil {
				srvDone <- err
				return
			}

			line2, err := r.ReadBytes('\n')
			if err != nil {
				srvDone <- err
				return
			}
			var req2 struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal(line2, &req2); err != nil {
				srvDone <- err
				return
			}
			if req2.Method != "daemon.drain" {
				srvDone <- errors.New("expected daemon.drain second")
				return
			}
			gotDrainParams = req2.Params
			drainResp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req2.ID,
				"result":  drainReply,
			})
			if _, err := serverConn.Write(append(drainResp, '\n')); err != nil {
				srvDone <- err
				return
			}
		}()

		baseRes := DrainHandoffResult{
			Protocol:      drainHandoffProtocol,
			AppRoot:       opts.AppRoot,
			TargetVersion: opts.TargetVersion,
			PipeName:      DefaultDaemonPipeName,
		}
		res, err := requestDrainOverStream(clientConn, opts, baseRes)
		if srvErr := <-srvDone; srvErr != nil {
			t.Fatalf("mock daemon server error: %v", srvErr)
		}
		return res, gotHelloParams, gotDrainParams, err
	}

	t.Run("sends camelCase apiVersion and returns deferred_busy when active work exists", func(t *testing.T) {
		res, helloParams, drainParams, err := runExchange(t, DrainHandoffOptions{
			TargetVersion: "1.0.0-alpha.2",
			Timeout:       3 * time.Second,
		}, map[string]any{
			"drained_cleanly":     false,
			"busy":                true,
			"active_chat_turns":   2,
			"active_orch_workers": 1,
			"pending_prompts":     3,
		})
		if err != nil {
			t.Fatalf("expected nil error on deferred_busy, got %v", err)
		}
		if helloParams["apiVersion"] != "1" {
			t.Fatalf("rpc.hello apiVersion = %v, want 1", helloParams["apiVersion"])
		}
		if _, hasSnake := helloParams["api_version"]; hasSnake {
			t.Fatalf("rpc.hello must not send snake_case api_version: %+v", helloParams)
		}
		if drainParams["mode"] != "graceful" {
			t.Fatalf("daemon.drain mode = %v, want graceful", drainParams["mode"])
		}
		if res.Status != "deferred_busy" || !res.Busy {
			t.Fatalf("unexpected deferred_busy result: %+v", res)
		}
		if res.ActiveChatTurns != 2 || res.ActiveOrchWorkers != 1 || res.PendingPrompts != 3 {
			t.Fatalf("active counts mismatch: %+v", res)
		}
	})

	t.Run("force drain sends force flag and drains cleanly", func(t *testing.T) {
		res, _, drainParams, err := runExchange(t, DrainHandoffOptions{
			TargetVersion: "1.0.0-alpha.2",
			Timeout:       2 * time.Second,
			Force:         true,
		}, map[string]any{
			"drained_cleanly":      true,
			"writer_lock_released": true,
		})
		if err != nil {
			t.Fatalf("force drain failed: %v", err)
		}
		if drainParams["force"] != true || drainParams["mode"] != "force" {
			t.Fatalf("unexpected force drain params: %+v", drainParams)
		}
		if res.Status != "drained" {
			t.Fatalf("status = %q, want drained", res.Status)
		}
	})

	t.Run("force drain rejects unconfirmed busy response", func(t *testing.T) {
		_, _, _, err := runExchange(t, DrainHandoffOptions{
			TargetVersion: "1.0.0-alpha.2",
			Timeout:       2 * time.Second,
			Force:         true,
		}, map[string]any{
			"drained_cleanly": false,
			"busy":            true,
		})
		if err == nil {
			t.Fatal("expected error when force drain is not confirmed")
		}
	})
}

func TestShimCLISwitchAndInfo(t *testing.T) {
	appRoot := t.TempDir()
	_ = createVersionFixture(
		t, appRoot, "1.0.0-alpha.1",
		[]byte("exe1"), []byte("vt1"), []byte("conpty1"), true,
	)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"--shim-switch-version=1.0.0-alpha.1",
		"--app-root", appRoot,
		"--gc",
	}, shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
	})
	if code != 0 {
		t.Fatalf("--shim-switch-version failed (%d): %s", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--shim-info", "--app-root", appRoot}, shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
	})
	if code != 0 {
		t.Fatalf("--shim-info failed (%d): %s", code, stderr.String())
	}
	var info struct {
		Version  string `json:"version"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
		t.Fatalf("parse info json: %v", err)
	}
	if info.Version != "1.0.0-alpha.1" || !info.Verified {
		t.Errorf("unexpected shim info: %+v", info)
	}
}

func TestSetSafeDLLDirectoryRejectsRelativeAndMissing(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "relative\\dir", filepath.Join(t.TempDir(), "missing")} {
		if err := SetSafeDLLDirectory(bad); err == nil {
			t.Errorf("SetSafeDLLDirectory(%q) succeeded, want error", bad)
		}
	}
}

func TestShimDetachAndExitCodePropagation(t *testing.T) {
	appRoot := t.TempDir()
	ptr := createVersionFixture(
		t, appRoot, "1.0.0-alpha.1",
		[]byte("exe"), []byte("vt"), []byte("conpty"), true,
	)
	if err := WriteCurrentPointerAtomic(appRoot, ptr); err != nil {
		t.Fatalf("write current.json: %v", err)
	}

	var gotReq LaunchRequest
	code := run([]string{"--shim-detach", "neowarp-ade://action/new_tab"}, shimDeps{
		appRoot: appRoot,
		stdout:  &bytes.Buffer{},
		stderr:  &bytes.Buffer{},
		launcher: func(req LaunchRequest) (int, error) {
			gotReq = req
			return 0, nil
		},
	})
	if code != 0 || !gotReq.Detach {
		t.Fatalf("detach launch failed: code=%d detach=%v", code, gotReq.Detach)
	}
	if len(gotReq.Args) != 1 || gotReq.Args[0] != "neowarp-ade://action/new_tab" {
		t.Errorf("detach forwarded args = %v", gotReq.Args)
	}

	code = run([]string{"-check"}, shimDeps{
		appRoot: appRoot,
		stdout:  &bytes.Buffer{},
		stderr:  &bytes.Buffer{},
		launcher: func(req LaunchRequest) (int, error) {
			return 42, nil
		},
	})
	if code != 42 {
		t.Errorf("expected child exit code 42 to propagate, got %d", code)
	}
}

func TestBuildChildEnvAutoDetectsPortableDataDir(t *testing.T) {
	appRoot := t.TempDir()
	realRoot, err := evalExistingPath(appRoot)
	if err != nil {
		t.Fatalf("evalExistingPath: %v", err)
	}
	resolved := ResolvedTarget{
		AppRoot:       realRoot,
		Version:       "1.0.0-alpha.1",
		VersionDir:    filepath.Join(realRoot, versionsDirName, "1.0.0-alpha.1"),
		TargetExe:     filepath.Join(realRoot, versionsDirName, "1.0.0-alpha.1", defaultTargetExe),
		GhosttyVTPath: filepath.Join(realRoot, versionsDirName, "1.0.0-alpha.1", defaultGhosttyVTDLL),
	}

	noDataEnv := envSliceToMap(BuildChildEnv([]string{"PATH=C:\\Windows\\System32"}, resolved))
	if _, ok := noDataEnv[envDataDir]; ok {
		t.Fatalf("expected %s unset when data/ absent, got %q", envDataDir, noDataEnv[envDataDir])
	}

	dataDir := filepath.Join(realRoot, portableDataDirName)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}

	autoEnv := envSliceToMap(BuildChildEnv([]string{"PATH=C:\\Windows\\System32", envDataDir + "="}, resolved))
	if autoEnv[envDataDir] != dataDir {
		t.Fatalf("portable %s = %q, want %q", envDataDir, autoEnv[envDataDir], dataDir)
	}

	customDir := filepath.Join(t.TempDir(), "custom")
	callerEnv := envSliceToMap(BuildChildEnv([]string{envDataDir + "=" + customDir}, resolved))
	if callerEnv[envDataDir] != customDir {
		t.Fatalf("explicit %s = %q, want %q", envDataDir, callerEnv[envDataDir], customDir)
	}
}

func TestIsSubpathStrictPreventsSiblingPrefixBypass(t *testing.T) {
	base := t.TempDir()
	verDir := filepath.Join(base, "versions", "1.0.0")
	sibling := filepath.Join(base, "versions", "1.0.0-evil", "neowarp.exe")
	if isSubpathStrict(verDir, sibling) {
		t.Errorf("isSubpathStrict must reject sibling prefix %s vs %s", verDir, sibling)
	}
	if isSubpathStrict(verDir, verDir) {
		t.Errorf("isSubpathStrict must reject identical directory %s", verDir)
	}
	child := filepath.Join(verDir, "neowarp.exe")
	if !isSubpathStrict(verDir, child) {
		t.Errorf("isSubpathStrict rejected valid child %s", child)
	}
}

func TestResolveFastOrVerifyHitAndTamperFallback(t *testing.T) {
	appRoot := t.TempDir()
	ptr := createVersionFixture(
		t, appRoot, "1.0.0-alpha.1",
		[]byte("good-exe-payload"), []byte("good-vt-payload"), []byte("good-conpty"), true,
	)
	if err := WriteCurrentPointerAtomic(appRoot, ptr); err != nil {
		t.Fatalf("write current.json: %v", err)
	}

	first, err := ResolveFastOrVerify(appRoot, ptr)
	if err != nil {
		t.Fatalf("first ResolveFastOrVerify: %v", err)
	}
	stampPath := filepath.Join(first.VersionDir, verifiedStampName)
	if _, err := os.Stat(stampPath); err != nil {
		t.Fatalf("expected verified launch stamp at %s: %v", stampPath, err)
	}

	second, ok := tryResolveFast(appRoot, ptr)
	if !ok || second.TargetExe != first.TargetExe {
		t.Fatalf("expected second launch to hit fast stat path, ok=%v target=%q", ok, second.TargetExe)
	}

	if err := os.WriteFile(first.TargetExe, []byte("TAMPERED-EXE-BYTES!!"), 0o644); err != nil {
		t.Fatalf("tamper exe: %v", err)
	}
	if _, err := ResolveFastOrVerify(appRoot, ptr); err == nil || !strings.Contains(err.Error(), "target executable integrity check failed") {
		t.Fatalf("expected full SHA-256 tamper rejection after edit, got %v", err)
	}
}

func TestResolveFastOrVerifyRejectsFilenameSwapAndConPTYDir(t *testing.T) {
	appRoot := t.TempDir()
	ptr := createVersionFixture(
		t, appRoot, "1.0.0-alpha.2",
		[]byte("good-exe-payload"), []byte("good-vt-payload!"), []byte("good-conpty"), false,
	)
	ptr.ConPTYDLL = defaultConPTYDLL
	ptr.ConPTYDLLSHA256 = ""

	first, err := ResolveFastOrVerify(appRoot, ptr)
	if err != nil {
		t.Fatalf("initial ResolveFastOrVerify: %v", err)
	}

	vtInfo, err := os.Stat(first.GhosttyVTPath)
	if err != nil {
		t.Fatalf("stat vt: %v", err)
	}
	altVT := filepath.Join(first.VersionDir, "alt-vt.dll")
	if err := os.WriteFile(altVT, []byte("EVIL-VT-PAYLOAD!"), 0o644); err != nil {
		t.Fatalf("write alt-vt: %v", err)
	}
	_ = os.Chtimes(altVT, vtInfo.ModTime(), vtInfo.ModTime())
	swapped := ptr
	swapped.GhosttyVTDLL = "alt-vt.dll"
	if _, err := ResolveFastOrVerify(appRoot, swapped); err == nil || !strings.Contains(err.Error(), "ghostty-vt integrity check failed") {
		t.Fatalf("expected filename swap rejected by ResolveFastOrVerify, got %v", err)
	}

	conptyPath := filepath.Join(first.VersionDir, defaultConPTYDLL)
	if err := os.Remove(conptyPath); err != nil {
		t.Fatalf("remove conpty.dll: %v", err)
	}
	if err := os.Mkdir(conptyPath, 0o755); err != nil {
		t.Fatalf("mkdir conpty.dll: %v", err)
	}
	if _, err := ResolveFastOrVerify(appRoot, ptr); err == nil || !strings.Contains(err.Error(), "expected file, got directory") {
		t.Fatalf("expected unhashed conpty directory rejected by ResolveFastOrVerify, got %v", err)
	}
}

func TestOldVersionGCProtectsLiveHostLeaseVersion(t *testing.T) {
	appRoot := t.TempDir()
	dataDir := filepath.Join(appRoot, portableDataDirName)
	leaseDir := filepath.Join(dataDir, "run", "active-hosts")
	if err := os.MkdirAll(leaseDir, 0o755); err != nil {
		t.Fatalf("mkdir leaseDir: %v", err)
	}
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.1", []byte("e1"), []byte("v1"), nil, false)
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.2", []byte("e2"), []byte("v2"), nil, false)
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.3", []byte("e3"), []byte("v3"), nil, false)
	ptr := createVersionFixture(t, appRoot, "1.0.0-alpha.4", []byte("e4"), []byte("v4"), nil, false)
	ptr.PreviousVersion = "1.0.0-alpha.3"
	if err := WriteCurrentPointerAtomic(appRoot, ptr); err != nil {
		t.Fatalf("write pointer: %v", err)
	}
	t.Setenv(envDataDir, dataDir)
	leaseJSON := fmt.Sprintf(`{"pid":%d,"role":"pty","version":"1.0.0-alpha.1"}`, os.Getpid())
	if err := os.WriteFile(filepath.Join(leaseDir, "pty-live.json"), []byte(leaseJSON), 0o600); err != nil {
		t.Fatalf("write lease: %v", err)
	}

	res, err := CleanupOldVersions(appRoot, ptr.Version, ptr.PreviousVersion)
	if err != nil {
		t.Fatalf("CleanupOldVersions: %v", err)
	}
	if !containsString(res.Kept, "1.0.0-alpha.1") {
		t.Fatalf("live host lease version must be kept, got kept=%v removed=%v", res.Kept, res.Removed)
	}
	if !containsString(res.Removed, "1.0.0-alpha.2") {
		t.Fatalf("unreferenced 1.0.0-alpha.2 must be removed, got removed=%v", res.Removed)
	}
}

func TestDrainHandoffBinaryHashUnchangedAndHandoffMode(t *testing.T) {
	t.Run("skips drain when rpc.hello binaryHash matches target neowarpd", func(t *testing.T) {
		appRoot := t.TempDir()
		verDir := filepath.Join(appRoot, versionsDirName, "2.0.0")
		if err := os.MkdirAll(verDir, 0o755); err != nil {
			t.Fatalf("mkdir verDir: %v", err)
		}
		daemonName := "neowarpd"
		if runtime.GOOS == "windows" {
			daemonName = "neowarpd.exe"
		}
		daemonPath := filepath.Join(verDir, daemonName)
		if err := os.WriteFile(daemonPath, []byte("deterministic-neowarpd-payload"), 0o755); err != nil {
			t.Fatalf("write daemon: %v", err)
		}
		wantHash, err := HashFileSHA256(daemonPath)
		if err != nil {
			t.Fatalf("HashFileSHA256: %v", err)
		}

		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		var drainCalled bool
		srvDone := make(chan error, 1)
		go func() {
			defer close(srvDone)
			r := bufio.NewReader(serverConn)
			line1, err := r.ReadBytes('\n')
			if err != nil {
				srvDone <- err
				return
			}
			var req1 shimRPCRequest
			if err := json.Unmarshal(line1, &req1); err != nil {
				srvDone <- err
				return
			}
			resp, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req1.ID,
				"result": map[string]any{
					"apiVersion": "1",
					"server":     "neowarpd",
					"binaryHash": wantHash,
					"features":   []string{"side-by-side-handoff"},
				},
			})
			_, _ = serverConn.Write(append(resp, '\n'))
			_ = serverConn.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
			if extra, rerr := r.ReadBytes('\n'); rerr == nil && len(extra) > 0 {
				drainCalled = true
			}
		}()

		opts := DrainHandoffOptions{
			AppRoot:       appRoot,
			TargetVersion: "2.0.0",
			Timeout:       2 * time.Second,
		}
		res, err := requestDrainOverStream(clientConn, opts, DrainHandoffResult{
			Protocol:      drainHandoffProtocol,
			AppRoot:       appRoot,
			TargetVersion: "2.0.0",
			PipeName:      DefaultDaemonPipeName,
		})
		_ = clientConn.Close()
		if srvErr := <-srvDone; srvErr != nil {
			t.Fatalf("mock server error: %v", srvErr)
		}
		if err != nil {
			t.Fatalf("requestDrainOverStream: %v", err)
		}
		if drainCalled {
			t.Fatal("daemon.drain must not be called when binaryHash matches target")
		}
		if res.Status != "unchanged" || res.RunningBinaryHash != wantHash || res.TargetBinaryHash != wantHash {
			t.Fatalf("unexpected unchanged result: %+v", res)
		}
	})

	t.Run("checks daemon.status fallback when rpc.hello omits binaryHash", func(t *testing.T) {
		appRoot := t.TempDir()
		verDir := filepath.Join(appRoot, versionsDirName, "2.0.1")
		if err := os.MkdirAll(verDir, 0o755); err != nil {
			t.Fatalf("mkdir verDir: %v", err)
		}
		daemonPath := filepath.Join(verDir, "neowarpd.exe")
		if err := os.WriteFile(daemonPath, []byte("same-neowarpd-status-fallback"), 0o755); err != nil {
			t.Fatalf("write daemon: %v", err)
		}
		wantHash, err := HashFileSHA256(daemonPath)
		if err != nil {
			t.Fatalf("HashFileSHA256: %v", err)
		}

		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		var gotMethods []string
		srvDone := make(chan error, 1)
		go func() {
			defer close(srvDone)
			r := bufio.NewReader(serverConn)
			for i := 0; i < 2; i++ {
				line, err := r.ReadBytes('\n')
				if err != nil {
					srvDone <- err
					return
				}
				var req shimRPCRequest
				if err := json.Unmarshal(line, &req); err != nil {
					srvDone <- err
					return
				}
				gotMethods = append(gotMethods, req.Method)
				var result map[string]any
				if req.Method == "rpc.hello" {
					result = map[string]any{"apiVersion": "1", "server": "neowarpd"}
				} else {
					result = map[string]any{"binaryHash": wantHash}
				}
				resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
				if _, err := serverConn.Write(append(resp, '\n')); err != nil {
					srvDone <- err
					return
				}
			}
		}()

		res, err := requestDrainOverStream(clientConn, DrainHandoffOptions{
			AppRoot:       appRoot,
			TargetVersion: "2.0.1",
			Timeout:       2 * time.Second,
		}, DrainHandoffResult{Protocol: drainHandoffProtocol, PipeName: DefaultDaemonPipeName})
		if srvErr := <-srvDone; srvErr != nil {
			t.Fatalf("mock server error: %v", srvErr)
		}
		if err != nil {
			t.Fatalf("requestDrainOverStream: %v", err)
		}
		if len(gotMethods) != 2 || gotMethods[0] != "rpc.hello" || gotMethods[1] != "daemon.status" {
			t.Fatalf("methods = %v, want [rpc.hello daemon.status]", gotMethods)
		}
		if res.Status != "unchanged" {
			t.Fatalf("status = %q, want unchanged", res.Status)
		}
	})

	t.Run("sends mode handoff and parses draining endpoint fields", func(t *testing.T) {
		appRoot := t.TempDir()
		verDir := filepath.Join(appRoot, versionsDirName, "2.1.0")
		if err := os.MkdirAll(verDir, 0o755); err != nil {
			t.Fatalf("mkdir verDir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(verDir, "neowarpd.exe"), []byte("new-neowarpd-v2"), 0o755); err != nil {
			t.Fatalf("write daemon: %v", err)
		}

		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		var gotDrainMode any
		srvDone := make(chan error, 1)
		go func() {
			defer close(srvDone)
			r := bufio.NewReader(serverConn)
			line1, err := r.ReadBytes('\n')
			if err != nil {
				srvDone <- err
				return
			}
			var req1 shimRPCRequest
			_ = json.Unmarshal(line1, &req1)
			resp1, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req1.ID,
				"result": map[string]any{
					"apiVersion": "1",
					"server":     "neowarpd",
					"binaryHash": "0000oldhash",
					"features":   []string{"hot-update-v1", "side-by-side-handoff"},
				},
			})
			_, _ = serverConn.Write(append(resp1, '\n'))

			line2, err := r.ReadBytes('\n')
			if err != nil {
				srvDone <- err
				return
			}
			var req2 struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.Unmarshal(line2, &req2)
			gotDrainMode = req2.Params["mode"]
			resp2, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req2.ID,
				"result": map[string]any{
					"drained_cleanly":           false,
					"busy":                      true,
					"active_chat_turns":         1,
					"handoff_accepted":          true,
					"draining_session_ids":      []string{"sess-a", "sess-b"},
					"draining_endpoint_kind":    "named_pipe",
					"draining_endpoint_address": `\\.\pipe\neowarp-ade-abc-drain-1`,
				},
			})
			_, _ = serverConn.Write(append(resp2, '\n'))
		}()

		res, err := requestDrainOverStream(clientConn, DrainHandoffOptions{
			AppRoot:       appRoot,
			TargetVersion: "2.1.0",
			Timeout:       2 * time.Second,
		}, DrainHandoffResult{Protocol: drainHandoffProtocol, PipeName: DefaultDaemonPipeName})
		if srvErr := <-srvDone; srvErr != nil {
			t.Fatalf("mock server error: %v", srvErr)
		}
		if err != nil {
			t.Fatalf("requestDrainOverStream: %v", err)
		}
		if gotDrainMode != "handoff" {
			t.Fatalf("drain mode = %v, want handoff", gotDrainMode)
		}
		if res.Status != "handoff" || !res.HandoffAccepted {
			t.Fatalf("unexpected handoff result: %+v", res)
		}
		if len(res.DrainingSessionIDs) != 2 || res.DrainingSessionIDs[0] != "sess-a" {
			t.Fatalf("draining_session_ids = %v, want [sess-a sess-b]", res.DrainingSessionIDs)
		}
		if res.DrainingEndpointWindows != `\\.\pipe\neowarp-ade-abc-drain-1` ||
			res.DrainingEndpointAddress != `\\.\pipe\neowarp-ade-abc-drain-1` {
			t.Fatalf("unexpected draining endpoints: %+v", res)
		}
	})

	t.Run("falls back to graceful when mode handoff returns RPC error", func(t *testing.T) {
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		var modes []string
		srvDone := make(chan error, 1)
		go func() {
			defer close(srvDone)
			r := bufio.NewReader(serverConn)
			line1, err := r.ReadBytes('\n')
			if err != nil {
				srvDone <- err
				return
			}
			var req1 shimRPCRequest
			_ = json.Unmarshal(line1, &req1)
			resp1, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req1.ID,
				"result": map[string]any{
					"apiVersion": "1",
					"server":     "neowarpd",
					"features":   []string{"side-by-side-handoff"},
				},
			})
			_, _ = serverConn.Write(append(resp1, '\n'))

			for i := 0; i < 2; i++ {
				line, err := r.ReadBytes('\n')
				if err != nil {
					srvDone <- err
					return
				}
				var req struct {
					ID     int            `json:"id"`
					Params map[string]any `json:"params"`
				}
				_ = json.Unmarshal(line, &req)
				m, _ := req.Params["mode"].(string)
				modes = append(modes, m)
				if m == "handoff" {
					errResp, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error":   map[string]any{"code": -32602, "message": "unsupported mode"},
					})
					_, _ = serverConn.Write(append(errResp, '\n'))
				} else {
					okResp, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result":  map[string]any{"drained_cleanly": true, "writer_lock_released": true},
					})
					_, _ = serverConn.Write(append(okResp, '\n'))
				}
			}
		}()

		res, err := requestDrainOverStream(clientConn, DrainHandoffOptions{
			TargetVersion: "2.2.0",
			Timeout:       2 * time.Second,
		}, DrainHandoffResult{Protocol: drainHandoffProtocol, PipeName: DefaultDaemonPipeName})
		if srvErr := <-srvDone; srvErr != nil {
			t.Fatalf("mock server error: %v", srvErr)
		}
		if err != nil {
			t.Fatalf("fallback drain failed: %v", err)
		}
		if len(modes) != 2 || modes[0] != "handoff" || modes[1] != "graceful" {
			t.Fatalf("drain modes = %v, want [handoff graceful]", modes)
		}
		if res.Status != "drained" {
			t.Fatalf("status = %q, want drained", res.Status)
		}
	})
}

func TestOldVersionGCIdentityAndCustomDataDir(t *testing.T) {
	if got := resolveVersionFromExePath(`C:\app\versions\1.2.3-alpha.1\neowarpd.exe`); got != "1.2.3-alpha.1" {
		t.Fatalf("resolveVersionFromExePath windows = %q, want 1.2.3-alpha.1", got)
	}
	if got := resolveVersionFromExePath(`/opt/neowarp/versions/2.0.0+abc/neowarp-pty`); got != "2.0.0+abc" {
		t.Fatalf("resolveVersionFromExePath unix = %q, want 2.0.0+abc", got)
	}
	if got := resolveVersionFromExePath(`/opt/neowarp/versions/../evil/neowarpd`); got != "" {
		t.Fatalf("resolveVersionFromExePath traversal = %q, want empty", got)
	}

	appRoot := t.TempDir()
	customDataDir := filepath.Join(t.TempDir(), "custom-data")
	leaseDir := filepath.Join(customDataDir, "run", "active-hosts")
	if err := os.MkdirAll(leaseDir, 0o755); err != nil {
		t.Fatalf("mkdir leaseDir: %v", err)
	}
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.1", []byte("e1"), []byte("v1"), nil, false)
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.2", []byte("e2"), []byte("v2"), nil, false)
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.3", []byte("e3"), []byte("v3"), nil, false)
	ptr := createVersionFixture(t, appRoot, "1.0.0-alpha.4", []byte("e4"), []byte("v4"), nil, false)
	ptr.PreviousVersion = "1.0.0-alpha.3"
	if err := WriteCurrentPointerAtomic(appRoot, ptr); err != nil {
		t.Fatalf("write pointer: %v", err)
	}

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	liveValid := fmt.Sprintf(`{"pid":%d,"role":"neowarpd","version":"1.0.0-alpha.1","exe_path":%q}`, os.Getpid(), selfExe)
	if err := os.WriteFile(filepath.Join(leaseDir, "neowarpd-valid.json"), []byte(liveValid), 0o600); err != nil {
		t.Fatalf("write valid lease: %v", err)
	}
	reusedPID := fmt.Sprintf(
		`{"pid":%d,"role":"pty","version":"1.0.0-alpha.2","exe_path":%q,"started_at_unix":1000}`,
		os.Getpid(),
		filepath.Join(t.TempDir(), "other.exe"),
	)
	if err := os.WriteFile(filepath.Join(leaseDir, "pty-reused.json"), []byte(reusedPID), 0o600); err != nil {
		t.Fatalf("write reused lease: %v", err)
	}

	t.Setenv(envDataDir, "")
	var stdout, stderr bytes.Buffer
	code := run([]string{"--shim-gc", "--app-root", appRoot, "--data-dir", customDataDir}, shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
	})
	if code != 0 {
		t.Fatalf("--shim-gc failed (%d): %s", code, stderr.String())
	}
	var res GCResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal gc result: %v", err)
	}
	if !containsString(res.Kept, "1.0.0-alpha.1") {
		t.Fatalf("custom --data-dir valid live lease must be kept, got kept=%v removed=%v", res.Kept, res.Removed)
	}
	if !containsString(res.Removed, "1.0.0-alpha.2") {
		t.Fatalf("PID-reused lease must NOT protect 1.0.0-alpha.2, got kept=%v removed=%v", res.Kept, res.Removed)
	}
}

func envSliceToMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			out[k] = v
		}
	}
	return out
}

func containsString(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

func TestShimSwitchVersionProtocolFlagsAndUpdatePoke(t *testing.T) {
	appRoot := t.TempDir()
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.1", []byte("exe1"), []byte("vt1"), []byte("c1"), true)
	_ = createVersionFixture(t, appRoot, "1.0.0-alpha.2", []byte("exe2"), []byte("vt2"), []byte("c2"), true)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"--shim-switch-version=1.0.0-alpha.1",
		"--app-root", appRoot,
	}, shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
	})
	if code != 0 {
		t.Fatalf("default --shim-switch-version failed (%d): %s", code, stderr.String())
	}
	pokePath := UpdatePokePath(appRoot)
	poke1, err := os.ReadFile(pokePath)
	if err != nil || len(strings.TrimSpace(string(poke1))) == 0 {
		t.Fatalf("expected current.poke after switch: body=%q err=%v", string(poke1), err)
	}
	ptr1, err := ReadCurrentPointer(appRoot)
	if err != nil {
		t.Fatalf("ReadCurrentPointer v1: %v", err)
	}
	if ptr1.PTYProtocolVersion != 0 || ptr1.AgentProtocolVersion != 0 {
		t.Fatalf("default protocol versions = (%d, %d), want (0, 0)",
			ptr1.PTYProtocolVersion, ptr1.AgentProtocolVersion)
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"--shim-switch-version=1.0.0-alpha.2",
		"--app-root", appRoot,
		"-pty-protocol-version", "2",
		"-agent-protocol-version", "3",
	}, shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
	})
	if code != 0 {
		t.Fatalf("protocol --shim-switch-version failed (%d): %s", code, stderr.String())
	}
	poke2, err := os.ReadFile(pokePath)
	if err != nil || string(poke2) == string(poke1) {
		t.Fatalf("expected updated current.poke nonce: poke1=%q poke2=%q err=%v",
			string(poke1), string(poke2), err)
	}
	ptr2, err := ReadCurrentPointer(appRoot)
	if err != nil {
		t.Fatalf("ReadCurrentPointer v2: %v", err)
	}
	if ptr2.Version != "1.0.0-alpha.2" || ptr2.PTYProtocolVersion != 2 || ptr2.AgentProtocolVersion != 3 {
		t.Fatalf("unexpected v2 pointer: %+v", ptr2)
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--shim-info", "--app-root", appRoot}, shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
	})
	if code != 0 {
		t.Fatalf("--shim-info failed (%d): %s", code, stderr.String())
	}
	var info struct {
		Version              string `json:"version"`
		PTYProtocolVersion   int    `json:"pty_protocol_version"`
		AgentProtocolVersion int    `json:"agent_protocol_version"`
		Verified             bool   `json:"verified"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
		t.Fatalf("unmarshal --shim-info: %v", err)
	}
	if info.Version != "1.0.0-alpha.2" || info.PTYProtocolVersion != 2 || info.AgentProtocolVersion != 3 || !info.Verified {
		t.Fatalf("unexpected --shim-info output: %+v", info)
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{
		"--shim-switch-version=1.0.0-alpha.1",
		"--app-root", appRoot,
		"-pty-protocol-version", "-1",
	}, shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
	})
	if code == 0 {
		t.Fatal("expected negative -pty-protocol-version to fail")
	}
	ptrAfterBad, err := ReadCurrentPointer(appRoot)
	if err != nil || ptrAfterBad.Version != "1.0.0-alpha.2" {
		t.Fatalf("current.json mutated after rejected flag: ptr=%+v err=%v", ptrAfterBad, err)
	}
}

func TestRunPostExitGCDoesNotDeleteHotSwappedActiveVersion(t *testing.T) {
	appRoot := t.TempDir()
	createVersionFixture(t, appRoot, "1.0.0-alpha.0", []byte("v0-exe"), []byte("v0-vt"), []byte("v0-conpty"), true)
	createVersionFixture(t, appRoot, "1.0.0-alpha.1", []byte("v1-exe"), []byte("v1-vt"), []byte("v1-conpty"), true)
	createVersionFixture(t, appRoot, "1.0.0-alpha.2", []byte("v2-exe"), []byte("v2-vt"), []byte("v2-conpty"), true)

	if _, err := SwitchVersion(appRoot, "1.0.0-alpha.1", SwitchOptions{}); err != nil {
		t.Fatalf("SwitchVersion v1: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run(nil, shimDeps{
		appRoot: appRoot,
		stdout:  &stdout,
		stderr:  &stderr,
		launcher: func(req LaunchRequest) (int, error) {
			if req.Target.Version != "1.0.0-alpha.1" {
				t.Fatalf("expected launch of v1, got %q", req.Target.Version)
			}
			if _, err := SwitchVersion(appRoot, "1.0.0-alpha.2", SwitchOptions{}); err != nil {
				t.Fatalf("SwitchVersion v2 during v1 run: %v", err)
			}
			return 0, nil
		},
	})
	if code != 0 {
		t.Fatalf("run() exited %d: %s", code, stderr.String())
	}

	for _, rel := range []string{
		filepath.Join("versions", "1.0.0-alpha.2", defaultTargetExe),
		filepath.Join("versions", "1.0.0-alpha.2", defaultGhosttyVTDLL),
		filepath.Join("versions", "1.0.0-alpha.1", defaultTargetExe),
	} {
		if _, err := os.Stat(filepath.Join(appRoot, rel)); err != nil {
			t.Fatalf("expected %s intact after hot-swap exit, err=%v", rel, err)
		}
	}

	res, err := CleanupOldVersions(appRoot, "1.0.0-alpha.0")
	if err != nil {
		t.Fatalf("CleanupOldVersions with stale keep: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appRoot, "versions", "1.0.0-alpha.2", defaultGhosttyVTDLL)); err != nil {
		t.Fatalf("CleanupOldVersions must always protect live current.json version v2: %v (res=%+v)", err, res)
	}
	if _, err := os.Stat(filepath.Join(appRoot, "versions", "1.0.0-alpha.1", defaultGhosttyVTDLL)); err != nil {
		t.Fatalf("CleanupOldVersions must always protect live current.json previous_version v1: %v (res=%+v)", err, res)
	}
}
