package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

func openJournalTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA synchronous=OFF;", "PRAGMA foreign_keys=ON;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	return db
}

func TestStoreReceiptsOutlineTailAndSingleTxPagination(t *testing.T) {
	ctx := context.Background()
	db := openJournalTestDB(t)
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	st, err := NewStore(StoreOptions{Writer: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if err := st.CreateSession(ctx, Session{
		ID:           "s-1",
		WorkspaceDir: `D:\dev\NeoWarp`,
		ProviderKind: "codex",
		Title:        "Main",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	rec := CommandReceipt{
		OperationID: "op-1",
		CallerKey:   "client-a",
		SessionID:   "s-1",
		Method:      "chat.send",
		Fingerprint: "fp-1",
		Status:      "accepted",
		ResultJSON:  `{"seq":1}`,
	}
	saved, created, err := st.RecordCommandReceipt(ctx, rec)
	if err != nil || !created || saved.ResultJSON != rec.ResultJSON {
		t.Fatalf("RecordCommandReceipt(1): (%+v, %v, %v)", saved, created, err)
	}
	replayed, created, err := st.RecordCommandReceipt(ctx, rec)
	if err != nil || created || replayed.ResultJSON != rec.ResultJSON {
		t.Fatalf("RecordCommandReceipt(replay): (%+v, %v, %v)", replayed, created, err)
	}
	conflict := rec
	conflict.Fingerprint = "fp-different"
	if _, _, err := st.RecordCommandReceipt(ctx, conflict); !errors.Is(err, ErrReceiptConflict) {
		t.Fatalf("expected ErrReceiptConflict, got %v", err)
	}

	if err := st.WriteOutlineCache(ctx, OutlineCache{
		SessionID:      "s-1",
		Epoch:          "ep-1",
		SourceSequence: 5,
		SourceRevision: 2,
		BudgetBytes:    4096,
		OutlineJSON:    `[{"id":"it-1"}]`,
	}); err != nil {
		t.Fatalf("WriteOutlineCache: %v", err)
	}
	oc, err := st.ReadOutlineCache(ctx, "s-1", "ep-1")
	if err != nil || oc.SourceSequence != 5 || oc.OutlineJSON != `[{"id":"it-1"}]` {
		t.Fatalf("ReadOutlineCache: (%+v, %v)", oc, err)
	}

	items := []Item{
		{
			SessionID: "s-1", Epoch: "ep-1", ItemID: "turn-1", Ordinal: 1, Sequence: 1,
			Kind: ItemKindTurn, LifecycleState: "completed", PayloadJSON: `{}`,
		},
		{
			SessionID: "s-1", Epoch: "ep-1", ItemID: "sub-1", Ordinal: 2, Sequence: 2,
			Kind: ItemKindMessage, Role: "assistant", ProducerAgentID: "worker-a",
			ProducerParentRef: "grp-1", LifecycleState: "completed", PayloadJSON: `{"t":"a"}`,
		},
		{
			SessionID: "s-1", Epoch: "ep-1", ItemID: "sub-2", Ordinal: 3, Sequence: 3,
			Kind: ItemKindMessage, Role: "assistant", ProducerAgentID: "worker-a",
			ProducerParentRef: "grp-1", LifecycleState: "completed", PayloadJSON: `{"t":"b"}`,
		},
		{
			SessionID: "s-1", Epoch: "ep-1", ItemID: "seq4-a", Ordinal: 4, Sequence: 4,
			Kind: ItemKindMessage, Role: "assistant", LifecycleState: "completed", PayloadJSON: `{"t":"c"}`,
		},
		{
			SessionID: "s-1", Epoch: "ep-1", ItemID: "seq4-b", Ordinal: 5, Sequence: 4,
			Kind: ItemKindToolCall, LifecycleState: "completed", PayloadJSON: `{"t":"d"}`,
		},
		{
			SessionID: "s-1", Epoch: "ep-1", ItemID: "turn-2", Ordinal: 6, Sequence: 5,
			Kind: ItemKindTurn, LifecycleState: "running", PayloadJSON: `{}`,
		},
	}
	for _, it := range items {
		if err := st.UpsertItem(ctx, it); err != nil {
			t.Fatalf("UpsertItem(%s): %v", it.ItemID, err)
		}
	}

	page1, err := st.ReadHistoryPage(ctx, "s-1", HistoryPageRequest{Limit: 3})
	if err != nil {
		t.Fatalf("ReadHistoryPage(1): %v", err)
	}
	if page1.HeadCursor.Sequence != 5 || !page1.HasMoreBefore || len(page1.Items) != 3 {
		t.Fatalf("unexpected page1: cursor=%+v hasMore=%v len=%d", page1.HeadCursor, page1.HasMoreBefore, len(page1.Items))
	}
	if page1.Items[0].ItemID != "seq4-a" || page1.Items[1].ItemID != "seq4-b" || page1.Items[2].ItemID != "turn-2" {
		t.Fatalf("page1 split sequence 4: %+v", page1.Items)
	}
	if page1.LatestTurn == nil || page1.LatestTurn.ItemID != "turn-2" {
		t.Fatalf("unexpected LatestTurn: %+v", page1.LatestTurn)
	}
	if len(page1.SubagentRoster) != 1 || page1.SubagentRoster[0].AgentID != "worker-a" {
		t.Fatalf("unexpected SubagentRoster: %+v", page1.SubagentRoster)
	}

	page2, err := st.ReadHistoryPage(ctx, "s-1", HistoryPageRequest{
		BeforeSequence: page1.BeforeSequence,
		Limit:          1,
	})
	if err != nil {
		t.Fatalf("ReadHistoryPage(2): %v", err)
	}
	if len(page2.Items) != 2 || page2.Items[0].ItemID != "sub-1" || page2.Items[1].ItemID != "sub-2" {
		t.Fatalf("expected whole subagent group [sub-1, sub-2], got %+v", page2.Items)
	}
	if !page2.HasMoreBefore || page2.BeforeSequence != 2 {
		t.Fatalf("unexpected page2 cursor: hasMore=%v before=%d", page2.HasMoreBefore, page2.BeforeSequence)
	}

	if err := st.AppendTextTail(ctx, TextTail{
		SessionID: "s-1", Epoch: "ep-1", ItemID: "seq4-a", Seq: 1, DeltaText: "hello", TurnItemID: "turn-2",
	}); err != nil {
		t.Fatalf("AppendTextTail: %v", err)
	}
	if err := st.DeleteItem(ctx, "s-1", "ep-1", "seq4-a", 2, 6); err != nil {
		t.Fatalf("DeleteItem: %v", err)
	}
	tails, err := st.ReadTextTail(ctx, "s-1", "ep-1", "seq4-a")
	if err != nil || len(tails) != 0 {
		t.Fatalf("expected tail cleared on delete, got (%+v, %v)", tails, err)
	}
}

func TestDeltaCoalescerBarrierUTF8TruncationAndEviction(t *testing.T) {
	var scheduled []func()
	var emitted []string
	blockEvict := false
	c := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window:           60 * time.Millisecond,
		MaxRetainedBytes: 64,
		MaxTotalBytes:    128,
		MaxStreams:       2,
		Schedule: func(_ time.Duration, fn func()) func() {
			scheduled = append(scheduled, fn)
			return func() {}
		},
		Emit: func(key string, snap DeltaSnapshot) bool {
			emitted = append(emitted, fmt.Sprintf("%s=%s", key, snap.Text))
			return true
		},
		OnEvict: func(key string, snap DeltaSnapshot) bool {
			if blockEvict {
				return false
			}
			emitted = append(emitted, fmt.Sprintf("evict:%s=%s", key, snap.Text))
			return true
		},
	})
	defer c.Close()

	if !c.Append("k1", "你") || !c.Append("k1", "好") {
		t.Fatal("append k1 failed")
	}
	if len(scheduled) != 1 || len(emitted) != 0 {
		t.Fatalf("expected 1 coalesced timer and 0 immediate emits, got timers=%d emits=%d", len(scheduled), len(emitted))
	}
	if !c.FlushAll() {
		t.Fatal("FlushAll failed")
	}
	if len(emitted) != 1 || emitted[0] != "k1=你好" {
		t.Fatalf("unexpected barrier flush emits: %v", emitted)
	}

	bigUTF8 := strings.Repeat("汉", 40)
	if !c.Append("k2", bigUTF8) {
		t.Fatal("append k2 failed")
	}
	snap, ok := c.Snapshot("k2")
	if !ok || !snap.Truncated || len(snap.Text) > 64 || !utf8.ValidString(snap.Text) {
		t.Fatalf("invalid UTF-8 bounded snapshot: ok=%v trunc=%v len=%d valid=%v", ok, snap.Truncated, len(snap.Text), utf8.ValidString(snap.Text))
	}
	if !strings.HasSuffix(snap.Text, StreamTruncationMarker) {
		t.Fatalf("expected truncation marker suffix, got %q", snap.Text)
	}

	if !c.Append("k1", "!") {
		t.Fatal("append dirty k1 failed")
	}
	blockEvict = true
	if c.Append("k3", "overflow") {
		t.Fatal("expected backpressure refusal when oldest stream cannot evict")
	}
	blockEvict = false
	if !c.Append("k3", "admitted") {
		t.Fatal("expected k3 admission after evicting k1")
	}
	if _, exists := c.Snapshot("k1"); exists {
		t.Fatal("expected evicted k1 removed")
	}

	c.FlushAll()
	emittedBefore := len(emitted)
	timerCountBefore := len(scheduled)
	if !c.Append("k3", "-a") {
		t.Fatal("append k3 -a failed")
	}
	staleTimer := scheduled[timerCountBefore]
	c.FlushAll()
	if !c.Append("k3", "-b") {
		t.Fatal("append k3 -b failed")
	}
	emittedAfterSyncFlush := len(emitted)
	staleTimer()
	if len(emitted) != emittedAfterSyncFlush || emittedBefore == emittedAfterSyncFlush {
		t.Fatalf("stale timer callback must not fire or cancel newer schedule: before=%d after=%d now=%d",
			emittedBefore, emittedAfterSyncFlush, len(emitted))
	}
}

func TestTextAppendEncoderDecoderAndResyncMismatch(t *testing.T) {
	caps := TextAppendCaps{TextAppend: true, ToolOutputAppend: true}
	enc := NewTextAppendEncoder(caps)
	dec := NewTextAppendDecoder(caps)

	snap := WireEvent{
		Type:        WireEventSnapshot,
		Epoch:       "ep-1",
		TurnRunning: true,
		Items: []WireItem{
			{ItemID: "msg-1", Kind: ItemKindMessage, Role: "assistant", TurnItemID: "t-1", Text: "Hello"},
			{ItemID: "tool-1", Kind: ItemKindToolCall, TurnItemID: "t-1", LifecycleState: "running", OutputHead: "line1\n"},
		},
	}
	wSnap := enc.Encode(snap)
	dSnap, err := dec.Decode(wSnap)
	if err != nil || dSnap.Items[0].Text != "Hello" || dSnap.Items[1].OutputHead != "line1\n" {
		t.Fatalf("snapshot decode failed: (%+v, %v)", dSnap, err)
	}

	batch := WireEvent{
		Type:  WireEventBatch,
		Epoch: "ep-1",
		Items: []WireItem{
			{ItemID: "msg-1", Kind: ItemKindMessage, Role: "assistant", TurnItemID: "t-1", Text: "Hello world"},
			{ItemID: "tool-1", Kind: ItemKindToolCall, TurnItemID: "t-1", LifecycleState: "running", OutputHead: "line1\nline2\n"},
		},
	}
	wBatch := enc.Encode(batch)
	if wBatch.Items[0].Text != "" || wBatch.Items[0].TextAppend == nil ||
		wBatch.Items[0].TextAppend.From != 5 || wBatch.Items[0].TextAppend.Text != " world" {
		t.Fatalf("expected compressed reply append, got %+v", wBatch.Items[0])
	}
	if wBatch.Items[1].OutputHead != "" || wBatch.Items[1].TextAppend == nil ||
		wBatch.Items[1].TextAppend.From != 6 || wBatch.Items[1].TextAppend.Text != "line2\n" {
		t.Fatalf("expected compressed toolOutputAppend, got %+v", wBatch.Items[1])
	}
	dBatch, err := dec.Decode(wBatch)
	if err != nil || dBatch.Items[0].Text != "Hello world" || dBatch.Items[1].OutputHead != "line1\nline2\n" {
		t.Fatalf("batch decode mismatch: (%+v, %v)", dBatch, err)
	}

	bad := WireEvent{
		Type:  WireEventBatch,
		Epoch: "ep-1",
		Items: []WireItem{
			{
				ItemID:     "msg-1",
				Kind:       ItemKindMessage,
				Role:       "assistant",
				TextAppend: &TextAppend{From: 999, Text: "desync"},
			},
		},
	}
	if _, err := dec.Decode(bad); !errors.Is(err, ErrTextAppendMismatch) {
		t.Fatalf("expected ErrTextAppendMismatch, got %v", err)
	}

	for i := 0; i < MaxTextAppendBases+2; i++ {
		id := fmt.Sprintf("lru-%d", i)
		ev := WireEvent{
			Type:  WireEventBatch,
			Epoch: "ep-1",
			Items: []WireItem{{ItemID: id, Kind: ItemKindMessage, Role: "assistant", Text: "a"}},
		}
		if _, err := dec.Decode(enc.Encode(ev)); err != nil {
			t.Fatalf("LRU prime %s: %v", id, err)
		}
	}
	evictedUpdate := WireEvent{
		Type:  WireEventBatch,
		Epoch: "ep-1",
		Items: []WireItem{{ItemID: "lru-0", Kind: ItemKindMessage, Role: "assistant", Text: "ab"}},
	}
	wireEvicted := enc.Encode(evictedUpdate)
	if wireEvicted.Items[0].TextAppend != nil || wireEvicted.Items[0].Text != "ab" {
		t.Fatalf("expected evicted LRU slot to send full text, got %+v", wireEvicted.Items[0])
	}
}

func TestDeltaCoalescerConcurrentFlushOrderAndPrefixContinuity(t *testing.T) {
	var mu sync.Mutex
	var lastObs int
	var orderViolated bool
	blockEmit := make(chan struct{})
	firstEmitStarted := make(chan struct{})
	var once sync.Once

	c := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window:           time.Hour,
		MaxRetainedBytes: 128,
		MaxTotalBytes:    256,
		Schedule: func(_ time.Duration, _ func()) func() {
			return func() {}
		},
		Emit: func(key string, snap DeltaSnapshot) bool {
			if key == "race" {
				once.Do(func() {
					close(firstEmitStarted)
					<-blockEmit
				})
				mu.Lock()
				if snap.ObservedBytes < lastObs {
					orderViolated = true
				}
				lastObs = snap.ObservedBytes
				mu.Unlock()
			}
			return true
		},
	})
	defer c.Close()

	c.Append("race", "part1-")
	done1 := make(chan bool, 1)
	go func() {
		done1 <- c.Flush("race")
	}()
	<-firstEmitStarted

	c.Append("race", "part2-longer")
	done2 := make(chan bool, 1)
	go func() {
		done2 <- c.FlushAll()
	}()
	time.Sleep(15 * time.Millisecond)
	close(blockEmit)
	if !<-done1 || !<-done2 {
		t.Fatal("concurrent Flush/FlushAll failed")
	}
	mu.Lock()
	violated := orderViolated
	finalObs := lastObs
	mu.Unlock()
	if violated || finalObs != len("part1-part2-longer") {
		t.Fatalf("out-of-order emission: violated=%v finalObs=%d", violated, finalObs)
	}

	var pfxEmits []DeltaSnapshot
	c2 := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window:           time.Hour,
		MaxRetainedBytes: 64,
		MaxTotalBytes:    10,
		Schedule: func(_ time.Duration, _ func()) func() {
			return func() {}
		},
		Emit: func(_ string, snap DeltaSnapshot) bool {
			pfxEmits = append(pfxEmits, snap)
			return true
		},
	})
	defer c2.Close()

	if !c2.Append("s1", "0123456789") {
		t.Fatal("initial append failed")
	}
	if !c2.Flush("s1") {
		t.Fatal("initial flush failed")
	}
	if !c2.Append("s1", "overflow-ignored") {
		t.Fatal("overflow append failed")
	}
	snap, ok := c2.Snapshot("s1")
	if !ok || snap.Text != "0123456789" || !snap.Truncated {
		t.Fatalf("availTotal=0 mutated prefix: %+v ok=%v", snap, ok)
	}
	if !c2.Flush("s1") {
		t.Fatal("second flush failed")
	}
	caps := TextAppendCaps{TextAppend: true}
	enc := NewTextAppendEncoder(caps)
	dec := NewTextAppendDecoder(caps)
	ev0 := enc.Encode(WireEvent{
		Type:        WireEventBatch,
		Epoch:       "ep-1",
		TurnRunning: true,
		Items:       []WireItem{{ItemID: "m1", Kind: ItemKindMessage, Role: "assistant", Text: pfxEmits[0].Text}},
	})
	if _, err := dec.Decode(ev0); err != nil {
		t.Fatalf("decode ev0: %v", err)
	}
	ev1 := enc.Encode(WireEvent{
		Type:        WireEventBatch,
		Epoch:       "ep-1",
		TurnRunning: true,
		Items:       []WireItem{{ItemID: "m1", Kind: ItemKindMessage, Role: "assistant", Text: pfxEmits[1].Text}},
	})
	if ev1.Items[0].TextAppend != nil || ev1.Items[0].Text != "0123456789" {
		t.Fatalf("expected zero-length append skipped with full text, got %+v", ev1.Items[0])
	}
	if _, err := dec.Decode(ev1); err != nil {
		t.Fatalf("decode ev1: %v", err)
	}
	ev2 := enc.Encode(WireEvent{
		Type:        WireEventBatch,
		Epoch:       "ep-1",
		TurnRunning: true,
		Items:       []WireItem{{ItemID: "m1", Kind: ItemKindMessage, Role: "assistant", Text: "0123456789+"}},
	})
	if ev2.Items[0].TextAppend == nil || ev2.Items[0].TextAppend.From != 10 || ev2.Items[0].TextAppend.Text != "+" {
		t.Fatalf("expected prefix continuity TextAppend on growth, got %+v", ev2.Items[0])
	}
	dec2, err := dec.Decode(ev2)
	if err != nil || dec2.Items[0].Text != "0123456789+" {
		t.Fatalf("decode ev2: (%+v, %v)", dec2, err)
	}

	c3 := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window:           time.Hour,
		MaxRetainedBytes: 12,
		MaxTotalBytes:    12,
		Schedule:         func(_ time.Duration, _ func()) func() { return func() {} },
	})
	defer c3.Close()
	c3.Append("s2", "abcdef")
	c3.Append("s2", "ghijklmnop")
	s3, ok := c3.Snapshot("s2")
	if !ok || !s3.Truncated || s3.Text != "abcdefghijkl" {
		t.Fatalf("small-limit truncate altered prefix: %+v ok=%v", s3, ok)
	}
}

