package desktop_ui_test

import (
	"encoding/json"
	"encoding/xml"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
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
		icons.NeoWarp,
		"logo",
		"neowarp-logo",
		icons.Terminal,
		icons.File,
		icons.FileCode,
		icons.Folder,
		icons.FolderOpen,
		icons.Git,
		"git-branch",
		icons.GitDiff,
		icons.GitCommit,
		icons.Split,
		"split-horizontal",
		icons.SplitVertical,
		icons.Sidebar,
		icons.Close,
		icons.Plus,
		icons.Search,
		icons.Settings,
		icons.Project,
		icons.Agent,
		icons.SubagentSpawn,
		icons.SubagentKill,
		icons.SwarmView,
		"chevron",
		icons.ChevronRight,
		icons.ChevronDown,
		icons.ChevronLeft,
		icons.ChevronUp,
		icons.Play,
		icons.Stop,
		icons.Copy,
		icons.ExternalLink,
		icons.Check,
		icons.Warning,
		icons.Error,
		icons.Refresh,
		icons.ProviderCodex,
		icons.ProviderClaude,
		icons.ProviderPi,
		icons.ProviderHermes,
		icons.ProviderAntigravity,
		icons.Pin,
		icons.TodoList,
		icons.StepMCP,
		icons.StepEdit,
		icons.StepRead,
	}

	for _, name := range required {
		svg, ok := icons.Lookup(name)
		if !ok || svg == nil {
			t.Errorf("Lookup(%q) = (%v, %v), want non-nil SVG", name, svg, ok)
		}
		raw, rawOK := icons.RawSVG(name)
		if !rawOK || raw == "" {
			t.Errorf("RawSVG(%q) failed", name)
		}
	}

	if icons.Logo() == nil {
		t.Fatal("Logo() returned nil")
	}

	if svg, ok := icons.Lookup("SPLIT_VERTICAL"); !ok || svg == nil {
		t.Fatal("Lookup(\"SPLIT_VERTICAL\") should normalize case and underscores")
	}

	if svg, ok := icons.Lookup("nonexistent-icon-xyz"); ok || svg != nil {
		t.Fatalf("expected unknown lookup to return (nil, false), got (%v, %v)", svg, ok)
	}
	if raw, ok := icons.RawSVG("nonexistent-icon-xyz"); ok || raw != "" {
		t.Fatalf("expected unknown RawSVG to return (\"\", false), got (%q, %v)", raw, ok)
	}
}

func TestSymbolsFileAndFolderIconsResolveAndRasterize(t *testing.T) {
	fileCases := []struct {
		path   string
		wantID string
	}{
		{"README.md", "markdown"},
		{"/home/xu/project/check_artifacts.py", "python"},
		{"manifest.json", "brackets-yellow"},
		{`D:\dev\NeoWarp\desktop\icons\file_icons.go`, "go"},
		{"go.mod", "go-mod"},
		{"Dockerfile", "docker"},
		{"package.json", "node"},
		{"app.test.ts", "ts-test"},
		{"index.tsx", "react-ts"},
		{"Cargo.toml", "gear"},
		{"script.ps1", "shell"},
		{".gitignore", "git"},
		{"unknown.noextxyz", "document"},
	}
	for _, tc := range fileCases {
		got := icons.ResolveFileIconID(tc.path)
		if got != tc.wantID {
			t.Errorf("ResolveFileIconID(%q) = %q, want %q", tc.path, got, tc.wantID)
		}
		svg, ok := icons.FileIconSVG(tc.path)
		if !ok || svg == nil {
			t.Fatalf("FileIconSVG(%q) failed", tc.path)
		}
		img := svg.Image(16, 16, color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF})
		if countNonZeroAlpha(img) == 0 {
			t.Errorf("FileIconSVG(%q) rasterized empty", tc.path)
		}
	}

	if got := icons.ResolveFolderIconID("src", false); got != "folder-orange-code" {
		t.Errorf("ResolveFolderIconID(src) = %q, want folder-orange-code", got)
	}
	if svg, ok := icons.FolderIconSVG("src", true); !ok || svg == nil {
		t.Fatal("FolderIconSVG(src, true) failed")
	}

	mdSVG, _ := icons.FileIconSVG("README.md")
	mdImg := mdSVG.Image(24, 24, color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF})
	hasBlue := false
	for y := 0; y < 24 && !hasBlue; y++ {
		for x := 0; x < 24; x++ {
			px := mdImg.RGBAAt(x, y)
			if px.A > 128 && px.B > px.R+40 {
				hasBlue = true
				break
			}
		}
	}
	if !hasBlue {
		t.Fatal("expected README.md icon to preserve blue color pixels")
	}

	ids := icons.SymbolIconIDs()
	if len(ids) < 250 {
		t.Fatalf("expected >= 250 symbol icon definitions, got %d", len(ids))
	}
	for _, id := range ids {
		svg, ok := icons.LookupSymbolSVG(id)
		if !ok || svg == nil {
			t.Errorf("LookupSymbolSVG(%q) failed", id)
			continue
		}
		img := svg.Image(16, 16, color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF})
		if countNonZeroAlpha(img) == 0 {
			t.Errorf("symbol icon %q rasterized empty", id)
		}
	}
}

