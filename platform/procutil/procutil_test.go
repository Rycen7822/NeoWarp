package procutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestBuildOpenSpecValidTargets(t *testing.T) {
	tests := []struct {
		name        string
		goos        string
		target      string
		wantMethod  string
		wantCommand string
		wantArgs    []string
	}{
		{
			name:       "windows absolute path with spaces",
			goos:       "windows",
			target:     `D:\dev\my file (1).md`,
			wantMethod: "ShellExecuteW",
		},
		{
			name:       "windows wsl unc path",
			goos:       "windows",
			target:     `\\wsl$\Ubuntu\home\dev\report.pdf`,
			wantMethod: "ShellExecuteW",
		},
		{
			name:        "darwin absolute path",
			goos:        "darwin",
			target:      `/Users/dev/my file.md`,
			wantMethod:  "argv",
			wantCommand: "open",
			wantArgs:    []string{"--", `/Users/dev/my file.md`},
		},
		{
			name:        "linux absolute path",
			goos:        "linux",
			target:      `/home/dev/中文/file-1.txt`,
			wantMethod:  "argv",
			wantCommand: "xdg-open",
			wantArgs:    []string{`/home/dev/中文/file-1.txt`},
		},
		{
			name:        "relative path including ./-file",
			goos:        "linux",
			target:      `./-leading-dash.txt`,
			wantMethod:  "argv",
			wantCommand: "xdg-open",
			wantArgs:    []string{`./-leading-dash.txt`},
		},
		{
			name:        "https url",
			goos:        "linux",
			target:      `https://github.com/Rycen7822/NeoWarp`,
			wantMethod:  "argv",
			wantCommand: "xdg-open",
			wantArgs:    []string{`https://github.com/Rycen7822/NeoWarp`},
		},
		{
			name:       "http url on windows",
			goos:       "windows",
			target:     `http://127.0.0.1:8080/path?a=1&b=2#frag`,
			wantMethod: "ShellExecuteW",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := BuildOpenSpec(tc.goos, tc.target)
			if err != nil {
				t.Fatalf("BuildOpenSpec(%q, %q) unexpected error: %v", tc.goos, tc.target, err)
			}
			if spec.Method != tc.wantMethod {
				t.Fatalf("Method = %q, want %q", spec.Method, tc.wantMethod)
			}
			if spec.Command != tc.wantCommand {
				t.Fatalf("Command = %q, want %q", spec.Command, tc.wantCommand)
			}
			if spec.Target != tc.target {
				t.Fatalf("Target = %q, want %q", spec.Target, tc.target)
			}
			if len(spec.Args) != len(tc.wantArgs) {
				t.Fatalf("Args = %#v, want %#v", spec.Args, tc.wantArgs)
			}
			for i := range tc.wantArgs {
				if spec.Args[i] != tc.wantArgs[i] {
					t.Fatalf("Args[%d] = %q, want %q", i, spec.Args[i], tc.wantArgs[i])
				}
			}
		})
	}
}

func TestBuildOpenSpecRejectsUnsafeTargets(t *testing.T) {
	badTargets := []struct {
		name   string
		target string
	}{
		{name: "empty", target: ""},
		{name: "spaces only", target: "   "},
		{name: "whitespace controls", target: "\t\r\n"},
		{name: "leading dash", target: "-a"},
		{name: "leading double dash", target: "--help"},
		{name: "space then leading dash", target: " -flag"},
		{name: "nul byte", target: "/tmp/file\x00.txt"},
		{name: "newline", target: "/tmp/file\n.txt"},
		{name: "carriage return", target: "/tmp/file\r.txt"},
		{name: "tab control", target: "/tmp/file\t.txt"},
		{name: "escape byte", target: "/tmp/file\x1b.txt"},
		{name: "del byte", target: "/tmp/file\x7f.txt"},
		{name: "c1 control rune", target: "/tmp/file\u0085.txt"},
		{name: "url with crlf", target: "https://example.com/\r\ninject"},
	}

	for _, tc := range badTargets {
		t.Run(tc.name, func(t *testing.T) {
			for _, goos := range []string{"windows", "darwin", "linux", ""} {
				spec, err := BuildOpenSpec(goos, tc.target)
				if !errors.Is(err, ErrInvalidOpenTarget) {
					t.Fatalf("BuildOpenSpec(%q, %q) = (%+v, %v), want ErrInvalidOpenTarget",
						goos, tc.target, spec, err)
				}
			}
		})
	}
}

