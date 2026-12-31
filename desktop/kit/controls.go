package kit

import (
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type monoMicroKey struct {
	uiFont     config.FontSpec
	termFamily string
	ascii      bool
}

var (
	monoMicroMu  sync.RWMutex
	monoMicroMap = make(map[monoMicroKey]s.Attr, 16)
)

const (
	RadiusXS float32 = 2
	RadiusSM float32 = 3
	RadiusMD float32 = 4
	RadiusLG float32 = 6
)

type ButtonVariant uint8

const (
	ButtonSecondary ButtonVariant = iota
	ButtonPrimary
	ButtonGhost
	ButtonDanger
)

type ButtonProps struct {
	Tokens    Tokens
	Text      string
	Label     string
	Tooltip   string
	Icon      string
	IconSize  float32
	Variant   ButtonVariant
	Compact   bool
	Disabled  bool
	KeepFocus bool
	OnClick   func()
}

type SegmentedOption struct {
	ID       string
	Label    string
	A11y     string
	Icon     string
	Disabled bool
}

type SegmentedProps struct {
	Tokens    Tokens
	Label     string
	Options   []SegmentedOption
	Selected  string
	KeepFocus bool
	Compact   bool
	OnSelect  func(id string)
}

type SelectOption struct {
	ID       string
	Label    string
	Subtitle string
	Icon     string
	Disabled bool
}

type SelectFieldProps struct {
	Tokens      Tokens
	Label       string
	Placeholder string
	SelectedID  string
	Options     []SelectOption
	Filterable  bool
	MaxWidth    float32
	PopoverW    float32
	OnSelect    func(id string)
}

type EmptyStateProps struct {
	Tokens      Tokens
	Icon        string
	Title       string
	Description string
	ActionText  string
	ActionLabel string
	ActionIcon  string
	OnAction    func()
	Centered    bool
}

func AccentFill(p theme.DerivedPalette) s.Color {
	return Color(p.UIAccentFill())
}

func AccentOnFill(p theme.DerivedPalette) s.Color {
	return Color(p.UIAccentOnFill())
}

func PrimaryFill(p theme.DerivedPalette) s.Color {
	return Color(p.UIPrimaryFill())
}

func PrimaryOnFill(p theme.DerivedPalette) s.Color {
	return Color(p.UIPrimaryOnFill())
}

func PrimaryHoverFill(p theme.DerivedPalette) s.Color {
	return Color(p.UIPrimaryHoverFill())
}

func PrimaryPressedFill(p theme.DerivedPalette) s.Color {
	return Color(p.UIPrimaryPressedFill())
}

func ChatCanvas(p theme.DerivedPalette) s.Color {
	return Color(p.UIChatCanvas())
}

func ChatSurface(p theme.DerivedPalette) s.Color {
	return Color(p.UIChatSurface())
}

func ChatSurfaceHover(p theme.DerivedPalette) s.Color {
	return Color(p.UIChatSurfaceHover())
}

func IsASCII(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] >= 0x80 {
			return false
		}
	}
	return true
}

// MonoMicroAttrs applies tabular monospace micro-typography for ASCII and UI sans for non-ASCII.
func MonoMicroAttrs(t Tokens, text string) s.Attr {
	ascii := IsASCII(text)
	uiNorm := NormalizeUIFont(t.UIFont)
	fam := ""
	if ascii {
		fam = strings.TrimSpace(t.TerminalFont.Family)
		if fam == "" {
			fam = "Cascadia Mono"
		}
	}
	key := monoMicroKey{uiFont: uiNorm, termFamily: fam, ascii: ascii}
	monoMicroMu.RLock()
	if attr, ok := monoMicroMap[key]; ok {
		monoMicroMu.RUnlock()
		return attr
	}
	monoMicroMu.RUnlock()

	var attr s.Attr
	if !ascii {
		attr = s.Of(
			ApplyUIFont(uiNorm),
			s.FontSize(CompactFontSize(uiNorm)),
			s.FontWeight(s.Medium),
			s.FontFeatures(TabularFeature),
		)
	} else {
		attr = s.Of(
			s.Font(fam),
			s.FontSize(max(CompactFontSize(uiNorm)-1, MicroFontMinSize)),
			s.FontWeight(s.Medium),
			s.FontFeatures(TabularFeature),
		)
	}
	monoMicroMu.Lock()
	if len(monoMicroMap) >= fontAttrCacheLimit {
		clear(monoMicroMap)
	}
	monoMicroMap[key] = attr
	monoMicroMu.Unlock()
	return attr
}

