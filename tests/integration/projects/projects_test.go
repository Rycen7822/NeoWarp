package projects_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func openProjectsTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "projects_test.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode = WAL;", "PRAGMA foreign_keys = ON;", "PRAGMA busy_timeout = 5000;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("pragma %s: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	return db
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v (%s)", strings.Join(args, " "), err, stderr.String())
	}
}

func initGitRepoFixture(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@neowarp.dev"},
		{"config", "user.name", "NeoWarp Test"},
		{"config", "commit.gpgsign", "false"},
	} {
		runGit(t, dir, args...)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")
}

type fakeWSLRunner struct {
	calls [][]string
	raw   []byte
}

func (f *fakeWSLRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	return f.raw, nil
}

func TestLocalGitAndFolderWorkspacesAndChatProjection(t *testing.T) {
	ctx := context.Background()
	db := openProjectsTestDB(t)
	tmpRoot := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", tmpRoot)

	dataDir := filepath.Join(tmpRoot, "data")
	gitRepo := filepath.Join(tmpRoot, "NeoWarp")
	initGitRepoFixture(t, gitRepo)

	plainFolder := filepath.Join(tmpRoot, "DesignDocs")
	if err := os.MkdirAll(plainFolder, 0o755); err != nil {
		t.Fatalf("mkdir plainFolder: %v", err)
	}

	tick := time.Date(2026, 12, 19, 7, 0, 0, 0, time.UTC)
	svc, err := projects.New(ctx, projects.Options{
		DB:      db,
		DataDir: dataDir,
		Now: func() time.Time {
			tick = tick.Add(time.Second)
			return tick
		},
	})
	if err != nil {
		t.Fatalf("projects.New: %v", err)
	}

	inspGit, err := svc.InspectProject(ctx, rpcv1.ProjectInspectParams{Path: gitRepo})
	if err != nil || !inspGit.IsGit || inspGit.Branch != "main" || inspGit.SuggestedName != "NeoWarp" {
		t.Fatalf("InspectProject(git) = (%+v, %v)", inspGit, err)
	}
	inspFolder, err := svc.InspectProject(ctx, rpcv1.ProjectInspectParams{Path: plainFolder})
	if err != nil || inspFolder.IsGit || inspFolder.SuggestedName != "DesignDocs" {
		t.Fatalf("InspectProject(folder) = (%+v, %v)", inspFolder, err)
	}

	addedGit, err := svc.AddProject(ctx, rpcv1.ProjectAddParams{Mode: projects.AddModeExisting, Path: gitRepo})
	if err != nil {
		t.Fatalf("AddProject(git): %v", err)
	}
	if addedGit.Project.Kind != projects.ProjectKindGit || addedGit.Project.IconValue != "NW" {
		t.Fatalf("addedGit.Project = %+v, want git with NW monogram", addedGit.Project)
	}
	if addedGit.Project.BadgeColor != projects.AutoPalette[0] {
		t.Fatalf("first project color = %q, want %q", addedGit.Project.BadgeColor, projects.AutoPalette[0])
	}

	addedFolder, err := svc.AddProject(ctx, rpcv1.ProjectAddParams{Mode: projects.AddModeExisting, Path: plainFolder})
	if err != nil {
		t.Fatalf("AddProject(folder): %v", err)
	}
	if addedFolder.Project.Kind != projects.ProjectKindFolder || addedFolder.MainWorkspace.Branch != "" {
		t.Fatalf("addedFolder = %+v, want folder with empty branch", addedFolder)
	}
	if addedFolder.Project.BadgeColor != projects.AutoPalette[1] {
		t.Fatalf("second project color = %q, want %q", addedFolder.Project.BadgeColor, projects.AutoPalette[1])
	}

	if _, err := svc.CreateWorkspace(ctx, rpcv1.WorkspaceCreateParams{
		ProjectID: addedFolder.Project.ID,
		Mode:      projects.WorkspaceModeNewWorktree,
		Name:      "nope",
	}); !errors.Is(err, projects.ErrNotGitRepo) {
		t.Fatalf("CreateWorkspace(new_worktree on folder) = %v, want ErrNotGitRepo", err)
	}

	folderWS, err := svc.CreateWorkspace(ctx, rpcv1.WorkspaceCreateParams{
		ProjectID: addedFolder.Project.ID,
		Mode:      projects.WorkspaceModeFolderInstance,
		Name:      "scratch",
	})
	if err != nil || folderWS.Branch != "" {
		t.Fatalf("CreateWorkspace(folder_instance) = (%+v, %v)", folderWS, err)
	}

	wtWS, err := svc.CreateWorkspace(ctx, rpcv1.WorkspaceCreateParams{
		ProjectID: addedGit.Project.ID,
		Mode:      projects.WorkspaceModeNewWorktree,
		Name:      "feat-sidebar",
		BaseRef:   "main",
	})
	if err != nil || wtWS.Branch != "feat-sidebar" || wtWS.IsMain {
		t.Fatalf("CreateWorkspace(new_worktree) = (%+v, %v)", wtWS, err)
	}

	branches, err := svc.ListWorkspaceBranches(ctx, rpcv1.WorkspaceBranchesParams{ProjectID: addedGit.Project.ID})
	if err != nil || !slices.Contains(branches.Branches, "feat-sidebar") || branches.DefaultBranch != "main" {
		t.Fatalf("ListWorkspaceBranches = (%+v, %v)", branches, err)
	}

	unreadTrue := true
	if _, err := svc.UpdateWorkspace(ctx, rpcv1.WorkspaceUpdateParams{
		WorkspaceID: wtWS.ID,
		Unread:      &unreadTrue,
	}); err != nil {
		t.Fatalf("UpdateWorkspace(unread): %v", err)
	}

	now := "2026-12-19T07:05:00.000000000Z"
	if _, err := db.Exec(
		`INSERT INTO chat_sessions (id, workspace_dir, workspace_id, env_id, provider_kind, title, created_at, updated_at)
		 VALUES ('cs-1', ?, ?, 'local', 'codex', 'Build sidebar', ?, ?)`,
		wtWS.Path, wtWS.ID, now, now,
	); err != nil {
		t.Fatalf("insert chat_session: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_state (session_id, epoch, last_sequence, active_turn_item_id, last_activity_at)
		 VALUES ('cs-1', 'ep-1', 1, 'turn-1', ?)`, now,
	); err != nil {
		t.Fatalf("insert chat_state: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO chat_items (session_id, epoch, item_id, ordinal, revision, sequence, kind, lifecycle_state, payload_json, created_at, updated_at)
		 VALUES ('cs-1', 'ep-1', 'ap-1', 1, 1, 1, 'approval', 'pending', '{}', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatalf("insert pending approval item: %v", err)
	}
	for _, tc := range []struct {
		sessID string
		itemID string
		kind   string
		role   string
		state  string
		title  string
	}{
		{"cs-done", "msg-1", "message", "assistant", "completed", "Completed Codex"},
		{"cs-fail", "err-1", "status", "system", "failed", "Failed Codex"},
	} {
		if _, err := db.Exec(
			`INSERT INTO chat_sessions (id, workspace_dir, workspace_id, env_id, provider_kind, title, created_at, updated_at)
			 VALUES (?, ?, ?, 'local', 'codex', ?, ?, ?)`,
			tc.sessID, addedGit.MainWorkspace.Path, addedGit.MainWorkspace.ID, tc.title, now, now,
		); err != nil {
			t.Fatalf("insert chat_session %s: %v", tc.sessID, err)
		}
		if _, err := db.Exec(
			`INSERT INTO chat_state (session_id, epoch, last_sequence, active_turn_item_id, last_activity_at)
			 VALUES (?, 'ep-1', 1, '', ?)`, tc.sessID, now,
		); err != nil {
			t.Fatalf("insert chat_state %s: %v", tc.sessID, err)
		}
		if _, err := db.Exec(
			`INSERT INTO chat_items
			 (session_id, epoch, item_id, ordinal, revision, sequence, kind, role, lifecycle_state, payload_json, created_at, updated_at)
			 VALUES (?, 'ep-1', ?, 1, 1, 1, ?, ?, ?, '{}', ?, ?)`,
			tc.sessID, tc.itemID, tc.kind, tc.role, tc.state, now, now,
		); err != nil {
			t.Fatalf("insert chat_item %s: %v", tc.sessID, err)
		}
	}

	cat, err := svc.Catalog(ctx, rpcv1.ProjectCatalogParams{})
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(cat.Projects) != 2 || len(cat.HostSetups) != 2 || len(cat.Workspaces) != 4 {
		t.Fatalf("Catalog counts = (p=%d hs=%d ws=%d), want (2,2,4)",
			len(cat.Projects), len(cat.HostSetups), len(cat.Workspaces))
	}
	var foundSummary *projects.ChatSessionSummary
	mainStatuses := make(map[string]string)
	for _, ws := range cat.Workspaces {
		if ws.ID == wtWS.ID && len(ws.ChatSessions) == 1 {
			s := ws.ChatSessions[0]
			foundSummary = &s
		}
		if ws.ID == addedGit.MainWorkspace.ID {
			for _, s := range ws.ChatSessions {
				mainStatuses[s.SessionID] = s.Status
			}
		}
	}
	if foundSummary == nil || foundSummary.Status != "needs_approval" || !foundSummary.Unread ||
		foundSummary.Agent != "codex" || foundSummary.Title != "Build sidebar" {
		t.Fatalf("projected chat summary = %+v, want needs_approval/unread/codex", foundSummary)
	}
	if mainStatuses["cs-done"] != "completed" || mainStatuses["cs-fail"] != "failed" {
		t.Fatalf("projected assistant/status chat states = %+v, want completed & failed", mainStatuses)
	}

	if _, err := svc.RemoveWorkspace(ctx, rpcv1.WorkspaceRemoveParams{
		WorkspaceID:    addedGit.MainWorkspace.ID,
		RemoveWorktree: true,
	}); !errors.Is(err, projects.ErrInvalidArgument) {
		t.Fatalf("RemoveWorkspace(main with RemoveWorktree) = %v, want ErrInvalidArgument", err)
	}
	if _, err := svc.RemoveWorkspace(ctx, rpcv1.WorkspaceRemoveParams{
		WorkspaceID:    wtWS.ID,
		RemoveWorktree: true,
	}); err != nil {
		t.Fatalf("RemoveWorkspace(linked worktree): %v", err)
	}
	if _, err := os.Stat(wtWS.Path); !os.IsNotExist(err) {
		t.Fatalf("expected removed worktree dir %q to be deleted, stat err = %v", wtWS.Path, err)
	}
}

func TestWSLProbeDiscoveryFilteringAndPathDomainGuards(t *testing.T) {
	ctx := context.Background()
	db := openProjectsTestDB(t)
	verbose := strings.Join([]string{
		"  NAME                   STATE           VERSION",
		"* Ubuntu-24.04           Running         2",
		"  Debian                 Stopped         2",
		"  LegacyWSL1             Stopped         1",
		"  docker-desktop         Stopped         2",
		"  docker-desktop-data    Stopped         2",
	}, "\r\n")
	fake := &fakeWSLRunner{raw: []byte(verbose)}
	probe := projects.NewWSLProbe("wsl.exe", fake)

	svc, err := projects.New(ctx, projects.Options{
		DB:       db,
		DataDir:  t.TempDir(),
		WSLProbe: probe,
	})
	if err != nil {
		t.Fatalf("projects.New: %v", err)
	}

	list, err := svc.ListEnvironments(ctx)
	if err != nil {
		t.Fatalf("ListEnvironments: %v", err)
	}
	var wslIDs []string
	var debianState string
	for _, env := range list.Environments {
		if env.Kind == projects.EnvKindWSL {
			wslIDs = append(wslIDs, env.ID)
			if env.WSLDistro == "Debian" {
				debianState = env.WSLState
			}
		}
	}
	wantIDs := []string{"wsl:Ubuntu-24.04", "wsl:Debian"}
	if !slices.Equal(wslIDs, wantIDs) {
		t.Fatalf("discovered WSL envs = %v, want %v", wslIDs, wantIDs)
	}
	if debianState != string(projects.DistroStopped) {
		t.Fatalf("Debian state = %q, want stopped", debianState)
	}
	for _, call := range fake.calls {
		if !slices.Equal(call, []string{"wsl.exe", "--list", "--verbose"}) {
			t.Fatalf("unexpected wsl probe call (must never wake distros): %v", call)
		}
	}

	if _, err := svc.InspectProject(ctx, rpcv1.ProjectInspectParams{
		EnvID: "wsl:Ubuntu-24.04",
		Path:  `C:\Users\dev\repo`,
	}); !errors.Is(err, projects.ErrInvalidArgument) {
		t.Fatalf("WSL inspect with Windows drive path = %v, want ErrInvalidArgument", err)
	}
	if _, err := svc.BrowseDir(ctx, rpcv1.EnvBrowseDirParams{
		EnvID: projects.EnvLocalID,
		Path:  `\\wsl.localhost\Ubuntu-24.04\home\me`,
	}); !errors.Is(err, projects.ErrInvalidArgument) {
		t.Fatalf("Local browse with WSL UNC path = %v, want ErrInvalidArgument", err)
	}
}

func TestSSHConfigParsingValidationAndForbiddenBlocklist(t *testing.T) {
	ctx := context.Background()
	db := openProjectsTestDB(t)
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config")
	content := strings.Join([]string{
		"# Global wildcard ignored",
		"Host *",
		"  ServerAliveInterval 60",
		"",
		"Host prod-gpu staging",
		"  HostName 10.0.0.12",
		"  User deploy",
		"  Port 2222",
		"  IdentityFile ~/.ssh/id_ed25519",
		"  ProxyJump bastion.internal:22",
		"",
		"Host evil-proxy",
		"  HostName 10.0.0.99",
		"  ProxyCommand nc %h %p",
		"",
		"Match host *.internal",
		"  User matchuser",
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write ssh config: %v", err)
	}

	cands, err := projects.ParseSSHConfigFile(cfgPath)
	if err != nil {
		t.Fatalf("ParseSSHConfigFile: %v", err)
	}
	if len(cands) != 2 || cands[0].Alias != "prod-gpu" || cands[1].Alias != "staging" {
		t.Fatalf("candidates = %+v, want [prod-gpu, staging] (wildcards and ProxyCommand skipped)", cands)
	}
	if cands[0].Config.Host != "10.0.0.12" || cands[0].Config.User != "deploy" || cands[0].Config.Port != 2222 {
		t.Fatalf("prod-gpu config = %+v", cands[0].Config)
	}

	svc, err := projects.New(ctx, projects.Options{
		DB:            db,
		DataDir:       t.TempDir(),
		SSHConfigPath: cfgPath,
	})
	if err != nil {
		t.Fatalf("projects.New: %v", err)
	}
	for _, opt := range []string{
		"ProxyCommand=nc %h %p",
		"LocalCommand=calc.exe",
		"PermitLocalCommand=yes",
		"Include=/tmp/evil",
		"Match=all",
		"RemoteCommand=sh",
		"KnownHostsCommand=/bin/true",
		"PKCS11Provider=/tmp/evil.so",
		"SecurityKeyProvider=/tmp/sk.so",
	} {
		_, err := svc.UpsertSSHEnvironment(ctx, rpcv1.EnvSSHUpsertParams{
			Label: "blocked",
			SSHConfig: projects.SSHConfig{
				Host:       "10.0.0.1",
				SSHOptions: []string{opt},
			},
		})
		if !errors.Is(err, projects.ErrForbiddenSSH) {
			t.Fatalf("UpsertSSHEnvironment(%q) err = %v, want ErrForbiddenSSH", opt, err)
		}
	}

	args, err := projects.BuildSSHExecArgs(cands[0].Config, "/srv/app's", []string{"git", "status"})
	if err != nil {
		t.Fatalf("BuildSSHExecArgs: %v", err)
	}
	if !slices.Contains(args, "-T") || !slices.Contains(args, "BatchMode=yes") || !slices.Contains(args, "deploy@10.0.0.12") {
		t.Fatalf("BuildSSHExecArgs = %v", args)
	}
	last := args[len(args)-1]
	if !strings.Contains(last, `cd -- '/srv/app'\''s' && 'git' 'status'`) {
		t.Fatalf("unexpected remote command quoting: %q", last)
	}
}

func TestStableMonogramPalette(t *testing.T) {
	taken := map[string]struct{}{"NW": {}}
	if got := projects.SuggestMonogram("NeoWarp", taken); got == "NW" || len(got) != 2 {
		t.Fatalf("SuggestMonogram collision fallback = %q", got)
	}
	if got := projects.SuggestMonogram("项目空间", nil); got != "项" {
		t.Fatalf("SuggestMonogram CJK = %q, want 项", got)
	}
}

func TestAddProjectCreateGuardsNestedGitAndExistingDir(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", root)
	db := openProjectsTestDB(t)
	svc, err := projects.New(ctx, projects.Options{
		DB:      db,
		DataDir: filepath.Join(root, "data"),
	})
	if err != nil {
		t.Fatalf("projects.New: %v", err)
	}

	existingRepo := filepath.Join(root, "metis-pi")
	initGitRepoFixture(t, existingRepo)

	if _, err := svc.AddProject(ctx, rpcv1.ProjectAddParams{
		Mode:      projects.AddModeCreate,
		ParentDir: existingRepo,
		Name:      "metis",
		Kind:      projects.ProjectKindGit,
	}); !errors.Is(err, projects.ErrConflict) {
		t.Fatalf("AddProject(create inside git repo) err = %v, want ErrConflict", err)
	}
	if _, statErr := os.Stat(filepath.Join(existingRepo, "metis")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("nested directory must not be created inside existing git repo; statErr = %v", statErr)
	}

	cleanParent := filepath.Join(root, "clean-parent")
	existingChild := filepath.Join(cleanParent, "already-there")
	if err := os.MkdirAll(existingChild, 0o755); err != nil {
		t.Fatalf("mkdir existing child: %v", err)
	}
	if _, err := svc.AddProject(ctx, rpcv1.ProjectAddParams{
		Mode:      projects.AddModeCreate,
		ParentDir: cleanParent,
		Name:      "already-there",
		Kind:      projects.ProjectKindGit,
	}); !errors.Is(err, projects.ErrConflict) {
		t.Fatalf("AddProject(create over existing dir) err = %v, want ErrConflict", err)
	}
	if _, statErr := os.Stat(filepath.Join(existingChild, ".git")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("git init must not run inside pre-existing directory; statErr = %v", statErr)
	}

	created, err := svc.AddProject(ctx, rpcv1.ProjectAddParams{
		Mode:      projects.AddModeCreate,
		ParentDir: cleanParent,
		Name:      "brand-new",
		Kind:      projects.ProjectKindGit,
	})
	if err != nil {
		t.Fatalf("AddProject(create in clean parent): %v", err)
	}
	wantPath := filepath.Join(cleanParent, "brand-new")
	if created.MainWorkspace.Path != wantPath || created.Project.Kind != projects.ProjectKindGit {
		t.Fatalf("created = %+v, want git project at %q", created, wantPath)
	}
}

func TestEnvFileOpCRUDAndContainmentGuards(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db := openProjectsTestDB(t)
	svc, err := projects.New(ctx, projects.Options{
		DB:      db,
		DataDir: filepath.Join(root, "data"),
	})
	if err != nil {
		t.Fatalf("projects.New: %v", err)
	}
	projDir := filepath.Join(root, "workspace")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	subDir := filepath.Join(projDir, "docs")
	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:    projects.EnvLocalID,
		RootPath: projDir,
		Op:       projects.FileOpCreateDir,
		Path:     subDir,
	}); err != nil {
		t.Fatalf("EnvFileOp(create_dir): %v", err)
	}
	fileA := filepath.Join(subDir, "note.md")
	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:    projects.EnvLocalID,
		RootPath: projDir,
		Op:       projects.FileOpCreateFile,
		Path:     fileA,
	}); err != nil {
		t.Fatalf("EnvFileOp(create_file): %v", err)
	}
	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:    projects.EnvLocalID,
		RootPath: projDir,
		Op:       projects.FileOpCreateFile,
		Path:     fileA,
	}); !errors.Is(err, projects.ErrConflict) {
		t.Fatalf("duplicate create_file err = %v, want ErrConflict", err)
	}

	fileB := filepath.Join(subDir, "guide.md")
	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:    projects.EnvLocalID,
		RootPath: projDir,
		Op:       projects.FileOpRename,
		Path:     fileA,
		NewPath:  fileB,
	}); err != nil {
		t.Fatalf("EnvFileOp(rename): %v", err)
	}
	if _, err := os.Stat(fileB); err != nil {
		t.Fatalf("renamed file missing: %v", err)
	}

	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:     projects.EnvLocalID,
		RootPath:  projDir,
		Op:        projects.FileOpDelete,
		Path:      projDir,
		Recursive: true,
	}); !errors.Is(err, projects.ErrInvalidArgument) {
		t.Fatalf("delete root err = %v, want ErrInvalidArgument", err)
	}
	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:    projects.EnvLocalID,
		RootPath: projDir,
		Op:       projects.FileOpCreateFile,
		Path:     filepath.Join(root, "escape.txt"),
	}); !errors.Is(err, projects.ErrInvalidArgument) {
		t.Fatalf("escape create err = %v, want ErrInvalidArgument", err)
	}

	if _, err := svc.EnvFileOp(ctx, rpcv1.EnvFileOpParams{
		EnvID:     projects.EnvLocalID,
		RootPath:  projDir,
		Op:        projects.FileOpDelete,
		Path:      subDir,
		Recursive: true,
	}); err != nil {
		t.Fatalf("EnvFileOp(delete dir): %v", err)
	}
	if _, err := os.Stat(subDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted dir still exists: %v", err)
	}
}
