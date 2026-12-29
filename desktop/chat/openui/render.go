package openui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	coreopenui "github.com/Rycen7822/NeoWarp/core/openui"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/mathview"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/svgview"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
	mdparser "github.com/egoist/mygo/ui/markdown/parser"
)

const (
	openuiRadiusCard    float32 = kit.RadiusMD
	openuiRadiusNested  float32 = kit.RadiusSM
	openuiRadiusControl float32 = kit.RadiusSM
	openuiRadiusInput   float32 = kit.RadiusMD
	openuiDiffMaxH      float32 = 288
)

type openuiTokens struct {
	t               kit.Tokens
	borderW         float32
	bodySize        float32
	uiSize          float32
	captionSize     float32
	microSize       float32
	codeSize        float32
	cardBG          s.Color
	nestedBG        s.Color
	wellBG          s.Color
	headerBG        s.Color
	inputBG         s.Color
	subtleFill      s.Color
	hoverBG         s.Color
	secondaryFill   s.Color
	secondaryHover  s.Color
	primaryFill     s.Color
	primaryHover    s.Color
	primaryOnFill   s.Color
	bodyInk         s.Color
	strongInk       s.Color
	mutedInk        s.Color
	hintInk         s.Color
	hairlineFaint   s.Color
	hairlineSubtle  s.Color
	hairlineDefault s.Color
	focusRing       s.Color
	errorInk        s.Color
	warnInk         s.Color
	successInk      s.Color
	infoInk         s.Color
	errorTint       s.Color
	diffAddSolid    s.Color
	diffDelSolid    s.Color
}

func resolveOpenUITokens(tokens kit.Tokens) openuiTokens {
	t := kit.ResolveTokensOrDefault(tokens)
	p := t.Palette
	bw := float32(t.Ruler.PanelSeparatorWidth)
	if bw <= 0 {
		bw = 1
	}
	base := t.UIFont.Size
	bodySize := max(base, 12)
	uiSize := max(base-1, 12)
	captionSize := max(base-2, 11.5)
	microSize := max(base-3, 11)
	codeSize := max(base*0.9, 12)

	pickRGBA := func(c, fallback theme.RGBA) theme.RGBA {
		if c.A > 0 {
			return c.Solid()
		}
		return fallback.Solid()
	}
	bg := pickRGBA(p.Raw.Background, theme.RGBA{R: 0x1C, G: 0x1C, B: 0x1C, A: 255})
	if p.Raw.IsLight && p.Raw.Background.A == 0 {
		bg = theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255}
	}
	defaultFg := theme.RGBA{R: 0xF0, G: 0xF0, B: 0xF0, A: 255}
	if p.Raw.IsLight {
		defaultFg = theme.RGBA{R: 0x0A, G: 0x0A, B: 0x0A, A: 255}
	}
	fgRGBA := pickRGBA(p.TextMain, pickRGBA(p.Raw.Foreground, defaultFg))
	fg := kit.Color(fgRGBA)

	var cardRGBA, nestedRGBA, wellRGBA, inputRGBA, secondaryRGBA, secondaryHoverRGBA, primaryHoverRGBA theme.RGBA
	var worstInkSurface theme.RGBA
	var headerAlpha, subtleAlpha, hoverAlpha, errTintAlpha float32
	if p.Raw.IsLight {
		cardRGBA = pickRGBA(p.Surface1, theme.Blend(bg, theme.WithOpacity(fgRGBA, 2)))
		nestedRGBA = bg
		wellRGBA = pickRGBA(p.Surface2, theme.Blend(cardRGBA, theme.WithOpacity(fgRGBA, 4)))
		worstInkSurface = wellRGBA
		inputRGBA = bg
		secondaryRGBA = pickRGBA(p.Surface2, theme.Blend(cardRGBA, theme.WithOpacity(fgRGBA, 4)))
		secondaryHoverRGBA = pickRGBA(p.ButtonHover, theme.Blend(secondaryRGBA, theme.WithOpacity(fgRGBA, 6)))
		primaryHoverRGBA = theme.Blend(fgRGBA, theme.WithOpacity(bg, 14))
		headerAlpha, subtleAlpha, hoverAlpha, errTintAlpha = 0.03, 0.04, 0.05, 0.08
	} else {
		cardRGBA = pickRGBA(p.Surface1, theme.Blend(bg, theme.WithOpacity(fgRGBA, 4)))
		nestedRGBA = pickRGBA(p.Surface2, theme.Blend(cardRGBA, theme.WithOpacity(fgRGBA, 5)))
		wellRGBA = bg
		worstInkSurface = nestedRGBA
		inputRGBA = pickRGBA(p.Surface1, bg)
		secondaryRGBA = pickRGBA(p.Surface3, theme.Blend(nestedRGBA, theme.WithOpacity(fgRGBA, 6)))
		secondaryHoverRGBA = pickRGBA(p.ButtonHover, theme.Blend(secondaryRGBA, theme.WithOpacity(fgRGBA, 8)))
		primaryHoverRGBA = theme.Blend(fgRGBA, theme.WithOpacity(theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255}, 18))
		headerAlpha, subtleAlpha, hoverAlpha, errTintAlpha = 0.04, 0.05, 0.07, 0.10
	}
	primaryOnFillRGBA := theme.PickBestForegroundColor(fgRGBA, bg, fgRGBA, theme.MinContrastText)
	legible := func(c theme.RGBA) s.Color {
		return kit.Color(theme.ForegroundColorWithMinimumContrast(c, worstInkSurface, theme.MinContrastText))
	}

	rawMuted := pickRGBA(p.TextSub, theme.Blend(fgRGBA, theme.WithOpacity(cardRGBA, 38)))
	rawHint := pickRGBA(p.TextHint, theme.Blend(fgRGBA, theme.WithOpacity(cardRGBA, 48)))
	rawErr := pickRGBA(p.StatusError, p.Raw.ANSI.Normal.Red)
	rawWarn := pickRGBA(p.StatusWarning, p.Raw.ANSI.Normal.Yellow)
	rawSuccess := pickRGBA(p.StatusGreen, p.Raw.ANSI.Normal.Green)
	rawInfo := pickRGBA(p.AccentText, p.Raw.ANSI.Normal.Blue)
	rawDiffAdd := pickRGBA(p.Raw.ANSI.Normal.Green, rawSuccess)
	rawDiffDel := pickRGBA(p.Raw.ANSI.Normal.Red, rawErr)

	hairlineDefault := fg.Alpha(0.10)
	hairlineSubtle := fg.Alpha(0.08)
	hairlineFaint := fg.Alpha(0.04)
	if p.Outline.A > 0 {
		ol := kit.Color(p.Outline)
		hairlineDefault = ol
		hairlineSubtle = ol.Alpha(0.65)
		hairlineFaint = ol.Alpha(0.35)
	}
	focusCol := fg.Alpha(0.45)
	if acc := p.UIAccentFill(); acc.A > 0 {
		focusCol = kit.Color(acc).Alpha(0.55)
	}
	errTintAlphaU8 := uint8(errTintAlpha*255 + 0.5)
	errInkRGBA := theme.ForegroundColorWithMinimumContrast(rawErr, worstInkSurface, theme.MinContrastText)
	for range 4 {
		blended := theme.Blend(worstInkSurface, theme.RGBA{R: errInkRGBA.R, G: errInkRGBA.G, B: errInkRGBA.B, A: errTintAlphaU8})
		if theme.ContrastRatio(errInkRGBA, blended) >= theme.MinContrastText {
			break
		}
		errInkRGBA = theme.ForegroundColorWithMinimumContrast(errInkRGBA, blended, theme.MinContrastText)
	}
	errInk := kit.Color(errInkRGBA)
	return openuiTokens{
		t:               t,
		borderW:         bw,
		bodySize:        bodySize,
		uiSize:          uiSize,
		captionSize:     captionSize,
		microSize:       microSize,
		codeSize:        codeSize,
		cardBG:          kit.Color(cardRGBA),
		nestedBG:        kit.Color(nestedRGBA),
		wellBG:          kit.Color(wellRGBA),
		headerBG:        fg.Alpha(headerAlpha),
		inputBG:         kit.Color(inputRGBA),
		subtleFill:      fg.Alpha(subtleAlpha),
		hoverBG:         fg.Alpha(hoverAlpha),
		secondaryFill:   kit.Color(secondaryRGBA),
		secondaryHover:  kit.Color(secondaryHoverRGBA),
		primaryFill:     fg,
		primaryHover:    kit.Color(primaryHoverRGBA),
		primaryOnFill:   kit.Color(primaryOnFillRGBA),
		bodyInk:         legible(theme.Blend(fgRGBA, theme.WithOpacity(cardRGBA, 10))),
		strongInk:       legible(fgRGBA),
		mutedInk:        legible(rawMuted),
		hintInk:         legible(rawHint),
		hairlineFaint:   hairlineFaint,
		hairlineSubtle:  hairlineSubtle,
		hairlineDefault: hairlineDefault,
		focusRing:       focusCol,
		errorInk:        errInk,
		warnInk:         legible(rawWarn),
		successInk:      legible(rawSuccess),
		infoInk:         legible(rawInfo),
		errorTint:       errInk.Alpha(errTintAlpha),
		diffAddSolid:    legible(rawDiffAdd),
		diffDelSolid:    legible(rawDiffDel),
	}
}

func (ot openuiTokens) focusRingAttr() s.Attr {
	return s.FocusVisible(s.Shadow(s.BoxShadow{
		Spread: 1.5,
		Color:  ot.focusRing,
	}))
}

func (ot openuiTokens) sansAttrs(size float32, weight s.Weight, color s.Color, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 4+len(extra))
	if ot.t.UIFont.Family != "" {
		attrs = append(attrs, s.Font(ot.t.UIFont.Family))
	}
	attrs = append(attrs, s.FontSize(size), s.FontWeight(weight), s.TextColor(color))
	return append(attrs, extra...)
}

type RenderProps struct {
	Tokens            kit.Tokens
	Doc               *Document
	Runtime           *Runtime
	HostPaused        ui.Reader[bool]
	Policy            ui.Reader[LivePolicy]
	OnAction          func(ActionEvent)
	OnBeforeToggle    func()
	OnPreviewLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32)
	OnQuoteAnnotate   func(anchor, snippet, note string)
	OnOpenCanvas      func(surfaceID, title, openuiSource string)
	OnReportNotDrawn  func(diagnostics []Diagnostic)
	SourceText        string
	SurfaceID         string
	Embedded          bool
}

type reactiveDeps struct {
	vars          []string
	hasQueryOrMut bool
}

func (d reactiveDeps) empty() bool {
	return len(d.vars) == 0 && !d.hasQueryOrMut
}

const maxRenderNodes = 2000

