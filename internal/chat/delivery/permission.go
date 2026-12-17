// Package delivery implements NeoWarp's chat send admission, follow-up queue,
// 120s edit leases, mid-turn steering, Send all batching, 5-tier permission
// non-widening guards, and write-before-dispatch crash recovery.
package delivery

import (
	"errors"
	"fmt"
)

// PermissionMode is the canonical 5-tier chat execution permission level.
type PermissionMode string

const (
	PermissionAsk         PermissionMode = "ask"
	PermissionAcceptEdits PermissionMode = "accept-edits"
	PermissionAuto        PermissionMode = "auto"
	PermissionFullAccess  PermissionMode = "full-access"
	PermissionOwn         PermissionMode = "own"
)

var (
	// ErrInvalidPermissionMode indicates an unrecognized permission mode string.
	ErrInvalidPermissionMode = errors.New("delivery: invalid permission mode")
	// ErrPermissionWidening indicates a target switch attempted to widen permissions.
	ErrPermissionWidening = errors.New("delivery: agent switch cannot widen permission mode")
	// ErrTargetLacksApprovals indicates switching to an agent without approval support while approvals are required.
	ErrTargetLacksApprovals = errors.New("delivery: target agent lacks approval support required by session")
)

// Valid reports whether m is one of the 5 supported permission tiers.
func (m PermissionMode) Valid() bool {
	return m.Breadth() > 0
}

// Breadth returns the monotonic permission breadth rank (ask=1 .. own=5), or 0 if invalid.
func (m PermissionMode) Breadth() int {
	switch m {
	case PermissionAsk:
		return 1
	case PermissionAcceptEdits:
		return 2
	case PermissionAuto:
		return 3
	case PermissionFullAccess:
		return 4
	case PermissionOwn:
		return 5
	default:
		return 0
	}
}

// ClampPermission returns requested tightened to never exceed current's breadth.
func ClampPermission(current, requested PermissionMode) (PermissionMode, error) {
	if !current.Valid() {
		return "", fmt.Errorf("%w: current=%q", ErrInvalidPermissionMode, current)
	}
	if requested == "" {
		return current, nil
	}
	if !requested.Valid() {
		return "", fmt.Errorf("%w: requested=%q", ErrInvalidPermissionMode, requested)
	}
	if requested.Breadth() > current.Breadth() {
		return current, nil
	}
	return requested, nil
}

// ValidateTargetSwitchPermission enforces non-widening permissions and rejects
// targets that lack interactive approval support when the session requires it.
func ValidateTargetSwitchPermission(
	current, requested PermissionMode,
	sessionNeedsApproval, targetSupportsApproval bool,
) (PermissionMode, error) {
	if !current.Valid() {
		return "", fmt.Errorf("%w: current=%q", ErrInvalidPermissionMode, current)
	}
	if requested == "" {
		requested = current
	}
	if !requested.Valid() {
		return "", fmt.Errorf("%w: requested=%q", ErrInvalidPermissionMode, requested)
	}
	if requested.Breadth() > current.Breadth() {
		return "", fmt.Errorf("%w: %s -> %s", ErrPermissionWidening, current, requested)
	}
	if sessionNeedsApproval && !targetSupportsApproval {
		return "", ErrTargetLacksApprovals
	}
	return requested, nil
}
