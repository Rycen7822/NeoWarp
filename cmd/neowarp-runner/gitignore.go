package main

import (
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/workspace/textindex"
)

type ignoreMatcher = textindex.IgnoreMatcher

func loadIgnoreMatcher(root string) *ignoreMatcher {
	m := &ignoreMatcher{}
	m.LoadFile("", filepath.Join(root, ".git", "info", "exclude"))
	m.LoadFile("", filepath.Join(root, ".gitignore"))
	return m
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
