package pdf

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Metadata holds bounded PDF document metadata extracted safely without a WebView.
type Metadata struct {
	Version    string `json:"version"`
	TotalPages int    `json:"total_pages"`
	Title      string `json:"title,omitempty"`
	Author     string `json:"author,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Creator    string `json:"creator,omitempty"`
	Producer   string `json:"producer,omitempty"`
	Encrypted  bool   `json:"encrypted,omitempty"`
	ByteSize   int64  `json:"byte_size"`
	SHA256     string `json:"sha256"`
}

// Inspection holds bounded metadata and extracted text streams for a PDF.
type Inspection struct {
	Path      string
	Metadata  Metadata
	PageTexts []string
}

var (
	rePageLeaf   = regexp.MustCompile(`/Type\s*/Page(?:\b|[^sA-Za-z0-9])`)
	rePagesDict  = regexp.MustCompile(`/Type\s*/Pages\b[^>]{0,512}/Count\s+(\d+)|/Count\s+(\d+)[^>]{0,512}/Type\s*/Pages\b`)
	reEncryptKey = regexp.MustCompile(`/Encrypt\s+\d+\s+\d+\s+R|/Encrypt\s*<<`)
)

// InspectBytes validates a PDF payload and extracts bounded metadata, page
// count, and plain-text page excerpts with zip-bomb decompression protection.
func InspectBytes(
	ctx context.Context,
	displayPath string,
	data []byte,
	digest string,
	limits Limits,
) (*Inspection, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	lim := resolveLimits(limits)
	if int64(len(data)) > lim.MaxFileBytes {
		return nil, fmt.Errorf("%w: %d > %d", ErrFileTooLarge, len(data), lim.MaxFileBytes)
	}
	ver, err := ValidatePDFHeader(data)
	if err != nil {
		return nil, err
	}

	pageCount := extractPageCount(data, lim.MaxPagesScanned)
	encrypted := reEncryptKey.Match(data)

	meta := Metadata{
		Version:    ver,
		TotalPages: pageCount,
		Title:      extractInfoString(data, "/Title"),
		Author:     extractInfoString(data, "/Author"),
		Subject:    extractInfoString(data, "/Subject"),
		Creator:    extractInfoString(data, "/Creator"),
		Producer:   extractInfoString(data, "/Producer"),
		Encrypted:  encrypted,
		ByteSize:   int64(len(data)),
		SHA256:     digest,
	}

	var pageTexts []string
	if !encrypted {
		pageTexts, err = extractStreamTexts(ctx, data, lim)
		if err != nil {
			return nil, err
		}
	}

	if meta.TotalPages == 0 && len(pageTexts) > 0 {
		meta.TotalPages = len(pageTexts)
	}

	return &Inspection{
		Path:      displayPath,
		Metadata:  meta,
		PageTexts: pageTexts,
	}, nil
}

func extractPageCount(data []byte, maxPages int) int {
	// Prefer explicit /Type /Pages /Count N when present; take maximum root count.
	bestCount := 0
	for _, match := range rePagesDict.FindAllSubmatch(data, 128) {
		for i := 1; i < len(match); i++ {
			if len(match[i]) == 0 {
				continue
			}
			if n, err := strconv.Atoi(string(match[i])); err == nil && n > bestCount {
				bestCount = n
			}
		}
	}
	if bestCount > 0 {
		if bestCount > maxPages {
			return maxPages
		}
		return bestCount
	}

	// Fallback: count leaf /Type /Page objects up to maxPages.
	leaves := len(rePageLeaf.FindAllIndex(data, maxPages))
	return leaves
}

func extractInfoString(data []byte, key string) string {
	idx := bytes.Index(data, []byte(key))
	if idx < 0 {
		return ""
	}
	rest := bytes.TrimLeft(data[idx+len(key):], " \t\r\n")
	if len(rest) == 0 {
		return ""
	}
	switch rest[0] {
	case '(':
		val, _ := readPDFLiteralString(rest, DefaultMaxMetadataValueRunes*4)
		return truncateRunes(sanitizeText(val), DefaultMaxMetadataValueRunes)
	case '<':
		if len(rest) >= 2 && rest[1] == '<' {
			return ""
		}
		val, _ := readPDFHexString(rest, DefaultMaxMetadataValueRunes*8)
		return truncateRunes(sanitizeText(val), DefaultMaxMetadataValueRunes)
	default:
		return ""
	}
}

func extractStreamTexts(ctx context.Context, data []byte, lim Limits) ([]string, error) {
	var pages []string
	var totalDecoded int64
	var totalExcerptBytes int

	cursor := 0
	for cursor < len(data) && len(pages) < lim.MaxPagesScanned {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		streamPos := bytes.Index(data[cursor:], []byte("stream"))
		if streamPos < 0 {
			break
		}
		absStream := cursor + streamPos
		// Verify "stream" is preceded by dictionary or whitespace, not "endstream".
		if absStream >= 3 && bytes.Equal(data[absStream-3:absStream], []byte("end")) {
			cursor = absStream + 6
			continue
		}

		headerStart := max(0, absStream-256)
		dictWindow := data[headerStart:absStream]
		isFlate := bytes.Contains(dictWindow, []byte("/FlateDecode"))

		bodyStart := absStream + 6
		if bodyStart < len(data) && data[bodyStart] == '\r' {
			bodyStart++
		}
		if bodyStart < len(data) && data[bodyStart] == '\n' {
			bodyStart++
		}
		endRel := bytes.Index(data[bodyStart:], []byte("endstream"))
		if endRel < 0 {
			break
		}
		rawStream := bytes.TrimRight(data[bodyStart:bodyStart+endRel], "\r\n")
		cursor = bodyStart + endRel + len("endstream")

		var content []byte
		if isFlate {
			remainingBudget := lim.MaxTotalDecodeBytes - totalDecoded
			if remainingBudget <= 0 {
				break
			}
			capBytes := min(lim.MaxStreamDecodeBytes, remainingBudget)
			decoded, err := inflateBounded(rawStream, capBytes)
			if err != nil {
				continue
			}
			totalDecoded += int64(len(decoded))
			content = decoded
		} else {
			if int64(len(rawStream)) > lim.MaxStreamDecodeBytes {
				content = rawStream[:lim.MaxStreamDecodeBytes]
			} else {
				content = rawStream
			}
		}

		extracted := extractTextOperators(content, lim.MaxExcerptBytes-totalExcerptBytes)
		if extracted != "" {
			pages = append(pages, extracted)
			totalExcerptBytes += len(extracted)
			if totalExcerptBytes >= lim.MaxExcerptBytes {
				break
			}
		}
	}
	return pages, nil
}

func inflateBounded(compressed []byte, maxOut int64) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer zr.Close()

	out, err := io.ReadAll(io.LimitReader(zr, maxOut+1))
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > maxOut {
		return nil, fmt.Errorf("pdf: decompressed stream exceeds %d bytes", maxOut)
	}
	return out, nil
}

// extractTextOperators parses literal strings inside BT...ET text blocks.
func extractTextOperators(content []byte, maxBytes int) string {
	if maxBytes <= 0 || !bytes.Contains(content, []byte("BT")) {
		return ""
	}
	var out strings.Builder
	i := 0
	inText := false
	for i < len(content) && out.Len() < maxBytes {
		if !inText {
			bt := bytes.Index(content[i:], []byte("BT"))
			if bt < 0 {
				break
			}
			i += bt + 2
			inText = true
			continue
		}
		if i+2 <= len(content) && content[i] == 'E' && content[i+1] == 'T' &&
			(i == 0 || isPDFDelimOrSpace(content[i-1])) &&
			(i+2 == len(content) || isPDFDelimOrSpace(content[i+2])) {
			inText = false
			i += 2
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			continue
		}
		switch content[i] {
		case '(':
			s, consumed := readPDFLiteralString(content[i:], maxBytes-out.Len())
			if s != "" {
				out.WriteString(sanitizeText(s))
			}
			i += max(consumed, 1)
		case '<':
			if i+1 < len(content) && content[i+1] == '<' {
				i += 2
				continue
			}
			s, consumed := readPDFHexString(content[i:], (maxBytes-out.Len())*2)
			if s != "" {
				out.WriteString(sanitizeText(s))
			}
			i += max(consumed, 1)
		default:
			i++
		}
	}
	res := strings.TrimSpace(out.String())
	return truncateUTF8Bytes(res, maxBytes)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func readPDFLiteralString(src []byte, maxBytes int) (string, int) {
	if len(src) == 0 || src[0] != '(' {
		return "", 0
	}
	var buf bytes.Buffer
	depth := 0
	i := 0
	for i < len(src) {
		ch := src[i]
		if ch == '\\' && i+1 < len(src) {
			i++
			esc := src[i]
			switch esc {
			case 'n':
				buf.WriteByte('\n')
			case 'r':
				buf.WriteByte('\r')
			case 't':
				buf.WriteByte('\t')
			case '(', ')', '\\':
				buf.WriteByte(esc)
			default:
				buf.WriteByte(esc)
			}
			i++
			if buf.Len() >= maxBytes {
				break
			}
			continue
		}
		if ch == '(' {
			if depth > 0 {
				buf.WriteByte(ch)
			}
			depth++
			i++
			continue
		}
		if ch == ')' {
			depth--
			i++
			if depth == 0 {
				break
			}
			buf.WriteByte(ch)
			continue
		}
		buf.WriteByte(ch)
		i++
		if buf.Len() >= maxBytes {
			// Finish any in-progress multi-byte UTF-8 rune (at most 3 continuation bytes)
			// so decodePDFBytes does not misclassify valid UTF-8 as Latin-1.
			for cont := 0; cont < 3 && i < len(src) && (src[i]&0xC0) == 0x80; cont++ {
				buf.WriteByte(src[i])
				i++
			}
			break
		}
	}
	return decodePDFBytes(buf.Bytes()), i
}

func readPDFHexString(src []byte, maxHexLen int) (string, int) {
	if len(src) == 0 || src[0] != '<' {
		return "", 0
	}
	end := bytes.IndexByte(src[1:], '>')
	if end < 0 {
		return "", 1
	}
	rawHex := make([]byte, 0, min(end, maxHexLen))
	for _, b := range src[1 : 1+end] {
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		rawHex = append(rawHex, b)
		if len(rawHex) >= maxHexLen {
			break
		}
	}
	if len(rawHex)%2 == 1 {
		rawHex = append(rawHex, '0')
	}
	decoded, err := hex.DecodeString(string(rawHex))
	if err != nil {
		return "", end + 2
	}
	return decodePDFBytes(decoded), end + 2
}

func decodePDFBytes(b []byte) string {
	// Handle UTF-16BE BOM (FE FF).
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		pairs := b[2:]
		u16 := make([]uint16, 0, len(pairs)/2)
		for i := 0; i+1 < len(pairs); i += 2 {
			u16 = append(u16, uint16(pairs[i])<<8|uint16(pairs[i+1]))
		}
		return string(utf16.Decode(u16))
	}
	if utf8.Valid(b) {
		return string(b)
	}
	// Fallback Latin-1 mapping.
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

func sanitizeText(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r >= 0x20 {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var sb strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		sb.WriteRune(r)
		count++
	}
	return sb.String()
}

func isPDFDelimOrSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '\f', 0, '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}
