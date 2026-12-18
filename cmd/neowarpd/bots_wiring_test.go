package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func newWiringTestDaemon(t *testing.T) (context.Context, *Daemon) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	t.Cleanup(d.Close)
	return ctx, d
}

func assertRPCErrorCode(t *testing.T, err error, wantCode int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected RPC error %d, got nil", wantCode)
	}
	var rpcErr *rpcv1.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("expected *rpcv1.Error(%d), got %T: %v", wantCode, err, err)
	}
	if rpcErr.Code != wantCode {
		t.Fatalf("RPC error code = %d (%s), want %d", rpcErr.Code, rpcErr.Message, wantCode)
	}
}

func TestBotImportExportAndCLIRoundTrip(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	fakeHome := t.TempDir()
	srcDir := filepath.Join(fakeHome, ".openclaw", "workspace-triage")
	if err := os.MkdirAll(filepath.Join(srcDir, "skills", "triage"), 0o700); err != nil {
		t.Fatalf("mkdir skills: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "cron"), 0o700); err != nil {
		t.Fatalf("mkdir cron: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(srcDir, ".env"),
		[]byte("OPENAI_API_KEY=sk-1234567890abcdef\n"),
		0o600,
	); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	soulRaw := "# Triage Bot\nHelps triage issues.\napi_key: sk-1234567890abcdef\n"
	if err := os.WriteFile(filepath.Join(srcDir, "SOUL.md"), []byte(soulRaw), 0o600); err != nil {
		t.Fatalf("write SOUL.md: %v", err)
	}
	skillRaw := "---\nname: triage\ndescription: Issue triage\nallowed-tools: Bash\n---\nReview new bugs.\n"
	if err := os.WriteFile(filepath.Join(srcDir, "skills", "triage", "SKILL.md"), []byte(skillRaw), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	jobsJSON := `{"jobs":[` +
		`{"name":"Morning Triage","schedule":"0 9 * * *","prompt":"Check open bugs","enabled":true},` +
		`{"name":"Unsafe Script","schedule":"0 10 * * *","script":"rm -rf /"}]}`
	if err := os.WriteFile(filepath.Join(srcDir, "cron", "jobs.json"), []byte(jobsJSON), 0o600); err != nil {
		t.Fatalf("write jobs.json: %v", err)
	}

	var detectRes rpcv1.BotImportDetectResult
	if err := cli.Call(ctx, rpcv1.MethodBotImportDetect, rpcv1.BotImportDetectParams{
		HomeDir:    fakeHome,
		AppDataDir: t.TempDir(),
	}, &detectRes); err != nil {
		t.Fatalf("bot.import.detect: %v", err)
	}
	if len(detectRes.Sources) != 1 || detectRes.Sources[0].App != "openclaw" || detectRes.Sources[0].RootDir != srcDir {
		t.Fatalf("unexpected detected sources: %+v", detectRes.Sources)
	}
	if d.lazyDB != nil || d.botsSvc != nil {
		t.Fatal("bot.import.detect must not initialize lazyDB or botsSvc")
	}

	var planRes rpcv1.BotImportPlanResult
	if err := cli.Call(ctx, rpcv1.MethodBotImportPlan, rpcv1.BotImportPlanParams{
		App:     "openclaw",
		Label:   "Triage Bot",
		RootDir: srcDir,
	}, &planRes); err != nil {
		t.Fatalf("bot.import.plan: %v", err)
	}
	if planRes.SourceKind != "openclaw" || planRes.SkillsCount != 1 || planRes.SchedulesCount != 1 {
		t.Fatalf("unexpected import plan: %+v", planRes)
	}
	if len(planRes.RefusedSecrets) == 0 || strings.Contains(planRes.SoulPreview, "sk-1234567890abcdef") {
		t.Fatalf("expected refused .env and redacted soul preview, got %+v", planRes)
	}

	var execRes rpcv1.BotImportExecuteResult
	if err := cli.Call(ctx, rpcv1.MethodBotImportExecute, rpcv1.BotImportExecuteParams{
		App:     "openclaw",
		RootDir: srcDir,
		Name:    "Triage Bot",
	}, &execRes); err != nil {
		t.Fatalf("bot.import.execute: %v", err)
	}
	if execRes.Bot.ID == "" || execRes.Bot.Agent != "codex" || execRes.SkillsImported != 1 || execRes.SchedulesImported != 1 {
		t.Fatalf("unexpected import execute result: %+v", execRes)
	}
	if len(execRes.RefusedSecrets) == 0 {
		t.Fatalf("expected refused secrets in execute result: %+v", execRes)
	}
	installedSkill, err := os.ReadFile(filepath.Join(execRes.Bot.Folder, "skills", "triage", "SKILL.md"))
	if err != nil {
		t.Fatalf("read installed SKILL.md: %v", err)
	}
	if strings.Contains(string(installedSkill), "allowed-tools") {
		t.Fatalf("unsafe frontmatter leaked into imported SKILL.md: %s", string(installedSkill))
	}
	installedSoul, err := os.ReadFile(filepath.Join(execRes.Bot.Folder, "SOUL.md"))
	if err != nil {
		t.Fatalf("read installed SOUL.md: %v", err)
	}
	if strings.Contains(string(installedSoul), "sk-1234567890abcdef") {
		t.Fatalf("secret leaked into imported SOUL.md: %s", string(installedSoul))
	}

	var schedList rpcv1.BotScheduleListResult
	if err := cli.Call(ctx, rpcv1.MethodBotScheduleList, rpcv1.BotScheduleListParams{BotID: execRes.Bot.ID}, &schedList); err != nil {
		t.Fatalf("bot.schedule.list: %v", err)
	}
	if len(schedList.Schedules) != 1 || schedList.Schedules[0].Enabled {
		t.Fatalf("imported schedule must be disabled: %+v", schedList.Schedules)
	}
	if d.botsSvc.dispatcher.ActiveWorkers() != 0 || d.botsSvc.dispatcher.DaemonCount() != 0 {
		t.Fatal("disabled imported schedule must keep 0 active workers and 0 daemons")
	}

	if err := os.WriteFile(filepath.Join(execRes.Bot.Folder, "memory", "notes.md"), []byte("Private note.\n"), 0o600); err != nil {
		t.Fatalf("write memory topic: %v", err)
	}
	archivePath := filepath.Join(t.TempDir(), "triage.tar.gz")
	var exportRes rpcv1.BotExportPackageResult
	if err := cli.Call(ctx, rpcv1.MethodBotExportPackage, rpcv1.BotExportPackageParams{
		BotID:         execRes.Bot.ID,
		OutputPath:    archivePath,
		IncludeMemory: false,
	}, &exportRes); err != nil {
		t.Fatalf("bot.export.package: %v", err)
	}
	if exportRes.SHA256 == "" || exportRes.FileCount == 0 || exportRes.Bytes == 0 {
		t.Fatalf("unexpected export result: %+v", exportRes)
	}

	err = cli.Call(ctx, rpcv1.MethodBotImportArchive, rpcv1.BotImportArchiveParams{
		ArchivePath:    archivePath,
		Slug:           "bad-digest-bot",
		ExpectedSHA256: strings.Repeat("0", 64),
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeInvalidParams)

	var archRes rpcv1.BotImportArchiveResult
	if err := cli.Call(ctx, rpcv1.MethodBotImportArchive, rpcv1.BotImportArchiveParams{
		ArchivePath:    archivePath,
		Slug:           "triage-clone",
		ExpectedSHA256: exportRes.SHA256,
	}, &archRes); err != nil {
		t.Fatalf("bot.import.archive: %v", err)
	}
	if archRes.Bot.Slug != "triage-clone" || archRes.SkillsImported != 1 || archRes.SchedulesImported != 1 {
		t.Fatalf("unexpected archive import result: %+v", archRes)
	}
	if _, statErr := os.Stat(filepath.Join(archRes.Bot.Folder, "memory", "notes.md")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("memory topic must not be exported when include_memory is false")
	}

	var leakyBot rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:  "leaky-bot",
		Name:  "Leaky",
		Agent: "codex",
		Soul:  "Token: ghp_1234567890abcdef1234567890\n",
	}, &leakyBot); err != nil {
		t.Fatalf("bot.create leaky: %v", err)
	}
	blockedArchive := filepath.Join(t.TempDir(), "blocked.tar.gz")
	err = cli.Call(ctx, rpcv1.MethodBotExportPackage, rpcv1.BotExportPackageParams{
		BotID:      leakyBot.ID,
		OutputPath: blockedArchive,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	if _, statErr := os.Stat(blockedArchive); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("fail-closed export must not write archive file")
	}

	target := cliTargetConfig{}
	m, p, err := buildBotCall("import", []string{"--source-app", "openclaw", "--root", srcDir}, &target, io.Discard)
	if err != nil || m != rpcv1.MethodBotImportExecute {
		t.Fatalf("buildBotCall import --root: method=%q err=%v", m, err)
	}
	if _, ok := p.(rpcv1.BotImportExecuteParams); !ok {
		t.Fatalf("unexpected import execute payload type %T", p)
	}
	m, p, err = buildBotCall("import", []string{"--archive", archivePath, "--sha256", exportRes.SHA256}, &target, io.Discard)
	if err != nil || m != rpcv1.MethodBotImportArchive {
		t.Fatalf("buildBotCall import --archive: method=%q err=%v", m, err)
	}
	if _, ok := p.(rpcv1.BotImportArchiveParams); !ok {
		t.Fatalf("unexpected import archive payload type %T", p)
	}
	m, p, err = buildBotCall("export", []string{"--bot", execRes.Bot.ID, "--out", archivePath, "--include-memory"}, &target, io.Discard)
	if err != nil || m != rpcv1.MethodBotExportPackage {
		t.Fatalf("buildBotCall export: method=%q err=%v", m, err)
	}
	expParams, ok := p.(rpcv1.BotExportPackageParams)
	if !ok || !expParams.IncludeMemory || expParams.BotID != execRes.Bot.ID {
		t.Fatalf("unexpected export payload: %#v", p)
	}
}

func TestBotScheduleValidationAndCleanTeardown(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:  "sched-bot",
		Name:  "Schedule Bot",
		Agent: "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	if d.botsSvc.dispatcher.ActiveWorkers() != 0 || d.botsSvc.dispatcher.DaemonCount() != 0 {
		t.Fatal("dispatcher must stay idle with 0 workers and 0 daemons before schedule opt-in")
	}

	err := cli.Call(ctx, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
		TriggerID:      "trig-fast",
		BotID:          bot.ID,
		Name:           "Too Fast",
		Schedule:       "@every 5m",
		Enabled:        true,
		OptInConfirmed: true,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeInvalidParams)

	err = cli.Call(ctx, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
		TriggerID:      "trig-no-optin",
		BotID:          bot.ID,
		Name:           "Unconfirmed",
		Schedule:       "@every 15m",
		Enabled:        true,
		OptInConfirmed: false,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	err = cli.Call(ctx, rpcv1.MethodBotScheduleSet, map[string]any{
		"trigger_id":         "trig-l3",
		"bot_id":             bot.ID,
		"name":               "Forbidden L3",
		"schedule":           "@every 15m",
		"enabled":            true,
		"opt_in_confirmed":   true,
		"confirmed_by":       "alice",
		"permission_ceiling": "L3",
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	var rec rpcv1.BotScheduleRecord
	if err := cli.Call(ctx, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
		TriggerID:      "trig-15m",
		BotID:          bot.ID,
		Name:           "Quarter Hourly",
		Schedule:       "@every 15m",
		Enabled:        true,
		OptInConfirmed: true,
		ConfirmedBy:    "alice",
	}, &rec); err != nil {
		t.Fatalf("bot.schedule.set valid 15m: %v", err)
	}
	if !rec.Enabled || rec.NextRunAt == "" || rec.BotID != bot.ID {
		t.Fatalf("unexpected schedule record: %+v", rec)
	}
	if d.botsSvc.dispatcher.DaemonCount() != 0 {
		t.Fatalf("WakeNone schedule must keep DaemonCount() == 0, got %d", d.botsSvc.dispatcher.DaemonCount())
	}
	if d.botsSvc.dispatcher.ActiveWorkers() != 1 {
		t.Fatalf("expected 1 active schedule worker, got %d", d.botsSvc.dispatcher.ActiveWorkers())
	}

	var listRes rpcv1.BotScheduleListResult
	if err := cli.Call(ctx, rpcv1.MethodBotScheduleList, rpcv1.BotScheduleListParams{BotID: bot.ID}, &listRes); err != nil {
		t.Fatalf("bot.schedule.list: %v", err)
	}
	if len(listRes.Schedules) != 1 || listRes.Schedules[0].TriggerID != "trig-15m" || listRes.Schedules[0].NextRunAt == "" {
		t.Fatalf("unexpected schedule list: %+v", listRes.Schedules)
	}

	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true}, nil); err != nil {
		t.Fatalf("bot.runtime.suspend: %v", err)
	}
	if d.botsSvc.dispatcher.ActiveWorkers() != 0 || d.botsSvc.dispatcher.DaemonCount() != 0 {
		t.Fatal("bot.runtime.suspend must stop dispatcher workers and daemons")
	}

	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": false}, nil); err != nil {
		t.Fatalf("bot.runtime.suspend resume: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
		TriggerID: "trig-15m",
		Remove:    true,
	}, &rec); err != nil {
		t.Fatalf("bot.schedule.set remove: %v", err)
	}
	if d.botsSvc.dispatcher.ActiveWorkers() != 0 {
		t.Fatalf("expected 0 active workers after schedule removal, got %d", d.botsSvc.dispatcher.ActiveWorkers())
	}

	if err := cli.Call(ctx, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
		TriggerID:      "trig-15m",
		BotID:          bot.ID,
		Schedule:       "@every 15m",
		Enabled:        true,
		OptInConfirmed: true,
		ConfirmedBy:    "alice",
	}, &rec); err != nil {
		t.Fatalf("bot.schedule.set re-enable: %v", err)
	}
	if d.botsSvc.dispatcher.ActiveWorkers() != 1 {
		t.Fatalf("expected active worker after re-enable, got %d", d.botsSvc.dispatcher.ActiveWorkers())
	}

	disp := d.botsSvc.dispatcher
	d.Close()
	if disp.ActiveWorkers() != 0 || disp.DaemonCount() != 0 {
		t.Fatal("Daemon.Close must stop dispatcher to 0 active workers and 0 daemons")
	}
}

