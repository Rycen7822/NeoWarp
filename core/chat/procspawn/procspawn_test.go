package procspawn

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAndResolveWindowsCmdShims(t *testing.T) {
	modernNpmCodex := strings.Join([]string{
		`@ECHO off`,
		`GOTO start`,
		`:find_dp0`,
		`SET dp0=%~dp0`,
		`EXIT /b`,
		`:start`,
		`SETLOCAL`,
		`CALL :find_dp0`,
		`IF EXIST "%dp0%\node.exe" (`,
		`  SET "_prog=%dp0%\node.exe"`,
		`) ELSE (`,
		`  SET "_prog=node"`,
		`)`,
		`endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & ` +
			`set PATHEXT=%PATHEXT:;.JS;=;% & "%_prog%"  "%dp0%\node_modules\@openai\codex\bin\codex.js" %*`,
	}, "\r\n")

	parsed, ok := ParseWindowsCmdShim(modernNpmCodex)
	if !ok || parsed.Kind != "node" || parsed.Script != `node_modules\@openai\codex\bin\codex.js` {
		t.Fatalf("ParseWindowsCmdShim modern npm = (%+v, %v)", parsed, ok)
	}

	pnpmBranched := strings.Join([]string{
		`@SETLOCAL`,
		`@IF NOT DEFINED NODE_PATH (`,
		`@SET "NODE_PATH=C:\pnpm\node_modules"`,
		`) ELSE (`,
		`@SET "NODE_PATH=C:\pnpm\node_modules;%NODE_PATH%"`,
		`)`,
		`@IF EXIST "%~dp0\node.exe" (`,
		`"%~dp0\node.exe" "%~dp0\..\cli.js" %*`,
		`) ELSE (`,
		`@SETLOCAL`,
		`@SET PATHEXT=%PATHEXT:;.JS;=;%`,
		`node "%~dp0\..\cli.js" %*`,
		`)`,
	}, "\r\n")
	parsedPnpm, ok := ParseWindowsCmdShim(pnpmBranched)
	if !ok || parsedPnpm.Kind != "node" || parsedPnpm.NodePathPrefix != `C:\pnpm\node_modules` {
		t.Fatalf("ParseWindowsCmdShim pnpm = (%+v, %v)", parsedPnpm, ok)
	}

	directShim := "@echo off\r\n\"%~dp0\\bin\\tool.exe\" %*\r\n"
	parsedDirect, ok := ParseWindowsCmdShim(directShim)
	if !ok || parsedDirect.Kind != "direct" || parsedDirect.Target != `bin\tool.exe` {
		t.Fatalf("ParseWindowsCmdShim direct = (%+v, %v)", parsedDirect, ok)
	}

	unsafeShim := "@echo off\r\n\"%~dp0\\D:evil.js\" %*\r\n"
	if _, ok := ParseWindowsCmdShim(unsafeShim); ok {
		t.Fatal("unsafe drive-relative shim path must be rejected")
	}

	files := map[string]string{
		`D:\bin\codex.cmd`: modernNpmCodex,
		`D:\bin\node_modules\@openai\codex\bin\codex.js`: "console.log('ok')",
		`D:\nvm\node.exe`:         "MZ",
		`D:\bin\custom.cmd`:       "@echo off\r\necho custom\r\n",
		`D:\sys\System32\cmd.exe`: "MZ",
	}
	isFile := func(p string) bool {
		for k := range files {
			if strings.EqualFold(k, p) {
				return true
			}
		}
		return false
	}
	readFile := func(p string) ([]byte, error) {
		for k, v := range files {
			if strings.EqualFold(k, p) {
				return []byte(v), nil
			}
		}
		return nil, os.ErrNotExist
	}

	env := []string{`Path=.;D:\bin;D:\nvm`, `SystemRoot=D:\sys`}
	res, err := resolveLaunch(LaunchSpec{
		Program: "codex",
		Args:    []string{"app-server"},
		BaseEnv: env,
	}, "windows", isFile, readFile)
	if err != nil {
		t.Fatalf("resolveLaunch codex: %v", err)
	}
	if res.ViaCmdFallback || !strings.EqualFold(res.Program, `D:\nvm\node.exe`) {
		t.Fatalf("expected direct node.exe bypass, got %+v", res)
	}
	if len(res.Args) != 2 || !strings.EqualFold(res.Args[0], `D:\bin\node_modules\@openai\codex\bin\codex.js`) || res.Args[1] != "app-server" {
		t.Fatalf("unexpected resolved args: %+v", res.Args)
	}

	fb, err := resolveLaunch(LaunchSpec{
		Program: "custom",
		Args:    []string{`hello "world" %TEMP%`},
		BaseEnv: env,
	}, "windows", isFile, readFile)
	if err != nil || !fb.ViaCmdFallback {
		t.Fatalf("expected cmd.exe fallback for unrecognized .cmd, got %+v err=%v", fb, err)
	}
	if !strings.Contains(fb.VerbatimCmdLine, `/d /v:off /s /c`) || !strings.Contains(fb.VerbatimCmdLine, `"^%"`) {
		t.Fatalf("unexpected cmd fallback quoting: %q", fb.VerbatimCmdLine)
	}

	if _, err := resolveLaunch(LaunchSpec{
		Program: "custom",
		Args:    []string{"line1\nline2"},
		BaseEnv: env,
	}, "windows", isFile, readFile); !errors.Is(err, ErrCmdLineBreak) {
		t.Fatalf("expected ErrCmdLineBreak for newline arg, got %v", err)
	}
}

