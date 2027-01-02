package projects

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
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

func TestProjectsThreeLevelTreeCallbacksAndMonogram(t *testing.T) {
	if c, ok := kit.ParseHexColor("#8b5cf6"); !ok || c.R != 0x8B || c.G != 0x5C || c.B != 0xF6 {
		t.Fatalf("kit.ParseHexColor(#8b5cf6) = (%+v, %v)", c, ok)
	}
	if _, ok := kit.ParseHexColor("invalid"); ok {
		t.Fatal("kit.ParseHexColor(invalid) unexpectedly succeeded")
	}
	if got := coreprojects.SuggestMonogram("NeoWarp", nil); got != "NW" {
		t.Fatalf("SuggestMonogram(NeoWarp) = %q, want NW", got)
	}

	toks := testTokens()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	snap := rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: "local", Kind: coreprojects.EnvKindLocal, Label: "Local Windows"},
			{ID: "wsl:Ubuntu-24.04", Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04", WSLDistro: "Ubuntu-24.04"},
			{ID: "ssh:prod-gpu", Kind: coreprojects.EnvKindSSH, Label: "prod-gpu", SSHConfig: &rpcv1.SSHConfig{Host: "prod-gpu"}},
		},
		Projects: []rpcv1.Project{
			{
				ID:          "p-neowarp",
				DisplayName: "NeoWarp",
				Kind:        coreprojects.ProjectKindGit,
				IconKind:    coreprojects.IconKindLetters,
				IconValue:   "NW",
				BadgeColor:  "#8b5cf6",
				CreatedAt:   now.Add(-48 * time.Hour).Format(time.RFC3339),
			},
			{
				ID:          "p-docs",
				DisplayName: "Team Notes",
				Kind:        coreprojects.ProjectKindFolder,
				IconKind:    coreprojects.IconKindLetters,
				IconValue:   "",
				BadgeColor:  "#22c55e",
				CreatedAt:   now.Add(-24 * time.Hour).Format(time.RFC3339),
			},
		},
		Workspaces: []rpcv1.Workspace{
			{
				ID:             "ws-main",
				ProjectID:      "p-neowarp",
				EnvID:          "local",
				Path:           `D:\dev\NeoWarp`,
				Branch:         "main",
				IsMain:         true,
				DisplayName:    "main",
				LastActivityAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
				ChatSessions: []rpcv1.ChatSessionSummary{
					{
						SessionID:   "chat-1",
						WorkspaceID: "ws-main",
						EnvID:       "local",
						Agent:       "codex",
						Title:       "Sidebar alignment",
						Status:      "needs_approval",
						Unread:      true,
						UpdatedAt:   now.Add(-5 * time.Minute).Format(time.RFC3339),
					},
				},
			},
			{
				ID:             "ws-wsl",
				ProjectID:      "p-neowarp",
				EnvID:          "wsl:Ubuntu-24.04",
				Path:           "/home/me/neowarp-wsl",
				Branch:         "feat/wsl",
				DisplayName:    "feat-wsl",
				LastActivityAt: now.Add(-24 * time.Hour).Format(time.RFC3339),
			},
			{
				ID:             "ws-docs",
				ProjectID:      "p-docs",
				EnvID:          "ssh:prod-gpu",
				Path:           "/srv/shared/notes",
				IsMain:         true,
				DisplayName:    "notes",
				LastActivityAt: now.Add(-3 * time.Hour).Format(time.RFC3339),
			},
		},
	}

	st := NewState()
	st.Now = func() time.Time { return now }
	st.SetCatalog(snap)

	var selectedProj, activatedWS, activatedChat string
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(320), s.Height(560)).Children(func() {
			Panel(Props{
				Tokens: toks,
				State:  st,
				Actions: Actions{
					SelectProject: func(projectID string) {
						selectedProj = projectID
					},
					ActivateWorkspace: func(projectID, workspaceID string) {
						activatedWS = projectID + ":" + workspaceID
					},
					ActivateChatSession: func(projectID, workspaceID, sessionID string) {
						activatedChat = projectID + ":" + workspaceID + ":" + sessionID
					},
				},
			})
		})
	}, 320, 560)
	tt.Frame()

	wantTexts := []string{
		"NW", "NeoWarp", "TN", "Team Notes", "main", "Local Windows",
		"Needs you", "Ubuntu-24.04", "feat/wsl", "prod-gpu", "shared/notes", "Sidebar alignment",
	}
	for _, want := range wantTexts {
		if !tt.HasText(want) {
			t.Fatalf("missing expected text %q; texts=%v", want, tt.Texts())
		}
	}

	if err := tt.Click("Workspace main"); err != nil {
		t.Fatalf("click Workspace main: %v", err)
	}
	if activatedWS != "p-neowarp:ws-main" || st.ActiveWorkspaceID.Peek() != "ws-main" {
		t.Fatalf("activatedWS=%q active=%q", activatedWS, st.ActiveWorkspaceID.Peek())
	}

	if err := tt.Click("Agent Sidebar alignment"); err != nil {
		t.Fatalf("click Agent Sidebar alignment: %v", err)
	}
	if activatedChat != "p-neowarp:ws-main:chat-1" || st.ActiveChatSessionID.Peek() != "chat-1" {
		t.Fatalf("activatedChat=%q activeChat=%q", activatedChat, st.ActiveChatSessionID.Peek())
	}

	if err := tt.Click("Project NeoWarp"); err != nil {
		t.Fatalf("collapse NeoWarp: %v", err)
	}
	if selectedProj != "p-neowarp" || st.ActiveProjectID.Peek() != "p-neowarp" {
		t.Fatalf("expected clicking project row to select p-neowarp: callback=%q active=%q",
			selectedProj, st.ActiveProjectID.Peek())
	}
	if tt.HasText("Sidebar alignment") {
		t.Fatalf("collapsed project still showed child agent row; texts=%v", tt.Texts())
	}
	if err := tt.Click("Project NeoWarp"); err != nil {
		t.Fatalf("expand NeoWarp: %v", err)
	}
	if !tt.HasText("Sidebar alignment") {
		t.Fatalf("expanded project did not restore child agent row; texts=%v", tt.Texts())
	}

	if err := tt.Click("New workspace in NeoWarp"); err != nil {
		t.Fatalf("click New workspace in NeoWarp: %v", err)
	}
	if !st.NewWorkspaceOpen.Peek() || st.NewWorkspaceProjectID.Peek() != "p-neowarp" {
		t.Fatalf("NewWorkspace dialog state = open:%v proj:%q", st.NewWorkspaceOpen.Peek(), st.NewWorkspaceProjectID.Peek())
	}
	st.NewWorkspaceOpen.Set(false)
	tt.Frame()

	assertReactiveClean(t, tt)
}

