package integrationsv1

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestOSWakeTriggerOptInAndZeroDefaultDaemon(t *testing.T) {
	def := DefaultOSWakePolicy()
	if def.OptInConfirmed || def.StartupDaemonEnabled || def.WakeMechanism != WakeNone || def.BackgroundDaemonCount != 0 {
		t.Fatalf("default OS wake policy must have 0 startup daemon and WakeNone, got %+v", def)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("default OS wake policy failed validation: %v", err)
	}

	unconfirmedDaemon := def
	unconfirmedDaemon.StartupDaemonEnabled = true
	if !errors.Is(unconfirmedDaemon.Validate(), ErrDefaultStartupDaemon) {
		t.Fatalf("unconfirmed startup daemon must be rejected, got %v", unconfirmedDaemon.Validate())
	}
	unconfirmedWake := def
	unconfirmedWake.WakeMechanism = WakeWindowsTaskScheduler
	if !errors.Is(unconfirmedWake.Validate(), ErrOSWakeOptInRequired) {
		t.Fatalf("unconfirmed OS wake must be rejected, got %v", unconfirmedWake.Validate())
	}

	now := time.Now().UTC()
	optInSpec := TriggerSpec{
		TriggerID:         "trig-1",
		WorkspaceID:       "ws-1",
		Kind:              TriggerSchedule,
		Enabled:           true,
		Schedule:          "*/15 * * * *",
		PermissionCeiling: "L1",
		WakePolicy: OSWakePolicy{
			OptInConfirmed:       true,
			ConfirmedBy:          "user@local",
			ConfirmedAt:          now,
			StartupDaemonEnabled: false,
			WakeMechanism:        WakeSystemdTimer,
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
	if !errors.Is(l3Spec.Validate(), ErrTriggerCeilingForbidden) {
		t.Fatalf("L3 permission ceiling on automated trigger must fail, got %v", l3Spec.Validate())
	}

	noAuth := optInSpec
	noAuth.WakePolicy.RequireLocalAuth = false
	if !errors.Is(noAuth.Validate(), ErrTriggerAuthRequired) {
		t.Fatalf("wake trigger without local auth must fail, got %v", noAuth.Validate())
	}

	raw, err := json.Marshal(optInSpec)
	if err != nil {
		t.Fatalf("marshal trigger spec: %v", err)
	}
	var decoded TriggerSpec
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal trigger spec: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded trigger spec invalid: %v", err)
	}
}
