package triggers

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
)

const (
	// MaxScheduleSpread is the maximum deterministic stagger added to cadences >= MinSpreadGap.
	MaxScheduleSpread = 3 * time.Minute
	// MinSpreadGap is the minimum interval between occurrences that receives stagger spread.
	MinSpreadGap = 15 * time.Minute
	// ScheduledStartWindow is the grace window in which a due run is considered starting now.
	ScheduledStartWindow = MaxScheduleSpread + time.Minute

	// MinBotRoutineCadence is the minimum permitted interval for recurring bot routines.
	MinBotRoutineCadence = 15 * time.Minute
	// MaxEnabledBotRoutinesPerUser caps enabled recurring bot routines per user.
	MaxEnabledBotRoutinesPerUser = 20
	// MaxConsecutiveRoutineFailures is the failure streak threshold that auto-pauses a routine.
	MaxConsecutiveRoutineFailures = 10

	// DefaultOnceExpiry is the default 7-day expiry for --once triggers without an explicit deadline.
	DefaultOnceExpiry = 7 * 24 * time.Hour
	// MaxOnceDeadline is the maximum horizon allowed for an explicit --once deadline.
	MaxOnceDeadline = 360 * 24 * time.Hour
)

// Bot routine safety and one-shot trigger sentinel errors.
var (
	ErrRoutineCadenceTooShort = errors.New("triggers: bot routine cadence below 15m minimum")
	ErrRoutineLimitExceeded   = errors.New("triggers: enabled bot routine limit exceeded")
	ErrInvalidOnceSpec        = errors.New("triggers: invalid one-shot trigger specification")
)

type cronSpec struct {
	minutes uint64
	hours   uint64
	dom     uint64
	months  uint64
	dow     uint64
	domWild bool
	dowWild bool
}

// Schedule represents a parsed fixed-interval or 5-field cron schedule.
type Schedule struct {
	raw      string
	interval time.Duration
	cron     *cronSpec
}

// ParseSchedule parses a full 5-field cron expression (minute, hour, day-of-month,
// month, day-of-week with ranges, lists, and steps), @hourly, @daily, @every <d>,
// or a positive Go duration string.
func ParseSchedule(expr string) (Schedule, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return Schedule{}, fmt.Errorf("%w: empty schedule expression", integrationsv1.ErrInvalidTriggerSpec)
	}
	switch s {
	case "@hourly":
		return parseCronSchedule(s, "0 * * * *")
	case "@daily":
		return parseCronSchedule(s, "0 0 * * *")
	}
	if strings.HasPrefix(s, "@every ") {
		raw := strings.TrimSpace(strings.TrimPrefix(s, "@every "))
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return Schedule{}, fmt.Errorf("%w: invalid @every schedule %q", integrationsv1.ErrInvalidTriggerSpec, expr)
		}
		return Schedule{raw: s, interval: d}, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return Schedule{raw: s, interval: d}, nil
	}
	return parseCronSchedule(s, s)
}

func parseCronSchedule(raw, expr string) (Schedule, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return Schedule{}, fmt.Errorf("%w: unsupported schedule %q", integrationsv1.ErrInvalidTriggerSpec, raw)
	}
	mins, _, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: invalid minute field in %q: %v", integrationsv1.ErrInvalidTriggerSpec, raw, err)
	}
	hours, _, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: invalid hour field in %q: %v", integrationsv1.ErrInvalidTriggerSpec, raw, err)
	}
	dom, domWild, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: invalid day-of-month field in %q: %v", integrationsv1.ErrInvalidTriggerSpec, raw, err)
	}
	months, _, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: invalid month field in %q: %v", integrationsv1.ErrInvalidTriggerSpec, raw, err)
	}
	dow, dowWild, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: invalid day-of-week field in %q: %v", integrationsv1.ErrInvalidTriggerSpec, raw, err)
	}
	sched := Schedule{
		raw: raw,
		cron: &cronSpec{
			minutes: mins,
			hours:   hours,
			dom:     dom,
			months:  months,
			dow:     dow,
			domWild: domWild,
			dowWild: dowWild,
		},
	}
	if _, ok := sched.Next(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)); !ok {
		return Schedule{}, fmt.Errorf("%w: schedule %q never matches a calendar date", integrationsv1.ErrInvalidTriggerSpec, raw)
	}
	return sched, nil
}

