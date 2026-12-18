package rpcv1

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestManifestValidation(t *testing.T) {
	validJSON := `{
		"id": "neowarp.research",
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "dist/main.js",
		"activation": ["command:research.plan", "view:experiments", "task:experiment"],
		"capabilities": ["workspace.read", "runner.execute", "artifacts.write"],
		"lifecycle": {"group": "research", "idleTimeoutMs": 30000},
		"limits": {"concurrentRequests": 4, "queueBytes": 4194304},
		"futureUnknownField": {"nested": true}
	}`

	var m Manifest
	if err := json.Unmarshal([]byte(validJSON), &m); err != nil {
		t.Fatalf("unmarshal valid manifest with unknown field: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	if !m.HasCapability(CapRunnerExecute) || m.HasCapability(CapNetwork) {
		t.Fatalf("HasCapability mismatch: runner=%v network=%v",
			m.HasCapability(CapRunnerExecute), m.HasCapability(CapNetwork))
	}

	cases := []struct {
		name   string
		mutate func(*Manifest)
	}{
		{"empty id", func(x *Manifest) { x.ID = "" }},
		{"wrong apiVersion", func(x *Manifest) { x.APIVersion = "2" }},
		{"unsupported runtime", func(x *Manifest) { x.Runtime = "python" }},
		{"entry escapes root", func(x *Manifest) { x.Entry = "../escape.js" }},
		{"entry backslash", func(x *Manifest) { x.Entry = `dist\main.js` }},
		{"entry absolute", func(x *Manifest) { x.Entry = "/etc/passwd" }},
		{"empty activation item", func(x *Manifest) { x.Activation = []string{"  "} }},
		{"unknown capability", func(x *Manifest) { x.Capabilities = []Capability{"shell.root"} }},
		{"duplicate capability", func(x *Manifest) {
			x.Capabilities = []Capability{CapWorkspaceRead, CapWorkspaceRead}
		}},
		{"empty lifecycle group", func(x *Manifest) { x.Lifecycle.Group = "" }},
		{"non-positive idle timeout", func(x *Manifest) { x.Lifecycle.IdleTimeoutMs = 0 }},
		{"invalid isolation", func(x *Manifest) { x.Lifecycle.Isolation = "vm" }},
		{"zero concurrency", func(x *Manifest) { x.Limits.ConcurrentRequests = 0 }},
		{"excessive queue bytes", func(x *Manifest) { x.Limits.QueueBytes = MaxQueueBytes + 1 }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad := m
			bad.Activation = append([]string(nil), m.Activation...)
			bad.Capabilities = append([]Capability(nil), m.Capabilities...)
			tc.mutate(&bad)
			err := bad.Validate()
			if !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("expected ErrInvalidManifest, got %v", err)
			}
		})
	}
}

func TestCapabilitiesAndMethodMapping(t *testing.T) {
	caps := AllCapabilities()
	if len(caps) != 10 {
		t.Fatalf("len(AllCapabilities()) = %d, want 10", len(caps))
	}
	for _, c := range caps {
		if !c.Valid() {
			t.Fatalf("capability %q reported invalid", c)
		}
	}
	if Capability("unknown.cap").Valid() {
		t.Fatal("unknown capability reported valid")
	}

	mapped := map[string]Capability{
		MethodHostWorkspaceRead:      CapWorkspaceRead,
		MethodHostWorkspaceWrite:     CapWorkspaceWrite,
		MethodHostRunnerExecute:      CapRunnerExecute,
		MethodHostArtifactWrite:      CapArtifactsWrite,
		MethodHostGitRead:            CapGitRead,
		MethodHostGitWrite:           CapGitWrite,
		MethodHostNetworkRequest:     CapNetwork,
		MethodHostBrowserVerify:      CapBrowserVerify,
		MethodHostBotsList:           CapBotsRead,
		MethodHostBotsSubscribe:      CapBotsRead,
		MethodHostBotsDeliverMessage: CapBotsDeliver,
		MethodHostBotsItemUpdate:     CapBotsDeliver,
	}
	for method, want := range mapped {
		got, ok := RequiredCapability(method)
		if !ok || got != want {
			t.Fatalf("RequiredCapability(%q) = (%q, %v), want (%q, true)", method, got, ok, want)
		}
	}
	if _, ok := RequiredCapability(MethodPing); ok {
		t.Fatal("rpc.ping should not require a manifest capability")
	}
}

