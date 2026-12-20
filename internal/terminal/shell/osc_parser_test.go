package shell

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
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
	// Include UTF-8 bytes containing 0x9D (e.g. 'ѝ' U+045D = 0xD1 0x9D) to ensure
	// UTF-8 continuation bytes are never misparsed as 8-bit C1 OSC introducers.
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
