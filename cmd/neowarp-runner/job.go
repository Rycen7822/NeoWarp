package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

type jobEntry struct {
	mu              sync.Mutex
	jobID           string
	operationID     string
	fenceToken      uint64
	argv            []string
	cwd             string
	shell           bool
	state           runner.JobState
	pid             int
	startTime       uint64
	exitCode        *int
	cancelRequested bool
	pg              *processGroup
	done            chan struct{}
}

type jobManager struct {
	srv *runnerServer

	mu     sync.Mutex
	byID   map[string]*jobEntry
	byOpID map[string]*jobEntry
}

func newJobManager(srv *runnerServer) *jobManager {
	return &jobManager{
		srv:    srv,
		byID:   make(map[string]*jobEntry),
		byOpID: make(map[string]*jobEntry),
	}
}

func (jm *jobManager) handleJobStart(
	_ context.Context,
	raw json.RawMessage,
	respond func(any) error,
) error {
	var p runnerv1.JobStartParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid job.start params"}
	}
	if p.JobID == "" {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "job_id is required"}
	}
	if p.Channel < runnerv1.ChannelFirstDynamic {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "job.start requires dynamic channel >= 16"}
	}
	if p.StderrChannel != 0 && (p.StderrChannel < runnerv1.ChannelFirstDynamic || p.StderrChannel == p.Channel) {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid stderr_channel"}
	}
	if p.Cwd != "" {
		if strings.ContainsRune(p.Cwd, 0) || !filepath.IsAbs(p.Cwd) {
			return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "job cwd must be an absolute path"}
		}
	}

	spec := runner.JobSpec{
		OperationID: p.OperationID,
		Argv:        p.Argv,
		Cwd:         p.Cwd,
		Env:         p.Env,
		Shell:       p.Shell,
	}
	if err := spec.Validate(); err != nil {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	}

	// Reserve OperationID and JobID atomically before spawning to prevent
	// duplicate launches under concurrent job.start retries.
	jm.mu.Lock()
	if existing, ok := jm.byOpID[p.OperationID]; ok {
		existing.mu.Lock()
		sameSpec := existing.jobID == p.JobID &&
			existing.shell == p.Shell &&
			existing.cwd == p.Cwd &&
			slices.Equal(existing.argv, p.Argv)
		stale := p.FenceToken < existing.fenceToken
		state := existing.state
		pid := existing.pid
		st := existing.startTime
		existing.mu.Unlock()
		jm.mu.Unlock()
		if stale {
			return &runnerv1.Error{Code: runnerv1.CodeStaleFence, Message: runner.ErrStaleFence.Error()}
		}
		if !sameSpec {
			return &runnerv1.Error{
				Code:    runnerv1.CodeInvalidParams,
				Message: "operation_id already bound to different job spec",
			}
		}
		if state == runner.JobStarting {
			return &runnerv1.Error{
				Code:    runnerv1.CodeInvalidRequest,
				Message: "operation_id start already in progress",
			}
		}
		if state == runner.JobFailed || pid <= 0 {
			return &runnerv1.Error{
				Code:    runnerv1.CodeInternalError,
				Message: "job previously failed to start",
			}
		}
		return respond(runnerv1.JobStartResult{PID: pid, ProcessStartTime: st})
	}
	if existing, ok := jm.byID[p.JobID]; ok {
		existing.mu.Lock()
		stale := p.FenceToken < existing.fenceToken
		existing.mu.Unlock()
		jm.mu.Unlock()
		if stale {
			return &runnerv1.Error{Code: runnerv1.CodeStaleFence, Message: runner.ErrStaleFence.Error()}
		}
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "job_id already exists"}
	}
	entry := &jobEntry{
		jobID:       p.JobID,
		operationID: p.OperationID,
		fenceToken:  p.FenceToken,
		argv:        append([]string(nil), p.Argv...),
		cwd:         p.Cwd,
		shell:       p.Shell,
		state:       runner.JobStarting,
		done:        make(chan struct{}),
	}
	jm.byID[p.JobID] = entry
	jm.byOpID[p.OperationID] = entry
	jm.mu.Unlock()

	releaseReservation := func() {
		jm.mu.Lock()
		if jm.byID[p.JobID] == entry {
			delete(jm.byID, p.JobID)
		}
		if jm.byOpID[p.OperationID] == entry {
			delete(jm.byOpID, p.OperationID)
		}
		jm.mu.Unlock()
		entry.mu.Lock()
		entry.state = runner.JobFailed
		entry.mu.Unlock()
		close(entry.done)
	}

	outStream, err := jm.srv.mux.AcceptChannel(p.Channel)
	if err != nil {
		releaseReservation()
		if errors.Is(err, mux.ErrChannelInUse) {
			return &runnerv1.Error{Code: runnerv1.CodeChannelInUse, Message: err.Error()}
		}
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	}
	var errStream *mux.Stream
	if p.StderrChannel != 0 {
		errStream, err = jm.srv.mux.AcceptChannel(p.StderrChannel)
		if err != nil {
			_ = outStream.Close()
			releaseReservation()
			if errors.Is(err, mux.ErrChannelInUse) {
				return &runnerv1.Error{Code: runnerv1.CodeChannelInUse, Message: err.Error()}
			}
			return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
		}
	}

	cleanupStreams := func() {
		_ = outStream.Close()
		if errStream != nil {
			_ = errStream.Close()
		}
	}

	var cmd *exec.Cmd
	if p.Shell {
		cmd = buildShellCommand(p.Argv[0])
	} else {
		cmd = exec.Command(p.Argv[0], p.Argv[1:]...)
	}
	if p.Cwd != "" {
		cmd.Dir = p.Cwd
	}
	if p.Env != nil {
		cmd.Env = append([]string(nil), p.Env...)
	}
	configureProcessGroup(cmd)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		cleanupStreams()
		releaseReservation()
		return &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		cleanupStreams()
		releaseReservation()
		return &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		cleanupStreams()
		releaseReservation()
		return &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
	}

	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		cleanupStreams()
		entry.mu.Lock()
		entry.state = runner.JobFailed
		entry.mu.Unlock()
		close(entry.done)
		return &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: fmt.Sprintf("start job: %v", err)}
	}

	pg := attachProcessGroup(cmd)
	pid := cmd.Process.Pid
	var startTime uint64
	if procID, _, inspectErr := journal.InspectProcess(context.Background(), pid); inspectErr == nil {
		startTime = procID.StartTime
	}

	entry.mu.Lock()
	entry.state = runner.JobRunning
	entry.pid = pid
	entry.startTime = startTime
	entry.pg = pg
	cancelEarly := entry.cancelRequested
	entry.mu.Unlock()
	if cancelEarly {
		pg.Kill()
	}

	if err := respond(runnerv1.JobStartResult{
		PID:              pid,
		ProcessStartTime: startTime,
	}); err != nil {
		pg.Kill()
		_ = cmd.Wait()
		pg.Close()
		cleanupStreams()
		entry.mu.Lock()
		entry.state = runner.JobFailed
		entry.mu.Unlock()
		close(entry.done)
		return err
	}

	go jm.runJobIO(entry, cmd, stdinPipe, stdoutPipe, stderrPipe, outStream, errStream)
	return nil
}

