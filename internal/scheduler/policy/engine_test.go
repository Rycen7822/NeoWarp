package policy

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"
)

func TestEngineL0L1AutoAllowL2ProjectPolicyAndL3MandatoryApproval(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	wt := `D:\dev\NeoWarp-go\.work\wt-engine`
	ctx := context.Background()

	// Reject invalid ProjectPolicy containing L3 action or NaN budget.
	badCfg := DefaultEngineConfig()
	badCfg.Project.AllowedL2Actions = []ActionKind{ActionMergePR}
	if _, err := NewEngine(badCfg); !errors.Is(err, ErrInvalidEngineConfig) {
		t.Fatalf("expected ErrInvalidEngineConfig for L3 in AllowedL2Actions, got %v", err)
	}
	badBudgetCfg := DefaultEngineConfig()
	badBudgetCfg.Project.MaxCostUSDBudget = math.NaN()
	if _, err := NewEngine(badBudgetCfg); !errors.Is(err, ErrInvalidEngineConfig) {
		t.Fatalf("expected ErrInvalidEngineConfig for NaN project budget, got %v", err)
	}

	cfg := DefaultEngineConfig()
	cfg.Now = func() time.Time { return now }
	cfg.Project = ProjectPolicy{
		ProjectID:        "proj-1",
		L2Mode:           ProjectL2AllowListed,
		AllowedL2Actions: []ActionKind{ActionNetworkPull, ActionCreateDraftPR},
		MaxCostUSDBudget: 10.0,
	}
	eng, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	// L0 and L1 inside worktree auto-allow.
	l0Dec, err := eng.Evaluate(ctx, ActionRequest{
		RequestID:    "req-l0",
		RunID:        "run-1",
		Action:       ActionReadFile,
		WorktreeRoot: wt,
		TargetPaths:  []string{"internal/app.go"},
		RequestedAt:  now,
	}, nil)
	if err != nil || l0Dec.Outcome != DecisionAllow || l0Dec.RequiredLevel != LevelL0 {
		t.Fatalf("L0 inside worktree should auto-allow, got dec=%+v err=%v", l0Dec, err)
	}

	l1Dec, err := eng.Evaluate(ctx, ActionRequest{
		RequestID:    "req-l1",
		RunID:        "run-1",
		Action:       ActionEditWorktreeFile,
		WorktreeRoot: wt,
		TargetPaths:  []string{"internal/app.go"},
		RequestedAt:  now,
	}, nil)
	if err != nil || l1Dec.Outcome != DecisionAllow || l1Dec.RequiredLevel != LevelL1 {
		t.Fatalf("L1 inside worktree should auto-allow, got dec=%+v err=%v", l1Dec, err)
	}

	// L2 allowlisted by project policy auto-allows within budget.
	l2AllowDec, err := eng.Evaluate(ctx, ActionRequest{
		RequestID:         "req-l2-allow",
		RunID:             "run-1",
		Action:            ActionCreateDraftPR,
		WorktreeRoot:      wt,
		CumulativeCostUSD: 2.0,
		EstimatedCostUSD:  1.0,
		RequestedAt:       now,
	}, nil)
	if err != nil || l2AllowDec.Outcome != DecisionAllow || l2AllowDec.ReasonCode != "project_policy_l2_allowed" {
		t.Fatalf("allowlisted L2 should allow, got dec=%+v err=%v", l2AllowDec, err)
	}

	// Non-allowlisted L2 requires human approval and queues PendingApproval.
	l2NeedDec, err := eng.EvaluateWithPreview(ctx, ActionRequest{
		RequestID:         "req-l2-push",
		RunID:             "run-1",
		StepID:            "step-push",
		Action:            ActionGitPushAutomationBranch,
		WorktreeRoot:      wt,
		PlanDigest:        "plan-v1",
		PlanMaxLevel:      LevelL2,
		CumulativeCostUSD: 2.0,
		EstimatedCostUSD:  0.5,
		RequestedAt:       now,
	}, nil, ApprovalPreview{
		Summary:        "Push automation branch",
		CommandPreview: "git push origin neowarp/auto/g1/t1",
	})
	if err != nil || l2NeedDec.Outcome != DecisionRequireApproval {
		t.Fatalf("non-allowlisted L2 must require approval, got dec=%+v err=%v", l2NeedDec, err)
	}

	// L3 ALWAYS requires explicit single-use human approval.
	l3Req := ActionRequest{
		RequestID:    "req-l3-merge",
		RunID:        "run-1",
		StepID:       "step-merge",
		Action:       ActionMergePR,
		WorktreeRoot: wt,
		PlanDigest:   "plan-v1",
		PlanMaxLevel: LevelL3,
		RequestedAt:  now,
	}
	l3Dec, err := eng.Evaluate(ctx, l3Req, nil)
	if err != nil || l3Dec.Outcome != DecisionRequireApproval || l3Dec.RequiredLevel != LevelL3 {
		t.Fatalf("L3 must require mandatory human approval, got dec=%+v err=%v", l3Dec, err)
	}

	// Approving L3 forces SingleUse=true even if caller passes SingleUse=false.
	l3Grant, err := eng.Approve("req-l3-merge", ApproveOptions{
		ApprovedBy: "reviewer-alice",
		SingleUse:  false,
	})
	if err != nil {
		t.Fatalf("Approve L3: %v", err)
	}
	if !l3Grant.SingleUse {
		t.Fatal("L3 approval grant MUST be forced SingleUse=true")
	}

	// First use of L3 grant succeeds and consumes the single-use grant.
	l3Use1, err := eng.Evaluate(ctx, l3Req, nil)
	if err != nil || l3Use1.Outcome != DecisionAllow || l3Use1.MatchedGrantID != l3Grant.GrantID {
		t.Fatalf("first L3 grant use should succeed, got dec=%+v err=%v", l3Use1, err)
	}
	// Second use of the same L3 action must require fresh approval.
	l3Req2 := l3Req
	l3Req2.RequestID = "req-l3-merge-2"
	l3Use2, err := eng.Evaluate(ctx, l3Req2, nil)
	if err != nil || l3Use2.Outcome != DecisionRequireApproval {
		t.Fatalf("second L3 execution must NOT reuse single-use grant, got dec=%+v err=%v", l3Use2, err)
	}

	// ProjectL2Deny hard-denies L2 actions.
	denyCfg := DefaultEngineConfig()
	denyCfg.Project.L2Mode = ProjectL2Deny
	denyEng, err := NewEngine(denyCfg)
	if err != nil {
		t.Fatalf("NewEngine deny: %v", err)
	}
	denyDec, err := denyEng.Evaluate(ctx, ActionRequest{
		RequestID:    "req-deny-l2",
		RunID:        "run-deny",
		Action:       ActionNetworkPull,
		WorktreeRoot: wt,
		RequestedAt:  now,
	}, nil)
	if err != nil || denyDec.Outcome != DecisionDeny {
		t.Fatalf("ProjectL2Deny must deny L2, got dec=%+v err=%v", denyDec, err)
	}
}

