package termback

import (
	"context"
	"strings"
	"sync"
	"time"
)

const (
	// BracketedPasteStart opens an xterm-style bracketed paste sequence.
	BracketedPasteStart = "\x1b[200~"
	// BracketedPasteEnd closes an xterm-style bracketed paste sequence.
	BracketedPasteEnd = "\x1b[201~"
	// UnframedInputMaxBytes is the maximum byte size sent unframed before bracketed paste wrapping.
	UnframedInputMaxBytes = 512
	// ClearInputLineKey is Ctrl+U (delete backward to line start).
	ClearInputLineKey = "\x15"
	// ClearInputForwardKey is Ctrl+K (delete forward to line end).
	ClearInputForwardKey = "\x0b"
	// MaxClearInputLines keeps clear bursts at <= 58 bytes (below Claude's 64-byte paste threshold).
	MaxClearInputLines = 15
	// DefaultClearConfirmDelay waits for a TUI clear burst to land before pasting body text.
	DefaultClearConfirmDelay = 140 * time.Millisecond
	// DefaultSubmitDelay separates bracketed paste body writes from the standalone Enter write.
	DefaultSubmitDelay = 500 * time.Millisecond
)

// SubmissionOutcome classifies the final delivery result of an enqueued PTY message.
type SubmissionOutcome string

const (
	OutcomeSubmitted    SubmissionOutcome = "submitted"
	OutcomeNotSubmitted SubmissionOutcome = "not-submitted"
	OutcomeUncertain    SubmissionOutcome = "uncertain"
)

// PTYWriter delivers raw byte strings to a live terminal PTY.
type PTYWriter interface {
	Write(ctx context.Context, ptyID, data string) error
}

// PTYWriterFunc adapts a function to PTYWriter.
type PTYWriterFunc func(ctx context.Context, ptyID, data string) error

// Write invokes f(ctx, ptyID, data).
func (f PTYWriterFunc) Write(ctx context.Context, ptyID, data string) error {
	return f(ctx, ptyID, data)
}

// SanitizePasteText replaces embedded ESC bytes with printable U+241B so pasted input
// cannot break out of bracketed paste framing or inject terminal escapes.
func SanitizePasteText(text string) string {
	return strings.ReplaceAll(text, EscapeKey, "␛")
}

// BuildPasteBytes sanitizes text and wraps multiline or >512B drafts in bracketed paste
// framing with CRLF/LF normalized to CR (without appending Enter).
func BuildPasteBytes(text string) string {
	sanitized := SanitizePasteText(text)
	multiline := strings.ContainsAny(text, "\r\n")
	if !multiline && len(sanitized) <= UnframedInputMaxBytes {
		return sanitized
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(sanitized, "\r\n", "\r"), "\n", "\r")
	return BracketedPasteStart + norm + BracketedPasteEnd
}

// BuildClearInput constructs the bounded Ctrl+U / Ctrl+K burst clearing up to lineCount lines.
func BuildClearInput(lineCount int) string {
	if lineCount < 1 {
		lineCount = 1
	}
	if lineCount > MaxClearInputLines {
		lineCount = MaxClearInputLines
	}
	reps := 2*lineCount - 1
	return strings.Repeat(ClearInputLineKey, reps) + strings.Repeat(ClearInputForwardKey, reps)
}

// SendOptions configures one serialized reverse-write message into a TUI PTY.
type SendOptions struct {
	ClearInput        *string
	ReadInputLine     func() (string, bool)
	ClearConfirmDelay time.Duration
	SubmitDelay       time.Duration
}

// SendHandle tracks and controls one queued PTY message send.
type SendHandle struct {
	done      chan struct{}
	cancelCh  chan struct{}
	mu        sync.Mutex
	cancelled bool
	keepInput bool
	outcome   SubmissionOutcome
	err       error
}

// Cancel aborts a pending send; when keepInput is false and the body was already written
// without Enter, the queue clears the leftover unsubmitted draft from the TUI.
func (h *SendHandle) Cancel(keepInput bool) {
	h.mu.Lock()
	if h.cancelled {
		h.mu.Unlock()
		return
	}
	h.cancelled = true
	h.keepInput = keepInput
	close(h.cancelCh)
	h.mu.Unlock()
}

