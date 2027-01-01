package bots

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

func openBotsManagerTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "bots.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA synchronous=OFF;", "PRAGMA foreign_keys=ON;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	return db
}

func TestManagerCreateListUpdateAndDefaults(t *testing.T) {
	ctx := context.Background()
	db := openBotsManagerTestDB(t)
	botsRoot := filepath.Join(t.TempDir(), "bots")
	now := time.Date(2026, 12, 18, 6, 45, 0, 0, time.UTC)
	mgr := NewManager(db, botsRoot, func() time.Time { return now })

	created, err := mgr.Create(ctx, CreateRequest{
		Slug:       "reviewer",
		Agent:      "codex",
		TemplateID: "code-reviewer",
		CLIHomeOverrides: map[string]string{
			"CODEX_HOME": `D:\dev\tool_home\codex`,
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Name != "Code Reviewer" || created.PermissionMode != "ask" || created.AllowWorkerApprovals {
		t.Fatalf("unexpected defaults: %+v", created)
	}
	if created.CLIHomeOverrides["CODEX_HOME"] != `D:\dev\tool_home\codex` {
		t.Fatalf("CLIHomeOverrides not preserved: %+v", created.CLIHomeOverrides)
	}
	soulBytes, err := os.ReadFile(filepath.Join(created.Folder, "SOUL.md"))
	if err != nil || !strings.Contains(string(soulBytes), "# Code Reviewer") {
		t.Fatalf("template SOUL.md missing: (%q, %v)", string(soulBytes), err)
	}
	if _, err := mgr.Create(ctx, CreateRequest{Slug: "reviewer", Agent: "codex"}); !errors.Is(err, ErrBotSlugExists) {
		t.Fatalf("expected ErrBotSlugExists on duplicate slug, got %v", err)
	}

	userSoul := "# Code Reviewer\n\nCustom user rule.\n"
	if err := os.WriteFile(filepath.Join(created.Folder, "SOUL.md"), []byte(userSoul), 0o600); err != nil {
		t.Fatalf("edit SOUL.md: %v", err)
	}
	newName := "Strict Reviewer"
	allowWorker := true
	paused := true
	now = now.Add(time.Minute)
	updated, err := mgr.Update(ctx, created.ID, UpdateRequest{
		Name:                 &newName,
		AllowWorkerApprovals: &allowWorker,
		Paused:               &paused,
		ReplaceCLIOverrides:  true,
		CLIHomeOverrides:     map[string]string{"PI_CODING_AGENT_DIR": `D:\dev\tool_home\pi`},
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Name != newName || !updated.AllowWorkerApprovals || !updated.Paused {
		t.Fatalf("unexpected updated bot: %+v", updated)
	}
	if updated.CLIHomeOverrides["PI_CODING_AGENT_DIR"] != `D:\dev\tool_home\pi` {
		t.Fatalf("updated CLIHomeOverrides mismatch: %+v", updated.CLIHomeOverrides)
	}
	soulAfter, _ := os.ReadFile(filepath.Join(created.Folder, "SOUL.md"))
	if string(soulAfter) != userSoul {
		t.Fatalf("Update overwrote user SOUL.md: %q", string(soulAfter))
	}
	agentsMD, _ := os.ReadFile(filepath.Join(created.Folder, "AGENTS.md"))
	if !strings.Contains(string(agentsMD), "# Strict Reviewer") {
		t.Fatalf("AGENTS.md not refreshed on Update: %q", string(agentsMD))
	}

	listed, err := mgr.List(ctx)
	if err != nil || len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("List = (%+v, %v)", listed, err)
	}

	if _, err := mgr.Update(ctx, created.Slug, UpdateRequest{Name: &newName}); err != nil {
		t.Fatalf("Update via slug: %v", err)
	}
	if _, err := mgr.SyncSkills(ctx, created.Slug, "windows"); err != nil {
		t.Fatalf("SyncSkills via slug: %v", err)
	}
	mgr.mu.Lock()
	lockCount := len(mgr.locks)
	_, hasCanonical := mgr.locks[created.ID]
	mgr.mu.Unlock()
	if lockCount != 1 || !hasCanonical {
		t.Fatalf("expected ID and slug operations to share canonical lock, got count=%d canonical=%v", lockCount, hasCanonical)
	}
}

func TestManagerDeleteSafeTeardownAndForeignHomeRefusal(t *testing.T) {
	ctx := context.Background()
	db := openBotsManagerTestDB(t)
	botsRoot := filepath.Join(t.TempDir(), "bots")
	now := time.Date(2026, 12, 18, 6, 50, 0, 0, time.UTC)
	mgr := NewManager(db, botsRoot, func() time.Time { return now })

	bot, err := mgr.Create(ctx, CreateRequest{
		Slug:  "helper",
		Name:  "Helper",
		Agent: "antigravity",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	ts := now.Format(tsFormat)
	if _, err := db.Exec(
		`INSERT INTO bot_items (uid, bot_id, number, title, last_activity_at, created_at, updated_at)
		 VALUES ('item-1', ?, 1, 'Check CI', ?, ?, ?)`, bot.ID, ts, ts, ts,
	); err != nil {
		t.Fatalf("seed child item: %v", err)
	}

	botJSONPath := filepath.Join(bot.Folder, "bot.json")
	origBotJSON, err := os.ReadFile(botJSONPath)
	if err != nil {
		t.Fatalf("read bot.json: %v", err)
	}
	if err := os.WriteFile(botJSONPath, []byte(`{"id":"bot-foreign"}`), 0o600); err != nil {
		t.Fatalf("tamper bot.json: %v", err)
	}
	if err := mgr.Delete(ctx, bot.ID, true); !errors.Is(err, home.ErrHomeNotOwned) {
		t.Fatalf("Delete on foreign-owned home = %v, want ErrHomeNotOwned", err)
	}
	if _, err := mgr.Get(ctx, bot.ID); err != nil {
		t.Fatalf("failed ownership check must not delete DB row: %v", err)
	}
	if _, err := os.Stat(bot.Folder); err != nil {
		t.Fatalf("failed ownership check must not delete folder: %v", err)
	}

	if err := os.WriteFile(botJSONPath, origBotJSON, 0o600); err != nil {
		t.Fatalf("restore bot.json: %v", err)
	}
	if err := mgr.Delete(ctx, bot.ID, true); err != nil {
		t.Fatalf("Delete owned bot: %v", err)
	}
	if _, err := mgr.Get(ctx, bot.ID); !errors.Is(err, ErrBotNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrBotNotFound", err)
	}
	if _, err := os.Stat(bot.Folder); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected bot folder deleted, err=%v", err)
	}
	var itemCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM bot_items WHERE bot_id = ?`, bot.ID).Scan(&itemCount); err != nil || itemCount != 0 {
		t.Fatalf("expected cascaded bot_items delete, count=%d err=%v", itemCount, err)
	}
}

func TestManagerCreateCleansUpFolderOnDBError(t *testing.T) {
	ctx := context.Background()
	db := openBotsManagerTestDB(t)
	botsRoot := filepath.Join(t.TempDir(), "bots")
	now := time.Date(2026, 12, 18, 6, 55, 0, 0, time.UTC)
	ts := now.Format(tsFormat)
	if _, err := db.Exec(
		`INSERT INTO bots (id, slug, name, agent, folder, created_at, updated_at)
		 VALUES ('bot-existing', 'taken-slug', 'Taken', 'codex', 'other', ?, ?)`, ts, ts,
	); err != nil {
		t.Fatalf("seed conflicting slug: %v", err)
	}
	mgr := NewManager(db, botsRoot, func() time.Time { return now })
	if _, err := mgr.Create(ctx, CreateRequest{Slug: "taken-slug", Agent: "codex"}); !errors.Is(err, ErrBotSlugExists) {
		t.Fatalf("expected ErrBotSlugExists, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(botsRoot, "taken-slug")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected reserved folder cleaned up on DB conflict, err=%v", err)
	}
}

func TestManagerAutonomyFieldsPersistAndPartialUpdate(t *testing.T) {
	ctx := context.Background()
	db := openBotsManagerTestDB(t)
	now := time.Date(2026, 12, 18, 7, 15, 0, 0, time.UTC)
	mgr := NewManager(db, filepath.Join(t.TempDir(), "bots"), func() time.Time { return now })

	created, err := mgr.Create(ctx, CreateRequest{
		Slug:                 "auto-bot",
		Name:                 "Auto Bot",
		Agent:                "codex",
		LookAroundEnabled:    true,
		TidyUpEnabled:        false,
		SkillLearningEnabled: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !created.LookAroundEnabled || created.TidyUpEnabled || !created.SkillLearningEnabled {
		t.Fatalf("Create autonomy flags mismatch: %+v", created)
	}
	got, err := mgr.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !got.LookAroundEnabled || got.TidyUpEnabled || !got.SkillLearningEnabled {
		t.Fatalf("Get autonomy flags mismatch: %+v", got)
	}

	tidyOn := true
	updated, err := mgr.Update(ctx, created.ID, UpdateRequest{TidyUpEnabled: &tidyOn})
	if err != nil {
		t.Fatalf("Update(TidyUpEnabled): %v", err)
	}
	if !updated.LookAroundEnabled || !updated.TidyUpEnabled || !updated.SkillLearningEnabled {
		t.Fatalf("partial Update must preserve unspecified autonomy flags: %+v", updated)
	}

	lookOff := false
	learnOff := false
	updated2, err := mgr.Update(ctx, created.ID, UpdateRequest{
		LookAroundEnabled:    &lookOff,
		SkillLearningEnabled: &learnOff,
	})
	if err != nil {
		t.Fatalf("Update(disable two): %v", err)
	}
	if updated2.LookAroundEnabled || !updated2.TidyUpEnabled || updated2.SkillLearningEnabled {
		t.Fatalf("expected only LookAround/SkillLearning disabled: %+v", updated2)
	}

	listed, err := mgr.List(ctx)
	if err != nil || len(listed) != 1 || listed[0].LookAroundEnabled || !listed[0].TidyUpEnabled || listed[0].SkillLearningEnabled {
		t.Fatalf("List autonomy flags mismatch: (%+v, %v)", listed, err)
	}
}

func TestManagerPiBotDefaultsToFullAccess(t *testing.T) {
	ctx := context.Background()
	db := openBotsManagerTestDB(t)
	now := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	mgr := NewManager(db, filepath.Join(t.TempDir(), "bots"), func() time.Time { return now })

	piBot, err := mgr.Create(ctx, CreateRequest{Slug: "pi-helper", Agent: "pi"})
	if err != nil {
		t.Fatalf("Create(pi): %v", err)
	}
	if piBot.PermissionMode != "full-access" {
		t.Fatalf("pi bot PermissionMode = %q, want full-access", piBot.PermissionMode)
	}

	codexBot, err := mgr.Create(ctx, CreateRequest{Slug: "codex-helper", Agent: "codex"})
	if err != nil || codexBot.PermissionMode != "ask" {
		t.Fatalf("Create(codex) = (%+v, %v)", codexBot, err)
	}
	piAgent := "pi"
	switched, err := mgr.Update(ctx, codexBot.ID, UpdateRequest{Agent: &piAgent})
	if err != nil || switched.PermissionMode != "full-access" {
		t.Fatalf("Update(agent=pi) = (%+v, %v), want full-access", switched, err)
	}
}

func TestManagerBotWorkEnvCRUDDiscoveryAndOverlay(t *testing.T) {
	ctx := context.Background()
	db := openBotsManagerTestDB(t)
	now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	mgr := NewManager(db, filepath.Join(t.TempDir(), "bots"), func() time.Time { return now })

	created, err := mgr.Create(ctx, CreateRequest{
		Slug:       "wsl-ml",
		Name:       "WSL ML Bot",
		Agent:      "pi",
		EnvID:      "wsl:Ubuntu-24.04",
		WorkingDir: `\\wsl.localhost\Ubuntu-24.04\home\xu\proj`,
		RuntimeEnv: "conda:ml",
	})
	if err != nil {
		t.Fatalf("Create(wsl): %v", err)
	}
	if created.EnvID != "wsl:Ubuntu-24.04" || created.WorkingDir != "/home/xu/proj" || created.RuntimeEnv != "conda:ml" {
		t.Fatalf("unexpected created work env: %+v", created)
	}

	if _, err := mgr.Create(ctx, CreateRequest{
		Slug:  "bad-env",
		Agent: "codex",
		EnvID: "ssh:remote",
	}); !errors.Is(err, ErrInvalidWorkEnv) {
		t.Fatalf("invalid env err = %v, want ErrInvalidWorkEnv", err)
	}
	if _, err := mgr.Create(ctx, CreateRequest{
		Slug:       "bad-rt",
		Agent:      "codex",
		RuntimeEnv: "poetry:ml",
	}); !errors.Is(err, ErrInvalidRuntimeEnv) {
		t.Fatalf("invalid runtime err = %v, want ErrInvalidRuntimeEnv", err)
	}

	fakeWSLRoot := t.TempDir()
	projHost := filepath.Join(fakeWSLRoot, "home", "xu", "proj")
	if err := os.MkdirAll(filepath.Join(projHost, ".venv", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(projHost, "uv.lock"), []byte("version = 1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(projHost, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	condaML := filepath.Join(fakeWSLRoot, "home", "xu", "miniconda3", "envs", "ml")
	if err := os.MkdirAll(filepath.Join(condaML, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fakeWSLRoot, "home", "xu", "miniconda3", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(fakeWSLRoot, "home", "xu", "miniconda3", "bin", "conda"), []byte("#!/bin/sh\n"), 0o755)

	opts := RuntimeEnvDiscoveryOptions{WSLRoot: fakeWSLRoot}
	found := DiscoverRuntimeEnvs("wsl:Ubuntu-24.04", "/home/xu/proj", opts)
	specs := map[string]bool{}
	for _, f := range found {
		specs[f.Spec] = true
	}
	if !specs["uv:/home/xu/proj/.venv"] || !specs["conda:ml"] || !specs["conda:base"] {
		t.Fatalf("WSL discovered runtime envs = %+v", found)
	}

	cEnv, cPath := ResolveRuntimeEnvOverlay("wsl:Ubuntu-24.04", "/home/xu/proj", "conda:ml", opts)
	if cEnv["CONDA_DEFAULT_ENV"] != "ml" || cEnv["CONDA_PREFIX"] != "/home/xu/miniconda3/envs/ml" {
		t.Fatalf("conda overlay = %+v", cEnv)
	}
	if len(cPath) != 1 || cPath[0] != "/home/xu/miniconda3/envs/ml/bin" {
		t.Fatalf("conda path prepend = %v", cPath)
	}

	uEnv, uPath := ResolveRuntimeEnvOverlay("wsl:Ubuntu-24.04", "/home/xu/proj", "uv:.venv", opts)
	if uEnv["VIRTUAL_ENV"] != "/home/xu/proj/.venv" || uEnv["UV_PROJECT_ENVIRONMENT"] != "/home/xu/proj/.venv" {
		t.Fatalf("uv overlay = %+v", uEnv)
	}
	if len(uPath) != 1 || uPath[0] != "/home/xu/proj/.venv/bin" {
		t.Fatalf("uv path prepend = %v", uPath)
	}

	localEnv := ""
	localWD := filepath.Join(t.TempDir(), "win-work")
	localRT := "uv:.venv"
	updated, err := mgr.Update(ctx, created.ID, UpdateRequest{
		EnvID:      &localEnv,
		WorkingDir: &localWD,
		RuntimeEnv: &localRT,
	})
	if err != nil {
		t.Fatalf("Update(local): %v", err)
	}
	if updated.EnvID != "" || updated.WorkingDir != filepath.Clean(localWD) || updated.RuntimeEnv != "uv:.venv" {
		t.Fatalf("updated work env = %+v", updated)
	}

	if got := DefaultWSLBotWorkingDir("wsl:Ubuntu-24.04", created.ID, opts); got != "/home/xu/neowarp/bot/"+created.ID {
		t.Fatalf("DefaultWSLBotWorkingDir(wslRoot) = %q, want /home/xu/neowarp/bot/%s", got, created.ID)
	}
	EnsureWSLBotWorkingDir("wsl:Ubuntu-24.04", "/home/xu/neowarp/bot/"+created.ID, opts)
	if info, err := os.Stat(filepath.Join(opts.WSLRoot, "home", "xu", "neowarp", "bot", created.ID)); err != nil || !info.IsDir() {
		t.Fatalf("EnsureWSLBotWorkingDir did not create dir: err=%v", err)
	}
	if err := os.MkdirAll(filepath.Join(opts.WSLRoot, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(opts.WSLRoot, "home", "alice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.WSLRoot, "etc", "wsl.conf"), []byte("[user]\ndefault=xu\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DefaultWSLBotWorkingDir("wsl:Ubuntu-24.04", created.ID, opts); got != "/home/xu/neowarp/bot/"+created.ID {
		t.Fatalf("DefaultWSLBotWorkingDir(wsl.conf) = %q, want /home/xu/neowarp/bot/%s", got, created.ID)
	}
	if got := DefaultWSLBotWorkingDir("wsl:NonexistentDistro999", created.ID, RuntimeEnvDiscoveryOptions{}); got != "~/neowarp/bot/"+created.ID {
		t.Fatalf("DefaultWSLBotWorkingDir(fallback) = %q, want ~/neowarp/bot/%s", got, created.ID)
	}
	if d, gp, ok := ParseWSLUNCPath(`\\wsl.localhost\Ubuntu-24.04-F\home\xu\proj`); !ok || d != "Ubuntu-24.04-F" || gp != "/home/xu/proj" {
		t.Fatalf("ParseWSLUNCPath = (%q, %q, %v)", d, gp, ok)
	}
}

func TestManagerUpdatePartialAndReplaceCLIHomeOverrides(t *testing.T) {
	ctx := context.Background()
	db := openBotsManagerTestDB(t)
	now := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	mgr := NewManager(db, filepath.Join(t.TempDir(), "bots"), func() time.Time { return now })

	created, err := mgr.Create(ctx, CreateRequest{
		Slug:  "overrides-bot",
		Name:  "Overrides Bot",
		Agent: "codex",
		CLIHomeOverrides: map[string]string{
			"codex": "/c1",
			"agui":  "https://old.example/agui",
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	readBotJSONOverrides := func(folder string) map[string]string {
		t.Helper()
		raw, rerr := os.ReadFile(filepath.Join(folder, "bot.json"))
		if rerr != nil {
			t.Fatalf("read bot.json: %v", rerr)
		}
		var cfg home.BotConfig
		if uerr := json.Unmarshal(raw, &cfg); uerr != nil {
			t.Fatalf("unmarshal bot.json: %v", uerr)
		}
		return cfg.CLIHomeOverrides
	}

	updated, err := mgr.Update(ctx, created.ID, UpdateRequest{
		CLIHomeOverrides: map[string]string{
			"agui": "  https://new.example/agui  ",
			"pi":   "/p1",
		},
	})
	if err != nil {
		t.Fatalf("Update(partial merge): %v", err)
	}
	for label, got := range map[string]map[string]string{
		"returned": updated.CLIHomeOverrides,
		"bot.json": readBotJSONOverrides(created.Folder),
	} {
		if got["codex"] != "/c1" || got["agui"] != "https://new.example/agui" || got["pi"] != "/p1" || len(got) != 3 {
			t.Fatalf("%s CLIHomeOverrides = %+v", label, got)
		}
	}
	reloaded, err := mgr.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if reloaded.CLIHomeOverrides["codex"] != "/c1" || reloaded.CLIHomeOverrides["agui"] != "https://new.example/agui" ||
		reloaded.CLIHomeOverrides["pi"] != "/p1" {
		t.Fatalf("reloaded CLIHomeOverrides = %+v", reloaded.CLIHomeOverrides)
	}

	removed, err := mgr.Update(ctx, created.ID, UpdateRequest{
		CLIHomeOverrides: map[string]string{"pi": "   "},
	})
	if err != nil {
		t.Fatalf("Update(partial remove): %v", err)
	}
	if _, exists := removed.CLIHomeOverrides["pi"]; exists ||
		removed.CLIHomeOverrides["codex"] != "/c1" || removed.CLIHomeOverrides["agui"] != "https://new.example/agui" {
		t.Fatalf("after partial remove CLIHomeOverrides = %+v", removed.CLIHomeOverrides)
	}

	sameName := "Overrides Bot"
	unchanged, err := mgr.Update(ctx, created.ID, UpdateRequest{Name: &sameName})
	if err != nil {
		t.Fatalf("Update(no overrides): %v", err)
	}
	if unchanged.CLIHomeOverrides["codex"] != "/c1" || unchanged.CLIHomeOverrides["agui"] != "https://new.example/agui" {
		t.Fatalf("update without overrides must preserve existing map: %+v", unchanged.CLIHomeOverrides)
	}

	cleared, err := mgr.Update(ctx, created.ID, UpdateRequest{ReplaceCLIOverrides: true})
	if err != nil {
		t.Fatalf("Update(replace empty): %v", err)
	}
	if len(cleared.CLIHomeOverrides) != 0 || len(readBotJSONOverrides(created.Folder)) != 0 {
		t.Fatalf("replace with empty map must clear overrides: returned=%+v disk=%+v",
			cleared.CLIHomeOverrides, readBotJSONOverrides(created.Folder))
	}
}

func TestManagerSyncSkillsIsolatesPluginSkillsToBotOwnedDirs(t *testing.T) {
	ctx := context.Background()
	db := openBotsManagerTestDB(t)
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	wslRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wslRoot, "home", "xu"), 0o755); err != nil {
		t.Fatalf("mkdir wsl home: %v", err)
	}
	projectDir := t.TempDir()
	pluginSkillDir := filepath.Join(dataDir, "plugins", "bots", "demo", "skills", "demo-bridge")
	if err := os.MkdirAll(pluginSkillDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin skill: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(pluginSkillDir, "SKILL.md"),
		[]byte("---\nname: demo-bridge\ndescription: \"Demo\"\n---\n# Demo\n"),
		0o600,
	); err != nil {
		t.Fatalf("write plugin SKILL.md: %v", err)
	}

	mgr := NewManager(db, filepath.Join(dataDir, "bots"), func() time.Time { return now })
	mgr.wslOpts = RuntimeEnvDiscoveryOptions{WSLRoot: wslRoot}

	enabled := true
	mgr.SetExtraSkillDirsProvider(func(context.Context) []string {
		if !enabled {
			return nil
		}
		return []string{pluginSkillDir}
	})

	localBot, err := mgr.Create(ctx, CreateRequest{Slug: "local-bot", Agent: "agy"})
	if err != nil {
		t.Fatalf("Create(local): %v", err)
	}
	projectBot, err := mgr.Create(ctx, CreateRequest{Slug: "proj-bot", Agent: "agy", WorkingDir: projectDir})
	if err != nil {
		t.Fatalf("Create(project): %v", err)
	}
	wslBot, err := mgr.Create(ctx, CreateRequest{Slug: "wsl-bot", Agent: "agy", EnvID: "wsl:Ubuntu-24.04"})
	if err != nil {
		t.Fatalf("Create(wsl): %v", err)
	}
	wslHostDir := DefaultWSLBotWorkingHostDir(wslBot.EnvID, wslBot.ID, mgr.wslOpts)
	if wslHostDir == "" {
		t.Fatal("expected non-empty DefaultWSLBotWorkingHostDir")
	}
	if err := os.MkdirAll(wslHostDir, 0o755); err != nil {
		t.Fatalf("mkdir wslHostDir: %v", err)
	}

	mgr.SyncAllSkills(ctx)

	for _, dir := range []string{localBot.Folder, projectBot.Folder, wslBot.Folder, wslHostDir} {
		p := filepath.Join(dir, ".agents", "skills", "demo-bridge", "SKILL.md")
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected plugin skill synced at %s: %v", p, err)
		}
	}
	for _, forbidden := range []string{
		filepath.Join(projectDir, ".agents"),
		filepath.Join(projectDir, ".claude"),
	} {
		if _, err := os.Stat(forbidden); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("must never write bot plugin skills into user project working_dir %s, err=%v", forbidden, err)
		}
	}

	enabled = false
	mgr.SyncAllSkills(ctx)

	for _, dir := range []string{localBot.Folder, projectBot.Folder, wslBot.Folder, wslHostDir} {
		p := filepath.Join(dir, ".agents", "skills", "demo-bridge")
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected plugin skill pruned at %s after disable, err=%v", p, err)
		}
	}
}
