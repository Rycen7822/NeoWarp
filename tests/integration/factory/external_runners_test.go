package factory_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/factoryrunnerv1"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

const wsAcceptMagicGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type cachedRunnerBuild struct {
	rootDir      string
	binPath      string
	manifestPath string
}

var (
	sharedRunnersMu      sync.Mutex
	sharedRunners        = map[string]cachedRunnerBuild{}
	sharedFakeDockerOnce sync.Once
	sharedFakeDockerDir  string
	sharedFakeDockerBin  string
	sharedFakeDockerErr  error
)

func cleanupSharedRunnerBuilds() {
	sharedRunnersMu.Lock()
	defer sharedRunnersMu.Unlock()
	for name, b := range sharedRunners {
		if b.rootDir != "" {
			_ = os.RemoveAll(b.rootDir)
		}
		delete(sharedRunners, name)
	}
	if sharedFakeDockerDir != "" {
		_ = os.RemoveAll(sharedFakeDockerDir)
		sharedFakeDockerDir = ""
	}
}

func ensureSharedRunnerBuild(t *testing.T, repoRoot, runnerName string) cachedRunnerBuild {
	t.Helper()
	sharedRunnersMu.Lock()
	defer sharedRunnersMu.Unlock()
	if cached, ok := sharedRunners[runnerName]; ok {
		return cached
	}
	dir, err := os.MkdirTemp("", "neowarp-runner-"+runnerName+"-*")
	if err != nil {
		t.Fatalf("mkdirtemp runner %s: %v", runnerName, err)
	}
	binName := "neowarp-runner-" + runnerName
	if runtime.GOOS == "windows" {
		binName += ".exe"
		script := filepath.Join(repoRoot, "scripts", "ci", "build_runner_"+runnerName+".ps1")
		cmd := exec.Command(
			"powershell.exe",
			"-NoProfile",
			"-NonInteractive",
			"-ExecutionPolicy", "Bypass",
			"-File", script,
			"-DataDir", dir,
		)
		cmd.Dir = repoRoot
		procutil.HideWindow(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			_ = os.RemoveAll(dir)
			t.Fatalf("build_runner_%s.ps1 failed: %v\n%s", runnerName, err, string(out))
		}
		b := cachedRunnerBuild{
			rootDir:      dir,
			binPath:      filepath.Join(dir, "plugins", "factory-runners", binName),
			manifestPath: filepath.Join(dir, "plugins", "factory-runners.d", runnerName+".json"),
		}
		sharedRunners[runnerName] = b
		return b
	}

	binDir := filepath.Join(dir, "plugins", "factory-runners")
	manDir := filepath.Join(dir, "plugins", "factory-runners.d")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("mkdir factory-runners: %v", err)
	}
	if err := os.MkdirAll(manDir, 0o755); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("mkdir factory-runners.d: %v", err)
	}
	runnerSrcDir := filepath.Join(repoRoot, "plugins", "runners", runnerName)
	binPath := filepath.Join(binDir, binName)
	cmd := exec.Command("go", "build", "-trimpath", "-o", binPath, ".")
	cmd.Dir = runnerSrcDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local")
	out, err := cmd.CombinedOutput()
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("go build plugins/runners/%s failed: %v\n%s", runnerName, err, string(out))
	}
	tmplRaw, err := os.ReadFile(filepath.Join(runnerSrcDir, runnerName+".json"))
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("read %s.json template: %v", runnerName, err)
	}
	var mf factoryrunnerv1.Manifest
	if err := json.Unmarshal(tmplRaw, &mf); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("unmarshal %s.json template: %v", runnerName, err)
	}
	mf.Command = binPath
	rendered, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("marshal %s.json: %v", runnerName, err)
	}
	manifestPath := filepath.Join(manDir, runnerName+".json")
	if err := os.WriteFile(manifestPath, append(rendered, '\n'), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("write %s.json: %v", runnerName, err)
	}
	b := cachedRunnerBuild{rootDir: dir, binPath: binPath, manifestPath: manifestPath}
	sharedRunners[runnerName] = b
	return b
}

func buildExternalRunnerIntoDataDir(t *testing.T, repoRoot, runnerName, dataDir string) (string, string) {
	t.Helper()
	cached := ensureSharedRunnerBuild(t, repoRoot, runnerName)
	binDir := filepath.Join(dataDir, "plugins", "factory-runners")
	manDir := filepath.Join(dataDir, "plugins", "factory-runners.d")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir factory-runners: %v", err)
	}
	if err := os.MkdirAll(manDir, 0o755); err != nil {
		t.Fatalf("mkdir factory-runners.d: %v", err)
	}
	binPath := filepath.Join(binDir, filepath.Base(cached.binPath))
	copyTestBinary(t, cached.binPath, binPath)

	rawManifest, err := os.ReadFile(cached.manifestPath)
	if err != nil {
		t.Fatalf("read cached %s.json: %v", runnerName, err)
	}
	rendered := rewriteCachedManifestCommand(t, rawManifest, binPath)
	manifestPath := filepath.Join(manDir, runnerName+".json")
	if err := os.WriteFile(manifestPath, rendered, 0o600); err != nil {
		t.Fatalf("write %s.json: %v", runnerName, err)
	}
	return binPath, manifestPath
}

func patchRunnerManifestEnv(t *testing.T, manifestPath string, extraEnv map[string]string) {
	t.Helper()
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest %s: %v", manifestPath, err)
	}
	var mf factoryrunnerv1.Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal manifest %s: %v", manifestPath, err)
	}
	if mf.Env == nil {
		mf.Env = make(map[string]string, len(extraEnv))
	}
	for k, v := range extraEnv {
		mf.Env[k] = v
	}
	out, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest %s: %v", manifestPath, err)
	}
	if err := os.WriteFile(manifestPath, append(out, '\n'), 0o600); err != nil {
		t.Fatalf("write manifest %s: %v", manifestPath, err)
	}
}

type runnerProcClient struct {
	cmd    *exec.Cmd
	peer   *jsonlrpc.Peer
	stderr *bytes.Buffer
	mu     sync.Mutex
	events []factoryrunnerv1.StreamEventNotification
}

