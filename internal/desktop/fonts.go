package desktop

import (
	"fmt"
	"sync"

	"github.com/Rycen7822/NeoWarp/assets/fonts"
	"github.com/egoist/mygo/ui"
)

var (
	bundledFontsOnce sync.Once
	bundledFontsErr  error
)

// RegisterBundledFonts registers NeoWarp's bundled MIT/Bitstream Vera Hack
// monospace faces (Regular, Bold, Italic, BoldItalic) with MyGo's text system
// so terminals and code views render crisp monospace glyphs on hosts where
// Hack is not installed system-wide.
func RegisterBundledFonts() error {
	bundledFontsOnce.Do(func() {
		for _, face := range fonts.HackFaces() {
			if err := ui.RegisterFont(face.Data, face.Family); err != nil {
				bundledFontsErr = fmt.Errorf("desktop: register bundled font %q: %w", face.Family, err)
				return
			}
		}
	})
	return bundledFontsErr
}
