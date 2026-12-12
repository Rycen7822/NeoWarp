package pty

import (
	"context"
	"sync"

	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
	"github.com/egoist/mygo/plugins/terminal/core"
)

const (
	// DefaultMaxQueueFrames caps per-client queued Mirror frames before
	// triggering a slow-consumer Reset to epoch+1.
	DefaultMaxQueueFrames = 64
	// DefaultMaxQueueBytes caps per-client queued Mirror payload bytes before
	// triggering a slow-consumer Reset to epoch+1.
	DefaultMaxQueueBytes = 4 << 20
)

// AttachmentOptions configures a single attached client's bounded Mirror queue.
type AttachmentOptions struct {
	MaxQueueFrames int
	MaxQueueBytes  int
}

// WireMirrorFrame pairs a validated runnerv1.MirrorFrame header with its VT
// state payload bytes ready for runnerv1.AppendMirror.
type WireMirrorFrame struct {
	Header runnerv1.MirrorFrame
	State  []byte
}

// AttachmentStats reports per-client Mirror delivery and backpressure counters.
type AttachmentStats struct {
	SessionID          string
	InitialEpoch       uint64
	CurrentEpoch       uint64
	QueuedFrames       int
	QueuedBytes        int
	FramesEnqueued     uint64
	BytesEnqueued      uint64
	SlowConsumerResets uint64
	Closed             bool
}

// Attachment owns one client's event-driven core.Mirror and ordered runnerv1
// delivery queue. Zero timers or polling loops are used; frames are generated
// solely in response to session mutations, resizes, sync-output timeouts, or
// explicit resyncs.
type Attachment struct {
	session      *HostSession
	mirror       *core.Mirror
	initialEpoch uint64
	maxFrames    int
	maxBytes     int

	// Lock ordering: pumpMu -> core.Mirror.mu -> core.Session.mu, and pumpMu -> qMu.
	// Next() acquires only qMu so consumers can never deadlock with producers.
	pumpMu  sync.Mutex
	epoch   uint64
	nextSeq uint64
	started bool

	qMu             sync.Mutex
	closed          bool
	queue           []WireMirrorFrame
	queuedBytes     int
	pendingReset    bool
	consumerWaiting bool
	framesEnqueued  uint64
	bytesEnqueued   uint64
	slowResets      uint64

	readyCh   chan struct{}
	resyncCh  chan struct{}
	closedCh  chan struct{}
	pumpDone  chan struct{}
	closeOnce sync.Once
}

func newAttachment(session *HostSession, mirror *core.Mirror, epoch uint64, opts AttachmentOptions) *Attachment {
	maxFrames := opts.MaxQueueFrames
	if maxFrames <= 0 {
		maxFrames = DefaultMaxQueueFrames
	}
	maxBytes := opts.MaxQueueBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxQueueBytes
	}
	a := &Attachment{
		session:      session,
		mirror:       mirror,
		initialEpoch: epoch,
		epoch:        epoch,
		maxFrames:    maxFrames,
		maxBytes:     maxBytes,
		readyCh:      make(chan struct{}, 1),
		resyncCh:     make(chan struct{}, 1),
		closedCh:     make(chan struct{}),
		pumpDone:     make(chan struct{}),
	}
	go a.run()
	return a
}

// InitialEpoch returns the epoch allocated when this client attached.
func (a *Attachment) InitialEpoch() uint64 { return a.initialEpoch }

func (a *Attachment) run() {
	defer close(a.pumpDone)
	for {
		select {
		case <-a.closedCh:
			return
		case <-a.resyncCh:
			a.Pump()
		case <-a.mirror.Notify():
			a.Pump()
		}
	}
}

// Pump drains any ready frames from core.Mirror and enqueues ordered runnerv1
// MirrorFrames into this client's bounded delivery queue.
func (a *Attachment) Pump() {
	a.pumpMu.Lock()
	defer a.pumpMu.Unlock()

	a.qMu.Lock()
	if a.closed {
		a.qMu.Unlock()
		return
	}
	if a.pendingReset && !a.consumerWaiting {
		// Slow consumer is still stalled; avoid FFI work until it drains.
		a.qMu.Unlock()
		return
	}
	resumingFromReset := a.pendingReset && a.consumerWaiting
	a.qMu.Unlock()

	rawFrames := a.mirror.DrainFrames()
	if len(rawFrames) == 0 {
		return
	}

	var batch []WireMirrorFrame
	for _, cf := range rawFrames {
		if cf.Due || cf.Kind == core.FrameResize {
			continue
		}
		isFull := cf.Kind == core.FrameFull || !a.started
		chunks := splitWireMirror(a.session.id, a.epoch, &a.nextSeq, cf.Dimensions, isFull, cf.Payload)
		batch = append(batch, chunks...)
		a.started = true
	}
	if len(batch) == 0 {
		return
	}

	addBytes := 0
	for _, wf := range batch {
		addBytes += len(wf.State)
	}

	needReset := false
	a.qMu.Lock()
	if a.closed {
		a.qMu.Unlock()
		return
	}
	isEpochOpeningFull := len(a.queue) == 0 && batch[0].Header.Full && batch[0].Header.Sequence == 0
	overFrames := a.maxFrames > 0 && len(a.queue)+len(batch) > a.maxFrames
	overBytes := a.maxBytes > 0 && a.queuedBytes+addBytes > a.maxBytes
	if !isEpochOpeningFull && len(a.queue) > 0 && (overFrames || overBytes) {
		a.queue = nil
		a.queuedBytes = 0
		a.pendingReset = true
		a.consumerWaiting = false
		a.slowResets++
		needReset = true
	} else {
		a.queue = append(a.queue, batch...)
		a.queuedBytes += addBytes
		if resumingFromReset {
			a.pendingReset = false
			a.consumerWaiting = false
		}
		a.framesEnqueued += uint64(len(batch))
		a.bytesEnqueued += uint64(addBytes)
		signalNonBlocking(a.readyCh)
	}
	a.qMu.Unlock()

	if needReset {
		// Abort incremental diff state and allocate epoch+1 for clean resync.
		a.mirror.ResetSlowConsumer()
		a.epoch = a.session.nextEpoch()
		a.nextSeq = 0
		a.started = false
	}
}

