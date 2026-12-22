package mathview

import (
	"container/list"
	"math"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// DefaultCacheCapacity bounds the shared LRU math layout cache to 512 entries.
	DefaultCacheCapacity = 512

	minMathFontSizeDIP float32 = 8.0
	maxMathFontSizeDIP float32 = 96.0
	minGlyphSizeDIP    float32 = 6.0

	scriptScaleFactor       float32 = 0.74
	scriptScriptScaleFactor float32 = 0.58
	displayFracScaleFactor  float32 = 0.88
)

// LayoutBox holds the immutable Box-and-Glue geometry and flat draw list for a
// laid-out TeX expression. Width is the horizontal advance, Height is the
// ascent above the baseline, and Depth is the descent below the baseline.
type LayoutBox struct {
	Width  float32
	Height float32
	Depth  float32
	ops    []drawOp
}

// TotalHeight returns Height + Depth in DIPs.
func (b *LayoutBox) TotalHeight() float32 {
	if b == nil {
		return 0
	}
	return b.Height + b.Depth
}

// OpCount returns the number of flat drawing primitives in the laid-out box.
func (b *LayoutBox) OpCount() int {
	if b == nil {
		return 0
	}
	return len(b.ops)
}

type drawOpKind uint8

const (
	opText drawOpKind = iota
	opLine
	opRectBorder
	opRadical
	opDelim
	opAccent
)

type drawOp struct {
	kind       drawOpKind
	x          float32
	y          float32
	x1         float32
	y1         float32
	w          float32
	h          float32
	thickness  float32
	text       string
	fontSize   float32
	fontFamily string
	bold       bool
	italic     bool
	delim      DelimKind
	accent     AccentKind
	colorName  string
}

type mathLevel uint8

const (
	levelDisplay mathLevel = iota
	levelText
	levelScript
	levelScriptScript
)

type box struct {
	width     float32
	height    float32
	depth     float32
	inkTop    float32
	inkBottom float32
	class     AtomClass
	italic    bool
	ops       []drawOp
}

type layoutCtx struct {
	baseSize  float32
	uiFont    string
	monoFont  string
	level     mathLevel
	fontStyle MathStyle
	colorName string
}

func (c layoutCtx) fontSize() float32 {
	var scale float32 = 1.0
	switch c.level {
	case levelScript:
		scale = scriptScaleFactor
	case levelScriptScript:
		scale = scriptScriptScaleFactor
	}
	return max(c.baseSize*scale, minGlyphSizeDIP)
}

func (c layoutCtx) scriptLevel() mathLevel {
	switch c.level {
	case levelDisplay, levelText:
		return levelScript
	default:
		return levelScriptScript
	}
}

func (c layoutCtx) fracChildCtx(fs FracStyle) layoutCtx {
	child := c
	switch fs {
	case FracStyleDisplay:
		child.level = levelText
		return child
	case FracStyleText:
		child.level = levelScript
		return child
	}
	switch c.level {
	case levelDisplay:
		child.baseSize = max(c.baseSize*displayFracScaleFactor, minGlyphSizeDIP)
		child.level = levelText
	case levelText:
		child.level = levelScript
	default:
		child.level = levelScriptScript
	}
	return child
}

func (c layoutCtx) withLevel(override StyleLevelOverride) layoutCtx {
	out := c
	switch override {
	case StyleLevelDisplay:
		out.level = levelDisplay
	case StyleLevelText:
		out.level = levelText
	case StyleLevelScript:
		out.level = levelScript
	case StyleLevelScriptScript:
		out.level = levelScriptScript
	}
	return out
}

func (c layoutCtx) axisHeight() float32 {
	return c.fontSize() * 0.28
}

func (c layoutCtx) ruleThickness() float32 {
	return max(c.fontSize()*0.058, 1.0)
}

type cacheKey struct {
	tex      string
	fontBits uint32
	display  bool
	uiFont   string
	monoFont string
}

type cacheEntry struct {
	key cacheKey
	box *LayoutBox
}

type layoutLRU struct {
	mu      sync.Mutex
	cap     int
	order   *list.List
	entries map[cacheKey]*list.Element
}

func newLayoutLRU(capacity int) *layoutLRU {
	if capacity <= 0 {
		capacity = DefaultCacheCapacity
	}
	return &layoutLRU{
		cap:     capacity,
		order:   list.New(),
		entries: make(map[cacheKey]*list.Element, capacity),
	}
}

func (c *layoutLRU) get(key cacheKey) (*LayoutBox, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.order.MoveToFront(elem)
		return elem.Value.(*cacheEntry).box, true
	}
	return nil, false
}

func (c *layoutLRU) put(key cacheKey, b *LayoutBox) {
	if b == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		elem.Value.(*cacheEntry).box = b
		c.order.MoveToFront(elem)
		return
	}
	elem := c.order.PushFront(&cacheEntry{key: key, box: b})
	c.entries[key] = elem
	for c.order.Len() > c.cap {
		back := c.order.Back()
		if back == nil {
			break
		}
		evicted := back.Value.(*cacheEntry)
		c.order.Remove(back)
		delete(c.entries, evicted.key)
	}
}

func (c *layoutLRU) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

func (c *layoutLRU) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order.Init()
	clear(c.entries)
}

var defaultLayoutCache = newLayoutLRU(DefaultCacheCapacity)

// CacheLen returns the current number of entries held in the shared LRU cache.
func CacheLen() int {
	return defaultLayoutCache.len()
}

// ClearCache removes all entries from the shared LRU math layout cache.
func ClearCache() {
	defaultLayoutCache.clear()
}

