package lsp

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// LanguageCapability describes a language server capability detected from
// static workspace markers. Detection only records metadata and NEVER spawns
// a language server or interpreter.
type LanguageCapability struct {
	Language   string   `json:"language"`
	ServerName string   `json:"server_name"`
	Markers    []string `json:"markers"`
	Available  bool     `json:"available"`
	Active     bool     `json:"active"`
}

// markerRule maps workspace root marker filenames to a canonical language ID.
type markerRule struct {
	language   string
	serverName string
	markers    []string
}

var defaultMarkerRules = []markerRule{
	{
		language:   "go",
		serverName: "gopls",
		markers:    []string{"go.mod", "go.work"},
	},
	{
		language:   "python",
		serverName: "pyright-langserver",
		markers:    []string{"pyproject.toml", "pyrightconfig.json", "setup.py", "setup.cfg", "requirements.txt"},
	},
	{
		language:   "typescript",
		serverName: "typescript-language-server",
		markers:    []string{"tsconfig.json", "package.json", "jsconfig.json"},
	},
	{
		language:   "rust",
		serverName: "rust-analyzer",
		markers:    []string{"Cargo.toml"},
	},
}

// NormalizeLanguage canonicalizes a language identifier or common alias
// (e.g. "py" -> "python", "ts"/"tsx"/"js"/"jsx" -> "typescript", "golang" -> "go").
func NormalizeLanguage(lang string) string {
	key := strings.ToLower(strings.TrimSpace(lang))
	switch key {
	case "go", "golang":
		return "go"
	case "py", "python", "python3":
		return "python"
	case "ts", "tsx", "typescript", "js", "jsx", "javascript":
		return "typescript"
	case "rs", "rust":
		return "rust"
	default:
		return key
	}
}

// LanguageForPath infers a canonical language identifier from a file path's
// extension without reading the file or starting any language server.
func LanguageForPath(filePath string) string {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filePath)))
	switch ext {
	case ".go":
		return "go"
	case ".py", ".pyi":
		return "python"
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		return "typescript"
	case ".rs":
		return "rust"
	default:
		return ""
	}
}

// DetectCapabilities inspects only direct root marker files inside rootDir
// (e.g. pyproject.toml, go.mod, package.json, Cargo.toml) and returns the
// annotated language capabilities.
//
// Detection performs bounded stat checks on known marker filenames only; it
// never walks subdirectories and NEVER starts any language server or runtime.
func DetectCapabilities(rootDir string) []LanguageCapability {
	rootDir = strings.TrimSpace(rootDir)
	if rootDir == "" {
		return nil
	}
	info, err := os.Stat(rootDir)
	if err != nil || !info.IsDir() {
		return nil
	}

	var found []LanguageCapability
	for _, rule := range defaultMarkerRules {
		var matched []string
		for _, marker := range rule.markers {
			st, statErr := os.Stat(filepath.Join(rootDir, marker))
			if statErr == nil && !st.IsDir() {
				matched = append(matched, marker)
			}
		}
		if len(matched) == 0 {
			continue
		}
		found = append(found, LanguageCapability{
			Language:   rule.language,
			ServerName: rule.serverName,
			Markers:    matched,
			Available:  true,
			Active:     false,
		})
	}
	sort.Slice(found, func(i, j int) bool {
		return found[i].Language < found[j].Language
	})
	return found
}

// DetectCapabilitiesFromNames evaluates workspace marker filenames without
// touching the local filesystem (useful for WSL/remote root listings).
func DetectCapabilitiesFromNames(rootEntryNames []string) []LanguageCapability {
	if len(rootEntryNames) == 0 {
		return nil
	}
	present := make(map[string]struct{}, len(rootEntryNames))
	for _, name := range rootEntryNames {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" {
			present[trimmed] = struct{}{}
		}
	}

	var found []LanguageCapability
	for _, rule := range defaultMarkerRules {
		var matched []string
		for _, marker := range rule.markers {
			if _, ok := present[marker]; ok {
				matched = append(matched, marker)
			}
		}
		if len(matched) == 0 {
			continue
		}
		found = append(found, LanguageCapability{
			Language:   rule.language,
			ServerName: rule.serverName,
			Markers:    matched,
			Available:  true,
			Active:     false,
		})
	}
	sort.Slice(found, func(i, j int) bool {
		return found[i].Language < found[j].Language
	})
	return found
}
