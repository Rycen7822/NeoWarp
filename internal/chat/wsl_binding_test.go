package chat

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type fakeWSLAdapter struct {
	mu           sync.Mutex
	openedCfgs   []adapters.SessionConfig
	probedScopes []catalog.Scope
	openedCh     chan adapters.SessionConfig
}

func (a *fakeWSLAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "fake-wsl", Provider: "codex"}
}

func (a *fakeWSLAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	a.mu.Lock()
	a.openedCfgs = append(a.openedCfgs, cfg)
	a.mu.Unlock()
	if a.openedCh != nil {
		a.openedCh <- cfg
	}
	return &fakeWSLLiveSession{id: "prov-" + cfg.WSLDistro, onEvent: cfg.OnEvent}, nil
}

func (a *fakeWSLAdapter) ProbeModels(_ context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
	a.mu.Lock()
	a.probedScopes = append(a.probedScopes, scope)
	a.mu.Unlock()
	modelID := "local-model"
	if scope.WSLDistro != "" {
		modelID = "wsl-" + scope.WSLDistro + "-model"
	}
	return catalog.ProbeResult{
		Models:       []catalog.ModelInfo{{ID: modelID}},
		DefaultModel: modelID,
	}, nil
}

type fakeWSLLiveSession struct {
	id      string
	onEvent func(adapters.SessionEvent)
}

func (s *fakeWSLLiveSession) SessionID() string { return s.id }

func (s *fakeWSLLiveSession) Send(_ context.Context, _ adapters.PromptRequest) error {
	if s.onEvent != nil {
		s.onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, SessionID: s.id})
	}
	return nil
}

func (s *fakeWSLLiveSession) Interrupt(context.Context) error { return nil }

func (s *fakeWSLLiveSession) SetModel(context.Context, string, string) error { return nil }

func (s *fakeWSLLiveSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}

func (s *fakeWSLLiveSession) Close(context.Context) error { return nil }

func openChatTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "chat.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA foreign_keys=ON;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	return db
}

