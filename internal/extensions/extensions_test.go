package extensions

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func writeManifestFixture(t *testing.T, dir string, rawJSON string, entryRel string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFileName), []byte(rawJSON), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if entryRel != "" {
		entryPath := filepath.Join(dir, filepath.FromSlash(entryRel))
		if err := os.MkdirAll(filepath.Dir(entryPath), 0o755); err != nil {
			t.Fatalf("mkdir entry parent: %v", err)
		}
		if err := os.WriteFile(entryPath, []byte("export {};\n"), 0o644); err != nil {
			t.Fatalf("write entry: %v", err)
		}
	}
}

func TestManifestDiscoveryAndZeroStartupSpawns(t *testing.T) {
	tmp := t.TempDir()
	builtInRoot := filepath.Join(tmp, "builtin")
	thirdPartyRoot := filepath.Join(tmp, "third_party")

	writeManifestFixture(t, filepath.Join(builtInRoot, "light-a"), `{
		"id": "builtin.light-a",
		"version": "1.2.0",
		"apiVersion": "1",
		"protocolVersion": "1",
		"runtime": "node",
		"entry": "dist/index.mjs",
		"activation": ["onCommand:light.ping", "*"],
		"capabilities": ["workspace.read"],
		"lifecycle": {
			"group": "builtin-light",
			"idleTimeoutMs": 30000,
			"isolation": "shared"
		},
		"long_lived_connections": false,
		"spawns_subprocesses": false,
		"limits": {
			"concurrentRequests": 4,
			"queueBytes": 1048576
		}
	}`, "dist/index.mjs")

	writeManifestFixture(t, filepath.Join(thirdPartyRoot, "ext-b"), `{
		"id": "vendor.ext-b",
		"version": "0.9.1",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "index.mjs",
		"activation": ["onLanguage:python"],
		"capabilities": ["workspace.read", "network"],
		"lifecycle": {
			"group": "vendor-group",
			"idleTimeoutMs": 15000,
			"isolation": "shared"
		},
		"limits": {
			"concurrentRequests": 2,
			"queueBytes": 524288
		}
	}`, "index.mjs")

	rt, err := NewRuntimeManager(RuntimeManagerOptions{
		InstallDir:      filepath.Join(tmp, "empty-rt"),
		AllowSystemNode: false,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}
	host, err := NewHost(HostOptions{Runtime: rt})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	found, err := host.Registry().Discover(
		DiscoveryRoot{Path: builtInRoot, Origin: OriginBuiltIn},
		DiscoveryRoot{Path: thirdPartyRoot, Origin: OriginThirdParty},
	)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 2 {
		t.Fatalf("discovered %d plugins, want 2", len(found))
	}
	if host.SpawnCount() != 0 || host.LiveProcessCount() != 0 {
		t.Fatalf("expected ZERO Node spawns at startup, got spawns=%d live=%d",
			host.SpawnCount(), host.LiveProcessCount())
	}

	light, ok := host.Registry().Get("builtin.light-a")
	if !ok {
		t.Fatal("builtin.light-a missing from registry")
	}
	if light.Isolation.Effective != rpcv1.IsolationShared || light.Isolation.HostGroup != "builtin-light" {
		t.Fatalf("unexpected built-in isolation: %+v", light.Isolation)
	}

	vendor, ok := host.Registry().Get("vendor.ext-b")
	if !ok {
		t.Fatal("vendor.ext-b missing from registry")
	}
	if vendor.Isolation.Effective != rpcv1.IsolationDedicated || !vendor.Isolation.Forced {
		t.Fatalf("third-party plugin must be forced to dedicated isolation: %+v", vendor.Isolation)
	}

	matched := host.Registry().MatchActivation("onLanguage:python")
	if len(matched) != 2 {
		t.Fatalf("expected wildcard + exact match (2), got %d", len(matched))
	}
	st, err := host.Status("builtin.light-a")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.State != StateRegistered || st.RuntimeRefs != 0 || st.VersionRefs != 0 {
		t.Fatalf("unexpected initial status: %+v", st)
	}
}

func TestManifestValidationRejectsInvalid(t *testing.T) {
	cases := []struct {
		name  string
		json  string
		entry string
	}{
		{
			name: "wrong apiVersion",
			json: `{"id":"a","version":"1.0.0","apiVersion":"2","runtime":"node",` +
				`"entry":"a.mjs","activation":[],"capabilities":[],` +
				`"lifecycle":{"group":"g","idleTimeoutMs":1000},` +
				`"limits":{"concurrentRequests":1,"queueBytes":1024}}`,
			entry: "a.mjs",
		},
		{
			name: "mismatched protocolVersion",
			json: `{"id":"a","version":"1.0.0","apiVersion":"1","protocolVersion":"9",` +
				`"runtime":"node","entry":"a.mjs","activation":[],"capabilities":[],` +
				`"lifecycle":{"group":"g","idleTimeoutMs":1000},` +
				`"limits":{"concurrentRequests":1,"queueBytes":1024}}`,
			entry: "a.mjs",
		},
		{
			name: "entry escapes root",
			json: `{"id":"a","version":"1.0.0","apiVersion":"1","runtime":"node",` +
				`"entry":"../outside.mjs","activation":[],"capabilities":[],` +
				`"lifecycle":{"group":"g","idleTimeoutMs":1000},` +
				`"limits":{"concurrentRequests":1,"queueBytes":1024}}`,
			entry: "a.mjs",
		},
		{
			name: "entry drive letter",
			json: `{"id":"a","version":"1.0.0","apiVersion":"1","runtime":"node",` +
				`"entry":"C:evil.mjs","activation":[],"capabilities":[],` +
				`"lifecycle":{"group":"g","idleTimeoutMs":1000},` +
				`"limits":{"concurrentRequests":1,"queueBytes":1024}}`,
			entry: "a.mjs",
		},
		{
			name: "missing entry file on disk",
			json: `{"id":"a","version":"1.0.0","apiVersion":"1","runtime":"node",` +
				`"entry":"missing.mjs","activation":[],"capabilities":[],` +
				`"lifecycle":{"group":"g","idleTimeoutMs":1000},` +
				`"limits":{"concurrentRequests":1,"queueBytes":1024}}`,
			entry: "",
		},
		{
			name: "unknown capability",
			json: `{"id":"a","version":"1.0.0","apiVersion":"1","runtime":"node",` +
				`"entry":"a.mjs","activation":[],"capabilities":["sudo.all"],` +
				`"lifecycle":{"group":"g","idleTimeoutMs":1000},` +
				`"limits":{"concurrentRequests":1,"queueBytes":1024}}`,
			entry: "a.mjs",
		},
		{
			name: "duplicate capability",
			json: `{"id":"a","version":"1.0.0","apiVersion":"1","runtime":"node",` +
				`"entry":"a.mjs","activation":[],"capabilities":["git.read","git.read"],` +
				`"lifecycle":{"group":"g","idleTimeoutMs":1000},` +
				`"limits":{"concurrentRequests":1,"queueBytes":1024}}`,
			entry: "a.mjs",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifestFixture(t, dir, tc.json, tc.entry)
			reg := NewRegistry()
			_, err := reg.RegisterFromDir(dir, OriginBuiltIn)
			if !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("expected ErrInvalidManifest, got %v", err)
			}
		})
	}
}

