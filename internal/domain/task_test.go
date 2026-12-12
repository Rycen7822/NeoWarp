package domain

import (
	"errors"
	"testing"
	"time"
)

func TestTaskStateMachineMatchesADESection71Exhaustively(t *testing.T) {
	states := AllTaskStates()
	if len(states) != 13 {
		t.Fatalf("len(AllTaskStates()) = %d, want 13", len(states))
	}

	// Exact 25 arrows from ADE §7.1 stateDiagram-v2.
	allowedEdges := [][2]TaskState{
		{TaskQueued, TaskBlocked},
		{TaskQueued, TaskRunning},
		{TaskQueued, TaskWaitingResource},
		{TaskQueued, TaskCancelled},
		{TaskBlocked, TaskQueued},
		{TaskBlocked, TaskSkipped},
		{TaskWaitingResource, TaskQueued},
		{TaskWaitingResource, TaskCancelled},
		{TaskRunning, TaskWaitingInput},
		{TaskRunning, TaskVerifying},
		{TaskRunning, TaskOutcomeUnknown},
		{TaskRunning, TaskFailed},
		{TaskRunning, TaskCancelling},
		{TaskWaitingInput, TaskRunning},
		{TaskWaitingInput, TaskCancelling},
		{TaskVerifying, TaskSucceeded},
		{TaskVerifying, TaskRetryWait},
		{TaskVerifying, TaskCancelling},
		{TaskRetryWait, TaskQueued},
		{TaskRetryWait, TaskCancelled},
		{TaskOutcomeUnknown, TaskRunning},
		{TaskOutcomeUnknown, TaskVerifying},
		{TaskOutcomeUnknown, TaskCancelling},
		{TaskCancelling, TaskCancelled},
		{TaskCancelling, TaskOutcomeUnknown},
	}

	allowed := make(map[[2]TaskState]bool, len(allowedEdges))
	for _, e := range allowedEdges {
		allowed[e] = true
	}

	for _, from := range states {
		if !from.Valid() {
			t.Fatalf("state %q reported invalid", from)
		}
		outgoing := 0
		for _, to := range states {
			want := allowed[[2]TaskState{from, to}]
			got := CanTransition(from, to)
			if got != want {
				t.Errorf("CanTransition(%q, %q) = %v, want %v", from, to, got, want)
			}
			if got {
				outgoing++
			}
		}
		wantTerminal := outgoing == 0
		if IsTerminal(from) != wantTerminal {
			t.Errorf("IsTerminal(%q) = %v, want %v (outgoing=%d)", from, IsTerminal(from), wantTerminal, outgoing)
		}
	}

	if CanTransition(TaskState("unknown"), TaskQueued) {
		t.Fatal("unknown state must not transition")
	}
}

func TestGoalBudgetLimitsAndTaskFencing(t *testing.T) {
	now := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)
	goal := Goal{
		GoalID:      "g-1",
		WorkspaceID: "ws-local",
		Title:       "Autonomous test fix",
		State:       GoalActive,
		Budgets: BudgetLimits{
			CostUSDBudget:     5.0,
			TokenBudget:       200_000,
			TurnBudget:        20,
			WallClockBudgetMs: 600_000,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := goal.Validate(); err != nil {
		t.Fatalf("goal.Validate(): %v", err)
	}
	if dim, ok := goal.Budgets.Exceeded(BudgetUsage{CostUSD: 4.9, Tokens: 100, Turns: 1, WallClockMs: 1000}); ok {
		t.Fatalf("expected within budget, exceeded %q", dim)
	}
	if dim, ok := goal.Budgets.Exceeded(BudgetUsage{Tokens: 200_000}); !ok || dim != "token_budget" {
		t.Fatalf("Exceeded(token) = (%q, %v), want (token_budget, true)", dim, ok)
	}
	if dim, ok := goal.Budgets.Exceeded(BudgetUsage{WallClockMs: 600_001}); !ok || dim != "wall_clock_budget_ms" {
		t.Fatalf("Exceeded(wall) = (%q, %v), want (wall_clock_budget_ms, true)", dim, ok)
	}

	deadline := now.Add(5 * time.Minute)
	task := Task{
		TaskID:        "t-1",
		GoalID:        "g-1",
		Kind:          "code.test",
		SpecVersion:   1,
		State:         TaskQueued,
		Attempt:       0,
		LeaseOwner:    "neowarpd",
		LeaseDeadline: &deadline,
		FenceToken:    3,
		OperationID:   "op-1",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := task.Validate(); err != nil {
		t.Fatalf("task.Validate(): %v", err)
	}
	if !task.CanCancelAtomically() {
		t.Fatal("queued task must cancel atomically")
	}
	if err := task.CheckFence(3); err != nil {
		t.Fatalf("CheckFence(3): %v", err)
	}
	if err := task.CheckFence(2); !errors.Is(err, ErrStaleFenceToken) {
		t.Fatalf("CheckFence(2) expected ErrStaleFenceToken, got %v", err)
	}
	if err := task.TransitionTo(TaskSucceeded); !errors.Is(err, ErrInvalidTaskTransition) {
		t.Fatalf("queued -> succeeded expected ErrInvalidTaskTransition, got %v", err)
	}
	for _, next := range []TaskState{TaskRunning, TaskVerifying, TaskSucceeded} {
		if err := task.TransitionTo(next); err != nil {
			t.Fatalf("TransitionTo(%q): %v", next, err)
		}
	}
	if task.CanCancelAtomically() {
		t.Fatal("succeeded task cannot cancel atomically")
	}
}

func TestOperationRecordCanonicalPayloadHashAndMismatchRejection(t *testing.T) {
	h1, err := CanonicalJSONHash([]byte(`{"b": 2, "a": {"y": true, "x": [1, 2]}}`))
	if err != nil {
		t.Fatalf("CanonicalJSONHash 1: %v", err)
	}
	h2, err := CanonicalJSONHash([]byte(`{"a":{"x":[1,2],"y":true},"b":2}`))
	if err != nil {
		t.Fatalf("CanonicalJSONHash 2: %v", err)
	}
	if h1 != h2 {
		t.Fatalf("canonical hashes differed for equivalent JSON: %s vs %s", h1, h2)
	}

	h3, err := CanonicalPayloadHash(map[string]any{"b": 3, "a": map[string]any{"x": []int{1, 2}, "y": true}})
	if err != nil {
		t.Fatalf("CanonicalPayloadHash: %v", err)
	}
	if h3 == h1 {
		t.Fatal("distinct payloads produced identical hash")
	}

	rec := OperationRecord{
		OperationID: "op-create-pr-1",
		Kind:        "github.pr.create",
		PayloadHash: h1,
		State:       OperationDispatched,
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("rec.Validate(): %v", err)
	}
	if err := rec.VerifyIdempotent("op-create-pr-1", h2); err != nil {
		t.Fatalf("VerifyIdempotent identical hash failed: %v", err)
	}
	if err := rec.VerifyIdempotent("op-create-pr-1", h3); !errors.Is(err, ErrOperationPayloadMismatch) {
		t.Fatalf("expected ErrOperationPayloadMismatch, got %v", err)
	}
}
