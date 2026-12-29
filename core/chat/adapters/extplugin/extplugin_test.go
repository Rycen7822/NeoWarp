package extplugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
)

func TestExtPluginHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_EXTPLUGIN_HELPER") != "1" {
		return
	}
	runHelperPlugin()
	os.Exit(0)
}

type helperRPCRequest struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func runHelperPlugin() {
	mode := strings.TrimSpace(os.Getenv("EXTPLUGIN_HELPER_MODE"))
	traceFile := strings.TrimSpace(os.Getenv("EXTPLUGIN_TRACE_FILE"))
	exitFile := strings.TrimSpace(os.Getenv("EXTPLUGIN_EXIT_FILE"))

	if mode == "crash-on-start" {
		_, _ = fmt.Fprintln(os.Stderr, "helper fatal startup error: missing api key")
		os.Exit(2)
	}

	var writeMu sync.Mutex
	writeJSON := func(v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(raw, '\n'))
		writeMu.Unlock()
	}
	reply := func(id json.RawMessage, result any) {
		if result == nil {
			result = map[string]any{}
		}
		writeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	notify := func(method string, params any) {
		writeJSON(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	}

	var traceMu sync.Mutex
	recordTrace := func(entry string) {
		if traceFile == "" {
			return
		}
		traceMu.Lock()
		defer traceMu.Unlock()
		f, err := os.OpenFile(traceFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintln(f, entry)
		_ = f.Close()
	}

	var pendingMu sync.Mutex
	pendingInbound := make(map[string]chan respondInboundParams)
	var sendWG sync.WaitGroup

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req helperRPCRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		recordTrace(req.Method)

		switch req.Method {
		case MethodInitialize:
			if mode == "bad-protocol" {
				reply(req.ID, map[string]any{"protocol_version": 99, "server": "bad-helper"})
				continue
			}
			reply(req.ID, map[string]any{
				"protocol_version": 1,
				"server":           "mock-ext-harness",
				"server_version":   "0.1.0",
				"default_model":    "mock-model-1",
				"models": []catalog.ModelInfo{
					{ID: "mock-model-1", DisplayName: "Mock Model 1", Efforts: []string{"low", "high"}},
					{ID: "mock-model-2", DisplayName: "Mock Model 2"},
				},
			})

		case MethodSessionOpen:
			reply(req.ID, map[string]any{
				"session_id": "ext-sess-42",
				"model":      "mock-model-1",
				"mode":       "ask",
			})

		case MethodSessionSend:
			reqID := append(json.RawMessage(nil), req.ID...)
			rawParams := append(json.RawMessage(nil), req.Params...)
			sendWG.Add(1)
			go func() {
				defer sendWG.Done()
				var p sendParams
				_ = json.Unmarshal(rawParams, &p)
				if mode == "drop-stream" && strings.Contains(p.Text, "trigger-drop") {
					os.Exit(1)
				}
				notify(NotificationSessionEvent, map[string]any{
					"session_id": "ext-sess-42",
					"event": adapters.SessionEvent{
						Kind:   adapters.EventTurnStarted,
						TurnID: "turn-1",
					},
				})
				notify(NotificationSessionEvent, adapters.SessionEvent{
					Kind:   adapters.EventTextDelta,
					TurnID: "turn-1",
					Delta:  "hello ",
				})

				if strings.Contains(p.Text, "need-approval") {
					ch := make(chan respondInboundParams, 1)
					pendingMu.Lock()
					pendingInbound["req-approve-1"] = ch
					pendingMu.Unlock()

					notify(NotificationSessionInbound, map[string]any{
						"session_id": "ext-sess-42",
						"request": adapters.InboundRequest{
							RequestID: "req-approve-1",
							Kind:      "tool_approval",
							ToolName:  "shell",
							ToolUseID: "tool-1",
							Payload:   json.RawMessage(`{"cmd":"echo ok"}`),
						},
					})

					select {
					case dec := <-ch:
						tag := "denied:" + dec.Decision.Reason
						if dec.Decision.Allow {
							tag = "approved:" + dec.Decision.OptionID
						}
						notify(NotificationSessionEvent, adapters.SessionEvent{
							Kind:   adapters.EventTextDelta,
							TurnID: "turn-1",
							Delta:  tag + " ",
						})
					case <-time.After(5 * time.Second):
						notify(NotificationSessionEvent, adapters.SessionEvent{
							Kind:    adapters.EventError,
							TurnID:  "turn-1",
							IsError: true,
							Detail:  "inbound timeout",
						})
					}
				}

				notify(NotificationSessionEvent, adapters.SessionEvent{
					Kind:   adapters.EventTextDelta,
					TurnID: "turn-1",
					Delta:  "world",
				})
				notify(NotificationSessionEvent, adapters.SessionEvent{
					Kind:   adapters.EventUsage,
					TurnID: "turn-1",
					Usage: &adapters.TokenUsage{
						InputTokens:  12,
						OutputTokens: 34,
						TotalTokens:  46,
					},
				})
				notify(NotificationSessionEvent, adapters.SessionEvent{
					Kind:       adapters.EventTurnCompleted,
					TurnID:     "turn-1",
					StopReason: "end_turn",
				})
				reply(reqID, map[string]any{"ok": true})
			}()

		case MethodSessionRespondInbound:
			var p respondInboundParams
			_ = json.Unmarshal(req.Params, &p)
			pendingMu.Lock()
			ch := pendingInbound[p.RequestID]
			delete(pendingInbound, p.RequestID)
			pendingMu.Unlock()
			if ch != nil {
				ch <- p
			}
			reply(req.ID, map[string]any{"ok": true})

		case MethodSessionCompact:
			notify(NotificationSessionEvent, adapters.SessionEvent{
				Kind:   adapters.EventCompactionStart,
				Detail: "compacting",
			})
			notify(NotificationSessionEvent, adapters.SessionEvent{
				Kind:   adapters.EventCompaction,
				Detail: "compacted",
			})
			reply(req.ID, map[string]any{"ok": true})

		case MethodSessionListCommands:
			reply(req.ID, map[string]any{
				"commands": []adapters.SlashCommand{
					{Name: "/deploy", Description: "Deploy app", Source: "plugin"},
					{Name: "/status", Description: "Check status", Source: "plugin"},
				},
			})

		case MethodSessionSetModel,
			MethodSessionSetMode,
			MethodSessionSetPlanMode,
			MethodSessionSetReasoning,
			MethodSessionRevert,
			MethodSessionInterrupt:
			reply(req.ID, map[string]any{"ok": true})

		case MethodSessionSetTitle:
			var p struct {
				Title string `json:"title"`
			}
			_ = json.Unmarshal(req.Params, &p)
			notify(NotificationSessionEvent, adapters.SessionEvent{
				Kind:   adapters.EventTitle,
				Detail: p.Title,
			})
			reply(req.ID, map[string]any{"ok": true})

		case MethodSessionClose:
			if mode == "hang-on-close" {
				time.Sleep(30 * time.Second)
				continue
			}
			sendWG.Wait()
			reply(req.ID, map[string]any{"ok": true})
			if exitFile != "" {
				_ = os.WriteFile(exitFile, []byte("EXITED\n"), 0o600)
			}
			os.Exit(0)
		}
	}
	sendWG.Wait()
	if mode == "hang-on-close" {
		time.Sleep(30 * time.Second)
	}
}

func writeTestManifestFile(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir manifest dir: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write manifest %s: %v", path, err)
	}
}

