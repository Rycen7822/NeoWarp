package bloub

type ColorID string

const (
	ColorInk       ColorID = "ink"
	ColorBrown     ColorID = "brown"
	ColorRed       ColorID = "red"
	ColorOrange    ColorID = "orange"
	ColorAmber     ColorID = "amber"
	ColorGreen     ColorID = "green"
	ColorTurquoise ColorID = "turquoise"
	ColorBlue      ColorID = "blue"
	ColorPurple    ColorID = "purple"
	ColorPink      ColorID = "pink"
	ColorGray      ColorID = "gray"
)

type ColorPreset struct {
	ID    ColorID
	Light RGB
	Dark  RGB
}

func rgbHex(v uint32) RGB {
	return RGB{
		float64((v>>16)&0xff) / 255.0,
		float64((v>>8)&0xff) / 255.0,
		float64(v&0xff) / 255.0,
	}
}

var AllColors = []ColorPreset{
	{ID: ColorInk, Light: rgbHex(0x000000), Dark: rgbHex(0xffffff)},
	{ID: ColorBrown, Light: rgbHex(0xa16c39), Dark: rgbHex(0xa36e3a)},
	{ID: ColorRed, Light: rgbHex(0xfb2c3f), Dark: rgbHex(0xfe3342)},
	{ID: ColorOrange, Light: rgbHex(0xfe6a10), Dark: rgbHex(0xfd690d)},
	{ID: ColorAmber, Light: rgbHex(0xf69312), Dark: rgbHex(0xf79411)},
	{ID: ColorGreen, Light: rgbHex(0x13c16f), Dark: rgbHex(0x13c16f)},
	{ID: ColorTurquoise, Light: rgbHex(0x15b8a3), Dark: rgbHex(0x15baa6)},
	{ID: ColorBlue, Light: rgbHex(0x1e86fc), Dark: rgbHex(0x1f87fc)},
	{ID: ColorPurple, Light: rgbHex(0x905afa), Dark: rgbHex(0x935efd)},
	{ID: ColorPink, Light: rgbHex(0xf93498), Dark: rgbHex(0xfd369b)},
	{ID: ColorGray, Light: rgbHex(0x959595), Dark: rgbHex(0x777777)},
}

var colorByID = func() map[ColorID]ColorPreset {
	m := make(map[ColorID]ColorPreset, len(AllColors))
	for _, c := range AllColors {
		m[c.ID] = c
	}
	return m
}()

// ResolveColor returns the sRGB body color for id in light or dark theme.
func ResolveColor(id ColorID, dark bool) RGB {
	p, ok := colorByID[id]
	if !ok {
		p = AllColors[0]
	}
	if dark {
		return p.Dark
	}
	return p.Light
}

var (
	matrixCoolWhite = RGB{0.69, 0.84, 1.0}
	matrixIce       = RGB{0.32, 0.73, 1.0}
)

const (
	inkFade      = 0.34
	silverLow    = 0.66
	silverHigh   = 0.92
	inkChroma    = 0.045
	fullChroma   = 0.08
	pastelChroma = 0.16
	lightFloor   = 0.68
	panelFloor   = 0.4
)

func matrixEmission(color RGB) (led RGB, panel RGB) {
	peak := max(color[0], max(color[1], color[2]))
	low := min(color[0], min(color[1], color[2]))
	value := (peak + low) * 0.5
	spread := peak - low
	ink := 1.0 - ease(spread, 0, inkChroma)
	black := ink * (1.0 - ease(value, 0, inkFade))
	white := ink * ease(value, 1.0-inkFade, 1.0)
	silver := (1.0 - black - white) * lerp(silverLow, silverHigh, value)
	chroma := ease(spread, 0, fullChroma)
	gain := 0.0
	if peak != 0 {
		gain = lerp(lightFloor, 1.0, peak) / peak
	}
	pastel := low * (1.0 - ease(spread, 0, pastelChroma))

	for i := 0; i < 3; i++ {
		neutral := matrixCoolWhite[i]*black + matrixIce[i]*white + silver
		dye := color[i]*gain - (peak-color[i])*pastel
		led[i] = lerp(neutral, dye, chroma)
	}
	tint := lerp(panelFloor, 1.0, peak)
	panel = RGB{led[0] * tint, led[1] * tint, led[2] * tint}
	return led, panel
}
