package groups

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

func openGroupsTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "groups.db"))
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

func TestGroupRuntimeMentionLoopBoundAndRestartPersistence(t *testing.T) {
	ctx := context.Background()
	db := openGroupsTestDB(t)
	now := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	botMgr := bots.NewManager(db, filepath.Join(t.TempDir(), "bots"), nowFn)
	var memberRefs []BotRef
	var memberIDs []string
	roster := make(map[string]BotRef)
	for i := 0; i < MaxMentionChainHops+2; i++ {
		slug := fmt.Sprintf("bot-%d", i)
		name := fmt.Sprintf("Bot%d", i)
		b, err := botMgr.Create(ctx, bots.CreateRequest{Slug: slug, Name: name, Agent: "codex"})
		if err != nil {
			t.Fatalf("create %s: %v", slug, err)
		}
		ref := BotRef{ID: b.ID, Name: b.Name}
		memberRefs = append(memberRefs, ref)
		memberIDs = append(memberIDs, b.ID)
		roster[b.ID] = ref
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
		Slug:         "loop-room",
		Name:         "Loop Room",
		MemberBotIDs: memberIDs,
		ReplyMode:    ReplyMode{Kind: ReplyModeMention},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	deliv := &fakeDeliverer{}
	rt1 := NewRuntime(store, lookup, deliv)

	ownerCycle, err := rt1.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:     grp.ID,
		OperationID: "owner-cycle",
		Body:        "@Bot0 start",
	})
	if err != nil || len(ownerCycle.Queued) != 1 {
		t.Fatalf("SendOwnerMessage cycle: (%+v, %v)", ownerCycle, err)
	}
	h0, err := rt1.HandleBotReply(ctx, BotReplyRequest{
		GroupID:           grp.ID,
		OperationID:       "rep-0",
		SourceOperationID: ownerCycle.Queued[0].OperationID,
		RootMessageID:     ownerCycle.Message.ID,
		RootSequence:      ownerCycle.Message.Sequence,
		SpeakerBotID:      memberRefs[0].ID,
		ReplyText:         "@Bot1 ping",
	})
	if err != nil || len(h0.Woken) != 1 || h0.Woken[0].BotID != memberRefs[1].ID {
		t.Fatalf("Bot0 -> @Bot1 expected wake: (%+v, %v)", h0, err)
	}
	h1, err := rt1.HandleBotReply(ctx, BotReplyRequest{
		GroupID:           grp.ID,
		OperationID:       "rep-1",
		SourceOperationID: h0.Woken[0].OperationID,
		RootMessageID:     ownerCycle.Message.ID,
		RootSequence:      ownerCycle.Message.Sequence,
		SpeakerBotID:      memberRefs[1].ID,
		ReplyText:         "@Bot0 pong",
	})
	if err != nil || len(h1.Woken) != 0 {
		t.Fatalf("mutual @Bot0 cycle must be blocked, got woken=%+v err=%v", h1.Woken, err)
	}

	ownerChain, err := rt1.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:     grp.ID,
		OperationID: "owner-chain",
		Body:        "@Bot0 begin chain",
	})
	if err != nil || len(ownerChain.Queued) != 1 {
		t.Fatalf("SendOwnerMessage chain: (%+v, %v)", ownerChain, err)
	}
	curOp := ownerChain.Queued[0].OperationID
	for hop := 0; hop < MaxMentionChainHops; hop++ {
		nextBot := memberRefs[hop+1]
		res, herr := rt1.HandleBotReply(ctx, BotReplyRequest{
			GroupID:           grp.ID,
			OperationID:       fmt.Sprintf("chain-rep-%d", hop),
			SourceOperationID: curOp,
			RootMessageID:     ownerChain.Message.ID,
			RootSequence:      ownerChain.Message.Sequence,
			SpeakerBotID:      memberRefs[hop].ID,
			ReplyText:         fmt.Sprintf("passing to @%s", nextBot.Name),
		})
		if herr != nil || len(res.Woken) != 1 || res.Woken[0].BotID != nextBot.ID {
			t.Fatalf("hop %d expected wake %s, got (%+v, %v)", hop, nextBot.ID, res, herr)
		}
		curOp = res.Woken[0].OperationID
	}
	capped, err := rt1.HandleBotReply(ctx, BotReplyRequest{
		GroupID:           grp.ID,
		OperationID:       "chain-rep-capped",
		SourceOperationID: curOp,
		RootMessageID:     ownerChain.Message.ID,
		RootSequence:      ownerChain.Message.Sequence,
		SpeakerBotID:      memberRefs[MaxMentionChainHops].ID,
		ReplyText:         fmt.Sprintf("exceeding @%s", memberRefs[MaxMentionChainHops+1].Name),
	})
	if err != nil || len(capped.Woken) != 0 {
		t.Fatalf("mention chain past MaxMentionChainHops=%d must stop, got woken=%+v err=%v",
			MaxMentionChainHops, capped.Woken, err)
	}

	ownerRestart, err := rt1.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID:     grp.ID,
		OperationID: "owner-restart",
		Body:        "@Bot0 mail test",
	})
	if err != nil || len(ownerRestart.Queued) != 1 {
		t.Fatalf("SendOwnerMessage restart: (%+v, %v)", ownerRestart, err)
	}
	rt1.NoteMailed(ownerRestart.Queued[0].OperationID, memberRefs[2].ID)

	rt2 := NewRuntime(NewStore(db, filepath.Join(t.TempDir(), "groups2"), nowFn), lookup, deliv)
	afterRestartMail, err := rt2.HandleBotReply(ctx, BotReplyRequest{
		GroupID:           grp.ID,
		OperationID:       "restart-mail-op-1",
		SourceOperationID: ownerRestart.Queued[0].OperationID,
		RootMessageID:     ownerRestart.Message.ID,
		RootSequence:      ownerRestart.Message.Sequence,
		SpeakerBotID:      memberRefs[0].ID,
		ReplyText:         "Ask @Bot2 and @Bot1",
	})
	if err != nil || len(afterRestartMail.Woken) != 1 || afterRestartMail.Woken[0].BotID != memberRefs[1].ID {
		t.Fatalf("persisted mailed must suppress @Bot2 after restart, got woken=%+v err=%v",
			afterRestartMail.Woken, err)
	}

	rt3 := NewRuntime(NewStore(db, filepath.Join(t.TempDir(), "groups3"), nowFn), lookup, deliv)
	dupAfterRestart, err := rt3.HandleBotReply(ctx, BotReplyRequest{
		GroupID:           grp.ID,
		OperationID:       "restart-mail-op-different",
		SourceOperationID: ownerRestart.Queued[0].OperationID,
		RootMessageID:     ownerRestart.Message.ID,
		RootSequence:      ownerRestart.Message.Sequence,
		SpeakerBotID:      memberRefs[0].ID,
		ReplyText:         "Ask @Bot3 again",
	})
	if err != nil || len(dupAfterRestart.Woken) != 0 {
		t.Fatalf("persisted handedOff must prevent duplicate handoff after restart, got woken=%+v err=%v",
			dupAfterRestart.Woken, err)
	}

	for i := 0; i < maxRuntimeDedupEntries+50; i++ {
		rt3.NoteMailed(fmt.Sprintf("bound-op-%d", i), memberRefs[0].ID)
		rt3.recordHandedOffInMemory(fmt.Sprintf("bound-handoff-%d", i))
	}
	rt3.mu.Lock()
	mailedLen := len(rt3.mailed)
	handedOffLen := len(rt3.handedOff)
	rt3.mu.Unlock()
	if mailedLen > maxRuntimeDedupEntries || handedOffLen > maxRuntimeDedupEntries {
		t.Fatalf("in-memory dedup caches exceeded bound %d: mailed=%d handedOff=%d",
			maxRuntimeDedupEntries, mailedLen, handedOffLen)
	}
}