// Layout parses and lays out tex at fontSize in display or inline mode, using
// the bounded 512-entry LRU cache keyed by (tex, fontSize, display) and active
// font families.
func Layout(tex string, fontSize float32, display bool, tokens kit.Tokens) (*LayoutBox, error) {
	resolved := kit.ResolveTokensOrDefault(tokens)
	if fontSize <= 0 {
		fontSize = resolved.UIFont.Size
	}
	fontSize = clampF32(fontSize, minMathFontSizeDIP, maxMathFontSizeDIP)

	key := cacheKey{
		tex:      tex,
		fontBits: math.Float32bits(fontSize),
		display:  display,
		uiFont:   resolved.UIFont.Family,
		monoFont: resolved.TerminalFont.Family,
	}
	if cached, ok := defaultLayoutCache.get(key); ok {
		return cached, nil
	}

	root, err := Parse(tex)
	if err != nil {
		return nil, err
	}

	level := levelText
	if display {
		level = levelDisplay
	}
	ctx := layoutCtx{
		baseSize: fontSize,
		uiFont:   resolved.UIFont.Family,
		monoFont: resolved.TerminalFont.Family,
		level:    level,
	}
	b := layoutNode(root, ctx)
	out := &LayoutBox{
		Width:  max(b.width, 0),
		Height: max(b.height, 0),
		Depth:  max(b.depth, 0),
		ops:    b.ops,
	}
	defaultLayoutCache.put(key, out)
	return out, nil
}

func layoutNode(n Node, ctx layoutCtx) box {
	if n == nil {
		return emptyBox(ctx)
	}
	switch v := n.(type) {
	case *RowNode:
		return layoutRow(v.Items, ctx)
	case *AtomNode:
		return layoutAtom(v, ctx)
	case *BigOpNode:
		return layoutBigOp(v, ctx)
	case *ScriptNode:
		return layoutScript(v, ctx)
	case *FracNode:
		return layoutFrac(v, ctx)
	case *SqrtNode:
		return layoutSqrt(v, ctx)
	case *DelimNode:
		return layoutDelim(v, ctx)
	case *AccentNode:
		return layoutAccent(v, ctx)
	case *OverUnderNode:
		return layoutOverUnder(v, ctx)
	case *SpaceNode:
		return box{width: v.Em * ctx.fontSize(), class: AtomOrd}
	case *PhantomNode:
		inner := layoutNode(v.Body, ctx)
		inner.ops = nil
		return inner
	case *StyleNode:
		child := ctx.withLevel(v.Level)
		if v.Font != StyleDefault {
			child.fontStyle = v.Font
		}
		return layoutNode(v.Body, child)
	case *ColorNode:
		child := ctx
		child.colorName = strings.TrimSpace(v.Name)
		return layoutNode(v.Body, child)
	case *EnvNode:
		return layoutEnv(v, ctx)
	default:
		return emptyBox(ctx)
	}
}

func emptyBox(ctx layoutCtx) box {
	sz := ctx.fontSize()
	return box{
		height:    sz * 0.65,
		depth:     sz * 0.15,
		inkTop:    sz * 0.50,
		inkBottom: 0,
		class:     AtomOrd,
	}
}

func layoutRow(items []Node, ctx layoutCtx) box {
	if len(items) == 0 {
		return box{class: AtomOrd}
	}
	boxes := make([]box, len(items))
	classes := make([]AtomClass, len(items))
	for i, item := range items {
		boxes[i] = layoutNode(item, ctx)
		classes[i] = boxes[i].class
	}

	prevEffective := AtomOpen
	for i := range classes {
		if classes[i] == AtomBin {
			switch prevEffective {
			case AtomBin, AtomOp, AtomRel, AtomOpen, AtomPunct:
				classes[i] = AtomOrd
			}
			if i == len(classes)-1 || classes[i+1] == AtomRel || classes[i+1] == AtomClose || classes[i+1] == AtomPunct {
				classes[i] = AtomOrd
			}
		}
		if _, isSpace := items[i].(*SpaceNode); !isSpace {
			prevEffective = classes[i]
		}
	}

	sz := ctx.fontSize()
	mu := sz / 18.0
	compact := ctx.level == levelScript || ctx.level == levelScriptScript

	var out box
	out.class = AtomOrd
	if len(classes) == 1 {
		out.class = classes[0]
	}

	cursorX := float32(0)
	lastNonSpaceIdx := -1
	for i := range boxes {
		if _, isSpace := items[i].(*SpaceNode); !isSpace && lastNonSpaceIdx >= 0 {
			gap := interAtomGlue(classes[lastNonSpaceIdx], classes[i], compact) * mu
			cursorX += gap
		}
		b := boxes[i]
		out.ops = appendShifted(out.ops, b.ops, cursorX, 0)
		cursorX += b.width
		if b.height > out.height {
			out.height = b.height
		}
		if b.depth > out.depth {
			out.depth = b.depth
		}
		if b.inkTop > out.inkTop {
			out.inkTop = b.inkTop
		}
		if b.inkBottom > out.inkBottom {
			out.inkBottom = b.inkBottom
		}
		if _, isSpace := items[i].(*SpaceNode); !isSpace {
			lastNonSpaceIdx = i
		}
	}
	out.width = max(cursorX, 0)
	if len(boxes) > 0 {
		out.italic = boxes[len(boxes)-1].italic
	}
	return out
}

