package termback

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
)

const (
	// DefaultWatchDebounce is the quiet period coalescing rapid transcript writes (40ms).
	DefaultWatchDebounce = 40 * time.Millisecond
	// DefaultWatchMaxWait caps total coalescing delay from the first change event (250ms).
	DefaultWatchMaxWait = 250 * time.Millisecond
	// DefaultReconciliationInterval is the periodic reconciliation timer on local paths (1000ms).
	DefaultReconciliationInterval = 1000 * time.Millisecond
)

// WatchCallbacks receives snapshot, incremental append, replacement, and unavailable events.
type WatchCallbacks struct {
	OnInitialSnapshot func(msgs []sessions.ChatMessage, hasMore bool, beforeOffset int64)
	OnAppend          func(msgs []sessions.ChatMessage)
	OnReplace         func(msgs []sessions.ChatMessage, hasMore bool, beforeOffset int64)
	OnUnavailable     func(err error)
}

// WatchConfig configures a Path B transcript Watcher.
type WatchConfig struct {
	Agent                  string
	FilePath               string
	Debounce               time.Duration
	MaxWait                time.Duration
	ReconciliationInterval time.Duration
	InitialLimit           int
	MaxLineBytes           int
	BatchSize              int
	WSLChecker             WSLRunningChecker
	ExternalEvents         <-chan struct{}
	Callbacks              WatchCallbacks
}

// Watcher tails a live CLI transcript file with 40ms/250ms debouncing, 1000ms local-only
// reconciliation (disabled on WSL), FileID + size rollback + 64B boundary replacement
// detection, 2 MiB line cap, 40-message append batching, and Pi active-branch projection.
type Watcher struct {
	cfg         WatchConfig
	family      string
	decode      sessions.LineDecoder
	isWSL       bool
	reader      *sessions.IncrementalChatReader
	piCollector *sessions.PiActiveBranchCollector
	watchedVer  *sessions.FileVersion
	initialDone bool
	reconcileOn bool
	eventCh     chan struct{}
	stopCh      chan struct{}
	doneCh      chan struct{}
	closeOnce   sync.Once
	drainMu     sync.Mutex
	mu          sync.Mutex
	started     bool
}

// NewWatcher creates a Path B transcript Watcher for cfg.
func NewWatcher(cfg WatchConfig) (*Watcher, error) {
	if strings.TrimSpace(cfg.FilePath) == "" {
		return nil, errors.New("termback: file path is required")
	}
	family := NormalizeAgent(cfg.Agent)
	decode := sessions.ChatDecoderForAgent(family)
	if decode == nil {
		return nil, fmt.Errorf("termback: unsupported transcript agent %q", cfg.Agent)
	}
	if cfg.Debounce <= 0 {
		cfg.Debounce = DefaultWatchDebounce
	}
	if cfg.MaxWait <= 0 {
		cfg.MaxWait = DefaultWatchMaxWait
	}
	if cfg.MaxWait < cfg.Debounce {
		cfg.MaxWait = cfg.Debounce
	}
	if cfg.ReconciliationInterval <= 0 {
		cfg.ReconciliationInterval = DefaultReconciliationInterval
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = sessions.MaxTranscriptRecordBytes
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = sessions.DefaultAppendBatchLimit
	}
	isWSL := IsWSLPath(cfg.FilePath)
	w := &Watcher{
		cfg:         cfg,
		family:      family,
		decode:      decode,
		isWSL:       isWSL,
		reader:      sessions.NewIncrementalChatReader(cfg.FilePath, decode, cfg.MaxLineBytes, cfg.BatchSize),
		reconcileOn: !isWSL,
		eventCh:     make(chan struct{}, 1),
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
	}
	if family == "pi" {
		w.piCollector = sessions.NewPiActiveBranchCollector()
	}
	return w, nil
}

// ReconciliationEnabled reports whether the periodic 1s reconciliation timer is active.
// Always false for WSL paths.
func (w *Watcher) ReconciliationEnabled() bool { return w.reconcileOn }

// Start begins asynchronous watching with 40ms/250ms debounce and local-only 1000ms reconciliation.
func (w *Watcher) Start(ctx context.Context) error {
	w.mu.Lock()
	if w.started {
		w.mu.Unlock()
		return nil
	}
	w.started = true
	w.mu.Unlock()

	go w.runLoop(ctx)
	w.NotifyChange()
	return nil
}

