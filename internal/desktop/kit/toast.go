package kit

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// MaxVisibleToasts bounds simultaneously rendered toast notifications.
	MaxVisibleToasts = 3

	// DefaultToastTTL is used when ToastItem.TTL == 0 on a ToastHost that enables
	// bounded auto-expiry. Negative TTL keeps a toast until manually dismissed.
	DefaultToastTTL = 6 * time.Second

	// MaxStatusPillEntries caps tracked (scope, key) entries in StatusPillStore.
	MaxStatusPillEntries = 512
)

// ToastTone selects the semantic severity style of a ToastItem.
type ToastTone string

const (
	ToastInfo    ToastTone = "info"
	ToastSuccess ToastTone = "success"
	ToastWarning ToastTone = "warning"
	ToastError   ToastTone = "error"
)

// NormalizeToastTone maps empty or unknown tones to ToastInfo.
func NormalizeToastTone(tone ToastTone) ToastTone {
	switch strings.ToLower(strings.TrimSpace(string(tone))) {
	case string(ToastSuccess):
		return ToastSuccess
	case string(ToastWarning), "warn":
		return ToastWarning
	case string(ToastError), "danger":
		return ToastError
	default:
		return ToastInfo
	}
}

// ToastItem describes one non-focusing toast notification.
type ToastItem struct {
	ID          string
	Title       string
	Message     string
	Tone        ToastTone
	TargetTabID string
	TTL         time.Duration
	CreatedAt   time.Time
	expiresAt   time.Time
}

// ToastHostConfig configures an optional bounded ToastHost.
type ToastHostConfig struct {
	MaxVisible int
	DefaultTTL time.Duration
	PostUI     func(func()) bool
	Now        func() time.Time
}

// ToastHost maintains a bounded non-focusing toast queue with zero idle timers.
// A single one-shot timer is armed ONLY while at least one expiring toast is
// present, and stopped immediately when all expiring toasts are dismissed or
// cleared.
type ToastHost struct {
	mu         sync.Mutex
	maxVisible int
	defaultTTL time.Duration
	postUI     func(func()) bool
	nowFn      func() time.Time

	nextSeq uint64
	items   []ToastItem
	timer   *time.Timer
	closed  bool

	rev *ui.Signal[uint64]
}

// NewToastHost creates a zero-idle-overhead ToastHost (zero timers, zero goroutines).
func NewToastHost(cfg ...ToastHostConfig) *ToastHost {
	var c ToastHostConfig
	if len(cfg) > 0 {
		c = cfg[0]
	}
	maxVis := c.MaxVisible
	if maxVis <= 0 {
		maxVis = MaxVisibleToasts
	}
	nowFn := c.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ToastHost{
		maxVisible: maxVis,
		defaultTTL: c.DefaultTTL,
		postUI:     c.PostUI,
		nowFn:      nowFn,
		rev:        ui.NewSignal[uint64](0),
	}
}

// SetPostUI configures the optional UI-thread dispatch helper used when a
// one-shot auto-expiry timer fires off the UI thread.
func (h *ToastHost) SetPostUI(fn func(func()) bool) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.postUI = fn
	h.mu.Unlock()
}

// Push enqueues item (evicting the oldest toast if at capacity) and returns its ID.
func (h *ToastHost) Push(item ToastItem) string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ""
	}
	now := h.nowFn()
	h.nextSeq++
	id := strings.TrimSpace(item.ID)
	if id == "" {
		id = fmt.Sprintf("toast-%d", h.nextSeq)
	}
	item.ID = id
	item.Tone = NormalizeToastTone(item.Tone)
	item.Title = strings.TrimSpace(item.Title)
	item.Message = strings.TrimSpace(item.Message)
	item.TargetTabID = strings.TrimSpace(item.TargetTabID)
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	ttl := item.TTL
	if ttl == 0 {
		ttl = h.defaultTTL
	}
	if ttl > 0 {
		item.expiresAt = now.Add(ttl)
	} else {
		item.expiresAt = time.Time{}
	}

	replaced := false
	for i := range h.items {
		if h.items[i].ID == id {
			h.items[i] = item
			replaced = true
			break
		}
	}
	if !replaced {
		h.items = append(h.items, item)
		if len(h.items) > h.maxVisible {
			h.items = append([]ToastItem(nil), h.items[len(h.items)-h.maxVisible:]...)
		}
	}
	h.rearmTimerLocked(now)
	h.mu.Unlock()

	h.bumpSync()
	return id
}

