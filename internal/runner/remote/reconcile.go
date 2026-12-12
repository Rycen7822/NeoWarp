package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

// DisconnectDisposition classifies how a caller must handle an ambiguous
// transport disconnect without blindly retrying a potentially-running job.
type DisconnectDisposition string

// ErrOperationReconcileRequired indicates a prior submit with the same
// OperationID never received a confirmed remote job ID and must be reconciled
// rather than treated as a deduplicated success or blindly retried.
var ErrOperationReconcileRequired = errors.New("remote: operation requires reconciliation before retry")

const (
	DisconnectReconciled     DisconnectDisposition = "reconciled"
	DisconnectOutcomeUnknown DisconnectDisposition = "outcome_unknown"
)

// DisconnectResult reports the reconciliation outcome after an ambiguous remote
// disconnect. ShouldBlindRetry is always false for ambiguous disconnects.
type DisconnectResult struct {
	HostID            string                `json:"host_id"`
	Disposition       DisconnectDisposition `json:"disposition"`
	ShouldBlindRetry  bool                  `json:"should_blind_retry"`
	RequiresReconcile bool                  `json:"requires_reconcile"`
	Report            *ReconcileReport      `json:"report,omitempty"`
	MarkedLostJobIDs  []string              `json:"marked_lost_job_ids,omitempty"`
	Cause             string                `json:"cause,omitempty"`
}

// RenderSbatchScript builds a strictly parameterized, shell-injection-safe
// Slurm sbatch script from spec.
func RenderSbatchScript(spec ClusterJobSpec) (string, error) {
	if err := spec.Validate(); err != nil {
		return "", err
	}
	if spec.Scheduler != SchedulerSlurm {
		return "", fmt.Errorf("%w: RenderSbatchScript requires slurm scheduler", ErrInvalidClusterJob)
	}
	if spec.Resources.Account != "" && !isSafeToken(spec.Resources.Account) {
		return "", fmt.Errorf("%w: invalid slurm account %q", ErrInvalidClusterJob, spec.Resources.Account)
	}
	if spec.Resources.GPUType != "" && !isSafeToken(spec.Resources.GPUType) {
		return "", fmt.Errorf("%w: invalid gpu_type %q", ErrInvalidClusterJob, spec.Resources.GPUType)
	}
	if spec.Job.Cwd != "" {
		if err := validatePOSIXAbsPath(spec.Job.Cwd); err != nil {
			return "", fmt.Errorf("%w: invalid job cwd: %v", ErrInvalidClusterJob, err)
		}
	}
	if spec.StdoutPath != "" && strings.ContainsAny(spec.StdoutPath, " \t\v\f\r\n") {
		return "", fmt.Errorf("%w: stdout_path must not contain whitespace", ErrInvalidClusterJob)
	}
	if spec.StderrPath != "" && strings.ContainsAny(spec.StderrPath, " \t\v\f\r\n") {
		return "", fmt.Errorf("%w: stderr_path must not contain whitespace", ErrInvalidClusterJob)
	}
	if !isSafeToken(spec.OperationID) {
		return "", fmt.Errorf("%w: invalid operation_id %q", ErrInvalidClusterJob, spec.OperationID)
	}

	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	fmt.Fprintf(&b, "#SBATCH --job-name=%s\n", spec.JobID)
	fmt.Fprintf(&b, "#SBATCH --partition=%s\n", spec.Resources.Partition)
	if spec.Resources.Account != "" {
		fmt.Fprintf(&b, "#SBATCH --account=%s\n", spec.Resources.Account)
	}
	fmt.Fprintf(&b, "#SBATCH --nodes=%d\n", spec.Resources.Nodes)
	if spec.Resources.CPUsPerTask > 0 {
		fmt.Fprintf(&b, "#SBATCH --cpus-per-task=%d\n", spec.Resources.CPUsPerTask)
	}
	if spec.Resources.MemoryMB > 0 {
		fmt.Fprintf(&b, "#SBATCH --mem=%dM\n", spec.Resources.MemoryMB)
	}
	if spec.Resources.GPUs > 0 {
		if spec.Resources.GPUType != "" {
			fmt.Fprintf(&b, "#SBATCH --gres=gpu:%s:%d\n", spec.Resources.GPUType, spec.Resources.GPUs)
		} else {
			fmt.Fprintf(&b, "#SBATCH --gres=gpu:%d\n", spec.Resources.GPUs)
		}
	}
	fmt.Fprintf(&b, "#SBATCH --time=%s\n", formatSlurmWallTime(spec.Resources.WallTime))
	if spec.StdoutPath != "" {
		fmt.Fprintf(&b, "#SBATCH --output=%s\n", spec.StdoutPath)
	}
	if spec.StderrPath != "" {
		fmt.Fprintf(&b, "#SBATCH --error=%s\n", spec.StderrPath)
	}
	fmt.Fprintf(
		&b,
		"#SBATCH --comment=neowarp_op=%s,job=%s,fence=%d\n",
		spec.OperationID, spec.JobID, spec.FenceToken,
	)
	b.WriteString("set -eu\n")

	for _, kv := range spec.Job.Env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			return "", fmt.Errorf("%w: invalid env entry %q", ErrInvalidClusterJob, kv)
		}
		key, val := kv[:eq], kv[eq+1:]
		if !isSafeEnvKey(key) {
			return "", fmt.Errorf("%w: invalid env key %q", ErrInvalidClusterJob, key)
		}
		if strings.ContainsRune(val, '\x00') {
			return "", fmt.Errorf("%w: env %q contains NUL byte", ErrInvalidClusterJob, key)
		}
		fmt.Fprintf(&b, "export %s=%s\n", key, ShellQuote(val))
	}

	if spec.Job.Cwd != "" {
		fmt.Fprintf(&b, "cd %s\n", ShellQuote(spec.Job.Cwd))
	}

	for i, arg := range spec.Job.Argv {
		if strings.ContainsRune(arg, '\x00') {
			return "", fmt.Errorf("%w: argv[%d] contains NUL byte", ErrInvalidClusterJob, i)
		}
	}

	if spec.Job.Shell {
		fmt.Fprintf(&b, "exec /bin/sh -c %s\n", ShellQuote(spec.Job.Argv[0]))
	} else {
		quoted := make([]string, len(spec.Job.Argv))
		for i, a := range spec.Job.Argv {
			quoted[i] = ShellQuote(a)
		}
		fmt.Fprintf(&b, "exec %s\n", strings.Join(quoted, " "))
	}
	return b.String(), nil
}

