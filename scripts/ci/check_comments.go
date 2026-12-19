//go:build ignore

// Command check_comments enforces a baseline-ratcheted comment policy across
// tracked first-party source and script files (.go, .ts, .mjs, .ps1, .sh,
// .fish, .iss) outside third_party/.
//
// Protected comments are always permitted: legal/license headers, compiler or
// tooling directives (//go:build, //go:embed, // prettier-ignore, #requires,
// # shellcheck shell=...), shebangs (#!), public API or CLI contract docs (Go
// package/exported docs, non-test exported TS/MJS JSDoc, PS1 .SYNOPSIS help
// blocks, and script headers immediately following a shebang), and comments
// referencing an external URL, RFC, ADR, or explicit issue/PR reference.
//
// Decorative banners, lint/typechecker suppressions, and stale section markers
// are always forbidden. Only the four audited pedantic ShellCheck codes
// (SC1090, SC2034, SC2064, SC2178) in .sh/.fish are ratcheted via baseline
// rather than hard-rejected; all other suppressions fail unconditionally.
// Remaining non-exempt comments are ratcheted against
// scripts/ci/comments_baseline.json, which is validated for stale paths,
// non-positive counts, and total sum integrity.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type baselineDoc struct {
	SchemaVersion int            `json:"schema_version"`
	Total         int            `json:"total"`
	Files         map[string]int `json:"files"`
}

type violation struct {
	Path   string
	Line   int
	Reason string
	Sample string
}

type fileScan struct {
	Path      string
	NonExempt []violation
	Forbidden []violation
}

var (
	reSuppression = regexp.MustCompile(
		`(?i)(?:\b(?:eslint-disable|nolint|biome-ignore|noinspection|` +
			`oxlint-disable|deno-lint-ignore|revive:disable|SuppressMessageAttribute)\b|` +
			`(?:^|[^A-Za-z0-9_])@ts-(?:ignore|expect-error|nocheck)\b|` +
			`(?://|/\*)\s*lint:ignore\b|` +
			`(?:^|[^A-Za-z0-9_])#nosec\b|` +
			`\bshellcheck\s+disable=)`,
	)
	reBanner     = regexp.MustCompile(`(?:----+|====+|####+|\*\*\*\*+)`)
	reSectionTag = regexp.MustCompile(`§\s*\d`)
	reLinkOrRef  = regexp.MustCompile(
		`(?i)(?:https?://|\bRFC\s*\d+|\bADR[\s-]\d+|docs/adr/|\b(?:issue|pr|gh)(?:\s*#|\s+|-)\d+\b)`,
	)
	reLicense             = regexp.MustCompile(`(?i)(?:SPDX-License-Identifier|Copyright\s|Licensed under)`)
	reShellCheckShell     = regexp.MustCompile(`(?i)^#\s*shellcheck\s+shell=[A-Za-z0-9_-]+$`)
	reShellCheckDisable   = regexp.MustCompile(`(?i)^#\s*shellcheck\s+disable=([A-Za-z0-9_,]+)$`)
	rePS1HelpKeyword      = regexp.MustCompile(`(?im)^\s*\.(?:SYNOPSIS|DESCRIPTION|PARAMETER|EXAMPLE|INPUTS|OUTPUTS|NOTES|LINK)\b`)
	rePS1Requires         = regexp.MustCompile(`(?i)^#requires\b`)
	ratchetedShellCheckSC = map[string]bool{
		"SC1090": true,
		"SC2034": true,
		"SC2064": true,
		"SC2178": true,
	}
)

