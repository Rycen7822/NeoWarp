package gc

import "errors"

var (
	ErrInvalidSweep  = errors.New("gc: invalid checkpoint gc sweep")
	ErrPathTraversal = errors.New("gc: checkpoint path escapes artifact root")
	// ErrSymlinkEscape indicates a symlink points outside the canonical artifact root or is dangling.
	ErrSymlinkEscape        = errors.New("gc: checkpoint symlink escapes artifact root")
	ErrProtectedRunMetadata = errors.New("gc: refusing to delete protected run metadata file")
	ErrRunMetadataPreserved = errors.New("gc: failed/negative/aborted run metadata is preserved permanently")
	// ErrAuditIntegrity indicates an immutable GC audit log failed hash-chain verification.
	ErrAuditIntegrity = errors.New("gc: audit trail integrity violation")
)