func TestExecuteOpenRejectsInvalidSpecTarget(t *testing.T) {
	invalidSpecs := []OpenSpec{
		{Method: "argv", Command: "xdg-open", Target: ""},
		{Method: "argv", Command: "xdg-open", Target: "-flag"},
		{Method: "ShellExecuteW", Target: "C:\\tmp\\a\nb.txt"},
	}
	for _, spec := range invalidSpecs {
		if err := ExecuteOpen(context.Background(), spec); !errors.Is(err, ErrInvalidOpenTarget) {
			t.Fatalf("ExecuteOpen(%+v) err = %v, want ErrInvalidOpenTarget", spec, err)
		}
	}
}

func TestBuildRevealSpecAcrossPlatforms(t *testing.T) {
	winFile, err := BuildRevealSpec("windows", `D:\dev\NeoWarp\README.md`, false)
	if err != nil || winFile.Method != "explorer_select" || winFile.Command != "explorer.exe" {
		t.Fatalf("BuildRevealSpec(windows, file) = (%+v, %v)", winFile, err)
	}
	winDir, err := BuildRevealSpec("windows", `\\wsl.localhost\Ubuntu-24.04-F\home\xu\proj`, true)
	if err != nil || winDir.Method != "explorer" || winDir.Command != "explorer.exe" {
		t.Fatalf("BuildRevealSpec(windows, wsl dir) = (%+v, %v)", winDir, err)
	}
	macFile, err := BuildRevealSpec("darwin", "/Users/dev/app/main.go", false)
	if err != nil || macFile.Command != "open" || len(macFile.Args) != 3 || macFile.Args[0] != "-R" {
		t.Fatalf("BuildRevealSpec(darwin, file) = (%+v, %v)", macFile, err)
	}
	linFile, err := BuildRevealSpec("linux", "/home/dev/app/main.go", false)
	if err != nil || linFile.Command != "xdg-open" || linFile.Target != "/home/dev/app" {
		t.Fatalf("BuildRevealSpec(linux, file) = (%+v, %v)", linFile, err)
	}
	if _, err := BuildRevealSpec("windows", `D:\dev\"bad.txt`, false); !errors.Is(err, ErrInvalidOpenTarget) {
		t.Fatalf("BuildRevealSpec(quote) err = %v, want ErrInvalidOpenTarget", err)
	}
}

var (
	errFakeESRCH  = errors.New("fake ESRCH")
	errFakeEPERM  = errors.New("fake EPERM")
	errFakeEINVAL = errors.New("fake EINVAL")
)

type killCall struct {
	target int
	hard   bool
}

func newFakeReaperOps(
	selfPID, selfPGID int,
	getpgid func(int) (int, error),
	kill func(int, bool) error,
	sleeps *[]time.Duration,
) unixReaperOps {
	return unixReaperOps{
		getpid:  func() int { return selfPID },
		getpgrp: func() int { return selfPGID },
		getpgid: getpgid,
		kill:    kill,
		isESRCH: func(err error) bool { return errors.Is(err, errFakeESRCH) },
		isEPERM: func(err error) bool { return errors.Is(err, errFakeEPERM) },
		sleep: func(d time.Duration) {
			if sleeps != nil {
				*sleeps = append(*sleeps, d)
			}
		},
	}
}

func TestResolveProcessTargetIsolationAndSelfGuard(t *testing.T) {
	const (
		selfPID  = 100
		selfPGID = 90
	)
	ops := newFakeReaperOps(selfPID, selfPGID, func(pid int) (int, error) {
		switch pid {
		case 200:
			return 200, nil
		case 201:
			return selfPGID, nil
		case 202:
			return selfPID, nil
		case 203:
			return 0, errFakeESRCH
		case selfPGID:
			return 0, errFakeESRCH
		default:
			return 0, errFakeESRCH
		}
	}, nil, nil)

	if _, ok := resolveProcessTarget(0, ops); ok {
		t.Fatal("expected pid 0 to be rejected")
	}
	if _, ok := resolveProcessTarget(selfPID, ops); ok {
		t.Fatal("expected self PID to be skipped")
	}

	got, ok := resolveProcessTarget(200, ops)
	if !ok || got != (processTarget{pid: 200, pgid: 200}) {
		t.Fatalf("resolve(200) = (%+v, %v), want ({200 200}, true)", got, ok)
	}

	got, ok = resolveProcessTarget(201, ops)
	if !ok || got != (processTarget{pid: 201, pgid: 0}) {
		t.Fatalf("resolve(201 shared pgid) = (%+v, %v), want ({201 0}, true)", got, ok)
	}

	got, ok = resolveProcessTarget(202, ops)
	if !ok || got != (processTarget{pid: 202, pgid: 0}) {
		t.Fatalf("resolve(202 selfPID pgid) = (%+v, %v), want ({202 0}, true)", got, ok)
	}

	got, ok = resolveProcessTarget(203, ops)
	if !ok || got != (processTarget{pid: 203, pgid: 203}) {
		t.Fatalf("resolve(203 ESRCH fallback) = (%+v, %v), want ({203 203}, true)", got, ok)
	}

	got, ok = resolveProcessTarget(selfPGID, ops)
	if !ok || got != (processTarget{pid: selfPGID, pgid: 0}) {
		t.Fatalf("resolve(selfPGID) = (%+v, %v), want ({%d 0}, true)", got, ok, selfPGID)
	}
}

