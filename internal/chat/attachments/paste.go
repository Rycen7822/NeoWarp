package attachments

import (
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// MaxRestoredPastes caps how many pasted file entries are validated per call.
const MaxRestoredPastes = 256

// RestoredPaste reports whether a stored paste path passed realpath containment.
type RestoredPaste struct {
	Path   string `json:"path"`
	Kept   bool   `json:"kept"`
	Exists bool   `json:"exists"`
}

// NormalizeComparablePath strips Windows \\?\ and \\?\UNC\ extended-length
// prefixes, cleans path separators, and case-folds on case-insensitive platforms.
func NormalizeComparablePath(value string, caseInsensitive bool) string {
	s := value
	if len(s) >= 8 && strings.EqualFold(s[:8], `\\?\UNC\`) {
		s = `\\` + s[8:]
	} else if strings.HasPrefix(s, `\\?\`) {
		s = s[4:]
	}
	if caseInsensitive {
		slash := strings.ReplaceAll(s, `\`, "/")
		isUNC := strings.HasPrefix(slash, "//")
		cleaned := path.Clean(slash)
		if isUNC && !strings.HasPrefix(cleaned, "//") {
			cleaned = "/" + cleaned
		}
		return strings.ToLower(cleaned)
	}
	return filepath.Clean(s)
}

// IsInsidePasteFolder reports whether target lies strictly inside folder after
// stripping extended-length prefixes and normalizing separators.
func IsInsidePasteFolder(folder, target string) bool {
	return isInsidePasteFolderForOS(folder, target, runtime.GOOS == "windows")
}

func isInsidePasteFolderForOS(folder, target string, caseInsensitive bool) bool {
	base := NormalizeComparablePath(folder, caseInsensitive)
	cand := NormalizeComparablePath(target, caseInsensitive)
	if caseInsensitive {
		if base == "" || cand == "" || cand == base {
			return false
		}
		prefix := base
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		return strings.HasPrefix(cand, prefix)
	}
	rel, err := filepath.Rel(base, cand)
	if err != nil {
		return false
	}
	if rel == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(rel) {
		return false
	}
	return true
}

// RestorePastes validates up to MaxRestoredPastes (256) stored file paths,
// requiring both lexical and EvalSymlinks realpath containment inside pasteRoot
// and refusing symlink/junction escapes or non-regular files.
func RestorePastes(pasteRoot string, paths []string) []RestoredPaste {
	if len(paths) == 0 {
		return nil
	}
	if len(paths) > MaxRestoredPastes {
		paths = paths[:MaxRestoredPastes]
	}
	namedRoot, realRoot, ok := resolvePasteRoot(pasteRoot)
	out := make([]RestoredPaste, len(paths))
	for i, raw := range paths {
		out[i] = restoreOnePaste(ok, namedRoot, realRoot, raw)
	}
	return out
}

func resolvePasteRoot(pasteRoot string) (named, real string, ok bool) {
	if strings.TrimSpace(pasteRoot) == "" {
		return "", "", false
	}
	abs, err := filepath.Abs(pasteRoot)
	if err != nil {
		return "", "", false
	}
	info, err := os.Lstat(abs)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", "", false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", false
	}
	return abs, resolved, true
}

func restoreOnePaste(rootOK bool, namedRoot, realRoot, candidate string) RestoredPaste {
	refused := RestoredPaste{Path: candidate, Kept: false, Exists: false}
	if !rootOK || candidate == "" {
		return refused
	}
	comparable := NormalizeComparablePath(candidate, false)
	if !filepath.IsAbs(comparable) {
		return refused
	}
	if !IsInsidePasteFolder(namedRoot, comparable) && !IsInsidePasteFolder(realRoot, comparable) {
		return refused
	}
	resolved, err := filepath.EvalSymlinks(comparable)
	if err != nil {
		return refused
	}
	if !IsInsidePasteFolder(realRoot, resolved) {
		return refused
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return refused
	}
	return RestoredPaste{Path: candidate, Kept: true, Exists: true}
}