type renderCtx struct {
	t                 kit.Tokens
	ot                openuiTokens
	mdOpts            *markdown.Options
	rt                *Runtime
	doc               *Document
	hostPaused        ui.Reader[bool]
	policy            ui.Reader[LivePolicy]
	postUI            func(func())
	onAction          func(ActionEvent)
	onBeforeToggle    func()
	onPreviewLightbox func(title string, doc *ui.SVG, rawPNG []byte, w, h float32)
	onQuoteAnnotate   func(anchor, snippet, note string)
	onOpenCanvas      func(surfaceID, title, openuiSource string)
	sourceText        string
	surfaceID         string
	embedded          bool
	surfaceDepth      int
	suppressCardFrame bool
	suppressCardBump  bool
	depsCache         map[Expr]reactiveDeps
	evalCache         *coreopenui.Evaluator
	evalCacheRev      uint64
	scopePath         string
	scopeOcc          map[string]int
	widgetOcc         map[string]int
	renderedNodes     int
	limitReached      bool
	active            bool
}

func (rc *renderCtx) currentSourceText() string {
	if rc.rt != nil {
		if live := rc.rt.SourceText(); live != "" {
			return live
		}
	}
	return rc.sourceText
}

func (rc *renderCtx) nextScope(label string) string {
	if rc.scopeOcc == nil {
		rc.scopeOcc = make(map[string]int, 4)
	}
	idx := rc.scopeOcc[label]
	rc.scopeOcc[label] = idx + 1
	seg := fmt.Sprintf("%s#%d", label, idx)
	if rc.scopePath != "" {
		return rc.scopePath + "/" + seg
	}
	return seg
}

func (rc *renderCtx) widgetKey(node *ComponentNode, discriminator string) string {
	if node == nil {
		return ""
	}
	base := node.StatementID + ":" + node.Type
	if discriminator != "" {
		base += ":" + strings.ReplaceAll(discriminator, "\x1f", " ")
	}
	if rc.widgetOcc == nil {
		rc.widgetOcc = make(map[string]int, 8)
	}
	idx := rc.widgetOcc[base]
	rc.widgetOcc[base] = idx + 1
	key := fmt.Sprintf("%s#%d", base, idx)
	if rc.scopePath != "" {
		return rc.scopePath + "\x1f" + key
	}
	return key
}

func (rc *renderCtx) markdownOptions() *markdown.Options {
	if rc.mdOpts != nil {
		return rc.mdOpts
	}
	mt := declarative.BuildMarkdownTheme(rc.t)
	mt.Text = rc.ot.bodyInk
	mt.Strong = rc.ot.strongInk
	mt.Muted = rc.ot.mutedInk
	mt.Link = rc.ot.infoInk
	mt.Rule = rc.ot.hairlineSubtle
	mt.CodeBlockBackground = rc.ot.cardBG
	mt.CodeBlockBorder = rc.ot.hairlineSubtle
	mt.CodeBlockRadius = openuiRadiusCard
	mt.TableBorder = rc.ot.hairlineSubtle
	mt.TableHeader = rc.ot.headerBG
	mt.TableStripe = s.Color{}
	mt.QuoteBarWidth = 2
	t := rc.t
	ot := rc.ot
	onLB := rc.onPreviewLightbox
	svgLabels := rc.svgViewLabels()
	rc.mdOpts = &markdown.Options{
		Theme:              mt,
		Extensions:         mdparser.Default | mdparser.ExtDollarMath,
		PreserveLineBreaks: true,
		InlineMath: func(tex string, size float32) (markdown.InlineObject, bool) {
			return mathview.InlineObject(tex, size, ot.strongInk, t)
		},
		Math: func(tex string) {
			mathview.BlockView(mathview.BlockProps{
				Tokens:        t,
				TeX:           tex,
				FontSize:      ot.bodySize + 1,
				Ink:           ot.strongInk,
				CopyLabel:     t.T(i18n.KeyChatCopyTex),
				SourceLabel:   t.T(i18n.KeyChatMathSource),
				RenderLabel:   t.T(i18n.KeyChatMathRender),
				CopyTooltip:   t.T(i18n.KeyChatCopyTex),
				SourceTooltip: t.T(i18n.KeyChatMathSource),
				RenderTooltip: t.T(i18n.KeyChatMathRender),
			})
		},
		Code: map[string]func(b *markdown.CodeBlockView){
			"svg": func(b *markdown.CodeBlockView) {
				isOpen := ui.NewMemo(func() bool { return b.Open() })
				ui.Show(isOpen, func() {
					renderStreamingSVGFenceCard(t, ot, b, svgLabels)
				}, func() {
					svgview.View(svgview.Props{
						Tokens:         t,
						Source:         ui.Untrack(b.Code),
						Streaming:      false,
						Labels:         svgLabels,
						OnOpenLightbox: onLB,
					})
				})
			},
		},
	}
	return rc.mdOpts
}

// StreamingSVGCardStyle configures appearance for an in-progress streaming SVG fence card.
type StreamingSVGCardStyle struct {
	Tokens      kit.Tokens
	Labels      svgview.Labels
	CardBG      s.Color
	SourceBG    s.Color
	BorderColor s.Color
	BorderWidth float32
	Radius      float32
	TitleStyle  []s.Attr
	CodeStyle   []s.Attr
}

// RenderStreamingSVGCard renders a shared streaming SVG source card with copy action.
func RenderStreamingSVGCard(b *markdown.CodeBlockView, st StreamingSVGCardStyle) {
	copied := ui.NewSignal(false)
	c := ui.Current()
	var cancelCopy func()
	ui.OnCleanup(func() {
		if cancelCopy != nil {
			cancelCopy()
		}
	})
	ui.Column().Label(st.Labels.Title).Style(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(12),
		s.Radius(st.Radius),
		s.Background(st.CardBG),
		s.BorderWidth(st.BorderWidth),
		s.BorderColor(st.BorderColor),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
			ui.Text(st.Labels.Title).Style(st.TitleStyle...)
			kit.Badge(kit.BadgeProps{Tokens: st.Tokens, Text: st.Labels.Title, Tone: kit.BadgeNeutral, Tabular: true})
			kit.Badge(kit.BadgeProps{Tokens: st.Tokens, Text: st.Labels.Streaming, Tone: kit.BadgeAccent})
			ui.Box().Style(s.Grow(1), s.MinWidth(0))
			ui.Dynamic(func() {
				btnText, btnIcon := st.Labels.Copy, icons.Copy
				if copied.Get() {
					btnText, btnIcon = st.Labels.Copied, icons.Check
				}
				kit.Button(kit.ButtonProps{
					Tokens: st.Tokens, Text: btnText, Label: st.Labels.Copy, Tooltip: st.Labels.Copy,
					Icon: btnIcon, Variant: kit.ButtonGhost, Compact: true,
					OnClick: func() {
						if c != nil {
							c.WriteClipboard(ui.Untrack(b.Code))
						}
						copied.Set(true)
						if cancelCopy != nil {
							cancelCopy()
						}
						if c != nil {
							cancelCopy = c.After(kit.CopyConfirmDuration, func() { copied.Set(false) })
						}
					},
				})
			})
		})
		ui.Box().Label("SVG Source").Style(
			s.Width(s.Fill),
			s.MaxHeight(360),
			s.Overflow(s.Scroll),
			s.Padding(10),
			s.Radius(st.Radius),
			s.Background(st.SourceBG),
			s.BorderWidth(st.BorderWidth),
			s.BorderColor(st.BorderColor),
		).Children(func() {
			ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(func() {
				ui.Text(b.Code).Style(st.CodeStyle...)
			})
		})
	})
}

func renderStreamingSVGFenceCard(t kit.Tokens, ot openuiTokens, b *markdown.CodeBlockView, labels svgview.Labels) {
	RenderStreamingSVGCard(b, StreamingSVGCardStyle{
		Tokens:      t,
		Labels:      labels,
		CardBG:      ot.cardBG,
		SourceBG:    ot.inputBG,
		BorderColor: ot.hairlineSubtle,
		BorderWidth: ot.borderW,
		Radius:      openuiRadiusCard,
		TitleStyle:  ot.sansAttrs(ot.uiSize, s.Semibold, ot.strongInk, s.NoWrap(true)),
		CodeStyle:   []s.Attr{kit.ApplyTerminalFont(t.TerminalFont), s.TextColor(ot.bodyInk)},
	})
}

func (rc *renderCtx) depsFor(expr Expr) reactiveDeps {
	if expr == nil {
		return reactiveDeps{}
	}
	if rc.depsCache != nil {
		if cached, ok := rc.depsCache[expr]; ok {
			return cached
		}
	}
	deps := collectReactiveDeps(rc.doc, expr)
	if rc.depsCache == nil {
		rc.depsCache = make(map[Expr]reactiveDeps, 16)
	}
	rc.depsCache[expr] = deps
	return deps
}

func (rc *renderCtx) runPass(fn func()) {
	rc.runScopedPassAt(rc.scopePath, rc.surfaceDepth, fn)
}

func (rc *renderCtx) runScopedPass(scope string, fn func()) {
	rc.runScopedPassAt(scope, rc.surfaceDepth, fn)
}

func (rc *renderCtx) runScopedPassAt(scope string, depth int, fn func()) {
	prevScope := rc.scopePath
	prevDepth := rc.surfaceDepth
	prevSuppress := rc.suppressCardFrame
	prevSuppressBump := rc.suppressCardBump
	prevWidgetOcc := rc.widgetOcc
	prevScopeOcc := rc.scopeOcc
	rc.scopePath = scope
	rc.surfaceDepth = depth
	rc.suppressCardFrame = false
	rc.suppressCardBump = false
	rc.widgetOcc = nil
	rc.scopeOcc = nil
	if rc.active {
		defer func() {
			rc.scopePath = prevScope
			rc.surfaceDepth = prevDepth
			rc.suppressCardFrame = prevSuppress
			rc.suppressCardBump = prevSuppressBump
			rc.widgetOcc = prevWidgetOcc
			rc.scopeOcc = prevScopeOcc
		}()
		fn()
		return
	}
	rc.renderedNodes = 0
	rc.limitReached = false
	rc.active = true
	defer func() {
		rc.active = false
		rc.scopePath = prevScope
		rc.surfaceDepth = prevDepth
		rc.suppressCardFrame = prevSuppress
		rc.suppressCardBump = prevSuppressBump
		rc.widgetOcc = prevWidgetOcc
		rc.scopeOcc = prevScopeOcc
	}()
	fn()
}

func (rc *renderCtx) withSurfaceDepth(depth int, fn func()) {
	prev := rc.surfaceDepth
	rc.surfaceDepth = depth
	defer func() { rc.surfaceDepth = prev }()
	fn()
}

func (rc *renderCtx) nestedSurfaceAttrs(extra ...s.Attr) []s.Attr {
	if rc.surfaceDepth == 0 {
		return openuiCardAttrs(rc.ot, rc.ot.cardBG, extra...)
	}
	attrs := make([]s.Attr, 0, 2+len(extra))
	attrs = append(attrs, s.Radius(openuiRadiusNested), s.Background(rc.ot.nestedBG))
	return append(attrs, extra...)
}

func (rc *renderCtx) recessedWellAttrs(extra ...s.Attr) []s.Attr {
	if rc.surfaceDepth == 0 {
		return openuiCardAttrs(rc.ot, rc.ot.cardBG, extra...)
	}
	attrs := make([]s.Attr, 0, 2+len(extra))
	attrs = append(attrs, s.Radius(openuiRadiusNested), s.Background(rc.ot.wellBG))
	return append(attrs, extra...)
}