// Dismiss removes the toast matching id. Returns true when a toast was removed.
func (h *ToastHost) Dismiss(id string) bool {
	if h == nil || strings.TrimSpace(id) == "" {
		return false
	}
	h.mu.Lock()
	idx := -1
	for i := range h.items {
		if h.items[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return false
	}
	h.items = append(h.items[:idx], h.items[idx+1:]...)
	h.rearmTimerLocked(h.nowFn())
	h.mu.Unlock()

	h.bumpSync()
	return true
}

// Clear removes all active toasts and stops any pending one-shot expiry timer.
func (h *ToastHost) Clear() {
	if h == nil {
		return
	}
	h.mu.Lock()
	had := len(h.items) > 0
	h.items = nil
	h.stopTimerLocked()
	h.mu.Unlock()

	if had {
		h.bumpSync()
	}
}

// Close stops any active expiry timer and prevents future timer scheduling.
func (h *ToastHost) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.closed = true
	h.items = nil
	h.stopTimerLocked()
	h.mu.Unlock()
}

// Visible returns a snapshot of currently visible toasts (at most MaxVisibleToasts).
func (h *ToastHost) Visible() []ToastItem {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.items) == 0 {
		return nil
	}
	out := make([]ToastItem, len(h.items))
	copy(out, h.items)
	return out
}

// HasActiveTimer reports whether a one-shot expiry timer is currently armed.
func (h *ToastHost) HasActiveTimer() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.timer != nil
}

// Rev returns the reactive revision signal bumped whenever visible toasts change.
func (h *ToastHost) Rev() *ui.Signal[uint64] {
	if h == nil {
		return nil
	}
	return h.rev
}

func (h *ToastHost) bumpSync() {
	if h.rev != nil {
		h.rev.Set(h.rev.Peek() + 1)
	}
}

func (h *ToastHost) bumpAsync() {
	h.mu.Lock()
	post := h.postUI
	closed := h.closed
	h.mu.Unlock()
	if closed || h.rev == nil {
		return
	}
	if post != nil && post(func() { h.bumpSync() }) {
		return
	}
	h.bumpSync()
}

func (h *ToastHost) stopTimerLocked() {
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
}

func (h *ToastHost) rearmTimerLocked(now time.Time) {
	h.stopTimerLocked()
	if h.closed || len(h.items) == 0 {
		return
	}
	var earliest time.Time
	for _, it := range h.items {
		if it.expiresAt.IsZero() {
			continue
		}
		if earliest.IsZero() || it.expiresAt.Before(earliest) {
			earliest = it.expiresAt
		}
	}
	if earliest.IsZero() {
		return
	}
	delay := earliest.Sub(now)
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	h.timer = time.AfterFunc(delay, h.sweepExpired)
}

func (h *ToastHost) sweepExpired() {
	h.mu.Lock()
	if h.closed {
		h.stopTimerLocked()
		h.mu.Unlock()
		return
	}
	now := h.nowFn()
	kept := h.items[:0]
	removed := false
	for _, it := range h.items {
		if !it.expiresAt.IsZero() && !it.expiresAt.After(now) {
			removed = true
			continue
		}
		kept = append(kept, it)
	}
	if len(kept) == 0 {
		h.items = nil
	} else {
		h.items = kept
	}
	h.rearmTimerLocked(now)
	h.mu.Unlock()

	if removed {
		h.bumpAsync()
	}
}

// ToastHostProps configures ToastHostView rendering.
type ToastHostProps struct {
	Tokens    Tokens
	Host      *ToastHost
	OnJumpTab func(tabID string)
	Label     string
}

// ToastHostView renders a non-focusing floating overlay stack of active toasts.
// When the queue is empty, it renders nothing (zero height, zero hit targets).
func ToastHostView(props ToastHostProps) ui.Element {
	if props.Host == nil {
		return ui.Box()
	}
	t := ResolveTokens(props.Tokens)
	label := props.Label
	if label == "" {
		label = t.T(i18n.KeyShellToastNotifications)
	}
	return ui.Box().Style(
		s.Position(s.Absolute),
		s.Right(12),
		s.Bottom(12),
		s.ZIndex(45),
		s.NoShrink(true),
	).Children(func() {
		ui.Dynamic(func() {
			_ = props.Host.rev.Get()
			items := props.Host.Visible()
			ui.Untrack(func() struct{} {
				if len(items) == 0 {
					return struct{}{}
				}
				ui.Column().Role(ui.RoleStatus).Label(label).Style(
					s.Gap(6),
					s.Width(320),
					s.MaxWidth(360),
				).Children(func() {
					for _, it := range items {
						renderToastCard(t, props.Host, it, props.OnJumpTab)
					}
				})
				return struct{}{}
			})
		})
	})
}