func startRunnerSubprocess(t *testing.T, binPath string, extraEnv map[string]string) *runnerProcClient {
	t.Helper()
	cmd := exec.Command(binPath)
	procutil.HideWindow(cmd)
	env := os.Environ()
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		t.Fatalf("start %s: %v", binPath, err)
	}

	cli := &runnerProcClient{cmd: cmd, stderr: &stderr}
	cli.peer = jsonlrpc.NewPeer(stdout, stdin, jsonlrpc.StreamCloser(stdout, stdin), jsonlrpc.Config{
		OnNotification: func(method string, params json.RawMessage) {
			if method != factoryrunnerv1.NotificationRunnerStreamEvent {
				return
			}
			var ev factoryrunnerv1.StreamEventNotification
			if json.Unmarshal(params, &ev) == nil {
				cli.mu.Lock()
				cli.events = append(cli.events, ev)
				cli.mu.Unlock()
			}
		},
	})
	t.Cleanup(func() {
		_ = cli.peer.Close()
		if cli.cmd.Process != nil {
			_ = cli.cmd.Process.Kill()
		}
		_ = cli.cmd.Wait()
	})
	return cli
}

func (c *runnerProcClient) snapshotEvents() []factoryrunnerv1.StreamEventNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

func (c *runnerProcClient) shutdownAndWait(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var shutRes factoryrunnerv1.ShutdownResult
	if err := c.peer.Call(ctx, factoryrunnerv1.MethodRunnerShutdown, factoryrunnerv1.ShutdownParams{
		Reason:    "test_complete",
		TimeoutMs: 2000,
	}, &shutRes); err != nil {
		t.Fatalf("runner.shutdown failed: %v (stderr: %s)", err, c.stderr.String())
	}
	if !shutRes.OK {
		t.Fatalf("runner.shutdown returned ok=false")
	}
	_ = c.peer.Close()
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- c.cmd.Wait()
	}()
	select {
	case err := <-waitCh:
		if err != nil {
			t.Fatalf("runner exited non-zero after shutdown: %v (stderr: %s)", err, c.stderr.String())
		}
	case <-time.After(5 * time.Second):
		_ = c.cmd.Process.Kill()
		t.Fatalf("runner did not exit after shutdown (stderr: %s)", c.stderr.String())
	}
}

func buildFakeDockerCLI(t *testing.T) (string, string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "docker-calls.jsonl")
	sharedFakeDockerOnce.Do(func() {
		dir, err := os.MkdirTemp("", "neowarp-fake-docker-*")
		if err != nil {
			sharedFakeDockerErr = fmt.Errorf("mkdirtemp fake docker: %w", err)
			return
		}
		sharedFakeDockerDir = dir
		srcPath := filepath.Join(dir, "main.go")
		src := `package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type logEntry struct {
	Args  []string ` + "`json:\"args\"`" + `
	Stdin string   ` + "`json:\"stdin,omitempty\"`" + `
}

func main() {
	args := os.Args[1:]
	var stdinText string
	if len(args) > 0 && args[0] == "exec" && len(args) > 1 && args[1] == "-i" {
		b, _ := io.ReadAll(os.Stdin)
		stdinText = string(b)
	}
	if logFile := os.Getenv("FAKE_DOCKER_LOG"); logFile != "" {
		if raw, err := json.Marshal(logEntry{Args: args, Stdin: stdinText}); err == nil {
			if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				_, _ = f.Write(append(raw, '\n'))
				_ = f.Close()
			}
		}
	}
	if len(args) == 0 {
		os.Exit(1)
	}
	switch args[0] {
	case "version":
		ver := os.Getenv("FAKE_DOCKER_VERSION")
		if ver == "" {
			ver = "27.3.1"
		}
		if ver == "UNREACHABLE" {
			fmt.Fprintln(os.Stderr, "Cannot connect to the Docker daemon")
			os.Exit(1)
		}
		fmt.Println(ver)
	case "run":
		fmt.Println("cid-fake-docker-001")
	case "exec":
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "rev-parse --verify"):
			fmt.Println("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		case strings.Contains(joined, "diff --binary"):
			fmt.Print("diff --git a/app.go b/app.go\n+package main\n" + strings.Repeat("p", 200))
		case strings.Contains(joined, "spam-stderr"):
			_, _ = os.Stdout.WriteString("shell-ok")
			_, _ = os.Stderr.Write(bytes.Repeat([]byte("S"), 16*1024))
			_, _ = os.Stderr.WriteString("DOCKER_STDERR_TAIL_END")
			os.Exit(3)
		case strings.Contains(joined, "/proc/[0-9]*"):
			os.Exit(0)
		default:
			_, _ = os.Stdout.WriteString("docker-stage-ok:" + strings.TrimSpace(stdinText))
		}
	case "rm":
		os.Exit(0)
	default:
		os.Exit(0)
	}
}
`
		if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
			sharedFakeDockerErr = fmt.Errorf("write fake docker src: %w", err)
			return
		}
		binName := "docker"
		if runtime.GOOS == "windows" {
			binName = "docker.exe"
		}
		binPath := filepath.Join(dir, binName)
		cmd := exec.Command("go", "build", "-o", binPath, srcPath)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local")
		procutil.HideWindow(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			sharedFakeDockerErr = fmt.Errorf("build fake docker binary: %w\n%s", err, string(out))
			return
		}
		sharedFakeDockerBin = binPath
	})
	if sharedFakeDockerErr != nil {
		t.Fatal(sharedFakeDockerErr)
	}
	return sharedFakeDockerBin, logPath
}

type fakeDockerLogEntry struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin,omitempty"`
}

func readFakeDockerLog(t *testing.T, logPath string) []fakeDockerLogEntry {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read fake docker log: %v", err)
	}
	var out []fakeDockerLogEntry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e fakeDockerLogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("parse fake docker log line %q: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

type fakeOpenHandsServer struct {
	srv *httptest.Server

	mu                 sync.Mutex
	serverVersion      string
	expectedAPIKey     string
	wsQueries          []string
	wsAuthFrames       []map[string]string
	pausedIDs          []string
	resumedIDs         []string
	resumedSnapshots   []string
	deletedIDs         []string
	bashCommands       []string
	bashEnvs           []map[string]string
	createdConvCount   int
	requestCount       atomic.Int64
	sendStaleTransient bool
}

func newFakeOpenHandsServer(t *testing.T, version, apiKey string) *fakeOpenHandsServer {
	t.Helper()
	f := &fakeOpenHandsServer{
		serverVersion:      version,
		expectedAPIKey:     apiKey,
		sendStaleTransient: true,
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handleHTTP))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOpenHandsServer) setVersion(v string) {
	f.mu.Lock()
	f.serverVersion = v
	f.mu.Unlock()
}

