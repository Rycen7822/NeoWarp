package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// TaskState enumerates all 13 states from the ADE §7.1 stateDiagram-v2.
type TaskState string

const (
	TaskQueued          TaskState = "queued"
	TaskBlocked         TaskState = "blocked"
	TaskSkipped         TaskState = "skipped"
	TaskRunning         TaskState = "running"
	TaskWaitingResource TaskState = "waiting_resource"
	TaskWaitingInput    TaskState = "waiting_input"
	TaskVerifying       TaskState = "verifying"
	TaskRetryWait       TaskState = "retry_wait"
	TaskOutcomeUnknown  TaskState = "outcome_unknown"
	TaskFailed          TaskState = "failed"
	TaskCancelling      TaskState = "cancelling"
	TaskCancelled       TaskState = "cancelled"
	TaskSucceeded       TaskState = "succeeded"
)

// AllTaskStates returns all 13 task states in canonical order.
func AllTaskStates() []TaskState {
	return []TaskState{
		TaskQueued,
		TaskBlocked,
		TaskSkipped,
		TaskRunning,
		TaskWaitingResource,
		TaskWaitingInput,
		TaskVerifying,
		TaskRetryWait,
		TaskOutcomeUnknown,
		TaskFailed,
		TaskCancelling,
		TaskCancelled,
		TaskSucceeded,
	}
}

// Valid reports whether s is one of the 13 ADE §7.1 task states.
func (s TaskState) Valid() bool {
	switch s {
	case TaskQueued, TaskBlocked, TaskSkipped, TaskRunning,
		TaskWaitingResource, TaskWaitingInput, TaskVerifying,
		TaskRetryWait, TaskOutcomeUnknown, TaskFailed,
		TaskCancelling, TaskCancelled, TaskSucceeded:
		return true
	}
	return false
}

// IsTerminal reports whether state has no outgoing transitions in ADE §7.1.
func IsTerminal(state TaskState) bool {
	switch state {
	case TaskSkipped, TaskFailed, TaskCancelled, TaskSucceeded:
		return true
	}
	return false
}

// CanTransition strictly implements every transition arrow in ADE §7.1's
// stateDiagram-v2 (25 allowed transitions across 13 states).
func CanTransition(from, to TaskState) bool {
	switch from {
	case TaskQueued:
		switch to {
		case TaskBlocked, TaskRunning, TaskWaitingResource, TaskCancelled:
			return true
		}
	case TaskBlocked:
		return to == TaskQueued || to == TaskSkipped
	case TaskWaitingResource:
		return to == TaskQueued || to == TaskCancelled
	case TaskRunning:
		switch to {
		case TaskWaitingInput, TaskVerifying, TaskOutcomeUnknown, TaskFailed, TaskCancelling:
			return true
		}
	case TaskWaitingInput:
		return to == TaskRunning || to == TaskCancelling
	case TaskVerifying:
		switch to {
		case TaskSucceeded, TaskRetryWait, TaskCancelling:
			return true
		}
	case TaskRetryWait:
		return to == TaskQueued || to == TaskCancelled
	case TaskOutcomeUnknown:
		switch to {
		case TaskRunning, TaskVerifying, TaskCancelling:
			return true
		}
	case TaskCancelling:
		return to == TaskCancelled || to == TaskOutcomeUnknown
	}
	return false
}

// Task and operation sentinel errors.
var (
	ErrInvalidTask              = errors.New("domain: invalid task")
	ErrInvalidTaskTransition    = errors.New("domain: invalid task state transition")
	ErrStaleFenceToken          = errors.New("domain: stale fence token")
	ErrInvalidOperation         = errors.New("domain: invalid operation record")
	ErrOperationPayloadMismatch = errors.New("domain: operation_id reused with different payload hash")
)

// ResourceClaim describes a resource requested by a task (e.g., GPU UUID,
// heavy test slot, software agent slot, or worktree).
type ResourceClaim struct {
	ResourceID string `json:"resource_id,omitempty"`
	Kind       string `json:"kind"`
	Exclusive  bool   `json:"exclusive"`
	Units      int    `json:"units,omitempty"`
}

