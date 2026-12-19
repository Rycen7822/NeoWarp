package store

import (
	"errors"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/store/migrations"
)

var (
	ErrClosed          = errors.New("store: database is closed")
	ErrNotFound        = errors.New("store: record not found")
	ErrInvalidArgument = errors.New("store: invalid argument")

	// ErrStaleFence is returned when a fenced task or lease update fails CAS verification.
	ErrStaleFence = domain.ErrStaleFenceToken

	// ErrOperationPayloadMismatch is returned when an operation_id is reused with
	// a different canonical payload SHA-256 hash.
	ErrOperationPayloadMismatch = domain.ErrOperationPayloadMismatch

	// ErrTaskNotClaimable is returned by ClaimTaskTx when the target task is not queued.
	ErrTaskNotClaimable = errors.New("store: task is not in queued state")

	ErrLeaseConflict = errors.New("store: resource already holds an active or frozen lease")
	ErrLowDiskSpace  = errors.New("store: insufficient free disk space")

	// ErrUnsupportedSchemaVersion is returned when opening a DB created by a newer binary.
	ErrUnsupportedSchemaVersion = migrations.ErrUnknownSchemaVersion

	// ErrApprovalNotPending is returned when resolving an approval that is no longer pending.
	ErrApprovalNotPending = errors.New("store: approval is not pending")

	// ErrBackupFailed is returned when a stop-write backup fails consistency checks.
	ErrBackupFailed = errors.New("store: backup failed")

	ErrRestoreVerificationFailed = errors.New("store: restore verification failed")
)
