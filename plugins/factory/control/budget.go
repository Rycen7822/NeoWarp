package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Quota hard-stop metric names and default warning threshold percentage.
const (
	QuotaMetricWeightedTokens = "weighted_tokens"
	QuotaMetricTurns          = "turns"
	DefaultQuotaWarnPercent   = 80
)

// BudgetHardStopError describes a 409 Conflict returned after committing hard-stop records.
type BudgetHardStopError struct {
	ScopeType  model.BudgetScopeType
	ScopeID    string
	Metric     string
	Observed   int64
	Limit      int64
	IncidentID string
	ApprovalID string
	Message    string
}

// Error formats the hard-stop breach details.
func (e *BudgetHardStopError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf(
		"budget hard stop on %s/%s metric=%s observed=%d limit=%d incident=%s approval=%s",
		e.ScopeType, e.ScopeID, e.Metric, e.Observed, e.Limit, e.IncidentID, e.ApprovalID,
	)
}

// Unwrap lets callers match BudgetHardStopError via ErrBudgetHardStop or ErrConflict.
func (e *BudgetHardStopError) Unwrap() []error {
	return []error{ErrBudgetHardStop, ErrConflict}
}

// HTTPStatus returns 409 Conflict after hard-stop approval and pause commit.
func (e *BudgetHardStopError) HTTPStatus() int {
	return 409
}

// ModelPrice defines fixed-point int64 pricing (1e-7 USD per 1M tokens) for display telemetry.
type ModelPrice struct {
	Provider                        string `json:"provider"`
	Model                           string `json:"model"`
	InputPerMillionMicroCents       int64  `json:"input_per_million_micro_cents"`
	OutputPerMillionMicroCents      int64  `json:"output_per_million_micro_cents"`
	CachedInputPerMillionMicroCents int64  `json:"cached_input_per_million_micro_cents"`
}

// PricingTable holds an editable local pricing snapshot for display-only USD telemetry.
type PricingTable struct {
	SnapshotVersion string       `json:"snapshot_version"`
	Prices          []ModelPrice `json:"prices"`
}

// LoadPricingTable reads a local JSON pricing snapshot file using zero float64 arithmetic.
func LoadPricingTable(path string) (*PricingTable, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read pricing table: %w", err)
	}
	var tbl PricingTable
	if err := json.Unmarshal(raw, &tbl); err != nil {
		return nil, fmt.Errorf("parse pricing table: %w", err)
	}
	return &tbl, nil
}

// PriceUsage computes integer 1e-7 USD display telemetry without float64; never enforces hard stops.
func (t *PricingTable) PriceUsage(
	provider, modelName string,
	inputTokens, outputTokens, cachedInputTokens int64,
) (int64, model.CostStatus) {
	if t == nil || len(t.Prices) == 0 {
		return 0, model.CostStatusUnpriced
	}
	normProv := strings.ToLower(strings.TrimSpace(provider))
	normModel := strings.ToLower(strings.TrimSpace(modelName))
	if normModel == "" {
		return 0, model.CostStatusUnpriced
	}

	var matched *ModelPrice
	status := model.CostStatusUnpriced
	for i := range t.Prices {
		p := &t.Prices[i]
		pModel := strings.ToLower(strings.TrimSpace(p.Model))
		pProv := strings.ToLower(strings.TrimSpace(p.Provider))
		if pModel == normModel && (pProv == normProv || pProv == "" || normProv == "") {
			matched = p
			status = model.CostStatusExact
			break
		}
		if matched == nil && pModel != "" && strings.HasPrefix(normModel, pModel) {
			matched = p
			status = model.CostStatusEstimated
		}
	}
	if matched == nil {
		return 0, model.CostStatusUnpriced
	}

	total := int64MulDivRoundHalfUp(clampNonNegative(inputTokens), clampNonNegative(matched.InputPerMillionMicroCents), 1_000_000)
	total += int64MulDivRoundHalfUp(clampNonNegative(outputTokens), clampNonNegative(matched.OutputPerMillionMicroCents), 1_000_000)
	total += int64MulDivRoundHalfUp(clampNonNegative(cachedInputTokens), clampNonNegative(matched.CachedInputPerMillionMicroCents), 1_000_000)
	return total, status
}

// BudgetPolicyUpsert configures a factory, project, or agent Token+Turn quota policy.
type BudgetPolicyUpsert struct {
	FactoryID                    string
	ScopeType                    model.BudgetScopeType
	ScopeID                      string
	WindowKind                   model.BudgetWindowKind
	WeightedTokensLimit          int64
	TurnsLimit                   int64
	DefaultReserveWeightedTokens int64
	DefaultReserveTurns          int64
	DisplayUSDBudgetMicroCents   int64
	WarnPercent                  int
	HardStopEnabled              bool
	NotifyEnabled                bool
	IsActive                     bool
	NowMS                        int64
}

// ReserveBudgetRequest requests 3-tier atomic Token+Turn pre-reservation for a stage run.
type ReserveBudgetRequest struct {
	FactoryID             string
	ProjectID             string
	AgentID               string
	RunID                 string
	WeightedTokens        int64
	Turns                 int64
	DisplayCostMicroCents int64
	NowMS                 int64
}

// ReserveBudgetResult reports a held reservation and whether an 80% soft warning fired.
type ReserveBudgetResult struct {
	ReservationID      string
	WeightedTokensHeld int64
	TurnsHeld          int64
	Warning            bool
	SoftIncidentIDs    []string
}

// SettleBudgetRequest settles or releases a held reservation and records display USD telemetry.
type SettleBudgetRequest struct {
	ReservationID     string
	InputTokens       int64
	OutputTokens      int64
	CachedInputTokens int64
	ActualTurns       int64
	Provider          string
	Model             string
	CostMicroCents    int64
	CostStatus        model.CostStatus
	Pricing           *PricingTable
	IdempotencyKey    string
	Release           bool
	NowMS             int64
}

// SettleBudgetResult returns finalized weighted tokens, turns, and display USD telemetry.
type SettleBudgetResult struct {
	ReservationID  string
	WeightedTokens int64
	ActualTurns    int64
	CostMicroCents int64
	CostStatus     model.CostStatus
	Released       bool
}

// ApprovalDecideRequest carries an approval or rejection with verified caller identity.
type ApprovalDecideRequest struct {
	ApprovalID             string
	Decision               string
	RiskLevel              model.RiskLevel
	CallerKind             model.CallerKind
	Actor                  string
	Comment                string
	IncreaseWeightedTokens int64
	IncreaseTurns          int64
	ResumeRunIDs           []string
	NowMS                  int64
}

// ApprovalDecideResult reports persisted approval resolution and any budget resume claims created.
type ApprovalDecideResult struct {
	ApprovalID     string
	Status         model.ApprovalStatus
	ResumeClaimIDs []string
}

// QuotaScopeSummary aggregates live Token+Turn usage, active holds, and display USD telemetry.
type QuotaScopeSummary struct {
	PolicyID                   string
	ScopeType                  model.BudgetScopeType
	ScopeID                    string
	WindowKind                 model.BudgetWindowKind
	WeightedTokensLimit        int64
	WeightedTokensUsed         int64
	WeightedTokensHeld         int64
	TurnsLimit                 int64
	TurnsUsed                  int64
	TurnsHeld                  int64
	DisplayUSDBudgetMicroCents int64
	DisplayUSDUsedMicroCents   int64
	Paused                     bool
}

