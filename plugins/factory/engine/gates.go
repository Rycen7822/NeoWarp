package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/control"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Sentinel errors for gate approvals, RBAC quorum, subagents, and passthrough claims.
var (
	ErrApprovalForbidden          = errors.New("engine: caller is not authorized to decide this approval")
	ErrForbiddenBotL3             = control.ErrForbiddenBotL3
	ErrForbiddenBotToolApproval   = errors.New("engine: bot tool approvals disabled for this factory")
	ErrDuplicateApprovalVote      = errors.New("engine: actor already recorded input on this approval")
	ErrRecursiveSubagentForbidden = errors.New("engine: recursive subagent spawning is forbidden")
	ErrApprovalAlreadyClaimed     = errors.New("engine: forwarded approval already claimed or unknown")
)

// ApprovalRBACPolicy restricts which human actors, roles, or groups may decide an approval.
type ApprovalRBACPolicy struct {
	ApproverKind     string   `json:"approver_kind,omitempty"`
	AllowedActors    []string `json:"allowed_actors,omitempty"`
	AllowedRoles     []string `json:"allowed_roles,omitempty"`
	AllowedGroups    []string `json:"allowed_groups,omitempty"`
	AllowSelfApprove bool     `json:"allow_self_approve,omitempty"`
	RequesterActor   string   `json:"requester_actor,omitempty"`
}

// ApprovalVoteRecord captures one unique actor's input stored in approvals.records_jsonb.
type ApprovalVoteRecord struct {
	Actor       string                `json:"actor"`
	Decision    model.ApprovalStatus  `json:"decision"`
	Choice      string                `json:"choice,omitempty"`
	Comment     string                `json:"comment,omitempty"`
	Channel     model.DecisionChannel `json:"channel"`
	DecidedAtMS int64                 `json:"decided_at_ms"`
}

type approvalPayloadMeta struct {
	Title                string                         `json:"title,omitempty"`
	Prompt               string                         `json:"prompt,omitempty"`
	GateMode             string                         `json:"gate_mode,omitempty"`
	Options              []blueprint.CompiledGateOption `json:"options,omitempty"`
	RBAC                 ApprovalRBACPolicy             `json:"rbac,omitempty"`
	ForwardedFromStageID string                         `json:"forwarded_from_stage_id,omitempty"`
	ParentStageRunID     string                         `json:"parent_stage_run_id,omitempty"`
	Extra                map[string]any                 `json:"extra,omitempty"`
}

// CreateApprovalRequest creates a persistent pending approval row for gates or tool confirmations.
type CreateApprovalRequest struct {
	FactoryID      string
	BlueprintRunID string
	StageRunID     string
	GateName       string
	Type           model.ApprovalType
	RiskLevel      model.RiskLevel
	RequiredQuorum int
	DefaultChoice  string
	OnTimeout      string
	ExpiresAtMS    int64
	Title          string
	Prompt         string
	RBAC           ApprovalRBACPolicy
	Extra          map[string]any
}

// ApprovalDecideRequest submits one actor's vote or decision on a pending approval.
type ApprovalDecideRequest struct {
	ApprovalID             string
	Decision               string
	Choice                 string
	Comment                string
	CallerKind             model.CallerKind
	Actor                  string
	ActorRoles             []string
	ActorGroups            []string
	RiskLevel              model.RiskLevel
	IncreaseWeightedTokens int64
	IncreaseTurns          int64
	NowMS                  int64
}

// ApprovalDecideResult reports updated quorum progress and whether the waiting run resumed.
type ApprovalDecideResult struct {
	ApprovalID       string               `json:"approval_id"`
	Status           model.ApprovalStatus `json:"status"`
	ApprovedCount    int                  `json:"approved_count"`
	RequiredQuorum   int                  `json:"required_quorum"`
	PendingMoreVotes bool                 `json:"pending_more_votes,omitempty"`
	Choice           string               `json:"choice,omitempty"`
	RunResumed       bool                 `json:"run_resumed,omitempty"`
	ResumeClaimIDs   []string             `json:"resume_claim_ids,omitempty"`
}

// SummonSubagentRequest spawns a non-recursive two-stage foreground subagent child stage_run.
type SummonSubagentRequest struct {
	BlueprintRunID   string
	ParentStageRunID string
	SubagentKey      string
	Worker           string
	Harness          string
	Model            string
	Runner           string
	Prompt           string
	SystemPrompt     string
	WorkspaceDir     string
	OutputsSchema    map[string]any
}

// SummonSubagentResult returns the persisted or crash-reused FinalOutput of a foreground subagent.
type SummonSubagentResult struct {
	StageRunID string         `json:"stage_run_id"`
	Status     string         `json:"status"`
	Reused     bool           `json:"reused,omitempty"`
	OutputJSON string         `json:"output_json,omitempty"`
	OutputMap  map[string]any `json:"output,omitempty"`
}

// ActionPassthrough tracks subagent-to-parent forwarded approvals with single-consumer atomic claim.
type ActionPassthrough struct {
	mu        sync.Mutex
	forwarded map[string]forwardedApprovalRef
}

type forwardedApprovalRef struct {
	parentStageRunID   string
	subagentStageRunID string
	approvalID         string
}

// NewActionPassthrough constructs a thread-safe forwarded approval registry.
func NewActionPassthrough() *ActionPassthrough {
	return &ActionPassthrough{
		forwarded: make(map[string]forwardedApprovalRef),
	}
}

