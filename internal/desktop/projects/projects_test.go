package projects

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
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

func TestNoHardcodedColorsInProjectsSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir projects: %v", err)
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

func TestProjectsSidebarHeaderMetricsBadgesAndSharedWidth(t *testing.T) {
	toks := testTokens()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	cat := domain.Catalog{
		Projects: []domain.Project{
			{
				ID:        "p-local",
				Host:      domain.Host{},
				Directory: `D:\dev\alpha`,
				LastUsed:  now.Add(-time.Hour),
				Sessions: []domain.Session{
					{
						ID:       "s-codex",
						Title:    "Codex Main",
						Provider: domain.ProviderCodex,
						Shell:    domain.SavedShell{Program: "pwsh.exe", Kind: domain.ShellPowerShell},
						Command:  "codex",
						Identity: &domain.Identity{ID: "cx-1"},
						LastUsed: now.Add(-time.Hour),
					},
				},
			},
			{
				ID:        "p-wsl",
				Host:      domain.Host{Distro: "Ubuntu-24.04"},
				Directory: "/home/me/beta",
				LastUsed:  now.Add(-2 * time.Hour),
				Sessions: []domain.Session{
					{
						ID:       "s-claude",
						Title:    "Claude WSL",
						Provider: domain.ProviderClaude,
						Shell:    domain.SavedShell{Program: "/bin/zsh", Kind: domain.ShellZsh},
						Command:  "claude",
						Identity: &domain.Identity{ID: "cl-1"},
						LastUsed: now.Add(-2 * time.Hour),
					},
				},
			},
		},
	}

	// Shared left sidebar width state (shared with Files sidebar).
	sharedLeft := kit.NewSidebarState(toks.Ruler, true, 360)
	st := NewState(cat, false)
	st.Now = func() time.Time { return now }

	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Sidebar(SidebarProps{
				Props: Props{
					Tokens: toks,
					State:  st,
				},
				SidebarState:   sharedLeft,
				ContainerWidth: func() float32 { return 1000 },
			})
			ui.Box().Style(s.Grow(1), s.Height(s.Fill)).Children(func() {
				ui.Text("Terminal")
			})
		})
	}, 1000, 600)
	tt.Frame()

	sbRect, ok := tt.Find("Projects sidebar")
	if !ok || sbRect.W != 360 {
		t.Fatalf("Projects sidebar rect = %+v (ok=%v), want width 360", sbRect, ok)
	}
	hdrRect, ok := tt.Find("Projects header")
	if !ok || hdrRect.H != 34 {
		t.Fatalf("Projects header rect = %+v (ok=%v), want exact 34px height", hdrRect, ok)
	}
	// Rust 0.2.0 renders local projects by basename and WSL projects inline as "<name> · <distro>".
	if !tt.HasText("alpha") || !tt.HasText("beta · Ubuntu-24.04") {
		t.Fatalf("expected inline local/WSL project titles, texts=%v", tt.Texts())
	}

	// Updating shared left sidebar width updates Projects width immediately.
	sharedLeft.Width.Set(410)
	tt.Frame()
	sbRect, _ = tt.Find("Projects sidebar")
	if sbRect.W != 410 {
		t.Fatalf("width after shared update = %v, want 410", sbRect.W)
	}

	assertReactiveClean(t, tt)
}

func TestProjects72hFilterPinToggleAndHistoryToggle(t *testing.T) {
	toks := testTokens()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * time.Hour)
	stale := now.Add(-domain.HideAfter - time.Hour)

	cat := domain.Catalog{
		Projects: []domain.Project{
			{
				ID:        "p1",
				Host:      domain.Host{},
				Directory: `D:\dev\workspace`,
				LastUsed:  recent,
				Sessions: []domain.Session{
					{
						ID:       "s-recent",
						Title:    "Recent Pi",
						Provider: domain.ProviderPi,
						LastUsed: recent,
					},
					{
						ID:       "s-old-pinned",
						Title:    "Old Pinned",
						Provider: domain.ProviderHermes,
						Pinned:   true,
						LastUsed: stale,
					},
					{
						ID:       "s-old-hidden",
						Title:    "Old Unpinned",
						Provider: domain.ProviderCodex,
						LastUsed: stale,
					},
				},
			},
		},
	}

	st := NewState(cat, false)
	st.Now = func() time.Time { return now }
	historyChanges := []bool{}
	pinCalls := 0

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(340), s.Height(500)).Children(func() {
			Panel(Props{
				Tokens: toks,
				State:  st,
				OnToggleHistory: func(show bool) {
					historyChanges = append(historyChanges, show)
				},
				OnToggleSessionPin: func(projectID, sessionID string, pinned bool) {
					pinCalls++
				},
			})
		})
	}, 340, 500)
	tt.Frame()

	// Default: recent and pinned old session visible; unpinned >72h hidden.
	if !tt.HasText("Recent Pi") || !tt.HasText("Old Pinned") {
		t.Fatalf("expected Recent Pi and Old Pinned visible, texts=%v", tt.Texts())
	}
	if tt.HasText("Old Unpinned") {
		t.Fatalf("unpinned >72h session must be hidden initially, texts=%v", tt.Texts())
	}
	if !tt.HasText("1 hidden") {
		t.Fatalf("expected '1 hidden' indicator, texts=%v", tt.Texts())
	}

	// Click History toggle -> unpinned >72h session becomes visible.
	if err := tt.Click("Toggle history"); err != nil {
		t.Fatalf("click Toggle history: %v", err)
	}
	if !tt.HasText("Old Unpinned") || !tt.HasText("All projects") {
		t.Fatalf("history toggle did not reveal Old Unpinned, texts=%v", tt.Texts())
	}
	if len(historyChanges) != 1 || !historyChanges[0] {
		t.Fatalf("historyChanges = %v, want [true]", historyChanges)
	}

	// Pin Old Unpinned, then hide history -> pinned session remains visible!
	if err := tt.Click("Pin session Old Unpinned"); err != nil {
		t.Fatalf("click Pin session Old Unpinned: %v", err)
	}
	if pinCalls != 1 {
		t.Fatalf("pinCalls = %d, want 1", pinCalls)
	}
	if err := tt.Click("Toggle history"); err != nil {
		t.Fatalf("click Toggle history off: %v", err)
	}
	if !tt.HasText("Old Unpinned") {
		t.Fatalf("pinned >72h session must stay visible after hiding history, texts=%v", tt.Texts())
	}

	// Collapse project hides its sessions; clicking again expands them.
	if err := tt.Click("Project workspace"); err != nil {
		t.Fatalf("collapse project: %v", err)
	}
	if tt.HasText("Recent Pi") {
		t.Fatalf("collapsed project must hide child sessions, texts=%v", tt.Texts())
	}
	if err := tt.Click("Project workspace"); err != nil {
		t.Fatalf("expand project: %v", err)
	}
	if !tt.HasText("Recent Pi") {
		t.Fatalf("expanded project must show child sessions, texts=%v", tt.Texts())
	}

	assertReactiveClean(t, tt)
}

