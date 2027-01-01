package items

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

func openItemsTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "items.db"))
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
	now := "2026-12-18T07:00:00Z"
	if _, err := db.Exec(
		`INSERT INTO bots (id, slug, name, agent, folder, created_at, updated_at)
		 VALUES ('bot-1', 'helper', 'Helper', 'codex', 'helper', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("seed bot: %v", err)
	}
	return db
}

func TestStoreLifecycleOptimisticLockAsksSnoozeAndOwedMail(t *testing.T) {
	ctx := context.Background()
	db := openItemsTestDB(t)
	now := time.Date(2026, 12, 18, 7, 0, 0, 0, time.UTC)
	store := NewStore(db, func() time.Time { return now })

	opt1, err := ParseAskOption("Merge now | Ship immediately")
	if err != nil || opt1.Label != "Merge now" || opt1.Detail != "Ship immediately" {
		t.Fatalf("ParseAskOption = (%+v, %v)", opt1, err)
	}
	opt2, err := ParseAskOption("Wait for review")
	if err != nil || opt2.Label != "Wait for review" || opt2.Detail != "" {
		t.Fatalf("ParseAskOption(2) = (%+v, %v)", opt2, err)
	}

	item1, err := store.Add(ctx, AddRequest{
		BotID:     "bot-1",
		Title:     "Fix build flake",
		Status:    "planned",
		Actor:     Actor{Kind: "bot", ID: "bot-1", SessionID: "chat-1"},
		QueueMail: true,
	})
	if err != nil || item1.Number != 1 || item1.Version != 1 || item1.Status != StatusInProgress {
		t.Fatalf("Add(1) = (%+v, %v)", item1, err)
	}
	item2, err := store.Add(ctx, AddRequest{
		BotID:     "bot-1",
		Title:     "Second item",
		Actor:     Actor{Kind: "bot", ID: "bot-1"},
		QueueMail: true,
	})
	if err != nil || item2.Number != 2 {
		t.Fatalf("Add(2) = (%+v, %v)", item2, err)
	}

	if _, err := store.Link(
		ctx, item1.UID, []LinkInput{{Kind: LinkKindWorker, Ref: "term_123"}}, Actor{Kind: "bot"},
	); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected raw terminal handle link rejected, got %v", err)
	}

	snoozed, err := store.Snooze(ctx, item1.UID, now.Add(24*time.Hour), item1.Version, Actor{Kind: "owner"})
	if err != nil || snoozed.SnoozedUntil == nil {
		t.Fatalf("Snooze = (%+v, %v)", snoozed, err)
	}

	stNeeds := "needs_you"
	if _, err := store.Set(ctx, SetRequest{
		ItemUID:         item1.UID,
		ExpectedVersion: item1.Version,
		Status:          &stNeeds,
	}); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("expected ErrVersionConflict on stale version, got %v", err)
	}

	asked, err := store.Set(ctx, SetRequest{
		ItemUID:         item1.UID,
		ExpectedVersion: snoozed.Version,
		Status:          &stNeeds,
		Comment:         "Reviewer is away until Monday.",
		Asks: []AskQuestion{{
			Question:    "Merge without review?",
			Options:     []AskOption{opt1, opt2},
			Recommended: 2,
			Multi:       true,
		}},
		Actor:     Actor{Kind: "bot", ID: "bot-1"},
		QueueMail: true,
	})
	if err != nil || asked.Status != StatusNeedsYou || asked.SnoozedUntil != nil || asked.QuestionEventID == nil {
		t.Fatalf("Set(needs-you) = (%+v, %v)", asked, err)
	}
	origQEvID := *asked.QuestionEventID
	retitled := "Fix build flake urgently"
	highUrg := UrgencyHigh
	askedMeta, err := store.Set(ctx, SetRequest{
		ItemUID:         item1.UID,
		ExpectedVersion: asked.Version,
		Title:           &retitled,
		Urgency:         &highUrg,
		Actor:           Actor{Kind: "bot", ID: "bot-1"},
	})
	if err != nil || askedMeta.Status != StatusNeedsYou || askedMeta.QuestionEventID == nil || *askedMeta.QuestionEventID != origQEvID {
		t.Fatalf("metadata-only Set on needs-you must preserve question_event_id=%d: (%+v, %v)", origQEvID, askedMeta, err)
	}

	stWait := "waiting"
	if _, err := store.Set(ctx, SetRequest{
		ItemUID:         item1.UID,
		ExpectedVersion: askedMeta.Version,
		Status:          &stWait,
		Note:            "Waiting on CI",
	}); !errors.Is(err, ErrForbiddenTransition) {
		t.Fatalf("needs-you -> waiting must fail with ErrForbiddenTransition, got %v", err)
	}

	if _, err := store.Comment(ctx, CommentRequest{
		ItemUID: item1.UID,
		Text:    "Wait for Monday review.",
		Actor:   Actor{Kind: "owner"},
	}); err != nil {
		t.Fatalf("owner Comment: %v", err)
	}
	resumed, err := store.Get(ctx, item1.UID)
	if err != nil || resumed.Status != StatusInProgress || resumed.QuestionEventID != nil {
		t.Fatalf("owner reply must move needs-you back to in-progress: %+v (%v)", resumed, err)
	}

	canceled, err := store.Cancel(ctx, item1.UID, resumed.Version, "Owner dropped task", false, Actor{Kind: "owner"})
	if err != nil || canceled.Status != StatusCanceled || !canceled.CanceledByOwner {
		t.Fatalf("Cancel(owner) = (%+v, %v)", canceled, err)
	}
	stWorking := "working"
	if _, err := store.Set(ctx, SetRequest{
		ItemUID:         item1.UID,
		ExpectedVersion: canceled.Version,
		Status:          &stWorking,
		Actor:           Actor{Kind: "bot", ID: "bot-1"},
	}); !errors.Is(err, ErrCanceledByOwner) {
		t.Fatalf("bot reopening owner-canceled item = %v, want ErrCanceledByOwner", err)
	}
	reopened, err := store.Set(ctx, SetRequest{
		ItemUID:         item1.UID,
		ExpectedVersion: canceled.Version,
		Status:          &stWorking,
		Actor:           Actor{Kind: "owner"},
	})
	if err != nil || reopened.Status != StatusInProgress || reopened.CanceledByOwner {
		t.Fatalf("owner reopen failed: %+v (%v)", reopened, err)
	}

	var delivered []int64
	failFirst := true
	err = store.DrainOwedMail(ctx, func(_ context.Context, m OwedMail) (bool, error) {
		if failFirst {
			failFirst = false
			return false, errors.New("transient mail failure")
		}
		delivered = append(delivered, m.Event.ID)
		return true, nil
	})
	if err == nil || len(delivered) < 3 {
		t.Fatalf("DrainOwedMail should skip failed event and deliver rest: err=%v delivered=%v", err, delivered)
	}
	remaining, _, err := store.OwedMail(ctx, 0, 50)
	if err != nil || len(remaining) != 1 {
		t.Fatalf("expected exactly 1 failed event left owed, got len=%d err=%v", len(remaining), err)
	}
	if err := store.DrainOwedMail(ctx, func(_ context.Context, m OwedMail) (bool, error) {
		delivered = append(delivered, m.Event.ID)
		return true, nil
	}); err != nil {
		t.Fatalf("second DrainOwedMail: %v", err)
	}
	remaining2, _, err := store.OwedMail(ctx, 0, 50)
	if err != nil || len(remaining2) != 0 {
		t.Fatalf("expected 0 owed mail after retry drain, got %d (%v)", len(remaining2), err)
	}
}

func TestCloseGuardFailClosedAndForceOverride(t *testing.T) {
	ctx := context.Background()
	db := openItemsTestDB(t)
	now := time.Date(2026, 12, 18, 7, 15, 0, 0, time.UTC)
	ts := now.Format(tsFormat)

	prState := "open"
	failPR := false
	fetcher := PRStateFetcherFunc(func(_ context.Context, prRef string) (*LivePRInfo, error) {
		if failPR {
			return nil, errors.New("gh api 404")
		}
		canonical, repo, num, _ := ParsePRRef(prRef)
		return &LivePRInfo{Ref: canonical, Repo: repo, Number: num, State: prState}, nil
	})

	store := NewStore(db, func() time.Time { return now })
	store.SetCloseGuard(NewCloseGuard(db, fetcher, func() time.Time { return now }))

	it, err := store.Add(ctx, AddRequest{
		BotID: "bot-1",
		Title: "Ship feature",
		Links: []LinkInput{
			{Kind: LinkKindPR, Ref: "https://github.com/org/repo/pull/99"},
			{Kind: LinkKindWorker, Ref: "dispatch:wrk-live"},
			{Kind: LinkKindSchedule, Ref: "automation:sched-1"},
		},
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO bot_orchestration_runs (id, bot_id, objective, created_at, updated_at)
		VALUES ('run-1', 'bot-1', 'ship', ?, ?)`, ts, ts); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO bot_worker_dispatches (dispatch_id, run_id, bot_id, item_uid, agent, state, created_at, updated_at)
		VALUES ('wrk-live', 'run-1', 'bot-1', ?, 'codex', 'ready', ?, ?)`, it.UID, ts, ts); err != nil {
		t.Fatalf("seed dispatch: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO bot_schedules (id, bot_id, item_uid, name, schedule_expr, prompt, enabled, created_at, updated_at)
		VALUES ('sched-1', 'bot-1', ?, 'wait-ci', '*/15 * * * *', 'check', 1, ?, ?)`, it.UID, ts, ts); err != nil {
		t.Fatalf("seed schedule: %v", err)
	}

	_, err = store.Done(ctx, it.UID, it.Version, "done", "", false, Actor{Kind: "bot"})
	var owErr *OpenWorkError
	if !errors.As(err, &owErr) || !errors.Is(err, ErrOpenWorkBlocked) {
		t.Fatalf("expected OpenWorkError blocking close, got %v", err)
	}
	if len(owErr.Report.OpenPRs) != 1 || len(owErr.Report.LiveWorkers) != 1 || len(owErr.Report.ActiveSchedules) != 1 {
		t.Fatalf("expected all 3 blockers reported, got %+v", owErr.Report)
	}

	if _, err := store.Done(ctx, it.UID, it.Version, "done", "", true, Actor{Kind: "bot"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("--force without --reason must fail, got %v", err)
	}

	_, _ = db.Exec(`UPDATE bot_worker_dispatches SET state = 'succeeded' WHERE dispatch_id = 'wrk-live'`)
	_, _ = db.Exec(`UPDATE bot_schedules SET enabled = 0 WHERE id = 'sched-1'`)

	failPR = true
	if _, err := store.Done(ctx, it.UID, it.Version, "done", "", false, Actor{Kind: "bot"}); !errors.Is(err, ErrOpenWorkBlocked) {
		t.Fatalf("gh api 404/error must fail closed, got %v", err)
	}

	failPR = false
	prState = "merged"
	doneItem, err := store.Done(ctx, it.UID, it.Version, "all merged", "", false, Actor{Kind: "bot"})
	if err != nil || doneItem.Status != StatusDone {
		t.Fatalf("expected Done after all blockers resolved, got (%+v, %v)", doneItem, err)
	}

	it2, err := store.Add(ctx, AddRequest{
		BotID: "bot-1",
		Title: "Audit external PR",
		Links: []LinkInput{{
			Kind:     LinkKindPR,
			Ref:      "pr:org/repo#100",
			Metadata: map[string]any{"state": "merged"},
		}},
	})
	if err != nil {
		t.Fatalf("Add(2): %v", err)
	}
	prState = "open"
	if _, err := store.Done(ctx, it2.UID, it2.Version, "", "", false, Actor{Kind: "bot"}); !errors.Is(err, ErrOpenWorkBlocked) {
		t.Fatalf("spoofed PR link metadata must not bypass CloseGuard, got %v", err)
	}
	forced, err := store.Done(ctx, it2.UID, it2.Version, "", "review-only audit on external PR", true, Actor{Kind: "bot"})
	if err != nil || forced.Status != StatusDone {
		t.Fatalf("--force --reason should allow intentional close, got (%+v, %v)", forced, err)
	}
}

