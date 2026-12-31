package model

import (
	"regexp"
	"sync"
	"testing"
	"time"
)

func TestUnitsAndWeightedTokens(t *testing.T) {
	if UnitsPerUSD != 10_000_000 {
		t.Fatalf("UnitsPerUSD = %d, want 10000000", UnitsPerUSD)
	}
	if UnitsPerCent != 100_000 {
		t.Fatalf("UnitsPerCent = %d, want 100000", UnitsPerCent)
	}
	if got := WeightedTokens(1000, 500, 2000); got != 1700 {
		t.Fatalf("WeightedTokens = %d, want 1700", got)
	}
	if got := WeightedTokens(-10, -5, -100); got != 0 {
		t.Fatalf("WeightedTokens negative clamp = %d, want 0", got)
	}
}

func TestTightenSafetyPreset(t *testing.T) {
	cases := []struct {
		in   []SafetyPreset
		want SafetyPreset
	}{
		{nil, SafetyBalanced},
		{[]SafetyPreset{""}, SafetyBalanced},
		{[]SafetyPreset{SafetyPermissive}, SafetyPermissive},
		{[]SafetyPreset{SafetyPermissive, SafetyBalanced}, SafetyBalanced},
		{[]SafetyPreset{SafetyBalanced, SafetyPermissive}, SafetyBalanced},
		{[]SafetyPreset{SafetyPermissive, SafetyStrict}, SafetyStrict},
		{[]SafetyPreset{SafetyStrict, SafetyPermissive}, SafetyStrict},
		{[]SafetyPreset{SafetyPermissive, SafetyPreset("unknown")}, SafetyStrict},
	}
	for _, tc := range cases {
		if got := TightenSafetyPreset(tc.in...); got != tc.want {
			t.Fatalf("TightenSafetyPreset(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRiskLevelAndStageRunStatus(t *testing.T) {
	if !RiskL1.AllowsBotDecision() || !RiskL2.AllowsBotDecision() {
		t.Fatal("L1 and L2 must allow conditional bot decision")
	}
	if RiskL3.AllowsBotDecision() {
		t.Fatal("L3 must never allow bot decision")
	}
	if !StageRunRunning.ConsumesConcurrencySlot() || !StageRunPausing.ConsumesConcurrencySlot() {
		t.Fatal("running and pausing must consume concurrency slots")
	}
	if StageRunWaitingHuman.ConsumesConcurrencySlot() || StageRunWaitingGate.ConsumesConcurrencySlot() {
		t.Fatal("waiting_human and waiting_gate must not consume concurrency slots")
	}
	if !StageRunWaitingHuman.IsLive() || !StageRunSucceeded.IsTerminal() {
		t.Fatal("unexpected liveness/terminal classification")
	}
}

func TestNewUUIDv7MonotonicAndUnique(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	fixed := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	prev := ""
	for range 512 {
		id := NewUUIDv7At(fixed)
		if !re.MatchString(id) {
			t.Fatalf("invalid UUIDv7 %q", id)
		}
		if prev != "" && id <= prev {
			t.Fatalf("UUIDv7 not strictly monotonic: prev=%s cur=%s", prev, id)
		}
		prev = id
	}

	const workers = 4
	const perWorker = 500
	results := make(chan string, workers*perWorker)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perWorker {
				results <- NewUUIDv7()
			}
		}()
	}
	wg.Wait()
	close(results)

	seen := make(map[string]struct{}, workers*perWorker)
	for id := range results {
		if !re.MatchString(id) {
			t.Fatalf("invalid concurrent UUIDv7 %q", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate UUIDv7 %q", id)
		}
		seen[id] = struct{}{}
	}
}
