package kit

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	// DefaultToastTTL is used when ToastItem.TTL == 0; negative TTL stays until dismissed.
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

var toastToneAliases = map[string]ToastTone{
	"success": ToastSuccess,
	"warning": ToastWarning, "warn": ToastWarning,
	"error": ToastError, "danger": ToastError,
}

// NormalizeToastTone maps empty or unknown tones to ToastInfo.
func NormalizeToastTone(tone ToastTone) ToastTone {
	if mapped, ok := toastToneAliases[strings.ToLower(strings.TrimSpace(string(tone)))]; ok {
		return mapped
	}
	return ToastInfo
}

// ToastItem describes one non-focusing toast notification.
type ToastItem struct {
	ID, Title, Message, TargetTabID string
	Tone                            ToastTone
	TTL                             time.Duration
	CreatedAt, expiresAt            time.Time
}

// ToastHostConfig configures an optional bounded ToastHost.
type ToastHostConfig struct {
	MaxVisible int
	DefaultTTL time.Duration
	PostUI     func(func()) bool
	Now        func() time.Time
}

// ToastHost maintains a bounded non-focusing toast queue with zero idle timers.
type ToastHost struct {
	mu         sync.Mutex
	maxVisible int
	defaultTTL time.Duration
	nowFn      func() time.Time
	nextSeq    uint64
	items      []ToastItem
	timer      *time.Timer
	closed     bool
	rev        *ui.Signal[uint64]
	revNotify  *revNotifier
}

// NewToastHost creates a zero-idle-overhead ToastHost (zero timers, zero goroutines).
func NewToastHost(cfg ...ToastHostConfig) *ToastHost {
	var c ToastHostConfig
	if len(cfg) > 0 {
		c = cfg[0]
	}
	if c.MaxVisible <= 0 {
		c.MaxVisible = MaxVisibleToasts
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	rev := ui.NewSignal[uint64](0)
	rn := newRevNotifier(rev, c.PostUI)
	return &ToastHost{
		maxVisible: c.MaxVisible, defaultTTL: c.DefaultTTL,
		nowFn: c.Now, rev: rev, revNotify: rn,
	}
}

// SetPostUI configures the optional UI-thread dispatch helper for reactive updates.
func (h *ToastHost) SetPostUI(fn func(func()) bool) {
	if h == nil {
		return
	}
	h.revNotify.setPostUI(fn)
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
	h.pruneExpiredLocked(now)
	if item.ID = strings.TrimSpace(item.ID); item.ID == "" {
		for {
			h.nextSeq++
			cand := fmt.Sprintf("toast-%d", h.nextSeq)
			if !slices.ContainsFunc(h.items, func(it ToastItem) bool { return it.ID == cand }) {
				item.ID = cand
				break
			}
		}
	} else {
		h.nextSeq++
	}
	item.Tone = NormalizeToastTone(item.Tone)
	item.Title, item.Message = strings.TrimSpace(item.Title), strings.TrimSpace(item.Message)
	item.TargetTabID = strings.TrimSpace(item.TargetTabID)
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	ttl := item.TTL
	if ttl == 0 {
		ttl = h.defaultTTL
	}
	item.expiresAt = time.Time{}
	if ttl > 0 {
		item.expiresAt = now.Add(ttl)
	}
	if idx := slices.IndexFunc(h.items, func(it ToastItem) bool { return it.ID == item.ID }); idx >= 0 {
		h.items[idx] = item
	} else {
		h.items = append(h.items, item)
		if len(h.items) > h.maxVisible {
			h.items = slices.Clone(h.items[len(h.items)-h.maxVisible:])
		}
	}
	h.rearmTimerLocked(now)
	h.mu.Unlock()
	h.revNotify.notify()
	return item.ID
}

// Dismiss removes the toast matching id. Returns true when a toast was removed.
func (h *ToastHost) Dismiss(id string) bool {
	if h == nil || strings.TrimSpace(id) == "" {
		return false
	}
	h.mu.Lock()
	idx := slices.IndexFunc(h.items, func(it ToastItem) bool { return it.ID == id })
	if idx < 0 {
		h.mu.Unlock()
		return false
	}
	h.items = append(h.items[:idx], h.items[idx+1:]...)
	h.rearmTimerLocked(h.nowFn())
	h.mu.Unlock()
	h.revNotify.notify()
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
		h.revNotify.notify()
	}
}

