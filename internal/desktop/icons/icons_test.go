package icons

import (
	"encoding/json"
	"encoding/xml"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type iconSpecFixture struct {
	Icons struct {
		ADELinearIconSpec struct {
			StrokeWidthPX float32 `json:"stroke_width_px"`
			GridSizePX    int     `json:"grid_size_px"`
		} `json:"ade_linear_icon_spec"`
	} `json:"icons"`
}

func TestEssentialIconsAndAliasesRegistered(t *testing.T) {
	required := []string{
		NeoWarp,
		"logo",
		"neowarp-logo",
		Terminal,
		File,
		FileCode,
		Folder,
		FolderOpen,
		Git,
		"git-branch",
		GitDiff,
		GitCommit,
		Split,
		"split-horizontal",
		SplitVertical,
		Sidebar,
		Close,
		Plus,
		Search,
		Settings,
		Project,
		Agent,
		"chevron",
		ChevronRight,
		ChevronDown,
		ChevronLeft,
		ChevronUp,
		Play,
		Stop,
		Copy,
		ExternalLink,
		Check,
		Warning,
		Error,
		Refresh,
	}

	for _, name := range required {
		svg, ok := Lookup(name)
		if !ok || svg == nil {
			t.Errorf("Lookup(%q) = (%v, %v), want non-nil SVG", name, svg, ok)
		}
		raw, rawOK := RawSVG(name)
		if !rawOK || raw == "" {
			t.Errorf("RawSVG(%q) failed", name)
		}
	}

	if Logo() == nil {
		t.Fatal("Logo() returned nil")
	}

	// Case-insensitive and underscore normalization.
	if svg, ok := Lookup("SPLIT_VERTICAL"); !ok || svg == nil {
		t.Fatal("Lookup(\"SPLIT_VERTICAL\") should normalize case and underscores")
	}

	// Unknown icon lookup returns false cleanly.
	if svg, ok := Lookup("nonexistent-icon-xyz"); ok || svg != nil {
		t.Fatalf("expected unknown lookup to return (nil, false), got (%v, %v)", svg, ok)
	}
	if raw, ok := RawSVG("nonexistent-icon-xyz"); ok || raw != "" {
		t.Fatalf("expected unknown RawSVG to return (\"\", false), got (%q, %v)", raw, ok)
	}
}

func TestAllRegisteredSVGsMatchLinearSpecAndRasterize(t *testing.T) {
	// Verify icon spec constants against fixtures/ui-reference/ui-tokens.json.
	fxPath := filepath.Join("..", "..", "..", "fixtures", "ui-reference", "ui-tokens.json")
	fxBytes, err := os.ReadFile(fxPath)
	if err != nil {
		t.Fatalf("read %s: %v", fxPath, err)
	}
	var fx iconSpecFixture
	if err := json.Unmarshal(fxBytes, &fx); err != nil {
		t.Fatalf("unmarshal %s: %v", fxPath, err)
	}
	if float32(StrokeWidthPX) != fx.Icons.ADELinearIconSpec.StrokeWidthPX ||
		float32(StrokeWidthPX) != theme.IconStrokeWidthPX {
		t.Fatalf("StrokeWidthPX=%v mismatches fixture=%v / theme=%v",
			StrokeWidthPX, fx.Icons.ADELinearIconSpec.StrokeWidthPX, theme.IconStrokeWidthPX)
	}
	if GridSizePX != fx.Icons.ADELinearIconSpec.GridSizePX || GridSizePX != theme.IconGridSizePX {
		t.Fatalf("GridSizePX=%d mismatches fixture=%d / theme=%d",
			GridSizePX, fx.Icons.ADELinearIconSpec.GridSizePX, theme.IconGridSizePX)
	}

	names := Names()
	if len(names) < 20 {
		t.Fatalf("expected >= 20 canonical icons, got %d", len(names))
	}

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			raw, ok := RawSVG(name)
			if !ok {
				t.Fatalf("RawSVG(%q) missing", name)
			}
			// Valid XML structure.
			var root struct {
				XMLName        xml.Name `xml:"svg"`
				Width          string   `xml:"width,attr"`
				Height         string   `xml:"height,attr"`
				ViewBox        string   `xml:"viewBox,attr"`
				Fill           string   `xml:"fill,attr"`
				Stroke         string   `xml:"stroke,attr"`
				StrokeWidth    string   `xml:"stroke-width,attr"`
				StrokeLinecap  string   `xml:"stroke-linecap,attr"`
				StrokeLinejoin string   `xml:"stroke-linejoin,attr"`
			}
			if err := xml.Unmarshal([]byte(raw), &root); err != nil {
				t.Fatalf("xml.Unmarshal(%q): %v", name, err)
			}
			if root.ViewBox != ViewBox || root.Width != "16" || root.Height != "16" {
				t.Errorf("%s geometry = %sx%s viewBox=%q, want 16x16 %q",
					name, root.Width, root.Height, root.ViewBox, ViewBox)
			}
			if root.Fill != "none" || root.Stroke != "currentColor" || root.StrokeWidth != "1.5" {
				t.Errorf("%s stroke spec = fill:%q stroke:%q width:%q, want none/currentColor/1.5",
					name, root.Fill, root.Stroke, root.StrokeWidth)
			}
			if root.StrokeLinecap != "round" || root.StrokeLinejoin != "round" {
				t.Errorf("%s stroke caps/joins = %q/%q, want round/round",
					name, root.StrokeLinecap, root.StrokeLinejoin)
			}
			if strings.Contains(strings.ToLower(raw), "warp.dev") ||
				strings.Contains(strings.ToLower(raw), "agpl") {
				t.Errorf("%s contains forbidden attribution marker", name)
			}

			// Parses cleanly in MyGo with zero unsupported SVG elements.
			svg, ok := Lookup(name)
			if !ok || svg == nil {
				t.Fatalf("Lookup(%q) failed", name)
			}
			w, h := svg.Size()
			if w != 16 || h != 16 {
				t.Errorf("%s parsed size = %vx%v, want 16x16", name, w, h)
			}
			if unsup := svg.Unsupported(); len(unsup) != 0 {
				t.Errorf("%s has unsupported SVG features: %v", name, unsup)
			}

			// Rasterizing at 16x16 draws visible stroke pixels.
			img := svg.Image(16, 16, color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF})
			if countNonZeroAlpha(img) == 0 {
				t.Errorf("%s rasterized to an empty 16x16 bitmap", name)
			}
		})
	}
}

