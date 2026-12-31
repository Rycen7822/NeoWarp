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

	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/core/workspace/sessions"
)

const (
	DefaultWatchDebounce = 40 * time.Millisecond
	DefaultWatchMaxWait  = 250 * time.Millisecond
	// DefaultReconciliationInterval is the initial local reconciliation cadence (1000ms).
	DefaultReconciliationInterval    = 1000 * time.Millisecond
	DefaultMaxReconciliationInterval = 8 * time.Second
)

type WatchCallbacks struct {
	OnInitialSnapshot func(msgs []sessions.ChatMessage, hasMore bool, beforeOffset int64)
	OnAppend          func(msgs []sessions.ChatMessage)
	OnReplace         func(msgs []sessions.ChatMessage, hasMore bool, beforeOffset int64)
	OnUnavailable     func(err error)
}

type WatchConfig struct {
	Agent                     string
	FilePath                  string
	Debounce                  time.Duration
	MaxWait                   time.Duration
	ReconciliationInterval    time.Duration
	MaxReconciliationInterval time.Duration
	InitialLimit              int
	MaxLineBytes              int
	BatchSize                 int
	WSLChecker                WSLRunningChecker
	ExternalEvents            <-chan struct{}
	Callbacks                 WatchCallbacks
}

// Watcher tails a live CLI transcript (40ms/250ms debounce, 1s local-only reconcile,
// FileID/rollback/64B replacement check, 2 MiB line cap, 40-msg batches, Pi active branch).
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

func NewWatcher(cfg WatchConfig) (*Watcher, error) {
	if strings.TrimSpace(cfg.FilePath) == "" {
		return nil, errors.New("termback: file path is required")
	}
	family := NormalizeAgent(cfg.Agent)
	var decode sessions.LineDecoder
	if family == "antigravity" {
		decode = sessions.NewAntigravityLineDecoderForFile(cfg.FilePath)
	} else {
		decode = sessions.ChatDecoderForAgent(family)
	}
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
	if cfg.MaxReconciliationInterval <= 0 {
		if cfg.ReconciliationInterval < DefaultReconciliationInterval {
			cfg.MaxReconciliationInterval = cfg.ReconciliationInterval
		} else {
			cfg.MaxReconciliationInterval = max(DefaultMaxReconciliationInterval, cfg.ReconciliationInterval)
		}
	} else if cfg.MaxReconciliationInterval < cfg.ReconciliationInterval {
		cfg.MaxReconciliationInterval = cfg.ReconciliationInterval
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = sessions.MaxTranscriptRecordBytes
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = sessions.DefaultAppendBatchLimit
	}
	isWSL := wspath.IsWSLUNC(cfg.FilePath)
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

func (w *Watcher) NotifyChange() {
	select {
	case w.eventCh <- struct{}{}:
	default:
	}
}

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
	_, err := w.drainNow(ctx)
	return err
}

func (w *Watcher) drainNow(ctx context.Context) (bool, error) {
	w.drainMu.Lock()
	defer w.drainMu.Unlock()

	if w.isWSL {
		if err := GuardWSLPath(ctx, w.cfg.FilePath, w.cfg.WSLChecker); err != nil {
			if w.cfg.Callbacks.OnUnavailable != nil {
				w.cfg.Callbacks.OnUnavailable(err)
			}
			return false, err
		}
	}

	curVer, err := sessions.ReadFileVersion(w.cfg.FilePath)
	if err != nil {
		if w.cfg.Callbacks.OnUnavailable != nil {
			w.cfg.Callbacks.OnUnavailable(err)
		}
		return false, err
	}

	prevOffset := w.reader.Offset()
	wasInitial := w.initialDone
	curBoundary, err := sessions.BoundaryFingerprint(w.cfg.FilePath, prevOffset)
	if err != nil {
		return false, err
	}
	_, replaced := sessions.DetectFileReplacement(
		curVer,
		w.watchedVer,
		prevOffset,
		w.reader.Boundary(),
		curBoundary,
	)
	if replaced {
		w.reader.Reset()
		if w.piCollector != nil {
			w.piCollector.Reset()
		}
	}

	var drainErr error
	switch {
	case w.family == "pi":
		drainErr = w.drainPiActiveBranch(replaced)
	case !w.initialDone:
		if drainErr = w.emitSnapshot(false); drainErr == nil {
			w.initialDone = true
		}
	case replaced:
		drainErr = w.emitSnapshot(true)
	default:
		drainErr = w.drainAppends()
	}
	if drainErr != nil {
		return false, drainErr
	}
	changed := !wasInitial || replaced || w.watchedVer == nil || *w.watchedVer != curVer || w.reader.Offset() != prevOffset
	v := curVer
	w.watchedVer = &v
	return changed, nil
}

func (w *Watcher) drainAppends() error {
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
	return nil
}

func (w *Watcher) emitSnapshot(isReplace bool) error {
	var (
		msgs         []sessions.ChatMessage
		hasMore      bool
		beforeOffset int64
	)
	if w.cfg.InitialLimit > 0 {
		tail, err := sessions.ReadTranscriptTail(w.cfg.FilePath, w.cfg.InitialLimit, w.decode, false, 0)
		if err != nil {
			return err
		}
		w.reader.SeekTo(tail.ConsumedTo, tail.Boundary)
		msgs, hasMore, beforeOffset = tail.Messages, tail.HasMore, tail.BeforeOffset
	} else {
		rem, err := w.reader.ReadAppends(func(batch []sessions.ChatMessage) {
			msgs = append(msgs, batch...)
		})
		if err != nil {
			return err
		}
		msgs = append(msgs, rem...)
	}
	if isReplace {
		if w.cfg.Callbacks.OnReplace != nil {
			w.cfg.Callbacks.OnReplace(msgs, hasMore, beforeOffset)
		}
	} else if w.cfg.Callbacks.OnInitialSnapshot != nil {
		w.cfg.Callbacks.OnInitialSnapshot(msgs, hasMore, beforeOffset)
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

	var reconcileTimer *time.Timer
	var reconcileC <-chan time.Time
	reconcileDelay := w.cfg.ReconciliationInterval
	if w.reconcileOn {
		reconcileTimer = time.NewTimer(reconcileDelay)
		reconcileC = reconcileTimer.C
		defer reconcileTimer.Stop()
	}

	drainTimer := func(t *time.Timer) {
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
	}

	resetReconcile := func(d time.Duration) {
		if reconcileTimer == nil {
			return
		}
		reconcileDelay = d
		drainTimer(reconcileTimer)
		reconcileTimer.Reset(d)
	}

	stopDebounce := func() {
		if debounceTimer != nil {
			drainTimer(debounceTimer)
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
		drainTimer(debounceTimer)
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
			if changed, _ := w.drainNow(ctx); changed {
				resetReconcile(w.cfg.ReconciliationInterval)
			}
		case <-reconcileC:
			if changed, _ := w.drainNow(ctx); changed {
				reconcileDelay = w.cfg.ReconciliationInterval
			} else {
				next := reconcileDelay * 2
				if next > w.cfg.MaxReconciliationInterval {
					next = w.cfg.MaxReconciliationInterval
				}
				reconcileDelay = next
			}
			reconcileTimer.Reset(reconcileDelay)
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
