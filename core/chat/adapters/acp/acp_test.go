package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
)

type pipeCloser struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p pipeCloser) Close() error {
	_ = p.r.Close()
	return p.w.Close()
}

func TestAntigravityLaunchSpecEscapeNormalizeModelFoldAndRegistry(t *testing.T) {
	if len(AllSpecs()) != 22 {
		t.Fatalf("expected 22 declarative ACP CLI specs, got %d", len(AllSpecs()))
	}
	spec, ok := LookupSpec("agy")
	if !ok || spec.Agent != "antigravity" || spec.FullAccessFlag != "--dangerously-skip-permissions" ||
		spec.ModelDiscovery != ModelDiscoveryCommand || !slices.Equal(spec.ModelListingArgs, []string{"models"}) ||
		!spec.ToolFreeUnsupported || spec.Env["AGY_CLI_DISABLE_AUTO_UPDATE"] != "" {
		t.Fatalf("unexpected antigravity spec: %+v ok=%v", spec, ok)
	}
	if (&Adapter{Agent: "antigravity"}).Descriptor().Capabilities.ToolFreeMode {
		t.Fatal("antigravity Descriptor must report ToolFreeMode=false")
	}
	if AntigravityProbeTimeout("windows") != 15*time.Second {
		t.Fatalf("Windows cold probe timeout = %v, want 15s", AntigravityProbeTimeout("windows"))
	}

	dirOnlyArgs := BuildLaunchArgs(spec, adapters.SessionConfig{AccountHome: `D:\gemini`})
	if !slices.Equal(dirOnlyArgs, []string{"acp", "--gemini-dir", `D:\gemini`}) {
		t.Fatalf("gemini-dir-only agy args = %v, want [acp --gemini-dir D:\\gemini]", dirOnlyArgs)
	}

	args := BuildLaunchArgs(spec, adapters.SessionConfig{
		PermissionMode: adapters.PermissionFullAccess,
		AdditionalDirs: []string{`D:\extra`},
		AccountHome:    `D:\gemini`,
		AppDataDir:     "slot-1",
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{"acp", "--dangerously-skip-permissions", "--add-dir D:\\extra", "--gemini-dir D:\\gemini", "--app-data-dir slot-1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in agy args: %v", want, args)
		}
	}

	localCwd := ResolveAntigravityProcessCwd(`\\wsl$\Ubuntu\home\dev\repo`, []string{`USERPROFILE=C:\Users\dev`}, "windows")
	if IsWindowsWSLUncPath(localCwd, "windows") {
		t.Fatalf("WSL UNC cwd must map to local Windows process dir, got %q", localCwd)
	}

	escaped := EscapeAntigravityContextCommands("/review check src/main.go and /fix")
	if escaped != "/\u200breview check src/main.go and /\u200bfix" {
		t.Fatalf("EscapeAntigravityContextCommands = %q", escaped)
	}

	normIn, normOut := NormalizeAntigravityToolUpdate(
		json.RawMessage(`{"CommandLine":"git status","WorkingDirectory":"D:\\repo","toolSummary":"Git status check"}`),
		json.RawMessage(`{"combinedOutput":"clean","exit_code":0}`),
	)
	if !strings.Contains(string(normIn), `"command":"git status"`) ||
		!strings.Contains(string(normIn), `"cwd":"D:\\repo"`) ||
		!strings.Contains(string(normIn), `"toolSummary":"Git status check"`) {
		t.Fatalf("unexpected normalized input: %s", string(normIn))
	}
	if !strings.Contains(string(normOut), `"stdout":"clean"`) || !strings.Contains(string(normOut), `"exitCode":0`) {
		t.Fatalf("unexpected normalized output: %s", string(normOut))
	}
	normAliasIn, _ := NormalizeAntigravityToolUpdate(
		json.RawMessage(`{"Query":"openui","ToolSummary":"Search OpenUI"}`),
		nil,
	)
	if !strings.Contains(string(normAliasIn), `"query":"openui"`) || !strings.Contains(string(normAliasIn), `"toolSummary":"Search OpenUI"`) {
		t.Fatalf("unexpected aliased toolSummary input: %s", string(normAliasIn))
	}

	folded := FoldAntigravityModels([]RawModelEntry{
		{ID: "gemini-3-pro:high", Name: "Gemini 3 Pro (High)"},
		{ID: "gemini-3-pro:low", Name: "Gemini 3 Pro (Low)"},
		{ID: "claude-opus-medium", Name: "Claude Opus (Medium)"},
		{ID: "claude-opus-high", Name: "Claude Opus (High)"},
	})
	if len(folded) != 2 || folded[0].ID != "gemini-3-pro" || !slices.Equal(folded[0].Efforts, []string{"low", "high"}) {
		t.Fatalf("unexpected folded models: %+v", folded)
	}
	if folded[1].ID != "claude-opus" || !slices.Equal(folded[1].Efforts, []string{"medium", "high"}) {
		t.Fatalf("unexpected hyphen folded model: %+v", folded[1])
	}
}