func TestStrictWindowsPathBlocksCWDHijackAndEnvDedupAndSiblingNode(t *testing.T) {
	files := map[string]bool{
		`.\git.exe`:                     true,
		`C:\Program Files\Git\git.exe`:  true,
		`C:\Windows\System32\where.exe`: true,
	}
	isFile := func(p string) bool {
		for k := range files {
			if strings.EqualFold(k, p) {
				return true
			}
		}
		return false
	}

	env := []string{`PATH=.;relative\dir;"C:\Program Files\Git"`, `SystemRoot=C:\Windows`}
	got, ok := resolveWindowsPathExecutable("git", env, false, isFile)
	if !ok || !strings.EqualFold(got, `C:\Program Files\Git\git.exe`) {
		t.Fatalf("expected strict absolute PATH git.exe, got (%q, %v)", got, ok)
	}
	if _, ok := resolveWindowsPathExecutable("missing-tool", []string{`PATH=.`}, false, isFile); ok {
		t.Fatal("relative PATH '.' must never resolve missing-tool")
	}
	if _, err := resolveLaunch(LaunchSpec{
		Program: "missing-tool",
		BaseEnv: []string{`PATH=.`, `SystemRoot=C:\Windows`},
	}, "windows", isFile, func(string) ([]byte, error) { return nil, os.ErrNotExist }); !errors.Is(err, exec.ErrNotFound) ||
		strings.Contains(err.Error(), "System32") {
		t.Fatalf("missing bare program should return clean ErrNotFound without System32 fallback, got %v", err)
	}

	merged := OverlayEnv(
		[]string{"path=C:\\old", "agy_cli_disable_auto_update=false", "KEEP=1"},
		map[string]string{"PATH": "C:\\new", "AGY_CLI_DISABLE_AUTO_UPDATE": "true"},
		[]string{"keep"},
		true,
	)
	if v, ok := EnvLookup(merged, "PATH", true); !ok || v != `C:\new` {
		t.Fatalf("case-insensitive PATH overlay failed: %v", merged)
	}
	if v, ok := EnvLookup(merged, "AGY_CLI_DISABLE_AUTO_UPDATE", true); !ok || v != "true" {
		t.Fatalf("case-insensitive overlay failed: %v", merged)
	}
	if _, ok := EnvLookup(merged, "KEEP", true); ok {
		t.Fatalf("case-insensitive delete failed: %v", merged)
	}

	nvmDir := t.TempDir()
	nodeBin := filepath.Join(nvmDir, "node.exe")
	cliBin := filepath.Join(nvmDir, "pi.cmd")
	if err := os.WriteFile(nodeBin, []byte("stub"), 0o600); err != nil {
		t.Fatalf("write node stub: %v", err)
	}
	paired := WithSiblingNodeOnPath(cliBin, []string{`Path=C:\Other`}, "windows")
	pathVal, ok := EnvLookup(paired, "PATH", true)
	if !ok || !strings.HasPrefix(pathVal, nvmDir+";") {
		t.Fatalf("expected sibling node dir prepended to PATH, got %q", pathVal)
	}
}

