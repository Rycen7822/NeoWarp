package shell

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

type fakeFileInfo struct {
	name  string
	isDir bool
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 128 }
func (f fakeFileInfo) Mode() fs.FileMode  { return 0o644 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.isDir }
func (f fakeFileInfo) Sys() any           { return nil }

func alwaysFileStat(name string) (os.FileInfo, error) {
	return fakeFileInfo{name: filepath.Base(name)}, nil
}

func TestEmbeddedAndStagedBootstrapScripts(t *testing.T) {
	for _, name := range allScriptNames {
		data, err := ScriptBytes(name)
		if err != nil {
			t.Fatalf("ScriptBytes(%q): %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("embedded script %q is empty", name)
		}
		if bytes.Contains(data, []byte("\r\n")) {
			t.Fatalf("embedded script %q must use pure LF line endings", name)
		}
	}

	dir := filepath.Join(t.TempDir(), "bootstrap")
	staged, err := StageBootstrapScripts(dir)
	if err != nil {
		t.Fatalf("StageBootstrapScripts: %v", err)
	}
	for _, p := range []string{staged.Pwsh, staged.Bash, staged.Zsh, staged.Fish, staged.WSLZshInit} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("staged file %q unreadable: %v", p, err)
		}
		if bytes.Contains(raw, []byte("\r\n")) {
			t.Fatalf("staged file %q contains CRLF", p)
		}
	}
}

func TestWSLZshCanonicalTTYLimitBoundaries(t *testing.T) {
	initBytes, err := WSLZshInitScript()
	if err != nil {
		t.Fatalf("WSLZshInitScript: %v", err)
	}
	flatInit := FlattenShellScript(string(initBytes))
	if flatInit == "" {
		t.Fatal("flattened wsl_zsh_init.sh must not be empty")
	}
	const prefixShell = " _neowarp_bootstrap_path='';"

	cases := []struct {
		name      string
		targetOS  string
		wantLimit int
	}{
		{name: "WSL Linux 4095/4096 boundary", targetOS: "linux", wantLimit: CanonicalTTYLimitLinux},
		{name: "macOS 1023/1024 boundary", targetOS: "darwin", wantLimit: CanonicalTTYLimitDarwin},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			builder := &WSLBootstrapBuilder{
				TargetOS: tc.targetOS,
				StatFunc: alwaysFileStat,
			}
			if got := builder.CanonicalLineLimit(); got != tc.wantLimit {
				t.Fatalf("CanonicalLineLimit() = %d, want %d", got, tc.wantLimit)
			}

			maxPayloadNoCR := tc.wantLimit - 1
			neededPathLen := maxPayloadNoCR - len(prefixShell) - len(flatInit)
			if neededPathLen <= 10 {
				t.Fatalf("flattened init too long (%d bytes) for limit %d", len(flatInit), tc.wantLimit)
			}

			exactFitPath := "/" + strings.Repeat("a", neededPathLen-1)
			fitPayload, err := builder.BuildZshInitInput(exactFitPath)
			if err != nil {
				t.Fatalf("BuildZshInitInput(exactFit): %v", err)
			}
			if fitPayload.UsedFallback {
				t.Fatalf("expected payload of %d bytes (+CR=%d <= %d) to use direct source, got fallback %q",
					len(fitPayload.Command), fitPayload.EscapedBytesWithCR, tc.wantLimit, fitPayload.FallbackReason)
			}
			if len(fitPayload.Command) != maxPayloadNoCR {
				t.Fatalf("Command len = %d, want %d", len(fitPayload.Command), maxPayloadNoCR)
			}
			if fitPayload.EscapedBytesWithCR != tc.wantLimit {
				t.Fatalf("EscapedBytesWithCR = %d, want %d", fitPayload.EscapedBytesWithCR, tc.wantLimit)
			}
			if fitPayload.WireBytes[len(fitPayload.WireBytes)-1] != '\r' {
				t.Fatal("WireBytes must terminate with trailing CR")
			}
			if !strings.HasPrefix(fitPayload.Command, " _neowarp_bootstrap_path='") {
				t.Fatalf("expected direct bootstrap path prefix, got %q", fitPayload.Command[:40])
			}

			overflowPath := exactFitPath + "b"
			fbPayload, err := builder.BuildZshInitInput(overflowPath)
			if err != nil {
				t.Fatalf("BuildZshInitInput(overflow): %v", err)
			}
			if !fbPayload.UsedFallback || fbPayload.FallbackReason != FallbackLineLimitExceeded {
				t.Fatalf("expected line-limit fallback at %d+CR bytes, got UsedFallback=%v reason=%q",
					tc.wantLimit, fbPayload.UsedFallback, fbPayload.FallbackReason)
			}
			if !strings.HasPrefix(fbPayload.Command, " unset _neowarp_bootstrap_path;") {
				t.Fatalf("expected unset fallback prefix, got %q", fbPayload.Command[:40])
			}
			if fbPayload.EscapedBytesWithCR > tc.wantLimit {
				t.Fatalf("fallback wire length %d exceeds limit %d", fbPayload.EscapedBytesWithCR, tc.wantLimit)
			}

			quotePath := "/" + strings.Repeat("a", neededPathLen-3) + "'"
			quotePayload, err := builder.BuildZshInitInput(quotePath)
			if err != nil {
				t.Fatalf("BuildZshInitInput(quotePath): %v", err)
			}
			if !quotePayload.UsedFallback || quotePayload.FallbackReason != FallbackLineLimitExceeded {
				t.Fatalf("expected escaped single-quote expansion to trigger limit fallback, got %+v", quotePayload)
			}
		})
	}
}

