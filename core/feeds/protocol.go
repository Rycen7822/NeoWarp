package feeds

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

const (
	maxFeedFrameBytes    = 512 * 1024
	maxStderrLines       = 64
	maxStderrLineBytes   = 4096
	pushQueueCapacity    = 64
	defaultPollTimeout   = 2 * time.Second
	gracefulShutdownWait = 200 * time.Millisecond
)

var (
	ErrWSLDistroStopped = errors.New("feeds: wsl distro is not running")
	ErrWorkerClosed     = errors.New("feeds: worker closed")
	ErrPollTimeout      = errors.New("feeds: poll timed out")
	ErrFrameTooLarge    = errors.New("feeds: worker frame exceeded 512 KiB limit")
)

type Snapshot struct {
	FeedID    string         `json:"feed_id"`
	Seq       uint64         `json:"seq"`
	Status    string         `json:"status"`
	Metrics   map[string]any `json:"metrics,omitempty"`
	Data      any            `json:"data,omitempty"`
	Latest    map[string]any `json:"latest,omitempty"`
	Labels    []any          `json:"labels,omitempty"`
	Columns   map[string]any `json:"columns,omitempty"`
	UpdatedAt string         `json:"updated_at"`
	Error     string         `json:"error,omitempty"`
}

type Event struct {
	Type     string    `json:"type"`
	FeedID   string    `json:"feed_id"`
	State    string    `json:"state"`
	Snapshot *Snapshot `json:"snapshot,omitempty"`
	Error    string    `json:"error,omitempty"`
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcErrObj      `json:"error,omitempty"`
}

type rpcErrObj struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type workerFrame struct {
	Seq     uint64         `json:"seq,omitempty"`
	TS      string         `json:"ts,omitempty"`
	Status  string         `json:"status,omitempty"`
	Metrics map[string]any `json:"metrics,omitempty"`
	Data    any            `json:"data,omitempty"`
}

type stderrRing struct {
	mu      sync.Mutex
	lines   []string
	partial bytes.Buffer
}

func (r *stderrRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rem := p
	for len(rem) > 0 {
		nl := bytes.IndexByte(rem, '\n')
		var chunk []byte
		if nl >= 0 {
			chunk = rem[:nl]
			rem = rem[nl+1:]
		} else {
			chunk = rem
			rem = nil
		}
		if capLeft := maxStderrLineBytes - r.partial.Len(); capLeft > 0 {
			if len(chunk) > capLeft {
				_, _ = r.partial.Write(chunk[:capLeft])
			} else {
				_, _ = r.partial.Write(chunk)
			}
		}
		if nl >= 0 {
			r.appendLineLocked(r.partial.String())
			r.partial.Reset()
		}
	}
	return len(p), nil
}

func (r *stderrRing) AppendLine(line string) {
	r.mu.Lock()
	r.appendLineLocked(line)
	r.mu.Unlock()
}

func (r *stderrRing) appendLineLocked(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	if len(line) > maxStderrLineBytes {
		line = line[:maxStderrLineBytes]
	}
	if len(r.lines) >= maxStderrLines {
		copy(r.lines, r.lines[1:])
		r.lines = r.lines[:len(r.lines)-1]
	}
	r.lines = append(r.lines, line)
}

func (r *stderrRing) String() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	tail := strings.TrimSpace(r.partial.String())
	if tail == "" {
		return strings.Join(r.lines, "\n")
	}
	if len(r.lines) == 0 {
		return tail
	}
	return strings.Join(r.lines, "\n") + "\n" + tail
}

type stdioRPCWorker struct {
	spec      bothome.FeedSpec
	jp        *procutil.JobProcess
	stdin     io.WriteCloser
	writeMu   sync.Mutex
	pendingM  sync.Mutex
	pending   map[int64]chan rpcEnvelope
	nextID    atomic.Int64
	closed    atomic.Bool
	closeOnce sync.Once
	doneCh    chan struct{}
	readyCh   chan struct{}
	readyOne  sync.Once
	pushCh    chan workerFrame
	onPush    func(workerFrame)
	stderr    *stderrRing
	exitErrMu sync.Mutex
	exitErr   string
}

