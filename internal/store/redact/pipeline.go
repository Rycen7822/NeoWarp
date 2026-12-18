package redact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// DefaultStreamMaxBufferBytes bounds single-line buffering in StreamWriter.
	DefaultStreamMaxBufferBytes = 64 * 1024
	// DefaultStreamOverlapBytes is the minimum tail overlap retained when a
	// newline-free stream exceeds DefaultStreamMaxBufferBytes.
	DefaultStreamOverlapBytes = 256
)

// Streaming pipeline sentinel errors.
var (
	ErrNilWriter    = errors.New("redact: destination io.Writer is nil")
	ErrNilPipeline  = errors.New("redact: redaction pipeline is nil")
	ErrWriterClosed = errors.New("redact: stream writer is closed")
)

// AuditAggregator accumulates non-sensitive redaction telemetry across one or
// more streams and structured payload calls. It never retains raw secrets.
type AuditAggregator struct {
	mu       sync.RWMutex
	total    AuditStats
	bySource map[SourceKind]AuditStats
}

// NewAuditAggregator creates a thread-safe AuditAggregator.
func NewAuditAggregator() *AuditAggregator {
	return &AuditAggregator{
		bySource: make(map[SourceKind]AuditStats),
	}
}

// Record merges stats into the overall and per-source counters.
func (a *AuditAggregator) Record(stats AuditStats) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	mergeAuditStats(&a.total, stats)
	if stats.Source != "" {
		cur := a.bySource[stats.Source]
		cur.Source = stats.Source
		mergeAuditStats(&cur, stats)
		a.bySource[stats.Source] = cur
	}
}