// Close stops any active expiry timer and prevents future timer scheduling.
func (h *ToastHost) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.closed, h.items = true, nil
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
	return slices.Clone(h.items)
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
		if !it.expiresAt.IsZero() && (earliest.IsZero() || it.expiresAt.Before(earliest)) {
			earliest = it.expiresAt
		}
	}
	if !earliest.IsZero() {
		h.timer = time.AfterFunc(max(earliest.Sub(now), time.Millisecond), h.sweepExpired)
	}
}

func (h *ToastHost) pruneExpiredLocked(now time.Time) bool {
	before := len(h.items)
	h.items = slices.DeleteFunc(h.items, func(it ToastItem) bool {
		return !it.expiresAt.IsZero() && !it.expiresAt.After(now)
	})
	if len(h.items) == 0 {
		h.items = nil
	}
	return len(h.items) != before
}

func (h *ToastHost) sweepExpired() {
	h.mu.Lock()
	if h.closed {
		h.stopTimerLocked()
		h.mu.Unlock()
		return
	}
	now := h.nowFn()
	removed := h.pruneExpiredLocked(now)
	h.rearmTimerLocked(now)
	h.mu.Unlock()
	if removed {
		h.revNotify.notify()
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
// Renders nothing (zero height, zero hit targets) when the queue is empty.
func ToastHostView(props ToastHostProps) ui.Element {
	if props.Host == nil {
		return ui.Box()
	}
	ui.OnCleanup(props.Host.revNotify.bind(ui.Current()))
	t := ResolveTokens(props.Tokens)
	label := props.Label
	if label == "" {
		label = t.T(i18n.KeyShellToastNotifications)
	}
	return ui.Box().Style(s.Position(s.Absolute), s.Right(12), s.Bottom(12), s.ZIndex(45), s.NoShrink(true)).Children(func() {
		ui.Dynamic(func() {
			_ = props.Host.rev.Get()
			items := props.Host.Visible()
			ui.Untrack(func() struct{} {
				if len(items) == 0 {
					return struct{}{}
				}
				ui.Column().Role(ui.RoleStatus).Label(label).Style(s.Gap(6), s.Width(320), s.MaxWidth(360)).Children(func() {
					for _, it := range items {
						renderToastCard(t, props.Host, it, props.OnJumpTab)
					}
				})
				return struct{}{}
			})
		})
	})
}

func renderToastCard(t Tokens, host *ToastHost, item ToastItem, onJump func(string)) {
	p := t.Palette
	accent, iconName, toneKey := p.UIAccentFill(), icons.Info, i18n.KeyKitToastInfo
	switch NormalizeToastTone(item.Tone) {
	case ToastSuccess:
		accent, iconName, toneKey = p.StatusGreen, icons.CheckCircle, i18n.KeyKitToastSuccess
	case ToastWarning:
		accent, iconName, toneKey = p.StatusWarning, icons.Warning, i18n.KeyKitToastWarning
	case ToastError:
		accent, iconName, toneKey = p.StatusError, icons.Error, i18n.KeyKitToastError
	}
	surface := p.Surface2
	if p.Raw.IsLight {
		surface = p.UIElevatedSurface()
	}
	iconFg := theme.ForegroundColorWithMinimumContrast(accent, surface, theme.MinContrastText)
	title := item.Title
	if title == "" {
		title = t.T(toneKey)
	}
	role := ui.RoleStatus
	if item.Tone == ToastError {
		role = ui.RoleAlert
	}
	textFont := s.Of(ApplyUIFont(t.UIFont), s.FontSize(CompactFontSize(t.UIFont)))
	id, targetTab := item.ID, item.TargetTabID

	ui.Row().Role(role).Label(title).Style(
		s.Width(s.Fill), s.Align(s.Start), s.Gap(8), s.Padding(8, 10), s.Radius(RadiusMD),
		s.Background(Color(surface)), s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
		s.BorderColor(PopoverBorder(p)), PopoverShadow(p),
	).Children(func() {
		ui.Box().Style(s.Padding(2, 0, 0, 0), s.TextColor(Color(iconFg)), s.NoShrink(true)).Children(func() {
			icons.Render(iconName, IconSizeControl)
		})
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
			ui.Text(title).Style(textFont, s.FontWeight(s.Medium), s.TextColor(Color(p.TextMain)), s.SingleLine(true))
			if item.Message != "" {
				ui.Text(item.Message).Style(textFont, s.TextColor(Color(p.TextSub)))
			}
			if targetTab != "" && onJump != nil {
				jumpLabel := t.T(i18n.KeyKitToastJumpToTab)
				ui.Box().Style(s.Padding(3, 0, 0, 0)).Children(func() {
					Button(ButtonProps{
						Tokens: t, Text: jumpLabel, Label: jumpLabel,
						Variant: ButtonSecondary, Compact: true, KeepFocus: true,
						OnClick: func() { onJump(targetTab) },
					})
				})
			}
		})
		dismissTip := t.T(i18n.KeyKitToastDismiss)
		IconButton(IconButtonProps{
			Tokens: t, Label: dismissTip, Tooltip: dismissTip, Size: minIconButtonSize,
			Icon: icons.Close, IconSize: IconSizeMicro, KeepFocus: true,
			OnClick: func() { host.Dismiss(id) },
		})
	})
}

