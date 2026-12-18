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

	l3Use1, err := eng.Evaluate(ctx, l3Req, nil)
	if err != nil || l3Use1.Outcome != DecisionAllow || l3Use1.MatchedGrantID != l3Grant.GrantID {
		t.Fatalf("first L3 grant use should succeed, got dec=%+v err=%v", l3Use1, err)
	}
	l3Req2 := l3Req
	l3Req2.RequestID = "req-l3-merge-2"
	l3Use2, err := eng.Evaluate(ctx, l3Req2, nil)
	if err != nil || l3Use2.Outcome != DecisionRequireApproval {
		t.Fatalf("second L3 execution must NOT reuse single-use grant, got dec=%+v err=%v", l3Use2, err)
	}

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

	if err := eng.Deny("req-2", "bob", "not ready"); err != nil {
		t.Fatalf("Deny: %v", err)
	}
	got2, ok := eng.GetApproval("req-2")
	if !ok || got2.Status != ApprovalDenied || got2.DecidedBy != "bob" {
		t.Fatalf("unexpected denied approval state: %+v ok=%v", got2, ok)
	}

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
	l3Req2 := l3Req
	l3Req2.RequestID = "req-ext-2"
	dec2, err := eng.Evaluate(ctx, l3Req2, &extL3)
	if err != nil || dec2.Outcome != DecisionRequireApproval ||
		!slices.Contains(dec2.InvalidationReasons, InvalidateGrantSingleUseExhausted) {
		t.Fatalf("replay of explicit SingleUse L3 grant must be rejected, got dec=%+v err=%v", dec2, err)
	}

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
	overProjReq2 := overProjReq
	overProjReq2.RequestID = "req-over-proj-2"
	decB2, err := eng.Evaluate(ctx, overProjReq2, nil)
	if err != nil || decB2.Outcome != DecisionAllow || decB2.MatchedGrantID != overrideGrant.GrantID {
		t.Fatalf("human-approved $10 budget override must allow $6.00, got dec=%+v err=%v", decB2, err)
	}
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

