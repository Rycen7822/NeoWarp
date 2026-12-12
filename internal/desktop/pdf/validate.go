package pdf

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

const (
	// DefaultMaxPDFBytes bounds the maximum raw PDF file size read on demand.
	DefaultMaxPDFBytes int64 = 32 << 20 // 32 MiB
	// DefaultMaxExcerptBytes bounds extracted UTF-8 text returned in one call.
	DefaultMaxExcerptBytes = 256 << 10 // 256 KiB
	// DefaultMaxStreamDecodeBytes caps a single FlateDecode stream expansion.
	DefaultMaxStreamDecodeBytes int64 = 2 << 20 // 2 MiB
	// DefaultMaxTotalDecodeBytes caps cumulative decompressed stream bytes.
	DefaultMaxTotalDecodeBytes int64 = 8 << 20 // 8 MiB
	// DefaultMaxPagesScanned caps the upper bound on PDF pages inspected.
	DefaultMaxPagesScanned = 10000
	// DefaultMaxMetadataValueRunes caps each extracted Info dictionary value.
	DefaultMaxMetadataValueRunes = 512
)

var (
	// ErrInvalidPath reports an empty, non-PDF, traversal, or out-of-root path.
	ErrInvalidPath = errors.New("pdf: invalid pdf path")
	// ErrUnsafePath reports control bytes, shell metacharacters, or unsafe URIs.
	ErrUnsafePath = errors.New("pdf: unsafe path rejected")
	// ErrNotPDF reports a file lacking a valid %PDF- header.
	ErrNotPDF = errors.New("pdf: file is not a valid PDF")
	// ErrFileTooLarge reports a PDF file exceeding MaxFileBytes.
	ErrFileTooLarge = errors.New("pdf: file exceeds maximum allowed size")
	// ErrChecksumMismatch reports a SHA-256 digest mismatch against request.
	ErrChecksumMismatch = errors.New("pdf: sha256 checksum mismatch")
	// ErrServiceClosed reports an operation attempted after Service.Close.
	ErrServiceClosed = errors.New("pdf: service is closed")
	// ErrExplicitActionRequired reports an attempted handoff without user action.
	ErrExplicitActionRequired = errors.New("pdf: system reader handoff requires explicit user action")
	// ErrInvalidPageRange reports an out-of-bounds or inverted page range.
	ErrInvalidPageRange = errors.New("pdf: invalid page range")
)

// Limits bounds PDF file reads, decompression, metadata, and excerpt output.
type Limits struct {
	MaxFileBytes         int64
	MaxExcerptBytes      int
	MaxStreamDecodeBytes int64
	MaxTotalDecodeBytes  int64
	MaxPagesScanned      int
}

// DefaultLimits returns conservative resource limits for bounded PDF inspection.
func DefaultLimits() Limits {
	return Limits{
		MaxFileBytes:         DefaultMaxPDFBytes,
		MaxExcerptBytes:      DefaultMaxExcerptBytes,
		MaxStreamDecodeBytes: DefaultMaxStreamDecodeBytes,
		MaxTotalDecodeBytes:  DefaultMaxTotalDecodeBytes,
		MaxPagesScanned:      DefaultMaxPagesScanned,
	}
}

func resolveLimits(l Limits) Limits {
	def := DefaultLimits()
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = def.MaxFileBytes
	}
	if l.MaxExcerptBytes <= 0 {
		l.MaxExcerptBytes = def.MaxExcerptBytes
	}
	if l.MaxStreamDecodeBytes <= 0 {
		l.MaxStreamDecodeBytes = def.MaxStreamDecodeBytes
	}
	if l.MaxTotalDecodeBytes <= 0 {
		l.MaxTotalDecodeBytes = def.MaxTotalDecodeBytes
	}
	if l.MaxPagesScanned <= 0 {
		l.MaxPagesScanned = def.MaxPagesScanned
	}
	return l
}