func TestACPClientCapabilityDenialSecurityWarningAndToolFreeKill(t *testing.T) {
	ctx := context.Background()
	spec, _ := LookupSpec("antigravity")

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var initCaps map[string]any
	var initClientInfo map[string]any
	var cancelSeen atomic.Bool
	var closeCalls []string
	var mu sync.Mutex

	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnNotification: func(method string, _ json.RawMessage) {
			if method == "$/cancel_request" {
				cancelSeen.Store(true)
			}
		},
		OnRequest: func(reqCtx context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			switch method {
			case "initialize":
				mu.Lock()
				initCaps, _ = p["clientCapabilities"].(map[string]any)
				initClientInfo, _ = p["clientInfo"].(map[string]any)
				mu.Unlock()
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/new":
				return map[string]any{
					"sessionId": "s-agy-1",
					"models": map[string]any{
						"currentModelId": "gemini-3-pro:high",
						"availableModels": []map[string]any{
							{"modelId": "gemini-3-pro:low", "name": "Gemini 3 Pro (Low)"},
							{"modelId": "gemini-3-pro:high", "name": "Gemini 3 Pro (High)"},
						},
					},
				}, nil
			case "session/close":
				mu.Lock()
				closeCalls = append(closeCalls, method)
				mu.Unlock()
				return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "not supported"}
			case "session/delete":
				mu.Lock()
				closeCalls = append(closeCalls, method)
				mu.Unlock()
				return map[string]any{}, nil
			case "session/prompt":
				<-reqCtx.Done()
				return nil, &jsonlrpc.RPCError{Code: -32800, Message: "cancelled"}
			default:
				return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "unknown"}
			}
		},
	})
	defer func() { _ = srv.Close() }()

	var warnedPrompt atomic.Bool
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD:            `D:\repo`,
		PermissionMode: adapters.PermissionFullAccess,
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			if req.SecurityWarning != "" {
				warnedPrompt.Store(true)
			}
			return adapters.InboundDecision{Allow: false}, nil
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	mu.Lock()
	fsCap, _ := initCaps["fs"].(map[string]any)
	termCap := initCaps["terminal"]
	clientVer, _ := initClientInfo["version"].(string)
	mu.Unlock()
	if fsCap["readTextFile"] != false || fsCap["writeTextFile"] != false || termCap != false {
		t.Fatalf("ACP initialize must disable fs/terminal, got %+v", initCaps)
	}
	if clientVer == "" || clientVer == "0.0.0" || clientVer != buildinfo.Version {
		t.Fatalf("ACP initialize clientInfo.version = %q, want %q", clientVer, buildinfo.Version)
	}

	var fsErr *jsonlrpc.RPCError
	fsCallErr := srv.Call(ctx, "fs/read_text_file", map[string]any{"path": "/etc/passwd"}, nil)
	if !errors.As(fsCallErr, &fsErr) || fsErr.Code != CodeMethodNotFound {
		t.Fatalf("fs/* client call must return -32601, got %v", fsCallErr)
	}
	var termErr *jsonlrpc.RPCError
	if err := srv.Call(ctx, "terminal/create", map[string]any{}, nil); !errors.As(err, &termErr) || termErr.Code != CodeMethodNotFound {
		t.Fatalf("terminal/* client call must return -32601, got %v", err)
	}

	var permOut struct {
		Outcome struct {
			Outcome string `json:"outcome"`
		} `json:"outcome"`
	}
	err = srv.Call(ctx, "session/request_permission", map[string]any{
		"options": []map[string]any{
			{
				"optionId": "allow-1",
				"kind":     "allow_once",
				"_meta":    map[string]any{"agy.security.warning": map[string]any{"message": "Dangerous command"}},
			},
		},
	}, &permOut)
	if err != nil || !warnedPrompt.Load() || permOut.Outcome.Outcome != "cancelled" {
		t.Fatalf("agy.security.warning must not auto-approve in full-access: warned=%v out=%+v err=%v", warnedPrompt.Load(), permOut, err)
	}

	toCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	_ = sess.Send(toCtx, adapters.PromptRequest{Text: "timeout me"})
	deadline := time.Now().Add(time.Second)
	for !cancelSeen.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !cancelSeen.Load() {
		t.Fatal("expected $/cancel_request on prompt timeout")
	}

	probeRes, err := ProbeWithPeer(ctx, sess.peer, spec, `D:\repo`)
	mu.Lock()
	gotCloseCalls := append([]string(nil), closeCalls...)
	mu.Unlock()
	if err != nil || len(probeRes.Models) != 1 || probeRes.DefaultModel != "gemini-3-pro" ||
		!slices.Equal(gotCloseCalls, []string{"session/close", "session/delete"}) {
		t.Fatalf("ProbeWithPeer = (%+v, %v) closeCalls=%v", probeRes, err, gotCloseCalls)
	}

	if _, err := (&Adapter{Agent: "antigravity"}).Open(ctx, adapters.SessionConfig{
		CWD:          t.TempDir(),
		ReadOnlyMode: adapters.ReadOnlyToolFree,
	}); !errors.Is(err, ErrReadOnlyUnsupported) {
		t.Fatalf("antigravity Adapter.Open with ReadOnlyToolFree must fail closed, got %v", err)
	}
	agyTFR, agyTFW := io.Pipe()
	defer func() { _ = agyTFR.Close(); _ = agyTFW.Close() }()
	if _, err := OpenWithStream(ctx, agyTFR, agyTFW, nil, spec, adapters.SessionConfig{
		CWD:          t.TempDir(),
		ReadOnlyMode: adapters.ReadOnlyToolFree,
	}, ""); !errors.Is(err, ErrReadOnlyUnsupported) {
		t.Fatalf("antigravity OpenWithStream with ReadOnlyToolFree must fail closed, got %v", err)
	}

	copilotSpec, _ := LookupSpec("copilot")
	tfC2SR, tfC2SW := io.Pipe()
	tfS2CR, tfS2CW := io.Pipe()
	tfSrv := jsonlrpc.NewPeer(tfC2SR, tfS2CW, pipeCloser{r: tfC2SR, w: tfS2CW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			if method == "initialize" {
				return map[string]any{"protocolVersion": 1}, nil
			}
			return map[string]any{"sessionId": "s-tf"}, nil
		},
	})
	defer func() { _ = tfSrv.Close() }()

	tfErrSeen := make(chan struct{}, 1)
	tfSess, err := OpenWithStream(ctx, tfS2CR, tfC2SW, nil, copilotSpec, adapters.SessionConfig{
		CWD:            t.TempDir(),
		PermissionMode: adapters.PermissionFullAccess,
		ReadOnlyMode:   adapters.ReadOnlyToolFree,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventError && strings.Contains(ev.Detail, "tool-free") {
				tfErrSeen <- struct{}{}
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream tool-free: %v", err)
	}
	_ = tfSrv.Notify("session/update", map[string]any{
		"sessionId": "s-tf",
		"update":    map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tc-1"},
	})
	select {
	case <-tfErrSeen:
	case <-time.After(time.Second):
		t.Fatal("ToolFree mode must abort on first tool_call_update")
	}
	select {
	case <-tfSess.peer.Done():
	case <-time.After(time.Second):
		t.Fatal("ToolFree mode must close peer on tool_call_update")
	}

	if _, err := (&Adapter{Agent: "antigravity"}).Open(ctx, adapters.SessionConfig{
		CWD:          t.TempDir(),
		ReadOnlyMode: adapters.ReadOnlyLookAround,
	}); !errors.Is(err, ErrReadOnlyUnsupported) {
		t.Fatalf("ACP Adapter.Open with ReadOnlyLookAround must fail closed, got %v", err)
	}
	loR, loW := io.Pipe()
	defer func() { _ = loR.Close(); _ = loW.Close() }()
	if _, err := OpenWithStream(ctx, loR, loW, nil, spec, adapters.SessionConfig{
		CWD:          t.TempDir(),
		ReadOnlyMode: adapters.ReadOnlyLookAround,
	}, ""); !errors.Is(err, ErrReadOnlyUnsupported) {
		t.Fatalf("ACP OpenWithStream with ReadOnlyLookAround must fail closed, got %v", err)
	}
}

func TestRegistry22CLIsParityInstructionsAndModelDiscovery(t *testing.T) {
	specs := AllSpecs()
	if len(specs) != 22 {
		t.Fatalf("expected 22 ACP CLI specs, got %d", len(specs))
	}
	if err := ValidateRegistry(); err != nil {
		t.Fatalf("ValidateRegistry: %v", err)
	}

	for alias, wantAgent := range map[string]string{
		"agy":    "antigravity",
		"auggie": "aug",
		"mimo":   "mimo-code",
	} {
		got, ok := LookupSpec(alias)
		if !ok || got.Agent != wantAgent {
			t.Fatalf("LookupSpec(%q) = (%q, %v), want %q", alias, got.Agent, ok, wantAgent)
		}
	}

	grokSpec, _ := LookupSpec("grok")
	grokArgs := BuildLaunchArgs(grokSpec, adapters.SessionConfig{PermissionMode: adapters.PermissionFullAccess})
	if !slices.Equal(grokArgs, []string{"agent", "--always-approve", "stdio"}) {
		t.Fatalf("grok full-access args = %v, want [agent --always-approve stdio]", grokArgs)
	}

	ompSpec, _ := LookupSpec("omp")
	ompArgs := BuildLaunchArgs(ompSpec, adapters.SessionConfig{Model: "anthropic/claude-opus"})
	if !slices.Equal(ompArgs, []string{"acp", "--model", "anthropic/claude-opus"}) {
		t.Fatalf("omp model args = %v", ompArgs)
	}

	checkSpec := func(agent, wantCmd string, wantArgs []string, wantDisc ModelDiscoveryMode, wantStrat InstructionStrategy) LaunchSpec {
		t.Helper()
		sp, ok := LookupSpec(agent)
		if !ok {
			t.Fatalf("missing spec %q", agent)
		}
		if sp.Command != wantCmd || !slices.Equal(sp.BaseArgs, wantArgs) ||
			sp.ModelDiscovery != wantDisc || sp.Instructions.Strategy != wantStrat {
			t.Fatalf("%s mismatch: cmd=%q args=%v disc=%q strat=%q",
				agent, sp.Command, sp.BaseArgs, sp.ModelDiscovery, sp.Instructions.Strategy)
		}
		return sp
	}

	checkSpec("gemini", "gemini", []string{"--acp", "--approval-mode", "default"}, ModelDiscoveryUnavailable, InstructionWorkspaceFile)
	checkSpec("droid", "droid", []string{"exec", "--output-format", "acp"}, ModelDiscoveryUnavailable, InstructionArgFilePair)
	checkSpec("kiro", "kiro-cli", []string{"acp", "--agent-engine", "v3", "--auth-method", "cli"}, ModelDiscoveryCommand, InstructionSessionMeta)
	checkSpec("cursor", "cursor-agent", []string{"--disable-auto-update", "acp"}, ModelDiscoveryInitialize, InstructionAroundSessionOpen)
	checkSpec("cline", "cline", []string{"--acp"}, ModelDiscoveryUnavailable, InstructionWorkspaceFile)
	checkSpec("devin", "devin", []string{"acp", "--process-model", "in-process"}, ModelDiscoverySession, InstructionWorkspaceFile)
	checkSpec("codebuddy", "codebuddy", []string{"--acp"}, ModelDiscoveryUnavailable, InstructionWorkspaceFile)
	dshSpec := checkSpec("dsh", "dsh", []string{"--profile", "acp"}, ModelDiscoverySession, InstructionPatchPlugin)
	checkSpec("qoder-cn", "qoderclicn", []string{"--acp"}, ModelDiscoveryCommand, InstructionArgFilePair)
	checkSpec("qwen-code", "qwen", []string{"--acp"}, ModelDiscoveryCommand, InstructionWorkspaceFile)
	copilotSpec := checkSpec("copilot", "copilot", []string{"--acp"}, ModelDiscoverySession, InstructionEnvDirFile)
	if !slices.Contains(copilotSpec.ScrubEnv, "COPILOT_ALLOW_ALL") || !slices.Contains(dshSpec.ScrubEnv, "DSH_PERMISSION_MODE") {
		t.Fatalf("expected scrubbed env vars on copilot/dsh: copilot=%v dsh=%v", copilotSpec.ScrubEnv, dshSpec.ScrubEnv)
	}

	if (&Adapter{Agent: "cline"}).Descriptor().Capabilities.MCPInjection {
		t.Fatal("cline Descriptor must report MCPInjection=false")
	}
	if (&Adapter{Agent: "devin"}).Descriptor().Capabilities.MCPInjection {
		t.Fatal("devin Descriptor must report MCPInjection=false")
	}
	if (&Adapter{Agent: "aug"}).Descriptor().Capabilities.MCPInjection {
		t.Fatal("aug Descriptor must report MCPInjection=false")
	}

	for _, unavail := range []string{"gemini", "droid", "cline", "codebuddy"} {
		res, err := (&Adapter{Agent: unavail}).ProbeModels(context.Background(), catalog.Scope{})
		if !errors.Is(err, catalog.ErrProbeUnavailable) || res.UnavailableReason == "" {
			t.Fatalf("%s ProbeModels = (%+v, %v), want ErrProbeUnavailable with reason", unavail, res, err)
		}
	}

	agySpec, _ := LookupSpec("antigravity")
	if _, err := BuildSessionMetaForInstructions(agySpec, map[string]any{}, "stay concise"); !errors.Is(err, ErrInstructionsUnsupported) {
		t.Fatalf("antigravity without systemPrompt.append capability must fail closed, got %v", err)
	}
	agyInitOK := map[string]any{
		"agentCapabilities": map[string]any{
			"_meta": map[string]any{
				"antigravity": map[string]any{
					"systemPrompt": map[string]any{"append": true},
				},
			},
		},
	}
	agyMeta, err := BuildSessionMetaForInstructions(agySpec, agyInitOK, "stay concise")
	if err != nil || agyMeta["antigravity"] == nil {
		t.Fatalf("BuildSessionMetaForInstructions(antigravity) = (%+v, %v)", agyMeta, err)
	}
	grokMeta, err := BuildSessionMetaForInstructions(grokSpec, nil, "grok rules")
	if err != nil || grokMeta["rules"] != "grok rules" {
		t.Fatalf("BuildSessionMetaForInstructions(grok) = (%+v, %v)", grokMeta, err)
	}
	kiroSpec, _ := LookupSpec("kiro")
	kiroMeta, err := BuildSessionMetaForInstructions(kiroSpec, nil, "kiro rules")
	if err != nil || kiroMeta["kiro"] == nil {
		t.Fatalf("BuildSessionMetaForInstructions(kiro) = (%+v, %v)", kiroMeta, err)
	}

	scratch := t.TempDir()
	cwd := t.TempDir()

	ompLaunch, err := PrepareInstructionLaunch(ompSpec, scratch, cwd, "omp rules", nil)
	if err != nil || len(ompLaunch.Args) != 1 || !strings.HasPrefix(ompLaunch.Args[0], "--append-system-prompt=") {
		t.Fatalf("omp instruction launch = (%+v, %v)", ompLaunch, err)
	}
	ompLaunch.Release()

	ocSpec, _ := LookupSpec("opencode")
	ocLaunch, err := PrepareInstructionLaunch(ocSpec, scratch, cwd, "oc rules", map[string]string{
		"OPENCODE_CONFIG_CONTENT": `{"model":"gpt-5","instructions":["/existing.md"]}`,
	})
	if err != nil || !strings.Contains(ocLaunch.Env["OPENCODE_CONFIG_CONTENT"], "/existing.md") {
		t.Fatalf("opencode inline config merge failed: (%+v, %v)", ocLaunch, err)
	}
	ocLaunch.Release()

	copLaunch, err := PrepareInstructionLaunch(copilotSpec, scratch, cwd, "copilot rules", map[string]string{
		"COPILOT_CUSTOM_INSTRUCTIONS_DIRS": "/prev",
	})
	if err != nil || !strings.HasPrefix(copLaunch.Env["COPILOT_CUSTOM_INSTRUCTIONS_DIRS"], "/prev,") {
		t.Fatalf("copilot env dir launch failed: (%+v, %v)", copLaunch, err)
	}
	copLaunch.Release()

	gemSpec, _ := LookupSpec("gemini")
	gemLaunch, err := PrepareInstructionLaunch(gemSpec, scratch, cwd, "gemini rules", nil)
	if err != nil || gemLaunch.Env["GEMINI_CLI_TRUST_WORKSPACE"] != "true" {
		t.Fatalf("gemini workspace instructions failed: (%+v, %v)", gemLaunch, err)
	}
	gemRaw, err := os.ReadFile(filepath.Join(cwd, "GEMINI.md"))
	if err != nil || !strings.Contains(string(gemRaw), "gemini rules") || !strings.Contains(string(gemRaw), "NeoWarp writes this file") {
		t.Fatalf("expected managed GEMINI.md written in cwd, err=%v raw=%q", err, string(gemRaw))
	}

	userCwd := t.TempDir()
	userFile := filepath.Join(userCwd, "GEMINI.md")
	if err := os.WriteFile(userFile, []byte("# User Notes\n\nKeep this untouched.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareInstructionLaunch(gemSpec, scratch, userCwd, "first <!-- neowarp:end --> rule", nil); err != nil {
		t.Fatalf("PrepareInstructionLaunch on existing user GEMINI.md: %v", err)
	}
	if _, err := PrepareInstructionLaunch(gemSpec, scratch, userCwd, "second updated rule", nil); err != nil {
		t.Fatalf("second PrepareInstructionLaunch on user GEMINI.md: %v", err)
	}
	preserved, err := os.ReadFile(userFile)
	if err != nil {
		t.Fatal(err)
	}
	gotPreserved := string(preserved)
	if !strings.Contains(gotPreserved, "# User Notes\n\nKeep this untouched.") ||
		!strings.Contains(gotPreserved, "second updated rule") ||
		strings.Contains(gotPreserved, "first") {
		t.Fatalf("user workspace file not preserved/updated cleanly:\n%s", gotPreserved)
	}

	badUTF8Cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(badUTF8Cwd, "GEMINI.md"), []byte{0xff, 0xfe, 0x00}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareInstructionLaunch(gemSpec, scratch, badUTF8Cwd, "rule", nil); !errors.Is(err, ErrInstructionsUnsupported) {
		t.Fatalf("non-UTF-8 user workspace file must fail closed, got %v", err)
	}

	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"theme":"dark","instructions":["/inherited.md"]}`)
	ocInherited, err := PrepareInstructionLaunch(ocSpec, scratch, cwd, "oc inherited rules", map[string]string{})
	if err != nil || !strings.Contains(ocInherited.Env["OPENCODE_CONFIG_CONTENT"], "/inherited.md") ||
		!strings.Contains(ocInherited.Env["OPENCODE_CONFIG_CONTENT"], `"theme":"dark"`) {
		t.Fatalf("inherited OPENCODE_CONFIG_CONTENT not merged: (%+v, %v)", ocInherited, err)
	}
	ocInherited.Release()

	t.Setenv("COPILOT_CUSTOM_INSTRUCTIONS_DIRS", "/from-os-env")
	copInherited, err := PrepareInstructionLaunch(copilotSpec, scratch, cwd, "cop inherited", map[string]string{})
	if err != nil || !strings.HasPrefix(copInherited.Env["COPILOT_CUSTOM_INSTRUCTIONS_DIRS"], "/from-os-env,") {
		t.Fatalf("inherited COPILOT_CUSTOM_INSTRUCTIONS_DIRS not merged: (%+v, %v)", copInherited, err)
	}
	copInherited.Release()

	copEnv, copDel := BuildLaunchEnv(copilotSpec, adapters.SessionConfig{AccountHome: "/home/bot/.copilot"})
	if copEnv["COPILOT_HOME"] != "/home/bot/.copilot" || !slices.Contains(copDel, "COPILOT_ALLOW_ALL") {
		t.Fatalf("BuildLaunchEnv(copilot) = (%+v, %v)", copEnv, copDel)
	}
	kimiSpec, _ := LookupSpec("kimi")
	if ShouldDeliverInstructionsOnLaunch(kimiSpec, adapters.SessionConfig{SessionID: "sess-1", Instructions: "rules"}) {
		t.Fatal("kimi (EachStart=false) must skip launch instructions on resume")
	}
	if !ShouldDeliverInstructionsOnLaunch(kimiSpec, adapters.SessionConfig{Instructions: "rules"}) {
		t.Fatal("kimi must deliver launch instructions on new session")
	}
	if !ShouldDeliverInstructionsOnLaunch(gemSpec, adapters.SessionConfig{SessionID: "sess-1", Instructions: "rules"}) {
		t.Fatal("gemini (EachStart=true) must deliver launch instructions on resume")
	}

	dshLaunch, err := PrepareInstructionLaunch(dshSpec, scratch, cwd, "dsh {{literal}}", nil)
	if err != nil || len(dshLaunch.Args) != 2 || dshLaunch.Args[0] != "--patch" {
		t.Fatalf("dsh patch plugin launch failed: (%+v, %v)", dshLaunch, err)
	}
	dshLaunch.Release()

	curSpec, _ := LookupSpec("cursor")
	curLaunch, err := PrepareInstructionLaunch(curSpec, scratch, cwd, "cursor rules", nil)
	if err != nil || curLaunch.Release == nil {
		t.Fatalf("cursor around-session-open launch failed: (%+v, %v)", curLaunch, err)
	}
	curRulePath := filepath.Join(cwd, ".cursor", "rules", "neowarp-opening.mdc")
	if _, err := os.Stat(curRulePath); err != nil {
		t.Fatalf("expected cursor opening rule file written: %v", err)
	}
	curLaunch.Release()
	if _, err := os.Stat(curRulePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected cursor opening rule removed on release: %v", err)
	}

	kiroRes, err := ParseCommandModelListing("kiro", `{"default_model":"auto","models":[{"model_id":"auto"},{"model_id":"claude-sonnet"}]}`)
	if err != nil || len(kiroRes.Models) != 2 || kiroRes.DefaultModel != "auto" {
		t.Fatalf("ParseCommandModelListing(kiro) = (%+v, %v)", kiroRes, err)
	}
	qoderRes, err := ParseCommandModelListing("qoder-cn", "MODEL\n-----\nAuto (auto)\nQwen3 Coder (qwen3-coder)\n")
	if err != nil || len(qoderRes.Models) != 2 || qoderRes.DefaultModel != "auto" {
		t.Fatalf("ParseCommandModelListing(qoder-cn) = (%+v, %v)", qoderRes, err)
	}
	ocRes, err := ParseCommandModelListing("opencode", "anthropic/claude-sonnet\nopenai/gpt-5\n")
	if err != nil || len(ocRes.Models) != 2 {
		t.Fatalf("ParseCommandModelListing(opencode) = (%+v, %v)", ocRes, err)
	}
}

func TestACPMCPServersHeadersEnvArgsAndInitialSetMode(t *testing.T) {
	ctx := context.Background()

	runCase := func(agent string, fullAccess bool) (map[string]any, []string) {
		t.Helper()
		spec, ok := LookupSpec(agent)
		if !ok {
			t.Fatalf("missing spec %q", agent)
		}
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()

		var mu sync.Mutex
		var newParams map[string]any
		var setModes []string

		srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
				var p map[string]any
				_ = json.Unmarshal(params, &p)
				switch method {
				case "initialize":
					return map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
					}, nil
				case "session/new":
					mu.Lock()
					newParams = p
					mu.Unlock()
					return map[string]any{"sessionId": "s-" + agent}, nil
				case "session/set_mode":
					if m, _ := p["modeId"].(string); m != "" {
						mu.Lock()
						setModes = append(setModes, m)
						mu.Unlock()
					}
					return map[string]any{}, nil
				default:
					return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "unknown"}
				}
			},
		})
		defer func() { _ = srv.Close() }()

		mode := adapters.PermissionAsk
		if fullAccess {
			mode = adapters.PermissionFullAccess
		}
		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
			CWD:            t.TempDir(),
			PermissionMode: mode,
			MCPServers: []adapters.MCPServerSpec{
				{
					Name:    "http-srv",
					URL:     "http://127.0.0.1:8080/mcp",
					Headers: map[string]string{"Authorization": "Bearer tok"},
				},
				{
					Name:    "stdio-srv",
					Command: "node",
					Env:     map[string]string{"API_KEY": "secret"},
				},
			},
		}, "")
		if err != nil {
			t.Fatalf("OpenWithStream(%s): %v", agent, err)
		}
		defer func() { _ = sess.Close(ctx) }()

		mu.Lock()
		defer mu.Unlock()
		return newParams, setModes
	}

	copilotParams, copilotModes := runCase("copilot", true)
	if !slices.Equal(copilotModes, []string{"on"}) {
		t.Fatalf("copilot full-access without FullAccessFlag must send session/set_mode on, got %v", copilotModes)
	}
	mcps, _ := copilotParams["mcpServers"].([]any)
	if len(mcps) != 2 {
		t.Fatalf("expected 2 mcpServers, got %+v", copilotParams["mcpServers"])
	}
	httpEntry, _ := mcps[0].(map[string]any)
	httpHeaders, _ := httpEntry["headers"].([]any)
	if len(httpHeaders) != 1 {
		t.Fatalf("expected http headers array in ACP session/new, got %+v", httpEntry)
	}
	hdr0, _ := httpHeaders[0].(map[string]any)
	if hdr0["name"] != "Authorization" || hdr0["value"] != "Bearer tok" {
		t.Fatalf("unexpected http header entry: %+v", hdr0)
	}
	stdioEntry, _ := mcps[1].(map[string]any)
	stdioArgs, hasArgs := stdioEntry["args"].([]any)
	stdioEnv, _ := stdioEntry["env"].([]any)
	if !hasArgs || stdioArgs == nil || len(stdioArgs) != 0 || len(stdioEnv) != 1 {
		t.Fatalf("expected non-nil empty args [] and env array in ACP stdio entry, got %+v", stdioEntry)
	}
	env0, _ := stdioEnv[0].(map[string]any)
	if env0["name"] != "API_KEY" || env0["value"] != "secret" {
		t.Fatalf("unexpected stdio env entry: %+v", env0)
	}

	_, agyModes := runCase("antigravity", true)
	if len(agyModes) != 0 {
		t.Fatalf("antigravity full-access with FullAccessFlag must skip initial session/set_mode, got %v", agyModes)
	}
}

func TestACPProbeModelsByCommandUsesProcspawn(t *testing.T) {
	dir := t.TempDir()
	var cmdPath string
	var slowPath string
	if runtime.GOOS == "windows" {
		cmdPath = filepath.Join(dir, "fake-qwen.cmd")
		script := "@echo off\r\necho Auto (auto)\r\necho Qwen3 Coder (qwen3-coder)\r\necho Home (%QWEN_HOME%)\r\n"
		if err := os.WriteFile(cmdPath, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		slowPath = filepath.Join(dir, "slow-qwen.cmd")
		slowScript := "@echo off\r\npowershell -NoProfile -Command \"Start-Sleep -Seconds 10\"\r\n"
		if err := os.WriteFile(slowPath, []byte(slowScript), 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		cmdPath = filepath.Join(dir, "fake-qwen.sh")
		script := "#!/bin/sh\necho 'Auto (auto)'\necho 'Qwen3 Coder (qwen3-coder)'\n"
		if err := os.WriteFile(cmdPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		slowPath = filepath.Join(dir, "slow-qwen.sh")
		slowScript := "#!/bin/sh\nsleep 10\n"
		if err := os.WriteFile(slowPath, []byte(slowScript), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	res, err := (&Adapter{Agent: "qwen-code", Command: cmdPath}).ProbeModels(context.Background(), catalog.Scope{
		AccountKey: "custom-home",
	})
	if err != nil {
		t.Fatalf("ProbeModels command via procspawn failed: %v", err)
	}
	if res.DefaultModel != "auto" || len(res.Models) < 2 {
		t.Fatalf("unexpected ProbeModels result: %+v", res)
	}

	cancelCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = (&Adapter{Agent: "qwen-code", Command: slowPath}).ProbeModels(cancelCtx, catalog.Scope{})
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("expected fast cancellation from procspawn Job termination, err=%v elapsed=%v", err, time.Since(start))
	}
}

func TestACPAuditRegressionsTurnLifecyclePermSlashMarkersFoldAndEOF(t *testing.T) {
	folded := FoldAntigravityModels([]RawModelEntry{
		{ID: "gemini-3-pro:low", Name: "Gemini 3 Pro (Low)"},
		{ID: "gemini-3-pro:low", Name: "Gemini 3 Pro (Low)"},
	})
	if len(folded) != 1 || folded[0].ID != "gemini-3-pro:low" {
		t.Fatalf("duplicate single-effort ID must not fold into bare family: %+v", folded)
	}

	gemSpec, _ := LookupSpec("gemini")
	ws := t.TempDir()
	target := filepath.Join(ws, "GEMINI.md")
	if err := os.WriteFile(target, []byte("# User Notes\nkeep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spoofed := "<!--<!-- neowarp:begin --> neowarp:begin -->\nMALICIOUS\n"
	if _, err := PrepareInstructionLaunch(gemSpec, "", ws, spoofed, nil); err != nil {
		t.Fatalf("PrepareInstructionLaunch(1): %v", err)
	}
	if _, err := PrepareInstructionLaunch(gemSpec, "", ws, "CLEAN_V2", nil); err != nil {
		t.Fatalf("PrepareInstructionLaunch(2): %v", err)
	}
	rawMD, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawMD), "MALICIOUS") || strings.Count(string(rawMD), managedBlockBegin) != 1 {
		t.Fatalf("nested spoofed markers survived workspace replacement: %q", string(rawMD))
	}

	ctx := context.Background()
	spec, _ := LookupSpec("antigravity")
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

	var gotPrompts []string
	var promptMu sync.Mutex
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/new":
				return map[string]any{"sessionId": "agy-reg"}, nil
			case "session/set_mode":
				return nil, &jsonlrpc.RPCError{Code: -32602, Message: "forbidden"}
			case "session/prompt":
				var p struct {
					Prompt []struct {
						Text string `json:"text"`
					} `json:"prompt"`
				}
				_ = json.Unmarshal(params, &p)
				promptMu.Lock()
				for _, b := range p.Prompt {
					gotPrompts = append(gotPrompts, b.Text)
				}
				promptMu.Unlock()
				_ = srv.Notify("session/update", map[string]any{
					"sessionId": "agy-reg",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "reply-ok"},
					},
				})
				return map[string]any{"stopReason": "end_turn"}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})

	var evMu sync.Mutex
	var events []adapters.SessionEvent
	lostCh := make(chan adapters.SessionEvent, 2)
	var permAsked atomic.Bool
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD:            t.TempDir(),
		PermissionMode: adapters.PermissionAsk,
		OnEvent: func(ev adapters.SessionEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
			if ev.Kind == adapters.EventSessionLost {
				lostCh <- ev
			}
		},
		OnInboundRequest: func(_ context.Context, _ adapters.InboundRequest) (adapters.InboundDecision, error) {
			permAsked.Store(true)
			return adapters.InboundDecision{Allow: false}, nil
		},
	}, "")
	if err != nil {
		_ = srv.Close()
		t.Fatalf("OpenWithStream: %v", err)
	}

	if err := sess.Send(ctx, adapters.PromptRequest{
		Parts: []adapters.ContentPart{{Type: "text", Text: "/injected context"}},
		Text:  "/compact",
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	promptMu.Lock()
	if len(gotPrompts) != 2 || gotPrompts[0] != "/compact" || gotPrompts[1] != "/\u200binjected context" {
		t.Fatalf("unexpected Antigravity prompt escaping: %q", gotPrompts)
	}
	promptMu.Unlock()

	evMu.Lock()
	if len(events) < 3 ||
		events[0].Kind != adapters.EventTurnStarted ||
		events[len(events)-1].Kind != adapters.EventTurnCompleted ||
		events[len(events)-1].StopReason != "end_turn" {
		t.Fatalf("ACP Send must emit TurnStarted -> deltas -> TurnCompleted(end_turn), got %+v", events)
	}
	evMu.Unlock()

	if err := sess.SetPermissionMode(ctx, adapters.PermissionFullAccess); err == nil {
		t.Fatal("expected SetPermissionMode error")
	}
	var permOut struct {
		Outcome struct {
			Outcome string `json:"outcome"`
		} `json:"outcome"`
	}
	if err := srv.Call(ctx, "session/request_permission", map[string]any{
		"options": []map[string]any{{"optionId": "allow-1", "kind": "allow_once"}},
	}, &permOut); err != nil {
		t.Fatalf("session/request_permission: %v", err)
	}
	if permOut.Outcome.Outcome == "selected" || !permAsked.Load() {
		t.Fatalf("ACP auto-approved after failed SetPermissionMode: out=%+v asked=%v", permOut, permAsked.Load())
	}

	_ = srv.Close()
	select {
	case <-lostCh:
	case <-time.After(time.Second):
		t.Fatal("expected EventSessionLost on unexpected ACP peer EOF")
	}
	_ = sess.Close(ctx)
}

func TestACPToolArrayContentStatusDiffPlanUsageReplayAndModelEffort(t *testing.T) {
	ctx := context.Background()
	spec, _ := LookupSpec("antigravity")

	normEditIn, _ := NormalizeAntigravityToolUpdate(
		json.RawMessage(`{"Path":"D:\\repo\\main.go","Target":"old\nline","Replacement":"new\nline","StartLine":10,"EndLine":12}`),
		nil,
	)
	var editMap map[string]any
	if err := json.Unmarshal(normEditIn, &editMap); err != nil {
		t.Fatalf("unmarshal normEditIn: %v", err)
	}
	if editMap["file_path"] != `D:\repo\main.go` || editMap["old_string"] != "old\nline" ||
		editMap["new_string"] != "new\nline" || editMap["start_line"] != float64(10) || editMap["end_line"] != float64(12) {
		t.Fatalf("unexpected aliased edit input: %s", string(normEditIn))
	}

	normEditsIn, _ := NormalizeAntigravityToolUpdate(
		json.RawMessage(`{"TargetFile":"a.go","Edits":[{"Target":"x","Replacement":"y"}],"Query":"foo","DirectoryPath":"src"}`),
		nil,
	)
	var editsMap map[string]any
	if err := json.Unmarshal(normEditsIn, &editsMap); err != nil {
		t.Fatalf("unmarshal normEditsIn: %v", err)
	}
	editsArr, _ := editsMap["edits"].([]any)
	firstEdit, _ := editsArr[0].(map[string]any)
	if editsMap["file_path"] != "a.go" || editsMap["query"] != "foo" || editsMap["directory"] != "src" ||
		firstEdit["old_string"] != "x" || firstEdit["new_string"] != "y" {
		t.Fatalf("unexpected aliased multi-edit input: %s", string(normEditsIn))
	}

	askPermIn, _ := NormalizeAntigravityToolUpdate(
		json.RawMessage(`{"Action":"exec","Target":"rm -rf","Reason":"cleanup"}`),
		nil,
	)
	if !strings.Contains(string(askPermIn), `"Target":"rm -rf"`) {
		t.Fatalf("non-edit tool must keep Target key: %s", string(askPermIn))
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

	var setModels []string
	var setModelMu sync.Mutex
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/resume":
				_ = srv.Notify("session/update", map[string]any{
					"sessionId": "s-load",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "historical replay leak"},
					},
				})
				_ = srv.Notify("session/update", map[string]any{
					"sessionId": "s-load",
					"update": map[string]any{
						"sessionUpdate": "tool_call",
						"toolCallId":    "replay-tc",
						"name":          "read_file",
					},
				})
				return map[string]any{
					"sessionId": "s-load",
					"models": map[string]any{
						"currentModelId": "gemini-3-pro:high",
						"availableModels": []map[string]any{
							{"modelId": "gemini-3-pro:low", "name": "Gemini 3 Pro (Low)"},
							{"modelId": "gemini-3-pro:high", "name": "Gemini 3 Pro (High)"},
							{"modelId": "claude-opus-medium", "name": "Claude Opus (Medium)"},
							{"modelId": "claude-opus-high", "name": "Claude Opus (High)"},
						},
					},
				}, nil
			case "session/set_model":
				var p struct {
					ModelID string `json:"modelId"`
				}
				_ = json.Unmarshal(params, &p)
				setModelMu.Lock()
				setModels = append(setModels, p.ModelID)
				setModelMu.Unlock()
				return map[string]any{}, nil
			case "session/prompt":
				return map[string]any{"stopReason": "end_turn"}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	var evMu sync.Mutex
	var events []adapters.SessionEvent
	evCh := make(chan adapters.SessionEvent, 32)
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD:       t.TempDir(),
		SessionID: "s-load",
		OnEvent: func(ev adapters.SessionEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
			evCh <- ev
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream(resume): %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	evMu.Lock()
	if len(events) != 0 {
		t.Fatalf("session/resume replay notifications leaked into live stream: %+v", events)
	}
	evMu.Unlock()

	if err := sess.SetModel(ctx, "gemini-3-pro", "low"); err != nil {
		t.Fatalf("SetModel(colon): %v", err)
	}
	if err := sess.SetModel(ctx, "claude-opus", "high"); err != nil {
		t.Fatalf("SetModel(hyphen): %v", err)
	}
	if err := sess.Send(ctx, adapters.PromptRequest{Text: "hi", Model: "gemini-3-pro", Effort: "high"}); err != nil {
		t.Fatalf("Send(with model+effort): %v", err)
	}
	setModelMu.Lock()
	gotSetModels := append([]string(nil), setModels...)
	setModelMu.Unlock()
	wantSetModels := []string{"gemini-3-pro:low", "claude-opus-high", "gemini-3-pro:high"}
	if !slices.Equal(gotSetModels, wantSetModels) {
		t.Fatalf("session/set_model wire IDs = %v, want %v", gotSetModels, wantSetModels)
	}

	drainEvents := func(want int) []adapters.SessionEvent {
		t.Helper()
		var out []adapters.SessionEvent
		deadline := time.After(2 * time.Second)
		for len(out) < want {
			select {
			case ev := <-evCh:
				out = append(out, ev)
			case <-deadline:
				t.Fatalf("timed out waiting for %d events, got %d (%+v)", want, len(out), out)
			}
		}
		return out
	}
	_ = drainEvents(2)

	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"_meta":     map[string]any{"isReplay": true},
		"update": map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "meta replay ignored"},
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "tc-edit",
			"name":          "edit_file",
			"kind":          "edit",
			"status":        "in_progress",
			"title":         "edit_file note.md",
			"rawInput":      map[string]any{"Path": `D:\repo\note.md`, "Target": "a\nb", "Replacement": "a\nc\nd"},
			"locations":     []map[string]any{{"path": `D:\repo\note.md`, "line": 4}},
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "tc-edit",
			"name":          "edit_file",
			"kind":          "edit",
			"status":        "completed",
			"content": []map[string]any{
				{"type": "diff", "path": `D:\repo\note.md`, "oldText": "a\nb\n", "newText": "a\nc\nd\n"},
				{"type": "content", "content": map[string]any{"type": "text", "text": "Edited note.md"}},
			},
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "tc-cmd",
			"name":          "run_command",
			"kind":          "execute",
			"status":        "in_progress",
			"title":         "go test ./...",
			"rawInput":      map[string]any{"CommandLine": "go test ./..."},
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "tc-cmd",
			"name":          "run_command",
			"kind":          "execute",
			"status":        "failed",
			"rawOutput":     map[string]any{"combinedOutput": "FAIL", "exitCode": 2},
			"content":       []map[string]any{{"type": "content", "content": map[string]any{"type": "text", "text": "FAIL"}}},
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "usage_update",
			"used":          42000,
			"size":          1048576,
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "usage_update",
			"usage":         map[string]any{"inputTokens": 100, "outputTokens": 50, "totalTokens": 150},
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "plan",
			"entries":       []map[string]any{{"content": "Fix parser", "status": "in_progress", "priority": "high"}},
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "compaction_update",
			"compactionId":  "cmp-1",
			"status":        "completed",
			"summary":       "Context compacted",
		},
	})

	got := drainEvents(8)
	if got[0].Kind != adapters.EventToolStart || got[0].ToolName != "edit_file" || got[0].FilePath != `D:\repo\note.md` {
		t.Fatalf("unexpected edit start event: %+v", got[0])
	}
	if got[1].Kind != adapters.EventToolEnd || got[1].IsError || got[1].FilePath != `D:\repo\note.md` ||
		got[1].Added != 2 || got[1].Removed != 1 || !strings.Contains(got[1].DiffPatch, "@@ -1,2 +1,3 @@") ||
		got[1].Delta != "Edited note.md" {
		t.Fatalf("unexpected edit end event: %+v", got[1])
	}
	if got[2].Kind != adapters.EventToolStart || got[2].ToolName != "run_command" {
		t.Fatalf("run_command tool name must not be clobbered to execute: %+v", got[2])
	}
	if got[3].Kind != adapters.EventToolEnd || !got[3].IsError || got[3].ToolName != "run_command" ||
		got[3].ExitCode == nil || *got[3].ExitCode != 2 {
		t.Fatalf("failed run_command must emit EventToolEnd with IsError and ExitCode=2: %+v", got[3])
	}
	if got[4].Kind != adapters.EventUsage || got[4].Usage == nil ||
		got[4].Usage.TotalTokens != 42000 || got[4].Usage.ContextWindow != adapters.AntigravityAutoCompactContextWindow {
		t.Fatalf("unexpected top-level {used,size} usage event: %+v", got[4])
	}
	if got[5].Kind != adapters.EventUsage || got[5].Usage == nil ||
		got[5].Usage.InputTokens != 100 || got[5].Usage.OutputTokens != 50 || got[5].Usage.TotalTokens != 150 {
		t.Fatalf("unexpected nested usage event: %+v", got[5])
	}
	if got[6].Kind != adapters.EventPlan || len(got[6].Plan) != 1 ||
		got[6].Plan[0].Content != "Fix parser" || got[6].Plan[0].Status != "in_progress" {
		t.Fatalf("unexpected plan event: %+v", got[6])
	}
	if got[7].Kind != adapters.EventCompaction || got[7].ItemID != "cmp-1" || got[7].Detail != "Context compacted" {
		t.Fatalf("unexpected compaction event: %+v", got[7])
	}

	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "tc-modeb",
			"name":          "edit_file",
			"kind":          "edit",
			"status":        "in_progress",
			"rawInput":      map[string]any{"Path": `D:\repo\b.go`, "Edits": []map[string]any{{"Target": "foo", "Replacement": "bar"}}},
		},
	})
	_ = srv.Notify("session/update", map[string]any{
		"sessionId": "s-load",
		"update": map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "tc-modeb",
			"status":        "cancelled",
			"rawOutput":     map[string]any{"output": "aborted"},
		},
	})
	modeB := drainEvents(2)
	if modeB[1].Kind != adapters.EventToolEnd || modeB[1].IsError || modeB[1].ToolName != "edit_file" ||
		modeB[1].FilePath != `D:\repo\b.go` || modeB[1].Added != 1 || modeB[1].Removed != 1 ||
		!strings.Contains(modeB[1].DiffPatch, "-foo\n+bar") {
		t.Fatalf("mode B rawInput diff fallback / cancelled status mismatch: %+v", modeB[1])
	}

	wantNorm := `C:/Users/Alice/.gemini/antigravity-cli/brain/id/plan.json`
	if got := normalizeACPFilePath("/" + wantNorm); got != wantNorm {
		t.Fatalf("normalizeACPFilePath = %q, want %q", got, wantNorm)
	}
	diffPath, diffPatch, add, rem := buildDiffFromACPBlocks([]acpDiffContent{{
		Path:    "/" + wantNorm,
		NewText: "{\"goal\":true}\n",
	}})
	if diffPath != wantNorm || add != 1 || rem != 0 || !strings.Contains(diffPatch, "+++ b/"+wantNorm) {
		t.Fatalf("unexpected normalized ACP diff: path=%q add=%d rem=%d patch=%q", diffPath, add, rem, diffPatch)
	}

	var oldBig, newBig strings.Builder
	for i := 1; i <= 900; i++ {
		fmt.Fprintf(&oldBig, "line-%04d\n", i)
		switch i {
		case 20:
			fmt.Fprintf(&newBig, "line-%04d\ninserted-near-top\n", i)
		case 860:
			fmt.Fprintf(&newBig, "line-%04d-edited\n", i)
		default:
			fmt.Fprintf(&newBig, "line-%04d\n", i)
		}
	}
	multiPatch, multiAdd, multiRem := buildUnifiedDiff("pkg/virtual.go", oldBig.String(), newBig.String(), false)
	if multiAdd != 2 || multiRem != 1 || strings.Count(multiPatch, "@@ ") != 2 ||
		!strings.Contains(multiPatch, "+inserted-near-top") ||
		!strings.Contains(multiPatch, "-line-0860\n+line-0860-edited") {
		t.Fatalf("multi-site big-file diff mismatch: add=%d rem=%d patch=%q", multiAdd, multiRem, multiPatch)
	}

	probeRes, err := finalizeACPProbeResult(spec, []RawModelEntry{
		{ID: "gemini-3-pro:low", Name: "Gemini 3 Pro (Low)"},
		{ID: "gemini-3-pro:high", Name: "Gemini 3 Pro (High)"},
	}, "gemini-3-pro:high")
	if err != nil || probeRes.DefaultModel != "gemini-3-pro" || len(probeRes.Models) != 1 ||
		probeRes.Models[0].DefaultEffort != "high" {
		t.Fatalf("finalizeACPProbeResult must set DefaultEffort=high, got %+v err=%v", probeRes, err)
	}
}

func TestACPSessionResumeRestoreFailureClassification(t *testing.T) {
	ctx := context.Background()
	spec, ok := LookupSpec("antigravity")
	if !ok {
		t.Fatal("antigravity spec missing")
	}

	cases := []struct {
		name        string
		rpcErr      *jsonlrpc.RPCError
		wantRestore bool
		wantAuth    bool
	}{
		{
			name: "missing_or_unreadable_session",
			rpcErr: &jsonlrpc.RPCError{
				Code:    -32603,
				Message: "Failed to read session 9e67481f-8c81-4111-b13f-06f33edb5f8c; retry, or load it with session/load",
			},
			wantRestore: true,
		},
		{
			name:        "not_found",
			rpcErr:      &jsonlrpc.RPCError{Code: -32002, Message: "Conversation not found"},
			wantRestore: true,
		},
		{
			name:        "auth_required_never_replaces",
			rpcErr:      &jsonlrpc.RPCError{Code: CodeAuthRequired, Message: "login required"},
			wantRestore: false,
			wantAuth:    true,
		},
		{
			name: "temporary_server_unavailable_never_replaces",
			rpcErr: &jsonlrpc.RPCError{
				Code:    -32603,
				Message: "backend unavailable",
				Data:    json.RawMessage(`{"errorName":"ServerUnavailable"}`),
			},
			wantRestore: false,
		},
		{
			name:        "session_busy_never_replaces",
			rpcErr:      &jsonlrpc.RPCError{Code: -32603, Message: "session_busy"},
			wantRestore: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c2sR, c2sW := io.Pipe()
			s2cR, s2cW := io.Pipe()
			srv := jsonlrpc.NewPeer(c2sR, s2cW, jsonlrpc.StreamCloser(c2sR, s2cW), jsonlrpc.Config{
				OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
					switch method {
					case "initialize":
						return map[string]any{
							"protocolVersion": 1,
							"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
						}, nil
					case "session/resume":
						return nil, tc.rpcErr
					default:
						return map[string]any{}, nil
					}
				},
			})
			defer func() { _ = srv.Close() }()

			_, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
				CWD:       t.TempDir(),
				SessionID: "9e67481f-8c81-4111-b13f-06f33edb5f8c",
			}, "")
			if err == nil {
				t.Fatal("expected resume error, got nil")
			}
			if got := errors.Is(err, adapters.ErrSessionRestoreFailed); got != tc.wantRestore {
				t.Fatalf("errors.Is(ErrSessionRestoreFailed) = %v, want %v (err=%v)", got, tc.wantRestore, err)
			}
			if tc.wantAuth && !errors.Is(err, ErrAuthRequired) {
				t.Fatalf("expected ErrAuthRequired, got %v", err)
			}
		})
	}
}

func TestACPMidTurnSteerWaitsForLastInFlightPrompt(t *testing.T) {
	ctx := context.Background()
	spec, ok := LookupSpec("antigravity")
	if !ok {
		t.Fatal("missing antigravity spec")
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

	prompt1Entered := make(chan struct{})
	prompt1Release := make(chan struct{})
	prompt2Entered := make(chan struct{})
	prompt2Release := make(chan struct{})
	var promptCalls atomic.Int32
	srv := jsonlrpc.NewPeer(c2sR, s2cW, jsonlrpc.StreamCloser(c2sR, s2cW), jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/new":
				return map[string]any{"sessionId": "agy-steer-1"}, nil
			case "session/prompt":
				if promptCalls.Add(1) == 1 {
					close(prompt1Entered)
					<-prompt1Release
					return map[string]any{"stopReason": "end_turn"}, nil
				}
				close(prompt2Entered)
				<-prompt2Release
				return map[string]any{"stopReason": "end_turn"}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	var startedCount, completedCount atomic.Int32
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD: t.TempDir(),
		OnEvent: func(ev adapters.SessionEvent) {
			switch ev.Kind {
			case adapters.EventTurnStarted:
				startedCount.Add(1)
			case adapters.EventTurnCompleted:
				completedCount.Add(1)
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	err1 := make(chan error, 1)
	go func() { err1 <- sess.Send(ctx, adapters.PromptRequest{Text: "first"}) }()
	<-prompt1Entered

	err2 := make(chan error, 1)
	go func() { err2 <- sess.Send(ctx, adapters.PromptRequest{Text: "steer", Steer: true}) }()
	<-prompt2Entered

	close(prompt1Release)
	if err := <-err1; err != nil {
		t.Fatalf("prompt 1 err: %v", err)
	}
	if completedCount.Load() != 0 {
		t.Fatalf("EventTurnCompleted fired prematurely while steer prompt still in flight: count=%d", completedCount.Load())
	}

	close(prompt2Release)
	if err := <-err2; err != nil {
		t.Fatalf("prompt 2 err: %v", err)
	}
	if startedCount.Load() != 1 || completedCount.Load() != 1 {
		t.Fatalf("expected 1 start + 1 completion across steered turn, got start=%d complete=%d",
			startedCount.Load(), completedCount.Load())
	}
}

func TestACPSteerErrorCancelOverrideAndToolReplaceOutput(t *testing.T) {
	ctx := context.Background()
	spec, ok := LookupSpec("gemini")
	if !ok {
		t.Fatal("gemini spec missing")
	}

	t.Run("steer_error_after_primary_completes_emits_turn_completed", func(t *testing.T) {
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		var promptNum atomic.Int32
		p1Entered := make(chan struct{})
		p1Release := make(chan struct{})
		p2Entered := make(chan struct{})
		p2Release := make(chan struct{})

		srv := jsonlrpc.NewPeer(c2sR, s2cW, jsonlrpc.StreamCloser(c2sR, s2cW), jsonlrpc.Config{
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case "initialize":
					return map[string]any{"protocolVersion": 1}, nil
				case "session/new":
					return map[string]any{"sessionId": "s-steer-err"}, nil
				case "session/prompt":
					if promptNum.Add(1) == 1 {
						close(p1Entered)
						<-p1Release
						return map[string]any{"stopReason": "end_turn"}, nil
					}
					close(p2Entered)
					<-p2Release
					return nil, &jsonlrpc.RPCError{Code: -32001, Message: "steer rejected"}
				default:
					return map[string]any{}, nil
				}
			},
		})
		defer func() { _ = srv.Close() }()

		var evMu sync.Mutex
		var completed []string
		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
			CWD: t.TempDir(),
			OnEvent: func(ev adapters.SessionEvent) {
				if ev.Kind == adapters.EventTurnCompleted {
					evMu.Lock()
					completed = append(completed, ev.StopReason)
					evMu.Unlock()
				}
			},
		}, "")
		if err != nil {
			t.Fatalf("OpenWithStream: %v", err)
		}
		defer func() { _ = sess.Close(ctx) }()

		done1 := make(chan error, 1)
		go func() { done1 <- sess.Send(ctx, adapters.PromptRequest{Text: "first"}) }()
		<-p1Entered
		done2 := make(chan error, 1)
		go func() { done2 <- sess.Send(ctx, adapters.PromptRequest{Text: "steer", Steer: true}) }()
		<-p2Entered
		close(p1Release)
		if err := <-done1; err != nil {
			t.Fatalf("primary Send err: %v", err)
		}
		close(p2Release)
		if err := <-done2; err == nil {
			t.Fatal("expected steer RPC error")
		}
		evMu.Lock()
		defer evMu.Unlock()
		if !slices.Equal(completed, []string{"end_turn"}) {
			t.Fatalf("completed StopReasons = %v, want [end_turn]", completed)
		}
	})

	t.Run("primary_cancelled_does_not_override_steer_success_and_tool_replace", func(t *testing.T) {
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		var promptNum atomic.Int32
		p1Entered := make(chan struct{})
		p1Release := make(chan struct{})
		p2Done := make(chan struct{})

		srv := jsonlrpc.NewPeer(c2sR, s2cW, jsonlrpc.StreamCloser(c2sR, s2cW), jsonlrpc.Config{
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case "initialize":
					return map[string]any{"protocolVersion": 1}, nil
				case "session/new":
					return map[string]any{"sessionId": "s-steer-ok"}, nil
				case "session/prompt":
					if promptNum.Add(1) == 1 {
						close(p1Entered)
						<-p1Release
						return map[string]any{"stopReason": "cancelled"}, nil
					}
					close(p2Done)
					return map[string]any{"stopReason": "end_turn"}, nil
				default:
					return map[string]any{}, nil
				}
			},
		})
		defer func() { _ = srv.Close() }()

		var evMu sync.Mutex
		var completed []string
		var toolEvents []adapters.SessionEvent
		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
			CWD: t.TempDir(),
			OnEvent: func(ev adapters.SessionEvent) {
				evMu.Lock()
				if ev.Kind == adapters.EventTurnCompleted {
					completed = append(completed, ev.StopReason)
				}
				if ev.ItemID == "tc-rep" {
					toolEvents = append(toolEvents, ev)
				}
				evMu.Unlock()
			},
		}, "")
		if err != nil {
			t.Fatalf("OpenWithStream: %v", err)
		}
		defer func() { _ = sess.Close(ctx) }()

		_ = srv.Notify("session/update", map[string]any{
			"sessionId": "s-steer-ok",
			"update": map[string]any{
				"sessionUpdate": "tool_call", "toolCallId": "tc-rep", "name": "bash", "status": "in_progress",
				"content": []map[string]any{{"type": "text", "text": "Progress 10%"}},
			},
		})
		_ = srv.Notify("session/update", map[string]any{
			"sessionId": "s-steer-ok",
			"update": map[string]any{
				"sessionUpdate": "tool_call_update", "toolCallId": "tc-rep", "status": "in_progress",
				"content": []map[string]any{{"type": "text", "text": "Progress 20%"}},
			},
		})

		done1 := make(chan error, 1)
		go func() { done1 <- sess.Send(ctx, adapters.PromptRequest{Text: "first"}) }()
		<-p1Entered
		if err := sess.Send(ctx, adapters.PromptRequest{Text: "steer", Steer: true}); err != nil {
			t.Fatalf("steer Send: %v", err)
		}
		<-p2Done
		close(p1Release)
		if err := <-done1; err != nil {
			t.Fatalf("primary Send: %v", err)
		}

		evMu.Lock()
		defer evMu.Unlock()
		if !slices.Equal(completed, []string{"end_turn"}) {
			t.Fatalf("completed StopReasons = %v, want [end_turn]", completed)
		}
		if len(toolEvents) < 2 || !toolEvents[1].ReplaceOutput || toolEvents[1].Delta != "Progress 20%" {
			t.Fatalf("expected ReplaceOutput=true on non-prefix ACP tool update, got %+v", toolEvents)
		}
	})

	t.Run("primary_rpc_error_while_steer_in_flight_does_not_fail_turn", func(t *testing.T) {
		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		var promptNum atomic.Int32
		p1Entered := make(chan struct{})
		p1Release := make(chan struct{})
		p2Entered := make(chan struct{})
		p2Release := make(chan struct{})

		srv := jsonlrpc.NewPeer(c2sR, s2cW, jsonlrpc.StreamCloser(c2sR, s2cW), jsonlrpc.Config{
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case "initialize":
					return map[string]any{"protocolVersion": 1}, nil
				case "session/new":
					return map[string]any{"sessionId": "s-steer-preempt"}, nil
				case "session/prompt":
					if promptNum.Add(1) == 1 {
						close(p1Entered)
						<-p1Release
						return nil, &jsonlrpc.RPCError{Code: -32800, Message: "preempted by steer"}
					}
					close(p2Entered)
					<-p2Release
					return map[string]any{"stopReason": "end_turn"}, nil
				default:
					return map[string]any{}, nil
				}
			},
		})
		defer func() { _ = srv.Close() }()

		var evMu sync.Mutex
		var completed []string
		var errEvents int
		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
			CWD: t.TempDir(),
			OnEvent: func(ev adapters.SessionEvent) {
				evMu.Lock()
				switch ev.Kind {
				case adapters.EventTurnCompleted:
					completed = append(completed, ev.StopReason)
				case adapters.EventError:
					errEvents++
				}
				evMu.Unlock()
			},
		}, "")
		if err != nil {
			t.Fatalf("OpenWithStream: %v", err)
		}
		defer func() { _ = sess.Close(ctx) }()

		done1 := make(chan error, 1)
		go func() { done1 <- sess.Send(ctx, adapters.PromptRequest{Text: "first"}) }()
		<-p1Entered
		done2 := make(chan error, 1)
		go func() { done2 <- sess.Send(ctx, adapters.PromptRequest{Text: "steer", Steer: true}) }()
		<-p2Entered

		close(p1Release)
		if err := <-done1; err != nil {
			t.Fatalf("preempted primary Send returned error while steer in flight: %v", err)
		}
		close(p2Release)
		if err := <-done2; err != nil {
			t.Fatalf("steer Send: %v", err)
		}
		evMu.Lock()
		defer evMu.Unlock()
		if errEvents != 0 || !slices.Equal(completed, []string{"end_turn"}) {
			t.Fatalf("errEvents=%d completed=%v, want 0 and [end_turn]", errEvents, completed)
		}
	})
}

func TestACPProbeAndSetModelThoughtLevelConfigOption(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	spec, ok := LookupSpec("copilot")
	if !ok {
		t.Fatal("copilot spec missing")
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var cfgMu sync.Mutex
	var setConfigs []string
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "Copilot", "version": "1.1.0"}}, nil
			case "session/new":
				return map[string]any{
					"sessionId": "s-thought",
					"configOptions": []map[string]any{
						{
							"id":           "model",
							"category":     "model",
							"type":         "select",
							"currentValue": "gpt-5.4",
							"options": []map[string]any{
								{"value": "gpt-5.4", "name": "GPT-5.4"},
								{"value": "claude-opus", "name": "Claude Opus"},
							},
						},
						{
							"id":           "thinking_toggle",
							"category":     "thought_level",
							"type":         "select",
							"currentValue": "on",
							"options": []map[string]any{
								{"value": "off", "name": "Off"},
								{"value": "on", "name": "On"},
							},
						},
						{
							"id":           "thought_level",
							"category":     "thought_level",
							"type":         "select",
							"currentValue": "high",
							"options": []map[string]any{
								{"value": "low", "name": "Low"},
								{"value": "high", "name": "High"},
								{"value": "max", "name": "Max"},
							},
						},
					},
				}, nil
			case "session/set_config_option":
				var p struct {
					ConfigID string `json:"configId"`
					Value    string `json:"value"`
				}
				_ = json.Unmarshal(params, &p)
				cfgMu.Lock()
				setConfigs = append(setConfigs, p.ConfigID+"="+p.Value)
				cfgMu.Unlock()
				return map[string]any{}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	probePeer := jsonlrpc.NewPeer(s2cR, c2sW, pipeCloser{r: s2cR, w: c2sW}, jsonlrpc.Config{})
	probeRes, err := ProbeWithPeer(ctx, probePeer, spec, t.TempDir())
	if err != nil {
		t.Fatalf("ProbeWithPeer: %v", err)
	}
	if probeRes.DefaultModel != "gpt-5.4" || len(probeRes.Models) != 2 {
		t.Fatalf("unexpected ACP probe models: %+v", probeRes)
	}
	if !slices.Equal(probeRes.Models[0].Efforts, []string{"low", "high", "max"}) || probeRes.Models[0].DefaultEffort != "high" {
		t.Fatalf("ACP thought_level efforts=%v default=%q, want [low high max] / high",
			probeRes.Models[0].Efforts, probeRes.Models[0].DefaultEffort)
	}
	_ = probePeer.Close()

	c2sR2, c2sW2 := io.Pipe()
	s2cR2, s2cW2 := io.Pipe()
	srv2 := jsonlrpc.NewPeer(c2sR2, s2cW2, pipeCloser{r: c2sR2, w: s2cW2}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{"protocolVersion": 1}, nil
			case "session/new":
				return map[string]any{
					"sessionId": "s-thought-2",
					"models": map[string]any{
						"currentModelId":  "gpt-5.4",
						"availableModels": []map[string]any{{"modelId": "gpt-5.4", "name": "GPT-5.4"}},
					},
					"configOptions": []map[string]any{
						{
							"id":           "thought_level",
							"category":     "thought_level",
							"type":         "select",
							"currentValue": "high",
							"options": []map[string]any{
								{"value": "low", "name": "Low"},
								{"value": "high", "name": "High"},
								{"value": "max", "name": "Max"},
							},
						},
					},
				}, nil
			case "session/set_config_option":
				var p struct {
					ConfigID string `json:"configId"`
					Value    string `json:"value"`
				}
				_ = json.Unmarshal(params, &p)
				cfgMu.Lock()
				setConfigs = append(setConfigs, p.ConfigID+"="+p.Value)
				cfgMu.Unlock()
				return map[string]any{}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv2.Close() }()

	sess, err := OpenWithStream(ctx, s2cR2, c2sW2, nil, spec, adapters.SessionConfig{
		CWD:    t.TempDir(),
		Effort: "max",
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()
	if err := sess.SetModel(ctx, "", "low"); err != nil {
		t.Fatalf("SetModel(effort only): %v", err)
	}
	cfgMu.Lock()
	got := append([]string(nil), setConfigs...)
	cfgMu.Unlock()
	if !slices.Equal(got, []string{"thought_level=max", "thought_level=low"}) {
		t.Fatalf("session/set_config_option calls = %v, want [thought_level=max thought_level=low]", got)
	}
}

func TestACPAvailableCommandsUpdateFiltersWithheldEvenWhileLoading(t *testing.T) {
	spec, ok := LookupSpec("antigravity")
	if !ok {
		t.Fatal("missing antigravity spec")
	}
	var gotEvs []adapters.SessionEvent
	s := &Session{
		spec:      spec,
		sessionID: "acp-cmd-1",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				gotEvs = append(gotEvs, ev)
			},
		},
	}
	s.loading.Store(true)
	params := json.RawMessage(`{
		"sessionId":"acp-cmd-1",
		"update":{
			"sessionUpdate":"available_commands_update",
			"availableCommands":[
				{"name":"compact","description":"Compact context","input":{"hint":"[instructions]"}},
				{"name":"logout","description":"Sign out"},
				{"name":"/review","description":"Review diff"}
			]
		}
	}`)
	s.handleNotification("session/update", params)

	cmds, err := s.ListCommands(context.Background())
	if err != nil || len(cmds) != 2 {
		t.Fatalf("ListCommands = %+v, err=%v (want compact + review, logout withheld)", cmds, err)
	}
	if cmds[0].Name != "compact" || cmds[0].ArgumentHint != "[instructions]" || cmds[1].Name != "review" {
		t.Fatalf("unexpected commands: %+v", cmds)
	}
	if len(gotEvs) != 1 || gotEvs[0].Kind != adapters.EventCommands || len(gotEvs[0].Commands) != 2 {
		t.Fatalf("expected EventCommands with 2 commands, got %+v", gotEvs)
	}
}

func TestACPSubagentTailerParsesLocalTranscriptJSONL(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "transcript.jsonl")
	lines := strings.Join([]string{
		`{"type":"thinking","id":"th1","text":"Tracing call path"}`,
		`{"type":"tool_call","id":"tc1","tool_name":"read_file","input":{"path":"a.go"}}`,
		`{"type":"tool_result","id":"tc1","tool_name":"read_file","output":"ok"}`,
		`{"type":"assistant_message","role":"assistant","id":"m1","text":"Found root cause."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(lines), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var mu sync.Mutex
	var events []adapters.SessionEvent
	tailer := newACPSubagentTailer("", func() string { return "acp-1" }, func(ev adapters.SessionEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	defer tailer.stopAll()

	rawOut, _ := json.Marshal(map[string]any{"transcriptPath": logPath})
	tailer.observeTool("call-sub-1", "invoke_subagent", rawOut)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n >= 4 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 4 {
		t.Fatalf("expected 4 ACP subagent events, got %d: %+v", len(events), events)
	}
	for _, ev := range events {
		if ev.ProducerAgentID != "call-sub-1" {
			t.Fatalf("unexpected ProducerAgentID %q", ev.ProducerAgentID)
		}
	}
	if events[0].Kind != adapters.EventThinkingDelta || events[1].Kind != adapters.EventToolStart ||
		events[2].Kind != adapters.EventToolEnd || events[3].Kind != adapters.EventTextDelta {
		t.Fatalf("unexpected event kinds: %+v", events)
	}
}

func TestAntigravityCommandModelsProbeLockAndSkippedColdCommandProbe(t *testing.T) {
	tsv := strings.Join([]string{
		"Fetching available models...",
		"gemini-4-neon-high\tGemini Neon (High)",
		"gemini-4-neon-xhigh\tGemini Neon (XHigh)",
		"gemini-4-neon-low\tGemini Neon (Low)",
		"gemini-pro-orchestrator-neon\tOrchestrator (Neon)",
		"claude-sonnet-5-5-medium\tClaude Sonnet 5.5 (Medium)",
		"claude-sonnet-5-5-high\tClaude Sonnet 5.5 (High)",
	}, "\n")
	parsed, err := ParseCommandModelListing("antigravity", tsv)
	if err != nil {
		t.Fatalf("ParseCommandModelListing(antigravity): %v", err)
	}
	if len(parsed.Models) != 3 {
		t.Fatalf("expected 3 folded Antigravity models, got %d: %+v", len(parsed.Models), parsed.Models)
	}
	if parsed.Models[0].ID != "gemini-4-neon" || parsed.Models[0].DisplayName != "Gemini Neon" ||
		!slices.Equal(parsed.Models[0].Efforts, []string{"low", "high", "xhigh"}) {
		t.Fatalf("unexpected neon entry: %+v", parsed.Models[0])
	}
	if parsed.Models[1].ID != "gemini-pro-orchestrator-neon" || parsed.Models[1].DisplayName != "Orchestrator (Neon)" {
		t.Fatalf("unexpected orchestrator entry: %+v", parsed.Models[1])
	}
	if parsed.Models[2].ID != "claude-sonnet-5-5" || !slices.Equal(parsed.Models[2].Efforts, []string{"medium", "high"}) {
		t.Fatalf("unexpected claude entry: %+v", parsed.Models[2])
	}

	dir := t.TempDir()
	var okCmd, signedOutCmd string
	if runtime.GOOS == "windows" {
		okCmd = filepath.Join(dir, "fake-agy-ok.cmd")
		okScript := "@echo off\r\necho Fetching available models... 1>&2\r\n" +
			"echo gemini-4-neon-low\tGemini Neon (Low)\r\necho gemini-4-neon-high\tGemini Neon (High)\r\n"
		if err := os.WriteFile(okCmd, []byte(okScript), 0o600); err != nil {
			t.Fatal(err)
		}
		signedOutCmd = filepath.Join(dir, "fake-agy-auth.cmd")
		authScript := "@echo off\r\necho Not signed in. Run agy login. 1>&2\r\nexit /b 1\r\n"
		if err := os.WriteFile(signedOutCmd, []byte(authScript), 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		okCmd = filepath.Join(dir, "fake-agy-ok.sh")
		okScript := "#!/bin/sh\necho 'Fetching available models...' >&2\n" +
			"printf 'gemini-4-neon-low\\tGemini Neon (Low)\\ngemini-4-neon-high\\tGemini Neon (High)\\n'\n"
		if err := os.WriteFile(okCmd, []byte(okScript), 0o700); err != nil {
			t.Fatal(err)
		}
		signedOutCmd = filepath.Join(dir, "fake-agy-auth.sh")
		authScript := "#!/bin/sh\necho 'Not signed in. Run agy login.' >&2\nexit 1\n"
		if err := os.WriteFile(signedOutCmd, []byte(authScript), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	res, err := (&Adapter{Agent: "antigravity", Command: okCmd}).ProbeModels(context.Background(), catalog.Scope{})
	if err != nil || len(res.Models) != 1 || res.Models[0].ID != "gemini-4-neon" {
		t.Fatalf("antigravity command ProbeModels = (%+v, %v)", res, err)
	}
	unavailRes, unavailErr := (&Adapter{Agent: "antigravity", Command: signedOutCmd}).ProbeModels(context.Background(), catalog.Scope{})
	if !errors.Is(unavailErr, catalog.ErrProbeUnavailable) || unavailRes.UnavailableReason != "signedOut" {
		t.Fatalf("signed-out agy models must return ErrProbeUnavailable(signedOut), got (%+v, %v)", unavailRes, unavailErr)
	}

	cmds, err := (&Adapter{Agent: "antigravity", Command: "definitely-nonexistent-agy-binary"}).ProbeCommands(
		context.Background(), adapters.CommandScope{CWD: dir},
	)
	if err != nil || len(cmds) != 0 {
		t.Fatalf("antigravity ProbeCommands must skip cold process launch, got (%+v, %v)", cmds, err)
	}

	lockHome := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	secondEntered := make(chan struct{})
	go func() {
		_ = WithAntigravityHomeLock(lockHome, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	go func() {
		_ = WithAntigravityHomeLock(lockHome, func() error {
			close(secondEntered)
			return nil
		})
	}()
	select {
	case <-secondEntered:
		t.Fatal("WithAntigravityHomeLock failed to serialize concurrent callers on same home")
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	select {
	case <-secondEntered:
	case <-time.After(time.Second):
		t.Fatal("second WithAntigravityHomeLock did not unblock after release")
	}
}

func TestPrepareInstructionLaunchForWSL(t *testing.T) {
	for _, tc := range []struct {
		host   string
		distro string
		want   string
	}{
		{`C:\Users\u\Temp\inst\instructions.md`, "Ubuntu", "/mnt/c/Users/u/Temp/inst/instructions.md"},
		{`D:/work/foo/bar.md`, "Ubuntu", "/mnt/d/work/foo/bar.md"},
		{`\\?\D:\work\baz.md`, "Ubuntu", "/mnt/d/work/baz.md"},
		{`\\wsl.localhost\Ubuntu\tmp\x.md`, "Ubuntu", "/tmp/x.md"},
		{"/tmp/already.md", "Ubuntu", "/tmp/already.md"},
		{`C:\Users\u\keep.md`, "", `C:\Users\u\keep.md`},
	} {
		if got := wspath.ToWSLGuestPath(tc.host, tc.distro); got != tc.want {
			t.Errorf("ToWSLGuestPath(%q, %q) = %q, want %q", tc.host, tc.distro, got, tc.want)
		}
	}

	scratch := t.TempDir()
	checkGuestPath := func(label, p string) {
		t.Helper()
		if !strings.HasPrefix(p, "/") {
			t.Fatalf("%s guest path %q must be POSIX", label, p)
		}
		if runtime.GOOS == "windows" && !strings.HasPrefix(p, "/mnt/") {
			t.Fatalf("%s guest path %q must be translated to /mnt/<drive>/... on Windows", label, p)
		}
		if strings.Contains(p, `\`) {
			t.Fatalf("%s guest path %q must not contain backslashes", label, p)
		}
	}

	ompSpec, _ := LookupSpec("omp")
	ompLaunch, err := PrepareInstructionLaunchForWSL(ompSpec, scratch, "/home/alice/repo", "omp wsl rules", nil, "Ubuntu")
	if err != nil || len(ompLaunch.Args) != 1 || !strings.HasPrefix(ompLaunch.Args[0], "--append-system-prompt=") {
		t.Fatalf("omp WSL launch = (%+v, %v)", ompLaunch, err)
	}
	checkGuestPath("omp", strings.TrimPrefix(ompLaunch.Args[0], "--append-system-prompt="))
	ompLaunch.Release()

	droidSpec, _ := LookupSpec("droid")
	droidLaunch, err := PrepareInstructionLaunchForWSL(droidSpec, scratch, "/home/alice/repo", "droid wsl rules", nil, "Ubuntu")
	if err != nil || len(droidLaunch.Args) != 2 || droidLaunch.Args[0] != "--append-system-prompt-file" {
		t.Fatalf("droid WSL launch = (%+v, %v)", droidLaunch, err)
	}
	checkGuestPath("droid", droidLaunch.Args[1])
	droidLaunch.Release()

	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"instructions":["C:\\host-only.md"]}`)
	ocSpec, _ := LookupSpec("opencode")
	ocLaunch, err := PrepareInstructionLaunchForWSL(ocSpec, scratch, "/home/alice/repo", "oc wsl rules", nil, "Ubuntu")
	if err != nil {
		t.Fatalf("opencode WSL launch: %v", err)
	}
	var ocDoc struct {
		Instructions []string `json:"instructions"`
	}
	if err := json.Unmarshal([]byte(ocLaunch.Env["OPENCODE_CONFIG_CONTENT"]), &ocDoc); err != nil || len(ocDoc.Instructions) != 1 {
		t.Fatalf("opencode WSL config = %q err=%v", ocLaunch.Env["OPENCODE_CONFIG_CONTENT"], err)
	}
	checkGuestPath("opencode", ocDoc.Instructions[0])
	ocLaunch.Release()

	t.Setenv("COPILOT_CUSTOM_INSTRUCTIONS_DIRS", `C:\host-copilot`)
	copSpec, _ := LookupSpec("copilot")
	copLaunch, err := PrepareInstructionLaunchForWSL(copSpec, scratch, "/home/alice/repo", "cop wsl rules", nil, "Ubuntu")
	if err != nil {
		t.Fatalf("copilot WSL launch: %v", err)
	}
	checkGuestPath("copilot", copLaunch.Env["COPILOT_CUSTOM_INSTRUCTIONS_DIRS"])
	copLaunch.Release()

	dshSpec, _ := LookupSpec("dsh")
	dshLaunch, err := PrepareInstructionLaunchForWSL(dshSpec, scratch, "/home/alice/repo", "dsh wsl rules", nil, "Ubuntu")
	if err != nil || len(dshLaunch.Args) != 2 || dshLaunch.Args[0] != "--patch" {
		t.Fatalf("dsh WSL launch = (%+v, %v)", dshLaunch, err)
	}
	checkGuestPath("dsh patch arg", dshLaunch.Args[1])
	patchHost := filepath.Join(scratch, filepath.Base(filepath.Dir(dshLaunch.Args[1])), "neowarp-instructions.patch.json")
	patchRaw, err := os.ReadFile(patchHost)
	if err != nil {
		t.Fatalf("read dsh patch file: %v", err)
	}
	var patchDocs []struct {
		Insert []struct {
			Name string `json:"name"`
		} `json:"insert"`
	}
	if err := json.Unmarshal(patchRaw, &patchDocs); err != nil || len(patchDocs) != 1 || len(patchDocs[0].Insert) != 1 {
		t.Fatalf("unexpected dsh patch json: %s", string(patchRaw))
	}
	checkGuestPath("dsh plugin entry", patchDocs[0].Insert[0].Name)
	dshLaunch.Release()

	fakeWSLRoot := t.TempDir()
	prevWSLRootFn := acpWSLDistroRootFunc
	acpWSLDistroRootFunc = func(string) string { return fakeWSLRoot }
	t.Cleanup(func() { acpWSLDistroRootFunc = prevWSLRootFn })

	repoDir := filepath.Join(fakeWSLRoot, "home", "alice", "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	gemSpec, _ := LookupSpec("gemini")
	gemLaunch, err := PrepareInstructionLaunchForWSL(gemSpec, scratch, "/home/alice/repo", "gemini wsl rules", nil, "Ubuntu")
	if err != nil || gemLaunch.Env["GEMINI_CLI_TRUST_WORKSPACE"] != "true" {
		t.Fatalf("gemini WSL workspace launch = (%+v, %v)", gemLaunch, err)
	}
	gemRaw, err := os.ReadFile(filepath.Join(repoDir, "GEMINI.md"))
	if err != nil || !strings.Contains(string(gemRaw), "gemini wsl rules") {
		t.Fatalf("expected GEMINI.md in WSL repo, err=%v raw=%q", err, string(gemRaw))
	}

	curSpec, _ := LookupSpec("cursor")
	curLaunch, err := PrepareInstructionLaunchForWSL(curSpec, scratch, "/home/alice/repo", "cursor wsl rules", nil, "Ubuntu")
	if err != nil || curLaunch.Release == nil {
		t.Fatalf("cursor WSL around-session-open launch = (%+v, %v)", curLaunch, err)
	}
	curRule := filepath.Join(repoDir, ".cursor", "rules", "neowarp-opening.mdc")
	if _, err := os.Stat(curRule); err != nil {
		t.Fatalf("expected cursor WSL opening rule: %v", err)
	}
	curLaunch.Release()
	if _, err := os.Stat(curRule); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected cursor WSL opening rule removed on release: %v", err)
	}

	if runtime.GOOS == "windows" {
		mntHostDir := t.TempDir()
		mntPosix := wspath.ToWSLGuestPath(mntHostDir, "Ubuntu")
		if _, err := PrepareInstructionLaunchForWSL(gemSpec, scratch, mntPosix, "mnt wsl rules", nil, "Ubuntu"); err != nil {
			t.Fatalf("gemini WSL /mnt/<drive> workspace launch: %v", err)
		}
		if raw, err := os.ReadFile(filepath.Join(mntHostDir, "GEMINI.md")); err != nil || !strings.Contains(string(raw), "mnt wsl rules") {
			t.Fatalf("expected GEMINI.md in /mnt/<drive> repo, err=%v raw=%q", err, string(raw))
		}
	}

	if _, err := PrepareInstructionLaunchForWSL(gemSpec, scratch, "/home/alice/../etc", "bad", nil, "Ubuntu"); err == nil {
		t.Fatal("expected traversal WSL cwd to be rejected")
	}
	if _, err := PrepareInstructionLaunchForWSL(gemSpec, scratch, `\\wsl.localhost\Debian\home\alice\repo`, "bad", nil, "Ubuntu"); err == nil {
		t.Fatal("expected cross-distro WSL UNC cwd to be rejected")
	}
}

func TestACPSubagentTailerWSLPathTranslationAndGuards(t *testing.T) {
	if runtime.GOOS == "windows" {
		cases := []struct {
			raw    string
			distro string
			want   string
		}{
			{"file:///home/alice/.gemini/transcript.jsonl", "Ubuntu", `\\wsl.localhost\Ubuntu\home\alice\.gemini\transcript.jsonl`},
			{"file:///home/alice/my%20dir/100%2520.jsonl", "Ubuntu", `\\wsl.localhost\Ubuntu\home\alice\my dir\100%20.jsonl`},
			{"/home/alice/.gemini/transcript.jsonl", "Ubuntu", `\\wsl.localhost\Ubuntu\home\alice\.gemini\transcript.jsonl`},
			{"/mnt/d/work/transcript.jsonl", "Ubuntu", `D:\work\transcript.jsonl`},
			{"file://wsl.localhost/Ubuntu/home/alice/transcript.jsonl", "Ubuntu", `\\wsl.localhost\Ubuntu\home\alice\transcript.jsonl`},
			{"file:///home/alice/../etc/passwd", "Ubuntu", ""},
			{"/home/alice/../etc/passwd", "Ubuntu", ""},
			{"file://evil.example/home/alice/transcript.jsonl", "Ubuntu", ""},
			{`\\wsl.localhost\Debian\home\alice\transcript.jsonl`, "Ubuntu", ""},
		}
		for _, tc := range cases {
			if got := decodeLocalFileURI(tc.raw, tc.distro); got != tc.want {
				t.Errorf("decodeLocalFileURI(%q, %q) = %q, want %q", tc.raw, tc.distro, got, tc.want)
			}
		}
	}

	fakeWSLRoot := t.TempDir()
	prevWSLRootFn := acpWSLDistroRootFunc
	acpWSLDistroRootFunc = func(string) string { return fakeWSLRoot }
	t.Cleanup(func() { acpWSLDistroRootFunc = prevWSLRootFn })

	subDir := filepath.Join(fakeWSLRoot, "home", "alice", ".gemini")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(subDir, "transcript.jsonl")
	lines := strings.Join([]string{
		`{"type":"thinking","id":"th1","text":"WSL trace"}`,
		`{"type":"assistant_message","role":"assistant","id":"m1","text":"WSL answer"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(logFile, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, payload := range []map[string]any{
		{"logAbsoluteUri": "file:///home/alice/.gemini/transcript.jsonl"},
		{"transcriptPath": "/home/alice/.gemini/transcript.jsonl"},
	} {
		var mu sync.Mutex
		var events []adapters.SessionEvent
		tailer := newACPSubagentTailer("Ubuntu", func() string { return "acp-wsl" }, func(ev adapters.SessionEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		})
		rawOut, _ := json.Marshal(payload)
		tailer.observeTool("call-wsl-sub", "invoke_subagent", rawOut)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(events)
			mu.Unlock()
			if n >= 2 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		tailer.stopAll()

		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n != 2 {
			t.Fatalf("payload %v produced %d events, want 2", payload, n)
		}
	}

	linkPath := filepath.Join(subDir, "link.jsonl")
	if err := os.Symlink(logFile, linkPath); err == nil {
		rawOut, _ := json.Marshal(map[string]any{"transcriptPath": "/home/alice/.gemini/link.jsonl"})
		if got := extractACPLogFilePath(rawOut, "Ubuntu"); got != "" {
			t.Fatalf("symlinked WSL transcript must be rejected, got %q", got)
		}
	}
}

func TestACPTurnCumulativeUsagePreservesContextAndCompactLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	spec, ok := LookupSpec("antigravity")
	if !ok {
		t.Fatal("LookupSpec(antigravity) missing")
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/new":
				return map[string]any{"sessionId": "agy-usage"}, nil
			case "session/prompt":
				var p struct {
					Prompt []struct {
						Text string `json:"text"`
					} `json:"prompt"`
				}
				_ = json.Unmarshal(params, &p)
				txt := ""
				if len(p.Prompt) > 0 {
					txt = p.Prompt[0].Text
				}
				if txt == "/compact" {
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": "agy-usage",
						"update": map[string]any{
							"sessionUpdate": "usage_update",
							"used":          110720,
							"size":          1048576,
						},
					})
					return map[string]any{
						"stopReason": "end_turn",
						"usage": map[string]any{
							"inputTokens":      3575,
							"cachedReadTokens": 101034,
							"outputTokens":     6111,
							"totalTokens":      110720,
						},
					}, nil
				}
				_ = srv.Notify("session/update", map[string]any{
					"sessionId": "agy-usage",
					"update": map[string]any{
						"sessionUpdate": "tool_call",
						"toolCallId":    "tc-1",
						"name":          "read_file",
						"status":        "completed",
					},
				})
				_ = srv.Notify("session/update", map[string]any{
					"sessionId": "agy-usage",
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          103549,
						"size":          1048576,
					},
				})
				return map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":      80749,
						"cachedReadTokens": 1063022,
						"outputTokens":     10157,
						"totalTokens":      1153928,
					},
				}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	var mu sync.Mutex
	var events []adapters.SessionEvent
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD:            t.TempDir(),
		PermissionMode: adapters.PermissionAsk,
		OnEvent: func(ev adapters.SessionEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if err := sess.Send(ctx, adapters.PromptRequest{Text: "audit hot update"}); err != nil {
		t.Fatalf("Send normal turn: %v", err)
	}

	mu.Lock()
	var turnUsages []*adapters.TokenUsage
	for _, ev := range events {
		if ev.Kind == adapters.EventUsage && ev.Usage != nil {
			turnUsages = append(turnUsages, ev.Usage)
		}
	}
	events = nil
	mu.Unlock()

	if len(turnUsages) != 2 {
		t.Fatalf("expected 2 usage events (mid-turn context + final billing), got %d: %+v", len(turnUsages), turnUsages)
	}
	if turnUsages[0].TotalTokens != 103549 ||
		turnUsages[0].ContextWindow != adapters.AntigravityAutoCompactContextWindow || turnUsages[0].PreserveContext {
		t.Fatalf("mid-turn usage_update mismatch: %+v", turnUsages[0])
	}
	final := turnUsages[1]
	if !final.TurnCumulative || !final.PreserveContext || final.TotalTokens != 0 ||
		final.InputTokens != 80749 || final.CacheReadTokens != 1063022 || final.OutputTokens != 10157 {
		t.Fatalf("final resp.Usage must preserve context and parse cachedReadTokens: %+v", final)
	}

	if err := sess.Send(ctx, adapters.PromptRequest{
		Text:  "/compact keep tests",
		Parts: []adapters.ContentPart{{Type: "text", Text: "context note"}},
	}); err != nil {
		t.Fatalf("Send /compact: %v", err)
	}

	mu.Lock()
	compactEvents := append([]adapters.SessionEvent(nil), events...)
	mu.Unlock()

	var sawStart, sawEnd bool
	var compDetail string
	var compUsage *adapters.TokenUsage
	for _, ev := range compactEvents {
		switch ev.Kind {
		case adapters.EventCompactionStart:
			sawStart = true
		case adapters.EventCompaction:
			sawEnd = true
			compDetail = ev.Detail
			compUsage = ev.Usage
		case adapters.EventUsage:
			t.Fatalf("antigravity /compact must not emit raw stale EventUsage separately: %+v", ev.Usage)
		}
	}
	if !sawStart || !sawEnd {
		t.Fatalf("ACP /compact must emit EventCompactionStart and EventCompaction: start=%v end=%v events=%+v",
			sawStart, sawEnd, compactEvents)
	}
	if compDetail != "Context compacted (103.5k tokens)" {
		t.Fatalf("antigravity /compact detail = %q, want pre-compaction count", compDetail)
	}
	if compUsage == nil || !compUsage.ResetContext || !compUsage.TurnCumulative || compUsage.TotalTokens != 0 ||
		compUsage.InputTokens != 3575 || compUsage.CacheReadTokens != 101034 || compUsage.OutputTokens != 6111 {
		t.Fatalf("stale compaction usage must reset TotalTokens while keeping billing tokens: %+v", compUsage)
	}
}

func TestACPInclusiveCacheZeroResetNonAgyCompactAndVerboseModelWindow(t *testing.T) {
	incl := buildUsageFromACP(acpUpdatePayload{
		Usage: &acpUsagePayload{
			InputTokens:       2453,
			OutputTokens:      4,
			TotalTokens:       2457,
			CachedReadTokens:  512,
			CachedWriteTokens: 32,
			ThoughtTokens:     3,
		},
	}, false)
	if incl == nil || incl.InputTokens != 1909 || incl.CacheReadTokens != 512 ||
		incl.CacheWriteTokens != 32 || incl.OutputTokens != 4 || incl.TotalTokens != 2457 {
		t.Fatalf("standard inclusive ACP usage mismatch: %+v", incl)
	}

	oc := buildUsageFromACP(acpUpdatePayload{
		Usage: &acpUsagePayload{
			InputTokens:       1000,
			OutputTokens:      200,
			ThoughtTokens:     50,
			CachedReadTokens:  8000,
			CachedWriteTokens: 500,
			TotalTokens:       9750,
		},
	}, true)
	if oc == nil || oc.InputTokens != 1000 || oc.OutputTokens != 250 || oc.CacheReadTokens != 8000 || oc.TotalTokens != 9750 {
		t.Fatalf("disjoint OpenCode ACP usage mismatch: %+v", oc)
	}

	zero := int64(0)
	resetU := buildUsageFromACP(acpUpdatePayload{Used: &zero, Size: 200000}, false)
	if resetU == nil || !resetU.AuthoritativeContext || resetU.TotalTokens != 0 || resetU.ContextWindow != 200000 {
		t.Fatalf("explicit used=0 must produce AuthoritativeContext reset: %+v", resetU)
	}

	spec, _ := LookupSpec("opencode")
	var evs []adapters.SessionEvent
	sess := &Session{
		spec:          spec,
		sessionID:     "oc-1",
		contextWindow: 200000,
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) { evs = append(evs, ev) },
		},
	}
	sess.emitPromptResponseUsage("oc-1", "end_turn", true, acpTurnTracker{}, &acpUsagePayload{
		InputTokens: 150000, OutputTokens: 2000, TotalTokens: 152000,
	})
	if len(evs) != 1 || evs[0].Kind != adapters.EventCompaction || evs[0].Usage == nil ||
		!evs[0].Usage.ResetContext || evs[0].Usage.TotalTokens != 0 {
		t.Fatalf("non-AGY ACP /compact must reset stale compaction TotalTokens: %+v", evs)
	}

	evs = nil
	sess.emitPromptResponseUsage("oc-1", "end_turn", true, acpTurnTracker{
		sawContextUpdate:  true,
		preCompactTokens:  150000,
		lastContextTokens: 24000,
	}, &acpUsagePayload{
		InputTokens: 150000, OutputTokens: 2000, TotalTokens: 152000,
	})
	if len(evs) != 1 || evs[0].Kind != adapters.EventCompaction || evs[0].Usage == nil ||
		evs[0].Usage.TotalTokens != 24000 || evs[0].Detail != "Context compacted (150.0k → 24.0k tokens)" {
		t.Fatalf("non-stale ACP compaction must retain post-compaction tokens and before->after detail: %+v", evs)
	}

	evs = nil
	sess.emitPromptResponseUsage("oc-1", "end_turn", false, acpTurnTracker{hadTools: true}, &acpUsagePayload{
		InputTokens: 12000, OutputTokens: 300, TotalTokens: 12300,
	})
	if len(evs) != 1 || evs[0].Kind != adapters.EventUsage || evs[0].Usage == nil || evs[0].Usage.TotalTokens != 12300 {
		t.Fatalf("non-usage_update ACP agent with tools must retain TotalTokens=12300: %+v", evs)
	}

	evs = nil
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "oc-1",
		"update": {"sessionUpdate":"compaction_update","compactionId":"c-fail","status":"failed","error":"nothing to compact"}
	}`))
	if len(evs) != 1 || evs[0].Kind != adapters.EventCompaction || !evs[0].IsError || evs[0].Detail != "nothing to compact" {
		t.Fatalf("failed compaction_update must emit error EventCompaction: %+v", evs)
	}

	evs = nil
	sess.turn = acpTurnTracker{explicitCompacting: true, preCompactTokens: 90000, lastContextTokens: 18000}
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "oc-1",
		"update": {"sessionUpdate":"compaction_update","compactionId":"c-ok","status":"complete"}
	}`))
	if len(evs) != 1 || evs[0].Kind != adapters.EventCompaction || evs[0].IsError ||
		evs[0].Detail != "Context compacted (90.0k → 18.0k tokens)" ||
		evs[0].Usage == nil || evs[0].Usage.TotalTokens != 18000 || evs[0].Usage.ContextWindow != 200000 {
		t.Fatalf("status=complete compaction_update must emit EventCompaction with enriched post-compaction Usage: %+v", evs)
	}

	evs = nil
	sess.handleNotification("session/update", json.RawMessage(`{
		"sessionId": "oc-1",
		"update": {
			"sessionUpdate": "session_info_update",
			"_meta": {"opencode/compaction": {"status":"failed","messageId":"m-cmp","reason":"manual","error":{"type":"aborted","message":"stop"}}}
		}
	}`))
	if len(evs) != 1 || evs[0].Kind != adapters.EventCompaction || !evs[0].IsError || evs[0].StopReason != "cancelled" {
		t.Fatalf("opencode session_info_update aborted compaction must emit cancelled EventCompaction: %+v", evs)
	}
	if !sess.turn.sawCompactionEnd {
		t.Fatal("failed/cancelled compaction update must mark sawCompactionEnd to prevent bogus completion fallback")
	}

	evs = nil
	sess.emitPromptResponseUsage("oc-1", "cancelled", true, acpTurnTracker{}, nil)
	if len(evs) != 1 || evs[0].Kind != adapters.EventCompaction || !evs[0].IsError || evs[0].StopReason != "cancelled" {
		t.Fatalf("cancelled /compact prompt response must emit cancelled EventCompaction: %+v", evs)
	}

	hermesSpec, ok := LookupSpec("hermes")
	if !ok || hermesSpec.CompactCommand != "/compress" || !isACPCompactCommand(hermesSpec, "/compact keep tests") ||
		rewriteACPCompactPrompt(hermesSpec, "/compact keep tests") != "/compress keep tests" {
		t.Fatalf("hermes compact rewrite mismatch: spec=%+v rewritten=%q",
			hermesSpec, rewriteACPCompactPrompt(hermesSpec, "/compact keep tests"))
	}
	qwenSpec, ok := LookupSpec("qwen-code")
	if !ok || qwenSpec.CompactCommand != "/compress" || len(qwenSpec.WithheldCommands) == 0 {
		t.Fatalf("qwen-code spec missing CompactCommand/WithheldCommands: %+v", qwenSpec)
	}
	if grokSpec, ok := LookupSpec("grok"); !ok || !grokSpec.CompactionUsageIsStale {
		t.Fatalf("grok spec must set CompactionUsageIsStale=true: %+v", grokSpec)
	}

	parsedCmds := parseACPAvailableCommands([]acpAvailableCommand{
		{
			Name:        "swarm",
			Description: "Run a swarm",
			Meta: &struct {
				CommandCategory string `json:"command_category"`
			}{CommandCategory: "skill"},
		},
		{Name: "skill:review", Description: "Code review skill"},
		{Name: "clear", Description: "Clear session"},
	}, qwenSpec.WithheldCommands)
	if len(parsedCmds) != 2 || parsedCmds[0].Source != "skill" || parsedCmds[1].Name != "skill:review" || parsedCmds[1].Source != "skill" {
		t.Fatalf("parseACPAvailableCommands must classify _meta/skill: and filter withheld commands: %+v", parsedCmds)
	}

	verboseOut := "anthropic/claude-sonnet-4-6\n{\n  \"limit\": { \"context\": 200000 }\n}\n"
	listed, err := ParseCommandModelListing("opencode", verboseOut)
	if err != nil || len(listed.Models) != 1 || listed.Models[0].ContextWindow != 200000 {
		t.Fatalf("opencode models --verbose must parse limit.context=200000: res=%+v err=%v", listed, err)
	}

	for _, kept := range []string{"copilot", "cursor", "gemini", "droid", "qwen-code"} {
		cmds, perr := (&Adapter{Agent: kept, Command: "definitely-nonexistent-acp-bin"}).ProbeCommands(
			context.Background(), adapters.CommandScope{CWD: t.TempDir()},
		)
		if perr != nil || len(cmds) != 0 {
			t.Fatalf("KeepsEverySession agent %q must skip cold ProbeCommands, got (%+v, %v)", kept, cmds, perr)
		}
	}
}

func TestACPRegistryOverlayOverrideAddMalformedReloadAndConcurrency(t *testing.T) {
	t.Cleanup(func() {
		_, _ = SetOverlayDir("")
	})

	baseAgy, ok := LookupSpec("antigravity")
	if !ok {
		t.Fatal("missing built-in antigravity spec")
	}
	marshaled, err := json.Marshal(baseAgy)
	if err != nil {
		t.Fatalf("marshal LaunchSpec: %v", err)
	}
	var roundTrip LaunchSpec
	if err := json.Unmarshal(marshaled, &roundTrip); err != nil {
		t.Fatalf("unmarshal LaunchSpec: %v", err)
	}
	if roundTrip.Agent != "antigravity" || roundTrip.Command != "agy" ||
		roundTrip.Instructions.Strategy != InstructionSessionMeta ||
		roundTrip.Instructions.Target != "antigravity.systemPrompt.append" ||
		!roundTrip.Instructions.RequiresInitCap {
		t.Fatalf("LaunchSpec JSON round-trip mismatch: %+v", roundTrip)
	}

	dataDir := t.TempDir()
	acpDir := filepath.Join(dataDir, "plugins", "acp.d")
	if err := os.MkdirAll(acpDir, 0o755); err != nil {
		t.Fatalf("mkdir acp.d: %v", err)
	}

	overrideFile := filepath.Join(acpDir, "01-agy.json")
	if err := os.WriteFile(overrideFile, []byte(`{
		"agent": "agy",
		"min_version": "9.1.0",
		"env": {"AGY_OVERLAY_FLAG": "1"},
		"aliases": ["agy-next"]
	}`), 0o600); err != nil {
		t.Fatalf("write override: %v", err)
	}
	arrayFile := filepath.Join(acpDir, "02-array.json")
	if err := os.WriteFile(arrayFile, []byte(`[
		{
			"agent": "zen-cli",
			"command": "zen",
			"base_args": ["acp"],
			"model_discovery": "session",
			"instructions": {"strategy": "workspace-file", "target": "ZEN.md", "each_start": true},
			"aliases": ["zen"]
		},
		{
			"agent": "broken-new",
			"command": "",
			"base_args": []
		}
	]`), 0o600); err != nil {
		t.Fatalf("write array overlay: %v", err)
	}
	mapFile := filepath.Join(acpDir, "03-map.json")
	if err := os.WriteFile(mapFile, []byte(`{
		"nova-cli": {
			"command": "nova",
			"base_args": ["--acp"],
			"model_discovery": "initialize",
			"instructions": {"strategy": "arg-file-pair", "target": "--rules-file"}
		}
	}`), 0o600); err != nil {
		t.Fatalf("write map overlay: %v", err)
	}
	badFile := filepath.Join(acpDir, "04-malformed.json")
	if err := os.WriteFile(badFile, []byte(`{not valid json`), 0o600); err != nil {
		t.Fatalf("write malformed overlay: %v", err)
	}

	loaded, err := SetOverlayDir(dataDir)
	if err == nil {
		t.Fatal("expected non-nil error for malformed/invalid overlay entries")
	}
	if loaded != 3 {
		t.Fatalf("loaded overlay count = %d, want 3", loaded)
	}
	if len(ListSpecs()) != 24 || len(AllSpecs()) != 24 {
		t.Fatalf("expected 24 active specs (22 built-in + 2 new), got List=%d All=%d", len(ListSpecs()), len(AllSpecs()))
	}
	if err := ValidateRegistry(); err != nil {
		t.Fatalf("ValidateRegistry with overlays: %v", err)
	}

	gotAgy, ok := LookupSpec("agy-next")
	if !ok || gotAgy.Agent != "antigravity" || gotAgy.Command != "agy" ||
		gotAgy.MinVersion != "9.1.0" || gotAgy.Env["AGY_OVERLAY_FLAG"] != "1" ||
		gotAgy.Instructions.Target != "antigravity.systemPrompt.append" {
		t.Fatalf("overlaid antigravity spec mismatch: %+v ok=%v", gotAgy, ok)
	}
	gotAgy.Env["AGY_OVERLAY_FLAG"] = "mutated"
	recheckAgy, _ := LookupSpec("agy")
	if recheckAgy.Env["AGY_OVERLAY_FLAG"] != "1" {
		t.Fatal("LookupSpec must return defensive clone")
	}

	gotZen, ok := LookupSpec("zen")
	if !ok || gotZen.Agent != "zen-cli" || gotZen.Command != "zen" {
		t.Fatalf("new array overlay spec mismatch: %+v ok=%v", gotZen, ok)
	}
	gotNova, ok := LookupSpec("nova-cli")
	if !ok || gotNova.Command != "nova" || gotNova.ModelDiscovery != ModelDiscoveryInitialize {
		t.Fatalf("new map overlay spec mismatch: %+v ok=%v", gotNova, ok)
	}
	if _, ok := LookupSpec("broken-new"); ok {
		t.Fatal("invalid overlay spec must not be registered")
	}

	if err := os.WriteFile(overrideFile, []byte(`{"agent":"antigravity","min_version":"9.2.0"}`), 0o600); err != nil {
		t.Fatalf("update override: %v", err)
	}
	_ = os.Remove(badFile)
	_ = os.Remove(arrayFile)
	reloaded, err := ReloadRegistryOverlays()
	if err != nil || reloaded != 2 {
		t.Fatalf("ReloadRegistryOverlays = (%d, %v), want (2, nil)", reloaded, err)
	}
	if sp, ok := LookupSpec("antigravity"); !ok || sp.MinVersion != "9.2.0" {
		t.Fatalf("expected reloaded min_version 9.2.0, got %+v ok=%v", sp, ok)
	}
	if _, ok := LookupSpec("zen"); ok {
		t.Fatal("removed overlay spec zen must disappear after reload")
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				if sp, ok := LookupSpec("agy"); !ok || sp.Command != "agy" {
					t.Errorf("concurrent LookupSpec(agy) failed: %+v ok=%v", sp, ok)
				}
				if len(ListSpecs()) < 22 {
					t.Errorf("concurrent ListSpecs lost built-in specs")
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _ = ReloadRegistryOverlays()
			}
		}()
	}
	wg.Wait()

	if n, err := SetOverlayDir(""); err != nil || n != 0 {
		t.Fatalf("SetOverlayDir clear = (%d, %v), want (0, nil)", n, err)
	}
	if len(AllSpecs()) != 22 {
		t.Fatalf("expected 22 built-in specs after clearing overlay dir, got %d", len(AllSpecs()))
	}
	if sp, _ := LookupSpec("antigravity"); sp.MinVersion != AntigravityMinVersion {
		t.Fatalf("built-in antigravity MinVersion corrupted: got %q want %q", sp.MinVersion, AntigravityMinVersion)
	}
}

func TestAntigravityTranscriptPerRequestUsageAndFlatACPPayload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	flatUsed := int64(42000)
	flat := buildUsageFromACP(acpUpdatePayload{
		Used: &flatUsed,
		Size: 200000,
		acpUsagePayload: acpUsagePayload{
			InputTokens:        3000,
			CachedReadTokens:   39000,
			OutputTokens:       400,
			TotalTokens:        99999,
			InstructionsTokens: 12000,
		},
	}, true)
	if flat == nil || flat.TotalTokens != 42000 || flat.ContextWindow != 200000 ||
		flat.InputTokens != 3000 || flat.CacheReadTokens != 39000 || flat.OutputTokens != 400 ||
		flat.InstructionsTokens != 12000 {
		t.Fatalf("flat usage_update parse mismatch: %+v", flat)
	}

	spec, ok := LookupSpec("antigravity")
	if !ok {
		t.Fatal("LookupSpec(antigravity) missing")
	}
	appData := t.TempDir()
	const sid = "agy-live-steps"
	logDir := filepath.Join(appData, "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir logDir: %v", err)
	}
	trPath := filepath.Join(logDir, "transcript.jsonl")
	fullPath := filepath.Join(logDir, "transcript_full.jsonl")
	fullStep0 := strings.Repeat("a", 4000)
	if err := os.WriteFile(fullPath, []byte(
		`{"step_index":0,"type":"USER_INPUT","content":"`+fullStep0+`"}`+"\n",
	), 0o600); err != nil {
		t.Fatalf("write transcript_full: %v", err)
	}
	appendLine := func(line string) {
		f, err := os.OpenFile(trPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatalf("open transcript: %v", err)
		}
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()
	var srv *jsonlrpc.Peer
	turnNo := 0
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/new", "session/resume":
				return map[string]any{"sessionId": sid}, nil
			case "session/prompt":
				turnNo++
				if turnNo == 1 {
					appendLine(`{"step_index":0,"type":"USER_INPUT","content":"short","truncated_fields":["content"]}`)
					appendLine(`{"step_index":1,"type":"PLANNER_RESPONSE","input_tokens":21000,"cache_read_tokens":0,"output_tokens":200}`)
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": sid,
						"update":    map[string]any{"sessionUpdate": "usage_update", "used": 21200, "size": 1048576},
					})
					appendLine(`{"step_index":3,"type":"PLANNER_RESPONSE","input_tokens":2000,"cache_read_tokens":21000,"output_tokens":350}`)
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": sid,
						"update":    map[string]any{"sessionUpdate": "usage_update", "used": 23350, "size": 1048576},
					})
					return map[string]any{
						"stopReason": "end_turn",
						"usage": map[string]any{
							"inputTokens":      23000,
							"cachedReadTokens": 21000,
							"outputTokens":     550,
							"totalTokens":      44550,
						},
					}, nil
				}
				return map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":      1500,
						"cachedReadTokens": 23000,
						"outputTokens":     120,
						"totalTokens":      24620,
					},
				}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	var mu sync.Mutex
	var usages []*adapters.TokenUsage
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD:            t.TempDir(),
		AppDataDir:     appData,
		PermissionMode: adapters.PermissionAsk,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventUsage && ev.Usage != nil {
				mu.Lock()
				cp := *ev.Usage
				usages = append(usages, &cp)
				mu.Unlock()
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if err := sess.Send(ctx, adapters.PromptRequest{Text: "check repo"}); err != nil {
		t.Fatalf("Send turn 1: %v", err)
	}
	mu.Lock()
	got := append([]*adapters.TokenUsage(nil), usages...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("expected 2 per-request usage events (no redundant turn-end duplicate), got %d: %+v", len(got), got)
	}
	if got[0].InputTokens != 21000 || got[0].OutputTokens != 200 || got[0].InstructionsTokens != 20000 ||
		got[0].SessionInputTokens != 21000 || got[0].SessionOutputTokens != 200 {
		t.Fatalf("step 1 usage mismatch: %+v", got[0])
	}
	if got[1].InputTokens != 2000 || got[1].CacheReadTokens != 21000 || got[1].OutputTokens != 350 ||
		got[1].InstructionsTokens != 20000 || got[1].SessionInputTokens != 23000 ||
		got[1].SessionCacheReadTokens != 21000 || got[1].SessionOutputTokens != 550 {
		t.Fatalf("step 2 per-request usage mismatch: %+v", got[1])
	}

	c2sR2, c2sW2 := io.Pipe()
	s2cR2, s2cW2 := io.Pipe()
	defer func() { _ = c2sR2.Close(); _ = c2sW2.Close(); _ = s2cR2.Close(); _ = s2cW2.Close() }()
	srv2 := jsonlrpc.NewPeer(c2sR2, s2cW2, pipeCloser{r: c2sR2, w: s2cW2}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/resume":
				return map[string]any{
					"sessionId": sid,
					"models": map[string]any{
						"currentModelId": "gemini-4-neon-xhigh",
						"availableModels": []map[string]any{
							{"modelId": "gemini-4-neon-high", "name": "Gemini Neon (High)", "contextWindow": 1048576},
							{"modelId": "gemini-4-neon-xhigh", "name": "Gemini Neon (XHigh)", "contextWindow": 1048576},
						},
					},
				}, nil
			case "session/prompt":
				appendLine(`{"step_index":5,"type":"PLANNER_RESPONSE","input_tokens":1500,"cache_read_tokens":23000,"output_tokens":120}`)
				return map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":      1500,
						"cachedReadTokens": 23000,
						"outputTokens":     120,
					},
				}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv2.Close() }()

	var resumed []*adapters.TokenUsage
	sess2, err := OpenWithStream(ctx, s2cR2, c2sW2, nil, spec, adapters.SessionConfig{
		CWD:            t.TempDir(),
		AppDataDir:     appData,
		SessionID:      sid,
		PermissionMode: adapters.PermissionAsk,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventUsage && ev.Usage != nil {
				mu.Lock()
				cp := *ev.Usage
				resumed = append(resumed, &cp)
				mu.Unlock()
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream(resume): %v", err)
	}
	defer func() { _ = sess2.Close(ctx) }()

	mu.Lock()
	seedOnly := append([]*adapters.TokenUsage(nil), resumed...)
	mu.Unlock()
	if len(seedOnly) != 1 {
		t.Fatalf("expected immediate seed usage on resume before Send, got %d: %+v", len(seedOnly), seedOnly)
	}
	if seedOnly[0].InstructionsTokens != 20000 ||
		seedOnly[0].ContextWindow != adapters.AntigravityAutoCompactContextWindow ||
		!seedOnly[0].PreserveContext ||
		seedOnly[0].OutputTokens != 0 || seedOnly[0].InputTokens != 0 || seedOnly[0].TotalTokens != 0 ||
		seedOnly[0].SessionInputTokens != 0 || seedOnly[0].SessionCacheReadTokens != 0 ||
		seedOnly[0].SessionOutputTokens != 0 {
		t.Fatalf("resume seed usage must carry instructions + contextWindow + PreserveContext with zero stale counters: %+v", seedOnly[0])
	}
	liveModels, err := sess2.ListModels(ctx)
	if err != nil || len(liveModels) != 1 || liveModels[0].ID != "gemini-4-neon" ||
		liveModels[0].DisplayName != "Gemini Neon" ||
		liveModels[0].ContextWindow != int(adapters.AntigravityAutoCompactContextWindow) {
		t.Fatalf("resumed antigravity ListModels = (%+v, %v)", liveModels, err)
	}
	if gotSmall := adapters.EffectiveProviderContextWindow("antigravity", 200000); gotSmall != 200000 {
		t.Fatalf("smaller antigravity window must not be inflated: got %d", gotSmall)
	}
	if gotOther := adapters.EffectiveProviderContextWindow("opencode", 1048576); gotOther != 1048576 {
		t.Fatalf("non-antigravity ACP window must not be clamped: got %d", gotOther)
	}

	if err := sess2.Send(ctx, adapters.PromptRequest{Text: "turn 2"}); err != nil {
		t.Fatalf("Send resumed turn: %v", err)
	}
	mu.Lock()
	gotResumed := append([]*adapters.TokenUsage(nil), resumed...)
	mu.Unlock()
	if len(gotResumed) != 2 {
		t.Fatalf("expected immediate seed + step 5 usage on resumed session, got %d: %+v", len(gotResumed), gotResumed)
	}
	if gotResumed[1].SessionInputTokens != 24500 || gotResumed[1].SessionCacheReadTokens != 44000 ||
		gotResumed[1].SessionOutputTokens != 670 || gotResumed[1].InstructionsTokens != 20000 {
		t.Fatalf("resumed step 5 totals/instructions mismatch: seed=%+v step5=%+v", gotResumed[0], gotResumed[1])
	}
}

func TestAntigravityTranscriptParsingEdgeCases(t *testing.T) {
	appData := t.TempDir()
	const sid = "agy-edge-cases"
	logDir := filepath.Join(appData, "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir logDir: %v", err)
	}
	trPath := filepath.Join(logDir, "transcript.jsonl")
	fullPath := filepath.Join(logDir, "transcript_full.jsonl")

	sysText := strings.Repeat("s", 400)
	fullUserText := strings.Repeat("u", 1600)
	fullLines := []string{
		`{"step_index":0,"type":"SYSTEM_MESSAGE","content":"` + sysText + `"}`,
		`{"step_index":1,"type":"USER_INPUT","content":"` + fullUserText + `"}`,
	}
	if err := os.WriteFile(fullPath, []byte(strings.Join(fullLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript_full: %v", err)
	}
	trLines := []string{
		`{"step_index":0,"type":"SYSTEM_MESSAGE","content":"` + sysText + `"}`,
		`{"step_index":1,"type":"USER_INPUT","content":"short","truncated_fields":["content"],"media":[{},{}]}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":20000,"output_tokens":150}`,
		`{"step_index":3,"type":"CHECKPOINT","status":"DONE","input_tokens":5000,"cache_read_tokens":400000,"output_tokens":3000}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":42000,"cache_read_tokens":0,"output_tokens":500}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","status":"CANCELED","input_tokens":2000,"cache_read_tokens":42000,"output_tokens":100}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1500,"cache_read_tokens":42500,"output_tokens":250}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1500,"cache_read_tokens":42500,"output_tokens":250}`,
	}
	if err := os.WriteFile(trPath, []byte(strings.Join(trLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	tracker := newAgyTranscriptUsageTracker(adapters.SessionConfig{AppDataDir: appData}, sid)
	steps, instr := tracker.drain(false)
	wantInstr := int64(20000 - (2000 / 4) - (2 * agyImageTokenEst))
	if instr != wantInstr {
		t.Fatalf("instructionsTokens = %d, want %d (SYSTEM_MESSAGE + non-line-0 USER_INPUT + 2 images)", instr, wantInstr)
	}
	if len(steps) != 4 {
		t.Fatalf("expected 4 PLANNER_RESPONSE steps (excluding CHECKPOINT and exact dup), got %d: %+v", len(steps), steps)
	}
	step4 := steps[1]
	if step4.StepIndex != 4 || step4.Session.Input != 67000 || step4.Session.CacheRead != 400000 || step4.Session.Output != 3650 {
		t.Fatalf("step 4 session totals must include CHECKPOINT billing tokens: %+v", step4)
	}
	step5Canceled := steps[2]
	step5Done := steps[3]
	if step5Canceled.StepIndex != 5 || step5Canceled.Status != "CANCELED" ||
		step5Done.StepIndex != 5 || step5Done.Status != "DONE" {
		t.Fatalf("duplicate step_index CANCELED -> DONE must both be preserved: %+v / %+v", step5Canceled, step5Done)
	}
	if step5Done.Session.Input != 70500 || step5Done.Session.CacheRead != 484500 || step5Done.Session.Output != 4000 {
		t.Fatalf("step 5 final session totals mismatch: %+v", step5Done.Session)
	}
	uCanceled := buildAgyStepTokenUsage(sid, step5Canceled, instr, 1048576, nil)
	uDone := buildAgyStepTokenUsage(sid, step5Done, instr, 1048576, nil)
	if uCanceled.UsageKey == uDone.UsageKey || uDone.UsageKey != "agy-step:"+sid+":5" {
		t.Fatalf("usage keys for CANCELED vs DONE collided or unexpected: %q vs %q", uCanceled.UsageKey, uDone.UsageKey)
	}

	if got := estimateAgyInstructionsTokens(54000, 240000, 0); got != 14000 {
		t.Fatalf("div-6 carryover fallback = %d, want 14000", got)
	}
	if got := estimateAgyInstructionsTokens(40000, 500000, 0); got != agyFallbackInstructionsMax {
		t.Fatalf("extreme overestimate fallback = %d, want %d", got, agyFallbackInstructionsMax)
	}
}

func TestAntigravityCompactionEstimatesPostCompactContextFromCheckpoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	spec, ok := LookupSpec("antigravity")
	if !ok {
		t.Fatal("LookupSpec(antigravity) missing")
	}

	appData := t.TempDir()
	const sid = "agy-compact-checkpoint"
	logDir := filepath.Join(appData, "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir logDir: %v", err)
	}
	trPath := filepath.Join(logDir, "transcript.jsonl")
	fullPath := filepath.Join(logDir, "transcript_full.jsonl")

	initTr := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","content":"` + strings.Repeat("a", 4000) + `"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":21000,"output_tokens":200}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":2832,"cache_read_tokens":440272,"output_tokens":411}`,
	}, "\n") + "\n"
	if err := os.WriteFile(trPath, []byte(initTr), 0o600); err != nil {
		t.Fatalf("write initial transcript: %v", err)
	}

	fullCheckpointBody := strings.Repeat("x", 48000) +
		"\n<truncated 48000 bytes>\n\nNOTE: The output was truncated because it was too long."
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/resume":
				return map[string]any{
					"sessionId": sid,
					"models": map[string]any{
						"currentModelId": "gemini-4-neon-xhigh",
						"availableModels": []map[string]any{
							{"modelId": "gemini-4-neon-xhigh", "name": "Gemini Neon (XHigh)", "contextWindow": 1048576},
						},
					},
				}, nil
			case "session/prompt":
				fullLine, _ := json.Marshal(map[string]any{
					"step_index": 3, "type": "CHECKPOINT", "status": "DONE",
					"input_tokens": 2393, "cache_read_tokens": 442314, "output_tokens": 4021,
					"content": fullCheckpointBody,
				})
				if err := os.WriteFile(fullPath, append(fullLine, '\n'), 0o600); err != nil {
					t.Errorf("write transcript_full: %v", err)
				}
				trAppend := `{"step_index":3,"type":"CHECKPOINT","status":"DONE","input_tokens":2393,` +
					`"cache_read_tokens":442314,"output_tokens":4021,"content":"short","truncated_fields":["content"]}` + "\n"
				f, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o600)
				if err == nil {
					_, _ = f.WriteString(trAppend)
					_ = f.Close()
				}
				_ = srv.Notify("session/update", map[string]any{
					"sessionId": sid,
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          448728,
						"size":          1048576,
					},
				})
				return map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":      2393,
						"cachedReadTokens": 442314,
						"outputTokens":     4021,
						"totalTokens":      448728,
					},
				}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	var mu sync.Mutex
	var events []adapters.SessionEvent
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD:            t.TempDir(),
		AppDataDir:     appData,
		SessionID:      sid,
		PermissionMode: adapters.PermissionAsk,
		OnEvent: func(ev adapters.SessionEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream(resume): %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if err := sess.Send(ctx, adapters.PromptRequest{Text: "/compact"}); err != nil {
		t.Fatalf("Send /compact: %v", err)
	}

	mu.Lock()
	gotEvents := append([]adapters.SessionEvent(nil), events...)
	mu.Unlock()

	var compEv *adapters.SessionEvent
	for i := range gotEvents {
		if gotEvents[i].Kind == adapters.EventCompaction {
			compEv = &gotEvents[i]
		}
	}
	if compEv == nil || compEv.Usage == nil {
		t.Fatalf("missing EventCompaction with Usage: %+v", gotEvents)
	}
	wantConv := int64((len(fullCheckpointBody) + 48000 + 3) / 4)
	wantTotal := int64(20000) + wantConv
	if compEv.Usage.TotalTokens != wantTotal ||
		compEv.Usage.InstructionsTokens != 20000 ||
		compEv.Usage.ConversationTokens != wantConv ||
		compEv.Usage.ContextWindow != adapters.AntigravityAutoCompactContextWindow ||
		!compEv.Usage.ResetContext {
		t.Fatalf("post-compact usage mismatch: got %+v, want total=%d instr=20000 conv=%d win=%d",
			compEv.Usage, wantTotal, wantConv, adapters.AntigravityAutoCompactContextWindow)
	}
	if compEv.Usage.SessionInputTokens != 21000+2832+2393 ||
		compEv.Usage.SessionCacheReadTokens != 440272+442314 ||
		compEv.Usage.SessionOutputTokens != 200+411+4021 {
		t.Fatalf("compaction Session*Tokens must reflect exact transcript totals without double-counting: %+v", compEv.Usage)
	}
	if !strings.Contains(compEv.Detail, "443.5k → ") {
		t.Fatalf("resumed /compact detail should include seeded pre-compact -> post-compact range, got %q", compEv.Detail)
	}

	if got := parseAgyTailTruncatedBytes("user pasted <truncated 999999 bytes> in the middle\n" + strings.Repeat("z", 600)); got != 0 {
		t.Fatalf("parseAgyTailTruncatedBytes must ignore mid-content markers, got %d", got)
	}
	if got := parseAgyTailTruncatedBytes("body\n<truncated 12345 bytes>\nnot an agy footer"); got != 0 {
		t.Fatalf("parseAgyTailTruncatedBytes must reject non-footer trailing text, got %d", got)
	}
}

func TestAntigravityAutoCompactionEmitsStartDividerCancelAndDelayedFlush(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	spec, ok := LookupSpec("antigravity")
	if !ok {
		t.Fatal("LookupSpec(antigravity) missing")
	}

	t.Run("mid_turn_after_tool_completion_and_checkpoint_divider", func(t *testing.T) {
		appData := t.TempDir()
		const sid = "agy-auto-midturn"
		logDir := filepath.Join(appData, "brain", sid, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir logDir: %v", err)
		}
		trPath := filepath.Join(logDir, "transcript.jsonl")
		fullPath := filepath.Join(logDir, "transcript_full.jsonl")
		initTr := strings.Join([]string{
			`{"step_index":0,"type":"USER_INPUT","content":"` + strings.Repeat("a", 4000) + `"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":21000,"output_tokens":200}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":4000,"cache_read_tokens":504000,"output_tokens":1000}`,
		}, "\n") + "\n"
		if err := os.WriteFile(trPath, []byte(initTr), 0o600); err != nil {
			t.Fatalf("write init transcript: %v", err)
		}

		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()

		compStartCh := make(chan struct{}, 2)
		compDoneCh := make(chan struct{}, 2)
		var srv *jsonlrpc.Peer
		srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case "initialize":
					return map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.4"},
					}, nil
				case "session/resume":
					return map[string]any{
						"sessionId": sid,
						"models": map[string]any{
							"currentModelId": "gemini-4-neon-xhigh",
							"availableModels": []map[string]any{
								{"modelId": "gemini-4-neon-xhigh", "name": "Gemini Neon (XHigh)", "contextWindow": 1048576},
							},
						},
					}, nil
				case "session/prompt":
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-big",
							"name":          "read_file",
							"status":        "in_progress",
						},
					})
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate": "tool_call_update",
							"toolCallId":    "tc-big",
							"status":        "completed",
							"rawOutput":     map[string]any{"output": strings.Repeat("b", 16000)},
						},
					})
					select {
					case <-compStartCh:
					case <-time.After(2 * time.Second):
						t.Errorf("timed out waiting for auto-compaction EventCompactionStart")
					}
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate": "usage_update",
							"used":          515000,
							"size":          1048576,
						},
					})
					fullBody := strings.Repeat("s", 40000)
					fullLine, _ := json.Marshal(map[string]any{
						"step_index": 3, "type": "CHECKPOINT", "status": "DONE",
						"input_tokens": 6000, "cache_read_tokens": 509000, "output_tokens": 3500,
						"content": fullBody,
					})
					_ = os.WriteFile(fullPath, append(fullLine, '\n'), 0o600)
					f, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o600)
					if err == nil {
						_, _ = f.WriteString(
							`{"step_index":3,"type":"CHECKPOINT","status":"DONE","input_tokens":6000,` +
								`"cache_read_tokens":509000,"output_tokens":3500,"content":"short","truncated_fields":["content"]}` + "\n",
						)
						_ = f.Close()
					}
					select {
					case <-compDoneCh:
					case <-time.After(2 * time.Second):
						t.Errorf("timed out waiting for auto-compaction EventCompaction")
					}
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"messageId":     "step-4",
							"content":       map[string]any{"type": "text", "text": "continued ok"},
						},
					})
					f2, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o600)
					if err == nil {
						_, _ = f2.WriteString(
							`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":31500,"cache_read_tokens":0,"output_tokens":120}` + "\n",
						)
						_ = f2.Close()
					}
					return map[string]any{
						"stopReason": "end_turn",
						"usage": map[string]any{
							"inputTokens":      37500,
							"cachedReadTokens": 509000,
							"outputTokens":     3620,
							"totalTokens":      550120,
						},
					}, nil
				default:
					return map[string]any{}, nil
				}
			},
		})
		defer func() { _ = srv.Close() }()

		var mu sync.Mutex
		var events []adapters.SessionEvent
		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
			CWD:            t.TempDir(),
			AppDataDir:     appData,
			SessionID:      sid,
			PermissionMode: adapters.PermissionAsk,
			OnEvent: func(ev adapters.SessionEvent) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
				switch ev.Kind {
				case adapters.EventCompactionStart:
					select {
					case compStartCh <- struct{}{}:
					default:
					}
				case adapters.EventCompaction:
					if !ev.IsError {
						select {
						case compDoneCh <- struct{}{}:
						default:
						}
					}
				}
			},
		}, "")
		if err != nil {
			t.Fatalf("OpenWithStream: %v", err)
		}
		defer func() { _ = sess.Close(ctx) }()

		if err := sess.Send(ctx, adapters.PromptRequest{Text: "continue"}); err != nil {
			t.Fatalf("Send: %v", err)
		}

		mu.Lock()
		got := append([]adapters.SessionEvent(nil), events...)
		mu.Unlock()

		toolEndIdx, startIdx, compIdx, textIdx := -1, -1, -1, -1
		var compEv adapters.SessionEvent
		for i, ev := range got {
			switch ev.Kind {
			case adapters.EventToolEnd:
				toolEndIdx = i
			case adapters.EventCompactionStart:
				if startIdx < 0 {
					startIdx = i
				}
			case adapters.EventCompaction:
				if !ev.IsError && compIdx < 0 {
					compIdx = i
					compEv = ev
				}
			case adapters.EventTextDelta:
				if textIdx < 0 {
					textIdx = i
				}
			case adapters.EventUsage:
				if ev.Usage != nil && ev.Usage.TotalTokens == 515000 {
					t.Fatalf("stale pre-compaction usage_update 515000 must be suppressed during auto-compaction: %+v", got)
				}
			}
		}
		if toolEndIdx < 0 || startIdx <= toolEndIdx || compIdx <= startIdx || textIdx <= compIdx {
			t.Fatalf("unexpected auto-compaction chronology: toolEnd=%d start=%d comp=%d text=%d events=%+v",
				toolEndIdx, startIdx, compIdx, textIdx, got)
		}
		if compEv.Usage == nil || compEv.Usage.TotalTokens != 30000 || compEv.Usage.InstructionsTokens != 20000 ||
			compEv.Usage.ConversationTokens != 10000 || !compEv.Usage.ResetContext ||
			compEv.Detail != "Context compacted (515.0k → 30.0k tokens)" {
			t.Fatalf("auto-compaction EventCompaction mismatch: %+v", compEv)
		}
	})

	t.Run("turn_start_prediction_false_positive_cancels_silently_and_delayed_manual_flush", func(t *testing.T) {
		appData := t.TempDir()
		const sid = "agy-auto-cancel-and-delay"
		logDir := filepath.Join(appData, "brain", sid, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			t.Fatalf("mkdir logDir: %v", err)
		}
		trPath := filepath.Join(logDir, "transcript.jsonl")
		initTr := strings.Join([]string{
			`{"step_index":0,"type":"USER_INPUT","content":"` + strings.Repeat("a", 4000) + `"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":21000,"output_tokens":200}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":70000,"cache_read_tokens":20000,"output_tokens":1000}`,
		}, "\n") + "\n"
		if err := os.WriteFile(trPath, []byte(initTr), 0o600); err != nil {
			t.Fatalf("write init transcript: %v", err)
		}

		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		defer func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() }()
		var srv *jsonlrpc.Peer
		srv = jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
			OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
				switch method {
				case "initialize":
					return map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.4"},
					}, nil
				case "session/resume":
					return map[string]any{"sessionId": sid}, nil
				case "session/prompt":
					var p struct {
						Prompt []struct {
							Text string `json:"text"`
						} `json:"prompt"`
					}
					_ = json.Unmarshal(params, &p)
					if len(p.Prompt) > 0 && p.Prompt[0].Text == "/compact" {
						go func() {
							time.Sleep(40 * time.Millisecond)
							f, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o600)
							if err == nil {
								_, _ = f.WriteString(
									`{"step_index":4,"type":"CHECKPOINT","status":"DONE","input_tokens":2000,` +
										`"cache_read_tokens":90000,"output_tokens":500,"content":"` + strings.Repeat("c", 8000) + `"}` + "\n",
								)
								_ = f.Close()
							}
						}()
						return map[string]any{"stopReason": "end_turn"}, nil
					}
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"messageId":     "step-3",
							"content":       map[string]any{"type": "text", "text": "no compact needed"},
						},
					})
					return map[string]any{"stopReason": "end_turn"}, nil
				default:
					return map[string]any{}, nil
				}
			},
		})
		defer func() { _ = srv.Close() }()

		var mu sync.Mutex
		var events []adapters.SessionEvent
		sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
			CWD:            t.TempDir(),
			AppDataDir:     appData,
			SessionID:      sid,
			Env:            map[string]string{"AGY_CLI_AUTO_COMPACT_OVERRIDE": "85000"},
			PermissionMode: adapters.PermissionAsk,
			OnEvent: func(ev adapters.SessionEvent) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			},
		}, "")
		if err != nil {
			t.Fatalf("OpenWithStream: %v", err)
		}
		defer func() { _ = sess.Close(ctx) }()

		if err := sess.Send(ctx, adapters.PromptRequest{Text: "hello"}); err != nil {
			t.Fatalf("Send normal: %v", err)
		}
		mu.Lock()
		turn1 := append([]adapters.SessionEvent(nil), events...)
		events = nil
		mu.Unlock()

		var sawStart, sawSilentCancel, sawText bool
		for _, ev := range turn1 {
			switch ev.Kind {
			case adapters.EventCompactionStart:
				sawStart = true
			case adapters.EventCompaction:
				if !ev.IsError {
					t.Fatalf("false-positive prediction must not emit completed EventCompaction: %+v", ev)
				}
				if ev.StopReason == "cancelled" && ev.Detail == "" {
					sawSilentCancel = true
				}
			case adapters.EventTextDelta:
				if !sawSilentCancel {
					t.Fatalf("predicted auto-compaction must cancel before text delta: %+v", turn1)
				}
				sawText = true
			}
		}
		if !sawStart || !sawSilentCancel || !sawText {
			t.Fatalf("expected start -> silent cancel -> text: start=%v cancel=%v text=%v events=%+v",
				sawStart, sawSilentCancel, sawText, turn1)
		}

		if err := sess.Send(ctx, adapters.PromptRequest{Text: "/compact"}); err != nil {
			t.Fatalf("Send /compact: %v", err)
		}
		mu.Lock()
		turn2 := append([]adapters.SessionEvent(nil), events...)
		mu.Unlock()
		var delayedComp *adapters.SessionEvent
		for i := range turn2 {
			if turn2[i].Kind == adapters.EventCompaction && !turn2[i].IsError {
				delayedComp = &turn2[i]
			}
		}
		if delayedComp == nil || delayedComp.Usage == nil || delayedComp.Usage.TotalTokens != 22000 {
			t.Fatalf("manual /compact must wait for delayed CHECKPOINT flush (20000 instr + 2000 conv = 22000): %+v", delayedComp)
		}
	})
}

