//go:build !linux && !windows

package main

import "github.com/Rycen7822/NeoWarp/internal/workspace"

func startOSWatcher(
	root string,
	scope workspace.WatchScope,
	matcher *ignoreMatcher,
	maxDirs int,
) (osWatcher, error) {
	return startFallbackWatcher(root, scope, matcher, maxDirs, defaultFallbackPollInterval)
}
