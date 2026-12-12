package textindex

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const binarySniffBytes = 8192

var defaultSkippedDirs = map[string]struct{}{
	".git":         {},
	".hg":          {},
	".svn":         {},
	"node_modules": {},
	".work":        {},
	".pnpm-store":  {},
}

type ignoreRule struct {
	baseDir  string // slash-separated directory where the .gitignore lives ("" for root)
	pattern  string
	negated  bool
	dirOnly  bool
	anchored bool
	hasSlash bool
}

// IgnoreMatcher evaluates loaded .gitignore / .git/info/exclude rules.
type IgnoreMatcher struct {
	rules []ignoreRule
}

// LoadFile reads a .gitignore-formatted file rooted at baseDir ("" for repo root).
func (m *IgnoreMatcher) LoadFile(baseDir, filePath string) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return
	}
	m.ParseLines(baseDir, string(data))
}

// ParseLines appends .gitignore rules scoped to baseDir ("" for repo root).
func (m *IgnoreMatcher) ParseLines(baseDir, content string) {
	baseDir = strings.Trim(filepath.ToSlash(baseDir), "/")
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		negated := false
		if strings.HasPrefix(line, `\#`) || strings.HasPrefix(line, `\!`) {
			line = line[1:]
		} else if strings.HasPrefix(line, "!") {
			negated = true
			line = line[1:]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		dirOnly := strings.HasSuffix(line, "/")
		if dirOnly {
			line = strings.TrimSuffix(line, "/")
		}
		anchored := strings.HasPrefix(line, "/")
		if anchored {
			line = strings.TrimPrefix(line, "/")
		}
		if line == "" {
			continue
		}
		hasSlash := strings.Contains(line, "/")
		m.rules = append(m.rules, ignoreRule{
			baseDir:  baseDir,
			pattern:  line,
			negated:  negated,
			dirOnly:  dirOnly,
			anchored: anchored,
			hasSlash: hasSlash,
		})
	}
}

// Match reports whether slash-separated relative path relSlash is ignored.
func (m *IgnoreMatcher) Match(relSlash string, isDir bool) bool {
	if m == nil {
		return false
	}
	relSlash = strings.Trim(relSlash, "/")
	if relSlash == "" || relSlash == "." {
		return false
	}
	ignored := false
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			continue
		}
		target := relSlash
		if r.baseDir != "" {
			prefix := r.baseDir + "/"
			if !strings.HasPrefix(relSlash, prefix) {
				continue
			}
			target = strings.TrimPrefix(relSlash, prefix)
		}
		if matchIgnoreRule(r, target) {
			ignored = !r.negated
		}
	}
	return ignored
}

func matchIgnoreRule(r ignoreRule, rel string) bool {
	if r.anchored || r.hasSlash {
		return globMatch(r.pattern, rel)
	}
	base := path.Base(rel)
	if globMatch(r.pattern, base) {
		return true
	}
	return globMatch(r.pattern, rel)
}

// globMatch supports '*', '?', and '**' across slash-separated paths.
func globMatch(pattern, name string) bool {
	if !strings.Contains(pattern, "**") {
		ok, err := path.Match(pattern, name)
		return err == nil && ok
	}
	patSegs := strings.Split(pattern, "/")
	nameSegs := strings.Split(name, "/")
	return matchSegments(patSegs, nameSegs)
}

func matchSegments(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			// Skip consecutive ** segments.
			for len(pat) > 1 && pat[1] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(name); i++ {
				if matchSegments(pat[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], name[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		name = name[1:]
	}
	return len(name) == 0
}

func isDefaultSkippedDir(name string) bool {
	_, ok := defaultSkippedDirs[name]
	return ok
}

// isBinaryData detects binary content using NUL byte and UTF-8 validity checks
// within the initial sniff window.
func isBinaryData(data []byte) bool {
	sample := data
	if len(sample) > binarySniffBytes {
		sample = sample[:binarySniffBytes]
		// Trim up to 3 trailing bytes in case the slice split a multi-byte UTF-8 rune.
		for trim := 0; trim < 4 && len(sample) > 0; trim++ {
			if utf8.Valid(sample) {
				break
			}
			sample = sample[:len(sample)-1]
		}
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	if !utf8.Valid(sample) {
		return true
	}
	controlCount := 0
	for _, b := range sample {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' {
			controlCount++
		}
	}
	return len(sample) > 0 && controlCount*10 > len(sample)
}