// Total returns a deep copy of cumulative redaction counters across all sources.
func (a *AuditAggregator) Total() AuditStats {
	if a == nil {
		return AuditStats{}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return cloneAuditStats(a.total)
}

// BySource returns a deep copy of cumulative counters keyed by SourceKind.
func (a *AuditAggregator) BySource() map[SourceKind]AuditStats {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make(map[SourceKind]AuditStats, len(a.bySource))
	for k, v := range a.bySource {
		out[k] = cloneAuditStats(v)
	}
	return out
}

// StreamWriterOptions configures a streaming secret-redacting io.WriteCloser.
type StreamWriterOptions struct {
	// MaxBufferBytes caps buffered bytes for newline-free streams (default 64 KiB).
	MaxBufferBytes int
	// OverlapBytes sets the tail retention window for newline-free flushes.
	OverlapBytes int
	// Aggregator optionally receives incremental audit stats on each flush.
	Aggregator *AuditAggregator
}

// StreamWriter wraps an io.Writer to redact secrets on the fly before bytes
// reach disk, logs, or persistence sinks. It buffers line-by-line (and holds
// multi-line PEM private key blocks intact) so secrets split across arbitrary
// Write chunk boundaries never leak partial suffixes or break UTF-8 runes.
type StreamWriter struct {
	pipeline       *Pipeline
	dst            io.Writer
	source         SourceKind
	maxBufferBytes int
	overlapBytes   int
	aggregator     *AuditAggregator

	mu             sync.Mutex
	buf            []byte
	inPEM          bool
	suppressingPEM bool
	closed         bool
	stats          AuditStats
}

var _ io.WriteCloser = (*StreamWriter)(nil)

// NewStreamWriter constructs a validated streaming redacting writer for source.
func (p *Pipeline) NewStreamWriter(
	dst io.Writer, source SourceKind, opts StreamWriterOptions,
) (*StreamWriter, error) {
	if p == nil {
		return nil, ErrNilPipeline
	}
	if dst == nil {
		return nil, ErrNilWriter
	}
	if !source.Valid() {
		return nil, ErrInvalidSource
	}
	maxBuf := opts.MaxBufferBytes
	if maxBuf <= 0 {
		maxBuf = DefaultStreamMaxBufferBytes
	}
	overlap := opts.OverlapBytes
	if overlap <= 0 {
		overlap = DefaultStreamOverlapBytes
	}
	for _, entry := range p.envSecrets {
		if len(entry.value) > overlap {
			overlap = len(entry.value)
		}
	}
	if overlap >= maxBuf/2 && maxBuf >= 8 {
		overlap = maxBuf / 2
	}
	return &StreamWriter{
		pipeline:       p,
		dst:            dst,
		source:         source,
		maxBufferBytes: maxBuf,
		overlapBytes:   overlap,
		aggregator:     opts.Aggregator,
		stats:          AuditStats{Source: source},
	}, nil
}

// NewStdoutWriter creates a streaming redactor tagged as SourceStdout.
func (p *Pipeline) NewStdoutWriter(dst io.Writer, agg *AuditAggregator) (*StreamWriter, error) {
	return p.NewStreamWriter(dst, SourceStdout, StreamWriterOptions{Aggregator: agg})
}

// NewStderrWriter creates a streaming redactor tagged as SourceStderr.
func (p *Pipeline) NewStderrWriter(dst io.Writer, agg *AuditAggregator) (*StreamWriter, error) {
	return p.NewStreamWriter(dst, SourceStderr, StreamWriterOptions{Aggregator: agg})
}

// NewExperimentLogWriter creates a streaming redactor tagged as SourceExperimentLog.
func (p *Pipeline) NewExperimentLogWriter(dst io.Writer, agg *AuditAggregator) (*StreamWriter, error) {
	return p.NewStreamWriter(dst, SourceExperimentLog, StreamWriterOptions{Aggregator: agg})
}

// NewCrashDumpWriter creates a streaming redactor tagged as SourceCrashDump.
func (p *Pipeline) NewCrashDumpWriter(dst io.Writer, agg *AuditAggregator) (*StreamWriter, error) {
	return p.NewStreamWriter(dst, SourceCrashDump, StreamWriterOptions{Aggregator: agg})
}

// Write buffers chunk and flushes complete safe segments after redaction.
func (w *StreamWriter) Write(chunk []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, ErrWriterClosed
	}
	if len(chunk) == 0 {
		return 0, nil
	}
	w.buf = append(w.buf, chunk...)
	if err := w.drainLocked(false); err != nil {
		return 0, err
	}
	return len(chunk), nil
}

// Flush redacts and writes all buffered bytes to the underlying io.Writer.
func (w *StreamWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.drainLocked(true)
}

// Close flushes any remaining buffered bytes and marks the writer closed.
// It does not close the underlying destination writer.
func (w *StreamWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	err := w.drainLocked(true)
	w.closed = true
	return err
}

// Stats returns a deep copy of cumulative redaction audit stats for this stream.
func (w *StreamWriter) Stats() AuditStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return cloneAuditStats(w.stats)
}

