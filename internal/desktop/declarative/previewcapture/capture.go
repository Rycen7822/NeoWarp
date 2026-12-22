package previewcapture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/diagram"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/mathview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/svgview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// MinCaptureWidth is the minimum allowed offscreen capture width in pixels.
	MinCaptureWidth = 240
	// MaxCaptureWidth is the maximum allowed offscreen capture width in pixels.
	MaxCaptureWidth = 1440
	// DefaultCaptureWidth is used when CaptureRequest.Width is <= 0.
	DefaultCaptureWidth = 800

	// MinCaptureHeight is the minimum allowed offscreen capture height in pixels.
	MinCaptureHeight = 120
	// MaxCaptureHeight is the maximum allowed offscreen capture height in pixels.
	MaxCaptureHeight = 2400
	// DefaultCaptureHeight is used when CaptureRequest.Height is <= 0.
	DefaultCaptureHeight = 600

	// DefaultCaptureTimeout caps the total duration of any single offscreen capture.
	DefaultCaptureTimeout = time.Second

	captureContentPad float32 = 12
)

var (
	// ErrUnsupportedKind reports an unknown CaptureRequest.Kind value.
	ErrUnsupportedKind = errors.New("previewcapture: unsupported capture kind")
	// ErrEmptySource reports an empty or whitespace-only CaptureRequest.Source.
	ErrEmptySource = errors.New("previewcapture: empty source")
	// ErrCaptureFailed reports an internal rasterization or encoding failure.
	ErrCaptureFailed = errors.New("previewcapture: offscreen rasterization failed")
)

var offscreenMu sync.Mutex

// CaptureRequest specifies a single zero-WebView offscreen visual capture.
type CaptureRequest struct {
	Kind   string
	Source string
	Width  int
	Height int
	Dark   bool
}

// CaptureResult holds the encoded PNG image, actual pixel dimensions,
// parse/layout diagnostics, and whether content exceeded the requested viewport.
type CaptureResult struct {
	PNG          []byte
	Width        int
	Height       int
	Diagnostics  []string
	OverflowHint bool
}

// Capture renders req offscreen using NeoWarp's native MyGo vector pipeline
// under a bounded 1-second deadline and clamped viewport dimensions.
func Capture(ctx context.Context, req CaptureRequest) (CaptureResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultCaptureTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return CaptureResult{}, err
	}

	if strings.TrimSpace(req.Source) == "" {
		return CaptureResult{}, ErrEmptySource
	}

	w, h := clampCaptureDimensions(req.Width, req.Height)
	tokens := resolveCaptureTokens(req.Dark)
	kind := strings.ToLower(strings.TrimSpace(req.Kind))

	switch kind {
	case "svg":
		return captureSVG(ctx, req.Source, w, h, req.Dark, tokens)
	case "diagram":
		return captureDiagram(ctx, req.Source, w, h, req.Dark, tokens)
	case "math":
		return captureMath(ctx, req.Source, w, h, req.Dark, tokens)
	case "openui":
		return captureOpenUI(ctx, req.Source, w, h, req.Dark, tokens)
	default:
		return CaptureResult{}, fmt.Errorf("%w: %q", ErrUnsupportedKind, req.Kind)
	}
}

func clampCaptureDimensions(w, h int) (int, int) {
	if w <= 0 {
		w = DefaultCaptureWidth
	}
	if h <= 0 {
		h = DefaultCaptureHeight
	}
	w = min(max(w, MinCaptureWidth), MaxCaptureWidth)
	h = min(max(h, MinCaptureHeight), MaxCaptureHeight)
	return w, h
}

func resolveCaptureTokens(dark bool) kit.Tokens {
	var th theme.Theme = theme.Light()
	if dark {
		th = theme.Campbell()
	}
	return kit.TokensFromTheme(th, config.FontSpec{}, config.FontSpec{})
}

func foregroundNRGBA(t kit.Tokens) color.NRGBA {
	c := t.Palette.TextMain
	return color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}
}