func TestBotLookAroundTidyUpAndChiefDigest(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:  "ops-bot",
		Name:  "Ops Bot",
		Agent: "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	var lookAllow rpcv1.BotLookAroundRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{
		BotID:     bot.ID,
		ToolName:  "Bash",
		Command:   "git status",
		ReplyText: "Working tree clean. NO_REPLY",
	}, &lookAllow); err != nil {
		t.Fatalf("bot.look_around.run allow: %v", err)
	}
	if !lookAllow.Allowed || lookAllow.Quiet || lookAllow.Summary != "Working tree clean." {
		t.Fatalf("unexpected read-only look-around result: %+v", lookAllow)
	}

	var lookQuiet rpcv1.BotLookAroundRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{
		BotID:     bot.ID,
		ReplyText: "NO_REPLY",
	}, &lookQuiet); err != nil {
		t.Fatalf("bot.look_around.run quiet: %v", err)
	}
	if !lookQuiet.Allowed || !lookQuiet.Quiet || lookQuiet.Status != "quiet" || lookQuiet.Summary != "" {
		t.Fatalf("unexpected quiet look-around result: %+v", lookQuiet)
	}

	var lookDenyCmd rpcv1.BotLookAroundRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{
		BotID:    bot.ID,
		ToolName: "Bash",
		Command:  "git push origin main",
	}, &lookDenyCmd); err != nil {
		t.Fatalf("bot.look_around.run mutating cmd: %v", err)
	}
	if lookDenyCmd.Allowed || lookDenyCmd.Reason == "" {
		t.Fatalf("expected mutating command denied, got %+v", lookDenyCmd)
	}

	var lookDenyTool rpcv1.BotLookAroundRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{
		BotID:    bot.ID,
		ToolName: "Write",
	}, &lookDenyTool); err != nil {
		t.Fatalf("bot.look_around.run mutating tool: %v", err)
	}
	if lookDenyTool.Allowed || lookDenyTool.Reason == "" {
		t.Fatalf("expected mutating tool denied, got %+v", lookDenyTool)
	}

	d.botsSvc.power.Clock.Suspend()
	var lookDeferred rpcv1.BotLookAroundRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{
		BotID:     bot.ID,
		Scheduled: true,
	}, &lookDeferred); err != nil {
		t.Fatalf("bot.look_around.run deferred: %v", err)
	}
	d.botsSvc.power.Clock.Resume()
	if lookDeferred.Allowed || lookDeferred.Status != "deferred" {
		t.Fatalf("expected scheduled run deferred while host suspended, got %+v", lookDeferred)
	}

	memContent := strings.Join([]string{
		"# Memory",
		"",
		"- 2026-01-10 Fact: old staging endpoint retired.",
		"- 2026-01-11 Fact: build uses Go 1.24.",
		"- 2026-01-12 Rule: Always run tests before merging.",
		"",
	}, "\n")
	memPath := filepath.Join(bot.Folder, "MEMORY.md")
	if err := os.WriteFile(memPath, []byte(memContent), 0o600); err != nil {
		t.Fatalf("write MEMORY.md: %v", err)
	}

	var tidyDry rpcv1.BotTidyUpRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotTidyNow, rpcv1.BotTidyUpRunParams{BotID: bot.ID}, &tidyDry); err != nil {
		t.Fatalf("bot.tidy_up.run dry: %v", err)
	}
	if tidyDry.SnapshotLines != 3 || tidyDry.AppliedOps != 0 {
		t.Fatalf("unexpected dry tidy-up result: %+v", tidyDry)
	}

	snap := maintenance.BuildMemorySnapshot(memContent)
	if len(snap) != 3 {
		t.Fatalf("expected 3 snapshot lines, got %d", len(snap))
	}
	tidyReply := fmt.Sprintf(
		`[{"op":"retire","line":%q,"reason":"stale"},{"op":"retire","line":%q,"reason":"stale"}]`,
		snap[0].Ref,
		snap[2].Ref,
	)
	var tidyApply rpcv1.BotTidyUpRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotTidyNow, rpcv1.BotTidyUpRunParams{
		BotID:     bot.ID,
		ReplyText: tidyReply,
	}, &tidyApply); err != nil {
		t.Fatalf("bot.tidy_up.run apply: %v", err)
	}
	if tidyApply.AppliedOps != 1 || len(tidyApply.Errors) != 1 || tidyApply.NewVersion < 1 {
		t.Fatalf("unexpected tidy-up apply result: %+v", tidyApply)
	}
	afterMem, err := os.ReadFile(memPath)
	if err != nil {
		t.Fatalf("read MEMORY.md after tidy-up: %v", err)
	}
	if strings.Contains(string(afterMem), "old staging endpoint retired") ||
		!strings.Contains(string(afterMem), "Always run tests before merging") {
		t.Fatalf("MEMORY.md after tidy-up unexpected:\n%s", string(afterMem))
	}

	if err := cli.Call(ctx, rpcv1.MethodBotItemAdd, map[string]any{
		"bot_id":  bot.ID,
		"title":   "Approve production rollout",
		"status":  "needs-you",
		"urgency": "high",
	}, nil); err != nil {
		t.Fatalf("bot.item.add needs-you: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotItemAdd, map[string]any{
		"bot_id":  bot.ID,
		"title":   "Investigate flaky CI",
		"status":  "in-progress",
		"urgency": "normal",
	}, nil); err != nil {
		t.Fatalf("bot.item.add in-progress: %v", err)
	}

	var digest rpcv1.BotChiefDigestResult
	if err := cli.Call(ctx, rpcv1.MethodBotChiefDigest, nil, &digest); err != nil {
		t.Fatalf("bot.chief_of_staff.digest: %v", err)
	}
	if digest.GeneratedAt == "" || digest.NeedsYouCount != 1 || len(digest.NeedsYou) != 1 {
		t.Fatalf("unexpected chief digest: %+v", digest)
	}
	if digest.NeedsYou[0].BotID != bot.ID || !strings.Contains(digest.NeedsYou[0].Summary, "Approve production rollout") {
		t.Fatalf("unexpected needs_you entry: %+v", digest.NeedsYou[0])
	}
	if len(digest.Highlights) < 2 {
		t.Fatalf("expected highlights across sections, got %+v", digest.Highlights)
	}
}
