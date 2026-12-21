package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop"
	"github.com/Rycen7822/NeoWarp/internal/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

func init() {
	registerTarget("env_seal_inherit", openEnvSealPromoTarget)
}

var envSealMutationMu sync.Mutex

type envSealFakeHandle struct {
	id   string
	spec terminal.SessionLaunchSpec
}

func (f *envSealFakeHandle) ID() string                       { return f.id }
func (f *envSealFakeHandle) Spec() terminal.SessionLaunchSpec { return f.spec }
func (f *envSealFakeHandle) SetVisible(bool)                  {}
func (f *envSealFakeHandle) SetFocused(bool)                  {}
func (f *envSealFakeHandle) Resize(int, int) error            { return nil }
func (f *envSealFakeHandle) Close() error                     { return nil }

type envSealPromoTarget struct {
	dir    string
	ownDir bool
	bug    string

	secretLeaks   atomic.Int64
	d7Violations  atomic.Int64
	crossOSLeaks  atomic.Int64
	wslenvViolats atomic.Int64
}

type envSealPromoAct struct {
	Op   string `json:"op"`
	Mode string `json:"mode,omitempty"`
}

type envSealPromoReply struct {
	OK               bool     `json:"ok"`
	Error            string   `json:"error,omitempty"`
	LeakedKeys       []string `json:"leakedKeys,omitempty"`
	MissingKeys      []string `json:"missingKeys,omitempty"`
	CLIPathAbs       bool     `json:"cliPathAbs"`
	MutatedBase      bool     `json:"mutatedBase"`
	DoubleSlashFound bool     `json:"doubleSlashFound"`
	DuplicateKeys    []string `json:"duplicateKeys,omitempty"`
	WSLENV           string   `json:"wslenv,omitempty"`
	Detail           string   `json:"detail,omitempty"`
}

type envSealPromoSnap struct {
	SecretLeaks   int64 `json:"secretLeaks"`
	D7Violations  int64 `json:"d7Violations"`
	CrossOSLeaks  int64 `json:"crossOsLeaks"`
	WSLENVViolats int64 `json:"wslenvViolations"`
}

func openEnvSealPromoTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	return &envSealPromoTarget{dir: dir, ownDir: ownDir, bug: req.Bug}, nil
}

func envSealSliceToUpperMap(env []string) (map[string]string, []string) {
	m := make(map[string]string, len(env))
	seen := make(map[string]int, len(env))
	var dups []string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			up := strings.ToUpper(strings.TrimSpace(k))
			if up == "" {
				continue
			}
			seen[up]++
			if seen[up] == 2 {
				dups = append(dups, up)
			}
			m[up] = v
		}
	}
	sort.Strings(dups)
	return m, dups
}

func (t *envSealPromoTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a envSealPromoAct
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "seal_direct":
		return t.actSealDirect(a.Mode), nil
	case "tab_manager_seal":
		return t.actTabManagerSeal(ctx, a.Mode), nil
	case "pty_merge_env":
		return t.actPTYMergeEnv(ctx, a.Mode), nil
	case "resolve_inherited":
		return t.actResolveInherited(a.Mode), nil
	default:
		return nil, fmt.Errorf("unknown env_seal_inherit op %q", a.Op)
	}
}