// MicroLabel renders a muted section/field label (uppercase monospace for ASCII, UI sans for non-ASCII).
func MicroLabel(t Tokens, text string, extra ...s.Attr) ui.Element {
	t = ResolveTokens(t)
	display := text
	ascii := IsASCII(text)
	if ascii {
		display = strings.ToUpper(text)
	}
	attrs := make([]s.Attr, 0, len(extra)+4)
	attrs = append(attrs,
		MonoMicroAttrs(t, display),
		s.TextColor(Color(t.Palette.TextSub)),
		s.NoWrap(true),
	)
	if ascii {
		attrs = append(attrs, s.LetterSpacing(0.6))
	}
	attrs = append(attrs, extra...)
	return ui.Text(display).Style(attrs...)
}

func ControlThumb(p theme.DerivedPalette) s.Color {
	return Color(p.UIControlThumb())
}

func PopoverShadow(p theme.DerivedPalette) s.Attr {
	if p.Raw.IsLight {
		return s.Shadow(s.BoxShadow{Y: 6, Blur: 20, Color: Color(p.UIPopoverShadowColor())})
	}
	return s.Shadow(s.BoxShadow{Y: 8, Blur: 24, Color: Color(p.UIPopoverShadowColor())})
}

func DialogScrim(p theme.DerivedPalette) s.Color {
	return Color(p.UIDialogScrim())
}

func DialogShadow(p theme.DerivedPalette) s.Attr {
	if p.Raw.IsLight {
		return s.Shadow(s.BoxShadow{Y: 14, Blur: 36, Color: Color(p.UIDialogShadowColor())})
	}
	return s.Shadow(s.BoxShadow{Y: 16, Blur: 40, Color: Color(p.UIDialogShadowColor())})
}

func ElevatedSurface(p theme.DerivedPalette) s.Color {
	return Color(p.UIElevatedSurface())
}

func PopoverBorder(p theme.DerivedPalette) s.Color {
	return Color(p.UIPopoverBorder())
}

func FocusRing(t Tokens) s.Attr {
	return s.FocusVisible(s.BorderColor(AccentFill(ResolveTokens(t).Palette)))
}

func FocusRingShadow(t Tokens) s.Attr {
	return s.FocusVisible(s.Shadow(s.BoxShadow{
		Spread: 1.5,
		Color:  AccentFill(ResolveTokens(t).Palette),
	}))
}