// UpsertBudgetPolicy creates or updates a Token+Turn budget policy in one BEGIN IMMEDIATE tx.
func UpsertBudgetPolicy(ctx context.Context, st *store.Store, req BudgetPolicyUpsert) (string, error) {
	if st == nil {
		return "", fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	req.ScopeID = strings.TrimSpace(req.ScopeID)
	if req.FactoryID == "" || req.ScopeID == "" || !validBudgetScope(req.ScopeType) {
		return "", fmt.Errorf("%w: valid factory_id, scope_type, and scope_id are required", store.ErrInvalidArgument)
	}
	if req.WindowKind == "" {
		req.WindowKind = model.BudgetWindowCalendarMonthUTC
	}
	if !validBudgetWindow(req.WindowKind) {
		return "", fmt.Errorf("%w: unsupported window_kind %q", store.ErrInvalidArgument, req.WindowKind)
	}
	if req.WeightedTokensLimit < 0 || req.TurnsLimit < 0 || req.DisplayUSDBudgetMicroCents < 0 {
		return "", fmt.Errorf("%w: negative budget limits are invalid", store.ErrInvalidArgument)
	}
	warnPct := req.WarnPercent
	if warnPct <= 0 {
		warnPct = DefaultQuotaWarnPercent
	}
	if warnPct > 99 {
		warnPct = 99
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	var policyID string
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		id := model.NewUUIDv7()
		err := tx.QueryRowContext(
			wctx,
			`INSERT INTO budget_policies (
			     id, factory_id, scope_type, scope_id, window_kind,
			     weighted_tokens_limit, turns_limit,
			     default_reserve_weighted_tokens, default_reserve_turns,
			     display_usd_budget_micro_cents, warn_percent,
			     hard_stop_enabled, notify_enabled, is_active,
			     created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(factory_id, scope_type, scope_id, window_kind) DO UPDATE SET
			     weighted_tokens_limit = excluded.weighted_tokens_limit,
			     turns_limit = excluded.turns_limit,
			     default_reserve_weighted_tokens = excluded.default_reserve_weighted_tokens,
			     default_reserve_turns = excluded.default_reserve_turns,
			     display_usd_budget_micro_cents = excluded.display_usd_budget_micro_cents,
			     warn_percent = excluded.warn_percent,
			     hard_stop_enabled = excluded.hard_stop_enabled,
			     notify_enabled = excluded.notify_enabled,
			     is_active = excluded.is_active,
			     updated_at_ms = excluded.updated_at_ms
			 RETURNING id`,
			id, req.FactoryID, string(req.ScopeType), req.ScopeID, string(req.WindowKind),
			req.WeightedTokensLimit, req.TurnsLimit,
			clampNonNegative(req.DefaultReserveWeightedTokens), clampNonNegative(req.DefaultReserveTurns),
			req.DisplayUSDBudgetMicroCents, warnPct,
			boolToInt(req.HardStopEnabled), boolToInt(req.NotifyEnabled), boolToInt(req.IsActive),
			nowMS, nowMS,
		).Scan(&policyID)
		if err != nil {
			return fmt.Errorf("upsert budget policy: %w", err)
		}
		return nil
	})
	return policyID, err
}

