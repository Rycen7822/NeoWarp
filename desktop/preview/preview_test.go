package preview

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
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

	"github.com/Rycen7822/NeoWarp/core/sqliteinspect"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	"github.com/Rycen7822/NeoWarp/core/workspace/lsp"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/dataview"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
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

	link, err := ResolveLink(`"src/main.go:42:7"`, `D:\dev\app`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink local rel: %v", err)
	}
	if link.HostPath != `D:\dev\app\src\main.go` || link.Line != 42 || link.Column != 7 || link.Kind != TargetText {
		t.Fatalf("unexpected local rel link: %+v", link)
	}

	diagLink, err := ResolveLink(`src/main.go:42:`, `D:\dev\app`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink trailing colon: %v", err)
	}
	if diagLink.HostPath != `D:\dev\app\src\main.go` || diagLink.Line != 42 || diagLink.Column != 0 {
		t.Fatalf("unexpected trailing colon link: %+v", diagLink)
	}

	winLink, err := ResolveLink(`C:\work\docs\README.md:18:3`, `D:\other`, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink windows abs: %v", err)
	}
	if winLink.HostPath != `C:\work\docs\README.md` || winLink.Line != 18 || winLink.Column != 3 ||
		winLink.Kind != TargetMarkdown {
		t.Fatalf("unexpected windows abs link: %+v", winLink)
	}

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

	wslExt, err := ResolveLink(`\\?\UNC\wsl.localhost\Ubuntu\home\me\proj\app.py:7:1`, `/home/me`, wslHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink wsl extended UNC: %v", err)
	}
	if wslExt.HostPath != "/home/me/proj/app.py" || wslExt.Line != 7 || wslExt.Column != 1 {
		t.Fatalf("unexpected wslExt: %+v", wslExt)
	}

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

	act, err := HandleClick(mdLink, 0, opts...)
	if err != nil || act != ActionOpenPreview || previewHits != 1 || extHits != 0 {
		t.Fatalf("plain click md: act=%v err=%v preview=%d ext=%d", act, err, previewHits, extHits)
	}

	act, err = HandleClick(imgLink, 0, opts...)
	if err != nil || act != ActionOpenImagePreview || imageHits != 1 || extHits != 0 {
		t.Fatalf("plain click img: act=%v err=%v img=%d ext=%d", act, err, imageHits, extHits)
	}

	act, err = HandleClick(binLink, 0, opts...)
	if err != nil || act != ActionNone || extHits != 0 {
		t.Fatalf("plain click exe: act=%v err=%v ext=%d", act, err, extHits)
	}

	act, err = HandleClick(mdLink, ui.Ctrl, opts...)
	if err != nil || act != ActionOpenExternal || extHits != 1 {
		t.Fatalf("ctrl+click windows: act=%v err=%v ext=%d", act, err, extHits)
	}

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

	oversizeDimPNG := makePNGBytes(t, 128, 128)
	dimLink, _ := ResolveLink(`D:\img\huge.png`, `D:\img`, localHost, nil)
	err = <-ps.OpenImageBytesAsync(context.Background(), dimLink, oversizeDimPNG)
	if !errors.Is(err, ErrImageDimensionLimit) {
		t.Fatalf("oversize dim err = %v, want ErrImageDimensionLimit", err)
	}
	if ps.Mode() != ModeError || ps.Error() == nil || ps.Error().Code != "image_dimensions_exceeded" {
		t.Fatalf("oversize dim state mode=%v err=%+v", ps.Mode(), ps.Error())
	}

	memPS := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   localHost,
		ImageLimits: ImageLimits{
			MaxFileBytes:    1 << 20,
			MaxWidth:        64,
			MaxHeight:       64,
			MaxDecodedBytes: 1024,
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

	ps.ClosePreview()
	if cur.HasLivePixels() || ps.ActiveDecodedBytes() != 0 || ps.Mode() != ModeEmpty {
		t.Fatalf("ClosePreview did not immediately release pixels: live=%v bytes=%d mode=%v",
			cur.HasLivePixels(), ps.ActiveDecodedBytes(), ps.Mode())
	}
}