func TestEngineStrictGrantReuseInvalidationThreeConditions(t *testing.T) {
	now := time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)
	wt := `D:\dev\NeoWarp-go\.work\wt-reuse`
	ctx := context.Background()

	newEngineWithApprovedL2 := func(t *testing.T) (*Engine, ApprovalGrant) {
		t.Helper()
		cfg := DefaultEngineConfig()
		cfg.Now = func() time.Time { return now }
		eng, err := NewEngine(cfg)
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		initReq := ActionRequest{
			RequestID:         "req-init",
			RunID:             "run-reuse",
			StepID:            "step-1",
			Action:            ActionCreateDraftPR,
			WorktreeRoot:      wt,
			TargetPaths:       []string{"internal/a.go"},
			PlanDigest:        "plan-v1",
			PlanMaxLevel:      LevelL2,
			CumulativeCostUSD: 1.0,
			EstimatedCostUSD:  0.5,
			RequestedAt:       now,
		}
		dec, err := eng.Evaluate(ctx, initReq, nil)
		if err != nil || dec.Outcome != DecisionRequireApproval {
			t.Fatalf("initial L2 evaluate: dec=%+v err=%v", dec, err)
		}
		grant, err := eng.Approve("req-init", ApproveOptions{
			ApprovedBy:       "alice",
			MaxCostUSDBudget: 5.0,
		})
		if err != nil {
			t.Fatalf("Approve: %v", err)
		}
		// Verify baseline reuse succeeds.
		reuseReq := initReq
		reuseReq.RequestID = "req-reuse-ok"
		dec, err = eng.Evaluate(ctx, reuseReq, nil)
		if err != nil || dec.Outcome != DecisionAllow || dec.MatchedGrantID != grant.GrantID {
			t.Fatalf("baseline reuse should succeed, got dec=%+v err=%v", dec, err)
		}
		return eng, grant
	}

	t.Run("condition_1_plan_escalation_strictly_invalidates_cached_grant", func(t *testing.T) {
		eng, grant := newEngineWithApprovedL2(t)
		escReq := ActionRequest{
			RequestID:           "req-esc",
			RunID:               "run-reuse",
			Action:              ActionCreateDraftPR,
			WorktreeRoot:        wt,
			PlanDigest:          "plan-v2",
			PlanMaxLevel:        LevelL3,
			AddedHigherRiskStep: true,
			CumulativeCostUSD:   1.5,
			EstimatedCostUSD:    0.5,
			RequestedAt:         now,
		}
		dec, err := eng.Evaluate(ctx, escReq, nil)
		if err != nil || dec.Outcome != DecisionRequireApproval ||
			!slices.Contains(dec.InvalidationReasons, InvalidatePlanEscalation) {
			t.Fatalf("expected InvalidatePlanEscalation, got dec=%+v err=%v", dec, err)
		}
		if active := eng.ActiveGrants("run-reuse"); len(active) != 0 {
			t.Fatalf("cached grant %s must be evicted after plan escalation, active=%+v", grant.GrantID, active)
		}
		// Even a subsequent safe request MUST NOT reuse the invalidated grant.
		safeFollowup := ActionRequest{
			RequestID:         "req-after-esc",
			RunID:             "run-reuse",
			Action:            ActionCreateDraftPR,
			WorktreeRoot:      wt,
			PlanDigest:        "plan-v1",
			PlanMaxLevel:      LevelL2,
			CumulativeCostUSD: 1.5,
			EstimatedCostUSD:  0.2,
			RequestedAt:       now,
		}
		dec2, err := eng.Evaluate(ctx, safeFollowup, nil)
		if err != nil || dec2.Outcome != DecisionRequireApproval {
			t.Fatalf("invalidated grant must stay dead on follow-up, got dec=%+v err=%v", dec2, err)
		}
	})

	t.Run("condition_2_path_escape_denies_and_invalidates_cached_grant", func(t *testing.T) {
		eng, grant := newEngineWithApprovedL2(t)
		escReq := ActionRequest{
			RequestID:         "req-path-esc",
			RunID:             "run-reuse",
			Action:            ActionCreateDraftPR,
			WorktreeRoot:      wt,
			TargetPaths:       []string{`..\..\outside.txt`},
			PlanDigest:        "plan-v1",
			PlanMaxLevel:      LevelL2,
			CumulativeCostUSD: 1.5,
			EstimatedCostUSD:  0.2,
			RequestedAt:       now,
		}
		dec, err := eng.Evaluate(ctx, escReq, nil)
		if err != nil || dec.Outcome != DecisionDeny ||
			!slices.Contains(dec.InvalidationReasons, InvalidatePathEscapesWorktree) {
			t.Fatalf("path escape must hard-deny with InvalidatePathEscapesWorktree, got dec=%+v err=%v", dec, err)
		}
		if active := eng.ActiveGrants("run-reuse"); len(active) != 0 {
			t.Fatalf("cached grant %s must be invalidated after path escape, active=%+v", grant.GrantID, active)
		}
		inv := eng.InvalidatedGrants("run-reuse")
		if len(inv) == 0 || !slices.Contains(inv[0].Reasons, InvalidatePathEscapesWorktree) {
			t.Fatalf("expected invalidation record for path escape, got %+v", inv)
		}
	})

	t.Run("condition_3_budget_exceeded_and_non_finite_costs_fail_closed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			cum  float64
			est  float64
		}{
			{"over_threshold", 4.6, 0.5},
			{"nan_cost", math.NaN(), 0.1},
			{"pos_inf_cost", 1.0, math.Inf(1)},
			{"neg_inf_cost", math.Inf(-1), 0.1},
			{"negative_cost", -0.25, 0.1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				eng, grant := newEngineWithApprovedL2(t)
				req := ActionRequest{
					RequestID:         "req-budget-" + tc.name,
					RunID:             "run-reuse",
					Action:            ActionCreateDraftPR,
					WorktreeRoot:      wt,
					PlanDigest:        "plan-v1",
					PlanMaxLevel:      LevelL2,
					CumulativeCostUSD: tc.cum,
					EstimatedCostUSD:  tc.est,
					RequestedAt:       now,
				}
				dec, err := eng.Evaluate(ctx, req, nil)
				if err != nil || dec.Outcome != DecisionRequireApproval ||
					!slices.Contains(dec.InvalidationReasons, InvalidateBudgetExceeded) {
					t.Fatalf("case %s: expected InvalidateBudgetExceeded, got dec=%+v err=%v", tc.name, dec, err)
				}
				if active := eng.ActiveGrants("run-reuse"); len(active) != 0 {
					t.Fatalf("case %s: cached grant %s must be evicted, active=%+v", tc.name, grant.GrantID, active)
				}
			})
		}
	})
}

