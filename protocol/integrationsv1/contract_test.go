package integrationsv1

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	testSHA1A  = "0123456789abcdef0123456789abcdef01234567"
	testSHA1B  = "fedcba9876543210fedcba9876543210fedcba98"
	testSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestIsValidCommitSHA(t *testing.T) {
	valid := []string{testSHA1A, testSHA1B, testSHA256}
	for _, sha := range valid {
		if !IsValidCommitSHA(sha) {
			t.Errorf("expected valid commit SHA %q", sha)
		}
	}
	invalid := []string{
		"",
		"HEAD",
		"main",
		testSHA1A[:7],
		strings.ToUpper(testSHA1A),
		testSHA1A[:39] + "g",
		testSHA1A + "0",
		" " + testSHA1A,
	}
	for _, sha := range invalid {
		if IsValidCommitSHA(sha) {
			t.Errorf("expected invalid commit SHA %q", sha)
		}
	}
}

func TestExternalEntityAndGitHubSHABinding(t *testing.T) {
	now := time.Now().UTC()

	ent := ExternalEntity{
		EntityID:      "ent-1",
		Kind:          EntityGitHubPR,
		Provider:      "github",
		ExternalRef:   "Rycen7822/NeoWarp#42",
		WorkspaceID:   "ws-1",
		HeadCommitSHA: testSHA1A,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := ent.Validate(); err != nil {
		t.Fatalf("expected valid external entity, got %v", err)
	}
	entBadSHA := ent
	entBadSHA.HeadCommitSHA = "shortsha"
	if !errors.Is(entBadSHA.Validate(), ErrInvalidCommitSHA) {
		t.Fatalf("expected ErrInvalidCommitSHA, got %v", entBadSHA.Validate())
	}

	pr := GitHubPRBinding{
		Repo:          "Rycen7822/NeoWarp",
		PRNumber:      42,
		Branch:        "neowarp/p3-fix",
		BaseBranch:    "main",
		HeadCommitSHA: testSHA1A,
		Draft:         true,
		State:         PRStateOpen,
		UpdatedAt:     now,
	}
	if err := pr.Validate(); err != nil {
		t.Fatalf("valid PR binding failed: %v", err)
	}
	if !pr.MatchesCommit(testSHA1A) {
		t.Fatal("expected exact SHA match")
	}
	if pr.MatchesCommit(testSHA1B) || pr.MatchesCommit(testSHA1A[:10]) {
		t.Fatal("PR binding must reject non-matching or truncated SHA")
	}

	rev := GitHubReviewBinding{
		Repo:          "Rycen7822/NeoWarp",
		PRNumber:      42,
		ReviewID:      "rev-1",
		HeadCommitSHA: testSHA1A,
		Reviewer:      "alice",
		State:         ReviewApproved,
		SubmittedAt:   now,
	}
	if err := rev.Validate(); err != nil {
		t.Fatalf("valid review binding failed: %v", err)
	}
	if !rev.AppliesTo(testSHA1A) || rev.AppliesTo(testSHA1B) {
		t.Fatal("review binding must apply only to exact head_commit_sha")
	}

	check := GitHubCICheckBinding{
		Repo:          "Rycen7822/NeoWarp",
		PRNumber:      42,
		CheckRunID:    "chk-1",
		Name:          "go-test",
		HeadCommitSHA: testSHA1A,
		Status:        CheckStatusCompleted,
		Conclusion:    CheckConclusionSuccess,
		CompletedAt:   &now,
	}
	if err := check.Validate(); err != nil {
		t.Fatalf("valid CI check binding failed: %v", err)
	}
	if !check.IsPassingFor(testSHA1A) {
		t.Fatal("expected check to pass for exact SHA")
	}
	if check.IsPassingFor(testSHA1B) {
		t.Fatal("stale CI check from old commit must not pass for new HEAD")
	}

	checkIncomplete := check
	checkIncomplete.Conclusion = CheckConclusionNone
	if !errors.Is(checkIncomplete.Validate(), ErrInvalidGitHubBinding) {
		t.Fatalf("completed check without conclusion must fail, got %v", checkIncomplete.Validate())
	}
}

func TestOperationLedgerDuplicateCheckBeforeCreate(t *testing.T) {
	now := time.Now().UTC()
	baseOp := OperationRecord{
		OperationID:    "op-1",
		IdempotencyKey: "github.pr.create:Rycen7822/NeoWarp:neowarp/fix:" + testSHA1A,
		Kind:           OpKindCreatePR,
		Repo:           "Rycen7822/NeoWarp",
		HeadCommitSHA:  testSHA1A,
		State:          OpStatePending,
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	if err := baseOp.CanCreate(); !errors.Is(err, ErrDuplicateCheckRequired) {
		t.Fatalf("create without duplicate check must fail with ErrDuplicateCheckRequired, got %v", err)
	}

	dupFound := baseOp
	dupFound.State = OpStateDuplicateChecked
	dupFound.DuplicateCheck = DuplicateCheckRecord{
		Checked:           true,
		CheckedAt:         now,
		QueryFingerprint:  "head:neowarp/fix",
		MatchedExternalID: "pr-42",
	}
	if err := dupFound.CanCreate(); !errors.Is(err, ErrDuplicateAlreadyExists) {
		t.Fatalf("expected ErrDuplicateAlreadyExists, got %v", err)
	}

	unknownOp := baseOp
	unknownOp.State = OpStateOutcomeUnknown
	if err := unknownOp.CanCreate(); !errors.Is(err, ErrOutcomeUnknownRequiresReconcil) {
		t.Fatalf("expected ErrOutcomeUnknownRequiresReconcil, got %v", err)
	}

	appliedOp := baseOp
	appliedOp.State = OpStateSucceeded
	appliedOp.ExternalID = "pr-42"
	if err := appliedOp.CanCreate(); !errors.Is(err, ErrOperationAlreadyApplied) {
		t.Fatalf("expected ErrOperationAlreadyApplied, got %v", err)
	}

	inFlightOp := baseOp
	inFlightOp.State = OpStateInFlight
	inFlightOp.DuplicateCheck = DuplicateCheckRecord{
		Checked:          true,
		CheckedAt:        now,
		QueryFingerprint: "head:neowarp/fix",
	}
	if err := inFlightOp.CanCreate(); !errors.Is(err, ErrOperationInFlight) {
		t.Fatalf("in-flight op must fail with ErrOperationInFlight, got %v", err)
	}

	pendingCheckedOp := baseOp
	pendingCheckedOp.State = OpStatePending
	pendingCheckedOp.DuplicateCheck = DuplicateCheckRecord{
		Checked:          true,
		CheckedAt:        now,
		QueryFingerprint: "head:neowarp/fix",
	}
	if err := pendingCheckedOp.CanCreate(); !errors.Is(err, ErrDuplicateCheckRequired) {
		t.Fatalf("non-DuplicateChecked state must fail CanCreate, got %v", err)
	}

	readyOp := baseOp
	readyOp.State = OpStateDuplicateChecked
	readyOp.DuplicateCheck = DuplicateCheckRecord{
		Checked:          true,
		CheckedAt:        now,
		QueryFingerprint: "head:neowarp/fix",
	}
	if err := readyOp.CanCreate(); err != nil {
		t.Fatalf("expected clean duplicate-checked op to allow create, got %v", err)
	}
}

func TestAutoReworkPolicyBounded(t *testing.T) {
	pol := DefaultAutoReworkPolicy()
	if err := pol.Validate(); err != nil {
		t.Fatalf("default auto-rework policy invalid: %v", err)
	}

	okReq := ReworkRequest{
		Trigger:              ReworkTriggerCIFailure,
		PRHeadCommitSHA:      testSHA1A,
		EventHeadCommitSHA:   testSHA1A,
		CompletedRounds:      1,
		ConsecutiveSameError: 1,
		SinceLastRound:       time.Minute,
	}
	dec, err := pol.Evaluate(okReq)
	if err != nil || !dec.Allowed {
		t.Fatalf("expected allowed rework, got dec=%+v err=%v", dec, err)
	}

	// Stale commit SHA must be rejected.
	stale := okReq
	stale.EventHeadCommitSHA = testSHA1B
	dec, err = pol.Evaluate(stale)
	if err != nil || dec.Allowed || dec.Reason != ReworkDenyStaleCommit {
		t.Fatalf("expected stale commit denial, got dec=%+v err=%v", dec, err)
	}

	// Max rounds reached must pause for approval.
	maxed := okReq
	maxed.CompletedRounds = pol.MaxRounds
	dec, err = pol.Evaluate(maxed)
	if err != nil || dec.Allowed || !dec.RequireApproval || dec.Reason != ReworkDenyMaxRoundsReached {
		t.Fatalf("expected max rounds denial, got dec=%+v err=%v", dec, err)
	}

	// Consecutive identical error limit must pause for approval.
	repeat := okReq
	repeat.ConsecutiveSameError = pol.MaxConsecutiveSameError
	dec, err = pol.Evaluate(repeat)
	if err != nil || dec.Allowed || !dec.RequireApproval || dec.Reason != ReworkDenyRepeatedError {
		t.Fatalf("expected repeated error denial, got dec=%+v err=%v", dec, err)
	}

	// Budget exhaustion must pause for approval.
	overBudget := okReq
	overBudget.BudgetExhausted = true
	dec, err = pol.Evaluate(overBudget)
	if err != nil || dec.Allowed || !dec.RequireApproval || dec.Reason != ReworkDenyBudgetExhausted {
		t.Fatalf("expected budget exhausted denial, got dec=%+v err=%v", dec, err)
	}

	// Negative counters / duration must be rejected.
	for _, badReq := range []ReworkRequest{
		{Trigger: ReworkTriggerCIFailure, PRHeadCommitSHA: testSHA1A, EventHeadCommitSHA: testSHA1A, CompletedRounds: -1},
		{Trigger: ReworkTriggerCIFailure, PRHeadCommitSHA: testSHA1A, EventHeadCommitSHA: testSHA1A, ConsecutiveSameError: -1},
		{Trigger: ReworkTriggerCIFailure, PRHeadCommitSHA: testSHA1A, EventHeadCommitSHA: testSHA1A, SinceLastRound: -time.Second},
	} {
		if _, err := pol.Evaluate(badReq); !errors.Is(err, ErrInvalidReworkRequest) {
			t.Fatalf("negative rework request fields must return ErrInvalidReworkRequest, got %v", err)
		}
	}

	// Policy cannot weaken exact SHA requirement or exceed HardMaxAutoReworkRounds.
	weak := pol
	weak.RequireExactHeadSHA = false
	if !errors.Is(weak.Validate(), ErrInvalidAutoReworkPolicy) {
		t.Fatalf("policy without RequireExactHeadSHA must fail validation")
	}
	unbounded := pol
	unbounded.MaxRounds = HardMaxAutoReworkRounds + 1
	if !errors.Is(unbounded.Validate(), ErrInvalidAutoReworkPolicy) {
		t.Fatalf("policy exceeding HardMaxAutoReworkRounds must fail validation")
	}
}

func TestMCPAsyncTaskNeowarpdOwnership(t *testing.T) {
	now := time.Now().UTC()
	negReq := MCPNegotiationRequest{
		TaskID:      "mcp-task-1",
		StateOwner:  MCPTaskOwner,
		ServerID:    "srv-github",
		ToolName:    "run_analysis",
		OperationID: "op-9",
		FenceToken:  7,
		ClientCapabilities: MCPAsyncCapability{
			SupportsAsyncTasks:   true,
			SupportsProgress:     true,
			SupportsCancellation: true,
		},
		Timeout: 2 * time.Minute,
	}
	if err := negReq.Validate(); err != nil {
		t.Fatalf("valid negotiation request failed: %v", err)
	}
	rogueReq := negReq
	rogueReq.StateOwner = "remote-mcp-server"
	if !errors.Is(rogueReq.Validate(), ErrMCPStateOwnerMismatch) {
		t.Fatalf("non-neowarpd state owner must fail with ErrMCPStateOwnerMismatch, got %v", rogueReq.Validate())
	}

	rec := MCPTaskRecord{
		TaskID:       "mcp-task-1",
		StateOwner:   MCPTaskOwner,
		ServerID:     "srv-github",
		ToolName:     "run_analysis",
		OperationID:  "op-9",
		FenceToken:   7,
		Mode:         MCPModeAsync,
		RemoteHandle: "h-123",
		State:        MCPTaskRunning,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("valid MCP task record failed: %v", err)
	}
	recRogue := rec
	recRogue.StateOwner = "mcp-server"
	if !errors.Is(recRogue.Validate(), ErrMCPStateOwnerMismatch) {
		t.Fatalf("task record not owned by neowarpd must fail")
	}

	if !CanTransitionMCPTask(MCPTaskPending, MCPTaskNegotiated) ||
		!CanTransitionMCPTask(MCPTaskNegotiated, MCPTaskRunning) ||
		!CanTransitionMCPTask(MCPTaskRunning, MCPTaskOutcomeUnknown) ||
		!CanTransitionMCPTask(MCPTaskOutcomeUnknown, MCPTaskCompleted) {
		t.Fatal("expected valid MCP task transitions to succeed")
	}
	if CanTransitionMCPTask(MCPTaskCompleted, MCPTaskRunning) ||
		CanTransitionMCPTask(MCPTaskOutcomeUnknown, MCPTaskRunning) {
		t.Fatal("invalid MCP task transitions must be rejected")
	}
}

func TestBrowserWorkerZeroIdleAndIsolation(t *testing.T) {
	req := BrowserVerifyRequest{
		RunID:       "run-1",
		OperationID: "op-browser-1",
		WorktreeID:  "wt-1",
		BaseURL:     "http://127.0.0.1:3000",
		IdlePolicy:  DefaultBrowserIdlePolicy(),
		Isolation:   DefaultBrowserIsolationProfile(),
		Steps: []BrowserVerifyStep{
			{Kind: BrowserActionNavigate, Target: "/dashboard"},
			{Kind: BrowserActionAssertText, Target: "h1", Value: "NeoWarp"},
		},
		Timeout: 2 * time.Minute,
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("valid browser verify request failed: %v", err)
	}

	// Non-zero idle workers MUST be rejected.
	warmPool := req
	warmPool.IdlePolicy.MaxIdleProcesses = 1
	if !errors.Is(warmPool.Validate(), ErrInvalidBrowserIdlePolicy) {
		t.Fatalf("idle browser pool must be rejected, got %v", warmPool.Validate())
	}

	// Disabling ephemeral profile or file:// blocking MUST be rejected.
	sharedCookies := req
	sharedCookies.Isolation.DisableSharedCookies = false
	if !errors.Is(sharedCookies.Validate(), ErrInvalidBrowserIsolation) {
		t.Fatalf("shared cookies must be rejected, got %v", sharedCookies.Validate())
	}

	// file:// URL in BaseURL or Navigate step MUST be rejected.
	fileReq := req
	fileReq.BaseURL = "file:///etc/passwd"
	if !errors.Is(fileReq.Validate(), ErrForbiddenBrowserURL) {
		t.Fatalf("file:// BaseURL must be rejected, got %v", fileReq.Validate())
	}
	fileStep := req
	fileStep.Steps = []BrowserVerifyStep{{Kind: BrowserActionNavigate, Target: "file:///C:/Windows/win.ini"}}
	if !errors.Is(fileStep.Validate(), ErrForbiddenBrowserURL) {
		t.Fatalf("file:// navigate step must be rejected, got %v", fileStep.Validate())
	}

	// WHATWG protocol-relative backslash bypass and control characters must be blocked.
	for _, badNav := range []string{`/\evil.com`, "//evil.com", "/path\r\nHeader: x", "http://127.0.0.1:3000\\@evil.com"} {
		badStep := req
		badStep.Steps = []BrowserVerifyStep{{Kind: BrowserActionNavigate, Target: badNav}}
		if !errors.Is(badStep.Validate(), ErrForbiddenBrowserURL) {
			t.Fatalf("dangerous navigate target %q must fail with ErrForbiddenBrowserURL, got %v", badNav, badStep.Validate())
		}
	}

	// AllowedOrigins must be enforced on BaseURL and Navigate steps.
	scopedReq := req
	scopedReq.Isolation.AllowedOrigins = []string{"http://127.0.0.1:3000"}
	if err := scopedReq.Validate(); err != nil {
		t.Fatalf("matching AllowedOrigins request failed: %v", err)
	}
	badBaseOrigin := scopedReq
	badBaseOrigin.BaseURL = "https://evil.example.com"
	if !errors.Is(badBaseOrigin.Validate(), ErrForbiddenBrowserURL) {
		t.Fatalf("BaseURL outside AllowedOrigins must fail, got %v", badBaseOrigin.Validate())
	}
	badNavOrigin := scopedReq
	badNavOrigin.Steps = []BrowserVerifyStep{{Kind: BrowserActionNavigate, Target: "https://evil.example.com/steal"}}
	if !errors.Is(badNavOrigin.Validate(), ErrForbiddenBrowserURL) {
		t.Fatalf("Navigate target outside AllowedOrigins must fail, got %v", badNavOrigin.Validate())
	}

	res := BrowserVerifyResult{
		RunID:             "run-1",
		Passed:            true,
		ProcessTerminated: true,
		ActiveIdleWorkers: 0,
		FailedStepIndex:   -1,
	}
	if err := res.Validate(); err != nil {
		t.Fatalf("valid browser verify result failed: %v", err)
	}
	leakedRes := res
	leakedRes.ActiveIdleWorkers = 1
	if !errors.Is(leakedRes.Validate(), ErrInvalidBrowserIdlePolicy) {
		t.Fatalf("leaked idle worker in result must fail validation")
	}
}

func TestOSWakeTriggerOptInAndZeroDefaultDaemon(t *testing.T) {
	def := DefaultOSWakePolicy()
	if def.OptInConfirmed || def.StartupDaemonEnabled || def.WakeMechanism != WakeNone || def.BackgroundDaemonCount != 0 {
		t.Fatalf("default OS wake policy must have 0 startup daemon and WakeNone, got %+v", def)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("default OS wake policy failed validation: %v", err)
	}

	// Unconfirmed startup daemon or wake mechanism MUST be rejected.
	unconfirmedDaemon := def
	unconfirmedDaemon.StartupDaemonEnabled = true
	if !errors.Is(unconfirmedDaemon.Validate(), ErrDefaultStartupDaemon) {
		t.Fatalf("unconfirmed startup daemon must be rejected, got %v", unconfirmedDaemon.Validate())
	}
	unconfirmedWake := def
	unconfirmedWake.WakeMechanism = WakeWindowsTaskScheduler
	if !errors.Is(unconfirmedWake.Validate(), ErrOSWakeOptInRequired) {
		t.Fatalf("unconfirmed OS wake must be rejected, got %v", unconfirmedWake.Validate())
	}

	now := time.Now().UTC()
	optInSpec := TriggerSpec{
		TriggerID:         "trig-1",
		WorkspaceID:       "ws-1",
		Kind:              TriggerSchedule,
		Enabled:           true,
		Schedule:          "*/15 * * * *",
		PermissionCeiling: "L1",
		WakePolicy: OSWakePolicy{
			OptInConfirmed:       true,
			ConfirmedBy:          "user@local",
			ConfirmedAt:          now,
			StartupDaemonEnabled: false,
			WakeMechanism:        WakeSystemdTimer,
			MaxWakeFrequency:     15 * time.Minute,
			RequireLocalAuth:     true,
		},
		CreatedAt: now,
	}
	if err := optInSpec.Validate(); err != nil {
		t.Fatalf("valid opt-in trigger spec failed: %v", err)
	}

	// Automated trigger MUST NEVER hold L3 ceiling.
	l3Spec := optInSpec
	l3Spec.PermissionCeiling = "L3"
	if !errors.Is(l3Spec.Validate(), ErrTriggerCeilingForbidden) {
		t.Fatalf("L3 permission ceiling on automated trigger must fail, got %v", l3Spec.Validate())
	}

	// Opt-in wake without local auth MUST be rejected.
	noAuth := optInSpec
	noAuth.WakePolicy.RequireLocalAuth = false
	if !errors.Is(noAuth.Validate(), ErrTriggerAuthRequired) {
		t.Fatalf("wake trigger without local auth must fail, got %v", noAuth.Validate())
	}

	// JSON round-trip check for wire contract stability.
	raw, err := json.Marshal(optInSpec)
	if err != nil {
		t.Fatalf("marshal trigger spec: %v", err)
	}
	var decoded TriggerSpec
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal trigger spec: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded trigger spec invalid: %v", err)
	}
}
