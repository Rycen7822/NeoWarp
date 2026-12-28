package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/groups"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/items"
	"github.com/Rycen7822/NeoWarp/core/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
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

func TestBotsRPCsSuspendRelayRevocationGroupsAndSkillProposals(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	autoApprove := false
	var execCalls int
	var lastFocused bool
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			AutoApproveUI: func() bool { return autoApprove },
			UIExecutor: control.UIActionExecutorFunc(func(_ context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
				execCalls++
				lastFocused = req.Focus
				return control.UIActionReceipt{TabID: "tab-1", Focused: req.Focus, Opened: []string{req.Path}}, nil
			}),
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var botA bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "ops-bot", "name": "Ops", "agent": "codex",
	}, &botA); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	if botA.ID == "" || botA.Slug != "ops-bot" {
		t.Fatalf("unexpected bot: %+v", botA)
	}

	grant, err := d.GrantBotRelay(ctx, botA.ID, relay.RelayFolders{Bot: botA.Folder}, relay.GrantOptions{})
	if err != nil {
		t.Fatalf("GrantBotRelay: %v", err)
	}
	if !d.botsSvc.Relay().Listening() || d.botsSvc.Relay().BotOf(grant.Token) != botA.ID {
		t.Fatal("expected active BotToolRelay listener and valid token before suspend")
	}

	var suspRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true}, &suspRes); err != nil {
		t.Fatalf("bot.runtime.suspend: %v", err)
	}
	if d.botsSvc.Relay().Listening() || d.botsSvc.Relay().BotOf(grant.Token) != "" {
		t.Fatal("bot.runtime.suspend must revoke active tokens and stop relay listener")
	}
	var rpcErr *rpcv1.Error
	err = cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{"slug": "blocked-bot", "agent": "codex"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodePluginUnavailable {
		t.Fatalf("expected CodePluginUnavailable while suspended, got %v", err)
	}
	for _, blockedMethod := range []string{
		rpcv1.MethodBotOrchReply,
		rpcv1.MethodBotOrchGateCreate,
		rpcv1.MethodBotOrchApprove,
	} {
		err = cli.Call(ctx, blockedMethod, map[string]any{}, nil)
		if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodePluginUnavailable {
			t.Fatalf("%s must fail with CodePluginUnavailable while suspended, got %v", blockedMethod, err)
		}
	}
	if _, err := d.GrantBotRelay(ctx, botA.ID, relay.RelayFolders{Bot: botA.Folder}, relay.GrantOptions{}); err == nil {
		t.Fatal("GrantBotRelay must refuse while suspended")
	}

	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": false}, nil); err != nil {
		t.Fatalf("bot.runtime.suspend resume: %v", err)
	}

	var item items.Item
	if err := cli.Call(ctx, rpcv1.MethodBotItemAdd, map[string]any{
		"bot_id": botA.ID, "title": "Ship daemon RPCs",
	}, &item); err != nil {
		t.Fatalf("bot.item.add: %v", err)
	}
	var run control.Run
	if err := cli.Call(ctx, rpcv1.MethodBotOrchRunCreate, map[string]any{
		"bot_id": botA.ID, "objective": "verify rpc",
	}, &run); err != nil {
		t.Fatalf("bot.orchestration.runCreate: %v", err)
	}
	var worker control.WorkerDispatch
	if err := cli.Call(ctx, rpcv1.MethodBotOrchWorkerStart, map[string]any{
		"run_id": run.ID, "bot_id": botA.ID, "item_uid": item.UID, "agent": "codex", "spec": "check",
	}, &worker); err != nil {
		t.Fatalf("bot.orchestration.workerStart: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotOrchWorkerDone, map[string]any{
		"dispatch_id": worker.DispatchID, "outcome": "succeeded", "body": "all green", "archive_content": "tail log",
	}, nil); err != nil {
		t.Fatalf("bot.orchestration.workerDone: %v", err)
	}
	var readRes control.WorkerReadResult
	if err := cli.Call(ctx, rpcv1.MethodBotOrchWorkerRead, map[string]any{"dispatch_id": worker.DispatchID}, &readRes); err != nil {
		t.Fatalf("bot.orchestration.workerRead: %v", err)
	}
	if readRes.Content != "tail log" {
		t.Fatalf("unexpected worker read content: %q", readRes.Content)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotOrchWorkerRelease, map[string]any{"dispatch_id": worker.DispatchID}, nil); err != nil {
		t.Fatalf("bot.orchestration.workerRelease: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotItemDone, map[string]any{"item_uid": item.UID, "note": "done"}, nil); err != nil {
		t.Fatalf("bot.item.done: %v", err)
	}

	var grp groups.Group
	if err := cli.Call(ctx, rpcv1.MethodBotGroupCreate, map[string]any{
		"slug": "local-team", "name": "Local Team", "member_bot_ids": []string{botA.ID},
	}, &grp); err != nil {
		t.Fatalf("bot.group.create: %v", err)
	}
	if grp.Folder == "" {
		t.Fatalf("expected hidden group-<slug> folder reserved, got %+v", grp)
	}
	if _, err := os.Stat(grp.Folder); err != nil {
		t.Fatalf("expected group folder %q on disk: %v", grp.Folder, err)
	}
	var sendGrp map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotGroupSend, map[string]any{
		"group_id": grp.ID, "operation_id": "op-1", "body": "@Ops check build",
	}, &sendGrp); err != nil {
		t.Fatalf("bot.group.send: %v", err)
	}
	if sendGrp["pending_handoffs"] != float64(1) {
		t.Fatalf("expected 1 pending handoff, got %+v", sendGrp)
	}
	err = cli.Call(ctx, rpcv1.MethodBotGroupSend, map[string]any{
		"group_id": grp.ID, "operation_id": "op-1", "body": "@Ops conflicting payload",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeOperationConflict {
		t.Fatalf("expected CodeOperationConflict on conflicting operation_id replay, got %v", err)
	}
	var stopGrp map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotGroupStop, map[string]any{"group_id": grp.ID}, &stopGrp); err != nil {
		t.Fatalf("bot.group.stop: %v", err)
	}
	if stopGrp["canceled_pending"] != float64(1) || stopGrp["watermark_sequence"] != float64(1) {
		t.Fatalf("expected 1 canceled pending handoff + watermark 1, got %+v", stopGrp)
	}
	err = cli.Call(ctx, rpcv1.MethodBotGroupStop, map[string]any{"group_id": "missing-group"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeNotFound {
		t.Fatalf("expected CodeNotFound stopping unknown group, got %v", err)
	}

	prop1, err := d.botsSvc.Proposals().DraftProposal(ctx, maintenance.DraftSkillProposalRequest{
		BotID:     botA.ID,
		SkillName: "deploy-check",
		Operation: maintenance.SkillOpAdd,
		Summary:   "Check build",
		ContentMD: "# Deploy Check\n\nRun checks before deploy.\n",
	})
	if err != nil {
		t.Fatalf("DraftProposal 1: %v", err)
	}
	prop2, err := d.botsSvc.Proposals().DraftProposal(ctx, maintenance.DraftSkillProposalRequest{
		BotID:     botA.ID,
		SkillName: "old-check",
		Operation: maintenance.SkillOpAdd,
		Summary:   "Old",
		ContentMD: "# Old\n\nOld workflow.\n",
	})
	if err != nil {
		t.Fatalf("DraftProposal 2: %v", err)
	}
	now := chatjournal.FormatTime(time.Now().UTC())
	_, err = d.lazyDB.ExecContext(ctx, `
		INSERT INTO bot_skill_proposals (id, bot_id, skill_name, summary, content_md, evidence_json, status, created_at)
		VALUES ('prop-secret', ?, 'secret-skill', 'Secret', ?, '[]', 'pending', ?)`,
		botA.ID, "OPENAI_API_KEY=sk-1234567890abcdefghijklmnop\n", now)
	if err != nil {
		t.Fatalf("insert secret skill proposal: %v", err)
	}
	var propList struct {
		Proposals []maintenance.SkillProposal `json:"proposals"`
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalList, map[string]any{"bot_id": botA.ID, "status": "pending"}, &propList); err != nil {
		t.Fatalf("bot.skill.proposal.list: %v", err)
	}
	if len(propList.Proposals) != 3 {
		t.Fatalf("expected 3 pending proposals, got %d", len(propList.Proposals))
	}
	err = cli.Call(ctx, rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": "prop-secret"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("expected secret skill proposal blocked with CodeCapabilityDenied, got %v", err)
	}
	var approveRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": prop1.ID}, &approveRes); err != nil {
		t.Fatalf("bot.skill.proposal.approve: %v", err)
	}
	skillPath := filepath.Join(botA.Folder, "skills", "deploy-check", "SKILL.md")
	rawSkill, err := os.ReadFile(skillPath)
	if err != nil || !bytes.Contains(rawSkill, []byte("name: deploy-check")) {
		t.Fatalf("expected sanitized SKILL.md on disk, err=%v raw=%q", err, string(rawSkill))
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalReject, map[string]any{"proposal_id": prop2.ID}, nil); err != nil {
		t.Fatalf("bot.skill.proposal.reject: %v", err)
	}
	var auditCount int
	if err := d.lazyDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM bot_audit_events
		WHERE bot_id = ? AND action IN ('skill_proposal.approve', 'skill_proposal.reject')`, botA.ID).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("expected 2 skill proposal audit events, got %d err=%v", auditCount, err)
	}

	var botB bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{"slug": "del-bot", "agent": "codex"}, &botB); err != nil {
		t.Fatalf("bot.create del-bot: %v", err)
	}
	if _, err := d.GrantBotRelay(ctx, botB.ID, relay.RelayFolders{Bot: botB.Folder, Host: botB.Folder}, relay.GrantOptions{}); err != nil {
		t.Fatalf("GrantBotRelay del-bot: %v", err)
	}
	prevHostGen := d.botsSvc.Relay().HostRevocationGeneration(botB.ID)
	if err := cli.Call(ctx, rpcv1.MethodBotDelete, map[string]any{"bot_id": botB.ID, "remove_files": true}, nil); err != nil {
		t.Fatalf("bot.delete del-bot: %v", err)
	}
	if d.botsSvc.Relay().HostRevocationGeneration(botB.ID) <= prevHostGen {
		t.Fatal("bot.delete must also revoke host MCP relay generation")
	}
	if d.botsSvc.HasRelayOwner(botB.ID) {
		t.Fatal("bot.delete must remove deleted bot from relayOwners")
	}

	wsRoot := t.TempDir()
	sampleFile := filepath.Join(wsRoot, "README.md")
	if err := os.WriteFile(sampleFile, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write sample file: %v", err)
	}
	var uiOut control.UIActionOutcome
	if err := cli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind:         control.UIActionFileOpen,
		WorktreeRoot: wsRoot,
		Path:         sampleFile,
	}, &uiOut); err != nil {
		t.Fatalf("bot.ui.action background file.open: %v", err)
	}
	if uiOut.Status != control.UIStatusExecuted || uiOut.Focused || execCalls != 1 || lastFocused {
		t.Fatalf("expected background file.open executed with focus=false, got %+v execCalls=%d", uiOut, execCalls)
	}

	if err := cli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind:         control.UIActionOfferProposal,
		OfferKind:    "config",
		OfferTitle:   "Update setting",
		OfferSummary: "Enable background sync",
	}, &uiOut); err != nil {
		t.Fatalf("bot.ui.action offer.proposal confirmation card: %v", err)
	}
	if uiOut.Status != control.UIStatusConfirmationRequired || uiOut.Card == nil || uiOut.Focused || execCalls != 1 {
		t.Fatalf("expected confirmation_required card, got %+v execCalls=%d", uiOut, execCalls)
	}

	autoApprove = true
	if err := cli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind:         control.UIActionOfferProposal,
		OfferKind:    "config",
		OfferTitle:   "Update setting",
		OfferSummary: "Enable background sync",
	}, &uiOut); err != nil {
		t.Fatalf("bot.ui.action auto-approve: %v", err)
	}
	if uiOut.Status != control.UIStatusExecuted || !uiOut.AutoApproved || execCalls != 2 || lastFocused {
		t.Fatalf("expected auto-approved execution without focus, got %+v execCalls=%d focused=%v", uiOut, execCalls, lastFocused)
	}
}

func TestConsoleCLISubcommandsOverLocalIPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	var uiReqs []control.UIActionRequest
	var uiMu sync.Mutex
	ready := make(chan struct{})
	daemonErr := make(chan error, 1)
	go func() {
		daemonErr <- runDaemonWithOptions(ctx, Config{DataDir: dir, IdleTimeout: 0}, bytes.NewReader(nil), io.Discard, io.Discard, daemonOptions{
			AutoApproveUI: func() bool { return true },
			UIExecutor: control.UIActionExecutorFunc(func(_ context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
				uiMu.Lock()
				uiReqs = append(uiReqs, req)
				uiMu.Unlock()
				return control.UIActionReceipt{TabID: "tab-cli", Focused: req.Focus, Opened: []string{req.Path}}, nil
			}),
			OnReady: func(d *Daemon) {
				d.mcpSrv.SetPolicy(true, false)
				close(ready)
			},
		})
	}()
	select {
	case <-ready:
	case err := <-daemonErr:
		t.Fatalf("daemon exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon ready")
	}
	time.Sleep(40 * time.Millisecond)

	t.Setenv("NEOWARP_IPC_ENDPOINT", ep.Address)

	runCmd := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := runCLI(args, bytes.NewReader(nil), &out, &errBuf)
		if code != 0 {
			t.Fatalf("runCLI(%v) exited %d: stderr=%s", args, code, errBuf.String())
		}
		return out.String()
	}

	verOut := runCmd("--version")
	if !bytes.Contains([]byte(verOut), []byte("neowarpd")) {
		t.Fatalf("unexpected --version output: %q", verOut)
	}

	botRaw := runCmd("bot", "create", "--slug", "cli-bot", "--agent", "codex")
	var createdBot bots.Bot
	if err := json.Unmarshal([]byte(botRaw), &createdBot); err != nil || createdBot.Slug != "cli-bot" {
		t.Fatalf("bot create CLI output mismatch: %q err=%v", botRaw, err)
	}
	_ = runCmd("bot", "list")

	itemRaw := runCmd("bot", "item", "add", "--bot", createdBot.ID, "--title", "CLI Task")
	var createdItem items.Item
	if err := json.Unmarshal([]byte(itemRaw), &createdItem); err != nil || createdItem.Title != "CLI Task" {
		t.Fatalf("bot item add CLI mismatch: %q err=%v", itemRaw, err)
	}
	_ = runCmd("bot", "item", "show", createdItem.UID)

	workerRaw := runCmd("worker", "start", "--bot", createdBot.ID, "--agent", "codex", "--spec", "build repo", "--item", createdItem.UID)
	var disp control.WorkerDispatch
	if err := json.Unmarshal([]byte(workerRaw), &disp); err != nil || disp.DispatchID == "" {
		t.Fatalf("worker start CLI mismatch: %q err=%v", workerRaw, err)
	}
	_ = runCmd("worker", "list", "--bot", createdBot.ID)
	_ = runCmd("orchestration", "send", "--run", disp.RunID, "--to", disp.Handle, "--subject", "status", "--body", "go")
	_ = runCmd("orchestration", "inbox", "--run", disp.RunID)

	wsRoot := t.TempDir()
	fPath := filepath.Join(wsRoot, "main.go")
	if err := os.WriteFile(fPath, []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	_ = runCmd("file", "open", fPath, "--worktree-root", wsRoot, "--line", "1")
	_ = runCmd("file", "diff", fPath, "--worktree-root", wsRoot, "--staged")
	_ = runCmd("file", "open-changed", "--worktree-root", wsRoot, "--mode", "diff")
	_ = runCmd("bot", "chats", "open", "--bot", createdBot.ID, "--chat", "c-1")

	uiMu.Lock()
	gotUI := append([]control.UIActionRequest(nil), uiReqs...)
	uiMu.Unlock()
	if len(gotUI) != 4 {
		t.Fatalf("expected 4 UI action CLI calls, got %d", len(gotUI))
	}
	for i, req := range gotUI {
		if req.Focus {
			t.Fatalf("UI action %d (%s) defaulted Focus=true; must default false", i, req.Kind)
		}
	}

	_ = runCmd("bot", "suspend")
	cancel()
	select {
	case err := <-daemonErr:
		if err != nil {
			t.Fatalf("daemon shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon exit")
	}
}

func TestBotsRPCGuardsKeepaliveRewindAndCLISpoofing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var revertCalls int
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			RevertProvider: func(_ context.Context, _ checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
				revertCalls++
				if revertCalls == 1 {
					return checkpoints.RewindProviderOutcome{OK: false, RefusalReason: "provider-refused"}, nil
				}
				return checkpoints.RewindProviderOutcome{OK: true}, nil
			},
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	var keepaliveCount int
	var kaMu sync.Mutex
	cli := attachTestIPCClient(t, ctx, d, func(method string, _ json.RawMessage) {
		if method == rpcv1.MethodBotOrchKeepalive {
			kaMu.Lock()
			keepaliveCount++
			kaMu.Unlock()
		}
	})

	var rpcErr *rpcv1.Error
	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": true}, nil); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	for _, tc := range []struct {
		method string
		params map[string]any
	}{
		{rpcv1.MethodBotUpdate, map[string]any{"bot_id": "b1", "name": "x"}},
		{rpcv1.MethodBotDelete, map[string]any{"bot_id": "b1"}},
		{rpcv1.MethodBotItemAdd, map[string]any{"bot_id": "b1", "title": "x"}},
		{rpcv1.MethodBotItemSet, map[string]any{"item_uid": "i1", "note": "x"}},
		{rpcv1.MethodBotItemSnooze, map[string]any{"item_uid": "i1", "snoozed_until": "2030-01-01T00:00:00Z"}},
		{rpcv1.MethodBotItemComment, map[string]any{"item_uid": "i1", "text": "x"}},
		{rpcv1.MethodBotItemDone, map[string]any{"item_uid": "i1"}},
		{rpcv1.MethodBotItemCancel, map[string]any{"item_uid": "i1", "reason": "x"}},
		{rpcv1.MethodBotItemLink, map[string]any{"item_uid": "i1", "links": []any{}}},
		{rpcv1.MethodBotOrchGateResolve, map[string]any{"gate_id": "g1", "resolution": "ok"}},
		{rpcv1.MethodBotOrchDeny, map[string]any{"bot_id": "b1", "dispatch_id": "d1", "approval_id": "a1", "reason": "no"}},
		{rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": "p1"}},
		{rpcv1.MethodBotSkillProposalReject, map[string]any{"proposal_id": "p1"}},
	} {
		err = cli.Call(ctx, tc.method, tc.params, nil)
		if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodePluginUnavailable {
			t.Fatalf("%s while suspended = %v, want CodePluginUnavailable", tc.method, err)
		}
	}
	if err := cli.Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": false}, nil); err != nil {
		t.Fatalf("resume: %v", err)
	}

	err = cli.Call(ctx, rpcv1.MethodBotOrchApprove, map[string]any{
		"bot_id": "b1", "dispatch_id": "d1", "approval_id": "a1", "reason": "spoof", "initiator": "person",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("approve with initiator=person = %v, want CodeCapabilityDenied", err)
	}
	err = cli.Call(ctx, rpcv1.MethodBotUIAction, control.UIActionRequest{
		Kind: control.UIActionFileOpen, BotID: "b1", WorktreeRoot: t.TempDir(), Path: "a.go", Initiator: policy.InitiatorPerson,
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeCapabilityDenied {
		t.Fatalf("bot.ui.action with bot_id and initiator=person = %v, want CodeCapabilityDenied", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "rew-sess", "workspace_dir": t.TempDir(), "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("create rewind session: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "rew-sess", "message_id": "m-rew-1", "text": "turn 1",
	}, nil); err != nil {
		t.Fatalf("send m-rew-1: %v", err)
	}
	var rewRes1 checkpoints.RewindResult
	if err := cli.Call(ctx, rpcv1.MethodChatSessionRewind, map[string]any{
		"session_id": "rew-sess", "item_id": "m-rew-1", "operation_id": "op-rew-1",
	}, &rewRes1); err != nil || rewRes1.Phase != checkpoints.PhaseRefused {
		t.Fatalf("first rewind should reflect RevertProvider refusal, got res=%+v err=%v", rewRes1, err)
	}
	var rewRes2 checkpoints.RewindResult
	if err := cli.Call(ctx, rpcv1.MethodChatSessionRewind, map[string]any{
		"session_id": "rew-sess", "item_id": "m-rew-1", "operation_id": "op-rew-2",
	}, &rewRes2); err != nil || rewRes2.Phase != checkpoints.PhaseCompleted {
		t.Fatalf("second rewind should complete, got res=%+v err=%v", rewRes2, err)
	}

	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{"slug": "ka-bot", "agent": "codex"}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	var run control.Run
	if err := cli.Call(ctx, rpcv1.MethodBotOrchRunCreate, map[string]any{"bot_id": bot.ID, "objective": "wait"}, &run); err != nil {
		t.Fatalf("runCreate: %v", err)
	}
	var chk control.CheckResult
	if err := cli.Call(ctx, rpcv1.MethodBotOrchCheck, map[string]any{
		"run_id": run.ID, "wait": true, "timeout_ms": 80, "keepalive_ms": 15,
	}, &chk); err != nil || !chk.TimedOut {
		t.Fatalf("check wait = (%+v, %v), want TimedOut=true", chk, err)
	}
	kaMu.Lock()
	gotKA := keepaliveCount
	kaMu.Unlock()
	if gotKA == 0 {
		t.Fatal("expected at least 1 bot.orchestration.check.keepalive notification while waiting")
	}

	target := cliTargetConfig{JSON: true}
	var errBuf bytes.Buffer
	_, _, err = buildOrchestrationCall("check", []string{"--run", "r1", "--wait", "--wait-timeout", "45s"}, &target, &errBuf)
	if err != nil {
		t.Fatalf("buildOrchestrationCall check --wait 45s: %v", err)
	}
	if target.Timeout <= 45*time.Second {
		t.Fatalf("expected target.Timeout > 45s for --wait-timeout 45s, got %v", target.Timeout)
	}

	parsedTarget, rest, err := extractGlobalTargetFlags([]string{"--json", "false", "bot", "list"})
	if err != nil || parsedTarget.JSON || len(rest) != 2 || rest[0] != "bot" {
		t.Fatalf("extractGlobalTargetFlags(--json false): target=%+v rest=%v err=%v", parsedTarget, rest, err)
	}
	if !isControlPlaneSubcommand([]string{"--json", "false", "bot", "list"}) {
		t.Fatal("isControlPlaneSubcommand must skip --json false value")
	}

	t.Setenv("NEOWARP_BOT_CLI", "")
	t.Setenv("NEOWARP_BOT_INITIATOR", "")
	if gotInit, ierr := resolveCLIInitiator(""); ierr != nil || gotInit != policy.InitiatorEvent {
		t.Fatalf("default CLI initiator = (%q, %v), want event", gotInit, ierr)
	}
	t.Setenv("NEOWARP_BOT_CLI", "neowarpd")
	if gotInit, ierr := resolveCLIInitiator(""); ierr != nil || gotInit != policy.InitiatorHandoff {
		t.Fatalf("bot CLI initiator = (%q, %v), want handoff", gotInit, ierr)
	}
	if _, ierr := resolveCLIInitiator("person"); ierr == nil {
		t.Fatal("bot CLI must reject --initiator person")
	}

	dir2 := t.TempDir()
	ep2, err := ipc.DefaultEndpoint(dir2)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	dCtx, dCancel := context.WithCancel(ctx)
	defer dCancel()
	ready := make(chan struct{})
	dErr := make(chan error, 1)
	go func() {
		dErr <- runDaemonWithOptions(dCtx, Config{DataDir: dir2, IdleTimeout: 0}, bytes.NewReader(nil), io.Discard, io.Discard, daemonOptions{
			OnReady: func(*Daemon) { close(ready) },
		})
	}()
	<-ready
	time.Sleep(40 * time.Millisecond)
	t.Setenv("NEOWARP_IPC_ENDPOINT", ep2.Address)

	var compactOut, compactErr bytes.Buffer
	if code := runCLI([]string{"bot", "list", "--json", "false"}, bytes.NewReader(nil), &compactOut, &compactErr); code != 0 {
		t.Fatalf("compact bot list exited %d: %s", code, compactErr.String())
	}
	if strings.Contains(strings.TrimSpace(compactOut.String()), "\n") {
		t.Fatalf("expected compact single-line JSON with --json false, got %q", compactOut.String())
	}
	dCancel()
	<-dErr

	kaCfg, err := parseFlags([]string{"-keep-alive"}, io.Discard)
	if err != nil || !kaCfg.KeepAlive || kaCfg.IdleTimeout <= 0 {
		t.Fatalf("parseFlags(-keep-alive) = (%+v, %v), want KeepAlive=true and positive IdleTimeout", kaCfg, err)
	}
	kaDaemon, err := newDaemonWithOptions(ctx, Config{DataDir: t.TempDir(), IdleTimeout: 30 * time.Second, KeepAlive: true}, nil, nil, daemonOptions{})
	if err != nil {
		t.Fatalf("newDaemonWithOptions(-keep-alive): %v", err)
	}
	defer kaDaemon.Close()
	if !kaDaemon.keepAlive.Load() {
		t.Fatal("expected d.keepAlive initialized from Config.KeepAlive")
	}
	if _, err := kaDaemon.handleBotRuntimeKeepAlive(ctx, json.RawMessage(`{"keep_alive":false}`)); err != nil {
		t.Fatalf("handleBotRuntimeKeepAlive(false): %v", err)
	}
	if kaDaemon.keepAlive.Load() {
		t.Fatal("expected d.keepAlive to become false after RPC update")
	}
}

func TestDaemonConcurrencyCLIDoubleDashSnoozeAutonomyAndSelectedSkills(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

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
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var created bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug":                   "skilled-bot",
		"name":                   "Skilled Bot",
		"agent":                  "codex",
		"look_around_enabled":    true,
		"tidy_up_enabled":        false,
		"skill_learning_enabled": true,
		"selected_skills":        []string{"pr-review", "test-triage", "pr-review"},
	}, &created); err != nil {
		t.Fatalf("bot.create with autonomy & skills: %v", err)
	}
	if !created.LookAroundEnabled || created.TidyUpEnabled || !created.SkillLearningEnabled {
		t.Fatalf("unexpected created autonomy flags: %+v", created)
	}
	skillDirs, err := home.BotOwnSkillFolders(created.Folder)
	if err != nil || len(skillDirs) != 2 {
		t.Fatalf("expected 2 installed starter skills, got dirs=%v err=%v", skillDirs, err)
	}
	var rpcErr *rpcv1.Error
	err = cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug":            "bad-skill-bot",
		"agent":           "codex",
		"selected_skills": []string{"../escape"},
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("invalid selected_skills = %v, want CodeInvalidParams", err)
	}

	var updated bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, map[string]any{
		"bot_id":              created.ID,
		"look_around_enabled": false,
		"tidy_up_enabled":     true,
	}, &updated); err != nil {
		t.Fatalf("bot.update autonomy: %v", err)
	}
	if updated.LookAroundEnabled || !updated.TidyUpEnabled || !updated.SkillLearningEnabled {
		t.Fatalf("unexpected updated autonomy flags: %+v", updated)
	}
	var fetched bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotGet, map[string]any{"bot_id": created.ID}, &fetched); err != nil {
		t.Fatalf("bot.get: %v", err)
	}
	if fetched.LookAroundEnabled || !fetched.TidyUpEnabled || !fetched.SkillLearningEnabled {
		t.Fatalf("bot.get lost autonomy flags: %+v", fetched)
	}
	var listed struct {
		Bots []bots.Bot `json:"bots"`
	}
	if err := cli.Call(ctx, rpcv1.MethodBotList, nil, &listed); err != nil || len(listed.Bots) != 1 {
		t.Fatalf("bot.list = (%+v, %v)", listed, err)
	}
	if listed.Bots[0].LookAroundEnabled || !listed.Bots[0].TidyUpEnabled || !listed.Bots[0].SkillLearningEnabled {
		t.Fatalf("bot.list lost autonomy flags: %+v", listed.Bots[0])
	}

	var item items.Item
	if err := cli.Call(ctx, rpcv1.MethodBotItemAdd, map[string]any{
		"bot_id": created.ID, "title": "Needs owner decision", "status": "needs-you",
	}, &item); err != nil {
		t.Fatalf("bot.item.add: %v", err)
	}
	snoozeUntil := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	var snoozed items.Item
	if err := cli.Call(ctx, rpcv1.MethodBotItemSnooze, map[string]any{
		"item_uid":         item.UID,
		"snoozed_until":    snoozeUntil.Format(time.RFC3339),
		"expected_version": item.Version,
		"actor":            map[string]any{"kind": "owner", "id": "owner"},
	}, &snoozed); err != nil {
		t.Fatalf("bot.item.snooze on needs-you: %v", err)
	}
	if snoozed.SnoozedUntil == nil || !snoozed.SnoozedUntil.Equal(snoozeUntil) || snoozed.Version != item.Version+1 {
		t.Fatalf("unexpected snoozed item: %+v", snoozed)
	}
	err = cli.Call(ctx, rpcv1.MethodBotItemSnooze, map[string]any{
		"item_uid": item.UID, "snoozed_until": "not-a-time",
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeInvalidParams {
		t.Fatalf("invalid snoozed_until = %v, want CodeInvalidParams", err)
	}
	err = cli.Call(ctx, rpcv1.MethodBotItemSnooze, map[string]any{
		"item_uid": item.UID, "snoozed_until": snoozeUntil.Format(time.RFC3339), "expected_version": item.Version,
	}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeStaleRevision {
		t.Fatalf("stale expected_version snooze = %v, want CodeStaleRevision", err)
	}

	var run control.Run
	if err := cli.Call(ctx, rpcv1.MethodBotOrchRunCreate, map[string]any{
		"bot_id": created.ID, "objective": "concurrency test",
	}, &run); err != nil {
		t.Fatalf("runCreate: %v", err)
	}
	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()
	var wg sync.WaitGroup
	waiters := make([]*ipc.Client, 6)
	for i := range waiters {
		wc := attachTestIPCClient(t, ctx, d, nil)
		waiters[i] = wc
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = wc.Call(waitCtx, rpcv1.MethodBotOrchCheck, map[string]any{
				"run_id":         run.ID,
				"mailbox_handle": fmt.Sprintf("worker-%d", idx),
				"wait":           true,
				"timeout_ms":     2000,
			}, nil)
		}()
	}
	waitUntil(t, 2*time.Second, "6 waiters active", func() bool {
		return d.botsSvc.ActiveWaiters() == 6
	})

	probe := attachTestIPCClient(t, ctx, d, nil)
	var st rpcv1.DaemonStatusResult
	if err := probe.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		t.Fatalf("daemon.status starved by 6 waiters: %v", err)
	}
	if err := probe.Call(ctx, rpcv1.MethodBotOrchSend, map[string]any{
		"run_id": run.ID, "from_handle": "coordinator", "to_handle": "worker-0", "subject": "wake", "body": "go",
	}, nil); err != nil {
		t.Fatalf("bot.orchestration.send starved by 6 waiters: %v", err)
	}
	cancelWait()
	for _, wc := range waiters {
		_ = wc.Close()
	}
	wg.Wait()
	waitUntil(t, 2*time.Second, "waiter sem drained", func() bool {
		return d.botsSvc.ActiveWaiters() == 0
	})

	waitCap := d.botsSvc.WaitCapacity()
	for i := 0; i < waitCap; i++ {
		if !d.botsSvc.AcquireWaitSlot() {
			t.Fatalf("expected wait slot %d to be acquired", i)
		}
	}
	err = probe.Call(ctx, rpcv1.MethodBotOrchCheck, map[string]any{
		"run_id": run.ID, "mailbox_handle": "overflow", "wait": true, "timeout_ms": 500,
	}, nil)
	for i := 0; i < waitCap; i++ {
		d.botsSvc.ReleaseWaitSlot()
	}
	if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeResourceExhausted {
		t.Fatalf("overflow wait check = %v, want CodeResourceExhausted", err)
	}
	if err := probe.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		t.Fatalf("daemon.status must stay available when wait pool is saturated: %v", err)
	}

	target := cliTargetConfig{JSON: true}
	var errBuf bytes.Buffer
	m1, p1, err := buildBotItemCall("show", []string{"--", "-dash-item"}, &target, &errBuf)
	if err != nil || m1 != rpcv1.MethodBotItemShow {
		t.Fatalf("bot item show -- -dash-item failed: method=%q err=%v stderr=%s", m1, err, errBuf.String())
	}
	if p1.(map[string]any)["item_uid"] != "-dash-item" {
		t.Fatalf("expected item_uid=-dash-item, got %+v", p1)
	}
	m2, p2, err := buildFileCall("open", []string{"--worktree-root", t.TempDir(), "--", "-dash-file.txt"}, &target, &errBuf)
	if err != nil || m2 != rpcv1.MethodControlExecute {
		t.Fatalf("file open -- -dash-file.txt failed: method=%q err=%v stderr=%s", m2, err, errBuf.String())
	}
	cp2, ok := p2.(controlExecuteParams)
	if !ok || cp2.Operation != "file.open" || cp2.Arguments["path"] != "-dash-file.txt" {
		t.Fatalf("expected control.execute file.open path=-dash-file.txt, got %+v", p2)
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
	if d.botsSvc.Dispatcher().ActiveWorkers() != 0 || d.botsSvc.Dispatcher().DaemonCount() != 0 {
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
	if d.botsSvc.Dispatcher().ActiveWorkers() != 0 || d.botsSvc.Dispatcher().DaemonCount() != 0 {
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
	if d.botsSvc.Dispatcher().DaemonCount() != 0 {
		t.Fatalf("WakeNone schedule must keep DaemonCount() == 0, got %d", d.botsSvc.Dispatcher().DaemonCount())
	}
	if d.botsSvc.Dispatcher().ActiveWorkers() != 1 {
		t.Fatalf("expected 1 active schedule worker, got %d", d.botsSvc.Dispatcher().ActiveWorkers())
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
	if d.botsSvc.Dispatcher().ActiveWorkers() != 0 || d.botsSvc.Dispatcher().DaemonCount() != 0 {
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
	if d.botsSvc.Dispatcher().ActiveWorkers() != 0 {
		t.Fatalf("expected 0 active workers after schedule removal, got %d", d.botsSvc.Dispatcher().ActiveWorkers())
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
	if d.botsSvc.Dispatcher().ActiveWorkers() != 1 {
		t.Fatalf("expected active worker after re-enable, got %d", d.botsSvc.Dispatcher().ActiveWorkers())
	}

	disp := d.botsSvc.Dispatcher()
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

	d.botsSvc.Power().Clock.Suspend()
	var lookDeferred rpcv1.BotLookAroundRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{
		BotID:     bot.ID,
		Scheduled: true,
	}, &lookDeferred); err != nil {
		t.Fatalf("bot.look_around.run deferred: %v", err)
	}
	d.botsSvc.Power().Clock.Resume()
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

func TestDaemonBotSessionReceivesPreambleAndOpenUIBootstrapRegularChatDoesNot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	adp := &fakeChatAdapter{}
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			EnableLiveAdapters: true,
			AdapterFactory:     func(string) (adapters.Adapter, error) { return adp, nil },
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "ui-bot", "name": "UI Bot", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	agentsMD, err := os.ReadFile(filepath.Join(bot.Folder, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	if !strings.Contains(string(agentsMD), "### OpenUI Interactive Views") {
		t.Fatalf("expected OpenUI guide in managed AGENTS.md, got:\n%s", string(agentsMD))
	}

	botSessID := "bot-" + bot.ID + "-default"
	regularWS := t.TempDir()
	for _, sc := range []struct {
		id  string
		dir string
	}{
		{id: botSessID, dir: regularWS},
		{id: "chat-regular-1", dir: regularWS},
	} {
		if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id":            sc.id,
			"workspace_dir": sc.dir,
			"provider_kind": "codex",
			"title":         sc.id,
		}, nil); err != nil {
			t.Fatalf("chat.session.create %s: %v", sc.id, err)
		}
		if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id": sc.id,
			"message_id": "m-" + sc.id,
			"text":       "hello",
		}, nil); err != nil {
			t.Fatalf("chat.session.send %s: %v", sc.id, err)
		}
	}

	waitUntil(t, 3*time.Second, "both live sessions opened", func() bool {
		adp.mu.Lock()
		defer adp.mu.Unlock()
		return len(adp.configs) >= 2
	})

	adp.mu.Lock()
	var botCfg, regCfg adapters.SessionConfig
	var hasBotCfg, hasRegCfg bool
	for _, cfg := range adp.configs {
		if cfg.Env["NEOWARP_BOT_ID"] != "" {
			botCfg = cfg
			hasBotCfg = true
		} else {
			regCfg = cfg
			hasRegCfg = true
		}
	}
	adp.mu.Unlock()
	if !hasBotCfg || !hasRegCfg {
		t.Fatalf("expected one bot config and one regular config, got bot=%v reg=%v", hasBotCfg, hasRegCfg)
	}

	if botCfg.CWD != bot.Folder {
		t.Fatalf("bot session CWD = %q, want %q", botCfg.CWD, bot.Folder)
	}
	if botCfg.Env["NEOWARP_BOT_ID"] != bot.ID || botCfg.Env["NEOWARP_BOT_CLI"] == "" {
		t.Fatalf("unexpected bot session env: %+v", botCfg.Env)
	}
	for _, want := range []string{"## SOUL.md", "### OpenUI Interactive Views", "@OpenDiff", "@ToAssistant"} {
		if !strings.Contains(botCfg.Instructions, want) {
			t.Fatalf("bot session Instructions missing %q", want)
		}
	}

	if regCfg.CWD != regularWS {
		t.Fatalf("regular chat CWD = %q, want %q", regCfg.CWD, regularWS)
	}
	if regCfg.Instructions != "" {
		t.Fatalf("regular chat must not receive OpenUI or bot instructions, got %q", regCfg.Instructions)
	}
	if _, hasBotID := regCfg.Env["NEOWARP_BOT_ID"]; hasBotID {
		t.Fatalf("regular chat must not receive bot env, got %+v", regCfg.Env)
	}
}

func TestBotSessionCRUDLegacyPickupAndLookup(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "multi-sess", "name": "Ops", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	var initList rpcv1.BotSessionListResult
	if err := cli.Call(ctx, rpcv1.MethodBotSessionList, rpcv1.BotSessionListParams{BotID: bot.ID}, &initList); err != nil {
		t.Fatalf("bot.session.list initial: %v", err)
	}
	if len(initList.Sessions) != 1 || initList.Sessions[0].ChatID != "default" || !initList.Sessions[0].IsHome {
		t.Fatalf("expected synthesized Main chat home session, got %+v", initList.Sessions)
	}

	var s2, s3 rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{BotID: bot.ID}, &s2); err != nil {
		t.Fatalf("bot.session.create #1: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{BotID: bot.ID}, &s3); err != nil {
		t.Fatalf("bot.session.create #2: %v", err)
	}
	if s2.ChatID == "" || s3.ChatID == "" || s2.ChatID == s3.ChatID {
		t.Fatalf("expected distinct generated chat IDs, got s2=%+v s3=%+v", s2, s3)
	}
	if s2.Title != "Session 2" || s3.Title != "Session 3" {
		t.Fatalf("expected auto-numbered titles Session 2/3, got %q / %q", s2.Title, s3.Title)
	}

	db, err := d.ensureLazyDBLocked(ctx)
	if err != nil {
		t.Fatalf("ensureLazyDBLocked: %v", err)
	}
	row, ok := lookupBotForSession(ctx, db, s2.SessionID)
	if !ok || row.id != bot.ID {
		t.Fatalf("lookupBotForSession(%q) = (%+v, %v), want bot %q", s2.SessionID, row, ok, bot.ID)
	}

	var renamed rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionRename, rpcv1.BotSessionRenameParams{
		BotID: bot.ID, ChatID: s2.ChatID, Title: "Debug login",
	}, &renamed); err != nil {
		t.Fatalf("bot.session.rename: %v", err)
	}
	if renamed.Title != "Debug login" {
		t.Fatalf("renamed title = %q, want Debug login", renamed.Title)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO chat_sessions (id, workspace_dir, provider_kind, claim_status, title, created_at, updated_at)
		VALUES (?, ?, 'codex', 'idle', 'Ignored Group', ?, ?)`,
		"bot-"+bot.ID+"-group-room1", bot.Folder, now, now,
	); err != nil {
		t.Fatalf("insert group session: %v", err)
	}

	var listed rpcv1.BotSessionListResult
	if err := cli.Call(ctx, rpcv1.MethodBotSessionList, rpcv1.BotSessionListParams{}, &listed); err != nil {
		t.Fatalf("bot.session.list all: %v", err)
	}
	if len(listed.Sessions) != 3 {
		t.Fatalf("expected 3 sessions (default + s2 + s3, excluding group), got %+v", listed.Sessions)
	}
	if !listed.Sessions[0].IsHome || listed.Sessions[0].ChatID != "default" {
		t.Fatalf("expected Main chat pinned first, got %+v", listed.Sessions[0])
	}

	if err := cli.Call(ctx, rpcv1.MethodBotSessionDelete, rpcv1.BotSessionDeleteParams{
		BotID: bot.ID, ChatID: s3.ChatID,
	}, nil); err != nil {
		t.Fatalf("bot.session.delete side chat: %v", err)
	}
	var afterDel rpcv1.BotSessionListResult
	if err := cli.Call(ctx, rpcv1.MethodBotSessionList, rpcv1.BotSessionListParams{BotID: bot.ID}, &afterDel); err != nil {
		t.Fatalf("bot.session.list after delete: %v", err)
	}
	for _, s := range afterDel.Sessions {
		if s.ChatID == s3.ChatID {
			t.Fatalf("deleted session %q still returned in list: %+v", s3.ChatID, afterDel.Sessions)
		}
	}

	defaultSessID := "bot-" + bot.ID + "-default"
	if _, err := db.ExecContext(ctx, `
		INSERT OR REPLACE INTO chat_sessions (id, workspace_dir, provider_kind, provider_session_id, claim_status, title, created_at, updated_at)
		VALUES (?, ?, 'agy', 'dead-provider-id', 'idle', 'Main chat', ?, ?)`,
		defaultSessID, bot.Folder, now, now,
	); err != nil {
		t.Fatalf("seed default chat_sessions: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT OR REPLACE INTO chat_state (session_id, epoch, last_activity_at) VALUES (?, 'epoch-1', ?)`,
		defaultSessID, now,
	); err != nil {
		t.Fatalf("seed default chat_state: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO chat_items (session_id, epoch, item_id, ordinal, revision, sequence, kind, role, lifecycle_state, payload_json, created_at, updated_at)
		VALUES (?, 'epoch-1', 'old-msg-1', 1, 1, 1, 'message', 'user', 'completed', '{"text":"broken"}', ?, ?)`,
		defaultSessID, now, now,
	); err != nil {
		t.Fatalf("seed default chat_items: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSessionDelete, rpcv1.BotSessionDeleteParams{
		BotID: bot.ID, ChatID: "default",
	}, nil); err != nil {
		t.Fatalf("bot.session.delete default: %v", err)
	}
	var afterDelDefault rpcv1.BotSessionListResult
	if err := cli.Call(ctx, rpcv1.MethodBotSessionList, rpcv1.BotSessionListParams{BotID: bot.ID}, &afterDelDefault); err != nil {
		t.Fatalf("bot.session.list after delete default: %v", err)
	}
	for _, s := range afterDelDefault.Sessions {
		if s.ChatID == "default" {
			t.Fatalf("deleted Main chat resurrected in list: %+v", afterDelDefault.Sessions)
		}
	}
	var itemCnt int
	var stalePID string
	_ = db.QueryRowContext(ctx, `SELECT COUNT(1) FROM chat_items WHERE session_id = ?`, defaultSessID).Scan(&itemCnt)
	_ = db.QueryRowContext(ctx, `SELECT provider_session_id FROM chat_sessions WHERE id = ?`, defaultSessID).Scan(&stalePID)
	if itemCnt != 0 || stalePID != "" {
		t.Fatalf("deleted Main chat left residue: items=%d provider_session_id=%q", itemCnt, stalePID)
	}
	for _, rem := range afterDelDefault.Sessions {
		if err := cli.Call(ctx, rpcv1.MethodBotSessionDelete, rpcv1.BotSessionDeleteParams{
			BotID: bot.ID, ChatID: rem.ChatID,
		}, nil); err != nil {
			t.Fatalf("delete remaining session %s: %v", rem.ChatID, err)
		}
	}
	var afterDelAll rpcv1.BotSessionListResult
	if err := cli.Call(ctx, rpcv1.MethodBotSessionList, rpcv1.BotSessionListParams{BotID: bot.ID}, &afterDelAll); err != nil {
		t.Fatalf("bot.session.list after deleting all: %v", err)
	}
	if len(afterDelAll.Sessions) != 0 {
		t.Fatalf("deleting all sessions must not resurrect default, got %+v", afterDelAll.Sessions)
	}
	var reopenedDefault rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "default", IsHome: true,
	}, &reopenedDefault); err != nil {
		t.Fatalf("recreate default after delete: %v", err)
	}
	var checkSess map[string]any
	if err := cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": reopenedDefault.SessionID}, &checkSess); err != nil {
		t.Fatalf("chat.session.get on recreated default: %v", err)
	}
}

func TestBotD2FullWiringToolsSchedulesUpNextSkillsMemoryAndCLIHome(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	adp := &fakeChatAdapter{}
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			EnableLiveAdapters: true,
			RelayConfig:        &relay.RelayConfig{Store: relay.NewCredentialStore(dataDir, testAGUIMemSealer{})},
			AdapterFactory: func(_ string) (adapters.Adapter, error) {
				return adp, nil
			},
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	customCodexHome := filepath.Join(t.TempDir(), "custom-codex")
	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:             "full-d2",
		Name:             "FullD2",
		Agent:            "codex",
		TemplateID:       "code-reviewer",
		SelectedSkills:   []string{"pr-review", "test-triage"},
		CLIHomeOverrides: map[string]string{"codex": customCodexHome},
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	var skillsRes rpcv1.BotSkillsListResult
	if err := cli.Call(ctx, rpcv1.MethodBotSkillsList, rpcv1.BotSkillsListParams{BotID: bot.ID}, &skillsRes); err != nil {
		t.Fatalf("bot.skills.list: %v", err)
	}
	if len(skillsRes.Own) != 2 {
		t.Fatalf("expected 2 installed own skills, got %+v", skillsRes.Own)
	}

	if err := os.MkdirAll(filepath.Join(bot.Folder, "memory"), 0o700); err != nil {
		t.Fatalf("mkdir memory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bot.Folder, "memory", "release.md"), []byte("- note\n"), 0o600); err != nil {
		t.Fatalf("write topic: %v", err)
	}
	var memRes rpcv1.BotMemoryListResult
	if err := cli.Call(ctx, rpcv1.MethodBotMemoryList, rpcv1.BotMemoryListParams{BotID: bot.ID}, &memRes); err != nil {
		t.Fatalf("bot.memory.list: %v", err)
	}
	if memRes.TopicsCount != 1 {
		t.Fatalf("expected topics_count=1, got %+v", memRes)
	}

	var stdioTool, httpTool rpcv1.BotToolRecord
	if err := cli.Call(ctx, rpcv1.MethodBotToolsUpsert, rpcv1.BotToolUpsertParams{
		BotID:   bot.ID,
		Name:    "local-idx",
		Kind:    "stdio",
		Command: "gitnexus-mcp",
		Args:    []string{"--repo", "."},
	}, &stdioTool); err != nil {
		t.Fatalf("bot.tools.upsert stdio: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotToolsUpsert, rpcv1.BotToolUpsertParams{
		BotID:    bot.ID,
		Name:     "linear",
		Kind:     "http",
		URL:      "https://mcp.linear.example/mcp",
		AuthMode: "bearer",
		APIKey:   "lin_api_secret_123456",
	}, &httpTool); err != nil {
		t.Fatalf("bot.tools.upsert http: %v", err)
	}
	rawTools, err := os.ReadFile(filepath.Join(bot.Folder, "tools.json"))
	if err != nil {
		t.Fatalf("read tools.json: %v", err)
	}
	if strings.Contains(string(rawTools), "lin_api_secret_123456") {
		t.Fatalf("tools.json must never store plaintext secret: %s", string(rawTools))
	}

	var toolsRes rpcv1.BotToolsListResult
	if err := cli.Call(ctx, rpcv1.MethodBotToolsList, rpcv1.BotToolsListParams{BotID: bot.ID}, &toolsRes); err != nil {
		t.Fatalf("bot.tools.list: %v", err)
	}
	if len(toolsRes.Tools) != 2 || !httpTool.Connected {
		t.Fatalf("unexpected tools list: %+v", toolsRes.Tools)
	}

	var schedRec rpcv1.BotScheduleRecord
	if err := cli.Call(ctx, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
		TriggerID:      "morning-digest",
		BotID:          bot.ID,
		Name:           "Morning Digest",
		Schedule:       "0 9 * * 1-5",
		Prompt:         "Summarize open PRs",
		Enabled:        true,
		OptInConfirmed: true,
	}, &schedRec); err != nil {
		t.Fatalf("bot.schedule.set: %v", err)
	}
	if schedRec.Prompt != "Summarize open PRs" {
		t.Fatalf("schedule prompt not persisted: %+v", schedRec)
	}

	var schedRun rpcv1.BotScheduleRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotScheduleRun, rpcv1.BotScheduleRunParams{
		TriggerID: "morning-digest",
	}, &schedRun); err != nil {
		t.Fatalf("bot.schedule.run: %v", err)
	}
	if schedRun.SessionID == "" || schedRun.Status != "started" {
		t.Fatalf("unexpected schedule run result: %+v", schedRun)
	}

	waitUntil(t, 3*time.Second, "schedule session launched with CLI override and bot MCP tools", func() bool {
		adp.mu.Lock()
		defer adp.mu.Unlock()
		return len(adp.configs) >= 1
	})
	adp.mu.Lock()
	launchCfg := adp.configs[0]
	adp.mu.Unlock()
	if launchCfg.AccountHome != customCodexHome {
		t.Fatalf("expected AccountHome=%q from CLIHomeOverrides, got %q", customCodexHome, launchCfg.AccountHome)
	}
	var sawStdio, sawRelayedHTTP bool
	for _, srv := range launchCfg.MCPServers {
		if srv.Name == "local-idx" && srv.Command == "gitnexus-mcp" {
			sawStdio = true
		}
		if srv.Name == "linear" && strings.Contains(srv.URL, "/bot-tools/") && srv.Headers["Authorization"] != "" {
			sawRelayedHTTP = true
		}
	}
	if !sawStdio || !sawRelayedHTTP {
		t.Fatalf("expected stdio + relayed HTTP MCP tools injected into bot session, got %+v", launchCfg.MCPServers)
	}

	var sug rpcv1.BotSuggestionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSuggestAdd, rpcv1.BotSuggestAddParams{
		BotID: bot.ID,
		Title: "Review failing CI",
		Why:   "Check failed on main",
		Ask:   "Inspect the failing CI job and propose a fix",
	}, &sug); err != nil {
		t.Fatalf("bot.suggest.add: %v", err)
	}
	var started rpcv1.BotSuggestStartResult
	if err := cli.Call(ctx, rpcv1.MethodBotSuggestStart, rpcv1.BotSuggestIDParams{
		BotID: bot.ID, SuggestionID: sug.ID,
	}, &started); err != nil {
		t.Fatalf("bot.suggest.start: %v", err)
	}
	if started.Session.SessionID == "" || started.Suggestion.Status != "started" {
		t.Fatalf("unexpected start suggestion result: %+v", started)
	}

	var lookRes rpcv1.BotLookAroundRunResult
	if err := cli.Call(ctx, rpcv1.MethodBotLookNow, rpcv1.BotLookAroundRunParams{
		BotID: bot.ID,
	}, &lookRes); err != nil {
		t.Fatalf("bot.look_around.run: %v", err)
	}
	if lookRes.SessionID == "" || !lookRes.Allowed {
		t.Fatalf("expected real look-around session launched, got %+v", lookRes)
	}

	if err := cli.Call(ctx, rpcv1.MethodBotToolsDelete, rpcv1.BotToolDeleteParams{
		BotID: bot.ID, Name: "linear",
	}, nil); err != nil {
		t.Fatalf("bot.tools.delete: %v", err)
	}
	var afterDelTools rpcv1.BotToolsListResult
	if err := cli.Call(ctx, rpcv1.MethodBotToolsList, rpcv1.BotToolsListParams{BotID: bot.ID}, &afterDelTools); err != nil {
		t.Fatalf("bot.tools.list after delete: %v", err)
	}
	if len(afterDelTools.Tools) != 1 {
		t.Fatalf("expected 1 remaining tool after delete, got %+v", afterDelTools.Tools)
	}
}

func TestBotWidgetsTemplatesAndSecretsRPCs(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "ui-bot", "name": "UI Bot", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	var savedWidget home.HomeWidgetRecord
	if err := cli.Call(ctx, methodBotWidgetUpsert, map[string]any{
		"bot_id":        bot.ID,
		"id":            "w-kpi",
		"title":         "Release Metrics",
		"openui_source": `root = Card("Metrics")`,
		"state":         map[string]any{"count": 1, "env": "staging"},
		"pinned":        true,
	}, &savedWidget); err != nil {
		t.Fatalf("bot.widget.upsert: %v", err)
	}
	if savedWidget.ID != "w-kpi" || savedWidget.Revision != 1 {
		t.Fatalf("unexpected widget: %+v", savedWidget)
	}

	var edited home.HomeWidgetRecord
	if err := cli.Call(ctx, methodBotWidgetEdit, map[string]any{
		"bot_id":       bot.ID,
		"widget_id":    "w-kpi",
		"field_key":    "count",
		"value":        2,
		"expected_rev": 1,
	}, &edited); err != nil {
		t.Fatalf("bot.widget.edit: %v", err)
	}
	if edited.Revision != 2 || edited.State["count"] != float64(2) {
		t.Fatalf("unexpected edited widget: %+v", edited)
	}

	err := cli.Call(ctx, methodBotWidgetEdit, map[string]any{
		"bot_id":       bot.ID,
		"widget_id":    "w-kpi",
		"field_key":    "count",
		"value":        99,
		"expected_rev": 1,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeStaleRevision)

	var wList struct {
		Widgets []home.HomeWidgetRecord `json:"widgets"`
	}
	if err := cli.Call(ctx, methodBotWidgetList, map[string]any{"bot_id": bot.ID}, &wList); err != nil {
		t.Fatalf("bot.widget.list: %v", err)
	}
	if len(wList.Widgets) != 1 || wList.Widgets[0].Revision != 2 {
		t.Fatalf("unexpected widget list: %+v", wList)
	}

	var delRes map[string]any
	if err := cli.Call(ctx, methodBotWidgetDelete, map[string]any{"bot_id": bot.ID, "id": "w-kpi"}, &delRes); err != nil {
		t.Fatalf("bot.widget.delete: %v", err)
	}
	if delRes["ok"] != true {
		t.Fatalf("expected ok=true on widget delete, got %+v", delRes)
	}

	var savedTpl home.SavedTemplate
	if err := cli.Call(ctx, methodBotTemplateSave, map[string]any{
		"bot_id":           bot.ID,
		"id":               "tpl-1",
		"name":             "Deploy Board",
		"description":      "Status cards",
		"data_description": "Array of services",
		"openui_source":    `root = Card("Board")`,
	}, &savedTpl); err != nil {
		t.Fatalf("bot.template.save: %v", err)
	}
	var tplList struct {
		Templates []home.SavedTemplate `json:"templates"`
	}
	if err := cli.Call(ctx, methodBotTemplateList, map[string]any{"bot_id": bot.ID}, &tplList); err != nil {
		t.Fatalf("bot.template.list: %v", err)
	}
	if len(tplList.Templates) != 1 || tplList.Templates[0].ID != "tpl-1" {
		t.Fatalf("unexpected template list: %+v", tplList)
	}
	if err := cli.Call(ctx, methodBotTemplateDelete, map[string]any{"bot_id": bot.ID, "id": "tpl-1"}, &delRes); err != nil {
		t.Fatalf("bot.template.delete: %v", err)
	}
	if delRes["ok"] != true {
		t.Fatalf("expected ok=true on template delete, got %+v", delRes)
	}

	var rawReceipt json.RawMessage
	if err := cli.Call(ctx, methodBotSecretSubmit, map[string]any{
		"bot_id":     bot.ID,
		"session_id": "sess-sec",
		"key":        "OPENAI_API_KEY",
		"value":      "sk-top-secret-never-echo",
		"scope":      "once",
	}, &rawReceipt); err != nil {
		t.Fatalf("bot.secret.submit: %v", err)
	}
	if strings.Contains(string(rawReceipt), "sk-top-secret-never-echo") {
		t.Fatalf("bot.secret.submit echoed secret value: %s", string(rawReceipt))
	}
	var receipt control.SecretReceipt
	if err := json.Unmarshal(rawReceipt, &receipt); err != nil || !receipt.OK ||
		receipt.Key != "OPENAI_API_KEY" || receipt.Scope != control.SecretScopeOnce {
		t.Fatalf("unexpected secret receipt: %s (%v)", string(rawReceipt), err)
	}
	val, scope, err := d.botUIRuntime().secrets.Consume(bot.ID, "sess-sec", "OPENAI_API_KEY")
	if err != nil || val != "sk-top-secret-never-echo" || scope != control.SecretScopeOnce {
		t.Fatalf("vault.Consume(once) = (%q, %q, %v)", val, scope, err)
	}
	if _, _, err := d.botUIRuntime().secrets.Consume(bot.ID, "sess-sec", "OPENAI_API_KEY"); !errors.Is(err, control.ErrSecretNotFound) {
		t.Fatalf("once secret must be wiped after first Consume, got %v", err)
	}
}

func TestBotUIPromptsAwaitNotDrawnAndRestartPersistenceRPCs(t *testing.T) {
	dataDir := t.TempDir()
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	d1, err := newDaemonWithOptions(
		ctx1,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel1,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions(1): %v", err)
	}
	cliA := attachTestIPCClient(t, ctx1, d1, nil)
	cliB := attachTestIPCClient(t, ctx1, d1, nil)

	var bot bots.Bot
	if err := cliA.Call(ctx1, rpcv1.MethodBotCreate, map[string]any{
		"slug": "prompt-bot", "name": "Prompt Bot", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	awaitDone := make(chan struct {
		out control.UIPromptOutcome
		err error
	}, 1)
	go func() {
		var out control.UIPromptOutcome
		cerr := cliA.Call(ctx1, methodBotUIPromptCreate, map[string]any{
			"id":         "uip-await-1",
			"bot_id":     bot.ID,
			"session_id": "sess-p",
			"mode":       control.UIPromptModeAwaitAnswer,
			"title":      "Deploy Confirm",
			"timeout_ms": 5000,
			"schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"env": map[string]any{"type": "string", "enum": []any{"staging", "prod"}},
				},
			},
		}, &out)
		awaitDone <- struct {
			out control.UIPromptOutcome
			err error
		}{out: out, err: cerr}
	}()

	waitForRPCPendingPrompt(t, ctx1, cliB, bot.ID, "uip-await-1")

	var ndRes control.NotDrawnResult
	if err := cliB.Call(ctx1, methodBotUIPromptNotDrawn, map[string]any{
		"id":          "uip-await-1",
		"diagnostics": []string{"layout overflow"},
	}, &ndRes); err != nil {
		t.Fatalf("bot.ui_prompt.not_drawn: %v", err)
	}
	if !ndRes.CanRetry || ndRes.NotDrawnCount != 1 {
		t.Fatalf("unexpected not_drawn result: %+v", ndRes)
	}

	firstCreate := <-awaitDone
	assertRPCErrorCode(t, firstCreate.err, rpcv1.CodeOperationConflict)

	go func() {
		var out control.UIPromptOutcome
		cerr := cliA.Call(ctx1, methodBotUIPromptCreate, map[string]any{
			"id":            "uip-await-2",
			"bot_id":        bot.ID,
			"session_id":    "sess-p",
			"mode":          control.UIPromptModeAwaitAnswer,
			"title":         "Deploy Confirm Retry",
			"openui_source": `root = Card("Fixed")`,
			"retry_of":      "uip-await-1",
			"timeout_ms":    5000,
		}, &out)
		awaitDone <- struct {
			out control.UIPromptOutcome
			err error
		}{out: out, err: cerr}
	}()
	waitForRPCPendingPrompt(t, ctx1, cliB, bot.ID, "uip-await-2")
	var subRec control.UIPromptRecord
	if err := cliB.Call(ctx1, methodBotUIPromptSubmit, map[string]any{
		"id":      "uip-await-2",
		"summary": "Confirmed",
		"data":    map[string]any{"env": "prod"},
	}, &subRec); err != nil {
		t.Fatalf("bot.ui_prompt.submit: %v", err)
	}
	retryCreate := <-awaitDone
	if retryCreate.err != nil || retryCreate.out.Answer == nil || retryCreate.out.Answer.Summary != "Confirmed" {
		t.Fatalf("retry Create = (%+v, %v)", retryCreate.out, retryCreate.err)
	}

	var deferredOut control.UIPromptOutcome
	if err := cliA.Call(ctx1, methodBotUIPromptCreate, map[string]any{
		"id":            "uip-later-1",
		"bot_id":        bot.ID,
		"session_id":    "sess-p",
		"mode":          control.UIPromptModeAnswerLater,
		"title":         "Async Feedback",
		"openui_source": `root = Card("Async")`,
	}, &deferredOut); err != nil {
		t.Fatalf("bot.ui_prompt.create(answer_later): %v", err)
	}
	d1.Close()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	d2, err := newDaemonWithOptions(
		ctx2,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel2,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions(2): %v", err)
	}
	defer d2.Close()
	cli2 := attachTestIPCClient(t, ctx2, d2, nil)

	var listRes struct {
		Prompts []control.UIPromptRecord `json:"prompts"`
	}
	if err := cli2.Call(ctx2, methodBotUIPromptList, map[string]any{"bot_id": bot.ID}, &listRes); err != nil {
		t.Fatalf("bot.ui_prompt.list after restart: %v", err)
	}
	if len(listRes.Prompts) != 1 || listRes.Prompts[0].ID != "uip-later-1" {
		t.Fatalf("deferred prompt did not survive daemon restart: %+v", listRes.Prompts)
	}

	var declinedRec control.UIPromptRecord
	if err := cli2.Call(ctx2, methodBotUIPromptDecline, map[string]any{
		"id":   "uip-later-1",
		"note": "skip for now",
	}, &declinedRec); err != nil {
		t.Fatalf("bot.ui_prompt.decline after restart: %v", err)
	}
	if declinedRec.Status != "declined" {
		t.Fatalf("unexpected declined record: %+v", declinedRec)
	}
	if err := cli2.Call(ctx2, methodBotUIPromptList, map[string]any{"bot_id": bot.ID}, &listRes); err != nil {
		t.Fatalf("bot.ui_prompt.list after decline: %v", err)
	}
	if len(listRes.Prompts) != 0 {
		t.Fatalf("declined deferred prompt must be cleared, got %+v", listRes.Prompts)
	}
}

func waitForRPCPendingPrompt(t *testing.T, ctx context.Context, cli interface {
	Call(context.Context, string, any, any) error
}, botID, wantID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var listRes struct {
			Prompts []control.UIPromptRecord `json:"prompts"`
		}
		if err := cli.Call(ctx, methodBotUIPromptList, map[string]any{"bot_id": botID}, &listRes); err == nil {
			for _, p := range listRes.Prompts {
				if p.ID == wantID {
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for RPC pending prompt %q", wantID)
}

func TestWarehouseCanvasBoardRPCCliMCPAndDesktopSync(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	var daemonRef *Daemon
	ready := make(chan struct{})
	daemonErr := make(chan error, 1)
	go func() {
		daemonErr <- runDaemonWithOptions(ctx, Config{DataDir: dir, IdleTimeout: 0}, bytes.NewReader(nil), io.Discard, io.Discard, daemonOptions{
			OnReady: func(d *Daemon) {
				daemonRef = d
				close(ready)
			},
		})
	}()
	select {
	case <-ready:
	case err := <-daemonErr:
		t.Fatalf("daemon exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for daemon ready")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-daemonErr:
		case <-time.After(5 * time.Second):
		}
	})
	time.Sleep(40 * time.Millisecond)

	t.Setenv("NEOWARP_IPC_ENDPOINT", ep.Address)

	runCmd := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := runCLI(args, bytes.NewReader(nil), &out, &errBuf)
		if code != 0 {
			t.Fatalf("runCLI(%v) exited %d: stderr=%s", args, code, errBuf.String())
		}
		return out.String()
	}

	cli := attachTestIPCClient(t, ctx, daemonRef, nil)

	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "surface-bot", "name": "Surface Bot", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	t.Setenv("NEOWARP_BOT_ID", bot.ID)
	t.Setenv("NEOWARP_SESSION_ID", "sess-surface-1")

	listRaw := runCmd("warehouse", "list")
	if strings.Contains(listRaw, `"openui_source"`) {
		t.Fatalf("warehouse list must return metadata only (no openui_source): %s", listRaw)
	}
	var whList struct {
		Templates []home.WarehouseSummary `json:"templates"`
	}
	if err := json.Unmarshal([]byte(listRaw), &whList); err != nil {
		t.Fatalf("unmarshal warehouse list: %v (%s)", err, listRaw)
	}
	foundTrain := false
	for _, tpl := range whList.Templates {
		if tpl.ID == "live-train-monitor" {
			foundTrain = true
			break
		}
	}
	if !foundTrain {
		t.Fatalf("warehouse list missing live-train-monitor: %+v", whList.Templates)
	}

	getRaw := runCmd("warehouse", "get", "live-train-monitor")
	var whGet struct {
		home.WarehouseTemplate
		StatementNames []string `json:"statement_names"`
	}
	if err := json.Unmarshal([]byte(getRaw), &whGet); err != nil {
		t.Fatalf("unmarshal warehouse get: %v (%s)", err, getRaw)
	}
	if whGet.ID != "live-train-monitor" || strings.TrimSpace(whGet.OpenUISource) == "" || len(whGet.StatementNames) == 0 {
		t.Fatalf("unexpected warehouse get result: %+v", whGet)
	}

	createRaw := runCmd(
		"canvas", "create",
		"--id", "train-run-1",
		"--title", "Train Run 1",
		"--from-warehouse", "live-train-monitor",
		"--patch", `$run_tag = "alpha"`,
	)
	var createdCanvas struct {
		home.CanvasRecord
		StatementNames []string `json:"statement_names"`
	}
	if err := json.Unmarshal([]byte(createRaw), &createdCanvas); err != nil {
		t.Fatalf("unmarshal canvas create: %v (%s)", err, createRaw)
	}
	if createdCanvas.ID != "train-run-1" || createdCanvas.Revision != 1 ||
		createdCanvas.TemplateID != "live-train-monitor" ||
		createdCanvas.SessionID != "sess-surface-1" ||
		!strings.Contains(createdCanvas.OpenUISource, `$run_tag = "alpha"`) {
		t.Fatalf("unexpected created canvas: %+v", createdCanvas)
	}

	canvasSyncCh := make(chan map[string]any, 16)
	boardSyncCh := make(chan map[string]any, 16)
	desktopCli := attachTestDesktopClient(t, ctx, daemonRef, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		switch method {
		case rpcv1.MethodDesktopCanvasSync:
			canvasSyncCh <- body
			return map[string]any{"ok": true}, nil
		case rpcv1.MethodDesktopBoardSync:
			boardSyncCh <- body
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}, nil)
	if err := desktopCli.Call(ctx, rpcv1.MethodDesktopRegister, map[string]any{
		"host_id": "desktop-surface-test",
	}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}

	waitSync := func(ch <-chan map[string]any, label string) map[string]any {
		t.Helper()
		select {
		case msg := <-ch:
			return msg
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for %s desktop bridge notification", label)
			return nil
		}
	}

	patchFile := filepath.Join(t.TempDir(), "patch.openui")
	if err := os.WriteFile(patchFile, []byte("$run_tag = \"beta\"\n"), 0o600); err != nil {
		t.Fatalf("write patch file: %v", err)
	}
	patchRaw := runCmd("canvas", "patch", "train-run-1", "--patch-file", patchFile, "--title", "Train Run 1b", "--expected-rev", "1")
	var patchedCanvas home.CanvasRecord
	if err := json.Unmarshal([]byte(patchRaw), &patchedCanvas); err != nil {
		t.Fatalf("unmarshal canvas patch: %v (%s)", err, patchRaw)
	}
	if patchedCanvas.Revision != 2 || patchedCanvas.Title != "Train Run 1b" ||
		!strings.Contains(patchedCanvas.OpenUISource, `$run_tag = "beta"`) {
		t.Fatalf("unexpected patched canvas: %+v", patchedCanvas)
	}
	syncPatch := waitSync(canvasSyncCh, "canvas.patch")
	if syncPatch["open"] != true || syncPatch["bot_id"] != bot.ID {
		t.Fatalf("unexpected canvas.patch desktop sync payload: %+v", syncPatch)
	}

	err = cli.Call(ctx, rpcv1.MethodCanvasPatch, map[string]any{
		"id":           "train-run-1",
		"bot_id":       bot.ID,
		"patch":        `$run_tag = "stale"`,
		"expected_rev": 1,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeStaleRevision)

	for _, badPatch := range []string{"not valid ???", "root = null"} {
		err = cli.Call(ctx, rpcv1.MethodCanvasPatch, map[string]any{
			"id":     "train-run-1",
			"bot_id": bot.ID,
			"patch":  badPatch,
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeInvalidParams)
	}
	var afterBad home.CanvasRecord
	if err := cli.Call(ctx, rpcv1.MethodCanvasGet, map[string]any{"id": "train-run-1", "bot_id": bot.ID}, &afterBad); err != nil {
		t.Fatalf("canvas.get after bad patch: %v", err)
	}
	if afterBad.Revision != 2 || !strings.Contains(afterBad.OpenUISource, `$run_tag = "beta"`) {
		t.Fatalf("invalid patch mutated canvas: %+v", afterBad)
	}

	undoRaw := runCmd("canvas", "undo", "train-run-1")
	var undoneCanvas home.CanvasRecord
	if err := json.Unmarshal([]byte(undoRaw), &undoneCanvas); err != nil {
		t.Fatalf("unmarshal canvas undo: %v (%s)", err, undoRaw)
	}
	if undoneCanvas.Revision != 3 || !strings.Contains(undoneCanvas.OpenUISource, `$run_tag = "alpha"`) {
		t.Fatalf("unexpected undone canvas: %+v", undoneCanvas)
	}
	_ = waitSync(canvasSyncCh, "canvas.undo")

	err = cli.Call(ctx, rpcv1.MethodCanvasUndo, map[string]any{"id": "train-run-1", "bot_id": bot.ID}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeInvalidParams)

	saveRaw := runCmd(
		"warehouse", "save",
		"--id", "custom-train-tpl",
		"--name", "Custom Train",
		"--description", "Saved from canvas",
		"--tags", "ml,custom",
		"--from-canvas", "train-run-1",
	)
	var savedTpl home.WarehouseTemplate
	if err := json.Unmarshal([]byte(saveRaw), &savedTpl); err != nil || savedTpl.ID != "custom-train-tpl" {
		t.Fatalf("unexpected warehouse save output: %s err=%v", saveRaw, err)
	}
	filteredListRaw := runCmd("warehouse", "list", "--tag", "custom")
	if strings.Contains(filteredListRaw, `"openui_source"`) || !strings.Contains(filteredListRaw, "custom-train-tpl") {
		t.Fatalf("unexpected filtered warehouse list: %s", filteredListRaw)
	}
	_ = runCmd("warehouse", "delete", "custom-train-tpl")

	pinRaw := runCmd("board", "pin", "--canvas", "train-run-1", "--title", "Pinned Train")
	var pinnedBoard home.BoardRecord
	if err := json.Unmarshal([]byte(pinRaw), &pinnedBoard); err != nil {
		t.Fatalf("unmarshal board pin: %v (%s)", err, pinRaw)
	}
	if pinnedBoard.ID == "" || pinnedBoard.SourceCanvasID != "train-run-1" || pinnedBoard.Revision != 1 {
		t.Fatalf("unexpected pinned board: %+v", pinnedBoard)
	}
	syncPin := waitSync(boardSyncCh, "board.pin")
	if boardsArr, ok := syncPin["boards"].([]any); !ok || len(boardsArr) != 1 {
		t.Fatalf("expected 1 board in board.pin sync, got %+v", syncPin)
	}
	var linkedCanvas home.CanvasRecord
	if err := json.Unmarshal([]byte(runCmd("canvas", "get", "train-run-1")), &linkedCanvas); err != nil {
		t.Fatalf("unmarshal canvas get after board.pin: %v", err)
	}
	if linkedCanvas.BoardID != pinnedBoard.ID || linkedCanvas.Revision != undoneCanvas.Revision ||
		linkedCanvas.OpenUISource != undoneCanvas.OpenUISource {
		t.Fatalf("canvas board_id not persisted cleanly after board.pin: %+v (want board_id=%q rev=%d)",
			linkedCanvas, pinnedBoard.ID, undoneCanvas.Revision)
	}
	if err := home.SetCanvasBoardID(bot.Folder, "missing-canvas", pinnedBoard.ID); !errors.Is(err, home.ErrCanvasNotFound) {
		t.Fatalf("SetCanvasBoardID(missing) = %v, want ErrCanvasNotFound", err)
	}

	bPatchRaw := runCmd("board", "patch", pinnedBoard.ID, "--patch", `$run_tag = "gamma"`, "--expected-rev", "1")
	var patchedBoard home.BoardRecord
	if err := json.Unmarshal([]byte(bPatchRaw), &patchedBoard); err != nil {
		t.Fatalf("unmarshal board patch: %v (%s)", err, bPatchRaw)
	}
	if patchedBoard.Revision != 2 || !strings.Contains(patchedBoard.OpenUISource, `$run_tag = "gamma"`) {
		t.Fatalf("unexpected patched board: %+v", patchedBoard)
	}
	_ = waitSync(boardSyncCh, "board.patch")

	var editedBoard home.BoardRecord
	if err := cli.Call(ctx, rpcv1.MethodBoardEdit, map[string]any{
		"id":           pinnedBoard.ID,
		"field_key":    "run_tag",
		"value":        "delta",
		"expected_rev": 2,
	}, &editedBoard); err != nil {
		t.Fatalf("board.edit: %v", err)
	}
	if editedBoard.Revision != 3 || editedBoard.State["run_tag"] != "delta" {
		t.Fatalf("unexpected edited board: %+v", editedBoard)
	}
	_ = waitSync(boardSyncCh, "board.edit")

	err = cli.Call(ctx, rpcv1.MethodBoardEdit, map[string]any{
		"id":           pinnedBoard.ID,
		"field_key":    "run_tag",
		"value":        "stale",
		"expected_rev": 2,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeStaleRevision)

	var metaBoard home.BoardRecord
	if err := cli.Call(ctx, rpcv1.MethodBoardUpdateMeta, map[string]any{
		"id":        pinnedBoard.ID,
		"collapsed": true,
	}, &metaBoard); err != nil {
		t.Fatalf("board.update_meta: %v", err)
	}
	if !metaBoard.Collapsed {
		t.Fatalf("expected collapsed=true after board.update_meta: %+v", metaBoard)
	}
	_ = waitSync(boardSyncCh, "board.update_meta")

	unpinRaw := runCmd("board", "unpin", pinnedBoard.ID)
	var unpinRes map[string]any
	if err := json.Unmarshal([]byte(unpinRaw), &unpinRes); err != nil || unpinRes["ok"] != true {
		t.Fatalf("unexpected board unpin output: %s err=%v", unpinRaw, err)
	}
	syncUnpin := waitSync(boardSyncCh, "board.unpin")
	if boardsArr, ok := syncUnpin["boards"].([]any); !ok || len(boardsArr) != 0 {
		t.Fatalf("expected 0 boards in board.unpin sync, got %+v", syncUnpin)
	}
	var unpinnedCanvas home.CanvasRecord
	if err := json.Unmarshal([]byte(runCmd("canvas", "get", "train-run-1")), &unpinnedCanvas); err != nil {
		t.Fatalf("unmarshal canvas get after board.unpin: %v", err)
	}
	if unpinnedCanvas.BoardID != "" || unpinnedCanvas.Revision != undoneCanvas.Revision ||
		unpinnedCanvas.OpenUISource != undoneCanvas.OpenUISource {
		t.Fatalf("canvas board_id not cleared cleanly after board.unpin: %+v", unpinnedCanvas)
	}

	delRaw := runCmd("canvas", "delete", "train-run-1")
	var delRes map[string]any
	if err := json.Unmarshal([]byte(delRaw), &delRes); err != nil || delRes["ok"] != true {
		t.Fatalf("unexpected canvas delete output: %s err=%v", delRaw, err)
	}
	syncDel := waitSync(canvasSyncCh, "canvas.delete")
	if syncDel["deleted_id"] != "train-run-1" || syncDel["open"] != false {
		t.Fatalf("unexpected canvas.delete desktop sync: %+v", syncDel)
	}

	botTok, _, err := daemonRef.mcpSrv.MintToken(mcpserver.CallerIdentity{
		Preset:    controlspec.PresetBot,
		BotID:     bot.ID,
		SessionID: "sess-mcp-1",
	})
	if err != nil {
		t.Fatalf("MintToken(bot): %v", err)
	}
	daemonRef.mcpSrv.SetPolicy(true, false)
	chatTok, _, err := daemonRef.mcpSrv.MintToken(mcpserver.CallerIdentity{
		Preset:    controlspec.PresetChatAgent,
		SessionID: "sess-chat-1",
	})
	if err != nil {
		t.Fatalf("MintToken(chat): %v", err)
	}

	callMCP := func(tok, toolName string, args map[string]any) (int, map[string]any) {
		t.Helper()
		reqBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": toolName, "arguments": args},
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/ade/mcp", bytes.NewReader(reqBody))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		daemonRef.mcpSrv.ServeHTTP(rec, req)
		var env map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		return rec.Code, env
	}

	if code, env := callMCP(chatTok, "neowarp_warehouse_list", map[string]any{}); code != http.StatusOK || env["error"] == nil {
		t.Fatalf("chat-agent must be denied neowarp_warehouse_list: code=%d env=%+v", code, env)
	}
	if code, env := callMCP(botTok, "neowarp_canvas_create", map[string]any{
		"id":             "mcp-canvas",
		"title":          "MCP Canvas",
		"from_warehouse": "live-train-monitor",
		"patch":          `$via = "mcp"`,
	}); code != http.StatusOK || env["error"] != nil {
		t.Fatalf("bot neowarp_canvas_create failed: code=%d env=%+v", code, env)
	}
	_ = waitSync(canvasSyncCh, "mcp canvas.create")
	var mcpCanvas home.CanvasRecord
	if err := cli.Call(ctx, rpcv1.MethodCanvasGet, map[string]any{"id": "mcp-canvas", "bot_id": bot.ID}, &mcpCanvas); err != nil {
		t.Fatalf("canvas.get mcp-canvas: %v", err)
	}
	if mcpCanvas.BotID != bot.ID || mcpCanvas.SessionID != "sess-mcp-1" ||
		!strings.Contains(mcpCanvas.OpenUISource, `$via = "mcp"`) {
		t.Fatalf("MCP dispatch did not auto-inject caller BotID/SessionID: %+v", mcpCanvas)
	}
	if code, env := callMCP(botTok, "neowarp_board_pin", map[string]any{
		"id":        "mcp-board",
		"canvas_id": "mcp-canvas",
	}); code != http.StatusOK || env["error"] != nil {
		t.Fatalf("bot neowarp_board_pin failed: code=%d env=%+v", code, env)
	}
	_ = waitSync(boardSyncCh, "mcp board.pin")
	var mcpPinnedCanvas home.CanvasRecord
	if err := cli.Call(ctx, rpcv1.MethodCanvasGet, map[string]any{"id": "mcp-canvas", "bot_id": bot.ID}, &mcpPinnedCanvas); err != nil {
		t.Fatalf("canvas.get mcp-canvas after board.pin: %v", err)
	}
	if mcpPinnedCanvas.BoardID != "mcp-board" {
		t.Fatalf("mcp-canvas board_id after neowarp_board_pin = %q, want mcp-board", mcpPinnedCanvas.BoardID)
	}
	if code, env := callMCP(botTok, "neowarp_board_unpin", map[string]any{
		"id": "mcp-board",
	}); code != http.StatusOK || env["error"] != nil {
		t.Fatalf("bot neowarp_board_unpin failed: code=%d env=%+v", code, env)
	}
	_ = waitSync(boardSyncCh, "mcp board.unpin")
	var mcpUnpinnedCanvas home.CanvasRecord
	if err := cli.Call(ctx, rpcv1.MethodCanvasGet, map[string]any{"id": "mcp-canvas", "bot_id": bot.ID}, &mcpUnpinnedCanvas); err != nil {
		t.Fatalf("canvas.get mcp-canvas after board.unpin: %v", err)
	}
	if mcpUnpinnedCanvas.BoardID != "" {
		t.Fatalf("mcp-canvas board_id after neowarp_board_unpin = %q, want empty", mcpUnpinnedCanvas.BoardID)
	}

	bigFile := filepath.Join(t.TempDir(), "too-big.openui")
	if err := os.WriteFile(bigFile, bytes.Repeat([]byte("a"), maxCLIOpenUIFileBytes+1), 0o600); err != nil {
		t.Fatalf("write oversized file: %v", err)
	}
	if _, err := resolveCLITextOrFile("", bigFile, "source", "source-file"); err == nil {
		t.Fatal("expected resolveCLITextOrFile to reject files exceeding 256 KiB")
	}
	badUTF8File := filepath.Join(t.TempDir(), "bad-utf8.openui")
	if err := os.WriteFile(badUTF8File, []byte{0xff, 0xfe, 0xfd}, 0o600); err != nil {
		t.Fatalf("write invalid utf-8 file: %v", err)
	}
	if _, err := resolveCLITextOrFile("", badUTF8File, "patch", "patch-file"); err == nil {
		t.Fatal("expected resolveCLITextOrFile to reject non-UTF-8 file")
	}
	if _, err := resolveCLITextOrFile("", t.TempDir(), "patch", "patch-file"); err == nil {
		t.Fatal("expected resolveCLITextOrFile to reject directory")
	}
	realPatch := filepath.Join(t.TempDir(), "real.openui")
	_ = os.WriteFile(realPatch, []byte(`root = Text("ok")`), 0o600)
	symPatch := filepath.Join(t.TempDir(), "link.openui")
	if os.Symlink(realPatch, symPatch) == nil {
		if _, err := resolveCLITextOrFile("", symPatch, "patch", "patch-file"); err == nil {
			t.Fatal("expected resolveCLITextOrFile to reject symlink")
		}
	}

	var target cliTargetConfig
	_, pOpenEq, err := buildCanvasCall(
		"create", []string{"--title", "T", "--source", `root = Text("a")`, "--open=false"}, &target, io.Discard,
	)
	if err != nil || pOpenEq.(map[string]any)["open"] != false {
		t.Fatalf("canvas create --open=false = (%+v, %v)", pOpenEq, err)
	}
	_, pOpenSp, err := buildCanvasCall(
		"create", []string{"--title", "T", "--source", `root = Text("a")`, "--open", "false"}, &target, io.Discard,
	)
	if err != nil || pOpenSp.(map[string]any)["open"] != false {
		t.Fatalf("canvas create --open false = (%+v, %v)", pOpenSp, err)
	}
	_, pUndo, err := buildCanvasCall("undo", []string{"--open", "false", "train-run-1"}, &target, io.Discard)
	if err != nil || pUndo.(map[string]any)["open"] != false || pUndo.(map[string]any)["id"] != "train-run-1" {
		t.Fatalf("canvas undo --open false id = (%+v, %v)", pUndo, err)
	}
	_, pDefOpen, err := buildCanvasCall(
		"create", []string{"--title", "T", "--source", `root = Text("a")`}, &target, io.Discard,
	)
	if err != nil || pDefOpen.(map[string]any)["open"] != true {
		t.Fatalf("canvas create default open = (%+v, %v)", pDefOpen, err)
	}
	_, pTags, err := buildWarehouseCall(
		"save", []string{"--name", "N", "--tags", " ml , , live , ", "--source", `root = Text("a")`}, &target, io.Discard,
	)
	if err != nil {
		t.Fatalf("warehouse save tags err = %v", err)
	}
	if tags, _ := pTags.(map[string]any)["tags"].([]string); len(tags) != 2 || tags[0] != "ml" || tags[1] != "live" {
		t.Fatalf("warehouse save trimmed tags = %v, want [ml live]", tags)
	}

	var bot2 bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "surface-bot-2", "name": "Surface Bot 2", "agent": "codex",
	}, &bot2); err != nil {
		t.Fatalf("bot.create bot2: %v", err)
	}
	bot2Tok, _, err := daemonRef.mcpSrv.MintToken(mcpserver.CallerIdentity{
		Preset:    controlspec.PresetBot,
		BotID:     bot2.ID,
		SessionID: "sess-mcp-2",
	})
	if err != nil {
		t.Fatalf("MintToken(bot2): %v", err)
	}
	assertMCPDenied := func(toolName string, args map[string]any) {
		t.Helper()
		code, env := callMCP(bot2Tok, toolName, args)
		res, _ := env["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		if code != http.StatusOK || (env["error"] == nil && !isErr) {
			t.Fatalf("bot2 must be denied %s on bot1 canvas: code=%d env=%+v", toolName, code, env)
		}
	}
	assertMCPDenied("neowarp_canvas_get", map[string]any{"id": "mcp-canvas", "bot_id": bot.ID})
	assertMCPDenied("neowarp_canvas_delete", map[string]any{"id": "mcp-canvas", "bot_id": bot.ID})

	var keepBoard home.BoardRecord
	if err := cli.Call(ctx, rpcv1.MethodBoardPin, map[string]any{
		"id":            "keep-meta-board",
		"title":         "Keep Meta",
		"openui_source": `root = Text("v1")`,
	}, &keepBoard); err != nil {
		t.Fatalf("board.pin keep-meta: %v", err)
	}
	_ = waitSync(boardSyncCh, "board.pin keep-meta")
	if err := cli.Call(ctx, rpcv1.MethodBoardUpdateMeta, map[string]any{
		"id":        "keep-meta-board",
		"collapsed": true,
		"order":     5,
	}, nil); err != nil {
		t.Fatalf("board.update_meta keep-meta: %v", err)
	}
	_ = waitSync(boardSyncCh, "board.update_meta keep-meta")
	var repinned home.BoardRecord
	if err := cli.Call(ctx, rpcv1.MethodBoardPin, map[string]any{
		"id":            "keep-meta-board",
		"openui_source": `root = Text("v2")`,
	}, &repinned); err != nil {
		t.Fatalf("board.pin repin: %v", err)
	}
	if !repinned.Collapsed || repinned.Order != 5 {
		t.Fatalf("re-pin wiped user board layout: collapsed=%v order=%d", repinned.Collapsed, repinned.Order)
	}
	_ = waitSync(boardSyncCh, "board.pin repin")
}

func TestBotSessionPermissionAndIdleUpdateSync(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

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
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:  "perm-sync-bot",
		Name:  "Perm Sync",
		Agent: "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	var idleRec rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "idle-chat",
	}, &idleRec); err != nil {
		t.Fatalf("bot.session.create(idle): %v", err)
	}
	var usedRec rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "used-chat",
	}, &usedRec); err != nil {
		t.Fatalf("bot.session.create(used): %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": usedRec.SessionID,
		"text":       "hello bot",
	}, nil); err != nil {
		t.Fatalf("chat.session.send(used): %v", err)
	}

	piAgent := "pi"
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
		BotID: bot.ID,
		Agent: &piAgent,
	}, nil); err != nil {
		t.Fatalf("bot.update(pi): %v", err)
	}

	var idleProv, idlePerm, usedProv, usedPerm string
	if err := d.lazyDB.QueryRowContext(ctx, `
		SELECT cs.provider_kind, st.permission_mode
		FROM chat_sessions cs JOIN chat_state st ON st.session_id = cs.id
		WHERE cs.id = ?`, idleRec.SessionID,
	).Scan(&idleProv, &idlePerm); err != nil {
		t.Fatalf("query idle bot session: %v", err)
	}
	if idleProv != "pi" || idlePerm != "full-access" {
		t.Fatalf("idle bot session not synced on UpdateBot: provider=%q perm=%q", idleProv, idlePerm)
	}
	if err := d.lazyDB.QueryRowContext(ctx, `
		SELECT cs.provider_kind, st.permission_mode
		FROM chat_sessions cs JOIN chat_state st ON st.session_id = cs.id
		WHERE cs.id = ?`, usedRec.SessionID,
	).Scan(&usedProv, &usedPerm); err != nil {
		t.Fatalf("query used bot session: %v", err)
	}
	if usedProv != "codex" || usedPerm != "ask" {
		t.Fatalf("non-empty bot session must not be widened on UpdateBot: provider=%q perm=%q", usedProv, usedPerm)
	}
}

func TestDaemonBotWorkEnvLaunchWSLAndUpdateRestartsSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	adp := &fakeChatAdapter{}
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			EnableLiveAdapters: true,
			AdapterFactory:     func(string) (adapters.Adapter, error) { return adp, nil },
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:       "wsl-runner",
		Name:       "WSL Runner",
		Agent:      "pi",
		EnvID:      "wsl:Ubuntu-24.04",
		WorkingDir: "/home/xu/project/demo",
		RuntimeEnv: "uv:.venv",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	if bot.EnvID != "wsl:Ubuntu-24.04" || bot.WorkingDir != "/home/xu/project/demo" || bot.RuntimeEnv != "uv:.venv" {
		t.Fatalf("created bot work env = %+v", bot)
	}

	var sess rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID:  bot.ID,
		ChatID: "default",
		IsHome: true,
	}, &sess); err != nil {
		t.Fatalf("bot.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": sess.SessionID,
		"message_id": "m-wsl-1",
		"text":       "check env",
	}, nil); err != nil {
		t.Fatalf("chat.session.send(1): %v", err)
	}

	waitUntil(t, 3*time.Second, "first WSL bot session opened", func() bool {
		adp.mu.Lock()
		defer adp.mu.Unlock()
		return len(adp.configs) >= 1
	})

	adp.mu.Lock()
	firstCfg := adp.configs[0]
	adp.mu.Unlock()
	if firstCfg.WSLDistro != "Ubuntu-24.04" || firstCfg.CWD != "/home/xu/project/demo" {
		t.Fatalf("first launch WSL/CWD = (%q, %q), want (Ubuntu-24.04, /home/xu/project/demo)",
			firstCfg.WSLDistro, firstCfg.CWD)
	}
	if firstCfg.Env["VIRTUAL_ENV"] != "/home/xu/project/demo/.venv" ||
		firstCfg.Env["UV_PROJECT_ENVIRONMENT"] != "/home/xu/project/demo/.venv" ||
		firstCfg.Env["NEOWARP_PATH_PREPEND"] != "/home/xu/project/demo/.venv/bin" {
		t.Fatalf("unexpected uv runtime env overlay: %+v", firstCfg.Env)
	}

	localWD := t.TempDir()
	venvDir := filepath.Join(localWD, ".venv")
	if err := os.MkdirAll(venvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	_ = os.WriteFile(filepath.Join(localWD, "uv.lock"), []byte("version = 1\n"), 0o644)

	var disc rpcv1.BotEnvDiscoverResult
	if err := cli.Call(ctx, rpcv1.MethodBotEnvDiscover, rpcv1.BotEnvDiscoverParams{
		EnvID:      "",
		WorkingDir: localWD,
	}, &disc); err != nil {
		t.Fatalf("bot.env.discover: %v", err)
	}
	foundUV := false
	for _, rt := range disc.RuntimeEnvs {
		if rt.Spec == "uv:"+venvDir {
			foundUV = true
		}
	}
	if !foundUV {
		t.Fatalf("bot.env.discover missed local uv .venv: %+v", disc.RuntimeEnvs)
	}

	emptyEnv := ""
	nextRT := "uv:.venv"
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
		BotID:      bot.ID,
		EnvID:      &emptyEnv,
		WorkingDir: &localWD,
		RuntimeEnv: &nextRT,
	}, &bot); err != nil {
		t.Fatalf("bot.update(local): %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": sess.SessionID,
		"message_id": "m-local-2",
		"text":       "check updated env",
	}, nil); err != nil {
		t.Fatalf("chat.session.send(2): %v", err)
	}

	waitUntil(t, 3*time.Second, "restarted local bot session opened", func() bool {
		adp.mu.Lock()
		defer adp.mu.Unlock()
		return len(adp.configs) >= 2
	})

	adp.mu.Lock()
	secondCfg := adp.configs[1]
	adp.mu.Unlock()
	if secondCfg.WSLDistro != "" || secondCfg.CWD != filepath.Clean(localWD) {
		t.Fatalf("restarted launch WSL/CWD = (%q, %q), want ('', %q)",
			secondCfg.WSLDistro, secondCfg.CWD, filepath.Clean(localWD))
	}
	if secondCfg.Env["VIRTUAL_ENV"] != venvDir {
		t.Fatalf("restarted VIRTUAL_ENV = %q, want %q", secondCfg.Env["VIRTUAL_ENV"], venvDir)
	}

	wslEnv := "wsl:NonexistentDistro999"
	emptyWD := ""
	emptyRT := ""
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
		BotID:      bot.ID,
		EnvID:      &wslEnv,
		WorkingDir: &emptyWD,
		RuntimeEnv: &emptyRT,
	}, &bot); err != nil {
		t.Fatalf("bot.update(wsl-default): %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": sess.SessionID,
		"message_id": "m-wsl-default-3",
		"text":       "check default wsl bot dir",
	}, nil); err != nil {
		t.Fatalf("chat.session.send(3): %v", err)
	}
	waitUntil(t, 3*time.Second, "default WSL bot dir session opened", func() bool {
		adp.mu.Lock()
		defer adp.mu.Unlock()
		return len(adp.configs) >= 3
	})
	adp.mu.Lock()
	thirdCfg := adp.configs[2]
	adp.mu.Unlock()
	wantSuffix := "/neowarp/bot/" + bot.ID
	if thirdCfg.WSLDistro != "NonexistentDistro999" || !strings.HasSuffix(thirdCfg.CWD, wantSuffix) || !thirdCfg.EnsureCWD {
		t.Fatalf("default WSL launch = (distro=%q cwd=%q ensure=%v), want suffix %q + ensure=true",
			thirdCfg.WSLDistro, thirdCfg.CWD, thirdCfg.EnsureCWD, wantSuffix)
	}
	if !strings.Contains(thirdCfg.Instructions, bot.ID) || !strings.Contains(thirdCfg.Instructions, thirdCfg.CWD) {
		t.Fatalf("default WSL preamble must state bot ID and working dir, got: %s", thirdCfg.Instructions)
	}
}

func TestBotSessionLaunchEnvAndBoardOwnerLockRPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	adp := &fakeChatAdapter{}
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			EnableLiveAdapters: true,
			AdapterFactory:     func(string) (adapters.Adapter, error) { return adp, nil },
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug: "iso-bot", Name: "IsoBot", Agent: "pi",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	var sessA, sessB rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "chat-a", Title: "Session A",
	}, &sessA); err != nil {
		t.Fatalf("bot.session.create A: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "chat-b", Title: "Session B",
	}, &sessB); err != nil {
		t.Fatalf("bot.session.create B: %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": sessA.SessionID,
		"message_id": "m-iso-1",
		"text":       "hello",
	}, nil); err != nil {
		t.Fatalf("chat.session.send: %v", err)
	}
	waitUntil(t, 3*time.Second, "iso bot session opened", func() bool {
		adp.mu.Lock()
		defer adp.mu.Unlock()
		return len(adp.configs) >= 1
	})
	adp.mu.Lock()
	cfg := adp.configs[0]
	adp.mu.Unlock()
	if cfg.Env["NEOWARP_SESSION_ID"] != sessA.SessionID || cfg.Env["NEOWARP_SESSION_DIR"] == "" || cfg.Env["TMPDIR"] == "" {
		t.Fatalf("expected session isolation env vars, got %+v", cfg.Env)
	}
	if cfg.Env["NEOWARP_OPENUI_SKILL_DIR"] == "" || len(cfg.SkillDirs) == 0 {
		t.Fatalf("expected built-in OpenUI skill dir passed to bot session, env=%+v skillDirs=%v", cfg.Env, cfg.SkillDirs)
	}
	if !strings.Contains(cfg.Instructions, cfg.Env["NEOWARP_OPENUI_SKILL_DIR"]) {
		t.Fatalf("expected resolved OpenUI skill dir %q in bot instructions", cfg.Env["NEOWARP_OPENUI_SKILL_DIR"])
	}

	var pinned boardGetResult
	if err := cli.Call(ctx, rpcv1.MethodBoardPin, map[string]any{
		"bot_id":        bot.ID,
		"session_id":    sessA.SessionID,
		"title":         "Owner Board",
		"openui_source": `root = Text("v1")`,
	}, &pinned); err != nil {
		t.Fatalf("board.pin: %v", err)
	}
	if pinned.OwnerSessionID != sessA.SessionID {
		t.Fatalf("OwnerSessionID = %q, want %q", pinned.OwnerSessionID, sessA.SessionID)
	}
	err = cli.Call(ctx, rpcv1.MethodBoardPatch, map[string]any{
		"id":           pinned.ID,
		"session_id":   sessB.SessionID,
		"patch":        `root = Text("hijack")`,
		"expected_rev": pinned.Revision,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	err = cli.Call(ctx, rpcv1.MethodBoardPatch, map[string]any{
		"id":         pinned.ID,
		"session_id": sessA.SessionID,
		"patch":      `root = Text("no-rev")`,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeInvalidParams)

	var patched boardGetResult
	if err := cli.Call(ctx, rpcv1.MethodBoardPatch, map[string]any{
		"id":           pinned.ID,
		"session_id":   sessA.SessionID,
		"patch":        `root = Text("v2")`,
		"expected_rev": pinned.Revision,
	}, &patched); err != nil {
		t.Fatalf("owner board.patch: %v", err)
	}
	if patched.Revision != 2 {
		t.Fatalf("patched rev = %d, want 2", patched.Revision)
	}

	err = cli.Call(ctx, rpcv1.MethodBoardClaim, map[string]any{
		"id":         pinned.ID,
		"session_id": sessB.SessionID,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
}

func TestFeedAttachConsumePinCloneAndUnpinGCRPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug: "feed-bot", Name: "FeedBot", Agent: "pi",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	var sessA, sessB rpcv1.BotSessionRecord
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "fa", Title: "A",
	}, &sessA); err != nil {
		t.Fatalf("session A: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
		BotID: bot.ID, ChatID: "fb", Title: "B",
	}, &sessB); err != nil {
		t.Fatalf("session B: %v", err)
	}

	scriptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(scriptDir, "helper.py"), []byte("VAL=42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(scriptDir, "mon.py")
	if err := os.WriteFile(scriptPath, []byte("import helper\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var canvasA canvasGetResult
	if err := cli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
		"id":            "mon",
		"bot_id":        bot.ID,
		"session_id":    sessA.SessionID,
		"title":         "Monitor A",
		"openui_source": `m = Query("feed.read", {id: "mon"}, {}, 2)` + "\n" + `root = Text("A")`,
	}, &canvasA); err != nil {
		t.Fatalf("canvas A create: %v", err)
	}

	var attached struct {
		Feed home.FeedSpec `json:"feed"`
	}
	startFalse := false
	if err := cli.Call(ctx, rpcv1.MethodFeedAttach, map[string]any{
		"id":         "mon",
		"canvas_id":  canvasA.ID,
		"bot_id":     bot.ID,
		"session_id": sessA.SessionID,
		"mode":       "pull",
		"script_dir": scriptDir,
		"command":    []string{"python3", scriptPath},
		"start":      &startFalse,
	}, &attached); err != nil {
		t.Fatalf("feed.attach: %v", err)
	}

	var canvasB canvasGetResult
	if err := cli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
		"id":            "mon",
		"bot_id":        bot.ID,
		"session_id":    sessB.SessionID,
		"title":         "Monitor B",
		"openui_source": `m = Query("feed.read", {id: "` + attached.Feed.ID + `"}, {}, 2)` + "\n" + `root = Text("B")`,
	}, &canvasB); err != nil {
		t.Fatalf("canvas B create: %v", err)
	}
	if canvasB.ID == canvasA.ID {
		t.Fatalf("expected isolated canvas ID for session B, both got %q", canvasA.ID)
	}

	if err := cli.Call(ctx, rpcv1.MethodFeedConsume, map[string]any{
		"canvas_id":  canvasB.ID,
		"from_feed":  attached.Feed.ID,
		"bot_id":     bot.ID,
		"session_id": sessB.SessionID,
	}, nil); err != nil {
		t.Fatalf("feed.consume: %v", err)
	}

	var pinned boardGetResult
	if err := cli.Call(ctx, rpcv1.MethodBoardPin, map[string]any{
		"bot_id":     bot.ID,
		"session_id": sessB.SessionID,
		"canvas_id":  canvasB.ID,
		"title":      "Cloned Board",
	}, &pinned); err != nil {
		t.Fatalf("board.pin(cross-session clone): %v", err)
	}
	if len(pinned.Feeds) != 1 || pinned.Feeds[0].BundleHash == "" || pinned.Feeds[0].ClonedFrom != attached.Feed.ID {
		t.Fatalf("expected cloned frozen feed on board, got %+v", pinned.Feeds)
	}
	if !strings.Contains(pinned.OpenUISource, `id: "`+pinned.Feeds[0].ID+`"`) {
		t.Fatalf("expected board OpenUISource rewritten to %q, got %s", pinned.Feeds[0].ID, pinned.OpenUISource)
	}

	_ = os.RemoveAll(scriptDir)
	bundleDir := filepath.Join(dataDir, "feed-bundles", pinned.Feeds[0].BundleHash)
	if _, err := os.Stat(filepath.Join(bundleDir, "helper.py")); err != nil {
		t.Fatalf("frozen bundle missing helper.py after source delete: %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodBoardUnpin, map[string]any{
		"id":         pinned.ID,
		"session_id": sessB.SessionID,
	}, nil); err != nil {
		t.Fatalf("board.unpin: %v", err)
	}
	if _, err := os.Stat(bundleDir); !os.IsNotExist(err) {
		t.Fatalf("expected unreferenced bundle dir %s to be GC'd", bundleDir)
	}
}

func TestFeedCLIFlagsManualStartAndZeroFeedRepin(t *testing.T) {
	var stderr strings.Builder
	target := cliTargetConfig{}
	m, rawParams, err := buildFeedCall("read", []string{"--id", "mon", "--refresh", "true", "--metrics", "cpu,mem"}, &target, &stderr)
	if err != nil {
		t.Fatalf("buildFeedCall(read): %v", err)
	}
	if m != rpcv1.MethodFeedRead {
		t.Fatalf("method = %q, want %q", m, rpcv1.MethodFeedRead)
	}
	pm := rawParams.(map[string]any)
	if pm["refresh"] != true {
		t.Fatalf("expected refresh=true, got %+v", pm)
	}
	if metrics, ok := pm["metrics"].([]string); !ok || len(metrics) != 2 || metrics[0] != "cpu" || metrics[1] != "mem" {
		t.Fatalf("unexpected metrics filter: %#v", pm["metrics"])
	}

	_, attachParams, err := buildFeedCall("attach", []string{"--canvas", "c1", "--id", "f1", "--start", "false", "--", "echo", "hi"}, &target, &stderr)
	if err != nil {
		t.Fatalf("buildFeedCall(attach --start false): %v", err)
	}
	am := attachParams.(map[string]any)
	if am["start"] != false {
		t.Fatalf("expected start=false, got %#v", am["start"])
	}
	if cmd, ok := am["command"].([]string); !ok || len(cmd) != 2 || cmd[0] != "echo" || cmd[1] != "hi" {
		t.Fatalf("expected command=[echo hi], got %#v", am["command"])
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	d, err := newDaemonWithOptions(ctx, Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0}, nil, cancel, daemonOptions{})
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	admin := attachTestIPCClient(t, ctx, d, nil)
	var bot struct {
		ID string `json:"id"`
	}
	if err := admin.Call(ctx, rpcv1.MethodBotCreate, map[string]any{"slug": "fbot", "name": "F", "agent": "codex"}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	var sess struct {
		SessionID string `json:"session_id"`
	}
	if err := admin.Call(ctx, rpcv1.MethodBotSessionCreate, map[string]any{"bot_id": bot.ID, "title": "S"}, &sess); err != nil {
		t.Fatalf("bot.session.create: %v", err)
	}
	if err := admin.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
		"id": "cv1", "bot_id": bot.ID, "session_id": sess.SessionID,
		"openui_source": `m = Query("feed.read", {id: "mon"}, {}, 2)` + "\n" + `root = Text("X")`,
	}, nil); err != nil {
		t.Fatalf("canvas.create: %v", err)
	}
	scriptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(scriptDir, "s.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	startFalse := false
	var attached struct {
		Feed home.FeedSpec `json:"feed"`
	}
	if err := admin.Call(ctx, rpcv1.MethodFeedAttach, map[string]any{
		"id": "mon", "canvas_id": "cv1", "bot_id": bot.ID, "session_id": sess.SessionID,
		"mode": "pull", "script_dir": scriptDir, "command": []string{"echo", "{}"}, "start": &startFalse,
	}, &attached); err != nil {
		t.Fatalf("feed.attach: %v", err)
	}

	shortCLI := attachTestIPCClient(t, ctx, d, nil)
	if err := shortCLI.Call(ctx, rpcv1.MethodFeedStart, map[string]any{"id": attached.Feed.ID, "session_id": sess.SessionID}, nil); err != nil {
		t.Fatalf("feed.start: %v", err)
	}
	_ = shortCLI.Close()
	time.Sleep(50 * time.Millisecond)
	var st feeds.StatusRecord
	if err := admin.Call(ctx, rpcv1.MethodFeedStatus, map[string]any{"id": attached.Feed.ID}, &st); err != nil {
		t.Fatalf("feed.status: %v", err)
	}
	if st.LeaseCount != 1 {
		t.Fatalf("CLI feed.start without client_id should survive disconnect, got LeaseCount=%d", st.LeaseCount)
	}

	var pinned boardGetResult
	if err := admin.Call(ctx, rpcv1.MethodBoardPin, map[string]any{
		"id": "b1", "bot_id": bot.ID, "session_id": sess.SessionID, "canvas_id": "cv1",
	}, &pinned); err != nil {
		t.Fatalf("board.pin: %v", err)
	}
	if len(pinned.Feeds) != 1 {
		t.Fatalf("expected 1 pinned feed, got %+v", pinned.Feeds)
	}
	if err := admin.Call(ctx, rpcv1.MethodFeedDetach, map[string]any{
		"canvas_id": "cv1", "feed_id": attached.Feed.ID, "bot_id": bot.ID, "session_id": sess.SessionID,
	}, nil); err != nil {
		t.Fatalf("feed.detach: %v", err)
	}
	var repinned boardGetResult
	if err := admin.Call(ctx, rpcv1.MethodBoardPin, map[string]any{
		"id": "b1", "bot_id": bot.ID, "session_id": sess.SessionID, "canvas_id": "cv1",
	}, &repinned); err != nil {
		t.Fatalf("board.pin(0-feed repin): %v", err)
	}
	if len(repinned.Feeds) != 0 {
		t.Fatalf("expected 0 feeds after re-pinning 0-feed canvas, got %+v", repinned.Feeds)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "feed-bundles", pinned.Feeds[0].BundleHash)); !os.IsNotExist(err) {
		t.Fatalf("expected old bundle GC'd after 0-feed re-pin")
	}
}

func TestBoardFeedOwnershipClaimAndWarehouseCanvasIsolationRPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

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
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug: "own-bot", Name: "OwnBot", Agent: "pi",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	var sessA, sessB, sessC rpcv1.BotSessionRecord
	for _, item := range []struct {
		chatID string
		title  string
		dst    *rpcv1.BotSessionRecord
	}{
		{"own-a", "A", &sessA},
		{"own-b", "B", &sessB},
		{"own-c", "C", &sessC},
	} {
		if err := cli.Call(ctx, rpcv1.MethodBotSessionCreate, rpcv1.BotSessionCreateParams{
			BotID: bot.ID, ChatID: item.chatID, Title: item.title,
		}, item.dst); err != nil {
			t.Fatalf("bot.session.create %s: %v", item.title, err)
		}
	}

	scriptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(scriptDir, "mon.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var canvasA, canvasB, privateA canvasGetResult
	if err := cli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
		"id":            "shared-slug",
		"bot_id":        bot.ID,
		"session_id":    sessA.SessionID,
		"title":         "Title A",
		"subtitle":      "Sub A",
		"openui_source": `m = Query("feed.read", {id: "mon"}, {}, 2)` + "\n" + `root = Text("Private A")`,
	}, &canvasA); err != nil {
		t.Fatalf("canvas A create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
		"id":            "only-a",
		"bot_id":        bot.ID,
		"session_id":    sessA.SessionID,
		"title":         "Secret A",
		"subtitle":      "Only A",
		"openui_source": `root = Text("Top Secret A")`,
	}, &privateA); err != nil {
		t.Fatalf("privateA create: %v", err)
	}

	var attached struct {
		Feed home.FeedSpec `json:"feed"`
	}
	startFalse := false
	if err := cli.Call(ctx, rpcv1.MethodFeedAttach, map[string]any{
		"id":         "mon",
		"canvas_id":  canvasA.ID,
		"bot_id":     bot.ID,
		"session_id": sessA.SessionID,
		"mode":       "pull",
		"script_dir": scriptDir,
		"command":    []string{"echo", "{}"},
		"start":      &startFalse,
	}, &attached); err != nil {
		t.Fatalf("feed.attach: %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
		"id":            "shared-slug",
		"bot_id":        bot.ID,
		"session_id":    sessB.SessionID,
		"title":         "Title B",
		"subtitle":      "Sub B",
		"openui_source": `m = Query("feed.read", {id: "` + attached.Feed.ID + `"}, {}, 2)` + "\n" + `root = Text("Canvas B")`,
	}, &canvasB); err != nil {
		t.Fatalf("canvas B create: %v", err)
	}
	if !strings.HasPrefix(canvasB.ID, "s:") {
		t.Fatalf("expected scoped canvas ID for sessB, got %q", canvasB.ID)
	}

	err = cli.Call(ctx, rpcv1.MethodWarehouseSave, map[string]any{
		"id":             "leak-attempt",
		"bot_id":         bot.ID,
		"session_id":     sessB.SessionID,
		"from_canvas_id": privateA.ID,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	err = cli.Call(ctx, rpcv1.MethodWarehouseSave, map[string]any{
		"id":             "leak-scoped",
		"bot_id":         bot.ID,
		"session_id":     sessA.SessionID,
		"from_canvas_id": canvasB.ID,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	var savedB home.WarehouseTemplate
	if err := cli.Call(ctx, rpcv1.MethodWarehouseSave, map[string]any{
		"id":             "tpl-b",
		"bot_id":         bot.ID,
		"session_id":     sessB.SessionID,
		"from_canvas_id": "shared-slug",
	}, &savedB); err != nil {
		t.Fatalf("warehouse.save own scoped slug failed: %v", err)
	}
	if savedB.Name != "Title B" || !strings.Contains(savedB.OpenUISource, "Canvas B") {
		t.Fatalf("warehouse.save resolved wrong canvas for sessB: %+v", savedB)
	}

	if err := cli.Call(ctx, rpcv1.MethodFeedConsume, map[string]any{
		"canvas_id":  canvasB.ID,
		"from_feed":  attached.Feed.ID,
		"bot_id":     bot.ID,
		"session_id": sessB.SessionID,
	}, nil); err != nil {
		t.Fatalf("feed.consume: %v", err)
	}

	var pinned boardGetResult
	if err := cli.Call(ctx, rpcv1.MethodBoardPin, map[string]any{
		"bot_id":     bot.ID,
		"session_id": sessB.SessionID,
		"canvas_id":  canvasB.ID,
		"title":      "Board B",
	}, &pinned); err != nil {
		t.Fatalf("board.pin: %v", err)
	}
	if len(pinned.Feeds) != 1 || pinned.Feeds[0].OwnerSessionID != sessB.SessionID {
		t.Fatalf("frozen board feed OwnerSessionID = %+v, want %q", pinned.Feeds, sessB.SessionID)
	}
	boardFeedID := pinned.Feeds[0].ID

	var st feeds.StatusRecord
	if err := cli.Call(ctx, rpcv1.MethodFeedStatus, map[string]any{"id": boardFeedID}, &st); err != nil {
		t.Fatalf("feed.status: %v", err)
	}
	if st.OwnerSessionID != sessB.SessionID {
		t.Fatalf("feed.status OwnerSessionID = %q, want %q", st.OwnerSessionID, sessB.SessionID)
	}

	for _, method := range []string{rpcv1.MethodFeedStart, rpcv1.MethodFeedStop, rpcv1.MethodFeedRestart} {
		err = cli.Call(ctx, method, map[string]any{"id": boardFeedID, "session_id": sessA.SessionID}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	}
	if err := cli.Call(ctx, rpcv1.MethodFeedStart, map[string]any{"id": boardFeedID, "session_id": sessB.SessionID}, nil); err != nil {
		t.Fatalf("board owner sessB feed.start failed: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodFeedRestart, map[string]any{"id": boardFeedID, "session_id": sessB.SessionID}, nil); err != nil {
		t.Fatalf("board owner sessB feed.restart failed: %v", err)
	}

	var claimed boardGetResult
	if err := cli.Call(ctx, rpcv1.MethodBoardClaim, map[string]any{
		"id":         pinned.ID,
		"session_id": sessC.SessionID,
		"force":      true,
	}, &claimed); err != nil {
		t.Fatalf("board.claim(force): %v", err)
	}
	if len(claimed.Feeds) != 1 || claimed.Feeds[0].OwnerSessionID != sessC.SessionID {
		t.Fatalf("claimed board feed OwnerSessionID = %+v, want %q", claimed.Feeds, sessC.SessionID)
	}
	if err := cli.Call(ctx, rpcv1.MethodFeedStatus, map[string]any{"id": boardFeedID}, &st); err != nil {
		t.Fatalf("feed.status after claim: %v", err)
	}
	if st.OwnerSessionID != sessC.SessionID {
		t.Fatalf("feed.status after claim OwnerSessionID = %q, want %q", st.OwnerSessionID, sessC.SessionID)
	}

	for _, method := range []string{rpcv1.MethodFeedStart, rpcv1.MethodFeedStop, rpcv1.MethodFeedRestart} {
		err = cli.Call(ctx, method, map[string]any{"id": boardFeedID, "session_id": sessB.SessionID}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	}
	if err := cli.Call(ctx, rpcv1.MethodFeedRestart, map[string]any{"id": boardFeedID, "session_id": sessC.SessionID}, nil); err != nil {
		t.Fatalf("new owner sessC feed.restart failed: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodFeedStop, map[string]any{"id": boardFeedID, "session_id": sessC.SessionID}, nil); err != nil {
		t.Fatalf("new owner sessC feed.stop failed: %v", err)
	}
}

func TestCanvasDeleteSyncsCanonicalSessionScopedID(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	canvasSyncCh := make(chan map[string]any, 8)
	desktopCli := attachTestDesktopClient(t, ctx, d, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == rpcv1.MethodDesktopCanvasSync {
			var payload map[string]any
			if json.Unmarshal(raw, &payload) == nil {
				canvasSyncCh <- payload
			}
		}
		return map[string]any{"ok": true}, nil
	}, nil)
	if err := desktopCli.Call(ctx, rpcv1.MethodDesktopRegister, map[string]any{"host_id": "desktop-canvas-del"}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}
	cli := attachTestIPCClient(t, ctx, d, nil)

	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "canvas-del-bot", "name": "Canvas Del", "agent": "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	sessionA := "sess-canvas-del-a"
	sessionB := "sess-canvas-del-b"
	var createdA canvasGetResult
	if err := cli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
		"id":            "train-run-1",
		"bot_id":        bot.ID,
		"session_id":    sessionA,
		"title":         "Train Run A",
		"openui_source": `root = TextContent("ok-a")`,
	}, &createdA); err != nil {
		t.Fatalf("canvas.create(sessionA): %v", err)
	}
	select {
	case <-canvasSyncCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for canvas.create(sessionA) desktop sync")
	}

	var createdB canvasGetResult
	if err := cli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
		"id":            "train-run-1",
		"bot_id":        bot.ID,
		"session_id":    sessionB,
		"title":         "Train Run B",
		"openui_source": `root = TextContent("ok-b")`,
	}, &createdB); err != nil {
		t.Fatalf("canvas.create(sessionB): %v", err)
	}
	if !strings.HasPrefix(createdB.ID, "s:") || createdB.ID == "train-run-1" {
		t.Fatalf("expected session-scoped canonical canvas ID for sessionB, got %q", createdB.ID)
	}
	select {
	case <-canvasSyncCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for canvas.create(sessionB) desktop sync")
	}

	var delRes map[string]any
	if err := cli.Call(ctx, rpcv1.MethodCanvasDelete, map[string]any{
		"id":         "train-run-1",
		"bot_id":     bot.ID,
		"session_id": sessionB,
	}, &delRes); err != nil || delRes["ok"] != true {
		t.Fatalf("canvas.delete: res=%+v err=%v", delRes, err)
	}
	select {
	case syncDel := <-canvasSyncCh:
		if syncDel["deleted_id"] != createdB.ID || syncDel["session_id"] != sessionB || syncDel["open"] != false {
			t.Fatalf("canvas.delete desktop sync = %+v, want deleted_id=%q session_id=%q open=false",
				syncDel, createdB.ID, sessionB)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for canvas.delete desktop sync")
	}
}

func TestBotUpdatePartialCLIHomeOverridesAndAGUICredentials(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			RelayConfig: &relay.RelayConfig{Store: relay.NewCredentialStore(dataDir, testAGUIMemSealer{})},
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()
	cli := attachTestIPCClient(t, ctx, d, nil)

	customCodex := filepath.Join(t.TempDir(), "codex-home")
	var created rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:             "partial-agui-bot",
		Name:             "Partial AGUI",
		Agent:            "codex",
		CLIHomeOverrides: map[string]string{"codex": customCodex},
	}, &created); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	aguiAgent := "agui"
	var updated rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
		BotID: created.ID,
		Agent: &aguiAgent,
		CLIHomeOverrides: map[string]string{
			"agui":             "https://agui-1.example/run",
			"agui_auth_header": "X-Custom-Key",
		},
		AGUIAuthToken: "secret-tok-1",
	}, &updated); err != nil {
		t.Fatalf("bot.update(partial agui): %v", err)
	}
	if updated.Agent != "agui" || !updated.AGUIHasAuthToken {
		t.Fatalf("unexpected updated bot: %+v", updated)
	}
	if updated.CLIHomeOverrides["codex"] != customCodex ||
		updated.CLIHomeOverrides["agui"] != "https://agui-1.example/run" ||
		updated.CLIHomeOverrides["agui_auth_header"] != "X-Custom-Key" {
		t.Fatalf("partial CLIHomeOverrides not persisted: %+v", updated.CLIHomeOverrides)
	}

	gotBot, err := d.botsSvc.GetBot(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetBot: %v", err)
	}
	ep, hdr, tok := d.botsSvc.ResolveAGUICredentials(gotBot)
	if ep != "https://agui-1.example/run" || hdr != "X-Custom-Key" || tok != "secret-tok-1" {
		t.Fatalf("ResolveAGUICredentials = (%q, %q, %q)", ep, hdr, tok)
	}

	var clearedHdr rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
		BotID:            created.ID,
		CLIHomeOverrides: map[string]string{"agui_auth_header": ""},
	}, &clearedHdr); err != nil {
		t.Fatalf("bot.update(clear auth header): %v", err)
	}
	if _, exists := clearedHdr.CLIHomeOverrides["agui_auth_header"]; exists {
		t.Fatalf("expected agui_auth_header removed, got %+v", clearedHdr.CLIHomeOverrides)
	}
	if clearedHdr.CLIHomeOverrides["codex"] != customCodex || clearedHdr.CLIHomeOverrides["agui"] != "https://agui-1.example/run" {
		t.Fatalf("clearing one override must preserve others: %+v", clearedHdr.CLIHomeOverrides)
	}
	gotBot, err = d.botsSvc.GetBot(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetBot after header clear: %v", err)
	}
	ep, _, tok = d.botsSvc.ResolveAGUICredentials(gotBot)
	if ep != "https://agui-1.example/run" || tok != "secret-tok-1" {
		t.Fatalf("ResolveAGUICredentials after header clear = (%q, %q)", ep, tok)
	}

	var switchedEP rpcv1.BotRecord
	if err := cli.Call(ctx, rpcv1.MethodBotUpdate, rpcv1.BotUpdateParams{
		BotID:            created.ID,
		CLIHomeOverrides: map[string]string{"agui": "https://agui-2.example/run"},
	}, &switchedEP); err != nil {
		t.Fatalf("bot.update(switch endpoint): %v", err)
	}
	if switchedEP.CLIHomeOverrides["codex"] != customCodex || switchedEP.CLIHomeOverrides["agui"] != "https://agui-2.example/run" {
		t.Fatalf("switched endpoint overrides mismatch: %+v", switchedEP.CLIHomeOverrides)
	}
	if switchedEP.AGUIHasAuthToken {
		t.Fatalf("changing AG-UI endpoint without new token must delete previous token: %+v", switchedEP)
	}
}

func TestApproveSkillProposalSyncsManagedSkillDirs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := t.TempDir()
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{EnableLiveAdapters: false},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)
	var bot bots.Bot
	if err := cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug":  "agy-skill-sync",
		"name":  "Agy Skill Sync",
		"agent": "antigravity",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}

	skillName := "sync-verify"
	managedPaths := []string{
		filepath.Join(bot.Folder, "skills", skillName, "SKILL.md"),
		filepath.Join(bot.Folder, ".claude", "skills", skillName, "SKILL.md"),
		filepath.Join(bot.Folder, ".agents", "skills", skillName, "SKILL.md"),
	}

	addProp, err := d.botsSvc.Proposals().DraftProposal(ctx, maintenance.DraftSkillProposalRequest{
		BotID:     bot.ID,
		SkillName: skillName,
		Operation: maintenance.SkillOpAdd,
		Summary:   "Initial sync skill",
		ContentMD: "# Sync Verify\n\nInitial version.\n",
	})
	if err != nil {
		t.Fatalf("DraftProposal(add): %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": addProp.ID}, nil); err != nil {
		t.Fatalf("bot.skill.proposal.approve(add): %v", err)
	}
	for _, p := range managedPaths {
		raw, rerr := os.ReadFile(p)
		if rerr != nil || !bytes.Contains(raw, []byte("Initial version.")) {
			t.Fatalf("after add expected synced skill at %s, err=%v raw=%q", p, rerr, string(raw))
		}
	}

	updProp, err := d.botsSvc.Proposals().DraftProposal(ctx, maintenance.DraftSkillProposalRequest{
		BotID:     bot.ID,
		SkillName: skillName,
		Operation: maintenance.SkillOpUpdate,
		Summary:   "Updated sync skill",
		ContentMD: "# Sync Verify\n\nUpdated version.\n",
	})
	if err != nil {
		t.Fatalf("DraftProposal(update): %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": updProp.ID}, nil); err != nil {
		t.Fatalf("bot.skill.proposal.approve(update): %v", err)
	}
	for _, p := range managedPaths {
		raw, rerr := os.ReadFile(p)
		if rerr != nil || !bytes.Contains(raw, []byte("Updated version.")) {
			t.Fatalf("after update expected synced skill at %s, err=%v raw=%q", p, rerr, string(raw))
		}
	}

	remProp, err := d.botsSvc.Proposals().DraftProposal(ctx, maintenance.DraftSkillProposalRequest{
		BotID:     bot.ID,
		SkillName: skillName,
		Operation: maintenance.SkillOpRemove,
		Summary:   "Remove sync skill",
	})
	if err != nil {
		t.Fatalf("DraftProposal(remove): %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodBotSkillProposalApprove, map[string]any{"proposal_id": remProp.ID}, nil); err != nil {
		t.Fatalf("bot.skill.proposal.approve(remove): %v", err)
	}
	for _, p := range managedPaths {
		if _, serr := os.Stat(p); !errors.Is(serr, os.ErrNotExist) {
			t.Fatalf("after remove expected skill pruned from %s, stat err=%v", p, serr)
		}
	}
}

func TestBotSchedulesAutoStartDispatcherOnDaemonRestart(t *testing.T) {
	dataDir := t.TempDir()
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	d1, err := newDaemonWithOptions(
		ctx1,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel1,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions d1: %v", err)
	}
	cli1 := attachTestIPCClient(t, ctx1, d1, nil)

	var bot rpcv1.BotRecord
	if err := cli1.Call(ctx1, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
		Slug:  "restart-sched-bot",
		Name:  "Restart Schedule Bot",
		Agent: "codex",
	}, &bot); err != nil {
		t.Fatalf("bot.create: %v", err)
	}
	if err := cli1.Call(ctx1, rpcv1.MethodBotScheduleSet, rpcv1.BotScheduleSetParams{
		TriggerID:      "trig-restart-15m",
		BotID:          bot.ID,
		Name:           "Survives Restart",
		Schedule:       "@every 15m",
		Enabled:        true,
		OptInConfirmed: true,
		ConfirmedBy:    "alice",
	}, nil); err != nil {
		t.Fatalf("bot.schedule.set: %v", err)
	}
	if d1.botsSvc.Dispatcher().ActiveWorkers() != 1 {
		t.Fatalf("d1 ActiveWorkers = %d, want 1", d1.botsSvc.Dispatcher().ActiveWorkers())
	}
	d1.Close()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	d2, err := newDaemonWithOptions(
		ctx2,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel2,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions d2: %v", err)
	}
	defer d2.Close()

	if d2.botsSvc == nil {
		t.Fatal("d2 must auto-initialize botsSvc when enabled bot_schedules exist")
	}
	if d2.botsSvc.Dispatcher().ActiveWorkers() != 1 || d2.botsSvc.Dispatcher().DaemonCount() != 0 {
		t.Fatalf(
			"d2 must auto-start schedule dispatcher on restart: active=%d daemons=%d",
			d2.botsSvc.Dispatcher().ActiveWorkers(), d2.botsSvc.Dispatcher().DaemonCount(),
		)
	}

	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	d3, err := newDaemonWithOptions(
		ctx3,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel3,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions d3: %v", err)
	}
	defer d3.Close()
	if d3.botsSvc != nil {
		t.Fatal("daemon with no enabled schedules must keep botsSvc lazily nil")
	}
}
