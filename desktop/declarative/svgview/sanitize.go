package svgview

import (
	"bytes"
	"container/list"
	"encoding/xml"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"io"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
)

const (
	MaxSVGBytes       = 256 * 1024
	MaxLightboxSidePX = 2048

	maxPreparedSVGCacheEntries = 32
	maxPreparedSVGCacheBytes   = 2 << 20

	svgNamespace   = "http://www.w3.org/2000/svg"
	xlinkNamespace = "http://www.w3.org/1999/xlink"
	xmlNamespace   = "http://www.w3.org/XML/1998/namespace"
)

var (
	ErrEmptySVG       = errors.New("svgview: empty svg")
	ErrOversizeSVG    = errors.New("svgview: svg exceeds max byte budget")
	ErrInvalidSVGRoot = errors.New("svgview: root element must be <svg>")
	ErrMalformedSVG   = errors.New("svgview: malformed svg xml")
)

type SanitizeResult struct {
	Sanitized string
	Stripped  []string
}

type PreparedSVG struct {
	Raw         string
	Sanitized   string
	Doc         *ui.SVG
	Width       float32
	Height      float32
	Stripped    []string
	Unsupported []string
	Warnings    []string
	ParseErr    error
}

var blockedElements = map[string]bool{
	"script":        true,
	"iframe":        true,
	"object":        true,
	"embed":         true,
	"foreignobject": true,
	"image":         true,
	"audio":         true,
	"video":         true,
	"set":           true,
	"applet":        true,
	"link":          true,
	"meta":          true,
	"base":          true,
	"form":          true,
	"input":         true,
	"button":        true,
	"textarea":      true,
	"select":        true,
	"handler":       true,
	"listener":      true,
	"discard":       true,
	"mpath":         true,
}

var referenceAttrs = map[string]bool{
	"href":       true,
	"src":        true,
	"action":     true,
	"formaction": true,
	"poster":     true,
	"data":       true,
}

type cleanAttr struct {
	name  string
	value string
}

