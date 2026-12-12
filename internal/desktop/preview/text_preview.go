package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf8"

	"github.com/egoist/mygo/ui/editor"
)

const (
	// DefaultMaxTextPreviewBytes caps text loaded into the preview editor at
	// 4 MiB so oversized logs/dumps degrade to read-only truncated mode without OOMing UI.
	DefaultMaxTextPreviewBytes int64 = 4 << 20

	binaryProbeBytes = 8 << 10
)

// ErrBinaryFile indicates a non-text file containing NUL bytes in its header probe.
var ErrBinaryFile = errors.New("preview: binary file cannot be shown in text editor")

// TextLoadResult captures the bounded text payload and degradation metadata.
type TextLoadResult struct {
	Content        string
	TotalBytes     int64
	DisplayedBytes int64
	Truncated      bool
	ReadOnly       bool
	Language       *editor.Language
}

// LoadBoundedText reads at most maxBytes from r (never reading an entire large
// stream into memory), rejects binary files with NUL bytes, and degrades files
// larger than maxBytes into read-only truncated UTF-8 previews.
func LoadBoundedText(
	ctx context.Context,
	r io.Reader,
	knownTotal int64,
	maxBytes int64,
	filePath string,
) (TextLoadResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return TextLoadResult{}, err
		}
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxTextPreviewBytes
	}

	limited := io.LimitReader(r, maxBytes+1)
	buf, err := io.ReadAll(limited)
	if err != nil {
		return TextLoadResult{}, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return TextLoadResult{}, err
		}
	}

	probeLen := min(len(buf), binaryProbeBytes)
	if bytes.IndexByte(buf[:probeLen], 0) >= 0 {
		return TextLoadResult{}, ErrBinaryFile
	}

	truncated := int64(len(buf)) > maxBytes || (knownTotal > maxBytes)
	total := knownTotal
	if int64(len(buf)) > total {
		total = int64(len(buf))
	}

	if int64(len(buf)) > maxBytes {
		buf = trimUTF8Boundary(buf[:maxBytes])
	}

	var lang *editor.Language
	if !truncated {
		lang = editor.LanguageFor(filePath)
	}

	return TextLoadResult{
		Content:        string(buf),
		TotalBytes:     total,
		DisplayedBytes: int64(len(buf)),
		Truncated:      truncated,
		ReadOnly:       true,
		Language:       lang,
	}, nil
}

// LoadBoundedTextFile opens nativePath and reads a bounded UTF-8 text preview.
func LoadBoundedTextFile(
	ctx context.Context,
	nativePath string,
	maxBytes int64,
) (TextLoadResult, error) {
	f, err := os.Open(nativePath)
	if err != nil {
		return TextLoadResult{}, err
	}
	defer f.Close()

	var total int64
	if info, statErr := f.Stat(); statErr == nil {
		if info.IsDir() {
			return TextLoadResult{}, fmt.Errorf("preview: %q is a directory", nativePath)
		}
		total = info.Size()
	}
	return LoadBoundedText(ctx, f, total, maxBytes, nativePath)
}

func trimUTF8Boundary(b []byte) []byte {
	if len(b) == 0 || utf8.Valid(b) {
		return b
	}
	// Back off at most 3 bytes if slicing at maxBytes split a multi-byte UTF-8 rune.
	limit := min(3, len(b))
	for i := 1; i <= limit; i++ {
		if utf8.Valid(b[:len(b)-i]) {
			return b[:len(b)-i]
		}
	}
	return b
}
