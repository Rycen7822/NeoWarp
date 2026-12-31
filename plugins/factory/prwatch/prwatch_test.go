package prwatch

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "factory")
	st, err := store.Open(context.Background(), store.OpenOptions{DataDir: dir})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	err = st.InWriteTx(context.Background(), func(ctx context.Context, tx *store.WriteTx) error {
		_, execErr := tx.ExecContext(
			ctx,
			`INSERT INTO factories (id, name, status, issue_prefix, created_at_ms, updated_at_ms)
			 VALUES ('fac-1', 'Test Factory', 'active', 'TF', 1000, 1000)`,
		)
		return execErr
	})
	if err != nil {
		t.Fatalf("seed factory: %v", err)
	}
	return st
}

func TestJudgeIgnoresFetchFailuresWithoutCorruptingState(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	prev := WatchState{
		Seen: Seen{
			Head:   "abc123",
			Looked: true,
			Misses: 2,
			Needs:  Attention{Told: "ready_for_review:abc123", Head: "abc123"},
		},
		ConsecutiveFixPushes: 2,
		RetriesForHead:       1,
		BotApprovals:         []BotApproval{{ReviewID: "r1", Author: "bot", HeadSHA: "abc123"}},
	}

	v1 := Judge(prev, Snapshot{Read: ReadFound, FetchErr: errors.New("502 bad gateway")}, now, DefaultConfig())
	if !v1.FetchIgnored || v1.Outcome != "" {
		t.Fatalf("expected fetch error ignored, got %+v", v1)
	}
	if v1.Next.Seen.Misses != 2 || v1.Next.Seen.Head != "abc123" || v1.Next.ConsecutiveFixPushes != 2 {
		t.Fatalf("state mutated on FetchErr: %+v", v1.Next)
	}

	v2 := Judge(prev, Snapshot{Read: ReadFetchError, HeadSHA: "other"}, now, DefaultConfig())
	if !v2.FetchIgnored || v2.Next.Seen.Head != "abc123" || v2.Next.Seen.Misses != 2 {
		t.Fatalf("state mutated on ReadFetchError: %+v", v2)
	}
}

func TestJudgeNoChecksGraceAndCIFinishedDeduplication(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.Event = EventCIFinished

	snap := Snapshot{Read: ReadFound, HeadSHA: "sha-1", CI: CINone}
	v1 := Judge(WatchState{}, snap, t0, cfg)
	if v1.Outcome != "" {
		t.Fatalf("expected no outcome during NoChecksGrace, got %q", v1.Outcome)
	}
	v2 := Judge(v1.Next, snap, t0.Add(9*time.Minute), cfg)
	if v2.Outcome != "" {
		t.Fatalf("expected no outcome at 9m, got %q", v2.Outcome)
	}
	v3 := Judge(v2.Next, snap, t0.Add(10*time.Minute), cfg)
	if v3.Outcome == "" {
		t.Fatal("expected outcome after 10m NoChecksGrace")
	}
	v4 := Judge(v3.Next, snap, t0.Add(15*time.Minute), cfg)
	if v4.Outcome != "" {
		t.Fatalf("expected deduped empty outcome on repeat poll, got %q", v4.Outcome)
	}

	fail1 := Snapshot{Read: ReadFound, HeadSHA: "sha-2", CI: CIFailed, CIRun: "run-1"}
	vf1 := Judge(v4.Next, fail1, t0.Add(20*time.Minute), cfg)
	if vf1.Outcome == "" {
		t.Fatal("expected CI failed outcome")
	}
	vf2 := Judge(vf1.Next, fail1, t0.Add(21*time.Minute), cfg)
	if vf2.Outcome != "" {
		t.Fatalf("expected same failed CI run deduped, got %q", vf2.Outcome)
	}
	fail2 := Snapshot{Read: ReadFound, HeadSHA: "sha-2", CI: CIFailed, CIRun: "run-2"}
	vf3 := Judge(vf2.Next, fail2, t0.Add(22*time.Minute), cfg)
	if vf3.Outcome == "" {
		t.Fatal("expected new failed CI run to fire")
	}
}