func captureSVG(
	ctx context.Context,
	raw string,
	maxW, maxH int,
	dark bool,
	tokens kit.Tokens,
) (CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return CaptureResult{}, err
	}
	prep := svgview.ParseAndPrepare(raw)
	if prep.ParseErr != nil {
		diags := append([]string(nil), prep.Warnings...)
		diags = append(diags, prep.ParseErr.Error())
		return CaptureResult{Diagnostics: diags}, prep.ParseErr
	}
	if prep.Doc == nil {
		return CaptureResult{}, ErrCaptureFailed
	}

	overflow := prep.Width > float32(maxW) || prep.Height > float32(maxH)
	themed := prep.Doc.WithDark(dark)
	fg := foregroundNRGBA(tokens)

	pngBytes, pw, ph, err := rasterizeSVGToBounds(themed, fg, maxW, maxH)
	if err != nil {
		return CaptureResult{Diagnostics: prep.Warnings}, err
	}
	if err := ctx.Err(); err != nil {
		return CaptureResult{}, err
	}
	return CaptureResult{
		PNG:          pngBytes,
		Width:        pw,
		Height:       ph,
		Diagnostics:  prep.Warnings,
		OverflowHint: overflow,
	}, nil
}

func captureDiagram(
	ctx context.Context,
	raw string,
	maxW, maxH int,
	dark bool,
	tokens kit.Tokens,
) (CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return CaptureResult{}, err
	}
	var spec diagram.DiagramSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		return CaptureResult{Diagnostics: []string{err.Error()}}, err
	}
	layout, err := diagram.ComputeLayout(spec, tokens.Palette)
	if err != nil {
		return CaptureResult{Diagnostics: []string{err.Error()}}, err
	}

	var diags []string
	if layout.SkippedEdges > 0 {
		diags = append(diags, fmt.Sprintf("skipped %d dangling edge(s)", layout.SkippedEdges))
	}
	overflow := layout.Width > float32(maxW) || layout.Height > float32(maxH)

	svgMarkup := layout.ExportSVG()
	doc, err := ui.ParseSVG([]byte(svgMarkup))
	if err != nil {
		diags = append(diags, err.Error())
		return CaptureResult{Diagnostics: diags}, err
	}
	fg := foregroundNRGBA(tokens)
	pngBytes, pw, ph, err := rasterizeSVGToBounds(doc.WithDark(dark), fg, maxW, maxH)
	if err != nil {
		return CaptureResult{Diagnostics: diags}, err
	}
	if err := ctx.Err(); err != nil {
		return CaptureResult{}, err
	}
	return CaptureResult{
		PNG:          pngBytes,
		Width:        pw,
		Height:       ph,
		Diagnostics:  diags,
		OverflowHint: overflow,
	}, nil
}

func captureMath(
	ctx context.Context,
	tex string,
	w, h int,
	dark bool,
	tokens kit.Tokens,
) (CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return CaptureResult{}, err
	}
	fontSize := max(tokens.UIFont.Size*1.12, kit.UIFontMinSize)
	box, layoutErr := mathview.Layout(strings.TrimSpace(tex), fontSize, true, tokens)
	var diags []string
	overflow := false
	if layoutErr != nil {
		diags = append(diags, layoutErr.Error())
	} else if box != nil {
		if box.Width > float32(w)-captureContentPad*2 || box.TotalHeight() > float32(h)-captureContentPad*2 {
			overflow = true
		}
	}

	pngBytes, measuredOverflow, err := renderOffscreenPNG(ctx, w, h, dark, tokens, func() {
		mathview.BlockView(mathview.BlockProps{
			Tokens:       tokens,
			TeX:          tex,
			FontSize:     fontSize,
			HideControls: true,
		})
	})
	if err != nil {
		return CaptureResult{Diagnostics: diags}, err
	}
	return CaptureResult{
		PNG:          pngBytes,
		Width:        w,
		Height:       h,
		Diagnostics:  diags,
		OverflowHint: overflow || measuredOverflow,
	}, nil
}

