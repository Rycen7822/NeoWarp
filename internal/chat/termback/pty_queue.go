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
	task      *ptyTask
	mu        sync.Mutex
	cancelled bool
	keepInput bool
	finished  bool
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
	task := h.task
	h.mu.Unlock()
	if task != nil {
		task.cancelQueued(nil)
	}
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
	if h.finished {
		h.mu.Unlock()
		return
	}
	h.finished = true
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

type ptyTaskKind uint8

const (
	ptyTaskMessage ptyTaskKind = iota
	ptyTaskStop
	ptyTaskApproval
)

type ptyTaskState uint8

const (
	ptyTaskQueued ptyTaskState = iota
	ptyTaskActive
	ptyTaskCanceled
)

type ptyTask struct {
	lane        *ptyLane
	kind        ptyTaskKind
	state       ptyTaskState
	ctx         context.Context
	ptyID       string
	text        string
	opts        SendOptions
	clearDelay  time.Duration
	submitDelay time.Duration
	agent       string
	handle      *SendHandle
	doneCh      chan error
	stopCtx     func() bool
}

type ptyLane struct {
	mu      sync.Mutex
	running bool
	active  *ptyTask
	queue   []*ptyTask
}

func (t *ptyTask) cancelQueued(err error) bool {
	lane := t.lane
	if lane == nil {
		return false
	}
	lane.mu.Lock()
	if t.state != ptyTaskQueued {
		lane.mu.Unlock()
		return false
	}
	t.state = ptyTaskCanceled
	stopCtx := t.stopCtx
	t.stopCtx = nil
	for i, queued := range lane.queue {
		if queued == t {
			copy(lane.queue[i:], lane.queue[i+1:])
			lane.queue[len(lane.queue)-1] = nil
			lane.queue = lane.queue[:len(lane.queue)-1]
			break
		}
	}
	lane.mu.Unlock()
	if stopCtx != nil {
		stopCtx()
	}
	if t.handle != nil {
		t.handle.finish(OutcomeNotSubmitted, err)
	}
	return true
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
	if err := ctx.Err(); err != nil {
		h.finish(OutcomeNotSubmitted, err)
		return h
	}
	clearDelay := opts.ClearConfirmDelay
	if clearDelay == 0 {
		clearDelay = q.clearConfirmDelay
	}
	submitDelay := opts.SubmitDelay
	if submitDelay == 0 {
		submitDelay = q.submitDelay
	}

	task := &ptyTask{
		kind:        ptyTaskMessage,
		ctx:         ctx,
		ptyID:       ptyID,
		text:        text,
		opts:        opts,
		clearDelay:  clearDelay,
		submitDelay: submitDelay,
		handle:      h,
	}
	h.task = task
	q.enqueueTask(ptyID, task, false)
	return h
}

// CancelAll cancels all queued or in-flight message sends on ptyID.
func (q *PTYSendQueue) CancelAll(ptyID string, keepInput bool) {
	_ = q.cancelAllHandles(ptyID, keepInput)
}

func (q *PTYSendQueue) cancelAllHandles(ptyID string, keepInput bool) []*SendHandle {
	q.mu.Lock()
	lane := q.lanes[ptyID]
	if lane == nil {
		q.mu.Unlock()
		return nil
	}
	lane.mu.Lock()
	handles := collectLaneHandlesLocked(lane)
	lane.mu.Unlock()
	q.mu.Unlock()
	for _, h := range handles {
		h.Cancel(keepInput)
	}
	return handles
}

// SendStop cancels active sends, waits for their cleanup writes to finish, and writes the
// agent-appropriate interrupt key sequence (never double-Esc on Claude/Codex).
func (q *PTYSendQueue) SendStop(ctx context.Context, ptyID, agent string) error {
	task := &ptyTask{
		kind:   ptyTaskStop,
		ctx:    ctx,
		ptyID:  ptyID,
		agent:  agent,
		doneCh: make(chan error, 1),
	}
	handles := q.enqueueTask(ptyID, task, true)
	for _, h := range handles {
		h.Cancel(false)
	}
	return waitSyncTask(ctx, task)
}

// SendApproval writes the agent-appropriate approval accept keystroke ('\r' for OpenCode, '1' otherwise).
func (q *PTYSendQueue) SendApproval(ctx context.Context, ptyID, agent string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	task := &ptyTask{
		kind:   ptyTaskApproval,
		ctx:    ctx,
		ptyID:  ptyID,
		agent:  agent,
		doneCh: make(chan error, 1),
	}
	q.enqueueTask(ptyID, task, false)
	return waitSyncTask(ctx, task)
}