func TestWSLZshMissingScriptFallback(t *testing.T) {
	builder := NewWSLBootstrapBuilder(t.TempDir())

	t.Run("missing file path", func(t *testing.T) {
		p, err := builder.BuildZshInitInput(filepath.Join(t.TempDir(), "does-not-exist.sh"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !p.UsedFallback || p.FallbackReason != FallbackScriptMissing {
			t.Fatalf("expected FallbackScriptMissing, got UsedFallback=%v reason=%q", p.UsedFallback, p.FallbackReason)
		}
		if !strings.HasPrefix(p.Command, " unset _neowarp_bootstrap_path;") {
			t.Fatalf("unexpected fallback command: %q", p.Command)
		}
	})

	t.Run("empty path", func(t *testing.T) {
		p, err := builder.BuildZshInitInput("")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !p.UsedFallback || p.FallbackReason != FallbackScriptMissing {
			t.Fatalf("expected FallbackScriptMissing for empty path, got %+v", p)
		}
	})

	t.Run("directory path rejected as script", func(t *testing.T) {
		p, err := builder.BuildZshInitInput(t.TempDir())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !p.UsedFallback || p.FallbackReason != FallbackScriptMissing {
			t.Fatalf("expected FallbackScriptMissing for directory, got %+v", p)
		}
	})

	t.Run("NUL byte rejected", func(t *testing.T) {
		if _, err := builder.BuildZshInitInput("/tmp/bad\x00path.sh"); !errors.Is(err, ErrContainsNUL) {
			t.Fatalf("expected ErrContainsNUL, got %v", err)
		}
	})
}

func TestBuildWSLENVSingleSlashAndUnsetOmission(t *testing.T) {
	hostEnv := map[string]string{
		"TERM_PROGRAM":        "NeoWarp",
		"NEOWARP_INITIAL_CWD": `D:\dev\NeoWarp`,
		"EMPTY_VAR":           "",
	}
	got, err := BuildWSLENV(
		[]WSLENVEntry{
			{Name: "TERM_PROGRAM", Flags: "u"},
			{Name: "NEOWARP_INITIAL_CWD", Flags: "pu"},
			{Name: "UNSET_VAR", Flags: "u"},
			{Name: "EMPTY_VAR", Flags: "u"},
			{Name: "TERM_PROGRAM", Flags: "u"},
		},
		hostEnv,
		"EXISTING_VAR/u::TERM_PROGRAM/u:EXTRA_PATH/lu",
	)
	if err != nil {
		t.Fatalf("BuildWSLENV: %v", err)
	}
	want := "TERM_PROGRAM/u:NEOWARP_INITIAL_CWD/pu:EXISTING_VAR/u:EXTRA_PATH/lu"
	if got != want {
		t.Fatalf("BuildWSLENV = %q, want %q", got, want)
	}
	if strings.Contains(got, "/p/u") || strings.Contains(got, "::") {
		t.Fatalf("WSLENV contains invalid formatting: %q", got)
	}

	if _, err := BuildWSLENV([]WSLENVEntry{{Name: "FOO", Flags: "p/u"}}, nil, ""); err == nil {
		t.Fatal("expected double-slash WSLENV flags \"p/u\" to be rejected")
	}
	if _, err := BuildWSLENV([]WSLENVEntry{{Name: "FOO", Flags: "z"}}, nil, ""); err == nil {
		t.Fatal("expected invalid WSLENV flag \"z\" to be rejected")
	}
	if _, err := BuildWSLENV([]WSLENVEntry{{Name: "BAD=NAME", Flags: "u"}}, nil, ""); err == nil {
		t.Fatal("expected invalid WSLENV variable name to be rejected")
	}
}

func TestWSLBootstrapBuilderSingleCommandAndEarlyPromptState(t *testing.T) {
	stagedDir := filepath.Join(t.TempDir(), "bootstrap")
	if _, err := StageBootstrapScripts(stagedDir); err != nil {
		t.Fatalf("StageBootstrapScripts: %v", err)
	}

	builder := NewWSLBootstrapBuilder(stagedDir)
	plan, err := builder.BuildCommand(terminal.SessionLaunchSpec{
		SessionID:        "sess-wsl-1",
		Host:             terminal.HostWSL,
		WSLDistro:        "Ubuntu-24.04",
		CWD:              `D:\dev\NeoWarp-go`,
		ShellIntegration: true,
		Env:              []string{"USER_CUSTOM=1", "NEOWARP_INPUT_MODE=warp", "WSLENV=USER_CUSTOM/u"},
	})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}

	if len(plan.Argv) < 8 || plan.Argv[0] != "wsl.exe" {
		t.Fatalf("unexpected argv: %v", plan.Argv)
	}
	joined := strings.Join(plan.Argv, " ")
	for _, want := range []string{
		"--distribution Ubuntu-24.04",
		"--cd /mnt/d/dev/NeoWarp-go",
		"--shell-type standard",
		"--exec /bin/sh -c",
		"NEOWARP_ZSH_INIT",
		"POWERLEVEL9K_INSTANT_PROMPT=off",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv missing %q: %v", want, plan.Argv)
		}
	}
	if !strings.Contains(plan.WSLENV, "NEOWARP_INITIAL_CWD/pu") ||
		!strings.Contains(plan.WSLENV, "NEOWARP_INPUT_MODE/u") ||
		!strings.Contains(plan.WSLENV, "USER_CUSTOM/u") {
		t.Fatalf("unexpected WSLENV: %q", plan.WSLENV)
	}
	if plan.ZshInit == nil || plan.ZshInit.UsedFallback {
		t.Fatalf("expected direct-source ZshInit for staged dir, got %+v", plan.ZshInit)
	}

	p := NewOSCParser(WithHostTarget(terminal.HostWSL))
	var got7 []terminal.OSC7Event
	var got133 []terminal.OSC133Event
	p.Feed([]byte(plan.EarlyPromptState), terminal.ShellIntegrationHooks{
		OnOSC7:   func(ev terminal.OSC7Event) { got7 = append(got7, ev) },
		OnOSC133: func(ev terminal.OSC133Event) { got133 = append(got133, ev) },
	})
	if len(got7) != 1 || got7[0].Path != "/mnt/d/dev/NeoWarp-go" {
		t.Fatalf("early prompt OSC7 = %+v, want /mnt/d/dev/NeoWarp-go", got7)
	}
	if len(got133) != 1 || got133[0].Kind != terminal.OSC133PromptStart || got133[0].Params["neowarp_init"] != "1" {
		t.Fatalf("early prompt OSC133 = %+v", got133)
	}

	homePlan, err := builder.BuildCommand(terminal.SessionLaunchSpec{
		Host:             terminal.HostWSL,
		WSLDistro:        "Ubuntu",
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("BuildCommand(home): %v", err)
	}
	if !strings.Contains(strings.Join(homePlan.Argv, " "), "--cd ~") {
		t.Fatalf("expected --cd ~ for empty CWD, got %v", homePlan.Argv)
	}
	if strings.Contains(homePlan.WSLENV, "NEOWARP_INITIAL_CWD") {
		t.Fatalf("WSLENV must omit unset NEOWARP_INITIAL_CWD, got %q", homePlan.WSLENV)
	}

	if _, err := builder.BuildCommand(terminal.SessionLaunchSpec{
		Host:      terminal.HostWSL,
		WSLDistro: "--exec",
	}); err == nil {
		t.Fatal("expected leading-dash WSL distro to be rejected")
	}
}

func TestShellEscapingAndPathConversion(t *testing.T) {
	posix, err := QuotePOSIX(`/tmp/o'brien/$(rm -rf /)`)
	if err != nil {
		t.Fatalf("QuotePOSIX: %v", err)
	}
	if want := `'/tmp/o'\''brien/$(rm -rf /)'`; posix != want {
		t.Fatalf("QuotePOSIX = %q, want %q", posix, want)
	}

	fish, err := QuoteFish(`a\b'c`)
	if err != nil {
		t.Fatalf("QuoteFish: %v", err)
	}
	if want := `'a\\b\'c'`; fish != want {
		t.Fatalf("QuoteFish = %q, want %q", fish, want)
	}

	pwsh, err := QuotePowerShell(`C:\Users\O'Brien\pwsh.ps1`)
	if err != nil {
		t.Fatalf("QuotePowerShell: %v", err)
	}
	if want := `'C:\Users\O''Brien\pwsh.ps1'`; pwsh != want {
		t.Fatalf("QuotePowerShell = %q, want %q", pwsh, want)
	}

	pathCases := map[string]string{
		`C:\Users\dev\file.sh`:                  `/mnt/c/Users/dev/file.sh`,
		`D:\`:                                   `/mnt/d`,
		`E:`:                                    `/mnt/e`,
		`\\?\D:\dev\NeoWarp`:                    `/mnt/d/dev/NeoWarp`,
		`\\wsl$\Ubuntu\home\dev\proj`:           `/home/dev/proj`,
		`\\wsl.localhost\Ubuntu-24.04\home\dev`: `/home/dev`,
		`\\?\UNC\wsl.localhost\Ubuntu\var\log`:  `/var/log`,
		`\\wsl.localhost\Ubuntu`:                `/`,
		`/home/already/linux`:                   `/home/already/linux`,
	}
	for in, want := range pathCases {
		if got := ConvertWindowsPathToWSL(in); got != want {
			t.Errorf("ConvertWindowsPathToWSL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBootstrapperPrepareLaunch(t *testing.T) {
	stagedDir := filepath.Join(t.TempDir(), "bootstrap")
	if _, err := StageBootstrapScripts(stagedDir); err != nil {
		t.Fatalf("StageBootstrapScripts: %v", err)
	}
	b := NewBootstrapper(stagedDir)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.PrepareLaunch(ctx, terminal.SessionLaunchSpec{Host: terminal.HostLocal}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	sshSpec := terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		ShellIntegration: true,
		SSH:              &terminal.SSHSpec{Host: "example.com"},
	}
	gotSSH, err := b.PrepareLaunch(context.Background(), sshSpec)
	if err != nil {
		t.Fatalf("PrepareLaunch(ssh): %v", err)
	}
	if len(gotSSH.Command) != 0 {
		t.Fatalf("PrepareLaunch must not inject local shell command for SSH spec: %v", gotSSH.Command)
	}

	gotPwsh, err := b.PrepareLaunch(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("PrepareLaunch(pwsh): %v", err)
	}
	if len(gotPwsh.Command) == 0 || gotPwsh.Command[0] != "pwsh" {
		t.Fatalf("expected pwsh launch command, got %v", gotPwsh.Command)
	}

	gotBarePS, err := b.PrepareLaunch(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		Command:          []string{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`},
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("PrepareLaunch(bare powershell): %v", err)
	}
	if len(gotBarePS.Command) < 6 || gotBarePS.Command[0] != `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe` ||
		!strings.Contains(strings.Join(gotBarePS.Command, " "), "pwsh.ps1") {
		t.Fatalf("expected bootstrapped powershell command preserving exe, got %v", gotBarePS.Command)
	}

	gotCustom, err := b.PrepareLaunch(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellPwsh,
		Command:          []string{"pwsh", "-Command", "echo hi"},
		ShellIntegration: true,
	})
	if err != nil {
		t.Fatalf("PrepareLaunch(custom args): %v", err)
	}
	if len(gotCustom.Command) != 3 || gotCustom.Command[2] != "echo hi" {
		t.Fatalf("custom command with user args must not be rewritten, got %v", gotCustom.Command)
	}
}

