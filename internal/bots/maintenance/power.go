package maintenance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// WakeSettle is the post-wake settling window required before scheduled runs start.
	WakeSettle = 2 * time.Minute
	// SleepGapThreshold is the wall-vs-monotonic drift above which a run is classified as slept.
	SleepGapThreshold = 10 * time.Second
	// AwakeClockHeartbeat is the background heartbeat interval for sleep-gap observation.
	AwakeClockHeartbeat = 20 * time.Second
)

var (
	// ErrInterruptedBySleep indicates host sleep interrupted a run and callers
	// must retry without incrementing the 10-failure auto-pause counter.
	ErrInterruptedBySleep = errors.New("bots/maintenance: background run interrupted by host sleep")
	// ErrRunDeferred indicates a scheduled run was deferred by wake-settle, dark-wake, or pause state.
	ErrRunDeferred = errors.New("bots/maintenance: background run deferred")
	// ErrRunOver indicates a run exceeded its awake limit or was already finished.
	ErrRunOver = errors.New("bots/maintenance: background run over")
	// ErrRunWithheld indicates delivery was withheld at the synchronous pre-delivery gate.
	ErrRunWithheld = errors.New("bots/maintenance: background run withheld")
)

// MacOSWakeReading classifies the output of `pmset -g systemstate`.
type MacOSWakeReading string

const (
	WakeFull     MacOSWakeReading = "full"
	WakeDark     MacOSWakeReading = "dark"
	WakeUnlisted MacOSWakeReading = "unlisted"
	WakeFailed   MacOSWakeReading = "failed"
)

// ParseMacOSSystemCapabilities extracts capability tokens from `pmset -g systemstate` output.
func ParseMacOSSystemCapabilities(output string) ([]string, bool) {
	const marker = "Current System Capabilities are:"
	idx := strings.Index(output, marker)
	if idx < 0 {
		return nil, false
	}
	rest := output[idx+len(marker):]
	if nl := strings.IndexAny(rest, "\r\n"); nl >= 0 {
		rest = rest[:nl]
	}
	return strings.Fields(rest), true
}

// ClassifyMacOSWakeOutput maps `pmset -g systemstate` output to WakeFull, WakeDark, or WakeUnlisted.
func ClassifyMacOSWakeOutput(output string) MacOSWakeReading {
	caps, ok := ParseMacOSSystemCapabilities(output)
	if !ok {
		return WakeUnlisted
	}
	for _, cap := range caps {
		if cap == "Graphics" {
			return WakeFull
		}
	}
	return WakeDark
}

// AwakeClockSources provides injectable wall and monotonic time sources for AwakeClock.
type AwakeClockSources struct {
	WallNow func() time.Time
	MonoNow func() time.Duration
}

// AwakeClock tracks elapsed awake time excluding host suspensions and unreported
// wall-clock sleep jumps exceeding SleepGapThreshold.
type AwakeClock struct {
	mu           sync.Mutex
	wallNow      func() time.Time
	monoNow      func() time.Duration
	createdWall  time.Time
	createdMono  time.Duration
	sampleWall   time.Time
	sampleMono   time.Duration
	slept        time.Duration
	suspended    bool
	suspendedAt  time.Duration
	hasLastWake  bool
	lastWakeAt   time.Duration
	suspends     int64
	epoch        int64
	gapThreshold time.Duration
}

// NewAwakeClock creates an AwakeClock using sources (or system clocks when nil).
func NewAwakeClock(sources AwakeClockSources) *AwakeClock {
	boot := time.Now()
	wallFn := sources.WallNow
	if wallFn == nil {
		wallFn = func() time.Time { return time.Now().UTC() }
	}
	monoFn := sources.MonoNow
	if monoFn == nil {
		monoFn = func() time.Duration { return time.Since(boot) }
	}
	w0 := wallFn().UTC()
	m0 := monoFn()
	return &AwakeClock{
		wallNow:      wallFn,
		monoNow:      monoFn,
		createdWall:  w0,
		createdMono:  m0,
		sampleWall:   w0,
		sampleMono:   m0,
		gapThreshold: SleepGapThreshold,
	}
}

// Now returns the current awake-anchored timestamp (standing still during sleep).
func (c *AwakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.observeLocked()
	return c.createdWall.Add(c.awakeLocked(m))
}

// WallNow returns the current wall-clock timestamp.
func (c *AwakeClock) WallNow() time.Time {
	return c.wallNow().UTC()
}

// AwakeElapsed returns total awake duration since clock creation.
func (c *AwakeClock) AwakeElapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.observeLocked()
	return c.awakeLocked(m)
}

// Settled reports whether the host is awake and at least settle has elapsed
// since the last observed wake or sleep-gap recovery.
func (c *AwakeClock) Settled(settle time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.observeLocked()
	if c.suspended {
		return false
	}
	if !c.hasLastWake {
		return true
	}
	return c.awakeLocked(m)-c.lastWakeAt >= settle
}

