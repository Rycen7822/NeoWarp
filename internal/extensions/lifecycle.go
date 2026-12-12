package extensions

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// LifecycleState is the host-side lifecycle state of a registered plugin
// (ADE §5.2):
// registered -> activating -> active -> draining -> deactivated / crashed / disabled.
type LifecycleState string

const (
	StateRegistered  LifecycleState = "registered"
	StateActivating  LifecycleState = "activating"
	StateActive      LifecycleState = "active"
	StateDraining    LifecycleState = "draining"
	StateDeactivated LifecycleState = "deactivated"
	StateCrashed     LifecycleState = "crashed"
	StateDisabled    LifecycleState = "disabled"
)

// AllLifecycleStates returns all recognized plugin lifecycle states.
func AllLifecycleStates() []LifecycleState {
	return []LifecycleState{
		StateRegistered,
		StateActivating,
		StateActive,
		StateDraining,
		StateDeactivated,
		StateCrashed,
		StateDisabled,
	}
}

// Valid reports whether s is a recognized lifecycle state.
func (s LifecycleState) Valid() bool {
	switch s {
	case StateRegistered, StateActivating, StateActive, StateDraining,
		StateDeactivated, StateCrashed, StateDisabled:
		return true
	}
	return false
}

// ToRPCState maps the host lifecycle state to the wire rpcv1.PluginState.
func (s LifecycleState) ToRPCState() rpcv1.PluginState {
	switch s {
	case StateRegistered:
		return rpcv1.PluginInstalled
	case StateActivating:
		return rpcv1.PluginStarting
	case StateActive:
		return rpcv1.PluginActive
	case StateDraining:
		return rpcv1.PluginDraining
	case StateCrashed:
		return rpcv1.PluginFailed
	case StateDeactivated, StateDisabled:
		return rpcv1.PluginStopped
	default:
		return rpcv1.PluginStopped
	}
}

// CanTransition reports whether moving a plugin from `from` to `to` is valid.
func CanTransition(from, to LifecycleState) bool {
	switch from {
	case StateRegistered:
		return to == StateActivating || to == StateDisabled
	case StateActivating:
		return to == StateActive || to == StateCrashed ||
			to == StateDeactivated || to == StateDisabled
	case StateActive:
		return to == StateDraining || to == StateCrashed || to == StateDisabled
	case StateDraining:
		return to == StateDeactivated || to == StateCrashed || to == StateDisabled
	case StateDeactivated:
		return to == StateActivating || to == StateDisabled
	case StateCrashed:
		return to == StateActivating || to == StateDeactivated || to == StateDisabled
	case StateDisabled:
		return to == StateRegistered
	default:
		return false
	}
}

// PluginStatus captures a point-in-time snapshot of a plugin's lifecycle and
// separated VersionRef vs RuntimeRef counts.
type PluginStatus struct {
	PluginID    string
	Version     string
	State       LifecycleState
	VersionRefs int
	RuntimeRefs int
	Isolation   IsolationDecision
	ProcessPID  int
	CrashCount  int
	LastError   string
}

// VersionKey uniquely identifies an installed plugin version on disk.
type VersionKey struct {
	PluginID string
	Version  string
}

// VersionLease pins an installed plugin version's files on disk (VersionRef).
// Holding a VersionLease NEVER starts or keeps alive a Node.js process.
type VersionLease struct {
	tracker  *VersionRefTracker
	key      VersionKey
	owner    string
	released atomic.Bool
}

// Key returns the pinned (pluginID, version) pair.
func (l *VersionLease) Key() VersionKey {
	if l == nil {
		return VersionKey{}
	}
	return l.key
}

// Owner returns the diagnostic owner label for this lease.
func (l *VersionLease) Owner() string {
	if l == nil {
		return ""
	}
	return l.owner
}

// Release drops this VersionRef. Safe to call multiple times.
func (l *VersionLease) Release() {
	if l == nil || l.tracker == nil {
		return
	}
	if l.released.CompareAndSwap(false, true) {
		l.tracker.release(l.key)
	}
}

// VersionRefTracker tracks disk-version pinning (VersionRef) independently of
// live Node.js processes (RuntimeRef). Version files cannot be garbage-collected
// or deleted while VersionRef > 0.
type VersionRefTracker struct {
	mu              sync.Mutex
	refs            map[VersionKey]int
	pendingRemoval  map[VersionKey]string
	onAutoReclaimed func(VersionKey, string)
}