func TestDeltaCoalescerCloseDrainsEmitAndSameKeyDoubleEvict(t *testing.T) {
	emitEntered := make(chan struct{})
	emitRelease := make(chan struct{})
	var closed atomic.Bool
	var afterClose atomic.Int32

	c := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window:           time.Hour,
		MaxRetainedBytes: 64,
		MaxTotalBytes:    128,
		MaxStreams:       2,
		Schedule:         func(_ time.Duration, _ func()) func() { return func() {} },
		Emit: func(_ string, _ DeltaSnapshot) bool {
			close(emitEntered)
			<-emitRelease
			if closed.Load() {
				afterClose.Add(1)
			}
			return true
		},
	})
	if !c.Append("k1", "hello") {
		t.Fatal("append k1 failed")
	}
	flushDone := make(chan bool, 1)
	go func() { flushDone <- c.Flush("k1") }()
	<-emitEntered

	closeDone := make(chan struct{})
	go func() {
		c.Close()
		closed.Store(true)
		close(closeDone)
	}()

	select {
	case <-closeDone:
		close(emitRelease)
		<-flushDone
		t.Fatal("Close returned while Emit was still in flight")
	case <-time.After(40 * time.Millisecond):
		close(emitRelease)
	}
	<-closeDone
	<-flushDone
	if afterClose.Load() != 0 {
		t.Fatalf("observed %d emit completions after Close()", afterClose.Load())
	}

	evictEntered := make(chan struct{})
	evictRelease := make(chan struct{})
	var evictCalls atomic.Int32
	c2 := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window:           time.Hour,
		MaxRetainedBytes: 64,
		MaxTotalBytes:    128,
		MaxStreams:       2,
		Schedule:         func(_ time.Duration, _ func()) func() { return func() {} },
		OnEvict: func(_ string, _ DeltaSnapshot) bool {
			if evictCalls.Add(1) == 1 {
				close(evictEntered)
				<-evictRelease
			}
			return true
		},
	})
	defer c2.Close()

	if !c2.Append("k1", "one") || !c2.Append("k2", "two") {
		t.Fatal("prime k1/k2 failed")
	}
	done1 := make(chan bool, 1)
	go func() { done1 <- c2.Append("k3", "a") }()
	<-evictEntered

	done2 := make(chan bool, 1)
	go func() { done2 <- c2.Append("k3", "b") }()
	time.Sleep(20 * time.Millisecond)
	close(evictRelease)

	if !<-done1 || !<-done2 {
		t.Fatal("concurrent same-key Append failed")
	}
	if evictCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 eviction for concurrent same-key Append, got %d", evictCalls.Load())
	}
	if _, ok := c2.Snapshot("k2"); !ok {
		t.Fatal("k2 was over-evicted by concurrent same-key Append")
	}
	snap, ok := c2.Snapshot("k3")
	if !ok || len(snap.Text) != 2 {
		t.Fatalf("expected merged k3 snapshot of len 2, got (%+v, %v)", snap, ok)
	}
}

