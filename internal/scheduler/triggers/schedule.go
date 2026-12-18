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

type rruleFreq uint8

const (
	rruleMinutely rruleFreq = iota + 1
	rruleHourly
	rruleDaily
	rruleWeekly
)

type rruleSpec struct {
	freq          rruleFreq
	interval      int
	wkst          time.Weekday
	byDay         uint8
	hasByDay      bool
	byHour        uint32
	hasByHour     bool
	byMinute      uint64
	hasByMinute   bool
	count         int
	hasUntil      bool
	until         time.Time
	untilDateOnly bool
	untilFloating bool
}

// Schedule represents a parsed fixed-interval, 5-field cron, or iCalendar RRULE schedule.
type Schedule struct {
	raw      string
	interval time.Duration
	cron     *cronSpec
	rrule    *rruleSpec
}

// ParseSchedule parses a full 5-field cron expression (minute, hour, day-of-month,
// month, day-of-week with ranges, lists, and steps), an iCalendar RRULE
// (RRULE:... or FREQ=...), @hourly, @daily, @every <d>, or a positive Go duration string.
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
	upper := strings.ToUpper(s)
	if strings.HasPrefix(upper, "RRULE:") {
		return parseRRuleSchedule(s, strings.TrimSpace(s[6:]))
	}
	if strings.Contains(upper, "FREQ=") {
		return parseRRuleSchedule(s, s)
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
	return s.nextOccurrence(after, false)
}