func TestProjectsActivityToggleGroupingAndLargeCatalog(t *testing.T) {
	toks := testTokens()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	hiddenAt := now.Add(-time.Hour).Format(time.RFC3339)

	st := NewState()
	st.Now = func() time.Time { return now }
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{{ID: "local", Kind: coreprojects.EnvKindLocal, Label: "Local Windows"}},
		Projects: []rpcv1.Project{
			{
				ID:          "p1",
				DisplayName: "Alpha",
				Kind:        coreprojects.ProjectKindGit,
				IconKind:    coreprojects.IconKindLetters,
				IconValue:   "AL",
				BadgeColor:  "#8b5cf6",
			},
			{ID: "p2", DisplayName: "Secret", Kind: coreprojects.ProjectKindFolder, HiddenAt: &hiddenAt},
		},
		Workspaces: []rpcv1.Workspace{
			{
				ID:             "ws1",
				ProjectID:      "p1",
				EnvID:          "local",
				Path:           `D:\dev\alpha`,
				Branch:         "main",
				IsMain:         true,
				LastActivityAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
				ChatSessions: []rpcv1.ChatSessionSummary{
					{
						SessionID:   "s-run",
						WorkspaceID: "ws1",
						EnvID:       "local",
						Agent:       "pi",
						Title:       "Running Pi",
						Status:      "running",
						UpdatedAt:   now.Add(-2 * time.Minute).Format(time.RFC3339),
					},
					{
						SessionID:   "s-fail",
						WorkspaceID: "ws1",
						EnvID:       "local",
						Agent:       "claude",
						Title:       "Failed Build",
						Status:      "failed",
						UpdatedAt:   now.Add(-3 * time.Minute).Format(time.RFC3339),
					},
					{
						SessionID:   "s-idle",
						WorkspaceID: "ws1",
						EnvID:       "local",
						Agent:       "codex",
						Title:       "Quiet Codex",
						Status:      "completed",
						UpdatedAt:   now.Add(-4 * time.Minute).Format(time.RFC3339),
					},
				},
			},
		},
	})

	var activatedSession string
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(320), s.Height(480)).Children(func() {
			Panel(Props{
				Tokens:      toks,
				State:       st,
				Title:       "Projects",
				Collapsible: true,
				Actions: Actions{
					ActivateChatSession: func(_, _, sid string) { activatedSession = sid },
				},
			})
		})
	}, 320, 480)
	tt.Frame()

	for _, row := range st.VisibleRows() {
		if row.Kind == RowWorktree && row.WorkspaceID == "ws1" {
			if row.Title != "main" || row.Subtitle != "" {
				t.Fatalf("single-env Git L2 card = (%q, %q), want title='main' and empty subtitle", row.Title, row.Subtitle)
			}
		}
	}
	folderRow := makeWorktreeRow(
		rpcv1.Project{ID: "pf", DisplayName: "PlainNotesDir", Kind: coreprojects.ProjectKindFolder},
		rpcv1.Workspace{ID: "wsf", ProjectID: "pf", EnvID: "local", Path: `D:\work\neowarp-p5-test\PlainNotesDir`},
		map[string]rpcv1.Environment{"local": {ID: "local", Kind: coreprojects.EnvKindLocal}},
		false,
		now,
	)
	if folderRow.Title != "PlainNotesDir" || folderRow.Subtitle != "" {
		t.Fatalf("unnamed folder L2 card = (%q, %q), want PlainNotesDir / empty subtitle",
			folderRow.Title, folderRow.Subtitle)
	}

	if tt.HasText("Secret") {
		t.Fatal("hidden project must not appear when ShowHidden is false")
	}
	if got := st.AttentionCount(); got != 2 {
		t.Fatalf("AttentionCount() = %d, want 2", got)
	}
	actRows := st.ActivityRows()
	if len(actRows) != 2 || actRows[0].SessionID != "s-fail" || actRows[1].SessionID != "s-run" {
		t.Fatalf("ActivityRows priority order = %+v, want [s-fail, s-run]", actRows)
	}

	if err := tt.Click("Toggle activity"); err != nil {
		t.Fatalf("click Toggle activity: %v", err)
	}
	if !st.ActivityOpen.Peek() || !tt.HasText("Failed Build") || !tt.HasText("Running Pi") || tt.HasText("Quiet Codex") {
		t.Fatalf("activity view mismatch; open=%v texts=%v", st.ActivityOpen.Peek(), tt.Texts())
	}
	if err := tt.Click("Activity Failed Build"); err != nil {
		t.Fatalf("click Activity Failed Build: %v", err)
	}
	if activatedSession != "s-fail" || st.ActivityOpen.Peek() {
		t.Fatalf("after activity click: session=%q activityOpen=%v", activatedSession, st.ActivityOpen.Peek())
	}

	st.GroupMode.Set(GroupByStatus)
	tt.Frame()
	if !tt.HasText("Running") {
		t.Fatalf("GroupByStatus missing Running section; texts=%v", tt.Texts())
	}

	if err := tt.Click("Toggle Projects"); err != nil {
		t.Fatalf("click Toggle Projects: %v", err)
	}
	if !st.SectionCollapsed.Peek() {
		t.Fatalf("collapsible header failed: sig=%v", st.SectionCollapsed.Peek())
	}
	if r, ok := tt.Find("Projects panel"); !ok || r.H > 32 {
		t.Fatalf("collapsed Projects panel rect = %+v (ok=%v), want header-only height <= 32", r, ok)
	}
	if err := tt.Click("Toggle Projects"); err != nil {
		t.Fatalf("re-expand Projects: %v", err)
	}
	if r, ok := tt.Find("Projects panel"); !ok || r.H < 400 {
		t.Fatalf("re-expanded Projects panel rect = %+v (ok=%v), want full height >= 400", r, ok)
	}

	st.GroupMode.Set(GroupByProject)
	manyProjects := make([]rpcv1.Project, 200)
	manyWS := make([]rpcv1.Workspace, 200)
	for i := range manyProjects {
		pid := fmt.Sprintf("proj-%03d", i)
		manyProjects[i] = rpcv1.Project{
			ID:          pid,
			DisplayName: fmt.Sprintf("project-%03d", i),
			Kind:        coreprojects.ProjectKindGit,
			IconKind:    coreprojects.IconKindLetters,
			BadgeColor:  "#8b5cf6",
		}
		manyWS[i] = rpcv1.Workspace{
			ID:             fmt.Sprintf("ws-%03d", i),
			ProjectID:      pid,
			EnvID:          "local",
			Path:           fmt.Sprintf("/work/project-%03d", i),
			Branch:         "main",
			IsMain:         true,
			LastActivityAt: now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339),
		}
	}
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{{ID: "local", Kind: coreprojects.EnvKindLocal, Label: "Local"}},
		Projects:     manyProjects,
		Workspaces:   manyWS,
	})
	tt.Frame()

	if !tt.HasText("project-000") {
		t.Fatalf("expected top virtualized project-000, texts=%v", tt.Texts())
	}
	if tt.HasText("project-199") {
		t.Fatal("virtualized ui.List unexpectedly mounted off-screen project-199")
	}

	assertReactiveClean(t, tt)
}

