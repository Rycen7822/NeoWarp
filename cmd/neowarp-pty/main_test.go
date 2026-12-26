package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestNeowarpPTYVersionFlag(t *testing.T) {
	t.Setenv("NEOWARP_ADE_ACTIVE_VERSION", "1.0.0-test-pty")
	var out, errBuf bytes.Buffer
	code := runCLI([]string{"-version"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("runCLI(-version) = %d, stderr=%q", code, errBuf.String())
	}
	if got := strings.TrimSpace(out.String()); got != "neowarp-pty 1.0.0-test-pty" {
		t.Fatalf("version output = %q", got)
	}
}

func TestNeowarpPTYCheckFlag(t *testing.T) {
	t.Setenv("NEOWARP_ADE_ACTIVE_VERSION", "1.0.0-test-pty")
	var out, errBuf bytes.Buffer
	code := runCLI([]string{"-check", "-data-dir", t.TempDir()}, &out, &errBuf)
	var rep checkReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode check JSON: %v (raw=%q)", err, out.String())
	}
	if rep.Version != "1.0.0-test-pty" || rep.ProtocolVersion != 1 {
		t.Fatalf("unexpected check report: %+v", rep)
	}
	if rep.GhosttyVTLoaded && code != 0 {
		t.Fatalf("loaded ghostty-vt must exit 0, got %d", code)
	}
}