func Button(props ButtonProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	r := t.Ruler
	iconOnly := props.Text == "" && props.Icon != ""
	padV, padH := float32(6), float32(14)
	minH := ControlHeight
	if props.Compact {
		padV, padH = 4, 10
		minH = ControlHeightCompact
	}
	sizeAttr := s.Of(s.MinHeight(minH), s.Padding(padV, padH))
	if iconOnly {
		boxSz := ControlHeight
		if props.Compact {
			boxSz = IconButtonCompact
		}
		sizeAttr = s.Size(boxSz)
	}
	radius := RadiusSM
	sep := float32(r.PanelSeparatorWidth)

	var bg, border, fg, hoverBg, pressedBg s.Color
	focusAttr := FocusRing(t)
	switch props.Variant {
	case ButtonPrimary:
		bg = PrimaryFill(p)
		border = PrimaryFill(p)
		fg = PrimaryOnFill(p)
		hoverBg = PrimaryHoverFill(p)
		pressedBg = PrimaryPressedFill(p)
		focusAttr = FocusRingShadow(t)
	case ButtonGhost:
		bg = s.Transparent
		border = s.Transparent
		fg = Color(p.TextSub)
		hoverBg = Color(p.Surface2)
		pressedBg = Color(p.Surface3)
	case ButtonDanger:
		dangerBg := p.Surface2
		if p.Raw.IsLight {
			dangerBg = p.UIElevatedSurface()
		}
		dangerFg := p.UIDangerText(dangerBg)
		bg = Color(dangerBg)
		border = Color(dangerFg).Alpha(0.55)
		fg = Color(dangerFg)
		hoverBg = Color(p.StatusError).Alpha(0.14)
		pressedBg = Color(p.StatusError).Alpha(0.22)
	default:
		if p.Raw.IsLight {
			bg = ElevatedSurface(p)
			border = Color(p.Outline)
			fg = Color(p.TextMain)
			hoverBg = Color(p.Surface1)
			pressedBg = Color(p.Surface2)
		} else {
			bg = Color(p.Surface2)
			border = Color(p.Outline)
			fg = Color(p.TextMain)
			hoverBg = Color(p.Surface3)
			pressedBg = Color(p.Neutral4)
		}
	}

	attrs := make([]s.Attr, 0, 16)
	attrs = append(attrs,
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(5),
		sizeAttr,
		s.Radius(radius),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(border),
		s.TextColor(fg),
		s.NoShrink(true),
		focusAttr,
	)
	if props.Disabled {
		attrs = append(attrs, s.Opacity(0.45))
	} else {
		var hoverAttr, pressAttr s.Attr
		if props.Variant == ButtonPrimary {
			hoverAttr = s.Hover(s.Background(hoverBg), s.BorderColor(hoverBg))
			pressAttr = s.Pressed(s.Background(pressedBg), s.Scale(0.97), s.BorderColor(pressedBg))
		} else if props.Variant == ButtonGhost {
			hoverAttr = s.Hover(s.Background(hoverBg), s.TextColor(Color(p.TextMain)))
			pressAttr = s.Pressed(s.Background(pressedBg), s.Scale(0.97))
		} else {
			hoverAttr = s.Hover(s.Background(hoverBg))
			pressAttr = s.Pressed(s.Background(pressedBg), s.Scale(0.97))
		}
		attrs = append(attrs, s.Cursor(s.CursorPointer), hoverAttr, pressAttr, ButtonPressMotion())
	}

	a11y := props.Label
	if a11y == "" {
		a11y = props.Text
	}
	el := ui.Row().Role(ui.RoleButton).Label(a11y).Style(attrs...)
	if props.Tooltip != "" {
		el.Tooltip(props.Tooltip)
	}
	if props.Disabled {
		el.Disabled(true)
	} else if props.KeepFocus {
		el.KeepFocus()
	} else {
		el.Focusable()
	}
	if !props.Disabled && props.OnClick != nil {
		el.OnClick(props.OnClick)
	}
	el.Children(func() {
		if props.Icon != "" {
			sz := props.IconSize
			if sz <= 0 {
				sz = IconSizeControl
				if props.Compact {
					sz = 15
				}
			}
			icons.Render(props.Icon, sz)
		}
		if props.Text != "" {
			weight := s.Medium
			if props.Variant == ButtonGhost {
				weight = s.Regular
			}
			ui.Text(props.Text).Style(
				ApplyUIFont(t.UIFont),
				s.FontSize(CompactFontSize(t.UIFont)),
				s.FontWeight(weight),
				s.TextColor(fg),
				s.NoWrap(true),
			)
		}
	})
	return el
}

