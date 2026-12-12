package wsl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

// Client wraps a connected Mux to provide typed workspace.FileWatcher,
// workspace.ReviewReader, workspace.GitService, and job control calls.
type Client struct {
	mux       *mux.Mux
	mapper    *wspath.Mapper
	readSlots chan struct{}

	subMu        sync.Mutex
	subs         map[uint64]*watchSubscription
	subsClosed   bool
	subsCloseErr error

	jobMu      sync.Mutex
	jobExited  map[string]chan runnerv1.JobExitedParams
	jobsClosed bool
}

var (
	_ workspace.FileWatcher  = (*Client)(nil)
	_ workspace.ReviewReader = (*Client)(nil)
	_ workspace.GitService   = (*Client)(nil)
)

// NewClient wraps m and registers runner-to-client notification handlers
// (watch.event and job.exited). mapper may be nil for raw host-domain paths.
func NewClient(m *mux.Mux, mapper *wspath.Mapper) *Client {
	c := &Client{
		mux:       m,
		mapper:    mapper,
		readSlots: make(chan struct{}, workspace.ReviewReadConcurrency),
		subs:      make(map[uint64]*watchSubscription),
		jobExited: make(map[string]chan runnerv1.JobExitedParams),
	}
	m.HandleNotification(runnerv1.MethodWatchEvent, c.onWatchEvent)
	m.HandleNotification(runnerv1.MethodJobExited, c.onJobExited)
	go c.closeOnMuxDone()
	return c
}

func (c *Client) closeOnMuxDone() {
	<-c.mux.Done()
	err := c.mux.Err()
	if err == nil {
		err = mux.ErrClosed
	}
	c.subMu.Lock()
	c.subsClosed = true
	c.subsCloseErr = err
	for id, sub := range c.subs {
		sub.finish(err)
		delete(c.subs, id)
	}
	c.subMu.Unlock()

	c.jobMu.Lock()
	c.jobsClosed = true
	for jobID, ch := range c.jobExited {
		ch <- runnerv1.JobExitedParams{
			JobID: jobID,
			State: string(runner.JobLost),
		}
		close(ch)
		delete(c.jobExited, jobID)
	}
	c.jobMu.Unlock()
}

func (c *Client) toHostRoot(root string) (string, error) {
	if c.mapper == nil {
		return root, nil
	}
	if c.mapper.Host().Kind == workspace.HostLocal {
		return c.mapper.Normalize(root)
	}
	return c.mapper.ToLinux(root)
}

// Watch subscribes to coalesced OS file change notifications on the runner.
func (c *Client) Watch(ctx context.Context, root string, scope workspace.WatchScope) (workspace.Subscription, error) {
	hostRoot, err := c.toHostRoot(root)
	if err != nil {
		return nil, err
	}
	var res runnerv1.WatchStartResult
	err = c.mux.Call(ctx, runnerv1.MethodWatchStart, runnerv1.WatchStartParams{
		Root:  hostRoot,
		Scope: scope.String(),
	}, &res)
	if err != nil {
		return nil, err
	}
	sub := &watchSubscription{
		client: c,
		id:     res.WatchID,
		events: make(chan struct{}, 1),
	}
	c.subMu.Lock()
	if c.subsClosed {
		closeErr := c.subsCloseErr
		c.subMu.Unlock()
		sub.finish(closeErr)
		return sub, nil
	}
	c.subs[res.WatchID] = sub
	c.subMu.Unlock()
	return sub, nil
}

func (c *Client) onWatchEvent(_ context.Context, raw json.RawMessage) {
	var ev runnerv1.WatchEventParams
	if err := json.Unmarshal(raw, &ev); err != nil {
		return
	}
	c.subMu.Lock()
	sub := c.subs[ev.WatchID]
	if ev.Error != "" {
		delete(c.subs, ev.WatchID)
	}
	c.subMu.Unlock()
	if sub == nil {
		return
	}
	if ev.Error != "" {
		sub.finish(errors.New(ev.Error))
		return
	}
	sub.merge(workspace.FileChanges{
		Paths:      ev.Paths,
		Full:       ev.Full,
		GitChanged: ev.GitChanged,
	})
}