func findNonWSLBash() (string, bool) {
	if runtime.GOOS != "windows" {
		p, err := exec.LookPath("bash")
		return p, err == nil
	}
	if gitPath, err := exec.LookPath("git"); err == nil {
		gitRoot := filepath.Dir(filepath.Dir(gitPath))
		for _, rel := range []string{filepath.Join("usr", "bin", "bash.exe"), filepath.Join("bin", "bash.exe")} {
			candidate := filepath.Join(gitRoot, rel)
			if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
				return candidate, true
			}
		}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		lower := strings.ToLower(p)
		if !strings.Contains(lower, "system32") && !strings.Contains(lower, "windowsapps") {
			return p, true
		}
	}
	return "", false
}

func TestBashPromptCommandArrayEmptyFirstElement(t *testing.T) {
	bashBin, ok := findNonWSLBash()
	if !ok {
		t.Skip("non-WSL bash not available; skipping live bash PROMPT_COMMAND array test")
	}

	stagedDir := filepath.Join(t.TempDir(), "bootstrap")
	staged, err := StageBootstrapScripts(stagedDir)
	if err != nil {
		t.Fatalf("StageBootstrapScripts: %v", err)
	}

	testScript := `
set -u
hook_calls=0
hook_seen_exit=-1
user_hook() {
    hook_seen_exit=$?
    hook_calls=$((hook_calls + 1))
}
PROMPT_COMMAND=('' 'user_hook')
PS1='$ '
source "$1"
# Re-sourcing must be idempotent.
source "$1"

printf 'PC_COUNT=%d\n' "${#PROMPT_COMMAND[@]}"
for item in "${PROMPT_COMMAND[@]}"; do
    printf 'PC_ITEM=%s\n' "$item"
done

# Simulate initial prompt cycle.
for item in "${PROMPT_COMMAND[@]}"; do
    eval "$item"
done

# Simulate first real command failing with exit code 7.
BASH_COMMAND='false'
__neowarp_debug_trap
(exit 7)
for item in "${PROMPT_COMMAND[@]}"; do
    eval "$item"
done

printf 'HOOK_CALLS=%d\n' "$hook_calls"
printf 'HOOK_SEEN_EXIT=%d\n' "$hook_seen_exit"
printf 'PS1_VAL=%s\n' "$PS1"
`
	cmd := exec.Command(bashBin, "--noprofile", "--norc", "-c", testScript, "test-bash", filepath.ToSlash(staged.Bash))
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"HISTFILE=/dev/null",
		"HOSTNAME=testhost",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash test failed: %v\noutput:\n%s", err, string(out))
	}
	text := string(out)

	if !strings.Contains(text, "PC_COUNT=3") {
		t.Fatalf("expected 3 PROMPT_COMMAND elements [start, user_hook, end], got:\n%s", text)
	}
	if !strings.Contains(text, "PC_ITEM=__neowarp_precmd_start") ||
		!strings.Contains(text, "PC_ITEM=user_hook") ||
		!strings.Contains(text, "PC_ITEM=__neowarp_precmd_end") {
		t.Fatalf("PROMPT_COMMAND lost user_hook or hooks:\n%s", text)
	}
	if !strings.Contains(text, "HOOK_CALLS=2") {
		t.Fatalf("expected user_hook to run twice, got:\n%s", text)
	}
	if !strings.Contains(text, "HOOK_SEEN_EXIT=7") {
		t.Fatalf("expected user_hook to observe preserved exit code 7, got:\n%s", text)
	}
	if !strings.Contains(text, "]133;A") || !strings.Contains(text, "]133;B") {
		t.Fatalf("expected PS1 wrapped with 133;A and 133;B, got:\n%s", text)
	}

	p := NewOSCParser(WithHostTarget(terminal.HostLocal))
	var osc7 []terminal.OSC7Event
	var osc133 []terminal.OSC133Event
	p.Feed(out, terminal.ShellIntegrationHooks{
		OnOSC7:   func(ev terminal.OSC7Event) { osc7 = append(osc7, ev) },
		OnOSC133: func(ev terminal.OSC133Event) { osc133 = append(osc133, ev) },
	})
	if len(osc7) < 2 {
		t.Fatalf("expected >= 2 OSC7 events from bash prompt cycles, got %d", len(osc7))
	}
	var sawC, sawD7 bool
	for _, ev := range osc133 {
		if ev.Kind == terminal.OSC133CommandExecuted {
			sawC = true
		}
		if ev.Kind == terminal.OSC133CommandFinished && ev.ExitCode != nil && *ev.ExitCode == 7 {
			sawD7 = true
		}
	}
	if !sawC || !sawD7 {
		t.Fatalf("expected OSC 133;C and 133;D;7 from first real command, got %+v", osc133)
	}
}

