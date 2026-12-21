package approvals

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func testTokens(input theme.ThemeInput) kit.Tokens {
	pal := theme.DefaultDeriver().Derive(input)
	return kit.ResolveTokens(kit.Tokens{
		Palette: pal,
		Ruler:   theme.DefaultLayoutRuler(),
	})
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
	if got := tt.StoreWrites(); len(got) > 0 {
		t.Errorf("store writes outside update: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static reactive effects: %v", got)
	}
}

func TestNoHardcodedColorsOrWebViewInApprovalsSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir approvals: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		for _, forbidden := range []string{
			".Hex(", "s.RGB(", "style.RGB(", "theme.RGB(", "s.RGBA(", "style.RGBA(",
		} {
			if strings.Contains(src, forbidden) {
				t.Errorf("%s contains forbidden token %q", name, forbidden)
			}
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color literal %q", name, match)
		}

		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(path, "webview") || strings.Contains(path, "webkit") {
				t.Errorf("%s imports forbidden webview package %q", name, path)
			}
			if strings.HasPrefix(path, "github.com/Rycen7822/NeoWarp/internal/desktop/") &&
				path != "github.com/Rycen7822/NeoWarp/internal/desktop/theme" &&
				path != "github.com/Rycen7822/NeoWarp/internal/desktop/kit" {
				t.Errorf("%s must only import desktop/theme and desktop/kit, found %q", name, path)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "WebView" || sel.Sel.Name == "NewWebView" {
					t.Errorf("%s references forbidden selector .%s", name, sel.Sel.Name)
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("checked zero source files")
	}
}

