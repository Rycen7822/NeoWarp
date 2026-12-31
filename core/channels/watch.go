package channels

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

const (
	DefaultWatchInterval     = 3 * time.Second
	MinWatchThrottleInterval = 3 * time.Second
	MaxWatchThrottleInterval = 5 * time.Second
	DefaultIdleSlowdownAfter = 30 * time.Second
	DefaultMaxIdleInterval   = 15 * time.Second
	DefaultAlertCooldown     = 60 * time.Second
	defaultDedupPurgeEvery   = time.Hour
)

// EvaluateRequest identifies the local board or widget to evaluate into a SurfaceSnapshot.
type EvaluateRequest struct {
	SurfaceID  string
	SourceKind string
	SourceID   string
}

// SourceSummary describes one available board or widget source discoverable via /boards.
type SourceSummary struct {
	SourceKind string
	SourceID   string
	Title      string
	Status     channelv1.SurfaceStatus
}

// SurfaceEvaluator evaluates local boards or widgets into platform-agnostic SurfaceSnapshots.
type SurfaceEvaluator interface {
	EvaluateSurface(ctx context.Context, req EvaluateRequest) (channelv1.SurfaceSnapshot, error)
	ListSources(ctx context.Context) ([]SourceSummary, error)
}

// SurfaceDeliverer delivers SurfaceSnapshots and alerts to a channel plugin host.
type SurfaceDeliverer interface {
	PublishSurface(ctx context.Context, channelID string, params channelv1.SurfacePublishParams) (channelv1.SurfacePublishResult, error)
	UpdateSurface(ctx context.Context, channelID string, params channelv1.SurfaceUpdateParams) (channelv1.SurfaceUpdateResult, error)
	AlertSurface(ctx context.Context, channelID string, params channelv1.SurfaceAlertParams) (channelv1.SurfaceAlertResult, error)
}

// PreviewCapturer renders visual fallback blocks offscreen when a desktop bridge is available.
type PreviewCapturer interface {
	CapturePreview(ctx context.Context, req channelv1.CapturePreviewParams) (channelv1.CapturePreviewResult, error)
}

// WatchOptions configures WatchManager dependencies, throttling, idle slowdown, and cooldowns.
type WatchOptions struct {
	Store             *Store
	Evaluator         SurfaceEvaluator
	Deliverer         SurfaceDeliverer
	Previewer         PreviewCapturer
	DefaultInterval   time.Duration
	MinInterval       time.Duration
	IdleSlowdownAfter time.Duration
	MaxIdleInterval   time.Duration
	AlertCooldown     time.Duration
	TickInterval      time.Duration
	Clock             func() time.Time
}

// WatchRequest registers a board or widget surface to sync to a remote channel thread.
type WatchRequest struct {
	SurfaceID        string
	ChannelID        string
	SourceKind       string
	SourceID         string
	ExternalThreadID string
	Title            string
	MinIntervalMs    int
}

type watchedEntry struct {
	rec           SurfaceRecord
	lastEvalAt    time.Time
	lastChangedAt time.Time
	lastStatus    channelv1.SurfaceStatus
	syncing       bool
}

// WatchManager polls subscribed surfaces with throttle, idle slowdown, SHA-256 dedup, and alerts.
type WatchManager struct {
	store             *Store
	evaluator         SurfaceEvaluator
	deliverer         SurfaceDeliverer
	previewer         PreviewCapturer
	defaultInterval   time.Duration
	minInterval       time.Duration
	idleSlowdownAfter time.Duration
	maxIdleInterval   time.Duration
	alertCooldown     time.Duration
	tickInterval      time.Duration
	now               func() time.Time

	mu          sync.Mutex
	entries     map[string]*watchedEntry
	lastPurgeAt time.Time
	stopLoop    context.CancelFunc
	loopDone    chan struct{}
	wakeCh      chan struct{}
}

// NewWatchManager creates a WatchManager with platform-agnostic evaluation and delivery hooks.
func NewWatchManager(opts WatchOptions) *WatchManager {
	minInt := defaultDuration(opts.MinInterval, MinWatchThrottleInterval)
	defInt := max(defaultDuration(opts.DefaultInterval, DefaultWatchInterval), minInt)
	idleAfter := defaultDuration(opts.IdleSlowdownAfter, DefaultIdleSlowdownAfter)
	maxIdle := max(defaultDuration(opts.MaxIdleInterval, DefaultMaxIdleInterval), defInt)
	alertCD := defaultDuration(opts.AlertCooldown, DefaultAlertCooldown)
	tick := defaultDuration(opts.TickInterval, min(time.Second, defInt))
	return &WatchManager{
		store:             opts.Store,
		evaluator:         opts.Evaluator,
		deliverer:         opts.Deliverer,
		previewer:         opts.Previewer,
		defaultInterval:   defInt,
		minInterval:       minInt,
		idleSlowdownAfter: idleAfter,
		maxIdleInterval:   maxIdle,
		alertCooldown:     alertCD,
		tickInterval:      tick,
		now:               defaultClock(opts.Clock),
		entries:           make(map[string]*watchedEntry),
		wakeCh:            make(chan struct{}, 1),
	}
}