func (rc *renderCtx) claimRenderNode() bool {
	if rc.limitReached {
		return false
	}
	rc.renderedNodes++
	if rc.renderedNodes > maxRenderNodes {
		rc.limitReached = true
		renderErrorBadge(rc.t, rc.t.T(i18n.KeyChatOpenuiRenderNodeBudgetExceeded))
		return false
	}
	return true
}

// RenderDocument mounts an OpenUI Document onto MyGo with fine-grained $state signals
// and routes all actions exclusively through props.OnAction.
func RenderDocument(props RenderProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	ot := resolveOpenUITokens(t)
	r := t.Ruler
	rt := props.Runtime
	if rt == nil {
		rt = NewRuntime(nil)
	}
	if props.Doc != nil {
		rt.bindDocumentQuiet(props.Doc)
	}

	var cachedMDOpts *markdown.Options
	var lastNotDrawnDoc *Document
	c := ui.Current()
	var disposed atomic.Bool
	var mountID uint64
	var mountPost func(fn, onDrop func())
	if c != nil {
		mountPost = func(fn, onDrop func()) {
			if fn == nil {
				return
			}
			c.Post(func() {
				if disposed.Load() {
					rt.dispatchAfterDispose(mountID, fn, onDrop)
					return
				}
				fn()
			})
		}
	}
	mountID = rt.attachMount(mountPost)
	var postUI func(func())
	if mountPost != nil {
		postUI = func(fn func()) {
			rt.dispatchUI(nil, fn, nil)
		}
	}
	type armedTimer struct {
		dur    time.Duration
		epoch  uint64
		cancel func()
	}
	timers := make(map[string]*armedTimer)
	lastPolicy := rt.Policy()
	lastPaused := false
	wasPaused := false
	initialized := false

	stopTimers := func() {
		for _, tm := range timers {
			if tm != nil && tm.cancel != nil {
				tm.cancel()
			}
		}
		clear(timers)
	}
	ui.OnCleanup(func() {
		disposed.Store(true)
		stopTimers()
		rt.detachMount(mountID)
	})

	var syncTimers func(policy LivePolicy)
	syncTimers = func(policy LivePolicy) {
		if disposed.Load() || c == nil || lastPaused || !rt.hasToolHandler() {
			stopTimers()
			return
		}
		sched := rt.RefreshScheduleSeconds()
		if len(sched) == 0 {
			stopTimers()
			return
		}
		desired := make(map[string]time.Duration, len(sched))
		for _, id := range slices.Sorted(maps.Keys(sched)) {
			secs, ok := rt.EffectiveRefreshSeconds(id, policy)
			if !ok || secs <= 0 {
				continue
			}
			desired[id] = time.Duration(secs) * time.Second
		}
		for id, tm := range timers {
			dur, keep := desired[id]
			if !keep || tm == nil || tm.dur != dur || tm.epoch != rt.queryEpochOf(id) ||
				rt.isQueryInFlight(id) || rt.isQueryBlocked(id) {
				if tm != nil && tm.cancel != nil {
					tm.cancel()
				}
				delete(timers, id)
			}
		}
		for _, qid := range slices.Sorted(maps.Keys(desired)) {
			if rt.isQueryInFlight(qid) || rt.isQueryBlocked(qid) {
				continue
			}
			if _, exists := timers[qid]; exists {
				continue
			}
			id := qid
			dur := desired[qid]
			entry := &armedTimer{dur: dur, epoch: rt.queryEpochOf(id)}
			entry.cancel = c.After(dur, func() {
				if timers[id] == entry {
					delete(timers, id)
				}
				if disposed.Load() || lastPaused {
					return
				}
				if rt.isQueryInFlight(id) {
					return
				}
				if entry.epoch != rt.queryEpochOf(id) {
					syncTimers(lastPolicy)
					return
				}
				if _, ok := rt.EffectiveRefreshSeconds(id, lastPolicy); !ok {
					return
				}
				if !rt.refreshQueryAsyncWithDone(id, false, postUI) {
					syncTimers(lastPolicy)
				}
			})
			timers[id] = entry
		}
	}

	type liveScheduleState struct {
		docRev     uint64
		userPaused bool
		hostPaused bool
		policy     LivePolicy
	}

	root := ui.Column().Role(ui.RoleRegion).Label("OpenUI native view").Style(
		s.Width(s.Fill),
		s.Gap(float32(r.PanelRadius)),
		s.TextColor(ot.bodyInk),
	)

	root.Children(func() {
		ui.Watch(
			func() liveScheduleState {
				st := liveScheduleState{
					docRev:     rt.DocRevision().Get(),
					userPaused: rt.LivePaused().Get(),
					policy:     rt.Policy(),
				}
				if props.HostPaused != nil {
					st.hostPaused = props.HostPaused.Get()
				}
				if props.Policy != nil {
					st.policy = props.Policy.Get().Normalize()
				}
				return st
			},
			func(cur, prev liveScheduleState) {
				if disposed.Load() {
					return
				}
				lastPolicy = cur.policy
				rt.SetPolicy(cur.policy)
				effPaused := cur.userPaused || (cur.policy.AutoPauseInactive && cur.hostPaused)
				lastPaused = effPaused
				if effPaused {
					stopTimers()
					rt.CancelInFlight()
					wasPaused = true
				} else if wasPaused {
					wasPaused = false
					rt.RefreshActivePollingAsync(postUI)
					rt.runQueriesIfNeededAsync(postUI)
					syncTimers(cur.policy)
				} else {
					if !initialized || cur.docRev != prev.docRev {
						rt.runQueriesIfNeededAsync(postUI)
					}
					syncTimers(cur.policy)
				}
				initialized = true
				if props.OnReportNotDrawn != nil {
					if curDoc := rt.CurrentDocument(); curDoc != nil && !curDoc.Streaming && curDoc.Root == nil && curDoc != lastNotDrawnDoc {
						lastNotDrawnDoc = curDoc
						props.OnReportNotDrawn(slices.Clone(curDoc.Errors))
					}
				}
			},
		)
		ui.Watch(
			func() uint64 { return rt.QueryRevision().Get() },
			func(_, _ uint64) {
				if disposed.Load() || lastPaused {
					return
				}
				syncTimers(lastPolicy)
			},
		)
		ui.Watch(
			func() uint64 { return rt.Revision().Get() },
			func(_, _ uint64) {
				if disposed.Load() || lastPaused || !rt.hasDynamicRefreshExpr() {
					return
				}
				syncTimers(lastPolicy)
			},
		)
		ui.Dynamic(func() {
			_ = rt.DocRevision().Get()
			doc := rt.evaluateForRender()
			if doc == nil {
				return
			}
			rc := &renderCtx{
				t:                 t,
				ot:                ot,
				mdOpts:            cachedMDOpts,
				rt:                rt,
				doc:               doc,
				hostPaused:        props.HostPaused,
				policy:            props.Policy,
				postUI:            postUI,
				onAction:          props.OnAction,
				onBeforeToggle:    props.OnBeforeToggle,
				onPreviewLightbox: props.OnPreviewLightbox,
				onQuoteAnnotate:   props.OnQuoteAnnotate,
				onOpenCanvas:      props.OnOpenCanvas,
				sourceText:        props.SourceText,
				surfaceID:         props.SurfaceID,
				embedded:          props.Embedded,
			}
			rc.renderRoot()
			if rc.mdOpts != nil {
				cachedMDOpts = rc.mdOpts
			}
		})
	})

	return root
}

func (rc *renderCtx) renderRoot() {
	if rc.doc == nil {
		return
	}
	rc.runPass(func() {
		rc.renderDocumentToolbar(rc.doc)
		if st, ok := rc.doc.Statements[rc.doc.EntryName]; ok && st != nil && st.Expr != nil {
			if !isDirectComponentExpr(rc.doc, st.Expr) && rc.renderReactiveExpr(st.Expr, rc.doc.EntryName, "", nil) {
				return
			}
		}
		if rc.doc.Root != nil {
			if rc.embedded && rc.doc.Root.Type == "Card" && propString(rc.doc.Root, "variant") == "" {
				rc.suppressCardFrame = true
				rc.suppressCardBump = false
			}
			rc.renderNodeSafe(rc.doc.Root, "")
		}
	})
}

func (rc *renderCtx) trackDeps(deps reactiveDeps) {
	for _, v := range deps.vars {
		_ = rc.rt.Signal(v).Get()
	}
	if deps.hasQueryOrMut {
		_ = rc.rt.QueryRevision().Get()
	}
}

func (rc *renderCtx) renderDynamicDeps(deps reactiveDeps, fn func()) {
	scope := rc.nextScope("dyn")
	depth := rc.surfaceDepth
	ui.Dynamic(func() {
		rc.runScopedPassAt(scope, depth, func() {
			rc.trackDeps(deps)
			fn()
		})
	})
}

func (rc *renderCtx) renderReactiveExpr(expr Expr, stmtID, formName string, locals map[string]any) bool {
	deps := rc.depsFor(expr)
	if deps.empty() {
		return false
	}
	scope := rc.nextScope("dyn")
	depth := rc.surfaceDepth
	valMemo := ui.NewMemoFunc(func() any {
		rc.trackDeps(deps)
		return rc.evalLive(expr, stmtID, locals)
	}, sameOpenUIValue)
	ui.Dynamic(func() {
		val := valMemo.Get()
		rc.runScopedPassAt(scope, depth, func() {
			rc.renderDynamicValue(val, formName)
		})
	})
	return true
}

func (rc *renderCtx) renderMemoComponent(node *ComponentNode, renderStatic func(*ComponentNode)) bool {
	if node == nil || node.RawExpr() == nil {
		return false
	}
	deps := rc.depsFor(node.RawExpr())
	if deps.empty() {
		return false
	}
	call, stmtID, locals := node.RawExpr(), node.StatementID, node.Locals()
	scope := rc.nextScope("dyn")
	depth := rc.surfaceDepth
	nodeMemo := ui.NewMemoFunc(func() *ComponentNode {
		rc.trackDeps(deps)
		return rc.evalComponentLive(call, stmtID, locals)
	}, sameComponentNode)
	ui.Dynamic(func() {
		fresh := nodeMemo.Get()
		if fresh == nil {
			return
		}
		rc.runScopedPassAt(scope, depth, func() {
			renderStatic(fresh)
		})
	})
	return true
}

func (rc *renderCtx) liveEvalContext(locals map[string]any) *coreopenui.Evaluator {
	if len(locals) > 0 || rc.rt == nil {
		return coreopenui.NewDocEvaluator(rc.doc, rc.rt.evalState(), rc.doc.Streaming, locals)
	}
	curRev := rc.rt.evalSeq.Load()
	ev := rc.evalCache
	if ev == nil || !ev.Ready() {
		ev = coreopenui.NewDocEvaluator(rc.doc, rc.rt.evalState(), rc.doc.Streaming, nil)
		rc.evalCache = ev
		rc.evalCacheRev = curRev
	} else if rc.evalCacheRev != curRev {
		ev.ResetMemo()
		rc.evalCacheRev = curRev
	}
	ev.ResetBudget()
	return ev
}