// Next waits for and returns the next ordered WireMirrorFrame for this client.
// When recovering from a slow-consumer Reset, Next wakes the producer to build
// the fresh (epoch+1, seq=0, Full=true) full resync frame.
func (a *Attachment) Next(ctx context.Context) (WireMirrorFrame, error) {
	for {
		a.qMu.Lock()
		if len(a.queue) > 0 {
			f := a.queue[0]
			a.queue[0] = WireMirrorFrame{}
			a.queue = a.queue[1:]
			a.queuedBytes -= len(f.State)
			if len(a.queue) == 0 {
				a.queue = nil
			}
			a.qMu.Unlock()
			return f, nil
		}
		if a.closed {
			a.qMu.Unlock()
			return WireMirrorFrame{}, ErrAttachmentClosed
		}
		if a.pendingReset && !a.consumerWaiting {
			a.consumerWaiting = true
			signalNonBlocking(a.resyncCh)
		}
		a.qMu.Unlock()

		select {
		case <-a.readyCh:
		case <-a.closedCh:
			return WireMirrorFrame{}, ErrAttachmentClosed
		case <-ctx.Done():
			return WireMirrorFrame{}, ctx.Err()
		}
	}
}

// RequestResync discards queued incremental frames, allocates a strictly larger
// epoch, and schedules a fresh (epoch+1, seq=0, Full=true) frame.
func (a *Attachment) RequestResync() uint64 {
	a.pumpMu.Lock()
	defer a.pumpMu.Unlock()

	a.qMu.Lock()
	if a.closed {
		a.qMu.Unlock()
		return 0
	}
	a.queue = nil
	a.queuedBytes = 0
	a.pendingReset = false
	a.consumerWaiting = false
	a.qMu.Unlock()

	a.epoch = a.session.nextEpoch()
	a.nextSeq = 0
	a.started = false
	a.mirror.Reset()
	signalNonBlocking(a.resyncCh)
	return a.epoch
}

// Stats returns a point-in-time snapshot of this attachment's counters.
func (a *Attachment) Stats() AttachmentStats {
	a.pumpMu.Lock()
	curEpoch := a.epoch
	a.pumpMu.Unlock()

	a.qMu.Lock()
	defer a.qMu.Unlock()
	return AttachmentStats{
		SessionID:          a.session.id,
		InitialEpoch:       a.initialEpoch,
		CurrentEpoch:       curEpoch,
		QueuedFrames:       len(a.queue),
		QueuedBytes:        a.queuedBytes,
		FramesEnqueued:     a.framesEnqueued,
		BytesEnqueued:      a.bytesEnqueued,
		SlowConsumerResets: a.slowResets,
		Closed:             a.closed,
	}
}

// Close immediately detaches this client's core.Mirror from the HostSession,
// releases queued frame memory, and stops the event-driven goroutine.
func (a *Attachment) Close() {
	a.closeOnce.Do(func() {
		a.qMu.Lock()
		a.closed = true
		a.queue = nil
		a.queuedBytes = 0
		a.pendingReset = false
		a.consumerWaiting = false
		a.qMu.Unlock()

		close(a.closedCh)
		a.session.detachAttachment(a)
		a.mirror.Close()
		<-a.pumpDone
	})
}

func splitWireMirror(
	sessionID string,
	epoch uint64,
	nextSeq *uint64,
	dims core.Dimensions,
	full bool,
	payload []byte,
) []WireMirrorFrame {
	cols := clampU16(dims.Cols)
	rows := clampU16(dims.Rows)
	// runnerv1 fixed mirror envelope is 22 bytes + len(sessionID).
	maxState := runnerv1.MaxFrameBytes - 22 - len(sessionID)
	if maxState <= 0 {
		maxState = runnerv1.MaxMirrorStateSize
	}
	if len(payload) <= maxState {
		cp := append([]byte(nil), payload...)
		seq := *nextSeq
		*nextSeq++
		return []WireMirrorFrame{{
			Header: runnerv1.MirrorFrame{
				SessionID: sessionID,
				Epoch:     epoch,
				Sequence:  seq,
				Cols:      cols,
				Rows:      rows,
				Full:      full,
			},
			State: cp,
		}}
	}

	var out []WireMirrorFrame
	for off := 0; off < len(payload); off += maxState {
		end := min(off+maxState, len(payload))
		chunk := append([]byte(nil), payload[off:end]...)
		seq := *nextSeq
		*nextSeq++
		out = append(out, WireMirrorFrame{
			Header: runnerv1.MirrorFrame{
				SessionID: sessionID,
				Epoch:     epoch,
				Sequence:  seq,
				Cols:      cols,
				Rows:      rows,
				Full:      full && off == 0,
			},
			State: chunk,
		})
	}
	return out
}

func clampU16(v int) uint16 {
	if v < 1 {
		return 1
	}
	if v > 0xFFFF {
		return 0xFFFF
	}
	return uint16(v)
}

func signalNonBlocking(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
