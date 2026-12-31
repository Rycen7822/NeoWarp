//go:build !unix && !windows

package control

import "context"

// CurrentProcessSpaceHash fails closed on unsupported platforms without OS PID-space identity.
func CurrentProcessSpaceHash() string {
	return UnknownProcessSpace
}

// DefaultProcessProbe returns a fail-closed probe that never guesses process death on unknown OSes.
func DefaultProcessProbe(
	bootID string,
	leaseFn func(ctx context.Context, bootID string, touchedAtMS int64) (ControllerInstanceState, error),
) ProcessProbe {
	return ProcessProbe{
		BootID:          bootID,
		HostHash:        UnknownProcessSpace,
		ControllerLease: leaseFn,
	}
}

// CurrentProcessStartTimeMS returns 0 on unsupported platforms.
func CurrentProcessStartTimeMS() (int64, error) {
	return 0, nil
}

// CurrentProcessStartTime100ns returns 0 on unsupported platforms.
func CurrentProcessStartTime100ns() (int64, error) {
	return 0, nil
}
