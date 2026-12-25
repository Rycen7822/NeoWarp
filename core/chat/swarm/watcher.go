package swarm

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultLocalPollInterval = 400 * time.Millisecond
	DefaultWSLPollInterval   = 1500 * time.Millisecond
)

type WatcherConfig struct {
	Resolve      ResolveOptions
	PollInterval time.Duration
	OnSnapshot   func(Snapshot)
}

// Watcher monitors a single Antigravity session's .system_generated/swarm/
// directory using read-only file-fingerprint checks with monotonic revisions.
type Watcher struct {
	cfg      WatcherConfig
	interval time.Duration

	mu       sync.Mutex
	started  bool
	rev      uint64
	lastFP   string
	latest   Snapshot
	nudgeCh  chan struct{}
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once
}

func NewWatcher(cfg WatcherConfig) *Watcher {
	interval := cfg.PollInterval
	if interval <= 0 {
		if strings.TrimSpace(cfg.Resolve.WSLDistro) != "" {
			interval = DefaultWSLPollInterval
		} else {
			interval = DefaultLocalPollInterval
		}
	}
	return &Watcher{
		cfg:      cfg,
		interval: interval,
		nudgeCh:  make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
}

func (w *Watcher) Start(ctx context.Context) {
	w.mu.Lock()
	if w.started {
		w.mu.Unlock()
		return
	}
	w.started = true
	w.mu.Unlock()
	go w.loop(ctx)
}

func (w *Watcher) Nudge() {
	select {
	case w.nudgeCh <- struct{}{}:
	default:
	}
}

func (w *Watcher) Latest() Snapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.latest
}

func (w *Watcher) Stop() {
	w.stopOnce.Do(func() { close(w.stopCh) })
	w.mu.Lock()
	started := w.started
	w.mu.Unlock()
	if started {
		<-w.doneCh
	}
}

func (w *Watcher) loop(ctx context.Context) {
	defer close(w.doneCh)
	w.pollOnce(ctx)

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.stopCh:
			return
		case <-w.nudgeCh:
			w.pollOnce(ctx)
		case <-ticker.C:
			w.pollOnce(ctx)
		}
	}
}

func (w *Watcher) pollOnce(ctx context.Context) {
	swarmDir, appDataRoot, ok, err := ResolveSwarmDir(ctx, w.cfg.Resolve)
	if err != nil || !ok {
		return
	}
	fp := computeSwarmFingerprint(swarmDir, appDataRoot, w.Latest().Members)
	w.mu.Lock()
	unchanged := fp != "" && fp == w.lastFP && w.latest.HasSwarm
	w.mu.Unlock()
	if unchanged {
		return
	}

	nextRev := w.nextRevision()
	snap, err := ReadSnapshot(appDataRoot, w.cfg.Resolve.ProviderSessionID, nextRev)
	if err != nil || !snap.HasSwarm {
		return
	}
	finalFP := computeSwarmFingerprint(swarmDir, appDataRoot, snap.Members)
	w.mu.Lock()
	w.lastFP = finalFP
	w.latest = snap
	w.mu.Unlock()
	if w.cfg.OnSnapshot != nil {
		w.cfg.OnSnapshot(snap)
	}
}

func (w *Watcher) nextRevision() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rev++
	return w.rev
}

func computeSwarmFingerprint(swarmDir, appDataRoot string, members []Member) string {
	var b strings.Builder
	for _, name := range []string{"swarm.json", "members.json", "plan.json", "board.jsonl"} {
		appendFileStatFP(&b, filepath.Join(swarmDir, name))
	}
	for _, m := range members {
		if m.Group != GroupActive || m.ConversationID == "" {
			continue
		}
		if p, ok := resolveWorkerTranscriptFile(appDataRoot, m.ConversationID); ok {
			appendFileStatFP(&b, p)
		}
	}
	return b.String()
}

func appendFileStatFP(b *strings.Builder, path string) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		b.WriteString("0:0;")
		return
	}
	b.WriteString(strconv.FormatInt(info.Size(), 10))
	b.WriteByte(':')
	b.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 10))
	b.WriteByte(';')
}
