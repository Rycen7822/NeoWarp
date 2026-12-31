package projects

import (
	"fmt"
	"math"
	"os"
	"strings"
	"sync"

	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	iconBell       = "bell"
	iconFilter     = "filter"
	iconFolderPlus = "folder-plus"
	iconHouse      = "house"
	iconLinux      = "linux"
	iconServer     = "server"
	iconQuestion   = "question"
)

const projectSVGOpen = `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" ` +
	`viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" ` +
	`stroke-linecap="round" stroke-linejoin="round">`

var (
	sidebarSVGOnce   sync.Once
	sidebarSVGCache  map[string]*ui.SVG
	avatarImgMu      sync.Mutex
	avatarImgCache   = map[string]*ui.Bitmap{}
	sidebarSVGRawMap = map[string]string{
		iconBell: projectSVGOpen +
			`<path d="M4.5 6.5a3.5 3.5 0 0 1 7 0c0 3 1.25 4.25 1.75 4.75H2.75C3.25 10.75 4.5 9.5 4.5 6.5Z"/>` +
			`<path d="M6.75 13a1.35 1.35 0 0 0 2.5 0"/></svg>`,
		iconFilter: projectSVGOpen +
			`<line x1="2.5" y1="4.5" x2="13.5" y2="4.5"/>` +
			`<line x1="4.5" y1="8" x2="11.5" y2="8"/>` +
			`<line x1="6.5" y1="11.5" x2="9.5" y2="11.5"/></svg>`,
		iconFolderPlus: projectSVGOpen +
			`<path d="M2 4.25C2 3.42 2.67 2.75 3.5 2.75H6.25L7.75 4.5H12.5` +
			`C13.33 4.5 14 5.17 14 6V12C14 12.83 13.33 13.5 12.5 13.5` +
			`H3.5C2.67 13.5 2 12.83 2 12V4.25Z"/>` +
			`<line x1="8" y1="7" x2="8" y2="11"/>` +
			`<line x1="6" y1="9" x2="10" y2="9"/></svg>`,
		iconHouse: projectSVGOpen +
			`<path d="M2.5 7.5L8 2.75L13.5 7.5"/>` +
			`<path d="M4.25 6.5V13.25H11.75V6.5"/>` +
			`<path d="M6.75 13.25V9.75H9.25V13.25"/></svg>`,
		iconLinux: projectSVGOpen +
			`<path d="M8 2.25c-1.7 0-2.75 1.2-2.75 3 0 .8.15 1.4-.35 2.25-.65 1.1-1.15 2.25-1.15 3.4` +
			` 0 1.4.95 2.35 2.25 2.35h4c1.3 0 2.25-.95 2.25-2.35 0-1.15-.5-2.3-1.15-3.4-.5-.85-.35-1.45-.35-2.25` +
			` 0-1.8-1.05-3-2.75-3Z"/>` +
			`<path d="M6.75 5.25h.01"/><path d="M9.25 5.25h.01"/>` +
			`<path d="M7.25 6.75L8 7.35L8.75 6.75"/></svg>`,
		iconServer: projectSVGOpen +
			`<rect x="2.25" y="2.5" width="11.5" height="4.5" rx="1.25"/>` +
			`<rect x="2.25" y="9" width="11.5" height="4.5" rx="1.25"/>` +
			`<line x1="5" y1="4.75" x2="5.01" y2="4.75"/>` +
			`<line x1="5" y1="11.25" x2="5.01" y2="11.25"/></svg>`,
		iconQuestion: projectSVGOpen +
			`<circle cx="8" cy="8" r="5.75"/>` +
			`<path d="M6.4 6.3a1.7 1.7 0 0 1 3.1.9c0 1.1-1.5 1.3-1.5 2.3"/>` +
			`<line x1="8" y1="11.75" x2="8.01" y2="11.75"/></svg>`,
	}
)

func initSidebarSVGs() {
	sidebarSVGOnce.Do(func() {
		sidebarSVGCache = make(map[string]*ui.SVG, len(sidebarSVGRawMap))
		for name, raw := range sidebarSVGRawMap {
			doc, err := ui.ParseSVG([]byte(raw))
			if err != nil {
				panic(fmt.Sprintf("projects: invalid svg %q: %v", name, err))
			}
			sidebarSVGCache[name] = doc
		}
	})
}

func renderSidebarIcon(name string, size float32) ui.Element {
	initSidebarSVGs()
	el := ui.Icon(sidebarSVGCache[name])
	if size > 0 {
		el.Style(s.Width(size), s.Height(size), s.NoShrink(true))
	}
	return el
}

const (
	runningSpinnerActiveFPS = 30
	runningSpinnerPausedFPS = 2
)