// Task is the durable task record specified in ADE §7.1.
type Task struct {
	TaskID         string          `json:"task_id"`
	GoalID         string          `json:"goal_id"`
	Kind           string          `json:"kind"`
	SpecVersion    int             `json:"spec_version"`
	State          TaskState       `json:"state"`
	Attempt        int             `json:"attempt"`
	LeaseOwner     string          `json:"lease_owner,omitempty"`
	LeaseDeadline  *time.Time      `json:"lease_deadline,omitempty"`
	FenceToken     uint64          `json:"fence_token"`
	ResourceClaims []ResourceClaim `json:"resource_claims,omitempty"`
	DependsOn      []string        `json:"depends_on,omitempty"`
	RunnerJobID    string          `json:"runner_job_id,omitempty"`
	ResultRef      string          `json:"result_ref,omitempty"`
	OperationID    string          `json:"operation_id,omitempty"`
	PluginID       string          `json:"plugin_id,omitempty"`
	PluginVersion  string          `json:"plugin_version,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// Validate checks Task field invariants.
func (t Task) Validate() error {
	if strings.TrimSpace(t.TaskID) == "" {
		return fmt.Errorf("%w: task_id is required", ErrInvalidTask)
	}
	if strings.TrimSpace(t.GoalID) == "" {
		return fmt.Errorf("%w: goal_id is required", ErrInvalidTask)
	}
	if strings.TrimSpace(t.Kind) == "" {
		return fmt.Errorf("%w: kind is required", ErrInvalidTask)
	}
	if t.SpecVersion < 1 {
		return fmt.Errorf("%w: spec_version must be >= 1", ErrInvalidTask)
	}
	if !t.State.Valid() {
		return fmt.Errorf("%w: unknown state %q", ErrInvalidTask, t.State)
	}
	if t.Attempt < 0 {
		return fmt.Errorf("%w: negative attempt %d", ErrInvalidTask, t.Attempt)
	}
	return nil
}

// TransitionTo validates and applies a state transition according to ADE §7.1.
func (t *Task) TransitionTo(next TaskState) error {
	if !CanTransition(t.State, next) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTaskTransition, t.State, next)
	}
	t.State = next
	return nil
}

// CheckFence verifies a worker or runner write-back fence_token against t.
func (t Task) CheckFence(token uint64) error {
	if token == 0 || token != t.FenceToken {
		return fmt.Errorf("%w: got %d, current %d", ErrStaleFenceToken, token, t.FenceToken)
	}
	return nil
}

// CanCancelAtomically reports whether t has no running process and may move
// directly to TaskCancelled without entering TaskCancelling (ADE §7.1).
func (t Task) CanCancelAtomically() bool {
	return t.State == TaskQueued || t.State == TaskWaitingResource || t.State == TaskRetryWait
}

// OperationState tracks the lifecycle of an idempotent side-effect record.
type OperationState string

const (
	OperationPending    OperationState = "pending"
	OperationDispatched OperationState = "dispatched"
	OperationSucceeded  OperationState = "succeeded"
	OperationFailed     OperationState = "failed"
	OperationCancelled  OperationState = "cancelled"
	OperationUnknown    OperationState = "unknown"
)

// Valid reports whether s is a recognized OperationState.
func (s OperationState) Valid() bool {
	switch s {
	case OperationPending, OperationDispatched, OperationSucceeded,
		OperationFailed, OperationCancelled, OperationUnknown:
		return true
	}
	return false
}

// OperationRecord binds a stable operation_id to a canonical payload_hash so
// retries remain idempotent while reusing the same operation_id with modified
// parameters is rejected (ADE §7.1, §9.2).
type OperationRecord struct {
	OperationID      string         `json:"operation_id"`
	Kind             string         `json:"kind"`
	PayloadHash      string         `json:"payload_hash"`
	State            OperationState `json:"state"`
	ExternalEntityID string         `json:"external_entity_id,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
}

// Validate checks OperationRecord invariants.
func (r OperationRecord) Validate() error {
	if strings.TrimSpace(r.OperationID) == "" {
		return fmt.Errorf("%w: operation_id is required", ErrInvalidOperation)
	}
	if strings.TrimSpace(r.Kind) == "" {
		return fmt.Errorf("%w: kind is required", ErrInvalidOperation)
	}
	if strings.TrimSpace(r.PayloadHash) == "" {
		return fmt.Errorf("%w: payload_hash is required", ErrInvalidOperation)
	}
	if !r.State.Valid() {
		return fmt.Errorf("%w: invalid state %q", ErrInvalidOperation, r.State)
	}
	return nil
}

// VerifyIdempotent confirms that a retry carrying operationID and payloadHash
// matches r. Same operation_id with a different payload_hash returns
// ErrOperationPayloadMismatch.
func (r OperationRecord) VerifyIdempotent(operationID, payloadHash string) error {
	if operationID != r.OperationID {
		return fmt.Errorf("%w: operation_id %q != %q", ErrInvalidOperation, operationID, r.OperationID)
	}
	if payloadHash != r.PayloadHash {
		return fmt.Errorf("%w: operation_id=%q got=%q want=%q",
			ErrOperationPayloadMismatch, operationID, payloadHash, r.PayloadHash)
	}
	return nil
}

// CanonicalPayloadHash marshals v and hashes its canonical JSON form (compact
// UTF-8 with recursively sorted object keys).
func CanonicalPayloadHash(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshal operation payload: %w", err)
	}
	return CanonicalJSONHash(raw)
}

// CanonicalJSONHash parses raw JSON, emits canonical sorted-key compact JSON,
// and returns its lowercase SHA-256 hex digest.
func CanonicalJSONHash(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return "", fmt.Errorf("decode operation json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return "", fmt.Errorf("%w: trailing JSON data in payload", ErrInvalidOperation)
	}
	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, val); err != nil {
		return "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

func writeCanonicalJSON(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(x.String())
	case string:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, elem := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalJSON(buf, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, err := json.Marshal(k)
			if err != nil {
				return err
			}
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonicalJSON(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	}
	return nil
}
