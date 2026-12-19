package datasets

import "errors"

var (
	ErrInvalidRequest    = errors.New("datasets: invalid request")
	ErrDatasetNotFound   = errors.New("datasets: dataset not found")
	ErrDatasetExists     = errors.New("datasets: dataset already registered")
	ErrReadOnlyDataset   = errors.New("datasets: external dataset is strictly read-only")
	ErrZeroCopyViolation = errors.New("datasets: external dataset is strictly zero-copy")
	// ErrSymlinkEscape indicates a symlink points outside the canonical dataset root or is dangling.
	ErrSymlinkEscape = errors.New("datasets: symlink escapes dataset root")
	ErrPathTraversal = errors.New("datasets: path escapes dataset root")
	ErrCorruptIndex  = errors.New("datasets: corrupt manifest index")
	ErrManifestDrift = errors.New("datasets: manifest drift detected")
	// ErrUnsupportedFileType indicates a non-regular file (e.g. FIFO, socket, device) inside dataset root.
	ErrUnsupportedFileType = errors.New("datasets: unsupported non-regular file type")
)