func (jm *jobManager) runJobIO(
	entry *jobEntry,
	cmd *exec.Cmd,
	stdinPipe io.WriteCloser,
	stdoutPipe io.ReadCloser,
	stderrPipe io.ReadCloser,
	outStream *mux.Stream,
	errStream *mux.Stream,
) {
	defer close(entry.done)
	defer func() {
		_ = outStream.Close()
		if errStream != nil {
			_ = errStream.Close()
		}
		if entry.pg != nil {
			entry.pg.Close()
		}
	}()

	// Pump client-to-runner Data frames on outStream into process stdin (bounded to MaxStdinBytes).
	go func() {
		defer stdinPipe.Close()
		remaining := runner.MaxStdinBytes
		buf := make([]byte, 32*1024)
		for remaining > 0 {
			n, err := outStream.ReadContext(jm.srv.mux.Context(), buf)
			if n > 0 {
				if n > remaining {
					n = remaining
				}
				if _, wErr := stdinPipe.Write(buf[:n]); wErr != nil {
					return
				}
				remaining -= n
			}
			if err != nil {
				return
			}
		}
	}()

	var ioWG sync.WaitGroup
	ioWG.Add(2)
	go func() {
		defer ioWG.Done()
		pumpPipeToStream(stdoutPipe, outStream)
	}()
	go func() {
		defer ioWG.Done()
		target := outStream
		if errStream != nil {
			target = errStream
		}
		pumpPipeToStream(stderrPipe, target)
	}()

	ioWG.Wait()
	waitErr := cmd.Wait()

	_ = outStream.CloseWrite("")
	if errStream != nil {
		_ = errStream.CloseWrite("")
	}

	var exitCode *int
	var finalState runner.JobState

	entry.mu.Lock()
	cancelled := entry.cancelRequested
	if cancelled {
		finalState = runner.JobCancelled
	} else {
		finalState = runner.JobExited
		code := 0
		if waitErr != nil {
			var ee *exec.ExitError
			if errors.As(waitErr, &ee) {
				code = ee.ExitCode()
			} else {
				code = -1
			}
		}
		exitCode = &code
	}
	entry.state = finalState
	entry.exitCode = exitCode
	entry.mu.Unlock()

	_ = jm.srv.mux.Notify(context.Background(), runnerv1.MethodJobExited, runnerv1.JobExitedParams{
		JobID:    entry.jobID,
		State:    string(finalState),
		ExitCode: exitCode,
	})
}