func formatSlurmWallTime(d time.Duration) string {
	totalSecs := int64(d / time.Second)
	if totalSecs < 1 {
		totalSecs = 1
	}
	hours := totalSecs / 3600
	mins := (totalSecs % 3600) / 60
	secs := totalSecs % 60
	return fmt.Sprintf("%02d:%02d:%02d", hours, mins, secs)
}

func isSafeEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

// ParseSbatchOutput parses `sbatch --parsable` output ("<jobid>" or "<jobid>;<cluster>").
func ParseSbatchOutput(stdout string) (string, error) {
	line := strings.TrimSpace(stdout)
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	if semi := strings.IndexByte(line, ';'); semi >= 0 {
		line = strings.TrimSpace(line[:semi])
	}
	if !isSafeToken(line) {
		return "", fmt.Errorf("%w: invalid sbatch remote_job_id %q", ErrInvalidClusterJob, line)
	}
	return line, nil
}

// ParseSlurmState normalizes raw Slurm state codes or names into ClusterJobState.
func ParseSlurmState(raw string) ClusterJobState {
	upper := strings.ToUpper(strings.TrimSpace(raw))
	if idx := strings.IndexAny(upper, " +"); idx >= 0 {
		upper = upper[:idx]
	}
	switch upper {
	case "PD", "PENDING", "CF", "CONFIGURING", "RQ", "REQUEUED", "RS", "RESIZING":
		return ClusterStatePending
	case "R", "RUNNING":
		return ClusterStateRunning
	case "CG", "COMPLETING":
		return ClusterStateCompleting
	case "CD", "COMPLETED":
		return ClusterStateCompleted
	case "CA", "CANCELLED", "CANCELED":
		return ClusterStateCancelled
	case "TO", "TIMEOUT":
		return ClusterStateTimeout
	case "NF", "NODE_FAIL":
		return ClusterStateNodeFail
	case "F", "FAILED", "BF", "BOOT_FAIL", "DL", "DEADLINE", "OOM", "OUT_OF_MEMORY", "PR", "PREEMPTED":
		return ClusterStateFailed
	default:
		return ClusterStateUnknown
	}
}

