package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/webp"
)

const (
	DefaultMaxImageFileBytes    int64 = 32 << 20
	DefaultMaxImageDimension          = 8192
	DefaultMaxImageDecodedBytes int64 = 64 << 20
)

var (
	ErrImageFileTooLarge      = errors.New("preview: image file exceeds maximum size")
	ErrImageDimensionLimit    = errors.New("preview: image dimensions exceed limit")
	ErrImageMemoryLimit       = errors.New("preview: decoded image exceeds memory budget")
	ErrCorruptImage           = errors.New("preview: corrupt or invalid image")
	ErrUnsupportedImageFormat = errors.New("preview: unsupported image format")
)

type ImageLimits struct {
	MaxFileBytes    int64
	MaxWidth        int
	MaxHeight       int
	MaxDecodedBytes int64
}

func DefaultImageLimits() ImageLimits {
	return ImageLimits{
		MaxFileBytes:    DefaultMaxImageFileBytes,
		MaxWidth:        DefaultMaxImageDimension,
		MaxHeight:       DefaultMaxImageDimension,
		MaxDecodedBytes: DefaultMaxImageDecodedBytes,
	}
}

func resolveImageLimits(l ImageLimits) ImageLimits {
	def := DefaultImageLimits()
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = def.MaxFileBytes
	}
	if l.MaxWidth <= 0 {
		l.MaxWidth = def.MaxWidth
	}
	if l.MaxHeight <= 0 {
		l.MaxHeight = def.MaxHeight
	}
	if l.MaxDecodedBytes <= 0 {
		l.MaxDecodedBytes = def.MaxDecodedBytes
	}
	return l
}

// DecodedImage owns a bounded RGBA ui.Bitmap; Release frees CPU pixel slices idempotently.
type DecodedImage struct {
	Format       string
	Width        int
	Height       int
	DecodedBytes int64

	mu       sync.Mutex
	bitmap   *ui.Bitmap
	released atomic.Bool
}

func (d *DecodedImage) Bitmap() *ui.Bitmap {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bitmap
}

func (d *DecodedImage) HasLivePixels() bool {
	if d == nil || d.released.Load() {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bitmap != nil
}

// Release frees CPU pixel buffers idempotently and returns the decoded bytes released.
func (d *DecodedImage) Release() int64 {
	if d == nil || !d.released.CompareAndSwap(false, true) {
		return 0
	}
	d.mu.Lock()
	bm := d.bitmap
	d.bitmap = nil
	d.mu.Unlock()

	if bm != nil {
		bm.ReleasePixels()
	}
	return d.DecodedBytes
}

// DecodeBoundedImage checks PNG/JPEG/GIF/WebP headers and limits before allocating pixels.
func DecodeBoundedImage(ctx context.Context, data []byte, limits ImageLimits) (*DecodedImage, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	lim := resolveImageLimits(limits)
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: empty payload", ErrCorruptImage)
	}
	if int64(len(data)) > lim.MaxFileBytes {
		return nil, fmt.Errorf("%w: %d bytes > %d", ErrImageFileTooLarge, len(data), lim.MaxFileBytes)
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptImage, err)
	}
	format = strings.ToLower(strings.TrimSpace(format))
	switch format {
	case "png", "jpeg", "gif", "webp":
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedImageFormat, format)
	}

	if _, err := validateImageBounds(cfg.Width, cfg.Height, lim, false); err != nil {
		return nil, err
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}

	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptImage, err)
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	actualBytes, err := validateImageBounds(w, h, lim, true)
	if err != nil {
		return nil, err
	}

	if err := checkContext(ctx); err != nil {
		return nil, err
	}

	bm := ui.NewBitmap(img)
	return &DecodedImage{
		Format:       format,
		Width:        w,
		Height:       h,
		DecodedBytes: actualBytes,
		bitmap:       bm,
	}, nil
}

func validateImageBounds(w, h int, lim ImageLimits, decoded bool) (int64, error) {
	prefix := ""
	if decoded {
		prefix = "decoded "
	}
	if w <= 0 || h <= 0 {
		if decoded {
			return 0, fmt.Errorf("%w: empty decoded bounds", ErrCorruptImage)
		}
		return 0, fmt.Errorf("%w: invalid dimensions %dx%d", ErrCorruptImage, w, h)
	}
	if w > lim.MaxWidth || h > lim.MaxHeight {
		return 0, fmt.Errorf(
			"%w: %s%dx%d exceeds %dx%d",
			ErrImageDimensionLimit, prefix, w, h, lim.MaxWidth, lim.MaxHeight,
		)
	}
	decodedBytes, ok := checkedRGBABytes(w, h)
	if !ok || decodedBytes > lim.MaxDecodedBytes {
		return 0, fmt.Errorf(
			"%w: %s%dx%d requires %d bytes > limit %d",
			ErrImageMemoryLimit, prefix, w, h, decodedBytes, lim.MaxDecodedBytes,
		)
	}
	return decodedBytes, nil
}

func DecodeBoundedImageFile(
	ctx context.Context,
	nativePath string,
	limits ImageLimits,
) (*DecodedImage, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	lim := resolveImageLimits(limits)

	f, err := os.Open(nativePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var hintSize int64
	if info, statErr := f.Stat(); statErr == nil {
		if info.IsDir() {
			return nil, fmt.Errorf("%w: %q is a directory", ErrCorruptImage, nativePath)
		}
		if info.Size() > lim.MaxFileBytes {
			return nil, fmt.Errorf(
				"%w: %d bytes > %d",
				ErrImageFileTooLarge, info.Size(), lim.MaxFileBytes,
			)
		}
		hintSize = info.Size()
	}

	var buf bytes.Buffer
	if hintSize > 0 {
		buf.Grow(int(hintSize) + bytes.MinRead)
	}
	if _, err := io.Copy(&buf, io.LimitReader(f, lim.MaxFileBytes+1)); err != nil {
		return nil, err
	}
	data := buf.Bytes()
	if int64(len(data)) > lim.MaxFileBytes {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrImageFileTooLarge, lim.MaxFileBytes)
	}
	return DecodeBoundedImage(ctx, data, lim)
}

func checkedRGBABytes(w, h int) (int64, bool) {
	if w <= 0 || h <= 0 {
		return 0, false
	}
	w64 := int64(w)
	h64 := int64(h)
	if w64 > math.MaxInt64/4 {
		return 0, false
	}
	row := w64 * 4
	if h64 > math.MaxInt64/row {
		return 0, false
	}
	return row * h64, true
}