// StatusPill describes one sidebar/workspace status capsule.
type StatusPill struct {
	Scope, Key, Label, Tone, Color, Icon string
	Priority                             int
}

// StatusProgress describes one bounded [0..1] progress indicator.
type StatusProgress struct {
	Scope, Key, Label string
	Value             float64
}

type statusSlotKey struct{ scope, key string }

type statusSlot struct {
	pill     *StatusPill
	progress *StatusProgress
	seq      uint64
}

func (sl *statusSlot) priority() int {
	if sl.pill != nil {
		return sl.pill.Priority
	}
	return 0
}

// StatusPillStore maintains a bounded deduped map (max 512 (scope, key) keys)
// of status pills and progress indicators with zero redraws on identical updates.
type StatusPillStore struct {
	mu        sync.RWMutex
	maxKeys   int
	nextSeq   uint64
	entries   map[statusSlotKey]*statusSlot
	rev       *ui.Signal[uint64]
	revNotify *revNotifier
}

// NewStatusPillStore creates a bounded StatusPillStore (default max 512 keys).
func NewStatusPillStore(maxKeys ...int) *StatusPillStore {
	limit := MaxStatusPillEntries
	if len(maxKeys) > 0 && maxKeys[0] > 0 {
		limit = maxKeys[0]
	}
	rev := ui.NewSignal[uint64](0)
	return &StatusPillStore{
		maxKeys:   limit,
		entries:   make(map[statusSlotKey]*statusSlot),
		rev:       rev,
		revNotify: newRevNotifier(rev, nil),
	}
}

// SetPostUI configures the optional UI-thread dispatch helper for reactive updates.
func (st *StatusPillStore) SetPostUI(fn func(func()) bool) {
	if st == nil {
		return
	}
	st.revNotify.setPostUI(fn)
}