func (f *fakeOpenHandsServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	f.requestCount.Add(1)
	if strings.HasPrefix(r.URL.Path, "/sockets/session/") {
		f.handleWS(w, r)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/server_info":
		f.mu.Lock()
		ver := f.serverVersion
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":          ver,
			"protocol_version": 1,
		})
	case r.Method == http.MethodPost && r.URL.Path == "/api/conversations":
		f.mu.Lock()
		f.createdConvCount++
		id := fmt.Sprintf("conv-%d", f.createdConvCount)
		sbx := fmt.Sprintf("sbx-%d", f.createdConvCount)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":         id,
			"sandbox_id": sbx,
		})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/conversations/") &&
		strings.HasSuffix(r.URL.Path, "/events"):
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/sandboxes/") &&
		strings.HasSuffix(r.URL.Path, "/pause"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sandboxes/"), "/pause")
		f.mu.Lock()
		f.pausedIDs = append(f.pausedIDs, id)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"paused":      true,
			"snapshot_id": "snap-" + id + "-001",
		})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/sandboxes/") &&
		strings.HasSuffix(r.URL.Path, "/resume"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sandboxes/"), "/resume")
		var body struct {
			SnapshotID string `json:"snapshot_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.resumedIDs = append(f.resumedIDs, id)
		f.resumedSnapshots = append(f.resumedSnapshots, body.SnapshotID)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"resumed": true})
	case r.Method == http.MethodPost && r.URL.Path == "/api/bash/execute_bash_command":
		var body struct {
			Command string            `json:"command"`
			Env     map[string]string `json:"env"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.bashCommands = append(f.bashCommands, body.Command)
		f.bashEnvs = append(f.bashEnvs, body.Env)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body.Command, "rev-parse"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"exit_code": 0,
				"stdout":    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n",
			})
		case strings.Contains(body.Command, "diff --binary"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"exit_code": 0,
				"stdout":    "diff --git a/x.go b/x.go\n+ok\n" + strings.Repeat("Z", 180),
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"exit_code": 2,
				"stdout":    "oh-shell-out",
				"stderr":    strings.Repeat("E", 14*1024) + "OH_STDERR_TAIL_SENTINEL",
			})
		}
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/conversations/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/conversations/")
		f.mu.Lock()
		f.deletedIDs = append(f.deletedIDs, id)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func (f *fakeOpenHandsServer) handleWS(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.wsQueries = append(f.wsQueries, r.URL.RawQuery)
	expectedKey := f.expectedAPIKey
	staleTransient := f.sendStaleTransient
	f.mu.Unlock()

	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		http.Error(w, "missing websocket key", http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()

	sum := sha1.Sum([]byte(wsKey + wsAcceptMagicGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	_, _ = fmt.Fprintf(
		rw,
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		accept,
	)
	_ = rw.Flush()

	authPayload, err := readServerWSFrame(rw.Reader)
	if err != nil {
		return
	}
	var authMsg map[string]string
	if err := json.Unmarshal(authPayload, &authMsg); err != nil {
		return
	}
	f.mu.Lock()
	f.wsAuthFrames = append(f.wsAuthFrames, authMsg)
	f.mu.Unlock()

	if authMsg["type"] != "auth" || (expectedKey != "" && authMsg["session_api_key"] != expectedKey) {
		_ = writeServerWSClose(conn, 4001, "unauthorized")
		return
	}

	afterSeq := r.URL.Query().Get("after_seq")
	if afterSeq != "" && afterSeq != "0" {
		_ = writeServerWSJSON(conn, map[string]any{"type": "sync", "from_seq": 6, "through_seq": 8})
		_ = writeServerWSJSON(conn, map[string]any{
			"type": "durable", "seq": 6,
			"event": map[string]any{"kind": "ConversationStateUpdateEvent", "key": "execution_status", "value": "running"},
		})
		if staleTransient {
			_ = writeServerWSJSON(conn, map[string]any{
				"type": "transient",
				"event": map[string]any{
					"kind":  "ConversationStateUpdateEvent",
					"key":   "full_state",
					"value": map[string]any{"execution_status": "error"},
				},
			})
		}
		_ = writeServerWSJSON(conn, map[string]any{
			"type": "durable", "seq": 7,
			"event": map[string]any{
				"kind": "MessageEvent",
				"llm_message": map[string]any{
					"role":    "assistant",
					"content": []map[string]string{{"type": "text", "text": "partial-replay"}},
				},
			},
		})
		_ = writeServerWSJSON(conn, map[string]any{
			"type": "durable", "seq": 8,
			"event": map[string]any{"kind": "ConversationStateUpdateEvent", "key": "execution_status", "value": "running"},
		})
		if staleTransient {
			_ = writeServerWSJSON(conn, map[string]any{
				"type": "transient",
				"event": map[string]any{
					"kind":  "ConversationStateUpdateEvent",
					"key":   "full_state",
					"value": map[string]any{"execution_status": "error"},
				},
			})
		}
		_ = writeServerWSJSON(conn, map[string]any{"type": "delta", "item_id": "it-1", "order": 1, "kind": "text", "content": "live-chunk"})
		_ = writeServerWSJSON(conn, map[string]any{
			"type": "durable", "seq": 9,
			"event": map[string]any{
				"kind": "MessageEvent",
				"llm_message": map[string]any{
					"role":    "assistant",
					"content": []map[string]string{{"type": "text", "text": "final-replayed-output"}},
				},
			},
		})
		_ = writeServerWSJSON(conn, map[string]any{
			"type": "durable", "seq": 10,
			"event": map[string]any{
				"kind": "ConversationStateUpdateEvent",
				"key":  "full_state",
				"value": map[string]any{
					"execution_status": "finished",
					"stats": map[string]any{
						"usage_to_metrics": map[string]any{
							"default": map[string]any{
								"accumulated_token_usage": map[string]any{
									"prompt_tokens":     120,
									"completion_tokens": 45,
									"cache_read_tokens": 20,
								},
							},
						},
					},
				},
			},
		})
		_ = writeServerWSClose(conn, 1000, "done")
		return
	}

	_ = writeServerWSJSON(conn, map[string]any{"type": "sync", "from_seq": 1, "through_seq": 1})
	_ = writeServerWSJSON(conn, map[string]any{
		"type": "durable", "seq": 1,
		"event": map[string]any{"kind": "ConversationStateUpdateEvent", "key": "execution_status", "value": "running"},
	})
	if staleTransient {
		_ = writeServerWSJSON(conn, map[string]any{
			"type": "transient",
			"event": map[string]any{
				"kind":  "ConversationStateUpdateEvent",
				"key":   "full_state",
				"value": map[string]any{"execution_status": "error"},
			},
		})
	}
	_ = writeServerWSJSON(conn, map[string]any{"type": "delta", "item_id": "it-2", "order": 1, "kind": "text", "content": "oh-e2e-stream"})
	_ = writeServerWSJSON(conn, map[string]any{
		"type": "durable", "seq": 2,
		"event": map[string]any{
			"kind": "MessageEvent",
			"llm_message": map[string]any{
				"role":    "assistant",
				"content": []map[string]string{{"type": "text", "text": `{"summary":"openhands-stage-ok"}`}},
			},
		},
	})
	_ = writeServerWSJSON(conn, map[string]any{
		"type": "durable", "seq": 3,
		"event": map[string]any{"kind": "ConversationStateUpdateEvent", "key": "execution_status", "value": "finished"},
	})
	_ = writeServerWSClose(conn, 1000, "done")
}

func readServerWSFrame(r *bufio.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, int(length))
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i&3]
		}
	}
	return payload, nil
}

