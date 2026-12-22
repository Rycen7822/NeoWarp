//go:build !windows

package pathguard

import "os"

func RenameAtomic(src, dst string) error {
	return os.Rename(src, dst)
}