// Wait blocks until the enqueued send finishes or is cancelled, returning its outcome.
func (h *SendHandle) Wait() (SubmissionOutcome, error) {
	<-h.done
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.outcome, h.err
}

func (h *SendHandle) isCancelled() (bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cancelled, h.keepInput
}

func (h *SendHandle) finish(outcome SubmissionOutcome, err error) {
	h.mu.Lock()
	h.outcome = outcome
	h.err = err
	h.mu.Unlock()
	close(h.done)
}

// PTYSendQueue serializes clear -> bracketed-paste -> settle -> delayed Enter sequences per PTY.
type PTYSendQueue struct {
	writer            PTYWriter
	clearConfirmDelay time.Duration
	submitDelay       time.Duration
	mu                sync.Mutex
	lanes             map[string]*ptyLane
}

type ptyLane struct {
	mu      sync.Mutex
	handles map[*SendHandle]struct{}
	waiters int
	tail    chan struct{}
}

// NewPTYSendQueue creates a per-PTY serialized reverse-write queue.
func NewPTYSendQueue(writer PTYWriter, clearConfirmDelay, submitDelay time.Duration) *PTYSendQueue {
	if clearConfirmDelay < 0 {
		clearConfirmDelay = DefaultClearConfirmDelay
	}
	if submitDelay < 0 {
		submitDelay = DefaultSubmitDelay
	}
	return &PTYSendQueue{
		writer:            writer,
		clearConfirmDelay: clearConfirmDelay,
		submitDelay:       submitDelay,
		lanes:             make(map[string]*ptyLane),
	}
}

// EnqueueMessage serializes clear-draft -> bracketed paste -> settle wait -> separate Enter
// on ptyID so concurrent sends never interleave or glue together.
func (q *PTYSendQueue) EnqueueMessage(ctx context.Context, ptyID, text string, opts SendOptions) *SendHandle {
	h := &SendHandle{
		done:     make(chan struct{}),
		cancelCh: make(chan struct{}),
		outcome:  OutcomeNotSubmitted,
	}
	clearDelay := opts.ClearConfirmDelay
	if clearDelay == 0 {
		clearDelay = q.clearConfirmDelay
	}
	submitDelay := opts.SubmitDelay
	if submitDelay == 0 {
		submitDelay = q.submitDelay
	}

	prev, myDone, lane := q.reserveLane(ptyID, h)
	go func() {
		defer q.releaseLane(ptyID, lane, h, myDone)
		if prev != nil {
			select {
			case <-prev:
			case <-h.cancelCh:
				h.finish(OutcomeNotSubmitted, nil)
				return
			case <-ctx.Done():
				h.finish(OutcomeNotSubmitted, ctx.Err())
				return
			}
		}
		if cancelled, _ := h.isCancelled(); cancelled || ctx.Err() != nil {
			h.finish(OutcomeNotSubmitted, ctx.Err())
			return
		}

		clearBytes := BuildClearInput(MaxClearInputLines)
		needClear := true
		if opts.ClearInput != nil {
			clearBytes = *opts.ClearInput
			if clearBytes == "" {
				needClear = false
			}
		} else if opts.ReadInputLine != nil {
			if line, ok := opts.ReadInputLine(); ok && line == "" {
				needClear = false
			}
		}

		if needClear && clearBytes != "" {
			if err := q.writer.Write(ctx, ptyID, clearBytes); err != nil {
				h.finish(OutcomeNotSubmitted, err)
				return
			}
			if !waitDelay(ctx, h.cancelCh, clearDelay) {
				h.finish(OutcomeNotSubmitted, ctx.Err())
				return
			}
		}

		if cancelled, _ := h.isCancelled(); cancelled {
			h.finish(OutcomeNotSubmitted, nil)
			return
		}

		if err := q.writer.Write(ctx, ptyID, BuildPasteBytes(text)); err != nil {
			h.finish(OutcomeUncertain, err)
			return
		}

		if !waitDelay(ctx, h.cancelCh, submitDelay) {
			_, keepInput := h.isCancelled()
			if !keepInput {
				_ = q.writer.Write(context.Background(), ptyID, BuildClearInput(MaxClearInputLines))
			}
			h.finish(OutcomeNotSubmitted, ctx.Err())
			return
		}

		if err := q.writer.Write(ctx, ptyID, EnterKey); err != nil {
			h.finish(OutcomeUncertain, err)
			return
		}
		h.finish(OutcomeSubmitted, nil)
	}()
	return h
}