func writeServerWSFrame(w net.Conn, opcode byte, payload []byte) error {
	header := make([]byte, 0, 10)
	header = append(header, 0x80|(opcode&0x0F))
	n := len(payload)
	switch {
	case n <= 125:
		header = append(header, byte(n))
	case n <= 65535:
		header = append(header, 126, byte(n>>8), byte(n))
	default:
		header = append(header, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, ext[:]...)
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	if n > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

func writeServerWSJSON(w net.Conn, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeServerWSFrame(w, 0x1, raw)
}

func writeServerWSClose(w net.Conn, code uint16, reason string) error {
	payload := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(payload[:2], code)
	copy(payload[2:], reason)
	return writeServerWSFrame(w, 0x8, payload)
}

func TestExternalRunnerBuildScriptsAndManifestContracts(t *testing.T) {
	t.Parallel()
	repoRoot := findRepoRoot(t)
	dataDir := t.TempDir()

	dockerBin, dockerManPath := buildExternalRunnerIntoDataDir(t, repoRoot, "docker", dataDir)
	ohBin, ohManPath := buildExternalRunnerIntoDataDir(t, repoRoot, "openhands", dataDir)

	for _, p := range []string{dockerBin, ohBin} {
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			t.Fatalf("expected built runner binary at %s: err=%v", p, err)
		}
	}

	checkManifest := func(path, wantID string, wantTier int, wantPause bool) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
			t.Fatalf("%s must be UTF-8 without BOM", path)
		}
		var mf factoryrunnerv1.Manifest
		if err := json.Unmarshal(raw, &mf); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}
		if mf.ProtocolVersion != factoryrunnerv1.ProtocolVersion || mf.ID != wantID || mf.SandboxTier != wantTier {
			t.Fatalf("unexpected manifest %s: %+v", path, mf)
		}
		if !factoryrunnerv1.ValidSandboxTier(mf.SandboxTier) {
			t.Fatalf("manifest %s sandbox_tier=%d out of 3..5", path, mf.SandboxTier)
		}
		if mf.Capabilities.PauseResume != wantPause || !mf.Capabilities.NetworkPolicy || !mf.Capabilities.SecretLookup {
			t.Fatalf("manifest %s unexpected capabilities: %+v", path, mf.Capabilities)
		}
		for _, field := range mf.ConfigSchema {
			if !field.Type.Valid() {
				t.Fatalf("manifest %s invalid config_schema type %q for key %q", path, field.Type, field.Key)
			}
		}
	}

	checkManifest(dockerManPath, "docker", 3, false)
	checkManifest(ohManPath, "openhands", 4, true)
}