func TestEngineDenyRevokeAndAuditTrail(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	wt := `D:\dev\NeoWarp-go\.work\wt-audit`
	ctx := context.Background()

	cfg := DefaultEngineConfig()
	cfg.Now = func() time.Time { return now }
	eng, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	req1 := ActionRequest{
		RequestID:    "req-1",
		RunID:        "run-a",
		Action:       ActionCreateDraftPR,
		WorktreeRoot: wt,
		PlanDigest:   "p1",
		PlanMaxLevel: LevelL2,
		RequestedAt:  now,
	}
	req2 := ActionRequest{
		RequestID:    "req-2",
		RunID:        "run-a",
		Action:       ActionPostComment,
		WorktreeRoot: wt,
		PlanDigest:   "p1",
		PlanMaxLevel: LevelL2,
		RequestedAt:  now,
	}
	if _, err := eng.Evaluate(ctx, req1, nil); err != nil {
		t.Fatalf("Evaluate req1: %v", err)
	}
	if _, err := eng.Evaluate(ctx, req2, nil); err != nil {
		t.Fatalf("Evaluate req2: %v", err)
	}
	if len(eng.PendingApprovals()) != 2 {
		t.Fatalf("expected 2 pending approvals, got %d", len(eng.PendingApprovals()))
	}

	// Deny req-2.
	if err := eng.Deny("req-2", "bob", "not ready"); err != nil {
		t.Fatalf("Deny: %v", err)
	}
	got2, ok := eng.GetApproval("req-2")
	if !ok || got2.Status != ApprovalDenied || got2.DecidedBy != "bob" {
		t.Fatalf("unexpected denied approval state: %+v ok=%v", got2, ok)
	}

	// Approve req-1, then RevokeGrant and verify reuse is blocked.
	grant, err := eng.Approve("req-1", ApproveOptions{ApprovedBy: "alice"})
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := eng.RevokeGrant(grant.GrantID, "alice", "manual revoke"); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	if len(eng.ActiveGrants("run-a")) != 0 {
		t.Fatal("revoked grant must not appear in ActiveGrants")
	}
	req3 := req1
	req3.RequestID = "req-3"
	dec, err := eng.Evaluate(ctx, req3, &grant)
	if err != nil || dec.Outcome != DecisionRequireApproval ||
		!slices.Contains(dec.InvalidationReasons, InvalidateGrantRevoked) {
		t.Fatalf("explicitly passing revoked grant must fail closed, got dec=%+v err=%v", dec, err)
	}
	if len(eng.AuditLog()) < 5 {
		t.Fatalf("expected full audit log trail, got %d records", len(eng.AuditLog()))
	}
}