func TestPrepareWSLCommandHygieneAndSpillover(t *testing.T) {
	hostEnv := []string{`SystemRoot=C:\Windows`, `WSLENV=PATH/p:HOME/u:EXISTING_VAR`}
	if _, err := PrepareWSLCommand(WSLSpec{GuestCWD: `C:\repo`, Program: "git"}, hostEnv); !errors.Is(err, ErrInvalidWSLCWD) {
		t.Fatalf("Windows cwd must fail with ErrInvalidWSLCWD, got %v", err)
	}
	if _, err := PrepareWSLCommand(WSLSpec{Program: "git; rm -rf /"}, hostEnv); !errors.Is(err, ErrInvalidWSLProgram) {
		t.Fatalf("shell metachar program must fail with ErrInvalidWSLProgram, got %v", err)
	}

	prep, err := PrepareWSLCommand(WSLSpec{
		Distro:   "Ubuntu",
		GuestCWD: "/home/dev/repo",
		Program:  "codex",
		Args:     []string{"app-server"},
		Env:      map[string]string{"Z_KEY": "z", "A_KEY": "a", "M_KEY": "m", "PATH": `C:\bad`, "TMP": `C:\tmp`},
	}, hostEnv)
	if err != nil {
		t.Fatalf("PrepareWSLCommand: %v", err)
	}
	if !strings.EqualFold(prep.HostDir, `C:\Windows`) {
		t.Fatalf("HostDir = %q, want C:\\Windows", prep.HostDir)
	}
	if utf8, ok := EnvLookup(prep.HostEnv, "WSL_UTF8", true); !ok || utf8 != "1" {
		t.Fatalf("expected WSL_UTF8=1, got %v", prep.HostEnv)
	}
	wslEnv, _ := EnvLookup(prep.HostEnv, "WSLENV", true)
	for _, forbidden := range []string{"PATH", "HOME", "TMP", "TEMP"} {
		if strings.Contains(strings.ToUpper(wslEnv), forbidden) {
			t.Fatalf("WSLENV must strip %s, got %q", forbidden, wslEnv)
		}
	}
	if wslEnv != "EXISTING_VAR:A_KEY:M_KEY:Z_KEY" {
		t.Fatalf("WSLENV order must be deterministic, got %q", wslEnv)
	}
	joined := strings.Join(prep.Args, " ")
	if !strings.Contains(joined, `cd "$1" && shift && exec "$@"`) || !strings.Contains(joined, "/home/dev/repo") {
		t.Fatalf("expected guest cd wrapper in args: %v", prep.Args)
	}

	longScript := "echo " + strings.Repeat("a", MaxWSLCommandLineChars+100)
	spilled, err := PrepareWSLCommand(WSLSpec{Script: longScript}, hostEnv)
	if err != nil || !spilled.Spilled || spilled.Stdin != longScript {
		t.Fatalf("expected long script stdin spillover, got spilled=%v err=%v", spilled.Spilled, err)
	}
	if _, err := PrepareWSLCommand(WSLSpec{Script: longScript, Input: "data"}, hostEnv); !errors.Is(err, ErrWSLScriptStdinOverlap) {
		t.Fatalf("expected ErrWSLScriptStdinOverlap, got %v", err)
	}

	filtered := FilterWSLPathExcludingWindowsMounts("/usr/local/bin:/mnt/c/Windows/System32:/home/dev/.local/bin:/mnt/d/tools")
	if filtered != "/usr/local/bin:/home/dev/.local/bin" {
		t.Fatalf("FilterWSLPathExcludingWindowsMounts = %q", filtered)
	}
}