func (rc *renderCtx) evalLive(expr Expr, stmtID string, locals map[string]any) any {
	if rc.doc == nil || expr == nil {
		return nil
	}
	return rc.liveEvalContext(locals).EvalExpr(expr, stmtID, true)
}

func (rc *renderCtx) evalComponentLive(call *CallExpr, stmtID string, locals map[string]any) *ComponentNode {
	if rc.doc == nil || call == nil {
		return nil
	}
	ev := rc.liveEvalContext(locals)
	if cn, ok := ev.EvalComponentCall(call, stmtID, true).(*ComponentNode); ok {
		return cn
	}
	return nil
}

func sameComponentNode(a, b *ComponentNode) bool {
	return sameComponentNodeDepth(a, b, 0)
}

func sameComponentNodeDepth(a, b *ComponentNode, depth int) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || depth > 32 {
		return false
	}
	if a.Type != b.Type || a.StatementID != b.StatementID || a.RawExpr() != b.RawExpr() {
		return false
	}
	return sameMapAnyDepth(a.Props, b.Props, depth+1) && sameMapAnyDepth(a.Locals(), b.Locals(), depth+1)
}

func sameOpenUIValue(a, b any) bool {
	return sameOpenUIValueDepth(a, b, 0)
}

func sameOpenUIValueDepth(a, b any, depth int) bool {
	if depth > 32 {
		return false
	}
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch x := a.(type) {
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case int:
		y, ok := b.(int)
		return ok && x == y
	case int64:
		y, ok := b.(int64)
		return ok && x == y
	case float64:
		y, ok := b.(float64)
		return ok && (x == y || (x != x && y != y))
	case float32:
		y, ok := b.(float32)
		return ok && (x == y || (x != x && y != y))
	case omittedValue:
		_, ok := b.(omittedValue)
		return ok
	case BindingRef:
		y, ok := b.(BindingRef)
		return ok && x == y
	case *ComponentNode:
		y, ok := b.(*ComponentNode)
		return ok && sameComponentNodeDepth(x, y, depth+1)
	case ActionPlan:
		y, ok := b.(ActionPlan)
		if !ok || len(x.Actions) != len(y.Actions) {
			return false
		}
		for i := range x.Actions {
			xa, ya := x.Actions[i], y.Actions[i]
			if xa.Action != ya.Action ||
				!slices.Equal(xa.RawExprs, ya.RawExprs) ||
				!sameAnySliceDepth(xa.Args, ya.Args, depth+1) ||
				!sameMapAnyDepth(xa.Locals(), ya.Locals(), depth+1) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		return ok && sameAnySliceDepth(x, y, depth+1)
	case []*ComponentNode:
		y, ok := b.([]*ComponentNode)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !sameComponentNodeDepth(x[i], y[i], depth+1) {
				return false
			}
		}
		return true
	case []string:
		y, ok := b.([]string)
		return ok && slices.Equal(x, y)
	case []float64:
		y, ok := b.([]float64)
		return ok && slices.Equal(x, y)
	case map[string]any:
		y, ok := b.(map[string]any)
		return ok && sameMapAnyDepth(x, y, depth+1)
	default:
		return false
	}
}

func sameAnySliceDepth(a, b []any, depth int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameOpenUIValueDepth(a[i], b[i], depth+1) {
			return false
		}
	}
	return true
}

func sameMapAnyDepth(a, b map[string]any, depth int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !sameOpenUIValueDepth(va, vb, depth+1) {
			return false
		}
	}
	return true
}

func (rc *renderCtx) propExpr(node *ComponentNode, propName string) Expr {
	if node == nil || node.RawExpr() == nil || rc.doc == nil || rc.doc.Library == nil {
		return nil
	}
	spec, ok := rc.doc.Library.LookupComponent(node.Type)
	if !ok {
		return nil
	}
	argExprs, _ := resolveComponentArgExprs(node.RawExpr(), spec)
	for i, ps := range spec.Props {
		if ps.Name == propName {
			if i < len(argExprs) {
				return argExprs[i]
			}
			return nil
		}
	}
	return nil
}

func (rc *renderCtx) reactiveStringGetter(node *ComponentNode, propName string) func() string {
	ex := rc.propExpr(node, propName)
	if ex == nil {
		return nil
	}
	deps := rc.depsFor(ex)
	if deps.empty() {
		return nil
	}
	stmtID := node.StatementID
	locals := node.Locals()
	return func() string {
		rc.trackDeps(deps)
		val := rc.evalLive(ex, stmtID, locals)
		if val == nil || val == omitted {
			return ""
		}
		return toStringJS(val)
	}
}

func (rc *renderCtx) reactiveText(node *ComponentNode, propName, fallback string, style ...s.Attr) {
	if getter := rc.reactiveStringGetter(node, propName); getter != nil {
		ui.Text(getter).Style(style...)
		return
	}
	ui.Text(fallback).Style(style...)
}

func (rc *renderCtx) reactiveTabularText(node *ComponentNode, propName, fallback string, style ...s.Attr) {
	if getter := rc.reactiveStringGetter(node, propName); getter != nil {
		kit.TabularText(getter, style...)
		return
	}
	kit.TabularText(fallback, style...)
}

func (rc *renderCtx) reactiveSectionLabel(node *ComponentNode, propName, fallback string, extra ...s.Attr) {
	attrs := rc.ot.sansAttrs(rc.ot.captionSize, s.Medium, rc.ot.mutedInk, extra...)
	rc.reactiveText(node, propName, fallback, attrs...)
}

func (rc *renderCtx) optionalReactiveText(node *ComponentNode, propName string, style ...s.Attr) {
	if getter := rc.reactiveStringGetter(node, propName); getter != nil {
		ui.Text(getter).Style(style...)
		return
	}
	if val := propString(node, propName); val != "" {
		ui.Text(val).Style(style...)
	}
}

func (rc *renderCtx) renderNodeSafe(node *ComponentNode, formName string) {
	if node == nil || !rc.claimRenderNode() {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			renderErrorBadge(rc.t, rc.t.Tf(i18n.KeyChatRenderErrorInSV, node.Type, rec))
		}
	}()
	rc.renderNode(node, formName)
}

func (rc *renderCtx) renderNode(node *ComponentNode, formName string) {
	t := rc.t
	ot := rc.ot
	r := t.Ruler
	pad := float32(r.PanelRadius)

	switch node.Type {
	case "Stack", "Column", "Row", "Buttons":
		dir := s.Vertical
		if node.Type == "Row" || node.Type == "Buttons" || propString(node, "direction") == "row" {
			dir = s.Horizontal
		}
		gap := propGapFloat32(node, "gap", pad)
		attrs := []s.Attr{s.Direction(dir), s.Gap(gap), s.Width(s.Fill)}
		if dir == s.Horizontal {
			attrs = append(attrs, s.Wrap(true), s.Align(s.Center))
		}
		ui.Box().Style(attrs...).Children(func() {
			rc.renderChildrenProp(node, "children", formName, dir == s.Horizontal)
		})

	case "Grid":
		rc.renderGridNode(node, formName)

	case "Card":
		rc.renderCardNode(node, formName)

	case "Header":
		ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
			rc.reactiveText(
				node,
				"title",
				propString(node, "title"),
				ot.sansAttrs(ot.bodySize+2, s.Semibold, ot.strongInk)...,
			)
			rc.optionalReactiveText(node, "subtitle", ot.sansAttrs(ot.uiSize, s.Regular, ot.mutedInk)...)
		})

	case "Tabs":
		rc.renderTabsNode(node, formName)

	case "Collapsible":
		rc.renderCollapsibleNode(node, formName)

	case "Text", "TextContent":
		variant := propString(node, "variant")
		attrs := ot.sansAttrs(ot.bodySize, s.Regular, ot.bodyInk)
		switch variant {
		case "heading":
			attrs = ot.sansAttrs(ot.bodySize+1.5, s.Semibold, ot.strongInk)
		case "muted":
			attrs = ot.sansAttrs(ot.uiSize, s.Regular, ot.mutedInk)
		case "code":
			attrs = []s.Attr{kit.ApplyTerminalFont(t.TerminalFont), s.FontSize(ot.codeSize), s.TextColor(ot.bodyInk)}
		}
		rc.reactiveText(node, "text", propString(node, "text"), attrs...)

	case "Heading":
		lvl := int(propFloat32(node, "level", 2))
		sz := ot.bodySize + float32(max(4-lvl, 1))
		rc.reactiveText(
			node,
			"text",
			propString(node, "text"),
			ot.sansAttrs(sz, s.Semibold, ot.strongInk)...,
		)

	case "Stat", "KPI":
		rc.renderSmartKPINode(node)

	case "Metric":
		ui.Column().Role(ui.RoleGroup).Style(
			rc.nestedSurfaceAttrs(s.Width(s.Fill), s.MinWidth(0), s.Overflow(s.Clip), s.Padding(10, 12), s.Gap(4))...,
		).Children(func() {
			rc.reactiveSectionLabel(node, "label", propString(node, "label"), s.SingleLine(true), s.Ellipsis("\u2026"))
			rc.reactiveTabularText(
				node,
				"value",
				toStringJS(node.Props["value"]),
				ot.sansAttrs(ot.bodySize+4, s.Semibold, ot.strongInk, s.SingleLine(true), s.Ellipsis("\u2026"))...,
			)
		})

	case "Form":
		name := propString(node, "name")
		ui.Column().Role(ui.RoleGroup).Label("Form "+name).Style(s.Width(s.Fill), s.Gap(pad)).Children(func() {
			rc.renderChildrenProp(node, "children", name, false)
		})

	case "FormControl":
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			rc.reactiveSectionLabel(node, "label", propString(node, "label"))
			rc.renderChildrenProp(node, "child", formName, false)
		})

	case "Input", "TextArea":
		rc.renderInputNode(node, formName, node.Type == "TextArea")

	case "Select":
		rc.renderSelectNode(node, formName)

	case "Checkbox", "Toggle":
		rc.renderBoolControlNode(node, formName, node.Type == "Toggle")

	case "Button":
		rc.renderButtonNode(node, formName)

	case "Table":
		rc.renderTableNode(node)

	case "EditableTable":
		rc.renderEditableTableNode(node, formName)

	default:
		if rc.renderControlNode(node, formName) {
			return
		}
		if rc.renderWidgetContainerNode(node, formName) {
			return
		}
		rc.renderReactiveLeaf(node, formName)
	}
}