func TestRenderReturnsMyGoIconWithSizeAndTextColorInheritance(t *testing.T) {
	tint := style.RGB(0x3B, 0x78, 0xFF)
	bg := style.RGB(0x0C, 0x0C, 0x0C)

	tt := ui.NewTester(func() {
		ui.Row().Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
			style.Background(bg),
			style.TextColor(tint),
			style.FontSize(20),
			style.Gap(8),
			style.Padding(8),
		).Children(func() {
			Render(Terminal, 16).Label("sized-terminal")
			Render(NeoWarp, 24).Label("sized-logo")
			Render(Search, 0).Label("inherited-search")
			Render("unknown-icon", 16).Label("missing-icon")
		})
	}, 200, 64)

	termBox, ok := tt.Find("sized-terminal")
	if !ok {
		t.Fatal("sized-terminal not found in tester tree")
	}
	if termBox.W != 16 || termBox.H != 16 {
		t.Errorf("sized-terminal bounds = %vx%v, want 16x16", termBox.W, termBox.H)
	}

	logoBox, ok := tt.Find("sized-logo")
	if !ok {
		t.Fatal("sized-logo not found in tester tree")
	}
	if logoBox.W != 24 || logoBox.H != 24 {
		t.Errorf("sized-logo bounds = %vx%v, want 24x24", logoBox.W, logoBox.H)
	}

	inheritedBox, ok := tt.Find("inherited-search")
	if !ok {
		t.Fatal("inherited-search not found in tester tree")
	}
	if inheritedBox.W != 20 || inheritedBox.H != 20 {
		t.Errorf("inherited-search bounds = %vx%v, want 20x20 (parent font size)", inheritedBox.W, inheritedBox.H)
	}

	// Verify rendered pixels inside sized-logo contain the inherited blue tint.
	img := tt.Image()
	tintedPixels := 0
	for y := int(logoBox.Y); y < int(logoBox.Y+logoBox.H); y++ {
		for x := int(logoBox.X); x < int(logoBox.X+logoBox.W); x++ {
			c := img.RGBAAt(x, y)
			if c.B > c.R+20 && c.B > 60 {
				tintedPixels++
			}
		}
	}
	if tintedPixels == 0 {
		t.Errorf("expected sized-logo to render tinted pixels inheriting TextColor %+v", tint)
	}
}

func countNonZeroAlpha(img *image.RGBA) int {
	n := 0
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] > 0 {
			n++
		}
	}
	return n
}
