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
	DefaultMaxTextPreviewBytes int64 = 4 << 20

	binaryProbeBytes = 8 << 10
)

var ErrBinaryFile = errors.New("preview: binary file cannot be shown in text editor")

type TextLoadResult struct {
	Content        string
	TotalBytes     int64
	DisplayedBytes int64
	Truncated      bool
	ReadOnly       bool
	Language       *editor.Language
}

// LoadBoundedText reads at most maxBytes, rejects NUL-containing binaries, and degrades oversize inputs to read-only.
func LoadBoundedText(
	ctx context.Context,
	r io.Reader,
	knownTotal int64,
	maxBytes int64,
	filePath string,
) (TextLoadResult, error) {
	if err := checkContext(ctx); err != nil {
		return TextLoadResult{}, err
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxTextPreviewBytes
	}

	buf, err := readBoundedTextBytes(r, knownTotal, maxBytes+1)
	if err != nil {
		return TextLoadResult{}, err
	}
	if err := checkContext(ctx); err != nil {
		return TextLoadResult{}, err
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

func readBoundedTextBytes(r io.Reader, knownTotal, limit int64) ([]byte, error) {
	initCap := 4096
	if knownTotal > 0 {
		want := min(knownTotal, limit)
		if want > int64(initCap) {
			initCap = int(want)
		}
	}
	var buf bytes.Buffer
	buf.Grow(initCap + bytes.MinRead)
	if _, err := io.Copy(&buf, io.LimitReader(r, limit)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func checkContext(ctx context.Context) error {
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}

func trimUTF8Boundary(b []byte) []byte {
	if len(b) == 0 || utf8.Valid(b) {
		return b
	}
	limit := min(3, len(b))
	for i := 1; i <= limit; i++ {
		if utf8.Valid(b[:len(b)-i]) {
			return b[:len(b)-i]
		}
	}
	return b
}
