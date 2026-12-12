package projects

import (
	"fmt"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const linearSVGHead = `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" ` +
	`viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" ` +
	`stroke-linecap="round" stroke-linejoin="round">`

func wrapLinearSVG(body string) string {
	return fmt.Sprintf("%s%s</svg>", linearSVGHead, body)
}

// Clean-room 16x16 1.5px-stroke linear currentColor SVGs for CLI providers and
// Projects controls (pin/history). Zero hardcoded colors.
var localIconSVGs = map[string]string{
	"provider-codex": wrapLinearSVG(
		`<polygon points="8,1.75 13.4,4.88 13.4,11.12 8,14.25 2.6,11.12 2.6,4.88"/>` +
			`<circle cx="8" cy="8" r="2.25"/>`,
	),
	"provider-claude": wrapLinearSVG(
		`<path d="M8 2V14"/><path d="M2 8H14"/>` +
			`<path d="M3.75 3.75L12.25 12.25"/><path d="M12.25 3.75L3.75 12.25"/>`,
	),
	"provider-pi": wrapLinearSVG(
		`<path d="M3 4.25H13"/><path d="M5.75 4.25V12.5"/>` +
			`<path d="M10.25 4.25V11C10.25 12 11 12.5 12 12.5"/>`,
	),
	"provider-hermes": wrapLinearSVG(
		`<path d="M3.5 3V13"/><path d="M12.5 3V13"/>` +
			`<path d="M3.5 8H12.5"/><path d="M5.75 5.25L8 3.25L10.25 5.25"/>`,
	),
	"pin": wrapLinearSVG(
		`<path d="M6 2.5H10L9.25 6.5L11.75 8.5V10H4.25V8.5L6.75 6.5L6 2.5Z"/>` +
			`<path d="M8 10V14"/>`,
	),
	"history": wrapLinearSVG(
		`<path d="M3 8A5 5 0 1 0 4.6 4.35"/>` +
			`<path d="M3 3V6H6"/><path d="M8 5.25V8.25L10.25 9.5"/>`,
	),
}

var (
	localIconsOnce sync.Once
	parsedLocalSVG map[string]*ui.SVG
)

func initLocalIcons() {
	localIconsOnce.Do(func() {
		parsedLocalSVG = make(map[string]*ui.SVG, len(localIconSVGs))
		for name, raw := range localIconSVGs {
			doc, err := ui.ParseSVG([]byte(raw))
			if err != nil {
				panic(fmt.Sprintf("projects: invalid linear SVG %q: %v", name, err))
			}
			parsedLocalSVG[name] = doc
		}
	})
}

func renderLocalIcon(name string, size float32) ui.Element {
	initLocalIcons()
	el := ui.Icon(parsedLocalSVG[name])
	if size > 0 {
		el.Style(s.Width(size), s.Height(size), s.NoShrink(true))
	}
	return el
}

// RenderProviderIcon renders a 1.5px-stroke linear icon for provider that
// inherits color from the active text style.
func RenderProviderIcon(provider domain.Provider, size float32) ui.Element {
	switch provider {
	case domain.ProviderCodex:
		return renderLocalIcon("provider-codex", size)
	case domain.ProviderClaude:
		return renderLocalIcon("provider-claude", size)
	case domain.ProviderPi:
		return renderLocalIcon("provider-pi", size)
	case domain.ProviderHermes:
		return renderLocalIcon("provider-hermes", size)
	default:
		return icons.Render(icons.Terminal, size)
	}
}
