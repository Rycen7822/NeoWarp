package policy

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"
)

func TestPermissionLevelsAndRequiredLevel(t *testing.T) {
	cases := []struct {
		action ActionKind
		want   Level
	}{
		{ActionReadFile, LevelL0},
		{ActionGitInspect, LevelL0},
		{ActionEditWorktreeFile, LevelL1},
		{ActionRunLocalTest, LevelL1},
		{ActionNetworkPull, LevelL2},
		{ActionGitPushAutomationBranch, LevelL2},
		{ActionCreateDraftPR, LevelL2},
		{ActionMergePR, LevelL3},
		{ActionPushDefaultBranch, LevelL3},
		{ActionForcePush, LevelL3},
		{ActionDeleteBranch, LevelL3},
		{ActionDeleteExternalAsset, LevelL3},
		{ActionPaidExternalCall, LevelL3},
	}
	for _, tc := range cases {
		got, err := RequiredLevel(tc.action)
		if err != nil {
			t.Fatalf("RequiredLevel(%q) unexpected error: %v", tc.action, err)
		}
		if got != tc.want {
			t.Errorf("RequiredLevel(%q) = %s, want %s", tc.action, got, tc.want)
		}
	}

	// Unknown action must fail closed to LevelL3.
	lvl, err := RequiredLevel(ActionKind("unregistered_action"))
	if !errors.Is(err, ErrUnknownAction) || lvl != LevelL3 {
		t.Fatalf("unknown action must fail closed to L3, got (%s, %v)", lvl, err)
	}

	if !LevelL3.RequiresExplicitApproval() || LevelL2.RequiresExplicitApproval() {
		t.Fatal("only L3 should report RequiresExplicitApproval=true")
	}
	if !LevelL2.Exceeds(LevelL1) || LevelL1.Exceeds(LevelL2) {
		t.Fatal("Level.Exceeds ordering mismatch")
	}
}

func TestApprovalGrantReuseInvalidationThreeMandatoryConditions(t *testing.T) {
	now := time.Now().UTC()
	worktree := `D:\dev\NeoWarp-go\.work\wt-1`

	grant := ApprovalGrant{
		GrantID:          "grant-1",
		RunID:            "run-1",
		ApprovedBy:       "alice",
		GrantedLevel:     LevelL2,
		WorktreeRoot:     worktree,
		PlanDigest:       "plan-v1",
		PlanMaxLevel:     LevelL2,
		MaxCostUSDBudget: 5.00,
		IssuedAt:         now.Add(-time.Minute),
		ExpiresAt:        now.Add(10 * time.Minute),
	}
	if err := grant.Validate(); err != nil {
		t.Fatalf("valid grant failed: %v", err)
	}

	baseReq := ActionRequest{
		RequestID:         "req-1",
		RunID:             "run-1",
		StepID:            "step-1",
		Action:            ActionCreateDraftPR,
		WorktreeRoot:      worktree,
		TargetPaths:       []string{`internal/app/main.go`},
		PlanDigest:        "plan-v1",
		PlanMaxLevel:      LevelL2,
		CumulativeCostUSD: 2.00,
		EstimatedCostUSD:  0.50,
		RequestedAt:       now,
	}

	// Baseline: valid grant is reused cleanly.
	cfg := DefaultPolicyConfig()
	dec, err := EvaluateAction(cfg, baseReq, &grant, now)
	if err != nil || dec.Outcome != DecisionAllow || dec.MatchedGrantID != grant.GrantID {
		t.Fatalf("expected valid grant reuse allow, got dec=%+v err=%v", dec, err)
	}

	// Mandatory condition #1: plan change adding a higher-risk step invalidates grant.
	escalated := baseReq
	escalated.PlanDigest = "plan-v2"
	escalated.PlanMaxLevel = LevelL3
	escalated.AddedHigherRiskStep = true
	valid, reasons := CheckGrantReuse(grant, escalated, now)
	if valid || !slices.Contains(reasons, InvalidationReason(InvalidatePlanEscalation)) {
		t.Fatalf("expected InvalidatePlanEscalation, got valid=%v reasons=%v", valid, reasons)
	}
	dec, err = EvaluateAction(cfg, escalated, &grant, now)
	if err != nil || dec.Outcome != DecisionRequireApproval || !slices.Contains(dec.InvalidationReasons, InvalidatePlanEscalation) {
		t.Fatalf("expected re-approval on plan escalation, got dec=%+v err=%v", dec, err)
	}

	// Mandatory condition #2: path escaping worktree root invalidates grant AND denies action.
	escaped := baseReq
	escaped.TargetPaths = []string{`..\..\outside.txt`}
	valid, reasons = CheckGrantReuse(grant, escaped, now)
	if valid || !slices.Contains(reasons, InvalidatePathEscapesWorktree) {
		t.Fatalf("expected InvalidatePathEscapesWorktree, got valid=%v reasons=%v", valid, reasons)
	}
	dec, err = EvaluateAction(cfg, escaped, &grant, now)
	if err != nil || dec.Outcome != DecisionDeny {
		t.Fatalf("path escape must be hard-denied, got dec=%+v err=%v", dec, err)
	}

	// Mandatory condition #3: budget threshold exceeded invalidates grant.
	overBudget := baseReq
	overBudget.CumulativeCostUSD = 4.80
	overBudget.EstimatedCostUSD = 0.50
	valid, reasons = CheckGrantReuse(grant, overBudget, now)
	if valid || !slices.Contains(reasons, InvalidateBudgetExceeded) {
		t.Fatalf("expected InvalidateBudgetExceeded, got valid=%v reasons=%v", valid, reasons)
	}
	dec, err = EvaluateAction(cfg, overBudget, &grant, now)
	if err != nil || dec.Outcome != DecisionRequireApproval || !slices.Contains(dec.InvalidationReasons, InvalidateBudgetExceeded) {
		t.Fatalf("expected re-approval on budget breach, got dec=%+v err=%v", dec, err)
	}

	// L3 grants must always be SingleUse.
	badL3Grant := grant
	badL3Grant.GrantedLevel = LevelL3
	badL3Grant.SingleUse = false
	if !errors.Is(badL3Grant.Validate(), ErrInvalidGrant) {
		t.Fatalf("multi-use L3 grant must be rejected, got %v", badL3Grant.Validate())
	}
}