func TestBuildWindowsCmdShimCommandLineAndResolveLaunchLengthLimit(t *testing.T) {
	okArg := strings.Repeat("a", MaxWindowsCmdLineChars-100)
	tail, err := BuildWindowsCmdShimCommandLine(`C:\tool.cmd`, []string{okArg})
	if err != nil {
		t.Fatalf("expected <= MaxWindowsCmdLineChars to succeed, got %v", err)
	}
	if len(tail) > MaxWindowsCmdLineChars {
		t.Fatalf("unexpected tail length %d > %d", len(tail), MaxWindowsCmdLineChars)
	}

	tooLongArg := strings.Repeat("a", MaxWindowsCmdLineChars)
	if _, err := BuildWindowsCmdShimCommandLine(`C:\tool.cmd`, []string{tooLongArg}); !errors.Is(err, ErrCmdLineTooLong) {
		t.Fatalf("expected ErrCmdLineTooLong from BuildWindowsCmdShimCommandLine, got %v", err)
	}

	files := map[string]string{
		`D:\bin\custom.cmd`:       "@echo off\r\necho custom\r\n",
		`D:\bin\codex.cmd`:        "@echo off\r\n\"%~dp0\\bin\\tool.exe\" %*\r\n",
		`D:\bin\bin\tool.exe`:     "MZ",
		`D:\sys\System32\cmd.exe`: "MZ",
	}
	isFile := func(p string) bool {
		for k := range files {
			if strings.EqualFold(k, p) {
				return true
			}
		}
		return false
	}
	readFile := func(p string) ([]byte, error) {
		for k, v := range files {
			if strings.EqualFold(k, p) {
				return []byte(v), nil
			}
		}
		return nil, os.ErrNotExist
	}
	env := []string{`Path=D:\bin`, `SystemRoot=D:\sys`}

	prefixLen := len(`"D:\sys\System32\cmd.exe" `)
	nearLimitArg := strings.Repeat("b", MaxWindowsCmdLineChars-prefixLen-len(`/d /v:off /s /c ""D:\bin\custom.cmd" ""`)+1)
	if _, err := resolveLaunch(LaunchSpec{
		Program: "custom",
		Args:    []string{nearLimitArg},
		BaseEnv: env,
	}, "windows", isFile, readFile); !errors.Is(err, ErrCmdLineTooLong) {
		t.Fatalf("expected ErrCmdLineTooLong for oversized cmd fallback VerbatimCmdLine, got %v", err)
	}

	directRes, err := resolveLaunch(LaunchSpec{
		Program: "codex",
		Args:    []string{tooLongArg},
		BaseEnv: env,
	}, "windows", isFile, readFile)
	if err != nil || directRes.ViaCmdFallback {
		t.Fatalf("direct shim bypass should not hit cmd.exe limit, got %+v err=%v", directRes, err)
	}
}