func TestApprovalPanelRenderApproveDenyRevokeWithEngineInTester(t *testing.T) {
	now := time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)
	wt := `D:\dev\NeoWarp-go\.work\wt-ui-approval`
	ctx := context.Background()

	cfg := policy.DefaultEngineConfig()
	cfg.Now = func() time.Time { return now }
	eng, err := policy.NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	_, err = eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:         "req-l2-1",
		RunID:             "run-ui",
		StepID:            "step-push",
		Action:            policy.ActionGitPushAutomationBranch,
		WorktreeRoot:      wt,
		PlanDigest:        "plan-v1",
		PlanMaxLevel:      policy.LevelL2,
		CumulativeCostUSD: 1.25,
		EstimatedCostUSD:  0.30,
		GitOp: &policy.GitOpSpec{
			Kind:         policy.GitOpPush,
			WorktreeRoot: wt,
			TargetBranch: "neowarp/auto/g1/t1",
			Remote:       "origin",
		},
		RequestedAt: now,
	}, nil, policy.ApprovalPreview{
		Summary:        "Push automation branch to origin",
		CommandPreview: "git push origin neowarp/auto/g1/t1",
		DiffPreview:    "@@ -1,2 +1,3 @@\n context line\n-old line\n+new line",
	})
	if err != nil {
		t.Fatalf("EvaluateWithPreview L2: %v", err)
	}

	priorGrant := policy.ApprovalGrant{
		GrantID:          "grant-old",
		RunID:            "run-ui",
		ApprovedBy:       "alice",
		GrantedLevel:     policy.LevelL2,
		WorktreeRoot:     wt,
		PlanDigest:       "plan-v1",
		PlanMaxLevel:     policy.LevelL2,
		MaxCostUSDBudget: 5.0,
		IssuedAt:         now.Add(-time.Minute),
		ExpiresAt:        now.Add(10 * time.Minute),
	}
	_, err = eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:           "req-l3-1",
		RunID:               "run-ui",
		StepID:              "step-merge",
		Action:              policy.ActionMergePR,
		WorktreeRoot:        wt,
		PlanDigest:          "plan-v2",
		PlanMaxLevel:        policy.LevelL3,
		AddedHigherRiskStep: true,
		CumulativeCostUSD:   4.80,
		EstimatedCostUSD:    0.60,
		RequestedAt:         now,
	}, &priorGrant, policy.ApprovalPreview{
		Summary:        "Merge pull request #42",
		CommandPreview: "gh pr merge 42 --merge",
		DiffPreview:    "+merged commit summary",
	})
	if err != nil {
		t.Fatalf("EvaluateWithPreview L3: %v", err)
	}

	st := NewState()
	st.SyncFromEngine(eng)

	var approvedIDs, deniedIDs, revokedIDs []string
	toks := testTokens(theme.CampbellInput())

	tt := ui.NewTester(func() {
		Panel(Props{
			Tokens:   toks,
			State:    st,
			Engine:   eng,
			Operator: "reviewer-alice",
			OnApprove: func(id string) {
				approvedIDs = append(approvedIDs, id)
			},
			OnDeny: func(id string) {
				deniedIDs = append(deniedIDs, id)
			},
			OnRevoke: func(id string) {
				revokedIDs = append(revokedIDs, id)
			},
		})
	}, 960, 760)
	tt.Frame()

	hdrRect, ok := tt.Find("Approval panel header")
	if !ok || hdrRect.H != 42 {
		t.Fatalf("Approval panel header rect = %+v (ok=%v), want H=42", hdrRect, ok)
	}
	if !tt.HasText("2 pending") || !tt.HasText("L2 External") || !tt.HasText("L3 High Risk") {
		t.Fatalf("expected pending count and L2/L3 risk badges, texts=%v", tt.Texts())
	}
	if !tt.HasText("git push origin neowarp/auto/g1/t1") || !tt.HasText("+new line") || !tt.HasText("-old line") {
		t.Fatalf("expected command preview and diff preview for selected L2 item, texts=%v", tt.Texts())
	}

	if err := tt.Click("Select approval req-l3-1"); err != nil {
		t.Fatalf("select req-l3-1: %v", err)
	}
	if !tt.HasText("Prior Approval Grant Invalidated") ||
		!tt.HasText("Grant invalidated: plan change added a higher-risk step") ||
		!tt.HasText("Grant invalidated: cost budget threshold exceeded") {
		t.Fatalf("expected grant-invalidation warnings for L3 item, texts=%v", tt.Texts())
	}
	if !tt.HasText("gh pr merge 42 --merge") {
		t.Fatalf("expected L3 command preview, texts=%v", tt.Texts())
	}

	if err := tt.Click("Deny"); err != nil {
		t.Fatalf("click Deny: %v", err)
	}
	if len(deniedIDs) != 1 || deniedIDs[0] != "req-l3-1" {
		t.Fatalf("deniedIDs = %v, want [req-l3-1]", deniedIDs)
	}
	if !tt.HasText("1 pending") {
		t.Fatalf("expected 1 pending after deny, texts=%v", tt.Texts())
	}

	if err := tt.Click("Approve"); err != nil {
		t.Fatalf("click Approve: %v", err)
	}
	if len(approvedIDs) != 1 || approvedIDs[0] != "req-l2-1" {
		t.Fatalf("approvedIDs = %v, want [req-l2-1]", approvedIDs)
	}
	activeGrants := eng.ActiveGrants("run-ui")
	if len(activeGrants) != 1 {
		t.Fatalf("expected 1 active grant in engine, got %d", len(activeGrants))
	}
	grantID := activeGrants[0].GrantID
	if !tt.HasText("0 pending") || !tt.HasText("1 grants") || !tt.HasText("Active Approval Grants") {
		t.Fatalf("expected active grant section after approve, texts=%v", tt.Texts())
	}

	if err := tt.Click("Revoke " + grantID); err != nil {
		t.Fatalf("click Revoke %s: %v", grantID, err)
	}
	if len(revokedIDs) != 1 || revokedIDs[0] != grantID {
		t.Fatalf("revokedIDs = %v, want [%s]", revokedIDs, grantID)
	}
	if len(eng.ActiveGrants("run-ui")) != 0 {
		t.Fatal("grant must be revoked in engine")
	}
	if !tt.HasText("0 grants") {
		t.Fatalf("expected 0 grants after revoke, texts=%v", tt.Texts())
	}

	assertReactiveClean(t, tt)
}

