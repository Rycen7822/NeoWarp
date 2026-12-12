//go:build ignore

// Command check_line_length enforces the maximum line length (default 150
// chars) on all tracked source files (.go, .ts, .tsx, .ps1, .sh) outside
// third_party/mygo/ and on all added files or added/modified lines inside
// third_party/mygo/.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const vendorPrefix = "third_party/mygo/"

var checkedExts = map[string]struct{}{
	".go":  {},
	".ts":  {},
	".tsx": {},
	".ps1": {},
	".sh":  {},
}

type violation struct {
	Path   string
	Line   int
	Length int
}

type stats struct {
	FilesChecked     int
	VendorFilesAdded int
	VendorDiffLines  int
}

func main() {
	rootFlag := flag.String("root", "", "repository root (defaults to auto-detect)")
	maxFlag := flag.Int("max", 150, "maximum allowed characters per line")
	baseFlag := flag.String("base", "", "optional git ref for third_party/mygo diff")
	filesFlag := flag.String("files", "", "optional comma-separated list of files to check")
	flag.Parse()

	if *maxFlag <= 0 {
		fmt.Fprintf(os.Stderr, "check_line_length: -max must be > 0 (got %d)\n", *maxFlag)
		os.Exit(1)
	}

	var explicit []string
	if strings.TrimSpace(*filesFlag) != "" {
		for _, item := range strings.Split(*filesFlag, ",") {
			if p := strings.TrimSpace(item); p != "" {
				explicit = append(explicit, p)
			}
		}
	}
	explicit = append(explicit, flag.Args()...)
	if len(explicit) > 0 {
		violations, count, err := checkExplicitFiles(explicit, *maxFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check_line_length: %v\n", err)
			os.Exit(1)
		}
		reportAndExit(violations, stats{FilesChecked: count}, *maxFlag)
	}

	root, err := resolveRoot(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "check_line_length: %v\n", err)
		os.Exit(1)
	}

	violations, st, err := checkRepository(root, *baseFlag, *maxFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "check_line_length: %v\n", err)
		os.Exit(1)
	}
	reportAndExit(violations, st, *maxFlag)
}

func reportAndExit(violations []violation, st stats, maxLen int) {
	if len(violations) > 0 {
		sort.Slice(violations, func(i, j int) bool {
			if violations[i].Path != violations[j].Path {
				return violations[i].Path < violations[j].Path
			}
			return violations[i].Line < violations[j].Line
		})
		fmt.Fprintf(
			os.Stderr,
			"check_line_length: FAIL (%d violation(s) exceeding %d chars):\n",
			len(violations), maxLen,
		)
		for _, v := range violations {
			fmt.Fprintf(
				os.Stderr,
				"  %s:%d: line length %d > %d\n",
				v.Path, v.Line, v.Length, maxLen,
			)
		}
		os.Exit(1)
	}
	fmt.Printf(
		"check_line_length: PASS (files=%d, vendor_added=%d, vendor_diff_lines=%d, max<=%d)\n",
		st.FilesChecked, st.VendorFilesAdded, st.VendorDiffLines, maxLen,
	)
}

func resolveRoot(explicit string) (string, error) {
	if explicit != "" {
		return filepath.Abs(explicit)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not locate repository root")
		}
		dir = parent
	}
}

func checkExplicitFiles(paths []string, maxLen int) ([]violation, int, error) {
	var violations []violation
	for _, p := range paths {
		vs, err := checkFile(p, filepath.ToSlash(p), maxLen)
		if err != nil {
			return nil, 0, err
		}
		violations = append(violations, vs...)
	}
	return violations, len(paths), nil
}

func checkRepository(root, baseFlag string, maxLen int) ([]violation, stats, error) {
	var st stats
	var violations []violation

	if !isGitWorktree(root) {
		paths, err := walkNonGitFiles(root)
		if err != nil {
			return nil, st, err
		}
		for _, rel := range paths {
			vs, err := checkFile(filepath.Join(root, filepath.FromSlash(rel)), rel, maxLen)
			if err != nil {
				return nil, st, err
			}
			st.FilesChecked++
			violations = append(violations, vs...)
		}
		return violations, st, nil
	}

	tracked, err := gitNullList(root, "ls-files", "-z")
	if err != nil {
		return nil, st, err
	}
	untracked, err := gitNullList(root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, st, err
	}

	outside := make(map[string]struct{})
	vendorUntracked := make(map[string]struct{})
	for _, p := range tracked {
		if isCheckedFile(p) && !strings.HasPrefix(p, vendorPrefix) {
			outside[p] = struct{}{}
		}
	}
	for _, p := range untracked {
		if !isCheckedFile(p) {
			continue
		}
		if strings.HasPrefix(p, vendorPrefix) {
			vendorUntracked[p] = struct{}{}
		} else {
			outside[p] = struct{}{}
		}
	}

	outsideList := sortedKeys(outside)
	for _, rel := range outsideList {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if _, err := os.Stat(abs); errors.Is(err, os.ErrNotExist) {
			continue
		}
		vs, err := checkFile(abs, rel, maxLen)
		if err != nil {
			return nil, st, err
		}
		st.FilesChecked++
		violations = append(violations, vs...)
	}

	baseRef, detectedVendor := resolveVendorBase(root, baseFlag)
	vendorAdded := make(map[string]struct{}, len(vendorUntracked))
	for p := range vendorUntracked {
		vendorAdded[p] = struct{}{}
	}
	if baseRef != "" {
		added, err := gitNullList(
			root, "diff", "--name-only", "--diff-filter=A", "-z", baseRef, "--", "third_party/mygo",
		)
		if err != nil {
			return nil, st, err
		}
		for _, p := range added {
			if isCheckedFile(p) {
				vendorAdded[p] = struct{}{}
			}
		}
	}

	for _, rel := range sortedKeys(vendorAdded) {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if _, err := os.Stat(abs); errors.Is(err, os.ErrNotExist) {
			continue
		}
		vs, err := checkFile(abs, rel, maxLen)
		if err != nil {
			return nil, st, err
		}
		st.FilesChecked++
		st.VendorFilesAdded++
		violations = append(violations, vs...)
	}

	if baseRef != "" {
		diffOut, err := runGit(
			root, "diff", "-U0", "--no-color", "--diff-filter=CMR",
			baseRef, "--", "third_party/mygo",
		)
		if err != nil {
			return nil, st, err
		}
		diffViolations, diffLines := checkUnifiedDiff(diffOut, vendorAdded, maxLen)
		st.VendorDiffLines = diffLines
		violations = append(violations, diffViolations...)
	}

	if baseFlag == "" && !detectedVendor && hasRecordedUpstreamPatches(root) {
		fmt.Fprintln(
			os.Stderr,
			"check_line_length: warning: shallow history hid vendor(mygo) import commit",
		)
	}

	return violations, st, nil
}