func SegmentedControl(props SegmentedProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	r := t.Ruler
	sep := float32(r.PanelSeparatorWidth)
	padV, padH := float32(4), float32(10)
	trackMinH := ControlHeight
	itemMinH := float32(28)
	iconSz := float32(15)
	if props.Compact {
		padV, padH = 3, 8
		trackMinH = ControlHeightCompact
		itemMinH = 25
		iconSz = IconSizeMicro
	}
	trackBg := Color(p.TextMain).Alpha(0.06)
	pillBg := Color(p.Surface3)
	pillBorder := s.Transparent
	if p.Raw.IsLight {
		pillBg = ControlThumb(p)
		pillBorder = Color(p.Outline).Alpha(0.7)
	}
	useSlidePill := props.Label != ""
	ctx := ui.Current()
	var activeBtn ui.Element

	track := ui.Row().Role(ui.RoleTabList).Label(props.Label).Style(
		s.AlignSelf(s.Start),
		s.MinHeight(trackMinH),
		s.Align(s.Center),
		s.Wrap(true),
		s.Gap(2),
		s.Padding(2),
		s.Radius(RadiusMD),
		s.Background(trackBg),
		s.BorderWidth(sep),
		s.BorderColor(Color(p.Outline).Alpha(0.65)),
	)
	hoverBg := Color(p.Surface2)
	pressedBg := Color(p.Neutral4)
	if p.Raw.IsLight {
		hoverBg = Color(p.Surface1)
		pressedBg = Color(p.Surface3)
	}
	inactiveHoverAttr := s.Hover(s.Background(hoverBg), s.TextColor(Color(p.TextMain)))
	inactivePressAttr := s.Pressed(s.Background(pressedBg))
	uiFontAttr := ApplyUIFont(t.UIFont)
	compactSizeAttr := s.FontSize(CompactFontSize(t.UIFont))
	focusRingAttr := FocusRingShadow(t)
	track.Children(func() {
		for _, opt := range props.Options {
			item := opt
			active := item.ID == props.Selected
			a11y := item.A11y
			if a11y == "" {
				a11y = item.Label
			}
			bg := s.Transparent
			border := s.Transparent
			fg := Color(p.TextSub)
			weight := s.Regular
			if active {
				if !useSlidePill {
					bg = pillBg
					border = pillBorder
				}
				fg = Color(p.TextMain)
				weight = s.Medium
			}
			attrs := make([]s.Attr, 0, 17)
			attrs = append(attrs,
				s.Position(s.Relative),
				s.MinHeight(itemMinH),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(5),
				s.Padding(padV, padH),
				s.Radius(RadiusXS),
				s.Background(bg),
				s.BorderWidth(sep),
				s.BorderColor(border),
				s.TextColor(fg),
				s.NoShrink(true),
				HoverColorMotion(),
				focusRingAttr,
			)
			if item.Disabled {
				attrs = append(attrs, s.Opacity(0.45))
			} else if !active {
				attrs = append(attrs, s.Cursor(s.CursorPointer), inactiveHoverAttr, inactivePressAttr)
			} else {
				attrs = append(attrs, s.Cursor(s.CursorPointer))
			}
			btn := ui.Row().Role(ui.RoleTab).Label(a11y).AccessSelected(active).Style(attrs...)
			if active && useSlidePill {
				activeBtn = btn
			}
			if item.Disabled {
				btn.Disabled(true)
			} else if props.KeepFocus {
				btn.KeepFocus()
			} else {
				btn.Focusable()
			}
			if !item.Disabled && props.OnSelect != nil {
				btn.OnClick(func() { props.OnSelect(item.ID) })
			}
			btn.Children(func() {
				if item.Icon != "" {
					icons.Render(item.Icon, iconSz)
				}
				ui.Text(item.Label).Style(
					uiFontAttr,
					compactSizeAttr,
					s.FontWeight(weight),
					s.TextColor(fg),
					s.NoWrap(true),
				)
			})
		}
	})
	if useSlidePill && activeBtn != (ui.Element{}) {
		key := segmentedPillKey(props.Label)
		selected := props.Selected
		track.Draw(func(pa *ui.Painter, box ui.Rect) {
			trackBox := track.LayoutBounds()
			btnBox := activeBtn.LayoutBounds()
			if btnBox.W <= 0 || btnBox.H <= 0 {
				return
			}
			local := ui.Rect{
				X: btnBox.X - trackBox.X,
				Y: btnBox.Y - trackBox.Y,
				W: btnBox.W,
				H: btnBox.H,
			}
			shown := sampleLocalRectAnim(pa, ctx, key, selected, local, 150*time.Millisecond)
			pillRect := ui.Rect{
				X: box.X + shown.X,
				Y: box.Y + shown.Y,
				W: shown.W,
				H: shown.H,
			}
			pa.Fill(pillRect, pillBg, RadiusXS)
			if pillBorder.A > 0 && sep > 0 {
				pa.Border(pillRect, pillBorder, sep, RadiusXS)
			}
		})
	}
	return track
}

type ToggleTrackSpec struct {
	Key            any
	On             bool
	Width          float32
	Height         float32
	ThumbSize      float32
	BorderWidth    float32
	OffTrackBg     s.Color
	OnTrackBg      s.Color
	OffTrackBorder s.Color
	OnTrackBorder  s.Color
	OffThumbBg     s.Color
	OnThumbBg      s.Color
	OffThumbBorder s.Color
	OnThumbBorder  s.Color
}

func mixToggleColor(off, on s.Color, f float32) s.Color {
	if f <= 0 {
		return off
	}
	if f >= 1 {
		return on
	}
	if off.A == 0 {
		return on.Alpha(f)
	}
	if on.A == 0 {
		return off.Alpha(1 - f)
	}
	return off.Mix(on, f)
}