func TestPrepareWSLCommandRejectsMultiWordShellAndFiltersReservedEnv(t *testing.T) {
	hostEnv := []string{
		`SystemRoot=C:\Windows`,
		`PATH=C:\Windows\System32;D:\HostBin`,
		`HOME=C:\Users\dev`,
		`TMP=C:\Temp`,
		`TEMP=C:\Temp`,
		`WSLENV=EXISTING/u:PATH/p:HOME/u`,
		`WSL_UTF8=0`,
	}

	for _, bad := range []WSLSpec{
		{Program: "python3 evil.py"},
		{Program: "-c"},
		{Script: "echo hi", Shell: "sh;id"},
		{Script: "echo hi", Shell: "bash -x"},
	} {
		if _, err := PrepareWSLCommand(bad, hostEnv); !errors.Is(err, ErrInvalidWSLProgram) {
			t.Fatalf("PrepareWSLCommand(%+v) = %v, want ErrInvalidWSLProgram", bad, err)
		}
	}

	prep, err := PrepareWSLCommand(WSLSpec{
		Distro:   "Ubuntu",
		GuestCWD: "/home/dev/repo",
		Program:  "codex",
		Env: map[string]string{
			"PATH":     "/evil/guest/bin",
			"HOME":     "/evil/home",
			"TMP":      "/evil/tmp",
			"TEMP":     "/evil/temp",
			"wslenv":   "PATH/p:LEAK",
			"WSL_UTF8": "0",
			"SAFE_KEY": "ok",
		},
	}, hostEnv)
	if err != nil {
		t.Fatalf("PrepareWSLCommand valid: %v", err)
	}
	if p, ok := EnvLookup(prep.HostEnv, "PATH", true); !ok || p != `C:\Windows\System32;D:\HostBin` {
		t.Fatalf("spec.Env clobbered Windows PATH: got %q ok=%v", p, ok)
	}
	if h, ok := EnvLookup(prep.HostEnv, "HOME", true); !ok || h != `C:\Users\dev` {
		t.Fatalf("spec.Env clobbered Windows HOME: got %q ok=%v", h, ok)
	}
	if u, ok := EnvLookup(prep.HostEnv, "WSL_UTF8", true); !ok || u != "1" {
		t.Fatalf("WSL_UTF8 must stay 1, got %q ok=%v", u, ok)
	}
	if w, ok := EnvLookup(prep.HostEnv, "WSLENV", true); !ok || w != "EXISTING/u:SAFE_KEY" {
		t.Fatalf("WSLENV leaked reserved key: got %q ok=%v", w, ok)
	}
	for _, entry := range prep.HostEnv {
		if strings.HasPrefix(entry, "wslenv=") {
			t.Fatalf("lowercase wslenv leaked into HostEnv: %v", prep.HostEnv)
		}
	}
}

