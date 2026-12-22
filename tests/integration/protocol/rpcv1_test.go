package protocol_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func TestAgentCapabilitiesAndTiers(t *testing.T) {
	tiers := rpcv1.AllAgentProtocolTiers()
	if len(tiers) != 4 {
		t.Fatalf("len(AllAgentProtocolTiers()) = %d, want 4", len(tiers))
	}
	for i, tier := range tiers {
		if !tier.Valid() || tier.Priority() != i+1 {
			t.Fatalf("tier %q valid=%v priority=%d, want true/%d", tier, tier.Valid(), tier.Priority(), i+1)
		}
	}

	caps := rpcv1.AgentCapabilities{
		NewSession:       true,
		Resume:           true,
		Cancel:           true,
		StructuredEvents: true,
		ToolChanges:      true,
		Approval:         false,
		Usage:            true,
		Checkpoint:       false,
	}
	if !caps.Supports(rpcv1.AgentCapStructuredEvents) || caps.Supports(rpcv1.AgentCapApproval) {
		t.Fatal("Supports returned wrong value")
	}
	disabled := caps.Disabled()
	if len(disabled) != 2 || disabled[0] != rpcv1.AgentCapApproval || disabled[1] != rpcv1.AgentCapCheckpoint {
		t.Fatalf("Disabled() = %v, want [approval checkpoint]", disabled)
	}

	valid := rpcv1.AgentDescriptor{
		AdapterID:           "codex-rpc",
		Provider:            "codex",
		ProtocolTier:        rpcv1.ProtocolTierOfficialRPC,
		ProtocolVersion:     "1",
		Capabilities:        caps,
		SupportsSessionLoad: true,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid AgentDescriptor failed: %v", err)
	}

	ptyStructured := valid
	ptyStructured.ProtocolTier = rpcv1.ProtocolTierPTY
	if !errors.Is(ptyStructured.Validate(), rpcv1.ErrInvalidAgentDescriptor) {
		t.Fatal("expected error when PTY tier claims structured_events")
	}

	loadWithoutResume := valid
	loadWithoutResume.Capabilities.Resume = false
	if !errors.Is(loadWithoutResume.Validate(), rpcv1.ErrInvalidAgentDescriptor) {
		t.Fatal("expected error when supports_session_load=true without resume")
	}

	extCaps := caps
	extCaps.MidTurnSteer = true
	extCaps.PlanMode = true
	extCaps.ReadOnlyGate = true
	extCaps.MCPInjection = true
	for _, name := range []string{
		rpcv1.AgentCapMidTurnSteer,
		rpcv1.AgentCapPlanMode,
		rpcv1.AgentCapReadOnlyGate,
		rpcv1.AgentCapMCPInjection,
	} {
		if !extCaps.Supports(name) {
			t.Fatalf("expected Supports(%q)=true", name)
		}
	}
	if extCaps.Supports(rpcv1.AgentCapRewindMode) || extCaps.Supports(rpcv1.AgentCapToolFreeMode) {
		t.Fatal("expected RewindMode and ToolFreeMode false")
	}
	extDisabled := extCaps.DisabledExtended()
	if len(extDisabled) != 2 ||
		extDisabled[0] != rpcv1.AgentCapRewindMode ||
		extDisabled[1] != rpcv1.AgentCapToolFreeMode {
		t.Fatalf("DisabledExtended() = %v, want [rewind_mode tool_free_mode]", extDisabled)
	}
}

