package journal

import (
	"sync/atomic"
	"testing"
	"time"
)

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
