package integrationsv1

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Minimum interval between OS wake/trigger invocations.
const MinOSWakeFrequency = time.Minute

// Opt-in OS wake/trigger sentinel errors.
var (
	ErrInvalidTriggerSpec      = errors.New("integrationsv1: invalid trigger specification")
	ErrOSWakeOptInRequired     = errors.New("integrationsv1: OS wake/trigger requires explicit user opt-in")
	ErrDefaultStartupDaemon    = errors.New("integrationsv1: startup daemon must be disabled by default")
	ErrTriggerAuthRequired     = errors.New("integrationsv1: OS wake/trigger must require local authentication")
	ErrTriggerCeilingForbidden = errors.New("integrationsv1: automated triggers cannot hold L3 permission ceiling")
)

// TriggerKind classifies how a scheduled or external event wakes neowarpd.
type TriggerKind string

const (
	TriggerManual      TriggerKind = "manual"
	TriggerWebhook     TriggerKind = "webhook"
	TriggerSchedule    TriggerKind = "schedule"
	TriggerGitHubEvent TriggerKind = "github_event"
	TriggerFileWatch   TriggerKind = "file_watch"
)

// Valid reports whether k is a known trigger kind.
func (k TriggerKind) Valid() bool {
	switch k {
	case TriggerManual, TriggerWebhook, TriggerSchedule, TriggerGitHubEvent, TriggerFileWatch:
		return true
	}
	return false
}

// WakeMechanism identifies the host OS wake mechanism (default is WakeNone).
type WakeMechanism string

const (
	WakeNone                 WakeMechanism = "none"
	WakeSystemdTimer         WakeMechanism = "systemd_timer"
	WakeLaunchdAgent         WakeMechanism = "launchd_agent"
	WakeWindowsTaskScheduler WakeMechanism = "windows_task_scheduler"
)

// Valid reports whether m is a known OS wake mechanism.
func (m WakeMechanism) Valid() bool {
	switch m {
	case WakeNone, WakeSystemdTimer, WakeLaunchdAgent, WakeWindowsTaskScheduler:
		return true
	}
	return false
}

// OSWakePolicy configures strictly opt-in OS wake/trigger behavior.
// Default policy guarantees 0 startup daemons and WakeNone.
type OSWakePolicy struct {
	OptInConfirmed        bool          `json:"opt_in_confirmed"`
	ConfirmedBy           string        `json:"confirmed_by,omitempty"`
	ConfirmedAt           time.Time     `json:"confirmed_at,omitempty"`
	StartupDaemonEnabled  bool          `json:"startup_daemon_enabled"`
	WakeMechanism         WakeMechanism `json:"wake_mechanism"`
	BackgroundDaemonCount int           `json:"background_daemon_count"`
	MaxWakeFrequency      time.Duration `json:"max_wake_frequency,omitempty"`
	RequireLocalAuth      bool          `json:"require_local_auth"`
	AllowOnBattery        bool          `json:"allow_on_battery"`
}

// DefaultOSWakePolicy returns the mandatory zero-startup-daemon default policy.
func DefaultOSWakePolicy() OSWakePolicy {
	return OSWakePolicy{
		OptInConfirmed:        false,
		StartupDaemonEnabled:  false,
		WakeMechanism:         WakeNone,
		BackgroundDaemonCount: 0,
		RequireLocalAuth:      true,
		AllowOnBattery:        false,
	}
}

// Validate enforces zero default startup daemon and explicit opt-in invariants.
func (p OSWakePolicy) Validate() error {
	if !p.WakeMechanism.Valid() || p.BackgroundDaemonCount < 0 {
		return ErrInvalidTriggerSpec
	}
	if !p.OptInConfirmed {
		if p.StartupDaemonEnabled || p.BackgroundDaemonCount != 0 {
			return ErrDefaultStartupDaemon
		}
		if p.WakeMechanism != WakeNone {
			return ErrOSWakeOptInRequired
		}
		return nil
	}
	if strings.TrimSpace(p.ConfirmedBy) == "" || p.ConfirmedAt.IsZero() {
		return ErrOSWakeOptInRequired
	}
	if !p.RequireLocalAuth {
		return ErrTriggerAuthRequired
	}
	if p.WakeMechanism != WakeNone && p.MaxWakeFrequency < MinOSWakeFrequency {
		return ErrInvalidTriggerSpec
	}
	if !p.StartupDaemonEnabled && p.BackgroundDaemonCount > 0 {
		return ErrDefaultStartupDaemon
	}
	return nil
}

// TriggerSpec defines one opt-in wake/trigger rule registered with neowarpd.
type TriggerSpec struct {
	TriggerID         string       `json:"trigger_id"`
	WorkspaceID       string       `json:"workspace_id"`
	Kind              TriggerKind  `json:"kind"`
	Enabled           bool         `json:"enabled"`
	Schedule          string       `json:"schedule,omitempty"`
	EventFilter       string       `json:"event_filter,omitempty"`
	PermissionCeiling string       `json:"permission_ceiling"`
	WakePolicy        OSWakePolicy `json:"wake_policy"`
	CreatedAt         time.Time    `json:"created_at"`
}

// Validate checks trigger registration safety invariants.
func (s TriggerSpec) Validate() error {
	if strings.TrimSpace(s.TriggerID) == "" || strings.TrimSpace(s.WorkspaceID) == "" || !s.Kind.Valid() {
		return ErrInvalidTriggerSpec
	}
	if err := s.WakePolicy.Validate(); err != nil {
		return err
	}
	switch s.PermissionCeiling {
	case "L0", "L1", "L2":
	case "L3":
		return ErrTriggerCeilingForbidden
	default:
		return ErrInvalidTriggerSpec
	}
	if s.Enabled && !s.WakePolicy.OptInConfirmed {
		return ErrOSWakeOptInRequired
	}
	if s.Kind == TriggerSchedule && s.Enabled && strings.TrimSpace(s.Schedule) == "" {
		return ErrInvalidTriggerSpec
	}
	return nil
}

// OSTriggerManager manages opt-in OS wake/trigger registrations.
// Implementations must keep DaemonCount() == 0 until the user opts in.
type OSTriggerManager interface {
	Register(ctx context.Context, spec TriggerSpec) error
	Unregister(ctx context.Context, triggerID string) error
	List(ctx context.Context) ([]TriggerSpec, error)
	DaemonCount() int
}