func TestReapProcessTargetsDarwinZombieGroupEPERM(t *testing.T) {
	t.Run("zombie group EPERM then direct PID already reaped ESRCH", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			if target == -500 {
				return errFakeEPERM
			}
			return errFakeESRCH
		}, &sleeps)

		if err := reapProcessTargets([]processTarget{{pid: 500, pgid: 500}}, false, ops); err != nil {
			t.Fatalf("reapProcessTargets returned error: %v", err)
		}
		wantCalls := []killCall{
			{target: -500, hard: false},
			{target: 500, hard: false},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
		if len(sleeps) != 0 {
			t.Fatalf("expected no grace sleep when target is already reaped, got %v", sleeps)
		}
	})

	t.Run("zombie group EPERM then direct PID returns nil then SIGKILL cleans up", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			if target == -501 {
				return errFakeEPERM
			}
			if !hard {
				return nil
			}
			return errFakeESRCH
		}, &sleeps)

		if err := reapProcessTargets([]processTarget{{pid: 501, pgid: 501}}, false, ops); err != nil {
			t.Fatalf("reapProcessTargets returned error: %v", err)
		}
		wantCalls := []killCall{
			{target: -501, hard: false},
			{target: 501, hard: false},
			{target: -501, hard: true},
			{target: 501, hard: true},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
		if len(sleeps) != 1 || sleeps[0] != unixReapGracePeriod {
			t.Fatalf("sleeps = %v, want [%v]", sleeps, unixReapGracePeriod)
		}
	})

	t.Run("both group and direct PID return EPERM without failing close", func(t *testing.T) {
		var calls []killCall
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			return errFakeEPERM
		}, nil)

		if err := reapProcessTargets([]processTarget{{pid: 502, pgid: 502}}, false, ops); err != nil {
			t.Fatalf("reapProcessTargets returned error: %v", err)
		}
		wantCalls := []killCall{
			{target: -502, hard: false},
			{target: 502, hard: false},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
	})
}

func TestReapProcessTargetsEscalationSharedPGIDAndErrors(t *testing.T) {
	t.Run("live process group gets SIGTERM then grace sleep then SIGKILL", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			return nil
		}, &sleeps)

		if err := reapProcessTargets([]processTarget{{pid: 600, pgid: 600}}, false, ops); err != nil {
			t.Fatalf("reapProcessTargets: %v", err)
		}
		wantCalls := []killCall{
			{target: -600, hard: false},
			{target: -600, hard: true},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
		if len(sleeps) != 1 || sleeps[0] != unixReapGracePeriod {
			t.Fatalf("sleeps = %v, want [%v]", sleeps, unixReapGracePeriod)
		}
	})

	t.Run("immediateKill sends SIGKILL directly with no sleep", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			return nil
		}, &sleeps)

		if err := reapProcessTargets([]processTarget{{pid: 601, pgid: 601}}, true, ops); err != nil {
			t.Fatalf("reapProcessTargets(immediateKill): %v", err)
		}
		wantCalls := []killCall{{target: -601, hard: true}}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
		if len(sleeps) != 0 {
			t.Fatalf("expected zero sleeps for immediateKill, got %v", sleeps)
		}
	})

	t.Run("shared self PGID never signals negative selfPGID", func(t *testing.T) {
		var calls []killCall
		var sleeps []time.Duration
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			calls = append(calls, killCall{target: target, hard: hard})
			if target == -90 || target == 100 || target == -100 {
				t.Fatalf("forbidden self/group signal target: %d", target)
			}
			return nil
		}, &sleeps)

		targets := []processTarget{
			{pid: 700, pgid: 90},
			{pid: 100, pgid: 100},
		}
		if err := reapProcessTargets(targets, false, ops); err != nil {
			t.Fatalf("reapProcessTargets: %v", err)
		}
		wantCalls := []killCall{
			{target: 700, hard: false},
			{target: 700, hard: true},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
		}
	})

	t.Run("unexpected kernel error is propagated", func(t *testing.T) {
		ops := newFakeReaperOps(100, 90, nil, func(target int, hard bool) error {
			return errFakeEINVAL
		}, nil)

		err := reapProcessTargets([]processTarget{{pid: 800, pgid: 800}}, false, ops)
		if !errors.Is(err, errFakeEINVAL) {
			t.Fatalf("reapProcessTargets err = %v, want %v", err, errFakeEINVAL)
		}
	})
}