// Forward registers an approval originating in a subagent for resolution by its parent stage.
func (p *ActionPassthrough) Forward(parentStageRunID, subagentStageRunID, approvalID string) string {
	fwdID := model.NewUUIDv7()
	p.mu.Lock()
	p.forwarded[fwdID] = forwardedApprovalRef{
		parentStageRunID:   strings.TrimSpace(parentStageRunID),
		subagentStageRunID: strings.TrimSpace(subagentStageRunID),
		approvalID:         strings.TrimSpace(approvalID),
	}
	p.mu.Unlock()
	return fwdID
}

// Claim atomically consumes a forwarded approval once for the matching parentStageRunID.
func (p *ActionPassthrough) Claim(parentStageRunID, forwardedID string) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ref, ok := p.forwarded[strings.TrimSpace(forwardedID)]
	if !ok {
		return "", "", fmt.Errorf("%w: %w", ErrApprovalAlreadyClaimed, control.ErrConflict)
	}
	if ref.parentStageRunID != strings.TrimSpace(parentStageRunID) {
		return "", "", fmt.Errorf("%w: %w", ErrApprovalForbidden, &control.ForbiddenError{
			Code:    "approval_parent_mismatch",
			Message: "parent stage mismatch",
		})
	}
	delete(p.forwarded, strings.TrimSpace(forwardedID))
	return ref.subagentStageRunID, ref.approvalID, nil
}

// ForwardSubagentApproval forwards a subagent approval to its parent and persists parent metadata.
func (s *Service) ForwardSubagentApproval(
	ctx context.Context,
	parentStageRunID, subagentStageRunID, approvalID string,
) (string, error) {
	if strings.TrimSpace(parentStageRunID) == "" || strings.TrimSpace(subagentStageRunID) == "" || strings.TrimSpace(approvalID) == "" {
		return "", fmt.Errorf("%w: parent, subagent, and approval IDs are required", store.ErrInvalidArgument)
	}
	fwdID := s.passthrough.Forward(parentStageRunID, subagentStageRunID, approvalID)
	if s.st != nil {
		nowMS := s.nowMS()
		_ = s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			var rawPayload string
			if err := tx.QueryRowContext(
				wctx, `SELECT json(payload_jsonb) FROM approvals WHERE id = ?`, approvalID,
			).Scan(&rawPayload); err != nil {
				return err
			}
			var meta approvalPayloadMeta
			_ = json.Unmarshal([]byte(rawPayload), &meta)
			meta.ForwardedFromStageID = subagentStageRunID
			meta.ParentStageRunID = parentStageRunID
			b, _ := json.Marshal(meta)
			_, err := tx.ExecContext(
				wctx,
				`UPDATE approvals SET payload_jsonb = jsonb(?), updated_at_ms = ? WHERE id = ?`,
				string(b), nowMS, approvalID,
			)
			return err
		})
	}
	return fwdID, nil
}

// ClaimForwardedApproval atomically claims a forwarded subagent approval on the parent stage.
func (s *Service) ClaimForwardedApproval(parentStageRunID, forwardedID string) (string, string, error) {
	return s.passthrough.Claim(parentStageRunID, forwardedID)
}

