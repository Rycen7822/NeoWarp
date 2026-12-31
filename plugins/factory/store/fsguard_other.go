//go:build !linux && !darwin && !windows

package store

import "fmt"

func checkPlatformFS(existingPath string) error {
	return fmt.Errorf("%w: unsupported OS for local filesystem verification on %q", ErrNetworkFilesystem, existingPath)
}

func platformFreeDiskBytes(existingDir string) (uint64, error) {
	return 0, fmt.Errorf("free disk check unsupported on this platform for %q", existingDir)
}