func TestSealEnvAndJobLimits(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"OPENAI_API_KEY=sk-secret",
		"ANTHROPIC_API_KEY=sk-ant",
		"MY_TOKEN=tok-1",
		"APP_MODE=prod",
	}
	sealed := SealEnv(base, map[string]string{"TMPDIR": "/tmp/s1", "APP_MODE": "feed"})
	found := make(map[string]string, len(sealed))
	for _, entry := range sealed {
		for i := 0; i < len(entry); i++ {
			if entry[i] == '=' {
				found[entry[:i]] = entry[i+1:]
				break
			}
		}
	}
	if _, ok := found["OPENAI_API_KEY"]; ok {
		t.Fatal("OPENAI_API_KEY leaked through SealEnv")
	}
	if _, ok := found["ANTHROPIC_API_KEY"]; ok {
		t.Fatal("ANTHROPIC_API_KEY leaked through SealEnv")
	}
	if _, ok := found["MY_TOKEN"]; ok {
		t.Fatal("MY_TOKEN leaked through SealEnv")
	}
	if found["PATH"] != "/usr/bin" || found["TMPDIR"] != "/tmp/s1" || found["APP_MODE"] != "feed" {
		t.Fatalf("unexpected sealed env: %+v", found)
	}
	job, err := NewJobWithLimits(JobLimits{
		MemoryBytes:         128 << 20,
		CPUPct:              10,
		ActiveProcessLimit:  8,
		BelowNormalPriority: true,
	})
	if err != nil {
		t.Fatalf("NewJobWithLimits: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("job.Close: %v", err)
	}
}

func TestIsSameProcessAndStartTime(t *testing.T) {
	pid := os.Getpid()
	exePath, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	startUnix := ProcessStartTimeUnix(pid)
	if startUnix <= 0 {
		t.Fatalf("ProcessStartTimeUnix(%d) = %d, want > 0", pid, startUnix)
	}
	if !IsSameProcess(pid, "", 0) {
		t.Fatalf("IsSameProcess(self, empty, 0) = false, want true")
	}
	if !IsSameProcess(pid, exePath, startUnix) {
		t.Fatalf("IsSameProcess(self, %q, %d) = false, want true", exePath, startUnix)
	}
	if IsSameProcess(0, exePath, startUnix) || IsSameProcess(-1, exePath, startUnix) {
		t.Fatal("IsSameProcess accepted non-positive pid")
	}
	if IsSameProcess(99999999, exePath, startUnix) {
		t.Fatal("IsSameProcess accepted dead pid")
	}
	wrongExe := filepath.Join(t.TempDir(), "other-binary.exe")
	if IsSameProcess(pid, wrongExe, startUnix) {
		t.Fatalf("IsSameProcess accepted mismatched exe %q", wrongExe)
	}
	if IsSameProcess(pid, exePath, startUnix-3600) {
		t.Fatal("IsSameProcess accepted mismatched start time (PID reuse)")
	}
}

func TestOpenBoundedStderrLogCreatesAndRotates(t *testing.T) {
	dir := t.TempDir()
	f1, err := OpenBoundedStderrLog(dir, "neowarpd.stderr.log", 16)
	if err != nil || f1 == nil {
		t.Fatalf("first OpenBoundedStderrLog = (%v, %v)", f1, err)
	}
	_, _ = f1.WriteString("0123456789abcdef0123")
	_ = f1.Close()

	f2, err := OpenBoundedStderrLog(dir, "neowarpd.stderr.log", 16)
	if err != nil || f2 == nil {
		t.Fatalf("second OpenBoundedStderrLog = (%v, %v)", f2, err)
	}
	_, _ = f2.WriteString("new-entry\n")
	_ = f2.Close()

	prev, err := os.ReadFile(filepath.Join(dir, "run", "neowarpd.stderr.log.prev"))
	if err != nil || string(prev) != "0123456789abcdef0123" {
		t.Fatalf("prev log = (%q, %v)", string(prev), err)
	}
	cur, err := os.ReadFile(filepath.Join(dir, "run", "neowarpd.stderr.log"))
	if err != nil || string(cur) != "new-entry\n" {
		t.Fatalf("cur log = (%q, %v)", string(cur), err)
	}
}
