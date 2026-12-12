package preview

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/Rycen7822/NeoWarp/internal/workspace/lsp"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testTokens() kit.Tokens {
	return kit.TokensFromTheme(theme.Campbell(), config.FontSpec{}, config.FontSpec{})
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
	if got := tt.StoreWrites(); len(got) > 0 {
		t.Errorf("store writes outside update: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static reactive effects: %v", got)
	}
}

func makePNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 7), G: uint8(y * 11), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: 200, G: 80, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeGIFBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.RGBA{R: 20, G: 180, B: 90, A: 255}, color.RGBA{R: 250, G: 250, B: 250, A: 255}}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for y := range h {
		for x := range w {
			img.SetColorIndex(x, y, uint8((x+y)%2))
		}
	}
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeWebPBytes(t *testing.T) []byte {
	t.Helper()
	// Minimal valid 1x1 VP8 WebP frame.
	raw, err := base64.StdEncoding.DecodeString("UklGRiQAAABXRUJQVlA4IBgAAAAwAQCdASoBAAEAAwA0JaQAA3AA/vuUAAA=")
	if err != nil {
		t.Fatalf("base64 webp: %v", err)
	}
	return raw
}

func TestNoHardcodedHexColorsInPreviewSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir preview: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		if strings.Contains(src, "s.RGB(") || strings.Contains(src, "style.RGB(") ||
			strings.Contains(src, "theme.RGB(") || strings.Contains(src, ".Hex(") {
			t.Errorf("%s contains hardcoded RGB/Hex color constructor", name)
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color literal %q", name, match)
		}
	}
	if checked == 0 {
		t.Fatal("checked zero source files")
	}
}

func TestResolveLinkLocalWSLAndLocations(t *testing.T) {
	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	wslHost := workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}

	// Local relative file:line:col on Windows drive cwd.
	link, err := ResolveLink(`"src/main.go:42:7"`, `D:\dev\app`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink local rel: %v", err)
	}
	if link.HostPath != `D:\dev\app\src\main.go` || link.Line != 42 || link.Column != 7 || link.Kind != TargetText {
		t.Fatalf("unexpected local rel link: %+v", link)
	}

	// Trailing compiler diagnostic colon ("src/main.go:42:").
	diagLink, err := ResolveLink(`src/main.go:42:`, `D:\dev\app`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink trailing colon: %v", err)
	}
	if diagLink.HostPath != `D:\dev\app\src\main.go` || diagLink.Line != 42 || diagLink.Column != 0 {
		t.Fatalf("unexpected trailing colon link: %+v", diagLink)
	}

	// Absolute Windows drive path with :line:col must preserve drive letter.
	winLink, err := ResolveLink(`C:\work\docs\README.md:18:3`, `D:\other`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink windows abs: %v", err)
	}
	if winLink.HostPath != `C:\work\docs\README.md` || winLink.Line != 18 || winLink.Column != 3 ||
		winLink.Kind != TargetMarkdown {
		t.Fatalf("unexpected windows abs link: %+v", winLink)
	}

	// MSVC path(line,col) and GitHub #L12C4 syntax.
	parenLink, err := ResolveLink(`pkg/util.go(12,5)`, `/tmp/repo`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink paren: %v", err)
	}
	if parenLink.HostPath != "/tmp/repo/pkg/util.go" || parenLink.Line != 12 || parenLink.Column != 5 {
		t.Fatalf("unexpected paren link: %+v", parenLink)
	}
	anchorLink, err := ResolveLink(`docs/spec.md#L99C2`, `/tmp/repo`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink anchor: %v", err)
	}
	if anchorLink.Line != 99 || anchorLink.Column != 2 || anchorLink.Kind != TargetMarkdown {
		t.Fatalf("unexpected anchor link: %+v", anchorLink)
	}

	// WSL relative path from UNC cwd normalizes to Linux host path, UNC native path, and Linux clipboard path.
	wslRel, err := ResolveLink(`../assets/plot.webp`, `\\wsl$\Ubuntu\home\me\proj\src`, wslHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink wsl rel: %v", err)
	}
	if wslRel.HostPath != "/home/me/proj/assets/plot.webp" {
		t.Fatalf("wslRel.HostPath = %q", wslRel.HostPath)
	}
	if wslRel.NativePath != `\\wsl.localhost\Ubuntu\home\me\proj\assets\plot.webp` {
		t.Fatalf("wslRel.NativePath = %q", wslRel.NativePath)
	}
	if wslRel.ClipboardPath != "/home/me/proj/assets/plot.webp" {
		t.Fatalf("wslRel.ClipboardPath = %q", wslRel.ClipboardPath)
	}
	if wslRel.Kind != TargetImage {
		t.Fatalf("wslRel.Kind = %v, want TargetImage", wslRel.Kind)
	}

	// WSL extended UNC with :line:col normalizes cleanly.
	wslExt, err := ResolveLink(`\\?\UNC\wsl.localhost\Ubuntu\home\me\proj\app.py:7:1`, `/home/me`, wslHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink wsl extended UNC: %v", err)
	}
	if wslExt.HostPath != "/home/me/proj/app.py" || wslExt.Line != 7 || wslExt.Column != 1 {
		t.Fatalf("unexpected wslExt: %+v", wslExt)
	}

	// Foreign WSL distro UNC must be rejected with workspace.ErrForeignPath.
	if _, err := ResolveLink(`\\wsl$\Debian\etc\hosts`, `/home/me`, wslHost, nil); !errors.Is(err, workspace.ErrForeignPath) {
		t.Fatalf("foreign distro err = %v, want ErrForeignPath", err)
	}
}