func pumpPipeToStream(r io.Reader, dst *mux.Stream) {
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, wErr := dst.Write(buf[:n]); wErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (jm *jobManager) handleJobCancel(_ context.Context, raw json.RawMessage) (any, error) {
	var ref runnerv1.JobRef
	if err := json.Unmarshal(raw, &ref); err != nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid job.cancel params"}
	}
	jm.mu.Lock()
	entry := jm.byID[ref.JobID]
	jm.mu.Unlock()
	if entry == nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeNotFound, Message: runner.ErrJobNotFound.Error()}
	}

	entry.mu.Lock()
	if ref.FenceToken < entry.fenceToken {
		entry.mu.Unlock()
		return nil, &runnerv1.Error{Code: runnerv1.CodeStaleFence, Message: runner.ErrStaleFence.Error()}
	}
	entry.fenceToken = ref.FenceToken
	alreadyTerminal := entry.state.Terminal()
	if !alreadyTerminal {
		entry.cancelRequested = true
	}
	pg := entry.pg
	entry.mu.Unlock()

	if !alreadyTerminal && pg != nil {
		pg.Kill()
	}
	return nil, nil
}

func (jm *jobManager) handleJobStatus(_ context.Context, raw json.RawMessage) (any, error) {
	var ref runnerv1.JobRef
	if err := json.Unmarshal(raw, &ref); err != nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid job.status params"}
	}
	jm.mu.Lock()
	entry := jm.byID[ref.JobID]
	jm.mu.Unlock()
	if entry == nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeNotFound, Message: runner.ErrJobNotFound.Error()}
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()
	var codeCopy *int
	if entry.exitCode != nil {
		v := *entry.exitCode
		codeCopy = &v
	}
	return runnerv1.JobStatusResult{
		JobID:            entry.jobID,
		OperationID:      entry.operationID,
		State:            string(entry.state),
		PID:              entry.pid,
		ProcessStartTime: entry.startTime,
		ExitCode:         codeCopy,
	}, nil
}

func (jm *jobManager) cancelAll() {
	jm.mu.Lock()
	entries := make([]*jobEntry, 0, len(jm.byID))
	for _, e := range jm.byID {
		entries = append(entries, e)
	}
	jm.mu.Unlock()

	for _, e := range entries {
		e.mu.Lock()
		running := !e.state.Terminal()
		if running {
			e.cancelRequested = true
		}
		pg := e.pg
		done := e.done
		e.mu.Unlock()
		if running && pg != nil {
			pg.Kill()
		}
		if done != nil {
			<-done
		}
	}
}
