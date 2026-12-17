package groups

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

func openGroupsTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "groups.db"))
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

type fakeDeliverer struct {
	mu        sync.Mutex
	delivered []PendingHandoff
	canceled  []string
}

func (f *fakeDeliverer) Deliver(_ context.Context, _ Group, _ Message, handoff PendingHandoff) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delivered = append(f.delivered, handoff)
	return nil
}

func (f *fakeDeliverer) Cancel(_ context.Context, _ string, botID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceled = append(f.canceled, botID)
	return nil
}

func TestGroupStoreHiddenFolderAndIdempotentPosting(t *testing.T) {
	ctx := context.Background()
	db := openGroupsTestDB(t)
	now := time.Date(2026, 12, 18, 16, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	botMgr := bots.NewManager(db, filepath.Join(t.TempDir(), "bots"), nowFn)
	b1, err := botMgr.Create(ctx, bots.CreateRequest{Slug: "alpha", Name: "Alpha", Agent: "codex"})
	if err != nil {
		t.Fatalf("create b1: %v", err)
	}
	b2, err := botMgr.Create(ctx, bots.CreateRequest{Slug: "beta", Name: "Beta", Agent: "pi"})
	if err != nil {
		t.Fatalf("create b2: %v", err)
	}

	groupsRoot := filepath.Join(t.TempDir(), "groups")
	store := NewStore(db, groupsRoot, nowFn)

	if _, err := store.CreateGroup(ctx, CreateGroupRequest{Slug: "../bad", Name: "Bad"}); !errors.Is(err, ErrInvalidGroup) {
		t.Fatalf("expected ErrInvalidGroup for invalid slug, got %v", err)
	}

	grp, err := store.CreateGroup(ctx, CreateGroupRequest{
		Slug:         "release-room",
		Name:         "Release Room",
		MemberBotIDs: []string{b1.ID, b2.ID},
		Topic:        "Ship v1.0",
		ReplyMode:    ReplyMode{Kind: ReplyModeBot, BotID: b1.ID},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if filepath.Base(grp.Folder) != "group-release-room" {
		t.Fatalf("expected hidden group-<slug> folder, got %s", grp.Folder)
	}
	if _, err := os.Stat(filepath.Join(grp.Folder, "group.json")); err != nil {
		t.Fatalf("expected group.json in reserved folder: %v", err)
	}

	if _, err := store.CreateGroup(ctx, CreateGroupRequest{
		Slug: "release-room", Name: "Duplicate",
	}); !errors.Is(err, ErrGroupExists) {
		t.Fatalf("expected ErrGroupExists on duplicate slug, got %v", err)
	}

	listed, err := store.ListGroups(ctx)
	if err != nil || len(listed) != 1 || listed[0].ID != grp.ID || listed[0].Slug != "release-room" {
		t.Fatalf("ListGroups on MaxOpenConns(1) failed: len=%d err=%v listed=%+v", len(listed), err, listed)
	}

	msg1, dedup1, err := store.AppendMessageIdempotent(ctx, AppendMessageRequest{
		OperationID: "op-1",
		GroupID:     grp.ID,
		SenderKind:  "owner",
		SenderID:    "owner",
		Body:        "Hello team",
	})
	if err != nil || dedup1 || msg1.Sequence < 1 {
		t.Fatalf("first append failed: seq=%d dedup=%v err=%v", msg1.Sequence, dedup1, err)
	}
	msg2, dedup2, err := store.AppendMessageIdempotent(ctx, AppendMessageRequest{
		OperationID: "op-1",
		GroupID:     grp.ID,
		SenderKind:  "owner",
		SenderID:    "owner",
		Body:        "Hello team",
	})
	if err != nil || !dedup2 || msg2.ID != msg1.ID || msg2.Sequence != msg1.Sequence {
		t.Fatalf("replay must dedupe to original message: m1=%+v m2=%+v dedup=%v err=%v", msg1, msg2, dedup2, err)
	}
	if _, _, err := store.AppendMessageIdempotent(ctx, AppendMessageRequest{
		OperationID: "op-1",
		GroupID:     grp.ID,
		SenderKind:  "owner",
		SenderID:    "owner",
		Body:        "Conflicting body",
	}); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("expected ErrOperationConflict on reused operation_id with different body, got %v", err)
	}
}

func TestBlankMarkdownCodeAndMentionExtractionInvariants(t *testing.T) {
	members := []BotRef{
		{ID: "b1", Name: "Alpha"},
		{ID: "b2", Name: "Beta"},
		{ID: "b3", Name: "Gamma", Paused: true},
	}

	codeAndQuotes := strings.Join([]string{
		"```go",
		"// @Alpha inside fenced backticks must never trigger",
		"```",
		"~~~sh",
		"echo @Beta inside tilde fence",
		"~~~",
		"Inline `@Alpha` and ``@Beta`` must never trigger.",
		"> Quoted @Alpha in blockquote must never trigger.",
		`Quoted prose "@Alpha" and file path @/Users/Alpha/file.go must never trigger.`,
		"",
		"    @Alpha in indented code block must never trigger.",
	}, "\n")

	handoffs := ExtractReplyHandoffs(codeAndQuotes, members, "b2", nil)
	if len(handoffs) != 0 {
		t.Fatalf("expected zero mentions inside code/blockquotes/quotes, got %+v", handoffs)
	}

	prose := strings.Join([]string{
		"```",
		"@Alpha",
		"```",
		"> @Alpha",
		"Please ask @Beta and @Gamma and @Alpha to check, plus @everyone.",
	}, "\n")
	got := ExtractReplyHandoffs(prose, members, "b1", nil)
	if len(got) != 1 || got[0].BotID != "b2" {
		t.Fatalf("expected only active non-speaker @Beta woken, got %+v", got)
	}

	deduped := ExtractReplyHandoffs("Handing off to @Beta now.", members, "b1", map[string]bool{"b2": true})
	if len(deduped) != 0 {
		t.Fatalf("already-mailed bot must not be woken again: %+v", deduped)
	}

	audBot, err := ResolveOwnerAudience("Plain status check", members, ReplyMode{Kind: ReplyModeBot, BotID: "b1"})
	if err != nil || len(audBot) != 1 || audBot[0] != "b1" {
		t.Fatalf("reply-mode=bot routing failed: %v %v", audBot, err)
	}
	audMention, err := ResolveOwnerAudience("Plain status check", members, ReplyMode{Kind: ReplyModeMention})
	if err != nil || len(audMention) != 0 {
		t.Fatalf("reply-mode=mention must wake nobody without @mention: %v %v", audMention, err)
	}
	audExplicit, err := ResolveOwnerAudience("@Beta please review", members, ReplyMode{Kind: ReplyModeBot, BotID: "b1"})
	if err != nil || len(audExplicit) != 1 || audExplicit[0] != "b2" {
		t.Fatalf("explicit @mention must override reply-mode=bot: %v %v", audExplicit, err)
	}
	if _, err := ResolveOwnerAudience("@Unknown hello", members, ReplyMode{Kind: ReplyModeMention}); !errors.Is(err, ErrUnknownLeadingMention) {
		t.Fatalf("expected ErrUnknownLeadingMention, got %v", err)
	}
	ambigMembers := []BotRef{{ID: "x1", Name: "Scout"}, {ID: "x2", Name: "Scout"}}
	if _, err := ResolveOwnerAudience("@Scout check", ambigMembers, ReplyMode{Kind: ReplyModeMention}); !errors.Is(err, ErrAmbiguousMention) {
		t.Fatalf("expected ErrAmbiguousMention, got %v", err)
	}
}

func TestGroupRuntimeMentionHandoffDuplicatePreventionAndOneClickStop(t *testing.T) {
	ctx := context.Background()
	db := openGroupsTestDB(t)
	now := time.Date(2026, 12, 18, 17, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	botMgr := bots.NewManager(db, filepath.Join(t.TempDir(), "bots"), nowFn)
	b1, err := botMgr.Create(ctx, bots.CreateRequest{Slug: "alice", Name: "Alice", Agent: "codex"})
	if err != nil {
		t.Fatalf("create b1: %v", err)
	}
	b2, err := botMgr.Create(ctx, bots.CreateRequest{Slug: "bob", Name: "Bob", Agent: "pi"})
	if err != nil {
		t.Fatalf("create b2: %v", err)
	}
	b3, err := botMgr.Create(ctx, bots.CreateRequest{Slug: "carol", Name: "Carol", Agent: "agy"})
	if err != nil {
		t.Fatalf("create b3: %v", err)
	}

	roster := map[string]BotRef{
		b1.ID: {ID: b1.ID, Name: b1.Name},
		b2.ID: {ID: b2.ID, Name: b2.Name},
		b3.ID: {ID: b3.ID, Name: b3.Name},
	}
	lookup := func(_ context.Context, ids []string) ([]BotRef, error) {
		out := make([]BotRef, 0, len(ids))
		for _, id := range ids {
			if ref, ok := roster[id]; ok {
				out = append(out, ref)
			}
		}
		return out, nil
	}

	store := NewStore(db, filepath.Join(t.TempDir(), "groups"), nowFn)
	grp, err := store.CreateGroup(ctx, CreateGroupRequest{
		Slug:         "war-room",
		Name:         "War Room",
		MemberBotIDs: []string{b1.ID, b2.ID, b3.ID},
		ReplyMode:    ReplyMode{Kind: ReplyModeBot, BotID: b1.ID},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	rtQueued := NewRuntime(store, lookup, nil)
	sendRes, err := rtQueued.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:     grp.ID,
		OperationID: "owner-1",
		Body:        "Investigate failing build",
	})
	if err != nil || len(sendRes.Queued) != 1 || sendRes.Queued[0].BotID != b1.ID {
		t.Fatalf("expected Alice queued via reply-mode=bot, got %+v err=%v", sendRes, err)
	}

	rtQueued.NoteMailed("turn-alice-1", b3.ID)
	handoffRes, err := rtQueued.HandleBotReply(ctx, BotReplyRequest{
		GroupID:           grp.ID,
		OperationID:       "reply-alice-1",
		SourceOperationID: "turn-alice-1",
		RootMessageID:     sendRes.Message.ID,
		RootSequence:      sendRes.Message.Sequence,
		SpeakerBotID:      b1.ID,
		ReplyText:         "Checked logs; @Bob please verify tests and @Carol already mailed.",
	})
	if err != nil || handoffRes.StoppedByOwner {
		t.Fatalf("HandleBotReply failed: %+v err=%v", handoffRes, err)
	}
	if len(handoffRes.Woken) != 1 || handoffRes.Woken[0].BotID != b2.ID {
		t.Fatalf("expected only @Bob woken (Carol already mailed), got %+v", handoffRes.Woken)
	}

	pendingBefore, err := store.ListPending(ctx, grp.ID)
	if err != nil || len(pendingBefore) != 2 {
		t.Fatalf("expected 2 pending handoffs before Stop, got %d err=%v", len(pendingBefore), err)
	}

	deliv := &fakeDeliverer{}
	rtLive := NewRuntime(store, lookup, deliv)
	stopRes, err := rtLive.Stop(ctx, grp.ID, "")
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if len(stopRes.CanceledPending) != 2 || len(stopRes.CanceledBots) != 3 {
		t.Fatalf("expected Stop to cancel 2 pending handoffs and 3 bots, got %+v", stopRes)
	}
	pendingAfter, err := store.ListPending(ctx, grp.ID)
	if err != nil || len(pendingAfter) != 0 {
		t.Fatalf("expected 0 pending handoffs after Stop, got %d err=%v", len(pendingAfter), err)
	}

	lateRes, err := rtLive.HandleBotReply(ctx, BotReplyRequest{
		GroupID:           grp.ID,
		OperationID:       "reply-bob-late",
		SourceOperationID: "turn-bob-late",
		RootMessageID:     sendRes.Message.ID,
		RootSequence:      sendRes.Message.Sequence,
		SpeakerBotID:      b2.ID,
		ReplyText:         "Done! @Carol take over.",
	})
	if err != nil || !lateRes.StoppedByOwner || len(lateRes.Woken) != 0 {
		t.Fatalf("late reply under stopped RootSequence must cut chain: %+v err=%v", lateRes, err)
	}

	freshRes, err := rtLive.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:     grp.ID,
		OperationID: "owner-2",
		Body:        "@Carol fresh task after stop",
	})
	if err != nil || len(freshRes.Queued) != 1 || freshRes.Queued[0].BotID != b3.ID {
		t.Fatalf("new owner message after Stop must succeed: %+v err=%v", freshRes, err)
	}
	if len(deliv.delivered) != 1 || deliv.delivered[0].BotID != b3.ID {
		t.Fatalf("expected Carol delivered after Stop, got %+v", deliv.delivered)
	}

	cutRes, err := rtQueued.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:       grp.ID,
		OperationID:   "owner-cutin-1",
		Body:          "@Alice cut in now",
		FollowUpCutIn: true,
	})
	if err != nil || cutRes.Deduped || len(cutRes.Queued) != 1 {
		t.Fatalf("initial FollowUpCutIn failed: %+v err=%v", cutRes, err)
	}
	newerRes, err := rtQueued.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:     grp.ID,
		OperationID: "owner-after-cutin",
		Body:        "@Bob keep this queued",
	})
	if err != nil || len(newerRes.Queued) != 1 {
		t.Fatalf("newer queued send failed: %+v err=%v", newerRes, err)
	}
	replayCut, err := rtQueued.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:       grp.ID,
		OperationID:   "owner-cutin-1",
		Body:          "@Alice cut in now",
		FollowUpCutIn: true,
	})
	if err != nil || !replayCut.Deduped {
		t.Fatalf("expected deduped replay for FollowUpCutIn: %+v err=%v", replayCut, err)
	}
	if _, err := rtQueued.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:       grp.ID,
		OperationID:   "owner-cutin-1",
		Body:          "@Alice conflicting body",
		FollowUpCutIn: true,
	}); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("expected ErrOperationConflict on conflicting FollowUpCutIn, got %v", err)
	}
	surviving, err := store.ListPending(ctx, grp.ID)
	if err != nil || len(surviving) != 2 {
		t.Fatalf("FollowUpCutIn replay/conflict must not wipe live pending handoffs: got %d (%+v) err=%v",
			len(surviving), surviving, err)
	}
}
