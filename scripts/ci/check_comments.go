//go:build ignore

// Command check_comments enforces a baseline-ratcheted comment policy across
// tracked first-party .go and .ts source files outside third_party/.
//
// Protected comments are always permitted: legal/license headers, compiler or
// tooling directives (//go:build, //go:embed, // prettier-ignore, etc.),
// exported public API contract docs (Go package/exported docs and non-test TS
// JSDoc), and comments referencing an external issue, RFC, or ADR.
//
// Decorative banners, lint/typechecker suppressions, and stale section markers
// are always forbidden. All remaining non-exempt comments are ratcheted against
// scripts/ci/comments_baseline.json so new violations fail CI while existing
// baseline entries can only shrink.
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
		`(?i)(?:\b(?:eslint-disable|nolint|biome-ignore|noinspection)\b|(?:^|[^A-Za-z0-9_])@ts-(?:ignore|expect-error|nocheck)\b)`,
	)
	reBanner     = regexp.MustCompile(`(?:----+|====+|####+|\*\*\*\*+)`)
	reSectionTag = regexp.MustCompile(`§\s*\d`)
	reLinkOrRef  = regexp.MustCompile(`(?i)(?:https?://|\bRFC\s*\d+|\bADR[\s-]\d+|docs/adr/|#\d+\b)`)
	reLicense    = regexp.MustCompile(`(?i)(?:SPDX-License-Identifier|Copyright\s|Licensed under)`)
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
	cmd := exec.Command("git", "ls-files", "-z", "*.go", "*.ts")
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
	if filepath.Ext(relPath) == ".go" {
		return scanGo(src, relPath)
	}
	return scanTS(src, relPath), nil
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
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Doc != nil && isExported(x.Name.Name) {
				docs[x.Doc] = true
			}
		case *ast.GenDecl:
			if x.Doc != nil && genDeclExported(x) {
				docs[x.Doc] = true
			}
		case *ast.TypeSpec:
			if isExported(x.Name.Name) {
				if x.Doc != nil {
					docs[x.Doc] = true
				}
				if x.Comment != nil {
					docs[x.Comment] = true
				}
			}
		case *ast.ValueSpec:
			if anyIdentExported(x.Names) {
				if x.Doc != nil {
					docs[x.Doc] = true
				}
				if x.Comment != nil {
					docs[x.Comment] = true
				}
			}
		case *ast.Field:
			if anyIdentExported(x.Names) {
				if x.Doc != nil {
					docs[x.Doc] = true
				}
				if x.Comment != nil {
					docs[x.Comment] = true
				}
			}
		}
		return true
	})
	return docs
}

func genDeclExported(d *ast.GenDecl) bool {
	for _, sp := range d.Specs {
		switch s := sp.(type) {
		case *ast.TypeSpec:
			if isExported(s.Name.Name) {
				return true
			}
		case *ast.ValueSpec:
			if anyIdentExported(s.Names) {
				return true
			}
		}
	}
	return false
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

func scanTS(src []byte, relPath string) fileScan {
	sc := fileScan{Path: relPath}
	isTest := strings.HasSuffix(relPath, ".test.ts")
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
		if c.isJSDoc && !isTest {
			continue
		}
		sc.NonExempt = append(sc.NonExempt, violation{
			Path: relPath, Line: c.startLine, Reason: "non-exempt comment", Sample: sampleText(c.text),
		})
	}
	return sc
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
	startLine int
	isJSDoc   bool
	text      string
}

func lexTSComments(src []byte) []tsComment {
	var res []tsComment
	n := len(src)
	line := 1
	canRegex := true
	prevIdent := ""
	var tplDepth []int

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
			res = append(res, tsComment{startLine: sl, isJSDoc: isJSDoc, text: string(src[start:i])})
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