func interAtomGlue(left, right AtomClass, compact bool) float32 {
	switch {
	case left == AtomRel || right == AtomRel:
		if compact || left == AtomOpen || right == AtomClose || right == AtomPunct || left == AtomRel && right == AtomRel {
			return 0
		}
		return 5.0
	case left == AtomBin || right == AtomBin:
		if compact || left == AtomOpen || right == AtomClose {
			return 0
		}
		return 4.0
	case left == AtomPunct:
		if right == AtomClose || right == AtomPunct {
			return 0
		}
		if compact {
			return 1.5
		}
		return 3.0
	case left == AtomOp && (right == AtomOrd || right == AtomOp || right == AtomInner):
		return 3.0
	case (left == AtomOrd || left == AtomClose || left == AtomInner) && right == AtomOp:
		return 3.0
	case left == AtomInner && right != AtomClose && right != AtomPunct:
		if !compact {
			return 2.0
		}
	}
	return 0
}

func layoutAtom(a *AtomNode, ctx layoutCtx) box {
	sz := ctx.fontSize()
	effStyle := a.Style
	if effStyle == StyleDefault {
		effStyle = ctx.fontStyle
	}

	txt := a.Text
	family := ctx.uiFont
	bold := false
	italic := false

	switch effStyle {
	case StyleBlackboard, StyleCalligraphic, StyleFraktur:
		txt = TransformStyle(effStyle, txt)
	case StyleBold:
		bold = true
	case StyleItalic:
		italic = true
	case StyleMono:
		family = ctx.monoFont
	case StyleRoman, StyleSans, StyleText, StyleOperator:
		if strings.ContainsRune(txt, ' ') {
			txt = strings.ReplaceAll(txt, " ", "\u00A0")
		}
	default:
		if a.IsIdent || (a.IsGreek && !a.IsUpper) {
			italic = true
		}
	}

	m := measureShapedText(txt, family, sz, bold, italic)
	adv := m.width
	if italic {
		adv += sz * 0.05
	}
	return box{
		width:     adv,
		height:    m.ascent,
		depth:     m.descent,
		inkTop:    m.inkTop,
		inkBottom: m.inkBottom,
		class:     a.Class,
		italic:    italic,
		ops: []drawOp{{
			kind:       opText,
			x:          0,
			y:          0,
			text:       txt,
			fontSize:   sz,
			fontFamily: family,
			bold:       bold,
			italic:     italic,
			colorName:  ctx.colorName,
		}},
	}
}

func layoutBigOp(op *BigOpNode, ctx layoutCtx) box {
	sz := ctx.fontSize()
	if op.Info.Named {
		m := measureShapedText(op.Info.Glyph, ctx.uiFont, sz, false, false)
		return box{
			width:     m.width,
			height:    m.ascent,
			depth:     m.descent,
			inkTop:    m.inkTop,
			inkBottom: m.inkBottom,
			class:     AtomOp,
			ops: []drawOp{{
				kind:       opText,
				x:          0,
				y:          0,
				text:       op.Info.Glyph,
				fontSize:   sz,
				fontFamily: ctx.uiFont,
				colorName:  ctx.colorName,
			}},
		}
	}

	scale := float32(1.18)
	if op.Info.Integral {
		scale = 1.28
	}
	if ctx.level == levelDisplay {
		scale = 1.48
		if op.Info.Integral {
			scale = 1.70
		}
	}
	opSize := sz * scale
	m := measureShapedText(op.Info.Glyph, ctx.uiFont, opSize, false, false)
	axis := ctx.axisHeight()
	visualCenter := (m.ascent - m.descent) * 0.5
	shiftY := visualCenter - axis
	h := max(m.ascent-shiftY, axis+opSize*0.35)
	d := max(m.descent+shiftY, 0)
	pad := sz * 0.06
	return box{
		width:     m.width + pad*2,
		height:    h,
		depth:     d,
		inkTop:    h,
		inkBottom: d,
		class:     AtomOp,
		italic:    op.Info.Integral,
		ops: []drawOp{{
			kind:       opText,
			x:          pad,
			y:          shiftY,
			text:       op.Info.Glyph,
			fontSize:   opSize,
			fontFamily: ctx.uiFont,
			colorName:  ctx.colorName,
		}},
	}
}

func shouldStackLimits(sc *ScriptNode, ctx layoutCtx) bool {
	if acc, ok := sc.Base.(*AccentNode); ok {
		if acc.Kind == AccentOverbrace || acc.Kind == AccentUnderbrace {
			return true
		}
	}
	if sc.Limits == LimitsDisplay {
		return true
	}
	if sc.Limits == LimitsNoLimits {
		return false
	}
	if op, ok := sc.Base.(*BigOpNode); ok {
		return ctx.level == levelDisplay && op.Info.DefaultLimits
	}
	return false
}