type watchSubscription struct {
	client *Client
	id     uint64
	events chan struct{}

	mu      sync.Mutex
	pending workspace.FileChanges
	err     error
	closed  bool
}

func (s *watchSubscription) Events() <-chan struct{} { return s.events }

func (s *watchSubscription) TakeChanges() workspace.FileChanges {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.pending
	s.pending = workspace.FileChanges{}
	return out
}

func (s *watchSubscription) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *watchSubscription) Close() error {
	s.client.subMu.Lock()
	delete(s.client.subs, s.id)
	s.client.subMu.Unlock()

	if !s.finish(nil) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), workspace.ReviewReadTimeout)
	defer cancel()
	_ = s.client.mux.Call(ctx, runnerv1.MethodWatchStop, runnerv1.WatchStopParams{WatchID: s.id}, nil)
	return nil
}

func (s *watchSubscription) merge(ch workspace.FileChanges) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if ch.GitChanged {
		s.pending.GitChanged = true
	}
	if ch.Full {
		s.pending.Full = true
		s.pending.Paths = nil
	} else if !s.pending.Full {
		for _, p := range ch.Paths {
			if !slices.Contains(s.pending.Paths, p) {
				s.pending.Paths = append(s.pending.Paths, p)
			}
		}
	}
	select {
	case s.events <- struct{}{}:
	default:
	}
	s.mu.Unlock()
}

func (s *watchSubscription) finish(err error) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	s.closed = true
	s.err = err
	close(s.events)
	s.mu.Unlock()
	return true
}

// Read executes a bounded, cancelable review read over a dynamic binary channel.
func (c *Client) Read(ctx context.Context, req workspace.ReviewRequest) (workspace.ReviewContents, error) {
	hostRoot, err := c.toHostRoot(req.Root)
	if err != nil {
		return workspace.ReviewContents{}, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, workspace.ReviewReadTimeout)
		defer cancel()
	}

	select {
	case c.readSlots <- struct{}{}:
		defer func() { <-c.readSlots }()
	case <-ctx.Done():
		return workspace.ReviewContents{}, ctx.Err()
	}

	stream, err := c.mux.AllocChannel()
	if err != nil {
		return workspace.ReviewContents{}, err
	}
	defer stream.Close()

	var meta runnerv1.FSReadResult
	err = c.mux.Call(ctx, runnerv1.MethodFSRead, runnerv1.FSReadParams{
		Root:    hostRoot,
		Path:    req.Path,
		Base:    req.Base,
		Channel: stream.Channel(),
	}, &meta)
	if err != nil {
		return workspace.ReviewContents{}, mapReviewError(err)
	}
	if uint64(meta.BaseBytes) > workspace.MaxReviewBytes || uint64(meta.CurrentBytes) > workspace.MaxReviewBytes {
		return workspace.ReviewContents{}, workspace.ErrReviewTooLarge
	}

	total := int(meta.BaseBytes) + int(meta.CurrentBytes)
	buf := make([]byte, 0, total)
	tmp := make([]byte, 32*1024)
	for {
		n, readErr := stream.ReadContext(ctx, tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			if len(buf) > 2*workspace.MaxReviewBytes {
				return workspace.ReviewContents{}, workspace.ErrReviewTooLarge
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return workspace.ReviewContents{}, readErr
		}
	}
	if len(buf) != total {
		return workspace.ReviewContents{}, fmt.Errorf(
			"wsl: fs.read short stream: got %d bytes, want %d",
			len(buf), total,
		)
	}
	return workspace.ReviewContents{
		HasBase: meta.HasBase,
		Base:    string(buf[:meta.BaseBytes]),
		Current: string(buf[meta.BaseBytes:]),
	}, nil
}

func mapReviewError(err error) error {
	var rpcErr *runnerv1.Error
	if errors.As(err, &rpcErr) {
		if rpcErr.Code == runnerv1.CodeTooLarge {
			return workspace.ErrReviewTooLarge
		}
		if strings.Contains(rpcErr.Message, workspace.ErrReviewBinary.Error()) {
			return workspace.ErrReviewBinary
		}
	}
	return err
}