// CancelAll cancels all queued or in-flight message sends on ptyID.
func (q *PTYSendQueue) CancelAll(ptyID string, keepInput bool) {
	_ = q.cancelAllHandles(ptyID, keepInput)
}

func (q *PTYSendQueue) cancelAllHandles(ptyID string, keepInput bool) []*SendHandle {
	q.mu.Lock()
	lane := q.lanes[ptyID]
	q.mu.Unlock()
	if lane == nil {
		return nil
	}
	lane.mu.Lock()
	handles := make([]*SendHandle, 0, len(lane.handles))
	for h := range lane.handles {
		handles = append(handles, h)
	}
	lane.mu.Unlock()
	for _, h := range handles {
		h.Cancel(keepInput)
	}
	return handles
}

// SendStop cancels active sends, waits for their cleanup writes to finish, and writes the
// agent-appropriate interrupt key sequence (never double-Esc on Claude/Codex).
func (q *PTYSendQueue) SendStop(ctx context.Context, ptyID, agent string) error {
	prev, myDone, lane, handles := q.reserveStopLane(ptyID)
	defer q.releaseLane(ptyID, lane, nil, myDone)
	for _, h := range handles {
		h.Cancel(false)
	}
	if prev != nil {
		select {
		case <-prev:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for _, key := range StopKeySequence(agent) {
		if err := q.writer.Write(ctx, ptyID, key); err != nil {
			return err
		}
	}
	return nil
}

// SendApproval writes the agent-appropriate approval accept keystroke ('\r' for OpenCode, '1' otherwise).
func (q *PTYSendQueue) SendApproval(ctx context.Context, ptyID, agent string) error {
	prev, myDone, lane := q.reserveLane(ptyID, nil)
	defer q.releaseLane(ptyID, lane, nil, myDone)
	if prev != nil {
		select {
		case <-prev:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return q.writer.Write(ctx, ptyID, ApprovalAcceptKey(agent))
}

func (q *PTYSendQueue) reserveLane(ptyID string, h *SendHandle) (chan struct{}, chan struct{}, *ptyLane) {
	q.mu.Lock()
	lane, ok := q.lanes[ptyID]
	if !ok {
		lane = &ptyLane{handles: make(map[*SendHandle]struct{})}
		q.lanes[ptyID] = lane
	}
	lane.mu.Lock()
	prev := lane.tail
	myDone := make(chan struct{})
	lane.tail = myDone
	lane.waiters++
	if h != nil {
		lane.handles[h] = struct{}{}
	}
	lane.mu.Unlock()
	q.mu.Unlock()
	return prev, myDone, lane
}

func (q *PTYSendQueue) reserveStopLane(ptyID string) (chan struct{}, chan struct{}, *ptyLane, []*SendHandle) {
	q.mu.Lock()
	lane, ok := q.lanes[ptyID]
	if !ok {
		lane = &ptyLane{handles: make(map[*SendHandle]struct{})}
		q.lanes[ptyID] = lane
	}
	lane.mu.Lock()
	handles := make([]*SendHandle, 0, len(lane.handles))
	for h := range lane.handles {
		handles = append(handles, h)
	}
	prev := lane.tail
	myDone := make(chan struct{})
	lane.tail = myDone
	lane.waiters++
	lane.mu.Unlock()
	q.mu.Unlock()
	return prev, myDone, lane, handles
}

func (q *PTYSendQueue) releaseLane(ptyID string, lane *ptyLane, h *SendHandle, myDone chan struct{}) {
	close(myDone)
	q.mu.Lock()
	lane.mu.Lock()
	if h != nil {
		delete(lane.handles, h)
	}
	if lane.waiters > 0 {
		lane.waiters--
	}
	if lane.waiters == 0 && len(lane.handles) == 0 && lane.tail == myDone {
		delete(q.lanes, ptyID)
	}
	lane.mu.Unlock()
	q.mu.Unlock()
}

func waitDelay(ctx context.Context, cancelCh <-chan struct{}, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-cancelCh:
			return false
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-cancelCh:
		return false
	case <-ctx.Done():
		return false
	}
}
