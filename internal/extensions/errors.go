package extensions

import "errors"

// Sentinel errors returned by the extension host, runtime manager, and
// capability proxy.
var (
	// ErrInvalidManifest reports a malformed or non-compliant plugin manifest.
	ErrInvalidManifest = errors.New("extensions: invalid plugin manifest")

	// ErrPluginNotFound reports an unknown plugin ID.
	ErrPluginNotFound = errors.New("extensions: plugin not found")

	// ErrPluginAlreadyRegistered reports a duplicate plugin ID in the registry.
	ErrPluginAlreadyRegistered = errors.New("extensions: plugin already registered")

	// ErrPluginDisabled reports an activation or RPC attempt on a disabled plugin.
	ErrPluginDisabled = errors.New("extensions: plugin is disabled")

	// ErrPluginNotActive reports an RPC dispatch attempt when a plugin is not active.
	ErrPluginNotActive = errors.New("extensions: plugin is not active")

	// ErrPluginCrashed reports that the plugin's Node host process exited unexpectedly.
	ErrPluginCrashed = errors.New("extensions: plugin process crashed")

	// ErrInvalidStateTransition reports an illegal lifecycle state transition.
	ErrInvalidStateTransition = errors.New("extensions: invalid lifecycle state transition")

	// ErrVersionPinned reports an attempt to remove version files with VersionRef > 0.
	ErrVersionPinned = errors.New("extensions: plugin version is pinned by active VersionRef")

	// ErrRuntimeNotInstalled reports that no compatible local Node runtime is installed.
	// Activation never performs network downloads to resolve this error.
	ErrRuntimeNotInstalled = errors.New("extensions: node runtime not installed")

	// ErrRuntimeIncompatible reports a local Node binary below the minimum version.
	ErrRuntimeIncompatible = errors.New("extensions: incompatible node runtime version")

	// ErrChecksumMismatch reports a SHA-256 mismatch when verifying a runtime archive.
	ErrChecksumMismatch = errors.New("extensions: sha256 checksum mismatch")

	// ErrInvalidRuntimeArchive reports a malformed or unsafe runtime archive.
	ErrInvalidRuntimeArchive = errors.New("extensions: invalid runtime archive")

	// ErrCapabilityDenied reports a plugin RPC call for an undeclared capability.
	ErrCapabilityDenied = errors.New("extensions: capability denied")

	// ErrHostClosed reports operations against a shut-down extension host.
	ErrHostClosed = errors.New("extensions: host is closed")

	// ErrConcurrentLimitExceeded reports that a plugin exceeded concurrentRequests.
	ErrConcurrentLimitExceeded = errors.New("extensions: concurrent request limit exceeded")

	// ErrQueueLimitExceeded reports that an RPC payload exceeded queueBytes.
	ErrQueueLimitExceeded = errors.New("extensions: queue byte limit exceeded")
)