func main() {
	rootFlag := flag.String("root", "", "repository root (defaults to auto-detect)")
	baselineFlag := flag.String("baseline", "", "path to comments_baseline.json")
	updateFlag := flag.Bool("update-baseline", false, "write current non-exempt counts to baseline file")
	filesFlag := flag.String("files", "", "optional comma-separated list of files to check (no baseline)")
	flag.Parse()

	if strings.TrimSpace(*filesFlag) != "" {
		var paths []string
		for _, item := range strings.Split(*filesFlag, ",") {
			if p := strings.TrimSpace(item); p != "" {
				paths = append(paths, p)
			}
		}
		var viols []violation
		for _, p := range paths {
			sc, err := scanFile(p, filepath.ToSlash(p))
			if err != nil {
				fmt.Fprintf(os.Stderr, "check_comments: %v\n", err)
				os.Exit(1)
			}
			viols = append(viols, sc.Forbidden...)
			viols = append(viols, sc.NonExempt...)
		}
		reportAndExit(viols, len(paths), 0, 0)
	}

	root, err := resolveRoot(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "check_comments: %v\n", err)
		os.Exit(1)
	}
	baselinePath := *baselineFlag
	if baselinePath == "" {
		baselinePath = filepath.Join(root, "scripts", "ci", "comments_baseline.json")
	}

	files, err := listTrackedSourceFiles(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "check_comments: %v\n", err)
		os.Exit(1)
	}

	counts := make(map[string]int)
	scans := make(map[string]fileScan, len(files))
	var forbidden []violation
	total := 0

	for _, rel := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		sc, err := scanFile(abs, rel)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check_comments: %v\n", err)
			os.Exit(1)
		}
		scans[rel] = sc
		forbidden = append(forbidden, sc.Forbidden...)
		if n := len(sc.NonExempt); n > 0 {
			counts[rel] = n
			total += n
		}
	}

	if *updateFlag {
		if len(forbidden) > 0 {
			reportAndExit(forbidden, len(files), total, total)
		}
		doc := baselineDoc{
			SchemaVersion: 1,
			Total:         total,
			Files:         counts,
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "check_comments: marshal baseline: %v\n", err)
			os.Exit(1)
		}
		raw = append(raw, '\n')
		if err := os.WriteFile(baselinePath, raw, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "check_comments: write baseline: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("check_comments: UPDATED baseline (files=%d, baseline_files=%d, baseline_total=%d)\n",
			len(files), len(counts), total)
		return
	}

	base, err := loadBaseline(baselinePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "check_comments: %v\n", err)
		os.Exit(1)
	}

	var viols []violation
	viols = append(viols, validateBaseline(base, baselinePath, files)...)
	viols = append(viols, forbidden...)
	for rel, count := range counts {
		allowed := base.Files[rel]
		if count > allowed {
			for _, v := range scans[rel].NonExempt {
				v.Reason = fmt.Sprintf("non-exempt comments increased (%d > baseline %d)", count, allowed)
				viols = append(viols, v)
			}
		}
	}
	reportAndExit(viols, len(files), total, base.Total)
}

func validateBaseline(base baselineDoc, baselinePath string, tracked []string) []violation {
	trackedSet := make(map[string]bool, len(tracked))
	for _, rel := range tracked {
		trackedSet[rel] = true
	}
	keys := make([]string, 0, len(base.Files))
	for rel := range base.Files {
		keys = append(keys, rel)
	}
	sort.Strings(keys)

	var viols []violation
	sum := 0
	for _, rel := range keys {
		count := base.Files[rel]
		sum += count
		if count <= 0 {
			viols = append(viols, violation{
				Path:   rel,
				Line:   0,
				Reason: fmt.Sprintf("invalid baseline count %d (must be > 0)", count),
				Sample: "comments_baseline.json",
			})
		}
		if !trackedSet[rel] {
			viols = append(viols, violation{
				Path:   rel,
				Line:   0,
				Reason: "stale baseline entry (file not in tracked sources)",
				Sample: "comments_baseline.json",
			})
		}
	}
	if base.Total != sum {
		viols = append(viols, violation{
			Path:   filepath.ToSlash(baselinePath),
			Line:   0,
			Reason: fmt.Sprintf("baseline total mismatch (total=%d, sum=%d)", base.Total, sum),
			Sample: "comments_baseline.json",
		})
	}
	return viols
}

func reportAndExit(viols []violation, checkedFiles, currentTotal, baselineTotal int) {
	if len(viols) > 0 {
		sort.Slice(viols, func(i, j int) bool {
			if viols[i].Path != viols[j].Path {
				return viols[i].Path < viols[j].Path
			}
			return viols[i].Line < viols[j].Line
		})
		fmt.Fprintf(os.Stderr, "check_comments: FAIL (%d violation(s)):\n", len(viols))
		for _, v := range viols {
			fmt.Fprintf(os.Stderr, "  %s:%d: %s (%s)\n", v.Path, v.Line, v.Reason, v.Sample)
		}
		os.Exit(1)
	}
	fmt.Printf("check_comments: PASS (files=%d, non_exempt=%d, baseline=%d)\n",
		checkedFiles, currentTotal, baselineTotal)
}