func TestApprovalPanelLightThemeAndInvalidationFormatting(t *testing.T) {
	st := NewState()
	st.SetPending([]RequestItem{
		{
			RequestID:      "req-light",
			RunID:          "run-light",
			Action:         policy.ActionPushProtectedBranch,
			Level:          policy.LevelL3,
			WorktreeRoot:   "/workspace/neowarp/wt-light",
			CommandPreview: "git push origin main",
			InvalidationReasons: []policy.InvalidationReason{
				policy.InvalidatePathEscapesWorktree,
			},
		},
	})

	tt := ui.NewTester(func() {
		Panel(Props{
			Tokens: testTokens(theme.LightInput()),
			State:  st,
		})
	}, 800, 600)
	tt.Frame()

	hdr, ok := tt.Find("Approval panel header")
	if !ok || hdr.H != 42 {
		t.Fatalf("light theme header rect = %+v (ok=%v), want H=42", hdr, ok)
	}
	if !tt.HasText("Grant invalidated: target path escaped approved worktree root") {
		t.Fatalf("expected path escape invalidation warning, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestApprovalStateBindContextCASAndCrossThreadSyncAndClear(t *testing.T) {
	st := NewState()
	var sameCtx ui.Context
	unbind1 := st.BindContext(&sameCtx)
	if !st.HasMountedContext() {
		t.Fatal("expected mounted context after BindContext")
	}
	unbind2 := st.BindContext(&sameCtx)
	unbind1()
	if !st.HasMountedContext() {
		t.Fatal("stale cleanup from prior mount must not clear newer mount binding")
	}
	unbind2()
	if st.HasMountedContext() {
		t.Fatal("expected unmounted context after active binding cleanup")
	}

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cfg := policy.DefaultEngineConfig()
	cfg.Now = func() time.Time { return now }
	eng, err := policy.NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	_, err = eng.EvaluateWithPreview(context.Background(), policy.ActionRequest{
		RequestID:    "req-conc-1",
		RunID:        "run-conc",
		StepID:       "step-1",
		Action:       policy.ActionNetworkPull,
		WorktreeRoot: `D:\dev\NeoWarp\.work\wt-conc`,
		PlanDigest:   "plan-conc",
		PlanMaxLevel: policy.LevelL2,
		RequestedAt:  now,
	}, nil, policy.ApprovalPreview{Summary: "Pull branch"})
	if err != nil {
		t.Fatalf("EvaluateWithPreview: %v", err)
	}

	tt := ui.NewTester(func() {
		Panel(Props{
			Tokens: testTokens(theme.CampbellInput()),
			State:  st,
			Engine: eng,
		})
	}, 800, 600)
	tt.Frame()

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				st.SyncFromEngine(eng)
			}
		}()
	}
	for range 6 {
		tt.Frame()
		time.Sleep(time.Millisecond)
	}
	wg.Wait()
	tt.Frame()

	if got := len(st.Pending.Peek()); got != 1 {
		t.Fatalf("expected 1 pending item after mounted cross-thread sync, got %d", got)
	}
	assertReactiveClean(t, tt)

	done := make(chan struct{})
	go func() {
		st.Clear()
		close(done)
	}()
	<-done
	tt.Frame()

	if len(st.Pending.Peek()) != 0 || len(st.ActiveGrants.Peek()) != 0 ||
		st.SelectedID.Peek() != "" || st.LastNotice.Peek() != "" {
		t.Fatalf("expected Clear to reset all signals, got pending=%d grants=%d sel=%q notice=%q",
			len(st.Pending.Peek()), len(st.ActiveGrants.Peek()), st.SelectedID.Peek(), st.LastNotice.Peek())
	}
	assertReactiveClean(t, tt)

	tt.Close()
	if st.HasMountedContext() {
		t.Fatal("expected unmounted context after Tester.Close")
	}
	st.SyncFromEngine(eng)
	if got := len(st.Pending.Peek()); got != 1 {
		t.Fatalf("expected unmounted SyncFromEngine to update immediately, got %d", got)
	}
	st.Clear()
	if got := len(st.Pending.Peek()); got != 0 {
		t.Fatalf("expected unmounted Clear to reset immediately, got %d", got)
	}
}