func TestShellInjectionAndUnsafeLinkRejection(t *testing.T) {
	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	malicious := []string{
		`foo.go; rm -rf /`,
		`foo.go && calc.exe`,
		`foo.go | evil.exe`,
		"`whoami`.md",
		`$(id).txt`,
		`${IFS}cat.go`,
		"foo.go\ncalc.exe",
		"foo.go\r\ncalc.exe",
		"foo.go\x00.png",
		`foo.go > /tmp/pwn`,
		`javascript:alert(1)`,
		`cmd:/c calc.exe`,
		`powershell:-enc AAA`,
		`\\evil-smb\share\payload.bat`,
		`file://evil-host/share/payload.txt`,
		`file:///tmp/a%3brm`,
		`file:///C:/foo%26calc.exe`,
		`foo%0acalc.exe`,
		`foo.go;`,
	}

	for _, raw := range malicious {
		if _, err := ResolveLink(raw, `D:\dev\app`, localHost, nil); err == nil {
			t.Errorf("ResolveLink(%q) succeeded, want rejection", raw)
		}
	}

	// Defense-in-depth: even a forged ResolvedLink passed directly to HandleClick
	// MUST be rejected before invoking ExternalOpener!
	var extCalls atomic.Int64
	forged := ResolvedLink{
		Host:       localHost,
		HostPath:   `D:\dev\app\a.txt & calc.exe`,
		NativePath: `D:\dev\app\a.txt & calc.exe`,
		Kind:       TargetText,
	}
	_, err := HandleClick(forged, ui.Ctrl, WithExternalOpener(func(_ ResolvedLink) error {
		extCalls.Add(1)
		return nil
	}))
	if !errors.Is(err, ErrUnsafeLink) {
		t.Fatalf("forged HandleClick err = %v, want ErrUnsafeLink", err)
	}
	if extCalls.Load() != 0 {
		t.Fatalf("ExternalOpener called %d times on forged payload, want 0", extCalls.Load())
	}

	// Verify BuildExternalOpenSpec NEVER uses cmd/powershell/sh/bash across OSes.
	winSpec, err := BuildExternalOpenSpec("windows", `D:\dev\my file (1).md`)
	if err != nil {
		t.Fatalf("BuildExternalOpenSpec windows: %v", err)
	}
	if winSpec.Method != "ShellExecuteW" || winSpec.Command != "" {
		t.Fatalf("unexpected windows open spec: %+v", winSpec)
	}

	macSpec, err := BuildExternalOpenSpec("darwin", `/Users/dev/my file.md`)
	if err != nil {
		t.Fatalf("BuildExternalOpenSpec darwin: %v", err)
	}
	if macSpec.Command != "open" || len(macSpec.Args) != 2 || macSpec.Args[0] != "--" {
		t.Fatalf("unexpected darwin open spec: %+v", macSpec)
	}

	linuxSpec, err := BuildExternalOpenSpec("linux", `/home/dev/my file.md`)
	if err != nil {
		t.Fatalf("BuildExternalOpenSpec linux: %v", err)
	}
	if linuxSpec.Command != "xdg-open" || len(linuxSpec.Args) != 1 {
		t.Fatalf("unexpected linux open spec: %+v", linuxSpec)
	}
}

