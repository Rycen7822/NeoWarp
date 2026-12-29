package botplugins

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/platform/config"
)

func createDummyPluginScript(t *testing.T, dir string) string {
	t.Helper()
	stJSON := `{"state":"online","message":"ready","items":[{"id":"t1","label":"Target 1","state":"online"}]}`
	apJSON := `{"ok":true,"enabled":true,"state":"waiting","message":"installed","items":[{"id":"t1","label":"Target 1","state":"waiting"}]}`
	if runtime.GOOS == "windows" {
		p := filepath.Join(dir, "dummy-plugin.bat")
		body := strings.Join([]string{
			"@echo off",
			`if "%1"=="status" echo ` + stJSON,
			`if "%1"=="apply" echo ` + apJSON,
			"exit /b 0",
		}, "\r\n") + "\r\n"
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatalf("write dummy bat: %v", err)
		}
		return "./bots/dummy-plugin.bat"
	}
	p := filepath.Join(dir, "dummy-plugin.sh")
	body := strings.Join([]string{
		"#!/bin/sh",
		`if [ "$1" = "status" ]; then echo '` + stJSON + `'; fi`,
		`if [ "$1" = "apply" ]; then echo '` + apJSON + `'; fi`,
		"exit 0",
	}, "\n") + "\n"
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatalf("write dummy sh: %v", err)
	}
	return "./bots/dummy-plugin.sh"
}

func TestDiscoverLifecycleMCPAndSkillResolution(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	botsBinDir := filepath.Join(dataDir, "plugins", "bots")
	botsDDir := filepath.Join(dataDir, "plugins", "bots.d")
	skillDir := filepath.Join(botsBinDir, "demo-bridge", "skills", "demo-skill")
	for _, d := range []string{botsBinDir, botsDDir, skillDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Demo Skill\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	relCmd := createDummyPluginScript(t, botsBinDir)
	manifestJSON := `{
  "protocol_version": 1,
  "id": "demo-bridge",
  "display_name": "Demo Bridge",
  "description": "Generic external Bot plugin",
  "command": "` + relCmd + `",
  "config_schema": [
    {"key": "mode", "type": "enum", "enum": ["a", "b"], "default": "a", "label": "Mode"}
  ],
  "mcp": {"name": "demo-bridge", "transport": "stdio", "args": ["mcp"]},
  "skill_dir": "./bots/demo-bridge/skills"
}`
	if err := os.WriteFile(filepath.Join(botsDDir, "demo-bridge.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	h := NewHost(dataDir)
	n, err := h.Reload()
	if err != nil || n != 1 {
		t.Fatalf("Reload = (%d, %v), want (1, nil)", n, err)
	}
	m, ok := h.Get("demo-bridge")
	if !ok || m.DisplayName != "Demo Bridge" || m.MCP == nil || m.MCP.Name != "demo-bridge" {
		t.Fatalf("unexpected manifest: (%+v, %v)", m, ok)
	}

	disabledCfgs := map[string]config.BotPluginConfig{"demo-bridge": {Enabled: false}}
	if specs := h.ResolveMCPServers(disabledCfgs, CallerContext{BotID: "b1"}); len(specs) != 0 {
		t.Fatalf("disabled plugin must not inject MCP server: %+v", specs)
	}
	if dirs := h.ResolveSkillDirs(disabledCfgs); len(dirs) != 0 {
		t.Fatalf("disabled plugin must not inject skills: %+v", dirs)
	}

	enabledCfgs := map[string]config.BotPluginConfig{
		"demo-bridge": {Enabled: true, Settings: map[string]any{"mode": "b"}},
	}
	specs := h.ResolveMCPServers(enabledCfgs, CallerContext{BotID: "b1", BotName: "Alpha", SessionID: "s1"})
	if len(specs) != 1 || specs[0].Name != "demo-bridge" ||
		specs[0].Env["NEOWARP_BOT_ID"] != "b1" ||
		specs[0].Env["NEOWARP_BOT_NAME"] != "Alpha" ||
		!strings.Contains(specs[0].Env["NEOWARP_PLUGIN_SETTINGS"], `"mode":"b"`) {
		t.Fatalf("unexpected enabled MCP specs: %+v", specs)
	}
	dirs := h.ResolveSkillDirs(enabledCfgs)
	if len(dirs) != 1 || filepath.Base(dirs[0]) != "demo-skill" {
		t.Fatalf("unexpected enabled skill dirs: %+v", dirs)
	}

	stRes, err := h.Status(ctx, m, enabledCfgs["demo-bridge"])
	if err != nil || stRes.State != "online" || len(stRes.Items) != 1 {
		t.Fatalf("Status = (%+v, %v), want online with 1 item", stRes, err)
	}
	applyRes, err := h.Apply(ctx, m, enabledCfgs["demo-bridge"], false)
	if err != nil || !applyRes.OK || applyRes.State != "waiting" {
		t.Fatalf("Apply = (%+v, %v), want ok/waiting", applyRes, err)
	}

	if _, err := ResolvePluginPath(dataDir, "../../escape.exe"); err == nil {
		t.Fatal("ResolvePluginPath must reject traversal escaping plugins directory")
	}
}
