package triggers

import "time"

// Clock separates wall-clock timestamps (for audit metadata) from strictly
// monotonic elapsed readings (for schedule intervals and wake rate limits).
type Clock interface {
	WallNow() time.Time
	MonotonicNow() time.Duration
}

type systemClock struct {
	origin time.Time
}

// NewSystemClock returns a Clock whose MonotonicNow reads Go's monotonic clock
// via time.Since so NTP or manual wall-clock jumps cannot skew scheduling.
func NewSystemClock() Clock {
	return &systemClock{origin: time.Now()}
}

func (c *systemClock) WallNow() time.Time {
	return time.Now().UTC()
}

func (c *systemClock) MonotonicNow() time.Duration {
	d := time.Since(c.origin)
	if d < 0 {
		return 0
	}
	return d
}