func TestHandleClickRoutingLeftPreviewVsCtrlCmdExternal(t *testing.T) {
	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	mdLink, err := ResolveLink(`docs/README.md:10`, `D:\repo`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink md: %v", err)
	}
	imgLink, err := ResolveLink(`img/diagram.png`, `D:\repo`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink img: %v", err)
	}
	binLink, err := ResolveLink(`bin/tool.exe`, `D:\repo`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink bin: %v", err)
	}

	var previewHits, imageHits, extHits int
	opts := []ClickOption{
		WithPlatform("windows"),
		WithPreviewOpener(func(_ ResolvedLink) error { previewHits++; return nil }),
		WithImageOpener(func(_ ResolvedLink) error { imageHits++; return nil }),
		WithExternalOpener(func(_ ResolvedLink) error { extHits++; return nil }),
	}

	// Plain click Markdown -> right read-only preview.
	act, err := HandleClick(mdLink, 0, opts...)
	if err != nil || act != ActionOpenPreview || previewHits != 1 || extHits != 0 {
		t.Fatalf("plain click md: act=%v err=%v preview=%d ext=%d", act, err, previewHits, extHits)
	}

	// Plain click image -> right image preview.
	act, err = HandleClick(imgLink, 0, opts...)
	if err != nil || act != ActionOpenImagePreview || imageHits != 1 || extHits != 0 {
		t.Fatalf("plain click img: act=%v err=%v img=%d ext=%d", act, err, imageHits, extHits)
	}

	// Plain click unknown/executable -> ActionNone (never auto-executes!).
	act, err = HandleClick(binLink, 0, opts...)
	if err != nil || act != ActionNone || extHits != 0 {
		t.Fatalf("plain click exe: act=%v err=%v ext=%d", act, err, extHits)
	}

	// Ctrl+Click on Windows -> external default app opener.
	act, err = HandleClick(mdLink, ui.Ctrl, opts...)
	if err != nil || act != ActionOpenExternal || extHits != 1 {
		t.Fatalf("ctrl+click windows: act=%v err=%v ext=%d", act, err, extHits)
	}

	// Cmd+Click on macOS -> external default app opener.
	var macExtHits int
	macAct, err := HandleClick(mdLink, ui.Super,
		WithPlatform("darwin"),
		WithExternalOpener(func(_ ResolvedLink) error { macExtHits++; return nil }),
	)
	if err != nil || macAct != ActionOpenExternal || macExtHits != 1 {
		t.Fatalf("cmd+click macOS: act=%v err=%v ext=%d", macAct, err, macExtHits)
	}
}