func startFeedJob(
	ctx context.Context,
	spec bothome.FeedSpec,
	isWSLRunning func(context.Context, string) bool,
	configure func(*exec.Cmd) error,
) (*procutil.JobProcess, error) {
	cmd, err := buildFeedExecCommand(ctx, spec, isWSLRunning)
	if err != nil {
		return nil, err
	}
	if configure != nil {
		if err := configure(cmd); err != nil {
			return nil, err
		}
	}
	limits := procutil.JobLimits{
		MemoryBytes:         uint64(spec.MemoryMB) << 20,
		CPUPct:              spec.CPUPct,
		ActiveProcessLimit:  bothome.DefaultFeedActiveProcs,
		BelowNormalPriority: true,
	}
	return procutil.StartInJob(cmd, procutil.JobStartOptions{Limits: limits})
}

func startStdioRPCWorker(
	ctx context.Context,
	spec bothome.FeedSpec,
	isWSLRunning func(context.Context, string) bool,
	onPush func(workerFrame),
) (*stdioRPCWorker, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	stderr := &stderrRing{}
	var inPipe io.WriteCloser
	var outPipe io.ReadCloser
	jp, err := startFeedJob(ctx, spec, isWSLRunning, func(cmd *exec.Cmd) error {
		var perr error
		inPipe, perr = cmd.StdinPipe()
		if perr != nil {
			return fmt.Errorf("feeds: stdin pipe: %w", perr)
		}
		outPipe, perr = cmd.StdoutPipe()
		if perr != nil {
			return fmt.Errorf("feeds: stdout pipe: %w", perr)
		}
		cmd.Stderr = stderr
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("feeds: start worker: %w", err)
	}

	w := &stdioRPCWorker{
		spec:    spec,
		jp:      jp,
		stdin:   inPipe,
		pending: make(map[int64]chan rpcEnvelope),
		doneCh:  make(chan struct{}),
		readyCh: make(chan struct{}),
		pushCh:  make(chan workerFrame, pushQueueCapacity),
		onPush:  onPush,
		stderr:  stderr,
	}
	go w.pushLoop()
	go w.readLoop(outPipe)
	return w, nil
}

func buildFeedExecCommand(
	ctx context.Context,
	spec bothome.FeedSpec,
	isWSLRunning func(context.Context, string) bool,
) (*exec.Cmd, error) {
	if len(spec.Command) == 0 || strings.TrimSpace(spec.Command[0]) == "" {
		return nil, bothome.ErrInvalidFeedSpec
	}
	extraEnv := make(map[string]string, len(spec.EnvVars)+4)
	for k, v := range spec.EnvVars {
		extraEnv[k] = v
	}
	if spec.OwnerSessionID != "" {
		extraEnv["NEOWARP_SESSION_ID"] = spec.OwnerSessionID
	}
	extraEnv["NEOWARP_FEED_ID"] = spec.ID

	if distro, isWSL := bots.ParseWSLDistro(spec.EnvID); isWSL {
		if isWSLRunning == nil || !isWSLRunning(ctx, distro) {
			return nil, fmt.Errorf("%w: %q", ErrWSLDistroStopped, distro)
		}
		argv := []string{"-d", distro}
		if wd := strings.TrimSpace(spec.WorkingDir); wd != "" {
			argv = append(argv, "--cd", wd)
		}
		argv = append(argv, "--exec")
		argv = append(argv, spec.Command...)
		cmd := exec.Command("wsl.exe", argv...)
		procutil.HideWindow(cmd)
		cmd.Env = procutil.SealEnv(os.Environ(), extraEnv)
		return cmd, nil
	}

	cmd := exec.Command(spec.Command[0], spec.Command[1:]...)
	procutil.HideWindow(cmd)
	if wd := strings.TrimSpace(spec.WorkingDir); wd != "" {
		cmd.Dir = wd
	}
	if rtEnv, pathPrepend := bots.ResolveRuntimeEnvOverlay(
		spec.EnvID, spec.WorkingDir, spec.RuntimeEnv, bots.RuntimeEnvDiscoveryOptions{},
	); len(rtEnv) > 0 || len(pathPrepend) > 0 {
		for k, v := range rtEnv {
			extraEnv[k] = v
		}
		if len(pathPrepend) > 0 {
			curPath := os.Getenv("PATH")
			extraEnv["PATH"] = strings.Join(pathPrepend, string(os.PathListSeparator)) +
				string(os.PathListSeparator) + curPath
		}
	}
	cmd.Env = procutil.SealEnv(os.Environ(), extraEnv)
	return cmd, nil
}

func (w *stdioRPCWorker) PID() int {
	if w == nil || w.jp == nil {
		return 0
	}
	return w.jp.PID()
}

func (w *stdioRPCWorker) Done() <-chan struct{} {
	return w.doneCh
}

func (w *stdioRPCWorker) Ready() <-chan struct{} {
	return w.readyCh
}

func (w *stdioRPCWorker) IsReady() bool {
	if w == nil {
		return false
	}
	select {
	case <-w.readyCh:
		return true
	default:
		return false
	}
}

func (w *stdioRPCWorker) LastStderr() string {
	if w == nil {
		return ""
	}
	return w.stderr.String()
}

func (w *stdioRPCWorker) ExitReason() string {
	if w == nil {
		return "worker exited unexpectedly"
	}
	if msg := strings.TrimSpace(w.stderr.String()); msg != "" {
		return msg
	}
	w.exitErrMu.Lock()
	reason := strings.TrimSpace(w.exitErr)
	w.exitErrMu.Unlock()
	if reason != "" {
		return reason
	}
	return "worker exited unexpectedly"
}

func (w *stdioRPCWorker) recordExitReason(readErr, waitErr error) {
	parts := make([]string, 0, 2)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		parts = append(parts, "stdout read error: "+readErr.Error())
	}
	if waitErr != nil {
		parts = append(parts, "worker exited: "+waitErr.Error())
	}
	if len(parts) == 0 {
		return
	}
	w.exitErrMu.Lock()
	if w.exitErr == "" {
		w.exitErr = strings.Join(parts, "; ")
	}
	w.exitErrMu.Unlock()
}