func (rc *renderCtx) renderCardNode(node *ComponentNode, formName string) {
	ot := rc.ot
	suppress := rc.suppressCardFrame
	suppressBump := rc.suppressCardBump
	rc.suppressCardFrame = false
	rc.suppressCardBump = false

	plan, hasAction := node.Props["action"].(*ActionPlan)
	hasAction = hasAction && plan != nil
	variant := strings.ToLower(strings.TrimSpace(propString(node, "variant")))
	title := propString(node, "title")

	var attrs []s.Attr
	childDepth := rc.surfaceDepth + 1
	switch {
	case suppress:
		gap := float32(6)
		if !suppressBump {
			gap = 10
			childDepth = rc.surfaceDepth
		} else {
			childDepth = max(rc.surfaceDepth, 1)
		}
		attrs = []s.Attr{s.Width(s.Fill), s.Gap(gap)}
	case variant == "flat":
		attrs = []s.Attr{s.Width(s.Fill), s.Gap(8)}
		childDepth = rc.surfaceDepth
	case variant == "subtle" || (variant == "" && rc.surfaceDepth == 1):
		attrs = []s.Attr{
			s.Radius(openuiRadiusNested),
			s.Background(ot.nestedBG),
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Gap(6),
		}
	case variant == "" && rc.surfaceDepth >= 2:
		attrs = []s.Attr{
			s.Width(s.Fill),
			s.Padding(8, 0, 0, 0),
			s.BorderWidth(ot.borderW, 0, 0, 0),
			s.BorderColor(ot.hairlineFaint),
			s.Gap(6),
		}
	default:
		attrs = openuiCardAttrs(ot, ot.cardBG, s.Width(s.Fill), s.Padding(12, 14), s.Gap(8))
	}

	role := ui.RoleGroup
	if hasAction && !suppress {
		role = ui.RoleButton
		if variant == "subtle" || (variant == "" && rc.surfaceDepth == 1) {
			attrs = append(attrs,
				s.BorderWidth(ot.borderW),
				s.BorderColor(s.Transparent),
				s.Hover(s.Background(ot.hoverBG), s.BorderColor(ot.hairlineDefault)),
			)
		} else {
			attrs = append(attrs, s.Hover(s.Background(ot.hoverBG)))
		}
		attrs = append(attrs,
			s.Cursor(s.CursorPointer),
			s.Pressed(s.Scale(0.99)),
			kit.ButtonPressMotion(),
			ot.focusRingAttr(),
		)
	}

	col := ui.Column().Role(role).Label("Card " + title)
	if hasAction && !suppress {
		col.Focusable()
		col.OnClick(func() {
			if planRequiresValidation(plan) && !rc.rt.ValidateForm(formName) {
				return
			}
			rc.rt.DispatchAction(plan, formName, rc.onAction)
		})
	}
	col.Style(attrs...).Children(func() {
		rc.optionalReactiveText(node, "title", ot.sansAttrs(ot.bodySize, s.Semibold, ot.strongInk)...)
		rc.optionalReactiveText(node, "subtitle", ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
		rc.withSurfaceDepth(childDepth, func() {
			rc.renderChildrenProp(node, "children", formName, false)
		})
	})
}

func (rc *renderCtx) renderReactiveLeaf(node *ComponentNode, formName string) {
	if rc.renderMemoComponent(node, func(fresh *ComponentNode) {
		rc.renderLeafStatic(fresh, formName)
	}) {
		return
	}
	rc.renderLeafStatic(node, formName)
}

func (rc *renderCtx) renderLeafStatic(node *ComponentNode, formName string) {
	if node == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			renderErrorBadge(rc.t, rc.t.Tf(i18n.KeyChatRenderErrorInSV, node.Type, rec))
		}
	}()
	t := rc.t
	ot := rc.ot
	r := t.Ruler
	pad := float32(r.PanelRadius)

	switch node.Type {
	case "Divider":
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(pad)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(1), s.Background(ot.hairlineSubtle))
			if lbl := propString(node, "label"); lbl != "" {
				ui.Text(lbl).Style(ot.sansAttrs(ot.microSize, s.Medium, ot.mutedInk, s.NoWrap(true))...)
				ui.Box().Style(s.Grow(1), s.Height(1), s.Background(ot.hairlineSubtle))
			}
		})

	case "Markdown":
		content := propString(node, "content")
		if content != "" {
			markdown.View(content, rc.markdownOptions()).Style(s.Width(s.Fill))
		}

	case "Badge", "Tag":
		toneStr := propString(node, "tone")
		if toneStr == "" {
			toneStr = propString(node, "color")
		}
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   propString(node, "text"),
			Tone:   mapBadgeTone(toneStr),
		}).Style(s.AlignSelf(s.Start))

	case "Alert":
		iconName := icons.Info
		iconCol := ot.infoInk
		switch strings.ToLower(strings.TrimSpace(propString(node, "tone"))) {
		case "success":
			iconName = icons.CheckCircle
			iconCol = ot.successInk
		case "warning":
			iconName = icons.AlertTriangle
			iconCol = ot.warnInk
		case "error":
			iconName = icons.AlertTriangle
			iconCol = ot.errorInk
		}
		ui.Row().Role(ui.RoleStatus).Style(
			openuiCardAttrs(ot, ot.subtleFill, s.Width(s.Fill), s.Align(s.Start), s.Padding(12), s.Gap(8))...,
		).Children(func() {
			ui.Box().Style(s.TextColor(iconCol), s.Margin(1, 0, 0, 0), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 16)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
				if title := propString(node, "title"); title != "" {
					ui.Text(title).Style(ot.sansAttrs(ot.bodySize, s.Semibold, ot.strongInk)...)
				}
				if msg := propString(node, "message"); msg != "" {
					ui.Text(msg).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.mutedInk)...)
				}
			})
		})

	case "List":
		rc.renderListNode(node, formName)

	case "Code":
		rc.renderCodeNode(node)

	case "Diff":
		rc.renderDiffNode(node)

	case "Svg":
		rc.renderSVGNode(node)

	case "Diagram", "FlowGraph":
		rc.renderDiagramNode(node, formName)

	case "Chart", "BarChart", "LineChart", "AreaChart", "HorizontalBarChart",
		"RadarChart", "PieChart", "RadialChart", "Gauge", "Sparkline",
		"SingleStackedBarChart", "WaterfallChart", "FunnelChart", "Heatmap",
		"Gantt", "DistributionChart", "DumbbellChart", "IntervalsChart",
		"StatusTimeline", "Leaderboard", "ChecksRing":
		rc.renderChartNode(node)

	default:
		if rc.renderWidgetLeafNode(node, formName) {
			return
		}
		if formName == "" && rc.doc != nil && rc.doc.Library != nil {
			if _, known := rc.doc.Library.LookupComponent(node.Type); !known {
				renderErrorBadge(t, "Unknown component: "+node.Type)
			}
		}
	}
}

func isRowStretchChild(node *ComponentNode) bool {
	if node == nil {
		return false
	}
	switch node.Type {
	case "KPI", "Stat", "Metric", "Goal", "Column", "Stack", "Card", "Pressable", "Gauge", "PieChart", "RadialChart", "RadarChart":
		return true
	}
	return false
}

func rowStretchMinWidth(node *ComponentNode) float32 {
	if node == nil {
		return 120
	}
	switch node.Type {
	case "Gauge", "PieChart", "RadialChart", "RadarChart", "Card":
		return 180
	case "Pressable":
		return 160
	case "KPI", "Stat":
		if len(asAnySlice(node.Props["history"])) >= 2 {
			return 180
		}
		return 120
	default:
		return 120
	}
}

func (rc *renderCtx) renderChildrenProp(node *ComponentNode, propName, formName string, inRow bool) {
	if rc.limitReached {
		return
	}
	chExpr := rc.propExpr(node, propName)
	if chExpr == nil {
		rc.renderDynamicValue(node.Props[propName], formName, inRow)
		return
	}
	unwrapped := unwrapRefToArray(rc.doc, chExpr)
	if arr, ok := unwrapped.(*ArrayExpr); ok {
		preEval, _ := node.Props[propName].([]any)
		usePreEval := len(preEval) == len(arr.Elements)
		for i, elExpr := range arr.Elements {
			if rc.limitReached {
				break
			}
			var cachedVal any
			if usePreEval {
				cachedVal = preEval[i]
			}
			rc.renderChildExpr(elExpr, node.StatementID, formName, node.Locals(), cachedVal, inRow)
		}
		return
	}
	if isDirectComponentExpr(rc.doc, chExpr) {
		rc.renderDynamicValue(node.Props[propName], formName, inRow)
		return
	}
	if rc.renderReactiveExpr(chExpr, node.StatementID, formName, node.Locals()) {
		return
	}
	rc.renderDynamicValue(node.Props[propName], formName, inRow)
}

func (rc *renderCtx) renderChildExpr(
	elExpr Expr,
	parentStmtID, formName string,
	locals map[string]any,
	cachedVal any,
	inRow bool,
) {
	if rc.limitReached {
		return
	}
	if !isDirectComponentExpr(rc.doc, elExpr) && rc.renderReactiveExpr(elExpr, parentStmtID, formName, locals) {
		return
	}
	if cachedVal != nil {
		rc.renderDynamicValue(cachedVal, formName, inRow)
		return
	}
	rc.renderDynamicValue(rc.evalLive(elExpr, parentStmtID, locals), formName, inRow)
}

func (rc *renderCtx) renderDynamicValue(val any, formName string, inRow ...bool) {
	if rc.limitReached {
		return
	}
	stretchRow := len(inRow) > 0 && inRow[0]
	renderOne := func(cn *ComponentNode) {
		if stretchRow && isRowStretchChild(cn) {
			ui.Box().Style(s.Grow(1), s.MinWidth(rowStretchMinWidth(cn)), s.Overflow(s.Clip)).Children(func() {
				rc.renderNodeSafe(cn, formName)
			})
			return
		}
		rc.renderNodeSafe(cn, formName)
	}
	switch x := val.(type) {
	case *ComponentNode:
		renderOne(x)
	case []any:
		for _, el := range x {
			if rc.limitReached {
				break
			}
			if cn, ok := el.(*ComponentNode); ok {
				renderOne(cn)
			}
		}
	}
}

func boundVarName(raw any) string {
	if br, ok := raw.(BindingRef); ok {
		return br.Var
	}
	return ""
}

func resolveFormPropVal(rt *Runtime, formName, fieldName string, raw any) any {
	if _, bound := raw.(BindingRef); bound {
		return resolveBoundVal(rt, raw)
	}
	if existing, ok := rt.ExistingFormFieldValue(formName, fieldName); ok {
		return existing
	}
	return raw
}

func bindPropSignal[T comparable](rt *Runtime, raw any, conv func(any) T) (*ui.Signal[T], func(T)) {
	return bindPropSignalWithSync(rt, raw, conv, nil)
}

func bindPropSignalWithSync[T comparable](
	rt *Runtime,
	raw any,
	conv func(any) T,
	onSync func(T),
) (*ui.Signal[T], func(T)) {
	return bindFormPropSignal(rt, "", "", raw, conv, onSync)
}

func bindFormPropSignal[T comparable](
	rt *Runtime,
	formName, fieldName string,
	raw any,
	conv func(any) T,
	onSync func(T),
) (*ui.Signal[T], func(T)) {
	sig := ui.NewSignal(conv(resolveFormPropVal(rt, formName, fieldName, raw)))
	br, bound := raw.(BindingRef)
	if bound {
		stateSig := rt.Signal(br.Var)
		ui.Watch(
			func() T { return conv(stateSig.Get()) },
			func(v, _ T) {
				if sig.Peek() != v {
					sig.Set(v)
				}
				if onSync != nil {
					onSync(v)
				}
			},
		)
	}
	writeBack := func(v T) {
		if bound {
			rt.SetState(br.Var, v)
		}
	}
	return sig, writeBack
}