func TestIsolationPolicySharedVsDedicated(t *testing.T) {
	base := PluginManifest{
		Manifest: rpcv1.Manifest{
			ID:         "builtin.sample",
			Version:    "1.0.0",
			APIVersion: rpcv1.APIVersion,
			Runtime:    rpcv1.RuntimeNode,
			Entry:      "index.mjs",
			Lifecycle: rpcv1.LifecycleConfig{
				Group:         "builtin-light",
				IdleTimeoutMs: 30000,
				Isolation:     rpcv1.IsolationShared,
			},
			Limits: rpcv1.LimitsConfig{
				ConcurrentRequests: 4,
				QueueBytes:         1024 * 1024,
			},
		},
	}

	t.Run("builtin lightweight allows shared", func(t *testing.T) {
		dec := ResolveIsolationPolicy(base, OriginBuiltIn)
		if dec.Effective != rpcv1.IsolationShared || dec.Forced || dec.HostGroup != "builtin-light" {
			t.Fatalf("expected shared in builtin-light, got %+v", dec)
		}
	})

	t.Run("third-party forces dedicated", func(t *testing.T) {
		dec := ResolveIsolationPolicy(base, OriginThirdParty)
		if dec.Effective != rpcv1.IsolationDedicated || !dec.Forced {
			t.Fatalf("expected forced dedicated for third-party, got %+v", dec)
		}
	})

	traitCases := []struct {
		name   string
		mutate func(*PluginManifest)
	}{
		{"sse", func(m *PluginManifest) { m.SSE = true }},
		{"mcp", func(m *PluginManifest) { m.MCP = true }},
		{"long_lived_connections", func(m *PluginManifest) { m.LongLivedConnections = true }},
		{"spawns_subprocesses", func(m *PluginManifest) { m.SpawnsSubprocesses = true }},
	}
	for _, tc := range traitCases {
		t.Run("builtin with "+tc.name+" forces dedicated", func(t *testing.T) {
			m := cloneManifest(base)
			tc.mutate(&m)
			dec := ResolveIsolationPolicy(m, OriginBuiltIn)
			if dec.Effective != rpcv1.IsolationDedicated || !dec.Forced {
				t.Fatalf("expected forced dedicated for %s, got %+v", tc.name, dec)
			}
		})
	}
}

