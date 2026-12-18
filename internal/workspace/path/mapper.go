// Package path implements host-scoped path normalization, WSL UNC mapping,
// clipboard formatting, and repository boundary containment without file system access.
package path

import (
	"errors"
	"fmt"
	"path"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

// Path validation and containment errors.
var (
	ErrOutsideRoot = errors.New("workspace/path: path escapes repository root")
	ErrInvalidPath = errors.New("workspace/path: invalid path")
)

// WSLUNC is a decomposed Windows UNC path pointing inside a WSL distribution.
type WSLUNC struct {
	// Host is the UNC host component as parsed (e.g. "wsl.localhost" or "wsl$").
	Host string
	// Distro is the distribution name as it appeared in the path.
	Distro string
	// LinuxPath is the cleaned absolute Linux path (always starting with '/').
	LinuxPath string
}

// Mapper implements workspace.PathMapper for one host using pure string transforms.
type Mapper struct {
	host    workspace.Host
	localOS string
}

var _ workspace.PathMapper = (*Mapper)(nil)

// NewMapper constructs a Mapper for host using the current runtime.GOOS as the local OS.
func NewMapper(host workspace.Host) (*Mapper, error) {
	return NewMapperForOS(host, runtime.GOOS)
}

// NewMapperForOS constructs a Mapper for host with an explicit local OS ("windows", "linux", "darwin").
func NewMapperForOS(host workspace.Host, localOS string) (*Mapper, error) {
	if err := host.Validate(); err != nil {
		return nil, err
	}
	if localOS == "" {
		localOS = runtime.GOOS
	}
	return &Mapper{host: host, localOS: localOS}, nil
}

// Host returns the mapper's host identity.
func (m *Mapper) Host() workspace.Host { return m.host }

func (m *Mapper) isWindowsLocal() bool {
	return m.host.Kind == workspace.HostLocal && strings.EqualFold(m.localOS, "windows")
}

// ToNative returns a path the GUI process can open on the local host.
func (m *Mapper) ToNative(p string) (string, error) {
	if hasNUL(p) {
		return "", fmt.Errorf("%w: contains NUL byte", ErrInvalidPath)
	}
	kind := workspace.ClassifyPath(p)
	if kind == workspace.PathOther {
		return p, nil
	}

	switch m.host.Kind {
	case workspace.HostLocal:
		if IsWSLUNC(p) {
			return "", fmt.Errorf("%w: wsl path on local host", workspace.ErrForeignPath)
		}
		if m.isWindowsLocal() {
			if kind == workspace.PathLinux {
				return "", fmt.Errorf("%w: linux path on windows local host", workspace.ErrForeignPath)
			}
			return p, nil
		}
		if kind != workspace.PathLinux {
			return "", fmt.Errorf("%w: windows path on unix local host", workspace.ErrForeignPath)
		}
		return p, nil

	case workspace.HostWSL:
		linuxPath, err := m.ToLinux(p)
		if err != nil {
			return "", err
		}
		return formatWSLNative(m.host.Distro, linuxPath), nil

	case workspace.HostRemote:
		return "", fmt.Errorf("%w: remote paths cannot be opened natively", workspace.ErrForeignPath)
	}
	return "", workspace.ErrInvalidHost
}

// ToLinux returns the cleaned absolute Linux path inside the host.
// Local hosts always return workspace.ErrForeignPath.
func (m *Mapper) ToLinux(p string) (string, error) {
	if hasNUL(p) {
		return "", fmt.Errorf("%w: contains NUL byte", ErrInvalidPath)
	}
	if m.host.Kind == workspace.HostLocal {
		return "", fmt.Errorf("%w: local host has no linux domain", workspace.ErrForeignPath)
	}

	kind := workspace.ClassifyPath(p)
	switch kind {
	case workspace.PathLinux:
		return cleanLinuxPath(p), nil

	case workspace.PathWindowsUNC, workspace.PathWindowsExtendedUNC:
		if m.host.Kind == workspace.HostWSL {
			u, ok := ParseWSLUNC(p)
			if !ok {
				return "", fmt.Errorf("%w: non-wsl unc path %q", workspace.ErrForeignPath, p)
			}
			if !strings.EqualFold(u.Distro, m.host.Distro) {
				return "", fmt.Errorf(
					"%w: distro %q does not match %q",
					workspace.ErrForeignPath, u.Distro, m.host.Distro,
				)
			}
			return u.LinuxPath, nil
		}
		return "", fmt.Errorf("%w: windows path on remote host", workspace.ErrForeignPath)

	case workspace.PathWindowsNative:
		return "", fmt.Errorf("%w: windows drive path on %s host", workspace.ErrForeignPath, m.host.Kind)

	default:
		return "", fmt.Errorf("%w: not an absolute path: %q", ErrInvalidPath, p)
	}
}

// ClipboardForm returns the text placed on the clipboard by "Copy Path".
// On WSL hosts every absolute path belonging to the distro becomes a Linux absolute
// path; file:// URIs and repository-relative paths (PathOther) are left untouched.
// Local hosts return p unchanged.
func (m *Mapper) ClipboardForm(p string) string {
	if m.host.Kind == workspace.HostLocal {
		return p
	}
	if workspace.ClassifyPath(p) == workspace.PathOther {
		return p
	}
	linuxPath, err := m.ToLinux(p)
	if err != nil {
		return p
	}
	return linuxPath
}

// Normalize returns the canonical absolute path representation in the host's domain.
func (m *Mapper) Normalize(p string) (string, error) {
	if hasNUL(p) {
		return "", fmt.Errorf("%w: contains NUL byte", ErrInvalidPath)
	}
	switch m.host.Kind {
	case workspace.HostWSL, workspace.HostRemote:
		return m.ToLinux(p)
	case workspace.HostLocal:
		if IsWSLUNC(p) {
			return "", fmt.Errorf("%w: wsl path on local host", workspace.ErrForeignPath)
		}
		if m.isWindowsLocal() {
			norm, err := normalizeWindowsPath(p)
			if err != nil {
				return "", err
			}
			if IsWSLUNC(norm) {
				return "", fmt.Errorf("%w: wsl path on local host", workspace.ErrForeignPath)
			}
			return norm, nil
		}
		if workspace.ClassifyPath(p) != workspace.PathLinux {
			return "", fmt.Errorf("%w: expected absolute unix path: %q", workspace.ErrForeignPath, p)
		}
		return cleanLinuxPath(p), nil
	}
	return "", workspace.ErrInvalidHost
}

// SamePath reports whether a and b refer to the same path in the mapper's host domain.
// Comparison is case-insensitive on Windows Local and case-sensitive on WSL/Linux/Remote.
func (m *Mapper) SamePath(a, b string) bool {
	na, err := m.Normalize(a)
	if err != nil {
		return false
	}
	nb, err := m.Normalize(b)
	if err != nil {
		return false
	}
	if m.isWindowsLocal() {
		return strings.EqualFold(na, nb)
	}
	return na == nb
}

// Contains reports whether target resolves inside root (including root itself)
// without escaping the root boundary or crossing hosts.
func (m *Mapper) Contains(root, target string) bool {
	_, err := m.RelWithin(root, target)
	return err == nil
}

// RelWithin checks that target lies within root and returns the clean slash-separated
// relative path ("." when target equals root). Target may be an absolute path in any
// accepted form for this host, or a relative path resolved against root.
func (m *Mapper) RelWithin(root, target string) (string, error) {
	if hasNUL(root) || hasNUL(target) {
		return "", fmt.Errorf("%w: contains NUL byte", ErrInvalidPath)
	}
	normRoot, err := m.Normalize(root)
	if err != nil {
		return "", err
	}
	if target == "" {
		return "", fmt.Errorf("%w: empty target path", ErrInvalidPath)
	}
	if isFileURI(target) {
		return "", fmt.Errorf("%w: file URI not allowed as path target", ErrInvalidPath)
	}

	kind := workspace.ClassifyPath(target)
	if kind == workspace.PathOther {
		if isDriveRelative(target) {
			return "", fmt.Errorf("%w: drive-relative path %q", ErrInvalidPath, target)
		}
		rel, err := cleanSafeRelativeAllowDot(target)
		if err != nil {
			return "", err
		}
		return rel, nil
	}

	normTarget, err := m.Normalize(target)
	if err != nil {
		return "", err
	}
	return relFromNormalized(normRoot, normTarget, m.isWindowsLocal())
}

// SafeJoin resolves a relative path under root, rejecting absolute paths, drive-relative
// paths, NUL bytes, and any traversal escaping root. Returns the normalized host path.
func (m *Mapper) SafeJoin(root, rel string) (string, error) {
	if hasNUL(root) || hasNUL(rel) {
		return "", fmt.Errorf("%w: contains NUL byte", ErrInvalidPath)
	}
	normRoot, err := m.Normalize(root)
	if err != nil {
		return "", err
	}
	if rel == "" || isFileURI(rel) || isDriveRelative(rel) {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, rel)
	}
	if workspace.ClassifyPath(rel) != workspace.PathOther {
		return "", fmt.Errorf("%w: expected relative path, got %q", ErrInvalidPath, rel)
	}
	cleaned, err := cleanSafeRelativeAllowDot(rel)
	if err != nil {
		return "", err
	}
	if cleaned == "." {
		return normRoot, nil
	}
	if m.isWindowsLocal() {
		winRel := strings.ReplaceAll(cleaned, "/", `\`)
		if strings.HasSuffix(normRoot, `\`) {
			return normRoot + winRel, nil
		}
		return normRoot + `\` + winRel, nil
	}
	if normRoot == "/" {
		return "/" + cleaned, nil
	}
	return normRoot + "/" + cleaned, nil
}

// ValidateRelPath validates a repository-relative file path (only normal path components,
// non-empty, slash-separated, no traversal, no drive letters, no NUL bytes).
func ValidateRelPath(rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("%w: empty relative path", ErrInvalidPath)
	}
	if hasNUL(rel) || isFileURI(rel) || isDriveRelative(rel) {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, rel)
	}
	if workspace.ClassifyPath(rel) != workspace.PathOther {
		return "", fmt.Errorf("%w: absolute path %q", ErrInvalidPath, rel)
	}
	if strings.HasPrefix(rel, `\`) || strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("%w: leading separator in %q", ErrInvalidPath, rel)
	}
	cleaned, err := cleanSafeRelativeStrict(rel)
	if err != nil {
		return "", err
	}
	return cleaned, nil
}

// ParseWSLUNC parses standard and extended Windows WSL UNC paths:
//   - \\wsl.localhost\<distro>\...
//   - \\wsl$\<distro>\...
//   - //wsl.localhost/<distro>/...
//   - //wsl$/<distro>/...
//   - \\?\UNC\wsl.localhost\<distro>\...
//   - \\?\UNC\wsl$\<distro>\...
func ParseWSLUNC(p string) (WSLUNC, bool) {
	if hasNUL(p) {
		return WSLUNC{}, false
	}
	host, share, rest, ok := parseUNCComponents(p)
	if !ok || !isWSLHost(host) || share == "" {
		return WSLUNC{}, false
	}
	linuxPath := "/"
	if rest != "" {
		linuxPath = cleanLinuxPath("/" + rest)
	}
	return WSLUNC{
		Host:      host,
		Distro:    share,
		LinuxPath: linuxPath,
	}, true
}

// IsWSLUNC reports whether p is a Windows UNC or extended-length device path
// targeting the WSL filesystem bridge (\\wsl$\ or \\wsl.localhost\).
func IsWSLUNC(p string) bool {
	if p == "" || hasNUL(p) {
		return false
	}
	body, ok := unwrapUNCBody(p)
	if !ok {
		return false
	}
	slashBody := strings.ReplaceAll(body, `\`, "/")
	host := slashBody
	if i := strings.IndexByte(slashBody, '/'); i >= 0 {
		host = slashBody[:i]
	}
	return isWSLHost(host)
}

func isWSLHost(host string) bool {
	return strings.EqualFold(host, "wsl.localhost") || strings.EqualFold(host, "wsl$")
}

func isWSLHostPrefix(s string) bool {
	for _, h := range [...]string{"wsl.localhost", "wsl$"} {
		if len(s) >= len(h) && strings.EqualFold(s[:len(h)], h) && (len(s) == len(h) || isSlash(s[len(h)])) {
			return true
		}
	}
	return false
}

func unwrapUNCBody(p string) (string, bool) {
	switch {
	case hasExtendedPrefix(p):
		after := p[4:]
		if len(after) >= 4 && strings.EqualFold(after[:3], "UNC") && isSlash(after[3]) {
			return after[4:], true
		}
		if isWSLHostPrefix(after) {
			return after, true
		}
		return "", false
	case len(p) >= 2 && isSlash(p[0]) && isSlash(p[1]):
		if len(p) > 2 && isSlash(p[2]) {
			return "", false
		}
		return p[2:], true
	default:
		return "", false
	}
}

func parseUNCComponents(p string) (host, share, rest string, ok bool) {
	body, ok := unwrapUNCBody(p)
	if !ok {
		return "", "", "", false
	}

	slashBody := strings.ReplaceAll(body, `\`, "/")
	i := strings.IndexByte(slashBody, '/')
	if i <= 0 {
		return "", "", "", false
	}
	host = slashBody[:i]
	afterHost := slashBody[i+1:]
	if afterHost == "" {
		return "", "", "", false
	}
	j := strings.IndexByte(afterHost, '/')
	if j < 0 {
		return host, afterHost, "", true
	}
	share = afterHost[:j]
	if share == "" {
		return "", "", "", false
	}
	rest = afterHost[j+1:]
	return host, share, rest, true
}

func normalizeWindowsPath(p string) (string, error) {
	kind := workspace.ClassifyPath(p)
	switch kind {
	case workspace.PathWindowsExtendedUNC:
		if host, share, rest, ok := parseUNCComponents(p); ok {
			return formatNormalizedUNC(host, share, rest), nil
		}
		after := p[4:]
		if isDrivePrefix(after) {
			return formatNormalizedDrive(after), nil
		}
		return "", fmt.Errorf("%w: unsupported extended path %q", ErrInvalidPath, p)

	case workspace.PathWindowsUNC:
		host, share, rest, ok := parseUNCComponents(p)
		if !ok {
			return "", fmt.Errorf("%w: malformed unc path %q", ErrInvalidPath, p)
		}
		return formatNormalizedUNC(host, share, rest), nil

	case workspace.PathWindowsNative:
		return formatNormalizedDrive(p), nil

	default:
		return "", fmt.Errorf("%w: not an absolute windows path %q", workspace.ErrForeignPath, p)
	}
}

func formatNormalizedDrive(p string) string {
	drive := strings.ToUpper(p[:1])
	rest := ""
	if len(p) > 2 {
		rest = strings.ReplaceAll(p[2:], `\`, "/")
	}
	cleaned := cleanLinuxPath("/" + rest)
	if cleaned == "/" {
		return drive + `:\`
	}
	return drive + ":" + strings.ReplaceAll(cleaned, "/", `\`)
}

func formatNormalizedUNC(host, share, rest string) string {
	base := `\\` + host + `\` + share
	if rest == "" {
		return base
	}
	cleaned := cleanLinuxPath("/" + rest)
	if cleaned == "/" {
		return base
	}
	return base + strings.ReplaceAll(cleaned, "/", `\`)
}

func formatWSLNative(distro, linuxPath string) string {
	cleaned := cleanLinuxPath(linuxPath)
	if cleaned == "/" {
		return `\\wsl.localhost\` + distro + `\`
	}
	return `\\wsl.localhost\` + distro + strings.ReplaceAll(cleaned, "/", `\`)
}

func relFromNormalized(normRoot, normTarget string, winCaseInsensitive bool) (string, error) {
	if winCaseInsensitive {
		rootPrefix, rootParts, ok := splitWindowsNormalized(normRoot)
		if !ok {
			return "", fmt.Errorf("%w: %q", ErrInvalidPath, normRoot)
		}
		targetPrefix, targetParts, ok := splitWindowsNormalized(normTarget)
		if !ok {
			return "", fmt.Errorf("%w: %q", ErrInvalidPath, normTarget)
		}
		if !strings.EqualFold(rootPrefix, targetPrefix) {
			return "", fmt.Errorf("%w: %q outside %q", ErrOutsideRoot, normTarget, normRoot)
		}
		if len(targetParts) < len(rootParts) {
			return "", fmt.Errorf("%w: %q outside %q", ErrOutsideRoot, normTarget, normRoot)
		}
		for i := range rootParts {
			if !strings.EqualFold(rootParts[i], targetParts[i]) {
				return "", fmt.Errorf("%w: %q outside %q", ErrOutsideRoot, normTarget, normRoot)
			}
		}
		rem := targetParts[len(rootParts):]
		if len(rem) == 0 {
			return ".", nil
		}
		return strings.Join(rem, "/"), nil
	}

	if normRoot == normTarget {
		return ".", nil
	}
	if normRoot == "/" {
		return strings.TrimPrefix(normTarget, "/"), nil
	}
	prefix := normRoot + "/"
	if !strings.HasPrefix(normTarget, prefix) {
		return "", fmt.Errorf("%w: %q outside %q", ErrOutsideRoot, normTarget, normRoot)
	}
	return strings.TrimPrefix(normTarget, prefix), nil
}

func splitWindowsNormalized(p string) (prefix string, parts []string, ok bool) {
	if len(p) >= 3 && isASCIILetter(p[0]) && p[1] == ':' && p[2] == '\\' {
		prefix = p[:2]
		rest := strings.TrimPrefix(p[3:], `\`)
		if rest == "" {
			return prefix, nil, true
		}
		return prefix, strings.Split(rest, `\`), true
	}
	if strings.HasPrefix(p, `\\`) {
		host, share, rest, parsed := parseUNCComponents(p)
		if !parsed {
			return "", nil, false
		}
		prefix = `\\` + host + `\` + share
		if rest == "" {
			return prefix, nil, true
		}
		return prefix, strings.Split(rest, "/"), true
	}
	return "", nil, false
}

func cleanSafeRelativeAllowDot(rel string) (string, error) {
	if strings.HasPrefix(rel, `\`) || strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("%w: leading separator in %q", ErrInvalidPath, rel)
	}
	norm := strings.ReplaceAll(rel, `\`, "/")
	rawParts := strings.Split(norm, "/")
	stack := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(stack) == 0 {
				return "", fmt.Errorf("%w: %q", ErrOutsideRoot, rel)
			}
			stack = stack[:len(stack)-1]
		default:
			stack = append(stack, seg)
		}
	}
	if len(stack) == 0 {
		return ".", nil
	}
	return strings.Join(stack, "/"), nil
}

func cleanSafeRelativeStrict(rel string) (string, error) {
	norm := strings.ReplaceAll(rel, `\`, "/")
	rawParts := strings.Split(norm, "/")
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		switch seg {
		case "":
			return "", fmt.Errorf("%w: empty path segment in %q", ErrInvalidPath, rel)
		case ".":
			return "", fmt.Errorf("%w: non-normal '.' segment in %q", ErrInvalidPath, rel)
		case "..":
			return "", fmt.Errorf("%w: traversal segment in %q", ErrOutsideRoot, rel)
		default:
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("%w: empty relative path", ErrInvalidPath)
	}
	return strings.Join(parts, "/"), nil
}

func cleanLinuxPath(p string) string {
	cleaned := path.Clean(p)
	if !strings.HasPrefix(cleaned, "/") {
		return "/" + cleaned
	}
	return cleaned
}

func hasExtendedPrefix(p string) bool {
	return len(p) >= 4 && isSlash(p[0]) && isSlash(p[1]) && (p[2] == '?' || p[2] == '.') && isSlash(p[3])
}

func isSlash(b byte) bool {
	return b == '\\' || b == '/'
}

func isDrivePrefix(p string) bool {
	if len(p) < 2 || !isASCIILetter(p[0]) || p[1] != ':' {
		return false
	}
	return len(p) == 2 || p[2] == '\\' || p[2] == '/'
}

func isDriveRelative(p string) bool {
	return len(p) >= 2 && isASCIILetter(p[0]) && p[1] == ':' && (len(p) == 2 || (p[2] != '\\' && p[2] != '/'))
}

func isFileURI(p string) bool {
	return len(p) >= 7 && strings.EqualFold(p[:7], "file://")
}

func hasNUL(p string) bool {
	return strings.IndexByte(p, 0) >= 0
}

func isASCIILetter(b byte) bool {
	return (b|0x20) >= 'a' && (b|0x20) <= 'z'
}
