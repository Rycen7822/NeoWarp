package journal

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestUpsertItemRejectsStaleEpochAndOldEpochHeadCursorConsistent(t *testing.T) {
	ctx := context.Background()
	db := openJournalTestDB(t)
	now := time.Date(2026, 12, 18, 7, 0, 0, 0, time.UTC)
	st, err := NewStore(StoreOptions{Writer: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if err := st.CreateSession(ctx, Session{
		ID:           "s-epoch",
		WorkspaceDir: `D:\dev\NeoWarp`,
		ProviderKind: "codex",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	for i := 1; i <= 4; i++ {
		if err := st.UpsertItem(ctx, Item{
			SessionID:   "s-epoch",
			Epoch:       "ep-1",
			ItemID:      fmt.Sprintf("m-%d", i),
			Ordinal:     int64(i),
			Sequence:    int64(i),
			Kind:        ItemKindMessage,
			Role:        "user",
			PayloadJSON: fmt.Sprintf(`{"text":"m-%d"}`, i),
		}); err != nil {
			t.Fatalf("UpsertItem(ep-1, %d): %v", i, err)
		}
	}

	if _, err := db.ExecContext(ctx, `
		UPDATE chat_state SET epoch = 'ep-2', last_sequence = 2 WHERE session_id = 's-epoch'`,
	); err != nil {
		t.Fatalf("cut epoch: %v", err)
	}

	err = st.UpsertItem(ctx, Item{
		SessionID:   "s-epoch",
		Epoch:       "ep-1",
		ItemID:      "m-stale",
		Ordinal:     52,
		Sequence:    52,
		Kind:        ItemKindMessage,
		Role:        "assistant",
		PayloadJSON: `{"text":"late"}`,
	})
	if !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("stale-epoch UpsertItem err = %v, want ErrStaleEpoch", err)
	}
	state, err := st.GetState(ctx, "s-epoch")
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	if state.Epoch != "ep-2" || state.LastSequence != 2 {
		t.Fatalf("stale UpsertItem mutated chat_state: %+v", state)
	}

	oldPage, err := st.ReadHistoryPage(ctx, "s-epoch", HistoryPageRequest{
		Epoch: "ep-1",
		Limit: 2,
	})
	if err != nil {
		t.Fatalf("ReadHistoryPage(ep-1): %v", err)
	}
	if oldPage.Epoch != "ep-1" || oldPage.HeadCursor.Epoch != "ep-1" || oldPage.HeadCursor.Sequence != 4 {
		t.Fatalf("old-epoch HeadCursor = %+v (pageEpoch=%q), want ep-1@4", oldPage.HeadCursor, oldPage.Epoch)
	}
}

func TestUpsertItemFlushesCoalescerBeforeLifecycleAndApprovalRows(t *testing.T) {
	ctx := context.Background()
	db := openJournalTestDB(t)
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	st, err := NewStore(StoreOptions{Writer: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.CreateSession(ctx, Session{
		ID:           "s-flush",
		WorkspaceDir: `D:\dev\NeoWarp`,
		ProviderKind: "codex",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	var events []string
	var pendingItemID string
	coalescer := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window:   time.Hour,
		Schedule: func(_ time.Duration, _ func()) func() { return func() {} },
		Emit: func(key string, snap DeltaSnapshot) bool {
			page, perr := st.ReadHistoryPage(ctx, "s-flush", HistoryPageRequest{})
			if perr != nil {
				t.Errorf("ReadHistoryPage inside Emit: %v", perr)
				return false
			}
			for _, it := range page.Items {
				if pendingItemID != "" && it.ItemID == pendingItemID {
					t.Errorf("lifecycle/approval item %q already committed before buffered delta flushed", it.ItemID)
				}
			}
			events = append(events, fmt.Sprintf("flush:%s=%s", key, snap.Text))
			return true
		},
	})
	defer coalescer.Close()

	st.SetBeforeUpsertHook(func(sessionID string) {
		if sessionID == "s-flush" {
			coalescer.FlushAll()
		}
	})

	if !coalescer.Append("asst-1", "buffered-prefix") {
		t.Fatal("coalescer.Append 1 failed")
	}
	pendingItemID = "asst-1"
	if err := st.UpsertItem(ctx, Item{
		SessionID:      "s-flush",
		Epoch:          "ep-1",
		ItemID:         "asst-1",
		Ordinal:        1,
		Sequence:       1,
		Kind:           ItemKindMessage,
		Role:           "assistant",
		LifecycleState: "running",
		PayloadJSON:    `{"text":"buffered-prefix"}`,
	}); err != nil {
		t.Fatalf("UpsertItem(running): %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("running streaming upsert must not flush coalescer, got %v", events)
	}

	pendingItemID = "appr-1"
	if err := st.UpsertItem(ctx, Item{
		SessionID:      "s-flush",
		Epoch:          "ep-1",
		ItemID:         "appr-1",
		Ordinal:        2,
		Sequence:       2,
		Kind:           ItemKindApproval,
		Role:           "system",
		LifecycleState: "pending",
		PayloadJSON:    `{"tool":"bash"}`,
	}); err != nil {
		t.Fatalf("UpsertItem(approval): %v", err)
	}
	if len(events) != 1 || events[0] != "flush:asst-1=buffered-prefix" {
		t.Fatalf("approval upsert did not flush buffered delta first: %v", events)
	}

	if !coalescer.Append("asst-1", "-tail") {
		t.Fatal("coalescer.Append 2 failed")
	}
	pendingItemID = "status-done"
	if err := st.UpsertItem(ctx, Item{
		SessionID:      "s-flush",
		Epoch:          "ep-1",
		ItemID:         "status-done",
		Ordinal:        3,
		Sequence:       3,
		Kind:           ItemKindStatus,
		Role:           "system",
		LifecycleState: "completed",
		PayloadJSON:    `{"text":"done"}`,
	}); err != nil {
		t.Fatalf("UpsertItem(status): %v", err)
	}
	if len(events) != 2 || events[1] != "flush:asst-1=buffered-prefix-tail" {
		t.Fatalf("status lifecycle upsert did not flush buffered delta first: %v", events)
	}
}

func TestUpsertItemPreservesOrdinalSequenceIncrementsRevisionAndTieBreaks(t *testing.T) {
	ctx := context.Background()
	db := openJournalTestDB(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	st, err := NewStore(StoreOptions{Writer: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.CreateSession(ctx, Session{
		ID:           "s-ord",
		WorkspaceDir: `D:\dev\NeoWarp`,
		ProviderKind: "codex",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if err := st.UpsertItem(ctx, Item{
		SessionID: "s-ord", Epoch: "ep-1", ItemID: "it-a", Ordinal: 1, Sequence: 1,
		Kind: ItemKindApproval, Role: "system", LifecycleState: "pending", PayloadJSON: `{"status":"pending"}`,
	}); err != nil {
		t.Fatalf("insert it-a: %v", err)
	}
	now = now.Add(5 * time.Second)
	if err := st.UpsertItem(ctx, Item{
		SessionID: "s-ord", Epoch: "ep-1", ItemID: "it-b", Ordinal: 2, Sequence: 2,
		Kind: ItemKindMessage, Role: "assistant", LifecycleState: "completed", PayloadJSON: `{"text":"mid"}`,
	}); err != nil {
		t.Fatalf("insert it-b: %v", err)
	}
	now = now.Add(5 * time.Second)
	if err := st.UpsertItem(ctx, Item{
		SessionID: "s-ord", Epoch: "ep-1", ItemID: "it-a", Ordinal: 99, Sequence: 99,
		Kind: ItemKindApproval, Role: "system", LifecycleState: "answered", PayloadJSON: `{"status":"answered"}`,
	}); err != nil {
		t.Fatalf("update it-a: %v", err)
	}

	page, err := st.ReadHistoryPage(ctx, "s-ord", HistoryPageRequest{})
	if err != nil {
		t.Fatalf("ReadHistoryPage: %v", err)
	}
	if len(page.Items) != 2 || page.Items[0].ItemID != "it-a" || page.Items[1].ItemID != "it-b" {
		t.Fatalf("updated item teleported out of order: %+v", page.Items)
	}
	a := page.Items[0]
	if a.Ordinal != 1 || a.Sequence != 1 || a.Revision != 2 || a.LifecycleState != "answered" ||
		!a.CreatedAt.Equal(time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)) || !a.UpdatedAt.Equal(now) {
		t.Fatalf("unexpected updated item metadata: %+v", a)
	}

	for _, id := range []string{"tie-b", "tie-a"} {
		if err := st.UpsertItem(ctx, Item{
			SessionID: "s-ord", Epoch: "ep-1", ItemID: id, Ordinal: 5, Sequence: 5,
			Kind: ItemKindMessage, Role: "assistant", LifecycleState: "completed", PayloadJSON: `{"text":"` + id + `"}`,
		}); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	tiePage, err := st.ReadHistoryPage(ctx, "s-ord", HistoryPageRequest{Limit: 2})
	if err != nil {
		t.Fatalf("ReadHistoryPage(tie): %v", err)
	}
	if len(tiePage.Items) != 2 || tiePage.Items[0].ItemID != "tie-a" || tiePage.Items[1].ItemID != "tie-b" {
		t.Fatalf("tie-breaker mismatch: %+v", tiePage.Items)
	}
}