func TestManifestDiscoveryAliasesMalformedAndHotReload(t *testing.T) {
	t.Cleanup(func() { _, _ = SetPluginDir("") })

	dataDir := t.TempDir()
	adaptersDir := PluginDir(dataDir)

	bomValid := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{
		"protocol_version": 1,
		"id": "Acme-Coder",
		"display_name": "Acme Coder",
		"aliases": ["acme", "AC"],
		"command": "acme-cli",
		"args": ["--stdio"],
		"env": {"ACME_MODE": "rpc"},
		"workdir_mode": "session",
		"capabilities": {
			"streaming": true,
			"compaction": true,
			"plan_mode": true,
			"model_selection": true,
			"mode_selection": true,
			"reasoning": true,
			"rewind": true,
			"commands": true
		}
	}`)...)
	writeTestManifestFile(t, filepath.Join(adaptersDir, "01-acme.json"), bomValid)
	writeTestManifestFile(t, filepath.Join(adaptersDir, "02-malformed.json"), []byte(`{"protocol_version": 1, "id": broken`))
	writeTestManifestFile(t, filepath.Join(adaptersDir, "03-reserved.json"), []byte(`{
		"protocol_version": 1,
		"id": "codex",
		"command": "fake-codex"
	}`))
	writeTestManifestFile(t, filepath.Join(adaptersDir, "04-reserved-alias.json"), []byte(`{
		"protocol_version": 1,
		"id": "sneaky",
		"aliases": ["claude"],
		"command": "sneaky-cli"
	}`))
	writeTestManifestFile(t, filepath.Join(adaptersDir, "05-traversal.json"), []byte(`{
		"protocol_version": 1,
		"id": "evil-trav",
		"command": "../../bin/evil"
	}`))
	writeTestManifestFile(t, filepath.Join(adaptersDir, "06-bad-proto.json"), []byte(`{
		"protocol_version": 2,
		"id": "future-agent",
		"command": "future-cli"
	}`))
	writeTestManifestFile(t, filepath.Join(adaptersDir, "07-override-builtin.json"), []byte(`{
		"protocol_version": 1,
		"id": "codex",
		"display_name": "Custom Codex Override",
		"command": "custom-codex",
		"override_builtin": true
	}`))

	outsideTarget := filepath.Join(dataDir, "outside.json")
	writeTestManifestFile(t, outsideTarget, []byte(`{
		"protocol_version": 1,
		"id": "symlinked-agent",
		"command": "sym-cli"
	}`))
	symlinkCreated := os.Symlink(outsideTarget, filepath.Join(adaptersDir, "08-link.json")) == nil

	count, err := SetPluginDir(dataDir)
	if err == nil {
		t.Fatal("expected aggregated error for malformed/reserved/traversal/protocol manifests, got nil")
	}
	if !errors.Is(err, ErrReservedID) {
		t.Fatalf("expected ErrReservedID in aggregated error, got: %v", err)
	}
	if !errors.Is(err, ErrUnsupportedProtocol) {
		t.Fatalf("expected ErrUnsupportedProtocol in aggregated error, got: %v", err)
	}
	if !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("expected ErrInvalidManifest in aggregated error, got: %v", err)
	}
	if count != 2 {
		t.Fatalf("loaded count = %d, want 2 (acme-coder + override codex)", count)
	}

	if symlinkCreated {
		if _, ok := Lookup("symlinked-agent"); ok {
			t.Fatal("symlinked manifest must be skipped")
		}
	}

	m, ok := Lookup("ACME")
	if !ok {
		t.Fatal("expected Lookup by alias ACME to succeed")
	}
	if m.ID != "acme-coder" || m.DisplayName != "Acme Coder" {
		t.Fatalf("unexpected manifest from alias lookup: %+v", m)
	}
	m.Args = append(m.Args, "--mutated")
	m2, ok := Lookup("ac")
	if !ok || len(m2.Args) != 1 || m2.Args[0] != "--stdio" {
		t.Fatalf("registry manifest was mutated by caller copy: %+v", m2)
	}

	adp, ok := NewAdapter("acme")
	if !ok || adp == nil {
		t.Fatal("NewAdapter(acme) returned false")
	}
	desc := adp.Descriptor()
	if err := desc.Validate(); err != nil {
		t.Fatalf("Descriptor().Validate(): %v", err)
	}
	if desc.Provider != "acme-coder" || !desc.Capabilities.PlanMode || !desc.Capabilities.RewindMode {
		t.Fatalf("unexpected descriptor: %+v", desc)
	}

	ov, ok := Lookup("codex")
	if !ok || !ov.OverrideBuiltin || ov.DisplayName != "Custom Codex Override" {
		t.Fatalf("expected opt-in override_builtin manifest for codex, got (%+v, %v)", ov, ok)
	}

	if _, ok := Lookup("sneaky"); ok {
		t.Fatal("manifest with reserved alias without override_builtin must not register")
	}

	list := List()
	if len(list) != 2 || list[0].ID != "acme-coder" || list[1].ID != "codex" {
		t.Fatalf("List() = %+v, want sorted [acme-coder codex]", list)
	}

	writeTestManifestFile(t, filepath.Join(adaptersDir, "01-acme.json"), []byte(`{
		"protocol_version": 1,
		"id": "acme-coder",
		"display_name": "Acme Coder v2",
		"aliases": ["acme2"],
		"command": "acme-cli-v2"
	}`))
	writeTestManifestFile(t, filepath.Join(adaptersDir, "09-beta.json"), []byte(`{
		"protocol_version": 1,
		"id": "beta-harness",
		"aliases": ["beta"],
		"command": "beta-cli"
	}`))
	_ = os.Remove(filepath.Join(adaptersDir, "02-malformed.json"))
	_ = os.Remove(filepath.Join(adaptersDir, "03-reserved.json"))
	_ = os.Remove(filepath.Join(adaptersDir, "04-reserved-alias.json"))
	_ = os.Remove(filepath.Join(adaptersDir, "05-traversal.json"))
	_ = os.Remove(filepath.Join(adaptersDir, "06-bad-proto.json"))

	reloaded, rerr := Reload()
	if rerr != nil {
		t.Fatalf("Reload() unexpected error: %v", rerr)
	}
	if reloaded != 3 {
		t.Fatalf("Reload() count = %d, want 3", reloaded)
	}
	if _, ok := Lookup("acme"); ok {
		t.Fatal("stale alias acme should be removed after Reload()")
	}
	updated, ok := Lookup("acme2")
	if !ok || updated.DisplayName != "Acme Coder v2" || updated.Command != "acme-cli-v2" {
		t.Fatalf("Reload() did not update acme-coder: (%+v, %v)", updated, ok)
	}
	if _, ok := Lookup("beta"); !ok {
		t.Fatal("Reload() did not add beta-harness")
	}

	cleared, cerr := SetPluginDir("")
	if cerr != nil || cleared != 0 || len(List()) != 0 {
		t.Fatalf("SetPluginDir('') = (%d, %v), list=%d", cleared, cerr, len(List()))
	}

	emptyDataDir := t.TempDir()
	if n, err := SetPluginDir(emptyDataDir); err != nil || n != 0 {
		t.Fatalf("SetPluginDir(empty) = (%d, %v), want (0, nil)", n, err)
	}
	writeTestManifestFile(t, filepath.Join(PluginDir(emptyDataDir), "late.json"), []byte(`{
		"protocol_version": 1,
		"id": "late-arrival",
		"command": "late-cli"
	}`))
	if n, err := Reload(); err != nil || n != 1 {
		t.Fatalf("Reload() after creating adapters.d = (%d, %v), want (1, nil)", n, err)
	}
	if _, ok := Lookup("late-arrival"); !ok {
		t.Fatal("expected late-arrival to be discoverable after Reload()")
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = Reload()
				_, _ = Lookup("late-arrival")
				_ = List()
				_, _ = NewAdapter("late-arrival")
			}
		}()
	}
	wg.Wait()
}

func TestRealSubprocessEndToEndRoundTrip(t *testing.T) {
	t.Cleanup(func() { _, _ = SetPluginDir("") })

	dataDir := t.TempDir()
	workDir := t.TempDir()
	traceFile := filepath.Join(workDir, "trace.log")
	exitFile := filepath.Join(workDir, "exited.marker")

	manifestDoc := Manifest{
		ProtocolVersion: ProtocolVersion,
		ID:              "mock-ext",
		DisplayName:     "Mock External Harness",
		Aliases:         []string{"mock-alias"},
		Command:         os.Args[0],
		Args:            []string{"-test.run=^TestExtPluginHelperProcess$"},
		Env: map[string]string{
			"GO_WANT_EXTPLUGIN_HELPER": "1",
			"EXTPLUGIN_TRACE_FILE":     traceFile,
			"EXTPLUGIN_EXIT_FILE":      exitFile,
		},
		WorkdirMode: WorkdirSession,
		Capabilities: Capabilities{
			Streaming:      true,
			Compaction:     true,
			PlanMode:       true,
			ModelSelection: true,
			ModeSelection:  true,
			Reasoning:      true,
			Rewind:         true,
			Commands:       true,
			Title:          true,
		},
	}
	rawManifest, err := json.MarshalIndent(manifestDoc, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	writeTestManifestFile(t, filepath.Join(PluginDir(dataDir), "mock-ext.json"), rawManifest)

	n, err := SetPluginDir(dataDir)
	if err != nil || n != 1 {
		t.Fatalf("SetPluginDir = (%d, %v), want (1, nil)", n, err)
	}

	adp, ok := NewAdapter("mock-alias")
	if !ok {
		t.Fatal("NewAdapter(mock-alias) returned false")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	probeRes, err := adp.ProbeModels(ctx, catalog.Scope{})
	if err != nil {
		t.Fatalf("ProbeModels: %v", err)
	}
	if probeRes.DefaultModel != "mock-model-1" || len(probeRes.Models) != 2 {
		t.Fatalf("unexpected ProbeModels result: %+v", probeRes)
	}

	prober, ok := adp.(adapters.CommandProber)
	if !ok {
		t.Fatal("adapter must satisfy adapters.CommandProber")
	}
	probedCmds, err := prober.ProbeCommands(ctx, adapters.CommandScope{CWD: workDir})
	if err != nil || len(probedCmds) != 2 || probedCmds[0].Name != "/deploy" {
		t.Fatalf("ProbeCommands = (%+v, %v)", probedCmds, err)
	}

	var evMu sync.Mutex
	var events []adapters.SessionEvent
	var inboundSeen []adapters.InboundRequest

	live, err := adp.Open(ctx, adapters.SessionConfig{
		CWD:            workDir,
		PermissionMode: adapters.PermissionAsk,
		OnEvent: func(ev adapters.SessionEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
		OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			evMu.Lock()
			inboundSeen = append(inboundSeen, req)
			evMu.Unlock()
			return adapters.InboundDecision{
				Allow:    true,
				OptionID: "allow-once",
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	sess, ok := live.(*Session)
	if !ok {
		t.Fatalf("expected full-capability session to be *Session, got %T", live)
	}
	if sess.SessionID() != "ext-sess-42" {
		t.Fatalf("SessionID() = %q, want ext-sess-42", sess.SessionID())
	}
	if sess.PID() <= 0 {
		t.Fatalf("expected positive subprocess PID, got %d", sess.PID())
	}
	job := sess.job

	if err := live.Send(ctx, adapters.PromptRequest{Text: "please run need-approval"}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	evMu.Lock()
	var textBuf strings.Builder
	sawTurnStart, sawTurnComplete, sawUsage := false, false, false
	for _, ev := range events {
		if ev.SessionID != "ext-sess-42" {
			t.Errorf("event %s missing session_id: %+v", ev.Kind, ev)
		}
		switch ev.Kind {
		case adapters.EventTurnStarted:
			sawTurnStart = true
		case adapters.EventTextDelta:
			textBuf.WriteString(ev.Delta)
		case adapters.EventUsage:
			if ev.Usage != nil && ev.Usage.TotalTokens == 46 {
				sawUsage = true
			}
		case adapters.EventTurnCompleted:
			sawTurnComplete = true
		}
	}
	inboundCount := len(inboundSeen)
	var firstInbound adapters.InboundRequest
	if inboundCount > 0 {
		firstInbound = inboundSeen[0]
	}
	evMu.Unlock()

	if !sawTurnStart || !sawTurnComplete || !sawUsage {
		t.Fatalf("missing stream lifecycle events: start=%v complete=%v usage=%v", sawTurnStart, sawTurnComplete, sawUsage)
	}
	if textBuf.String() != "hello approved:allow-once world" {
		t.Fatalf("streamed text = %q, want %q", textBuf.String(), "hello approved:allow-once world")
	}
	if inboundCount != 1 || firstInbound.RequestID != "req-approve-1" || firstInbound.ToolName != "shell" {
		t.Fatalf("unexpected inbound requests: count=%d first=%+v", inboundCount, firstInbound)
	}

	compactor, ok := live.(adapters.Compactor)
	if !ok {
		t.Fatal("live session must satisfy adapters.Compactor")
	}
	if err := compactor.Compact(ctx, "keep latest edits"); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	lister, ok := live.(adapters.CommandLister)
	if !ok {
		t.Fatal("live session must satisfy adapters.CommandLister")
	}
	cmds, err := lister.ListCommands(ctx)
	if err != nil {
		t.Fatalf("ListCommands: %v", err)
	}
	if len(cmds) != 2 || cmds[0].Name != "/deploy" || cmds[1].Name != "/status" {
		t.Fatalf("ListCommands = %+v", cmds)
	}

	if err := live.SetModel(ctx, "mock-model-2", "high"); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	if err := live.SetPermissionMode(ctx, adapters.PermissionAuto); err != nil {
		t.Fatalf("SetPermissionMode: %v", err)
	}
	if err := sess.SetPlanMode(ctx, true); err != nil {
		t.Fatalf("SetPlanMode: %v", err)
	}
	if err := sess.SetReasoning(ctx, "low"); err != nil {
		t.Fatalf("SetReasoning: %v", err)
	}
	reverter, ok := live.(Reverter)
	if !ok {
		t.Fatal("live session must satisfy Reverter")
	}
	if err := reverter.Revert(ctx, "turn-1"); err != nil {
		t.Fatalf("Revert: %v", err)
	}
	titleSetter, ok := live.(adapters.TitleSetter)
	if !ok {
		t.Fatal("live session must satisfy adapters.TitleSetter")
	}
	if err := titleSetter.SetTitle(ctx, "Renamed Ext Session"); err != nil {
		t.Fatalf("SetTitle: %v", err)
	}
	if err := live.Interrupt(ctx); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}

	if err := live.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if err := live.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	exitMarker, err := os.ReadFile(exitFile)
	if err != nil || strings.TrimSpace(string(exitMarker)) != "EXITED" {
		t.Fatalf("expected clean exit marker after Close(), got (%q, %v)", string(exitMarker), err)
	}
	if sess.proc == nil || sess.proc.Cmd == nil || sess.proc.Cmd.ProcessState == nil ||
		!sess.proc.Cmd.ProcessState.Exited() || sess.proc.Cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("expected subprocess clean exit code 0, state=%v", sess.proc.Cmd.ProcessState)
	}
	if job != nil {
		if active, aerr := job.ActiveProcessCount(); aerr != nil || active != 0 {
			t.Fatalf("job ActiveProcessCount() = (%d, %v), want (0, nil)", active, aerr)
		}
		if !job.Closed() {
			t.Fatal("expected procutil.Job to be closed after Session.Close")
		}
	}

	traceBytes, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("read trace file: %v", err)
	}
	recorded := strings.Fields(string(traceBytes))
	for _, wantMethod := range []string{
		MethodInitialize,
		MethodSessionOpen,
		MethodSessionSend,
		MethodSessionRespondInbound,
		MethodSessionCompact,
		MethodSessionListCommands,
		MethodSessionSetModel,
		MethodSessionSetMode,
		MethodSessionSetPlanMode,
		MethodSessionSetReasoning,
		MethodSessionRevert,
		MethodSessionSetTitle,
		MethodSessionInterrupt,
		MethodSessionClose,
	} {
		if !slices.Contains(recorded, wantMethod) {
			t.Errorf("subprocess trace missing method %q; trace=%v", wantMethod, recorded)
		}
	}

	evMu.Lock()
	sawLost, sawCompaction, sawTitle := false, false, false
	for _, ev := range events {
		if ev.Kind == adapters.EventSessionLost {
			sawLost = true
		}
		if ev.Kind == adapters.EventCompaction {
			sawCompaction = true
		}
		if ev.Kind == adapters.EventTitle && ev.Detail == "Renamed Ext Session" {
			sawTitle = true
		}
	}
	evMu.Unlock()
	if sawLost {
		t.Fatal("intentional Close() must not emit EventSessionLost")
	}
	if !sawCompaction {
		t.Fatal("expected EventCompaction from Compact()")
	}
	if !sawTitle {
		t.Fatal("expected EventTitle from SetTitle()")
	}
}

func TestCapabilityGatingOnOpen(t *testing.T) {
	adp := &Adapter{
		Manifest: Manifest{
			ProtocolVersion: ProtocolVersion,
			ID:              "minimal-ext",
			Command:         os.Args[0],
			Args:            []string{"-test.run=^TestExtPluginHelperProcess$"},
			Env: map[string]string{
				"GO_WANT_EXTPLUGIN_HELPER": "1",
			},
			WorkdirMode:  WorkdirTemp,
			Capabilities: Capabilities{Streaming: true},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	live, err := adp.Open(ctx, adapters.SessionConfig{})
	if err != nil {
		t.Fatalf("Open minimal: %v", err)
	}
	defer func() { _ = live.Close(ctx) }()

	if _, ok := live.(adapters.Compactor); ok {
		t.Fatal("minimal session must not satisfy adapters.Compactor")
	}
	if _, ok := live.(adapters.CommandLister); ok {
		t.Fatal("minimal session must not satisfy adapters.CommandLister")
	}
	if _, ok := live.(Reverter); ok {
		t.Fatal("minimal session must not satisfy Reverter")
	}
	if _, ok := live.(adapters.TitleSetter); ok {
		t.Fatal("minimal session must not satisfy adapters.TitleSetter")
	}
	if err := live.SetModel(ctx, "m1", ""); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("SetModel error = %v, want ErrUnsupportedCapability", err)
	}
	if err := live.SetPermissionMode(ctx, adapters.PermissionAuto); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("SetPermissionMode error = %v, want ErrUnsupportedCapability", err)
	}
	if pm, ok := live.(PlanModeSetter); !ok || !errors.Is(pm.SetPlanMode(ctx, true), ErrUnsupportedCapability) {
		t.Fatal("expected SetPlanMode to return ErrUnsupportedCapability")
	}
	if rs, ok := live.(ReasoningSetter); !ok || !errors.Is(rs.SetReasoning(ctx, "high"), ErrUnsupportedCapability) {
		t.Fatal("expected SetReasoning to return ErrUnsupportedCapability")
	}
	if cmds, err := adp.ProbeCommands(ctx, adapters.CommandScope{}); err != nil || len(cmds) != 0 {
		t.Fatalf("ProbeCommands without commands cap = (%+v, %v), want (nil, nil)", cmds, err)
	}
}

func TestSubprocessBoundedShutdownReapsHungPlugin(t *testing.T) {
	adp := &Adapter{
		Manifest: Manifest{
			ProtocolVersion: ProtocolVersion,
			ID:              "hung-ext",
			Command:         os.Args[0],
			Args:            []string{"-test.run=^TestExtPluginHelperProcess$"},
			Env: map[string]string{
				"GO_WANT_EXTPLUGIN_HELPER": "1",
				"EXTPLUGIN_HELPER_MODE":    "hang-on-close",
			},
		},
		ShutdownTimeout: 300 * time.Millisecond,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sess, err := adp.OpenSession(ctx, adapters.SessionConfig{})
	if err != nil {
		t.Fatalf("OpenSession hung-ext: %v", err)
	}
	job := sess.job

	start := time.Now()
	if err := sess.Close(context.Background()); err != nil {
		t.Fatalf("Close hung-ext: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("Close hung-ext took %v, expected bounded shutdown", elapsed)
	}
	if sess.proc == nil || sess.proc.Cmd == nil || sess.proc.Cmd.ProcessState == nil ||
		sess.proc.Cmd.ProcessState.Success() {
		t.Fatalf("expected hung subprocess to be terminated and waited, state=%v", sess.proc.Cmd.ProcessState)
	}
	if job != nil {
		if active, aerr := job.ActiveProcessCount(); aerr != nil || active != 0 {
			t.Fatalf("hung job ActiveProcessCount() = (%d, %v), want (0, nil)", active, aerr)
		}
		if !job.Closed() {
			t.Fatal("expected job closed after reaping hung subprocess")
		}
	}
}

func TestSubprocessStartupFailuresAndUnexpectedDrop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	badProto := &Adapter{
		Manifest: Manifest{
			ProtocolVersion: ProtocolVersion,
			ID:              "bad-proto",
			Command:         os.Args[0],
			Args:            []string{"-test.run=^TestExtPluginHelperProcess$"},
			Env: map[string]string{
				"GO_WANT_EXTPLUGIN_HELPER": "1",
				"EXTPLUGIN_HELPER_MODE":    "bad-protocol",
			},
		},
	}
	if _, err := badProto.Open(ctx, adapters.SessionConfig{}); !errors.Is(err, ErrUnsupportedProtocol) {
		t.Fatalf("bad-protocol Open error = %v, want ErrUnsupportedProtocol", err)
	}

	crashStart := &Adapter{
		Manifest: Manifest{
			ProtocolVersion: ProtocolVersion,
			ID:              "crash-start",
			Command:         os.Args[0],
			Args:            []string{"-test.run=^TestExtPluginHelperProcess$"},
			Env: map[string]string{
				"GO_WANT_EXTPLUGIN_HELPER": "1",
				"EXTPLUGIN_HELPER_MODE":    "crash-on-start",
			},
		},
	}
	if _, err := crashStart.Open(ctx, adapters.SessionConfig{}); err == nil || !strings.Contains(err.Error(), "missing api key") {
		t.Fatalf("crash-on-start Open error = %v, want stderr detail containing 'missing api key'", err)
	}

	lostCh := make(chan adapters.SessionEvent, 2)
	dropAdp := &Adapter{
		Manifest: Manifest{
			ProtocolVersion: ProtocolVersion,
			ID:              "drop-ext",
			Command:         os.Args[0],
			Args:            []string{"-test.run=^TestExtPluginHelperProcess$"},
			Env: map[string]string{
				"GO_WANT_EXTPLUGIN_HELPER": "1",
				"EXTPLUGIN_HELPER_MODE":    "drop-stream",
			},
		},
	}
	sess, err := dropAdp.OpenSession(ctx, adapters.SessionConfig{
		OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventSessionLost {
				lostCh <- ev
			}
		},
	})
	if err != nil {
		t.Fatalf("OpenSession drop-ext: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if err := sess.Send(ctx, adapters.PromptRequest{Text: "trigger-drop"}); !errors.Is(err, adapters.ErrTransportClosed) {
		t.Fatalf("Send after drop = %v, want adapters.ErrTransportClosed", err)
	}
	select {
	case ev := <-lostCh:
		if ev.SessionID != "ext-sess-42" {
			t.Fatalf("EventSessionLost session_id = %q, want ext-sess-42", ev.SessionID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for EventSessionLost on unexpected subprocess exit")
	}
}