func TestLargeFileDegradationOver4MiBAndBinaryRejection(t *testing.T) {
	tmp := t.TempDir()
	bigPath := filepath.Join(tmp, "huge.log")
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

	if !ps.ToggleWordWrap() || !ps.EditorState().SoftWrap {
		t.Fatal("ToggleWordWrap did not enable SoftWrap")
	}
	if ps.ToggleWordWrap() || ps.EditorState().SoftWrap {
		t.Fatal("second ToggleWordWrap did not disable SoftWrap")
	}

	gotCopy, err := ps.CopyPath()
	if err != nil || gotCopy != "/home/me/proj/internal/app.go" || copied != "/home/me/proj/internal/app.go" {
		t.Fatalf("CopyPath = %q (copied=%q, err=%v), want /home/me/proj/internal/app.go", gotCopy, copied, err)
	}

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
	if !ok || headerRect.H != 42 {
		t.Fatalf("Preview header found=%v height=%v, want true / 42", ok, headerRect.H)
	}

	imgLink, _ := ResolveLink(`/home/me/proj/plot.png`, `/home/me/proj`, wslHost, nil)
	if err := <-ps.OpenImageBytesAsync(context.Background(), imgLink, makePNGBytes(t, 16, 12)); err != nil {
		t.Fatalf("OpenImageBytesAsync: %v", err)
	}
	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("16x12 PNG") {
		t.Fatalf("expected image metadata badge '16x12 PNG' in rendered UI, texts=%v", tt.Texts())
	}

	badLink, _ := ResolveLink(`/home/me/proj/bad.png`, `/home/me/proj`, wslHost, nil)
	_ = <-ps.OpenImageBytesAsync(context.Background(), badLink, []byte("not-a-png"))
	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("Corrupt or unsupported image") {
		t.Fatalf("expected graceful error card text in rendered UI, texts=%v", tt.Texts())
	}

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
	if !tt.HasText("110%") {
		t.Fatalf("expected 110%% zoom badge after Zoom in, texts=%v", tt.Texts())
	}
	if err := tt.Click("Reset zoom"); err != nil {
		t.Fatalf("Click Reset zoom: %v", err)
	}
	if ps.ZoomScale() != ZoomDefault {
		t.Fatalf("Reset zoom did not restore default zoom: %v", ps.ZoomScale())
	}
	if err := tt.Click("Toggle word wrap"); err != nil {
		t.Fatalf("Click Toggle word wrap: %v", err)
	}
	if !ps.WordWrap() {
		t.Fatal("Toggle word wrap button did not enable word wrap")
	}
	zoomInRect, okZoom := tt.Find("Zoom in")
	moreRect, okMore := tt.Find("Preview file actions")
	wrapRect, okWrap := tt.Find("Toggle word wrap")
	if !okZoom || !okMore || !okWrap {
		t.Fatalf("missing header buttons: zoomIn=%v more=%v wrap=%v", okZoom, okMore, okWrap)
	}
	if !(zoomInRect.X < moreRect.X && moreRect.X < wrapRect.X) {
		t.Fatalf("Preview file actions must sit right of Zoom in and left of word wrap: zoomIn.X=%.1f more.X=%.1f wrap.X=%.1f",
			zoomInRect.X, moreRect.X, wrapRect.X)
	}
	ps.SetRootDir("/home/me/proj")
	copied = ""
	if err := tt.Click("Preview file actions"); err != nil {
		t.Fatalf("Click Preview file actions: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Copy absolute path"); err != nil {
		t.Fatalf("Click Copy absolute path menu item: %v", err)
	}
	if copied != "/home/me/proj/internal/app.go" {
		t.Fatalf("header Copy path clicked -> %q, want /home/me/proj/internal/app.go", copied)
	}
	copied = ""
	if err := tt.Click("Preview file actions"); err != nil {
		t.Fatalf("Click Preview file actions (rel): %v", err)
	}
	tt.Frame()
	if err := tt.Click("Copy relative path"); err != nil {
		t.Fatalf("Click Copy relative path menu item: %v", err)
	}
	if copied != "internal/app.go" {
		t.Fatalf("header Copy relative path clicked -> %q, want internal/app.go", copied)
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

	if err := ps.OpenTextBytes(pyLink, []byte("print('hi')\n"), 12); err != nil {
		t.Fatalf("OpenTextBytes: %v", err)
	}
	if starts.Load() != 0 || lspMgr.ActiveCount() != 0 {
		t.Fatalf("read-only preview started LSP: starts=%d active=%d", starts.Load(), lspMgr.ActiveCount())
	}

	if err := ps.SetEditable(context.Background(), true); err != nil {
		t.Fatalf("SetEditable(true): %v", err)
	}
	if starts.Load() != 1 || lspMgr.RefCount("python", ws.ID) != 1 {
		t.Fatalf("editable mode LSP starts=%d refs=%d, want 1/1", starts.Load(), lspMgr.RefCount("python", ws.ID))
	}

	ps.ClosePreview()
	if stops.Load() != 1 || lspMgr.ActiveCount() != 0 {
		t.Fatalf("ClosePreview did not stop LSP: stops=%d active=%d", stops.Load(), lspMgr.ActiveCount())
	}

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

func TestStructuredNativePreviewsNotebookCSVSQLiteAndFallback(t *testing.T) {
	tmp := t.TempDir()
	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}

	nbPath := filepath.Join(tmp, "analysis.ipynb")
	nbPayload, err := json.Marshal(map[string]any{
		"nbformat":       4,
		"nbformat_minor": 5,
		"metadata": map[string]any{
			"kernelspec": map[string]any{"display_name": "Python 3", "name": "python3"},
		},
		"cells": []any{
			map[string]any{"cell_type": "markdown", "source": []string{"# Notebook\n", "Energy $E=mc^2$"}},
			map[string]any{
				"cell_type":       "code",
				"execution_count": 1,
				"source":          []string{"print(42)"},
				"outputs": []any{
					map[string]any{"output_type": "stream", "name": "stdout", "text": []string{"42\n"}},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal nb: %v", err)
	}
	if err := os.WriteFile(nbPath, nbPayload, 0o600); err != nil {
		t.Fatalf("write nb: %v", err)
	}

	badNBPath := filepath.Join(tmp, "broken.ipynb")
	if err := os.WriteFile(badNBPath, []byte("{not valid notebook json"), 0o600); err != nil {
		t.Fatalf("write bad nb: %v", err)
	}

	csvPath := filepath.Join(tmp, "metrics.csv")
	if err := os.WriteFile(csvPath, []byte("day,score\n2026-01-01,88\n2026-01-02,94\n"), 0o600); err != nil {
		t.Fatalf("write csv: %v", err)
	}

	tsvPath := filepath.Join(tmp, "items.tsv")
	if err := os.WriteFile(tsvPath, []byte("name\tcount\nalpha\t5\nbeta\t9\n"), 0o600); err != nil {
		t.Fatalf("write tsv: %v", err)
	}

	dbPath := filepath.Join(tmp, "metrics.sqlite3")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	for _, stmt := range []string{
		`CREATE TABLE events (id INTEGER PRIMARY KEY, day TEXT, total REAL);`,
		`INSERT INTO events (day, total) VALUES ('2026-03-01', 10.5), ('2026-03-02', 14.2);`,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT);`,
		`INSERT INTO notes (body) VALUES ('read-only check');`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	_ = db.Close()
	beforeDBStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}

	nbLink, err := ResolveLink(nbPath, tmp, localHost, nil)
	if err != nil || nbLink.Kind != TargetNotebook || ClassifyClick(nbLink, 0, "windows") != ActionOpenPreview {
		t.Fatalf("nb link routing failed: link=%+v err=%v", nbLink, err)
	}
	csvLink, err := ResolveLink(csvPath, tmp, localHost, nil)
	if err != nil || csvLink.Kind != TargetTabular || ClassifyClick(csvLink, 0, "windows") != ActionOpenPreview {
		t.Fatalf("csv link routing failed: link=%+v err=%v", csvLink, err)
	}
	tsvLink, err := ResolveLink(tsvPath, tmp, localHost, nil)
	if err != nil || tsvLink.Kind != TargetTabular {
		t.Fatalf("tsv link routing failed: link=%+v err=%v", tsvLink, err)
	}
	dbLink, err := ResolveLink(dbPath, tmp, localHost, nil)
	if err != nil || dbLink.Kind != TargetSQLite || ClassifyClick(dbLink, 0, "windows") != ActionOpenPreview {
		t.Fatalf("db link routing failed: link=%+v err=%v", dbLink, err)
	}
	if ClassifyClick(dbLink, ui.Ctrl, "windows") != ActionOpenExternal {
		t.Fatal("Ctrl+Click on sqlite link should still route to ActionOpenExternal")
	}

	tokens := testTokens()
	ps := NewPanelState(PanelConfig{
		Tokens: tokens,
		Host:   localHost,
		SQLiteInspector: func(ctx context.Context, path, table string, limit int) (*dataview.SQLiteSnapshot, error) {
			snap, err := sqliteinspect.Inspect(ctx, path, table, limit)
			if err != nil {
				return nil, err
			}
			out := &dataview.SQLiteSnapshot{
				Path:        snap.Path,
				Tables:      snap.Tables,
				ActiveTable: snap.ActiveTable,
			}
			for _, col := range snap.Schema {
				out.Schema = append(out.Schema, dataview.SQLiteColumn{
					Name:       col.Name,
					Type:       col.Type,
					NotNull:    col.NotNull,
					PrimaryKey: col.PrimaryKey,
				})
			}
			if snap.Data != nil {
				out.Data = &dataview.TabularData{
					Delimiter: ',',
					Headers:   snap.Data.Headers,
					Rows:      snap.Data.Rows,
					TotalRows: snap.Data.TotalRows,
					Truncated: snap.Data.Truncated,
				}
			}
			return out, nil
		},
	})
	defer ps.ClosePreview()

	uiTheme := theme.ToUIThemeWithRuler(tokens.Palette, tokens.Ruler)
	tt := ui.NewTester(func() {
		ui.Themed(uiTheme).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Panel(PanelProps{Tokens: tokens, State: ps})
		})
	}, 720, 620)
	defer tt.Close()

	if err := ps.OpenLink(context.Background(), nbLink); err != nil {
		t.Fatalf("OpenLink ipynb: %v", err)
	}
	tt.Frame()
	if ps.Mode() != ModeNotebook || ps.Notebook() == nil {
		t.Fatalf("expected ModeNotebook, got %v", ps.Mode())
	}
	if !tt.HasText("Python 3") || !tt.HasText("In [1]:") {
		t.Fatalf("expected notebook preview content, texts=%v", tt.Texts())
	}
	if err := tt.Click("Toggle preview source"); err != nil {
		t.Fatalf("click Toggle preview source: %v", err)
	}
	if !ps.ShowRawSource() {
		t.Fatal("expected ShowRawSource=true after toggle")
	}
	if err := tt.Click("Toggle preview source"); err != nil {
		t.Fatalf("click Toggle preview source back: %v", err)
	}
	if ps.ShowRawSource() {
		t.Fatal("expected ShowRawSource=false after toggling back")
	}

	badNBLink, _ := ResolveLink(badNBPath, tmp, localHost, nil)
	if err := ps.OpenLink(context.Background(), badNBLink); err != nil {
		t.Fatalf("OpenLink broken ipynb fallback: %v", err)
	}
	tt.Frame()
	if ps.Mode() != ModeText || ps.Notebook() != nil {
		t.Fatalf("expected graceful fallback to ModeText on broken ipynb, got mode=%v", ps.Mode())
	}

	if err := ps.OpenLink(context.Background(), csvLink); err != nil {
		t.Fatalf("OpenLink csv: %v", err)
	}
	tt.Frame()
	if ps.Mode() != ModeTabular || ps.Tabular() == nil {
		t.Fatalf("expected ModeTabular, got %v", ps.Mode())
	}
	if err := tt.Click("Auto chart"); err != nil {
		t.Fatalf("click Auto chart on CSV preview: %v", err)
	}

	if err := ps.OpenLink(context.Background(), tsvLink); err != nil {
		t.Fatalf("OpenLink tsv: %v", err)
	}
	tt.Frame()
	if ps.Mode() != ModeTabular || ps.Tabular() == nil || ps.Tabular().Delimiter != '\t' {
		t.Fatalf("expected TSV tabular preview, got mode=%v tab=%+v", ps.Mode(), ps.Tabular())
	}

	if err := ps.OpenLink(context.Background(), dbLink); err != nil {
		t.Fatalf("OpenLink sqlite: %v", err)
	}
	tt.Frame()
	if ps.Mode() != ModeSQLite || ps.SQLiteSnapshot() == nil || ps.SQLiteSnapshot().ActiveTable != "events" {
		t.Fatalf("expected ModeSQLite on events table, got mode=%v snap=%+v", ps.Mode(), ps.SQLiteSnapshot())
	}
	if err := tt.Click("Table notes"); err != nil {
		t.Fatalf("click Table notes in SQLite preview: %v", err)
	}
	if ps.SQLiteSnapshot().ActiveTable != "notes" {
		t.Fatalf("ActiveTable = %q, want notes", ps.SQLiteSnapshot().ActiveTable)
	}
	if !tt.HasText("read-only check") {
		t.Fatalf("expected notes table row text after switch, texts=%v", tt.Texts())
	}

	afterDBStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db after: %v", err)
	}
	if afterDBStat.Size() != beforeDBStat.Size() || !afterDBStat.ModTime().Equal(beforeDBStat.ModTime()) {
		t.Fatal("SQLite preview must never modify database file")
	}

	ps.ClosePreview()
	tt.Frame()
	if ps.Mode() != ModeEmpty || ps.Notebook() != nil || ps.Tabular() != nil || ps.SQLiteSnapshot() != nil {
		t.Fatalf("ClosePreview did not release structured preview state: mode=%v", ps.Mode())
	}
	assertReactiveClean(t, tt)
}

func TestPreviewC3_AsyncImageDecodePostsToUIThreadAndDropsStale(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "tiny.png")
	if err := os.WriteFile(imgPath, makePNGBytes(t, 4, 4), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	host := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	ps := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   host,
	})
	defer ps.ClosePreview()

	tt := ui.NewTester(func() {
		Panel(PanelProps{Tokens: testTokens(), State: ps, Title: "Preview"})
	}, 640, 480)
	defer tt.Close()
	tt.Frame()

	link, err := ResolveLink(imgPath, dir, host, nil)
	if err != nil {
		t.Fatalf("ResolveLink: %v", err)
	}
	for i := 0; i < 10; i++ {
		done := ps.OpenImageAsync(context.Background(), link)
		tt.Frame()
		if err := <-done; err != nil {
			t.Fatalf("OpenImageAsync #%d: %v", i, err)
		}
	}
	tt.Frame()
	if !tt.HasText("4x4 PNG") {
		t.Fatalf("expected 4x4 PNG badge after posted UI signal update, texts=%v", tt.Texts())
	}

	done := ps.OpenImageAsync(context.Background(), link)
	if err := <-done; err != nil {
		t.Fatalf("OpenImageAsync before ClosePreview: %v", err)
	}
	ps.ClosePreview()
	tt.Frame()
	if ps.Mode() != ModeEmpty || tt.HasText("4x4 PNG") {
		t.Fatalf("stale posted image callback overwrote closed preview: mode=%v texts=%v", ps.Mode(), tt.Texts())
	}
	assertReactiveClean(t, tt)
}

func TestPreviewC4_SetErrorCancelsInFlightImageDecode(t *testing.T) {
	host := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	started := make(chan struct{})
	release := make(chan struct{})
	rawPNG := makePNGBytes(t, 4, 4)

	ps := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   host,
		ImageDecoder: func(ctx context.Context, data []byte, limits ImageLimits) (*DecodedImage, error) {
			close(started)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return DecodeBoundedImage(ctx, data, limits)
			}
		},
	})
	defer ps.ClosePreview()

	dir := t.TempDir()
	imgLink, err := ResolveLink(filepath.Join(dir, "slow.png"), dir, host, nil)
	if err != nil {
		t.Fatalf("ResolveLink: %v", err)
	}
	done := ps.OpenImageBytesAsync(context.Background(), imgLink, rawPNG)
	<-started

	missing := filepath.Join(dir, "missing.ipynb")
	_ = ps.OpenNotebookFile(context.Background(), ResolvedLink{
		HostPath:   missing,
		NativePath: missing,
		Kind:       TargetNotebook,
	})
	if ps.Mode() != ModeError {
		t.Fatalf("expected ModeError after failed OpenNotebookFile, got %v", ps.Mode())
	}

	close(release)
	decErr := <-done
	if !errors.Is(decErr, context.Canceled) {
		t.Fatalf("expected context.Canceled from aborted image decode, got %v", decErr)
	}
	if ps.Mode() != ModeError {
		t.Fatalf("stale image decode overwrote ModeError: mode=%v", ps.Mode())
	}
}

func TestRemoteLinkNeverFallsBackToLocalFilesystem(t *testing.T) {
	dir := t.TempDir()
	localText := filepath.Join(dir, "secret.txt")
	localImg := filepath.Join(dir, "pic.png")
	localNB := filepath.Join(dir, "nb.ipynb")
	localCSV := filepath.Join(dir, "data.csv")
	localDB := filepath.Join(dir, "store.sqlite")
	if err := os.WriteFile(localText, []byte("LOCAL SECRET DATA\n"), 0o600); err != nil {
		t.Fatalf("write localText: %v", err)
	}
	if err := os.WriteFile(localImg, makePNGBytes(t, 4, 4), 0o600); err != nil {
		t.Fatalf("write localImg: %v", err)
	}
	if err := os.WriteFile(localNB, []byte(`{"cells":[],"metadata":{},"nbformat":4,"nbformat_minor":5}`), 0o600); err != nil {
		t.Fatalf("write localNB: %v", err)
	}
	if err := os.WriteFile(localCSV, []byte("a,b\n1,2\n"), 0o600); err != nil {
		t.Fatalf("write localCSV: %v", err)
	}
	if err := os.WriteFile(localDB, []byte("not-opened"), 0o600); err != nil {
		t.Fatalf("write localDB: %v", err)
	}

	remoteHost := workspace.Host{Kind: workspace.HostRemote, ID: "ssh:prod"}
	var imgDecCalls atomic.Int64
	ps := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   remoteHost,
		ImageFileDecoder: func(_ context.Context, _ string, _ ImageLimits) (*DecodedImage, error) {
			imgDecCalls.Add(1)
			return nil, errors.New("must not be called for remote link")
		},
	})
	defer ps.ClearPreview()

	makeRemote := func(p string, kind TargetKind) ResolvedLink {
		return ResolvedLink{
			Raw:        p,
			Host:       remoteHost,
			HostPath:   p,
			NativePath: "",
			Kind:       kind,
		}
	}

	textLink := makeRemote(localText, TargetText)
	if _, err := ResolveLocalPath(textLink); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("ResolveLocalPath(remote) err = %v, want ErrRemoteNotLocal", err)
	}
	if err := ps.OpenLink(context.Background(), textLink); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("OpenLink(remote text) err = %v, want ErrRemoteNotLocal", err)
	}
	if ps.Mode() != ModeError {
		t.Fatalf("OpenLink(remote text) mode = %v, want ModeError", ps.Mode())
	}
	if strings.Contains(ps.EditorState().Buffer.String(), "LOCAL SECRET DATA") {
		t.Fatal("remote preview leaked local filesystem text content")
	}

	if err := ps.OpenTextFile(context.Background(), textLink); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("OpenTextFile(remote) err = %v, want ErrRemoteNotLocal", err)
	}
	if err := <-ps.OpenImageAsync(context.Background(), makeRemote(localImg, TargetImage)); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("OpenImageAsync(remote) err = %v, want ErrRemoteNotLocal", err)
	}
	if imgDecCalls.Load() != 0 {
		t.Fatalf("ImageFileDecoder called %d times for remote link, want 0", imgDecCalls.Load())
	}
	if err := ps.OpenNotebookFile(context.Background(), makeRemote(localNB, TargetNotebook)); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("OpenNotebookFile(remote) err = %v, want ErrRemoteNotLocal", err)
	}
	if err := ps.OpenTabularFile(context.Background(), makeRemote(localCSV, TargetTabular)); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("OpenTabularFile(remote) err = %v, want ErrRemoteNotLocal", err)
	}
	if err := ps.OpenSQLiteFile(context.Background(), makeRemote(localDB, TargetSQLite), ""); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("OpenSQLiteFile(remote) err = %v, want ErrRemoteNotLocal", err)
	}

	var extCalls atomic.Int64
	if _, err := HandleClick(textLink, ui.Cmd, WithExternalOpener(func(_ ResolvedLink) error {
		extCalls.Add(1)
		return nil
	})); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("HandleClick(remote Cmd/Ctrl+Click) err = %v, want ErrRemoteNotLocal", err)
	}
	if extCalls.Load() != 0 {
		t.Fatalf("ExternalOpener called %d times for remote link, want 0", extCalls.Load())
	}
	if err := ps.OpenExternal(); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("OpenExternal(remote) err = %v, want ErrRemoteNotLocal", err)
	}
	if err := ps.RevealInExplorer(); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("RevealInExplorer(remote) err = %v, want ErrRemoteNotLocal", err)
	}

	resolvedRemote, err := ResolveLink("/etc/hosts", "/home/dev", remoteHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink(remote): %v", err)
	}
	if resolvedRemote.NativePath != "" {
		t.Fatalf("remote NativePath = %q, want empty", resolvedRemote.NativePath)
	}
	if err := ps.OpenLink(context.Background(), resolvedRemote); !errors.Is(err, ErrRemoteNotLocal) {
		t.Fatalf("OpenLink(ResolveLink remote) err = %v, want ErrRemoteNotLocal", err)
	}
}

func TestClearPreviewSilentVsClosePreviewOnClose(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "sample.go")
	if err := os.WriteFile(filePath, []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	var closeCalls atomic.Int64
	ps := NewPanelState(PanelConfig{
		Tokens: testTokens(),
		Host:   localHost,
		OnClose: func() {
			closeCalls.Add(1)
		},
	})

	link, err := ResolveLink(filePath, dir, localHost, nil)
	if err != nil {
		t.Fatalf("ResolveLink: %v", err)
	}
	if err := ps.OpenLink(context.Background(), link); err != nil {
		t.Fatalf("OpenLink: %v", err)
	}
	if ps.Mode() != ModeText {
		t.Fatalf("mode = %v, want ModeText", ps.Mode())
	}

	ps.ClearPreview()
	if ps.Mode() != ModeEmpty || ps.CurrentLink().HostPath != "" || ps.EditorState().Buffer.String() != "" {
		t.Fatalf("ClearPreview did not reset preview state: mode=%v link=%+v", ps.Mode(), ps.CurrentLink())
	}
	if closeCalls.Load() != 0 {
		t.Fatalf("ClearPreview invoked OnClose %d times, want 0", closeCalls.Load())
	}

	if err := ps.OpenLink(context.Background(), link); err != nil {
		t.Fatalf("re-OpenLink: %v", err)
	}
	ps.ClosePreview()
	if ps.Mode() != ModeEmpty {
		t.Fatalf("ClosePreview did not reset mode: %v", ps.Mode())
	}
	if closeCalls.Load() != 1 {
		t.Fatalf("ClosePreview invoked OnClose %d times, want 1", closeCalls.Load())
	}
}

func TestResolveLinkFileURIPercentEncodingNoDoubleUnescape(t *testing.T) {
	localHost := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	wslHost := workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}

	cases := []struct {
		name     string
		raw      string
		cwd      string
		host     workspace.Host
		wantPath string
		wantLine int
		wantCol  int
	}{
		{
			name:     "windows literal percent",
			raw:      "file:///D:/repo/50%25.txt",
			cwd:      `D:\repo`,
			host:     localHost,
			wantPath: `D:\repo\50%.txt`,
		},
		{
			name:     "windows percent-20 literal filename",
			raw:      "file:///D:/repo/a%2520b.md",
			cwd:      `D:\repo`,
			host:     localHost,
			wantPath: `D:\repo\a%20b.md`,
		},
		{
			name:     "windows double-encoded percent with location",
			raw:      "file:///D:/repo/a%2525b.txt:12:4",
			cwd:      `D:\repo`,
			host:     localHost,
			wantPath: `D:\repo\a%25b.txt`,
			wantLine: 12,
			wantCol:  4,
		},
		{
			name:     "windows encoded space",
			raw:      "file:///D:/repo/my%20file.md",
			cwd:      `D:\repo`,
			host:     localHost,
			wantPath: `D:\repo\my file.md`,
		},
		{
			name:     "wsl literal percent-20 filename",
			raw:      "file:///home/dev/a%2520b.md",
			cwd:      "/home/dev",
			host:     wslHost,
			wantPath: "/home/dev/a%20b.md",
		},
		{
			name:     "wsl host unc literal percent",
			raw:      "file://wsl.localhost/Ubuntu/home/dev/50%25.txt",
			cwd:      "/home/dev",
			host:     wslHost,
			wantPath: "/home/dev/50%.txt",
		},
		{
			name:     "leading slash windows drive path from agy",
			raw:      `/C:/Users/Alice/.gemini/antigravity-cli/brain/id/plan.json`,
			cwd:      `D:\repo`,
			host:     localHost,
			wantPath: `C:\Users\Alice\.gemini\antigravity-cli\brain\id\plan.json`,
		},
		{
			name:     "leading slash windows drive path with line",
			raw:      `/D:/repo/note.md:12`,
			cwd:      `D:\repo`,
			host:     localHost,
			wantPath: `D:\repo\note.md`,
			wantLine: 12,
		},
		{
			name:     "file URI with GitHub line range anchor",
			raw:      "file:///D:/repo/note.md#L10-L20",
			cwd:      `D:\repo`,
			host:     localHost,
			wantPath: `D:\repo\note.md`,
			wantLine: 10,
		},
		{
			name:     "file URI with line-col range anchor",
			raw:      "file:///D:/repo/note.md#L10C3-L20C8",
			cwd:      `D:\repo`,
			host:     localHost,
			wantPath: `D:\repo\note.md`,
			wantLine: 10,
			wantCol:  3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			link, err := ResolveLink(tc.raw, tc.cwd, tc.host, nil)
			if err != nil {
				t.Fatalf("ResolveLink(%q): %v", tc.raw, err)
			}
			if link.HostPath != tc.wantPath || link.Line != tc.wantLine || link.Column != tc.wantCol {
				t.Fatalf("ResolveLink(%q) = path=%q line=%d col=%d, want path=%q line=%d col=%d",
					tc.raw, link.HostPath, link.Line, link.Column, tc.wantPath, tc.wantLine, tc.wantCol)
			}
		})
	}

	if _, err := ResolveLink("file:///D:/repo/bad%ZZ.txt", `D:\repo`, localHost, nil); !errors.Is(err, ErrInvalidLink) {
		t.Fatalf("malformed escape err = %v, want ErrInvalidLink", err)
	}
	if _, err := ResolveLink("file:///tmp/a%3brm", `D:\repo`, localHost, nil); !errors.Is(err, ErrUnsafeLink) {
		t.Fatalf("encoded shell metachar err = %v, want ErrUnsafeLink", err)
	}
}

func TestPreviewReleasesEditorBufferOnModeSwitch(t *testing.T) {
	ps := NewPanelState(PanelConfig{Tokens: testTokens()})
	textLink := ResolvedLink{
		Host:       workspace.Host{Kind: workspace.HostLocal, ID: "local"},
		HostPath:   "notes.txt",
		NativePath: "notes.txt",
		Kind:       TargetText,
	}
	payload := []byte(strings.Repeat("preview buffer content\n", 200))
	if err := ps.OpenTextBytes(textLink, payload, int64(len(payload))); err != nil {
		t.Fatalf("OpenTextBytes: %v", err)
	}
	if ps.EditorState().Buffer.Len() == 0 {
		t.Fatal("expected text buffer populated in ModeText")
	}

	csvLink := ResolvedLink{
		Host:       workspace.Host{Kind: workspace.HostLocal, ID: "local"},
		HostPath:   "data.csv",
		NativePath: "data.csv",
		Kind:       TargetTabular,
	}
	if err := ps.OpenTabularBytes(context.Background(), csvLink, []byte("a,b\n1,2\n")); err != nil {
		t.Fatalf("OpenTabularBytes: %v", err)
	}
	if got := ps.EditorState().Buffer.Len(); got != 0 {
		t.Fatalf("editor buffer len after switching to ModeTabular = %d, want 0", got)
	}

	ps.SetShowRawSource(true)
	if ps.EditorState().Buffer.Len() == 0 {
		t.Fatal("expected raw source loaded into editor buffer when ShowRawSource=true")
	}
	ps.SetShowRawSource(false)
	if got := ps.EditorState().Buffer.Len(); got != 0 {
		t.Fatalf("editor buffer len after hiding raw source = %d, want 0", got)
	}
}