func loadBaseline(path string) (baselineDoc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return baselineDoc{}, fmt.Errorf("read baseline %s: %w", path, err)
	}
	var doc baselineDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return baselineDoc{}, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if doc.Files == nil {
		doc.Files = make(map[string]int)
	}
	return doc, nil
}

func resolveRoot(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return filepath.Abs(explicit)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func listTrackedSourceFiles(root string) ([]string, error) {
	cmd := exec.Command(
		"git", "ls-files", "-z",
		"*.go", "*.ts", "*.mjs", "*.ps1", "*.sh", "*.fish", "*.iss",
	)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for _, entry := range bytes.Split(out, []byte{0}) {
		rel := strings.TrimSpace(string(entry))
		if rel == "" || strings.HasPrefix(rel, "third_party/") {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			continue
		}
		files = append(files, rel)
	}
	sort.Strings(files)
	return files, nil
}

func scanFile(absPath, relPath string) (fileScan, error) {
	src, err := os.ReadFile(absPath)
	if err != nil {
		return fileScan{}, fmt.Errorf("read %s: %w", relPath, err)
	}
	switch strings.ToLower(filepath.Ext(relPath)) {
	case ".go":
		return scanGo(src, relPath)
	case ".ts", ".tsx", ".mjs", ".js", ".jsx":
		return scanTS(src, relPath), nil
	case ".ps1":
		return scanPS1(src, relPath), nil
	case ".sh", ".fish":
		return scanShell(src, relPath), nil
	case ".iss":
		return scanISS(src, relPath), nil
	default:
		return fileScan{}, fmt.Errorf("unsupported file extension: %s", relPath)
	}
}

func scanGo(src []byte, relPath string) (fileScan, error) {
	sc := fileScan{Path: relPath}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, relPath, src, parser.ParseComments)
	if err != nil {
		return sc, fmt.Errorf("parse %s: %w", relPath, err)
	}
	isTest := strings.HasSuffix(relPath, "_test.go")
	exportedDocs := collectExportedGoDocs(f)

	for _, cg := range f.Comments {
		var parts []string
		allDir := true
		for _, c := range cg.List {
			if !isGoDirective(c.Text) {
				allDir = false
			}
			parts = append(parts, c.Text)
		}
		if allDir {
			continue
		}
		joined := strings.Join(parts, "\n")
		line := fset.Position(cg.Pos()).Line
		if reason := checkAlwaysForbidden(joined); reason != "" {
			sc.Forbidden = append(sc.Forbidden, violation{
				Path: relPath, Line: line, Reason: reason, Sample: sampleText(joined),
			})
			continue
		}
		if isProtectedText(joined) {
			continue
		}
		if !isTest && exportedDocs[cg] {
			continue
		}
		sc.NonExempt = append(sc.NonExempt, violation{
			Path: relPath, Line: line, Reason: "non-exempt comment", Sample: sampleText(joined),
		})
	}
	return sc, nil
}

func collectExportedGoDocs(f *ast.File) map[*ast.CommentGroup]bool {
	docs := map[*ast.CommentGroup]bool{}
	if f.Doc != nil {
		docs[f.Doc] = true
	}
	var markFields func(fl *ast.FieldList)
	var markExprFields func(expr ast.Expr)
	markExprFields = func(expr ast.Expr) {
		switch t := expr.(type) {
		case *ast.StructType:
			markFields(t.Fields)
		case *ast.InterfaceType:
			markFields(t.Methods)
		case *ast.StarExpr:
			markExprFields(t.X)
		case *ast.ArrayType:
			markExprFields(t.Elt)
		case *ast.MapType:
			markExprFields(t.Value)
		}
	}
	markFields = func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, field := range fl.List {
			if anyIdentExported(field.Names) || isEmbeddedFieldExported(field) {
				if field.Doc != nil {
					docs[field.Doc] = true
				}
				if field.Comment != nil {
					docs[field.Comment] = true
				}
				markExprFields(field.Type)
			}
		}
	}

	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Doc != nil && isExported(d.Name.Name) {
				docs[d.Doc] = true
			}
		case *ast.GenDecl:
			exportedGen := false
			for _, sp := range d.Specs {
				switch s := sp.(type) {
				case *ast.TypeSpec:
					if isExported(s.Name.Name) {
						exportedGen = true
						if s.Doc != nil {
							docs[s.Doc] = true
						}
						if s.Comment != nil {
							docs[s.Comment] = true
						}
						markExprFields(s.Type)
					}
				case *ast.ValueSpec:
					if anyIdentExported(s.Names) {
						exportedGen = true
						if s.Doc != nil {
							docs[s.Doc] = true
						}
						if s.Comment != nil {
							docs[s.Comment] = true
						}
						markExprFields(s.Type)
					}
				}
			}
			if d.Doc != nil && exportedGen {
				docs[d.Doc] = true
			}
		}
	}
	return docs
}