func toastToneVisuals(p theme.DerivedPalette, tone ToastTone) (accent theme.RGBA, iconName string, labelKey i18n.Key) {
	switch NormalizeToastTone(tone) {
	case ToastSuccess:
		return p.StatusGreen, icons.CheckCircle, i18n.KeyKitToastSuccess
	case ToastWarning:
		return p.StatusWarning, icons.Warning, i18n.KeyKitToastWarning
	case ToastError:
		return p.StatusError, icons.Error, i18n.KeyKitToastError
	default:
		return p.UIAccentFill(), icons.Info, i18n.KeyKitToastInfo
	}
}

func renderToastCard(t Tokens, host *ToastHost, item ToastItem, onJump func(string)) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	accent, iconName, toneKey := toastToneVisuals(p, item.Tone)
	surface := p.Surface2
	if p.Raw.IsLight {
		surface = p.UIElevatedSurface()
	}
	iconFg := theme.ForegroundColorWithMinimumContrast(accent, surface, theme.MinContrastText)
	title := item.Title
	if title == "" {
		title = t.T(toneKey)
	}
	cardRole := ui.RoleStatus
	if item.Tone == ToastError {
		cardRole = ui.RoleAlert
	}
	id := item.ID
	targetTab := item.TargetTabID

	ui.Row().Role(cardRole).Label(title).Style(
		s.Width(s.Fill),
		s.Align(s.Start),
		s.Gap(8),
		s.Padding(8, 10),
		s.Radius(RadiusMD),
		s.Background(Color(surface)),
		s.BorderWidth(sep),
		s.BorderColor(PopoverBorder(p)),
		PopoverShadow(p),
	).Children(func() {
		ui.Box().Style(
			s.Padding(2, 0, 0, 0),
			s.TextColor(Color(iconFg)),
			s.NoShrink(true),
		).Children(func() {
			icons.Render(iconName, IconSizeControl)
		})

		ui.Column().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Gap(3),
		).Children(func() {
			ui.Text(title).Style(
				ApplyUIFont(t.UIFont),
				s.FontSize(CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(Color(p.TextMain)),
				s.SingleLine(true),
			)
			if item.Message != "" {
				ui.Text(item.Message).Style(
					ApplyUIFont(t.UIFont),
					s.FontSize(CompactFontSize(t.UIFont)),
					s.TextColor(Color(p.TextSub)),
				)
			}
			if targetTab != "" && onJump != nil {
				jumpLabel := t.T(i18n.KeyKitToastJumpToTab)
				ui.Box().Style(s.Padding(3, 0, 0, 0)).Children(func() {
					Button(ButtonProps{
						Tokens:    t,
						Text:      jumpLabel,
						Label:     jumpLabel,
						Variant:   ButtonSecondary,
						Compact:   true,
						KeepFocus: true,
						OnClick: func() {
							onJump(targetTab)
						},
					})
				})
			}
		})

		dismissTip := t.T(i18n.KeyKitToastDismiss)
		IconButton(IconButtonProps{
			Tokens:    t,
			Label:     dismissTip,
			Tooltip:   dismissTip,
			Size:      minIconButtonSize,
			Icon:      icons.Close,
			IconSize:  IconSizeMicro,
			KeepFocus: true,
			OnClick: func() {
				host.Dismiss(id)
			},
		})
	})
}

// StatusPill describes one sidebar/workspace status capsule.
type StatusPill struct {
	Scope    string
	Key      string
	Label    string
	Tone     string
	Color    string
	Icon     string
	Priority int
}

// StatusProgress describes one bounded [0..1] progress indicator.
type StatusProgress struct {
	Scope string
	Key   string
	Value float64
	Label string
}

type statusSlotKey struct {
	scope string
	key   string
}

