//go:build !windows

package pathguard

import "os"

// RenameAtomic atomically replaces dst with src via os.Rename.
func RenameAtomic(src, dst string) error {
	return os.Rename(src, dst)
}
