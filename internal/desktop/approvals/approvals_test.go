package approvals

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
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

		// Verify AST imports ONLY use theme, kit, policy, mygo style/ui, and stdlib,
		// and zero WebView / URL references appear in code.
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

	// Queue an L2 push request and an L3 merge request (with grant invalidation warning).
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

	// Simulate an L3 request triggered after plan escalation invalidation.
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

	// 1. Header must be fixed 34px per NeoWarp LayoutRuler.
	hdrRect, ok := tt.Find("Approval panel header")
	if !ok || hdrRect.H != 34 {
		t.Fatalf("Approval panel header rect = %+v (ok=%v), want H=34", hdrRect, ok)
	}
	if !tt.HasText("2 pending") || !tt.HasText("L2 External") || !tt.HasText("L3 High Risk") {
		t.Fatalf("expected pending count and L2/L3 risk badges, texts=%v", tt.Texts())
	}
	if !tt.HasText("git push origin neowarp/auto/g1/t1") || !tt.HasText("+new line") || !tt.HasText("-old line") {
		t.Fatalf("expected command preview and diff preview for selected L2 item, texts=%v", tt.Texts())
	}

	// 2. Select L3 request and verify grant-invalidation warnings render.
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

	// 3. Deny L3 request.
	if err := tt.Click("Deny"); err != nil {
		t.Fatalf("click Deny: %v", err)
	}
	if len(deniedIDs) != 1 || deniedIDs[0] != "req-l3-1" {
		t.Fatalf("deniedIDs = %v, want [req-l3-1]", deniedIDs)
	}
	if !tt.HasText("1 pending") {
		t.Fatalf("expected 1 pending after deny, texts=%v", tt.Texts())
	}

	// 4. Approve remaining L2 request -> creates active grant & displays Active Approval Grants.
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

	// 5. Revoke active grant -> removes grant from engine & UI.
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
	if !ok || hdr.H != 34 {
		t.Fatalf("light theme header rect = %+v (ok=%v), want H=34", hdr, ok)
	}
	if !tt.HasText("Grant invalidated: target path escaped approved worktree root") {
		t.Fatalf("expected path escape invalidation warning, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}