func TestUsageLimitAutoWaitWaitingCheckBackAndIdleSideChat(t *testing.T) {
	ctx := context.Background()
	db := openItemsTestDB(t)
	now := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	ts := now.Format(tsFormat)
	store := NewStore(db, func() time.Time { return now })

	if _, err := db.Exec(`
		INSERT INTO chat_sessions (id, workspace_dir, provider_kind, created_at, updated_at)
		VALUES ('sess-w1', 'D:\repo', 'codex', ?, ?),
		       ('sess-side', 'D:\repo', 'codex', ?, ?),
		       ('sess-home', 'D:\repo', 'codex', ?, ?)`,
		ts, ts, ts, ts, ts, ts); err != nil {
		t.Fatalf("seed chat_sessions: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO bot_orchestration_runs (id, bot_id, objective, created_at, updated_at)
		VALUES ('run-u', 'bot-1', 'usage test', ?, ?)`, ts, ts); err != nil {
		t.Fatalf("seed run: %v", err)
	}

	it, err := store.Add(ctx, AddRequest{BotID: "bot-1", Title: "Quota test"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO bot_worker_dispatches (dispatch_id, run_id, bot_id, item_uid, chat_session_id, agent, state, created_at, updated_at)
		VALUES ('wrk-u1', 'run-u', 'bot-1', ?, 'sess-w1', 'codex', 'ready', ?, ?)`, it.UID, ts, ts); err != nil {
		t.Fatalf("seed worker: %v", err)
	}

	resetAt := now.Add(30 * time.Minute)
	stops := map[string]UsageLimitStop{
		"sess-w1": {SessionID: "sess-w1", Agent: "Codex", ResetAt: resetAt, AutoContinue: true},
	}
	moved, err := ReconcileUsageLimits(ctx, db, store, stops, now)
	if err != nil || len(moved) != 1 {
		t.Fatalf("ReconcileUsageLimits(to waiting) = (%v, %v)", moved, err)
	}
	got, _ := store.Get(ctx, it.UID)
	if got.Status != StatusWaiting {
		t.Fatalf("expected item moved to waiting on usage limit, got %s", got.Status)
	}

	movedDuringGrace, err := ReconcileUsageLimits(ctx, db, store, stops, resetAt.Add(5*time.Minute))
	if err != nil || len(movedDuringGrace) != 0 {
		t.Fatalf("item must stay waiting during 10m grace window: (%v, %v)", movedDuringGrace, err)
	}
	movedAfterGrace, err := ReconcileUsageLimits(ctx, db, store, stops, resetAt.Add(11*time.Minute))
	if err != nil || len(movedAfterGrace) != 1 {
		t.Fatalf("item must return to in-progress after 10m grace expires: (%v, %v)", movedAfterGrace, err)
	}
	got, _ = store.Get(ctx, it.UID)
	if got.Status != StatusInProgress {
		t.Fatalf("expected item back to in-progress, got %s", got.Status)
	}

	passive, err := store.Add(ctx, AddRequest{BotID: "bot-1", Title: "Passive wait"})
	if err != nil {
		t.Fatalf("Add passive: %v", err)
	}
	stWaiting := "waiting"
	waitingItem, err := store.Set(ctx, SetRequest{
		ItemUID: passive.UID, ExpectedVersion: passive.Version, Status: &stWaiting, Note: "Waiting on teammate",
	})
	if err != nil || waitingItem.WaitEventID == nil {
		t.Fatalf("Set waiting: (%+v, %v)", waitingItem, err)
	}
	waitEvID := *waitingItem.WaitEventID
	waitTitle := "Passive wait renamed"
	waitingMeta, err := store.Set(ctx, SetRequest{
		ItemUID: passive.UID, ExpectedVersion: waitingItem.Version, Title: &waitTitle,
	})
	if err != nil || waitingMeta.Status != StatusWaiting || waitingMeta.WaitEventID == nil || *waitingMeta.WaitEventID != waitEvID {
		t.Fatalf("metadata-only Set on waiting must succeed and preserve wait_event_id=%d: (%+v, %v)", waitEvID, waitingMeta, err)
	}
	if checked, err := RunWaitingCheckBacks(ctx, db, store, now.Add(48*time.Hour)); err != nil || len(checked) != 0 {
		t.Fatalf("check-back must not fire before 3 days: (%v, %v)", checked, err)
	}
	if checked, err := RunWaitingCheckBacks(ctx, db, store, now.Add(73*time.Hour)); err != nil || len(checked) != 1 {
		t.Fatalf("expected 1 check-back past 3 days: (%v, %v)", checked, err)
	}
	if checked2, err := RunWaitingCheckBacks(ctx, db, store, now.Add(96*time.Hour)); err != nil || len(checked2) != 0 {
		t.Fatalf("check-back must fire only once per Waiting episode: (%v, %v)", checked2, err)
	}

	if _, err := db.Exec(`
		INSERT INTO bot_sessions (bot_id, chat_session_id, is_home, kind, last_activity_at, created_at)
		VALUES ('bot-1', 'sess-home', 1, 'home', ?, ?), ('bot-1', 'sess-side', 0, 'chat', ?, ?)`,
		ts, ts, ts, ts); err != nil {
		t.Fatalf("seed bot_sessions: %v", err)
	}
	decsOpen, err := FindCloseableSideChats(ctx, db, "bot-1", map[string]bool{"sess-side": true}, nil, now.Add(8*24*time.Hour))
	if err != nil || len(decsOpen) != 0 {
		t.Fatalf("open tab side chat must not auto-close: (%+v, %v)", decsOpen, err)
	}
	decs, err := FindCloseableSideChats(ctx, db, "bot-1", nil, nil, now.Add(8*24*time.Hour))
	if err != nil || len(decs) != 1 || decs[0].SessionID != "sess-side" || decs[0].Reason != "quiet" {
		t.Fatalf("expected 7d idle tabless side chat closeable (quiet), got (%+v, %v)", decs, err)
	}
	if _, reason := EvaluateSideChatClose(SideChatCandidate{Kind: "chat", LinkedItemClosed: true}, now); !strings.EqualFold(reason, "task") {
		t.Fatalf("expected linked closed item side chat reason=task, got %q", reason)
	}
}

func TestPRWatchPolicyPreDraftFailClosedCapsAndHumanTakeover(t *testing.T) {
	ctx := context.Background()
	db := openItemsTestDB(t)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

	var fetchCalls int
	var liveDraft *bool
	var fetchErr error
	fetcher := PRStateFetcherFunc(func(_ context.Context, prRef string) (*LivePRInfo, error) {
		fetchCalls++
		if fetchErr != nil {
			return nil, fetchErr
		}
		canonical, repo, num, _ := ParsePRRef(prRef)
		return &LivePRInfo{Ref: canonical, Repo: repo, Number: num, State: "open", Draft: liveDraft}, nil
	})

	ws := NewPRWatchStore(db, fetcher, func() time.Time { return now })
	watch, err := ws.Register(ctx, "bot-1", "", "https://github.com/org/repo/pull/55", "", "sha-1")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	botDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventReviewComment, Actor: "coderabbitai", OccurredAt: now,
	}, PRWatchSettings{}, true)
	if err != nil || botDec.Kind != "drop" || botDec.Reason != "review_bot" || fetchCalls != 0 {
		t.Fatalf("review-bot event must drop BEFORE gh api: dec=%+v fetchCalls=%d err=%v", botDec, fetchCalls, err)
	}

	fetchErr = errors.New("gh api timeout")
	unknownDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventCIFailed, OccurredAt: now.Add(time.Second),
	}, PRWatchSettings{}, true)
	if err != nil || unknownDec.Kind != "drop" || unknownDec.Reason != "draft_unknown" || fetchCalls != 1 {
		t.Fatalf("unknown draft state must fail closed: dec=%+v calls=%d err=%v", unknownDec, fetchCalls, err)
	}

	fetchErr = nil
	tr := true
	liveDraft = &tr
	draftDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventCIFailed, OccurredAt: now.Add(2 * time.Second),
	}, PRWatchSettings{}, true)
	if err != nil || draftDec.Kind != "drop" || draftDec.Reason != "draft_pr" {
		t.Fatalf("draft PR must drop: dec=%+v err=%v", draftDec, err)
	}

	readyDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventPRReady, OccurredAt: now.Add(3 * time.Second),
	}, PRWatchSettings{}, true)
	if err != nil || readyDec.Kind != "drop" || readyDec.Reason != "pr_ready_armed" {
		t.Fatalf("pr_ready should arm without waking: dec=%+v err=%v", readyDec, err)
	}

	fa := false
	liveDraft = &fa
	for i := 1; i <= PRWatchMaxCICycles; i++ {
		now = now.Add(time.Minute)
		dec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
			Event: PREventCIFailed, PRHeadSHA: "sha-1", OccurredAt: now,
		}, PRWatchSettings{}, true)
		if err != nil || dec.Kind != "wake" || dec.Next.CIRounds != i {
			t.Fatalf("CI cycle %d expected wake, got (%+v, %v)", i, dec, err)
		}
	}
	now = now.Add(time.Minute)
	capDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventCIFailed, PRHeadSHA: "sha-1", OccurredAt: now,
	}, PRWatchSettings{}, true)
	if err != nil || capDec.Kind != "pause" || capDec.Reason != string(PRPauseCIConflictCap) {
		t.Fatalf("4th CI cycle must pause with ci_conflict_cap: (%+v, %v)", capDec, err)
	}

	if _, err := ws.Resume(ctx, watch.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	for i := 1; i <= PRWatchMaxCommentWakes; i++ {
		now = now.Add(time.Minute)
		dec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
			Event: PREventComment, Actor: "alice", PRHeadSHA: "sha-1", OccurredAt: now,
		}, PRWatchSettings{}, true)
		if err != nil || dec.Kind != "wake" || dec.Next.CommentCount != i {
			t.Fatalf("comment wake %d expected wake, got (%+v, %v)", i, dec, err)
		}
	}
	now = now.Add(time.Minute)
	cCapDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventComment, Actor: "alice", PRHeadSHA: "sha-1", OccurredAt: now,
	}, PRWatchSettings{}, true)
	if err != nil || cCapDec.Kind != "pause" || cCapDec.Reason != string(PRPauseCommentCap) {
		t.Fatalf("11th comment wake must pause with comment_cap: (%+v, %v)", cCapDec, err)
	}

	if _, err := ws.Resume(ctx, watch.ID); err != nil {
		t.Fatalf("Resume(2): %v", err)
	}
	now = now.Add(time.Minute)
	takeoverDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventPRPushed, PRHeadSHA: "sha-human-2", OccurredAt: now,
	}, PRWatchSettings{}, true)
	if err != nil || takeoverDec.Kind != "pause" || takeoverDec.Reason != string(PRPauseHumanTakeover) || !takeoverDec.Next.HumanTakeover {
		t.Fatalf("unexpected headSha when !awaitingPush must trigger human_takeover: (%+v, %v)", takeoverDec, err)
	}
	persisted, err := ws.Get(ctx, watch.ID)
	if err != nil || persisted.Status != "paused" || !persisted.HumanTakeover || persisted.LastHeadSHA != "sha-human-2" {
		t.Fatalf("human_takeover not persisted cleanly: (%+v, %v)", persisted, err)
	}

	if _, err := ws.Resume(ctx, watch.ID); err != nil {
		t.Fatalf("Resume(3): %v", err)
	}
	callsBeforeStale := fetchCalls
	now = now.Add(PRWatchInactivityCutoff + time.Hour)
	staleDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventPRConflicted, OccurredAt: now,
	}, PRWatchSettings{}, true)
	if err != nil || staleDec.Kind != "drop" || staleDec.Reason != "inactive_cutoff" || fetchCalls != callsBeforeStale {
		t.Fatalf("3d stale watch must drop before gh api: dec=%+v calls=%d/%d err=%v", staleDec, fetchCalls, callsBeforeStale, err)
	}
}