// Status runs git.status inside the target host.
func (c *Client) Status(ctx context.Context, root string) (workspace.RepoStatus, error) {
	hostRoot, err := c.toHostRoot(root)
	if err != nil {
		return workspace.RepoStatus{}, err
	}
	var res runnerv1.GitStatusResult
	if err := c.mux.Call(ctx, runnerv1.MethodGitStatus, runnerv1.GitStatusParams{Root: hostRoot}, &res); err != nil {
		return workspace.RepoStatus{}, err
	}
	entries := make([]workspace.StatusEntry, 0, len(res.Entries))
	for _, e := range res.Entries {
		var idx, wt byte = ' ', ' '
		if len(e.Index) > 0 {
			idx = e.Index[0]
		}
		if len(e.Worktree) > 0 {
			wt = e.Worktree[0]
		}
		entries = append(entries, workspace.StatusEntry{
			Path:     e.Path,
			OrigPath: e.OrigPath,
			Index:    idx,
			Worktree: wt,
		})
	}
	return workspace.RepoStatus{
		Branch:   res.Branch,
		Upstream: res.Upstream,
		Ahead:    res.Ahead,
		Behind:   res.Behind,
		Entries:  entries,
	}, nil
}

// DiffWorktree streams the unified working-tree diff over a binary channel.
func (c *Client) DiffWorktree(ctx context.Context, root string) ([]workspace.FileDiff, error) {
	return c.diff(ctx, root, "")
}

// DiffMergeBase streams the unified diff against merge-base(HEAD, base).
func (c *Client) DiffMergeBase(ctx context.Context, root, base string) ([]workspace.FileDiff, error) {
	return c.diff(ctx, root, base)
}

func (c *Client) diff(ctx context.Context, root, base string) ([]workspace.FileDiff, error) {
	hostRoot, err := c.toHostRoot(root)
	if err != nil {
		return nil, err
	}
	stream, err := c.mux.AllocChannel()
	if err != nil {
		return nil, err
	}
	defer stream.Close()

	var meta runnerv1.GitDiffResult
	err = c.mux.Call(ctx, runnerv1.MethodGitDiff, runnerv1.GitDiffParams{
		Root:    hostRoot,
		Base:    base,
		Channel: stream.Channel(),
	}, &meta)
	if err != nil {
		return nil, err
	}
	raw, err := readAllContext(ctx, stream, int(meta.Bytes))
	if err != nil {
		return nil, err
	}
	return parseUnifiedDiff(string(raw), meta.Truncated), nil
}

// ShowBlob fetches one "<rev>:<path>" Git object via bounded fs.read.
func (c *Client) ShowBlob(ctx context.Context, root, spec string) ([]byte, error) {
	contents, err := c.Read(ctx, workspace.ReviewRequest{Root: root, Base: spec})
	if err != nil {
		return nil, err
	}
	return []byte(contents.Base), nil
}

// JobHandle represents one running or completed remote non-interactive job.
type JobHandle struct {
	JobID            string
	PID              int
	ProcessStartTime uint64
	Output           *mux.Stream
	Stderr           *mux.Stream
	Exited           <-chan runnerv1.JobExitedParams
}