// SanitizeSVG validates MaxSVGBytes and <svg> root, strips active/external elements, on* attrs,
// and non-fragment URLs while preserving internal #id refs, and injects xmlns if missing.
func SanitizeSVG(raw string) (SanitizeResult, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))
	if trimmed == "" {
		return SanitizeResult{}, ErrEmptySVG
	}
	if len(raw) > MaxSVGBytes {
		return SanitizeResult{}, fmt.Errorf("%w (%d > %d)", ErrOversizeSVG, len(raw), MaxSVGBytes)
	}

	dec := xml.NewDecoder(strings.NewReader(trimmed))
	dec.Strict = true
	dec.Entity = xml.HTMLEntity

	var stripped []string
	var strippedSeen map[string]struct{}
	recordStripped := func(item string) {
		if item == "" {
			return
		}
		if strippedSeen == nil {
			strippedSeen = make(map[string]struct{}, 4)
		}
		if _, ok := strippedSeen[item]; ok {
			return
		}
		strippedSeen[item] = struct{}{}
		stripped = append(stripped, item)
	}

	var rootAttrs []cleanAttr
	var body bytes.Buffer
	body.Grow(len(trimmed))
	var stack []string
	seenRoot := false
	rootClosed := false
	usedXlink := false
	skipDepth := 0

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return SanitizeResult{}, fmt.Errorf("%w: %v", ErrMalformedSVG, err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			local := t.Name.Local
			lower := strings.ToLower(local)
			if skipDepth > 0 {
				skipDepth++
				continue
			}
			if !seenRoot {
				if lower != "svg" || !isAllowedElementSpace(t.Name.Space) {
					return SanitizeResult{}, ErrInvalidSVGRoot
				}
				seenRoot = true
				attrs, hasXlink := sanitizeAttrs(t.Attr, true, recordStripped)
				rootAttrs = attrs
				if hasXlink {
					usedXlink = true
				}
				stack = append(stack, "svg")
				continue
			}
			if rootClosed {
				return SanitizeResult{}, ErrMalformedSVG
			}
			if !isAllowedElementSpace(t.Name.Space) || isBlockedElement(lower) {
				recordStripped("<" + local + ">")
				skipDepth = 1
				continue
			}
			attrs, hasXlink := sanitizeAttrs(t.Attr, false, recordStripped)
			if hasXlink {
				usedXlink = true
			}
			body.WriteByte('<')
			body.WriteString(local)
			writeAttrs(&body, attrs)
			body.WriteByte('>')
			stack = append(stack, local)

		case xml.EndElement:
			if skipDepth > 0 {
				skipDepth--
				continue
			}
			if len(stack) == 0 {
				return SanitizeResult{}, ErrMalformedSVG
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				rootClosed = true
			} else {
				body.WriteString("</")
				body.WriteString(top)
				body.WriteByte('>')
			}

		case xml.CharData:
			if skipDepth > 0 {
				continue
			}
			if !seenRoot {
				if strings.TrimSpace(string(t)) != "" {
					return SanitizeResult{}, ErrInvalidSVGRoot
				}
				continue
			}
			if rootClosed {
				if strings.TrimSpace(string(t)) != "" {
					return SanitizeResult{}, ErrMalformedSVG
				}
				continue
			}
			text := string(t)
			if len(stack) > 0 && strings.EqualFold(stack[len(stack)-1], "style") {
				text = sanitizeCSS(text, recordStripped)
			}
			_ = xml.EscapeText(&body, []byte(text))

		case xml.Directive:
			if len(t) > 0 {
				recordStripped("<!directive>")
			}
		}
	}

	if !seenRoot || !rootClosed || len(stack) != 0 || skipDepth != 0 {
		return SanitizeResult{}, ErrMalformedSVG
	}

	var out bytes.Buffer
	out.Grow(body.Len() + 128)
	out.WriteString(`<svg xmlns="`)
	out.WriteString(svgNamespace)
	out.WriteByte('"')
	if usedXlink {
		out.WriteString(` xmlns:xlink="`)
		out.WriteString(xlinkNamespace)
		out.WriteByte('"')
	}
	writeAttrs(&out, rootAttrs)
	out.WriteByte('>')
	out.Write(body.Bytes())
	out.WriteString("</svg>")

	return SanitizeResult{
		Sanitized: out.String(),
		Stripped:  stripped,
	}, nil
}

type preparedSVGCacheEntry struct {
	key   string
	prep  PreparedSVG
	bytes int
}

var (
	preparedSVGCacheMu    sync.Mutex
	preparedSVGCacheOrder = list.New()
	preparedSVGCacheMap   = make(map[string]*list.Element, maxPreparedSVGCacheEntries)
	preparedSVGCacheBytes int
)

func clonePreparedSVG(p PreparedSVG) PreparedSVG {
	if len(p.Stripped) > 0 {
		p.Stripped = slices.Clone(p.Stripped)
	}
	if len(p.Unsupported) > 0 {
		p.Unsupported = slices.Clone(p.Unsupported)
	}
	if len(p.Warnings) > 0 {
		p.Warnings = slices.Clone(p.Warnings)
	}
	return p
}

func lookupPreparedSVGCache(raw string) (PreparedSVG, bool) {
	if len(raw) == 0 || len(raw) > MaxSVGBytes {
		return PreparedSVG{}, false
	}
	preparedSVGCacheMu.Lock()
	defer preparedSVGCacheMu.Unlock()
	elem, ok := preparedSVGCacheMap[raw]
	if !ok {
		return PreparedSVG{}, false
	}
	preparedSVGCacheOrder.MoveToFront(elem)
	return clonePreparedSVG(elem.Value.(*preparedSVGCacheEntry).prep), true
}

