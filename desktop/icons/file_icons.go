package icons

import (
	"bytes"
	"embed"
	"encoding/json"
	"math"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:embed symbols/symbol-icon-theme.json symbols/icons/files/*.svg symbols/icons/folders/*.svg
var symbolsFS embed.FS

const (
	maxSymbolSVGCache  = 96
	idleSymbolSVGCache = 24
)

type symbolThemeDoc struct {
	IconDefinitions map[string]struct {
		IconPath string `json:"iconPath"`
	} `json:"iconDefinitions"`
	FileExtensions      map[string]string `json:"fileExtensions"`
	FileNames           map[string]string `json:"fileNames"`
	FolderNames         map[string]string `json:"folderNames"`
	FolderNamesExpanded map[string]string `json:"folderNamesExpanded"`
	File                string            `json:"file"`
	Folder              string            `json:"folder"`
	FolderExpanded      string            `json:"folderExpanded"`
}

type symbolThemeIndex struct {
	defs                map[string]string
	fileExtensions      map[string]string
	fileNames           map[string]string
	folderNames         map[string]string
	folderNamesExpanded map[string]string
	defaultFile         string
	defaultFolder       string
	defaultFolderOpen   string
}

type symbolSVGEntry struct {
	svg       *ui.SVG
	lastTouch atomic.Uint64
}

var (
	symbolThemeOnce sync.Once
	symbolTheme     *symbolThemeIndex

	symbolSVGMu    sync.RWMutex
	symbolSVGClock atomic.Uint64
	symbolSVGs     = make(map[string]*symbolSVGEntry, maxSymbolSVGCache)
)

func trimLowerFast(s string) string {
	trimmed := strings.TrimSpace(s)
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'A' && c <= 'Z') || c >= 0x80 {
			return strings.ToLower(trimmed)
		}
	}
	return trimmed
}

func loadSymbolTheme() *symbolThemeIndex {
	symbolThemeOnce.Do(func() {
		idx := &symbolThemeIndex{
			defaultFile:       "document",
			defaultFolder:     "folder",
			defaultFolderOpen: "folder",
		}
		raw, err := symbolsFS.ReadFile("symbols/symbol-icon-theme.json")
		if err != nil {
			symbolTheme = idx
			return
		}
		var doc symbolThemeDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			symbolTheme = idx
			return
		}
		idx.defs = make(map[string]string, len(doc.IconDefinitions))
		idx.fileExtensions = make(map[string]string, len(doc.FileExtensions))
		idx.fileNames = make(map[string]string, len(doc.FileNames))
		idx.folderNames = make(map[string]string, len(doc.FolderNames))
		idx.folderNamesExpanded = make(map[string]string, len(doc.FolderNamesExpanded))
		for id, def := range doc.IconDefinitions {
			rel := strings.TrimPrefix(strings.TrimSpace(def.IconPath), "./")
			if rel != "" {
				idx.defs[id] = "symbols/" + rel
			}
		}
		copyLowerKeys := func(src, dst map[string]string) {
			for k, v := range src {
				lk := trimLowerFast(k)
				if lk != "" && v != "" {
					dst[lk] = v
				}
			}
		}
		copyLowerKeys(doc.FileExtensions, idx.fileExtensions)
		copyLowerKeys(doc.FileNames, idx.fileNames)
		copyLowerKeys(doc.FolderNames, idx.folderNames)
		copyLowerKeys(doc.FolderNamesExpanded, idx.folderNamesExpanded)
		if doc.File != "" {
			idx.defaultFile = doc.File
		}
		if doc.Folder != "" {
			idx.defaultFolder = doc.Folder
			idx.defaultFolderOpen = doc.Folder
		}
		if doc.FolderExpanded != "" {
			idx.defaultFolderOpen = doc.FolderExpanded
		}
		symbolTheme = idx
	})
	return symbolTheme
}

func isASCIIWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func extractBaseSpan(rawPath string) string {
	s := strings.TrimSpace(rawPath)
	for len(s) > 0 && (s[len(s)-1] == '/' || s[len(s)-1] == '\\') {
		s = s[:len(s)-1]
	}
	if s == "" {
		return ""
	}
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' || s[i] == '\\' {
			return s[i+1:]
		}
	}
	return s
}

func classifyLowerASCII(s string) (needsLower, asciiOnly bool) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			return true, false
		}
		if c >= 'A' && c <= 'Z' {
			needsLower = true
		}
	}
	return needsLower, true
}

func lowerASCIIBuf(dst *[96]byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		dst[i] = c
	}
	return dst[:len(s)]
}

func lookupFileIconByBytes(idx *symbolThemeIndex, buf []byte) (string, bool) {
	if id, ok := idx.fileNames[string(buf)]; ok {
		return id, true
	}
	for start := 0; start < len(buf); {
		dot := bytes.IndexByte(buf[start:], '.')
		if dot < 0 {
			break
		}
		ext := buf[start+dot+1:]
		if len(ext) > 0 {
			if id, ok := idx.fileExtensions[string(ext)]; ok {
				return id, true
			}
		}
		start += dot + 1
	}
	return "", false
}

func lookupFileIconByString(idx *symbolThemeIndex, base string) (string, bool) {
	if id, ok := idx.fileNames[base]; ok {
		return id, true
	}
	for start := 0; start < len(base); {
		dot := strings.IndexByte(base[start:], '.')
		if dot < 0 {
			break
		}
		ext := base[start+dot+1:]
		if ext != "" {
			if id, ok := idx.fileExtensions[ext]; ok {
				return id, true
			}
		}
		start += dot + 1
	}
	return "", false
}

func lookupFolderByString(idx *symbolThemeIndex, base string, expanded bool) (string, bool) {
	if expanded {
		if id, ok := idx.folderNamesExpanded[base]; ok {
			return id, true
		}
	}
	id, ok := idx.folderNames[base]
	return id, ok
}

func lookupFolderByBytes(idx *symbolThemeIndex, buf []byte, expanded bool) (string, bool) {
	if expanded {
		if id, ok := idx.folderNamesExpanded[string(buf)]; ok {
			return id, true
		}
	}
	id, ok := idx.folderNames[string(buf)]
	return id, ok
}

// ResolveFileIconID returns the Symbols theme icon definition ID for filePath.
func ResolveFileIconID(filePath string) string {
	idx := loadSymbolTheme()
	if base := extractBaseSpan(filePath); base != "" {
		needsLower, asciiOnly := classifyLowerASCII(base)
		var (
			id string
			ok bool
		)
		switch {
		case !needsLower:
			id, ok = lookupFileIconByString(idx, base)
		case asciiOnly && len(base) <= 96:
			var buf [96]byte
			id, ok = lookupFileIconByBytes(idx, lowerASCIIBuf(&buf, base))
		default:
			id, ok = lookupFileIconByString(idx, strings.ToLower(base))
		}
		if ok {
			return id
		}
	}
	return idx.defaultFile
}

// ResolveFolderIconID returns the Symbols theme icon definition ID for folderPath.
func ResolveFolderIconID(folderPath string, expanded bool) string {
	idx := loadSymbolTheme()
	if base := extractBaseSpan(folderPath); base != "" {
		needsLower, asciiOnly := classifyLowerASCII(base)
		var (
			id string
			ok bool
		)
		switch {
		case !needsLower:
			id, ok = lookupFolderByString(idx, base, expanded)
		case asciiOnly && len(base) <= 96:
			var buf [96]byte
			id, ok = lookupFolderByBytes(idx, lowerASCIIBuf(&buf, base), expanded)
		default:
			id, ok = lookupFolderByString(idx, strings.ToLower(base), expanded)
		}
		if ok {
			return id
		}
	}
	if expanded {
		return idx.defaultFolderOpen
	}
	return idx.defaultFolder
}

// SymbolIconIDs returns all registered Symbols icon definition IDs.
func SymbolIconIDs() []string {
	idx := loadSymbolTheme()
	out := make([]string, 0, len(idx.defs))
	for id := range idx.defs {
		out = append(out, id)
	}
	return out
}

func evictOldestSymbolSVGLocked() {
	var victim string
	var oldest uint64 = math.MaxUint64
	found := false
	for id, ent := range symbolSVGs {
		ts := ent.lastTouch.Load()
		if !found || ts < oldest {
			oldest = ts
			victim = id
			found = true
		}
	}
	if found {
		delete(symbolSVGs, victim)
	}
}

func touchSymbolEntry(ent *symbolSVGEntry) {
	ep := symbolSVGClock.Load()
	if ent.lastTouch.Load() != ep {
		ent.lastTouch.Store(ep)
	}
}

// TrimSymbolSVGCache trims the parsed symbol SVG cache down to a small hot working set.
func TrimSymbolSVGCache() {
	symbolSVGMu.Lock()
	defer symbolSVGMu.Unlock()
	for len(symbolSVGs) > idleSymbolSVGCache {
		evictOldestSymbolSVGLocked()
	}
}

// LookupSymbolSVG loads and caches the colored *ui.SVG for a Symbols icon definition ID.
func LookupSymbolSVG(id string) (*ui.SVG, bool) {
	if id == "" {
		return nil, false
	}
	symbolSVGMu.RLock()
	ent, ok := symbolSVGs[id]
	if ok {
		svg := ent.svg
		touchSymbolEntry(ent)
		symbolSVGMu.RUnlock()
		return svg, svg != nil
	}
	symbolSVGMu.RUnlock()

	idx := loadSymbolTheme()
	assetPath, exists := idx.defs[id]
	if !exists {
		return nil, false
	}
	raw, err := symbolsFS.ReadFile(assetPath)
	if err != nil {
		return nil, false
	}
	doc, err := ui.ParseSVG(raw)
	if err != nil {
		return nil, false
	}

	symbolSVGMu.Lock()
	if existing, hit := symbolSVGs[id]; hit {
		touchSymbolEntry(existing)
		svg := existing.svg
		symbolSVGMu.Unlock()
		return svg, svg != nil
	}
	ep := symbolSVGClock.Add(1)
	if len(symbolSVGs) >= maxSymbolSVGCache {
		evictOldestSymbolSVGLocked()
	}
	entry := &symbolSVGEntry{svg: doc}
	entry.lastTouch.Store(ep)
	symbolSVGs[id] = entry
	symbolSVGMu.Unlock()
	return doc, true
}

// FileIconSVG returns the cached colored *ui.SVG for filePath.
func FileIconSVG(filePath string) (*ui.SVG, bool) {
	if svg, ok := LookupSymbolSVG(ResolveFileIconID(filePath)); ok {
		return svg, true
	}
	return LookupSymbolSVG(loadSymbolTheme().defaultFile)
}

// FolderIconSVG returns the cached colored *ui.SVG for folderPath.
func FolderIconSVG(folderPath string, expanded bool) (*ui.SVG, bool) {
	if svg, ok := LookupSymbolSVG(ResolveFolderIconID(folderPath, expanded)); ok {
		return svg, true
	}
	return LookupSymbolSVG(loadSymbolTheme().defaultFolder)
}

func renderColoredSymbolSVG(svg *ui.SVG, fallbackName string, size float32) ui.Element {
	if svg == nil {
		return Render(fallbackName, size)
	}
	el := ui.Image(svg).Fit(ui.Contain)
	if size > 0 {
		el.Style(style.AlignSelf(style.Center), style.NoShrink(true), style.Width(size), style.Height(size))
	} else {
		el.Style(style.AlignSelf(style.Center), style.NoShrink(true))
	}
	return el.Element
}

// RenderFileIcon renders a full-color file-format icon for filePath at the given DIP size.
func RenderFileIcon(filePath string, size float32) ui.Element {
	svg, _ := FileIconSVG(filePath)
	return renderColoredSymbolSVG(svg, File, size)
}

// RenderFolderIcon renders a full-color folder icon for folderPath at the given DIP size.
func RenderFolderIcon(folderPath string, expanded bool, size float32) ui.Element {
	svg, _ := FolderIconSVG(folderPath, expanded)
	fallback := Folder
	if expanded {
		fallback = FolderOpen
	}
	return renderColoredSymbolSVG(svg, fallback, size)
}