func RenderToggleTrack(spec ToggleTrackSpec) ui.Element {
	target := float32(0)
	if spec.On {
		target = 1
	}
	ctx := ui.Current()
	prepareLocalScalarAnim(ctx, spec.Key, target)
	box := ui.Box().Style(
		s.Width(spec.Width),
		s.Height(spec.Height),
		s.Radius(spec.Height*0.5),
		s.NoShrink(true),
	)
	box.Draw(func(pa *ui.Painter, r ui.Rect) {
		f := sampleLocalScalarAnim(pa, ctx, spec.Key, target, 140*time.Millisecond)
		radius := r.H * 0.5
		trackBg := mixToggleColor(spec.OffTrackBg, spec.OnTrackBg, f)
		pa.Fill(r, trackBg, radius)
		if spec.BorderWidth > 0 {
			trackBorder := mixToggleColor(spec.OffTrackBorder, spec.OnTrackBorder, f)
			if trackBorder.A > 0 {
				pa.Border(r, trackBorder, spec.BorderWidth, radius)
			}
		}
		inset := (r.H - spec.ThumbSize) * 0.5
		travel := max(r.W-2*inset-spec.ThumbSize, 0)
		thumbRect := ui.Rect{
			X: r.X + inset + travel*f,
			Y: r.Y + inset,
			W: spec.ThumbSize,
			H: spec.ThumbSize,
		}
		thumbBg := mixToggleColor(spec.OffThumbBg, spec.OnThumbBg, f)
		pa.Fill(thumbRect, thumbBg, spec.ThumbSize*0.5)
		if spec.BorderWidth > 0 {
			thumbBorder := mixToggleColor(spec.OffThumbBorder, spec.OnThumbBorder, f)
			if thumbBorder.A > 0 {
				pa.Border(thumbRect, thumbBorder, spec.BorderWidth, spec.ThumbSize*0.5)
			}
		}
	})
	return box
}

func filterSelectOptions(opts []SelectOption, rawQuery string) []SelectOption {
	q := strings.ToLower(strings.TrimSpace(rawQuery))
	if q == "" {
		return opts
	}
	out := make([]SelectOption, 0, len(opts))
	for _, opt := range opts {
		if strings.Contains(strings.ToLower(opt.Label), q) ||
			strings.Contains(strings.ToLower(opt.Subtitle), q) ||
			strings.Contains(strings.ToLower(opt.ID), q) {
			out = append(out, opt)
		}
	}
	return out
}

func initialSelectHighlight(opts []SelectOption, selectedID string, fromEnd bool) int {
	if fromEnd {
		for i := len(opts) - 1; i >= 0; i-- {
			if !opts[i].Disabled {
				return i
			}
		}
		return -1
	}
	for i, opt := range opts {
		if !opt.Disabled && opt.ID == selectedID {
			return i
		}
	}
	for i, opt := range opts {
		if !opt.Disabled {
			return i
		}
	}
	return -1
}

func moveSelectHighlight(opts []SelectOption, cur, delta int) int {
	if len(opts) == 0 {
		return -1
	}
	if cur < 0 || cur >= len(opts) || opts[cur].Disabled {
		return initialSelectHighlight(opts, "", delta < 0)
	}
	step := 1
	if delta < 0 {
		step = -1
	}
	for i := cur + step; i >= 0 && i < len(opts); i += step {
		if !opts[i].Disabled {
			return i
		}
	}
	return cur
}