func TestInitiatorGuardsAndFiveTierApprovalScopes(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	wt := `D:\dev\NeoWarp\.work\wt-bot`
	ctx := context.Background()

	if InitiatorKind("").Effective() != InitiatorPerson || InitiatorKind("").IsUnattended() {
		t.Fatal("empty InitiatorKind must default to person and not unattended")
	}
	for _, kind := range []InitiatorKind{
		InitiatorSchedule, InitiatorEvent, InitiatorHandoff, InitiatorLookAround, InitiatorMemoryTidy,
	} {
		if !kind.Valid() || !kind.IsUnattended() {
			t.Fatalf("initiator %q must be valid and unattended", kind)
		}
	}
	if InitiatorKind("bogus").Valid() {
		t.Fatal("unknown initiator must not be valid")
	}

	for _, scope := range []ApprovalScope{
		ApprovalScopeAllowOnce, ApprovalScopeAllowSession, ApprovalScopeAllowBot,
		ApprovalScopeDeny, ApprovalScopeHandled,
	} {
		if !scope.Valid() {
			t.Fatalf("scope %q must be valid", scope)
		}
	}

	baseGrant := ApprovalGrant{
		GrantID:      "g-scope",
		RunID:        "run-1",
		ApprovedBy:   "alice",
		GrantedLevel: LevelL3,
		WorktreeRoot: wt,
		PlanDigest:   "p1",
		PlanMaxLevel: LevelL3,
		IssuedAt:     now.Add(-time.Minute),
		ExpiresAt:    now.Add(10 * time.Minute),
		SingleUse:    true,
	}
	for _, badScope := range []ApprovalScope{
		ApprovalScopeAllowBot, ApprovalScopeAllowSession, ApprovalScopeDeny, ApprovalScopeHandled, ApprovalScope("unknown"),
	} {
		g := baseGrant
		g.Scope = badScope
		if !errors.Is(g.Validate(), ErrInvalidGrant) {
			t.Fatalf("L3 grant with scope %q must fail Validate(), got %v", badScope, g.Validate())
		}
	}
	onceNonSingle := baseGrant
	onceNonSingle.GrantedLevel = LevelL2
	onceNonSingle.Scope = ApprovalScopeAllowOnce
	onceNonSingle.SingleUse = false
	if !errors.Is(onceNonSingle.Validate(), ErrInvalidGrant) {
		t.Fatalf("allow_once grant with SingleUse=false must fail Validate()")
	}
	botMissingID := baseGrant
	botMissingID.GrantedLevel = LevelL2
	botMissingID.SingleUse = false
	botMissingID.Scope = ApprovalScopeAllowBot
	botMissingID.BotID = ""
	if !errors.Is(botMissingID.Validate(), ErrInvalidGrant) {
		t.Fatalf("allow_bot grant with empty BotID must fail Validate(), got %v", botMissingID.Validate())
	}

	cfg := DefaultEngineConfig()
	cfg.Now = func() time.Time { return now }
	cfg.Project = ProjectPolicy{
		L2Mode:           ProjectL2AllowListed,
		AllowedL2Actions: []ActionKind{ActionCreateDraftPR},
	}
	eng, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	tidyDec, err := eng.Evaluate(ctx, ActionRequest{
		RequestID:    "req-tidy-l0",
		RunID:        "run-tidy",
		Initiator:    InitiatorMemoryTidy,
		Action:       ActionReadFile,
		WorktreeRoot: wt,
		RequestedAt:  now,
	}, nil)
	if err != nil || tidyDec.Outcome != DecisionDeny || tidyDec.ReasonCode != "memory_tidy_tool_free" {
		t.Fatalf("MemoryTidy must deny even L0 with memory_tidy_tool_free, got dec=%+v err=%v", tidyDec, err)
	}

	lookL0, err := eng.Evaluate(ctx, ActionRequest{
		RequestID:    "req-look-l0",
		RunID:        "run-look",
		Initiator:    InitiatorLookAround,
		Action:       ActionReadFile,
		WorktreeRoot: wt,
		RequestedAt:  now,
	}, nil)
	if err != nil || lookL0.Outcome != DecisionAllow {
		t.Fatalf("LookAround L0 must allow, got dec=%+v err=%v", lookL0, err)
	}
	for _, act := range []ActionKind{ActionEditWorktreeFile, ActionCreateDraftPR, ActionMergePR} {
		dec, evalErr := eng.Evaluate(ctx, ActionRequest{
			RequestID:    "req-look-" + string(act),
			RunID:        "run-look",
			Initiator:    InitiatorLookAround,
			Action:       act,
			WorktreeRoot: wt,
			RequestedAt:  now,
		}, nil)
		if evalErr != nil || dec.Outcome != DecisionDeny || dec.ReasonCode != "look_around_read_only" {
			t.Fatalf("LookAround %q must deny with look_around_read_only, got dec=%+v err=%v", act, dec, evalErr)
		}
	}

	unscopedL3 := baseGrant
	unscopedL3.GrantID = "ext-unscoped-l3"
	unscopedL3.RunID = "run-unattended"
	unscopedL3.Scope = ApprovalScopeAllowOnce
	unscopedL3.AllowedActions = []ActionKind{ActionMergePR}

	for _, kind := range []InitiatorKind{InitiatorSchedule, InitiatorEvent, InitiatorHandoff} {
		reqID := "req-l3-" + string(kind)
		req := ActionRequest{
			RequestID:    reqID,
			RunID:        "run-unattended",
			Initiator:    kind,
			Action:       ActionMergePR,
			WorktreeRoot: wt,
			PlanDigest:   "p1",
			PlanMaxLevel: LevelL3,
			RequestedAt:  now,
		}
		dec, evalErr := eng.Evaluate(ctx, req, &unscopedL3)
		if evalErr != nil || dec.Outcome != DecisionRequireApproval || dec.ReasonCode != "unattended_l3_blocked" {
			t.Fatalf("unattended %q L3 must ignore unscoped grant, got dec=%+v err=%v", kind, dec, evalErr)
		}
		pending, ok := eng.GetApproval(reqID)
		if !ok || pending.Initiator != kind {
			t.Fatalf("expected pending approval with initiator %q, got %+v ok=%v", kind, pending, ok)
		}
		if _, appErr := eng.Approve(reqID, ApproveOptions{
			ApprovedBy: "alice",
			Scope:      ApprovalScopeAllowBot,
		}); !errors.Is(appErr, ErrInvalidGrant) {
			t.Fatalf("Approve L3 with allow_bot must fail with ErrInvalidGrant, got %v", appErr)
		}
		grant, appErr := eng.Approve(reqID, ApproveOptions{
			ApprovedBy: "alice",
			Scope:      ApprovalScopeAllowOnce,
		})
		if appErr != nil || !grant.SingleUse || grant.RequestID != reqID {
			t.Fatalf("Approve unattended L3 exact request failed: grant=%+v err=%v", grant, appErr)
		}
		otherReq := req
		otherReq.RequestID = reqID + "-other"
		if otherDec, oErr := eng.Evaluate(ctx, otherReq, nil); oErr != nil ||
			otherDec.Outcome != DecisionRequireApproval || otherDec.ReasonCode != "unattended_l3_blocked" {
			t.Fatalf("unattended L3 grant must not authorize another request, got dec=%+v err=%v", otherDec, oErr)
		}
		allowDec, aErr := eng.Evaluate(ctx, req, nil)
		if aErr != nil || allowDec.Outcome != DecisionAllow || allowDec.MatchedGrantID != grant.GrantID {
			t.Fatalf("exact single-use human approval for %q must allow once, got dec=%+v err=%v", kind, allowDec, aErr)
		}
		replayDec, rErr := eng.Evaluate(ctx, req, nil)
		if rErr != nil || replayDec.Outcome != DecisionRequireApproval || replayDec.ReasonCode != "unattended_l3_blocked" {
			t.Fatalf("replaying consumed unattended L3 grant must block, got dec=%+v err=%v", replayDec, rErr)
		}
	}

	denyCfg := DefaultEngineConfig()
	denyCfg.Now = func() time.Time { return now }
	denyCfg.Policy.DenyUnattendedL3 = true
	denyEng, err := NewEngine(denyCfg)
	if err != nil {
		t.Fatalf("NewEngine DenyUnattendedL3: %v", err)
	}
	exactL3Grant := unscopedL3
	exactL3Grant.RequestID = "req-hard-deny-l3"
	hardDec, err := denyEng.Evaluate(ctx, ActionRequest{
		RequestID:    "req-hard-deny-l3",
		RunID:        "run-unattended",
		Initiator:    InitiatorSchedule,
		Action:       ActionMergePR,
		WorktreeRoot: wt,
		PlanDigest:   "p1",
		PlanMaxLevel: LevelL3,
		RequestedAt:  now,
	}, &exactL3Grant)
	if err != nil || hardDec.Outcome != DecisionDeny || hardDec.ReasonCode != "unattended_l3_blocked" {
		t.Fatalf("DenyUnattendedL3 must hard-deny even with grant, got dec=%+v err=%v", hardDec, err)
	}

	botReq1 := ActionRequest{
		RequestID:    "req-bot-l2-1",
		RunID:        "run-bot-1",
		BotID:        "bot-ops",
		Initiator:    InitiatorSchedule,
		Action:       ActionGitPushAutomationBranch,
		WorktreeRoot: wt,
		PlanDigest:   "p1",
		PlanMaxLevel: LevelL2,
		RequestedAt:  now,
	}
	if dec, eErr := eng.Evaluate(ctx, botReq1, nil); eErr != nil || dec.Outcome != DecisionRequireApproval {
		t.Fatalf("initial L2 push should require approval, got dec=%+v err=%v", dec, eErr)
	}
	noBotReq := botReq1
	noBotReq.RequestID = "req-nobot-l2"
	noBotReq.BotID = ""
	if dec, eErr := eng.Evaluate(ctx, noBotReq, nil); eErr != nil || dec.Outcome != DecisionRequireApproval {
		t.Fatalf("initial L2 push without botID should require approval, got dec=%+v err=%v", dec, eErr)
	}
	if _, appErr := eng.Approve("req-nobot-l2", ApproveOptions{
		ApprovedBy: "alice",
		Scope:      ApprovalScopeAllowBot,
	}); !errors.Is(appErr, ErrInvalidGrant) {
		t.Fatalf("Approve allow_bot without BotID must fail with ErrInvalidGrant, got %v", appErr)
	}
	botGrant, err := eng.Approve("req-bot-l2-1", ApproveOptions{
		ApprovedBy: "alice",
		Scope:      ApprovalScopeAllowBot,
	})
	if err != nil || botGrant.Scope != ApprovalScopeAllowBot || botGrant.BotID != "bot-ops" {
		t.Fatalf("Approve allow_bot failed: grant=%+v err=%v", botGrant, err)
	}
	botReq2 := botReq1
	botReq2.RequestID = "req-bot-l2-2"
	botReq2.RunID = "run-bot-2"
	if dec, eErr := eng.Evaluate(ctx, botReq2, nil); eErr != nil || dec.Outcome != DecisionAllow || dec.MatchedGrantID != botGrant.GrantID {
		t.Fatalf("allow_bot grant must apply across runs for same bot, got dec=%+v err=%v", dec, eErr)
	}
	otherBotReq := botReq2
	otherBotReq.RequestID = "req-bot-other"
	otherBotReq.BotID = "bot-other"
	if dec, eErr := eng.Evaluate(ctx, otherBotReq, nil); eErr != nil || dec.Outcome != DecisionRequireApproval {
		t.Fatalf("allow_bot grant must not apply to another bot, got dec=%+v err=%v", dec, eErr)
	}
	if err := eng.MarkHandled("req-bot-other", "alice", "merged manually"); err != nil {
		t.Fatalf("MarkHandled: %v", err)
	}
	handledRec, ok := eng.GetApproval("req-bot-other")
	if !ok || handledRec.Status != ApprovalHandled || handledRec.DecisionScope != ApprovalScopeHandled {
		t.Fatalf("unexpected handled approval state: %+v ok=%v", handledRec, ok)
	}

	foundInitiatorAudit := false
	for _, rec := range eng.AuditLog() {
		if rec.RequestID == "req-tidy-l0" && rec.Initiator == InitiatorMemoryTidy {
			foundInitiatorAudit = true
			break
		}
	}
	if !foundInitiatorAudit {
		t.Fatal("expected AuditLog to carry Initiator on evaluated records")
	}
}