func TestApprovalPanelEngineErrorSyncsStaleRowsAndSkipsCallback(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	wt := `D:\dev\NeoWarp\.work\wt-stale`
	ctx := context.Background()

	cfg := policy.DefaultEngineConfig()
	cfg.Now = func() time.Time { return now }
	eng, err := policy.NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	for _, reqID := range []string{"req-stale-1", "req-stale-2"} {
		_, err = eng.EvaluateWithPreview(ctx, policy.ActionRequest{
			RequestID:    reqID,
			RunID:        "run-stale",
			StepID:       "step-" + reqID,
			Action:       policy.ActionNetworkPull,
			WorktreeRoot: wt,
			PlanDigest:   "plan-" + reqID,
			PlanMaxLevel: policy.LevelL2,
			RequestedAt:  now,
		}, nil, policy.ApprovalPreview{Summary: "Pull " + reqID})
		if err != nil {
			t.Fatalf("EvaluateWithPreview %s: %v", reqID, err)
		}
	}

	st := NewState()
	st.SyncFromEngine(eng)

	var approved, denied, revoked int
	tt := ui.NewTester(func() {
		Panel(Props{
			Tokens:    testTokens(theme.CampbellInput()),
			State:     st,
			Engine:    eng,
			Operator:  "panel-op",
			OnApprove: func(string) { approved++ },
			OnDeny:    func(string) { denied++ },
			OnRevoke:  func(string) { revoked++ },
		})
	}, 960, 760)
	defer tt.Close()
	tt.Frame()

	if _, err := eng.Approve("req-stale-1", policy.ApproveOptions{ApprovedBy: "external-op"}); err != nil {
		t.Fatalf("external Approve: %v", err)
	}
	if err := tt.Click("Approve"); err != nil {
		t.Fatalf("click stale Approve: %v", err)
	}
	if approved != 0 {
		t.Fatalf("OnApprove must not fire on engine error, got %d", approved)
	}
	if !strings.HasPrefix(st.LastNotice.Peek(), "Approve failed:") {
		t.Fatalf("expected Approve failed notice, got %q", st.LastNotice.Peek())
	}
	if got := st.Pending.Peek(); len(got) != 1 || got[0].RequestID != "req-stale-2" {
		t.Fatalf("expected stale req-stale-1 synced out, got %+v", got)
	}

	if err := eng.Deny("req-stale-2", "external-op", "already denied"); err != nil {
		t.Fatalf("external Deny: %v", err)
	}
	if err := tt.Click("Deny"); err != nil {
		t.Fatalf("click stale Deny: %v", err)
	}
	if denied != 0 {
		t.Fatalf("OnDeny must not fire on engine error, got %d", denied)
	}
	if !strings.HasPrefix(st.LastNotice.Peek(), "Deny failed:") {
		t.Fatalf("expected Deny failed notice, got %q", st.LastNotice.Peek())
	}
	if got := len(st.Pending.Peek()); got != 0 {
		t.Fatalf("expected stale req-stale-2 synced out, got %d pending", got)
	}

	st.SetActiveGrants([]GrantItem{
		{GrantID: "grant-missing", RunID: "run-stale", ApprovedBy: "old-op", GrantedLevel: policy.LevelL2},
	})
	tt.Frame()
	if err := tt.Click("Revoke grant-missing"); err != nil {
		t.Fatalf("click stale Revoke: %v", err)
	}
	if revoked != 0 {
		t.Fatalf("OnRevoke must not fire on engine error, got %d", revoked)
	}
	if !strings.HasPrefix(st.LastNotice.Peek(), "Revoke failed:") {
		t.Fatalf("expected Revoke failed notice, got %q", st.LastNotice.Peek())
	}
	if got := st.ActiveGrants.Peek(); len(got) != 1 || got[0].GrantID == "grant-missing" {
		t.Fatalf("expected stale grant-missing synced out to live engine grants, got %+v", got)
	}
	assertReactiveClean(t, tt)
}

