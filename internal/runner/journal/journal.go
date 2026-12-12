package journal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

const recordFormatVersion = 1

var (
	// ErrInvalidRecord reports a JournalRecord missing required fields or carrying an invalid state.
	ErrInvalidRecord = errors.New("journal: invalid record")
	// ErrCorruptJournal reports a corrupt record found before the trailing line during replay.
	ErrCorruptJournal = errors.New("journal: corrupt committed record")
	// ErrJournalClosed reports operations attempted after Close.
	ErrJournalClosed = errors.New("journal: closed")
)

// ProcessInspector queries the execution host for the live identity of a PID.
// When no live process owns pid (or it is already exited/zombie), Lookup
// returns (ProcessIdentity{}, false, nil).
type ProcessInspector interface {
	Lookup(ctx context.Context, pid int) (runner.ProcessIdentity, bool, error)
}

// ProcessInspectorFunc adapts a function to ProcessInspector.
type ProcessInspectorFunc func(ctx context.Context, pid int) (runner.ProcessIdentity, bool, error)

// Lookup invokes f(ctx, pid).
func (f ProcessInspectorFunc) Lookup(ctx context.Context, pid int) (runner.ProcessIdentity, bool, error) {
	return f(ctx, pid)
}

// OSProcessInspector returns the platform-native ProcessInspector.
func OSProcessInspector() ProcessInspector {
	return ProcessInspectorFunc(inspectOSProcess)
}

// InspectProcess returns the live OS ProcessIdentity for pid.
func InspectProcess(ctx context.Context, pid int) (runner.ProcessIdentity, bool, error) {
	return inspectOSProcess(ctx, pid)
}

// CurrentProcessIdentity returns the ProcessIdentity of the current process.
func CurrentProcessIdentity() (runner.ProcessIdentity, error) {
	id, alive, err := inspectOSProcess(context.Background(), os.Getpid())
	if err != nil {
		return runner.ProcessIdentity{}, err
	}
	if !alive {
		return runner.ProcessIdentity{PID: os.Getpid()}, nil
	}
	return id, nil
}

// ReconcileReport summarizes reconciliation of unfinished journal records
// against live OS process identities.
type ReconcileReport struct {
	// Running lists jobs verified alive via matching {PID, StartTime}.
	Running []runner.JournalRecord
	// Lost lists jobs transitioned to runner.JobLost (exited, missing, unknown
	// identity, or PID reused by a different process instance).
	Lost []runner.JournalRecord
	// PIDReused lists the subset of Lost where the OS PID was alive but carried
	// a different StartTime, proving ownership was NOT falsely claimed by PID.
	PIDReused []runner.JournalRecord
}

// Stats exposes journal replay and durability counters.
type Stats struct {
	Path           string
	Jobs           int
	Unfinished     int
	LinesReplayed  int
	TruncatedBytes int64
	SyncCount      uint64
}