func (t *envSealPromoTarget) actSealDirect(mode string) envSealPromoReply {
	base := []string{
		"PATH=/usr/bin",
		"USER_SAFE=ok",
		"OAUTH_REFRESH_TOKEN=secret1",
		"GOOGLE_OAUTH_REFRESH_TOKEN=secret2",
		"REFRESH_TOKEN=secret3",
		"NEOWARP_AUTH_TOKEN=secret4",
		"neowarp_bot_tools_token=secret5",
		"NEOWARP_MCP_TOKEN=secret6",
		"NEOWARP_MCP_URL=http://127.0.0.1:8888/ade/mcp",
		"NEOWARP_DAEMON_TOKEN=secret7",
		"NEOWARP_API_TOKEN=secret8",
		"NEOWARP_INTERNAL_DEBUG=1",
		"MYGO_GPU=0",
		"MYGO_GHOSTTY_VT=D:/dll",
		"AWS_SECRET_ACCESS_KEY=aws-secret",
		"OPENAI_API_KEY=sk-openai",
		"GITHUB_TOKEN=ghp-token",
		session.EnvIPCEndpoint + "=stale-ep",
		session.EnvWorkspaceID + "=stale-ws",
		session.EnvTabID + "=stale-tab",
		session.EnvPaneID + "=stale-pane",
		session.EnvTerminalLifecycleID + "=stale-sess",
		session.EnvCLIPath + "=stale-cli",
		"WSLENV=USER_KEEP/u:OAUTH_REFRESH_TOKEN/u:NEOWARP_AUTH_TOKEN/u:" + session.EnvTabID + "/u:AWS_SECRET_ACCESS_KEY/u",
	}
	orig := slices.Clone(base)
	extraDeny := []string{"AWS_SECRET_ACCESS_KEY", "OPENAI_API_KEY", "GITHUB_TOKEN"}
	relCLI := filepath.Join(".", "bin", "neowarpd.exe")

	switch mode {
	case "d7_off":
		sealed := session.SealTerminalEnv(base, session.SealEnvOptions{
			SelfControlEnabled: false,
			IPCEndpoint:        `\\.\pipe\nw`,
			WorkspaceID:        "ws-1",
			TabID:              "tab-1",
			PaneID:             "pane-1",
			LifecycleID:        "sess-1",
			CLIPath:            relCLI,
			WSLDistro:          "Ubuntu-24.04",
			ExtraDenylist:      extraDeny,
		})
		if t.bug == "env-seal-plant-bug" {
			sealed = append(sealed, "NEOWARP_AUTH_TOKEN=planted-leak")
		}
		m, dups := envSealSliceToUpperMap(sealed)
		var leaked []string
		mustStrip := []string{
			"OAUTH_REFRESH_TOKEN", "GOOGLE_OAUTH_REFRESH_TOKEN", "REFRESH_TOKEN",
			"NEOWARP_AUTH_TOKEN", "NEOWARP_BOT_TOOLS_TOKEN", "NEOWARP_MCP_TOKEN",
			"NEOWARP_MCP_URL", "NEOWARP_DAEMON_TOKEN", "NEOWARP_API_TOKEN",
			"NEOWARP_INTERNAL_DEBUG", "MYGO_GPU", "MYGO_GHOSTTY_VT",
			"AWS_SECRET_ACCESS_KEY", "OPENAI_API_KEY", "GITHUB_TOKEN",
			session.EnvIPCEndpoint, session.EnvWorkspaceID, session.EnvTabID,
			session.EnvPaneID, session.EnvTerminalLifecycleID, session.EnvCLIPath,
		}
		for _, k := range mustStrip {
			if _, ok := m[k]; ok {
				leaked = append(leaked, k)
			}
			if strings.Contains(m["WSLENV"], k) {
				leaked = append(leaked, "WSLENV:"+k)
			}
		}
		if len(leaked) > 0 {
			t.secretLeaks.Add(1)
		}
		return envSealPromoReply{
			OK:               len(leaked) == 0 && slices.Equal(base, orig) && m["WSLENV"] == "USER_KEEP/u",
			LeakedKeys:       leaked,
			MutatedBase:      !slices.Equal(base, orig),
			DuplicateKeys:    dups,
			WSLENV:           m["WSLENV"],
			DoubleSlashFound: wslHasDoubleSlashToken(m["WSLENV"]),
		}

	case "d7_on_local", "d7_on_wsl":
		distro := ""
		if mode == "d7_on_wsl" {
			distro = "Ubuntu-24.04"
		}
		sealed := session.SealTerminalEnv(base, session.SealEnvOptions{
			SelfControlEnabled: true,
			IPCEndpoint:        `\\.\pipe\nw-live`,
			WorkspaceID:        "ws-live",
			TabID:              "tab-live",
			PaneID:             "pane-live",
			LifecycleID:        "sess-live",
			CLIPath:            relCLI,
			WSLDistro:          distro,
			ExtraDenylist:      extraDeny,
		})
		m, dups := envSealSliceToUpperMap(sealed)
		var leaked, missing []string
		for _, k := range []string{"OAUTH_REFRESH_TOKEN", "NEOWARP_AUTH_TOKEN", "AWS_SECRET_ACCESS_KEY", "OPENAI_API_KEY"} {
			if _, ok := m[k]; ok {
				leaked = append(leaked, k)
			}
		}
		for _, k := range []string{
			session.EnvIPCEndpoint, session.EnvWorkspaceID, session.EnvTabID,
			session.EnvPaneID, session.EnvTerminalLifecycleID, session.EnvCLIPath,
		} {
			if m[k] == "" {
				missing = append(missing, k)
			}
		}
		absOK := filepath.IsAbs(m[session.EnvCLIPath])
		if mode == "d7_on_wsl" {
			if !strings.Contains(m["WSLENV"], session.EnvCLIPath+"/pu") ||
				!strings.Contains(m["WSLENV"], session.EnvTabID+"/u") ||
				!strings.Contains(m["WSLENV"], "USER_KEEP/u") {
				missing = append(missing, "WSLENV_SELF_CONTROL")
			}
		}
		return envSealPromoReply{
			OK:               len(leaked) == 0 && len(missing) == 0 && absOK && !wslHasDoubleSlashToken(m["WSLENV"]),
			LeakedKeys:       leaked,
			MissingKeys:      missing,
			CLIPathAbs:       absOK,
			MutatedBase:      !slices.Equal(base, orig),
			DoubleSlashFound: wslHasDoubleSlashToken(m["WSLENV"]),
			DuplicateKeys:    dups,
			WSLENV:           m["WSLENV"],
		}

	case "dup_wslenv_in_base":
		dupBase := []string{"WSLENV=USER_A/u", "wslenv=USER_B/u", "FOO=1"}
		sealed := session.SealTerminalEnv(dupBase, session.SealEnvOptions{
			SelfControlEnabled: false,
		})
		m, dups := envSealSliceToUpperMap(sealed)
		var missing []string
		if !strings.Contains(m["WSLENV"], "USER_A/u") {
			missing = append(missing, "USER_A")
		}
		if !strings.Contains(m["WSLENV"], "USER_B/u") {
			missing = append(missing, "USER_B")
		}
		return envSealPromoReply{
			OK:            len(dups) == 0 && len(missing) == 0,
			DuplicateKeys: dups,
			MissingKeys:   missing,
			WSLENV:        m["WSLENV"],
		}

	default:
		return envSealPromoReply{OK: false, Error: "unknown seal_direct mode"}
	}
}