type statusSlot struct {
	hasPill     bool
	pill        StatusPill
	hasProgress bool
	progress    StatusProgress
	seq         uint64
}

// StatusPillStore maintains a bounded deduped map (max 512 (scope, key) keys)
// of sidebar status pills and progress indicators. Identical updates return
// false and short-circuit without triggering reactive redraws.
type StatusPillStore struct {
	mu      sync.RWMutex
	maxKeys int
	nextSeq uint64
	entries map[statusSlotKey]*statusSlot
	rev     *ui.Signal[uint64]
}

// NewStatusPillStore creates a bounded StatusPillStore (default max 512 keys).
func NewStatusPillStore(maxKeys ...int) *StatusPillStore {
	limit := MaxStatusPillEntries
	if len(maxKeys) > 0 && maxKeys[0] > 0 {
		limit = maxKeys[0]
	}
	return &StatusPillStore{
		maxKeys: limit,
		entries: make(map[statusSlotKey]*statusSlot),
		rev:     ui.NewSignal[uint64](0),
	}
}

func normalizeStatusScope(scope string) string {
	clean := strings.TrimSpace(scope)
	if clean == "" {
		return "global"
	}
	return clean
}

func normalizePill(p StatusPill) (StatusPill, bool) {
	p.Scope = normalizeStatusScope(p.Scope)
	p.Key = strings.TrimSpace(p.Key)
	if p.Key == "" {
		return StatusPill{}, false
	}
	p.Label = strings.TrimSpace(p.Label)
	p.Tone = strings.ToLower(strings.TrimSpace(p.Tone))
	p.Color = strings.ToLower(strings.TrimSpace(p.Color))
	p.Icon = strings.TrimSpace(p.Icon)
	return p, true
}

func normalizeProgress(p StatusProgress) (StatusProgress, bool, bool) {
	p.Scope = normalizeStatusScope(p.Scope)
	p.Key = strings.TrimSpace(p.Key)
	if p.Key == "" {
		return StatusProgress{}, false, false
	}
	p.Label = strings.TrimSpace(p.Label)
	if math.IsNaN(p.Value) || math.IsInf(p.Value, 0) || p.Value < 0 {
		return p, true, true
	}
	if p.Value > 1 {
		p.Value = 1
	}
	return p, true, false
}

// MatchesPill reports whether pill is already identically stored (or already absent
// when pill.Label == "") so callers can short-circuit off the UI thread.
func (st *StatusPillStore) MatchesPill(pill StatusPill) bool {
	if st == nil {
		return true
	}
	norm, ok := normalizePill(pill)
	if !ok {
		return true
	}
	k := statusSlotKey{scope: norm.Scope, key: norm.Key}
	st.mu.RLock()
	defer st.mu.RUnlock()
	slot := st.entries[k]
	if norm.Label == "" {
		return slot == nil || !slot.hasPill
	}
	return slot != nil && slot.hasPill && slot.pill == norm
}

// SetPill upserts or clears (when Label == "") a status pill. Returns true only
// when state changed (false on identical deduped update -> zero redraws).
func (st *StatusPillStore) SetPill(pill StatusPill) bool {
	if st == nil {
		return false
	}
	norm, ok := normalizePill(pill)
	if !ok {
		return false
	}
	k := statusSlotKey{scope: norm.Scope, key: norm.Key}

	st.mu.Lock()
	slot := st.entries[k]
	if norm.Label == "" {
		if slot == nil || !slot.hasPill {
			st.mu.Unlock()
			return false
		}
		slot.hasPill = false
		slot.pill = StatusPill{}
		if !slot.hasProgress {
			delete(st.entries, k)
		}
		st.mu.Unlock()
		st.bump()
		return true
	}
	if slot != nil && slot.hasPill && slot.pill == norm {
		st.mu.Unlock()
		return false
	}
	if slot == nil {
		st.evictIfFullLocked()
		slot = &statusSlot{}
		st.entries[k] = slot
	}
	st.nextSeq++
	slot.hasPill = true
	slot.pill = norm
	slot.seq = st.nextSeq
	st.mu.Unlock()

	st.bump()
	return true
}