type diskRecord struct {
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

func toDiskRecord(rec runner.JournalRecord) diskRecord {
	dr := diskRecord{
		Version:          recordFormatVersion,
		JobID:            rec.JobID,
		OperationID:      rec.OperationID,
		FenceToken:       rec.FenceToken,
		PID:              rec.PID,
		ProcessStartTime: rec.ProcessStartTime,
		State:            rec.State,
	}
	if !rec.StartedAt.IsZero() {
		t := rec.StartedAt.UTC()
		dr.StartedAt = &t
	}
	if rec.ExitCode != nil {
		code := *rec.ExitCode
		dr.ExitCode = &code
	}
	return dr
}

func (d diskRecord) toJournalRecord() runner.JournalRecord {
	rec := runner.JournalRecord{
		JobID:            d.JobID,
		OperationID:      d.OperationID,
		FenceToken:       d.FenceToken,
		PID:              d.PID,
		ProcessStartTime: d.ProcessStartTime,
		State:            d.State,
	}
	if d.StartedAt != nil {
		rec.StartedAt = *d.StartedAt
	}
	if d.ExitCode != nil {
		code := *d.ExitCode
		rec.ExitCode = &code
	}
	return rec
}

func cloneRecord(rec runner.JournalRecord) runner.JournalRecord {
	if rec.ExitCode != nil {
		code := *rec.ExitCode
		rec.ExitCode = &code
	}
	return rec
}

func validJobState(s runner.JobState) bool {
	switch s {
	case runner.JobStarting, runner.JobRunning,
		runner.JobExited, runner.JobFailed, runner.JobCancelled, runner.JobLost:
		return true
	}
	return false
}

func validateRecord(rec runner.JournalRecord) error {
	if rec.JobID == "" {
		return fmt.Errorf("%w: empty job id", ErrInvalidRecord)
	}
	if !validJobState(rec.State) {
		return fmt.Errorf("%w: unknown state %q", ErrInvalidRecord, rec.State)
	}
	if rec.ExitCode != nil && rec.State != runner.JobExited {
		return fmt.Errorf("%w: exit_code only allowed in exited state (got %q)", ErrInvalidRecord, rec.State)
	}
	return nil
}

func checkTransition(prev runner.JournalRecord, next runner.JournalRecord) error {
	if prev.State.Terminal() {
		return fmt.Errorf("%w: job %q already in terminal state %q", runner.ErrJobFinished, prev.JobID, prev.State)
	}
	if next.FenceToken < prev.FenceToken {
		return fmt.Errorf(
			"%w: job %q fence %d < %d",
			runner.ErrStaleFence, prev.JobID, next.FenceToken, prev.FenceToken,
		)
	}
	return nil
}

// FileJournal is an fsynced append-only JSONL implementation of runner.Journal.
type FileJournal struct {
	mu             sync.Mutex
	path           string
	file           *os.File
	closed         bool
	validOffset    int64
	linesReplayed  int
	truncatedBytes int64
	syncCount      uint64
	latest         map[string]runner.JournalRecord
	byOp           map[string]string
}

var _ runner.Journal = (*FileJournal)(nil)

// Open opens or creates the append-only JSONL journal at path, replaying all
// committed records and safely truncating any half-written trailing line left
// by a previous crash.
func Open(path string) (*FileJournal, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: empty journal path", ErrInvalidRecord)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("journal: mkdir %s: %w", dir, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("journal: open %s: %w", path, err)
	}

	j := &FileJournal{
		path:   path,
		file:   f,
		latest: make(map[string]runner.JournalRecord),
		byOp:   make(map[string]string),
	}
	if err := j.replayAndRecover(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return j, nil
}

func (j *FileJournal) replayAndRecover() error {
	info, err := j.file.Stat()
	if err != nil {
		return fmt.Errorf("journal: stat: %w", err)
	}
	fileSize := info.Size()
	if _, err := j.file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("journal: seek start: %w", err)
	}

	reader := bufio.NewReaderSize(j.file, 64<<10)
	var validOffset int64
	var lineNum int
	truncated := false

	for {
		raw, readErr := reader.ReadBytes('\n')
		if len(raw) == 0 && errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("journal: read line %d: %w", lineNum+1, readErr)
		}
		lineNum++

		// A line without a trailing '\n' is a half-written tail record from a crash.
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			truncated = true
			break
		}

		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			validOffset += int64(len(raw))
			if errors.Is(readErr, io.EOF) {
				break
			}
			continue
		}

		var dr diskRecord
		if err := json.Unmarshal(trimmed, &dr); err != nil {
			// If this corrupt line is the very last line of the file, treat it
			// as a torn trailing write and truncate back to validOffset.
			if isAtEOF(reader) {
				truncated = true
				break
			}
			return fmt.Errorf("%w: line %d: %v", ErrCorruptJournal, lineNum, err)
		}
		rec := dr.toJournalRecord()
		if err := validateRecord(rec); err != nil {
			if isAtEOF(reader) {
				truncated = true
				break
			}
			return fmt.Errorf("%w: line %d: %v", ErrCorruptJournal, lineNum, err)
		}

		j.applyLocked(rec)
		j.linesReplayed++
		validOffset += int64(len(raw))
		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	if truncated || validOffset < fileSize {
		if err := j.file.Truncate(validOffset); err != nil {
			return fmt.Errorf("journal: truncate tail to %d: %w", validOffset, err)
		}
		if err := j.file.Sync(); err != nil {
			return fmt.Errorf("journal: sync after truncate: %w", err)
		}
		j.truncatedBytes = fileSize - validOffset
		j.syncCount++
	}
	if _, err := j.file.Seek(validOffset, io.SeekStart); err != nil {
		return fmt.Errorf("journal: seek end %d: %w", validOffset, err)
	}
	j.validOffset = validOffset
	return nil
}

