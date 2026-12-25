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

type stdioRPCWorker struct {
	spec     bothome.FeedSpec
	jp       *procutil.JobProcess
	stdin    io.WriteCloser
	writeMu  sync.Mutex
	pendingM sync.Mutex
	pending  map[int64]chan rpcEnvelope
	nextID   atomic.Int64
	closed   atomic.Bool
	doneCh   chan struct{}
	readyCh  chan struct{}
	readyOne sync.Once
	onPush   func(workerFrame)
	stderrMu sync.Mutex
	stderr   []string
}

func startStdioRPCWorker(
	ctx context.Context,
	spec bothome.FeedSpec,
	isWSLRunning func(context.Context, string) bool,
	onPush func(workerFrame),
) (*stdioRPCWorker, error) {
	cmd, err := buildFeedExecCommand(ctx, spec, isWSLRunning)
	if err != nil {
		return nil, err
	}
	inPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("feeds: stdin pipe: %w", err)
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("feeds: stdout pipe: %w", err)
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("feeds: stderr pipe: %w", err)
	}

	limits := procutil.JobLimits{
		MemoryBytes:         uint64(spec.MemoryMB) << 20,
		CPUPct:              spec.CPUPct,
		ActiveProcessLimit:  bothome.DefaultFeedActiveProcs,
		BelowNormalPriority: true,
	}
	jp, err := procutil.StartInJob(cmd, procutil.JobStartOptions{Limits: limits})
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
		onPush:  onPush,
	}
	go w.drainStderr(errPipe)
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

func (w *stdioRPCWorker) LastStderr() string {
	w.stderrMu.Lock()
	defer w.stderrMu.Unlock()
	return strings.Join(w.stderr, "\n")
}

func (w *stdioRPCWorker) appendStderr(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	w.stderrMu.Lock()
	if len(w.stderr) >= maxStderrLines {
		copy(w.stderr, w.stderr[1:])
		w.stderr = w.stderr[:len(w.stderr)-1]
	}
	w.stderr = append(w.stderr, line)
	w.stderrMu.Unlock()
}

func (w *stdioRPCWorker) drainStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 64*1024)
	for sc.Scan() {
		w.appendStderr(sc.Text())
	}
}

func (w *stdioRPCWorker) readLoop(r io.Reader) {
	defer func() {
		w.closed.Store(true)
		w.failPending()
		_ = w.jp.Wait()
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
			w.appendStderr(err.Error())
			continue
		}
		if err != nil {
			return
		}
	}
}

func readBoundedLine(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf bytes.Buffer
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(chunk) > 0 {
			if buf.Len()+len(chunk) > maxBytes {
				for isPrefix && err == nil {
					_, isPrefix, err = br.ReadLine()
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
				w.onPush(frame)
			}
		}
	}
}

func (w *stdioRPCWorker) Poll(ctx context.Context, sinceSeq uint64) (workerFrame, error) {
	if w.closed.Load() {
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
			return workerFrame{}, errors.New(env.Error.Message)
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
	if !w.closed.CompareAndSwap(false, true) {
		<-w.doneCh
		return
	}
	reqLine := []byte(`{"jsonrpc":"2.0","id":0,"method":"feed.shutdown","params":{}}` + "\n")
	w.writeMu.Lock()
	_, _ = w.stdin.Write(reqLine)
	_ = w.stdin.Close()
	w.writeMu.Unlock()

	select {
	case <-w.doneCh:
		return
	case <-time.After(gracefulShutdownWait):
		_ = w.jp.Terminate()
		<-w.doneCh
	}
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
	runCtx, cancel := context.WithTimeout(ctx, defaultPollTimeout)
	defer cancel()
	cmd, err := buildFeedExecCommand(runCtx, spec, isWSLRunning)
	if err != nil {
		return workerFrame{}, err
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedBuf{buf: &stdout, max: maxFeedFrameBytes}
	cmd.Stderr = &limitedBuf{buf: &stderr, max: 4096}
	limits := procutil.JobLimits{
		MemoryBytes:         uint64(spec.MemoryMB) << 20,
		CPUPct:              spec.CPUPct,
		ActiveProcessLimit:  bothome.DefaultFeedActiveProcs,
		BelowNormalPriority: true,
	}
	jp, err := procutil.StartInJob(cmd, procutil.JobStartOptions{Limits: limits})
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
		return workerFrame{}, ErrPollTimeout
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return workerFrame{}, errors.New("feeds: pull produced empty stdout")
	}
	if nl := bytes.LastIndexByte(raw, '\n'); nl >= 0 {
		raw = bytes.TrimSpace(raw[nl+1:])
	}
	var frame workerFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		var generic map[string]any
		if gerr := json.Unmarshal(raw, &generic); gerr != nil {
			return workerFrame{}, fmt.Errorf("feeds: decode pull json: %w", err)
		}
		frame = workerFrame{Status: "live", Metrics: generic, Data: generic}
	}
	if frame.Metrics == nil {
		if m, ok := frame.Data.(map[string]any); ok {
			frame.Metrics = m
		}
	}
	return frame, nil
}

type limitedBuf struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}