func TestProjectsExactResumeActionAndUnconfirmedError(t *testing.T) {
	toks := testTokens()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	cat := domain.Catalog{
		Projects: []domain.Project{
			{
				ID:        "p1",
				Host:      domain.Host{Distro: "Ubuntu"},
				Directory: "/home/me/app",
				LastUsed:  now,
				Sessions: []domain.Session{
					{
						ID:       "s-bound",
						Title:    "Codex Bound",
						Provider: domain.ProviderCodex,
						Shell:    domain.SavedShell{Program: "/bin/bash", Kind: domain.ShellBash},
						Command:  "codex -m o3",
						Identity: &domain.Identity{ID: "cx-exact-77"},
						LastUsed: now,
					},
					{
						ID:       "s-unbound",
						Title:    "Claude Unbound",
						Provider: domain.ProviderClaude,
						Shell:    domain.SavedShell{Program: "/bin/bash", Kind: domain.ShellBash},
						Command:  "claude",
						Identity: nil,
						LastUsed: now.Add(-time.Minute),
					},
				},
			},
		},
	}

	st := NewState(cat, false)
	st.Now = func() time.Time { return now }
	var resumed []ResumeRequest

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(340), s.Height(500)).Children(func() {
			Panel(Props{
				Tokens: toks,
				State:  st,
				OnResume: func(req ResumeRequest) {
					resumed = append(resumed, req)
				},
			})
		})
	}, 340, 500)
	tt.Frame()

	// Exact resume on bound session succeeds with exact ID command.
	if err := tt.Click("Resume session Codex Bound"); err != nil {
		t.Fatalf("click Codex Bound: %v", err)
	}
	if len(resumed) != 1 || resumed[0].Err != nil {
		t.Fatalf("bound resume = %+v", resumed)
	}
	if !strings.Contains(resumed[0].Command, "'resume' 'cx-exact-77'") {
		t.Fatalf("unexpected exact resume command: %q", resumed[0].Command)
	}
	if _, hasErr := tt.Find("Resume error"); hasErr {
		t.Fatal("unexpected Resume error banner after valid resume")
	}

	// Unbound session without ResumeCommand fails with ErrUnconfirmedIdentity (never latest).
	if err := tt.Click("Resume session Claude Unbound"); err != nil {
		t.Fatalf("click Claude Unbound: %v", err)
	}
	if len(resumed) != 2 || !errors.Is(resumed[1].Err, sessions.ErrUnconfirmedIdentity) {
		t.Fatalf("unbound resume = %+v, want ErrUnconfirmedIdentity", resumed)
	}
	if _, hasErr := tt.Find("Resume error"); !hasErr {
		t.Fatal("expected Resume error alert banner for unconfirmed session")
	}

	assertReactiveClean(t, tt)
}

func TestProjectsVirtualizedLargeCatalog(t *testing.T) {
	toks := testTokens()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	projects := make([]domain.Project, 200)
	for i := range projects {
		projects[i] = domain.Project{
			ID:        fmt.Sprintf("proj-%03d", i),
			Host:      domain.Host{},
			Directory: fmt.Sprintf("/work/project-%03d", i),
			LastUsed:  now.Add(-time.Duration(i) * time.Minute),
			Sessions: []domain.Session{
				{
					ID:       fmt.Sprintf("sess-%03d", i),
					Title:    fmt.Sprintf("Session %03d", i),
					Provider: domain.ProviderPi,
					LastUsed: now.Add(-time.Duration(i) * time.Minute),
				},
			},
		}
	}

	st := NewState(domain.Catalog{Projects: projects}, false)
	st.Now = func() time.Time { return now }

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(320), s.Height(360)).Children(func() {
			Panel(Props{Tokens: toks, State: st})
		})
	}, 320, 360)
	tt.Frame()

	// Top rows render, far-off rows remain virtualized (not mounted in viewport).
	if !tt.HasText("project-000") || !tt.HasText("Session 000") {
		t.Fatalf("expected top virtualized items rendered, texts=%v", tt.Texts())
	}
	if tt.HasText("project-199") {
		t.Fatal("virtualized ui.List unexpectedly mounted off-screen row project-199")
	}

	assertReactiveClean(t, tt)
}
