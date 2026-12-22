package protocol_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
)

func TestOSWakeTriggerOptInAndZeroDefaultDaemon(t *testing.T) {
	def := integrationsv1.DefaultOSWakePolicy()
	if def.OptInConfirmed || def.StartupDaemonEnabled ||
		def.WakeMechanism != integrationsv1.WakeNone || def.BackgroundDaemonCount != 0 {
		t.Fatalf("default OS wake policy must have 0 startup daemon and WakeNone, got %+v", def)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("default OS wake policy failed validation: %v", err)
	}

	unconfirmedDaemon := def
	unconfirmedDaemon.StartupDaemonEnabled = true
	if !errors.Is(unconfirmedDaemon.Validate(), integrationsv1.ErrDefaultStartupDaemon) {
		t.Fatalf("unconfirmed startup daemon must be rejected, got %v", unconfirmedDaemon.Validate())
	}
	unconfirmedWake := def
	unconfirmedWake.WakeMechanism = integrationsv1.WakeWindowsTaskScheduler
	if !errors.Is(unconfirmedWake.Validate(), integrationsv1.ErrOSWakeOptInRequired) {
		t.Fatalf("unconfirmed OS wake must be rejected, got %v", unconfirmedWake.Validate())
	}

	now := time.Now().UTC()
	optInSpec := integrationsv1.TriggerSpec{
		TriggerID:         "trig-1",
		WorkspaceID:       "ws-1",
		Kind:              integrationsv1.TriggerSchedule,
		Enabled:           true,
		Schedule:          "*/15 * * * *",
		PermissionCeiling: "L1",
		WakePolicy: integrationsv1.OSWakePolicy{
			OptInConfirmed:       true,
			ConfirmedBy:          "user@local",
			ConfirmedAt:          now,
			StartupDaemonEnabled: false,
			WakeMechanism:        integrationsv1.WakeSystemdTimer,
			MaxWakeFrequency:     15 * time.Minute,
			RequireLocalAuth:     true,
		},
		CreatedAt: now,
	}
	if err := optInSpec.Validate(); err != nil {
		t.Fatalf("valid opt-in trigger spec failed: %v", err)
	}

	l3Spec := optInSpec
	l3Spec.PermissionCeiling = "L3"
	if !errors.Is(l3Spec.Validate(), integrationsv1.ErrTriggerCeilingForbidden) {
		t.Fatalf("L3 permission ceiling on automated trigger must fail, got %v", l3Spec.Validate())
	}

	noAuth := optInSpec
	noAuth.WakePolicy.RequireLocalAuth = false
	if !errors.Is(noAuth.Validate(), integrationsv1.ErrTriggerAuthRequired) {
		t.Fatalf("wake trigger without local auth must fail, got %v", noAuth.Validate())
	}

	raw, err := json.Marshal(optInSpec)
	if err != nil {
		t.Fatalf("marshal trigger spec: %v", err)
	}
	var decoded integrationsv1.TriggerSpec
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal trigger spec: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded trigger spec invalid: %v", err)
	}
}