func layoutScript(sc *ScriptNode, ctx layoutCtx) box {
	base := layoutNode(sc.Base, ctx)
	scriptCtx := ctx
	scriptCtx.level = ctx.scriptLevel()

	var supBox box
	var subBox box
	hasSup := sc.Sup != nil
	hasSub := sc.Sub != nil
	if hasSup {
		supBox = layoutNode(sc.Sup, scriptCtx)
	}
	if hasSub {
		subBox = layoutNode(sc.Sub, scriptCtx)
	}
	if !hasSup && !hasSub {
		return base
	}

	sz := ctx.fontSize()
	if shouldStackLimits(sc, ctx) {
		return layoutStackedLimits(base, supBox, subBox, hasSup, hasSub, sz)
	}

	scriptSz := scriptCtx.fontSize()
	supShift := float32(0)
	subShift := float32(0)
	if hasSup {
		supShift = max(base.inkTop-scriptSz*0.32, sz*0.42)
		if supShift-supBox.depth < sz*0.16 {
			supShift = supBox.depth + sz*0.16
		}
	}
	if hasSub {
		subShift = max(base.inkBottom+scriptSz*0.26, sz*0.24)
		if hasSup {
			subShift = max(subShift, sz*0.30)
		}
	}
	if hasSup && hasSub {
		supBottom := -supShift + supBox.depth
		subTop := subShift - subBox.height
		minGap := max(sz*0.14, 1.5)
		if subTop-supBottom < minGap {
			need := minGap - (subTop - supBottom)
			supShift += need * 0.55
			subShift += need * 0.45
		}
	}

	supKern := float32(0)
	if base.italic {
		supKern = sz * 0.05
	}
	scriptW := float32(0)
	if hasSup {
		scriptW = max(scriptW, supBox.width+supKern)
	}
	if hasSub {
		scriptW = max(scriptW, subBox.width)
	}

	out := box{
		width:     base.width + scriptW + sz*0.04,
		height:    base.height,
		depth:     base.depth,
		inkTop:    base.inkTop,
		inkBottom: base.inkBottom,
		class:     base.class,
		ops:       appendShifted(nil, base.ops, 0, 0),
	}
	if hasSup {
		out.ops = appendShifted(out.ops, supBox.ops, base.width+supKern, -supShift)
		out.height = max(out.height, supShift+supBox.height)
		out.inkTop = max(out.inkTop, supShift+supBox.inkTop)
	}
	if hasSub {
		out.ops = appendShifted(out.ops, subBox.ops, base.width, subShift)
		out.depth = max(out.depth, subShift+subBox.depth)
		out.inkBottom = max(out.inkBottom, subShift+subBox.inkBottom)
	}
	return out
}

func layoutStackedLimits(base, sup, sub box, hasSup, hasSub bool, sz float32) box {
	totalW := base.width
	if hasSup {
		totalW = max(totalW, sup.width)
	}
	if hasSub {
		totalW = max(totalW, sub.width)
	}
	gap := max(sz*0.14, 2.0)

	baseX := (totalW - base.width) * 0.5
	out := box{
		width:     totalW,
		height:    base.height,
		depth:     base.depth,
		inkTop:    base.inkTop,
		inkBottom: base.inkBottom,
		class:     base.class,
		ops:       appendShifted(nil, base.ops, baseX, 0),
	}
	if hasSup {
		supBaseY := -base.height - gap - sup.depth
		supX := (totalW - sup.width) * 0.5
		out.ops = appendShifted(out.ops, sup.ops, supX, supBaseY)
		out.height = max(out.height, -supBaseY+sup.height)
		out.inkTop = out.height
	}
	if hasSub {
		subBaseY := base.depth + gap + sub.height
		subX := (totalW - sub.width) * 0.5
		out.ops = appendShifted(out.ops, sub.ops, subX, subBaseY)
		out.depth = max(out.depth, subBaseY+sub.depth)
		out.inkBottom = out.depth
	}
	return out
}

func layoutFrac(f *FracNode, ctx layoutCtx) box {
	childCtx := ctx.fracChildCtx(f.Style)
	num := layoutNode(f.Num, childCtx)
	den := layoutNode(f.Den, childCtx)

	sz := ctx.fontSize()
	axis := ctx.axisHeight()
	rule := ctx.ruleThickness()
	padX := sz * 0.12
	marginX := sz * 0.08
	innerW := max(num.width, den.width) + padX*2

	gapNum := max(sz*0.16, 2.0)
	gapDen := gapNum
	if ctx.level != levelDisplay && f.Style != FracStyleDisplay {
		gapNum = max(sz*0.10, 1.5)
		gapDen = gapNum
	}

	barHalf := rule * 0.5
	if !f.HasBar {
		barHalf = 0
	}
	numBaseY := -axis - barHalf - gapNum - num.depth
	denBaseY := -axis + barHalf + gapDen + den.height

	numX := marginX + (innerW-num.width)*0.5
	denX := marginX + (innerW-den.width)*0.5

	var ops []drawOp
	ops = appendShifted(ops, num.ops, numX, numBaseY)
	ops = appendShifted(ops, den.ops, denX, denBaseY)
	if f.HasBar {
		ops = append(ops, drawOp{
			kind:      opLine,
			x:         marginX,
			y:         -axis,
			x1:        marginX + innerW,
			y1:        -axis,
			thickness: rule,
			colorName: ctx.colorName,
		})
	}

	h := max(-numBaseY+num.height, axis+rule)
	d := max(denBaseY+den.depth, 0)
	return box{
		width:     innerW + marginX*2,
		height:    h,
		depth:     d,
		inkTop:    h,
		inkBottom: d,
		class:     AtomInner,
		ops:       ops,
	}
}

func layoutSqrt(sq *SqrtNode, ctx layoutCtx) box {
	body := layoutNode(sq.Body, ctx)
	sz := ctx.fontSize()
	rule := ctx.ruleThickness()
	clearance := max(sz*0.16, 2.0)

	topY := -body.height - clearance - rule*0.5
	botY := body.depth + sz*0.06
	radH := max(botY-topY, sz*0.95)
	radW := clampF32(sz*0.55+radH*0.08, sz*0.52, sz*0.95)
	endPad := sz * 0.12

	var ops []drawOp
	leftShift := float32(0)
	topExtra := float32(0)
	if sq.Index != nil {
		idxCtx := ctx
		idxCtx.level = levelScriptScript
		idxBox := layoutNode(sq.Index, idxCtx)
		kneeY := topY + radH*0.55
		idxRight := radW * 0.44
		idxX := idxRight - idxBox.width
		if idxX < 0 {
			leftShift = -idxX + sz*0.04
			idxX = sz * 0.04
		}
		idxBaseY := kneeY - max(sz*0.12, 1.5) - idxBox.depth
		ops = appendShifted(ops, idxBox.ops, idxX, idxBaseY)
		if -idxBaseY+idxBox.height > -topY+rule {
			topExtra = (-idxBaseY + idxBox.height) - (-topY + rule)
		}
	}

	radX := leftShift
	bodyX := radX + radW + sz*0.06
	barEndX := bodyX + body.width + endPad

	ops = append(ops, drawOp{
		kind:      opRadical,
		x:         radX,
		y:         topY,
		x1:        barEndX,
		w:         radW,
		h:         radH,
		thickness: rule,
		colorName: ctx.colorName,
	})
	ops = appendShifted(ops, body.ops, bodyX, 0)

	h := max(-topY+rule*0.5+topExtra, body.height)
	d := max(botY+rule*0.5, body.depth)
	return box{
		width:     barEndX + sz*0.06,
		height:    h,
		depth:     d,
		inkTop:    h,
		inkBottom: d,
		class:     AtomOrd,
		ops:       ops,
	}
}