func TestApprovalStateReentrantWatchMutationDoesNotDeadlock(t *testing.T) {
	st := NewState()
	var watchZeroCount int
	tt := ui.NewTester(func() {
		Panel(Props{
			Tokens: testTokens(theme.CampbellInput()),
			State:  st,
		})
		ui.Watch(func() int {
			return len(st.Pending.Get())
		}, func(count, prev int) {
			if count == 2 {
				st.SelectRequest("req-2")
				st.SetNotice("reentrant-watch-ok")
			} else if count == 0 && prev > 0 {
				watchZeroCount++
				st.SetNotice("reentrant-clear-ok")
			}
		})
	}, 800, 600)
	defer tt.Close()
	tt.Frame()

	done := make(chan struct{})
	go func() {
		defer close(done)
		st.SetPending([]RequestItem{
			{RequestID: "req-1", RunID: "run-1", Action: policy.ActionNetworkPull, Level: policy.LevelL2},
			{RequestID: "req-2", RunID: "run-1", Action: policy.ActionMergePR, Level: policy.LevelL3},
		})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SetPending deadlocked on re-entrant ui.Watch mutation")
	}
	tt.Frame()
	if got := st.SelectedID.Peek(); got != "req-2" {
		t.Fatalf("SelectedID = %q, want req-2", got)
	}
	if got := st.LastNotice.Peek(); got != "reentrant-watch-ok" {
		t.Fatalf("LastNotice = %q, want reentrant-watch-ok", got)
	}

	clearDone := make(chan struct{})
	go func() {
		defer close(clearDone)
		st.Clear()
	}()
	select {
	case <-clearDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Clear deadlocked posting to UI thread")
	}
	frameDone := make(chan struct{})
	go func() {
		defer close(frameDone)
		tt.Frame()
	}()
	select {
	case <-frameDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Clear flush deadlocked on re-entrant ui.Watch mutation")
	}
	if watchZeroCount != 1 {
		t.Fatalf("expected re-entrant clear watch to run once, got %d", watchZeroCount)
	}
	if got := len(st.Pending.Peek()); got != 0 {
		t.Fatalf("Pending after Clear = %d, want 0", got)
	}
	if got := st.LastNotice.Peek(); got != "reentrant-clear-ok" {
		t.Fatalf("LastNotice after Clear watch = %q, want reentrant-clear-ok", got)
	}
	assertReactiveClean(t, tt)
}