func TestJSONRPCFramingAndBounds(t *testing.T) {
	req, err := rpcv1.NewRequest(rpcv1.IntID(7), rpcv1.MethodHello, rpcv1.HelloParams{
		APIVersion: rpcv1.APIVersion,
		Client:     "neowarp",
	})
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if req.IsNotification() {
		t.Fatal("expected non-notification request")
	}

	var buf bytes.Buffer
	if err := rpcv1.WriteMessage(&buf, req); err != nil {
		t.Fatalf("WriteMessage: %v", err)
	}
	notif, err := rpcv1.NewNotification(rpcv1.MethodEventNotify, map[string]string{"kind": "tick"})
	if err != nil {
		t.Fatalf("NewNotification: %v", err)
	}
	if !notif.IsNotification() {
		t.Fatal("expected notification")
	}
	if err := rpcv1.WriteMessage(&buf, notif); err != nil {
		t.Fatalf("WriteMessage notif: %v", err)
	}

	reader := bufio.NewReader(&buf)
	raw1, err := rpcv1.ReadMessage(reader, rpcv1.MaxControlMessageBytes)
	if err != nil {
		t.Fatalf("ReadMessage 1: %v", err)
	}
	var gotReq rpcv1.Request
	if err := json.Unmarshal(raw1, &gotReq); err != nil {
		t.Fatalf("unmarshal req: %v", err)
	}
	if gotReq.ID == nil || gotReq.ID.String() != "7" || gotReq.Method != rpcv1.MethodHello {
		t.Fatalf("decoded request mismatch: %+v", gotReq)
	}

	raw2, err := rpcv1.ReadMessage(reader, rpcv1.MaxControlMessageBytes)
	if err != nil {
		t.Fatalf("ReadMessage 2: %v", err)
	}
	var gotNotif rpcv1.Request
	if err := json.Unmarshal(raw2, &gotNotif); err != nil {
		t.Fatalf("unmarshal notif: %v", err)
	}
	if !gotNotif.IsNotification() || gotNotif.Method != rpcv1.MethodEventNotify {
		t.Fatalf("decoded notif mismatch: %+v", gotNotif)
	}

	if _, err := rpcv1.ReadMessage(reader, rpcv1.MaxControlMessageBytes); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}

	oversize := strings.Repeat("x", 256)
	if err := rpcv1.WriteMessageBounded(&bytes.Buffer{}, map[string]string{"d": oversize}, 64); !errors.Is(err, rpcv1.ErrMessageTooLarge) {
		t.Fatalf("WriteMessageBounded expected ErrMessageTooLarge, got %v", err)
	}
	largeLine := strings.NewReader(`{"jsonrpc":"2.0","method":"` + strings.Repeat("a", 5000) + "\"}\n{\"jsonrpc\":\"2.0\",\"method\":\"rpc.ping\"}\n")
	smallReader := bufio.NewReaderSize(largeLine, 64)
	if _, err := rpcv1.ReadMessage(smallReader, 128); !errors.Is(err, rpcv1.ErrMessageTooLarge) {
		t.Fatalf("ReadMessage expected ErrMessageTooLarge, got %v", err)
	}
	next, err := rpcv1.ReadMessage(smallReader, 128)
	if err != nil || !strings.Contains(string(next), "rpc.ping") {
		t.Fatalf("reader failed to recover next line after oversized frame: %q err=%v", string(next), err)
	}

	strReq, err := rpcv1.NewRequest(rpcv1.StringID("req-1"), rpcv1.MethodPing, nil)
	if err != nil {
		t.Fatalf("NewRequest string ID: %v", err)
	}
	b, _ := json.Marshal(strReq)
	var decStr rpcv1.Request
	if err := json.Unmarshal(b, &decStr); err != nil || decStr.ID == nil || !decStr.ID.IsString() || decStr.ID.String() != "req-1" {
		t.Fatalf("string ID round-trip failed: %+v err=%v", decStr, err)
	}
	resp, err := rpcv1.NewResultResponse(rpcv1.StringID("req-1"), map[string]bool{"ok": true})
	if err != nil || resp.Validate() != nil {
		t.Fatalf("valid response failed: err=%v validate=%v", err, resp.Validate())
	}
	errResp, err := rpcv1.NewErrorResponse(strReq.ID, rpcv1.CodeCapabilityDenied, "denied", nil)
	if err != nil || errResp.Validate() != nil || !strings.Contains(errResp.Error.Error(), "denied") {
		t.Fatalf("error response failed: err=%v validate=%v", err, errResp.Validate())
	}
}