func TestBoundedImagePreviewAllFormatsCorruptOversizeAndReleaseOnSwitch(t *testing.T) {
	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	ps := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   localHost,
		ImageLimits: ImageLimits{
			MaxFileBytes:    1 << 20,
			MaxWidth:        64,
			MaxHeight:       64,
			MaxDecodedBytes: 64 * 64 * 4,
		},
	})
	defer ps.ClosePreview()

	formats := []struct {
		name   string
		path   string
		data   []byte
		format string
		w, h   int
	}{
		{"PNG", `D:\img\a.png`, makePNGBytes(t, 12, 8), "png", 12, 8},
		{"JPEG", `D:\img\b.jpg`, makeJPEGBytes(t, 16, 10), "jpeg", 16, 10},
		{"GIF", `D:\img\c.gif`, makeGIFBytes(t, 10, 10), "gif", 10, 10},
		{"WebP", `D:\img\d.webp`, makeWebPBytes(t), "webp", 1, 1},
	}

	var prevImg *DecodedImage
	for _, tc := range formats {
		link, err := ResolveLink(tc.path, `D:\img`, localHost, nil)
		if err != nil {
			t.Fatalf("%s ResolveLink: %v", tc.name, err)
		}
		if err := <-ps.OpenImageBytesAsync(context.Background(), link, tc.data); err != nil {
			t.Fatalf("%s decode failed: %v", tc.name, err)
		}

		// Prior image pixels MUST be released immediately upon switching!
		if prevImg != nil {
			if prevImg.HasLivePixels() {
				t.Fatalf("previous image still holds live pixels after switching to %s", tc.name)
			}
			if prevImg.Bitmap() != nil {
				t.Fatalf("previous image Bitmap not cleared after switching to %s", tc.name)
			}
		}

		cur := ps.CurrentImage()
		if ps.Mode() != ModeImage || cur == nil {
			t.Fatalf("%s mode=%v cur=%v, want ModeImage + non-nil", tc.name, ps.Mode(), cur)
		}
		if cur.Format != tc.format || cur.Width != tc.w || cur.Height != tc.h {
			t.Fatalf("%s decoded = %s %dx%d, want %s %dx%d",
				tc.name, cur.Format, cur.Width, cur.Height, tc.format, tc.w, tc.h)
		}
		wantBytes := int64(tc.w * tc.h * 4)
		if !cur.HasLivePixels() || ps.ActiveDecodedBytes() != wantBytes {
			t.Fatalf("%s live=%v activeBytes=%d, want true/%d",
				tc.name, cur.HasLivePixels(), ps.ActiveDecodedBytes(), wantBytes)
		}
		prevImg = cur
	}

	// Switching to a corrupt image immediately releases previous image and shows graceful error card.
	corruptLink, _ := ResolveLink(`D:\img\broken.webp`, `D:\img`, localHost, nil)
	err := <-ps.OpenImageBytesAsync(context.Background(), corruptLink, []byte("RIFF\x00\x00\x00\x00WEBPcorrupt"))
	if !errors.Is(err, ErrCorruptImage) {
		t.Fatalf("corrupt webp err = %v, want ErrCorruptImage", err)
	}
	if prevImg.HasLivePixels() || ps.ActiveDecodedBytes() != 0 {
		t.Fatalf("previous image not released on corrupt switch: live=%v bytes=%d",
			prevImg.HasLivePixels(), ps.ActiveDecodedBytes())
	}
	if ps.Mode() != ModeError || ps.Error() == nil || ps.Error().Code != "corrupt_image" {
		t.Fatalf("corrupt state mode=%v err=%+v, want ModeError(corrupt_image)", ps.Mode(), ps.Error())
	}

	// Oversize dimensions (128x128 > MaxWidth 64) rejected via DecodeConfig before full allocation!
	oversizeDimPNG := makePNGBytes(t, 128, 128)
	dimLink, _ := ResolveLink(`D:\img\huge.png`, `D:\img`, localHost, nil)
	err = <-ps.OpenImageBytesAsync(context.Background(), dimLink, oversizeDimPNG)
	if !errors.Is(err, ErrImageDimensionLimit) {
		t.Fatalf("oversize dim err = %v, want ErrImageDimensionLimit", err)
	}
	if ps.Mode() != ModeError || ps.Error() == nil || ps.Error().Code != "image_dimensions_exceeded" {
		t.Fatalf("oversize dim state mode=%v err=%+v", ps.Mode(), ps.Error())
	}

	// Decoded byte memory cap rejected cleanly even when dimensions are within MaxWidth/MaxHeight.
	memPS := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   localHost,
		ImageLimits: ImageLimits{
			MaxFileBytes:    1 << 20,
			MaxWidth:        64,
			MaxHeight:       64,
			MaxDecodedBytes: 1024, // 32x32 RGBA = 4096 > 1024
		},
	})
	memPNG := makePNGBytes(t, 32, 32)
	err = <-memPS.OpenImageBytesAsync(context.Background(), dimLink, memPNG)
	if !errors.Is(err, ErrImageMemoryLimit) {
		t.Fatalf("oversize decoded bytes err = %v, want ErrImageMemoryLimit", err)
	}
	if memPS.Mode() != ModeError || memPS.Error().Code != "image_memory_limit" {
		t.Fatalf("memory cap state mode=%v err=%+v", memPS.Mode(), memPS.Error())
	}
}