// CreateApproval persists a pending approval record (e.g., L1/L2 tool confirmation or L3 gate).
func (s *Service) CreateApproval(ctx context.Context, req CreateApprovalRequest) (string, error) {
	if s.st == nil {
		return "", fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if strings.TrimSpace(req.FactoryID) == "" {
		return "", fmt.Errorf("%w: factory_id is required", store.ErrInvalidArgument)
	}
	if req.Type == "" {
		req.Type = model.ApprovalBlueprintHumanGate
	}
	if !req.RiskLevel.Valid() {
		req.RiskLevel = model.RiskL3
	}
	quorum := req.RequiredQuorum
	if quorum < 1 {
		quorum = 1
	}
	nowMS := s.nowMS()
	approvalID := model.NewUUIDv7()
	meta := approvalPayloadMeta{
		Title:  strings.TrimSpace(req.Title),
		Prompt: strings.TrimSpace(req.Prompt),
		RBAC:   req.RBAC,
		Extra:  req.Extra,
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	var expiresVal any
	if req.ExpiresAtMS > 0 {
		expiresVal = req.ExpiresAtMS
	}
	err = s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO approvals (
			     id, factory_id, blueprint_run_id, stage_run_id, gate_name,
			     type, risk_level, status, required_quorum, records_jsonb,
			     default_choice, on_timeout, expires_at_ms, payload_jsonb,
			     created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', ?, jsonb('[]'), ?, ?, ?, jsonb(?), ?, ?)`,
			approvalID, req.FactoryID, nullStrVal(req.BlueprintRunID), nullStrVal(req.StageRunID),
			nullStrVal(req.GateName), string(req.Type), string(req.RiskLevel), quorum,
			nullStrVal(req.DefaultChoice), nullStrVal(req.OnTimeout), expiresVal,
			string(metaBytes), nowMS, nowMS,
		)
		if err == nil {
			tx.SignalOnCommit("approval.pending", req.FactoryID, approvalID)
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return approvalID, nil
}

// ListApprovals queries factory approvals via the read-only pool with optional filters.
func (s *Service) ListApprovals(
	ctx context.Context,
	factoryID string,
	status model.ApprovalStatus,
	riskLevel model.RiskLevel,
) ([]control.ApprovalSummary, error) {
	return control.ListApprovals(ctx, s.st, factoryID, status, riskLevel)
}

// DecideApproval enforces the L3 bot redline, RBAC quorum, anti-double-vote, and resumes waiting runs.
func (s *Service) DecideApproval(ctx context.Context, req ApprovalDecideRequest) (ApprovalDecideResult, error) {
	if s.st == nil {
		return ApprovalDecideResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.ApprovalID = strings.TrimSpace(req.ApprovalID)
	req.Actor = strings.TrimSpace(req.Actor)
	if req.ApprovalID == "" || req.Actor == "" {
		return ApprovalDecideResult{}, fmt.Errorf("%w: approval_id and actor are required", store.ErrInvalidArgument)
	}
	decision, ok := parseGateDecision(req.Decision)
	if !ok {
		return ApprovalDecideResult{}, fmt.Errorf("%w: invalid approval decision %q", store.ErrInvalidArgument, req.Decision)
	}
	channel, ok := callerChannel(req.CallerKind)
	if !ok {
		return ApprovalDecideResult{}, &control.ForbiddenError{
			Code:       "invalid_caller_kind",
			CallerKind: req.CallerKind,
			RiskLevel:  req.RiskLevel,
			Message:    fmt.Sprintf("unknown caller_kind %q", req.CallerKind),
		}
	}
	if req.CallerKind == model.CallerBot && req.RiskLevel == model.RiskL3 {
		return ApprovalDecideResult{}, &control.ForbiddenError{
			Code:       "bot_l3_forbidden",
			CallerKind: req.CallerKind,
			RiskLevel:  model.RiskL3,
		}
	}

	var approvalTypeRaw string
	if err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(
			rctx, `SELECT type FROM approvals WHERE id = ?`, req.ApprovalID,
		).Scan(&approvalTypeRaw)
	}); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ApprovalDecideResult{}, store.ErrNotFound
		}
		return ApprovalDecideResult{}, err
	}

	if model.ApprovalType(approvalTypeRaw) == model.ApprovalBudgetOverride {
		ctrlRes, err := control.DecideApproval(ctx, s.st, control.ApprovalDecideRequest{
			ApprovalID:             req.ApprovalID,
			Decision:               req.Decision,
			RiskLevel:              req.RiskLevel,
			CallerKind:             req.CallerKind,
			Actor:                  req.Actor,
			Comment:                req.Comment,
			IncreaseWeightedTokens: req.IncreaseWeightedTokens,
			IncreaseTurns:          req.IncreaseTurns,
			NowMS:                  req.NowMS,
		})
		if err != nil {
			return ApprovalDecideResult{}, err
		}
		return ApprovalDecideResult{
			ApprovalID:     ctrlRes.ApprovalID,
			Status:         ctrlRes.Status,
			ApprovedCount:  1,
			RequiredQuorum: 1,
			ResumeClaimIDs: ctrlRes.ResumeClaimIDs,
		}, nil
	}

	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = s.nowMS()
	}

	var (
		out               ApprovalDecideResult
		resumeBlueprintID string
		resumeSnapshotID  string
		resumeStageRunner string
		resumeStageTier   runnerhost.SandboxTier
	)

	err := s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		var (
			factoryID   string
			bpRunID     sql.NullString
			stageRunID  sql.NullString
			gateName    sql.NullString
			typeRaw     string
			riskRaw     string
			statusRaw   string
			reqQuorum   int
			recordsJSON string
			payloadJSON string
		)
		err := tx.QueryRowContext(
			wctx,
			`SELECT factory_id, blueprint_run_id, stage_run_id, gate_name, type, risk_level,
			        status, required_quorum, json(records_jsonb), json(payload_jsonb)
			 FROM approvals WHERE id = ?`,
			req.ApprovalID,
		).Scan(
			&factoryID, &bpRunID, &stageRunID, &gateName, &typeRaw, &riskRaw,
			&statusRaw, &reqQuorum, &recordsJSON, &payloadJSON,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load approval: %w", err)
		}

		storedRisk := model.RiskLevel(riskRaw)
		storedType := model.ApprovalType(typeRaw)
		if req.CallerKind == model.CallerBot {
			if storedRisk == model.RiskL3 || storedType != model.ApprovalToolConfirmation {
				return &control.ForbiddenError{
					Code:       "bot_l3_forbidden",
					CallerKind: req.CallerKind,
					RiskLevel:  model.RiskL3,
				}
			}
			var allowWorker int
			if err := tx.QueryRowContext(
				wctx, `SELECT allow_worker_approvals FROM factories WHERE id = ?`, factoryID,
			).Scan(&allowWorker); err != nil {
				return err
			}
			if allowWorker == 0 {
				return fmt.Errorf("%w: %w", ErrForbiddenBotToolApproval, &control.ForbiddenError{
					Code:       "bot_tool_approvals_disabled",
					CallerKind: req.CallerKind,
					RiskLevel:  storedRisk,
					Message:    ErrForbiddenBotToolApproval.Error(),
				})
			}
		}

		if statusRaw != string(model.ApprovalPending) {
			return fmt.Errorf("%w: approval %s already %s", control.ErrConflict, req.ApprovalID, statusRaw)
		}

		var meta approvalPayloadMeta
		_ = json.Unmarshal([]byte(payloadJSON), &meta)
		if err := checkApprovalRBAC(meta.RBAC, req); err != nil {
			return err
		}

		var records []ApprovalVoteRecord
		_ = json.Unmarshal([]byte(recordsJSON), &records)
		if hasGivenInputInAnyRecord(records, req.Actor) {
			return fmt.Errorf("%w: %w: actor %q", ErrDuplicateApprovalVote, control.ErrConflict, req.Actor)
		}

		vote := ApprovalVoteRecord{
			Actor:       req.Actor,
			Decision:    decision,
			Choice:      strings.TrimSpace(req.Choice),
			Comment:     strings.TrimSpace(req.Comment),
			Channel:     channel,
			DecidedAtMS: nowMS,
		}
		records = append(records, vote)
		recBytes, err := json.Marshal(records)
		if err != nil {
			return err
		}

		approvedCount := countApprovedVotes(records)
		finalStatus := model.ApprovalPending
		if decision == model.ApprovalRejected {
			finalStatus = model.ApprovalRejected
		} else if approvedCount >= max(reqQuorum, 1) {
			finalStatus = model.ApprovalApproved
		}

		if finalStatus == model.ApprovalPending {
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE approvals SET records_jsonb = jsonb(?), updated_at_ms = ? WHERE id = ? AND status = 'pending'`,
				string(recBytes), nowMS, req.ApprovalID,
			); err != nil {
				return err
			}
			out = ApprovalDecideResult{
				ApprovalID:       req.ApprovalID,
				Status:           model.ApprovalPending,
				ApprovedCount:    approvedCount,
				RequiredQuorum:   max(reqQuorum, 1),
				PendingMoreVotes: true,
				Choice:           vote.Choice,
			}
			return nil
		}

		res, err := tx.ExecContext(
			wctx,
			`UPDATE approvals
			 SET status = ?, records_jsonb = jsonb(?), decision_channel = ?,
			     decision_note = ?, decided_by_user_id = ?, decided_at_ms = ?, updated_at_ms = ?
			 WHERE id = ? AND status = 'pending'`,
			string(finalStatus), string(recBytes), string(channel),
			nullStrVal(req.Comment), req.Actor, nowMS, nowMS, req.ApprovalID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: approval %s already decided", control.ErrConflict, req.ApprovalID)
		}

		runResumed := false
		if bpRunID.Valid && bpRunID.String != "" {
			resumed, snapID, rID, tier, err := resumeRunAfterGateDecisionTx(
				wctx, tx, bpRunID.String, stageRunID.String, gateName.String,
				meta.GateMode, finalStatus, vote.Choice, records, nowMS,
			)
			if err != nil {
				return err
			}
			runResumed = resumed
			resumeBlueprintID = bpRunID.String
			resumeSnapshotID = snapID
			resumeStageRunner = rID
			resumeStageTier = tier
			if runResumed {
				tx.SignalOnCommit("blueprint.run_queued", factoryID, bpRunID.String)
			}
		}

		out = ApprovalDecideResult{
			ApprovalID:     req.ApprovalID,
			Status:         finalStatus,
			ApprovedCount:  approvedCount,
			RequiredQuorum: max(reqQuorum, 1),
			Choice:         vote.Choice,
			RunResumed:     runResumed,
		}
		tx.SignalOnCommit("approval.decided", factoryID, out)
		return nil
	})
	if err != nil {
		return ApprovalDecideResult{}, err
	}

	if resumeSnapshotID != "" && s.runners != nil && resumeBlueprintID != "" {
		rCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if r, rErr := s.runners.Resolve(resumeStageRunner, resumeStageTier); rErr == nil {
			_ = r.ResumeEnv(rCtx, resumeBlueprintID, resumeSnapshotID)
		}
		cancel()
	}
	return out, nil
}

// ProcessExpiredApprovals applies on_timeout policy to overdue pending approvals (never killing non-expiring waits).
func (s *Service) ProcessExpiredApprovals(ctx context.Context) (int, error) {
	if s.st == nil {
		return 0, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	nowMS := s.nowMS()
	type expiredRow struct {
		id            string
		factoryID     string
		bpRunID       string
		stageRunID    string
		gateName      string
		onTimeout     string
		defaultChoice string
		gateMode      string
	}
	var overdue []expiredRow
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		rows, err := tx.QueryContext(
			rctx,
			`SELECT id, factory_id, blueprint_run_id, stage_run_id, gate_name,
			        on_timeout, default_choice, json(payload_jsonb)
			 FROM approvals
			 WHERE status = 'pending' AND expires_at_ms IS NOT NULL AND expires_at_ms <= ?`,
			nowMS,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				r          expiredRow
				bpID       sql.NullString
				srID       sql.NullString
				gName      sql.NullString
				onTO       sql.NullString
				defChoice  sql.NullString
				payloadRaw string
			)
			if err := rows.Scan(&r.id, &r.factoryID, &bpID, &srID, &gName, &onTO, &defChoice, &payloadRaw); err != nil {
				return err
			}
			r.bpRunID = bpID.String
			r.stageRunID = srID.String
			r.gateName = gName.String
			r.onTimeout = onTO.String
			r.defaultChoice = defChoice.String
			var meta approvalPayloadMeta
			_ = json.Unmarshal([]byte(payloadRaw), &meta)
			r.gateMode = meta.GateMode
			overdue = append(overdue, r)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}

	processed := 0
	for _, item := range overdue {
		switch strings.ToLower(strings.TrimSpace(item.onTimeout)) {
		case "escalate":
			s.emitEvent("approval.escalated", map[string]any{
				"approval_id": item.id,
				"factory_id":  item.factoryID,
				"run_id":      item.bpRunID,
			})
			processed++
		case "default_choice":
			if err := s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
				res, err := tx.ExecContext(
					wctx,
					`UPDATE approvals SET status = 'approved', decision_note = 'timeout:default_choice',
					     decided_at_ms = ?, updated_at_ms = ?
					 WHERE id = ? AND status = 'pending'`,
					nowMS, nowMS, item.id,
				)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n == 0 {
					return nil
				}
				if item.bpRunID != "" {
					resumed, _, _, _, err := resumeRunAfterGateDecisionTx(
						wctx, tx, item.bpRunID, item.stageRunID, item.gateName,
						item.gateMode, model.ApprovalApproved, item.defaultChoice, nil, nowMS,
					)
					if err != nil {
						return err
					}
					if resumed {
						tx.SignalOnCommit("blueprint.run_queued", item.factoryID, item.bpRunID)
					}
				}
				return nil
			}); err == nil {
				processed++
			}
		default:
			if err := s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
				res, err := tx.ExecContext(
					wctx,
					`UPDATE approvals SET status = 'expired', decision_note = 'timeout:fail',
					     decided_at_ms = ?, updated_at_ms = ?
					 WHERE id = ? AND status = 'pending'`,
					nowMS, nowMS, item.id,
				)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n == 0 {
					return nil
				}
				if item.bpRunID != "" {
					resumed, _, _, _, err := resumeRunAfterGateDecisionTx(
						wctx, tx, item.bpRunID, item.stageRunID, item.gateName,
						item.gateMode, model.ApprovalExpired, "", nil, nowMS,
					)
					if err != nil {
						return err
					}
					if resumed {
						tx.SignalOnCommit("blueprint.run_queued", item.factoryID, item.bpRunID)
					}
				}
				return nil
			}); err == nil {
				processed++
			}
		}
	}
	return processed, nil
}

// SummonSubagent executes a two-stage persisted foreground subagent, blocking recursion and reusing FinalOutput.
func (s *Service) SummonSubagent(ctx context.Context, req SummonSubagentRequest) (SummonSubagentResult, error) {
	if s.st == nil {
		return SummonSubagentResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	req.BlueprintRunID = strings.TrimSpace(req.BlueprintRunID)
	req.ParentStageRunID = strings.TrimSpace(req.ParentStageRunID)
	req.SubagentKey = strings.TrimSpace(req.SubagentKey)
	if req.BlueprintRunID == "" || req.ParentStageRunID == "" || req.SubagentKey == "" {
		return SummonSubagentResult{}, fmt.Errorf(
			"%w: blueprint_run_id, parent_stage_run_id, and subagent_key are required", store.ErrInvalidArgument,
		)
	}

	var (
		factoryID    string
		parentOfPar  sql.NullString
		parentStage  sql.NullString
		parentEpoch  int64
		parentAgent  string
		parentWork   sql.NullString
		existingID   string
		existingStat string
		existingRes  sql.NullString
	)
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		qErr := tx.QueryRowContext(
			rctx,
			`SELECT factory_id, parent_stage_run_id, execution_stage, control_epoch, agent_id, workspace_path
			 FROM stage_runs WHERE id = ? AND blueprint_run_id = ?`,
			req.ParentStageRunID, req.BlueprintRunID,
		).Scan(&factoryID, &parentOfPar, &parentStage, &parentEpoch, &parentAgent, &parentWork)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if qErr != nil {
			return qErr
		}
		_ = tx.QueryRowContext(
			rctx,
			`SELECT id, status, json(result_jsonb)
			 FROM stage_runs
			 WHERE parent_stage_run_id = ? AND stage_key = ? AND execution_stage = 'subagent'
			 ORDER BY created_at_ms DESC LIMIT 1`,
			req.ParentStageRunID, req.SubagentKey,
		).Scan(&existingID, &existingStat, &existingRes)
		return nil
	})
	if err != nil {
		return SummonSubagentResult{}, err
	}

	if parentOfPar.Valid && parentOfPar.String != "" && parentStage.String == "subagent" {
		return SummonSubagentResult{}, ErrRecursiveSubagentForbidden
	}

	if existingID != "" && existingStat == string(model.StageRunSucceeded) {
		var outMap map[string]any
		_ = json.Unmarshal([]byte(existingRes.String), &outMap)
		return SummonSubagentResult{
			StageRunID: existingID,
			Status:     existingStat,
			Reused:     true,
			OutputJSON: existingRes.String,
			OutputMap:  outMap,
		}, nil
	}

	subStageRunID := existingID
	workDir := firstNonEmpty(req.WorkspaceDir, parentWork.String)
	if subStageRunID == "" {
		nowMS := s.nowMS()
		subStageRunID = model.NewUUIDv7()
		err = s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
			var maxOrd int
			if err := tx.QueryRowContext(
				wctx, `SELECT COALESCE(MAX(ordinal), 0) FROM stage_runs WHERE blueprint_run_id = ?`, req.BlueprintRunID,
			).Scan(&maxOrd); err != nil {
				return err
			}
			_, err := tx.ExecContext(
				wctx,
				`INSERT INTO stage_runs (
				     id, factory_id, blueprint_run_id, stage_key, ordinal, visit_num, attempt_num,
				     parent_stage_run_id, control_epoch, agent_id, status, execution_stage,
				     workspace_isolation, workspace_path, controller_boot_id,
				     started_at_ms, created_at_ms, updated_at_ms
				 ) VALUES (?, ?, ?, ?, ?, 1, 1, ?, ?, ?, 'running', 'subagent', 'readonly_shared', ?, ?, ?, ?, ?)`,
				subStageRunID, factoryID, req.BlueprintRunID, req.SubagentKey, maxOrd+1,
				req.ParentStageRunID, parentEpoch, parentAgent, nullStrVal(workDir),
				nullStrVal(s.bootID), nowMS, nowMS, nowMS,
			)
			return err
		})
		if err != nil {
			return SummonSubagentResult{}, fmt.Errorf("persist subagent stage_run: %w", err)
		}
	}

	if s.runners == nil {
		return SummonSubagentResult{}, errors.New("engine: runner manager is not configured")
	}
	execRes, execErr := s.runners.ExecStage(ctx, runnerhost.StageExecRequest{
		FactoryID:    factoryID,
		RunID:        req.BlueprintRunID,
		StageRunID:   subStageRunID,
		WorkspaceDir: workDir,
		Harness:      req.Harness,
		Model:        req.Model,
		Prompt:       req.Prompt,
		SystemPrompt: req.SystemPrompt,
		ReadOnly:     true,
		RunnerID:     req.Runner,
		SandboxTier:  runnerhost.TierLocalRepo,
	})

	finalStatus := model.StageRunSucceeded
	outcome := "succeeded"
	errMsg := ""
	outJSON := "{}"
	var outMap map[string]any
	if execErr != nil {
		finalStatus = model.StageRunFailed
		outcome = "failed"
		errMsg = execErr.Error()
	} else if len(req.OutputsSchema) > 0 {
		canonical, _, vErr := ValidateFinalOutput(req.OutputsSchema, []byte(execRes.Output))
		if vErr != nil {
			finalStatus = model.StageRunFailed
			outcome = "failed"
			errMsg = vErr.Error()
		} else {
			outJSON = canonical
			_ = json.Unmarshal([]byte(canonical), &outMap)
		}
	} else {
		trimmed := strings.TrimSpace(execRes.Output)
		if trimmed != "" {
			if err := json.Unmarshal([]byte(trimmed), &outMap); err == nil && outMap != nil {
				b, _ := json.Marshal(outMap)
				outJSON = string(b)
			} else {
				outMap = map[string]any{"text": trimmed}
				b, _ := json.Marshal(outMap)
				outJSON = string(b)
			}
		}
	}

	nowMS := s.nowMS()
	if err := s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs
			 SET status = ?, outcome = ?, stop_reason = 'completed',
			     result_jsonb = jsonb(?), error_message = ?,
			     finished_at_ms = ?, updated_at_ms = ?
			 WHERE id = ?`,
			string(finalStatus), outcome, outJSON, nullStrVal(errMsg), nowMS, nowMS, subStageRunID,
		)
		return err
	}); err != nil {
		return SummonSubagentResult{}, err
	}
	if execErr != nil {
		return SummonSubagentResult{StageRunID: subStageRunID, Status: string(finalStatus)}, execErr
	}
	return SummonSubagentResult{
		StageRunID: subStageRunID,
		Status:     string(finalStatus),
		OutputJSON: outJSON,
		OutputMap:  outMap,
	}, nil
}

