package gc

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

// DecisionAction indicates whether GC retained or evicted a checkpoint.
type DecisionAction string

const (
	ActionRetained DecisionAction = "retained"
	ActionEvicted  DecisionAction = "evicted"
)

// Valid reports whether a is a recognized checkpoint GC decision action.
func (a DecisionAction) Valid() bool {
	return a == ActionRetained || a == ActionEvicted
}

// CheckpointAuditRecord is an immutable structured audit event emitted for
// every retained and evicted checkpoint during a GC sweep.
type CheckpointAuditRecord struct {
	EventID        string         `json:"event_id"`
	SweepEventID   string         `json:"sweep_event_id"`
	RunID          string         `json:"run_id"`
	CheckpointID   string         `json:"checkpoint_id"`
	Action         DecisionAction `json:"action"`
	Reason         string         `json:"reason"`
	BytesRetained  int64          `json:"bytes_retained"`
	BytesReclaimed int64          `json:"bytes_reclaimed"`
	DryRun         bool           `json:"dry_run,omitempty"`
	Timestamp      time.Time      `json:"timestamp"`
}

// Validate checks that all mandatory fields on CheckpointAuditRecord are populated.
func (r CheckpointAuditRecord) Validate() error {
	if strings.TrimSpace(r.EventID) == "" || strings.TrimSpace(r.SweepEventID) == "" {
		return fmt.Errorf("%w: audit event_id and sweep_event_id are required", ErrAuditIntegrity)
	}
	if strings.TrimSpace(r.RunID) == "" || strings.TrimSpace(r.CheckpointID) == "" {
		return fmt.Errorf("%w: audit run_id and checkpoint_id are required", ErrAuditIntegrity)
	}
	if !r.Action.Valid() {
		return fmt.Errorf("%w: invalid action %q", ErrAuditIntegrity, r.Action)
	}
	if strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("%w: audit reason is required", ErrAuditIntegrity)
	}
	if r.BytesRetained < 0 || r.BytesReclaimed < 0 {
		return fmt.Errorf("%w: audit byte counts must be >= 0", ErrAuditIntegrity)
	}
	if r.Timestamp.IsZero() {
		return fmt.Errorf("%w: audit timestamp is required", ErrAuditIntegrity)
	}
	return nil
}

const (
	auditKindSweep      = "sweep"
	auditKindCheckpoint = "checkpoint"
	genesisPrevHash     = "0000000000000000000000000000000000000000000000000000000000000000"
)

// AuditEntry wraps a sweep-level or per-checkpoint GC audit event inside a
// hash-chained, tamper-evident immutable envelope.
type AuditEntry struct {
	Seq        int64                              `json:"seq"`
	Kind       string                             `json:"kind"`
	PrevHash   string                             `json:"prev_hash"`
	RecordHash string                             `json:"record_hash"`
	Sweep      *researchv1.CheckpointGCAuditEvent `json:"sweep,omitempty"`
	Checkpoint *CheckpointAuditRecord             `json:"checkpoint,omitempty"`
}

// AuditSink persists immutable GC sweep and per-checkpoint audit events.
type AuditSink interface {
	RecordSweep(sweep researchv1.CheckpointGCAuditEvent, decisions []CheckpointAuditRecord) error
}

// MemoryAuditLog stores immutable, hash-chained GC audit entries in memory.
type MemoryAuditLog struct {
	mu      sync.RWMutex
	entries []AuditEntry
}

// NewMemoryAuditLog creates an empty in-memory audit log.
func NewMemoryAuditLog() *MemoryAuditLog {
	return &MemoryAuditLog{}
}

// RecordSweep appends the sweep summary and every per-checkpoint decision as
// hash-chained immutable entries.
func (m *MemoryAuditLog) RecordSweep(
	sweep researchv1.CheckpointGCAuditEvent,
	decisions []CheckpointAuditRecord,
) error {
	if err := validateAuditBatch(sweep, decisions); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	prevHash := genesisPrevHash
	var nextSeq int64 = 1
	if n := len(m.entries); n > 0 {
		prevHash = m.entries[n-1].RecordHash
		nextSeq = m.entries[n-1].Seq + 1
	}

	batch, err := buildChainedEntries(nextSeq, prevHash, sweep, decisions)
	if err != nil {
		return err
	}
	m.entries = append(m.entries, batch...)
	return nil
}

