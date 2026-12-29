package controlspec

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestVerifyParityAndCatalogCoverage(t *testing.T) {
	if err := VerifyParity(); err != nil {
		t.Fatalf("VerifyParity failed: %v", err)
	}

	requiredOps := []string{
		"terminal.list", "terminal.create", "terminal.split", "terminal.send",
		"terminal.read", "terminal.wait", "terminal.close",
		"tab.list", "tab.create", "tab.focus", "tab.close",
		"file.open", "file.diff", "file.open_changed",
		"ui.toast", "ui.status.set", "ui.progress.set",
		"workspace.list", "workspace.create", "workspace.remove",
		"chat.list", "chat.send", "chat.read",
		"bot.collab",
		"approval.list", "approval.resolve",
		"view.open", "view.patch", "view.close", "view.snapshot",
		"warehouse.list", "warehouse.get", "warehouse.save", "warehouse.delete",
		"canvas.list", "canvas.get", "canvas.create", "canvas.patch", "canvas.undo", "canvas.delete",
		"board.list", "board.get", "board.pin", "board.patch", "board.unpin",
		"bot.orchestration.run_create", "bot.orchestration.worker_start",
		"bot.orchestration.worker_list", "bot.orchestration.worker_read",
		"bot.orchestration.send", "bot.orchestration.check", "bot.orchestration.inbox",
		"daemon.status", "agent.context", "skills.list", "skills.get",
	}

	catalog := Catalog()
	if len(catalog) != len(requiredOps) {
		t.Fatalf("catalog count = %d, want %d", len(catalog), len(requiredOps))
	}

	for _, name := range requiredOps {
		op, ok := LookupByName(name)
		if !ok {
			t.Fatalf("missing required operation %q", name)
		}
		if byCLI, ok := LookupByCLI(op.CLIPath); !ok || byCLI.Name != op.Name {
			t.Fatalf("LookupByCLI(%v) = (%q, %v), want %q", op.CLIPath, byCLI.Name, ok, op.Name)
		}
		if op.CLIOnly {
			if op.MCPName != "" {
				t.Fatalf("CLI-only op %q has unexpected MCPName %q", op.Name, op.MCPName)
			}
		} else {
			if byMCP, ok := LookupByMCP(op.MCPName); !ok || byMCP.Name != op.Name {
				t.Fatalf("LookupByMCP(%q) = (%q, %v), want %q", op.MCPName, byMCP.Name, ok, op.Name)
			}
		}
	}

	for _, op := range catalog {
		if strings.HasPrefix(op.Name, "browser.") || op.Group == "browser" {
			t.Fatalf("deferred browser operation unexpectedly present: %q", op.Name)
		}
		props, _ := op.InputSchema["properties"].(map[string]any)
		if _, leaked := props["cross_project_approved"]; leaked {
			t.Fatalf("operation %q leaked client-controllable cross_project_approved in schema", op.Name)
		}
	}

	catalog[0].Name = "mutated"
	catalog[0].CLIPath[0] = "mutated"
	catalog[0].InputSchema["type"] = "array"
	fresh, ok := LookupByName("terminal.list")
	if !ok || fresh.CLIPath[0] != "terminal" || fresh.InputSchema["type"] != "object" {
		t.Fatalf("Catalog() did not return deep copy")
	}

	if !IsBotCollabOp("bot.collab") || IsBotCollabOp("chat.send") || IsBotCollabOp("terminal.list") {
		t.Fatalf("IsBotCollabOp contract mismatch")
	}

	collab, ok := LookupByName("bot.collab")
	if !ok || collab.Group != "bot" || collab.MCPName != "neowarp_bot_collab" ||
		collab.Risk != RiskL1 || collab.RequiresConfirm || collab.ReadOnly || collab.CrossProjectGuard {
		t.Fatalf("bot.collab contract mismatch: %+v", collab)
	}
	collabReqs, _ := collab.InputSchema["required"].([]string)
	if len(collabReqs) != 1 || collabReqs[0] != "action" {
		t.Fatalf("bot.collab required = %v, want [action]", collabReqs)
	}
	collabProps, _ := collab.InputSchema["properties"].(map[string]any)
	if len(collabProps) != 2 {
		t.Fatalf("bot.collab must stay thin with 2 properties (action, params), got %d", len(collabProps))
	}
	actionProp, _ := collabProps["action"].(map[string]any)
	actionEnum, _ := actionProp["enum"].([]string)
	wantActions := []string{"bots", "bot_sessions", "sessions", "read", "item_output", "send"}
	if len(actionEnum) != len(wantActions) {
		t.Fatalf("bot.collab action enum = %v, want %v", actionEnum, wantActions)
	}
	for i, w := range wantActions {
		if actionEnum[i] != w {
			t.Fatalf("bot.collab action enum[%d] = %q, want %q", i, actionEnum[i], w)
		}
	}
	if _, ok := collabProps["params"].(map[string]any); !ok {
		t.Fatalf("bot.collab missing params object property")
	}

	chatSend, ok := LookupByName("chat.send")
	if !ok {
		t.Fatalf("missing chat.send")
	}
	sendReqs, _ := chatSend.InputSchema["required"].([]string)
	if len(sendReqs) != 2 || sendReqs[0] != "target_session_id" || sendReqs[1] != "message" {
		t.Fatalf("chat.send required = %v, want [target_session_id message]", sendReqs)
	}
}