func TestResolveLaunchWSLRoutingPathStrippingAndInvalidCWD(t *testing.T) {
	files := map[string]bool{
		`D:\winbin\codex.cmd`: true,
		`D:\winbin\pi.cmd`:    true,
	}
	isFile := func(p string) bool {
		for k := range files {
			if strings.EqualFold(k, p) {
				return true
			}
		}
		return false
	}
	readFile := func(string) ([]byte, error) { return nil, os.ErrNotExist }

	baseEnv := []string{
		`SystemRoot=C:\Windows`,
		`PATH=D:\winbin;C:\Windows\System32`,
		`WSLENV=PATH/p:HOME/u:CLAUDE_CONFIG_DIR:KEEP_VAR`,
		`CLAUDE_CONFIG_DIR=C:\Users\dev\.claude`,
		`WSL_UTF8=0`,
	}

	res, err := resolveLaunch(LaunchSpec{
		Program:     "codex",
		Args:        []string{"app-server"},
		Dir:         "/home/dev/repo",
		WSLDistro:   "Ubuntu-24.04",
		BaseEnv:     baseEnv,
		EnvOverlay:  map[string]string{"CODEX_HOME": "/home/dev/.codex", "PATH": `D:\bad`},
		EnvToDelete: []string{"CLAUDE_CONFIG_DIR"},
	}, "windows", isFile, readFile)
	if err != nil {
		t.Fatalf("resolveLaunch WSL with CWD: %v", err)
	}
	if !strings.EqualFold(res.Program, `C:\Windows\System32\wsl.exe`) {
		t.Fatalf("WSL Program = %q, want wsl.exe", res.Program)
	}
	if !strings.EqualFold(res.Dir, `C:\Windows`) {
		t.Fatalf("WSL HostDir = %q, want C:\\Windows", res.Dir)
	}
	if res.ViaCmdFallback || res.VerbatimCmdLine != "" {
		t.Fatalf("WSL launch must not use cmd.exe fallback: %+v", res)
	}
	if len(res.Args) != 10 ||
		res.Args[0] != "-d" || res.Args[1] != "Ubuntu-24.04" ||
		res.Args[2] != "--exec" || res.Args[3] != "sh" || res.Args[4] != "-c" ||
		res.Args[6] != "neowarp-wsl" || res.Args[7] != "/home/dev/repo" ||
		res.Args[8] != "codex" || res.Args[9] != "app-server" {
		t.Fatalf("unexpected WSL args: %#v", res.Args)
	}
	script := res.Args[5]
	if !strings.Contains(script, `cd "$1" || exit $?; shift;`) ||
		!strings.Contains(script, `/mnt/[A-Za-z]|/mnt/[A-Za-z]/*`) ||
		!strings.Contains(script, `exec "$@"`) {
		t.Fatalf("WSL wrapper script missing cd or /mnt/ PATH filter: %q", script)
	}
	if utf8, ok := EnvLookup(res.Env, "WSL_UTF8", true); !ok || utf8 != "1" {
		t.Fatalf("expected WSL_UTF8=1, got %v", res.Env)
	}
	if _, ok := EnvLookup(res.Env, "CLAUDE_CONFIG_DIR", true); ok {
		t.Fatalf("expected CLAUDE_CONFIG_DIR deleted from HostEnv: %v", res.Env)
	}
	if wslEnv, ok := EnvLookup(res.Env, "WSLENV", true); !ok || wslEnv != "KEEP_VAR:CODEX_HOME" {
		t.Fatalf("WSLENV = (%q, %v), want KEEP_VAR:CODEX_HOME", wslEnv, ok)
	}

	probeRes, err := resolveLaunch(LaunchSpec{
		Program:   "pi",
		Args:      []string{"--mode", "rpc"},
		WSLDistro: "Ubuntu",
		BaseEnv:   baseEnv,
	}, "windows", isFile, readFile)
	if err != nil {
		t.Fatalf("resolveLaunch WSL without CWD: %v", err)
	}
	if len(probeRes.Args) != 12 || probeRes.Args[2] != "--cd" || probeRes.Args[3] != "~" ||
		probeRes.Args[8] != "neowarp-wsl" || probeRes.Args[9] != "pi" ||
		probeRes.Args[10] != "--mode" || probeRes.Args[11] != "rpc" {
		t.Fatalf("unexpected WSL no-CWD args: %#v", probeRes.Args)
	}
	if strings.Contains(probeRes.Args[7], `cd "$1"`) ||
		!strings.Contains(probeRes.Args[7], `/mnt/[A-Za-z]|/mnt/[A-Za-z]/*`) {
		t.Fatalf("no-CWD WSL wrapper script unexpected: %q", probeRes.Args[7])
	}

	for _, badDir := range []string{`C:\repo`, `relative/path`, `\\wsl.localhost\Ubuntu\home\dev`} {
		if _, err := resolveLaunch(LaunchSpec{
			Program:   "codex",
			Dir:       badDir,
			WSLDistro: "Ubuntu",
			BaseEnv:   baseEnv,
		}, "windows", isFile, readFile); !errors.Is(err, ErrInvalidWSLCWD) {
			t.Fatalf("WSL Dir %q error = %v, want ErrInvalidWSLCWD", badDir, err)
		}
	}
	if _, err := resolveLaunch(LaunchSpec{
		Program:   "codex; id",
		Dir:       "/home/dev",
		WSLDistro: "Ubuntu",
		BaseEnv:   baseEnv,
	}, "windows", isFile, readFile); !errors.Is(err, ErrInvalidWSLProgram) {
		t.Fatalf("invalid WSL program error = %v, want ErrInvalidWSLProgram", err)
	}

	gotPath := FilterWSLPathExcludingWindowsMounts(
		"/usr/local/bin:/mnt/c:/mnt/C/Windows/System32:/mnt/data/bin:/mnt/d/tools:/home/dev/.local/bin",
	)
	if gotPath != "/usr/local/bin:/mnt/data/bin:/home/dev/.local/bin" {
		t.Fatalf("FilterWSLPathExcludingWindowsMounts = %q", gotPath)
	}
}