func (rc *renderCtx) renderChoiceChip(a11yLabel, text string, active func() bool, onClick func()) {
	ot := rc.ot
	btn := ui.Row().Role(ui.RoleButton).Label(a11yLabel).Focusable().Style(
		s.MinHeight(30),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(4, 12),
		s.Radius(openuiRadiusControl),
		s.BorderWidth(ot.borderW),
		s.Cursor(s.CursorPointer),
		s.Pressed(s.Scale(0.97)),
		kit.ButtonPressMotion(),
		ot.focusRingAttr(),
		s.Dynamic(func() s.Attr {
			if active() {
				return s.Of(
					s.Background(ot.primaryFill),
					s.BorderColor(ot.primaryFill),
					s.TextColor(ot.primaryOnFill),
				)
			}
			return s.Of(
				s.Background(ot.secondaryFill),
				s.BorderColor(ot.hairlineSubtle),
				s.TextColor(ot.bodyInk),
				s.Hover(s.Background(ot.secondaryHover), s.TextColor(ot.strongInk)),
			)
		}),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(
			s.FontSize(ot.uiSize),
			s.FontWeight(s.Medium),
			s.NoWrap(true),
		)
	})
}

func (rc *renderCtx) renderGridCells(count, cols int, gap float32, renderCell func(idx int)) {
	if count == 0 {
		return
	}
	if cols <= 1 {
		ui.Column().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
			for idx := range count {
				if rc.limitReached {
					break
				}
				cellIdx := idx
				ui.Box().Style(s.Width(s.Fill), s.MinWidth(0), s.Overflow(s.Clip)).Children(func() {
					renderCell(cellIdx)
				})
			}
		})
		return
	}
	minColW := float32(200)
	if cols == 3 {
		minColW = 165
	} else if cols >= 4 {
		minColW = 140
	}
	basisPct := max(100.0/float32(cols)-2.0, 18.0)
	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Start), s.Gap(gap)).Children(func() {
		for idx := range count {
			if rc.limitReached {
				break
			}
			cellIdx := idx
			ui.Box().Style(
				s.Grow(1),
				s.Basis(s.Percent(basisPct)),
				s.MinWidth(minColW),
				s.MaxWidth(s.Percent(100)),
				s.Overflow(s.Clip),
			).Children(func() {
				renderCell(cellIdx)
			})
		}
	})
}

func (rc *renderCtx) renderGridNode(node *ComponentNode, formName string) {
	cols := max(int(propFloat32(node, "columns", 2)), 1)
	gap := propGapFloat32(node, "gap", float32(rc.t.Ruler.PanelRadius))
	rawChExpr := rc.propExpr(node, "children")
	chExpr := unwrapRefToArray(rc.doc, rawChExpr)
	if arr, ok := chExpr.(*ArrayExpr); ok {
		preEval, _ := node.Props["children"].([]any)
		usePreEval := len(preEval) == len(arr.Elements)
		rc.renderGridCells(len(arr.Elements), cols, gap, func(idx int) {
			var cachedVal any
			if usePreEval {
				cachedVal = preEval[idx]
			}
			rc.renderChildExpr(arr.Elements[idx], node.StatementID, formName, node.Locals(), cachedVal, false)
		})
		return
	}
	if rawChExpr != nil {
		if deps := rc.depsFor(rawChExpr); !deps.empty() {
			stmtID, locals := node.StatementID, node.Locals()
			scope := rc.nextScope("dyn")
			depth := rc.surfaceDepth
			chMemo := ui.NewMemoFunc(func() any {
				rc.trackDeps(deps)
				return rc.evalLive(rawChExpr, stmtID, locals)
			}, sameOpenUIValue)
			ui.Dynamic(func() {
				children := toNodeSlice(chMemo.Get())
				rc.runScopedPassAt(scope, depth, func() {
					rc.renderGridCells(len(children), cols, gap, func(idx int) {
						rc.renderNodeSafe(children[idx], formName)
					})
				})
			})
			return
		}
	}
	children := toNodeSlice(node.Props["children"])
	rc.renderGridCells(len(children), cols, gap, func(idx int) {
		rc.renderNodeSafe(children[idx], formName)
	})
}

func (rc *renderCtx) renderCollapsibleNode(node *ComponentNode, formName string) {
	ot := rc.ot
	title := propString(node, "title")
	key := rc.widgetKey(node, title)
	var openSig *ui.Signal[bool]
	var writeOpen func(bool)
	if boundVarName(node.Props["open"]) != "" {
		openSig, writeOpen = bindPropSignal(rc.rt, node.Props["open"], toBool)
	} else {
		openSig = getOrCreateWidgetState(rc.rt, key, func() *ui.Signal[bool] {
			return ui.NewSignal(toBool(resolveBoundVal(rc.rt, node.Props["open"])))
		})
		writeOpen = func(bool) {}
	}
	skipInitialEnter := openSig.Peek()
	co := ui.CollapsibleBase(openSig)
	co.Trigger.Label(title).Style(
		s.Width(s.Fill),
		s.MinHeight(26),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 6),
		s.Radius(openuiRadiusControl),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.TextColor(ot.bodyInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ot.hoverBG), s.TextColor(ot.strongInk)),
		ot.focusRingAttr(),
	).OnClick(func() {
		skipInitialEnter = false
		if rc.onBeforeToggle != nil {
			rc.onBeforeToggle()
		}
		next := !openSig.Peek()
		openSig.Set(next)
		writeOpen(next)
	}).Children(func() {
		ui.Box().Style(
			s.TextColor(ot.mutedInk),
			s.NoShrink(true),
			kit.ChevronMotion(),
			s.Dynamic(func() s.Attr {
				if openSig.Get() {
					return s.Rotate(90)
				}
				return s.Rotate(0)
			}),
		).Children(func() {
			icons.Render(icons.ChevronRight, 14)
		})
		rc.reactiveText(
			node,
			"title",
			title,
			ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...,
		)
	})
	panelScope := key + "/panel"
	panelDepth := rc.surfaceDepth
	co.Panel(func(panel ui.Element) {
		panelAttrs := []s.Attr{
			s.Width(s.Fill),
			s.Padding(2, 0, 0, 7),
		}
		if skipInitialEnter {
			skipInitialEnter = false
		} else {
			panelAttrs = append(panelAttrs, kit.CollapseMotion())
		}
		panel.Style(panelAttrs...)
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(2, 0, 2, 13),
			s.BorderWidth(0, 0, 0, ot.borderW),
			s.BorderColor(ot.hairlineSubtle),
			s.Gap(6),
		).Children(func() {
			rc.runScopedPassAt(panelScope, panelDepth, func() {
				rc.renderChildrenProp(node, "children", formName, false)
			})
		})
	})
}

func (rc *renderCtx) renderTabsNode(node *ComponentNode, formName string) {
	r := rc.t.Ruler
	items := toNodeSlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	firstVal := propString(items[0], "value")
	key := rc.widgetKey(node, firstVal)
	var active *ui.Signal[string]
	var writeActive func(string)
	if boundVarName(node.Props["value"]) != "" {
		active, writeActive = bindPropSignal(rc.rt, node.Props["value"], func(raw any) string {
			if v := concatStringJS(raw); v != "" {
				return v
			}
			return firstVal
		})
	} else {
		active = getOrCreateWidgetState(rc.rt, key, func() *ui.Signal[string] {
			if v := concatStringJS(resolveBoundVal(rc.rt, node.Props["value"])); v != "" {
				return ui.NewSignal(v)
			}
			return ui.NewSignal(firstVal)
		})
		writeActive = func(string) {}
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(float32(r.PanelRadius))).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			for _, it := range items {
				if !rc.claimRenderNode() {
					break
				}
				val := propString(it, "value")
				lbl := propString(it, "label")
				rc.renderChoiceChip(
					"Tab "+lbl,
					lbl,
					func() bool { return active.Get() == val },
					func() {
						active.Set(val)
						writeActive(val)
					},
				)
			}
		})
		tabDepth := rc.surfaceDepth
		ui.Dynamic(func() {
			cur := active.Get()
			rc.runScopedPassAt(key+"/tab:"+cur, tabDepth, func() {
				for i, it := range items {
					if propString(it, "value") == cur {
						rc.renderChildrenProp(it, "children", formName, false)
						if formName != "" && i+1 < len(items) {
							nextVal := propString(items[i+1], "value")
							ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Padding(6, 0, 0, 0)).Children(func() {
								kit.Button(kit.ButtonProps{
									Tokens:  rc.t,
									Text:    rc.t.T(i18n.KeyChatOpenuiStepNext),
									Variant: kit.ButtonSecondary,
									Compact: true,
									OnClick: func() {
										active.Set(nextVal)
										writeActive(nextVal)
									},
								})
							})
						}
						break
					}
				}
			})
		})
	})
}

func estimateDisplayRunes(s string) float32 {
	var w float32
	for _, r := range s {
		if r > 0x7F {
			w += 1.75
		} else {
			w += 1.0
		}
	}
	return w
}

func (rc *renderCtx) renderCodeNode(node *ComponentNode) {
	t := rc.t
	ot := rc.ot
	lang := strings.TrimSpace(propString(node, "language"))
	codeText := propString(node, "code")
	wrapped := getOrCreateWidgetState(rc.rt, rc.widgetKey(node, lang), func() *ui.Signal[bool] {
		return ui.NewSignal(false)
	})
	copied := ui.NewSignal(false)
	c := ui.Current()
	var cancelCopy func()
	ui.OnCleanup(func() {
		if cancelCopy != nil {
			cancelCopy()
		}
	})

	iconBtn := func(label, tooltip string, onClick func(), content func(), extra ...s.Attr) {
		attrs := append([]s.Attr{
			s.Size(24),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(openuiRadiusControl),
			s.Background(s.Transparent),
			s.TextColor(ot.mutedInk),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(ot.hoverBG), s.TextColor(ot.strongInk)),
			s.Pressed(s.Scale(0.95)),
			kit.ButtonPressMotion(),
			ot.focusRingAttr(),
		}, extra...)
		btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().Style(attrs...)
		btn.OnClick(onClick)
		btn.Children(content)
	}

	ui.Column().Role(ui.RoleGroup).Label("OpenUI code " + lang).Style(
		rc.recessedWellAttrs(s.Width(s.Fill), s.Overflow(s.Clip))...,
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.MinHeight(28),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, 8, 2, 12),
			s.BorderWidth(0, 0, ot.borderW, 0),
			s.BorderColor(ot.hairlineSubtle),
		).Children(func() {
			hdrText := lang
			if hdrText == "" {
				hdrText = t.T(i18n.KeyChatPlainText)
			}
			ui.Text(hdrText).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk, s.SingleLine(true))...)
			ui.Spacer()
			iconBtn("Toggle code wrap", t.T(i18n.KeyChatWrapLines), func() {
				wrapped.Set(!wrapped.Peek())
			}, func() {
				icons.Render(icons.WordWrap, 14)
			}, s.When(wrapped, s.Background(ot.hoverBG), s.TextColor(ot.strongInk)))
			iconBtn("Copy code", t.T(i18n.KeyChatCopyCode), func() {
				if c != nil {
					c.WriteClipboard(codeText)
				}
				copied.Set(true)
				if cancelCopy != nil {
					cancelCopy()
				}
				if c != nil {
					cancelCopy = c.After(kit.CopyConfirmDuration, func() { copied.Set(false) })
				}
			}, func() {
				ui.Show(copied, func() {
					icons.Render(icons.Check, 14)
				}, func() {
					icons.Render(icons.Copy, 14)
				})
			}, s.When(copied, s.TextColor(ot.successInk)))
		})

		ui.Dynamic(func() {
			wrap := wrapped.Get()
			boxAttrs := []s.Attr{s.Width(s.Fill)}
			textAttrs := []s.Attr{
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(ot.codeSize),
				s.TextColor(ot.bodyInk),
				s.Padding(8, 12),
			}
			if !wrap {
				boxAttrs = append(boxAttrs, s.Overflow(s.ScrollX))
				textAttrs = append(textAttrs, s.NoWrap(true))
			} else {
				textAttrs = append(textAttrs, s.Width(s.Fill))
			}
			ui.Box().Style(boxAttrs...).Children(func() {
				ui.Text(codeText).Style(textAttrs...)
			})
		})
	})
}