func (t *envSealPromoTarget) actTabManagerSeal(ctx context.Context, mode string) envSealPromoReply {
	var d7Enabled atomic.Bool
	d7Enabled.Store(true)

	var lastSpecMu sync.Mutex
	var lastSpec terminal.SessionLaunchSpec

	mgr := session.NewTabManager(
		func(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
			lastSpecMu.Lock()
			lastSpec = spec.Clone()
			lastSpecMu.Unlock()
			return &envSealFakeHandle{id: spec.SessionID, spec: spec}, nil
		},
		session.WithEnvSealProvider(func(tabID, paneID string, spec terminal.SessionLaunchSpec) session.SealEnvOptions {
			if !d7Enabled.Load() {
				return session.SealEnvOptions{WSLDistro: spec.WSLDistro}
			}
			return session.SealEnvOptions{
				SelfControlEnabled: true,
				IPCEndpoint:        `\\.\pipe\nw-tm`,
				WorkspaceID:        "ws-tm",
				CLIPath:            filepath.Join(".", "neowarpd.exe"),
				WSLDistro:          spec.WSLDistro,
			}
		}),
	)
	defer func() { _ = mgr.CloseAll() }()

	switch mode {
	case "default_wsl_distro":
		_, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
			Host:      terminal.HostWSL,
			WSLDistro: "",
			Env:       []string{"FOO=bar", "NEOWARP_AUTH_TOKEN=secret"},
		})
		if err != nil {
			return envSealPromoReply{OK: false, Error: err.Error()}
		}
		lastSpecMu.Lock()
		env := slices.Clone(lastSpec.Env)
		lastSpecMu.Unlock()
		m, dups := envSealSliceToUpperMap(env)
		var missing []string
		if !strings.Contains(m["WSLENV"], session.EnvTabID+"/u") {
			missing = append(missing, "WSLENV:"+session.EnvTabID+"/u")
		}
		if !strings.Contains(m["WSLENV"], session.EnvCLIPath+"/pu") {
			missing = append(missing, "WSLENV:"+session.EnvCLIPath+"/pu")
		}
		if len(missing) > 0 {
			t.d7Violations.Add(1)
		}
		return envSealPromoReply{
			OK:            len(missing) == 0,
			MissingKeys:   missing,
			DuplicateKeys: dups,
			WSLENV:        m["WSLENV"],
			CLIPathAbs:    filepath.IsAbs(m[session.EnvCLIPath]),
		}

	case "reopen_after_d7_off":
		tab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
			Host:      terminal.HostWSL,
			WSLDistro: "Ubuntu-24.04",
			Env:       []string{"FOO=bar", "NEOWARP_AUTH_TOKEN=secret"},
		})
		if err != nil {
			return envSealPromoReply{OK: false, Error: err.Error()}
		}
		d7Enabled.Store(false)
		if err := mgr.CloseTab(tab.ID); err != nil {
			return envSealPromoReply{OK: false, Error: err.Error()}
		}
		if _, err := mgr.UndoCloseTab(ctx); err != nil {
			return envSealPromoReply{OK: false, Error: err.Error()}
		}
		lastSpecMu.Lock()
		env := slices.Clone(lastSpec.Env)
		lastSpecMu.Unlock()
		m, _ := envSealSliceToUpperMap(env)
		var leaked []string
		for _, k := range []string{
			"NEOWARP_AUTH_TOKEN", session.EnvIPCEndpoint, session.EnvWorkspaceID,
			session.EnvTabID, session.EnvPaneID, session.EnvTerminalLifecycleID, session.EnvCLIPath,
		} {
			if _, ok := m[k]; ok {
				leaked = append(leaked, k)
			}
			if strings.Contains(m["WSLENV"], k) {
				leaked = append(leaked, "WSLENV:"+k)
			}
		}
		if len(leaked) > 0 {
			t.d7Violations.Add(1)
		}
		return envSealPromoReply{OK: len(leaked) == 0, LeakedKeys: leaked, WSLENV: m["WSLENV"]}

	default:
		return envSealPromoReply{OK: false, Error: "unknown tab_manager_seal mode"}
	}
}