func normalizeStatusKey(scope, key string) (statusSlotKey, bool) {
	k := strings.TrimSpace(key)
	if k == "" {
		return statusSlotKey{}, false
	}
	if scope = strings.TrimSpace(scope); scope == "" {
		scope = "global"
	}
	return statusSlotKey{scope: scope, key: k}, true
}

func normalizePill(p StatusPill) (*StatusPill, statusSlotKey, bool) {
	k, ok := normalizeStatusKey(p.Scope, p.Key)
	if !ok {
		return nil, statusSlotKey{}, false
	}
	p.Scope, p.Key, p.Label = k.scope, k.key, strings.TrimSpace(p.Label)
	if p.Label == "" {
		return nil, k, true
	}
	p.Tone, p.Color = strings.ToLower(strings.TrimSpace(p.Tone)), strings.ToLower(strings.TrimSpace(p.Color))
	p.Icon = strings.TrimSpace(p.Icon)
	return &p, k, true
}

func normalizeProgress(p StatusProgress) (*StatusProgress, statusSlotKey, bool) {
	k, ok := normalizeStatusKey(p.Scope, p.Key)
	if !ok {
		return nil, statusSlotKey{}, false
	}
	p.Scope, p.Key, p.Label = k.scope, k.key, strings.TrimSpace(p.Label)
	if math.IsNaN(p.Value) || math.IsInf(p.Value, 0) || p.Value < 0 {
		return nil, k, true
	}
	p.Value = min(p.Value, 1)
	return &p, k, true
}

func pillSlotPtr(sl *statusSlot) **StatusPill         { return &sl.pill }
func progressSlotPtr(sl *statusSlot) **StatusProgress { return &sl.progress }

func matchesSlotField[T comparable](st *StatusPillStore, k statusSlotKey, val *T, ptr func(*statusSlot) **T) bool {
	st.mu.RLock()
	defer st.mu.RUnlock()
	slot := st.entries[k]
	if slot == nil || *ptr(slot) == nil {
		return val == nil
	}
	return val != nil && **ptr(slot) == *val
}

func setSlotField[T comparable](st *StatusPillStore, k statusSlotKey, val *T, ptr func(*statusSlot) **T) bool {
	st.mu.Lock()
	slot, changed := st.entries[k], false
	if val == nil {
		if slot != nil && *ptr(slot) != nil {
			*ptr(slot) = nil
			if slot.pill == nil && slot.progress == nil {
				delete(st.entries, k)
			}
			changed = true
		}
	} else if slot == nil || *ptr(slot) == nil || **ptr(slot) != *val {
		if slot == nil {
			st.evictIfFullLocked()
			slot = &statusSlot{}
			st.entries[k] = slot
		}
		st.nextSeq++
		v := *val
		*ptr(slot), slot.seq, changed = &v, st.nextSeq, true
	}
	st.mu.Unlock()
	if changed {
		st.revNotify.notify()
	}
	return changed
}

// MatchesPill reports whether pill is already identically stored (or absent when Label == "").
func (st *StatusPillStore) MatchesPill(pill StatusPill) bool {
	val, k, ok := normalizePill(pill)
	return st == nil || !ok || matchesSlotField(st, k, val, pillSlotPtr)
}

// SetPill upserts or clears (when Label == "") a status pill; returns true only on change.
func (st *StatusPillStore) SetPill(pill StatusPill) bool {
	val, k, ok := normalizePill(pill)
	return st != nil && ok && setSlotField(st, k, val, pillSlotPtr)
}

// MatchesProgress reports whether prog is already identically stored (or absent when Value < 0).
func (st *StatusPillStore) MatchesProgress(prog StatusProgress) bool {
	val, k, ok := normalizeProgress(prog)
	return st == nil || !ok || matchesSlotField(st, k, val, progressSlotPtr)
}

// SetProgress upserts or clears (when Value < 0) a progress bar; returns true only on change.
func (st *StatusPillStore) SetProgress(prog StatusProgress) bool {
	val, k, ok := normalizeProgress(prog)
	return st != nil && ok && setSlotField(st, k, val, progressSlotPtr)
}

