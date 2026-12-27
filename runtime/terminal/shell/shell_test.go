package shell

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

func TestOSCParserOSC7NormalizationAndDecoding(t *testing.T) {
	fixedTime := time.Date(2026, 12, 12, 1, 2, 3, 0, time.UTC)

	tests := []struct {
		name       string
		hostTarget terminal.HostTarget
		input      string
		wantHost   string
		wantPath   string
	}{
		{
			name:       "windows drive path with BEL and percent encoding",
			hostTarget: terminal.HostLocal,
			input:      "\x1b]7;file://DESKTOP-01/C:/Users/%E5%BE%90/My%20Projects/a+b%251\x07",
			wantHost:   "DESKTOP-01",
			wantPath:   `C:\Users\徐\My Projects\a+b%1`,
		},
		{
			name:       "windows drive root with ST",
			hostTarget: terminal.HostLocal,
			input:      "\x1b]7;file://DESKTOP-01/e:/\x1b\\",
			wantHost:   "DESKTOP-01",
			wantPath:   `E:\`,
		},
		{
			name:       "windows UNC path",
			hostTarget: terminal.HostLocal,
			input:      "\x1b]7;file:////fileserver/team%20share/docs\x07",
			wantHost:   "",
			wantPath:   `\\fileserver\team share\docs`,
		},
		{
			name:       "wsl linux path with spaces and utf8",
			hostTarget: terminal.HostWSL,
			input:      "\x1b]7;file://ubuntu-host/home/dev/my%20repo/%E6%B5%8B%E8%AF%95/\x07",
			wantHost:   "ubuntu-host",
			wantPath:   "/home/dev/my repo/测试",
		},
		{
			name:       "wsl keeps /mnt drive path as linux path",
			hostTarget: terminal.HostWSL,
			input:      "\x1b]7;file://ubuntu-host/mnt/d/dev/NeoWarp\x1b\\",
			wantHost:   "ubuntu-host",
			wantPath:   "/mnt/d/dev/NeoWarp",
		},
		{
			name:       "wsl normalizes windows drive URI to /mnt path",
			hostTarget: terminal.HostWSL,
			input:      "\x1b]7;file://DESKTOP/D:/dev/NeoWarp\x07",
			wantHost:   "DESKTOP",
			wantPath:   "/mnt/d/dev/NeoWarp",
		},
		{
			name:       "wsl unwraps wsl.localhost UNC path",
			hostTarget: terminal.HostWSL,
			input:      "\x1b]7;file:////wsl.localhost/Ubuntu/home/dev/app\x07",
			wantHost:   "",
			wantPath:   "/home/dev/app",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := NewOSCParser(
				WithSessionID("sess-1"),
				WithHostTarget(tc.hostTarget),
				WithClock(func() time.Time { return fixedTime }),
			)
			var got []terminal.OSC7Event
			p.Feed([]byte(tc.input), terminal.ShellIntegrationHooks{
				OnOSC7: func(ev terminal.OSC7Event) { got = append(got, ev) },
			})
			if len(got) != 1 {
				t.Fatalf("expected 1 OSC7 event, got %d", len(got))
			}
			if got[0].SessionID != "sess-1" {
				t.Fatalf("session_id = %q, want sess-1", got[0].SessionID)
			}
			if got[0].Host != tc.wantHost {
				t.Fatalf("host = %q, want %q", got[0].Host, tc.wantHost)
			}
			if got[0].Path != tc.wantPath {
				t.Fatalf("path = %q, want %q", got[0].Path, tc.wantPath)
			}
			if !got[0].Timestamp.Equal(fixedTime) {
				t.Fatalf("timestamp = %v, want %v", got[0].Timestamp, fixedTime)
			}
		})
	}
}

func TestOSCParserOSC133AndTitles(t *testing.T) {
	p := NewOSCParser(WithSessionID("s-42"))
	var marks []terminal.OSC133Event
	var titles []string

	stream := strings.Join([]string{
		"\x1b]0;NeoWarp - main\x07",
		"\x1b]133;A;neowarp_init=1;k=i\x07",
		"prompt$ ",
		"\x1b]133;B\x1b\\",
		"echo ok\r\n",
		"\x1b]133;C\x07",
		"ok\r\n",
		"\x1b]133;D;0;aid=99\x07",
		"\x1b]133;D;127\x1b\\",
		"\x1b]133;D;aid=noexit\x07",
		"\x1b]133;D\x07",
		"\x1b]2;Done\x1b\\",
	}, "")

	p.Feed([]byte(stream), terminal.ShellIntegrationHooks{
		OnOSC133: func(ev terminal.OSC133Event) { marks = append(marks, ev) },
		OnTitle:  func(title string) { titles = append(titles, title) },
	})

	if !reflect.DeepEqual(titles, []string{"NeoWarp - main", "Done"}) {
		t.Fatalf("titles = %v, want [NeoWarp - main Done]", titles)
	}
	if len(marks) != 7 {
		t.Fatalf("expected 7 OSC133 events, got %d: %+v", len(marks), marks)
	}

	if marks[0].Kind != terminal.OSC133PromptStart ||
		marks[0].Params["neowarp_init"] != "1" || marks[0].Params["k"] != "i" {
		t.Fatalf("unexpected mark[0]: %+v", marks[0])
	}
	if marks[1].Kind != terminal.OSC133CommandStart || marks[1].Params != nil {
		t.Fatalf("unexpected mark[1]: %+v", marks[1])
	}
	if marks[2].Kind != terminal.OSC133CommandExecuted {
		t.Fatalf("unexpected mark[2]: %+v", marks[2])
	}
	if marks[3].Kind != terminal.OSC133CommandFinished || marks[3].ExitCode == nil ||
		*marks[3].ExitCode != 0 || marks[3].Params["aid"] != "99" {
		t.Fatalf("unexpected mark[3]: %+v", marks[3])
	}
	if marks[4].Kind != terminal.OSC133CommandFinished || marks[4].ExitCode == nil ||
		*marks[4].ExitCode != 127 {
		t.Fatalf("unexpected mark[4]: %+v", marks[4])
	}
	if marks[5].Kind != terminal.OSC133CommandFinished || marks[5].ExitCode != nil ||
		marks[5].Params["aid"] != "noexit" {
		t.Fatalf("unexpected mark[5]: %+v", marks[5])
	}
	if marks[6].Kind != terminal.OSC133CommandFinished || marks[6].ExitCode != nil {
		t.Fatalf("unexpected mark[6]: %+v", marks[6])
	}
}

func TestOSCParserStreamingByteByByteAndSplitTerminators(t *testing.T) {
	payload := "plain \xd1\x9d output \x1b[32mgreen\x1b[0m" +
		"\x1b]7;file://box/home/dev/proj%201\x1b\\" +
		"\x1b]133;A\x07user@box$ \x1b]133;B\x1b\\" +
		"\x1b]133;C\x07running...\x1b]133;D;42\x1b\\"

	for _, chunkSize := range []int{1, 2, 3, 5, 7, 13} {
		p := NewOSCParser(WithHostTarget(terminal.HostWSL))
		var osc7 []terminal.OSC7Event
		var osc133 []terminal.OSC133Event
		hooks := terminal.ShellIntegrationHooks{
			OnOSC7:   func(ev terminal.OSC7Event) { osc7 = append(osc7, ev) },
			OnOSC133: func(ev terminal.OSC133Event) { osc133 = append(osc133, ev) },
		}

		data := []byte(payload)
		for i := 0; i < len(data); i += chunkSize {
			end := i + chunkSize
			if end > len(data) {
				end = len(data)
			}
			p.Feed(data[i:end], hooks)
		}

		if len(osc7) != 1 || osc7[0].Path != "/home/dev/proj 1" {
			t.Fatalf("chunkSize=%d: osc7 = %+v, want 1 event with /home/dev/proj 1", chunkSize, osc7)
		}
		if len(osc133) != 4 {
			t.Fatalf("chunkSize=%d: expected 4 OSC133 events, got %d", chunkSize, len(osc133))
		}
		if osc133[3].ExitCode == nil || *osc133[3].ExitCode != 42 {
			t.Fatalf("chunkSize=%d: expected exit code 42, got %+v", chunkSize, osc133[3])
		}
	}
}

func TestOSCParserAbortOversizeAndResetRecovery(t *testing.T) {
	p := NewOSCParser(WithMaxPayloadBytes(32), WithHostTarget(terminal.HostWSL))
	var osc7 []terminal.OSC7Event
	var osc133 []terminal.OSC133Event
	hooks := terminal.ShellIntegrationHooks{
		OnOSC7:   func(ev terminal.OSC7Event) { osc7 = append(osc7, ev) },
		OnOSC133: func(ev terminal.OSC133Event) { osc133 = append(osc133, ev) },
	}

	p.Feed([]byte("\x1b]7;file://host/aborted\x18\x1b]133;A\x07"), hooks)
	p.Feed([]byte("\x1b]7;file://host/"+strings.Repeat("a", 64)+"\x07\x1b]7;file://h/ok\x07"), hooks)
	p.Feed([]byte("\x1b]133;D;9"), hooks)
	p.Reset()
	p.Feed([]byte("\x1b]133;C\x07"), hooks)
	p.Feed([]byte("\x1b]7;file://h/ok\x07\x1b]133;D;0\x07\x1b]0;title\x07"), terminal.ShellIntegrationHooks{})

	if len(osc7) != 1 || osc7[0].Path != "/ok" {
		t.Fatalf("osc7 = %+v, want single /ok event", osc7)
	}
	if len(osc133) != 2 ||
		osc133[0].Kind != terminal.OSC133PromptStart ||
		osc133[1].Kind != terminal.OSC133CommandExecuted {
		t.Fatalf("osc133 = %+v, want [prompt_start, command_executed]", osc133)
	}
}

func TestConvertWindowsPathToWSLEdgeCasesAndOSC7UNCClean(t *testing.T) {
	wslCases := []struct {
		in   string
		want string
	}{
		{`\\?\Unc\wsl.localhost\Ubuntu\home\me`, `/home/me`},
		{`\\.\UNC\wsl$\Ubuntu\home\me`, `/home/me`},
		{`C:\dev\a\..\b`, `/mnt/c/dev/b`},
		{`C:\dev\\sub\`, `/mnt/c/dev/sub`},
		{`C:\`, `/mnt/c`},
	}
	for _, tc := range wslCases {
		if got := ConvertWindowsPathToWSL(tc.in); got != tc.want {
			t.Errorf("ConvertWindowsPathToWSL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	oscCases := []struct {
		uri    string
		target terminal.HostTarget
		want   string
	}{
		{"file://localhost//server/share/a/../b", terminal.HostLocal, `\\server\share\b`},
		{"file://localhost//server/share//sub", terminal.HostLocal, `\\server\share\sub`},
		{"file://localhost/C:/foo/../bar", terminal.HostWSL, `/mnt/c/bar`},
	}
	for _, tc := range oscCases {
		_, got, ok := NormalizeOSC7Path(tc.uri, tc.target)
		if !ok || got != tc.want {
			t.Errorf("NormalizeOSC7Path(%q, %s) = (%q, %v), want %q", tc.uri, tc.target, got, ok, tc.want)
		}
	}
}

func TestOSCParserTerminalBasicFixture(t *testing.T) {
	fixtureDir := filepath.Join("..", "..", "..", "fixtures", "terminal")
	rawBin, err := os.ReadFile(filepath.Join(fixtureDir, "osc7-osc133-sgr-basic.bin"))
	if err != nil {
		t.Fatalf("read fixture bin: %v", err)
	}
	rawExpected, err := os.ReadFile(filepath.Join(fixtureDir, "osc7-osc133-sgr-basic.expected.json"))
	if err != nil {
		t.Fatalf("read fixture expected json: %v", err)
	}

	var expected struct {
		ExpectedOSC7URI      string `json:"expected_osc7_uri"`
		ExpectedOSC133Events []struct {
			Marker   string `json:"marker"`
			Kind     string `json:"kind"`
			ExitCode *int   `json:"exit_code"`
		} `json:"expected_osc133_events"`
	}
	if err := json.Unmarshal(rawExpected, &expected); err != nil {
		t.Fatalf("unmarshal fixture expected json: %v", err)
	}

	p := NewOSCParser(WithSessionID("fixture-basic"), WithHostTarget(terminal.HostWSL))
	var osc7 []terminal.OSC7Event
	var osc133 []terminal.OSC133Event
	p.Feed(rawBin, terminal.ShellIntegrationHooks{
		OnOSC7:   func(ev terminal.OSC7Event) { osc7 = append(osc7, ev) },
		OnOSC133: func(ev terminal.OSC133Event) { osc133 = append(osc133, ev) },
	})

	if len(osc7) != 1 {
		t.Fatalf("expected 1 OSC7 event, got %d: %+v", len(osc7), osc7)
	}
	if osc7[0].RawURI != expected.ExpectedOSC7URI {
		t.Fatalf("osc7 raw_uri = %q, want %q", osc7[0].RawURI, expected.ExpectedOSC7URI)
	}
	if osc7[0].Host != "localhost" || osc7[0].Path != "/workspace/neowarp" {
		t.Fatalf("osc7 host/path = (%q, %q), want (localhost, /workspace/neowarp)", osc7[0].Host, osc7[0].Path)
	}

	if len(expected.ExpectedOSC133Events) != 4 {
		t.Fatalf("fixture expected_osc133_events len = %d, want 4", len(expected.ExpectedOSC133Events))
	}
	if len(osc133) < len(expected.ExpectedOSC133Events) {
		t.Fatalf("expected at least %d OSC133 events, got %d: %+v", len(expected.ExpectedOSC133Events), len(osc133), osc133)
	}
	for i, want := range expected.ExpectedOSC133Events {
		got := osc133[i]
		if string(got.Kind) != want.Kind {
			t.Fatalf("osc133[%d] (marker %s) kind = %q, want %q", i, want.Marker, got.Kind, want.Kind)
		}
		if want.ExitCode == nil {
			if got.ExitCode != nil {
				t.Fatalf("osc133[%d] (marker %s) exit_code = %d, want nil", i, want.Marker, *got.ExitCode)
			}
		} else if got.ExitCode == nil || *got.ExitCode != *want.ExitCode {
			t.Fatalf("osc133[%d] (marker %s) exit_code = %v, want %d", i, want.Marker, got.ExitCode, *want.ExitCode)
		}
	}
	if len(osc133) != 6 ||
		osc133[4].Kind != terminal.OSC133PromptStart ||
		osc133[5].Kind != terminal.OSC133CommandStart {
		t.Fatalf("unexpected trailing prompt OSC133 events: %+v", osc133[4:])
	}
}

func TestOSCParserOSC1337EnvAllowlistClearAndGuards(t *testing.T) {
	b64 := func(s string) string {
		return base64.StdEncoding.EncodeToString([]byte(s))
	}

	rawLines := strings.Join([]string{
		"CONDA_DEFAULT_ENV=ml-env",
		"CONDA_PROMPT_MODIFIER=(ml=1) ",
		"VIRTUAL_ENV=/work/.venv",
		"UV_PYTHON=3.12",
		"PNPM_HOME=/opt/pnpm",
		"GOPATH=/go",
		"RUSTUP_TOOLCHAIN=stable",
		"AWS_SECRET_ACCESS_KEY=super-secret",
		"OPENAI_API_KEY=sk-secret",
		"PATH=/evil/bin",
		"NODE_ENV=",
		"MALFORMED_LINE",
	}, "\n") + "\n"

	oversized := "GOPATH=" + strings.Repeat("a", maxOSC1337EnvDecodedBytes)
	stream := strings.Join([]string{
		"\x1b]1337;CurrentDir=/tmp\x07",
		"\x1b]1337;NeoWarpEnv=!!!invalid-base64!!!\x07",
		"\x1b]1337;NeoWarpEnv=" + b64(oversized) + "\x07",
		"\x1b]1337;NeoWarpEnv=" + b64(rawLines) + "\x07",
		"\x1b]1337;NeoWarpEnv=" + b64("NVM_BIN=/nvm/bin\r\nSECRET=1\r\n") + "\x1b\\",
		"\x1b]1337;NeoWarpEnv=\x07",
	}, "")

	wantFirst := map[string]string{
		"CONDA_DEFAULT_ENV":     "ml-env",
		"CONDA_PROMPT_MODIFIER": "(ml=1) ",
		"VIRTUAL_ENV":           "/work/.venv",
		"UV_PYTHON":             "3.12",
		"PNPM_HOME":             "/opt/pnpm",
		"GOPATH":                "/go",
		"RUSTUP_TOOLCHAIN":      "stable",
	}
	wantSecond := map[string]string{
		"NVM_BIN": "/nvm/bin",
	}

	for _, chunkSize := range []int{1, 5, len(stream)} {
		p := NewOSCParser()
		var got []map[string]string
		hooks := terminal.ShellIntegrationHooks{
			OnEnv: func(env map[string]string) {
				got = append(got, env)
			},
		}
		data := []byte(stream)
		for i := 0; i < len(data); i += chunkSize {
			end := i + chunkSize
			if end > len(data) {
				end = len(data)
			}
			p.Feed(data[i:end], hooks)
		}
		if len(got) != 3 {
			t.Fatalf("chunkSize=%d: got %d OnEnv events, want 3: %+v", chunkSize, len(got), got)
		}
		if !reflect.DeepEqual(got[0], wantFirst) {
			t.Fatalf("chunkSize=%d: got[0] = %+v, want %+v", chunkSize, got[0], wantFirst)
		}
		if !reflect.DeepEqual(got[1], wantSecond) {
			t.Fatalf("chunkSize=%d: got[1] = %+v, want %+v", chunkSize, got[1], wantSecond)
		}
		if len(got[2]) != 0 {
			t.Fatalf("chunkSize=%d: got[2] = %+v, want empty clear map", chunkSize, got[2])
		}
	}

	pNil := NewOSCParser()
	pNil.Feed([]byte(stream), terminal.ShellIntegrationHooks{})
}

func TestBootstrapScriptsEmitAndClearOSC1337Env(t *testing.T) {
	stagedDir := filepath.Join(t.TempDir(), "bootstrap")
	staged, err := StageBootstrapScripts(stagedDir)
	if err != nil {
		t.Fatalf("StageBootstrapScripts: %v", err)
	}

	t.Run("pwsh", func(t *testing.T) {
		psBin, lookErr := exec.LookPath("pwsh")
		if lookErr != nil && runtime.GOOS == "windows" {
			psBin, lookErr = exec.LookPath("powershell")
		}
		if lookErr != nil {
			t.Skip("pwsh/powershell not available")
		}
		quotedPath, err := QuotePowerShell(staged.Pwsh)
		if err != nil {
			t.Fatalf("QuotePowerShell: %v", err)
		}
		script := strings.Join([]string{
			"function global:prompt { 'P> ' }",
			". " + quotedPath,
			"$env:CONDA_DEFAULT_ENV = 'ml'",
			"$env:VIRTUAL_ENV = 'D:\\proj\\.venv'",
			"$env:AWS_SECRET_ACCESS_KEY = 'top-secret'",
			"$out1 = prompt",
			"Remove-Item Env:CONDA_DEFAULT_ENV, Env:VIRTUAL_ENV -ErrorAction SilentlyContinue",
			"$out2 = prompt",
			"$out3 = prompt",
			"[Console]::Write($out1 + $out2 + $out3)",
		}, "; ")
		cmd := exec.Command(psBin, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
			"TEMP=" + t.TempDir(),
			"TMP=" + t.TempDir(),
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("pwsh script failed: %v\n%s", err, string(out))
		}
		var envs []map[string]string
		NewOSCParser().Feed(out, terminal.ShellIntegrationHooks{
			OnEnv: func(env map[string]string) { envs = append(envs, env) },
		})
		if len(envs) != 2 {
			t.Fatalf("expected 2 OnEnv events (set + clear, idle skipped), got %d: %+v", len(envs), envs)
		}
		if envs[0]["CONDA_DEFAULT_ENV"] != "ml" || envs[0]["VIRTUAL_ENV"] != `D:\proj\.venv` ||
			envs[0]["NEOWARP_SHELL"] != "pwsh" {
			t.Fatalf("envs[0] = %+v, want conda/venv/pwsh", envs[0])
		}
		if _, leaked := envs[0]["AWS_SECRET_ACCESS_KEY"]; leaked {
			t.Fatalf("secret leaked in envs[0]: %+v", envs[0])
		}
		if envs[1]["CONDA_DEFAULT_ENV"] != "" || envs[1]["VIRTUAL_ENV"] != "" ||
			envs[1]["NEOWARP_SHELL"] != "pwsh" {
			t.Fatalf("envs[1] = %+v, want cleared conda/venv with pwsh shell marker", envs[1])
		}
	})

	t.Run("bash", func(t *testing.T) {
		bashBin, ok := findNonWSLBash()
		if !ok {
			t.Skip("non-WSL bash not available")
		}
		testScript := `
set -u
PS1='$ '
source "$1"
VIRTUAL_ENV='/work/.venv'
PNPM_HOME='/opt/pnpm'
SECRET_TOKEN='never-emit'
__neowarp_precmd_end
unset VIRTUAL_ENV PNPM_HOME
__neowarp_precmd_end
__neowarp_precmd_end
`
		cmd := exec.Command(bashBin, "--noprofile", "--norc", "-c", testScript, "test-env", filepath.ToSlash(staged.Bash))
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"HOSTNAME=testhost",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash script failed: %v\n%s", err, string(out))
		}
		var envs []map[string]string
		NewOSCParser().Feed(out, terminal.ShellIntegrationHooks{
			OnEnv: func(env map[string]string) { envs = append(envs, env) },
		})
		if len(envs) != 2 {
			t.Fatalf("expected 2 OnEnv events (set + clear, idle skipped), got %d: %+v", len(envs), envs)
		}
		if envs[0]["VIRTUAL_ENV"] != "/work/.venv" || envs[0]["PNPM_HOME"] != "/opt/pnpm" ||
			envs[0]["NEOWARP_SHELL"] != "bash" || envs[0]["HOME"] == "" {
			t.Fatalf("envs[0] = %+v, want venv/pnpm/bash/HOME", envs[0])
		}
		if _, leaked := envs[0]["SECRET_TOKEN"]; leaked {
			t.Fatalf("secret leaked in envs[0]: %+v", envs[0])
		}
		if envs[1]["VIRTUAL_ENV"] != "" || envs[1]["PNPM_HOME"] != "" ||
			envs[1]["NEOWARP_SHELL"] != "bash" {
			t.Fatalf("envs[1] = %+v, want cleared venv/pnpm with bash shell marker", envs[1])
		}
	})
}

func TestOSCParserOSC1337CompRoundTripAndGuards(t *testing.T) {
	b64 := func(s string) string {
		return base64.StdEncoding.EncodeToString([]byte(s))
	}
	validPayload := "ID=7\tSTART=4\tLEN=2\n" +
		"C\tcheckout\tcheckout\tcheckout branch\tsh\n" +
		"C\tcherry-pick\tcherry-pick\tapply commits\tsh\n"
	emptyPayload := "ID=8\tSTART=-1\tLEN=0\n"
	noIDPayload := "START=0\tLEN=1\nC\tfoo\tfoo\t\tsh\n"
	oversized := "ID=9\tSTART=0\tLEN=1\nC\t" + strings.Repeat("a", maxOSC1337CompDecodedBytes) + "\n"

	stream := strings.Join([]string{
		"\x1b]1337;NeoWarpComp=!!!bad!!!\x07",
		"\x1b]1337;NeoWarpComp=" + b64(noIDPayload) + "\x07",
		"\x1b]1337;NeoWarpComp=" + b64(oversized) + "\x07",
		"\x1b]1337;NeoWarpComp=" + b64(validPayload) + "\x07",
		"\x1b]1337;NeoWarpComp=" + b64(emptyPayload) + "\x1b\\",
	}, "")

	for _, chunkSize := range []int{1, 13, len(stream)} {
		var got []terminal.NativeCompletionResponse
		p := NewOSCParser()
		hooks := terminal.ShellIntegrationHooks{
			OnComp: func(resp terminal.NativeCompletionResponse) {
				got = append(got, resp)
			},
		}
		for i := 0; i < len(stream); i += chunkSize {
			end := i + chunkSize
			if end > len(stream) {
				end = len(stream)
			}
			p.Feed([]byte(stream[i:end]), hooks)
		}
		if len(got) != 2 {
			t.Fatalf("chunkSize=%d: got %d OnComp events, want 2: %+v", chunkSize, len(got), got)
		}
		if got[0].RequestID != 7 || got[0].ReplaceStart != 4 || got[0].ReplaceLength != 2 || len(got[0].Candidates) != 2 {
			t.Fatalf("chunkSize=%d: got[0] = %+v", chunkSize, got[0])
		}
		if got[0].Candidates[0].InsertText != "checkout" || got[0].Candidates[0].Detail != "checkout branch" {
			t.Fatalf("chunkSize=%d: got[0].Candidates[0] = %+v", chunkSize, got[0].Candidates[0])
		}
		if got[1].RequestID != 8 || len(got[1].Candidates) != 0 {
			t.Fatalf("chunkSize=%d: got[1] = %+v", chunkSize, got[1])
		}
	}
}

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

func TestShellScriptVersionAndReloadIdempotency(t *testing.T) {
	stagedDir := filepath.Join(t.TempDir(), "bootstrap")
	staged, err := StageBootstrapScripts(stagedDir)
	if err != nil {
		t.Fatalf("StageBootstrapScripts: %v", err)
	}

	kinds := []terminal.ShellKind{
		terminal.ShellPwsh,
		terminal.ShellBash,
		terminal.ShellZsh,
		terminal.ShellFish,
	}
	for _, kind := range kinds {
		ver := ScriptVersion(kind)
		if len(ver) != 8 {
			t.Fatalf("ScriptVersion(%s) = %q, want 8-char hex", kind, ver)
		}
		raw, err := os.ReadFile(staged.PathForShell(kind))
		if err != nil {
			t.Fatalf("read staged %s: %v", kind, err)
		}
		src := string(raw)
		if strings.Contains(src, scriptVerPlaceholder) {
			t.Fatalf("staged %s still contains placeholder %s", kind, scriptVerPlaceholder)
		}
		if !strings.Contains(src, ver) {
			t.Fatalf("staged %s missing version %s", kind, ver)
		}
		if !strings.Contains(src, "NW_RELOAD") {
			t.Fatalf("staged %s missing NW_RELOAD sentinel", kind)
		}
	}
	if got := ScriptVersion(terminal.ShellCmd); got != "" {
		t.Fatalf("ScriptVersion(cmd) = %q, want empty", got)
	}

	if bashBin, ok := findNonWSLBash(); ok {
		testScript := `
set -u
user_hook() { :; }
PROMPT_COMMAND=('user_hook')
PS1='$ '
source "$1"
NW_RELOAD
for item in "${PROMPT_COMMAND[@]}"; do eval "$item"; done
printf 'PC_COUNT=%d\n' "${#PROMPT_COMMAND[@]}"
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
			t.Fatalf("bash NW_RELOAD failed: %v\n%s", err, string(out))
		}
		if !strings.Contains(string(out), "PC_COUNT=3") {
			t.Fatalf("bash NW_RELOAD corrupted PROMPT_COMMAND:\n%s", string(out))
		}
		p := NewOSCParser(WithHostTarget(terminal.HostLocal))
		var gotVer string
		p.Feed(out, terminal.ShellIntegrationHooks{
			OnEnv: func(env map[string]string) {
				if v := env["NEOWARP_SHELL_INTEGRATION_VER"]; v != "" {
					gotVer = v
				}
			},
		})
		if want := ScriptVersion(terminal.ShellBash); gotVer != want {
			t.Fatalf("bash NeoWarpEnv version = %q, want %q", gotVer, want)
		}
	}

	psBin, psErr := exec.LookPath("pwsh")
	if psErr != nil && runtime.GOOS == "windows" {
		psBin, psErr = exec.LookPath("powershell")
	}
	if psErr == nil {
		quoted, err := QuotePowerShell(staged.Pwsh)
		if err != nil {
			t.Fatalf("QuotePowerShell: %v", err)
		}
		script := strings.Join([]string{
			"function global:prompt { 'CUSTOM_RELOAD> ' }",
			". " + quoted,
			"$null = prompt",
			"NW_RELOAD",
			"$out = prompt",
			"[Console]::Write($out)",
		}, "; ")
		cmd := exec.Command(psBin, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("pwsh NW_RELOAD failed: %v\n%s", err, string(out))
		}
		if !strings.Contains(string(out), "CUSTOM_RELOAD> ") {
			t.Fatalf("pwsh NW_RELOAD lost custom prompt:\n%s", string(out))
		}
		p := NewOSCParser(WithHostTarget(terminal.HostLocal))
		var gotVer string
		p.Feed(out, terminal.ShellIntegrationHooks{
			OnEnv: func(env map[string]string) {
				if v := env["NEOWARP_SHELL_INTEGRATION_VER"]; v != "" {
					gotVer = v
				}
			},
		})
		if want := ScriptVersion(terminal.ShellPwsh); gotVer != want {
			t.Fatalf("pwsh NeoWarpEnv version = %q, want %q", gotVer, want)
		}
	}
}