// Entries returns a defensive copy of all recorded immutable audit entries.
func (m *MemoryAuditLog) Entries() []AuditEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AuditEntry, len(m.entries))
	for i, e := range m.entries {
		out[i] = cloneAuditEntry(e)
	}
	return out
}

// Decisions returns all recorded per-checkpoint audit records in emission order.
func (m *MemoryAuditLog) Decisions() []CheckpointAuditRecord {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []CheckpointAuditRecord
	for _, e := range m.entries {
		if e.Checkpoint != nil {
			out = append(out, *e.Checkpoint)
		}
	}
	return out
}

// VerifyIntegrity validates every record and hash-chain link in memory.
func (m *MemoryAuditLog) VerifyIntegrity() error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return verifyAuditEntries(m.entries)
}

// FileAuditLog is an append-only, hash-chained JSONL audit log for checkpoint GC.
type FileAuditLog struct {
	mu       sync.Mutex
	path     string
	lastSeq  int64
	lastHash string
}

// OpenFileAuditLog opens or initializes an append-only JSONL GC audit log at
// path and verifies existing chain integrity before accepting new events.
func OpenFileAuditLog(path string) (*FileAuditLog, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: audit log path is required", ErrInvalidSweep)
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("abs audit log path: %w", err)
	}
	log := &FileAuditLog{
		path:     absPath,
		lastHash: genesisPrevHash,
	}
	entries, err := readJSONLAuditEntries(absPath)
	if err != nil {
		return nil, err
	}
	if err := verifyAuditEntries(entries); err != nil {
		return nil, err
	}
	if n := len(entries); n > 0 {
		log.lastSeq = entries[n-1].Seq
		log.lastHash = entries[n-1].RecordHash
	}
	return log, nil
}

// Path returns the absolute path of the append-only JSONL audit file.
func (f *FileAuditLog) Path() string {
	return f.path
}

// RecordSweep appends the sweep and per-checkpoint audit entries atomically
// (O_APPEND + fsync) to the immutable JSONL audit file.
func (f *FileAuditLog) RecordSweep(
	sweep researchv1.CheckpointGCAuditEvent,
	decisions []CheckpointAuditRecord,
) error {
	if err := validateAuditBatch(sweep, decisions); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
		return fmt.Errorf("create audit log dir: %w", err)
	}

	batch, err := buildChainedEntries(f.lastSeq+1, f.lastHash, sweep, decisions)
	if err != nil {
		return err
	}

	var buf strings.Builder
	for _, entry := range batch {
		line, merr := json.Marshal(entry)
		if merr != nil {
			return fmt.Errorf("marshal audit entry: %w", merr)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}

	file, err := os.OpenFile(f.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open audit log: %w", err)
	}
	if _, err := file.WriteString(buf.String()); err != nil {
		_ = file.Close()
		return fmt.Errorf("append audit log: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync audit log: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close audit log: %w", err)
	}

	last := batch[len(batch)-1]
	f.lastSeq = last.Seq
	f.lastHash = last.RecordHash
	return nil
}

// ReadEntries reads all entries currently persisted in the audit file.
func (f *FileAuditLog) ReadEntries() ([]AuditEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return readJSONLAuditEntries(f.path)
}

// VerifyIntegrity reads the full JSONL audit file from disk and verifies
// sequence monotonicity, payload validity, and cryptographic hash chaining.
func (f *FileAuditLog) VerifyIntegrity() error {
	entries, err := f.ReadEntries()
	if err != nil {
		return err
	}
	return verifyAuditEntries(entries)
}