func (st *StatusPillStore) evictIfFullLocked() {
	if len(st.entries) < st.maxKeys {
		return
	}
	var victimKey statusSlotKey
	var victim *statusSlot
	for k, slot := range st.entries {
		if victim == nil || slot.priority() < victim.priority() ||
			(slot.priority() == victim.priority() && slot.seq < victim.seq) {
			victimKey, victim = k, slot
		}
	}
	if victim != nil {
		delete(st.entries, victimKey)
	}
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
		st.revNotify.notify()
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
func (st *StatusPillStore) Empty() bool { return st.Len() == 0 }

// Rev returns the reactive revision signal bumped only on actual state changes.
func (st *StatusPillStore) Rev() *ui.Signal[uint64] {
	if st == nil {
		return nil
	}
	return st.rev
}

func collectSlots[T any](st *StatusPillStore, scope string, get func(*statusSlot) *T, cmpFn func(a, b T) int) []T {
	if st == nil {
		return nil
	}
	filter := strings.TrimSpace(scope)
	st.mu.RLock()
	var out []T
	for k, slot := range st.entries {
		if v := get(slot); v != nil && (filter == "" || k.scope == filter) {
			out = append(out, *v)
		}
	}
	st.mu.RUnlock()
	slices.SortFunc(out, cmpFn)
	return out
}

// Pills returns active status pills sorted by descending Priority then Scope/Key.
func (st *StatusPillStore) Pills(scope string) []StatusPill {
	return collectSlots(st, scope, func(sl *statusSlot) *StatusPill { return sl.pill }, func(a, b StatusPill) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Key, b.Key))
	})
}

// ProgressItems returns active progress bars sorted by Scope/Key.
func (st *StatusPillStore) ProgressItems(scope string) []StatusProgress {
	return collectSlots(st, scope, func(sl *statusSlot) *StatusProgress { return sl.progress }, func(a, b StatusProgress) int {
		return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Key, b.Key))
	})
}

// StatusPillStripProps configures compact rendering of active status pills and progress bars.
type StatusPillStripProps struct {
	Tokens              Tokens
	Store               *StatusPillStore
	Scope, Label        string
	Compact, Borderless bool
}