func TestExternalRunnerOpenHandsRealBinaryProtocolAndInvariants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoRoot := findRepoRoot(t)
	dataDir := t.TempDir()
	ohBin, _ := buildExternalRunnerIntoDataDir(t, repoRoot, "openhands", dataDir)

	fakeOH := newFakeOpenHandsServer(t, "1.50.0", "oh-secret-tok-99")
	cli := startRunnerSubprocess(t, ohBin, nil)

	var incompatRes factoryrunnerv1.InitializeResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerInitialize, factoryrunnerv1.InitializeParams{
		ProtocolVersion: factoryrunnerv1.ProtocolVersion,
		Client:          "external-runners-test",
		Settings: map[string]any{
			"server_url":         fakeOH.srv.URL,
			"api_key":            "oh-secret-tok-99",
			"deployment_mode":    "cloud",
			"min_server_version": "1.71.1",
		},
	}, &incompatRes); err != nil {
		t.Fatalf("initialize incompat RPC failed: %v", err)
	}
	if incompatRes.Compatible || incompatRes.UpstreamVersion != "1.50.0" {
		t.Fatalf("expected fail-closed compatible=false for 1.50.0, got %+v", incompatRes)
	}

	fakeOH.setVersion("dev-build")
	var unparseRes factoryrunnerv1.InitializeResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerInitialize, factoryrunnerv1.InitializeParams{
		ProtocolVersion: factoryrunnerv1.ProtocolVersion,
		Client:          "external-runners-test",
		Settings: map[string]any{
			"server_url": fakeOH.srv.URL,
			"api_key":    "oh-secret-tok-99",
		},
	}, &unparseRes); err != nil {
		t.Fatalf("initialize dev-build RPC failed: %v", err)
	}
	if unparseRes.Compatible {
		t.Fatalf("expected fail-closed compatible=false for unparseable version, got %+v", unparseRes)
	}

	fakeOH.setVersion("1.73.1")
	var initRes factoryrunnerv1.InitializeResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerInitialize, factoryrunnerv1.InitializeParams{
		ProtocolVersion: factoryrunnerv1.ProtocolVersion,
		Client:          "external-runners-test",
		Settings: map[string]any{
			"server_url":      fakeOH.srv.URL,
			"api_key":         "oh-secret-tok-99",
			"deployment_mode": "cloud",
		},
	}, &initRes); err != nil {
		t.Fatalf("initialize compatible RPC failed: %v", err)
	}
	if !initRes.Compatible || initRes.UpstreamVersion != "1.73.1" || initRes.SandboxTier != 4 || !initRes.Capabilities.PauseResume {
		t.Fatalf("unexpected compatible initialize result: %+v", initRes)
	}

	var prepRes factoryrunnerv1.PrepareEnvResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerPrepareEnv, factoryrunnerv1.PrepareEnvParams{
		EnvID:        "oh-env-1",
		WorkspaceDir: "/workspace",
	}, &prepRes); err != nil {
		t.Fatalf("prepare_env failed: %v", err)
	}
	if prepRes.EnvID != "oh-env-1" || prepRes.SandboxTier != 4 {
		t.Fatalf("unexpected prepare_env result: %+v", prepRes)
	}

	var stageRes factoryrunnerv1.ExecStageResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerExecStage, factoryrunnerv1.ExecStageParams{
		EnvID:      "oh-env-1",
		StageRunID: "sr-replay-1",
		Prompt:     "resume stage",
		AfterSeq:   5,
	}, &stageRes); err != nil {
		t.Fatalf("exec_stage with after_seq=5 failed: %v", err)
	}
	if stageRes.ExitCode != 0 || stageRes.Output != "final-replayed-output" || stageRes.LastSeq != 10 {
		t.Fatalf("unexpected ExecStageResult (stale transient may not have been ignored): %+v", stageRes)
	}
	if stageRes.InputTokens != 120 || stageRes.OutputTokens != 45 || stageRes.CachedInputTokens != 20 {
		t.Fatalf("unexpected token accounting: %+v", stageRes)
	}

	fakeOH.mu.Lock()
	wsQueries := slices.Clone(fakeOH.wsQueries)
	wsAuth := slices.Clone(fakeOH.wsAuthFrames)
	fakeOH.mu.Unlock()
	if len(wsQueries) != 1 || wsQueries[0] != "after_seq=5" {
		t.Fatalf("WS URL query must be strictly after_seq=5 with zero auth tokens, got %v", wsQueries)
	}
	if strings.Contains(wsQueries[0], "oh-secret-tok-99") || strings.Contains(strings.ToLower(wsQueries[0]), "token") ||
		strings.Contains(strings.ToLower(wsQueries[0]), "key") {
		t.Fatalf("auth token leaked into WS URL query: %q", wsQueries[0])
	}
	if len(wsAuth) != 1 || wsAuth[0]["type"] != "auth" || wsAuth[0]["session_api_key"] != "oh-secret-tok-99" {
		t.Fatalf("expected first-frame WS auth with session_api_key, got %+v", wsAuth)
	}
	for _, ev := range cli.snapshotEvents() {
		if ev.Kind == "transient" {
			t.Fatalf("stale transient snapshot must be suppressed during/after after_seq replay: %+v", ev)
		}
	}

	var pauseRes factoryrunnerv1.PauseResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerPause, factoryrunnerv1.PauseParams{
		EnvID:  "oh-env-1",
		Reason: "waiting_human",
	}, &pauseRes); err != nil {
		t.Fatalf("pause failed: %v", err)
	}
	if !pauseRes.Paused || pauseRes.SnapshotID == "" {
		t.Fatalf("unexpected pause result: %+v", pauseRes)
	}

	beforeIdle := fakeOH.requestCount.Load()
	time.Sleep(250 * time.Millisecond)
	afterIdle := fakeOH.requestCount.Load()
	if afterIdle != beforeIdle {
		t.Fatalf("zero-idle-polling violated while paused: requests grew %d -> %d", beforeIdle, afterIdle)
	}

	var badResume factoryrunnerv1.ResumeResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerResume, factoryrunnerv1.ResumeParams{
		EnvID:      "oh-env-1",
		SnapshotID: "snap-wrong-id",
	}, &badResume); err == nil {
		t.Fatalf("expected resume with mismatched snapshot_id to fail closed, got %+v", badResume)
	}

	var resumeRes factoryrunnerv1.ResumeResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerResume, factoryrunnerv1.ResumeParams{
		EnvID:      "oh-env-1",
		SnapshotID: pauseRes.SnapshotID,
	}, &resumeRes); err != nil || !resumeRes.Resumed {
		t.Fatalf("resume with matching snapshot_id failed: res=%+v err=%v", resumeRes, err)
	}

	var shellRes factoryrunnerv1.ExecShellResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerExecShell, factoryrunnerv1.ExecShellParams{
		EnvID:          "oh-env-1",
		Command:        "go test ./...",
		MaxStderrBytes: 8192,
	}, &shellRes); err != nil {
		t.Fatalf("exec_shell failed: %v", err)
	}
	if shellRes.ExitCode != 2 || !shellRes.StderrTruncated || len(shellRes.StderrTail) != 8192 ||
		!strings.HasSuffix(shellRes.StderrTail, "OH_STDERR_TAIL_SENTINEL") {
		t.Fatalf("unexpected 8 KiB stderr tail result: exit=%d trunc=%v len=%d", shellRes.ExitCode, shellRes.StderrTruncated, len(shellRes.StderrTail))
	}

	var patchRes factoryrunnerv1.ExportPatchResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerExportPatch, factoryrunnerv1.ExportPatchParams{
		EnvID:    "oh-env-1",
		BaseRef:  "HEAD",
		MaxBytes: 48,
	}, &patchRes); err != nil {
		t.Fatalf("export_patch failed: %v", err)
	}
	wantHash := sha256.Sum256([]byte(patchRes.Patch))
	if !patchRes.Truncated || len(patchRes.Patch) != 48 || patchRes.SHA256 != hex.EncodeToString(wantHash[:]) {
		t.Fatalf("unexpected export_patch result: %+v", patchRes)
	}
	fakeOH.mu.Lock()
	lastEnv := fakeOH.bashEnvs[len(fakeOH.bashEnvs)-1]
	lastCmd := fakeOH.bashCommands[len(fakeOH.bashCommands)-1]
	fakeOH.mu.Unlock()
	if lastEnv["GIT_NO_LAZY_FETCH"] != "1" || lastEnv["GIT_ALLOW_PROTOCOL"] != "" || !strings.Contains(lastCmd, "core.hooksPath=/dev/null") {
		t.Fatalf("export_patch missing offline git hardening: env=%+v cmd=%q", lastEnv, lastCmd)
	}

	var destRes factoryrunnerv1.DestroyResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerDestroy, factoryrunnerv1.DestroyParams{
		EnvID: "oh-env-1",
		Force: true,
	}, &destRes); err != nil || !destRes.Destroyed {
		t.Fatalf("destroy failed: res=%+v err=%v", destRes, err)
	}
	fakeOH.mu.Lock()
	deleted := slices.Clone(fakeOH.deletedIDs)
	resumedSnaps := slices.Clone(fakeOH.resumedSnapshots)
	fakeOH.mu.Unlock()
	if len(deleted) != 1 || deleted[0] != "conv-1" {
		t.Fatalf("expected DELETE /api/conversations/conv-1 on destroy, got %v", deleted)
	}
	if len(resumedSnaps) != 1 || resumedSnaps[0] != pauseRes.SnapshotID {
		t.Fatalf("expected snapshot_id round-trip %q on resume, got %v", pauseRes.SnapshotID, resumedSnaps)
	}

	cli.shutdownAndWait(t)
}