func TestJudgeNeedsUserAttentionDeduplicationStuckAndReleaseGrace(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()

	readySnap := Snapshot{
		Read:    ReadFound,
		HeadSHA: "head-a",
		CI:      CIPassed,
		Facts: Facts{
			Review: ReviewRequired,
			Merge:  MergeMergeable,
		},
	}
	v1 := Judge(WatchState{}, readySnap, t0, cfg)
	if v1.Outcome == "" {
		t.Fatal("expected ready_for_review outcome on head-a")
	}
	v2 := Judge(v1.Next, readySnap, t0.Add(2*time.Minute), cfg)
	if v2.Outcome != "" {
		t.Fatalf("expected head-scoped attention deduplication, got %q", v2.Outcome)
	}

	readySnapB := readySnap
	readySnapB.HeadSHA = "head-b"
	v3 := Judge(v2.Next, readySnapB, t0.Add(5*time.Minute), cfg)
	if v3.Outcome == "" {
		t.Fatal("expected fresh attention outcome after new HeadSHA")
	}

	stuckSnap := Snapshot{
		Read:    ReadFound,
		HeadSHA: "head-c",
		CI:      CIFailed,
		Facts: Facts{
			Worker: Worker{Fixing: true, Busy: false},
		},
	}
	vs1 := Judge(WatchState{}, stuckSnap, t0, cfg)
	if vs1.Outcome != "" {
		t.Fatalf("expected no stuck alert at 0m, got %q", vs1.Outcome)
	}
	vs2 := Judge(vs1.Next, stuckSnap, t0.Add(29*time.Minute), cfg)
	if vs2.Outcome != "" {
		t.Fatalf("expected no stuck alert at 29m, got %q", vs2.Outcome)
	}
	vs3 := Judge(vs2.Next, stuckSnap, t0.Add(30*time.Minute), cfg)
	if vs3.Outcome == "" {
		t.Fatal("expected stuck alert at 30m StuckAfter")
	}
	vs4 := Judge(vs3.Next, stuckSnap, t0.Add(45*time.Minute), cfg)
	if vs4.Outcome != "" {
		t.Fatalf("expected stuck alert deduplicated for same head/problem, got %q", vs4.Outcome)
	}

	leftSnap := Snapshot{
		Read:    ReadFound,
		HeadSHA: "head-d",
		CI:      CIFailed,
		Facts:   Facts{Worker: Worker{Fixing: true}},
	}
	vl1 := Judge(WatchState{}, leftSnap, t0, cfg)
	leftSnap.Facts.Worker.Fixing = false
	vl2 := Judge(vl1.Next, leftSnap, t0.Add(1*time.Minute), cfg)
	if vl2.Outcome != "" {
		t.Fatalf("expected ReleaseGrace to suppress immediate left alert, got %q", vl2.Outcome)
	}
	vl3 := Judge(vl2.Next, leftSnap, t0.Add(10*time.Minute), cfg)
	if vl3.Outcome != "" {
		t.Fatalf("expected no left alert at 9m after leaving, got %q", vl3.Outcome)
	}
	vl4 := Judge(vl3.Next, leftSnap, t0.Add(11*time.Minute), cfg)
	if vl4.Outcome == "" {
		t.Fatal("expected left alert after 10m ReleaseGrace")
	}
}

func TestJudgeFiltersBotPlaceholderComments(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	placeholders := []Comment{
		{ID: "1", Author: "coderabbitai[bot]", IsBot: true, Body: "<!-- This is an auto-generated reply by CodeRabbit -->\nFull review triggered."},
		{ID: "2", Author: "robin[bot]", IsBot: true, Body: "Robin Review: in progress"},
		{ID: "3", Author: "agent[bot]", IsBot: true, Body: "CodeBot is reviewing your changes..."},
		{ID: "4", Author: "robin[bot]", IsBot: true, Body: "<!-- robin-notification --> status"},
		{ID: "5", Author: "user", Body: "   "},
	}
	snap := Snapshot{
		Read:     ReadFound,
		HeadSHA:  "head-1",
		CI:       CIPassed,
		Comments: placeholders,
		Facts: Facts{
			Review:       ReviewApproved,
			Merge:        MergeMergeable,
			OpenComments: true,
		},
	}
	v := Judge(WatchState{}, snap, t0, DefaultConfig())
	if len(v.ActionableComments) != 0 {
		t.Fatalf("expected all placeholder comments filtered, got %+v", v.ActionableComments)
	}
	if v.Outcome == "" {
		t.Fatal("expected PR ready_to_merge when only placeholder comments exist")
	}

	snap.Comments = append(placeholders, Comment{ID: "6", Author: "alice", Body: "Please handle nil store"})
	v2 := Judge(WatchState{}, snap, t0, DefaultConfig())
	if len(v2.ActionableComments) != 1 || v2.ActionableComments[0].ID != "6" {
		t.Fatalf("expected 1 real actionable comment, got %+v", v2.ActionableComments)
	}
	if v2.Outcome != "" {
		t.Fatalf("expected open real comment to block ready_to_merge, got %q", v2.Outcome)
	}
}