func (rc *renderCtx) renderListNode(node *ComponentNode, formName string) {
	arr, ok := node.Props["items"].([]any)
	if !ok {
		return
	}
	ot := rc.ot
	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		for _, item := range arr {
			if rc.limitReached {
				break
			}
			if cn, ok := item.(*ComponentNode); ok {
				rc.renderNodeSafe(cn, formName)
				continue
			}
			if item != nil {
				if !rc.claimRenderNode() {
					break
				}
				ui.Text("\u2022 " + toStringJS(item)).Style(ot.sansAttrs(ot.bodySize, s.Regular, ot.bodyInk)...)
			}
		}
	})
}

func (rc *renderCtx) renderDiffNode(node *ComponentNode) {
	ot := rc.ot
	t := ot.t
	path := propString(node, "path")
	patch := propString(node, "patch")
	editorBG := ot.cardBG
	if rc.surfaceDepth > 0 {
		editorBG = ot.wellBG
	}
	box := ui.Column().Label("OpenUI diff " + path).Style(
		rc.recessedWellAttrs(s.Width(s.Fill), s.Overflow(s.Clip))...,
	)
	box.Children(func() {
		if path != "" {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Padding(6, 10),
				s.Background(ot.headerBG),
				s.BorderWidth(0, 0, ot.borderW, 0),
				s.BorderColor(ot.hairlineSubtle),
			).Children(func() {
				ui.Text(path).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk, s.SingleLine(true))...)
			})
		}
		ui.Box().Style(s.Width(s.Fill), s.MaxHeight(openuiDiffMaxH), s.Overflow(s.Scroll)).Children(func() {
			normPatch := normalizeDiffPatch(path, patch)
			if files, err := editor.ParsePatch(normPatch); err == nil && len(files) > 0 {
				et := declarative.BuildDiffEditorTheme(t)
				et.Background = editorBG
				et.Text = ot.bodyInk
				et.LineNumber = ot.hintInk
				et.Added = ot.diffAddSolid
				et.Deleted = ot.diffDelSolid
				norm := kit.NormalizeTerminalFont(t.TerminalFont)
				ds := &editor.DiffState{
					Layout:         editor.DiffUnified,
					Editable:       false,
					Indicators:     editor.DiffClassic,
					FitContent:     true,
					KeepScrollbars: false,
					Font:           editor.Font{Family: norm.Family, Size: ot.codeSize},
					LineHeight:     norm.LineHeight,
					Theme:          et,
				}
				ds.SetPatch(files[0])
				editor.DiffView(ds).Style(s.Width(s.Fill))
				return
			}
			renderFallbackColoredDiff(ot, patch)
		})
	})
}

func renderFallbackColoredDiff(ot openuiTokens, patch string) {
	t := ot.t
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	ui.Column().Style(s.Width(s.Fill), s.Padding(6, 0)).Children(func() {
		for _, ln := range lines {
			fg := ot.bodyInk
			bg := s.Transparent
			switch {
			case strings.HasPrefix(ln, "@@"):
				fg = ot.infoInk
				bg = ot.infoInk.Alpha(0.08)
			case strings.HasPrefix(ln, "+") && !strings.HasPrefix(ln, "+++"):
				fg = ot.diffAddSolid
				bg = ot.diffAddSolid.Alpha(0.12)
			case strings.HasPrefix(ln, "-") && !strings.HasPrefix(ln, "---"):
				fg = ot.diffDelSolid
				bg = ot.diffDelSolid.Alpha(0.12)
			case strings.HasPrefix(ln, "+++") || strings.HasPrefix(ln, "---"):
				fg = ot.mutedInk
			}
			ui.Box().Style(s.Width(s.Fill), s.Background(bg), s.Padding(1, 10)).Children(func() {
				ui.Text(ln).Style(kit.ApplyTerminalFont(t.TerminalFont), s.FontSize(ot.codeSize), s.TextColor(fg))
			})
		}
	})
}

func (rc *renderCtx) renderInputNode(node *ComponentNode, formName string, multi bool) {
	ot := rc.ot
	name := propString(node, "name")
	placeholder := propString(node, "placeholder")
	compType := "input"
	if multi {
		compType = "textarea"
	}
	bvar := boundVarName(node.Props["value"])
	valSig, writeVal := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], concatStringJS, func(v string) {
		rc.rt.syncFormFieldQuiet(formName, name, v, compType)
	})
	rc.rt.SeedFormField(formName, name, valSig.Peek(), compType, bvar)
	errSig := ui.NewSignal("")
	rules, _ := node.Props["rules"].(map[string]any)

	validate := func() bool {
		v := valSig.Peek()
		if ok, msg := ValidateField(rules, v); !ok {
			errSig.Set(localizedValidationError(ot.t, msg))
			return false
		}
		if errSig.Peek() != "" {
			errSig.Set("")
		}
		return true
	}
	if len(rules) > 0 {
		unreg := rc.rt.registerFormValidator(formName, name, validate)
		ui.OnCleanup(unreg)
	}

	onEdit := func() {
		v := valSig.Peek()
		validate()
		rc.rt.SetFormField(formName, name, v, compType)
		writeVal(v)
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
		styleAttrs := openuiSurfaceAttrs(
			ot,
			ot.inputBG,
			ot.hairlineDefault,
			openuiRadiusInput,
			kit.ApplyUIFont(ot.t.UIFont),
			s.FontSize(ot.uiSize),
			s.Width(s.Fill),
			s.Padding(6, 10),
			s.TextColor(ot.bodyInk),
			ot.focusRingAttr(),
		)
		if multi {
			ta := ui.TextArea(valSig).Lines(2, 6).Placeholder(placeholder)
			ta.Label(name).OnChange(onEdit)
			ta.Style(styleAttrs...)
		} else {
			in := ui.TextInput(valSig).Placeholder(placeholder)
			in.Label(name).OnChange(onEdit)
			in.Style(styleAttrs...)
		}
		ui.Show(func() bool { return errSig.Get() != "" }, func() {
			ui.Text(errSig.Get).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.errorInk)...)
		})
	})
}

func (rc *renderCtx) renderSelectNode(node *ComponentNode, formName string) {
	name := propString(node, "name")
	bvar := boundVarName(node.Props["value"])
	curSig, writeCur := bindFormPropSignal(rc.rt, formName, name, node.Props["value"], concatStringJS, func(v string) {
		rc.rt.syncFormFieldQuiet(formName, name, v, "select")
	})
	rc.rt.SeedFormField(formName, name, curSig.Peek(), "select", bvar)

	renderOpts := func(opts []selectOption) {
		ui.Row().Role(ui.RoleGroup).Label("Select "+name).Style(s.Wrap(true), s.Gap(4)).Children(func() {
			for _, opt := range opts {
				if !rc.claimRenderNode() {
					break
				}
				val, lbl := opt.Value, opt.Label
				rc.renderChoiceChip(
					lbl,
					lbl,
					func() bool { return curSig.Get() == val },
					func() {
						curSig.Set(val)
						rc.rt.SetFormField(formName, name, val, "select")
						writeCur(val)
					},
				)
			}
		})
	}
	if itemsExpr := rc.propExpr(node, "items"); itemsExpr != nil {
		if deps := rc.depsFor(itemsExpr); !deps.empty() {
			stmtID, locals := node.StatementID, node.Locals()
			rc.renderDynamicDeps(deps, func() {
				renderOpts(extractSelectOptions(rc.evalLive(itemsExpr, stmtID, locals)))
			})
			return
		}
	}
	renderOpts(extractSelectOptions(node.Props["items"]))
}

func (rc *renderCtx) renderBoolControlNode(node *ComponentNode, formName string, isToggle bool) {
	ot := rc.ot
	name := propString(node, "name")
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	comp := "checkbox"
	if isToggle {
		comp = "toggle"
	}
	bvar := boundVarName(node.Props["checked"])
	checkedSig, writeChecked := bindFormPropSignal(rc.rt, formName, name, node.Props["checked"], toBool, func(v bool) {
		rc.rt.syncFormFieldQuiet(formName, name, v, comp)
	})
	rc.rt.SeedFormField(formName, name, checkedSig.Peek(), comp, bvar)
	toggle := func() {
		next := !checkedSig.Peek()
		checkedSig.Set(next)
		rc.rt.SetFormField(formName, name, next, comp)
		writeChecked(next)
	}
	onKey := func(ev ui.KeyEvent) bool {
		if ev.Mods == 0 && (ev.Key == ui.KeySpace || ev.Key == ui.KeyEnter) {
			toggle()
			return true
		}
		return false
	}

	if isToggle {
		sw := ui.Row().Role(ui.RoleSwitch).Label(label).Focusable().Style(
			s.Align(s.Center),
			s.AlignSelf(s.Start),
			s.MinHeight(28),
			s.Gap(10),
			s.Padding(2, 2),
			s.Radius(openuiRadiusControl),
			s.Cursor(s.CursorPointer),
			ot.focusRingAttr(),
		)
		sw.OnClick(toggle)
		sw.OnKey(onKey)
		sw.Children(func() {
			ui.Box().Style(
				s.Width(36),
				s.Height(20),
				s.Radius(10),
				s.NoShrink(true),
				s.BorderWidth(ot.borderW),
				s.Dynamic(func() s.Attr {
					if checkedSig.Get() {
						return s.Of(
							s.Background(ot.primaryFill),
							s.BorderColor(ot.primaryFill),
						)
					}
					return s.Of(
						s.Background(ot.secondaryFill),
						s.BorderColor(ot.hairlineDefault),
					)
				}),
			).Children(func() {
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(2),
					s.Size(14),
					s.Radius(7),
					s.Dynamic(func() s.Attr {
						if checkedSig.Get() {
							return s.Of(s.Left(18), s.Background(ot.primaryOnFill))
						}
						return s.Of(s.Left(2), s.Background(ot.mutedInk))
					}),
				)
			})
			ui.Text(label).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.bodyInk)...)
		})
		return
	}

	cb := ui.Row().Role(ui.RoleCheckBox).Label(label).Focusable().Style(
		s.Align(s.Center),
		s.AlignSelf(s.Start),
		s.MinHeight(28),
		s.Gap(8),
		s.Padding(2, 2),
		s.Radius(openuiRadiusControl),
		s.Cursor(s.CursorPointer),
		ot.focusRingAttr(),
	)
	cb.OnClick(toggle)
	cb.OnKey(onKey)
	cb.Children(func() {
		ui.Box().Style(
			s.Size(16),
			s.Radius(kit.RadiusXS),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.BorderWidth(1.5),
			s.Dynamic(func() s.Attr {
				if checkedSig.Get() {
					return s.Of(
						s.Background(ot.primaryFill),
						s.BorderColor(ot.primaryFill),
						s.TextColor(ot.primaryOnFill),
					)
				}
				return s.Of(
					s.Background(ot.inputBG),
					s.BorderColor(ot.mutedInk.Alpha(0.55)),
					s.TextColor(s.Transparent),
				)
			}),
		).Children(func() {
			ui.Show(checkedSig, func() {
				icons.Render(icons.Check, 11)
			})
		})
		ui.Text(label).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.bodyInk)...)
	})
}