func TestResolveLaunchEnvPathPrependHostAndWSL(t *testing.T) {
	isFile := func(p string) bool {
		return strings.EqualFold(p, `D:\winbin\codex.exe`) || p == "/usr/bin/codex"
	}
	readFile := func(string) ([]byte, error) { return nil, os.ErrNotExist }

	winRes, err := resolveLaunch(LaunchSpec{
		Program: "codex",
		Args:    []string{"--version"},
		Dir:     `D:\work`,
		BaseEnv: []string{`SystemRoot=C:\Windows`, `PATH=D:\winbin;C:\Windows\System32`},
		EnvOverlay: map[string]string{
			"CONDA_PREFIX": `D:\conda\envs\ml`,
			EnvPathPrepend: `D:\conda\envs\ml;D:\conda\envs\ml\Scripts`,
		},
	}, "windows", isFile, readFile)
	if err != nil {
		t.Fatalf("windows resolveLaunch: %v", err)
	}
	if gotPath, _ := EnvLookup(winRes.Env, "PATH", true); !strings.HasPrefix(gotPath, `D:\conda\envs\ml;D:\conda\envs\ml\Scripts;D:\winbin`) {
		t.Fatalf("windows PATH not prepended: %q", gotPath)
	}
	if _, leaked := EnvLookup(winRes.Env, EnvPathPrepend, true); leaked {
		t.Fatalf("%s must not leak into windows child env", EnvPathPrepend)
	}

	wslRes, err := resolveLaunch(LaunchSpec{
		Program:   "pi",
		Args:      []string{"--mode", "rpc"},
		Dir:       "/home/dev/proj",
		WSLDistro: "Ubuntu-24.04",
		BaseEnv:   []string{`SystemRoot=C:\Windows`, `PATH=D:\winbin`},
		EnvOverlay: map[string]string{
			"VIRTUAL_ENV":  "/home/dev/proj/.venv",
			EnvPathPrepend: "/home/dev/proj/.venv/bin",
		},
	}, "windows", isFile, readFile)
	if err != nil {
		t.Fatalf("wsl resolveLaunch: %v", err)
	}
	if !strings.Contains(wslRes.Args[5], "NEOWARP_PATH_PREPEND") {
		t.Fatalf("WSL wrapper script must prepend NEOWARP_PATH_PREPEND: %q", wslRes.Args[5])
	}
	if wslEnv, _ := EnvLookup(wslRes.Env, "WSLENV", true); !strings.Contains(wslEnv, EnvPathPrepend) || !strings.Contains(wslEnv, "VIRTUAL_ENV") {
		t.Fatalf("WSLENV missing runtime vars: %q", wslEnv)
	}

	emptyCWDRes, err := resolveLaunch(LaunchSpec{
		Program:   "pi",
		Args:      []string{"--version"},
		Dir:       "",
		WSLDistro: "Ubuntu-24.04",
		BaseEnv:   []string{`SystemRoot=C:\Windows`},
	}, "windows", isFile, readFile)
	if err != nil {
		t.Fatalf("wsl empty cwd resolveLaunch: %v", err)
	}
	joinedEmpty := strings.Join(emptyCWDRes.Args, " ")
	if !strings.Contains(joinedEmpty, "--cd ~ --exec") {
		t.Fatalf("WSL empty cwd must pass --cd ~ to avoid /mnt/c/Windows, got args: %v", emptyCWDRes.Args)
	}

	ensureRes, err := resolveLaunch(LaunchSpec{
		Program:   "pi",
		Args:      []string{"--mode", "rpc"},
		Dir:       "~/neowarp/bot/bot-abc",
		EnsureDir: true,
		WSLDistro: "Ubuntu-24.04",
		BaseEnv:   []string{`SystemRoot=C:\Windows`},
	}, "windows", isFile, readFile)
	if err != nil {
		t.Fatalf("wsl ensure dir resolveLaunch: %v", err)
	}
	joinedEnsure := strings.Join(ensureRes.Args, " ")
	if !strings.Contains(joinedEnsure, `mkdir -p "$d"`) || !strings.Contains(joinedEnsure, "~/neowarp/bot/bot-abc") {
		t.Fatalf("WSL ensure dir must expand ~ and mkdir -p: %v", ensureRes.Args)
	}
}
