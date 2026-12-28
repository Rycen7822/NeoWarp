//go:build windows && (amd64 || arm64)

package text

import "slices"

// DirectWrite's wrapping from one line (wrap.go). DirectWrite lays a text out
// again at each width, a text layout of its own with its runs analyzed and
// shaped anew. A plain Latin text wrapped across widths is shaped once into
// one line instead, kept while frames wrap it, and its lines take their
// glyphs from it. A line DirectWrite could break otherwise has the whole text
// laid out by DirectWrite.

// wholeKey is a text of a text format (formatKey), which its hash stands for.
type wholeKey struct {
	format formatKey
	text   uint64
}

// keptWhole is a text shaped into one line, nil when it does not come out
// as one run with a glyph for each rune, kept across frames.
type keptWhole struct {
	text  []rune
	whole *shapedWhole
	used  uint64
}

// keptWholeFrames is how many frames a text stays kept unused: windows take
// turns, so a text wrapping again in each frame of its window may wait for
// the others'.
const keptWholeFrames = 8

// wrapsFromWhole reports whether text of a style and spans, wrapped to width
// in a direction, may be wrapped from its one line.
func wrapsFromWhole(text []rune, style Style, spans []Span, width float32, rtl, wholeWords bool) bool {
	if width <= 0 || len(spans) != 0 || rtl || wholeWords || style.tabStop > 0 ||
		style.LetterSpacing != 0 || style.Features != "" || keepsAnyWords(style.Lang, nil) {
		return false
	}
	if !writesHan(style.Lang) && languageShapes(text, style.Lang) {
		return false
	}
	ok, _ := plainLatinOrCJK(text)
	return ok
}

// wrapWhole wraps text from its one line, or returns nil for DirectWrite to
// wrap it.
func (e *dwrite) wrapWhole(text []rune, style Style, width float32) []shapedLine {
	ok, hasCJK := plainLatinOrCJK(text)
	if !ok {
		return nil
	}
	family, custom := e.family(style.Family)
	format := formatKey{style.Family, family, custom, style.weight(), style.Italic, style.FontSize(), style.Lang}
	fontMap := e.wrapFonts
	if hasCJK {
		fontMap = e.wrapCJKFonts
	}
	f := fontMap[format]
	if f == nil {
		f = &wrapFont{}
		fontMap[format] = f
	}
	if f.disagreed {
		return nil
	}
	key := wholeKey{format, textHash(e.textSeed, text)}
	kept := e.wholes[key]
	// Texts of one hash are rare: one takes the other's place.
	if kept == nil || !slices.Equal(kept.text, text) {
		kept = &keptWhole{text: slices.Clone(text), whole: e.shapeWhole(text, style)}
		e.wholes[key] = kept
	}
	kept.used = e.frame
	w := kept.whole
	if w == nil {
		return nil
	}
	var lines []shapedLine
	if hasCJK {
		lines = e.wrapWholeCJK(text, w, width)
	} else {
		lines = e.wrapWholeLatin(text, w, width)
	}
	if lines == nil {
		return nil
	}
	f.lines++
	if f.checked < wrapCheckedFirst || f.lines%wrapCheckedEvery == 0 {
		shaped := e.shapeText(text, style, nil, width, false, false)
		if !sameLines(lines, shaped) {
			f.disagreed = true
			return shaped
		}
		f.checked++
	}
	return lines
}

func (e *dwrite) emitWholeRuns(runMark int, w *shapedWhole, glyphs []Glyph, base, from, to int) []shapedRun {
	if from >= to {
		return nil
	}
	if w.fonts == nil {
		return e.addRun(runMark, shapedRun{
			font:   w.font,
			start:  from,
			end:    to,
			glyphs: glyphs[from-base : to-base : to-base],
		})
	}
	var runs []shapedRun
	for i := from; i < to; {
		rf := w.fonts[i]
		j := i + 1
		for j < to && w.fonts[j] == rf {
			j++
		}
		runs = e.addRun(runMark, shapedRun{
			font:   rf,
			start:  i,
			end:    j,
			glyphs: glyphs[i-base : j-base : j-base],
		})
		i = j
	}
	return runs
}

