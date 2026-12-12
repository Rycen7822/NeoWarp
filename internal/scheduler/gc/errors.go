package gc

import "errors"

// Sentinel errors returned by the bounded checkpoint garbage collector.
var (
	// ErrInvalidSweep indicates an invalid GC sweep request or policy.
	ErrInvalidSweep = errors.New("gc: invalid checkpoint gc sweep")
	// ErrPathTraversal indicates a checkpoint path attempts to escape the artifact root.
	ErrPathTraversal = errors.New("gc: checkpoint path escapes artifact root")
	// ErrSymlinkEscape indicates a symlink points outside the canonical artifact root or is dangling.
	ErrSymlinkEscape = errors.New("gc: checkpoint symlink escapes artifact root")
	// ErrProtectedRunMetadata indicates a checkpoint path targets protected run metadata files.
	ErrProtectedRunMetadata = errors.New("gc: refusing to delete protected run metadata file")
	// ErrRunMetadataPreserved indicates failed/negative/aborted run metadata cannot be purged.
	ErrRunMetadataPreserved = errors.New("gc: failed/negative/aborted run metadata is preserved permanently")
	// ErrAuditIntegrity indicates an immutable GC audit log failed hash-chain verification.
	ErrAuditIntegrity = errors.New("gc: audit trail integrity violation")
)