func TestExternalRunnerDockerRealBinaryProtocolAndInvariants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoRoot := findRepoRoot(t)
	dataDir := t.TempDir()
	workDir := t.TempDir()

	dockerRunnerBin, _ := buildExternalRunnerIntoDataDir(t, repoRoot, "docker", dataDir)
	fakeDockerBin, dockerLogPath := buildFakeDockerCLI(t)

	cliOld := startRunnerSubprocess(t, dockerRunnerBin, map[string]string{
		"FAKE_DOCKER_VERSION": "19.03.15",
		"FAKE_DOCKER_LOG":     dockerLogPath,
	})
	var oldInit factoryrunnerv1.InitializeResult
	if err := cliOld.peer.Call(ctx, factoryrunnerv1.MethodRunnerInitialize, factoryrunnerv1.InitializeParams{
		ProtocolVersion: factoryrunnerv1.ProtocolVersion,
		Client:          "external-runners-test",
		Settings:        map[string]any{"docker_binary": fakeDockerBin},
	}, &oldInit); err != nil {
		t.Fatalf("docker old version init RPC failed: %v", err)
	}
	if oldInit.Compatible || oldInit.UpstreamVersion != "19.03.15" {
		t.Fatalf("expected fail-closed compatible=false for Docker 19.03.15, got %+v", oldInit)
	}
	cliOld.shutdownAndWait(t)

	cli := startRunnerSubprocess(t, dockerRunnerBin, map[string]string{
		"FAKE_DOCKER_VERSION": "27.3.1",
		"FAKE_DOCKER_LOG":     dockerLogPath,
	})
	var initRes factoryrunnerv1.InitializeResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerInitialize, factoryrunnerv1.InitializeParams{
		ProtocolVersion: factoryrunnerv1.ProtocolVersion,
		Client:          "external-runners-test",
		Settings:        map[string]any{"docker_binary": fakeDockerBin},
	}, &initRes); err != nil {
		t.Fatalf("docker init RPC failed: %v", err)
	}
	if !initRes.Compatible || initRes.UpstreamVersion != "27.3.1" || initRes.SandboxTier != 3 {
		t.Fatalf("unexpected docker init result: %+v", initRes)
	}

	proxyToken := strings.Repeat("cd", 32)
	var prepRes factoryrunnerv1.PrepareEnvResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerPrepareEnv, factoryrunnerv1.PrepareEnvParams{
		EnvID:        "dk-env-1",
		WorkspaceDir: workDir,
		Env: map[string]string{
			"GH_TOKEN":                "ghp_must_be_scrubbed",
			"FACTORY_MCP_PROXY_URL":   "http://127.0.0.1:41234/mcp",
			"FACTORY_MCP_PROXY_TOKEN": proxyToken,
			"SAFE_FLAG":               "ok",
		},
	}, &prepRes); err != nil {
		t.Fatalf("docker prepare_env failed: %v", err)
	}
	if prepRes.EnvID != "dk-env-1" || prepRes.SandboxTier != 3 {
		t.Fatalf("unexpected docker prepare_env result: %+v", prepRes)
	}

	var stageRes factoryrunnerv1.ExecStageResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerExecStage, factoryrunnerv1.ExecStageParams{
		EnvID:      "dk-env-1",
		StageRunID: "dk-sr-1",
		Prompt:     "hello-docker",
	}, &stageRes); err != nil {
		t.Fatalf("docker exec_stage failed: %v", err)
	}
	if stageRes.ExitCode != 0 || stageRes.Output != "docker-stage-ok:hello-docker" || stageRes.LastSeq < 1 {
		t.Fatalf("unexpected docker exec_stage result: %+v", stageRes)
	}
	if len(cli.snapshotEvents()) == 0 {
		t.Fatal("expected runner.stream_event notifications from docker exec_stage")
	}

	var shellRes factoryrunnerv1.ExecShellResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerExecShell, factoryrunnerv1.ExecShellParams{
		EnvID:          "dk-env-1",
		Command:        "spam-stderr",
		MaxStderrBytes: 8192,
	}, &shellRes); err != nil {
		t.Fatalf("docker exec_shell failed: %v", err)
	}
	if shellRes.ExitCode != 3 || !shellRes.StderrTruncated || len(shellRes.StderrTail) != 8192 ||
		!strings.HasSuffix(shellRes.StderrTail, "DOCKER_STDERR_TAIL_END") {
		t.Fatalf("unexpected docker stderr ring tail: exit=%d trunc=%v len=%d", shellRes.ExitCode, shellRes.StderrTruncated, len(shellRes.StderrTail))
	}

	var patchRes factoryrunnerv1.ExportPatchResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerExportPatch, factoryrunnerv1.ExportPatchParams{
		EnvID:    "dk-env-1",
		BaseRef:  "HEAD",
		MaxBytes: 40,
	}, &patchRes); err != nil {
		t.Fatalf("docker export_patch failed: %v", err)
	}
	wantPatchHash := sha256.Sum256([]byte(patchRes.Patch))
	if !patchRes.Truncated || len(patchRes.Patch) != 40 || patchRes.SHA256 != hex.EncodeToString(wantPatchHash[:]) {
		t.Fatalf("unexpected docker export_patch result: %+v", patchRes)
	}

	var pauseRes factoryrunnerv1.PauseResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerPause, factoryrunnerv1.PauseParams{EnvID: "dk-env-1"}, &pauseRes); err == nil {
		t.Fatalf("expected docker pause to fail as unsupported, got %+v", pauseRes)
	}

	beforeIdle := len(readFakeDockerLog(t, dockerLogPath))
	time.Sleep(250 * time.Millisecond)
	afterIdle := len(readFakeDockerLog(t, dockerLogPath))
	if afterIdle != beforeIdle {
		t.Fatalf("docker runner zero-idle-polling violated: calls grew %d -> %d", beforeIdle, afterIdle)
	}

	var destRes factoryrunnerv1.DestroyResult
	if err := cli.peer.Call(ctx, factoryrunnerv1.MethodRunnerDestroy, factoryrunnerv1.DestroyParams{
		EnvID: "dk-env-1",
		Force: true,
	}, &destRes); err != nil || !destRes.Destroyed {
		t.Fatalf("docker destroy failed: res=%+v err=%v", destRes, err)
	}

	cli.shutdownAndWait(t)

	entries := readFakeDockerLog(t, dockerLogPath)
	foundRun := false
	foundRemove := false
	for _, e := range entries {
		joined := strings.Join(e.Args, " ")
		if len(e.Args) > 0 && e.Args[0] == "run" {
			foundRun = true
			for _, want := range []string{
				"--network=none",
				"--cap-drop=ALL",
				"--security-opt=no-new-privileges:true",
				"GH_CONFIG_DIR=/nonexistent",
				"FACTORY_MCP_PROXY_TOKEN=" + proxyToken,
			} {
				if !strings.Contains(joined, want) {
					t.Fatalf("docker run missing %q in %s", want, joined)
				}
			}
			if strings.Contains(joined, "ghp_must_be_scrubbed") {
				t.Fatalf("GH_TOKEN leaked into docker run args: %s", joined)
			}
		}
		if len(e.Args) >= 3 && e.Args[0] == "rm" && e.Args[1] == "-f" && e.Args[2] == "cid-fake-docker-001" {
			foundRemove = true
		}
	}
	if !foundRun || !foundRemove {
		t.Fatalf("expected docker run and docker rm -f calls, foundRun=%v foundRemove=%v", foundRun, foundRemove)
	}
}