func (w *StreamWriter) drainLocked(flushAll bool) error {
	if len(w.buf) == 0 {
		return nil
	}

	for {
		nlIdx := bytes.IndexByte(w.buf, '\n')
		if nlIdx < 0 {
			break
		}
		if w.suppressingPEM {
			lineEnd := nlIdx + 1
			line := w.buf[:lineEnd]
			if isPEMEndLine(line) {
				endMarker := []byte("PRIVATE KEY-----")
				if idx := bytes.Index(line, endMarker); idx >= 0 {
					afterEnd := idx + len(endMarker)
					if len(bytes.TrimSpace(line[afterEnd:])) > 0 {
						w.recordSuppressedPEMLocked(line[:afterEnd])
						w.buf = append(w.buf[:0], w.buf[afterEnd:]...)
						w.suppressingPEM = false
						continue
					}
				}
				w.recordSuppressedPEMLocked(line)
				w.buf = append(w.buf[:0], w.buf[lineEnd:]...)
				w.suppressingPEM = false
				continue
			}
			if isPEMBodyLine(line) {
				w.recordSuppressedPEMLocked(line)
				w.buf = append(w.buf[:0], w.buf[lineEnd:]...)
				continue
			}
			w.suppressingPEM = false
			continue
		}
		if !w.inPEM {
			flushEnd := 0
			scan := 0
			foundPEM := false
			for {
				rel := bytes.IndexByte(w.buf[scan:], '\n')
				if rel < 0 {
					break
				}
				lineEnd := scan + rel + 1
				line := w.buf[scan:lineEnd]
				if isPEMBeginLine(line) {
					foundPEM = true
					break
				}
				flushEnd = lineEnd
				scan = lineEnd
			}
			if flushEnd > 0 {
				chunk := append([]byte(nil), w.buf[:flushEnd]...)
				w.buf = append(w.buf[:0], w.buf[flushEnd:]...)
				if err := w.emitRedactedLocked(chunk); err != nil {
					return err
				}
			}
			if foundPEM {
				w.inPEM = true
				continue
			}
			break
		}

		scan := 0
		firstLine := true
		flushEnd := 0
		pemDone := false
		for {
			rel := bytes.IndexByte(w.buf[scan:], '\n')
			if rel < 0 {
				break
			}
			lineEnd := scan + rel + 1
			line := w.buf[scan:lineEnd]
			if firstLine {
				firstLine = false
				scan = lineEnd
				continue
			}
			if isPEMEndLine(line) {
				flushEnd = lineEnd
				pemDone = true
				break
			}
			if !isPEMBodyLine(line) {
				flushEnd = scan
				pemDone = true
				break
			}
			scan = lineEnd
		}
		if pemDone {
			w.inPEM = false
			if flushEnd > 0 {
				chunk := append([]byte(nil), w.buf[:flushEnd]...)
				w.buf = append(w.buf[:0], w.buf[flushEnd:]...)
				if err := w.emitRedactedLocked(chunk); err != nil {
					return err
				}
				continue
			}
		}
		break
	}

	if flushAll {
		data := w.buf
		w.buf = nil
		if w.suppressingPEM {
			w.suppressingPEM = false
			if len(data) == 0 {
				return nil
			}
			if isPEMEndLine(data) || isPEMBodyLine(data) {
				w.recordSuppressedPEMLocked(data)
				return nil
			}
			return w.emitRedactedLocked(data)
		}
		w.inPEM = false
		if len(data) == 0 {
			return nil
		}
		return w.emitRedactedLocked(data)
	}

	if w.inPEM && len(w.buf) >= w.maxBufferBytes {
		if err := w.flushOversizedPEMLocked(); err != nil {
			return err
		}
	}

	if w.suppressingPEM && len(w.buf) >= w.maxBufferBytes {
		if !bytes.Contains(w.buf, []byte("-----END")) && isPEMBodyLine(w.buf) {
			w.recordSuppressedPEMLocked(w.buf)
			w.buf = w.buf[:0]
			return nil
		}
		w.suppressingPEM = false
	}

	for !w.inPEM && !w.suppressingPEM && len(w.buf) >= w.maxBufferBytes {
		splitIdx := w.pipeline.computeSafeSplitIndex(w.buf, w.overlapBytes)
		if splitIdx <= 0 {
			break
		}
		chunk := append([]byte(nil), w.buf[:splitIdx]...)
		w.buf = append(w.buf[:0], w.buf[splitIdx:]...)
		if err := w.emitRedactedLocked(chunk); err != nil {
			return err
		}
	}
	return nil
}