func captureOpenUI(
	ctx context.Context,
	src string,
	w, h int,
	dark bool,
	tokens kit.Tokens,
) (CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return CaptureResult{}, err
	}
	lib := openui.DefaultNeoWarpLibrary()
	doc := openui.ParseBatchWithContext(lib, src)

	var diags []string
	if doc != nil {
		for _, d := range doc.Errors {
			msg := strings.TrimSpace(d.Message)
			if d.Code != "" {
				msg = d.Code + ": " + msg
			}
			if msg != "" {
				diags = append(diags, msg)
			}
		}
		if len(doc.Unresolved) > 0 {
			diags = append(diags, "unresolved: "+strings.Join(doc.Unresolved, ", "))
		}
	}

	rt := openui.NewRuntime(nil)
	rt.SyncDocument(doc)

	pngBytes, overflow, err := renderOffscreenPNG(ctx, w, h, dark, tokens, func() {
		openui.RenderDocument(openui.RenderProps{
			Tokens:  tokens,
			Doc:     doc,
			Runtime: rt,
			OnReportNotDrawn: func(notDrawn []openui.Diagnostic) {
				for _, d := range notDrawn {
					msg := strings.TrimSpace(d.Message)
					if d.Code != "" {
						msg = d.Code + ": " + msg
					}
					if msg != "" {
						diags = append(diags, msg)
					}
				}
			},
		})
	})
	if err != nil {
		return CaptureResult{Diagnostics: diags}, err
	}
	return CaptureResult{
		PNG:          pngBytes,
		Width:        w,
		Height:       h,
		Diagnostics:  diags,
		OverflowHint: overflow,
	}, nil
}

func rasterizeSVGToBounds(doc *ui.SVG, fg color.Color, maxW, maxH int) ([]byte, int, int, error) {
	if doc == nil {
		return nil, 0, 0, ErrCaptureFailed
	}
	rawPNG, rw, rh := svgview.RenderPNGForLightbox(doc, fg)
	pw, ph := int(math.Round(float64(rw))), int(math.Round(float64(rh)))
	if len(rawPNG) > 0 && pw > 0 && ph > 0 && pw <= maxW && ph <= maxH {
		return rawPNG, pw, ph, nil
	}

	natW, natH := doc.Size()
	if natW <= 0 {
		natW = float32(maxW)
	}
	if natH <= 0 {
		natH = float32(maxH)
	}
	scale := min(float64(maxW)/float64(natW), float64(maxH)/float64(natH))
	if scale <= 0 {
		scale = 1
	}
	if scale > 2.0 {
		scale = 2.0
	}
	fitW := min(max(int(math.Round(float64(natW)*scale)), 1), maxW)
	fitH := min(max(int(math.Round(float64(natH)*scale)), 1), maxH)
	img := doc.Image(fitW, fitH, fg)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, 0, 0, fmt.Errorf("%w: %v", ErrCaptureFailed, err)
	}
	return buf.Bytes(), fitW, fitH, nil
}

func renderOffscreenPNG(
	ctx context.Context,
	w, h int,
	dark bool,
	tokens kit.Tokens,
	build func(),
) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	offscreenMu.Lock()
	defer offscreenMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	bg := tokens.Palette.Raw.Background.Solid()
	tt := ui.NewTesterWith(func() {
		ui.Box().Style(
			s.Width(float32(w)),
			s.Height(float32(h)),
			s.Background(kit.Color(bg)),
			s.Padding(captureContentPad),
		).Children(func() {
			ui.Column().Label("capture-content").Style(s.Width(s.Fill)).Children(build)
		})
	}, float32(w), float32(h), ui.TesterOptions{
		Dark:         dark,
		ReduceMotion: true,
	})
	defer tt.Close()

	tt.Frame()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	overflow := false
	if r, ok := tt.Find("capture-content"); ok {
		availW := float32(w) - captureContentPad*2
		availH := float32(h) - captureContentPad*2
		if r.W > availW+1 || r.H > availH+1 {
			overflow = true
		}
	}

	img := tt.Image()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, overflow, fmt.Errorf("%w: %v", ErrCaptureFailed, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, overflow, err
	}
	return buf.Bytes(), overflow, nil
}