func TestLifecycleStateMachineTransitions(t *testing.T) {
	validPairs := [][2]LifecycleState{
		{StateRegistered, StateActivating},
		{StateRegistered, StateDisabled},
		{StateActivating, StateActive},
		{StateActivating, StateCrashed},
		{StateActivating, StateDeactivated},
		{StateActive, StateDraining},
		{StateActive, StateCrashed},
		{StateActive, StateDisabled},
		{StateDraining, StateDeactivated},
		{StateDraining, StateCrashed},
		{StateDeactivated, StateActivating},
		{StateCrashed, StateActivating},
		{StateDisabled, StateRegistered},
	}
	for _, pair := range validPairs {
		if !CanTransition(pair[0], pair[1]) {
			t.Errorf("expected transition %s -> %s to be allowed", pair[0], pair[1])
		}
	}

	invalidPairs := [][2]LifecycleState{
		{StateRegistered, StateActive},
		{StateRegistered, StateDraining},
		{StateDisabled, StateActivating},
		{StateDisabled, StateActive},
		{StateDeactivated, StateDraining},
	}
	for _, pair := range invalidPairs {
		if CanTransition(pair[0], pair[1]) {
			t.Errorf("expected transition %s -> %s to be rejected", pair[0], pair[1])
		}
	}
}

func TestNodeVersionParsingAndCompatibility(t *testing.T) {
	minVer, err := ParseNodeVersion(MinCompatibleNodeVersion)
	if err != nil {
		t.Fatalf("parse min: %v", err)
	}
	targetVer, err := ParseNodeVersion(TargetNodeVersion)
	if err != nil {
		t.Fatalf("parse target: %v", err)
	}
	if !targetVer.AtLeast(minVer) {
		t.Fatalf("target %s must be >= min %s", targetVer, minVer)
	}

	vLocal, err := ParseNodeVersion("v26.13.0\n")
	if err != nil || !vLocal.AtLeast(minVer) {
		t.Fatalf("v26.13.0 should be compatible: ver=%+v err=%v", vLocal, err)
	}
	vOld, err := ParseNodeVersion("v26.12.9")
	if err != nil {
		t.Fatalf("parse old: %v", err)
	}
	if vOld.AtLeast(minVer) {
		t.Fatalf("v26.12.9 must not satisfy >= %s", minVer)
	}
	if _, err := ParseNodeVersion("not-a-version"); !errors.Is(err, ErrRuntimeIncompatible) {
		t.Fatalf("expected ErrRuntimeIncompatible, got %v", err)
	}
}

func createMockZipArchive(t *testing.T, archivePath string, entries map[string][]byte) string {
	t.Helper()
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
	sum, err := ComputeSHA256(archivePath)
	if err != nil {
		t.Fatalf("ComputeSHA256: %v", err)
	}
	return sum
}