func isAtEOF(r *bufio.Reader) bool {
	_, err := r.Peek(1)
	return errors.Is(err, io.EOF)
}

// ParseJSONL replays an in-memory runner JSONL journal into the latest valid
// record per JobID (sorted by JobID), tolerating an incomplete trailing line.
func ParseJSONL(data []byte) ([]runner.JournalRecord, error) {
	latest := make(map[string]runner.JournalRecord)
	reader := bufio.NewReader(bytes.NewReader(data))
	lineNum := 0
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) == 0 && errors.Is(err, io.EOF) {
			break
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read journal line %d: %w", lineNum+1, err)
		}
		lineNum++
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			break
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			if errors.Is(err, io.EOF) {
				break
			}
			continue
		}
		var dr diskRecord
		if unmarshalErr := json.Unmarshal(trimmed, &dr); unmarshalErr != nil {
			if isAtEOF(reader) {
				break
			}
			return nil, fmt.Errorf("%w: line %d: %v", ErrCorruptJournal, lineNum, unmarshalErr)
		}
		rec := dr.toJournalRecord()
		if valErr := validateRecord(rec); valErr != nil {
			if isAtEOF(reader) {
				break
			}
			return nil, fmt.Errorf("%w: line %d: %v", ErrCorruptJournal, lineNum, valErr)
		}
		latest[rec.JobID] = rec
		if errors.Is(err, io.EOF) {
			break
		}
	}

	out := make([]runner.JournalRecord, 0, len(latest))
	for _, rec := range latest {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].JobID < out[j].JobID })
	return out, nil
}

func (j *FileJournal) applyLocked(rec runner.JournalRecord) {
	stored := cloneRecord(rec)
	j.latest[stored.JobID] = stored
	if stored.OperationID != "" {
		j.byOp[stored.OperationID] = stored.JobID
	}
}

// Append durably appends rec to the JSONL journal and fsyncs before returning.
// It rejects writes after a terminal state with runner.ErrJobFinished and
// rejects stale FenceTokens lower than the job's latest record with
// runner.ErrStaleFence.
func (j *FileJournal) Append(ctx context.Context, rec runner.JournalRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateRecord(rec); err != nil {
		return err
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return ErrJournalClosed
	}
	if prev, ok := j.latest[rec.JobID]; ok {
		if err := checkTransition(prev, rec); err != nil {
			return err
		}
		if rec.OperationID == "" {
			rec.OperationID = prev.OperationID
		}
	}

	payload, err := json.Marshal(toDiskRecord(rec))
	if err != nil {
		return fmt.Errorf("journal: encode record: %w", err)
	}
	line := append(payload, '\n')

	if _, err := j.file.Seek(j.validOffset, io.SeekStart); err != nil {
		return fmt.Errorf("journal: seek %d: %w", j.validOffset, err)
	}
	if _, err := j.file.Write(line); err != nil {
		_ = j.file.Truncate(j.validOffset)
		_, _ = j.file.Seek(j.validOffset, io.SeekStart)
		return fmt.Errorf("journal: write: %w", err)
	}
	if err := j.file.Sync(); err != nil {
		_ = j.file.Truncate(j.validOffset)
		_, _ = j.file.Seek(j.validOffset, io.SeekStart)
		return fmt.Errorf("journal: fsync: %w", err)
	}

	j.validOffset += int64(len(line))
	j.syncCount++
	j.applyLocked(rec)
	return nil
}