func (s Schedule) nextOccurrence(after time.Time, ignoreUntil bool) (time.Time, bool) {
	if s.interval > 0 {
		return after.Add(s.interval), true
	}
	if s.rrule != nil {
		return s.rrule.next(after, ignoreUntil)
	}
	if s.cron == nil {
		return time.Time{}, false
	}
	loc := after.Location()
	t := nextMinuteStart(after)
	limitYear := t.Year() + 8
	for iter := 0; t.Year() <= limitYear && iter < maxScheduleIterations; iter++ {
		if s.cron.months&(uint64(1)<<uint(t.Month())) == 0 {
			t = advanceNextMonth(t, loc)
			continue
		}
		if !s.cron.matchesDay(t) {
			t = advanceNextDay(t, loc)
			continue
		}
		if s.cron.hours&(uint64(1)<<uint(t.Hour())) == 0 {
			t = advanceNextHour(t, loc)
			continue
		}
		if s.cron.minutes&(uint64(1)<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		if !t.After(after) {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}

const maxScheduleIterations = 5000000

func nextMinuteStart(after time.Time) time.Time {
	loc := after.Location()
	t := after.Truncate(time.Minute).Add(time.Minute).In(loc)
	if !t.After(after) {
		t = after.Add(time.Minute).Truncate(time.Minute).In(loc)
	}
	return t
}

func sameCalendarDate(t time.Time, y int, m time.Month, d int) bool {
	ty, tm, td := t.Date()
	return ty == y && tm == m && td == d
}

func advanceNextHour(t time.Time, loc *time.Location) time.Time {
	next := time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
	if next.After(t) {
		return next
	}
	step := time.Duration(60-t.Minute()) * time.Minute
	if step <= 0 {
		step = time.Hour
	}
	return t.Add(step).In(loc)
}

func advanceNextDay(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.Date()
	next := time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	if next.After(t) && !sameCalendarDate(next, y, m, d) {
		return next
	}
	cur := next
	if !cur.After(t) {
		cur = t
	}
	for i := 0; i < 48 && sameCalendarDate(cur, y, m, d); i++ {
		cur = advanceNextHour(cur, loc)
	}
	return cur
}

func advanceNextMonth(t time.Time, loc *time.Location) time.Time {
	y, m, _ := t.Date()
	next := time.Date(y, m+1, 1, 0, 0, 0, 0, loc)
	if next.After(t) && (next.Year() != y || next.Month() != m) {
		return next
	}
	cur := next
	if !cur.After(t) {
		cur = t
	}
	for i := 0; i < 48 && cur.Year() == y && cur.Month() == m; i++ {
		cur = advanceNextHour(cur, loc)
	}
	return cur
}

func (c *cronSpec) matchesDay(t time.Time) bool {
	domMatch := c.dom&(uint64(1)<<uint(t.Day())) != 0
	dowMatch := c.dow&(uint64(1)<<uint(t.Weekday())) != 0
	if !c.domWild && !c.dowWild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

func parseRRuleSchedule(raw, body string) (Schedule, error) {
	if body == "" {
		return Schedule{}, fmt.Errorf("%w: empty RRULE expression %q", integrationsv1.ErrInvalidTriggerSpec, raw)
	}
	spec := &rruleSpec{
		interval: 1,
		wkst:     time.Monday,
	}
	seen := make(map[string]struct{})
	for _, part := range strings.Split(body, ";") {
		if part == "" {
			return Schedule{}, fmt.Errorf("%w: empty RRULE parameter in %q", integrationsv1.ErrInvalidTriggerSpec, raw)
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return Schedule{}, fmt.Errorf("%w: invalid RRULE token %q in %q", integrationsv1.ErrInvalidTriggerSpec, part, raw)
		}
		key := strings.ToUpper(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		if key == "" || val == "" {
			return Schedule{}, fmt.Errorf("%w: invalid RRULE key/value in %q", integrationsv1.ErrInvalidTriggerSpec, raw)
		}
		if _, dup := seen[key]; dup {
			return Schedule{}, fmt.Errorf("%w: duplicate RRULE parameter %s in %q", integrationsv1.ErrInvalidTriggerSpec, key, raw)
		}
		seen[key] = struct{}{}

		switch key {
		case "FREQ":
			switch strings.ToUpper(val) {
			case "MINUTELY":
				spec.freq = rruleMinutely
			case "HOURLY":
				spec.freq = rruleHourly
			case "DAILY":
				spec.freq = rruleDaily
			case "WEEKLY":
				spec.freq = rruleWeekly
			default:
				return Schedule{}, fmt.Errorf("%w: unsupported RRULE FREQ %q", integrationsv1.ErrInvalidTriggerSpec, val)
			}
		case "INTERVAL":
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 || n > 100000 {
				return Schedule{}, fmt.Errorf("%w: invalid RRULE INTERVAL %q", integrationsv1.ErrInvalidTriggerSpec, val)
			}
			spec.interval = n
		case "BYDAY":
			mask, err := parseRRuleByDay(val)
			if err != nil {
				return Schedule{}, fmt.Errorf("%w: invalid RRULE BYDAY %q: %v", integrationsv1.ErrInvalidTriggerSpec, val, err)
			}
			spec.byDay = mask
			spec.hasByDay = true
		case "BYHOUR":
			mask, err := parseRRuleIntMask(val, 0, 23)
			if err != nil {
				return Schedule{}, fmt.Errorf("%w: invalid RRULE BYHOUR %q: %v", integrationsv1.ErrInvalidTriggerSpec, val, err)
			}
			spec.byHour = uint32(mask)
			spec.hasByHour = true
		case "BYMINUTE":
			mask, err := parseRRuleIntMask(val, 0, 59)
			if err != nil {
				return Schedule{}, fmt.Errorf("%w: invalid RRULE BYMINUTE %q: %v", integrationsv1.ErrInvalidTriggerSpec, val, err)
			}
			spec.byMinute = mask
			spec.hasByMinute = true
		case "COUNT":
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 {
				return Schedule{}, fmt.Errorf("%w: invalid RRULE COUNT %q", integrationsv1.ErrInvalidTriggerSpec, val)
			}
			spec.count = n
		case "UNTIL":
			until, dateOnly, floating, err := parseRRuleUntil(val)
			if err != nil {
				return Schedule{}, fmt.Errorf("%w: invalid RRULE UNTIL %q: %v", integrationsv1.ErrInvalidTriggerSpec, val, err)
			}
			spec.hasUntil = true
			spec.until = until
			spec.untilDateOnly = dateOnly
			spec.untilFloating = floating
		case "WKST":
			wd, ok := parseRRuleWeekday(val)
			if !ok {
				return Schedule{}, fmt.Errorf("%w: invalid RRULE WKST %q", integrationsv1.ErrInvalidTriggerSpec, val)
			}
			spec.wkst = wd
		default:
			return Schedule{}, fmt.Errorf("%w: unsupported RRULE parameter %s", integrationsv1.ErrInvalidTriggerSpec, key)
		}
	}
	if spec.freq == 0 {
		return Schedule{}, fmt.Errorf("%w: missing RRULE FREQ in %q", integrationsv1.ErrInvalidTriggerSpec, raw)
	}
	if spec.count > 0 && spec.hasUntil {
		return Schedule{}, fmt.Errorf("%w: RRULE cannot specify both COUNT and UNTIL in %q", integrationsv1.ErrInvalidTriggerSpec, raw)
	}
	sched := Schedule{raw: raw, rrule: spec}
	if _, ok := sched.nextOccurrence(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), true); !ok {
		return Schedule{}, fmt.Errorf("%w: schedule %q never matches a calendar date", integrationsv1.ErrInvalidTriggerSpec, raw)
	}
	return sched, nil
}

func parseRRuleWeekday(code string) (time.Weekday, bool) {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "SU":
		return time.Sunday, true
	case "MO":
		return time.Monday, true
	case "TU":
		return time.Tuesday, true
	case "WE":
		return time.Wednesday, true
	case "TH":
		return time.Thursday, true
	case "FR":
		return time.Friday, true
	case "SA":
		return time.Saturday, true
	default:
		return 0, false
	}
}

func parseRRuleByDay(val string) (uint8, error) {
	var mask uint8
	for _, item := range strings.Split(val, ",") {
		wd, ok := parseRRuleWeekday(item)
		if !ok {
			return 0, fmt.Errorf("invalid weekday %q", item)
		}
		mask |= 1 << uint(wd)
	}
	if mask == 0 {
		return 0, errors.New("empty BYDAY")
	}
	return mask, nil
}

func parseRRuleIntMask(val string, minVal, maxVal int) (uint64, error) {
	var mask uint64
	for _, item := range strings.Split(val, ",") {
		s := strings.TrimSpace(item)
		if s == "" {
			return 0, errors.New("empty list item")
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < minVal || n > maxVal {
			return 0, fmt.Errorf("value %q out of range [%d,%d]", item, minVal, maxVal)
		}
		mask |= uint64(1) << uint(n)
	}
	if mask == 0 {
		return 0, errors.New("empty mask")
	}
	return mask, nil
}

func parseRRuleUntil(val string) (time.Time, bool, bool, error) {
	upper := strings.ToUpper(strings.TrimSpace(val))
	if len(upper) == 8 {
		t, err := time.ParseInLocation("20060102", upper, time.UTC)
		if err != nil {
			return time.Time{}, false, false, err
		}
		return t, true, true, nil
	}
	if strings.HasSuffix(upper, "Z") {
		t, err := time.Parse("20060102T150405Z", upper)
		if err != nil {
			return time.Time{}, false, false, err
		}
		return t, false, false, nil
	}
	t, err := time.ParseInLocation("20060102T150405", upper, time.UTC)
	if err != nil {
		return time.Time{}, false, false, err
	}
	return t, false, true, nil
}

func (r *rruleSpec) untilUpperBound(loc *time.Location) time.Time {
	limit := r.until
	if r.untilFloating {
		limit = time.Date(
			r.until.Year(), r.until.Month(), r.until.Day(),
			r.until.Hour(), r.until.Minute(), r.until.Second(), 0, loc,
		)
	}
	if r.untilDateOnly {
		return time.Date(limit.Year(), limit.Month(), limit.Day(), 23, 59, 59, 0, limit.Location())
	}
	return limit
}

func (r *rruleSpec) withinUntil(t time.Time, loc *time.Location, ignoreUntil bool) bool {
	if ignoreUntil || !r.hasUntil {
		return true
	}
	return !t.After(r.untilUpperBound(loc))
}

func (r *rruleSpec) matchesHourAndMinute(hr, mn int) bool {
	if r.hasByHour && r.byHour&(uint32(1)<<uint(hr)) == 0 {
		return false
	}
	if r.hasByMinute && r.byMinute&(uint64(1)<<uint(mn)) == 0 {
		return false
	}
	return true
}

func (r *rruleSpec) next(after time.Time, ignoreUntil bool) (time.Time, bool) {
	loc := after.Location()
	base := after.Truncate(time.Minute).In(loc)
	limitTime := base.AddDate(8, 0, 0)

	switch r.freq {
	case rruleMinutely:
		step := time.Duration(r.interval) * time.Minute
		t := base.Add(step)
		for iter := 0; !t.After(limitTime) && iter < maxScheduleIterations; iter++ {
			if !r.withinUntil(t, loc, ignoreUntil) {
				return time.Time{}, false
			}
			if r.interval == 1 {
				if r.hasByDay && r.byDay&(1<<uint(t.Weekday())) == 0 {
					t = advanceNextDay(t, loc)
					continue
				}
				if r.hasByHour && r.byHour&(uint32(1)<<uint(t.Hour())) == 0 {
					t = advanceNextHour(t, loc)
					continue
				}
			}
			if t.After(after) && (!r.hasByDay || r.byDay&(1<<uint(t.Weekday())) != 0) &&
				r.matchesHourAndMinute(t.Hour(), t.Minute()) {
				return t, true
			}
			t = t.Add(step)
		}
		return time.Time{}, false

	case rruleHourly:
		hourStart := base.Add(-time.Duration(base.Minute()) * time.Minute)
		step := time.Duration(r.interval) * time.Hour
		for iter := 0; !hourStart.After(limitTime) && iter < maxScheduleIterations; iter++ {
			if !ignoreUntil && r.hasUntil && hourStart.After(r.untilUpperBound(loc)) {
				return time.Time{}, false
			}
			dayOK := !r.hasByDay || r.byDay&(1<<uint(hourStart.Weekday())) != 0
			hourOK := !r.hasByHour || r.byHour&(uint32(1)<<uint(hourStart.Hour())) != 0
			if dayOK && hourOK {
				if cand, ok := r.firstMinuteInHour(hourStart, after.Minute(), after, loc, ignoreUntil); ok {
					return cand, true
				}
			}
			hourStart = hourStart.Add(step)
		}
		return time.Time{}, false

	case rruleDaily:
		for dayOff := 0; ; dayOff += r.interval {
			day := time.Date(after.Year(), after.Month(), after.Day()+dayOff, 0, 0, 0, 0, loc)
			if day.After(limitTime) || (!ignoreUntil && r.hasUntil && day.After(r.untilUpperBound(loc))) {
				return time.Time{}, false
			}
			if r.hasByDay && r.byDay&(1<<uint(day.Weekday())) == 0 {
				continue
			}
			if cand, ok := r.firstTimeInDay(day, after.Hour(), after.Minute(), after, loc, ignoreUntil); ok {
				return cand, true
			}
		}

	case rruleWeekly:
		offset := (int(after.Weekday()) - int(r.wkst) + 7) % 7
		weekStart := time.Date(after.Year(), after.Month(), after.Day()-offset, 0, 0, 0, 0, loc)
		for weekOff := 0; ; weekOff += r.interval * 7 {
			ws := time.Date(weekStart.Year(), weekStart.Month(), weekStart.Day()+weekOff, 0, 0, 0, 0, loc)
			if ws.After(limitTime) || (!ignoreUntil && r.hasUntil && ws.After(r.untilUpperBound(loc))) {
				return time.Time{}, false
			}
			for d := 0; d < 7; d++ {
				day := time.Date(ws.Year(), ws.Month(), ws.Day()+d, 0, 0, 0, 0, loc)
				if r.hasByDay {
					if r.byDay&(1<<uint(day.Weekday())) == 0 {
						continue
					}
				} else if day.Weekday() != after.Weekday() {
					continue
				}
				if cand, ok := r.firstTimeInDay(day, after.Hour(), after.Minute(), after, loc, ignoreUntil); ok {
					return cand, true
				}
			}
		}
	}
	return time.Time{}, false
}

func (r *rruleSpec) firstMinuteInHour(
	hourStart time.Time,
	defaultMin int,
	after time.Time,
	loc *time.Location,
	ignoreUntil bool,
) (time.Time, bool) {
	if !r.hasByMinute {
		if defaultMin < hourStart.Minute() {
			return time.Time{}, false
		}
		cand := hourStart.Add(time.Duration(defaultMin-hourStart.Minute()) * time.Minute)
		if cand.Hour() == hourStart.Hour() && cand.Minute() == defaultMin &&
			cand.After(after) && r.withinUntil(cand, loc, ignoreUntil) {
			return cand, true
		}
		return time.Time{}, false
	}
	for m := 0; m < 60; m++ {
		if r.byMinute&(uint64(1)<<uint(m)) == 0 {
			continue
		}
		if m < hourStart.Minute() {
			continue
		}
		cand := hourStart.Add(time.Duration(m-hourStart.Minute()) * time.Minute)
		if cand.Hour() != hourStart.Hour() || cand.Minute() != m || !cand.After(after) {
			continue
		}
		if !r.withinUntil(cand, loc, ignoreUntil) {
			return time.Time{}, false
		}
		return cand, true
	}
	return time.Time{}, false
}

func (r *rruleSpec) firstTimeInDay(
	day time.Time,
	defaultHour int,
	defaultMin int,
	after time.Time,
	loc *time.Location,
	ignoreUntil bool,
) (time.Time, bool) {
	if !r.hasByHour {
		hStart := time.Date(day.Year(), day.Month(), day.Day(), defaultHour, 0, 0, 0, loc)
		if hStart.Hour() != defaultHour {
			return time.Time{}, false
		}
		return r.firstMinuteInHour(hStart, defaultMin, after, loc, ignoreUntil)
	}
	for h := 0; h < 24; h++ {
		if r.byHour&(uint32(1)<<uint(h)) == 0 {
			continue
		}
		hStart := time.Date(day.Year(), day.Month(), day.Day(), h, 0, 0, 0, loc)
		if hStart.Hour() != h {
			continue
		}
		if cand, ok := r.firstMinuteInHour(hStart, defaultMin, after, loc, ignoreUntil); ok {
			return cand, true
		}
		if !ignoreUntil && r.hasUntil && hStart.After(r.untilUpperBound(loc)) {
			return time.Time{}, false
		}
	}
	return time.Time{}, false
}

// MinInterval returns the minimum gap between consecutive occurrences sampled
// from ref (or a fixed UTC reference when ref is zero).
func (s Schedule) MinInterval(ref time.Time) (time.Duration, bool) {
	if s.interval > 0 {
		return s.interval, true
	}
	if s.cron == nil && s.rrule == nil {
		return 0, false
	}
	if ref.IsZero() {
		ref = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	first, ok := s.nextOccurrence(ref, true)
	if !ok {
		return 0, false
	}
	prev := first
	var minGap time.Duration
	for i := 0; i < 512 && (i < 64 || prev.Sub(first) < 32*24*time.Hour); i++ {
		next, hasNext := s.nextOccurrence(prev, true)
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
//   - iCalendar RRULE expressions (RRULE:... or FREQ=...)
//   - raw Go duration string (e.g. "15m")
func ParseScheduleInterval(expr string) (time.Duration, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return 0, fmt.Errorf("%w: empty schedule expression", integrationsv1.ErrInvalidTriggerSpec)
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