func storePreparedSVGCache(raw string, prep PreparedSVG) {
	if len(raw) == 0 || len(raw) > MaxSVGBytes || prep.ParseErr != nil || prep.Doc == nil {
		return
	}
	entryBytes := len(raw) + len(prep.Sanitized)
	if entryBytes > maxPreparedSVGCacheBytes {
		return
	}
	stored := clonePreparedSVG(prep)
	preparedSVGCacheMu.Lock()
	defer preparedSVGCacheMu.Unlock()
	if elem, ok := preparedSVGCacheMap[raw]; ok {
		ent := elem.Value.(*preparedSVGCacheEntry)
		preparedSVGCacheBytes -= ent.bytes
		ent.prep = stored
		ent.bytes = entryBytes
		preparedSVGCacheBytes += entryBytes
		preparedSVGCacheOrder.MoveToFront(elem)
	} else {
		elem := preparedSVGCacheOrder.PushFront(&preparedSVGCacheEntry{
			key:   raw,
			prep:  stored,
			bytes: entryBytes,
		})
		preparedSVGCacheMap[raw] = elem
		preparedSVGCacheBytes += entryBytes
	}
	for preparedSVGCacheOrder.Len() > maxPreparedSVGCacheEntries || preparedSVGCacheBytes > maxPreparedSVGCacheBytes {
		back := preparedSVGCacheOrder.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*preparedSVGCacheEntry)
		preparedSVGCacheOrder.Remove(back)
		delete(preparedSVGCacheMap, ent.key)
		preparedSVGCacheBytes -= ent.bytes
	}
}

func ParseAndPrepare(raw string) PreparedSVG {
	if cached, ok := lookupPreparedSVGCache(raw); ok {
		return cached
	}
	prep := PreparedSVG{Raw: raw}
	res, err := SanitizeSVG(raw)
	if err != nil {
		prep.ParseErr = err
		return prep
	}
	prep.Sanitized = res.Sanitized
	prep.Stripped = res.Stripped

	doc, err := ui.ParseSVG([]byte(res.Sanitized))
	if err != nil {
		prep.ParseErr = err
		prep.Warnings = mergeDiagnostics(res.Stripped, nil)
		return prep
	}
	w, h := doc.Size()
	unsup := doc.Unsupported()
	prep.Doc = doc
	prep.Width = w
	prep.Height = h
	prep.Unsupported = unsup
	prep.Warnings = mergeDiagnostics(res.Stripped, unsup)
	storePreparedSVGCache(raw, prep)
	return prep
}

// RenderPNGForLightbox rasterizes doc at 2x natural size clamped to MaxLightboxSidePX per side.
func RenderPNGForLightbox(doc *ui.SVG, fg color.Color) ([]byte, float32, float32) {
	if doc == nil {
		return nil, 0, 0
	}
	w, h := doc.Size()
	if w <= 0 {
		w = 320
	}
	if h <= 0 {
		h = 200
	}

	rw := float64(w) * 2.0
	rh := float64(h) * 2.0
	maxSide := math.Max(rw, rh)
	if maxSide > float64(MaxLightboxSidePX) {
		scale := float64(MaxLightboxSidePX) / maxSide
		rw *= scale
		rh *= scale
	}

	pw := min(max(int(math.Round(rw)), 1), MaxLightboxSidePX)
	ph := min(max(int(math.Round(rh)), 1), MaxLightboxSidePX)

	img := doc.Image(pw, ph, fg)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, 0, 0
	}
	return buf.Bytes(), float32(pw), float32(ph)
}

func isAllowedElementSpace(space string) bool {
	return space == "" || space == svgNamespace
}

func isBlockedElement(lowerLocal string) bool {
	if blockedElements[lowerLocal] {
		return true
	}
	return strings.HasPrefix(lowerLocal, "animate")
}

