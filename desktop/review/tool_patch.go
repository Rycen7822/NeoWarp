package review

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/domain"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	"github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/egoist/mygo/ui/editor"
)

// ToolOperationSeparator delimits sequential tool operations inside a single ToolChange.Diff.
const ToolOperationSeparator = "@@ next tool operation @@"

// BuildToolFilePatch parses diffText in sequential operation order so opposing edits never cancel.
func BuildToolFilePatch(filePath, diffText string) editor.FilePatch {
	fp := editor.FilePatch{
		OldName: filePath,
		NewName: filePath,
	}
	if strings.TrimSpace(diffText) == "" {
		return fp
	}

	rest := diffText
	if strings.HasSuffix(rest, "\n") {
		rest = rest[:len(rest)-1]
	}

	var curLines []string
	curSection := ""
	hasExplicitStart := false
	curOldStart, curNewStart := 1, 1
	nextOldLine, nextNewLine := 1, 1
	opIndex := 0

	flush := func() {
		if len(curLines) == 0 {
			return
		}
		opIndex++
		var oldCount, newCount int
		for _, l := range curLines {
			if l == "" || l[0] == '\\' {
				continue
			}
			switch l[0] {
			case '+':
				newCount++
			case '-':
				oldCount++
			default:
				oldCount++
				newCount++
			}
		}
		oldStart := nextOldLine
		newStart := nextNewLine
		if hasExplicitStart {
			oldStart = curOldStart
			newStart = curNewStart
		}
		section := curSection
		if section == "" && opIndex > 1 {
			section = fmt.Sprintf("tool operation %d", opIndex)
		}
		fp.Hunks = append(fp.Hunks, editor.PatchHunk{
			OldStart: oldStart,
			OldLines: oldCount,
			NewStart: newStart,
			NewLines: newCount,
			Section:  section,
			Lines:    curLines,
		})
		nextOldLine = oldStart + max(oldCount, 1)
		nextNewLine = newStart + max(newCount, 1)
		curLines = nil
		curSection = ""
		hasExplicitStart = false
	}

	for {
		var raw string
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			raw = rest
		} else {
			raw = rest[:nl]
		}
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimSpace(line)

		switch {
		case trimmed == ToolOperationSeparator:
			flush()
			curSection = "next tool operation"
			goto nextLine
		case strings.HasPrefix(line, "diff --git "):
			goto nextLine
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			if len(curLines) == 0 {
				goto nextLine
			}
		case strings.HasPrefix(line, "@@ "):
			flush()
			if oStart, nStart, section, ok := parseToolHunkHeader(line); ok {
				curOldStart, curNewStart = oStart, nStart
				hasExplicitStart = true
				curSection = section
			} else {
				curSection = strings.TrimSpace(strings.Trim(line, "@"))
			}
			goto nextLine
		}

		switch {
		case len(line) > 0 && (line[0] == '+' || line[0] == '-' || line[0] == ' ' || line[0] == '\\'):
			curLines = append(curLines, line)
		case line == "":
			if len(curLines) > 0 {
				curLines = append(curLines, " ")
			}
		}
	nextLine:
		if nl < 0 {
			break
		}
		rest = rest[nl+1:]
	}
	flush()
	return fp
}

func parseToolHunkHeader(line string) (oldStart, newStart int, section string, ok bool) {
	end := strings.Index(line[3:], " @@")
	if end < 0 {
		return 0, 0, "", false
	}
	body := strings.TrimSpace(line[3 : 3+end])
	p0, rem, found := strings.Cut(body, " ")
	if !found {
		return 0, 0, "", false
	}
	p1 := strings.TrimLeft(rem, " \t")
	if p1 == "" || strings.IndexAny(p1, " \t") >= 0 || !strings.HasPrefix(p0, "-") || !strings.HasPrefix(p1, "+") {
		return 0, 0, "", false
	}
	oStr, _, _ := strings.Cut(p0[1:], ",")
	nStr, _, _ := strings.Cut(p1[1:], ",")
	o, errO := strconv.Atoi(oStr)
	n, errN := strconv.Atoi(nStr)
	if errO != nil || errN != nil || o < 0 || n < 0 {
		return 0, 0, "", false
	}
	if o == 0 {
		o = 1
	}
	if n == 0 {
		n = 1
	}
	return o, n, strings.TrimSpace(line[3+end+3:]), true
}

func newConfiguredDiffState(
	tokens kit.Tokens,
	wrap bool,
	layout editor.DiffLayout,
) *editor.DiffState {
	ds := &editor.DiffState{
		Layout:         layout,
		Editable:       false,
		Inline:         editor.DiffInlineWordAlt,
		Indicators:     editor.DiffSolidBars,
		ContextLines:   git.DefaultContextLines,
		Wrap:           wrap,
		FitContent:     true,
		KeepScrollbars: false,
	}
	applyThemeToDiffState(ds, tokens)
	return ds
}

func applyThemeToDiffState(ds *editor.DiffState, tokens kit.Tokens) {
	if ds == nil {
		return
	}
	t := kit.ResolveTokens(tokens)
	normTerm := kit.NormalizeTerminalFont(t.TerminalFont)
	ds.Font = DiffViewFont(t)
	ds.LineHeight = normTerm.LineHeight
	ds.Theme = BuildDiffEditorTheme(t)
	declarative.ApplyFlatDiffSeparator(ds, t)
}

func buildWorktreeDiffState(
	fd workspace.FileDiff,
	tokens kit.Tokens,
	wrap bool,
	layout editor.DiffLayout,
) *editor.DiffState {
	ds := newConfiguredDiffState(tokens, wrap, layout)
	if fd.Patch == "" {
		return ds
	}
	if files, err := editor.ParsePatch(fd.Patch); err == nil && len(files) > 0 {
		fp := files[0]
		if fp.NewName == "" && fd.Path != "" {
			fp.NewName = fd.Path
		}
		if fp.OldName == "" && fd.OrigPath != "" {
			fp.OldName = fd.OrigPath
		}
		ds.SetPatch(fp)
		return ds
	}
	ds.SetPatch(BuildToolFilePatch(fd.Path, fd.Patch))
	return ds
}

func buildToolDiffState(
	ch domain.ToolChange,
	tokens kit.Tokens,
	wrap bool,
	layout editor.DiffLayout,
) *editor.DiffState {
	ds := newConfiguredDiffState(tokens, wrap, layout)
	if ch.Diff == "" {
		return ds
	}
	fp := BuildToolFilePatch(ch.Path, ch.Diff)
	ds.SetPatch(fp)
	return ds
}
