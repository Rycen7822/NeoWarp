package domain

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// GoalState is the top-level lifecycle state of a durable automation Goal.
type GoalState string

const (
	GoalActive    GoalState = "active"
	GoalPaused    GoalState = "paused"
	GoalCompleted GoalState = "completed"
	GoalFailed    GoalState = "failed"
	GoalCancelled GoalState = "cancelled"
)

// Valid reports whether s is a recognized GoalState.
func (s GoalState) Valid() bool {
	switch s {
	case GoalActive, GoalPaused, GoalCompleted, GoalFailed, GoalCancelled:
		return true
	}
	return false
}

// IsTerminal reports whether s is a final goal state.
func (s GoalState) IsTerminal() bool {
	return s == GoalCompleted || s == GoalFailed || s == GoalCancelled
}

// ErrInvalidGoal is returned when a Goal or its budget fails validation.
var ErrInvalidGoal = errors.New("domain: invalid goal")

// BudgetLimits defines the four hard cost limits enforced by the resource
// broker (ADE §7.2). Any non-zero limit that is reached suspends the goal for
// approval.
type BudgetLimits struct {
	CostUSDBudget     float64 `json:"cost_usd_budget,omitempty"`
	TokenBudget       int64   `json:"token_budget,omitempty"`
	TurnBudget        int     `json:"turn_budget,omitempty"`
	WallClockBudgetMs int64   `json:"wall_clock_budget_ms,omitempty"`
}

// Validate checks that all budget limits are finite and non-negative.
func (b BudgetLimits) Validate() error {
	if math.IsNaN(b.CostUSDBudget) || math.IsInf(b.CostUSDBudget, 0) || b.CostUSDBudget < 0 {
		return fmt.Errorf("%w: invalid cost_usd_budget %v", ErrInvalidGoal, b.CostUSDBudget)
	}
	if b.TokenBudget < 0 {
		return fmt.Errorf("%w: negative token_budget %d", ErrInvalidGoal, b.TokenBudget)
	}
	if b.TurnBudget < 0 {
		return fmt.Errorf("%w: negative turn_budget %d", ErrInvalidGoal, b.TurnBudget)
	}
	if b.WallClockBudgetMs < 0 {
		return fmt.Errorf("%w: negative wall_clock_budget_ms %d", ErrInvalidGoal, b.WallClockBudgetMs)
	}
	return nil
}

// BudgetUsage records cumulative goal consumption across all four dimensions.
type BudgetUsage struct {
	CostUSD     float64 `json:"cost_usd,omitempty"`
	Tokens      int64   `json:"tokens,omitempty"`
	Turns       int     `json:"turns,omitempty"`
	WallClockMs int64   `json:"wall_clock_ms,omitempty"`
}

// Exceeded returns the first breached budget dimension name and true if usage
// reaches or exceeds any configured positive limit.
func (b BudgetLimits) Exceeded(u BudgetUsage) (string, bool) {
	if b.CostUSDBudget > 0 && u.CostUSD >= b.CostUSDBudget {
		return "cost_usd_budget", true
	}
	if b.TokenBudget > 0 && u.Tokens >= b.TokenBudget {
		return "token_budget", true
	}
	if b.TurnBudget > 0 && u.Turns >= b.TurnBudget {
		return "turn_budget", true
	}
	if b.WallClockBudgetMs > 0 && u.WallClockMs >= b.WallClockBudgetMs {
		return "wall_clock_budget_ms", true
	}
	return "", false
}

// Goal is a durable automation or research objective persisted in neowarpd
// (ADE §7.1, §7.4).
type Goal struct {
	GoalID             string       `json:"goal_id"`
	WorkspaceID        string       `json:"workspace_id"`
	Title              string       `json:"title"`
	Description        string       `json:"description,omitempty"`
	State              GoalState    `json:"state"`
	AcceptanceCriteria []string     `json:"acceptance_criteria,omitempty"`
	Budgets            BudgetLimits `json:"budgets"`
	CreatedAt          time.Time    `json:"created_at"`
	UpdatedAt          time.Time    `json:"updated_at"`
}

// Validate checks Goal invariants.
func (g Goal) Validate() error {
	if strings.TrimSpace(g.GoalID) == "" {
		return fmt.Errorf("%w: goal_id is required", ErrInvalidGoal)
	}
	if strings.TrimSpace(g.WorkspaceID) == "" {
		return fmt.Errorf("%w: workspace_id is required", ErrInvalidGoal)
	}
	if strings.TrimSpace(g.Title) == "" {
		return fmt.Errorf("%w: title is required", ErrInvalidGoal)
	}
	if !g.State.Valid() {
		return fmt.Errorf("%w: invalid state %q", ErrInvalidGoal, g.State)
	}
	return g.Budgets.Validate()
}