// ParseSqueueOutput parses `squeue -h -j <id> -o %i|%T|%N|%S|%R` output.
func ParseSqueueOutput(stdout, jobID, remoteJobID string, observedAt time.Time) (ClusterJobStatus, bool, error) {
	for _, rawLine := range strings.Split(strings.TrimSpace(stdout), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 5)
		if len(parts) < 2 {
			return ClusterJobStatus{}, false, fmt.Errorf("%w: malformed squeue row %q", ErrInvalidClusterJob, line)
		}
		rid := strings.TrimSpace(parts[0])
		if remoteJobID != "" && rid != remoteJobID {
			continue
		}
		st := ClusterJobStatus{
			JobID:       jobID,
			RemoteJobID: rid,
			State:       ParseSlurmState(parts[1]),
			ObservedAt:  observedAt,
		}
		if len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" {
			st.NodeList = splitNodeList(parts[2])
		}
		if len(parts) >= 4 {
			st.StartedAt = parseSlurmTimestamp(parts[3])
		}
		if len(parts) >= 5 {
			st.Reason = strings.TrimSpace(parts[4])
		}
		return st, true, nil
	}
	return ClusterJobStatus{}, false, nil
}

// ParseSacctOutput parses `sacct -n -P -X -j <id> --format=JobIDRaw,State,ExitCode,NodeList,Start,End,Reason`.
func ParseSacctOutput(stdout, jobID, remoteJobID string, observedAt time.Time) (ClusterJobStatus, bool, error) {
	for _, rawLine := range strings.Split(strings.TrimSpace(stdout), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 {
			return ClusterJobStatus{}, false, fmt.Errorf("%w: malformed sacct row %q", ErrInvalidClusterJob, line)
		}
		rid := strings.TrimSpace(parts[0])
		if remoteJobID != "" && rid != remoteJobID {
			continue
		}
		st := ClusterJobStatus{
			JobID:       jobID,
			RemoteJobID: rid,
			State:       ParseSlurmState(parts[1]),
			ObservedAt:  observedAt,
		}
		if len(parts) >= 3 {
			st.ExitCode = parseSlurmExitCode(parts[2])
		}
		if len(parts) >= 4 && strings.TrimSpace(parts[3]) != "" {
			st.NodeList = splitNodeList(parts[3])
		}
		if len(parts) >= 5 {
			st.StartedAt = parseSlurmTimestamp(parts[4])
		}
		if len(parts) >= 6 {
			st.FinishedAt = parseSlurmTimestamp(parts[5])
		}
		if len(parts) >= 7 {
			st.Reason = strings.TrimSpace(parts[6])
		}
		return st, true, nil
	}
	return ClusterJobStatus{}, false, nil
}

func splitNodeList(raw string) []string {
	var out []string
	for _, item := range strings.Split(strings.TrimSpace(raw), ",") {
		if s := strings.TrimSpace(item); s != "" && s != "None" && s != "N/A" {
			out = append(out, s)
		}
	}
	return out
}

func parseSlurmExitCode(raw string) *int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if colon := strings.IndexByte(trimmed, ':'); colon >= 0 {
		trimmed = trimmed[:colon]
	}
	code, err := strconv.Atoi(trimmed)
	if err != nil {
		return nil
	}
	return &code
}

func parseSlurmTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" || s == "Unknown" || s == "N/A" || s == "None" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// OperationLookup is an optional interface implemented by runner journals that
// support idempotent operation_id lookup (such as journal.FileJournal).
type OperationLookup interface {
	GetByOperationID(ctx context.Context, opID string) (runner.JournalRecord, error)
}

// ClusterSchedulerOptions configures RemoteClusterScheduler.
type ClusterSchedulerOptions struct {
	Exec    RemoteExec
	Journal runner.Journal
	Now     func() time.Time
}

type submittedEntry struct {
	result     SubmitResult
	fenceToken uint64
}

// RemoteClusterScheduler implements ClusterScheduler for Slurm and direct remote
// jobs with operation_id deduplication and monotonic fence enforcement.
type RemoteClusterScheduler struct {
	exec    RemoteExec
	journal runner.Journal
	now     func() time.Time

	mu          sync.Mutex
	byOperation map[string]submittedEntry
	remoteByJob map[string]string
	jobByRemote map[string]string
}

var _ ClusterScheduler = (*RemoteClusterScheduler)(nil)