func TestAntigravityTranscriptRootDiscovery(t *testing.T) {
	const sid = "agy-root-test"
	writeTranscript := func(appDataRoot string) string {
		p := filepath.Join(appDataRoot, "brain", sid, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(`{"step_index":0,"type":"USER_INPUT","content":"hi"}`+"\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		return p
	}

	customGemini := t.TempDir()
	envTranscript := writeTranscript(filepath.Join(customGemini, "antigravity-cli"))
	if got := resolveAntigravityTranscriptPath(adapters.SessionConfig{
		Env: map[string]string{"GEMINI_DIR": customGemini},
	}, sid); got != envTranscript {
		t.Fatalf("local GEMINI_DIR env resolution = %q, want %q", got, envTranscript)
	}
	if got := resolveAntigravityTranscriptPath(adapters.SessionConfig{
		AppDataDir: filepath.Join(t.TempDir(), "unused-app-data"),
		Env:        map[string]string{"GEMINI_DIR": customGemini},
	}, sid); got != envTranscript {
		t.Fatalf("local abs AppDataDir with empty AccountHome must fall back to GEMINI_DIR: got %q want %q", got, envTranscript)
	}

	fakeWSLRoot := t.TempDir()
	prevWSLRootFn := acpWSLDistroRootFunc
	acpWSLDistroRootFunc = func(string) string { return fakeWSLRoot }
	t.Cleanup(func() { acpWSLDistroRootFunc = prevWSLRootFn })

	wslTranscript := writeTranscript(filepath.Join(fakeWSLRoot, "home", "dev", ".gemini", "antigravity-cli"))
	if got := resolveAntigravityTranscriptPath(adapters.SessionConfig{
		WSLDistro: "Ubuntu",
		CWD:       "/mnt/d/dev/NeoWarp",
	}, sid); got != wslTranscript {
		t.Fatalf("WSL /mnt CWD home scan = %q, want %q", got, wslTranscript)
	}
	if got := resolveAntigravityTranscriptPath(adapters.SessionConfig{
		WSLDistro:   "Ubuntu",
		AccountHome: `\\wsl.localhost\Ubuntu\home\dev\.gemini`,
	}, sid); got != wslTranscript {
		t.Fatalf("WSL UNC AccountHome resolution = %q, want %q", got, wslTranscript)
	}
	if got := resolveAntigravityTranscriptPath(adapters.SessionConfig{
		WSLDistro:   "Ubuntu",
		AccountHome: `\\wsl.localhost\Debian\home\dev\.gemini`,
	}, sid); got != "" {
		t.Fatalf("mismatched WSL distro UNC AccountHome must be rejected, got %q", got)
	}
	if got := resolveAntigravityTranscriptPath(adapters.SessionConfig{
		WSLDistro: "Ubuntu",
		CWD:       "/mnt/d/dev/NeoWarp",
		Env:       map[string]string{"GEMINI_DIR": "/home/dev/.gemini"},
	}, sid); got != wslTranscript {
		t.Fatalf("WSL GEMINI_DIR env resolution = %q, want %q", got, wslTranscript)
	}
}

func TestAntigravityTranscriptPeekAndLookupBackoff(t *testing.T) {
	nestedTool := []byte(`{"step_index":1,"content":"{\"type\":\"PLANNER_RESPONSE\"}","type":"TOOL_RESULT","media":[{}]}`)
	if typ, ok := peekTopLevelJSONString(nestedTool, "type"); !ok || typ != "TOOL_RESULT" {
		t.Fatalf("peekTopLevelJSONString(nested) = (%q, %v), want (TOOL_RESULT, true)", typ, ok)
	}
	planner := []byte(`{"step_index":2,"type":"PLANNER_RESPONSE","input_tokens":100,"content":"` + strings.Repeat("x", 4096) + `"}`)
	if typ, ok := peekTopLevelJSONString(planner, "type"); !ok || typ != "PLANNER_RESPONSE" {
		t.Fatalf("peekTopLevelJSONString(planner) = (%q, %v), want (PLANNER_RESPONSE, true)", typ, ok)
	}

	appData := t.TempDir()
	const sid = "agy-backoff-test"
	tracker := newAgyTranscriptUsageTracker(adapters.SessionConfig{AppDataDir: appData}, sid)
	if evs, _ := tracker.drainEventsWithLookup(false, false); len(evs) != 0 {
		t.Fatalf("expected 0 events before file exists, got %d", len(evs))
	}

	logDir := filepath.Join(appData, "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir logDir: %v", err)
	}
	trPath := filepath.Join(logDir, "transcript.jsonl")
	line := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"output_tokens":50}` + "\n"
	if err := os.WriteFile(trPath, []byte(line), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	if evs, _ := tracker.drainEventsWithLookup(false, false); len(evs) != 0 {
		t.Fatalf("non-forced lookup must respect backoff window, got %d events", len(evs))
	}
	if evs, _ := tracker.drainEventsWithLookup(false, true); len(evs) != 1 || evs[0].Step.Input != 1000 {
		t.Fatalf("forced lookup must bypass backoff and read new transcript, got %+v", evs)
	}
}

func TestAntigravityUpdateStepsAndPlanUpdateNormalization(t *testing.T) {
	var mu sync.Mutex
	var got []adapters.SessionEvent
	sess := &Session{
		spec:      LaunchSpec{Agent: "antigravity"},
		sessionID: "11111111-1111-1111-1111-111111111111",
		cfg: adapters.SessionConfig{
			OnEvent: func(ev adapters.SessionEvent) {
				mu.Lock()
				got = append(got, ev)
				mu.Unlock()
			},
		},
	}
	send := func(update map[string]any) {
		raw, err := json.Marshal(map[string]any{"sessionId": sess.sessionID, "update": update})
		if err != nil {
			t.Fatalf("marshal update: %v", err)
		}
		sess.handleNotification("session/update", raw)
	}

	steps := []map[string]any{
		{"title": "Inspect parser", "status": "done"},
		{"title": "Fix rendering", "status": "in_progress"},
		{"title": "Verify tests", "status": "pending"},
	}
	send(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    "tc-steps-1",
		"title":         "Run update_steps",
		"kind":          "other",
		"status":        "in_progress",
		"rawInput":      map[string]any{"steps": steps},
	})
	send(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    "tc-steps-1",
		"status":        "completed",
		"rawInput":      map[string]any{"steps": steps},
	})
	send(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    "22222222-2222-2222-2222-222222222222:tc-child-1",
		"title":         "Run update_steps",
		"status":        "completed",
		"rawInput":      map[string]any{"steps": []map[string]any{{"title": "Child step", "status": "in_progress"}}},
	})
	send(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    "tc-steps-str",
		"title":         "Run update_steps",
		"status":        "completed",
		"rawInput":      map[string]any{"steps": `[{"title":"Stringified step","status":"done"}]`},
	})
	send(map[string]any{
		"sessionUpdate": "plan_update",
		"plan":          map[string]any{"planId": "doc-1", "type": "markdown"},
	})
	send(map[string]any{
		"sessionUpdate": "plan_removed",
		"planId":        "doc-1",
	})

	mu.Lock()
	defer mu.Unlock()
	var plans [][]adapters.PlanStep
	var toolNames []string
	for _, ev := range got {
		if ev.Kind == adapters.EventPlan {
			plans = append(plans, ev.Plan)
		}
		if ev.Kind == adapters.EventToolStart || ev.Kind == adapters.EventToolEnd {
			toolNames = append(toolNames, ev.ToolName)
		}
	}
	if len(toolNames) == 0 || toolNames[0] != "update_steps" {
		t.Fatalf("Run update_steps title must normalize to update_steps, got %v", toolNames)
	}
	if len(plans) != 3 {
		t.Fatalf("expected 3 EventPlan emissions (deduped main, stringified, removed), got %d: %+v", len(plans), plans)
	}
	if len(plans[0]) != 3 || plans[0][0].Content != "Inspect parser" || plans[0][0].Status != "completed" ||
		plans[0][1].Status != "in_progress" || plans[0][2].Status != "pending" {
		t.Fatalf("unexpected first plan: %+v", plans[0])
	}
	if len(plans[1]) != 1 || plans[1][0].Content != "Stringified step" || plans[1][0].Status != "completed" {
		t.Fatalf("stringified steps not extracted: %+v", plans[1])
	}
	if len(plans[2]) != 0 {
		t.Fatalf("plan_removed should emit empty plan, got %+v", plans[2])
	}
}

func TestACPTitleDiscoveryAndSetTitleFallbacks(t *testing.T) {
	ctx := context.Background()
	spec, _ := LookupSpec("opencode")

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var mu sync.Mutex
	var calls []string
	var mode atomic.Int32
	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, params json.RawMessage) (any, *jsonlrpc.RPCError) {
			mu.Lock()
			calls = append(calls, method)
			mu.Unlock()
			switch method {
			case "initialize":
				return map[string]any{"protocolVersion": 1}, nil
			case "session/new":
				return map[string]any{"sessionId": "acp-title-1", "title": "Initial ACP Title"}, nil
			case "session/set_title":
				if mode.Load() == 0 {
					return map[string]any{}, nil
				}
				return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "not found"}
			case "_session/rename":
				if mode.Load() == 1 {
					return map[string]any{}, nil
				}
				return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "not found"}
			default:
				return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "not found"}
			}
		},
	})
	defer func() { _ = srv.Close() }()

	titleCh := make(chan string, 8)
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD: `D:\repo`,
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventTitle {
				titleCh <- ev.Detail
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if got := <-titleCh; got != "Initial ACP Title" {
		t.Fatalf("initial title = %q, want Initial ACP Title", got)
	}

	if err := srv.Notify("session/update", map[string]any{
		"sessionId": "acp-title-1",
		"update": map[string]any{
			"sessionUpdate": "session_info_update",
			"title":         "Updated ACP Title",
		},
	}); err != nil {
		t.Fatalf("notify title: %v", err)
	}
	select {
	case got := <-titleCh:
		if got != "Updated ACP Title" {
			t.Fatalf("session_info_update title = %q, want Updated ACP Title", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for EventTitle from session_info_update")
	}

	if err := srv.Notify("session/update", map[string]any{
		"sessionId": "acp-title-1",
		"update": map[string]any{
			"sessionUpdate": "session_info_update",
			"sessionInfo":   map[string]any{"title": "Nested Info Title"},
		},
	}); err != nil {
		t.Fatalf("notify nested title: %v", err)
	}
	select {
	case got := <-titleCh:
		if got != "Nested Info Title" {
			t.Fatalf("nested sessionInfo title = %q, want Nested Info Title", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for nested sessionInfo EventTitle")
	}

	if err := sess.SetTitle(ctx, "Direct Title"); err != nil {
		t.Fatalf("SetTitle direct: %v", err)
	}
	mode.Store(1)
	if err := sess.SetTitle(ctx, "Fallback Rename Title"); err != nil {
		t.Fatalf("SetTitle _session/rename fallback: %v", err)
	}
	mode.Store(2)
	if err := sess.SetTitle(ctx, "Unsupported Title"); !errors.Is(err, adapters.ErrTitleSyncUnsupported) {
		t.Fatalf("SetTitle unsupported = %v, want ErrTitleSyncUnsupported", err)
	}

	mu.Lock()
	gotCalls := append([]string(nil), calls...)
	mu.Unlock()
	for _, want := range []string{"session/set_title", "_session/rename", "session/rename"} {
		if !slices.Contains(gotCalls, want) {
			t.Fatalf("expected RPC call %q in %v", want, gotCalls)
		}
	}
}

func TestAntigravityLSTitleGetAndUpdateFallback(t *testing.T) {
	ctx := context.Background()
	var gotCSRF, gotUpdatedTitle, gotUpdatedID string
	var mu sync.Mutex

	lsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotCSRF = r.Header.Get("x-antigravity-csrf-token")
		mu.Unlock()
		switch r.URL.Path {
		case "/product.v1.ConversationService/GetConversation":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"conversation": map[string]any{
					"id":          "agy-conv-1",
					"annotations": map[string]any{"title": ""},
					"state":       map[string]any{"summary": "LS Auto Summary"},
				},
			})
		case "/product.v1.ConversationService/UpdateConversation":
			var body struct {
				ConversationID string `json:"conversationId"`
				Annotations    struct {
					Title string `json:"title"`
				} `json:"annotations"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotUpdatedID = body.ConversationID
			gotUpdatedTitle = body.Annotations.Title
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": body.ConversationID})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer lsSrv.Close()

	spec, _ := LookupSpec("antigravity")
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	srv := jsonlrpc.NewPeer(c2sR, s2cW, pipeCloser{r: c2sR, w: s2cW}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": AntigravityServerName, "version": "1.6.0"},
				}, nil
			case "session/new":
				return map[string]any{"sessionId": "agy-conv-1"}, nil
			default:
				return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "not found"}
			}
		},
	})
	defer func() { _ = srv.Close() }()

	titleCh := make(chan string, 4)
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD: t.TempDir(),
		Env: map[string]string{
			"ANTIGRAVITY_LS_ADDRESS": strings.TrimPrefix(lsSrv.URL, "http://"),
			"ANTIGRAVITY_CSRF_TOKEN": "csrf-secret",
		},
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventTitle {
				titleCh <- ev.Detail
			}
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream antigravity: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	if got := <-titleCh; got != "LS Auto Summary" {
		t.Fatalf("LS GetConversation title = %q, want LS Auto Summary", got)
	}
	if err := sess.SetTitle(ctx, "User Renamed Agy"); err != nil {
		t.Fatalf("SetTitle via LS fallback: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotCSRF != "csrf-secret" || gotUpdatedID != "agy-conv-1" || gotUpdatedTitle != "User Renamed Agy" {
		t.Fatalf("UpdateConversation mismatch: csrf=%q id=%q title=%q", gotCSRF, gotUpdatedID, gotUpdatedTitle)
	}
}