// Suspend records an OS suspend event, pausing awake time progression.
func (c *AwakeClock) Suspend() {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.observeLocked()
	c.epoch++
	if !c.suspended {
		c.suspended = true
		c.suspendedAt = m
		c.suspends++
	}
}

// Resume records an OS resume event, excluding the suspended span and starting WakeSettle.
func (c *AwakeClock) Resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.observeLocked()
	c.epoch++
	if c.suspended {
		if delta := m - c.suspendedAt; delta > 0 {
			c.slept += delta
		}
		c.suspended = false
		c.lastWakeAt = c.awakeLocked(m)
		c.hasLastWake = true
	}
}

// Suspends returns the total count of reported suspend events and detected sleep gaps.
func (c *AwakeClock) Suspends() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observeLocked()
	return c.suspends
}

// Epoch returns a monotonically increasing counter bumped on every suspend, resume, or sleep gap.
func (c *AwakeClock) Epoch() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observeLocked()
	return c.epoch
}

func (c *AwakeClock) awakeLocked(m time.Duration) time.Duration {
	elapsed := m - c.createdMono - c.slept
	if c.suspended {
		elapsed -= m - c.suspendedAt
	}
	if elapsed < 0 {
		return 0
	}
	return elapsed
}

func (c *AwakeClock) observeLocked() time.Duration {
	w := c.wallNow().UTC()
	m := c.monoNow()
	wallDelta := w.Sub(c.sampleWall)
	monoDelta := m - c.sampleMono
	c.sampleWall = w
	c.sampleMono = m
	drift := wallDelta - monoDelta
	if drift > c.gapThreshold || monoDelta < 0 {
		c.epoch++
		if !c.suspended {
			c.suspends++
			c.lastWakeAt = c.awakeLocked(m)
			c.hasLastWake = true
		}
	}
	return m
}

// BackgroundRunPower abstracts host power checks, awake timing, and idle-sleep holds.
type BackgroundRunPower struct {
	Clock        *AwakeClock
	ReadFullWake func(ctx context.Context) (bool, bool, error)
	HoldAwake    func() func()
	Settle       time.Duration
}

// NewSystemBackgroundRunPower constructs a BackgroundRunPower backed by platform hooks.
func NewSystemBackgroundRunPower(clock *AwakeClock) *BackgroundRunPower {
	if clock == nil {
		clock = NewAwakeClock(AwakeClockSources{})
	}
	return &BackgroundRunPower{
		Clock:        clock,
		ReadFullWake: ReadPlatformFullWake,
		HoldAwake:    HoldIdleSleep,
		Settle:       WakeSettle,
	}
}

// Settled reports whether the host has been awake for at least p.Settle (default WakeSettle).
func (p *BackgroundRunPower) Settled() bool {
	settle := p.Settle
	if settle <= 0 {
		settle = WakeSettle
	}
	return p.Clock.Settled(settle)
}

// CheckFullWake performs a fresh full-wake check, ensuring the host stayed settled
// with no power epoch change across the read.
func (p *BackgroundRunPower) CheckFullWake(ctx context.Context) bool {
	if !p.Settled() {
		return false
	}
	gen := p.Clock.Epoch()
	readFn := p.ReadFullWake
	if readFn == nil {
		readFn = ReadPlatformFullWake
	}
	full, known, err := readFn(ctx)
	if err != nil || !known || !full {
		return false
	}
	return p.Settled() && p.Clock.Epoch() == gen
}

// BackgroundRunWatch tracks one background run's awake duration, sleep interruption,
// and idle-sleep assertion lifecycle.
type BackgroundRunWatch struct {
	mu            sync.Mutex
	power         *BackgroundRunPower
	limit         time.Duration
	startWall     time.Time
	startAwake    time.Duration
	startSuspends int64
	release       func()
	ended         bool
	sleptAtEnd    bool
}

// WatchRun starts tracking a background run and acquires an OS idle-sleep hold.
func (p *BackgroundRunPower) WatchRun(limit time.Duration) *BackgroundRunWatch {
	var release func()
	if p.HoldAwake != nil {
		release = p.HoldAwake()
	}
	return &BackgroundRunWatch{
		power:         p,
		limit:         limit,
		startWall:     p.Clock.WallNow(),
		startAwake:    p.Clock.AwakeElapsed(),
		startSuspends: p.Clock.Suspends(),
		release:       release,
	}
}

// AwakeFor returns how long the run has been executing while the host was awake.
func (w *BackgroundRunWatch) AwakeFor() time.Duration {
	return w.power.Clock.AwakeElapsed() - w.startAwake
}

// TimedOut reports whether awake execution time has reached the run limit.
func (w *BackgroundRunWatch) TimedOut() bool {
	return w.limit > 0 && w.AwakeFor() >= w.limit
}