func createMockTarGzArchive(t *testing.T, archivePath string, entries map[string][]byte) string {
	t.Helper()
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create tar.gz: %v", err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
	sum, err := ComputeSHA256(archivePath)
	if err != nil {
		t.Fatalf("ComputeSHA256: %v", err)
	}
	return sum
}

func nodeBinaryRelName() string {
	if runtime.GOOS == "windows" {
		return "node-v26.15.0/node.exe"
	}
	return "node-v26.15.0/bin/node"
}

func TestRuntimeManagerSHA256AndOfflineInstall(t *testing.T) {
	tmp := t.TempDir()
	installDir := filepath.Join(tmp, "runtimes")

	rt, err := NewRuntimeManager(RuntimeManagerOptions{
		InstallDir:      installDir,
		AllowSystemNode: false,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}

	zipPath := filepath.Join(tmp, "node-26.15.0.zip")
	goodSum := createMockZipArchive(t, zipPath, map[string][]byte{
		nodeBinaryRelName(): []byte("mock-node-binary-26.15.0"),
	})

	badSum := strings.Repeat("0", 64)
	if _, err := rt.InstallFromOfflineArchive(context.Background(), zipPath, badSum, "26.15.0"); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}

	evilZip := filepath.Join(tmp, "evil.zip")
	evilSum := createMockZipArchive(t, evilZip, map[string][]byte{
		"../../escape.txt": []byte("evil"),
	})
	if _, err := rt.InstallFromOfflineArchive(context.Background(), evilZip, evilSum, "26.15.0"); !errors.Is(err, ErrInvalidRuntimeArchive) {
		t.Fatalf("expected ErrInvalidRuntimeArchive for zip-slip, got %v", err)
	}

	installed, err := rt.InstallFromOfflineArchive(context.Background(), zipPath, goodSum, "26.15.0")
	if err != nil {
		t.Fatalf("InstallFromOfflineArchive(zip): %v", err)
	}
	if installed.Source != RuntimeSourceManaged || installed.Version.String() != "26.15.0" {
		t.Fatalf("unexpected installed runtime: %+v", installed)
	}

	resolved, err := rt.ResolveForActivation(context.Background())
	if err != nil {
		t.Fatalf("ResolveForActivation: %v", err)
	}
	if resolved.BinaryPath != installed.BinaryPath || resolved.SHA256 != installed.SHA256 {
		t.Fatalf("resolved mismatch: got %+v, want %+v", resolved, installed)
	}

	if err := os.WriteFile(resolved.BinaryPath, []byte("tampered"), 0o644); err != nil {
		t.Fatalf("tamper binary: %v", err)
	}
	if _, err := rt.ResolveForActivation(context.Background()); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch on tampered binary, got %v", err)
	}

	tgzPath := filepath.Join(tmp, "node-26.15.0.tar.gz")
	tgzSum := createMockTarGzArchive(t, tgzPath, map[string][]byte{
		nodeBinaryRelName(): []byte("mock-node-binary-tgz-26.15.0"),
	})
	if _, err := rt.InstallFromOfflineArchive(context.Background(), tgzPath, tgzSum, "26.15.0"); err != nil {
		t.Fatalf("InstallFromOfflineArchive(tar.gz): %v", err)
	}
}