func (w *stdioRPCWorker) pushLoop() {
	for frame := range w.pushCh {
		if w.closed.Load() {
			return
		}
		if w.onPush != nil {
			w.onPush(frame)
		}
	}
}

func (w *stdioRPCWorker) enqueuePush(frame workerFrame) {
	if w.onPush == nil || w.closed.Load() {
		return
	}
	select {
	case w.pushCh <- frame:
		return
	default:
	}
	select {
	case <-w.pushCh:
	default:
	}
	select {
	case w.pushCh <- frame:
	default:
	}
}

func (w *stdioRPCWorker) readLoop(r io.Reader) {
	var readErr error
	defer func() {
		w.closed.Store(true)
		w.failPending()
		close(w.pushCh)
		waitDone := make(chan error, 1)
		go func() {
			waitDone <- w.jp.Wait()
		}()
		var waitErr error
		timer := time.NewTimer(gracefulShutdownWait)
		select {
		case waitErr = <-waitDone:
			timer.Stop()
		case <-timer.C:
			_ = w.jp.Terminate()
			_ = w.stdin.Close()
			waitErr = <-waitDone
		}
		w.recordExitReason(readErr, waitErr)
		_ = w.jp.Close()
		close(w.doneCh)
	}()
	br := bufio.NewReaderSize(r, 8192)
	for {
		line, err := readBoundedLine(br, maxFeedFrameBytes)
		if len(line) > 0 {
			w.handleLine(line)
		}
		if errors.Is(err, ErrFrameTooLarge) {
			w.stderr.AppendLine(err.Error())
			continue
		}
		if err != nil {
			readErr = err
			return
		}
	}
}

