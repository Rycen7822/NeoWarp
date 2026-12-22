package items

import (
	"context"
	"errors"
	"sync"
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