func TestPowerShellScriptOSC7And133(t *testing.T) {
	psBin, err := exec.LookPath("pwsh")
	if err != nil {
		if runtime.GOOS == "windows" {
			psBin, err = exec.LookPath("powershell")
		}
	}
	if err != nil {
		t.Skip("pwsh/powershell not available; skipping live PowerShell bootstrap test")
	}

	stagedDir := filepath.Join(t.TempDir(), "bootstrap")
	staged, err := StageBootstrapScripts(stagedDir)
	if err != nil {
		t.Fatalf("StageBootstrapScripts: %v", err)
	}

	quotedPath, err := QuotePowerShell(staged.Pwsh)
	if err != nil {
		t.Fatalf("QuotePowerShell: %v", err)
	}
	script := strings.Join([]string{
		"function global:prompt { 'CUSTOM_PROMPT> ' }",
		". " + quotedPath,
		". " + quotedPath,
		"$first = prompt",
		"$global:__NeoWarpCommandExecuted = $true",
		"$global:LASTEXITCODE = 5",
		"cmd /c exit 5 2>$null",
		"$null = Test-Path 'C:\\__neowarp_nonexistent_path_for_test__'",
		"$ErrorActionPreference = 'SilentlyContinue'",
		"Write-Error 'boom'",
		"$second = prompt",
		"[Console]::Write($first + $second)",
		"Write-Output ('LASTEXIT=' + $global:LASTEXITCODE)",
	}, "; ")

	cmd := exec.Command(psBin, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("powershell bootstrap test failed: %v\noutput:\n%s", err, string(out))
	}
	text := string(out)
	if !strings.Contains(text, "CUSTOM_PROMPT> ") {
		t.Fatalf("pwsh.ps1 did not preserve original prompt:\n%s", text)
	}
	if !strings.Contains(text, "LASTEXIT=5") {
		t.Fatalf("pwsh.ps1 did not preserve $LASTEXITCODE=5:\n%s", text)
	}

	p := NewOSCParser(WithHostTarget(terminal.HostLocal))
	var osc7 []terminal.OSC7Event
	var osc133 []terminal.OSC133Event
	p.Feed(out, terminal.ShellIntegrationHooks{
		OnOSC7:   func(ev terminal.OSC7Event) { osc7 = append(osc7, ev) },
		OnOSC133: func(ev terminal.OSC133Event) { osc133 = append(osc133, ev) },
	})
	if len(osc7) < 2 {
		t.Fatalf("expected >= 2 OSC7 events from pwsh prompt, got %d", len(osc7))
	}
	var sawA, sawB, sawD5 bool
	for _, ev := range osc133 {
		switch ev.Kind {
		case terminal.OSC133PromptStart:
			sawA = true
		case terminal.OSC133CommandStart:
			sawB = true
		case terminal.OSC133CommandFinished:
			if ev.ExitCode != nil && *ev.ExitCode == 5 {
				sawD5 = true
			}
		}
	}
	if !sawA || !sawB || !sawD5 {
		t.Fatalf("expected OSC 133 A, B, and D;5 from pwsh.ps1, got %+v", osc133)
	}
}