func TestEngineApproveL2InL3PlanAndTerminalDecisionNoResurrection(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wt := `D:\dev\NeoWarp\.work\wt-policy-reg`
	ctx := context.Background()

	cfg := DefaultEngineConfig()
	cfg.Now = func() time.Time { return now }
	eng, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	l2InL3 := ActionRequest{
		RequestID:    "req-l2-in-l3",
		RunID:        "run-plan-l3",
		StepID:       "step-push",
		Action:       ActionGitPushAutomationBranch,
		WorktreeRoot: wt,
		PlanDigest:   "plan-l3",
		PlanMaxLevel: LevelL3,
		RequestedAt:  now,
	}
	dec, err := eng.Evaluate(ctx, l2InL3, nil)
	if err != nil || dec.Outcome != DecisionRequireApproval {
		t.Fatalf("initial L2 in L3 plan = (%+v, %v), want require_approval", dec, err)
	}
	grant, err := eng.Approve(l2InL3.RequestID, ApproveOptions{
		ApprovedBy: "reviewer",
		Scope:      ApprovalScopeAllowOnce,
	})
	if err != nil || grant.GrantedLevel != LevelL2 || grant.PlanMaxLevel != LevelL3 {
		t.Fatalf("Approve L2 in L3 plan = (%+v, %v)", grant, err)
	}
	reeval, err := eng.Evaluate(ctx, l2InL3, nil)
	if err != nil || reeval.Outcome != DecisionAllow || reeval.MatchedGrantID != grant.GrantID {
		t.Fatalf("re-eval freshly approved L2 in L3 plan = (%+v, %v), want allow", reeval, err)
	}

	l2SessionReq := l2InL3
	l2SessionReq.RequestID = "req-l2-sess"
	if _, err := eng.Evaluate(ctx, l2SessionReq, nil); err != nil {
		t.Fatalf("Evaluate l2SessionReq: %v", err)
	}
	sessGrant, err := eng.Approve(l2SessionReq.RequestID, ApproveOptions{
		ApprovedBy: "reviewer",
		Scope:      ApprovalScopeAllowSession,
	})
	if err != nil {
		t.Fatalf("Approve session L2 in L3 plan: %v", err)
	}
	l3Action := l2InL3
	l3Action.RequestID = "req-l3-blocked"
	l3Action.Action = ActionMergePR
	l3Dec, err := eng.Evaluate(ctx, l3Action, &sessGrant)
	if err != nil || l3Dec.Outcome != DecisionRequireApproval {
		t.Fatalf("L2 grant must still reject L3 action, got (%+v, %v)", l3Dec, err)
	}

	terminalCases := []struct {
		reqID      string
		resolve    func(id string) error
		wantStatus ApprovalStatus
	}{
		{
			reqID: "req-term-denied",
			resolve: func(id string) error {
				return eng.Deny(id, "reviewer", "no")
			},
			wantStatus: ApprovalDenied,
		},
		{
			reqID: "req-term-handled",
			resolve: func(id string) error {
				return eng.MarkHandled(id, "reviewer", "done")
			},
			wantStatus: ApprovalHandled,
		},
	}
	for _, tc := range terminalCases {
		req := ActionRequest{
			RequestID:    tc.reqID,
			RunID:        "run-term",
			Initiator:    InitiatorSchedule,
			Action:       ActionGitPushAutomationBranch,
			WorktreeRoot: wt,
			PlanDigest:   "plan-term",
			PlanMaxLevel: LevelL2,
			RequestedAt:  now,
		}
		if dec, err := eng.Evaluate(ctx, req, nil); err != nil || dec.Outcome != DecisionRequireApproval {
			t.Fatalf("Evaluate %s = (%+v, %v), want require_approval", tc.reqID, dec, err)
		}
		if err := tc.resolve(tc.reqID); err != nil {
			t.Fatalf("resolve %s: %v", tc.reqID, err)
		}
		dec2, err := eng.Evaluate(ctx, req, nil)
		if err != nil || dec2.Outcome != DecisionDeny {
			t.Fatalf("re-eval %s = (%+v, %v), want deny", tc.reqID, dec2, err)
		}
		rec, ok := eng.GetApproval(tc.reqID)
		if !ok || rec.Status != tc.wantStatus {
			t.Fatalf("GetApproval(%s) = (%+v, %v), want status %s", tc.reqID, rec, ok, tc.wantStatus)
		}
		for _, p := range eng.PendingApprovals() {
			if p.RequestID == tc.reqID {
				t.Fatalf("terminal request %s was resurrected into PendingApprovals", tc.reqID)
			}
		}
	}
}
