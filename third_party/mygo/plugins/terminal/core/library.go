// Package core provides the headless terminal engine (ADR-005): PTY
// management, libghostty-vt emulation, bounded priority/query input queues,
// event-driven ordered Mirror framing, and diagnostic counters with zero GUI,
// windowing, or WebView dependencies.
package core

import (
	"errors"
	"fmt"
	"runtime"
	"sync"

	"github.com/egoist/mygo/plugins/terminal/internal/library"
	"github.com/egoist/mygo/plugins/terminal/internal/vt"
)

var (
	// ErrLibraryNotFound indicates libghostty-vt could not be located locally.
	ErrLibraryNotFound = library.ErrNotFound
	// ErrLibraryNotLoaded indicates an operation requires Load to succeed first.
	ErrLibraryNotLoaded = errors.New("terminal/core: libghostty-vt is not loaded")
	// ErrUnsupportedPlatform indicates libghostty-vt is unsupported on GOOS/GOARCH.
	ErrUnsupportedPlatform = errors.New("terminal/core: platform unsupported by libghostty-vt")
)

// LoadOptions configures local discovery of libghostty-vt without GUI lookups
// or automatic network downloads.
type LoadOptions struct {
	// ExplicitPath overrides all other discovery paths when non-empty.
	ExplicitPath string
	// EnvVar overrides the default MYGO_GHOSTTY_VT environment variable name.
	EnvVar string
	// ResourceDirs lists trusted absolute directories checked before the
	// executable directory.
	ResourceDirs []string
	// SkipCache disables looking in <UserCacheDir>/mygo/natives/<sha256>/.
	SkipCache bool
	// Manifest optionally provides the mygo-plugin.json manifest bytes.
	Manifest []byte
}

var libState struct {
	mu   sync.Mutex
	path string
}

// Supported reports whether libghostty-vt supports the current OS/architecture.
func Supported() bool { return vt.Supported }

// Loaded reports whether libghostty-vt has been successfully loaded into this
// process.
func Loaded() bool { return vt.Loaded() }

// LoadedPath returns the shared library path loaded by Load, or "" if loaded
// outside core or not yet loaded.
func LoadedPath() string {
	libState.mu.Lock()
	defer libState.mu.Unlock()
	return libState.path
}

// FindLibrary resolves the local path to libghostty-vt using opts without
// searching cwd implicitly or downloading over the network.
func FindLibrary(opts LoadOptions) (string, error) {
	if !vt.Supported {
		return "", fmt.Errorf("%w: %s/%s", ErrUnsupportedPlatform, runtime.GOOS, runtime.GOARCH)
	}
	return library.FindWithOptions(opts.Manifest, library.FindOptions{
		ExplicitPath: opts.ExplicitPath,
		EnvVar:       opts.EnvVar,
		ResourceDirs: opts.ResourceDirs,
		SkipCache:    opts.SkipCache,
	})
}

// Load locates and loads libghostty-vt into the process. Once loaded, later
// calls return nil. If libghostty-vt cannot be found locally, Load returns an
// actionable error wrapping ErrLibraryNotFound (never auto-downloading).
func Load(opts LoadOptions) error {
	if !vt.Supported {
		return fmt.Errorf("%w: %s/%s", ErrUnsupportedPlatform, runtime.GOOS, runtime.GOARCH)
	}
	if vt.Loaded() {
		return nil
	}
	libState.mu.Lock()
	defer libState.mu.Unlock()
	if vt.Loaded() {
		return nil
	}
	path, err := FindLibrary(opts)
	if err != nil {
		return err
	}
	if err := vt.Load(path); err != nil {
		return fmt.Errorf("terminal/core: load libghostty-vt (%s): %w", path, err)
	}
	libState.path = path
	return nil
}
