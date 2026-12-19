package procutil

import (
	"context"
	"errors"
	"testing"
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