func SelectField(props SelectFieldProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	r := t.Ruler
	sep := float32(r.PanelSeparatorWidth)
	openSig := ui.NewSignal(false).OwnedWrite()
	filterSig := ui.NewSignal("").OwnedWrite()
	highlightSig := ui.NewSignal(-1).OwnedWrite()

	selectedLabel := props.Placeholder
	selectedIcon := ""
	hasSelection := false
	for _, opt := range props.Options {
		if opt.ID == props.SelectedID {
			selectedLabel = opt.Label
			selectedIcon = opt.Icon
			hasSelection = true
			break
		}
	}
	if selectedLabel == "" {
		selectedLabel = t.T(i18n.KeyKitSelect)
	}

	openPopover := func(fromEnd bool) {
		filterSig.Set("")
		highlightSig.Set(initialSelectHighlight(props.Options, props.SelectedID, fromEnd))
		openSig.Set(true)
	}

	trigger := ui.Row().Role(ui.RoleButton).Label(props.Label).Focusable().Style(s.Dynamic(func() s.Attr {
		border := Color(p.Outline)
		if openSig.Get() {
			border = AccentFill(p)
		}
		hoverBg := Color(p.Surface2)
		triggerBg := Color(p.Raw.Background)
		if p.Raw.IsLight {
			hoverBg = Color(p.Surface1)
			triggerBg = ElevatedSurface(p)
		}
		attrs := []s.Attr{
			s.Width(s.Fill),
			s.MinWidth(0),
			s.MinHeight(ControlHeight),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(6, 10),
			s.Radius(RadiusMD),
			s.Background(triggerBg),
			s.BorderWidth(sep),
			s.BorderColor(border),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(hoverBg)),
			FocusRing(t),
		}
		if props.MaxWidth > 0 {
			attrs = append(attrs, s.MaxWidth(props.MaxWidth))
		}
		return s.Of(attrs...)
	}))
	trigger.OnClick(func() {
		if openSig.Peek() {
			openSig.Set(false)
			return
		}
		openPopover(false)
	})
	trigger.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods != 0 {
			return false
		}
		if openSig.Peek() {
			if ev.Key == ui.KeyEscape {
				openSig.Set(false)
				return true
			}
			return false
		}
		switch ev.Key {
		case ui.KeyDown, ui.KeyEnter, ui.KeySpace:
			openPopover(false)
			return true
		case ui.KeyUp:
			openPopover(true)
			return true
		default:
			return false
		}
	})
	trigger.Children(func() {
		if selectedIcon != "" {
			ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(selectedIcon, 15)
			})
		}
		fg := p.TextSub
		if hasSelection {
			fg = p.TextMain
		}
		ui.Text(selectedLabel).Style(
			ApplyUIFont(t.UIFont),
			s.FontSize(CompactFontSize(t.UIFont)),
			s.TextColor(Color(fg)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
		ui.Box().Style(
			s.TextColor(Color(p.TextHint)),
			s.NoShrink(true),
			ChevronMotion(),
			s.Dynamic(func() s.Attr {
				if openSig.Get() {
					return s.Rotate(180)
				}
				return s.Rotate(0)
			}),
		).Children(func() {
			icons.Render(icons.ChevronDown, IconSizeMicro)
		})
	})

	showFilter := props.Filterable || len(props.Options) > 8
	placement := ui.Placement{
		Side:       ui.SideBottom,
		Align:      s.Start,
		Offset:     4,
		MatchWidth: props.PopoverW <= 0,
	}
	ui.PopoverBase(trigger, openSig, func(panel ui.Element) {
		panelAttrs := []s.Attr{
			s.Padding(6),
			s.Gap(4),
			s.Radius(RadiusLG),
			s.Background(ElevatedSurface(p)),
			s.BorderWidth(sep),
			s.BorderColor(PopoverBorder(p)),
			PopoverShadow(p),
			s.ZIndex(60),
			PopoverMotion(ui.SideBottom, s.Start),
		}
		if props.PopoverW > 0 {
			panelAttrs = append(panelAttrs, s.Width(props.PopoverW))
		}
		panel.Role(ui.RoleListBox).Label(props.Label + " options").Focusable().FocusRing(false).Style(panelAttrs...)

		ui.Watch(filterSig.Get, func(q, _ string) {
			matched := filterSelectOptions(props.Options, q)
			highlightSig.Set(initialSelectHighlight(matched, props.SelectedID, false))
		})

		handleKey := func(mods ui.Modifiers, key ui.Key) bool {
			if mods != 0 {
				return false
			}
			switch key {
			case ui.KeyEscape:
				openSig.Set(false)
				return true
			case ui.KeyDown:
				matched := filterSelectOptions(props.Options, filterSig.Peek())
				highlightSig.Set(moveSelectHighlight(matched, highlightSig.Peek(), 1))
				return true
			case ui.KeyUp:
				matched := filterSelectOptions(props.Options, filterSig.Peek())
				highlightSig.Set(moveSelectHighlight(matched, highlightSig.Peek(), -1))
				return true
			case ui.KeyEnter:
				matched := filterSelectOptions(props.Options, filterSig.Peek())
				idx := highlightSig.Peek()
				if idx >= 0 && idx < len(matched) && !matched[idx].Disabled {
					chosen := matched[idx].ID
					openSig.Set(false)
					if props.OnSelect != nil {
						props.OnSelect(chosen)
					}
				}
				return true
			default:
				return false
			}
		}

		panel.OnKey(func(ev ui.KeyEvent) bool {
			if ev.Mods == 0 && ev.Key == ui.KeySpace && !showFilter {
				return handleKey(0, ui.KeyEnter)
			}
			return handleKey(ev.Mods, ev.Key)
		})

		if showFilter {
			var in *ui.TextInputElement
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(0, 8),
				s.Height(ControlHeight),
				s.Radius(RadiusMD),
				s.Background(Color(p.Raw.Background)),
				s.BorderWidth(sep),
				s.BorderColor(Color(p.Outline)),
				s.FocusWithin(s.BorderColor(AccentFill(p))),
			).Children(func() {
				ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Search, 15)
				})
				in = ui.TextInput(filterSig).Placeholder(t.T(i18n.KeyKitFilter))
				in.Label("Filter "+props.Label).FocusRing(false).Style(
					ApplyUIFont(t.UIFont),
					s.FontSize(CompactFontSize(t.UIFont)),
					s.Grow(1),
					s.MinWidth(0),
					s.Background(s.Transparent),
					s.TextColor(Color(p.TextMain)),
					s.BorderWidth(0),
				)
			})
			in.OnTextKey(func(k ui.TextKey) bool {
				return handleKey(k.Mods, k.Key)
			})
			in.Focus()
		} else {
			panel.Focus()
		}

		hoverBg := Color(p.Surface3)
		selBg := Color(p.Surface2)
		if p.Raw.IsLight {
			hoverBg = Color(p.Surface2)
			selBg = Color(p.Surface1)
		}

		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxHeight(260),
			s.Overflow(s.Scroll),
			s.Gap(2),
		).Children(func() {
			ui.Dynamic(func() {
				matched := filterSelectOptions(props.Options, filterSig.Get())
				for idx, opt := range matched {
					rowIdx := idx
					item := opt
					selected := item.ID == props.SelectedID
					row := ui.Row().Role(ui.RoleOption).Label(item.Label).KeepFocus().Style(s.Dynamic(func() s.Attr {
						bg := s.Transparent
						if highlightSig.Get() == rowIdx {
							bg = hoverBg
						} else if selected {
							bg = selBg
						}
						rowAttrs := []s.Attr{
							s.Width(s.Fill),
							s.MinHeight(32),
							s.Align(s.Center),
							s.Gap(8),
							s.Padding(6, 10),
							s.Radius(RadiusSM),
							s.Background(bg),
						}
						if item.Disabled {
							rowAttrs = append(rowAttrs, s.Opacity(0.45))
						} else {
							rowAttrs = append(rowAttrs, s.Cursor(s.CursorPointer), s.Hover(s.Background(hoverBg)))
						}
						return s.Of(rowAttrs...)
					}))
					if !item.Disabled {
						row.OnClick(func() {
							openSig.Set(false)
							if props.OnSelect != nil {
								props.OnSelect(item.ID)
							}
						})
					}
					row.Children(func() {
						if item.Icon != "" {
							ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
								icons.Render(item.Icon, 15)
							})
						}
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
							weight := s.Regular
							if selected {
								weight = s.Medium
							}
							ui.Text(item.Label).Style(
								ApplyUIFont(t.UIFont),
								s.FontSize(CompactFontSize(t.UIFont)),
								s.FontWeight(weight),
								s.TextColor(Color(p.TextMain)),
								s.SingleLine(true),
							)
							if item.Subtitle != "" && item.Subtitle != item.Label {
								ui.Text(item.Subtitle).Style(
									ApplyUIFont(t.UIFont),
									s.FontSize(max(CompactFontSize(t.UIFont)-1, MicroFontMinSize)),
									s.TextColor(Color(p.TextSub)),
									s.SingleLine(true),
								)
							}
						})
						if selected {
							ui.Box().Style(s.TextColor(AccentFill(p)), s.NoShrink(true)).Children(func() {
								icons.Render(icons.Check, 15)
							})
						}
					})
				}
				if len(matched) == 0 {
					ui.Text(t.T(i18n.KeyKitNoMatchingOptions)).Style(
						ApplyUIFont(t.UIFont),
						s.FontSize(CompactFontSize(t.UIFont)),
						s.TextColor(Color(p.TextSub)),
						s.Padding(8, 6),
					)
				}
			})
		})
	}, placement)

	return trigger
}