func delimWidth(kind DelimKind, sz, totalH float32) float32 {
	switch kind {
	case DelimNone:
		return 0
	case DelimEmpty:
		return sz * 0.06
	case DelimPipe:
		return max(sz*0.26, 4.0)
	case DelimDoublePipe:
		return max(sz*0.42, 6.5)
	case DelimLBrace, DelimRBrace:
		return clampF32(sz*0.38+totalH*0.05, sz*0.36, sz*0.72)
	case DelimLAngle, DelimRAngle:
		return clampF32(sz*0.34+totalH*0.05, sz*0.32, sz*0.64)
	case DelimSlash, DelimBackslash:
		return clampF32(sz*0.32+totalH*0.06, sz*0.30, sz*0.65)
	default:
		return clampF32(sz*0.30+totalH*0.04, sz*0.28, sz*0.58)
	}
}

func layoutDelim(d *DelimNode, ctx layoutCtx) box {
	sz := ctx.fontSize()
	axis := ctx.axisHeight()
	stroke := max(sz*0.062, 1.15)

	if d.FixedH > 0 {
		totalH := sz * d.FixedH
		halfH := totalH * 0.5
		topY := -axis - halfH
		w := delimWidth(d.Left, sz, totalH)
		var ops []drawOp
		if d.Left != DelimNone && d.Left != DelimEmpty {
			ops = append(ops, drawOp{
				kind:      opDelim,
				delim:     d.Left,
				x:         0,
				y:         topY,
				w:         w,
				h:         totalH,
				thickness: stroke,
				colorName: ctx.colorName,
			})
		}
		return box{
			width:     w,
			height:    max(-topY, 0),
			depth:     max(topY+totalH, 0),
			inkTop:    max(-topY, 0),
			inkBottom: max(topY+totalH, 0),
			class:     delimAtomClass(d.Left),
			ops:       ops,
		}
	}

	var partBoxes []box
	if len(d.Parts) > 0 {
		partBoxes = make([]box, len(d.Parts))
		for i, pt := range d.Parts {
			partBoxes[i] = layoutNode(pt, ctx)
		}
	} else {
		partBoxes = []box{layoutNode(d.Body, ctx)}
	}

	above := sz * 0.48
	below := sz * 0.48
	for _, pb := range partBoxes {
		above = max(above, pb.height-axis)
		below = max(below, pb.depth+axis)
	}
	halfH := max(above, below) + sz*0.08
	totalH := halfH * 2
	topY := -axis - halfH
	botY := -axis + halfH

	var ops []drawOp
	cursorX := float32(0)

	if d.Left != DelimNone {
		lw := delimWidth(d.Left, sz, totalH)
		if d.Left != DelimEmpty {
			ops = append(ops, drawOp{
				kind:      opDelim,
				delim:     d.Left,
				x:         cursorX,
				y:         topY,
				w:         lw,
				h:         totalH,
				thickness: stroke,
				colorName: ctx.colorName,
			})
		}
		cursorX += lw + sz*0.05
	}

	for i, pb := range partBoxes {
		ops = appendShifted(ops, pb.ops, cursorX, 0)
		cursorX += pb.width
		if i < len(d.Mids) {
			mid := d.Mids[i]
			cursorX += sz * 0.14
			mw := delimWidth(mid, sz, totalH)
			if mid != DelimNone && mid != DelimEmpty {
				ops = append(ops, drawOp{
					kind:      opDelim,
					delim:     mid,
					x:         cursorX,
					y:         topY,
					w:         mw,
					h:         totalH,
					thickness: stroke,
					colorName: ctx.colorName,
				})
			}
			cursorX += mw + sz*0.14
		}
	}

	if d.Right != DelimNone {
		cursorX += sz * 0.05
		rw := delimWidth(d.Right, sz, totalH)
		if d.Right != DelimEmpty {
			ops = append(ops, drawOp{
				kind:      opDelim,
				delim:     d.Right,
				x:         cursorX,
				y:         topY,
				w:         rw,
				h:         totalH,
				thickness: stroke,
				colorName: ctx.colorName,
			})
		}
		cursorX += rw
	}

	h := max(-topY, 0)
	dep := max(botY, 0)
	for _, pb := range partBoxes {
		h = max(h, pb.height)
		dep = max(dep, pb.depth)
	}
	return box{
		width:     cursorX,
		height:    h,
		depth:     dep,
		inkTop:    h,
		inkBottom: dep,
		class:     AtomInner,
		ops:       ops,
	}
}

func delimAtomClass(k DelimKind) AtomClass {
	switch k {
	case DelimLParen, DelimLBracket, DelimLBrace, DelimLAngle, DelimLFloor, DelimLCeil:
		return AtomOpen
	case DelimRParen, DelimRBracket, DelimRBrace, DelimRAngle, DelimRFloor, DelimRCeil:
		return AtomClose
	default:
		return AtomOrd
	}
}