// NewRemoteClusterScheduler creates a RemoteClusterScheduler.
func NewRemoteClusterScheduler(opts ClusterSchedulerOptions) *RemoteClusterScheduler {
	if opts.Exec == nil {
		opts.Exec = SSHRemoteExec{}
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &RemoteClusterScheduler{
		exec:        opts.Exec,
		journal:     opts.Journal,
		now:         opts.Now,
		byOperation: make(map[string]submittedEntry),
		remoteByJob: make(map[string]string),
		jobByRemote: make(map[string]string),
	}
}

// Submit submits a validated ClusterJobSpec idempotently by OperationID.
func (s *RemoteClusterScheduler) Submit(ctx context.Context, spec ClusterJobSpec) (SubmitResult, error) {
	if err := spec.Validate(); err != nil {
		return SubmitResult{}, err
	}

	s.mu.Lock()
	if existing, ok := s.byOperation[spec.OperationID]; ok {
		s.mu.Unlock()
		res := existing.result
		res.Deduplicated = true
		return res, nil
	}
	s.mu.Unlock()

	if s.journal != nil {
		if lookup, ok := s.journal.(OperationLookup); ok {
			if rec, err := lookup.GetByOperationID(ctx, spec.OperationID); err == nil {
				s.mu.Lock()
				remoteID := s.remoteByJob[rec.JobID]
				s.mu.Unlock()
				if remoteID == "" {
					return SubmitResult{}, fmt.Errorf(
						"%w: operation %q (job %q) has no confirmed remote_job_id (state=%q)",
						ErrOperationReconcileRequired, rec.OperationID, rec.JobID, rec.State,
					)
				}
				return SubmitResult{
					JobID:        rec.JobID,
					OperationID:  rec.OperationID,
					RemoteJobID:  remoteID,
					State:        runnerStateToClusterState(rec.State),
					SubmittedAt:  rec.StartedAt,
					Deduplicated: true,
				}, nil
			}
		}
		if err := s.journal.Append(ctx, runner.JournalRecord{
			JobID:       spec.JobID,
			OperationID: spec.OperationID,
			FenceToken:  spec.FenceToken,
			StartedAt:   s.now(),
			State:       runner.JobStarting,
		}); err != nil {
			return SubmitResult{}, err
		}
	}

	var (
		remoteJobID string
		initState   ClusterJobState
	)
	switch spec.Scheduler {
	case SchedulerSlurm:
		script, err := RenderSbatchScript(spec)
		if err != nil {
			return SubmitResult{}, err
		}
		out, stderr, err := s.exec.Exec(
			ctx, spec.Endpoint, []string{"sbatch", "--parsable"}, strings.NewReader(script),
		)
		if err != nil {
			msg := strings.TrimSpace(string(stderr))
			if msg != "" {
				return SubmitResult{}, fmt.Errorf("remote: sbatch submit %s: %w (%s)", spec.JobID, err, msg)
			}
			return SubmitResult{}, fmt.Errorf("remote: sbatch submit %s: %w", spec.JobID, err)
		}
		id, err := ParseSbatchOutput(string(out))
		if err != nil {
			return SubmitResult{}, err
		}
		remoteJobID = id
		initState = ClusterStatePending

	case SchedulerDirectRemote:
		argv := spec.Job.Argv
		if spec.Job.Shell {
			argv = []string{"/bin/sh", "-c", spec.Job.Argv[0]}
		}
		var stdin io.Reader
		if len(spec.Job.Stdin) > 0 {
			stdin = bytes.NewReader(spec.Job.Stdin)
		}
		out, stderr, err := s.exec.Exec(ctx, spec.Endpoint, argv, stdin)
		if err != nil {
			msg := strings.TrimSpace(string(stderr))
			if msg != "" {
				return SubmitResult{}, fmt.Errorf("remote: direct submit %s: %w (%s)", spec.JobID, err, msg)
			}
			return SubmitResult{}, fmt.Errorf("remote: direct submit %s: %w", spec.JobID, err)
		}
		id := strings.TrimSpace(string(out))
		if !isSafeToken(id) {
			id = spec.JobID
		}
		remoteJobID = id
		initState = ClusterStateRunning

	default:
		return SubmitResult{}, fmt.Errorf("%w: unsupported scheduler %q", ErrInvalidClusterJob, spec.Scheduler)
	}

	res := SubmitResult{
		JobID:       spec.JobID,
		OperationID: spec.OperationID,
		RemoteJobID: remoteJobID,
		State:       initState,
		SubmittedAt: s.now(),
	}
	s.mu.Lock()
	s.byOperation[spec.OperationID] = submittedEntry{result: res, fenceToken: spec.FenceToken}
	s.remoteByJob[spec.JobID] = remoteJobID
	s.jobByRemote[remoteJobID] = spec.JobID
	s.mu.Unlock()
	return res, nil
}

// PollStatus queries Slurm squeue and falls back to sacct for completed jobs.
// Missing records return ClusterStateUnknown (never guessing success).
func (s *RemoteClusterScheduler) PollStatus(
	ctx context.Context,
	endpoint EndpointSpec,
	remoteJobID string,
) (ClusterJobStatus, error) {
	if err := endpoint.Validate(); err != nil {
		return ClusterJobStatus{}, err
	}
	if !isSafeToken(remoteJobID) {
		return ClusterJobStatus{}, fmt.Errorf("%w: invalid remote_job_id %q", ErrInvalidClusterJob, remoteJobID)
	}
	s.mu.Lock()
	jobID := s.jobByRemote[remoteJobID]
	s.mu.Unlock()
	now := s.now()

	squeueArgv := []string{"squeue", "-h", "-j", remoteJobID, "-o", "%i|%T|%N|%S|%R"}
	if out, _, err := s.exec.Exec(ctx, endpoint, squeueArgv, nil); err == nil {
		if st, found, parseErr := ParseSqueueOutput(string(out), jobID, remoteJobID, now); parseErr != nil {
			return ClusterJobStatus{}, parseErr
		} else if found {
			return st, nil
		}
	}

	sacctArgv := []string{
		"sacct", "-n", "-P", "-X", "-j", remoteJobID,
		"--format=JobIDRaw,State,ExitCode,NodeList,Start,End,Reason",
	}
	out, stderr, err := s.exec.Exec(ctx, endpoint, sacctArgv, nil)
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg != "" {
			return ClusterJobStatus{}, fmt.Errorf("remote: poll %s: %w (%s)", remoteJobID, err, msg)
		}
		return ClusterJobStatus{}, fmt.Errorf("remote: poll %s: %w", remoteJobID, err)
	}
	st, found, err := ParseSacctOutput(string(out), jobID, remoteJobID, now)
	if err != nil {
		return ClusterJobStatus{}, err
	}
	if !found {
		return ClusterJobStatus{
			JobID:       jobID,
			RemoteJobID: remoteJobID,
			State:       ClusterStateUnknown,
			Reason:      "job absent from squeue and sacct",
			ObservedAt:  now,
		}, nil
	}
	return st, nil
}