func resolveVendorBase(root, explicit string) (string, bool) {
	if explicit != "" {
		return explicit, true
	}
	out, err := runGit(
		root, "log", "-n", "1", "--format=%H", "--grep=^vendor(mygo):", "--", "third_party/mygo",
	)
	if err == nil {
		sha := strings.TrimSpace(string(out))
		if sha != "" {
			return sha, true
		}
	}
	if _, err := runGit(root, "rev-parse", "--verify", "HEAD"); err == nil {
		return "HEAD", false
	}
	return "", false
}

func hasRecordedUpstreamPatches(root string) bool {
	data, err := os.ReadFile(filepath.Join(root, "third_party", "mygo", "UPSTREAM.json"))
	if err != nil {
		return false
	}
	var doc struct {
		Patches []json.RawMessage `json:"patches"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return false
	}
	return len(doc.Patches) > 0
}

func checkUnifiedDiff(
	diff []byte, skipFull map[string]struct{}, maxLen int,
) ([]violation, int) {
	var violations []violation
	checkedLines := 0
	var curFile string
	var curLine int
	inHunk := false

	reader := bufio.NewReader(bytes.NewReader(diff))
	for {
		raw, err := reader.ReadString('\n')
		if len(raw) == 0 && errors.Is(err, io.EOF) {
			break
		}
		line := strings.TrimRight(raw, "\r\n")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			curFile = ""
			inHunk = false
		case strings.HasPrefix(line, "+++ "):
			target := strings.TrimPrefix(line, "+++ ")
			if target == "/dev/null" {
				curFile = ""
			} else {
				curFile = strings.TrimPrefix(target, "b/")
			}
			inHunk = false
		case strings.HasPrefix(line, "@@ "):
			if start, ok := parseHunkNewStart(line); ok {
				curLine = start
				inHunk = true
			} else {
				inHunk = false
			}
		case inHunk && strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			if curFile != "" && isCheckedFile(curFile) {
				if _, skipped := skipFull[curFile]; !skipped {
					content := line[1:]
					checkedLines++
					if n := utf8.RuneCountInString(content); n > maxLen {
						violations = append(violations, violation{
							Path:   curFile,
							Line:   curLine,
							Length: n,
						})
					}
				}
			}
			curLine++
		case inHunk && strings.HasPrefix(line, " "):
			curLine++
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return violations, checkedLines
}

func parseHunkNewStart(header string) (int, bool) {
	plusIdx := strings.Index(header, "+")
	if plusIdx < 0 {
		return 0, false
	}
	rest := header[plusIdx+1:]
	endIdx := strings.IndexAny(rest, ", ")
	if endIdx < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(rest[:endIdx])
	if err != nil {
		return 0, false
	}
	return n, true
}

func checkFile(absPath, displayPath string, maxLen int) ([]violation, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", displayPath, err)
	}
	defer f.Close()

	var violations []violation
	reader := bufio.NewReader(f)
	lineNum := 0
	for {
		raw, err := reader.ReadString('\n')
		if len(raw) == 0 && errors.Is(err, io.EOF) {
			break
		}
		lineNum++
		line := strings.TrimRight(raw, "\r\n")
		if n := utf8.RuneCountInString(line); n > maxLen {
			violations = append(violations, violation{
				Path:   displayPath,
				Line:   lineNum,
				Length: n,
			})
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", displayPath, err)
		}
	}
	return violations, nil
}

func walkNonGitFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "dist" || name == ".work" {
				return filepath.SkipDir
			}
			if slash == "third_party/mygo" {
				return filepath.SkipDir
			}
			return nil
		}
		if isCheckedFile(slash) {
			files = append(files, slash)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func isCheckedFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	_, ok := checkedExts[ext]
	return ok
}

func isGitWorktree(root string) bool {
	out, err := runGit(root, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func gitNullList(root string, args ...string) ([]string, error) {
	out, err := runGit(root, args...)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	parts := bytes.Split(out, []byte{0})
	res := make([]string, 0, len(parts))
	for _, p := range parts {
		if len(p) > 0 {
			res = append(res, filepath.ToSlash(string(p)))
		}
	}
	return res, nil
}

func runGit(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf(
			"git %s: %w (%s)",
			strings.Join(args, " "), err, strings.TrimSpace(stderr.String()),
		)
	}
	return stdout.Bytes(), nil
}

func sortedKeys(m map[string]struct{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
