package files

import (
	"path"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

// FileCategory classifies a file tree entry for icon and semantic palette mapping.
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
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(name), `\`, "/")))
	switch base {
	case "dockerfile", "makefile", "justfile", "cmakelists.txt",
		"go.mod", "go.sum", "go.work", "package.json", "package-lock.json",
		"pnpm-lock.yaml", "tsconfig.json", "pyproject.toml", "cargo.toml",
		"cargo.lock", "requirements.txt", ".gitignore", ".gitattributes",
		".editorconfig", ".env", ".env.local", ".env.example":
		return CategoryConfig
	}

	ext := strings.ToLower(path.Ext(base))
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

// IconName maps a FileCategory (and folder expansion state) to a canonical icon
// name registered in internal/desktop/icons.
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

// CategoryColor selects a semantic icon tint strictly from theme.DerivedPalette
// with zero hardcoded RGB values.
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

// CategoryIconColor returns a WCAG non-text contrast-checked tint for cat on surface.
func CategoryIconColor(p theme.DerivedPalette, cat FileCategory, surface theme.RGBA) theme.RGBA {
	return theme.ForegroundColorWithMinimumContrast(CategoryColor(p, cat), surface, theme.MinContrastNonText)
}