func (w *StreamWriter) flushOversizedPEMLocked() error {
	cut := bytes.LastIndexByte(w.buf, '\n') + 1
	if cut <= 0 {
		cut = len(w.buf)
	}
	chunk := append([]byte(nil), w.buf[:cut]...)
	w.buf = append(w.buf[:0], w.buf[cut:]...)
	w.inPEM = false
	w.suppressingPEM = true

	beginIdx := bytes.Index(chunk, []byte("-----BEGIN "))
	if beginIdx < 0 {
		return w.emitRedactedLocked(chunk)
	}
	if beginIdx > 0 {
		if err := w.emitRedactedLocked(chunk[:beginIdx]); err != nil {
			return err
		}
	}
	pemPart := chunk[beginIdx:]
	st := AuditStats{
		Source:         w.source,
		TotalMatches:   1,
		PatternMatches: 1,
		MatchesByRule:  map[string]int{"private_key_pem_block": 1},
		BytesScanned:   int64(len(pemPart)),
		BytesRedacted:  int64(len(pemPart)),
		UTF8Sanitized:  !utf8.Valid(pemPart),
	}
	mergeAuditStats(&w.stats, st)
	if w.aggregator != nil {
		w.aggregator.Record(st)
	}
	_, err := w.dst.Write([]byte("[REDACTED:PRIVATE_KEY]\n"))
	return err
}

func (w *StreamWriter) recordSuppressedPEMLocked(line []byte) {
	st := AuditStats{
		Source:        w.source,
		BytesScanned:  int64(len(line)),
		BytesRedacted: int64(len(line)),
		UTF8Sanitized: !utf8.Valid(line),
	}
	mergeAuditStats(&w.stats, st)
	if w.aggregator != nil {
		w.aggregator.Record(st)
	}
}

func (w *StreamWriter) emitRedactedLocked(raw []byte) error {
	res, err := w.pipeline.RedactBytes(context.Background(), w.source, raw)
	if err != nil {
		return err
	}
	mergeAuditStats(&w.stats, res.Stats)
	if w.aggregator != nil {
		w.aggregator.Record(res.Stats)
	}
	if len(res.Data) == 0 {
		return nil
	}
	_, err = w.dst.Write(res.Data)
	return err
}

// EventRedactionResult holds a redacted event's fields, JSON payload, and
// combined audit counters ready for persistence into SQLite.
type EventRedactionResult struct {
	EventType   string            `json:"event_type"`
	Fields      map[string]string `json:"fields,omitempty"`
	PayloadJSON []byte            `json:"payload_json,omitempty"`
	Stats       AuditStats        `json:"stats"`
}

// RedactJSON recursively redacts a JSON document (objects, nested objects,
// arrays, sensitive key values, and embedded secret patterns) while preserving
// JSON validity and large numbers. If rawJSON is not valid JSON, it falls back
// to RedactBytes so malformed crash/event payloads never fail open.
func (p *Pipeline) RedactJSON(
	ctx context.Context, source SourceKind, rawJSON []byte,
) ([]byte, AuditStats, error) {
	if p == nil {
		return nil, AuditStats{}, ErrNilPipeline
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, AuditStats{}, err
		}
	}
	if !source.Valid() {
		return nil, AuditStats{}, ErrInvalidSource
	}
	if len(bytes.TrimSpace(rawJSON)) == 0 {
		return append([]byte(nil), rawJSON...), AuditStats{Source: source}, nil
	}

	sanitized := rawJSON
	utf8Sanitized := false
	if !utf8.Valid(sanitized) {
		sanitized = bytes.ToValidUTF8(sanitized, []byte(string(utf8.RuneError)))
		utf8Sanitized = true
	}

	dec := json.NewDecoder(bytes.NewReader(sanitized))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		res, rErr := p.RedactBytes(ctx, source, rawJSON)
		if rErr != nil {
			return nil, AuditStats{}, rErr
		}
		return res.Data, res.Stats, nil
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		res, rErr := p.RedactBytes(ctx, source, rawJSON)
		if rErr != nil {
			return nil, AuditStats{}, rErr
		}
		return res.Data, res.Stats, nil
	}

	stats := AuditStats{
		Source:        source,
		UTF8Sanitized: utf8Sanitized,
		MatchesByRule: make(map[string]int),
	}
	redactedVal, err := p.redactValueLocked(ctx, source, parsed, false, "", &stats)
	if err != nil {
		return nil, AuditStats{}, err
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(redactedVal); err != nil {
		return nil, AuditStats{}, err
	}
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(stats.MatchesByRule) == 0 {
		stats.MatchesByRule = nil
	}
	return out, stats, nil
}