func StyleDialog(t Tokens, backdrop, panel ui.Element, label string, maxWidth float32) {
	t = ResolveTokens(t)
	p := t.Palette
	r := t.Ruler
	panelBg := Color(p.Surface1)
	if p.Raw.IsLight {
		panelBg = Color(p.Raw.Background)
	}
	backdrop.Style(
		s.Position(s.Absolute),
		s.Insets(0),
		s.ZIndex(40),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(24),
		s.Background(DialogScrim(p)),
		ModalBackdropMotion(),
	)
	panel.Role(ui.RoleDialog).Label(label).Style(
		s.Width(s.Fill),
		s.MaxWidth(maxWidth),
		s.MaxHeight(680),
		s.Padding(18, 20),
		s.Gap(14),
		s.Radius(RadiusLG),
		s.Background(panelBg),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(PopoverBorder(p)),
		DialogShadow(p),
		s.Overflow(s.Clip),
		ModalPanelMotion(),
	)
}

func DialogHeader(t Tokens, iconName, title, closeLabel string, onClose func()) {
	t = ResolveTokens(t)
	p := t.Palette
	r := t.Ruler
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 0, 10, 0),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, IconSizeChrome)
			})
		}
		ui.Text(title).Style(
			ApplyUIFont(t.UIFont),
			s.FontSize(t.UIFont.Size+3),
			s.FontWeight(s.Semibold),
			s.TextColor(Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
		)
		CloseButton(t, closeLabel, IconButtonDialog, onClose)
	})
}