// ReserveBudget atomically pre-reserves Token+Turn quotas across factory/project/agent with Commit-Before-409.
func ReserveBudget(ctx context.Context, st *store.Store, req ReserveBudgetRequest) (ReserveBudgetResult, error) {
	if st == nil {
		return ReserveBudgetResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.FactoryID = strings.TrimSpace(req.FactoryID)
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.AgentID = strings.TrimSpace(req.AgentID)
	req.RunID = strings.TrimSpace(req.RunID)
	if req.FactoryID == "" || req.RunID == "" {
		return ReserveBudgetResult{}, fmt.Errorf("%w: factory_id and run_id are required", store.ErrInvalidArgument)
	}
	if req.WeightedTokens < 0 || req.Turns < 0 || req.DisplayCostMicroCents < 0 {
		return ReserveBudgetResult{}, fmt.Errorf("%w: negative reservation amount", store.ErrInvalidArgument)
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	var out ReserveBudgetResult
	var commitErr error

	txErr := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		runInfo, err := loadRunAdmissionScopes(wctx, tx, req.FactoryID, req.RunID, req.AgentID, req.ProjectID)
		if err != nil {
			return err
		}
		if runInfo.factoryPaused {
			return &BudgetHardStopError{
				ScopeType: model.BudgetScopeFactory,
				ScopeID:   req.FactoryID,
				Message:   "factory is paused and cannot reserve budget",
			}
		}
		if runInfo.projectPaused {
			return &BudgetHardStopError{
				ScopeType: model.BudgetScopeProject,
				ScopeID:   runInfo.projectID,
				Message:   "project is paused and cannot reserve budget",
			}
		}
		if runInfo.agentBlocked {
			return &BudgetHardStopError{
				ScopeType: model.BudgetScopeAgent,
				ScopeID:   runInfo.agentID,
				Message:   "agent is paused or not ready to reserve budget",
			}
		}
		if runInfo.runStatus != model.StageRunQueued && runInfo.runStatus != model.StageRunRunning {
			return fmt.Errorf("%w: run %s status %s cannot reserve budget", ErrConflict, req.RunID, runInfo.runStatus)
		}
		if runInfo.costAccounted {
			return fmt.Errorf("%w: run %s already accounted", ErrConflict, req.RunID)
		}

		var existingID string
		err = tx.QueryRowContext(
			wctx,
			`SELECT id FROM budget_reservations WHERE factory_id = ? AND run_id = ?`,
			req.FactoryID, req.RunID,
		).Scan(&existingID)
		if err == nil {
			return fmt.Errorf("%w: reservation %s already exists for run %s", ErrConflict, existingID, req.RunID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check existing reservation: %w", err)
		}

		policies, err := loadMatchingBudgetPolicies(wctx, tx, req.FactoryID, runInfo.projectID, runInfo.agentID)
		if err != nil {
			return err
		}

		reserveTokens := req.WeightedTokens
		reserveTurns := req.Turns
		for _, p := range policies {
			if reserveTokens == 0 && p.defaultReserveTokens > reserveTokens {
				reserveTokens = p.defaultReserveTokens
			}
			if reserveTurns == 0 && p.defaultReserveTurns > reserveTurns {
				reserveTurns = p.defaultReserveTurns
			}
		}

		exposures := make([]policyExposure, len(policies))
		for i, p := range policies {
			winStart, winEnd := resolveBudgetWindow(p.windowKind, nowMS)
			exp, err := computePolicyExposure(wctx, tx, p, winStart, winEnd)
			if err != nil {
				return err
			}
			exposures[i] = exp
		}

		for i, p := range policies {
			if !p.hardStopEnabled {
				continue
			}
			exp := exposures[i]
			breachMetric, observed, limit := checkHardStopBreach(p, exp, reserveTokens, reserveTurns)
			if breachMetric == "" {
				continue
			}
			incidentID, approvalID, err := recordHardStopAndPause(
				wctx, tx, p, exp, breachMetric, observed, limit, req.RunID, nowMS,
			)
			if err != nil {
				return err
			}
			commitErr = &BudgetHardStopError{
				ScopeType:  p.scopeType,
				ScopeID:    p.scopeID,
				Metric:     breachMetric,
				Observed:   observed,
				Limit:      limit,
				IncidentID: incidentID,
				ApprovalID: approvalID,
			}
			tx.SignalOnCommit("budget.hard_stop", req.FactoryID, commitErr)
			return nil
		}

		for i, p := range policies {
			if !p.notifyEnabled {
				continue
			}
			exp := exposures[i]
			if p.weightedTokensLimit > 0 {
				projected := exp.committedTokens + reserveTokens
				if meetsWarnThreshold(projected, p.weightedTokensLimit, p.warnPercent) {
					incID, created, err := ensureSoftIncident(
						wctx, tx, p, exp, QuotaMetricWeightedTokens, projected, p.weightedTokensLimit, nowMS,
					)
					if err != nil {
						return err
					}
					out.Warning = true
					if created && incID != "" {
						out.SoftIncidentIDs = append(out.SoftIncidentIDs, incID)
					}
				}
			}
			if p.turnsLimit > 0 {
				projected := exp.committedTurns + reserveTurns
				if meetsWarnThreshold(projected, p.turnsLimit, p.warnPercent) {
					incID, created, err := ensureSoftIncident(
						wctx, tx, p, exp, QuotaMetricTurns, projected, p.turnsLimit, nowMS,
					)
					if err != nil {
						return err
					}
					out.Warning = true
					if created && incID != "" {
						out.SoftIncidentIDs = append(out.SoftIncidentIDs, incID)
					}
				}
			}
		}

		resID := model.NewUUIDv7()
		_, err = tx.ExecContext(
			wctx,
			`INSERT INTO budget_reservations (
			     id, factory_id, run_id, agent_id, project_id,
			     weighted_tokens_held, turns_held, display_cost_micro_cents,
			     state, provider_started_at_ms, created_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'held', ?, ?)`,
			resID, req.FactoryID, req.RunID, runInfo.agentID, nullStr(runInfo.projectID),
			reserveTokens, reserveTurns, req.DisplayCostMicroCents, nowMS, nowMS,
		)
		if err != nil {
			return fmt.Errorf("insert budget reservation: %w", err)
		}
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs SET cost_accounting_pending = 1, updated_at_ms = ? WHERE id = ? AND factory_id = ?`,
			nowMS, req.RunID, req.FactoryID,
		); err != nil {
			return fmt.Errorf("mark run cost accounting pending: %w", err)
		}

		out.ReservationID = resID
		out.WeightedTokensHeld = reserveTokens
		out.TurnsHeld = reserveTurns
		tx.SignalOnCommit("budget.reserved", req.FactoryID, out)
		return nil
	})
	if txErr != nil {
		return ReserveBudgetResult{}, txErr
	}
	if commitErr != nil {
		return ReserveBudgetResult{}, commitErr
	}
	return out, nil
}

// SettleBudget settles actual Token+Turn usage or releases a held reservation in one BEGIN IMMEDIATE tx.
func SettleBudget(ctx context.Context, st *store.Store, req SettleBudgetRequest) (SettleBudgetResult, error) {
	if st == nil {
		return SettleBudgetResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.ReservationID = strings.TrimSpace(req.ReservationID)
	if req.ReservationID == "" {
		return SettleBudgetResult{}, fmt.Errorf("%w: reservation_id is required", store.ErrInvalidArgument)
	}
	if req.InputTokens < 0 || req.OutputTokens < 0 || req.CachedInputTokens < 0 || req.ActualTurns < 0 || req.CostMicroCents < 0 {
		return SettleBudgetResult{}, fmt.Errorf("%w: negative settlement usage", store.ErrInvalidArgument)
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	var out SettleBudgetResult
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var (
			factoryID string
			runID     string
			agentID   string
			projectID sql.NullString
			state     string
			issueID   sql.NullString
		)
		err := tx.QueryRowContext(
			wctx,
			`SELECT br.factory_id, br.run_id, br.agent_id, br.project_id, br.state, r.issue_id
			 FROM budget_reservations br
			 LEFT JOIN stage_runs r ON r.id = br.run_id AND r.factory_id = br.factory_id
			 WHERE br.id = ?`,
			req.ReservationID,
		).Scan(&factoryID, &runID, &agentID, &projectID, &state, &issueID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load reservation for settlement: %w", err)
		}
		if state != "held" {
			return fmt.Errorf("%w: reservation %s is already %s", ErrConflict, req.ReservationID, state)
		}

		if req.Release {
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE budget_reservations
				 SET state = 'released', settled_weighted_tokens = 0, settled_turns = 0, settled_at_ms = ?
				 WHERE id = ? AND state = 'held'`,
				nowMS, req.ReservationID,
			); err != nil {
				return fmt.Errorf("release budget reservation: %w", err)
			}
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE stage_runs
				 SET cost_accounting_pending = 0, cost_accounted_at_ms = ?, updated_at_ms = ?
				 WHERE id = ? AND factory_id = ?`,
				nowMS, nowMS, runID, factoryID,
			); err != nil {
				return fmt.Errorf("clear cost pending on release: %w", err)
			}
			out = SettleBudgetResult{
				ReservationID: req.ReservationID,
				CostStatus:    model.CostStatusUnpriced,
				Released:      true,
			}
			tx.SignalOnCommit("budget.released", factoryID, out)
			return nil
		}

		weighted := model.WeightedTokens(req.InputTokens, req.OutputTokens, req.CachedInputTokens)
		costMicro := req.CostMicroCents
		costStatus := req.CostStatus
		if costStatus == "" {
			if costMicro > 0 {
				costStatus = model.CostStatusExact
			} else if req.Pricing != nil {
				costMicro, costStatus = req.Pricing.PriceUsage(
					req.Provider, req.Model, req.InputTokens, req.OutputTokens, req.CachedInputTokens,
				)
			} else {
				costStatus = model.CostStatusUnpriced
			}
		}
		if !validCostStatus(costStatus) {
			return fmt.Errorf("%w: invalid cost_status %q", store.ErrInvalidArgument, costStatus)
		}

		provider := strings.TrimSpace(req.Provider)
		if provider == "" {
			provider = "unknown"
		}
		modelName := strings.TrimSpace(req.Model)
		if modelName == "" {
			modelName = "unknown"
		}
		idemKey := strings.TrimSpace(req.IdempotencyKey)
		if idemKey == "" {
			idemKey = "settle:" + req.ReservationID
		}

		eventID := model.NewUUIDv7()
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO cost_events (
			     id, factory_id, agent_id, project_id, issue_id, stage_run_id,
			     idempotency_key, provider, model, cost_status,
			     input_tokens, cached_input_tokens, output_tokens,
			     weighted_tokens, turns_delta, cost_micro_cents,
			     occurred_at_ms, created_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			eventID, factoryID, agentID, projectID, issueID, runID,
			idemKey, provider, modelName, string(costStatus),
			req.InputTokens, req.CachedInputTokens, req.OutputTokens,
			weighted, req.ActualTurns, costMicro, nowMS, nowMS,
		); err != nil {
			return fmt.Errorf("insert cost_event: %w", err)
		}

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE budget_reservations
			 SET state = 'settled',
			     settled_weighted_tokens = ?,
			     settled_turns = ?,
			     display_cost_micro_cents = ?,
			     settled_at_ms = ?
			 WHERE id = ? AND state = 'held'`,
			weighted, req.ActualTurns, costMicro, nowMS, req.ReservationID,
		); err != nil {
			return fmt.Errorf("settle budget reservation: %w", err)
		}

		monthKey := time.UnixMilli(nowMS).UTC().Format("2006-01")
		if _, err := tx.ExecContext(
			wctx,
			`UPDATE factories
			 SET spend_month_utc = ?,
			     display_spent_monthly_micro_cents = CASE
			         WHEN spend_month_utc = ? THEN display_spent_monthly_micro_cents + ?
			         ELSE ?
			     END,
			     updated_at_ms = ?
			 WHERE id = ?`,
			monthKey, monthKey, costMicro, costMicro, nowMS, factoryID,
		); err != nil {
			return fmt.Errorf("update factory display spend: %w", err)
		}

		if _, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET cost_accounting_pending = 0, cost_accounted_at_ms = ?, updated_at_ms = ?
			 WHERE id = ? AND factory_id = ?`,
			nowMS, nowMS, runID, factoryID,
		); err != nil {
			return fmt.Errorf("mark run cost accounted: %w", err)
		}

		out = SettleBudgetResult{
			ReservationID:  req.ReservationID,
			WeightedTokens: weighted,
			ActualTurns:    req.ActualTurns,
			CostMicroCents: costMicro,
			CostStatus:     costStatus,
		}
		tx.SignalOnCommit("budget.settled", factoryID, out)
		return nil
	})
	if err != nil {
		return SettleBudgetResult{}, err
	}
	return out, nil
}

// DecideApproval resolves an approval, strictly rejecting bot L3 decisions and writing budget_resume_claims.
func DecideApproval(ctx context.Context, st *store.Store, req ApprovalDecideRequest) (ApprovalDecideResult, error) {
	if st == nil {
		return ApprovalDecideResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.ApprovalID = strings.TrimSpace(req.ApprovalID)
	req.Actor = strings.TrimSpace(req.Actor)
	if req.ApprovalID == "" || req.Actor == "" {
		return ApprovalDecideResult{}, fmt.Errorf("%w: approval_id and actor are required", store.ErrInvalidArgument)
	}
	decision, ok := parseApprovalDecision(req.Decision)
	if !ok {
		return ApprovalDecideResult{}, fmt.Errorf("%w: invalid approval decision %q", store.ErrInvalidArgument, req.Decision)
	}
	channel, ok := callerDecisionChannel(req.CallerKind)
	if !ok {
		return ApprovalDecideResult{}, &ForbiddenError{
			Code:       "invalid_caller_kind",
			CallerKind: req.CallerKind,
			RiskLevel:  req.RiskLevel,
			Message:    fmt.Sprintf("unknown caller_kind %q", req.CallerKind),
		}
	}
	if req.CallerKind == model.CallerBot && req.RiskLevel == model.RiskL3 {
		return ApprovalDecideResult{}, &ForbiddenError{
			Code:       "bot_l3_forbidden",
			CallerKind: req.CallerKind,
			RiskLevel:  model.RiskL3,
		}
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	var out ApprovalDecideResult
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var (
			factoryID    string
			stageRunID   sql.NullString
			approvalType string
			riskRaw      string
			statusRaw    string
		)
		err := tx.QueryRowContext(
			wctx,
			`SELECT factory_id, stage_run_id, type, risk_level, status
			 FROM approvals WHERE id = ?`,
			req.ApprovalID,
		).Scan(&factoryID, &stageRunID, &approvalType, &riskRaw, &statusRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load approval: %w", err)
		}

		storedRisk := model.RiskLevel(riskRaw)
		if req.CallerKind == model.CallerBot &&
			(storedRisk == model.RiskL3 || model.ApprovalType(approvalType) == model.ApprovalBudgetOverride) {
			return &ForbiddenError{
				Code:       "bot_l3_forbidden",
				CallerKind: req.CallerKind,
				RiskLevel:  model.RiskL3,
			}
		}
		if statusRaw != string(model.ApprovalPending) {
			return fmt.Errorf("%w: approval %s already %s", ErrConflict, req.ApprovalID, statusRaw)
		}

		res, err := tx.ExecContext(
			wctx,
			`UPDATE approvals
			 SET status = ?, decision_channel = ?, decision_note = ?,
			     decided_by_user_id = ?, decided_at_ms = ?, updated_at_ms = ?
			 WHERE id = ? AND status = 'pending'`,
			string(decision), string(channel), nullStr(req.Comment),
			req.Actor, nowMS, nowMS, req.ApprovalID,
		)
		if err != nil {
			return fmt.Errorf("update approval decision: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: approval %s already decided", ErrConflict, req.ApprovalID)
		}

		out.ApprovalID = req.ApprovalID
		out.Status = decision

		if model.ApprovalType(approvalType) == model.ApprovalBudgetOverride && decision == model.ApprovalApproved {
			claims, err := applyBudgetOverrideApproval(wctx, tx, factoryID, req, stageRunID.String, nowMS)
			if err != nil {
				return err
			}
			out.ResumeClaimIDs = claims
		}

		tx.SignalOnCommit("approval.decided", factoryID, out)
		return nil
	})
	if err != nil {
		return ApprovalDecideResult{}, err
	}
	return out, nil
}

// ApprovalSummary describes one approval row for inbox listing.
type ApprovalSummary struct {
	ID              string
	FactoryID       string
	BlueprintRunID  string
	StageRunID      string
	GateName        string
	Type            model.ApprovalType
	RiskLevel       model.RiskLevel
	Status          model.ApprovalStatus
	DecisionChannel model.DecisionChannel
	DecidedByUserID string
	PayloadJSON     string
	CreatedAtMS     int64
	UpdatedAtMS     int64
}

// ListApprovals queries factory approvals via the read-only pool with optional filters.
func ListApprovals(
	ctx context.Context,
	st *store.Store,
	factoryID string,
	status model.ApprovalStatus,
	riskLevel model.RiskLevel,
) ([]ApprovalSummary, error) {
	if st == nil {
		return nil, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	var out []ApprovalSummary
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		query := `SELECT id, factory_id, blueprint_run_id, stage_run_id, gate_name,
		                 type, risk_level, status, decision_channel, decided_by_user_id,
		                 json(payload_jsonb), created_at_ms, updated_at_ms
		          FROM approvals WHERE 1=1`
		var args []any
		if fid := strings.TrimSpace(factoryID); fid != "" {
			query += ` AND factory_id = ?`
			args = append(args, fid)
		}
		if status != "" {
			query += ` AND status = ?`
			args = append(args, string(status))
		}
		if riskLevel != "" {
			query += ` AND risk_level = ?`
			args = append(args, string(riskLevel))
		}
		query += ` ORDER BY created_at_ms DESC, id DESC`

		rows, err := tx.QueryContext(rctx, query, args...)
		if err != nil {
			return fmt.Errorf("list approvals: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var (
				rec       ApprovalSummary
				bpID      sql.NullString
				stageID   sql.NullString
				gateName  sql.NullString
				typeRaw   string
				riskRaw   string
				statusRaw string
				chanRaw   sql.NullString
				decidedBy sql.NullString
			)
			if err := rows.Scan(
				&rec.ID, &rec.FactoryID, &bpID, &stageID, &gateName,
				&typeRaw, &riskRaw, &statusRaw, &chanRaw, &decidedBy,
				&rec.PayloadJSON, &rec.CreatedAtMS, &rec.UpdatedAtMS,
			); err != nil {
				return fmt.Errorf("scan approval: %w", err)
			}
			rec.BlueprintRunID = bpID.String
			rec.StageRunID = stageID.String
			rec.GateName = gateName.String
			rec.Type = model.ApprovalType(typeRaw)
			rec.RiskLevel = model.RiskLevel(riskRaw)
			rec.Status = model.ApprovalStatus(statusRaw)
			rec.DecisionChannel = model.DecisionChannel(chanRaw.String)
			rec.DecidedByUserID = decidedBy.String
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

// ClaimBudgetResume atomically claims a pending budget_resume_claims row without touching result_jsonb.
func ClaimBudgetResume(ctx context.Context, st *store.Store, factoryID, runID string, nowMS int64) (bool, error) {
	if st == nil {
		return false, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}
	var claimed bool
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		res, err := tx.ExecContext(
			wctx,
			`UPDATE budget_resume_claims
			 SET state = 'claimed', claimed_at_ms = ?
			 WHERE factory_id = ? AND run_id = ? AND state = 'pending'`,
			nowMS, strings.TrimSpace(factoryID), strings.TrimSpace(runID),
		)
		if err != nil {
			return fmt.Errorf("claim budget resume: %w", err)
		}
		n, _ := res.RowsAffected()
		claimed = n > 0
		return nil
	})
	return claimed, err
}

// SettleBudgetResume marks a claimed budget_resume_claims row settled without touching result_jsonb.
func SettleBudgetResume(ctx context.Context, st *store.Store, factoryID, runID string, nowMS int64) (bool, error) {
	if st == nil {
		return false, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}
	var settled bool
	err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		res, err := tx.ExecContext(
			wctx,
			`UPDATE budget_resume_claims
			 SET state = 'settled', settled_at_ms = ?
			 WHERE factory_id = ? AND run_id = ? AND state IN ('pending', 'claimed')`,
			nowMS, strings.TrimSpace(factoryID), strings.TrimSpace(runID),
		)
		if err != nil {
			return fmt.Errorf("settle budget resume: %w", err)
		}
		n, _ := res.RowsAffected()
		settled = n > 0
		return nil
	})
	return settled, err
}

// SummarizeQuotas reads active Token+Turn limits, usage, holds, and display USD telemetry via ReadTx.
func SummarizeQuotas(
	ctx context.Context,
	st *store.Store,
	factoryID string,
	scopeType model.BudgetScopeType,
	scopeID string,
	nowMS int64,
) ([]QuotaScopeSummary, error) {
	if st == nil {
		return nil, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	factoryID = strings.TrimSpace(factoryID)
	if factoryID == "" {
		return nil, fmt.Errorf("%w: factory_id is required", store.ErrInvalidArgument)
	}
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	var out []QuotaScopeSummary
	err := st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		query := `SELECT id, scope_type, scope_id, window_kind,
		                 weighted_tokens_limit, turns_limit, default_reserve_weighted_tokens,
		                 default_reserve_turns, display_usd_budget_micro_cents,
		                 warn_percent, hard_stop_enabled, notify_enabled
		          FROM budget_policies
		          WHERE factory_id = ? AND is_active = 1`
		args := []any{factoryID}
		if scopeType != "" {
			query += ` AND scope_type = ?`
			args = append(args, string(scopeType))
		}
		if strings.TrimSpace(scopeID) != "" {
			query += ` AND scope_id = ?`
			args = append(args, strings.TrimSpace(scopeID))
		}
		query += ` ORDER BY CASE scope_type WHEN 'factory' THEN 1 WHEN 'project' THEN 2 ELSE 3 END, scope_id`

		rows, err := tx.QueryContext(rctx, query, args...)
		if err != nil {
			return fmt.Errorf("query budget policies: %w", err)
		}
		var policies []budgetPolicyRow
		for rows.Next() {
			p, err := scanBudgetPolicyRow(rows)
			if err != nil {
				rows.Close()
				return err
			}
			p.factoryID = factoryID
			policies = append(policies, p)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, p := range policies {
			winStart, winEnd := resolveBudgetWindow(p.windowKind, nowMS)
			exp, err := computePolicyExposure(rctx, tx, p, winStart, winEnd)
			if err != nil {
				return err
			}
			paused, err := isScopePaused(rctx, tx, factoryID, p.scopeType, p.scopeID)
			if err != nil {
				return err
			}
			out = append(out, QuotaScopeSummary{
				PolicyID:                   p.id,
				ScopeType:                  p.scopeType,
				ScopeID:                    p.scopeID,
				WindowKind:                 p.windowKind,
				WeightedTokensLimit:        p.weightedTokensLimit,
				WeightedTokensUsed:         exp.ledgerTokens,
				WeightedTokensHeld:         exp.heldTokens,
				TurnsLimit:                 p.turnsLimit,
				TurnsUsed:                  exp.ledgerTurns,
				TurnsHeld:                  exp.heldTurns,
				DisplayUSDBudgetMicroCents: p.displayUSDBudgetMicroCents,
				DisplayUSDUsedMicroCents:   exp.displayUSDUsed,
				Paused:                     paused,
			})
		}
		return nil
	})
	return out, err
}

type runAdmissionScopes struct {
	agentID       string
	projectID     string
	runStatus     model.StageRunStatus
	costAccounted bool
	factoryPaused bool
	projectPaused bool
	agentBlocked  bool
}

func loadRunAdmissionScopes(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID, runID, agentHint, projectHint string,
) (runAdmissionScopes, error) {
	var (
		runAgentID    string
		runProjectID  sql.NullString
		runStatusRaw  string
		costAccounted sql.NullInt64
		factoryStatus string
		factoryPaused sql.NullInt64
		agentStatus   string
		agentLife     string
		agentHolds    int
	)
	err := tx.QueryRowContext(
		ctx,
		`SELECT r.agent_id, r.project_id, r.status, r.cost_accounted_at_ms,
		        f.status, f.paused_at_ms,
		        a.status, a.lifecycle_state, a.lifecycle_holds_count
		 FROM stage_runs r
		 INNER JOIN factories f ON f.id = r.factory_id
		 INNER JOIN agents a ON a.id = r.agent_id AND a.factory_id = r.factory_id
		 WHERE r.id = ? AND r.factory_id = ?`,
		runID, factoryID,
	).Scan(
		&runAgentID, &runProjectID, &runStatusRaw, &costAccounted,
		&factoryStatus, &factoryPaused,
		&agentStatus, &agentLife, &agentHolds,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return runAdmissionScopes{}, ErrNotFound
	}
	if err != nil {
		return runAdmissionScopes{}, fmt.Errorf("load run budget scopes: %w", err)
	}
	if agentHint != "" && agentHint != runAgentID {
		return runAdmissionScopes{}, fmt.Errorf("%w: run agent mismatch", ErrConflict)
	}

	projectID := projectHint
	if projectID == "" {
		projectID = runProjectID.String
	}
	projectPaused := false
	if projectID != "" {
		var pStatus string
		var pPaused sql.NullInt64
		err := tx.QueryRowContext(
			ctx,
			`SELECT status, paused_at_ms FROM projects WHERE id = ? AND factory_id = ?`,
			projectID, factoryID,
		).Scan(&pStatus, &pPaused)
		if errors.Is(err, sql.ErrNoRows) {
			return runAdmissionScopes{}, ErrNotFound
		}
		if err != nil {
			return runAdmissionScopes{}, fmt.Errorf("load project scope: %w", err)
		}
		projectPaused = pStatus == string(model.ProjectPaused) || pPaused.Valid
	}

	agentBlocked := agentLife != string(model.LifecycleReady) ||
		agentHolds > 0 ||
		agentStatus == string(model.AgentPaused) ||
		agentStatus == string(model.AgentTerminated) ||
		agentStatus == string(model.AgentPendingApproval)

	return runAdmissionScopes{
		agentID:       runAgentID,
		projectID:     projectID,
		runStatus:     model.StageRunStatus(runStatusRaw),
		costAccounted: costAccounted.Valid,
		factoryPaused: factoryStatus == string(model.FactoryPaused) || factoryPaused.Valid,
		projectPaused: projectPaused,
		agentBlocked:  agentBlocked,
	}, nil
}

type budgetPolicyRow struct {
	id                         string
	factoryID                  string
	scopeType                  model.BudgetScopeType
	scopeID                    string
	windowKind                 model.BudgetWindowKind
	weightedTokensLimit        int64
	turnsLimit                 int64
	defaultReserveTokens       int64
	defaultReserveTurns        int64
	displayUSDBudgetMicroCents int64
	warnPercent                int
	hardStopEnabled            bool
	notifyEnabled              bool
}

type policyExposure struct {
	windowStartMS   int64
	windowEndMS     int64
	ledgerTokens    int64
	ledgerTurns     int64
	heldTokens      int64
	heldTurns       int64
	committedTokens int64
	committedTurns  int64
	displayUSDUsed  int64
}

func loadMatchingBudgetPolicies(
	ctx context.Context,
	q store.Querier,
	factoryID, projectID, agentID string,
) ([]budgetPolicyRow, error) {
	rows, err := q.QueryContext(
		ctx,
		`SELECT id, scope_type, scope_id, window_kind,
		        weighted_tokens_limit, turns_limit,
		        default_reserve_weighted_tokens, default_reserve_turns,
		        display_usd_budget_micro_cents, warn_percent,
		        hard_stop_enabled, notify_enabled
		 FROM budget_policies
		 WHERE factory_id = ? AND is_active = 1
		   AND (
		       (scope_type = 'factory' AND scope_id = ?)
		       OR (scope_type = 'agent' AND scope_id = ?)
		       OR (? <> '' AND scope_type = 'project' AND scope_id = ?)
		   )
		 ORDER BY CASE scope_type WHEN 'factory' THEN 1 WHEN 'project' THEN 2 ELSE 3 END, id`,
		factoryID, factoryID, agentID, projectID, projectID,
	)
	if err != nil {
		return nil, fmt.Errorf("query matching budget policies: %w", err)
	}
	defer rows.Close()

	var out []budgetPolicyRow
	for rows.Next() {
		p, err := scanBudgetPolicyRow(rows)
		if err != nil {
			return nil, err
		}
		p.factoryID = factoryID
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate matching budget policies: %w", err)
	}
	return out, nil
}

func scanBudgetPolicyRow(rows *sql.Rows) (budgetPolicyRow, error) {
	var (
		p          budgetPolicyRow
		scopeRaw   string
		windowRaw  string
		hardStop   int
		notifyFlag int
	)
	if err := rows.Scan(
		&p.id, &scopeRaw, &p.scopeID, &windowRaw,
		&p.weightedTokensLimit, &p.turnsLimit,
		&p.defaultReserveTokens, &p.defaultReserveTurns,
		&p.displayUSDBudgetMicroCents, &p.warnPercent,
		&hardStop, &notifyFlag,
	); err != nil {
		return budgetPolicyRow{}, fmt.Errorf("scan budget policy: %w", err)
	}
	p.scopeType = model.BudgetScopeType(scopeRaw)
	p.windowKind = model.BudgetWindowKind(windowRaw)
	p.hardStopEnabled = hardStop != 0
	p.notifyEnabled = notifyFlag != 0
	return p, nil
}

func computePolicyExposure(
	ctx context.Context,
	q store.Querier,
	p budgetPolicyRow,
	winStartMS, winEndMS int64,
) (policyExposure, error) {
	var exp policyExposure
	exp.windowStartMS = winStartMS
	exp.windowEndMS = winEndMS

	var ledgerQ, heldQ string
	var ledgerArgs, heldArgs []any
	switch p.scopeType {
	case model.BudgetScopeFactory:
		ledgerQ = `SELECT COALESCE(SUM(weighted_tokens), 0), COALESCE(SUM(turns_delta), 0), COALESCE(SUM(cost_micro_cents), 0)
		           FROM cost_events WHERE factory_id = ? AND occurred_at_ms >= ?`
		ledgerArgs = []any{p.factoryID, winStartMS}
		heldQ = `SELECT COALESCE(SUM(weighted_tokens_held), 0), COALESCE(SUM(turns_held), 0)
		         FROM budget_reservations WHERE factory_id = ? AND state = 'held'`
		heldArgs = []any{p.factoryID}
	case model.BudgetScopeProject:
		ledgerQ = `SELECT COALESCE(SUM(weighted_tokens), 0), COALESCE(SUM(turns_delta), 0), COALESCE(SUM(cost_micro_cents), 0)
		           FROM cost_events WHERE factory_id = ? AND project_id = ? AND occurred_at_ms >= ?`
		ledgerArgs = []any{p.factoryID, p.scopeID, winStartMS}
		heldQ = `SELECT COALESCE(SUM(weighted_tokens_held), 0), COALESCE(SUM(turns_held), 0)
		         FROM budget_reservations WHERE factory_id = ? AND project_id = ? AND state = 'held'`
		heldArgs = []any{p.factoryID, p.scopeID}
	case model.BudgetScopeAgent:
		ledgerQ = `SELECT COALESCE(SUM(weighted_tokens), 0), COALESCE(SUM(turns_delta), 0), COALESCE(SUM(cost_micro_cents), 0)
		           FROM cost_events WHERE factory_id = ? AND agent_id = ? AND occurred_at_ms >= ?`
		ledgerArgs = []any{p.factoryID, p.scopeID, winStartMS}
		heldQ = `SELECT COALESCE(SUM(weighted_tokens_held), 0), COALESCE(SUM(turns_held), 0)
		         FROM budget_reservations WHERE factory_id = ? AND agent_id = ? AND state = 'held'`
		heldArgs = []any{p.factoryID, p.scopeID}
	}

	if err := q.QueryRowContext(ctx, ledgerQ, ledgerArgs...).Scan(
		&exp.ledgerTokens, &exp.ledgerTurns, &exp.displayUSDUsed,
	); err != nil {
		return policyExposure{}, fmt.Errorf("aggregate cost_events exposure: %w", err)
	}
	if err := q.QueryRowContext(ctx, heldQ, heldArgs...).Scan(
		&exp.heldTokens, &exp.heldTurns,
	); err != nil {
		return policyExposure{}, fmt.Errorf("aggregate budget_reservations exposure: %w", err)
	}
	exp.committedTokens = exp.ledgerTokens + exp.heldTokens
	exp.committedTurns = exp.ledgerTurns + exp.heldTurns
	return exp, nil
}

func checkHardStopBreach(p budgetPolicyRow, exp policyExposure, reserveTokens, reserveTurns int64) (string, int64, int64) {
	if p.weightedTokensLimit > 0 {
		projected := exp.committedTokens + reserveTokens
		if exp.committedTokens >= p.weightedTokensLimit || projected > p.weightedTokensLimit {
			return QuotaMetricWeightedTokens, projected, p.weightedTokensLimit
		}
	}
	if p.turnsLimit > 0 {
		projected := exp.committedTurns + reserveTurns
		if exp.committedTurns >= p.turnsLimit || projected > p.turnsLimit {
			return QuotaMetricTurns, projected, p.turnsLimit
		}
	}
	return "", 0, 0
}

func recordHardStopAndPause(
	ctx context.Context,
	tx *store.WriteTx,
	p budgetPolicyRow,
	exp policyExposure,
	metric string,
	observed, limit int64,
	runID string,
	nowMS int64,
) (string, string, error) {
	var existingIncID string
	var existingApprovalID sql.NullString
	var err error
	if p.windowKind == model.BudgetWindowRolling24H {
		err = tx.QueryRowContext(
			ctx,
			`SELECT id, approval_id FROM budget_incidents
			 WHERE policy_id = ? AND metric = ? AND threshold_type = 'hard' AND status = 'open'
			 ORDER BY created_at_ms DESC LIMIT 1`,
			p.id, metric,
		).Scan(&existingIncID, &existingApprovalID)
	} else {
		err = tx.QueryRowContext(
			ctx,
			`SELECT id, approval_id FROM budget_incidents
			 WHERE policy_id = ? AND metric = ? AND window_start_ms = ? AND threshold_type = 'hard' AND status = 'open'`,
			p.id, metric, exp.windowStartMS,
		).Scan(&existingIncID, &existingApprovalID)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("lookup open hard budget incident: %w", err)
	}

	incidentID := existingIncID
	approvalID := existingApprovalID.String
	if errors.Is(err, sql.ErrNoRows) {
		approvalID = model.NewUUIDv7()
		incidentID = model.NewUUIDv7()
		payloadBytes, _ := json.Marshal(map[string]any{
			"policy_id":       p.id,
			"scope_type":      p.scopeType,
			"scope_id":        p.scopeID,
			"metric":          metric,
			"amount_observed": observed,
			"amount_limit":    limit,
			"window_start_ms": exp.windowStartMS,
			"window_end_ms":   exp.windowEndMS,
		})
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO approvals (
			     id, factory_id, stage_run_id, type, risk_level, status,
			     payload_jsonb, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, 'budget_override_required', 'L3', 'pending', jsonb(?), ?, ?)`,
			approvalID, p.factoryID, nullStr(runID), string(payloadBytes), nowMS, nowMS,
		); err != nil {
			return "", "", fmt.Errorf("insert budget override approval: %w", err)
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO budget_incidents (
			     id, factory_id, policy_id, scope_type, scope_id, metric,
			     window_start_ms, window_end_ms, threshold_type,
			     amount_limit, amount_observed, status, approval_id,
			     created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'hard', ?, ?, 'open', ?, ?, ?)`,
			incidentID, p.factoryID, p.id, string(p.scopeType), p.scopeID, metric,
			exp.windowStartMS, exp.windowEndMS, limit, observed, approvalID, nowMS, nowMS,
		); err != nil {
			return "", "", fmt.Errorf("insert hard budget incident: %w", err)
		}
	}

	if err := pauseScopeForBudget(ctx, tx, p.factoryID, p.scopeType, p.scopeID, nowMS); err != nil {
		return "", "", err
	}
	detailsBytes, _ := json.Marshal(map[string]any{
		"scope_type":  p.scopeType,
		"scope_id":    p.scopeID,
		"metric":      metric,
		"observed":    observed,
		"limit":       limit,
		"approval_id": approvalID,
	})
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO activity_log (
		     factory_id, actor_type, actor_id, run_id, action, entity_type, entity_id, details_jsonb, created_at_ms
		 ) VALUES (?, 'system', 'budget_control', ?, 'budget.hard_stop_triggered', 'budget_incident', ?, jsonb(?), ?)`,
		p.factoryID, nullStr(runID), incidentID, string(detailsBytes), nowMS,
	); err != nil {
		return "", "", fmt.Errorf("log budget hard stop activity: %w", err)
	}
	return incidentID, approvalID, nil
}