func validateAuditBatch(
	sweep researchv1.CheckpointGCAuditEvent,
	decisions []CheckpointAuditRecord,
) error {
	if err := sweep.Validate(); err != nil {
		return err
	}
	for _, d := range decisions {
		if err := d.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func buildChainedEntries(
	startSeq int64,
	prevHash string,
	sweep researchv1.CheckpointGCAuditEvent,
	decisions []CheckpointAuditRecord,
) ([]AuditEntry, error) {
	entries := make([]AuditEntry, 0, 1+len(decisions))

	sweepCopy := cloneSweepEvent(sweep)
	sweepEntry := AuditEntry{
		Seq:      startSeq,
		Kind:     auditKindSweep,
		PrevHash: prevHash,
		Sweep:    &sweepCopy,
	}
	h, err := computeAuditEntryHash(sweepEntry)
	if err != nil {
		return nil, err
	}
	sweepEntry.RecordHash = h
	entries = append(entries, sweepEntry)

	seq := startSeq + 1
	prev := h
	for _, d := range decisions {
		dCopy := d
		entry := AuditEntry{
			Seq:        seq,
			Kind:       auditKindCheckpoint,
			PrevHash:   prev,
			Checkpoint: &dCopy,
		}
		eh, err := computeAuditEntryHash(entry)
		if err != nil {
			return nil, err
		}
		entry.RecordHash = eh
		entries = append(entries, entry)
		seq++
		prev = eh
	}
	return entries, nil
}

func computeAuditEntryHash(e AuditEntry) (string, error) {
	var payload []byte
	var err error
	switch e.Kind {
	case auditKindSweep:
		if e.Sweep == nil {
			return "", fmt.Errorf("%w: missing sweep payload at seq %d", ErrAuditIntegrity, e.Seq)
		}
		payload, err = json.Marshal(e.Sweep)
	case auditKindCheckpoint:
		if e.Checkpoint == nil {
			return "", fmt.Errorf("%w: missing checkpoint payload at seq %d", ErrAuditIntegrity, e.Seq)
		}
		payload, err = json.Marshal(e.Checkpoint)
	default:
		return "", fmt.Errorf("%w: unknown audit entry kind %q", ErrAuditIntegrity, e.Kind)
	}
	if err != nil {
		return "", err
	}

	h := sha256.New()
	_, _ = h.Write([]byte(strconv.FormatInt(e.Seq, 10)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(e.Kind))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(e.PrevHash))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(payload)
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyAuditEntries(entries []AuditEntry) error {
	expectedPrev := genesisPrevHash
	for i, e := range entries {
		wantSeq := int64(i + 1)
		if e.Seq != wantSeq {
			return fmt.Errorf("%w: expected seq %d, got %d", ErrAuditIntegrity, wantSeq, e.Seq)
		}
		if e.PrevHash != expectedPrev {
			return fmt.Errorf("%w: broken prev_hash at seq %d", ErrAuditIntegrity, e.Seq)
		}
		switch e.Kind {
		case auditKindSweep:
			if e.Sweep == nil || e.Checkpoint != nil {
				return fmt.Errorf("%w: malformed sweep entry at seq %d", ErrAuditIntegrity, e.Seq)
			}
			if err := e.Sweep.Validate(); err != nil {
				return fmt.Errorf("%w: invalid sweep event at seq %d: %v", ErrAuditIntegrity, e.Seq, err)
			}
		case auditKindCheckpoint:
			if e.Checkpoint == nil || e.Sweep != nil {
				return fmt.Errorf("%w: malformed checkpoint entry at seq %d", ErrAuditIntegrity, e.Seq)
			}
			if err := e.Checkpoint.Validate(); err != nil {
				return fmt.Errorf("%w: invalid checkpoint event at seq %d: %v", ErrAuditIntegrity, e.Seq, err)
			}
		default:
			return fmt.Errorf("%w: unknown entry kind %q at seq %d", ErrAuditIntegrity, e.Kind, e.Seq)
		}
		wantHash, err := computeAuditEntryHash(e)
		if err != nil {
			return err
		}
		if e.RecordHash != wantHash {
			return fmt.Errorf("%w: record_hash mismatch at seq %d", ErrAuditIntegrity, e.Seq)
		}
		expectedPrev = e.RecordHash
	}
	return nil
}

func readJSONLAuditEntries(path string) ([]AuditEntry, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("open audit log: %w", err)
	}
	defer file.Close()

	var entries []AuditEntry
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return nil, fmt.Errorf("%w: corrupt jsonl line %d: %v", ErrAuditIntegrity, lineNum, err)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan audit log: %w", err)
	}
	return entries, nil
}

func cloneSweepEvent(e researchv1.CheckpointGCAuditEvent) researchv1.CheckpointGCAuditEvent {
	cp := e
	cp.KeptCheckpointIDs = append([]string(nil), e.KeptCheckpointIDs...)
	cp.PrunedCheckpointIDs = append([]string(nil), e.PrunedCheckpointIDs...)
	return cp
}

func cloneAuditEntry(e AuditEntry) AuditEntry {
	cp := e
	if e.Sweep != nil {
		s := cloneSweepEvent(*e.Sweep)
		cp.Sweep = &s
	}
	if e.Checkpoint != nil {
		c := *e.Checkpoint
		cp.Checkpoint = &c
	}
	return cp
}