// Cancel performs fenced cancellation of a remote Slurm job via scancel.
func (s *RemoteClusterScheduler) Cancel(ctx context.Context, req CancelRequest) (CancelResult, error) {
	if err := req.Validate(); err != nil {
		return CancelResult{}, err
	}
	var existingRec runner.JournalRecord
	hasLocal := false
	if s.journal != nil {
		rec, err := s.journal.Get(ctx, req.JobID)
		if err == nil {
			hasLocal = true
			existingRec = rec
			if rec.State.Terminal() {
				return CancelResult{
					JobID:       req.JobID,
					RemoteJobID: req.RemoteJobID,
					Cancelled:   rec.State == runner.JobCancelled,
					State:       runnerStateToClusterState(rec.State),
				}, nil
			}
			if req.FenceToken < rec.FenceToken {
				return CancelResult{}, fmt.Errorf(
					"%w: cancel fence %d < %d for job %q",
					runner.ErrStaleFence, req.FenceToken, rec.FenceToken, req.JobID,
				)
			}
		} else if !errors.Is(err, runner.ErrJobNotFound) {
			return CancelResult{}, err
		}
	}

	_, stderr, err := s.exec.Exec(ctx, req.Endpoint, []string{"scancel", req.RemoteJobID}, nil)
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg != "" {
			return CancelResult{}, fmt.Errorf("remote: scancel %s: %w (%s)", req.RemoteJobID, err, msg)
		}
		return CancelResult{}, fmt.Errorf("remote: scancel %s: %w", req.RemoteJobID, err)
	}

	if s.journal != nil && hasLocal {
		cancelled := cloneJournalRecord(existingRec)
		cancelled.FenceToken = req.FenceToken
		cancelled.State = runner.JobCancelled
		cancelled.ExitCode = nil
		if err := s.journal.Append(ctx, cancelled); err != nil {
			return CancelResult{}, err
		}
	}

	return CancelResult{
		JobID:       req.JobID,
		RemoteJobID: req.RemoteJobID,
		Cancelled:   true,
		State:       ClusterStateCancelled,
	}, nil
}

// RemoteJobIDFor returns the tracked remote scheduler job ID for a local JobID.
func (s *RemoteClusterScheduler) RemoteJobIDFor(jobID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.remoteByJob[jobID]
	return id, ok
}

func runnerStateToClusterState(s runner.JobState) ClusterJobState {
	switch s {
	case runner.JobStarting:
		return ClusterStatePending
	case runner.JobRunning:
		return ClusterStateRunning
	case runner.JobExited:
		return ClusterStateCompleted
	case runner.JobFailed:
		return ClusterStateFailed
	case runner.JobCancelled:
		return ClusterStateCancelled
	default:
		return ClusterStateUnknown
	}
}