// RedactAny recursively redacts structured Go values (maps, slices, strings,
// and byte slices) before serialization or persistence.
func (p *Pipeline) RedactAny(ctx context.Context, source SourceKind, value any) (any, AuditStats, error) {
	if p == nil {
		return nil, AuditStats{}, ErrNilPipeline
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, AuditStats{}, err
		}
	}
	if !source.Valid() {
		return nil, AuditStats{}, ErrInvalidSource
	}
	stats := AuditStats{
		Source:        source,
		MatchesByRule: make(map[string]int),
	}
	out, err := p.redactValueLocked(ctx, source, value, false, "", &stats)
	if err != nil {
		return nil, AuditStats{}, err
	}
	if len(stats.MatchesByRule) == 0 {
		stats.MatchesByRule = nil
	}
	return out, stats, nil
}

// RedactEventPayload redacts both structured string fields and JSON payload for
// an event before persistence into the SQLite events table.
func (p *Pipeline) RedactEventPayload(
	ctx context.Context, eventType string, fields map[string]string, payloadJSON []byte,
) (EventRedactionResult, error) {
	if p == nil {
		return EventRedactionResult{}, ErrNilPipeline
	}
	total := AuditStats{Source: SourceEvent}

	typeRes, err := p.RedactString(ctx, SourceEvent, eventType)
	if err != nil {
		return EventRedactionResult{}, err
	}
	mergeAuditStats(&total, typeRes.Stats)

	var redFields map[string]string
	if len(fields) > 0 {
		redFields = make(map[string]string, len(fields))
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			rkRes, kErr := p.RedactString(ctx, SourceEvent, k)
			if kErr != nil {
				return EventRedactionResult{}, kErr
			}
			mergeAuditStats(&total, rkRes.Stats)
			val := fields[k]
			if isSensitiveStructuredKey(k) && strings.TrimSpace(val) != "" && !p.isAlreadyRedactedText(val) {
				redFields[rkRes.Text] = string(p.placeholder)
				if !utf8.ValidString(val) {
					total.UTF8Sanitized = true
				}
				total.BytesScanned += int64(len(val))
				total.BytesRedacted += int64(len(val))
				total.PatternMatches++
				total.TotalMatches++
				if total.MatchesByRule == nil {
					total.MatchesByRule = make(map[string]int)
				}
				ruleKey := "event_sensitive_key"
				if rkRes.Stats.TotalMatches == 0 {
					ruleKey = "event_key:" + strings.ToLower(strings.TrimSpace(rkRes.Text))
				}
				total.MatchesByRule[ruleKey]++
				continue
			}
			res, rErr := p.RedactString(ctx, SourceEvent, val)
			if rErr != nil {
				return EventRedactionResult{}, rErr
			}
			redFields[rkRes.Text] = res.Text
			mergeAuditStats(&total, res.Stats)
		}
	}

	var redPayload []byte
	if len(payloadJSON) > 0 {
		var pStats AuditStats
		redPayload, pStats, err = p.RedactJSON(ctx, SourceEvent, payloadJSON)
		if err != nil {
			return EventRedactionResult{}, err
		}
		mergeAuditStats(&total, pStats)
	}

	if len(total.MatchesByRule) == 0 {
		total.MatchesByRule = nil
	}
	return EventRedactionResult{
		EventType:   typeRes.Text,
		Fields:      redFields,
		PayloadJSON: redPayload,
		Stats:       total,
	}, nil
}