func (m *WatchManager) notifyWake() {
	if m == nil || m.wakeCh == nil {
		return
	}
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

func (m *WatchManager) nextWakeDelay() (time.Duration, bool) {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()

	var minWait time.Duration
	hasWait := false
	for _, e := range m.entries {
		if e.rec.Paused || e.syncing {
			continue
		}
		var rem time.Duration
		if e.lastEvalAt.IsZero() {
			rem = m.tickInterval
		} else {
			rem = m.effectiveInterval(e, now) - now.Sub(e.lastEvalAt)
			if rem < m.tickInterval {
				rem = m.tickInterval
			}
		}
		if !hasWait || rem < minWait {
			minWait = rem
			hasWait = true
		}
	}
	if m.store != nil {
		var purgeRem time.Duration
		if m.lastPurgeAt.IsZero() {
			purgeRem = defaultDedupPurgeEvery
		} else {
			purgeRem = defaultDedupPurgeEvery - now.Sub(m.lastPurgeAt)
			if purgeRem < time.Second {
				purgeRem = time.Second
			}
		}
		if !hasWait || purgeRem < minWait {
			minWait = purgeRem
			hasWait = true
		}
	}
	return minWait, hasWait
}

// LoadFromStore restores persisted channel_surfaces records (including external_ref_json) into memory.
func (m *WatchManager) LoadFromStore(ctx context.Context) (int, error) {
	if m == nil || m.store == nil {
		return 0, nil
	}
	list, err := m.store.ListSurfaces(ctx, "")
	if err != nil {
		return 0, err
	}
	now := m.now()
	m.mu.Lock()
	for _, rec := range list {
		lastChanged := rec.LastPushedAt
		if lastChanged.IsZero() {
			lastChanged = now
		}
		m.entries[rec.SurfaceID] = &watchedEntry{
			rec:           cloneSurfaceRecord(rec),
			lastChangedAt: lastChanged,
			lastStatus:    rec.Status,
		}
	}
	m.mu.Unlock()
	if len(list) > 0 {
		m.notifyWake()
	}
	return len(list), nil
}

// Start restores persisted watches and begins the background polling loop.
func (m *WatchManager) Start(ctx context.Context) error {
	if _, err := m.LoadFromStore(ctx); err != nil {
		return err
	}
	m.maybePurgeExpiredEvents(ctx)
	m.mu.Lock()
	if m.stopLoop != nil {
		m.mu.Unlock()
		return nil
	}
	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.stopLoop = cancel
	m.loopDone = done
	m.mu.Unlock()

	go func() {
		defer close(done)
		var timer *time.Timer
		defer func() {
			if timer != nil {
				timer.Stop()
			}
		}()
		for {
			wait, hasWait := m.nextWakeDelay()
			if !hasWait {
				select {
				case <-loopCtx.Done():
					return
				case <-m.wakeCh:
					continue
				}
			}
			if timer == nil {
				timer = time.NewTimer(wait)
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(wait)
			}
			select {
			case <-loopCtx.Done():
				return
			case <-m.wakeCh:
				continue
			case <-timer.C:
				_ = m.TickOnce(loopCtx)
			}
		}
	}()
	return nil
}

// Stop halts the background watch loop and waits for completion.
func (m *WatchManager) Stop() {
	m.mu.Lock()
	cancel := m.stopLoop
	done := m.loopDone
	m.stopLoop = nil
	m.loopDone = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// Watch persists a new surface subscription and triggers an immediate initial publish.
func (m *WatchManager) Watch(ctx context.Context, req WatchRequest) (SurfaceRecord, error) {
	cid := strings.ToLower(strings.TrimSpace(req.ChannelID))
	tid := strings.TrimSpace(req.ExternalThreadID)
	srcID := strings.TrimSpace(req.SourceID)
	if cid == "" || tid == "" || srcID == "" {
		return SurfaceRecord{}, errors.New("channels: channel_id, external_thread_id, and source_id are required")
	}
	sid := strings.TrimSpace(req.SurfaceID)
	if sid == "" {
		var err error
		sid, err = newRandomID("surf")
		if err != nil {
			return SurfaceRecord{}, err
		}
	}
	intervalMs := req.MinIntervalMs
	if intervalMs <= 0 {
		intervalMs = int(m.defaultInterval / time.Millisecond)
	}
	if minMs := int(m.minInterval / time.Millisecond); intervalMs < minMs {
		intervalMs = minMs
	}
	now := m.now()
	rec := SurfaceRecord{
		SurfaceID:        sid,
		ChannelID:        cid,
		SourceKind:       normalizeSourceKind(req.SourceKind),
		SourceID:         srcID,
		ExternalThreadID: tid,
		ExternalRef:      json.RawMessage("{}"),
		Title:            strings.TrimSpace(req.Title),
		Status:           channelv1.StatusRunning,
		MinIntervalMs:    intervalMs,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if m.store != nil {
		if err := m.store.UpsertSurface(ctx, rec); err != nil {
			return SurfaceRecord{}, err
		}
	}
	m.mu.Lock()
	m.entries[sid] = &watchedEntry{
		rec:           cloneSurfaceRecord(rec),
		lastChangedAt: now,
		lastStatus:    rec.Status,
	}
	m.mu.Unlock()
	m.notifyWake()

	if _, err := m.SyncSurface(ctx, sid, false); err != nil {
		return m.getRecordOr(sid, rec), err
	}
	return m.getRecordOr(sid, rec), nil
}

// Unwatch removes a surface subscription from memory and persistent storage.
func (m *WatchManager) Unwatch(ctx context.Context, surfaceID string) error {
	sid := strings.TrimSpace(surfaceID)
	if sid == "" {
		return ErrNotFound
	}
	m.mu.Lock()
	delete(m.entries, sid)
	m.mu.Unlock()
	m.notifyWake()
	if m.store != nil {
		return m.store.DeleteSurface(ctx, sid)
	}
	return nil
}

// SetPaused pauses or resumes periodic updates for surfaceID.
func (m *WatchManager) SetPaused(ctx context.Context, surfaceID string, paused bool) error {
	sid := strings.TrimSpace(surfaceID)
	m.mu.Lock()
	entry, ok := m.entries[sid]
	if ok {
		entry.rec.Paused = paused
		if paused {
			entry.rec.Status = channelv1.StatusPaused
		}
		entry.rec.UpdatedAt = m.now()
	}
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	m.notifyWake()
	if m.store != nil {
		return m.store.UpdateSurfacePaused(ctx, sid, paused)
	}
	return nil
}

// ListWatches returns active surface watches, optionally filtered by channelID.
func (m *WatchManager) ListWatches(ctx context.Context, channelID string) ([]SurfaceRecord, error) {
	if m.store != nil {
		return m.store.ListSurfaces(ctx, channelID)
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []SurfaceRecord
	for _, e := range m.entries {
		if cid == "" || e.rec.ChannelID == cid {
			out = append(out, cloneSurfaceRecord(e.rec))
		}
	}
	return out, nil
}

// ListSources delegates to the injected SurfaceEvaluator to list available boards and widgets.
func (m *WatchManager) ListSources(ctx context.Context) ([]SourceSummary, error) {
	if m == nil || m.evaluator == nil {
		return nil, nil
	}
	return m.evaluator.ListSources(ctx)
}

// CapturePreview forwards host.capture_preview to the optional desktop PreviewCapturer.
func (m *WatchManager) CapturePreview(
	ctx context.Context,
	req channelv1.CapturePreviewParams,
) (channelv1.CapturePreviewResult, error) {
	if m == nil || m.previewer == nil {
		return channelv1.CapturePreviewResult{
			Available: false,
			Reason:    "unavailable",
		}, nil
	}
	return m.previewer.CapturePreview(ctx, req)
}

// TickOnce evaluates every due unpaused surface respecting throttle and idle slowdown windows.
func (m *WatchManager) TickOnce(ctx context.Context) error {
	m.maybePurgeExpiredEvents(ctx)
	now := m.now()
	var dueIDs []string
	m.mu.Lock()
	for id, e := range m.entries {
		if e.rec.Paused || e.syncing {
			continue
		}
		if e.lastEvalAt.IsZero() || now.Sub(e.lastEvalAt) >= m.effectiveInterval(e, now) {
			dueIDs = append(dueIDs, id)
		}
	}
	m.mu.Unlock()

	var errs []error
	for _, id := range dueIDs {
		if ctx.Err() != nil {
			break
		}
		if _, err := m.SyncSurface(ctx, id, false); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// SyncSurface evaluates one surface, deduplicates by SHA-256 hash, publishes or updates, and emits alerts.
func (m *WatchManager) SyncSurface(ctx context.Context, surfaceID string, force bool) (bool, error) {
	if m == nil || m.evaluator == nil || m.deliverer == nil {
		return false, errors.New("channels: watch manager evaluator and deliverer are required")
	}
	m.mu.Lock()
	entry, ok := m.entries[surfaceID]
	if !ok {
		m.mu.Unlock()
		return false, ErrNotFound
	}
	if entry.syncing {
		m.mu.Unlock()
		return false, nil
	}
	entry.syncing = true
	rec := cloneSurfaceRecord(entry.rec)
	prevStatus := entry.lastStatus
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		if cur, exists := m.entries[surfaceID]; exists {
			cur.syncing = false
		}
		m.mu.Unlock()
		m.notifyWake()
	}()

	now := m.now()
	snap, err := m.evaluator.EvaluateSurface(ctx, EvaluateRequest{
		SurfaceID:  rec.SurfaceID,
		SourceKind: rec.SourceKind,
		SourceID:   rec.SourceID,
	})
	if err != nil {
		m.markEvaluated(surfaceID, now)
		return false, err
	}
	snap.SurfaceID = rec.SurfaceID
	if !snap.Status.Valid() {
		snap.Status = channelv1.StatusRunning
	}
	if strings.TrimSpace(snap.Title) == "" {
		snap.Title = rec.Title
	}
	if strings.TrimSpace(snap.UpdatedAt) == "" {
		snap.UpdatedAt = now.UTC().Format(time.RFC3339)
	}
	hash, err := channelv1.ComputeContentHash(snap)
	if err != nil {
		m.markEvaluated(surfaceID, now)
		return false, err
	}
	snap.ContentHash = hash

	alreadyPublished := hasExternalRef(rec.ExternalRef)
	if !force && alreadyPublished && hash == rec.LastHash {
		m.markEvaluated(surfaceID, now)
		return false, nil
	}

	nextRev := rec.Revision + 1
	if snap.Revision > nextRev {
		nextRev = snap.Revision
	}
	snap.Revision = nextRev

	var nextRef json.RawMessage
	if !alreadyPublished {
		res, perr := m.deliverer.PublishSurface(ctx, rec.ChannelID, channelv1.SurfacePublishParams{
			SurfaceID:        rec.SurfaceID,
			ExternalThreadID: rec.ExternalThreadID,
			Snapshot:         snap,
		})
		if perr != nil {
			m.markEvaluated(surfaceID, now)
			return false, perr
		}
		nextRef = res.ExternalRef
	} else {
		res, uerr := m.deliverer.UpdateSurface(ctx, rec.ChannelID, channelv1.SurfaceUpdateParams{
			SurfaceID:        rec.SurfaceID,
			ExternalThreadID: rec.ExternalThreadID,
			ExternalRef:      rec.ExternalRef,
			Snapshot:         snap,
		})
		if uerr != nil {
			m.markEvaluated(surfaceID, now)
			return false, uerr
		}
		if hasExternalRef(res.ExternalRef) {
			nextRef = res.ExternalRef
		} else {
			nextRef = rec.ExternalRef
		}
	}
	if !hasExternalRef(nextRef) {
		nextRef = json.RawMessage("{}")
	}

	if m.store != nil {
		if err := m.store.UpdateSurfaceDelivery(
			ctx, rec.SurfaceID, nextRef, snap.Title, snap.Status, nextRev, hash, now,
		); err != nil && !errors.Is(err, ErrNotFound) {
			return false, err
		}
	}

	m.mu.Lock()
	if cur, exists := m.entries[surfaceID]; exists {
		cur.rec.ExternalRef = append(json.RawMessage(nil), nextRef...)
		if snap.Title != "" {
			cur.rec.Title = snap.Title
		}
		cur.rec.Status = snap.Status
		cur.rec.Revision = nextRev
		cur.rec.LastHash = hash
		cur.rec.LastPushedAt = now
		cur.rec.UpdatedAt = now
		cur.lastEvalAt = now
		cur.lastChangedAt = now
		cur.lastStatus = snap.Status
	}
	m.mu.Unlock()

	m.maybeEmitAlert(ctx, rec, nextRef, prevStatus, snap, now)
	return true, nil
}

func (m *WatchManager) maybeEmitAlert(
	ctx context.Context,
	rec SurfaceRecord,
	ref json.RawMessage,
	prevStatus channelv1.SurfaceStatus,
	snap channelv1.SurfaceSnapshot,
	now time.Time,
) {
	sev, code, msg, ok := detectAlertCondition(prevStatus, snap)
	if !ok {
		return
	}
	if !rec.LastAlertAt.IsZero() && now.Sub(rec.LastAlertAt) < m.alertCooldown {
		return
	}
	_, err := m.deliverer.AlertSurface(ctx, rec.ChannelID, channelv1.SurfaceAlertParams{
		SurfaceID:        rec.SurfaceID,
		ExternalThreadID: rec.ExternalThreadID,
		ExternalRef:      ref,
		Severity:         sev,
		Title:            snap.Title,
		Message:          msg,
		Code:             code,
		Timestamp:        now.UTC().Format(time.RFC3339),
	})
	if err != nil {
		return
	}
	if m.store != nil {
		_ = m.store.UpdateSurfaceAlertAt(ctx, rec.SurfaceID, now)
	}
	m.mu.Lock()
	if cur, exists := m.entries[rec.SurfaceID]; exists {
		cur.rec.LastAlertAt = now
	}
	m.mu.Unlock()
}

func (m *WatchManager) effectiveInterval(e *watchedEntry, now time.Time) time.Duration {
	base := m.defaultInterval
	if e.rec.MinIntervalMs > 0 {
		base = time.Duration(e.rec.MinIntervalMs) * time.Millisecond
	}
	if base < m.minInterval {
		base = m.minInterval
	}
	if !e.lastChangedAt.IsZero() && now.Sub(e.lastChangedAt) >= m.idleSlowdownAfter {
		slowed := base * 2
		if slowed > m.maxIdleInterval {
			slowed = m.maxIdleInterval
		}
		if slowed > base {
			return slowed
		}
	}
	return base
}

func (m *WatchManager) markEvaluated(surfaceID string, now time.Time) {
	m.mu.Lock()
	if cur, exists := m.entries[surfaceID]; exists {
		cur.lastEvalAt = now
	}
	m.mu.Unlock()
}

func (m *WatchManager) maybePurgeExpiredEvents(ctx context.Context) {
	if m == nil || m.store == nil {
		return
	}
	now := m.now()
	m.mu.Lock()
	if !m.lastPurgeAt.IsZero() && now.Sub(m.lastPurgeAt) < defaultDedupPurgeEvery {
		m.mu.Unlock()
		return
	}
	m.lastPurgeAt = now
	m.mu.Unlock()
	_, _ = m.store.PurgeExpiredEvents(ctx)
}

func (m *WatchManager) getRecordOr(surfaceID string, fallback SurfaceRecord) SurfaceRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.entries[surfaceID]; ok {
		return cloneSurfaceRecord(cur.rec)
	}
	return fallback
}

func detectAlertCondition(
	prevStatus channelv1.SurfaceStatus,
	snap channelv1.SurfaceSnapshot,
) (channelv1.AlertSeverity, string, string, bool) {
	if snap.Status == channelv1.StatusError && prevStatus != channelv1.StatusError {
		return channelv1.AlertError, "status_error", fmt.Sprintf("Surface %q entered error state", snap.Title), true
	}
	if snap.Status == channelv1.StatusWarn && prevStatus != channelv1.StatusWarn && prevStatus != channelv1.StatusError {
		return channelv1.AlertWarn, "status_warn", fmt.Sprintf("Surface %q entered warning state", snap.Title), true
	}
	if hasChartAlertPoint(snap.Blocks) {
		return channelv1.AlertWarn, "chart_anomaly", fmt.Sprintf("Anomaly detected on surface %q", snap.Title), true
	}
	return "", "", "", false
}

func hasChartAlertPoint(blocks []channelv1.SurfaceBlock) bool {
	for _, b := range blocks {
		if b.Kind == channelv1.BlockChart && b.Chart != nil {
			for _, series := range b.Chart.Series {
				for _, pt := range series.Points {
					if pt.Alert {
						return true
					}
				}
			}
		}
		if b.Kind == channelv1.BlockCollapsible && b.Collapsible != nil && hasChartAlertPoint(b.Collapsible.Children) {
			return true
		}
	}
	return false
}

func hasExternalRef(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && string(trimmed) != "{}" && string(trimmed) != "null"
}

func cloneSurfaceRecord(r SurfaceRecord) SurfaceRecord {
	r.ExternalRef = append(json.RawMessage(nil), r.ExternalRef...)
	return r
}

func newRandomID(prefix string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return prefix + "-" + hex.EncodeToString(raw[:]), nil
}