func (s *Service) suspendForStageGate(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	stageRow *activeStageRow,
	gate blueprint.CompiledGate,
	gateMode string,
	pendingOutcome *stageExecOutcome,
) (string, error) {
	nowMS := s.nowMS()
	approvalID := model.NewUUIDv7()
	waitStageStatus := model.StageRunWaitingHuman
	waitRunStatus := model.BlueprintRunWaitingHuman
	approvalType := model.ApprovalBlueprintHumanGate
	riskLevel := model.RiskL3
	if strings.EqualFold(gate.QuestionType, "deploy") || strings.EqualFold(gate.Name, "deploy") {
		approvalType = model.ApprovalDeployGate
		waitStageStatus = model.StageRunWaitingGate
		waitRunStatus = model.BlueprintRunWaitingGate
	}

	var expiresAtMS int64
	if strings.TrimSpace(gate.Timeout) != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(gate.Timeout)); err == nil && d > 0 {
			expiresAtMS = nowMS + d.Milliseconds()
		}
	}

	rbac := extractGateRBAC(stage, gate)
	meta := approvalPayloadMeta{
		Title:    firstNonEmpty(gate.Name, stage.Key),
		Prompt:   gate.Prompt,
		GateMode: gateMode,
		Options:  gate.Options,
		RBAC:     rbac,
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}

	run.dag.PendingApprovalID = approvalID
	run.dag.PendingGateMode = gateMode
	run.dag.PendingStageRunID = stageRow.id
	if pendingOutcome != nil {
		run.dag.PendingStageOutcome = pendingOutcome.outcome
		run.dag.PendingStageOutputJSON = pendingOutcome.outputJSON
		run.dag.PendingStageSessionID = pendingOutcome.sessionID
		run.dag.PendingStageLastSeq = pendingOutcome.lastSeq
		run.dag.PendingStageChecksPassed = pendingOutcome.checksPassed
	}
	dagBytes, err := json.Marshal(run.dag)
	if err != nil {
		return "", err
	}

	var expiresVal any
	if expiresAtMS > 0 {
		expiresVal = expiresAtMS
	}
	onTimeout := strings.TrimSpace(gate.OnTimeout)
	if onTimeout != "" && onTimeout != "fail" && onTimeout != "default_choice" && onTimeout != "escalate" {
		onTimeout = "fail"
	}

	err = s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		runRes, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs
			 SET status = ?, dag_state_jsonb = jsonb(?), updated_at_ms = ?
			 WHERE id = ? AND control_epoch = ? AND status IN ('queued', 'running')`,
			string(waitRunStatus), string(dagBytes), nowMS, run.id, run.controlEpoch,
		)
		if err != nil {
			return fmt.Errorf("transition blueprint_run to waiting: %w", err)
		}
		if n, _ := runRes.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: blueprint_run %s control_epoch changed", control.ErrConflict, run.id)
		}
		stageRes, err := tx.ExecContext(
			wctx,
			`UPDATE stage_runs SET status = ?, updated_at_ms = ?
			 WHERE id = ? AND control_epoch = ? AND status = 'running'`,
			string(waitStageStatus), nowMS, stageRow.id, run.controlEpoch,
		)
		if err != nil {
			return fmt.Errorf("transition stage_run to waiting: %w", err)
		}
		if n, _ := stageRes.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: stage_run %s control_epoch changed", control.ErrConflict, stageRow.id)
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO approvals (
			     id, factory_id, blueprint_run_id, stage_run_id, gate_name,
			     type, risk_level, status, required_quorum, records_jsonb,
			     default_choice, on_timeout, expires_at_ms, payload_jsonb,
			     created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', ?, jsonb('[]'), ?, ?, ?, jsonb(?), ?, ?)`,
			approvalID, run.factoryID, run.id, stageRow.id, firstNonEmpty(gate.Name, "human_gate"),
			string(approvalType), string(riskLevel), max(gate.RequiredQuorum, 1),
			nullStrVal(gate.DefaultChoice), nullStrVal(onTimeout), expiresVal,
			string(metaBytes), nowMS, nowMS,
		); err != nil {
			return fmt.Errorf("insert gate approval: %w", err)
		}
		tx.SignalOnCommit("approval.pending", run.factoryID, approvalID)
		return nil
	})
	if err != nil {
		return "", err
	}

	s.parkStageSandbox(ctx, run, stage, stageRow)
	if s.channelNotifier != nil {
		_ = s.channelNotifier.PromptApproval(ctx, ChannelApprovalPrompt{
			ApprovalID:  approvalID,
			FactoryID:   run.factoryID,
			RunID:       run.id,
			StageRunID:  stageRow.id,
			GateName:    firstNonEmpty(gate.Name, stage.Key),
			RiskLevel:   riskLevel,
			Title:       firstNonEmpty(gate.Name, stage.Key),
			Summary:     gate.Prompt,
			ExpiresAtMS: expiresAtMS,
		})
	}
	return approvalID, nil
}

