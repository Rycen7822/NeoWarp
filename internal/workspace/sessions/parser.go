package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

const (
	// MaxReadBytes caps each incremental read batch (4 MiB).
	MaxReadBytes int64 = 4 << 20
	// CheckpointBytes is the trailing byte slice verified before Cursor.Offset.
	CheckpointBytes = 256
	// HeaderFingerprintBytes is the leading byte slice verified at offset 0 to
	// detect in-place transcript replacement.
	HeaderFingerprintBytes = 256
	// maxFinalReadBatches bounds draining on FinalRead against hostile/unbounded files.
	maxFinalReadBatches = 16
)

// ObservationKind classifies an incremental transcript parser event.
type ObservationKind uint8

const (
	ObservationRequest ObservationKind = iota + 1
	ObservationReset
	ObservationIncomplete
	ObservationChange
)

// Observation is a single event emitted by TranscriptReader.Read / FinalRead.
type Observation struct {
	Kind   ObservationKind
	Change domain.ToolChange
}

// Cursor stores the incremental reading checkpoint and tool state across reads.
type Cursor struct {
	FullBatch   bool
	Offset      int64
	skipPartial bool
	checkpoint  []byte
	header      []byte
	modTime     time.Time
	fileInfo    os.FileInfo
	initialized bool
	tools       *ToolTracker
}

// TranscriptReader performs bounded incremental JSONL transcript parsing for a
// single provider session file.
type TranscriptReader struct {
	path     string
	provider domain.Provider
	cursor   Cursor
}

// NewTranscriptReader constructs an incremental JSONL reader for path and provider.
func NewTranscriptReader(path string, provider domain.Provider) *TranscriptReader {
	return &TranscriptReader{
		path:     path,
		provider: provider,
		cursor: Cursor{
			tools: NewToolTracker(),
		},
	}
}

// Cursor returns a copy of the current reader offset/batch metadata.
func (r *TranscriptReader) Cursor() Cursor {
	cp := r.cursor
	cp.checkpoint = append([]byte(nil), r.cursor.checkpoint...)
	cp.header = append([]byte(nil), r.cursor.header...)
	return cp
}

// Read incrementally reads newly appended complete JSONL lines from the transcript.
// Incomplete trailing lines (without '\n') are NOT consumed so the cursor never
// advances past an in-flight partial write. Corrupt complete lines emit
// ObservationIncomplete without losing subsequent records. Truncation, inode/file
// replacement, or header/checkpoint mismatch emits ObservationReset and restarts
// from a bounded tail window.
func (r *TranscriptReader) Read() ([]Observation, error) {
	return r.readOnce(false)
}

// FinalRead drains remaining complete batches on session close and parses any
// final unterminated JSON line left at EOF after the provider process exits.
// If the trailing unterminated line is valid JSON, it is observed and consumed;
// if it is truncated/corrupt JSON, ObservationIncomplete is emitted without
// advancing past the corrupt bytes.
func (r *TranscriptReader) FinalRead() ([]Observation, error) {
	var all []Observation
	for i := 0; i < maxFinalReadBatches; i++ {
		obs, err := r.readOnce(false)
		if err != nil {
			return all, err
		}
		all = append(all, obs...)
		if !r.cursor.FullBatch {
			break
		}
	}
	tailObs, err := r.readOnce(true)
	if err != nil {
		return all, err
	}
	all = append(all, tailObs...)
	return all, nil
}

func (r *TranscriptReader) readOnce(consumeEOFLine bool) ([]Observation, error) {
	f, err := os.Open(r.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	length := info.Size()
	modTime := info.ModTime()

	var observations []Observation
	if !r.cursor.initialized {
		if err := r.initTail(f, info, length); err != nil {
			return nil, err
		}
	} else {
		needReset, err := r.detectReset(f, info, length, modTime)
		if err != nil {
			return nil, err
		}
		if needReset {
			if err := r.initTail(f, info, length); err != nil {
				return nil, err
			}
			observations = append(observations, Observation{Kind: ObservationReset})
		} else if length == r.cursor.Offset {
			r.cursor.FullBatch = false
			return observations, nil
		}
	}

	r.cursor.modTime = modTime
	r.cursor.fileInfo = info
	if err := r.refreshHeaderFingerprint(f, length); err != nil {
		return nil, err
	}

	if _, err := f.Seek(r.cursor.Offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxReadBytes))
	if err != nil {
		return nil, err
	}
	r.cursor.FullBatch = int64(len(data)) == MaxReadBytes

	consumed := 0
	for i, b := range data {
		if b != '\n' {
			continue
		}
		line := bytes.TrimSuffix(data[consumed:i], []byte{'\r'})
		consumed = i + 1
		if r.cursor.skipPartial {
			r.cursor.skipPartial = false
			continue
		}
		if len(line) == 0 {
			continue
		}
		r.processLine(line, &observations)
	}

	if consumed == 0 && r.cursor.FullBatch {
		// Skip an oversized single line (> MaxReadBytes) incrementally; never stall forever.
		r.cursor.skipPartial = true
		consumed = len(data)
		appendIncomplete(&observations)
	} else if consumeEOFLine && !r.cursor.FullBatch && consumed < len(data) {
		// FinalRead on session close: attempt to parse any final unterminated JSON line.
		tail := bytes.TrimSpace(data[consumed:])
		if len(tail) > 0 && !r.cursor.skipPartial {
			var record map[string]any
			if err := json.Unmarshal(tail, &record); err == nil {
				r.observeRecord(record, &observations)
				consumed = len(data)
			} else {
				appendIncomplete(&observations)
			}
		} else if len(tail) == 0 {
			consumed = len(data)
		}
	}

	if consumed > 0 {
		start := consumed - CheckpointBytes
		if start < 0 {
			start = 0
		}
		r.cursor.checkpoint = append(r.cursor.checkpoint[:0], data[start:consumed]...)
		r.cursor.Offset += int64(consumed)
	}

	return observations, nil
}