func layoutAccent(a *AccentNode, ctx layoutCtx) box {
	body := layoutNode(a.Body, ctx)
	sz := ctx.fontSize()
	rule := ctx.ruleThickness()
	gap := max(sz*0.12, 1.8)

	switch a.Kind {
	case AccentBoxed:
		pad := max(sz*0.22, 3.0)
		w := body.width + pad*2
		h := body.height + pad
		d := body.depth + pad
		ops := appendShifted(nil, body.ops, pad, 0)
		ops = append(ops, drawOp{
			kind:      opRectBorder,
			x:         0,
			y:         -h,
			w:         w,
			h:         h + d,
			thickness: rule,
			colorName: ctx.colorName,
		})
		return box{
			width:     w,
			height:    h,
			depth:     d,
			inkTop:    h,
			inkBottom: d,
			class:     AtomOrd,
			ops:       ops,
		}

	case AccentCancel:
		ops := appendShifted(nil, body.ops, 0, 0)
		ops = append(ops, drawOp{
			kind:      opLine,
			x:         0,
			y:         body.depth,
			x1:        body.width,
			y1:        -body.height,
			thickness: rule,
			colorName: ctx.colorName,
		})
		return box{
			width:     body.width,
			height:    body.height,
			depth:     body.depth,
			inkTop:    body.inkTop,
			inkBottom: body.inkBottom,
			class:     body.class,
			ops:       ops,
		}

	case AccentUnderline:
		lineY := body.depth + gap + rule*0.5
		ops := appendShifted(nil, body.ops, 0, 0)
		ops = append(ops, drawOp{
			kind:      opLine,
			x:         0,
			y:         lineY,
			x1:        body.width,
			y1:        lineY,
			thickness: rule,
			colorName: ctx.colorName,
		})
		d := lineY + rule
		return box{
			width:     body.width,
			height:    body.height,
			depth:     d,
			inkTop:    body.inkTop,
			inkBottom: d,
			class:     AtomOrd,
			ops:       ops,
		}

	case AccentUnderbrace:
		braceH := max(sz*0.32, 4.5)
		braceY := body.depth + gap
		ops := appendShifted(nil, body.ops, 0, 0)
		ops = append(ops, drawOp{
			kind:      opAccent,
			accent:    AccentUnderbrace,
			x:         0,
			y:         braceY,
			w:         max(body.width, sz*0.6),
			h:         braceH,
			thickness: rule,
			colorName: ctx.colorName,
		})
		d := braceY + braceH + sz*0.04
		return box{
			width:     max(body.width, sz*0.6),
			height:    body.height,
			depth:     d,
			inkTop:    body.inkTop,
			inkBottom: d,
			class:     AtomOp,
			ops:       ops,
		}

	case AccentBar, AccentOverline:
		inset := float32(0)
		if a.Kind == AccentBar {
			inset = min(body.width*0.10, sz*0.10)
		}
		anchorTop := body.inkTop
		if a.Kind == AccentOverline {
			anchorTop = body.height
		}
		lineY := -anchorTop - gap - rule*0.5
		ops := appendShifted(nil, body.ops, 0, 0)
		ops = append(ops, drawOp{
			kind:      opLine,
			x:         inset,
			y:         lineY,
			x1:        max(body.width-inset, inset+sz*0.35),
			y1:        lineY,
			thickness: rule,
			colorName: ctx.colorName,
		})
		h := max(body.height, -lineY+rule)
		return box{
			width:     body.width,
			height:    h,
			depth:     body.depth,
			inkTop:    h,
			inkBottom: body.inkBottom,
			class:     AtomOrd,
			ops:       ops,
		}

	case AccentOverbrace:
		braceH := max(sz*0.32, 4.5)
		braceTop := -body.height - gap - braceH
		w := max(body.width, sz*0.6)
		ops := appendShifted(nil, body.ops, (w-body.width)*0.5, 0)
		ops = append(ops, drawOp{
			kind:      opAccent,
			accent:    AccentOverbrace,
			x:         0,
			y:         braceTop,
			w:         w,
			h:         braceH,
			thickness: rule,
			colorName: ctx.colorName,
		})
		h := max(body.height, -braceTop+sz*0.04)
		return box{
			width:     w,
			height:    h,
			depth:     body.depth,
			inkTop:    h,
			inkBottom: body.inkBottom,
			class:     AtomOp,
			ops:       ops,
		}

	default:
		accH := accentHeight(a.Kind, sz)
		accW := body.width
		if !isWideAccent(a.Kind) {
			accW = min(max(body.width, sz*0.42), sz*0.68)
		} else {
			accW = max(body.width, sz*0.55)
		}
		anchorTop := body.inkTop
		if isWideAccent(a.Kind) {
			anchorTop = body.height
		}
		totalW := max(body.width, accW)
		bodyX := (totalW - body.width) * 0.5
		accX := (totalW - accW) * 0.5
		if body.italic && !isWideAccent(a.Kind) {
			accX += sz * 0.04
		}
		accTop := -anchorTop - gap - accH
		ops := appendShifted(nil, body.ops, bodyX, 0)
		ops = append(ops, drawOp{
			kind:      opAccent,
			accent:    a.Kind,
			x:         accX,
			y:         accTop,
			w:         accW,
			h:         accH,
			thickness: max(rule, 1.05),
			colorName: ctx.colorName,
		})
		h := max(body.height, -accTop+sz*0.04)
		return box{
			width:     totalW,
			height:    h,
			depth:     body.depth,
			inkTop:    h,
			inkBottom: body.inkBottom,
			class:     AtomOrd,
			ops:       ops,
		}
	}
}