func TestEngineExplicitGrantReplayPreventionAndHumanBudgetOverride(t *testing.T) {
	now := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	wt := `D:\dev\NeoWarp-go\.work\wt-reg`
	ctx := context.Background()

	// Regression #2a: passing an unregistered SingleUse L3 grant directly to Evaluate
	// must track UsedCount durably and reject replay on a 2nd call, AND durably revoke
	// on invalidation.
	cfg := DefaultEngineConfig()
	cfg.Now = func() time.Time { return now }
	cfg.Project = ProjectPolicy{
		ProjectID:        "proj-budget",
		L2Mode:           ProjectL2RequireApproval,
		MaxCostUSDBudget: 5.0,
	}
	eng, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	extL3 := ApprovalGrant{
		GrantID:          "ext-l3-once",
		RunID:            "run-l3",
		ApprovedBy:       "alice",
		GrantedLevel:     LevelL3,
		WorktreeRoot:     wt,
		AllowedActions:   []ActionKind{ActionMergePR},
		PlanDigest:       "plan-1",
		PlanMaxLevel:     LevelL3,
		MaxCostUSDBudget: 5.0,
		IssuedAt:         now.Add(-time.Minute),
		ExpiresAt:        now.Add(10 * time.Minute),
		SingleUse:        true,
	}
	l3Req := ActionRequest{
		RequestID:    "req-ext-1",
		RunID:        "run-l3",
		Action:       ActionMergePR,
		WorktreeRoot: wt,
		PlanDigest:   "plan-1",
		PlanMaxLevel: LevelL3,
		RequestedAt:  now,
	}
	dec1, err := eng.Evaluate(ctx, l3Req, &extL3)
	if err != nil || dec1.Outcome != DecisionAllow || dec1.MatchedGrantID != extL3.GrantID {
		t.Fatalf("first use of explicit L3 grant should allow, got dec=%+v err=%v", dec1, err)
	}
	// Replay of the exact same SingleUse L3 grant MUST fail closed.
	l3Req2 := l3Req
	l3Req2.RequestID = "req-ext-2"
	dec2, err := eng.Evaluate(ctx, l3Req2, &extL3)
	if err != nil || dec2.Outcome != DecisionRequireApproval ||
		!slices.Contains(dec2.InvalidationReasons, InvalidateGrantSingleUseExhausted) {
		t.Fatalf("replay of explicit SingleUse L3 grant must be rejected, got dec=%+v err=%v", dec2, err)
	}

	// External L2 grant invalidated by plan escalation must stay revoked on subsequent replay.
	extL2 := ApprovalGrant{
		GrantID:          "ext-l2-inv",
		RunID:            "run-l2",
		ApprovedBy:       "alice",
		GrantedLevel:     LevelL2,
		WorktreeRoot:     wt,
		PlanDigest:       "plan-1",
		PlanMaxLevel:     LevelL2,
		MaxCostUSDBudget: 5.0,
		IssuedAt:         now.Add(-time.Minute),
		ExpiresAt:        now.Add(10 * time.Minute),
	}
	escReq := ActionRequest{
		RequestID:           "req-ext-esc",
		RunID:               "run-l2",
		Action:              ActionCreateDraftPR,
		WorktreeRoot:        wt,
		PlanDigest:          "plan-2",
		PlanMaxLevel:        LevelL3,
		AddedHigherRiskStep: true,
		RequestedAt:         now,
	}
	if dec, err := eng.Evaluate(ctx, escReq, &extL2); err != nil || dec.Outcome != DecisionRequireApproval {
		t.Fatalf("escalated explicit grant must require re-approval, got dec=%+v err=%v", dec, err)
	}
	safeReplay := ActionRequest{
		RequestID:    "req-ext-replay",
		RunID:        "run-l2",
		Action:       ActionCreateDraftPR,
		WorktreeRoot: wt,
		PlanDigest:   "plan-1",
		PlanMaxLevel: LevelL2,
		RequestedAt:  now,
	}
	if dec, err := eng.Evaluate(ctx, safeReplay, &extL2); err != nil ||
		dec.Outcome != DecisionRequireApproval ||
		!slices.Contains(dec.InvalidationReasons, InvalidateGrantRevoked) {
		t.Fatalf("replaying invalidated explicit grant must fail with InvalidateGrantRevoked, got dec=%+v err=%v", dec, err)
	}

	// Regression #2b: human-approved budget override (MaxCostUSDBudget=10.0 > Project 5.0)
	// must allow execution at $6.00 and still fail closed at $10.50 or NaN.
	overProjReq := ActionRequest{
		RequestID:         "req-over-proj",
		RunID:             "run-budget",
		Action:            ActionCreateDraftPR,
		WorktreeRoot:      wt,
		PlanDigest:        "plan-b1",
		PlanMaxLevel:      LevelL2,
		CumulativeCostUSD: 5.50,
		EstimatedCostUSD:  0.50,
		RequestedAt:       now,
	}
	decB1, err := eng.Evaluate(ctx, overProjReq, nil)
	if err != nil || decB1.Outcome != DecisionRequireApproval ||
		!slices.Contains(decB1.InvalidationReasons, InvalidateBudgetExceeded) {
		t.Fatalf("exceeding project $5 budget must require approval, got dec=%+v err=%v", decB1, err)
	}
	overrideGrant, err := eng.Approve("req-over-proj", ApproveOptions{
		ApprovedBy:       "finance-alice",
		MaxCostUSDBudget: 10.0,
	})
	if err != nil {
		t.Fatalf("Approve budget override: %v", err)
	}
	// Cached grant with $10 override allows $6.00!
	overProjReq2 := overProjReq
	overProjReq2.RequestID = "req-over-proj-2"
	decB2, err := eng.Evaluate(ctx, overProjReq2, nil)
	if err != nil || decB2.Outcome != DecisionAllow || decB2.MatchedGrantID != overrideGrant.GrantID {
		t.Fatalf("human-approved $10 budget override must allow $6.00, got dec=%+v err=%v", decB2, err)
	}
	// Exceeding the human-approved $10 ceiling ($10.50) invalidates the override grant.
	overOverrideReq := overProjReq
	overOverrideReq.RequestID = "req-over-10"
	overOverrideReq.CumulativeCostUSD = 9.80
	overOverrideReq.EstimatedCostUSD = 0.70
	decB3, err := eng.Evaluate(ctx, overOverrideReq, nil)
	if err != nil || decB3.Outcome != DecisionRequireApproval ||
		!slices.Contains(decB3.InvalidationReasons, InvalidateBudgetExceeded) {
		t.Fatalf("exceeding $10 override must invalidate grant, got dec=%+v err=%v", decB3, err)
	}
}
