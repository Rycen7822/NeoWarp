package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/desktop"
)

func TestRunVersionAndCheckFlags(t *testing.T) {
	t.Run("version flag exits cleanly without launching GUI", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		launched := false
		code := run([]string{"-version"}, &out, &errBuf, func(desktop.ShellConfig) error {
			launched = true
			return nil
		})
		if code != 0 || launched {
			t.Fatalf("code=%d launched=%v stderr=%q", code, launched, errBuf.String())
		}
		if got := strings.TrimSpace(out.String()); got != "neowarp "+version {
			t.Fatalf("stdout = %q, want %q", got, "neowarp "+version)
		}
	})

	t.Run("check flag verifies zero-webview native shell configuration", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		launched := false
		code := run([]string{"-check"}, &out, &errBuf, func(desktop.ShellConfig) error {
			launched = true
			return nil
		})
		if code != 0 || launched {
			t.Fatalf("code=%d launched=%v stderr=%q", code, launched, errBuf.String())
		}
		got := out.String()
		for _, want := range []string{
			"webview=false",
			"automation=" + desktop.AutomationMode(),
			"titlebar=42",
			"scrollback=4194304",
			"imagelimit=-1",
			"theme=windows_terminal_campbell",
			"locale=en",
			"workbench=3pane",
			"ade_optional_procs=0",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("check output %q missing %q", got, want)
			}
		}
	})

	t.Run("data-dir flag propagates to ShellConfig and surfaces launch errors", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		var gotCfg desktop.ShellConfig
		wantErr := errors.New("boom")
		code := run([]string{"-data-dir", "/tmp/neowarp-test"}, &out, &errBuf, func(cfg desktop.ShellConfig) error {
			gotCfg = cfg
			return wantErr
		})
		if code != 1 || !strings.Contains(errBuf.String(), "boom") {
			t.Fatalf("code=%d stderr=%q", code, errBuf.String())
		}
		if gotCfg.DataDir != "/tmp/neowarp-test" || gotCfg.AppVersion != version {
			t.Fatalf("ShellConfig = %+v, want DataDir=/tmp/neowarp-test AppVersion=%s", gotCfg, version)
		}
	})
}
