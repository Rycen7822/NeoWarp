package git

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

// ParseStatusPorcelainV1Z parses output from:
// git status --porcelain=v1 -b -z --untracked-files=all
func ParseStatusPorcelainV1Z(raw []byte) workspace.RepoStatus {
	var st workspace.RepoStatus
	if len(raw) == 0 {
		return st
	}

	tokens := bytes.Split(raw, []byte{0})
	for i := 0; i < len(tokens); i++ {
		tok := string(tokens[i])
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "## ") {
			parseBranchHeader(tok[3:], &st)
			continue
		}
		if len(tok) < 4 || tok[2] != ' ' {
			continue
		}
		idx := tok[0]
		wt := tok[1]
		entryPath := tok[3:]
		var origPath string
		if idx == 'R' || idx == 'C' || wt == 'R' || wt == 'C' {
			if i+1 < len(tokens) {
				i++
				origPath = string(tokens[i])
			}
		}
		st.Entries = append(st.Entries, workspace.StatusEntry{
			Path:     entryPath,
			OrigPath: origPath,
			Index:    idx,
			Worktree: wt,
		})
	}
	return st
}

func parseBranchHeader(hdr string, st *workspace.RepoStatus) {
	hdr = strings.TrimSpace(hdr)
	if hdr == "" {
		return
	}
	for _, unborn := range []string{"No commits yet on ", "Initial commit on "} {
		if strings.HasPrefix(hdr, unborn) {
			st.Branch = strings.TrimPrefix(hdr, unborn)
			return
		}
	}
	if strings.HasPrefix(hdr, "HEAD (no branch)") {
		st.Branch = "HEAD"
		return
	}

	branchPart := hdr
	var trackInfo string
	if idx := strings.Index(hdr, " ["); idx >= 0 && strings.HasSuffix(hdr, "]") {
		branchPart = hdr[:idx]
		trackInfo = hdr[idx+2 : len(hdr)-1]
	}

	if local, upstream, ok := strings.Cut(branchPart, "..."); ok {
		st.Branch = local
		st.Upstream = upstream
	} else {
		st.Branch = branchPart
	}

	if trackInfo == "" {
		return
	}
	for _, part := range strings.Split(trackInfo, ",") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "ahead "):
			if n, err := strconv.Atoi(strings.TrimPrefix(part, "ahead ")); err == nil {
				st.Ahead = n
			}
		case strings.HasPrefix(part, "behind "):
			if n, err := strconv.Atoi(strings.TrimPrefix(part, "behind ")); err == nil {
				st.Behind = n
			}
		}
	}
}

type numStatRecord struct {
	Path      string
	OrigPath  string
	Additions int
	Deletions int
	Binary    bool
}

// ParseNumStatZ parses output from: git diff -M --numstat -z <base>
//
// Standard record: "<add>\t<del>\t<path>\0"
// Rename record:   "<add>\t<del>\t\0<origPath>\0<newPath>\0"
func ParseNumStatZ(raw []byte) []numStatRecord {
	if len(raw) == 0 {
		return nil
	}
	tokens := bytes.Split(raw, []byte{0})
	out := make([]numStatRecord, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := string(tokens[i])
		if tok == "" {
			continue
		}
		parts := strings.SplitN(tok, "\t", 3)
		if len(parts) < 3 {
			continue
		}
		rec := numStatRecord{}
		if parts[0] == "-" && parts[1] == "-" {
			rec.Binary = true
		} else {
			rec.Additions, _ = strconv.Atoi(parts[0])
			rec.Deletions, _ = strconv.Atoi(parts[1])
		}
		if parts[2] == "" {
			if i+2 < len(tokens) {
				rec.OrigPath = string(tokens[i+1])
				rec.Path = string(tokens[i+2])
				i += 2
			}
		} else {
			rec.Path = parts[2]
		}
		if rec.Path != "" {
			out = append(out, rec)
		}
	}
	return out
}