func TestPRWatchRestartPersistenceAndConcurrentFetchSerialization(t *testing.T) {
	ctx := context.Background()
	db := openItemsTestDB(t)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	fa := false
	var blockMu sync.Mutex
	var blockFetch bool
	fetchStarted := make(chan struct{})
	releaseFetch := make(chan struct{})
	var startOnce sync.Once
	fetcher := PRStateFetcherFunc(func(_ context.Context, prRef string) (*LivePRInfo, error) {
		blockMu.Lock()
		shouldBlock := blockFetch
		blockMu.Unlock()
		if shouldBlock {
			startOnce.Do(func() { close(fetchStarted) })
			<-releaseFetch
		}
		canonical, repo, num, _ := ParsePRRef(prRef)
		return &LivePRInfo{Ref: canonical, Repo: repo, Number: num, State: "open", Draft: &fa, HeadSHA: "sha-1"}, nil
	})

	ws1 := NewPRWatchStore(db, fetcher, func() time.Time { return now })
	watch, err := ws1.Register(ctx, "bot-1", "", "org/repo#99", "", "sha-1")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	dec1, err := ws1.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventCIFailed, PRHeadSHA: "sha-1", OccurredAt: now.Add(time.Minute),
	}, PRWatchSettings{}, true)
	if err != nil || dec1.Kind != "wake" {
		t.Fatalf("initial ProcessEvent failed: (%+v, %v)", dec1, err)
	}

	wsRestarted := NewPRWatchStore(db, fetcher, func() time.Time { return now.Add(2 * time.Minute) })
	got, err := wsRestarted.Get(ctx, watch.ID)
	if err != nil {
		t.Fatalf("Get after restart: %v", err)
	}
	if !got.AwaitingPush || got.Draft == nil || *got.Draft || got.HumanAt.IsZero() || got.LastEventAt.IsZero() {
		t.Fatalf("runtime fields lost on restart: %+v", got)
	}

	blockMu.Lock()
	blockFetch = true
	blockMu.Unlock()

	var procErr error
	var procDec PRWatchDecision
	doneProc := make(chan struct{})
	go func() {
		defer close(doneProc)
		procDec, procErr = wsRestarted.ProcessEvent(ctx, watch.ID, PRWatchEvent{
			Event: PREventCIFailed, PRHeadSHA: "sha-1", OccurredAt: now.Add(2 * time.Minute),
		}, PRWatchSettings{}, true)
	}()

	<-fetchStarted
	setDone := make(chan struct{})
	go func() {
		defer close(setDone)
		wsRestarted.SetAwaitingPush(watch.ID, false)
	}()
	resumeDone := make(chan struct{})
	go func() {
		defer close(resumeDone)
		_, _ = wsRestarted.Resume(ctx, watch.ID)
	}()
	select {
	case <-setDone:
		t.Fatal("SetAwaitingPush must wait for in-flight ProcessEvent on the same watchID")
	case <-resumeDone:
		t.Fatal("Resume must wait for in-flight ProcessEvent on the same watchID")
	case <-time.After(30 * time.Millisecond):
	}
	close(releaseFetch)
	<-doneProc
	<-setDone
	<-resumeDone
	if procErr != nil || procDec.Kind != "wake" {
		t.Fatalf("concurrent ProcessEvent failed: (%+v, %v)", procDec, procErr)
	}
	afterConc, err := wsRestarted.Get(ctx, watch.ID)
	if err != nil || afterConc.AwaitingPush || afterConc.CIRounds != 0 {
		t.Fatalf("SetAwaitingPush/Resume must not be overwritten by in-flight ProcessEvent: (%+v, %v)", afterConc, err)
	}

	blockMu.Lock()
	blockFetch = false
	blockMu.Unlock()
	for i := 0; i < 4; i++ {
		if _, err := wsRestarted.ProcessEvent(ctx, watch.ID, PRWatchEvent{
			Event: PREventCIFailed, PRHeadSHA: "sha-1", OccurredAt: now.Add(time.Duration(i+3) * time.Minute),
		}, PRWatchSettings{}, true); err != nil {
			t.Fatalf("CI cycle %d: %v", i+1, err)
		}
	}
	wsRestarted2 := NewPRWatchStore(db, fetcher, func() time.Time { return now.Add(10 * time.Minute) })
	paused, err := wsRestarted2.Get(ctx, watch.ID)
	if err != nil || paused.Status != "paused" || paused.PausedReason != PRPauseCIConflictCap || paused.AwaitingPush {
		t.Fatalf("paused_reason not persisted cleanly across restart: (%+v, %v)", paused, err)
	}
	if _, err := wsRestarted2.Resume(ctx, watch.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	resumed, err := wsRestarted2.Get(ctx, watch.ID)
	if err != nil || resumed.Status != "watching" || resumed.PausedReason != "" || resumed.AwaitingPush {
		t.Fatalf("Resume did not clear paused_reason/awaiting_push: (%+v, %v)", resumed, err)
	}
}

