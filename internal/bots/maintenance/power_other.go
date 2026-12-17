//go:build !windows && !darwin

package maintenance

import "context"

// HoldIdleSleep returns a no-op release callback on platforms without a native hold.
func HoldIdleSleep() func() {
	return func() {}
}

// ReadPlatformFullWake reports full wake on platforms without dark-wake states.
func ReadPlatformFullWake(_ context.Context) (bool, bool, error) {
	return true, true, nil
}