func TestProjectsDialogsWSLRefusalNonGitAndNewWorkspace(t *testing.T) {
	toks := testTokens()
	st := NewState()
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: "local", Kind: coreprojects.EnvKindLocal, Label: "Local Windows"},
			{ID: "wsl:Ubuntu-24.04", Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04", WSLDistro: "Ubuntu-24.04"},
		},
		Projects: []rpcv1.Project{
			{
				ID:          "p-git",
				DisplayName: "NeoWarp",
				Kind:        coreprojects.ProjectKindGit,
				IconKind:    coreprojects.IconKindLetters,
				IconValue:   "NW",
				BadgeColor:  "#8b5cf6",
			},
		},
		HostSetups: []rpcv1.ProjectHostSetup{
			{ID: "hs-1", ProjectID: "p-git", EnvID: "local", RootPath: `D:\dev\NeoWarp`, DefaultBaseRef: "main"},
		},
	})

	var added rpcv1.ProjectAddParams
	var launched CreateAndLaunchRequest
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(960), s.Height(720)).Children(func() {
			Panel(Props{
				Tokens: toks,
				State:  st,
				Actions: Actions{
					PickFolder: func(envID string, cb func(string, error)) {
						if envID == "wsl:Ubuntu-24.04" {
							cb(`C:\notes`, ErrWSLWindowsDriveRefused)
							return
						}
						cb(`D:\notes`, nil)
					},
					InspectProject: func(envID, dirPath string, cb func(rpcv1.ProjectInspectResult, error)) {
						cb(rpcv1.ProjectInspectResult{
							EnvID:         envID,
							ResolvedPath:  dirPath,
							IsGit:         false,
							SuggestedName: "notes",
						}, nil)
					},
					AddProject: func(params rpcv1.ProjectAddParams, cb func(rpcv1.ProjectAddResult, error)) {
						added = params
						cb(rpcv1.ProjectAddResult{
							Project: rpcv1.Project{ID: "p-notes", DisplayName: "notes", Kind: params.Kind},
						}, nil)
					},
					ListBranches: func(projectID, envID string, cb func(rpcv1.WorkspaceBranchesResult, error)) {
						cb(rpcv1.WorkspaceBranchesResult{
							ProjectID:     projectID,
							EnvID:         envID,
							DefaultBranch: "main",
							Branches:      []string{"main", "dev"},
						}, nil)
					},
					ProbeModels: func(envID, agent string, cb func([]chat.ModelChoice, string, error)) {
						cb([]chat.ModelChoice{{
							AgentID:       agent,
							ModelID:       "gpt-5",
							ModelLabel:    "GPT-5",
							Efforts:       []string{"medium", "high"},
							DefaultEffort: "high",
						}}, "gpt-5", nil)
					},
					CreateAndLaunchWorkspace: func(req CreateAndLaunchRequest, cb func(rpcv1.Workspace, error)) {
						launched = req
						cb(rpcv1.Workspace{ID: "ws-new", ProjectID: req.Create.ProjectID, EnvID: req.Create.EnvID}, nil)
					},
				},
			})
		})
	}, 960, 720)
	tt.Frame()

	st.OpenAddProject("wsl:Ubuntu-24.04", AddModeBrowse, "")
	tt.Frame()
	if err := tt.Click("Browse project folder"); err != nil {
		t.Fatalf("click Browse project folder: %v", err)
	}
	if err := tt.Click("Switch add project to Local"); err != nil {
		t.Fatalf("click Switch add project to Local: %v", err)
	}
	if !tt.HasText("Plain folder") {
		t.Fatalf("expected non-Git Plain folder confirmation; texts=%v", tt.Texts())
	}
	if err := tt.Click("Open as plain folder project"); err != nil {
		t.Fatalf("click Open as plain folder project: %v", err)
	}
	if added.EnvID != "local" || added.Kind != coreprojects.ProjectKindFolder || added.Path != `C:\notes` {
		t.Fatalf("added = %+v, want local folder C:\\notes", added)
	}
	if st.AddProjectOpen.Peek() {
		t.Fatal("AddProject dialog remained open after successful add")
	}

	st.OpenNewWorkspace("p-git", "local")
	tt.Frame()
	if err := tt.Click("Select harness Codex"); err != nil {
		t.Fatalf("click Select harness Codex: %v", err)
	}
	if err := tt.Click("Launch Native Chat"); err != nil {
		t.Fatalf("click Launch Native Chat: %v", err)
	}
	if err := tt.Click("Workspace model"); err != nil {
		t.Fatalf("click Workspace model: %v", err)
	}
	tt.Frame()
	if err := tt.Click("GPT-5"); err != nil {
		t.Fatalf("click model option GPT-5: %v", err)
	}
	if err := tt.Click("Submit create workspace"); err != nil {
		t.Fatalf("click Submit create workspace: %v", err)
	}
	if launched.Create.ProjectID != "p-git" || launched.Harness != "codex" ||
		launched.Surface != LaunchSurfaceChat || launched.ModelID != "gpt-5" {
		t.Fatalf("launched = %+v, want p-git/codex/chat/gpt-5", launched)
	}
	if st.NewWorkspaceOpen.Peek() {
		t.Fatal("NewWorkspace dialog remained open after submit")
	}

	assertReactiveClean(t, tt)
}

