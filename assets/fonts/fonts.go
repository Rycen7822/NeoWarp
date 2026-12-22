// Package fonts embeds the MIT / Bitstream Vera licensed Hack monospace
// typeface used as NeoWarp's default terminal and code editor font.
package fonts

import _ "embed"

var (
	//go:embed hack/Hack-Regular.ttf
	HackRegular []byte
	//go:embed hack/Hack-Bold.ttf
	HackBold []byte
	//go:embed hack/Hack-Italic.ttf
	HackItalic []byte
	//go:embed hack/Hack-BoldItalic.ttf
	HackBoldItalic []byte
)

type Face struct {
	Family string
	Data   []byte
}

func HackFaces() []Face {
	return []Face{
		{Family: "Hack", Data: HackRegular},
		{Family: "Hack", Data: HackBold},
		{Family: "Hack", Data: HackItalic},
		{Family: "Hack", Data: HackBoldItalic},
	}
}