func isWideAccent(k AccentKind) bool {
	switch k {
	case AccentWideHat, AccentWideTilde, AccentOverRightArrow, AccentOverLeftArrow, AccentOverBothArrow:
		return true
	default:
		return false
	}
}

func accentHeight(k AccentKind, sz float32) float32 {
	switch k {
	case AccentDot, AccentDDot, AccentDDDot:
		return max(sz*0.16, 2.2)
	case AccentVec, AccentOverRightArrow, AccentOverLeftArrow, AccentOverBothArrow:
		return max(sz*0.24, 3.6)
	default:
		return max(sz*0.22, 3.2)
	}
}

func layoutOverUnder(ou *OverUnderNode, ctx layoutCtx) box {
	base := layoutNode(ou.Base, ctx)
	annCtx := ctx
	annCtx.level = ctx.scriptLevel()

	var overBox box
	var underBox box
	hasOver := ou.Over != nil
	hasUnder := ou.Under != nil
	if hasOver {
		overBox = layoutNode(ou.Over, annCtx)
	}
	if hasUnder {
		underBox = layoutNode(ou.Under, annCtx)
	}
	return layoutStackedLimits(base, overBox, underBox, hasOver, hasUnder, ctx.fontSize())
}

func layoutEnv(env *EnvNode, ctx layoutCtx) box {
	sz := ctx.fontSize()
	cellCtx := ctx
	switch {
	case env.Compact:
		cellCtx.level = levelScript
	case env.Display:
		cellCtx.level = levelDisplay
	default:
		cellCtx.level = levelText
	}
	cellSz := cellCtx.fontSize()
	numRows := len(env.Rows)
	numCols := len(env.ColAligns)
	if numRows == 0 {
		return emptyBox(ctx)
	}

	grid := make([][]box, numRows)
	colW := make([]float32, numCols)
	rowH := make([]float32, numRows)
	rowD := make([]float32, numRows)
	minRowH := cellSz * 0.72
	minRowD := cellSz * 0.26

	for r := 0; r < numRows; r++ {
		rowH[r] = minRowH
		rowD[r] = minRowD
		grid[r] = make([]box, numCols)
		for c := 0; c < len(env.Rows[r]) && c < numCols; c++ {
			cb := layoutNode(env.Rows[r][c], cellCtx)
			grid[r][c] = cb
			if cb.width > colW[c] {
				colW[c] = cb.width
			}
			if cb.height > rowH[r] {
				rowH[r] = cb.height
			}
			if cb.depth > rowD[r] {
				rowD[r] = cb.depth
			}
		}
	}

	altRL := envSpecs[env.Name].altRL
	colX := make([]float32, numCols)
	colGapAfter := make([]float32, numCols)
	totalW := float32(0)
	for c := 0; c < numCols; c++ {
		colX[c] = totalW
		totalW += colW[c]
		if c < numCols-1 {
			gap := sz * 0.85
			switch {
			case env.Compact:
				gap = sz * 0.45
			case env.Name == "cases" || env.Name == "dcases":
				gap = sz * 1.0
			case altRL && c%2 == 0:
				gap = sz * 0.10
			case altRL && c%2 == 1:
				gap = sz * 1.45
			}
			colGapAfter[c] = gap
			totalW += gap
		}
	}

	rowGap := sz * 0.36
	if env.Display || env.Name == "cases" || env.Name == "dcases" {
		rowGap = sz * 0.46
	} else if env.Compact {
		rowGap = sz * 0.22
	}

	totalH := float32(0)
	rowBaseY := make([]float32, numRows)
	rowTopY := make([]float32, numRows)
	for r := 0; r < numRows; r++ {
		rowTopY[r] = totalH
		rowBaseY[r] = totalH + rowH[r]
		totalH += rowH[r] + rowD[r]
		if r < numRows-1 {
			totalH += rowGap
		}
	}

	axis := ctx.axisHeight()
	yShift := -axis - totalH*0.5
	rule := ctx.ruleThickness()

	var bodyOps []drawOp
	for r := 0; r < numRows; r++ {
		if r < len(env.RowRules) && env.RowRules[r] {
			ry := rowTopY[r] - rowGap*0.5 + yShift
			bodyOps = append(bodyOps, drawOp{
				kind:      opLine,
				x:         0,
				y:         ry,
				x1:        totalW,
				y1:        ry,
				thickness: rule,
				colorName: ctx.colorName,
			})
		}
		for c := 0; c < numCols; c++ {
			cb := grid[r][c]
			align := byte('c')
			if c < len(env.ColAligns) {
				align = env.ColAligns[c]
			}
			var ox float32
			switch align {
			case 'l':
				ox = colX[c]
			case 'r':
				ox = colX[c] + (colW[c] - cb.width)
			default:
				ox = colX[c] + (colW[c]-cb.width)*0.5
			}
			bodyOps = appendShifted(bodyOps, cb.ops, ox, rowBaseY[r]+yShift)
		}
	}

	if len(env.ColRules) > 0 {
		for c := 0; c <= numCols && c < len(env.ColRules); c++ {
			if !env.ColRules[c] {
				continue
			}
			var rx float32
			switch {
			case c == 0:
				rx = -sz * 0.15
			case c == numCols:
				rx = totalW + sz*0.15
			default:
				rx = colX[c] - colGapAfter[c-1]*0.5
			}
			bodyOps = append(bodyOps, drawOp{
				kind:      opLine,
				x:         rx,
				y:         yShift,
				x1:        rx,
				y1:        yShift + totalH,
				thickness: rule,
				colorName: ctx.colorName,
			})
		}
	}

	bodyH := max(-yShift, 0)
	bodyD := max(yShift+totalH, 0)
	bodyBox := box{
		width:     totalW,
		height:    bodyH,
		depth:     bodyD,
		inkTop:    bodyH,
		inkBottom: bodyD,
		class:     AtomInner,
		ops:       bodyOps,
	}

	if env.Left == DelimNone && env.Right == DelimNone {
		return bodyBox
	}
	return wrapBoxWithDelims(bodyBox, env.Left, env.Right, ctx)
}