// ValidatePDFPath validates that rawPath is a safe .pdf filesystem path free of
// control bytes, shell metacharacters, URI schemes, Windows ADS colons, leading
// flags, traversal, and disallowed remote UNC shares.
func ValidatePDFPath(rawPath string) error {
	// Check raw input BEFORE trimming so trailing/leading control bytes (e.g.
	// "/tmp/paper.pdf\n") cannot bypass validation and leak into SystemOpenSpec.
	for i := 0; i < len(rawPath); i++ {
		b := rawPath[i]
		if b < 0x20 || b == 0x7f {
			return fmt.Errorf("%w: control byte 0x%02x in path", ErrUnsafePath, b)
		}
	}
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return fmt.Errorf("%w: empty path", ErrInvalidPath)
	}
	if strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("%w: path must not start with '-'", ErrUnsafePath)
	}
	for i := 0; i < len(trimmed); i++ {
		b := trimmed[i]
		switch b {
		case ';', '|', '&', '`', '<', '>':
			return fmt.Errorf("%w: forbidden shell metacharacter %q", ErrUnsafePath, b)
		}
	}
	if strings.Contains(trimmed, "$(") || strings.Contains(trimmed, "${") {
		return fmt.Errorf("%w: forbidden shell expansion sequence", ErrUnsafePath)
	}
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "%0a") ||
		strings.Contains(lower, "%0d") ||
		strings.Contains(lower, "%00") {
		return fmt.Errorf("%w: encoded control byte in path", ErrUnsafePath)
	}
	if hasURIScheme(trimmed) {
		return fmt.Errorf("%w: URI scheme rejected in path %q", ErrUnsafePath, rawPath)
	}
	if hasNonDriveColon(trimmed) {
		return fmt.Errorf("%w: forbidden colon / alternate data stream in %q", ErrUnsafePath, rawPath)
	}

	norm := strings.ReplaceAll(trimmed, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: path traversal segment in %q", ErrInvalidPath, rawPath)
		}
	}

	if workspace.ClassifyPath(trimmed) == workspace.PathWindowsUNC {
		if !strings.HasPrefix(lower, `\\wsl$\`) &&
			!strings.HasPrefix(lower, `\\wsl.localhost\`) &&
			!strings.HasPrefix(lower, "//wsl$/") &&
			!strings.HasPrefix(lower, "//wsl.localhost/") {
			return fmt.Errorf("%w: non-WSL UNC path %q rejected", ErrUnsafePath, rawPath)
		}
	}

	if !strings.HasSuffix(lower, ".pdf") {
		return fmt.Errorf("%w: path %q must end with .pdf", ErrInvalidPath, rawPath)
	}
	return nil
}

// ResolveSafePDFPath validates rawPath, resolves it against workspaceRoot when
// provided, and enforces root containment including resolved symlinks.
func ResolveSafePDFPath(rawPath, workspaceRoot string) (string, error) {
	if err := ValidatePDFPath(rawPath); err != nil {
		return "", err
	}
	candidate := strings.TrimSpace(rawPath)
	if workspaceRoot != "" {
		absRoot, err := filepath.Abs(workspaceRoot)
		if err != nil {
			return "", fmt.Errorf("%w: resolve workspace root: %v", ErrInvalidPath, err)
		}
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(absRoot, candidate)
		}
		absCandidate, err := filepath.Abs(candidate)
		if err != nil {
			return "", fmt.Errorf("%w: resolve pdf path: %v", ErrInvalidPath, err)
		}
		if err := ensureWithinRoot(absRoot, absCandidate); err != nil {
			return "", err
		}
		if evalRoot, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
			if evalCand, cErr := filepath.EvalSymlinks(absCandidate); cErr == nil {
				if err := ensureWithinRoot(evalRoot, evalCand); err != nil {
					return "", err
				}
				return evalCand, nil
			} else if linfo, lErr := os.Lstat(absCandidate); lErr == nil && linfo.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("%w: unresolvable symlink %q rejected", ErrInvalidPath, rawPath)
			}
		}
		return absCandidate, nil
	}
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("%w: resolve pdf path: %v", ErrInvalidPath, err)
	}
	return absCandidate, nil
}

func ensureWithinRoot(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return fmt.Errorf("%w: path escapes workspace root", ErrInvalidPath)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: path %q escapes workspace root", ErrInvalidPath, target)
	}
	return nil
}

// ValidatePDFHeader checks that data starts with a valid %PDF-X.Y header.
func ValidatePDFHeader(data []byte) (string, error) {
	if len(data) < 8 || !bytes.HasPrefix(data, []byte("%PDF-")) {
		return "", fmt.Errorf("%w: missing %%PDF- header", ErrNotPDF)
	}
	lineEnd := bytes.IndexAny(data[:min(len(data), 32)], "\r\n")
	if lineEnd < 0 {
		lineEnd = min(len(data), 32)
	}
	version := strings.TrimSpace(string(data[5:lineEnd]))
	if len(version) < 3 || version[0] < '1' || version[0] > '2' || version[1] != '.' ||
		version[2] < '0' || version[2] > '9' {
		return "", fmt.Errorf("%w: invalid PDF version %q", ErrNotPDF, version)
	}
	return version[:3], nil
}

// ReadBoundedPDFFile reads a regular .pdf file under maxBytes, verifies its
// %PDF- magic header, and verifies expectedSHA256 when non-empty.
func ReadBoundedPDFFile(
	path string,
	maxBytes int64,
	expectedSHA256 string,
) (data []byte, version string, digest string, err error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxPDFBytes
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", "", err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, "", "", err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return nil, "", "", fmt.Errorf("%w: %q is not a regular file", ErrInvalidPath, path)
	}
	if info.Size() > maxBytes {
		return nil, "", "", fmt.Errorf(
			"%w: %d bytes > limit %d",
			ErrFileTooLarge, info.Size(), maxBytes,
		)
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, "", "", err
	}
	if int64(len(raw)) > maxBytes {
		return nil, "", "", fmt.Errorf("%w: exceeds limit %d", ErrFileTooLarge, maxBytes)
	}

	ver, err := ValidatePDFHeader(raw)
	if err != nil {
		return nil, "", "", err
	}

	sum := sha256.Sum256(raw)
	gotHex := hex.EncodeToString(sum[:])
	if expectedSHA256 != "" && !strings.EqualFold(expectedSHA256, gotHex) {
		return nil, "", "", fmt.Errorf(
			"%w: got %s, want %s",
			ErrChecksumMismatch, gotHex, expectedSHA256,
		)
	}
	return raw, ver, gotHex, nil
}

func hasNonDriveColon(s string) bool {
	rest := s
	if len(s) >= 3 && isASCIILetter(s[0]) && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		rest = s[2:]
	}
	return strings.ContainsRune(rest, ':')
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func hasURIScheme(s string) bool {
	colon := strings.IndexByte(s, ':')
	if colon <= 1 {
		// Index 1 is a Windows drive letter (e.g. C:\paper.pdf).
		return false
	}
	scheme := s[:colon]
	for i := 0; i < len(scheme); i++ {
		c := scheme[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isRest := isAlpha || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
		if (i == 0 && !isAlpha) || (i > 0 && !isRest) {
			return false
		}
	}
	return true
}