// ParseUnifiedDiff parses a multi-file git unified diff into per-file
// workspace.FileDiff records with accurate hunk-aware +/- line counts, rename
// detection, binary detection, and per-file size limit enforcement.
func ParseUnifiedDiff(raw string, limits SizeLimits) []workspace.FileDiff {
	lim := limits.Normalize()
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	sections := splitDiffSections(raw)
	out := make([]workspace.FileDiff, 0, len(sections))
	for _, sec := range sections {
		fd := parseSingleFileDiff(sec, lim)
		if fd.Path == "" && fd.OrigPath == "" {
			continue
		}
		if fd.Path == "" {
			fd.Path = fd.OrigPath
		}
		out = append(out, fd)
	}
	return out
}

func splitDiffSections(raw string) []string {
	lines := strings.SplitAfter(raw, "\n")
	var sections []string
	var cur strings.Builder
	hasCur := false

	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			if hasCur {
				sections = append(sections, cur.String())
				cur.Reset()
			}
			hasCur = true
		}
		if !hasCur {
			if strings.HasPrefix(line, "--- ") {
				hasCur = true
			} else {
				continue
			}
		}
		cur.WriteString(line)
	}
	if hasCur && cur.Len() > 0 {
		sections = append(sections, cur.String())
	}
	return sections
}

func parseSingleFileDiff(section string, lim SizeLimits) workspace.FileDiff {
	var fd workspace.FileDiff
	var headerOld, headerNew string
	var renameFrom, renameTo string
	var oldLeft, newLeft int
	inHunk := false

	lines := strings.Split(section, "\n")
	for _, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")

		if inHunk && (oldLeft > 0 || newLeft > 0) {
			if len(line) == 0 {
				// Empty line inside hunk counts as context line.
				if oldLeft > 0 {
					oldLeft--
				}
				if newLeft > 0 {
					newLeft--
				}
				continue
			}
			switch line[0] {
			case '+':
				fd.Additions++
				newLeft--
				continue
			case '-':
				fd.Deletions++
				oldLeft--
				continue
			case ' ':
				oldLeft--
				newLeft--
				continue
			case '\\':
				// "\ No newline at end of file" does not consume line counters.
				continue
			default:
				inHunk = false
			}
		}

		switch {
		case strings.HasPrefix(line, "diff --git "):
			a, b, ok := parseGitDiffHeaderPaths(line[len("diff --git "):])
			if ok {
				headerOld, headerNew = a, b
			}
			inHunk = false
		case strings.HasPrefix(line, "rename from "):
			renameFrom = unquoteGitPath(strings.TrimPrefix(line, "rename from "))
		case strings.HasPrefix(line, "rename to "):
			renameTo = unquoteGitPath(strings.TrimPrefix(line, "rename to "))
		case strings.HasPrefix(line, "copy from "):
			renameFrom = unquoteGitPath(strings.TrimPrefix(line, "copy from "))
		case strings.HasPrefix(line, "copy to "):
			renameTo = unquoteGitPath(strings.TrimPrefix(line, "copy to "))
		case strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch":
			fd.Binary = true
		case strings.HasPrefix(line, "--- "):
			p := parseMinusPlusPath(line[4:], "a/")
			if p != "" {
				headerOld = p
			}
		case strings.HasPrefix(line, "+++ "):
			p := parseMinusPlusPath(line[4:], "b/")
			if p != "" {
				headerNew = p
			}
		case strings.HasPrefix(line, "@@ "):
			if oCount, nCount, ok := parseUnifiedHunkCounts(line); ok {
				oldLeft, newLeft = oCount, nCount
				inHunk = true
			}
		}
	}

	switch {
	case renameTo != "":
		fd.Path = renameTo
		fd.OrigPath = renameFrom
	case headerNew != "":
		fd.Path = headerNew
		if headerOld != "" && headerOld != headerNew {
			fd.OrigPath = headerOld
		}
	default:
		fd.Path = headerOld
	}

	if fd.Binary {
		return fd
	}
	if len(section) > lim.MaxDiffBytes || fd.Deletions > lim.DeletionLineRenderLimit {
		fd.Truncated = true
		return fd
	}
	fd.Patch = section
	return fd
}