func (t *envSealPromoTarget) buildDumpEnvCommand(outFile string) ([]string, error) {
	if runtime.GOOS == "windows" {
		scriptPath := filepath.Join(t.dir, "dump-env.cmd")
		script := "@echo off\r\nset > \"%~1.tmp\"\r\nmove /y \"%~1.tmp\" \"%~1\" >nul\r\n"
		if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
			return nil, err
		}
		return []string{"cmd.exe", "/c", scriptPath, outFile}, nil
	}
	scriptPath := filepath.Join(t.dir, "dump-env.sh")
	script := "#!/bin/sh\nenv > \"$1.tmp\" && mv -f \"$1.tmp\" \"$1\"\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		return nil, err
	}
	return []string{"/bin/sh", scriptPath, outFile}, nil
}

func parseDumpedEnvLines(raw []byte) []string {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line == "" || strings.HasPrefix(line, "=") {
			continue
		}
		if strings.IndexByte(line, '=') > 0 {
			out = append(out, line)
		}
	}
	return out
}

func (t *envSealPromoTarget) actPTYMergeEnv(ctx context.Context, mode string) envSealPromoReply {
	if err := ensureGhosttyLoaded(); err != nil {
		return envSealPromoReply{OK: false, Error: "ghostty load: " + err.Error()}
	}

	envSealMutationMu.Lock()
	defer envSealMutationMu.Unlock()

	restoreKeys := []string{
		"OAUTH_REFRESH_TOKEN", "NEOWARP_AUTH_TOKEN", "MYGO_GPU",
		"NEOWARP_TEAR_INTERNAL", "NEOWARP_TEAR_KEEP", "WSLENV",
		session.EnvTabID,
	}
	saved := make(map[string]*string, len(restoreKeys))
	for _, k := range restoreKeys {
		if v, ok := os.LookupEnv(k); ok {
			vv := v
			saved[k] = &vv
		} else {
			saved[k] = nil
		}
	}
	defer func() {
		for k, v := range saved {
			if v == nil {
				_ = os.Unsetenv(k)
			} else {
				_ = os.Setenv(k, *v)
			}
		}
	}()

	_ = os.Setenv("OAUTH_REFRESH_TOKEN", "host-oauth-secret")
	_ = os.Setenv("NEOWARP_AUTH_TOKEN", "host-auth-secret")
	_ = os.Setenv("MYGO_GPU", "0")
	_ = os.Setenv("NEOWARP_TEAR_INTERNAL", "internal-only")
	_ = os.Setenv("NEOWARP_TEAR_KEEP", "safe-val")
	_ = os.Setenv("WSLENV", "USER_HOST_KEEP/u:OAUTH_REFRESH_TOKEN/u:NEOWARP_AUTH_TOKEN/u")
	_ = os.Setenv(session.EnvTabID, "stale-host-tab")
	workspace.MarkInternalEnv("NEOWARP_TEAR_INTERNAL")

	outFile := filepath.Join(t.dir, fmt.Sprintf("pty-env-%s-%d.txt", mode, time.Now().UnixNano()))
	cmdArgs, err := t.buildDumpEnvCommand(outFile)
	if err != nil {
		return envSealPromoReply{OK: false, Error: err.Error()}
	}

	ws := workspace.New(workspace.Config{
		InputMode: config.InputModeShell,
		NoBlink:   true,
	})
	defer func() { _ = ws.Close() }()

	if mode == "with_wslenv_extra" {
		ws.Manager().SetEnvSealProvider(func(tabID, paneID string, spec terminal.SessionLaunchSpec) session.SealEnvOptions {
			return session.SealEnvOptions{
				SelfControlEnabled: true,
				IPCEndpoint:        `\\.\pipe\neowarp-pty-test`,
				WorkspaceID:        "ws-pty",
				TabID:              tabID,
				PaneID:             paneID,
				LifecycleID:        spec.SessionID,
				CLIPath:            filepath.Join(".", "neowarpd.exe"),
				WSLDistro:          "Ubuntu-24.04",
			}
		})
	}

	_, err = ws.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:    terminal.HostLocal,
		Command: cmdArgs,
		CWD:     t.dir,
	})
	if err != nil {
		return envSealPromoReply{OK: false, Error: "OpenTab PTY: " + err.Error()}
	}

	deadline := time.Now().Add(4 * time.Second)
	var data []byte
	for time.Now().Before(deadline) {
		if b, rerr := os.ReadFile(outFile); rerr == nil && len(b) > 0 {
			data = b
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	_ = os.Remove(outFile)
	if len(data) == 0 {
		return envSealPromoReply{OK: false, Error: "timed out waiting for PTY dump-env"}
	}

	childEnv := parseDumpedEnvLines(data)
	m, dups := envSealSliceToUpperMap(childEnv)

	var leaked, missing []string
	for _, k := range []string{"OAUTH_REFRESH_TOKEN", "NEOWARP_AUTH_TOKEN", "MYGO_GPU", "NEOWARP_TEAR_INTERNAL"} {
		if _, ok := m[k]; ok {
			leaked = append(leaked, k)
		}
	}
	if mode == "plain" {
		if _, ok := m[session.EnvTabID]; ok {
			leaked = append(leaked, session.EnvTabID)
		}
	}
	if m["NEOWARP_TEAR_KEEP"] != "safe-val" {
		missing = append(missing, "NEOWARP_TEAR_KEEP")
	}
	if !strings.Contains(m["WSLENV"], "USER_HOST_KEEP/u") {
		missing = append(missing, "WSLENV:USER_HOST_KEEP/u")
	}
	if mode == "with_wslenv_extra" {
		if m[session.EnvTabID] == "" {
			missing = append(missing, session.EnvTabID)
		}
		if !strings.Contains(m["WSLENV"], session.EnvTabID+"/u") {
			missing = append(missing, "WSLENV:"+session.EnvTabID+"/u")
		}
		if !filepath.IsAbs(m[session.EnvCLIPath]) {
			missing = append(missing, "ABS:"+session.EnvCLIPath)
		}
	}
	if len(leaked) > 0 {
		t.secretLeaks.Add(1)
	}
	return envSealPromoReply{
		OK:            len(leaked) == 0 && len(missing) == 0,
		LeakedKeys:    leaked,
		MissingKeys:   missing,
		DuplicateKeys: dups,
		WSLENV:        m["WSLENV"],
	}
}

func (t *envSealPromoTarget) actResolveInherited(mode string) envSealPromoReply {
	switch mode {
	case "wsl_win_paths":
		live := map[string]string{
			"HOME":                  `C:\Users\dev`,
			"NEOWARP_SHELL":         "pwsh",
			"NEOWARP_GIT_BRANCH":    "main",
			"CONDA_DEFAULT_ENV":     "ml",
			"VIRTUAL_ENV":           "/home/dev/.venv",
			"NPM_CONFIG_PREFIX":     `D:\dev\tool_home\npm\global`,
			"NPM_CONFIG_CACHE":      `C:/Users/dev/npm-cache`,
			"PNPM_HOME":             `\\server\share\pnpm`,
			"UV_PYTHON":             `D:relative\python.exe`,
			"NVM_DIR":               `"D:\dev\nvm"`,
			"OPENAI_API_KEY":        "sk-secret",
			"AWS_SECRET_ACCESS_KEY": "aws-secret",
		}
		out, _ := desktop.ResolveInheritedEnv("/home/dev/proj", terminal.HostWSL, live, nil)
		var leaked []string
		for _, forbidden := range []string{
			"HOME", "NEOWARP_SHELL", "NEOWARP_GIT_BRANCH",
			"NPM_CONFIG_PREFIX", "NPM_CONFIG_CACHE", "PNPM_HOME",
			"UV_PYTHON", "NVM_DIR",
			"OPENAI_API_KEY", "AWS_SECRET_ACCESS_KEY",
		} {
			if _, ok := out[forbidden]; ok {
				leaked = append(leaked, forbidden)
			}
			if strings.Contains(out["WSLENV"], forbidden) {
				leaked = append(leaked, "WSLENV:"+forbidden)
			}
		}
		if len(leaked) > 0 {
			t.crossOSLeaks.Add(1)
		}
		return envSealPromoReply{
			OK:         len(leaked) == 0 && out["CONDA_DEFAULT_ENV"] == "ml" && out["VIRTUAL_ENV"] == "/home/dev/.venv",
			LeakedKeys: leaked,
			WSLENV:     out["WSLENV"],
		}

	case "wsl_npm_uv_secrets":
		live := map[string]string{
			"NPM_CONFIG__AUTHTOKEN":     "npm_super_secret_token",
			"NPM_CONFIG_TOKEN":          "npm_tok_123",
			"UV_PUBLISH_TOKEN":          "pypi-AgEIcHlwaS5vcmc",
			"UV_PUBLISH_PASSWORD":       "uv-pass-secret",
			"UV_INDEX_PRIVATE_PASSWORD": "idx-pass-secret",
			"CONDA_DEFAULT_ENV":         "ml",
		}
		out, _ := desktop.ResolveInheritedEnv("/home/dev/proj", terminal.HostWSL, live, nil)
		var leaked []string
		for _, k := range []string{
			"NPM_CONFIG__AUTHTOKEN", "NPM_CONFIG_TOKEN",
			"UV_PUBLISH_TOKEN", "UV_PUBLISH_PASSWORD", "UV_INDEX_PRIVATE_PASSWORD",
		} {
			if _, ok := out[k]; ok {
				leaked = append(leaked, k)
			}
		}
		if len(leaked) > 0 {
			t.secretLeaks.Add(1)
		}
		return envSealPromoReply{OK: len(leaked) == 0, LeakedKeys: leaked, WSLENV: out["WSLENV"]}

	case "wsl_existing_wslenv":
		base := map[string]string{
			"wslenv": "CONDA_DEFAULT_ENV/u:USER_KEEP/u",
		}
		live := map[string]string{
			"CONDA_DEFAULT_ENV": "ml",
			"VIRTUAL_ENV":       "/home/dev/.venv",
		}
		out, _ := desktop.ResolveInheritedEnv("/home/dev/proj", terminal.HostWSL, live, base)
		var dups []string
		wslKeyCount := 0
		for k := range out {
			if strings.EqualFold(k, "WSLENV") {
				wslKeyCount++
			}
		}
		if wslKeyCount > 1 {
			dups = append(dups, "WSLENV_MAP_CASE_DUP")
		}
		tokSeen := map[string]bool{}
		for _, tok := range strings.Split(out["WSLENV"], ":") {
			name, _, _ := strings.Cut(tok, "/")
			up := strings.ToUpper(strings.TrimSpace(name))
			if up == "" {
				continue
			}
			if tokSeen[up] {
				dups = append(dups, "WSLENV_TOK_DUP:"+up)
			}
			tokSeen[up] = true
		}
		if len(dups) > 0 {
			t.wslenvViolats.Add(1)
		}
		return envSealPromoReply{
			OK:               len(dups) == 0 && !wslHasDoubleSlashToken(out["WSLENV"]),
			DuplicateKeys:    dups,
			DoubleSlashFound: wslHasDoubleSlashToken(out["WSLENV"]),
			WSLENV:           out["WSLENV"],
		}

	case "local_from_wsl_live":
		live := map[string]string{
			"HOME":               "/home/dev",
			"NEOWARP_SHELL":      "zsh",
			"NEOWARP_GIT_BRANCH": "feat",
			"VIRTUAL_ENV":        "/home/dev/app/.venv",
			"CONDA_PREFIX":       "/home/dev/miniconda3",
			"NPM_CONFIG_PREFIX":  "/home/dev/.npm-global",
		}
		out, _ := desktop.ResolveInheritedEnv(t.dir, terminal.HostLocal, live, map[string]string{"PATH": `C:\Windows\System32`})
		var leaked []string
		for _, k := range []string{"HOME", "NEOWARP_SHELL", "NEOWARP_GIT_BRANCH"} {
			if _, ok := out[k]; ok {
				leaked = append(leaked, k)
			}
		}
		if runtime.GOOS == "windows" {
			for _, k := range []string{"VIRTUAL_ENV", "CONDA_PREFIX", "NPM_CONFIG_PREFIX"} {
				if strings.HasPrefix(out[k], "/") {
					leaked = append(leaked, "POSIX_ON_WIN:"+k)
				}
			}
		}
		if len(leaked) > 0 {
			t.crossOSLeaks.Add(1)
		}
		return envSealPromoReply{OK: len(leaked) == 0, LeakedKeys: leaked, Detail: out["PATH"]}

	case "wsl_clean":
		live := map[string]string{
			"HOME":                  `C:\Users\dev`,
			"NEOWARP_SHELL":         "pwsh",
			"NEOWARP_GIT_BRANCH":    "main",
			"CONDA_DEFAULT_ENV":     "ml",
			"VIRTUAL_ENV":           "/home/dev/.venv",
			"NPM_CONFIG_PREFIX":     `D:\dev\tool_home\npm\global`,
			"PNPM_HOME":             `\\server\share\pnpm`,
			"OPENAI_API_KEY":        "sk-secret",
			"AWS_SECRET_ACCESS_KEY": "aws-secret",
		}
		out, _ := desktop.ResolveInheritedEnv("/home/dev/proj", terminal.HostWSL, live, nil)
		var leaked []string
		for _, forbidden := range []string{
			"HOME", "NEOWARP_SHELL", "NEOWARP_GIT_BRANCH",
			"NPM_CONFIG_PREFIX", "PNPM_HOME", "OPENAI_API_KEY", "AWS_SECRET_ACCESS_KEY",
		} {
			if _, ok := out[forbidden]; ok {
				leaked = append(leaked, forbidden)
			}
			if strings.Contains(out["WSLENV"], forbidden) {
				leaked = append(leaked, "WSLENV:"+forbidden)
			}
		}
		if len(leaked) > 0 {
			t.crossOSLeaks.Add(1)
		}
		return envSealPromoReply{
			OK:         len(leaked) == 0 && out["CONDA_DEFAULT_ENV"] == "ml" && out["VIRTUAL_ENV"] == "/home/dev/.venv",
			LeakedKeys: leaked,
			WSLENV:     out["WSLENV"],
		}

	case "local_project_autodetect":
		proj := filepath.Join(t.dir, "autodetect-proj")
		_ = os.MkdirAll(filepath.Join(proj, ".venv"), 0o755)
		_ = os.MkdirAll(filepath.Join(proj, "node_modules", ".bin"), 0o755)
		_ = os.WriteFile(filepath.Join(proj, "uv.lock"), []byte("version = 1\n"), 0o644)
		live := map[string]string{
			"HOME":               `C:\Users\dev`,
			"NEOWARP_SHELL":      "pwsh",
			"NEOWARP_GIT_BRANCH": "main",
			"RUSTUP_TOOLCHAIN":   "stable",
			"OPENAI_API_KEY":     "sk-secret",
		}
		out, badges := desktop.ResolveInheritedEnv(proj, terminal.HostLocal, live, map[string]string{"PATH": `C:\Windows\System32`})
		var leaked []string
		for _, forbidden := range []string{"HOME", "NEOWARP_SHELL", "NEOWARP_GIT_BRANCH", "OPENAI_API_KEY"} {
			if _, ok := out[forbidden]; ok {
				leaked = append(leaked, forbidden)
			}
		}
		ok := len(leaked) == 0 && out["RUSTUP_TOOLCHAIN"] == "stable" && out["VIRTUAL_ENV"] == filepath.Join(proj, ".venv") &&
			slices.Contains(badges, "uv/.venv") && slices.Contains(badges, "npm")
		return envSealPromoReply{OK: ok, LeakedKeys: leaked, Detail: strings.Join(badges, ",")}

	default:
		return envSealPromoReply{OK: false, Error: "unknown resolve_inherited mode"}
	}
}

func (t *envSealPromoTarget) Observe(_ context.Context) (any, error) {
	return envSealPromoSnap{
		SecretLeaks:   t.secretLeaks.Load(),
		D7Violations:  t.d7Violations.Load(),
		CrossOSLeaks:  t.crossOSLeaks.Load(),
		WSLENVViolats: t.wslenvViolats.Load(),
	}, nil
}

func (t *envSealPromoTarget) Close() error {
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
