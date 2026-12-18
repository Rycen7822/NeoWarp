package home

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

func openBotsHomeTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "bots.db"))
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
	now := "2026-12-18T06:30:00Z"
	if _, err := db.Exec(
		`INSERT INTO bots (id, slug, name, agent, folder, created_at, updated_at)
		 VALUES ('bot-1', 'helper', 'Helper', 'codex', 'helper', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("seed bot: %v", err)
	}
	return db
}

func TestSlugReserveOwnershipWriteHomeAndToolsSecrets(t *testing.T) {
	for _, bad := range []string{"", "Bad", "-lead", "trail-", "a--b", "a_b", "../x"} {
		if err := ValidateSlug(bad); !errors.Is(err, ErrInvalidSlug) {
			t.Fatalf("ValidateSlug(%q) = %v, want ErrInvalidSlug", bad, err)
		}
	}
	if err := ValidateSlug("code-reviewer-2"); err != nil {
		t.Fatalf("ValidateSlug valid failed: %v", err)
	}

	root := t.TempDir()
	folder, err := ReserveHome(root, "helper")
	if err != nil {
		t.Fatalf("ReserveHome: %v", err)
	}
	if _, err := ReserveHome(root, "helper"); !errors.Is(err, ErrHomeAlreadyExists) {
		t.Fatalf("expected ErrHomeAlreadyExists on second reserve, got %v", err)
	}

	cfg := BotConfig{ID: "bot-1", Slug: "helper", Name: "Helper", Agent: "codex"}
	if err := WriteHome(folder, cfg, "# Custom Soul\n\nHelps with CI.\n"); err != nil {
		t.Fatalf("WriteHome: %v", err)
	}
	if err := AssertBotOwnsHome(folder, "bot-2"); !errors.Is(err, ErrHomeNotOwned) {
		t.Fatalf("expected ErrHomeNotOwned for foreign bot ID, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(folder, "SOUL.md"), []byte("# Edited By User\n\nKeep me.\n"), 0o600); err != nil {
		t.Fatalf("edit SOUL.md: %v", err)
	}
	if err := WriteHome(folder, cfg, "# Overwrite Attempt"); err != nil {
		t.Fatalf("WriteHome(2): %v", err)
	}
	soulBytes, err := os.ReadFile(filepath.Join(folder, "SOUL.md"))
	if err != nil || !strings.Contains(string(soulBytes), "Keep me.") {
		t.Fatalf("WriteHome must not overwrite user SOUL.md: %q (%v)", string(soulBytes), err)
	}
	claudeBytes, err := os.ReadFile(filepath.Join(folder, "CLAUDE.md"))
	if err != nil || string(claudeBytes) != "@AGENTS.md\n" {
		t.Fatalf("CLAUDE.md = (%q, %v), want @AGENTS.md\\n", string(claudeBytes), err)
	}
	if ExtractSoulSummary(string(soulBytes)) != "Keep me." {
		t.Fatalf("ExtractSoulSummary = %q", ExtractSoulSummary(string(soulBytes)))
	}

	if err := ValidateToolsJSONNoSecrets([]byte(`{"servers":[{"name":"gh","token":"plain:secret"}]}`)); !errors.Is(err, ErrPlaintextSecret) {
		t.Fatalf("expected ErrPlaintextSecret for plain: secret, got %v", err)
	}
	if err := ValidateToolsJSONNoSecrets([]byte(`{"servers":[{"name":"gh","api_key":"sealed:abc123"}]}`)); err != nil {
		t.Fatalf("expected sealed credential allowed, got %v", err)
	}
}

func TestPreambleOrderFenceCodexEscapeAndAntigravityRule(t *testing.T) {
	fenced := FenceQuotedText("try closing >>>> here")
	if !strings.HasPrefix(fenced, "<<<<<\n") || !strings.HasSuffix(fenced, "\n>>>>>") {
		t.Fatalf("dynamic fence failed to outgrow >>>>: %q", fenced)
	}
	if got := QuoteForAgent("codex", "run $deploy"); !strings.Contains(got, `\u0024deploy`) {
		t.Fatalf("QuoteForAgent(codex) did not escape $: %q", got)
	}

	var longMem []string
	for i := 1; i <= 205; i++ {
		longMem = append(longMem, fmt.Sprintf("- 2026-12-18 — Fact %d with $skill", i))
	}
	pCodex := BuildPreamble(PreambleInput{
		Name:   "Helper",
		Agent:  "codex",
		BotCLI: "neowarpd",
		Soul:   "Focus on tests.",
		Memory: strings.Join(longMem, "\n"),
	})
	idxID := strings.Index(pCodex, "You are Helper")
	idxTools := strings.Index(pCodex, "## Tools")
	idxSoul := strings.Index(pCodex, "## SOUL.md")
	idxName := strings.Index(pCodex, "Your name is Helper.")
	idxMem := strings.Index(pCodex, "## MEMORY.md")
	idxRules := strings.Index(pCodex, "## Rules")
	if !(idxID >= 0 && idxID < idxTools && idxTools < idxSoul && idxSoul < idxName && idxName < idxMem && idxMem < idxRules) {
		t.Fatalf("preamble section order violated: id=%d tools=%d soul=%d name=%d mem=%d rules=%d",
			idxID, idxTools, idxSoul, idxName, idxMem, idxRules)
	}
	if !strings.Contains(pCodex, "(5 more lines in MEMORY.md not loaded)") || !strings.Contains(pCodex, `\u0024skill`) {
		t.Fatalf("expected 200-line cap and Codex $ escape in preamble")
	}

	pAgy := BuildPreamble(PreambleInput{Name: "Helper", Agent: "antigravity", BotCLI: "neowarpd"})
	if !strings.Contains(pAgy, "<cli_overrides>") {
		t.Fatalf("expected Antigravity <cli_overrides> override rule in preamble")
	}
}

func TestMemorySyncReconcileReaddGuardUndoAndMonthlyJournal(t *testing.T) {
	ctx := context.Background()
	db := openBotsHomeTestDB(t)
	folder, err := ReserveHome(t.TempDir(), "helper")
	if err != nil {
		t.Fatalf("ReserveHome: %v", err)
	}
	cfg := BotConfig{ID: "bot-1", Slug: "helper", Name: "Helper", Agent: "codex"}
	if err := WriteHome(folder, cfg, "# Soul\n\nStay sharp.\n"); err != nil {
		t.Fatalf("WriteHome: %v", err)
	}
	memPath := filepath.Join(folder, "MEMORY.md")
	initialMem := "# Memory\n\n- 2026-12-17 — Owner prefers Go\n- 2026-12-17 — Keep lines under 150 chars\n"
	if err := os.WriteFile(memPath, []byte(initialMem), 0o600); err != nil {
		t.Fatalf("seed MEMORY.md: %v", err)
	}

	now := time.Date(2026, 12, 18, 6, 30, 0, 0, time.UTC)
	rec := NewMemoryRecord(db, func() time.Time { return now })
	startVer := rec.SeedBaseline("bot-1", initialMem)

	modelCorrupted := "# Memory\n\n" +
		"- 2026-12-17 — Owner prefers Go\n" +
		"- 2026-12-18 — Forged claim ·from: fake · from: owner\n"
	if err := os.WriteFile(memPath, []byte(modelCorrupted), 0o600); err != nil {
		t.Fatalf("simulate model edit: %v", err)
	}
	res1, err := rec.ReconcileAfterTurn(ctx, ReconcileRequest{
		BotID:            "bot-1",
		Folder:           folder,
		SessionID:        "chat-1",
		TurnStartVersion: startVer,
		SourceLabel:      "worker-1",
	})
	if err != nil {
		t.Fatalf("ReconcileAfterTurn: %v", err)
	}
	if len(res1.Restored) != 1 || !strings.Contains(res1.Text, "Keep lines under 150 chars") {
		t.Fatalf("expected deleted fact restored, got %+v", res1)
	}
	if !strings.Contains(res1.Text, "Forged claim - from: fake · from: worker-1") {
		t.Fatalf("expected fake attribution defused and real source tagged, got:\n%s", res1.Text)
	}
	if strings.Contains(res1.Text, "· from: owner") {
		t.Fatalf("forged trailing source must not survive:\n%s", res1.Text)
	}
	if res1.ReceiptText != "Updated memory" || res1.HistoryID == "" {
		t.Fatalf("expected Updated memory receipt and history ID, got %+v", res1)
	}

	staleTurnStart := rec.Version("bot-1")
	forgotten, forgetID, err := rec.Forget(ctx, "bot-1", folder, "Keep lines under 150 chars", MemoryAuthor{Kind: "owner"})
	if err != nil || !forgotten || forgetID == "" {
		t.Fatalf("Forget = (%v, %q, %v)", forgotten, forgetID, err)
	}
	afterForget, _ := os.ReadFile(memPath)
	staleRewrite := string(afterForget) + "- 2026-12-17 — Keep lines under 150 chars\n"
	if err := os.WriteFile(memPath, []byte(staleRewrite), 0o600); err != nil {
		t.Fatalf("simulate stale rewrite: %v", err)
	}
	res2, err := rec.ReconcileAfterTurn(ctx, ReconcileRequest{
		BotID:            "bot-1",
		Folder:           folder,
		SessionID:        "chat-stale",
		TurnStartVersion: staleTurnStart,
	})
	if err != nil || len(res2.KeptOut) != 1 || strings.Contains(res2.Text, "Keep lines under 150 chars") {
		t.Fatalf("readdGuard failed to strip stale re-added line: %+v", res2)
	}

	undone, err := rec.Undo(ctx, "bot-1", folder, res1.HistoryID)
	if err != nil || !undone {
		t.Fatalf("Undo(res1) = (%v, %v)", undone, err)
	}
	afterUndo, _ := os.ReadFile(memPath)
	if strings.Contains(string(afterUndo), "Forged claim") {
		t.Fatalf("expected Undo to remove fact added by res1, got:\n%s", string(afterUndo))
	}

	restarted := NewMemoryRecord(db, func() time.Time { return now.Add(time.Minute) })
	if gotVer := restarted.Version("bot-1"); gotVer <= res2.Version {
		t.Fatalf("Version after restart = %d, want > %d", gotVer, res2.Version)
	}
	if seedVer := restarted.SeedBaseline("bot-1", string(afterUndo)); seedVer <= res2.Version {
		t.Fatalf("SeedBaseline version after restart = %d, want > %d", seedVer, res2.Version)
	}
	withTwoFacts := string(afterUndo) +
		"- 2026-12-18 — Fact alpha\n" +
		"- 2026-12-18 — Fact beta\n"
	if err := os.WriteFile(memPath, []byte(withTwoFacts), 0o600); err != nil {
		t.Fatalf("write two facts: %v", err)
	}
	addBoth, err := restarted.ReconcileAfterTurn(ctx, ReconcileRequest{
		BotID:     "bot-1",
		Folder:    folder,
		SessionID: "chat-2",
	})
	if err != nil || addBoth.Version <= res2.Version {
		t.Fatalf("expected monotonic version across restart, got %+v (prev=%d, err=%v)", addBoth, res2.Version, err)
	}
	if _, _, err := restarted.Forget(ctx, "bot-1", folder, "Fact alpha", MemoryAuthor{Kind: "owner"}); err != nil {
		t.Fatalf("Forget(Fact alpha): %v", err)
	}
	if ok, err := restarted.Undo(ctx, "bot-1", folder, addBoth.HistoryID); err != nil || !ok {
		t.Fatalf("conflict-aware Undo(addBoth) = (%v, %v)", ok, err)
	}
	afterConflictUndo, _ := os.ReadFile(memPath)
	if strings.Contains(string(afterConflictUndo), "Fact beta") || strings.Contains(string(afterConflictUndo), "Fact alpha") {
		t.Fatalf("conflict-aware Undo should remove untouched beta and keep alpha forgotten:\n%s", string(afterConflictUndo))
	}

	state := TurnSyncState{
		BotName:      "Helper",
		Agent:        "codex",
		BotCLI:       "neowarpd",
		SoulSHA256:   Fingerprint("# Soul\n\nStay sharp.\n"),
		MemorySHA256: Fingerprint(string(afterConflictUndo)),
		MemoryKnown:  string(afterConflictUndo),
		RulesVersion: "v1",
		RulesBotName: "Helper",
	}
	if err := os.WriteFile(filepath.Join(folder, "memory", "ci.md"), []byte("- 2026-12-18 — Use -p 2\n"), 0o600); err != nil {
		t.Fatalf("write topic: %v", err)
	}
	upd, err := BuildTurnContextUpdates(folder, state, 0, "ep-1", true)
	if err != nil || upd.RulesUpdateReceipt == "" || len(upd.Notices) < 2 {
		t.Fatalf("expected topic + rules v2 update notices, got (%+v, %v)", upd, err)
	}
	if err := os.WriteFile(
		filepath.Join(folder, "memory", "ci.md"),
		[]byte("- 2026-12-18 — Use -p 2\n- 2026-12-18 — Avoid $deploy skill trigger\n"),
		0o600,
	); err != nil {
		t.Fatalf("update topic: %v", err)
	}
	topicUpd, err := BuildTurnContextUpdates(folder, upd.NextState, 0, "ep-1", true)
	if err != nil || len(topicUpd.Notices) != 1 || !strings.Contains(topicUpd.Notices[0], `\u0024deploy`) {
		t.Fatalf("expected Codex $ escape in changed topic notice, got (%+v, %v)", topicUpd.Notices, err)
	}
	forcedUpd, err := BuildTurnContextUpdates(folder, topicUpd.NextState, 1, "ep-1", false)
	if err != nil || !forcedUpd.ForcedFullResend || len(forcedUpd.Notices) < 3 {
		t.Fatalf("expected full resend on compaction increment, got (%+v, %v)", forcedUpd, err)
	}

	var lines205 []string
	for i := 1; i <= 205; i++ {
		lines205 = append(lines205, fmt.Sprintf("- 2026-12-18 — Overflow fact %d", i))
	}
	mem205 := strings.Join(lines205, "\n") + "\n"
	if err := os.WriteFile(memPath, []byte(mem205), 0o600); err != nil {
		t.Fatalf("write 205-line MEMORY.md: %v", err)
	}
	overflowState := TurnSyncState{
		BotName:       "Helper",
		Agent:         "codex",
		BotCLI:        "neowarpd",
		SoulSHA256:    forcedUpd.NextState.SoulSHA256,
		MemorySHA256:  Fingerprint(mem205),
		MemoryKnown:   BotMemoryKnown("", mem205),
		TopicsKey:     forcedUpd.NextState.TopicsKey,
		Topics:        forcedUpd.NextState.Topics,
		RulesVersion:  RulesVersion,
		RulesBotName:  "Helper",
		CompactionGen: 1,
		RewindEpoch:   "ep-1",
	}
	mem206 := "- 2026-12-18 — Fresh top fact\n" + mem205
	if err := os.WriteFile(memPath, []byte(mem206), 0o600); err != nil {
		t.Fatalf("write 206-line MEMORY.md: %v", err)
	}
	overflowUpd, err := BuildTurnContextUpdates(folder, overflowState, 1, "ep-1", true)
	if err != nil || len(overflowUpd.Notices) != 1 {
		t.Fatalf("expected single overflow delta notice, got (%+v, %v)", overflowUpd.Notices, err)
	}
	notice206 := overflowUpd.Notices[0]
	if !strings.Contains(notice206, "Fresh top fact") ||
		strings.Contains(notice206, "more lines in MEMORY.md not loaded") ||
		strings.Contains(notice206, "Removed:") {
		t.Fatalf("overflow delta must not include synthetic footer or false removals:\n%s", notice206)
	}

	entries := []JournalEntry{
		{Number: 12, Title: "Fix CI flake", Status: "done", PRRefs: []string{"org/repo#42"}, ClosedAt: now},
	}
	n1, err := AppendMonthlyJournal(folder, entries)
	if err != nil || n1 != 1 {
		t.Fatalf("AppendMonthlyJournal(1) = (%d, %v)", n1, err)
	}
	n2, err := AppendMonthlyJournal(folder, entries)
	if err != nil || n2 != 0 {
		t.Fatalf("AppendMonthlyJournal(idempotent) = (%d, %v), want 0", n2, err)
	}
	jBytes, err := os.ReadFile(filepath.Join(folder, "memory", "journal", "2026-12.md"))
	if err != nil || !strings.Contains(string(jBytes), "- 2026-12-18 | item #12 | done | PR #42 | Fix CI flake") {
		t.Fatalf("unexpected monthly journal content: %q (%v)", string(jBytes), err)
	}
}

func TestOwnSkillsWindowsAgyCopiesRecoveryAndPiFolders(t *testing.T) {
	homeDir := t.TempDir()
	skillDir := filepath.Join(homeDir, "skills", "deploy-check")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Deploy Check\nv1\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	piDirs, err := BotOwnSkillFolders(homeDir)
	if err != nil || len(piDirs) != 1 || filepath.Base(piDirs[0]) != "deploy-check" {
		t.Fatalf("BotOwnSkillFolders = (%v, %v)", piDirs, err)
	}

	res1, err := SyncOwnSkills(homeDir, SkillSyncOptions{Agent: "antigravity", Platform: "windows"})
	if err != nil || !res1.UsedCopyMode || len(res1.CopiedSkills) != 1 {
		t.Fatalf("SyncOwnSkills(win/agy 1) = (%+v, %v)", res1, err)
	}
	copiedMD := filepath.Join(homeDir, ".agents", "skills", "deploy-check", "SKILL.md")
	data, err := os.ReadFile(copiedMD)
	if err != nil || !strings.Contains(string(data), "v1") {
		t.Fatalf("expected real copied SKILL.md, got (%q, %v)", string(data), err)
	}
	if _, err := os.Stat(filepath.Join(homeDir, ".agents", "skills", skillCopyManifestFile)); err != nil {
		t.Fatalf("missing skill copy manifest: %v", err)
	}

	resNoop, err := SyncOwnSkills(homeDir, SkillSyncOptions{Agent: "antigravity", Platform: "windows"})
	if err != nil || len(resNoop.CopiedSkills) != 0 {
		t.Fatalf("unchanged skill should not recopy: %+v (%v)", resNoop, err)
	}

	agentsSkills := filepath.Join(homeDir, ".agents", "skills")
	crashBak := filepath.Join(agentsSkills, ".bak-crash")
	crashStage := filepath.Join(agentsSkills, ".stage-crash")
	if err := os.Rename(filepath.Join(agentsSkills, "deploy-check"), crashBak); err != nil {
		t.Fatalf("simulate crash backup move: %v", err)
	}
	if err := os.MkdirAll(crashStage, 0o700); err != nil {
		t.Fatalf("create leftover stage dir: %v", err)
	}
	manifestPath := filepath.Join(agentsSkills, skillCopyManifestFile)
	m, err := loadSkillCopyManifest(manifestPath)
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	entry := m.Entries["deploy-check"]
	entry.PendingBackup = ".bak-crash"
	m.Entries["deploy-check"] = entry
	if err := saveSkillCopyManifest(manifestPath, m); err != nil {
		t.Fatalf("save crash manifest: %v", err)
	}
	if _, err := SyncOwnSkills(homeDir, SkillSyncOptions{Agent: "antigravity", Platform: "windows"}); err != nil {
		t.Fatalf("SyncOwnSkills crash recovery failed: %v", err)
	}
	if _, err := os.Stat(copiedMD); err != nil {
		t.Fatalf("expected backup restored to copiedMD: %v", err)
	}
	if _, err := os.Stat(crashStage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected leftover .stage-crash cleaned up, err=%v", err)
	}

	customDir := filepath.Join(homeDir, "skills", "custom-edit")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatalf("mkdir custom skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "SKILL.md"), []byte("# Custom\nv1\n"), 0o600); err != nil {
		t.Fatalf("write custom SKILL.md: %v", err)
	}
	if _, err := SyncOwnSkills(homeDir, SkillSyncOptions{Agent: "antigravity", Platform: "windows"}); err != nil {
		t.Fatalf("SyncOwnSkills(custom): %v", err)
	}
	customCopiedMD := filepath.Join(agentsSkills, "custom-edit", "SKILL.md")
	if err := os.WriteFile(customCopiedMD, []byte("# User Modified Copy\n"), 0o600); err != nil {
		t.Fatalf("modify copied skill: %v", err)
	}

	if err := os.RemoveAll(skillDir); err != nil {
		t.Fatalf("remove source skill: %v", err)
	}
	if err := os.RemoveAll(customDir); err != nil {
		t.Fatalf("remove custom source skill: %v", err)
	}
	resPrune, err := SyncOwnSkills(homeDir, SkillSyncOptions{Agent: "antigravity", Platform: "windows"})
	if err != nil || len(resPrune.PrunedSkills) != 1 || resPrune.PrunedSkills[0] != "deploy-check" {
		t.Fatalf("expected only unmodified deploy-check pruned, got (%+v, %v)", resPrune, err)
	}
	if _, err := os.Stat(copiedMD); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected copied SKILL.md removed after prune, err=%v", err)
	}
	if _, err := os.Stat(customCopiedMD); err != nil {
		t.Fatalf("expected user-modified copied skill preserved on disk, err=%v", err)
	}
}

func TestAssertBotOwnsHomeRejectsMalformedJSONAndSkillsRejectSymlinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bot.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("write malformed bot.json: %v", err)
	}
	err := AssertBotOwnsHome(dir, "bot-1")
	var syntaxErr *json.SyntaxError
	if err == nil || !errors.As(err, &syntaxErr) {
		t.Fatalf("AssertBotOwnsHome must fail closed on malformed bot.json, got %v", err)
	}

	outsideDir := t.TempDir()
	outsideSkill := filepath.Join(outsideDir, "SKILL.md")
	if err := os.WriteFile(outsideSkill, []byte("# Secret Outside Skill\n"), 0o600); err != nil {
		t.Fatalf("write outside SKILL.md: %v", err)
	}
	homeDir := t.TempDir()
	realSkillDir := filepath.Join(homeDir, "skills", "real-skill")
	symSkillDir := filepath.Join(homeDir, "skills", "sym-md")
	if err := os.MkdirAll(realSkillDir, 0o755); err != nil {
		t.Fatalf("mkdir real-skill: %v", err)
	}
	if err := os.MkdirAll(symSkillDir, 0o755); err != nil {
		t.Fatalf("mkdir sym-md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realSkillDir, "SKILL.md"), []byte("# Real Skill\n"), 0o600); err != nil {
		t.Fatalf("write real SKILL.md: %v", err)
	}
	if linkErr := os.Symlink(outsideSkill, filepath.Join(symSkillDir, "SKILL.md")); linkErr == nil {
		dirs, derr := BotOwnSkillFolders(homeDir)
		if derr != nil {
			t.Fatalf("BotOwnSkillFolders: %v", derr)
		}
		if len(dirs) != 1 || filepath.Base(dirs[0]) != "real-skill" {
			t.Fatalf("BotOwnSkillFolders must exclude symlinked SKILL.md, got %v", dirs)
		}
		syncRes, serr := SyncOwnSkills(homeDir, SkillSyncOptions{Agent: "antigravity", Platform: "windows"})
		if serr != nil {
			t.Fatalf("SyncOwnSkills: %v", serr)
		}
		if len(syncRes.CopiedSkills) != 1 || syncRes.CopiedSkills[0] != "real-skill" {
			t.Fatalf("SyncOwnSkills copied unexpected skills: %+v", syncRes)
		}
	}
}

func TestApplyTidyUpBaselinePreservesReaddGuardAndLockIsolation(t *testing.T) {
	ctx := context.Background()
	db := openBotsHomeTestDB(t)
	folder, err := ReserveHome(t.TempDir(), "helper")
	if err != nil {
		t.Fatalf("ReserveHome: %v", err)
	}
	cfg := BotConfig{ID: "bot-1", Slug: "helper", Name: "Helper", Agent: "codex"}
	if err := WriteHome(folder, cfg, "# Soul\n"); err != nil {
		t.Fatalf("WriteHome: %v", err)
	}
	memPath := filepath.Join(folder, "MEMORY.md")
	initial := "# Memory\n\n- 2026-12-17 — Keep fact A\n- 2026-12-17 — Forget me B\n- 2026-12-17 — Retire me C\n"
	if err := os.WriteFile(memPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write MEMORY.md: %v", err)
	}
	rec := NewMemoryRecord(db, func() time.Time { return time.Date(2026, 12, 18, 7, 0, 0, 0, time.UTC) })
	rec.SeedBaseline("bot-1", initial)

	staleStart := rec.Version("bot-1")
	ok, _, err := rec.Forget(ctx, "bot-1", folder, "Forget me B", MemoryAuthor{Kind: "owner"})
	if err != nil || !ok {
		t.Fatalf("Forget: ok=%v err=%v", ok, err)
	}
	nextText := "# Memory\n\n- 2026-12-17 — Keep fact A\n"
	if err := os.WriteFile(memPath, []byte(nextText), 0o600); err != nil {
		t.Fatalf("write tidied MEMORY.md: %v", err)
	}
	ver := rec.ApplyTidyUpBaseline("bot-1", nextText, []string{"- 2026-12-17 — Retire me C"})
	if ver <= staleStart {
		t.Fatalf("ApplyTidyUpBaseline version = %d, want > %d", ver, staleStart)
	}

	readded := nextText + "- 2026-12-17 — Forget me B\n- 2026-12-17 — Retire me C\n"
	if err := os.WriteFile(memPath, []byte(readded), 0o600); err != nil {
		t.Fatalf("write stale readd: %v", err)
	}
	res, err := rec.ReconcileAfterTurn(ctx, ReconcileRequest{
		BotID:            "bot-1",
		Folder:           folder,
		SessionID:        "stale-turn",
		TurnStartVersion: staleStart,
	})
	if err != nil {
		t.Fatalf("ReconcileAfterTurn: %v", err)
	}
	if strings.Contains(res.Text, "Forget me B") || strings.Contains(res.Text, "Retire me C") {
		t.Fatalf("readdGuard must block both forgotten and tidied lines:\n%s", res.Text)
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = rec.ReconcileAfterTurn(ctx, ReconcileRequest{
				BotID: "bot-1", Folder: folder, SessionID: "race-turn", TurnStartVersion: ver,
			})
		}()
		go func() {
			defer wg.Done()
			_ = rec.ApplyTidyUpBaseline("bot-1", nextText, nil)
		}()
	}
	wg.Wait()
}
