// Package library locates libghostty-vt without GUI dependencies or silent
// network downloads: via an explicit path, $MYGO_GHOSTTY_VT, configured
// resource directories, next to the executable, or a pre-populated cache.
package library

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// DefaultEnvVar is the environment variable that overrides the libghostty-vt
// library path when no explicit path is supplied.
const DefaultEnvVar = "MYGO_GHOSTTY_VT"

// ErrNotFound is returned when libghostty-vt cannot be located locally.
var ErrNotFound = errors.New("terminal: libghostty-vt not found")

// FindOptions configures local discovery of libghostty-vt. Discovery never
// downloads libraries over the network and never searches the current working
// directory implicitly.
type FindOptions struct {
	// ExplicitPath, when non-empty, specifies the exact shared library file to
	// use. If it does not exist, FindWithOptions returns an error wrapping
	// ErrNotFound without falling back to other search locations.
	ExplicitPath string
	// EnvVar overrides DefaultEnvVar when non-empty.
	EnvVar string
	// ResourceDirs are additional trusted directories (such as an app bundle's
	// Resources directory) searched before the executable's directory.
	ResourceDirs []string
	// SkipCache disables looking inside <UserCacheDir>/mygo/natives/<sha256>/.
	SkipCache bool
}

var (
	regMu          sync.RWMutex
	registeredDirs []string
)

// RegisterResourceDirs registers trusted directories (for example, packaged
// app resource folders) to search before the executable directory. Callers
// outside GUI packages do not need to call this.
func RegisterResourceDirs(dirs ...string) {
	regMu.Lock()
	defer regMu.Unlock()
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if dir == "" || dir == "." {
			continue
		}
		registeredDirs = append(registeredDirs, filepath.Clean(dir))
	}
}

func snapshotRegisteredDirs() []string {
	regMu.RLock()
	defer regMu.RUnlock()
	if len(registeredDirs) == 0 {
		return nil
	}
	out := make([]string, len(registeredDirs))
	copy(out, registeredDirs)
	return out
}

// nativeLibraries is the format of mygo-plugin.json.
type nativeLibraries struct {
	Libraries []struct {
		Name  string                `json:"name"`
		Files map[string]nativeFile `json:"files"`
	} `json:"libraries"`
}

type nativeFile struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// DefaultLibraryName returns the expected platform shared-library file name
// for libghostty-vt on the given GOOS/GOARCH pair.
func DefaultLibraryName(goos, goarch string) (string, error) {
	if goarch != "amd64" && goarch != "arm64" {
		return "", fmt.Errorf("terminal: libghostty-vt has no build for %s-%s", goos, goarch)
	}
	switch goos {
	case "windows":
		return "ghostty-vt.dll", nil
	case "darwin":
		return "libghostty-vt.dylib", nil
	case "linux":
		return "libghostty-vt.so", nil
	default:
		return "", fmt.Errorf("terminal: libghostty-vt has no build for %s-%s", goos, goarch)
	}
}

// libraryFromManifest returns the build of libghostty-vt for this platform
// named by manifest, or falls back to DefaultLibraryName when manifest is empty.
func libraryFromManifest(manifest []byte) (nativeFile, error) {
	if len(manifest) == 0 {
		name, err := DefaultLibraryName(runtime.GOOS, runtime.GOARCH)
		if err != nil {
			return nativeFile{}, err
		}
		return nativeFile{Name: name}, nil
	}
	var n nativeLibraries
	if err := json.Unmarshal(manifest, &n); err != nil {
		return nativeFile{}, err
	}
	target := runtime.GOOS + "-" + runtime.GOARCH
	for _, l := range n.Libraries {
		if f, ok := l.Files[target]; ok && l.Name == "libghostty-vt" {
			return f, nil
		}
	}
	return nativeFile{}, fmt.Errorf("terminal: libghostty-vt has no build for %s", target)
}

// Find returns the local path to the libghostty-vt binary named by manifest
// for the current platform, respecting $MYGO_GHOSTTY_VT, registered resource
// directories, the executable directory, and a pre-populated user cache.
// It never downloads over the network and never searches the current working
// directory implicitly.
func Find(manifest []byte) (string, error) {
	return FindWithOptions(manifest, FindOptions{})
}

// FindWithOptions locates libghostty-vt locally using opts.
//
// Precedence:
//  1. opts.ExplicitPath (strict: fails with ErrNotFound if missing);
//  2. environment variable opts.EnvVar or $MYGO_GHOSTTY_VT (strict if set);
//  3. opts.ResourceDirs and registered resource directories;
//  4. directory containing os.Executable();
//  5. pre-populated <UserCacheDir>/mygo/natives/<sha256>/<name> (if manifest
//     supplies a SHA-256 and !opts.SkipCache).
func FindWithOptions(manifest []byte, opts FindOptions) (string, error) {
	if p := strings.TrimSpace(opts.ExplicitPath); p != "" {
		return verifyExistingFile("explicit path", p)
	}
	envName := opts.EnvVar
	if envName == "" {
		envName = DefaultEnvVar
	}
	if p := strings.TrimSpace(os.Getenv(envName)); p != "" {
		return verifyExistingFile("$"+envName, p)
	}
	f, err := libraryFromManifest(manifest)
	if err != nil {
		return "", err
	}

	var dirs []string
	seen := make(map[string]struct{})
	addDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || dir == "." {
			return
		}
		clean := filepath.Clean(dir)
		if !filepath.IsAbs(clean) {
			return
		}
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		dirs = append(dirs, clean)
	}

	for _, dir := range opts.ResourceDirs {
		addDir(dir)
	}
	for _, dir := range snapshotRegisteredDirs() {
		addDir(dir)
	}
	if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
		addDir(filepath.Dir(exe))
	}
	if !opts.SkipCache && f.SHA256 != "" {
		if cached, cacheErr := cachePath(f); cacheErr == nil {
			addDir(filepath.Dir(cached))
		}
	}

	for _, dir := range dirs {
		candidate := filepath.Join(dir, f.Name)
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate, nil
		}
	}

	return "", fmt.Errorf(
		"%w: %s not found in %v (set $%s or configure an explicit path; automatic download is disabled)",
		ErrNotFound, f.Name, dirs, envName,
	)
}

func verifyExistingFile(source, path string) (string, error) {
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		return "", fmt.Errorf("%w: %s %q: %w", ErrNotFound, source, clean, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("%w: %s %q is a directory", ErrNotFound, source, clean)
	}
	return clean, nil
}

// cachePath returns where pre-populated native libraries are stored.
func cachePath(f nativeFile) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "mygo", "natives", f.SHA256, f.Name), nil
}
