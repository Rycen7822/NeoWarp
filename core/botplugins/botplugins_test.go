package botplugins

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

func TestHelperBotPluginStdioMCP(t *testing.T) {
	if os.Getenv("NEOWARP_TEST_BOTPLUGIN_MCP_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	inited := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			inited = true
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
		case "notifications/initialized":
		case "tools/call":
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"initialized": inited,
					"bot_id":      os.Getenv("NEOWARP_BOT_ID"),
					"session_id":  os.Getenv("NEOWARP_SESSION_ID"),
					"settings":    os.Getenv("NEOWARP_PLUGIN_SETTINGS"),
				},
			})
		}
	}
	os.Exit(0)
}

func TestStdioHTTPBridgeAutoInitializeToolCallAndDisable(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	botsBinDir := filepath.Join(dataDir, "plugins", "bots")
	botsDDir := filepath.Join(dataDir, "plugins", "bots.d")
	for _, d := range []string{botsBinDir, botsDDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	helperName := "helper-mcp"
	if runtime.GOOS == "windows" {
		helperName += ".exe"
	}
	helperPath := filepath.Join(botsBinDir, helperName)
	in, err := os.Open(exe)
	if err != nil {
		t.Fatalf("open test binary: %v", err)
	}
	out, err := os.OpenFile(helperPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		_ = in.Close()
		t.Fatalf("create helper binary: %v", err)
	}
	_, copyErr := io.Copy(out, in)
	_ = in.Close()
	_ = out.Close()
	if copyErr != nil {
		t.Fatalf("copy test binary: %v", copyErr)
	}

	manifestJSON := `{
  "protocol_version": 1,
  "id": "demo-bridge",
  "display_name": "Demo Bridge",
  "command": "./bots/` + helperName + `",
  "args": ["-test.run=^TestHelperBotPluginStdioMCP$"],
  "env": {"NEOWARP_TEST_BOTPLUGIN_MCP_HELPER": "1"},
  "mcp": {"name": "demo-bridge", "transport": "stdio"}
}`
	if err := os.WriteFile(filepath.Join(botsDDir, "demo-bridge.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	h := NewHost(dataDir)
	enabled := true
	bridge := NewStdioHTTPBridge(h, func(context.Context) map[string]config.BotPluginConfig {
		return map[string]config.BotPluginConfig{
			"demo-bridge": {Enabled: enabled, Settings: map[string]any{"mode": "as_user"}},
		}
	})
	defer bridge.Close()

	body := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"demo"}}`)
	req := httptest.NewRequest(http.MethodPost, "/mcp-processes/"+ProcessIDForPlugin("demo-bridge")+"/mcp", strings.NewReader(string(body)))
	req.Header.Set(HeaderBotID, "bot-42")
	req.Header.Set(HeaderSessionID, "bot-bot-42-default")
	rec := httptest.NewRecorder()
	if err := bridge.ServeProcessHTTP(ctx, rec, req, dataDir, ProcessIDForPlugin("demo-bridge"), body, false); err != nil {
		t.Fatalf("ServeProcessHTTP(tools/call): %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var rpcResp struct {
		ID     int `json:"id"`
		Result struct {
			Initialized bool   `json:"initialized"`
			BotID       string `json:"bot_id"`
			SessionID   string `json:"session_id"`
			Settings    string `json:"settings"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("unmarshal response %q: %v", rec.Body.String(), err)
	}
	if rpcResp.ID != 7 || !rpcResp.Result.Initialized || rpcResp.Result.BotID != "bot-42" ||
		rpcResp.Result.SessionID != "bot-bot-42-default" || !strings.Contains(rpcResp.Result.Settings, `"mode":"as_user"`) {
		t.Fatalf("unexpected auto-initialized response: %+v", rpcResp)
	}

	enabled = false
	bridge.InvalidatePlugin("demo-bridge")
	rec2 := httptest.NewRecorder()
	if err := bridge.ServeProcessHTTP(ctx, rec2, req, dataDir, ProcessIDForPlugin("demo-bridge"), body, false); err != nil {
		t.Fatalf("ServeProcessHTTP(disabled): %v", err)
	}
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("disabled plugin status = %d, want 404", rec2.Code)
	}
}