func TestAllRegisteredSVGsMatchLinearSpecAndRasterize(t *testing.T) {
	fxPath := filepath.Join("..", "..", "..", "fixtures", "ui-reference", "ui-tokens.json")
	fxBytes, err := os.ReadFile(fxPath)
	if err != nil {
		t.Fatalf("read %s: %v", fxPath, err)
	}
	var fx iconSpecFixture
	if err := json.Unmarshal(fxBytes, &fx); err != nil {
		t.Fatalf("unmarshal %s: %v", fxPath, err)
	}
	if float32(icons.StrokeWidthPX) != fx.Icons.ADELinearIconSpec.StrokeWidthPX ||
		float32(icons.StrokeWidthPX) != theme.IconStrokeWidthPX {
		t.Fatalf("StrokeWidthPX=%v mismatches fixture=%v / theme=%v",
			icons.StrokeWidthPX, fx.Icons.ADELinearIconSpec.StrokeWidthPX, theme.IconStrokeWidthPX)
	}
	if icons.GridSizePX != fx.Icons.ADELinearIconSpec.GridSizePX || icons.GridSizePX != theme.IconGridSizePX {
		t.Fatalf("GridSizePX=%d mismatches fixture=%d / theme=%d",
			icons.GridSizePX, fx.Icons.ADELinearIconSpec.GridSizePX, theme.IconGridSizePX)
	}

	names := icons.Names()
	if len(names) < 20 {
		t.Fatalf("expected >= 20 canonical icons, got %d", len(names))
	}

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			raw, ok := icons.RawSVG(name)
			if !ok {
				t.Fatalf("RawSVG(%q) missing", name)
			}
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
			if root.ViewBox != icons.ViewBox || root.Width != "16" || root.Height != "16" {
				t.Errorf("%s geometry = %sx%s viewBox=%q, want 16x16 %q",
					name, root.Width, root.Height, root.ViewBox, icons.ViewBox)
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

			svg, ok := icons.Lookup(name)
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

			img := svg.Image(16, 16, color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF})
			if countNonZeroAlpha(img) == 0 {
				t.Errorf("%s rasterized to an empty 16x16 bitmap", name)
			}

			hi := svg.Image(64, 64, color.NRGBA{R: 0xCC, G: 0xCC, B: 0xCC, A: 0xFF})
			minX, minY, maxX, maxY := 64, 64, -1, -1
			for y := 0; y < 64; y++ {
				for x := 0; x < 64; x++ {
					if hi.RGBAAt(x, y).A > 16 {
						minX, maxX = min(minX, x), max(maxX, x)
						minY, maxY = min(minY, y), max(maxY, y)
					}
				}
			}
			cx := float64(minX+maxX+1) * 16.0 / 128.0
			cy := float64(minY+maxY+1) * 16.0 / 128.0
			if cx < 7.0 || cx > 9.0 || cy < 7.0 || cy > 9.0 {
				t.Errorf("%s optical center = (%.2f, %.2f), want within [7.0, 9.0]", name, cx, cy)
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
			icons.Render(icons.Terminal, 16).Label("sized-terminal")
			icons.Render(icons.NeoWarp, 24).Label("sized-logo")
			icons.Render(icons.Search, 0).Label("inherited-search")
			icons.Render("unknown-icon", 16).Label("missing-icon")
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

func renderMonochromeProvider64(t *testing.T, name string) *image.RGBA {
	t.Helper()
	svg, ok := icons.Lookup(name)
	if !ok || svg == nil {
		t.Fatalf("%s not registered", name)
	}
	img := svg.Image(64, 64, color.NRGBA{R: 0x9A, G: 0x9A, B: 0xA2, A: 0xFF})
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			c := img.RGBAAt(x, y)
			if c.A > 0 && (absInt(int(c.R)-int(c.G)) > 2 || absInt(int(c.B)-int(c.R)) > 10) {
				t.Fatalf("%s expected pure monochrome tint at (%d,%d), got %+v", name, x, y, c)
			}
		}
	}
	return img
}