func ensureSoftIncident(
	ctx context.Context,
	tx *store.WriteTx,
	p budgetPolicyRow,
	exp policyExposure,
	metric string,
	observed, limit int64,
	nowMS int64,
) (string, bool, error) {
	if p.windowKind == model.BudgetWindowRolling24H {
		var existingID string
		err := tx.QueryRowContext(
			ctx,
			`SELECT id FROM budget_incidents
			 WHERE policy_id = ? AND metric = ? AND threshold_type = 'soft' AND status = 'open'
			 ORDER BY created_at_ms DESC LIMIT 1`,
			p.id, metric,
		).Scan(&existingID)
		if err == nil {
			return existingID, false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", false, fmt.Errorf("lookup open rolling soft incident: %w", err)
		}
	}
	incID := model.NewUUIDv7()
	res, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO budget_incidents (
		     id, factory_id, policy_id, scope_type, scope_id, metric,
		     window_start_ms, window_end_ms, threshold_type,
		     amount_limit, amount_observed, status, created_at_ms, updated_at_ms
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'soft', ?, ?, 'open', ?, ?)`,
		incID, p.factoryID, p.id, string(p.scopeType), p.scopeID, metric,
		exp.windowStartMS, exp.windowEndMS, limit, observed, nowMS, nowMS,
	)
	if err != nil {
		return "", false, fmt.Errorf("insert soft budget incident: %w", err)
	}
	affected, _ := res.RowsAffected()
	return incID, affected > 0, nil
}

func pauseScopeForBudget(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID string,
	scopeType model.BudgetScopeType,
	scopeID string,
	nowMS int64,
) error {
	switch scopeType {
	case model.BudgetScopeFactory:
		_, err := tx.ExecContext(
			ctx,
			`UPDATE factories
			 SET status = 'paused', pause_reason = 'budget_hard_stop', paused_at_ms = COALESCE(paused_at_ms, ?), updated_at_ms = ?
			 WHERE id = ? AND status = 'active'`,
			nowMS, nowMS, scopeID,
		)
		return err
	case model.BudgetScopeProject:
		_, err := tx.ExecContext(
			ctx,
			`UPDATE projects
			 SET status = 'paused', pause_reason = 'budget_hard_stop', paused_at_ms = COALESCE(paused_at_ms, ?), updated_at_ms = ?
			 WHERE id = ? AND factory_id = ? AND status = 'active'`,
			nowMS, nowMS, scopeID, factoryID,
		)
		return err
	case model.BudgetScopeAgent:
		_, err := tx.ExecContext(
			ctx,
			`UPDATE agents
			 SET status = 'paused', pause_reason = 'budget_hard_stop', paused_at_ms = COALESCE(paused_at_ms, ?), updated_at_ms = ?
			 WHERE id = ? AND factory_id = ? AND status NOT IN ('paused', 'terminated')`,
			nowMS, nowMS, scopeID, factoryID,
		)
		return err
	default:
		return nil
	}
}

func applyBudgetOverrideApproval(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID string,
	req ApprovalDecideRequest,
	linkedRunID string,
	nowMS int64,
) ([]string, error) {
	var (
		incidentID string
		policyID   string
		scopeType  string
		scopeID    string
	)
	err := tx.QueryRowContext(
		ctx,
		`SELECT id, policy_id, scope_type, scope_id
		 FROM budget_incidents
		 WHERE approval_id = ? AND status = 'open'
		 LIMIT 1`,
		req.ApprovalID,
	).Scan(&incidentID, &policyID, &scopeType, &scopeID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup budget incident for approval: %w", err)
	}

	if req.IncreaseWeightedTokens > 0 || req.IncreaseTurns > 0 {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE budget_policies
			 SET weighted_tokens_limit = weighted_tokens_limit + ?,
			     turns_limit = turns_limit + ?,
			     updated_at_ms = ?
			 WHERE id = ?`,
			clampNonNegative(req.IncreaseWeightedTokens), clampNonNegative(req.IncreaseTurns), nowMS, policyID,
		); err != nil {
			return nil, fmt.Errorf("raise budget policy limits: %w", err)
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE budget_incidents
		 SET status = 'resolved', resolved_at_ms = ?, updated_at_ms = ?
		 WHERE id = ?`,
		nowMS, nowMS, incidentID,
	); err != nil {
		return nil, fmt.Errorf("resolve budget incident: %w", err)
	}

	if err := unpauseScopeFromBudget(ctx, tx, factoryID, model.BudgetScopeType(scopeType), scopeID, nowMS); err != nil {
		return nil, err
	}

	seen := make(map[string]struct{})
	runIDs := make([]string, 0, 1+len(req.ResumeRunIDs))
	if linkedRunID != "" {
		seen[linkedRunID] = struct{}{}
		runIDs = append(runIDs, linkedRunID)
	}
	for _, rID := range req.ResumeRunIDs {
		rID = strings.TrimSpace(rID)
		if rID == "" {
			continue
		}
		if _, ok := seen[rID]; !ok {
			seen[rID] = struct{}{}
			runIDs = append(runIDs, rID)
		}
	}

	claimed := make([]string, 0, len(runIDs))
	for _, rID := range runIDs {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO budget_resume_claims (
			     run_id, factory_id, incident_id, actor_user_id, state, created_at_ms
			 ) VALUES (?, ?, ?, ?, 'pending', ?)`,
			rID, factoryID, incidentID, req.Actor, nowMS,
		); err != nil {
			return nil, fmt.Errorf("insert budget_resume_claim: %w", err)
		}
		claimed = append(claimed, rID)
	}
	return claimed, nil
}