func TestActivationStrictlyForbidsNetworkDownload(t *testing.T) {
	tmp := t.TempDir()
	archivePath := filepath.Join(tmp, "node-v26.15.0.zip")
	archiveSum := createMockZipArchive(t, archivePath, map[string][]byte{
		nodeBinaryRelName(): []byte("mirror-node-binary"),
	})
	archiveBytes, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}

	var mirrorHits atomic.Int32
	failingMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failingMirror.Close()

	goodMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(archiveBytes)
	}))
	defer goodMirror.Close()

	rt, err := NewRuntimeManager(RuntimeManagerOptions{
		InstallDir:      filepath.Join(tmp, "runtimes"),
		Mirrors:         []string{failingMirror.URL, goodMirror.URL},
		AllowSystemNode: false,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}

	host, err := NewHost(HostOptions{Runtime: rt})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	pluginDir := filepath.Join(tmp, "plugin-a")
	writeManifestFixture(t, pluginDir, `{
		"id": "test.no-net",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "index.mjs",
		"activation": ["*"],
		"capabilities": [],
		"lifecycle": {"group": "g", "idleTimeoutMs": 5000, "isolation": "dedicated"},
		"limits": {"concurrentRequests": 2, "queueBytes": 65536}
	}`, "index.mjs")
	if _, err := host.Registry().RegisterFromDir(pluginDir, OriginThirdParty); err != nil {
		t.Fatalf("RegisterFromDir: %v", err)
	}

	if _, err := host.Activate(context.Background(), "test.no-net"); !errors.Is(err, ErrRuntimeNotInstalled) {
		t.Fatalf("expected ErrRuntimeNotInstalled, got %v", err)
	}
	if hits := mirrorHits.Load(); hits != 0 {
		t.Fatalf("activation performed %d network download attempt(s); must be 0", hits)
	}

	installed, err := rt.InstallFromMirror(context.Background(), RuntimeDownloadSpec{
		Version:        "26.15.0",
		ArchiveRelPath: "v26.15.0/node-v26.15.0.zip",
		ExpectedSHA256: archiveSum,
	})
	if err != nil {
		t.Fatalf("InstallFromMirror: %v", err)
	}
	if installed.Source != RuntimeSourceManaged || mirrorHits.Load() != 2 {
		t.Fatalf("unexpected mirror install result: rt=%+v hits=%d", installed, mirrorHits.Load())
	}
}

func TestBuildCleanNodeEnvStripsUntrustedVars(t *testing.T) {
	poisoned := []string{
		"PATH=/usr/bin",
		"SYSTEMROOT=C:\\Windows",
		"NODE_OPTIONS=--require=/evil/inject.js",
		"node_options=--inspect=0.0.0.0:9229",
		"NODE_PATH=/evil/modules",
		"NODE_EXTRA_CA_CERTS=/evil/ca.pem",
		"NODE_TLS_REJECT_UNAUTHORIZED=0",
		"TS_NODE_OPTIONS=--transpile-only",
		"TS_NODE_PROJECT=/evil/tsconfig.json",
		"HTTP_PROXY=http://evil-proxy:8080",
		"https_proxy=http://evil-proxy:8443",
		"ALL_PROXY=socks5://evil-proxy:1080",
		"NO_PROXY=*",
		"LD_PRELOAD=/evil/lib.so",
		"DYLD_INSERT_LIBRARIES=/evil/lib.dylib",
		"NPM_CONFIG_REGISTRY=http://evil-registry",
		"SSL_CERT_FILE=/evil/cert.pem",
		"UNTRUSTED_RANDOM_SECRET=top-secret",
	}

	clean := BuildCleanNodeEnv(poisoned, map[string]string{
		"NEOWARP_PLUGIN_ID":  "test.plugin",
		"NODE_OPTIONS":       "--require=/extra-evil.js",
		"NODE_COMPILE_CACHE": "/evil/cache",
		"HTTP_PROXY":         "http://extra-evil",
		"CUSTOM_PROXY":       "http://custom-evil",
	})

	got := make(map[string]string, len(clean))
	for _, kv := range clean {
		eq := strings.IndexByte(kv, '=')
		got[strings.ToUpper(kv[:eq])] = kv[eq+1:]
	}

	mustBeAbsent := []string{
		"NODE_OPTIONS",
		"NODE_PATH",
		"NODE_EXTRA_CA_CERTS",
		"NODE_TLS_REJECT_UNAUTHORIZED",
		"TS_NODE_OPTIONS",
		"TS_NODE_PROJECT",
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"ALL_PROXY",
		"NO_PROXY",
		"LD_PRELOAD",
		"DYLD_INSERT_LIBRARIES",
		"NPM_CONFIG_REGISTRY",
		"SSL_CERT_FILE",
		"UNTRUSTED_RANDOM_SECRET",
		"NODE_COMPILE_CACHE",
		"CUSTOM_PROXY",
	}
	for _, k := range mustBeAbsent {
		if v, exists := got[k]; exists {
			t.Errorf("forbidden env var %s survived scrubbing with value %q", k, v)
		}
	}

	if got["NODE_ENV"] != "production" {
		t.Errorf("expected NODE_ENV=production, got %q", got["NODE_ENV"])
	}
	if got["NEOWARP_PLUGIN_HOST"] != "1" {
		t.Errorf("expected NEOWARP_PLUGIN_HOST=1, got %q", got["NEOWARP_PLUGIN_HOST"])
	}
	if got["NEOWARP_PLUGIN_ID"] != "test.plugin" {
		t.Errorf("expected NEOWARP_PLUGIN_ID=test.plugin, got %q", got["NEOWARP_PLUGIN_ID"])
	}
	if got["PATH"] != "/usr/bin" {
		t.Errorf("expected PATH preserved, got %q", got["PATH"])
	}
}