func TestWorktreePathAndGitMetadataAdversarialGuards(t *testing.T) {
	unixRoot := "/workspace/wt-alpha"
	winRoot := `D:\dev\wt-alpha`

	allowedPaths := []struct {
		root, target string
	}{
		{unixRoot, "internal/service.go"},
		{unixRoot, "/workspace/wt-alpha/README.md"},
		{unixRoot, "a/b/../c.go"},
		{winRoot, `internal\service.go`},
		{winRoot, `D:\dev\wt-alpha\pkg\file.go`},
		{winRoot, `d:/dev/WT-ALPHA/pkg/file.go`},
	}
	for _, tc := range allowedPaths {
		if err := ValidateProtectedGitPath(tc.root, tc.target); err != nil {
			t.Errorf("expected allowed path (%q, %q), got %v", tc.root, tc.target, err)
		}
	}

	escapeCases := []struct {
		root, target string
	}{
		{unixRoot, "../wt-beta/file.go"},
		{unixRoot, "/workspace/wt-alpha2/file.go"},
		{unixRoot, "/etc/passwd"},
		{unixRoot, "a/../../outside.go"},
		{unixRoot, "file.go\x00.txt"},
		{winRoot, `..\wt-beta\file.go`},
		{winRoot, `D:\dev\wt-alpha2\file.go`},
		{winRoot, `C:\Windows\System32\drivers\etc\hosts`},
		{winRoot, `D:relative-drive-trap.txt`},
		{winRoot, `\\attacker\share\payload.exe`},
		{winRoot, `file.txt:ads-stream`},
	}
	for _, tc := range escapeCases {
		if err := ValidateWorktreePath(tc.root, tc.target); !errors.Is(err, ErrPathEscapesWorktree) {
			t.Errorf("expected ErrPathEscapesWorktree for (%q, %q), got %v", tc.root, tc.target, err)
		}
	}

	gitBlockCases := []struct {
		root, target string
		want         error
	}{
		{unixRoot, ".git/hooks/pre-commit", ErrForbiddenGitHooksPath},
		{unixRoot, ".GIT/HOOKS/post-checkout", ErrForbiddenGitHooksPath},
		{unixRoot, "sub/.git/hooks/pre-push", ErrForbiddenGitHooksPath},
		{winRoot, `.git\hooks\pre-commit`, ErrForbiddenGitHooksPath},
		{winRoot, `.git.\hooks.\pre-commit`, ErrForbiddenGitHooksPath},
		{unixRoot, ".git/config", ErrForbiddenGitConfigPath},
		{unixRoot, ".git/CONFIG", ErrForbiddenGitConfigPath},
		{unixRoot, "a/../.git/config.worktree", ErrForbiddenGitConfigPath},
		{winRoot, `.git\config.`, ErrForbiddenGitConfigPath},
		{unixRoot, ".git", ErrForbiddenGitMetadataPath},
		{winRoot, `.git `, ErrForbiddenGitMetadataPath},
	}
	for _, tc := range gitBlockCases {
		if err := ValidateProtectedGitPath(tc.root, tc.target); !errors.Is(err, tc.want) {
			t.Errorf("ValidateProtectedGitPath(%q, %q) = %v, want %v", tc.root, tc.target, err, tc.want)
		}
	}
}