// StatusPillStrip renders a compact, non-focusing strip of active status pills
// and progress bars. Renders zero elements (zero height/jitter) when empty.
func StatusPillStrip(props StatusPillStripProps) ui.Element {
	if props.Store == nil {
		return ui.Box()
	}
	ui.OnCleanup(props.Store.revNotify.bind(ui.Current()))
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	label := props.Label
	if label == "" {
		label = t.T(i18n.KeyShellStatusPillTitle)
	}
	padV, padH := float32(6), float32(10)
	if props.Compact {
		padV, padH = 4, 8
	}
	borderTop := float32(t.Ruler.PanelSeparatorWidth)
	if props.Borderless {
		borderTop = 0
	}
	return ui.Box().Style(s.Width(s.Fill), s.NoShrink(true)).Children(func() {
		ui.Dynamic(func() {
			_ = props.Store.rev.Get()
			pills, progs := props.Store.Pills(props.Scope), props.Store.ProgressItems(props.Scope)
			ui.Untrack(func() struct{} {
				if len(pills) == 0 && len(progs) == 0 {
					return struct{}{}
				}
				ui.Column().Role(ui.RoleStatus).Label(label).Style(
					s.Width(s.Fill), s.Gap(5), s.Padding(padV, padH), s.Background(Color(p.Surface1)),
					s.BorderWidth(borderTop, 0, 0, 0), s.BorderColor(Color(p.Outline)), s.NoShrink(true),
				).Children(func() {
					if len(pills) > 0 {
						ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(4)).Children(func() {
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

var statusBadgeTones = map[string]BadgeTone{
	"success": BadgeSuccess, "green": BadgeSuccess, "ok": BadgeSuccess,
	"warning": BadgeWarning, "warn": BadgeWarning, "yellow": BadgeWarning, "amber": BadgeWarning,
	"error": BadgeError, "danger": BadgeError, "red": BadgeError,
	"info": BadgeAccent, "accent": BadgeAccent, "blue": BadgeAccent, "cyan": BadgeAccent,
	"muted": BadgeMuted, "neutral": BadgeMuted,
}

func renderStatusPill(t Tokens, pill StatusPill) {
	text := pill.Label
	if text == "" {
		text = t.T(i18n.KeyKitStatusActive)
	}
	rawTone := pill.Tone
	if rawTone == "" {
		rawTone = pill.Color
	}
	tone, ok := statusBadgeTones[strings.ToLower(strings.TrimSpace(rawTone))]
	if !ok {
		tone = BadgeNeutral
	}
	var iconFn func()
	if iconName := pill.Icon; iconName != "" {
		iconFn = func() { icons.Render(iconName, IconSizeMicro) }
	}
	Badge(BadgeProps{Tokens: t, Text: text, Tone: tone, RenderIcon: iconFn, Label: pill.Key + ": " + text})
}

func renderStatusProgress(t Tokens, prog StatusProgress) {
	p := t.Palette
	pct := min(max(int(math.Round(prog.Value*100)), 0), 100)
	caption := t.Tf(i18n.KeyKitStatusPillProgress, pct)
	if prog.Label != "" {
		caption = t.Tf(i18n.KeyKitStatusProgressLabel, prog.Label, pct)
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(3)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			TabularText(caption, MonoMicroAttrs(t, caption), s.TextColor(Color(p.TextSub)), s.SingleLine(true))
		})
		ui.Box().Style(s.Width(s.Fill), s.Height(3), s.Radius(RadiusXS), s.Background(Color(p.Surface3))).Children(func() {
			if pct > 0 {
				ui.Box().Style(s.Width(s.Percent(float32(pct))), s.Height(s.Fill), s.Radius(RadiusXS), s.Background(AccentFill(p)))
			}
		})
	})
}

type revNotifier struct {
	sig     *ui.Signal[uint64]
	uiCtx   MultiContextBinder
	mu      sync.Mutex
	postUI  func(func()) bool
	pending atomic.Bool
}

func newRevNotifier(sig *ui.Signal[uint64], postUI func(func()) bool) *revNotifier {
	return &revNotifier{sig: sig, postUI: postUI}
}

func (n *revNotifier) setPostUI(fn func(func()) bool) {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.postUI = fn
	n.mu.Unlock()
}

func (n *revNotifier) bind(c *ui.Context) func() {
	if n == nil {
		return func() {}
	}
	n.mu.Lock()
	unbind := n.uiCtx.Bind(c)
	n.mu.Unlock()
	return unbind
}

func (n *revNotifier) notify() {
	if n == nil || n.sig == nil {
		return
	}
	n.mu.Lock()
	post := n.postUI
	n.mu.Unlock()
	if post != nil {
		if n.pending.CompareAndSwap(false, true) {
			if !post(func() {
				n.pending.Store(false)
				bumpSignal(n.sig)
			}) {
				n.pending.Store(false)
			}
		}
		return
	}
	if n.uiCtx.Mounted() {
		if n.pending.CompareAndSwap(false, true) {
			if !n.uiCtx.Post(func() {
				n.pending.Store(false)
				bumpSignal(n.sig)
			}) {
				n.pending.Store(false)
			}
		}
		return
	}
	n.mu.Lock()
	if n.postUI == nil && !n.uiCtx.Mounted() {
		bumpSignal(n.sig)
	}
	n.mu.Unlock()
}

func bumpSignal(sig *ui.Signal[uint64]) {
	if sig != nil {
		sig.Set(sig.Peek() + 1)
	}
}