func DialogFooter(t Tokens, left func(), right func()) {
	t = ResolveTokens(t)
	p := t.Palette
	r := t.Ruler
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(12, 0, 0, 0),
		s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
		s.BorderColor(Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		if left != nil {
			left()
		}
		ui.Spacer()
		if right != nil {
			right()
		}
	})
}

func FieldLabel(t Tokens, text string) {
	t = ResolveTokens(t)
	ui.Text(text).Style(
		ApplyUIFont(t.UIFont),
		s.FontSize(CompactFontSize(t.UIFont)),
		s.FontWeight(s.Medium),
		s.TextColor(Color(t.Palette.TextSub)),
		s.NoWrap(true),
	)
}

func InputAttrs(t Tokens, extra ...s.Attr) []s.Attr {
	t = ResolveTokens(t)
	p := t.Palette
	r := t.Ruler
	bg := Color(p.Raw.Background)
	if p.Raw.IsLight {
		bg = ElevatedSurface(p)
	}
	attrs := []s.Attr{
		ApplyUIFont(t.UIFont),
		s.FontSize(CompactFontSize(t.UIFont)),
		s.Width(s.Fill),
		s.MinWidth(0),
		s.MinHeight(ControlHeight),
		s.Padding(7, 10),
		s.Radius(RadiusMD),
		s.Background(bg),
		s.TextColor(Color(p.TextMain)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(Color(p.Outline)),
		s.Focused(s.BorderColor(AccentFill(p))),
	}
	return append(attrs, extra...)
}

func EmptyState(props EmptyStateProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	align := s.Start
	pad := s.Padding(12, 8)
	if props.Centered {
		align = s.Center
		pad = s.Padding(24, 16)
	}
	col := ui.Column().Role(ui.RoleStatus).Style(
		s.Width(s.Fill),
		s.Align(align),
		s.Gap(8),
		pad,
	)
	col.Children(func() {
		if props.Icon != "" {
			ui.Box().Style(
				s.Size(40),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(RadiusLG),
				s.Background(ChatSurface(p)),
				s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
				s.BorderColor(Color(p.Outline)),
				s.TextColor(Color(p.TextSub)),
			).Children(func() {
				icons.Render(props.Icon, 20)
			})
		}
		if props.Title != "" {
			titleAttrs := []s.Attr{
				ApplyUIFont(t.UIFont),
				s.FontWeight(s.Medium),
				s.TextColor(Color(p.TextMain)),
			}
			if props.Centered {
				titleAttrs = append(titleAttrs, s.TextAlign(s.Center))
			}
			ui.Text(props.Title).Style(titleAttrs...)
		}
		if props.Description != "" {
			descAttrs := []s.Attr{
				ApplyUIFont(t.UIFont),
				s.FontSize(CompactFontSize(t.UIFont)),
				s.TextColor(Color(p.TextSub)),
			}
			if props.Centered {
				descAttrs = append(descAttrs, s.TextAlign(s.Center), s.MaxWidth(280))
			}
			ui.Text(props.Description).Style(descAttrs...)
		}
		if props.ActionText != "" && props.OnAction != nil {
			Button(ButtonProps{
				Tokens:  t,
				Text:    props.ActionText,
				Label:   props.ActionLabel,
				Icon:    props.ActionIcon,
				Variant: ButtonSecondary,
				OnClick: props.OnAction,
			})
		}
	})
	return col
}
