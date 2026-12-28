// Package appicons embeds NeoWarp's desktop application icon assets.
package appicons

import (
	_ "embed"
	"unsafe"
)

//go:embed 512x512.png
var appIconPNG string

// AppIconPNG returns the embedded 512x512 PNG application icon bytes.
func AppIconPNG() []byte {
	if len(appIconPNG) == 0 {
		return nil
	}
	return unsafe.Slice(unsafe.StringData(appIconPNG), len(appIconPNG))
}
