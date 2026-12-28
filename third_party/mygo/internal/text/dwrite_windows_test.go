//go:build windows && (amd64 || arm64)

package text

import (
	"runtime"
	"slices"
	"testing"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

// Each engine's in-memory loader reads a font's data where the app keeps
// it, through the owner register gives it (fontData), rather than copying
// it: a copy an engine, as each Tester's has, grew a test process by a
// large font's size a Tester (#1902). DirectWrite holds the owner of the
// data it does not copy, once more for each engine, and each engine still
// lays out with the font. Go Mono is monospaced, so "iiiiiiii" is as wide
// as "mmmmmmmm" only in it.
func TestDWriteRegisterKeepsFontDataInPlace(t *testing.T) {
	const family = "MyGo Test Owned Mono"
	data := slices.Clone(gomono.TTF) // on the heap, which register pins
	monospaced := func(s *System) bool {
		width := func(text string) float32 {
			return s.Layout(Params{Text: text, Style: Style{Size: 20, Family: family}}).Lines[0].Width
		}
		i, m := width("iiiiiiii"), width("mmmmmmmm")
		return i > m-0.5 && i < m+0.5
	}
	var systems []*System
	for i := range 3 {
		s := newSystem()
		if i == 0 {
			s.mu.Lock()
			added := s.engine().(*dwrite).factory5 != 0
			s.mu.Unlock()
			if !added {
				t.Skip("no IDWriteFactory5 (Windows 10 version 1703)")
			}
		}
		before := fontData.owner.refs.Load()
		if err := s.RegisterFont(data, family); err != nil {
			t.Fatal(err)
		}
		if got := fontData.owner.refs.Load(); got <= before {
			t.Errorf("engine %d: DirectWrite holds the owner of the font's data %d times, as before registering it: it copied the data", i+1, got)
		}
		if !monospaced(s) {
			t.Errorf("engine %d: text does not use the registered font", i+1)
		}
		systems = append(systems, s)
	}
	fontData.mu.Lock()
	pinned := fontData.pinned[&data[0]]
	fontData.mu.Unlock()
	if !pinned {
		t.Error("the font's data is not pinned")
	}
	runtime.KeepAlive(systems)
}

func TestDWriteClearTypePositionsFour(t *testing.T) {
	s := newSystem()
	s.mu.Lock()
	eng, ok := s.engine().(*dwrite)
	if !ok {
		s.mu.Unlock()
		t.Skip("no DirectWrite engine")
	}
	eng.settings()
	if !eng.clearType {
		s.mu.Unlock()
		t.Skip("ClearType disabled on host")
	}
	f := eng.font(Style{Size: 14})
	n, round := eng.positions(f, 1, true)
	s.mu.Unlock()
	if n != 4 || !round {
		t.Fatalf("ClearType positions = (%d, %v), want (4, true)", n, round)
	}
}

func TestDWriteHiDPIGrayscaleUsesMaskAtlas(t *testing.T) {
	s := newSystem()
	s.mu.Lock()
	eng, ok := s.engine().(*dwrite)
	if !ok {
		s.mu.Unlock()
		t.Skip("no DirectWrite engine")
	}
	eng.settings()
	f := eng.font(Style{Size: 14})
	n, round := eng.positions(f, 1.5, true)
	b := eng.glyph(f, uint32('A'), 1.5, 0, 0, true)
	s.mu.Unlock()
	if n != 4 || !round {
		t.Fatalf("HiDPI positions = (%d, %v), want (4, true)", n, round)
	}
	if b.subpixel {
		t.Fatal("expected HiDPI (scale=1.5) glyph to use 1B/px grayscale alpha instead of ClearType")
	}
}

func TestDWriteRegisterFontsBatch(t *testing.T) {
	s := newSystem()
	s.mu.Lock()
	hasFactory5 := s.engine().(*dwrite).factory5 != 0
	s.mu.Unlock()
	if !hasFactory5 {
		t.Skip("no IDWriteFactory5 (Windows 10 version 1703)")
	}
	const family = "MyGo Test Batch Sans"
	if err := s.RegisterFonts([][]byte{goregular.TTF, gobold.TTF, goitalic.TTF}, family); err != nil {
		t.Fatalf("RegisterFonts: %v", err)
	}
	width := func(weight int, italic bool) float32 {
		return s.Layout(Params{
			Text:  "The quick brown fox jumps over 0123456789",
			Style: Style{Size: 32, Family: family, Weight: weight, Italic: italic},
		}).Width
	}
	reg, bold, italic := width(400, false), width(700, false), width(400, true)
	if reg == bold || reg == italic {
		t.Fatalf("batch-registered faces did not distinguish styles: reg=%v bold=%v italic=%v", reg, bold, italic)
	}
	// A failing batch must not corrupt existing custom fonts.
	beforeColl := s.engine().(*dwrite).custom
	if err := s.RegisterFonts([][]byte{gomono.TTF, []byte("not-a-font")}, "MyGo Test Bad Batch"); err == nil {
		t.Fatal("expected error for invalid font in batch")
	}
	if s.engine().(*dwrite).custom != beforeColl {
		t.Fatal("failed RegisterFonts mutated custom collection")
	}
}