// RemoteProcessInspector checks the live ProcessIdentity of a remote PID.
type RemoteProcessInspector interface {
	InspectRemotePID(ctx context.Context, endpoint EndpointSpec, pid int) (runner.ProcessIdentity, bool, error)
}

// RemoteProcessInspectorFunc adapts a function to RemoteProcessInspector.
type RemoteProcessInspectorFunc func(
	ctx context.Context,
	endpoint EndpointSpec,
	pid int,
) (runner.ProcessIdentity, bool, error)

// InspectRemotePID invokes f(ctx, endpoint, pid).
func (f RemoteProcessInspectorFunc) InspectRemotePID(
	ctx context.Context,
	endpoint EndpointSpec,
	pid int,
) (runner.ProcessIdentity, bool, error) {
	return f(ctx, endpoint, pid)
}

// ReconcilerOptions configures RemoteJournalReconciler.
type ReconcilerOptions struct {
	Exec              RemoteExec
	RemoteJournalPath string
	Scheduler         ClusterScheduler
	RemoteJobIDs      func(jobID string) (string, bool)
	ProcessInspector  RemoteProcessInspector
	Now               func() time.Time
}

// RemoteJournalReconciler fetches remote runner journal snapshots + Slurm status
// and reconciles them into a local durable runner.Journal without PID reuse false
// positives or blind retries on ambiguous disconnect.
type RemoteJournalReconciler struct {
	exec        RemoteExec
	journalPath string
	scheduler   ClusterScheduler
	remoteJobs  func(string) (string, bool)
	inspector   RemoteProcessInspector
	now         func() time.Time
}

var _ JournalReconciler = (*RemoteJournalReconciler)(nil)

// NewRemoteJournalReconciler constructs a RemoteJournalReconciler.
func NewRemoteJournalReconciler(opts ReconcilerOptions) (*RemoteJournalReconciler, error) {
	if opts.RemoteJournalPath == "" {
		return nil, fmt.Errorf("%w: remote_journal_path is required", ErrInvalidReconcile)
	}
	if err := validatePOSIXAbsPath(opts.RemoteJournalPath); err != nil {
		return nil, fmt.Errorf("%w: remote_journal_path: %v", ErrInvalidReconcile, err)
	}
	if opts.Exec == nil {
		opts.Exec = SSHRemoteExec{}
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &RemoteJournalReconciler{
		exec:        opts.Exec,
		journalPath: opts.RemoteJournalPath,
		scheduler:   opts.Scheduler,
		remoteJobs:  opts.RemoteJobIDs,
		inspector:   opts.ProcessInspector,
		now:         opts.Now,
	}, nil
}

type remoteDiskRecord struct {
	Version          int             `json:"v"`
	JobID            string          `json:"job_id"`
	OperationID      string          `json:"operation_id,omitempty"`
	FenceToken       uint64          `json:"fence_token"`
	PID              int             `json:"pid,omitempty"`
	ProcessStartTime uint64          `json:"process_start_time,omitempty"`
	StartedAt        *time.Time      `json:"started_at,omitempty"`
	ExitCode         *int            `json:"exit_code,omitempty"`
	State            runner.JobState `json:"state"`
}

// ParseRemoteJournalJSONL replays a remote runner JSONL journal into the latest
// record per JobID, tolerating an incomplete trailing crash line.
func ParseRemoteJournalJSONL(data []byte) ([]runner.JournalRecord, error) {
	latest := make(map[string]runner.JournalRecord)
	reader := bufio.NewReader(bytes.NewReader(data))
	lineNum := 0
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) == 0 && errors.Is(err, io.EOF) {
			break
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: read remote journal line %d: %v", ErrInvalidReconcile, lineNum+1, err)
		}
		lineNum++
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			// Truncated trailing line from a crash; safely ignore tail.
			break
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			if errors.Is(err, io.EOF) {
				break
			}
			continue
		}
		var dr remoteDiskRecord
		if unmarshalErr := json.Unmarshal(trimmed, &dr); unmarshalErr != nil {
			if _, peekErr := reader.Peek(1); errors.Is(peekErr, io.EOF) {
				break
			}
			return nil, fmt.Errorf("%w: corrupt remote journal line %d: %v", ErrInvalidReconcile, lineNum, unmarshalErr)
		}
		if strings.TrimSpace(dr.JobID) == "" {
			return nil, fmt.Errorf("%w: remote journal line %d missing job_id", ErrInvalidReconcile, lineNum)
		}
		rec := runner.JournalRecord{
			JobID:            dr.JobID,
			OperationID:      dr.OperationID,
			FenceToken:       dr.FenceToken,
			PID:              dr.PID,
			ProcessStartTime: dr.ProcessStartTime,
			ExitCode:         cloneIntPtr(dr.ExitCode),
			State:            dr.State,
		}
		if dr.StartedAt != nil {
			rec.StartedAt = *dr.StartedAt
		}
		latest[rec.JobID] = rec
		if errors.Is(err, io.EOF) {
			break
		}
	}

	ids := make([]string, 0, len(latest))
	for id := range latest {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]runner.JournalRecord, 0, len(ids))
	for _, id := range ids {
		out = append(out, latest[id])
	}
	return out, nil
}