func TestJudgeBabySitHardCapsAndRevokeStaleBotApprovals(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.MaxAutoReviewTokens = 10_000
	cfg.MaxAutoReviewTurns = 4

	state := WatchState{
		Seen: Seen{Head: "sha-1", Looked: true},
		BotApprovals: []BotApproval{
			{ReviewID: "rev-1", Author: "neowarp-bot", HeadSHA: "sha-1"},
		},
	}

	for i := 0; i < 3; i++ {
		v := Judge(state, Snapshot{
			Read:           ReadFound,
			HeadSHA:        "sha-1",
			CI:             CIFailed,
			RetryAttempted: true,
		}, t0.Add(time.Duration(i)*time.Minute), cfg)
		state = v.Next
		if i < 2 && v.HeadRetryCapReached {
			t.Fatalf("unexpected head retry cap at attempt %d", i+1)
		}
		if i == 2 && (!v.HeadRetryCapReached || v.CanAutoFix) {
			t.Fatalf("expected max_retries_per_head=3 cap reached: %+v", v)
		}
	}

	vPush := Judge(state, Snapshot{
		Read:      ReadFound,
		HeadSHA:   "sha-2",
		CI:        CIPending,
		FixPushed: true,
		Reviews: []Review{
			{ReviewID: "rev-2", Author: "neowarp-bot", IsBot: true, State: ReviewApproved, TargetSHA: "sha-2"},
		},
	}, t0.Add(5*time.Minute), cfg)
	if len(vPush.RevokeBotApprovals) != 1 || vPush.RevokeBotApprovals[0].ReviewID != "rev-1" {
		t.Fatalf("expected stale bot approval rev-1 revoked on new push, got %+v", vPush.RevokeBotApprovals)
	}
	if len(vPush.Next.BotApprovals) != 1 || vPush.Next.BotApprovals[0].ReviewID != "rev-2" {
		t.Fatalf("expected current bot approval rev-2 retained, got %+v", vPush.Next.BotApprovals)
	}
	if vPush.Next.RetriesForHead != 0 {
		t.Fatalf("expected retries_for_head reset on head change, got %d", vPush.Next.RetriesForHead)
	}
	state = vPush.Next

	for i := 1; i < DefaultMaxFixPushes; i++ {
		v := Judge(state, Snapshot{
			Read:      ReadFound,
			HeadSHA:   "sha-2",
			CI:        CIPending,
			FixPushed: true,
		}, t0.Add(time.Duration(6+i)*time.Minute), cfg)
		state = v.Next
		if i == DefaultMaxFixPushes-1 && (!v.FixPushCapReached || v.CanAutoFix) {
			t.Fatalf("expected max_fix_pushes=5 cap reached: %+v", v)
		}
	}

	vRev := Judge(state, Snapshot{
		Read:                  ReadFound,
		HeadSHA:               "sha-2",
		CI:                    CIPassed,
		AutoReviewTokensDelta: 10_000,
		AutoReviewTurnsDelta:  1,
	}, t0.Add(20*time.Minute), cfg)
	if !vRev.AutoReviewCapReached || vRev.CanAutoReview {
		t.Fatalf("expected auto review token cap reached: %+v", vRev)
	}

	vTurn := Judge(WatchState{}, Snapshot{
		Read:                 ReadFound,
		HeadSHA:              "sha-3",
		CI:                   CIPassed,
		AutoReviewTurnsDelta: 4,
	}, t0.Add(25*time.Minute), cfg)
	if !vTurn.AutoReviewCapReached || vTurn.CanAutoReview {
		t.Fatalf("expected auto review turn cap reached: %+v", vTurn)
	}
}

func TestRepositoryPersistSyncAndFetchFailureSafety(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	repo := NewRepository(st)
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	saved, verdict, err := repo.Sync(ctx, "fac-1", "", "acme/neowarp", 42, Snapshot{
		Read:                           ReadFound,
		HeadSHA:                        "sha-100",
		CI:                             CIPassed,
		FixPushed:                      true,
		AutoReviewSpendDeltaMicroCents: 125_000,
		Facts: Facts{
			Review: ReviewRequired,
			Merge:  MergeMergeable,
		},
	}, t0, DefaultConfig())
	if err != nil {
		t.Fatalf("Sync #1: %v", err)
	}
	if verdict.Outcome == "" || saved.ConsecutiveFixPushes != 1 || saved.AutoReviewSpendMicroCents != 125_000 {
		t.Fatalf("unexpected sync result: rec=%+v verdict=%+v", saved, verdict)
	}

	got, err := repo.Get(ctx, "fac-1", "acme/neowarp", 42)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.HeadSHA != "sha-100" || got.State.Seen.Needs.Told != "ready_for_review:sha-100" {
		t.Fatalf("persisted state mismatch: %+v", got)
	}

	afterErr, vErr, err := repo.Sync(ctx, "fac-1", "", "acme/neowarp", 42, Snapshot{
		Read:     ReadFetchError,
		FetchErr: errors.New("network timeout"),
		HeadSHA:  "corrupted-sha",
	}, t0.Add(time.Minute), DefaultConfig())
	if err != nil {
		t.Fatalf("Sync fetch error: %v", err)
	}
	if !vErr.FetchIgnored || afterErr.HeadSHA != "sha-100" {
		t.Fatalf("fetch error corrupted watch: rec=%+v verdict=%+v", afterErr, vErr)
	}

	list, err := repo.List(ctx, "fac-1")
	if err != nil || len(list) != 1 {
		t.Fatalf("List: len=%d err=%v", len(list), err)
	}
	if err := repo.Delete(ctx, "fac-1", "acme/neowarp", 42); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := repo.Get(ctx, "fac-1", "acme/neowarp", 42); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