func TestD5AndRolePresetIsolation(t *testing.T) {
	for _, restricted := range []Preset{PresetChatAgent, PresetTerminalCLI, PresetExternal} {
		for _, op := range OperationsForPreset(restricted) {
			if strings.HasPrefix(op.Name, "view.") ||
				strings.HasPrefix(op.Name, "warehouse.") ||
				strings.HasPrefix(op.Name, "canvas.") ||
				strings.HasPrefix(op.Name, "board.") {
				t.Fatalf("D5 violation: preset %q exposes %q", restricted, op.Name)
			}
			if strings.HasPrefix(op.Name, "bot.orchestration.") || op.Group == "bot" {
				t.Fatalf("isolation violation: preset %q exposes %q", restricted, op.Name)
			}
		}
	}

	botPluginOnly := []string{
		"view.open", "view.patch", "view.close", "view.snapshot",
		"warehouse.list", "warehouse.get", "warehouse.save", "warehouse.delete",
		"canvas.list", "canvas.get", "canvas.create", "canvas.patch", "canvas.undo", "canvas.delete",
		"board.list", "board.get", "board.pin", "board.patch", "board.unpin",
	}
	for _, allowed := range []Preset{PresetBot, PresetPlugin} {
		for _, name := range botPluginOnly {
			op, ok := LookupByName(name)
			if !ok || !op.AllowsPreset(allowed) {
				t.Fatalf("expected %q to allow %q", name, allowed)
			}
		}
	}

	orchOps := OperationsForPreset(PresetOrchestrator)
	orchSet := make(map[string]bool, len(orchOps))
	for _, op := range orchOps {
		orchSet[op.Name] = true
	}
	for _, forbidden := range []string{
		"view.open", "view.patch", "warehouse.list", "canvas.create", "board.pin",
		"tab.close", "terminal.close", "workspace.remove",
	} {
		if orchSet[forbidden] {
			t.Fatalf("orchestrator preset must not expose %q", forbidden)
		}
	}
	for _, required := range []string{
		"bot.collab",
		"bot.orchestration.run_create", "bot.orchestration.send", "bot.orchestration.inbox",
	} {
		if !orchSet[required] {
			t.Fatalf("orchestrator preset missing %q", required)
		}
	}

	if err := verifyCatalog([]Operation{{
		Name:        "view.open",
		Group:       "view",
		CLIPath:     []string{"view", "open"},
		MCPName:     "neowarp_view_open",
		Summary:     "bad",
		InputSchema: objSchema(map[string]any{}, nil),
		Risk:        RiskL1,
		Presets:     []Preset{PresetBot, PresetChatAgent},
	}}); err == nil {
		t.Fatalf("expected verifyCatalog to reject D5 view.* exposure to chat-agent")
	}

	if err := verifyCatalog([]Operation{{
		Name:        "browser.open",
		Group:       "browser",
		CLIPath:     []string{"browser", "open"},
		MCPName:     "neowarp_browser_open",
		Summary:     "deferred",
		InputSchema: objSchema(map[string]any{}, nil),
		Risk:        RiskL1,
		Presets:     []Preset{PresetBot},
	}}); err == nil {
		t.Fatalf("expected verifyCatalog to reject deferred browser.* operation")
	}
}

