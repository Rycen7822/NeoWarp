// Package fonts embeds the MIT / Bitstream Vera licensed Hack monospace
// typeface used as NeoWarp's default terminal and code editor font.
package fonts

import _ "embed"

// Embedded Hack font faces (Regular, Bold, Italic, BoldItalic).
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

// Face pairs a font family name with its embedded TrueType bytes.
type Face struct {
	Family string
	Data   []byte
}

// HackFaces returns all four bundled Hack monospace faces in registration order.
func HackFaces() []Face {
	return []Face{
		{Family: "Hack", Data: HackRegular},
		{Family: "Hack", Data: HackBold},
		{Family: "Hack", Data: HackItalic},
		{Family: "Hack", Data: HackBoldItalic},
	}
}
