// Package fonts embeds the MIT / Bitstream Vera licensed Hack monospace
// typeface used as NeoWarp's default terminal and code editor font.
package fonts

import _ "embed"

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

func HackFaces() []Face {
	return []Face{
		{Family: "Hack", Data: []byte(hackRegular)},
		{Family: "Hack", Data: []byte(hackBold)},
		{Family: "Hack", Data: []byte(hackItalic)},
		{Family: "Hack", Data: []byte(hackBoldItalic)},
	}
}
