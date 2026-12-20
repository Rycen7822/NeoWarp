package desktop

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/projects"
	settingsui "github.com/Rycen7822/NeoWarp/internal/desktop/settings"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

func TestProjectsHostTabColorClusteringWorkspaceLaunchAndWSLGuard(t *testing.T) {
	ctx := context.Background()
	var launchedSpecs []termcontract.SessionLaunchSpec
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: func(fctx context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			launchedSpecs = append(launchedSpecs, spec)
			return pipeConnFactory(fctx, spec)
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("cold startup must keep BasicModeClean=true, got %+v", d)
	}
	sh.ToggleSidebar()
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("ToggleSidebar on fresh DataDir must keep BasicModeClean=true, got %+v", d)
	}
	sh.ToggleSidebar()

	projA := rpcv1.Project{
		ID:          "proj-a",
		DisplayName: "NeoWarp",
		Kind:        "git",
		IconKind:    "letters",
		IconValue:   "NW",
		BadgeColor:  "#8b5cf6",
	}
	projB := rpcv1.Project{
		ID:          "proj-b",
		DisplayName: "Docs",
		Kind:        "folder",
		IconKind:    "letters",
		IconValue:   "DO",
		BadgeColor:  "#22c55e",
	}
	wsA := rpcv1.Workspace{
		ID:        "ws-a",
		ProjectID: projA.ID,
		EnvID:     "local",
		Path:      t.TempDir(),
		Branch:    "main",
		IsMain:    true,
	}
	wsB := rpcv1.Workspace{
		ID:        "ws-b",
		ProjectID: projB.ID,
		EnvID:     "wsl:Ubuntu-24.04",
		Path:      "/home/dev/docs",
		IsMain:    true,
	}
	wsSSH := rpcv1.Workspace{
		ID:        "ws-ssh",
		ProjectID: projA.ID,
		EnvID:     "ssh:gpu",
		Path:      "/srv/neowarp",
		Branch:    "main",
		IsMain:    true,
	}
	envLocal := rpcv1.Environment{ID: "local", Kind: "local", Label: "Local Windows"}
	envWSL := rpcv1.Environment{ID: "wsl:Ubuntu-24.04", Kind: "wsl", Label: "Ubuntu-24.04", WSLDistro: "Ubuntu-24.04"}
	envSSH := rpcv1.Environment{
		ID:    "ssh:gpu",
		Kind:  "ssh",
		Label: "gpu",
		SSHConfig: &rpcv1.SSHConfig{
			Host: "10.0.0.8",
			User: "dev",
			Port: 2222,
		},
	}

	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{envLocal, envWSL, envSSH},
		Projects:     []rpcv1.Project{projA, projB},
		Workspaces:   []rpcv1.Workspace{wsA, wsB, wsSSH},
	})

	termTabA, err := sh.OpenTerminalTabForWorkspace(projA, wsA, envLocal, "")
	if err != nil || termTabA == "" {
		t.Fatalf("OpenTerminalTabForWorkspace(local): id=%q err=%v", termTabA, err)
	}
	termTabB, err := sh.OpenTerminalTabForWorkspace(projB, wsB, envWSL, "")
	if err != nil || termTabB == "" {
		t.Fatalf("OpenTerminalTabForWorkspace(wsl): id=%q err=%v", termTabB, err)
	}
	termTabSSH, err := sh.OpenTerminalTabForWorkspace(projA, wsSSH, envSSH, "")
	if err != nil || termTabSSH == "" {
		t.Fatalf("OpenTerminalTabForWorkspace(ssh): id=%q err=%v", termTabSSH, err)
	}
	chatTabA := sh.OpenChatTabForWorkspace(projA, wsA, envLocal, "codex", "gpt-5", "high", "ask")
	if chatTabA == "" {
		t.Fatal("OpenChatTabForWorkspace returned empty tab ID")
	}
	sh.OpenSettings()

	tabs := sh.titleBarTabs()
	if len(tabs) != 6 {
		t.Fatalf("titleBarTabs count = %d, want 6 (%+v)", len(tabs), tabs)
	}
	if tabs[0].GroupID != "" {
		t.Fatalf("expected initial unassigned terminal tab first, got %+v", tabs[0])
	}
	if tabs[1].GroupID != projA.ID || tabs[2].GroupID != projA.ID || tabs[3].GroupID != projA.ID {
		t.Fatalf("expected all 3 proj-a tabs clustered contiguously at [1..3], got %+v", tabs)
	}
	if tabs[1].GroupColor != projA.BadgeColor || tabs[3].GroupLabel != projA.DisplayName {
		t.Fatalf("expected proj-a color/label metadata on clustered tabs, got %+v", tabs[1:4])
	}
	if tabs[4].GroupID != projB.ID || tabs[4].GroupColor != projB.BadgeColor {
		t.Fatalf("expected proj-b tab at index 4, got %+v", tabs[4])
	}
	if tabs[5].GroupID != "" || tabs[5].ID != settingsui.TabID {
		t.Fatalf("expected settings tab last and ungrouped, got %+v", tabs[5])
	}

	if b, ok := sh.chatSessionBinding(chatTabA[len(chatTabPrefix):]); !ok || b.WorkspaceID != wsA.ID || b.EnvID != "local" {
		t.Fatalf("chat session binding = (%+v, %v), want ws-a/local", b, ok)
	}

	if err := sh.SelectTab(termTabB); err != nil {
		t.Fatalf("SelectTab(termTabB): %v", err)
	}
	if got := sh.ProjectsState().ActiveWorkspaceID.Peek(); got != wsB.ID {
		t.Fatalf("ActiveWorkspaceID after SelectTab = %q, want %q", got, wsB.ID)
	}

	if len(launchedSpecs) < 4 {
		t.Fatalf("expected >=4 launched terminal specs, got %d", len(launchedSpecs))
	}
	wslSpec := launchedSpecs[len(launchedSpecs)-2]
	sshSpec := launchedSpecs[len(launchedSpecs)-1]
	if wslSpec.Host != termcontract.HostWSL || wslSpec.WSLDistro != "Ubuntu-24.04" || wslSpec.CWD != "/home/dev/docs" {
		t.Fatalf("unexpected WSL launch spec: %+v", wslSpec)
	}
	if sshSpec.SSH == nil || sshSpec.SSH.Host != "10.0.0.8" || sshSpec.SSH.User != "dev" ||
		sshSpec.SSH.Port != 2222 || sshSpec.SSH.RemoteDir != "/srv/neowarp" {
		t.Fatalf("unexpected SSH launch spec: %+v", sshSpec.SSH)
	}

	refusedPath, err := validatePickedWSLFolder("Ubuntu-24.04", `C:\Users\dev\repo`)
	if !errors.Is(err, projects.ErrWSLWindowsDriveRefused) || refusedPath != `C:\Users\dev\repo` {
		t.Fatalf("validatePickedWSLFolder(C:\\) = (%q, %v), want refused path + ErrWSLWindowsDriveRefused", refusedPath, err)
	}
	gotLinux, err := validatePickedWSLFolder("Ubuntu-24.04", `\\wsl.localhost\Ubuntu-24.04\home\dev\repo`)
	if err != nil || gotLinux != "/home/dev/repo" {
		t.Fatalf("validatePickedWSLFolder(UNC) = (%q, %v), want /home/dev/repo", gotLinux, err)
	}

	clustered := clusterTabsByProject([]kit.TabItem{
		{ID: "u1"},
		{ID: "a1", GroupID: "A"},
		{ID: "b1", GroupID: "B"},
		{ID: "a2", GroupID: "A"},
	})
	if clustered[0].ID != "u1" || clustered[1].ID != "a1" || clustered[2].ID != "a2" || clustered[3].ID != "b1" {
		t.Fatalf("unexpected clusterTabsByProject order: %+v", clustered)
	}

	sh.CloseSettings()
	sh.CloseChatTab(chatTabA)
	tt := ui.NewTester(sh.View, 1360, 820)
	defer tt.Close()
	sh.OpenLeftPane(LeftWorkspace)
	tt.Frame()
	if !tt.HasText("NeoWarp") || !tt.HasText("Docs") {
		t.Fatal("expected unified Workspace sidebar to render loaded projects")
	}
	if err := sh.SetBotsEnabled(true); err != nil {
		t.Fatalf("SetBotsEnabled(true): %v", err)
	}
	tt.Frame()
	botsHeaders := 0
	for _, txt := range tt.Texts() {
		if txt == "Bots" {
			botsHeaders++
		}
	}
	if botsHeaders != 1 {
		t.Fatalf("expected single Bots header in unified sidebar, got %d (texts=%v)", botsHeaders, tt.Texts())
	}
	expandedBotsRect, ok := tt.Find("Bots")
	if !ok {
		t.Fatal("expected expanded Bots label rect")
	}
	sh.tr.SetLocale(i18n.LocaleZhCN)
	if err := tt.Click("Collapse Bots"); err != nil {
		t.Fatalf("Click(Collapse Bots): %v", err)
	}
	tt.Frame()
	if !sh.wb.botsCollapsed.Peek() || !tt.HasText("NeoWarp") {
		t.Fatal("expected Bots collapsed while Projects remain visible")
	}
	if tt.HasText("机器人") || !tt.HasText("Bots") {
		t.Fatalf("collapsed Bots bar should stay Bots (not 机器人), texts=%v", tt.Texts())
	}
	collapsedBotsRect, ok := tt.Find("Bots")
	if !ok {
		t.Fatal("expected collapsed Bots label rect")
	}
	if collapsedBotsRect.X != expandedBotsRect.X {
		t.Fatalf("collapsed Bots label X = %v, want left-aligned %v (same as expanded)", collapsedBotsRect.X, expandedBotsRect.X)
	}
	sh.tr.SetLocale(i18n.LocaleEN)
	if err := tt.Click("Expand Bots"); err != nil {
		t.Fatalf("Click(Expand Bots): %v", err)
	}
	tt.Frame()
	if sh.wb.botsCollapsed.Peek() {
		t.Fatal("expected Bots expanded after clicking Expand Bots")
	}
	if err := tt.Click("Toggle Projects"); err != nil {
		t.Fatalf("Click(Toggle Projects): %v", err)
	}
	tt.Frame()
	if !sh.ProjectsState().SectionCollapsed.Peek() || tt.HasText("Docs") || !tt.HasText("Open Chief of Staff") {
		t.Fatalf("expected collapsed Projects bar with expanded Bots pane, texts=%v", tt.Texts())
	}
	if err := tt.Click("Toggle Projects"); err != nil {
		t.Fatalf("Click(Toggle Projects expand): %v", err)
	}
	tt.Frame()
	if sh.ProjectsState().SectionCollapsed.Peek() || !tt.HasText("Docs") {
		t.Fatalf("expected Projects re-expanded, texts=%v", tt.Texts())
	}
	if err := sh.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional: %v", err)
	}
	if d := sh.ADEDiagnostics(); !d.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true after DeactivateAllOptional, got %+v", d)
	}
}