func TestD2FocusEscalationAndRiskDefaults(t *testing.T) {
	fileOpen, _ := LookupByName("file.open")
	if fileOpen.EffectiveRequiresConfirm(map[string]any{}) {
		t.Fatalf("file.open should be silent by default")
	}
	if !fileOpen.EffectiveRequiresConfirm(map[string]any{"focus": true}) {
		t.Fatalf("file.open with focus=true should escalate to confirmation")
	}

	termSend, _ := LookupByName("terminal.send")
	if !termSend.RequiresConfirm || termSend.Risk != RiskL2 {
		t.Fatalf("terminal.send must be L2 and require confirm by default")
	}

	wsRemove, _ := LookupByName("workspace.remove")
	if !wsRemove.RequiresConfirm || !wsRemove.Destructive || wsRemove.Risk != RiskL3 {
		t.Fatalf("workspace.remove must be L3 destructive and require confirm")
	}
}

func TestRenderAgentContextAndSkillGuideCapabilityGating(t *testing.T) {
	offCaps := Capabilities{
		Version:                  "1.0.0",
		Preset:                   PresetChatAgent,
		BotsEnabled:              true,
		SelfControlPluginEnabled: false,
		DesktopAttached:          true,
		BrowserEnabled:           true,
	}
	rawOff, err := RenderAgentContext(offCaps)
	if err != nil {
		t.Fatalf("RenderAgentContext(off) error: %v", err)
	}
	var docOff AgentContextDocument
	if err := json.Unmarshal(rawOff, &docOff); err != nil {
		t.Fatalf("unmarshal off doc: %v", err)
	}
	if docOff.SelfControlAvailable {
		t.Fatalf("expected self_control_available=false when plugin is off")
	}
	if docOff.Capabilities.BrowserEnabled {
		t.Fatalf("expected browser_enabled forced false under S3")
	}
	for _, op := range docOff.Operations {
		if !op.CLIOnly {
			t.Fatalf("expected only CLI-only maintenance ops when plugin is off, got %q", op.Name)
		}
	}

	guideOff, err := RenderSkillGuide(DefaultSkillTopic, offCaps)
	if err != nil {
		t.Fatalf("RenderSkillGuide(off) error: %v", err)
	}
	if strings.Contains(guideOff, "neowarp_terminal_send") || strings.Contains(guideOff, "browser.") {
		t.Fatalf("off guide leaked disabled operations:\n%s", guideOff)
	}
	if _, err := RenderSkillGuide("terminal", offCaps); !errors.Is(err, ErrUnknownSkillTopic) {
		t.Fatalf("expected ErrUnknownSkillTopic for terminal when off, got %v", err)
	}
	if _, err := RenderSkillGuide("browser", Capabilities{Preset: PresetBot, BotsEnabled: true}); !errors.Is(err, ErrUnknownSkillTopic) {
		t.Fatalf("expected ErrUnknownSkillTopic for deferred browser topic, got %v", err)
	}

	onChatCaps := Capabilities{
		Version:                  "1.0.0",
		Preset:                   PresetChatAgent,
		SelfControlPluginEnabled: true,
		DesktopAttached:          true,
		WSLBridgeEnabled:         true,
	}
	rawOn, err := RenderAgentContext(onChatCaps)
	if err != nil {
		t.Fatalf("RenderAgentContext(on) error: %v", err)
	}
	var docOn AgentContextDocument
	if err := json.Unmarshal(rawOn, &docOn); err != nil {
		t.Fatalf("unmarshal on doc: %v", err)
	}
	if !docOn.SelfControlAvailable {
		t.Fatalf("expected self_control_available=true when plugin is enabled")
	}
	for _, op := range docOn.Operations {
		if strings.HasPrefix(op.Name, "view.") || strings.HasPrefix(op.Name, "bot.orchestration.") {
			t.Fatalf("chat-agent context leaked restricted op %q", op.Name)
		}
	}

	guideOn, err := RenderSkillGuide(DefaultSkillTopic, onChatCaps)
	if err != nil {
		t.Fatalf("RenderSkillGuide(on) error: %v", err)
	}
	if !strings.Contains(guideOn, "neowarp_terminal_list") || !strings.Contains(guideOn, "WSL2 Bridge") {
		t.Fatalf("expected enabled terminal and WSL sections in guide:\n%s", guideOn)
	}
	if strings.Contains(guideOn, "neowarp_view_open") ||
		strings.Contains(guideOn, "browser.") ||
		strings.Contains(guideOn, "Cross-session Bot collaboration") {
		t.Fatalf("chat-agent guide leaked restricted ops or bot collaboration:\n%s", guideOn)
	}
	if _, err := RenderSkillGuide("views", onChatCaps); !errors.Is(err, ErrUnknownSkillTopic) {
		t.Fatalf("chat-agent must not access views guide, got %v", err)
	}

	botCaps := Capabilities{Preset: PresetBot, BotsEnabled: true, DesktopAttached: true}
	botMainGuide, err := RenderSkillGuide(DefaultSkillTopic, botCaps)
	if err != nil || !strings.Contains(botMainGuide, "Cross-session Bot collaboration") ||
		!strings.Contains(botMainGuide, "neowarp_bot_collab") ||
		!strings.Contains(botMainGuide, "bot-collaboration") {
		t.Fatalf("bot main guide missing cross-session collaboration docs: err=%v\n%s", err, botMainGuide)
	}
	viewsGuide, err := RenderSkillGuide("views", botCaps)
	if err != nil || !strings.Contains(viewsGuide, "neowarp_view_open") {
		t.Fatalf("bot should access views guide: err=%v", err)
	}
}

func TestMemoryReceiptStoreReplayConflictAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	store := NewMemoryReceiptStore(2, 5*time.Minute)
	store.SetClock(func() time.Time { return now })

	ctx := context.Background()
	key := ReceiptKey{CallerKey: "session:s1", OpName: "terminal.create", ClientMutationID: "mut-1"}
	fp1, err := ComputeFingerprint("terminal.create", map[string]any{
		"cwd":                "/repo",
		"client_mutation_id": "mut-1",
	})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	fp1Replay, err := ComputeFingerprint("terminal.create", map[string]any{
		"cwd":                "/repo",
		"client_mutation_id": "mut-1",
		"replay_only":        true,
	})
	if err != nil || fp1 != fp1Replay {
		t.Fatalf("volatile replay keys altered fingerprint: %q vs %q (err=%v)", fp1, fp1Replay, err)
	}

	existing, acquired, err := store.Acquire(ctx, key, fp1)
	if err != nil || !acquired || existing != nil {
		t.Fatalf("first Acquire = (%v, %v, %v), want (nil, true, nil)", existing, acquired, err)
	}
	if _, _, err := store.Acquire(ctx, key, fp1); !errors.Is(err, ErrReceiptInProgress) {
		t.Fatalf("concurrent Acquire err = %v, want ErrReceiptInProgress", err)
	}

	payload := json.RawMessage(`{"pane_id":"p-1"}`)
	if err := store.Complete(ctx, key, fp1, payload, false); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	replayed, acquired, err := store.Acquire(ctx, key, fp1)
	if err != nil || acquired || replayed == nil || string(replayed.Result) != string(payload) {
		t.Fatalf("replay Acquire = (%v, %v, %v), want cached payload", replayed, acquired, err)
	}

	fpConflict, _ := ComputeFingerprint("terminal.create", map[string]any{"cwd": "/other"})
	if _, _, err := store.Acquire(ctx, key, fpConflict); !errors.Is(err, ErrReceiptConflict) {
		t.Fatalf("conflict Acquire err = %v, want ErrReceiptConflict", err)
	}

	now = now.Add(6 * time.Minute)
	if _, found, err := store.Lookup(ctx, key); err != nil || found {
		t.Fatalf("expected expired receipt to be evicted: found=%v err=%v", found, err)
	}

	kA := ReceiptKey{CallerKey: "s", OpName: "ui.toast", ClientMutationID: "a"}
	kB := ReceiptKey{CallerKey: "s", OpName: "ui.toast", ClientMutationID: "b"}
	kC := ReceiptKey{CallerKey: "s", OpName: "ui.toast", ClientMutationID: "c"}
	for _, k := range []ReceiptKey{kA, kB, kC} {
		_, acq, err := store.Acquire(ctx, k, "fp")
		if err != nil || !acq {
			t.Fatalf("Acquire %v failed: acq=%v err=%v", k.ClientMutationID, acq, err)
		}
		if err := store.Complete(ctx, k, "fp", json.RawMessage(`{"ok":true}`), false); err != nil {
			t.Fatalf("Complete %v failed: %v", k.ClientMutationID, err)
		}
	}
	if _, found, _ := store.Lookup(ctx, kA); found {
		t.Fatalf("expected oldest entry kA to be evicted when exceeding capacity=2")
	}
	if _, found, _ := store.Lookup(ctx, kC); !found {
		t.Fatalf("expected newest entry kC to remain in bounded store")
	}

	if err := store.Complete(ctx, kC, "fp", json.RawMessage(`{"overwritten":true}`), false); !errors.Is(err, ErrReceiptAlreadyCompleted) {
		t.Fatalf("duplicate Complete err = %v, want ErrReceiptAlreadyCompleted", err)
	}
	recC, found, err := store.Lookup(ctx, kC)
	if err != nil || !found || string(recC.Result) != `{"ok":true}` {
		t.Fatalf("completed receipt altered after duplicate Complete: rec=%+v err=%v", recC, err)
	}

	pendingStore := NewMemoryReceiptStore(2, 5*time.Minute)
	p1 := ReceiptKey{CallerKey: "s", OpName: "terminal.create", ClientMutationID: "p1"}
	p2 := ReceiptKey{CallerKey: "s", OpName: "terminal.create", ClientMutationID: "p2"}
	p3 := ReceiptKey{CallerKey: "s", OpName: "terminal.create", ClientMutationID: "p3"}
	if _, acq, err := pendingStore.Acquire(ctx, p1, "fp1"); err != nil || !acq {
		t.Fatalf("Acquire p1 = (%v, %v)", acq, err)
	}
	if _, acq, err := pendingStore.Acquire(ctx, p2, "fp2"); err != nil || !acq {
		t.Fatalf("Acquire p2 = (%v, %v)", acq, err)
	}
	if _, _, err := pendingStore.Acquire(ctx, p3, "fp3"); !errors.Is(err, ErrReceiptCapacityExhausted) {
		t.Fatalf("Acquire p3 while all pending = %v, want ErrReceiptCapacityExhausted", err)
	}
	if _, _, err := pendingStore.Acquire(ctx, p1, "fp1"); !errors.Is(err, ErrReceiptInProgress) {
		t.Fatalf("Acquire p1 must remain in-progress, got %v", err)
	}

	fpWithAppr, err := ComputeFingerprint("terminal.send", map[string]any{
		"pane_id": "p1", "input": "echo hi", "approval_id": "appr-1",
	})
	fpNoAppr, err2 := ComputeFingerprint("terminal.send", map[string]any{
		"pane_id": "p1", "input": "echo hi",
	})
	if err != nil || err2 != nil || fpWithAppr != fpNoAppr {
		t.Fatalf("approval_id must not alter fingerprint: %q vs %q (%v, %v)", fpWithAppr, fpNoAppr, err, err2)
	}
}
