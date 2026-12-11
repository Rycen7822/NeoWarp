package session

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

func TestBudgetManagerDefaultsAndGlobal64MiBCap(t *testing.T) {
	bm := NewDefaultBudgetManager()
	cfg := bm.Config()
	if cfg.PerTerminalScrollbackBytes != 4<<20 {
		t.Fatalf("PerTerminalScrollbackBytes = %d, want 4 MiB", cfg.PerTerminalScrollbackBytes)
	}
	if cfg.GlobalScrollbackBytes != 64<<20 {
		t.Fatalf("GlobalScrollbackBytes = %d, want 64 MiB", cfg.GlobalScrollbackBytes)
	}
	if cfg.ImageLimitBytes >= 0 {
		t.Fatalf("ImageLimitBytes = %d, want < 0 (disabled by default)", cfg.ImageLimitBytes)
	}
	if cfg.InputQueueBytes != 1<<20 {
		t.Fatalf("InputQueueBytes = %d, want 1 MiB", cfg.InputQueueBytes)
	}
	if cfg.QueryQueueBytes != 64<<10 {
		t.Fatalf("QueryQueueBytes = %d, want 64 KiB", cfg.QueryQueueBytes)
	}

	// Empty session ID is rejected explicitly.
	if _, err := bm.Reserve("", 0); !errors.Is(err, ErrEmptySessionID) {
		t.Fatalf("Reserve empty ID err = %v, want ErrEmptySessionID", err)
	}

	// 16 sessions * 4 MiB == 64 MiB global cap.
	for i := range 16 {
		id := fmt.Sprintf("sess-%d", i)
		req := 0
		if i == 0 {
			// Oversized per-terminal request clamps to 4 MiB.
			req = 10 << 20
		}
		granted, err := bm.Reserve(id, req)
		if err != nil {
			t.Fatalf("Reserve(%s) unexpected error: %v", id, err)
		}
		if granted != 4<<20 {
			t.Fatalf("Reserve(%s) granted = %d, want 4 MiB", id, granted)
		}
	}

	snap := bm.Snapshot()
	if snap.ActiveSessions != 16 || snap.ReservedScrollback != 64<<20 || snap.GlobalScrollbackLimit != 64<<20 {
		t.Fatalf("unexpected saturated snapshot: %+v", snap)
	}
	if bm.Remaining() != 0 {
		t.Fatalf("Remaining = %d, want 0", bm.Remaining())
	}

	// 17th session must fail cleanly with ErrBudgetExceeded.
	if granted, err := bm.Reserve("sess-overflow", 0); !errors.Is(err, terminal.ErrBudgetExceeded) || granted != 0 {
		t.Fatalf("17th Reserve = (%d, %v), want (0, ErrBudgetExceeded)", granted, err)
	}

	// Releasing one session frees exactly 4 MiB; double Release is idempotent.
	bm.Release("sess-3")
	bm.Release("sess-3")
	if bm.Remaining() != 4<<20 {
		t.Fatalf("Remaining after Release = %d, want 4 MiB", bm.Remaining())
	}

	// Runner replica shares the same global 64 MiB cap.
	granted, err := bm.ReserveReplica("runner-1", "gui-mirror", 0)
	if err != nil || granted != 4<<20 {
		t.Fatalf("ReserveReplica = (%d, %v), want (4 MiB, nil)", granted, err)
	}
	if _, err := bm.ReserveReplica("runner-1", "gui-mirror-2", 0); !errors.Is(err, terminal.ErrBudgetExceeded) {
		t.Fatalf("second replica beyond 64 MiB err = %v, want ErrBudgetExceeded", err)
	}
	bm.ReleaseReplica("runner-1", "gui-mirror")

	// Release all remaining sessions and verify zero residual budget.
	for i := range 16 {
		bm.Release(fmt.Sprintf("sess-%d", i))
	}
	final := bm.Snapshot()
	if final.ActiveSessions != 0 || final.ReservedScrollback != 0 {
		t.Fatalf("residual budget after releasing all sessions: %+v", final)
	}
}