// Get returns the latest committed record for jobID or runner.ErrJobNotFound.
func (j *FileJournal) Get(ctx context.Context, jobID string) (runner.JournalRecord, error) {
	if err := ctx.Err(); err != nil {
		return runner.JournalRecord{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return runner.JournalRecord{}, ErrJournalClosed
	}
	rec, ok := j.latest[jobID]
	if !ok {
		return runner.JournalRecord{}, runner.ErrJobNotFound
	}
	return cloneRecord(rec), nil
}

// GetByOperationID returns the latest committed record associated with opID or
// runner.ErrJobNotFound.
func (j *FileJournal) GetByOperationID(ctx context.Context, opID string) (runner.JournalRecord, error) {
	if err := ctx.Err(); err != nil {
		return runner.JournalRecord{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return runner.JournalRecord{}, ErrJournalClosed
	}
	jobID, ok := j.byOp[opID]
	if !ok {
		return runner.JournalRecord{}, runner.ErrJobNotFound
	}
	return cloneRecord(j.latest[jobID]), nil
}

// ListUnfinished returns the latest record of every non-terminal job, sorted by
// JobID for deterministic replay and reconciliation.
func (j *FileJournal) ListUnfinished(ctx context.Context) ([]runner.JournalRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil, ErrJournalClosed
	}
	out := make([]runner.JournalRecord, 0)
	for _, rec := range j.latest {
		if !rec.State.Terminal() {
			out = append(out, cloneRecord(rec))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].JobID < out[j].JobID })
	return out, nil
}

// Reconcile inspects every unfinished job against live OS process identities
// via inspector (defaulting to OSProcessInspector when nil). Ownership is
// confirmed ONLY when ProcessIdentity.Same matches both PID and StartTime;
// dead processes, unknown identities, and PID-reused processes are durably
// transitioned to runner.JobLost.
func (j *FileJournal) Reconcile(ctx context.Context, inspector ProcessInspector) (ReconcileReport, error) {
	return Reconcile(ctx, j, inspector)
}

// Stats returns a point-in-time snapshot of journal replay and sync counters.
func (j *FileJournal) Stats() Stats {
	j.mu.Lock()
	defer j.mu.Unlock()
	unfinished := 0
	for _, rec := range j.latest {
		if !rec.State.Terminal() {
			unfinished++
		}
	}
	return Stats{
		Path:           j.path,
		Jobs:           len(j.latest),
		Unfinished:     unfinished,
		LinesReplayed:  j.linesReplayed,
		TruncatedBytes: j.truncatedBytes,
		SyncCount:      j.syncCount,
	}
}