func TestAsyncImageDecodeCancellationAndImmediateReleaseOnClose(t *testing.T) {
	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	slowStarted := make(chan struct{})
	slowCanceled := make(chan struct{})

	pngFast := makePNGBytes(t, 8, 8)
	var calls atomic.Int64

	ps := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   localHost,
		ImageDecoder: func(ctx context.Context, data []byte, limits ImageLimits) (*DecodedImage, error) {
			if calls.Add(1) == 1 {
				close(slowStarted)
				<-ctx.Done()
				close(slowCanceled)
				return nil, ctx.Err()
			}
			return DecodeBoundedImage(ctx, data, limits)
		},
	})

	slowLink, _ := ResolveLink(`D:\img\slow.png`, `D:\img`, localHost, nil)
	fastLink, _ := ResolveLink(`D:\img\fast.png`, `D:\img`, localHost, nil)

	slowDone := ps.OpenImageBytesAsync(context.Background(), slowLink, pngFast)
	<-slowStarted

	// Immediately switch to fast.png while slow.png is still decoding.
	fastDone := ps.OpenImageBytesAsync(context.Background(), fastLink, pngFast)

	select {
	case <-slowCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("previous async image decode was not canceled on switch")
	}

	if err := <-slowDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("slow decode result = %v, want context.Canceled", err)
	}
	if err := <-fastDone; err != nil {
		t.Fatalf("fast decode result = %v, want nil", err)
	}

	cur := ps.CurrentImage()
	if ps.Mode() != ModeImage || cur == nil || !cur.HasLivePixels() {
		t.Fatalf("fast image did not become active cleanly: mode=%v cur=%v", ps.Mode(), cur)
	}

	// Closing preview MUST release pixel buffer immediately.
	ps.ClosePreview()
	if cur.HasLivePixels() || ps.ActiveDecodedBytes() != 0 || ps.Mode() != ModeEmpty {
		t.Fatalf("ClosePreview did not immediately release pixels: live=%v bytes=%d mode=%v",
			cur.HasLivePixels(), ps.ActiveDecodedBytes(), ps.Mode())
	}
}

func TestLargeFileDegradationOver4MiBAndBinaryRejection(t *testing.T) {
	tmp := t.TempDir()
	bigPath := filepath.Join(tmp, "huge.log")
	// Build a 5 MiB file with multi-byte UTF-8 runes crossing the 4 MiB boundary.
	unit := strings.Repeat("log line 中文测试 0123456789\n", 1024)
	var content strings.Builder
	for content.Len() < 5<<20 {
		content.WriteString(unit)
	}
	if err := os.WriteFile(bigPath, []byte(content.String()), 0o600); err != nil {
		t.Fatalf("write huge.log: %v", err)
	}

	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	ps := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   localHost,
	})
	defer ps.ClosePreview()

	link, err := ResolveLink(bigPath, tmp, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink bigPath: %v", err)
	}
	if err := ps.OpenTextFile(context.Background(), link); err != nil {
		t.Fatalf("OpenTextFile huge.log: %v", err)
	}

	if ps.Mode() != ModeText {
		t.Fatalf("Mode = %v, want ModeText", ps.Mode())
	}
	if !ps.Truncated() || !ps.ReadOnly() || !ps.EditorState().ReadOnly {
		t.Fatalf("expected truncated read-only degradation: trunc=%v ro=%v edRO=%v",
			ps.Truncated(), ps.ReadOnly(), ps.EditorState().ReadOnly)
	}
	if ps.DisplayedBytes() > DefaultMaxTextPreviewBytes || ps.DisplayedBytes() <= 0 {
		t.Fatalf("DisplayedBytes = %d, want in (0, %d]", ps.DisplayedBytes(), DefaultMaxTextPreviewBytes)
	}
	if ps.TotalBytes() < 5<<20 {
		t.Fatalf("TotalBytes = %d, want >= 5 MiB", ps.TotalBytes())
	}
	if !utf8.ValidString(ps.EditorState().Buffer.String()) {
		t.Fatal("truncated preview text split a multi-byte UTF-8 rune")
	}

	// Binary file (NUL byte) must be rejected cleanly with an error card.
	binLink, _ := ResolveLink(filepath.Join(tmp, "blob.dat"), tmp, localHost, nil)
	if err := ps.OpenTextBytes(binLink, []byte{0x7f, 'E', 'L', 'F', 0x00, 0x01}, 6); !errors.Is(err, ErrBinaryFile) {
		t.Fatalf("binary OpenTextBytes err = %v, want ErrBinaryFile", err)
	}
	if ps.Mode() != ModeError || ps.Error().Code != "binary_file" {
		t.Fatalf("binary mode=%v err=%+v, want ModeError(binary_file)", ps.Mode(), ps.Error())
	}
}