func TestDialogsSingleFooterAutoFocusAndLightRender(t *testing.T) {
	lightPal := theme.DefaultDeriver().Derive(theme.LightInput())
	toks := kit.ResolveTokens(kit.Tokens{
		Palette: lightPal,
		Ruler:   theme.DefaultLayoutRuler(),
	})
	st := NewState()
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: "local", Kind: coreprojects.EnvKindLocal, Label: "Local Windows"},
			{
				ID:        "ssh:prod-gpu",
				Kind:      coreprojects.EnvKindSSH,
				Label:     "prod-gpu",
				SSHConfig: &rpcv1.SSHConfig{Host: "gpu.internal", User: "ops", Port: 2222},
			},
		},
		Projects: []rpcv1.Project{{
			ID: "p-git", DisplayName: "NeoWarp", Kind: coreprojects.ProjectKindGit,
			IconKind: coreprojects.IconKindLetters, IconValue: "NW",
		}},
		HostSetups: []rpcv1.ProjectHostSetup{{
			ID: "hs-1", ProjectID: "p-git", EnvID: "local", RootPath: `D:\dev\NeoWarp`, DefaultBaseRef: "main",
		}},
	})
	st.SetSSHCandidates([]rpcv1.SSHConfigCandidate{{
		Alias:  "gpu-box",
		Config: rpcv1.SSHConfig{Host: "10.0.0.5", User: "dev"},
	}})

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(960), s.Height(720)).Children(func() {
			Panel(Props{
				Tokens: toks,
				State:  st,
				Actions: Actions{
					BrowseDir: func(envID, dirPath string, cb func(rpcv1.EnvBrowseDirResult, error)) {
						if dirPath == "" || dirPath == "/home/ops" {
							cb(rpcv1.EnvBrowseDirResult{
								EnvID:  envID,
								Path:   "/home/ops",
								Parent: "/home",
								Entries: []rpcv1.DirEntry{
									{Name: "repo", Path: "/home/ops/repo", IsDir: true},
								},
							}, nil)
							return
						}
						cb(rpcv1.EnvBrowseDirResult{
							EnvID:  envID,
							Path:   dirPath,
							Parent: "/home/ops",
						}, nil)
					},
					InspectProject: func(envID, dirPath string, cb func(rpcv1.ProjectInspectResult, error)) {
						cb(rpcv1.ProjectInspectResult{
							EnvID:         envID,
							ResolvedPath:  dirPath,
							IsGit:         true,
							Branch:        "main",
							SuggestedName: "repo",
							Worktrees: []rpcv1.WorktreePreview{
								{Path: dirPath, Branch: "main", IsMain: true},
								{Path: dirPath + "-feat", Branch: "feat"},
							},
						}, nil)
					},
				},
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	st.OpenSSHHostDialog()
	tt.Frame()
	for _, want := range []string{"SSH CONFIG CANDIDATES", "SAVED HOSTS", "dev@10.0.0.5", "ops@gpu.internal:2222"} {
		if !tt.HasText(want) {
			t.Fatalf("SSH Hosts dialog missing %q; texts=%v", want, tt.Texts())
		}
	}
	doneCount := 0
	for _, txt := range tt.Texts() {
		if txt == "Done" {
			doneCount++
		}
	}
	if doneCount != 1 {
		t.Fatalf("SSH Import tab rendered %d Done buttons, want 1; texts=%v", doneCount, tt.Texts())
	}
	if err := tt.Click("Manual SSH host tab"); err != nil {
		t.Fatalf("switch to manual SSH tab: %v", err)
	}
	tt.Frame()
	if tt.HasText("Done") {
		t.Fatalf("SSH Manual tab must not render Done button alongside Cancel/Save; texts=%v", tt.Texts())
	}
	if !tt.Focused("SSH host address") {
		t.Fatal("expected SSH Host input auto-focused on Manual tab")
	}
	st.CloseSSHHostDialog()
	tt.Frame()

	st.OpenAddProject("local", AddModeBrowse, "")
	tt.Frame()
	if !tt.Focused("Project directory path") {
		t.Fatal("expected Add Project Directory path input auto-focused on open")
	}
	st.CloseAddProject()
	tt.Frame()

	st.OpenAddProject("ssh:prod-gpu", AddModeBrowse, "")
	tt.Frame()
	if !tt.HasText("REMOTE PATH") {
		t.Fatalf("SSH remote browser missing REMOTE PATH label; texts=%v", tt.Texts())
	}
	if err := tt.Click("Open folder repo"); err != nil {
		t.Fatalf("click remote folder repo: %v", err)
	}
	if err := tt.Click("Inspect folder"); err != nil {
		t.Fatalf("click Inspect folder: %v", err)
	}
	for _, want := range []string{"Git repository", "Default branch: main", "2 worktrees"} {
		if !tt.HasText(want) {
			t.Fatalf("Add Project Git inspection strip missing %q; texts=%v", want, tt.Texts())
		}
	}
	st.CloseAddProject()
	tt.Frame()

	st.OpenNewWorkspace("p-git", "local")
	tt.Frame()
	if !tt.Focused("Workspace name") {
		t.Fatal("expected New Workspace name input auto-focused on open")
	}
	st.NewWorkspaceOpen.Set(false)
	tt.Frame()

	assertReactiveClean(t, tt)
}

func TestProjectRowChevronAnimatesOnCollapseToggle(t *testing.T) {
	st := NewState()
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Projects: []rpcv1.Project{{ID: "p-1", DisplayName: "Repo"}},
		Workspaces: []rpcv1.Workspace{{
			ID: "ws-1", ProjectID: "p-1", DisplayName: "main", Branch: "main",
		}},
	})
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(320), s.Height(600)).Children(func() {
			Panel(Props{Tokens: testTokens(), State: st})
		})
	}, 320, 600)
	defer tt.Close()
	tt.Frame()
	tt.Advance(240 * time.Millisecond)

	st.ToggleProjectCollapsed("p-1")
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected project row chevron to animate on collapse toggle")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected project row chevron animation to settle")
	}
	assertReactiveClean(t, tt)
}

func TestProjectActiveIndicatorSnapsOnKeyboardSyncAndGlidesOnPointer(t *testing.T) {
	st := NewState()
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Projects: []rpcv1.Project{{ID: "p-1", DisplayName: "Repo"}},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-1", ProjectID: "p-1", DisplayName: "main", Branch: "main"},
			{ID: "ws-2", ProjectID: "p-1", DisplayName: "feat", Branch: "feat"},
		},
	})
	st.SelectByPointer("ws-1", "")
	upperExpanded := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(320), s.Height(600)).Children(func() {
			ui.Dynamic(func() {
				topH := float32(36)
				if upperExpanded.Get() {
					topH = 120
				}
				ui.Untrack(func() struct{} {
					ui.Box().Style(s.Width(s.Fill), s.Height(topH), s.NoShrink(true))
					ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
						Panel(Props{Tokens: testTokens(), State: st})
					})
					return struct{}{}
				})
			})
		})
	}, 320, 600)
	defer tt.Close()
	tt.Frame()
	tt.Advance(240 * time.Millisecond)

	st.SyncActiveBinding("ws-2", "")
	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected keyboard/tab SyncActiveBinding not to glide sidebar active indicator")
	}

	st.SelectByPointer("ws-1", "")
	tt.Frame()
	st.SelectByPointer("ws-2", "")
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected pointer SelectByPointer to glide sidebar active indicator")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected sidebar active indicator glide to settle")
	}

	upperExpanded.Set(false)
	tt.Frame()
	if tt.Animating() {
		t.Fatal("collapsing an upper sidebar section must not detach or glide the active project indicator")
	}

	st.SelectByPointer("ws-1", "")
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected subsequent pointer click after section collapse to glide from updated row position")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected subsequent pointer glide to settle cleanly")
	}
	assertReactiveClean(t, tt)
}

