package icons

import (
	"embed"
	"encoding/json"
	"path"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:embed symbols/symbol-icon-theme.json symbols/icons/files/*.svg symbols/icons/folders/*.svg
var symbolsFS embed.FS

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

var (
	symbolThemeOnce sync.Once
	symbolTheme     *symbolThemeIndex

	symbolSVGMu sync.RWMutex
	symbolSVGs  = make(map[string]*ui.SVG)
)

func loadSymbolTheme() *symbolThemeIndex {
	symbolThemeOnce.Do(func() {
		idx := &symbolThemeIndex{
			defs:                make(map[string]string),
			fileExtensions:      make(map[string]string),
			fileNames:           make(map[string]string),
			folderNames:         make(map[string]string),
			folderNamesExpanded: make(map[string]string),
			defaultFile:         "document",
			defaultFolder:       "folder",
			defaultFolderOpen:   "folder",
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
		for id, def := range doc.IconDefinitions {
			rel := strings.TrimPrefix(strings.TrimSpace(def.IconPath), "./")
			if rel != "" {
				idx.defs[id] = "symbols/" + rel
			}
		}
		copyLowerKeys := func(src, dst map[string]string) {
			for k, v := range src {
				lk := strings.ToLower(strings.TrimSpace(k))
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

func baseFileName(rawPath string) string {
	clean := strings.TrimSpace(strings.ReplaceAll(rawPath, `\`, "/"))
	clean = strings.TrimRight(clean, "/")
	if clean == "" {
		return ""
	}
	return strings.ToLower(path.Base(clean))
}

// ResolveFileIconID returns the Symbols theme icon definition ID for filePath.
func ResolveFileIconID(filePath string) string {
	idx := loadSymbolTheme()
	base := baseFileName(filePath)
	if base != "" {
		if id, ok := idx.fileNames[base]; ok {
			return id
		}
		for start := 0; start < len(base); {
			dot := strings.IndexByte(base[start:], '.')
			if dot < 0 {
				break
			}
			ext := base[start+dot+1:]
			if ext != "" {
				if id, ok := idx.fileExtensions[ext]; ok {
					return id
				}
			}
			start += dot + 1
		}
	}
	return idx.defaultFile
}

// ResolveFolderIconID returns the Symbols theme icon definition ID for folderPath.
func ResolveFolderIconID(folderPath string, expanded bool) string {
	idx := loadSymbolTheme()
	base := baseFileName(folderPath)
	if base != "" {
		if expanded {
			if id, ok := idx.folderNamesExpanded[base]; ok {
				return id
			}
		}
		if id, ok := idx.folderNames[base]; ok {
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

// LookupSymbolSVG loads and caches the colored *ui.SVG for a Symbols icon definition ID.
func LookupSymbolSVG(id string) (*ui.SVG, bool) {
	if id == "" {
		return nil, false
	}
	symbolSVGMu.RLock()
	cached, ok := symbolSVGs[id]
	symbolSVGMu.RUnlock()
	if ok {
		return cached, cached != nil
	}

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
		symbolSVGMu.Unlock()
		return existing, existing != nil
	}
	symbolSVGs[id] = doc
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
	attrs := []style.Attr{style.AlignSelf(style.Center), style.NoShrink(true)}
	if size > 0 {
		attrs = append(attrs, style.Width(size), style.Height(size))
	}
	el.Style(attrs...)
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