func unpauseScopeFromBudget(
	ctx context.Context,
	tx *store.WriteTx,
	factoryID string,
	scopeType model.BudgetScopeType,
	scopeID string,
	nowMS int64,
) error {
	var err error
	switch scopeType {
	case model.BudgetScopeFactory:
		_, err = tx.ExecContext(
			ctx,
			`UPDATE factories
			 SET status = 'active', pause_reason = NULL, paused_at_ms = NULL, updated_at_ms = ?
			 WHERE id = ? AND status = 'paused' AND pause_reason = 'budget_hard_stop'`,
			nowMS, scopeID,
		)
	case model.BudgetScopeProject:
		_, err = tx.ExecContext(
			ctx,
			`UPDATE projects
			 SET status = 'active', pause_reason = NULL, paused_at_ms = NULL, updated_at_ms = ?
			 WHERE id = ? AND factory_id = ? AND status = 'paused' AND pause_reason = 'budget_hard_stop'`,
			nowMS, scopeID, factoryID,
		)
	case model.BudgetScopeAgent:
		_, err = tx.ExecContext(
			ctx,
			`UPDATE agents
			 SET status = 'idle', pause_reason = NULL, paused_at_ms = NULL, updated_at_ms = ?
			 WHERE id = ? AND factory_id = ? AND status = 'paused' AND pause_reason = 'budget_hard_stop'`,
			nowMS, scopeID, factoryID,
		)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	_, err = promoteEligibleDeferredWakeupsTx(ctx, tx, factoryID, nowMS)
	return err
}

func isScopePaused(
	ctx context.Context,
	q store.Querier,
	factoryID string,
	scopeType model.BudgetScopeType,
	scopeID string,
) (bool, error) {
	var status string
	var err error
	switch scopeType {
	case model.BudgetScopeFactory:
		err = q.QueryRowContext(ctx, `SELECT status FROM factories WHERE id = ?`, scopeID).Scan(&status)
	case model.BudgetScopeProject:
		err = q.QueryRowContext(ctx, `SELECT status FROM projects WHERE id = ? AND factory_id = ?`, scopeID, factoryID).Scan(&status)
	case model.BudgetScopeAgent:
		err = q.QueryRowContext(ctx, `SELECT status FROM agents WHERE id = ? AND factory_id = ?`, scopeID, factoryID).Scan(&status)
	default:
		return false, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status == "paused", nil
}

func resolveBudgetWindow(kind model.BudgetWindowKind, nowMS int64) (int64, int64) {
	switch kind {
	case model.BudgetWindowRolling24H:
		start := nowMS - 86_400_000
		if start < 0 {
			start = 0
		}
		return start, nowMS
	case model.BudgetWindowLifetime:
		return 0, 253402300800000
	default:
		t := time.UnixMilli(nowMS).UTC()
		start := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 1, 0)
		return start.UnixMilli(), end.UnixMilli()
	}
}

func validBudgetScope(s model.BudgetScopeType) bool {
	return s == model.BudgetScopeFactory || s == model.BudgetScopeProject || s == model.BudgetScopeAgent
}

func validBudgetWindow(w model.BudgetWindowKind) bool {
	return w == model.BudgetWindowCalendarMonthUTC ||
		w == model.BudgetWindowRolling24H ||
		w == model.BudgetWindowLifetime
}

func validCostStatus(s model.CostStatus) bool {
	return s == model.CostStatusExact || s == model.CostStatusEstimated || s == model.CostStatusUnpriced
}

func parseApprovalDecision(raw string) (model.ApprovalStatus, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "approve", "approved":
		return model.ApprovalApproved, true
	case "reject", "rejected":
		return model.ApprovalRejected, true
	default:
		return "", false
	}
}

func callerDecisionChannel(kind model.CallerKind) (model.DecisionChannel, bool) {
	switch kind {
	case model.CallerHumanDesktop:
		return model.DecisionChannelDesktop, true
	case model.CallerHumanChannel:
		return model.DecisionChannelFeishu, true
	case model.CallerBot:
		return model.DecisionChannelBot, true
	default:
		return "", false
	}
}

func clampNonNegative(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func meetsWarnThreshold(observed, limit int64, warnPercent int) bool {
	if limit <= 0 || warnPercent <= 0 {
		return false
	}
	lhs := new(big.Int).Mul(big.NewInt(observed), big.NewInt(100))
	rhs := new(big.Int).Mul(big.NewInt(limit), big.NewInt(int64(warnPercent)))
	return lhs.Cmp(rhs) >= 0
}

func int64MulDivRoundHalfUp(a, b, denom int64) int64 {
	if a <= 0 || b <= 0 || denom <= 0 {
		return 0
	}
	num := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	half := new(big.Int).Div(big.NewInt(denom), big.NewInt(2))
	num.Add(num, half)
	num.Div(num, big.NewInt(denom))
	return num.Int64()
}