// FetchRemoteSnapshot reads the remote runner journal over the authenticated
// endpoint and verifies live remote PID+StartTime identities when an inspector
// is configured.
func (r *RemoteJournalReconciler) FetchRemoteSnapshot(
	ctx context.Context,
	endpoint EndpointSpec,
) (RemoteJournalSnapshot, error) {
	if err := endpoint.Validate(); err != nil {
		return RemoteJournalSnapshot{}, err
	}
	const readJournalScript = `set -eu
path="$1"
if [ ! -f "$path" ]; then
  exit 0
fi
cat "$path"
`
	out, stderr, err := r.exec.Exec(
		ctx,
		endpoint,
		[]string{"/bin/sh", "-c", readJournalScript, "neowarp-journal-fetch", r.journalPath},
		nil,
	)
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg != "" {
			return RemoteJournalSnapshot{}, fmt.Errorf("remote: fetch journal from %s: %w (%s)", endpoint.HostID, err, msg)
		}
		return RemoteJournalSnapshot{}, fmt.Errorf("remote: fetch journal from %s: %w", endpoint.HostID, err)
	}

	records, err := ParseRemoteJournalJSONL(out)
	if err != nil {
		return RemoteJournalSnapshot{}, err
	}

	// Verify live remote PID+StartTime to prevent PID reuse false positives.
	if r.inspector != nil {
		for i := range records {
			if records[i].State != runner.JobRunning {
				continue
			}
			wantID := records[i].Identity()
			if wantID.PID <= 0 || wantID.StartTime == 0 {
				records[i].State = runner.JobLost
				records[i].ExitCode = nil
				continue
			}
			liveID, alive, inspectErr := r.inspector.InspectRemotePID(ctx, endpoint, wantID.PID)
			if inspectErr != nil {
				return RemoteJournalSnapshot{}, fmt.Errorf(
					"remote: inspect pid %d on %s: %w", wantID.PID, endpoint.HostID, inspectErr,
				)
			}
			if !alive {
				records[i].State = runner.JobLost
				records[i].ExitCode = nil
			} else if !wantID.Same(liveID) {
				// Record the observed PID start time so ReconcileJournal detects
				// identity divergence and marks the job lost + conflicted.
				records[i].ProcessStartTime = liveID.StartTime
			}
		}
	}

	return RemoteJournalSnapshot{
		HostID:     endpoint.HostID,
		CapturedAt: r.now(),
		Records:    records,
	}, nil
}