func (s *Service) parkStageSandbox(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	stageRow *activeStageRow,
) {
	if s.runners == nil || stage == nil {
		return
	}
	tier := isolationToSandboxTier(stage.WorkspaceIsolation)
	r, err := s.runners.Resolve(stage.Runner, tier)
	if err != nil {
		return
	}
	parkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	snapID, err := r.PauseEnv(parkCtx, run.id, "waiting_human")
	if err != nil || strings.TrimSpace(snapID) == "" {
		return
	}
	run.dag.PendingSandboxSnapshotID = snapID
	dagBytes, _ := json.Marshal(run.dag)
	nowMS := s.nowMS()
	_ = s.st.InWriteTx(context.Background(), func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`UPDATE blueprint_runs SET dag_state_jsonb = jsonb(?), updated_at_ms = ? WHERE id = ?`,
			string(dagBytes), nowMS, run.id,
		)
		return err
	})
}

func resumeRunAfterGateDecisionTx(
	ctx context.Context,
	tx *store.WriteTx,
	blueprintRunID, stageRunID, gateName, gateMode string,
	finalStatus model.ApprovalStatus,
	choice string,
	records []ApprovalVoteRecord,
	nowMS int64,
) (bool, string, string, runnerhost.SandboxTier, error) {
	var (
		runStatus string
		dagJSON   string
		snapJSON  string
	)
	err := tx.QueryRowContext(
		ctx,
		`SELECT status, json(dag_state_jsonb), json(blueprint_snapshot_jsonb)
		 FROM blueprint_runs WHERE id = ?`,
		blueprintRunID,
	).Scan(&runStatus, &dagJSON, &snapJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", "", 0, nil
	}
	if err != nil {
		return false, "", "", 0, err
	}
	if runStatus != string(model.BlueprintRunWaitingHuman) && runStatus != string(model.BlueprintRunWaitingGate) {
		return false, "", "", 0, nil
	}

	var dag dagRuntimeState
	_ = json.Unmarshal([]byte(dagJSON), &dag)
	if dag.GateResults == nil {
		dag.GateResults = make(map[string]map[string]any)
	}
	approvers := make([]string, 0, len(records))
	for _, r := range records {
		approvers = append(approvers, r.Actor)
	}
	gKey := firstNonEmpty(gateName, "human_gate")
	dag.GateResults[gKey] = map[string]any{
		"decision":  string(finalStatus),
		"choice":    choice,
		"approvers": approvers,
	}
	dag.LastGateChoice = choice
	dag.PendingApprovalID = ""
	snapID := dag.PendingSandboxSnapshotID
	dag.PendingSandboxSnapshotID = ""

	if gateMode == "before" {
		dag.NextBeforeGateIdx++
		if finalStatus != model.ApprovalApproved {
			dag.BeforeGateRejected = true
		}
	} else {
		dag.NextAfterGateIdx++
		if finalStatus != model.ApprovalApproved {
			dag.PendingStageOutcome = "failed"
		}
	}

	dagBytes, err := json.Marshal(dag)
	if err != nil {
		return false, "", "", 0, err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE blueprint_runs
		 SET status = 'running', dag_state_jsonb = jsonb(?), updated_at_ms = ?
		 WHERE id = ? AND status IN ('waiting_human', 'waiting_gate')`,
		string(dagBytes), nowMS, blueprintRunID,
	); err != nil {
		return false, "", "", 0, err
	}
	if stageRunID != "" {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE stage_runs
			 SET status = 'running', updated_at_ms = ?
			 WHERE id = ? AND status IN ('waiting_human', 'waiting_gate')`,
			nowMS, stageRunID,
		); err != nil {
			return false, "", "", 0, err
		}
	}

	var bp blueprint.FrozenBlueprint
	_ = json.Unmarshal([]byte(snapJSON), &bp)
	var runnerID string
	tier := runnerhost.TierWorktree
	if st, ok := bp.Stage(dag.NextStageKey); ok && st != nil {
		runnerID = st.Runner
		tier = isolationToSandboxTier(st.WorkspaceIsolation)
	}
	return true, snapID, runnerID, tier, nil
}

