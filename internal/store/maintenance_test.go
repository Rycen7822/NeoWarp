package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/store"
)

func TestMaintenanceCheckpointPruneAndIncrementalVacuum(t *testing.T) {
	ctx := context.Background()
	st := openRepoStore(t)
	seedGoalAndTasks(t, st, "g-maint", "t-maint")

	envFP := domain.EnvFingerprint{
		InterpreterPath:    "/usr/bin/python3",
		PackagesFreezeHash: "sha256:env",
	}
	if err := st.CreateResearchSpec(ctx, store.ResearchSpecRecord{
		SpecID:                "sp-maint",
		GoalID:                "g-maint",
		QuestionID:            "q-1",
		QuestionText:          "Q",
		HypothesisID:          "h-1",
		HypothesisStatement:   "H",
		ControlledVariable:    "lr",
		FalsificationCriteria: "loss>1",
		StopRule:              "1 run",
		SnapshotMode:          domain.SnapshotCleanWorktree,
		SnapshotRef:           "abc1234",
		Env:                   envFP,
	}); err != nil {
		t.Fatalf("CreateResearchSpec: %v", err)
	}
	if err := st.CreateResearchRun(ctx, store.ResearchRunRecord{
		RunID:       "run-maint",
		SpecID:      "sp-maint",
		TaskID:      "t-maint",
		Status:      domain.RunRunning,
		SnapshotRef: "abc1234",
		Env:         envFP,
	}); err != nil {
		t.Fatalf("CreateResearchRun: %v", err)
	}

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

	var metrics []store.MetricRecord
	for i := 0; i < 15; i++ {
		ts := baseTime.Add(time.Duration(i) * time.Hour)
		if i >= 11 {
			ts = cutoff.Add(time.Duration(i-10) * time.Hour)
		}
		metrics = append(metrics, store.MetricRecord{
			MetricSample: domain.MetricSample{
				RunID:      "run-maint",
				Name:       "loss",
				Step:       int64(i),
				Value:      1.0 / float64(i+1),
				Source:     domain.MetricSourceJSONL,
				RecordedAt: ts,
			},
		})
	}
	if _, err := st.RecordMetricsBatch(ctx, metrics); err != nil {
		t.Fatalf("RecordMetricsBatch: %v", err)
	}

	pruneRes, err := st.PruneRetention(ctx, store.PruneOptions{
		EventsBefore:  cutoff,
		MetricsBefore: cutoff,
		BatchSize:     5,
		VacuumPages:   16,
		RunVacuum:     true,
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
	if pruneRes.MetricsDeleted != 11 {
		t.Errorf("MetricsDeleted = %d, want 11", pruneRes.MetricsDeleted)
	}
	if pruneRes.MetricBatches != 3 {
		t.Errorf("MetricBatches = %d, want 3 (5+5+1)", pruneRes.MetricBatches)
	}
	if pruneRes.VacuumCalls != 1 {
		t.Errorf("VacuumCalls = %d, want 1", pruneRes.VacuumCalls)
	}

	remEvents, err := st.ReadEventsSince(ctx, 0, store.EventFilter{GoalID: "g-maint"})
	if err != nil || len(remEvents) != 3 {
		t.Fatalf("remaining events = %d (err=%v), want 3", len(remEvents), err)
	}
	remMetrics, err := st.ListMetrics(ctx, store.MetricFilter{RunID: "run-maint"})
	if err != nil || len(remMetrics) != 4 {
		t.Fatalf("remaining metrics = %d (err=%v), want 4", len(remMetrics), err)
	}

	cp, err := st.CheckpointTruncate(ctx)
	if err != nil {
		t.Fatalf("CheckpointTruncate: %v", err)
	}
	if cp.Busy != 0 {
		t.Errorf("CheckpointTruncate busy = %d, want 0", cp.Busy)
	}
}
