package store

import (
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// GoalFilter scopes ListGoals queries.
type GoalFilter struct {
	WorkspaceID string
	State       domain.GoalState
	Limit       int
}

// Operation represents a row in the idempotent operations ledger.
type Operation struct {
	ID               int64                 `json:"id"`
	OperationID      string                `json:"operation_id"`
	Kind             string                `json:"kind"`
	PayloadHash      string                `json:"payload_hash"`
	PayloadJSON      string                `json:"payload_json"`
	State            domain.OperationState `json:"state"`
	ExternalEntityID string                `json:"external_entity_id,omitempty"`
	ResultJSON       string                `json:"result_json,omitempty"`
	ErrorMessage     string                `json:"error_message,omitempty"`
	CreatedAt        time.Time             `json:"created_at"`
	UpdatedAt        time.Time             `json:"updated_at"`
}

// RecordOperationRequest inserts or idempotently verifies an operation record.
// Either Payload (any JSON-marshalable value) or PayloadJSON is canonically
// hashed with SHA-256.
type RecordOperationRequest struct {
	OperationID      string
	Kind             string
	Payload          any
	PayloadJSON      string
	PayloadHash      string
	State            domain.OperationState
	ExternalEntityID string
	ResultJSON       string
	ErrorMessage     string
	CreatedAt        time.Time
}

// OperationFilter scopes ListOperations queries.
type OperationFilter struct {
	State domain.OperationState
	Kind  string
	Limit int
}

// TaskRecord extends domain.Task with SQLite-persisted scheduling columns.
type TaskRecord struct {
	domain.Task
	SpecJSON     string     `json:"spec_json,omitempty"`
	NextWakeupAt *time.Time `json:"next_wakeup_at,omitempty"`
}

// TaskFilter scopes ListTasks queries.
type TaskFilter struct {
	GoalID       string
	State        domain.TaskState
	States       []domain.TaskState
	WakeupBefore *time.Time
	Limit        int
}

// LeaseClaim specifies an additional resource lease acquired during ClaimTaskTx.
type LeaseClaim struct {
	LeaseID      string
	ResourceID   string
	ResourceKind string
}

// ClaimTaskRequest specifies the parameters for an atomic ClaimTaskTx.
type ClaimTaskRequest struct {
	TaskID        string
	LeaseOwner    string
	LeaseID       string
	ResourceID    string
	ResourceKind  string
	ExtraLeases   []LeaseClaim
	LeaseTTL      time.Duration
	LeaseDeadline time.Time
	AttemptID     string
	OperationID   string
	OperationKind string
	OutboxTarget  string
	OutboxAction  string
	Payload       any
	PayloadJSON   string
	RunnerJobID   string
	Now           time.Time
}

// ClaimTaskResult returns every record atomically written by ClaimTaskTx.
type ClaimTaskResult struct {
	Task      TaskRecord  `json:"task"`
	Lease     Lease       `json:"lease"`
	Leases    []Lease     `json:"leases,omitempty"`
	Attempt   TaskAttempt `json:"attempt"`
	Operation Operation   `json:"operation"`
	Outbox    OutboxEntry `json:"outbox"`
}

// TaskFenceUpdate describes a strict CAS task update guarded by fence_token.
type TaskFenceUpdate struct {
	TaskID             string
	FenceToken         uint64
	State              *domain.TaskState
	LeaseOwner         *string
	LeaseDeadline      *time.Time
	ClearLeaseDeadline bool
	RunnerJobID        *string
	ResultRef          *string
	OperationID        *string
	NextWakeupAt       *time.Time
	ClearNextWakeupAt  bool
	IncrementFence     bool
	Now                time.Time
}

// TaskTransitionRequest describes a daemon-owned, state-machine-validated task
// transition with CAS on expected FromState and FenceToken (including
// fence_token == 0 for unclaimed pre-claim DAG/lifecycle transitions).
type TaskTransitionRequest struct {
	TaskID            string
	FromState         domain.TaskState
	ToState           domain.TaskState
	FenceToken        uint64
	NextWakeupAt      *time.Time
	ClearNextWakeupAt bool
	ResultRef         *string
	Now               time.Time
}

// TaskAttempt represents a row in task_attempts.
type TaskAttempt struct {
	AttemptID        string     `json:"attempt_id"`
	TaskID           string     `json:"task_id"`
	Attempt          int        `json:"attempt"`
	OperationID      string     `json:"operation_id,omitempty"`
	FenceToken       uint64     `json:"fence_token"`
	RunnerJobID      string     `json:"runner_job_id,omitempty"`
	RunnerPID        int        `json:"runner_pid,omitempty"`
	ProcessStartTime int64      `json:"process_start_time,omitempty"`
	State            string     `json:"state"`
	ExitCode         *int       `json:"exit_code,omitempty"`
	ErrorMessage     string     `json:"error_message,omitempty"`
	StartedAt        time.Time  `json:"started_at"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
}

// LeaseState is the lifecycle state of a resource or task lease.
type LeaseState string

const (
	LeaseActive   LeaseState = "active"
	LeaseReleased LeaseState = "released"
	LeaseExpired  LeaseState = "expired"
	LeaseFrozen   LeaseState = "frozen"
)

// Valid reports whether s is a valid LeaseState.
func (s LeaseState) Valid() bool {
	switch s {
	case LeaseActive, LeaseReleased, LeaseExpired, LeaseFrozen:
		return true
	}
	return false
}

// Lease represents an exclusive resource/task lease with a monotonic fence token.
type Lease struct {
	LeaseID      string     `json:"lease_id"`
	ResourceID   string     `json:"resource_id"`
	ResourceKind string     `json:"resource_kind"`
	TaskID       string     `json:"task_id"`
	Owner        string     `json:"owner"`
	FenceToken   uint64     `json:"fence_token"`
	State        LeaseState `json:"state"`
	AcquiredAt   time.Time  `json:"acquired_at"`
	DeadlineAt   time.Time  `json:"deadline_at"`
	ReleasedAt   *time.Time `json:"released_at,omitempty"`
}

// LeaseFilter scopes ListLeases queries.
type LeaseFilter struct {
	TaskID        string
	ResourceID    string
	State         LeaseState
	ExpiredBefore *time.Time
	Limit         int
}

// OutboxStatus tracks dispatch reconciliation of a transactional outbox row.
type OutboxStatus string

const (
	OutboxPending    OutboxStatus = "pending"
	OutboxDispatched OutboxStatus = "dispatched"
	OutboxReconciled OutboxStatus = "reconciled"
	OutboxFailed     OutboxStatus = "failed"
	OutboxCancelled  OutboxStatus = "cancelled"
)

// Valid reports whether s is a valid OutboxStatus.
func (s OutboxStatus) Valid() bool {
	switch s {
	case OutboxPending, OutboxDispatched, OutboxReconciled, OutboxFailed, OutboxCancelled:
		return true
	}
	return false
}

// OutboxEntry represents a row in the transactional outbox table.
type OutboxEntry struct {
	OutboxID     int64        `json:"outbox_id"`
	TaskID       string       `json:"task_id,omitempty"`
	OperationID  string       `json:"operation_id"`
	FenceToken   uint64       `json:"fence_token"`
	Target       string       `json:"target"`
	Action       string       `json:"action"`
	PayloadJSON  string       `json:"payload_json"`
	Status       OutboxStatus `json:"status"`
	DispatchedAt *time.Time   `json:"dispatched_at,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
}

// OutboxFilter scopes ListOutbox queries.
type OutboxFilter struct {
	Status      OutboxStatus
	TaskID      string
	OperationID string
	Limit       int
}

// Event represents an idempotent event log row deduplicated by
// (source, source_seq, schema_version).
type Event struct {
	EventID       int64     `json:"event_id"`
	Source        string    `json:"source"`
	SourceSeq     int64     `json:"source_seq"`
	SchemaVersion int       `json:"schema_version"`
	EventType     string    `json:"event_type"`
	GoalID        string    `json:"goal_id,omitempty"`
	TaskID        string    `json:"task_id,omitempty"`
	PayloadJSON   string    `json:"payload_json"`
	Redacted      bool      `json:"redacted"`
	CreatedAt     time.Time `json:"created_at"`
}

// EventFilter scopes ReadEventsSince queries.
type EventFilter struct {
	GoalID    string
	TaskID    string
	Source    string
	EventType string
	Limit     int
}

// SessionState is the lifecycle state of a durable Agent/PTY session.
type SessionState string

const (
	SessionActive    SessionState = "active"
	SessionSuspended SessionState = "suspended"
	SessionClosed    SessionState = "closed"
	SessionFailed    SessionState = "failed"
)

// Valid reports whether s is a valid SessionState.
func (s SessionState) Valid() bool {
	switch s {
	case SessionActive, SessionSuspended, SessionClosed, SessionFailed:
		return true
	}
	return false
}

// SessionRecord represents a row in the sessions table.
type SessionRecord struct {
	SessionID         string                  `json:"session_id"`
	WorkspaceID       string                  `json:"workspace_id"`
	GoalID            string                  `json:"goal_id,omitempty"`
	TaskID            string                  `json:"task_id,omitempty"`
	Provider          string                  `json:"provider"`
	ProtocolTier      rpcv1.AgentProtocolTier `json:"protocol_tier"`
	HostKind          string                  `json:"host_kind"`
	HostID            string                  `json:"host_id,omitempty"`
	Cwd               string                  `json:"cwd"`
	ProviderSessionID string                  `json:"provider_session_id,omitempty"`
	TranscriptPath    string                  `json:"transcript_path,omitempty"`
	ResumeCommand     string                  `json:"resume_command,omitempty"`
	CapabilitiesJSON  string                  `json:"capabilities_json"`
	State             SessionState            `json:"state"`
	CreatedAt         time.Time               `json:"created_at"`
	UpdatedAt         time.Time               `json:"updated_at"`
}

// SessionFilter scopes ListSessions queries.
type SessionFilter struct {
	WorkspaceID string
	GoalID      string
	TaskID      string
	Provider    string
	State       SessionState
	Limit       int
}

// RiskLevel classifies action governance tiers L0-L3 (ADE §7.3).
type RiskLevel string

const (
	RiskL0 RiskLevel = "L0"
	RiskL1 RiskLevel = "L1"
	RiskL2 RiskLevel = "L2"
	RiskL3 RiskLevel = "L3"
)

// Valid reports whether r is one of L0, L1, L2, L3.
func (r RiskLevel) Valid() bool {
	switch r {
	case RiskL0, RiskL1, RiskL2, RiskL3:
		return true
	}
	return false
}

// ApprovalStatus tracks the resolution of an approval request.
type ApprovalStatus string

const (
	ApprovalPending     ApprovalStatus = "pending"
	ApprovalApproved    ApprovalStatus = "approved"
	ApprovalRejected    ApprovalStatus = "rejected"
	ApprovalExpired     ApprovalStatus = "expired"
	ApprovalInvalidated ApprovalStatus = "invalidated"
)

// Valid reports whether s is a valid ApprovalStatus.
func (s ApprovalStatus) Valid() bool {
	switch s {
	case ApprovalPending, ApprovalApproved, ApprovalRejected, ApprovalExpired, ApprovalInvalidated:
		return true
	}
	return false
}

// Approval represents a row in the approvals table.
type Approval struct {
	ApprovalID     string         `json:"approval_id"`
	GoalID         string         `json:"goal_id"`
	TaskID         string         `json:"task_id"`
	OperationID    string         `json:"operation_id,omitempty"`
	RiskLevel      RiskLevel      `json:"risk_level"`
	ActionSummary  string         `json:"action_summary"`
	ScopeHash      string         `json:"scope_hash"`
	Status         ApprovalStatus `json:"status"`
	DecisionBy     string         `json:"decision_by,omitempty"`
	DecisionReason string         `json:"decision_reason,omitempty"`
	ExpiresAt      *time.Time     `json:"expires_at,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	DecidedAt      *time.Time     `json:"decided_at,omitempty"`
}

// ApprovalFilter scopes ListApprovals queries.
type ApprovalFilter struct {
	GoalID    string
	TaskID    string
	Status    ApprovalStatus
	RiskLevel RiskLevel
	Limit     int
}

// Artifact represents a row in the artifacts table.
type Artifact struct {
	ArtifactID      string    `json:"artifact_id"`
	GoalID          string    `json:"goal_id,omitempty"`
	TaskID          string    `json:"task_id,omitempty"`
	RunID           string    `json:"run_id,omitempty"`
	Kind            string    `json:"kind"`
	RelPath         string    `json:"rel_path"`
	MimeType        string    `json:"mime_type"`
	SizeBytes       int64     `json:"size_bytes"`
	SHA256          string    `json:"sha256"`
	RetentionPolicy string    `json:"retention_policy"`
	Evicted         bool      `json:"evicted"`
	CreatedAt       time.Time `json:"created_at"`
}

// ArtifactFilter scopes ListArtifacts queries.
type ArtifactFilter struct {
	GoalID         string
	TaskID         string
	RunID          string
	Kind           string
	IncludeEvicted bool
	Limit          int
}

// ResearchSpecRecord represents a row in the research_specs table.
type ResearchSpecRecord struct {
	SpecID                string                `json:"spec_id"`
	GoalID                string                `json:"goal_id"`
	QuestionID            string                `json:"question_id"`
	QuestionText          string                `json:"question_text"`
	HypothesisID          string                `json:"hypothesis_id"`
	HypothesisStatement   string                `json:"hypothesis_statement"`
	BaselineRef           string                `json:"baseline_ref,omitempty"`
	ControlledVariable    string                `json:"controlled_variable"`
	FalsificationCriteria string                `json:"falsification_criteria"`
	StopRule              string                `json:"stop_rule"`
	SnapshotMode          domain.SnapshotMode   `json:"snapshot_mode"`
	SnapshotRef           string                `json:"snapshot_ref"`
	Env                   domain.EnvFingerprint `json:"env"`
	Datasets              []domain.DatasetRef   `json:"datasets,omitempty"`
	CheckpointPolicy      string                `json:"checkpoint_policy"`
	SpecVersion           int                   `json:"spec_version"`
	CreatedAt             time.Time             `json:"created_at"`
}

// ResearchSpecFilter scopes ListResearchSpecs queries.
type ResearchSpecFilter struct {
	GoalID       string
	QuestionID   string
	HypothesisID string
	Limit        int
}

// ResearchRunRecord represents a row in the research_runs table with strictly
// separated ExperimentalObservation and ModelInterpretation fields (ADE §8.1).
type ResearchRunRecord struct {
	RunID                   string                   `json:"run_id"`
	SpecID                  string                   `json:"spec_id"`
	TaskID                  string                   `json:"task_id,omitempty"`
	Status                  domain.ResearchRunStatus `json:"status"`
	IsBaseline              bool                     `json:"is_baseline"`
	SnapshotRef             string                   `json:"snapshot_ref"`
	Env                     domain.EnvFingerprint    `json:"env"`
	ExitCode                *int                     `json:"exit_code,omitempty"`
	AnomalyFlags            []domain.AnomalyFlag     `json:"anomaly_flags,omitempty"`
	ConclusionID            string                   `json:"conclusion_id,omitempty"`
	ConclusionArtifactID    string                   `json:"conclusion_artifact_id,omitempty"`
	ExperimentalObservation string                   `json:"experimental_observation,omitempty"`
	ModelInterpretation     string                   `json:"model_interpretation,omitempty"`
	ReproduceCommand        string                   `json:"reproduce_command,omitempty"`
	StartedAt               time.Time                `json:"started_at"`
	FinishedAt              *time.Time               `json:"finished_at,omitempty"`
}

// ResearchRunFilter scopes ListResearchRuns queries.
type ResearchRunFilter struct {
	SpecID       string
	TaskID       string
	Status       domain.ResearchRunStatus
	BaselineOnly bool
	Limit        int
}

// MetricRecord extends domain.MetricSample with its SQLite primary key.
type MetricRecord struct {
	MetricID int64 `json:"metric_id"`
	domain.MetricSample
}

// MetricFilter scopes ListMetrics queries.
type MetricFilter struct {
	RunID   string
	Name    string
	Source  domain.MetricSource
	MinStep *int64
	MaxStep *int64
	Limit   int
}