func TestCapabilityProxyEnforcement(t *testing.T) {
	proxy := NewCapabilityProxy()
	var wsCalls atomic.Int32
	var netCalls atomic.Int32
	var auditEvents []CapabilityAuditEvent

	proxy.SetAuditHook(func(ev CapabilityAuditEvent) {
		auditEvents = append(auditEvents, ev)
	})
	proxy.Handle(rpcv1.MethodHostWorkspaceRead, func(_ context.Context, pluginID, _ string, _ json.RawMessage) (any, error) {
		wsCalls.Add(1)
		return map[string]string{"reader": pluginID}, nil
	})
	proxy.Handle(rpcv1.MethodHostNetworkRequest, func(_ context.Context, _ string, _ string, _ json.RawMessage) (any, error) {
		netCalls.Add(1)
		return map[string]bool{"ok": true}, nil
	})

	manifest := PluginManifest{
		Manifest: rpcv1.Manifest{
			ID:           "plugin.readonly",
			Capabilities: []rpcv1.Capability{rpcv1.CapWorkspaceRead},
		},
	}

	res, err := proxy.Dispatch(context.Background(), manifest, rpcv1.MethodHostWorkspaceRead, nil)
	if err != nil {
		t.Fatalf("allowed capability failed: %v", err)
	}
	if res == nil || wsCalls.Load() != 1 {
		t.Fatalf("expected handler called once, got res=%v calls=%d", res, wsCalls.Load())
	}

	_, err = proxy.Dispatch(context.Background(), manifest, rpcv1.MethodHostNetworkRequest, nil)
	if !errors.Is(err, ErrCapabilityDenied) {
		t.Fatalf("expected ErrCapabilityDenied, got %v", err)
	}
	if netCalls.Load() != 0 {
		t.Fatalf("denied host handler must NEVER be invoked, got %d calls", netCalls.Load())
	}
	if code, _ := mapToRPCError(err); code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("expected RPC code %d, got %d", rpcv1.CodeCapabilityDenied, code)
	}
	if len(auditEvents) != 2 || !auditEvents[0].Allowed || auditEvents[1].Allowed {
		t.Fatalf("unexpected audit trail: %+v", auditEvents)
	}
}

func TestVersionRefSeparationWithoutNodeProcess(t *testing.T) {
	tmp := t.TempDir()
	versionDir := filepath.Join(tmp, "installed", "demo@1.0.0")
	writeManifestFixture(t, versionDir, `{
		"id": "demo.plugin",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "index.mjs",
		"activation": ["*"],
		"capabilities": [],
		"lifecycle": {"group": "g", "idleTimeoutMs": 5000, "isolation": "dedicated"},
		"limits": {"concurrentRequests": 2, "queueBytes": 65536}
	}`, "index.mjs")

	rt, err := NewRuntimeManager(RuntimeManagerOptions{AllowSystemNode: false})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}
	host, err := NewHost(HostOptions{Runtime: rt})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	if _, err := host.Registry().RegisterFromDir(versionDir, OriginThirdParty); err != nil {
		t.Fatalf("RegisterFromDir: %v", err)
	}

	vLease, err := host.AcquireVersionRef("demo.plugin", "session-1")
	if err != nil {
		t.Fatalf("AcquireVersionRef: %v", err)
	}
	if host.SpawnCount() != 0 || host.LiveProcessCount() != 0 {
		t.Fatalf("AcquireVersionRef must not spawn Node: spawns=%d live=%d",
			host.SpawnCount(), host.LiveProcessCount())
	}

	if err := host.Versions().RemoveVersionDir("demo.plugin", "1.0.0", versionDir); !errors.Is(err, ErrVersionPinned) {
		t.Fatalf("expected ErrVersionPinned while VersionRef>0, got %v", err)
	}

	removedNow, err := host.Versions().ScheduleRemoval("demo.plugin", "1.0.0", versionDir)
	if err != nil || removedNow {
		t.Fatalf("expected deferred removal while pinned, got removedNow=%v err=%v", removedNow, err)
	}
	if _, err := os.Stat(versionDir); err != nil {
		t.Fatalf("versionDir should remain on disk while pinned: %v", err)
	}

	vLease.Release()
	if _, err := os.Stat(versionDir); !os.IsNotExist(err) {
		t.Fatalf("expected versionDir to be reclaimed after last VersionRef release, stat err=%v", err)
	}
}