func TestFactoryPluginDiscoversAndRunsExternalRunnersViaExternalRunner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoRoot := findRepoRoot(t)
	factoryBin := ensureSharedPluginBinary(t)

	t.Run("OpenHandsIncompatibleVersionFailsClosed", func(t *testing.T) {
		dataDir := t.TempDir()
		_, ohManPath := buildExternalRunnerIntoDataDir(t, repoRoot, "openhands", dataDir)
		fakeOH := newFakeOpenHandsServer(t, "1.50.0", "oh-e2e-key")
		patchRunnerManifestEnv(t, ohManPath, map[string]string{
			"OPENHANDS_SERVER_URL": fakeOH.srv.URL,
			"OPENHANDS_API_KEY":    "oh-e2e-key",
		})

		h := startConfiguredFactoryHost(t, dataDir, factoryBin, factoryv1.ConfigureParams{
			SafetyPreset: factoryv1.SafetyBalanced,
		}, nil)
		repoDir, _ := initE2EGitRepo(t, map[string]string{
			"factory.yaml": `schemaVersion: "1.0.0"
name: oh-incompat-factory
repositories:
  - owner: acme
    name: app
workerDefaults:
  model: claude-sonnet-4-6
blueprint:
  worker: foreman
  onFailure: exit
  checkpoint:
    gitBranch: false
  start:
    to: cloud_step
  stages:
    cloud_step:
      kind: agent
      worker: coder
      workspaceIsolation: cloud
      prompt: "run in cloud"
      to: end
`,
			"workers/foreman/worker.md": "---\nworkerRole: foreman\n---\nForeman.",
			"workers/coder/worker.md":   "---\nworkerRole: implement\n---\nCoder.",
		})

		var startRes e2eRunStartResult
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunStart, map[string]any{
			"factory_id": "fac-oh-incompat",
			"root_dir":   repoDir,
			"work_dir":   repoDir,
		}, &startRes); err != nil {
			t.Fatalf("factory.run.start: %v", err)
		}
		detail := pollRunDetailUntil(t, ctx, h, startRes.RunID, 15*time.Second, func(d e2eRunDetail) bool {
			return d.Status == "failed" || d.Status == "succeeded"
		})
		if detail.Status != "failed" {
			t.Fatalf("incompatible OpenHands version must fail closed, got status=%q stages=%+v", detail.Status, detail.Stages)
		}
		if len(detail.Stages) == 0 || !strings.Contains(strings.ToLower(detail.Stages[0].ErrorMessage), "incompatible") {
			t.Fatalf("expected incompatible runner error on stage, got %+v", detail.Stages)
		}
		fakeOH.mu.Lock()
		convs := fakeOH.createdConvCount
		fakeOH.mu.Unlock()
		if convs != 0 {
			t.Fatalf("incompatible runner must not create any conversations, got %d", convs)
		}
	})

	t.Run("OpenHandsTier4DiscoveryFirstFrameAuthAndTier2Logs", func(t *testing.T) {
		dataDir := t.TempDir()
		_, ohManPath := buildExternalRunnerIntoDataDir(t, repoRoot, "openhands", dataDir)
		fakeOH := newFakeOpenHandsServer(t, "1.73.1", "oh-e2e-key-2")
		patchRunnerManifestEnv(t, ohManPath, map[string]string{
			"OPENHANDS_SERVER_URL": fakeOH.srv.URL,
			"OPENHANDS_API_KEY":    "oh-e2e-key-2",
		})

		h := startConfiguredFactoryHost(t, dataDir, factoryBin, factoryv1.ConfigureParams{
			SafetyPreset: factoryv1.SafetyBalanced,
		}, nil)
		repoDir, _ := initE2EGitRepo(t, map[string]string{
			"factory.yaml": `schemaVersion: "1.0.0"
name: oh-ok-factory
repositories:
  - owner: acme
    name: app
workerDefaults:
  model: claude-sonnet-4-6
blueprint:
  worker: foreman
  onFailure: exit
  checkpoint:
    gitBranch: false
  start:
    to: cloud_step
  stages:
    cloud_step:
      kind: agent
      worker: coder
      workspaceIsolation: cloud
      prompt: "build via openhands"
      to: end
`,
			"workers/foreman/worker.md": "---\nworkerRole: foreman\n---\nForeman.",
			"workers/coder/worker.md":   "---\nworkerRole: implement\n---\nCoder.",
		})

		var startRes e2eRunStartResult
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunStart, map[string]any{
			"factory_id": "fac-oh-ok",
			"root_dir":   repoDir,
			"work_dir":   repoDir,
		}, &startRes); err != nil {
			t.Fatalf("factory.run.start: %v", err)
		}
		detail := pollRunDetailUntil(t, ctx, h, startRes.RunID, 15*time.Second, func(d e2eRunDetail) bool {
			return d.Status == "succeeded" || d.Status == "failed"
		})
		if detail.Status != "succeeded" || len(detail.Stages) != 1 {
			t.Fatalf("expected OpenHands Tier 4 run to succeed, got %+v", detail)
		}
		if !strings.Contains(detail.Stages[0].ResultJSON, "openhands-stage-ok") {
			t.Fatalf("stage output missing OpenHands response: %q", detail.Stages[0].ResultJSON)
		}

		fakeOH.mu.Lock()
		queries := slices.Clone(fakeOH.wsQueries)
		auths := slices.Clone(fakeOH.wsAuthFrames)
		fakeOH.mu.Unlock()
		if len(queries) != 1 || queries[0] != "" {
			t.Fatalf("OpenHands WS URL query must carry zero tokens, got %v", queries)
		}
		if len(auths) != 1 || auths[0]["type"] != "auth" || auths[0]["session_api_key"] != "oh-e2e-key-2" {
			t.Fatalf("expected first-frame WS auth through ExternalRunner, got %+v", auths)
		}

		logEvents := readAllStageLogEvents(t, ctx, h, "fac-oh-ok", detail.Stages[0].StageRunID)
		foundStream := false
		for _, ev := range logEvents {
			if ev.Data == "oh-e2e-stream" {
				foundStream = true
			}
			if ev.Kind == "transient" {
				t.Fatalf("stale transient event leaked into Tier 2 stage logs: %+v", ev)
			}
		}
		if !foundStream {
			t.Fatalf("expected OpenHands runner.stream_event delta in Tier 2 logs, got %+v", logEvents)
		}

		beforeIdle := fakeOH.requestCount.Load()
		time.Sleep(250 * time.Millisecond)
		if afterIdle := fakeOH.requestCount.Load(); afterIdle != beforeIdle {
			t.Fatalf("zero-idle-polling violated after OpenHands stage completion: %d -> %d", beforeIdle, afterIdle)
		}
	})

	t.Run("DockerTier3DiscoveryHardeningLogsAndShutdownCleanup", func(t *testing.T) {
		dataDir := t.TempDir()
		_, dockerManPath := buildExternalRunnerIntoDataDir(t, repoRoot, "docker", dataDir)
		fakeDockerBin, dockerLogPath := buildFakeDockerCLI(t)
		fakeBinDir := filepath.Dir(fakeDockerBin)
		pathEnv := fakeBinDir + string(os.PathListSeparator) + os.Getenv("PATH")
		patchRunnerManifestEnv(t, dockerManPath, map[string]string{
			"PATH":                pathEnv,
			"FAKE_DOCKER_VERSION": "27.3.1",
			"FAKE_DOCKER_LOG":     dockerLogPath,
		})

		h := startConfiguredFactoryHost(t, dataDir, factoryBin, factoryv1.ConfigureParams{
			SafetyPreset: factoryv1.SafetyBalanced,
		}, nil)
		repoDir, _ := initE2EGitRepo(t, map[string]string{
			"factory.yaml": `schemaVersion: "1.0.0"
name: docker-ok-factory
repositories:
  - owner: acme
    name: app
workerDefaults:
  model: claude-sonnet-4-6
blueprint:
  worker: foreman
  onFailure: exit
  checkpoint:
    gitBranch: false
  start:
    to: container_step
  stages:
    container_step:
      kind: agent
      worker: coder
      workspaceIsolation: container
      prompt: "build inside docker"
      to: end
`,
			"workers/foreman/worker.md": "---\nworkerRole: foreman\n---\nForeman.",
			"workers/coder/worker.md":   "---\nworkerRole: implement\n---\nCoder.",
		})

		var startRes e2eRunStartResult
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunStart, map[string]any{
			"factory_id": "fac-dk-ok",
			"root_dir":   repoDir,
			"work_dir":   repoDir,
		}, &startRes); err != nil {
			t.Fatalf("factory.run.start: %v", err)
		}
		detail := pollRunDetailUntil(t, ctx, h, startRes.RunID, 15*time.Second, func(d e2eRunDetail) bool {
			return d.Status == "succeeded" || d.Status == "failed"
		})
		if detail.Status != "succeeded" || len(detail.Stages) != 1 {
			t.Fatalf("expected Docker Tier 3 run to succeed, got %+v", detail)
		}

		logEvents := readAllStageLogEvents(t, ctx, h, "fac-dk-ok", detail.Stages[0].StageRunID)
		foundDockerChunk := false
		for _, ev := range logEvents {
			if strings.Contains(ev.Data, "docker-stage-ok:") {
				foundDockerChunk = true
				break
			}
		}
		if !foundDockerChunk {
			t.Fatalf("expected Docker runner.stream_event output in Tier 2 logs, got %+v", logEvents)
		}

		beforeIdle := len(readFakeDockerLog(t, dockerLogPath))
		time.Sleep(250 * time.Millisecond)
		if afterIdle := len(readFakeDockerLog(t, dockerLogPath)); afterIdle != beforeIdle {
			t.Fatalf("zero-idle-polling violated on Docker runner: %d -> %d", beforeIdle, afterIdle)
		}

		if err := h.Drain(ctx); err != nil {
			t.Fatalf("Host.Drain failed: %v", err)
		}

		entries := readFakeDockerLog(t, dockerLogPath)
		foundRun := false
		foundRM := false
		for _, e := range entries {
			joined := strings.Join(e.Args, " ")
			if len(e.Args) > 0 && e.Args[0] == "run" && strings.Contains(joined, "--network=none") &&
				strings.Contains(joined, "--cap-drop=ALL") {
				foundRun = true
			}
			if len(e.Args) >= 3 && e.Args[0] == "rm" && e.Args[1] == "-f" {
				foundRM = true
			}
		}
		if !foundRun || !foundRM {
			t.Fatalf("expected isolated docker run and shutdown docker rm -f, foundRun=%v foundRM=%v", foundRun, foundRM)
		}
	})
}
