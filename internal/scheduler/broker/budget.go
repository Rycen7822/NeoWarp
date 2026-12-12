package broker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

// Budget enforcer sentinel errors.
var (
	ErrBudgetExceeded      = errors.New("broker: cost budget exceeded; human approval required")
	ErrToolTimeoutExceeded = errors.New("broker: per-tool timeout exceeded")
	ErrInvalidApproval     = errors.New("broker: invalid human budget approval")
)

// BudgetExceededError carries structured details when any hard cost budget tier
// is reached and execution must halt pending human approval.
type BudgetExceededError struct {
	RunID      string           `json:"run_id"`
	Evaluation BudgetEvaluation `json:"evaluation"`
	Usage      BudgetUsage      `json:"usage"`
	Budget     CostBudget       `json:"budget"`
}

// Error implements the error interface.
func (e *BudgetExceededError) Error() string {
	tiers := make([]string, len(e.Evaluation.BreachedTiers))
	for i, t := range e.Evaluation.BreachedTiers {
		tiers[i] = string(t)
	}
	return fmt.Sprintf(
		"%s (run=%s, breached=[%s], action=%s)",
		ErrBudgetExceeded.Error(),
		e.RunID,
		strings.Join(tiers, ","),
		e.Evaluation.Action,
	)
}

// Unwrap allows errors.Is(err, ErrBudgetExceeded).
func (e *BudgetExceededError) Unwrap() error {
	return ErrBudgetExceeded
}

// UsageDelta records one incremental consumption step against a BudgetEnforcer.
// When ExactBilling is false, CostUSD is not added unless explicitly positive,
// while negative/NaN/Inf values are still rejected fail-closed.
type UsageDelta struct {
	CostUSD          float64 `json:"cost_usd,omitempty"`
	ExactBilling     bool    `json:"exact_billing,omitempty"`
	Tokens           int64   `json:"tokens,omitempty"`
	Turns            int     `json:"turns,omitempty"`
	AutoRepairRounds int     `json:"auto_repair_rounds,omitempty"`
}

// BudgetApproval records one human approval event raising a halted budget.
type BudgetApproval struct {
	Approver       string     `json:"approver"`
	ApprovedAt     time.Time  `json:"approved_at"`
	PreviousBudget CostBudget `json:"previous_budget"`
	NewBudget      CostBudget `json:"new_budget"`
}

// BudgetSnapshot is a point-in-time read-only view of a BudgetEnforcer.
type BudgetSnapshot struct {
	RunID              string           `json:"run_id"`
	Budget             CostBudget       `json:"budget"`
	Usage              BudgetUsage      `json:"usage"`
	ExactBillingSeen   bool             `json:"exact_billing_seen"`
	Halted             bool             `json:"halted"`
	NeedsHumanApproval bool             `json:"needs_human_approval"`
	LastEvaluation     BudgetEvaluation `json:"last_evaluation"`
	StartedAt          time.Time        `json:"started_at"`
	Approvals          []BudgetApproval `json:"approvals,omitempty"`
}

// BudgetOption configures a BudgetEnforcer.
type BudgetOption func(*budgetConfig)

type budgetConfig struct {
	clock func() time.Time
}

// WithBudgetClock overrides the clock used for wall-clock budget tracking.
func WithBudgetClock(clock func() time.Time) BudgetOption {
	return func(cfg *budgetConfig) {
		if clock != nil {
			cfg.clock = clock
		}
	}
}

// BudgetEnforcer enforces the 4-tier hard cost budget (cost_usd_budget when
// exact billing exists, token_budget, turn_budget, wall_clock_budget) plus
// per-tool timeout and max auto-repair rounds. Hitting ANY single bound
// immediately halts execution until explicit human approval raises the budget.
type BudgetEnforcer struct {
	runID string
	clock func() time.Time

	mu               sync.Mutex
	startedAt        time.Time
	budget           CostBudget
	usage            BudgetUsage
	exactBillingSeen bool
	halted           bool
	lastEval         BudgetEvaluation
	approvals        []BudgetApproval
}

