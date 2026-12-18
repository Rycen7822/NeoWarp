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
