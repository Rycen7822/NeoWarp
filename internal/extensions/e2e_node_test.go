package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func requireLocalNode(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("local node binary is required for E2E tests: %v", err)
	}
	return bin
}

func waitForProcessDead(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !IsProcessAlive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected PID %d to be terminated within %v, but it is still alive", pid, timeout)
}

const dedicatedTestPluginJS = `import { spawn } from "node:child_process";

const JSONRPC = "2.0";
let nextId = 1;
const pending = new Map();
let grandchild = null;

function writeFrame(msg) {
  process.stdout.write(JSON.stringify(msg) + "\n");
}

function callHost(method, params) {
  const id = nextId++;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    writeFrame({ jsonrpc: JSONRPC, id, method, params });
  });
}

async function handleRequest(req) {
  const reply = (result) => writeFrame({ jsonrpc: JSONRPC, id: req.id, result });
  const fail = (code, message) => writeFrame({ jsonrpc: JSONRPC, id: req.id, error: { code, message } });

  try {
    if (req.method === "plugin.initialize") {
      reply({ ok: true, pid: process.pid });
      return;
    }
    if (req.method === "plugin.activate") {
      reply({ activated: true, pid: process.pid });
      return;
    }
    if (req.method === "plugin.deactivate") {
      reply({ deactivated: true });
      return;
    }
    if (req.method === "plugin.command.invoke") {
      const cmd = req.params?.command;
      if (cmd === "inspect_env") {
        const keys = [
          "NODE_OPTIONS",
          "NODE_PATH",
          "NODE_EXTRA_CA_CERTS",
          "TS_NODE_OPTIONS",
          "HTTP_PROXY",
          "HTTPS_PROXY",
          "ALL_PROXY",
          "LD_PRELOAD",
          "NODE_ENV",
          "NEOWARP_PLUGIN_HOST",
          "NEOWARP_ISOLATION",
          "NEOWARP_PLUGIN_ID",
        ];
        const env = {};
        for (const k of keys) {
          env[k] = process.env[k] === undefined ? null : process.env[k];
        }
        reply({ pid: process.pid, env });
        return;
      }
      if (cmd === "call_host") {
        const targetMethod = req.params?.args?.method;
        const targetParams = req.params?.args?.params ?? {};
        try {
          const res = await callHost(targetMethod, targetParams);
          reply({ allowed: true, result: res });
        } catch (err) {
          reply({ allowed: false, code: err.code ?? -1, message: err.message });
        }
        return;
      }
      if (cmd === "spawn_grandchild") {
        grandchild = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
          stdio: "ignore",
        });
        reply({ pid: process.pid, grandchildPid: grandchild.pid });
        return;
      }
      if (cmd === "crash_now") {
        reply({ crashing: true });
        setTimeout(() => process.exit(42), 15);
        return;
      }
      fail(-32601, "unknown command: " + cmd);
      return;
    }
    fail(-32601, "unknown method: " + req.method);
  } catch (err) {
    fail(-32603, err instanceof Error ? err.message : String(err));
  }
}

let buf = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  buf += chunk;
  let nl;
  while ((nl = buf.indexOf("\n")) !== -1) {
    const line = buf.slice(0, nl).trim();
    buf = buf.slice(nl + 1);
    if (!line) continue;
    const msg = JSON.parse(line);
    if (msg.method) {
      void handleRequest(msg);
    } else if (msg.id !== undefined) {
      const slot = pending.get(msg.id);
      if (slot) {
        pending.delete(msg.id);
        if (msg.error) {
          const e = new Error(msg.error.message);
          e.code = msg.error.code;
          slot.reject(e);
        } else {
          slot.resolve(msg.result);
        }
      }
    }
  }
});

process.stdin.on("end", () => {
  process.exit(0);
});
`

const sharedTestPluginJS = `export function activate(ctx) {
  ctx.onRequest("plugin.command.invoke", async (params) => {
    const cmd = params?.command;
    if (cmd === "whoami") {
      return {
        pluginId: ctx.pluginId,
        pid: process.pid,
        nodeOptions: process.env.NODE_OPTIONS ?? null,
        nodePath: process.env.NODE_PATH ?? null,
        isolation: process.env.NEOWARP_ISOLATION ?? null,
      };
    }
    if (cmd === "call_host") {
      try {
        const res = await ctx.callHost(params.args.method, params.args.params ?? {});
        return { allowed: true, result: res };
      } catch (err) {
        return { allowed: false, code: err.code ?? -1, message: err.message };
      }
    }
    throw new Error("unknown command: " + cmd);
  });
  return { ok: true, pid: process.pid };
}

export function deactivate() {
  return { ok: true };
}
`

