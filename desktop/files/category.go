package files

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/egoist/mygo/ui"
)

type FileCategory string

const (
	CategoryFolder  FileCategory = "folder"
	CategoryCode    FileCategory = "code"
	CategoryImage   FileCategory = "image"
	CategoryConfig  FileCategory = "config"
	CategoryScript  FileCategory = "script"
	CategoryLog     FileCategory = "log"
	CategoryTable   FileCategory = "table"
	CategoryArchive FileCategory = "archive"
	CategoryText    FileCategory = "text"
)

func AllCategories() []FileCategory {
	return []FileCategory{
		CategoryFolder,
		CategoryCode,
		CategoryImage,
		CategoryConfig,
		CategoryScript,
		CategoryLog,
		CategoryTable,
		CategoryArchive,
		CategoryText,
	}
}

func ClassifyFile(name string, isDir bool) FileCategory {
	if isDir {
		return CategoryFolder
	}
	trimmed := strings.TrimSpace(name)
	end := len(trimmed)
	for end > 0 && (trimmed[end-1] == '/' || trimmed[end-1] == '\\') {
		end--
	}
	var baseRaw string
	if end == 0 {
		if len(trimmed) == 0 {
			baseRaw = "."
		} else {
			baseRaw = "/"
		}
	} else {
		start := end - 1
		for start >= 0 && trimmed[start] != '/' && trimmed[start] != '\\' {
			start--
		}
		baseRaw = trimmed[start+1 : end]
	}

	var stackBuf [64]byte
	base := baseRaw
	hasUpper := false
	nonASCII := false
	for i := 0; i < len(baseRaw); i++ {
		c := baseRaw[i]
		if c >= 0x80 {
			nonASCII = true
			break
		}
		if c >= 'A' && c <= 'Z' {
			hasUpper = true
		}
	}
	if nonASCII || (hasUpper && len(baseRaw) > len(stackBuf)) {
		base = strings.ToLower(baseRaw)
	} else if hasUpper {
		for i := 0; i < len(baseRaw); i++ {
			c := baseRaw[i]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			stackBuf[i] = c
		}
		base = string(stackBuf[:len(baseRaw)])
	}
	switch base {
	case "dockerfile", "makefile", "justfile", "cmakelists.txt",
		"go.mod", "go.sum", "go.work", "package.json", "package-lock.json",
		"pnpm-lock.yaml", "tsconfig.json", "pyproject.toml", "cargo.toml",
		"cargo.lock", "requirements.txt", ".gitignore", ".gitattributes",
		".editorconfig", ".env", ".env.local", ".env.example":
		return CategoryConfig
	}

	ext := ""
	if dot := strings.LastIndexByte(base, '.'); dot >= 0 {
		ext = base[dot:]
	}
	switch ext {
	case ".go", ".rs", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs",
		".py", ".pyi", ".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp",
		".java", ".kt", ".kts", ".cs", ".rb", ".php", ".swift", ".scala",
		".lua", ".zig", ".dart", ".ex", ".exs", ".erl", ".hs", ".ml",
		".html", ".htm", ".css", ".scss", ".less", ".vue", ".svelte",
		".sql", ".proto", ".graphql", ".gql":
		return CategoryCode
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".bmp", ".ico", ".avif", ".tif", ".tiff":
		return CategoryImage
	case ".json", ".jsonc", ".yaml", ".yml", ".toml", ".ini", ".cfg", ".conf",
		".xml", ".plist", ".properties", ".hcl", ".tf", ".env", ".lock":
		return CategoryConfig
	case ".sh", ".bash", ".zsh", ".fish", ".ksh", ".ps1", ".psm1", ".psd1", ".bat", ".cmd":
		return CategoryScript
	case ".log", ".out", ".err", ".trace", ".jsonl", ".ndjson":
		return CategoryLog
	case ".csv", ".tsv", ".parquet", ".xlsx", ".xls", ".ods", ".sqlite", ".sqlite3", ".db", ".arrow":
		return CategoryTable
	case ".zip", ".tar", ".gz", ".tgz", ".bz2", ".xz", ".zst", ".7z", ".rar", ".whl", ".jar", ".war":
		return CategoryArchive
	default:
		return CategoryText
	}
}

func IconName(cat FileCategory, expanded bool) string {
	switch cat {
	case CategoryFolder:
		if expanded {
			return icons.FolderOpen
		}
		return icons.Folder
	case CategoryCode:
		return icons.FileCode
	case CategoryConfig:
		return icons.Settings
	case CategoryScript:
		return icons.Terminal
	case CategoryTable:
		return icons.Project
	case CategoryImage, CategoryLog, CategoryArchive, CategoryText:
		return icons.File
	default:
		return icons.File
	}
}

func IconSVG(cat FileCategory, expanded bool) (*ui.SVG, bool) {
	return icons.Lookup(IconName(cat, expanded))
}

func CategoryColor(p theme.DerivedPalette, cat FileCategory) theme.RGBA {
	switch cat {
	case CategoryFolder:
		return p.Raw.ANSI.Normal.Yellow
	case CategoryCode:
		return p.Raw.ANSI.Normal.Cyan
	case CategoryImage:
		return p.Raw.ANSI.Normal.Magenta
	case CategoryConfig:
		return p.Raw.ANSI.Normal.Blue
	case CategoryScript:
		return p.Raw.ANSI.Normal.Green
	case CategoryLog:
		return p.TextHint
	case CategoryTable:
		return p.UIAccentFill()
	case CategoryArchive:
		return p.StatusWarning
	default:
		return p.TextSub
	}
}

func CategoryIconColor(p theme.DerivedPalette, cat FileCategory, surface theme.RGBA) theme.RGBA {
	return theme.ForegroundColorWithMinimumContrast(CategoryColor(p, cat), surface, theme.MinContrastNonText)
}