func TestPRWatchUnknownEventDroppedAndOrcaBaselinesIntact(t *testing.T) {
	ctx := context.Background()
	db := openItemsTestDB(t)
	now := time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)

	fa := false
	fetchCalls := 0
	fetcher := PRStateFetcherFunc(func(_ context.Context, prRef string) (*LivePRInfo, error) {
		fetchCalls++
		canonical, repo, num, _ := ParsePRRef(prRef)
		return &LivePRInfo{Ref: canonical, Repo: repo, Number: num, State: "open", Draft: &fa, HeadSHA: "sha-1"}, nil
	})
	ws := NewPRWatchStore(db, fetcher, func() time.Time { return now })
	watch, err := ws.Register(ctx, "bot-1", "", "org/repo#77", "", "sha-1")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if dec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventCIFailed, PRHeadSHA: "sha-1", OccurredAt: now.Add(time.Minute),
	}, PRWatchSettings{}, true); err != nil || dec.Kind != "wake" || dec.Next.CIRounds != 1 {
		t.Fatalf("setup ci_failed: (%+v, %v)", dec, err)
	}
	callsBefore := fetchCalls
	unkDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PRWatchEventKind("unknown_garbage"), PRHeadSHA: "sha-1", OccurredAt: now.Add(2 * time.Minute),
	}, PRWatchSettings{}, true)
	if err != nil || unkDec.Kind != "drop" || unkDec.Reason != "unknown_event" || unkDec.Changed || fetchCalls != callsBefore {
		t.Fatalf("PW1 unknown event must drop upfront without gh api or state mutation: dec=%+v calls=%d/%d err=%v",
			unkDec, fetchCalls, callsBefore, err)
	}
	afterUnk, err := ws.Get(ctx, watch.ID)
	if err != nil || afterUnk.CIRounds != 1 || !afterUnk.AwaitingPush {
		t.Fatalf("PW1 unknown event must preserve CIRounds and AwaitingPush: (%+v, %v)", afterUnk, err)
	}

	directDec := EvaluatePRWatchEvent(afterUnk, PRWatchEvent{
		Event: PRWatchEventKind("bogus"), OccurredAt: now.Add(3 * time.Minute),
	}, &fa, PRWatchSettings{}, true, now.Add(3*time.Minute))
	if directDec.Kind != "drop" || directDec.Reason != "unknown_event" || directDec.Next.CIRounds != 1 {
		t.Fatalf("EvaluatePRWatchEvent unknown event must drop without resetting counters: %+v", directDec)
	}

	pushEmptyDec := EvaluatePRWatchEvent(afterUnk, PRWatchEvent{
		Event: PREventPRPushed, PRHeadSHA: "", OccurredAt: now.Add(4 * time.Minute),
	}, &fa, PRWatchSettings{}, true, now.Add(4*time.Minute))
	if pushEmptyDec.Kind != "drop" || pushEmptyDec.Reason != "bot_push_recorded" || pushEmptyDec.Next.LastHeadSHA != "" {
		t.Fatalf("PW2 Orca empty-SHA bot push contract broken: %+v", pushEmptyDec)
	}

	passDec, err := ws.ProcessEvent(ctx, watch.ID, PRWatchEvent{
		Event: PREventCIPassed, PRHeadSHA: "sha-1", OccurredAt: now.Add(5 * time.Minute),
	}, PRWatchSettings{}, true)
	if err != nil || passDec.Kind != "wake" || passDec.Next.CIRounds != 0 || passDec.Next.AwaitingPush {
		t.Fatalf("ci_passed must still wake and reset counters: (%+v, %v)", passDec, err)
	}
}
