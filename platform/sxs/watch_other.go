//go:build !windows && !linux && !darwin

package sxs

import "context"

// WatchUpdateDir returns nil on platforms without a native directory watcher, relying on polling fallback.
func WatchUpdateDir(_ context.Context, _ string) (<-chan struct{}, error) {
	return nil, nil
}