// StartJob launches a non-interactive job on the runner, optionally wiring separate stderr.
func (c *Client) StartJob(
	ctx context.Context,
	jobID string,
	fenceToken uint64,
	spec runner.JobSpec,
	separateStderr bool,
) (*JobHandle, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	outStream, err := c.mux.AllocChannel()
	if err != nil {
		return nil, err
	}
	var errStream *mux.Stream
	var stderrCh uint16
	if separateStderr {
		errStream, err = c.mux.AllocChannel()
		if err != nil {
			_ = outStream.Close()
			return nil, err
		}
		stderrCh = errStream.Channel()
	}

	exitCh := make(chan runnerv1.JobExitedParams, 1)
	c.jobMu.Lock()
	if c.jobsClosed {
		c.jobMu.Unlock()
		_ = outStream.Close()
		if errStream != nil {
			_ = errStream.Close()
		}
		return nil, mux.ErrClosed
	}
	c.jobExited[jobID] = exitCh
	c.jobMu.Unlock()

	var res runnerv1.JobStartResult
	err = c.mux.Call(ctx, runnerv1.MethodJobStart, runnerv1.JobStartParams{
		JobID:         jobID,
		OperationID:   spec.OperationID,
		FenceToken:    fenceToken,
		Argv:          spec.Argv,
		Cwd:           spec.Cwd,
		Env:           spec.Env,
		Shell:         spec.Shell,
		Channel:       outStream.Channel(),
		StderrChannel: stderrCh,
	}, &res)
	if err != nil {
		c.jobMu.Lock()
		if ch, ok := c.jobExited[jobID]; ok && ch == exitCh {
			delete(c.jobExited, jobID)
		}
		c.jobMu.Unlock()
		_ = outStream.Close()
		if errStream != nil {
			_ = errStream.Close()
		}
		return nil, err
	}

	if len(spec.Stdin) > 0 {
		go func() {
			_, _ = outStream.Write(spec.Stdin)
			_ = outStream.CloseWrite("")
		}()
	} else {
		_ = outStream.CloseWrite("")
	}

	return &JobHandle{
		JobID:            jobID,
		PID:              res.PID,
		ProcessStartTime: res.ProcessStartTime,
		Output:           outStream,
		Stderr:           errStream,
		Exited:           exitCh,
	}, nil
}

// CancelJob cancels the process group of jobID.
func (c *Client) CancelJob(ctx context.Context, jobID string, fenceToken uint64) error {
	return c.mux.Call(ctx, runnerv1.MethodJobCancel, runnerv1.JobRef{
		JobID:      jobID,
		FenceToken: fenceToken,
	}, nil)
}

// JobStatus returns the current status of jobID.
func (c *Client) JobStatus(ctx context.Context, jobID string, fenceToken uint64) (runnerv1.JobStatusResult, error) {
	var res runnerv1.JobStatusResult
	err := c.mux.Call(ctx, runnerv1.MethodJobStatus, runnerv1.JobRef{
		JobID:      jobID,
		FenceToken: fenceToken,
	}, &res)
	return res, err
}

func (c *Client) onJobExited(_ context.Context, raw json.RawMessage) {
	var ev runnerv1.JobExitedParams
	if err := json.Unmarshal(raw, &ev); err != nil {
		return
	}
	c.jobMu.Lock()
	ch := c.jobExited[ev.JobID]
	delete(c.jobExited, ev.JobID)
	c.jobMu.Unlock()
	if ch != nil {
		ch <- ev
		close(ch)
	}
}

func readAllContext(ctx context.Context, s *mux.Stream, hint int) ([]byte, error) {
	if hint < 0 {
		hint = 0
	}
	out := make([]byte, 0, hint)
	buf := make([]byte, 32*1024)
	for {
		n, err := s.ReadContext(ctx, buf)
		if n > 0 {
			out = append(out, buf[:n]...)
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func parseUnifiedDiff(patch string, truncated bool) []workspace.FileDiff {
	if strings.TrimSpace(patch) == "" {
		return nil
	}
	const marker = "diff --git "
	parts := strings.Split(patch, marker)
	var diffs []workspace.FileDiff
	for i, part := range parts {
		if i == 0 && strings.TrimSpace(part) == "" {
			continue
		}
		block := marker + part
		if i == 0 {
			block = part
		}
		fd := workspace.FileDiff{Patch: block}
		lines := strings.Split(block, "\n")
		for _, line := range lines {
			switch {
			case strings.HasPrefix(line, "diff --git "):
				fields := strings.Fields(line)
				if len(fields) >= 4 {
					fd.OrigPath = strings.TrimPrefix(fields[2], "a/")
					fd.Path = strings.TrimPrefix(fields[3], "b/")
				}
			case strings.HasPrefix(line, "Binary files "):
				fd.Binary = true
			case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
				fd.Additions++
			case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
				fd.Deletions++
			}
		}
		if fd.Path != "" || fd.Patch != "" {
			diffs = append(diffs, fd)
		}
	}
	if truncated && len(diffs) > 0 {
		diffs[len(diffs)-1].Truncated = true
	}
	return diffs
}