func (r *TranscriptReader) initTail(f *os.File, info os.FileInfo, length int64) error {
	var offset int64
	if length > MaxReadBytes {
		offset = length - MaxReadBytes
	}
	skipPartial := false
	if offset > 0 {
		var prev [1]byte
		if _, err := f.ReadAt(prev[:], offset-1); err != nil {
			return err
		}
		skipPartial = prev[0] != '\n'
	}
	r.cursor = Cursor{
		Offset:      offset,
		skipPartial: skipPartial,
		modTime:     info.ModTime(),
		fileInfo:    info,
		initialized: true,
		tools:       NewToolTracker(),
	}
	return r.refreshHeaderFingerprint(f, length)
}

func (r *TranscriptReader) refreshHeaderFingerprint(f *os.File, length int64) error {
	want := int64(HeaderFingerprintBytes)
	if length < want {
		want = length
	}
	if want == 0 {
		r.cursor.header = nil
		return nil
	}
	if int64(len(r.cursor.header)) == want {
		return nil
	}
	buf := make([]byte, want)
	if _, err := f.ReadAt(buf, 0); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	r.cursor.header = buf
	return nil
}

func (r *TranscriptReader) detectReset(f *os.File, info os.FileInfo, length int64, modTime time.Time) (bool, error) {
	if r.cursor.fileInfo != nil && !os.SameFile(r.cursor.fileInfo, info) {
		return true, nil
	}
	if length < r.cursor.Offset {
		return true, nil
	}
	if len(r.cursor.header) > 0 {
		if length < int64(len(r.cursor.header)) {
			return true, nil
		}
		hdr := make([]byte, len(r.cursor.header))
		if _, err := f.ReadAt(hdr, 0); err != nil {
			return false, err
		}
		if !bytes.Equal(hdr, r.cursor.header) {
			return true, nil
		}
	}
	if len(r.cursor.checkpoint) > 0 {
		chk := make([]byte, len(r.cursor.checkpoint))
		if _, err := f.ReadAt(chk, r.cursor.Offset-int64(len(chk))); err != nil {
			return false, err
		}
		if !bytes.Equal(chk, r.cursor.checkpoint) {
			return true, nil
		}
	}
	if length == r.cursor.Offset && !modTime.Equal(r.cursor.modTime) && len(r.cursor.checkpoint) > 0 {
		return true, nil
	}
	return false, nil
}

func (r *TranscriptReader) processLine(line []byte, observations *[]Observation) {
	var record map[string]any
	if err := json.Unmarshal(line, &record); err != nil {
		appendIncomplete(observations)
		return
	}
	r.observeRecord(record, observations)
}

func (r *TranscriptReader) observeRecord(record map[string]any, observations *[]Observation) {
	if isUserRequest(record, r.provider) {
		r.cursor.tools.NewRequest()
		*observations = append(*observations, Observation{Kind: ObservationRequest})
		return
	}
	changes := r.cursor.tools.Observe(record, r.provider)
	for _, ch := range changes {
		*observations = append(*observations, Observation{
			Kind:   ObservationChange,
			Change: ch,
		})
	}
	if r.cursor.tools.TakeLimited() {
		*observations = append(*observations, Observation{Kind: ObservationIncomplete})
	}
}

func appendIncomplete(observations *[]Observation) {
	if n := len(*observations); n > 0 && (*observations)[n-1].Kind == ObservationIncomplete {
		return
	}
	*observations = append(*observations, Observation{Kind: ObservationIncomplete})
}

func isUserRequest(record map[string]any, provider domain.Provider) bool {
	switch provider {
	case domain.ProviderCodex:
		if asString(record["type"]) != "event_msg" {
			return false
		}
		payload := asMap(record["payload"])
		if payload == nil || asString(payload["type"]) != "user_message" {
			return false
		}
		if kind, exists := payload["kind"]; exists && kind != nil && asString(kind) != "plain" {
			return false
		}
		return true
	case domain.ProviderPi:
		if asString(record["type"]) != "message" {
			return false
		}
		msg := asMap(record["message"])
		return msg != nil && asString(msg["role"]) == "user"
	case domain.ProviderClaude:
		if asString(record["type"]) != "user" {
			return false
		}
		msg := asMap(record["message"])
		if msg == nil || asString(msg["role"]) != "user" {
			return false
		}
		if isTrue(record["isMeta"]) || isTrue(record["isSidechain"]) || isTrue(record["isCompactSummary"]) ||
			asString(record["userType"]) == "external" {
			return false
		}
		content := msg["content"]
		if isString(content) {
			return true
		}
		parts := asSlice(content)
		if len(parts) == 0 {
			return false
		}
		for _, rawPart := range parts {
			part := asMap(rawPart)
			if part == nil {
				return false
			}
			pt := asString(part["type"])
			if pt != "text" && pt != "image" {
				return false
			}
		}
		return true
	default:
		return false
	}
}