func TestGitWorktreeGuardPushAndBranchRules(t *testing.T) {
	cfg := DefaultGitWorktreeGuardConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default guard config invalid: %v", err)
	}

	wt := "/repo/worktrees/task-1"

	// Allowed push to controlled automation branch.
	okPush := GitOpSpec{
		Kind:         GitOpPush,
		WorktreeRoot: wt,
		TargetBranch: "neowarp/task-1-fix",
		Remote:       "origin",
	}
	if err := ValidateGitOp(cfg, okPush); err != nil {
		t.Fatalf("valid automation branch push rejected: %v", err)
	}

	// Blocked: force push via struct flag, CLI arg, or +refspec.
	forceSpecs := []GitOpSpec{
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "neowarp/a", Force: true},
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "neowarp/a", ForceWithLease: true},
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "neowarp/a", RawArgs: []string{"--force"}},
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "neowarp/a", RawArgs: []string{"-f"}},
		{Kind: GitOpPush, WorktreeRoot: wt, Refspecs: []string{"+HEAD:neowarp/a"}},
		{Kind: GitOpPush, WorktreeRoot: wt, RawArgs: []string{"+HEAD:neowarp/a"}},
	}
	for i, op := range forceSpecs {
		if err := ValidateGitOp(cfg, op); !errors.Is(err, ErrForcePushBlocked) {
			t.Errorf("force case %d: expected ErrForcePushBlocked, got %v", i, err)
		}
	}

	// Blocked: direct push or delete to default/protected branches.
	protectedSpecs := []GitOpSpec{
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "main"},
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "refs/heads/main"},
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "MAIN"},
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "master"},
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "release/v1.2"},
		{Kind: GitOpPush, WorktreeRoot: wt, Refspecs: []string{"HEAD:main"}},
		{Kind: GitOpPush, WorktreeRoot: wt, Refspecs: []string{":main"}},
		{Kind: GitOpPush, WorktreeRoot: wt, RawArgs: []string{"HEAD:refs/heads/main"}},
		{Kind: GitOpDeleteBranch, WorktreeRoot: wt, TargetBranch: "main"},
	}
	for i, op := range protectedSpecs {
		if err := ValidateGitOp(cfg, op); !errors.Is(err, ErrProtectedBranchPushBlocked) {
			t.Errorf("protected branch case %d: expected ErrProtectedBranchPushBlocked, got %v", i, err)
		}
	}

	// Blocked: non-prefixed automation branch push or create.
	noPrefix := GitOpSpec{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "feature/uncontrolled"}
	if err := ValidateGitOp(cfg, noPrefix); !errors.Is(err, ErrBranchPrefixRequired) {
		t.Fatalf("expected ErrBranchPrefixRequired, got %v", err)
	}
	barePrefix := GitOpSpec{Kind: GitOpCreateBranch, WorktreeRoot: wt, TargetBranch: "neowarp/"}
	if err := ValidateGitOp(cfg, barePrefix); !errors.Is(err, ErrInvalidBranchName) {
		t.Fatalf("expected ErrInvalidBranchName for trailing slash, got %v", err)
	}

	// Blocked: dangerous -c core.hooksPath CLI override.
	hooksOverride := GitOpSpec{
		Kind:         GitOpCommit,
		WorktreeRoot: wt,
		RawArgs:      []string{"-c", "core.hooksPath=/tmp/evil-hooks", "commit", "-m", "hi"},
	}
	if err := ValidateGitOp(cfg, hooksOverride); !errors.Is(err, ErrForbiddenGitConfigOverride) {
		t.Fatalf("expected ErrForbiddenGitConfigOverride, got %v", err)
	}

	// Symlink-resolved RealTargetPaths escaping into .git/hooks must be blocked.
	symlinkAttack := GitOpSpec{
		Kind:            GitOpEditFile,
		WorktreeRoot:    wt,
		TargetPaths:     []string{"innocent-link.sh"},
		RealTargetPaths: []string{wt + "/.git/hooks/pre-commit"},
	}
	if err := ValidateGitOp(cfg, symlinkAttack); !errors.Is(err, ErrForbiddenGitHooksPath) {
		t.Fatalf("expected ErrForbiddenGitHooksPath via RealTargetPaths, got %v", err)
	}
}