// NotifyChange signals that the watched file may have changed.
func (w *Watcher) NotifyChange() {
	select {
	case w.eventCh <- struct{}{}:
	default:
	}
}

// Close stops the watcher goroutine and waits for cleanup.
func (w *Watcher) Close() {
	w.closeOnce.Do(func() {
		close(w.stopCh)
	})
	w.mu.Lock()
	started := w.started
	w.mu.Unlock()
	if started {
		<-w.doneCh
	}
}

// DrainNow executes one synchronous guarded drain pass.
func (w *Watcher) DrainNow(ctx context.Context) error {
	w.drainMu.Lock()
	defer w.drainMu.Unlock()

	if w.isWSL {
		if err := GuardWSLPath(ctx, w.cfg.FilePath, w.cfg.WSLChecker); err != nil {
			if w.cfg.Callbacks.OnUnavailable != nil {
				w.cfg.Callbacks.OnUnavailable(err)
			}
			return err
		}
	}

	curVer, err := sessions.ReadFileVersion(w.cfg.FilePath)
	if err != nil {
		if w.cfg.Callbacks.OnUnavailable != nil {
			w.cfg.Callbacks.OnUnavailable(err)
		}
		return err
	}

	curBoundary, err := sessions.BoundaryFingerprint(w.cfg.FilePath, w.reader.Offset())
	if err != nil {
		return err
	}
	_, replaced := sessions.DetectFileReplacement(
		curVer,
		w.watchedVer,
		w.reader.Offset(),
		w.reader.Boundary(),
		curBoundary,
	)
	if replaced {
		w.reader.Reset()
		if w.piCollector != nil {
			w.piCollector.Reset()
		}
	}

	if w.family == "pi" {
		if err := w.drainPiActiveBranch(replaced); err != nil {
			return err
		}
		v := curVer
		w.watchedVer = &v
		return nil
	}

	if !w.initialDone {
		if err := w.emitSnapshot(false); err != nil {
			return err
		}
		w.initialDone = true
		v := curVer
		w.watchedVer = &v
		return nil
	}
	if replaced {
		if err := w.emitSnapshot(true); err != nil {
			return err
		}
		v := curVer
		w.watchedVer = &v
		return nil
	}

	rem, err := w.reader.ReadAppends(func(batch []sessions.ChatMessage) {
		if w.cfg.Callbacks.OnAppend != nil && len(batch) > 0 {
			w.cfg.Callbacks.OnAppend(batch)
		}
	})
	if err != nil {
		return err
	}
	if len(rem) > 0 && w.cfg.Callbacks.OnAppend != nil {
		w.cfg.Callbacks.OnAppend(rem)
	}
	v := curVer
	w.watchedVer = &v
	return nil
}

func (w *Watcher) emitSnapshot(isReplace bool) error {
	if w.cfg.InitialLimit > 0 {
		tail, err := sessions.ReadTranscriptTail(w.cfg.FilePath, w.cfg.InitialLimit, w.decode, false, 0)
		if err != nil {
			return err
		}
		w.reader.SeekTo(tail.ConsumedTo, tail.Boundary)
		if isReplace {
			if w.cfg.Callbacks.OnReplace != nil {
				w.cfg.Callbacks.OnReplace(tail.Messages, tail.HasMore, tail.BeforeOffset)
			}
		} else if w.cfg.Callbacks.OnInitialSnapshot != nil {
			w.cfg.Callbacks.OnInitialSnapshot(tail.Messages, tail.HasMore, tail.BeforeOffset)
		}
		return nil
	}
	var all []sessions.ChatMessage
	rem, err := w.reader.ReadAppends(func(batch []sessions.ChatMessage) {
		all = append(all, batch...)
	})
	if err != nil {
		return err
	}
	all = append(all, rem...)
	if isReplace {
		if w.cfg.Callbacks.OnReplace != nil {
			w.cfg.Callbacks.OnReplace(all, false, 0)
		}
	} else if w.cfg.Callbacks.OnInitialSnapshot != nil {
		w.cfg.Callbacks.OnInitialSnapshot(all, false, 0)
	}
	return nil
}