func renderRunningSpinner(size float32, color s.Color, paused *ui.Signal[bool]) {
	const sweepStep = (math.Pi * 1.45) / 3.0
	cosStep := math.Cos(sweepStep)
	sinStep := math.Sin(sweepStep)
	kFactor := (4.0 / 3.0) * math.Tan(sweepStep/4.0)
	var arc ui.Path
	ui.Box().Style(s.Size(size), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		cx := r.X + r.W/2
		cy := r.Y + r.H/2
		rad := min(r.W, r.H)/2 - 2
		if rad <= 0 {
			return
		}
		isPaused := paused != nil && paused.Peek()
		startAngle := -math.Pi / 2
		if !p.ReduceMotion() {
			if isPaused {
				phase := float64(p.Now().UnixMilli()%2000) / 2000.0
				startAngle += phase * 2 * math.Pi
				p.AnimationFrameRate(runningSpinnerPausedFPS)
			} else {
				phase := float64(p.Now().UnixMilli()%1000) / 1000.0
				startAngle += phase * 2 * math.Pi
				p.AnimationFrameRate(runningSpinnerActiveFPS)
			}
		}
		rf := float64(rad)
		c0, s0 := math.Cos(startAngle), math.Sin(startAngle)
		x0, y0 := float64(cx)+rf*c0, float64(cy)+rf*s0
		arc.Reset()
		arc.MoveTo(float32(x0), float32(y0))
		for range 3 {
			c1 := c0*cosStep - s0*sinStep
			s1 := s0*cosStep + c0*sinStep
			x1, y1 := float64(cx)+rf*c1, float64(cy)+rf*s1
			arc.CubeTo(
				float32(x0-kFactor*rf*s0), float32(y0+kFactor*rf*c0),
				float32(x1+kFactor*rf*s1), float32(y1-kFactor*rf*c1),
				float32(x1), float32(y1),
			)
			c0, s0, x0, y0 = c1, s1, x1, y1
		}
		p.StrokePath(&arc, 1.5, color)
	})
}

func projectBadgeColor(raw string) s.Color {
	if norm, ok := coreprojects.NormalizeHexColor(raw); ok {
		if c, ok := kit.ParseHexColor(norm); ok {
			return c
		}
	}
	c, _ := kit.ParseHexColor(coreprojects.DefaultBadgeColor)
	return c
}

func badgeInkColor(p theme.DerivedPalette, bg s.Color) s.Color {
	bgRGBA := theme.RGBA{R: bg.R, G: bg.G, B: bg.B, A: 255}
	return kit.Color(theme.PickContrastingColor(bgRGBA, p.Raw.Background, p.TextMain))
}

func loadAvatarBitmap(filePath string) *ui.Bitmap {
	clean := strings.TrimSpace(filePath)
	if clean == "" {
		return nil
	}
	avatarImgMu.Lock()
	if bmp, ok := avatarImgCache[clean]; ok {
		avatarImgMu.Unlock()
		return bmp
	}
	avatarImgMu.Unlock()

	data, err := os.ReadFile(clean)
	if err != nil {
		return nil
	}
	bmp, err := ui.DecodeBitmapScaled(data, 48)
	if err != nil {
		return nil
	}
	avatarImgMu.Lock()
	if len(avatarImgCache) > 64 {
		clear(avatarImgCache)
	}
	avatarImgCache[clean] = bmp
	avatarImgMu.Unlock()
	return bmp
}

func RenderProjectAvatar(t kit.Tokens, displayName, iconKind, iconValue, badgeColor string) ui.Element {
	bg := projectBadgeColor(badgeColor)
	ink := badgeInkColor(t.Palette, bg)
	kind := strings.ToLower(strings.TrimSpace(iconKind))
	val := strings.TrimSpace(iconValue)

	if kind == coreprojects.IconKindImage {
		if bmp := loadAvatarBitmap(val); bmp != nil {
			return ui.Box().Style(
				s.Size(22),
				s.Radius(kit.RadiusSM),
				s.Overflow(s.Clip),
				s.NoShrink(true),
			).Children(func() {
				ui.Image(bmp).Style(s.Size(22), s.Radius(kit.RadiusSM))
			})
		}
	}

	if kind == coreprojects.IconKindEmoji && val != "" {
		return ui.Row().Style(
			s.Size(22),
			s.Radius(kit.RadiusSM),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(kit.Color(t.Palette.Surface2)),
			s.NoShrink(true),
		).Children(func() {
			ui.Text(val).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.IconSizeMicro),
				s.NoWrap(true),
			)
		})
	}

	if kind == coreprojects.IconKindLucide {
		return ui.Row().Style(
			s.Size(22),
			s.Radius(kit.RadiusSM),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(bg),
			s.TextColor(ink),
			s.NoShrink(true),
		).Children(func() {
			renderLucideProjectIcon(val, kit.IconSizeMicro)
		})
	}

	letters := strings.ToUpper(val)
	if letters == "" {
		letters = coreprojects.SuggestMonogram(displayName, nil)
	}
	if runes := []rune(letters); len(runes) > 2 {
		letters = string(runes[:2])
	}
	return ui.Row().Style(
		s.Size(22),
		s.Radius(kit.RadiusSM),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Background(bg),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(letters).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Bold),
			s.TextColor(ink),
			s.NoWrap(true),
		)
	})
}

func renderLucideProjectIcon(name string, size float32) ui.Element {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "house", "home":
		return renderSidebarIcon(iconHouse, size)
	case "code", "file-code":
		return icons.Render(icons.CodeFile, size)
	case "terminal":
		return icons.Render(icons.Terminal, size)
	case "git", "git-branch":
		return icons.Render(icons.Git, size)
	case "server":
		return renderSidebarIcon(iconServer, size)
	case "agent", "bot":
		return icons.Render(icons.Agent, size)
	default:
		return icons.Render(icons.Folder, size)
	}
}

func RenderHarnessIcon(agent string, size float32) ui.Element {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "codex":
		return icons.Render(icons.ProviderCodex, size)
	case "pi":
		return icons.Render(icons.ProviderPi, size)
	case "claude":
		return icons.Render(icons.ProviderClaude, size)
	case "agy", "antigravity":
		return icons.Render(icons.ProviderAntigravity, size)
	case "opencode":
		return icons.Render(icons.CodeFile, size)
	case "hermes":
		return icons.Render(icons.ProviderHermes, size)
	default:
		return icons.Render(icons.Agent, size)
	}
}