// MatchesProgress reports whether prog is already identically stored (or already
// absent when prog.Value < 0) so callers can short-circuit off the UI thread.
func (st *StatusPillStore) MatchesProgress(prog StatusProgress) bool {
	if st == nil {
		return true
	}
	norm, ok, isClear := normalizeProgress(prog)
	if !ok {
		return true
	}
	k := statusSlotKey{scope: norm.Scope, key: norm.Key}
	st.mu.RLock()
	defer st.mu.RUnlock()
	slot := st.entries[k]
	if isClear {
		return slot == nil || !slot.hasProgress
	}
	return slot != nil && slot.hasProgress && slot.progress == norm
}

// SetProgress upserts or clears (when Value < 0) a progress bar. Returns true
// only when state changed (false on identical deduped update -> zero redraws).
func (st *StatusPillStore) SetProgress(prog StatusProgress) bool {
	if st == nil {
		return false
	}
	norm, ok, isClear := normalizeProgress(prog)
	if !ok {
		return false
	}
	k := statusSlotKey{scope: norm.Scope, key: norm.Key}

	st.mu.Lock()
	slot := st.entries[k]
	if isClear {
		if slot == nil || !slot.hasProgress {
			st.mu.Unlock()
			return false
		}
		slot.hasProgress = false
		slot.progress = StatusProgress{}
		if !slot.hasPill {
			delete(st.entries, k)
		}
		st.mu.Unlock()
		st.bump()
		return true
	}
	if slot != nil && slot.hasProgress && slot.progress == norm {
		st.mu.Unlock()
		return false
	}
	if slot == nil {
		st.evictIfFullLocked()
		slot = &statusSlot{}
		st.entries[k] = slot
	}
	st.nextSeq++
	slot.hasProgress = true
	slot.progress = norm
	slot.seq = st.nextSeq
	st.mu.Unlock()

	st.bump()
	return true
}

func (st *StatusPillStore) evictIfFullLocked() {
	if len(st.entries) < st.maxKeys {
		return
	}
	var victimKey statusSlotKey
	var victimSlot *statusSlot
	for k, slot := range st.entries {
		if victimSlot == nil || slot.evictBefore(victimSlot) {
			victimKey = k
			victimSlot = slot
		}
	}
	if victimSlot != nil {
		delete(st.entries, victimKey)
	}
}

func (a *statusSlot) evictBefore(b *statusSlot) bool {
	ap, bp := 0, 0
	if a.hasPill {
		ap = a.pill.Priority
	}
	if b.hasPill {
		bp = b.pill.Priority
	}
	if ap != bp {
		return ap < bp
	}
	return a.seq < b.seq
}

// Clear removes all tracked status pills and progress entries.
func (st *StatusPillStore) Clear() {
	if st == nil {
		return
	}
	st.mu.Lock()
	had := len(st.entries) > 0
	clear(st.entries)
	st.mu.Unlock()
	if had {
		st.bump()
	}
}

