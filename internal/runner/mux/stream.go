package mux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

// Dynamic channel errors.
var (
	ErrChannelInUse  = errors.New("mux: dynamic channel already in use")
	ErrQueueOverflow = errors.New("mux: channel receive queue overflow")
	ErrStreamClosed  = errors.New("mux: stream closed")
)

// StreamCloseError reports that the remote producer ended a dynamic channel
// with a non-empty Close frame reason payload.
type StreamCloseError struct {
	Channel uint16
	Reason  string
}

func (e *StreamCloseError) Error() string {
	return fmt.Sprintf("mux: channel %d closed by peer: %s", e.Channel, e.Reason)
}

// OverflowPolicy controls how an inbound dynamic channel behaves when its
// bounded receive queue reaches MaxQueueBytes or MaxQueueFrames.
type OverflowPolicy uint8

const (
	// OverflowBlock applies backpressure by pausing the stream reader until the
	// local consumer drains queued frames or closes the stream/mux.
	OverflowBlock OverflowPolicy = iota
	// OverflowAbort fails the overflowing channel immediately with ErrQueueOverflow
	// while keeping channel 0 and all other channels responsive.
	OverflowAbort
)

// StreamOptions configures the inbound receive queue of a dynamic channel.
type StreamOptions struct {
	MaxQueueBytes  int
	MaxQueueFrames int
	Overflow       OverflowPolicy
}

const (
	defaultStreamQueueBytes  = 4 << 20
	defaultStreamQueueFrames = 64
)

func (o StreamOptions) withDefaults() StreamOptions {
	if o.MaxQueueBytes <= 0 {
		o.MaxQueueBytes = defaultStreamQueueBytes
	}
	if o.MaxQueueFrames <= 0 {
		o.MaxQueueFrames = defaultStreamQueueFrames
	}
	return o
}

// Stream is one full-duplex dynamic channel (>= runnerv1.ChannelFirstDynamic)
// multiplexed over a Mux connection. Outbound writes split payloads into
// <= MaxFrameBytes Data frames; inbound frames are buffered in a bounded queue.
type Stream struct {
	mux     *Mux
	channel uint16
	opts    StreamOptions

	mu           sync.Mutex
	queue        []runnerv1.Frame
	queuedBytes  int
	pendingRead  []byte
	remoteClosed bool
	closeReason  string
	overflowed   bool
	writeClosed  bool
	localClosed  bool

	notEmpty chan struct{}
	notFull  chan struct{}
	closedCh chan struct{}
}

func newStream(m *Mux, ch uint16, opts StreamOptions) *Stream {
	return &Stream{
		mux:      m,
		channel:  ch,
		opts:     opts.withDefaults(),
		notEmpty: make(chan struct{}, 1),
		notFull:  make(chan struct{}, 1),
		closedCh: make(chan struct{}),
	}
}

// Channel returns the dynamic channel ID (>= 16).
func (s *Stream) Channel() uint16 { return s.channel }

// Write writes raw binary bytes as one or more KindData frames on this channel.
// Payloads larger than runnerv1.MaxFrameBytes are split across consecutive frames.
func (s *Stream) Write(p []byte) (int, error) {
	s.mu.Lock()
	if s.localClosed || s.writeClosed {
		s.mu.Unlock()
		return 0, ErrStreamClosed
	}
	s.mu.Unlock()

	if len(p) == 0 {
		return 0, nil
	}
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > runnerv1.MaxFrameBytes {
			n = runnerv1.MaxFrameBytes
		}
		frame := runnerv1.Frame{
			Channel: s.channel,
			Kind:    runnerv1.KindData,
			Payload: p[:n],
		}
		if err := s.mux.writeFrame(frame); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// WriteMirror writes one encoded Mirror payload frame on this channel.
func (s *Stream) WriteMirror(payload []byte) error {
	s.mu.Lock()
	if s.localClosed || s.writeClosed {
		s.mu.Unlock()
		return ErrStreamClosed
	}
	s.mu.Unlock()

	return s.mux.writeFrame(runnerv1.Frame{
		Channel: s.channel,
		Kind:    runnerv1.KindMirror,
		Payload: payload,
	})
}

// CloseWrite sends a single KindClose frame (with optional UTF-8 reason) to end
// the outbound direction of this channel. It is idempotent.
func (s *Stream) CloseWrite(reason string) error {
	s.mu.Lock()
	if s.writeClosed {
		s.mu.Unlock()
		return nil
	}
	s.writeClosed = true
	s.mu.Unlock()

	var payload []byte
	if reason != "" {
		if len(reason) > runnerv1.MaxFrameBytes {
			reason = reason[:runnerv1.MaxFrameBytes]
		}
		payload = []byte(reason)
	}
	return s.mux.writeFrame(runnerv1.Frame{
		Channel: s.channel,
		Kind:    runnerv1.KindClose,
		Payload: payload,
	})
}

// Close releases the local side of the stream, unblocks pending reads/pushes,
// and unregisters the channel ID from the parent Mux. It does not automatically
// send a Close frame if the caller only consumed inbound frames; producers
// should call CloseWrite before Close.
func (s *Stream) Close() error {
	s.mu.Lock()
	if s.localClosed {
		s.mu.Unlock()
		return nil
	}
	s.localClosed = true
	s.queue = nil
	s.queuedBytes = 0
	s.pendingRead = nil
	close(s.closedCh)
	s.mu.Unlock()

	s.mux.unregisterChannel(s.channel, s)
	return nil
}

// RemoteCloseReason returns the optional reason sent in the remote KindClose frame.
func (s *Stream) RemoteCloseReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeReason
}