func parseCronField(field string, minVal, maxVal int, allowSevenAsZero bool) (uint64, bool, error) {
	if field == "" {
		return 0, false, errors.New("empty field")
	}
	isWild := field == "*"
	var mask uint64
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return 0, false, errors.New("empty list item")
		}
		rangeExpr := part
		step := 1
		slashIdx := strings.IndexByte(part, '/')
		if slashIdx >= 0 {
			if strings.ContainsRune(part[slashIdx+1:], '/') {
				return 0, false, errors.New("multiple step separators")
			}
			var err error
			step, err = strconv.Atoi(part[slashIdx+1:])
			if err != nil || step <= 0 {
				return 0, false, errors.New("invalid step")
			}
			rangeExpr = part[:slashIdx]
		}
		lo, hi, err := parseCronRange(rangeExpr, minVal, maxVal, allowSevenAsZero, slashIdx >= 0)
		if err != nil {
			return 0, false, err
		}
		for v := lo; v <= hi; v += step {
			bit := v
			if allowSevenAsZero && bit == 7 {
				bit = 0
			}
			mask |= uint64(1) << uint(bit)
		}
	}
	if mask == 0 {
		return 0, false, errors.New("empty bitmask")
	}
	return mask, isWild, nil
}

func parseCronRange(expr string, minVal, maxVal int, allowSevenAsZero, hasStep bool) (int, int, error) {
	upperBound := maxVal
	if allowSevenAsZero {
		upperBound = 7
	}
	if expr == "*" {
		return minVal, maxVal, nil
	}
	if dashIdx := strings.IndexByte(expr, '-'); dashIdx >= 0 {
		if strings.ContainsRune(expr[dashIdx+1:], '-') {
			return 0, 0, errors.New("multiple range separators")
		}
		lo, err := strconv.Atoi(expr[:dashIdx])
		if err != nil {
			return 0, 0, errors.New("invalid range start")
		}
		hi, err := strconv.Atoi(expr[dashIdx+1:])
		if err != nil {
			return 0, 0, errors.New("invalid range end")
		}
		if lo < minVal || hi > upperBound || lo > hi {
			return 0, 0, errors.New("range out of bounds")
		}
		return lo, hi, nil
	}
	v, err := strconv.Atoi(expr)
	if err != nil || v < minVal || v > upperBound {
		return 0, 0, errors.New("value out of bounds")
	}
	if hasStep {
		if allowSevenAsZero && v == 7 {
			v = 0
		}
		return v, maxVal, nil
	}
	return v, v, nil
}