func sanitizeAttrs(
	attrs []xml.Attr,
	isRoot bool,
	record func(string),
) ([]cleanAttr, bool) {
	out := make([]cleanAttr, 0, len(attrs))
	usedXlink := false
	seen := make(map[string]struct{}, len(attrs))

	for _, a := range attrs {
		local := a.Name.Local
		lower := strings.ToLower(local)
		space := a.Name.Space

		if lower == "xmlns" && space == "" {
			continue
		}
		if space == "xmlns" {
			if strings.EqualFold(local, "xlink") && strings.TrimSpace(a.Value) == xlinkNamespace && isRoot {
				usedXlink = true
			}
			continue
		}

		displayName := local
		switch space {
		case "":
		case svgNamespace:
		case xlinkNamespace, "xlink":
			displayName = "xlink:" + local
		case xmlNamespace, "xml":
			if lower != "space" && lower != "lang" {
				continue
			}
			displayName = "xml:" + local
		default:
			continue
		}

		if strings.HasPrefix(lower, "on") {
			record("attr:" + displayName)
			continue
		}

		if referenceAttrs[lower] {
			if !isSafeFragmentRef(a.Value) {
				record("attr:" + displayName)
				continue
			}
			if strings.HasPrefix(displayName, "xlink:") {
				usedXlink = true
			}
		} else if lower == "style" {
			cleaned := sanitizeCSS(a.Value, record)
			if strings.TrimSpace(cleaned) == "" {
				continue
			}
			a.Value = cleaned
		} else {
			if !isSafeAttributeValue(a.Value) {
				record("attr:" + displayName)
				continue
			}
			if strings.HasPrefix(displayName, "xlink:") {
				usedXlink = true
			}
		}

		if _, dup := seen[displayName]; dup {
			continue
		}
		seen[displayName] = struct{}{}
		out = append(out, cleanAttr{name: displayName, value: a.Value})
	}
	return out, usedXlink
}

func writeAttrs(buf *bytes.Buffer, attrs []cleanAttr) {
	for _, a := range attrs {
		buf.WriteByte(' ')
		buf.WriteString(a.name)
		buf.WriteString(`="`)
		_ = xml.EscapeText(buf, []byte(a.value))
		buf.WriteByte('"')
	}
}

func normalizeURLCandidate(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r <= 0x1f || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	s := strings.TrimSpace(b.String())
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

func isSafeFragmentRef(raw string) bool {
	v := normalizeURLCandidate(raw)
	if len(v) < 2 || v[0] != '#' {
		return false
	}
	if strings.ContainsAny(v, " \t\r\n:") {
		return false
	}
	return true
}

func containsUnsafeScheme(raw string) bool {
	cleaned := strings.ToLower(stripControlAndSpace(raw))
	for _, bad := range []string{
		"javascript:",
		"vbscript:",
		"data:text/html",
		"data:image/svg+xml",
		"http://",
		"https://",
		"file://",
	} {
		if strings.Contains(cleaned, bad) {
			return true
		}
	}
	return false
}

func stripControlAndSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isSafeAttributeValue(val string) bool {
	if containsUnsafeScheme(val) {
		return false
	}
	return allCSSURLsSafe(val)
}

func allCSSURLsSafe(val string) bool {
	lower := strings.ToLower(val)
	idx := 0
	for idx < len(lower) {
		pos := strings.Index(lower[idx:], "url")
		if pos < 0 {
			return true
		}
		start := idx + pos
		if start > 0 && isCSSIdentChar(lower[start-1]) {
			idx = start + 3
			continue
		}
		j := start + 3
		for j < len(val) && isSpaceByte(val[j]) {
			j++
		}
		if j >= len(val) || val[j] != '(' {
			idx = start + 3
			continue
		}
		end := findClosingParen(val, j)
		if end < 0 {
			return false
		}
		target := val[j+1 : end]
		if !isSafeFragmentRef(target) {
			return false
		}
		idx = end + 1
	}
	return true
}

func sanitizeCSS(css string, record func(string)) string {
	noComments := stripCSSComments(css)
	noImports := stripCSSImports(noComments, record)
	cleanURLs := rewriteCSSURLs(noImports, record)
	return stripUnsafeCSSFragments(cleanURLs, record)
}

func stripCSSComments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+1 < len(s) && s[i] == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				break
			}
			i = i + 2 + end + 2
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func stripCSSImports(s string, record func(string)) string {
	var b strings.Builder
	b.Grow(len(s))
	lower := strings.ToLower(s)
	for i := 0; i < len(s); {
		pos := strings.Index(lower[i:], "@import")
		if pos < 0 {
			b.WriteString(s[i:])
			break
		}
		start := i + pos
		b.WriteString(s[i:start])
		record("css:@import")
		semi := strings.IndexByte(s[start:], ';')
		nl := strings.IndexByte(s[start:], '\n')
		end := len(s)
		if semi >= 0 {
			end = start + semi + 1
		} else if nl >= 0 {
			end = start + nl + 1
		}
		i = end
	}
	return b.String()
}

