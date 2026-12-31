package pathguard

import (
	"os"
	"path/filepath"
	"runtime"
)

// WriteFileAtomic writes data to a sibling temp file, applies perm, fsyncs, and atomically renames over targetPath.
func WriteFileAtomic(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(targetPath)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if perm != 0 && runtime.GOOS != "windows" {
		if err := tmp.Chmod(perm); err != nil {
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := RenameAtomic(tmpPath, targetPath); err != nil {
		return err
	}
	if perm != 0 && runtime.GOOS != "windows" {
		_ = os.Chmod(targetPath, perm)
	}
	committed = true
	return nil
}