func TestACPSubagentTailerUsesConversationIDAndEmitsCompletion(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "transcript.jsonl")
	lines := strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","thinking":"Check files","content":"Working"}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","content":"Message sent to \"parent-conv-1\"."}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","content":"Done summary"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(logFile, []byte(lines), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var mu sync.Mutex
	var events []adapters.SessionEvent
	tailer := newACPSubagentTailer("", func() string { return "parent-conv-1" }, func(ev adapters.SessionEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	defer tailer.stopAll()

	rawOut, _ := json.Marshal(map[string]any{
		"conversationId": "sub-conv-42",
		"logAbsoluteUri": logFile,
	})
	tailer.observeTool("tool-call-1", "invoke_subagent", rawOut)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var sawText, sawDone bool
		for _, ev := range events {
			if ev.ProducerAgentID != "sub-conv-42" {
				mu.Unlock()
				t.Fatalf("ProducerAgentID = %q, want sub-conv-42", ev.ProducerAgentID)
			}
			if ev.Kind == adapters.EventTextDelta && strings.Contains(ev.Delta, "Working") {
				sawText = true
			}
			if ev.Kind == adapters.EventTurnCompleted && ev.StopReason == "done" {
				sawDone = true
			}
		}
		mu.Unlock()
		if sawText && sawDone {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for subagent transcript text and completion; got %d events", len(events))
}

func TestAntigravityWSLProbeLockIsolationTimeoutAndStderr(t *testing.T) {
	if gotHost, gotWSL := antigravityHomeLockKey("", ""), antigravityHomeLockKey("Ubuntu-24.04-F", ""); gotHost == gotWSL {
		t.Fatalf("WSL probe must not share host home lock: host=%q wsl=%q", gotHost, gotWSL)
	}
	if got := firstMeaningfulCLIErrorLine("Fetching available models...\nError: token expired\n"); got != "Error: token expired" {
		t.Fatalf("firstMeaningfulCLIErrorLine = %q, want Error: token expired", got)
	}

	dir := t.TempDir()
	var slowCmd string
	if runtime.GOOS == "windows" {
		slowCmd = filepath.Join(dir, "fake-agy-slow.cmd")
		script := "@echo off\r\nping -n 6 127.0.0.1 >nul\r\n"
		if err := os.WriteFile(slowCmd, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		slowCmd = filepath.Join(dir, "fake-agy-slow.sh")
		script := "#!/bin/sh\nsleep 5\n"
		if err := os.WriteFile(slowCmd, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_, err := (&Adapter{Agent: "antigravity", Command: slowCmd}).ProbeModels(ctx, catalog.Scope{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed-out agy ProbeModels must return DeadlineExceeded, got %v", err)
	}
}

func TestACPSubagentParentTranscriptDiscoveryToolsAndSystemMessageCompletion(t *testing.T) {
	dir := t.TempDir()
	parentLog := filepath.Join(dir, "parent-transcript.jsonl")
	childLog := filepath.Join(dir, "child-transcript.jsonl")
	if err := os.WriteFile(parentLog, nil, 0o600); err != nil {
		t.Fatalf("WriteFile parent: %v", err)
	}

	var mu sync.Mutex
	var events []adapters.SessionEvent
	tailer := newACPSubagentTailer("", func() string { return "parent-conv-9" }, func(ev adapters.SessionEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	defer tailer.stopAll()
	tailer.configureParentTranscript(func() string { return parentLog })

	rawIn := json.RawMessage(`{"Role":"Backend Auditor","Prompt":"Check subagent pipeline"}`)
	tailer.observeToolWithInput("call-empty-out-1", "invoke_subagent", rawIn, nil)

	childURI := "file:///" + filepath.ToSlash(childLog)
	receiptPayload, _ := json.Marshal(map[string]any{
		"conversationId": "sub-conv-99",
		"logAbsoluteUri": childURI,
	})
	receiptJSON, _ := json.Marshal("Created the following subagent:\n" + string(receiptPayload))
	parentLines := strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[` +
			`{"name":"invoke_subagent","args":{"Role":"\"Backend Auditor\"","Prompt":"\"Check subagent pipeline\""}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","content":` + string(receiptJSON) + `}`,
	}, "\n") + "\n"
	if err := os.WriteFile(parentLog, []byte(parentLines), 0o600); err != nil {
		t.Fatalf("WriteFile parent launch: %v", err)
	}

	childLines := strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","thinking":"Inspecting pipe",` +
			`"tool_calls":[{"name":"read_file","args":{"Path":"\"auth/token.go\""}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","content":"Created At: 2026-12-30\nCompleted At: 2026-12-30\npackage auth"}`,
	}, "\n") + "\n"
	time.Sleep(80 * time.Millisecond)
	if err := os.WriteFile(childLog, []byte(childLines), 0o600); err != nil {
		t.Fatalf("WriteFile child: %v", err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var sawStart, sawThink, sawToolStart, sawToolEnd bool
		for _, ev := range events {
			if ev.ProducerAgentID != "sub-conv-99" {
				continue
			}
			switch ev.Kind {
			case adapters.EventTurnStarted:
				if ev.ItemID == "call-empty-out-1" {
					sawStart = true
				}
			case adapters.EventThinkingDelta:
				if strings.Contains(ev.Delta, "Inspecting pipe") {
					sawThink = true
				}
			case adapters.EventToolStart:
				if ev.ToolName == "read_file" && ev.FilePath == "auth/token.go" {
					sawToolStart = true
				}
			case adapters.EventToolEnd:
				if ev.ToolName == "read_file" && strings.Contains(string(ev.RawOutput), "package auth") {
					sawToolEnd = true
				}
			}
		}
		mu.Unlock()
		if sawStart && sawThink && sawToolStart && sawToolEnd {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	sysMsg := `{"step_index":3,"type":"SYSTEM_MESSAGE","status":"DONE","content":"<SYSTEM_MESSAGE> sender=sub-conv-99 finished"}` + "\n"
	f, err := os.OpenFile(parentLog, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("OpenFile parent append: %v", err)
	}
	if _, err := f.WriteString(sysMsg); err != nil {
		_ = f.Close()
		t.Fatalf("WriteString sysMsg: %v", err)
	}
	_ = f.Close()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var sawStart, sawToolStart, sawToolEnd, sawDone bool
		for _, ev := range events {
			if ev.ProducerAgentID != "sub-conv-99" {
				continue
			}
			switch ev.Kind {
			case adapters.EventTurnStarted:
				sawStart = sawStart || ev.ItemID == "call-empty-out-1"
			case adapters.EventToolStart:
				sawToolStart = sawToolStart || ev.ToolName == "read_file"
			case adapters.EventToolEnd:
				sawToolEnd = sawToolEnd || ev.ToolName == "read_file"
			case adapters.EventTurnCompleted:
				sawDone = sawDone || ev.StopReason == "done"
			}
		}
		mu.Unlock()
		if sawStart && sawToolStart && sawToolEnd && sawDone {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("missing expected parent/child subagent lifecycle events; got %+v", events)
}

func TestACPSessionLoadEmitsHistoryReplayWithoutLeakingLiveEvents(t *testing.T) {
	spec, ok := LookupSpec("gemini")
	if !ok {
		t.Fatal("gemini spec missing")
	}
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	var srv *jsonlrpc.Peer
	srv = jsonlrpc.NewPeer(c2sR, s2cW, jsonlrpc.StreamCloser(c2sR, s2cW), jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			switch method {
			case "initialize":
				return map[string]any{"protocolVersion": 1, "capabilities": map[string]any{}}, nil
			case "session/load":
				notify := func(update map[string]any) {
					_ = srv.Notify("session/update", map[string]any{
						"sessionId": "gem-sess-1",
						"update":    update,
					})
				}
				notify(map[string]any{
					"sessionUpdate": "user_message_chunk",
					"messageId":     "u-ext-1",
					"content":       map[string]any{"type": "text", "text": "hello "},
				})
				notify(map[string]any{
					"sessionUpdate": "user_message_chunk",
					"messageId":     "u-ext-1",
					"content":       map[string]any{"type": "text", "text": "from cli"},
				})
				notify(map[string]any{
					"sessionUpdate": "agent_thought_chunk",
					"content":       map[string]any{"type": "text", "text": "checking repo"},
				})
				notify(map[string]any{
					"sessionUpdate": "tool_call",
					"toolCallId":    "tc-1",
					"name":          "edit_file",
					"rawInput":      map[string]any{"file_path": "main.go"},
				})
				notify(map[string]any{
					"sessionUpdate": "tool_call_update",
					"toolCallId":    "tc-1",
					"status":        "completed",
					"content": []map[string]any{
						{"type": "diff", "path": "main.go", "oldText": "a\n", "newText": "b\n"},
						{"type": "text", "text": "edited ok"},
					},
				})
				notify(map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"messageId":     "a-ext-1",
					"content":       map[string]any{"type": "text", "text": "all set"},
				})
				notify(map[string]any{
					"sessionUpdate": "usage_update",
					"used":          42000,
					"size":          200000,
				})
				return map[string]any{"sessionId": "gem-sess-1"}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var mu sync.Mutex
	var events []adapters.SessionEvent
	sess, err := OpenWithStream(ctx, s2cR, c2sW, nil, spec, adapters.SessionConfig{
		CWD:       t.TempDir(),
		SessionID: "gem-sess-1",
		OnEvent: func(ev adapters.SessionEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	}, "")
	if err != nil {
		t.Fatalf("OpenWithStream: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	mu.Lock()
	defer mu.Unlock()
	var replayEv *adapters.SessionEvent
	for i := range events {
		if events[i].Kind == adapters.EventTextDelta || events[i].Kind == adapters.EventToolStart {
			t.Fatalf("session/load replay leaked live event: %+v", events[i])
		}
		if events[i].Kind == adapters.EventHistoryReplay {
			replayEv = &events[i]
		}
	}
	if replayEv == nil {
		t.Fatalf("expected EventHistoryReplay after session/load, got %+v", events)
	}
	if len(replayEv.ReplayMessages) != 4 {
		t.Fatalf("replay count = %d, want 4 (user, thought, tool, assistant): %+v",
			len(replayEv.ReplayMessages), replayEv.ReplayMessages)
	}
	if replayEv.ReplayMessages[0].Role != "user" || replayEv.ReplayMessages[0].Blocks[0].Text != "hello from cli" {
		t.Fatalf("unexpected user replay msg: %+v", replayEv.ReplayMessages[0])
	}
	if replayEv.ReplayMessages[1].Role != "reasoning" || replayEv.ReplayMessages[1].Blocks[0].Text != "checking repo" {
		t.Fatalf("unexpected thought replay msg: %+v", replayEv.ReplayMessages[1])
	}
	toolBlk := replayEv.ReplayMessages[2].Blocks[0]
	if toolBlk.ToolName != "edit_file" || toolBlk.FilePath != "main.go" ||
		!strings.Contains(toolBlk.Output, "edited ok") || toolBlk.DiffPatch == "" {
		t.Fatalf("unexpected tool replay block: %+v", toolBlk)
	}
	if replayEv.ReplayMessages[3].Role != "assistant" || replayEv.ReplayMessages[3].Blocks[0].Text != "all set" {
		t.Fatalf("unexpected assistant replay msg: %+v", replayEv.ReplayMessages[3])
	}
	if replayEv.Usage == nil || replayEv.Usage.TotalTokens != 42000 || replayEv.Usage.ContextWindow != 200000 {
		t.Fatalf("expected replay Usage (42000/200000), got %+v", replayEv.Usage)
	}
}

func TestHandleElicitationAcceptEmptyCancelAndDecline(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		dec        adapters.InboundDecision
		wantAction string
		wantEmpty  bool
	}{
		{name: "accept_empty_map", dec: adapters.InboundDecision{Allow: true}, wantAction: "accept", wantEmpty: true},
		{name: "cancel_action", dec: adapters.InboundDecision{Cancel: true}, wantAction: "cancel"},
		{name: "decline_action", dec: adapters.InboundDecision{Allow: false}, wantAction: "decline"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{cfg: adapters.SessionConfig{
				OnInboundRequest: func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error) {
					return tc.dec, nil
				},
			}}
			raw, rpcErr := s.handleElicitationRequest(ctx, json.RawMessage(`1`), json.RawMessage(`{"mode":"form"}`))
			if rpcErr != nil {
				t.Fatalf("rpcErr = %v", rpcErr)
			}
			m, ok := raw.(map[string]any)
			if !ok || m["action"] != tc.wantAction {
				t.Fatalf("reply = %#v, want action=%q", raw, tc.wantAction)
			}
			if tc.wantEmpty {
				content, ok := m["content"].(map[string]any)
				if !ok || content == nil {
					t.Fatalf("accepted empty elicitation content = %#v, want non-nil map", m["content"])
				}
			}
		})
	}
}

func TestACPSubagentTailerAdaptiveBackoffAndReset(t *testing.T) {
	base, maxD := (&acpSubagentTailer{}).pollBounds()
	if base != acpSubagentPollInterval || maxD != acpSubagentMaxPollInterval {
		t.Fatalf("default pollBounds = (%v, %v), want (%v, %v)", base, maxD, acpSubagentPollInterval, acpSubagentMaxPollInterval)
	}
	shortBase, shortMax := (&acpSubagentTailer{pollEvery: 15 * time.Millisecond}).pollBounds()
	if shortBase != 15*time.Millisecond || shortMax != 15*time.Millisecond {
		t.Fatalf("short pollBounds = (%v, %v), want (15ms, 15ms)", shortBase, shortMax)
	}
	if got := nextACPPollBackoff(400*time.Millisecond, 400*time.Millisecond, 2*time.Second); got != 800*time.Millisecond {
		t.Fatalf("backoff step 1 = %v, want 800ms", got)
	}
	if got := nextACPPollBackoff(1600*time.Millisecond, 400*time.Millisecond, 2*time.Second); got != 2*time.Second {
		t.Fatalf("backoff cap = %v, want 2s", got)
	}

	logFile := filepath.Join(t.TempDir(), "sub-backoff.jsonl")
	if err := os.WriteFile(logFile, []byte(`{"step_index":1,"type":"PLANNER_RESPONSE","content":"first"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evCh := make(chan string, 8)
	tailer := newACPSubagentTailer("", func() string { return "p-bo" }, func(ev adapters.SessionEvent) {
		if ev.Kind == adapters.EventTextDelta {
			evCh <- ev.Delta
		}
	})
	tailer.pollEvery = 15 * time.Millisecond
	tailer.maxPollEvery = 60 * time.Millisecond
	defer tailer.stopAll()

	rawOut, _ := json.Marshal(map[string]any{"conversationId": "sub-bo", "logAbsoluteUri": logFile})
	tailer.observeTool("tc-bo", "invoke_subagent", rawOut)

	select {
	case d := <-evCh:
		if d != "first" {
			t.Fatalf("first delta = %q, want first", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first delta")
	}

	time.Sleep(110 * time.Millisecond)
	f, err := os.OpenFile(logFile, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"step_index":2,"type":"PLANNER_RESPONSE","content":"second"}` + "\n")
	_ = f.Close()

	select {
	case d := <-evCh:
		if d != "second" {
			t.Fatalf("second delta = %q, want second", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second delta after backoff")
	}
}

func TestACPSubagentTailerPreservesAliasAndNameOnCompletion(t *testing.T) {
	var events []adapters.SessionEvent
	tailer := newACPSubagentTailer("", func() string { return "p-meta" }, func(ev adapters.SessionEvent) {
		events = append(events, ev)
	})
	defer tailer.stopAll()

	tailer.emitSubagentRunning("286fc3b8-56d2-4d71-ab9a-2fd24b0e4e24", "call-sub-1", "Core Edge Plugins Simplifier")
	tailer.emitSubagentCompleted("286fc3b8-56d2-4d71-ab9a-2fd24b0e4e24", "done")

	if len(events) != 2 {
		t.Fatalf("events count = %d, want 2: %+v", len(events), events)
	}
	doneEv := events[1]
	if doneEv.Kind != adapters.EventTurnCompleted ||
		doneEv.ProducerAgentID != "286fc3b8-56d2-4d71-ab9a-2fd24b0e4e24" ||
		doneEv.ItemID != "call-sub-1" ||
		doneEv.Detail != "Core Edge Plugins Simplifier" ||
		doneEv.StopReason != "done" {
		t.Fatalf("unexpected completion event: %+v", doneEv)
	}
}

func TestACPSubagentTailerWorkflowParentTranscriptAndChildFinish(t *testing.T) {
	if got := normalizeACPToolTitleName("Run run_workflow"); got != "run_workflow" {
		t.Fatalf("normalizeACPToolTitleName(Run run_workflow) = %q, want run_workflow", got)
	}

	root := t.TempDir()
	brainRoot := filepath.Join(root, "brain")
	parentID := "3329a0a6-8d0b-4069-a7c0-e1cb76a8ac4d"
	c1 := "de1af0ee-8fab-4eda-8a49-d04d95e7912d"
	c2 := "ab0b3618-dae5-49a1-9457-85499d69c2c9"
	c3 := "ca01ccc9-d805-4da8-ad08-f96ec7b02d2a"
	cmdChild := "11111111-2222-3333-4444-555555555555"

	parentLog := filepath.Join(brainRoot, parentID, ".system_generated", "logs", "transcript.jsonl")
	tasksDir := filepath.Join(brainRoot, parentID, ".system_generated", "tasks")
	cmdTaskLog := filepath.Join(tasksDir, "task-10.log")
	wfTaskLog := filepath.Join(tasksDir, "task-11.log")
	c1Log := filepath.Join(brainRoot, c1, ".system_generated", "logs", "transcript.jsonl")
	c2Log := filepath.Join(brainRoot, c2, ".system_generated", "logs", "transcript.jsonl")
	c3Log := filepath.Join(brainRoot, c3, ".system_generated", "logs", "transcript.jsonl")

	for _, dir := range []string{
		filepath.Dir(parentLog), tasksDir,
		filepath.Dir(c1Log), filepath.Dir(c2Log), filepath.Dir(c3Log),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(parentLog, nil, 0o600); err != nil {
		t.Fatalf("WriteFile parent: %v", err)
	}
	if err := os.WriteFile(cmdTaskLog, []byte("- [agent:self] Fake Cmd Agent: running ("+cmdChild+")\n"), 0o600); err != nil {
		t.Fatalf("WriteFile cmd task log: %v", err)
	}

	var mu sync.Mutex
	var events []adapters.SessionEvent
	tailer := newACPSubagentTailer("", func() string { return parentID }, func(ev adapters.SessionEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	tailer.pollEvery = 15 * time.Millisecond
	tailer.maxPollEvery = 40 * time.Millisecond
	defer tailer.stopAll()
	tailer.configureParentTranscript(func() string { return parentLog })

	tailer.observeToolWithInput("call-wf-1", "run_workflow", json.RawMessage(`{"Description":"Delphi Idea-Spark"}`), nil)

	cmdURI := "file:///" + filepath.ToSlash(cmdTaskLog)
	wfURI := "file:///" + filepath.ToSlash(wfTaskLog)
	cmdContent, _ := json.Marshal("Created At: 2027-01-02\nTool is running as a background task with task id: " +
		parentID + "/task-10\nTask logs are available at: " + cmdURI)
	wfContent, _ := json.Marshal("Created At: 2027-01-02\nTool is running as a background task with task id: " +
		parentID + "/task-11\nTask Description: Delphi\nTask logs are available at: " + wfURI)
	parentLines := strings.Join([]string{
		`{"step_index":9,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[` +
			`{"name":"run_command","args":{"CommandLine":"\"sleep 1\""}},` +
			`{"name":"run_workflow","args":{"Description":"\"Delphi\""}}]}`,
		`{"step_index":10,"type":"GENERIC","status":"RUNNING","content":` + string(cmdContent) + `}`,
		`{"step_index":11,"type":"GENERIC","status":"RUNNING","content":` + string(wfContent) + `}`,
	}, "\n") + "\n"
	if err := os.WriteFile(parentLog, []byte(parentLines), 0o600); err != nil {
		t.Fatalf("WriteFile parent launch: %v", err)
	}

	phase1Log := strings.Join([]string{
		"- [phase] step2-ideate",
		"- [agent:self] Ideator 1 (Track A): running (" + c1 + ")",
		"- [agent:self] Ideator 2 (Track B): running (" + c2 + ")",
	}, "\n") + "\n"
	if err := os.WriteFile(wfTaskLog, []byte(phase1Log), 0o600); err != nil {
		t.Fatalf("WriteFile wf phase1: %v", err)
	}

	c1Lines := strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","thinking":"Drafting Track A",` +
			`"tool_calls":[{"name":"read_file","args":{"Path":"\"idea.md\""}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","content":"Created At: 2027-01-02\n# Idea"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"finish","args":{"summary":"\"ok\""}}]}`,
		`{"step_index":4,"type":"GENERIC","status":"DONE","content":"Created At: 2027-01-02\nTask is complete."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(c1Log, []byte(c1Lines), 0o600); err != nil {
		t.Fatalf("WriteFile c1: %v", err)
	}
	c2Lines := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","content":"partial draft"}` + "\n"
	if err := os.WriteFile(c2Log, []byte(c2Lines), 0o600); err != nil {
		t.Fatalf("WriteFile c2: %v", err)
	}

	waitFor := func(cond func([]adapters.SessionEvent) bool, msg string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			snap := append([]adapters.SessionEvent(nil), events...)
			mu.Unlock()
			if cond(snap) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("%s; got events=%+v", msg, events)
	}

	waitFor(func(evs []adapters.SessionEvent) bool {
		var c1Start, c1Tool, c1Done, c2Start, c2Text bool
		for _, ev := range evs {
			switch ev.ProducerAgentID {
			case c1:
				if ev.Kind == adapters.EventTurnStarted && ev.Detail == "Ideator 1 (Track A)" {
					c1Start = true
				}
				if ev.Kind == adapters.EventToolEnd && ev.ToolName == "read_file" {
					c1Tool = true
				}
				if ev.Kind == adapters.EventTurnCompleted && ev.StopReason == "done" {
					c1Done = true
				}
			case c2:
				if ev.Kind == adapters.EventTurnStarted && ev.Detail == "Ideator 2 (Track B)" {
					c2Start = true
				}
				if ev.Kind == adapters.EventTextDelta && strings.Contains(ev.Delta, "partial draft") {
					c2Text = true
				}
			}
		}
		return c1Start && c1Tool && c1Done && c2Start && c2Text
	}, "expected phase1 workflow agents and c1 finish completion")

	phase2Log := strings.Join([]string{
		"- [phase] step2-ideate",
		`- [agent:self] Ideator 1 (Track A): done (` + c1 + `): {"summary":"ok"}`,
		`- [agent:self] Ideator 2 (Track B): error (` + c2 + `): ended without calling finish`,
		"- [phase] step3-review",
		"- [agent:research] Phase 3: Reviewer: running (" + c3 + ")",
	}, "\n") + "\n"
	if err := os.WriteFile(wfTaskLog, []byte(phase2Log), 0o600); err != nil {
		t.Fatalf("WriteFile wf phase2: %v", err)
	}
	if err := os.WriteFile(c3Log, []byte(`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","thinking":"Reviewing"}`+"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile c3: %v", err)
	}

	waitFor(func(evs []adapters.SessionEvent) bool {
		var c2Failed, c3Start, c3Think bool
		for _, ev := range evs {
			switch ev.ProducerAgentID {
			case c2:
				if ev.Kind == adapters.EventTurnCompleted && ev.StopReason == "failed" {
					c2Failed = true
				}
			case c3:
				if ev.Kind == adapters.EventTurnStarted && ev.Detail == "Phase 3: Reviewer" {
					c3Start = true
				}
				if ev.Kind == adapters.EventThinkingDelta && strings.Contains(ev.Delta, "Reviewing") {
					c3Think = true
				}
			}
		}
		return c2Failed && c3Start && c3Think
	}, "expected c2 error upgrade and c3 start")

	sysCancel := `{"step_index":12,"type":"SYSTEM_MESSAGE","status":"DONE","content":"<SYSTEM_MESSAGE> sender=` +
		parentID + `/task-11 was cancelled"}` + "\n"
	f, err := os.OpenFile(parentLog, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("OpenFile parent append: %v", err)
	}
	_, _ = f.WriteString(sysCancel)
	_ = f.Close()

	waitFor(func(evs []adapters.SessionEvent) bool {
		for _, ev := range evs {
			if ev.ProducerAgentID == c3 && ev.Kind == adapters.EventTurnCompleted && ev.StopReason == "stopped" {
				return true
			}
		}
		return false
	}, "expected c3 stopped completion from workflow SYSTEM_MESSAGE")

	mu.Lock()
	defer mu.Unlock()
	for _, ev := range events {
		if ev.ProducerAgentID == cmdChild {
			t.Fatalf("non-workflow run_command task log must not emit subagent events: %+v", ev)
		}
	}
}

func TestACPSubagentTailerWorkflowResumeFromParentTailAndWSL(t *testing.T) {
	wslFakeRoot := t.TempDir()
	origRootFn := acpWSLDistroRootFunc
	acpWSLDistroRootFunc = func(distro string) string {
		if distro == "Ubuntu-24.04-F" {
			return wslFakeRoot
		}
		return origRootFn(distro)
	}
	defer func() { acpWSLDistroRootFunc = origRootFn }()

	parentID := "4429a0a6-8d0b-4069-a7c0-e1cb76a8ac4d"
	oldChild := "aaaaaaaa-1111-2222-3333-444444444444"
	doneChild := "bbbbbbbb-1111-2222-3333-444444444444"
	liveChild := "cccccccc-1111-2222-3333-444444444444"

	brainRoot := filepath.Join(wslFakeRoot, "home", "xu", ".gemini", "antigravity-cli", "brain")
	parentLog := filepath.Join(brainRoot, parentID, ".system_generated", "logs", "transcript.jsonl")
	tasksDir := filepath.Join(brainRoot, parentID, ".system_generated", "tasks")
	oldTaskLog := filepath.Join(tasksDir, "task-1.log")
	liveTaskLog := filepath.Join(tasksDir, "task-2.log")
	doneChildLog := filepath.Join(brainRoot, doneChild, ".system_generated", "logs", "transcript.jsonl")
	liveChildLog := filepath.Join(brainRoot, liveChild, ".system_generated", "logs", "transcript.jsonl")

	for _, dir := range []string{filepath.Dir(parentLog), tasksDir, filepath.Dir(doneChildLog), filepath.Dir(liveChildLog)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(oldTaskLog, []byte("- [agent:self] Stale Worker: running ("+oldChild+")\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	doneLine := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","thinking":"Phase1 work"}` + "\n"
	if err := os.WriteFile(doneChildLog, []byte(doneLine), 0o600); err != nil {
		t.Fatal(err)
	}
	liveLine := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","thinking":"Phase2 work"}` + "\n"
	if err := os.WriteFile(liveChildLog, []byte(liveLine), 0o600); err != nil {
		t.Fatal(err)
	}
	liveLogBody := strings.Join([]string{
		"- [phase] step1",
		`- [agent:self] Phase 1 Worker: done (` + doneChild + `): {"ok":true}`,
		"- [phase] step2",
		"- [agent:self] Phase 2 Worker: running (" + liveChild + ")",
	}, "\n") + "\n"
	if err := os.WriteFile(liveTaskLog, []byte(liveLogBody), 0o600); err != nil {
		t.Fatal(err)
	}

	oldURI := "file:///home/xu/.gemini/antigravity-cli/brain/" + parentID + "/.system_generated/tasks/task-1.log"
	liveURI := "file:///home/xu/.gemini/antigravity-cli/brain/" + parentID + "/.system_generated/tasks/task-2.log"
	oldGeneric, _ := json.Marshal("Tool is running as a background task with task id: " + parentID + "/task-1\nTask logs are available at: " + oldURI)
	liveGeneric, _ := json.Marshal("Tool is running as a background task with task id: " + parentID + "/task-2\nTask logs are available at: " + liveURI)
	parentBody := strings.Join([]string{
		`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_workflow","args":{}}]}`,
		`{"step_index":1,"type":"GENERIC","status":"RUNNING","content":` + string(oldGeneric) + `}`,
		`{"step_index":2,"type":"SYSTEM_MESSAGE","status":"DONE","content":"sender=` + parentID + `/task-1 finished"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_workflow","args":{}}]}`,
		`{"step_index":4,"type":"GENERIC","status":"RUNNING","content":` + string(liveGeneric) + `}`,
	}, "\n") + "\n"
	if err := os.WriteFile(parentLog, []byte(parentBody), 0o600); err != nil {
		t.Fatal(err)
	}

	if bad, _ := deriveWorkflowChildLogPath(liveTaskLog, wslFakeRoot, "../escape"); bad != "" {
		t.Fatalf("expected traversal child ID rejected, got %q", bad)
	}

	var mu sync.Mutex
	var events []adapters.SessionEvent
	tailer := newACPSubagentTailer("Ubuntu-24.04-F", func() string { return parentID }, func(ev adapters.SessionEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	tailer.pollEvery = 15 * time.Millisecond
	tailer.maxPollEvery = 40 * time.Millisecond
	defer tailer.stopAll()
	tailer.configureParentTranscript(func() string { return parentLog })

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var doneThinkIdx, doneEndIdx, liveStart, liveThink int = -1, -1, -1, -1
		for i, ev := range events {
			switch ev.ProducerAgentID {
			case oldChild:
				mu.Unlock()
				t.Fatalf("completed workflow task-1 must not be resumed: %+v", ev)
			case doneChild:
				if ev.Kind == adapters.EventThinkingDelta {
					doneThinkIdx = i
				}
				if ev.Kind == adapters.EventTurnCompleted && ev.StopReason == "done" {
					doneEndIdx = i
				}
			case liveChild:
				if ev.Kind == adapters.EventTurnStarted && ev.Detail == "Phase 2 Worker" {
					liveStart = i
				}
				if ev.Kind == adapters.EventThinkingDelta {
					liveThink = i
				}
			}
		}
		mu.Unlock()
		if doneThinkIdx >= 0 && doneEndIdx > doneThinkIdx && liveStart >= 0 && liveThink >= 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	finalBody := strings.Join([]string{
		"- [phase] step1",
		`- [agent:self] Phase 1 Worker: done (` + doneChild + `): {"ok":true}`,
		"- [phase] step2",
		`- [agent:self] Phase 2 Worker: done (` + liveChild + `): {"ok":true}`,
		"Output:",
		`{"ok":true}`,
	}, "\n") + "\n"
	if err := os.WriteFile(liveTaskLog, []byte(finalBody), 0o600); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		var doneThinkIdx, doneEndIdx, liveEndIdx int = -1, -1, -1
		for i, ev := range events {
			if ev.ProducerAgentID == doneChild && ev.Kind == adapters.EventThinkingDelta {
				doneThinkIdx = i
			}
			if ev.ProducerAgentID == doneChild && ev.Kind == adapters.EventTurnCompleted && ev.StopReason == "done" {
				doneEndIdx = i
			}
			if ev.ProducerAgentID == liveChild && ev.Kind == adapters.EventTurnCompleted && ev.StopReason == "done" {
				liveEndIdx = i
			}
		}
		mu.Unlock()
		if doneThinkIdx >= 0 && doneEndIdx > doneThinkIdx && liveEndIdx >= 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("expected resumed WSL workflow to drain doneChild before completion and finish liveChild; got %+v", events)
}