func TestPreviewPanelZoomWrapCopyPathAndUITesterRender(t *testing.T) {
	wslHost := workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}
	tokens := testTokens()
	origTermFontSize := tokens.TerminalFont.Size

	var copied string
	ps := NewPanelState(PanelConfig{
		Tokens: tokens,
		Host:   wslHost,
		OnCopy: func(text string) error {
			copied = text
			return nil
		},
	})
	defer ps.ClosePreview()

	link, err := ResolveLink(`\\wsl.localhost\Ubuntu\home\me\proj\internal\app.go:2:4`, `/home/me/proj`, wslHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink wsl: %v", err)
	}
	if err := ps.OpenTextBytes(link, []byte("package app\nfunc main() {}\n"), 27); err != nil {
		t.Fatalf("OpenTextBytes: %v", err)
	}

	// Independent zoom must scale preview font without mutating shared TerminalFont token.
	z1 := ps.ZoomIn()
	if z1 <= ZoomDefault || ps.EffectiveFontSize() <= origTermFontSize {
		t.Fatalf("ZoomIn failed: zoom=%v eff=%v orig=%v", z1, ps.EffectiveFontSize(), origTermFontSize)
	}
	if tokens.TerminalFont.Size != origTermFontSize {
		t.Fatalf("ZoomIn mutated shared TerminalFont.Size")
	}
	if got := ps.SetZoom(9.9); got != ZoomMax {
		t.Fatalf("SetZoom(9.9) = %v, want %v", got, ZoomMax)
	}
	if got := ps.SetZoom(0.1); got != ZoomMin {
		t.Fatalf("SetZoom(0.1) = %v, want %v", got, ZoomMin)
	}
	if got := ps.ResetZoom(); got != ZoomDefault {
		t.Fatalf("ResetZoom = %v, want %v", got, ZoomDefault)
	}

	// Word-wrap toggle updates editor SoftWrap cleanly.
	if !ps.ToggleWordWrap() || !ps.EditorState().SoftWrap {
		t.Fatal("ToggleWordWrap did not enable SoftWrap")
	}
	if ps.ToggleWordWrap() || ps.EditorState().SoftWrap {
		t.Fatal("second ToggleWordWrap did not disable SoftWrap")
	}

	// CopyPath returns Linux absolute path on WSL.
	gotCopy, err := ps.CopyPath()
	if err != nil || gotCopy != "/home/me/proj/internal/app.go" || copied != "/home/me/proj/internal/app.go" {
		t.Fatalf("CopyPath = %q (copied=%q, err=%v), want /home/me/proj/internal/app.go", gotCopy, copied, err)
	}

	// Render panel in MyGo headless Tester across Text, Image, and Error states.
	uiTheme := theme.ToUIThemeWithRuler(tokens.Palette, tokens.Ruler)
	tt := ui.NewTester(func() {
		ui.Themed(uiTheme).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Panel(PanelProps{
				Tokens:       tokens,
				State:        ps,
				PathMaxRunes: 28,
			})
		})
	}, 520, 400)
	defer tt.Close()

	assertReactiveClean(t, tt)

	headerRect, ok := tt.Find("Preview header")
	if !ok || headerRect.H != 34 {
		t.Fatalf("Preview header found=%v height=%v, want true / 34", ok, headerRect.H)
	}

	// Transition to Image mode and verify render stays clean.
	imgLink, _ := ResolveLink(`/home/me/proj/plot.png`, `/home/me/proj`, wslHost, nil)
	if err := <-ps.OpenImageBytesAsync(context.Background(), imgLink, makePNGBytes(t, 16, 12)); err != nil {
		t.Fatalf("OpenImageBytesAsync: %v", err)
	}
	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("16x12 PNG") {
		t.Fatalf("expected image metadata badge '16x12 PNG' in rendered UI, texts=%v", tt.Texts())
	}

	// Transition to Error mode and verify graceful error card renders cleanly.
	badLink, _ := ResolveLink(`/home/me/proj/bad.png`, `/home/me/proj`, wslHost, nil)
	_ = <-ps.OpenImageBytesAsync(context.Background(), badLink, []byte("not-a-png"))
	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("Corrupt or unsupported image") {
		t.Fatalf("expected graceful error card text in rendered UI, texts=%v", tt.Texts())
	}

	// Switch back to Text mode and exercise real header button clicks via ui.Tester.
	if err := ps.OpenTextBytes(link, []byte("package app\n"), 12); err != nil {
		t.Fatalf("reopen text: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Zoom in"); err != nil {
		t.Fatalf("Click Zoom in: %v", err)
	}
	if ps.ZoomScale() <= ZoomDefault {
		t.Fatalf("Zoom in button did not increase zoom scale: %v", ps.ZoomScale())
	}
	if err := tt.Click("Toggle word wrap"); err != nil {
		t.Fatalf("Click Toggle word wrap: %v", err)
	}
	if !ps.WordWrap() {
		t.Fatal("Toggle word wrap button did not enable word wrap")
	}
	copied = ""
	if err := tt.Click("Copy path"); err != nil {
		t.Fatalf("Click Copy path: %v", err)
	}
	if copied != "/home/me/proj/internal/app.go" {
		t.Fatalf("header Copy path clicked -> %q, want /home/me/proj/internal/app.go", copied)
	}
	if err := tt.Click("Close preview"); err != nil {
		t.Fatalf("Click Close preview: %v", err)
	}
	if ps.Mode() != ModeEmpty {
		t.Fatalf("Close preview button did not reset mode to ModeEmpty: %v", ps.Mode())
	}
	assertReactiveClean(t, tt)
}