func readBoundedLine(br *bufio.Reader, maxBytes int) ([]byte, error) {
	drainCap := max(maxBytes*4, 64*1024)
	var buf bytes.Buffer
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(chunk) > 0 {
			if buf.Len()+len(chunk) > maxBytes {
				drained := buf.Len() + len(chunk)
				for isPrefix && err == nil && drained <= drainCap {
					var extra []byte
					extra, isPrefix, err = br.ReadLine()
					drained += len(extra)
				}
				if drained > drainCap && isPrefix {
					return nil, fmt.Errorf("feeds: unbounded frame without newline: %w", io.ErrUnexpectedEOF)
				}
				if err != nil {
					return nil, err
				}
				return nil, ErrFrameTooLarge
			}
			buf.Write(chunk)
		}
		if err != nil {
			return bytes.TrimSpace(buf.Bytes()), err
		}
		if !isPrefix {
			return bytes.TrimSpace(buf.Bytes()), nil
		}
	}
}

func (w *stdioRPCWorker) handleLine(line []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}
	if len(env.ID) > 0 && string(env.ID) != "null" && env.Method == "" {
		var id int64
		if json.Unmarshal(env.ID, &id) == nil {
			w.pendingM.Lock()
			ch, ok := w.pending[id]
			if ok {
				delete(w.pending, id)
			}
			w.pendingM.Unlock()
			if ok {
				ch <- env
			}
		}
		return
	}
	switch env.Method {
	case "feed.ready":
		w.readyOne.Do(func() { close(w.readyCh) })
	case "feed.push":
		w.readyOne.Do(func() { close(w.readyCh) })
		if w.onPush != nil && len(env.Params) > 0 {
			var frame workerFrame
			if json.Unmarshal(env.Params, &frame) == nil {
				w.enqueuePush(frame)
			}
		}
	}
}

func (w *stdioRPCWorker) Poll(ctx context.Context, sinceSeq uint64) (workerFrame, error) {
	if w == nil || w.closed.Load() {
		return workerFrame{}, ErrWorkerClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, defaultPollTimeout)
	defer cancel()

	id := w.nextID.Add(1)
	ch := make(chan rpcEnvelope, 1)
	w.pendingM.Lock()
	if w.closed.Load() {
		w.pendingM.Unlock()
		return workerFrame{}, ErrWorkerClosed
	}
	w.pending[id] = ch
	w.pendingM.Unlock()

	reqLine, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "feed.poll",
		"params":  map[string]any{"since_seq": sinceSeq},
	})
	reqLine = append(reqLine, '\n')

	w.writeMu.Lock()
	_, err := w.stdin.Write(reqLine)
	w.writeMu.Unlock()
	if err != nil {
		w.removePending(id)
		return workerFrame{}, err
	}

	select {
	case env, ok := <-ch:
		if !ok {
			return workerFrame{}, ErrWorkerClosed
		}
		if env.Error != nil {
			msg := strings.TrimSpace(env.Error.Message)
			if msg == "" {
				return workerFrame{}, fmt.Errorf("feeds: poll rpc error %d", env.Error.Code)
			}
			return workerFrame{}, errors.New(msg)
		}
		var frame workerFrame
		if len(env.Result) > 0 {
			if err := json.Unmarshal(env.Result, &frame); err != nil {
				return workerFrame{}, fmt.Errorf("feeds: decode poll result: %w", err)
			}
		}
		return frame, nil
	case <-w.doneCh:
		w.removePending(id)
		return workerFrame{}, ErrWorkerClosed
	case <-callCtx.Done():
		w.removePending(id)
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return workerFrame{}, ErrPollTimeout
		}
		return workerFrame{}, callCtx.Err()
	}
}

func (w *stdioRPCWorker) Close() {
	if w == nil {
		return
	}
	w.closed.Store(true)
	w.failPending()
	w.closeOnce.Do(func() {
		go func() {
			reqLine := []byte(`{"jsonrpc":"2.0","id":0,"method":"feed.shutdown","params":{}}` + "\n")
			w.writeMu.Lock()
			_, _ = w.stdin.Write(reqLine)
			_ = w.stdin.Close()
			w.writeMu.Unlock()
		}()
		timer := time.NewTimer(gracefulShutdownWait)
		defer timer.Stop()
		select {
		case <-w.doneCh:
			return
		case <-timer.C:
			_ = w.jp.Terminate()
			_ = w.stdin.Close()
		}
	})
	<-w.doneCh
}

