package kit

import (
	"fmt"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/egoist/mygo/ui"
)

func TestToastHostBoundedQueueDismissJumpAndZeroIdleTimers(t *testing.T) {
	tok := sampleCampbellTokens()
	tok.Locale = config.LocaleEN

	host := NewToastHost(ToastHostConfig{DefaultTTL: 0})
	defer host.Close()

	if host.HasActiveTimer() {
		t.Fatal("fresh ToastHost must have zero active timers")
	}
	if got := host.Visible(); len(got) != 0 {
		t.Fatalf("fresh ToastHost visible = %d, want 0", len(got))
	}

	var jumpedTo string
	tt := ui.NewTester(func() {
		ToastHostView(ToastHostProps{
			Tokens:    tok,
			Host:      host,
			OnJumpTab: func(tabID string) { jumpedTo = tabID },
		})
	}, 800, 600)
	defer tt.Close()

	tt.Frame()
	assertReactiveClean(t, tt)
	if tt.HasText(tok.T(i18n.KeyKitToastDismiss)) {
		t.Fatal("empty ToastHost must render no toast controls")
	}

	id1 := host.Push(ToastItem{Title: "First", Message: "m1", Tone: ToastInfo})
	_ = host.Push(ToastItem{Title: "Second", Message: "m2", Tone: ToastSuccess, TargetTabID: "tab-42"})
	_ = host.Push(ToastItem{Title: "Third", Message: "m3", Tone: ToastWarning})
	id4 := host.Push(ToastItem{Title: "Fourth", Message: "m4", Tone: ToastError})

	vis := host.Visible()
	if len(vis) != MaxVisibleToasts {
		t.Fatalf("visible count = %d, want %d", len(vis), MaxVisibleToasts)
	}
	if vis[0].Title != "Second" || vis[2].ID != id4 {
		t.Fatalf("expected newest 3 toasts [Second, Third, Fourth], got %+v", vis)
	}
	if host.Dismiss(id1) {
		t.Fatal("evicted toast id1 should not dismiss")
	}

	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("Second") || !tt.HasText("Fourth") || tt.HasText("First") {
		t.Fatal("ToastHostView did not render bounded newest 3 toasts")
	}

	jumpLabel := tok.T(i18n.KeyKitToastJumpToTab)
	if _, ok := tt.Find(jumpLabel); !ok {
		t.Fatal("expected jump-to-tab button on toast with TargetTabID")
	}
	if err := tt.Click(jumpLabel); err != nil {
		t.Fatalf("click jump button: %v", err)
	}
	tt.Frame()
	if jumpedTo != "tab-42" {
		t.Fatalf("jumpedTo = %q, want %q", jumpedTo, "tab-42")
	}

	for _, it := range host.Visible() {
		if !host.Dismiss(it.ID) {
			t.Fatalf("Dismiss(%q) returned false", it.ID)
		}
	}
	tt.Frame()
	assertReactiveClean(t, tt)
	if len(host.Visible()) != 0 || host.HasActiveTimer() {
		t.Fatalf("expected empty queue and zero timers, got visible=%d timer=%v",
			len(host.Visible()), host.HasActiveTimer())
	}
}

func TestToastHostBoundedAutoExpiryStopsTimerWhenEmpty(t *testing.T) {
	host := NewToastHost(ToastHostConfig{DefaultTTL: 40 * time.Millisecond})
	defer host.Close()

	if host.HasActiveTimer() {
		t.Fatal("idle ToastHost must not arm timer before Push")
	}
	host.Push(ToastItem{Title: "Transient", Message: "auto clear"})
	if !host.HasActiveTimer() {
		t.Fatal("expected one-shot expiry timer while expiring toast is active")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(host.Visible()) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(host.Visible()) != 0 {
		t.Fatalf("expected toast to expire, still visible: %+v", host.Visible())
	}
	if host.HasActiveTimer() {
		t.Fatal("expected one-shot timer cleared when queue became empty")
	}
}

func TestStatusPillStoreDedupeBoundsAndRender(t *testing.T) {
	tok := sampleCampbellTokens()
	tok.Locale = config.LocaleEN

	store := NewStatusPillStore()
	if !store.Empty() || store.Len() != 0 {
		t.Fatal("fresh StatusPillStore must be empty")
	}

	pill := StatusPill{Scope: "ws-1", Key: "build", Label: "Building", Tone: "info", Priority: 10}
	if !store.SetPill(pill) {
		t.Fatal("first SetPill should report changed=true")
	}
	revAfterFirst := store.Rev().Peek()

	if !store.MatchesPill(pill) {
		t.Fatal("MatchesPill should return true for identical pill")
	}
	if store.SetPill(pill) {
		t.Fatal("identical SetPill must short-circuit and return false")
	}
	if store.Rev().Peek() != revAfterFirst {
		t.Fatalf("identical SetPill bumped rev %d -> %d", revAfterFirst, store.Rev().Peek())
	}

	prog := StatusProgress{Scope: "ws-1", Key: "build", Value: 0.42, Label: "Tests"}
	if !store.SetProgress(prog) {
		t.Fatal("first SetProgress should return true")
	}
	revAfterProg := store.Rev().Peek()
	if !store.MatchesProgress(prog) || store.SetProgress(prog) {
		t.Fatal("identical SetProgress must short-circuit")
	}
	if store.Rev().Peek() != revAfterProg {
		t.Fatalf("identical SetProgress bumped rev %d -> %d", revAfterProg, store.Rev().Peek())
	}

	if store.Len() != 1 {
		t.Fatalf("store.Len() = %d, want 1", store.Len())
	}

	tt := ui.NewTester(func() {
		StatusPillStrip(StatusPillStripProps{
			Tokens: tok,
			Store:  store,
		})
	}, 400, 200)
	defer tt.Close()
	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("Building") || !tt.HasText("Tests · 42%") {
		t.Fatal("StatusPillStrip missing expected pill or progress text")
	}

	if !store.SetPill(StatusPill{Scope: "ws-1", Key: "build", Label: ""}) {
		t.Fatal("clearing pill should report changed=true")
	}
	if !store.SetProgress(StatusProgress{Scope: "ws-1", Key: "build", Value: -1}) {
		t.Fatal("clearing progress should report changed=true")
	}
	if !store.Empty() {
		t.Fatalf("expected store empty after clearing both, len=%d", store.Len())
	}

	for i := 0; i < MaxStatusPillEntries+50; i++ {
		store.SetPill(StatusPill{
			Scope:    "global",
			Key:      fmt.Sprintf("k-%04d", i),
			Label:    fmt.Sprintf("Item %d", i),
			Priority: i % 5,
		})
	}
	if store.Len() != MaxStatusPillEntries {
		t.Fatalf("store.Len() = %d, want capped %d", store.Len(), MaxStatusPillEntries)
	}
}