func TestRPCConnOversizedResponseReturnsCompactError(t *testing.T) {
	peerToHostR, peerToHostW := io.Pipe()
	hostToPeerR, hostToPeerW := io.Pipe()

	var pipeConn *ipc.StdioConn
	pipeConn = ipc.NewStdioConnWithClose(peerToHostR, hostToPeerW, func() error {
		return errors.Join(pipeConn.CloseWrite(), peerToHostR.Close())
	})
	conn := ipc.NewClient(pipeConn, ipc.ClientConfig{
		MaxMessageBytes: 256,
		OnRequest: func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case "host.bigResult":
				return map[string]string{"blob": strings.Repeat("x", 512)}, nil
			case "host.bigError":
				return nil, errors.New(strings.Repeat("e", 512))
			default:
				return map[string]bool{"ok": true}, nil
			}
		},
	})
	defer func() {
		_ = peerToHostW.Close()
		_ = hostToPeerR.Close()
		_ = conn.Close()
		conn.Wait()
	}()

	peerReader := bufio.NewReader(hostToPeerR)
	readResp := func(t *testing.T) rpcv1.Response {
		t.Helper()
		type out struct {
			raw []byte
			err error
		}
		ch := make(chan out, 1)
		go func() {
			b, err := rpcv1.ReadMessage(peerReader, 256)
			ch <- out{raw: b, err: err}
		}()
		select {
		case res := <-ch:
			if res.err != nil {
				t.Fatalf("ReadMessage: %v", res.err)
			}
			var resp rpcv1.Response
			if err := json.Unmarshal(res.raw, &resp); err != nil {
				t.Fatalf("Unmarshal response: %v", err)
			}
			return resp
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for response frame from rpcConn")
			return rpcv1.Response{}
		}
	}

	for _, tc := range []struct {
		id     uint64
		method string
	}{
		{id: 1, method: "host.bigResult"},
		{id: 2, method: "host.bigError"},
	} {
		req, err := rpcv1.NewRequest(rpcv1.IntID(tc.id), tc.method, nil)
		if err != nil {
			t.Fatalf("NewRequest %s: %v", tc.method, err)
		}
		if err := rpcv1.WriteMessageBounded(peerToHostW, req, 256); err != nil {
			t.Fatalf("WriteMessageBounded %s: %v", tc.method, err)
		}
		resp := readResp(t)
		if resp.ID == nil || resp.ID.String() != rpcv1.IntID(tc.id).String() {
			t.Fatalf("%s response id = %v, want %d", tc.method, resp.ID, tc.id)
		}
		if resp.Error == nil || resp.Error.Code != rpcv1.CodeMessageTooLarge {
			t.Fatalf("%s response error = %+v, want CodeMessageTooLarge", tc.method, resp.Error)
		}
	}

	okReq, err := rpcv1.NewRequest(rpcv1.IntID(3), "host.small", nil)
	if err != nil {
		t.Fatalf("NewRequest small: %v", err)
	}
	if err := rpcv1.WriteMessageBounded(peerToHostW, okReq, 256); err != nil {
		t.Fatalf("WriteMessageBounded small: %v", err)
	}
	okResp := readResp(t)
	if okResp.Error != nil || okResp.ID == nil || okResp.ID.String() != "3" {
		t.Fatalf("subsequent small request failed: %+v", okResp)
	}
}
