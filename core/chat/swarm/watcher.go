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
	DefaultLocalPollInterval     = 400 * time.Millisecond
	DefaultWSLPollInterval       = 1500 * time.Millisecond
	DefaultLocalIdlePollInterval = 4 * time.Second
	DefaultWSLIdlePollInterval   = 5 * time.Second
	defaultSwarmBurstWindow      = 5 * time.Second
)

type WatcherConfig struct {
	Resolve          ResolveOptions
	PollInterval     time.Duration
	IdlePollInterval time.Duration
	OnSnapshot       func(Snapshot)
}

// Watcher monitors a single Antigravity session's .system_generated/swarm/
// directory using read-only file-fingerprint checks with monotonic revisions.
type Watcher struct {
	cfg          WatcherConfig
	interval     time.Duration
	idleInterval time.Duration
	burstWindow  time.Duration

	mu                sync.Mutex
	started           bool
	rev               uint64
	lastFP            string
	cachedSwarmDir    string
	cachedAppDataRoot string
	latest            Snapshot
	fastUntil         time.Time
	nudgeCh           chan struct{}
	stopCh            chan struct{}
	doneCh            chan struct{}
	stopOnce          sync.Once
}

func NewWatcher(cfg WatcherConfig) *Watcher {
	interval := cfg.PollInterval
	idleInterval := cfg.IdlePollInterval
	burstWindow := defaultSwarmBurstWindow
	if interval <= 0 {
		if strings.TrimSpace(cfg.Resolve.WSLDistro) != "" {
			interval = DefaultWSLPollInterval
			if idleInterval <= 0 {
				idleInterval = DefaultWSLIdlePollInterval
			}
		} else {
			interval = DefaultLocalPollInterval
			if idleInterval <= 0 {
				idleInterval = DefaultLocalIdlePollInterval
			}
		}
	} else {
		if idleInterval <= 0 {
			idleInterval = interval
		} else if idleInterval < burstWindow {
			burstWindow = 2 * interval
		}
	}
	if idleInterval < interval {
		idleInterval = interval
	}
	return &Watcher{
		cfg:          cfg,
		interval:     interval,
		idleInterval: idleInterval,
		burstWindow:  burstWindow,
		nudgeCh:      make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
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

	timer := time.NewTimer(w.nextPollInterval(time.Now()))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.stopCh:
			return
		case <-w.nudgeCh:
			w.noteBurst(time.Now())
			w.pollOnce(ctx)
			resetSwarmTimer(timer, w.nextPollInterval(time.Now()))
		case <-timer.C:
			w.pollOnce(ctx)
			timer.Reset(w.nextPollInterval(time.Now()))
		}
	}
}

func resetSwarmTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

func (w *Watcher) noteBurst(now time.Time) {
	if w.idleInterval <= w.interval {
		return
	}
	until := now.Add(w.burstWindow)
	w.mu.Lock()
	if until.After(w.fastUntil) {
		w.fastUntil = until
	}
	w.mu.Unlock()
}

func (w *Watcher) nextPollInterval(now time.Time) time.Duration {
	if w.idleInterval <= w.interval {
		return w.interval
	}
	w.mu.Lock()
	active := w.latest.HasSwarm && (w.latest.Status == StatusLive || w.latest.ActiveCount > 0)
	burst := !w.fastUntil.IsZero() && now.Before(w.fastUntil)
	w.mu.Unlock()
	if active || burst {
		return w.interval
	}
	return w.idleInterval
}

func (w *Watcher) resolveDirCached(ctx context.Context) (string, string, bool) {
	w.mu.Lock()
	dir := w.cachedSwarmDir
	root := w.cachedAppDataRoot
	w.mu.Unlock()
	if dir != "" && root != "" {
		if info, err := os.Lstat(filepath.Join(dir, "swarm.json")); err == nil && info.Mode().IsRegular() {
			return dir, root, true
		}
	}
	swarmDir, appDataRoot, ok, err := ResolveSwarmDir(ctx, w.cfg.Resolve)
	if err != nil || !ok {
		if dir != "" {
			w.mu.Lock()
			w.cachedSwarmDir = ""
			w.cachedAppDataRoot = ""
			w.mu.Unlock()
		}
		return "", "", false
	}
	w.mu.Lock()
	w.cachedSwarmDir = swarmDir
	w.cachedAppDataRoot = appDataRoot
	w.mu.Unlock()
	return swarmDir, appDataRoot, true
}

func (w *Watcher) pollOnce(ctx context.Context) {
	swarmDir, appDataRoot, ok := w.resolveDirCached(ctx)
	if !ok {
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
	if w.idleInterval > w.interval {
		until := time.Now().Add(w.burstWindow)
		if until.After(w.fastUntil) {
			w.fastUntil = until
		}
	}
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
		if m.Internal || m.Group != GroupActive || m.ConversationID == "" {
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