// QueuedBytes returns the current number of buffered inbound payload bytes.
func (s *Stream) QueuedBytes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queuedBytes
}

// Read implements io.Reader over inbound KindData payloads.
// Clean remote Close returns io.EOF; Close with a non-empty reason returns *StreamCloseError.
func (s *Stream) Read(p []byte) (int, error) {
	return s.ReadContext(context.Background(), p)
}

// ReadContext reads inbound KindData bytes honoring ctx cancellation.
func (s *Stream) ReadContext(ctx context.Context, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		s.mu.Lock()
		if len(s.pendingRead) > 0 {
			n := copy(p, s.pendingRead)
			s.pendingRead = s.pendingRead[n:]
			s.mu.Unlock()
			return n, nil
		}
		s.mu.Unlock()

		f, err := s.ReadFrame(ctx)
		if err != nil {
			return 0, err
		}
		if len(f.Payload) == 0 {
			continue
		}
		n := copy(p, f.Payload)
		if n < len(f.Payload) {
			s.mu.Lock()
			s.pendingRead = f.Payload[n:]
			s.mu.Unlock()
		}
		return n, nil
	}
}

// ReadFrame pops the next queued inbound Data or Mirror frame.
// Clean remote Close returns io.EOF; Close with a reason returns *StreamCloseError.
func (s *Stream) ReadFrame(ctx context.Context) (runnerv1.Frame, error) {
	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			f := s.queue[0]
			s.queue[0] = runnerv1.Frame{}
			s.queue = s.queue[1:]
			s.queuedBytes -= len(f.Payload)
			signalChan(s.notFull)
			s.mu.Unlock()
			return f, nil
		}
		if s.overflowed {
			s.mu.Unlock()
			return runnerv1.Frame{}, ErrQueueOverflow
		}
		if s.remoteClosed {
			reason := s.closeReason
			s.mu.Unlock()
			if reason != "" {
				return runnerv1.Frame{}, &StreamCloseError{Channel: s.channel, Reason: reason}
			}
			return runnerv1.Frame{}, io.EOF
		}
		if s.localClosed {
			s.mu.Unlock()
			return runnerv1.Frame{}, ErrStreamClosed
		}
		s.mu.Unlock()

		select {
		case <-s.notEmpty:
		case <-s.closedCh:
			return runnerv1.Frame{}, ErrStreamClosed
		case <-s.mux.done:
			// Drain any final frames or close state queued before mux exit.
			s.mu.Lock()
			hasQueued := len(s.queue) > 0 || s.remoteClosed || s.overflowed
			s.mu.Unlock()
			if hasQueued {
				continue
			}
			return runnerv1.Frame{}, s.mux.closeErrOrClosed()
		case <-ctx.Done():
			return runnerv1.Frame{}, ctx.Err()
		}
	}
}

// push enqueues one inbound frame from the mux readLoop into this stream.
func (s *Stream) push(f runnerv1.Frame) {
	if f.Kind == runnerv1.KindClose {
		s.mu.Lock()
		s.remoteClosed = true
		s.closeReason = string(f.Payload)
		signalChan(s.notEmpty)
		s.mu.Unlock()
		return
	}

	payloadLen := len(f.Payload)
	for {
		s.mu.Lock()
		if s.localClosed || s.remoteClosed || s.overflowed {
			s.mu.Unlock()
			return
		}
		fits := len(s.queue) == 0 ||
			(len(s.queue) < s.opts.MaxQueueFrames && s.queuedBytes+payloadLen <= s.opts.MaxQueueBytes)
		if fits {
			s.queue = append(s.queue, f)
			s.queuedBytes += payloadLen
			signalChan(s.notEmpty)
			s.mu.Unlock()
			return
		}
		if s.opts.Overflow == OverflowAbort {
			s.overflowed = true
			s.queue = nil
			s.queuedBytes = 0
			signalChan(s.notEmpty)
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()

		select {
		case <-s.notFull:
		case <-s.closedCh:
			return
		case <-s.mux.baseCtx.Done():
			return
		case <-s.mux.done:
			return
		}
	}
}

func signalChan(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
