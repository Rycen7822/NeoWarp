package toolbelt

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testTokens() kit.Tokens {
	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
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

func TestNoHardcodedColorsInToolbeltSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir toolbelt: %v", err)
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
		if strings.Contains(src, ".Hex(") || strings.Contains(src, "s.RGB(") || strings.Contains(src, "style.RGB(") {
			t.Errorf("%s contains hardcoded style RGB/Hex constructor", name)
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color literal %q", name, match)
		}
	}
	if checked == 0 {
		t.Fatal("checked zero source files")
	}
}

func TestToolbeltShowDraftSendAndReclaimInTester(t *testing.T) {
	toks := testTokens()
	st := NewState()
	var sent []string
	focusReturns := 0

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Box().Label("Terminal canvas").Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
			).Children(func() {
				ui.Text("PTY output")
			})
			Toolbelt(Props{
				Tokens:       toks,
				State:        st,
				BindShortcut: true,
				OnSend: func(text string) {
					sent = append(sent, text)
				},
				OnFocusTerminal: func() {
					focusReturns++
				},
			})
		})
	}, 900, 600)
	tt.Frame()

	// 1. Inactive by default: Toolbelt unmounted, terminal owns full 600px height.
	if _, visible := tt.Find("CLI toolbelt"); visible {
		t.Fatal("toolbelt must not mount when no CLI agent is active")
	}
	termRect, ok := tt.Find("Terminal canvas")
	if !ok || termRect.H != 600 {
		t.Fatalf("inactive terminal rect = %+v (ok=%v), want full height 600", termRect, ok)
	}

	// Ctrl+G when no CLI agent is active must stay cleanly hidden.
	tt.Key(ui.Ctrl, ui.KeyG)
	if _, visible := tt.Find("CLI toolbelt"); visible {
		t.Fatal("Ctrl+G must not mount toolbelt without an active CLI agent")
	}

	// 2. Detecting a non-agent shell command keeps toolbelt hidden.
	if st.DetectCommand("git status", domain.ShellBash, domain.Host{}, "/repo") {
		t.Fatal("git status must not activate CLI agent toolbelt")
	}
	tt.Frame()
	if _, visible := tt.Find("CLI toolbelt"); visible {
		t.Fatal("toolbelt activated for non-agent command")
	}

	// 3. Detecting an external CLI agent activates the 34px bottom toolbelt bar.
	if !st.DetectCommand("codex -m o3", domain.ShellBash, domain.Host{}, "/repo") {
		t.Fatal("codex must activate CLI agent toolbelt")
	}
	tt.Frame()
	barRect, ok := tt.Find("Toolbelt status bar")
	if !ok || barRect.H != 34 {
		t.Fatalf("toolbelt status bar rect = %+v (ok=%v), want height 34", barRect, ok)
	}
	if !tt.HasText("Codex") {
		t.Fatalf("expected Codex agent badge, texts=%v", tt.Texts())
	}
	if _, drawerOpen := tt.Find("Rich Input drawer"); drawerOpen {
		t.Fatal("Rich Input drawer must stay closed until Ctrl+G or toggle click")
	}
	activeTermRect, _ := tt.Find("Terminal canvas")
	if activeTermRect.H >= 600 {
		t.Fatalf("active toolbelt should occupy bottom bar space, terminal H=%v", activeTermRect.H)
	}

	// 4. Ctrl+G opens multiline native ui/editor Rich Input drawer.
	tt.Key(ui.Ctrl, ui.KeyG)
	if _, drawerOpen := tt.Find("Rich Input drawer"); !drawerOpen {
		t.Fatal("Ctrl+G did not open Rich Input drawer")
	}
	if _, edFound := tt.Find("Rich input draft"); !edFound {
		t.Fatal("native ui/editor draft box not mounted inside Rich Input drawer")
	}
	drawerTermRect, _ := tt.Find("Terminal canvas")
	if drawerTermRect.H >= activeTermRect.H {
		t.Fatalf("open Rich Input drawer should shrink terminal area: %v vs %v", drawerTermRect.H, activeTermRect.H)
	}

	// 5. Draft multiline prompt and send via Send button.
	multiline := "First line of prompt\nSecond line with details"
	st.SetDraftText(multiline)
	tt.Frame()
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	if len(sent) != 1 || sent[0] != multiline {
		t.Fatalf("sent = %q, want [%q]", sent, multiline)
	}
	if st.DraftText() != "" {
		t.Fatalf("draft not cleared after send: %q", st.DraftText())
	}

	// Empty draft must NOT invoke OnSend.
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send empty: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("empty draft unexpectedly triggered OnSend: %q", sent)
	}

	// 6. Type in native ui/editor and send via Ctrl+Enter shortcut.
	if err := tt.Click("Rich input draft"); err != nil {
		t.Fatalf("click Rich input draft: %v", err)
	}
	tt.Type("Line A")
	tt.Key(0, ui.KeyEnter)
	tt.Type("Line B")
	if got := st.DraftText(); got != "Line A\nLine B" {
		t.Fatalf("multiline typed draft = %q, want %q", got, "Line A\nLine B")
	}
	tt.Key(ui.Ctrl, ui.KeyEnter)
	if len(sent) != 2 || sent[1] != "Line A\nLine B" {
		t.Fatalf("Ctrl+Enter sent = %q, want Line A\\nLine B", sent)
	}

	// 7. Escape closes Rich Input drawer and fires OnFocusTerminal.
	tt.Key(0, ui.KeyEscape)
	if _, drawerOpen := tt.Find("Rich Input drawer"); drawerOpen {
		t.Fatal("Escape did not close Rich Input drawer")
	}
	if focusReturns != 1 {
		t.Fatalf("focusReturns = %d, want 1", focusReturns)
	}

	// 8. Deactivating CLI agent unmounts toolbelt and reclaims full 600px height!
	st.Deactivate()
	tt.Frame()
	if _, visible := tt.Find("CLI toolbelt"); visible {
		t.Fatal("deactivated toolbelt must unmount cleanly")
	}
	reclaimedRect, _ := tt.Find("Terminal canvas")
	if reclaimedRect.H != 600 {
		t.Fatalf("reclaimed terminal height = %v, want full 600", reclaimedRect.H)
	}

	// 9. Reactivating with another CLI provider (Pi) works cleanly with toggle/clear/close buttons.
	if !st.DetectCommand("pi --session abc", domain.ShellZsh, domain.Host{Distro: "Ubuntu"}, "/home/me/app") {
		t.Fatal("pi must activate CLI agent toolbelt")
	}
	tt.Frame()
	if !tt.HasText("Pi") {
		t.Fatalf("expected Pi agent badge on reactivation, texts=%v", tt.Texts())
	}
	if err := tt.Click("Rich Input"); err != nil {
		t.Fatalf("click Rich Input toggle: %v", err)
	}
	st.SetDraftText("Draft to clear")
	tt.Frame()
	if err := tt.Click("Clear"); err != nil {
		t.Fatalf("click Clear: %v", err)
	}
	if st.DraftText() != "" {
		t.Fatalf("Clear button did not clear draft: %q", st.DraftText())
	}
	if err := tt.Click("Hide Rich Input"); err != nil {
		t.Fatalf("click Hide Rich Input: %v", err)
	}
	if _, drawerOpen := tt.Find("Rich Input drawer"); drawerOpen {
		t.Fatal("Hide Rich Input did not close drawer")
	}

	assertReactiveClean(t, tt)
}