func TestReadHistoryPagePopulatesLatestTurnBeyondPageLimit(t *testing.T) {
	ctx := context.Background()
	db := openJournalTestDB(t)
	st, err := NewStore(StoreOptions{Writer: db, Reader: db})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.CreateSession(ctx, Session{
		ID: "s-long-turn", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_ = st.UpsertItem(ctx, Item{
		SessionID: "s-long-turn", Epoch: "ep-1", ItemID: "u-1", Ordinal: 1, Sequence: 1,
		TurnItemID: "t-1", Kind: ItemKindMessage, Role: "user", LifecycleState: "completed", PayloadJSON: `{"text":"go"}`,
	})
	_ = st.UpsertItem(ctx, Item{
		SessionID: "s-long-turn", Epoch: "ep-1", ItemID: "t-1", Ordinal: 2, Sequence: 2,
		TurnItemID: "t-1", Kind: ItemKindTurn, LifecycleState: "running", PayloadJSON: `{"turnID":"t-1","outcome":"running"}`,
	})
	for i := 3; i <= 82; i++ {
		_ = st.UpsertItem(ctx, Item{
			SessionID: "s-long-turn", Epoch: "ep-1", ItemID: fmt.Sprintf("tool-%d", i), Ordinal: int64(i), Sequence: int64(i),
			TurnItemID: "t-1", Kind: ItemKindToolCall, Role: "tool", LifecycleState: "completed", PayloadJSON: `{"tool_name":"read"}`,
		})
	}
	_ = st.UpsertItem(ctx, Item{
		SessionID: "s-long-turn", Epoch: "ep-1", ItemID: "t-1", Ordinal: 83, Sequence: 83,
		TurnItemID: "t-1", Kind: ItemKindTurn, LifecycleState: "completed", PayloadJSON: `{"turnID":"t-1","outcome":"completed"}`,
	})

	page, err := st.ReadHistoryPage(ctx, "s-long-turn", HistoryPageRequest{Limit: 75})
	if err != nil {
		t.Fatalf("ReadHistoryPage: %v", err)
	}
	if page.LatestTurn == nil || page.LatestTurn.ItemID != "t-1" || page.LatestTurn.LifecycleState != "completed" {
		t.Fatalf("expected settled LatestTurn beyond page limit, got %+v", page.LatestTurn)
	}
}

func TestDeltaCoalescerFlushAllWaitsAfterForget(t *testing.T) {
	inEmit := make(chan struct{})
	releaseEmit := make(chan struct{})
	var mu sync.Mutex
	var order []string

	c := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window: time.Hour,
		Emit: func(key string, snap DeltaSnapshot) bool {
			close(inEmit)
			<-releaseEmit
			mu.Lock()
			order = append(order, key+":"+snap.Text)
			mu.Unlock()
			return true
		},
	})
	defer c.Close()

	c.Append("t1", "running")
	flush1 := make(chan struct{})
	go func() {
		defer close(flush1)
		c.FlushAll()
	}()
	<-inEmit

	c.Forget("t1")
	flush2 := make(chan struct{})
	go func() {
		defer close(flush2)
		c.FlushAll()
	}()

	select {
	case <-flush2:
		t.Fatal("FlushAll returned before in-flight Emit finished after Forget")
	case <-time.After(60 * time.Millisecond):
	}
	close(releaseEmit)
	<-flush1
	<-flush2

	mu.Lock()
	defer mu.Unlock()
	if len(order) != 1 || order[0] != "t1:running" {
		t.Fatalf("unexpected emit order: %v", order)
	}
}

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