func TestApprovalPanelDaemonSyncResolveAndRuleRevoke(t *testing.T) {
	ctx := context.Background()
	var (
		mu            sync.Mutex
		policyPending = true
		promptPending = true
		rules         = []wirePermissionRule{{
			ID:            "rule-proj-1",
			ProjectKey:    "d:/dev/neowarp",
			ToolName:      "bash",
			ActionPattern: "go test *",
			Scope:         "project",
		}}
		resolvedPolicy map[string]any
		resolvedPrompt map[string]any
		revokedRuleID  string
	)

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "approvals-daemon-test"})
	srv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if !policyPending {
			return map[string]any{"approvals": []any{}}, nil
		}
		return map[string]any{
			"approvals": []policy.PendingApproval{{
				RequestID:     "pol-1",
				RunID:         "run-d1",
				StepID:        "step-push",
				Action:        policy.ActionGitPushAutomationBranch,
				RequiredLevel: policy.LevelL2,
				WorktreeRoot:  "d:/dev/neowarp",
				Preview: policy.ApprovalPreview{
					Summary:        "Push automation branch",
					CommandPreview: "git push origin neowarp/auto/1",
				},
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodApprovalResolve, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		resolvedPolicy = p
		policyPending = false
		mu.Unlock()
		return map[string]any{"status": "approved"}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if !promptPending {
			return map[string]any{"prompts": []any{}}, nil
		}
		return map[string]any{
			"prompts": []wirePendingPrompt{{
				PromptID:       "prm-1",
				SessionID:      "chat-1",
				ToolName:       "bash",
				ProjectKey:     "d:/dev/neowarp",
				Kind:           "approval",
				Status:         "pending",
				RiskLevel:      "L2",
				Title:          "Run go test",
				Summary:        "Verify unit tests",
				CommandPreview: "go test ./...",
				AllowSession:   true,
				AllowProject:   true,
			}},
		}, nil
	})
	srv.Register(rpcv1.MethodChatPromptResolve, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		resolvedPrompt = p
		promptPending = false
		mu.Unlock()
		return map[string]any{"prompt_id": p["prompt_id"], "decision": p["decision"]}, nil
	})
	srv.Register(rpcv1.MethodChatPermissionRulesList, func(_ context.Context, _ json.RawMessage) (any, error) {
		mu.Lock()
		cp := append([]wirePermissionRule(nil), rules...)
		mu.Unlock()
		return map[string]any{"rules": cp}, nil
	})
	srv.Register(rpcv1.MethodChatPermissionRuleRevoke, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			RuleID string `json:"rule_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		revokedRuleID = p.RuleID
		rules = nil
		mu.Unlock()
		return map[string]any{"ok": true, "rule_id": p.RuleID}, nil
	})
	defer srv.CloseConnections()

	c1, c2 := net.Pipe()
	go func() { _ = srv.ServeConn(ctx, c2) }()
	client := ipc.NewClient(c1, ipc.ClientConfig{})
	defer func() { _ = client.Close() }()

	st := NewState()
	st.SetDaemonClient(client, "d:/dev/neowarp")
	if err := st.SyncFromDaemon(ctx, client); err != nil {
		t.Fatalf("SyncFromDaemon: %v", err)
	}
	if len(st.Pending.Peek()) != 2 || len(st.PermissionRules.Peek()) != 1 {
		t.Fatalf("expected 2 pending + 1 rule, got pending=%d rules=%d",
			len(st.Pending.Peek()), len(st.PermissionRules.Peek()))
	}

	eng, err := policy.NewEngine(policy.DefaultEngineConfig())
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	var revokedRuleCB string
	tt := ui.NewTester(func() {
		Panel(Props{
			Tokens:       testTokens(theme.CampbellInput()),
			State:        st,
			Engine:       eng,
			Operator:     "alice",
			OnRevokeRule: func(id string) { revokedRuleCB = id },
		})
	}, 960, 760)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("2 pending") || !tt.HasText("bash · go test *") || !tt.HasText("Revoke") {
		t.Fatalf("expected unified pending queue and saved permission rule, texts=%v", tt.Texts())
	}

	waitFrame := func(pred func() bool) bool {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if pred() {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		tt.Frame()
		return pred()
	}

	if err := tt.Click("Select approval prm-1"); err != nil {
		t.Fatalf("select chat prompt prm-1: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Approve for project"); err != nil {
		t.Fatalf("click Approve for project: %v", err)
	}
	if !waitFrame(func() bool { return len(st.Pending.Peek()) == 1 }) {
		t.Fatalf("expected chat prompt resolved via daemon, pending=%+v", st.Pending.Peek())
	}
	mu.Lock()
	if resolvedPrompt["prompt_id"] != "prm-1" || resolvedPrompt["decision"] != "approve" || resolvedPrompt["scope"] != "project" {
		t.Fatalf("unexpected chat.prompt.resolve params: %+v", resolvedPrompt)
	}
	mu.Unlock()

	if err := tt.Click("Approve"); err != nil {
		t.Fatalf("click Approve on policy item: %v", err)
	}
	if !waitFrame(func() bool { return len(st.Pending.Peek()) == 0 }) {
		t.Fatalf("expected policy approval resolved via daemon, pending=%+v", st.Pending.Peek())
	}
	mu.Lock()
	if resolvedPolicy["request_id"] != "pol-1" || resolvedPolicy["decision"] != "approve" {
		t.Fatalf("unexpected approval.resolve params: %+v", resolvedPolicy)
	}
	mu.Unlock()

	if err := tt.Click("Revoke rule rule-proj-1"); err != nil {
		t.Fatalf("click Revoke rule rule-proj-1: %v", err)
	}
	if !waitFrame(func() bool { return len(st.PermissionRules.Peek()) == 0 && revokedRuleCB == "rule-proj-1" }) {
		t.Fatalf("expected rule revoked via daemon, rules=%+v cb=%q", st.PermissionRules.Peek(), revokedRuleCB)
	}
	mu.Lock()
	if revokedRuleID != "rule-proj-1" {
		t.Fatalf("revokedRuleID = %q, want rule-proj-1", revokedRuleID)
	}
	mu.Unlock()

	st.SetDaemonClient(nil, "")
	_, err = eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:    "offline-1",
		RunID:        "run-off",
		StepID:       "step-off",
		Action:       policy.ActionNetworkPull,
		WorktreeRoot: `D:\dev\NeoWarp\.work\wt-off`,
		PlanDigest:   "plan-off",
		PlanMaxLevel: policy.LevelL2,
		RequestedAt:  time.Now().UTC(),
	}, nil, policy.ApprovalPreview{Summary: "Offline pull"})
	if err != nil {
		t.Fatalf("offline EvaluateWithPreview: %v", err)
	}
	st.SyncFromEngine(eng)
	tt.Frame()
	if err := tt.Click("Approve"); err != nil {
		t.Fatalf("offline Approve: %v", err)
	}
	tt.Frame()
	if len(eng.PendingApprovals()) != 0 || len(eng.ActiveGrants("run-off")) != 1 {
		t.Fatalf("offline fallback failed: pending=%d grants=%d",
			len(eng.PendingApprovals()), len(eng.ActiveGrants("run-off")))
	}
	assertReactiveClean(t, tt)
}
