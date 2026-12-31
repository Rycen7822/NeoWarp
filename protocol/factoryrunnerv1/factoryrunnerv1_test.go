package factoryrunnerv1

import (
	"encoding/json"
	"testing"
)

func TestSandboxTierAndFieldValidators(t *testing.T) {
	if ValidSandboxTier(2) || ValidSandboxTier(6) || !ValidSandboxTier(3) || !ValidSandboxTier(4) || !ValidSandboxTier(5) {
		t.Fatal("ValidSandboxTier failed")
	}
	if !ConfigFieldString.Valid() || !ConfigFieldSecret.Valid() || ConfigFieldType("invalid").Valid() {
		t.Fatal("ConfigFieldType.Valid failed")
	}
}

func TestRunnerWireRoundTrip(t *testing.T) {
	m := Manifest{
		ProtocolVersion: ProtocolVersion,
		ID:              "docker",
		DisplayName:     "Docker Sandbox",
		SandboxTier:     3,
		Command:         "./factory-runners/neowarp-runner-docker.exe",
		Capabilities:    Capabilities{PauseResume: true, NetworkPolicy: true, Snapshot: true},
		ConfigSchema: []ConfigField{
			{Key: "image", Type: ConfigFieldString, Required: true, Default: "golang:1.24"},
		},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	var decoded Manifest
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if decoded.ID != "docker" || decoded.SandboxTier != 3 || !decoded.Capabilities.NetworkPolicy {
		t.Fatalf("manifest round-trip mismatch: %+v", decoded)
	}

	prep := PrepareEnvParams{
		EnvID:         "env-1",
		WorkspaceDir:  "/work/repo",
		NetworkPolicy: &NetworkPolicy{Mode: "allowlist", AllowDomains: []string{"api.github.com"}},
	}
	rawPrep, err := json.Marshal(prep)
	if err != nil {
		t.Fatalf("marshal prepare: %v", err)
	}
	var decodedPrep PrepareEnvParams
	if err := json.Unmarshal(rawPrep, &decodedPrep); err != nil {
		t.Fatalf("unmarshal prepare: %v", err)
	}
	if decodedPrep.EnvID != "env-1" || decodedPrep.NetworkPolicy == nil || len(decodedPrep.NetworkPolicy.AllowDomains) != 1 {
		t.Fatalf("prepare round-trip mismatch: %+v", decodedPrep)
	}

	ev := StreamEventNotification{
		EnvID:       "env-1",
		StageRunID:  "sr-1",
		Seq:         42,
		Stream:      "stderr",
		Kind:        "chunk",
		Data:        "build ok\n",
		TimestampMs: 1700000000000,
	}
	rawEv, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	var decodedEv StreamEventNotification
	if err := json.Unmarshal(rawEv, &decodedEv); err != nil {
		t.Fatalf("unmarshal event: %v", err)
	}
	if decodedEv.Seq != 42 || decodedEv.Stream != "stderr" || decodedEv.Data != "build ok\n" {
		t.Fatalf("event round-trip mismatch: %+v", decodedEv)
	}
}
