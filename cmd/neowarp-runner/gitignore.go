package main

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type gitignoreRule struct {
	pattern  string
	negate   bool
	dirOnly  bool
	anchored bool
}

type ignoreMatcher struct {
	rules []gitignoreRule
}

func loadIgnoreMatcher(root string) *ignoreMatcher {
	m := &ignoreMatcher{}
	m.loadFile(filepath.Join(root, ".git", "info", "exclude"))
	m.loadFile(filepath.Join(root, ".gitignore"))
	return m
}

func (m *ignoreMatcher) loadFile(filePath string) {
	f, err := os.Open(filePath)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rule := gitignoreRule{}
		if strings.HasPrefix(line, "!") {
			rule.negate = true
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			rule.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if strings.HasPrefix(line, "/") {
			rule.anchored = true
			line = strings.TrimPrefix(line, "/")
		} else if strings.Contains(line, "/") {
			rule.anchored = true
		}
		if line == "" {
			continue
		}
		rule.pattern = line
		m.rules = append(m.rules, rule)
	}
}

func (m *ignoreMatcher) Match(relSlash string, isDir bool) bool {
	if m == nil || relSlash == "" || relSlash == "." {
		return false
	}
	relSlash = strings.TrimPrefix(relSlash, "/")
	base := path.Base(relSlash)
	ignored := false
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			continue
		}
		var matched bool
		if r.anchored {
			matched = matchGitPattern(r.pattern, relSlash)
		} else {
			matched = matchGitPattern(r.pattern, base) || matchGitPattern(r.pattern, relSlash)
		}
		if matched {
			ignored = !r.negate
		}
	}
	return ignored
}

func matchGitPattern(pattern, target string) bool {
	if strings.Contains(pattern, "**") {
		parts := strings.Split(pattern, "**")
		if len(parts) == 2 {
			prefix := strings.TrimSuffix(parts[0], "/")
			suffix := strings.TrimPrefix(parts[1], "/")
			if prefix != "" && !strings.HasPrefix(target, prefix) {
				return false
			}
			if suffix == "" {
				return true
			}
			if ok, _ := path.Match(suffix, path.Base(target)); ok {
				return true
			}
			return strings.HasSuffix(target, "/"+suffix) || target == suffix
		}
	}
	ok, _ := path.Match(pattern, target)
	return ok
}

func isGitMetaPath(relSlash string) bool {
	return relSlash == ".git" || strings.HasPrefix(relSlash, ".git/")
}

func isRelevantGitMeta(relSlash string) bool {
	if !isGitMetaPath(relSlash) {
		return false
	}
	sub := strings.TrimPrefix(relSlash, ".git/")
	switch {
	case sub == "" || sub == "HEAD" || sub == "index" || sub == "packed-refs" ||
		sub == "MERGE_HEAD" || sub == "REBASE_HEAD" || sub == "CHERRY_PICK_HEAD" ||
		sub == "FETCH_HEAD" || sub == "ORIG_HEAD" || sub == "config":
		return true
	case strings.HasPrefix(sub, "refs/"):
		return true
	}
	return false
}
