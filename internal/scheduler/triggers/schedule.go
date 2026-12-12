package triggers

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
)

// ParseScheduleInterval parses a schedule string into a monotonic cadence.
// Supported forms:
//   - "@every <duration>" (e.g. "@every 5m")
//   - "@hourly", "@daily"
//   - "*/N * * * *" (every N minutes, N >= 1)
//   - "0 */N * * *" (every N hours, N >= 1)
//   - raw Go duration string (e.g. "15m")
func ParseScheduleInterval(expr string) (time.Duration, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return 0, fmt.Errorf("%w: empty schedule expression", integrationsv1.ErrInvalidTriggerSpec)
	}
	switch s {
	case "@hourly":
		return time.Hour, nil
	case "@daily":
		return 24 * time.Hour, nil
	}
	if strings.HasPrefix(s, "@every ") {
		raw := strings.TrimSpace(strings.TrimPrefix(s, "@every "))
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("%w: invalid @every schedule %q", integrationsv1.ErrInvalidTriggerSpec, expr)
		}
		return d, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d, nil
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
	return 0, fmt.Errorf("%w: unsupported schedule %q", integrationsv1.ErrInvalidTriggerSpec, expr)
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