func extractGateRBAC(stage *blueprint.CompiledStage, gate blueprint.CompiledGate) ApprovalRBACPolicy {
	rbac := ApprovalRBACPolicy{
		ApproverKind:     "anyone",
		AllowSelfApprove: gate.AllowSelfApprove,
	}
	raw, ok := lookupStageExt(stage, "gateRBAC", "gate_rbac")
	if !ok {
		return rbac
	}
	rawMap, ok := raw.(map[string]any)
	if !ok {
		return rbac
	}
	entry, ok := rawMap[gate.Name]
	if !ok {
		entry = rawMap
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return rbac
	}
	var parsed ApprovalRBACPolicy
	if json.Unmarshal(b, &parsed) == nil {
		if parsed.ApproverKind != "" {
			rbac.ApproverKind = parsed.ApproverKind
		}
		if len(parsed.AllowedActors) > 0 {
			rbac.AllowedActors = parsed.AllowedActors
		}
		if len(parsed.AllowedRoles) > 0 {
			rbac.AllowedRoles = parsed.AllowedRoles
		}
		if len(parsed.AllowedGroups) > 0 {
			rbac.AllowedGroups = parsed.AllowedGroups
		}
		if parsed.RequesterActor != "" {
			rbac.RequesterActor = parsed.RequesterActor
		}
		if parsed.AllowSelfApprove {
			rbac.AllowSelfApprove = true
		}
	}
	return rbac
}

