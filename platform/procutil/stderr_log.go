package procutil

import (
	"os"
	"path/filepath"
	"strings"
)

const defaultMaxStderrLogBytes = 2 << 20

// OpenBoundedStderrLog opens an append-only stderr log under <dataDir>/run, rotating once over maxBytes.
func OpenBoundedStderrLog(dataDir, filename string, maxBytes int64) (*os.File, error) {
	cleanDir := strings.TrimSpace(dataDir)
	cleanName := strings.TrimSpace(filename)
	if cleanDir == "" || cleanName == "" {
		return nil, nil
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxStderrLogBytes
	}
	runDir := filepath.Join(cleanDir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, err
	}
	logPath := filepath.Join(runDir, cleanName)
	if info, err := os.Stat(logPath); err == nil && !info.IsDir() && info.Size() >= maxBytes {
		prevPath := logPath + ".prev"
		_ = os.Remove(prevPath)
		_ = os.Rename(logPath, prevPath)
	}
	return os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}