func TestBudgetManagerReserveUpdateAndOverflowPolicies(t *testing.T) {
	t.Run("re_reserve_update_preserves_prior_on_overflow", func(t *testing.T) {
		bm := NewBudgetManager(terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 4 << 20,
			GlobalScrollbackBytes:      6 << 20,
		})
		if _, err := bm.Reserve("a", 3<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("b", 2<<20); err != nil {
			t.Fatal(err)
		}
		// Increasing "b" from 2 MiB to 4 MiB would total 7 MiB > 6 MiB.
		if _, err := bm.Reserve("b", 4<<20); !errors.Is(err, terminal.ErrBudgetExceeded) {
			t.Fatalf("expected ErrBudgetExceeded, got %v", err)
		}
		if got := bm.ReservedFor("b"); got != 2<<20 {
			t.Fatalf("prior reservation corrupted: got %d, want 2 MiB", got)
		}
		// Increasing "b" to 3 MiB fits exactly (3 + 3 = 6 MiB).
		if got, err := bm.Reserve("b", 3<<20); err != nil || got != 3<<20 {
			t.Fatalf("Reserve(b, 3 MiB) = (%d, %v), want (3 MiB, nil)", got, err)
		}
	})

	t.Run("overflow_clamp", func(t *testing.T) {
		bm := NewBudgetManager(terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 4 << 20,
			GlobalScrollbackBytes:      6 << 20,
		}, WithOverflowPolicy(OverflowClamp))

		if got, err := bm.Reserve("a", 4<<20); err != nil || got != 4<<20 {
			t.Fatalf("Reserve(a) = (%d, %v)", got, err)
		}
		// Only 2 MiB remains -> clamped to 2 MiB instead of OOM.
		if got, err := bm.Reserve("b", 4<<20); err != nil || got != 2<<20 {
			t.Fatalf("Reserve(b) clamped = (%d, %v), want (2 MiB, nil)", got, err)
		}
		// Zero remaining -> explicit ErrBudgetExceeded.
		if got, err := bm.Reserve("c", 4<<20); !errors.Is(err, terminal.ErrBudgetExceeded) || got != 0 {
			t.Fatalf("Reserve(c) at zero headroom = (%d, %v), want (0, ErrBudgetExceeded)", got, err)
		}
	})

	t.Run("overflow_evict_lru", func(t *testing.T) {
		var evicted []string
		bm := NewBudgetManager(terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 4 << 20,
			GlobalScrollbackBytes:      8 << 20,
		}, WithOverflowPolicy(OverflowEvictLRU), WithEvictionHandler(func(id string, freed int) {
			evicted = append(evicted, fmt.Sprintf("%s:%d", id, freed))
		}))

		if _, err := bm.Reserve("oldest", 4<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("newer", 4<<20); err != nil {
			t.Fatal(err)
		}
		if got, err := bm.Reserve("newest", 4<<20); err != nil || got != 4<<20 {
			t.Fatalf("Reserve(newest) = (%d, %v), want (4 MiB, nil)", got, err)
		}
		if len(evicted) != 1 || evicted[0] != fmt.Sprintf("oldest:%d", 4<<20) {
			t.Fatalf("evicted = %v, want [oldest:%d]", evicted, 4<<20)
		}
		if bm.ReservedFor("oldest") != 0 || bm.ReservedFor("newer") != 4<<20 || bm.ReservedFor("newest") != 4<<20 {
			t.Fatalf("unexpected post-evict reservations: oldest=%d newer=%d newest=%d",
				bm.ReservedFor("oldest"), bm.ReservedFor("newer"), bm.ReservedFor("newest"))
		}
	})

	t.Run("zero_config_normalizes_image_limit_negative", func(t *testing.T) {
		bm := NewBudgetManager(terminal.BudgetConfig{})
		cfg := bm.Config()
		if cfg.ImageLimitBytes != -1 {
			t.Fatalf("ImageLimitBytes = %d, want -1", cfg.ImageLimitBytes)
		}
		eff := bm.EffectiveSpecBudget(terminal.SessionLaunchSpec{
			Budget: terminal.BudgetConfig{
				PerTerminalScrollbackBytes: 12 << 20, // above 4 MiB cap -> kept at 4 MiB
				InputQueueBytes:            8 << 20,  // above 1 MiB cap -> kept at 1 MiB
			},
		})
		if eff.PerTerminalScrollbackBytes != 4<<20 || eff.InputQueueBytes != 1<<20 || eff.ImageLimitBytes != -1 {
			t.Fatalf("unexpected EffectiveSpecBudget: %+v", eff)
		}
	})
}