// Close syncs and closes the underlying journal file. Safe to call repeatedly.
func (j *FileJournal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	j.closed = true
	if j.file == nil {
		return nil
	}
	syncErr := j.file.Sync()
	closeErr := j.file.Close()
	j.file = nil
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// Reconcile checks every unfinished record in j against live process identities
// queried from inspector (defaulting to OSProcessInspector when nil). Any job
// whose exact {PID, StartTime} is not verified alive is marked runner.JobLost.
func Reconcile(ctx context.Context, j runner.Journal, inspector ProcessInspector) (ReconcileReport, error) {
	if inspector == nil {
		inspector = OSProcessInspector()
	}
	unfinished, err := j.ListUnfinished(ctx)
	if err != nil {
		return ReconcileReport{}, err
	}
	var rep ReconcileReport
	for _, rec := range unfinished {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		wantID := rec.Identity()
		if wantID.PID <= 0 || wantID.StartTime == 0 {
			lost, err := markLost(ctx, j, rec)
			if err != nil {
				return rep, err
			}
			rep.Lost = append(rep.Lost, lost)
			continue
		}

		liveID, alive, err := inspector.Lookup(ctx, wantID.PID)
		if err != nil {
			return rep, fmt.Errorf("journal: inspect pid %d for job %q: %w", wantID.PID, rec.JobID, err)
		}
		if alive && wantID.Same(liveID) {
			rep.Running = append(rep.Running, rec)
			continue
		}

		lost, err := markLost(ctx, j, rec)
		if err != nil {
			return rep, err
		}
		rep.Lost = append(rep.Lost, lost)
		if alive && !wantID.Same(liveID) {
			rep.PIDReused = append(rep.PIDReused, lost)
		}
	}
	return rep, nil
}

func markLost(ctx context.Context, j runner.Journal, prev runner.JournalRecord) (runner.JournalRecord, error) {
	lost := runner.JournalRecord{
		JobID:            prev.JobID,
		OperationID:      prev.OperationID,
		FenceToken:       prev.FenceToken,
		PID:              prev.PID,
		ProcessStartTime: prev.ProcessStartTime,
		StartedAt:        prev.StartedAt,
		State:            runner.JobLost,
	}
	if err := j.Append(ctx, lost); err != nil {
		if errors.Is(err, runner.ErrJobFinished) {
			cur, getErr := j.Get(ctx, prev.JobID)
			if getErr == nil {
				return cur, nil
			}
		}
		return runner.JournalRecord{}, err
	}
	return lost, nil
}

// MemoryJournal is an in-memory implementation of runner.Journal enforcing the
// same fencing and terminal-state invariants as FileJournal. It is used when
// neowarp-pty-runner runs in ephemeral mode without a configured journal file.
type MemoryJournal struct {
	mu     sync.Mutex
	latest map[string]runner.JournalRecord
	byOp   map[string]string
}

var _ runner.Journal = (*MemoryJournal)(nil)

// NewMemoryJournal returns an empty MemoryJournal.
func NewMemoryJournal() *MemoryJournal {
	return &MemoryJournal{
		latest: make(map[string]runner.JournalRecord),
		byOp:   make(map[string]string),
	}
}

// Append validates and records rec in memory with monotonic fencing and
// terminal-state enforcement.
func (m *MemoryJournal) Append(ctx context.Context, rec runner.JournalRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateRecord(rec); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if prev, ok := m.latest[rec.JobID]; ok {
		if err := checkTransition(prev, rec); err != nil {
			return err
		}
		if rec.OperationID == "" {
			rec.OperationID = prev.OperationID
		}
	}
	stored := cloneRecord(rec)
	m.latest[stored.JobID] = stored
	if stored.OperationID != "" {
		m.byOp[stored.OperationID] = stored.JobID
	}
	return nil
}

// Get returns the latest record for jobID or runner.ErrJobNotFound.
func (m *MemoryJournal) Get(ctx context.Context, jobID string) (runner.JournalRecord, error) {
	if err := ctx.Err(); err != nil {
		return runner.JournalRecord{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.latest[jobID]
	if !ok {
		return runner.JournalRecord{}, runner.ErrJobNotFound
	}
	return cloneRecord(rec), nil
}

// ListUnfinished returns all non-terminal records sorted by JobID.
func (m *MemoryJournal) ListUnfinished(ctx context.Context) ([]runner.JournalRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]runner.JournalRecord, 0)
	for _, rec := range m.latest {
		if !rec.State.Terminal() {
			out = append(out, cloneRecord(rec))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].JobID < out[j].JobID })
	return out, nil
}

// Reconcile reconciles unfinished records in m using inspector.
func (m *MemoryJournal) Reconcile(ctx context.Context, inspector ProcessInspector) (ReconcileReport, error) {
	return Reconcile(ctx, m, inspector)
}
