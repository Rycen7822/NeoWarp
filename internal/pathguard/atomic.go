package pathguard

import (
	"os"
	"path/filepath"
)

// WriteFileAtomic writes data to a temporary file in targetPath's directory,
// applies perm, fsyncs to stable storage, closes it, and atomically replaces
// targetPath via os.Rename.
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

	if perm != 0 {
		_ = tmp.Chmod(perm)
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
	committed = true
	return nil
}
