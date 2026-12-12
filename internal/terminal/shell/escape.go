package shell

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

// ErrContainsNUL is returned when a shell argument or path contains a NUL byte.
var ErrContainsNUL = errors.New("shell: value contains NUL byte")

// EscapeSingleQuotedPOSIX escapes s for inclusion inside POSIX/Bash/Zsh single
// quotes ('...'). It rejects NUL bytes because POSIX shells cannot pass NUL.
func EscapeSingleQuotedPOSIX(s string) (string, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return "", ErrContainsNUL
	}
	return strings.ReplaceAll(s, "'", `'\''`), nil
}

// QuotePOSIX returns s wrapped in single quotes with internal single quotes
// safely escaped for sh, bash, and zsh.
func QuotePOSIX(s string) (string, error) {
	escaped, err := EscapeSingleQuotedPOSIX(s)
	if err != nil {
		return "", err
	}
	return "'" + escaped + "'", nil
}

// EscapeSingleQuotedFish escapes s for inclusion inside Fish single quotes.
// Unlike POSIX sh, Fish interprets \' and \\ inside single-quoted literals.
func EscapeSingleQuotedFish(s string) (string, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return "", ErrContainsNUL
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "'", `\'`)
	return s, nil
}

// QuoteFish returns s safely single-quoted for Fish shell.
func QuoteFish(s string) (string, error) {
	escaped, err := EscapeSingleQuotedFish(s)
	if err != nil {
		return "", err
	}
	return "'" + escaped + "'", nil
}

// EscapeSingleQuotedPowerShell escapes s for inclusion inside PowerShell single
// quotes by doubling each single quote.
func EscapeSingleQuotedPowerShell(s string) (string, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return "", ErrContainsNUL
	}
	return strings.ReplaceAll(s, "'", "''"), nil
}

// QuotePowerShell returns s safely single-quoted for PowerShell 5.1 and pwsh.
func QuotePowerShell(s string) (string, error) {
	escaped, err := EscapeSingleQuotedPowerShell(s)
	if err != nil {
		return "", err
	}
	return "'" + escaped + "'", nil
}