func rewriteCSSURLs(s string, record func(string)) string {
	var b strings.Builder
	b.Grow(len(s))
	lower := strings.ToLower(s)
	i := 0
	for i < len(s) {
		pos := strings.Index(lower[i:], "url")
		if pos < 0 {
			b.WriteString(s[i:])
			break
		}
		start := i + pos
		if start > 0 && isCSSIdentChar(lower[start-1]) {
			b.WriteString(s[i : start+3])
			i = start + 3
			continue
		}
		j := start + 3
		for j < len(s) && isSpaceByte(s[j]) {
			j++
		}
		if j >= len(s) || s[j] != '(' {
			b.WriteString(s[i : start+3])
			i = start + 3
			continue
		}
		b.WriteString(s[i:start])
		end := findClosingParen(s, j)
		if end < 0 {
			record("css:url")
			b.WriteString("none")
			break
		}
		target := s[j+1 : end]
		if isSafeFragmentRef(target) {
			b.WriteString("url(")
			b.WriteString(normalizeURLCandidate(target))
			b.WriteByte(')')
		} else {
			record("css:url")
			b.WriteString("none")
		}
		i = end + 1
	}
	return b.String()
}

func stripUnsafeCSSFragments(s string, record func(string)) string {
	parts := strings.Split(s, ";")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if !isUnsafeCSSChunk(part) {
			kept = append(kept, part)
			continue
		}
		record("css:unsafe")
		openIdx := strings.LastIndexByte(part, '{')
		closeIdx := strings.IndexByte(part, '}')
		var preserved strings.Builder
		if openIdx >= 0 {
			preserved.WriteString(part[:openIdx+1])
		}
		if closeIdx >= 0 && closeIdx > openIdx {
			preserved.WriteString(part[closeIdx:])
		}
		if preserved.Len() > 0 {
			kept = append(kept, preserved.String())
		}
	}
	return strings.Join(kept, ";")
}

func isUnsafeCSSChunk(chunk string) bool {
	if containsUnsafeScheme(chunk) {
		return true
	}
	compact := strings.ToLower(stripControlAndSpace(chunk))
	for _, bad := range []string{"expression(", "-moz-binding", "behavior:"} {
		if strings.Contains(compact, bad) {
			return true
		}
	}
	return false
}

func findClosingParen(s string, openIdx int) int {
	var quote byte
	for i := openIdx + 1; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == ')' {
			return i
		}
	}
	return -1
}

func isCSSIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\f'
}

func mergeDiagnostics(stripped, unsupported []string) []string {
	if len(stripped) == 0 && len(unsupported) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(stripped)+len(unsupported))
	out := make([]string, 0, len(stripped)+len(unsupported))
	for _, item := range stripped {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	for _, item := range unsupported {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	slices.Sort(out)
	return out
}