func wrapBoxWithDelims(body box, left, right DelimKind, ctx layoutCtx) box {
	sz := ctx.fontSize()
	axis := ctx.axisHeight()
	stroke := max(sz*0.062, 1.15)
	above := max(body.height-axis, sz*0.48)
	below := max(body.depth+axis, sz*0.48)
	halfH := max(above, below) + sz*0.10
	totalH := halfH * 2
	topY := -axis - halfH
	botY := -axis + halfH

	var ops []drawOp
	cursorX := float32(0)
	if left != DelimNone {
		lw := delimWidth(left, sz, totalH)
		if left != DelimEmpty {
			ops = append(ops, drawOp{
				kind:      opDelim,
				delim:     left,
				x:         cursorX,
				y:         topY,
				w:         lw,
				h:         totalH,
				thickness: stroke,
				colorName: ctx.colorName,
			})
		}
		cursorX += lw + sz*0.10
	}
	ops = appendShifted(ops, body.ops, cursorX, 0)
	cursorX += body.width
	if right != DelimNone {
		cursorX += sz * 0.10
		rw := delimWidth(right, sz, totalH)
		if right != DelimEmpty {
			ops = append(ops, drawOp{
				kind:      opDelim,
				delim:     right,
				x:         cursorX,
				y:         topY,
				w:         rw,
				h:         totalH,
				thickness: stroke,
				colorName: ctx.colorName,
			})
		}
		cursorX += rw
	}
	h := max(-topY, body.height)
	d := max(botY, body.depth)
	return box{
		width:     cursorX,
		height:    h,
		depth:     d,
		inkTop:    h,
		inkBottom: d,
		class:     AtomInner,
		ops:       ops,
	}
}

type textMetrics struct {
	width     float32
	ascent    float32
	descent   float32
	inkTop    float32
	inkBottom float32
}

func makeTextAttr(family string, size float32, bold, italic bool) s.Attr {
	attrs := make([]s.Attr, 0, 4)
	if family != "" {
		attrs = append(attrs, s.Font(family))
	}
	attrs = append(attrs, s.FontSize(size))
	if bold {
		attrs = append(attrs, s.FontWeight(s.Bold))
	} else {
		attrs = append(attrs, s.FontWeight(s.Regular))
	}
	if italic {
		attrs = append(attrs, s.Italic(true))
	}
	return s.Of(attrs...)
}

func measureShapedText(str, family string, size float32, bold, italic bool) textMetrics {
	attr := makeTextAttr(family, size, bold, italic)
	tl := ui.ShapeText(str, attr, 0)
	var w, asc, desc float32
	if tl != nil {
		w = tl.Width
		if len(tl.Lines) > 0 {
			asc = tl.Lines[0].Ascent
			desc = tl.Lines[0].Descent
		} else {
			asc = tl.Height * 0.80
			desc = tl.Height * 0.20
		}
	}
	if w <= 0 && str != "" {
		w = size * 0.55 * float32(utf8.RuneCountInString(str))
	}
	if asc <= 0 {
		asc = size * 0.80
	}
	if desc <= 0 {
		desc = size * 0.22
	}

	inkTop := min(asc, size*0.80)
	if isXHeightOnly(str) {
		inkTop = min(asc, size*0.56)
	}
	inkBot := desc
	if !hasDescender(str) {
		inkBot = min(desc, size*0.08)
	}
	return textMetrics{
		width:     w,
		ascent:    asc,
		descent:   desc,
		inkTop:    inkTop,
		inkBottom: inkBot,
	}
}

func isXHeightOnly(str string) bool {
	if str == "" {
		return false
	}
	for _, r := range str {
		switch r {
		case 'a', 'c', 'e', 'g', 'm', 'n', 'o', 'p', 'q', 'r', 's', 'u', 'v', 'w', 'x', 'y', 'z',
			'α', 'γ', 'ε', 'ϵ', 'η', 'ι', 'κ', 'ϰ', 'μ', 'ν', 'ο', 'π', 'ϖ', 'ρ', 'ϱ', 'σ', 'ς', 'τ', 'υ', 'φ', 'χ', 'ψ', 'ω', 'ı', 'ȷ':
			continue
		default:
			return false
		}
	}
	return true
}

func hasDescender(str string) bool {
	for _, r := range str {
		switch r {
		case 'g', 'j', 'p', 'q', 'y', 'β', 'γ', 'ζ', 'η', 'μ', 'ξ', 'ρ', 'ϱ', 'φ', 'ϕ', 'χ', 'ψ',
			',', ';', '(', ')', '[', ']', '{', '}', '|':
			return true
		}
	}
	return false
}

func appendShifted(dst, src []drawOp, dx, dy float32) []drawOp {
	if len(src) == 0 {
		return dst
	}
	for _, op := range src {
		op.x += dx
		op.y += dy
		if op.kind == opLine || op.kind == opRadical {
			op.x1 += dx
			if op.kind == opLine {
				op.y1 += dy
			}
		}
		dst = append(dst, op)
	}
	return dst
}

func clampF32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