func TestProviderCodexBlossomSilhouette(t *testing.T) {
	img := renderMonochromeProvider64(t, icons.ProviderCodex)
	if img.RGBAAt(32, 32).A > 16 {
		t.Fatalf("expected hollow center hexagon at (32,32), got alpha=%d", img.RGBAAt(32, 32).A)
	}
	filled := 0
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] > 128 {
			filled++
		}
	}
	if filled < 700 || filled > 2200 {
		t.Fatalf("unexpected blossom filled pixel count at 64x64: %d", filled)
	}
}

func TestProviderPiGeometricSilhouette(t *testing.T) {
	img := renderMonochromeProvider64(t, icons.ProviderPi)
	if img.RGBAAt(10, 10).A < 200 || img.RGBAAt(54, 48).A < 200 {
		t.Fatalf("expected top-left frame and bottom-right pillar filled, got (%d, %d)",
			img.RGBAAt(10, 10).A, img.RGBAAt(54, 48).A)
	}
	if img.RGBAAt(25, 25).A > 16 || img.RGBAAt(54, 14).A > 16 || img.RGBAAt(32, 54).A > 16 {
		t.Fatalf("expected inner square, top-right corner, and bottom gap hollow, got (%d, %d, %d)",
			img.RGBAAt(25, 25).A, img.RGBAAt(54, 14).A, img.RGBAAt(32, 54).A)
	}
}

func TestProviderAntigravitySolidSilhouetteAndSymmetry(t *testing.T) {
	img := renderMonochromeProvider64(t, icons.ProviderAntigravity)
	if img.RGBAAt(32, 20).A < 200 {
		t.Fatalf("expected solid upper dome at (32,20), got alpha=%d", img.RGBAAt(32, 20).A)
	}
	if img.RGBAAt(32, 46).A > 16 {
		t.Fatalf("expected hollow lower inner arch at (32,46), got alpha=%d", img.RGBAAt(32, 46).A)
	}
	if img.RGBAAt(8, 54).A < 100 || img.RGBAAt(55, 54).A < 100 {
		t.Fatalf("expected flared lower feet filled, got left=%d right=%d",
			img.RGBAAt(8, 54).A, img.RGBAAt(55, 54).A)
	}
}

func TestSwarmViewCircularOutlineAndCenterDot(t *testing.T) {
	img := renderMonochromeProvider64(t, icons.SwarmView)
	if img.RGBAAt(32, 32).A < 200 {
		t.Fatalf("expected solid center dot at (32,32), got alpha=%d", img.RGBAAt(32, 32).A)
	}
	if img.RGBAAt(32, 5).A == 0 && img.RGBAAt(32, 6).A == 0 {
		t.Fatalf("expected outer circle stroke near top (32,5..6), got alpha=(%d,%d)",
			img.RGBAAt(32, 5).A, img.RGBAAt(32, 6).A)
	}
	if img.RGBAAt(58, 32).A == 0 && img.RGBAAt(59, 32).A == 0 {
		t.Fatalf("expected outer circle stroke near right (58..59,32), got alpha=(%d,%d)",
			img.RGBAAt(58, 32).A, img.RGBAAt(59, 32).A)
	}
	if img.RGBAAt(8, 8).A > 0 || img.RGBAAt(55, 8).A > 0 {
		t.Fatalf("expected old corner brackets removed at (8,8)/(55,8), got alpha=(%d,%d)",
			img.RGBAAt(8, 8).A, img.RGBAAt(55, 8).A)
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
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
