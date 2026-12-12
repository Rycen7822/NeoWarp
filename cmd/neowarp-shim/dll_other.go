//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// HardenProcessDLLSearch is a no-op on non-Windows platforms.
func HardenProcessDLLSearch() error {
	return nil
}

// SetSafeDLLDirectory validates versionDir on non-Windows platforms.
func SetSafeDLLDirectory(versionDir string) error {
	if !filepath.IsAbs(versionDir) {
		return fmt.Errorf("SetSafeDLLDirectory requires absolute path, got %q", versionDir)
	}
	info, err := os.Stat(versionDir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("DLL directory is not a directory: %s", versionDir)
	}
	return nil
}

// GetSafeDLLDirectory returns an empty string on non-Windows platforms.
func GetSafeDLLDirectory() (string, error) {
	return "", nil
}