func writeE2EPlugin(
	t *testing.T,
	dir string,
	manifestJSON string,
	entryName string,
	scriptBody string,
) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFileName), []byte(manifestJSON), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, entryName), []byte(scriptBody), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}
}

func TestE2EDedicatedNodePluginEnvScrubCapabilityAndLatency(t *testing.T) {
	nodeBin := requireLocalNode(t)

	// Poison parent process environment to verify strict child scrubbing in real Node.
	t.Setenv("NODE_OPTIONS", "--max-old-space-size=128")
	t.Setenv("NODE_PATH", "/poisoned/node_modules")
	t.Setenv("NODE_EXTRA_CA_CERTS", "/poisoned/ca.pem")
	t.Setenv("TS_NODE_OPTIONS", "--transpile-only")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9999")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9999")
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:9999")
	t.Setenv("LD_PRELOAD", "/poisoned/lib.so")

	tmp := t.TempDir()
	pluginDir := filepath.Join(tmp, "ded-plugin")
	writeE2EPlugin(t, pluginDir, `{
		"id": "thirdparty.demo",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "plugin.mjs",
		"activation": ["onCommand:demo"],
		"capabilities": ["workspace.read"],
		"lifecycle": {
			"group": "thirdparty-demo",
			"idleTimeoutMs": 5000,
			"isolation": "shared"
		},
		"limits": {
			"concurrentRequests": 4,
			"queueBytes": 65536
		}
	}`, "plugin.mjs", dedicatedTestPluginJS)

	rt, err := NewRuntimeManager(RuntimeManagerOptions{
		AllowSystemNode: true,
		SystemNodePath:  nodeBin,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}

	proxy := NewCapabilityProxy()
	var allowedCalls atomic.Int32
	var deniedHandlerCalls atomic.Int32
	proxy.Handle(rpcv1.MethodHostWorkspaceRead, func(_ context.Context, pluginID, _ string, _ json.RawMessage) (any, error) {
		allowedCalls.Add(1)
		return map[string]string{"ok": "yes", "plugin": pluginID}, nil
	})
	proxy.Handle(rpcv1.MethodHostNetworkRequest, func(_ context.Context, _ string, _ string, _ json.RawMessage) (any, error) {
		deniedHandlerCalls.Add(1)
		return map[string]string{"should": "never run"}, nil
	})
	proxy.Handle(rpcv1.MethodHostRunnerExecute, func(_ context.Context, _ string, _ string, _ json.RawMessage) (any, error) {
		deniedHandlerCalls.Add(1)
		return map[string]string{"should": "never run"}, nil
	})

	host, err := NewHost(HostOptions{
		Runtime:     rt,
		Proxy:       proxy,
		WorkspaceID: "ws-e2e-1",
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	reg, err := host.Registry().RegisterFromDir(pluginDir, OriginThirdParty)
	if err != nil {
		t.Fatalf("RegisterFromDir: %v", err)
	}
	if reg.Isolation.Effective != rpcv1.IsolationDedicated || !reg.Isolation.Forced {
		t.Fatalf("third-party plugin must be forced to dedicated: %+v", reg.Isolation)
	}
	if host.SpawnCount() != 0 || host.LiveProcessCount() != 0 {
		t.Fatalf("expected 0 Node processes before activation")
	}

	// Pin installed version files externally via VersionRef before activation.
	extVerLease, err := host.AcquireVersionRef("thirdparty.demo", "artifact-view")
	if err != nil {
		t.Fatalf("AcquireVersionRef: %v", err)
	}
	defer extVerLease.Release()

	ctx := context.Background()
	start := time.Now()
	lease, err := host.Activate(ctx, "thirdparty.demo")
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	latency := time.Since(start)
	t.Logf("dedicated Node activation latency: %v", latency)
	if latency > 5*time.Second {
		t.Fatalf("activation latency too high: %v", latency)
	}

	st, err := host.Status("thirdparty.demo")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.State != StateActive || st.RuntimeRefs != 1 || st.VersionRefs != 2 || st.ProcessPID <= 0 {
		t.Fatalf("unexpected active status: %+v", st)
	}
	childPID := st.ProcessPID

	// 1. Verify strict env scrubbing INSIDE the live child Node process.
	var envResp struct {
		PID int                `json:"pid"`
		Env map[string]*string `json:"env"`
	}
	if err := host.InvokeCommand(ctx, "thirdparty.demo", "inspect_env", nil, &envResp); err != nil {
		t.Fatalf("inspect_env: %v", err)
	}
	if envResp.PID != childPID {
		t.Fatalf("child PID mismatch: reported %d, tracked %d", envResp.PID, childPID)
	}
	stripped := []string{
		"NODE_OPTIONS", "NODE_PATH", "NODE_EXTRA_CA_CERTS",
		"TS_NODE_OPTIONS", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "LD_PRELOAD",
	}
	for _, k := range stripped {
		if envResp.Env[k] != nil {
			t.Errorf("poisoned env %s leaked into child Node: %q", k, *envResp.Env[k])
		}
	}
	if envResp.Env["NODE_ENV"] == nil || *envResp.Env["NODE_ENV"] != "production" {
		t.Errorf("expected NODE_ENV=production in child, got %v", envResp.Env["NODE_ENV"])
	}
	if envResp.Env["NEOWARP_ISOLATION"] == nil || *envResp.Env["NEOWARP_ISOLATION"] != "dedicated" {
		t.Errorf("expected NEOWARP_ISOLATION=dedicated in child, got %v", envResp.Env["NEOWARP_ISOLATION"])
	}

	// 2. Verify allowed capability passes through proxy.
	var allowResp struct {
		Allowed bool              `json:"allowed"`
		Result  map[string]string `json:"result"`
	}
	if err := host.InvokeCommand(ctx, "thirdparty.demo", "call_host", map[string]any{
		"method": rpcv1.MethodHostWorkspaceRead,
	}, &allowResp); err != nil {
		t.Fatalf("call_host allowed: %v", err)
	}
	if !allowResp.Allowed || allowResp.Result["plugin"] != "thirdparty.demo" || allowedCalls.Load() != 1 {
		t.Fatalf("unexpected allowed response: %+v calls=%d", allowResp, allowedCalls.Load())
	}

	// 3. Verify undeclared capabilities are rejected with CodeCapabilityDenied (-32002).
	for _, deniedMethod := range []string{rpcv1.MethodHostNetworkRequest, rpcv1.MethodHostRunnerExecute} {
		var denyResp struct {
			Allowed bool   `json:"allowed"`
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if err := host.InvokeCommand(ctx, "thirdparty.demo", "call_host", map[string]any{
			"method": deniedMethod,
		}, &denyResp); err != nil {
			t.Fatalf("call_host %s: %v", deniedMethod, err)
		}
		if denyResp.Allowed || denyResp.Code != rpcv1.CodeCapabilityDenied {
			t.Fatalf("expected denial code %d for %s, got %+v",
				rpcv1.CodeCapabilityDenied, deniedMethod, denyResp)
		}
	}
	if deniedHandlerCalls.Load() != 0 {
		t.Fatalf("undeclared capability handlers must never run; got %d calls", deniedHandlerCalls.Load())
	}

	// 4. Release RuntimeRef -> 0 live Node processes, while external VersionRef remains 1.
	if err := lease.Release(ctx); err != nil {
		t.Fatalf("lease.Release: %v", err)
	}
	if host.LiveProcessCount() != 0 {
		t.Fatalf("expected 0 live child Node processes after deactivate, got %d", host.LiveProcessCount())
	}
	waitForProcessDead(t, childPID, 3*time.Second)

	stAfter, err := host.Status("thirdparty.demo")
	if err != nil {
		t.Fatalf("Status after deactivate: %v", err)
	}
	if stAfter.State != StateDeactivated || stAfter.RuntimeRefs != 0 || stAfter.VersionRefs != 1 {
		t.Fatalf("expected deactivated with RuntimeRefs=0 and VersionRefs=1, got %+v", stAfter)
	}
	extVerLease.Release()
	stFinal, _ := host.Status("thirdparty.demo")
	if stFinal.VersionRefs != 0 {
		t.Fatalf("expected VersionRefs=0 after releasing external lease, got %d", stFinal.VersionRefs)
	}
}

func TestE2EDedicatedSubprocessTreeCleanupOnDeactivateAndCrash(t *testing.T) {
	nodeBin := requireLocalNode(t)
	tmp := t.TempDir()
	pluginDir := filepath.Join(tmp, "subproc-plugin")

	// Built-in plugin declaring spawns_subprocesses=true MUST be forced to dedicated.
	writeE2EPlugin(t, pluginDir, `{
		"id": "builtin.subproc",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "plugin.mjs",
		"activation": ["*"],
		"capabilities": [],
		"lifecycle": {
			"group": "builtin-light",
			"idleTimeoutMs": 5000,
			"isolation": "shared"
		},
		"spawns_subprocesses": true,
		"limits": {
			"concurrentRequests": 4,
			"queueBytes": 65536
		}
	}`, "plugin.mjs", dedicatedTestPluginJS)

	rt, err := NewRuntimeManager(RuntimeManagerOptions{
		AllowSystemNode: true,
		SystemNodePath:  nodeBin,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}

	crashCh := make(chan string, 2)
	host, err := NewHost(HostOptions{
		Runtime:   rt,
		KillGrace: 250 * time.Millisecond,
		OnCrash: func(pluginID string, _ error) {
			crashCh <- pluginID
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	reg, err := host.Registry().RegisterFromDir(pluginDir, OriginBuiltIn)
	if err != nil {
		t.Fatalf("RegisterFromDir: %v", err)
	}
	if reg.Isolation.Effective != rpcv1.IsolationDedicated || !reg.Isolation.Forced {
		t.Fatalf("spawns_subprocesses=true must force dedicated isolation: %+v", reg.Isolation)
	}

	ctx := context.Background()

	// Phase A: Deactivate reaps BOTH child Node and grandchild subprocess.
	lease1, err := host.Activate(ctx, "builtin.subproc")
	if err != nil {
		t.Fatalf("Activate phase A: %v", err)
	}
	var spawnRes1 struct {
		PID           int `json:"pid"`
		GrandchildPID int `json:"grandchildPid"`
	}
	if err := host.InvokeCommand(ctx, "builtin.subproc", "spawn_grandchild", nil, &spawnRes1); err != nil {
		t.Fatalf("spawn_grandchild phase A: %v", err)
	}
	if spawnRes1.PID <= 0 || spawnRes1.GrandchildPID <= 0 {
		t.Fatalf("invalid PIDs: %+v", spawnRes1)
	}
	if err := lease1.Release(ctx); err != nil {
		t.Fatalf("Release phase A: %v", err)
	}
	if host.LiveProcessCount() != 0 {
		t.Fatalf("expected 0 live processes after deactivate, got %d", host.LiveProcessCount())
	}
	waitForProcessDead(t, spawnRes1.PID, 3*time.Second)
	waitForProcessDead(t, spawnRes1.GrandchildPID, 3*time.Second)

	// Phase B: Unexpected crash reaps grandchild process tree and marks StateCrashed.
	lease2, err := host.Activate(ctx, "builtin.subproc")
	if err != nil {
		t.Fatalf("Activate phase B: %v", err)
	}
	defer func() { _ = lease2.Release(ctx) }()

	var spawnRes2 struct {
		PID           int `json:"pid"`
		GrandchildPID int `json:"grandchildPid"`
	}
	if err := host.InvokeCommand(ctx, "builtin.subproc", "spawn_grandchild", nil, &spawnRes2); err != nil {
		t.Fatalf("spawn_grandchild phase B: %v", err)
	}
	if err := host.InvokeCommand(ctx, "builtin.subproc", "crash_now", nil, nil); err != nil {
		t.Fatalf("crash_now: %v", err)
	}

	select {
	case crashedID := <-crashCh:
		if crashedID != "builtin.subproc" {
			t.Fatalf("unexpected crashed plugin ID: %s", crashedID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for crash callback")
	}

	if host.LiveProcessCount() != 0 {
		t.Fatalf("expected 0 live processes after crash cleanup, got %d", host.LiveProcessCount())
	}
	waitForProcessDead(t, spawnRes2.PID, 3*time.Second)
	waitForProcessDead(t, spawnRes2.GrandchildPID, 3*time.Second)

	st, _ := host.Status("builtin.subproc")
	if st.State != StateCrashed || st.RuntimeRefs != 0 || st.CrashCount != 1 {
		t.Fatalf("unexpected crashed status: %+v", st)
	}

	// Phase C: Recovery after crash works cleanly and tears down to 0 processes.
	lease3, err := host.Activate(ctx, "builtin.subproc")
	if err != nil {
		t.Fatalf("re-activate after crash: %v", err)
	}
	stRecovered, _ := host.Status("builtin.subproc")
	if stRecovered.State != StateActive || stRecovered.ProcessPID <= 0 {
		t.Fatalf("expected recovered active state, got %+v", stRecovered)
	}
	if err := lease3.Release(ctx); err != nil {
		t.Fatalf("Release phase C: %v", err)
	}
	if host.LiveProcessCount() != 0 {
		t.Fatalf("expected 0 live processes after recovery release, got %d", host.LiveProcessCount())
	}
	waitForProcessDead(t, stRecovered.ProcessPID, 3*time.Second)
}

func TestE2ESharedNodeHostGroupIsolationAndZeroRefTeardown(t *testing.T) {
	nodeBin := requireLocalNode(t)
	t.Setenv("NODE_OPTIONS", "--max-old-space-size=128")
	t.Setenv("NODE_PATH", "/poisoned/shared")

	tmp := t.TempDir()
	alphaDir := filepath.Join(tmp, "alpha")
	betaDir := filepath.Join(tmp, "beta")

	writeE2EPlugin(t, alphaDir, `{
		"id": "builtin.alpha",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "index.mjs",
		"activation": ["*"],
		"capabilities": ["workspace.read"],
		"lifecycle": {
			"group": "builtin-light",
			"idleTimeoutMs": 5000,
			"isolation": "shared"
		},
		"long_lived_connections": false,
		"spawns_subprocesses": false,
		"limits": {
			"concurrentRequests": 4,
			"queueBytes": 65536
		}
	}`, "index.mjs", sharedTestPluginJS)

	writeE2EPlugin(t, betaDir, `{
		"id": "builtin.beta",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "index.mjs",
		"activation": ["*"],
		"capabilities": ["git.read"],
		"lifecycle": {
			"group": "builtin-light",
			"idleTimeoutMs": 5000,
			"isolation": "shared"
		},
		"long_lived_connections": false,
		"spawns_subprocesses": false,
		"limits": {
			"concurrentRequests": 4,
			"queueBytes": 65536
		}
	}`, "index.mjs", sharedTestPluginJS)

	rt, err := NewRuntimeManager(RuntimeManagerOptions{
		AllowSystemNode: true,
		SystemNodePath:  nodeBin,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}

	proxy := NewCapabilityProxy()
	proxy.Handle(rpcv1.MethodHostWorkspaceRead, func(_ context.Context, pluginID, _ string, _ json.RawMessage) (any, error) {
		return map[string]string{"cap": "workspace.read", "plugin": pluginID}, nil
	})
	proxy.Handle(rpcv1.MethodHostGitRead, func(_ context.Context, pluginID, _ string, _ json.RawMessage) (any, error) {
		return map[string]string{"cap": "git.read", "plugin": pluginID}, nil
	})

	host, err := NewHost(HostOptions{Runtime: rt, Proxy: proxy})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	if _, err := host.Registry().RegisterFromDir(alphaDir, OriginBuiltIn); err != nil {
		t.Fatalf("register alpha: %v", err)
	}
	if _, err := host.Registry().RegisterFromDir(betaDir, OriginBuiltIn); err != nil {
		t.Fatalf("register beta: %v", err)
	}

	ctx := context.Background()
	leaseAlpha, err := host.Activate(ctx, "builtin.alpha")
	if err != nil {
		t.Fatalf("activate alpha: %v", err)
	}
	leaseBeta, err := host.Activate(ctx, "builtin.beta")
	if err != nil {
		t.Fatalf("activate beta: %v", err)
	}

	if host.LiveProcessCount() != 1 || host.SpawnCount() != 1 {
		t.Fatalf("shared group must use exactly 1 Node process: live=%d spawns=%d",
			host.LiveProcessCount(), host.SpawnCount())
	}

	var whoAlpha, whoBeta struct {
		PluginID    string  `json:"pluginId"`
		PID         int     `json:"pid"`
		NodeOptions *string `json:"nodeOptions"`
		NodePath    *string `json:"nodePath"`
		Isolation   *string `json:"isolation"`
	}
	if err := host.InvokeCommand(ctx, "builtin.alpha", "whoami", nil, &whoAlpha); err != nil {
		t.Fatalf("whoami alpha: %v", err)
	}
	if err := host.InvokeCommand(ctx, "builtin.beta", "whoami", nil, &whoBeta); err != nil {
		t.Fatalf("whoami beta: %v", err)
	}
	if whoAlpha.PID <= 0 || whoAlpha.PID != whoBeta.PID {
		t.Fatalf("shared group plugins must share one PID: alpha=%d beta=%d",
			whoAlpha.PID, whoBeta.PID)
	}
	if whoAlpha.NodeOptions != nil || whoAlpha.NodePath != nil {
		t.Fatalf("env scrubbing failed in shared host: %+v", whoAlpha)
	}
	sharedPID := whoAlpha.PID

	// Verify per-plugin capability isolation inside the shared Node host.
	type hostCallResult struct {
		Allowed bool   `json:"allowed"`
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	var alphaWS, alphaGit, betaGit, betaWS hostCallResult
	_ = host.InvokeCommand(ctx, "builtin.alpha", "call_host", map[string]any{
		"method": rpcv1.MethodHostWorkspaceRead,
	}, &alphaWS)
	_ = host.InvokeCommand(ctx, "builtin.alpha", "call_host", map[string]any{
		"method": rpcv1.MethodHostGitRead,
	}, &alphaGit)
	_ = host.InvokeCommand(ctx, "builtin.beta", "call_host", map[string]any{
		"method": rpcv1.MethodHostGitRead,
	}, &betaGit)
	_ = host.InvokeCommand(ctx, "builtin.beta", "call_host", map[string]any{
		"method": rpcv1.MethodHostWorkspaceRead,
	}, &betaWS)

	if !alphaWS.Allowed || alphaGit.Allowed || alphaGit.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("alpha capability enforcement mismatch: ws=%+v git=%+v", alphaWS, alphaGit)
	}
	if !betaGit.Allowed || betaWS.Allowed || betaWS.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("beta capability enforcement mismatch: git=%+v ws=%+v", betaGit, betaWS)
	}

	// Deactivate alpha -> group RuntimeRef is 1, shared Node stays alive for beta.
	if err := leaseAlpha.Release(ctx); err != nil {
		t.Fatalf("release alpha: %v", err)
	}
	if host.GroupRuntimeRefs("builtin-light") != 1 || host.LiveProcessCount() != 1 {
		t.Fatalf("shared process should remain alive while beta ref=1: refs=%d live=%d",
			host.GroupRuntimeRefs("builtin-light"), host.LiveProcessCount())
	}
	if err := host.InvokeCommand(ctx, "builtin.beta", "whoami", nil, &whoBeta); err != nil {
		t.Fatalf("beta should still respond while alpha deactivated: %v", err)
	}

	// Deactivate beta -> group total RuntimeRef == 0 -> entire shared Node torn down.
	if err := leaseBeta.Release(ctx); err != nil {
		t.Fatalf("release beta: %v", err)
	}
	if host.GroupRuntimeRefs("builtin-light") != 0 || host.LiveProcessCount() != 0 {
		t.Fatalf("shared process must tear down at group RuntimeRef==0: refs=%d live=%d",
			host.GroupRuntimeRefs("builtin-light"), host.LiveProcessCount())
	}
	waitForProcessDead(t, sharedPID, 3*time.Second)
}

func TestE2EDisableEnableAndQueueLimits(t *testing.T) {
	nodeBin := requireLocalNode(t)
	tmp := t.TempDir()
	pluginDir := filepath.Join(tmp, "q-plugin")

	writeE2EPlugin(t, pluginDir, `{
		"id": "thirdparty.limits",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "plugin.mjs",
		"activation": ["*"],
		"capabilities": [],
		"lifecycle": {
			"group": "g",
			"idleTimeoutMs": 5000,
			"isolation": "dedicated"
		},
		"limits": {
			"concurrentRequests": 2,
			"queueBytes": 128
		}
	}`, "plugin.mjs", dedicatedTestPluginJS)

	rt, err := NewRuntimeManager(RuntimeManagerOptions{
		AllowSystemNode: true,
		SystemNodePath:  nodeBin,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}
	host, err := NewHost(HostOptions{Runtime: rt})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	if _, err := host.Registry().RegisterFromDir(pluginDir, OriginThirdParty); err != nil {
		t.Fatalf("register: %v", err)
	}

	ctx := context.Background()
	lease, err := host.Activate(ctx, "thirdparty.limits")
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	defer func() { _ = lease.Release(ctx) }()

	st, _ := host.Status("thirdparty.limits")
	pid := st.ProcessPID

	// Payload exceeding manifest.limits.queueBytes (128) must be rejected.
	bigArg := make([]byte, 512)
	for i := range bigArg {
		bigArg[i] = 'a'
	}
	err = host.InvokeCommand(ctx, "thirdparty.limits", "inspect_env", string(bigArg), nil)
	if !errors.Is(err, ErrQueueLimitExceeded) {
		t.Fatalf("expected ErrQueueLimitExceeded, got %v", err)
	}

	// Disabling an active plugin tears down Node and blocks activation until re-enabled.
	if err := host.Disable(ctx, "thirdparty.limits"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if host.LiveProcessCount() != 0 {
		t.Fatalf("expected 0 live processes after Disable, got %d", host.LiveProcessCount())
	}
	waitForProcessDead(t, pid, 3*time.Second)

	if _, err := host.Activate(ctx, "thirdparty.limits"); !errors.Is(err, ErrPluginDisabled) {
		t.Fatalf("expected ErrPluginDisabled while disabled, got %v", err)
	}
	if err := host.Enable("thirdparty.limits"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	stReenabled, _ := host.Status("thirdparty.limits")
	if stReenabled.State != StateRegistered {
		t.Fatalf("expected StateRegistered after Enable, got %s", stReenabled.State)
	}
}

func TestE2EConcurrentActivateSingleflight(t *testing.T) {
	nodeBin := requireLocalNode(t)
	tmp := t.TempDir()
	pluginDir := filepath.Join(tmp, "sf-plugin")

	writeE2EPlugin(t, pluginDir, `{
		"id": "thirdparty.singleflight",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "plugin.mjs",
		"activation": ["*"],
		"capabilities": [],
		"lifecycle": {
			"group": "sf",
			"idleTimeoutMs": 5000,
			"isolation": "dedicated"
		},
		"limits": {
			"concurrentRequests": 4,
			"queueBytes": 65536
		}
	}`, "plugin.mjs", dedicatedTestPluginJS)

	rt, err := NewRuntimeManager(RuntimeManagerOptions{
		AllowSystemNode: true,
		SystemNodePath:  nodeBin,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}
	host, err := NewHost(HostOptions{Runtime: rt})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	if _, err := host.Registry().RegisterFromDir(pluginDir, OriginThirdParty); err != nil {
		t.Fatalf("register: %v", err)
	}

	ctx := context.Background()
	const callers = 3
	leases := make([]*RuntimeLease, callers)
	errs := make([]error, callers)

	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			leases[idx], errs[idx] = host.Activate(ctx, "thirdparty.singleflight")
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d Activate failed: %v", i, err)
		}
	}
	if host.SpawnCount() != 1 || host.LiveProcessCount() != 1 {
		t.Fatalf("concurrent Activate must coalesce to 1 spawn: spawns=%d live=%d",
			host.SpawnCount(), host.LiveProcessCount())
	}
	st, _ := host.Status("thirdparty.singleflight")
	if st.RuntimeRefs != callers {
		t.Fatalf("expected RuntimeRefs=%d, got %d", callers, st.RuntimeRefs)
	}
	pid := st.ProcessPID

	// Release first two leases -> process must remain alive with RuntimeRefs=1.
	_ = leases[0].Release(ctx)
	_ = leases[1].Release(ctx)
	if host.LiveProcessCount() != 1 {
		t.Fatalf("expected process alive while 1 RuntimeRef remains")
	}

	// Release final lease -> 0 live Node processes.
	_ = leases[2].Release(ctx)
	if host.LiveProcessCount() != 0 {
		t.Fatalf("expected 0 live processes after releasing all leases, got %d", host.LiveProcessCount())
	}
	waitForProcessDead(t, pid, 3*time.Second)
}