func TestPluginStateTransitions(t *testing.T) {
	allowed := [][2]PluginState{
		{PluginInstalled, PluginStarting},
		{PluginStarting, PluginActive},
		{PluginStarting, PluginFailed},
		{PluginStarting, PluginStopped},
		{PluginActive, PluginDraining},
		{PluginActive, PluginFailed},
		{PluginDraining, PluginStopped},
		{PluginDraining, PluginFailed},
		{PluginStopped, PluginStarting},
		{PluginFailed, PluginStarting},
		{PluginFailed, PluginStopped},
	}
	allowedSet := make(map[[2]PluginState]bool, len(allowed))
	for _, edge := range allowed {
		allowedSet[edge] = true
	}

	for _, from := range AllPluginStates() {
		if !from.Valid() {
			t.Fatalf("state %q reported invalid", from)
		}
		for _, to := range AllPluginStates() {
			want := allowedSet[[2]PluginState{from, to}]
			got := CanTransitionPluginState(from, to)
			if got != want {
				t.Errorf("CanTransitionPluginState(%q, %q) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestAgentCapabilitiesAndTiers(t *testing.T) {
	tiers := AllAgentProtocolTiers()
	if len(tiers) != 4 {
		t.Fatalf("len(AllAgentProtocolTiers()) = %d, want 4", len(tiers))
	}
	for i, tier := range tiers {
		if !tier.Valid() || tier.Priority() != i+1 {
			t.Fatalf("tier %q valid=%v priority=%d, want true/%d", tier, tier.Valid(), tier.Priority(), i+1)
		}
	}

	caps := AgentCapabilities{
		NewSession:       true,
		Resume:           true,
		Cancel:           true,
		StructuredEvents: true,
		ToolChanges:      true,
		Approval:         false,
		Usage:            true,
		Checkpoint:       false,
	}
	if !caps.Supports(AgentCapStructuredEvents) || caps.Supports(AgentCapApproval) {
		t.Fatal("Supports returned wrong value")
	}
	disabled := caps.Disabled()
	if len(disabled) != 2 || disabled[0] != AgentCapApproval || disabled[1] != AgentCapCheckpoint {
		t.Fatalf("Disabled() = %v, want [approval checkpoint]", disabled)
	}

	valid := AgentDescriptor{
		AdapterID:           "codex-rpc",
		Provider:            "codex",
		ProtocolTier:        ProtocolTierOfficialRPC,
		ProtocolVersion:     "1",
		Capabilities:        caps,
		SupportsSessionLoad: true,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid AgentDescriptor failed: %v", err)
	}

	ptyStructured := valid
	ptyStructured.ProtocolTier = ProtocolTierPTY
	if !errors.Is(ptyStructured.Validate(), ErrInvalidAgentDescriptor) {
		t.Fatal("expected error when PTY tier claims structured_events")
	}

	loadWithoutResume := valid
	loadWithoutResume.Capabilities.Resume = false
	if !errors.Is(loadWithoutResume.Validate(), ErrInvalidAgentDescriptor) {
		t.Fatal("expected error when supports_session_load=true without resume")
	}

	extCaps := caps
	extCaps.MidTurnSteer = true
	extCaps.PlanMode = true
	extCaps.ReadOnlyGate = true
	extCaps.MCPInjection = true
	for _, name := range []string{AgentCapMidTurnSteer, AgentCapPlanMode, AgentCapReadOnlyGate, AgentCapMCPInjection} {
		if !extCaps.Supports(name) {
			t.Fatalf("expected Supports(%q)=true", name)
		}
	}
	if extCaps.Supports(AgentCapRewindMode) || extCaps.Supports(AgentCapToolFreeMode) {
		t.Fatal("expected RewindMode and ToolFreeMode false")
	}
	extDisabled := extCaps.DisabledExtended()
	if len(extDisabled) != 2 || extDisabled[0] != AgentCapRewindMode || extDisabled[1] != AgentCapToolFreeMode {
		t.Fatalf("DisabledExtended() = %v, want [rewind_mode tool_free_mode]", extDisabled)
	}
}

func TestJSONRPCFramingAndBounds(t *testing.T) {
	req, err := NewRequest(IntID(7), MethodHello, HelloParams{
		APIVersion: APIVersion,
		Client:     "neowarp",
	})
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if req.IsNotification() {
		t.Fatal("expected non-notification request")
	}

	var buf bytes.Buffer
	if err := WriteMessage(&buf, req); err != nil {
		t.Fatalf("WriteMessage: %v", err)
	}
	notif, err := NewNotification(MethodEventNotify, map[string]string{"kind": "tick"})
	if err != nil {
		t.Fatalf("NewNotification: %v", err)
	}
	if !notif.IsNotification() {
		t.Fatal("expected notification")
	}
	if err := WriteMessage(&buf, notif); err != nil {
		t.Fatalf("WriteMessage notif: %v", err)
	}

	reader := bufio.NewReader(&buf)
	raw1, err := ReadMessage(reader, MaxControlMessageBytes)
	if err != nil {
		t.Fatalf("ReadMessage 1: %v", err)
	}
	var gotReq Request
	if err := json.Unmarshal(raw1, &gotReq); err != nil {
		t.Fatalf("unmarshal req: %v", err)
	}
	if gotReq.ID == nil || gotReq.ID.String() != "7" || gotReq.Method != MethodHello {
		t.Fatalf("decoded request mismatch: %+v", gotReq)
	}

	raw2, err := ReadMessage(reader, MaxControlMessageBytes)
	if err != nil {
		t.Fatalf("ReadMessage 2: %v", err)
	}
	var gotNotif Request
	if err := json.Unmarshal(raw2, &gotNotif); err != nil {
		t.Fatalf("unmarshal notif: %v", err)
	}
	if !gotNotif.IsNotification() || gotNotif.Method != MethodEventNotify {
		t.Fatalf("decoded notif mismatch: %+v", gotNotif)
	}

	if _, err := ReadMessage(reader, MaxControlMessageBytes); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}

	oversize := strings.Repeat("x", 256)
	if err := WriteMessageBounded(&bytes.Buffer{}, map[string]string{"d": oversize}, 64); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("WriteMessageBounded expected ErrMessageTooLarge, got %v", err)
	}
	largeLine := strings.NewReader(`{"jsonrpc":"2.0","method":"` + strings.Repeat("a", 5000) + "\"}\n{\"jsonrpc\":\"2.0\",\"method\":\"rpc.ping\"}\n")
	smallReader := bufio.NewReaderSize(largeLine, 64)
	if _, err := ReadMessage(smallReader, 128); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("ReadMessage expected ErrMessageTooLarge, got %v", err)
	}
	next, err := ReadMessage(smallReader, 128)
	if err != nil || !strings.Contains(string(next), "rpc.ping") {
		t.Fatalf("reader failed to recover next line after oversized frame: %q err=%v", string(next), err)
	}

	strReq, err := NewRequest(StringID("req-1"), MethodPing, nil)
	if err != nil {
		t.Fatalf("NewRequest string ID: %v", err)
	}
	b, _ := json.Marshal(strReq)
	var decStr Request
	if err := json.Unmarshal(b, &decStr); err != nil || decStr.ID == nil || !decStr.ID.IsString() || decStr.ID.String() != "req-1" {
		t.Fatalf("string ID round-trip failed: %+v err=%v", decStr, err)
	}
	resp, err := NewResultResponse(StringID("req-1"), map[string]bool{"ok": true})
	if err != nil || resp.Validate() != nil {
		t.Fatalf("valid response failed: err=%v validate=%v", err, resp.Validate())
	}
	errResp, err := NewErrorResponse(strReq.ID, CodeCapabilityDenied, "denied", nil)
	if err != nil || errResp.Validate() != nil || !strings.Contains(errResp.Error.Error(), "denied") {
		t.Fatalf("error response failed: err=%v validate=%v", err, errResp.Validate())
	}
}