func TestProjectsContextMenuAndEmptyStateZhCN(t *testing.T) {
	zhToks := testTokens()
	zhToks.Locale = config.LocaleZhCN

	st := NewState()
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Projects: []rpcv1.Project{{
			ID:          "p-1",
			DisplayName: "NeoWarp",
			Kind:        coreprojects.ProjectKindGit,
		}},
		Workspaces: []rpcv1.Workspace{{
			ID: "ws-1", ProjectID: "p-1", DisplayName: "main", Branch: "main",
		}},
	})

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(360), s.Height(640)).Children(func() {
			Panel(Props{Tokens: zhToks, State: st})
		})
	}, 360, 640)
	defer tt.Close()
	tt.Frame()

	if err := tt.RightClick("Project NeoWarp"); err != nil {
		t.Fatalf("right-click Project NeoWarp: %v", err)
	}
	tt.Frame()

	for _, want := range []string{
		"新建工作区...",
		"绑定其他环境...",
		"徽标颜色",
		"图标样式",
		"扫描 Git 工作树",
		"隐藏项目",
		"移除项目",
	} {
		if !tt.HasText(want) {
			t.Fatalf("zh-CN project context menu missing %q; texts=%v", want, tt.Texts())
		}
	}
	for _, forbidden := range []string{"New workspace...", "Bind another environment...", "Remove project"} {
		if tt.HasText(forbidden) {
			t.Fatalf("zh-CN project context menu leaked English %q; texts=%v", forbidden, tt.Texts())
		}
	}
	assertReactiveClean(t, tt)
}

func TestAddProjectCreateWarnsOnGitParentAndSwitchesToImport(t *testing.T) {
	st := NewState()
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: "local", Kind: coreprojects.EnvKindLocal, Label: "Local Windows"},
			{ID: "wsl:Ubuntu-24.04", Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04", WSLDistro: "Ubuntu-24.04"},
		},
	})

	var added rpcv1.ProjectAddParams
	pickResp := "/home/xu/project/harness"
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(960), s.Height(720)).Children(func() {
			Panel(Props{
				Tokens: testTokens(),
				State:  st,
				Actions: Actions{
					PickFolder: func(_ string, cb func(string, error)) {
						cb(pickResp, nil)
					},
					InspectProject: func(envID, dirPath string, cb func(rpcv1.ProjectInspectResult, error)) {
						isGit := dirPath == "/home/xu/project/harness/metis-pi"
						cb(rpcv1.ProjectInspectResult{
							EnvID:         envID,
							ResolvedPath:  dirPath,
							IsGit:         isGit,
							RepoRoot:      dirPath,
							Branch:        "main",
							SuggestedName: "metis-pi",
						}, nil)
					},
					AddProject: func(params rpcv1.ProjectAddParams, cb func(rpcv1.ProjectAddResult, error)) {
						added = params
						cb(rpcv1.ProjectAddResult{
							Project:       rpcv1.Project{ID: "p-metis", DisplayName: params.Name},
							MainWorkspace: rpcv1.Workspace{ID: "ws-metis", ProjectID: "p-metis", EnvID: params.EnvID, Path: params.Path},
						}, nil)
					},
				},
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	st.OpenAddProject("wsl:Ubuntu-24.04", AddModeCreate, "")
	tt.Frame()

	if err := tt.Click("New project name"); err != nil {
		t.Fatalf("focus New project name: %v", err)
	}
	tt.Type("metis")
	tt.Frame()

	if err := tt.Click("Pick target parent directory"); err != nil {
		t.Fatalf("pick clean parent dir: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Will create empty folder & git init: /home/xu/project/harness/metis") {
		t.Fatalf("expected live destination path preview; texts=%v", tt.Texts())
	}

	pickResp = "/home/xu/project/harness/metis-pi"
	if err := tt.Click("Pick target parent directory"); err != nil {
		t.Fatalf("pick git parent dir: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Import this existing folder instead") {
		t.Fatalf("expected Git parent warning with one-click import action; texts=%v", tt.Texts())
	}

	_ = tt.Click("Submit create project")
	tt.Frame()
	if added.Mode != "" {
		t.Fatalf("create submit must stay disabled when parent is already a Git repo; got %+v", added)
	}

	if err := tt.Click("Import parent directory instead"); err != nil {
		t.Fatalf("click Import parent directory instead: %v", err)
	}
	tt.Frame()
	if st.AddProjectMode.Peek() != AddModeBrowse {
		t.Fatalf("mode = %q, want %q after switching to import", st.AddProjectMode.Peek(), AddModeBrowse)
	}
	if err := tt.Click("Confirm add Git project"); err != nil {
		t.Fatalf("click Confirm add Git project: %v", err)
	}
	tt.Frame()
	if added.Mode != coreprojects.AddModeExisting ||
		added.EnvID != "wsl:Ubuntu-24.04" ||
		added.Path != "/home/xu/project/harness/metis-pi" ||
		added.Name != "metis" {
		t.Fatalf("added = %+v, want existing /home/xu/project/harness/metis-pi named metis", added)
	}
	assertReactiveClean(t, tt)
}

func TestProjectsOpenChatsOverlayDedupActiveIsolationAndPruning(t *testing.T) {
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	st := NewState()
	st.Now = func() time.Time { return now }

	baseSnap := rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{
			{ID: "local", Kind: coreprojects.EnvKindLocal, Label: "Local Windows"},
			{ID: "wsl:Ubuntu-24.04", Kind: coreprojects.EnvKindWSL, Label: "Ubuntu-24.04", WSLDistro: "Ubuntu-24.04"},
		},
		Projects: []rpcv1.Project{
			{ID: "p-nw", DisplayName: "NeoWarp", Kind: coreprojects.ProjectKindGit},
			{ID: "p-metis", DisplayName: "metis-pi", Kind: coreprojects.ProjectKindGit},
		},
		Workspaces: []rpcv1.Workspace{
			{
				ID: "ws-nw", ProjectID: "p-nw", EnvID: "local",
				Path: `D:\dev\NeoWarp`, Branch: "main", DisplayName: "main", IsMain: true,
				ChatSessions: []rpcv1.ChatSessionSummary{{
					SessionID: "chat-shared", WorkspaceID: "ws-nw", EnvID: "local",
					Agent: "agy", Title: "NeoWarp Shared", Status: "idle",
					UpdatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
				}},
			},
			{
				ID: "ws-metis", ProjectID: "p-metis", EnvID: "wsl:Ubuntu-24.04",
				Path: "/home/xu/metis-pi", Branch: "main", DisplayName: "main", IsMain: true,
			},
		},
	}
	st.SetCatalog(baseSnap)

	st.SetOpenChats([]rpcv1.ChatSessionSummary{{
		SessionID:   "chat-draft",
		WorkspaceID: "ws-metis",
		EnvID:       "wsl:Ubuntu-24.04",
		Agent:       "pi",
		Title:       "metis-pi \u00b7 main",
		Status:      "idle",
		UpdatedAt:   now.Format(time.RFC3339),
	}})

	rows := st.VisibleRows()
	var draftRows []Row
	for _, r := range rows {
		if r.Kind == RowAgent && r.WorkspaceID == "ws-metis" && r.SessionID == "chat-draft" {
			draftRows = append(draftRows, r)
		}
	}
	if len(draftRows) != 1 || draftRows[0].Key != "agent:ws-metis:chat-draft" || draftRows[0].Title != "Pi chat" {
		t.Fatalf("expected 1 draft overlay row under metis-pi -> main, got %+v", draftRows)
	}

	st.SyncActiveBinding("ws-metis", "chat-draft")
	st.SetCatalog(baseSnap)
	if st.ActiveChatSessionID.Peek() != "chat-draft" || st.ActiveWorkspaceID.Peek() != "ws-metis" {
		t.Fatalf("SetCatalog must preserve active draft in OpenChats: ws=%q chat=%q",
			st.ActiveWorkspaceID.Peek(), st.ActiveChatSessionID.Peek())
	}

	persistedSnap := baseSnap
	persistedSnap.Workspaces = append([]rpcv1.Workspace(nil), baseSnap.Workspaces...)
	persistedSnap.Workspaces[1].ChatSessions = []rpcv1.ChatSessionSummary{
		{
			SessionID: "chat-draft", WorkspaceID: "ws-metis", EnvID: "wsl:Ubuntu-24.04",
			Agent: "pi", Title: "Persisted Pi Title", Status: "idle",
			UpdatedAt: now.Format(time.RFC3339),
		},
		{
			SessionID: "chat-shared", WorkspaceID: "ws-metis", EnvID: "wsl:Ubuntu-24.04",
			Agent: "pi", Title: "Metis Shared", Status: "idle",
			UpdatedAt: now.Format(time.RFC3339),
		},
	}
	st.SetCatalog(persistedSnap)

	var dedupRows []Row
	for _, r := range st.VisibleRows() {
		if r.Kind == RowAgent && r.SessionID == "chat-draft" {
			dedupRows = append(dedupRows, r)
		}
	}
	if len(dedupRows) != 1 || dedupRows[0].Key != "agent:ws-metis:chat-draft" || dedupRows[0].Title != "Persisted Pi Title" {
		t.Fatalf("persisted catalog row must win dedup with identical key, got %+v", dedupRows)
	}

	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(320), s.Height(600)).Children(func() {
			Panel(Props{Tokens: testTokens(), State: st})
		})
	}, 320, 600)
	defer tt.Close()

	st.ClearActiveSelection()
	tt.Frame()
	if st.ActiveProjectID.Peek() != "" || st.ActiveWorkspaceID.Peek() != "" || st.ActiveChatSessionID.Peek() != "" {
		t.Fatalf("ClearActiveSelection failed: proj=%q ws=%q chat=%q",
			st.ActiveProjectID.Peek(), st.ActiveWorkspaceID.Peek(), st.ActiveChatSessionID.Peek())
	}
	imgNone := tt.Image()

	st.SyncActiveBinding("ws-metis", "chat-shared")
	tt.Frame()
	imgMetis := tt.Image()

	nwRect, okNW := tt.Find("Agent NeoWarp Shared")
	metisRect, okMetis := tt.Find("Agent Metis Shared")
	if !okNW || !okMetis {
		t.Fatalf("expected both agent rows: nw=%v metis=%v", okNW, okMetis)
	}
	rectDiffers := func(rect ui.Rect) bool {
		x0, y0 := max(int(rect.X), 0), max(int(rect.Y), 0)
		x1, y1 := min(int(rect.X+rect.W), imgNone.Bounds().Max.X), min(int(rect.Y+rect.H), imgNone.Bounds().Max.Y)
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				o := imgNone.PixOffset(x, y)
				if imgNone.Pix[o] != imgMetis.Pix[o] || imgNone.Pix[o+1] != imgMetis.Pix[o+1] || imgNone.Pix[o+2] != imgMetis.Pix[o+2] {
					return true
				}
			}
		}
		return false
	}
	if rectDiffers(nwRect) {
		t.Fatal("Agent NeoWarp Shared in another workspace must never highlight when ws-metis chat-shared is active")
	}
	if !rectDiffers(metisRect) {
		t.Fatal("Agent Metis Shared must highlight when ws-metis chat-shared is active")
	}

	st.SetOpenChats(nil)
	prunedSnap := persistedSnap
	prunedSnap.Projects = persistedSnap.Projects[:1]
	prunedSnap.Workspaces = persistedSnap.Workspaces[:1]
	st.SetCatalog(prunedSnap)
	if st.ActiveProjectID.Peek() != "" || st.ActiveWorkspaceID.Peek() != "" || st.ActiveChatSessionID.Peek() != "" {
		t.Fatalf("SetCatalog failed to prune deleted project/workspace/chat: proj=%q ws=%q chat=%q",
			st.ActiveProjectID.Peek(), st.ActiveWorkspaceID.Peek(), st.ActiveChatSessionID.Peek())
	}
	tt.Frame()
	assertReactiveClean(t, tt)
}