type noopLSPConn struct{}

func (noopLSPConn) Call(context.Context, string, any, any) error { return nil }
func (noopLSPConn) Notify(context.Context, string, any) error    { return nil }

type trackedLSPServer struct {
	shutdowns *atomic.Int64
}

func (s trackedLSPServer) Conn() workspace.LSPConn { return noopLSPConn{} }
func (s trackedLSPServer) Shutdown(context.Context) error {
	s.shutdowns.Add(1)
	return nil
}

func TestPreviewEditableModeAcquiresAndReleasesOnDemandLSP(t *testing.T) {
	var starts, stops atomic.Int64
	lspMgr := lsp.NewManager(lsp.ManagerConfig{
		Launcher: lsp.LauncherFunc(func(_ context.Context, _ string, _ workspace.Workspace) (lsp.ServerInstance, error) {
			starts.Add(1)
			return trackedLSPServer{shutdowns: &stops}, nil
		}),
	})
	defer lspMgr.Close()

	ws := workspace.Workspace{
		ID:      "ws-editor-lsp",
		Host:    workspace.Host{Kind: workspace.HostLocal, ID: "local"},
		RootURI: "file:///D:/repo",
	}
	ps := NewPanelState(PanelConfig{
		Tokens:    testTokens(),
		Host:      ws.Host,
		Workspace: ws,
		LSP:       lspMgr,
	})

	pyLink, err := ResolveLink(`D:\repo\train.py`, `D:\repo`, ws.Host, nil)
	if err != nil {
		t.Fatalf("ResolveLink: %v", err)
	}

	// Read-only preview MUST NOT start Python LSP!
	if err := ps.OpenTextBytes(pyLink, []byte("print('hi')\n"), 12); err != nil {
		t.Fatalf("OpenTextBytes: %v", err)
	}
	if starts.Load() != 0 || lspMgr.ActiveCount() != 0 {
		t.Fatalf("read-only preview started LSP: starts=%d active=%d", starts.Load(), lspMgr.ActiveCount())
	}

	// Enabling editable mode lazily starts Python LSP.
	if err := ps.SetEditable(context.Background(), true); err != nil {
		t.Fatalf("SetEditable(true): %v", err)
	}
	if starts.Load() != 1 || lspMgr.RefCount("python", ws.ID) != 1 {
		t.Fatalf("editable mode LSP starts=%d refs=%d, want 1/1", starts.Load(), lspMgr.RefCount("python", ws.ID))
	}

	// Closing preview releases the last reference and stops Python LSP cleanly.
	ps.ClosePreview()
	if stops.Load() != 1 || lspMgr.ActiveCount() != 0 {
		t.Fatalf("ClosePreview did not stop LSP: stops=%d active=%d", stops.Load(), lspMgr.ActiveCount())
	}

	// Truncated >4 MiB file must refuse SetEditable(true) and keep 0 LSP starts.
	big := bytes.Repeat([]byte("a"), int(DefaultMaxTextPreviewBytes)+128)
	if err := ps.OpenTextBytes(pyLink, big, int64(len(big))); err != nil {
		t.Fatalf("OpenTextBytes big: %v", err)
	}
	if err := ps.SetEditable(context.Background(), true); !errors.Is(err, ErrLargeFileReadOnly) {
		t.Fatalf("SetEditable on truncated file = %v, want ErrLargeFileReadOnly", err)
	}
	if starts.Load() != 1 || lspMgr.ActiveCount() != 0 {
		t.Fatalf("truncated file unexpectedly started LSP: starts=%d active=%d", starts.Load(), lspMgr.ActiveCount())
	}
}