func TestGroupIsolationDiamondFanoutRevisionsAndMentionEdges(t *testing.T) {
	ctx := context.Background()
	db := openGroupsTestDB(t)
	now := time.Date(2026, 12, 18, 19, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	botMgr := bots.NewManager(db, filepath.Join(t.TempDir(), "bots"), nowFn)
	alice, _ := botMgr.Create(ctx, bots.CreateRequest{Slug: "alice", Name: "Alice", Agent: "codex"})
	bob, _ := botMgr.Create(ctx, bots.CreateRequest{Slug: "bob", Name: "Bob", Agent: "pi"})
	carol, _ := botMgr.Create(ctx, bots.CreateRequest{Slug: "carol", Name: "Carol", Agent: "agy"})
	dave, _ := botMgr.Create(ctx, bots.CreateRequest{Slug: "dave", Name: "Dave", Agent: "codex"})
	outsider, _ := botMgr.Create(ctx, bots.CreateRequest{Slug: "outsider", Name: "Outsider", Agent: "codex"})

	var rosterMu sync.Mutex
	roster := map[string]BotRef{
		alice.ID:    {ID: alice.ID, Name: "Alice"},
		bob.ID:      {ID: bob.ID, Name: "Bob"},
		carol.ID:    {ID: carol.ID, Name: "Carol"},
		dave.ID:     {ID: dave.ID, Name: "Dave"},
		outsider.ID: {ID: outsider.ID, Name: "Outsider"},
	}
	lookup := func(_ context.Context, ids []string) ([]BotRef, error) {
		rosterMu.Lock()
		defer rosterMu.Unlock()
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
		Slug:         "iso-room",
		Name:         "Iso Room",
		MemberBotIDs: []string{alice.ID, bob.ID, carol.ID, dave.ID},
		ReplyMode:    ReplyMode{Kind: ReplyModeMention},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	deliv := &fakeDeliverer{}
	rtLive := NewRuntime(store, lookup, deliv)
	rtQueued := NewRuntime(store, lookup, nil)

	if _, err := rtLive.HandleBotReply(ctx, BotReplyRequest{
		GroupID: grp.ID, OperationID: "out-1", SourceOperationID: "out-src", SpeakerBotID: outsider.ID, ReplyText: "@Alice hi",
	}); !errors.Is(err, ErrSpeakerNotActiveMember) {
		t.Fatalf("outsider speaker must fail with ErrSpeakerNotActiveMember, got %v", err)
	}

	sRes, err := rtLive.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID: grp.ID, OperationID: "diam-own", Body: "@Alice go",
	})
	if err != nil || len(sRes.Queued) != 1 {
		t.Fatalf("SendOwnerMessage diamond: (%+v, %v)", sRes, err)
	}
	hA, err := rtLive.HandleBotReply(ctx, BotReplyRequest{
		GroupID: grp.ID, OperationID: "diam-a", SourceOperationID: sRes.Queued[0].OperationID,
		RootMessageID: sRes.Message.ID, RootSequence: sRes.Message.Sequence,
		SpeakerBotID: alice.ID, ReplyText: "Split to @Bob and @Carol",
	})
	if err != nil || len(hA.Woken) != 2 {
		t.Fatalf("Alice fan-out expected 2 woken, got (%+v, %v)", hA, err)
	}
	hB, err := rtLive.HandleBotReply(ctx, BotReplyRequest{
		GroupID: grp.ID, OperationID: "diam-b", SourceOperationID: hA.Woken[0].OperationID,
		RootMessageID: sRes.Message.ID, RootSequence: sRes.Message.Sequence,
		SpeakerBotID: hA.Woken[0].BotID, ReplyText: "Ask @Dave",
	})
	if err != nil || len(hB.Woken) != 1 || hB.Woken[0].BotID != dave.ID {
		t.Fatalf("Bob expected to wake Dave once, got (%+v, %v)", hB, err)
	}
	hC, err := rtLive.HandleBotReply(ctx, BotReplyRequest{
		GroupID: grp.ID, OperationID: "diam-c", SourceOperationID: hA.Woken[1].OperationID,
		RootMessageID: sRes.Message.ID, RootSequence: sRes.Message.Sequence,
		SpeakerBotID: hA.Woken[1].BotID, ReplyText: "Also ask @Dave",
	})
	if err != nil || len(hC.Woken) != 0 {
		t.Fatalf("Carol must not double-wake Dave in diamond fan-out, got (%+v, %v)", hC, err)
	}

	if _, err := rtQueued.SendOwnerMessage(ctx, SendOwnerMessageRequest{
		GroupID: grp.ID, OperationID: "q-bob-carol", Body: "@Bob @Carol queued",
	}); err != nil {
		t.Fatalf("queue bob+carol: %v", err)
	}
	rosterMu.Lock()
	refBob := roster[bob.ID]
	refBob.Paused = true
	roster[bob.ID] = refBob
	rosterMu.Unlock()
	if _, err := rtLive.HandleBotReply(ctx, BotReplyRequest{
		GroupID: grp.ID, OperationID: "paused-bob", SourceOperationID: "pb-src", SpeakerBotID: bob.ID, ReplyText: "@Alice wake",
	}); !errors.Is(err, ErrSpeakerNotActiveMember) {
		t.Fatalf("paused speaker must fail with ErrSpeakerNotActiveMember, got %v", err)
	}
	if _, err := store.UpdateGroup(ctx, grp.ID, UpdateGroupRequest{
		ReplaceBots:  true,
		MemberBotIDs: []string{alice.ID, bob.ID, dave.ID},
	}); err != nil {
		t.Fatalf("remove carol: %v", err)
	}
	deliv.mu.Lock()
	deliv.delivered = nil
	deliv.mu.Unlock()
	resumed, err := rtLive.ResumePending(ctx, grp.ID)
	if err != nil || resumed != 0 {
		t.Fatalf("ResumePending must skip paused bob and delete removed carol, got resumed=%d err=%v", resumed, err)
	}
	remPending, err := store.ListPending(ctx, grp.ID)
	if err != nil || len(remPending) != 1 || remPending[0].BotID != bob.ID {
		t.Fatalf("expected only paused bob left in pending (carol deleted), got %+v err=%v", remPending, err)
	}

	revs := make(chan int64, 6)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			topic := fmt.Sprintf("topic-%d", idx)
			u, uerr := store.UpdateGroup(ctx, grp.ID, UpdateGroupRequest{Topic: &topic})
			if uerr != nil {
				t.Errorf("concurrent UpdateGroup(%d): %v", idx, uerr)
				return
			}
			revs <- u.Revision
		}(i)
	}
	wg.Wait()
	close(revs)
	seenRev := make(map[int64]bool)
	for rev := range revs {
		if seenRev[rev] {
			t.Fatalf("concurrent UpdateGroup produced duplicate revision %d", rev)
		}
		seenRev[rev] = true
	}
	staleTopic := "stale"
	if _, err := store.UpdateGroup(ctx, grp.ID, UpdateGroupRequest{
		Topic: &staleTopic, ExpectedRevision: 1,
	}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale ExpectedRevision must return ErrRevisionConflict, got %v", err)
	}

	edgeMembers := []BotRef{{ID: "b1", Name: "Alice"}, {ID: "b2", Name: "Bob"}, {ID: "b3", Name: "İris"}}
	if h := ExtractReplyHandoffs(`He wrote "fix \"foo" and @Bob check "done"`, edgeMembers, "b1", nil); len(h) != 1 || h[0].BotID != "b2" {
		t.Fatalf("escaped quote swallowed @Bob: %+v", h)
	}
	if h := ExtractReplyHandoffs("Note: “unclosed\n@Bob check\nend”", edgeMembers, "b1", nil); len(h) != 1 || h[0].BotID != "b2" {
		t.Fatalf("multiline curly quote swallowed @Bob: %+v", h)
	}
	if h := ExtractReplyHandoffs("Please ask @iris", edgeMembers, "b1", nil); len(h) != 1 || h[0].BotID != "b3" {
		t.Fatalf("Turkish dotted-I mention failed: %+v", h)
	}
}
