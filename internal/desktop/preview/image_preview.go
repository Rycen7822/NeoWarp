package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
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
	// DefaultMaxImageFileBytes caps raw compressed image bytes read from disk.
	DefaultMaxImageFileBytes int64 = 32 << 20
	// DefaultMaxImageDimension caps width and height in pixels before decoding.
	DefaultMaxImageDimension = 8192
	// DefaultMaxImageDecodedBytes caps decoded RGBA memory (4 bytes * W * H).
	DefaultMaxImageDecodedBytes int64 = 64 << 20
)

var (
	// ErrImageFileTooLarge reports a compressed image exceeding MaxFileBytes.
	ErrImageFileTooLarge = errors.New("preview: image file exceeds maximum size")
	// ErrImageDimensionLimit reports an image whose width or height exceeds limits.
	ErrImageDimensionLimit = errors.New("preview: image dimensions exceed limit")
	// ErrImageMemoryLimit reports an image whose decoded RGBA buffer exceeds limits.
	ErrImageMemoryLimit = errors.New("preview: decoded image exceeds memory budget")
	// ErrCorruptImage reports a malformed or unreadable image payload.
	ErrCorruptImage = errors.New("preview: corrupt or invalid image")
	// ErrUnsupportedImageFormat reports an image format outside PNG/JPEG/GIF/WebP.
	ErrUnsupportedImageFormat = errors.New("preview: unsupported image format")
)

// ImageLimits bounds compressed size, pixel dimensions, and decoded RGBA bytes.
type ImageLimits struct {
	MaxFileBytes    int64
	MaxWidth        int
	MaxHeight       int
	MaxDecodedBytes int64
}

// DefaultImageLimits returns safe defaults for bounded desktop image previews.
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

// DecodedImage owns a bounded RGBA pixel buffer and its MyGo ui.Bitmap.
// Calling Release drops both CPU pixel slices immediately and idempotently.
type DecodedImage struct {
	Format       string
	Width        int
	Height       int
	DecodedBytes int64

	mu       sync.Mutex
	rgba     *image.RGBA
	bitmap   *ui.Bitmap
	released atomic.Bool
}

// Bitmap returns the live *ui.Bitmap or nil if Release has been called.
func (d *DecodedImage) Bitmap() *ui.Bitmap {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bitmap
}

// HasLivePixels reports whether the decoded pixel buffer is still resident.
func (d *DecodedImage) HasLivePixels() bool {
	if d == nil || d.released.Load() {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bitmap != nil && d.rgba != nil && len(d.rgba.Pix) > 0
}

// Release immediately frees the CPU pixel buffers held by DecodedImage and its
// MyGo Bitmap. It is idempotent and returns the decoded bytes released.
func (d *DecodedImage) Release() int64 {
	if d == nil || !d.released.CompareAndSwap(false, true) {
		return 0
	}
	d.mu.Lock()
	bm := d.bitmap
	rgba := d.rgba
	d.bitmap = nil
	d.rgba = nil
	d.mu.Unlock()

	if bm != nil {
		bm.ReleasePixels()
	}
	if rgba != nil {
		rgba.Pix = nil
	}
	return d.DecodedBytes
}

// DecodeBoundedImage validates PNG, JPEG, GIF, or WebP headers and caps before
// allocating pixel buffers, honoring ctx cancellation throughout.
func DecodeBoundedImage(ctx context.Context, data []byte, limits ImageLimits) (*DecodedImage, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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

	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, fmt.Errorf("%w: invalid dimensions %dx%d", ErrCorruptImage, cfg.Width, cfg.Height)
	}
	if cfg.Width > lim.MaxWidth || cfg.Height > lim.MaxHeight {
		return nil, fmt.Errorf(
			"%w: %dx%d exceeds %dx%d",
			ErrImageDimensionLimit, cfg.Width, cfg.Height, lim.MaxWidth, lim.MaxHeight,
		)
	}
	decodedBytes, ok := checkedRGBABytes(cfg.Width, cfg.Height)
	if !ok || decodedBytes > lim.MaxDecodedBytes {
		return nil, fmt.Errorf(
			"%w: %dx%d requires %d bytes > limit %d",
			ErrImageMemoryLimit, cfg.Width, cfg.Height, decodedBytes, lim.MaxDecodedBytes,
		)
	}

	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptImage, err)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("%w: empty decoded bounds", ErrCorruptImage)
	}
	if w > lim.MaxWidth || h > lim.MaxHeight {
		return nil, fmt.Errorf(
			"%w: decoded %dx%d exceeds %dx%d",
			ErrImageDimensionLimit, w, h, lim.MaxWidth, lim.MaxHeight,
		)
	}
	actualBytes, ok := checkedRGBABytes(w, h)
	if !ok || actualBytes > lim.MaxDecodedBytes {
		return nil, fmt.Errorf(
			"%w: decoded %dx%d requires %d bytes > limit %d",
			ErrImageMemoryLimit, w, h, actualBytes, lim.MaxDecodedBytes,
		)
	}

	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)

	if ctx != nil {
		if err := ctx.Err(); err != nil {
			rgba.Pix = nil
			return nil, err
		}
	}

	bm := ui.NewBitmap(rgba)
	return &DecodedImage{
		Format:       format,
		Width:        w,
		Height:       h,
		DecodedBytes: actualBytes,
		rgba:         rgba,
		bitmap:       bm,
	}, nil
}

// DecodeBoundedImageFile reads nativePath up to limits.MaxFileBytes+1 and
// decodes it under limits.
func DecodeBoundedImageFile(
	ctx context.Context,
	nativePath string,
	limits ImageLimits,
) (*DecodedImage, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	lim := resolveImageLimits(limits)

	f, err := os.Open(nativePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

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
	}

	data, err := io.ReadAll(io.LimitReader(f, lim.MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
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