// Next returns the next occurrence strictly after after.
func (s Schedule) Next(after time.Time) (time.Time, bool) {
	if s.interval > 0 {
		return after.Add(s.interval), true
	}
	if s.cron == nil {
		return time.Time{}, false
	}
	loc := after.Location()
	t := time.Date(after.Year(), after.Month(), after.Day(), after.Hour(), after.Minute(), 0, 0, loc).Add(time.Minute)
	limitYear := t.Year() + 8
	for t.Year() <= limitYear {
		if s.cron.months&(uint64(1)<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.cron.matchesDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if s.cron.hours&(uint64(1)<<uint(t.Hour())) == 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if s.cron.minutes&(uint64(1)<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}

func (c *cronSpec) matchesDay(t time.Time) bool {
	domMatch := c.dom&(uint64(1)<<uint(t.Day())) != 0
	dowMatch := c.dow&(uint64(1)<<uint(t.Weekday())) != 0
	if !c.domWild && !c.dowWild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// MinInterval returns the minimum gap between consecutive occurrences sampled
// from ref (or a fixed UTC reference when ref is zero).
func (s Schedule) MinInterval(ref time.Time) (time.Duration, bool) {
	if s.interval > 0 {
		return s.interval, true
	}
	if s.cron == nil {
		return 0, false
	}
	if ref.IsZero() {
		ref = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	first, ok := s.Next(ref)
	if !ok {
		return 0, false
	}
	prev := first
	var minGap time.Duration
	for i := 0; i < 512 && (i < 64 || prev.Sub(first) < 32*24*time.Hour); i++ {
		next, hasNext := s.Next(prev)
		if !hasNext {
			break
		}
		gap := next.Sub(prev)
		if gap > 0 && (minGap == 0 || gap < minGap) {
			minGap = gap
			if minGap == time.Minute {
				break
			}
		}
		prev = next
	}
	return minGap, minGap > 0
}

// NextWithSpread returns the next due time for id with deterministic stagger
// applied whenever the gap to the following occurrence is at least MinSpreadGap.
func (s Schedule) NextWithSpread(id string, after time.Time) (time.Time, time.Duration, bool) {
	occ, ok := s.Next(after)
	if !ok {
		return time.Time{}, 0, false
	}
	var spread time.Duration
	if nextOcc, ok2 := s.Next(occ); ok2 {
		spread = ScheduleSpread(id, nextOcc.Sub(occ))
	}
	return occ.Add(spread), spread, true
}

// ScheduleSpread computes the deterministic FNV-1a + Murmur3 stagger in
// [0, MaxScheduleSpread) for id when interval >= MinSpreadGap, or 0 otherwise.
func ScheduleSpread(id string, interval time.Duration) time.Duration {
	if interval < MinSpreadGap {
		return 0
	}
	h := scheduleSpreadHash(id)
	ms := (uint64(h) * uint64(MaxScheduleSpread/time.Millisecond)) >> 32
	return time.Duration(ms) * time.Millisecond
}

func scheduleSpreadHash(id string) uint32 {
	var h uint32 = 0x811c9dc5
	for _, u := range utf16.Encode([]rune(id)) {
		h ^= uint32(u)
		h *= 0x01000193
	}
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35
	h ^= h >> 16
	return h
}

// ShownNextRunAt clamps a next run time within ScheduledStartWindow of now to
// now so scheduled runs inside their stagger window are not shown as overdue.
func ShownNextRunAt(nextRunAt, now time.Time) time.Time {
	if !nextRunAt.After(now) && now.Sub(nextRunAt) <= ScheduledStartWindow {
		return now
	}
	return nextRunAt
}

// ValidateBotRoutineCadence validates expr as a recurring bot routine schedule
// and enforces the mandatory 15-minute minimum cadence.
func ValidateBotRoutineCadence(expr string, ref time.Time) (Schedule, time.Duration, error) {
	sched, err := ParseSchedule(expr)
	if err != nil {
		return Schedule{}, 0, err
	}
	minGap, ok := sched.MinInterval(ref)
	if !ok {
		return Schedule{}, 0, fmt.Errorf("%w: unable to determine interval for %q", integrationsv1.ErrInvalidTriggerSpec, expr)
	}
	if minGap < MinBotRoutineCadence {
		return Schedule{}, minGap, fmt.Errorf("%w: %s < %s", ErrRoutineCadenceTooShort, minGap, MinBotRoutineCadence)
	}
	return sched, minGap, nil
}

// ValidateEnabledRoutineCount enforces the per-user cap of 20 enabled routines.
func ValidateEnabledRoutineCount(enabledCount int) error {
	if enabledCount < 0 || enabledCount > MaxEnabledBotRoutinesPerUser {
		return fmt.Errorf("%w: %d (max %d)", ErrRoutineLimitExceeded, enabledCount, MaxEnabledBotRoutinesPerUser)
	}
	return nil
}

// RecordRoutineOutcome updates a routine's consecutive failure counter and
// reports whether reaching MaxConsecutiveRoutineFailures should auto-pause it.
func RecordRoutineOutcome(consecutiveFailures int, runErr error) (int, bool) {
	if runErr == nil {
		return 0, false
	}
	if consecutiveFailures < 0 {
		consecutiveFailures = 0
	}
	next := consecutiveFailures + 1
	return next, next >= MaxConsecutiveRoutineFailures
}

// OnceSpec describes a one-shot wait or reminder trigger (--once).
// One-shot triggers are never staggered and default to a 7-day expiry.
type OnceSpec struct {
	CreatedAt time.Time
	Deadline  time.Time
	IsBot     bool
}

// Validate enforces that CreatedAt is present and any explicit Deadline is
// strictly after CreatedAt and within MaxOnceDeadline.
func (o OnceSpec) Validate() error {
	if o.CreatedAt.IsZero() {
		return fmt.Errorf("%w: created_at is required", ErrInvalidOnceSpec)
	}
	if !o.Deadline.IsZero() {
		if !o.Deadline.After(o.CreatedAt) {
			return fmt.Errorf("%w: deadline must be after created_at", ErrInvalidOnceSpec)
		}
		if o.Deadline.Sub(o.CreatedAt) > MaxOnceDeadline {
			return fmt.Errorf("%w: deadline exceeds max horizon (%s)", ErrInvalidOnceSpec, MaxOnceDeadline)
		}
	}
	return nil
}

// DueAt returns the exact due timestamp: Deadline when set, otherwise
// CreatedAt + DefaultOnceExpiry.
func (o OnceSpec) DueAt() time.Time {
	if !o.Deadline.IsZero() {
		return o.Deadline
	}
	return o.CreatedAt.Add(DefaultOnceExpiry)
}

// IsDue reports whether this one-shot wait has reached DueAt at now without stagger.
func (o OnceSpec) IsDue(now time.Time) bool {
	if o.CreatedAt.IsZero() {
		return false
	}
	return !now.Before(o.DueAt())
}

// ShouldRunOnExpiry reports whether the wait should execute when DueAt arrives
// (always true with an explicit deadline or for bot waits; non-bot waits without
// a deadline expire unrun).
func (o OnceSpec) ShouldRunOnExpiry() bool {
	return !o.Deadline.IsZero() || o.IsBot
}

// Spread always returns 0 because one-shot triggers are never staggered.
func (OnceSpec) Spread() time.Duration {
	return 0
}

// ParseScheduleInterval parses a schedule string into a monotonic cadence.
// Supported forms:
//   - "@every <duration>" (e.g. "@every 5m")
//   - "@hourly", "@daily"
//   - full 5-field cron expressions (ranges, lists, steps)
//   - raw Go duration string (e.g. "15m")
func ParseScheduleInterval(expr string) (time.Duration, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return 0, fmt.Errorf("%w: empty schedule expression", integrationsv1.ErrInvalidTriggerSpec)
	}
	fields := strings.Fields(s)
	if len(fields) == 5 {
		if strings.HasPrefix(fields[0], "*/") &&
			fields[1] == "*" && fields[2] == "*" && fields[3] == "*" && fields[4] == "*" {
			mins, err := strconv.Atoi(strings.TrimPrefix(fields[0], "*/"))
			if err == nil && mins > 0 && mins <= 1440 {
				return time.Duration(mins) * time.Minute, nil
			}
		}
		if fields[0] == "0" && strings.HasPrefix(fields[1], "*/") &&
			fields[2] == "*" && fields[3] == "*" && fields[4] == "*" {
			hours, err := strconv.Atoi(strings.TrimPrefix(fields[1], "*/"))
			if err == nil && hours > 0 && hours <= 24 {
				return time.Duration(hours) * time.Hour, nil
			}
		}
	}
	sched, err := ParseSchedule(s)
	if err != nil {
		return 0, err
	}
	interval, ok := sched.MinInterval(time.Time{})
	if !ok {
		return 0, fmt.Errorf("%w: unsupported schedule %q", integrationsv1.ErrInvalidTriggerSpec, expr)
	}
	return interval, nil
}

func effectiveWakeInterval(spec integrationsv1.TriggerSpec) (time.Duration, error) {
	interval := integrationsv1.MinOSWakeFrequency
	if spec.Kind == integrationsv1.TriggerSchedule {
		parsed, err := ParseScheduleInterval(spec.Schedule)
		if err != nil {
			return 0, err
		}
		if parsed > interval {
			interval = parsed
		}
	}
	if spec.WakePolicy.MaxWakeFrequency > interval {
		interval = spec.WakePolicy.MaxWakeFrequency
	}
	return interval, nil
}