func TestSessionWorkspaceEnvBindingAndWSLPassthrough(t *testing.T) {
	ctx := context.Background()
	db := openChatTestDB(t)
	nowRaw := "2026-12-19T12:00:00.000000000Z"
	for _, stmt := range []string{
		`INSERT INTO runtime_environments (id, kind, label, wsl_distro, created_at, updated_at)
		 VALUES ('wsl:Fedora', 'wsl', 'Fedora', 'Fedora', '` + nowRaw + `', '` + nowRaw + `')`,
		`INSERT INTO projects (id, display_name, kind, created_at, updated_at)
		 VALUES ('proj-1', 'Demo', 'git', '` + nowRaw + `', '` + nowRaw + `')`,
		`INSERT INTO project_host_setups (id, project_id, env_id, root_path, created_at, updated_at)
		 VALUES ('setup-1', 'proj-1', 'wsl:Fedora', '/home/dev/demo', '` + nowRaw + `', '` + nowRaw + `')`,
		`INSERT INTO workspaces (id, project_id, host_setup_id, env_id, path, last_activity_at, created_at)
		 VALUES ('ws-fedora', 'proj-1', 'setup-1', 'wsl:Fedora', '/home/dev/demo', '` + nowRaw + `', '` + nowRaw + `')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed workspace fixture: %v", err)
		}
	}

	fake := &fakeWSLAdapter{openedCh: make(chan adapters.SessionConfig, 4)}
	svc, err := NewService(ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(t.TempDir(), "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return fake, nil },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	wslSnap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-wsl-env",
		WorkspaceID:  "ws-ubuntu",
		EnvID:        "wsl:Ubuntu-24.04",
		WorkspaceDir: "/home/dev/repo",
		ProviderKind: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(env_id): %v", err)
	}
	if wslSnap.Session.WorkspaceID != "ws-ubuntu" || wslSnap.Session.EnvID != "wsl:Ubuntu-24.04" {
		t.Fatalf("persisted WSL session binding = %+v", wslSnap.Session)
	}

	distroOnlySnap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-wsl-distro",
		WSLDistro:    "Debian",
		WorkspaceDir: "/home/dev/debian",
		ProviderKind: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(wsl_distro): %v", err)
	}
	if distroOnlySnap.Session.EnvID != "wsl:Debian" {
		t.Fatalf("expected env_id derived from wsl_distro, got %q", distroOnlySnap.Session.EnvID)
	}

	wsLookupSnap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-ws-lookup",
		WorkspaceID:  "ws-fedora",
		WorkspaceDir: "/home/dev/demo",
		ProviderKind: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(workspace_id lookup): %v", err)
	}
	if wsLookupSnap.Session.EnvID != "wsl:Fedora" {
		t.Fatalf("expected env_id resolved from workspaces table, got %q", wsLookupSnap.Session.EnvID)
	}

	localSnap, err := svc.CreateSession(ctx, CreateSessionRequest{
		ID:           "s-local",
		WorkspaceDir: `D:\dev\NeoWarp`,
		ProviderKind: "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession(local): %v", err)
	}
	if localSnap.Session.EnvID != "local" || localSnap.Session.WorkspaceID != "" {
		t.Fatalf("local session defaults = %+v", localSnap.Session)
	}

	listed, err := svc.ListSessions(ctx, ListSessionsRequest{})
	if err != nil || len(listed) != 4 {
		t.Fatalf("ListSessions = (%d, %v)", len(listed), err)
	}
	byID := make(map[string]string, len(listed))
	for _, s := range listed {
		byID[s.ID] = s.WorkspaceID + "|" + s.EnvID
	}
	if byID["s-wsl-env"] != "ws-ubuntu|wsl:Ubuntu-24.04" ||
		byID["s-wsl-distro"] != "|wsl:Debian" ||
		byID["s-ws-lookup"] != "ws-fedora|wsl:Fedora" ||
		byID["s-local"] != "|local" {
		t.Fatalf("ListSessions workspace/env mismatch: %+v", byID)
	}

	if _, err := svc.Send(ctx, SendRequest{SessionID: "s-wsl-env", Text: "hello"}); err != nil {
		t.Fatalf("Send WSL: %v", err)
	}
	select {
	case cfg := <-fake.openedCh:
		if cfg.WSLDistro != "Ubuntu-24.04" || cfg.CWD != "/home/dev/repo" {
			t.Fatalf("live Open SessionConfig = %+v, want WSLDistro=Ubuntu-24.04 CWD=/home/dev/repo", cfg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WSL live adapter Open")
	}

	localModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex"})
	if err != nil || localModels.ScopeKey != "codex" || localModels.Models[0].ID != "local-model" {
		t.Fatalf("ListModels local = (%+v, %v)", localModels, err)
	}
	ubuntuModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex", EnvID: "wsl:Ubuntu-24.04"})
	if err != nil || ubuntuModels.ScopeKey != "wsl:Ubuntu-24.04::codex" || ubuntuModels.Models[0].ID != "wsl-Ubuntu-24.04-model" {
		t.Fatalf("ListModels ubuntu = (%+v, %v)", ubuntuModels, err)
	}
	debianModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex", WSLDistro: "Debian"})
	if err != nil || debianModels.ScopeKey != "wsl:Debian::codex" || debianModels.Models[0].ID != "wsl-Debian-model" {
		t.Fatalf("ListModels debian = (%+v, %v)", debianModels, err)
	}
	fedoraModels, err := svc.ListModels(ctx, ListModelsRequest{AgentKind: "codex", WorkspaceID: "ws-fedora"})
	if err != nil || fedoraModels.ScopeKey != "wsl:Fedora::codex" || fedoraModels.Models[0].ID != "wsl-Fedora-model" {
		t.Fatalf("ListModels fedora via workspace_id = (%+v, %v)", fedoraModels, err)
	}
}