func isEmbeddedFieldExported(field *ast.Field) bool {
	if len(field.Names) != 0 {
		return false
	}
	expr := field.Type
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if idx, ok := expr.(*ast.IndexExpr); ok {
		expr = idx.X
	}
	if idxList, ok := expr.(*ast.IndexListExpr); ok {
		expr = idxList.X
	}
	switch t := expr.(type) {
	case *ast.Ident:
		return isExported(t.Name)
	case *ast.SelectorExpr:
		return isExported(t.Sel.Name)
	default:
		return false
	}
}

func anyIdentExported(ids []*ast.Ident) bool {
	for _, id := range ids {
		if isExported(id.Name) {
			return true
		}
	}
	return false
}

func isExported(name string) bool {
	return len(name) > 0 && name[0] >= 'A' && name[0] <= 'Z'
}

func isGoDirective(text string) bool {
	return strings.HasPrefix(text, "//go:") ||
		strings.HasPrefix(text, "// +build") ||
		strings.HasPrefix(text, "//line ") ||
		strings.HasPrefix(text, "/*line ") ||
		strings.HasPrefix(text, "//export ")
}

func isTSTestFile(relPath string) bool {
	lower := strings.ToLower(relPath)
	for _, suffix := range []string{
		".test.ts", ".spec.ts", ".tear.ts",
		".test.tsx", ".spec.tsx", ".tear.tsx",
		".test.js", ".spec.js", ".test.mjs", ".spec.mjs",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func scanTS(src []byte, relPath string) fileScan {
	sc := fileScan{Path: relPath}
	isTest := isTSTestFile(relPath)
	for _, c := range lexTSComments(src) {
		if strings.HasPrefix(c.text, "// prettier-ignore") || strings.HasPrefix(c.text, "/// <reference") {
			continue
		}
		if reason := checkAlwaysForbidden(c.text); reason != "" {
			sc.Forbidden = append(sc.Forbidden, violation{
				Path: relPath, Line: c.startLine, Reason: reason, Sample: sampleText(c.text),
			})
			continue
		}
		if isProtectedText(c.text) {
			continue
		}
		if c.isExportedJSDoc && !isTest {
			continue
		}
		sc.NonExempt = append(sc.NonExempt, violation{
			Path: relPath, Line: c.startLine, Reason: "non-exempt comment", Sample: sampleText(c.text),
		})
	}
	return sc
}

type scriptComment struct {
	startLine int
	endLine   int
	text      string
	isBlock   bool
	isShebang bool
	directive bool
}

func scanShell(src []byte, relPath string) fileScan {
	sc := fileScan{Path: relPath}
	isFish := strings.EqualFold(filepath.Ext(relPath), ".fish")
	comments := lexShellComments(src, isFish)
	hasShebang := len(comments) > 0 && comments[0].isShebang

	for _, c := range comments {
		if c.isShebang {
			continue
		}
		trimmed := strings.TrimSpace(c.text)
		if reShellCheckShell.MatchString(trimmed) {
			continue
		}
		if isRatchetedShellCheckDirective(trimmed) {
			sc.NonExempt = append(sc.NonExempt, violation{
				Path:   relPath,
				Line:   c.startLine,
				Reason: "ratcheted shellcheck directive",
				Sample: sampleText(c.text),
			})
			continue
		}
		if reason := checkAlwaysForbidden(c.text); reason != "" {
			sc.Forbidden = append(sc.Forbidden, violation{
				Path: relPath, Line: c.startLine, Reason: reason, Sample: sampleText(c.text),
			})
			continue
		}
		if isProtectedText(c.text) {
			continue
		}
		if hasShebang && c.startLine == 2 {
			continue
		}
		sc.NonExempt = append(sc.NonExempt, violation{
			Path: relPath, Line: c.startLine, Reason: "non-exempt comment", Sample: sampleText(c.text),
		})
	}
	return sc
}

func isRatchetedShellCheckDirective(trimmed string) bool {
	m := reShellCheckDisable.FindStringSubmatch(trimmed)
	if len(m) != 2 {
		return false
	}
	codes := strings.Split(m[1], ",")
	if len(codes) == 0 {
		return false
	}
	for _, code := range codes {
		if !ratchetedShellCheckSC[strings.ToUpper(strings.TrimSpace(code))] {
			return false
		}
	}
	return true
}

func lexShellComments(src []byte, isFish bool) []scriptComment {
	var raw []scriptComment
	n := len(src)
	line := 1
	inSingle := false
	inAnsiSingle := false
	inDouble := false
	lineStart := 0
	commentAllowed := true

	for i := 0; i < n; {
		b := src[i]
		if b == '\n' {
			line++
			i++
			lineStart = i
			if !inSingle && !inAnsiSingle && !inDouble {
				commentAllowed = true
			}
			continue
		}
		if inSingle {
			if isFish && b == '\\' && i+1 < n {
				if src[i+1] == '\n' {
					line++
				}
				i += 2
				continue
			}
			if b == '\'' {
				inSingle = false
				commentAllowed = false
			}
			i++
			continue
		}
		if inAnsiSingle {
			if b == '\\' && i+1 < n {
				if src[i+1] == '\n' {
					line++
				}
				i += 2
				continue
			}
			if b == '\'' {
				inAnsiSingle = false
				commentAllowed = false
			}
			i++
			continue
		}
		if inDouble {
			if b == '\\' && i+1 < n {
				if src[i+1] == '\n' {
					line++
				}
				i += 2
				continue
			}
			if b == '"' {
				inDouble = false
				commentAllowed = false
			}
			i++
			continue
		}

		if b == '\\' && i+1 < n {
			if src[i+1] == '\n' {
				line++
			}
			i += 2
			commentAllowed = false
			continue
		}
		if !isFish && b == '$' && i+1 < n && src[i+1] == '\'' {
			inAnsiSingle = true
			i += 2
			continue
		}
		if b == '\'' {
			inSingle = true
			i++
			continue
		}
		if b == '"' {
			inDouble = true
			i++
			continue
		}
		if b == '#' && commentAllowed {
			start := i
			sl := line
			isShebang := sl == 1 && start == 0 && i+1 < n && src[i+1] == '!'
			standalone := len(bytes.TrimSpace(src[lineStart:start])) == 0
			for i < n && src[i] != '\n' {
				i++
			}
			end := i
			if end > start && src[end-1] == '\r' {
				end--
			}
			text := string(src[start:end])
			trimmed := strings.TrimSpace(text)
			isDir := isShebang || reShellCheckShell.MatchString(trimmed) ||
				strings.HasPrefix(strings.ToLower(trimmed), "# shellcheck ") ||
				strings.HasPrefix(strings.ToLower(trimmed), "#shellcheck ")
			raw = append(raw, scriptComment{
				startLine: sl,
				endLine:   sl,
				text:      text,
				isShebang: isShebang,
				directive: isDir || !standalone,
			})
			continue
		}
		switch b {
		case ' ', '\t', '\r', ';', '&', '|', '(':
			commentAllowed = true
		default:
			commentAllowed = false
		}
		i++
	}
	return groupAdjacentLineComments(raw)
}

func scanPS1(src []byte, relPath string) fileScan {
	sc := fileScan{Path: relPath}
	comments, codeSupps := lexPS1(src, relPath)
	sc.Forbidden = append(sc.Forbidden, codeSupps...)

	for _, c := range comments {
		if !c.isBlock && rePS1Requires.MatchString(strings.TrimSpace(c.text)) {
			continue
		}
		if reason := checkAlwaysForbidden(c.text); reason != "" {
			sc.Forbidden = append(sc.Forbidden, violation{
				Path: relPath, Line: c.startLine, Reason: reason, Sample: sampleText(c.text),
			})
			continue
		}
		if isProtectedText(c.text) {
			continue
		}
		if c.isBlock && rePS1HelpKeyword.MatchString(c.text) {
			continue
		}
		sc.NonExempt = append(sc.NonExempt, violation{
			Path: relPath, Line: c.startLine, Reason: "non-exempt comment", Sample: sampleText(c.text),
		})
	}
	return sc
}

func lexPS1(src []byte, relPath string) ([]scriptComment, []violation) {
	var raw []scriptComment
	var supps []violation
	n := len(src)
	line := 1
	lineStart := 0
	commentAllowed := true

	isIdentStart := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
	}
	isIdentPart := func(b byte) bool {
		return isIdentStart(b) || (b >= '0' && b <= '9')
	}

	for i := 0; i < n; {
		b := src[i]
		if b == '\n' {
			line++
			i++
			lineStart = i
			commentAllowed = true
			continue
		}
		if b == '@' && i+1 < n && (src[i+1] == '\'' || src[i+1] == '"') {
			q := src[i+1]
			j := i + 2
			for j < n && (src[j] == ' ' || src[j] == '\t' || src[j] == '\r') {
				j++
			}
			if j < n && src[j] == '\n' {
				line++
				i = j + 1
				lineStart = i
				for i < n {
					if i == lineStart && src[i] == q && i+1 < n && src[i+1] == '@' {
						i += 2
						break
					}
					if src[i] == '\n' {
						line++
						i++
						lineStart = i
						continue
					}
					i++
				}
				commentAllowed = false
				continue
			}
		}
		if b == '\'' {
			i++
			for i < n {
				if src[i] == '\n' {
					line++
					lineStart = i + 1
				}
				if src[i] == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			commentAllowed = false
			continue
		}
		if b == '"' {
			i++
			for i < n {
				if src[i] == '`' && i+1 < n {
					if src[i+1] == '\n' {
						line++
						lineStart = i + 2
					}
					i += 2
					continue
				}
				if src[i] == '\n' {
					line++
					lineStart = i + 1
				}
				if src[i] == '"' {
					if i+1 < n && src[i+1] == '"' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			commentAllowed = false
			continue
		}
		if b == '<' && i+1 < n && src[i+1] == '#' {
			start := i
			sl := line
			i += 2
			for i+1 < n && !(src[i] == '#' && src[i+1] == '>') {
				if src[i] == '\n' {
					line++
					lineStart = i + 1
				}
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			raw = append(raw, scriptComment{
				startLine: sl,
				endLine:   line,
				text:      string(src[start:i]),
				isBlock:   true,
				directive: true,
			})
			commentAllowed = true
			continue
		}
		if b == '#' && commentAllowed {
			start := i
			sl := line
			standalone := len(bytes.TrimSpace(src[lineStart:start])) == 0
			for i < n && src[i] != '\n' {
				i++
			}
			end := i
			if end > start && src[end-1] == '\r' {
				end--
			}
			text := string(src[start:end])
			isDir := rePS1Requires.MatchString(strings.TrimSpace(text))
			raw = append(raw, scriptComment{
				startLine: sl,
				endLine:   sl,
				text:      text,
				directive: isDir || !standalone,
			})
			continue
		}
		if isIdentStart(b) {
			s := i
			i++
			for i < n && isIdentPart(src[i]) {
				i++
			}
			if strings.EqualFold(string(src[s:i]), "SuppressMessageAttribute") {
				le := i
				for le < n && src[le] != '\n' {
					le++
				}
				supps = append(supps, violation{
					Path:   relPath,
					Line:   line,
					Reason: "forbidden lint or typechecker suppression",
					Sample: sampleText(string(src[lineStart:le])),
				})
			}
			commentAllowed = false
			continue
		}
		switch b {
		case ' ', '\t', '\r', ';', '(', ')', '{', '}', '|', ',':
			commentAllowed = true
		default:
			commentAllowed = false
		}
		i++
	}
	return groupAdjacentLineComments(raw), supps
}

func scanISS(src []byte, relPath string) fileScan {
	sc := fileScan{Path: relPath}
	for _, c := range lexISSComments(src) {
		if reason := checkAlwaysForbidden(c.text); reason != "" {
			sc.Forbidden = append(sc.Forbidden, violation{
				Path: relPath, Line: c.startLine, Reason: reason, Sample: sampleText(c.text),
			})
			continue
		}
		if isProtectedText(c.text) {
			continue
		}
		sc.NonExempt = append(sc.NonExempt, violation{
			Path: relPath, Line: c.startLine, Reason: "non-exempt comment", Sample: sampleText(c.text),
		})
	}
	return sc
}

func lexISSComments(src []byte) []scriptComment {
	var raw []scriptComment
	lines := strings.Split(string(src), "\n")
	inCode := false
	for idx, rawLine := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inCode = strings.EqualFold(trimmed, "[code]")
			continue
		}
		if !inCode {
			if strings.HasPrefix(trimmed, ";") {
				raw = append(raw, scriptComment{
					startLine: lineNum,
					endLine:   lineNum,
					text:      trimmed,
				})
			}
			continue
		}
		if comment, standalone := scanPascalLineComment(rawLine); comment != "" {
			raw = append(raw, scriptComment{
				startLine: lineNum,
				endLine:   lineNum,
				text:      comment,
				directive: !standalone,
			})
		}
	}
	return groupAdjacentLineComments(raw)
}

func scanPascalLineComment(line string) (string, bool) {
	inStr := false
	for i := 0; i < len(line); i++ {
		if inStr {
			if line[i] == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				inStr = false
			}
			continue
		}
		if line[i] == '\'' {
			inStr = true
			continue
		}
		if line[i] == '/' && i+1 < len(line) && line[i+1] == '/' {
			standalone := strings.TrimSpace(line[:i]) == ""
			return strings.TrimRight(line[i:], "\r"), standalone
		}
	}
	return "", false
}

func groupAdjacentLineComments(raw []scriptComment) []scriptComment {
	var grouped []scriptComment
	for _, c := range raw {
		if len(grouped) > 0 && !c.isBlock && !c.directive {
			prev := &grouped[len(grouped)-1]
			if !prev.isBlock && !prev.directive && c.startLine == prev.endLine+1 {
				prev.endLine = c.endLine
				prev.text += "\n" + c.text
				continue
			}
		}
		grouped = append(grouped, c)
	}
	return grouped
}

func checkAlwaysForbidden(text string) string {
	switch {
	case reSuppression.MatchString(text):
		return "forbidden lint or typechecker suppression"
	case reBanner.MatchString(text):
		return "forbidden decorative banner comment"
	case reSectionTag.MatchString(text):
		return "forbidden stale spec section reference"
	default:
		return ""
	}
}

func isProtectedText(text string) bool {
	return reLicense.MatchString(text) || reLinkOrRef.MatchString(text)
}

func sampleText(text string) string {
	line := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	if len(line) > 72 {
		return line[:72] + "..."
	}
	return line
}

type tsComment struct {
	startLine       int
	isExportedJSDoc bool
	text            string
}

func nextTSToken(src []byte, pos int) string {
	n := len(src)
	isIdentStart := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
	}
	isIdentPart := func(b byte) bool {
		return isIdentStart(b) || (b >= '0' && b <= '9')
	}
	for pos < n {
		b := src[pos]
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			pos++
			continue
		}
		if b == '/' && pos+1 < n && src[pos+1] == '/' {
			pos += 2
			for pos < n && src[pos] != '\n' {
				pos++
			}
			continue
		}
		if b == '/' && pos+1 < n && src[pos+1] == '*' {
			pos += 2
			for pos+1 < n && !(src[pos] == '*' && src[pos+1] == '/') {
				pos++
			}
			if pos+1 < n {
				pos += 2
			} else {
				pos = n
			}
			continue
		}
		if isIdentStart(b) {
			s := pos
			pos++
			for pos < n && isIdentPart(src[pos]) {
				pos++
			}
			return string(src[s:pos])
		}
		return string(src[pos : pos+1])
	}
	return ""
}