func (w *Watcher) drainPiActiveBranch(replaced bool) error {
	f, err := os.Open(w.cfg.FilePath)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	end := info.Size()
	if !replaced && w.initialDone && end <= w.reader.Offset() {
		return nil
	}

	w.piCollector.Reset()
	br := bufio.NewReaderSize(f, 32<<10)
	var offset int64
	lineStart := int64(0)
	var lineBuf []byte
	oversized := false
	for {
		seg, rerr := br.ReadSlice('\n')
		if len(seg) > 0 {
			offset += int64(len(seg))
			hasNL := seg[len(seg)-1] == '\n'
			chunk := seg
			if hasNL {
				chunk = seg[:len(seg)-1]
			}
			if !oversized {
				if len(lineBuf)+len(chunk) > w.cfg.MaxLineBytes {
					oversized = true
					lineBuf = lineBuf[:0]
				} else {
					lineBuf = append(lineBuf, chunk...)
				}
			}
			if hasNL {
				if !oversized {
					trimmed := strings.TrimRight(string(lineBuf), "\r")
					if trimmed != "" {
						fb := fmt.Sprintf("%s:%d", filepath.Base(w.cfg.FilePath), lineStart)
						_ = w.piCollector.Record(trimmed, fb, lineStart)
					}
				}
				lineBuf = lineBuf[:0]
				oversized = false
				lineStart = offset
			}
		}
		if rerr != nil {
			if errors.Is(rerr, bufio.ErrBufferFull) {
				continue
			}
			if errors.Is(rerr, io.EOF) {
				offset = lineStart
				break
			}
			return rerr
		}
	}

	if rawBound, berr := readTrailingBytes(w.cfg.FilePath, offset, sessions.BoundaryFingerprintBytes); berr == nil {
		w.reader.SeekTo(offset, rawBound)
	}
	msgs, err := w.piCollector.ActiveMessages()
	if err != nil {
		return err
	}
	hasMore := false
	var beforeOffset int64
	if w.cfg.InitialLimit > 0 && len(msgs) > w.cfg.InitialLimit {
		hasMore = true
		msgs = msgs[len(msgs)-w.cfg.InitialLimit:]
	}
	if len(msgs) > 0 {
		beforeOffset = msgs[0].TranscriptOrder
	}
	if !w.initialDone {
		w.initialDone = true
		if w.cfg.Callbacks.OnInitialSnapshot != nil {
			w.cfg.Callbacks.OnInitialSnapshot(msgs, hasMore, beforeOffset)
		}
		return nil
	}
	if w.cfg.Callbacks.OnReplace != nil {
		w.cfg.Callbacks.OnReplace(msgs, hasMore, beforeOffset)
	} else if w.cfg.Callbacks.OnAppend != nil {
		w.cfg.Callbacks.OnAppend(msgs)
	}
	return nil
}

func (w *Watcher) runLoop(ctx context.Context) {
	defer close(w.doneCh)

	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	var firstEventAt time.Time

	var reconcileTicker *time.Ticker
	var reconcileC <-chan time.Time
	if w.reconcileOn {
		reconcileTicker = time.NewTicker(w.cfg.ReconciliationInterval)
		reconcileC = reconcileTicker.C
		defer reconcileTicker.Stop()
	}

	stopDebounce := func() {
		if debounceTimer != nil {
			if !debounceTimer.Stop() {
				select {
				case <-debounceTimer.C:
				default:
				}
			}
			debounceTimer = nil
			debounceC = nil
		}
		firstEventAt = time.Time{}
	}
	defer stopDebounce()

	armDebounce := func() {
		now := time.Now()
		if firstEventAt.IsZero() {
			firstEventAt = now
		}
		remainingMax := w.cfg.MaxWait - now.Sub(firstEventAt)
		if remainingMax < 0 {
			remainingMax = 0
		}
		delay := w.cfg.Debounce
		if remainingMax < delay {
			delay = remainingMax
		}
		if debounceTimer == nil {
			debounceTimer = time.NewTimer(delay)
			debounceC = debounceTimer.C
			return
		}
		if !debounceTimer.Stop() {
			select {
			case <-debounceTimer.C:
			default:
			}
		}
		debounceTimer.Reset(delay)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-w.stopCh:
			return
		case <-w.eventCh:
			armDebounce()
		case _, ok := <-w.cfg.ExternalEvents:
			if !ok {
				w.cfg.ExternalEvents = nil
				continue
			}
			armDebounce()
		case <-debounceC:
			stopDebounce()
			_ = w.DrainNow(ctx)
		case <-reconcileC:
			_ = w.DrainNow(ctx)
		}
	}
}

func readTrailingBytes(filePath string, offset int64, maxBytes int64) ([]byte, error) {
	if offset <= 0 {
		return nil, nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	start := offset - maxBytes
	if start < 0 {
		start = 0
	}
	buf := make([]byte, offset-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:n], nil
}