// Len returns the number of active (scope, key) slots (bounded by maxKeys).
func (st *StatusPillStore) Len() int {
	if st == nil {
		return 0
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	return len(st.entries)
}

// Empty reports whether zero pills and zero progress bars are active.
func (st *StatusPillStore) Empty() bool {
	return st.Len() == 0
}

// Rev returns the reactive revision signal bumped only on actual state changes.
func (st *StatusPillStore) Rev() *ui.Signal[uint64] {
	if st == nil {
		return nil
	}
	return st.rev
}

// Pills returns all active status pills sorted by descending Priority then Scope/Key.
// When scope != "", only pills matching scope are returned.
func (st *StatusPillStore) Pills(scope string) []StatusPill {
	if st == nil {
		return nil
	}
	filter := strings.TrimSpace(scope)
	st.mu.RLock()
	var out []StatusPill
	for _, slot := range st.entries {
		if !slot.hasPill {
			continue
		}
		if filter != "" && slot.pill.Scope != filter {
			continue
		}
		out = append(out, slot.pill)
	}
	st.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// ProgressItems returns active progress bars sorted by Scope/Key.
// When scope != "", only progress bars matching scope are returned.
func (st *StatusPillStore) ProgressItems(scope string) []StatusProgress {
	if st == nil {
		return nil
	}
	filter := strings.TrimSpace(scope)
	st.mu.RLock()
	var out []StatusProgress
	for _, slot := range st.entries {
		if !slot.hasProgress {
			continue
		}
		if filter != "" && slot.progress.Scope != filter {
			continue
		}
		out = append(out, slot.progress)
	}
	st.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func (st *StatusPillStore) bump() {
	if st.rev != nil {
		st.rev.Set(st.rev.Peek() + 1)
	}
}

// StatusPillStripProps configures compact rendering of active status pills and progress bars.
type StatusPillStripProps struct {
	Tokens     Tokens
	Store      *StatusPillStore
	Scope      string
	Compact    bool
	Borderless bool
	Label      string
}

// StatusPillStrip renders a compact, non-focusing strip of active status pills
// and progress bars. Renders zero elements (zero height/jitter) when empty.
func StatusPillStrip(props StatusPillStripProps) ui.Element {
	if props.Store == nil {
		return ui.Box()
	}
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	label := props.Label
	if label == "" {
		label = t.T(i18n.KeyShellStatusPillTitle)
	}
	return ui.Box().Style(s.Width(s.Fill), s.NoShrink(true)).Children(func() {
		ui.Dynamic(func() {
			_ = props.Store.rev.Get()
			pills := props.Store.Pills(props.Scope)
			progs := props.Store.ProgressItems(props.Scope)
			ui.Untrack(func() struct{} {
				if len(pills) == 0 && len(progs) == 0 {
					return struct{}{}
				}
				padV, padH := float32(6), float32(10)
				if props.Compact {
					padV, padH = 4, 8
				}
				borderTop := sep
				if props.Borderless {
					borderTop = 0
				}
				ui.Column().Role(ui.RoleStatus).Label(label).Style(
					s.Width(s.Fill),
					s.Gap(5),
					s.Padding(padV, padH),
					s.Background(Color(p.Surface1)),
					s.BorderWidth(borderTop, 0, 0, 0),
					s.BorderColor(Color(p.Outline)),
					s.NoShrink(true),
				).Children(func() {
					if len(pills) > 0 {
						ui.Row().Style(
							s.Width(s.Fill),
							s.Wrap(true),
							s.Align(s.Center),
							s.Gap(4),
						).Children(func() {
							for _, pill := range pills {
								renderStatusPill(t, pill)
							}
						})
					}
					for _, prog := range progs {
						renderStatusProgress(t, prog)
					}
				})
				return struct{}{}
			})
		})
	})
}

func statusPillBadgeTone(pill StatusPill) BadgeTone {
	raw := pill.Tone
	if raw == "" {
		raw = pill.Color
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "success", "green", "ok":
		return BadgeSuccess
	case "warning", "warn", "yellow", "amber":
		return BadgeWarning
	case "error", "danger", "red":
		return BadgeError
	case "info", "accent", "blue", "cyan":
		return BadgeAccent
	case "muted", "neutral":
		return BadgeMuted
	default:
		return BadgeNeutral
	}
}

func renderStatusPill(t Tokens, pill StatusPill) {
	text := pill.Label
	if text == "" {
		text = t.T(i18n.KeyKitStatusActive)
	}
	var iconFn func()
	if pill.Icon != "" {
		iconName := pill.Icon
		iconFn = func() {
			icons.Render(iconName, IconSizeMicro)
		}
	}
	Badge(BadgeProps{
		Tokens:     t,
		Text:       text,
		Tone:       statusPillBadgeTone(pill),
		RenderIcon: iconFn,
		Label:      pill.Key + ": " + text,
	})
}

func renderStatusProgress(t Tokens, prog StatusProgress) {
	p := t.Palette
	pct := int(math.Round(prog.Value * 100))
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	caption := t.Tf(i18n.KeyKitStatusPillProgress, pct)
	if prog.Label != "" {
		caption = t.Tf(i18n.KeyKitStatusProgressLabel, prog.Label, pct)
	}
	ui.Column().Style(
		s.Width(s.Fill),
		s.Gap(3),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
		).Children(func() {
			TabularText(
				caption,
				MonoMicroAttrs(t, caption),
				s.TextColor(Color(p.TextSub)),
				s.SingleLine(true),
			)
		})
		ui.Box().Style(
			s.Width(s.Fill),
			s.Height(3),
			s.Radius(RadiusXS),
			s.Background(Color(p.Surface3)),
		).Children(func() {
			if pct > 0 {
				ui.Box().Style(
					s.Width(s.Percent(float32(pct))),
					s.Height(s.Fill),
					s.Radius(RadiusXS),
					s.Background(AccentFill(p)),
				)
			}
		})
	})
}