func rbacForbiddenError(req ApprovalDecideRequest, msg string) error {
	return fmt.Errorf("%w: %w", ErrApprovalForbidden, &control.ForbiddenError{
		Code:       "approval_rbac_forbidden",
		CallerKind: req.CallerKind,
		RiskLevel:  req.RiskLevel,
		Message:    msg,
	})
}

func checkApprovalRBAC(policy ApprovalRBACPolicy, req ApprovalDecideRequest) error {
	if !policy.AllowSelfApprove && strings.TrimSpace(policy.RequesterActor) != "" &&
		strings.EqualFold(strings.TrimSpace(policy.RequesterActor), req.Actor) {
		return rbacForbiddenError(req, "self-approval is disallowed")
	}
	kind := strings.ToLower(strings.TrimSpace(policy.ApproverKind))
	switch kind {
	case "", "anyone":
		return nil
	case "user":
		if containsFold(policy.AllowedActors, req.Actor) {
			return nil
		}
		return rbacForbiddenError(req, fmt.Sprintf("actor %q not in allowed users", req.Actor))
	case "role":
		for _, r := range req.ActorRoles {
			if containsFold(policy.AllowedRoles, r) {
				return nil
			}
		}
		return rbacForbiddenError(req, fmt.Sprintf("actor %q lacks required role", req.Actor))
	case "group":
		for _, g := range req.ActorGroups {
			if containsFold(policy.AllowedGroups, g) {
				return nil
			}
		}
		return rbacForbiddenError(req, fmt.Sprintf("actor %q lacks required group", req.Actor))
	default:
		return rbacForbiddenError(req, fmt.Sprintf("unsupported approver kind %q", kind))
	}
}

func hasGivenInputInAnyRecord(records []ApprovalVoteRecord, actor string) bool {
	want := strings.ToLower(strings.TrimSpace(actor))
	for _, r := range records {
		if strings.ToLower(strings.TrimSpace(r.Actor)) == want {
			return true
		}
	}
	return false
}

func countApprovedVotes(records []ApprovalVoteRecord) int {
	seen := make(map[string]struct{}, len(records))
	for _, r := range records {
		if r.Decision == model.ApprovalApproved {
			seen[strings.ToLower(strings.TrimSpace(r.Actor))] = struct{}{}
		}
	}
	return len(seen)
}

func containsFold(list []string, target string) bool {
	want := strings.ToLower(strings.TrimSpace(target))
	return slices.ContainsFunc(list, func(item string) bool {
		return strings.ToLower(strings.TrimSpace(item)) == want
	})
}

func parseGateDecision(raw string) (model.ApprovalStatus, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "approve", "approved":
		return model.ApprovalApproved, true
	case "reject", "rejected":
		return model.ApprovalRejected, true
	default:
		return "", false
	}
}

func callerChannel(kind model.CallerKind) (model.DecisionChannel, bool) {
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