func TestNewWorkspaceDialogDefaultAgentPiPermissionsAndModelSort(t *testing.T) {
	st := NewState()
	st.DefaultAgent.Set("pi")
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{{ID: "local", Kind: coreprojects.EnvKindLocal, Label: "Local Windows"}},
		Projects:     []rpcv1.Project{{ID: "p-git", DisplayName: "Metis", Kind: coreprojects.ProjectKindGit}},
		HostSetups: []rpcv1.ProjectHostSetup{{
			ID: "hs-1", ProjectID: "p-git", EnvID: "local", RootPath: `D:\dev\Metis`, DefaultBaseRef: "main",
		}},
	})

	var launched CreateAndLaunchRequest
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(960), s.Height(720)).Children(func() {
			Panel(Props{
				Tokens: testTokens(),
				State:  st,
				Actions: Actions{
					ProbeModels: func(envID, agent string, cb func([]chat.ModelChoice, string, error)) {
						cb([]chat.ModelChoice{
							{AgentID: agent, ModelID: "kimi-coding/k3.2-flash", ModelLabel: "Kimi K3.2 Flash", Preferred: false},
							{AgentID: agent, ModelID: "kimi-coding/k3", ModelLabel: "Kimi K3", Preferred: true},
						}, "", nil)
					},
					CreateAndLaunchWorkspace: func(req CreateAndLaunchRequest, cb func(rpcv1.Workspace, error)) {
						launched = req
						cb(rpcv1.Workspace{ID: "ws-new", ProjectID: req.Create.ProjectID, EnvID: req.Create.EnvID}, nil)
					},
				},
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	st.OpenNewWorkspace("p-git", "local")
	tt.Frame()

	if _, ok := tt.Find("Select permission ask"); ok {
		t.Fatal("Pi harness in New Workspace must not offer Ask permission")
	}
	if _, ok := tt.Find("Select permission auto"); ok {
		t.Fatal("Pi harness in New Workspace must not offer Auto permission")
	}
	if _, ok := tt.Find("Select permission full-access"); !ok {
		t.Fatal("Pi harness in New Workspace must offer Full Access permission")
	}
	if err := tt.Click("Workspace model"); err != nil {
		t.Fatalf("open Workspace model dropdown: %v", err)
	}
	tt.Frame()
	prefRect, okPref := tt.Find("Kimi K3")
	nonPrefRect, okNonPref := tt.Find("Kimi K3.2 Flash")
	if !okPref || !okNonPref {
		t.Fatalf("expected both preferred and non-preferred models in dropdown: pref=%v nonPref=%v", okPref, okNonPref)
	}
	if prefRect.Y >= nonPrefRect.Y {
		t.Fatalf("preferred model must appear above non-preferred: prefY=%.1f nonPrefY=%.1f", prefRect.Y, nonPrefRect.Y)
	}
	if err := tt.Click("Kimi K3.2 Flash"); err != nil {
		t.Fatalf("select Kimi K3.2 Flash: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Submit create workspace"); err != nil {
		t.Fatalf("submit New Workspace: %v", err)
	}
	tt.Frame()
	if launched.Harness != "pi" || launched.PermissionMode != "full-access" || launched.ModelID != "kimi-coding/k3.2-flash" {
		t.Fatalf("launched = %+v, want pi/full-access/kimi-coding/k3.2-flash", launched)
	}
	assertReactiveClean(t, tt)
}

func TestRenderHarnessIconAntigravityUsesProviderAntigravity(t *testing.T) {
	renderBox := func(fn func()) []byte {
		tt := ui.NewTester(func() {
			ui.Box().Style(
				s.Size(32),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Background(s.RGB(0x18, 0x18, 0x1B)),
				s.TextColor(s.RGB(0x9A, 0x9A, 0xA2)),
			).Children(fn)
		}, 32, 32)
		defer tt.Close()
		tt.Frame()
		return append([]byte(nil), tt.Image().Pix...)
	}
	want := renderBox(func() { icons.Render(icons.ProviderAntigravity, 16) })
	neo := renderBox(func() { icons.Render(icons.NeoWarp, 16) })
	for _, agent := range []string{"agy", "antigravity"} {
		got := renderBox(func() { RenderHarnessIcon(agent, 16) })
		if string(got) != string(want) {
			t.Fatalf("RenderHarnessIcon(%q) pixels did not match icons.ProviderAntigravity", agent)
		}
		if string(got) == string(neo) {
			t.Fatalf("RenderHarnessIcon(%q) must not render icons.NeoWarp", agent)
		}
	}
}

func TestProjectsMakeAgentRowTitleAndFallback(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	proj := rpcv1.Project{ID: "p-nw", DisplayName: "NeoWarp", Kind: coreprojects.ProjectKindGit}
	ws := rpcv1.Workspace{ID: "ws-main", ProjectID: "p-nw", EnvID: "local", Branch: "main", DisplayName: "main"}

	cases := []struct {
		name           string
		rawTitle       string
		wantTitle      string
		wantCustomFlag bool
	}{
		{name: "harness title", rawTitle: "Fix IPC deadlock", wantTitle: "Fix IPC deadlock", wantCustomFlag: true},
		{name: "custom ending in chat", rawTitle: "Debug voice chat", wantTitle: "Debug voice chat", wantCustomFlag: true},
		{name: "empty title", rawTitle: "", wantTitle: "Codex chat", wantCustomFlag: false},
		{name: "generic Chat", rawTitle: "Chat", wantTitle: "Codex chat", wantCustomFlag: false},
		{name: "generic zh chat", rawTitle: "对话", wantTitle: "Codex chat", wantCustomFlag: false},
		{name: "redundant proj ws", rawTitle: "NeoWarp \u00b7 main", wantTitle: "Codex chat", wantCustomFlag: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := makeAgentRow(proj, ws, rpcv1.ChatSessionSummary{
				SessionID:   "s-1",
				WorkspaceID: ws.ID,
				Agent:       "codex",
				Title:       tc.rawTitle,
				UpdatedAt:   now.Format(time.RFC3339),
			}, now)
			if row.Title != tc.wantTitle || row.HasCustomTitle != tc.wantCustomFlag {
				t.Fatalf("makeAgentRow(%q) = (title=%q, custom=%v), want (%q, %v)",
					tc.rawTitle, row.Title, row.HasCustomTitle, tc.wantTitle, tc.wantCustomFlag)
			}
		})
	}

	zhToks := testTokens()
	zhToks.Locale = config.LocaleZhCN
	st := NewState()
	st.Now = func() time.Time { return now }
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Projects: []rpcv1.Project{proj},
		Workspaces: []rpcv1.Workspace{{
			ID:          ws.ID,
			ProjectID:   proj.ID,
			EnvID:       "local",
			Branch:      "main",
			DisplayName: "main",
			ChatSessions: []rpcv1.ChatSessionSummary{
				{SessionID: "s-custom", WorkspaceID: ws.ID, Agent: "codex", Title: "Debug voice chat"},
				{SessionID: "s-fallback", WorkspaceID: ws.ID, Agent: "codex", Title: "对话"},
			},
		}},
	})
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(320), s.Height(400)).Children(func() {
			Panel(Props{Tokens: zhToks, State: st})
		})
	}, 320, 400)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Debug voice chat") {
		t.Fatalf("custom title ending in ' chat' must not be altered in zh-CN; texts=%v", tt.Texts())
	}
	if !tt.HasText("Codex 对话") {
		t.Fatalf("generic fallback row must localize to 'Codex 对话' in zh-CN; texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestProjectsRenameSessionDialogAndContextMenu(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	st := NewState()
	st.Now = func() time.Time { return now }
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Projects: []rpcv1.Project{{ID: "p-nw", DisplayName: "NeoWarp", Kind: coreprojects.ProjectKindGit}},
		Workspaces: []rpcv1.Workspace{{
			ID:          "ws-main",
			ProjectID:   "p-nw",
			EnvID:       "local",
			Branch:      "main",
			DisplayName: "main",
			ChatSessions: []rpcv1.ChatSessionSummary{
				{SessionID: "s-named", WorkspaceID: "ws-main", Agent: "codex", Title: "Initial Title"},
				{SessionID: "s-blank", WorkspaceID: "ws-main", Agent: "pi", Title: "NeoWarp \u00b7 main"},
			},
		}},
	})

	var gotProj, gotWS, gotSess, gotTitle string
	var returnErr error
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(640), s.Height(520)).Children(func() {
			Panel(Props{
				Tokens: testTokens(),
				State:  st,
				Actions: Actions{
					RenameChatSession: func(projectID, workspaceID, sessionID, title string, cb func(error)) {
						gotProj, gotWS, gotSess, gotTitle = projectID, workspaceID, sessionID, title
						if cb != nil {
							cb(returnErr)
						}
					},
				},
			})
		})
	}, 640, 520)
	defer tt.Close()
	tt.Frame()

	if err := tt.RightClick("Agent Initial Title"); err != nil {
		t.Fatalf("right-click named agent row: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Rename session") {
		t.Fatalf("expected 'Rename session' in context menu; texts=%v", tt.Texts())
	}
	if err := tt.Click("Rename session"); err != nil {
		t.Fatalf("click Rename session: %v", err)
	}
	tt.Frame()
	if !st.RenameChatOpen.Peek() || st.RenameChatSessionID.Peek() != "s-named" ||
		st.RenameChatInitialTitle.Peek() != "Initial Title" {
		t.Fatalf("unexpected rename dialog state: open=%v sid=%q init=%q",
			st.RenameChatOpen.Peek(), st.RenameChatSessionID.Peek(), st.RenameChatInitialTitle.Peek())
	}

	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if st.RenameChatOpen.Peek() {
		t.Fatal("Esc must close rename session dialog")
	}

	if err := tt.RightClick("Agent Pi chat"); err != nil {
		t.Fatalf("right-click fallback agent row: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Rename session"); err != nil {
		t.Fatalf("click Rename session on fallback row: %v", err)
	}
	tt.Frame()
	if st.RenameChatInitialTitle.Peek() != "" {
		t.Fatalf("fallback row must pre-fill empty title, got %q", st.RenameChatInitialTitle.Peek())
	}

	tt.Type("   ")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !st.RenameChatOpen.Peek() || st.RenameChatError.Peek() == "" {
		t.Fatalf("blank submit must keep dialog open with validation error; open=%v err=%q",
			st.RenameChatOpen.Peek(), st.RenameChatError.Peek())
	}

	returnErr = fmt.Errorf("rpc failed")
	tt.Type("  Refactored Sidebar  ")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !st.RenameChatOpen.Peek() || !strings.Contains(st.RenameChatError.Peek(), "rpc failed") {
		t.Fatalf("failed rename must show error banner and stay open; open=%v err=%q",
			st.RenameChatOpen.Peek(), st.RenameChatError.Peek())
	}

	returnErr = nil
	if err := tt.Click("Save session title"); err != nil {
		t.Fatalf("click Save session title: %v", err)
	}
	tt.Frame()
	if st.RenameChatOpen.Peek() {
		t.Fatal("successful rename must close dialog")
	}
	if gotProj != "p-nw" || gotWS != "ws-main" || gotSess != "s-blank" || gotTitle != "Refactored Sidebar" {
		t.Fatalf("RenameChatSession args = (%q,%q,%q,%q)", gotProj, gotWS, gotSess, gotTitle)
	}
	if !tt.HasText("Refactored Sidebar") {
		t.Fatalf("sidebar row did not update immediately after rename; texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestRunningSpinnerPausesAndResumesOnWindowPaused(t *testing.T) {
	toks := testTokens()
	paused := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Size(40)).Children(func() {
			renderRunningSpinner(16, kit.AccentFill(toks.Palette), paused)
		})
	}, 40, 40)
	defer tt.Close()
	tt.Frame()
	if tt.Timers() != 0 || tt.FrameRequested() {
		t.Fatalf("expected spinner idle while WindowPaused=true: timers=%d frameReq=%v", tt.Timers(), tt.FrameRequested())
	}
	paused.Set(false)
	tt.Frame()
	if tt.Timers() == 0 && !tt.FrameRequested() {
		t.Fatalf("expected spinner to resume animation timer after WindowPaused=false: timers=%d frameReq=%v",
			tt.Timers(), tt.FrameRequested())
	}
	assertReactiveClean(t, tt)
}