// RedactExperimentLog redacts all lines of an experiment log batch before
// persistence, preserving line order and aggregating audit counters.
func (p *Pipeline) RedactExperimentLog(
	ctx context.Context, lines []string,
) ([]string, AuditStats, error) {
	if p == nil {
		return nil, AuditStats{}, ErrNilPipeline
	}
	total := AuditStats{Source: SourceExperimentLog}
	out := make([]string, len(lines))
	for i, line := range lines {
		res, err := p.RedactString(ctx, SourceExperimentLog, line)
		if err != nil {
			return nil, AuditStats{}, err
		}
		out[i] = res.Text
		mergeAuditStats(&total, res.Stats)
	}
	if len(total.MatchesByRule) == 0 {
		total.MatchesByRule = nil
	}
	return out, total, nil
}

// RedactCrashDump redacts a raw crash dump (sanitizing invalid UTF-8 bytes)
// before persistence.
func (p *Pipeline) RedactCrashDump(ctx context.Context, dump []byte) (BytesResult, error) {
	if p == nil {
		return BytesResult{}, ErrNilPipeline
	}
	return p.RedactBytes(ctx, SourceCrashDump, dump)
}

func (p *Pipeline) redactValueLocked(
	ctx context.Context, source SourceKind, v any, forceSensitive bool, keyHint string, stats *AuditStats,
) (any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	switch val := v.(type) {
	case nil, bool, int, int64, float64, json.Number:
		return val, nil
	case string:
		if forceSensitive && strings.TrimSpace(val) != "" && !p.isAlreadyRedactedText(val) {
			stats.BytesScanned += int64(len(val))
			stats.BytesRedacted += int64(len(val))
			stats.PatternMatches++
			stats.TotalMatches++
			if stats.MatchesByRule == nil {
				stats.MatchesByRule = make(map[string]int)
			}
			ruleKey := "structured_sensitive_key"
			if keyHint != "" {
				ruleKey = "structured_key:" + strings.ToLower(strings.TrimSpace(keyHint))
			}
			stats.MatchesByRule[ruleKey]++
			return string(p.placeholder), nil
		}
		res, err := p.RedactString(ctx, source, val)
		if err != nil {
			return nil, err
		}
		mergeAuditStats(stats, res.Stats)
		return res.Text, nil
	case []byte:
		if forceSensitive && len(bytes.TrimSpace(val)) > 0 && !p.isAlreadyRedactedText(string(val)) {
			stats.BytesScanned += int64(len(val))
			stats.BytesRedacted += int64(len(val))
			stats.PatternMatches++
			stats.TotalMatches++
			if stats.MatchesByRule == nil {
				stats.MatchesByRule = make(map[string]int)
			}
			stats.MatchesByRule["structured_sensitive_key"]++
			return append([]byte(nil), p.placeholder...), nil
		}
		res, err := p.RedactBytes(ctx, source, val)
		if err != nil {
			return nil, err
		}
		mergeAuditStats(stats, res.Stats)
		return res.Data, nil
	case map[string]any:
		out := make(map[string]any, len(val))
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			rkRes, err := p.RedactString(ctx, source, k)
			if err != nil {
				return nil, err
			}
			mergeAuditStats(stats, rkRes.Stats)
			childSensitive := forceSensitive || isSensitiveStructuredKey(k)
			safeHint := ""
			if rkRes.Stats.TotalMatches == 0 {
				safeHint = rkRes.Text
			}
			rv, err := p.redactValueLocked(ctx, source, val[k], childSensitive, safeHint, stats)
			if err != nil {
				return nil, err
			}
			out[rkRes.Text] = rv
		}
		return out, nil
	case map[string]string:
		out := make(map[string]string, len(val))
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			rkRes, err := p.RedactString(ctx, source, k)
			if err != nil {
				return nil, err
			}
			mergeAuditStats(stats, rkRes.Stats)
			childSensitive := forceSensitive || isSensitiveStructuredKey(k)
			safeHint := ""
			if rkRes.Stats.TotalMatches == 0 {
				safeHint = rkRes.Text
			}
			rv, err := p.redactValueLocked(ctx, source, val[k], childSensitive, safeHint, stats)
			if err != nil {
				return nil, err
			}
			out[rkRes.Text] = rv.(string)
		}
		return out, nil
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			rv, err := p.redactValueLocked(ctx, source, elem, forceSensitive, keyHint, stats)
			if err != nil {
				return nil, err
			}
			out[i] = rv
		}
		return out, nil
	case []string:
		out := make([]string, len(val))
		for i, elem := range val {
			rv, err := p.redactValueLocked(ctx, source, elem, forceSensitive, keyHint, stats)
			if err != nil {
				return nil, err
			}
			out[i] = rv.(string)
		}
		return out, nil
	default:
		return val, nil
	}
}