func TestShellBootstrapOverlayStagingVersionReloadAndConcurrency(t *testing.T) {
	t.Cleanup(func() {
		SetBootstrapOverlayDir("")
	})

	SetBootstrapOverlayDir("")
	basePwshVer := ScriptVersion(terminal.ShellPwsh)
	baseBashVer := ScriptVersion(terminal.ShellBash)
	baseZshVer := ScriptVersion(terminal.ShellZsh)

	dataDir := t.TempDir()
	overlayDir := filepath.Join(dataDir, "plugins", "bootstrap")
	if err := os.MkdirAll(overlayDir, 0o755); err != nil {
		t.Fatalf("mkdir overlay dir: %v", err)
	}

	pwshOverride := filepath.Join(overlayDir, ScriptNamePwsh)
	bashOverride := filepath.Join(overlayDir, ScriptNameBash)
	zshEmpty := filepath.Join(overlayDir, ScriptNameZsh)
	if err := os.WriteFile(pwshOverride, []byte("# overlay v1\r\n$v = '__NEOWARP_SCRIPT_VER__'\r\n"), 0o600); err != nil {
		t.Fatalf("write pwsh overlay: %v", err)
	}
	if err := os.WriteFile(bashOverride, []byte("# bash overlay\nVER='__NEOWARP_SCRIPT_VER__'\n"), 0o600); err != nil {
		t.Fatalf("write bash overlay: %v", err)
	}
	if err := os.WriteFile(zshEmpty, []byte("   \r\n  "), 0o600); err != nil {
		t.Fatalf("write empty zsh overlay: %v", err)
	}

	SetBootstrapOverlayDir(dataDir)
	verPwshV1 := ScriptVersion(terminal.ShellPwsh)
	verBashV1 := ScriptVersion(terminal.ShellBash)
	if len(verPwshV1) != 8 || verPwshV1 == basePwshVer {
		t.Fatalf("pwsh overlay version = %q, want 8-hex distinct from base %q", verPwshV1, basePwshVer)
	}
	if len(verBashV1) != 8 || verBashV1 == baseBashVer {
		t.Fatalf("bash overlay version = %q, want 8-hex distinct from base %q", verBashV1, baseBashVer)
	}
	if got := ScriptVersion(terminal.ShellZsh); got != baseZshVer {
		t.Fatalf("empty zsh overlay must fall back to base %q, got %q", baseZshVer, got)
	}

	bootDir := filepath.Join(dataDir, "bootstrap")
	staged, err := StageBootstrapScripts(bootDir)
	if err != nil {
		t.Fatalf("StageBootstrapScripts with overlay: %v", err)
	}
	stagedPwsh, err := os.ReadFile(staged.Pwsh)
	if err != nil {
		t.Fatalf("read staged pwsh: %v", err)
	}
	if bytes.Contains(stagedPwsh, []byte("\r\n")) ||
		strings.Contains(string(stagedPwsh), scriptVerPlaceholder) ||
		!strings.Contains(string(stagedPwsh), verPwshV1) ||
		!strings.Contains(string(stagedPwsh), "# overlay v1") {
		t.Fatalf("staged pwsh overlay mismatch: %q (ver=%s)", string(stagedPwsh), verPwshV1)
	}
	bytesPwsh, err := ScriptBytes(ScriptNamePwsh)
	if err != nil || !bytes.Equal(bytesPwsh, stagedPwsh) {
		t.Fatalf("ScriptBytes must match staged overlay: err=%v", err)
	}

	if err := os.WriteFile(pwshOverride, []byte("# overlay v2\n$v = '__NEOWARP_SCRIPT_VER__'\n"), 0o600); err != nil {
		t.Fatalf("update pwsh overlay: %v", err)
	}
	if _, err := StageBootstrapScripts(bootDir); err != nil {
		t.Fatalf("re-stage pwsh overlay v2: %v", err)
	}
	verPwshV2 := ScriptVersion(terminal.ShellPwsh)
	if len(verPwshV2) != 8 || verPwshV2 == verPwshV1 || verPwshV2 == basePwshVer {
		t.Fatalf("pwsh overlay v2 version = %q, want new 8-hex distinct from %q and %q", verPwshV2, verPwshV1, basePwshVer)
	}
	stagedPwshV2, _ := os.ReadFile(staged.Pwsh)
	if !strings.Contains(string(stagedPwshV2), verPwshV2) || !strings.Contains(string(stagedPwshV2), "# overlay v2") {
		t.Fatalf("re-staged pwsh v2 mismatch: %q", string(stagedPwshV2))
	}

	SetBootstrapOverlayDir("")
	autoDataDir := t.TempDir()
	autoOverlayDir := filepath.Join(autoDataDir, "plugins", "bootstrap")
	if err := os.MkdirAll(autoOverlayDir, 0o755); err != nil {
		t.Fatalf("mkdir auto overlay dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(autoOverlayDir, ScriptNameFish), []byte("set -g V '__NEOWARP_SCRIPT_VER__'\n"), 0o600); err != nil {
		t.Fatalf("write fish overlay: %v", err)
	}
	autoStaged, err := StageBootstrapScripts(filepath.Join(autoDataDir, "bootstrap"))
	if err != nil {
		t.Fatalf("StageBootstrapScripts sibling auto-detect: %v", err)
	}
	fishRaw, _ := os.ReadFile(autoStaged.Fish)
	fishVer := ScriptVersion(terminal.ShellFish)
	if !strings.Contains(string(fishRaw), fishVer) || !strings.Contains(string(fishRaw), "set -g V") {
		t.Fatalf("sibling auto-detected fish overlay mismatch: %q (ver=%s)", string(fishRaw), fishVer)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				if len(ScriptVersion(terminal.ShellPwsh)) != 8 {
					t.Errorf("concurrent ScriptVersion returned invalid length")
				}
				if b, err := ScriptBytes(ScriptNameBash); err != nil || len(b) == 0 {
					t.Errorf("concurrent ScriptBytes failed: %v", err)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				SetBootstrapOverlayDir(dataDir)
				_, _ = StageBootstrapScripts(bootDir)
			}
		}()
	}
	wg.Wait()

	_ = os.Remove(pwshOverride)
	_ = os.Remove(bashOverride)
	if _, err := StageBootstrapScripts(bootDir); err != nil {
		t.Fatalf("re-stage after overlay removal: %v", err)
	}
	if ScriptVersion(terminal.ShellPwsh) != basePwshVer || ScriptVersion(terminal.ShellBash) != baseBashVer {
		t.Fatalf("removing overlays must restore embedded versions: pwsh=%q bash=%q",
			ScriptVersion(terminal.ShellPwsh), ScriptVersion(terminal.ShellBash))
	}
}
