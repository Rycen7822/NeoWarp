// Package delivery implements NeoWarp's chat send admission, follow-up queue,
// 120s edit leases, mid-turn steering, Send all batching, 5-tier permission
// non-widening guards, and write-before-dispatch crash recovery.
package delivery

import (
	"errors"
	"fmt"
	"strings"
)

type PermissionMode string

const (
	PermissionAsk         PermissionMode = "ask"
	PermissionAcceptEdits PermissionMode = "accept-edits"
	PermissionAuto        PermissionMode = "auto"
	PermissionFullAccess  PermissionMode = "full-access"
	// PermissionOwn delegates permission policy to the underlying CLI's own
	// native settings; it carries rank 5 so narrower sessions cannot implicitly
	// widen into unconstrained native CLI defaults during agent switches.
	PermissionOwn PermissionMode = "own"
)

var (
	ErrInvalidPermissionMode = errors.New("delivery: invalid permission mode")
	ErrPermissionWidening    = errors.New("delivery: agent switch cannot widen permission mode")
	ErrTargetLacksApprovals  = errors.New("delivery: target agent lacks approval support required by session")
)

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

// ValidateExplicitPermissionUpdate validates an explicit user-initiated
// session permission update against the target provider's approval capability.
func ValidateExplicitPermissionUpdate(
	provider string,
	requested PermissionMode,
	supportsApproval bool,
) (PermissionMode, error) {
	if !requested.Valid() {
		return "", fmt.Errorf("%w: requested=%q", ErrInvalidPermissionMode, requested)
	}
	if strings.EqualFold(strings.TrimSpace(provider), "pi") && requested != PermissionFullAccess {
		return "", ErrTargetLacksApprovals
	}
	if !supportsApproval && (requested == PermissionAsk || requested == PermissionAcceptEdits) {
		return "", ErrTargetLacksApprovals
	}
	return requested, nil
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