// Slept reports whether a suspend or wall-clock sleep gap (>10s) occurred during the run.
func (w *BackgroundRunWatch) Slept() bool {
	w.mu.Lock()
	if w.ended {
		slept := w.sleptAtEnd
		w.mu.Unlock()
		return slept
	}
	w.mu.Unlock()
	if w.power.Clock.Suspends() > w.startSuspends {
		return true
	}
	wallElapsed := w.power.Clock.WallNow().Sub(w.startWall)
	return wallElapsed-w.AwakeFor() > SleepGapThreshold
}

// ClassifyError converts an error into ErrInterruptedBySleep when host sleep
// interrupted the run so callers retry without incrementing auto-pause failure counters.
func (w *BackgroundRunWatch) ClassifyError(err error) error {
	if err == nil {
		return nil
	}
	if w.Slept() {
		return fmt.Errorf("%w: %v", ErrInterruptedBySleep, err)
	}
	return err
}

// ShouldCountFailure reports whether err should increment a bot's consecutive failure counter.
func (w *BackgroundRunWatch) ShouldCountFailure(err error) bool {
	if err == nil {
		return false
	}
	return !errors.Is(err, ErrInterruptedBySleep) && !w.Slept()
}

// ReleaseHold releases the OS idle-sleep assertion while continuing sleep tracking.
func (w *BackgroundRunWatch) ReleaseHold() {
	w.mu.Lock()
	fn := w.release
	w.release = nil
	w.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// End finalizes sleep state tracking and releases any held idle-sleep assertion.
func (w *BackgroundRunWatch) End() {
	slept := w.Slept()
	w.mu.Lock()
	w.sleptAtEnd = slept
	w.ended = true
	fn := w.release
	w.release = nil
	w.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// RunGate enforces the double-checked wake-settle, full-wake, and pause gate
// before a background run's opening message and synchronously before delivery.
type RunGate struct {
	mu            sync.Mutex
	power         *BackgroundRunPower
	watch         *BackgroundRunWatch
	scheduled     bool
	mayStart      func() bool
	finished      bool
	deferred      bool
	withheld      bool
	kept          bool
	hasAdmittedIn bool
	admittedEpoch int64
}

// NewRunGate constructs a double-checked RunGate for a background run.
func NewRunGate(power *BackgroundRunPower, watch *BackgroundRunWatch, scheduled bool, mayStart func() bool) *RunGate {
	if mayStart == nil {
		mayStart = func() bool { return true }
	}
	return &RunGate{
		power:     power,
		watch:     watch,
		scheduled: scheduled,
		mayStart:  mayStart,
	}
}

// BeforeFirstMessage executes the asynchronous pre-admission gate check.
func (g *RunGate) BeforeFirstMessage(ctx context.Context) error {
	if g.isFenced() {
		return ErrRunOver
	}
	if g.scheduled {
		epoch := g.power.Clock.Epoch()
		if !g.mayStart() || !g.power.CheckFullWake(ctx) || !g.mayStart() || g.power.Clock.Epoch() != epoch {
			g.mu.Lock()
			g.deferred = true
			g.mu.Unlock()
			return ErrRunDeferred
		}
		g.mu.Lock()
		g.admittedEpoch = epoch
		g.hasAdmittedIn = true
		g.mu.Unlock()
	}
	if g.isFenced() {
		return ErrRunOver
	}
	return nil
}

// BeforeDelivery performs the synchronous second gate check right before delivery,
// ensuring no power event, pause, or timeout occurred after BeforeFirstMessage.
func (g *RunGate) BeforeDelivery() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	fenced := g.finished || (g.watch != nil && g.watch.TimedOut())
	held := !fenced && (!g.scheduled || (g.hasAdmittedIn &&
		g.power.Settled() &&
		g.power.Clock.Epoch() == g.admittedEpoch &&
		g.mayStart()))
	if !held {
		g.withheld = true
		if !fenced {
			g.deferred = true
		}
	} else {
		g.kept = true
	}
	return held
}

// AfterStart returns ErrRunWithheld if delivery was withheld at BeforeDelivery.
func (g *RunGate) AfterStart() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.withheld {
		return ErrRunWithheld
	}
	return nil
}

// Finish marks the gate closed so no further messages may pass.
func (g *RunGate) Finish() {
	g.mu.Lock()
	g.finished = true
	g.mu.Unlock()
}

// Deferred reports whether the run was deferred due to wake, dark-wake, or pause state.
func (g *RunGate) Deferred() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.deferred
}

// Kept reports whether the opening message passed delivery admission.
func (g *RunGate) Kept() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.kept
}

func (g *RunGate) isFenced() bool {
	g.mu.Lock()
	finished := g.finished
	g.mu.Unlock()
	return finished || (g.watch != nil && g.watch.TimedOut())
}