// Reconcile fetches the remote snapshot and optional Slurm statuses, runs
// ReconcileJournal (plus operation_id alignment checks), and durably appends
// safe state transitions to local.
func (r *RemoteJournalReconciler) Reconcile(
	ctx context.Context,
	endpoint EndpointSpec,
	local runner.Journal,
) (ReconcileReport, error) {
	if err := endpoint.Validate(); err != nil {
		return ReconcileReport{}, err
	}
	if local == nil {
		return ReconcileReport{}, fmt.Errorf("%w: local journal is required", ErrInvalidReconcile)
	}

	unfinished, err := local.ListUnfinished(ctx)
	if err != nil {
		return ReconcileReport{}, err
	}

	snapshot, err := r.FetchRemoteSnapshot(ctx, endpoint)
	if err != nil {
		return ReconcileReport{}, err
	}

	// Populate cluster status for unfinished jobs mapped to remote scheduler IDs.
	if r.scheduler != nil && r.remoteJobs != nil {
		for _, rec := range unfinished {
			if remoteJobID, ok := r.remoteJobs(rec.JobID); ok && remoteJobID != "" {
				st, pollErr := r.scheduler.PollStatus(ctx, endpoint, remoteJobID)
				if pollErr == nil {
					st.JobID = rec.JobID
					if snapshot.ClusterStatuses == nil {
						snapshot.ClusterStatuses = make(map[string]ClusterJobStatus)
					}
					snapshot.ClusterStatuses[rec.JobID] = st
				}
			}
		}
	}

	// Include local terminal records for any JobIDs present in remote snapshot so
	// ReconcileJournal enforces terminal-state non-regression.
	localByID := make(map[string]runner.JournalRecord, len(unfinished))
	for _, rec := range unfinished {
		localByID[rec.JobID] = rec
	}
	for _, rRec := range snapshot.Records {
		if _, exists := localByID[rRec.JobID]; exists {
			continue
		}
		if lRec, getErr := local.Get(ctx, rRec.JobID); getErr == nil {
			localByID[lRec.JobID] = lRec
		}
	}
	localRecords := make([]runner.JournalRecord, 0, len(localByID))
	for _, rec := range localByID {
		localRecords = append(localRecords, rec)
	}

	report, err := ReconcileJournal(localRecords, snapshot)
	if err != nil {
		return ReconcileReport{}, err
	}

	// Guard against operation_id mismatch for the same job_id before mutating local journal.
	for i := range report.Entries {
		entry := &report.Entries[i]
		if entry.LocalRecord != nil && entry.RemoteRecord != nil &&
			entry.LocalRecord.OperationID != "" && entry.RemoteRecord.OperationID != "" &&
			entry.LocalRecord.OperationID != entry.RemoteRecord.OperationID {
			entry.Action = ReconcileFenceConflict
			entry.MergedRecord = nil
			entry.Reason = fmt.Sprintf(
				"operation_id mismatch: local %q != remote %q",
				entry.LocalRecord.OperationID, entry.RemoteRecord.OperationID,
			)
			report.HasConflicts = true
			continue
		}
		if (entry.Action == ReconcileAdvanceState || entry.Action == ReconcileMarkLost) &&
			entry.MergedRecord != nil {
			merged := cloneJournalRecord(*entry.MergedRecord)
			if merged.State != runner.JobExited {
				merged.ExitCode = nil
			}
			if appendErr := local.Append(ctx, merged); appendErr != nil {
				if errors.Is(appendErr, runner.ErrJobFinished) {
					entry.Action = ReconcileTerminalMismatch
					entry.Reason = appendErr.Error()
					report.HasConflicts = true
				} else if errors.Is(appendErr, runner.ErrStaleFence) {
					entry.Action = ReconcileFenceConflict
					entry.Reason = appendErr.Error()
					report.HasConflicts = true
				} else {
					return report, appendErr
				}
			}
		}
	}
	return report, nil
}

// HandleAmbiguousDisconnect transitions an ambiguous mid-flight remote transport
// disconnect into reconciliation rather than blind retry. When remote state is
// unreachable, unfinished local jobs are never retried blindly and (when
// markLostOnUnreachable is true) are transitioned to runner.JobLost (outcome_unknown).
func (r *RemoteJournalReconciler) HandleAmbiguousDisconnect(
	ctx context.Context,
	endpoint EndpointSpec,
	local runner.Journal,
	disconnectErr error,
	markLostOnUnreachable bool,
) (DisconnectResult, error) {
	if err := endpoint.Validate(); err != nil {
		return DisconnectResult{}, err
	}
	if local == nil {
		return DisconnectResult{}, fmt.Errorf("%w: local journal is required", ErrInvalidReconcile)
	}

	report, err := r.Reconcile(ctx, endpoint, local)
	if err == nil {
		return DisconnectResult{
			HostID:            endpoint.HostID,
			Disposition:       DisconnectReconciled,
			ShouldBlindRetry:  false,
			RequiresReconcile: report.HasConflicts,
			Report:            &report,
			Cause:             errString(disconnectErr),
		}, nil
	}

	res := DisconnectResult{
		HostID:            endpoint.HostID,
		Disposition:       DisconnectOutcomeUnknown,
		ShouldBlindRetry:  false,
		RequiresReconcile: true,
		Cause:             fmt.Sprintf("disconnect (%s); reconcile failed: %v", errString(disconnectErr), err),
	}
	if !markLostOnUnreachable {
		return res, nil
	}

	unfinished, listErr := local.ListUnfinished(ctx)
	if listErr != nil {
		return res, listErr
	}
	for _, rec := range unfinished {
		lost := cloneJournalRecord(rec)
		lost.State = runner.JobLost
		lost.ExitCode = nil
		if appendErr := local.Append(ctx, lost); appendErr != nil && !errors.Is(appendErr, runner.ErrJobFinished) {
			return res, appendErr
		}
		res.MarkedLostJobIDs = append(res.MarkedLostJobIDs, rec.JobID)
	}
	sort.Strings(res.MarkedLostJobIDs)
	return res, nil
}

func errString(err error) string {
	if err == nil {
		return "transport disconnected"
	}
	return err.Error()
}