func (e *dwrite) wrapWholeLatin(text []rune, w *shapedWhole, width float32) []shapedLine {
	if w.fonts != nil {
		return nil
	}
	n := len(text)
	limit := float64(width) + 1e-3
	var lines []shapedLine
	mark := len(e.shapeScratch.lines)
	for start := 0; start < n; {
		end, pen, plain := start, w.pens[start], true
		last := rune(0)
		for i := start; i < n; {
			word := i
			for i < n && text[i] != ' ' {
				i++
			}
			fits := w.pens[i]-pen <= limit
			plain = plainWord(text[word:i])
			if !fits {
				break
			}
			if i > word {
				last = text[i-1]
			}
			for i < n && text[i] == ' ' {
				i++
			}
			end = i
		}
		if end == start || end < n && (!plain || !breaksAcross(last, text[end])) {
			return nil
		}
		glyphs := e.glyphRoom(end - start)
		for i := start; i < end; i++ {
			glyphs[i-start] = Glyph{Font: w.font, ID: w.ids[i], X: float32(w.pens[i] - pen), Advance: w.advances[i], Cluster: i}
		}
		spaces := end
		for spaces > start && text[spaces-1] == ' ' {
			spaces--
		}
		runMark := len(e.shapeScratch.runs)
		var runs []shapedRun
		if spaces > start {
			runs = e.addRun(runMark, shapedRun{font: w.font, start: start, end: spaces, glyphs: glyphs[: spaces-start : spaces-start]})
		}
		if spaces < end {
			runs = e.addRun(runMark, shapedRun{font: w.font, start: spaces, end: end, glyphs: glyphs[spaces-start:]})
		}
		lines = e.addLine(mark, shapedLine{start: start, end: end, runs: runs})
		start = end
	}
	return lines
}

func nextCJKUnit(text []rune, i int) (end int, ok bool) {
	n := len(text)
	for i < n && isCJKOpeningPunct(text[i]) {
		i++
	}
	if i >= n {
		return n, false
	}
	r := text[i]
	if isCJKIdeograph(r) {
		i++
		for i < n && isCJKClosingPunct(text[i]) {
			i++
		}
		return i, true
	}
	if isCJKClosingPunct(r) {
		return 0, false
	}
	wordStart := i
	for i < n && text[i] != ' ' && !isCJKIdeograph(text[i]) && !isCJKOpeningPunct(text[i]) && !isCJKClosingPunct(text[i]) {
		i++
	}
	if !plainWord(text[wordStart:i]) {
		return 0, false
	}
	for i < n && isCJKClosingPunct(text[i]) {
		i++
	}
	return i, true
}

func (e *dwrite) wrapWholeCJK(text []rune, w *shapedWhole, width float32) []shapedLine {
	n := len(text)
	limit := float64(width) + 1e-3
	var lines []shapedLine
	mark := len(e.shapeScratch.lines)
	for start := 0; start < n; {
		end, pen := start, w.pens[start]
		for i := start; i < n; {
			if text[i] == ' ' {
				for i < n && text[i] == ' ' {
					i++
				}
				end = i
				continue
			}
			unitEnd, ok := nextCJKUnit(text, i)
			if !ok {
				return nil
			}
			if w.pens[unitEnd]-pen > limit {
				break
			}
			i = unitEnd
			for i < n && text[i] == ' ' {
				i++
			}
			end = i
		}
		if end == start {
			return nil
		}
		if end < n && text[end-1] == ' ' && !breaksAcross(text[end-1], text[end]) {
			return nil
		}
		glyphs := e.glyphRoom(end - start)
		for i := start; i < end; i++ {
			glyphs[i-start] = Glyph{Font: w.fontAt(i), ID: w.ids[i], X: float32(w.pens[i] - pen), Advance: w.advances[i], Cluster: i}
		}
		spaces := end
		for spaces > start && text[spaces-1] == ' ' {
			spaces--
		}
		runMark := len(e.shapeScratch.runs)
		var runs []shapedRun
		if spaces > start {
			runs = e.emitWholeRuns(runMark, w, glyphs, start, start, spaces)
		}
		if spaces < end {
			runs = e.emitWholeRuns(runMark, w, glyphs, start, spaces, end)
		}
		lines = e.addLine(mark, shapedLine{start: start, end: end, runs: runs})
		start = end
	}
	return lines
}

// breaksAcross reports whether a line surely breaks at the spaces between a
// word ending with last and one starting with next, both plain, which most
// do. Unicode's line breaking keeps an opening bracket with what follows it
// across spaces, and a quotation mark with an opening bracket after it
// (UAX #14, LB14 and LB15).
func breaksAcross(last, next rune) bool {
	switch last {
	case '(', '[', '{':
		return false
	case '"', '\'':
		return next != '(' && next != '[' && next != '{'
	}
	return true
}

