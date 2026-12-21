package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/store"
)

func TestMaintenanceCheckpointPruneAndIncrementalVacuum(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	seedGoalAndTasks(t, st, "g-maint", "t-maint")

	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cutoff := baseTime.Add(10 * 24 * time.Hour)
	largePad := strings.Repeat("x", 2048)

	for i := 0; i < 15; i++ {
		ts := baseTime.Add(time.Duration(i) * 24 * time.Hour)
		if i >= 12 {
			ts = cutoff.Add(time.Duration(i-11) * time.Hour)
		} else {
			ts = baseTime.Add(time.Duration(i) * time.Hour)
		}
		if _, _, err := st.AppendEvent(ctx, store.Event{
			Source:        "maint-src",
			SourceSeq:     int64(i),
			SchemaVersion: 1,
			EventType:     "log.chunk",
			GoalID:        "g-maint",
			TaskID:        "t-maint",
			PayloadJSON:   fmt.Sprintf(`{"pad":%q}`, largePad),
			Redacted:      true,
			CreatedAt:     ts,
		}); err != nil {
			t.Fatalf("AppendEvent(%d): %v", i, err)
		}
	}

	pruneRes, err := st.PruneRetention(ctx, store.PruneOptions{
		EventsBefore: cutoff,
		BatchSize:    5,
		VacuumPages:  16,
		RunVacuum:    true,
	})
	if err != nil {
		t.Fatalf("PruneRetention: %v", err)
	}
	if pruneRes.EventsDeleted != 12 {
		t.Errorf("EventsDeleted = %d, want 12", pruneRes.EventsDeleted)
	}
	if pruneRes.EventBatches != 3 {
		t.Errorf("EventBatches = %d, want 3 (5+5+2)", pruneRes.EventBatches)
	}
	if pruneRes.VacuumCalls != 1 {
		t.Errorf("VacuumCalls = %d, want 1", pruneRes.VacuumCalls)
	}

	remEvents, err := st.ReadEventsSince(ctx, 0, store.EventFilter{GoalID: "g-maint"})
	if err != nil || len(remEvents) != 3 {
		t.Fatalf("remaining events = %d (err=%v), want 3", len(remEvents), err)
	}

	cp, err := st.CheckpointTruncate(ctx)
	if err != nil {
		t.Fatalf("CheckpointTruncate: %v", err)
	}
	if cp.Busy != 0 {
		t.Errorf("CheckpointTruncate busy = %d, want 0", cp.Busy)
	}
}