// NewBudgetEnforcer creates a fail-closed BudgetEnforcer for runID.
func NewBudgetEnforcer(
	runID string,
	budget CostBudget,
	opts ...BudgetOption,
) (*BudgetEnforcer, error) {
	trimmedRun := strings.TrimSpace(runID)
	if trimmedRun == "" {
		return nil, ErrInvalidCostBudget
	}
	if err := budget.Validate(); err != nil {
		return nil, err
	}
	cfg := budgetConfig{
		clock: func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &BudgetEnforcer{
		runID:     trimmedRun,
		clock:     cfg.clock,
		startedAt: cfg.clock().UTC(),
		budget:    budget,
		lastEval: BudgetEvaluation{
			Exceeded: false,
			Action:   BudgetActionContinue,
		},
	}, nil
}

// Check evaluates current accumulated consumption plus live wall-clock elapsed.
// If already halted or any single bound is hit, it halts execution and returns
// BudgetExceededError requiring human approval.
func (e *BudgetEnforcer) Check() (BudgetEvaluation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.halted {
		return cloneEval(e.lastEval), e.exceededErrorLocked()
	}
	return e.evaluateCurrentLocked()
}

// RecordUsage atomically validates and accumulates delta, then evaluates all
// hard budget tiers. It fails closed on NaN, Inf, negative values, or overflow.
func (e *BudgetEnforcer) RecordUsage(delta UsageDelta) (BudgetEvaluation, error) {
	if err := validateUsageDelta(delta); err != nil {
		return BudgetEvaluation{}, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.halted {
		return cloneEval(e.lastEval), e.exceededErrorLocked()
	}

	nextUsage := e.usage
	if delta.ExactBilling || delta.CostUSD > 0 {
		newCost := nextUsage.CostUSD + delta.CostUSD
		if math.IsNaN(newCost) || math.IsInf(newCost, 0) || newCost < nextUsage.CostUSD {
			return BudgetEvaluation{}, ErrInvalidBudgetUsage
		}
		nextUsage.CostUSD = newCost
		if delta.ExactBilling {
			e.exactBillingSeen = true
		}
	}
	if delta.Tokens > math.MaxInt64-nextUsage.TokensUsed {
		return BudgetEvaluation{}, ErrInvalidBudgetUsage
	}
	nextUsage.TokensUsed += delta.Tokens

	if delta.Turns > math.MaxInt-nextUsage.TurnsUsed {
		return BudgetEvaluation{}, ErrInvalidBudgetUsage
	}
	nextUsage.TurnsUsed += delta.Turns

	if delta.AutoRepairRounds > math.MaxInt-nextUsage.AutoRepairRoundsUsed {
		return BudgetEvaluation{}, ErrInvalidBudgetUsage
	}
	nextUsage.AutoRepairRoundsUsed += delta.AutoRepairRounds

	elapsed, err := e.elapsedLocked()
	if err != nil {
		return BudgetEvaluation{}, err
	}
	nextUsage.WallClockElapsed = elapsed

	eval, err := EvaluateBudget(e.budget, nextUsage)
	if err != nil {
		return BudgetEvaluation{}, err
	}
	e.usage = nextUsage
	e.lastEval = eval
	if eval.Exceeded {
		e.halted = true
		return cloneEval(eval), e.exceededErrorLocked()
	}
	return cloneEval(eval), nil
}

// ToolContext returns a child context bounded by BOTH the configured per-tool
// timeout and the remaining wall-clock budget. If the budget is already halted
// or exceeded, it fails immediately with BudgetExceededError.
func (e *BudgetEnforcer) ToolContext(
	parent context.Context,
) (context.Context, context.CancelFunc, error) {
	if parent == nil {
		return nil, nil, ErrInvalidCostBudget
	}
	if err := parent.Err(); err != nil {
		return nil, nil, err
	}

	e.mu.Lock()
	if e.halted {
		err := e.exceededErrorLocked()
		e.mu.Unlock()
		return nil, nil, err
	}
	if _, err := e.evaluateCurrentLocked(); err != nil {
		e.mu.Unlock()
		return nil, nil, err
	}
	remainingWall := e.budget.WallClockBudget - e.usage.WallClockElapsed
	timeout := e.budget.ToolTimeout
	if remainingWall < timeout {
		timeout = remainingWall
	}
	e.mu.Unlock()

	if timeout <= 0 {
		e.mu.Lock()
		defer e.mu.Unlock()
		_, err := e.evaluateCurrentLocked()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, ErrToolTimeoutExceeded
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	return ctx, cancel, nil
}

// CheckToolDuration verifies that a single tool call duration stayed strictly
// under the configured per-tool timeout. Fails closed on negative durations.
func (e *BudgetEnforcer) CheckToolDuration(d time.Duration) error {
	if d < 0 {
		return ErrInvalidBudgetUsage
	}
	e.mu.Lock()
	limit := e.budget.ToolTimeout
	e.mu.Unlock()
	if d >= limit {
		return ErrToolTimeoutExceeded
	}
	return nil
}

// ExecuteTool runs fn under ToolContext and classifies per-tool timeout vs
// wall-clock budget exhaustion.
func (e *BudgetEnforcer) ExecuteTool(
	parent context.Context,
	fn func(toolCtx context.Context) error,
) error {
	if fn == nil {
		return ErrInvalidCostBudget
	}
	toolCtx, cancel, err := e.ToolContext(parent)
	if err != nil {
		return err
	}
	defer cancel()

	runErr := fn(toolCtx)
	if errors.Is(toolCtx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
		if _, budgetErr := e.Check(); budgetErr != nil {
			return budgetErr
		}
		if runErr != nil {
			return fmt.Errorf("%w: %w", ErrToolTimeoutExceeded, runErr)
		}
		return ErrToolTimeoutExceeded
	}
	if runErr != nil {
		return runErr
	}
	if _, budgetErr := e.Check(); budgetErr != nil {
		return budgetErr
	}
	return nil
}

// ApproveAndRaiseBudget records explicit human approval to replace the current
// budget with newBudget and resume execution. Fails closed if approver is
// empty, newBudget is invalid, or current usage would still exceed newBudget.
func (e *BudgetEnforcer) ApproveAndRaiseBudget(
	approver string,
	newBudget CostBudget,
) error {
	trimmedApprover := strings.TrimSpace(approver)
	if trimmedApprover == "" {
		return ErrInvalidApproval
	}
	if err := newBudget.Validate(); err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	elapsed, err := e.elapsedLocked()
	if err != nil {
		return err
	}
	current := e.usage
	current.WallClockElapsed = elapsed

	eval, err := EvaluateBudget(newBudget, current)
	if err != nil {
		return err
	}
	if eval.Exceeded {
		return ErrInvalidApproval
	}

	prev := e.budget
	e.budget = newBudget
	e.usage = current
	e.halted = false
	e.lastEval = eval
	e.approvals = append(e.approvals, BudgetApproval{
		Approver:       trimmedApprover,
		ApprovedAt:     e.clock().UTC(),
		PreviousBudget: prev,
		NewBudget:      newBudget,
	})
	return nil
}

// Snapshot returns an immutable copy of current budget state.
func (e *BudgetEnforcer) Snapshot() BudgetSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()

	usage := e.usage
	if elapsed, err := e.elapsedLocked(); err == nil {
		usage.WallClockElapsed = elapsed
	}
	approvals := make([]BudgetApproval, len(e.approvals))
	copy(approvals, e.approvals)
	return BudgetSnapshot{
		RunID:              e.runID,
		Budget:             e.budget,
		Usage:              usage,
		ExactBillingSeen:   e.exactBillingSeen,
		Halted:             e.halted,
		NeedsHumanApproval: e.halted,
		LastEvaluation:     cloneEval(e.lastEval),
		StartedAt:          e.startedAt,
		Approvals:          approvals,
	}
}

func (e *BudgetEnforcer) evaluateCurrentLocked() (BudgetEvaluation, error) {
	elapsed, err := e.elapsedLocked()
	if err != nil {
		return BudgetEvaluation{}, err
	}
	e.usage.WallClockElapsed = elapsed
	eval, err := EvaluateBudget(e.budget, e.usage)
	if err != nil {
		return BudgetEvaluation{}, err
	}
	e.lastEval = eval
	if eval.Exceeded {
		e.halted = true
		return cloneEval(eval), e.exceededErrorLocked()
	}
	return cloneEval(eval), nil
}

func (e *BudgetEnforcer) elapsedLocked() (time.Duration, error) {
	elapsed := e.clock().UTC().Sub(e.startedAt)
	if elapsed < 0 {
		return 0, ErrInvalidBudgetUsage
	}
	return elapsed, nil
}

func (e *BudgetEnforcer) exceededErrorLocked() *BudgetExceededError {
	return &BudgetExceededError{
		RunID:      e.runID,
		Evaluation: cloneEval(e.lastEval),
		Usage:      e.usage,
		Budget:     e.budget,
	}
}

func validateUsageDelta(delta UsageDelta) error {
	if math.IsNaN(delta.CostUSD) || math.IsInf(delta.CostUSD, 0) || delta.CostUSD < 0 {
		return ErrInvalidBudgetUsage
	}
	if delta.Tokens < 0 || delta.Turns < 0 || delta.AutoRepairRounds < 0 {
		return ErrInvalidBudgetUsage
	}
	return nil
}

func cloneEval(eval BudgetEvaluation) BudgetEvaluation {
	if len(eval.BreachedTiers) > 0 {
		tiers := make([]BudgetTier, len(eval.BreachedTiers))
		copy(tiers, eval.BreachedTiers)
		eval.BreachedTiers = tiers
	}
	return eval
}
