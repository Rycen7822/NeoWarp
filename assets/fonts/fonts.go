// Package fonts embeds the MIT / Bitstream Vera licensed Hack monospace
// typeface used as NeoWarp's default terminal and code editor font.
package fonts

import (
	_ "embed"
	"unsafe"
)

var (
	//go:embed hack/Hack-Regular.ttf
	hackRegular string
	//go:embed hack/Hack-Bold.ttf
	hackBold string
	//go:embed hack/Hack-Italic.ttf
	hackItalic string
	//go:embed hack/Hack-BoldItalic.ttf
	hackBoldItalic string
)

type Face struct {
	Family string
	Data   []byte
}

func readOnlyBytes(s string) []byte {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

func HackFaces() []Face {
	return []Face{
		{Family: "Hack", Data: readOnlyBytes(hackRegular)},
		{Family: "Hack", Data: readOnlyBytes(hackBold)},
		{Family: "Hack", Data: readOnlyBytes(hackItalic)},
		{Family: "Hack", Data: readOnlyBytes(hackBoldItalic)},
	}
}
