package items

import (
	"context"
	"errors"
	"testing"
	"time"
)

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