func TestSecurityAuditRegressionsPolicy(t *testing.T) {
	now := time.Now().UTC()
	cfg := DefaultPolicyConfig()

	// Regression #1: uncleaned worktreeRoot with "." must not slice off ".git" segment.
	if err := ValidateProtectedGitPath("/workspace/./wt", ".git/hooks/pre-commit"); !errors.Is(err, ErrForbiddenGitHooksPath) {
		t.Fatalf("uncleaned worktreeRoot bypassed .git/hooks guard: got %v", err)
	}
	if err := ValidateProtectedGitPath("/workspace/a/../wt", ".git/config"); !errors.Is(err, ErrForbiddenGitConfigPath) {
		t.Fatalf("uncleaned worktreeRoot bypassed .git/config guard: got %v", err)
	}

	// Regression #2: relative req.WorktreeRoot (even with empty TargetPaths) and
	// req.GitOp.WorktreeRoot escaping req.WorktreeRoot must be denied.
	relRootReq := ActionRequest{
		RequestID:    "req-rel",
		RunID:        "run-1",
		Action:       ActionRunLocalTest,
		WorktreeRoot: "relative/wt",
		RequestedAt:  now,
	}
	dec, err := EvaluateAction(cfg, relRootReq, nil, now)
	if err != nil || dec.Outcome != DecisionDeny {
		t.Fatalf("relative req.WorktreeRoot must be denied, got dec=%+v err=%v", dec, err)
	}
	escapedGitOpReq := ActionRequest{
		RequestID:    "req-escape-gitop",
		RunID:        "run-1",
		Action:       ActionEditWorktreeFile,
		WorktreeRoot: "/repo/wt-1",
		GitOp: &GitOpSpec{
			Kind:         GitOpEditFile,
			WorktreeRoot: "/etc",
			TargetPaths:  []string{"passwd"},
		},
		RequestedAt: now,
	}
	dec, err = EvaluateAction(cfg, escapedGitOpReq, nil, now)
	if err != nil || dec.Outcome != DecisionDeny {
		t.Fatalf("GitOp escaping req.WorktreeRoot must be denied, got dec=%+v err=%v", dec, err)
	}

	// Regression #3: same PlanDigest with AddedHigherRiskStep=true, invalid PlanMaxLevel,
	// NaN/Inf/negative costs must all fail closed.
	grant := ApprovalGrant{
		GrantID:          "g-1",
		RunID:            "run-1",
		ApprovedBy:       "alice",
		GrantedLevel:     LevelL2,
		WorktreeRoot:     "/repo/wt-1",
		PlanDigest:       "digest-same",
		PlanMaxLevel:     LevelL2,
		MaxCostUSDBudget: 5.0,
		IssuedAt:         now.Add(-time.Minute),
		ExpiresAt:        now.Add(10 * time.Minute),
	}
	sameDigestEsc := ActionRequest{
		RequestID:           "r-1",
		RunID:               "run-1",
		Action:              ActionCreateDraftPR,
		WorktreeRoot:        "/repo/wt-1",
		PlanDigest:          "digest-same",
		PlanMaxLevel:        LevelL2,
		AddedHigherRiskStep: true,
		RequestedAt:         now,
	}
	if valid, reasons := CheckGrantReuse(grant, sameDigestEsc, now); valid || !slices.Contains(reasons, InvalidatePlanEscalation) {
		t.Fatalf("AddedHigherRiskStep with same PlanDigest must invalidate, got valid=%v reasons=%v", valid, reasons)
	}
	invalidLvlReq := sameDigestEsc
	invalidLvlReq.AddedHigherRiskStep = false
	invalidLvlReq.PlanMaxLevel = Level("L99")
	if valid, reasons := CheckGrantReuse(grant, invalidLvlReq, now); valid || !slices.Contains(reasons, InvalidatePlanEscalation) {
		t.Fatalf("invalid non-empty PlanMaxLevel must invalidate, got valid=%v reasons=%v", valid, reasons)
	}
	for _, badBudget := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -1} {
		g := grant
		g.MaxCostUSDBudget = badBudget
		if !errors.Is(g.Validate(), ErrInvalidGrant) {
			t.Fatalf("invalid MaxCostUSDBudget %v must fail grant validation", badBudget)
		}
	}
	for _, badCost := range []float64{math.NaN(), math.Inf(1), -0.5} {
		r := sameDigestEsc
		r.AddedHigherRiskStep = false
		r.CumulativeCostUSD = badCost
		if valid, reasons := CheckGrantReuse(grant, r, now); valid || !slices.Contains(reasons, InvalidateBudgetExceeded) {
			t.Fatalf("non-finite/negative CumulativeCostUSD %v must fail closed, got valid=%v reasons=%v", badCost, valid, reasons)
		}
	}

	// Regression #4: ValidateGitOp bypasses.
	gcfg := DefaultGitWorktreeGuardConfig()
	wt := "/repo/wt-1"
	upperDel := GitOpSpec{Kind: GitOpDeleteBranch, WorktreeRoot: wt, TargetBranch: "REFS/HEADS/main"}
	if err := ValidateGitOp(gcfg, upperDel); !errors.Is(err, ErrProtectedBranchPushBlocked) {
		t.Fatalf("REFS/HEADS/main delete must be blocked, got %v", err)
	}
	mixedMerge := GitOpSpec{Kind: GitOpMerge, WorktreeRoot: wt, TargetBranch: "Refs/Heads/main"}
	if err := ValidateGitOp(gcfg, mixedMerge); !errors.Is(err, ErrProtectedBranchPushBlocked) {
		t.Fatalf("Refs/Heads/main merge must be blocked, got %v", err)
	}
	for i, op := range []GitOpSpec{
		{Kind: GitOpPush, WorktreeRoot: wt, RawArgs: []string{"origin", "main"}},
		{Kind: GitOpPush, WorktreeRoot: wt, RawArgs: []string{"--delete", "origin", "main"}},
		{Kind: GitOpPush, WorktreeRoot: wt, RawArgs: []string{"--all"}},
		{Kind: GitOpPush, WorktreeRoot: wt, RawArgs: []string{"--mirror"}},
	} {
		if err := ValidateGitOp(gcfg, op); !errors.Is(err, ErrProtectedBranchPushBlocked) {
			t.Errorf("protected push regression %d: expected ErrProtectedBranchPushBlocked, got %v", i, err)
		}
	}
	for i, op := range []GitOpSpec{
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "neowarp/a", RawArgs: []string{"-fu"}},
		{Kind: GitOpPush, WorktreeRoot: wt, TargetBranch: "neowarp/a", RawArgs: []string{"-vf"}},
		{Kind: GitOpPush, WorktreeRoot: wt, RawArgs: []string{"origin", "--", "+HEAD:neowarp/a"}},
	} {
		if err := ValidateGitOp(gcfg, op); !errors.Is(err, ErrForcePushBlocked) {
			t.Errorf("force push regression %d: expected ErrForcePushBlocked, got %v", i, err)
		}
	}
	// Non-push commit message starting with "+" must NOT false-positive as force push.
	if err := ValidateGitOp(gcfg, GitOpSpec{Kind: GitOpCommit, WorktreeRoot: wt, RawArgs: []string{"commit", "-m", "+1 fix"}}); err != nil {
		t.Fatalf("commit message starting with '+' must not be blocked as force push, got %v", err)
	}
	// Worktree-escaping flags and dangerous config overrides.
	for i, args := range [][]string{
		{"-C", "/etc", "status"},
		{"--git-dir=/tmp/evil.git", "status"},
		{"--work-tree=/etc", "status"},
	} {
		if err := ValidateGitOp(gcfg, GitOpSpec{Kind: GitOpRead, WorktreeRoot: wt, RawArgs: args}); !errors.Is(err, ErrPathEscapesWorktree) {
			t.Errorf("escaping git flag %d (%v): expected ErrPathEscapesWorktree, got %v", i, args, err)
		}
	}
	for i, args := range [][]string{
		{"--config-env=core.hooksPath=EVIL_VAR", "commit"},
		{"--exec-path=/tmp/evil", "status"},
		{"-c", "include.path=/tmp/evil.cfg", "status"},
		{"-c", "includeIf.gitdir:/.path=/tmp/evil.cfg", "status"},
		{"-c", "core.worktree=/etc", "status"},
		{"-c", "core.askPass=/tmp/evil.sh", "fetch"},
		{"-c", "protocol.ext.allow=always", "fetch"},
		{"-c", "merge.evil.driver=/tmp/pwn.sh", "merge"},
	} {
		if err := ValidateGitOp(gcfg, GitOpSpec{Kind: GitOpFetch, WorktreeRoot: wt, RawArgs: args}); !errors.Is(err, ErrForbiddenGitConfigOverride) {
			t.Errorf("dangerous git config %d (%v): expected ErrForbiddenGitConfigOverride, got %v", i, args, err)
		}
	}
}