func (p *Pipeline) isAlreadyRedactedText(s string) bool {
	b := []byte(strings.TrimSpace(s))
	return bytes.Equal(b, p.placeholder) || isRedactedToken(b)
}

func isSensitiveStructuredKey(key string) bool {
	if IsSensitiveEnvKey(key) {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(key))
	switch lower {
	case "authorization", "proxy-authorization", "x-api-key", "api-key",
		"x-auth-token", "x-access-token", "cookie", "set-cookie", "jwt", "apikey":
		return true
	}
	return false
}

func isPEMBeginLine(line []byte) bool {
	return bytes.Contains(line, []byte("-----BEGIN ")) &&
		bytes.Contains(line, []byte("PRIVATE KEY-----"))
}

func isPEMEndLine(line []byte) bool {
	return bytes.Contains(line, []byte("-----END ")) &&
		bytes.Contains(line, []byte("PRIVATE KEY-----"))
}

func isPEMBodyLine(line []byte) bool {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return true
	}
	if bytes.HasPrefix(trimmed, []byte("Proc-Type:")) ||
		bytes.HasPrefix(trimmed, []byte("DEK-Info:")) {
		return true
	}
	for _, b := range trimmed {
		isB64 := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') ||
			(b >= '0' && b <= '9') || b == '+' || b == '/' || b == '='
		if !isB64 {
			return false
		}
	}
	return true
}

type byteSpan struct {
	start int
	end   int
}

var streamSecretPrefixes = [][]byte{
	[]byte("sk-proj-"),
	[]byte("sk-ant-api"),
	[]byte("eyJ"),
	[]byte("ghp_"),
	[]byte("gho_"),
	[]byte("ghu_"),
	[]byte("ghs_"),
	[]byte("ghr_"),
	[]byte("github_pat_"),
	[]byte("AKIA"),
	[]byte("ASIA"),
	[]byte("AIza"),
	[]byte("xoxb-"),
	[]byte("xoxa-"),
	[]byte("xoxp-"),
	[]byte("xoxr-"),
	[]byte("xoxs-"),
	[]byte("-----BEGIN "),
}

func (p *Pipeline) findProtectedSpans(buf []byte) []byteSpan {
	var spans []byteSpan
	for _, entry := range p.envSecrets {
		if len(entry.value) == 0 {
			continue
		}
		pos := 0
		for pos < len(buf) {
			idx := bytes.Index(buf[pos:], entry.value)
			if idx < 0 {
				break
			}
			s := pos + idx
			spans = append(spans, byteSpan{start: s, end: s + len(entry.value)})
			pos = s + 1
		}
	}
	for _, rule := range p.rules {
		for _, loc := range rule.Pattern.FindAllIndex(buf, -1) {
			if loc[1] > loc[0] {
				spans = append(spans, byteSpan{start: loc[0], end: loc[1]})
			}
		}
	}
	return spans
}

func splitInsideSpan(idx int, spans []byteSpan) bool {
	for _, sp := range spans {
		if sp.start < idx && idx < sp.end {
			return true
		}
	}
	return false
}

