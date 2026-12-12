package datasets

import "errors"

// Sentinel errors returned by the zero-copy external dataset registry.
var (
	// ErrInvalidRequest indicates a malformed dataset registration or lookup request.
	ErrInvalidRequest = errors.New("datasets: invalid request")
	// ErrDatasetNotFound indicates the requested dataset ID is not registered.
	ErrDatasetNotFound = errors.New("datasets: dataset not found")
	// ErrDatasetExists indicates a dataset ID is already registered.
	ErrDatasetExists = errors.New("datasets: dataset already registered")
	// ErrReadOnlyDataset indicates an attempted write or non-read-only access mode.
	ErrReadOnlyDataset = errors.New("datasets: external dataset is strictly read-only")
	// ErrZeroCopyViolation indicates a non-zero-copy materialization or copy attempt.
	ErrZeroCopyViolation = errors.New("datasets: external dataset is strictly zero-copy")
	// ErrSymlinkEscape indicates a symlink points outside the canonical dataset root or is dangling.
	ErrSymlinkEscape = errors.New("datasets: symlink escapes dataset root")
	// ErrPathTraversal indicates an unsafe relative or traversal path.
	ErrPathTraversal = errors.New("datasets: path escapes dataset root")
	// ErrCorruptIndex indicates the persisted JSON manifest index is corrupted or tampered.
	ErrCorruptIndex = errors.New("datasets: corrupt manifest index")
	// ErrManifestDrift indicates on-disk dataset state drifted from the recorded manifest.
	ErrManifestDrift = errors.New("datasets: manifest drift detected")
	// ErrUnsupportedFileType indicates a non-regular file (e.g. FIFO, socket, device) inside dataset root.
	ErrUnsupportedFileType = errors.New("datasets: unsupported non-regular file type")
)
