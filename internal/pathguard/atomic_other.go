//go:build !windows

package pathguard

import "os"

func renameAtomic(src, dst string) error {
	return os.Rename(src, dst)
}