func planRequiresValidation(plan *ActionPlan) bool {
	if plan == nil {
		return false
	}
	for _, step := range plan.Actions {
		switch step.Action {
		case "Set", "Reset", "OpenUrl":
			continue
		default:
			return true
		}
	}
	return false
}

func (rc *renderCtx) renderButtonNode(node *ComponentNode, formName string) {
	ot := rc.ot
	label := propString(node, "label")
	variant := propString(node, "variant")
	bg := ot.secondaryFill
	hoverBg := ot.secondaryHover
	fg := ot.strongInk
	border := ot.hairlineSubtle
	switch variant {
	case "primary":
		bg = ot.primaryFill
		hoverBg = ot.primaryHover
		fg = ot.primaryOnFill
		border = ot.primaryFill
	case "danger":
		bg = ot.errorTint
		hoverBg = ot.errorInk.Alpha(0.18)
		fg = ot.errorInk
		border = ot.errorInk.Alpha(0.35)
	}
	hoverAttrs := []s.Attr{s.Background(hoverBg)}
	if variant == "primary" {
		hoverAttrs = append(hoverAttrs, s.BorderColor(hoverBg))
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		openuiSurfaceAttrs(
			ot,
			bg,
			border,
			openuiRadiusControl,
			s.MinHeight(30),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(5, 12),
			s.Cursor(s.CursorPointer),
			s.Hover(hoverAttrs...),
			s.Pressed(s.Scale(0.97)),
			kit.ButtonPressMotion(),
			ot.focusRingAttr(),
		)...,
	)
	btn.OnClick(func() {
		if plan, ok := node.Props["action"].(*ActionPlan); ok {
			if planRequiresValidation(plan) && !rc.rt.ValidateForm(formName) {
				return
			}
			rc.rt.DispatchAction(plan, formName, rc.onAction)
			return
		}
		if plan, ok := node.Props["share"].(*ActionPlan); ok {
			if planRequiresValidation(plan) && !rc.rt.ValidateForm(formName) {
				return
			}
			rc.rt.DispatchAction(plan, formName, rc.onAction)
			return
		}
		if !rc.rt.ValidateForm(formName) {
			return
		}
		liveLabel := label
		if ex := rc.propExpr(node, "label"); ex != nil {
			if v := rc.evalLive(ex, node.StatementID, node.Locals()); v != nil && v != omitted {
				liveLabel = toStringJS(v)
			}
		}
		rc.rt.DispatchAction(&ActionPlan{
			Actions: []ActionStep{{Action: "ToAssistant", Args: []any{liveLabel}}},
		}, formName, rc.onAction)
	})
	btn.Children(func() {
		rc.reactiveText(node, "label", label, ot.sansAttrs(ot.uiSize, s.Medium, fg, s.NoWrap(true))...)
	})
}

func openuiSurfaceAttrs(ot openuiTokens, bg, border s.Color, radius float32, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 4+len(extra))
	attrs = append(attrs,
		s.Radius(radius),
		s.Background(bg),
		s.BorderWidth(ot.borderW),
		s.BorderColor(border),
	)
	return append(attrs, extra...)
}

func openuiCardAttrs(ot openuiTokens, bg s.Color, extra ...s.Attr) []s.Attr {
	return openuiSurfaceAttrs(ot, bg, ot.hairlineSubtle, openuiRadiusCard, extra...)
}

func isDirectComponentCall(call *CallExpr) bool {
	return !call.IsFunc && call.Name != "Action" && call.Name != "Query" && call.Name != "Mutation"
}

func isDirectComponentExpr(doc *Document, expr Expr) bool {
	switch x := expr.(type) {
	case *CallExpr:
		return isDirectComponentCall(x)
	case *RefExpr:
		if doc == nil || strings.HasPrefix(x.Name, "$") {
			return false
		}
		st, ok := doc.Statements[x.Name]
		if !ok || st == nil || st.Kind != StmtValue {
			return false
		}
		call, ok := st.Expr.(*CallExpr)
		return ok && isDirectComponentCall(call)
	}
	return false
}

func unwrapRefToArray(doc *Document, expr Expr) Expr {
	if ref, ok := expr.(*RefExpr); ok && doc != nil && !strings.HasPrefix(ref.Name, "$") {
		if st, ok := doc.Statements[ref.Name]; ok && st != nil && st.Kind == StmtValue {
			if arr, ok := st.Expr.(*ArrayExpr); ok {
				return arr
			}
		}
	}
	return expr
}

func collectReactiveDeps(doc *Document, expr Expr) reactiveDeps {
	if expr == nil {
		return reactiveDeps{}
	}
	varSet := make(map[string]bool)
	visited := make(map[string]bool)
	hasQM := false

	var pre func(e Expr, depth int) bool
	pre = func(e Expr, depth int) bool {
		switch x := e.(type) {
		case *BindAssignExpr:
			if strings.HasPrefix(x.Name, "$") {
				varSet[x.Name] = true
			}
			return true
		case *RefExpr:
			if strings.HasPrefix(x.Name, "$") {
				varSet[x.Name] = true
				return false
			}
			if doc == nil {
				return false
			}
			if doc.Queries[x.Name] != nil || doc.Mutations[x.Name] != nil {
				hasQM = true
				return false
			}
			if visited[x.Name] {
				return false
			}
			visited[x.Name] = true
			if st, ok := doc.Statements[x.Name]; ok && st != nil {
				walkExpr(st.Expr, depth, pre)
			}
			return false
		case *CallExpr:
			if x.Name == "Action" {
				return false
			}
			if x.IsFunc {
				if isBuiltinAction(x.Name) || x.Name == "CopyToClipboard" {
					return false
				}
				if doc != nil && doc.Library != nil {
					if _, isAct := doc.Library.LookupAction(x.Name); isAct {
						return false
					}
				}
			}
		}
		return true
	}
	walkExpr(expr, 0, pre)

	return reactiveDeps{vars: slices.Sorted(maps.Keys(varSet)), hasQueryOrMut: hasQM}
}

func renderErrorBadge(t kit.Tokens, msg string) {
	kit.Badge(kit.BadgeProps{Tokens: t, Text: msg, Tone: kit.BadgeError})
}

func resolveBoundVal(rt *Runtime, raw any) any {
	if br, ok := raw.(BindingRef); ok {
		return rt.GetState(br.Var)
	}
	return raw
}

func propString(node *ComponentNode, key string) string {
	if node == nil || node.Props == nil {
		return ""
	}
	if s, ok := node.Props[key].(string); ok {
		return s
	}
	return ""
}

func propFloat32(node *ComponentNode, key string, def float32) float32 {
	if node == nil || node.Props == nil {
		return def
	}
	if v, ok := node.Props[key].(float64); ok && v > 0 {
		return float32(v)
	}
	return def
}

func propGapFloat32(node *ComponentNode, key string, def float32) float32 {
	if node == nil || node.Props == nil {
		return def
	}
	if v, ok := node.Props[key].(float64); ok && v > 0 {
		return float32(v)
	}
	if gs, ok := node.Props[key].(string); ok {
		switch strings.ToLower(strings.TrimSpace(gs)) {
		case "xs":
			return 4
		case "sm":
			return 8
		case "md":
			return 12
		case "lg":
			return 16
		case "xl":
			return 24
		}
	}
	return def
}

func toNodeSlice(raw any) []*ComponentNode {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]*ComponentNode, 0, len(arr))
	for _, el := range arr {
		if cn, ok := el.(*ComponentNode); ok {
			out = append(out, cn)
		}
	}
	return out
}

func normalizeDiffPatch(path, patch string) string {
	trimmed := strings.TrimSpace(patch)
	if trimmed == "" {
		return patch
	}
	if strings.Contains(trimmed, "\n--- ") || strings.HasPrefix(trimmed, "--- ") ||
		strings.Contains(trimmed, "\ndiff --git ") || strings.HasPrefix(trimmed, "diff --git ") {
		return patch
	}
	if strings.HasPrefix(trimmed, "@@") || strings.Contains(trimmed, "\n@@") {
		p := strings.TrimSpace(path)
		if p == "" {
			p = "file"
		}
		return "--- a/" + p + "\n+++ b/" + p + "\n" + patch
	}
	return patch
}

func mapBadgeTone(tone string) kit.BadgeTone {
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case "accent", "info":
		return kit.BadgeAccent
	case "success", "green", "healthy", "ok", "pass", "passed", "done", "active", "live":
		return kit.BadgeSuccess
	case "warning", "warn", "degraded", "pending", "stale":
		return kit.BadgeWarning
	case "error", "red", "fail", "failed", "critical", "down", "blocked":
		return kit.BadgeError
	case "muted", "gray":
		return kit.BadgeMuted
	default:
		return kit.BadgeNeutral
	}
}

var openuiValidationKeys = map[string]i18n.Key{
	"This field is required":                i18n.KeyChatOpenuiValRequired,
	"Enter a valid email address":           i18n.KeyChatOpenuiValEmail,
	"Enter a valid URL":                     i18n.KeyChatOpenuiValUrl,
	"Enter a numeric value":                 i18n.KeyChatOpenuiValNumeric,
	"Value does not match required pattern": i18n.KeyChatOpenuiValPattern,
}

func localizedValidationError(t kit.Tokens, msg string) string {
	if key, ok := openuiValidationKeys[msg]; ok {
		return t.T(key)
	}
	if rest, ok := strings.CutPrefix(msg, "Must be at least "); ok {
		if n, ok := strings.CutSuffix(rest, " characters"); ok {
			return t.Tf(i18n.KeyChatOpenuiValMinChars, n)
		}
		return t.Tf(i18n.KeyChatOpenuiValMinVal, rest)
	}
	if rest, ok := strings.CutPrefix(msg, "Must be at most "); ok {
		if n, ok := strings.CutSuffix(rest, " characters"); ok {
			return t.Tf(i18n.KeyChatOpenuiValMaxChars, n)
		}
		return t.Tf(i18n.KeyChatOpenuiValMaxVal, rest)
	}
	return msg
}