func TestDeltaCoalescerLeadingEdgeFirstFlushAndBurstWindow(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	var delays []time.Duration
	var pending []func()
	var emitted []string

	c := NewDeltaCoalescer(DeltaCoalescerOptions{
		Window: 28 * time.Millisecond,
		Now:    func() time.Time { return now },
		Schedule: func(d time.Duration, fn func()) func() {
			delays = append(delays, d)
			pending = append(pending, fn)
			return func() {}
		},
		Emit: func(key string, snap DeltaSnapshot) bool {
			emitted = append(emitted, key+"="+snap.Text)
			return true
		},
	})
	defer c.Close()

	if DefaultCoalesceWindow < 24*time.Millisecond || DefaultCoalesceWindow > 32*time.Millisecond {
		t.Fatalf("DefaultCoalesceWindow = %v, want 24ms..32ms", DefaultCoalesceWindow)
	}

	if !c.Append("k1", "first") {
		t.Fatal("Append first failed")
	}
	if len(delays) != 1 || delays[0] != 0 {
		t.Fatalf("idle stream first delta delay = %v, want 0", delays)
	}
	pending[0]()
	if len(emitted) != 1 || emitted[0] != "k1=first" {
		t.Fatalf("first flush emits = %v", emitted)
	}

	now = now.Add(5 * time.Millisecond)
	if !c.Append("k1", " second") || !c.Append("k1", " third") {
		t.Fatal("burst appends failed")
	}
	if len(delays) != 2 || delays[1] != 23*time.Millisecond {
		t.Fatalf("burst coalescing delay = %v, want 23ms", delays)
	}
	pending[1]()
	if len(emitted) != 2 || emitted[1] != "k1=first second third" {
		t.Fatalf("burst flush emits = %v", emitted)
	}

	now = now.Add(40 * time.Millisecond)
	if !c.Append("k1", " idle-again") {
		t.Fatal("post-idle append failed")
	}
	if len(delays) != 3 || delays[2] != 0 {
		t.Fatalf("post-idle leading edge delay = %v, want 0", delays)
	}
}