func waitSyncTask(ctx context.Context, task *ptyTask) error {
	select {
	case err := <-task.doneCh:
		return err
	case <-ctx.Done():
		if task.cancelQueued(ctx.Err()) {
			return ctx.Err()
		}
		return <-task.doneCh
	}
}

func collectLaneHandlesLocked(lane *ptyLane) []*SendHandle {
	handles := make([]*SendHandle, 0, len(lane.queue)+1)
	if lane.active != nil && lane.active.handle != nil {
		handles = append(handles, lane.active.handle)
	}
	for _, queued := range lane.queue {
		if queued.handle != nil {
			handles = append(handles, queued.handle)
		}
	}
	return handles
}

func (q *PTYSendQueue) enqueueTask(ptyID string, task *ptyTask, collectExisting bool) []*SendHandle {
	q.mu.Lock()
	lane, ok := q.lanes[ptyID]
	if !ok {
		lane = &ptyLane{}
		q.lanes[ptyID] = lane
	}
	lane.mu.Lock()
	var handles []*SendHandle
	if collectExisting {
		handles = collectLaneHandlesLocked(lane)
	}
	task.lane = lane
	task.state = ptyTaskQueued
	if task.kind == ptyTaskMessage && task.ctx.Done() != nil {
		task.stopCtx = context.AfterFunc(task.ctx, func() {
			task.cancelQueued(task.ctx.Err())
		})
	}
	lane.queue = append(lane.queue, task)
	startWorker := !lane.running
	if startWorker {
		lane.running = true
	}
	lane.mu.Unlock()
	q.mu.Unlock()
	if startWorker {
		go q.runLane(ptyID, lane)
	}
	return handles
}

func popLaneTaskLocked(lane *ptyLane) (*ptyTask, func() bool) {
	task := lane.queue[0]
	lane.queue[0] = nil
	lane.queue = lane.queue[1:]
	if len(lane.queue) == 0 {
		lane.queue = nil
	}
	task.state = ptyTaskActive
	stopCtx := task.stopCtx
	task.stopCtx = nil
	lane.active = task
	return task, stopCtx
}

func (q *PTYSendQueue) runLane(ptyID string, lane *ptyLane) {
	for {
		lane.mu.Lock()
		if len(lane.queue) == 0 {
			lane.active = nil
			lane.mu.Unlock()

			q.mu.Lock()
			lane.mu.Lock()
			if len(lane.queue) == 0 {
				lane.running = false
				if q.lanes[ptyID] == lane {
					delete(q.lanes, ptyID)
				}
				lane.mu.Unlock()
				q.mu.Unlock()
				return
			}
			task, stopCtx := popLaneTaskLocked(lane)
			lane.mu.Unlock()
			q.mu.Unlock()
			q.executeTask(task, stopCtx)
			continue
		}
		task, stopCtx := popLaneTaskLocked(lane)
		lane.mu.Unlock()
		q.executeTask(task, stopCtx)
	}
}

func (q *PTYSendQueue) executeTask(task *ptyTask, stopCtx func() bool) {
	if stopCtx != nil {
		defer stopCtx()
	}
	switch task.kind {
	case ptyTaskMessage:
		q.executeMessageTask(task)
	case ptyTaskStop:
		task.doneCh <- q.executeStopTask(task)
	case ptyTaskApproval:
		task.doneCh <- q.executeApprovalTask(task)
	}
}

func (q *PTYSendQueue) executeMessageTask(task *ptyTask) {
	h := task.handle
	ctx := task.ctx
	ptyID := task.ptyID
	opts := task.opts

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
		if !waitDelay(ctx, h.cancelCh, task.clearDelay) {
			h.finish(OutcomeNotSubmitted, ctx.Err())
			return
		}
	}

	if cancelled, _ := h.isCancelled(); cancelled {
		h.finish(OutcomeNotSubmitted, nil)
		return
	}

	if err := q.writer.Write(ctx, ptyID, BuildPasteBytes(task.text)); err != nil {
		h.finish(OutcomeUncertain, err)
		return
	}

	if !waitDelay(ctx, h.cancelCh, task.submitDelay) {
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
}

func (q *PTYSendQueue) executeStopTask(task *ptyTask) error {
	if err := task.ctx.Err(); err != nil {
		return err
	}
	for _, key := range StopKeySequence(task.agent) {
		if err := q.writer.Write(task.ctx, task.ptyID, key); err != nil {
			return err
		}
	}
	return nil
}

func (q *PTYSendQueue) executeApprovalTask(task *ptyTask) error {
	if err := task.ctx.Err(); err != nil {
		return err
	}
	return q.writer.Write(task.ctx, task.ptyID, ApprovalAcceptKey(task.agent))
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
