package factoryv1

import (
	"encoding/json"
	"testing"
)

func TestTightenSafetyPresetMonotonic(t *testing.T) {
	cases := []struct {
		name string
		in   []SafetyPreset
		want SafetyPreset
	}{
		{name: "empty defaults balanced", in: nil, want: SafetyBalanced},
		{name: "all unset defaults balanced", in: []SafetyPreset{"", "  "}, want: SafetyBalanced},
		{name: "single permissive", in: []SafetyPreset{SafetyPermissive}, want: SafetyPermissive},
		{name: "permissive with unset", in: []SafetyPreset{SafetyPermissive, ""}, want: SafetyPermissive},
		{name: "balanced beats permissive", in: []SafetyPreset{SafetyPermissive, SafetyBalanced}, want: SafetyBalanced},
		{name: "strict beats balanced", in: []SafetyPreset{SafetyBalanced, SafetyStrict}, want: SafetyStrict},
		{name: "strict beats permissive", in: []SafetyPreset{SafetyStrict, SafetyPermissive}, want: SafetyStrict},
		{name: "case insensitive", in: []SafetyPreset{" PERMISSIVE ", "Balanced"}, want: SafetyBalanced},
		{name: "unknown fails closed to strict", in: []SafetyPreset{SafetyPermissive, "invalid"}, want: SafetyStrict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TightenSafetyPreset(tc.in...); got != tc.want {
				t.Fatalf("TightenSafetyPreset(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestEnumValidators(t *testing.T) {
	if !SafetyStrict.Valid() || !SafetyBalanced.Valid() || !SafetyPermissive.Valid() || SafetyPreset("other").Valid() {
		t.Fatal("SafetyPreset.Valid failed")
	}
	if !CallerHumanDesktop.Valid() || !CallerHumanChannel.Valid() || !CallerBot.Valid() || CallerKind("anon").Valid() {
		t.Fatal("CallerKind.Valid failed")
	}
	if !CallerHumanDesktop.IsHuman() || !CallerHumanChannel.IsHuman() || CallerBot.IsHuman() {
		t.Fatal("CallerKind.IsHuman failed")
	}
	if !RiskL1.Valid() || !RiskL2.Valid() || !RiskL3.Valid() || RiskLevel("L4").Valid() {
		t.Fatal("RiskLevel.Valid failed")
	}
	if RiskL1.RequiresHuman() || RiskL2.RequiresHuman() || !RiskL3.RequiresHuman() {
		t.Fatal("RiskLevel.RequiresHuman failed")
	}
	if !StateConnected.Valid() || !StateDraining.Valid() || ConnectionState("booting").Valid() {
		t.Fatal("ConnectionState.Valid failed")
	}
	if !DecisionApprove.Valid() || !DecisionReject.Valid() || ApprovalDecision("maybe").Valid() {
		t.Fatal("ApprovalDecision.Valid failed")
	}
	if !ScopeFactory.Valid() || !ScopeProject.Valid() || !ScopeAgent.Valid() || QuotaScopeType("global").Valid() {
		t.Fatal("QuotaScopeType.Valid failed")
	}
	if !ConfigFieldEnum.Valid() || ConfigFieldType("blob").Valid() {
		t.Fatal("ConfigFieldType.Valid failed")
	}
	if !EventApprovalNeeded.Valid() || EventKind("unknown").Valid() {
		t.Fatal("EventKind.Valid failed")
	}
}

func TestWirePayloadRoundTrip(t *testing.T) {
	manifest := Manifest{
		ProtocolVersion: ProtocolVersion,
		ID:              "factory",
		DisplayName:     "Software Factory",
		Command:         "./factory/neowarp-plugin-factory.exe",
		Capabilities:    Capabilities{ControlPlane: true, Approvals: true, Backup: true},
		ConfigSchema: []ConfigField{
			{Key: "safety_preset", Type: ConfigFieldEnum, Enum: []string{"strict", "balanced", "permissive"}, Default: "balanced"},
		},
		BotMCP:   &BotMCPSpec{Name: "neowarp-factory", Transport: "stdio", Args: []string{"mcp"}},
		SkillDir: "./factory/skills",
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	var decodedManifest Manifest
	if err := json.Unmarshal(raw, &decodedManifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if decodedManifest.ID != "factory" || decodedManifest.BotMCP == nil || decodedManifest.BotMCP.Name != "neowarp-factory" {
		t.Fatalf("manifest round-trip mismatch: %+v", decodedManifest)
	}

	decide := ApprovalDecideParams{
		ApprovalID: "appr-1",
		Decision:   DecisionApprove,
		RiskLevel:  RiskL3,
		CallerKind: CallerHumanDesktop,
		Actor:      "human:local",
	}
	rawDecide, err := json.Marshal(decide)
	if err != nil {
		t.Fatalf("marshal decide: %v", err)
	}
	var decodedDecide ApprovalDecideParams
	if err := json.Unmarshal(rawDecide, &decodedDecide); err != nil {
		t.Fatalf("unmarshal decide: %v", err)
	}
	if decodedDecide != decide {
		t.Fatalf("decide mismatch: got %+v, want %+v", decodedDecide, decide)
	}

	ev := FactoryEventNotification{
		Seq:         7,
		Kind:        EventQuotaHardStop,
		FactoryID:   "fac-1",
		ApprovalID:  "appr-1",
		State:       StateConnected,
		Summary:     "token quota reached",
		Payload:     json.RawMessage(`{"scope":"factory"}`),
		TimestampMs: 1700000000000,
	}
	rawEv, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	var decodedEv FactoryEventNotification
	if err := json.Unmarshal(rawEv, &decodedEv); err != nil {
		t.Fatalf("unmarshal event: %v", err)
	}
	if decodedEv.Kind != EventQuotaHardStop || decodedEv.Seq != 7 || decodedEv.FactoryID != "fac-1" {
		t.Fatalf("event mismatch: %+v", decodedEv)
	}
}