func TestUpsertItemsBatchOutputBlobGzipAndSubagentUnionDedup(t *testing.T) {
	ctx := context.Background()
	db := openJournalTestDB(t)
	st, err := NewStore(StoreOptions{Writer: db, Reader: db})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.CreateSession(ctx, Session{
		ID: "s-batch", WorkspaceDir: t.TempDir(), ProviderKind: "codex",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	bigText := strings.Repeat("line output payload 0123456789\n", 1500)
	compressed := CompressOutputBlob(bigText)
	if len(compressed) == 0 || len(compressed) >= len(bigText)/2 {
		t.Fatalf("expected strong gzip compression, raw=%d compressed=%d", len(bigText), len(compressed))
	}

	batch := []Item{
		{
			SessionID: "s-batch", Epoch: "ep-1", ItemID: "sub-both", Ordinal: 1, Sequence: 1,
			Kind: ItemKindMessage, Role: "assistant", ProducerAgentID: "w1", ProducerParentRef: "p1",
			LifecycleState: "completed", PayloadJSON: `{"text":"both"}`,
		},
		{
			SessionID: "s-batch", Epoch: "ep-1", ItemID: "sub-parent-only", Ordinal: 2, Sequence: 2,
			Kind: ItemKindToolCall, Role: "tool", ProducerParentRef: "p2",
			LifecycleState: "completed", PayloadJSON: `{"tool_name":"read","output":"preview"}`,
			OutputBlob: compressed,
		},
		{
			SessionID: "s-batch", Epoch: "ep-1", ItemID: "t-1", Ordinal: 3, Sequence: 3,
			Kind: ItemKindTurn, LifecycleState: "completed", PayloadJSON: `{"outcome":"completed"}`,
		},
	}
	if err := st.UpsertItems(ctx, batch); err != nil {
		t.Fatalf("UpsertItems: %v", err)
	}

	gotBlob, err := st.ReadItemOutputBlob(ctx, "s-batch", "ep-1", "sub-parent-only")
	if err != nil || string(gotBlob) != bigText {
		t.Fatalf("ReadItemOutputBlob mismatch: err=%v len=%d want=%d", err, len(gotBlob), len(bigText))
	}

	page, err := st.ReadHistoryPage(ctx, "s-batch", HistoryPageRequest{Limit: 10})
	if err != nil {
		t.Fatalf("ReadHistoryPage: %v", err)
	}
	if page.HeadCursor.Sequence != 3 || len(page.Items) != 3 {
		t.Fatalf("unexpected page after UpsertItems: cursor=%+v items=%d", page.HeadCursor, len(page.Items))
	}
	if len(page.SubagentRoster) != 1 || page.SubagentRoster[0].AgentID != "w1" || page.SubagentRoster[0].ParentRef != "p1" {
		t.Fatalf("unexpected UNION ALL subagent roster: %+v", page.SubagentRoster)
	}
	if len(page.Items[1].OutputBlob) != 0 {
		t.Fatalf("ReadHistoryPage must omit raw output_blob bytes from wire page, got %d bytes", len(page.Items[1].OutputBlob))
	}
}

func TestReadHistoryPageReturnsFullSessionUserOutlineOnInitialLoadOnly(t *testing.T) {
	db := openJournalTestDB(t)
	st, err := NewStore(StoreOptions{Writer: db, Reader: db})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	ctx := context.Background()
	if err := st.CreateSession(ctx, Session{
		ID: "s-outline", WorkspaceDir: "/repo", ProviderKind: "acp",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	var batch []Item
	seq := int64(0)
	longText := strings.Repeat("甲", maxOutlinePreviewRunes+30)
	for i := 1; i <= 12; i++ {
		seq++
		txt := fmt.Sprintf("Prompt %d", i)
		if i == 1 {
			txt = longText
		}
		batch = append(batch, Item{
			SessionID: "s-outline", Epoch: "ep-1", ItemID: fmt.Sprintf("u-%d", i),
			Ordinal: seq, Sequence: seq, TurnItemID: fmt.Sprintf("t-%d", i),
			Kind: ItemKindMessage, Role: "user", LifecycleState: "completed",
			PayloadJSON: fmt.Sprintf(`{"text":%q}`, txt),
			CreatedAt:   time.Date(2026, 12, 29, 2, i, 0, 0, time.UTC),
		})
		seq++
		batch = append(batch, Item{
			SessionID: "s-outline", Epoch: "ep-1", ItemID: fmt.Sprintf("tc-%d", i),
			Ordinal: seq, Sequence: seq, TurnItemID: fmt.Sprintf("t-%d", i),
			Kind: ItemKindToolCall, Role: "tool", LifecycleState: "completed",
			PayloadJSON: `{"tool_name":"read_file"}`,
		})
		seq++
		batch = append(batch, Item{
			SessionID: "s-outline", Epoch: "ep-1", ItemID: fmt.Sprintf("a-%d", i),
			Ordinal: seq, Sequence: seq, TurnItemID: fmt.Sprintf("t-%d", i),
			Kind: ItemKindMessage, Role: "assistant", LifecycleState: "completed",
			PayloadJSON: fmt.Sprintf(`{"text":"Reply %d"}`, i),
		})
	}
	seq++
	batch = append(batch, Item{
		SessionID: "s-outline", Epoch: "ep-1", ItemID: "sub-u-1",
		Ordinal: seq, Sequence: seq, Kind: ItemKindMessage, Role: "user",
		ProducerAgentID: "worker-1", LifecycleState: "completed",
		PayloadJSON: `{"text":"subagent internal prompt"}`,
	})
	if err := st.UpsertItems(ctx, batch); err != nil {
		t.Fatalf("UpsertItems: %v", err)
	}

	page1, err := st.ReadHistoryPage(ctx, "s-outline", HistoryPageRequest{Limit: 6})
	if err != nil {
		t.Fatalf("ReadHistoryPage(1): %v", err)
	}
	if !page1.HasMoreBefore || len(page1.Items) > 6 {
		t.Fatalf("expected bounded initial window: hasMore=%v items=%d", page1.HasMoreBefore, len(page1.Items))
	}
	if len(page1.Outline) != 12 {
		t.Fatalf("initial Outline len = %d, want 12 (all root user messages): %+v", len(page1.Outline), page1.Outline)
	}
	if page1.Outline[0].ItemID != "u-1" || page1.Outline[11].ItemID != "u-12" {
		t.Fatalf("Outline bounds = [%s .. %s], want [u-1 .. u-12]", page1.Outline[0].ItemID, page1.Outline[11].ItemID)
	}
	if utf8.RuneCountInString(page1.Outline[0].Text) != maxOutlinePreviewRunes {
		t.Fatalf("Outline preview rune len = %d, want %d", utf8.RuneCountInString(page1.Outline[0].Text), maxOutlinePreviewRunes)
	}
	if page1.Outline[0].CreatedAt.IsZero() {
		t.Fatal("expected Outline[0].CreatedAt populated")
	}

	page2, err := st.ReadHistoryPage(ctx, "s-outline", HistoryPageRequest{
		BeforeSequence: page1.BeforeSequence, Limit: 6,
	})
	if err != nil {
		t.Fatalf("ReadHistoryPage(2): %v", err)
	}
	if len(page2.Outline) != 0 {
		t.Fatalf("older page must omit Outline, got %d entries", len(page2.Outline))
	}
}

func TestReadHistoryPageOutlineCacheHitAndInvalidation(t *testing.T) {
	ctx := context.Background()
	db := openJournalTestDB(t)
	st, err := NewStore(StoreOptions{Writer: db})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.CreateSession(ctx, Session{
		ID: "s-oc", WorkspaceDir: "/repo", ProviderKind: "codex",
	}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := st.UpsertItems(ctx, []Item{
		{
			SessionID: "s-oc", Epoch: "ep-1", ItemID: "u-1", Ordinal: 1, Sequence: 1,
			Kind: ItemKindMessage, Role: "user", LifecycleState: "completed",
			PayloadJSON: `{"text":"First prompt"}`,
		},
		{
			SessionID: "s-oc", Epoch: "ep-1", ItemID: "a-1", Ordinal: 2, Sequence: 2,
			Kind: ItemKindMessage, Role: "assistant", LifecycleState: "completed",
			PayloadJSON: `{"text":"First reply"}`,
		},
	}); err != nil {
		t.Fatalf("UpsertItems: %v", err)
	}

	page1, err := st.ReadHistoryPage(ctx, "s-oc", HistoryPageRequest{Limit: 10})
	if err != nil || len(page1.Outline) != 1 || page1.Outline[0].Text != "First prompt" {
		t.Fatalf("cold ReadHistoryPage outline = (%+v, %v)", page1.Outline, err)
	}
	cached, err := st.ReadOutlineCache(ctx, "s-oc", "ep-1")
	if err != nil || cached.SourceSequence != 1 || cached.SourceRevision != 1 {
		t.Fatalf("expected populated chat_outline_cache, got (%+v, %v)", cached, err)
	}

	if err := st.UpsertItem(ctx, Item{
		SessionID: "s-oc", Epoch: "ep-1", ItemID: "a-2", Ordinal: 3, Sequence: 3,
		Kind: ItemKindMessage, Role: "assistant", LifecycleState: "completed",
		PayloadJSON: `{"text":"Second assistant chunk"}`,
	}); err != nil {
		t.Fatalf("UpsertItem assistant: %v", err)
	}
	if _, err := st.ReadOutlineCache(ctx, "s-oc", "ep-1"); err != nil {
		t.Fatalf("assistant upsert must not invalidate outline cache: %v", err)
	}
	page2, err := st.ReadHistoryPage(ctx, "s-oc", HistoryPageRequest{Limit: 10})
	if err != nil || len(page2.Outline) != 1 || page2.Outline[0].ItemID != "u-1" {
		t.Fatalf("cached ReadHistoryPage outline = (%+v, %v)", page2.Outline, err)
	}

	if err := st.UpsertItem(ctx, Item{
		SessionID: "s-oc", Epoch: "ep-1", ItemID: "u-2", Ordinal: 4, Sequence: 4,
		Kind: ItemKindMessage, Role: "user", LifecycleState: "completed",
		PayloadJSON: `{"text":"Second prompt"}`,
	}); err != nil {
		t.Fatalf("UpsertItem user: %v", err)
	}
	if _, err := st.ReadOutlineCache(ctx, "s-oc", "ep-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user upsert must invalidate outline cache, got err=%v", err)
	}
	page3, err := st.ReadHistoryPage(ctx, "s-oc", HistoryPageRequest{Limit: 10})
	if err != nil || len(page3.Outline) != 2 || page3.Outline[1].Text != "Second prompt" {
		t.Fatalf("refreshed ReadHistoryPage outline = (%+v, %v)", page3.Outline, err)
	}

	if err := st.DeleteItem(ctx, "s-oc", "ep-1", "u-2", 2, 5); err != nil {
		t.Fatalf("DeleteItem: %v", err)
	}
	page4, err := st.ReadHistoryPage(ctx, "s-oc", HistoryPageRequest{Limit: 10})
	if err != nil || len(page4.Outline) != 1 || page4.Outline[0].ItemID != "u-1" {
		t.Fatalf("post-delete ReadHistoryPage outline = (%+v, %v)", page4.Outline, err)
	}
}

func TestReadHistoryPageTailMessagesCapsInitialAndPaginatesNormally(t *testing.T) {
	ctx := context.Background()
	db := openJournalTestDB(t)
	st, err := NewStore(StoreOptions{Writer: db})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.CreateSession(ctx, Session{ID: "s-tail", WorkspaceDir: "/tmp", ProviderKind: "codex"}, "ep-1"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	var items []Item
	seq := int64(0)
	for turn := 1; turn <= 4; turn++ {
		turnID := fmt.Sprintf("turn-%d", turn)
		seq++
		items = append(items, Item{
			SessionID: "s-tail", Epoch: "ep-1", ItemID: fmt.Sprintf("u-%d", turn),
			Ordinal: seq, Sequence: seq, TurnItemID: turnID,
			Kind: ItemKindMessage, Role: "user", LifecycleState: "completed",
			PayloadJSON: fmt.Sprintf(`{"text":"user %d"}`, turn),
		})
		seq++
		items = append(items, Item{
			SessionID: "s-tail", Epoch: "ep-1", ItemID: fmt.Sprintf("t-%d", turn),
			Ordinal: seq, Sequence: seq, TurnItemID: turnID,
			Kind: ItemKindToolCall, Role: "tool", LifecycleState: "completed",
			PayloadJSON: `{"tool_name":"read_file","text":"read_file"}`,
		})
		seq++
		items = append(items, Item{
			SessionID: "s-tail", Epoch: "ep-1", ItemID: fmt.Sprintf("a-%d", turn),
			Ordinal: seq, Sequence: seq, TurnItemID: turnID,
			Kind: ItemKindMessage, Role: "assistant", LifecycleState: "completed",
			PayloadJSON: fmt.Sprintf(`{"text":"assistant %d"}`, turn),
		})
		seq++
		items = append(items, Item{
			SessionID: "s-tail", Epoch: "ep-1", ItemID: turnID,
			Ordinal: seq, Sequence: seq, TurnItemID: turnID,
			Kind: ItemKindTurn, LifecycleState: "completed",
			PayloadJSON: fmt.Sprintf(`{"turnID":%q,"outcome":"completed"}`, turnID),
		})
	}
	if err := st.UpsertItems(ctx, items); err != nil {
		t.Fatalf("UpsertItems: %v", err)
	}

	page1, err := st.ReadHistoryPage(ctx, "s-tail", HistoryPageRequest{Limit: 160, TailMessages: 5})
	if err != nil {
		t.Fatalf("ReadHistoryPage(tail=5): %v", err)
	}
	if !page1.HasMoreBefore || page1.BeforeSequence <= 0 {
		t.Fatalf("expected HasMoreBefore=true and positive cursor, got %+v", page1)
	}
	msgIDs1 := make([]string, 0, 5)
	for _, it := range page1.Items {
		if it.Kind == ItemKindMessage && (it.Role == "user" || it.Role == "assistant") {
			msgIDs1 = append(msgIDs1, it.ItemID)
		}
	}
	want1 := []string{"a-2", "u-3", "a-3", "u-4", "a-4"}
	if strings.Join(msgIDs1, ",") != strings.Join(want1, ",") {
		t.Fatalf("initial tail=5 messages = %v, want %v", msgIDs1, want1)
	}

	page2, err := st.ReadHistoryPage(ctx, "s-tail", HistoryPageRequest{
		BeforeSequence: page1.BeforeSequence,
		Limit:          160,
	})
	if err != nil {
		t.Fatalf("ReadHistoryPage(older): %v", err)
	}
	if page2.HasMoreBefore {
		t.Fatalf("expected remaining older page exhausted, got %+v", page2)
	}
	msgIDs2 := make([]string, 0, 3)
	for _, it := range page2.Items {
		if it.Kind == ItemKindMessage && (it.Role == "user" || it.Role == "assistant") {
			msgIDs2 = append(msgIDs2, it.ItemID)
		}
	}
	want2 := []string{"u-1", "a-1", "u-2"}
	if strings.Join(msgIDs2, ",") != strings.Join(want2, ",") {
		t.Fatalf("older page messages = %v, want %v", msgIDs2, want2)
	}
}