func TestWorkspaceContextMenuAndResumeHarnessDialogFlow(t *testing.T) {
	st := NewState()
	st.Now = func() time.Time { return time.Date(2027, 1, 2, 2, 0, 0, 0, time.UTC) }
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{{ID: coreprojects.EnvLocalID, Kind: coreprojects.EnvKindLocal, Label: "Local"}},
		Projects: []rpcv1.Project{
			{ID: "p-nw", DisplayName: "NeoWarp", Kind: coreprojects.ProjectKindGit},
		},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-main", ProjectID: "p-nw", EnvID: coreprojects.EnvLocalID, Branch: "main", IsMain: true, Path: `D:\dev\NeoWarp`},
		},
	})

	var (
		listCalls   int
		resumedProj string
		resumedWS   string
		resumedItem rpcv1.HarnessSessionSummary
	)
	mockItems := []rpcv1.HarnessSessionSummary{
		{
			Agent:             "antigravity",
			ProviderSessionID: "agy-1",
			Title:             "Fix sidebar collapse",
			Preview:           "Persist sidebar state across restarts",
			UpdatedAt:         "2027-01-02T01:45:00Z",
			ExistingSessionID: "chat-existing-1",
		},
		{
			Agent:             "codex",
			ProviderSessionID: "codex-1",
			Title:             "Audit git watcher",
			Preview:           "Tighten poll interval",
			UpdatedAt:         "2027-01-02T01:10:00Z",
		},
	}

	toks := testTokens()
	tt := ui.NewTester(func() {
		Panel(Props{
			Tokens: toks,
			State:  st,
			Actions: Actions{
				ListHarnessSessions: func(projectID, workspaceID string, cb func([]rpcv1.HarnessSessionSummary, error)) {
					listCalls++
					cb(mockItems, nil)
				},
				ResumeHarnessSession: func(projectID, workspaceID string, item rpcv1.HarnessSessionSummary, cb func(error)) {
					resumedProj = projectID
					resumedWS = workspaceID
					resumedItem = item
					cb(nil)
				},
			},
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.RightClick("Workspace main"); err != nil {
		t.Fatalf("right click workspace: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Resume from Harness History..."); err != nil {
		t.Fatalf("click Resume from Harness History menu item: %v", err)
	}
	tt.Frame()

	if !st.ResumeHarnessOpen.Peek() || listCalls != 1 {
		t.Fatalf("expected resume dialog open with 1 list call, open=%v calls=%d", st.ResumeHarnessOpen.Peek(), listCalls)
	}
	if !tt.HasText("Fix sidebar collapse") || !tt.HasText("Audit git watcher") || !tt.HasText("Open Existing Session") {
		t.Fatalf("expected both harness items and existing-session primary label; texts=%v", tt.Texts())
	}

	if err := tt.Click("Filter harness Codex"); err != nil {
		t.Fatalf("click Codex filter chip: %v", err)
	}
	tt.Frame()
	if tt.HasText("Fix sidebar collapse") || !tt.HasText("Audit git watcher") || !tt.HasText("Resume Session") {
		t.Fatalf("Codex filter did not isolate codex item; texts=%v", tt.Texts())
	}

	if err := tt.Click("Resume selected harness session"); err != nil {
		t.Fatalf("click Resume button: %v", err)
	}
	tt.Frame()
	if st.ResumeHarnessOpen.Peek() {
		t.Fatal("expected resume dialog closed after successful resume")
	}
	if resumedProj != "p-nw" || resumedWS != "ws-main" || resumedItem.ProviderSessionID != "codex-1" {
		t.Fatalf("unexpected resume callback args: proj=%q ws=%q item=%+v", resumedProj, resumedWS, resumedItem)
	}
	assertReactiveClean(t, tt)
}
