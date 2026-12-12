package store

import (
	"context"
	"fmt"
	"path/filepath"
	"time"
)

// DefaultMinFreeDiskBytes is the default minimum free disk space required before
// accepting new task claims (256 MiB).
const DefaultMinFreeDiskBytes uint64 = 256 << 20

const maxStoredWarnings = 64

// DiskSpaceChecker returns available free bytes for the filesystem containing path.
type DiskSpaceChecker func(path string) (uint64, error)

// WarningCode identifies a structured operational warning emitted by Store.
type WarningCode string

const (
	// WarningLowDiskSpace indicates free disk space fell below the configured threshold.
	WarningLowDiskSpace WarningCode = "low_disk_space"
)

// Warning represents a structured warning surfaced by the storage engine.
type Warning struct {
	Code      WarningCode    `json:"code"`
	Message   string         `json:"message"`
	Path      string         `json:"path,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
	Timestamp time.Time      `json:"timestamp"`
}

// DiskStatus summarizes a free-disk-space check against the configured threshold.
type DiskStatus struct {
	Path           string    `json:"path"`
	FreeBytes      uint64    `json:"free_bytes"`
	ThresholdBytes uint64    `json:"threshold_bytes"`
	Low            bool      `json:"low"`
	CheckedAt      time.Time `json:"checked_at"`
}

// CheckDiskSpace evaluates available disk space for the store directory.
// When free space is below the configured threshold, it records a structured
// warning (and invokes OnWarning if configured) and returns ErrLowDiskSpace
// without mutating database state.
func (s *Store) CheckDiskSpace(ctx context.Context) (DiskStatus, error) {
	if err := ctx.Err(); err != nil {
		return DiskStatus{}, err
	}
	if err := s.checkOpen(); err != nil {
		return DiskStatus{}, err
	}
	dir := filepath.Dir(s.path)
	now := s.now()

	s.warnMu.Lock()
	checker := s.diskChecker
	threshold := s.minFreeDiskBytes
	s.warnMu.Unlock()

	if checker == nil || threshold == 0 {
		return DiskStatus{
			Path:           dir,
			ThresholdBytes: threshold,
			CheckedAt:      now,
		}, nil
	}

	freeBytes, err := checker(dir)
	if err != nil {
		return DiskStatus{
			Path:           dir,
			ThresholdBytes: threshold,
			CheckedAt:      now,
		}, fmt.Errorf("check free disk space for %s: %w", dir, err)
	}

	status := DiskStatus{
		Path:           dir,
		FreeBytes:      freeBytes,
		ThresholdBytes: threshold,
		Low:            freeBytes < threshold,
		CheckedAt:      now,
	}
	if status.Low {
		w := Warning{
			Code: WarningLowDiskSpace,
			Message: fmt.Sprintf(
				"free disk space %d bytes is below threshold %d bytes; rejecting new task claims",
				freeBytes, threshold,
			),
			Path: dir,
			Details: map[string]any{
				"free_bytes":      freeBytes,
				"threshold_bytes": threshold,
			},
			Timestamp: now,
		}
		s.emitWarning(w)
		return status, fmt.Errorf("%w: free=%d threshold=%d", ErrLowDiskSpace, freeBytes, threshold)
	}
	return status, nil
}

// Warnings returns a copy of structured warnings recorded by the store.
func (s *Store) Warnings() []Warning {
	s.warnMu.Lock()
	defer s.warnMu.Unlock()
	out := make([]Warning, len(s.warnings))
	copy(out, s.warnings)
	return out
}

// SetDiskSpaceChecker replaces the free-space checker and minimum free-byte
// threshold at runtime (useful for tests and dynamic reconfiguration).
func (s *Store) SetDiskSpaceChecker(checker DiskSpaceChecker, minFreeBytes uint64) {
	s.warnMu.Lock()
	defer s.warnMu.Unlock()
	if checker != nil {
		s.diskChecker = checker
	}
	s.minFreeDiskBytes = minFreeBytes
}

func (s *Store) emitWarning(w Warning) {
	s.warnMu.Lock()
	if len(s.warnings) >= maxStoredWarnings {
		copy(s.warnings, s.warnings[1:])
		s.warnings[len(s.warnings)-1] = w
	} else {
		s.warnings = append(s.warnings, w)
	}
	cb := s.onWarning
	s.warnMu.Unlock()

	if cb != nil {
		cb(w)
	}
}