func TestToolbeltGitBranchAndDirtyStatusBar(t *testing.T) {
	toks := testTokens()
	st := NewState()
	st.Activate(AgentSession{
		Active:   true,
		Provider: domain.ProviderClaude,
	})
	st.SetGitStatus(workspace.RepoStatus{
		Branch: "main",
	})
	reviewClicks := 0

	tt := ui.NewTester(func() {
		Toolbelt(Props{
			Tokens: toks,
			State:  st,
			OnOpenGitReview: func() {
				reviewClicks++
			},
		})
	}, 900, 240)
	tt.Frame()

	if !tt.HasText("Claude Code") || !tt.HasText("main") || !tt.HasText("Clean") {
		t.Fatalf("expected Claude Code + main + Clean, texts=%v", tt.Texts())
	}

	// Update to dirty branch with ahead/behind counts.
	st.SetGitStatus(workspace.RepoStatus{
		Branch: "feat/p1b-sessions",
		Ahead:  2,
		Behind: 1,
		Entries: []workspace.StatusEntry{
			{Path: "a.go", Index: 'M', Worktree: ' '},
			{Path: "b.go", Index: ' ', Worktree: 'M'},
			{Path: "c.go", Index: '?', Worktree: '?'},
		},
	})
	tt.Frame()
	if !tt.HasText("feat/p1b-sessions") || !tt.HasText("3 dirty") || !tt.HasText("\u21912 \u21931") {
		t.Fatalf("expected updated dirty git status, texts=%v", tt.Texts())
	}

	if err := tt.Click("Git status"); err != nil {
		t.Fatalf("click Git status: %v", err)
	}
	if reviewClicks != 1 {
		t.Fatalf("reviewClicks = %d, want 1", reviewClicks)
	}

	// Clearing Git status hides the Git status chip cleanly.
	st.ClearGitStatus()
	tt.Frame()
	if _, ok := tt.Find("Git status"); ok {
		t.Fatal("ClearGitStatus must unmount Git status bar")
	}

	assertReactiveClean(t, tt)
}