func (w *stdioRPCWorker) removePending(id int64) {
	w.pendingM.Lock()
	delete(w.pending, id)
	w.pendingM.Unlock()
}

func (w *stdioRPCWorker) failPending() {
	w.pendingM.Lock()
	for id, ch := range w.pending {
		close(ch)
		delete(w.pending, id)
	}
	w.pendingM.Unlock()
}

func runPullOnce(
	ctx context.Context,
	spec bothome.FeedSpec,
	isWSLRunning func(context.Context, string) bool,
) (workerFrame, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, defaultPollTimeout)
	defer cancel()

	var stdout, stderr bytes.Buffer
	stdoutBuf := &limitedBuf{buf: &stdout, max: maxFeedFrameBytes}
	stderrBuf := &limitedBuf{buf: &stderr, max: 4096}
	jp, err := startFeedJob(runCtx, spec, isWSLRunning, func(cmd *exec.Cmd) error {
		cmd.Stdout = stdoutBuf
		cmd.Stderr = stderrBuf
		return nil
	})
	if err != nil {
		return workerFrame{}, fmt.Errorf("feeds: start pull: %w", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- jp.Wait()
	}()
	select {
	case waitErr := <-done:
		_ = jp.Close()
		if waitErr != nil {
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				return workerFrame{}, fmt.Errorf("feeds: pull failed: %w (%s)", waitErr, msg)
			}
			return workerFrame{}, fmt.Errorf("feeds: pull failed: %w", waitErr)
		}
	case <-runCtx.Done():
		_ = jp.Terminate()
		<-done
		_ = jp.Close()
		if ctx.Err() != nil {
			return workerFrame{}, ctx.Err()
		}
		return workerFrame{}, ErrPollTimeout
	}
	if stdoutBuf.overflow {
		return workerFrame{}, ErrFrameTooLarge
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return workerFrame{}, errors.New("feeds: pull produced empty stdout")
	}
	frame, err := decodePullFrame(raw)
	if err != nil {
		return workerFrame{}, err
	}
	return frame, nil
}

func decodePullFrame(raw []byte) (workerFrame, error) {
	if frame, ok := tryDecodePullObject(raw); ok {
		return frame, nil
	}
	if nl := bytes.LastIndexByte(raw, '\n'); nl >= 0 {
		last := bytes.TrimSpace(raw[nl+1:])
		if len(last) > 0 {
			if frame, ok := tryDecodePullObject(last); ok {
				return frame, nil
			}
			var probe workerFrame
			if err := json.Unmarshal(last, &probe); err != nil {
				return workerFrame{}, fmt.Errorf("feeds: decode pull json: %w", err)
			}
		}
	}
	var probe workerFrame
	if err := json.Unmarshal(raw, &probe); err != nil {
		return workerFrame{}, fmt.Errorf("feeds: decode pull json: %w", err)
	}
	return probe, nil
}

func tryDecodePullObject(raw []byte) (workerFrame, bool) {
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil || generic == nil {
		return workerFrame{}, false
	}
	var frame workerFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		return workerFrame{Status: "live", Metrics: generic, Data: generic}, true
	}
	hasKnown := frame.Seq != 0 || frame.TS != "" || frame.Status != "" || frame.Metrics != nil || frame.Data != nil
	if !hasKnown && len(generic) > 0 {
		return workerFrame{Status: "live", Metrics: generic, Data: generic}, true
	}
	if frame.Metrics == nil {
		if m, ok := frame.Data.(map[string]any); ok {
			frame.Metrics = m
		}
	}
	return frame, true
}

type limitedBuf struct {
	buf      *bytes.Buffer
	max      int
	overflow bool
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if len(p) > rem {
		l.overflow = true
	}
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}