func (p *Pipeline) computeSafeSplitIndex(buf []byte, overlap int) int {
	if len(buf) <= overlap {
		return 0
	}
	spans := p.findProtectedSpans(buf)
	target := len(buf) - overlap

	for {
		earliestStart := target
		maxEndFromZero := 0
		for _, sp := range spans {
			if sp.start < target && target < sp.end {
				if sp.start == 0 {
					if sp.end > maxEndFromZero {
						maxEndFromZero = sp.end
					}
				} else if sp.start < earliestStart {
					earliestStart = sp.start
				}
			}
		}
		if earliestStart < target {
			target = earliestStart
			continue
		}
		if maxEndFromZero > 0 {
			return alignRuneBoundary(buf, maxEndFromZero)
		}
		break
	}

	minSplit := len(buf) / 4
	for i := target; i > minSplit; i-- {
		if splitInsideSpan(i, spans) {
			continue
		}
		switch buf[i-1] {
		case '\r', '\n', ',', ';', '}', ']':
			return i
		}
	}
	for i := target; i > 0; i-- {
		if splitInsideSpan(i, spans) {
			continue
		}
		if buf[i-1] == ' ' || buf[i-1] == '\t' {
			if !precededBySecretIntroducer(buf[:i-1]) {
				return i
			}
		}
	}
	searchStart := target - 128
	if searchStart < 0 {
		searchStart = 0
	}
	for _, pref := range streamSecretPrefixes {
		if idx := bytes.Index(buf[searchStart:target], pref); idx >= 0 {
			cand := searchStart + idx
			if cand > 0 && !splitInsideSpan(cand, spans) {
				return alignRuneBoundary(buf, cand)
			}
		}
	}
	return alignRuneBoundary(buf, target)
}

func alignRuneBoundary(buf []byte, idx int) int {
	if idx >= len(buf) {
		return len(buf)
	}
	for i := idx; i > 0 && idx-i < utf8.UTFMax; i-- {
		if utf8.RuneStart(buf[i]) {
			return i
		}
	}
	return idx
}

func precededBySecretIntroducer(prefix []byte) bool {
	trimmed := bytes.TrimRight(prefix, " \t")
	if len(trimmed) == 0 {
		return false
	}
	last := trimmed[len(trimmed)-1]
	if last == ':' || last == '=' {
		return true
	}
	tokStart := len(trimmed)
	for tokStart > 0 {
		c := trimmed[tokStart-1]
		if c == ' ' || c == '\t' || c == ',' || c == ';' || c == '{' || c == '"' || c == '\'' {
			break
		}
		tokStart--
	}
	tok := strings.ToLower(string(trimmed[tokStart:]))
	switch tok {
	case "bearer", "basic", "token", "digest", "authorization",
		"proxy-authorization", "cookie", "set-cookie", "x-api-key",
		"api-key", "x-auth-token", "x-access-token", "password", "passwd":
		return true
	}
	return false
}

func mergeAuditStats(dst *AuditStats, src AuditStats) {
	if dst.Source == "" {
		dst.Source = src.Source
	}
	dst.TotalMatches += src.TotalMatches
	dst.EnvValueMatches += src.EnvValueMatches
	dst.PatternMatches += src.PatternMatches
	dst.BytesScanned += src.BytesScanned
	dst.BytesRedacted += src.BytesRedacted
	if src.UTF8Sanitized {
		dst.UTF8Sanitized = true
	}
	if len(src.MatchesByRule) > 0 {
		if dst.MatchesByRule == nil {
			dst.MatchesByRule = make(map[string]int, len(src.MatchesByRule))
		}
		for k, v := range src.MatchesByRule {
			dst.MatchesByRule[k] += v
		}
	}
}

func cloneAuditStats(in AuditStats) AuditStats {
	cp := in
	if len(in.MatchesByRule) > 0 {
		cp.MatchesByRule = make(map[string]int, len(in.MatchesByRule))
		for k, v := range in.MatchesByRule {
			cp.MatchesByRule[k] = v
		}
	}
	return cp
}