func lexTSComments(src []byte) []tsComment {
	var res []tsComment
	n := len(src)
	line := 1
	canRegex := true
	prevIdent := ""
	var tplDepth []int
	braceDepth := 0
	sawExport := false
	sawExportBodyDecl := false
	inExportedTypeBody := false

	isIdentStart := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
	}
	isIdentPart := func(b byte) bool {
		return isIdentStart(b) || (b >= '0' && b <= '9')
	}
	regexKeywords := map[string]bool{
		"return": true, "case": true, "throw": true, "in": true, "of": true,
		"typeof": true, "void": true, "delete": true, "new": true, "else": true,
		"do": true, "yield": true, "await": true, "extends": true,
	}

	scanTemplateChunk := func(i int) int {
		for i < n {
			if src[i] == '\\' {
				if i+1 < n && src[i+1] == '\n' {
					line++
				}
				i += 2
				continue
			}
			if src[i] == '\n' {
				line++
				i++
				continue
			}
			if src[i] == '`' {
				canRegex = false
				prevIdent = ""
				return i + 1
			}
			if src[i] == '$' && i+1 < n && src[i+1] == '{' {
				tplDepth = append(tplDepth, 1)
				canRegex = true
				prevIdent = ""
				return i + 2
			}
			i++
		}
		return i
	}

	for i := 0; i < n; {
		b := src[i]
		if b == '\n' {
			line++
			i++
			continue
		}
		if b == ' ' || b == '\t' || b == '\r' {
			i++
			continue
		}
		if b == '/' && i+1 < n && src[i+1] == '/' {
			start := i
			sl := line
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			end := i
			if end > start && src[end-1] == '\r' {
				end--
			}
			res = append(res, tsComment{startLine: sl, text: string(src[start:end])})
			continue
		}
		if b == '/' && i+1 < n && src[i+1] == '*' {
			start := i
			sl := line
			isJSDoc := i+2 < n && src[i+2] == '*' && !(i+3 < n && src[i+3] == '/')
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				if src[i] == '\n' {
					line++
				}
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			isExpDoc := false
			if isJSDoc && len(tplDepth) == 0 {
				nextTok := nextTSToken(src, i)
				if braceDepth == 0 {
					isExpDoc = nextTok == "export"
				} else if braceDepth == 1 && inExportedTypeBody {
					isExpDoc = nextTok != "" && nextTok != "}" &&
						nextTok != "private" && nextTok != "protected"
				}
			}
			res = append(res, tsComment{
				startLine:       sl,
				isExportedJSDoc: isExpDoc,
				text:            string(src[start:i]),
			})
			continue
		}
		if b == '\'' || b == '"' {
			q := b
			i++
			for i < n {
				if src[i] == '\\' {
					if i+1 < n && src[i+1] == '\n' {
						line++
					}
					i += 2
					continue
				}
				if src[i] == '\n' {
					line++
				}
				if src[i] == q {
					i++
					break
				}
				i++
			}
			canRegex = false
			prevIdent = ""
			continue
		}
		if b == '`' {
			i = scanTemplateChunk(i + 1)
			continue
		}
		if b == '}' && len(tplDepth) > 0 {
			tplDepth[len(tplDepth)-1]--
			if tplDepth[len(tplDepth)-1] == 0 {
				tplDepth = tplDepth[:len(tplDepth)-1]
				i = scanTemplateChunk(i + 1)
				continue
			}
			i++
			canRegex = true
			prevIdent = ""
			continue
		}
		if b == '{' && len(tplDepth) > 0 {
			tplDepth[len(tplDepth)-1]++
			i++
			canRegex = true
			prevIdent = ""
			continue
		}
		if b == '/' && (canRegex || regexKeywords[prevIdent]) {
			i++
			inClass := false
			for i < n && src[i] != '\n' {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == '[' {
					inClass = true
					i++
					continue
				}
				if src[i] == ']' {
					inClass = false
					i++
					continue
				}
				if src[i] == '/' && !inClass {
					i++
					for i < n && isIdentPart(src[i]) {
						i++
					}
					break
				}
				i++
			}
			canRegex = false
			prevIdent = ""
			continue
		}
		if isIdentStart(b) {
			s := i
			i++
			for i < n && isIdentPart(src[i]) {
				i++
			}
			prevIdent = string(src[s:i])
			canRegex = regexKeywords[prevIdent]
			if braceDepth == 0 && len(tplDepth) == 0 {
				switch prevIdent {
				case "export":
					sawExport = true
					sawExportBodyDecl = false
				case "class", "interface", "type", "enum":
					if sawExport {
						sawExportBodyDecl = true
					}
				case "function", "const", "let", "var":
					sawExportBodyDecl = false
				}
			}
			continue
		}
		if b >= '0' && b <= '9' {
			i++
			for i < n && (isIdentPart(src[i]) || src[i] == '.') {
				i++
			}
			canRegex = false
			prevIdent = ""
			continue
		}
		if len(tplDepth) == 0 {
			switch b {
			case '{':
				if braceDepth == 0 {
					inExportedTypeBody = sawExport && sawExportBodyDecl
					sawExport = false
					sawExportBodyDecl = false
				}
				braceDepth++
			case '}':
				if braceDepth > 0 {
					braceDepth--
				}
				if braceDepth == 0 {
					inExportedTypeBody = false
				}
			case ';':
				if braceDepth == 0 {
					sawExport = false
					sawExportBodyDecl = false
				}
			}
		}
		switch b {
		case ')', ']', '}':
			canRegex = false
		default:
			canRegex = true
		}
		prevIdent = ""
		i++
	}
	return res
}
