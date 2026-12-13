package session

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

func TestBudgetManagerDefaultsAndGlobal256MiBCap(t *testing.T) {
	bm := NewDefaultBudgetManager()
	cfg := bm.Config()
	if cfg.PerTerminalScrollbackBytes != 4<<20 {
		t.Fatalf("PerTerminalScrollbackBytes = %d, want 4 MiB", cfg.PerTerminalScrollbackBytes)
	}
	if cfg.GlobalScrollbackBytes != 256<<20 {
		t.Fatalf("GlobalScrollbackBytes = %d, want 256 MiB", cfg.GlobalScrollbackBytes)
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

	if _, err := bm.Reserve("", 0); !errors.Is(err, ErrEmptySessionID) {
		t.Fatalf("Reserve empty ID err = %v, want ErrEmptySessionID", err)
	}

	for i := range 64 {
		id := fmt.Sprintf("sess-%d", i)
		req := 0
		if i == 0 {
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
	if snap.ActiveSessions != 64 || snap.ReservedScrollback != 256<<20 || snap.GlobalScrollbackLimit != 256<<20 {
		t.Fatalf("unexpected saturated snapshot: %+v", snap)
	}
	if bm.Remaining() != 0 {
		t.Fatalf("Remaining = %d, want 0", bm.Remaining())
	}

	if granted, err := bm.Reserve("sess-overflow", 0); !errors.Is(err, terminal.ErrBudgetExceeded) || granted != 0 {
		t.Fatalf("65th Reserve = (%d, %v), want (0, ErrBudgetExceeded)", granted, err)
	}

	bm.Release("sess-3")
	bm.Release("sess-3")
	if bm.Remaining() != 4<<20 {
		t.Fatalf("Remaining after Release = %d, want 4 MiB", bm.Remaining())
	}

	granted, err := bm.ReserveReplica("runner-1", "gui-mirror", 0)
	if err != nil || granted != 4<<20 {
		t.Fatalf("ReserveReplica = (%d, %v), want (4 MiB, nil)", granted, err)
	}
	if _, err := bm.ReserveReplica("runner-1", "gui-mirror-2", 0); !errors.Is(err, terminal.ErrBudgetExceeded) {
		t.Fatalf("second replica beyond 256 MiB err = %v, want ErrBudgetExceeded", err)
	}
	bm.ReleaseReplica("runner-1", "gui-mirror")

	for i := range 64 {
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
		if _, err := bm.Reserve("b", 4<<20); !errors.Is(err, terminal.ErrBudgetExceeded) {
			t.Fatalf("expected ErrBudgetExceeded, got %v", err)
		}
		if got := bm.ReservedFor("b"); got != 2<<20 {
			t.Fatalf("prior reservation corrupted: got %d, want 2 MiB", got)
		}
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
		if got, err := bm.Reserve("b", 4<<20); err != nil || got != 2<<20 {
			t.Fatalf("Reserve(b) clamped = (%d, %v), want (2 MiB, nil)", got, err)
		}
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
				PerTerminalScrollbackBytes: 12 << 20,
				InputQueueBytes:            8 << 20,
			},
		})
		if eff.PerTerminalScrollbackBytes != 4<<20 || eff.InputQueueBytes != 1<<20 || eff.ImageLimitBytes != -1 {
			t.Fatalf("unexpected EffectiveSpecBudget: %+v", eff)
		}
	})

	t.Run("max_per_terminal_and_protected_lru_touch", func(t *testing.T) {
		var evicted []string
		bm := NewBudgetManager(terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 4 << 20,
			GlobalScrollbackBytes:      32 << 20,
		},
			WithMaxPerTerminalScrollback(16<<20),
			WithOverflowPolicy(OverflowEvictLRU),
			WithEvictionProtection(func(id string) bool { return id == "active" }),
			WithEvictionHandler(func(id string, _ int) { evicted = append(evicted, id) }),
		)
		eff := bm.EffectiveSpecBudget(terminal.SessionLaunchSpec{
			Budget: terminal.BudgetConfig{PerTerminalScrollbackBytes: 16 << 20},
		})
		if eff.PerTerminalScrollbackBytes != 16<<20 {
			t.Fatalf("EffectiveSpecBudget(16 MiB) = %d, want 16 MiB", eff.PerTerminalScrollbackBytes)
		}
		if _, err := bm.Reserve("active", 16<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("bg-old", 8<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("bg-mid", 8<<20); err != nil {
			t.Fatal(err)
		}
		bm.Touch("bg-old")
		if got, err := bm.Reserve("new", 8<<20); err != nil || got != 8<<20 {
			t.Fatalf("Reserve(new) = (%d, %v), want (8 MiB, nil)", got, err)
		}
		if len(evicted) != 1 || evicted[0] != "bg-mid" {
			t.Fatalf("evicted = %v, want [bg-mid] (active protected, bg-old touched)", evicted)
		}
	})

	t.Run("isProtected callback does not hold BudgetManager mutex", func(t *testing.T) {
		var bm *BudgetManager
		called := false
		bm = NewBudgetManager(
			terminal.BudgetConfig{
				PerTerminalScrollbackBytes: 8 << 20,
				GlobalScrollbackBytes:      8 << 20,
			},
			WithOverflowPolicy(OverflowEvictLRU),
			WithEvictionProtection(func(_ string) bool {
				called = true
				_ = bm.Config()
				return false
			}),
		)
		if _, err := bm.Reserve("s1", 8<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("s2", 8<<20); err != nil {
			t.Fatalf("Reserve(s2): %v", err)
		}
		if !called {
			t.Fatal("expected isProtected callback to run")
		}
	})
}