func parseGitDiffHeaderPaths(rest string) (oldPath, newPath string, ok bool) {
	if strings.HasPrefix(rest, `"`) {
		q, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return "", "", false
		}
		a := unquoteGitPath(q)
		b := unquoteGitPath(strings.TrimPrefix(rest[len(q):], " "))
		return strings.TrimPrefix(a, "a/"), strings.TrimPrefix(b, "b/"), true
	}
	if idx := strings.Index(rest, ` "b/`); idx >= 0 {
		a := strings.TrimPrefix(rest[:idx], "a/")
		b := strings.TrimPrefix(unquoteGitPath(rest[idx+1:]), "b/")
		return a, b, true
	}
	if n := len(rest); n%2 == 1 && rest[n/2] == ' ' {
		a := strings.TrimPrefix(rest[:n/2], "a/")
		b := strings.TrimPrefix(rest[n/2+1:], "b/")
		if a == b {
			return a, b, true
		}
	}
	if idx := strings.Index(rest, " b/"); idx >= 0 {
		return strings.TrimPrefix(rest[:idx], "a/"), rest[idx+3:], true
	}
	return "", "", false
}

func parseMinusPlusPath(rest, prefix string) string {
	if tab := strings.IndexByte(rest, '\t'); tab >= 0 {
		rest = rest[:tab]
	}
	rest = strings.TrimSpace(rest)
	if rest == "/dev/null" {
		return ""
	}
	rest = unquoteGitPath(rest)
	return strings.TrimPrefix(rest, prefix)
}

func unquoteGitPath(s string) string {
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	return s
}

func parseUnifiedHunkCounts(line string) (oldCount, newCount int, ok bool) {
	end := strings.Index(line[3:], " @@")
	if end < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(line[3 : 3+end])
	if len(fields) != 2 || !strings.HasPrefix(fields[0], "-") || !strings.HasPrefix(fields[1], "+") {
		return 0, 0, false
	}
	o, okO := parseRangeCount(fields[0][1:])
	n, okN := parseRangeCount(fields[1][1:])
	if !okO || !okN {
		return 0, 0, false
	}
	return o, n, true
}

func parseRangeCount(spec string) (int, bool) {
	_, countStr, hasComma := strings.Cut(spec, ",")
	if !hasComma {
		return 1, true
	}
	n, err := strconv.Atoi(countStr)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// isBinaryContent detects NUL bytes in content (up to first 8 KiB or full text).
func isBinaryContent(data []byte) bool {
	probe := data
	if len(probe) > 8192 {
		probe = probe[:8192]
	}
	return bytes.IndexByte(probe, 0) >= 0 || bytes.IndexByte(data, 0) >= 0
}

// BuildUntrackedPatch builds a bounded synthetic unified diff for a newly
// created untracked file. Binary or oversized files return empty Patch with
// Binary or Truncated set appropriately.
func BuildUntrackedPatch(relPath string, data []byte, truncated bool, limits SizeLimits) workspace.FileDiff {
	lim := limits.Normalize()
	fd := workspace.FileDiff{Path: relPath}
	if truncated || len(data) > lim.MaxDiffBytes {
		fd.Truncated = true
		return fd
	}
	if isBinaryContent(data) {
		fd.Binary = true
		return fd
	}
	if len(data) == 0 {
		fd.Patch = fmt.Sprintf(
			"diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n",
			relPath, relPath, relPath,
		)
		return fd
	}

	text := string(data)
	hasTrailingNL := strings.HasSuffix(text, "\n")
	lines := strings.Split(text, "\n")
	if hasTrailingNL {
		lines = lines[:len(lines)-1]
	}
	fd.Additions = len(lines)

	var sb strings.Builder
	sb.Grow(len(data) + len(lines) + 128)
	fmt.Fprintf(&sb, "diff --git a/%s b/%s\n", relPath, relPath)
	sb.WriteString("new file mode 100644\n")
	sb.WriteString("--- /dev/null\n")
	fmt.Fprintf(&sb, "+++ b/%s\n", relPath)
	fmt.Fprintf(&sb, "@@ -0,0 +1,%d @@\n", len(lines))
	for _, l := range lines {
		sb.WriteByte('+')
		sb.WriteString(l)
		sb.WriteByte('\n')
		if sb.Len() > lim.MaxDiffBytes {
			fd.Truncated = true
			return fd
		}
	}
	if !hasTrailingNL {
		sb.WriteString(`\ No newline at end of file` + "\n")
	}
	if sb.Len() > lim.MaxDiffBytes {
		fd.Truncated = true
		return fd
	}
	fd.Patch = sb.String()
	return fd
}
