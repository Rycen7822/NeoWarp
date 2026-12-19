package extensions

import "errors"

var (
	ErrInvalidManifest         = errors.New("extensions: invalid plugin manifest")
	ErrPluginNotFound          = errors.New("extensions: plugin not found")
	ErrPluginAlreadyRegistered = errors.New("extensions: plugin already registered")
	ErrPluginDisabled          = errors.New("extensions: plugin is disabled")
	ErrPluginNotActive         = errors.New("extensions: plugin is not active")
	ErrPluginCrashed           = errors.New("extensions: plugin process crashed")
	ErrInvalidStateTransition  = errors.New("extensions: invalid lifecycle state transition")
	ErrVersionPinned           = errors.New("extensions: plugin version is pinned by active VersionRef")

	// ErrRuntimeNotInstalled reports that no compatible local Node runtime is installed.
	// Activation never performs network downloads to resolve this error.
	ErrRuntimeNotInstalled = errors.New("extensions: node runtime not installed")

	ErrRuntimeIncompatible     = errors.New("extensions: incompatible node runtime version")
	ErrChecksumMismatch        = errors.New("extensions: sha256 checksum mismatch")
	ErrInvalidRuntimeArchive   = errors.New("extensions: invalid runtime archive")
	ErrCapabilityDenied        = errors.New("extensions: capability denied")
	ErrHostClosed              = errors.New("extensions: host is closed")
	ErrConcurrentLimitExceeded = errors.New("extensions: concurrent request limit exceeded")
	ErrQueueLimitExceeded      = errors.New("extensions: queue byte limit exceeded")
)
