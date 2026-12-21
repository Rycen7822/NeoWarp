//go:build windows

package main

import "testing"

func TestBuildDaemonSpawnCmdHidesWindowOnWindows(t *testing.T) {
	cmd, err := buildDaemonSpawnCmd("neowarpd", cliTargetConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("buildDaemonSpawnCmd: %v", err)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow {
		t.Fatalf("expected HideWindow=true on Windows daemon spawn, got %+v", cmd.SysProcAttr)
	}
}