// ConvertWindowsPathToWSL converts a Windows path (drive, extended-length, or
// WSL UNC path) into its WSL Linux path representation. Already-POSIX paths are
// returned unchanged.
func ConvertWindowsPathToWSL(input string) string {
	if input == "" {
		return ""
	}
	p := input
	if strings.HasPrefix(p, `\\?\UNC\`) || strings.HasPrefix(p, `\\?\unc\`) {
		p = `\\` + p[len(`\\?\UNC\`):]
	} else if strings.HasPrefix(p, `\\?\`) {
		p = p[len(`\\?\`):]
	}

	// Unwrap WSL UNC prefixes (\\wsl$\<distro>\... or \\wsl.localhost\<distro>\...).
	if linuxPath, ok := unwrapWSLUNCPath(p); ok {
		return linuxPath
	}

	// Windows drive path: C:\foo, C:/foo, C:\, C:
	if len(p) >= 2 && isASCIILetter(p[0]) && p[1] == ':' &&
		(len(p) == 2 || p[2] == '\\' || p[2] == '/') {
		drive := strings.ToLower(p[:1])
		rest := ""
		if len(p) > 2 {
			rest = strings.TrimLeft(strings.ReplaceAll(p[2:], `\`, "/"), "/")
		}
		if rest == "" {
			return "/mnt/" + drive
		}
		return "/mnt/" + drive + "/" + rest
	}

	if strings.HasPrefix(p, "/") {
		return p
	}
	return strings.ReplaceAll(p, `\`, "/")
}

func unwrapWSLUNCPath(p string) (string, bool) {
	slash := strings.ReplaceAll(p, `\`, "/")
	lower := strings.ToLower(slash)
	var rest string
	switch {
	case strings.HasPrefix(lower, "//wsl$/"):
		rest = slash[len("//wsl$/"):]
	case strings.HasPrefix(lower, "//wsl.localhost/"):
		rest = slash[len("//wsl.localhost/"):]
	default:
		return "", false
	}
	if rest == "" {
		return "", false
	}
	idx := strings.IndexByte(rest, '/')
	if idx < 0 {
		return "/", true
	}
	tail := strings.TrimRight(rest[idx:], "/")
	if tail == "" {
		return "/", true
	}
	return path.Clean(tail), true
}

// EncodeOSC7URI builds a standard RFC 3986 file:// URI for OSC 7 emission.
func EncodeOSC7URI(host, dir string) string {
	if host == "" {
		host = "localhost"
	}
	if dir == "" {
		dir = "/"
	}
	normalized := strings.ReplaceAll(dir, `\`, "/")
	if !strings.HasPrefix(normalized, "/") {
		normalized = "/" + normalized
	}
	return "file://" + percentEncodeHost(host) + percentEncodeURIPath(normalized)
}

func percentEncodeHost(host string) string {
	var b strings.Builder
	b.Grow(len(host))
	for i := 0; i < len(host); i++ {
		c := host[i]
		if isUnreservedURIByte(c) || c == ':' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func percentEncodeURIPath(p string) string {
	var b strings.Builder
	b.Grow(len(p))
	for i := 0; i < len(p); i++ {
		c := p[i]
		if isUnreservedURIByte(c) || c == '/' || c == ':' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func isUnreservedURIByte(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9') ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// NormalizeOSC7Path parses an OSC 7 file:// URI, percent-decodes host and path,
// and normalizes Windows drive/UNC paths vs WSL/POSIX Linux paths.
func NormalizeOSC7Path(rawURI string, hostTarget terminal.HostTarget) (host, cleanPath string, ok bool) {
	if len(rawURI) < len("file:") {
		return "", "", false
	}
	if !strings.EqualFold(rawURI[:5], "file:") {
		return "", "", false
	}

	rest := rawURI[5:]
	var rawHost, rawPath string
	if strings.HasPrefix(rest, "//") {
		afterSlashes := rest[2:]
		if strings.HasPrefix(afterSlashes, "//") {
			// UNC URI form: file:////server/share/path
			rawHost = ""
			rawPath = afterSlashes
		} else {
			slashIdx := strings.IndexByte(afterSlashes, '/')
			if slashIdx < 0 {
				return "", "", false
			}
			rawHost = afterSlashes[:slashIdx]
			rawPath = afterSlashes[slashIdx:]
		}
	} else if strings.HasPrefix(rest, "/") {
		rawHost = ""
		rawPath = rest
	} else {
		return "", "", false
	}

	decodedHost := percentDecodeURI(rawHost)
	decodedPath := percentDecodeURI(rawPath)
	if decodedPath == "" || strings.IndexByte(decodedPath, 0) >= 0 || strings.IndexByte(decodedHost, 0) >= 0 {
		return "", "", false
	}

	return decodedHost, normalizeDecodedOSC7Path(decodedPath, hostTarget), true
}

func normalizeDecodedOSC7Path(decoded string, hostTarget terminal.HostTarget) string {
	// Collapse backslashes for uniform inspection before target-specific output.
	slashPath := strings.ReplaceAll(decoded, `\`, "/")

	if hostTarget == terminal.HostWSL {
		if linuxPath, ok := unwrapWSLUNCPath(slashPath); ok {
			return linuxPath
		}
		if isURIDrivePath(slashPath) {
			return ConvertWindowsPathToWSL(slashPath[1:])
		}
		if isBareDrivePath(slashPath) {
			return ConvertWindowsPathToWSL(slashPath)
		}
		return cleanPOSIXPath(slashPath)
	}

	// Windows drive path encoded in URI: /C:/Users/foo or /c:/ or /C:
	if isURIDrivePath(slashPath) {
		return formatWindowsDrivePath(slashPath[1:])
	}
	if isBareDrivePath(slashPath) {
		return formatWindowsDrivePath(slashPath)
	}

	// Windows UNC path: //server/share/dir
	if strings.HasPrefix(slashPath, "//") && len(slashPath) > 2 && slashPath[2] != '/' {
		trimmed := strings.TrimRight(slashPath[2:], "/")
		parts := strings.Split(trimmed, "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return `\\` + strings.Join(parts, `\`)
		}
	}

	return cleanPOSIXPath(slashPath)
}

func isURIDrivePath(p string) bool {
	return len(p) >= 3 && p[0] == '/' && isASCIILetter(p[1]) && p[2] == ':' &&
		(len(p) == 3 || p[3] == '/')
}

func isBareDrivePath(p string) bool {
	return len(p) >= 2 && isASCIILetter(p[0]) && p[1] == ':' &&
		(len(p) == 2 || p[2] == '/')
}

func formatWindowsDrivePath(drivePath string) string {
	drive := strings.ToUpper(drivePath[:1])
	rest := ""
	if len(drivePath) > 2 {
		rest = drivePath[2:]
	}
	cleaned := path.Clean("/" + rest)
	if cleaned == "/" {
		return drive + `:\`
	}
	return drive + ":" + strings.ReplaceAll(cleaned, "/", `\`)
}

func cleanPOSIXPath(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

func percentDecodeURI(s string) string {
	if strings.IndexByte(s, '%') < 0 {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := unhex(s[i+1])
			lo, ok2 := unhex(s[i+2])
			if ok1 && ok2 {
				out = append(out, hi<<4|lo)
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return string(out)
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}