// shapeWhole shapes text into one line, or returns nil if it does not come
// out with one LTR glyph per rune at Y == 0.
func (e *dwrite) shapeWhole(text []rune, style Style) *shapedWhole {
	lines := e.shapeText(text, style, nil, 0, false, false)
	n := len(text)
	if len(lines) != 1 || len(lines[0].runs) == 0 || lines[0].runs[0].font == nil {
		return nil
	}
	firstFont := lines[0].runs[0].font
	multiFont := false
	for _, run := range lines[0].runs[1:] {
		if run.font != firstFont {
			multiFont = true
			break
		}
	}
	w := &shapedWhole{font: firstFont, ids: make([]uint32, n), advances: make([]float32, n), pens: make([]float64, n+1)}
	if multiFont {
		w.fonts = make([]*Font, n)
	}
	i := 0
	for _, run := range lines[0].runs {
		if run.font == nil || run.start != i {
			return nil
		}
		for _, g := range run.glyphs {
			if i == n || g.Cluster != i || g.Y != 0 || g.RTL || g.Font != run.font {
				return nil
			}
			w.ids[i], w.advances[i], w.pens[i] = g.ID, g.Advance, float64(g.X)
			if multiFont {
				w.fonts[i] = g.Font
			}
			i++
		}
		if run.end != i {
			return nil
		}
	}
	if i != n {
		return nil
	}
	w.pens[n] = w.pens[n-1] + float64(w.advances[n-1])
	return w
}

// endFrame lets go of the texts that stopped wrapping again.
func (e *dwrite) endFrame() {
	e.frame++
	for k, t := range e.wholes {
		if e.frame-t.used > keptWholeFrames {
			delete(e.wholes, k)
		}
	}
}

// releaseShaping lets go of all texts kept, as windows go idle.
func (e *dwrite) releaseShaping() {
	clear(e.wholes)
	e.dropScratch()
	e.dropWorkBufs()
	if cap(e.scratch) > 64<<10 {
		e.scratch = nil
	}
	if cap(e.firsts) > 4096 {
		e.firsts = nil
	}
}

// measureWrappedLines counts the lines text wraps into at width from its
// one line, kept by wrapWhole, allocating nothing (heightMeasurer). It
// reports false where shape would not wrap the text from that line, as
// before the font's first wrappings were checked against DirectWrite's.
func (e *dwrite) measureWrappedLines(text []rune, style Style, width float32, rtl, wholeWords bool) (int, *Font, bool) {
	if !wrapsFromWhole(text, style, nil, width, rtl, wholeWords) || mayBeASCII(text, style, nil, rtl) {
		return 0, nil, false
	}
	_, hasCJK := plainLatinOrCJK(text)
	family, custom := e.family(style.Family)
	format := formatKey{style.Family, family, custom, style.weight(), style.Italic, style.FontSize(), style.Lang}
	fontMap := e.wrapFonts
	if hasCJK {
		fontMap = e.wrapCJKFonts
	}
	f := fontMap[format]
	if f == nil || f.disagreed || f.checked < wrapCheckedFirst {
		return 0, nil, false
	}
	kept := e.wholes[wholeKey{format, textHash(e.textSeed, text)}]
	if kept == nil || kept.whole == nil || !slices.Equal(kept.text, text) {
		return 0, nil, false
	}
	kept.used = e.frame
	w := kept.whole
	n := len(text)
	limit := float64(width) + 1e-3
	lines := 0
	if hasCJK {
		for start := 0; start < n; {
			end, pen := start, w.pens[start]
			for i := start; i < n; {
				if text[i] == ' ' {
					for i < n && text[i] == ' ' {
						i++
					}
					end = i
					continue
				}
				unitEnd, ok := nextCJKUnit(text, i)
				if !ok {
					return 0, nil, false
				}
				if w.pens[unitEnd]-pen > limit {
					break
				}
				i = unitEnd
				for i < n && text[i] == ' ' {
					i++
				}
				end = i
			}
			if end == start {
				return 0, nil, false
			}
			if end < n && text[end-1] == ' ' && !breaksAcross(text[end-1], text[end]) {
				return 0, nil, false
			}
			lines++
			start = end
		}
		return lines, w.font, true
	}
	if w.fonts != nil {
		return 0, nil, false
	}
	for start := 0; start < n; {
		end, pen, plain := start, w.pens[start], true
		last := rune(0)
		for i := start; i < n; {
			word := i
			for i < n && text[i] != ' ' {
				i++
			}
			fits := w.pens[i]-pen <= limit
			plain = plainWord(text[word:i])
			if !fits {
				break
			}
			if i > word {
				last = text[i-1]
			}
			for i < n && text[i] == ' ' {
				i++
			}
			end = i
		}
		if end == start || end < n && (!plain || !breaksAcross(last, text[end])) {
			return 0, nil, false
		}
		lines++
		start = end
	}
	return lines, w.font, true
}