// NewVersionRefTracker creates a new VersionRef tracker.
func NewVersionRefTracker() *VersionRefTracker {
	return &VersionRefTracker{
		refs:           make(map[VersionKey]int),
		pendingRemoval: make(map[VersionKey]string),
	}
}

// Acquire pins (pluginID, version) on disk without starting any Node process.
func (t *VersionRefTracker) Acquire(pluginID, version, owner string) *VersionLease {
	key := VersionKey{PluginID: pluginID, Version: version}
	t.mu.Lock()
	t.refs[key]++
	t.mu.Unlock()
	return &VersionLease{
		tracker: t,
		key:     key,
		owner:   owner,
	}
}

// Count returns the current VersionRef count for (pluginID, version).
func (t *VersionRefTracker) Count(pluginID, version string) int {
	key := VersionKey{PluginID: pluginID, Version: version}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.refs[key]
}

// CanRemove reports whether (pluginID, version) has zero VersionRefs and can be
// safely deleted from disk.
func (t *VersionRefTracker) CanRemove(pluginID, version string) bool {
	return t.Count(pluginID, version) == 0
}

// RemoveVersionDir removes dirPath immediately if VersionRef == 0; otherwise
// returns ErrVersionPinned and leaves the installed version intact on disk.
func (t *VersionRefTracker) RemoveVersionDir(pluginID, version, dirPath string) error {
	key := VersionKey{PluginID: pluginID, Version: version}
	t.mu.Lock()
	count := t.refs[key]
	t.mu.Unlock()
	if count > 0 {
		return fmt.Errorf("%w: %s@%s has %d active VersionRef(s)",
			ErrVersionPinned, pluginID, version, count)
	}
	if dirPath == "" {
		return nil
	}
	return os.RemoveAll(dirPath)
}

// ScheduleRemoval deletes dirPath immediately if VersionRef == 0, or marks it
// for deletion as soon as the final VersionRef is released.
func (t *VersionRefTracker) ScheduleRemoval(pluginID, version, dirPath string) (removedNow bool, err error) {
	key := VersionKey{PluginID: pluginID, Version: version}
	t.mu.Lock()
	if t.refs[key] > 0 {
		t.pendingRemoval[key] = dirPath
		t.mu.Unlock()
		return false, nil
	}
	delete(t.pendingRemoval, key)
	t.mu.Unlock()
	if dirPath == "" {
		return true, nil
	}
	if err := os.RemoveAll(dirPath); err != nil {
		return false, err
	}
	return true, nil
}

func (t *VersionRefTracker) release(key VersionKey) {
	var removePath string
	var cb func(VersionKey, string)

	t.mu.Lock()
	if n := t.refs[key]; n > 1 {
		t.refs[key] = n - 1
	} else {
		delete(t.refs, key)
		if path, pending := t.pendingRemoval[key]; pending {
			delete(t.pendingRemoval, key)
			removePath = path
			cb = t.onAutoReclaimed
		}
	}
	t.mu.Unlock()

	if removePath != "" {
		_ = os.RemoveAll(removePath)
		if cb != nil {
			cb(key, removePath)
		}
	}
}

// RuntimeLease represents one active RuntimeRef keeping a plugin (and its Node
// host process) alive. Releasing the last RuntimeRef tears down the Node
// process (or shared host group once group total RuntimeRef == 0) while
// preserving external VersionRefs.
type RuntimeLease struct {
	host     *Host
	pluginID string
	gen      uint64
	released atomic.Bool
}

// PluginID returns the plugin ID held by this RuntimeLease.
func (l *RuntimeLease) PluginID() string {
	if l == nil {
		return ""
	}
	return l.pluginID
}

// Release decrements the plugin's RuntimeRef and triggers clean draining and
// Node process teardown once RuntimeRef reaches zero. Safe to call multiple
// times.
func (l *RuntimeLease) Release(ctx context.Context) error {
	if l == nil || l.host == nil {
		return nil
	}
	if !l.released.CompareAndSwap(false, true) {
		return nil
	}
	return l.host.releaseRuntimeLease(ctx, l.pluginID, l.gen)
}
